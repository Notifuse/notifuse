package service

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	pkgmocks "github.com/Notifuse/notifuse/pkg/mocks"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// managedListsFixture is the service that the people of a workspace manage its lists with. The log is a strict
// mock: only a failure is logged as an error.
type managedListsFixture struct {
	svc    *ListService
	repo   *mocks.MockListRepository
	auth   *mocks.MockAuthService
	cache  *pkgmocks.MockCache
	logger *pkgmocks.MockLogger
}

func newManagedListsFixture(t *testing.T) *managedListsFixture {
	t.Helper()
	ctrl := gomock.NewController(t)
	f := &managedListsFixture{
		repo: mocks.NewMockListRepository(ctrl), auth: mocks.NewMockAuthService(ctrl),
		cache: pkgmocks.NewMockCache(ctrl), logger: pkgmocks.NewMockLogger(ctrl),
	}
	f.logger.EXPECT().WithField("list_id", gomock.Any()).Return(f.logger).AnyTimes()
	f.svc = NewListService(f.repo, mocks.NewMockWorkspaceRepository(ctrl), mocks.NewMockContactListRepository(ctrl), mocks.NewMockContactRepository(ctrl),
		mocks.NewMockMessageHistoryRepository(ctrl), f.auth, f.logger, "https://api.example.com", f.cache)
	return f
}

// member makes a member with these rights on the lists ask, and on the automations when they are given.
func (f *managedListsFixture) member(lists domain.ResourcePermissions, automations ...domain.ResourcePermissions) {
	permissions := domain.UserPermissions{domain.PermissionResourceLists: lists}
	if len(automations) > 0 {
		permissions[domain.PermissionResourceAutomations] = automations[0]
	}
	f.auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), "ws").
		Return(context.Background(), &domain.User{}, &domain.UserWorkspace{Role: "member", Permissions: permissions}, nil)
}

func managedList() *domain.List {
	return &domain.List{ID: "news", Name: "News", IsDoubleOptin: true, DoubleOptInTemplate: &domain.TemplateReference{ID: "doi", Version: 1}}
}

// Every operation needs its right, and tells a failure without what it read. Only a write that worked clears the
// cache of the blog, which shows the public lists.
func TestListService_ManageLists(t *testing.T) {
	ctx := context.Background()
	stats := &domain.ListStats{TotalActive: 100, TotalPending: 10, TotalUnsubscribed: 5, TotalBounced: 3, TotalComplained: 1}
	for name, tt := range map[string]struct {
		needs  domain.PermissionType
		expect func(repo *mocks.MockListRepository, failure error)
		// call returns what was read, nil for a write.
		call    func(svc *ListService) (any, error)
		want    any
		failure string
		// silent tells that a failure is left to the caller to log.
		silent bool
	}{
		"create": {
			needs: domain.PermissionTypeWrite, failure: "failed to create list",
			expect: func(repo *mocks.MockListRepository, failure error) {
				repo.EXPECT().CreateList(gomock.Any(), "ws", gomock.Any()).DoAndReturn(func(_ context.Context, _ string, list *domain.List) error {
					assert.WithinDuration(t, time.Now(), list.CreatedAt, time.Minute)
					assert.Equal(t, list.CreatedAt, list.UpdatedAt)
					list.CreatedAt, list.UpdatedAt = time.Time{}, time.Time{}
					assert.Equal(t, managedList(), list)
					return failure
				})
			},
			call: func(svc *ListService) (any, error) { return nil, svc.CreateList(ctx, "ws", managedList()) },
		},
		"update": {
			needs: domain.PermissionTypeWrite, failure: "failed to update list",
			expect: func(repo *mocks.MockListRepository, failure error) {
				repo.EXPECT().UpdateList(gomock.Any(), "ws", gomock.Any()).DoAndReturn(func(_ context.Context, _ string, list *domain.List) error {
					assert.WithinDuration(t, time.Now(), list.UpdatedAt, time.Minute)
					list.UpdatedAt = time.Time{}
					assert.Equal(t, managedList(), list)
					return failure
				})
			},
			call: func(svc *ListService) (any, error) { return nil, svc.UpdateList(ctx, "ws", managedList()) },
		},
		"delete": {
			needs: domain.PermissionTypeWrite, failure: "failed to delete list",
			expect: func(repo *mocks.MockListRepository, failure error) {
				repo.EXPECT().DeleteList(gomock.Any(), "ws", "news").Return(failure)
			},
			call: func(svc *ListService) (any, error) { return nil, svc.DeleteList(ctx, "ws", "news") },
		},
		"read one": {
			needs: domain.PermissionTypeRead, failure: "failed to get list", want: managedList(),
			expect: func(repo *mocks.MockListRepository, failure error) {
				repo.EXPECT().GetListByID(gomock.Any(), "ws", "news").Return(managedList(), failure)
			},
			call: func(svc *ListService) (any, error) { return svc.GetListByID(ctx, "ws", "news") },
		},
		"read all": {
			needs: domain.PermissionTypeRead, failure: "failed to get lists", want: []*domain.List{managedList()},
			expect: func(repo *mocks.MockListRepository, failure error) {
				repo.EXPECT().GetLists(gomock.Any(), "ws").Return([]*domain.List{managedList()}, failure)
			},
			call: func(svc *ListService) (any, error) { return svc.GetLists(ctx, "ws", false) },
		},
		"read the statistics": {
			needs: domain.PermissionTypeRead, failure: "failed to get list stats", silent: true, want: stats,
			expect: func(repo *mocks.MockListRepository, failure error) {
				repo.EXPECT().GetListStats(gomock.Any(), "ws", "news").Return(stats, failure)
			},
			call: func(svc *ListService) (any, error) { return svc.GetListStats(ctx, "ws", "news") },
		},
	} {
		writes := tt.needs == domain.PermissionTypeWrite
		t.Run(name, func(t *testing.T) {
			f := newManagedListsFixture(t)
			f.member(domain.ResourcePermissions{Read: !writes, Write: writes})
			tt.expect(f.repo, nil)
			if writes {
				f.cache.EXPECT().Clear()
			}
			got, err := tt.call(f.svc)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
		t.Run(name+", without the right", func(t *testing.T) {
			f := newManagedListsFixture(t)
			f.member(domain.ResourcePermissions{Read: writes, Write: !writes})
			got, err := tt.call(f.svc)
			var denied *domain.PermissionError
			require.ErrorAs(t, err, &denied)
			assert.Equal(t, domain.PermissionResourceLists, denied.Resource)
			assert.Equal(t, tt.needs, denied.Permission)
			assert.Empty(t, got)
		})
		t.Run(name+", not signed in", func(t *testing.T) {
			f := newManagedListsFixture(t)
			f.auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), "ws").Return(ctx, nil, nil, errors.New("auth error"))
			got, err := tt.call(f.svc)
			assert.ErrorContains(t, err, "failed to authenticate user")
			assert.Empty(t, got)
		})
		t.Run(name+", a failure", func(t *testing.T) {
			f := newManagedListsFixture(t)
			f.member(domain.ResourcePermissions{Read: true, Write: true})
			failure := errors.New("db error")
			tt.expect(f.repo, failure)
			if !tt.silent {
				f.logger.EXPECT().Error(gomock.Any())
			}
			got, err := tt.call(f.svc)
			assert.ErrorIs(t, err, failure)
			assert.ErrorContains(t, err, tt.failure)
			assert.Empty(t, got)
		})
	}
}

// A refusal comes out as itself, for the handler, and is not logged as a failure. The list is still there, so the
// blog keeps its pages.
func TestListService_ManageLists_Refusals(t *testing.T) {
	ctx := context.Background()
	full := domain.ResourcePermissions{Read: true, Write: true}

	t.Run("an invalid list is not written", func(t *testing.T) {
		f := newManagedListsFixture(t)
		f.member(full)
		f.member(full)
		assert.ErrorContains(t, f.svc.CreateList(ctx, "ws", &domain.List{}), "invalid list")
		assert.ErrorContains(t, f.svc.UpdateList(ctx, "ws", &domain.List{}), "invalid list")
	})
	t.Run("a taken id", func(t *testing.T) {
		f := newManagedListsFixture(t)
		f.member(full)
		f.repo.EXPECT().CreateList(gomock.Any(), "ws", gomock.Any()).Return(&domain.ErrListExists{Message: "list id already exists", Deleted: true})
		var exists *domain.ErrListExists
		require.ErrorAs(t, f.svc.CreateList(ctx, "ws", managedList()), &exists)
		assert.True(t, exists.Deleted)
	})
	t.Run("a list that does not exist", func(t *testing.T) {
		f := newManagedListsFixture(t)
		f.member(full)
		f.repo.EXPECT().GetListByID(gomock.Any(), "ws", "news").Return(nil, &domain.ErrListNotFound{})
		_, err := f.svc.GetListByID(ctx, "ws", "news")
		var notFound *domain.ErrListNotFound
		assert.ErrorAs(t, err, &notFound)
	})

	// Write access to the lists does not let the caller see the automations: without the right to read them, they
	// are told by how many the list is used, and not by which.
	for _, mayRead := range []bool{true, false} {
		t.Run(fmt.Sprintf("a list that live automations use, automations.read %t", mayRead), func(t *testing.T) {
			f := newManagedListsFixture(t)
			f.member(full, domain.ResourcePermissions{Read: mayRead})
			refusal := domain.NewErrListInUse("news", "Newsletter", []domain.AutomationRef{{ID: "auto-1", Name: "Welcome series"}, {ID: "auto-2", Name: "Win-back"}})
			f.repo.EXPECT().DeleteList(gomock.Any(), "ws", "news").Return(refusal)

			err := f.svc.DeleteList(ctx, "ws", "news")
			var inUse *domain.ErrListInUse
			require.ErrorAs(t, err, &inUse)
			if mayRead {
				assert.Same(t, refusal, inUse)
				return
			}
			assert.Equal(t, "news Newsletter", inUse.ListID+" "+inUse.ListName)
			assert.Empty(t, inUse.Automations)
			assert.Equal(t, 2, inUse.AutomationCount)
			for _, automation := range refusal.Automations {
				assert.NotContains(t, err.Error(), automation.Name)
				assert.NotContains(t, err.Error(), automation.ID)
			}
		})
	}
}

func TestListService_GetLists_WithCounts(t *testing.T) {
	f := newManagedListsFixture(t)
	f.member(domain.ResourcePermissions{Read: true})
	f.repo.EXPECT().GetLists(gomock.Any(), "ws").Return([]*domain.List{{ID: "news"}, {ID: "empty"}}, nil)
	f.repo.EXPECT().CountActiveContactsByList(gomock.Any(), "ws").Return(map[string]int{"news": 7, "deleted": 2}, nil)
	lists, err := f.svc.GetLists(context.Background(), "ws", true)
	require.NoError(t, err)
	require.Len(t, lists, 2)
	require.NotNil(t, lists[0].ActiveCount)
	assert.Equal(t, 7, *lists[0].ActiveCount)
	require.NotNil(t, lists[1].ActiveCount, "0 for a list without subscribers")
	assert.Equal(t, 0, *lists[1].ActiveCount)

	f = newManagedListsFixture(t)
	f.member(domain.ResourcePermissions{Read: true})
	f.repo.EXPECT().GetLists(gomock.Any(), "ws").Return([]*domain.List{{ID: "news"}}, nil)
	f.repo.EXPECT().CountActiveContactsByList(gomock.Any(), "ws").Return(nil, errors.New("db down"))
	f.logger.EXPECT().Error(gomock.Any())
	lists, err = f.svc.GetLists(context.Background(), "ws", true)
	assert.ErrorContains(t, err, "db down")
	assert.Nil(t, lists)
}

// What the form and a call of the API without the resubscribe flag do of the row a contact has on a list. Neither
// is a choice of the contact: they never bring back someone who unsubscribed, and never ask the sending engine to.
func TestListService_SubscribeWithoutTheAccordOfTheContact(t *testing.T) {
	const (
		active, pending, unsubscribed = domain.ContactListStatusActive, domain.ContactListStatusPending, domain.ContactListStatusUnsubscribed
		bounced, complained           = domain.ContactListStatusBounced, domain.ContactListStatusComplained
	)
	earlier := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	template := &domain.TemplateReference{ID: "doi", Version: 1}
	single := &domain.List{ID: "news", Name: "News", IsPublic: true}
	confirming := &domain.List{ID: "news", Name: "News", IsPublic: true, DoubleOptInTemplate: template}
	double := &domain.List{ID: "news", Name: "News", IsPublic: true, IsDoubleOptin: true, DoubleOptInTemplate: template}
	private := &domain.List{ID: "news", Name: "News", IsDoubleOptin: true, DoubleOptInTemplate: template}
	for name, tt := range map[string]struct {
		list    *domain.List
		status  domain.ContactListStatus // "" for no row
		removed bool
		key     bool
		// flagged tells that the form gives the resubscribe flag, which is for the API.
		flagged bool
		// want is the status told, and written tells that it is written on the list.
		want    domain.ContactListStatus
		written bool
		// confirmed tells that the confirmation email is sent.
		confirmed bool
		// refused tells that nothing at all is written, not even the contact.
		refused bool
	}{
		"form, unsubscribed": {list: single, status: unsubscribed, want: unsubscribed},
		"form, unsubscribed from a list with a confirmation":         {list: confirming, status: unsubscribed, want: unsubscribed, confirmed: true},
		"form, unsubscribed from a double opt-in list":               {list: double, status: unsubscribed, want: unsubscribed, confirmed: true},
		"form with the flag, unsubscribed":                           {list: single, status: unsubscribed, flagged: true, want: unsubscribed},
		"form with the flag, unsubscribed from a double opt-in list": {list: double, status: unsubscribed, flagged: true, want: unsubscribed, confirmed: true},
		"form, unsubscribed then removed":                            {list: single, status: unsubscribed, removed: true, want: unsubscribed},
		"form, unsubscribed then removed from a double opt-in list":  {list: double, status: unsubscribed, removed: true, want: unsubscribed, confirmed: true},
		"form, waiting":                               {list: double, status: pending, want: pending, confirmed: true},
		"form, already on it":                         {list: double, status: active, want: active},
		"form, bounced":                               {list: double, status: bounced, want: active},
		"form, complained":                            {list: double, status: complained, want: active},
		"form, removed":                               {list: double, status: active, removed: true, want: pending, written: true, confirmed: true},
		"form, removed while waiting":                 {list: double, status: pending, removed: true, want: pending, written: true, confirmed: true},
		"form, not on it":                             {list: confirming, want: active, written: true},
		"form, not on a double opt-in list":           {list: double, want: pending, written: true, confirmed: true},
		"API, unsubscribed":                           {list: single, key: true, status: unsubscribed, want: unsubscribed, refused: true},
		"API, unsubscribed from a double opt-in list": {list: double, key: true, status: unsubscribed, want: unsubscribed, refused: true},
		"API, unsubscribed then removed":              {list: double, key: true, status: unsubscribed, removed: true, want: unsubscribed, refused: true},
		"API, already on it":                          {list: double, key: true, status: active, want: active},
		"API, bounced":                                {list: double, key: true, status: bounced, want: active},
		"API, complained":                             {list: double, key: true, status: complained, want: active},
		"API, waiting":                                {list: double, key: true, status: pending, want: active, written: true},
		"API, removed":                                {list: double, key: true, status: active, removed: true, want: active, written: true},
		"API, not on a private double opt-in list, which is confirmed": {list: private, key: true, want: active, written: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSendingListsFixture(t, tt.list)
			request := formRequest("news")
			request.Resubscribe = tt.flagged
			f.contacts.EXPECT().GetContactByEmail(gomock.Any(), sendingListsWorkspace, sendingListsEmail).Return(&domain.Contact{Email: sendingListsEmail}, nil).AnyTimes()
			var row *domain.ContactList
			if tt.status != "" {
				row = &domain.ContactList{Email: sendingListsEmail, ListID: "news", Status: tt.status, CreatedAt: earlier, UpdatedAt: earlier}
			}
			if tt.removed {
				row.DeletedAt = &earlier
			}
			f.reads(sendingListsEmail, "news", row).AnyTimes()
			if tt.key {
				f.key()
				if row == nil {
					f.restores()
				}
			}
			// The form of a known contact never writes it: anybody can fill it.
			if tt.key && !tt.refused {
				f.upserts()
			}
			if tt.written {
				f.rows.EXPECT().AddContactToList(gomock.Any(), sendingListsWorkspace, gomock.Any()).DoAndReturn(func(_ context.Context, _ string, written *domain.ContactList) error {
					assert.Equal(t, []string{"news", string(tt.want)}, []string{written.ListID, string(written.Status)})
					return nil
				})
			}
			if tt.confirmed && !tt.written {
				f.messages.EXPECT().HasRecentForTemplate(gomock.Any(), sendingListsWorkspace, sendingListsEmail, "doi", gomock.Any()).Return(false, nil)
			}
			// Only what the contact asked for keeps their data, and only once they are on the list.
			if !tt.key && tt.written && tt.want == active {
				f.engagement.EXPECT().Touch(gomock.Any(), sendingListsWorkspace, sendingListsEmail, gomock.Any()).Return(nil)
			}

			record := domain.NewAuditRecord("", "", "")
			results, err := f.svc.SubscribeToListsWithResults(domain.WithAuditRecord(context.Background(), record), request, tt.key)
			require.NoError(t, err)
			require.Len(t, results, 1)
			assert.Equal(t, tt.want, results[0].Status)
			assert.Equal(t, "News", results[0].ListName, "a row has no name: it is the one of the list")
			if tt.written {
				assert.Nil(t, results[0].DeletedAt, "the new subscription is told, not the removed one")
			} else {
				assert.Equal(t, earlier, results[0].UpdatedAt, "the stored row is told")
			}
			assert.Equal(t, tt.confirmed, len(f.confirmed) == 1)
			assert.False(t, record.HasMetadata(domain.AuditResubscribedListIDs))
		})
	}
}

// Each list asked for has its answer, in the order of the request. A contact refused on one list is written as
// soon as another accepts it.
func TestListService_SubscribeToListsWithResults_ReportsEveryRequestedList(t *testing.T) {
	f := newSendingListsFixture(t, &domain.List{ID: "fresh", Name: "Fresh"}, &domain.List{ID: "left", Name: "Left"}, &domain.List{ID: "on", Name: "On"})
	f.key()
	f.reads(sendingListsEmail, "left", listRow("left", domain.ContactListStatusUnsubscribed))
	f.reads(sendingListsEmail, "on", listRow("on", domain.ContactListStatusActive))
	// Only the list without a row is read again once the contact is written.
	f.reads(sendingListsEmail, "fresh", nil).Times(2)
	f.restores()
	gomock.InOrder(
		f.contacts.EXPECT().UpsertContact(gomock.Any(), sendingListsWorkspace, gomock.Any(), gomock.Any()).
			DoAndReturn(func(_ context.Context, _ string, contact *domain.Contact, _ ...domain.ContactUpsertOption) (bool, error) {
				assert.Equal(t, "Changed", contact.FirstName.String)
				return false, nil
			}),
		f.rows.EXPECT().AddContactToList(gomock.Any(), sendingListsWorkspace, gomock.Any()).
			Do(func(_ context.Context, _ string, row *domain.ContactList) { assert.Equal(t, "fresh", row.ListID) }).Return(nil),
	)
	request := formRequest("left", "fresh", "on")
	request.Contact.FirstName = &domain.NullableString{String: "Changed"}
	results, err := f.svc.SubscribeToListsWithResults(context.Background(), request, true)
	require.NoError(t, err)
	var told []string
	for _, result := range results {
		assert.Equal(t, sendingListsEmail, result.Email)
		told = append(told, result.ListID+" "+result.ListName+" "+string(result.Status))
	}
	assert.Equal(t, []string{"left Left unsubscribed", "fresh Fresh active", "on On active"}, told)
}

// The refusals that a deleted contact left come back when its address is inserted: they are read before, so that a
// call refused everywhere inserts nobody, and again after, since one can be kept or put back meanwhile.
func TestListService_SubscribeADeletedContactWhoUnsubscribed(t *testing.T) {
	ctx := context.Background()
	left := listRow("news", domain.ContactListStatusUnsubscribed)
	news := &domain.List{ID: "news", Name: "News", IsPublic: true}

	t.Run("a refused call inserts nobody", func(t *testing.T) {
		f := newSendingListsFixture(t, news)
		f.key()
		f.reads(sendingListsEmail, "news", nil)
		f.restores(left)
		results, err := f.svc.SubscribeToListsWithResults(ctx, formRequest("news"), true)
		require.NoError(t, err)
		require.Len(t, results, 1)
		assert.Equal(t, domain.ContactListStatusUnsubscribed, results[0].Status)
	})

	for _, key := range []bool{true, false} {
		t.Run(fmt.Sprintf("a refusal put back meanwhile is not written over, key %t", key), func(t *testing.T) {
			f := newSendingListsFixture(t, news)
			if key {
				f.key()
			} else {
				f.contacts.EXPECT().GetContactByEmail(gomock.Any(), sendingListsWorkspace, sendingListsEmail).Return(nil, domain.ErrContactNotFound)
			}
			gomock.InOrder(f.reads(sendingListsEmail, "news", nil), f.restores(), f.upserts(), f.reads(sendingListsEmail, "news", left))
			results, err := f.svc.SubscribeToListsWithResults(ctx, formRequest("news"), key)
			require.NoError(t, err)
			require.Len(t, results, 1)
			assert.Equal(t, domain.ContactListStatusUnsubscribed, results[0].Status)
		})
	}
}

// A subscription that fails tells no list, so that nobody reads it as done, and writes nothing after the failure.
func TestListService_SubscribeFailures(t *testing.T) {
	boom := errors.New("boom")
	news := &domain.List{ID: "news", Name: "News", IsPublic: true}
	for name, tt := range map[string]struct {
		key     bool
		listIDs []string
		setup   func(f *sendingListsFixture, request *domain.SubscribeToListsRequest)
		message string
		cause   error
	}{
		"the workspace is not read": {message: "failed to get workspace", cause: boom, setup: func(f *sendingListsFixture, _ *domain.SubscribeToListsRequest) { f.workspaceErr = boom }},
		"the lists are not read":    {message: "failed to get lists", cause: boom, setup: func(f *sendingListsFixture, _ *domain.SubscribeToListsRequest) { f.listsErr = boom }},
		"a wrong signature": {message: "invalid email verification", setup: func(_ *sendingListsFixture, request *domain.SubscribeToListsRequest) {
			request.Contact.EmailHMAC = domain.ComputeEmailHMAC("someone@example.com", sendingListsSecret)
		}},
		"a key that is refused": {key: true, message: "failed to authenticate user", cause: boom, setup: func(f *sendingListsFixture, _ *domain.SubscribeToListsRequest) {
			f.auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), sendingListsWorkspace).Return(context.Background(), nil, nil, boom)
		}},
		// The list before it is not written either.
		"a list that does not exist": {key: true, listIDs: []string{"news", "gone"}, message: "gone", setup: func(f *sendingListsFixture, _ *domain.SubscribeToListsRequest) { f.key() }},
		"the row is not read": {key: true, message: "failed to check existing subscription", cause: boom, setup: func(f *sendingListsFixture, _ *domain.SubscribeToListsRequest) {
			f.key()
			f.rows.EXPECT().GetContactListIncludingRemoved(gomock.Any(), sendingListsWorkspace, sendingListsEmail, "news").Return(nil, boom)
		}},
		"the refusals of a deleted contact are not read": {key: true, message: "boom", cause: boom, setup: func(f *sendingListsFixture, _ *domain.SubscribeToListsRequest) {
			f.key()
			f.reads(sendingListsEmail, "news", nil)
			f.restores().Return(nil, boom)
		}},
		"the contact is not written": {key: true, message: "failed to upsert contact", cause: boom, setup: func(f *sendingListsFixture, _ *domain.SubscribeToListsRequest) {
			f.key()
			f.reads(sendingListsEmail, "news", nil)
			f.restores()
			f.upserts().Return(false, boom)
		}},
		"the row is not read again": {key: true, message: "failed to check existing subscription", cause: boom, setup: func(f *sendingListsFixture, _ *domain.SubscribeToListsRequest) {
			f.key()
			f.restores()
			f.upserts()
			gomock.InOrder(f.reads(sendingListsEmail, "news", nil), f.reads(sendingListsEmail, "news", nil).Return(nil, boom))
		}},
		"the list is not written": {key: true, message: "failed to subscribe to list", cause: boom, setup: func(f *sendingListsFixture, _ *domain.SubscribeToListsRequest) {
			f.key()
			f.reads(sendingListsEmail, "news", nil).Times(2)
			f.restores()
			f.upserts()
			f.rows.EXPECT().AddContactToList(gomock.Any(), sendingListsWorkspace, gomock.Any()).Return(boom)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSendingListsFixture(t, news)
			request := formRequest("news")
			if tt.listIDs != nil {
				request.ListIDs = tt.listIDs
			}
			tt.setup(f, request)
			results, err := f.svc.SubscribeToListsWithResults(context.Background(), request, tt.key)
			require.ErrorContains(t, err, tt.message)
			if tt.cause != nil {
				assert.ErrorIs(t, err, tt.cause)
			}
			var notFound *domain.ErrListNotFound
			assert.Equal(t, tt.message == "gone", errors.As(err, &notFound), "a missing list keeps its type")
			assert.Nil(t, results)
		})
	}
}

// An API key needs the right to write lists, whatever else it may do.
func TestListService_SubscribeNeedsTheRightToWriteLists(t *testing.T) {
	f := newSendingListsFixture(t, &domain.List{ID: "news"})
	f.key(domain.UserPermissions{domain.PermissionResourceLists: {Read: true}, domain.PermissionResourceContacts: {Read: true, Write: true}})
	var denied *domain.PermissionError
	require.ErrorAs(t, f.svc.SubscribeToLists(context.Background(), formRequest("news"), true), &denied)
	assert.Equal(t, domain.PermissionResourceLists, denied.Resource)
	assert.Equal(t, domain.PermissionTypeWrite, denied.Permission)
}

// The answer without a list is an empty array, not null.
func TestListService_SubscribeToListsWithResults_NoListToTell(t *testing.T) {
	t.Run("no list asked for", func(t *testing.T) {
		f := newSendingListsFixture(t)
		f.key()
		f.upserts()
		results, err := f.svc.SubscribeToListsWithResults(context.Background(), formRequest(), true)
		require.NoError(t, err)
		assert.NotNil(t, results)
		assert.Empty(t, results)
	})
	// Dropped before anything is read, the key included.
	for _, email := range []string{"jane@mailinator.com", "Jane@YOPMAIL.com", " jane@yopmail.com "} {
		for _, key := range []bool{false, true} {
			t.Run(fmt.Sprintf("a disposable address %q, key %t", email, key), func(t *testing.T) {
				f := newSendingListsFixture(t, &domain.List{ID: "news", IsPublic: true})
				request := formRequest("news")
				request.Contact.Email = email
				results, err := f.svc.SubscribeToListsWithResults(context.Background(), request, key)
				require.NoError(t, err)
				assert.NotNil(t, results)
				assert.Empty(t, results)
			})
		}
	}
}
