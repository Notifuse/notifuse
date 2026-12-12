package domain

import (
	"context"
	"time"
)

//go:generate mockgen -destination mocks/mock_contact_segment_queue_repository.go -package mocks github.com/Notifuse/notifuse/internal/domain ContactSegmentQueueRepository

// ContactSegmentQueueItem represents a contact that needs segment recomputation
type ContactSegmentQueueItem struct {
	ContactID string    `json:"contact_id"`
	QueuedAt  time.Time `json:"queued_at"`
}

// ContactSegmentQueueRepository defines the interface for contact segment queue operations.
// Claiming and re-enqueueing pending contacts is done by the queue processor
// (ContactSegmentQueueProcessor.claimBatch/requeueBatch), which needs statement-level
// control of transaction and cancellation semantics.
type ContactSegmentQueueRepository interface {
	// RemoveFromQueue removes a contact from the queue, designated by its id or by the email it
	// holds
	RemoveFromQueue(ctx context.Context, workspaceID string, contact string) error

	// GetQueueSize returns the number of contacts in the queue
	GetQueueSize(ctx context.Context, workspaceID string) (int, error)

	// NextClaimable tells when the queue's oldest request becomes claimable: a request is
	// claimed once it has waited delay, by the database's clock.
	NextClaimable(ctx context.Context, workspaceID string, delay time.Duration) (ContactSegmentQueueClaimState, error)

	// ClearQueue removes all items from the queue
	ClearQueue(ctx context.Context, workspaceID string) error
}

// ContactSegmentQueueClaimState is when the oldest request of a segment queue becomes claimable.
type ContactSegmentQueueClaimState struct {
	// Empty: the queue holds no request.
	Empty bool
	// Wait is how long until the oldest request becomes claimable; zero or less when one is.
	Wait time.Duration
}

// Claimable reports whether a request can be claimed now.
func (s ContactSegmentQueueClaimState) Claimable() bool { return !s.Empty && s.Wait <= 0 }
