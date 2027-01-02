//go:build integration

package integration

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/repository"
)

const shopLink = "https://shop.test/a"

func (b *sendingBench) open(id string) {
	b.t.Helper()
	require.NoError(b.t, b.repo.RecordOpen(context.Background(), b.id, id))
}

func (b *sendingBench) click(id, link string, verified bool) {
	b.t.Helper()
	require.NoError(b.t, b.repo.RecordClick(context.Background(), b.id, id, link, verified))
}

// clicks are the counted links of an email.
func (b *sendingBench) clicks(id string) []string {
	b.t.Helper()
	return queryStrings(b.t, b.db, `SELECT key || '=' || (value->>'count') || ' ' || (value->>'verified') FROM message_history, jsonb_each(clicked_links) WHERE id = $1 ORDER BY key`, id)
}

func (b *sendingBench) engagements() int {
	b.t.Helper()
	return queryInt(b.t, b.db, `SELECT count(*) FROM contact_engagement`)
}

// Requirements: SEND-057.
func TestForgedOpenKeepsAQueuedEmail(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	id := b.send(order("ada@example.test", ""))
	b.open(id)
	b.click(id, shopLink, false)
	b.click(id, "", false)
	require.Equal(t, "pending", b.status(id))
	require.Equal(t, 1, b.requests())
	assert.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM message_history WHERE opened_at IS NOT NULL OR clicked_at IS NOT NULL`), "nobody read an email that did not leave")
	b.attempt()
	assert.Equal(t, "sent", b.status(id))
	assert.Len(t, b.transactional.received(), 1)
	b.requireConsistent()
}

// Requirements: SEND-003.
func TestOpenOfAFailedEmailRecordsItAsSent(t *testing.T) {
	for name, act := range map[string]func(*sendingBench, string){
		"open":             func(b *sendingBench, id string) { b.open(id) },
		"unverified click": func(b *sendingBench, id string) { b.click(id, shopLink, false) },
		"verified click":   func(b *sendingBench, id string) { b.click(id, shopLink, true) },
		"reply":            func(b *sendingBench, id string) { b.apply(replied(id)) },
		"unsubscribe": func(b *sendingBench, id string) {
			_, err := b.repo.Unsubscribe(context.Background(), b.id, domain.SendUnsubscribe{MessageID: id, Address: "ada@example.test"})
			require.NoError(b.t, err)
		},
	} {
		t.Run(name, func(t *testing.T) {
			b := newSendingBench(t)
			b.addNotification("order")
			id := b.failedOrder("order-1")
			act(b, id)
			assert.Equal(t, "sent", b.status(id))
			_, err := b.admission.Relaunch(context.Background(), b.id, id)
			requireRelaunchRefused(t, err, "already_accepted")
			b.requireConsistent()
		})
	}
}

func TestOpensAndClicksAreToldOnce(t *testing.T) {
	b := newSendingBench(t)
	b.listen()
	b.addNotification("order")
	id := b.sentOrder("ada@example.test")

	b.click(id, shopLink, false)
	b.applyEffects()
	assert.Equal(t, "timeline email.clicked=1 timeline email.opened=1 timeline email.sent=1 webhook email.clicked=1 webhook email.opened=1 webhook email.sent=1", b.told(id))
	assert.Zero(t, b.engagements(), "a click that anyone can forge engages nobody")

	for range 2 {
		b.click(id, shopLink, true)
		b.click(id, "https://shop.test/b", true)
		b.open(id)
	}
	b.applyEffects()
	assert.Equal(t, "timeline email.clicked=1 timeline email.link_clicked=2 timeline email.opened=1 timeline email.sent=1 webhook email.clicked=1 webhook email.opened=1 webhook email.sent=1", b.told(id))
	assert.Equal(t, []string{"https://shop.test/a=3 true", "https://shop.test/b=2 true"}, b.clicks(id))
	assert.Equal(t, 1, b.engagements())
	assert.Contains(t, b.timelineOf(id), `update message_history email.link_clicked {"clicked_url": {"new": "https://shop.test/a"}, "template_id": {"new": "order"}, "broadcast_id": {"new": null}, "automation_id": {"new": null}}`)
	b.requireConsistent()
}

func TestOnlyFiftyLinksAreKept(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	id := b.sentOrder("ada@example.test")
	mustExec(t, b.db, `UPDATE message_history SET clicked_links = (SELECT jsonb_object_agg('https://shop.test/' || n, '{"count": 1, "verified": true}'::jsonb) FROM generate_series(1, 50) n) WHERE id = $1`, id)
	b.click(id, shopLink, true)
	b.click(id, "https://shop.test/7", true)
	b.applyEffects()
	assert.Len(t, b.clicks(id), 50)
	assert.Contains(t, b.clicks(id), "https://shop.test/7=2 true")
	assert.Equal(t, "timeline email.clicked=1 timeline email.opened=1 timeline email.sent=1", b.told(id))
}

func TestReaderWhoRefusedTrackingIsNotRecorded(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	id := b.sentOrder("ada@example.test")
	mustExec(t, b.db, `UPDATE contacts SET tracking_opens_consent = 'denied'`)
	b.open(id)
	b.applyEffects()
	assert.Equal(t, "timeline email.sent=1", b.told(id))

	b.click(id, shopLink, true)
	b.applyEffects()
	assert.Equal(t, "timeline email.clicked=1 timeline email.link_clicked=1 timeline email.sent=1", b.told(id), "the click does not tell the open that was refused")

	mustExec(t, b.db, `UPDATE contacts SET tracking_clicks_consent = 'denied'`)
	mustExec(t, b.db, `DELETE FROM contact_engagement`)
	b.click(id, "https://shop.test/b", true)
	assert.Equal(t, []string{shopLink + "=1 true"}, b.clicks(id))
	assert.Zero(t, b.engagements())
	b.requireConsistent()
}

func TestReadersActingAtOnceAreCountedOnce(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	id := b.sentOrder("ada@example.test")
	written := newBarrier(t, "the end of the first click")
	repository.SetSendingHooks(&repository.SendingHooks{BeforeReturnCommit: written.hook})
	var errs [3]error
	first := inBackground(t, "the first click", func() { errs[0] = b.repo.RecordClick(context.Background(), b.id, id, shopLink, true) })
	written.wait()
	repository.SetSendingHooks(nil)
	second := inBackground(t, "the second click", func() { errs[1] = b.repo.RecordClick(context.Background(), b.id, id, shopLink, true) })
	open := inBackground(t, "the open", func() { errs[2] = b.repo.RecordOpen(context.Background(), b.id, id) })
	b.waitForLockWaiters(2)
	written.open()
	first()
	second()
	open()
	for i, err := range errs {
		require.NoError(t, err, fmt.Sprint(i))
	}
	b.applyEffects()
	assert.Equal(t, []string{shopLink + "=2 true"}, b.clicks(id))
	assert.Equal(t, "timeline email.clicked=1 timeline email.link_clicked=1 timeline email.opened=1 timeline email.sent=1", b.told(id))
	b.requireConsistent()
}
