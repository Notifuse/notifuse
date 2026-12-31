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
		{"no chain", chained(), "main", false},
		{"another integration", chained("backup"), "t1", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newBotProtectionFixture(t)
			f.owner(context.Background())
			f.repo.EXPECT().GetByID(gomock.Any(), botProtectionWorkspaceID).Return(tt.workspace, nil)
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
	sendGrid := func(key string) domain.EmailProvider {
		return domain.EmailProvider{Kind: domain.EmailProviderKindSendGrid, RateLimitPerMinute: 25, SendGrid: &domain.SendGridSettings{APIKey: key},
			Senders: []domain.EmailSender{{ID: "s", Email: "hello@example.com", Name: "Hello", IsDefault: true}}}
	}
	postmark := sendGrid("")
	postmark.Kind, postmark.SendGrid, postmark.Postmark = domain.EmailProviderKindPostmark, nil, &domain.PostmarkSettings{ServerToken: "token"}
	for name, tt := range map[string]struct {
		provider domain.EmailProvider
		want     string
	}{
		"same provider":    {sendGrid(""), "cipher"},
		"another provider": {postmark, ""},
	} {
		t.Run(name, func(t *testing.T) {
			f := newBotProtectionFixture(t)
			f.owner(context.Background())
			workspace := botProtectionWorkspace(t, "")
			workspace.Integrations = append(workspace.Integrations, domain.Integration{ID: "mail", Name: "Mail", Type: domain.IntegrationTypeEmail,
				EmailProvider: sendGrid("stored-key"), EncryptedWebhookSecret: "cipher"})
			f.repo.EXPECT().GetByID(gomock.Any(), botProtectionWorkspaceID).Return(workspace, nil).AnyTimes()
			var saved *domain.Workspace
			f.repo.EXPECT().Update(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, ws *domain.Workspace) error {
				saved = ws
				return nil
			})
			require.NoError(t, f.service.UpdateIntegration(context.Background(), domain.UpdateIntegrationRequest{
				WorkspaceID: botProtectionWorkspaceID, IntegrationID: "mail", Name: "Renamed", Provider: tt.provider,
			}))
			assert.Equal(t, tt.want, saved.GetIntegrationByID("mail").EncryptedWebhookSecret)
		})
	}
}
