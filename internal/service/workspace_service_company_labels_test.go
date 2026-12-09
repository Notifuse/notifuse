package service

import (
	"context"
	"errors"
	"testing"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	pkgmocks "github.com/Notifuse/notifuse/pkg/mocks"
)

func TestWorkspaceService_SetCompanyCustomFieldLabels(t *testing.T) {
	ctx := context.Background()
	labels := map[string]string{"custom_string_1": "Sector"}

	setup := func(t *testing.T, uw *domain.UserWorkspace) (*WorkspaceService, *mocks.MockWorkspaceRepository) {
		ctrl := gomock.NewController(t)
		repo := mocks.NewMockWorkspaceRepository(ctrl)
		auth := mocks.NewMockAuthService(ctrl)
		auth.EXPECT().RequireCompliantRootSession(gomock.Any()).Return(nil).AnyTimes()
		auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), "ws").Return(ctx, &domain.User{ID: "u"}, uw, nil).AnyTimes()
		log := pkgmocks.NewMockLogger(ctrl)
		log.EXPECT().WithField(gomock.Any(), gomock.Any()).Return(log).AnyTimes()
		log.EXPECT().Error(gomock.Any()).AnyTimes()
		s := NewWorkspaceService(repo, mocks.NewMockUserRepository(ctrl), mocks.NewMockTaskRepository(ctrl), log,
			mocks.NewMockUserServiceInterface(ctrl), auth, pkgmocks.NewMockMailer(ctrl), &config.Config{RootEmail: "root@example.com"},
			mocks.NewMockContactService(ctrl), mocks.NewMockListService(ctrl), mocks.NewMockContactListService(ctrl),
			mocks.NewMockTemplateService(ctrl), mocks.NewMockWebhookRegistrationService(ctrl), "secret_key",
			&SupabaseService{}, &DNSVerificationService{}, &BlogService{}, fullyLicensedProvider(ctrl), WorkspaceInvitationAuth{})
		return s, repo
	}
	owner := &domain.UserWorkspace{UserID: "u", WorkspaceID: "ws", Role: "owner"}

	t.Run("writes the labels alone, never the whole settings", func(t *testing.T) {
		s, repo := setup(t, owner)
		repo.EXPECT().GetByID(gomock.Any(), "ws").Return(&domain.Workspace{ID: "ws", Name: "WS"}, nil)
		repo.EXPECT().SetCompanyCustomFieldLabels(gomock.Any(), "ws", labels).Return(nil)
		repo.EXPECT().Update(gomock.Any(), gomock.Any()).Times(0)
		require.NoError(t, s.SetCompanyCustomFieldLabels(ctx, "ws", labels))
	})

	t.Run("an empty map removes them", func(t *testing.T) {
		s, repo := setup(t, owner)
		repo.EXPECT().GetByID(gomock.Any(), "ws").Return(&domain.Workspace{ID: "ws"}, nil)
		repo.EXPECT().SetCompanyCustomFieldLabels(gomock.Any(), "ws", map[string]string{}).Return(nil)
		require.NoError(t, s.SetCompanyCustomFieldLabels(ctx, "ws", map[string]string{}))
	})

	t.Run("needs workspace:write", func(t *testing.T) {
		s, _ := setup(t, &domain.UserWorkspace{UserID: "u", WorkspaceID: "ws", Role: "member", Permissions: domain.UserPermissions{}})
		var permErr *domain.PermissionError
		assert.ErrorAs(t, s.SetCompanyCustomFieldLabels(ctx, "ws", labels), &permErr)
	})

	t.Run("refuses an unknown field or an empty label before writing", func(t *testing.T) {
		s, _ := setup(t, owner)
		var v domain.ValidationError
		assert.ErrorAs(t, s.SetCompanyCustomFieldLabels(ctx, "ws", map[string]string{"industry": "x"}), &v)
		assert.ErrorAs(t, s.SetCompanyCustomFieldLabels(ctx, "ws", map[string]string{"custom_string_1": ""}), &v)
	})

	t.Run("a write error is returned", func(t *testing.T) {
		s, repo := setup(t, owner)
		repo.EXPECT().GetByID(gomock.Any(), "ws").Return(&domain.Workspace{ID: "ws"}, nil)
		repo.EXPECT().SetCompanyCustomFieldLabels(gomock.Any(), "ws", labels).Return(errors.New("boom"))
		assert.ErrorContains(t, s.SetCompanyCustomFieldLabels(ctx, "ws", labels), "boom")
	})
}
