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

// sendingListsFixture is the service of the lists, whose subscriptions the sending engine writes. Everything but
// the workspace, its lists and the log is a strict mock: a read or a write that a test does not expect fails it.
type sendingListsFixture struct {
	svc           *ListService
	auth          *mocks.MockAuthService
	contacts      *mocks.MockContactRepository
	rows          *mocks.MockContactListRepository
	messages      *mocks.MockMessageHistoryRepository
	subscriptions *mocks.MockSendSubscriptions
	engagement    *mocks.MockContactEngagementRepository
	// workspaceErr and listsErr are what reading the workspace and its lists fails with.
	workspaceErr, listsErr error
	// confirmed has the lists whose confirmation email was asked for.
	confirmed []string
}

const (
	sendingListsWorkspace = "ws123"
	sendingListsSecret    = "test-secret-key"
	sendingListsEmail     = "alice@example.com"
)

var errNoListRow = &domain.ErrContactListNotFound{Message: "not found"}

func newSendingListsFixture(t *testing.T, lists ...*domain.List) *sendingListsFixture {
	t.Helper()
	ctrl := gomock.NewController(t)
	f := &sendingListsFixture{
		auth: mocks.NewMockAuthService(ctrl), contacts: mocks.NewMockContactRepository(ctrl),
		rows: mocks.NewMockContactListRepository(ctrl), messages: mocks.NewMockMessageHistoryRepository(ctrl),
		subscriptions: mocks.NewMockSendSubscriptions(ctrl), engagement: mocks.NewMockContactEngagementRepository(ctrl),
	}
	logger := pkgmocks.NewMockLogger(ctrl)
	logger.EXPECT().WithField(gomock.Any(), gomock.Any()).Return(logger).AnyTimes()
	logger.EXPECT().Warn(gomock.Any()).AnyTimes()
	logger.EXPECT().Info(gomock.Any()).AnyTimes()
	logger.EXPECT().Error(gomock.Any()).AnyTimes()
	workspaces, listRepo := mocks.NewMockWorkspaceRepository(ctrl), mocks.NewMockListRepository(ctrl)
	workspaces.EXPECT().GetByID(gomock.Any(), sendingListsWorkspace).DoAndReturn(func(context.Context, string) (*domain.Workspace, error) {
		return &domain.Workspace{ID: sendingListsWorkspace, Settings: domain.WorkspaceSettings{SecretKey: sendingListsSecret}}, f.workspaceErr
	}).AnyTimes()
	listRepo.EXPECT().GetLists(gomock.Any(), sendingListsWorkspace).DoAndReturn(func(context.Context, string) ([]*domain.List, error) {
		return lists, f.listsErr
	}).AnyTimes()
	listRepo.EXPECT().GetListByID(gomock.Any(), sendingListsWorkspace, gomock.Any()).DoAndReturn(func(_ context.Context, _, id string) (*domain.List, error) {
		for _, list := range lists {
			if list.ID == id {
				return list, nil
			}
		}
		return nil, &domain.ErrListNotFound{Message: "list not found"}
	}).AnyTimes()
	sender := mocks.NewMockDirectSender(ctrl)
	sender.EXPECT().Send(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, send domain.DirectSend) (domain.DirectSendResult, error) {
		assert.Equal(t, domain.SendSourceDoubleOptin, send.Source)
		f.confirmed = append(f.confirmed, send.ListID)
		return domain.DirectSendResult{MessageID: "confirmation"}, nil
	}).AnyTimes()
	f.svc = NewListService(listRepo, workspaces, f.rows, f.contacts, f.messages, f.auth, logger, "https://api.example.com", pkgmocks.NewMockCache(ctrl))
	f.svc.SetSendSubscriptions(f.subscriptions)
	f.svc.SetDirectSender(sender)
	f.svc.SetEngagementRecorder(NewEngagementRecorder(f.engagement, logger))
	return f
}

// key makes an API key ask, with these rights, or with the right to write lists alone.
func (f *sendingListsFixture) key(permissions ...domain.UserPermissions) {
	granted := domain.UserPermissions{domain.PermissionResourceLists: {Read: true, Write: true}}
	if len(permissions) > 0 {
		granted = permissions[0]
	}
	f.auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), sendingListsWorkspace).
		DoAndReturn(func(ctx context.Context, _ string) (context.Context, *domain.User, *domain.UserWorkspace, error) {
			return ctx, &domain.User{Type: domain.UserTypeAPIKey}, &domain.UserWorkspace{Role: "member", Permissions: granted}, nil
		})
}

// reads makes the contact have row on a list, or none when row is nil, each time it is read.
func (f *sendingListsFixture) reads(contact, listID string, row *domain.ContactList) *gomock.Call {
	call := f.rows.EXPECT().GetContactListIncludingRemoved(gomock.Any(), sendingListsWorkspace, contact, listID)
	if row == nil {
		return call.Return(nil, errNoListRow)
	}
	return call.Return(row, nil)
}

// restores makes these be the refusals that a contact inserted at the address would get back.
func (f *sendingListsFixture) restores(rows ...*domain.ContactList) *gomock.Call {
	return f.rows.EXPECT().GetOptOutsRestoredOnInsert(gomock.Any(), sendingListsWorkspace, sendingListsEmail, gomock.Any()).Return(rows, nil)
}

func (f *sendingListsFixture) upserts() *gomock.Call {
	return f.contacts.EXPECT().UpsertContact(gomock.Any(), sendingListsWorkspace, gomock.Any(), gomock.Any()).Return(false, nil)
}

func listRow(listID string, status domain.ContactListStatus) *domain.ContactList {
	return &domain.ContactList{Email: sendingListsEmail, ListID: listID, Status: status}
}

// formRequest is a sign-up by the public form, which anybody can fill for any address.
func formRequest(listIDs ...string) *domain.SubscribeToListsRequest {
	return &domain.SubscribeToListsRequest{WorkspaceID: sendingListsWorkspace, ListIDs: listIDs, Contact: domain.Contact{Email: sendingListsEmail}}
}

// linkRequest is a subscription by a link signed for the address of the contact.
func linkRequest(listIDs ...string) *domain.SubscribeToListsRequest {
	request := formRequest(listIDs...)
	request.Contact.EmailHMAC = domain.ComputeEmailHMAC(sendingListsEmail, sendingListsSecret)
	return request
}

func sendingListsLink(listIDs ...string) *domain.UnsubscribeFromListsRequest {
	return &domain.UnsubscribeFromListsRequest{
		WorkspaceID: sendingListsWorkspace, Email: sendingListsEmail, EmailHMAC: domain.ComputeEmailHMAC(sendingListsEmail, sendingListsSecret), ListIDs: listIDs, MessageID: "msg",
	}
}

// auditedLists is the lists that the audit entry of a request says the contact was subscribed to again.
func auditedLists(record *domain.AuditRecord) (any, domain.AuditLog) {
	event, _ := record.Finalize(200)
	return event.Metadata[domain.AuditResubscribedListIDs], event
}

func TestListService_UnsubscribeByLinkIsWrittenByTheSendingEngine(t *testing.T) {
	ctx := context.Background()
	vip, promo, news := &domain.List{ID: "vip", Name: "VIP"}, &domain.List{ID: "promo", Name: "Promo"}, &domain.List{ID: "news", Name: "News", IsPublic: true}
	row := domain.ListUnsubscription{ContactID: undoHolderID, PreviousStatus: domain.ContactListStatusPending, At: time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)}
	former := domain.ListUnsubscription{ContactID: undoRenamedID, PreviousStatus: domain.ContactListStatusActive, At: row.At}
	want := domain.SendUnsubscribe{Address: sendingListsEmail, ListIDs: []string{"vip", "promo", "news"}, MessageID: "msg"}

	t.Run("the lists that ended", func(t *testing.T) {
		f := newSendingListsFixture(t, vip, promo, news)
		// The former contact of the address left too: one token undoes both.
		ended := map[string][]domain.ListUnsubscription{"vip": {row, former}, "promo": {former}, "news": {row}}
		f.subscriptions.EXPECT().Unsubscribe(gomock.Any(), sendingListsWorkspace, want).Return(domain.SendUnsubscribed{
			Lists: []domain.SendUnsubscribedList{
				{ListID: "vip", Ended: ended["vip"], HolderEnded: true}, {ListID: "promo", Ended: ended["promo"]}, {ListID: "news", Ended: ended["news"]},
			},
			KeptAside: errors.New("the function of an automation fails"),
		}, nil)
		results, err := f.svc.UnsubscribeFromListsWithResults(ctx, sendingListsLink("vip", "promo", "deleted", "news"))
		require.NoError(t, err)
		var names []string
		for _, result := range results {
			names = append(names, result.ID+":"+result.Name)
			rows, err := domain.VerifyResubscribeToken(sendingListsSecret, sendingListsWorkspace, sendingListsEmail, result.ID, result.ResubscribeToken)
			require.NoError(t, err)
			assert.Equal(t, ended[result.ID], rows)
		}
		assert.Equal(t, []string{"vip:VIP", "promo:", "news:News"}, names, "the name of a private list is for its members")
	})
	t.Run("nothing ended: no list is told", func(t *testing.T) {
		f := newSendingListsFixture(t, vip)
		f.subscriptions.EXPECT().Unsubscribe(gomock.Any(), sendingListsWorkspace, gomock.Any()).Return(domain.SendUnsubscribed{}, nil)
		results, err := f.svc.UnsubscribeFromListsWithResults(ctx, sendingListsLink("vip"))
		require.NoError(t, err)
		assert.Empty(t, results)
	})
	t.Run("no list left", func(t *testing.T) {
		f := newSendingListsFixture(t, vip)
		results, err := f.svc.UnsubscribeFromListsWithResults(ctx, sendingListsLink("deleted"))
		require.NoError(t, err)
		assert.Empty(t, results)
	})
	t.Run("a failure keeps its cause", func(t *testing.T) {
		f := newSendingListsFixture(t, vip, promo, news)
		f.subscriptions.EXPECT().Unsubscribe(gomock.Any(), sendingListsWorkspace, want).Return(domain.SendUnsubscribed{}, domain.ErrSendingDraining)
		assert.ErrorIs(t, f.svc.UnsubscribeFromLists(ctx, sendingListsLink("vip", "promo", "news")), domain.ErrSendingDraining)

		f = newSendingListsFixture(t, vip)
		f.listsErr = errors.New("lists not read")
		assert.ErrorIs(t, f.svc.UnsubscribeFromLists(ctx, sendingListsLink("vip")), f.listsErr)
		f.workspaceErr = errors.New("workspace not read")
		assert.ErrorIs(t, f.svc.UnsubscribeFromLists(ctx, sendingListsLink("vip")), f.workspaceErr)
	})
	for signature, message := range map[string]string{
		"": "email_hmac is required", domain.ComputeEmailHMAC("someone@example.com", sendingListsSecret): "invalid email verification",
	} {
		t.Run("nothing is written: "+message, func(t *testing.T) {
			f := newSendingListsFixture(t, vip)
			link := sendingListsLink("vip")
			link.EmailHMAC = signature
			assert.ErrorContains(t, f.svc.UnsubscribeFromLists(ctx, link), message)
		})
	}
}

// Who chooses to be on a list again, and what it proves of the address.
func TestListService_SubscribeAgainIsWrittenByTheSendingEngine(t *testing.T) {
	const (
		active, pending, unsubscribed = domain.ContactListStatusActive, domain.ContactListStatusPending, domain.ContactListStatusUnsubscribed
		bounced, complained           = domain.ContactListStatusBounced, domain.ContactListStatusComplained
	)
	single := &domain.List{ID: "news", Name: "News", IsPublic: true}
	double := &domain.List{ID: "news", Name: "News", IsPublic: true, IsDoubleOptin: true, DoubleOptInTemplate: &domain.TemplateReference{ID: "doi", Version: 1}}
	private := *double
	private.IsPublic = false
	left := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for name, tt := range map[string]struct {
		list *domain.List
		// status is the one of the contact on the list, "" for someone new, and removed tells that the workspace
		// removed the contact since.
		status  domain.ContactListStatus
		removed bool
		// key tells that a key asks, with the resubscribe flag, and not the link of the contact.
		key bool
		// confirmed tells that the address is proved.
		confirmed bool
		// lifted tells that a refusal was kept beside the list, and audited that a key ended one.
		lifted, audited bool
		// still tells that nothing changed: it is not an engagement of the contact.
		still bool
	}{
		"a link, to someone new":                         {list: single},
		"a link, waiting":                                {list: double, status: pending, confirmed: true},
		"a link, waiting on a private list":              {list: &private, status: pending, confirmed: true},
		"a link, already on it":                          {list: double, status: active, still: true},
		"a link, already on a private list":              {list: &private, status: active, still: true},
		"a link, unsubscribed":                           {list: single, status: unsubscribed},
		"a link, unsubscribed then removed":              {list: single, status: unsubscribed, removed: true},
		"a link, unsubscribed from a list that confirms": {list: double, status: unsubscribed, confirmed: true},
		"a link, complained":                             {list: single, status: complained, still: true},
		"a link that ends a refusal beside the list":     {list: single, status: active, lifted: true},
		"a key, bounced":                                 {list: single, status: bounced, key: true},
		"a key, already on it":                           {list: single, status: active, key: true},
		"a key, waiting":                                 {list: double, status: pending, key: true},
		"a key, unsubscribed":                            {list: double, status: unsubscribed, key: true, audited: true},
		"a key, unsubscribed from a private list":        {list: &private, status: unsubscribed, key: true, audited: true},
		"a key that ends a refusal beside the list":      {list: single, status: active, key: true, lifted: true, audited: true},
		"a key that ends a refusal of someone waiting":   {list: double, status: pending, key: true, lifted: true, audited: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSendingListsFixture(t, tt.list)
			request := linkRequest("news")
			if tt.key {
				request = formRequest("news")
				request.Resubscribe = true
				f.key()
			} else if !tt.still {
				f.engagement.EXPECT().Touch(gomock.Any(), sendingListsWorkspace, sendingListsEmail, gomock.Any()).Return(nil)
			}
			f.upserts()
			var row *domain.ContactList
			if tt.status != "" {
				row = listRow("news", tt.status)
			} else {
				f.restores()
			}
			if tt.removed {
				row.DeletedAt = &left
			}
			f.reads(sendingListsEmail, "news", row).AnyTimes()
			f.subscriptions.EXPECT().Subscribe(gomock.Any(), sendingListsWorkspace, domain.SendSubscribe{
				Contact: sendingListsEmail, ListID: "news", Confirmed: tt.confirmed, MembersOnly: !tt.list.IsPublic && !tt.key,
			}).Return(domain.SendSubscribed{RefusalLifted: tt.lifted}, nil)

			record := domain.NewAuditRecord("", "", "")
			results, err := f.svc.SubscribeToListsWithResults(domain.WithAuditRecord(context.Background(), record), request, tt.key)
			require.NoError(t, err)
			require.Len(t, results, 1)
			assert.Equal(t, active, results[0].Status)
			assert.Equal(t, "News", results[0].ListName)
			assert.Nil(t, results[0].DeletedAt)
			assert.Empty(t, f.confirmed, "it needs no confirmation")
			lists, event := auditedLists(record)
			if !tt.audited {
				assert.Nil(t, lists)
				return
			}
			assert.Equal(t, []string{"news"}, lists)
			assert.Equal(t, []string{domain.AuditTargetContact, sendingListsEmail}, []string{event.TargetType, event.TargetID})
		})
	}

	t.Run("a failure is told", func(t *testing.T) {
		for _, status := range []domain.ContactListStatus{active, pending} {
			f := newSendingListsFixture(t, double)
			f.upserts()
			f.reads(sendingListsEmail, "news", listRow("news", status))
			f.subscriptions.EXPECT().Subscribe(gomock.Any(), sendingListsWorkspace, gomock.Any()).Return(domain.SendSubscribed{}, domain.ErrSendingDraining)
			results, err := f.svc.SubscribeToListsWithResults(context.Background(), linkRequest("news"), false)
			assert.ErrorIs(t, err, domain.ErrSendingDraining, string(status))
			assert.Nil(t, results)
		}
	})

	// The entry names the lists that were written, and only the ones that ended a refusal.
	t.Run("a failure on a later list keeps the audit of the ones before", func(t *testing.T) {
		f := newSendingListsFixture(t, &domain.List{ID: "left"}, &domain.List{ID: "on"}, &domain.List{ID: "failed"})
		f.key()
		f.upserts()
		f.reads(sendingListsEmail, "left", listRow("left", unsubscribed))
		f.reads(sendingListsEmail, "on", listRow("on", active))
		f.reads(sendingListsEmail, "failed", listRow("failed", unsubscribed))
		f.subscriptions.EXPECT().Subscribe(gomock.Any(), sendingListsWorkspace, gomock.Any()).
			DoAndReturn(func(_ context.Context, _ string, asked domain.SendSubscribe) (domain.SendSubscribed, error) {
				if asked.ListID == "failed" {
					return domain.SendSubscribed{}, domain.ErrSendingDraining
				}
				return domain.SendSubscribed{}, nil
			}).Times(3)
		request := formRequest("left", "on", "failed")
		request.Resubscribe = true
		record := domain.NewAuditRecord("", "", "")
		require.ErrorIs(t, f.svc.SubscribeToLists(domain.WithAuditRecord(context.Background(), record), request, true), domain.ErrSendingDraining)
		lists, _ := auditedLists(record)
		assert.Equal(t, []string{"left"}, lists)
	})
}

// A bounce or a complaint left on a list, or by a deleted contact, closes nothing: the subscription goes on as if it
// was not there, with the changes of the contact that came with it.
func TestListService_OldBounceDoesNotRefuseASubscription(t *testing.T) {
	removed := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for _, status := range []domain.ContactListStatus{domain.ContactListStatusBounced, domain.ContactListStatusComplained} {
		for name, tt := range map[string]struct {
			key, private bool
			// The row is on the list, removed from it, or left by a contact deleted since.
			removed, deleted bool
			refused          bool
		}{
			"a key, on the list":                 {key: true},
			"a key, removed from a private list": {key: true, private: true, removed: true},
			"a key, deleted contact":             {key: true, deleted: true},
			"a link, on a private list":          {private: true},
			"a link, removed from a public list": {removed: true},
			"a link, removed from a private one": {private: true, removed: true, refused: true},
			"a link, deleted contact":            {deleted: true},
		} {
			t.Run(string(status)+", "+name, func(t *testing.T) {
				f := newSendingListsFixture(t, &domain.List{ID: "news", Name: "News", IsPublic: !tt.private})
				request := linkRequest("news")
				if tt.key {
					request = formRequest("news")
					request.Resubscribe = true
					f.key()
				}
				f.engagement.EXPECT().Touch(gomock.Any(), sendingListsWorkspace, sendingListsEmail, gomock.Any()).Return(nil).AnyTimes()
				row := listRow("news", status)
				if tt.removed {
					row.DeletedAt = &removed
				}
				if tt.deleted {
					f.restores(row)
					row = nil
				}
				f.reads(sendingListsEmail, "news", row).AnyTimes()
				if !tt.refused {
					f.upserts()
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

// The workspace decides who is on a private list: the link of a contact who is not on it, or no longer, writes
// nothing, not even the contact, nor the public list asked for with it.
func TestListService_LinkNeverJoinsAPrivateList(t *testing.T) {
	removed := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	gone := listRow("vip", domain.ContactListStatusActive)
	gone.DeletedAt = &removed
	for name, tt := range map[string]struct {
		row, kept *domain.ContactList
	}{
		"never on it":                {},
		"unsubscribed":               {row: listRow("vip", domain.ContactListStatusUnsubscribed)},
		"removed by the workspace":   {row: gone},
		"unsubscribed, then deleted": {kept: listRow("vip", domain.ContactListStatusUnsubscribed)},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSendingListsFixture(t, &domain.List{ID: "news", Name: "News", IsPublic: true}, &domain.List{ID: "vip", Name: "VIP"})
			f.reads(sendingListsEmail, "news", nil)
			f.reads(sendingListsEmail, "vip", tt.row)
			if tt.kept != nil {
				f.restores(tt.kept)
			} else {
				f.restores()
			}
			results, err := f.svc.SubscribeToListsWithResults(context.Background(), linkRequest("news", "vip"), false)
			require.ErrorContains(t, err, "list is not public")
			assert.NotContains(t, err.Error(), "VIP")
			assert.Nil(t, results)
		})
	}

	t.Run("left meanwhile", func(t *testing.T) {
		f := newSendingListsFixture(t, &domain.List{ID: "vip", Name: "VIP"})
		f.upserts()
		f.reads(sendingListsEmail, "vip", listRow("vip", domain.ContactListStatusActive))
		f.subscriptions.EXPECT().Subscribe(gomock.Any(), sendingListsWorkspace, domain.SendSubscribe{Contact: sendingListsEmail, ListID: "vip", MembersOnly: true}).
			Return(domain.SendSubscribed{}, domain.ErrNotOnList)
		assert.ErrorContains(t, f.svc.SubscribeToLists(context.Background(), linkRequest("vip"), false), "list is not public")
	})
	t.Run("the form reads nothing of the contact", func(t *testing.T) {
		f := newSendingListsFixture(t, &domain.List{ID: "vip", Name: "VIP"})
		assert.ErrorContains(t, f.svc.SubscribeToLists(context.Background(), formRequest("vip"), false), "list is not public")
	})
}
