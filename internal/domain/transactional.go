package domain

import (
	"bytes"
	"context"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/Notifuse/notifuse/pkg/notifuse_mjml"
	"github.com/asaskevich/govalidator"
)

//go:generate mockgen -destination mocks/mock_transactional_notification_service.go -package mocks github.com/Notifuse/notifuse/internal/domain TransactionalNotificationService
//go:generate mockgen -destination mocks/mock_transactional_notification_repository.go -package mocks github.com/Notifuse/notifuse/internal/domain TransactionalNotificationRepository

// TransactionalChannel represents supported notification channels
type TransactionalChannel string

const (
	// TransactionalChannelEmail for email notifications
	TransactionalChannelEmail TransactionalChannel = "email"
	// Add other channels in the future (sms, push, etc.)
)

// ChannelTemplate represents template configuration for a specific channel
type ChannelTemplate struct {
	TemplateID string   `json:"template_id"`
	Settings   MapOfAny `json:"settings,omitempty"`
}

// ChannelTemplates maps channels to their template configurations
type ChannelTemplates map[TransactionalChannel]ChannelTemplate

// Value implements the driver.Valuer interface for database storage
func (ct ChannelTemplates) Value() (driver.Value, error) {
	return json.Marshal(ct)
}

// Scan implements the sql.Scanner interface for database retrieval
func (ct *ChannelTemplates) Scan(value interface{}) error {
	if value == nil {
		return nil
	}

	v, ok := value.([]byte)
	if !ok {
		return fmt.Errorf("type assertion to []byte failed")
	}

	cloned := bytes.Clone(v)
	return json.Unmarshal(cloned, ct)
}

// TransactionalNotification represents a transactional notification configuration
type TransactionalNotification struct {
	ID               string                         `json:"id"` // Unique identifier for the notification, also used for API triggering
	Name             string                         `json:"name"`
	Description      string                         `json:"description"`
	Channels         ChannelTemplates               `json:"channels"`
	TrackingSettings notifuse_mjml.TrackingSettings `json:"tracking_settings"`
	Metadata         MapOfAny                       `json:"metadata,omitempty"`
	IntegrationID    *string                        `json:"integration_id,omitempty"` // Set if notification is managed by an integration (e.g., Supabase)
	// ValidityDuration is how long its emails can wait before they expire, in seconds. 0 leaves
	// the engine its own duration.
	ValidityDuration int `json:"validity_duration,omitempty"`

	// System timestamps
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
	DeletedAt *time.Time `json:"deleted_at,omitempty"`
}

// TransactionalNotificationRepository defines methods for transactional notification persistence
type TransactionalNotificationRepository interface {
	// Create adds a new transactional notification
	Create(ctx context.Context, workspace string, notification *TransactionalNotification) error

	// Update updates an existing transactional notification
	Update(ctx context.Context, workspace string, notification *TransactionalNotification) error

	// Get retrieves a transactional notification by ID
	Get(ctx context.Context, workspace, id string) (*TransactionalNotification, error)

	// List retrieves all transactional notifications with optional filtering
	List(ctx context.Context, workspace string, filter map[string]interface{}, limit, offset int) ([]*TransactionalNotification, int, error)

	// Delete soft-deletes a transactional notification
	Delete(ctx context.Context, workspace, id string) error
}

// TransactionalNotificationCreateParams contains the parameters for creating a new transactional notification
type TransactionalNotificationCreateParams struct {
	ID               string                         `json:"id" validate:"required"` // Unique identifier for API triggering
	Name             string                         `json:"name" validate:"required"`
	Description      string                         `json:"description"`
	Channels         ChannelTemplates               `json:"channels" validate:"required,min=1"`
	TrackingSettings notifuse_mjml.TrackingSettings `json:"tracking_settings"`
	Metadata         MapOfAny                       `json:"metadata,omitempty"`
	ValidityDuration int                            `json:"validity_duration,omitempty"`
}

// TransactionalNotificationUpdateParams contains the parameters for updating an existing transactional notification
type TransactionalNotificationUpdateParams struct {
	Name string `json:"name,omitempty"`
	// Description is a pointer so an absent key (nil: unchanged) differs from an explicit ""
	// (clears it). As a plain string, a console clearing the field sent "" and the service kept
	// the old text while answering 200. A null counts as absent.
	Description      *string                        `json:"description,omitempty"`
	Channels         ChannelTemplates               `json:"channels,omitempty"`
	TrackingSettings notifuse_mjml.TrackingSettings `json:"tracking_settings,omitempty"`
	Metadata         MapOfAny                       `json:"metadata,omitempty"`
	// ValidityDuration is a pointer so that an absent key, or a null, leaves it as it is, and 0 goes
	// back to the duration of the engine.
	ValidityDuration *int `json:"validity_duration,omitempty"`

	trackingSettingsOmitted bool
}

// MinSendValidity and MaxSendValidity bound how long an email can be configured to wait before it
// expires.
const (
	MinSendValidity = 2 * time.Minute
	MaxSendValidity = 6 * 24 * time.Hour
)

// validateValidityDuration refuses a duration, in seconds, that the engine would not follow.
func validateValidityDuration(field string, seconds int) error {
	if shortest, longest := int(MinSendValidity.Seconds()), int(MaxSendValidity.Seconds()); seconds != 0 && (seconds < shortest || seconds > longest) {
		return NewValidationError(fmt.Sprintf("%s must be between %d and %d seconds, or 0 for the default duration", field, shortest, longest))
	}
	return nil
}

// UnmarshalJSON decodes update parameters and records whether the body named
// tracking_settings.
//
// Every other field here is a string, a map or a slice, so a body that left it out is
// still visible in the decoded value. TrackingSettings is a struct of plain fields whose
// zero value is itself an instruction — tracking off, no UTMs — so the decode is the last
// place that can tell an absent block from one the caller deliberately emptied. Reading
// the zero as "absent" turns switching tracking off into a no-op that still answers 200,
// and these notifications carry password resets and magic links whose links keep going
// out carrying the campaign the caller was trying to strip.
//
// A null counts as omitted: there are no tracking settings a null could have meant, so it
// can only be a serializer writing out an absent optional. Emptying them stays expressible
// as {}.
func (p *TransactionalNotificationUpdateParams) UnmarshalJSON(data []byte) error {
	type wire TransactionalNotificationUpdateParams // sheds this method, so the decode does not recurse
	var decoded wire
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}

	var keys map[string]json.RawMessage
	if err := json.Unmarshal(data, &keys); err != nil {
		return err
	}

	*p = TransactionalNotificationUpdateParams(decoded)
	p.trackingSettingsOmitted = jsonKeyOmitted(keys, "tracking_settings")
	return nil
}

// TrackingSettingsSpecified reports whether these parameters carry an opinion about
// tracking_settings. It is false only for parameters decoded from a body that never named
// the key; parameters assembled in Go mean exactly what their fields say.
func (p TransactionalNotificationUpdateParams) TrackingSettingsSpecified() bool {
	return !p.trackingSettingsOmitted
}

// TransactionalNotificationSendParams contains the parameters for sending a transactional notification
type TransactionalNotificationSendParams struct {
	ID           string                 `json:"id" validate:"required"`      // ID of the notification to send
	ExternalID   *string                `json:"external_id,omitempty"`       // External ID for idempotency checks
	Contact      *Contact               `json:"contact" validate:"required"` // Contact to send the notification to
	Channels     []TransactionalChannel `json:"channels,omitempty"`          // Channels to send through; empty means all configured channels, but the API (SendTransactionalRequest.Validate) requires at least one
	Data         MapOfAny               `json:"data,omitempty"`              // Data to populate the template with
	Metadata     MapOfAny               `json:"metadata,omitempty"`          // Additional metadata for tracking
	EmailOptions EmailOptions           `json:"email_options,omitempty"`     // Email options for the notification
	// Source is what asks for the send, the API when empty. A request cannot set it: the emails
	// of an authentication hook have rules of their own.
	Source SendSource `json:"-"`
}

// TestTemplateRequest represents a request to test a template
type TestTemplateRequest struct {
	WorkspaceID    string       `json:"workspace_id"`
	TemplateID     string       `json:"template_id"`
	IntegrationID  string       `json:"integration_id"`
	SenderID       string       `json:"sender_id"`
	RecipientEmail string       `json:"recipient_email"`
	Language       string       `json:"language,omitempty"`
	EmailOptions   EmailOptions `json:"email_options,omitempty"`
	// ListID sends the test for a mailing list: it carries that list's unsubscribe links
	// and the List-Unsubscribe header, as a real send does, and they act on the list.
	ListID string `json:"list_id,omitempty"`
	// OmitListUnsubscribeHeader keeps the list's links but leaves out the header, as a
	// broadcast that also goes to the list's unsubscribed contacts does. No effect
	// without ListID.
	OmitListUnsubscribeHeader bool `json:"omit_list_unsubscribe_header,omitempty"`
}

func (r *TestTemplateRequest) Validate() error {
	if r.WorkspaceID == "" {
		return fmt.Errorf("workspace_id is required")
	}
	if r.TemplateID == "" {
		return fmt.Errorf("template_id is required")
	}
	if r.IntegrationID == "" {
		return fmt.Errorf("integration_id is required")
	}
	if r.SenderID == "" {
		return fmt.Errorf("sender_id is required")
	}
	if r.RecipientEmail == "" {
		return fmt.Errorf("recipient_email is required")
	}
	if !govalidator.IsEmail(r.RecipientEmail) {
		return fmt.Errorf("invalid recipient_email format")
	}
	if r.ListID != "" {
		if len(r.ListID) > 32 {
			return fmt.Errorf("invalid list_id: length must be between 1 and 32")
		}
		if !govalidator.IsAlphanumeric(r.ListID) {
			return fmt.Errorf("invalid list_id: must be alphanumeric")
		}
	}

	// Validate CC and BCC email addresses if provided
	if r.EmailOptions.CC != nil {
		for _, email := range r.EmailOptions.CC {
			if !govalidator.IsEmail(email) {
				return fmt.Errorf("invalid CC email format: %s", email)
			}
		}
	}

	if r.EmailOptions.BCC != nil {
		for _, email := range r.EmailOptions.BCC {
			if !govalidator.IsEmail(email) {
				return fmt.Errorf("invalid BCC email format: %s", email)
			}
		}
	}

	// Validate ReplyTo if provided
	if r.EmailOptions.ReplyTo != "" && !govalidator.IsEmail(r.EmailOptions.ReplyTo) {
		return fmt.Errorf("invalid reply_to email format: %s", r.EmailOptions.ReplyTo)
	}

	return nil
}

// TestTemplateResponse represents the response from testing a template
type TestTemplateResponse struct {
	Success bool   `json:"success"`
	Error   string `json:"error,omitempty"`
}

// TransactionalNotificationService defines the interface for transactional notification operations
type TransactionalNotificationService interface {
	// CreateNotification creates a new transactional notification
	CreateNotification(ctx context.Context, workspaceID string, params TransactionalNotificationCreateParams) (*TransactionalNotification, error)

	// UpdateNotification updates an existing transactional notification
	UpdateNotification(ctx context.Context, workspaceID, id string, params TransactionalNotificationUpdateParams) (*TransactionalNotification, error)

	// GetNotification retrieves a transactional notification by ID
	GetNotification(ctx context.Context, workspaceID, id string) (*TransactionalNotification, error)

	// ListNotifications retrieves all transactional notifications with optional filtering
	ListNotifications(ctx context.Context, workspaceID string, filter map[string]interface{}, limit, offset int) ([]*TransactionalNotification, int, error)

	// DeleteNotification soft-deletes a transactional notification
	DeleteNotification(ctx context.Context, workspaceID, id string) error

	// SendNotification sends a transactional notification to a contact
	SendNotification(ctx context.Context, workspaceID string, params TransactionalNotificationSendParams) (string, error)

	// SendNotificationWithResult sends as SendNotification does, and also says whether the
	// send's external_id was already used, in which case nothing was sent.
	SendNotificationWithResult(ctx context.Context, workspaceID string, params TransactionalNotificationSendParams) (TransactionalSendResult, error)

	// TestTemplate sends a test email. With listID it is sent for that mailing list,
	// with the list's List-Unsubscribe header unless omitListUnsubscribeHeader is set.
	TestTemplate(ctx context.Context, workspaceID string, templateID string, integrationID string, senderID string, recipientEmail string, language string, listID string, omitListUnsubscribeHeader bool, options EmailOptions) error
}

// TransactionalSendResult is the outcome of a transactional send.
type TransactionalSendResult struct {
	// MessageID is the ID of the message sent, or of the message that already holds the
	// send's external_id.
	MessageID string
	// Deduplicated is true when a message already held the send's external_id: this send
	// sent nothing and MessageID is that message.
	Deduplicated bool
	// PossibleDuplicate is true when an earlier email of the same external_id is recorded as not
	// sent, but may have reached its recipient.
	PossibleDuplicate bool
	// Status is where the message is: pending for a new one. It is empty for a message that a
	// version before 47.0 sent, which did not say.
	Status MessageStatus
}

// Request and response types for transactional notifications

// ListTransactionalRequest represents a request to list transactional notifications
type ListTransactionalRequest struct {
	WorkspaceID string                 `json:"workspace_id"`
	Search      string                 `json:"search,omitempty"`
	Limit       int                    `json:"limit,omitempty"`
	Offset      int                    `json:"offset,omitempty"`
	Filter      map[string]interface{} `json:"filter,omitempty"`
}

// FromURLParams populates the request from URL query parameters
func (req *ListTransactionalRequest) FromURLParams(values map[string][]string) error {
	req.WorkspaceID = getFirstValue(values, "workspace_id")
	if req.WorkspaceID == "" {
		return NewValidationError("workspace_id is required")
	}

	req.Search = getFirstValue(values, "search")

	if limitStr := getFirstValue(values, "limit"); limitStr != "" {
		if limit, err := strconv.Atoi(limitStr); err == nil {
			req.Limit = limit
		}
	}

	if offsetStr := getFirstValue(values, "offset"); offsetStr != "" {
		if offset, err := strconv.Atoi(offsetStr); err == nil {
			req.Offset = offset
		}
	}

	// Convert search to filter if provided
	if req.Filter == nil {
		req.Filter = make(map[string]interface{})
	}
	if req.Search != "" {
		req.Filter["search"] = req.Search
	}

	return nil
}

// GetTransactionalRequest represents a request to get a transactional notification
type GetTransactionalRequest struct {
	WorkspaceID string `json:"workspace_id"`
	ID          string `json:"id"`
}

// FromURLParams populates the request from URL query parameters
func (req *GetTransactionalRequest) FromURLParams(values map[string][]string) error {
	req.WorkspaceID = getFirstValue(values, "workspace_id")
	if req.WorkspaceID == "" {
		return NewValidationError("workspace_id is required")
	}

	req.ID = getFirstValue(values, "id")
	if req.ID == "" {
		return NewValidationError("id is required")
	}

	return nil
}

// CreateTransactionalRequest represents a request to create a transactional notification
type CreateTransactionalRequest struct {
	WorkspaceID  string                                `json:"workspace_id"`
	Notification TransactionalNotificationCreateParams `json:"notification"`
}

// Validate validates the create request
func (req *CreateTransactionalRequest) Validate() error {
	if req.WorkspaceID == "" {
		return NewValidationError("workspace_id is required")
	}

	if req.Notification.ID == "" {
		return NewValidationError("notification.id is required")
	}
	// The id and name columns are VARCHAR(32) and VARCHAR(255), which count characters.
	if utf8.RuneCountInString(req.Notification.ID) > 32 {
		return NewValidationError("notification.id length must be between 1 and 32")
	}

	if req.Notification.Name == "" {
		return NewValidationError("notification.name is required")
	}
	if utf8.RuneCountInString(req.Notification.Name) > 255 {
		return NewValidationError("notification.name length must be between 1 and 255")
	}

	if len(req.Notification.Channels) == 0 {
		return NewValidationError("notification must have at least one channel")
	}

	if err := validateValidityDuration("notification.validity_duration", req.Notification.ValidityDuration); err != nil {
		return err
	}

	if err := notifuse_mjml.ValidateTrackingMode(req.Notification.TrackingSettings.TrackingMode); err != nil {
		return NewValidationError(err.Error())
	}

	return nil
}

// UpdateTransactionalRequest represents a request to update a transactional notification
type UpdateTransactionalRequest struct {
	WorkspaceID string                                `json:"workspace_id"`
	ID          string                                `json:"id"`
	Updates     TransactionalNotificationUpdateParams `json:"updates"`
}

// UnmarshalJSON decodes an update request and carries the absence of the updates block
// down into the block itself.
//
// Without this, a body that never sent updates would leave the zero
// TransactionalNotificationUpdateParams behind — and a zero one assembled in Go means
// "these are the settings I want", so an updates-less body would read as an instruction
// to strip the notification's tracking settings.
func (req *UpdateTransactionalRequest) UnmarshalJSON(data []byte) error {
	type wire UpdateTransactionalRequest // sheds this method, so the decode does not recurse
	var decoded wire
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}

	var keys map[string]json.RawMessage
	if err := json.Unmarshal(data, &keys); err != nil {
		return err
	}

	*req = UpdateTransactionalRequest(decoded)
	if jsonKeyOmitted(keys, "updates") {
		req.Updates.trackingSettingsOmitted = true
	}
	return nil
}

// Validate validates the update request
func (req *UpdateTransactionalRequest) Validate() error {
	if req.WorkspaceID == "" {
		return NewValidationError("workspace_id is required")
	}

	if req.ID == "" {
		return NewValidationError("id is required")
	}

	// An empty name leaves the name as it is.
	if utf8.RuneCountInString(req.Updates.Name) > 255 {
		return NewValidationError("updates.name length must be between 1 and 255")
	}

	if req.Updates.ValidityDuration != nil {
		if err := validateValidityDuration("updates.validity_duration", *req.Updates.ValidityDuration); err != nil {
			return err
		}
	}

	if err := notifuse_mjml.ValidateTrackingMode(req.Updates.TrackingSettings.TrackingMode); err != nil {
		return NewValidationError(err.Error())
	}

	// At least one field must be updated. Tracking settings count on presence rather
	// than on content: a body that sends them emptied is asking for a change, and
	// rejecting it as an empty update is the same blind spot as ignoring it.
	if req.Updates.Name == "" &&
		req.Updates.Description == nil &&
		req.Updates.Channels == nil &&
		req.Updates.Metadata == nil &&
		req.Updates.ValidityDuration == nil &&
		!req.Updates.TrackingSettingsSpecified() {
		return NewValidationError("at least one field must be updated")
	}

	return nil
}

// DeleteTransactionalRequest represents a request to delete a transactional notification
type DeleteTransactionalRequest struct {
	WorkspaceID string `json:"workspace_id"`
	ID          string `json:"id"`
}

// Validate validates the delete request
func (req *DeleteTransactionalRequest) Validate() error {
	if req.WorkspaceID == "" {
		return NewValidationError("workspace_id is required")
	}

	if req.ID == "" {
		return NewValidationError("id is required")
	}

	return nil
}

// SendTransactionalRequest represents a request to send a transactional notification
type SendTransactionalRequest struct {
	WorkspaceID  string                              `json:"workspace_id"`
	Notification TransactionalNotificationSendParams `json:"notification"`
}

// Validate validates the send request
func (req *SendTransactionalRequest) Validate() error {
	if req.WorkspaceID == "" {
		return NewValidationError("workspace_id is required")
	}

	if req.Notification.ID == "" {
		return NewValidationError("notification.id is required")
	}

	if req.Notification.Contact == nil {
		return NewValidationError("notification.contact is required")
	}

	// See SubscribeToListsRequest.Validate: an id that is not a UUID is judged with the rights.
	if req.Notification.Contact.ValidateBeforeRights() != nil {
		return NewValidationError("notification.contact is invalid")
	}

	if len(req.Notification.Channels) == 0 {
		return NewValidationError("notification must have at least one channel")
	}

	// validate optional cc and bcc
	for _, cc := range req.Notification.EmailOptions.CC {
		if !govalidator.IsEmail(cc) {
			return NewValidationError(fmt.Sprintf("cc '%s' must be a valid email address", cc))
		}
	}

	for _, bcc := range req.Notification.EmailOptions.BCC {
		if !govalidator.IsEmail(bcc) {
			return NewValidationError(fmt.Sprintf("bcc '%s' must be a valid email address", bcc))
		}
	}

	// validate reply_to if provided
	if req.Notification.EmailOptions.ReplyTo != "" && !govalidator.IsEmail(req.Notification.EmailOptions.ReplyTo) {
		return NewValidationError(fmt.Sprintf("replyTo '%s' must be a valid email address", req.Notification.EmailOptions.ReplyTo))
	}

	// validate subject override length if provided
	if req.Notification.EmailOptions.Subject != nil && len(*req.Notification.EmailOptions.Subject) > 255 {
		return NewValidationError("subject length must not exceed 255 characters")
	}

	// validate subject_preview override length if provided
	if req.Notification.EmailOptions.SubjectPreview != nil && len(*req.Notification.EmailOptions.SubjectPreview) > 255 {
		return NewValidationError("subject_preview length must not exceed 255 characters")
	}

	// validate attachments if provided
	if len(req.Notification.EmailOptions.Attachments) > 0 {
		if err := ValidateAttachments(req.Notification.EmailOptions.Attachments); err != nil {
			return NewValidationError(fmt.Sprintf("invalid attachments: %v", err))
		}
	}

	return nil
}

// Helper function to get the first value from a map of string slices
func getFirstValue(values map[string][]string, key string) string {
	if vals, ok := values[key]; ok && len(vals) > 0 {
		return vals[0]
	}
	return ""
}
