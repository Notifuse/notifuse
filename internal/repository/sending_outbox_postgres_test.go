package repository

import (
	"context"
	"database/sql/driver"
	"testing"
	"time"

	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

var lockNobodysEmailStep = write(`AND contact_id IS NULL)
		ORDER BY id FOR SHARE`)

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

	nobodys := domain.SendEffect{ID: "e1", Kind: domain.SendEffectKindOutgoingWebhook, ClaimToken: "token"}
	requireAllOrNothing(t, []sqlStep{locks[0], lockNobodysEmailStep, locks[1], locks[2], write(`INSERT INTO webhook_deliveries`), done},
		func(repo *SendingRepository) error { return repo.ApplyEffect(context.Background(), "ws", nobodys) })

	exit := domain.SendEffect{ID: "e2", Kind: domain.SendEffectKindAutomationExitOnReply, ClaimToken: "token", ContactID: sendingTestContact}
	requireAllOrNothing(t, []sqlStep{locks[0], lockContactStep, locks[1], locks[2], write(`ORDER BY ca.id FOR UPDATE OF ca`), write(`UPDATE contact_automations ca SET status = 'exited'`), done},
		func(repo *SendingRepository) error { return repo.ApplyEffect(context.Background(), "ws", exit) })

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

func TestEffectsAppliedTogetherLeaveOutWhatIsNotTheirs(t *testing.T) {
	timeline := domain.SendEffect{ID: "e1", Kind: domain.SendEffectKindTimelineEvent, ClaimToken: "token", ContactID: sendingTestContact}
	webhook := domain.SendEffect{ID: "e2", Kind: domain.SendEffectKindOutgoingWebhook, ClaimToken: "token"}
	apply := func(repo *SendingRepository) error {
		return repo.ApplyEffects(context.Background(), "ws", []domain.SendEffect{timeline, webhook})
	}
	const heldText = `USING (id, claim_token)`
	start := []sqlStep{read(`FROM engine_state, set_config('lock_timeout', '200ms', true) WHERE id = 1`, 1, "ready")}
	contacts := read(`SELECT id FROM contacts WHERE id = ANY($1::uuid[]) ORDER BY id FOR KEY SHARE`, sendingTestContact)
	lock := write(`SELECT 1 FROM outbox WHERE id = ANY($1::uuid[]) ORDER BY id FOR UPDATE`)
	both := sqlStep{text: heldText, rows: [][]driver.Value{{"e1"}, {"e2"}}}
	entry, delivery, done := write(`INSERT INTO contact_timeline`), write(`INSERT INTO webhook_deliveries`), write(`UPDATE outbox SET done_at = clock_timestamp()`)
	requireAllOrNothing(t, with(start, contacts, lockNobodysEmailStep, lock, both, entry, delivery, done), apply)

	require.NoError(t, runSending(t, true, with(start, contacts.empty(), lockNobodysEmailStep, lock, both, delivery, done), apply), "nothing is written about a contact who is gone")
	require.NoError(t, runSending(t, true, with(start, contacts, lockNobodysEmailStep, lock, read(heldText, "e2"), delivery, done), apply), "the other one is held by another worker")

	refused := &pq.Error{Code: "22P02", Message: `invalid input syntax for type integer: "ada@example.test"`}
	err := runSending(t, false, with(start, contacts, lockNobodysEmailStep, lock, both, entry.failing(refused)), apply)
	assert.EqualError(t, err, "failed to apply an effect: PostgreSQL error 22P02 (invalid_text_representation)")

	repo, mock := newSendingTestRepository(t)
	for _, kind := range []domain.SendEffectKind{domain.SendEffectKindAutomationExitOnReply, domain.SendEffectKindBroadcastAnnotation, domain.SendEffectKindBroadcastFinishedWebhook} {
		assert.ErrorContains(t, repo.ApplyEffects(context.Background(), "ws", []domain.SendEffect{{Kind: kind}}), "applied alone", kind)
	}
	require.NoError(t, mock.ExpectationsWereMet())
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
