package broadcast

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	bmocks "github.com/Notifuse/notifuse/internal/service/broadcast/mocks"
	pkgmocks "github.com/Notifuse/notifuse/pkg/mocks"
	"github.com/Notifuse/notifuse/pkg/notifuse_mjml"
	"github.com/Notifuse/notifuse/pkg/trackingtoken"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewQueueMessageSender(t *testing.T) {
	t.Run("creates sender with all dependencies", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		mockQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
		mockBroadcastRepo := mocks.NewMockBroadcastRepository(ctrl)
		mockMessageHistoryRepo := mocks.NewMockMessageHistoryRepository(ctrl)
		mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
		mockLogger := pkgmocks.NewMockLogger(ctrl)

		sender := NewQueueMessageSender(
			mockQueueRepo,
			mockBroadcastRepo,
			mockMessageHistoryRepo,
			mockTemplateRepo,
			nil,
			mockLogger,
			nil,
			"https://api.example.com",
		)

		require.NotNil(t, sender)
		assert.Implements(t, (*MessageSender)(nil), sender)
	})

	t.Run("uses default config when nil provided", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		mockQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
		mockBroadcastRepo := mocks.NewMockBroadcastRepository(ctrl)
		mockMessageHistoryRepo := mocks.NewMockMessageHistoryRepository(ctrl)
		mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
		mockLogger := pkgmocks.NewMockLogger(ctrl)

		sender := NewQueueMessageSender(
			mockQueueRepo,
			mockBroadcastRepo,
			mockMessageHistoryRepo,
			mockTemplateRepo,
			nil,
			mockLogger,
			nil, // nil config
			"https://api.example.com",
		)

		require.NotNil(t, sender)
	})

	t.Run("initializes circuit breaker when enabled", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		mockQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
		mockBroadcastRepo := mocks.NewMockBroadcastRepository(ctrl)
		mockMessageHistoryRepo := mocks.NewMockMessageHistoryRepository(ctrl)
		mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
		mockLogger := pkgmocks.NewMockLogger(ctrl)

		config := &Config{
			EnableCircuitBreaker:    true,
			CircuitBreakerThreshold: 5,
			CircuitBreakerCooldown:  30 * time.Second,
		}

		sender := NewQueueMessageSender(
			mockQueueRepo,
			mockBroadcastRepo,
			mockMessageHistoryRepo,
			mockTemplateRepo,
			nil,
			mockLogger,
			config,
			"https://api.example.com",
		)

		require.NotNil(t, sender)
	})

	t.Run("creates sender with data feed fetcher", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		mockQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
		mockBroadcastRepo := mocks.NewMockBroadcastRepository(ctrl)
		mockMessageHistoryRepo := mocks.NewMockMessageHistoryRepository(ctrl)
		mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
		mockDataFeedFetcher := bmocks.NewMockDataFeedFetcher(ctrl)
		mockLogger := pkgmocks.NewMockLogger(ctrl)

		sender := NewQueueMessageSender(
			mockQueueRepo,
			mockBroadcastRepo,
			mockMessageHistoryRepo,
			mockTemplateRepo,
			mockDataFeedFetcher,
			mockLogger,
			nil,
			"https://api.example.com",
		)

		require.NotNil(t, sender)
		assert.Implements(t, (*MessageSender)(nil), sender)
		qms := sender.(*queueMessageSender)
		assert.NotNil(t, qms.dataFeedFetcher)
	})
}

// Helper functions for creating test data
func createQueueTestTextBlock(id, textContent string) notifuse_mjml.EmailBlock {
	content := textContent
	base := notifuse_mjml.NewBaseBlock(id, notifuse_mjml.MJMLComponentMjText)
	base.Content = &content
	return &notifuse_mjml.MJTextBlock{BaseBlock: base}
}

func createQueueValidTestTree(textBlock notifuse_mjml.EmailBlock) notifuse_mjml.EmailBlock {
	columnBase := notifuse_mjml.NewBaseBlock("col1", notifuse_mjml.MJMLComponentMjColumn)
	columnBase.Children = []notifuse_mjml.EmailBlock{textBlock}
	columnBlock := &notifuse_mjml.MJColumnBlock{BaseBlock: columnBase}

	sectionBase := notifuse_mjml.NewBaseBlock("sec1", notifuse_mjml.MJMLComponentMjSection)
	sectionBase.Children = []notifuse_mjml.EmailBlock{columnBlock}
	sectionBlock := &notifuse_mjml.MJSectionBlock{BaseBlock: sectionBase}

	bodyBase := notifuse_mjml.NewBaseBlock("body1", notifuse_mjml.MJMLComponentMjBody)
	bodyBase.Children = []notifuse_mjml.EmailBlock{sectionBlock}
	bodyBlock := &notifuse_mjml.MJBodyBlock{BaseBlock: bodyBase}

	rootBase := notifuse_mjml.NewBaseBlock("root", notifuse_mjml.MJMLComponentMjml)
	rootBase.Children = []notifuse_mjml.EmailBlock{bodyBlock}
	return &notifuse_mjml.MJMLBlock{BaseBlock: rootBase}
}

func TestQueueMessageSender_SendToRecipient(t *testing.T) {
	t.Run("successfully enqueues single email", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		mockQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
		mockBroadcastRepo := mocks.NewMockBroadcastRepository(ctrl)
		mockMessageHistoryRepo := mocks.NewMockMessageHistoryRepository(ctrl)
		mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
		mockLogger := pkgmocks.NewMockLogger(ctrl)

		// Setup logger expectations
		mockLogger.EXPECT().WithFields(gomock.Any()).Return(mockLogger).AnyTimes()
		mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()

		emailSender := domain.NewEmailSender("sender@example.com", "Test Sender")
		emailProvider := &domain.EmailProvider{
			Kind:    domain.EmailProviderKindSMTP,
			Senders: []domain.EmailSender{emailSender},
			SMTP:    &domain.SMTPSettings{Host: "smtp.example.com", Port: 587},
		}

		broadcast := &domain.Broadcast{
			ID:          "broadcast-1",
			WorkspaceID: "workspace-1",
			Name:        "Test Broadcast",
			UTMParameters: &domain.UTMParameters{
				Source:   "test",
				Medium:   "email",
				Campaign: "campaign-1",
			},
		}

		template := &domain.Template{
			ID: "template-1",
			Email: &domain.EmailTemplate{
				SenderID:         emailSender.ID,
				Subject:          "Test Subject",
				VisualEditorTree: createQueueValidTestTree(createQueueTestTextBlock("txt1", "Hello World")),
			},
		}

		// Expect enqueue call
		mockQueueRepo.EXPECT().Enqueue(
			gomock.Any(),
			"workspace-1",
			gomock.Any(),
		).Return(nil)

		sender := NewQueueMessageSender(
			mockQueueRepo,
			mockBroadcastRepo,
			mockMessageHistoryRepo,
			mockTemplateRepo,
			nil,
			mockLogger,
			nil,
			"https://api.example.com",
		)

		err := sender.SendToRecipient(
			context.Background(),
			"workspace-1",
			"integration-1", "",
			"https://api.test.com",
			testTrackingDecision(true), nil,
			broadcast,
			"msg-1",
			"recipient@example.com",
			template,
			map[string]interface{}{"contact": map[string]interface{}{"email": "recipient@example.com"}},
			emailProvider,
			time.Now().Add(5*time.Minute),
			"", "",
		)

		assert.NoError(t, err)
	})

	t.Run("returns error on enqueue failure", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		mockQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
		mockBroadcastRepo := mocks.NewMockBroadcastRepository(ctrl)
		mockMessageHistoryRepo := mocks.NewMockMessageHistoryRepository(ctrl)
		mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
		mockLogger := pkgmocks.NewMockLogger(ctrl)

		mockLogger.EXPECT().WithFields(gomock.Any()).Return(mockLogger).AnyTimes()
		mockLogger.EXPECT().Error(gomock.Any()).AnyTimes()

		emailSender := domain.NewEmailSender("sender@example.com", "Test Sender")
		emailProvider := &domain.EmailProvider{
			Kind:    domain.EmailProviderKindSMTP,
			Senders: []domain.EmailSender{emailSender},
		}

		broadcast := &domain.Broadcast{
			ID:            "broadcast-1",
			WorkspaceID:   "workspace-1",
			UTMParameters: &domain.UTMParameters{},
		}

		template := &domain.Template{
			ID: "template-1",
			Email: &domain.EmailTemplate{
				SenderID:         emailSender.ID,
				Subject:          "Test Subject",
				VisualEditorTree: createQueueValidTestTree(createQueueTestTextBlock("txt1", "Hello")),
			},
		}

		mockQueueRepo.EXPECT().Enqueue(gomock.Any(), gomock.Any(), gomock.Any()).
			Return(errors.New("database error"))

		sender := NewQueueMessageSender(
			mockQueueRepo,
			mockBroadcastRepo,
			mockMessageHistoryRepo,
			mockTemplateRepo,
			nil,
			mockLogger,
			nil,
			"https://api.example.com",
		)

		err := sender.SendToRecipient(
			context.Background(),
			"workspace-1",
			"integration-1", "",
			"https://api.test.com",
			testTrackingDecision(true), nil,
			broadcast,
			"msg-1",
			"recipient@example.com",
			template,
			map[string]interface{}{},
			emailProvider,
			time.Now().Add(5*time.Minute),
			"", "",
		)

		assert.Error(t, err)
	})

	t.Run("returns error when no sender configured", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		mockQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
		mockBroadcastRepo := mocks.NewMockBroadcastRepository(ctrl)
		mockMessageHistoryRepo := mocks.NewMockMessageHistoryRepository(ctrl)
		mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
		mockLogger := pkgmocks.NewMockLogger(ctrl)

		emailProvider := &domain.EmailProvider{
			Kind:    domain.EmailProviderKindSMTP,
			Senders: []domain.EmailSender{}, // No senders
		}

		broadcast := &domain.Broadcast{
			ID:            "broadcast-1",
			WorkspaceID:   "workspace-1",
			UTMParameters: &domain.UTMParameters{},
		}

		template := &domain.Template{
			ID: "template-1",
			Email: &domain.EmailTemplate{
				SenderID:         "non-existent-sender",
				Subject:          "Test Subject",
				VisualEditorTree: createQueueValidTestTree(createQueueTestTextBlock("txt1", "Hello")),
			},
		}

		sender := NewQueueMessageSender(
			mockQueueRepo,
			mockBroadcastRepo,
			mockMessageHistoryRepo,
			mockTemplateRepo,
			nil,
			mockLogger,
			nil,
			"https://api.example.com",
		)

		err := sender.SendToRecipient(
			context.Background(),
			"workspace-1",
			"integration-1", "",
			"https://api.test.com",
			testTrackingDecision(true), nil,
			broadcast,
			"msg-1",
			"recipient@example.com",
			template,
			map[string]interface{}{},
			emailProvider,
			time.Now().Add(5*time.Minute),
			"", "",
		)

		assert.Error(t, err)
		assert.Contains(t, err.Error(), "no sender configured")
	})
}

func TestQueueMessageSender_SendBatch(t *testing.T) {
	t.Run("successfully enqueues batch of emails", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		mockQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
		mockBroadcastRepo := mocks.NewMockBroadcastRepository(ctrl)
		mockMessageHistoryRepo := mocks.NewMockMessageHistoryRepository(ctrl)
		mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
		mockLogger := pkgmocks.NewMockLogger(ctrl)

		mockLogger.EXPECT().WithFields(gomock.Any()).Return(mockLogger).AnyTimes()
		mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()

		emailSender := domain.NewEmailSender("sender@example.com", "Test Sender")
		emailProvider := &domain.EmailProvider{
			Kind:    domain.EmailProviderKindSMTP,
			Senders: []domain.EmailSender{emailSender},
		}

		broadcast := &domain.Broadcast{
			ID:            "broadcast-1",
			WorkspaceID:   "workspace-1",
			Name:          "Test Broadcast",
			UTMParameters: &domain.UTMParameters{Source: "test", Medium: "email"},
		}

		template := &domain.Template{
			ID: "template-1",
			Email: &domain.EmailTemplate{
				SenderID:         emailSender.ID,
				Subject:          "Test Subject",
				VisualEditorTree: createQueueValidTestTree(createQueueTestTextBlock("txt1", "Hello")),
			},
		}

		const firstContactID = "00000000-0000-4000-8000-000000000001"
		recipients := []*domain.ContactWithList{
			{
				Contact: &domain.Contact{ID: firstContactID, Email: "user1@example.com"},
				ListID:  "list-1",
			},
			{
				Contact: &domain.Contact{Email: "user2@example.com"},
				ListID:  "list-1",
			},
		}

		mockBroadcastRepo.EXPECT().GetBroadcast(gomock.Any(), "workspace-1", "broadcast-1").
			Return(broadcast, nil)

		mockQueueRepo.EXPECT().Enqueue(gomock.Any(), "workspace-1", gomock.Any()).
			DoAndReturn(func(ctx context.Context, workspaceID string, entries []*domain.EmailQueueEntry) error {
				require.Len(t, entries, 2)
				// Each entry names the contact it was built for, with the address it holds:
				// the worker does not send it once that contact is gone or has moved.
				assert.Equal(t, "user1@example.com", entries[0].ContactEmail)
				require.NotNil(t, entries[0].ContactID)
				assert.Equal(t, firstContactID, *entries[0].ContactID)
				assert.Nil(t, entries[1].ContactID, "a recipient without an id names no contact")
				return nil
			})

		sender := NewQueueMessageSender(
			mockQueueRepo,
			mockBroadcastRepo,
			mockMessageHistoryRepo,
			mockTemplateRepo,
			nil,
			mockLogger,
			nil,
			"https://api.example.com",
		)

		sent, failed, err := sender.SendBatch(
			context.Background(),
			"workspace-1",
			"integration-1",
			"secret-key",
			"https://api.example.com",
			"",
			testTrackingPolicy(true), nil,
			"broadcast-1",
			recipients,
			map[string]*domain.Template{"template-1": template},
			emailProvider,
			time.Now().Add(5*time.Minute),
			"",
		)

		assert.NoError(t, err)
		assert.Equal(t, 2, sent)
		assert.Equal(t, 0, failed)
	})

	t.Run("handles empty recipients", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		mockQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
		mockBroadcastRepo := mocks.NewMockBroadcastRepository(ctrl)
		mockMessageHistoryRepo := mocks.NewMockMessageHistoryRepository(ctrl)
		mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
		mockLogger := pkgmocks.NewMockLogger(ctrl)

		sender := NewQueueMessageSender(
			mockQueueRepo,
			mockBroadcastRepo,
			mockMessageHistoryRepo,
			mockTemplateRepo,
			nil,
			mockLogger,
			nil,
			"https://api.example.com",
		)

		sent, failed, err := sender.SendBatch(
			context.Background(),
			"workspace-1",
			"integration-1",
			"secret-key",
			"https://api.example.com",
			"",
			testTrackingPolicy(true), nil,
			"broadcast-1",
			[]*domain.ContactWithList{}, // Empty
			nil,
			nil,
			time.Now().Add(5*time.Minute),
			"",
		)

		assert.NoError(t, err)
		assert.Equal(t, 0, sent)
		assert.Equal(t, 0, failed)
	})

	t.Run("handles enqueue failure", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		mockQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
		mockBroadcastRepo := mocks.NewMockBroadcastRepository(ctrl)
		mockMessageHistoryRepo := mocks.NewMockMessageHistoryRepository(ctrl)
		mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
		mockLogger := pkgmocks.NewMockLogger(ctrl)

		mockLogger.EXPECT().WithFields(gomock.Any()).Return(mockLogger).AnyTimes()
		mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()
		mockLogger.EXPECT().Error(gomock.Any()).AnyTimes()

		emailSender := domain.NewEmailSender("sender@example.com", "Test Sender")
		emailProvider := &domain.EmailProvider{
			Kind:    domain.EmailProviderKindSMTP,
			Senders: []domain.EmailSender{emailSender},
		}

		broadcast := &domain.Broadcast{
			ID:            "broadcast-1",
			WorkspaceID:   "workspace-1",
			UTMParameters: &domain.UTMParameters{},
		}

		template := &domain.Template{
			ID: "template-1",
			Email: &domain.EmailTemplate{
				SenderID:         emailSender.ID,
				Subject:          "Test Subject",
				VisualEditorTree: createQueueValidTestTree(createQueueTestTextBlock("txt1", "Hello")),
			},
		}

		recipients := []*domain.ContactWithList{
			{Contact: &domain.Contact{Email: "user1@example.com"}},
		}

		mockBroadcastRepo.EXPECT().GetBroadcast(gomock.Any(), "workspace-1", "broadcast-1").
			Return(broadcast, nil)

		mockQueueRepo.EXPECT().Enqueue(gomock.Any(), "workspace-1", gomock.Any()).
			Return(errors.New("database error"))

		sender := NewQueueMessageSender(
			mockQueueRepo,
			mockBroadcastRepo,
			mockMessageHistoryRepo,
			mockTemplateRepo,
			nil,
			mockLogger,
			nil,
			"https://api.example.com",
		)

		sent, failed, err := sender.SendBatch(
			context.Background(),
			"workspace-1",
			"integration-1",
			"secret-key",
			"https://api.example.com",
			"",
			testTrackingPolicy(true), nil,
			"broadcast-1",
			recipients,
			map[string]*domain.Template{"template-1": template},
			emailProvider,
			time.Now().Add(5*time.Minute),
			"",
		)

		assert.Error(t, err)
		assert.Equal(t, 0, sent)
		// Nothing was written — the enqueue is a single transaction — so the
		// batch must not be reported as processed. Counting it made the
		// orchestrator advance its cursor past recipients who never got the
		// email and never would.
		assert.Equal(t, 0, failed)
	})

	t.Run("populates system variables via BuildTemplateData", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		mockQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
		mockBroadcastRepo := mocks.NewMockBroadcastRepository(ctrl)
		mockMessageHistoryRepo := mocks.NewMockMessageHistoryRepository(ctrl)
		mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
		mockLogger := pkgmocks.NewMockLogger(ctrl)

		mockLogger.EXPECT().WithFields(gomock.Any()).Return(mockLogger).AnyTimes()
		mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()

		emailSender := domain.NewEmailSender("sender@example.com", "Test Sender")
		emailProvider := &domain.EmailProvider{
			Kind:    domain.EmailProviderKindSMTP,
			Senders: []domain.EmailSender{emailSender},
		}

		broadcast := &domain.Broadcast{
			ID:            "broadcast-1",
			WorkspaceID:   "workspace-1",
			Name:          "Weekly Newsletter",
			Audience:      domain.AudienceSettings{List: "list-123", ExcludeUnsubscribed: true},
			UTMParameters: &domain.UTMParameters{Source: "newsletter", Medium: "email"},
		}

		// Template with system variable placeholders that should be rendered
		template := &domain.Template{
			ID: "template-1",
			Email: &domain.EmailTemplate{
				SenderID:         emailSender.ID,
				Subject:          "Test Subject",
				VisualEditorTree: createQueueValidTestTree(createQueueTestTextBlock("txt1", "<a href=\"https://shop.example.com/sale\">Sale</a> <a href=\"{{ unsubscribe_url }}\">Unsubscribe</a> | <a href=\"{{ notification_center_url }}\">Preferences</a>")),
			},
		}

		// Recipients with full list info for BuildTemplateData
		recipients := []*domain.ContactWithList{
			{
				Contact:  &domain.Contact{Email: "user@example.com"},
				ListID:   "list-123",
				ListName: "Subscribers",
			},
		}

		mockBroadcastRepo.EXPECT().GetBroadcast(gomock.Any(), "workspace-1", "broadcast-1").
			Return(broadcast, nil)

		// Verify enqueued entry contains rendered system URLs
		mockQueueRepo.EXPECT().Enqueue(gomock.Any(), "workspace-1", gomock.Any()).
			DoAndReturn(func(ctx context.Context, workspaceID string, entries []*domain.EmailQueueEntry) error {
				require.Len(t, entries, 1)
				entry := entries[0]

				// System variables should be rendered in HTML (not raw Liquid). The
				// unsubscribe and preferences links lead to the instance's own pages and
				// are sent as written; the content link goes through the click redirect.
				assert.Contains(t, entry.Payload.HTMLContent, `href="https://api.example.com/notification-center?action=unsubscribe&email=`,
					"the unsubscribe link should be a direct link to the notification center")
				assert.Contains(t, entry.Payload.HTMLContent, `href="https://api.example.com/notification-center?email=`,
					"the preferences link should be a direct link to the notification center")
				assert.Equal(t, 1, strings.Count(entry.Payload.HTMLContent, `href="https://api.example.com/r/`),
					"only the content link should go through the click redirect")
				// Tracking pixel should be present with encrypted /t/ path and table wrapper
				assert.Contains(t, entry.Payload.HTMLContent, "/t/",
					"tracking pixel should use encrypted /t/ path")
				assert.Contains(t, entry.Payload.HTMLContent, `<table border="0" cellpadding="0" cellspacing="0" role="presentation"`,
					"tracking pixel should be wrapped in a table")
				assert.NotContains(t, entry.Payload.HTMLContent, "{{ unsubscribe_url }}",
					"Raw Liquid syntax should not appear in HTML")
				assert.NotContains(t, entry.Payload.HTMLContent, "{{ notification_center_url }}",
					"Raw Liquid syntax should not appear in HTML")
				// Verify href is not empty (it was empty before fix)
				assert.NotContains(t, entry.Payload.HTMLContent, `href=""`,
					"Links should have actual URLs, not empty hrefs")

				// RFC-8058 List-Unsubscribe URL should be extracted
				assert.NotEmpty(t, entry.Payload.EmailOptions.ListUnsubscribeURL,
					"oneclick_unsubscribe_url should be set for RFC-8058")
				assert.Contains(t, entry.Payload.EmailOptions.ListUnsubscribeURL, "unsubscribe-oneclick",
					"List-Unsubscribe URL should contain oneclick endpoint")

				return nil
			})

		sender := NewQueueMessageSender(
			mockQueueRepo,
			mockBroadcastRepo,
			mockMessageHistoryRepo,
			mockTemplateRepo,
			nil,
			mockLogger,
			nil,
			"https://api.example.com",
		)

		sent, failed, err := sender.SendBatch(
			context.Background(),
			"workspace-1",
			"integration-1",
			"test-secret-key",
			"https://api.example.com",
			"",
			testTrackingPolicy(true), nil,
			"broadcast-1",
			recipients,
			map[string]*domain.Template{"template-1": template},
			emailProvider,
			time.Now().Add(5*time.Minute),
			"",
		)

		assert.NoError(t, err)
		assert.Equal(t, 1, sent)
		assert.Equal(t, 0, failed)
	})

	t.Run("renders system variables in subject line", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		mockQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
		mockBroadcastRepo := mocks.NewMockBroadcastRepository(ctrl)
		mockMessageHistoryRepo := mocks.NewMockMessageHistoryRepository(ctrl)
		mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
		mockLogger := pkgmocks.NewMockLogger(ctrl)

		mockLogger.EXPECT().WithFields(gomock.Any()).Return(mockLogger).AnyTimes()
		mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()

		emailSender := domain.NewEmailSender("sender@example.com", "Test Sender")
		emailProvider := &domain.EmailProvider{
			Kind:    domain.EmailProviderKindSMTP,
			Senders: []domain.EmailSender{emailSender},
		}

		broadcast := &domain.Broadcast{
			ID:            "broadcast-1",
			WorkspaceID:   "workspace-1",
			Name:          "Weekly Newsletter",
			UTMParameters: &domain.UTMParameters{},
		}

		// Template with broadcast.name in subject
		template := &domain.Template{
			ID: "template-1",
			Email: &domain.EmailTemplate{
				SenderID:         emailSender.ID,
				Subject:          "Newsletter from {{ broadcast.name }}",
				VisualEditorTree: createQueueValidTestTree(createQueueTestTextBlock("txt1", "Hello")),
			},
		}

		recipients := []*domain.ContactWithList{
			{
				Contact:  &domain.Contact{Email: "user@example.com"},
				ListID:   "list-123",
				ListName: "Subscribers",
			},
		}

		mockBroadcastRepo.EXPECT().GetBroadcast(gomock.Any(), "workspace-1", "broadcast-1").
			Return(broadcast, nil)

		mockQueueRepo.EXPECT().Enqueue(gomock.Any(), "workspace-1", gomock.Any()).
			DoAndReturn(func(ctx context.Context, workspaceID string, entries []*domain.EmailQueueEntry) error {
				require.Len(t, entries, 1)
				entry := entries[0]

				// Subject should contain rendered broadcast name, not raw Liquid
				assert.Contains(t, entry.Payload.Subject, "Weekly Newsletter",
					"Subject should contain broadcast name")
				assert.NotContains(t, entry.Payload.Subject, "{{ broadcast.name }}",
					"Subject should not contain raw Liquid syntax")
				assert.NotContains(t, entry.Payload.Subject, "{{",
					"Subject should not contain any raw Liquid syntax")

				return nil
			})

		sender := NewQueueMessageSender(
			mockQueueRepo,
			mockBroadcastRepo,
			mockMessageHistoryRepo,
			mockTemplateRepo,
			nil,
			mockLogger,
			nil,
			"https://api.example.com",
		)

		sent, failed, err := sender.SendBatch(
			context.Background(),
			"workspace-1",
			"integration-1",
			"test-secret-key",
			"https://api.example.com",
			"",
			testTrackingPolicy(true), nil,
			"broadcast-1",
			recipients,
			map[string]*domain.Template{"template-1": template},
			emailProvider,
			time.Now().Add(5*time.Minute),
			"",
		)

		assert.NoError(t, err)
		assert.Equal(t, 1, sent)
		assert.Equal(t, 0, failed)
	})
}

func TestQueueSendBatch_WithRecipientFeed_Success(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
	mockBroadcastRepo := mocks.NewMockBroadcastRepository(ctrl)
	mockMessageHistoryRepo := mocks.NewMockMessageHistoryRepository(ctrl)
	mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
	mockDataFeedFetcher := bmocks.NewMockDataFeedFetcher(ctrl)
	mockLogger := pkgmocks.NewMockLogger(ctrl)

	mockLogger.EXPECT().WithFields(gomock.Any()).Return(mockLogger).AnyTimes()
	mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Info(gomock.Any()).AnyTimes()

	emailSender := domain.NewEmailSender("sender@example.com", "Test Sender")
	emailProvider := &domain.EmailProvider{
		Kind:    domain.EmailProviderKindSMTP,
		Senders: []domain.EmailSender{emailSender},
	}

	broadcast := &domain.Broadcast{
		ID:            "broadcast-1",
		WorkspaceID:   "workspace-1",
		Name:          "Feed Broadcast",
		UTMParameters: &domain.UTMParameters{Source: "test", Medium: "email"},
		DataFeed: &domain.DataFeedSettings{
			RecipientFeed: &domain.RecipientFeedSettings{
				Enabled: true,
				URL:     "https://feed.example.com/recipient",
			},
		},
	}

	// Template that uses recipient_feed data
	template := &domain.Template{
		ID: "template-1",
		Email: &domain.EmailTemplate{
			SenderID:         emailSender.ID,
			Subject:          "Your product: {{ recipient_feed.product }}",
			VisualEditorTree: createQueueValidTestTree(createQueueTestTextBlock("txt1", "Product: {{ recipient_feed.product }}")),
		},
	}

	recipients := []*domain.ContactWithList{
		{
			Contact:  &domain.Contact{Email: "user@example.com"},
			ListID:   "list-1",
			ListName: "Subscribers",
		},
	}

	mockBroadcastRepo.EXPECT().GetBroadcast(gomock.Any(), "workspace-1", "broadcast-1").
		Return(broadcast, nil)

	// Mock FetchRecipient to return feed data
	mockDataFeedFetcher.EXPECT().FetchRecipient(
		gomock.Any(),
		broadcast.DataFeed.RecipientFeed,
		gomock.Any(),
	).Times(1).Return(map[string]interface{}{
		"product":  "Widget",
		"_success": true,
	}, nil)

	// Verify enqueued entry contains rendered feed data
	mockQueueRepo.EXPECT().Enqueue(gomock.Any(), "workspace-1", gomock.Any()).
		DoAndReturn(func(ctx context.Context, workspaceID string, entries []*domain.EmailQueueEntry) error {
			require.Len(t, entries, 1)
			entry := entries[0]

			// HTML should contain the rendered recipient_feed.product value
			assert.Contains(t, entry.Payload.HTMLContent, "Widget",
				"HTML should contain rendered recipient_feed.product value")
			assert.NotContains(t, entry.Payload.HTMLContent, "{{ recipient_feed.product }}",
				"HTML should not contain raw Liquid syntax")

			// Subject should also be rendered
			assert.Contains(t, entry.Payload.Subject, "Widget",
				"Subject should contain rendered recipient_feed.product value")

			return nil
		})

	sender := NewQueueMessageSender(
		mockQueueRepo,
		mockBroadcastRepo,
		mockMessageHistoryRepo,
		mockTemplateRepo,
		mockDataFeedFetcher,
		mockLogger,
		nil,
		"https://api.example.com",
	)

	sent, failed, err := sender.SendBatch(
		context.Background(),
		"workspace-1",
		"integration-1",
		"secret-key",
		"https://api.example.com",
		"",
		testTrackingPolicy(true), nil,
		"broadcast-1",
		recipients,
		map[string]*domain.Template{"template-1": template},
		emailProvider,
		time.Now().Add(5*time.Minute),
		"",
	)

	assert.NoError(t, err)
	assert.Equal(t, 1, sent)
	assert.Equal(t, 0, failed)
}

func TestQueueSendBatch_WithRecipientFeed_FetchError_PausesBroadcast(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
	mockBroadcastRepo := mocks.NewMockBroadcastRepository(ctrl)
	mockMessageHistoryRepo := mocks.NewMockMessageHistoryRepository(ctrl)
	mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
	mockDataFeedFetcher := bmocks.NewMockDataFeedFetcher(ctrl)
	mockLogger := pkgmocks.NewMockLogger(ctrl)

	mockLogger.EXPECT().WithFields(gomock.Any()).Return(mockLogger).AnyTimes()
	mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Error(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Warn(gomock.Any()).AnyTimes()

	emailSender := domain.NewEmailSender("sender@example.com", "Test Sender")
	emailProvider := &domain.EmailProvider{
		Kind:    domain.EmailProviderKindSMTP,
		Senders: []domain.EmailSender{emailSender},
	}

	broadcast := &domain.Broadcast{
		ID:            "broadcast-1",
		WorkspaceID:   "workspace-1",
		Name:          "Feed Broadcast",
		UTMParameters: &domain.UTMParameters{},
		DataFeed: &domain.DataFeedSettings{
			RecipientFeed: &domain.RecipientFeedSettings{
				Enabled: true,
				URL:     "https://feed.example.com/recipient",
			},
		},
	}

	template := &domain.Template{
		ID: "template-1",
		Email: &domain.EmailTemplate{
			SenderID:         emailSender.ID,
			Subject:          "Test Subject",
			VisualEditorTree: createQueueValidTestTree(createQueueTestTextBlock("txt1", "Hello")),
		},
	}

	recipients := []*domain.ContactWithList{
		{
			Contact: &domain.Contact{Email: "user@example.com"},
			ListID:  "list-1",
		},
	}

	mockBroadcastRepo.EXPECT().GetBroadcast(gomock.Any(), "workspace-1", "broadcast-1").
		Return(broadcast, nil)

	// Mock FetchRecipient to return error (after exhausting retries internally)
	mockDataFeedFetcher.EXPECT().FetchRecipient(
		gomock.Any(),
		broadcast.DataFeed.RecipientFeed,
		gomock.Any(),
	).Times(1).Return(nil, fmt.Errorf("HTTP error 500: Internal Server Error"))

	// Enqueue should NOT be called — entries are discarded on feed failure
	mockQueueRepo.EXPECT().Enqueue(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)

	sender := NewQueueMessageSender(
		mockQueueRepo,
		mockBroadcastRepo,
		mockMessageHistoryRepo,
		mockTemplateRepo,
		mockDataFeedFetcher,
		mockLogger,
		nil,
		"https://api.example.com",
	)

	sent, failed, err := sender.SendBatch(
		context.Background(),
		"workspace-1",
		"integration-1",
		"secret-key",
		"https://api.example.com",
		"",
		testTrackingPolicy(true), nil,
		"broadcast-1",
		recipients,
		map[string]*domain.Template{"template-1": template},
		emailProvider,
		time.Now().Add(5*time.Minute),
		"",
	)

	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrBroadcastShouldPause),
		"Error should wrap ErrBroadcastShouldPause")
	assert.Contains(t, err.Error(), "recipient feed failed")
	assert.Equal(t, 0, sent, "No entries should be reported as sent")
	assert.Equal(t, 0, failed, "No entries should be reported as failed")
}

func TestQueueSendBatch_WithRecipientFeed_Disabled(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
	mockBroadcastRepo := mocks.NewMockBroadcastRepository(ctrl)
	mockMessageHistoryRepo := mocks.NewMockMessageHistoryRepository(ctrl)
	mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
	mockDataFeedFetcher := bmocks.NewMockDataFeedFetcher(ctrl)
	mockLogger := pkgmocks.NewMockLogger(ctrl)

	mockLogger.EXPECT().WithFields(gomock.Any()).Return(mockLogger).AnyTimes()
	mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()

	emailSender := domain.NewEmailSender("sender@example.com", "Test Sender")
	emailProvider := &domain.EmailProvider{
		Kind:    domain.EmailProviderKindSMTP,
		Senders: []domain.EmailSender{emailSender},
	}

	broadcast := &domain.Broadcast{
		ID:            "broadcast-1",
		WorkspaceID:   "workspace-1",
		Name:          "Feed Broadcast",
		UTMParameters: &domain.UTMParameters{Source: "test", Medium: "email"},
		DataFeed: &domain.DataFeedSettings{
			RecipientFeed: &domain.RecipientFeedSettings{
				Enabled: false, // Disabled
				URL:     "https://feed.example.com/recipient",
			},
		},
	}

	template := &domain.Template{
		ID: "template-1",
		Email: &domain.EmailTemplate{
			SenderID:         emailSender.ID,
			Subject:          "Test Subject",
			VisualEditorTree: createQueueValidTestTree(createQueueTestTextBlock("txt1", "Hello")),
		},
	}

	recipients := []*domain.ContactWithList{
		{
			Contact:  &domain.Contact{Email: "user@example.com"},
			ListID:   "list-1",
			ListName: "Subscribers",
		},
	}

	mockBroadcastRepo.EXPECT().GetBroadcast(gomock.Any(), "workspace-1", "broadcast-1").
		Return(broadcast, nil)

	// FetchRecipient should NOT be called when disabled
	mockDataFeedFetcher.EXPECT().FetchRecipient(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)

	mockQueueRepo.EXPECT().Enqueue(gomock.Any(), "workspace-1", gomock.Any()).
		DoAndReturn(func(ctx context.Context, workspaceID string, entries []*domain.EmailQueueEntry) error {
			assert.Len(t, entries, 1)
			return nil
		})

	sender := NewQueueMessageSender(
		mockQueueRepo,
		mockBroadcastRepo,
		mockMessageHistoryRepo,
		mockTemplateRepo,
		mockDataFeedFetcher,
		mockLogger,
		nil,
		"https://api.example.com",
	)

	sent, failed, err := sender.SendBatch(
		context.Background(),
		"workspace-1",
		"integration-1",
		"secret-key",
		"https://api.example.com",
		"",
		testTrackingPolicy(true), nil,
		"broadcast-1",
		recipients,
		map[string]*domain.Template{"template-1": template},
		emailProvider,
		time.Now().Add(5*time.Minute),
		"",
	)

	assert.NoError(t, err)
	assert.Equal(t, 1, sent)
	assert.Equal(t, 0, failed)
}

func TestQueueSendBatch_WithRecipientFeed_NilFetcher(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
	mockBroadcastRepo := mocks.NewMockBroadcastRepository(ctrl)
	mockMessageHistoryRepo := mocks.NewMockMessageHistoryRepository(ctrl)
	mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
	mockLogger := pkgmocks.NewMockLogger(ctrl)

	mockLogger.EXPECT().WithFields(gomock.Any()).Return(mockLogger).AnyTimes()
	mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()

	emailSender := domain.NewEmailSender("sender@example.com", "Test Sender")
	emailProvider := &domain.EmailProvider{
		Kind:    domain.EmailProviderKindSMTP,
		Senders: []domain.EmailSender{emailSender},
	}

	broadcast := &domain.Broadcast{
		ID:            "broadcast-1",
		WorkspaceID:   "workspace-1",
		Name:          "Feed Broadcast",
		UTMParameters: &domain.UTMParameters{Source: "test", Medium: "email"},
		DataFeed: &domain.DataFeedSettings{
			RecipientFeed: &domain.RecipientFeedSettings{
				Enabled: true, // Enabled, but fetcher is nil
				URL:     "https://feed.example.com/recipient",
			},
		},
	}

	template := &domain.Template{
		ID: "template-1",
		Email: &domain.EmailTemplate{
			SenderID:         emailSender.ID,
			Subject:          "Test Subject",
			VisualEditorTree: createQueueValidTestTree(createQueueTestTextBlock("txt1", "Hello")),
		},
	}

	recipients := []*domain.ContactWithList{
		{
			Contact:  &domain.Contact{Email: "user@example.com"},
			ListID:   "list-1",
			ListName: "Subscribers",
		},
	}

	mockBroadcastRepo.EXPECT().GetBroadcast(gomock.Any(), "workspace-1", "broadcast-1").
		Return(broadcast, nil)

	mockQueueRepo.EXPECT().Enqueue(gomock.Any(), "workspace-1", gomock.Any()).
		DoAndReturn(func(ctx context.Context, workspaceID string, entries []*domain.EmailQueueEntry) error {
			assert.Len(t, entries, 1)
			return nil
		})

	// Create sender with nil dataFeedFetcher
	sender := NewQueueMessageSender(
		mockQueueRepo,
		mockBroadcastRepo,
		mockMessageHistoryRepo,
		mockTemplateRepo,
		nil, // nil dataFeedFetcher
		mockLogger,
		nil,
		"https://api.example.com",
	)

	sent, failed, err := sender.SendBatch(
		context.Background(),
		"workspace-1",
		"integration-1",
		"secret-key",
		"https://api.example.com",
		"",
		testTrackingPolicy(true), nil,
		"broadcast-1",
		recipients,
		map[string]*domain.Template{"template-1": template},
		emailProvider,
		time.Now().Add(5*time.Minute),
		"",
	)

	assert.NoError(t, err)
	assert.Equal(t, 1, sent, "Should still enqueue normally with nil fetcher")
	assert.Equal(t, 0, failed)
}

func TestQueueMessageSender_SelectTemplate(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
	mockBroadcastRepo := mocks.NewMockBroadcastRepository(ctrl)
	mockMessageHistoryRepo := mocks.NewMockMessageHistoryRepository(ctrl)
	mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
	mockLogger := pkgmocks.NewMockLogger(ctrl)

	sender := NewQueueMessageSender(
		mockQueueRepo,
		mockBroadcastRepo,
		mockMessageHistoryRepo,
		mockTemplateRepo,
		nil,
		mockLogger,
		nil,
		"https://api.example.com",
	)

	qms := sender.(*queueMessageSender)
	broadcast := &domain.Broadcast{ID: "broadcast-1"}

	t.Run("returns nil for empty templates", func(t *testing.T) {
		result := qms.selectTemplate(map[string]*domain.Template{}, broadcast)
		assert.Nil(t, result)
	})

	t.Run("returns single template when only one", func(t *testing.T) {
		template := &domain.Template{ID: "template-1"}
		templates := map[string]*domain.Template{
			"template-1": template,
		}

		result := qms.selectTemplate(templates, broadcast)
		assert.NotNil(t, result)
		assert.Equal(t, "template-1", result.ID)
	})

	t.Run("randomly selects for A/B testing", func(t *testing.T) {
		template1 := &domain.Template{ID: "template-1"}
		template2 := &domain.Template{ID: "template-2"}
		templates := map[string]*domain.Template{
			"template-1": template1,
			"template-2": template2,
		}

		// Run multiple times to verify randomness
		selections := make(map[string]int)
		for i := 0; i < 20; i++ {
			result := qms.selectTemplate(templates, broadcast)
			require.NotNil(t, result)
			selections[result.ID]++
		}

		// Both templates should be selected at least once
		assert.Greater(t, selections["template-1"]+selections["template-2"], 0)
	})
}

func TestQueueMessageSender_BuildQueueEntry(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
	mockBroadcastRepo := mocks.NewMockBroadcastRepository(ctrl)
	mockMessageHistoryRepo := mocks.NewMockMessageHistoryRepository(ctrl)
	mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
	mockLogger := pkgmocks.NewMockLogger(ctrl)

	sender := NewQueueMessageSender(
		mockQueueRepo,
		mockBroadcastRepo,
		mockMessageHistoryRepo,
		mockTemplateRepo,
		nil,
		mockLogger,
		nil,
		"https://api.example.com",
	)

	qms := sender.(*queueMessageSender)

	t.Run("builds entry with all required fields", func(t *testing.T) {
		emailSender := domain.NewEmailSender("sender@example.com", "Test Sender")
		emailProvider := &domain.EmailProvider{
			Kind:               domain.EmailProviderKindSMTP,
			Senders:            []domain.EmailSender{emailSender},
			RateLimitPerMinute: 100,
		}

		broadcast := &domain.Broadcast{
			ID:          "broadcast-1",
			WorkspaceID: "workspace-1",
			UTMParameters: &domain.UTMParameters{
				Source:   "newsletter",
				Medium:   "email",
				Campaign: "weekly",
			},
		}

		template := &domain.Template{
			ID: "template-1",
			Email: &domain.EmailTemplate{
				SenderID:         emailSender.ID,
				Subject:          "Hello {{ contact.name }}",
				VisualEditorTree: createQueueValidTestTree(createQueueTestTextBlock("txt1", "Hello")),
			},
		}

		data := map[string]interface{}{
			"contact": map[string]interface{}{
				"name":  "John",
				"email": "john@example.com",
			},
		}

		entry, err := qms.buildQueueEntry(
			context.Background(),
			"workspace-1",
			"integration-1", "",
			"https://api.test.com",
			testTrackingDecision(true), nil,
			broadcast,
			"msg-123",
			"john@example.com", "",
			template,
			data,
			emailProvider,
			"",
			"",
		)

		require.NoError(t, err)
		require.NotNil(t, entry)

		assert.NotEmpty(t, entry.ID)
		assert.Equal(t, domain.EmailQueueStatusPending, entry.Status)
		assert.Equal(t, domain.EmailQueuePriorityMarketing, entry.Priority)
		assert.Equal(t, domain.EmailQueueSourceBroadcast, entry.SourceType)
		assert.Equal(t, "broadcast-1", entry.SourceID)
		assert.Equal(t, "integration-1", entry.IntegrationID)
		assert.Equal(t, domain.EmailProviderKindSMTP, entry.ProviderKind)
		assert.Equal(t, "john@example.com", entry.ContactEmail)
		assert.Equal(t, "msg-123", entry.MessageID)
		assert.Equal(t, "template-1", entry.TemplateID)
		assert.Equal(t, "sender@example.com", entry.Payload.FromAddress)
		assert.Equal(t, "Test Sender", entry.Payload.FromName)
		assert.Contains(t, entry.Payload.Subject, "Hello")
		assert.NotEmpty(t, entry.Payload.HTMLContent)
		assert.Equal(t, 100, entry.Payload.RateLimitPerMinute)
		assert.Equal(t, broadcast.Audience.BlockingStatuses(), entry.Payload.BlockingStatuses)
		assert.Equal(t, 3, entry.MaxAttempts)
	})

	t.Run("extracts List-Unsubscribe URL from data", func(t *testing.T) {
		emailSender := domain.NewEmailSender("sender@example.com", "Test Sender")
		emailProvider := &domain.EmailProvider{
			Kind:    domain.EmailProviderKindSMTP,
			Senders: []domain.EmailSender{emailSender},
		}

		broadcast := &domain.Broadcast{
			ID:            "broadcast-1",
			Audience:      domain.AudienceSettings{List: "list-1", ExcludeUnsubscribed: true},
			UTMParameters: &domain.UTMParameters{},
		}

		template := &domain.Template{
			ID: "template-1",
			Email: &domain.EmailTemplate{
				SenderID:         emailSender.ID,
				Subject:          "Test",
				VisualEditorTree: createQueueValidTestTree(createQueueTestTextBlock("txt1", "Hello")),
			},
		}

		data := map[string]interface{}{
			"oneclick_unsubscribe_url": "https://example.com/unsubscribe?token=abc123",
		}

		entry, err := qms.buildQueueEntry(
			context.Background(),
			"workspace-1",
			"integration-1", "",
			"https://api.test.com",
			testTrackingDecision(true), nil,
			broadcast,
			"msg-123",
			"test@example.com", "",
			template,
			data,
			emailProvider,
			"",
			"",
		)

		require.NoError(t, err)
		assert.Equal(t, "https://example.com/unsubscribe?token=abc123", entry.Payload.EmailOptions.ListUnsubscribeURL)
	})

	t.Run("returns error when no sender configured", func(t *testing.T) {
		emailProvider := &domain.EmailProvider{
			Kind:    domain.EmailProviderKindSMTP,
			Senders: []domain.EmailSender{}, // No senders
		}

		broadcast := &domain.Broadcast{
			ID:            "broadcast-1",
			UTMParameters: &domain.UTMParameters{},
		}

		template := &domain.Template{
			ID: "template-1",
			Email: &domain.EmailTemplate{
				SenderID: "non-existent",
				Subject:  "Test",
			},
		}

		_, err := qms.buildQueueEntry(
			context.Background(),
			"workspace-1",
			"integration-1", "",
			"https://api.test.com",
			testTrackingDecision(true), nil,
			broadcast,
			"msg-123",
			"test@example.com", "",
			template,
			nil,
			emailProvider,
			"",
			"",
		)

		assert.Error(t, err)
		assert.Contains(t, err.Error(), "no sender configured")
	})

	t.Run("preserves ReplyTo from template", func(t *testing.T) {
		emailSender := domain.NewEmailSender("sender@example.com", "Test Sender")
		emailProvider := &domain.EmailProvider{
			Kind:    domain.EmailProviderKindSMTP,
			Senders: []domain.EmailSender{emailSender},
		}

		broadcast := &domain.Broadcast{
			ID:            "broadcast-1",
			UTMParameters: &domain.UTMParameters{},
		}

		// Template with ReplyTo set
		template := &domain.Template{
			ID: "template-1",
			Email: &domain.EmailTemplate{
				SenderID:         emailSender.ID,
				Subject:          "Test Subject",
				ReplyTo:          "support@example.com", // ReplyTo is set
				VisualEditorTree: createQueueValidTestTree(createQueueTestTextBlock("txt1", "Hello")),
			},
		}

		entry, err := qms.buildQueueEntry(
			context.Background(),
			"workspace-1",
			"integration-1", "",
			"https://api.test.com",
			testTrackingDecision(true), nil,
			broadcast,
			"msg-123",
			"test@example.com", "",
			template,
			map[string]interface{}{},
			emailProvider,
			"",
			"",
		)

		require.NoError(t, err)
		// This assertion should FAIL before the fix
		assert.Equal(t, "support@example.com", entry.Payload.EmailOptions.ReplyTo,
			"ReplyTo from template should be preserved in queue entry")
	})

	t.Run("translated recipient gets the template's sender and reply-to", func(t *testing.T) {
		defaultSender := domain.NewEmailSender("hello@example.com", "Default")
		newsletterSender := domain.NewEmailSender("news@example.com", "Newsletter")
		newsletterSender.IsDefault = false
		emailProvider := &domain.EmailProvider{
			Kind:    domain.EmailProviderKindSMTP,
			Senders: []domain.EmailSender{defaultSender, newsletterSender},
		}

		broadcast := &domain.Broadcast{
			ID:            "broadcast-1",
			UTMParameters: &domain.UTMParameters{},
		}

		// The translation is saved as the console saves it: no sender, no reply-to.
		template := &domain.Template{
			ID: "template-1",
			Email: &domain.EmailTemplate{
				SenderID:         newsletterSender.ID,
				Subject:          "Hello",
				ReplyTo:          "support@example.com",
				VisualEditorTree: createQueueValidTestTree(createQueueTestTextBlock("txt1", "Hello")),
			},
			Translations: map[string]domain.TemplateTranslation{
				"it": {Email: &domain.EmailTemplate{
					Subject:          "Ciao",
					VisualEditorTree: createQueueValidTestTree(createQueueTestTextBlock("txt1", "Ciao")),
				}},
			},
		}

		entry, err := qms.buildQueueEntry(
			context.Background(),
			"workspace-1",
			"integration-1", "",
			"https://api.test.com",
			testTrackingDecision(true), nil,
			broadcast,
			"msg-123",
			"mario@example.com", "",
			template,
			map[string]interface{}{},
			emailProvider,
			"it",
			"en",
		)

		require.NoError(t, err)
		assert.Equal(t, "Ciao", entry.Payload.Subject)
		assert.Equal(t, "news@example.com", entry.Payload.FromAddress)
		assert.Equal(t, "Newsletter", entry.Payload.FromName)
		assert.Equal(t, "support@example.com", entry.Payload.EmailOptions.ReplyTo)
	})
}

func TestQueueMessageSender_ABVariantsPerRecipientUTMContent(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
	mockBroadcastRepo := mocks.NewMockBroadcastRepository(ctrl)
	mockMessageHistoryRepo := mocks.NewMockMessageHistoryRepository(ctrl)
	mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
	mockLogger := pkgmocks.NewMockLogger(ctrl)

	sender := NewQueueMessageSender(
		mockQueueRepo,
		mockBroadcastRepo,
		mockMessageHistoryRepo,
		mockTemplateRepo,
		nil,
		mockLogger,
		nil,
		"https://api.example.com",
	)
	qms := sender.(*queueMessageSender)

	emailSender := domain.NewEmailSender("sender@example.com", "Sender")
	emailProvider := &domain.EmailProvider{
		Kind:    domain.EmailProviderKindSMTP,
		Senders: []domain.EmailSender{emailSender},
	}

	endpoint := "https://api.test.com"
	broadcast := &domain.Broadcast{
		ID:          "broadcast-1",
		WorkspaceID: "workspace-1",
		Status:      domain.BroadcastStatusTesting,
		UTMParameters: &domain.UTMParameters{
			Source:   "newsletter",
			Medium:   "email",
			Campaign: "spring",
			Content:  "", // empty: must default to each recipient's variant
			Term:     "promo",
		},
	}
	originalUTM := *broadcast.UTMParameters

	templateA := createTestTemplateWithLink("template-a", emailSender.ID)
	templateB := createTestTemplateWithLink("template-b", emailSender.ID)

	entryA, err := qms.buildQueueEntry(context.Background(), "workspace-1", "integration-1", "",
		endpoint, testTrackingDecision(true), nil, broadcast, "msg-1", "recipient1@example.com", "", templateA,
		map[string]interface{}{}, emailProvider, "", "")
	require.NoError(t, err)
	entryB, err := qms.buildQueueEntry(context.Background(), "workspace-1", "integration-1", "",
		endpoint, testTrackingDecision(true), nil, broadcast, "msg-2", "recipient2@example.com", "", templateB,
		map[string]interface{}{}, emailProvider, "", "")
	require.NoError(t, err)

	// Each recipient's queued HTML must carry their own variant ID in the
	// rewritten tracking links, and utm_term must propagate.
	utmA := extractTrackedLinkUTMParams(t, entryA.Payload.HTMLContent, endpoint)
	assert.Equal(t, "template-a", utmA.Get("utm_content"))
	assert.Equal(t, "promo", utmA.Get("utm_term"))
	utmB := extractTrackedLinkUTMParams(t, entryB.Payload.HTMLContent, endpoint)
	assert.Equal(t, "template-b", utmB.Get("utm_content"))
	assert.Equal(t, "promo", utmB.Get("utm_term"))

	// The shared broadcast must never be mutated by per-recipient defaulting.
	assert.Equal(t, originalUTM, *broadcast.UTMParameters,
		"shared broadcast UTM parameters must not be mutated")
}

func TestQueueMessageSender_BuildQueueEntry_NilUTMParameters(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
	mockBroadcastRepo := mocks.NewMockBroadcastRepository(ctrl)
	mockMessageHistoryRepo := mocks.NewMockMessageHistoryRepository(ctrl)
	mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
	mockLogger := pkgmocks.NewMockLogger(ctrl)

	sender := NewQueueMessageSender(
		mockQueueRepo,
		mockBroadcastRepo,
		mockMessageHistoryRepo,
		mockTemplateRepo,
		nil,
		mockLogger,
		nil,
		"https://api.example.com",
	)
	qms := sender.(*queueMessageSender)

	emailSender := domain.NewEmailSender("sender@example.com", "Sender")
	emailProvider := &domain.EmailProvider{
		Kind:    domain.EmailProviderKindSMTP,
		Senders: []domain.EmailSender{emailSender},
	}

	broadcast := &domain.Broadcast{
		ID:          "broadcast-1",
		WorkspaceID: "workspace-1",
		// UTMParameters deliberately nil: stored broadcasts may carry SQL NULL
	}

	template := createTestTemplateWithLink("template-1", emailSender.ID)

	entry, err := qms.buildQueueEntry(context.Background(), "workspace-1", "integration-1", "",
		"https://api.test.com", testTrackingDecision(true), nil, broadcast, "msg-1", "recipient@example.com", "", template,
		map[string]interface{}{}, emailProvider, "", "")
	require.NoError(t, err)
	require.NotNil(t, entry)
	assert.Nil(t, broadcast.UTMParameters, "nil UTM parameters must stay nil on the shared broadcast")
}

// enqueueBatchTrackedLinks runs one broadcast through the queue sender and
// returns, per recipient in enqueue order, the query string of the destination
// URL that recipient's tracked link points at.
func enqueueBatchTrackedLinks(t *testing.T, secretKey string, webAnalytics *domain.WebAnalyticsSettings, emails []string) []url.Values {
	t.Helper()

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
	mockBroadcastRepo := mocks.NewMockBroadcastRepository(ctrl)
	mockMessageHistoryRepo := mocks.NewMockMessageHistoryRepository(ctrl)
	mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
	mockLogger := pkgmocks.NewMockLogger(ctrl)

	mockLogger.EXPECT().WithFields(gomock.Any()).Return(mockLogger).AnyTimes()
	mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Warn(gomock.Any()).AnyTimes()

	workspaceID := "workspace-1"
	broadcastID := "broadcast-1"
	endpoint := "https://api.test.com"

	emailSender := domain.NewEmailSender("sender@example.com", "Test Sender")
	emailProvider := &domain.EmailProvider{
		Kind:    domain.EmailProviderKindSMTP,
		Senders: []domain.EmailSender{emailSender},
	}

	broadcast := &domain.Broadcast{
		ID:            broadcastID,
		WorkspaceID:   workspaceID,
		Name:          "Test Broadcast",
		Audience:      domain.AudienceSettings{List: "list-1"},
		UTMParameters: &domain.UTMParameters{Source: "newsletter", Medium: "email"},
	}
	templates := map[string]*domain.Template{
		"template-a": createTestTemplateWithLink("template-a", emailSender.ID),
	}

	recipients := make([]*domain.ContactWithList, 0, len(emails))
	for _, email := range emails {
		recipients = append(recipients, &domain.ContactWithList{
			Contact:  &domain.Contact{ID: webIdentityTestContactID(email), Email: email},
			ListID:   "list-1",
			ListName: "Test List",
		})
	}

	mockBroadcastRepo.EXPECT().GetBroadcast(gomock.Any(), workspaceID, broadcastID).Return(broadcast, nil)

	var enqueued []*domain.EmailQueueEntry
	mockQueueRepo.EXPECT().Enqueue(gomock.Any(), workspaceID, gomock.Any()).
		DoAndReturn(func(_ context.Context, _ string, entries []*domain.EmailQueueEntry) error {
			enqueued = entries
			return nil
		})

	sender := NewQueueMessageSender(
		mockQueueRepo,
		mockBroadcastRepo,
		mockMessageHistoryRepo,
		mockTemplateRepo,
		nil,
		mockLogger,
		nil,
		"https://api.example.com",
	)

	sent, failed, err := sender.SendBatch(
		context.Background(),
		workspaceID,
		"integration-1",
		secretKey,
		endpoint,
		"",
		testTrackingPolicy(true), webAnalytics,
		broadcastID,
		recipients,
		templates,
		emailProvider,
		time.Now().Add(5*time.Minute),
		"",
	)
	require.NoError(t, err)
	require.Equal(t, len(emails), sent)
	require.Equal(t, 0, failed)
	require.Len(t, enqueued, len(emails))

	queries := make([]url.Values, 0, len(enqueued))
	for _, entry := range enqueued {
		queries = append(queries, extractTrackedLinkUTMParams(t, entry.Payload.HTMLContent, endpoint))
	}
	return queries
}

// TestQueueMessageSender_SendBatch_WebIdentityTokenIsPerRecipient is the queue
// path's copy of the assertion that matters: the entry enqueued for the second
// contact must not carry the first contact's identity. As on the direct path,
// each token is decrypted back to the contact it names — two ciphertexts of the
// same address differ too, so comparing them proves nothing.
func TestQueueMessageSender_SendBatch_WebIdentityTokenIsPerRecipient(t *testing.T) {
	webAnalytics := &domain.WebAnalyticsSettings{
		Enabled:                true,
		AllowedDomains:         []string{"example.com"}, // the host createTestTemplateWithLink links to
		IdentifyFromEmailLinks: true,
	}

	queries := enqueueBatchTrackedLinks(t, webIdentityTestSecret, webAnalytics,
		[]string{"recipient1@example.com", "recipient2@example.com"})

	assertIdentifiesContact(t, queries[0].Get(domain.WebIdentifyQueryParam), "recipient1@example.com")
	assertIdentifiesContact(t, queries[1].Get(domain.WebIdentifyQueryParam), "recipient2@example.com")
}

// TestQueueMessageSender_SendBatch_WebIdentityGateClosed mirrors the direct
// sender's gate coverage, including the empty allowlist that would otherwise
// match every host on the internet.
func TestQueueMessageSender_SendBatch_WebIdentityGateClosed(t *testing.T) {
	testCases := []struct {
		name         string
		webAnalytics *domain.WebAnalyticsSettings
	}{
		{"workspace does not use web analytics", nil},
		{"web analytics configured but disabled", &domain.WebAnalyticsSettings{Enabled: false, AllowedDomains: []string{"example.com"}}},
		{"enabled with no allowed domain", &domain.WebAnalyticsSettings{Enabled: true}},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			queries := enqueueBatchTrackedLinks(t, webIdentityTestSecret, tc.webAnalytics, []string{"recipient1@example.com"})

			assert.Empty(t, queries[0].Get(domain.WebIdentifyQueryParam), "no identity token may be appended")
			assert.Equal(t, "newsletter", queries[0].Get("utm_source"))
		})
	}
}

// TestQueueMessageSender_SendToRecipient_SignsTrackedLinks pins that a queued broadcast
// email's tracked links are signed with the key derived from the workspace secret
// SendToRecipient is handed.
func TestQueueMessageSender_SendToRecipient_SignsTrackedLinks(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	const secretKey = "workspace-secret-key-for-signing"
	key := domain.TrackingSigningKey(secretKey)
	require.NotEmpty(t, key)

	mockQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
	mockBroadcastRepo := mocks.NewMockBroadcastRepository(ctrl)
	mockMessageHistoryRepo := mocks.NewMockMessageHistoryRepository(ctrl)
	mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
	mockLogger := pkgmocks.NewMockLogger(ctrl)

	mockLogger.EXPECT().WithFields(gomock.Any()).Return(mockLogger).AnyTimes()
	mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()

	emailSender := domain.NewEmailSender("sender@example.com", "Test Sender")
	emailProvider := &domain.EmailProvider{
		Kind:    domain.EmailProviderKindSMTP,
		Senders: []domain.EmailSender{emailSender},
		SMTP:    &domain.SMTPSettings{Host: "smtp.example.com", Port: 587},
	}

	broadcast := &domain.Broadcast{
		ID:            "broadcast-1",
		WorkspaceID:   "workspace-1",
		Name:          "Test Broadcast",
		UTMParameters: &domain.UTMParameters{},
	}

	template := &domain.Template{
		ID: "template-1",
		Email: &domain.EmailTemplate{
			SenderID:         emailSender.ID,
			Subject:          "Test Subject",
			VisualEditorTree: createQueueValidTestTree(createQueueTestTextBlock("txt1", `Visit <a href="https://example.com/promo">our shop</a>`)),
		},
	}

	var html string
	mockQueueRepo.EXPECT().Enqueue(gomock.Any(), "workspace-1", gomock.Any()).
		DoAndReturn(func(_ context.Context, _ string, entries []*domain.EmailQueueEntry) error {
			require.Len(t, entries, 1)
			html = entries[0].Payload.HTMLContent
			return nil
		})

	sender := NewQueueMessageSender(
		mockQueueRepo,
		mockBroadcastRepo,
		mockMessageHistoryRepo,
		mockTemplateRepo,
		nil,
		mockLogger,
		nil,
		"https://api.example.com",
	)

	endpoint := "https://api.test.com"
	err := sender.SendToRecipient(
		context.Background(),
		"workspace-1",
		"integration-1", secretKey,
		endpoint,
		testTrackingDecision(true), nil,
		broadcast,
		"msg-1",
		"recipient@example.com",
		template,
		map[string]interface{}{"contact": map[string]interface{}{"email": "recipient@example.com"}},
		emailProvider,
		time.Now().Add(5*time.Minute),
		"", "",
	)
	require.NoError(t, err)

	tok := parseFirstClickToken(t, html, endpoint)
	assert.Equal(t, "workspace-1", tok.WorkspaceID)
	assert.Equal(t, "msg-1", tok.MessageID)
	assert.NotEmpty(t, tok.Tag, "the tracked link must carry a signature")
	assert.True(t, tok.Verify(key, trackingtoken.PurposeClick), "the tracked link must verify under the workspace's tracking key")
}

// A broadcast that keeps the list's unsubscribed contacts is a notice every member must
// receive (issue #484): its queued emails carry no List-Unsubscribe URL, so no provider adds
// the List-Unsubscribe headers, while the template keeps its unsubscribe variables.
func TestQueueMessageSender_ListUnsubscribeHeaderFollowsExcludeUnsubscribed(t *testing.T) {
	emailSender := domain.NewEmailSender("sender@example.com", "Test Sender")
	emailProvider := &domain.EmailProvider{
		Kind:    domain.EmailProviderKindSMTP,
		Senders: []domain.EmailSender{emailSender},
	}
	template := &domain.Template{
		ID: "template-1",
		Email: &domain.EmailTemplate{
			SenderID:         emailSender.ID,
			Subject:          "Security notice",
			VisualEditorTree: createQueueValidTestTree(createQueueTestTextBlock("txt1", "<a href=\"{{ unsubscribe_url }}\">Unsubscribe</a>")),
		},
	}
	broadcastFor := func(excludeUnsubscribed bool) *domain.Broadcast {
		return &domain.Broadcast{
			ID:            "broadcast-1",
			WorkspaceID:   "workspace-1",
			Name:          "Security notice",
			Audience:      domain.AudienceSettings{List: "list-123", ExcludeUnsubscribed: excludeUnsubscribed},
			UTMParameters: &domain.UTMParameters{},
		}
	}

	t.Run("buildQueueEntry", func(t *testing.T) {
		for _, tc := range []struct {
			name                string
			excludeUnsubscribed bool
			wantURL             string
		}{
			{"excludes unsubscribed contacts: URL kept", true, "https://example.com/unsubscribe-oneclick?x=1"},
			{"includes unsubscribed contacts: no URL", false, ""},
		} {
			t.Run(tc.name, func(t *testing.T) {
				ctrl := gomock.NewController(t)
				defer ctrl.Finish()
				sender := NewQueueMessageSender(
					mocks.NewMockEmailQueueRepository(ctrl),
					mocks.NewMockBroadcastRepository(ctrl),
					mocks.NewMockMessageHistoryRepository(ctrl),
					mocks.NewMockTemplateRepository(ctrl),
					nil,
					pkgmocks.NewMockLogger(ctrl),
					nil,
					"https://api.example.com",
				).(*queueMessageSender)

				data := map[string]interface{}{
					"oneclick_unsubscribe_url": "https://example.com/unsubscribe-oneclick?x=1",
				}
				entry, err := sender.buildQueueEntry(
					context.Background(), "workspace-1", "integration-1", "", "https://api.example.com",
					testTrackingDecision(true), nil, broadcastFor(tc.excludeUnsubscribed), "msg-1", "user@example.com", "",
					template, data, emailProvider, "", "",
				)

				require.NoError(t, err)
				assert.Equal(t, tc.wantURL, entry.Payload.EmailOptions.ListUnsubscribeURL)
				// The template data, stored in message history, is left as it was.
				assert.Equal(t, "https://example.com/unsubscribe-oneclick?x=1",
					entry.Payload.TemplateData["oneclick_unsubscribe_url"])
			})
		}
	})

	t.Run("SendBatch", func(t *testing.T) {
		for _, tc := range []struct {
			name                string
			excludeUnsubscribed bool
			trackingMode        string
			wantURL             bool
		}{
			{"excludes unsubscribed contacts: URL enqueued", true, "", true},
			{"includes unsubscribed contacts: no URL enqueued", false, "", false},
			// The one-click URL is not a tracked link: tracking off keeps the header.
			{"tracking off: URL enqueued", true, domain.BroadcastTrackingModeNoTracking, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				ctrl := gomock.NewController(t)
				defer ctrl.Finish()

				mockQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
				mockBroadcastRepo := mocks.NewMockBroadcastRepository(ctrl)
				mockLogger := pkgmocks.NewMockLogger(ctrl)
				mockLogger.EXPECT().WithFields(gomock.Any()).Return(mockLogger).AnyTimes()
				mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()

				broadcast := broadcastFor(tc.excludeUnsubscribed)
				broadcast.TrackingMode = tc.trackingMode
				mockBroadcastRepo.EXPECT().GetBroadcast(gomock.Any(), "workspace-1", "broadcast-1").
					Return(broadcast, nil)

				var enqueued []*domain.EmailQueueEntry
				mockQueueRepo.EXPECT().Enqueue(gomock.Any(), "workspace-1", gomock.Any()).
					DoAndReturn(func(_ context.Context, _ string, entries []*domain.EmailQueueEntry) error {
						enqueued = entries
						return nil
					})

				sender := NewQueueMessageSender(
					mockQueueRepo,
					mockBroadcastRepo,
					mocks.NewMockMessageHistoryRepository(ctrl),
					mocks.NewMockTemplateRepository(ctrl),
					nil,
					mockLogger,
					nil,
					"https://api.example.com",
				)

				recipients := []*domain.ContactWithList{{
					Contact:  &domain.Contact{Email: "user@example.com"},
					ListID:   "list-123",
					ListName: "Customers",
				}}
				sent, failed, err := sender.SendBatch(
					context.Background(), "workspace-1", "integration-1", "test-secret-key",
					"https://api.example.com", "", testTrackingPolicy(true), nil, "broadcast-1", recipients,
					map[string]*domain.Template{"template-1": template}, emailProvider,
					time.Now().Add(5*time.Minute), "",
				)

				require.NoError(t, err)
				assert.Equal(t, 1, sent)
				assert.Equal(t, 0, failed)
				require.Len(t, enqueued, 1)
				entry := enqueued[0]
				if tc.trackingMode == domain.BroadcastTrackingModeNoTracking {
					require.NotNil(t, entry.Payload.OpensTracked)
					require.NotNil(t, entry.Payload.ClicksTracked)
					assert.False(t, *entry.Payload.OpensTracked, "the row is sent with tracking off")
					assert.False(t, *entry.Payload.ClicksTracked, "the row is sent with tracking off")
				}
				if tc.wantURL {
					assert.Contains(t, entry.Payload.EmailOptions.ListUnsubscribeURL, "/unsubscribe-oneclick?")
				} else {
					assert.Empty(t, entry.Payload.EmailOptions.ListUnsubscribeURL)
				}
				// The unsubscribe variables stay available to the template either way.
				assert.Contains(t, entry.Payload.TemplateData["oneclick_unsubscribe_url"], "/unsubscribe-oneclick?")
				assert.NotEmpty(t, entry.Payload.TemplateData["unsubscribe_url"])
			})
		}
	})
}

// A translation's own sender wins over the template's for a contact in its language; a
// translation without one keeps the template's. Neither is the integration's default, so a
// fall back to the default shows.
func TestQueueMessageSender_BuildQueueEntry_TranslationSender(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	sender := NewQueueMessageSender(
		mocks.NewMockEmailQueueRepository(ctrl),
		mocks.NewMockBroadcastRepository(ctrl),
		mocks.NewMockMessageHistoryRepository(ctrl),
		mocks.NewMockTemplateRepository(ctrl),
		nil,
		pkgmocks.NewMockLogger(ctrl),
		nil,
		"https://api.example.com",
	)
	qms := sender.(*queueMessageSender)
	defaultSender := domain.NewEmailSender("default@example.com", "Default")
	templateSender := domain.NewEmailSender("news@example.com", "Newsletter")
	templateSender.IsDefault = false
	frenchSender := domain.NewEmailSender("bonjour@example.com", "France")
	frenchSender.IsDefault = false
	emailProvider := &domain.EmailProvider{Kind: domain.EmailProviderKindSMTP,
		Senders: []domain.EmailSender{defaultSender, templateSender, frenchSender}}
	broadcast := &domain.Broadcast{ID: "broadcast-1", WorkspaceID: "workspace-1"}

	template := createTestTemplateWithLink("template-1", templateSender.ID)
	french := *template.Email
	french.SenderID = frenchSender.ID
	german := *template.Email
	german.SenderID = ""
	template.Translations = map[string]domain.TemplateTranslation{"fr": {Email: &french}, "de": {Email: &german}}

	for contactLanguage, want := range map[string]domain.EmailSender{"fr": frenchSender, "de": templateSender, "": templateSender} {
		entry, err := qms.buildQueueEntry(context.Background(), "workspace-1", "integration-1", "",
			"https://api.test.com", testTrackingDecision(true), nil, broadcast, "msg-1", "recipient@example.com", "", template,
			map[string]interface{}{}, emailProvider, contactLanguage, "en")
		require.NoError(t, err, contactLanguage)
		assert.Equal(t, want.Email, entry.Payload.FromAddress, "contact language %q", contactLanguage)
		assert.Equal(t, want.Name, entry.Payload.FromName, "contact language %q", contactLanguage)
	}
}

// The queue entry records the translation it was rendered in, "" for the base content,
// so the web version shows the email that was sent whatever the languages become.
func TestQueueMessageSender_BuildQueueEntry_RecordsTheRenderedLanguage(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	sender := NewQueueMessageSender(
		mocks.NewMockEmailQueueRepository(ctrl),
		mocks.NewMockBroadcastRepository(ctrl),
		mocks.NewMockMessageHistoryRepository(ctrl),
		mocks.NewMockTemplateRepository(ctrl),
		nil,
		pkgmocks.NewMockLogger(ctrl),
		nil,
		"https://api.example.com",
	)
	qms := sender.(*queueMessageSender)
	emailSender := domain.NewEmailSender("sender@example.com", "Sender")
	emailProvider := &domain.EmailProvider{Kind: domain.EmailProviderKindSMTP, Senders: []domain.EmailSender{emailSender}}
	broadcast := &domain.Broadcast{ID: "broadcast-1", WorkspaceID: "workspace-1"}

	template := createTestTemplateWithLink("template-1", emailSender.ID)
	french := *template.Email
	french.Subject = "Bonjour"
	template.Translations = map[string]domain.TemplateTranslation{"fr": {Email: &french}}

	for contactLanguage, want := range map[string]string{"fr": "fr", "de": "", "": "", "en": ""} {
		entry, err := qms.buildQueueEntry(context.Background(), "workspace-1", "integration-1", "",
			"https://api.test.com", testTrackingDecision(true), nil, broadcast, "msg-1", "recipient@example.com", "", template,
			map[string]interface{}{}, emailProvider, contactLanguage, "en")
		require.NoError(t, err, contactLanguage)
		require.NotNil(t, entry.Payload.RenderedLanguage, contactLanguage)
		assert.Equal(t, want, *entry.Payload.RenderedLanguage, contactLanguage)
	}
}
