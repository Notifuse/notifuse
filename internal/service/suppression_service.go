package service

import (
	"context"
	"fmt"

	"github.com/Notifuse/notifuse/internal/domain"
)

// SuppressionService reads and lifts what blocks an address. It works on the address, which needs
// not be the one of a contact.
type SuppressionService struct {
	store       domain.SuppressionStore
	authService domain.AuthService
}

var _ domain.SuppressionService = (*SuppressionService)(nil)

func NewSuppressionService(store domain.SuppressionStore, authService domain.AuthService) *SuppressionService {
	return &SuppressionService{store: store, authService: authService}
}

// GetSuppressions returns what blocks an address, or did.
func (s *SuppressionService) GetSuppressions(ctx context.Context, request domain.SuppressionsRequest) ([]domain.Suppression, error) {
	if err := request.Validate(); err != nil {
		return nil, err
	}
	ctx, _, err := s.authorize(ctx, request.WorkspaceID, domain.PermissionTypeRead)
	if err != nil {
		return nil, err
	}
	return s.store.ListSuppressions(ctx, request.WorkspaceID, request.Email)
}

// LiftSuppression lets the emails that a cause stopped go to an address again, and reports whether it
// blocked the address. The lists the contact left stay left.
func (s *SuppressionService) LiftSuppression(ctx context.Context, request domain.LiftSuppressionRequest) (bool, error) {
	if err := request.Validate(); err != nil {
		return false, err
	}
	ctx, user, err := s.authorize(ctx, request.WorkspaceID, domain.PermissionTypeWrite)
	if err != nil {
		return false, err
	}
	lifted, err := s.store.LiftSuppression(ctx, request.WorkspaceID, request.Email, request.Cause, user.ID)
	if err != nil {
		return false, err
	}
	audit := domain.AuditFromContext(ctx)
	audit.SetTarget(domain.AuditTargetContact, request.Email, "")
	audit.AddMetadata("cause", string(request.Cause))
	audit.AddMetadata("lifted", lifted)
	return lifted, nil
}

func (s *SuppressionService) authorize(ctx context.Context, workspaceID string, verb domain.PermissionType) (context.Context, *domain.User, error) {
	ctx, user, userWorkspace, err := s.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
	if err != nil {
		return ctx, nil, fmt.Errorf("failed to authenticate user: %w", err)
	}
	if !userWorkspace.HasPermission(domain.PermissionResourceContacts, verb) {
		return ctx, nil, domain.NewPermissionError(domain.PermissionResourceContacts, verb,
			fmt.Sprintf("Insufficient permissions: %s access to contacts required", verb))
	}
	return ctx, user, nil
}
