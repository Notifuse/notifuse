package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/app"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/tests/testutil"
	"github.com/google/uuid"
	shortuuid "github.com/lithammer/shortuuid/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestWebhookSubscriptionStatusE2E follows a report of a provider to what it changes: the email it
// names is marked, the address stops receiving marketing emails, and the lists of the contact stay
// as the contact chose them.
//
//   - A hard bounce or a complaint blocks the address whatever list the email was sent for, or
//     with no list at all.
//   - A soft bounce blocks nothing until as many emails as the limit have bounced.
//
// The next marketing email, for a list the reported email was not sent for, shows what the block does.
//
// Requirements: SEND-031, SEND-081.
func TestWebhookSubscriptionStatusE2E(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	suite := testutil.NewIntegrationTestSuite(t, func(cfg *config.Config) testutil.AppInterface {
		return app.NewApp(cfg)
	})
	defer func() { suite.Cleanup() }()
	require.NoError(t, suite.ServerManager.StartBackgroundWorkers(context.Background()))

	client := suite.APIClient
	factory := suite.DataFactory

	user, err := factory.CreateUser()
	require.NoError(t, err)
	workspace, err := factory.CreateWorkspace()
	require.NoError(t, err)
	require.NoError(t, factory.AddUserToWorkspace(user.ID, workspace.ID, "owner"))
	_, err = factory.SetupWorkspaceWithSMTPProvider(workspace.ID)
	require.NoError(t, err)
	require.NoError(t, client.Login(user.Email, "password"))
	client.SetWorkspaceID(workspace.ID)

	integration, err := factory.CreateSESIntegration(workspace.ID)
	require.NoError(t, err)
	webhookURL := fmt.Sprintf("/webhooks/email?provider=ses&workspace_id=%s&integration_id=%s", workspace.ID, integration.ID)
	db, err := factory.GetWorkspaceDB(workspace.ID)
	require.NoError(t, err)
	template, err := factory.CreateTemplate(workspace.ID)
	require.NoError(t, err)
	require.Equal(t, "marketing", template.Category)

	sentFor, err := factory.CreateList(workspace.ID, testutil.WithListName("Sent for"))
	require.NoError(t, err)
	other, err := factory.CreateList(workspace.ID, testutil.WithListName("Other"))
	require.NoError(t, err)
	automationID, eventName := shortuuid.New(), "next_email_"+uuid.New().String()[:8]
	createActiveAutomation(t, client, workspace.ID, automationID, other.ID, eventName, template.ID)

	const hard, complaint = "hard_bounce:provider_webhook", "complaint:provider_webhook"
	type reported struct{ bounced, complained bool }
	for name, tt := range map[string]struct {
		withoutList bool
		reports     []func(messageID, recipientEmail string) string
		blocks      string
		marks       reported
		next        string
	}{
		"Hard Bounce": {
			reports: []func(string, string) string{createSESHardBouncePayload},
			blocks:  hard, marks: reported{bounced: true}, next: "skipped:hard_bounce",
		},
		"Complaint": {
			reports: []func(string, string) string{createSESComplaintPayload},
			blocks:  complaint, marks: reported{complained: true}, next: "skipped:complaint",
		},
		"Soft Bounce": {
			reports: []func(string, string) string{createSESSoftBouncePayload},
			next:    "sent:",
		},
		"Complaint After A Bounce Keeps Both": {
			reports: []func(string, string) string{createSESHardBouncePayload, createSESComplaintPayload},
			blocks:  complaint + "," + hard, marks: reported{bounced: true, complained: true}, next: "skipped:hard_bounce",
		},
		"Hard Bounce Of An Email Without A List": {
			withoutList: true,
			reports:     []func(string, string) string{createSESHardBouncePayload},
			blocks:      hard, marks: reported{bounced: true}, next: "skipped:hard_bounce",
		},
		"Complaint About An Email Without A List": {
			withoutList: true,
			reports:     []func(string, string) string{createSESComplaintPayload},
			blocks:      complaint, marks: reported{complained: true}, next: "skipped:complaint",
		},
	} {
		t.Run(name, func(t *testing.T) {
			email := fmt.Sprintf("webhook-status-%s@example.com", uuid.New().String()[:8])
			_, err := factory.CreateContact(workspace.ID, testutil.WithContactEmail(email))
			require.NoError(t, err)
			for _, list := range []string{sentFor.ID, other.ID} {
				_, err = factory.CreateContactList(workspace.ID,
					testutil.WithContactListEmail(email),
					testutil.WithContactListListID(list),
					testutil.WithContactListStatus(domain.ContactListStatusActive))
				require.NoError(t, err)
			}
			options := []testutil.MessageHistoryOption{
				testutil.WithMessageHistoryContactEmail(email),
				testutil.WithMessageTemplate(template.ID),
			}
			if !tt.withoutList {
				options = append(options, testutil.WithMessageListID(sentFor.ID))
			}
			message, err := factory.CreateMessageHistory(workspace.ID, options...)
			require.NoError(t, err)

			for _, report := range tt.reports {
				before := appliedEvents(t, db)
				postSESNotification(t, client, webhookURL, report(message.ID, email))
				require.Equal(t, before+1, appliedEvents(t, db), "the report is applied")
			}

			updated := fetchMessageByID(t, suite.ServerManager.GetApp(), workspace.ID, message.ID)
			assert.Equal(t, tt.marks, reported{bounced: updated.BouncedAt != nil, complained: updated.ComplainedAt != nil})
			assert.Equal(t, tt.blocks, addressBlocks(t, db, email))
			for _, list := range []string{sentFor.ID, other.ID} {
				assert.Equal(t, "active", subscriptionStatus(t, db, email, list), "the subscription says what the contact chose")
			}

			require.NoError(t, factory.CreateCustomEvent(workspace.ID, email, eventName, map[string]interface{}{}))
			var next string
			require.Eventually(t, func() bool {
				return db.QueryRow(`SELECT status || ':' || COALESCE(cause, '') FROM message_history
					WHERE contact_email = $1 AND automation_id = $2 AND status <> 'pending'`, email, automationID).Scan(&next) == nil
			}, 20*time.Second, 50*time.Millisecond, "the next email should be decided")
			assert.Equal(t, tt.next, next)
		})
	}
}

// Helper functions to create SES webhook payloads

func createSESHardBouncePayload(messageID, recipientEmail string) string {
	payload := map[string]interface{}{
		"Type":      "Notification",
		"MessageId": "test-sns-message-id",
		"TopicArn":  "arn:aws:sns:us-east-1:123456789012:test-topic",
		"Message": map[string]interface{}{
			"eventType": "Bounce",
			"bounce": map[string]interface{}{
				"bounceType":    "Permanent",
				"bounceSubType": "General",
				"bouncedRecipients": []map[string]interface{}{
					{
						"emailAddress":   recipientEmail,
						"status":         "5.1.1",
						"diagnosticCode": "smtp; 550 5.1.1 user unknown",
					},
				},
				"timestamp": time.Now().UTC().Format(time.RFC3339),
			},
			"mail": map[string]interface{}{
				"messageId": "ses-message-id",
				"tags": map[string][]string{
					"notifuse_message_id": {messageID},
				},
			},
		},
	}

	// Convert Message to JSON string as SES does
	messageBytes, _ := json.Marshal(payload["Message"])
	payload["Message"] = string(messageBytes)

	payloadBytes, _ := json.Marshal(payload)
	return string(payloadBytes)
}

func createSESSoftBouncePayload(messageID, recipientEmail string) string {
	payload := map[string]interface{}{
		"Type":      "Notification",
		"MessageId": "test-sns-message-id",
		"TopicArn":  "arn:aws:sns:us-east-1:123456789012:test-topic",
		"Message": map[string]interface{}{
			"eventType": "Bounce",
			"bounce": map[string]interface{}{
				"bounceType":    "Transient",
				"bounceSubType": "MailboxFull",
				"bouncedRecipients": []map[string]interface{}{
					{
						"emailAddress":   recipientEmail,
						"status":         "4.2.2",
						"diagnosticCode": "smtp; 452 4.2.2 mailbox full",
					},
				},
				"timestamp": time.Now().UTC().Format(time.RFC3339),
			},
			"mail": map[string]interface{}{
				"messageId": "ses-message-id",
				"tags": map[string][]string{
					"notifuse_message_id": {messageID},
				},
			},
		},
	}

	// Convert Message to JSON string as SES does
	messageBytes, _ := json.Marshal(payload["Message"])
	payload["Message"] = string(messageBytes)

	payloadBytes, _ := json.Marshal(payload)
	return string(payloadBytes)
}

func createSESComplaintPayload(messageID, recipientEmail string) string {
	payload := map[string]interface{}{
		"Type":      "Notification",
		"MessageId": "test-sns-message-id",
		"TopicArn":  "arn:aws:sns:us-east-1:123456789012:test-topic",
		"Message": map[string]interface{}{
			"eventType": "Complaint",
			"complaint": map[string]interface{}{
				"complainedRecipients": []map[string]interface{}{
					{
						"emailAddress": recipientEmail,
					},
				},
				"timestamp":             time.Now().UTC().Format(time.RFC3339),
				"feedbackId":            "test-feedback-id",
				"complaintFeedbackType": "abuse",
			},
			"mail": map[string]interface{}{
				"messageId": "ses-message-id",
				"tags": map[string][]string{
					"notifuse_message_id": {messageID},
				},
			},
		},
	}

	// Convert Message to JSON string as SES does
	messageBytes, _ := json.Marshal(payload["Message"])
	payload["Message"] = string(messageBytes)

	payloadBytes, _ := json.Marshal(payload)
	return string(payloadBytes)
}
