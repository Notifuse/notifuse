package domain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/asaskevich/govalidator"
)

// Permanent (client/config) errors for inbound reply processing. The HTTP handler maps
// these to 4xx so the provider stops retrying, instead of 5xx (which triggers retries).
var (
	// ErrInboundIntegrationNotFound is also the email provider webhook's error for an
	// integration ID the workspace does not have.
	ErrInboundIntegrationNotFound = errors.New("inbound: integration not found")
	// ErrWebhookProviderUnsupported: the email provider webhook names an integration whose
	// kind sends no delivery events.
	ErrWebhookProviderUnsupported = errors.New("webhook: the integration is not an email provider that sends events")
	// ErrWebhookPayloadInvalid wraps the error of a provider's parser that refused the
	// payload of the email provider webhook.
	ErrWebhookPayloadInvalid      = errors.New("webhook: invalid payload")
	ErrInboundProviderUnsupported = errors.New("inbound: provider does not support inbound replies")
	// ErrInboundControlMessage signals that a ReplyParser handled a provider control
	// message (e.g. an SNS subscription confirmation) rather than a real reply. The caller
	// acknowledges with 200 and ingests nothing.
	ErrInboundControlMessage = errors.New("inbound: provider control message (no reply)")
)

//go:generate mockgen -destination mocks/mock_inbound_webhook_event_repository.go -package mocks github.com/Notifuse/notifuse/internal/domain InboundWebhookEventRepository
//go:generate mockgen -destination mocks/mock_inbound_webhook_event_service.go -package mocks github.com/Notifuse/notifuse/internal/domain InboundWebhookEventServiceInterface

// EmailEventType defines the type of email webhook event
type EmailEventType string

const (
	// EmailEventDelivered indicates a successful email delivery
	EmailEventDelivered EmailEventType = "delivered"

	// EmailEventBounce indicates a bounced email
	EmailEventBounce EmailEventType = "bounce"

	// EmailEventComplaint indicates a complaint was filed for the email
	EmailEventComplaint EmailEventType = "complaint"

	// EmailEventUnsubscribe indicates the recipient unsubscribed through the provider,
	// as Mailjet's "unsub" event reports. It is recorded as the email's own unsubscribe
	// link records an opt-out.
	EmailEventUnsubscribe EmailEventType = "unsubscribe"

	// EmailEventReply indicates the contact replied to an email we sent. Unlike the
	// other (outbound-tracking) event types, a reply is an inbound message: the
	// contact is the SENDER. It is surfaced on the contact timeline as kind
	// "email.replied" so automations can stop a sequence on reply.
	EmailEventReply EmailEventType = "reply"

	// EmailEventAutoReply indicates an inbound auto-responder / out-of-office reply.
	// Recorded for visibility (timeline kind "email.auto_reply") but never exits a
	// journey.
	EmailEventAutoReply EmailEventType = "auto_reply"

	// EmailEventAuthEmail indicates a Supabase auth email webhook
	EmailEventAuthEmail EmailEventType = "auth_email"

	// EmailEventBeforeUserCreated indicates a Supabase before user created webhook
	EmailEventBeforeUserCreated EmailEventType = "before_user_created"
)

// WebhookSource defines the source of the webhook event
type WebhookSource string

const (
	// WebhookSourceSES indicates webhook from Amazon SES
	WebhookSourceSES WebhookSource = "ses"

	// WebhookSourcePostmark indicates webhook from Postmark
	WebhookSourcePostmark WebhookSource = "postmark"

	// WebhookSourceMailgun indicates webhook from Mailgun
	WebhookSourceMailgun WebhookSource = "mailgun"

	// WebhookSourceSparkPost indicates webhook from SparkPost
	WebhookSourceSparkPost WebhookSource = "sparkpost"

	// WebhookSourceMailjet indicates webhook from Mailjet
	WebhookSourceMailjet WebhookSource = "mailjet"

	// WebhookSourceSMTP indicates webhook from SMTP
	WebhookSourceSMTP WebhookSource = "smtp"

	// WebhookSourceSupabase indicates webhook from Supabase
	WebhookSourceSupabase WebhookSource = "supabase"

	// WebhookSourceSendGrid indicates webhook from SendGrid
	WebhookSourceSendGrid WebhookSource = "sendgrid"
)

// WebhookSources are the accepted values of the source filter of inboundWebhookEvents.list.
var WebhookSources = []WebhookSource{
	WebhookSourceSES,
	WebhookSourcePostmark,
	WebhookSourceMailgun,
	WebhookSourceSparkPost,
	WebhookSourceMailjet,
	WebhookSourceSMTP,
	WebhookSourceSupabase,
	WebhookSourceSendGrid,
}

// InboundWebhookEvent represents an event received from an email provider or integration webhook
type InboundWebhookEvent struct {
	ID             string         `json:"id"`
	Type           EmailEventType `json:"type"`
	Source         WebhookSource  `json:"source"`
	IntegrationID  string         `json:"integration_id"`
	RecipientEmail string         `json:"recipient_email"`
	// ContactID is the contact the event is about. An event is stored with the contact that
	// holds RecipientEmail at that moment, or with none when nobody does. A caller that
	// knows the contact, as a reply knows the contact of the email it answers, names it
	// here before storing: the event then goes to that contact whatever address it holds
	// now, and to none when that contact is gone.
	ContactID  *string   `json:"contact_id,omitempty"`
	MessageID  *string   `json:"message_id,omitempty"`
	Timestamp  time.Time `json:"timestamp"`
	RawPayload string    `json:"raw_payload"`

	// Bounce specific fields
	BounceType       string `json:"bounce_type,omitempty"`
	BounceCategory   string `json:"bounce_category,omitempty"`
	BounceDiagnostic string `json:"bounce_diagnostic,omitempty"`

	// Complaint specific fields
	ComplaintFeedbackType string `json:"complaint_feedback_type,omitempty"`

	CreatedAt time.Time `json:"created_at"` // Creation timestamp in the database

	// Undated tells that the provider gave no date: Timestamp is when the event was received.
	Undated bool `json:"-"`
	// ProviderMessageID is what the provider calls the email.
	ProviderMessageID string `json:"-"`
}

// NewInboundWebhookEvent creates a new inbound webhook event
func NewInboundWebhookEvent(
	id string,
	eventType EmailEventType,
	source WebhookSource,
	integrationID string,
	recipientEmail string,
	messageID *string,
	timestamp time.Time,
	rawPayload string,
) *InboundWebhookEvent {
	return &InboundWebhookEvent{
		ID:             id,
		Type:           eventType,
		Source:         source,
		IntegrationID:  integrationID,
		RecipientEmail: recipientEmail,
		MessageID:      messageID,
		Timestamp:      timestamp,
		RawPayload:     rawPayload,
	}
}

// ErrInboundWebhookEventNotFound is returned when an inbound webhook event is not found
type ErrInboundWebhookEventNotFound struct {
	ID string
}

// Error returns the error message
func (e *ErrInboundWebhookEventNotFound) Error() string {
	return fmt.Sprintf("inbound webhook event with ID %s not found", e.ID)
}

// GetEventByIDRequest defines the parameters for retrieving a webhook event by ID
type GetEventByIDRequest struct {
	ID string `json:"id"`
}

// GetEventsByMessageIDRequest defines the parameters for retrieving webhook events by message ID
type GetEventsByMessageIDRequest struct {
	MessageID string `json:"message_id"`
	Limit     int    `json:"limit,omitempty"`
	Offset    int    `json:"offset,omitempty"`
}
type InboundWebhookEventListParams struct {
	// Cursor-based pagination
	Cursor string `json:"cursor,omitempty"`
	Limit  int    `json:"limit,omitempty"`

	// Workspace identification
	WorkspaceID string `json:"workspace_id"`

	// Filters
	EventType      EmailEventType `json:"event_type,omitempty"`
	RecipientEmail string         `json:"recipient_email,omitempty"`
	// ContactID keeps the events of one contact, whatever address they name:
	// RecipientEmail stays a filter on the address, and both apply when both are given.
	ContactID string        `json:"contact_id,omitempty"`
	MessageID string        `json:"message_id,omitempty"`
	Source    WebhookSource `json:"source,omitempty"`

	// Time range filters
	TimestampAfter  *time.Time `json:"timestamp_after,omitempty"`
	TimestampBefore *time.Time `json:"timestamp_before,omitempty"`
}

// FromQuery creates InboundWebhookEventListParams from HTTP query parameters
func (p *InboundWebhookEventListParams) FromQuery(query url.Values) error {
	// Parse cursor and basic string filters
	p.Cursor = query.Get("cursor")
	p.WorkspaceID = query.Get("workspace_id")
	p.EventType = EmailEventType(query.Get("event_type"))
	p.RecipientEmail = query.Get("recipient_email")
	p.ContactID = query.Get("contact_id")
	p.MessageID = query.Get("message_id")
	p.Source = WebhookSource(query.Get("source"))

	// Parse limit
	if limitStr := query.Get("limit"); limitStr != "" {
		var limit int
		if err := json.Unmarshal([]byte(limitStr), &limit); err != nil {
			return fmt.Errorf("invalid limit value: %s", limitStr)
		}
		p.Limit = limit
	}

	// Parse time filters if provided
	if err := parseTimeParam(query, "timestamp_after", &p.TimestampAfter); err != nil {
		return err
	}
	if err := parseTimeParam(query, "timestamp_before", &p.TimestampBefore); err != nil {
		return err
	}

	// Validate all parameters
	return p.Validate()
}

func (p *InboundWebhookEventListParams) Validate() error {
	// Validate workspace ID
	if p.WorkspaceID == "" {
		return fmt.Errorf("workspace_id is required")
	}

	// Validate limit
	if p.Limit < 0 {
		return fmt.Errorf("limit cannot be negative")
	}
	if p.Limit > 100 {
		p.Limit = 100 // Cap at maximum 100 items
	}
	if p.Limit == 0 {
		p.Limit = 20 // Default limit
	}

	// Validate event type
	if p.EventType != "" {
		validEventTypes := []string{
			string(EmailEventDelivered),
			string(EmailEventBounce),
			string(EmailEventComplaint),
			string(EmailEventUnsubscribe),
			string(EmailEventReply),
			string(EmailEventAutoReply),
			string(EmailEventAuthEmail),
			string(EmailEventBeforeUserCreated),
		}
		if !govalidator.IsIn(string(p.EventType), validEventTypes...) {
			return fmt.Errorf("invalid event type: %s", p.EventType)
		}
	}

	if p.Source != "" && !isWebhookSource(p.Source) {
		return fmt.Errorf("invalid source: %s", p.Source)
	}

	// Validate contact email if provided
	if p.RecipientEmail != "" && !govalidator.IsEmail(p.RecipientEmail) {
		return fmt.Errorf("invalid contact email format")
	}

	p.ContactID = strings.ToLower(strings.TrimSpace(p.ContactID))
	if p.ContactID != "" && !IsContactID(p.ContactID) {
		return fmt.Errorf("invalid contact_id format")
	}

	// Validate time ranges
	if p.TimestampAfter != nil && p.TimestampBefore != nil {
		if p.TimestampAfter.After(*p.TimestampBefore) {
			return fmt.Errorf("timestamp_after must be before timestamp_before")
		}
	}

	return nil
}

func isWebhookSource(source WebhookSource) bool {
	for _, s := range WebhookSources {
		if s == source {
			return true
		}
	}
	return false
}

// InboundWebhookEventListResult contains the result of a ListInboundWebhookEvents operation
type InboundWebhookEventListResult struct {
	Events     []*InboundWebhookEvent `json:"events"`
	NextCursor string                 `json:"next_cursor,omitempty"`
	HasMore    bool                   `json:"has_more"`
}

// InboundWebhookEventServiceInterface defines the interface for inbound webhook event service
type InboundWebhookEventServiceInterface interface {
	// ProcessWebhook processes a webhook event from an email provider
	ProcessWebhook(ctx context.Context, workspaceID, integrationID string, rawPayload []byte) error

	// ProcessInboundReply ingests an inbound reply forwarded by a provider's inbound
	// parsing feature: it verifies the provider signature, parses + classifies the
	// message, matches it to a contact/journey, records the event, and exits the
	// contact's exit_on_reply journeys on a genuine reply.
	ProcessInboundReply(ctx context.Context, workspaceID, integrationID string, req *InboundRequest) error

	// ListEvents retrieves all inbound webhook events for a workspace
	ListEvents(ctx context.Context, workspaceID string, params InboundWebhookEventListParams) (*InboundWebhookEventListResult, error)
}

// WebhookReceiver receives the deliveries of the email providers, for the sending engine.
type WebhookReceiver interface {
	// ReceiveWebhook returns ErrSendReturnUnsigned for a delivery that its provider did not sign, and
	// ErrSendReturnRetry for one to deliver again.
	ReceiveWebhook(ctx context.Context, workspaceID, integrationID string, header http.Header, body []byte) error
}

// InboundWebhookEventRepository is the interface for inbound webhook event operations
type InboundWebhookEventRepository interface {
	// StoreEvents stores an inbound webhook event in the database
	StoreEvents(ctx context.Context, workspaceID string, events []*InboundWebhookEvent) error

	// FirstStoredAt returns, for each given event ID already stored, the
	// created_at of its row: when Notifuse first received the event. IDs with no
	// row are absent from the map. An empty list runs no query.
	FirstStoredAt(ctx context.Context, workspaceID string, ids []string) (map[string]time.Time, error)

	// StoreReplyEvent inserts a single inbound reply event, deduplicating on the reply's
	// Message-ID. Returns inserted=false when an event with the same Message-ID already
	// exists (a provider retry), so the caller can avoid re-firing side effects.
	StoreReplyEvent(ctx context.Context, workspaceID string, event *InboundWebhookEvent) (inserted bool, err error)

	// ListEvents retrieves all inbound webhook events for a workspace
	ListEvents(ctx context.Context, workspaceID string, params InboundWebhookEventListParams) (*InboundWebhookEventListResult, error)

	// DeleteForContact redacts a contact out of the inbound webhook events an erasure
	// reaches (ErasureScope).
	//
	// It does NOT delete the rows, despite the name: the events are provider
	// facts about deliverability, not contact data, so the address, the contact id and
	// the raw payload are cleared and the rows stay.
	DeleteForContact(ctx context.Context, workspaceID string, scope ErasureScope) error

	// CountConsecutiveSoftBounces returns, for each given recipient email, the
	// number of emails sent to it with a countable bounce recorded since that
	// address's last successful delivery (or all-time if it has never been
	// delivered to); several bounces of one email count once.
	// Only bounces of emails sent to that address count: an event's message ID
	// must name a message_history row whose contact_email is the address.
	// SES message-level rejections (MessageTooLarge, ContentRejected,
	// AttachmentRejected) and the Postmark reports ClassifyBounce ignores are
	// excluded.
	// The returned map only contains entries with a positive count.
	CountConsecutiveSoftBounces(ctx context.Context, workspaceID string, emails []string) (map[string]int, error)
}
