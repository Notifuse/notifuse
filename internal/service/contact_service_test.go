package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	pkgmocks "github.com/Notifuse/notifuse/pkg/mocks"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// createContactServiceWithMocks creates a ContactService with all required mocks
func createContactServiceWithMocks(ctrl *gomock.Controller) (*ContactService, *mocks.MockContactRepository, *mocks.MockWorkspaceRepository, *mocks.MockAuthService, *mocks.MockMessageHistoryRepository, *mocks.MockInboundWebhookEventRepository, *mocks.MockContactListRepository, *mocks.MockContactTimelineRepository, *mocks.MockEmailQueueRepository, *mocks.MockCustomEventRepository, *mocks.MockSegmentRepository, *mocks.MockContactSegmentQueueRepository, *pkgmocks.MockLogger) {
	mockRepo := mocks.NewMockContactRepository(ctrl)
	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockAuthService := mocks.NewMockAuthService(ctrl)
	mockMessageHistoryRepo := mocks.NewMockMessageHistoryRepository(ctrl)
	mockInboundWebhookEventRepo := mocks.NewMockInboundWebhookEventRepository(ctrl)
	mockContactListRepo := mocks.NewMockContactListRepository(ctrl)
	mockContactTimelineRepo := mocks.NewMockContactTimelineRepository(ctrl)
	mockEmailQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
	mockCustomEventRepo := mocks.NewMockCustomEventRepository(ctrl)
	mockSegmentRepo := mocks.NewMockSegmentRepository(ctrl)
	mockSegmentQueueRepo := mocks.NewMockContactSegmentQueueRepository(ctrl)
	mockLogger := pkgmocks.NewMockLogger(ctrl)

	service := NewContactService(
		mockRepo,
		mockWorkspaceRepo,
		mockAuthService,
		mockMessageHistoryRepo,
		mockInboundWebhookEventRepo,
		mockContactListRepo,
		mockContactTimelineRepo,
		nil, // web analytics repo: optional, and these tests do not exercise it
		mockEmailQueueRepo,
		mockCustomEventRepo,
		mockSegmentRepo,
		mockSegmentQueueRepo,
		mockLogger,
	)

	return service, mockRepo, mockWorkspaceRepo, mockAuthService, mockMessageHistoryRepo, mockInboundWebhookEventRepo, mockContactListRepo, mockContactTimelineRepo, mockEmailQueueRepo, mockCustomEventRepo, mockSegmentRepo, mockSegmentQueueRepo, mockLogger
}

func TestContactService_GetContactByEmail(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	service, mockRepo, _, mockAuthService, _, _, _, _, _, _, _, _, mockLogger := createContactServiceWithMocks(ctrl)

	ctx := context.Background()
	workspaceID := "workspace123"
	email := "test@example.com"
	contact := &domain.Contact{
		Email: email,
	}

	userWorkspace := &domain.UserWorkspace{
		UserID:      "user123",
		WorkspaceID: workspaceID,
		Role:        "member",
		Permissions: domain.UserPermissions{
			domain.PermissionResourceContacts: {Read: true, Write: true},
		},
	}

	t.Run("successful retrieval", func(t *testing.T) {
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockRepo.EXPECT().GetContactByEmail(ctx, workspaceID, email).Return(contact, nil)

		result, err := service.GetContactByEmail(ctx, workspaceID, email)
		assert.NoError(t, err)
		assert.Equal(t, contact, result)
	})

	t.Run("successful retrieval with contact lists", func(t *testing.T) {
		firstName := &domain.NullableString{String: "John", IsNull: false}
		lastName := &domain.NullableString{String: "Doe", IsNull: false}
		contactWithLists := &domain.Contact{
			Email:     email,
			FirstName: firstName,
			LastName:  lastName,
			ContactLists: []*domain.ContactList{
				{
					Email:    email,
					ListID:   "newsletter",
					ListName: "Newsletter",
					Status:   domain.ContactListStatusActive,
				},
				{
					Email:    email,
					ListID:   "product_updates",
					ListName: "Product Updates",
					Status:   domain.ContactListStatusActive,
				},
			},
		}

		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockRepo.EXPECT().GetContactByEmail(ctx, workspaceID, email).Return(contactWithLists, nil)

		result, err := service.GetContactByEmail(ctx, workspaceID, email)
		assert.NoError(t, err)
		assert.Equal(t, contactWithLists, result)
		assert.NotNil(t, result.ContactLists)
		assert.Len(t, result.ContactLists, 2)
		assert.Equal(t, "newsletter", result.ContactLists[0].ListID)
		assert.Equal(t, "Newsletter", result.ContactLists[0].ListName)
		assert.Equal(t, domain.ContactListStatusActive, result.ContactLists[0].Status)
	})

	t.Run("authentication error", func(t *testing.T) {
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, nil, nil, errors.New("auth error"))

		result, err := service.GetContactByEmail(ctx, workspaceID, email)
		assert.Error(t, err)
		assert.Nil(t, result)
	})

	t.Run("insufficient permissions", func(t *testing.T) {
		userWorkspaceNoPerms := &domain.UserWorkspace{
			UserID:      "user123",
			WorkspaceID: workspaceID,
			Role:        "member",
			Permissions: domain.UserPermissions{
				domain.PermissionResourceContacts: {Read: false, Write: false},
			},
		}

		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, userWorkspaceNoPerms, nil)

		result, err := service.GetContactByEmail(ctx, workspaceID, email)
		assert.Error(t, err)
		assert.Nil(t, result)
		assert.Contains(t, err.Error(), "Insufficient permissions")
	})

	t.Run("contact not found", func(t *testing.T) {
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockRepo.EXPECT().GetContactByEmail(ctx, workspaceID, email).Return(nil, fmt.Errorf("contact not found"))

		result, err := service.GetContactByEmail(ctx, workspaceID, email)
		assert.Error(t, err)
		assert.Nil(t, result)
	})

	t.Run("repository error", func(t *testing.T) {
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockRepo.EXPECT().GetContactByEmail(ctx, workspaceID, email).Return(nil, errors.New("repo error"))
		mockLogger.EXPECT().WithField("email", email).Return(mockLogger)
		mockLogger.EXPECT().Error("Failed to get contact by email: repo error")

		result, err := service.GetContactByEmail(ctx, workspaceID, email)
		assert.Error(t, err)
		assert.Nil(t, result)
	})
}

func TestContactService_GetContactByExternalID(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	service, mockRepo, _, mockAuthService, _, _, _, _, _, _, _, _, mockLogger := createContactServiceWithMocks(ctrl)

	ctx := context.Background()
	workspaceID := "workspace123"
	externalID := "ext123"
	contact := &domain.Contact{
		ExternalID: &domain.NullableString{String: externalID, IsNull: false},
	}

	userWorkspace := &domain.UserWorkspace{
		UserID:      "user123",
		WorkspaceID: workspaceID,
		Role:        "member",
		Permissions: domain.UserPermissions{
			domain.PermissionResourceContacts: {Read: true, Write: true},
		},
	}

	t.Run("successful retrieval", func(t *testing.T) {
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockRepo.EXPECT().GetContactByExternalID(ctx, workspaceID, externalID).Return(contact, nil)

		result, err := service.GetContactByExternalID(ctx, workspaceID, externalID)
		assert.NoError(t, err)
		assert.Equal(t, contact, result)
	})

	t.Run("successful retrieval with contact lists", func(t *testing.T) {
		extID := &domain.NullableString{String: externalID, IsNull: false}
		firstName := &domain.NullableString{String: "Jane", IsNull: false}
		lastName := &domain.NullableString{String: "Smith", IsNull: false}
		contactWithLists := &domain.Contact{
			Email:      "test@example.com",
			ExternalID: extID,
			FirstName:  firstName,
			LastName:   lastName,
			ContactLists: []*domain.ContactList{
				{
					Email:    "test@example.com",
					ListID:   "vip",
					ListName: "VIP Members",
					Status:   domain.ContactListStatusActive,
				},
			},
		}

		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockRepo.EXPECT().GetContactByExternalID(ctx, workspaceID, externalID).Return(contactWithLists, nil)

		result, err := service.GetContactByExternalID(ctx, workspaceID, externalID)
		assert.NoError(t, err)
		assert.Equal(t, contactWithLists, result)
		assert.NotNil(t, result.ContactLists)
		assert.Len(t, result.ContactLists, 1)
		assert.Equal(t, "vip", result.ContactLists[0].ListID)
		assert.Equal(t, "VIP Members", result.ContactLists[0].ListName)
	})

	t.Run("authentication error", func(t *testing.T) {
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, nil, nil, errors.New("auth error"))

		result, err := service.GetContactByExternalID(ctx, workspaceID, externalID)
		assert.Error(t, err)
		assert.Nil(t, result)
	})

	t.Run("contact not found", func(t *testing.T) {
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockRepo.EXPECT().GetContactByExternalID(ctx, workspaceID, externalID).Return(nil, fmt.Errorf("contact not found"))

		result, err := service.GetContactByExternalID(ctx, workspaceID, externalID)
		assert.Error(t, err)
		assert.Nil(t, result)
	})

	t.Run("repository error", func(t *testing.T) {
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockRepo.EXPECT().GetContactByExternalID(ctx, workspaceID, externalID).Return(nil, errors.New("repo error"))
		mockLogger.EXPECT().WithField("external_id", externalID).Return(mockLogger)
		mockLogger.EXPECT().Error("Failed to get contact by external ID: repo error")

		result, err := service.GetContactByExternalID(ctx, workspaceID, externalID)
		assert.Error(t, err)
		assert.Nil(t, result)
	})
}

func TestContactService_GetContacts(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	service, mockRepo, _, mockAuthService, _, _, _, _, _, _, _, _, mockLogger := createContactServiceWithMocks(ctrl)

	ctx := context.Background()
	workspaceID := "workspace123"
	req := &domain.GetContactsRequest{
		WorkspaceID: workspaceID,
	}
	response := &domain.GetContactsResponse{
		Contacts: []*domain.Contact{
			{Email: "test1@example.com"},
			{Email: "test2@example.com"},
		},
	}

	userWorkspace := &domain.UserWorkspace{
		UserID:      "user123",
		WorkspaceID: workspaceID,
		Role:        "member",
		Permissions: domain.UserPermissions{
			domain.PermissionResourceContacts: {Read: true, Write: true},
		},
	}

	t.Run("successful retrieval", func(t *testing.T) {
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockRepo.EXPECT().GetContacts(ctx, req).Return(response, nil)

		result, err := service.GetContacts(ctx, req)
		assert.NoError(t, err)
		assert.Equal(t, response, result)
	})

	t.Run("authentication error", func(t *testing.T) {
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, nil, nil, errors.New("auth error"))

		result, err := service.GetContacts(ctx, req)
		assert.Error(t, err)
		assert.Nil(t, result)
	})

	t.Run("repository error", func(t *testing.T) {
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockRepo.EXPECT().GetContacts(ctx, req).Return(nil, errors.New("repo error"))
		mockLogger.EXPECT().Error("Failed to get contacts: repo error")

		result, err := service.GetContacts(ctx, req)
		assert.Error(t, err)
		assert.Nil(t, result)
	})
}

func TestContactService_DeleteContact(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	service, mockContactRepo, _, mockAuthService, mockMessageHistoryRepo, mockInboundWebhookEventRepo, mockContactListRepo, mockContactTimelineRepo, mockEmailQueueRepo, mockCustomEventRepo, mockSegmentRepo, mockSegmentQueueRepo, mockLogger := createContactServiceWithMocks(ctrl)

	// The erasure purges added in S3. Armed loosely here on purpose — the order
	// they run in is pinned by TestContactService_DeleteContactPurgeOrder.
	mockCustomEventRepo.EXPECT().DeleteForEmail(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil).AnyTimes()
	mockSegmentRepo.EXPECT().DeleteForEmail(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil).AnyTimes()
	mockSegmentQueueRepo.EXPECT().RemoveFromQueue(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil).AnyTimes()

	ctx := context.Background()
	workspaceID := "test-workspace"
	email := "test@example.com"

	userWorkspace := &domain.UserWorkspace{
		UserID:      "user123",
		WorkspaceID: workspaceID,
		Role:        "member",
		Permissions: domain.UserPermissions{
			domain.PermissionResourceContacts: {Read: true, Write: true},
		},
	}

	t.Run("successful deletion", func(t *testing.T) {
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockEmailQueueRepo.EXPECT().DeleteForEmail(ctx, workspaceID, email).Return(int64(0), nil)
		mockMessageHistoryRepo.EXPECT().DeleteForEmail(ctx, workspaceID, email).Return(nil)
		mockInboundWebhookEventRepo.EXPECT().DeleteForEmail(ctx, workspaceID, email).Return(nil)
		mockContactListRepo.EXPECT().DeleteForEmail(ctx, workspaceID, email).Return(nil)
		mockContactTimelineRepo.EXPECT().DeleteForEmail(ctx, workspaceID, email).Return(nil)
		mockContactRepo.EXPECT().DeleteContact(ctx, workspaceID, email).Return(nil)

		err := service.DeleteContact(ctx, workspaceID, email, domain.DeleteContactOptions{})
		assert.NoError(t, err)
	})

	t.Run("authentication error", func(t *testing.T) {
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, nil, nil, fmt.Errorf("auth error"))

		err := service.DeleteContact(ctx, workspaceID, email, domain.DeleteContactOptions{})
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "failed to authenticate user")
	})

	t.Run("an already-absent contact still has its dependent rows cleaned up", func(t *testing.T) {
		// The contact row is deleted FIRST so an in-flight web analytics flush
		// cannot re-insert timeline rows behind the purge — see DeleteContact.
		// The consequence that has to be pinned is the retry: the repository
		// reports a zero-row delete as "contact not found", so a run that removed
		// the contact and then failed part-way could only be finished by retrying,
		// and treating that as fatal would strand the timeline and the address on
		// the web analytics rows with nothing able to remove them.
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockEmailQueueRepo.EXPECT().DeleteForEmail(ctx, workspaceID, email).Return(int64(0), nil)
		mockMessageHistoryRepo.EXPECT().DeleteForEmail(ctx, workspaceID, email).Return(nil)
		mockInboundWebhookEventRepo.EXPECT().DeleteForEmail(ctx, workspaceID, email).Return(nil)
		mockContactListRepo.EXPECT().DeleteForEmail(ctx, workspaceID, email).Return(nil)
		mockLogger.EXPECT().WithField("email", email).Return(mockLogger)
		mockContactRepo.EXPECT().DeleteContact(ctx, workspaceID, email).Return(fmt.Errorf("contact not found"))
		mockLogger.EXPECT().Info(gomock.Any())
		// The cleanup MUST continue past the missing contact row.
		// The web analytics repo is nil in this harness, so AnonymizeContact is
		// skipped; the timeline purge is the part that must still run.
		mockContactTimelineRepo.EXPECT().DeleteForEmail(ctx, workspaceID, email).Return(nil)

		assert.NoError(t, service.DeleteContact(ctx, workspaceID, email, domain.DeleteContactOptions{}),
			"a retry has to be able to finish an interrupted erasure")
	})
}

func TestContactService_UpsertContact(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	service, mockRepo, _, mockAuthService, _, _, _, _, _, _, _, _, mockLogger := createContactServiceWithMocks(ctrl)

	ctx := context.Background()
	workspaceID := "workspace123"
	contact := &domain.Contact{
		Email: "test@example.com",
	}

	userWorkspace := &domain.UserWorkspace{
		UserID:      "user123",
		WorkspaceID: workspaceID,
		Role:        "member",
		Permissions: domain.UserPermissions{
			domain.PermissionResourceContacts: {Read: true, Write: true},
		},
	}

	t.Run("successful create", func(t *testing.T) {
		// Deliberately not the struct that was passed in: the response has to carry
		// the row as stored, which is the only place the assigned timestamps and the
		// merged fields exist.
		stored := &domain.Contact{
			Email:       "test@example.com",
			ExternalID:  &domain.NullableString{String: "crm-42"},
			DBCreatedAt: time.Now().UTC(),
		}
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockRepo.EXPECT().UpsertContact(ctx, workspaceID, contact).DoAndReturn(storesContactAs(storedID, ""))
		mockRepo.EXPECT().GetContactByID(ctx, workspaceID, storedID).Return(stored, nil)

		result := service.UpsertContact(ctx, workspaceID, contact)
		assert.Equal(t, domain.UpsertContactOperationCreate, result.Action)
		assert.Empty(t, result.Error)
		assert.Equal(t, storedID, result.ContactID)
		assert.Same(t, stored, result.Contact)
	})

	t.Run("successful update", func(t *testing.T) {
		stored := &domain.Contact{
			Email:     "test@example.com",
			FirstName: &domain.NullableString{String: "Kept from an earlier write"},
		}
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockRepo.EXPECT().UpsertContact(ctx, workspaceID, contact).DoAndReturn(updatesContactAs(storedID, ""))
		mockRepo.EXPECT().GetContactByID(ctx, workspaceID, storedID).Return(stored, nil)

		result := service.UpsertContact(ctx, workspaceID, contact)
		assert.Equal(t, domain.UpsertContactOperationUpdate, result.Action)
		assert.Empty(t, result.Error)
		assert.Same(t, stored, result.Contact)
	})

	// The email of the request can designate another contact by the time the row is read
	// back: the read goes by the id the write returned, and the operation reports the
	// email the contact has after the write.
	t.Run("a contact designated by its id is read back by that id, under its stored email", func(t *testing.T) {
		byID := &domain.Contact{ID: storedID, FirstName: &domain.NullableString{String: "Ada"}}
		stored := &domain.Contact{ID: storedID, Email: "stored@example.com"}
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockRepo.EXPECT().UpsertContact(ctx, workspaceID, byID).DoAndReturn(updatesContactAs(storedID, "stored@example.com"))
		mockRepo.EXPECT().GetContactByID(ctx, workspaceID, storedID).Return(stored, nil)

		result := service.UpsertContact(ctx, workspaceID, byID)
		assert.Equal(t, domain.UpsertContactOperationUpdate, result.Action)
		assert.Equal(t, storedID, result.ContactID)
		assert.Equal(t, "stored@example.com", result.Email)
		assert.Same(t, stored, result.Contact)
	})

	t.Run("the options of the caller reach the repository", func(t *testing.T) {
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockRepo.EXPECT().UpsertContact(ctx, workspaceID, contact, gomock.Any()).DoAndReturn(
			func(_ context.Context, _ string, c *domain.Contact, opts ...domain.ContactUpsertOption) (bool, error) {
				assert.True(t, domain.ApplyContactUpsertOptions(opts...).NoRename)
				c.ID = storedID
				return false, nil
			})
		mockRepo.EXPECT().GetContactByID(ctx, workspaceID, storedID).Return(&domain.Contact{ID: storedID}, nil)

		result := service.UpsertContact(ctx, workspaceID, contact, domain.ContactUpsertNoRename())
		assert.Equal(t, domain.UpsertContactOperationUpdate, result.Action)
	})

	t.Run("read-back failure leaves the successful write reported as a success", func(t *testing.T) {
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockRepo.EXPECT().UpsertContact(ctx, workspaceID, contact).DoAndReturn(storesContactAs(storedID, ""))
		mockRepo.EXPECT().GetContactByID(ctx, workspaceID, storedID).Return(nil, errors.New("read error"))
		mockLogger.EXPECT().WithField("contact_id", storedID).Return(mockLogger)
		mockLogger.EXPECT().Error("Failed to read back upserted contact: read error")

		result := service.UpsertContact(ctx, workspaceID, contact)
		// The row is written; degrading that to an error would have the caller
		// retry a write that already landed.
		assert.Equal(t, domain.UpsertContactOperationCreate, result.Action)
		assert.Empty(t, result.Error)
		assert.Nil(t, result.Contact)
	})

	t.Run("authentication error", func(t *testing.T) {
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, nil, nil, errors.New("auth error"))
		mockLogger.EXPECT().WithField("email", contact.Email).Return(mockLogger)
		mockLogger.EXPECT().Error("Failed to authenticate user: auth error")

		result := service.UpsertContact(ctx, workspaceID, contact)
		assert.Equal(t, domain.UpsertContactOperationError, result.Action)
		assert.Contains(t, result.Error, "auth error")
	})

	t.Run("repository error", func(t *testing.T) {
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockRepo.EXPECT().UpsertContact(ctx, workspaceID, contact).Return(false, errors.New("repo error"))
		mockLogger.EXPECT().WithField("email", contact.Email).Return(mockLogger)
		mockLogger.EXPECT().Error("Failed to upsert contact: repo error")

		result := service.UpsertContact(ctx, workspaceID, contact)
		assert.Equal(t, domain.UpsertContactOperationError, result.Action)
		assert.Contains(t, result.Error, "repo error")
	})

	// The errors a caller acts on travel typed on Err, so the handler can answer 404 or 409.
	for name, refusal := range map[string]error{
		"identifiers that designate two contacts": &domain.ErrContactIdentityConflict{Lookup: domain.ContactUpsertLookup{
			Email: "test@example.com", ByEmail: storedID, ExternalID: "user-42", ByExternalID: "0190a1b2-0000-7000-8000-00000000000b",
		}},
		"a write that kept meeting concurrent ones": domain.ErrContactUpsertConflict,
		"an id that designates nobody":              domain.ErrContactNotFound,
		"nobody designated and no email":            domain.ErrContactEmailRequired,
	} {
		t.Run(name+" travels typed on Err", func(t *testing.T) {
			mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
			mockRepo.EXPECT().UpsertContact(ctx, workspaceID, contact).Return(false, refusal)
			mockLogger.EXPECT().WithField("email", contact.Email).Return(mockLogger)
			mockLogger.EXPECT().Error(gomock.Any())

			result := service.UpsertContact(ctx, workspaceID, contact)
			assert.Equal(t, domain.UpsertContactOperationError, result.Action)
			assert.Equal(t, refusal.Error(), result.Error)
			require.ErrorIs(t, result.Err, refusal)
			assert.Empty(t, result.ContactID)
			assert.Nil(t, result.Contact)
		})
	}

	t.Run("validation error", func(t *testing.T) {
		invalidContact := &domain.Contact{
			Email: "", // Empty email should fail validation
		}

		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockLogger.EXPECT().WithField("email", invalidContact.Email).Return(mockLogger)
		mockLogger.EXPECT().Error(gomock.Any()) // Any validation error message

		result := service.UpsertContact(ctx, workspaceID, invalidContact)
		assert.Equal(t, domain.UpsertContactOperationError, result.Action)
		assert.NotEmpty(t, result.Error)
	})
}

func TestContactService_UpsertContactWithPartialUpdates(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	service, mockRepo, _, mockAuthService, _, _, _, _, _, _, _, _, _ := createContactServiceWithMocks(ctrl)

	ctx := context.Background()
	workspaceID := "workspace123"

	userWorkspace := &domain.UserWorkspace{
		UserID:      "user123",
		WorkspaceID: workspaceID,
		Role:        "member",
		Permissions: domain.UserPermissions{
			domain.PermissionResourceContacts: {Read: true, Write: true},
		},
	}

	t.Run("upsert with only email", func(t *testing.T) {
		// Create a contact with only email
		minimalContact := &domain.Contact{
			Email: "minimal@example.com",
		}

		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockRepo.EXPECT().UpsertContact(ctx, workspaceID, gomock.Any()).DoAndReturn(
			func(ctx context.Context, workspaceID string, contact *domain.Contact, _ ...domain.ContactUpsertOption) (bool, error) {
				// Verify that contact has CreatedAt and UpdatedAt set
				assert.NotZero(t, contact.CreatedAt.Unix())
				assert.NotZero(t, contact.UpdatedAt.Unix())
				assert.Equal(t, "minimal@example.com", contact.Email)
				contact.ID = storedID
				return true, nil
			})

		mockRepo.EXPECT().GetContactByID(ctx, workspaceID, storedID).Return(&domain.Contact{Email: "minimal@example.com"}, nil)

		result := service.UpsertContact(ctx, workspaceID, minimalContact)
		assert.Equal(t, domain.UpsertContactOperationCreate, result.Action)
		assert.Empty(t, result.Error)
	})

	t.Run("upsert with partial fields", func(t *testing.T) {
		// Create a contact with partial fields
		partialContact := &domain.Contact{
			Email:     "partial@example.com",
			FirstName: &domain.NullableString{String: "Jane", IsNull: false},
			LastName:  &domain.NullableString{String: "Smith", IsNull: false},
		}

		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockRepo.EXPECT().UpsertContact(ctx, workspaceID, gomock.Any()).DoAndReturn(
			func(ctx context.Context, workspaceID string, contact *domain.Contact, _ ...domain.ContactUpsertOption) (bool, error) {
				// Verify that only the specified fields are set
				assert.NotZero(t, contact.CreatedAt.Unix())
				assert.NotZero(t, contact.UpdatedAt.Unix())
				assert.Equal(t, "partial@example.com", contact.Email)
				assert.Equal(t, "Jane", contact.FirstName.String)
				assert.Equal(t, "Smith", contact.LastName.String)
				assert.False(t, contact.FirstName.IsNull)
				assert.False(t, contact.LastName.IsNull)
				// Other fields should be nil
				assert.Nil(t, contact.ExternalID)
				assert.Nil(t, contact.Phone)
				assert.Nil(t, contact.CustomJSON1)
				contact.ID = storedID
				return false, nil
			})

		mockRepo.EXPECT().GetContactByID(ctx, workspaceID, storedID).Return(&domain.Contact{Email: "partial@example.com"}, nil)

		result := service.UpsertContact(ctx, workspaceID, partialContact)
		assert.Equal(t, domain.UpsertContactOperationUpdate, result.Action)
		assert.Empty(t, result.Error)
	})

	t.Run("upsert with custom JSON", func(t *testing.T) {
		// Create a contact with custom JSON fields
		jsonData := map[string]interface{}{
			"preference": "email",
			"frequency":  "weekly",
		}
		jsonContact := &domain.Contact{
			Email:       "json@example.com",
			CustomJSON1: &domain.NullableJSON{Data: jsonData, IsNull: false},
		}

		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockRepo.EXPECT().UpsertContact(ctx, workspaceID, gomock.Any()).DoAndReturn(
			func(ctx context.Context, workspaceID string, contact *domain.Contact, _ ...domain.ContactUpsertOption) (bool, error) {
				// Verify that JSON field is properly set
				assert.NotZero(t, contact.CreatedAt.Unix())
				assert.NotZero(t, contact.UpdatedAt.Unix())
				assert.Equal(t, "json@example.com", contact.Email)
				assert.NotNil(t, contact.CustomJSON1)
				assert.Equal(t, jsonData, contact.CustomJSON1.Data)
				assert.False(t, contact.CustomJSON1.IsNull)
				// Other fields should be nil
				assert.Nil(t, contact.FirstName)
				assert.Nil(t, contact.LastName)
				contact.ID = storedID
				return true, nil
			})

		mockRepo.EXPECT().GetContactByID(ctx, workspaceID, storedID).Return(&domain.Contact{Email: "json@example.com"}, nil)

		result := service.UpsertContact(ctx, workspaceID, jsonContact)
		assert.Equal(t, domain.UpsertContactOperationCreate, result.Action)
		assert.Empty(t, result.Error)
	})

	t.Run("upsert with explicit null field", func(t *testing.T) {
		// Create a contact with some fields explicitly set to null
		contactWithNulls := &domain.Contact{
			Email:       "null@example.com",
			FirstName:   &domain.NullableString{String: "", IsNull: true},
			CustomJSON1: &domain.NullableJSON{Data: nil, IsNull: true},
		}

		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockRepo.EXPECT().UpsertContact(ctx, workspaceID, gomock.Any()).DoAndReturn(
			func(ctx context.Context, workspaceID string, contact *domain.Contact, _ ...domain.ContactUpsertOption) (bool, error) {
				// Verify that null fields are properly set
				assert.NotZero(t, contact.CreatedAt.Unix())
				assert.NotZero(t, contact.UpdatedAt.Unix())
				assert.Equal(t, "null@example.com", contact.Email)
				assert.NotNil(t, contact.FirstName)
				assert.True(t, contact.FirstName.IsNull)
				assert.NotNil(t, contact.CustomJSON1)
				assert.True(t, contact.CustomJSON1.IsNull)
				assert.Nil(t, contact.CustomJSON1.Data)
				// Other fields should be nil
				assert.Nil(t, contact.LastName)
				contact.ID = storedID
				return false, nil
			})

		mockRepo.EXPECT().GetContactByID(ctx, workspaceID, storedID).Return(&domain.Contact{Email: "null@example.com"}, nil)

		result := service.UpsertContact(ctx, workspaceID, contactWithNulls)
		assert.Equal(t, domain.UpsertContactOperationUpdate, result.Action)
		assert.Empty(t, result.Error)
	})
}

func TestContactService_BatchImportContacts(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	service, mockRepo, _, mockAuthService, _, _, _, _, _, _, _, _, mockLogger := createContactServiceWithMocks(ctrl)

	ctx := context.Background()
	workspaceID := "workspace123"

	userWorkspace := &domain.UserWorkspace{
		UserID:      "user123",
		WorkspaceID: workspaceID,
		Role:        "member",
		Permissions: domain.UserPermissions{
			domain.PermissionResourceContacts: {Read: true, Write: true},
		},
	}

	t.Run("authentication error", func(t *testing.T) {
		contacts := []*domain.Contact{
			{Email: "contact1@example.com"},
		}

		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, nil, nil, errors.New("auth error"))

		response := service.BatchImportContacts(ctx, workspaceID, contacts, nil)
		assert.NotNil(t, response)
		assert.Contains(t, response.Error, "failed to authenticate user")
	})

	t.Run("validation error", func(t *testing.T) {
		contacts := []*domain.Contact{
			{Email: ""}, // Invalid email
		}

		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)

		response := service.BatchImportContacts(ctx, workspaceID, contacts, nil)
		assert.NotNil(t, response)

		// Find the error operation in the response
		var foundErrorOp bool
		for _, op := range response.Operations {
			if op != nil && op.Action == domain.UpsertContactOperationError {
				foundErrorOp = true
				assert.Equal(t, "", op.Email)
				assert.Contains(t, op.Error, "invalid contact")
				break
			}
		}
		assert.True(t, foundErrorOp, "No error operation found in response")
	})

	t.Run("repository error", func(t *testing.T) {
		contacts := []*domain.Contact{
			{Email: "valid@example.com"},
		}

		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockRepo.EXPECT().BulkUpsertContacts(ctx, workspaceID, gomock.Any()).Return(nil, errors.New("repo error"))
		mockLogger.EXPECT().Error(gomock.Any())

		response := service.BatchImportContacts(ctx, workspaceID, contacts, nil)
		assert.NotNil(t, response)

		// Find the error operation in the response
		var foundErrorOp bool
		for _, op := range response.Operations {
			if op != nil && op.Action == domain.UpsertContactOperationError {
				foundErrorOp = true
				assert.Equal(t, "valid@example.com", op.Email)
				assert.Contains(t, op.Error, "failed to upsert contact")
				break
			}
		}
		assert.True(t, foundErrorOp, "No error operation found in response")
	})

	t.Run("successful mixed operations", func(t *testing.T) {
		contacts := []*domain.Contact{
			{Email: "new@example.com"},
			{Email: "existing@example.com"},
		}

		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)

		// Expect bulk upsert with both contacts
		mockRepo.EXPECT().BulkUpsertContacts(ctx, workspaceID, contacts).Return([]domain.BulkUpsertResult{
			{Email: "new@example.com", IsNew: true},
			{Email: "existing@example.com", IsNew: false},
		}, nil)

		response := service.BatchImportContacts(ctx, workspaceID, contacts, nil)
		assert.NotNil(t, response)
		assert.Empty(t, response.Error)

		// Verify operations
		assert.Len(t, response.Operations, 2)

		// Find the operations by email
		var newOp, existingOp *domain.UpsertContactOperation
		for _, op := range response.Operations {
			switch op.Email {
			case "new@example.com":
				newOp = op
			case "existing@example.com":
				existingOp = op
			}
		}

		assert.NotNil(t, newOp)
		assert.Equal(t, domain.UpsertContactOperationCreate, newOp.Action)
		assert.NotNil(t, existingOp)
		assert.Equal(t, domain.UpsertContactOperationUpdate, existingOp.Action)
	})
}

func TestContactService_BatchImportContacts_WithBulkOperations(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	service, mockRepo, _, mockAuthService, _, _, mockContactListRepo, _, _, _, _, _, mockLogger := createContactServiceWithMocks(ctrl)

	ctx := context.Background()
	workspaceID := "workspace123"

	userWorkspace := &domain.UserWorkspace{
		UserID:      "user123",
		WorkspaceID: workspaceID,
		Role:        "admin",
		Permissions: domain.UserPermissions{
			domain.PermissionResourceContacts: {Read: true, Write: true},
			domain.PermissionResourceLists:    {Read: true, Write: true},
		},
	}

	t.Run("successful bulk import without lists", func(t *testing.T) {
		contacts := []*domain.Contact{
			{Email: "test1@example.com"},
			{Email: "test2@example.com"},
			{Email: "test3@example.com"},
		}

		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)

		// Expect bulk upsert to be called with all valid contacts
		mockRepo.EXPECT().BulkUpsertContacts(ctx, workspaceID, contacts).Return([]domain.BulkUpsertResult{
			{Email: "test1@example.com", IsNew: true},
			{Email: "test2@example.com", IsNew: true},
			{Email: "test3@example.com", IsNew: false},
		}, nil)

		response := service.BatchImportContacts(ctx, workspaceID, contacts, nil)

		assert.NotNil(t, response)
		assert.Empty(t, response.Error)
		assert.Len(t, response.Operations, 3)
		assert.Equal(t, domain.UpsertContactOperationCreate, response.Operations[0].Action)
		assert.Equal(t, domain.UpsertContactOperationCreate, response.Operations[1].Action)
		assert.Equal(t, domain.UpsertContactOperationUpdate, response.Operations[2].Action)
	})

	t.Run("successful bulk import with lists", func(t *testing.T) {
		contacts := []*domain.Contact{
			{Email: "test1@example.com"},
			{Email: "test2@example.com"},
		}
		listIDs := []string{"list1", "list2"}

		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)

		mockRepo.EXPECT().BulkUpsertContacts(ctx, workspaceID, contacts).Return([]domain.BulkUpsertResult{
			{ID: "0190a1b2-0000-7000-8000-000000000001", Email: "test1@example.com", IsNew: true},
			{ID: "0190a1b2-0000-7000-8000-000000000002", Email: "test2@example.com", IsNew: true},
		}, nil)

		// The contacts just written are subscribed by their ids
		mockContactListRepo.EXPECT().BulkAddContactsToLists(
			ctx,
			workspaceID,
			[]string{"0190a1b2-0000-7000-8000-000000000001", "0190a1b2-0000-7000-8000-000000000002"},
			listIDs,
			domain.ContactListStatusActive,
		).Return(nil)

		response := service.BatchImportContacts(ctx, workspaceID, contacts, listIDs)

		assert.NotNil(t, response)
		assert.Empty(t, response.Error)
		assert.Len(t, response.Operations, 2)
	})

	t.Run("bulk import with validation errors", func(t *testing.T) {
		contacts := []*domain.Contact{
			{Email: "valid@example.com"},
			{Email: ""}, // Invalid - no email
			{Email: "another@example.com"},
		}

		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)

		// Only valid contacts should be passed to bulk upsert
		validContacts := []*domain.Contact{
			{Email: "valid@example.com"},
			{Email: "another@example.com"},
		}

		mockRepo.EXPECT().BulkUpsertContacts(ctx, workspaceID, validContacts).Return([]domain.BulkUpsertResult{
			{Email: "valid@example.com", IsNew: true},
			{Email: "another@example.com", IsNew: true},
		}, nil)

		response := service.BatchImportContacts(ctx, workspaceID, contacts, nil)

		assert.NotNil(t, response)
		assert.Empty(t, response.Error)
		assert.Len(t, response.Operations, 3) // 2 success + 1 validation error

		// Check that one operation is an error
		errorCount := 0
		for _, op := range response.Operations {
			if op.Action == domain.UpsertContactOperationError {
				errorCount++
			}
		}
		assert.Equal(t, 1, errorCount)
	})

	t.Run("bulk upsert fails", func(t *testing.T) {
		contacts := []*domain.Contact{
			{Email: "test1@example.com"},
			{Email: "test2@example.com"},
		}

		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)

		mockRepo.EXPECT().BulkUpsertContacts(ctx, workspaceID, contacts).Return(nil, errors.New("database error"))
		mockLogger.EXPECT().Error(gomock.Any())

		response := service.BatchImportContacts(ctx, workspaceID, contacts, nil)

		assert.NotNil(t, response)
		assert.Empty(t, response.Error)
		assert.Len(t, response.Operations, 2)
		// All operations should be marked as errors
		for _, op := range response.Operations {
			assert.Equal(t, domain.UpsertContactOperationError, op.Action)
		}
	})

	t.Run("list subscription fails (non-critical)", func(t *testing.T) {
		contacts := []*domain.Contact{
			{Email: "test1@example.com"},
		}
		listIDs := []string{"list1"}

		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)

		mockRepo.EXPECT().BulkUpsertContacts(ctx, workspaceID, contacts).Return([]domain.BulkUpsertResult{
			{Email: "test1@example.com", IsNew: true},
		}, nil)

		// List subscription fails, but shouldn't fail the entire operation
		mockContactListRepo.EXPECT().BulkAddContactsToLists(
			gomock.Any(),
			gomock.Any(),
			gomock.Any(),
			gomock.Any(),
			gomock.Any(),
		).Return(errors.New("list error"))
		mockLogger.EXPECT().Error(gomock.Any())

		response := service.BatchImportContacts(ctx, workspaceID, contacts, listIDs)

		// Contact should still be created successfully
		assert.NotNil(t, response)
		assert.Empty(t, response.Error)
		assert.Len(t, response.Operations, 1)
		assert.Equal(t, domain.UpsertContactOperationCreate, response.Operations[0].Action)
	})

	t.Run("insufficient permissions for lists", func(t *testing.T) {
		contacts := []*domain.Contact{
			{Email: "test1@example.com"},
		}
		listIDs := []string{"list1"}

		userWorkspaceNoListPerms := &domain.UserWorkspace{
			UserID:      "user123",
			WorkspaceID: workspaceID,
			Role:        "member",
			Permissions: domain.UserPermissions{
				domain.PermissionResourceContacts: {Read: true, Write: true},
				domain.PermissionResourceLists:    {Read: true, Write: false},
			},
		}

		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, userWorkspaceNoListPerms, nil)

		response := service.BatchImportContacts(ctx, workspaceID, contacts, listIDs)

		assert.NotNil(t, response)
		assert.NotEmpty(t, response.Error)
		assert.Contains(t, response.Error, "write access to lists required")
	})
}

func TestContactService_BatchImportContacts_DuplicateEmails(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	service, mockRepo, _, mockAuthService, _, _, _, _, _, _, _, _, _ := createContactServiceWithMocks(ctrl)

	ctx := context.Background()
	workspaceID := "workspace123"

	userWorkspace := &domain.UserWorkspace{
		UserID:      "user123",
		WorkspaceID: workspaceID,
		Role:        "admin",
		Permissions: domain.UserPermissions{
			domain.PermissionResourceContacts: {Read: true, Write: true},
		},
	}

	t.Run("duplicate emails are deduplicated - last occurrence wins", func(t *testing.T) {
		// Input has the same email appearing 3 times with different first names
		contacts := []*domain.Contact{
			{Email: "duplicate@example.com", FirstName: &domain.NullableString{String: "First", IsNull: false}},
			{Email: "unique@example.com", FirstName: &domain.NullableString{String: "Unique", IsNull: false}},
			{Email: "duplicate@example.com", FirstName: &domain.NullableString{String: "Second", IsNull: false}},
			{Email: "duplicate@example.com", FirstName: &domain.NullableString{String: "Third", IsNull: false}}, // This should be kept
		}

		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)

		// After deduplication, only 2 contacts should be passed to BulkUpsertContacts
		// The last occurrence of duplicate@example.com (with FirstName="Third") should be kept
		mockRepo.EXPECT().BulkUpsertContacts(ctx, workspaceID, gomock.Any()).DoAndReturn(
			func(ctx context.Context, wsID string, deduped []*domain.Contact) ([]domain.BulkUpsertResult, error) {
				// Verify deduplication happened correctly
				assert.Len(t, deduped, 2)
				// Find the duplicate email contact and verify it has the last occurrence's data
				for _, c := range deduped {
					if c.Email == "duplicate@example.com" {
						assert.Equal(t, "Third", c.FirstName.String, "Should keep last occurrence")
					}
				}
				return []domain.BulkUpsertResult{
					{Email: "unique@example.com", IsNew: true},
					{Email: "duplicate@example.com", IsNew: true},
				}, nil
			})

		response := service.BatchImportContacts(ctx, workspaceID, contacts, nil)

		assert.NotNil(t, response)
		assert.Empty(t, response.Error)
		// Response should have 2 operations (deduplicated count)
		assert.Len(t, response.Operations, 2)
	})

	t.Run("single contact with duplicate email in batch", func(t *testing.T) {
		// Even with just 2 contacts where both have the same email
		contacts := []*domain.Contact{
			{Email: "same@example.com", FirstName: &domain.NullableString{String: "First", IsNull: false}},
			{Email: "same@example.com", FirstName: &domain.NullableString{String: "Last", IsNull: false}},
		}

		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)

		mockRepo.EXPECT().BulkUpsertContacts(ctx, workspaceID, gomock.Any()).DoAndReturn(
			func(ctx context.Context, wsID string, deduped []*domain.Contact) ([]domain.BulkUpsertResult, error) {
				assert.Len(t, deduped, 1)
				assert.Equal(t, "Last", deduped[0].FirstName.String)
				return []domain.BulkUpsertResult{
					{Email: "same@example.com", IsNew: true},
				}, nil
			})

		response := service.BatchImportContacts(ctx, workspaceID, contacts, nil)

		assert.NotNil(t, response)
		assert.Empty(t, response.Error)
		assert.Len(t, response.Operations, 1)
	})

	t.Run("no duplicates passes through unchanged", func(t *testing.T) {
		contacts := []*domain.Contact{
			{Email: "a@example.com"},
			{Email: "b@example.com"},
			{Email: "c@example.com"},
		}

		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)

		mockRepo.EXPECT().BulkUpsertContacts(ctx, workspaceID, contacts).Return([]domain.BulkUpsertResult{
			{Email: "a@example.com", IsNew: true},
			{Email: "b@example.com", IsNew: true},
			{Email: "c@example.com", IsNew: true},
		}, nil)

		response := service.BatchImportContacts(ctx, workspaceID, contacts, nil)

		assert.NotNil(t, response)
		assert.Empty(t, response.Error)
		assert.Len(t, response.Operations, 3)
	})
}

func TestContactService_BatchImportContacts_Chunking(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	service, mockRepo, _, mockAuthService, _, _, _, _, _, _, _, _, mockLogger := createContactServiceWithMocks(ctrl)

	ctx := context.Background()
	workspaceID := "workspace123"

	userWorkspace := &domain.UserWorkspace{
		UserID:      "user123",
		WorkspaceID: workspaceID,
		Role:        "admin",
		Permissions: domain.UserPermissions{
			domain.PermissionResourceContacts: {Read: true, Write: true},
		},
	}

	t.Run("large batch is chunked into multiple BulkUpsertContacts calls", func(t *testing.T) {
		// Create 501 contacts to force 2 chunks (500 + 1)
		contacts := make([]*domain.Contact, 501)
		for i := range contacts {
			contacts[i] = &domain.Contact{Email: fmt.Sprintf("test%d@example.com", i)}
		}

		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)

		// Expect 2 BulkUpsertContacts calls: first chunk of 500, then chunk of 1
		firstResults := make([]domain.BulkUpsertResult, 500)
		for i := 0; i < 500; i++ {
			firstResults[i] = domain.BulkUpsertResult{
				Email: fmt.Sprintf("test%d@example.com", i), IsNew: true,
			}
		}

		firstCall := mockRepo.EXPECT().BulkUpsertContacts(ctx, workspaceID, gomock.Any()).DoAndReturn(
			func(ctx context.Context, wsID string, chunk []*domain.Contact) ([]domain.BulkUpsertResult, error) {
				assert.Len(t, chunk, 500, "first chunk should have 500 contacts")
				return firstResults, nil
			})

		secondCall := mockRepo.EXPECT().BulkUpsertContacts(ctx, workspaceID, gomock.Any()).DoAndReturn(
			func(ctx context.Context, wsID string, chunk []*domain.Contact) ([]domain.BulkUpsertResult, error) {
				assert.Len(t, chunk, 1, "second chunk should have 1 contact")
				return []domain.BulkUpsertResult{
					{Email: "test500@example.com", IsNew: true},
				}, nil
			})

		gomock.InOrder(firstCall, secondCall)

		response := service.BatchImportContacts(ctx, workspaceID, contacts, nil)

		assert.NotNil(t, response)
		assert.Empty(t, response.Error)
		assert.Len(t, response.Operations, 501)

		// All operations should be successful creates
		for _, op := range response.Operations {
			assert.Equal(t, domain.UpsertContactOperationCreate, op.Action)
		}
	})

	t.Run("chunk failure continues with remaining chunks", func(t *testing.T) {
		// Create 501 contacts to force 2 chunks
		contacts := make([]*domain.Contact, 501)
		for i := range contacts {
			contacts[i] = &domain.Contact{Email: fmt.Sprintf("test%d@example.com", i)}
		}

		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)

		// First chunk of 500 fails
		firstCall := mockRepo.EXPECT().BulkUpsertContacts(ctx, workspaceID, gomock.Any()).DoAndReturn(
			func(ctx context.Context, wsID string, chunk []*domain.Contact) ([]domain.BulkUpsertResult, error) {
				assert.Len(t, chunk, 500)
				return nil, errors.New("database error on chunk 1")
			})
		mockLogger.EXPECT().Error(gomock.Any())

		// Second chunk of 1 succeeds
		secondCall := mockRepo.EXPECT().BulkUpsertContacts(ctx, workspaceID, gomock.Any()).DoAndReturn(
			func(ctx context.Context, wsID string, chunk []*domain.Contact) ([]domain.BulkUpsertResult, error) {
				assert.Len(t, chunk, 1)
				return []domain.BulkUpsertResult{
					{Email: "test500@example.com", IsNew: true},
				}, nil
			})

		gomock.InOrder(firstCall, secondCall)

		response := service.BatchImportContacts(ctx, workspaceID, contacts, nil)

		assert.NotNil(t, response)
		assert.Empty(t, response.Error)
		assert.Len(t, response.Operations, 501) // 500 errors + 1 success

		errorCount := 0
		successCount := 0
		for _, op := range response.Operations {
			if op.Action == domain.UpsertContactOperationError {
				errorCount++
			} else {
				successCount++
			}
		}
		assert.Equal(t, 500, errorCount, "failed chunk should produce 500 error operations")
		assert.Equal(t, 1, successCount, "successful chunk should produce 1 success operation")
	})
}

// An import is applied row by row, in the order of the file, when a row designates its
// contact otherwise than by its email, and a chunk is when its bulk statement meets a
// conflict. A row applied on its own writes what the bulk statement would: a null erases
// nothing. Its error is the error of that row alone.
func TestContactService_BatchImportContacts_RowByRow(t *testing.T) {
	const workspaceID = "workspace123"
	ctx := context.Background()
	writer := &domain.UserWorkspace{
		UserID: "user123", WorkspaceID: workspaceID, Role: "admin",
		Permissions: domain.UserPermissions{domain.PermissionResourceContacts: {Read: true, Write: true}},
	}
	const firstID, secondID = "0190a1b2-0000-7000-8000-000000000001", "0190a1b2-0000-7000-8000-000000000002"

	t.Run("a row that carries an id makes every row applied on its own, in order", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()
		service, mockRepo, _, mockAuthService, _, _, _, _, _, _, _, _, _ := createContactServiceWithMocks(ctrl)
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, writer, nil)

		byEmail := &domain.Contact{Email: "a@example.com"}
		byID := &domain.Contact{ID: firstID, Email: "moved@example.com"}
		refused := &domain.Contact{ExternalID: &domain.NullableString{String: "ext-9"}}
		gomock.InOrder(
			mockRepo.EXPECT().UpsertContact(ctx, workspaceID, byEmail, keepNullsUpsert).DoAndReturn(storesContactAs(secondID, "")),
			mockRepo.EXPECT().UpsertContact(ctx, workspaceID, byID, keepNullsUpsert).DoAndReturn(updatesContactAs(firstID, "")),
			mockRepo.EXPECT().UpsertContact(ctx, workspaceID, refused, keepNullsUpsert).Return(false, domain.ErrContactEmailRequired),
		)

		response := service.BatchImportContacts(ctx, workspaceID, []*domain.Contact{byEmail, byID, refused}, nil)

		require.Len(t, response.Operations, 3)
		assert.Equal(t, domain.UpsertContactOperationCreate, response.Operations[0].Action)
		assert.Equal(t, secondID, response.Operations[0].ContactID)
		assert.Equal(t, domain.UpsertContactOperationUpdate, response.Operations[1].Action)
		assert.Equal(t, firstID, response.Operations[1].ContactID)
		assert.Equal(t, domain.UpsertContactOperationError, response.Operations[2].Action)
		assert.Contains(t, response.Operations[2].Error, "index 2")
	})

	t.Run("a chunk whose bulk statement meets a conflict is applied row by row", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()
		service, mockRepo, _, mockAuthService, _, _, _, _, _, _, _, _, _ := createContactServiceWithMocks(ctrl)
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, writer, nil)

		first := &domain.Contact{Email: "a@example.com"}
		second := &domain.Contact{Email: "b@example.com"}
		gomock.InOrder(
			mockRepo.EXPECT().BulkUpsertContacts(ctx, workspaceID, gomock.Any()).
				Return(nil, fmt.Errorf("%w: deadlock detected", domain.ErrContactUpsertConflict)),
			mockRepo.EXPECT().UpsertContact(ctx, workspaceID, first, keepNullsUpsert).DoAndReturn(updatesContactAs(firstID, "")),
			mockRepo.EXPECT().UpsertContact(ctx, workspaceID, second, keepNullsUpsert).DoAndReturn(storesContactAs(secondID, "")),
		)

		response := service.BatchImportContacts(ctx, workspaceID, []*domain.Contact{first, second}, nil)

		require.Len(t, response.Operations, 2)
		assert.Equal(t, domain.UpsertContactOperationUpdate, response.Operations[0].Action)
		assert.Equal(t, domain.UpsertContactOperationCreate, response.Operations[1].Action)
	})
}

func TestContactService_CountContacts(t *testing.T) {
	// Test ContactService.CountContacts - this was at 0% coverage
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	service, mockRepo, _, mockAuthService, _, _, _, _, _, _, _, _, mockLogger := createContactServiceWithMocks(ctrl)

	ctx := context.Background()
	workspaceID := "workspace123"

	userWorkspace := &domain.UserWorkspace{
		UserID:      "user123",
		WorkspaceID: workspaceID,
		Role:        "member",
		Permissions: domain.UserPermissions{
			domain.PermissionResourceContacts: {Read: true, Write: true},
		},
	}

	t.Run("Success - Returns count", func(t *testing.T) {
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockRepo.EXPECT().Count(ctx, workspaceID).Return(42, nil)

		count, err := service.CountContacts(ctx, workspaceID)
		assert.NoError(t, err)
		assert.Equal(t, 42, count)
	})

	t.Run("Error - Authentication fails", func(t *testing.T) {
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, nil, nil, errors.New("auth error"))

		count, err := service.CountContacts(ctx, workspaceID)
		assert.Error(t, err)
		assert.Equal(t, 0, count)
		assert.Contains(t, err.Error(), "failed to authenticate user")
	})

	t.Run("Error - Insufficient permissions", func(t *testing.T) {
		userWorkspaceNoPerms := &domain.UserWorkspace{
			UserID:      "user123",
			WorkspaceID: workspaceID,
			Role:        "member",
			Permissions: domain.UserPermissions{
				domain.PermissionResourceContacts: {Read: false, Write: false},
			},
		}

		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, userWorkspaceNoPerms, nil)

		count, err := service.CountContacts(ctx, workspaceID)
		assert.Error(t, err)
		assert.Equal(t, 0, count)
		var permErr *domain.PermissionError
		assert.True(t, errors.As(err, &permErr))
	})

	t.Run("Error - Repository error", func(t *testing.T) {
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockRepo.EXPECT().Count(ctx, workspaceID).Return(0, errors.New("repository error"))
		mockLogger.EXPECT().Error(gomock.Any())

		count, err := service.CountContacts(ctx, workspaceID)
		assert.Error(t, err)
		assert.Equal(t, 0, count)
		assert.Contains(t, err.Error(), "failed to count contacts")
	})
}

func TestContactService_DeleteContactPurgesEmailQueue(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	service, mockContactRepo, _, mockAuthService, mockMessageHistoryRepo, mockInboundWebhookEventRepo, mockContactListRepo, mockContactTimelineRepo, mockEmailQueueRepo, mockCustomEventRepo, mockSegmentRepo, mockSegmentQueueRepo, mockLogger := createContactServiceWithMocks(ctrl)

	// The erasure purges added in S3. Armed loosely here on purpose — the order
	// they run in is pinned by TestContactService_DeleteContactPurgeOrder.
	mockCustomEventRepo.EXPECT().DeleteForEmail(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil).AnyTimes()
	mockSegmentRepo.EXPECT().DeleteForEmail(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil).AnyTimes()
	mockSegmentQueueRepo.EXPECT().RemoveFromQueue(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil).AnyTimes()

	ctx := context.Background()
	workspaceID := "test-workspace"
	email := "test@example.com"

	userWorkspace := &domain.UserWorkspace{
		UserID:      "user123",
		WorkspaceID: workspaceID,
		Role:        "member",
		Permissions: domain.UserPermissions{
			domain.PermissionResourceContacts: {Read: true, Write: true},
		},
	}

	t.Run("queued mail to the deleted address is dropped before anything else", func(t *testing.T) {
		// Ordering is the assertion. Every other step is cleanup of rows that
		// already exist; this one is the only step that stops an email from
		// being sent, so it runs first to keep the window in which a worker can
		// claim a row as small as possible.
		gomock.InOrder(
			mockEmailQueueRepo.EXPECT().DeleteForEmail(ctx, workspaceID, email).Return(int64(2), nil),
			mockMessageHistoryRepo.EXPECT().DeleteForEmail(ctx, workspaceID, email).Return(nil),
		)
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockInboundWebhookEventRepo.EXPECT().DeleteForEmail(ctx, workspaceID, email).Return(nil)
		mockContactListRepo.EXPECT().DeleteForEmail(ctx, workspaceID, email).Return(nil)
		mockContactRepo.EXPECT().DeleteContact(ctx, workspaceID, email).Return(nil)
		mockContactTimelineRepo.EXPECT().DeleteForEmail(ctx, workspaceID, email).Return(nil)

		assert.NoError(t, service.DeleteContact(ctx, workspaceID, email, domain.DeleteContactOptions{}))
	})

	t.Run("a failed purge aborts the deletion", func(t *testing.T) {
		// Fatal, not best-effort. Continuing would report the contact erased
		// while their queued mail is still on its way to them.
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockEmailQueueRepo.EXPECT().DeleteForEmail(ctx, workspaceID, email).Return(int64(0), fmt.Errorf("db down"))
		mockLogger.EXPECT().WithField("email", email).Return(mockLogger)
		mockLogger.EXPECT().Error(gomock.Any())

		err := service.DeleteContact(ctx, workspaceID, email, domain.DeleteContactOptions{})
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "failed to delete queued emails")
	})
}

// TestContactService_DeleteContactPurgeOrder pins the order the purges run in,
// because two of them are chained through database triggers.
//
//	contact_segments DELETE
//	  -> contact_segment_changes_trigger (AFTER INSERT OR DELETE)
//	     INSERTs a segment.left row into contact_timeline carrying OLD.email
//	     -> contact_timeline_queue_trigger (AFTER INSERT)
//	        INSERTs that address into contact_segment_queue
//
// So the segment purge must come BEFORE the timeline purge, or it puts the
// deleted address straight back on the timeline it just cleared; and the queue
// purge must come AFTER the timeline purge, or it runs before the row the
// cascade is about to create even exists.
//
// Every one of these steps individually "works" in any order. Only the
// composition is wrong, and only against a real database — which is why the
// ordering is asserted here as well as end to end.
func TestContactService_DeleteContactPurgeOrder(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	service, mockContactRepo, _, mockAuthService, mockMessageHistoryRepo, mockInboundWebhookEventRepo,
		mockContactListRepo, mockContactTimelineRepo, mockEmailQueueRepo, mockCustomEventRepo,
		mockSegmentRepo, mockSegmentQueueRepo, mockLogger := createContactServiceWithMocks(ctrl)
	_ = mockLogger

	ctx := context.Background()
	workspaceID := "test-workspace"
	email := "test@example.com"

	userWorkspace := &domain.UserWorkspace{
		UserID:      "user123",
		WorkspaceID: workspaceID,
		Role:        "member",
		Permissions: domain.UserPermissions{
			domain.PermissionResourceContacts: {Read: true, Write: true},
		},
	}

	mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)

	gomock.InOrder(
		// Stops mail going out; everything after only cleans up.
		mockEmailQueueRepo.EXPECT().DeleteForEmail(ctx, workspaceID, email).Return(int64(0), nil),
		mockMessageHistoryRepo.EXPECT().DeleteForEmail(ctx, workspaceID, email).Return(nil),
		mockInboundWebhookEventRepo.EXPECT().DeleteForEmail(ctx, workspaceID, email).Return(nil),
		mockContactListRepo.EXPECT().DeleteForEmail(ctx, workspaceID, email).Return(nil),
		// The contact row goes before its dependents, so an in-flight web
		// analytics flush fails its EXISTS guard instead of re-inserting.
		mockContactRepo.EXPECT().DeleteContact(ctx, workspaceID, email).Return(nil),
		mockCustomEventRepo.EXPECT().DeleteForEmail(ctx, workspaceID, email).Return(nil),
		mockSegmentRepo.EXPECT().DeleteForEmail(ctx, workspaceID, email).Return(nil),
		mockContactTimelineRepo.EXPECT().DeleteForEmail(ctx, workspaceID, email).Return(nil),
		mockSegmentQueueRepo.EXPECT().RemoveFromQueue(ctx, workspaceID, email).Return(nil),
	)

	require.NoError(t, service.DeleteContact(ctx, workspaceID, email, domain.DeleteContactOptions{}))
}

// Each new purge is fatal on error: reporting a contact as erased while a copy of
// their address survives is the outcome the whole slice exists to prevent.
func TestContactService_DeleteContactFailsLoudlyOnEachPurge(t *testing.T) {
	cases := []struct {
		name string
		arm  func(*mocks.MockCustomEventRepository, *mocks.MockSegmentRepository, *mocks.MockContactSegmentQueueRepository)
		want string
	}{
		{
			"custom events",
			func(ce *mocks.MockCustomEventRepository, _ *mocks.MockSegmentRepository, _ *mocks.MockContactSegmentQueueRepository) {
				ce.EXPECT().DeleteForEmail(gomock.Any(), gomock.Any(), gomock.Any()).Return(errors.New("db down"))
			},
			"failed to delete custom events",
		},
		{
			"segment memberships",
			func(ce *mocks.MockCustomEventRepository, sg *mocks.MockSegmentRepository, _ *mocks.MockContactSegmentQueueRepository) {
				ce.EXPECT().DeleteForEmail(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil)
				sg.EXPECT().DeleteForEmail(gomock.Any(), gomock.Any(), gomock.Any()).Return(errors.New("db down"))
			},
			"failed to delete contact segments",
		},
		{
			// The last purge in the sequence, and the one most easily forgotten
			// precisely because it runs after everything else has succeeded.
			"segment queue",
			func(ce *mocks.MockCustomEventRepository, sg *mocks.MockSegmentRepository, q *mocks.MockContactSegmentQueueRepository) {
				ce.EXPECT().DeleteForEmail(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil)
				sg.EXPECT().DeleteForEmail(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil)
				q.EXPECT().RemoveFromQueue(gomock.Any(), gomock.Any(), gomock.Any()).Return(errors.New("db down"))
			},
			"failed to remove contact from the segment queue",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			defer ctrl.Finish()

			service, mockContactRepo, _, mockAuthService, mockMessageHistoryRepo, mockInboundWebhookEventRepo,
				mockContactListRepo, mockContactTimelineRepo, mockEmailQueueRepo, mockCustomEventRepo,
				mockSegmentRepo, mockSegmentQueueRepo, mockLogger := createContactServiceWithMocks(ctrl)

			// The queue purge runs last, after the timeline purge, so reaching it
			// means everything before it succeeded.
			mockContactTimelineRepo.EXPECT().DeleteForEmail(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil).AnyTimes()

			ctx := context.Background()
			workspaceID := "test-workspace"
			email := "test@example.com"

			mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{},
				&domain.UserWorkspace{
					UserID: "u", WorkspaceID: workspaceID, Role: "member",
					Permissions: domain.UserPermissions{
						domain.PermissionResourceContacts: {Read: true, Write: true},
					},
				}, nil)
			mockEmailQueueRepo.EXPECT().DeleteForEmail(ctx, workspaceID, email).Return(int64(0), nil)
			mockMessageHistoryRepo.EXPECT().DeleteForEmail(ctx, workspaceID, email).Return(nil)
			mockInboundWebhookEventRepo.EXPECT().DeleteForEmail(ctx, workspaceID, email).Return(nil)
			mockContactListRepo.EXPECT().DeleteForEmail(ctx, workspaceID, email).Return(nil)
			mockContactRepo.EXPECT().DeleteContact(ctx, workspaceID, email).Return(nil)
			mockLogger.EXPECT().WithField("email", email).Return(mockLogger).AnyTimes()
			mockLogger.EXPECT().Error(gomock.Any()).AnyTimes()

			tc.arm(mockCustomEventRepo, mockSegmentRepo, mockSegmentQueueRepo)

			err := service.DeleteContact(ctx, workspaceID, email, domain.DeleteContactOptions{})
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
}

// TestContactService_PermissionDenialsAreTyped pins the typed denial the handler
// needs. UpsertContact and BatchImportContacts report through a struct rather than
// an error return, so the *domain.PermissionError has to travel on the struct's Err
// field: with only the prose in Error, errors.As finds nothing and the route answers
// 500 instead of 403. A genuine per-contact failure keeps reporting through Error
// alone and leaves Err nil.
func TestContactService_PermissionDenialsAreTyped(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	service, _, _, mockAuthService, _, _, _, _, _, _, _, _, mockLogger := createContactServiceWithMocks(ctrl)

	ctx := context.Background()
	workspaceID := "workspace123"

	userWorkspace := func(permissions domain.UserPermissions) *domain.UserWorkspace {
		return &domain.UserWorkspace{
			UserID:      "user123",
			WorkspaceID: workspaceID,
			Role:        "member",
			Permissions: permissions,
		}
	}
	noContactWrite := userWorkspace(domain.UserPermissions{
		domain.PermissionResourceContacts: {Read: true, Write: false},
	})
	noListWrite := userWorkspace(domain.UserPermissions{
		domain.PermissionResourceContacts: {Read: true, Write: true},
		domain.PermissionResourceLists:    {Read: true, Write: false},
	})
	fullWrite := userWorkspace(domain.UserPermissions{
		domain.PermissionResourceContacts: {Read: true, Write: true},
	})

	t.Run("UpsertContact denied on contacts write", func(t *testing.T) {
		contact := &domain.Contact{Email: "test@example.com"}
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, noContactWrite, nil)
		mockLogger.EXPECT().WithField("email", contact.Email).Return(mockLogger)
		mockLogger.EXPECT().Error("Insufficient permissions: write access to contacts required")

		result := service.UpsertContact(ctx, workspaceID, contact)
		assert.Equal(t, domain.UpsertContactOperationError, result.Action)
		assert.Equal(t, "Insufficient permissions: write access to contacts required", result.Error)

		var permErr *domain.PermissionError
		require.True(t, errors.As(result.Err, &permErr))
		assert.Equal(t, domain.PermissionResourceContacts, permErr.Resource)
		assert.Equal(t, domain.PermissionTypeWrite, permErr.Permission)
	})

	t.Run("BatchImportContacts denied on contacts write", func(t *testing.T) {
		contacts := []*domain.Contact{{Email: "contact1@example.com"}}
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, noContactWrite, nil)

		response := service.BatchImportContacts(ctx, workspaceID, contacts, nil)
		assert.Equal(t, "Insufficient permissions: write access to contacts required", response.Error)

		var permErr *domain.PermissionError
		require.True(t, errors.As(response.Err, &permErr))
		assert.Equal(t, domain.PermissionResourceContacts, permErr.Resource)
		assert.Equal(t, domain.PermissionTypeWrite, permErr.Permission)
	})

	t.Run("BatchImportContacts denied on lists write", func(t *testing.T) {
		contacts := []*domain.Contact{{Email: "contact1@example.com"}}
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, noListWrite, nil)

		response := service.BatchImportContacts(ctx, workspaceID, contacts, []string{"list123"})
		assert.Equal(t, "Insufficient permissions: write access to lists required", response.Error)

		var permErr *domain.PermissionError
		require.True(t, errors.As(response.Err, &permErr))
		assert.Equal(t, domain.PermissionResourceLists, permErr.Resource)
		assert.Equal(t, domain.PermissionTypeWrite, permErr.Permission)
	})

	t.Run("UpsertContact validation failure carries no typed error", func(t *testing.T) {
		invalidContact := &domain.Contact{Email: ""}
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, fullWrite, nil)
		mockLogger.EXPECT().WithField("email", invalidContact.Email).Return(mockLogger)
		mockLogger.EXPECT().Error(gomock.Any())

		result := service.UpsertContact(ctx, workspaceID, invalidContact)
		assert.Equal(t, domain.UpsertContactOperationError, result.Action)
		assert.NotEmpty(t, result.Error)
		assert.NoError(t, result.Err)
	})
}

// TestContactService_AuthenticationFailureCarriesTypedError pins the companion to
// the permission cases above: an authentication failure must travel on Err too,
// not only on the display string.
//
// Both methods report through a response struct instead of returning an error, so
// Err is the sole channel that survives with a type attached. Setting only Error
// left the handler with a nil to match on, and every authentication failure —
// revoked key, non-member, unknown workspace — collapsed into the handler's
// catch-all status. A revoked key answering anything but 401 is the expensive one:
// integrations key off that status to prompt for re-authentication, so the Zap
// stops with a generic failure and nobody is ever asked to reconnect.
func TestContactService_AuthenticationFailureCarriesTypedError(t *testing.T) {
	ctx := context.Background()
	workspaceID := "workspace123"

	testCases := []struct {
		name string
		// authErr is wrapped the way AuthenticateUserForWorkspace wraps on its way
		// up, so the assertions also pin that Err stays unwrappable through it.
		authErr error
		assert  func(t *testing.T, err error)
	}{
		{
			name:    "revoked api key",
			authErr: fmt.Errorf("api key has been revoked: %w", domain.ErrAPIKeyRevoked),
			assert: func(t *testing.T, err error) {
				assert.True(t, errors.Is(err, domain.ErrAPIKeyRevoked))
			},
		},
		{
			name:    "not a member",
			authErr: fmt.Errorf("failed to get user workspace: %w", domain.ErrUserNotInWorkspace),
			assert: func(t *testing.T, err error) {
				assert.True(t, errors.Is(err, domain.ErrUserNotInWorkspace))
			},
		},
		{
			name:    "unknown workspace",
			authErr: fmt.Errorf("failed to get workspace: %w", &domain.ErrWorkspaceNotFound{WorkspaceID: workspaceID}),
			assert: func(t *testing.T, err error) {
				var notFound *domain.ErrWorkspaceNotFound
				require.True(t, errors.As(err, &notFound))
				assert.Equal(t, workspaceID, notFound.WorkspaceID)
			},
		},
	}

	for _, tc := range testCases {
		t.Run("UpsertContact/"+tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			defer ctrl.Finish()

			service, _, _, mockAuthService, _, _, _, _, _, _, _, _, mockLogger := createContactServiceWithMocks(ctrl)
			mockLogger.EXPECT().WithField(gomock.Any(), gomock.Any()).Return(mockLogger).AnyTimes()
			mockLogger.EXPECT().Error(gomock.Any()).AnyTimes()

			mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).
				Return(ctx, nil, nil, tc.authErr)

			result := service.UpsertContact(ctx, workspaceID, &domain.Contact{Email: "test@example.com"})
			assert.Equal(t, domain.UpsertContactOperationError, result.Action)
			assert.NotEmpty(t, result.Error)
			require.Error(t, result.Err)
			tc.assert(t, result.Err)
		})

		t.Run("BatchImportContacts/"+tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			defer ctrl.Finish()

			service, _, _, mockAuthService, _, _, _, _, _, _, _, _, mockLogger := createContactServiceWithMocks(ctrl)
			mockLogger.EXPECT().WithField(gomock.Any(), gomock.Any()).Return(mockLogger).AnyTimes()
			mockLogger.EXPECT().Error(gomock.Any()).AnyTimes()

			mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).
				Return(ctx, nil, nil, tc.authErr)

			response := service.BatchImportContacts(ctx, workspaceID, []*domain.Contact{{Email: "contact1@example.com"}}, nil)
			require.NotNil(t, response)
			assert.Contains(t, response.Error, "failed to authenticate user")
			require.Error(t, response.Err)
			tc.assert(t, response.Err)
		})
	}
}

// The erasure steps of the contact_erasure repository take their place in the order: the
// contact_lists rows are deleted and their opt-outs hashed in one statement (or, with
// forget_opt_outs, every hash of the address is deleted), the journeys go after the segment
// step whose segment.left rows would enrol the contact again, and the webhook deliveries
// after every step that queues one.
func TestContactService_DeleteContactErasureSteps(t *testing.T) {
	userWorkspace := &domain.UserWorkspace{
		UserID: "user123", WorkspaceID: "test-workspace", Role: "member",
		Permissions: domain.UserPermissions{domain.PermissionResourceContacts: {Read: true, Write: true}},
	}
	const workspaceID, email = "test-workspace", "test@example.com"

	for _, forget := range []bool{false, true} {
		t.Run(fmt.Sprintf("forget opt-outs %v", forget), func(t *testing.T) {
			ctrl := gomock.NewController(t)
			service, mockContactRepo, _, mockAuthService, mockMessageHistoryRepo, mockInboundWebhookEventRepo,
				mockContactListRepo, mockContactTimelineRepo, mockEmailQueueRepo, mockCustomEventRepo,
				mockSegmentRepo, mockSegmentQueueRepo, _ := createContactServiceWithMocks(ctrl)
			erasure := mocks.NewMockContactErasureRepository(ctrl)
			service.SetErasureRepository(erasure)
			ctx := context.Background()
			mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)

			calls := []*gomock.Call{
				mockEmailQueueRepo.EXPECT().DeleteForEmail(ctx, workspaceID, email).Return(int64(0), nil),
				mockMessageHistoryRepo.EXPECT().DeleteForEmail(ctx, workspaceID, email).Return(nil),
				mockInboundWebhookEventRepo.EXPECT().DeleteForEmail(ctx, workspaceID, email).Return(nil),
			}
			if forget {
				calls = append(calls, erasure.EXPECT().ForgetOptOutHashes(ctx, workspaceID, email).Return(nil))
				erasure.EXPECT().DeleteListRowsKeepingOptOuts(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
			} else {
				calls = append(calls, erasure.EXPECT().DeleteListRowsKeepingOptOuts(ctx, workspaceID, email, domain.OptOutHashSourceDelete).Return(int64(1), nil))
				erasure.EXPECT().ForgetOptOutHashes(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
			}
			calls = append(calls,
				mockContactListRepo.EXPECT().DeleteForEmail(ctx, workspaceID, email).Return(nil),
				mockContactRepo.EXPECT().DeleteContact(ctx, workspaceID, email).Return(nil),
				mockCustomEventRepo.EXPECT().DeleteForEmail(ctx, workspaceID, email).Return(nil),
				mockSegmentRepo.EXPECT().DeleteForEmail(ctx, workspaceID, email).Return(nil),
				mockContactTimelineRepo.EXPECT().DeleteForEmail(ctx, workspaceID, email).Return(nil),
				mockSegmentQueueRepo.EXPECT().RemoveFromQueue(ctx, workspaceID, email).Return(nil),
				erasure.EXPECT().DeleteJourneysForEmail(ctx, workspaceID, email).Return(nil),
				erasure.EXPECT().DeleteEngagementForEmail(ctx, workspaceID, email).Return(nil),
				erasure.EXPECT().DeleteWebhookDeliveriesForEmail(ctx, workspaceID, email).Return(int64(2), nil),
			)
			gomock.InOrder(calls...)

			require.NoError(t, service.DeleteContact(ctx, workspaceID, email, domain.DeleteContactOptions{ForgetOptOuts: forget}))
		})
	}
}

// A failure to hash the opt-outs, or to forget them, stops the deletion before anything
// else goes. The other two erasure steps are fatal like every other step.
func TestContactService_DeleteContactErasureFailures(t *testing.T) {
	userWorkspace := &domain.UserWorkspace{
		UserID: "user123", WorkspaceID: "ws", Role: "member",
		Permissions: domain.UserPermissions{domain.PermissionResourceContacts: {Read: true, Write: true}},
	}
	for _, tc := range []struct {
		name   string
		fail   string
		forget bool
		want   string
	}{
		{"hashes", "hashes", false, "failed to record opt-out hashes"},
		{"forget", "forget", true, "failed to forget opt-out hashes"},
		{"journeys", "journeys", false, "failed to delete automation journeys"},
		{"webhook deliveries", "deliveries", false, "failed to delete webhook deliveries"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			service, mockContactRepo, _, mockAuthService, mockMessageHistoryRepo, mockInboundWebhookEventRepo,
				mockContactListRepo, mockContactTimelineRepo, mockEmailQueueRepo, mockCustomEventRepo,
				mockSegmentRepo, mockSegmentQueueRepo, mockLogger := createContactServiceWithMocks(ctrl)
			mockLogger.EXPECT().WithField(gomock.Any(), gomock.Any()).Return(mockLogger).AnyTimes()
			mockLogger.EXPECT().Error(gomock.Any()).AnyTimes()
			erasure := mocks.NewMockContactErasureRepository(ctrl)
			service.SetErasureRepository(erasure)
			ctx := context.Background()
			const ws, email = "ws", "a@example.com"
			mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, ws).Return(ctx, &domain.User{}, userWorkspace, nil)
			mockEmailQueueRepo.EXPECT().DeleteForEmail(ctx, ws, email).Return(int64(0), nil)
			mockMessageHistoryRepo.EXPECT().DeleteForEmail(ctx, ws, email).Return(nil)
			mockInboundWebhookEventRepo.EXPECT().DeleteForEmail(ctx, ws, email).Return(nil)

			boom := errors.New("boom")
			switch tc.fail {
			case "hashes":
				erasure.EXPECT().DeleteListRowsKeepingOptOuts(ctx, ws, email, domain.OptOutHashSourceDelete).Return(int64(0), boom)
			case "forget":
				erasure.EXPECT().ForgetOptOutHashes(ctx, ws, email).Return(boom)
			default:
				erasure.EXPECT().DeleteListRowsKeepingOptOuts(ctx, ws, email, domain.OptOutHashSourceDelete).Return(int64(0), nil)
				mockContactListRepo.EXPECT().DeleteForEmail(ctx, ws, email).Return(nil)
				mockContactRepo.EXPECT().DeleteContact(ctx, ws, email).Return(nil)
				mockCustomEventRepo.EXPECT().DeleteForEmail(ctx, ws, email).Return(nil)
				mockSegmentRepo.EXPECT().DeleteForEmail(ctx, ws, email).Return(nil)
				mockContactTimelineRepo.EXPECT().DeleteForEmail(ctx, ws, email).Return(nil)
				mockSegmentQueueRepo.EXPECT().RemoveFromQueue(ctx, ws, email).Return(nil)
				if tc.fail == "journeys" {
					erasure.EXPECT().DeleteJourneysForEmail(ctx, ws, email).Return(boom)
				} else {
					erasure.EXPECT().DeleteJourneysForEmail(ctx, ws, email).Return(nil)
					erasure.EXPECT().DeleteEngagementForEmail(ctx, ws, email).Return(nil)
					erasure.EXPECT().DeleteWebhookDeliveriesForEmail(ctx, ws, email).Return(int64(0), boom)
				}
			}

			err := service.DeleteContact(ctx, ws, email, domain.DeleteContactOptions{ForgetOptOuts: tc.forget})
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
}

// The purge's drain erases what a deleted contact left, in DeleteContact's order, without
// authenticating and without touching list rows: any that exist belong to the address
// created again since, and may be opt-outs the restore trigger just put back.
func TestContactService_EraseHistoryOfDeletedContact(t *testing.T) {
	const workspaceID, email = "test-workspace", "gone@example.com"
	ctrl := gomock.NewController(t)
	service, mockContactRepo, _, _, mockMessageHistoryRepo, mockInboundWebhookEventRepo,
		mockContactListRepo, mockContactTimelineRepo, _, mockCustomEventRepo,
		mockSegmentRepo, mockSegmentQueueRepo, _ := createContactServiceWithMocks(ctrl)
	erasure := mocks.NewMockContactErasureRepository(ctrl)
	service.SetErasureRepository(erasure)
	ctx := context.Background()

	mockContactListRepo.EXPECT().DeleteForEmail(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
	mockContactRepo.EXPECT().DeleteContact(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
	gomock.InOrder(
		mockMessageHistoryRepo.EXPECT().DeleteForEmail(ctx, workspaceID, email).Return(nil),
		mockInboundWebhookEventRepo.EXPECT().DeleteForEmail(ctx, workspaceID, email).Return(nil),
		mockCustomEventRepo.EXPECT().DeleteForEmail(ctx, workspaceID, email).Return(nil),
		mockSegmentRepo.EXPECT().DeleteForEmail(ctx, workspaceID, email).Return(nil),
		mockContactTimelineRepo.EXPECT().DeleteForEmail(ctx, workspaceID, email).Return(nil),
		mockSegmentQueueRepo.EXPECT().RemoveFromQueue(ctx, workspaceID, email).Return(nil),
		erasure.EXPECT().DeleteJourneysForEmail(ctx, workspaceID, email).Return(nil),
		erasure.EXPECT().DeleteEngagementForEmail(ctx, workspaceID, email).Return(nil),
		erasure.EXPECT().DeleteWebhookDeliveriesForEmail(ctx, workspaceID, email).Return(int64(0), nil),
	)
	require.NoError(t, service.EraseHistoryOfDeletedContact(ctx, workspaceID, email))
}

// storedID is the id the mocked repository gives the contact it writes.
const storedID = "0190a1b2-0000-7000-8000-00000000000a"

// storesContactAs mocks a repository upsert that created the contact: like the real one, it
// leaves on the contact the id, and the email when one is given, of the stored row.
func storesContactAs(id, email string) func(context.Context, string, *domain.Contact, ...domain.ContactUpsertOption) (bool, error) {
	return func(_ context.Context, _ string, c *domain.Contact, _ ...domain.ContactUpsertOption) (bool, error) {
		c.ID = id
		if email != "" {
			c.Email = email
		}
		return true, nil
	}
}

// updatesContactAs is storesContactAs for an upsert that found the contact.
func updatesContactAs(id, email string) func(context.Context, string, *domain.Contact, ...domain.ContactUpsertOption) (bool, error) {
	return func(ctx context.Context, ws string, c *domain.Contact, opts ...domain.ContactUpsertOption) (bool, error) {
		_, err := storesContactAs(id, email)(ctx, ws, c, opts...)
		return false, err
	}
}

func TestContactService_GetContactByID(t *testing.T) {
	const workspaceID = "workspace123"
	reader := &domain.UserWorkspace{
		UserID: "user123", WorkspaceID: workspaceID, Role: "member",
		Permissions: domain.UserPermissions{domain.PermissionResourceContacts: {Read: true}},
	}
	stored := &domain.Contact{ID: storedID, Email: "stored@example.com"}

	t.Run("a member who reads contacts gets the contact, by its id in lower case", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		service, mockRepo, _, mockAuthService, _, _, _, _, _, _, _, _, _ := createContactServiceWithMocks(ctrl)
		ctx := context.Background()
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, reader, nil)
		mockRepo.EXPECT().GetContactByID(ctx, workspaceID, storedID).Return(stored, nil)

		got, err := service.GetContactByID(ctx, workspaceID, "  "+strings.ToUpper(storedID)+" ")
		require.NoError(t, err)
		assert.Same(t, stored, got)
	})

	t.Run("a caller that is not authenticated reads nothing", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		service, _, _, mockAuthService, _, _, _, _, _, _, _, _, _ := createContactServiceWithMocks(ctrl)
		ctx := context.Background()
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, nil, nil, errors.New("auth error"))

		got, err := service.GetContactByID(ctx, workspaceID, storedID)
		require.ErrorContains(t, err, "failed to authenticate user")
		assert.Nil(t, got)
	})

	t.Run("a member who cannot read contacts is refused", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		service, _, _, mockAuthService, _, _, _, _, _, _, _, _, _ := createContactServiceWithMocks(ctrl)
		ctx := context.Background()
		blind := &domain.UserWorkspace{UserID: "user123", WorkspaceID: workspaceID, Role: "member", Permissions: domain.UserPermissions{}}
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, blind, nil)

		got, err := service.GetContactByID(ctx, workspaceID, storedID)
		var permission *domain.PermissionError
		require.ErrorAs(t, err, &permission)
		assert.Nil(t, got)
	})

	t.Run("a system call reads without a user", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		service, mockRepo, _, _, _, _, _, _, _, _, _, _, _ := createContactServiceWithMocks(ctrl)
		ctx := context.WithValue(context.Background(), domain.SystemCallKey, true)
		mockRepo.EXPECT().GetContactByID(ctx, workspaceID, storedID).Return(stored, nil)

		got, err := service.GetContactByID(ctx, workspaceID, storedID)
		require.NoError(t, err)
		assert.Same(t, stored, got)
	})

	t.Run("an id nobody has is not found, and is not logged as a failure", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		service, mockRepo, _, mockAuthService, _, _, _, _, _, _, _, _, _ := createContactServiceWithMocks(ctrl)
		ctx := context.Background()
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, reader, nil)
		mockRepo.EXPECT().GetContactByID(ctx, workspaceID, storedID).Return(nil, domain.ErrContactNotFound)

		got, err := service.GetContactByID(ctx, workspaceID, storedID)
		require.ErrorIs(t, err, domain.ErrContactNotFound)
		assert.Nil(t, got)
	})

	t.Run("a read failure is logged and returned", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		service, mockRepo, _, mockAuthService, _, _, _, _, _, _, _, _, mockLogger := createContactServiceWithMocks(ctrl)
		ctx := context.Background()
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(ctx, workspaceID).Return(ctx, &domain.User{}, reader, nil)
		mockRepo.EXPECT().GetContactByID(ctx, workspaceID, storedID).Return(nil, errors.New("connection reset"))
		mockLogger.EXPECT().WithField("contact_id", storedID).Return(mockLogger)
		mockLogger.EXPECT().Error(gomock.Any())

		got, err := service.GetContactByID(ctx, workspaceID, storedID)
		require.ErrorContains(t, err, "failed to get contact by id: connection reset")
		assert.Nil(t, got)
	})
}
