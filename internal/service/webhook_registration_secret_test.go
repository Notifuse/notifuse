package service

import (
	"context"
	"errors"
	"testing"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
)

// signingProvider tells what it was asked, and what was stored when it was.
type signingProvider struct {
	domain.WebhookProvider
	stored func() string
	status *domain.WebhookRegistrationStatus
	seen   []string
}

func (p *signingProvider) RegisterWebhooks(context.Context, string, string, string, []domain.EmailEventType, *domain.EmailProvider) (*domain.WebhookRegistrationStatus, error) {
	p.seen = append(p.seen, "registered with "+p.stored())
	return p.status, nil
}

func (p *signingProvider) GetWebhookStatus(context.Context, string, string, *domain.EmailProvider) (*domain.WebhookRegistrationStatus, error) {
	return &domain.WebhookRegistrationStatus{IsRegistered: true}, nil
}

type topicProvider struct {
	*signingProvider
	topic string
	err   error
}

func (p topicProvider) EnsureEventTopic(context.Context, string, *domain.EmailProvider) (string, error) {
	return p.topic, p.err
}

func TestRegisteringWebhooksKeepsWhatChecksTheEvents(t *testing.T) {
	ctx := context.Background()
	const topic = "arn:aws:sns:eu-west-1:123456789012:notifuse-ses-mail"
	setup := func(t *testing.T, kind domain.EmailProviderKind, writeErr error) (*WebhookRegistrationService, *domain.Workspace) {
		ctrl := gomock.NewController(t)
		workspace := &domain.Workspace{ID: "w", Integrations: domain.Integrations{{
			ID: "mail", Type: domain.IntegrationTypeEmail, EmailProvider: domain.EmailProvider{Kind: kind}, WebhookSecret: domain.WebhookSecretMissing,
		}}}
		repo := newWorkspaceRepo(ctrl)
		repo.EXPECT().GetByID(gomock.Any(), "w").Return(workspace, nil).AnyTimes()
		repo.EXPECT().Update(gomock.Any(), gomock.Any()).Return(writeErr).AnyTimes()
		auth := mocks.NewMockAuthService(ctrl)
		auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), "w").Return(ctx, &domain.User{ID: "u"}, ownerOf("w", "u"), nil).AnyTimes()
		return &WebhookRegistrationService{workspaceRepo: repo, authService: auth, logger: &noopLogger{}, webhookProviders: map[domain.EmailProviderKind]domain.WebhookProvider{}}, workspace
	}
	config := &domain.WebhookRegistrationConfig{IntegrationID: "mail"}

	t.Run("the topic is known before its subscription is confirmed", func(t *testing.T) {
		service, workspace := setup(t, domain.EmailProviderKindSES, nil)
		provider := &signingProvider{stored: func() string { return workspace.Integrations[0].WebhookSecret }, status: &domain.WebhookRegistrationStatus{IsRegistered: true}}
		service.webhookProviders[domain.EmailProviderKindSES] = topicProvider{provider, topic, nil}
		_, err := service.RegisterWebhooks(ctx, "w", config)
		require.NoError(t, err)
		assert.Equal(t, []string{"registered with " + topic}, provider.seen)
	})

	t.Run("without its topic, nothing is registered", func(t *testing.T) {
		service, workspace := setup(t, domain.EmailProviderKindSES, nil)
		provider := &signingProvider{}
		service.webhookProviders[domain.EmailProviderKindSES] = topicProvider{provider, "", errors.New("denied")}
		_, err := service.RegisterWebhooks(ctx, "w", config)
		assert.ErrorContains(t, err, "denied")
		assert.Empty(t, provider.seen)
		assert.Equal(t, domain.WebhookSecretMissing, workspace.Integrations[0].WebhookSecret)
	})

	t.Run("the key that the provider answers is kept", func(t *testing.T) {
		service, workspace := setup(t, domain.EmailProviderKindSendGrid, nil)
		provider := &signingProvider{stored: func() string { return "" }, status: &domain.WebhookRegistrationStatus{IsRegistered: true, WebhookSecret: sendGridExampleKey}}
		service.webhookProviders[domain.EmailProviderKindSendGrid] = provider
		_, err := service.RegisterWebhooks(ctx, "w", config)
		require.NoError(t, err)
		assert.Equal(t, sendGridExampleKey, workspace.Integrations[0].WebhookSecret)
	})

	t.Run("a key that is not kept is an error", func(t *testing.T) {
		service, _ := setup(t, domain.EmailProviderKindSendGrid, errors.New("connection lost"))
		service.webhookProviders[domain.EmailProviderKindSendGrid] = &signingProvider{stored: func() string { return "" },
			status: &domain.WebhookRegistrationStatus{IsRegistered: true, WebhookSecret: sendGridExampleKey}}
		_, err := service.RegisterWebhooks(ctx, "w", config)
		assert.ErrorContains(t, err, "connection lost")
	})

	t.Run("the status tells that the events are refused", func(t *testing.T) {
		service, workspace := setup(t, domain.EmailProviderKindSendGrid, nil)
		service.webhookProviders[domain.EmailProviderKindSendGrid] = &signingProvider{}
		status, err := service.GetWebhookStatus(ctx, "w", "mail")
		require.NoError(t, err)
		assert.False(t, status.IsRegistered)
		assert.Contains(t, status.Error, "register the webhooks again")
		for _, secret := range []string{"", sendGridExampleKey} {
			workspace.Integrations[0].WebhookSecret = secret
			status, err = service.GetWebhookStatus(ctx, "w", "mail")
			require.NoError(t, err)
			assert.True(t, status.IsRegistered)
			assert.Empty(t, status.Error)
		}
	})
}
