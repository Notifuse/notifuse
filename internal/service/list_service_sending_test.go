package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	pkgmocks "github.com/Notifuse/notifuse/pkg/mocks"
)

// sendingListsFixture is the service of the lists, whose subscriptions the sending engine writes.
type sendingListsFixture struct {
	svc           *ListService
	auth          *mocks.MockAuthService
	contacts      *mocks.MockContactRepository
	rows          *mocks.MockContactListRepository
	subscriptions *mocks.MockSendSubscriptions
}

const (
	sendingListsWorkspace = "ws123"
	sendingListsSecret    = "test-secret-key"
	sendingListsEmail     = "alice@example.com"
)

func newSendingListsFixture(t *testing.T, lists ...*domain.List) *sendingListsFixture {
	t.Helper()
	ctrl := gomock.NewController(t)
	f := &sendingListsFixture{
		auth: mocks.NewMockAuthService(ctrl), contacts: mocks.NewMockContactRepository(ctrl),
		rows: mocks.NewMockContactListRepository(ctrl), subscriptions: mocks.NewMockSendSubscriptions(ctrl),
	}
	logger := pkgmocks.NewMockLogger(ctrl)
	logger.EXPECT().WithField(gomock.Any(), gomock.Any()).Return(logger).AnyTimes()
	logger.EXPECT().Warn(gomock.Any()).AnyTimes()
	logger.EXPECT().Info(gomock.Any()).AnyTimes()
	logger.EXPECT().Error(gomock.Any()).AnyTimes()
	workspaces, listRepo := mocks.NewMockWorkspaceRepository(ctrl), mocks.NewMockListRepository(ctrl)
	workspaces.EXPECT().GetByID(gomock.Any(), sendingListsWorkspace).
		Return(&domain.Workspace{ID: sendingListsWorkspace, Settings: domain.WorkspaceSettings{SecretKey: sendingListsSecret}}, nil).AnyTimes()
	listRepo.EXPECT().GetLists(gomock.Any(), sendingListsWorkspace).Return(lists, nil).AnyTimes()
	for _, list := range lists {
		listRepo.EXPECT().GetListByID(gomock.Any(), sendingListsWorkspace, list.ID).Return(list, nil).AnyTimes()
	}
	f.svc = NewListService(listRepo, workspaces, f.rows, f.contacts, mocks.NewMockMessageHistoryRepository(ctrl), f.auth,
		mocks.NewMockEmailServiceInterface(ctrl), logger, "https://api.example.com", pkgmocks.NewMockCache(ctrl))
	f.svc.SetSendSubscriptions(f.subscriptions)
	return f
}

func sendingListsLink(listIDs ...string) *domain.UnsubscribeFromListsRequest {
	return &domain.UnsubscribeFromListsRequest{
		WorkspaceID: sendingListsWorkspace, Email: sendingListsEmail, EmailHMAC: domain.ComputeEmailHMAC(sendingListsEmail, sendingListsSecret), ListIDs: listIDs, MessageID: "msg",
	}
}

func TestListService_UnsubscribeByLinkIsWrittenByTheSendingEngine(t *testing.T) {
	ctx := context.Background()
	vip, promo, news := &domain.List{ID: "vip", Name: "VIP"}, &domain.List{ID: "promo", Name: "Promo"}, &domain.List{ID: "news", Name: "News", IsPublic: true}
	row := domain.ListUnsubscription{ContactID: undoHolderID, PreviousStatus: domain.ContactListStatusPending, At: time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)}
	want := domain.SendUnsubscribe{Address: sendingListsEmail, ListIDs: []string{"vip", "promo", "news"}, MessageID: "msg"}

	t.Run("the lists that ended", func(t *testing.T) {
		f := newSendingListsFixture(t, vip, promo, news)
		f.subscriptions.EXPECT().Unsubscribe(gomock.Any(), sendingListsWorkspace, want).Return(domain.SendUnsubscribed{
			Lists: []domain.SendUnsubscribedList{
				{ListID: "vip", Ended: []domain.ListUnsubscription{row}, HolderEnded: true}, {ListID: "promo", Ended: []domain.ListUnsubscription{row}},
				{ListID: "news", Ended: []domain.ListUnsubscription{row}},
			},
			KeptAside: errors.New("the function of an automation fails"),
		}, nil)
		results, err := f.svc.UnsubscribeFromListsWithResults(ctx, sendingListsLink("vip", "promo", "deleted", "news"), false)
		require.NoError(t, err)
		var names []string
		for _, result := range results {
			names = append(names, result.ID+":"+result.Name)
			rows, err := domain.VerifyResubscribeToken(sendingListsSecret, sendingListsWorkspace, sendingListsEmail, result.ID, result.ResubscribeToken)
			require.NoError(t, err)
			assert.Equal(t, []domain.ListUnsubscription{row}, rows)
		}
		assert.Equal(t, []string{"vip:VIP", "promo:", "news:News"}, names, "the name of a private list is for its members")
	})
	t.Run("no list left", func(t *testing.T) {
		f := newSendingListsFixture(t, vip)
		results, err := f.svc.UnsubscribeFromListsWithResults(ctx, sendingListsLink("deleted"), false)
		require.NoError(t, err)
		assert.Empty(t, results)
	})
	t.Run("a failure keeps its cause", func(t *testing.T) {
		f := newSendingListsFixture(t, vip, promo, news)
		f.subscriptions.EXPECT().Unsubscribe(gomock.Any(), sendingListsWorkspace, want).Return(domain.SendUnsubscribed{}, domain.ErrSendingDraining)
		assert.ErrorIs(t, f.svc.UnsubscribeFromLists(ctx, sendingListsLink("vip", "promo", "news"), false), domain.ErrSendingDraining)
	})
	t.Run("a wrong signature writes nothing", func(t *testing.T) {
		f := newSendingListsFixture(t, vip)
		link := sendingListsLink("vip")
		link.EmailHMAC = domain.ComputeEmailHMAC("someone@example.com", sendingListsSecret)
		assert.Error(t, f.svc.UnsubscribeFromLists(ctx, link, false))
	})
}

func TestListService_ResubscribeWithTokenIsWrittenByTheSendingEngine(t *testing.T) {
	left := domain.ListUnsubscription{ContactID: undoHolderID, PreviousStatus: domain.ContactListStatusPending, At: time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)}
	token, err := domain.MintResubscribeToken(sendingListsSecret, sendingListsWorkspace, sendingListsEmail, "news", []domain.ListUnsubscription{left})
	require.NoError(t, err)
	request := &domain.ResubscribeRequest{
		WorkspaceID: sendingListsWorkspace, Email: sendingListsEmail, EmailHMAC: domain.ComputeEmailHMAC(sendingListsEmail, sendingListsSecret), ListID: "news", Token: token,
	}
	undo := domain.SendUndo{Contact: undoHolderID, ListID: "news", To: domain.ContactListStatusPending, LeftAt: left.At}
	for name, failure := range map[string]error{"written": nil, "failed": errors.New("boom")} {
		t.Run(name, func(t *testing.T) {
			f := newSendingListsFixture(t, &domain.List{ID: "news", Name: "News", IsPublic: true})
			f.subscriptions.EXPECT().UndoUnsubscribe(gomock.Any(), sendingListsWorkspace, undo).Return(failure == nil, failure)
			restored, err := f.svc.ResubscribeWithToken(context.Background(), request)
			if failure != nil {
				assert.ErrorIs(t, err, failure)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, "news", restored.ListID)
		})
	}
}

// Who chooses to be on a list again, and what it proves of the address.
func TestListService_SubscribeAgainIsWrittenByTheSendingEngine(t *testing.T) {
	template := &domain.TemplateReference{ID: "doi", Version: 1}
	single, double := &domain.List{ID: "news", Name: "News", IsPublic: true}, &domain.List{ID: "news", Name: "News", IsPublic: true, IsDoubleOptin: true, DoubleOptInTemplate: template}
	for name, tt := range map[string]struct {
		list        *domain.List
		status      domain.ContactListStatus
		key         bool
		resubscribe bool
		// confirmed is nil when the engine is not asked to write it.
		confirmed *bool
		// lifted tells that a refusal was kept beside the list, audited that a key ended one.
		lifted, audited bool
	}{
		"a link, to someone new":                         {list: single, confirmed: boolPtr(false)},
		"a link, waiting":                                {list: double, status: domain.ContactListStatusPending, confirmed: boolPtr(true)},
		"a link, already on it":                          {list: double, status: domain.ContactListStatusActive, confirmed: boolPtr(false)},
		"a link, unsubscribed":                           {list: single, status: domain.ContactListStatusUnsubscribed, confirmed: boolPtr(false)},
		"a link, unsubscribed from a list that confirms": {list: double, status: domain.ContactListStatusUnsubscribed, confirmed: boolPtr(true)},
		"a link, complained":                             {list: single, status: domain.ContactListStatusComplained, confirmed: boolPtr(false)},
		"a key that insists, bounced":                    {list: single, status: domain.ContactListStatusBounced, key: true, resubscribe: true, confirmed: boolPtr(false)},
		"a key, bounced":                                 {list: single, status: domain.ContactListStatusBounced, key: true},
		"a key that insists, already on it":              {list: single, status: domain.ContactListStatusActive, key: true, resubscribe: true, confirmed: boolPtr(false)},
		"a key that insists, waiting":                    {list: double, status: domain.ContactListStatusPending, key: true, resubscribe: true, confirmed: boolPtr(false)},
		"a key that insists, unsubscribed":               {list: double, status: domain.ContactListStatusUnsubscribed, key: true, resubscribe: true, confirmed: boolPtr(false), audited: true},
		"a key that ends a refusal beside the list":      {list: single, status: domain.ContactListStatusActive, key: true, resubscribe: true, confirmed: boolPtr(false), lifted: true, audited: true},
		"a key that ends a refusal of someone waiting":   {list: double, status: domain.ContactListStatusPending, key: true, resubscribe: true, confirmed: boolPtr(false), lifted: true, audited: true},
		"a link that ends a refusal beside the list":     {list: single, status: domain.ContactListStatusActive, confirmed: boolPtr(false), lifted: true},
		"a key, already on it":                           {list: single, status: domain.ContactListStatusActive, key: true},
		"a key, unsubscribed":                            {list: single, status: domain.ContactListStatusUnsubscribed, key: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSendingListsFixture(t, tt.list)
			request := &domain.SubscribeToListsRequest{WorkspaceID: sendingListsWorkspace, ListIDs: []string{"news"}, Contact: domain.Contact{Email: sendingListsEmail}, Resubscribe: tt.resubscribe}
			if tt.key {
				f.auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), sendingListsWorkspace).
					DoAndReturn(func(ctx context.Context, _ string) (context.Context, *domain.User, *domain.UserWorkspace, error) {
						return ctx, &domain.User{Type: domain.UserTypeAPIKey}, contactListFullAccess(), nil
					})
			} else {
				request.Contact.EmailHMAC = domain.ComputeEmailHMAC(sendingListsEmail, sendingListsSecret)
			}
			f.contacts.EXPECT().UpsertContact(gomock.Any(), sendingListsWorkspace, gomock.Any(), gomock.Any()).Return(false, nil).AnyTimes()
			f.contacts.EXPECT().GetContactByEmail(gomock.Any(), sendingListsWorkspace, sendingListsEmail).Return(&domain.Contact{Email: sendingListsEmail}, nil).AnyTimes()
			var row *domain.ContactList
			var err error = &domain.ErrContactListNotFound{Message: "not found"}
			if tt.status != "" {
				row, err = &domain.ContactList{Email: sendingListsEmail, ListID: "news", Status: tt.status}, nil
			}
			f.rows.EXPECT().GetContactListIncludingRemoved(gomock.Any(), sendingListsWorkspace, sendingListsEmail, "news").Return(row, err).AnyTimes()
			f.rows.EXPECT().GetOptOutsRestoredOnInsert(gomock.Any(), sendingListsWorkspace, sendingListsEmail, gomock.Any()).Return(nil, nil).AnyTimes()
			if tt.confirmed != nil {
				f.subscriptions.EXPECT().Subscribe(gomock.Any(), sendingListsWorkspace, domain.SendSubscribe{Contact: sendingListsEmail, ListID: "news", Confirmed: *tt.confirmed}).Return(domain.SendSubscribed{RefusalLifted: tt.lifted}, nil)
			}
			// A contact who follows a link that changes something engages; who was on the list already does not.
			engagement := mocks.NewMockContactEngagementRepository(gomock.NewController(t))
			if !tt.key && (tt.lifted || tt.status != domain.ContactListStatusActive && tt.status != domain.ContactListStatusComplained) {
				engagement.EXPECT().Touch(gomock.Any(), sendingListsWorkspace, sendingListsEmail, gomock.Any()).Return(nil)
			}
			f.svc.SetEngagementRecorder(NewEngagementRecorder(engagement, f.svc.logger))
			record := domain.NewAuditRecord("", "", "")
			require.NoError(t, f.svc.SubscribeToLists(domain.WithAuditRecord(context.Background(), record), request, tt.key))
			assert.Equal(t, tt.audited, record.HasMetadata(domain.AuditResubscribedListIDs))
		})
	}

	t.Run("a failure is told", func(t *testing.T) {
		for _, status := range []domain.ContactListStatus{domain.ContactListStatusActive, domain.ContactListStatusPending} {
			f := newSendingListsFixture(t, double)
			f.contacts.EXPECT().UpsertContact(gomock.Any(), sendingListsWorkspace, gomock.Any(), gomock.Any()).Return(false, nil).AnyTimes()
			f.rows.EXPECT().GetContactListIncludingRemoved(gomock.Any(), sendingListsWorkspace, sendingListsEmail, "news").
				Return(&domain.ContactList{Email: sendingListsEmail, ListID: "news", Status: status}, nil)
			f.subscriptions.EXPECT().Subscribe(gomock.Any(), sendingListsWorkspace, gomock.Any()).Return(domain.SendSubscribed{}, domain.ErrSendingDraining)
			assert.ErrorIs(t, f.svc.SubscribeToLists(context.Background(), &domain.SubscribeToListsRequest{
				WorkspaceID: sendingListsWorkspace, ListIDs: []string{"news"}, Contact: domain.Contact{Email: sendingListsEmail, EmailHMAC: domain.ComputeEmailHMAC(sendingListsEmail, sendingListsSecret)},
			}, false), domain.ErrSendingDraining, string(status))
		}
	})
}

// A bounce or a complaint left on a list, or by a deleted contact, closes nothing: the subscription goes on as if it
// was not there, with the changes of the contact that came with it.
func TestListService_OldBounceDoesNotRefuseASubscription(t *testing.T) {
	removed := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for _, status := range []domain.ContactListStatus{domain.ContactListStatusBounced, domain.ContactListStatusComplained} {
		for name, tt := range map[string]struct {
			key, private bool
			// row is on the list, removed from it when that is set, or left by a contact deleted since.
			removed  *time.Time
			deleted  bool
			refused  bool
			upserted bool
		}{
			"a key, on the list":                 {key: true, upserted: true},
			"a key, removed from a private list": {key: true, private: true, removed: &removed, upserted: true},
			"a key, deleted contact":             {key: true, deleted: true, upserted: true},
			"a link, on a private list":          {private: true, upserted: true},
			"a link, removed from a public list": {removed: &removed, upserted: true},
			"a link, removed from a private one": {private: true, removed: &removed, refused: true},
			"a link, deleted contact":            {deleted: true, upserted: true},
		} {
			t.Run(string(status)+", "+name, func(t *testing.T) {
				f := newSendingListsFixture(t, &domain.List{ID: "news", Name: "News", IsPublic: !tt.private})
				request := &domain.SubscribeToListsRequest{WorkspaceID: sendingListsWorkspace, ListIDs: []string{"news"}, Contact: domain.Contact{Email: sendingListsEmail}, Resubscribe: tt.key}
				if tt.key {
					f.auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), sendingListsWorkspace).
						Return(context.Background(), &domain.User{Type: domain.UserTypeAPIKey}, contactListFullAccess(), nil)
				} else {
					request.Contact.EmailHMAC = domain.ComputeEmailHMAC(sendingListsEmail, sendingListsSecret)
				}
				f.contacts.EXPECT().GetContactByEmail(gomock.Any(), sendingListsWorkspace, sendingListsEmail).Return(nil, domain.ErrContactNotFound).AnyTimes()
				row := &domain.ContactList{Email: sendingListsEmail, ListID: "news", Status: status, DeletedAt: tt.removed}
				if tt.deleted {
					f.rows.EXPECT().GetContactListIncludingRemoved(gomock.Any(), sendingListsWorkspace, sendingListsEmail, "news").
						Return(nil, &domain.ErrContactListNotFound{Message: "not found"}).AnyTimes()
					f.rows.EXPECT().GetOptOutsRestoredOnInsert(gomock.Any(), sendingListsWorkspace, sendingListsEmail, []string{"news"}).Return([]*domain.ContactList{row}, nil)
				} else {
					f.rows.EXPECT().GetContactListIncludingRemoved(gomock.Any(), sendingListsWorkspace, sendingListsEmail, "news").Return(row, nil).AnyTimes()
				}
				if tt.upserted {
					f.contacts.EXPECT().UpsertContact(gomock.Any(), sendingListsWorkspace, gomock.Any(), gomock.Any()).Return(tt.deleted, nil)
				}
				if !tt.refused {
					f.subscriptions.EXPECT().Subscribe(gomock.Any(), sendingListsWorkspace, domain.SendSubscribe{Contact: sendingListsEmail, ListID: "news", MembersOnly: tt.private && !tt.key}).Return(domain.SendSubscribed{}, nil)
				}
				results, err := f.svc.SubscribeToListsWithResults(context.Background(), request, tt.key)
				if tt.refused {
					assert.ErrorContains(t, err, "not public")
					return
				}
				require.NoError(t, err)
				require.Len(t, results, 1)
				assert.Equal(t, domain.ContactListStatusActive, results[0].Status)
				assert.Nil(t, results[0].DeletedAt)
			})
		}
	}
}

func TestListService_LinkToAPrivateListLeftMeanwhileIsRefused(t *testing.T) {
	f := newSendingListsFixture(t, &domain.List{ID: "vip", Name: "VIP"})
	f.contacts.EXPECT().UpsertContact(gomock.Any(), sendingListsWorkspace, gomock.Any(), gomock.Any()).Return(false, nil).AnyTimes()
	f.rows.EXPECT().GetContactListIncludingRemoved(gomock.Any(), sendingListsWorkspace, sendingListsEmail, "vip").
		Return(&domain.ContactList{Email: sendingListsEmail, ListID: "vip", Status: domain.ContactListStatusActive}, nil).AnyTimes()
	f.subscriptions.EXPECT().Subscribe(gomock.Any(), sendingListsWorkspace, domain.SendSubscribe{Contact: sendingListsEmail, ListID: "vip", MembersOnly: true}).
		Return(domain.SendSubscribed{}, domain.ErrNotOnList)
	assert.ErrorContains(t, f.svc.SubscribeToLists(context.Background(), &domain.SubscribeToListsRequest{
		WorkspaceID: sendingListsWorkspace, ListIDs: []string{"vip"}, Contact: domain.Contact{Email: sendingListsEmail, EmailHMAC: domain.ComputeEmailHMAC(sendingListsEmail, sendingListsSecret)},
	}, false), "list is not public")
}

func TestListService_UnsubscribeByTheAPIRecordsTheEmail(t *testing.T) {
	for name, failure := range map[string]error{"recorded": nil, "a failure is only logged": errors.New("boom")} {
		t.Run(name, func(t *testing.T) {
			f := newSendingListsFixture(t, &domain.List{ID: "news", Name: "News"})
			f.auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), sendingListsWorkspace).
				Return(context.Background(), &domain.User{Type: domain.UserTypeAPIKey}, contactListFullAccess(), nil)
			f.svc.messageHistoryRepo.(*mocks.MockMessageHistoryRepository).EXPECT().GetRenamedRecipient(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return("", "", nil).AnyTimes()
			f.rows.EXPECT().MarkContactListUnsubscribed(gomock.Any(), sendingListsWorkspace, sendingListsEmail, "news", time.Time{}).Return(true, nil)
			f.subscriptions.EXPECT().RecordUnsubscribe(gomock.Any(), sendingListsWorkspace, "msg").Return(failure)
			assert.NoError(t, f.svc.UnsubscribeFromLists(context.Background(), sendingListsLink("news"), true))
		})
	}
}
