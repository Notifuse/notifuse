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
)

// started is a broadcast to count readers whose audience is copied, and that no run holds. None of its
// emails exists yet.
func (b *sendingBench) started(count int, broadcast testBroadcast) string {
	b.t.Helper()
	b.addSubscribers("news", count)
	id := b.addBroadcast(broadcast)
	run := b.depart()
	require.NoError(b.t, b.repo.ReleaseBroadcast(context.Background(), b.id, run, time.Millisecond))
	return id
}

// statuses describes the emails of the broadcasts: how many have each outcome.
func (b *sendingBench) statuses() []string {
	b.t.Helper()
	return queryStrings(b.t, b.db, `SELECT status || COALESCE(':' || cause, '') || ' ' || count(*) FROM message_history GROUP BY status, cause ORDER BY 1`)
}

// ends counts the times the end of a broadcast was announced.
func (b *sendingBench) ends(id string) int {
	b.t.Helper()
	return queryInt(b.t, b.db, `SELECT count(*) FROM outbox WHERE kind = 'broadcast_finished_webhook' AND payload->>'broadcast_id' = $1`, id)
}

// breakWrites makes the writes of a table that meet condition fail until repair.
func (b *sendingBench) breakWrites(table, operation, condition string) (repair func()) {
	b.t.Helper()
	mustExec(b.t, b.db, `CREATE SEQUENCE broken_writes`)
	mustExec(b.t, b.db, `CREATE FUNCTION break_write() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM nextval('broken_writes'); RAISE EXCEPTION 'broken'; END $$`)
	mustExec(b.t, b.db, `CREATE TRIGGER break_write BEFORE `+operation+` ON `+table+` FOR EACH ROW WHEN (`+condition+`) EXECUTE FUNCTION break_write()`)
	return func() {
		b.t.Helper()
		require.Equal(b.t, "true", queryString(b.t, b.db, `SELECT is_called::text FROM broken_writes`), "a write failed")
		mustExec(b.t, b.db, `DROP TRIGGER break_write ON `+table)
		mustExec(b.t, b.db, `DROP FUNCTION break_write()`)
		mustExec(b.t, b.db, `DROP SEQUENCE broken_writes`)
	}
}

// Requirements: SEND-015, SEND-065, SEND-070.
func TestBroadcastTwoRunsCreateEachEmailOnce(t *testing.T) {
	b := newBroadcastBench(t)
	id := b.started(10, testBroadcast{})
	reading := newBarrier(t, "the first run has its recipients")
	hookBroadcasts(t, repository.SendingHooks{BeforeBroadcastLock: reading.hook})
	first := b.moveInBackground()
	reading.wait()
	mustExec(t, b.db, `UPDATE broadcasts SET execution_lease_until = clock_timestamp() - INTERVAL '1 second'`)
	token := b.broadcastField(id, "execution_token")
	b.moveBroadcasts()
	assert.NotEqual(t, token, b.broadcastField(id, "execution_token"))
	assert.Equal(t, 10, b.requests())
	reading.open()
	first()
	assert.Equal(t, 10, b.requests(), "the first run wrote nothing")
	assert.Equal(t, 10, queryInt(t, b.db, `SELECT count(DISTINCT contact_id) FROM message_history`))
	b.finishBroadcast(id)
	assert.Len(t, b.marketing.received(), 10)
	b.requireConsistent()
}

// Requirements: SEND-070, SEND-082, SEND-167.
func TestBroadcastAddressChangeDuringCreationUsesTheNewAddress(t *testing.T) {
	rename := `UPDATE contacts SET email = 'new@example.test' WHERE email = 'reader1@example.test'`
	t.Run("before", func(t *testing.T) {
		b := newBroadcastBench(t)
		id := b.started(2, testBroadcast{})
		mustExec(t, b.db, rename)
		b.finishBroadcast(id)
		assert.Equal(t, []string{"new@example.test sent", "reader2@example.test sent"}, queryStrings(t, b.db, `SELECT contact_email || ' ' || status FROM message_history ORDER BY 1`))
	})
	t.Run("the change is being written", func(t *testing.T) {
		b := newBroadcastBench(t)
		id := b.started(2, testBroadcast{})
		commit := b.holdLock(rename)
		wait := b.moveInBackground()
		b.waitForLockWaiters(1)
		commit()
		wait()
		b.finishBroadcast(id)
		assert.Equal(t, []string{"new@example.test sent", "reader2@example.test sent"}, queryStrings(t, b.db, `SELECT contact_email || ' ' || status FROM message_history ORDER BY 1`))
	})
	t.Run("the emails are being written", func(t *testing.T) {
		b := newBroadcastBench(t)
		id := b.started(2, testBroadcast{})
		locked := newBarrier(t, "the contacts are locked")
		hookBroadcasts(t, repository.SendingHooks{BeforeBroadcastLock: locked.hook})
		wait := b.moveInBackground()
		locked.wait()
		renamed := inBackground(t, "the change of address", func() { mustExec(t, b.db, rename) })
		b.waitForLockWaiters(1)
		locked.open()
		wait()
		renamed()
		b.finishBroadcast(id)
		for _, message := range b.marketing.received() {
			assert.NotContains(t, message.Recipients, "reader1@example.test", "nothing goes to the old address")
		}
		b.requireConsistent()
	})
}

// Requirements: SEND-010, SEND-015, SEND-071.
func TestBroadcastContactDeletionDuringCreationFinishes(t *testing.T) {
	for name, during := range map[string]bool{"before": false, "during": true} {
		t.Run(name, func(t *testing.T) {
			b := newBroadcastBench(t)
			id := b.started(3, testBroadcast{})
			gone := b.contactID("reader1@example.test")
			if during {
				commit := b.holdLock(`DELETE FROM contacts WHERE id = $1`, gone)
				wait := b.moveInBackground()
				b.waitForLockWaiters(1)
				commit()
				wait()
			} else {
				b.eraseContact(gone)
			}
			b.finishBroadcast(id)
			assert.Equal(t, "completed 2 0", b.broadcastField(id, "status || ' ' || audience_total || ' ' || settled_expired_count"))
			assert.Len(t, b.marketing.received(), 2)
			b.requireConsistent()
		})
	}
}

// Requirements: SEND-012, SEND-062, SEND-063, SEND-068, SEND-119.
func TestBroadcastCancelDuringAttemptsAnnouncesTheEndOnce(t *testing.T) {
	ctx := context.Background()
	t.Run("an email is leaving", func(t *testing.T) {
		b := newBroadcastBench(t)
		id := b.created(3, testBroadcast{})
		claim := b.claimLetter()
		leaving := newBarrier(t, "the call to the provider")
		hookAttempts(t, sending.AttemptHooks{BeforeTransmit: leaving.hook})
		wait := inBackground(t, "the attempt", func() { b.run(claim) })
		leaving.wait()
		require.NoError(t, b.control.Cancel(ctx, b.id, id))
		b.moveBroadcasts()
		assert.Equal(t, 1, b.requests(), "the others are cancelled")
		assert.Zero(t, b.ends(id), "its end waits for the last email")
		leaving.open()
		wait()
		b.moveBroadcasts()
		b.moveBroadcasts()
		assert.Equal(t, 1, b.ends(id))
		assert.Equal(t, "cancelled", b.broadcastField(id, "status"))
		assert.Equal(t, []string{"cancelled:broadcast_cancelled 2", "sent 1"}, b.statuses())
		b.requireConsistent()
	})
	t.Run("an email is given back, and nothing can send it", func(t *testing.T) {
		b := newBroadcastBench(t)
		id := b.created(1, testBroadcast{})
		claim := b.claimLetter()
		built := newBarrier(t, "the email is built")
		hookAttempts(t, sending.AttemptHooks{BeforeAuthorize: built.hook})
		wait := inBackground(t, "the attempt", func() { b.run(claim) })
		built.wait()
		require.NoError(t, b.control.Cancel(ctx, b.id, id))
		b.disable("mkt", true)
		b.moveBroadcasts()
		assert.Zero(t, b.ends(id))
		built.open()
		wait()
		assert.Empty(t, b.marketing.received())
		b.moveBroadcasts()
		assert.Equal(t, 1, b.ends(id))
		assert.Zero(t, b.requests())
		b.requireConsistent()
	})
	t.Run("its runs fail", func(t *testing.T) {
		b := newBroadcastBench(t)
		id := b.created(1, testBroadcast{})
		require.NoError(t, b.control.Cancel(ctx, b.id, id))
		repair := b.breakWrites("broadcasts", "UPDATE", `NEW.completed_at IS NOT NULL`)
		mustExec(t, b.db, `UPDATE broadcasts SET execution_attempts = 20`)
		for range 3 {
			b.moveBroadcasts()
			assert.Equal(t, "cancelled", b.broadcastField(id, "status"))
		}
		repair()
		b.moveBroadcasts()
		assert.Equal(t, 1, b.ends(id))
	})
}

// Requirements: SEND-062.
func TestBroadcastCancelDuringCreationKeepsNoOpenEmail(t *testing.T) {
	ctx := context.Background()
	t.Run("between the read of the recipients and the lock", func(t *testing.T) {
		b := newBroadcastBench(t)
		id := b.started(5, testBroadcast{})
		reading := newBarrier(t, "the run has its recipients")
		hookBroadcasts(t, repository.SendingHooks{BeforeBroadcastLock: reading.hook})
		wait := b.moveInBackground()
		reading.wait()
		require.NoError(t, b.control.Cancel(ctx, b.id, id))
		reading.open()
		wait()
		assert.Zero(t, b.requests())
		b.moveBroadcasts()
		assert.Equal(t, "cancelled 5", b.broadcastField(id, "status || ' ' || settled_cancelled_count"))
		assert.EqualValues(t, 5, b.waiting(id).NeverWrittenTo)
		assert.Equal(t, 1, b.ends(id))
	})
	t.Run("between two steps of a relaunch, then for too long", func(t *testing.T) {
		b := newBroadcastBench(t)
		id := b.created(3, testBroadcast{})
		b.failEverything(id)
		require.NoError(t, b.relaunch(id))
		b.moveBroadcasts()
		mustExec(t, b.db, `UPDATE broadcasts SET relaunch_active = true, relaunch_cursor = '0'`)
		require.NoError(t, b.control.Cancel(ctx, b.id, id))
		mustExec(t, b.db, `UPDATE broadcasts SET started_at = started_at - INTERVAL '30 days'`)
		b.moveBroadcasts()
		assert.Equal(t, 2, b.ends(id), "the end of the first time, then this one")
		assert.Zero(t, b.requests())
		b.requireConsistent()
	})
	t.Run("a provider answers at the same time", func(t *testing.T) {
		b := newBroadcastBench(t)
		id := b.created(3, testBroadcast{})
		b.marketing.onMessage(answers(""))
		claim := b.claimLetter()
		b.run(claim) // its answer was lost
		b.marketing.onMessage(nil)
		require.Equal(t, "pending", b.status(claim.Request.ID))
		require.NoError(t, b.control.Cancel(ctx, b.id, id))
		written := newBarrier(t, "the return is written")
		hookBroadcasts(t, repository.SendingHooks{BeforeReturnCommit: written.hook})
		accepted := inBackground(t, "the return", func() {
			_, err := b.repo.ApplyReturn(ctx, b.id, domain.SendReturn{
				Kind: domain.SendReturnKindOtherBounce, EventID: uuid.NewString(), IntegrationID: "mkt", MessageID: claim.Request.ID, Address: claim.Request.ContactEmail,
			})
			assert.NoError(t, err)
		})
		written.wait()
		wait := b.moveInBackground()
		b.waitForLockWaiters(1)
		written.open()
		accepted()
		wait()
		b.moveBroadcasts()
		assert.Equal(t, 1, b.ends(id))
		assert.Equal(t, []string{"cancelled:broadcast_cancelled 2", "sent 1"}, b.statuses())
		b.requireConsistent()
	})
}

// failEverything makes every email of a broadcast fail, and lets the broadcast end.
func (b *sendingBench) failEverything(id string) {
	b.t.Helper()
	b.marketing.onMessage(answers("550 5.7.1 no"))
	b.finishBroadcast(id)
	b.marketing.onMessage(nil)
	require.Equal(b.t, "completed", b.broadcastField(id, "status"))
}

// Requirements: SEND-065.
func TestBroadcastLastFailedRunDuringAResumeKeepsSending(t *testing.T) {
	b := newBroadcastBench(t)
	ctx := context.Background()
	id := b.started(3, testBroadcast{})
	repair := b.breakWrites("send_requests", "INSERT", `true`)
	mustExec(t, b.db, `UPDATE broadcasts SET execution_attempts = 7`)
	failing := newBarrier(t, "the run gives up")
	hookBroadcasts(t, repository.SendingHooks{BeforeBroadcastFailure: failing.hook})
	wait := b.moveInBackground()
	failing.wait()
	require.NoError(t, b.control.Pause(ctx, b.id, id))
	require.NoError(t, b.control.Resume(ctx, b.id, id))
	run := b.hold()
	failing.open()
	wait()
	assert.Equal(t, "sending", b.broadcastField(id, "status"), "the old run says nothing of it")
	assert.Equal(t, run.Token, b.broadcastField(id, "execution_token"))
	require.NoError(t, b.repo.ReleaseBroadcast(ctx, b.id, run, time.Millisecond))
	repair()
	b.finishBroadcast(id)
	assert.Len(t, b.marketing.received(), 3)
}

// Requirements: SEND-073.
func TestBroadcastTemplateSavedDuringTheRunKeepsItsVersion(t *testing.T) {
	b := newBroadcastBench(t)
	ctx := context.Background()
	id := b.created(3, testBroadcast{})
	save := func(body string) {
		t.Helper()
		template, err := b.templates.GetTemplateByID(ctx, b.id, "letter", 0)
		require.NoError(t, err)
		source := fmt.Sprintf(`<mjml><mj-body><mj-section><mj-column><mj-text>%s</mj-text></mj-column></mj-section></mj-body></mjml>`, body)
		template.Email.MjmlSource = &source
		require.NoError(t, b.templates.UpdateTemplate(ctx, b.id, template, 0))
	}
	last := func() string {
		messages := b.marketing.received()
		return messages[len(messages)-1].Data
	}
	save("Second text")
	b.run(b.claimLetter())
	assert.Contains(t, last(), "Hello Reader", "the text of the departure")
	require.NoError(t, b.control.Pause(ctx, b.id, id))
	require.NoError(t, b.control.Resume(ctx, b.id, id))
	b.run(b.claimLetter())
	assert.Contains(t, last(), "Second text")

	// The last one fails, and is sent again at once with a third text.
	b.marketing.onMessage(answers("550 5.7.1 no"))
	b.finishBroadcast(id)
	b.marketing.onMessage(nil)
	save("Third text")
	require.NoError(t, b.relaunch(id))
	b.finishBroadcast(id)
	assert.Contains(t, last(), "Third text")
	assert.Equal(t, []string{"1", "2", "3"}, queryStrings(t, b.db, `SELECT template_version FROM message_history ORDER BY 1`))
}
