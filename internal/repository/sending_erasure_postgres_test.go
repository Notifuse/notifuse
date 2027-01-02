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

func rowsOf(text string, rows ...[]driver.Value) sqlStep { return sqlStep{text: text, rows: rows} }

// eachStepFails runs call against transactions that succeed, then makes each statement of each of them fail:
// its transaction is undone, the ones after it never start, and the caller gets the reason.
func eachStepFails(t *testing.T, transactions [][]sqlStep, call func(*SendingRepository) error) {
	t.Helper()
	all := make([]sendingAttempt, len(transactions))
	for i, steps := range transactions {
		all[i] = sendingAttempt{steps: steps, commits: true}
	}
	require.NoError(t, runSendingAttempts(t, all, call))
	for i, steps := range transactions {
		for j, step := range steps {
			failed := sendingAttempt{steps: append(append([]sqlStep{}, steps[:j]...), step.failing(errSendingTest))}
			assert.ErrorIs(t, runSendingAttempts(t, append(append([]sendingAttempt{}, all[:i]...), failed), call), errSendingTest, step.text)
		}
	}
}

func TestErasureOfAContactWhoIsGone(t *testing.T) {
	scope := domain.ErasureScope{ContactID: sendingTestContact, Email: "ada@example.test"}
	doomed := rowsOf(`SELECT mh.id FROM message_history mh WHERE`, []driver.Value{"m1"}, []driver.Value{"m2"}, []driver.Value{"m3"})
	locked := doomed
	locked.text = `ORDER BY mh.id FOR UPDATE OF mh`
	transactions := [][]sqlStep{
		{engineReady(), write(`WHERE contact_id = $1::uuid AND status = 'materialized'`)},
		{engineReady(), read(`SELECT q.id FROM send_requests q WHERE q.contact_id = $1::uuid`, nil).empty()},
		{engineReady(), doomed},
		{engineReady(), locked, rowsOf(`SELECT id, contact_id IS NOT NULL FROM send_requests WHERE id = ANY($1)`, []driver.Value{"m2", true}, []driver.Value{"m3", false}),
			write(`UPDATE message_history`), write(`DELETE FROM send_request_inputs WHERE request_id = ANY($1)`)},
		{engineReady(), write(`DELETE FROM outbox o USING gone`)},
		{engineReady(), read(`SELECT NOT EXISTS (SELECT q.id FROM send_requests q`, false)},
	}
	transactions[1][1].text = `FROM send_requests q WHERE q.contact_id =`
	eachStepFails(t, transactions, func(repo *SendingRepository) error {
		erased, err := repo.EraseContactEmails(context.Background(), "ws", scope)
		assert.False(t, erased, "an attempt still holds an email")
		return err
	})

	// A request of the queue that names no contact has neither recipients nor effects to look for.
	address := [][]sqlStep{transactions[1], transactions[2], transactions[5]}
	address = [][]sqlStep{{engineReady(), read(`WHERE q.contact_id IS NULL AND q.contact_email = $1`, nil).empty()}, {engineReady(), doomed.empty()}, {engineReady(), read(`SELECT NOT EXISTS (`, true)}}
	eachStepFails(t, address, func(repo *SendingRepository) error {
		erased, err := repo.EraseContactEmails(context.Background(), "ws", domain.ErasureScope{Email: "ada@example.test"})
		assert.Equal(t, err == nil, erased)
		return err
	})
}

func TestErasureEndsTheEmailsThatWait(t *testing.T) {
	now := time.Now().UTC()
	for name, state := range map[string]struct {
		step   sqlStep
		alive  bool
		writes []sqlStep
	}{
		"it waits":      {read(`SELECT clock_timestamp(), role, status`, now, "marketing", "queued", nil, now, 0, 8), true, []sqlStep{write(`WHERE id = $1 AND status = 'pending'`), write(`DELETE FROM send_requests`), write(`DELETE FROM send_request_inputs`), write(`INSERT INTO outbox`)}},
		"it is leaving": {read(`SELECT clock_timestamp(), role, status`, now, "marketing", "claimed", now.Add(time.Minute), now, 1, 8), true, nil},
	} {
		t.Run(name, func(t *testing.T) {
			sweep := append([]sqlStep{engineReady(), read(`SELECT contact_id, CASE WHEN source_kind`, sendingTestContact, nil), lockContactStep, lockTraceStep, lockRequestStep, state.step}, state.writes...)
			eachStepFails(t, [][]sqlStep{
				{engineReady(), rowsOf(`FROM send_requests q WHERE q.contact_id =`, []driver.Value{"msg"})}, sweep,
				{engineReady(), read(`mh.contact_id IS NULL AND mh.contact_email =`, nil).empty()},
			}, func(repo *SendingRepository) error {
				return repo.EndContactEmails(context.Background(), "ws", domain.ErasureScope{ContactID: sendingTestContact, Email: "ada@example.test", ContactAlive: state.alive})
			})
		})
	}
}

func TestErasureDecidesWhatEnds(t *testing.T) {
	now := time.Now()
	statuses := []domain.SendRequestStatus{domain.SendRequestStatusQueued, domain.SendRequestStatusClaimed, domain.SendRequestStatusRetry, domain.SendRequestStatusPaused, "", "unknown"}
	messages := []domain.MessageStatus{domain.MessageStatusPending, domain.MessageStatusSent, domain.MessageStatusFailed, domain.MessageStatusExpired, domain.MessageStatusSkipped, domain.MessageStatusCancelled, "", "unknown"}
	for _, status := range statuses {
		for _, message := range messages {
			for _, lease := range []time.Duration{-time.Second, 0, time.Second} {
				for _, stopped := range []bool{true, false} {
					state := domain.SendSweepState{Now: now, Status: status, LeaseUntil: now.Add(lease), MessageStatus: message, Stopped: stopped}
					held := status == domain.SendRequestStatusClaimed && lease > 0
					for _, alive := range []bool{true, false} {
						verdict := endForErasure(state, alive)
						switch {
						case held:
							assert.Equal(t, domain.SendSweepVerdict{}, verdict)
						case message != domain.MessageStatusPending:
							assert.Equal(t, domain.SendSweepVerdict{Delete: true}, verdict)
						default:
							require.NotNil(t, verdict.Conclusion)
							assert.Equal(t, domain.SendConclusion{Status: domain.MessageStatusSkipped, Cause: domain.NotSentCauseContactDeleted, EraseContent: !alive}, *verdict.Conclusion)
						}
					}
					if verdict := endWhilePaused(state); !held && stopped && message == domain.MessageStatusPending {
						require.NotNil(t, verdict.Conclusion)
						assert.Equal(t, domain.SendConclusion{Status: domain.MessageStatusExpired, Cause: domain.NotSentCauseExpiredWhilePaused}, *verdict.Conclusion)
					} else {
						assert.Equal(t, domain.SendSweepVerdict{}, verdict)
					}
				}
			}
		}
	}
}

func TestOldMessagesAreEmptiedPastThoseThatWait(t *testing.T) {
	at := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	before := at.AddDate(0, 1, 0)
	paused := []sqlStep{engineReady(), read(`WHERE b.status IN ('paused', 'failed') AND m.created_at <`, nil).empty()}
	old := rowsOf(`AND (created_at, id) > ($2::timestamptz, $3::varchar)`, []driver.Value{at, "a"}, []driver.Value{at.Add(time.Hour), "b"}, []driver.Value{at.Add(2 * time.Hour), "c"})
	lock := write(`SELECT 1 FROM message_history WHERE id = ANY($1) ORDER BY id FOR UPDATE`)
	held := rowsOf(`FROM send_requests WHERE id = ANY($1)`, []driver.Value{"b", true})
	empty, inputs := write(`UPDATE message_history`), write(`DELETE FROM send_request_inputs`)
	stored := read(`SELECT message_history_cursor_at, message_history_cursor_id FROM data_retention_state WHERE id = 1`, nil, nil)
	keep := write(`INSERT INTO data_retention_state`)

	eachStepFails(t, [][]sqlStep{paused, {engineReady(), stored, old, lock, held, empty, inputs, keep}}, func(repo *SendingRepository) error {
		emptied, next, more, err := repo.emptyOldMessages(context.Background(), "ws", before, domain.OldMessagesPosition{}, 3)
		if err != nil {
			assert.Equal(t, domain.OldMessagesPosition{}, next, "the caller stays where it was")
			return err
		}
		assert.EqualValues(t, 2, emptied)
		assert.True(t, more)
		assert.Equal(t, domain.OldMessagesPosition{At: at.Add(2 * time.Hour), ID: "c", Passed: true}, next)
		return nil
	})
	// Once a message was left on the way, what the database keeps does not move any more.
	from := domain.OldMessagesPosition{At: at, ID: "0", Passed: true}
	eachStepFails(t, [][]sqlStep{{engineReady(), old, lock, held.empty(), empty, inputs}}, func(repo *SendingRepository) error {
		_, next, more, err := repo.emptyOldMessages(context.Background(), "ws", before, from, 4)
		if err == nil {
			assert.False(t, more, "a smaller slice is the last one")
			assert.True(t, next.Passed)
		}
		return err
	})
	eachStepFails(t, [][]sqlStep{{engineReady(), old.empty()}}, func(repo *SendingRepository) error {
		emptied, next, more, err := repo.emptyOldMessages(context.Background(), "ws", before, from, 3)
		assert.Zero(t, emptied)
		assert.Equal(t, from, next)
		assert.False(t, more)
		return err
	})
}
