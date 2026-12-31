//go:build integration

package integration

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/repository"
	"github.com/Notifuse/notifuse/internal/service/sending"
)

// purge deletes a slice of what nothing needs any more in a table.
func (b *sendingBench) purge(purge domain.SendPurge, limit int) (int64, bool) {
	b.t.Helper()
	deleted, more, err := b.repo.Purge(context.Background(), b.id, purge, limit)
	require.NoError(b.t, err)
	return deleted, more
}

// purgeEverything runs one whole pass of the maintenance of a server.
func (b *sendingBench) purgeEverything() {
	b.t.Helper()
	sending.NewMaintenance(b.repo, b.log, sending.MaintenanceConfig{Budget: time.Minute}).Run(context.Background(), b.id)
}

// refusedOrder is an email that was refused for good, some time ago.
func (b *sendingBench) refusedOrder(ago string) string {
	b.t.Helper()
	id := b.send(order("ada@example.test", ""))
	b.transactional.onMessage(answers("554 5.7.1 no"))
	b.attempt()
	b.transactional.onMessage(nil)
	require.Equal(b.t, "failed:provider_refused", b.status(id))
	mustExec(b.t, b.db, `UPDATE message_history SET failed_at = clock_timestamp() - $2::interval WHERE id = $1`, id, ago)
	return id
}

// bounceSoftly applies a soft bounce of a new email.
func (b *sendingBench) bounceSoftly() {
	b.t.Helper()
	b.apply(returned(domain.SendReturnKindSoftBounce, b.sentOrder("ada@example.test")))
}

// Requirements: SEND-104, SEND-105, SEND-188.
func TestPurgeDeletesOnlyWhatNothingNeeds(t *testing.T) {
	b := newSendingBench(t)
	t.Run("the inputs of the emails", func(t *testing.T) {
		// An email that is over, or an old failure, in each status; one with a request; and inputs of nothing.
		mustExec(t, b.db, `INSERT INTO message_history (id, contact_email, template_id, channel, message_data, status, failed_at, sent_at, created_at, updated_at)
			SELECT name, 'ada@example.test', 'order', 'email', '{}', split_part(name, '-', 1), CASE WHEN name LIKE 'failed%' THEN clock_timestamp() - age::interval END, now(), now(), now()
			FROM (VALUES ('pending-1', '0'), ('pending-old', '9 days'), ('failed-new', '6 days 23 hours'), ('failed-old', '7 days 1 hour'), ('failed-again', '8 days'), ('sent-1', '0'),
				('expired-1', '0'), ('cancelled-1', '0'), ('skipped-1', '0')) e(name, age)`)
		mustExec(t, b.db, `INSERT INTO send_request_inputs (request_id, encrypted_envelope, total_size_bytes) SELECT id, 'x', 1 FROM message_history
			UNION ALL SELECT unnest(ARRAY['stray', 'stray-asked']), 'x', 1`)
		mustExec(t, b.db, `INSERT INTO send_requests (id, source_kind, role, commercial, priority, contact_email, status, eligible_at, expires_at, max_attempts)
			SELECT id, 'transactional', 'transactional', false, 1, 'ada@example.test', 'queued', now(), now() + INTERVAL '1 day', 3 FROM unnest(ARRAY['failed-again', 'stray-asked']) id`)
		deleted, _ := b.purge(domain.SendPurgeInputs, 100)
		assert.EqualValues(t, 6, deleted)
		assert.Equal(t, []string{"failed-again", "failed-new", "pending-1", "pending-old", "stray-asked"}, queryStrings(t, b.db, `SELECT request_id FROM send_request_inputs ORDER BY 1`))
	})
	t.Run("the effects, the events, the hours of the caps", func(t *testing.T) {
		mustExec(t, b.db, `INSERT INTO outbox (id, idempotency_key, kind, payload, created_at, done_at) SELECT gen_random_uuid(), name, 'timeline_event', '{}', now() - INTERVAL '40 days', now() - age::interval
			FROM (VALUES ('waiting', NULL), ('done', '23 hours'), ('old', '25 hours')) e(name, age)`)
		mustExec(t, b.db, `INSERT INTO provider_events (id, received_at) SELECT gen_random_uuid(), now() - age::interval FROM unnest(ARRAY['30 days', '32 days', '40 days']) age`)
		mustExec(t, b.db, `INSERT INTO integration_cap_buckets (integration_id, bucket_start) SELECT 'tx', date_trunc('hour', now()) - age::interval FROM unnest(ARRAY['0', '31 days', '33 days']) age`)
		for purge, want := range map[domain.SendPurge]int64{domain.SendPurgeEffects: 1, domain.SendPurgeProviderEvents: 2, domain.SendPurgeCapBuckets: 1} {
			deleted, more := b.purge(purge, 100)
			assert.Equal(t, want, deleted, purge)
			assert.False(t, more, purge)
		}
		assert.Equal(t, []string{"done", "waiting"}, queryStrings(t, b.db, `SELECT idempotency_key FROM outbox ORDER BY 1`))
		assert.Equal(t, 1, queryInt(t, b.db, `SELECT count(*) FROM provider_events`))
		assert.Equal(t, 2, queryInt(t, b.db, `SELECT count(*) FROM integration_cap_buckets`))
	})
	t.Run("the addresses", func(t *testing.T) {
		mustExec(t, b.db, `INSERT INTO address_states (address_hash, last_activity_at) SELECT contact_opt_out_hash(name), now() - age::interval
			FROM (VALUES ('new', '30 days'), ('old', '32 days'), ('blocked', '32 days'), ('lifted', '32 days'), ('bounced', '32 days')) e(name, age)`)
		mustExec(t, b.db, `INSERT INTO suppressions (address_hash, cause, active) VALUES (contact_opt_out_hash('blocked'), 'complaint', true), (contact_opt_out_hash('blocked'), 'hard_bounce', false),
			(contact_opt_out_hash('lifted'), 'complaint', false), (contact_opt_out_hash('lifted'), 'hard_bounce', false)`)
		mustExec(t, b.db, `INSERT INTO soft_bounces (address_hash, message_id, bounced_at) VALUES (contact_opt_out_hash('bounced'), 'm', now() - INTERVAL '32 days')`)
		deleted, _ := b.purge(domain.SendPurgeAddresses, 100)
		assert.EqualValues(t, 2, deleted)
		assert.Equal(t, []string{"blocked", "bounced", "new"}, queryStrings(t, b.db, `SELECT name FROM unnest(ARRAY['new', 'old', 'blocked', 'lifted', 'bounced']) name
			WHERE EXISTS (SELECT 1 FROM address_states WHERE address_hash = contact_opt_out_hash(name)) ORDER BY 1`))
		assert.Equal(t, 2, queryInt(t, b.db, `SELECT count(*) FROM suppressions`), "those of the address that is still blocked")
	})
	t.Run("a slice at a time", func(t *testing.T) {
		mustExec(t, b.db, `INSERT INTO provider_events (id, received_at) SELECT gen_random_uuid(), now() - INTERVAL '40 days' FROM generate_series(1, 5)`)
		for _, want := range []struct {
			deleted int64
			more    bool
		}{{2, true}, {2, true}, {1, false}} {
			deleted, more := b.purge(domain.SendPurgeProviderEvents, 2)
			assert.Equal(t, want.deleted, deleted)
			assert.Equal(t, want.more, more)
		}
	})
	t.Run("large inputs", func(t *testing.T) {
		mustExec(t, b.db, `DELETE FROM send_request_inputs`)
		mustExec(t, b.db, `INSERT INTO send_request_inputs (request_id, encrypted_envelope, total_size_bytes) SELECT id, 'x', 40 << 20 FROM unnest(ARRAY['sent-1', 'expired-1', 'cancelled-1']) id`)
		deleted, more := b.purge(domain.SendPurgeInputs, 100)
		assert.EqualValues(t, 2, deleted, "the size of a slice is bounded")
		assert.True(t, more)
		deleted, _ = b.purge(domain.SendPurgeInputs, 100)
		assert.EqualValues(t, 1, deleted)
	})
}

// Requirements: SEND-048, SEND-104.
func TestPurgeDuringARelaunchKeepsTheInputs(t *testing.T) {
	t.Run("the relaunch comes first", func(t *testing.T) {
		b := newSendingBench(t)
		b.addNotification("order")
		id := b.refusedOrder("6 days 23 hours 59 minutes 58 seconds")
		accepted := newBarrier(t, "the relaunch is accepted")
		repository.SetSendingHooks(&repository.SendingHooks{BeforeRelaunchInsert: accepted.hook})
		var relaunch error
		relaunched := inBackground(t, "the relaunch", func() { _, relaunch = b.admission.Relaunch(context.Background(), b.id, id) })
		accepted.wait()
		time.Sleep(2100 * time.Millisecond)
		require.Equal(t, 1, queryInt(t, b.db, `SELECT count(*) FROM message_history WHERE id = $1 AND failed_at < clock_timestamp() - INTERVAL '7 days'`, id), "the failure is now too old")
		deleted, _ := b.purge(domain.SendPurgeInputs, 100)
		assert.Zero(t, deleted, "an email being relaunched is left to a later pass")
		accepted.open()
		relaunched()
		require.NoError(t, relaunch)
		b.purgeEverything()
		b.requireConsistent()
		b.attempt()
		assert.Equal(t, "sent", b.status(id))
	})
	t.Run("the relaunch ends while the purge reads", func(t *testing.T) {
		b := newSendingBench(t)
		b.addNotification("order")
		id := b.refusedOrder("8 days")
		// The purge reads the time while it chooses: it waits there, once its statement began, and has not locked
		// the history of the email.
		mustExec(t, b.db, `CREATE SCHEMA held`)
		mustExec(t, b.db, `CREATE FUNCTION held.statement_timestamp() RETURNS timestamptz LANGUAGE plpgsql AS $$ BEGIN PERFORM pg_advisory_xact_lock_shared(4242); RETURN pg_catalog.statement_timestamp(); END $$`)
		pool := b.workspaces.pools[b.id]
		pool.SetMaxOpenConns(1)
		mustExec(t, pool, `SET search_path = held, pg_catalog, public`)
		release := b.holdLock(`SELECT pg_advisory_xact_lock(4242)`)
		var deleted int64
		purged := inBackground(t, "the purge", func() { deleted, _ = b.purge(domain.SendPurgeInputs, 100) })
		b.waitForLockWaiters(1)
		mustExec(t, b.db, `UPDATE message_history SET status = 'pending', failed_at = NULL, cause = NULL WHERE id = $1`, id)
		mustExec(t, b.db, `INSERT INTO send_requests (id, source_kind, role, commercial, priority, contact_email, status, eligible_at, expires_at, max_attempts)
			VALUES ($1, 'transactional', 'transactional', false, 1, 'ada@example.test', 'queued', now(), now() + INTERVAL '1 day', 3)`, id)
		release()
		purged()
		assert.Zero(t, deleted)
		b.requireConsistent()
	})
	t.Run("the purge comes first", func(t *testing.T) {
		b := newSendingBench(t)
		b.addNotification("order")
		id := b.refusedOrder("8 days")
		b.purgeEverything()
		_, err := b.admission.Relaunch(context.Background(), b.id, id)
		require.Error(t, err)
		assert.Equal(t, "failed:provider_refused", b.status(id))
		assert.Zero(t, b.requests())
	})
}

func TestPurgeDuringAnAddressEventKeepsTheAddress(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	id := b.sentOrder("ada@example.test")
	mustExec(t, b.db, `INSERT INTO address_states (address_hash, last_activity_at) VALUES (contact_opt_out_hash('ada@example.test'), now() - INTERVAL '60 days')
		ON CONFLICT (address_hash) DO UPDATE SET last_activity_at = excluded.last_activity_at`)
	written := newBarrier(t, "the bounce is written")
	repository.SetSendingHooks(&repository.SendingHooks{BeforeReturnCommit: written.hook})
	bounced := inBackground(t, "the bounce", func() { b.apply(returned(domain.SendReturnKindHardBounce, id)) })
	written.wait()
	deleted, _ := b.purge(domain.SendPurgeAddresses, 100)
	assert.Zero(t, deleted, "an address being written is left to a later pass")
	written.open()
	bounced()
	b.purgeEverything()
	assert.NotEmpty(t, b.blocks("ada@example.test"))
	assert.Equal(t, 1, queryInt(t, b.db, `SELECT count(*) FROM address_states`))
}

// Requirements: SEND-029.
func TestSoftBouncesFarApartStillBlockTheAddress(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	for range 4 {
		b.bounceSoftly()
	}
	require.Empty(t, b.blocks("ada@example.test"))
	mustExec(t, b.db, `UPDATE address_states SET last_activity_at = now() - INTERVAL '32 days'`)
	mustExec(t, b.db, `UPDATE soft_bounces SET bounced_at = now() - INTERVAL '32 days'`)
	b.purgeEverything()
	b.bounceSoftly()
	assert.NotEmpty(t, b.blocks("ada@example.test"))
}

// overSince makes a broadcast that ended look older.
func (b *sendingBench) overSince(id, ago string) {
	b.t.Helper()
	mustExec(b.t, b.db, `UPDATE broadcasts SET completed_at = completed_at - $2::interval, failed_at = failed_at - $2::interval, deleted_at = deleted_at - $2::interval WHERE id = $1`, id, ago)
}

func (b *sendingBench) copyState(id string) string {
	b.t.Helper()
	return b.broadcastField(id, "copy_state") + " " + fmt.Sprint(b.copies(id))
}

// Requirements: SEND-079.
func TestCopyPurgeDuringARelaunchKeepsTheAudience(t *testing.T) {
	ctx := context.Background()
	relaunchable := func(t *testing.T) (*sendingBench, string) {
		b := newBroadcastBench(t)
		id := b.written(5)
		require.Equal(t, 2, b.failRanks(`recipient_rank < 2`, domain.MessageStatusFailed))
		return b, id
	}
	var refused *domain.ErrBroadcastActionRefused

	t.Run("a copy is kept a week", func(t *testing.T) {
		b, id := relaunchable(t)
		b.overSince(id, "6 days 23 hours")
		b.purgeEverything()
		assert.Equal(t, "ready 5", b.copyState(id))
		require.NoError(t, b.control.Relaunch(ctx, b.id, id))
		b.overSince(id, "10 days")
		b.purgeEverything()
		assert.Equal(t, "ready 5", b.copyState(id), "the relaunch is under way")
		b.finishBroadcast(id)
		assert.Len(t, b.marketing.received(), 2)
	})
	t.Run("the relaunch comes just before the mark", func(t *testing.T) {
		b, id := relaunchable(t)
		b.overSince(id, "8 days")
		release := b.holdLock(`SELECT 1 FROM broadcasts WHERE id = $1 FOR UPDATE`, id)
		var err error
		relaunched := inBackground(t, "the relaunch", func() { err = b.control.Relaunch(ctx, b.id, id) })
		b.waitForLockWaiters(1)
		_, more := b.purge(domain.SendPurgeCopies, 100)
		assert.False(t, more, "a broadcast being changed is left to a later pass")
		release()
		relaunched()
		require.NoError(t, err)
		b.purgeEverything()
		assert.Equal(t, "ready 5", b.copyState(id))
		b.finishBroadcast(id)
		assert.Len(t, b.marketing.received(), 2)
	})
	t.Run("the relaunch comes during the mark", func(t *testing.T) {
		b, id := relaunchable(t)
		b.overSince(id, "8 days")
		locked := newBarrier(t, "the copy is chosen")
		hookBroadcasts(t, repository.SendingHooks{AfterCopyLock: locked.hook})
		purged := inBackground(t, "the purge", func() { b.purgeEverything() })
		locked.wait()
		var err error
		relaunched := inBackground(t, "the relaunch", func() { err = b.control.Relaunch(ctx, b.id, id) })
		b.waitForLockWaiters(1)
		locked.open()
		purged()
		relaunched()
		require.ErrorAs(t, err, &refused)
		assert.Equal(t, domain.BroadcastRefusalNoCopy, refused.Reason)
		b.purgeEverything() // the relaunch can have held the broadcast between two slices
		assert.Equal(t, "purged 0", b.copyState(id))
		assert.Equal(t, "true", b.broadcastField(id, "copy_purged_at > now() - INTERVAL '1 minute'"))
		assert.Zero(t, b.requests())
	})
	t.Run("a server stops between two slices", func(t *testing.T) {
		b, id := relaunchable(t)
		b.overSince(id, "8 days")
		b.purge(domain.SendPurgeCopies, 2)
		require.Equal(t, "purging 5", b.copyState(id))
		deleted, more := b.purge(domain.SendPurgeCopies, 2)
		assert.EqualValues(t, 2, deleted)
		assert.True(t, more)
		require.ErrorAs(t, b.control.Relaunch(ctx, b.id, id), &refused)
		assert.Equal(t, domain.BroadcastRefusalNoCopy, refused.Reason)
		b.purgeEverything()
		assert.Equal(t, "purged 0", b.copyState(id))
	})
}

func TestContactErasureDuringACopyPurgeLeavesNoRecipient(t *testing.T) {
	b := newBroadcastBench(t)
	b.addSubscribers("news", 5)
	b.pose("campaign", posedBroadcast{status: domain.BroadcastStatusCompleted, phase: domain.BroadcastABPhaseNone, copied: true, announced: true, emails: []string{"sent", "sent", "sent", "sent", "sent"}})
	b.overSince("campaign", "8 days")
	b.purge(domain.SendPurgeCopies, 2)
	require.Equal(t, "purging 5", b.copyState("campaign"))
	// The erasure deletes a recipient that the slice chose.
	release := b.holdLock(`DELETE FROM broadcast_recipients WHERE recipient_rank = (SELECT min(recipient_rank) FROM broadcast_recipients)`)
	var deleted int64
	purged := inBackground(t, "the purge", func() { deleted, _ = b.purge(domain.SendPurgeCopies, 2) })
	b.waitForLockWaiters(1)
	release()
	purged()
	assert.EqualValues(t, 1, deleted)
	assert.Equal(t, "purging 3", b.copyState("campaign"), "others are left")
	b.purgeEverything()
	assert.Equal(t, "purged 0", b.copyState("campaign"))
}

// Requirements: SEND-079.
func TestCopyPurgeOfAnAbandonedDepartureKeepsTheNewOne(t *testing.T) {
	ctx := context.Background()
	b := newBroadcastBench(t)
	id := b.started(4, testBroadcast{})
	require.NoError(t, b.control.Pause(ctx, b.id, id))
	require.NoError(t, b.control.Draft(ctx, b.id, id))
	require.Equal(t, "none 4", b.copyState(id))
	mustExec(t, b.db, `INSERT INTO broadcast_recipients (broadcast_id, departure_seq, recipient_rank, contact_id) SELECT 'gone', 1, n, gen_random_uuid() FROM generate_series(1, 3) n`)

	require.NoError(t, b.control.Schedule(ctx, b.id, id, time.Time{}))
	copied := newBarrier(t, "the new copy is written")
	hookBroadcasts(t, repository.SendingHooks{AfterAudienceCopy: copied.hook})
	departed := b.moveInBackground()
	copied.wait()
	deleted, more := b.purge(domain.SendPurgeStrayCopies, 2)
	assert.EqualValues(t, 2, deleted)
	assert.True(t, more)
	copied.open()
	departed()
	b.purgeEverything()
	assert.Equal(t, "ready 4", b.copyState(id))
	assert.Equal(t, []string{"campaign 2"}, queryStrings(t, b.db, `SELECT DISTINCT broadcast_id || ' ' || departure_seq FROM broadcast_recipients`))
	b.finishBroadcast(id)
	assert.Len(t, b.marketing.received(), 4)
}

// Requirements: SEND-069.
func TestCopyPurgeOfAFailedBroadcastEndsItsEmails(t *testing.T) {
	ctx := context.Background()
	failed := func(t *testing.T, emails ...string) *sendingBench {
		b := newBroadcastBench(t)
		b.addSubscribers("news", 4)
		b.pose("campaign", posedBroadcast{status: domain.BroadcastStatusFailed, phase: domain.BroadcastABPhaseNone, copied: true, emails: emails})
		b.overSince("campaign", "8 days")
		return b
	}
	t.Run("emails that wait and recipients without one", func(t *testing.T) {
		b := failed(t, "sent", "paused")
		mustExec(t, b.db, `UPDATE broadcasts SET relaunch_active = true, relaunch_cursor = 0`)
		b.purgeEverything()
		assert.Equal(t, "purged 0", b.copyState("campaign"))
		assert.Equal(t, []string{"cancelled:broadcast_cancelled 1", "sent 1"}, b.statuses())
		assert.Equal(t, "2 false", b.broadcastField("campaign", "settled_cancelled_count || ' ' || relaunch_active"), "the recipients nobody wrote to are still counted")
		b.requireConsistent()
		var refused *domain.ErrBroadcastActionRefused
		require.ErrorAs(t, b.control.Draft(ctx, b.id, "campaign"), &refused, "it cannot write to everyone again")
		assert.Equal(t, domain.BroadcastRefusalHasEmails, refused.Reason)
	})
	t.Run("an email is leaving", func(t *testing.T) {
		b := failed(t, "sent", "held")
		b.purgeEverything()
		assert.Equal(t, "ready 4", b.copyState("campaign"))
		b.endLease("campaign-1")
		b.purgeEverything()
		assert.Equal(t, "purged 0", b.copyState("campaign"))
		assert.Zero(t, b.requests())
	})
	t.Run("no email exists", func(t *testing.T) {
		b := failed(t)
		b.purgeEverything()
		assert.Equal(t, "none 0", b.copyState("campaign"))
		require.NoError(t, b.control.Draft(ctx, b.id, "campaign"))
		require.NoError(t, b.control.Schedule(ctx, b.id, "campaign", time.Time{}))
		b.finishBroadcast("campaign")
		assert.Len(t, b.marketing.received(), 4)
	})
	t.Run("deleted during a relaunch", func(t *testing.T) {
		b := failed(t, "failed", "failed")
		mustExec(t, b.db, `UPDATE broadcasts SET relaunch_active = true, relaunch_cursor = 0, deleted_at = now() - INTERVAL '8 days'`)
		b.purgeEverything()
		assert.Equal(t, "purged 0", b.copyState("campaign"))
	})
}

// Requirements: SEND-069.
func TestContactErasureOfTheOnlyRecipientKeepsTheBroadcastSent(t *testing.T) {
	ctx := context.Background()
	b := newBroadcastBench(t)
	id := b.created(1, testBroadcast{})
	require.NoError(t, b.control.Pause(ctx, b.id, id))
	contact := queryString(t, b.db, `SELECT contact_id FROM broadcast_recipients`)
	b.eraseContact(contact)
	mustExec(t, b.db, `DELETE FROM broadcast_recipients`)
	var refused *domain.ErrBroadcastActionRefused
	require.ErrorAs(t, b.control.Draft(ctx, b.id, id), &refused)
	assert.Equal(t, domain.BroadcastRefusalHasEmails, refused.Reason)
}

// Requirements: SEND-105.
func TestServerPurgesAWorkspaceThatSendsNothing(t *testing.T) {
	b := newSendingBench(t)
	mustExec(t, b.db, `INSERT INTO provider_events (id, received_at) SELECT gen_random_uuid(), now() - INTERVAL '40 days' FROM generate_series(1, 12000)`)
	b.start(sending.WorkerConfig{})
	b.eventually("the old events go", func() bool { return queryInt(t, b.db, `SELECT count(*) FROM provider_events`) == 0 })
}
