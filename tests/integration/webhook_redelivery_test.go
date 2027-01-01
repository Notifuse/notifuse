package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"net/http"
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

// TestWebhookRedelivery: a provider that gets no answer, or a server error, posts the same
// events to /webhooks/email again. The redelivery applies nothing twice, so a soft bounce
// counts once toward the threshold, and changes nothing that was decided since the first
// delivery, such as a block lifted or a contact subscribed again.
//
// Requirements: SEND-029, SEND-030, SEND-086.
func TestWebhookRedelivery(t *testing.T) {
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

	workspace, err := factory.CreateWorkspace()
	require.NoError(t, err)
	db, err := factory.GetWorkspaceDB(workspace.ID)
	require.NoError(t, err)
	template, err := factory.CreateTemplate(workspace.ID)
	require.NoError(t, err)
	list, err := factory.CreateList(workspace.ID)
	require.NoError(t, err)
	sending := repository.NewSendingRepository(suite.ServerManager.GetApp().GetWorkspaceRepository())
	require.NoError(t, suite.ServerManager.StartBackgroundWorkers(bg))

	sender := []domain.EmailSender{domain.NewEmailSender("test@example.com", "Test Sender")}
	webhookURL := func(t *testing.T, provider domain.EmailProvider) string {
		t.Helper()
		integration, err := factory.CreateIntegration(workspace.ID,
			testutil.WithIntegrationName("Redelivery "+string(provider.Kind)),
			testutil.WithIntegrationEmailProvider(provider))
		require.NoError(t, err)
		return fmt.Sprintf("/webhooks/email?provider=%s&workspace_id=%s&integration_id=%s", provider.Kind, workspace.ID, integration.ID)
	}
	ses, err := factory.CreateSESIntegration(workspace.ID)
	require.NoError(t, err)
	sesURL := fmt.Sprintf("/webhooks/email?provider=ses&workspace_id=%s&integration_id=%s", workspace.ID, ses.ID)

	newContact := func(t *testing.T) string {
		t.Helper()
		email := fmt.Sprintf("redelivery-%s@example.com", uuid.New().String()[:8])
		_, err := factory.CreateContact(workspace.ID, testutil.WithContactEmail(email))
		require.NoError(t, err)
		_, err = factory.CreateContactList(workspace.ID,
			testutil.WithContactListEmail(email),
			testutil.WithContactListListID(list.ID),
			testutil.WithContactListStatus(domain.ContactListStatusActive))
		require.NoError(t, err)
		return email
	}
	post := func(t *testing.T, url, body string) {
		t.Helper()
		resp, err := client.PostRaw(url, body)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		require.Equal(t, http.StatusOK, resp.StatusCode, "webhook POST must return 200")
	}
	// postTwice sends the same delivery twice, and checks that its event was applied once
	postTwice := func(t *testing.T, url, body string) {
		t.Helper()
		before := appliedEvents(t, db)
		post(t, url, body)
		require.Equal(t, before+1, appliedEvents(t, db), "the event is applied")
		post(t, url, body)
		require.Equal(t, before+1, appliedEvents(t, db), "and only once")
	}
	timelineEventsOf := func(t *testing.T, messageID, kind string) int {
		t.Helper()
		var n int
		require.NoError(t, db.QueryRowContext(bg,
			`SELECT COUNT(*) FROM contact_timeline WHERE entity_id = $1 AND kind = $2`, messageID, kind).Scan(&n))
		return n
	}
	statusOf := func(t *testing.T, email string) string {
		t.Helper()
		return subscriptionStatus(t, db, email, list.ID)
	}
	const hard, soft = "hard_bounce:provider_webhook", "soft_bounce:soft_bounce_threshold"
	lift := func(t *testing.T, email string, cause domain.SuppressionCause) {
		t.Helper()
		lifted, err := sending.LiftSuppression(bg, workspace.ID, email, cause, "owner")
		require.NoError(t, err)
		require.True(t, lifted)
		require.Empty(t, addressBlocks(t, db, email))
	}
	at := time.Now().UTC().Truncate(time.Second)

	// Each provider's soft bounce of the email; eventID sets what identifies the event for
	// the provider: its event ID, or its message ID for Mailjet (SMTP has none of its own)
	providers := []struct {
		name       string
		url        string
		softBounce func(messageID, email, eventID string) string
	}{
		{"SES", sesURL, func(messageID, email, eventID string) string {
			return sesSoftBounceWithSNSID(messageID, email, "sns-"+eventID, at)
		}},
		{"Postmark", webhookURL(t, domain.EmailProvider{Kind: domain.EmailProviderKindPostmark, Senders: sender,
			Postmark: &domain.PostmarkSettings{ServerToken: "test-token"}}),
			func(messageID, email, eventID string) string {
				return postmarkBouncePayload(messageID, email, "SoftBounce", numericID(eventID), at)
			}},
		{"Mailgun", webhookURL(t, domain.EmailProvider{Kind: domain.EmailProviderKindMailgun, Senders: sender,
			Mailgun: &domain.MailgunSettings{APIKey: "test-key", Domain: "example.com"}}),
			func(messageID, email, eventID string) string {
				return fmt.Sprintf(`{"event-data":{"event":"failed","id":%q,"severity":"temporary","timestamp":%d,"recipient":%q,"reason":"greylisted","message":{"headers":{"message-id":"mg-%s"}},"user-variables":{"notifuse_message_id":%q}}}`,
					eventID, at.Unix(), email, messageID, messageID)
			}},
		{"SparkPost", webhookURL(t, domain.EmailProvider{Kind: domain.EmailProviderKindSparkPost, Senders: sender,
			SparkPost: &domain.SparkPostSettings{APIKey: "test-api-key", Endpoint: "https://api.sparkpost.com"}}),
			func(messageID, email, eventID string) string {
				return fmt.Sprintf(`[{"msys":{"message_event":{"type":"bounce","event_id":%q,"rcpt_to":%q,"message_id":"sp-%s","timestamp":%q,"bounce_class":"21","rcpt_meta":{"notifuse_message_id":%q}}}}]`,
					eventID, email, messageID, at.Format(time.RFC3339), messageID)
			}},
		{"Mailjet", webhookURL(t, domain.EmailProvider{Kind: domain.EmailProviderKindMailjet, Senders: sender,
			Mailjet: &domain.MailjetSettings{APIKey: "test-api-key", SecretKey: "test-secret-key"}}),
			func(messageID, email, eventID string) string {
				return fmt.Sprintf(`[{"event":"bounce","time":%d,"MessageID":%s,"email":%q,"hard_bounce":false,"error":"mailbox full","CustomID":%q}]`,
					at.Unix(), numericID(eventID), email, messageID)
			}},
		{"SMTP", webhookURL(t, domain.EmailProvider{Kind: domain.EmailProviderKindSMTP, Senders: sender,
			SMTP: &domain.SMTPSettings{Host: "localhost", Port: 1025}}),
			func(messageID, email, eventID string) string {
				return fmt.Sprintf(`{"event":"bounce","timestamp":%q,"message_id":%q,"recipient":%q,"bounce_category":"soft","diagnostic_code":"452 mailbox full"}`,
					at.Format(time.RFC3339), messageID, email)
			}},
		{"SendGrid", webhookURL(t, domain.EmailProvider{Kind: domain.EmailProviderKindSendGrid, Senders: sender,
			SendGrid: &domain.SendGridSettings{APIKey: "test-key"}}),
			func(messageID, email, eventID string) string {
				return fmt.Sprintf(`[{"email":%q,"timestamp":%d,"event":"dropped","reason":"Bounced Address","sg_event_id":%q,"sg_message_id":"sg-%s","notifuse_message_id":%q}]`,
					email, at.Unix(), eventID, messageID, messageID)
			}},
	}

	for _, p := range providers {
		t.Run(p.name+": a soft bounce posted twice counts once", func(t *testing.T) {
			email := newContact(t)
			messageID := sentEmailID(t, factory, workspace.ID, template.ID, email)
			body := p.softBounce(messageID, email, uuid.New().String())

			postTwice(t, p.url, body)

			assert.Equal(t, 1, countedSoftBounces(t, db, email))
			assert.Empty(t, addressBlocks(t, db, email))
			assert.Equal(t, "active", statusOf(t, email))
		})
	}

	t.Run("soft bounces each posted twice reach the threshold only with as many emails", func(t *testing.T) {
		email := newContact(t)
		for i := 1; i < softBounceLimit; i++ {
			messageID := sentEmailID(t, factory, workspace.ID, template.ID, email)
			body := sesSoftBounceWithSNSID(messageID, email, "sns-"+uuid.New().String(), at)
			postTwice(t, sesURL, body)
			require.Emptyf(t, addressBlocks(t, db, email), "after soft bounce %d, posted twice", i)
		}

		messageID := sentEmailID(t, factory, workspace.ID, template.ID, email)
		post(t, sesURL, sesSoftBounceWithSNSID(messageID, email, "sns-"+uuid.New().String(), at))
		assert.Equal(t, soft, addressBlocks(t, db, email))
	})

	t.Run("a Postmark hard bounce, with the numeric ID Postmark sends, is applied once", func(t *testing.T) {
		email := newContact(t)
		messageID := sentEmailID(t, factory, workspace.ID, template.ID, email)
		body := postmarkBouncePayload(messageID, email, "HardBounce", numericID(uuid.New().String()), at)

		postTwice(t, providers[1].url, body)

		assert.Equal(t, hard, addressBlocks(t, db, email))
		waitForEffects(t, db)
		assert.Equal(t, 1, timelineEventsOf(t, messageID, "email.bounced"))
	})

	mailjetURL := providers[4].url
	mailjetUnsub := func(messageID, email string) string {
		return fmt.Sprintf(`[{"event":"unsub","time":%d,"MessageID":%s,"email":%q,"mj_list_id":1,"CustomID":%q}]`,
			at.Unix(), numericID(messageID), email, messageID)
	}
	sentForList := func(t *testing.T, email string) string {
		t.Helper()
		message, err := factory.CreateMessageHistory(workspace.ID,
			testutil.WithMessageHistoryContactEmail(email),
			testutil.WithMessageTemplate(template.ID),
			testutil.WithMessageListID(list.ID))
		require.NoError(t, err)
		return message.ID
	}

	t.Run("a hard bounce posted again keeps a block lifted since", func(t *testing.T) {
		email := newContact(t)
		messageID := sentEmailID(t, factory, workspace.ID, template.ID, email)
		body := sesBouncePayloadAt(messageID, email, "Permanent", "General", "smtp; 550 5.1.1 user unknown", at)

		post(t, sesURL, body)
		require.Equal(t, hard, addressBlocks(t, db, email))
		lift(t, email, domain.SuppressionCauseHardBounce)

		post(t, sesURL, body)

		assert.Empty(t, addressBlocks(t, db, email))
		assert.Equal(t, "active", statusOf(t, email))
	})

	t.Run("a Mailjet unsubscribe posted again keeps a contact subscribed since", func(t *testing.T) {
		email := newContact(t)
		messageID := sentForList(t, email)
		body := mailjetUnsub(messageID, email)

		post(t, mailjetURL, body)
		require.Equal(t, "unsubscribed", statusOf(t, email))
		_, err := sending.Subscribe(bg, workspace.ID, domain.SendSubscribe{Contact: email, ListID: list.ID})
		require.NoError(t, err)
		require.Equal(t, "active", statusOf(t, email))

		post(t, mailjetURL, body)

		assert.Equal(t, "active", statusOf(t, email))
	})

	t.Run("the soft bounce that reached the threshold, posted again, keeps a block lifted since", func(t *testing.T) {
		email := newContact(t)
		var last string
		for i := 0; i < softBounceLimit; i++ {
			messageID := sentEmailID(t, factory, workspace.ID, template.ID, email)
			last = sesSoftBounceWithSNSID(messageID, email, "sns-"+uuid.New().String(), at)
			post(t, sesURL, last)
		}
		require.Equal(t, soft, addressBlocks(t, db, email))
		lift(t, email, domain.SuppressionCauseSoftBounce)

		post(t, sesURL, last)

		assert.Empty(t, addressBlocks(t, db, email))
		assert.Zero(t, countedSoftBounces(t, db, email), "a lift starts the count again")
	})
}

// sesSoftBounceWithSNSID is an SES mailbox-full bounce of the email, in an SNS
// notification with this MessageId
func sesSoftBounceWithSNSID(messageID, email, snsMessageID string, at time.Time) string {
	var envelope map[string]interface{}
	if err := json.Unmarshal([]byte(sesBouncePayloadAt(messageID, email, "Transient", "MailboxFull", "smtp; 452 4.2.2 mailbox full", at)), &envelope); err != nil {
		panic(err)
	}
	envelope["MessageId"] = snsMessageID
	body, _ := json.Marshal(envelope)
	return string(body)
}

// numericID is a positive integer that the text sets, written as a JSON number, for the
// numeric IDs of Postmark and Mailjet
func numericID(text string) string {
	h := fnv.New64a()
	_, _ = h.Write([]byte(text))
	return fmt.Sprint(h.Sum64() % (1 << 53))
}

// postmarkBouncePayload is a Postmark bounce webhook of the email, shaped as Postmark's
// documentation shows it, with its numeric ID
func postmarkBouncePayload(messageID, email, bounceType, id string, at time.Time) string {
	return fmt.Sprintf(`{"RecordType":"Bounce","ID":%s,"Type":%q,"TypeCode":1,"Name":"Bounce","MessageID":"pm-%s","ServerID":23,"MessageStream":"outbound","Email":%q,"From":"test@example.com","BouncedAt":%q,"Details":"mailbox full","Inactive":false,"CanActivate":true,"Subject":"Hello","Metadata":{"notifuse_message_id":%q}}`,
		id, bounceType, messageID, email, at.Format(time.RFC3339), messageID)
}
