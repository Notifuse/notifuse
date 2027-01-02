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
)

func TestNewSystemNotificationService(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockMailer := pkgmocks.NewMockMailer(ctrl)
	mockLogger := pkgmocks.NewMockLogger(ctrl)

	service := NewSystemNotificationService(
		mockWorkspaceRepo,
		mockMailer,
		mockLogger,
	)

	assert.NotNil(t, service, "Service should not be nil")
	assert.Equal(t, mockWorkspaceRepo, service.workspaceRepo)
	assert.Equal(t, mockMailer, service.mailer)
	assert.Equal(t, mockLogger, service.logger)
}

func TestSystemNotificationService_notifyWorkspaceOwners(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockMailer := pkgmocks.NewMockMailer(ctrl)
	mockLogger := pkgmocks.NewMockLogger(ctrl)

	service := NewSystemNotificationService(
		mockWorkspaceRepo,
		mockMailer,
		mockLogger,
	)

	ctx := context.Background()
	workspaceID := "workspace-123"

	t.Run("Success - Notify single owner", func(t *testing.T) {
		workspaceUsers := []*domain.UserWorkspaceWithEmail{
			{
				UserWorkspace: domain.UserWorkspace{
					UserID:      "user-1",
					WorkspaceID: "workspace-123",
					Role:        "owner",
				},
				Email: "owner@example.com",
			},
		}

		mockWorkspaceRepo.EXPECT().GetWorkspaceUsersWithEmail(ctx, workspaceID).Return(workspaceUsers, nil)

		mockLogger.EXPECT().WithFields(gomock.Any()).Return(mockLogger)
		mockLogger.EXPECT().Info("Notification sent successfully to workspace owner")

		notificationFunc := func(owner *domain.UserWorkspaceWithEmail) error {
			assert.Equal(t, "owner@example.com", owner.Email)
			return nil
		}

		err := service.notifyWorkspaceOwners(ctx, workspaceID, notificationFunc)
		assert.NoError(t, err)
	})

	t.Run("Success - Notify multiple owners", func(t *testing.T) {
		workspaceUsers := []*domain.UserWorkspaceWithEmail{
			{
				UserWorkspace: domain.UserWorkspace{
					UserID:      "user-1",
					WorkspaceID: "workspace-123",
					Role:        "owner",
				},
				Email: "owner1@example.com",
			},
			{
				UserWorkspace: domain.UserWorkspace{
					UserID:      "user-2",
					WorkspaceID: "workspace-123",
					Role:        "owner",
				},
				Email: "owner2@example.com",
			},
			{
				UserWorkspace: domain.UserWorkspace{
					UserID:      "user-3",
					WorkspaceID: "workspace-123",
					Role:        "member", // Not an owner
				},
				Email: "member@example.com",
			},
		}

		mockWorkspaceRepo.EXPECT().GetWorkspaceUsersWithEmail(ctx, workspaceID).Return(workspaceUsers, nil)

		// Expect two successful notifications
		mockLogger.EXPECT().WithFields(gomock.Any()).Return(mockLogger).Times(2)
		mockLogger.EXPECT().Info("Notification sent successfully to workspace owner").Times(2)

		callCount := 0
		expectedEmails := []string{"owner1@example.com", "owner2@example.com"}

		notificationFunc := func(owner *domain.UserWorkspaceWithEmail) error {
			assert.Contains(t, expectedEmails, owner.Email)
			callCount++
			return nil
		}

		err := service.notifyWorkspaceOwners(ctx, workspaceID, notificationFunc)
		assert.NoError(t, err)
		assert.Equal(t, 2, callCount, "Should call notification function for both owners")
	})

	t.Run("Error - Failed to get workspace users", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().GetWorkspaceUsersWithEmail(ctx, workspaceID).Return(nil, errors.New("database error"))

		notificationFunc := func(owner *domain.UserWorkspaceWithEmail) error {
			t.Fatal("Should not call notification function")
			return nil
		}

		err := service.notifyWorkspaceOwners(ctx, workspaceID, notificationFunc)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "database error")
	})

	t.Run("Error - Notification function fails", func(t *testing.T) {
		workspaceUsers := []*domain.UserWorkspaceWithEmail{
			{
				UserWorkspace: domain.UserWorkspace{
					UserID:      "user-1",
					WorkspaceID: "workspace-123",
					Role:        "owner",
				},
				Email: "owner@example.com",
			},
		}

		mockWorkspaceRepo.EXPECT().GetWorkspaceUsersWithEmail(ctx, workspaceID).Return(workspaceUsers, nil)

		mockLogger.EXPECT().WithFields(gomock.Any()).Return(mockLogger)
		mockLogger.EXPECT().Error("Failed to send notification to workspace owner")

		notificationFunc := func(owner *domain.UserWorkspaceWithEmail) error {
			return errors.New("email sending failed")
		}

		err := service.notifyWorkspaceOwners(ctx, workspaceID, notificationFunc)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "email sending failed")
	})

	t.Run("Warning - No owners found", func(t *testing.T) {
		workspaceUsers := []*domain.UserWorkspaceWithEmail{
			{
				UserWorkspace: domain.UserWorkspace{
					UserID:      "user-1",
					WorkspaceID: "workspace-123",
					Role:        "member",
				},
				Email: "member@example.com",
			},
		}

		mockWorkspaceRepo.EXPECT().GetWorkspaceUsersWithEmail(ctx, workspaceID).Return(workspaceUsers, nil)

		mockLogger.EXPECT().WithFields(gomock.Any()).Return(mockLogger)
		mockLogger.EXPECT().Warn("No workspace owners with email found for notification")

		notificationFunc := func(owner *domain.UserWorkspaceWithEmail) error {
			t.Fatal("Should not call notification function")
			return nil
		}

		err := service.notifyWorkspaceOwners(ctx, workspaceID, notificationFunc)
		assert.NoError(t, err) // No error, just warning
	})

	t.Run("Warning - Mailer not available", func(t *testing.T) {
		// Create service without mailer
		serviceWithoutMailer := &SystemNotificationService{
			workspaceRepo: mockWorkspaceRepo,
			mailer:        nil, // No mailer
			logger:        mockLogger,
		}

		workspaceUsers := []*domain.UserWorkspaceWithEmail{
			{
				UserWorkspace: domain.UserWorkspace{
					UserID:      "user-1",
					WorkspaceID: "workspace-123",
					Role:        "owner",
				},
				Email: "owner@example.com",
			},
		}

		mockWorkspaceRepo.EXPECT().GetWorkspaceUsersWithEmail(ctx, workspaceID).Return(workspaceUsers, nil)

		mockLogger.EXPECT().WithFields(gomock.Any()).Return(mockLogger)
		mockLogger.EXPECT().Warn("Cannot send notification - mailer not available")

		notificationFunc := func(owner *domain.UserWorkspaceWithEmail) error {
			return nil
		}

		err := serviceWithoutMailer.notifyWorkspaceOwners(ctx, workspaceID, notificationFunc)
		assert.NoError(t, err)
	})
}
