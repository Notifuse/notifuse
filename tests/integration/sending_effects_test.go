//go:build integration

package integration

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/repository"
)

// sentWithEffects sends an email whose two effects wait: the timeline, and the webhook of one
// subscription.
func (b *sendingBench) sentWithEffects() string {
	b.t.Helper()
	b.addNotification("order")
	mustExec(b.t, b.db, `INSERT INTO webhook_subscriptions (id, name, url, secret, enabled, settings) VALUES ('hook', 'Hook', 'https://hook.test', 's', true, '{"event_types": ["email.sent"]}')`)
	id := b.send(order("ada@example.test", ""))
	b.attempt()
	require.Equal(b.t, "sent", b.status(id))
	require.Equal(b.t, 2, b.effectsLeft())
	return id
}

func (b *sendingBench) effectsLeft() int {
	b.t.Helper()
	return queryInt(b.t, b.db, `SELECT count(*) FROM outbox WHERE done_at IS NULL`)
}

func (b *sendingBench) requireEffectsDoneOnce(id string) {
	b.t.Helper()
	assert.Zero(b.t, b.effectsLeft())
	assert.Equal(b.t, 1, queryInt(b.t, b.db, `SELECT count(*) FROM contact_timeline WHERE entity_id = $1 AND kind = 'email.sent'`, id))
	assert.Equal(b.t, 1, queryInt(b.t, b.db, `SELECT count(*) FROM webhook_deliveries WHERE event_type = 'email.sent' AND payload->>'message_id' = $1`, id))
	assert.Equal(b.t, "sent", b.status(id))
	b.requireConsistent()
}

func (b *sendingBench) effectsDue() {
	b.t.Helper()
	mustExec(b.t, b.db, `UPDATE outbox SET due_at = clock_timestamp() - INTERVAL '1 second' WHERE done_at IS NULL`)
}

// Requirements: SEND-053.
func TestEffectRetriedAfterTriggerFailureKeepsSent(t *testing.T) {
	b := newSendingBench(t)
	id := b.sentWithEffects()
	// The trigger of an automation that cannot be enrolled in.
	mustExec(t, b.db, `CREATE FUNCTION broken() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'broken'; END $$`)
	mustExec(t, b.db, `CREATE TRIGGER broken AFTER INSERT ON contact_timeline FOR EACH ROW WHEN (NEW.kind = 'email.sent') EXECUTE FUNCTION broken()`)

	b.applyEffects()
	assert.Equal(t, "sent", b.status(id), "what the timeline says changes nothing to the email")
	assert.Equal(t, "timeline_event 1 true", queryString(t, b.db, `SELECT kind || ' ' || attempts || ' ' || (due_at > clock_timestamp() AND claim_token IS NULL) FROM outbox WHERE done_at IS NULL`))
	assert.Equal(t, 1, queryInt(t, b.db, `SELECT count(*) FROM webhook_deliveries`), "the other effect is not held back")

	mustExec(t, b.db, `DROP TRIGGER broken ON contact_timeline`)
	b.effectsDue()
	b.applyEffects()
	b.requireEffectsDoneOnce(id)
}

// Requirements: SEND-137.
func TestEffectWorkerStoppedDuringApplyAppliesOnce(t *testing.T) {
	claim := func(b *sendingBench) []domain.SendEffect {
		b.t.Helper()
		effects, err := b.repo.ClaimEffects(context.Background(), b.id, []domain.SendEffectKind{domain.SendEffectKindTimelineEvent, domain.SendEffectKindOutgoingWebhook}, 10)
		require.NoError(b.t, err)
		return effects
	}
	endLeases := func(b *sendingBench) {
		mustExec(b.t, b.db, `UPDATE outbox SET lease_until = clock_timestamp() - INTERVAL '1 second' WHERE done_at IS NULL`)
	}

	t.Run("another worker applies it", func(t *testing.T) {
		b := newSendingBench(t)
		id := b.sentWithEffects()
		first := claim(b)
		require.Len(t, first, 2)
		reached := newBarrier(t, "the lock of the effect")
		repository.SetSendingHooks(&repository.SendingHooks{BeforeEffectLock: reached.hook})
		var err error
		slow := inBackground(t, "the slow worker", func() { err = b.repo.ApplyEffect(context.Background(), b.id, first[0]) })
		reached.wait()
		endLeases(b)
		b.applyEffects()
		b.requireEffectsDoneOnce(id)
		reached.open()
		slow()
		assert.ErrorIs(t, err, domain.ErrSendLeaseLost)
		assert.ErrorIs(t, b.repo.ApplyEffect(context.Background(), b.id, first[1]), domain.ErrSendLeaseLost)
		b.requireEffectsDoneOnce(id)
	})

	t.Run("another worker holds it", func(t *testing.T) {
		b := newSendingBench(t)
		id := b.sentWithEffects()
		first := claim(b)
		endLeases(b)
		second := claim(b)
		require.Len(t, second, 2)
		for _, effect := range first {
			assert.ErrorIs(t, b.repo.ApplyEffect(context.Background(), b.id, effect), domain.ErrSendLeaseLost)
		}
		for _, effect := range second {
			require.NoError(t, b.repo.ApplyEffect(context.Background(), b.id, effect))
		}
		b.requireEffectsDoneOnce(id)
	})

	t.Run("its lease ends and nobody takes it", func(t *testing.T) {
		b := newSendingBench(t)
		id := b.sentWithEffects()
		first := claim(b)
		endLeases(b)
		for _, effect := range first {
			assert.ErrorIs(t, b.repo.ApplyEffect(context.Background(), b.id, effect), domain.ErrSendLeaseLost)
		}
		assert.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM contact_timeline WHERE entity_id = $1`, id))
		assert.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM webhook_deliveries`))
		b.applyEffects()
		b.requireEffectsDoneOnce(id)
	})
}

// sentTogether sends an email to each address, and returns their ids. All their effects wait.
func (b *sendingBench) sentTogether(addresses ...string) []string {
	b.t.Helper()
	b.addNotification("order")
	b.listen()
	var ids []string
	for _, address := range addresses {
		ids = append(ids, b.send(order(address, "")))
		b.attempt()
	}
	require.Equal(b.t, 2*len(addresses), b.effectsLeft())
	return ids
}

func (b *sendingBench) claimEffects() []domain.SendEffect {
	b.t.Helper()
	effects, err := b.repo.ClaimEffects(context.Background(), b.id, []domain.SendEffectKind{domain.SendEffectKindTimelineEvent, domain.SendEffectKindOutgoingWebhook}, 50)
	require.NoError(b.t, err)
	return effects
}

const toldOnce = "timeline email.sent=1 webhook email.sent=1"

// Requirements: SEND-053.
func TestEffectsAppliedTogetherLeaveOutTheOthers(t *testing.T) {
	t.Run("those another worker applied", func(t *testing.T) {
		b := newSendingBench(t)
		ids := b.sentTogether("ada@example.test", "grace@example.test")
		first := b.claimEffects()
		require.Len(t, first, 4)
		reached := newBarrier(t, "the lock of the effects")
		repository.SetSendingHooks(&repository.SendingHooks{BeforeEffectLock: reached.hook})
		var err error
		slow := inBackground(t, "the slow worker", func() { err = b.repo.ApplyEffects(context.Background(), b.id, first) })
		reached.wait()
		// Another worker took one of them, and applied it.
		mustExec(t, b.db, `UPDATE outbox SET lease_until = clock_timestamp() - INTERVAL '1 second' WHERE id = $1`, first[0].ID)
		second := b.claimEffects()
		require.Len(t, second, 1)
		require.NoError(t, b.repo.ApplyEffect(context.Background(), b.id, second[0]))
		reached.open()
		slow()
		require.NoError(t, err)
		assert.Zero(t, b.effectsLeft(), "the slow worker applied its own")
		for _, id := range ids {
			assert.Equal(t, toldOnce, b.told(id))
		}
	})

	t.Run("those of a contact who is gone", func(t *testing.T) {
		b := newSendingBench(t)
		ids := b.sentTogether("ada@example.test", "grace@example.test")
		effects := b.claimEffects()
		reached := newBarrier(t, "the lock of the effects")
		repository.SetSendingHooks(&repository.SendingHooks{BeforeEffectLock: reached.hook})
		var err error
		slow := inBackground(t, "the worker", func() { err = b.repo.ApplyEffects(context.Background(), b.id, effects) })
		reached.wait()
		b.eraseContact(b.contactID("ada@example.test"))
		reached.open()
		slow()
		require.NoError(t, err)
		assert.Empty(t, b.told(ids[0]))
		assert.Equal(t, toldOnce, b.told(ids[1]))
		assert.Zero(t, b.effectsLeft())
	})
}

func TestEffectsAppliedTogetherDuringAnImportGiveWay(t *testing.T) {
	b := newSendingBench(t)
	addresses := []string{"ada@example.test", "grace@example.test"}
	b.sentTogether(addresses...)
	mustExec(t, b.db, `DELETE FROM contact_segment_queue`)
	contacts := queryStrings(t, b.db, `SELECT id FROM contacts ORDER BY id`)
	require.Len(t, contacts, 2)

	tx, err := b.db.Begin()
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	change := func(contactID string) {
		_, err := tx.Exec(`UPDATE contacts SET last_name = 'Imported', updated_at = NOW() WHERE id = $1`, contactID)
		require.NoError(t, err, "the import must not be the one that stops")
	}
	// In the other order: each has what the other one needs.
	change(contacts[1])
	applied := inBackground(t, "the effects", b.applyEffects)
	b.waitForLockWaiters(1)
	change(contacts[0])
	require.NoError(t, tx.Commit())
	applied()

	assert.Zero(t, b.effectsLeft())
	assert.Equal(t, 2, queryInt(t, b.db, `SELECT count(*) FROM contact_timeline WHERE kind = 'email.sent'`))
	assert.Equal(t, 2, queryInt(t, b.db, `SELECT count(*) FROM webhook_deliveries`))
	assert.Equal(t, 2, queryInt(t, b.db, `SELECT count(*) FROM contacts WHERE last_name = 'Imported'`))
	mustExec(t, b.db, `SELECT pg_stat_force_next_flush()`)
	assert.Zero(t, queryInt(t, b.db, `SELECT deadlocks FROM pg_stat_database WHERE datname = current_database()`), "nobody waited for the database to choose")
}
