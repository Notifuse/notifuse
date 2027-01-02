package repository

import (
	"context"
	"database/sql/driver"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

const otherTestContact = "00000000-0000-4000-8000-0000000000dd"

var (
	testSlice        = domain.BroadcastSlice{Limit: 2, Ranks: 500, Priority: 5, MaxAttempts: 8, Validity: time.Hour}
	lockContactsStep = sqlStep{text: `FROM contacts WHERE id = ANY($1::uuid[]) ORDER BY id FOR KEY SHARE`, rows: [][]driver.Value{{sendingTestContact, "ada@example.test"}, {otherTestContact, "bob@example.test"}}}
	lockHistoryStep  = write(`SELECT 1 FROM message_history WHERE id = ANY($1) ORDER BY id FOR UPDATE`)
)

// requireStep checks that a step is whole or nothing, that it reports whether it was done, and that it writes
// nothing once it no longer applies. locked is how many of its statements come before the decision.
func requireStep(t *testing.T, steps []sqlStep, locked int, call func(repo *SendingRepository, allowed func(domain.BroadcastState) bool) (bool, error)) {
	t.Helper()
	requireAllOrNothing(t, steps, func(repo *SendingRepository) error {
		done, err := call(repo, always)
		assert.Equal(t, err == nil, done)
		return err
	})
	require.NoError(t, runSending(t, true, steps[:locked], func(repo *SendingRepository) error {
		done, err := call(repo, never)
		assert.False(t, done)
		return err
	}))
	lost := with(steps[:locked-1], steps[locked-1].empty())
	assert.ErrorIs(t, runSending(t, false, lost, func(repo *SendingRepository) error {
		done, err := call(repo, always)
		assert.False(t, done)
		return err
	}), domain.ErrBroadcastRunLost)
}

func TestCreationOfEmails(t *testing.T) {
	recipients := sqlStep{text: `status = 'pending' AND is_ab_sample = $2 ORDER BY recipient_rank LIMIT $3`, rows: [][]driver.Value{{0, sendingTestContact, ""}, {1, otherTestContact, ""}}}
	remove, create := write(`DELETE FROM broadcast_recipients`), write(`INSERT INTO send_requests`)
	begin := func(state domain.BroadcastState, contacts sqlStep) []sqlStep {
		return []sqlStep{engineReady(), recipients, contacts, lockBroadcastStep, stateStep(state)}
	}
	call := func(repo *SendingRepository, allowed func(domain.BroadcastState) bool) (bool, error) {
		return repo.CreateBroadcastEmails(context.Background(), "ws", testRun, testSlice, allowed)
	}
	one := sqlStep{text: lockContactsStep.text, rows: lockContactsStep.rows[:1]}
	requireStep(t, with(begin(sendingState(), lockContactsStep), create, progressStep), 5, call)
	requireStep(t, with(begin(sendingState(), one), remove, create, progressStep), 5, call)
	requireStep(t, with(begin(sendingState(), one.empty()), remove, progressStep), 5, call)

	nobody := begin(sendingState(), one.empty())
	nobody[1] = nobody[1].empty()
	require.NoError(t, runSending(t, true, nobody, func(repo *SendingRepository) error {
		done, err := call(repo, always)
		assert.False(t, done, "nobody is left")
		return err
	}))
	assert.Error(t, runSending(t, false, begin(testedState(domain.BroadcastABPhaseSendingWinner, "gone"), lockContactsStep), func(repo *SendingRepository) error {
		_, err := call(repo, always)
		return err
	}), "nobody receives a winner that is not a variation")
}

func TestStepsOfARunAreWholeOrNothing(t *testing.T) {
	ctx := context.Background()
	begin := []sqlStep{engineReady(), lockBroadcastStep, stateStep(sendingState())}
	for name, tt := range map[string]struct {
		writes []sqlStep
		call   func(*SendingRepository, func(domain.BroadcastState) bool) (bool, error)
	}{
		"end of the creation": {[]sqlStep{write(`SET deadline_reached_at = clock_timestamp(), relaunch_active = false`)},
			func(repo *SendingRepository, allowed func(domain.BroadcastState) bool) (bool, error) {
				return repo.StopBroadcastCreation(ctx, "ws", testRun, allowed)
			}},
		"end of the sample": {[]sqlStep{write(`SET ab_phase = 'waiting_winner'`)}, func(repo *SendingRepository, allowed func(domain.BroadcastState) bool) (bool, error) {
			return repo.EndBroadcastSample(ctx, "ws", testRun, allowed)
		}},
		"winner": {[]sqlStep{write(`WHERE id = $1 AND winning_template IS NULL`)}, func(repo *SendingRepository, allowed func(domain.BroadcastState) bool) (bool, error) {
			return repo.PickBroadcastWinner(ctx, "ws", testRun, domain.BroadcastWinner{TemplateID: "letter", Origin: domain.BroadcastWinnerOriginAutomatic}, allowed)
		}},
		"cancellation": {[]sqlStep{{text: `ORDER BY id LIMIT $2`, rows: [][]driver.Value{{"a"}, {"b"}}}, lockHistoryStep, read(`SET status = 'cancelled', cause = 'broadcast_cancelled'`, 2)},
			func(repo *SendingRepository, allowed func(domain.BroadcastState) bool) (bool, error) {
				return repo.CancelBroadcastEmails(ctx, "ws", testRun, 2, allowed)
			}},
		"end": {[]sqlStep{write(`closure_seq = b.closure_seq + 1`), write(`'broadcast_finished_webhook'`)}, func(repo *SendingRepository, allowed func(domain.BroadcastState) bool) (bool, error) {
			return repo.FinishBroadcast(ctx, "ws", testRun, []byte(`{"sent": 2}`), allowed)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			requireStep(t, with(with(begin, tt.writes...), progressStep), len(begin), tt.call)
		})
	}
	t.Run("nothing changed", func(t *testing.T) {
		for _, call := range []func(*SendingRepository) (bool, error){
			func(repo *SendingRepository) (bool, error) {
				return repo.EndBroadcastSample(ctx, "ws", testRun, always)
			},
			func(repo *SendingRepository) (bool, error) {
				return repo.PickBroadcastWinner(ctx, "ws", testRun, domain.BroadcastWinner{}, always)
			},
			func(repo *SendingRepository) (bool, error) {
				return repo.FinishBroadcast(ctx, "ws", testRun, nil, always)
			},
		} {
			require.NoError(t, runSending(t, true, with(begin, write(`UPDATE broadcasts`).empty()), func(repo *SendingRepository) error {
				done, err := call(repo)
				assert.False(t, done)
				return err
			}))
		}
	})
}

func TestOutcomesOfABroadcast(t *testing.T) {
	ctx := context.Background()
	repo, mock := newSendingTestRepository(t)
	count := read(`count(*) AS count FROM message_history WHERE broadcast_id = $1 AND status IS NOT NULL GROUP BY status`, []byte(`{"sent": 2}`))
	count.expect(mock)
	outcomes, err := repo.BroadcastOutcomes(ctx, "ws", "campaign")
	require.NoError(t, err)
	assert.JSONEq(t, `{"sent": 2}`, string(outcomes))
	read(count.text, nil).expect(mock)
	outcomes, err = repo.BroadcastOutcomes(ctx, "ws", "campaign")
	require.NoError(t, err)
	assert.Nil(t, outcomes, "no webhook asks for them")
	count.failing(errSendingTest).expect(mock)
	_, err = repo.BroadcastOutcomes(ctx, "ws", "campaign")
	require.ErrorIs(t, err, errSendingTest)
}

func TestRelaunchOfTheNextRecipients(t *testing.T) {
	state := sendingState()
	state.Relaunching, state.RelaunchedTo = true, 10
	failed := sqlStep{text: `m.status IN ('failed', 'expired') AND m.cause IS DISTINCT FROM 'expired_while_paused' AND m.contact_email <> 'DELETED_EMAIL' ORDER BY r.recipient_rank LIMIT $5`, rows: [][]driver.Value{{12, sendingTestContact, "a"}, {15, otherTestContact, "b"}}}
	again, progress := write(`'marketing', $4, $5, a.contact_id`), write(`SET relaunch_active = more.left`)
	call := func(repo *SendingRepository, allowed func(domain.BroadcastState) bool) (bool, error) {
		return repo.RelaunchBroadcastEmails(context.Background(), "ws", testRun, testSlice, allowed)
	}
	begin := []sqlStep{engineReady(), stateStep(state), failed, lockContactsStep, lockBroadcastStep, stateStep(state)}
	requireStep(t, with(begin, lockHistoryStep, again, progress, progressStep), 6, call)

	quiet := with(begin, progress, progressStep)
	quiet[2], quiet[3] = failed.empty(), lockContactsStep.empty()
	requireStep(t, quiet, 6, call)

	for name, change := range map[string]func(*domain.BroadcastState){
		"another run went further": func(s *domain.BroadcastState) { s.RelaunchedTo = 15 },
		"it is over":               func(s *domain.BroadcastState) { s.Relaunching = false },
		"it left again":            func(s *domain.BroadcastState) { s.DepartureSeq = 2 },
	} {
		t.Run(name, func(t *testing.T) {
			other := state
			change(&other)
			require.NoError(t, runSending(t, true, with(begin[:5], stateStep(other)), func(repo *SendingRepository) error {
				done, err := call(repo, always)
				assert.False(t, done)
				return err
			}))
		})
	}
}

func TestEndOfARun(t *testing.T) {
	ctx := context.Background()
	t.Run("a pause", func(t *testing.T) {
		pause := func(repo *SendingRepository) error {
			return repo.PauseBroadcastRun(ctx, "ws", testRun, domain.BroadcastPauseCauseMonthlyCap)
		}
		left := read(`SELECT b.relaunch_active OR`, true)
		requireAllOrNothing(t, []sqlStep{engineReady(), lockBroadcastStep, stateStep(sendingState()), left, pauseEmailsStep, write(`SET status = 'paused', paused_at`)}, pause)
		assert.ErrorIs(t, runSending(t, false, []sqlStep{engineReady(), lockBroadcastStep, stateStep(sendingState()), read(left.text, false)}, pause), domain.ErrBroadcastRunLost)
		cancelled := sendingState()
		cancelled.Status = domain.BroadcastStatusCancelled
		assert.ErrorIs(t, runSending(t, false, []sqlStep{engineReady(), lockBroadcastStep, stateStep(cancelled)}, pause), domain.ErrBroadcastRunLost)
		late := dueState()
		assert.ErrorIs(t, runSending(t, false, []sqlStep{engineReady(), lockBroadcastStep, stateStep(late)}, pause), domain.ErrBroadcastRunLost, "it has not started")
		late.Late = true
		requireAllOrNothing(t, []sqlStep{engineReady(), lockBroadcastStep, stateStep(late), pauseEmailsStep, write(`SET status = 'paused', paused_at`)}, pause)
	})
	for text, call := range map[string]func(*SendingRepository) error{
		`execution_attempts = 0,`:                                  func(repo *SendingRepository) error { return repo.EndBroadcastRun(ctx, "ws", testRun, time.Minute) },
		`execution_attempts = GREATEST(execution_attempts - 1, 0)`: func(repo *SendingRepository) error { return repo.ReleaseBroadcast(ctx, "ws", testRun, 0) },
		`execution_attempts = GREATEST(execution_attempts, 1)`:     func(repo *SendingRepository) error { return repo.RetryBroadcast(ctx, "ws", testRun, time.Minute) },
	} {
		requireAllOrNothing(t, []sqlStep{engineReady(), write(text)}, call)
		assert.ErrorIs(t, runSending(t, false, []sqlStep{read(engineReady().text, 1, "draining")}, call), domain.ErrSendingDraining, "a run ends with its lease while the workspace is upgraded")
	}
}
