package integration

import (
	"context"
	"fmt"
	"net/http"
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

// TestBounceThresholdPerEmail: the soft bounce threshold counts the emails that bounced
// since the address was last delivered to, not the provider's reports, and Postmark
// reports that say nothing of whether the address can be reached do not count.
//
// Requirements: SEND-029, SEND-031, SEND-088.
func TestBounceThresholdPerEmail(t *testing.T) {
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

	sender := []domain.EmailSender{domain.NewEmailSender("test@example.com", "Test Sender")}
	webhookURL := func(t *testing.T, provider domain.EmailProvider) string {
		t.Helper()
		integration, err := factory.CreateIntegration(workspace.ID,
			testutil.WithIntegrationName("Threshold "+string(provider.Kind)),
			testutil.WithIntegrationEmailProvider(provider))
		require.NoError(t, err)
		return fmt.Sprintf("/webhooks/email?provider=%s&workspace_id=%s&integration_id=%s", provider.Kind, workspace.ID, integration.ID)
	}
	mailgunURL := webhookURL(t, domain.EmailProvider{Kind: domain.EmailProviderKindMailgun, Senders: sender,
		Mailgun: &domain.MailgunSettings{APIKey: "test-key", Domain: "example.com"}})
	postmarkURL := webhookURL(t, domain.EmailProvider{Kind: domain.EmailProviderKindPostmark, Senders: sender,
		Postmark: &domain.PostmarkSettings{ServerToken: "test-token"}})

	newContact := func(t *testing.T) string {
		t.Helper()
		email := fmt.Sprintf("threshold-%s@example.com", uuid.New().String()[:8])
		_, err := factory.CreateContact(workspace.ID, testutil.WithContactEmail(email))
		require.NoError(t, err)
		_, err = factory.CreateContactList(workspace.ID,
			testutil.WithContactListEmail(email),
			testutil.WithContactListListID(list.ID),
			testutil.WithContactListStatus(domain.ContactListStatusActive))
		require.NoError(t, err)
		return email
	}
	sendTo := func(t *testing.T, email string) string {
		t.Helper()
		return sentEmailID(t, factory, workspace.ID, template.ID, email)
	}
	blocksOf := func(t *testing.T, email string) string {
		t.Helper()
		require.Equal(t, "active", subscriptionStatus(t, db, email, list.ID), "a bounce does not change the subscription")
		return addressBlocks(t, db, email)
	}
	const hard, soft = "hard_bounce:provider_webhook", "soft_bounce:soft_bounce_threshold"
	// post sends the report and checks it was applied, so that an address left open means
	// the report was read and did not count
	post := func(t *testing.T, url, body string) {
		t.Helper()
		before := appliedEvents(t, db)
		resp, err := client.PostRaw(url, body)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		require.Equal(t, http.StatusOK, resp.StatusCode, "webhook POST must return 200")
		require.Equal(t, before+1, appliedEvents(t, db), "the report must be applied")
	}
	at := time.Now().UTC().Truncate(time.Second)
	mailgunTemporaryFailure := func(messageID, email string) string {
		return fmt.Sprintf(`{"event-data":{"event":"failed","id":%q,"severity":"temporary","timestamp":%d,"recipient":%q,"reason":"greylisted","message":{"headers":{"message-id":"mg-%s"}},"user-variables":{"notifuse_message_id":%q}}}`,
			uuid.New().String(), at.Unix(), email, messageID, messageID)
	}
	postmarkBounce := func(messageID, email, postmarkType string) string {
		return postmarkBouncePayload(messageID, email, postmarkType, numericID(uuid.New().String()), at)
	}

	t.Run("SMTP: a hard bounce marks the message and blocks the address immediately", func(t *testing.T) {
		smtpURL := webhookURL(t, domain.EmailProvider{Kind: domain.EmailProviderKindSMTP, Senders: sender,
			SMTP: &domain.SMTPSettings{Host: "localhost", Port: 1025}})
		email := newContact(t)
		messageID := sendTo(t, email)
		require.Empty(t, blocksOf(t, email))
		post(t, smtpURL, fmt.Sprintf(`{"event":"bounce","timestamp":%q,"message_id":%q,"recipient":%q,"bounce_category":"hardbounce","diagnostic_code":"550 5.1.1 User unknown"}`,
			at.Format(time.RFC3339), messageID, email))

		assert.Equal(t, hard, blocksOf(t, email))
		var bouncedAt time.Time
		require.NoError(t, db.QueryRowContext(bg, `SELECT bounced_at FROM message_history WHERE id = $1`, messageID).Scan(&bouncedAt))
		assert.True(t, at.Equal(bouncedAt))
	})

	t.Run("Mailgun: each attempt to deliver one email counts as one bounce", func(t *testing.T) {
		email := newContact(t)
		retried := sendTo(t, email)
		for i := 0; i < softBounceLimit; i++ {
			post(t, mailgunURL, mailgunTemporaryFailure(retried, email))
		}
		require.Empty(t, blocksOf(t, email))

		for i := 1; i < softBounceLimit-1; i++ {
			messageID := sendTo(t, email)
			post(t, mailgunURL, mailgunTemporaryFailure(messageID, email))
			require.Emptyf(t, blocksOf(t, email), "after %d emails that bounced", i+1)
		}
		messageID := sendTo(t, email)
		post(t, mailgunURL, mailgunTemporaryFailure(messageID, email))
		assert.Equal(t, soft, blocksOf(t, email))
	})

	t.Run("Postmark: auto-replies do not count, soft bounces do", func(t *testing.T) {
		email := newContact(t)
		for i := 0; i < softBounceLimit; i++ {
			messageID := sendTo(t, email)
			post(t, postmarkURL, postmarkBounce(messageID, email, "AutoResponder"))
		}
		for i := 0; i < softBounceLimit-1; i++ {
			messageID := sendTo(t, email)
			post(t, postmarkURL, postmarkBounce(messageID, email, "SoftBounce"))
		}
		require.Empty(t, blocksOf(t, email))

		messageID := sendTo(t, email)
		post(t, postmarkURL, postmarkBounce(messageID, email, "SoftBounce"))
		assert.Equal(t, soft, blocksOf(t, email))
	})

	t.Run("Postmark: an ISP block counts as a soft bounce", func(t *testing.T) {
		email := newContact(t)
		for i := 1; i < softBounceLimit; i++ {
			messageID := sendTo(t, email)
			post(t, postmarkURL, postmarkBounce(messageID, email, "Blocked"))
			require.Emptyf(t, blocksOf(t, email), "after %d blocks", i)
		}
		messageID := sendTo(t, email)
		post(t, postmarkURL, postmarkBounce(messageID, email, "Blocked"))
		assert.Equal(t, soft, blocksOf(t, email))
	})

	t.Run("Postmark: an invalid address is a hard bounce", func(t *testing.T) {
		email := newContact(t)
		messageID := sendTo(t, email)
		post(t, postmarkURL, postmarkBounce(messageID, email, "BadEmailAddress"))
		assert.Equal(t, hard, blocksOf(t, email))
	})
}
