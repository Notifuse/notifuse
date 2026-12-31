package repository

import (
	"context"
	"database/sql"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

// interactionStep reads what is known of the opens and the clicks of an email.
func interactionStep(state interactionState) sqlStep {
	return read(`opens_tracked IS TRUE, clicks_tracked IS TRUE`, state.opens, state.clicks, state.preparedOpens, state.preparedClicks, state.opened, state.clicked, state.linkTold)
}

func TestRecordInteractionWritesAllOrNothing(t *testing.T) {
	tell, open := write(`INSERT INTO outbox`), write(`SET opened_at = $2`)
	click := func(kept bool) sqlStep { return read(`SET clicked_at = COALESCE(clicked_at, $1)`, kept) }
	engage := write(`INSERT INTO contact_engagement (contact_id, last_engaged_at)`)
	accept := []sqlStep{lockRequestStep, write(`SET status = 'sent', sent_at = LEAST($5::timestamptz, clock_timestamp())`), tell,
		read(`DELETE FROM send_requests`, false), write(`DELETE FROM send_request_inputs`)}
	starts := func(trace returnedTrace, state interactionState) []sqlStep {
		steps := returnStarts(trace)
		return []sqlStep{steps[0], findContactStep, steps[2], steps[3], interactionStep(state)}
	}
	allowed := interactionState{opens: true, clicks: true}
	prepared := interactionState{opens: true, clicks: true, preparedOpens: true, preparedClicks: true}
	opened, all := allowed, allowed
	opened.opened = true
	all.opened, all.clicked, all.linkTold = true, true, true
	noOpen := interactionState{clicks: true}
	pending, sent := returnedTrace{status: "pending"}, returnedTrace{}
	const link = "https://shop.test/a"

	for name, tt := range map[string]struct {
		did   interaction
		steps []sqlStep
	}{
		"open":                          {interaction{kind: domain.SendReturnKindOpen}, with(starts(sent, allowed), open, tell)},
		"open again":                    {interaction{kind: domain.SendReturnKindOpen}, starts(sent, opened)},
		"open that may not be recorded": {interaction{kind: domain.SendReturnKindOpen}, starts(sent, interactionState{clicks: true, preparedOpens: true})},
		"open of an email that was never prepared": {interaction{kind: domain.SendReturnKindOpen}, starts(pending, allowed)},
		"open that proves the email left":          {interaction{kind: domain.SendReturnKindOpen}, with(starts(pending, prepared), with(accept, open, tell)...)},
		"open of an email of the previous engine":  {interaction{kind: domain.SendReturnKindOpen}, with(starts(returnedTrace{old: true}, allowed), open, tell)},
		"first verified click": {interaction{kind: domain.SendReturnKindClick, link: link, verified: true},
			with(starts(sent, allowed), click(true), tell, tell, open, tell, engage)},
		"first unverified click": {interaction{kind: domain.SendReturnKindClick, link: link}, with(starts(sent, allowed), click(false), tell, open, tell)},
		"click again":            {interaction{kind: domain.SendReturnKindClick, link: link, verified: true}, with(starts(sent, all), click(true), engage)},
		"click without a link":   {interaction{kind: domain.SendReturnKindClick, verified: true}, with(starts(sent, noOpen), write(`SET clicked_at = $2`), tell)},
		"unverified click on an email that was never prepared": {interaction{kind: domain.SendReturnKindClick, link: link}, starts(pending, allowed)},
		"verified click that may not be recorded":              {interaction{kind: domain.SendReturnKindClick, verified: true}, with(starts(pending, interactionState{}), accept...)},
	} {
		t.Run(name, func(t *testing.T) {
			tt.did.messageID = "msg"
			record := func(repo *SendingRepository) error { return repo.recordInteraction(context.Background(), "ws", tt.did) }
			require.NoError(t, runSending(t, true, tt.steps, record))
			for i, step := range tt.steps {
				failed := append(append([]sqlStep{}, tt.steps[:i]...), step.failing(errSendingTest))
				err := runSending(t, false, failed, record)
				assert.ErrorIs(t, err, errSendingTest, step.text)
				assert.ErrorIs(t, err, domain.ErrSendReturnRetry, step.text)
			}
		})
	}
}

func TestInteractionWithTheEmailOfADeletedContactWritesNothing(t *testing.T) {
	starts := returnStarts(returnedTrace{})
	steps := []sqlStep{starts[0], findContactStep, starts[2].empty(), starts[3]}
	for _, kind := range []domain.SendReturnKind{domain.SendReturnKindOpen, domain.SendReturnKindClick} {
		assert.NoError(t, runSending(t, true, steps, func(repo *SendingRepository) error {
			return repo.recordInteraction(context.Background(), "ws", interaction{kind: kind, messageID: "msg", link: "https://shop.test/a", verified: true})
		}), kind)
	}
}

func TestReturnIsToldOnceWritten(t *testing.T) {
	for _, fails := range []bool{false, true} {
		repo, mock := newSendingTestRepository(t)
		var told []string
		repo.OnNews(func(workspaceID string) { told = append(told, workspaceID) })
		mock.ExpectBegin()
		returnReady.expect(mock)
		want := []string{"ws"}
		if fails {
			mock.ExpectCommit().WillReturnError(errSendingTest)
			want = nil
		} else {
			mock.ExpectCommit()
		}
		err := repo.inReturnTx(context.Background(), "ws", func(*sql.Tx) error { return nil })
		assert.Equal(t, fails, err != nil)
		assert.Equal(t, want, told)
	}
}

func TestOpenAlreadyRecordedStartsNoTransaction(t *testing.T) {
	repo, mock := newSendingTestRepository(t)
	known := read(`AND (opened_at IS NULL OR status <> 'sent')`, false)
	known.expect(mock)
	require.NoError(t, repo.RecordOpen(context.Background(), "ws", "msg"))
	known.failing(errSendingTest).expect(mock)
	require.ErrorIs(t, repo.RecordOpen(context.Background(), "ws", "msg"), errSendingTest)
	require.NoError(t, mock.ExpectationsWereMet())
}
