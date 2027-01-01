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

// newBroadcastBench is a bench with the templates and the lists the broadcasts of the tests use.
func newBroadcastBench(t *testing.T) *sendingBench {
	b := newSendingBench(t)
	b.addTemplate("letter", domain.TemplateCategoryMarketing, `Hello {{ contact.first_name }}`)
	b.addTemplate("other", domain.TemplateCategoryMarketing, `Other {{ contact.first_name }}`)
	b.addList("news", false)
	b.addList("offers", false)
	return b
}

// broadcastsDue makes the broadcasts that wait for a time look at it now.
func (b *sendingBench) broadcastsDue() {
	b.t.Helper()
	mustExec(b.t, b.db, `UPDATE broadcasts SET next_due_at = clock_timestamp() - INTERVAL '1 millisecond' WHERE next_due_at IS NOT NULL AND execution_token IS NULL`)
}

// moveBroadcasts makes one server work on every broadcast that has something to do.
func (b *sendingBench) moveBroadcasts() {
	b.t.Helper()
	b.broadcastsDue()
	_, err := b.broadcasts.Run(context.Background(), b.id, func() {})
	require.NoError(b.t, err)
}

// moveInBackground does the same beside the test.
func (b *sendingBench) moveInBackground() (wait func()) {
	b.t.Helper()
	b.broadcastsDue()
	return inBackground(b.t, "the run of the broadcasts", func() {
		_, err := b.broadcasts.Run(context.Background(), b.id, func() {})
		assert.NoError(b.t, err)
	})
}

// finishBroadcast lets a server send everything a broadcast has, to its end.
func (b *sendingBench) finishBroadcast(id string) {
	b.t.Helper()
	require.NoError(b.t, b.index.WorkAdded(context.Background(), b.id, domain.SendRoleMarketing))
	worker := b.newServer(sending.WorkerConfig{})
	require.NoError(b.t, worker.Start(context.Background()))
	defer worker.Stop()
	b.eventually("the broadcast ends", func() bool {
		b.broadcastsDue()
		b.makeDue()
		return b.broadcastField(id, "completed_at IS NOT NULL") == "true"
	})
}

func (b *sendingBench) copies(id string) int {
	b.t.Helper()
	return queryInt(b.t, b.db, `SELECT count(*) FROM broadcast_recipients WHERE broadcast_id = $1`, id)
}

func hookBroadcasts(t *testing.T, hooks repository.SendingHooks) {
	t.Helper()
	repository.SetSendingHooks(&hooks)
	t.Cleanup(func() { repository.SetSendingHooks(nil) })
}

// Nothing else wakes a workspace that has only a scheduled broadcast.
//
// Requirements: SEND-016, SEND-121.
func TestBroadcastWakesItsWorkspaceWhenItIsDue(t *testing.T) {
	ctx := context.Background()
	b := newBroadcastBench(t)
	next := func() *time.Time {
		due, err := b.repo.NextDue(ctx, b.id, domain.SendDueQuery{Known: []string{"mkt"}})
		require.NoError(t, err)
		assert.Nil(t, due.Transactional)
		return due.General
	}
	b.addSubscribers("news", 3)
	id := b.addBroadcast(testBroadcast{})
	mustExec(t, b.db, `UPDATE broadcasts SET status = 'draft', scheduled_at = NULL, next_due_at = NULL`)
	require.Nil(t, next(), "a draft has nothing to do")

	at := time.Now().Add(time.Hour)
	require.NoError(t, b.control.Schedule(ctx, b.id, id, at))
	due := next()
	require.NotNil(t, due)
	assert.WithinDuration(t, at, *due, time.Second)

	require.NoError(t, b.reschedule(id, time.Time{}))
	run, err := b.repo.ClaimBroadcast(ctx, b.id, testLease, testDepartureLease)
	require.NoError(t, err)
	require.NotNil(t, run)
	due = next()
	require.NotNil(t, due, "another server takes it when the lease ends")
	assert.WithinDuration(t, time.Now().Add(testDepartureLease), *due, 10*time.Second)

	mustExec(t, b.db, `UPDATE broadcasts SET deleted_at = now()`)
	assert.Nil(t, next(), "a deleted one never comes back")
}

// late moves the time of a scheduled broadcast to the past, as an outage does.
func (b *sendingBench) late(id string, by time.Duration) {
	b.t.Helper()
	mustExec(b.t, b.db, `UPDATE broadcasts SET scheduled_at = clock_timestamp() - $2::interval, next_due_at = clock_timestamp() - $2::interval WHERE id = $1`,
		id, fmt.Sprintf("%d milliseconds", by.Milliseconds()))
}

// Servers that were down for days find broadcasts whose time is long gone: what they say may no longer be true.
//
// Requirements: SEND-016, SEND-109.
func TestBroadcastADayLateWaitsForItsUser(t *testing.T) {
	ctx := context.Background()
	const day = 24 * time.Hour
	for name, test := range map[string]struct {
		by            time.Duration
		noIntegration bool
		paused        bool
	}{
		"just under a day":            {by: day - 10*time.Minute},
		"just over a day":             {by: day + time.Second, paused: true},
		"a month":                     {by: 30 * day, paused: true},
		"a month without integration": {by: 30 * day, noIntegration: true, paused: true},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBroadcastBench(t)
			b.addSubscribers("news", 2)
			id := b.addBroadcast(testBroadcast{})
			b.late(id, test.by)
			var integrations domain.Integrations
			if test.noIntegration {
				b.change(func(workspace *domain.Workspace) { integrations, workspace.Integrations = workspace.Integrations, nil })
			}
			_, err := b.broadcasts.Run(ctx, b.id, func() {})
			require.NoError(t, err)
			if !test.paused {
				assert.Equal(t, "sending", b.broadcastField(id, "status"))
				b.finishBroadcast(id)
				assert.Len(t, b.marketing.received(), 2)
				return
			}
			assert.Equal(t, "paused late true", b.broadcastField(id, "status || ' ' || pause_cause || ' ' || (next_due_at IS NULL AND execution_token IS NULL AND started_at IS NULL)"))
			assert.Zero(t, b.copies(id))
			run, err := b.repo.ClaimBroadcast(ctx, b.id, testLease, testDepartureLease)
			require.NoError(t, err)
			assert.Nil(t, run, "nothing but its user resumes it")

			if test.noIntegration {
				b.change(func(workspace *domain.Workspace) { workspace.Integrations = integrations })
			}
			require.NoError(t, b.control.Resume(ctx, b.id, id))
			b.finishBroadcast(id)
			assert.Len(t, b.marketing.received(), 2, "its user resumed it")
			b.requireConsistent()
		})
	}
}

// The server that departs it read it a moment before the day was over.
//
// Requirements: SEND-109.
func TestBroadcastThatBecomesLateDuringItsDepartureWaitsForItsUser(t *testing.T) {
	ctx := context.Background()
	b := newBroadcastBench(t)
	b.addSubscribers("news", 2)
	id := b.addBroadcast(testBroadcast{})
	b.late(id, 23*time.Hour)
	run := b.hold()
	mustExec(t, b.db, `UPDATE broadcasts SET scheduled_at = scheduled_at - INTERVAL '2 hours'`)

	require.ErrorIs(t, b.repo.DepartBroadcast(ctx, b.id, run, domain.BroadcastDeparture{Timezone: "UTC", Within: time.Minute}), domain.ErrBroadcastRunLost)
	assert.Equal(t, "scheduled", b.broadcastField(id, "status"))
	assert.Zero(t, b.copies(id))
	mustExec(t, b.db, `UPDATE broadcasts SET execution_lease_until = clock_timestamp() - INTERVAL '1 second'`)
	_, err := b.broadcasts.Run(ctx, b.id, func() {})
	require.NoError(t, err)
	assert.Equal(t, "paused late", b.broadcastField(id, "status || ' ' || pause_cause"))
}

// reschedule gives another date to a broadcast that is scheduled, by the draft.
func (b *sendingBench) reschedule(id string, at time.Time) error {
	if err := b.control.Draft(context.Background(), b.id, id); err != nil {
		return err
	}
	return b.control.Schedule(context.Background(), b.id, id, at)
}

// The user gives a new date while a server is about to pause the broadcast for its delay.
//
// Requirements: SEND-016, SEND-109.
func TestScheduleDuringThePauseOfALateBroadcastKeepsTheNewDate(t *testing.T) {
	ctx := context.Background()
	b := newBroadcastBench(t)
	b.addSubscribers("news", 2)
	id := b.addBroadcast(testBroadcast{})
	b.late(id, 48*time.Hour)
	run := b.hold()

	require.NoError(t, b.reschedule(id, time.Now().Add(time.Hour)))
	require.ErrorIs(t, b.repo.PauseBroadcastRun(ctx, b.id, run, domain.BroadcastPauseCauseLate), domain.ErrBroadcastRunLost)
	assert.Equal(t, "scheduled true", b.broadcastField(id, "status || ' ' || (next_due_at = scheduled_at AND scheduled_at > clock_timestamp() + INTERVAL '50 minutes' AND pause_cause IS NULL)"))
	b.requireConsistent()
}

// Requirements: SEND-016, SEND-076.
func TestBroadcastScheduledLeavesAtTheTimeInForce(t *testing.T) {
	b := newBroadcastBench(t)
	ctx := context.Background()
	b.addSubscribers("news", 3)
	id := b.addBroadcast(testBroadcast{})
	mustExec(t, b.db, `UPDATE broadcasts SET status = 'draft', scheduled_at = NULL, next_due_at = NULL`)

	require.NoError(t, b.control.Schedule(ctx, b.id, id, time.Now().Add(time.Hour)))
	var refused *domain.ErrBroadcastActionRefused
	require.ErrorAs(t, b.control.Schedule(ctx, b.id, id, time.Time{}), &refused, "a call sent twice does not move its date")
	assert.Equal(t, domain.BroadcastRefusalStatus, refused.Reason)
	run, err := b.repo.ClaimBroadcast(ctx, b.id, testLease, testDepartureLease)
	require.NoError(t, err)
	assert.Nil(t, run, "it is not its time")

	require.NoError(t, b.reschedule(id, time.Now().Add(-48*time.Hour)))
	assert.Equal(t, "true", b.broadcastField(id, "next_due_at = scheduled_at AND scheduled_at > clock_timestamp() - INTERVAL '1 minute'"), "a time that is past is now")

	// It is put off while a server copies its audience.
	require.NoError(t, b.reschedule(id, time.Time{}))
	copied := newBarrier(t, "the end of the copy")
	hookBroadcasts(t, repository.SendingHooks{AfterAudienceCopy: copied.hook})
	wait := inBackground(t, "the departure", func() { _, _ = b.broadcasts.Run(ctx, b.id, func() {}) })
	copied.wait()
	require.NoError(t, b.reschedule(id, time.Now().Add(2*time.Hour)))
	copied.open()
	wait()
	assert.Equal(t, "scheduled", b.broadcastField(id, "status"))
	assert.Zero(t, b.copies(id))
	assert.Equal(t, "true", b.broadcastField(id, "next_due_at > clock_timestamp() + INTERVAL '1 hour'"))

	// Brought forward, two servers look at it at once: it leaves once.
	require.NoError(t, b.reschedule(id, time.Time{}))
	again := newBarrier(t, "the end of the next copy")
	hookBroadcasts(t, repository.SendingHooks{AfterAudienceCopy: again.hook})
	other := inBackground(t, "the other server", func() { _, _ = b.broadcasts.Run(ctx, b.id, func() {}) })
	again.wait()
	_, err = b.broadcasts.Run(ctx, b.id, func() {})
	require.NoError(t, err)
	assert.Equal(t, "scheduled", b.broadcastField(id, "status"), "the one that comes second leaves it to the first")
	again.open()
	other()
	assert.Equal(t, "sending 1", b.broadcastField(id, "status || ' ' || departure_seq"))
	assert.Equal(t, 3, b.copies(id))
	assert.Equal(t, 3, b.requests())
}

// Requirements: SEND-013, SEND-067, SEND-076.
func TestBroadcastWithoutTransactionalIntegrationStaysScheduled(t *testing.T) {
	ctx := context.Background()
	for _, missing := range []string{"tx", "mkt"} {
		t.Run(missing, func(t *testing.T) {
			b := newBroadcastBench(t)
			b.addSubscribers("news", 2)
			id := b.addBroadcast(testBroadcast{})
			b.disable(missing, true)
			mustExec(t, b.db, `UPDATE broadcasts SET status = 'draft'`)
			for name, at := range map[string]time.Time{"now": {}, "later": time.Now().Add(time.Hour)} {
				var refused *domain.ErrBroadcastActionRefused
				require.ErrorAs(t, b.control.Schedule(ctx, b.id, id, at), &refused, name)
				assert.Equal(t, domain.BroadcastRefusalNoIntegration, refused.Reason)
			}
			mustExec(t, b.db, `UPDATE broadcasts SET status = 'scheduled'`)
			b.moveBroadcasts()
			b.moveBroadcasts()
			assert.Equal(t, "scheduled 0", b.broadcastField(id, "status || ' ' || execution_attempts"), "waiting is not a failure")
			assert.Zero(t, b.copies(id))

			b.disable(missing, false)
			b.finishBroadcast(id)
			assert.Len(t, b.marketing.received(), 2)
		})
	}
}

func TestBroadcastPauseDuringTheAudienceCopyIsImmediate(t *testing.T) {
	ctx := context.Background()
	offers := "offers"
	for name, tt := range map[string]struct {
		act    func(*sendingBench, string) error
		status string
		// again makes the broadcast leave after that.
		again    func(*sendingBench, string) error
		audience int
	}{
		"pause": {func(b *sendingBench, id string) error { return b.control.Pause(ctx, b.id, id) }, "paused",
			func(b *sendingBench, id string) error {
				if err := b.control.Edit(ctx, b.id, id, domain.BroadcastEdit{List: &offers}); err != nil {
					return err
				}
				return b.control.Resume(ctx, b.id, id)
			}, 1},
		"cancel": {func(b *sendingBench, id string) error { return b.control.Cancel(ctx, b.id, id) }, "cancelled", nil, 0},
		"put off": {func(b *sendingBench, id string) error {
			return b.reschedule(id, time.Now().Add(time.Hour))
		}, "scheduled", nil, 0},
		"draft": {func(b *sendingBench, id string) error { return b.control.Draft(ctx, b.id, id) }, "draft",
			func(b *sendingBench, id string) error { return b.control.Schedule(ctx, b.id, id, time.Time{}) }, 3},
		"another list": {func(b *sendingBench, id string) error {
			return b.control.Edit(ctx, b.id, id, domain.BroadcastEdit{List: &offers})
		}, "scheduled", func(*sendingBench, string) error { return nil }, 1},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBroadcastBench(t)
			readers := b.addSubscribers("news", 3)
			b.addToList(readers[0], "offers", domain.ContactListStatusActive)
			id := b.addBroadcast(testBroadcast{})
			copied := newBarrier(t, "the end of the copy")
			hookBroadcasts(t, repository.SendingHooks{AfterAudienceCopy: copied.hook})
			wait := b.moveInBackground()
			copied.wait()

			start := time.Now()
			require.NoError(t, tt.act(b, id))
			assert.Less(t, time.Since(start), 2*time.Second, "it does not wait for the copy")
			assert.Equal(t, tt.status, b.broadcastField(id, "status"))
			copied.open()
			wait()

			if tt.again == nil {
				assert.Equal(t, tt.status, b.broadcastField(id, "status"))
				assert.Zero(t, b.copies(id), "nothing is left of the copy")
				assert.Zero(t, b.requests())
				return
			}
			require.NoError(t, tt.again(b, id))
			b.moveBroadcasts()
			assert.Equal(t, "sending", b.broadcastField(id, "status"))
			assert.Len(t, b.recipients(id), tt.audience)
			b.finishBroadcast(id)
			assert.Len(t, b.marketing.received(), tt.audience)
		})
	}
}

// Requirements: SEND-065, SEND-070.
func TestBroadcastResumeDuringAnOldAudienceCopyKeepsOneCopy(t *testing.T) {
	b := newBroadcastBench(t)
	ctx := context.Background()
	b.addSubscribers("news", 3)
	id := b.addBroadcast(testBroadcast{})
	copied := newBarrier(t, "the end of the first copy")
	hookBroadcasts(t, repository.SendingHooks{AfterAudienceCopy: copied.hook})
	wait := b.moveInBackground()
	copied.wait()
	require.NoError(t, b.control.Pause(ctx, b.id, id))
	require.NoError(t, b.control.Resume(ctx, b.id, id))
	second := b.moveInBackground()
	b.waitForLockWaiters(1) // the second copy meets the rows of the first one
	copied.open()
	wait()
	second()
	b.eventually("it leaves", func() bool { b.moveBroadcasts(); return b.broadcastField(id, "status") == "sending" })
	assert.Equal(t, 3, b.copies(id))
	b.finishBroadcast(id)
	assert.Len(t, b.marketing.received(), 3)
}

// Requirements: SEND-010, SEND-015, SEND-065, SEND-121, SEND-186.
func TestBroadcastServerLostDuringTheAudienceCopyStartsAgain(t *testing.T) {
	ctx := context.Background()
	t.Run("its connection is cut", func(t *testing.T) {
		b := newBroadcastBench(t)
		b.addSubscribers("news", 3)
		id := b.addBroadcast(testBroadcast{})
		copied := newBarrier(t, "the end of the copy")
		hookBroadcasts(t, repository.SendingHooks{AfterAudienceCopy: copied.hook})
		run := b.hold()
		var failure error
		wait := inBackground(t, "the departure", func() { failure = b.repo.DepartBroadcast(ctx, b.id, run, testDeparture) })
		copied.wait()
		assert.Equal(t, 1, queryInt(t, b.db, `SELECT count(pg_terminate_backend(pid)) FROM pg_stat_activity WHERE datname = current_database() AND state = 'idle in transaction'`))
		copied.open()
		wait()
		require.Error(t, failure)
		assert.Zero(t, b.copies(id))
		again, err := b.repo.ClaimBroadcast(ctx, b.id, testLease, testDepartureLease)
		require.NoError(t, err)
		assert.Nil(t, again, "the lease is still the one of the lost server")
		mustExec(t, b.db, `UPDATE broadcasts SET execution_lease_until = clock_timestamp() - INTERVAL '1 second'`)
		b.finishBroadcast(id)
		assert.Len(t, b.marketing.received(), 3)
	})
	t.Run("its lease ends", func(t *testing.T) {
		b := newBroadcastBench(t)
		b.addSubscribers("news", 3)
		id := b.addBroadcast(testBroadcast{})
		copied := newBarrier(t, "the end of the copy")
		hookBroadcasts(t, repository.SendingHooks{AfterAudienceCopy: copied.hook})
		run := b.hold()
		var failure error
		wait := inBackground(t, "the departure", func() { failure = b.repo.DepartBroadcast(ctx, b.id, run, testDeparture) })
		copied.wait()
		mustExec(t, b.db, `UPDATE broadcasts SET execution_lease_until = clock_timestamp() - INTERVAL '1 second'`)
		copied.open()
		wait()
		assert.ErrorIs(t, failure, domain.ErrBroadcastRunLost, "the token is the same, and the lease is over")
		assert.Zero(t, b.copies(id))
		assert.Equal(t, "scheduled", b.broadcastField(id, "status"))
	})
	t.Run("its transaction stays open", func(t *testing.T) {
		b := newBroadcastBench(t)
		b.addSubscribers("news", 3)
		id := b.addBroadcast(testBroadcast{})
		copied := newBarrier(t, "the end of the copy")
		hookBroadcasts(t, repository.SendingHooks{AfterAudienceCopy: copied.hook})
		run := b.hold()
		var failure error
		wait := inBackground(t, "the departure", func() {
			failure = b.repo.DepartBroadcast(ctx, b.id, run, domain.BroadcastDeparture{Timezone: "UTC", Within: time.Second})
		})
		copied.wait()
		b.eventually("the open transaction is ended", func() bool {
			return queryInt(t, b.db, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND state LIKE 'idle in transaction%'`) == 0
		})
		copied.open()
		wait()
		require.Error(t, failure)
		assert.Zero(t, b.copies(id))
	})
}

// Requirements: SEND-071.
func TestBroadcastSubscriptionDuringTheBroadcastStaysOutside(t *testing.T) {
	b := newBroadcastBench(t)
	ctx := context.Background()
	b.addSubscribers("news", 2)
	id := b.addBroadcast(testBroadcast{dueIn: time.Hour})

	// Someone who subscribes while it is paused, before the copy, is in the audience.
	require.NoError(t, b.control.Pause(ctx, b.id, id))
	b.addToList(b.addContact("early@example.test", "Early").ID, "news", domain.ContactListStatusActive)
	mustExec(t, b.db, `UPDATE broadcasts SET scheduled_at = clock_timestamp() - INTERVAL '1 hour'`)
	require.NoError(t, b.control.Resume(ctx, b.id, id))
	before := queryString(t, b.db, `SELECT clock_timestamp()::text`)
	b.depart()
	assert.Len(t, b.recipients(id), 3)
	assert.Equal(t, "true", queryString(t, b.db, `SELECT (started_at >= $1::timestamptz)::text FROM broadcasts`, before), "it started when it was copied, not when it was planned")

	b.addToList(b.addContact("late@example.test", "Late").ID, "news", domain.ContactListStatusActive)
	mustExec(t, b.db, `UPDATE broadcasts SET execution_token = NULL, execution_lease_until = NULL, next_due_at = clock_timestamp()`)
	b.finishBroadcast(id)
	assert.Len(t, b.marketing.received(), 3)
	assert.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM message_history WHERE contact_email = 'late@example.test'`))
}

// Requirements: SEND-067, SEND-150.
func TestBroadcastListDeletedDuringTheAudienceCopyEndsAsFailed(t *testing.T) {
	ctx := context.Background()
	for name, tt := range map[string]struct {
		remove string
		during bool
		reason domain.BroadcastFailureReason
	}{
		"list before":    {`UPDATE lists SET deleted_at = now() WHERE id = 'news'`, false, domain.BroadcastFailureReasonListDeleted},
		"list during":    {`UPDATE lists SET deleted_at = now() WHERE id = 'news'`, true, domain.BroadcastFailureReasonListDeleted},
		"segment before": {`UPDATE segments SET status = 'deleted' WHERE id = 'small'`, false, domain.BroadcastFailureReasonSegmentDeleted},
		"segment during": {`UPDATE segments SET status = 'deleted' WHERE id = 'small'`, true, domain.BroadcastFailureReasonSegmentDeleted},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBroadcastBench(t)
			mustExec(t, b.db, `INSERT INTO segments (id, name, color, tree, timezone, version, status) SELECT s, s, 'blue', '{}', 'UTC', 1, 'active' FROM unnest(ARRAY['big', 'small']) s`)
			for i, reader := range b.addSubscribers("news", 3) {
				b.addToList(reader, "offers", domain.ContactListStatusActive)
				mustExec(t, b.db, `INSERT INTO contact_segments (contact_id, segment_id, version, matched_at, computed_at) VALUES ($1, $2, 1, now(), now())`, reader, []string{"big", "small", "big"}[i])
			}
			id := b.addBroadcast(testBroadcast{segments: []string{"big", "small"}})
			if tt.during {
				hookBroadcasts(t, repository.SendingHooks{AfterAudienceCopy: func(context.Context, string) { mustExec(t, b.db, tt.remove) }})
			} else {
				mustExec(t, b.db, tt.remove)
			}
			b.moveBroadcasts()
			assert.Equal(t, "failed "+string(tt.reason), b.broadcastField(id, "status || ' ' || failure_reason"))
			assert.Zero(t, b.copies(id))

			var refused *domain.ErrBroadcastActionRefused
			require.ErrorAs(t, b.relaunch(id), &refused, "there is no copy to go on with")
			repository.SetSendingHooks(nil)
			require.NoError(t, b.control.Draft(ctx, b.id, id))
			offers, all := "offers", []string{}
			require.NoError(t, b.control.Edit(ctx, b.id, id, domain.BroadcastEdit{List: &offers, Segments: &all}))
			require.NoError(t, b.control.Schedule(ctx, b.id, id, time.Time{}))
			b.finishBroadcast(id)
			assert.Len(t, b.marketing.received(), 3)
		})
	}
}

// Requirements: SEND-069.
func TestBroadcastDraftAfterDepartureNeedsNoEmail(t *testing.T) {
	b := newBroadcastBench(t)
	ctx := context.Background()
	b.addSubscribers("news", 3)
	id := b.addBroadcast(testBroadcast{})
	run := b.depart()
	require.NoError(t, b.control.Pause(ctx, b.id, id))
	require.NoError(t, b.repo.ReleaseBroadcast(ctx, b.id, run, time.Second))
	require.NoError(t, b.control.Draft(ctx, b.id, id), "none of its emails exists")
	assert.Equal(t, "draft none 0", b.broadcastField(id, "status || ' ' || copy_state || ' ' || audience_total"))

	require.NoError(t, b.control.Schedule(ctx, b.id, id, time.Time{}))
	b.moveBroadcasts()
	assert.Equal(t, 3, b.requests())
	assert.Len(t, b.recipients(id), 3, "a new departure has rows of its own")
	require.NoError(t, b.control.Pause(ctx, b.id, id))
	var refused *domain.ErrBroadcastActionRefused
	require.ErrorAs(t, b.control.Draft(ctx, b.id, id), &refused)
	assert.Equal(t, domain.BroadcastRefusalHasEmails, refused.Reason)
}

func TestBroadcastLongAudienceCopyKeepsOtherEmailsLeaving(t *testing.T) {
	b := newBroadcastBench(t)
	b.addNotification("order")
	b.addContact("buyer@example.test", "Buyer")
	b.addSubscribers("news", 3)
	id := b.addBroadcast(testBroadcast{})
	copied := newBarrier(t, "the end of the copy")
	hookBroadcasts(t, repository.SendingHooks{AfterAudienceCopy: copied.hook})
	require.NoError(t, b.index.WorkAdded(context.Background(), b.id, domain.SendRoleMarketing))
	b.start(sending.WorkerConfig{})
	copied.wait()
	for i := range 5 {
		b.send(order("buyer@example.test", fmt.Sprintf("during-%d", i)))
	}
	b.eventually("the orders leave during the copy", func() bool { return len(b.transactional.received()) == 5 })
	assert.Equal(t, "scheduled", b.broadcastField(id, "status"))
	copied.open()
	b.eventually("then the broadcast does", func() bool { return len(b.marketing.received()) == 3 })
}
