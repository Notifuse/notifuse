package repository

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

var (
	testRun           = domain.BroadcastRun{BroadcastID: "campaign", Token: "token", Failures: 1}
	lockBroadcastStep = read(`SELECT 1 FROM broadcasts WHERE id = $1 AND deleted_at IS NULL FOR UPDATE`, 1)
	progressStep      = write(`UPDATE broadcasts SET execution_attempts = 0 WHERE id = $1`)
	pauseEmailsStep   = write(`UPDATE send_requests SET status = 'paused'`)
)

func jsonValue(value interface{}) []byte {
	text, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return text
}

// sendingState is a broadcast that sends to a list.
func sendingState() domain.BroadcastState {
	return domain.BroadcastState{
		Name: "The letter", Status: domain.BroadcastStatusSending, Phase: domain.BroadcastABPhaseNone, Copied: true, Commercial: true,
		Audience: domain.AudienceSettings{List: "news"}, Test: domain.BroadcastTestSettings{Variations: []domain.BroadcastVariation{{TemplateID: "letter"}}},
		DepartureSeq: 1, RelaunchedTo: -1,
	}
}

func testedState(phase domain.BroadcastABPhase, winner string) domain.BroadcastState {
	state := sendingState()
	state.Phase, state.Winner = phase, winner
	state.Test = domain.BroadcastTestSettings{Enabled: true, SamplePercentage: 50, Variations: []domain.BroadcastVariation{{TemplateID: "letter"}, {TemplateID: "other"}}}
	return state
}

func stateStep(state domain.BroadcastState) sqlStep {
	var cursor driver.Value
	if state.RelaunchedTo >= 0 {
		cursor = jsonNumber(state.RelaunchedTo)
	}
	return read(`WHERE id = $1 AND deleted_at IS NULL AND execution_token = $2 AND execution_lease_until > clock_timestamp()`,
		state.Name, string(state.Status), string(state.Phase), state.Copied, state.Commercial, jsonValue(state.Audience), jsonValue(state.Test), state.DepartureSeq, state.ResumeSeq,
		state.Due, state.Late, state.Lasted.Seconds(), state.Tested.Seconds(), state.CreationStopped, state.Ended, state.Winner, state.Relaunching, cursor)
}

func jsonNumber(value int) string { return string(jsonValue(value)) }

func always(domain.BroadcastState) bool { return true }
func never(domain.BroadcastState) bool  { return false }

func TestClaimOfABroadcast(t *testing.T) {
	claim := read(`ORDER BY next_due_at LIMIT 1 FOR UPDATE SKIP LOCKED`, "campaign", "token", 1)
	var run *domain.BroadcastRun
	call := func(repo *SendingRepository) (err error) {
		run, err = repo.ClaimBroadcast(context.Background(), "ws", time.Minute, 5*time.Minute)
		if err != nil {
			assert.Nil(t, run)
		}
		return err
	}
	require.NoError(t, runSending(t, true, []sqlStep{engineReady(), claim}, call))
	assert.Equal(t, &testRun, run)
	require.NoError(t, runSending(t, true, []sqlStep{engineReady(), claim.empty()}, call))
	assert.Nil(t, run, "none is due")
	requireAllOrNothing(t, []sqlStep{engineReady(), claim}, call)
}

func TestStateOfABroadcastIsReadAsStored(t *testing.T) {
	ctx := context.Background()
	repo, mock := newSendingTestRepository(t)
	want := testedState(domain.BroadcastABPhaseWaitingWinner, "other")
	want.Lasted, want.Tested, want.Relaunching, want.RelaunchedTo, want.ResumeSeq = 90*time.Second, 1500*time.Millisecond, true, 499, 2
	stateStep(want).expect(mock)
	state, err := repo.BroadcastState(ctx, "ws", testRun)
	require.NoError(t, err)
	assert.Equal(t, want.Audience.List, state.Audience.List)
	assert.Equal(t, want.Test.Variations, state.Test.Variations)
	state.Audience, state.Test = want.Audience, want.Test
	assert.Equal(t, want, state)

	stateStep(want).empty().expect(mock)
	_, err = repo.BroadcastState(ctx, "ws", testRun)
	assert.ErrorIs(t, err, domain.ErrBroadcastRunLost)
	stateStep(want).failing(errSendingTest).expect(mock)
	_, err = repo.BroadcastState(ctx, "ws", testRun)
	assert.ErrorIs(t, err, errSendingTest)

	_, err = relaunchedTill(orNull("nowhere"))
	assert.Error(t, err)
}

func dueState() domain.BroadcastState {
	state := sendingState()
	state.Status, state.Copied, state.Due, state.DepartureSeq = domain.BroadcastStatusScheduled, false, true, 0
	return state
}

func departureSteps(before, locked domain.BroadcastState) []sqlStep {
	return []sqlStep{
		engineReady(), write(`SELECT set_config('transaction_timeout', $1, true)`), stateStep(before), read(`SELECT statement_timestamp(), scheduled_at < statement_timestamp() - INTERVAL '24 hours'`, time.Now().UTC(), false),
		write(`INSERT INTO broadcast_recipients`), write(`ANALYZE broadcast_recipients`), read(`EXISTS (SELECT 1 FROM lists WHERE id = $1 AND deleted_at IS NULL)`, true, true),
		lockBroadcastStep, stateStep(locked),
	}
}

func TestDepartureIsWholeOrNothing(t *testing.T) {
	depart := func(repo *SendingRepository) error {
		return repo.DepartBroadcast(context.Background(), "ws", testRun, domain.BroadcastDeparture{Timezone: "UTC", Within: time.Minute})
	}
	start, annotation := write(`UPDATE broadcasts SET status = 'sending', started_at = $2`), write(`INSERT INTO outbox`)
	requireAllOrNothing(t, with(departureSteps(dueState(), dueState()), start, annotation), depart)

	empty := with(departureSteps(dueState(), dueState()), start)
	empty[4] = empty[4].empty()
	require.NoError(t, runSending(t, true, empty, depart), "a broadcast for nobody has no mark on the charts")

	t.Run("no longer due", func(t *testing.T) {
		early, paused, departed := dueState(), dueState(), dueState()
		early.Due, paused.Due, departed.DepartureSeq = false, false, 1
		steps := departureSteps(early, early)
		assert.ErrorIs(t, runSending(t, false, steps[:3], depart), domain.ErrBroadcastRunLost)
		assert.ErrorIs(t, runSending(t, false, departureSteps(dueState(), paused), depart), domain.ErrBroadcastRunLost)
		assert.ErrorIs(t, runSending(t, false, departureSteps(dueState(), departed), depart), domain.ErrBroadcastRunLost)
	})
	t.Run("late, or deleted, when it starts", func(t *testing.T) {
		steps := departureSteps(dueState(), dueState())
		assert.ErrorIs(t, runSending(t, false, with(steps[:3], read(steps[3].text, time.Now().UTC(), true)), depart), domain.ErrBroadcastRunLost)
		assert.ErrorIs(t, runSending(t, false, with(steps[:3], steps[3].empty()), depart), domain.ErrBroadcastRunLost)
	})
	t.Run("taken from the run during the copy", func(t *testing.T) {
		steps := departureSteps(dueState(), dueState())
		assert.ErrorIs(t, runSending(t, false, with(steps[:8], steps[8].empty()), depart), domain.ErrBroadcastRunLost)
		assert.ErrorIs(t, runSending(t, false, with(steps[:7], steps[7].empty()), depart), domain.ErrBroadcastRunLost, "deleted")
	})
	t.Run("the audience is gone", func(t *testing.T) {
		for reason, found := range map[domain.BroadcastFailureReason][]driver.Value{
			domain.BroadcastFailureReasonListDeleted: {false, true}, domain.BroadcastFailureReasonSegmentDeleted: {true, false},
		} {
			steps := departureSteps(dueState(), dueState())
			var gone *domain.ErrBroadcastAudienceGone
			require.ErrorAs(t, runSending(t, false, with(steps[:6], read(steps[6].text, found...)), depart), &gone)
			assert.Equal(t, reason, gone.Reason)
		}
	})
}

func TestFailureOfABroadcastPutsItsEmailsAside(t *testing.T) {
	fail := func(repo *SendingRepository) error {
		return repo.FailBroadcast(context.Background(), "ws", testRun, domain.BroadcastFailureReasonExecutionMaxAttempts)
	}
	requireAllOrNothing(t, []sqlStep{engineReady(), lockBroadcastStep, stateStep(sendingState()), pauseEmailsStep, write(`SET status = 'failed'`)}, fail)
	for _, status := range []domain.BroadcastStatus{domain.BroadcastStatusDraft, domain.BroadcastStatusPaused, domain.BroadcastStatusCompleted, domain.BroadcastStatusCancelled, domain.BroadcastStatusFailed, "unknown"} {
		state := sendingState()
		state.Status = status
		assert.ErrorIs(t, runSending(t, false, []sqlStep{engineReady(), lockBroadcastStep, stateStep(state)}, fail), domain.ErrBroadcastRunLost, status)
	}
}

func TestReadsOfABroadcast(t *testing.T) {
	ctx := context.Background()
	t.Run("what is left", func(t *testing.T) {
		repo, mock := newSendingTestRepository(t)
		left := read(`FROM broadcasts b CROSS JOIN LATERAL`, true, false, 3, 5, 4)
		left.expect(mock)
		work, err := repo.BroadcastWork(ctx, "ws", "campaign")
		require.NoError(t, err)
		assert.Equal(t, domain.BroadcastWork{SampleLeft: true, Ready: 3, Open: 5, Cancellable: 4}, work)
		left.empty().expect(mock)
		_, err = repo.BroadcastWork(ctx, "ws", "campaign")
		assert.ErrorIs(t, err, domain.ErrBroadcastRunLost)
		left.failing(errSendingTest).expect(mock)
		_, err = repo.BroadcastWork(ctx, "ws", "campaign")
		assert.ErrorIs(t, err, errSendingTest)
	})
	t.Run("the versions of the templates", func(t *testing.T) {
		repo, mock := newSendingTestRepository(t)
		versions := sqlStep{text: `WITH ORDINALITY AS v(variation, place)`, rows: [][]driver.Value{{3}, {0}}}
		versions.expect(mock)
		got, err := repo.BroadcastTemplateVersions(ctx, "ws", "campaign")
		require.NoError(t, err)
		assert.Equal(t, []int64{3, 0}, got)
		versions.failing(errSendingTest).expect(mock)
		_, err = repo.BroadcastTemplateVersions(ctx, "ws", "campaign")
		assert.ErrorIs(t, err, errSendingTest)
	})
	t.Run("the results of the test", func(t *testing.T) {
		repo, mock := newSendingTestRepository(t)
		results := read(`m.status = 'sent' AND r.ab_variation_index BETWEEN 1 AND $2`, 2, 1, 10, 3, 9)
		results.expect(mock)
		got, err := repo.BroadcastTestResults(ctx, "ws", testRun, 2)
		require.NoError(t, err)
		assert.Equal(t, []domain.BroadcastVariationResult{{}, {Opened: 1, OpensTracked: 10, Clicked: 3, ClicksTracked: 9}}, got)
		results.failing(errSendingTest).expect(mock)
		_, err = repo.BroadcastTestResults(ctx, "ws", testRun, 2)
		assert.ErrorIs(t, err, errSendingTest)
	})
	t.Run("when the next one is due", func(t *testing.T) {
		repo, mock := newSendingTestRepository(t)
		for stored, want := range map[driver.Value]time.Duration{nil: 0, 2.5: 2500 * time.Millisecond, -3.0: time.Millisecond} {
			read(`FROM broadcasts WHERE next_due_at IS NOT NULL`, stored).expect(mock)
			within, err := repo.NextBroadcast(ctx, "ws")
			require.NoError(t, err)
			assert.Equal(t, want, within)
		}
		read(`FROM broadcasts WHERE next_due_at IS NOT NULL`, nil).failing(errSendingTest).expect(mock)
		_, err := repo.NextBroadcast(ctx, "ws")
		assert.ErrorIs(t, err, errSendingTest)
	})
}
