//go:build integration

package integration

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

// testSent is the history of a test that a provider took.
func testSent(contact *domain.Contact) *domain.MessageHistory {
	now := time.Now().UTC()
	return &domain.MessageHistory{
		ID: uuid.NewString(), ContactEmail: contact.Email, ContactID: &contact.ID, TemplateID: "tpl", TemplateVersion: 1, Channel: "email",
		MessageData: domain.MessageData{Data: domain.MapOfAny{"code": "42"}}, SentAt: now, CreatedAt: now, UpdatedAt: now,
	}
}

// Requirements: SEND-195.
func TestTestSendIsAnnouncedAndItsReturnsCount(t *testing.T) {
	b := newSendingBench(t)
	b.listen()
	b.addNotification("order")
	message := testSent(b.addContact("ada@example.test", "Ada"))
	require.NoError(t, b.repo.RecordTestSend(context.Background(), b.id, "key", "tx", message))
	assert.Equal(t, "sent", b.status(message.ID))
	b.applyEffects()
	assert.Equal(t, "timeline email.sent=1 webhook email.sent=1", b.told(message.ID))

	b.receivesFrom(domain.EmailProviderKindSendGrid, "")
	assert.Equal(t, http.StatusOK, b.webhooks(time.Minute)(sendGridDelivery(sendGridEvent("ada@example.test", message.ID, nil))))
	assert.Equal(t, "hard_bounced", b.deliveryState(message.ID))
	assert.Equal(t, "hard_bounce:provider_webhook", b.blocks("ada@example.test"))
	b.requireConsistent()
}

// A test can go to a colleague who is nobody's contact.
//
// Requirements: SEND-195.
func TestTestSendToNobodysAddressIsAnnounced(t *testing.T) {
	b := newSendingBench(t)
	b.listen()
	b.addNotification("order")
	message := testSent(&domain.Contact{Email: "eve@example.test"})
	message.ContactID = nil
	require.NoError(t, b.repo.RecordTestSend(context.Background(), b.id, "key", "tx", message))
	b.applyEffects()
	assert.Equal(t, "webhook email.sent=1", b.told(message.ID))
	assert.Equal(t, 1, queryInt(t, b.db, `SELECT count(*) FROM webhook_deliveries WHERE payload::text LIKE '%eve@example.test%'`))
	b.requireConsistent()
}

// The webhook of a test that named no contact is being written when its address is erased.
//
// Requirements: SEND-197.
func TestAddressErasureDuringTheWebhookOfATestKeepsNothing(t *testing.T) {
	for name, apply := range map[string]func(b *sendingBench, effects []domain.SendEffect) error{
		"alone": func(b *sendingBench, effects []domain.SendEffect) error {
			return b.repo.ApplyEffect(context.Background(), b.id, effects[0])
		},
		"with others": func(b *sendingBench, effects []domain.SendEffect) error {
			return b.repo.ApplyEffects(context.Background(), b.id, effects)
		},
	} {
		t.Run(name, func(t *testing.T) {
			b := newSendingBench(t)
			b.listen()
			message := testSent(&domain.Contact{Email: "eve@example.test"})
			message.ContactID = nil
			require.NoError(t, b.repo.RecordTestSend(context.Background(), b.id, "key", "tx", message))
			eve := b.addContact("eve@example.test", "Eve")
			effects := b.claimEffects()
			require.Len(t, effects, 1)
			require.Empty(t, effects[0].ContactID)

			// The delivery is written, and not committed yet. The trigger sleeps: a batch gives up on a lock.
			mustExec(t, b.db, `CREATE FUNCTION wait_for_test() RETURNS TRIGGER AS $$ BEGIN
				WHILE NOT pg_try_advisory_xact_lock(42) LOOP PERFORM pg_sleep(0.01); END LOOP; RETURN NULL; END $$ LANGUAGE plpgsql`)
			mustExec(t, b.db, `CREATE TRIGGER wait_for_test AFTER INSERT ON webhook_deliveries FOR EACH ROW EXECUTE FUNCTION wait_for_test()`)
			written := b.holdLock(`SELECT pg_advisory_xact_lock(42)`)
			var applied, erased error
			worker := inBackground(t, "the effect", func() { applied = apply(b, effects) })
			b.eventually("the delivery is written", func() bool {
				return queryInt(t, b.db, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event = 'PgSleep'`) == 1
			})
			erasure := inBackground(t, "the erasure", func() { erased = b.deleteContact(eve.ID, false) })
			b.waitForLockWaiters(1)
			written()
			worker()
			erasure()
			require.NoError(t, applied)
			require.NoError(t, erased)
			b.requireForgotten(eve.ID, "eve@example.test")
		})
	}
}

// Requirements: SEND-197.
func TestTestSendDuringContactDeletionKeepsNothing(t *testing.T) {
	b := newSendingBench(t)
	b.listen()
	message := testSent(b.addContact("ada@example.test", "Ada"))

	// The contact is deleted, and not committed yet: the history waits for it.
	deleted := b.holdLock(`DELETE FROM contacts WHERE id = $1 RETURNING 1`, *message.ContactID)
	recorded := inBackground(t, "the history", func() {
		assert.NoError(t, b.repo.RecordTestSend(context.Background(), b.id, "key", "tx", message))
	})
	b.waitForLockWaiters(1)
	deleted()
	recorded()

	assert.Equal(t, "sent", b.status(message.ID))
	assert.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM message_history WHERE contact_id IS NOT NULL OR contact_email = $1 OR message_data <> '{}'::jsonb`, message.ContactEmail))
	assert.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM outbox`))
}

// Requirements: SEND-195.
func TestTestSendDuringUpgradeIsStillRecorded(t *testing.T) {
	b := newSendingBench(t)
	message := testSent(b.addContact("ada@example.test", "Ada"))
	mustExec(t, b.db, `UPDATE engine_state SET migration_status = 'draining'`)
	require.NoError(t, b.repo.RecordTestSend(context.Background(), b.id, "key", "tx", message), "its email left")
	mustExec(t, b.db, `UPDATE engine_state SET migration_status = 'migrating'`)
	other := testSent(&domain.Contact{ID: *message.ContactID, Email: message.ContactEmail})
	assert.ErrorIs(t, b.repo.RecordTestSend(context.Background(), b.id, "key", "tx", other), domain.ErrSendingDraining)
	assert.Equal(t, 1, queryInt(t, b.db, `SELECT count(*) FROM message_history`))
}
