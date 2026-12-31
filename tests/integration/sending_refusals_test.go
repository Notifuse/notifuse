//go:build integration

package integration

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	inboundhttp "github.com/Notifuse/notifuse/internal/http"
	"github.com/Notifuse/notifuse/internal/repository"
	"github.com/Notifuse/notifuse/internal/service"
	"github.com/Notifuse/notifuse/internal/service/sending"
)

// openProviderRoute opens the route of the providers for the integration "tx". deliver sends a body to it
// with headers, and returns counts what the engine did.
func (b *sendingBench) openProviderRoute() (returns *sending.Returns, deliver func(headers map[string]string, body string) int) {
	b.t.Helper()
	returns = sending.NewReturns(b.repo, service.SameAddress, 3, b.log)
	received := service.NewInboundWebhookEventService(repository.NewInboundWebhookEventRepository(b.workspaces), ownerAuth{}, b.log, b.workspaces,
		repository.NewMessageHistoryRepository(b.workspaces), repository.NewContactRepository(b.workspaces), nil, nil)
	received.SetReturns(returns, time.Minute)
	handler := inboundhttp.NewInboundWebhookEventHandler(received, func() ([]byte, error) { return []byte(sendingSecret), nil }, nil, b.log)
	handler.SetReceiver(received)
	mux := http.NewServeMux()
	handler.RegisterRoutes(mux)
	server := httptest.NewServer(mux)
	b.t.Cleanup(server.Close)
	return returns, func(headers map[string]string, body string) int {
		b.t.Helper()
		request, err := http.NewRequest(http.MethodPost, server.URL+"/webhooks/email?provider=any&integration_id=tx&workspace_id="+b.id, strings.NewReader(body))
		require.NoError(b.t, err)
		for name, value := range headers {
			request.Header.Set(name, value)
		}
		response, err := http.DefaultClient.Do(request)
		require.NoError(b.t, err)
		_ = response.Body.Close()
		return response.StatusCode
	}
}

// The reply comes once the second email may leave: that one leaves, and it is the last.
//
// Requirements: SEND-123.
func TestReplyDuringTheCallToTheProviderSendsNoOtherEmail(t *testing.T) {
	b := newReplyBench(t, emailStep("first", "wait"), delayStep("wait", "second"), emailStep("second", "pause"), delayStep("pause", "third"), emailStep("third", ""))
	executor := b.newExecutor(b.admission)
	b.tick(executor)
	b.marketingAttempt()
	b.journeyDue()
	b.tick(executor)
	first, second := b.emailOf("first"), b.emailOf("second")
	require.Equal(t, "sent", b.status(first))
	require.Equal(t, "pending", b.status(second))

	leaving := newBarrier(t, "the call to the provider")
	hookAttempts(t, sending.AttemptHooks{BeforeTransmit: leaving.hook})
	attempt := inBackground(t, "the second email", b.marketingAttempt)
	leaving.wait()
	b.apply(replied(first))
	b.applyEffects()
	require.Equal(t, []string{"journey:exited:replied"}, b.journeys(), "the reply is handled before the call")
	require.Len(t, b.marketing.received(), 1)
	leaving.open()
	attempt()

	assert.Equal(t, "sent", b.status(second))
	b.journeyDue()
	b.tick(executor)
	b.applyEffects()
	b.makeDue()
	b.noneDue("the journey is over")
	assert.Len(t, b.marketing.received(), 2)
	assert.Equal(t, 2, queryInt(t, b.db, `SELECT count(*) FROM message_history`), "the third is never written")
	assert.Equal(t, []string{"journey:exited:replied"}, b.journeys())
	b.requireConsistent()
}

// Requirements: SEND-031, SEND-081.
func TestComplaintStopsMarketingOnly(t *testing.T) {
	b := newListsBench(t)
	b.addNotification("order")
	id, _ := b.sentNewsletter("ada@example.test", "news")
	b.receivesFrom(domain.EmailProviderKindSendGrid, "")
	require.Equal(t, http.StatusOK, b.webhooks(time.Minute)(sendGridDelivery(sendGridEvent("ada@example.test", id, map[string]any{"event": "spamreport", "type": ""}))))
	require.Equal(t, "complaint:provider_webhook", b.blocks("ada@example.test"))

	b.receivesFrom(domain.EmailProviderKindSMTP, "")
	for _, list := range []string{"news", "promo"} {
		_, status := b.sentNewsletter("ada@example.test", list)
		assert.Equal(t, "skipped:complaint", status, list)
	}
	assert.Len(t, b.marketing.received(), 1)
	b.sentOrder("ada@example.test")
	assert.Len(t, b.transactional.received(), 1)
}

// Requirements: SEND-031, SEND-081.
func TestHardBounceStopsEveryEmailButTheOnesThatOverrideIt(t *testing.T) {
	b := newListsBench(t)
	b.addNotification("order")
	b.suppress("ada@example.test", domain.SuppressionCauseHardBounce)
	id := b.send(order("ada@example.test", ""))
	b.attempt()
	assert.Equal(t, "skipped:hard_bounce", b.status(id))
	_, status := b.sentNewsletter("ada@example.test", "news")
	assert.Equal(t, "skipped:hard_bounce", status)
	assert.Empty(t, b.transactional.received())
	assert.Empty(t, b.marketing.received())

	mustExec(t, b.db, `UPDATE transactional_notifications SET override_hard_bounce = true WHERE id = 'order'`)
	b.sentOrder("ada@example.test")
	assert.Len(t, b.transactional.received(), 1)
	assert.NotEmpty(t, b.blocks("ada@example.test"), "the address stays blocked for the others")
}

// Requirements: SEND-024.
func TestComplaintIsLiftedAloneAndByHandOnly(t *testing.T) {
	t.Run("a lift subscribes nobody again", func(t *testing.T) {
		b := newListsBench(t)
		id, _ := b.sentNewsletter("ada@example.test", "news")
		b.apply(returned(domain.SendReturnKindComplaint, id))
		b.unsubscribe("ada@example.test", id, "news")
		require.True(t, b.lift("ada@example.test", domain.SuppressionCauseComplaint))
		assert.Empty(t, b.blocks("ada@example.test"))
		assert.Equal(t, "news=unsubscribed promo=active", b.on("ada@example.test"))
		assert.False(t, b.receives("ada@example.test", "news"))
		assert.True(t, b.receives("ada@example.test", "promo"))
	})
	t.Run("a delivery and a confirmed subscription lift nothing", func(t *testing.T) {
		b := newListsBench(t)
		id, _ := b.sentNewsletter("ada@example.test", "news")
		b.apply(returned(domain.SendReturnKindComplaint, id))
		blocked := b.blocks("ada@example.test")
		require.Contains(t, blocked, "complaint")
		b.apply(returned(domain.SendReturnKindDelivered, id))
		_, err := b.repo.Subscribe(context.Background(), b.id, domain.SendSubscribe{Contact: b.ada.ID, ListID: "news", Confirmed: true})
		require.NoError(t, err)
		assert.Equal(t, blocked, b.blocks("ada@example.test"))
		_, status := b.sentNewsletter("ada@example.test", "news")
		assert.Equal(t, "skipped:complaint", status)
	})
}

// Requirements: SEND-027.
func TestReplyAfterAnAddressChangeStopsTheJourneyOfTheRecipient(t *testing.T) {
	b := newReplyBench(t, emailStep("first", "wait"), delayStep("wait", ""))
	b.tick(b.newExecutor(b.admission))
	b.marketingAttempt()
	first := b.emailOf("first")
	require.Equal(t, "sent", b.status(first))
	mustExec(t, b.db, `UPDATE contacts SET email = 'ada@new.test' WHERE email = 'ada@example.test'`)
	holder := b.addContact("ada@example.test", "Grace")
	mustExec(t, b.db, `INSERT INTO contact_automations (id, automation_id, contact_id, current_node_id, status, entered_at, scheduled_at)
		VALUES ('other', 'auto', $1, 'wait', 'active', clock_timestamp() - INTERVAL '1 minute', clock_timestamp() + INTERVAL '1 hour')`, holder.ID)

	b.apply(replied(first))
	b.applyEffects()
	assert.Equal(t, []string{"journey:exited:replied", "other:active"}, b.journeys(), "who has the address now replied to nothing")
}

// Requirements: SEND-022.
func TestAddressChangeAfterAnAttemptErasesTheContentOfTheEmail(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	b.transactional.onMessage(answers("451 4.3.0 later"))
	send := order("ada@example.test", "")
	send.EmailOptions.CC = []string{"grace@example.test"}
	id := b.send(send)
	b.attempt()
	require.Equal(t, "pending", b.status(id))
	content := func() string {
		return queryString(t, b.db, `SELECT contact_email || ' ' || message_data::text || ' ' || COALESCE(channel_options::text, 'none') || ' ' || COALESCE(attachments::text, 'none') FROM message_history WHERE id = $1`, id)
	}
	require.Contains(t, content(), "ada@example.test")
	require.Contains(t, content(), "grace@example.test")
	require.Contains(t, content(), "42", "the data of the order")

	b.transactional.onMessage(nil)
	mustExec(t, b.db, `UPDATE contacts SET email = 'other@example.test'`)
	b.makeDue()
	b.attempt()
	assert.Equal(t, "skipped:address_changed", b.status(id))
	assert.Len(t, b.transactional.received(), 1, "only the first attempt called the provider")
	assert.Equal(t, "DELETED_EMAIL {} none none", content())
	b.requireConsistent()
}

// Requirements: SEND-028, SEND-124.
func TestDeliveryWithEventsThatCannotBeAppliedKeepsTheOthers(t *testing.T) {
	setup := func(t *testing.T) (b *sendingBench, ids map[string]string) {
		b, ids = newSendingBench(t), map[string]string{}
		b.addNotification("order")
		for _, name := range []string{"ada", "grace", "eve"} {
			ids[name] = b.sentOrder(name + "@example.test")
		}
		b.receivesFrom(domain.EmailProviderKindSendGrid, "")
		return b, ids
	}
	t.Run("unknown and unreadable ones", func(t *testing.T) {
		b, ids := setup(t)
		returns, deliver := b.openProviderRoute()
		assert.Equal(t, http.StatusOK, deliver(nil, sendGridDelivery(
			sendGridEvent("ada@example.test", ids["ada"], nil),
			sendGridEvent("eve@example.test", ids["eve"], map[string]any{"event": "something_new"}),
			`42`, `{"event": ["bounce"]}`,
			sendGridEvent("grace@example.test", ids["grace"], nil),
		)))
		assert.Equal(t, "hard_bounce:provider_webhook", b.blocks("ada@example.test"))
		assert.Equal(t, "hard_bounce:provider_webhook", b.blocks("grace@example.test"))
		assert.Empty(t, b.blocks("eve@example.test"))
		assert.Zero(t, returns.Discarded())
	})
	t.Run("one that fails each time", func(t *testing.T) {
		b, ids := setup(t)
		returns, deliver := b.openProviderRoute()
		mustExec(t, b.db, `CREATE FUNCTION refuse_return() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'never'; END $$`)
		mustExec(t, b.db, `CREATE TRIGGER refuse_return BEFORE UPDATE ON message_history FOR EACH ROW WHEN (NEW.id = '`+ids["eve"]+`') EXECUTE FUNCTION refuse_return()`)
		assert.Equal(t, http.StatusOK, deliver(nil, sendGridDelivery(
			sendGridEvent("ada@example.test", ids["ada"], nil), sendGridEvent("eve@example.test", ids["eve"], nil), sendGridEvent("grace@example.test", ids["grace"], nil),
		)), "the provider is not asked to send it again for nothing")
		assert.Equal(t, "hard_bounce:provider_webhook", b.blocks("ada@example.test"))
		assert.Equal(t, "hard_bounce:provider_webhook", b.blocks("grace@example.test"))
		assert.Empty(t, b.blocks("eve@example.test"), "it is lost, all of it")
		assert.EqualValues(t, 1, returns.Discarded(), "and counted")
	})
}

// Requirements: SEND-082.
func TestDatabaseLostDuringTheLastCheckSendsNothing(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	id := b.send(order("ada@example.test", ""))
	release := b.holdLock(`SELECT 1 FROM contacts FOR UPDATE`)
	attempt := inBackground(t, "the attempt", func() { b.attempt() })
	b.waitForLockWaiters(1)
	require.Equal(t, 1, queryInt(t, b.db, `SELECT count(pg_terminate_backend(pid)) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`), "the connection of the check")
	release()
	attempt()
	assert.Empty(t, b.transactional.received())
	assert.Equal(t, "pending", b.status(id))

	b.makeDue()
	b.attempt()
	assert.Equal(t, "sent", b.status(id))
	assert.Len(t, b.transactional.received(), 1)
	b.requireConsistent()
}

// Requirements: SEND-094.
func TestSendGridDeliverySignedByAnotherKeyIsRefused(t *testing.T) {
	newKey := func() *ecdsa.PrivateKey {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		require.NoError(t, err)
		return key
	}
	signed := func(key *ecdsa.PrivateKey, body string) map[string]string {
		at := strconv.FormatInt(time.Now().Unix(), 10)
		digest := sha256.Sum256([]byte(at + body))
		signature, err := ecdsa.SignASN1(rand.Reader, key, digest[:])
		require.NoError(t, err)
		return map[string]string{"X-Twilio-Email-Event-Webhook-Timestamp": at, "X-Twilio-Email-Event-Webhook-Signature": base64.StdEncoding.EncodeToString(signature)}
	}
	key, other := newKey(), newKey()
	public, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	require.NoError(t, err)

	b := newSendingBench(t)
	b.addNotification("order")
	id := b.sentOrder("ada@example.test")
	b.receivesFrom(domain.EmailProviderKindSendGrid, base64.StdEncoding.EncodeToString(public))
	_, deliver := b.openProviderRoute()
	body := sendGridDelivery(sendGridEvent("ada@example.test", id, nil))
	for name, headers := range map[string]map[string]string{
		"another key": signed(other, body), "another body": signed(key, body+" "), "no signature": nil,
	} {
		assert.Equal(t, http.StatusUnauthorized, deliver(headers, body), name)
		assert.Empty(t, b.blocks("ada@example.test"), name)
		assert.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM provider_events`), name)
	}
	assert.Equal(t, http.StatusOK, deliver(signed(key, body), body))
	assert.Equal(t, "hard_bounce:provider_webhook", b.blocks("ada@example.test"))
}

// Requirements: SEND-118.
func TestJourneyInterruptedAfterItsWebhookCallsItAgainAndWritesOnce(t *testing.T) {
	b := newSendingBench(t)
	called := newBarrier(t, "the webhook")
	called.open()
	url, calls := slowWebhook(t, called)
	b.addAutomation(domain.TemplateCategoryMarketing,
		step("hook", domain.NodeTypeWebhook, "mail", map[string]interface{}{"url": url}), emailStep("mail", "wait"), delayStep("wait", ""))
	b.enrol(b.addContact("ada@example.test", "Ada"), "hook")
	repair := b.breakWrites("contact_automations", "UPDATE", `NEW.current_node_id = 'mail'`)
	executor := b.newExecutor(b.admission)
	b.tick(executor)
	require.EqualValues(t, 1, calls.Load())
	require.Equal(t, "hook/active", b.journey(), "the call is not written")
	require.Zero(t, b.requests())
	repair()

	b.journeyDue()
	b.tick(executor)
	assert.EqualValues(t, 2, calls.Load())
	assert.Equal(t, 1, b.requests())
	b.marketingAttempt()
	assert.Len(t, b.marketing.received(), 1)
	b.requireConsistent()
}

// What changes once an email may leave does not stop it. It stops the next one.
//
// Requirements: SEND-122.
func TestRefusalDuringTheCallToTheProviderStopsTheNextEmail(t *testing.T) {
	for name, tt := range map[string]struct {
		change func(b *listsBench, messageID string)
		next   string
	}{
		"an address change": {func(b *listsBench, _ string) { b.rename("ada@example.test", "ada@new.test") }, "skipped:address_changed"},
		"an unsubscribe":    {func(b *listsBench, id string) { b.unsubscribe("ada@example.test", id, "news") }, "skipped:unsubscribed"},
		"a complaint": {func(b *listsBench, _ string) { b.suppress("ada@example.test", domain.SuppressionCauseComplaint) },
			"skipped:complaint"},
	} {
		t.Run(name, func(t *testing.T) {
			b := newListsBench(t)
			b.newsletter("ada@example.test", "news")
			b.newsletter("ada@example.test", "news")
			leaving := newBarrier(t, "the call to the provider")
			hookAttempts(t, sending.AttemptHooks{BeforeTransmit: leaving.hook})
			first := b.claim(domain.SendRoleMarketing, "mkt")
			attempt := inBackground(t, "the attempt", func() { b.run(first) })
			leaving.wait()
			tt.change(b, first.Request.ID)
			require.Empty(t, b.marketing.received())
			leaving.open()
			attempt()
			assert.Equal(t, "sent", b.status(first.Request.ID))
			require.Len(t, b.marketing.received(), 1)
			assert.Equal(t, []string{"ada@example.test"}, b.marketing.received()[0].Recipients)

			second := b.claim(domain.SendRoleMarketing, "mkt")
			b.run(second)
			assert.Equal(t, tt.next, b.status(second.Request.ID))
			assert.Len(t, b.marketing.received(), 1)
			b.requireConsistent()
		})
	}
}

// The address changes in a transaction that stays open longer than the unsubscribe waits. The refusal then
// stays at the address of the link, and the same link works for the new one once the change is written.
//
// Requirements: SEND-126.
func TestUnsubscribeDuringALongAddressChangeStaysAtTheOldAddress(t *testing.T) {
	b := newListsBench(t)
	id, _ := b.sentNewsletter("ada@example.test", "news")
	release := b.holdLock(`UPDATE contacts SET email = 'ada@new.test' WHERE email = 'ada@example.test'`)
	unsubscribed := inBackground(t, "the unsubscribe", func() { assert.Empty(t, b.unsubscribe("ada@example.test", id, "news")) })
	b.waitForLockWaiters(1)
	unsubscribed()
	release()
	assert.Equal(t, "news=unsubscribed", b.kept("ada@example.test"))
	assert.Equal(t, "news=active promo=active", b.on("ada@new.test"))
	assert.True(t, b.receives("ada@new.test", "news"), "the refusal is lost for the contact")

	b.unsubscribe("ada@example.test", id, "news")
	assert.Equal(t, "news=unsubscribed promo=active", b.on("ada@new.test"))
	assert.False(t, b.receives("ada@new.test", "news"))
}

// The previous engine did not write when somebody subscribed again. An older refusal that comes back wins
// over that subscription, and over none that the engine wrote.
//
// Requirements: SEND-127.
func TestRefusalDeliveredAgainAfterTheUpgradeUndoesOnlyAnOldSubscription(t *testing.T) {
	b := newListsBench(t)
	mustExec(t, b.db, `INSERT INTO message_history (id, contact_email, contact_id, list_id, template_id, template_version, channel, message_data, sent_at, created_at, updated_at)
		VALUES ('old', 'ada@example.test', $1, 'news', 'tpl', 1, 'email', '{}', NOW() - interval '1 day', NOW(), NOW())`, b.ada.ID)
	b.receivesFrom(domain.EmailProviderKindMailjet, "")
	deliver := b.webhooks(time.Minute)
	refusal := func(ago time.Duration) string {
		return fmt.Sprintf(`{"event":"unsub","time":%d,"MessageID":42,"email":"ada@example.test","CustomID":"old"}`, time.Now().Add(-ago).Unix())
	}
	// She unsubscribed an hour ago, then subscribed again, both with the previous engine.
	stored := refusal(time.Hour)
	mustExec(t, b.db, `UPDATE contact_lists SET status = 'unsubscribed', updated_at = NOW() - INTERVAL '1 hour' WHERE list_id = 'news'`)
	require.NoError(t, b.newListService().SubscribeToLists(context.Background(), &domain.SubscribeToListsRequest{
		WorkspaceID: b.id, ListIDs: []string{"news"}, Contact: domain.Contact{Email: "ada@example.test", EmailHMAC: domain.ComputeEmailHMAC("ada@example.test", newsletterSecret)},
	}, false))
	require.Equal(t, "news=active promo=active", b.on("ada@example.test"))
	require.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM contact_lists WHERE resubscribed_at IS NOT NULL`))

	require.Equal(t, http.StatusOK, deliver(stored))
	assert.Equal(t, "news=unsubscribed promo=active", b.on("ada@example.test"), "it is undone")

	require.NoError(t, b.subscribes("ada@example.test", "news"))
	for _, again := range []string{stored, refusal(30 * time.Minute)} {
		require.Equal(t, http.StatusOK, deliver(again))
		assert.Equal(t, "news=active promo=active", b.on("ada@example.test"), "the new engine knows it is newer")
	}
	assert.True(t, b.receives("ada@example.test", "news"))
}
