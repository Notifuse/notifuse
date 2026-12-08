package service

import (
	"context"
	"testing"
	"time"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	pkgmocks "github.com/Notifuse/notifuse/pkg/mocks"
)

const subscribeTestContactID = "0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"

var subscribeListsAndContacts = domain.UserPermissions{
	domain.PermissionResourceLists:    {Read: true, Write: true},
	domain.PermissionResourceContacts: {Read: true, Write: true},
}

// contactWriter makes the caller an API key that may write lists and contacts.
func (m listConsentMocks) contactWriter(workspaceID string) {
	m.workspaceRepo.EXPECT().GetByID(gomock.Any(), workspaceID).Return(&domain.Workspace{ID: workspaceID, Settings: domain.WorkspaceSettings{SecretKey: "k"}}, nil)
	m.auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(context.Background(), &domain.User{ID: "u", Type: domain.UserTypeAPIKey}, &domain.UserWorkspace{
		UserID: "u", WorkspaceID: workspaceID, Role: "member", Permissions: subscribeListsAndContacts,
	}, nil)
}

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
		designates  bool
	}{
		{name: "a public form designates by email alone", want: domain.ContactUpsertOptions{EmailOnly: true}},
		{name: "an API key that cannot write contacts designates by email alone", bearer: true, permissions: listsOnly, want: domain.ContactUpsertOptions{EmailOnly: true}},
		{name: "an API key that writes contacts designates by any identifier", bearer: true, permissions: listsAndContacts, want: domain.ContactUpsertOptions{}, designates: true},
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
			if tc.designates {
				// The external_id is looked up, and nobody has it yet.
				m.contactRepo.EXPECT().GetContactByExternalID(gomock.Any(), workspaceID, "user-42").Return(nil, domain.ErrContactNotFound)
			}

			var got *domain.ContactUpsertOptions
			var written domain.Contact
			m.contactRepo.EXPECT().UpsertContact(gomock.Any(), workspaceID, gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, _ string, contact *domain.Contact, opts ...domain.ContactUpsertOption) (bool, error) {
				options := domain.ApplyContactUpsertOptions(opts...)
				got = &options
				written = *contact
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
			// The identifiers a caller may not use are dropped before anything is read.
			assert.Equal(t, tc.designates, written.ExternalID != nil)
		})
	}
}

// A caller that may not designate a contact by its id has it dropped: the id of somebody
// else's contact, or of nobody, changes nothing and tells nothing.
func TestListService_SubscribeToLists_PublicFormIgnoresAContactID(t *testing.T) {
	const workspaceID = "workspace123"
	const email = "new@example.com"
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()
	svc, m := newListConsentService(ctrl)

	m.workspaceRepo.EXPECT().GetByID(gomock.Any(), workspaceID).Return(&domain.Workspace{ID: workspaceID}, nil)
	m.contactRepo.EXPECT().GetContactByEmail(gomock.Any(), workspaceID, email).Return(nil, nil)
	m.repo.EXPECT().GetLists(gomock.Any(), workspaceID).Return([]*domain.List{{ID: "list1", Name: "News", IsPublic: true}}, nil)
	m.contactList.EXPECT().GetContactListIncludingRemoved(gomock.Any(), workspaceID, email, "list1").Return(nil, &domain.ErrContactListNotFound{Message: "not found"}).Times(2)
	m.contactList.EXPECT().GetOptOutsRestoredOnInsert(gomock.Any(), workspaceID, email, []string{"list1"}).Return(nil, nil)
	m.contactRepo.EXPECT().UpsertContact(gomock.Any(), workspaceID, gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, _ string, contact *domain.Contact, _ ...domain.ContactUpsertOption) (bool, error) {
		assert.Empty(t, contact.ID, "the id of the request is dropped")
		return true, nil
	})
	m.contactList.EXPECT().AddContactToList(gomock.Any(), workspaceID, gomock.Any()).Return(nil)

	require.NoError(t, svc.SubscribeToLists(context.Background(), &domain.SubscribeToListsRequest{
		WorkspaceID: workspaceID,
		Contact:     domain.Contact{ID: subscribeTestContactID, Email: email},
		ListIDs:     []string{"list1"},
	}, false))
}

// Without an email, a caller that designates by email alone designates nobody: the request
// is refused before anything is read.
func TestListService_SubscribeToLists_EmailOnlyCallerNeedsAnEmail(t *testing.T) {
	const workspaceID = "workspace123"
	for name, bearer := range map[string]bool{"a public form": false, "an API key that cannot write contacts": true} {
		t.Run(name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			defer ctrl.Finish()
			svc, m := newListConsentService(ctrl)
			m.workspaceRepo.EXPECT().GetByID(gomock.Any(), workspaceID).Return(&domain.Workspace{ID: workspaceID}, nil)
			if bearer {
				m.auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(context.Background(), &domain.User{ID: "u", Type: domain.UserTypeAPIKey}, &domain.UserWorkspace{
					UserID: "u", WorkspaceID: workspaceID, Role: "member",
					Permissions: domain.UserPermissions{domain.PermissionResourceLists: {Read: true, Write: true}},
				}, nil)
			}

			err := svc.SubscribeToLists(context.Background(), &domain.SubscribeToListsRequest{
				WorkspaceID: workspaceID,
				Contact:     domain.Contact{ID: subscribeTestContactID, ExternalID: &domain.NullableString{String: "user-42"}},
				ListIDs:     []string{"list1"},
			}, bearer)
			assert.ErrorIs(t, err, domain.ErrContactEmailRequired)
		})
	}
}

// A contact writer names an existing contact by its id: the contact's rows are read and
// written by that id, whatever email the request gives it. The upsert can change the email,
// and the contact then inherits the opt-outs left at its new address: every plan is made
// again from what is stored after the upsert.
func TestListService_SubscribeToLists_DesignatedContactIsReadAndWrittenByItsID(t *testing.T) {
	const workspaceID = "workspace123"
	lists := []*domain.List{{ID: "kept", Name: "Kept"}, {ID: "new", Name: "New"}}
	notFound := &domain.ErrContactListNotFound{Message: "not found"}

	for name, request := range map[string]domain.Contact{
		"by its id":          {ID: subscribeTestContactID, Email: "new@example.com"},
		"by its external_id": {Email: "new@example.com", ExternalID: &domain.NullableString{String: "user-42"}},
		"without an email":   {ID: subscribeTestContactID},
	} {
		t.Run(name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			defer ctrl.Finish()
			svc, m := newListConsentService(ctrl)
			m.contactWriter(workspaceID)
			m.repo.EXPECT().GetLists(gomock.Any(), workspaceID).Return(lists, nil)

			stored := &domain.Contact{ID: subscribeTestContactID, Email: "old@example.com"}
			if request.ID != "" {
				m.contactRepo.EXPECT().GetContactByID(gomock.Any(), workspaceID, subscribeTestContactID).Return(stored, nil)
			} else {
				m.contactRepo.EXPECT().GetContactByExternalID(gomock.Any(), workspaceID, "user-42").Return(stored, nil)
			}

			active := &domain.ContactList{ContactID: subscribeTestContactID, Email: "old@example.com", ListID: "kept", Status: domain.ContactListStatusActive}
			inherited := &domain.ContactList{ContactID: subscribeTestContactID, Email: "new@example.com", ListID: "kept", Status: domain.ContactListStatusBounced}
			gomock.InOrder(
				// Before the upsert: both lists, by the id of the contact.
				m.contactList.EXPECT().GetContactListIncludingRemoved(gomock.Any(), workspaceID, subscribeTestContactID, "kept").Return(active, nil),
				m.contactList.EXPECT().GetContactListIncludingRemoved(gomock.Any(), workspaceID, subscribeTestContactID, "new").Return(nil, notFound),
				m.contactRepo.EXPECT().UpsertContact(gomock.Any(), workspaceID, gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, _ string, contact *domain.Contact, _ ...domain.ContactUpsertOption) (bool, error) {
					contact.ID, contact.Email = subscribeTestContactID, "new@example.com"
					return false, nil
				}),
				// After it: both again, the list that had a row included.
				m.contactList.EXPECT().GetContactListIncludingRemoved(gomock.Any(), workspaceID, subscribeTestContactID, "kept").Return(inherited, nil),
				m.contactList.EXPECT().GetContactListIncludingRemoved(gomock.Any(), workspaceID, subscribeTestContactID, "new").Return(nil, notFound),
			)
			// No GetOptOutsRestoredOnInsert: the contact exists, nothing is inserted.
			m.contactList.EXPECT().AddContactToList(gomock.Any(), workspaceID, gomock.Any()).DoAndReturn(func(_ context.Context, _ string, row *domain.ContactList) error {
				assert.Equal(t, subscribeTestContactID, row.ContactID)
				assert.Equal(t, "new", row.ListID)
				return nil
			})

			results, err := svc.SubscribeToListsWithResults(context.Background(), &domain.SubscribeToListsRequest{
				WorkspaceID: workspaceID, Contact: request, ListIDs: []string{"kept", "new"},
			}, true)
			require.NoError(t, err)
			require.Len(t, results, 2)
			assert.Equal(t, domain.ContactListStatusBounced, results[0].Status, "the bounce inherited at the new address is reported, not the row read before the upsert")
			assert.Equal(t, domain.ContactListStatusActive, results[1].Status)
		})
	}
}

// An id that designates nobody is an error whatever else the request gives, and an
// external_id nobody has leaves the email to designate, or create, the contact: without an
// email there is nobody to subscribe.
func TestListService_SubscribeToLists_ContactWriterDesignatingNobody(t *testing.T) {
	const workspaceID = "workspace123"

	t.Run("an unknown id is not found, and nothing is written", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()
		svc, m := newListConsentService(ctrl)
		m.contactWriter(workspaceID)
		m.repo.EXPECT().GetLists(gomock.Any(), workspaceID).Return([]*domain.List{{ID: "list1", Name: "News"}}, nil)
		m.contactRepo.EXPECT().GetContactByID(gomock.Any(), workspaceID, subscribeTestContactID).Return(nil, domain.ErrContactNotFound)

		err := svc.SubscribeToLists(context.Background(), &domain.SubscribeToListsRequest{
			WorkspaceID: workspaceID,
			Contact:     domain.Contact{ID: subscribeTestContactID, Email: "known@example.com"},
			ListIDs:     []string{"list1"},
		}, true)
		assert.ErrorIs(t, err, domain.ErrContactNotFound)
	})

	t.Run("an unknown external_id without an email cannot create a contact", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()
		svc, m := newListConsentService(ctrl)
		m.contactWriter(workspaceID)
		m.repo.EXPECT().GetLists(gomock.Any(), workspaceID).Return([]*domain.List{{ID: "list1", Name: "News"}}, nil)
		m.contactRepo.EXPECT().GetContactByExternalID(gomock.Any(), workspaceID, "user-42").Return(nil, domain.ErrContactNotFound)

		err := svc.SubscribeToLists(context.Background(), &domain.SubscribeToListsRequest{
			WorkspaceID: workspaceID,
			Contact:     domain.Contact{ExternalID: &domain.NullableString{String: "user-42"}},
			ListIDs:     []string{"list1"},
		}, true)
		assert.ErrorIs(t, err, domain.ErrContactEmailRequired)
	})

	t.Run("a lookup that fails is returned", func(t *testing.T) {
		for name, request := range map[string]domain.Contact{
			"by id":          {ID: subscribeTestContactID, Email: "a@example.com"},
			"by external_id": {Email: "a@example.com", ExternalID: &domain.NullableString{String: "user-42"}},
		} {
			t.Run(name, func(t *testing.T) {
				ctrl := gomock.NewController(t)
				defer ctrl.Finish()
				svc, m := newListConsentService(ctrl)
				m.contactWriter(workspaceID)
				m.repo.EXPECT().GetLists(gomock.Any(), workspaceID).Return([]*domain.List{{ID: "list1", Name: "News"}}, nil)
				m.contactRepo.EXPECT().GetContactByID(gomock.Any(), workspaceID, gomock.Any()).Return(nil, assert.AnError).AnyTimes()
				m.contactRepo.EXPECT().GetContactByExternalID(gomock.Any(), workspaceID, gomock.Any()).Return(nil, assert.AnError).AnyTimes()

				err := svc.SubscribeToLists(context.Background(), &domain.SubscribeToListsRequest{
					WorkspaceID: workspaceID, Contact: request, ListIDs: []string{"list1"},
				}, true)
				assert.ErrorIs(t, err, assert.AnError)
			})
		}
	})
}

// A public form reaching a known contact writes that contact's rows by its id, and their
// own subscription counts for the engagement clock of that contact.
func TestListService_SubscribeToLists_PublicFormWritesTheRowsOfTheKnownContactByItsID(t *testing.T) {
	const workspaceID = "workspace123"
	const email = "known@example.com"
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()
	svc, m := newListConsentService(ctrl)
	engagement := mocks.NewMockContactEngagementRepository(ctrl)
	logger := pkgmocks.NewMockLogger(ctrl)
	svc.SetEngagementRecorder(NewEngagementRecorder(engagement, logger))

	m.workspaceRepo.EXPECT().GetByID(gomock.Any(), workspaceID).Return(&domain.Workspace{ID: workspaceID}, nil)
	m.contactRepo.EXPECT().GetContactByEmail(gomock.Any(), workspaceID, email).Return(&domain.Contact{ID: subscribeTestContactID, Email: email}, nil)
	m.repo.EXPECT().GetLists(gomock.Any(), workspaceID).Return([]*domain.List{{ID: "list1", Name: "News", IsPublic: true}}, nil)
	m.contactList.EXPECT().GetContactListIncludingRemoved(gomock.Any(), workspaceID, subscribeTestContactID, "list1").Return(nil, &domain.ErrContactListNotFound{Message: "not found"})
	m.contactList.EXPECT().AddContactToList(gomock.Any(), workspaceID, gomock.Any()).DoAndReturn(func(_ context.Context, _ string, row *domain.ContactList) error {
		assert.Equal(t, subscribeTestContactID, row.ContactID)
		return nil
	})
	engagement.EXPECT().Touch(gomock.Any(), workspaceID, subscribeTestContactID, gomock.Any()).DoAndReturn(func(context.Context, string, string, time.Time) error { return nil })

	require.NoError(t, svc.SubscribeToLists(context.Background(), &domain.SubscribeToListsRequest{
		WorkspaceID: workspaceID, Contact: domain.Contact{Email: email}, ListIDs: []string{"list1"},
	}, false))
}

// A request refused on every list it names writes no contact, but answers its identifiers as
// the upsert would have: identifiers of different contacts are a conflict, whether or not the
// contact is then written.
func TestListService_SubscribeToLists_RefusedRequestStillAnswersAnIdentityConflict(t *testing.T) {
	const workspaceID = "workspace123"
	const otherID = "0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5c"
	stored := &domain.Contact{ID: subscribeTestContactID, Email: "old@example.com"}
	other := &domain.Contact{ID: otherID, Email: "taken@example.com"}

	cases := []struct {
		name     string
		request  domain.Contact
		expect   func(m listConsentMocks)
		conflict bool
	}{
		{
			name:    "an id and the email of another contact",
			request: domain.Contact{ID: subscribeTestContactID, Email: "taken@example.com"},
			expect: func(m listConsentMocks) {
				m.contactRepo.EXPECT().GetContactByID(gomock.Any(), workspaceID, subscribeTestContactID).Return(stored, nil)
				m.contactRepo.EXPECT().GetContactByEmail(gomock.Any(), workspaceID, "taken@example.com").Return(other, nil)
			},
			conflict: true,
		},
		{
			name:    "an external_id and the email of another contact",
			request: domain.Contact{Email: "taken@example.com", ExternalID: &domain.NullableString{String: "user-42"}},
			expect: func(m listConsentMocks) {
				m.contactRepo.EXPECT().GetContactByExternalID(gomock.Any(), workspaceID, "user-42").Return(stored, nil)
				m.contactRepo.EXPECT().GetContactByEmail(gomock.Any(), workspaceID, "taken@example.com").Return(other, nil)
			},
			conflict: true,
		},
		{
			name:    "an id and the external_id of another contact",
			request: domain.Contact{ID: subscribeTestContactID, ExternalID: &domain.NullableString{String: "user-43"}},
			expect: func(m listConsentMocks) {
				m.contactRepo.EXPECT().GetContactByID(gomock.Any(), workspaceID, subscribeTestContactID).Return(stored, nil)
				m.contactRepo.EXPECT().GetContactByExternalID(gomock.Any(), workspaceID, "user-43").Return(other, nil)
			},
			conflict: true,
		},
		{
			name:    "an id and an email nobody holds",
			request: domain.Contact{ID: subscribeTestContactID, Email: "free@example.com"},
			expect: func(m listConsentMocks) {
				m.contactRepo.EXPECT().GetContactByID(gomock.Any(), workspaceID, subscribeTestContactID).Return(stored, nil)
				m.contactRepo.EXPECT().GetContactByEmail(gomock.Any(), workspaceID, "free@example.com").Return(nil, domain.ErrContactNotFound)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			defer ctrl.Finish()
			svc, m := newListConsentService(ctrl)
			m.contactWriter(workspaceID)
			m.repo.EXPECT().GetLists(gomock.Any(), workspaceID).Return([]*domain.List{{ID: "news", Name: "News"}}, nil)
			tc.expect(m)
			// The contact left the list: the request, without the resubscribe flag, is refused there.
			m.contactList.EXPECT().GetContactListIncludingRemoved(gomock.Any(), workspaceID, subscribeTestContactID, "news").
				Return(&domain.ContactList{ContactID: subscribeTestContactID, Email: "old@example.com", ListID: "news", Status: domain.ContactListStatusUnsubscribed}, nil)
			m.contactRepo.EXPECT().UpsertContact(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)

			results, err := svc.SubscribeToListsWithResults(context.Background(), &domain.SubscribeToListsRequest{
				WorkspaceID: workspaceID, Contact: tc.request, ListIDs: []string{"news"},
			}, true)
			if tc.conflict {
				var conflict *domain.ErrContactIdentityConflict
				require.ErrorAs(t, err, &conflict)
				return
			}
			require.NoError(t, err)
			require.Len(t, results, 1)
			assert.Equal(t, domain.ContactListStatusUnsubscribed, results[0].Status)
		})
	}
}

// An id that is not a UUID can be no contact's: a caller that may designate a contact by its
// id is refused, before anything is read; any other caller ignores it.
func TestListService_SubscribeToLists_AnIDThatIsNotAUUID(t *testing.T) {
	const workspaceID = "workspace123"

	t.Run("a contact writer is refused", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()
		svc, m := newListConsentService(ctrl)
		m.contactWriter(workspaceID)
		m.repo.EXPECT().GetLists(gomock.Any(), workspaceID).Return([]*domain.List{{ID: "news", Name: "News"}}, nil).AnyTimes()
		m.contactRepo.EXPECT().GetContactByID(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
		m.contactRepo.EXPECT().UpsertContact(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)

		err := svc.SubscribeToLists(context.Background(), &domain.SubscribeToListsRequest{
			WorkspaceID: workspaceID,
			Contact:     domain.Contact{ID: "crm-42", Email: "ann@example.com"},
			ListIDs:     []string{"news"},
		}, true)
		assert.ErrorIs(t, err, domain.ErrContactIDNotUUID)
	})
}
