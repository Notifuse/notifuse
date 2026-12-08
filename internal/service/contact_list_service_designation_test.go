package service

import (
	"context"
	"testing"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Every method of the service that takes a contact reads and writes its rows by the
// contact's id when the request gives one, whatever email the contact holds.
func TestContactListServiceActsOnTheContactItsIDDesignates(t *testing.T) {
	ctx := context.Background()
	const ws, listID = "workspace123", "list123"
	stored := &domain.Contact{ID: designatedID, Email: "now@example.com"}
	byID := domain.ContactDesignation{ContactID: designatedID}
	both := domain.ContactDesignation{ContactID: designatedID, Email: "now@example.com"}

	calls := []struct {
		name string
		// expect sets what the repository is asked once the contact is designated.
		expect func(repo *mocks.MockContactListRepository)
		call   func(s *ContactListService, d domain.ContactDesignation) error
	}{
		{
			name: "GetContactListByIDs",
			expect: func(repo *mocks.MockContactListRepository) {
				repo.EXPECT().GetContactListByIDs(gomock.Any(), ws, designatedID, listID).
					Return(&domain.ContactList{ContactID: designatedID, Email: "now@example.com", ListID: listID}, nil)
			},
			call: func(s *ContactListService, d domain.ContactDesignation) error {
				_, err := s.GetContactListByIDs(ctx, ws, d, listID)
				return err
			},
		},
		{
			name: "GetListsByContact",
			expect: func(repo *mocks.MockContactListRepository) {
				// No read of the contact by an email: the id designated it.
				repo.EXPECT().GetListsByEmail(gomock.Any(), ws, designatedID).Return([]*domain.ContactList{}, nil)
			},
			call: func(s *ContactListService, d domain.ContactDesignation) error {
				_, err := s.GetListsByContact(ctx, ws, d)
				return err
			},
		},
		{
			name: "UpdateContactListStatus",
			expect: func(repo *mocks.MockContactListRepository) {
				repo.EXPECT().GetContactListByIDs(gomock.Any(), ws, designatedID, listID).
					Return(&domain.ContactList{ContactID: designatedID, ListID: listID, Status: domain.ContactListStatusActive}, nil)
				repo.EXPECT().UpdateContactListStatus(gomock.Any(), ws, designatedID, listID, domain.ContactListStatusUnsubscribed).Return(nil)
			},
			call: func(s *ContactListService, d domain.ContactDesignation) error {
				_, err := s.UpdateContactListStatus(ctx, ws, d, listID, domain.ContactListStatusUnsubscribed, false)
				return err
			},
		},
		{
			name: "UpdateContactListStatus, resubscribe",
			expect: func(repo *mocks.MockContactListRepository) {
				repo.EXPECT().GetContactListByIDs(gomock.Any(), ws, designatedID, listID).
					Return(&domain.ContactList{ContactID: designatedID, ListID: listID, Status: domain.ContactListStatusUnsubscribed}, nil)
				repo.EXPECT().ResubscribeContactToList(gomock.Any(), ws,
					&domain.ContactList{ContactID: designatedID, ListID: listID, Status: domain.ContactListStatusActive}, false).
					Return(true, nil)
			},
			call: func(s *ContactListService, d domain.ContactDesignation) error {
				_, err := s.UpdateContactListStatus(ctx, ws, d, listID, domain.ContactListStatusActive, true)
				return err
			},
		},
		{
			name: "RemoveContactFromList",
			expect: func(repo *mocks.MockContactListRepository) {
				repo.EXPECT().RemoveContactFromList(gomock.Any(), ws, designatedID, listID).Return(nil)
			},
			call: func(s *ContactListService, d domain.ContactDesignation) error {
				return s.RemoveContactFromList(ctx, ws, d, listID)
			},
		},
	}

	for _, tc := range calls {
		for name, designation := range map[string]domain.ContactDesignation{"by its id": byID, "by its id and the email it holds": both} {
			t.Run(tc.name+" "+name, func(t *testing.T) {
				repo, auth, contacts, _, service, _ := setupTest(t)
				auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), ws).Return(ctx, &domain.User{Type: domain.UserTypeAPIKey}, contactListFullAccess(), nil)
				contacts.EXPECT().GetContactByID(gomock.Any(), ws, designatedID).Return(stored, nil)
				tc.expect(repo)

				require.NoError(t, tc.call(service, designation))
			})
		}

		t.Run(tc.name+" by an id that designates nobody: not found, and nothing read or written", func(t *testing.T) {
			_, auth, contacts, _, service, _ := setupTest(t)
			auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), ws).Return(ctx, &domain.User{}, contactListFullAccess(), nil)
			contacts.EXPECT().GetContactByID(gomock.Any(), ws, designatedID).Return(nil, domain.ErrContactNotFound)

			require.ErrorIs(t, tc.call(service, both), domain.ErrContactNotFound)
		})

		t.Run(tc.name+" by an id and an email its contact left: a conflict, and nothing read or written", func(t *testing.T) {
			_, auth, contacts, _, service, _ := setupTest(t)
			auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), ws).Return(ctx, &domain.User{}, contactListFullAccess(), nil)
			contacts.EXPECT().GetContactByID(gomock.Any(), ws, designatedID).Return(stored, nil)

			err := tc.call(service, domain.ContactDesignation{ContactID: designatedID, Email: "before@example.com"})
			var conflict *domain.ErrContactIdentityConflict
			require.ErrorAs(t, err, &conflict)
			assert.True(t, conflict.RenameRefused)
		})
	}
}
