package broadcast

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	pkgmocks "github.com/Notifuse/notifuse/pkg/mocks"
)

func TestMessageSender_SendBatch_Companies(t *testing.T) {
	setup := func(t *testing.T) (*mocks.MockTemplateCompanyReader, *mocks.MockEmailServiceInterface, *mocks.MockMessageHistoryRepository, *pkgmocks.MockLogger, MessageSender, *domain.EmailProvider, map[string]*domain.Template) {
		ctrl := gomock.NewController(t)
		broadcastRepo := mocks.NewMockBroadcastRepository(ctrl)
		history := mocks.NewMockMessageHistoryRepository(ctrl)
		emailService := mocks.NewMockEmailServiceInterface(ctrl)
		reader := mocks.NewMockTemplateCompanyReader(ctrl)
		log := pkgmocks.NewMockLogger(ctrl)
		log.EXPECT().WithField(gomock.Any(), gomock.Any()).Return(log).AnyTimes()
		log.EXPECT().WithFields(gomock.Any()).Return(log).AnyTimes()
		log.EXPECT().Debug(gomock.Any()).AnyTimes()
		log.EXPECT().Info(gomock.Any()).AnyTimes()
		broadcast := &domain.Broadcast{ID: "b1", WorkspaceID: "ws", Audience: domain.AudienceSettings{List: "list-1"},
			TestSettings: domain.BroadcastTestSettings{Variations: []domain.BroadcastVariation{{TemplateID: "t1"}}}}
		broadcastRepo.EXPECT().GetBroadcast(gomock.Any(), "ws", "b1").Return(broadcast, nil)
		emailSender := domain.NewEmailSender("sender@example.com", "Sender")
		provider := &domain.EmailProvider{Kind: domain.EmailProviderKindSMTP, Senders: []domain.EmailSender{emailSender}, RateLimitPerMinute: 60000}
		templates := map[string]*domain.Template{"t1": {ID: "t1", Version: 1, Email: &domain.EmailTemplate{
			SenderID: emailSender.ID, Subject: "For {{ contact.company.name | default: 'you' }}",
			VisualEditorTree: createQueueValidTestTree(createQueueTestTextBlock("txt", "Hello")),
		}}}
		config := DefaultConfig()
		config.EnableCircuitBreaker = false
		sender := NewMessageSender(broadcastRepo, history, mocks.NewMockTemplateRepository(ctrl), emailService, nil, log, config, "https://api.example.com", WithTemplateCompanyReader(reader))
		return reader, emailService, history, log, sender, provider, templates
	}
	recipients := []*domain.ContactWithList{companyRecipient(companyContact1, "a@example.com")}

	t.Run("the name is rendered and stored in the history", func(t *testing.T) {
		reader, emailService, history, _, sender, provider, templates := setup(t)
		reader.EXPECT().GetTemplateCompanies(gomock.Any(), "ws", []string{companyContact1}).
			Return(map[string][]domain.TemplateCompany{companyContact1: {{ID: "co1", Name: "Acme"}}}, nil)
		emailService.EXPECT().SendEmail(gomock.Any(), gomock.Any(), true).DoAndReturn(func(_ context.Context, req domain.SendEmailProviderRequest, _ bool) error {
			assert.Equal(t, "For Acme", req.Subject)
			return nil
		})
		history.EXPECT().Create(gomock.Any(), "ws", gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, _, _ string, m *domain.MessageHistory) error {
			contact := m.MessageData.Data["contact"].(domain.MapOfAny)
			assert.Equal(t, "Acme", contact["company"].(map[string]any)["name"])
			return nil
		})
		sent, failed, err := sender.SendBatch(context.Background(), "ws", "i1", "secret", "https://api.example.com", "", testTrackingPolicy(false), nil, "b1",
			recipients, templates, provider, time.Now().Add(time.Minute), "en")
		require.NoError(t, err)
		assert.Equal(t, 1, sent)
		assert.Equal(t, 0, failed)
	})

	t.Run("a failed read sends without companies", func(t *testing.T) {
		reader, emailService, history, log, sender, provider, templates := setup(t)
		reader.EXPECT().GetTemplateCompanies(gomock.Any(), "ws", gomock.Any()).Return(nil, errors.New("boom"))
		log.EXPECT().Warn(gomock.Any()).Times(1)
		emailService.EXPECT().SendEmail(gomock.Any(), gomock.Any(), true).DoAndReturn(func(_ context.Context, req domain.SendEmailProviderRequest, _ bool) error {
			assert.Equal(t, "For you", req.Subject)
			return nil
		})
		history.EXPECT().Create(gomock.Any(), "ws", gomock.Any(), gomock.Any()).Return(nil)
		sent, failed, err := sender.SendBatch(context.Background(), "ws", "i1", "secret", "https://api.example.com", "", testTrackingPolicy(false), nil, "b1",
			recipients, templates, provider, time.Now().Add(time.Minute), "en")
		require.NoError(t, err)
		assert.Equal(t, 1, sent)
		assert.Equal(t, 0, failed)
	})
}
