package domain

import (
	"context"
	"database/sql"
	"os"
	"time"
)

//go:generate mockgen -destination mocks/mock_email_queue_repository.go -package mocks github.com/Notifuse/notifuse/internal/domain EmailQueueRepository

// EmailQueueStatus represents the status of a queued email
type EmailQueueStatus string

const (
	EmailQueueStatusPending    EmailQueueStatus = "pending"
	EmailQueueStatusProcessing EmailQueueStatus = "processing"
	EmailQueueStatusFailed     EmailQueueStatus = "failed"
	EmailQueueStatusPaused     EmailQueueStatus = "paused"
	// Note: There is no "sent" status - entries are deleted immediately after successful send
)

// EmailQueueSourceType identifies the origin of the queued email
type EmailQueueSourceType string

const (
	EmailQueueSourceBroadcast  EmailQueueSourceType = "broadcast"
	EmailQueueSourceAutomation EmailQueueSourceType = "automation"
)

// Default priority for marketing emails (broadcasts and automations)
const EmailQueuePriorityMarketing = 5

// EmailQueueEntry represents a single email in the queue
type EmailQueueEntry struct {
	ID            string               `json:"id"`
	Status        EmailQueueStatus     `json:"status"`
	Priority      int                  `json:"priority"`
	SourceType    EmailQueueSourceType `json:"source_type"`
	SourceID      string               `json:"source_id"` // BroadcastID or AutomationID
	IntegrationID string               `json:"integration_id"`
	ProviderKind  EmailProviderKind    `json:"provider_kind"`

	// Email identification. ContactID is the contact the email was built for, nil when the
	// recipient is not a contact. The upgrade to 46.0 removed the entries queued before it
	// for an address nobody held. ContactEmail is the address that contact had when it was queued.
	ContactID    *string `json:"contact_id,omitempty"`
	ContactEmail string  `json:"contact_email"`
	MessageID    string  `json:"message_id"`
	TemplateID   string  `json:"template_id"`

	// Serialized payload for sending (contains all data needed to send)
	Payload EmailQueuePayload `json:"payload"`

	// Retry tracking
	Attempts    int        `json:"attempts"`
	MaxAttempts int        `json:"max_attempts"`
	LastError   *string    `json:"last_error,omitempty"`
	NextRetryAt *time.Time `json:"next_retry_at,omitempty"`

	// Timestamps
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
	ProcessedAt *time.Time `json:"processed_at,omitempty"`
}

// EmailQueuePayload contains all data needed to send the email
// This is stored as JSONB in the database
type EmailQueuePayload struct {
	// Email content (compiled and ready to send)
	FromAddress string `json:"from_address"`
	FromName    string `json:"from_name"`
	Subject     string `json:"subject"`
	HTMLContent string `json:"html_content"`
	// TextContent is a custom plain-text version, rendered for this recipient. Empty for
	// the automatic version, which the worker's SendEmail generates from HTMLContent; an
	// entry queued before this field existed reads as empty and gets the automatic text.
	TextContent string `json:"text_content,omitempty"`

	// Options
	EmailOptions EmailOptions `json:"email_options"`

	// Provider configuration (rate limit needed for worker)
	RateLimitPerMinute int `json:"rate_limit_per_minute"`

	// Provider settings (encrypted, will be decrypted by worker)
	ProviderSettings map[string]interface{} `json:"provider_settings"`

	// Message history tracking fields
	TemplateVersion int    `json:"template_version"`  // Needed for message_history
	ListID          string `json:"list_id,omitempty"` // List the email is sent for (broadcasts and automations)

	// BlockingStatuses are the statuses of the contact on ListID that stop the email, read
	// again just before it is sent. Always written, empty when no status stops it: an entry
	// without it was queued before 46.0, and nothing says which ones did.
	BlockingStatuses []ContactListStatus `json:"blocking_statuses"`

	TemplateData map[string]interface{} `json:"template_data,omitempty"` // For message history logging

	// ContactAutomationID is set only for sends from an exit_on_reply automation.
	// When present, the worker performs the just-in-time reply guard before sending
	// and records the recipient-visible Message-ID for reply matching. Absent for
	// all other sends (the feature is free for everyone else).
	ContactAutomationID *string `json:"contact_automation_id,omitempty"`

	// OpensTracked and ClicksTracked record what the compiled HTML carries, for
	// message_history. An entry queued before they existed has neither.
	OpensTracked  *bool `json:"opens_tracked,omitempty"`
	ClicksTracked *bool `json:"clicks_tracked,omitempty"`

	// RenderedLanguage is the template translation the email was rendered in, "" for
	// the base content (Template.ResolvedLanguage). The worker records it in the
	// message's metadata, so the web version shows the language that was sent. An
	// entry queued before it existed has none.
	RenderedLanguage *string `json:"rendered_language,omitempty"`
}

// ToSendEmailProviderRequest converts the payload to a SendEmailProviderRequest
// The provider must be passed in separately as it's not stored in the payload
func (p *EmailQueuePayload) ToSendEmailProviderRequest(workspaceID, integrationID, messageID, toEmail string, provider *EmailProvider) *SendEmailProviderRequest {
	return &SendEmailProviderRequest{
		WorkspaceID:   workspaceID,
		IntegrationID: integrationID,
		MessageID:     messageID,
		FromAddress:   p.FromAddress,
		FromName:      p.FromName,
		To:            toEmail,
		Subject:       p.Subject,
		Content:       p.HTMLContent,
		TextContent:   p.TextContent,
		Provider:      provider,
		EmailOptions:  p.EmailOptions,
	}
}

// SendCheck is what CheckBeforeSend decides about a queued email.
type SendCheck string

const (
	// SendCheckSend lets the email go.
	SendCheckSend SendCheck = "send"
	// SendCheckGone: the entry was removed, or is no longer being processed. Nothing was
	// written.
	SendCheckGone SendCheck = "gone"
	// SendCheckRecipientChanged: the contact was deleted or changed address. The entry was
	// removed, and the message an earlier attempt recorded was emptied.
	SendCheckRecipientChanged SendCheck = "recipient_changed"
	// SendCheckOptedOut: the contact's status on the list now stops the email. The entry was
	// removed, and the message an earlier attempt recorded was kept whole.
	SendCheckOptedOut SendCheck = "opted_out"
)

// EmailQueueSourceCounts breaks one source's queue rows down by what they are
// waiting on. It answers the question the broadcast page could not: a campaign is
// finished when nothing here is still in flight, and a campaign that finished with
// FailedTerminal above zero did not reach everyone.
//
// This has to come from the queue rather than from message history. sent_at is
// stamped on the first attempt whatever happens next, so counting history rows
// cannot separate "delivered" from "gave up", and history is written after the
// queue row is deleted, so its row count is not a reliable denominator either.
type EmailQueueSourceCounts struct {
	Pending    int64 `json:"pending"`
	Processing int64 `json:"processing"`
	Paused     int64 `json:"paused"`
	// FailedRetrying carries a retry date and will be picked up again on its own.
	FailedRetrying int64 `json:"failed_retrying"`
	// FailedTerminal has been given up on: no retry date, nothing will pick it up.
	// That covers both an entry that spent every attempt and one refused by something
	// there is no point repeating, such as a mailbox that does not exist.
	FailedTerminal int64 `json:"failed_terminal"`
}

// InFlight reports whether anything is still on its way out for this source.
func (c *EmailQueueSourceCounts) InFlight() int64 {
	return c.Pending + c.Processing + c.Paused + c.FailedRetrying
}

// EmailQueueStats provides queue statistics for a workspace
type EmailQueueStats struct {
	Pending    int64 `json:"pending"`
	Processing int64 `json:"processing"`
	Failed     int64 `json:"failed"`
	// Note: Sent entries are deleted immediately, not tracked in stats
}

// EmailQueueRepository defines data access for the email queue
type EmailQueueRepository interface {
	// Enqueue adds emails to the queue
	Enqueue(ctx context.Context, workspaceID string, entries []*EmailQueueEntry) error

	// EnqueueTx adds emails to the queue within an existing transaction
	EnqueueTx(ctx context.Context, tx *sql.Tx, entries []*EmailQueueEntry) error

	// FetchPendingForIntegration returns up to limit rows of one integration that are
	// due: pending and not out of attempts, failed with a retry date in the past, or
	// stuck in processing for over two minutes. Ordered by priority ASC (lower =
	// higher priority), then created_at ASC.
	FetchPendingForIntegration(ctx context.Context, workspaceID string, integrationID string, limit int) ([]*EmailQueueEntry, error)

	// FetchPendingOrphans returns up to limit due rows whose integration is not in
	// integrationIDs, so that rows of a deleted integration still reach a terminal
	// state. An empty list matches every due row.
	FetchPendingOrphans(ctx context.Context, workspaceID string, integrationIDs []string, limit int) ([]*EmailQueueEntry, error)

	// MarkAsProcessing atomically claims an entry for sending: it marks it processing
	// and counts the attempt, but only while the fetches would return it (due pending or
	// failed, or stuck in processing). Otherwise it returns an error and changes nothing.
	MarkAsProcessing(ctx context.Context, workspaceID string, id string) error

	// MarkAsSent deletes the entry after successful send
	// (entries are removed immediately rather than marked with a "sent" status)
	MarkAsSent(ctx context.Context, workspaceID string, id string) error

	// MarkAsFailed marks an entry as failed and schedules retry
	MarkAsFailed(ctx context.Context, workspaceID string, id string, errorMsg string, nextRetryAt *time.Time) error

	// ReleaseThrottled gives back a row whose send the provider refused for its pace:
	// the row is due again at once and the attempt its claim counted is returned. Only
	// a row still processing is changed.
	ReleaseThrottled(ctx context.Context, workspaceID string, id string, errorMsg string) error

	// Delete removes a queue entry
	Delete(ctx context.Context, workspaceID string, entryID string) error

	// CheckBeforeSend decides whether an entry being processed may still be sent, and
	// removes it when it may not. The first of these that applies wins:
	//   - the entry is gone, or no longer processing: it is left alone;
	//   - its contact was deleted, or no longer holds the address it was queued for: the
	//     email was built for that contact at that address. An address that differs by its
	//     case alone is the same mailbox;
	//   - the contact's status on the list, removed from it or not, is one of the entry's
	//     blocking statuses.
	//
	// An entry without a contact is not checked. No lock outlives the call: a change
	// committed after it does not stop the email.
	//
	// A message history row an earlier attempt wrote for the same message is kept, since
	// that attempt may have been delivered and its bounces, complaints, unsubscribes and
	// replies must still find it. When the recipient changed, its personal content is
	// emptied in the same transaction, without a timeline entry.
	CheckBeforeSend(ctx context.Context, workspaceID string, entry *EmailQueueEntry) (SendCheck, error)

	// MarkAsPermanentlyFailed records that an entry has spent every attempt and
	// nothing will retry it on its own. The row is kept rather than deleted: it is
	// the only record of who was not reached and the only thing a retry can revive.
	MarkAsPermanentlyFailed(ctx context.Context, workspaceID string, entryID string, errorMsg string) error

	// ResetTerminallyFailedBySourceTx puts every abandoned entry for a source back in
	// the queue with a fresh attempt budget, rebound to integrationID, inside the
	// caller's transaction. Returns how many were requeued.
	//
	// Deliberately narrow: an entry still retrying is on its way back by itself, and
	// resetting its counter mid-flight would give it more tries than the policy allows.
	// The rebinding matters because an entry carries the integration it was enqueued
	// with, and swapping the provider out is often the very fix that makes a retry
	// worth attempting.
	ResetTerminallyFailedBySourceTx(ctx context.Context, tx *sql.Tx, sourceType EmailQueueSourceType, sourceID string, integrationID string) (int64, error)

	// DeleteTerminallyFailedBySourceTx deletes every abandoned entry for a source,
	// inside the caller's transaction. Deleting a broadcast uses it so that no row
	// outlives the broadcast it belongs to. Returns the number of rows deleted.
	DeleteTerminallyFailedBySourceTx(ctx context.Context, tx *sql.Tx, sourceType EmailQueueSourceType, sourceID string) (int64, error)

	// DeleteTerminallyFailedOlderThan sweeps abandoned entries past the retention
	// window. They hold one recipient's compiled email, so they cannot be kept
	// forever; the window is what a retry has to be used within.
	DeleteTerminallyFailedOlderThan(ctx context.Context, workspaceID string, days int) (int64, error)

	// GetStats returns queue statistics for a workspace
	GetStats(ctx context.Context, workspaceID string) (*EmailQueueStats, error)

	// GetBySourceID retrieves queue entries by source type and ID
	// Useful for tracking broadcast/automation progress
	GetBySourceID(ctx context.Context, workspaceID string, sourceType EmailQueueSourceType, sourceID string) ([]*EmailQueueEntry, error)

	// CountBySourceAndStatus counts entries by source and status
	CountBySourceAndStatus(ctx context.Context, workspaceID string, sourceType EmailQueueSourceType, sourceID string, status EmailQueueStatus) (int64, error)

	// GetSourceCounts breaks a source's rows down by what they are waiting on, in
	// one round trip. This is the authority on whether a broadcast has finished.
	GetSourceCounts(ctx context.Context, workspaceID string, sourceType EmailQueueSourceType, sourceID string) (*EmailQueueSourceCounts, error)

	// GetSourceCountsTx is the transactional variant of GetSourceCounts.
	GetSourceCountsTx(ctx context.Context, tx *sql.Tx, sourceType EmailQueueSourceType, sourceID string) (*EmailQueueSourceCounts, error)

	// ListActiveSourcesByIntegration returns the distinct sources that still have
	// live rows on one integration. Used to find what an outage on that integration
	// is actually affecting.
	ListActiveSourcesByIntegration(ctx context.Context, workspaceID string, sourceType EmailQueueSourceType, integrationID string) ([]string, error)

	// PauseBySource marks all pending/failed entries for a source as paused.
	// Processing entries are untouched (mid-send, will complete naturally).
	// Returns the number of rows affected.
	PauseBySource(ctx context.Context, workspaceID string, sourceType EmailQueueSourceType, sourceID string) (int64, error)

	// PauseBySourceTx is the transactional variant of PauseBySource.
	PauseBySourceTx(ctx context.Context, tx *sql.Tx, sourceType EmailQueueSourceType, sourceID string) (int64, error)

	// ResumeBySource marks all paused entries for a source back to pending
	// and clears next_retry_at so retries pick up immediately.
	// Returns the number of rows affected.
	ResumeBySource(ctx context.Context, workspaceID string, sourceType EmailQueueSourceType, sourceID string) (int64, error)

	// ResumeBySourceTx is the transactional variant of ResumeBySource.
	ResumeBySourceTx(ctx context.Context, tx *sql.Tx, sourceType EmailQueueSourceType, sourceID string) (int64, error)

	// DeleteBySource deletes all pending/failed/paused entries for a source.
	// Processing entries are untouched (mid-send, will complete naturally).
	// Returns the number of rows deleted.
	DeleteBySource(ctx context.Context, workspaceID string, sourceType EmailQueueSourceType, sourceID string) (int64, error)

	// DeleteBySourceTx is the transactional variant of DeleteBySource.
	DeleteBySourceTx(ctx context.Context, tx *sql.Tx, sourceType EmailQueueSourceType, sourceID string) (int64, error)

	// DeleteForContact removes the queued emails an erasure reaches (ErasureScope), so
	// that deleting the contact also stops mail already waiting to go out to them.
	// Returns the number of rows deleted.
	//
	// Unlike DeleteBySource this does NOT spare 'processing' entries. There the
	// exclusion is right — the row is mid-send and will resolve itself. Here it
	// would not: a worker that dies mid-send leaves the row in 'processing', and
	// the worker's fetch reclaims anything stuck there for more than two minutes, which
	// would then send to the address we were asked to erase.
	DeleteForContact(ctx context.Context, workspaceID string, scope ErasureScope) (int64, error)
}

// getEmailQueueRetryBase returns the base retry interval for exponential backoff.
// Can be overridden via EMAIL_QUEUE_RETRY_BASE environment variable for testing.
// Default is 1 minute.
func getEmailQueueRetryBase() time.Duration {
	if base := os.Getenv("EMAIL_QUEUE_RETRY_BASE"); base != "" {
		if d, err := time.ParseDuration(base); err == nil {
			return d
		}
	}
	return 1 * time.Minute
}

// CalculateNextRetryTime calculates the next retry time using exponential backoff
// Backoff: base, 2*base, 4*base for attempts 1, 2, 3 (default base = 1min)
func CalculateNextRetryTime(attempts int) time.Time {
	if attempts <= 0 {
		attempts = 1
	}
	// 2^(attempts-1) * base
	base := getEmailQueueRetryBase()
	multiplier := 1 << uint(attempts-1)
	return time.Now().UTC().Add(time.Duration(multiplier) * base)
}
