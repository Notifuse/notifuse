package repository

import (
	"context"
	"testing"
	"time"

	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

func TestEffectIsAppliedAndEndedTogether(t *testing.T) {
	effect := domain.SendEffect{ID: "e1", Kind: domain.SendEffectKindTimelineEvent, ClaimToken: "token", ContactID: sendingTestContact}
	locks := []sqlStep{engineReady(), write(`SELECT 1 FROM outbox WHERE id = $1 FOR UPDATE`), read(heldEffectSQL, 1)}
	done := write(`UPDATE outbox SET done_at = clock_timestamp()`)
	apply := func(repo *SendingRepository) error { return repo.ApplyEffect(context.Background(), "ws", effect) }
	steps := []sqlStep{locks[0], lockContactStep, locks[1], locks[2], write(`INSERT INTO contact_timeline`), done}
	requireAllOrNothing(t, steps, apply)

	require.NoError(t, runSending(t, true, []sqlStep{locks[0], lockContactStep.empty(), locks[1], locks[2], done}, apply), "nothing is written about a contact who is gone")
	assert.ErrorIs(t, runSending(t, false, []sqlStep{locks[0], lockContactStep, locks[1], locks[2].empty()}, apply), domain.ErrSendLeaseLost)

	refused := &pq.Error{Code: "22P02", Message: `invalid input syntax for type integer: "ada@example.test"`}
	err := runSending(t, false, []sqlStep{locks[0], lockContactStep, locks[1], locks[2], steps[4].failing(refused)}, apply)
	assert.EqualError(t, err, "failed to apply an effect: PostgreSQL error 22P02 (invalid_text_representation)", "the log never quotes the contact")

	repo, mock := newSendingTestRepository(t)
	assert.ErrorContains(t, repo.ApplyEffect(context.Background(), "ws", domain.SendEffect{Kind: "later"}), "unknown effect")
	require.NoError(t, mock.ExpectationsWereMet())

	for name, tt := range map[string]struct {
		last sqlStep
		call func(*SendingRepository) error
	}{
		"put back": {write(`UPDATE outbox SET due_at = clock_timestamp() + $2::interval`), func(repo *SendingRepository) error {
			return repo.RetryEffect(context.Background(), "ws", effect, time.Minute)
		}},
		"given up": {write(`DELETE FROM outbox WHERE id = $1`), func(repo *SendingRepository) error {
			return repo.AbandonEffect(context.Background(), "ws", effect)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			requireAllOrNothing(t, with(locks, tt.last), tt.call)
			assert.ErrorIs(t, runSending(t, false, []sqlStep{locks[0], locks[1], locks[2].empty()}, tt.call), domain.ErrSendLeaseLost)
		})
	}
}

func TestClaimedEffectsTellTheirAge(t *testing.T) {
	var effects []domain.SendEffect
	steps := []sqlStep{engineReady(), read(`AND kind = ANY($2)`, "e1", "timeline_event", "token", sendingTestContact, 3, 1.5)}
	claim := func(repo *SendingRepository) (err error) {
		effects, err = repo.ClaimEffects(context.Background(), "ws", []domain.SendEffectKind{domain.SendEffectKindTimelineEvent}, 5)
		return err
	}
	requireAllOrNothing(t, steps, claim)
	require.NoError(t, runSending(t, true, steps, claim))
	assert.Equal(t, []domain.SendEffect{{ID: "e1", Kind: domain.SendEffectKindTimelineEvent, ClaimToken: "token", ContactID: sendingTestContact, Attempts: 3, Age: 1500 * time.Millisecond}}, effects)
}
