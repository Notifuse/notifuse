package integration

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/app"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/tests/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// softBounceLimit is the number of emails that must bounce, with no delivery in between, before
// the address stops receiving marketing emails.
const softBounceLimit = 5

// TestSESBounceHandling exercises the consecutive-soft-bounce threshold and the 4.4.7
// retry-exhaustion path. Each subtest creates an isolated contact + list so they can run
// independently. Every bounce names an email sent to the contact: the others change nothing.
// A bounce blocks the address, and leaves the contact subscribed.
//
// Requirements: SEND-029, SEND-031, SEND-088.
func TestSESBounceHandling(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	suite := testutil.NewIntegrationTestSuite(t, func(cfg *config.Config) testutil.AppInterface {
		return app.NewApp(cfg)
	})
	defer func() { suite.Cleanup() }()

	client := suite.APIClient
	factory := suite.DataFactory

	user, err := factory.CreateUser()
	require.NoError(t, err)
	workspace, err := factory.CreateWorkspace()
	require.NoError(t, err)
	require.NoError(t, factory.AddUserToWorkspace(user.ID, workspace.ID, "owner"))
	require.NoError(t, client.Login(user.Email, "password"))
	client.SetWorkspaceID(workspace.ID)

	integration, err := factory.CreateSESIntegration(workspace.ID)
	require.NoError(t, err)
	webhookURL := fmt.Sprintf("/webhooks/email?provider=ses&workspace_id=%s&integration_id=%s", workspace.ID, integration.ID)

	db, err := factory.GetWorkspaceDB(workspace.ID)
	require.NoError(t, err)

	t.Run("SoftBounceThresholdEscalation", func(t *testing.T) {
		testSESSoftBounceThresholdEscalation(t, client, factory, db, workspace.ID, webhookURL)
	})

	t.Run("MessageExpired_447_ImmediateHard", func(t *testing.T) {
		testSES447MessageExpiredImmediateHard(t, client, factory, db, workspace.ID, webhookURL)
	})

	t.Run("SoftBouncesAfterDeliveryReset", func(t *testing.T) {
		testSESSoftBouncesAfterDelivery(t, client, factory, db, workspace.ID, webhookURL)
	})

	t.Run("MessageTooLargeIgnored", func(t *testing.T) {
		testSESMessageTooLargeIgnored(t, client, factory, db, workspace.ID, webhookURL)
	})
}

// testSESSoftBounceThresholdEscalation verifies that the address is blocked by the consecutive SES
// Transient/MailboxFull bounce that reaches the limit, and by none before it.
func testSESSoftBounceThresholdEscalation(t *testing.T, client *testutil.APIClient, factory *testutil.TestDataFactory, db *sql.DB, workspaceID, webhookURL string) {
	list, err := factory.CreateList(workspaceID)
	require.NoError(t, err)
	template, err := factory.CreateTemplate(workspaceID)
	require.NoError(t, err)

	email := fmt.Sprintf("threshold-%d@example.com", time.Now().UnixNano())
	contact, err := factory.CreateContact(workspaceID, testutil.WithContactEmail(email))
	require.NoError(t, err)

	_, err = factory.CreateContactList(workspaceID,
		testutil.WithContactListEmail(contact.Email),
		testutil.WithContactListListID(list.ID),
		testutil.WithContactListStatus(domain.ContactListStatusActive))
	require.NoError(t, err)

	// The bounces under the limit must each leave the address open.
	for i := 1; i < softBounceLimit; i++ {
		postSESBounce(t, client, webhookURL, sesBouncePayload(sentEmailID(t, factory, workspaceID, template.ID, contact.Email), contact.Email, "Transient", "MailboxFull", "smtp; 452 4.2.2 mailbox full"))
		assert.Emptyf(t, addressBlocks(t, db, contact.Email), "the address should still be open after bounce #%d (limit=%d)", i, softBounceLimit)
	}

	// The one that reaches the limit must block it.
	postSESBounce(t, client, webhookURL, sesBouncePayload(sentEmailID(t, factory, workspaceID, template.ID, contact.Email), contact.Email, "Transient", "MailboxFull", "smtp; 452 4.2.2 mailbox full"))
	assert.Equal(t, "soft_bounce:soft_bounce_threshold", addressBlocks(t, db, contact.Email), "the soft bounce that reaches the limit of %d must block the address", softBounceLimit)
	assert.Equal(t, "active", subscriptionStatus(t, db, contact.Email, list.ID), "the subscription says what the contact chose")
}

// testSES447MessageExpiredImmediateHard verifies the diagnostic-based
// promotion path: a single Transient/General with the `4.4.7 Message expired`
// diagnostic suppresses the recipient on the first event, with no waiting for
// repeated bounces.
func testSES447MessageExpiredImmediateHard(t *testing.T, client *testutil.APIClient, factory *testutil.TestDataFactory, db *sql.DB, workspaceID, webhookURL string) {
	list, err := factory.CreateList(workspaceID)
	require.NoError(t, err)
	template, err := factory.CreateTemplate(workspaceID)
	require.NoError(t, err)

	email := fmt.Sprintf("447-%d@example.com", time.Now().UnixNano())
	contact, err := factory.CreateContact(workspaceID, testutil.WithContactEmail(email))
	require.NoError(t, err)

	_, err = factory.CreateContactList(workspaceID,
		testutil.WithContactListEmail(contact.Email),
		testutil.WithContactListListID(list.ID),
		testutil.WithContactListStatus(domain.ContactListStatusActive))
	require.NoError(t, err)

	// The exact diagnostic from the original issue.
	diagnostic := "smtp; 550 4.4.7 Message expired: unable to deliver in 840 minutes. <421 4.4.1 Failed to establish connection>"
	postSESBounce(t, client, webhookURL, sesBouncePayload(sentEmailID(t, factory, workspaceID, template.ID, contact.Email), contact.Email, "Transient", "General", diagnostic))

	assert.Equal(t, "hard_bounce:provider_webhook", addressBlocks(t, db, contact.Email), "4.4.7 Message expired must block the address at once, not wait for the threshold")
	assert.Equal(t, "active", subscriptionStatus(t, db, contact.Email, list.ID), "the subscription says what the contact chose")
}

// testSESSoftBouncesAfterDelivery verifies the count window reset: soft bounces
// just under the limit, a successful delivery, then as many soft bounces should
// NOT block the address, because the delivery resets the counter, and one more does.
// Payload timestamps have second precision, so each step is dated apart rather
// than in the order the requests happen to land.
func testSESSoftBouncesAfterDelivery(t *testing.T, client *testutil.APIClient, factory *testutil.TestDataFactory, db *sql.DB, workspaceID, webhookURL string) {
	list, err := factory.CreateList(workspaceID)
	require.NoError(t, err)
	template, err := factory.CreateTemplate(workspaceID)
	require.NoError(t, err)

	email := fmt.Sprintf("reset-%d@example.com", time.Now().UnixNano())
	contact, err := factory.CreateContact(workspaceID, testutil.WithContactEmail(email))
	require.NoError(t, err)

	_, err = factory.CreateContactList(workspaceID,
		testutil.WithContactListEmail(contact.Email),
		testutil.WithContactListListID(list.ID),
		testutil.WithContactListStatus(domain.ContactListStatusActive))
	require.NoError(t, err)

	beforeDelivery := time.Now().UTC().Add(-2 * time.Hour)
	deliveredAt := time.Now().UTC().Add(-1 * time.Hour)

	// First batch, just under the limit.
	for i := 1; i < softBounceLimit; i++ {
		postSESBounce(t, client, webhookURL, sesBouncePayloadAt(sentEmailID(t, factory, workspaceID, template.ID, contact.Email), contact.Email, "Transient", "MailboxFull", "smtp; 452 mailbox full", beforeDelivery))
	}

	// The provider reports a delivery, which resets the count.
	postSESNotification(t, client, webhookURL, sesDeliveryPayloadAt(sentEmailID(t, factory, workspaceID, template.ID, contact.Email), contact.Email, deliveredAt))

	// Second batch. The count starts again at the delivery, so it is still under the limit.
	for i := 1; i < softBounceLimit; i++ {
		postSESBounce(t, client, webhookURL, sesBouncePayload(sentEmailID(t, factory, workspaceID, template.ID, contact.Email), contact.Email, "Transient", "MailboxFull", "smtp; 452 mailbox full"))
	}

	assert.Empty(t, addressBlocks(t, db, contact.Email), "delivery between two batches of soft bounces must reset the consecutive-bounce counter")

	// One more reaches the limit: the counter still counts.
	postSESBounce(t, client, webhookURL, sesBouncePayload(sentEmailID(t, factory, workspaceID, template.ID, contact.Email), contact.Email, "Transient", "MailboxFull", "smtp; 452 mailbox full"))
	assert.Equal(t, "soft_bounce:soft_bounce_threshold", addressBlocks(t, db, contact.Email), "the soft bounce that reaches the limit of %d after the delivery must block the address", softBounceLimit)
}

// testSESMessageTooLargeIgnored verifies that MessageTooLarge bounces never
// count toward the threshold no matter how many arrive — they're a problem
// with the message, not the recipient.
func testSESMessageTooLargeIgnored(t *testing.T, client *testutil.APIClient, factory *testutil.TestDataFactory, db *sql.DB, workspaceID, webhookURL string) {
	list, err := factory.CreateList(workspaceID)
	require.NoError(t, err)
	template, err := factory.CreateTemplate(workspaceID)
	require.NoError(t, err)

	email := fmt.Sprintf("toolarge-%d@example.com", time.Now().UnixNano())
	contact, err := factory.CreateContact(workspaceID, testutil.WithContactEmail(email))
	require.NoError(t, err)

	_, err = factory.CreateContactList(workspaceID,
		testutil.WithContactListEmail(contact.Email),
		testutil.WithContactListListID(list.ID),
		testutil.WithContactListStatus(domain.ContactListStatusActive))
	require.NoError(t, err)

	// Twice as many MessageTooLarge events as the limit.
	for i := 1; i <= 2*softBounceLimit; i++ {
		postSESBounce(t, client, webhookURL, sesBouncePayload(sentEmailID(t, factory, workspaceID, template.ID, contact.Email), contact.Email, "Transient", "MessageTooLarge", "552 5.3.4 message too big"))
	}

	assert.Empty(t, addressBlocks(t, db, contact.Email), "MessageTooLarge is a message-level rejection and must not block the recipient")
	assert.Zero(t, countedSoftBounces(t, db, contact.Email), "nor count toward the recipient's soft bounces")
}

// addressBlocks names what stops the emails to an address and what reported it, as
// "cause:origin", empty when the address is open.
func addressBlocks(t *testing.T, db *sql.DB, email string) string {
	t.Helper()
	var blocks string
	require.NoError(t, db.QueryRow(`SELECT COALESCE(string_agg(cause || ':' || origin, ',' ORDER BY cause), '')
		FROM suppressions WHERE address_hash = contact_opt_out_hash($1) AND active`, email).Scan(&blocks))
	return blocks
}

// countedSoftBounces counts the emails that bounced softly at an address since its last delivery.
func countedSoftBounces(t *testing.T, db *sql.DB, email string) int {
	t.Helper()
	var n int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM soft_bounces WHERE address_hash = contact_opt_out_hash($1)`, email).Scan(&n))
	return n
}

// appliedEvents counts the provider events the workspace has applied. An event delivered twice
// is one event, and one that names no email of the workspace is none.
func appliedEvents(t *testing.T, db *sql.DB) int {
	t.Helper()
	var n int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM provider_events`).Scan(&n))
	return n
}

// subscriptionStatus is the status of the contact who holds the address on the list, empty when
// there is no row.
func subscriptionStatus(t *testing.T, db *sql.DB, email, listID string) string {
	t.Helper()
	var status string
	require.NoError(t, db.QueryRow(`SELECT COALESCE((SELECT cl.status FROM contact_lists cl JOIN contacts c ON c.id = cl.contact_id
		WHERE c.email = $1 AND cl.list_id = $2), '')`, email, listID).Scan(&status))
	return status
}

// waitForEffects waits until the workers have written everything that was left to write after the
// emails and their events: the timeline, the webhooks, the end of the journeys.
func waitForEffects(t *testing.T, db *sql.DB) {
	t.Helper()
	require.Eventually(t, func() bool {
		var left int
		return db.QueryRow(`SELECT count(*) FROM outbox WHERE done_at IS NULL`).Scan(&left) == nil && left == 0
	}, 30*time.Second, 50*time.Millisecond, "the effects should all be written")
}

// sentEmailID records an email sent to the address and returns its id, for a
// bounce to name.
func sentEmailID(t *testing.T, factory *testutil.TestDataFactory, workspaceID, templateID, email string) string {
	t.Helper()
	message, err := factory.CreateMessageHistory(workspaceID,
		testutil.WithMessageHistoryContactEmail(email),
		testutil.WithMessageTemplate(templateID))
	require.NoError(t, err)
	return message.ID
}

// postSESBounce POSTs an SES SNS bounce payload to the webhook endpoint and
// asserts a 200 OK.
func postSESBounce(t *testing.T, client *testutil.APIClient, webhookURL, payload string) {
	t.Helper()
	resp, err := client.PostRaw(webhookURL, payload)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusOK, resp.StatusCode, "webhook POST must return 200")
}

// sesBouncePayload builds an SNS-wrapped SES bounce notification with the
// given bounceType, subtype, and diagnostic. Mirrors the format produced by
// AWS SNS for SES bounce events.
func sesBouncePayload(messageID, recipientEmail, bounceType, subtype, diagnostic string) string {
	return sesBouncePayloadAt(messageID, recipientEmail, bounceType, subtype, diagnostic, time.Now())
}

// sesBouncePayloadAt is sesBouncePayload dated at.
func sesBouncePayloadAt(messageID, recipientEmail, bounceType, subtype, diagnostic string, at time.Time) string {
	return sesBounceOf(messageID, bounceType, subtype, diagnostic, at, nil, recipientEmail)
}

// sesBounceOf builds an SNS-wrapped SES bounce notification listing these bounced
// recipients, with the addresses the email was sent to as its destination when given.
func sesBounceOf(messageID, bounceType, subtype, diagnostic string, at time.Time, destination []string, recipientEmails ...string) string {
	recipients := make([]map[string]interface{}, 0, len(recipientEmails))
	for _, email := range recipientEmails {
		recipients = append(recipients, map[string]interface{}{"emailAddress": email, "diagnosticCode": diagnostic})
	}
	mail := map[string]interface{}{
		"messageId": "ses-" + messageID,
		"tags":      map[string][]string{"notifuse_message_id": {messageID}},
	}
	if destination != nil {
		mail["destination"] = destination
	}
	message := map[string]interface{}{
		"eventType": "Bounce",
		"bounce": map[string]interface{}{
			"bounceType":        bounceType,
			"bounceSubType":     subtype,
			"bouncedRecipients": recipients,
			"timestamp":         at.UTC().Format(time.RFC3339),
		},
		"mail": mail,
	}
	messageBytes, _ := json.Marshal(message)

	envelope := map[string]interface{}{
		"Type":      "Notification",
		"MessageId": "sns-" + messageID,
		"TopicArn":  "arn:aws:sns:us-east-1:123456789012:test-topic",
		"Message":   string(messageBytes),
	}
	envelopeBytes, _ := json.Marshal(envelope)
	return string(envelopeBytes)
}
