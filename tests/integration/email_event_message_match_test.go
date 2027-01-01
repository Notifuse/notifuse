package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/app"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/tests/testutil"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestEmailEventMessageMatch posts provider events to /webhooks/email. An event changes
// nothing unless it names an email of the workspace sent to the address the event reports.
//
// Requirements: SEND-025, SEND-028.
func TestEmailEventMessageMatch(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	suite := testutil.NewIntegrationTestSuite(t, func(cfg *config.Config) testutil.AppInterface {
		return app.NewApp(cfg)
	})
	defer func() { suite.Cleanup() }()

	client := suite.APIClient
	factory := suite.DataFactory
	bg := context.Background()

	user, err := factory.CreateUser()
	require.NoError(t, err)
	workspace, err := factory.CreateWorkspace()
	require.NoError(t, err)
	require.NoError(t, factory.AddUserToWorkspace(user.ID, workspace.ID, "owner"))
	require.NoError(t, client.Login(user.Email, "password"))
	client.SetWorkspaceID(workspace.ID)

	ses, err := factory.CreateSESIntegration(workspace.ID)
	require.NoError(t, err)
	sesURL := fmt.Sprintf("/webhooks/email?provider=ses&workspace_id=%s&integration_id=%s", workspace.ID, ses.ID)
	sparkPost, err := factory.CreateIntegration(workspace.ID,
		testutil.WithIntegrationName("Test SparkPost Integration"),
		testutil.WithIntegrationEmailProvider(domain.EmailProvider{
			Kind:      domain.EmailProviderKindSparkPost,
			Senders:   []domain.EmailSender{domain.NewEmailSender("test@example.com", "Test Sender")},
			SparkPost: &domain.SparkPostSettings{APIKey: "test-api-key", Endpoint: "https://api.sparkpost.com"},
		}))
	require.NoError(t, err)
	sparkPostURL := fmt.Sprintf("/webhooks/email?provider=sparkpost&workspace_id=%s&integration_id=%s", workspace.ID, sparkPost.ID)

	db, err := factory.GetWorkspaceDB(workspace.ID)
	require.NoError(t, err)
	template, err := factory.CreateTemplate(workspace.ID)
	require.NoError(t, err)
	list, err := factory.CreateList(workspace.ID)
	require.NoError(t, err)

	// newContact creates a contact, active on the list
	newContact := func(t *testing.T, prefix string) string {
		t.Helper()
		email := fmt.Sprintf("%s-%s@example.com", prefix, uuid.New().String()[:8])
		_, err := factory.CreateContact(workspace.ID, testutil.WithContactEmail(email))
		require.NoError(t, err)
		_, err = factory.CreateContactList(workspace.ID,
			testutil.WithContactListEmail(email),
			testutil.WithContactListListID(list.ID),
			testutil.WithContactListStatus(domain.ContactListStatusActive))
		require.NoError(t, err)
		return email
	}
	// sendTo records an email sent to the address, not delivered yet
	sendTo := func(t *testing.T, email string) string {
		t.Helper()
		message, err := factory.CreateMessageHistory(workspace.ID,
			testutil.WithMessageHistoryContactEmail(email),
			testutil.WithMessageTemplate(template.ID))
		require.NoError(t, err)
		return message.ID
	}
	const hard, soft, complaint = "hard_bounce:provider_webhook", "soft_bounce:soft_bounce_threshold", "complaint:provider_webhook"
	// blocksOf names what stops the emails to a contact, who stays subscribed whatever is reported
	blocksOf := func(t *testing.T, email string) string {
		t.Helper()
		require.Equal(t, "active", subscriptionStatus(t, db, email, list.ID), "a report does not change the subscription")
		return addressBlocks(t, db, email)
	}
	type marks struct{ delivered, bounced, complained bool }
	marksOf := func(t *testing.T, messageID string) marks {
		t.Helper()
		var m marks
		require.NoError(t, db.QueryRowContext(bg,
			`SELECT delivered_at IS NOT NULL, bounced_at IS NOT NULL, complained_at IS NOT NULL FROM message_history WHERE id = $1`,
			messageID).Scan(&m.delivered, &m.bounced, &m.complained))
		return m
	}
	// post sends the report, which the webhook accepts whatever it names, and returns how many of
	// its events were applied. One that is not leaves nothing to tell on a timeline or a webhook.
	post := func(t *testing.T, url, body string) int {
		t.Helper()
		effects := func() (n int) {
			require.NoError(t, db.QueryRowContext(bg, `SELECT COUNT(*) FROM outbox`).Scan(&n))
			return n
		}
		events, told := appliedEvents(t, db), effects()
		postSESNotification(t, client, url, body)
		applied := appliedEvents(t, db) - events
		if applied == 0 {
			assert.Equal(t, told, effects(), "an event that is not applied is told to nobody")
		}
		return applied
	}
	hardBounce := func(messageID, email string) string {
		return sesBouncePayload(messageID, email, "Permanent", "General", "smtp; 550 5.1.1 user unknown")
	}
	softBounce := func(messageID, email string) string {
		return sesBouncePayload(messageID, email, "Transient", "MailboxFull", "smtp; 452 4.2.2 mailbox full")
	}

	t.Run("a hard bounce for an address no email was sent to: nothing is changed", func(t *testing.T) {
		email := newContact(t, "no-email")

		assert.Zero(t, post(t, sesURL, hardBounce(uuid.New().String(), email)))

		assert.Empty(t, blocksOf(t, email))
	})

	t.Run("a hard bounce naming another contact's email: neither address is blocked, the email is not marked", func(t *testing.T) {
		recipient := newContact(t, "recipient")
		other := newContact(t, "other")
		messageID := sendTo(t, recipient)

		assert.Zero(t, post(t, sesURL, hardBounce(messageID, other)))

		assert.Empty(t, blocksOf(t, recipient))
		assert.Empty(t, blocksOf(t, other))
		assert.Equal(t, marks{}, marksOf(t, messageID))
	})

	t.Run("a hard bounce naming an erased contact's email, for the redacted address: nothing is changed", func(t *testing.T) {
		// An erasure keeps the contact's emails with the address redacted
		messageID := sendTo(t, "DELETED_EMAIL")

		assert.Zero(t, post(t, sesURL, hardBounce(messageID, "DELETED_EMAIL")))

		assert.Equal(t, marks{}, marksOf(t, messageID))
		assert.Empty(t, addressBlocks(t, db, "DELETED_EMAIL"))
	})

	t.Run("a hard bounce naming the contact's email, the address in capitals: the contact's address is blocked", func(t *testing.T) {
		email := newContact(t, "recipient")
		messageID := sendTo(t, email)

		assert.Equal(t, 1, post(t, sesURL, hardBounce(messageID, strings.ToUpper(email))))

		assert.Equal(t, hard, blocksOf(t, email))
		assert.Equal(t, marks{bounced: true}, marksOf(t, messageID))
	})

	t.Run("an SES bounce listing an address the email does not name before the contact: only the contact's address is blocked", func(t *testing.T) {
		email := newContact(t, "recipient")
		unknown := newContact(t, "unknown")
		messageID := sendTo(t, email)

		assert.Equal(t, 1, post(t, sesURL, sesBounceOf(messageID, "Permanent", "General", "smtp; 550 5.1.1 user unknown", time.Now(), nil, unknown, email)))

		assert.Equal(t, hard, blocksOf(t, email))
		assert.Empty(t, blocksOf(t, unknown))
		assert.Equal(t, marks{bounced: true}, marksOf(t, messageID))
	})

	t.Run("an SES bounce reporting the address the contact's email was forwarded to: nothing is changed", func(t *testing.T) {
		email := newContact(t, "forwarding")
		messageID := sendTo(t, email)
		forwarded := "forwarded-" + uuid.New().String()[:8] + "@elsewhere.example"

		assert.Zero(t, post(t, sesURL, sesBounceOf(messageID, "Permanent", "General", "smtp; 550 5.1.1 user unknown", time.Now(),
			[]string{email}, forwarded)))

		assert.Empty(t, blocksOf(t, email))
		assert.Empty(t, addressBlocks(t, db, forwarded))
		assert.Equal(t, marks{}, marksOf(t, messageID))
	})

	t.Run("an SES bounce giving the contact's international domain in Punycode, as SES is sent it: the contact's address is blocked", func(t *testing.T) {
		local := "idn-" + uuid.New().String()[:8]
		email := local + "@münchen.de"
		_, err := factory.CreateContact(workspace.ID, testutil.WithContactEmail(email))
		require.NoError(t, err)
		_, err = factory.CreateContactList(workspace.ID,
			testutil.WithContactListEmail(email),
			testutil.WithContactListListID(list.ID),
			testutil.WithContactListStatus(domain.ContactListStatusActive))
		require.NoError(t, err)
		messageID := sendTo(t, email)

		assert.Equal(t, 1, post(t, sesURL, hardBounce(messageID, local+"@xn--mnchen-3ya.de")))

		assert.Equal(t, hard, blocksOf(t, email))
		assert.Equal(t, marks{bounced: true}, marksOf(t, messageID))
	})

	t.Run("soft bounces for an address no email was sent to never reach the threshold", func(t *testing.T) {
		email := newContact(t, "soft-no-email")

		for i := 0; i < softBounceLimit+1; i++ {
			assert.Zero(t, post(t, sesURL, softBounce(uuid.New().String(), email)))
		}

		assert.Empty(t, blocksOf(t, email))
		assert.Zero(t, countedSoftBounces(t, db, email))
	})

	t.Run("soft bounces naming the emails of another address never reach the threshold", func(t *testing.T) {
		email, recipient := newContact(t, "soft-other"), newContact(t, "soft-recipient")

		for i := 0; i < softBounceLimit+1; i++ {
			assert.Zero(t, post(t, sesURL, softBounce(sendTo(t, recipient), email)))
		}

		for _, address := range []string{email, recipient} {
			assert.Empty(t, blocksOf(t, address))
			assert.Zero(t, countedSoftBounces(t, db, address))
		}
	})

	t.Run("soft bounces naming emails sent to the address reach the threshold", func(t *testing.T) {
		email := newContact(t, "soft-sent")

		for i := 0; i < softBounceLimit; i++ {
			require.Empty(t, blocksOf(t, email))
			assert.Equal(t, 1, post(t, sesURL, softBounce(sendTo(t, email), email)))
		}

		assert.Equal(t, soft, blocksOf(t, email))
	})

	t.Run("a complaint naming the email of another address: the email is not marked, neither address is blocked", func(t *testing.T) {
		recipient, other := newContact(t, "complaint-recipient"), newContact(t, "complaint-other")
		messageID := sendTo(t, recipient)

		assert.Zero(t, post(t, sesURL, sesComplaintPayload(messageID, other)))

		assert.Equal(t, marks{}, marksOf(t, messageID))
		assert.Empty(t, blocksOf(t, recipient))
		assert.Empty(t, blocksOf(t, other))
	})

	t.Run("a complaint naming the contact's email: the email is marked, the contact's address is blocked", func(t *testing.T) {
		recipient := newContact(t, "complaint")
		messageID := sendTo(t, recipient)

		assert.Equal(t, 1, post(t, sesURL, sesComplaintPayload(messageID, recipient)))

		assert.Equal(t, marks{complained: true}, marksOf(t, messageID))
		assert.Equal(t, complaint, blocksOf(t, recipient))
	})

	t.Run("a delivery naming the email of another address: the email is not marked delivered", func(t *testing.T) {
		recipient := newContact(t, "delivery-recipient")
		messageID := sendTo(t, recipient)

		assert.Zero(t, post(t, sesURL, sesDeliveryPayload(messageID, "someone-else@example.com")))

		assert.Equal(t, marks{}, marksOf(t, messageID))
	})

	t.Run("a delivery naming the contact's email: the email is marked delivered", func(t *testing.T) {
		recipient := newContact(t, "delivered")
		messageID := sendTo(t, recipient)

		assert.Equal(t, 1, post(t, sesURL, sesDeliveryPayload(messageID, recipient)))

		assert.Equal(t, marks{delivered: true}, marksOf(t, messageID))
	})

	t.Run("a SparkPost batch: only the bounces of an email sent to their address are applied", func(t *testing.T) {
		recipient := newContact(t, "sparkpost-recipient")
		// SparkPost reports the address in lowercase. Contacts created before addresses
		// were lowercased can hold capitals.
		// Written in SQL: every path of this version stores the address lowercased.
		mixedCase := "Mixed-" + recipient
		var mixedID string
		require.NoError(t, db.QueryRowContext(bg,
			`INSERT INTO contacts (id, email, created_at, updated_at) VALUES (gen_random_uuid(), $1, NOW(), NOW()) RETURNING id::text`,
			mixedCase).Scan(&mixedID))
		var held string
		require.NoError(t, db.QueryRowContext(bg, `SELECT email FROM contacts WHERE lower(email) = lower($1)`, mixedCase).Scan(&held))
		require.Equal(t, mixedCase, held, "the contact keeps its capitals")
		_, err := db.ExecContext(bg, `INSERT INTO contact_lists (contact_id, list_id, status) VALUES ($1::uuid, $2, $3)`,
			mixedID, list.ID, domain.ContactListStatusActive)
		require.NoError(t, err)
		victim := newContact(t, "sparkpost-victim")
		messageID := sendTo(t, recipient)
		mixedCaseMessageID := sendTo(t, mixedCase)

		assert.Equal(t, 2, post(t, sparkPostURL, sparkPostBatch(
			sparkPostBounce(messageID, recipient),
			sparkPostBounce(mixedCaseMessageID, strings.ToLower(mixedCase)),
			sparkPostBounce(uuid.New().String(), victim),
		)))

		assert.Equal(t, hard, blocksOf(t, recipient))
		assert.Equal(t, hard, blocksOf(t, mixedCase), "the bounce reaches the contact whose address has capitals")
		assert.Empty(t, blocksOf(t, victim))
		assert.Equal(t, marks{bounced: true}, marksOf(t, messageID))
		assert.Equal(t, marks{bounced: true}, marksOf(t, mixedCaseMessageID))
	})

	t.Run("a SparkPost bounce of an email sent in sandbox mode, to the address with the sink domain: the contact's address is blocked", func(t *testing.T) {
		recipient := newContact(t, "sparkpost-sandbox")
		messageID := sendTo(t, recipient)

		assert.Equal(t, 1, post(t, sparkPostURL, sparkPostBatch(sparkPostBounce(messageID, recipient+".sink.sparkpostmail.com"))))

		assert.Equal(t, hard, blocksOf(t, recipient))
		assert.Equal(t, marks{bounced: true}, marksOf(t, messageID))
	})
}

// sesDeliveryPayload builds an SNS-wrapped SES delivery notification naming the Notifuse
// message in its tag.
func sesDeliveryPayload(notifuseMessageID, recipientEmail string) string {
	return sesDeliveryPayloadAt(notifuseMessageID, recipientEmail, time.Now())
}

// sesDeliveryPayloadAt is sesDeliveryPayload dated at.
func sesDeliveryPayloadAt(notifuseMessageID, recipientEmail string, at time.Time) string {
	deliveredAt := at.UTC().Format(time.RFC3339)
	message := map[string]interface{}{
		"eventType": "Delivery",
		"delivery": map[string]interface{}{
			"timestamp":  deliveredAt,
			"recipients": []string{recipientEmail},
		},
		"mail": map[string]interface{}{
			"timestamp": deliveredAt,
			"messageId": "ses-" + uuid.New().String(),
			"tags":      map[string][]string{"notifuse_message_id": {notifuseMessageID}},
		},
	}
	messageBytes, _ := json.Marshal(message)
	envelope := map[string]interface{}{
		"Type":      "Notification",
		"MessageId": "sns-" + uuid.New().String(),
		"TopicArn":  "arn:aws:sns:us-east-1:123456789012:test-topic",
		"Message":   string(messageBytes),
	}
	envelopeBytes, _ := json.Marshal(envelope)
	return string(envelopeBytes)
}

// sparkPostBounce builds a SparkPost hard bounce (class 10) event, the Notifuse id in
// rcpt_meta where SparkPost copies the transmission's metadata.
func sparkPostBounce(notifuseMessageID, recipientEmail string) map[string]interface{} {
	return map[string]interface{}{
		"msys": map[string]interface{}{
			"message_event": map[string]interface{}{
				"type":         "bounce",
				"message_id":   "sp-" + uuid.New().String(),
				"timestamp":    fmt.Sprintf("%d", time.Now().Unix()),
				"rcpt_to":      recipientEmail,
				"rcpt_meta":    map[string]interface{}{"notifuse_message_id": notifuseMessageID},
				"bounce_class": "10",
				"reason":       "550 5.1.1 user unknown",
			},
		},
	}
}

func sparkPostBatch(events ...map[string]interface{}) string {
	body, _ := json.Marshal(events)
	return string(body)
}
