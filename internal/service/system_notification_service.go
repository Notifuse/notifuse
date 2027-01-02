package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/pkg/logger"
	"github.com/Notifuse/notifuse/pkg/mailer"
)

// SystemNotificationService handles system-wide notifications and alerts
type SystemNotificationService struct {
	workspaceRepo domain.WorkspaceRepository
	mailer        mailer.Mailer
	logger        logger.Logger
}

// NewSystemNotificationService creates a new system notification service
func NewSystemNotificationService(
	workspaceRepo domain.WorkspaceRepository,
	mailerInstance mailer.Mailer,
	logger logger.Logger,
) *SystemNotificationService {
	return &SystemNotificationService{
		workspaceRepo: workspaceRepo,
		mailer:        mailerInstance,
		logger:        logger,
	}
}

// ChainDown tells the owners of a workspace that no integration can send the emails of a role.
// One owner told is enough: it fails when none could be, and the caller tries again.
func (s *SystemNotificationService) ChainDown(ctx context.Context, workspaceID string, role domain.SendRole) error {
	workspace, err := s.workspaceRepo.GetByID(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to get workspace: %w", err)
	}
	told := false
	err = s.notifyWorkspaceOwners(ctx, workspaceID, func(owner *domain.UserWorkspaceWithEmail) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := s.mailer.SendChainDown(owner.Email, workspace.Name, role == domain.SendRoleMarketing, owner.Language); err != nil {
			return err
		}
		told = true
		return nil
	})
	if told {
		return nil
	}
	if err == nil {
		err = errors.New("the workspace has no owner to write to")
	}
	return err
}

// notifyWorkspaceOwners is a helper function that sends notifications to all workspace owners
func (s *SystemNotificationService) notifyWorkspaceOwners(ctx context.Context, workspaceID string, notificationFunc func(*domain.UserWorkspaceWithEmail) error) error {
	// Get workspace owners with email
	workspaceUsers, err := s.workspaceRepo.GetWorkspaceUsersWithEmail(ctx, workspaceID)
	if err != nil {
		return err
	}

	// Find workspace owners and send notifications
	ownerCount := 0
	var lastError error

	for _, user := range workspaceUsers {
		if user.Role == "owner" && user.Email != "" {
			ownerCount++

			// Send notification using the provided function
			if s.mailer != nil {
				emailErr := notificationFunc(user)
				if emailErr != nil {
					s.logger.WithFields(map[string]interface{}{
						"workspace_id": workspaceID,
						"owner_email":  user.Email,
						"error":        emailErr.Error(),
					}).Error("Failed to send notification to workspace owner")
					lastError = emailErr
				} else {
					s.logger.WithFields(map[string]interface{}{
						"workspace_id": workspaceID,
						"owner_email":  user.Email,
					}).Info("Notification sent successfully to workspace owner")
				}
			} else {
				s.logger.WithFields(map[string]interface{}{
					"workspace_id": workspaceID,
				}).Warn("Cannot send notification - mailer not available")
			}
		}
	}

	if ownerCount == 0 {
		s.logger.WithFields(map[string]interface{}{
			"workspace_id": workspaceID,
		}).Warn("No workspace owners with email found for notification")
	}

	return lastError
}
