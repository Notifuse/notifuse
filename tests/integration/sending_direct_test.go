//go:build integration

package integration

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/repository"
	"github.com/Notifuse/notifuse/internal/service/sending"
	"github.com/Notifuse/notifuse/pkg/dkim"
)

// Requirements: SEND-044, SEND-056, SEND-105, SEND-172.
func TestDirectSendIsStoredThenSentOnce(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	mustExec(t, b.db, `INSERT INTO webhook_subscriptions (id, name, url, secret, enabled, settings) VALUES ('hook', 'Hook', 'https://hook.test', 's', true, '{"event_types": ["email.sent"]}')`)
	send := order("ada@example.test", "order-1")
	id := b.send(send)
	assert.Equal(t, "pending", b.status(id))
	b.requireConsistent()

	b.attempt()
	assert.Equal(t, "sent", b.status(id))
	require.Len(t, b.transactional.received(), 1)
	assert.Empty(t, b.marketing.received())
	message := b.transactional.received()[0]
	assert.Equal(t, []string{"ada@example.test"}, message.Recipients)
	assert.Contains(t, message.Data, "Message-ID: <"+queryString(t, b.db, `SELECT smtp_message_id FROM message_history WHERE id = $1`, id)+">")
	assert.Equal(t, 0, b.requests())
	b.requireConsistent()

	b.applyEffects()
	assert.Equal(t, 1, queryInt(t, b.db, `SELECT count(*) FROM contact_timeline WHERE entity_id = $1 AND kind = 'email.sent'`, id))
	assert.Equal(t, 1, queryInt(t, b.db, `SELECT count(*) FROM webhook_deliveries WHERE event_type = 'email.sent' AND payload->>'message_id' = $1`, id))
	assert.Equal(t, id, b.send(send), "the key answers with the same email")
	assert.Equal(t, 0, b.requests())
}

// answer is what an admission returned to its caller.
type answer struct {
	result domain.DirectSendResult
	err    error
}

func (b *sendingBench) sendInBackground(ctx context.Context, admission *sending.Admission, send domain.DirectSend) (wait func() answer) {
	var got answer
	done := inBackground(b.t, "an admission", func() { got.result, got.err = admission.Send(ctx, send) })
	return func() answer {
		b.t.Helper()
		done()
		return got
	}
}

func named(send domain.DirectSend, firstName string) domain.DirectSend {
	send.Contact.FirstName = &domain.NullableString{String: firstName}
	return send
}

func (b *sendingBench) firstName(email string) string {
	b.t.Helper()
	return queryString(b.t, b.db, `SELECT COALESCE((SELECT first_name FROM contacts WHERE email = $1), 'nobody')`, email)
}

// The second call read that nobody held the key, then the first one was taken, and sent or
// about to be.
//
// Requirements: SEND-045, SEND-056, SEND-102.
func TestSecondCallDuringAcceptanceReturnsTheFirst(t *testing.T) {
	for _, committed := range []bool{true, false} {
		t.Run(fmt.Sprintf("sent before the second writes: %t", committed), func(t *testing.T) {
			b := newSendingBench(t)
			b.addNotification("order")
			b.addContact("ada@example.test", "Ada")
			building := newBarrier(t, "the build of the second call")
			second := b.sendInBackground(context.Background(), b.newAdmission(pausedBuilder{b.builder, building}, b.index, false),
				named(order("ada@example.test", "order-1"), "Grace"))
			building.wait()

			first := b.send(order("ada@example.test", "order-1"))
			claim := b.claimOrder()
			if committed {
				b.run(claim)
				require.Equal(t, "sent", b.status(first))
				building.open()
			} else {
				release := b.holdConclusions()
				attempt := inBackground(t, "the attempt", func() { b.run(claim) })
				b.waitForLockWaiters(1)
				building.open()
				b.waitForLockWaiters(2) // the second one waits for the history row of the first
				release()
				attempt()
			}
			got := second()
			require.NoError(t, got.err)
			assert.Equal(t, domain.DirectSendResult{MessageID: first, AlreadyKnown: true, Status: domain.MessageStatusSent}, got.result)
			assert.Equal(t, "sent", b.status(first))
			assert.Equal(t, "Ada", b.firstName("ada@example.test"), "the second call changes nothing")
			assert.Len(t, b.transactional.received(), 1)
			assert.Equal(t, 1, queryInt(t, b.db, `SELECT count(*) FROM message_history`))
			b.requireConsistent()
		})
	}
}

func TestTwoNewCallersForOneContactSendBoth(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	written := newBarrier(t, "the contact of the first call")
	repository.SetSendingHooks(&repository.SendingHooks{AfterContact: written.hook})
	first := b.sendInBackground(context.Background(), b.admission, order("new@example.test", "order-1"))
	written.wait()
	second := b.sendInBackground(context.Background(), b.admission, order("new@example.test", "order-2"))
	b.waitForLockWaiters(1)
	written.open()
	one, two := first(), second()
	require.NoError(t, one.err)
	require.NoError(t, two.err)
	assert.NotEqual(t, one.result.MessageID, two.result.MessageID)
	assert.Equal(t, 1, queryInt(t, b.db, `SELECT count(*) FROM contacts`))
	b.requireConsistent()

	b.attempt()
	b.attempt()
	assert.Len(t, b.transactional.received(), 2)
	b.requireConsistent()
}

// Requirements: SEND-102.
func TestTwoCallsWithTheSameKeySendOnce(t *testing.T) {
	for _, firstCommits := range []bool{true, false} {
		t.Run(fmt.Sprintf("the first commits: %t", firstCommits), func(t *testing.T) {
			b := newSendingBench(t)
			b.addNotification("order")
			b.addContact("grace@example.test", "Grace")
			written := newBarrier(t, "the end of the first admission")
			repository.SetSendingHooks(&repository.SendingHooks{BeforeAdmissionCommit: written.hook})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			first := b.sendInBackground(ctx, b.admission, named(order("ada@example.test", "order-1"), "Ada"))
			written.wait()
			// Another contact: the two calls only meet on the key.
			second := b.sendInBackground(context.Background(), b.admission, named(order("grace@example.test", "order-1"), "Changed"))
			b.waitForLockWaiters(1)
			if !firstCommits {
				cancel()
			}
			written.open()

			one, two := first(), second()
			require.NoError(t, two.err)
			if firstCommits {
				require.NoError(t, one.err)
				assert.Equal(t, domain.DirectSendResult{MessageID: one.result.MessageID, AlreadyKnown: true, Status: domain.MessageStatusPending}, two.result)
				assert.Equal(t, "Grace", b.firstName("grace@example.test"))
			} else {
				require.Error(t, one.err)
				assert.False(t, two.result.AlreadyKnown)
				assert.Equal(t, "Changed", b.firstName("grace@example.test"))
				assert.Equal(t, "nobody", b.firstName("ada@example.test"))
			}
			assert.Equal(t, 1, b.requests())
			b.requireConsistent()
		})
	}
}

// insertHistory writes an email of the history, as an earlier send left it.
func (b *sendingBench) insertHistory(id, key string, status interface{}) {
	b.t.Helper()
	mustExec(b.t, b.db, `INSERT INTO message_history (id, contact_email, external_id, channel, message_data, status, source_kind, failed_at, sent_at)
		VALUES ($1, 'ada@example.test', $2, 'email', '{}', $3::text, 'transactional', CASE WHEN $3::text = 'failed' THEN NOW() END, CASE WHEN $3::text = 'sent' THEN NOW() END)`, id, key, status)
}

// Requirements: SEND-045, SEND-165.
func TestFailedKeyCanBeUsedAgain(t *testing.T) {
	for status, free := range map[domain.MessageStatus]bool{
		domain.MessageStatusFailed: true, domain.MessageStatusExpired: true, domain.MessageStatusCancelled: true,
		domain.MessageStatusSent: false, domain.MessageStatusSkipped: false, domain.MessageStatusPending: false,
	} {
		t.Run(string(status), func(t *testing.T) {
			b := newSendingBench(t)
			b.addNotification("order")
			b.insertHistory("old", "order-1", string(status))
			result, err := b.admission.Send(context.Background(), order("ada@example.test", "order-1"))
			require.NoError(t, err)
			assert.Equal(t, !free, result.AlreadyKnown)
			if free {
				assert.NotEqual(t, "old", result.MessageID)
				b.attempt()
				assert.Equal(t, "sent", b.status(result.MessageID))
				assert.Equal(t, string(status), queryString(t, b.db, `SELECT status FROM message_history WHERE id = 'old'`))
				b.requireConsistent()
				return
			}
			assert.Equal(t, "old", result.MessageID)
			assert.Equal(t, 0, b.requests())
			assert.Equal(t, "nobody", b.firstName("ada@example.test"))
		})
	}
}

// Requirements: SEND-045.
func TestKeyFromPreviousEngineStaysTaken(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	b.insertHistory("old", "order-1", nil)
	mustExec(t, b.db, `UPDATE message_history SET failed_at = NOW() WHERE id = 'old'`)
	result, err := b.admission.Send(context.Background(), order("ada@example.test", "order-1"))
	require.NoError(t, err)
	assert.Equal(t, domain.DirectSendResult{MessageID: "old", AlreadyKnown: true}, result)
	assert.Equal(t, 0, b.requests())
}

// Requirements: SEND-005, SEND-179.
func TestDirectSendWithoutUsableDKIMKeySendsNothing(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	private, _, err := dkim.GenerateRSA2048()
	require.NoError(t, err)
	sealed, err := dkim.EncryptPrivateKey(private, sendingSecret)
	require.NoError(t, err)
	key := domain.DKIMKey{Domain: "acme.test", Selector: "nf1", Status: domain.DKIMKeyStatusPublished, EncryptedPrivateKey: sealed}
	b.change(func(w *domain.Workspace) { w.Settings.DKIMKeys = []domain.DKIMKey{key} })
	signed := b.send(order("ada@example.test", ""))
	b.attempt()
	require.Equal(t, "sent", b.status(signed))
	require.Len(t, b.transactional.received(), 1)
	assert.Contains(t, b.transactional.received()[0].Data, "DKIM-Signature:")

	other := b.addWorkspace("unsigned")
	other.addNotification("order")
	key.EncryptedPrivateKey = "unreadable"
	other.change(func(w *domain.Workspace) { w.Settings.DKIMKeys = []domain.DKIMKey{key} })
	unsigned := other.send(order("ada@example.test", ""))
	other.attempt()
	assert.Equal(t, "failed:build_error", other.status(unsigned))
	assert.Empty(t, other.transactional.received())
	other.requireConsistent()
}

// A lock held longer than the caller or the engine waits: the caller must come back, even though
// the database only says that the query was cancelled.
func TestDirectSendDuringALongLockIsBusy(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	b.addContact("ada@example.test", "Ada")
	release := b.holdLock(`SELECT 1 FROM contacts FOR UPDATE`)
	for name, timeout := range map[string]time.Duration{"the time of the caller": 2 * time.Second, "the time of the engine": time.Minute} {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		var err error
		call := inBackground(t, "the call", func() { _, err = b.admission.Send(ctx, order("ada@example.test", "")) })
		b.waitForLockWaiters(1)
		call()
		cancel()
		assert.ErrorIs(t, err, domain.ErrSendingBusy, name)
	}
	release()
	assert.Zero(t, b.requests())
	b.send(order("ada@example.test", ""))
	b.requireConsistent()
}

// failedOrder returns an email that failed after an attempt whose answer was lost.
func (b *sendingBench) failedOrder(key string) string {
	b.t.Helper()
	id := b.send(order("ada@example.test", key))
	mustExec(b.t, b.db, `UPDATE send_requests SET max_attempts = 1 WHERE id = $1`, id)
	b.transactional.onMessage(func(relayMessage) string { return "" })
	b.attempt()
	b.transactional.onMessage(nil)
	require.Equal(b.t, "failed:max_attempts_exhausted", b.status(id))
	require.Equal(b.t, "true tx", queryString(b.t, b.db, `SELECT ambiguous_seen || ' ' || integration_id FROM message_history WHERE id = $1`, id))
	return id
}

func requireRelaunchRefused(t *testing.T, err error, reason string) {
	t.Helper()
	var refused *domain.ErrRelaunchRefused
	require.ErrorAs(t, err, &refused)
	assert.Equal(t, reason, refused.Reason)
}

// learnAcceptance applies a return that only proves that the email was taken.
func (b *sendingBench) learnAcceptance(messageID string) error {
	_, err := b.repo.ApplyReturn(context.Background(), b.id, domain.SendReturn{
		Kind: domain.SendReturnKindOtherBounce, EventID: uuid.NewString(), IntegrationID: "tx", MessageID: messageID, Address: "ada@example.test",
	})
	return err
}

// Requirements: SEND-058.
func TestRelaunchDuringLateAcceptanceKeepsSent(t *testing.T) {
	t.Run("the relaunch first", func(t *testing.T) {
		b := newSendingBench(t)
		b.addNotification("order")
		id := b.failedOrder("order-1")
		planned := newBarrier(t, "the relaunch")
		repository.SetSendingHooks(&repository.SendingHooks{BeforeRelaunchInsert: planned.hook})
		var relaunch, acceptance error
		relaunched := inBackground(t, "the relaunch", func() { _, relaunch = b.admission.Relaunch(context.Background(), b.id, id) })
		planned.wait()
		accepted := inBackground(t, "the acceptance", func() { acceptance = b.learnAcceptance(id) })
		b.waitForLockWaiters(1)
		planned.open()
		relaunched()
		accepted()
		require.NoError(t, relaunch)
		require.NoError(t, acceptance)
		assert.Equal(t, "sent", b.status(id))
		assert.Equal(t, 0, b.requests(), "the email is not sent again")
		b.requireConsistent()
	})
	t.Run("the acceptance first", func(t *testing.T) {
		b := newSendingBench(t)
		b.addNotification("order")
		id := b.failedOrder("order-1")
		release := b.holdConclusions()
		var relaunch, acceptance error
		accepted := inBackground(t, "the acceptance", func() { acceptance = b.learnAcceptance(id) })
		b.waitForLockWaiters(1)
		relaunched := inBackground(t, "the relaunch", func() { _, relaunch = b.admission.Relaunch(context.Background(), b.id, id) })
		b.waitForLockWaiters(2)
		release()
		accepted()
		relaunched()
		require.NoError(t, acceptance)
		requireRelaunchRefused(t, relaunch, "already_accepted")
		assert.Equal(t, "sent", b.status(id))
		b.requireConsistent()
	})
}

// Requirements: SEND-045, SEND-048, SEND-102.
func TestRelaunchDuringNewCallKeepsOneLiveEmail(t *testing.T) {
	t.Run("the new call first", func(t *testing.T) {
		b := newSendingBench(t)
		b.addNotification("order")
		id := b.failedOrder("order-1")
		written := newBarrier(t, "the end of the admission")
		repository.SetSendingHooks(&repository.SendingHooks{BeforeAdmissionCommit: written.hook})
		// Another contact: the call and the relaunch only meet on the key.
		call := b.sendInBackground(context.Background(), b.admission, order("grace@example.test", "order-1"))
		written.wait()
		var relaunch error
		relaunched := inBackground(t, "the relaunch", func() { _, relaunch = b.admission.Relaunch(context.Background(), b.id, id) })
		b.waitForLockWaiters(1)
		written.open()
		relaunched()
		requireRelaunchRefused(t, relaunch, "external_id_reused")
		got := call()
		require.NoError(t, got.err)
		assert.True(t, got.result.PossibleDuplicate, "the answer to the failed email was lost")
		assert.Equal(t, "failed:max_attempts_exhausted", b.status(id))
		assert.Equal(t, 1, b.requests())
		b.requireConsistent()
	})
	t.Run("the relaunch first", func(t *testing.T) {
		b := newSendingBench(t)
		b.addNotification("order")
		id := b.failedOrder("order-1")
		planned := newBarrier(t, "the relaunch")
		repository.SetSendingHooks(&repository.SendingHooks{BeforeRelaunchInsert: planned.hook})
		var relaunch error
		relaunched := inBackground(t, "the relaunch", func() { _, relaunch = b.admission.Relaunch(context.Background(), b.id, id) })
		planned.wait()
		call := b.sendInBackground(context.Background(), b.admission, order("grace@example.test", "order-1"))
		b.waitForLockWaiters(1)
		planned.open()
		relaunched()
		require.NoError(t, relaunch)
		got := call()
		require.NoError(t, got.err)
		assert.Equal(t, domain.DirectSendResult{MessageID: id, AlreadyKnown: true, Status: domain.MessageStatusPending}, got.result)
		assert.Equal(t, "nobody", b.firstName("grace@example.test"))
		assert.Equal(t, 1, b.requests())
		b.requireConsistent()
	})
	t.Run("the email of the new call already sent", func(t *testing.T) {
		b := newSendingBench(t)
		b.addNotification("order")
		id := b.failedOrder("order-1")
		sent := b.send(order("ada@example.test", "order-1"))
		b.attempt()
		require.Equal(t, "sent", b.status(sent))
		_, err := b.admission.Relaunch(context.Background(), b.id, id)
		requireRelaunchRefused(t, err, "external_id_reused")
		assert.Equal(t, "failed:max_attempts_exhausted", b.status(id))
		assert.Equal(t, 0, b.requests())
		b.requireConsistent()
	})
	t.Run("two relaunches", func(t *testing.T) {
		b := newSendingBench(t)
		b.addNotification("order")
		one, two := b.failedOrder("order-1"), b.failedOrder("order-1")
		planned := newBarrier(t, "the first relaunch")
		repository.SetSendingHooks(&repository.SendingHooks{BeforeRelaunchInsert: planned.hook})
		var first, second error
		firstDone := inBackground(t, "the first relaunch", func() { _, first = b.admission.Relaunch(context.Background(), b.id, one) })
		planned.wait()
		secondDone := inBackground(t, "the second relaunch", func() { _, second = b.admission.Relaunch(context.Background(), b.id, two) })
		b.waitForLockWaiters(1)
		planned.open()
		firstDone()
		secondDone()
		require.NoError(t, first)
		requireRelaunchRefused(t, second, "external_id_reused")
		assert.Equal(t, "pending", b.status(one))
		assert.Equal(t, "failed:max_attempts_exhausted", b.status(two), "a refused relaunch changes nothing")
		b.requireConsistent()
	})
}

// Requirements: SEND-048.
func TestRelaunchedEmailIsSentFromItsInputs(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	id := b.failedOrder("order-1")
	b.requireConsistent()
	result, err := b.admission.Relaunch(context.Background(), b.id, id)
	require.NoError(t, err)
	assert.Equal(t, domain.DirectSendResult{MessageID: id, Status: domain.MessageStatusPending, PossibleDuplicate: true}, result)
	assert.Equal(t, "tx", queryString(t, b.db, `SELECT pinned_integration_id FROM send_requests WHERE id = $1`, id))
	b.attempt()
	assert.Equal(t, "sent", b.status(id))
	assert.Len(t, b.transactional.received(), 2)
	b.requireConsistent()

	old := b.failedOrder("order-2")
	mustExec(t, b.db, `UPDATE message_history SET failed_at = NOW() - INTERVAL '7 days' WHERE id = $1`, old)
	_, err = b.admission.Relaunch(context.Background(), b.id, old)
	requireRelaunchRefused(t, err, "inputs_gone")
}
