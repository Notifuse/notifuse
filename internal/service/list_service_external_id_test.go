package service

import (
	"context"
	"testing"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

// external_id is unique among contacts: only the workspace's own calls (a bearer token) may
// set it. A public form needs no credential, so a visitor could otherwise take another
// contact's external_id first and make the workspace's later writes for it fail.
func TestListService_SubscribeToLists_ExternalIDOnlyFromTheWorkspace(t *testing.T) {
	const workspaceID = "workspace123"
	const email = "new@example.com"

	cases := []struct {
		name   string
		bearer bool
		want   *domain.NullableString
	}{
		{name: "public form drops it", want: nil},
		{name: "API key keeps it", bearer: true, want: &domain.NullableString{String: "user-42"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			defer ctrl.Finish()
			svc, m := newListConsentService(ctrl)

			m.workspaceRepo.EXPECT().GetByID(gomock.Any(), workspaceID).Return(&domain.Workspace{ID: workspaceID, Settings: domain.WorkspaceSettings{SecretKey: "k"}}, nil)
			if tc.bearer {
				m.auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(context.Background(), &domain.User{ID: "u", Type: domain.UserTypeAPIKey}, &domain.UserWorkspace{
					UserID: "u", WorkspaceID: workspaceID, Role: "member",
					Permissions: domain.UserPermissions{domain.PermissionResourceLists: {Read: true, Write: true}},
				}, nil)
			} else {
				m.contactRepo.EXPECT().GetContactByEmail(gomock.Any(), workspaceID, email).Return(nil, nil)
			}

			var upserted *domain.Contact
			m.contactRepo.EXPECT().UpsertContact(gomock.Any(), workspaceID, gomock.Any()).DoAndReturn(func(_ context.Context, _ string, c *domain.Contact) (bool, error) {
				copied := *c
				upserted = &copied
				return true, nil
			})
			m.repo.EXPECT().GetLists(gomock.Any(), workspaceID).Return([]*domain.List{{ID: "list1", Name: "News", IsPublic: true}}, nil)
			m.contactList.EXPECT().GetContactListIncludingRemoved(gomock.Any(), workspaceID, email, "list1").Return(nil, &domain.ErrContactListNotFound{Message: "not found"}).Times(2)
			m.contactList.EXPECT().GetOptOutsRestoredOnInsert(gomock.Any(), workspaceID, email, []string{"list1"}).Return(nil, nil)
			m.contactList.EXPECT().AddContactToList(gomock.Any(), workspaceID, gomock.Any()).Return(nil)

			err := svc.SubscribeToLists(context.Background(), &domain.SubscribeToListsRequest{
				WorkspaceID: workspaceID,
				Contact:     domain.Contact{Email: email, ExternalID: &domain.NullableString{String: "user-42"}},
				ListIDs:     []string{"list1"},
			}, tc.bearer)
			require.NoError(t, err)
			require.NotNil(t, upserted)
			assert.Equal(t, tc.want, upserted.ExternalID)
		})
	}
}
