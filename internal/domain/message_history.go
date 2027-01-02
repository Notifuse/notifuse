package domain

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

//go:generate mockgen -destination mocks/mock_message_history_service.go -package mocks github.com/Notifuse/notifuse/internal/domain MessageHistoryService
//go:generate mockgen -destination mocks/mock_message_history_repository.go -package mocks github.com/Notifuse/notifuse/internal/domain MessageHistoryRepository

// MessageStatus represents the current status of a message
type MessageEvent string

const (
	// Message status constants
	MessageEventSent         MessageEvent = "sent"
	MessageEventDelivered    MessageEvent = "delivered"
	MessageEventFailed       MessageEvent = "failed"
	MessageEventOpened       MessageEvent = "opened"
	MessageEventClicked      MessageEvent = "clicked"
	MessageEventBounced      MessageEvent = "bounced"
	MessageEventComplained   MessageEvent = "complained"
	MessageEventUnsubscribed MessageEvent = "unsubscribed"
)

// MessageEventUpdate represents a status update for a message
type MessageEventUpdate struct {
	ID         string       `json:"id"`
	Event      MessageEvent `json:"event"`
	Timestamp  time.Time    `json:"timestamp"`
	StatusInfo *string      `json:"status_info,omitempty"`
}

// ChannelOptions represents channel-specific delivery options
// This structure allows future extension for SMS/push without breaking changes
type ChannelOptions struct {
	// Email-specific options
	FromName       *string  `json:"from_name,omitempty"`
	Subject        *string  `json:"subject,omitempty"`
	SubjectPreview *string  `json:"subject_preview,omitempty"`
	CC             []string `json:"cc,omitempty"`
	BCC            []string `json:"bcc,omitempty"`
	ReplyTo        string   `json:"reply_to,omitempty"`
	// RemovedRecipients are the addresses the email was not sent to, although it was sent to
	// the others.
	RemovedRecipients []RemovedRecipient `json:"removed_recipients,omitempty"`

	// Future: SMS options would go here
	// Future: Push notification options would go here
}

// RemovedRecipient is an address an email was not sent to, and why.
type RemovedRecipient struct {
	Address string       `json:"address"`
	Cause   NotSentCause `json:"cause"`
}

// Value implements the driver.Valuer interface for database storage
func (co ChannelOptions) Value() (driver.Value, error) {
	return json.Marshal(co)
}

// Scan implements the sql.Scanner interface for database retrieval
func (co *ChannelOptions) Scan(value interface{}) error {
	if value == nil {
		return nil
	}

	b, ok := value.([]byte)
	if !ok {
		return sql.ErrNoRows
	}

	cloned := bytes.Clone(b)
	return json.Unmarshal(cloned, co)
}

// MessageMetadataRenderedLanguage is the MessageData.Metadata key holding the template
// translation a broadcast or automation email was rendered in, "" for the base content.
const MessageMetadataRenderedLanguage = "rendered_language"

// MessageData represents the JSON data used to compile a template
type MessageData struct {
	// Custom fields used in template compilation
	Data map[string]interface{} `json:"data"`
	// Optional metadata for tracking
	Metadata map[string]interface{} `json:"metadata,omitempty"`
}

// Value implements the driver.Valuer interface for database storage
func (d MessageData) Value() (driver.Value, error) {
	return json.Marshal(d)
}

// Scan implements the sql.Scanner interface for database retrieval
func (d *MessageData) Scan(value interface{}) error {
	if value == nil {
		return nil
	}

	b, ok := value.([]byte)
	if !ok {
		return sql.ErrNoRows
	}

	cloned := bytes.Clone(b)
	return json.Unmarshal(cloned, &d)
}

// ErrExternalIDTaken is what MessageHistoryRepository.Create returns when another message
// already holds the external_id of the one it was given: the unique index on external_id
// refused the row. The message it names was not written.
type ErrExternalIDTaken struct {
	ExternalID string
}

func (e *ErrExternalIDTaken) Error() string {
	return fmt.Sprintf("external_id %q is already held by another message", e.ExternalID)
}

// ErrMessageHistoryNotFound is what an update of a message that is not in the history returns.
var ErrMessageHistoryNotFound = errors.New("message history not found")

// MessageHistory represents a record of a message sent to a contact
type MessageHistory struct {
	ID                          string  `json:"id"`
	ExternalID                  *string `json:"external_id,omitempty"`     // For idempotency checks
	SMTPMessageID               *string `json:"smtp_message_id,omitempty"` // Recipient-visible RFC Message-ID for reply matching; set only for exit_on_reply sends
	ContactEmail                string  `json:"contact_email"`
	ContactID                   *string `json:"contact_id,omitempty"` // Contact the message was sent to; nil when the recipient is not a contact, or no longer is one
	BroadcastID                 *string `json:"broadcast_id,omitempty"`
	AutomationID                *string `json:"automation_id,omitempty"`                 // Automation this message was sent from (nullable for broadcasts/transactional)
	TransactionalNotificationID *string `json:"transactional_notification_id,omitempty"` // Transactional notification this message was sent from
	ListID                      *string `json:"list_id,omitempty"`                       // List this message was sent to (nullable for transactional emails)
	TemplateID                  string  `json:"template_id"`
	TemplateVersion             int64   `json:"template_version"`
	Channel                     string  `json:"channel"` // email, sms, push, etc.
	// Status is what became of the message, and Cause why it was not sent. Both are empty on a
	// message of the previous engine: its event timestamps tell it.
	Status MessageStatus `json:"status,omitempty"`
	Cause  NotSentCause  `json:"cause,omitempty"`
	// IntegrationID is the integration that last tried the message, empty while none did.
	IntegrationID  string               `json:"integration_id,omitempty"`
	StatusInfo     *string              `json:"status_info,omitempty"`
	MessageData    MessageData          `json:"message_data"`
	ChannelOptions *ChannelOptions      `json:"channel_options,omitempty"` // Channel-specific delivery options
	Attachments    []AttachmentMetadata `json:"attachments,omitempty"`

	// Event timestamps
	SentAt         time.Time  `json:"sent_at,omitzero"` // When a provider took the message; zero while none did
	DeliveredAt    *time.Time `json:"delivered_at,omitempty"`
	FailedAt       *time.Time `json:"failed_at,omitempty"`
	OpenedAt       *time.Time `json:"opened_at,omitempty"`
	ClickedAt      *time.Time `json:"clicked_at,omitempty"`
	BouncedAt      *time.Time `json:"bounced_at,omitempty"`
	ComplainedAt   *time.Time `json:"complained_at,omitempty"`
	UnsubscribedAt *time.Time `json:"unsubscribed_at,omitempty"`

	// OpensTracked and ClicksTracked say whether the email carried the open
	// pixel and the click redirect. nil on a message sent before they existed,
	// which counts as tracked.
	OpensTracked  *bool `json:"opens_tracked,omitempty"`
	ClicksTracked *bool `json:"clicks_tracked,omitempty"`

	// System timestamps
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type MessageHistoryStatusSum struct {
	TotalSent         int `json:"total_sent"`
	TotalDelivered    int `json:"total_delivered"`
	TotalBounced      int `json:"total_bounced"`
	TotalComplained   int `json:"total_complained"`
	TotalFailed       int `json:"total_failed"`
	TotalOpened       int `json:"total_opened"`
	TotalClicked      int `json:"total_clicked"`
	TotalUnsubscribed int `json:"total_unsubscribed"`
	// The messages that were not sent, by status. A failed one is in TotalFailed.
	TotalExpired   int `json:"total_expired"`
	TotalSkipped   int `json:"total_skipped"`
	TotalCancelled int `json:"total_cancelled"`

	// Sends (not failed) whose email was tracked for opens or clicks: the
	// denominators of the open and click rates.
	TotalOpensTracked  int `json:"total_opens_tracked"`
	TotalClicksTracked int `json:"total_clicks_tracked"`
}

// LinkClickStats aggregates clicks for a single destination URL within a broadcast
type LinkClickStats struct {
	URL          string `json:"url"`
	TotalClicks  int64  `json:"total_clicks"`
	UniqueClicks int64  `json:"unique_clicks"` // messages that clicked this URL at least once
}

// MessageHistoryRepository defines methods for message history persistence
type MessageHistoryRepository interface {
	// Create adds a new message history record. When another message already holds its
	// external_id it writes nothing and returns *ErrExternalIDTaken.
	Create(ctx context.Context, workspaceID string, secretKey string, message *MessageHistory) error

	// GetBySMTPMessageID looks up a send by its recipient-visible RFC Message-ID
	// (for matching an inbound reply's In-Reply-To). Returns (nil, nil) when there
	// is no match. Only id, contact_email and automation_id are populated.
	GetBySMTPMessageID(ctx context.Context, workspaceID string, smtpMessageID string) (*MessageHistory, error)

	// ListMessages retrieves message history with cursor-based pagination and filtering
	ListMessages(ctx context.Context, workspaceID string, secretKey string, params MessageListParams) ([]*MessageHistory, string, error)

	// CountMessages counts the messages matching the filter, in total and by status
	CountMessages(ctx context.Context, workspaceID string, filter MessageFilter) (*MessageCounts, error)

	// SetStatusesIfNotSet updates multiple message statuses in a batch if they haven't been set before.
	// An unsubscribe is not recorded on a message whose address an erasure redacted.
	SetStatusesIfNotSet(ctx context.Context, workspaceID string, updates []MessageEventUpdate) error

	// SetClicked sets the clicked_at timestamp and ensures opened_at is also set.
	// When clickedURL is non-empty, the per-URL click counters in clicked_links are updated too.
	SetClicked(ctx context.Context, workspaceID, id string, timestamp time.Time, clickedURL string, verified bool) error

	// SetOpened sets the opened_at timestamp if not already set
	SetOpened(ctx context.Context, workspaceID, id string, timestamp time.Time) error

	// GetBroadcastStats retrieves statistics for a broadcast
	// (message history only; the queue is not this repository's concern)
	GetBroadcastStats(ctx context.Context, workspaceID, broadcastID string) (*MessageHistoryStatusSum, error)

	// GetBroadcastVariationStats retrieves statistics for a specific variation of a broadcast
	GetBroadcastVariationStats(ctx context.Context, workspaceID, broadcastID, templateID string) (*MessageHistoryStatusSum, error)

	// GetBroadcastLinkStats retrieves per-URL click statistics for a broadcast.
	// When templateID is non-empty, only clicks on messages sent with that template
	// (i.e. that A/B variation) are counted; empty templateID covers the whole broadcast.
	GetBroadcastLinkStats(ctx context.Context, workspaceID, broadcastID, templateID string) ([]LinkClickStats, error)

	// GetRenamedRecipient returns the contact message messageID was sent to and the list
	// written on the message, when it went to email and that contact still exists but no
	// longer holds email. Both are empty otherwise: no such message, no contact noted on
	// it, a contact deleted since, no list on the message, or a contact still at email.
	GetRenamedRecipient(ctx context.Context, workspaceID, messageID, email string) (contactID, listID string, err error)

	// HasRecentForTemplate reports whether an email built from templateID was sent to email
	// at or after since, or waits to be: one that failed, expired, was skipped or was cancelled
	// must not hold back the next attempt. The double opt-in confirmation reads it to space its resends.
	HasRecentForTemplate(ctx context.Context, workspaceID, email, templateID string, since time.Time) (bool, error)

	// GetForWebVersion returns what the web version of message id is rendered from: id,
	// broadcast_id, automation_id, template_id, template_version and message_data,
	// decrypted with secretKey. An erased message comes back with empty data. Returns
	// (nil, nil) when there is no such message.
	GetForWebVersion(ctx context.Context, workspaceID, secretKey, id string) (*MessageHistory, error)

	// GetBroadcastQueueCounts counts the emails of a broadcast that still wait, and those that ended
	// without being sent and can be sent again.
	GetBroadcastQueueCounts(ctx context.Context, workspaceID, broadcastID string) (*BroadcastQueueCounts, error)
}

// BroadcastQueueCounts tells what the emails of a broadcast are waiting for. A broadcast is finished when
// nothing here is still in flight, and one that finished with FailedTerminal above zero did not reach everyone.
type BroadcastQueueCounts struct {
	// Pending are the emails that wait for their turn, or that are still to be created.
	Pending    int64 `json:"pending"`
	Processing int64 `json:"processing"`
	Paused     int64 `json:"paused"`
	// FailedRetrying will be tried again on their own.
	FailedRetrying int64 `json:"failed_retrying"`
	// FailedTerminal failed or expired: only a relaunch sends them again.
	FailedTerminal int64 `json:"failed_terminal"`
	// NeverWrittenTo are the recipients for whom no email was created when it ended or failed. They have no
	// message, so the stats do not count them.
	NeverWrittenTo int64 `json:"never_written_to"`
	// RecipientsKept tells that its list of recipients still exists: nothing is relaunched without it.
	RecipientsKept bool `json:"recipients_kept"`
}

// BroadcastDeliveryStats pairs what became of the emails of a broadcast with what still waits.
type BroadcastDeliveryStats struct {
	Stats *MessageHistoryStatusSum `json:"stats"`
	// Queue is nil when the counts could not be read: the stats still stand on their own.
	Queue *BroadcastQueueCounts `json:"queue,omitempty"`
}

// MessageHistoryService defines methods for interacting with message history
type MessageHistoryService interface {
	// ListMessages retrieves messages for a workspace with cursor-based pagination and filters
	ListMessages(ctx context.Context, workspaceID string, params MessageListParams) (*MessageListResult, error)

	// CountMessages counts a workspace's messages matching the filter, in total and by status
	CountMessages(ctx context.Context, workspaceID string, filter MessageFilter) (*MessageCounts, error)

	// GetBroadcastStats retrieves statistics for a broadcast, together with what its queue is still holding
	GetBroadcastStats(ctx context.Context, workspaceID, broadcastID string) (*BroadcastDeliveryStats, error)

	// GetBroadcastVariationStats retrieves statistics for a specific variation of a broadcast
	GetBroadcastVariationStats(ctx context.Context, workspaceID, broadcastID, templateID string) (*MessageHistoryStatusSum, error)

	// GetBroadcastLinkStats retrieves per-URL click statistics for a broadcast.
	// When templateID is non-empty, only clicks on messages sent with that template
	// (i.e. that A/B variation) are counted; empty templateID covers the whole broadcast.
	GetBroadcastLinkStats(ctx context.Context, workspaceID, broadcastID, templateID string) ([]LinkClickStats, error)

	// RelaunchMessage sends again a message that failed. It returns ErrMessageHistoryNotFound,
	// *ErrRelaunchRefused or ErrSendingBusy when it does not.
	RelaunchMessage(ctx context.Context, workspaceID, messageID string) (DirectSendResult, error)
}

// RelaunchMessageRequest is the body of messages.relaunch.
type RelaunchMessageRequest struct {
	WorkspaceID string `json:"workspace_id"`
	ID          string `json:"id"`
}

// Validate checks that the request names a message.
func (r RelaunchMessageRequest) Validate() error {
	if r.WorkspaceID == "" {
		return NewValidationError("workspace_id is required")
	}
	if r.ID == "" {
		return NewValidationError("id is required")
	}
	return nil
}

// MessageListParams contains parameters for listing messages with pagination and filtering
type MessageListParams struct {
	// Cursor-based pagination
	Cursor string `json:"cursor,omitempty"`
	Limit  int    `json:"limit,omitempty"`

	// The order of the pages: OrderBy is one of MessageOrderColumns (created_at when
	// empty), Order is desc (the default) or asc. Validate leaves both as given;
	// EffectiveOrder resolves them.
	OrderBy string `json:"order_by,omitempty"`
	Order   string `json:"order,omitempty"`

	// Filters
	ID             string `json:"id,omitempty"`              // filter by message ID
	ExternalID     string `json:"external_id,omitempty"`     // filter by external ID
	ListID         string `json:"list_id,omitempty"`         // filter by list ID (array contains)
	Channel        string `json:"channel,omitempty"`         // email, sms, push, etc.
	ContactEmail   string `json:"contact_email,omitempty"`   // filter by the address the message was sent to
	ContactID      string `json:"contact_id,omitempty"`      // filter by the contact the message was sent to
	BroadcastID    string `json:"broadcast_id,omitempty"`    // filter by broadcast
	AutomationID   string `json:"automation_id,omitempty"`   // filter by automation
	TemplateID     string `json:"template_id,omitempty"`     // filter by template
	ClickedURL     string `json:"clicked_url,omitempty"`     // filter by a link clicked, exact URL as clicked_links holds it (requires broadcast_id)
	IsSent         *bool  `json:"is_sent,omitempty"`         // filter messages that are sent
	IsDelivered    *bool  `json:"is_delivered,omitempty"`    // filter messages that are delivered
	IsFailed       *bool  `json:"is_failed,omitempty"`       // filter messages that are failed
	IsOpened       *bool  `json:"is_opened,omitempty"`       // filter messages that are opened
	IsClicked      *bool  `json:"is_clicked,omitempty"`      // filter messages that are clicked
	IsBounced      *bool  `json:"is_bounced,omitempty"`      // filter messages that are bounced
	IsComplained   *bool  `json:"is_complained,omitempty"`   // filter messages that are complained
	IsUnsubscribed *bool  `json:"is_unsubscribed,omitempty"` // filter messages that are unsubscribed

	TransactionalNotificationID string `json:"transactional_notification_id,omitempty"` // filter by transactional notification
	Origin                      string `json:"origin,omitempty"`                        // broadcast, automation, transactional or other (MessageOrigins)
	Status                      string `json:"status,omitempty"`                        // filter by status (MessageStatuses)
	Cause                       string `json:"cause,omitempty"`                         // filter by the cause of a message not sent (NotSentCauses)

	// Time range filters
	SentAfter     *time.Time `json:"sent_after,omitempty"`
	SentBefore    *time.Time `json:"sent_before,omitempty"`
	UpdatedAfter  *time.Time `json:"updated_after,omitempty"`
	UpdatedBefore *time.Time `json:"updated_before,omitempty"`
	CreatedAfter  *time.Time `json:"created_after,omitempty"`
	CreatedBefore *time.Time `json:"created_before,omitempty"`
}

// FromQuery creates MessageListParams from HTTP query parameters
func (p *MessageListParams) FromQuery(query url.Values) error {
	p.Cursor = query.Get("cursor")
	p.OrderBy = query.Get("order_by")
	p.Order = query.Get("order")

	if limitStr := query.Get("limit"); limitStr != "" {
		var limit int
		if err := json.Unmarshal([]byte(limitStr), &limit); err != nil {
			return fmt.Errorf("invalid limit value: %s", limitStr)
		}
		p.Limit = limit
	}

	var f MessageFilter
	if err := f.FromQuery(query); err != nil {
		return err
	}
	p.setFilter(f)

	// Validate all parameters
	return p.Validate()
}

// Helper function to parse time parameters
func parseTimeParam(query url.Values, paramName string, target **time.Time) error {
	if paramStr := query.Get(paramName); paramStr != "" {
		parsedTime, err := time.Parse(time.RFC3339, paramStr)
		if err != nil {
			return fmt.Errorf("invalid %s time format, expected RFC3339: %v", paramName, err)
		}
		*target = &parsedTime
	}
	return nil
}

func (p *MessageListParams) Validate() error {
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

	if _, _, err := p.EffectiveOrder(); err != nil {
		return err
	}
	// Sorted by a message date other than created_at descending, a page is a sort of
	// every matching row: no index serves these orders, so an indexed filter must narrow
	// the rows first.
	if !p.DefaultOrder() && p.Filter().RequireBound() != nil {
		return fmt.Errorf("order_by and order need created_after or an indexed filter: id, contact_email, contact_id, broadcast_id, automation_id, transactional_notification_id or template_id")
	}

	return p.Filter().Validate()
}

// ErrInvalidCursor wraps the error of a messages.list cursor the list cannot read, or one
// written for another order: a mistake of the caller, answered with a 400.
var ErrInvalidCursor = errors.New("invalid cursor")

// MessageOrderColumns are the values of order_by: the dates of a message.
var MessageOrderColumns = []string{
	"created_at", "sent_at", "delivered_at", "opened_at", "clicked_at",
	"bounced_at", "complained_at", "unsubscribed_at", "failed_at",
}

// EffectiveOrder resolves OrderBy and Order: the column to sort on, taken from
// MessageOrderColumns and never from the caller's text, and whether the sort is
// descending.
func (p MessageListParams) EffectiveOrder() (column string, desc bool, err error) {
	name := p.OrderBy
	if name == "" {
		name = "created_at"
	}
	for _, candidate := range MessageOrderColumns {
		if candidate == name {
			column = candidate
		}
	}
	if column == "" {
		return "", false, fmt.Errorf("invalid order_by: must be one of %s", strings.Join(MessageOrderColumns, ", "))
	}
	switch p.Order {
	case "", "desc":
		return column, true, nil
	case "asc":
		return column, false, nil
	}
	return "", false, fmt.Errorf("invalid order: must be asc or desc")
}

// DefaultOrder tells whether the pages come newest first by created_at, the order whose
// cursor is <created_at>~<id>.
func (p MessageListParams) DefaultOrder() bool {
	column, desc, err := p.EffectiveOrder()
	return err == nil && column == "created_at" && desc
}

// MessageListResult contains the result of a ListMessages operation
type MessageListResult struct {
	Messages   []*MessageHistory `json:"messages"`
	NextCursor string            `json:"next_cursor,omitempty"`
	HasMore    bool              `json:"has_more"`
}
