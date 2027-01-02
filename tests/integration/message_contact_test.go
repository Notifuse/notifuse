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
// written as its erasure would have left it: nothing has to come back for it later. Writing the
// history tells nothing by itself: a test send, which goes out as it is recorded, does.
//
// Requirements: SEND-083, SEND-195.
func TestMessageHistoryNamesItsContact(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	suite := testutil.NewIntegrationTestSuite(t, func(cfg *config.Config) testutil.AppInterface {
		return app.NewApp(cfg)
	})
	defer suite.Cleanup()

	f := newDeletionFixture(t, suite)
	require.NoError(t, suite.ServerManager.StartBackgroundWorkers(f.ctx))
	history := repository.NewMessageHistoryRepository(suite.ServerManager.GetApp().GetWorkspaceRepository())
	const secret = "0123456789abcdef0123456789abcdef"

	writes := map[string]struct {
		write func(m *domain.MessageHistory) error
		// told is how many entries it leaves on the timeline of its contact.
		told int
	}{
		"create": {write: func(m *domain.MessageHistory) error { return history.Create(f.ctx, f.workspaceID, secret, m) }},
		"test send": {told: 1, write: func(m *domain.MessageHistory) error {
			return suite.ServerManager.GetApp().GetSendingRepository().RecordTestSend(f.ctx, f.workspaceID, secret, "int-1", m)
		}},
	}

	for name, tc := range writes {
		write := func(t *testing.T, m *domain.MessageHistory) {
			t.Helper()
			require.NoError(t, tc.write(m))
			requireEffectsDone(t, f.db)
		}
		t.Run(name+": a message to a contact names it", func(t *testing.T) {
			id, email := f.newContact(t, "named")
			m := personalMessage(&id, email)
			write(t, m)

			row := f.message(t, m.ID)
			assert.Equal(t, email, row.email)
			require.NotNil(t, row.contactID)
			assert.Equal(t, id, *row.contactID)
			assert.Contains(t, row.data, "_encrypted")
			assert.NotNil(t, row.statusInfo)
			assert.NotNil(t, row.options)
			assert.Equal(t, tc.told, f.count(t, `SELECT count(*) FROM contact_timeline
				WHERE contact_id = $1::uuid AND kind = 'email.sent' AND entity_id = $2`, id, m.ID))
			assert.Equal(t, tc.told, f.timelineOf(t, m.ID))
		})

		t.Run(name+": a message to an address that is not a contact is kept whole, without a timeline", func(t *testing.T) {
			m := personalMessage(nil, "stranger-"+uuid.New().String()[:8]+"@example.com")
			write(t, m)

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
			write(t, m)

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
}
