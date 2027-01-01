package service

import (
	"context"
	"fmt"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service/sending"
)

// SendingStatusService tells how the email integrations of a workspace do.
type SendingStatusService struct {
	store         domain.SendingStatusStore
	workspaceRepo domain.WorkspaceRepository
	authService   domain.AuthService
}

var _ domain.SendingStatusService = (*SendingStatusService)(nil)

func NewSendingStatusService(store domain.SendingStatusStore, workspaceRepo domain.WorkspaceRepository, authService domain.AuthService) *SendingStatusService {
	return &SendingStatusService{store: store, workspaceRepo: workspaceRepo, authService: authService}
}

// GetSendingStatus is for who manages the integrations, and for who follows a broadcast that they stop.
func (s *SendingStatusService) GetSendingStatus(ctx context.Context, workspaceID string) (domain.SendingStatus, error) {
	if workspaceID == "" {
		return domain.SendingStatus{}, domain.NewValidationError("workspace_id is required")
	}
	ctx, _, userWorkspace, err := s.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
	if err != nil {
		return domain.SendingStatus{}, fmt.Errorf("failed to authenticate user: %w", err)
	}
	if !userWorkspace.HasPermission(domain.PermissionResourceWorkspace, domain.PermissionTypeRead) &&
		!userWorkspace.HasPermission(domain.PermissionResourceBroadcasts, domain.PermissionTypeRead) {
		return domain.SendingStatus{}, domain.NewPermissionError(domain.PermissionResourceWorkspace, domain.PermissionTypeRead,
			"Insufficient permissions: read access to workspace or broadcasts required")
	}
	workspace, err := s.workspaceRepo.GetByID(ctx, workspaceID)
	if err != nil {
		return domain.SendingStatus{}, err
	}
	return sending.ReadStatus(ctx, s.store, workspace)
}
