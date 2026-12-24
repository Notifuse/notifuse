//go:build integration
// +build integration

package integration

import (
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

// messageRow is what a message keeps about its recipient and of its personal content.
type messageRow struct {
	email, data                string
	contactID, statusInfo      *string
	options, attachments, link *string
	failed                     bool
}

func (f *deletionFixture) message(t *testing.T, id string) messageRow {
	t.Helper()
	var row messageRow
	require.NoError(t, f.db.QueryRowContext(f.ctx, `
		SELECT contact_email, contact_id::text, message_data::text, status_info, channel_options::text,
		       attachments::text, clicked_links::text, failed_at IS NOT NULL
		FROM message_history WHERE id = $1`, id).
		Scan(&row.email, &row.contactID, &row.data, &row.statusInfo, &row.options, &row.attachments, &row.link, &row.failed))
	return row
}

// timelineOf counts the timeline entries a message left, on any contact.
func (f *deletionFixture) timelineOf(t *testing.T, messageID string) int {
	t.Helper()
	return f.count(t, `SELECT count(*) FROM contact_timeline WHERE entity_type = 'message_history' AND entity_id = $1`, messageID)
}

func personalMessage(contactID *string, email string) *domain.MessageHistory {
	now := time.Now().UTC()
	subject := "Hello " + email
	info := "550 mailbox of " + email + " unavailable"
	return &domain.MessageHistory{
		ID: uuid.New().String(), ContactEmail: email, ContactID: contactID,
		TemplateID: "tpl-1", TemplateVersion: 1, Channel: "email",
		MessageData:    domain.MessageData{Data: map[string]interface{}{"contact": map[string]interface{}{"email": email}}},
		ChannelOptions: &domain.ChannelOptions{Subject: &subject},
		StatusInfo:     &info,
		SentAt:         now, CreatedAt: now, UpdatedAt: now,
	}
}

// A message names the contact it was sent to, and one written for a contact that is gone is
// written as its erasure would have left it: nothing has to come back for it later.
func TestMessageHistoryNamesItsContact(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	suite := testutil.NewIntegrationTestSuite(t, func(cfg *config.Config) testutil.AppInterface {
		return app.NewApp(cfg)
	})
	defer suite.Cleanup()

	f := newDeletionFixture(t, suite)
	history := repository.NewMessageHistoryRepository(suite.ServerManager.GetApp().GetWorkspaceRepository())
	const secret = "0123456789abcdef0123456789abcdef"

	writes := map[string]func(m *domain.MessageHistory) error{
		"create": func(m *domain.MessageHistory) error { return history.Create(f.ctx, f.workspaceID, secret, m) },
		"upsert": func(m *domain.MessageHistory) error { return history.Upsert(f.ctx, f.workspaceID, secret, m) },
	}

	for name, write := range writes {
		t.Run(name+": a message to a contact names it and shows on its timeline", func(t *testing.T) {
			id, email := f.newContact(t, "named")
			m := personalMessage(&id, email)
			require.NoError(t, write(m))

			row := f.message(t, m.ID)
			assert.Equal(t, email, row.email)
			require.NotNil(t, row.contactID)
			assert.Equal(t, id, *row.contactID)
			assert.Contains(t, row.data, "_encrypted")
			assert.NotNil(t, row.statusInfo)
			assert.NotNil(t, row.options)
			assert.Equal(t, 1, f.count(t, `SELECT count(*) FROM contact_timeline
				WHERE contact_id = $1::uuid AND kind = 'email.sent' AND entity_id = $2`, id, m.ID))
		})

		t.Run(name+": a message to an address that is not a contact is kept whole, without a timeline", func(t *testing.T) {
			m := personalMessage(nil, "stranger-"+uuid.New().String()[:8]+"@example.com")
			require.NoError(t, write(m))

			row := f.message(t, m.ID)
			assert.Equal(t, m.ContactEmail, row.email)
			assert.Nil(t, row.contactID)
			assert.Contains(t, row.data, "_encrypted")
			assert.NotNil(t, row.statusInfo)
			assert.Zero(t, f.timelineOf(t, m.ID))
		})

		t.Run(name+": a message for a contact that is gone is written already anonymous", func(t *testing.T) {
			gone := uuid.New().String()
			m := personalMessage(&gone, "gone-"+uuid.New().String()[:8]+"@example.com")
			require.NoError(t, write(m))

			row := f.message(t, m.ID)
			assert.Equal(t, "DELETED_EMAIL", row.email)
			assert.Nil(t, row.contactID)
			assert.Equal(t, "{}", row.data)
			assert.Nil(t, row.statusInfo)
			assert.Nil(t, row.options)
			assert.Nil(t, row.attachments)
			assert.Zero(t, f.timelineOf(t, m.ID))
			assert.Zero(t, f.count(t, `SELECT count(*) FROM contact_segment_queue WHERE contact_id = $1::uuid`, gone))
		})
	}

	t.Run("the outcome of a retry, for a contact deleted since the first attempt, brings nothing personal back", func(t *testing.T) {
		id, email := f.newContact(t, "retried")
		first := personalMessage(&id, email)
		require.NoError(t, history.Upsert(f.ctx, f.workspaceID, secret, first))

		status, body := f.delete(t, map[string]interface{}{"contact_id": id})
		require.Equal(t, 200, status, body)
		require.Equal(t, "DELETED_EMAIL", f.message(t, first.ID).email)

		retry := personalMessage(&id, email)
		retry.ID = first.ID
		require.NoError(t, history.Upsert(f.ctx, f.workspaceID, secret, retry))

		row := f.message(t, first.ID)
		assert.Equal(t, "DELETED_EMAIL", row.email)
		assert.Nil(t, row.contactID)
		assert.Equal(t, "{}", row.data)
		assert.Nil(t, row.statusInfo, "the error of the retry quotes the address")
		assert.Nil(t, row.options)
		assert.Nil(t, row.attachments)
	})
}

// An email waiting in the queue is not sent once its contact is gone or has moved to another
// address: it was built for that contact, at that address.
func TestQueuedEmailIsDroppedWhenItsRecipientChanged(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	suite := testutil.NewIntegrationTestSuite(t, func(cfg *config.Config) testutil.AppInterface {
		return app.NewApp(cfg)
	})
	defer suite.Cleanup()

	f := newDeletionFixture(t, suite)
	workspaces := suite.ServerManager.GetApp().GetWorkspaceRepository()
	queue := repository.NewEmailQueueRepository(workspaces)
	history := repository.NewMessageHistoryRepository(workspaces)
	const secret = "0123456789abcdef0123456789abcdef"

	enqueue := func(t *testing.T, contactID *string, email string) *domain.EmailQueueEntry {
		t.Helper()
		entry := &domain.EmailQueueEntry{
			SourceType: domain.EmailQueueSourceBroadcast, SourceID: "b-1", IntegrationID: "i-1",
			ProviderKind: domain.EmailProviderKindSMTP, ContactID: contactID, ContactEmail: email,
			MessageID: uuid.New().String(), TemplateID: "tpl-1",
			Payload: domain.EmailQueuePayload{Subject: "Hello " + email, HTMLContent: "<p>" + email + "</p>"},
		}
		require.NoError(t, queue.Enqueue(f.ctx, f.workspaceID, []*domain.EmailQueueEntry{entry}))
		return entry
	}
	queued := func(t *testing.T, entry *domain.EmailQueueEntry) int {
		t.Helper()
		return f.count(t, `SELECT count(*) FROM email_queue WHERE id = $1`, entry.ID)
	}
	// checkNow claims an entry as the worker does, then checks it.
	checkNow := func(t *testing.T, entry *domain.EmailQueueEntry) (domain.SendCheck, error) {
		t.Helper()
		require.NoError(t, queue.MarkAsProcessing(f.ctx, f.workspaceID, entry.ID))
		return queue.CheckBeforeSend(f.ctx, f.workspaceID, entry)
	}
	rename := func(t *testing.T, id, to string) {
		t.Helper()
		f.exec(t, `UPDATE contacts SET email = $2 WHERE id = $1::uuid`, id, to)
	}

	t.Run("an entry read back carries the contact it was queued for", func(t *testing.T) {
		id, email := f.newContact(t, "kept")
		entry := enqueue(t, &id, email)

		var stored *string
		require.NoError(t, f.db.QueryRowContext(f.ctx, `SELECT contact_id::text FROM email_queue WHERE id = $1`, entry.ID).Scan(&stored))
		require.NotNil(t, stored)
		assert.Equal(t, id, *stored)
	})

	t.Run("the contact still holds the address: the entry stays", func(t *testing.T) {
		id, email := f.newContact(t, "holds")
		entry := enqueue(t, &id, email)

		check, err := checkNow(t, entry)
		require.NoError(t, err)
		assert.Equal(t, domain.SendCheckSend, check)
		assert.Equal(t, 1, queued(t, entry))
	})

	t.Run("an address that differs by its case alone is the same mailbox: the entry stays", func(t *testing.T) {
		id, email := f.newContact(t, "cased")
		entry := enqueue(t, &id, "Cased-"+email[len("cased-"):])

		check, err := checkNow(t, entry)
		require.NoError(t, err)
		assert.Equal(t, domain.SendCheckSend, check)
		assert.Equal(t, 1, queued(t, entry))
	})

	t.Run("an entry without a contact is sent as before, whoever holds its address", func(t *testing.T) {
		entry := enqueue(t, nil, "nobody-"+uuid.New().String()[:8]+"@example.com")

		check, err := checkNow(t, entry)
		require.NoError(t, err)
		assert.Equal(t, domain.SendCheckSend, check)
		assert.Equal(t, 1, queued(t, entry))
	})

	t.Run("the contact is gone: the entry goes, and no message is written for it", func(t *testing.T) {
		gone := uuid.New().String()
		entry := enqueue(t, &gone, "gone-"+uuid.New().String()[:8]+"@example.com")

		check, err := checkNow(t, entry)
		require.NoError(t, err)
		assert.Equal(t, domain.SendCheckRecipientChanged, check)
		assert.Zero(t, queued(t, entry))
		assert.Zero(t, f.count(t, `SELECT count(*) FROM message_history WHERE id = $1`, entry.MessageID))
	})

	t.Run("the contact moved to another address: the entry goes", func(t *testing.T) {
		id, email := f.newContact(t, "moved")
		entry := enqueue(t, &id, email)
		rename(t, id, "moved-to-"+email)

		check, err := checkNow(t, entry)
		require.NoError(t, err)
		assert.Equal(t, domain.SendCheckRecipientChanged, check)
		assert.Zero(t, queued(t, entry))
	})

	t.Run("the address went to another contact: the entry goes, the other contact's own entry stays", func(t *testing.T) {
		id, email := f.newContact(t, "reused")
		entry := enqueue(t, &id, email)
		rename(t, id, "left-"+email)
		holder, _ := f.newContactAt(t, email)
		own := enqueue(t, &holder, email)

		check, err := checkNow(t, entry)
		require.NoError(t, err)
		assert.Equal(t, domain.SendCheckRecipientChanged, check, "content built for the first contact must not reach whoever holds its old address")
		assert.Zero(t, queued(t, entry))

		check, err = checkNow(t, own)
		require.NoError(t, err)
		assert.Equal(t, domain.SendCheckSend, check)
		assert.Equal(t, 1, queued(t, own))
	})

	t.Run("a message an earlier attempt wrote is kept, emptied, and still takes a complaint", func(t *testing.T) {
		id, email := f.newContact(t, "attempted")
		f.exec(t, `INSERT INTO contact_lists (contact_id, list_id, status) VALUES ($1::uuid, $2, 'active')`, id, f.listID)
		entry := enqueue(t, &id, email)

		// The first attempt failed after the provider was asked: its outcome is on record.
		attempt := personalMessage(&id, email)
		attempt.ID = entry.MessageID
		attempt.ListID = &f.listID
		failedAt := time.Now().UTC()
		attempt.FailedAt = &failedAt
		require.NoError(t, history.Upsert(f.ctx, f.workspaceID, secret, attempt))
		// No writer stores attachments or clicked links with the message itself: set here.
		f.exec(t, `UPDATE message_history SET clicked_links = '{"https://example.com/a": {"verified": true}}'::jsonb,
			attachments = '[{"checksum": "abc", "filename": "invoice.pdf"}]'::jsonb WHERE id = $1`, entry.MessageID)
		timelineBefore := f.timelineOf(t, entry.MessageID)
		require.NotZero(t, timelineBefore)

		rename(t, id, "attempted-to-"+email)
		check, err := checkNow(t, entry)
		require.NoError(t, err)
		require.Equal(t, domain.SendCheckRecipientChanged, check)
		assert.Zero(t, queued(t, entry))

		row := f.message(t, entry.MessageID)
		assert.Equal(t, email, row.email, "what comes back for the earlier attempt must still find the message")
		require.NotNil(t, row.contactID)
		assert.Equal(t, id, *row.contactID)
		assert.Equal(t, "{}", row.data)
		assert.Nil(t, row.statusInfo)
		assert.Nil(t, row.options)
		assert.Nil(t, row.attachments)
		assert.Nil(t, row.link)
		assert.True(t, row.failed, "the outcome of the attempt is not personal")
		assert.Equal(t, timelineBefore, f.timelineOf(t, entry.MessageID),
			"emptying the message is not a change to report: the old status_info would be copied into the timeline")

		// The setting that silenced the trigger ended with its transaction: on the same
		// pool, a complaint for this message is recorded, on the list the message was sent
		// for and for whoever holds its address now.
		holder, _ := f.newContactAt(t, email)
		f.exec(t, `INSERT INTO contact_lists (contact_id, list_id, status) VALUES ($1::uuid, $2, 'active')`, holder, f.listID)
		for i := 0; i < 20; i++ {
			var setting string
			require.NoError(t, f.db.QueryRowContext(f.ctx, `SELECT COALESCE(current_setting('notifuse.history_redaction', true), '')`).Scan(&setting))
			require.NotEqual(t, "on", setting, "the setting leaked to a pooled connection")
		}
		complainedAt := time.Now().UTC()
		require.NoError(t, history.SetStatusesIfNotSet(f.ctx, f.workspaceID, []domain.MessageEventUpdate{
			{ID: entry.MessageID, Event: domain.MessageEventComplained, Timestamp: complainedAt},
		}))
		assert.Equal(t, 1, f.count(t, `SELECT count(*) FROM contact_lists WHERE contact_id = $1::uuid AND list_id = $2 AND status = 'complained'`, holder, f.listID))
		assert.Equal(t, 1, f.count(t, `SELECT count(*) FROM contact_timeline
			WHERE contact_id = $1::uuid AND kind = 'email.complained' AND entity_id = $2`, id, entry.MessageID),
			"the contact the message was sent to still sees what happened to it")
	})
}
