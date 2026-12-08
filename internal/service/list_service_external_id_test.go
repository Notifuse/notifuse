package service

import (
	"context"
	"testing"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

// A contact is designated by its id, its email or its external_id, and the email of a contact
// found by its id or external_id changes. Only a workspace's own call that may write
// contacts has that power: a public form needs no credential, and a visitor could otherwise
// take over another contact, or take its external_id first. Every other caller designates
// the contact by its email alone.
func TestListService_SubscribeToLists_OnlyAContactWriterDesignatesByIDOrExternalID(t *testing.T) {
	const workspaceID = "workspace123"
	const email = "new@example.com"

	listsOnly := domain.UserPermissions{domain.PermissionResourceLists: {Read: true, Write: true}}
	listsAndContacts := domain.UserPermissions{
		domain.PermissionResourceLists:    {Read: true, Write: true},
		domain.PermissionResourceContacts: {Read: true, Write: true},
	}

	cases := []struct {
		name        string
		bearer      bool
		permissions domain.UserPermissions
		want        domain.ContactUpsertOptions
	}{
		{name: "a public form designates by email alone", want: domain.ContactUpsertOptions{EmailOnly: true}},
		{name: "an API key that cannot write contacts designates by email alone", bearer: true, permissions: listsOnly, want: domain.ContactUpsertOptions{EmailOnly: true}},
		{name: "an API key that writes contacts designates by any identifier", bearer: true, permissions: listsAndContacts, want: domain.ContactUpsertOptions{}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			defer ctrl.Finish()
			svc, m := newListConsentService(ctrl)

			m.workspaceRepo.EXPECT().GetByID(gomock.Any(), workspaceID).Return(&domain.Workspace{ID: workspaceID, Settings: domain.WorkspaceSettings{SecretKey: "k"}}, nil)
			if tc.bearer {
				m.auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(context.Background(), &domain.User{ID: "u", Type: domain.UserTypeAPIKey}, &domain.UserWorkspace{
					UserID: "u", WorkspaceID: workspaceID, Role: "member", Permissions: tc.permissions,
				}, nil)
			} else {
				m.contactRepo.EXPECT().GetContactByEmail(gomock.Any(), workspaceID, email).Return(nil, nil)
			}

			var got *domain.ContactUpsertOptions
			m.contactRepo.EXPECT().UpsertContact(gomock.Any(), workspaceID, gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, _ string, _ *domain.Contact, opts ...domain.ContactUpsertOption) (bool, error) {
				options := domain.ApplyContactUpsertOptions(opts...)
				got = &options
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
			require.NotNil(t, got)
			assert.Equal(t, tc.want, *got)
		})
	}
}
