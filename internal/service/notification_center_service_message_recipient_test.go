package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	"github.com/Notifuse/notifuse/pkg/crypto"
	pkgmocks "github.com/Notifuse/notifuse/pkg/mocks"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// messageRecipientFixture is the notification center of a workspace with a public and a
// private list, and a message sent to an address its contact has left since.
type messageRecipientFixture struct {
	service      *NotificationCenterService
	contacts     *mocks.MockContactRepository
	messages     *mocks.MockMessageHistoryRepository
	contactLists *mocks.MockContactListRepository
	email, hmac  string
}

const (
	recipientWorkspace = "workspace-123"
	recipientContactID = "0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"
)

func newMessageRecipientFixture(t *testing.T) *messageRecipientFixture {
	ctrl := gomock.NewController(t)
	f := &messageRecipientFixture{
		contacts:     mocks.NewMockContactRepository(ctrl),
		messages:     mocks.NewMockMessageHistoryRepository(ctrl),
		contactLists: mocks.NewMockContactListRepository(ctrl),
		email:        "left@example.com",
	}
	f.hmac = crypto.ComputeHMAC256([]byte(f.email), "test-secret-key")

	workspaces := mocks.NewMockWorkspaceRepository(ctrl)
	workspaces.EXPECT().GetByID(gomock.Any(), recipientWorkspace).Return(&domain.Workspace{
		ID:       recipientWorkspace,
		Settings: domain.WorkspaceSettings{SecretKey: "test-secret-key", LogoURL: "https://example.com/logo.png"},
	}, nil).AnyTimes()

	gone := time.Now()
	lists := mocks.NewMockListRepository(ctrl)
	lists.EXPECT().GetLists(gomock.Any(), recipientWorkspace).Return([]*domain.List{
		{ID: "public", Name: "Newsletter", IsPublic: true},
		{ID: "private", Name: "Customers"},
		{ID: "deleted", Name: "Old", IsPublic: true, DeletedAt: &gone},
	}, nil).AnyTimes()

	log := pkgmocks.NewMockLogger(ctrl)
	log.EXPECT().WithField(gomock.Any(), gomock.Any()).Return(log).AnyTimes()
	log.EXPECT().Error(gomock.Any()).AnyTimes()

	f.service = NewNotificationCenterService(f.contacts, workspaces, lists, f.messages, f.contactLists, log)
	return f
}

func (f *messageRecipientFixture) nobodyHoldsTheAddress() {
	f.contacts.EXPECT().GetContactByEmail(gomock.Any(), recipientWorkspace, f.email).
		Return(nil, errors.New("contact not found"))
}

func (f *messageRecipientFixture) holder() {
	f.contacts.EXPECT().GetContactByEmail(gomock.Any(), recipientWorkspace, f.email).
		Return(&domain.Contact{ID: "0190a1b2-0000-7000-8000-000000000001", Email: f.email}, nil)
}

func (f *messageRecipientFixture) sentTo(messageID, contactID, listID string) {
	f.messages.EXPECT().GetRenamedRecipient(gomock.Any(), recipientWorkspace, messageID, f.email).
		Return(contactID, listID, nil)
}

func (f *messageRecipientFixture) row(listID string, row *domain.ContactList, err error) {
	f.contactLists.EXPECT().GetContactListByIDs(gomock.Any(), recipientWorkspace, recipientContactID, listID).
		Return(row, err)
}

// The message of an unsubscribe link was sent to a contact that has changed its email
// since. The page is told the list of that message, and whether that contact can still be
// unsubscribed from it, and nothing else about the contact.
func TestGetContactPreferencesTellsTheListOfAMessageSentToARenamedContact(t *testing.T) {
	notFound := &domain.ErrContactListNotFound{Message: "contact list not found"}

	statuses := []struct {
		name string
		row  *domain.ContactList
		err  error
		can  bool
	}{
		{"active", &domain.ContactList{Status: domain.ContactListStatusActive}, nil, true},
		{"pending", &domain.ContactList{Status: domain.ContactListStatusPending}, nil, true},
		{"no row, or a removed one", nil, notFound, true},
		{"unsubscribed", &domain.ContactList{Status: domain.ContactListStatusUnsubscribed}, nil, false},
		{"bounced", &domain.ContactList{Status: domain.ContactListStatusBounced}, nil, false},
		{"complained", &domain.ContactList{Status: domain.ContactListStatusComplained}, nil, false},
		{"empty status", &domain.ContactList{}, nil, false},
		{"unknown status", &domain.ContactList{Status: "paused"}, nil, false},
		{"row not read", nil, errors.New("connection refused"), false},
	}
	for _, tc := range statuses {
		t.Run("nobody holds the address, recipient "+tc.name, func(t *testing.T) {
			f := newMessageRecipientFixture(t)
			f.nobodyHoldsTheAddress()
			f.sentTo("msg-1", recipientContactID, "private")
			f.row("private", tc.row, tc.err)

			resp, err := f.service.GetContactPreferences(context.Background(), recipientWorkspace, f.email, f.hmac, "msg-1")
			if tc.row == nil && tc.err != notFound {
				require.Error(t, err)
				assert.Contains(t, err.Error(), "contact not found", "the page answers as it does for an address nobody holds")
				return
			}
			require.NoError(t, err)

			assert.Equal(t, &domain.ContactPreferencesResponse{
				MessageRecipient: &domain.MessageRecipientList{ListID: "private", CanUnsubscribe: tc.can},
			}, resp, "nothing of the workspace or of the contact, and no name for a private list")
		})
	}

	t.Run("a public list is named", func(t *testing.T) {
		f := newMessageRecipientFixture(t)
		f.nobodyHoldsTheAddress()
		f.sentTo("msg-1", recipientContactID, "public")
		f.row("public", &domain.ContactList{Status: domain.ContactListStatusActive}, nil)

		resp, err := f.service.GetContactPreferences(context.Background(), recipientWorkspace, f.email, f.hmac, "msg-1")
		require.NoError(t, err)
		assert.Equal(t, &domain.MessageRecipientList{ListID: "public", ListName: "Newsletter", CanUnsubscribe: true}, resp.MessageRecipient)
	})

	t.Run("another contact holds the address: its preferences, and the list of the message", func(t *testing.T) {
		f := newMessageRecipientFixture(t)
		f.holder()
		f.sentTo("msg-1", recipientContactID, "private")
		f.row("private", &domain.ContactList{Status: domain.ContactListStatusPending}, nil)

		resp, err := f.service.GetContactPreferences(context.Background(), recipientWorkspace, f.email, f.hmac, "msg-1")
		require.NoError(t, err)
		require.NotNil(t, resp.Contact)
		assert.Equal(t, f.email, resp.Contact.Email)
		assert.Equal(t, "https://example.com/logo.png", resp.LogoURL)
		assert.Equal(t, &domain.MessageRecipientList{ListID: "private", CanUnsubscribe: true}, resp.MessageRecipient)
	})

	absent := []struct {
		name      string
		messageID string
		setup     func(f *messageRecipientFixture)
	}{
		{"no message in the link", "", func(f *messageRecipientFixture) {}},
		{"the message was sent to the holder, to nobody known, or for no list", "msg-1", func(f *messageRecipientFixture) {
			f.sentTo("msg-1", "", "")
		}},
		{"the list of the message was deleted", "msg-1", func(f *messageRecipientFixture) {
			f.sentTo("msg-1", recipientContactID, "deleted")
		}},
		{"the list of the message is unknown", "msg-1", func(f *messageRecipientFixture) {
			f.sentTo("msg-1", recipientContactID, "gone")
		}},
		{"the message is not read", "msg-1", func(f *messageRecipientFixture) {
			f.messages.EXPECT().GetRenamedRecipient(gomock.Any(), recipientWorkspace, "msg-1", f.email).
				Return("", "", errors.New("connection refused"))
		}},
	}
	for _, tc := range absent {
		t.Run("nobody holds the address, "+tc.name+": contact not found", func(t *testing.T) {
			f := newMessageRecipientFixture(t)
			f.nobodyHoldsTheAddress()
			tc.setup(f)

			_, err := f.service.GetContactPreferences(context.Background(), recipientWorkspace, f.email, f.hmac, tc.messageID)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "contact not found")
		})
		t.Run("a holder, "+tc.name+": its preferences alone", func(t *testing.T) {
			f := newMessageRecipientFixture(t)
			f.holder()
			tc.setup(f)

			resp, err := f.service.GetContactPreferences(context.Background(), recipientWorkspace, f.email, f.hmac, tc.messageID)
			require.NoError(t, err)
			assert.NotNil(t, resp.Contact)
			assert.Nil(t, resp.MessageRecipient)
		})
	}

	t.Run("a link that is not signed for the address reads nothing", func(t *testing.T) {
		f := newMessageRecipientFixture(t)

		_, err := f.service.GetContactPreferences(context.Background(), recipientWorkspace, f.email, "forged", "msg-1")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid email verification")
	})
}
