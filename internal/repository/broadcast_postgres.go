package repository

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
)

// broadcastColumns are the columns of a broadcast, in the order scanBroadcast reads them.
const broadcastColumns = `id, workspace_id, name, status, commercial, audience, scheduled_at, test_settings, utm_parameters, metadata,
			ab_phase, winning_template, winner_selection_origin, test_sent_at, winner_sent_at, test_paused_seconds, audience_total,
			created_at, updated_at, started_at, completed_at, cancelled_at, paused_at, pause_cause, pause_reason, failed_at, failure_reason,
			data_feed, tracking_mode`

// escapeLikePattern escapes the characters that carry special meaning in a SQL
// LIKE/ILIKE pattern so a user-provided search term is matched literally.
func escapeLikePattern(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// broadcastRepository implements domain.BroadcastRepository for PostgreSQL
type broadcastRepository struct {
	workspaceRepo domain.WorkspaceRepository
}

// NewBroadcastRepository creates a new PostgreSQL broadcast repository
func NewBroadcastRepository(workspaceRepo domain.WorkspaceRepository) domain.BroadcastRepository {
	return &broadcastRepository{
		workspaceRepo: workspaceRepo,
	}
}

// WithTransaction executes a function within a transaction
func (r *broadcastRepository) WithTransaction(ctx context.Context, workspaceID string, fn func(*sql.Tx) error) error {
	// Get the workspace database connection
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to get workspace connection: %w", err)
	}

	// Begin a transaction
	tx, err := workspaceDB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("failed to begin transaction: %w", err)
	}

	// Defer rollback - this will be a no-op if we successfully commit
	defer func() { _ = tx.Rollback() }()

	// Execute the provided function with the transaction
	if err := fn(tx); err != nil {
		return err
	}

	// Commit the transaction
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit transaction: %w", err)
	}

	return nil
}

// CreateBroadcast persists a new broadcast
func (r *broadcastRepository) CreateBroadcast(ctx context.Context, broadcast *domain.Broadcast) error {
	return r.WithTransaction(ctx, broadcast.WorkspaceID, func(tx *sql.Tx) error {
		return r.CreateBroadcastTx(ctx, tx, broadcast)
	})
}

// CreateBroadcastTx persists a new broadcast within a transaction
func (r *broadcastRepository) CreateBroadcastTx(ctx context.Context, tx *sql.Tx, broadcast *domain.Broadcast) error {
	// Set created and updated timestamps
	now := time.Now().UTC()
	broadcast.CreatedAt = now
	broadcast.UpdatedAt = now

	_, err := tx.ExecContext(ctx, `
		INSERT INTO broadcasts (id, workspace_id, name, status, commercial, audience, test_settings, utm_parameters, metadata, data_feed,
			tracking_mode, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, NULLIF($11, ''), $12, $13)`,
		broadcast.ID, broadcast.WorkspaceID, broadcast.Name, broadcast.Status, broadcast.Commercial, broadcast.Audience, broadcast.TestSettings,
		broadcast.UTMParameters, broadcast.Metadata, broadcast.DataFeed, broadcast.TrackingMode, broadcast.CreatedAt, broadcast.UpdatedAt)
	if err != nil {
		return fmt.Errorf("failed to create broadcast: %w", err)
	}
	return nil
}

// getBroadcastQuery reads one broadcast. A deleted one exists for its web version only.
const getBroadcastQuery = `SELECT ` + broadcastColumns + ` FROM broadcasts WHERE id = $1 AND workspace_id = $2 AND deleted_at IS NULL`

// GetBroadcast retrieves a broadcast by ID
func (r *broadcastRepository) GetBroadcast(ctx context.Context, workspaceID, id string) (*domain.Broadcast, error) {
	// Get the workspace database connection
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to get workspace connection: %w", err)
	}

	row := workspaceDB.QueryRowContext(ctx, getBroadcastQuery, id, workspaceID)

	broadcast, err := scanBroadcast(row)
	if err == sql.ErrNoRows {
		return nil, &domain.ErrBroadcastNotFound{ID: id}
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get broadcast: %w", err)
	}

	return broadcast, nil
}

// broadcastListWhere builds the WHERE clause of broadcasts.list and its arguments,
// numbering its own placeholders. withStatus false leaves the status filter out, for the
// status counts.
func broadcastListWhere(params domain.ListBroadcastsParams, withStatus bool) (string, []interface{}) {
	conditions := []string{"workspace_id = $1", "deleted_at IS NULL"}
	args := []interface{}{params.WorkspaceID}
	next := func(value interface{}) string {
		args = append(args, value)
		return fmt.Sprintf("$%d", len(args))
	}

	// Status filter: prefer the multi-status list, falling back to the single
	// Status field for backward compatibility.
	if withStatus {
		if len(params.Statuses) > 0 {
			placeholders := make([]string, len(params.Statuses))
			for i, status := range params.Statuses {
				placeholders[i] = next(status)
			}
			conditions = append(conditions, fmt.Sprintf("status IN (%s)", strings.Join(placeholders, ", ")))
		} else if params.Status != "" {
			conditions = append(conditions, "status = "+next(params.Status))
		}
	}

	// Search filter: case-insensitive substring match on the broadcast name.
	if params.Search != "" {
		conditions = append(conditions, "name ILIKE "+next("%"+escapeLikePattern(params.Search)+"%"))
	}

	// A broadcast that never started has a NULL started_at, which this leaves out.
	if params.StartedAfter != nil {
		conditions = append(conditions, "started_at >= "+next(params.StartedAfter.UTC()))
	}

	return strings.Join(conditions, " AND "), args
}

// ListBroadcastsTx retrieves a list of broadcasts within a transaction
func (r *broadcastRepository) ListBroadcastsTx(ctx context.Context, tx *sql.Tx, params domain.ListBroadcastsParams) (*domain.BroadcastListResponse, error) {
	whereClause, args := broadcastListWhere(params, true)
	argIdx := len(args) + 1

	// First count total records that match the criteria
	countQuery := "SELECT COUNT(*) FROM broadcasts WHERE " + whereClause

	var totalCount int
	err := tx.QueryRowContext(ctx, countQuery, args...).Scan(&totalCount)
	if err != nil {
		return nil, fmt.Errorf("failed to count broadcasts: %w", err)
	}

	// The status counts run before the data query: lib/pq refuses a query on the
	// transaction while another query's rows are open.
	var statusCounts map[domain.BroadcastStatus]int
	if params.WithStatusCounts {
		if statusCounts, err = countBroadcastsByStatus(ctx, tx, params); err != nil {
			return nil, err
		}
	}

	// Then query paginated data using the same filters plus pagination. The ID breaks
	// ties of created_at, so an offset always lands on the same broadcast.
	dataQuery := fmt.Sprintf(
		"SELECT %s FROM broadcasts WHERE %s ORDER BY created_at DESC, id DESC LIMIT $%d OFFSET $%d",
		broadcastColumns, whereClause, argIdx, argIdx+1,
	)
	dataArgs := append(append([]interface{}{}, args...), params.Limit, params.Offset)

	rows, err := tx.QueryContext(ctx, dataQuery, dataArgs...)
	if err != nil {
		return nil, fmt.Errorf("failed to list broadcasts: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var broadcasts []*domain.Broadcast
	for rows.Next() {
		broadcast, err := scanBroadcast(rows)
		if err != nil {
			return nil, fmt.Errorf("failed to scan broadcast: %w", err)
		}
		broadcasts = append(broadcasts, broadcast)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating broadcast rows: %w", err)
	}

	return &domain.BroadcastListResponse{
		Broadcasts:   broadcasts,
		TotalCount:   totalCount,
		StatusCounts: statusCounts,
	}, nil
}

// countBroadcastsByStatus counts the broadcasts of each status under every list filter but
// the status one, so each status tab shows its own number.
func countBroadcastsByStatus(ctx context.Context, tx *sql.Tx, params domain.ListBroadcastsParams) (map[domain.BroadcastStatus]int, error) {
	whereClause, args := broadcastListWhere(params, false)
	rows, err := tx.QueryContext(ctx, "SELECT status, COUNT(*) FROM broadcasts WHERE "+whereClause+" GROUP BY status", args...)
	if err != nil {
		return nil, fmt.Errorf("failed to count broadcasts by status: %w", err)
	}
	defer func() { _ = rows.Close() }()

	counts := map[domain.BroadcastStatus]int{}
	for rows.Next() {
		var status domain.BroadcastStatus
		var n int
		if err := rows.Scan(&status, &n); err != nil {
			return nil, fmt.Errorf("failed to scan broadcast status count: %w", err)
		}
		counts[status] = n
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to read broadcast status counts: %w", err)
	}
	return counts, nil
}

// ListBroadcasts retrieves a list of broadcasts
func (r *broadcastRepository) ListBroadcasts(ctx context.Context, params domain.ListBroadcastsParams) (*domain.BroadcastListResponse, error) {
	// Get the workspace database connection
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, params.WorkspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to get workspace connection: %w", err)
	}

	// Begin a transaction
	tx, err := workspaceDB.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to begin transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// Use the transaction-aware method
	result, err := r.ListBroadcastsTx(ctx, tx, params)
	if err != nil {
		return nil, err
	}

	// Commit the transaction
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("failed to commit transaction: %w", err)
	}

	return result, nil
}

// scanBroadcast reads broadcastColumns.
func scanBroadcast(scanner interface {
	Scan(dest ...interface{}) error
}) (*domain.Broadcast, error) {
	broadcast := &domain.Broadcast{}
	var winningTemplate, winnerOrigin, pauseCause, pauseReason, failureReason, trackingMode sql.NullString
	var dataFeed domain.DataFeedSettings

	err := scanner.Scan(
		&broadcast.ID, &broadcast.WorkspaceID, &broadcast.Name, &broadcast.Status, &broadcast.Commercial, &broadcast.Audience,
		&broadcast.ScheduledAt, &broadcast.TestSettings, &broadcast.UTMParameters, &broadcast.Metadata,
		&broadcast.ABPhase, &winningTemplate, &winnerOrigin, &broadcast.TestSentAt, &broadcast.WinnerSentAt, &broadcast.TestPausedSeconds, &broadcast.AudienceTotal,
		&broadcast.CreatedAt, &broadcast.UpdatedAt, &broadcast.StartedAt, &broadcast.CompletedAt, &broadcast.CancelledAt, &broadcast.PausedAt,
		&pauseCause, &pauseReason, &broadcast.FailedAt, &failureReason,
		&dataFeed, &trackingMode,
	)
	if err != nil {
		return nil, err
	}

	if winningTemplate.Valid {
		broadcast.WinningTemplate = &winningTemplate.String
	}
	if pauseReason.Valid {
		broadcast.PauseReason = &pauseReason.String
	}
	broadcast.WinnerSelectionOrigin = domain.BroadcastWinnerOrigin(winnerOrigin.String)
	broadcast.PauseCause = domain.BroadcastPauseCause(pauseCause.String)
	broadcast.FailureReason = domain.BroadcastFailureReason(failureReason.String)
	broadcast.TrackingMode = trackingMode.String

	// Set DataFeed pointer if it has any data
	if dataFeed.GlobalFeed != nil || dataFeed.RecipientFeed != nil || len(dataFeed.GlobalFeedData) > 0 || dataFeed.GlobalFeedFetchedAt != nil {
		broadcast.DataFeed = &dataFeed
	}
	broadcast.FillPreviousFields()
	return broadcast, nil
}
