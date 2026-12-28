//go:build integration

package integration

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service/sending"
	"github.com/Notifuse/notifuse/internal/service/sending/decision"
)

const refusedForGood = "550 5.1.1 no such user"

func answers(reply string) func(relayMessage) string {
	return func(relayMessage) string { return reply }
}

// eraseContact erases a contact and its data, in the order the engine locks the rows.
func (b *sendingBench) eraseContact(contactID string) {
	b.t.Helper()
	tx, err := b.db.Begin()
	require.NoError(b.t, err)
	defer func() { _ = tx.Rollback() }()
	for _, statement := range []string{
		`SELECT 1 FROM contacts WHERE id = $1 FOR UPDATE`,
		`UPDATE message_history SET contact_email = 'DELETED_EMAIL', contact_id = NULL, message_data = '{}', channel_options = NULL, status_info = NULL WHERE contact_id = $1`,
		`DELETE FROM outbox WHERE contact_id = $1`,
		`DELETE FROM contact_timeline WHERE contact_id = $1`,
		`DELETE FROM contacts WHERE id = $1`,
	} {
		_, err := tx.Exec(statement, contactID)
		require.NoError(b.t, err, statement)
	}
	require.NoError(b.t, tx.Commit())
}

func TestContactErasureDuringSendKeepsNoPersonalData(t *testing.T) {
	for reply, want := range map[string]string{"250 queued": "sent", "554 5.7.1 ada@example.test does not want this": "failed:provider_refused"} {
		t.Run(want, func(t *testing.T) {
			b := newSendingBench(t)
			b.addNotification("order")
			id := b.send(order("ada@example.test", ""))
			b.transactional.onMessage(answers(reply))
			leaving := newBarrier(t, "the call to the provider")
			sending.SetAttemptHooks(&sending.AttemptHooks{BeforeTransmit: leaving.hook})
			claim := b.claimOrder()
			attempt := inBackground(t, "the attempt", func() { b.run(claim) })
			leaving.wait()
			b.eraseContact(claim.Request.ContactID)
			leaving.open()
			attempt()

			require.Len(t, b.transactional.received(), 1)
			assert.Equal(t, want, b.status(id))
			assert.Equal(t, 0, queryInt(t, b.db, `SELECT count(*) FROM outbox`))
			assert.Empty(t, queryStrings(t, b.db, `SELECT to_jsonb(m)::text FROM message_history m WHERE to_jsonb(m)::text LIKE '%ada@example.test%'`))
			assert.Equal(t, "nobody", b.firstName("ada@example.test"))
			assert.Equal(t, 0, b.requests())
			assert.Equal(t, 0, queryInt(t, b.db, `SELECT count(*) FROM send_request_inputs`))
			b.requireConsistent()
		})
	}
	t.Run("before the last check", func(t *testing.T) {
		b := newSendingBench(t)
		b.addNotification("order")
		id := b.send(order("ada@example.test", ""))
		checking := newBarrier(t, "the last check")
		sending.SetAttemptHooks(&sending.AttemptHooks{BeforeAuthorize: checking.hook})
		claim := b.claimOrder()
		attempt := inBackground(t, "the attempt", func() { b.run(claim) })
		checking.wait()
		b.eraseContact(claim.Request.ContactID)
		checking.open()
		attempt()
		assert.Equal(t, "skipped:contact_deleted", b.status(id))
		assert.Empty(t, b.transactional.received())
		assert.Equal(t, 0, queryInt(t, b.db, `SELECT count(*) FROM outbox`))
		b.requireConsistent()
	})
}

// ambiguousOrder returns an email whose first attempt lost the answer of the provider.
func (b *sendingBench) ambiguousOrder(key string) string {
	b.t.Helper()
	id := b.send(order("ada@example.test", key))
	b.transactional.onMessage(answers(""))
	b.attempt()
	b.transactional.onMessage(nil)
	require.Equal(b.t, "pending", b.status(id))
	require.Equal(b.t, "retry tx", queryString(b.t, b.db, `SELECT status || ' ' || pinned_integration_id FROM send_requests WHERE id = $1`, id))
	require.True(b.t, queryInt(b.t, b.db, `SELECT count(*) FROM message_history WHERE id = $1 AND ambiguous_seen`, id) == 1)
	b.makeDue()
	return id
}

func TestLateAcceptanceDuringAnotherAttemptKeepsSent(t *testing.T) {
	t.Run("before its last check", func(t *testing.T) {
		b := newSendingBench(t)
		b.addNotification("order")
		id := b.ambiguousOrder("order-1")
		checking := newBarrier(t, "the last check")
		sending.SetAttemptHooks(&sending.AttemptHooks{BeforeAuthorize: checking.hook})
		attempt := inBackground(t, "the second attempt", func() { b.attempt() })
		checking.wait()
		require.NoError(t, b.repo.RecordAcceptance(context.Background(), b.id, id, takenBySMTP))
		assert.Equal(t, "sent", b.status(id))
		assert.Equal(t, 1, b.requests(), "the attempt still holds its request")
		checking.open()
		attempt()
		assert.Len(t, b.transactional.received(), 1, "the email is not sent again")
		assert.Equal(t, 0, b.requests())
		b.requireConsistent()
	})
	t.Run("between its call and its conclusion", func(t *testing.T) {
		b := newSendingBench(t)
		b.addNotification("order")
		id := b.ambiguousOrder("order-1")
		b.transactional.onMessage(answers(refusedForGood))
		answered := newBarrier(t, "the answer of the provider")
		sending.SetAttemptHooks(&sending.AttemptHooks{AfterTransmit: answered.hook})
		attempt := inBackground(t, "the second attempt", func() { b.attempt() })
		answered.wait()
		require.NoError(t, b.repo.RecordAcceptance(context.Background(), b.id, id, takenBySMTP))
		answered.open()
		attempt()
		assert.Equal(t, "sent", b.status(id), "the refusal of the second attempt does not hide the first")
		assert.Equal(t, 0, b.requests())
		assert.Equal(t, 0, queryInt(t, b.db, `SELECT count(*) FROM outbox WHERE payload->>'event' = 'failed'`))
		b.requireConsistent()
	})
	t.Run("and that attempt died", func(t *testing.T) {
		b := newSendingBench(t)
		b.addNotification("order")
		id := b.ambiguousOrder("order-1")
		b.claimOrder()
		require.NoError(t, b.repo.RecordAcceptance(context.Background(), b.id, id, takenBySMTP))
		require.Equal(t, 1, b.requests())
		b.endLease(id)
		claims, err := b.repo.Claim(context.Background(), b.id, domain.SendClaimQuery{Role: domain.SendRoleTransactional, IntegrationID: "tx", SendsRole: true, Limit: 1})
		require.NoError(t, err)
		assert.Empty(t, claims)
		b.sweep()
		assert.Equal(t, 0, b.requests())
		b.requireConsistent()
	})
}

func TestLateAcceptanceAfterFailureClearsTheFailure(t *testing.T) {
	for _, status := range []string{"failed", "expired"} {
		t.Run(status, func(t *testing.T) {
			b := newSendingBench(t)
			b.addNotification("order")
			var id string
			if status == "failed" {
				id = b.failedOrder("order-1")
			} else {
				id = b.ambiguousOrder("order-1")
				mustExec(t, b.db, `UPDATE send_requests SET expires_at = NOW() - INTERVAL '1 second'`)
				b.sweep()
				require.Equal(t, "expired:expired", b.status(id))
			}
			b.requireConsistent()
			for range 2 {
				require.NoError(t, b.repo.RecordAcceptance(context.Background(), b.id, id, takenBySMTP))
			}
			assert.Equal(t, "sent", b.status(id))
			assert.Equal(t, 0, queryInt(t, b.db, `SELECT count(*) FROM send_request_inputs`))
			assert.Equal(t, 2, queryInt(t, b.db, `SELECT count(*) FROM outbox WHERE payload->>'event' = 'sent'`), "one entry in the timeline and one webhook")
			_, err := b.admission.Relaunch(context.Background(), b.id, id)
			requireRelaunchRefused(t, err, "already_accepted")
			b.requireConsistent()
		})
	}
}

func TestTwoServersClaimARequestOnce(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	const emails = 30
	for i := range emails {
		b.send(order(fmt.Sprintf("contact-%d@example.test", i), ""))
	}
	query := domain.SendClaimQuery{Role: domain.SendRoleTransactional, IntegrationID: "tx", SendsRole: true, Limit: 4}

	// A server in the middle of its claim: the other one goes past its rows.
	release := b.holdLock(`SELECT id FROM send_requests ORDER BY priority, eligible_at, created_at LIMIT 10 FOR UPDATE`)
	held := map[string]bool{}
	for _, id := range queryStrings(t, b.db, `SELECT id FROM send_requests ORDER BY priority, eligible_at, created_at LIMIT 10`) {
		held[id] = true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	claims, err := b.repo.Claim(ctx, b.id, query)
	require.NoError(t, err, "it does not wait for them")
	require.Len(t, claims, 4)
	for _, claim := range claims {
		assert.False(t, held[claim.Request.ID])
	}
	release()

	var mu sync.Mutex
	times := map[string]int{}
	for _, claim := range claims {
		times[claim.Request.ID]++
	}
	var servers sync.WaitGroup
	for range 3 {
		servers.Add(1)
		go func() {
			defer servers.Done()
			for {
				taken, err := b.repo.Claim(context.Background(), b.id, query)
				if err != nil || len(taken) == 0 {
					assert.NoError(t, err)
					return
				}
				mu.Lock()
				for _, claim := range taken {
					times[claim.Request.ID]++
				}
				mu.Unlock()
			}
		}()
	}
	servers.Wait()
	assert.Len(t, times, emails)
	for id, count := range times {
		assert.Equal(t, 1, count, id)
	}
}

func TestServerStoppedDuringSendIsTakenOver(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	id := b.send(order("ada@example.test", ""))
	answered := newBarrier(t, "the answer of the provider")
	sending.SetAttemptHooks(&sending.AttemptHooks{AfterTransmit: answered.hook})
	attempt := inBackground(t, "the first attempt", func() { b.attempt() })
	answered.wait() // the provider took the email, and nothing says so
	b.endLease(id)
	second := b.attempt()
	assert.Equal(t, id, second.Request.ID)
	assert.Equal(t, 2, second.Request.Attempts)
	require.Equal(t, "sent", b.status(id))
	assert.Len(t, b.transactional.received(), 2, "the duplicate that is accepted")

	answered.open()
	attempt()
	assert.Equal(t, "sent", b.status(id))
	b.applyEffects()
	assert.Equal(t, 1, queryInt(t, b.db, `SELECT count(*) FROM contact_timeline WHERE kind = 'email.sent'`))
	b.requireConsistent()
}

func TestAmbiguousSendIsRetriedAtTheSameProvider(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	id := b.ambiguousOrder("order-1")
	b.change(func(w *domain.Workspace) { w.Settings.TransactionalEmailProviderID = "mkt" })
	claims, err := b.repo.Claim(context.Background(), b.id, domain.SendClaimQuery{Role: domain.SendRoleTransactional, IntegrationID: "mkt", SendsRole: true, Limit: 1})
	require.NoError(t, err)
	assert.Empty(t, claims)

	b.transactional.onMessage(answers(""))
	mustExec(t, b.db, `UPDATE send_requests SET max_attempts = 2`)
	b.start(sending.WorkerConfig{})
	b.eventually("the second attempt fails", func() bool { return b.status(id) == "failed:max_attempts_exhausted" })
	b.transactional.onMessage(nil)
	result, err := b.admission.Relaunch(context.Background(), b.id, id)
	require.NoError(t, err)
	assert.True(t, result.PossibleDuplicate)
	b.eventually("the relaunched email is sent", func() bool { return b.status(id) == "sent" })
	assert.Len(t, b.transactional.received(), 3)
	assert.Empty(t, b.marketing.received())
	assert.Equal(t, "tx", queryString(t, b.db, `SELECT integration_id FROM message_history WHERE id = $1`, id))
	b.requireConsistent()

	// An email that was never given to anyone follows the setting.
	b.send(order("grace@example.test", ""))
	b.eventually("the other email leaves", func() bool { return len(b.marketing.received()) == 1 })
}

func TestGreylistedAddressIsSentWithoutWarning(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	id := b.send(order("ada@example.test", "order-1"))
	b.transactional.onRecipient(func() string { return "450 4.2.0 greylisted, come back later" })
	b.attempt()
	assert.Empty(t, b.transactional.received())
	assert.Equal(t, "pending", b.status(id))
	assert.Equal(t, 1, queryInt(t, b.db, `SELECT count(*) FROM send_requests WHERE status = 'retry' AND pinned_integration_id IS NULL AND eligible_at > NOW()`))
	assert.Equal(t, 0, queryInt(t, b.db, `SELECT count(*) FROM message_history WHERE ambiguous_seen`))
	b.transactional.onRecipient(nil)
	b.makeDue()
	b.attempt()
	assert.Equal(t, "sent", b.status(id))
	assert.Equal(t, 0, queryInt(t, b.db, `SELECT count(*) FROM message_history WHERE ambiguous_seen`))
	b.requireConsistent()
}

func TestStopDuringSendKeepsTheOutcome(t *testing.T) {
	t.Run("before the email leaves", func(t *testing.T) {
		b := newSendingBench(t)
		b.addNotification("order")
		id := b.send(order("ada@example.test", ""))
		leaving := newBarrier(t, "the call to the provider")
		sending.SetAttemptHooks(&sending.AttemptHooks{BeforeTransmit: leaving.hook})
		worker := b.start(sending.WorkerConfig{})
		leaving.wait()
		stopped := inBackground(t, "the stop", worker.Stop)
		time.Sleep(100 * time.Millisecond) // Stop cancels first, then waits
		leaving.open()
		stopped()
		assert.Empty(t, b.transactional.received())
		assert.Equal(t, "pending", b.status(id))
		assert.Equal(t, "retry 0", queryString(t, b.db, `SELECT status || ' ' || attempts FROM send_requests`), "the attempt costs nothing")
		b.requireConsistent()
	})
	t.Run("while the provider answers", func(t *testing.T) {
		b := newSendingBench(t)
		b.addNotification("order")
		id := b.send(order("ada@example.test", ""))
		answering := newBarrier(t, "the provider")
		b.transactional.onMessage(func(relayMessage) string { answering.hold(); return "250 queued" })
		worker := b.start(sending.WorkerConfig{})
		answering.wait()
		stopped := inBackground(t, "the stop", worker.Stop)
		time.Sleep(100 * time.Millisecond)
		assert.Equal(t, "pending", b.status(id))
		answering.open()
		stopped()
		assert.Equal(t, "sent", b.status(id))
		assert.Len(t, b.transactional.received(), 1)
		b.requireConsistent()
	})
	t.Run("and the database is away after the answer", func(t *testing.T) {
		b := newSendingBench(t)
		b.addNotification("order")
		id := b.send(order("ada@example.test", ""))
		answered := newBarrier(t, "the answer of the provider")
		sending.SetAttemptHooks(&sending.AttemptHooks{AfterTransmit: answered.hook})
		worker := b.start(sending.WorkerConfig{})
		answered.wait()
		release := b.holdLock(`LOCK TABLE message_history IN ACCESS EXCLUSIVE MODE`)
		start := time.Now()
		answered.open()
		worker.Stop()
		assert.Less(t, time.Since(start), 10*time.Second)
		release()
		assert.Equal(t, "pending", b.status(id))

		// Another server sends it again after the lease: the duplicate that is accepted.
		b.endLease(id)
		b.attempt()
		assert.Equal(t, "sent", b.status(id))
		assert.Len(t, b.transactional.received(), 2)
		b.requireConsistent()
	})
}

func (b *sendingBench) suppress(address string, cause domain.SuppressionCause) {
	b.t.Helper()
	mustExec(b.t, b.db, `INSERT INTO suppressions (address_hash, cause, active, suppressed_at, origin) VALUES (contact_opt_out_hash($1), $2, true, NOW(), 'provider_webhook')`, address, cause)
}

func TestBlockedRecipientLeavesOnlyTheCopies(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	b.suppress("ada@example.test", domain.SuppressionCauseHardBounce)
	b.suppress("gone@example.test", domain.SuppressionCauseHardBounce)
	send := order("ada@example.test", "")
	send.EmailOptions.CC = []string{"grace@example.test", "gone@example.test"}
	send.EmailOptions.BCC = []string{"hidden@example.test"}
	id := b.send(send)
	b.attempt()
	assert.Equal(t, "sent", b.status(id))
	require.Len(t, b.transactional.received(), 1)
	message := b.transactional.received()[0]
	assert.ElementsMatch(t, []string{"grace@example.test", "hidden@example.test"}, message.Recipients)
	for _, address := range []string{"ada@example.test", "gone@example.test", "hidden@example.test"} {
		assert.NotContains(t, message.Data, address)
	}
	assert.Equal(t, "ada@example.test,gone@example.test", queryString(t, b.db,
		`SELECT string_agg(r->>'address', ',' ORDER BY r->>'address') FROM message_history, jsonb_array_elements(channel_options->'removed_recipients') r`))

	alone := b.send(order("ada@example.test", ""))
	b.attempt()
	assert.Equal(t, "skipped:hard_bounce", b.status(alone))
	assert.Len(t, b.transactional.received(), 1)
	b.requireConsistent()
}

func TestAddressChangeDuringQueueSkipsTheEmail(t *testing.T) {
	t.Run("while it waits", func(t *testing.T) {
		b := newSendingBench(t)
		b.addNotification("order")
		id := b.send(order("ada@example.test", ""))
		mustExec(t, b.db, `UPDATE contacts SET email = 'other@example.test'`)
		b.attempt()
		assert.Equal(t, "skipped:address_changed", b.status(id))
		assert.Empty(t, b.transactional.received())
		b.requireConsistent()
	})
	t.Run("while the last check waits for the contact", func(t *testing.T) {
		b := newSendingBench(t)
		b.addNotification("order")
		id := b.send(order("ada@example.test", ""))
		release := b.holdLock(`UPDATE contacts SET email = 'other@example.test'`)
		attempt := inBackground(t, "the attempt", func() { b.attempt() })
		b.waitForLockWaiters(1)
		release()
		attempt()
		assert.Equal(t, "skipped:address_changed", b.status(id))
		assert.Empty(t, b.transactional.received())
		b.requireConsistent()
	})
}

// An address that changes and comes back during one attempt: the email was read for the other one.
func TestAddressChangeDuringAttemptNeverReachesTheOtherAddress(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	id := b.send(order("ada@example.test", ""))
	mustExec(t, b.db, `UPDATE contacts SET email = 'other@example.test'`)
	checking := newBarrier(t, "the last check")
	sending.SetAttemptHooks(&sending.AttemptHooks{BeforeAuthorize: checking.hook})
	attempt := inBackground(t, "the attempt", func() { b.attempt() })
	checking.wait()
	mustExec(t, b.db, `UPDATE contacts SET email = 'ada@example.test'`)
	checking.open()
	attempt()
	assert.Empty(t, b.transactional.received())
	assert.Equal(t, "pending", b.status(id))
	b.makeDue()
	b.attempt()
	assert.Equal(t, "sent", b.status(id))
	require.Len(t, b.transactional.received(), 1)
	assert.Equal(t, []string{"ada@example.test"}, b.transactional.received()[0].Recipients)
	b.requireConsistent()
}

// The last integration of a workspace is deleted, then another one is added.
func TestIdleWorkspaceWithoutIntegrationKeepsItsEmails(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	waiting := b.send(order("ada@example.test", ""))
	forced := order("grace@example.test", "")
	forced.IntegrationID = "tx"
	lost := b.send(forced)
	var integrations domain.Integrations
	b.change(func(w *domain.Workspace) { integrations, w.Integrations = w.Integrations, nil })
	// Nothing announces the new integration: the periodic visit finds the email.
	b.start(sending.WorkerConfig{StaleAfter: 200 * time.Millisecond})
	b.eventually("the email of the deleted integration fails", func() bool { return b.status(lost) == "failed:integration_deleted" })
	assert.Never(t, func() bool { return b.status(waiting) != "pending" }, time.Second, 50*time.Millisecond)
	b.change(func(w *domain.Workspace) { w.Integrations = integrations })
	b.eventually("the other one leaves", func() bool { return b.status(waiting) == "sent" })
	b.requireConsistent()
}

// A lease that ended before the last check: another server may take the email at any moment, so
// this one gives nothing to the provider even if nobody took it yet.
func TestLeaseEndedBeforeTheLastCheckSendsNothing(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	id := b.send(order("ada@example.test", ""))
	checking := newBarrier(t, "the last check")
	sending.SetAttemptHooks(&sending.AttemptHooks{BeforeAuthorize: checking.hook})
	attempt := inBackground(t, "the attempt", func() { b.attempt() })
	checking.wait()
	b.endLease(id)
	checking.open()
	attempt()
	assert.Empty(t, b.transactional.received())
	assert.Equal(t, "pending", b.status(id))
	sending.SetAttemptHooks(nil)
	b.attempt()
	assert.Equal(t, "sent", b.status(id))
	assert.Len(t, b.transactional.received(), 1)
	b.requireConsistent()
}

func TestLeaseLostDuringConclusionKeepsTheOtherAttempt(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	id := b.send(order("ada@example.test", ""))
	b.transactional.onMessage(answers(refusedForGood))
	answered := newBarrier(t, "the answer of the provider")
	sending.SetAttemptHooks(&sending.AttemptHooks{AfterTransmit: answered.hook})
	first := inBackground(t, "the first attempt", func() { b.attempt() })
	answered.wait()
	b.endLease(id)
	second := b.claimOrder()
	answered.open()
	first()
	assert.Equal(t, "pending", b.status(id), "the late failure writes nothing")
	assert.Equal(t, second.Request.ClaimToken, queryString(t, b.db, `SELECT claim_token FROM send_requests`))
	b.transactional.onMessage(nil)
	b.run(second)
	assert.Equal(t, "sent", b.status(id))
	b.requireConsistent()
}

// failSends makes the database refuse every write of a sent email, until the row is deleted.
func (b *sendingBench) failSends() {
	b.t.Helper()
	mustExec(b.t, b.db, `CREATE TABLE test_failures (tried INTEGER)`)
	mustExec(b.t, b.db, `INSERT INTO test_failures VALUES (0)`)
	mustExec(b.t, b.db, `CREATE SEQUENCE test_tries`)
	mustExec(b.t, b.db, `CREATE FUNCTION test_fail() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
		IF EXISTS (SELECT 1 FROM test_failures) THEN PERFORM nextval('test_tries'); RAISE EXCEPTION 'the disk is full'; END IF; RETURN NEW; END $$`)
	mustExec(b.t, b.db, `CREATE TRIGGER test_fail BEFORE UPDATE ON message_history FOR EACH ROW WHEN (NEW.status = 'sent') EXECUTE FUNCTION test_fail()`)
}

func (b *sendingBench) failures() int {
	return queryInt(b.t, b.db, `SELECT CASE WHEN is_called THEN last_value ELSE 0 END FROM test_tries`)
}

func TestFailedConclusionIsRetriedAfterTheLease(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	b.failSends()
	short := b.send(order("ada@example.test", ""))
	attempt := inBackground(t, "the attempt", func() { b.attempt() })
	b.eventually("a conclusion fails", func() bool { return b.failures() > 0 })
	mustExec(t, b.db, `DELETE FROM test_failures`)
	attempt()
	assert.Equal(t, "sent", b.status(short))
	assert.Len(t, b.transactional.received(), 1)

	mustExec(t, b.db, `INSERT INTO test_failures VALUES (0)`)
	long := b.send(order("grace@example.test", ""))
	b.attempt()
	assert.Equal(t, "pending", b.status(long))
	assert.Equal(t, 1, queryInt(t, b.db, `SELECT count(*) FROM send_requests WHERE status = 'claimed'`))
	mustExec(t, b.db, `DELETE FROM test_failures`)
	b.endLease(long)
	b.attempt()
	assert.Equal(t, "sent", b.status(long))
	assert.Len(t, b.transactional.received(), 3)
	b.requireConsistent()
}

func TestDeadlineReachedWhileWaitingForALock(t *testing.T) {
	// The time left covers a call to the provider when the check starts, and no longer when it
	// gets the lock.
	left := fmt.Sprintf("%d milliseconds", (decision.TransmitMargin + 1500*time.Millisecond).Milliseconds())
	for column, want := range map[string]string{"expires_at": "expired:expired", "lease_until": "pending"} {
		t.Run(column, func(t *testing.T) {
			b := newSendingBench(t)
			b.addNotification("order")
			id := b.send(order("ada@example.test", ""))
			checking := newBarrier(t, "the last check")
			sending.SetAttemptHooks(&sending.AttemptHooks{BeforeAuthorize: checking.hook})
			attempt := inBackground(t, "the attempt", func() { b.attempt() })
			checking.wait()
			mustExec(t, b.db, `UPDATE send_requests SET `+column+` = clock_timestamp() + $1::interval`, left)
			release := b.holdLock(`SELECT 1 FROM send_requests FOR UPDATE`)
			checking.open()
			b.waitForLockWaiters(1)
			time.Sleep(1700 * time.Millisecond)
			release()
			attempt()
			assert.Equal(t, want, b.status(id))
			assert.Empty(t, b.transactional.received())
			b.requireConsistent()
		})
	}
}

func TestSweepDuringConclusionKeepsOneOutcome(t *testing.T) {
	setUp := func(t *testing.T) (*sendingBench, string, *barrier, func()) {
		b := newSendingBench(t)
		b.addNotification("order")
		id := b.send(order("ada@example.test", ""))
		mustExec(t, b.db, `UPDATE send_requests SET max_attempts = 1`)
		answered := newBarrier(t, "the answer of the provider")
		sending.SetAttemptHooks(&sending.AttemptHooks{AfterTransmit: answered.hook})
		attempt := inBackground(t, "the attempt", func() { b.attempt() })
		answered.wait()
		b.endLease(id)
		return b, id, answered, attempt
	}
	t.Run("the conclusion first", func(t *testing.T) {
		b, id, answered, attempt := setUp(t)
		release := b.holdConclusions()
		answered.open()
		b.waitForLockWaiters(1)
		swept := inBackground(t, "the sweep", b.sweep)
		b.waitForLockWaiters(2)
		release()
		attempt()
		swept()
		assert.Equal(t, "sent", b.status(id))
		assert.Equal(t, 0, queryInt(t, b.db, `SELECT count(*) FROM outbox WHERE payload->>'event' = 'failed'`))
		b.requireConsistent()
	})
	t.Run("the sweep first", func(t *testing.T) {
		b, id, answered, attempt := setUp(t)
		release := b.holdConclusions()
		swept := inBackground(t, "the sweep", b.sweep)
		b.waitForLockWaiters(1)
		answered.open()
		b.waitForLockWaiters(2)
		release()
		swept()
		attempt()
		assert.Equal(t, "sent", b.status(id), "the provider took it: that is what counts")
		b.requireConsistent()
	})
}

func TestUpgradeMarkDuringSendLetsItFinish(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	id := b.send(order("ada@example.test", ""))
	waiting := b.send(order("grace@example.test", ""))
	claim := b.claimOrder()
	require.Equal(t, id, claim.Request.ID)

	release := b.holdConclusions() // a transaction of the engine is under way
	sent := inBackground(t, "the attempt", func() { b.run(claim) })
	b.waitForLockWaiters(1)
	marked := inBackground(t, "the mark", func() {
		tx, err := b.db.Begin()
		require.NoError(t, err)
		defer func() { _ = tx.Rollback() }()
		_, err = tx.Exec(`LOCK TABLE engine_state IN ACCESS EXCLUSIVE MODE`)
		require.NoError(t, err)
		_, err = tx.Exec(`UPDATE engine_state SET migration_status = 'draining', marked_at = clock_timestamp()`)
		require.NoError(t, err)
		require.NoError(t, tx.Commit())
	})
	b.waitForLockWaiters(2)
	assert.Equal(t, "pending", b.status(id), "the mark waits for the transaction")
	release()
	sent()
	marked()
	assert.Equal(t, "sent", b.status(id))

	_, err := b.repo.Claim(context.Background(), b.id, domain.SendClaimQuery{Role: domain.SendRoleTransactional, IntegrationID: "tx", SendsRole: true, Limit: 1})
	assert.ErrorIs(t, err, domain.ErrSendingDraining)
	_, err = b.admission.Send(context.Background(), order("new@example.test", ""))
	assert.ErrorIs(t, err, domain.ErrSendingBusy)
	assert.Equal(t, "nobody", b.firstName("new@example.test"))
	assert.Equal(t, "pending", b.status(waiting))

	// An attempt claimed before the mark ends after it.
	mustExec(t, b.db, `UPDATE engine_state SET migration_status = 'ready'`)
	claim = b.claimOrder()
	answered := newBarrier(t, "the answer of the provider")
	sending.SetAttemptHooks(&sending.AttemptHooks{AfterTransmit: answered.hook})
	attempt := inBackground(t, "the attempt", func() { b.run(claim) })
	answered.wait()
	mustExec(t, b.db, `UPDATE engine_state SET migration_status = 'draining'`)
	answered.open()
	attempt()
	assert.Equal(t, "sent", b.status(waiting))
	b.applyEffectsWhileDraining()
	b.requireConsistent()
}

// applyEffectsWhileDraining checks that no effect is claimed while the workspace is marked.
func (b *sendingBench) applyEffectsWhileDraining() {
	b.t.Helper()
	_, err := sending.NewEffects(b.repo, b.log).Run(context.Background(), b.id)
	assert.ErrorIs(b.t, err, domain.ErrSendingDraining)
	assert.Equal(b.t, 0, queryInt(b.t, b.db, `SELECT count(*) FROM contact_timeline WHERE kind = 'email.sent'`))
}

func TestIdleWorkspaceIsServedDuringASlowOne(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	other := b.addWorkspace("quiet")
	other.addNotification("order")
	slow := newBarrier(t, "the slow provider")
	b.transactional.onMessage(func(relayMessage) string { slow.hold(); return "250 queued" })
	for i := range 5 {
		b.send(order(fmt.Sprintf("contact-%d@example.test", i), ""))
	}
	b.start(sending.WorkerConfig{Visits: 1, PerServer: 2, PerWorkspace: 1})
	slow.wait()
	quiet := other.send(order("ada@example.test", ""))
	b.eventually("the other workspace is served", func() bool { return other.status(quiet) == "sent" })
	assert.Equal(t, 5, b.requests())
	slow.open()
	b.eventually("the slow workspace is served", func() bool { return b.requests() == 0 })
	b.requireConsistent()
	other.requireConsistent()
}

func TestBusyIntegrationLeavesTheOtherServed(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	slow := newBarrier(t, "the slow provider")
	b.transactional.onMessage(func(relayMessage) string { slow.hold(); return "250 queued" })
	for i := range 3 {
		b.send(order(fmt.Sprintf("contact-%d@example.test", i), ""))
	}
	b.start(sending.WorkerConfig{})
	slow.wait()
	forced := b.send(order("ada@example.test", ""))
	mustExec(t, b.db, `UPDATE send_requests SET forced_integration_id = 'mkt' WHERE id = $1`, forced)
	b.eventually("the other integration is served", func() bool { return b.status(forced) == "sent" })
	assert.Equal(t, 3, b.requests())
	assert.Len(t, b.transactional.received(), 1)
	slow.open()
	b.eventually("the slow integration is served", func() bool { return b.requests() == 0 })
}

// lostHints never announces anything.
type lostHints struct{}

func (lostHints) WorkAdded(context.Context, string, domain.SendRole) error { return sql.ErrConnDone }

func TestLostHintIsFoundBySlowSweep(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	b.start(sending.WorkerConfig{StaleAfter: time.Second})
	b.eventually("the first visit", func() bool {
		return queryInt(t, b.system, `SELECT count(*) FROM workspace_work WHERE last_swept_at IS NOT NULL`) == 1
	})
	result, err := b.newAdmission(b.builder, lostHints{}, false).Send(context.Background(), order("ada@example.test", ""))
	require.NoError(t, err, "a hint that is lost does not fail the call")
	b.eventually("the email is found", func() bool { return b.status(result.MessageID) == "sent" })
	b.requireConsistent()
}

func TestWorkAddedDuringAVisitKeepsTheWorkspaceDue(t *testing.T) {
	b := newSendingBench(t)
	ctx := context.Background()
	due := func() []domain.SendWorkspaceWork {
		found, err := b.index.DueWorkspaces(ctx, time.Hour)
		require.NoError(t, err)
		return found
	}
	settle := func(work domain.SendWorkspaceWork) {
		require.NoError(t, b.index.Settle(ctx, work, domain.SendNextDue{}))
	}

	require.Len(t, due(), 1, "a workspace nobody announced")
	settle(due()[0])
	require.Empty(t, due())
	require.NoError(t, b.index.WorkAdded(ctx, b.id, domain.SendRoleTransactional))
	visit := due()
	require.Len(t, visit, 1)
	require.NoError(t, b.index.WorkAdded(ctx, b.id, domain.SendRoleMarketing))
	settle(visit[0])
	require.Len(t, due(), 1, "the work announced during the visit is not forgotten")
	settle(due()[0])
	require.Empty(t, due())

	// The first announcement of a workspace comes during its first visit.
	mustExec(t, b.system, `DELETE FROM workspace_work`)
	visit = due()
	require.NoError(t, b.index.WorkAdded(ctx, b.id, domain.SendRoleTransactional))
	settle(visit[0])
	require.Len(t, due(), 1)
}

func TestClaimAndAdmissionUseTheirIndexes(t *testing.T) {
	b := newSendingBench(t)
	// Emails that wait for later, that are held, paused or already late, around the ones that are
	// due.
	mustExec(t, b.db, `INSERT INTO send_requests (id, source_kind, role, commercial, priority, contact_email, status, eligible_at, expires_at, max_attempts, claim_token, lease_until, forced_integration_id)
		SELECT 'r' || lpad(n::text, 6, '0'), 'transactional', CASE WHEN n % 2 = 0 THEN 'transactional' ELSE 'marketing' END, false, 1 + n % 3, 'c' || n || '@example.test',
			CASE n % 20 WHEN 0 THEN 'claimed' WHEN 1 THEN 'claimed' WHEN 2 THEN 'paused' WHEN 3 THEN 'retry' ELSE 'queued' END,
			NOW() + (CASE WHEN n % 1000 < 20 THEN -1 ELSE 1 END) * INTERVAL '1 hour', NOW() + INTERVAL '1 day', 8,
			CASE WHEN n % 20 < 2 THEN gen_random_uuid() END, CASE WHEN n % 20 < 2 THEN NOW() + INTERVAL '1 minute' END,
			CASE WHEN n = 100004 THEN 'rare' WHEN n % 5 = 0 THEN 'forced' END
		FROM generate_series(1, 200000) n`)
	mustExec(t, b.db, `VACUUM ANALYZE send_requests`)

	want := queryStrings(t, b.db, `SELECT id FROM send_requests WHERE role = 'transactional' AND status IN ('queued', 'retry') AND eligible_at <= NOW() AND forced_integration_id IS NULL
		ORDER BY priority, eligible_at, created_at, id`)
	require.NotEmpty(t, want)
	claims := map[string]bool{}
	claim := func(integrationID string, sendsRole bool, limit int) []domain.SendClaim {
		before := b.pagesRead()
		start := time.Now()
		got, err := b.repo.Claim(context.Background(), b.id, domain.SendClaimQuery{Role: domain.SendRoleTransactional, IntegrationID: integrationID, SendsRole: sendsRole, Limit: limit})
		require.NoError(t, err)
		assert.Less(t, time.Since(start), 2*time.Second)
		read := b.pagesRead() - before
		// Each claimed email writes its page and those of its indexes.
		assert.Less(t, read, 1000+40*len(got), "the claim for %s reads what is due, not the table", integrationID)
		return got
	}
	for _, limit := range []int{10, len(want)} {
		for _, got := range claim("tx", true, limit) {
			claims[got.Request.ID] = true
		}
	}
	assert.Len(t, claims, len(want))
	for _, id := range want {
		assert.True(t, claims[id], id)
	}
	assert.Len(t, claim("rare", false, 10), 1)
	assert.Empty(t, claim("nobody", false, 10))

	count := func(expected int) {
		before := b.pagesRead()
		waiting, err := b.repo.CountWaiting(context.Background(), b.id, 1000)
		require.NoError(t, err)
		assert.Equal(t, expected, waiting)
		assert.Less(t, b.pagesRead()-before, 1000, "the count reads what waits, not the table")
	}
	count(1000)
	mustExec(t, b.db, `UPDATE send_requests SET status = 'paused', claim_token = NULL, lease_until = NULL`)
	mustExec(t, b.db, `VACUUM ANALYZE send_requests`)
	count(0)
}

// pagesRead is how many pages of send_requests and of its indexes were read so far.
func (b *sendingBench) pagesRead() int {
	b.t.Helper()
	// Each connection of the engine publishes its counters when it is idle, on demand.
	pool, err := b.workspaces.GetConnection(context.Background(), b.id)
	require.NoError(b.t, err)
	conns := make([]*sql.Conn, 0, 3)
	for range 3 {
		conn, err := pool.Conn(context.Background())
		require.NoError(b.t, err)
		_, err = conn.ExecContext(context.Background(), `SELECT pg_stat_force_next_flush()`)
		require.NoError(b.t, err)
		conns = append(conns, conn)
	}
	for _, conn := range conns {
		require.NoError(b.t, conn.Close())
	}
	return queryInt(b.t, b.db, `SELECT heap_blks_read + heap_blks_hit + idx_blks_read + idx_blks_hit FROM pg_statio_user_tables WHERE relname = 'send_requests'`)
}

func TestSweepEndsWhatNobodyWillSend(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	late := b.send(order("late@example.test", ""))
	mustExec(t, b.db, `UPDATE send_requests SET expires_at = NOW() - INTERVAL '1 second' WHERE id = $1`, late)
	worn := b.send(order("worn@example.test", ""))
	mustExec(t, b.db, `UPDATE send_requests SET max_attempts = 1 WHERE id = $1`, worn)
	require.Equal(t, worn, b.claimOrder().Request.ID, "an email past its deadline is not claimed")
	b.endLease(worn)
	waiting := b.send(order("waiting@example.test", ""))
	b.sweep()
	assert.Equal(t, "expired:expired", b.status(late))
	assert.Equal(t, "failed:max_attempts_exhausted", b.status(worn))
	assert.Equal(t, "pending", b.status(waiting))
	assert.Empty(t, b.transactional.received())
	assert.Equal(t, "expired,failed", queryString(t, b.db, `SELECT string_agg(payload->>'event', ',' ORDER BY payload->>'event') FROM outbox`))
	b.requireConsistent()
}

func TestDirectSendKeepsWhatTheProviderSaid(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	id := b.send(order("ada@example.test", ""))
	b.transactional.onMessage(answers("554 5.7.1 not \xff here " + strings.Repeat("é", 100)))
	b.attempt()
	assert.Equal(t, "failed:provider_refused", b.status(id))
	assert.Contains(t, queryString(t, b.db, `SELECT status_info FROM message_history WHERE id = $1`, id), "not  here éé")
	b.requireConsistent()
}
