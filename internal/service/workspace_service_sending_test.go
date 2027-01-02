package service

import (
	"context"
	"slices"
	"testing"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
)

// Requirements: SEND-098.
func TestDeletingAnIntegrationOfASendingChain(t *testing.T) {
	chained := func(fallbacks ...string) *domain.Workspace {
		workspace := botProtectionWorkspace(t, "")
		for _, id := range []string{"main", "backup"} {
			workspace.Integrations = append(workspace.Integrations, domain.Integration{
				ID: id, Name: id, Type: domain.IntegrationTypeEmail,
				EmailProvider: domain.EmailProvider{Kind: domain.EmailProviderKindSMTP},
			})
		}
		workspace.Settings.TransactionalEmailProviderID = "main"
		workspace.Settings.TransactionalFallbackIDs = fallbacks
		return workspace
	}
	tests := []struct {
		name      string
		workspace *domain.Workspace
		deleted   string
		refused   bool
	}{
		{"a fallback", chained("backup"), "backup", true},
		{"the integration it backs up", chained("backup"), "main", true},
		{"the only integration of a role", chained(), "main", true},
		{"an integration no role uses", chained(), "backup", false},
		{"another integration", chained("backup"), "t1", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newBotProtectionFixture(t)
			f.owner(context.Background())
			f.repo.EXPECT().GetByID(gomock.Any(), botProtectionWorkspaceID).Return(tt.workspace, nil).MinTimes(1)
			if !tt.refused {
				f.repo.EXPECT().Update(gomock.Any(), gomock.Any()).Return(nil)
			}
			err := f.service.DeleteIntegration(context.Background(), botProtectionWorkspaceID, tt.deleted)
			if !tt.refused {
				require.NoError(t, err)
				return
			}
			var invalidState *domain.InvalidStateError
			require.ErrorAs(t, err, &invalidState)
			assert.Equal(t, "Replace it in the sending chain first", invalidState.Reason)
		})
	}

	t.Run("the whole workspace goes", func(t *testing.T) {
		f := newBotProtectionFixture(t)
		tasks := mocks.NewMockTaskRepository(gomock.NewController(t))
		tasks.EXPECT().DeleteAll(gomock.Any(), botProtectionWorkspaceID).Return(nil)
		f.service.taskRepo = tasks
		f.auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), botProtectionWorkspaceID).
			Return(context.Background(), &domain.User{ID: "o"}, &domain.UserWorkspace{UserID: "o", WorkspaceID: botProtectionWorkspaceID, Role: "owner"}, nil).AnyTimes()
		stored := chained("backup")
		f.repo.EXPECT().GetByID(gomock.Any(), botProtectionWorkspaceID).DoAndReturn(func(context.Context, string) (*domain.Workspace, error) {
			workspace := *stored
			workspace.Integrations = slices.Clone(stored.Integrations)
			return &workspace, nil
		}).AnyTimes()
		f.repo.EXPECT().Update(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, workspace *domain.Workspace) error {
			stored = workspace
			return nil
		}).AnyTimes()
		f.repo.EXPECT().Delete(gomock.Any(), botProtectionWorkspaceID).DoAndReturn(func(context.Context, string) error {
			assert.Empty(t, stored.Integrations, "every integration was deleted before, the chain included")
			return nil
		})
		require.NoError(t, f.service.DeleteWorkspace(context.Background(), botProtectionWorkspaceID))
	})
}

func TestUpdatingAnIntegrationKeepsItsSendingSettings(t *testing.T) {
	f := newBotProtectionFixture(t)
	f.owner(context.Background())
	workspace := botProtectionWorkspace(t, "")
	sending := &domain.IntegrationSending{Disabled: true, Cap24h: 100, CapMonth: 1000}
	for i := range workspace.Integrations {
		workspace.Integrations[i].Sending = sending
	}
	f.repo.EXPECT().GetByID(gomock.Any(), botProtectionWorkspaceID).Return(workspace, nil).AnyTimes()
	var saved *domain.Workspace
	f.repo.EXPECT().Update(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, ws *domain.Workspace) error {
		saved = ws
		return nil
	})
	err := f.service.UpdateIntegration(context.Background(), domain.UpdateIntegrationRequest{
		WorkspaceID: botProtectionWorkspaceID, IntegrationID: "t1", Name: "Renamed", TurnstileSettings: &domain.TurnstileSettings{SiteKey: "0x4DDD"},
	})
	require.NoError(t, err)
	require.NotNil(t, saved)
	assert.Equal(t, "Renamed", saved.GetIntegrationByID("t1").Name)
	assert.Equal(t, sending, saved.GetIntegrationByID("t1").Sending)
}

func TestUpdatingAnIntegrationKeepsItsWebhookSecret(t *testing.T) {
	f := newBotProtectionFixture(t)
	f.owner(context.Background())
	provider := domain.EmailProvider{Kind: domain.EmailProviderKindSendGrid, RateLimitPerMinute: 25, SendGrid: &domain.SendGridSettings{},
		Senders: []domain.EmailSender{{ID: "s", Email: "hello@example.com", Name: "Hello", IsDefault: true}}}
	stored := provider
	stored.SendGrid = &domain.SendGridSettings{APIKey: "stored-key"}
	workspace := botProtectionWorkspace(t, "")
	workspace.Integrations = append(workspace.Integrations, domain.Integration{ID: "mail", Name: "Mail", Type: domain.IntegrationTypeEmail,
		EmailProvider: stored, EncryptedWebhookSecret: "cipher"})
	f.repo.EXPECT().GetByID(gomock.Any(), botProtectionWorkspaceID).Return(workspace, nil)
	f.repo.EXPECT().Update(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, saved *domain.Workspace) error {
		assert.Equal(t, "Renamed", saved.GetIntegrationByID("mail").Name)
		assert.Equal(t, "cipher", saved.GetIntegrationByID("mail").EncryptedWebhookSecret)
		return nil
	})
	require.NoError(t, f.service.UpdateIntegration(context.Background(), domain.UpdateIntegrationRequest{
		WorkspaceID: botProtectionWorkspaceID, IntegrationID: "mail", Name: "Renamed", Provider: provider,
	}))
}

func TestUpdatingAWebhookSecretIsChecked(t *testing.T) {
	provider := func() domain.EmailProvider {
		return domain.EmailProvider{Kind: domain.EmailProviderKindMailgun, RateLimitPerMinute: 25, Mailgun: &domain.MailgunSettings{Domain: "example.com", APIKey: "key"},
			Senders: []domain.EmailSender{{ID: "s", Email: "hello@example.com", Name: "Hello", IsDefault: true}}}
	}
	for name, tt := range map[string]struct {
		stored        domain.EmailProvider
		secret, given string
		refused       bool
		audited       bool
	}{
		"the same secret":                       {stored: provider(), secret: "signing-key", given: " signing-key "},
		"no secret":                             {stored: provider(), secret: "signing-key"},
		"another secret":                        {stored: provider(), secret: "signing-key", given: "another-key", audited: true},
		"a first provider, without its secret":  {refused: true},
		"a first provider, with its secret":     {given: "signing-key", audited: true},
		"an integration of before, without one": {stored: provider()},
	} {
		t.Run(name, func(t *testing.T) {
			f := newBotProtectionFixture(t)
			record := domain.NewAuditRecord("", "", "")
			ctx := domain.WithAuditRecord(context.Background(), record)
			f.owner(ctx)
			workspace := botProtectionWorkspace(t, "")
			workspace.Integrations = append(workspace.Integrations, domain.Integration{ID: "mail", Name: "Mail", Type: domain.IntegrationTypeEmail,
				EmailProvider: tt.stored, WebhookSecret: tt.secret})
			f.repo.EXPECT().GetByID(gomock.Any(), botProtectionWorkspaceID).Return(workspace, nil)
			if !tt.refused {
				f.repo.EXPECT().Update(gomock.Any(), gomock.Any()).Return(nil)
			}
			err := f.service.UpdateIntegration(ctx, domain.UpdateIntegrationRequest{
				WorkspaceID: botProtectionWorkspaceID, IntegrationID: "mail", Name: "Mail", Provider: provider(), WebhookSecret: tt.given,
			})
			if tt.refused {
				require.ErrorContains(t, err, "webhook_secret is required")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.audited, record.HasMetadata("webhook_secret_changed"))
		})
	}
}
