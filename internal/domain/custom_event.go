package domain

import (
	"context"
	"fmt"
	"regexp"
	"time"
)

//go:generate mockgen -destination mocks/mock_custom_event_service.go -package mocks github.com/Notifuse/notifuse/internal/domain CustomEventService
//go:generate mockgen -destination mocks/mock_custom_event_repository.go -package mocks github.com/Notifuse/notifuse/internal/domain CustomEventRepository

// Goal type constants
const (
	GoalTypePurchase     = "purchase"     // Transaction with revenue (goal_value REQUIRED)
	GoalTypeSubscription = "subscription" // Recurring revenue started (goal_value REQUIRED)
	GoalTypeLead         = "lead"         // Form/inquiry submission (goal_value optional)
	GoalTypeSignup       = "signup"       // Registration/account creation (goal_value optional)
	GoalTypeBooking      = "booking"      // Appointment/demo scheduled (goal_value optional)
	GoalTypeTrial        = "trial"        // Trial started (goal_value optional)
	GoalTypeOther        = "other"        // Custom goal (goal_value optional)
)

// ValidGoalTypes is the list of all valid goal types
var ValidGoalTypes = []string{
	GoalTypePurchase,
	GoalTypeSubscription,
	GoalTypeLead,
	GoalTypeSignup,
	GoalTypeBooking,
	GoalTypeTrial,
	GoalTypeOther,
}

// GoalTypesRequiringValue is the list of goal types that require goal_value
var GoalTypesRequiringValue = []string{
	GoalTypePurchase,
	GoalTypeSubscription,
}

// CustomEvent represents the current state of an external resource
// Note: ExternalID is the primary key and represents the unique identifier
// from the external system (e.g., "shopify_order_12345", "stripe_pi_abc123")
//
// An event belongs to a contact. A write designates it by ContactID or by Email (the contact
// that holds the address); a read gives both, the email being the one the contact holds now.
type CustomEvent struct {
	ExternalID    string                 `json:"external_id"` // Primary key: external system's unique ID
	ContactID     string                 `json:"contact_id,omitempty"`
	Email         string                 `json:"email"`
	EventName     string                 `json:"event_name"`               // Generic: "shopify.order", "stripe.payment"
	Properties    map[string]interface{} `json:"properties"`               // Current state of the resource
	OccurredAt    time.Time              `json:"occurred_at"`              // When this version was created
	Source        string                 `json:"source"`                   // "api", "integration", "import"
	IntegrationID *string                `json:"integration_id,omitempty"` // Optional integration ID

	// Goal tracking fields
	GoalName  *string  `json:"goal_name,omitempty"`  // Optional goal name for categorization
	GoalType  *string  `json:"goal_type,omitempty"`  // purchase, subscription, lead, signup, booking, trial, other
	GoalValue *float64 `json:"goal_value,omitempty"` // Monetary value (required for purchase/subscription, can be negative for refunds)

	// Soft delete
	DeletedAt *time.Time `json:"deleted_at,omitempty"` // Soft delete timestamp

	// Timestamps
	CreatedAt time.Time `json:"created_at"` // When first inserted
	UpdatedAt time.Time `json:"updated_at"` // When last updated
}

// Validate validates the custom event
func (e *CustomEvent) Validate() error {
	if e.ExternalID == "" {
		return fmt.Errorf("external_id is required")
	}
	if len(e.ExternalID) > 255 {
		return fmt.Errorf("external_id must be 255 characters or less")
	}
	if err := validateContactIDOrEmail(&e.ContactID, e.Email); err != nil {
		return err
	}
	if e.EventName == "" {
		return fmt.Errorf("event_name is required")
	}
	if len(e.EventName) > 100 {
		return fmt.Errorf("event_name must be 100 characters or less")
	}
	// Validate event name format
	if !isValidEventName(e.EventName) {
		return fmt.Errorf("event_name must contain only lowercase letters, numbers, underscores, dots, and slashes")
	}
	if e.OccurredAt.IsZero() {
		return fmt.Errorf("occurred_at is required")
	}

	// Properties is deliberately left alone when nil. The upsert keys on
	// (event_name, external_id) and rewrites the stored row, so nil has to keep
	// meaning "this write says nothing about properties" all the way down to the
	// SQL; an empty map here would be indistinguishable from an explicit clear and
	// would empty the resource's whole recorded state.

	// Validate goal fields
	if e.GoalType != nil {
		// Validate goal_type is in allowed list
		valid := false
		for _, t := range ValidGoalTypes {
			if *e.GoalType == t {
				valid = true
				break
			}
		}
		if !valid {
			return fmt.Errorf("goal_type must be one of: %v", ValidGoalTypes)
		}

		// Require goal_value for purchase and subscription
		requiresValue := false
		for _, t := range GoalTypesRequiringValue {
			if *e.GoalType == t {
				requiresValue = true
				break
			}
		}

		if requiresValue && e.GoalValue == nil {
			return fmt.Errorf("goal_value is required for goal_type '%s'", *e.GoalType)
		}
	}

	// Validate goal_name length if provided
	if e.GoalName != nil && len(*e.GoalName) > 100 {
		return fmt.Errorf("goal_name must be 100 characters or less")
	}

	// Note: Negative goal_value is allowed for refunds/chargebacks

	return nil
}

// Contact is the contact the event designates.
func (e *CustomEvent) Contact() ContactDesignation {
	return ContactDesignation{ContactID: e.ContactID, Email: e.Email}
}

// IsDeleted returns true if the event has been soft-deleted
func (e *CustomEvent) IsDeleted() bool {
	return e.DeletedAt != nil
}

// UpsertCustomEventRequest represents the API request to create or update a custom event
// Soft-delete by setting deleted_at, restore by setting deleted_at to null
//
// The upsert is a patch, not a replacement: a field the body leaves out keeps the
// value already stored. properties is the one that needs care, because its "absent"
// and its "explicitly emptied" both arrive as a map — nil for the first, empty for
// the second — and only the nil must be allowed to reach the repository untouched.
type UpsertCustomEventRequest struct {
	WorkspaceID   string                 `json:"workspace_id"`
	ContactID     string                 `json:"contact_id,omitempty"` // The contact, by its id
	Email         string                 `json:"email"`                // or by the email it holds
	EventName     string                 `json:"event_name"`
	ExternalID    string                 `json:"external_id"` // Required: unique external resource ID
	Properties    map[string]interface{} `json:"properties"`
	OccurredAt    *time.Time             `json:"occurred_at,omitempty"`    // Optional, defaults to now
	IntegrationID *string                `json:"integration_id,omitempty"` // Optional integration ID

	// Goal tracking fields
	GoalName  *string  `json:"goal_name,omitempty"`  // Optional goal name
	GoalType  *string  `json:"goal_type,omitempty"`  // purchase, subscription, lead, signup, booking, trial, other
	GoalValue *float64 `json:"goal_value,omitempty"` // Required for purchase/subscription, can be negative for refunds

	// Soft delete - set to a timestamp to delete, null to restore
	DeletedAt *time.Time `json:"deleted_at,omitempty"`
}

func (r *UpsertCustomEventRequest) Validate() error {
	if r.WorkspaceID == "" {
		return fmt.Errorf("workspace_id is required")
	}
	if err := validateContactIDOrEmail(&r.ContactID, r.Email); err != nil {
		return err
	}
	if r.EventName == "" {
		return fmt.Errorf("event_name is required")
	}
	if r.ExternalID == "" {
		return fmt.Errorf("external_id is required")
	}
	if len(r.ExternalID) > 255 {
		return fmt.Errorf("external_id must be 255 characters or less")
	}

	// A body that omitted properties leaves the map nil, and it stays nil: see
	// CustomEvent.Validate. Send an empty object to actually empty them.

	// Validate goal fields
	if r.GoalType != nil {
		// Validate goal_type is in allowed list
		valid := false
		for _, t := range ValidGoalTypes {
			if *r.GoalType == t {
				valid = true
				break
			}
		}
		if !valid {
			return fmt.Errorf("goal_type must be one of: %v", ValidGoalTypes)
		}

		// Require goal_value for purchase and subscription
		requiresValue := false
		for _, t := range GoalTypesRequiringValue {
			if *r.GoalType == t {
				requiresValue = true
				break
			}
		}

		if requiresValue && r.GoalValue == nil {
			return fmt.Errorf("goal_value is required for goal_type '%s'", *r.GoalType)
		}
	}

	// Validate goal_name length if provided
	if r.GoalName != nil && len(*r.GoalName) > 100 {
		return fmt.Errorf("goal_name must be 100 characters or less")
	}

	return nil
}

// ImportCustomEventsRequest for bulk import
type ImportCustomEventsRequest struct {
	WorkspaceID string         `json:"workspace_id"`
	Events      []*CustomEvent `json:"events"`
}

func (r *ImportCustomEventsRequest) Validate() error {
	if r.WorkspaceID == "" {
		return fmt.Errorf("workspace_id is required")
	}
	if len(r.Events) == 0 {
		return fmt.Errorf("events array cannot be empty")
	}
	if len(r.Events) > 50 {
		return fmt.Errorf("cannot import more than 50 events at once")
	}
	return nil
}

// ListCustomEventsRequest represents query parameters for listing custom events
type ListCustomEventsRequest struct {
	WorkspaceID string
	ContactID   string  // The contact, by its id
	Email       string  // or by the email it holds
	EventName   *string // Optional filter by event name
	Limit       int
	Offset      int
}

func (r *ListCustomEventsRequest) Validate() error {
	if r.WorkspaceID == "" {
		return fmt.Errorf("workspace_id is required")
	}
	if r.ContactID == "" && r.Email == "" && r.EventName == nil {
		return fmt.Errorf("either contact_id, email or event_name is required")
	}
	if r.ContactID != "" {
		if err := validateContactIDOrEmail(&r.ContactID, r.Email); err != nil {
			return err
		}
	}
	if r.Limit <= 0 {
		r.Limit = 50 // Default
	}
	if r.Limit > 100 {
		r.Limit = 100 // Max
	}
	if r.Offset < 0 {
		r.Offset = 0
	}
	return nil
}

// CustomEventRepository defines persistence methods
type CustomEventRepository interface {
	// Upsert writes the event for the contact it designates: its ContactID, else the contact
	// that already has the event, else the contact that holds its Email. It returns
	// ErrContactNotFound, and writes nothing, when there is none: an event never outlives its
	// contact.
	Upsert(ctx context.Context, workspaceID string, event *CustomEvent) error
	// BatchUpsert writes each event as Upsert does, in one transaction, and skips the events
	// whose contact does not exist.
	BatchUpsert(ctx context.Context, workspaceID string, events []*CustomEvent) error
	// BatchInsertNew writes only events that do not already exist, leaving any
	// existing row completely untouched. Required for immutable event sources:
	// the timeline trigger fires on UPDATE as well as INSERT and does no
	// diffing, so re-upserting an unchanged event would append a duplicate
	// timeline entry (and, through an automation trigger body installed before
	// 44.0, re-enrol the contact in any matching automation).
	BatchInsertNew(ctx context.Context, workspaceID string, events []*CustomEvent) error
	GetByID(ctx context.Context, workspaceID, eventName, externalID string) (*CustomEvent, error)
	// HasContact reports whether the event is stored, hidden by a deletion or not, on a contact
	// that exists.
	HasContact(ctx context.Context, workspaceID, eventName, externalID string) (bool, error)
	// ListByContact lists the events of a contact, designated by its id or by the email it holds.
	ListByContact(ctx context.Context, workspaceID, contact string, limit int, offset int) ([]*CustomEvent, error)
	ListByEventName(ctx context.Context, workspaceID, eventName string, limit int, offset int) ([]*CustomEvent, error)
	// DeleteForEmail deletes the events of a contact, designated by its id or by the email it holds.
	DeleteForEmail(ctx context.Context, workspaceID, contact string) error
}

// CustomEventService defines business logic
type CustomEventService interface {
	UpsertEvent(ctx context.Context, req *UpsertCustomEventRequest) (*CustomEvent, error)
	ImportEvents(ctx context.Context, req *ImportCustomEventsRequest) ([]string, error)
	GetEvent(ctx context.Context, workspaceID, eventName, externalID string) (*CustomEvent, error)
	ListEvents(ctx context.Context, req *ListCustomEventsRequest) ([]*CustomEvent, error)
}

// Helper function to validate event name format
func isValidEventName(name string) bool {
	// Event names can use various formats:
	// - Webhook topics: "orders/fulfilled", "customers/create"
	// - Dotted: "payment.succeeded", "subscription.created"
	// - Underscores: "trial_started", "feature_activated"
	// Allow lowercase letters, numbers, underscores, dots, and slashes
	pattern := regexp.MustCompile(`^[a-z0-9_./-]+$`)
	return pattern.MatchString(name)
}
