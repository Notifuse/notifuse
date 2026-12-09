package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	pkgmocks "github.com/Notifuse/notifuse/pkg/mocks"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	undoHolderID  = "0190a1b2-0000-7000-8000-00000000000a"
	undoRenamedID = "0190a1b2-0000-7000-8000-00000000000b"
)

type undoFixture struct {
	svc         *ListService
	lists       *mocks.MockListRepository
	contactList *mocks.MockContactListRepository
	contacts    *mocks.MockContactRepository
	messages    *mocks.MockMessageHistoryRepository
	engagement  *mocks.MockContactEngagementRepository
}

func newUndoFixture(t *testing.T, workspace *domain.Workspace) *undoFixture {
	t.Helper()
	ctrl := gomock.NewController(t)
	f := &undoFixture{
		lists:       mocks.NewMockListRepository(ctrl),
		contactList: mocks.NewMockContactListRepository(ctrl),
		contacts:    mocks.NewMockContactRepository(ctrl),
		messages:    mocks.NewMockMessageHistoryRepository(ctrl),
		engagement:  mocks.NewMockContactEngagementRepository(ctrl),
	}
	workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	logger := pkgmocks.NewMockLogger(ctrl)
	logger.EXPECT().WithField(gomock.Any(), gomock.Any()).Return(logger).AnyTimes()
	logger.EXPECT().Warn(gomock.Any()).AnyTimes()
	logger.EXPECT().Info(gomock.Any()).AnyTimes()
	logger.EXPECT().Error(gomock.Any()).AnyTimes()
	f.svc = NewListService(f.lists, workspaceRepo, f.contactList, f.contacts, f.messages,
		mocks.NewMockAuthService(ctrl), mocks.NewMockEmailServiceInterface(ctrl), logger, "https://api.example.com", pkgmocks.NewMockCache(ctrl))
	f.svc.SetEngagementRecorder(NewEngagementRecorder(f.engagement, logger))
	workspaceRepo.EXPECT().GetByID(gomock.Any(), workspace.ID).Return(workspace, nil)
	return f
}

func TestListService_UnsubscribeFromListsWithResults_UndoTokens(t *testing.T) {
	ctx := context.Background()
	workspaceID := "ws123"
	secretKey := "test-secret-key"
	email := "alice@example.com"
	hmacSig := domain.ComputeEmailHMAC(email, secretKey)
	privateList := &domain.List{ID: "vip", Name: "VIP Members", IsPublic: false}
	workspace := &domain.Workspace{ID: workspaceID, Settings: domain.WorkspaceSettings{SecretKey: secretKey}}
	at := time.Date(2026, 12, 8, 10, 0, 0, 123456000, time.UTC)
	noRow := &domain.ErrContactListNotFound{Message: "not found"}

	newFixture := func(t *testing.T) *undoFixture {
		f := newUndoFixture(t, workspace)
		f.lists.EXPECT().GetLists(gomock.Any(), workspaceID).Return([]*domain.List{privateList}, nil)
		return f
	}
	request := func(messageID string) *domain.UnsubscribeFromListsRequest {
		return &domain.UnsubscribeFromListsRequest{WorkspaceID: workspaceID, Email: email, EmailHMAC: hmacSig, ListIDs: []string{"vip"}, MessageID: messageID}
	}

	t.Run("mints an undo token bound to the row and returns the list name only when the statement ended an active or pending row", func(t *testing.T) {
		f := newFixture(t)
		f.messages.EXPECT().GetRenamedRecipient(gomock.Any(), workspaceID, "msg-1", email).Return("", "", nil)
		f.contactList.EXPECT().UnsubscribeActiveOrPendingContactList(gomock.Any(), workspaceID, email, "vip").
			Return(&domain.ListUnsubscription{ContactID: undoHolderID, PreviousStatus: domain.ContactListStatusPending, At: at}, nil)
		f.messages.EXPECT().SetStatusesIfNotSet(gomock.Any(), workspaceID, gomock.Any()).Return(nil)

		results, err := f.svc.UnsubscribeFromListsWithResults(ctx, request("msg-1"), false)
		require.NoError(t, err)
		require.Len(t, results, 1)
		assert.Equal(t, "vip", results[0].ID)
		assert.Equal(t, "VIP Members", results[0].Name)
		rows, err := domain.VerifyResubscribeToken(secretKey, workspaceID, email, "vip", results[0].ResubscribeToken)
		require.NoError(t, err)
		assert.Equal(t, []domain.ListUnsubscription{{ContactID: undoHolderID, PreviousStatus: domain.ContactListStatusPending, At: at}}, rows)
	})

	t.Run("omits private list name and undo token when row was already unsubscribed or removed", func(t *testing.T) {
		f := newFixture(t)
		f.contactList.EXPECT().UnsubscribeActiveOrPendingContactList(gomock.Any(), workspaceID, email, "vip").Return(nil, nil)
		f.contactList.EXPECT().MarkContactListUnsubscribed(gomock.Any(), workspaceID, email, "vip", time.Time{}).Return(true, nil)

		results, err := f.svc.UnsubscribeFromListsWithResults(ctx, request(""), false)
		require.NoError(t, err)
		assert.Empty(t, results)
	})

	t.Run("omits undo token for non-member targeted by automation", func(t *testing.T) {
		f := newFixture(t)
		f.messages.EXPECT().GetRenamedRecipient(gomock.Any(), workspaceID, "msg-1", email).Return("", "", nil)
		f.contactList.EXPECT().UnsubscribeActiveOrPendingContactList(gomock.Any(), workspaceID, email, "vip").Return(nil, nil)
		f.contactList.EXPECT().MarkContactListUnsubscribed(gomock.Any(), workspaceID, email, "vip", time.Time{}).Return(false, nil)
		f.contactList.EXPECT().GetContactListIncludingRemoved(gomock.Any(), workspaceID, email, "vip").Return(nil, noRow)
		f.contacts.EXPECT().GetContactByEmail(gomock.Any(), workspaceID, email).Return(&domain.Contact{Email: email}, nil)
		f.messages.EXPECT().WasSentForList(gomock.Any(), workspaceID, "msg-1", email, "vip").Return(true, nil)
		f.contactList.EXPECT().AddContactToList(gomock.Any(), workspaceID, gomock.Any()).Return(nil)
		f.messages.EXPECT().SetStatusesIfNotSet(gomock.Any(), workspaceID, gomock.Any()).Return(nil)

		results, err := f.svc.UnsubscribeFromListsWithResults(ctx, request("msg-1"), false)
		require.NoError(t, err)
		assert.Empty(t, results)
	})

	for _, status := range []domain.ContactListStatus{domain.ContactListStatusBounced, domain.ContactListStatusComplained} {
		t.Run("omits undo token when row is "+string(status), func(t *testing.T) {
			f := newFixture(t)
			f.contactList.EXPECT().UnsubscribeActiveOrPendingContactList(gomock.Any(), workspaceID, email, "vip").Return(nil, nil)
			f.contactList.EXPECT().MarkContactListUnsubscribed(gomock.Any(), workspaceID, email, "vip", time.Time{}).Return(false, nil)
			f.contactList.EXPECT().GetContactListIncludingRemoved(gomock.Any(), workspaceID, email, "vip").
				Return(&domain.ContactList{Email: email, ListID: "vip", Status: status}, nil)

			results, err := f.svc.UnsubscribeFromListsWithResults(ctx, request(""), false)
			require.NoError(t, err)
			assert.Empty(t, results)
		})
	}

	// The message was sent to a contact that has since changed address, and its address
	// now belongs to somebody else. The link ends the row of both, for the list of the
	// message, and one token undoes both.
	t.Run("ends the row of the holder of the address and of the contact the message was sent to", func(t *testing.T) {
		f := newFixture(t)
		f.messages.EXPECT().GetRenamedRecipient(gomock.Any(), workspaceID, "msg-1", email).Return(undoRenamedID, "vip", nil)
		f.contactList.EXPECT().UnsubscribeActiveOrPendingContactList(gomock.Any(), workspaceID, email, "vip").
			Return(&domain.ListUnsubscription{ContactID: undoHolderID, PreviousStatus: domain.ContactListStatusActive, At: at}, nil)
		f.contactList.EXPECT().UnsubscribeActiveOrPendingContactList(gomock.Any(), workspaceID, undoRenamedID, "vip").
			Return(&domain.ListUnsubscription{ContactID: undoRenamedID, PreviousStatus: domain.ContactListStatusPending, At: at}, nil)
		f.messages.EXPECT().SetStatusesIfNotSet(gomock.Any(), workspaceID, gomock.Any()).Return(nil)

		results, err := f.svc.UnsubscribeFromListsWithResults(ctx, request("msg-1"), false)
		require.NoError(t, err)
		require.Len(t, results, 1)
		assert.Equal(t, "VIP Members", results[0].Name)
		rows, err := domain.VerifyResubscribeToken(secretKey, workspaceID, email, "vip", results[0].ResubscribeToken)
		require.NoError(t, err)
		require.Len(t, rows, 2)
		assert.Equal(t, undoHolderID, rows[0].ContactID)
		assert.Equal(t, undoRenamedID, rows[1].ContactID)
		assert.Equal(t, domain.ContactListStatusPending, rows[1].PreviousStatus)
	})

	// Nobody holds the address any more: only the contact the message was sent to is
	// reached. The page is not told the name of a private list it was not shown.
	t.Run("ends the row of the contact the message was sent to when nobody holds the address, without naming a private list", func(t *testing.T) {
		f := newFixture(t)
		f.messages.EXPECT().GetRenamedRecipient(gomock.Any(), workspaceID, "msg-1", email).Return(undoRenamedID, "vip", nil)
		// Target 1: nobody at the address.
		f.contactList.EXPECT().UnsubscribeActiveOrPendingContactList(gomock.Any(), workspaceID, email, "vip").Return(nil, nil)
		f.contactList.EXPECT().MarkContactListUnsubscribed(gomock.Any(), workspaceID, email, "vip", time.Time{}).Return(false, nil)
		f.contactList.EXPECT().GetContactListIncludingRemoved(gomock.Any(), workspaceID, email, "vip").Return(nil, noRow)
		f.contacts.EXPECT().GetContactByEmail(gomock.Any(), workspaceID, email).Return(nil, domain.ErrContactNotFound)
		// Target 2.
		f.contactList.EXPECT().UnsubscribeActiveOrPendingContactList(gomock.Any(), workspaceID, undoRenamedID, "vip").
			Return(&domain.ListUnsubscription{ContactID: undoRenamedID, PreviousStatus: domain.ContactListStatusActive, At: at}, nil)
		f.messages.EXPECT().SetStatusesIfNotSet(gomock.Any(), workspaceID, gomock.Any()).Return(nil)

		results, err := f.svc.UnsubscribeFromListsWithResults(ctx, request("msg-1"), false)
		require.NoError(t, err)
		require.Len(t, results, 1)
		assert.Equal(t, "vip", results[0].ID)
		assert.Empty(t, results[0].Name)
		assert.NotEmpty(t, results[0].ResubscribeToken)
	})

	// The holder of the address, whose row was just ended, changes address before the contact
	// the message was sent to is read: the read names the same contact, which is not ended a
	// second time, so the undo still finds its row as the unsubscribe left it.
	t.Run("does not end again the row of a holder that has changed address since", func(t *testing.T) {
		f := newFixture(t)
		gomock.InOrder(
			f.contactList.EXPECT().UnsubscribeActiveOrPendingContactList(gomock.Any(), workspaceID, email, "vip").
				Return(&domain.ListUnsubscription{ContactID: undoRenamedID, PreviousStatus: domain.ContactListStatusActive, At: at}, nil),
			f.messages.EXPECT().GetRenamedRecipient(gomock.Any(), workspaceID, "msg-1", email).Return(undoRenamedID, "vip", nil),
		)
		f.messages.EXPECT().SetStatusesIfNotSet(gomock.Any(), workspaceID, gomock.Any()).Return(nil)

		results, err := f.svc.UnsubscribeFromListsWithResults(ctx, request("msg-1"), false)
		require.NoError(t, err)
		require.Len(t, results, 1)
		rows, err := domain.VerifyResubscribeToken(secretKey, workspaceID, email, "vip", results[0].ResubscribeToken)
		require.NoError(t, err)
		require.Len(t, rows, 1)
		assert.Equal(t, undoRenamedID, rows[0].ContactID)
		assert.True(t, at.Equal(rows[0].At), "the undo finds the row as the unsubscribe left it")
	})

	// The contact the message was sent to has no row on its list (an automation writes to
	// contacts who are not members): the opt-out is written for it, by its id.
	t.Run("records the opt-out of a contact the message was sent to that has no row on its list", func(t *testing.T) {
		f := newFixture(t)
		f.messages.EXPECT().GetRenamedRecipient(gomock.Any(), workspaceID, "msg-1", email).Return(undoRenamedID, "vip", nil)
		f.contactList.EXPECT().MarkContactListUnsubscribed(gomock.Any(), workspaceID, email, "vip", time.Time{}).Return(true, nil)
		f.contactList.EXPECT().MarkContactListUnsubscribed(gomock.Any(), workspaceID, undoRenamedID, "vip", time.Time{}).Return(false, nil)
		f.contactList.EXPECT().GetContactListIncludingRemoved(gomock.Any(), workspaceID, undoRenamedID, "vip").Return(nil, noRow)
		f.contacts.EXPECT().GetContactByID(gomock.Any(), workspaceID, undoRenamedID).Return(&domain.Contact{ID: undoRenamedID, Email: "moved@example.com"}, nil)
		f.messages.EXPECT().WasSentForList(gomock.Any(), workspaceID, "msg-1", email, "vip").Return(true, nil)
		f.contactList.EXPECT().AddContactToList(gomock.Any(), workspaceID, gomock.Any()).DoAndReturn(func(_ context.Context, _ string, row *domain.ContactList) error {
			assert.Equal(t, undoRenamedID, row.ContactID)
			assert.Equal(t, domain.ContactListStatusUnsubscribed, row.Status)
			return nil
		})
		f.messages.EXPECT().SetStatusesIfNotSet(gomock.Any(), workspaceID, gomock.Any()).Return(nil)

		// The one-click POST: no undo.
		require.NoError(t, f.svc.UnsubscribeFromLists(ctx, request("msg-1"), false))
	})

	t.Run("the message was sent for another list: only the holder of the address is reached", func(t *testing.T) {
		f := newFixture(t)
		f.messages.EXPECT().GetRenamedRecipient(gomock.Any(), workspaceID, "msg-1", email).Return(undoRenamedID, "newsletter", nil)
		f.contactList.EXPECT().MarkContactListUnsubscribed(gomock.Any(), workspaceID, email, "vip", time.Time{}).Return(true, nil)
		f.messages.EXPECT().SetStatusesIfNotSet(gomock.Any(), workspaceID, gomock.Any()).Return(nil)

		require.NoError(t, f.svc.UnsubscribeFromLists(ctx, request("msg-1"), false))
	})

	t.Run("a contact deleted while its opt-out was being written records nothing", func(t *testing.T) {
		f := newFixture(t)
		f.messages.EXPECT().GetRenamedRecipient(gomock.Any(), workspaceID, "msg-1", email).Return("", "", nil)
		f.contactList.EXPECT().MarkContactListUnsubscribed(gomock.Any(), workspaceID, email, "vip", time.Time{}).Return(false, nil)
		f.contactList.EXPECT().GetContactListIncludingRemoved(gomock.Any(), workspaceID, email, "vip").Return(nil, noRow)
		f.contacts.EXPECT().GetContactByEmail(gomock.Any(), workspaceID, email).Return(&domain.Contact{Email: email}, nil)
		f.messages.EXPECT().WasSentForList(gomock.Any(), workspaceID, "msg-1", email, "vip").Return(true, nil)
		f.contactList.EXPECT().AddContactToList(gomock.Any(), workspaceID, gomock.Any()).Return(domain.ErrContactNotFound)
		// No SetStatusesIfNotSet: nothing was recorded.

		require.NoError(t, f.svc.UnsubscribeFromLists(ctx, request("msg-1"), false))
	})

	t.Run("failures are returned", func(t *testing.T) {
		f := newFixture(t)
		f.contactList.EXPECT().UnsubscribeActiveOrPendingContactList(gomock.Any(), workspaceID, email, "vip").
			Return(&domain.ListUnsubscription{ContactID: undoHolderID, PreviousStatus: domain.ContactListStatusActive, At: at}, nil)
		f.messages.EXPECT().GetRenamedRecipient(gomock.Any(), workspaceID, "msg-1", email).Return("", "", errors.New("boom"))
		_, err := f.svc.UnsubscribeFromListsWithResults(ctx, request("msg-1"), false)
		require.ErrorContains(t, err, "failed to unsubscribe from list")

		f = newFixture(t)
		f.contactList.EXPECT().UnsubscribeActiveOrPendingContactList(gomock.Any(), workspaceID, email, "vip").Return(nil, errors.New("boom"))
		_, err = f.svc.UnsubscribeFromListsWithResults(ctx, request(""), false)
		require.ErrorContains(t, err, "failed to unsubscribe from list")
	})
}

func TestListService_ResubscribeWithToken(t *testing.T) {
	ctx := context.Background()
	workspaceID := "ws123"
	secretKey := "test-secret-key"
	email := "alice@example.com"
	hmacSig := domain.ComputeEmailHMAC(email, secretKey)
	privateList := &domain.List{ID: "vip", Name: "VIP Members", IsPublic: false}
	workspace := &domain.Workspace{ID: workspaceID, Settings: domain.WorkspaceSettings{SecretKey: secretKey}}
	at := time.Date(2026, 12, 8, 10, 0, 0, 123456000, time.UTC)
	noRow := &domain.ErrContactListNotFound{Message: "not found"}

	mint := func(rows ...domain.ListUnsubscription) string {
		token, err := domain.MintResubscribeToken(secretKey, workspaceID, email, "vip", rows)
		require.NoError(t, err)
		return token
	}
	holderActive := domain.ListUnsubscription{ContactID: undoHolderID, PreviousStatus: domain.ContactListStatusActive, At: at}
	renamedPending := domain.ListUnsubscription{ContactID: undoRenamedID, PreviousStatus: domain.ContactListStatusPending, At: at.Add(time.Millisecond)}
	validToken := mint(holderActive)
	expiredToken, err := domain.MintResubscribeTokenAt(secretKey, workspaceID, email, "vip", []domain.ListUnsubscription{holderActive}, time.Now().UTC().Add(-2*time.Hour))
	require.NoError(t, err)

	request := func(listID, token string) *domain.ResubscribeRequest {
		return &domain.ResubscribeRequest{WorkspaceID: workspaceID, Email: email, EmailHMAC: hmacSig, ListID: listID, Token: token}
	}
	// The fixture of a private list, with the row the holder of the address has on it once
	// the undo is done.
	setupHolder := func(t *testing.T, row *domain.ContactList, err error) *undoFixture {
		f := newUndoFixture(t, workspace)
		f.lists.EXPECT().GetListByID(gomock.Any(), workspaceID, "vip").Return(privateList, nil).AnyTimes()
		f.contactList.EXPECT().GetContactListByIDs(gomock.Any(), workspaceID, email, "vip").Return(row, err).AnyTimes()
		return f
	}
	setup := func(t *testing.T) *undoFixture {
		return setupHolder(t, &domain.ContactList{ContactID: undoHolderID, ListID: "vip", Status: domain.ContactListStatusActive}, nil)
	}

	// The name of a private list is for its members. The undo of a link whose address is
	// held by nobody, or by a contact that is not on the list, restores the contact the
	// message was sent to and tells the page the list by its id alone.
	t.Run("a private list is named only to a holder of the address that is on it", func(t *testing.T) {
		for name, tc := range map[string]struct {
			row   *domain.ContactList
			err   error
			named bool
		}{
			"holder active":       {&domain.ContactList{Status: domain.ContactListStatusActive}, nil, true},
			"holder pending":      {&domain.ContactList{Status: domain.ContactListStatusPending}, nil, true},
			"holder unsubscribed": {&domain.ContactList{Status: domain.ContactListStatusUnsubscribed}, nil, false},
			"holder bounced":      {&domain.ContactList{Status: domain.ContactListStatusBounced}, nil, false},
			"holder complained":   {&domain.ContactList{Status: domain.ContactListStatusComplained}, nil, false},
			"empty status":        {&domain.ContactList{}, nil, false},
			"unknown status":      {&domain.ContactList{Status: "paused"}, nil, false},
			"no holder, no row":   {nil, noRow, false},
			"row not read":        {nil, errors.New("boom"), false},
		} {
			t.Run(name, func(t *testing.T) {
				f := setupHolder(t, tc.row, tc.err)
				f.contactList.EXPECT().RestoreUnsubscribedContactList(gomock.Any(), workspaceID, undoRenamedID, "vip", domain.ContactListStatusPending, renamedPending.At).Return(true, nil)

				cl, err := f.svc.ResubscribeWithToken(ctx, request("vip", mint(renamedPending)))
				require.NoError(t, err)
				assert.Equal(t, "vip", cl.ListID)
				if tc.named {
					assert.Equal(t, "VIP Members", cl.ListName)
				} else {
					assert.Empty(t, cl.ListName)
				}
			})
		}

		t.Run("a second click", func(t *testing.T) {
			f := setupHolder(t, nil, noRow)
			f.contactList.EXPECT().RestoreUnsubscribedContactList(gomock.Any(), workspaceID, undoRenamedID, "vip", domain.ContactListStatusPending, renamedPending.At).Return(false, nil)
			f.contactList.EXPECT().GetContactListIncludingRemoved(gomock.Any(), workspaceID, undoRenamedID, "vip").
				Return(&domain.ContactList{ContactID: undoRenamedID, ListID: "vip", Status: domain.ContactListStatusPending}, nil)

			cl, err := f.svc.ResubscribeWithToken(ctx, request("vip", mint(renamedPending)))
			require.NoError(t, err)
			assert.Empty(t, cl.ListName)
		})

		t.Run("a public list is always named", func(t *testing.T) {
			publicToken, err := domain.MintResubscribeToken(secretKey, workspaceID, email, "news", []domain.ListUnsubscription{renamedPending})
			require.NoError(t, err)
			f := newUndoFixture(t, workspace)
			f.lists.EXPECT().GetListByID(gomock.Any(), workspaceID, "news").Return(&domain.List{ID: "news", Name: "Newsletter", IsPublic: true}, nil)
			f.contactList.EXPECT().RestoreUnsubscribedContactList(gomock.Any(), workspaceID, undoRenamedID, "news", domain.ContactListStatusPending, renamedPending.At).Return(true, nil)

			cl, err := f.svc.ResubscribeWithToken(ctx, request("news", publicToken))
			require.NoError(t, err)
			assert.Equal(t, "Newsletter", cl.ListName)
		})
	})

	t.Run("puts the row of the token back to active, if nothing wrote it since, and records engagement", func(t *testing.T) {
		f := setup(t)
		f.contactList.EXPECT().RestoreUnsubscribedContactList(gomock.Any(), workspaceID, undoHolderID, "vip", domain.ContactListStatusActive, at).Return(true, nil)
		f.engagement.EXPECT().Touch(gomock.Any(), workspaceID, undoHolderID, gomock.Any()).Return(nil)

		cl, err := f.svc.ResubscribeWithToken(ctx, request("vip", validToken))
		require.NoError(t, err)
		assert.Equal(t, "vip", cl.ListID)
		assert.Equal(t, "VIP Members", cl.ListName)
		assert.Equal(t, domain.ContactListStatusActive, cl.Status)
		assert.Equal(t, email, cl.Email)
	})

	t.Run("a pending row goes back to pending, which is not engagement", func(t *testing.T) {
		f := setup(t)
		f.contactList.EXPECT().RestoreUnsubscribedContactList(gomock.Any(), workspaceID, undoRenamedID, "vip", domain.ContactListStatusPending, renamedPending.At).Return(true, nil)
		// No Touch expectation.

		cl, err := f.svc.ResubscribeWithToken(ctx, request("vip", mint(renamedPending)))
		require.NoError(t, err)
		assert.Equal(t, domain.ContactListStatusPending, cl.Status)
		assert.Equal(t, email, cl.Email, "the page is told the address of its link, not the contact's own")
	})

	t.Run("each row of the token goes back to its own status", func(t *testing.T) {
		f := setup(t)
		f.contactList.EXPECT().RestoreUnsubscribedContactList(gomock.Any(), workspaceID, undoHolderID, "vip", domain.ContactListStatusActive, at).Return(true, nil)
		f.contactList.EXPECT().RestoreUnsubscribedContactList(gomock.Any(), workspaceID, undoRenamedID, "vip", domain.ContactListStatusPending, renamedPending.At).Return(true, nil)
		f.engagement.EXPECT().Touch(gomock.Any(), workspaceID, undoHolderID, gomock.Any()).Return(nil)

		cl, err := f.svc.ResubscribeWithToken(ctx, request("vip", mint(holderActive, renamedPending)))
		require.NoError(t, err)
		assert.Equal(t, domain.ContactListStatusActive, cl.Status, "the status told is the first row's")
	})

	t.Run("one row kept by a later write does not hold the other back", func(t *testing.T) {
		f := setup(t)
		f.contactList.EXPECT().RestoreUnsubscribedContactList(gomock.Any(), workspaceID, undoHolderID, "vip", domain.ContactListStatusActive, at).Return(false, nil)
		f.contactList.EXPECT().RestoreUnsubscribedContactList(gomock.Any(), workspaceID, undoRenamedID, "vip", domain.ContactListStatusPending, renamedPending.At).Return(true, nil)

		cl, err := f.svc.ResubscribeWithToken(ctx, request("vip", mint(holderActive, renamedPending)))
		require.NoError(t, err)
		assert.Equal(t, domain.ContactListStatusPending, cl.Status)
	})

	t.Run("a second click finds the row already back and is not an error", func(t *testing.T) {
		f := setup(t)
		f.contactList.EXPECT().RestoreUnsubscribedContactList(gomock.Any(), workspaceID, undoHolderID, "vip", domain.ContactListStatusActive, at).Return(false, nil)
		f.contactList.EXPECT().GetContactListIncludingRemoved(gomock.Any(), workspaceID, undoHolderID, "vip").
			Return(&domain.ContactList{ContactID: undoHolderID, Email: "moved@example.com", ListID: "vip", Status: domain.ContactListStatusActive}, nil)
		// No Touch expectation: nothing was written.

		cl, err := f.svc.ResubscribeWithToken(ctx, request("vip", validToken))
		require.NoError(t, err)
		assert.Equal(t, domain.ContactListStatusActive, cl.Status)
		assert.Equal(t, email, cl.Email)
	})

	t.Run("refuses a row that is missing, removed, unsubscribed again, bounced or complained", func(t *testing.T) {
		removedAt := time.Now()
		for name, stored := range map[string]*domain.ContactList{
			"missing":            nil,
			"removed":            {ListID: "vip", Status: domain.ContactListStatusActive, DeletedAt: &removedAt},
			"unsubscribed again": {ListID: "vip", Status: domain.ContactListStatusUnsubscribed},
			"bounced":            {ListID: "vip", Status: domain.ContactListStatusBounced},
			"complained":         {ListID: "vip", Status: domain.ContactListStatusComplained},
			"pending":            {ListID: "vip", Status: domain.ContactListStatusPending},
		} {
			t.Run(name, func(t *testing.T) {
				f := setup(t)
				f.contactList.EXPECT().RestoreUnsubscribedContactList(gomock.Any(), workspaceID, undoHolderID, "vip", domain.ContactListStatusActive, at).Return(false, nil)
				if stored == nil {
					f.contactList.EXPECT().GetContactListIncludingRemoved(gomock.Any(), workspaceID, undoHolderID, "vip").Return(nil, noRow)
				} else {
					f.contactList.EXPECT().GetContactListIncludingRemoved(gomock.Any(), workspaceID, undoHolderID, "vip").Return(stored, nil)
				}
				_, err := f.svc.ResubscribeWithToken(ctx, request("vip", validToken))
				assert.ErrorIs(t, err, domain.ErrResubscribeNotAllowed)
			})
		}
	})

	// A token issued before 46 carries no row: it is bound to the address, so to the
	// contact that holds it, and puts its row back to active whenever it was written.
	t.Run("a token of an earlier release restores the row of the holder of the address", func(t *testing.T) {
		old, err := domain.MintAddressResubscribeTokenAt(secretKey, workspaceID, email, "vip", time.Now().UTC())
		require.NoError(t, err)
		f := setup(t)
		f.contactList.EXPECT().RestoreUnsubscribedContactList(gomock.Any(), workspaceID, email, "vip", domain.ContactListStatusActive, time.Time{}).Return(true, nil)
		f.engagement.EXPECT().Touch(gomock.Any(), workspaceID, email, gomock.Any()).Return(nil)

		cl, err := f.svc.ResubscribeWithToken(ctx, request("vip", old))
		require.NoError(t, err)
		assert.Equal(t, domain.ContactListStatusActive, cl.Status)
	})

	t.Run("rejects invalid email_hmac", func(t *testing.T) {
		f := setup(t)
		req := request("vip", validToken)
		req.EmailHMAC = "wrong-hmac"
		_, err := f.svc.ResubscribeWithToken(ctx, req)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid email verification")
	})

	t.Run("rejects expired token", func(t *testing.T) {
		f := setup(t)
		_, err := f.svc.ResubscribeWithToken(ctx, request("vip", expiredToken))
		assert.ErrorIs(t, err, domain.ErrResubscribeTokenExpired)
	})

	t.Run("rejects token used for a different list", func(t *testing.T) {
		f := setup(t)
		_, err := f.svc.ResubscribeWithToken(ctx, request("other-list", validToken))
		assert.ErrorIs(t, err, domain.ErrResubscribeTokenInvalid)
	})

	t.Run("failures are returned", func(t *testing.T) {
		f := setup(t)
		f.contactList.EXPECT().RestoreUnsubscribedContactList(gomock.Any(), workspaceID, undoHolderID, "vip", domain.ContactListStatusActive, at).Return(false, errors.New("boom"))
		_, err := f.svc.ResubscribeWithToken(ctx, request("vip", validToken))
		require.ErrorContains(t, err, "failed to resubscribe to list")

		f = setup(t)
		f.contactList.EXPECT().RestoreUnsubscribedContactList(gomock.Any(), workspaceID, undoHolderID, "vip", domain.ContactListStatusActive, at).Return(false, nil)
		f.contactList.EXPECT().GetContactListIncludingRemoved(gomock.Any(), workspaceID, undoHolderID, "vip").Return(nil, errors.New("boom"))
		_, err = f.svc.ResubscribeWithToken(ctx, request("vip", validToken))
		require.ErrorContains(t, err, "failed to check existing subscription")

		f = newUndoFixture(t, workspace)
		f.lists.EXPECT().GetListByID(gomock.Any(), workspaceID, "vip").Return(nil, &domain.ErrListNotFound{Message: "gone"})
		_, err = f.svc.ResubscribeWithToken(ctx, request("vip", validToken))
		var notFound *domain.ErrListNotFound
		require.ErrorAs(t, err, &notFound)
	})
}

// The opt-out a provider reports for an email reaches, like the email's own link, the
// contact that holds the address and the contact the email was sent to.
func TestListService_UnsubscribeFromMessageList_ReachesTheContactTheEmailWasSentTo(t *testing.T) {
	ctx := context.Background()
	const workspaceID, email = "ws123", "alice@example.com"
	since := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)

	newService := func(t *testing.T) (*ListService, *mocks.MockListRepository, *mocks.MockContactListRepository, *mocks.MockMessageHistoryRepository) {
		ctrl := gomock.NewController(t)
		lists := mocks.NewMockListRepository(ctrl)
		contactList := mocks.NewMockContactListRepository(ctrl)
		messages := mocks.NewMockMessageHistoryRepository(ctrl)
		logger := pkgmocks.NewMockLogger(ctrl)
		logger.EXPECT().WithField(gomock.Any(), gomock.Any()).Return(logger).AnyTimes()
		logger.EXPECT().Warn(gomock.Any()).AnyTimes()
		svc := NewListService(lists, mocks.NewMockWorkspaceRepository(ctrl), contactList, mocks.NewMockContactRepository(ctrl), messages,
			mocks.NewMockAuthService(ctrl), mocks.NewMockEmailServiceInterface(ctrl), logger, "https://api.example.com", pkgmocks.NewMockCache(ctrl))
		return svc, lists, contactList, messages
	}

	// The contact the email was sent to is read once the holder's opt-out is written, which
	// waits for a change of address the holder is making: one that commits meanwhile is seen.
	t.Run("both contacts, for the list of the message, the second read after the first is written", func(t *testing.T) {
		svc, lists, contactList, messages := newService(t)
		lists.EXPECT().GetListByID(gomock.Any(), workspaceID, "vip").Return(&domain.List{ID: "vip"}, nil)
		gomock.InOrder(
			contactList.EXPECT().MarkContactListUnsubscribed(gomock.Any(), workspaceID, email, "vip", since).Return(true, nil),
			messages.EXPECT().GetRenamedRecipient(gomock.Any(), workspaceID, "msg-1", email).Return(undoRenamedID, "vip", nil),
			contactList.EXPECT().MarkContactListUnsubscribed(gomock.Any(), workspaceID, undoRenamedID, "vip", since).Return(true, nil),
		)

		require.NoError(t, svc.UnsubscribeFromMessageList(ctx, workspaceID, email, "vip", "msg-1", since))
	})

	t.Run("the holder alone when the list was found otherwise than on the message", func(t *testing.T) {
		svc, lists, contactList, messages := newService(t)
		lists.EXPECT().GetListByID(gomock.Any(), workspaceID, "vip").Return(&domain.List{ID: "vip"}, nil)
		messages.EXPECT().GetRenamedRecipient(gomock.Any(), workspaceID, "msg-1", email).Return("", "", nil)
		contactList.EXPECT().MarkContactListUnsubscribed(gomock.Any(), workspaceID, email, "vip", since).Return(true, nil)

		require.NoError(t, svc.UnsubscribeFromMessageList(ctx, workspaceID, email, "vip", "msg-1", since))
	})

	t.Run("a deleted list records nothing", func(t *testing.T) {
		svc, lists, _, _ := newService(t)
		lists.EXPECT().GetListByID(gomock.Any(), workspaceID, "vip").Return(nil, &domain.ErrListNotFound{Message: "gone"})
		require.NoError(t, svc.UnsubscribeFromMessageList(ctx, workspaceID, email, "vip", "msg-1", since))
	})

	t.Run("failures are returned", func(t *testing.T) {
		svc, lists, contactList, messages := newService(t)
		lists.EXPECT().GetListByID(gomock.Any(), workspaceID, "vip").Return(&domain.List{ID: "vip"}, nil)
		contactList.EXPECT().MarkContactListUnsubscribed(gomock.Any(), workspaceID, email, "vip", since).Return(true, nil)
		messages.EXPECT().GetRenamedRecipient(gomock.Any(), workspaceID, "msg-1", email).Return("", "", errors.New("boom"))
		require.Error(t, svc.UnsubscribeFromMessageList(ctx, workspaceID, email, "vip", "msg-1", since))

		lists.EXPECT().GetListByID(gomock.Any(), workspaceID, "vip").Return(&domain.List{ID: "vip"}, nil)
		contactList.EXPECT().MarkContactListUnsubscribed(gomock.Any(), workspaceID, email, "vip", since).Return(false, errors.New("boom"))
		require.Error(t, svc.UnsubscribeFromMessageList(ctx, workspaceID, email, "vip", "msg-1", since))
	})
}
