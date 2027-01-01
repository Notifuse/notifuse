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

func TestSendingStatusIsForWhoManagesOrFollowsTheEmails(t *testing.T) {
	ctx, down := context.Background(), errors.New("connection refused")
	for name, tt := range map[string]struct {
		permissions domain.UserPermissions
		allowed     bool
	}{
		"settings":   {domain.UserPermissions{domain.PermissionResourceWorkspace: {Read: true}}, true},
		"broadcasts": {domain.UserPermissions{domain.PermissionResourceBroadcasts: {Read: true}}, true},
		"contacts":   {domain.UserPermissions{domain.PermissionResourceContacts: {Read: true, Write: true}}, false},
		"nothing":    {nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			auth, workspaces := mocks.NewMockAuthService(ctrl), mocks.NewMockWorkspaceRepository(ctrl)
			auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), "ws1").Return(ctx, &domain.User{ID: "u"},
				&domain.UserWorkspace{UserID: "u", WorkspaceID: "ws1", Role: "member", Permissions: tt.permissions}, nil)
			if tt.allowed {
				workspaces.EXPECT().GetByID(ctx, "ws1").Return(&domain.Workspace{ID: "ws1"}, nil)
			}
			_, err := NewSendingStatusService(mocks.NewMockSendingStatusStore(ctrl), workspaces, auth).GetSendingStatus(ctx, "ws1")
			if tt.allowed {
				require.NoError(t, err)
				return
			}
			var denied *domain.PermissionError
			assert.ErrorAs(t, err, &denied)
		})
	}

	ctrl := gomock.NewController(t)
	auth, workspaces := mocks.NewMockAuthService(ctrl), mocks.NewMockWorkspaceRepository(ctrl)
	service := NewSendingStatusService(nil, workspaces, auth)
	_, err := service.GetSendingStatus(ctx, "")
	assert.ErrorContains(t, err, "workspace_id is required")
	auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), "ws1").Return(ctx, nil, nil, down)
	_, err = service.GetSendingStatus(ctx, "ws1")
	assert.ErrorIs(t, err, down)
	auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), "ws1").Return(ctx, &domain.User{ID: "u"}, &domain.UserWorkspace{Role: "owner"}, nil)
	workspaces.EXPECT().GetByID(ctx, "ws1").Return(nil, down)
	_, err = service.GetSendingStatus(ctx, "ws1")
	assert.ErrorIs(t, err, down)
}
