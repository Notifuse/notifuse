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

func setupTest(t *testing.T) (
	*mocks.MockContactListRepository,
	*mocks.MockAuthService,
	*mocks.MockContactRepository,
	*mocks.MockListRepository,
	*ContactListService,
	*gomock.Controller,
) {
	ctrl := gomock.NewController(t)
	mockRepo := mocks.NewMockContactListRepository(ctrl)
	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockAuthService := mocks.NewMockAuthService(ctrl)
	mockContactRepo := mocks.NewMockContactRepository(ctrl)
	mockListRepo := mocks.NewMockListRepository(ctrl)
	mockContactListRepo := mocks.NewMockContactListRepository(ctrl)
	mockLogger := pkgmocks.NewMockLogger(ctrl)

	// Set up logger expectations
	mockLogger.EXPECT().WithField(gomock.Any(), gomock.Any()).Return(mockLogger).AnyTimes()
	mockLogger.EXPECT().WithFields(gomock.Any()).Return(mockLogger).AnyTimes()
	mockLogger.EXPECT().Info(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Warn(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Error(gomock.Any()).AnyTimes()

	service := NewContactListService(mockRepo, mockWorkspaceRepo, mockAuthService, mockContactRepo, mockListRepo, mockContactListRepo, mockLogger)

	return mockRepo, mockAuthService, mockContactRepo, mockListRepo, service, ctrl
}

// contactListFullAccess builds a member row — role "member", not "owner", so
// HasPermission actually consults the grants — holding read+write on every
// resource, for the cases that exercise the code past the permission gates.
func contactListFullAccess() *domain.UserWorkspace {
	return &domain.UserWorkspace{
		UserID:      "user1",
		WorkspaceID: "workspace123",
		Role:        "member",
		Permissions: domain.NewFullPermissions(),
	}
}

func TestContactListService_GetContactListByIDs(t *testing.T) {
	mockRepo, mockAuthService, _, _, service, ctrl := setupTest(t)
	defer ctrl.Finish()

	ctx := context.Background()
	workspaceID := "workspace123"
	email := "test@example.com"
	listID := "list123"

	t.Run("successful retrieval", func(t *testing.T) {
		expectedContactList := &domain.ContactList{
			Email:  email,
			ListID: listID,
			Status: domain.ContactListStatusActive,
		}

		mockAuthService.EXPECT().
			AuthenticateUserForWorkspace(ctx, workspaceID).
			Return(ctx, &domain.User{}, contactListFullAccess(), nil)

		mockRepo.EXPECT().
			GetContactListByIDs(gomock.Any(), workspaceID, email, listID).
			Return(expectedContactList, nil)

		result, err := service.GetContactListByIDs(ctx, workspaceID, domain.ContactDesignation{Email: email}, listID)
		require.NoError(t, err)
		require.Equal(t, expectedContactList, result)
	})

	t.Run("authentication error", func(t *testing.T) {
		mockAuthService.EXPECT().
			AuthenticateUserForWorkspace(ctx, workspaceID).
			Return(ctx, nil, nil, errors.New("auth error"))

		result, err := service.GetContactListByIDs(ctx, workspaceID, domain.ContactDesignation{Email: email}, listID)
		require.Error(t, err)
		require.Nil(t, result)
	})

	// The answer says whether an address is a contact and how it stands on the list.
	t.Run("either access alone is refused", func(t *testing.T) {
		for granted, missing := range map[domain.PermissionResource]domain.PermissionResource{
			domain.PermissionResourceLists:    domain.PermissionResourceContacts,
			domain.PermissionResourceContacts: domain.PermissionResourceLists,
		} {
			mockAuthService.EXPECT().
				AuthenticateUserForWorkspace(ctx, workspaceID).
				Return(ctx, &domain.User{}, &domain.UserWorkspace{Role: "member", Permissions: domain.UserPermissions{
					granted: domain.ResourcePermissions{Read: true},
				}}, nil)

			result, err := service.GetContactListByIDs(ctx, workspaceID, domain.ContactDesignation{Email: email}, listID)
			var denied *domain.PermissionError
			require.ErrorAs(t, err, &denied)
			require.Equal(t, missing, denied.Resource)
			require.Nil(t, result)
		}
	})

	t.Run("not found error", func(t *testing.T) {
		mockAuthService.EXPECT().
			AuthenticateUserForWorkspace(ctx, workspaceID).
			Return(ctx, &domain.User{}, contactListFullAccess(), nil)

		mockRepo.EXPECT().
			GetContactListByIDs(gomock.Any(), workspaceID, email, listID).
			Return(nil, &domain.ErrContactListNotFound{Message: "not found"})

		result, err := service.GetContactListByIDs(ctx, workspaceID, domain.ContactDesignation{Email: email}, listID)
		require.Error(t, err)
		require.Nil(t, result)
	})
}

func TestContactListService_GetContactsByListID(t *testing.T) {
	mockRepo, mockAuthService, _, mockListRepo, service, ctrl := setupTest(t)
	defer ctrl.Finish()

	ctx := context.Background()
	workspaceID := "workspace123"
	listID := "list123"

	t.Run("successful retrieval", func(t *testing.T) {
		expectedContacts := []*domain.ContactList{
			{
				Email:  "test1@example.com",
				ListID: listID,
				Status: domain.ContactListStatusActive,
			},
			{
				Email:  "test2@example.com",
				ListID: listID,
				Status: domain.ContactListStatusActive,
			},
		}

		mockAuthService.EXPECT().
			AuthenticateUserForWorkspace(ctx, workspaceID).
			Return(ctx, &domain.User{}, contactListFullAccess(), nil)

		mockListRepo.EXPECT().
			GetListByID(gomock.Any(), workspaceID, listID).
			Return(&domain.List{ID: listID}, nil)

		mockRepo.EXPECT().
			GetContactsByListID(gomock.Any(), workspaceID, listID).
			Return(expectedContacts, nil)

		result, err := service.GetContactsByListID(ctx, workspaceID, listID)
		require.NoError(t, err)
		require.Equal(t, expectedContacts, result)
	})

	t.Run("authentication error", func(t *testing.T) {
		mockAuthService.EXPECT().
			AuthenticateUserForWorkspace(ctx, workspaceID).
			Return(ctx, nil, nil, errors.New("auth error"))

		result, err := service.GetContactsByListID(ctx, workspaceID, listID)
		require.Error(t, err)
		require.Nil(t, result)
	})

	t.Run("list not found", func(t *testing.T) {
		mockAuthService.EXPECT().
			AuthenticateUserForWorkspace(ctx, workspaceID).
			Return(ctx, &domain.User{}, contactListFullAccess(), nil)

		mockListRepo.EXPECT().
			GetListByID(gomock.Any(), workspaceID, listID).
			Return(nil, errors.New("not found"))

		result, err := service.GetContactsByListID(ctx, workspaceID, listID)
		require.Error(t, err)
		require.Nil(t, result)
	})
}

func TestContactListService_GetListsByEmail(t *testing.T) {
	mockRepo, mockAuthService, mockContactRepo, _, service, ctrl := setupTest(t)
	defer ctrl.Finish()

	ctx := context.Background()
	workspaceID := "workspace123"
	email := "test@example.com"

	t.Run("successful retrieval", func(t *testing.T) {
		expectedLists := []*domain.ContactList{
			{
				Email:  email,
				ListID: "list1",
				Status: domain.ContactListStatusActive,
			},
			{
				Email:  email,
				ListID: "list2",
				Status: domain.ContactListStatusActive,
			},
		}

		mockAuthService.EXPECT().
			AuthenticateUserForWorkspace(ctx, workspaceID).
			Return(ctx, &domain.User{}, contactListFullAccess(), nil)

		mockContactRepo.EXPECT().
			GetContactByEmail(gomock.Any(), workspaceID, email).
			Return(&domain.Contact{Email: email}, nil)

		mockRepo.EXPECT().
			GetListsByEmail(gomock.Any(), workspaceID, email).
			Return(expectedLists, nil)

		result, err := service.GetListsByContact(ctx, workspaceID, domain.ContactDesignation{Email: email})
		require.NoError(t, err)
		require.Equal(t, expectedLists, result)
	})

	t.Run("authentication error", func(t *testing.T) {
		mockAuthService.EXPECT().
			AuthenticateUserForWorkspace(ctx, workspaceID).
			Return(ctx, nil, nil, errors.New("auth error"))

		result, err := service.GetListsByContact(ctx, workspaceID, domain.ContactDesignation{Email: email})
		require.Error(t, err)
		require.Nil(t, result)
	})

	t.Run("contact not found", func(t *testing.T) {
		mockAuthService.EXPECT().
			AuthenticateUserForWorkspace(ctx, workspaceID).
			Return(ctx, &domain.User{}, contactListFullAccess(), nil)

		mockContactRepo.EXPECT().
			GetContactByEmail(gomock.Any(), workspaceID, email).
			Return(nil, errors.New("not found"))

		result, err := service.GetListsByContact(ctx, workspaceID, domain.ContactDesignation{Email: email})
		require.Error(t, err)
		require.Nil(t, result)
	})
}

func TestContactListService_UpdateContactListStatus(t *testing.T) {
	mockRepo, mockAuthService, _, _, service, ctrl := setupTest(t)
	defer ctrl.Finish()

	ctx := context.Background()
	workspaceID := "workspace123"
	email := "test@example.com"
	listID := "list123"
	newStatus := domain.ContactListStatusUnsubscribed

	t.Run("successful update", func(t *testing.T) {
		mockAuthService.EXPECT().
			AuthenticateUserForWorkspace(ctx, workspaceID).
			Return(ctx, &domain.User{}, contactListFullAccess(), nil)

		mockRepo.EXPECT().
			GetContactListByIDs(gomock.Any(), workspaceID, email, listID).
			Return(&domain.ContactList{
				Email:  email,
				ListID: listID,
				Status: domain.ContactListStatusActive,
			}, nil)

		mockRepo.EXPECT().
			UpdateContactListStatus(gomock.Any(), workspaceID, email, listID, newStatus).
			Return(nil)

		result, err := service.UpdateContactListStatus(ctx, workspaceID, domain.ContactDesignation{Email: email}, listID, newStatus, false)
		require.NoError(t, err)
		require.NotNil(t, result)
		require.True(t, result.Success)
		require.Equal(t, "status updated successfully", result.Message)
		require.True(t, result.Found)
	})

	t.Run("authentication error", func(t *testing.T) {
		mockAuthService.EXPECT().
			AuthenticateUserForWorkspace(ctx, workspaceID).
			Return(ctx, nil, nil, errors.New("auth error"))

		result, err := service.UpdateContactListStatus(ctx, workspaceID, domain.ContactDesignation{Email: email}, listID, newStatus, false)
		require.Error(t, err)
		require.Nil(t, result)
	})

	t.Run("contact list not found - returns success with message", func(t *testing.T) {
		mockAuthService.EXPECT().
			AuthenticateUserForWorkspace(ctx, workspaceID).
			Return(ctx, &domain.User{}, contactListFullAccess(), nil)

		mockRepo.EXPECT().
			GetContactListByIDs(gomock.Any(), workspaceID, email, listID).
			Return(nil, &domain.ErrContactListNotFound{Message: "not found"})

		result, err := service.UpdateContactListStatus(ctx, workspaceID, domain.ContactDesignation{Email: email}, listID, newStatus, false)
		require.NoError(t, err)
		require.NotNil(t, result)
		require.True(t, result.Success)
		require.Equal(t, "contact not in list", result.Message)
		require.False(t, result.Found)
	})

	t.Run("update error", func(t *testing.T) {
		mockAuthService.EXPECT().
			AuthenticateUserForWorkspace(ctx, workspaceID).
			Return(ctx, &domain.User{}, contactListFullAccess(), nil)

		mockRepo.EXPECT().
			GetContactListByIDs(gomock.Any(), workspaceID, email, listID).
			Return(&domain.ContactList{
				Email:  email,
				ListID: listID,
				Status: domain.ContactListStatusActive,
			}, nil)

		mockRepo.EXPECT().
			UpdateContactListStatus(gomock.Any(), workspaceID, email, listID, newStatus).
			Return(errors.New("update error"))

		result, err := service.UpdateContactListStatus(ctx, workspaceID, domain.ContactDesignation{Email: email}, listID, newStatus, false)
		require.Error(t, err)
		require.Nil(t, result)
	})
}

func TestContactListService_RemoveContactFromList(t *testing.T) {
	mockRepo, mockAuthService, _, _, service, ctrl := setupTest(t)
	defer ctrl.Finish()

	ctx := context.Background()
	workspaceID := "workspace123"
	email := "test@example.com"
	listID := "list123"

	t.Run("successful removal", func(t *testing.T) {
		mockAuthService.EXPECT().
			AuthenticateUserForWorkspace(ctx, workspaceID).
			Return(ctx, &domain.User{}, contactListFullAccess(), nil)

		mockRepo.EXPECT().
			RemoveContactFromList(gomock.Any(), workspaceID, email, listID).
			Return(nil)

		err := service.RemoveContactFromList(ctx, workspaceID, domain.ContactDesignation{Email: email}, listID)
		require.NoError(t, err)
	})

	t.Run("authentication error", func(t *testing.T) {
		mockAuthService.EXPECT().
			AuthenticateUserForWorkspace(ctx, workspaceID).
			Return(ctx, nil, nil, errors.New("auth error"))

		err := service.RemoveContactFromList(ctx, workspaceID, domain.ContactDesignation{Email: email}, listID)
		require.Error(t, err)
	})

	t.Run("not found error", func(t *testing.T) {
		mockAuthService.EXPECT().
			AuthenticateUserForWorkspace(ctx, workspaceID).
			Return(ctx, &domain.User{}, contactListFullAccess(), nil)

		mockRepo.EXPECT().
			RemoveContactFromList(gomock.Any(), workspaceID, email, listID).
			Return(&domain.ErrContactListNotFound{Message: "not found"})

		err := service.RemoveContactFromList(ctx, workspaceID, domain.ContactDesignation{Email: email}, listID)
		require.Error(t, err)
	})
}

// TestContactListService_PermissionEnforcement verifies that every contact-list
// operation enforces the permissions it needs. Each case grants everything the
// method requires except one, so the test fails both if a check is missing AND if
// a method is gated on the wrong permission type (a read/write swap). No repo
// expectations are set, so gomock also fails if anything beyond the gate runs.
//
// Each case also pins WHICH resource and verb the refusal names. The fixture
// holds two resources, so a gate on the wrong one still denies and a
// type-only assertion would pass; and both fields reach the client, since
// writePermissionError puts them on the wire.
//
// The two enumerating reads and both writes require a contacts grant on top of
// the lists one: they read or edit subscriber identities, not just list metadata.
func TestContactListService_PermissionEnforcement(t *testing.T) {
	// role "member" (not "owner") so HasPermission actually consults the grants.
	member := func(lists, contacts domain.ResourcePermissions) *domain.UserWorkspace {
		return &domain.UserWorkspace{
			UserID:      "user1",
			WorkspaceID: "workspace123",
			Role:        "member",
			Permissions: domain.UserPermissions{
				domain.PermissionResourceLists:    lists,
				domain.PermissionResourceContacts: contacts,
			},
		}
	}
	readOnly := domain.ResourcePermissions{Read: true}
	writeOnly := domain.ResourcePermissions{Write: true}
	full := domain.ResourcePermissions{Read: true, Write: true}

	ctx := context.Background()
	workspaceID := "workspace123"
	email := "test@example.com"
	listID := "list123"

	cases := []struct {
		name          string
		userWorkspace *domain.UserWorkspace
		resource      domain.PermissionResource
		permission    domain.PermissionType
		call          func(s *ContactListService, ctx context.Context) error
	}{
		{"GetContactListByIDs without lists read", member(writeOnly, full),
			domain.PermissionResourceLists, domain.PermissionTypeRead,
			func(s *ContactListService, ctx context.Context) error {
				_, err := s.GetContactListByIDs(ctx, workspaceID, domain.ContactDesignation{ContactID: designatedID, Email: email}, listID)
				return err
			}},
		{"GetContactsByListID without lists read", member(writeOnly, full),
			domain.PermissionResourceLists, domain.PermissionTypeRead,
			func(s *ContactListService, ctx context.Context) error {
				_, err := s.GetContactsByListID(ctx, workspaceID, listID)
				return err
			}},
		{"GetContactsByListID with lists read but without contacts read", member(readOnly, writeOnly),
			domain.PermissionResourceContacts, domain.PermissionTypeRead,
			func(s *ContactListService, ctx context.Context) error {
				_, err := s.GetContactsByListID(ctx, workspaceID, listID)
				return err
			}},
		{"GetListsByEmail without lists read", member(writeOnly, full),
			domain.PermissionResourceLists, domain.PermissionTypeRead,
			func(s *ContactListService, ctx context.Context) error {
				_, err := s.GetListsByContact(ctx, workspaceID, domain.ContactDesignation{ContactID: designatedID, Email: email})
				return err
			}},
		{"GetListsByEmail with lists read but without contacts read", member(readOnly, writeOnly),
			domain.PermissionResourceContacts, domain.PermissionTypeRead,
			func(s *ContactListService, ctx context.Context) error {
				_, err := s.GetListsByContact(ctx, workspaceID, domain.ContactDesignation{ContactID: designatedID, Email: email})
				return err
			}},
		{"UpdateContactListStatus without lists write", member(readOnly, full),
			domain.PermissionResourceLists, domain.PermissionTypeWrite,
			func(s *ContactListService, ctx context.Context) error {
				_, err := s.UpdateContactListStatus(ctx, workspaceID, domain.ContactDesignation{ContactID: designatedID, Email: email}, listID, domain.ContactListStatusActive, false)
				return err
			}},
		{"UpdateContactListStatus with lists write but without contacts write", member(writeOnly, readOnly),
			domain.PermissionResourceContacts, domain.PermissionTypeWrite,
			func(s *ContactListService, ctx context.Context) error {
				_, err := s.UpdateContactListStatus(ctx, workspaceID, domain.ContactDesignation{ContactID: designatedID, Email: email}, listID, domain.ContactListStatusActive, false)
				return err
			}},
		{"RemoveContactFromList without lists write", member(readOnly, full),
			domain.PermissionResourceLists, domain.PermissionTypeWrite,
			func(s *ContactListService, ctx context.Context) error {
				return s.RemoveContactFromList(ctx, workspaceID, domain.ContactDesignation{ContactID: designatedID, Email: email}, listID)
			}},
		{"RemoveContactFromList with lists write but without contacts write", member(writeOnly, readOnly),
			domain.PermissionResourceContacts, domain.PermissionTypeWrite,
			func(s *ContactListService, ctx context.Context) error {
				return s.RemoveContactFromList(ctx, workspaceID, domain.ContactDesignation{ContactID: designatedID, Email: email}, listID)
			}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, mockAuthService, _, _, service, ctrl := setupTest(t)
			defer ctrl.Finish()

			mockAuthService.EXPECT().
				AuthenticateUserForWorkspace(ctx, workspaceID).
				Return(ctx, &domain.User{ID: "user1"}, tc.userWorkspace, nil)

			err := tc.call(service, ctx)
			require.Error(t, err)

			var permErr *domain.PermissionError
			require.True(t, errors.As(err, &permErr), "expected a *domain.PermissionError, got %T: %v", err, err)
			require.Equal(t, tc.resource, permErr.Resource)
			require.Equal(t, tc.permission, permErr.Permission)
		})
	}
}

// A status change never takes a contact out of an opt-out implicitly, and the
// resubscribe flag does so for the caller it is meant for. The audit entry is kept only
// when a row actually left an opt-out.
func TestContactListService_UpdateContactListStatus_OptOuts(t *testing.T) {
	const (
		workspaceID = "workspace123"
		email       = "test@example.com"
		listID      = "list123"
	)
	consoleUser := &domain.User{Type: domain.UserTypeUser}
	apiKey := &domain.User{Type: domain.UserTypeAPIKey}

	tests := []struct {
		name        string
		user        *domain.User
		stored      domain.ContactListStatus
		status      domain.ContactListStatus
		resubscribe bool
		// expectUpdate: the plain guarded update runs; expectResubscribe: the
		// resubscribe write runs, with this clearBounce.
		expectUpdate      bool
		expectResubscribe *bool
		wantOptedOut      domain.ContactListStatus
		wantAudited       bool
	}{
		{name: "unsubscribed to active without the flag is refused", user: apiKey,
			stored: domain.ContactListStatusUnsubscribed, status: domain.ContactListStatusActive,
			wantOptedOut: domain.ContactListStatusUnsubscribed},
		{name: "unsubscribed to pending without the flag is refused", user: consoleUser,
			stored: domain.ContactListStatusUnsubscribed, status: domain.ContactListStatusPending,
			wantOptedOut: domain.ContactListStatusUnsubscribed},
		{name: "bounced to unsubscribed is refused", user: consoleUser,
			stored: domain.ContactListStatusBounced, status: domain.ContactListStatusUnsubscribed,
			wantOptedOut: domain.ContactListStatusBounced},
		{name: "complained to bounced is refused", user: consoleUser,
			stored: domain.ContactListStatusComplained, status: domain.ContactListStatusBounced,
			wantOptedOut: domain.ContactListStatusComplained},
		{name: "unsubscribed to complained is allowed", user: apiKey,
			stored: domain.ContactListStatusUnsubscribed, status: domain.ContactListStatusComplained,
			expectUpdate: true},
		{name: "active to unsubscribed is allowed", user: apiKey,
			stored: domain.ContactListStatusActive, status: domain.ContactListStatusUnsubscribed,
			expectUpdate: true},
		{name: "the flag on an active row is a plain update", user: apiKey,
			stored: domain.ContactListStatusPending, status: domain.ContactListStatusActive, resubscribe: true,
			expectUpdate: true},
		{name: "an API key re-subscribes an unsubscribed contact", user: apiKey,
			stored: domain.ContactListStatusUnsubscribed, status: domain.ContactListStatusActive, resubscribe: true,
			expectResubscribe: boolPtr(false), wantAudited: true},
		{name: "a console user clears a bounce", user: consoleUser,
			stored: domain.ContactListStatusBounced, status: domain.ContactListStatusActive, resubscribe: true,
			expectResubscribe: boolPtr(true), wantAudited: true},
		{name: "an API key cannot clear a bounce", user: apiKey,
			stored: domain.ContactListStatusBounced, status: domain.ContactListStatusActive, resubscribe: true,
			wantOptedOut: domain.ContactListStatusBounced},
		{name: "nobody clears a complaint", user: consoleUser,
			stored: domain.ContactListStatusComplained, status: domain.ContactListStatusActive, resubscribe: true,
			wantOptedOut: domain.ContactListStatusComplained},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mockRepo, mockAuthService, _, _, service, ctrl := setupTest(t)
			defer ctrl.Finish()

			record := domain.NewAuditRecord("", "", "")
			ctx := domain.WithAuditRecord(context.Background(), record)

			mockAuthService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).
				Return(ctx, tt.user, contactListFullAccess(), nil)
			mockRepo.EXPECT().GetContactListByIDs(gomock.Any(), workspaceID, email, listID).
				Return(&domain.ContactList{Email: email, ListID: listID, Status: tt.stored}, nil)
			if tt.expectUpdate {
				mockRepo.EXPECT().UpdateContactListStatus(gomock.Any(), workspaceID, email, listID, tt.status).Return(nil)
			}
			if tt.expectResubscribe != nil {
				mockRepo.EXPECT().ResubscribeContactToList(gomock.Any(), workspaceID, gomock.Any(), *tt.expectResubscribe).
					DoAndReturn(func(_ context.Context, _ string, cl *domain.ContactList, _ bool) (bool, error) {
						assert.Equal(t, domain.ContactListStatusActive, cl.Status)
						assert.Equal(t, email, cl.Email)
						assert.Equal(t, listID, cl.ListID)
						return true, nil
					})
			}

			result, err := service.UpdateContactListStatus(ctx, workspaceID, domain.ContactDesignation{Email: email}, listID, tt.status, tt.resubscribe)

			if tt.wantOptedOut != "" {
				var optedOut *domain.ErrContactListOptedOut
				require.ErrorAs(t, err, &optedOut)
				assert.Equal(t, tt.wantOptedOut, optedOut.Status)
				assert.Nil(t, result)
			} else {
				require.NoError(t, err)
				assert.True(t, result.Success)
			}
			// The service marks a re-subscription; the handler drops every other entry.
			assert.Equal(t, tt.wantAudited, record.HasMetadata(domain.AuditResubscribedListIDs))
		})
	}
}

// A complaint recorded between the read and the resubscribe write is reported, not
// overwritten.
func TestContactListService_UpdateContactListStatus_ResubscribeLosesRace(t *testing.T) {
	mockRepo, mockAuthService, _, _, service, ctrl := setupTest(t)
	defer ctrl.Finish()
	ctx := context.Background()

	mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, "ws").
		Return(ctx, &domain.User{Type: domain.UserTypeAPIKey}, contactListFullAccess(), nil)
	gomock.InOrder(
		mockRepo.EXPECT().GetContactListByIDs(gomock.Any(), "ws", "a@example.com", "l").
			Return(&domain.ContactList{Status: domain.ContactListStatusUnsubscribed}, nil),
		mockRepo.EXPECT().ResubscribeContactToList(gomock.Any(), "ws", gomock.Any(), false).Return(false, nil),
		// Read whatever deleted_at: the row may have been removed meanwhile.
		mockRepo.EXPECT().GetContactListIncludingRemoved(gomock.Any(), "ws", "a@example.com", "l").
			Return(&domain.ContactList{Status: domain.ContactListStatusComplained, DeletedAt: &time.Time{}}, nil),
	)

	_, err := service.UpdateContactListStatus(ctx, "ws", domain.ContactDesignation{Email: "a@example.com"}, "l", domain.ContactListStatusActive, true)
	var optedOut *domain.ErrContactListOptedOut
	require.ErrorAs(t, err, &optedOut)
	assert.Equal(t, domain.ContactListStatusComplained, optedOut.Status)
}

// A status change that designates its contact by id names it in the audit record: the
// address it holds as the target, the id beside it.
func TestContactListService_UpdateContactListStatus_AuditNamesTheContact(t *testing.T) {
	const (
		workspaceID = "workspace123"
		contactID   = "0190d5a4-1c2b-4000-8000-0000000000a1"
		listID      = "list123"
	)
	mockRepo, mockAuthService, mockContactRepo, _, service, ctrl := setupTest(t)
	defer ctrl.Finish()

	record := domain.NewAuditRecord("", "", "")
	ctx := domain.WithAuditRecord(context.Background(), record)
	mockAuthService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).
		Return(ctx, &domain.User{Type: domain.UserTypeAPIKey}, contactListFullAccess(), nil)
	mockContactRepo.EXPECT().GetContactByID(gomock.Any(), workspaceID, contactID).
		Return(&domain.Contact{ID: contactID, Email: "ann@example.com"}, nil)
	mockRepo.EXPECT().GetContactListByIDs(gomock.Any(), workspaceID, contactID, listID).
		Return(&domain.ContactList{ContactID: contactID, Email: "ann@example.com", ListID: listID, Status: domain.ContactListStatusActive}, nil)
	mockRepo.EXPECT().UpdateContactListStatus(gomock.Any(), workspaceID, contactID, listID, domain.ContactListStatusUnsubscribed).Return(nil)

	_, err := service.UpdateContactListStatus(ctx, workspaceID, domain.ContactDesignation{ContactID: contactID}, listID, domain.ContactListStatusUnsubscribed, false)
	require.NoError(t, err)

	event, _ := record.Finalize(200)
	assert.Equal(t, domain.AuditTargetContact, event.TargetType)
	assert.Equal(t, "ann@example.com", event.TargetID)
	assert.Equal(t, contactID, event.Metadata[domain.AuditContactIDKey])
}

// The sending engine writes the subscriptions made again on purpose, and only those.
func TestContactListService_UpdateContactListStatus_WrittenByTheSendingEngine(t *testing.T) {
	const email = "test@example.com"
	for name, tt := range map[string]struct {
		user           domain.UserType
		stored, status domain.ContactListStatus
		resubscribe    bool
		subscribe      bool
		update         bool
		failure        error
		// lifted tells that a refusal was kept beside the list, audited that the contact left one.
		lifted, audited bool
	}{
		"unsubscribed":              {user: domain.UserTypeAPIKey, stored: "unsubscribed", status: "active", resubscribe: true, subscribe: true, audited: true},
		"bounced, from the console": {user: domain.UserTypeUser, stored: "bounced", status: "active", resubscribe: true, subscribe: true, audited: true},
		"bounced, from the API":     {user: domain.UserTypeAPIKey, stored: "bounced", status: "active", resubscribe: true, subscribe: true, audited: true},
		"complained":                {user: domain.UserTypeAPIKey, stored: "complained", status: "active", resubscribe: true, subscribe: true, audited: true},
		"already active":            {user: domain.UserTypeAPIKey, stored: "active", status: "active", resubscribe: true, subscribe: true},
		"active, with a refusal":    {user: domain.UserTypeAPIKey, stored: "active", status: "active", resubscribe: true, subscribe: true, lifted: true, audited: true},
		"without the flag":          {user: domain.UserTypeAPIKey, stored: "pending", status: "active", update: true},
		"to another status":         {user: domain.UserTypeAPIKey, stored: "active", status: "pending", resubscribe: true, update: true},
		"unsubscribed, a failure":   {user: domain.UserTypeAPIKey, stored: "unsubscribed", status: "active", resubscribe: true, subscribe: true, failure: errors.New("boom")},
		"active, a failure":         {user: domain.UserTypeAPIKey, stored: "active", status: "active", resubscribe: true, subscribe: true, failure: errors.New("boom")},
	} {
		t.Run(name, func(t *testing.T) {
			mockRepo, mockAuthService, _, _, service, ctrl := setupTest(t)
			subscriptions := mocks.NewMockSendSubscriptions(ctrl)
			service.SetSendSubscriptions(subscriptions)
			record := domain.NewAuditRecord("", "", "")
			ctx := domain.WithAuditRecord(context.Background(), record)
			mockAuthService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), "ws").Return(ctx, &domain.User{Type: tt.user}, contactListFullAccess(), nil)
			mockRepo.EXPECT().GetContactListByIDs(gomock.Any(), "ws", email, "news").Return(&domain.ContactList{Email: email, ListID: "news", Status: tt.stored}, nil)
			if tt.subscribe {
				subscriptions.EXPECT().Subscribe(gomock.Any(), "ws", domain.SendSubscribe{Contact: email, ListID: "news"}).Return(domain.SendSubscribed{RefusalLifted: tt.lifted}, tt.failure)
			}
			if tt.update {
				mockRepo.EXPECT().UpdateContactListStatus(gomock.Any(), "ws", email, "news", tt.status).Return(nil)
			}
			_, err := service.UpdateContactListStatus(ctx, "ws", domain.ContactDesignation{Email: email}, "news", tt.status, tt.resubscribe)
			assert.ErrorIs(t, err, tt.failure)
			assert.Equal(t, tt.audited, record.HasMetadata(domain.AuditResubscribedListIDs))
		})
	}
}
