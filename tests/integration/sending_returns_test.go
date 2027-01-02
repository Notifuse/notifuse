//go:build integration

package integration

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/repository"
	"github.com/Notifuse/notifuse/internal/service/sending"
)

// listen subscribes an outgoing webhook to every event of the emails.
func (b *sendingBench) listen() {
	b.t.Helper()
	mustExec(b.t, b.db, `INSERT INTO webhook_subscriptions (id, name, url, secret, enabled, settings) VALUES ('listener', 'Hook', 'https://hook.test', 's', true,
		'{"event_types": ["email.sent", "email.failed", "email.expired", "email.delivered", "email.bounced", "email.complained", "email.opened", "email.clicked", "email.unsubscribed"]}')`)
}

// sentOrder returns an email that its provider took, and whose effects are applied.
func (b *sendingBench) sentOrder(address string) string {
	b.t.Helper()
	id := b.send(order(address, ""))
	b.attempt()
	require.Equal(b.t, "sent", b.status(id))
	b.applyEffects()
	return id
}

func (b *sendingBench) contactID(address string) string {
	b.t.Helper()
	return queryString(b.t, b.db, `SELECT id FROM contacts WHERE email = $1`, address)
}

// returned is an event about an email sent to ada@example.test, that happened now.
func returned(kind domain.SendReturnKind, messageID string) domain.SendReturn {
	return domain.SendReturn{
		Kind: kind, EventID: uuid.NewString(), IntegrationID: "tx", MessageID: messageID, Address: "ada@example.test", At: time.Now(), Detail: "550 5.1.1 unknown",
	}
}

// apply applies an event for the first time.
func (b *sendingBench) apply(event domain.SendReturn) {
	b.t.Helper()
	outcome, err := b.repo.ApplyReturn(context.Background(), b.id, event)
	require.NoError(b.t, err)
	require.Equal(b.t, domain.SendReturnApplied, outcome)
}

func (b *sendingBench) deliveryState(messageID string) string {
	b.t.Helper()
	return queryString(b.t, b.db, `SELECT COALESCE(delivery_state, '') FROM message_history WHERE id = $1`, messageID)
}

// told returns how many times each event of an email is in the timeline and in the webhooks.
func (b *sendingBench) told(messageID string) string {
	b.t.Helper()
	return queryString(b.t, b.db, `SELECT COALESCE(string_agg(event || '=' || times, ' ' ORDER BY event), '') FROM (
		SELECT 'timeline ' || kind AS event, count(*) AS times FROM contact_timeline WHERE entity_id = $1 GROUP BY kind
		UNION ALL SELECT 'webhook ' || event_type, count(*) FROM webhook_deliveries WHERE payload->>'message_id' = $1 GROUP BY event_type) t`, messageID)
}

// Requirements: SEND-086, SEND-111.
func TestSameEventDeliveredTwiceAtOnceAppliesOnce(t *testing.T) {
	for name, undone := range map[string]bool{"the first is kept": false, "the first is undone": true} {
		t.Run(name, func(t *testing.T) {
			b := newSendingBench(t)
			b.listen()
			b.addNotification("order")
			id := b.sentOrder("ada@example.test")
			event := returned(domain.SendReturnKindHardBounce, id)

			written := newBarrier(t, "the end of the first delivery")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			repository.SetSendingHooks(&repository.SendingHooks{BeforeReturnCommit: written.hook})
			var outcomes [2]domain.SendReturnOutcome
			var errs [2]error
			first := inBackground(t, "the first delivery", func() { outcomes[0], errs[0] = b.repo.ApplyReturn(ctx, b.id, event) })
			written.wait()
			repository.SetSendingHooks(nil)
			second := inBackground(t, "the second delivery", func() { outcomes[1], errs[1] = b.repo.ApplyReturn(context.Background(), b.id, event) })
			b.waitForLockWaiters(1)
			if undone {
				cancel()
			}
			written.open()
			first()
			second()

			require.NoError(t, errs[1])
			if undone {
				require.ErrorIs(t, errs[0], domain.ErrSendReturnRetry)
				assert.Equal(t, domain.SendReturnApplied, outcomes[1])
			} else {
				require.NoError(t, errs[0])
				assert.Equal(t, domain.SendReturnKnown, outcomes[1])
			}
			b.applyEffects()
			assert.Equal(t, "timeline email.bounced=1 timeline email.sent=1 timeline email.updated=1 webhook email.bounced=1 webhook email.sent=1", b.told(id))
			assert.Equal(t, "hard_bounce:provider_webhook", b.blocks("ada@example.test"))
			b.requireConsistent()
		})
	}
}

func TestReturnDuringContactErasureWritesNothing(t *testing.T) {
	t.Run("the erasure first", func(t *testing.T) {
		b := newSendingBench(t)
		b.addNotification("order")
		id := b.sentOrder("ada@example.test")
		found := newBarrier(t, "the locks of the return")
		repository.SetSendingHooks(&repository.SendingHooks{BeforeReturnLocks: found.hook})
		var outcome domain.SendReturnOutcome
		var failure error
		applied := inBackground(t, "the return", func() {
			outcome, failure = b.repo.ApplyReturn(context.Background(), b.id, returned(domain.SendReturnKindComplaint, id))
		})
		found.wait()
		repository.SetSendingHooks(nil)
		b.eraseContact(b.contactID("ada@example.test"))
		found.open()
		applied()
		require.NoError(t, failure)
		assert.Equal(t, domain.SendReturnErased, outcome)
		assert.Equal(t, "none", b.deliveryState(id))
		assert.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM outbox`))
		assert.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM suppressions`))
		assert.Empty(t, queryStrings(t, b.db, `SELECT id FROM message_history m WHERE to_jsonb(m)::text LIKE '%5.1.1%'`))
	})
	t.Run("the return first", func(t *testing.T) {
		b := newSendingBench(t)
		b.addNotification("order")
		id := b.sentOrder("ada@example.test")
		contactID := b.contactID("ada@example.test")
		written := newBarrier(t, "the end of the return")
		repository.SetSendingHooks(&repository.SendingHooks{BeforeReturnCommit: written.hook})
		applied := inBackground(t, "the return", func() {
			_, err := b.repo.ApplyReturn(context.Background(), b.id, returned(domain.SendReturnKindHardBounce, id))
			assert.NoError(t, err)
		})
		written.wait()
		erased := inBackground(t, "the erasure", func() { b.eraseContact(contactID) })
		b.waitForLockWaiters(1)
		written.open()
		applied()
		erased()
		b.applyEffects()
		assert.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM outbox WHERE contact_id IS NOT NULL`))
		assert.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM contact_timeline WHERE entity_id = $1`, id))
		assert.Empty(t, queryStrings(t, b.db, `SELECT id FROM message_history m WHERE to_jsonb(m)::text LIKE '%5.1.1%'`))
		assert.Equal(t, "hard_bounce:provider_webhook", b.blocks("ada@example.test"), "the refusal of the address stays")
	})
}

// Requirements: SEND-087.
func TestDeliveredAfterABounceKeepsTheBounce(t *testing.T) {
	kinds := []domain.SendReturnKind{domain.SendReturnKindSoftBounce, domain.SendReturnKindDelivered, domain.SendReturnKindHardBounce, domain.SendReturnKindComplaint}
	states := []string{"soft_bounced", "delivered", "hard_bounced", "complained"}
	entries := []string{"", "email.delivered", "email.bounced", "email.complained"}
	b := newSendingBench(t)
	b.listen()
	b.addNotification("order")
	for i, first := range kinds {
		for j, second := range kinds {
			t.Run(fmt.Sprintf("%s then %s", first, second), func(t *testing.T) {
				address := fmt.Sprintf("ada%d%d@example.test", i, j)
				id := b.sentOrder(address)
				for _, kind := range []domain.SendReturnKind{first, second} {
					event := returned(kind, id)
					event.Address = address
					b.apply(event)
				}
				b.applyEffects()
				assert.Equal(t, states[max(i, j)], b.deliveryState(id))
				for k, entry := range entries {
					if entry == "" {
						continue
					}
					want := 0
					if k == i || k == j {
						want = 1
					}
					assert.Equal(t, want, queryInt(t, b.db, `SELECT count(*) FROM webhook_deliveries WHERE event_type = $1 AND payload->>'message_id' = $2`, entry, id), entry)
				}
				if i == 0 && j == 1 || i == 1 && j == 0 {
					assert.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM soft_bounces WHERE message_id = $1`, id), "put off, then delivered")
				}
			})
		}
	}
	b.requireConsistent()
}

// Requirements: SEND-087.
func TestReturnsOfAnEmailOfThePreviousEngine(t *testing.T) {
	b := newSendingBench(t)
	b.listen()
	contact := b.addContact("ada@example.test", "Ada")
	old := func(id, complainedAt string) {
		mustExec(t, b.db, `INSERT INTO message_history (id, contact_email, contact_id, template_id, template_version, channel, message_data, sent_at, complained_at, created_at, updated_at)
			VALUES ($1, 'ada@example.test', $2, 'order', 1, 'email', '{}', NOW(), NULLIF($3, '')::timestamptz, NOW(), NOW())`, id, contact.ID, complainedAt)
	}
	old("complained", "2026-12-01T10:00:00Z")
	b.apply(returned(domain.SendReturnKindDelivered, "complained"))
	assert.Equal(t, "complained", b.deliveryState("complained"))
	old("plain", "")
	b.apply(returned(domain.SendReturnKindHardBounce, "plain"))
	assert.Equal(t, "hard_bounced", b.deliveryState("plain"))
	b.applyEffects()
	assert.Equal(t, "timeline email.updated=1 webhook email.delivered=1", b.told("complained"))
	assert.Equal(t, "timeline email.bounced=1 timeline email.updated=1 webhook email.bounced=1", b.told("plain"))
	assert.Equal(t, 2, queryInt(t, b.db, `SELECT count(*) FROM message_history WHERE status IS NULL`), "their status stays empty")

	mustExec(t, b.db, `INSERT INTO message_history (id, contact_email, template_id, template_version, channel, message_data, sent_at, created_at, updated_at)
		VALUES ('nobody', 'ada@example.test', 'order', 1, 'email', '{}', NOW(), NOW(), NOW())`)
	b.apply(returned(domain.SendReturnKindDelivered, "nobody"))
	b.applyEffects()
	assert.Equal(t, "webhook email.delivered=1", b.told("nobody"), "it was not sent to a contact")
}

// Requirements: SEND-029, SEND-030, SEND-088.
func TestFiveSoftBouncesInAnyOrderBlockMarketing(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	var ids []string
	for range 6 {
		ids = append(ids, b.sentOrder("ada@example.test"))
	}
	start := time.Now().Add(-time.Hour)
	bounce := func(email, minute int) domain.SendReturn {
		event := returned(domain.SendReturnKindSoftBounce, ids[email])
		event.At = start.Add(time.Duration(minute) * time.Minute)
		return event
	}
	for email, minute := range []int{4, 1, 3, 0} {
		event := bounce(email, minute)
		b.apply(event)
		b.apply(bounce(email, minute+10))
		outcome, err := b.repo.ApplyReturn(context.Background(), b.id, event)
		require.NoError(t, err)
		require.Equal(t, domain.SendReturnKnown, outcome)
		assert.Empty(t, b.blocks("ada@example.test"))
	}
	b.apply(bounce(4, 2))
	assert.Equal(t, "soft_bounce:soft_bounce_threshold", b.blocks("ada@example.test"))
	assert.Equal(t, 5, queryInt(t, b.db, `SELECT count(*) FROM soft_bounces`))

	// A delivery that comes late, but happened between them, leaves too few of them.
	delivery := returned(domain.SendReturnKindDelivered, ids[5])
	delivery.At = start.Add(90 * time.Second)
	b.apply(delivery)
	assert.Empty(t, b.blocks("ada@example.test"))
	assert.Equal(t, "soft_bounce_recount", queryString(t, b.db, `SELECT lifted_origin FROM suppressions`))
	assert.Equal(t, 3, queryInt(t, b.db, `SELECT count(*) FROM soft_bounces`))
}

// The upgrade blocks addresses whose bounces it does not all know: what reached them before says nothing.
//
// Requirements: SEND-030, SEND-088.
func TestOlderDeliveryKeepsABlockMadeByTheUpgrade(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	older, newer := b.sentOrder("ada@example.test"), b.sentOrder("ada@example.test")
	blockedAt := time.Now().Add(-time.Hour)
	mustExec(t, b.db, `INSERT INTO suppressions (address_hash, cause, active, suppressed_at, origin) VALUES (contact_opt_out_hash('ada@example.test'), 'soft_bounce', true, $1, 'migration')`, blockedAt)
	mustExec(t, b.db, `INSERT INTO soft_bounces (address_hash, message_id, bounced_at) VALUES (contact_opt_out_hash('ada@example.test'), 'known', $1)`, blockedAt)

	delivery := returned(domain.SendReturnKindDelivered, older)
	delivery.At = blockedAt.Add(-time.Minute)
	b.apply(delivery)
	assert.Equal(t, "soft_bounce:migration", b.blocks("ada@example.test"))
	delivery = returned(domain.SendReturnKindDelivered, newer)
	delivery.At = blockedAt.Add(time.Minute)
	b.apply(delivery)
	assert.Empty(t, b.blocks("ada@example.test"))
	assert.Equal(t, "transactional_delivery", queryString(t, b.db, `SELECT lifted_origin FROM suppressions`))
}

// Requirements: SEND-029.
func TestTwoServersCountTheFifthSoftBounce(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	var ids []string
	for range 5 {
		ids = append(ids, b.sentOrder("ada@example.test"))
	}
	for _, id := range ids[:3] {
		b.apply(returned(domain.SendReturnKindSoftBounce, id))
	}
	written := newBarrier(t, "the end of the fourth")
	repository.SetSendingHooks(&repository.SendingHooks{BeforeReturnCommit: written.hook})
	fourth := inBackground(t, "the fourth", func() {
		_, err := b.repo.ApplyReturn(context.Background(), b.id, returned(domain.SendReturnKindSoftBounce, ids[3]))
		assert.NoError(t, err)
	})
	written.wait()
	repository.SetSendingHooks(nil)
	fifth := inBackground(t, "the fifth", func() {
		_, err := b.repo.ApplyReturn(context.Background(), b.id, returned(domain.SendReturnKindSoftBounce, ids[4]))
		assert.NoError(t, err)
	})
	b.waitForLockWaiters(1)
	written.open()
	fourth()
	fifth()
	assert.Equal(t, "soft_bounce:soft_bounce_threshold", b.blocks("ada@example.test"))
}

// Requirements: SEND-024.
func TestLiftDuringAnOlderBounceKeepsTheAddressOpen(t *testing.T) {
	for _, liftFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("lift first %t", liftFirst), func(t *testing.T) {
			b := newSendingBench(t)
			b.addNotification("order")
			id := b.sentOrder("ada@example.test")
			b.suppress("ada@example.test", domain.SuppressionCauseComplaint)
			b.suppress("ada@example.test", domain.SuppressionCauseHardBounce)
			bounce := returned(domain.SendReturnKindHardBounce, id)
			bounce.At = time.Now().Add(-time.Minute)
			at := newBarrier(t, "the bounce")
			hooks := &repository.SendingHooks{BeforeReturnCommit: at.hook}
			if liftFirst {
				hooks = &repository.SendingHooks{BeforeReturnLocks: at.hook}
			}
			repository.SetSendingHooks(hooks)
			applied := inBackground(t, "the bounce", func() {
				_, err := b.repo.ApplyReturn(context.Background(), b.id, bounce)
				assert.NoError(t, err)
			})
			at.wait()
			repository.SetSendingHooks(nil)
			if liftFirst {
				assert.True(t, b.lift("ada@example.test", domain.SuppressionCauseHardBounce))
				at.open()
			} else {
				lifted := inBackground(t, "the lift", func() { assert.True(t, b.lift("ada@example.test", domain.SuppressionCauseHardBounce)) })
				b.waitForLockWaiters(1)
				at.open()
				lifted()
			}
			applied()
			assert.Equal(t, "complaint:provider_webhook", b.blocks("ada@example.test"), "the other cause stays")
			assert.Equal(t, "hard_bounced", b.deliveryState(id))
			b.apply(returned(domain.SendReturnKindHardBounce, id))
			assert.Equal(t, "complaint:provider_webhook,hard_bounce:provider_webhook", b.blocks("ada@example.test"), "a new bounce counts")
		})
	}
}

// Requirements: SEND-024, SEND-030.
func TestLiftOfAComplaintKeepsTheSoftBounces(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	var ids []string
	for range 5 {
		ids = append(ids, b.sentOrder("ada@example.test"))
	}
	for _, id := range ids[:4] {
		b.apply(returned(domain.SendReturnKindSoftBounce, id))
	}
	b.suppress("ada@example.test", domain.SuppressionCauseComplaint)
	assert.True(t, b.lift("ada@example.test", domain.SuppressionCauseComplaint))
	b.apply(returned(domain.SendReturnKindSoftBounce, ids[4]))
	assert.Equal(t, "soft_bounce:soft_bounce_threshold", b.blocks("ada@example.test"))
	assert.True(t, b.lift("ada@example.test", domain.SuppressionCauseSoftBounce))
	assert.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM soft_bounces`))
}

// Requirements: SEND-088.
func TestFutureDatedEventNeitherLiftsNorKeepsABlock(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	id, other := b.sentOrder("ada@example.test"), b.sentOrder("ada@example.test")
	b.suppress("ada@example.test", domain.SuppressionCauseSoftBounce)
	for _, at := range []time.Time{{}, time.Now().Add(24 * time.Hour)} {
		delivery := returned(domain.SendReturnKindDelivered, id)
		delivery.At = at
		b.apply(delivery)
		assert.Equal(t, "soft_bounce:provider_webhook", b.blocks("ada@example.test"))
	}
	bounce := returned(domain.SendReturnKindHardBounce, other)
	bounce.At = time.Now().Add(24 * time.Hour)
	b.apply(bounce)
	assert.Equal(t, "hard_bounce:provider_webhook,soft_bounce:provider_webhook", b.blocks("ada@example.test"))
	assert.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM message_history WHERE delivered_at > NOW() OR bounced_at > NOW()`))
	assert.True(t, b.lift("ada@example.test", domain.SuppressionCauseHardBounce))
	again := returned(domain.SendReturnKindHardBounce, other)
	again.At = time.Now().Add(-time.Minute)
	b.apply(again)
	assert.Equal(t, "soft_bounce:provider_webhook", b.blocks("ada@example.test"), "the lift was not hidden by a date to come")

	b.apply(returned(domain.SendReturnKindDelivered, other))
	assert.Empty(t, b.blocks("ada@example.test"), "a transactional email arrived")
	assert.Equal(t, "transactional_delivery", queryString(t, b.db, `SELECT lifted_origin FROM suppressions WHERE cause = 'soft_bounce'`))
}

// Requirements: SEND-175, SEND-178.
func TestReturnBeforeTheConclusionKeepsTheProviderIdentifiers(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	id := b.send(order("ada@example.test", ""))
	answered := newBarrier(t, "the answer of the provider")
	sending.SetAttemptHooks(&sending.AttemptHooks{AfterTransmit: answered.hook})
	attempt := inBackground(t, "the attempt", func() { b.attempt() })
	answered.wait()
	event := returned(domain.SendReturnKindDelivered, id)
	event.At = time.Now().Add(-time.Minute)
	event.ProviderMessageID = "told-by-the-event"
	b.apply(event)
	assert.Equal(t, "sent", b.status(id))
	header := queryString(t, b.db, `SELECT smtp_message_id FROM message_history WHERE id = $1`, id)
	answered.open()
	attempt()
	assert.Equal(t, "tx told-by-the-event "+header, queryString(t, b.db, `SELECT integration_id || ' ' || provider_message_id || ' ' || smtp_message_id FROM message_history WHERE id = $1`, id))
	assert.Equal(t, "delivered", b.deliveryState(id))
	assert.Equal(t, 1, queryInt(t, b.db, `SELECT count(*) FROM message_history WHERE id = $1 AND sent_at = delivered_at`, id), "it had left when it arrived")
	assert.Zero(t, b.requests())
	b.requireConsistent()

	// The identifier that only the answer has is written after the return.
	next := b.send(order("ada@example.test", ""))
	mustExec(t, b.db, `UPDATE message_history SET status = 'sent', smtp_message_id = NULL, integration_id = NULL, sent_at = NOW() WHERE id = $1`, next)
	claim := domain.SendClaim{Request: domain.SendRequest{ID: next}, IntegrationID: "tx"}
	claim.Request.ClaimToken = uuid.NewString()
	require.NoError(t, b.repo.Conclude(context.Background(), b.id, claim, domain.SendConclusion{Status: domain.MessageStatusSent, IntegrationID: "tx", SMTPMessageID: "0100-abc"}, nil))
	assert.Equal(t, "tx 0100-abc", queryString(t, b.db, `SELECT integration_id || ' ' || smtp_message_id FROM message_history WHERE id = $1`, next))
}

func TestRelaunchedEmailForgetsTheIntegrationThatFailed(t *testing.T) {
	integration := func(b *sendingBench, id string) string {
		return queryString(b.t, b.db, `SELECT COALESCE(integration_id, '') FROM message_history WHERE id = $1`, id)
	}
	relaunch := func(b *sendingBench, id string) {
		_, err := b.admission.Relaunch(context.Background(), b.id, id)
		require.NoError(b.t, err)
	}
	t.Run("refused", func(t *testing.T) {
		b := newSendingBench(t)
		b.addNotification("order")
		id := b.send(order("ada@example.test", "order-1"))
		b.transactional.onMessage(answers("554 5.6.0 not this content"))
		b.attempt()
		require.Equal(t, "failed:provider_refused", b.status(id))
		require.Equal(t, "tx", integration(b, id))
		relaunch(b, id)
		assert.Empty(t, integration(b, id))
		event := returned(domain.SendReturnKindDelivered, id)
		event.IntegrationID = "mkt"
		b.apply(event)
		assert.Equal(t, "sent", b.status(id))
		assert.Equal(t, "mkt", integration(b, id), "the one that tells it took the email")
	})
	t.Run("perhaps taken", func(t *testing.T) {
		b := newSendingBench(t)
		b.addNotification("order")
		id := b.failedOrder("order-1")
		relaunch(b, id)
		assert.Equal(t, "tx", integration(b, id), "every other attempt goes there")
	})
}

func TestReplayedMailgunTokenIsRefused(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	id := b.sentOrder("ada@example.test")
	token := func(event domain.SendReturn, token string) domain.SendReturn {
		event.TokenID = domain.SendReturnTokenID("tx", token)
		return event
	}
	apply := func(ctx context.Context, event domain.SendReturn) (domain.SendReturnOutcome, error) {
		return b.repo.ApplyReturn(ctx, b.id, event)
	}
	delivered := token(returned(domain.SendReturnKindDelivered, id), "one")

	// Undone, the first try leaves its token free.
	ctx, cancel := context.WithCancel(context.Background())
	repository.SetSendingHooks(&repository.SendingHooks{BeforeReturnCommit: func(context.Context, string) { cancel() }})
	_, err := apply(ctx, delivered)
	require.ErrorIs(t, err, domain.ErrSendReturnRetry)
	repository.SetSendingHooks(nil)
	assert.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM provider_events`))

	b.apply(delivered)
	outcome, err := apply(context.Background(), delivered)
	require.NoError(t, err)
	assert.Equal(t, domain.SendReturnKnown, outcome)

	forged := token(returned(domain.SendReturnKindComplaint, id), "one")
	_, err = apply(context.Background(), forged)
	require.ErrorIs(t, err, domain.ErrSendReturnTokenReused)
	assert.Empty(t, b.blocks("ada@example.test"))

	// A new token for a known event is used up too.
	outcome, err = apply(context.Background(), token(delivered, "two"))
	require.NoError(t, err)
	assert.Equal(t, domain.SendReturnKnown, outcome)
	_, err = apply(context.Background(), token(forged, "two"))
	require.ErrorIs(t, err, domain.ErrSendReturnTokenReused)
	assert.Equal(t, 3, queryInt(t, b.db, `SELECT count(*) FROM provider_events`))
	assert.Empty(t, queryStrings(t, b.db, `SELECT id FROM provider_events WHERE id::text LIKE '%one%'`))
}

// timelineOf returns the entries of an email that came back, without what differs between two runs.
func (b *sendingBench) timelineOf(messageID string) []string {
	return queryStrings(b.t, b.db, `SELECT operation || ' ' || entity_type || ' ' || kind || ' ' || changes::text FROM contact_timeline WHERE entity_id = $1 AND kind <> 'email.sent' ORDER BY 1`, messageID)
}

// Requirements: SEND-162.
func TestEveryReturnWritesItsTimelineAndWebhookOnce(t *testing.T) {
	b := newSendingBench(t)
	b.listen()
	b.addNotification("order")
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	const stamp = `"2026-12-01T10:00:00+00:00"`
	for kind, want := range map[domain.SendReturnKind]struct {
		webhook  string
		timeline []string
	}{
		domain.SendReturnKindDelivered: {"email.delivered", []string{
			`update message_history email.updated {"delivered_at": {"new": ` + stamp + `, "old": null}}`}},
		domain.SendReturnKindHardBounce: {"email.bounced", []string{
			`update message_history email.bounced {"bounced_at": {"new": ` + stamp + `, "old": null}}`,
			`update message_history email.updated {"status_info": {"new": "550 5.1.1 unknown", "old": null}}`}},
		domain.SendReturnKindComplaint: {"email.complained", []string{
			`update message_history email.complained {"complained_at": {"new": ` + stamp + `, "old": null}}`,
			`update message_history email.updated {"status_info": {"new": "550 5.1.1 unknown", "old": null}}`}},
		domain.SendReturnKindSoftBounce: {},
	} {
		t.Run(string(kind), func(t *testing.T) {
			address := strings.ReplaceAll(string(kind), "_", "") + "@example.test"
			id := b.sentOrder(address)
			for range 2 {
				event := returned(kind, id)
				event.Address, event.At = address, at
				b.apply(event)
			}
			// An effect whose worker stopped before its end is applied again.
			mustExec(t, b.db, `UPDATE outbox SET attempts = 1, claim_token = gen_random_uuid(), lease_until = NOW() - INTERVAL '1 second' WHERE done_at IS NULL`)
			b.applyEffects()
			assert.ElementsMatch(t, want.timeline, b.timelineOf(id))
			webhooks := queryStrings(t, b.db, `SELECT event_type || ' ' || (payload - 'contact_id' - 'message_id')::text FROM webhook_deliveries WHERE payload->>'message_id' = $1 AND event_type <> 'email.sent'`, id)
			if want.webhook == "" {
				assert.Empty(t, webhooks)
				return
			}
			assert.Equal(t, []string{want.webhook + ` {"cause": null, "email": "` + address + `", "channel": "email", "list_id": null, "external_id": null, "template_id": "order", ` +
				`"broadcast_id": null, "event_timestamp": ` + stamp + `}`}, webhooks)
		})
	}
	b.requireConsistent()
}

func TestReturnThatNobodyListensToWritesNoWebhook(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	id := b.sentOrder("ada@example.test")
	b.apply(returned(domain.SendReturnKindDelivered, id))
	assert.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM outbox WHERE kind = 'outgoing_webhook'`))
	assert.Equal(t, 1, queryInt(t, b.db, `SELECT count(*) FROM outbox WHERE payload->>'event' = 'delivered'`))
}
