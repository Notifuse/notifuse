//go:build integration
// +build integration

package integration

import (
	"database/sql"
	"testing"
	"time"

	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/app"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/repository"
	"github.com/Notifuse/notifuse/tests/testutil"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// eventContact returns the contact noted on a stored provider event.
func (f *deletionFixture) eventContact(t *testing.T, eventID string) *string {
	t.Helper()
	var contactID *string
	require.NoError(t, f.db.QueryRowContext(f.ctx,
		`SELECT contact_id::text FROM inbound_webhook_events WHERE id = $1::uuid`, eventID).Scan(&contactID))
	return contactID
}

// eventTimeline counts the timeline entries of a kind a provider event left on a contact.
func (f *deletionFixture) eventTimeline(t *testing.T, contactID, kind, entityID string) int {
	t.Helper()
	return f.count(t, `SELECT count(*) FROM contact_timeline
		WHERE contact_id = $1::uuid AND entity_type = 'inbound_webhook_event' AND kind = $2 AND entity_id = $3`,
		contactID, kind, entityID)
}

func providerEvent(eventType domain.EmailEventType, email string) *domain.InboundWebhookEvent {
	messageID := "msg-" + uuid.New().String()
	return domain.NewInboundWebhookEvent(uuid.New().String(), eventType, domain.WebhookSourceSES, "integration-1",
		email, &messageID, time.Now().UTC(), `{}`)
}

// A provider reports an address. Its event goes to the contact that holds that address when
// the event is stored, and to nobody when no contact does. A reply names the contact of the
// email it answers, and follows that contact to its new address.
func TestProviderEventNamesTheContactItIsAbout(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	suite := testutil.NewIntegrationTestSuite(t, func(cfg *config.Config) testutil.AppInterface {
		return app.NewApp(cfg)
	})
	defer suite.Cleanup()

	f := newDeletionFixture(t, suite)
	events := repository.NewInboundWebhookEventRepository(suite.ServerManager.GetApp().GetWorkspaceRepository())
	rename := func(t *testing.T, id, to string) {
		t.Helper()
		f.exec(t, `UPDATE contacts SET email = $2 WHERE id = $1::uuid`, id, to)
	}
	const generic = "insert_inbound_webhook_event"

	t.Run("an event about a contact's address names that contact and shows on its timeline", func(t *testing.T) {
		id, email := f.newContact(t, "bounced")
		event := providerEvent(domain.EmailEventBounce, email)
		require.NoError(t, events.StoreEvents(f.ctx, f.workspaceID, []*domain.InboundWebhookEvent{event}))

		named := f.eventContact(t, event.ID)
		require.NotNil(t, named)
		assert.Equal(t, id, *named)
		assert.Equal(t, 1, f.eventTimeline(t, id, generic, *event.MessageID))
	})

	t.Run("an event about an address nobody holds names nobody", func(t *testing.T) {
		event := providerEvent(domain.EmailEventComplaint, "stranger-"+uuid.New().String()[:8]+"@example.com")
		require.NoError(t, events.StoreEvents(f.ctx, f.workspaceID, []*domain.InboundWebhookEvent{event}))

		assert.Nil(t, f.eventContact(t, event.ID))
		assert.Zero(t, f.count(t, `SELECT count(*) FROM contact_timeline WHERE entity_id = $1`, *event.MessageID))
	})

	t.Run("after a change of address, an event about the old address follows the address", func(t *testing.T) {
		first, email := f.newContact(t, "moved")
		rename(t, first, "moved-to-"+email)

		left := providerEvent(domain.EmailEventBounce, email)
		require.NoError(t, events.StoreEvents(f.ctx, f.workspaceID, []*domain.InboundWebhookEvent{left}))
		assert.Nil(t, f.eventContact(t, left.ID), "nobody holds the address any more")
		assert.Zero(t, f.eventTimeline(t, first, generic, *left.MessageID))

		second, _ := f.newContactAt(t, email)
		taken := providerEvent(domain.EmailEventBounce, email)
		require.NoError(t, events.StoreEvents(f.ctx, f.workspaceID, []*domain.InboundWebhookEvent{taken}))
		named := f.eventContact(t, taken.ID)
		require.NotNil(t, named)
		assert.Equal(t, second, *named, "the contact that holds the address now")
		assert.Equal(t, 1, f.eventTimeline(t, second, generic, *taken.MessageID))
		assert.Zero(t, f.eventTimeline(t, first, generic, *taken.MessageID))
	})

	t.Run("an event the provider posts again keeps the contact it was first stored with", func(t *testing.T) {
		first, email := f.newContact(t, "replayed")
		event := providerEvent(domain.EmailEventBounce, email)
		require.NoError(t, events.StoreEvents(f.ctx, f.workspaceID, []*domain.InboundWebhookEvent{event}))

		rename(t, first, "replayed-to-"+email)
		second, _ := f.newContactAt(t, email)
		require.NoError(t, events.StoreEvents(f.ctx, f.workspaceID, []*domain.InboundWebhookEvent{event}))

		named := f.eventContact(t, event.ID)
		require.NotNil(t, named)
		assert.Equal(t, first, *named)
		assert.Equal(t, 1, f.eventTimeline(t, first, generic, *event.MessageID), "one entry, not one per delivery")
		assert.Zero(t, f.eventTimeline(t, second, generic, *event.MessageID))
	})

	t.Run("a reply follows the contact of the email it answers to its new address", func(t *testing.T) {
		first, email := f.newContact(t, "replied")
		rename(t, first, "replied-to-"+email)
		second, _ := f.newContactAt(t, email)

		reply := providerEvent(domain.EmailEventReply, email)
		reply.ContactID = &first
		inserted, err := events.StoreReplyEvent(f.ctx, f.workspaceID, reply)
		require.NoError(t, err)
		require.True(t, inserted)

		named := f.eventContact(t, reply.ID)
		require.NotNil(t, named)
		assert.Equal(t, first, *named)
		assert.Equal(t, 1, f.eventTimeline(t, first, "email.replied", *reply.MessageID))
		assert.Zero(t, f.eventTimeline(t, second, "email.replied", *reply.MessageID), "not the new holder of the address")

		// The provider's retry of the same reply stores nothing more.
		again := providerEvent(domain.EmailEventReply, email)
		again.MessageID, again.ContactID = reply.MessageID, &first
		inserted, err = events.StoreReplyEvent(f.ctx, f.workspaceID, again)
		require.NoError(t, err)
		assert.False(t, inserted)
		assert.Equal(t, 1, f.eventTimeline(t, first, "email.replied", *reply.MessageID))
	})

	t.Run("a reply to an email that names no contact goes to the holder of its address", func(t *testing.T) {
		id, email := f.newContact(t, "unnamed")
		reply := providerEvent(domain.EmailEventAutoReply, email)
		inserted, err := events.StoreReplyEvent(f.ctx, f.workspaceID, reply)
		require.NoError(t, err)
		require.True(t, inserted)

		named := f.eventContact(t, reply.ID)
		require.NotNil(t, named)
		assert.Equal(t, id, *named)
		assert.Equal(t, 1, f.eventTimeline(t, id, "email.auto_reply", *reply.MessageID))
	})

	t.Run("an event that names a contact that is gone names nobody, whoever holds the address", func(t *testing.T) {
		holder, email := f.newContact(t, "reused")
		gone := uuid.New().String()
		reply := providerEvent(domain.EmailEventReply, email)
		reply.ContactID = &gone
		inserted, err := events.StoreReplyEvent(f.ctx, f.workspaceID, reply)
		require.NoError(t, err)
		require.True(t, inserted)

		assert.Nil(t, f.eventContact(t, reply.ID))
		assert.Zero(t, f.eventTimeline(t, holder, "email.replied", *reply.MessageID))
	})

	t.Run("one delivery stores each of its events with its own contact", func(t *testing.T) {
		a, emailA := f.newContact(t, "batch-a")
		b, emailB := f.newContact(t, "batch-b")
		moved, emailMoved := f.newContact(t, "batch-moved")
		rename(t, moved, "batch-moved-to-"+emailMoved)

		forA, forB := providerEvent(domain.EmailEventBounce, emailA), providerEvent(domain.EmailEventComplaint, emailB)
		forNobody := providerEvent(domain.EmailEventBounce, emailMoved)
		forNamed := providerEvent(domain.EmailEventBounce, emailMoved)
		forNamed.ContactID = &moved
		secondForA := providerEvent(domain.EmailEventDelivered, emailA)
		batch := []*domain.InboundWebhookEvent{forA, forB, forNobody, forNamed, secondForA}
		require.NoError(t, events.StoreEvents(f.ctx, f.workspaceID, batch))

		want := map[string]*string{forA.ID: &a, forB.ID: &b, forNobody.ID: nil, forNamed.ID: &moved, secondForA.ID: &a}
		for _, event := range batch {
			assert.Equal(t, want[event.ID], f.eventContact(t, event.ID), "event about %s", event.RecipientEmail)
		}
	})

	// The insert locks the contact it names. A deletion of that contact, already begun,
	// is waited for: the event is then stored with no contact, so nothing of it is left on
	// a timeline for the deletion to miss.
	t.Run("an event stored while its contact is being deleted waits, then names nobody", func(t *testing.T) {
		id, email := f.newContact(t, "deleting")
		tx, err := f.db.BeginTx(f.ctx, nil)
		require.NoError(t, err)
		defer func() { _ = tx.Rollback() }()
		_, err = tx.ExecContext(f.ctx, `DELETE FROM contact_timeline WHERE contact_id = $1::uuid`, id)
		require.NoError(t, err)
		_, err = tx.ExecContext(f.ctx, `DELETE FROM contacts WHERE id = $1::uuid`, id)
		require.NoError(t, err)

		event := providerEvent(domain.EmailEventBounce, email)
		stored := make(chan error, 1)
		go func() { stored <- events.StoreEvents(f.ctx, f.workspaceID, []*domain.InboundWebhookEvent{event}) }()

		// The insert is waiting on the contact row the deletion holds.
		require.Eventually(t, func() bool {
			var waiting int
			err := f.db.QueryRowContext(f.ctx, `SELECT count(*) FROM pg_stat_activity
				WHERE datname = current_database() AND wait_event_type = 'Lock'
				  AND query LIKE '%INSERT INTO inbound_webhook_events%' AND pid <> pg_backend_pid()`).Scan(&waiting)
			return err == nil && waiting == 1
		}, 10*time.Second, 20*time.Millisecond, "the insert should wait for the deletion")
		select {
		case err := <-stored:
			t.Fatalf("the insert finished before the deletion committed: %v", err)
		default:
		}

		require.NoError(t, tx.Commit())
		require.NoError(t, <-stored)

		assert.Nil(t, f.eventContact(t, event.ID))
		assert.Zero(t, f.count(t, `SELECT count(*) FROM contact_timeline WHERE contact_id = $1::uuid`, id))
		var address sql.NullString
		require.NoError(t, f.db.QueryRowContext(f.ctx,
			`SELECT recipient_email FROM inbound_webhook_events WHERE id = $1::uuid`, event.ID).Scan(&address))
		assert.Equal(t, email, address.String, "the event itself is kept, for the erasure of the address to remove")
	})
}
