package domain

import (
	"context"
	"time"

	"github.com/asaskevich/govalidator"
)

//go:generate mockgen -destination mocks/mock_suppression_service.go -package mocks github.com/Notifuse/notifuse/internal/domain SuppressionService
//go:generate mockgen -destination mocks/mock_suppression_store.go -package mocks github.com/Notifuse/notifuse/internal/domain SuppressionStore

// SuppressionCauses is every cause that blocks an address.
var SuppressionCauses = []SuppressionCause{SuppressionCauseHardBounce, SuppressionCauseComplaint, SuppressionCauseSoftBounce}

// Suppression is what one cause did to an address. A hard bounce stops every email to it, a
// complaint or too many soft bounces the commercial ones only.
type Suppression struct {
	Cause SuppressionCause `json:"cause"`
	// Active tells that the cause still blocks the address.
	Active       bool              `json:"active"`
	SuppressedAt *time.Time        `json:"suppressed_at,omitempty"`
	Origin       SuppressionOrigin `json:"origin,omitempty"`
	// LiftedAt is when it was last lifted, LiftedOrigin what lifted it, and LiftedBy the ID of the user who did.
	LiftedAt     *time.Time            `json:"lifted_at,omitempty"`
	LiftedOrigin SuppressionLiftOrigin `json:"lifted_origin,omitempty"`
	LiftedBy     string                `json:"lifted_by,omitempty"`
}

// SuppressionStore keeps the addresses that emails no longer go to.
type SuppressionStore interface {
	// ListSuppressions returns what blocks an address, or did.
	ListSuppressions(ctx context.Context, workspaceID, address string) ([]Suppression, error)
	// LiftSuppression lets the emails that a cause stopped go to an address again, and reports
	// whether it blocked the address. by is the ID of the user who asked for it.
	LiftSuppression(ctx context.Context, workspaceID, address string, cause SuppressionCause, by string) (bool, error)
}

// SuppressionService reads and lifts what blocks an address.
type SuppressionService interface {
	GetSuppressions(ctx context.Context, request SuppressionsRequest) ([]Suppression, error)
	LiftSuppression(ctx context.Context, request LiftSuppressionRequest) (bool, error)
}

// SuppressionsRequest names the address to read.
type SuppressionsRequest struct {
	WorkspaceID string `json:"workspace_id"`
	Email       string `json:"email"`
}

// Validate normalizes the address and checks the request.
func (r *SuppressionsRequest) Validate() error {
	if r.WorkspaceID == "" {
		return NewValidationError("workspace_id is required")
	}
	r.Email = NormalizeEmail(r.Email)
	if r.Email == "" {
		return NewValidationError("email is required")
	}
	if !govalidator.IsEmail(r.Email) {
		return NewValidationError("invalid email format")
	}
	return nil
}

// LiftSuppressionRequest is the body of suppressions.lift.
type LiftSuppressionRequest struct {
	SuppressionsRequest
	Cause SuppressionCause `json:"cause"`
}

// Validate normalizes the address and checks the request.
func (r *LiftSuppressionRequest) Validate() error {
	if err := r.SuppressionsRequest.Validate(); err != nil {
		return err
	}
	for _, cause := range SuppressionCauses {
		if r.Cause == cause {
			return nil
		}
	}
	return NewValidationError("cause must be one of " + joinValues(SuppressionCauses))
}
