package service

import (
	"context"
	"testing"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

// Only an owner sends invitations, so only an owner, or a root user, cancels them.
func TestWorkspaceService_DeleteInvitationNeedsOwner(t *testing.T) {
	for name, tc := range map[string]struct {
		email      string
		userType   domain.UserType
		membership *domain.UserWorkspace
		lookup     error
		allowed    bool
	}{
		"owner":                        {email: "owner@example.com", membership: &domain.UserWorkspace{Role: "owner"}, allowed: true},
		"member with every right":      {email: "member@example.com", membership: &domain.UserWorkspace{Role: "member", Permissions: domain.UserPermissions{domain.PermissionResourceWorkspace: {Read: true, Write: true}}}},
		"stranger":                     {email: "stranger@example.com", lookup: domain.ErrUserNotInWorkspace},
		"root user without a seat":     {email: "root@example.com", lookup: domain.ErrUserNotInWorkspace, allowed: true},
		"root user seated as a member": {email: "root@example.com", membership: &domain.UserWorkspace{Role: "member"}, allowed: true},
		"API key at root's address":    {email: "root@example.com", userType: domain.UserTypeAPIKey, membership: &domain.UserWorkspace{Role: "member"}},
	} {
		t.Run(name, func(t *testing.T) {
			userType := tc.userType
			if userType == "" {
				userType = domain.UserTypeUser
			}
			f := newAcceptInvitationFixture(t, 0)
			f.auth.EXPECT().AuthenticateUserFromContext(gomock.Any()).Return(&domain.User{ID: "u1", Email: tc.email, Type: userType}, nil)
			f.auth.EXPECT().RequireCompliantRootSession(gomock.Any()).Return(nil).AnyTimes()
			f.repo.EXPECT().GetInvitationByID(gomock.Any(), "inv-1").Return(&domain.WorkspaceInvitation{ID: "inv-1", WorkspaceID: "ws1"}, nil)
			f.repo.EXPECT().GetUserWorkspace(gomock.Any(), "u1", "ws1").Return(tc.membership, tc.lookup)
			if tc.allowed {
				f.repo.EXPECT().DeleteInvitation(gomock.Any(), "inv-1").Return(nil)
			}

			err := f.service.DeleteInvitation(context.Background(), "inv-1")
			if tc.allowed {
				require.NoError(t, err)
				return
			}
			var unauthorized *domain.ErrUnauthorized
			assert.ErrorAs(t, err, &unauthorized)
		})
	}
}
