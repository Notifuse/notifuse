package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/lib/pq"

	"github.com/Notifuse/notifuse/internal/domain"
)

// segmentRepository implements domain.SegmentRepository for PostgreSQL
type segmentRepository struct {
	workspaceRepo domain.WorkspaceRepository
}

// NewSegmentRepository creates a new PostgreSQL segment repository
func NewSegmentRepository(workspaceRepo domain.WorkspaceRepository) domain.SegmentRepository {
	return &segmentRepository{
		workspaceRepo: workspaceRepo,
	}
}

// WithTransaction executes a function within a transaction
func (r *segmentRepository) WithTransaction(ctx context.Context, workspaceID string, fn func(*sql.Tx) error) error {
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

// CreateSegment persists a new segment
func (r *segmentRepository) CreateSegment(ctx context.Context, workspaceID string, segment *domain.Segment) error {
	// Get the workspace database connection
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to get workspace connection: %w", err)
	}

	// Set timestamps
	now := time.Now().UTC()
	segment.DBCreatedAt = now
	segment.DBUpdatedAt = now

	query := `
		INSERT INTO segments (
			id, name, color, tree, timezone, version, status,
			generated_sql, generated_args, recompute_after, db_created_at, db_updated_at
		) VALUES (
			$1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12
		)
	`

	// Convert Tree to MapOfAny for database storage
	treeMap, err := segment.Tree.ToMapOfAny()
	if err != nil {
		return fmt.Errorf("failed to convert tree to map: %w", err)
	}

	_, err = workspaceDB.ExecContext(ctx, query,
		segment.ID,
		segment.Name,
		segment.Color,
		treeMap,
		segment.Timezone,
		segment.Version,
		segment.Status,
		segment.GeneratedSQL,
		segment.GeneratedArgs,
		segment.RecomputeAfter,
		segment.DBCreatedAt,
		segment.DBUpdatedAt,
	)

	if err != nil {
		// The primary key is the only unique constraint, and a deleted segment keeps its row
		// and its ID. Match the SQLSTATE, never the message, which PostgreSQL translates.
		var pqErr *pq.Error
		if errors.As(err, &pqErr) && pqErr.Code == "23505" {
			return domain.NewAlreadyExistsError("segment", segment.ID, isSegmentDeleted(ctx, workspaceDB, segment.ID))
		}
		return fmt.Errorf("failed to create segment: %w", err)
	}

	return nil
}

// isSegmentDeleted reports whether the segment holding an ID is deleted. It only refines the
// error of a create that already failed, so a lookup error answers false: the caller still
// learns the ID is taken.
func isSegmentDeleted(ctx context.Context, db *sql.DB, id string) bool {
	var deleted bool
	err := db.QueryRowContext(ctx, `SELECT status = 'deleted' FROM segments WHERE id = $1`, id).Scan(&deleted)
	return err == nil && deleted
}

// GetSegmentByID retrieves a segment by its ID
func (r *segmentRepository) GetSegmentByID(ctx context.Context, workspaceID string, id string) (*domain.Segment, error) {
	// Get the workspace database connection
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to get workspace connection: %w", err)
	}

	query := `
		SELECT 
			s.id, s.name, s.color, s.tree, s.timezone, s.version, s.status,
			s.generated_sql, s.generated_args, s.recompute_after, s.db_created_at, s.db_updated_at,
			COALESCE(COUNT(cs.contact_id), 0) as users_count,
			s.last_error, s.last_error_at
		FROM segments s
		LEFT JOIN contact_segments cs ON s.id = cs.segment_id AND s.version = cs.version
		WHERE s.id = $1
		GROUP BY s.id, s.name, s.color, s.tree, s.timezone, s.version, s.status,
			s.generated_sql, s.generated_args, s.recompute_after, s.db_created_at, s.db_updated_at
	`

	row := workspaceDB.QueryRowContext(ctx, query, id)

	segment, err := domain.ScanSegment(row)
	if err == sql.ErrNoRows {
		return nil, &domain.ErrSegmentNotFound{Message: fmt.Sprintf("segment not found: %s", id)}
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get segment: %w", err)
	}

	return segment, nil
}

// GetSegments retrieves all segments for a workspace
func (r *segmentRepository) GetSegments(ctx context.Context, workspaceID string, withCount bool) ([]*domain.Segment, error) {
	// Get the workspace database connection
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to get workspace connection: %w", err)
	}

	var query string
	if withCount {
		// Include contact counts with JOIN (more expensive)
		query = `
			SELECT 
				s.id, s.name, s.color, s.tree, s.timezone, s.version, s.status,
				s.generated_sql, s.generated_args, s.recompute_after, s.db_created_at, s.db_updated_at,
				COALESCE(COUNT(cs.contact_id), 0) as users_count,
			s.last_error, s.last_error_at
			FROM segments s
			LEFT JOIN contact_segments cs ON s.id = cs.segment_id AND s.version = cs.version
			WHERE s.status != 'deleted'
			GROUP BY s.id, s.name, s.color, s.tree, s.timezone, s.version, s.status,
				s.generated_sql, s.generated_args, s.recompute_after, s.db_created_at, s.db_updated_at
			ORDER BY s.db_created_at DESC
		`
	} else {
		// Skip contact counts for better performance
		query = `
			SELECT 
				s.id, s.name, s.color, s.tree, s.timezone, s.version, s.status,
				s.generated_sql, s.generated_args, s.recompute_after, s.db_created_at, s.db_updated_at,
				0 as users_count,
			s.last_error, s.last_error_at
			FROM segments s
			WHERE s.status != 'deleted'
			ORDER BY s.db_created_at DESC
		`
	}

	rows, err := workspaceDB.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("failed to query segments: %w", err)
	}
	defer func() { _ = rows.Close() }()

	segments := make([]*domain.Segment, 0)
	for rows.Next() {
		segment, err := domain.ScanSegment(rows)
		if err != nil {
			return nil, fmt.Errorf("failed to scan segment: %w", err)
		}
		segments = append(segments, segment)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating segments: %w", err)
	}

	return segments, nil
}

// UpdateSegment updates an existing segment.
//
// The last error is never written from the struct: a snapshot read before a build recorded one
// would otherwise erase it. It is cleared when the version moves (the tree changed, or a rebuild
// was asked for), since it described the query of the previous version, and kept otherwise. Every
// update through the API carries a tree and bumps the version, so through the API it is always
// cleared; the keep branch only serves a direct repository caller. In SET, version on the
// right-hand side is the stored one.
func (r *segmentRepository) UpdateSegment(ctx context.Context, workspaceID string, segment *domain.Segment) error {
	// Get the workspace database connection
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to get workspace connection: %w", err)
	}

	// Update timestamp
	segment.DBUpdatedAt = time.Now().UTC()

	query := `
		UPDATE segments
		SET 
			name = $2,
			color = $3,
			tree = $4,
			timezone = $5,
			version = $6,
			status = $7,
			generated_sql = $8,
			generated_args = $9,
			recompute_after = $10,
			db_updated_at = $11,
			last_error = CASE WHEN version <> $6 THEN NULL ELSE last_error END,
			last_error_at = CASE WHEN version <> $6 THEN NULL ELSE last_error_at END
		WHERE id = $1
	`

	// Convert Tree to MapOfAny for database storage
	treeMap, err := segment.Tree.ToMapOfAny()
	if err != nil {
		return fmt.Errorf("failed to convert tree to map: %w", err)
	}

	result, err := workspaceDB.ExecContext(ctx, query,
		segment.ID,
		segment.Name,
		segment.Color,
		treeMap,
		segment.Timezone,
		segment.Version,
		segment.Status,
		segment.GeneratedSQL,
		segment.GeneratedArgs,
		segment.RecomputeAfter,
		segment.DBUpdatedAt,
	)

	if err != nil {
		return fmt.Errorf("failed to update segment: %w", err)
	}

	rows, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to get rows affected: %w", err)
	}

	if rows == 0 {
		return &domain.ErrSegmentNotFound{Message: fmt.Sprintf("segment not found: %s", segment.ID)}
	}

	return nil
}

// DeleteSegment soft deletes a segment by setting status to 'deleted'
func (r *segmentRepository) DeleteSegment(ctx context.Context, workspaceID string, id string) error {
	// Get the workspace database connection
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to get workspace connection: %w", err)
	}

	query := `
		UPDATE segments
		SET status = 'deleted', db_updated_at = $2
		WHERE id = $1
	`

	result, err := workspaceDB.ExecContext(ctx, query, id, time.Now().UTC())
	if err != nil {
		return fmt.Errorf("failed to delete segment: %w", err)
	}

	rows, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to get rows affected: %w", err)
	}

	if rows == 0 {
		return &domain.ErrSegmentNotFound{Message: fmt.Sprintf("segment not found: %s", id)}
	}

	// Delete all contact_segments entries for this segment
	deleteContactSegmentsQuery := `DELETE FROM contact_segments WHERE segment_id = $1`
	_, err = workspaceDB.ExecContext(ctx, deleteContactSegmentsQuery, id)
	if err != nil {
		return fmt.Errorf("failed to delete contact_segments for segment: %w", err)
	}

	return nil
}

// AddContactToSegment adds a contact to a segment, or refreshes an existing membership.
//
// The version never moves back: a queue pass that read the segment before a rebuild bumped its
// version would otherwise rewrite, at the old version, a row the rebuild had already written at
// the new one, and the rebuild's RemoveOldMemberships would then delete a contact that matches.
//
// The row is written from the contact itself, locked FOR KEY SHARE: a contact deleted since the
// caller read it gets no membership, and a deletion running beside is waited for, so no
// membership is written behind it (contact_segments has no foreign key to contacts).
func (r *segmentRepository) AddContactToSegment(ctx context.Context, workspaceID string, contactID string, segmentID string, version int64) error {
	// Get the workspace database connection
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to get workspace connection: %w", err)
	}

	query := `
		INSERT INTO contact_segments (contact_id, segment_id, version, matched_at, computed_at)
		SELECT c.id, $2, $3, $4, $5 FROM contacts c WHERE c.id = $1::uuid FOR KEY SHARE
		ON CONFLICT (contact_id, segment_id)
		DO UPDATE SET version = GREATEST(contact_segments.version, EXCLUDED.version), computed_at = $5
	`

	now := time.Now().UTC()
	_, err = workspaceDB.ExecContext(ctx, query, contactID, segmentID, version, now, now)
	if err != nil {
		return fmt.Errorf("failed to add contact to segment: %w", err)
	}

	return nil
}

// DeleteForEmail removes every segment membership of a contact, designated by its id or by the
// email it holds.
//
// ORDERING: this fires contact_segment_changes_trigger, which is AFTER INSERT OR
// DELETE and whose DELETE branch INSERTs a `segment.left` row into
// contact_timeline for the contact. Running it after the timeline purge would
// therefore put the deleted contact straight back on the timeline. It has to run
// before — see ContactService.DeleteContact.
func (r *segmentRepository) DeleteForEmail(ctx context.Context, workspaceID string, contact string) error {
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to get workspace connection: %w", err)
	}

	if _, err = workspaceDB.ExecContext(ctx,
		`DELETE FROM contact_segments WHERE contact_id = `+contactIDOf(contact, "$1"), contact); err != nil {
		return fmt.Errorf("failed to delete contact segments: %w", err)
	}
	return nil
}

// RemoveContactFromSegment removes a contact from a segment
func (r *segmentRepository) RemoveContactFromSegment(ctx context.Context, workspaceID string, contactID string, segmentID string) error {
	// Get the workspace database connection
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to get workspace connection: %w", err)
	}

	query := `DELETE FROM contact_segments WHERE contact_id = $1::uuid AND segment_id = $2`

	_, err = workspaceDB.ExecContext(ctx, query, contactID, segmentID)
	if err != nil {
		return fmt.Errorf("failed to remove contact from segment: %w", err)
	}

	return nil
}

// RemoveOldMemberships removes contact_segment records with old versions
func (r *segmentRepository) RemoveOldMemberships(ctx context.Context, workspaceID string, segmentID string, currentVersion int64) error {
	// Get the workspace database connection
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to get workspace connection: %w", err)
	}

	query := `DELETE FROM contact_segments WHERE segment_id = $1 AND version < $2`

	_, err = workspaceDB.ExecContext(ctx, query, segmentID, currentVersion)
	if err != nil {
		return fmt.Errorf("failed to remove old memberships: %w", err)
	}

	return nil
}

// GetContactSegments retrieves all segments a contact belongs to, without their last error
func (r *segmentRepository) GetContactSegments(ctx context.Context, workspaceID string, contact string) ([]*domain.Segment, error) {
	// Get the workspace database connection
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to get workspace connection: %w", err)
	}

	query := `
		SELECT 
			s.id, s.name, s.color, s.tree, s.timezone, s.version, s.status,
			s.generated_sql, s.generated_args, s.recompute_after, s.db_created_at, s.db_updated_at,
			0 as users_count,
			s.last_error, s.last_error_at
		FROM segments s
		INNER JOIN contact_segments cs ON s.id = cs.segment_id AND s.version = cs.version
		WHERE cs.contact_id = ` + contactIDOf(contact, "$1") + ` AND s.status = 'active'
		ORDER BY s.name ASC
	`

	rows, err := workspaceDB.QueryContext(ctx, query, contact)
	if err != nil {
		return nil, fmt.Errorf("failed to query contact segments: %w", err)
	}
	defer func() { _ = rows.Close() }()

	segments := make([]*domain.Segment, 0)
	for rows.Next() {
		segment, err := domain.ScanSegment(rows)
		if err != nil {
			return nil, fmt.Errorf("failed to scan segment: %w", err)
		}
		// A contact's segments never carry the last error: it may name another contact.
		segment.LastError = nil
		segment.LastErrorAt = nil
		segments = append(segments, segment)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating contact segments: %w", err)
	}

	return segments, nil
}

// GetSegmentContactCount gets the count of contacts in a segment
func (r *segmentRepository) GetSegmentContactCount(ctx context.Context, workspaceID string, segmentID string) (int, error) {
	// Get the workspace database connection
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return 0, fmt.Errorf("failed to get workspace connection: %w", err)
	}

	query := `SELECT COUNT(*) FROM contact_segments WHERE segment_id = $1`

	var count int
	err = workspaceDB.QueryRowContext(ctx, query, segmentID).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("failed to get segment contact count: %w", err)
	}

	return count, nil
}

// trailingColumnScanner adapts a row that carries the contact columns followed by
// extra columns to domain.ScanContact, which scans the contact columns and nothing
// else. Appending the extra destinations keeps the contact column list defined in
// exactly one place (contactColumns) instead of a second hand-written scan here
// that would silently mis-map the day a contact column is added.
type trailingColumnScanner struct {
	scanner interface {
		Scan(dest ...interface{}) error
	}
	extra []interface{}
}

func (s trailingColumnScanner) Scan(dest ...interface{}) error {
	return s.scanner.Scan(append(dest, s.extra...)...)
}

// GetSegmentContactDetails retrieves segment members joined to their contact
// records, most recently joined first.
//
// matched_at is the moment the contact entered the segment, so ordering on it
// answers "who joined this segment lately" — which the email-only listing cannot,
// having no timestamp to sort on at all. The contact's email breaks ties because a segment build
// stamps every member it inserts with the same matched_at, and without a tiebreaker
// PostgreSQL is free to return those rows in a different order per page, which
// silently duplicates and drops contacts across a limit/offset walk.
func (r *segmentRepository) GetSegmentContactDetails(ctx context.Context, workspaceID string, segmentID string, limit, offset int) ([]*domain.SegmentContactDetail, error) {
	// Get the workspace database connection
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to get workspace connection: %w", err)
	}

	// An inner join: a membership whose contact was deleted is not a contact anyone
	// can act on, so it is dropped rather than returned as a hollow record.
	query := fmt.Sprintf(`
		SELECT %s, cs.matched_at
		FROM contact_segments cs
		JOIN contacts c ON c.id = cs.contact_id
		WHERE cs.segment_id = $1
		ORDER BY cs.matched_at DESC, c.email ASC, c.id ASC
		LIMIT $2 OFFSET $3
	`, strings.Join(contactColumnsWithPrefix("c"), ", "))

	rows, err := workspaceDB.QueryContext(ctx, query, segmentID, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("failed to query segment contact details: %w", err)
	}
	defer func() { _ = rows.Close() }()

	details := []*domain.SegmentContactDetail{}
	for rows.Next() {
		var matchedAt time.Time
		contact, err := domain.ScanContact(trailingColumnScanner{
			scanner: rows,
			extra:   []interface{}{&matchedAt},
		})
		if err != nil {
			return nil, fmt.Errorf("failed to scan segment contact detail: %w", err)
		}

		details = append(details, &domain.SegmentContactDetail{
			Contact:   contact,
			MatchedAt: matchedAt,
		})
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating segment contact details: %w", err)
	}

	return details, nil
}

// PreviewSegment executes a segment query and returns the count of matching contacts
func (r *segmentRepository) PreviewSegment(ctx context.Context, workspaceID string, sqlQuery string, args []interface{}, limit int) (int, error) {
	// Get the workspace database connection
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return 0, fmt.Errorf("failed to get workspace connection: %w", err)
	}

	// Get the total count (emails not fetched for privacy/performance)
	countQuery := fmt.Sprintf("SELECT COUNT(*) FROM (%s) AS segment_results", sqlQuery)
	var totalCount int
	err = workspaceDB.QueryRowContext(ctx, countQuery, args...).Scan(&totalCount)
	if err != nil {
		return 0, fmt.Errorf("failed to execute preview count query: %w", err)
	}

	return totalCount, nil
}

// GetSegmentsDueForRecompute retrieves segments that need recomputation (recompute_after <= now)
func (r *segmentRepository) GetSegmentsDueForRecompute(ctx context.Context, workspaceID string, limit int) ([]*domain.Segment, error) {
	// Get the workspace database connection
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to get workspace connection: %w", err)
	}

	query := `
		SELECT 
			s.id, s.name, s.color, s.tree, s.timezone, s.version, s.status,
			s.generated_sql, s.generated_args, s.recompute_after, s.db_created_at, s.db_updated_at,
			0 as users_count,
			s.last_error, s.last_error_at
		FROM segments s
		WHERE s.status = 'active'
			AND s.recompute_after IS NOT NULL
			AND s.recompute_after <= NOW()
		ORDER BY s.recompute_after ASC
		LIMIT $1
	`

	rows, err := workspaceDB.QueryContext(ctx, query, limit)
	if err != nil {
		return nil, fmt.Errorf("failed to query segments due for recompute: %w", err)
	}
	defer func() { _ = rows.Close() }()

	segments := make([]*domain.Segment, 0)
	for rows.Next() {
		segment, err := domain.ScanSegment(rows)
		if err != nil {
			return nil, fmt.Errorf("failed to scan segment: %w", err)
		}
		segments = append(segments, segment)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating segments: %w", err)
	}

	return segments, nil
}

// UpdateRecomputeAfter updates only the recompute_after field for a segment
func (r *segmentRepository) UpdateRecomputeAfter(ctx context.Context, workspaceID string, segmentID string, recomputeAfter *time.Time) error {
	// Get the workspace database connection
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to get workspace connection: %w", err)
	}

	query := `
		UPDATE segments
		SET recompute_after = $2, db_updated_at = $3
		WHERE id = $1
	`

	result, err := workspaceDB.ExecContext(ctx, query, segmentID, recomputeAfter, time.Now().UTC())
	if err != nil {
		return fmt.Errorf("failed to update recompute_after: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to get rows affected: %w", err)
	}

	if rowsAffected == 0 {
		return &domain.ErrSegmentNotFound{Message: fmt.Sprintf("segment not found: %s", segmentID)}
	}

	return nil
}

// StartRecompute moves an active segment at fromVersion to the next version and marks it building,
// in one compare-and-set, so a concurrent edit is never overwritten with a stale snapshot. It
// returns false when the segment is no longer active at fromVersion.
func (r *segmentRepository) StartRecompute(ctx context.Context, workspaceID string, segmentID string, fromVersion int64) (bool, error) {
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return false, fmt.Errorf("failed to get workspace connection: %w", err)
	}

	query := `
		UPDATE segments
		SET version = version + 1, status = 'building', db_updated_at = $3
		WHERE id = $1 AND version = $2 AND status = 'active'
	`

	result, err := workspaceDB.ExecContext(ctx, query, segmentID, fromVersion, time.Now().UTC())
	if err != nil {
		return false, fmt.Errorf("failed to start segment recompute: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("failed to get rows affected: %w", err)
	}

	return rowsAffected == 1, nil
}

// UpdateSegmentStatus sets the status of a segment still at version and not deleted, leaving
// every other column alone. It returns false when the segment moved to another version or was
// deleted.
func (r *segmentRepository) UpdateSegmentStatus(ctx context.Context, workspaceID string, segmentID string, version int64, status string) (bool, error) {
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return false, fmt.Errorf("failed to get workspace connection: %w", err)
	}

	query := `
		UPDATE segments
		SET status = $3, db_updated_at = $4
		WHERE id = $1 AND version = $2 AND status <> 'deleted'
	`

	result, err := workspaceDB.ExecContext(ctx, query, segmentID, version, status, time.Now().UTC())
	if err != nil {
		return false, fmt.Errorf("failed to update segment status: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("failed to get rows affected: %w", err)
	}

	return rowsAffected == 1, nil
}

// lastErrorJSON is the stored form of a segment's last error: its JSON, or NULL for none.
func lastErrorJSON(lastError *domain.SegmentLastError) (interface{}, error) {
	if lastError == nil {
		return nil, nil
	}
	raw, err := json.Marshal(lastError)
	if err != nil {
		return nil, fmt.Errorf("failed to encode segment last error: %w", err)
	}
	return string(raw), nil
}

// ReleaseSegmentWithError sets a segment still at version and not deleted back to active and
// records lastError, dated now, in one write; a nil lastError clears the error and its date. It
// returns false when the segment moved to another version or was deleted.
func (r *segmentRepository) ReleaseSegmentWithError(ctx context.Context, workspaceID string, segmentID string, version int64, lastError *domain.SegmentLastError) (bool, error) {
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return false, fmt.Errorf("failed to get workspace connection: %w", err)
	}

	stored, err := lastErrorJSON(lastError)
	if err != nil {
		return false, err
	}

	query := `
		UPDATE segments
		SET status = 'active',
			last_error = $3::jsonb,
			last_error_at = CASE WHEN $3::jsonb IS NULL THEN NULL ELSE NOW() END,
			db_updated_at = $4
		WHERE id = $1 AND version = $2 AND status <> 'deleted'
	`

	result, err := workspaceDB.ExecContext(ctx, query, segmentID, version, stored, time.Now().UTC())
	if err != nil {
		return false, fmt.Errorf("failed to release segment: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("failed to get rows affected: %w", err)
	}

	return rowsAffected == 1, nil
}

// SetSegmentLastError records lastError, dated now, on a segment still at version, not deleted
// and holding no error: the first error recorded stays until something clears it, so two contacts
// failing in turn do not replace each other's. It returns false when nothing was written.
func (r *segmentRepository) SetSegmentLastError(ctx context.Context, workspaceID string, segmentID string, version int64, lastError *domain.SegmentLastError) (bool, error) {
	if lastError == nil {
		return false, fmt.Errorf("segment last error is required")
	}

	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return false, fmt.Errorf("failed to get workspace connection: %w", err)
	}

	stored, err := lastErrorJSON(lastError)
	if err != nil {
		return false, err
	}

	query := `
		UPDATE segments
		SET last_error = $3::jsonb, last_error_at = NOW()
		WHERE id = $1 AND version = $2 AND status <> 'deleted' AND last_error IS NULL
	`

	result, err := workspaceDB.ExecContext(ctx, query, segmentID, version, stored)
	if err != nil {
		return false, fmt.Errorf("failed to set segment last error: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("failed to get rows affected: %w", err)
	}

	return rowsAffected == 1, nil
}

// ClearSegmentLastErrorForContact clears the error of a segment still at version when the contact
// queue recorded it for the contact that has this id, the one whose value it named. An error from
// a build, or naming another contact, stays. It returns false when nothing was cleared.
func (r *segmentRepository) ClearSegmentLastErrorForContact(ctx context.Context, workspaceID string, segmentID string, version int64, contactID string) (bool, error) {
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return false, fmt.Errorf("failed to get workspace connection: %w", err)
	}

	query := `
		UPDATE segments
		SET last_error = NULL, last_error_at = NULL
		WHERE id = $1 AND version = $2
			AND last_error->>'source' = 'contact_queue' AND last_error->>'contact_id' = $3
	`

	result, err := workspaceDB.ExecContext(ctx, query, segmentID, version, contactID)
	if err != nil {
		return false, fmt.Errorf("failed to clear segment last error: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("failed to get rows affected: %w", err)
	}

	return rowsAffected == 1, nil
}
