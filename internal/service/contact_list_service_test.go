package service

import (
	"context"
	"errors"
	"testing"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	pkgmocks "github.com/Notifuse/notifuse/pkg/mocks"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// contactListFixture is the service of the subscriptions of a contact. Everything but the log is a strict mock.
type contactListFixture struct {
	svc           *ContactListService
	repo          *mocks.MockContactListRepository
	auth          *mocks.MockAuthService
	contacts      *mocks.MockContactRepository
	lists         *mocks.MockListRepository
	subscriptions *mocks.MockSendSubscriptions
}

const contactListEmail = "test@example.com"

func newContactListFixture(t *testing.T) *contactListFixture {
	t.Helper()
	ctrl := gomock.NewController(t)
	f := &contactListFixture{
		repo: mocks.NewMockContactListRepository(ctrl), auth: mocks.NewMockAuthService(ctrl), contacts: mocks.NewMockContactRepository(ctrl),
		lists: mocks.NewMockListRepository(ctrl), subscriptions: mocks.NewMockSendSubscriptions(ctrl),
	}
	logger := pkgmocks.NewMockLogger(ctrl)
	logger.EXPECT().WithField(gomock.Any(), gomock.Any()).Return(logger).AnyTimes()
	logger.EXPECT().Info(gomock.Any()).AnyTimes()
	logger.EXPECT().Error(gomock.Any()).AnyTimes()
	f.svc = NewContactListService(f.repo, mocks.NewMockWorkspaceRepository(ctrl), f.auth, f.contacts, f.lists, mocks.NewMockContactListRepository(ctrl), logger)
	f.svc.SetSendSubscriptions(f.subscriptions)
	return f
}

// key makes an API key with these rights ask.
func (f *contactListFixture) key(member *domain.UserWorkspace) {
	f.auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), "ws").
		DoAndReturn(func(ctx context.Context, _ string) (context.Context, *domain.User, *domain.UserWorkspace, error) {
			return ctx, &domain.User{Type: domain.UserTypeAPIKey}, member, nil
		})
}

// contactListFullAccess is a member with every right. An owner would pass without its rights being read.
func contactListFullAccess() *domain.UserWorkspace {
	return &domain.UserWorkspace{UserID: "user1", WorkspaceID: "workspace123", Role: "member", Permissions: domain.NewFullPermissions()}
}

// Each operation of the service on a contact designated by its email, with what it reads or writes.
func TestContactListService(t *testing.T) {
	ctx := context.Background()
	byEmail := domain.ContactDesignation{Email: contactListEmail}
	row := &domain.ContactList{Email: contactListEmail, ListID: "news", Status: domain.ContactListStatusActive}
	rows := []*domain.ContactList{row, {Email: contactListEmail, ListID: "vip", Status: domain.ContactListStatusPending}}
	updated := &domain.UpdateContactListStatusResult{Success: true, Message: "status updated successfully", Found: true}
	boom := errors.New("boom")
	notOnList := &domain.ErrContactListNotFound{Message: "not found"}

	for name, tt := range map[string]struct {
		needs domain.PermissionType
		call  func(s *ContactListService) (any, error)
		want  any
		// steps are the calls to the database in their order, each with what it fails with.
		steps []func(f *contactListFixture, failure error)
	}{
		"read a subscription": {
			needs: domain.PermissionTypeRead, want: row,
			call: func(s *ContactListService) (any, error) { return s.GetContactListByIDs(ctx, "ws", byEmail, "news") },
			steps: []func(*contactListFixture, error){
				func(f *contactListFixture, failure error) {
					f.repo.EXPECT().GetContactListByIDs(gomock.Any(), "ws", contactListEmail, "news").Return(row, failure)
				},
			},
		},
		"read the contacts of a list": {
			needs: domain.PermissionTypeRead, want: rows,
			call: func(s *ContactListService) (any, error) { return s.GetContactsByListID(ctx, "ws", "news") },
			steps: []func(*contactListFixture, error){
				func(f *contactListFixture, failure error) {
					f.lists.EXPECT().GetListByID(gomock.Any(), "ws", "news").Return(&domain.List{ID: "news"}, failure)
				},
				func(f *contactListFixture, failure error) {
					f.repo.EXPECT().GetContactsByListID(gomock.Any(), "ws", "news").Return(rows, failure)
				},
			},
		},
		"read the lists of a contact": {
			needs: domain.PermissionTypeRead, want: rows,
			call: func(s *ContactListService) (any, error) { return s.GetListsByContact(ctx, "ws", byEmail) },
			steps: []func(*contactListFixture, error){
				func(f *contactListFixture, failure error) {
					f.contacts.EXPECT().GetContactByEmail(gomock.Any(), "ws", contactListEmail).Return(&domain.Contact{Email: contactListEmail}, failure)
				},
				func(f *contactListFixture, failure error) {
					f.repo.EXPECT().GetListsByEmail(gomock.Any(), "ws", contactListEmail).Return(rows, failure)
				},
			},
		},
		"change a status": {
			needs: domain.PermissionTypeWrite, want: updated,
			call: func(s *ContactListService) (any, error) {
				return s.UpdateContactListStatus(ctx, "ws", byEmail, "news", domain.ContactListStatusUnsubscribed, false)
			},
			steps: []func(*contactListFixture, error){
				func(f *contactListFixture, failure error) {
					f.repo.EXPECT().GetContactListByIDs(gomock.Any(), "ws", contactListEmail, "news").Return(row, failure)
				},
				func(f *contactListFixture, failure error) {
					f.repo.EXPECT().UpdateContactListStatus(gomock.Any(), "ws", contactListEmail, "news", domain.ContactListStatusUnsubscribed).Return(failure)
				},
			},
		},
		"remove from a list": {
			needs: domain.PermissionTypeWrite,
			call: func(s *ContactListService) (any, error) {
				return nil, s.RemoveContactFromList(ctx, "ws", byEmail, "news")
			},
			steps: []func(*contactListFixture, error){
				func(f *contactListFixture, failure error) {
					f.repo.EXPECT().RemoveContactFromList(gomock.Any(), "ws", contactListEmail, "news").Return(failure)
				},
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newContactListFixture(t)
			f.key(contactListFullAccess())
			for _, step := range tt.steps {
				step(f, nil)
			}
			got, err := tt.call(f.svc)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
		for failed := range tt.steps {
			t.Run(name+", a failure", func(t *testing.T) {
				f := newContactListFixture(t)
				f.key(contactListFullAccess())
				for _, step := range tt.steps[:failed] {
					step(f, nil)
				}
				tt.steps[failed](f, boom)
				got, err := tt.call(f.svc)
				assert.ErrorIs(t, err, boom)
				assert.Empty(t, got)
			})
		}
		t.Run(name+", not signed in", func(t *testing.T) {
			f := newContactListFixture(t)
			f.auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), "ws").Return(ctx, nil, nil, boom)
			got, err := tt.call(f.svc)
			assert.ErrorIs(t, err, boom)
			assert.Empty(t, got)
		})
		// The answers say which addresses are contacts and how they stand on a list, and the writes change it: the
		// rights on the lists and on the contacts are both needed.
		for _, missing := range []domain.PermissionResource{domain.PermissionResourceLists, domain.PermissionResourceContacts} {
			t.Run(name+", without the right on the "+string(missing), func(t *testing.T) {
				f := newContactListFixture(t)
				member := contactListFullAccess()
				member.Permissions[missing] = domain.ResourcePermissions{Read: tt.needs != domain.PermissionTypeRead, Write: tt.needs != domain.PermissionTypeWrite}
				f.key(member)
				got, err := tt.call(f.svc)
				var denied *domain.PermissionError
				require.ErrorAs(t, err, &denied)
				assert.Equal(t, missing, denied.Resource)
				assert.Equal(t, tt.needs, denied.Permission)
				assert.Empty(t, got)
			})
		}
	}

	t.Run("a contact that is not on the list", func(t *testing.T) {
		f := newContactListFixture(t)
		f.key(contactListFullAccess())
		f.key(contactListFullAccess())
		f.repo.EXPECT().GetContactListByIDs(gomock.Any(), "ws", contactListEmail, "news").Return(nil, notOnList).Times(2)
		_, err := f.svc.GetContactListByIDs(ctx, "ws", byEmail, "news")
		assert.Equal(t, notOnList, err)

		result, err := f.svc.UpdateContactListStatus(ctx, "ws", byEmail, "news", domain.ContactListStatusActive, true)
		require.NoError(t, err)
		assert.Equal(t, &domain.UpdateContactListStatusResult{Success: true, Message: "contact not in list"}, result, "nothing puts them on it")
	})
}

// A change of status never takes a contact out of an opt-out. The resubscribe flag does, through the sending engine,
// and the call is audited when a refusal ended.
func TestContactListService_UpdateContactListStatus_OptOuts(t *testing.T) {
	const (
		active, pending, unsubscribed = domain.ContactListStatusActive, domain.ContactListStatusPending, domain.ContactListStatusUnsubscribed
		bounced, complained           = domain.ContactListStatusBounced, domain.ContactListStatusComplained
	)
	const updated, resubscribed = "status updated successfully", "contact resubscribed"
	boom := errors.New("boom")
	for name, tt := range map[string]struct {
		stored, status domain.ContactListStatus
		// flag is the resubscribe flag, and subscribes tells that the engine writes the subscription.
		flag, subscribes bool
		// lifted tells that a refusal was kept beside the list, and audited that the contact left one.
		lifted, audited bool
		failure         error
		// message is what is answered, "" for a refusal.
		message string
	}{
		"unsubscribed to active":           {stored: unsubscribed, status: active},
		"unsubscribed to pending":          {stored: unsubscribed, status: pending},
		"bounced to active":                {stored: bounced, status: active},
		"bounced to unsubscribed":          {stored: bounced, status: unsubscribed},
		"complained to active":             {stored: complained, status: active},
		"complained to bounced":            {stored: complained, status: bounced},
		"unsubscribed to complained":       {stored: unsubscribed, status: complained, message: updated},
		"active to unsubscribed":           {stored: active, status: unsubscribed, message: updated},
		"pending to active":                {stored: pending, status: active, message: updated},
		"flag, to another status":          {stored: active, status: pending, flag: true, message: updated},
		"flag, unsubscribed":               {stored: unsubscribed, status: active, flag: true, subscribes: true, audited: true, message: resubscribed},
		"flag, bounced":                    {stored: bounced, status: active, flag: true, subscribes: true, audited: true, message: resubscribed},
		"flag, complained":                 {stored: complained, status: active, flag: true, subscribes: true, audited: true, message: resubscribed},
		"flag, waiting":                    {stored: pending, status: active, flag: true, subscribes: true, message: updated},
		"flag, already on it":              {stored: active, status: active, flag: true, subscribes: true, message: updated},
		"flag, a refusal beside the list":  {stored: active, status: active, flag: true, subscribes: true, lifted: true, audited: true, message: resubscribed},
		"flag, unsubscribed, a failure":    {stored: unsubscribed, status: active, flag: true, subscribes: true, failure: boom},
		"flag, already on it, a failure":   {stored: active, status: active, flag: true, subscribes: true, failure: boom},
		"opted out since the row was read": {stored: active, status: pending, message: updated, failure: &domain.ErrContactListOptedOut{Status: complained}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newContactListFixture(t)
			f.key(contactListFullAccess())
			f.repo.EXPECT().GetContactListByIDs(gomock.Any(), "ws", contactListEmail, "news").
				Return(&domain.ContactList{Email: contactListEmail, ListID: "news", Status: tt.stored}, nil)
			if tt.subscribes {
				f.subscriptions.EXPECT().Subscribe(gomock.Any(), "ws", domain.SendSubscribe{Contact: contactListEmail, ListID: "news"}).
					Return(domain.SendSubscribed{RefusalLifted: tt.lifted}, tt.failure)
			} else if tt.message != "" {
				f.repo.EXPECT().UpdateContactListStatus(gomock.Any(), "ws", contactListEmail, "news", tt.status).Return(tt.failure)
			}
			record := domain.NewAuditRecord("", "", "")
			result, err := f.svc.UpdateContactListStatus(domain.WithAuditRecord(context.Background(), record), "ws",
				domain.ContactDesignation{Email: contactListEmail}, "news", tt.status, tt.flag)
			lists, _ := auditedLists(record)
			if tt.audited {
				assert.Equal(t, []string{"news"}, lists)
			} else {
				assert.Nil(t, lists)
			}
			switch {
			case tt.failure != nil:
				assert.ErrorIs(t, err, tt.failure)
				assert.Nil(t, result)
			case tt.message == "":
				var optedOut *domain.ErrContactListOptedOut
				require.ErrorAs(t, err, &optedOut)
				assert.Equal(t, tt.stored, optedOut.Status)
				assert.Nil(t, result)
			default:
				require.NoError(t, err)
				assert.Equal(t, &domain.UpdateContactListStatusResult{Success: true, Message: tt.message, Found: true}, result)
			}
		})
	}
}

// A change of status that designates its contact by id names it in the audit entry: the address it holds is the
// target, and the id is beside it.
func TestContactListService_UpdateContactListStatus_AuditNamesTheContact(t *testing.T) {
	f := newContactListFixture(t)
	f.key(contactListFullAccess())
	f.contacts.EXPECT().GetContactByID(gomock.Any(), "ws", designatedID).Return(&domain.Contact{ID: designatedID, Email: "ann@example.com"}, nil)
	f.repo.EXPECT().GetContactListByIDs(gomock.Any(), "ws", designatedID, "news").
		Return(&domain.ContactList{ContactID: designatedID, Email: "ann@example.com", ListID: "news", Status: domain.ContactListStatusUnsubscribed}, nil)
	f.subscriptions.EXPECT().Subscribe(gomock.Any(), "ws", domain.SendSubscribe{Contact: designatedID, ListID: "news"}).Return(domain.SendSubscribed{}, nil)

	record := domain.NewAuditRecord("", "", "")
	_, err := f.svc.UpdateContactListStatus(domain.WithAuditRecord(context.Background(), record), "ws",
		domain.ContactDesignation{ContactID: designatedID}, "news", domain.ContactListStatusActive, true)
	require.NoError(t, err)
	_, event := auditedLists(record)
	assert.Equal(t, []string{domain.AuditTargetContact, "ann@example.com"}, []string{event.TargetType, event.TargetID})
	assert.Equal(t, designatedID, event.Metadata[domain.AuditContactIDKey])
}
