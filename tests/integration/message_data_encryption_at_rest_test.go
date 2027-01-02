//go:build integration
// +build integration

package integration

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/tests/testutil"
)

// TestMessageDataStaysEncryptedWhateverTheOutcome asserts the encryption at rest of the data an
// email is built with. The attempt writes what it sends in message_data, and each outcome then
// writes in the same row: the email leaves, its provider refuses it, or nobody answers and it
// waits for another attempt, with its inputs. The same send runs for each, in a workspace whose
// provider gives that outcome.
//
// Requirements: SEND-189.
func TestMessageDataStaysEncryptedWhateverTheOutcome(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	suite := testutil.NewIntegrationTestSuite(t, appFactory)
	defer func() { suite.Cleanup() }()
	require.NoError(t, suite.ServerManager.StartBackgroundWorkers(context.Background()))

	factory := suite.DataFactory
	client := suite.APIClient

	user, err := factory.CreateUser()
	require.NoError(t, err)
	require.NoError(t, client.Login(user.Email, "password"))

	// A string that appears nowhere but the template data, so finding it in the
	// stored column means the blob went in as plaintext.
	canary := "PLAINTEXT-CANARY-" + uuid.New().String()

	// send wires a workspace to smtpPort, sends one transactional notification carrying the
	// canary, waits for the outcome, written "message status / request status", and checks that
	// nothing in the workspace database shows the canary. It returns what the message tells of
	// the outcome.
	send := func(t *testing.T, smtpPort int, outcome string) (statusInfo string) {
		t.Helper()

		workspace, err := factory.CreateWorkspace()
		require.NoError(t, err)
		require.NoError(t, factory.AddUserToWorkspace(user.ID, workspace.ID, "owner"))

		_, err = factory.SetupWorkspaceWithSMTPProvider(workspace.ID,
			testutil.WithIntegrationEmailProvider(domain.EmailProvider{
				Kind: domain.EmailProviderKindSMTP,
				Senders: []domain.EmailSender{
					domain.NewEmailSender("noreply@notifuse.test", "Encryption At Rest"),
				},
				SMTP: &domain.SMTPSettings{
					Host: "127.0.0.1", Port: smtpPort, UseTLS: false,
				},
				RateLimitPerMinute: 1000,
			}))
		require.NoError(t, err)
		client.SetWorkspaceID(workspace.ID)

		contactEmail := fmt.Sprintf("at-rest-%s@example.com", uuid.New().String()[:8])
		_, err = factory.CreateContact(workspace.ID, testutil.WithContactEmail(contactEmail))
		require.NoError(t, err)

		template, err := factory.CreateTemplate(workspace.ID,
			testutil.WithTemplateName("at rest"),
			testutil.WithTemplateSubject("at rest "+uuid.New().String()[:8]),
			testutil.WithCodeModeTemplate(`<mjml><mj-body><mj-section><mj-column>
				<mj-text>Note: {{ order_note }}</mj-text>
			</mj-column></mj-section></mj-body></mjml>`))
		require.NoError(t, err)

		notification, err := factory.CreateTransactionalNotification(workspace.ID,
			testutil.WithTransactionalNotificationID("at-rest"),
			testutil.WithTransactionalNotificationChannels(domain.ChannelTemplates{
				domain.TransactionalChannelEmail: domain.ChannelTemplate{
					TemplateID: template.ID,
					Settings:   map[string]interface{}{},
				},
			}))
		require.NoError(t, err)

		resp, err := client.SendTransactionalNotification(map[string]interface{}{
			"id":       notification.ID,
			"contact":  map[string]interface{}{"email": contactEmail},
			"channels": []string{"email"},
			"data":     map[string]interface{}{"order_note": canary},
		})
		require.NoError(t, err)
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode, "%s", body)

		wsDB, err := suite.DBManager.GetWorkspaceDB(workspace.ID)
		require.NoError(t, err)
		require.Eventually(t, func() bool {
			return queryString(t, wsDB, `SELECT m.status || ' / ' || COALESCE((SELECT r.status FROM send_requests r WHERE r.id = m.id), 'none')
				FROM message_history m WHERE m.contact_email = $1`, contactEmail) == outcome
		}, 20*time.Second, 20*time.Millisecond, "the email reaches the outcome %q", outcome)

		var blob string
		require.NoError(t, wsDB.QueryRow(`SELECT message_data::text, COALESCE(status_info, '') FROM message_history WHERE contact_email = $1`,
			contactEmail).Scan(&blob, &statusInfo))
		assert.Contains(t, blob, "_encrypted", "the attempt wrote what it sent, encrypted")
		assert.Empty(t, scanWorkspaceForText(t, wsDB, canary), "the template data is readable in the database")
		return statusInfo
	}

	t.Run("an email that leaves", func(t *testing.T) {
		assert.Empty(t, send(t, 1025, "sent / none"), "an email that left was annotated with a failure reason") // Mailpit
	})

	t.Run("an email that its provider refuses", func(t *testing.T) {
		relay := newSendingRelay(t)
		relay.onMessage(answers("554 5.7.1 not here"))
		statusInfo := send(t, relay.port, "failed / none")
		require.Len(t, relay.received(), 1, "the provider refused the email itself")
		assert.Contains(t, statusInfo, "5.7.1 not here", "the refusal is recorded with what the provider said")
	})

	t.Run("an email that waits for another attempt", func(t *testing.T) {
		send(t, 9999, "pending / retry") // nothing listening
	})
}
