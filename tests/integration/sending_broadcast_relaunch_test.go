//go:build integration

package integration

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/repository"
	"github.com/Notifuse/notifuse/internal/service/sending"
)

// failRanks writes that the emails of some recipients of a broadcast that ended failed or expired.
func (b *sendingBench) failRanks(condition string, status domain.MessageStatus) int {
	b.t.Helper()
	return queryInt(b.t, b.db, `WITH failed AS (UPDATE message_history SET status = $1, cause = 'max_attempts_exhausted', sent_at = NULL, failed_at = now()
		WHERE id IN (SELECT request_id FROM broadcast_recipients WHERE `+condition+`) RETURNING 1) SELECT count(*) FROM failed`, status)
}

// written creates the emails of a broadcast to count readers, and writes that they were all sent.
func (b *sendingBench) written(count int) string {
	b.t.Helper()
	id := b.started(count, testBroadcast{})
	b.eventually("every email is created", func() bool {
		b.moveBroadcasts()
		mustExec(b.t, b.db, `UPDATE message_history SET status = 'sent', sent_at = now() WHERE status = 'pending'`)
		mustExec(b.t, b.db, `DELETE FROM send_requests`)
		return queryInt(b.t, b.db, `SELECT count(*) FROM broadcast_recipients WHERE status = 'pending'`) == 0
	})
	b.moveBroadcasts()
	require.Equal(b.t, "completed", b.broadcastField(id, "status"))
	return id
}

func TestBroadcastRelaunchDuringTheAnnouncementKeepsTheFirstOutcomes(t *testing.T) {
	outcomes := func(b *sendingBench) []string {
		return queryStrings(b.t, b.db, `SELECT COALESCE(payload->>'emails', 'not counted') FROM webhook_deliveries WHERE event_type = 'broadcast.finished' ORDER BY payload->>'event_timestamp'`)
	}
	listen := func(b *sendingBench) {
		mustExec(b.t, b.db, `INSERT INTO webhook_subscriptions (id, name, url, secret, settings, enabled) VALUES ('hook', 'hook', 'https://hooks.acme.test', 's', '{"event_types": ["broadcast.finished"]}', true)`)
	}
	t.Run("a webhook asks for it", func(t *testing.T) {
		b := newBroadcastBench(t)
		listen(b)
		id := b.written(5)
		require.Equal(t, 2, b.failRanks(`recipient_rank < 2`, domain.MessageStatusFailed))
		require.NoError(t, b.relaunch(id))
		b.moveBroadcasts()
		require.Equal(t, 2, b.requests(), "the relaunch is under way")
		b.applyEffects()
		assert.Equal(t, []string{`{"sent": 5}`}, outcomes(b))
		b.finishBroadcast(id)
		// The server that stopped can have been cut in the middle of the effect: another one does it later.
		mustExec(t, b.db, `UPDATE outbox SET lease_until = NULL, due_at = clock_timestamp() WHERE done_at IS NULL`)
		b.applyEffects()
		assert.Equal(t, []string{`{"sent": 5}`, `{"sent": 5}`}, outcomes(b))
	})
	t.Run("a webhook that comes after the end", func(t *testing.T) {
		b := newBroadcastBench(t)
		b.written(5)
		assert.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM outbox WHERE payload ? 'emails'`), "nothing is counted for nobody")
		listen(b)
		b.applyEffects()
		assert.Equal(t, []string{"not counted"}, outcomes(b))
	})
}

// Requirements: SEND-079.
func TestBroadcastWithoutItsCopyIsNotResumed(t *testing.T) {
	ctx := context.Background()
	b := newBroadcastBench(t)
	id := b.created(3, testBroadcast{})
	require.NoError(t, b.control.Pause(ctx, b.id, id))
	mustExec(t, b.db, `DELETE FROM broadcast_recipients`)
	mustExec(t, b.db, `UPDATE broadcasts SET copy_state = 'purged'`)
	var refused *domain.ErrBroadcastActionRefused
	require.ErrorAs(t, b.control.Resume(ctx, b.id, id), &refused)
	assert.Equal(t, domain.BroadcastRefusalNoCopy, refused.Reason)
	b.moveBroadcasts()
	assert.Equal(t, "paused", b.broadcastField(id, "status"))
	assert.Zero(t, b.copies(id), "nobody is written to a second time")
	require.NoError(t, b.control.Cancel(ctx, b.id, id))
	b.finishBroadcast(id)
	assert.Empty(t, b.marketing.received())
}

// Requirements: SEND-014, SEND-066.
func TestBroadcastRelaunchFailingAgainFinishes(t *testing.T) {
	ctx := context.Background()
	t.Run("every email fails again", func(t *testing.T) {
		b := newBroadcastBench(t)
		id := b.created(5, testBroadcast{})
		b.marketing.onMessage(answers("550 5.7.1 no"))
		b.finishBroadcast(id)
		require.NoError(t, b.relaunch(id))
		b.finishBroadcast(id)
		assert.Len(t, b.marketing.received(), 10, "one more time each")
		assert.Equal(t, "2 completed", b.broadcastField(id, "closure_seq || ' ' || status"))
		b.requireConsistent()
	})
	t.Run("more failures than one step takes", func(t *testing.T) {
		b := newBroadcastBench(t)
		id := b.written(700)
		require.Equal(t, 601, b.failRanks(`recipient_rank < 600 OR recipient_rank = 699`, domain.MessageStatusFailed))
		require.EqualValues(t, 601, b.waiting(id).FailedTerminal)
		require.Equal(t, 601, b.relaunched(id))
		b.moveBroadcasts()
		assert.Equal(t, 601, b.requests())
		assert.Equal(t, "false", b.broadcastField(id, "relaunch_active"))
		mustExec(t, b.db, `UPDATE message_history SET status = 'failed', cause = 'max_attempts_exhausted' WHERE status = 'pending'`)
		mustExec(t, b.db, `DELETE FROM send_requests`)
		b.moveBroadcasts()
		assert.Equal(t, "completed", b.broadcastField(id, "status"), "they are not sent a third time")
	})
	t.Run("the first recipient, and some are gone", func(t *testing.T) {
		b := newBroadcastBench(t)
		id := b.written(20)
		require.Equal(t, 4, b.failRanks(`recipient_rank IN (0, 5, 6, 19)`, domain.MessageStatusExpired))
		mustExec(t, b.db, `DELETE FROM broadcast_recipients WHERE recipient_rank = 5`)
		b.eraseContact(queryString(t, b.db, `SELECT contact_id FROM broadcast_recipients WHERE recipient_rank = 6`))
		require.EqualValues(t, 2, b.waiting(id).FailedTerminal)
		require.Equal(t, 2, b.relaunched(id))
		b.finishBroadcast(id)
		assert.Len(t, b.marketing.received(), 2)
	})
	t.Run("one failure, far behind", func(t *testing.T) {
		b := newBroadcastBench(t)
		id := b.written(5)
		// The copy is long: the failure is the last of its recipients.
		mustExec(t, b.db, `INSERT INTO broadcast_recipients (broadcast_id, departure_seq, recipient_rank, contact_id, status, is_ab_sample)
			SELECT broadcast_id, departure_seq, n, gen_random_uuid(), 'materialized', false FROM broadcast_recipients, generate_series(10, 12010) n WHERE recipient_rank = 0`)
		mustExec(t, b.db, `UPDATE broadcast_recipients SET recipient_rank = 12011 WHERE recipient_rank = 4`)
		require.Equal(t, 1, b.failRanks(`recipient_rank = 12011`, domain.MessageStatusFailed))
		require.NoError(t, b.relaunch(id))
		run := b.hold()
		slice := domain.BroadcastSlice{Limit: 250, Ranks: 5000, Priority: 5, MaxAttempts: 6, Validity: 144 * time.Hour}
		any := func(domain.BroadcastState) bool { return true }
		for _, cursor := range []string{"4999", "9999"} {
			done, err := b.repo.RelaunchBroadcastEmails(ctx, b.id, run, slice, any)
			require.NoError(t, err)
			require.True(t, done)
			assert.Equal(t, "true "+cursor, b.broadcastField(id, "relaunch_active || ' ' || relaunch_cursor"))
			assert.Zero(t, b.requests())
		}
		// The server stops there; another one goes on.
		mustExec(t, b.db, `UPDATE broadcasts SET execution_lease_until = clock_timestamp() - INTERVAL '1 second'`)
		b.moveBroadcasts()
		assert.Equal(t, 1, b.requests())
		assert.Equal(t, "sending", b.broadcastField(id, "status"))
		b.finishBroadcast(id)
		assert.Len(t, b.marketing.received(), 1)
	})
	t.Run("nothing failed", func(t *testing.T) {
		b := newBroadcastBench(t)
		id := b.written(5)
		var refused *domain.ErrBroadcastActionRefused
		require.ErrorAs(t, b.relaunch(id), &refused)
		assert.Equal(t, domain.BroadcastRefusalNothingToRelaunch, refused.Reason)
	})
}

// failRuns makes the runs of a broadcast fail until it does, on writes that meet condition.
func (b *sendingBench) failRuns(id, table, operation, condition string) {
	b.t.Helper()
	repair := b.breakWrites(table, operation, condition)
	for range 8 {
		require.Equal(b.t, "sending", b.broadcastField(id, "status"))
		b.moveBroadcasts()
	}
	require.Equal(b.t, "failed execution_max_attempts", b.broadcastField(id, "status || ' ' || failure_reason"))
	repair()
}

// Requirements: SEND-010, SEND-013, SEND-014, SEND-067, SEND-074, SEND-078.
func TestBroadcastFailingRunEndsAsFailedThenRelaunches(t *testing.T) {
	t.Run("its emails cannot be created", func(t *testing.T) {
		b := newBroadcastBench(t)
		id := b.started(4, testBroadcast{})
		b.failRuns(id, "send_requests", "INSERT", `true`)
		assert.Equal(t, domain.BroadcastQueueCounts{NeverWrittenTo: 4, RecipientsKept: true}, b.waiting(id))
		require.Equal(t, 4, b.relaunched(id))
		b.finishBroadcast(id)
		assert.Equal(t, domain.BroadcastQueueCounts{RecipientsKept: true}, b.waiting(id))
		assert.Len(t, b.marketing.received(), 4)
		b.requireConsistent()
	})
	t.Run("its emails wait, then fail again", func(t *testing.T) {
		b := newBroadcastBench(t)
		id := b.created(4, testBroadcast{})
		mustExec(t, b.db, `UPDATE broadcasts SET status = 'failed', failed_at = now(), failure_reason = 'execution_max_attempts', next_due_at = NULL`)
		mustExec(t, b.db, `UPDATE send_requests SET status = 'paused', expires_at = now() - INTERVAL '1 day'`)
		b.sweep()
		require.Equal(t, 4, b.requests(), "they wait without expiring")
		b.marketing.onMessage(answers("550 5.7.1 no"))
		require.Equal(t, 4, b.relaunched(id))
		b.finishBroadcast(id)
		assert.LessOrEqual(t, len(b.marketing.received()), 8)
		assert.Equal(t, []string{"failed:provider_refused 4"}, b.statuses())
		b.requireConsistent()
	})
	t.Run("an attempt died before it", func(t *testing.T) {
		b := newBroadcastBench(t)
		id := b.created(1, testBroadcast{})
		claim := b.claimLetter()
		mustExec(t, b.db, `UPDATE broadcasts SET status = 'failed', failed_at = now(), failure_reason = 'execution_max_attempts', next_due_at = NULL`)
		b.endLease(claim.Request.ID)
		mustExec(t, b.db, `UPDATE send_requests SET expires_at = now() - INTERVAL '1 day'`)
		b.sweep()
		require.Equal(t, 1, b.requests())
		require.Equal(t, 1, b.relaunched(id))
		b.finishBroadcast(id)
		assert.Len(t, b.marketing.received(), 1)
		assert.Equal(t, []string{"sent 1"}, b.statuses())
	})
	t.Run("the feed of an old attempt fails after it", func(t *testing.T) {
		b := newBroadcastBench(t)
		var status atomic.Int32
		status.Store(http.StatusInternalServerError)
		url, _ := feedServer(t, &status, 0)
		id := b.created(1, testBroadcast{recipientFeed: url})
		claim := b.claimLetter()
		release := b.holdLock(`SELECT 1 FROM contacts WHERE id = $1 FOR UPDATE`, claim.Request.ContactID)
		wait := inBackground(t, "the attempt", func() { b.run(claim) })
		b.waitForLockWaiters(1)
		mustExec(t, b.db, `UPDATE broadcasts SET status = 'failed', failed_at = now(), failure_reason = 'execution_max_attempts', next_due_at = NULL`)
		require.NoError(t, b.relaunch(id))
		status.Store(http.StatusOK)
		release()
		wait()
		assert.Equal(t, "sending", b.broadcastField(id, "status"))
		b.finishBroadcast(id)
		assert.Len(t, b.marketing.received(), 1)
	})
	t.Run("an old attempt is accepted after it", func(t *testing.T) {
		b := newBroadcastBench(t)
		id := b.created(1, testBroadcast{})
		claim := b.claimLetter()
		answered := newBarrier(t, "the provider answered")
		hookAttempts(t, sending.AttemptHooks{AfterTransmit: answered.hook})
		wait := inBackground(t, "the attempt", func() { b.run(claim) })
		answered.wait()
		mustExec(t, b.db, `UPDATE broadcasts SET status = 'failed', failed_at = now(), failure_reason = 'execution_max_attempts', next_due_at = NULL`)
		require.NoError(t, b.relaunch(id))
		b.moveBroadcasts()
		answered.open()
		wait()
		b.finishBroadcast(id)
		assert.Len(t, b.marketing.received(), 1)
		assert.Equal(t, []string{"sent 1"}, b.statuses())
	})
	t.Run("an old attempt gives its email back close to its deadline", func(t *testing.T) {
		b := newBroadcastBench(t)
		id := b.created(1, testBroadcast{})
		mustExec(t, b.db, `UPDATE send_requests SET expires_at = clock_timestamp() + INTERVAL '1 second'`)
		claim := b.claimLetter()
		built := newBarrier(t, "the email is built")
		hookAttempts(t, sending.AttemptHooks{BeforeAuthorize: built.hook})
		wait := inBackground(t, "the attempt", func() { b.run(claim) })
		built.wait()
		mustExec(t, b.db, `UPDATE broadcasts SET status = 'failed', failed_at = now(), failure_reason = 'execution_max_attempts', next_due_at = NULL`)
		require.NoError(t, b.relaunch(id))
		b.moveBroadcasts()
		require.Equal(t, "false", b.broadcastField(id, "relaunch_active"))
		built.open()
		wait()
		assert.Empty(t, b.marketing.received(), "this attempt is older than the relaunch")
		b.sweep()
		b.finishBroadcast(id)
		assert.Len(t, b.marketing.received(), 1)
	})
	t.Run("only its end cannot be written", func(t *testing.T) {
		b := newBroadcastBench(t)
		id := b.created(1, testBroadcast{})
		b.run(b.claimLetter())
		b.failRuns(id, "broadcasts", "UPDATE", `NEW.status = 'completed'`)
		require.NoError(t, b.relaunch(id), "nothing failed, and it still has to end")
		b.finishBroadcast(id)
		assert.Equal(t, "completed", b.broadcastField(id, "status"))
		assert.Len(t, b.marketing.received(), 1)
		assert.Equal(t, 1, queryInt(t, b.db, `SELECT closure_seq FROM broadcasts`))
	})
	t.Run("during its test", func(t *testing.T) {
		b := newBroadcastBench(t)
		id := b.created(10, testBroadcast{test: automatic(40)})
		b.marketing.onMessage(answers("550 5.7.1 no"))
		b.sample(id)
		b.marketing.onMessage(nil)
		mustExec(t, b.db, `UPDATE broadcasts SET ab_phase = 'testing', test_sent_at = NULL, status = 'failed', failed_at = now(), failure_reason = 'execution_max_attempts', next_due_at = NULL`)
		require.NoError(t, b.relaunch(id))
		b.moveBroadcasts()
		assert.Equal(t, 4, b.requests())
		assert.Equal(t, "testing", b.broadcastField(id, "ab_phase"), "the time of the test starts once its emails left")
		b.sample(id)
		assert.Equal(t, []string{"sent 4"}, b.statuses())
	})
}

// Requirements: SEND-072, SEND-146.
func TestBroadcastRefusingAddressesLeaveRoomForTheOthers(t *testing.T) {
	b := newBroadcastBench(t)
	b.addSubscribers("news", 11_000)
	b.addBroadcast(testBroadcast{})
	create := func(limit int) {
		t.Helper()
		b.eventually("the emails are created", func() bool { b.moveBroadcasts(); return b.requests() >= limit })
		b.moveBroadcasts()
		assert.Equal(t, limit, b.requests())
	}
	create(2000)
	for _, limit := range []int{4000, 6000, 8000, 10_000} {
		// The addresses refuse, and these emails wait for another attempt.
		mustExec(t, b.db, `UPDATE send_requests SET status = 'retry', attempts = 1, eligible_at = clock_timestamp() + INTERVAL '1 hour'`)
		create(limit)
	}
	mustExec(t, b.db, `UPDATE send_requests SET status = 'retry', attempts = 1, eligible_at = clock_timestamp() + INTERVAL '1 hour'`)
	b.moveBroadcasts()
	assert.Equal(t, 10_000, b.requests(), "there is a limit to how many wait")
	mustExec(t, b.db, `UPDATE message_history SET status = 'failed', cause = 'max_attempts_exhausted' WHERE id IN (SELECT id FROM send_requests ORDER BY id LIMIT 400)`)
	mustExec(t, b.db, `DELETE FROM send_requests WHERE id IN (SELECT id FROM message_history WHERE status = 'failed')`)
	create(10_000)
}

// Requirements: SEND-058, SEND-074, SEND-095.
func TestBroadcastRelaunchDuringLateAcceptanceKeepsSent(t *testing.T) {
	ctx := context.Background()
	acceptance := func(b *sendingBench, id string) error {
		_, err := b.repo.ApplyReturn(ctx, b.id, domain.SendReturn{
			Kind: domain.SendReturnKindOtherBounce, EventID: uuid.NewString(), IntegrationID: "mkt", MessageID: id, Address: "reader1@example.test",
		})
		return err
	}
	// lost is a broadcast whose only email failed after an attempt whose answer was lost.
	lost := func(t *testing.T) (*sendingBench, string, string) {
		b := newBroadcastBench(t)
		id := b.created(1, testBroadcast{})
		mustExec(t, b.db, `UPDATE send_requests SET max_attempts = 1`)
		b.marketing.onMessage(answers(""))
		b.finishBroadcast(id)
		b.marketing.onMessage(nil)
		require.Equal(t, []string{"failed:max_attempts_exhausted 1"}, b.statuses())
		require.NoError(t, b.relaunch(id))
		return b, id, queryString(t, b.db, `SELECT id FROM message_history`)
	}
	t.Run("the relaunch first", func(t *testing.T) {
		b, id, message := lost(t)
		planned := newBarrier(t, "the relaunch")
		hookBroadcasts(t, repository.SendingHooks{BeforeRelaunchInsert: planned.hook})
		wait := b.moveInBackground()
		planned.wait()
		accepted := inBackground(t, "the acceptance", func() { assert.NoError(t, acceptance(b, message)) })
		b.waitForLockWaiters(1)
		planned.open()
		wait()
		accepted()
		assert.Equal(t, "sent", b.status(message))
		assert.Zero(t, b.requests())
		b.finishBroadcast(id)
		assert.Len(t, b.marketing.received(), 1, "the email is not sent again")
		b.requireConsistent()
	})
	t.Run("the acceptance first", func(t *testing.T) {
		b, id, message := lost(t)
		written := newBarrier(t, "the acceptance is written")
		hookBroadcasts(t, repository.SendingHooks{BeforeReturnCommit: written.hook})
		accepted := inBackground(t, "the acceptance", func() { assert.NoError(t, acceptance(b, message)) })
		written.wait()
		wait := b.moveInBackground()
		b.waitForLockWaiters(1)
		written.open()
		accepted()
		wait()
		assert.Equal(t, "sent", b.status(message))
		b.finishBroadcast(id)
		assert.Len(t, b.marketing.received(), 1)
		b.requireConsistent()
	})
	t.Run("nothing proves it", func(t *testing.T) {
		b, id, message := lost(t)
		b.addFallback("spare", domain.SendRoleMarketing)
		b.moveBroadcasts()
		assert.Equal(t, "mkt", queryString(t, b.db, `SELECT pinned_integration_id FROM send_requests WHERE id = $1`, message), "it goes back to the one that may have taken it")
		b.finishBroadcast(id)
		assert.Len(t, b.marketing.received(), 2)
	})
}

// A broadcast that went back to draft keeps the rows of its first copy for a while: its page does not count them.
func TestBroadcastBackToDraftForgetsTheRecipientsOfItsFirstCopy(t *testing.T) {
	ctx := context.Background()
	b := newBroadcastBench(t)
	id := b.started(3, testBroadcast{})
	require.NoError(t, b.control.Pause(ctx, b.id, id))
	require.EqualValues(t, 3, b.waiting(id).Pending)

	require.NoError(t, b.control.Draft(ctx, b.id, id))
	require.NoError(t, b.control.Schedule(ctx, b.id, id, time.Now().Add(time.Hour)))
	require.NoError(t, b.control.Pause(ctx, b.id, id))
	require.Equal(t, 3, b.copies(id), "the first copy is still there")
	assert.Zero(t, b.waiting(id))
}
