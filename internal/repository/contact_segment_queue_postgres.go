package repository

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
)

type contactSegmentQueueRepository struct {
	workspaceRepo domain.WorkspaceRepository
}

// NewContactSegmentQueueRepository creates a new contact segment queue repository
func NewContactSegmentQueueRepository(workspaceRepo domain.WorkspaceRepository) domain.ContactSegmentQueueRepository {
	return &contactSegmentQueueRepository{
		workspaceRepo: workspaceRepo,
	}
}

// RemoveFromQueue removes a contact from the queue, designated by its id or by the email it holds
func (r *contactSegmentQueueRepository) RemoveFromQueue(ctx context.Context, workspaceID string, contact string) error {
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to get workspace connection: %w", err)
	}

	query := `DELETE FROM contact_segment_queue WHERE contact_id = ` + contactIDOf(contact, "$1")

	_, err = workspaceDB.ExecContext(ctx, query, contact)
	if err != nil {
		return fmt.Errorf("failed to remove contact from queue: %w", err)
	}

	return nil
}

// NextClaimable reads, on the queued_at index, how long until the oldest request has waited
// delay.
func (r *contactSegmentQueueRepository) NextClaimable(ctx context.Context, workspaceID string, delay time.Duration) (domain.ContactSegmentQueueClaimState, error) {
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return domain.ContactSegmentQueueClaimState{}, fmt.Errorf("failed to get workspace connection: %w", err)
	}
	var wait sql.NullFloat64
	if err := workspaceDB.QueryRowContext(ctx,
		`SELECT EXTRACT(EPOCH FROM (min(queued_at) + make_interval(secs => $1) - NOW()))::float8 FROM contact_segment_queue`,
		delay.Seconds()).Scan(&wait); err != nil {
		return domain.ContactSegmentQueueClaimState{}, fmt.Errorf("failed to read the oldest queued request: %w", err)
	}
	if !wait.Valid {
		return domain.ContactSegmentQueueClaimState{Empty: true}, nil
	}
	return domain.ContactSegmentQueueClaimState{Wait: time.Duration(wait.Float64 * float64(time.Second))}, nil
}

// GetQueueSize returns the number of contacts in the queue
func (r *contactSegmentQueueRepository) GetQueueSize(ctx context.Context, workspaceID string) (int, error) {
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return 0, fmt.Errorf("failed to get workspace connection: %w", err)
	}

	query := `SELECT COUNT(*) FROM contact_segment_queue`

	var count int
	err = workspaceDB.QueryRowContext(ctx, query).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("failed to get queue size: %w", err)
	}

	return count, nil
}

// ClearQueue removes all items from the queue
func (r *contactSegmentQueueRepository) ClearQueue(ctx context.Context, workspaceID string) error {
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to get workspace connection: %w", err)
	}

	query := `DELETE FROM contact_segment_queue`

	_, err = workspaceDB.ExecContext(ctx, query)
	if err != nil {
		return fmt.Errorf("failed to clear queue: %w", err)
	}

	return nil
}
