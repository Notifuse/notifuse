package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/lib/pq"

	"github.com/Notifuse/notifuse/internal/database/schema"
	"github.com/Notifuse/notifuse/internal/domain"
)

// companyBackgroundDeadlockAttempts is how many times an attempt's transaction runs when it
// keeps ending in a deadlock.
const companyBackgroundDeadlockAttempts = 3

// companyBackgroundMinStart is the least time left before the attempt's deadline for a
// transaction to start.
const companyBackgroundMinStart = 100 * time.Millisecond

type companyBackgroundRepository struct {
	workspaceRepo domain.WorkspaceRepository
}

// NewCompanyBackgroundRepository returns the PostgreSQL repository of the background work on
// companies.
func NewCompanyBackgroundRepository(workspaceRepo domain.WorkspaceRepository) domain.CompanyBackgroundRepository {
	return &companyBackgroundRepository{workspaceRepo: workspaceRepo}
}

var _ domain.CompanyBackgroundRepository = (*companyBackgroundRepository)(nil)

// canStart reports whether a transaction may start: the context is alive and has at least
// companyBackgroundMinStart left.
func canStart(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < companyBackgroundMinStart {
		return domain.ErrCompanyBackgroundTooLate
	}
	return nil
}

// beginCompanyBackground opens a background transaction: the deferred link triggers record
// nothing in it, and the server ends any statement after statementTimeout.
func beginCompanyBackground(ctx context.Context, db *sql.DB, statementTimeout time.Duration) (*sql.Tx, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `SELECT set_config($1, 'on', true), set_config('statement_timeout', $2, true)`,
		schema.CompanyDeleteGUC, fmt.Sprintf("%dms", statementTimeout.Milliseconds())); err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	return tx, nil
}

func (r *companyBackgroundRepository) RunCompanyDeletionAttempt(ctx context.Context, workspaceID string, after *domain.CompanyDeletionCursor, skip []string, statementTimeout time.Duration) (domain.CompanyDeletionAttempt, error) {
	result := domain.CompanyDeletionAttempt{Outcome: domain.CompanyBackgroundAbandoned}
	db, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return result, fmt.Errorf("failed to get workspace connection: %w", err)
	}
	if skip == nil {
		skip = []string{}
	}

	var lastErr error
	for i := 0; i < companyBackgroundDeadlockAttempts; i++ {
		if err := canStart(ctx); err != nil {
			return result, err
		}
		batch, err := r.deleteBatchOnce(ctx, db, after, skip, statementTimeout)
		if batch.Tried != nil {
			result.Tried = batch.Tried
		}
		if err == nil {
			if batch.Outcome == domain.CompanyBackgroundEmpty {
				result.Outcome = domain.CompanyBackgroundEmpty
				return result, nil
			}
			result.Outcome = domain.CompanyBackgroundDone
			result.LinksRemoved = batch.LinksRemoved
			if batch.LinksRemoved > 0 {
				return result, nil
			}
			// No link left: the end step, in the same attempt, if its deadline allows it.
			return r.finalizeAttempt(ctx, db, result, statementTimeout)
		}
		lastErr = err
		if ctx.Err() != nil || !isDeadlock(err) {
			return result, err
		}
	}
	return result, lastErr
}

// finalizeAttempt runs the end step of an attempt whose batch found no link left. Like the
// batch, it starts only with companyBackgroundMinStart left and runs again on a deadlock, up
// to three times. A finalize that does not finish abandons the attempt, so that the company is
// skipped for the rest of the pass; the empty batch is committed and the end step is tried
// again in a later pass.
func (r *companyBackgroundRepository) finalizeAttempt(ctx context.Context, db *sql.DB, result domain.CompanyDeletionAttempt, statementTimeout time.Duration) (domain.CompanyDeletionAttempt, error) {
	companyID := result.Tried.ID
	var err error
	for i := 0; i < companyBackgroundDeadlockAttempts; i++ {
		if startErr := canStart(ctx); startErr != nil {
			result.Outcome = domain.CompanyBackgroundAbandoned
			return result, startErr
		}
		companyDeletionBeforeFinalize(ctx, companyID)
		var finalized bool
		finalized, err = r.finalize(ctx, db, companyID, statementTimeout)
		if err == nil {
			result.Outcome = domain.CompanyBackgroundDone
			result.Finalized = finalized
			return result, nil
		}
		if ctx.Err() != nil || !isDeadlock(err) {
			break
		}
	}
	result.Outcome = domain.CompanyBackgroundAbandoned
	return result, fmt.Errorf("failed to finalize the deletion of company %s: %w", companyID, err)
}

const companyDeletionPickSQL = `SELECT id, deleting_at FROM companies
	WHERE deleting_at IS NOT NULL AND NOT (id = ANY($1::text[])) %s
	ORDER BY deleting_at, id LIMIT 1 FOR NO KEY UPDATE SKIP LOCKED`

// deleteBatchOnce runs one transaction of a deletion attempt: it takes a company and removes
// a batch of its links. A company with no link left is committed as is (LinksRemoved 0).
func (r *companyBackgroundRepository) deleteBatchOnce(ctx context.Context, db *sql.DB, after *domain.CompanyDeletionCursor, skip []string, statementTimeout time.Duration) (domain.CompanyDeletionAttempt, error) {
	var out domain.CompanyDeletionAttempt
	tx, err := beginCompanyBackground(ctx, db, statementTimeout)
	if err != nil {
		return out, fmt.Errorf("failed to begin the deletion batch: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var picked domain.CompanyDeletionCursor
	pick := func(cond string, args ...any) error {
		return tx.QueryRowContext(ctx, fmt.Sprintf(companyDeletionPickSQL, cond), append([]any{pq.Array(skip)}, args...)...).
			Scan(&picked.ID, &picked.DeletingAt)
	}
	if after != nil {
		err = pick(`AND (deleting_at, id) > ($2::timestamptz, $3)`, after.DeletingAt, after.ID)
		if errors.Is(err, sql.ErrNoRows) {
			err = pick("")
		}
	} else {
		err = pick("")
	}
	if errors.Is(err, sql.ErrNoRows) {
		out.Outcome = domain.CompanyBackgroundEmpty
		return out, nil
	}
	if err != nil {
		return out, fmt.Errorf("failed to pick a company being deleted: %w", err)
	}
	out.Tried = &picked

	rows, err := tx.QueryContext(ctx, `SELECT contact_id::text FROM contact_companies WHERE company_id = $1 ORDER BY contact_id LIMIT $2`,
		picked.ID, domain.CompanyDeleteBatchSize)
	if err != nil {
		return out, fmt.Errorf("failed to read the company's links: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return out, err
		}
		ids = append(ids, id)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("failed to read the company's links: %w", err)
	}
	companyDeletionAfterLinkRead(ctx, picked.ID, ids)

	if len(ids) > 0 {
		// The contacts in id order, as every writer of several contacts takes them, then the
		// links and the queue rows of those whose link was really removed.
		if _, err := tx.ExecContext(ctx, `SELECT id FROM contacts WHERE id = ANY($1::uuid[]) ORDER BY id FOR NO KEY UPDATE`, pq.Array(ids)); err != nil {
			return out, fmt.Errorf("failed to lock the batch's contacts: %w", err)
		}
		res, err := tx.ExecContext(ctx, `WITH d AS (
				DELETE FROM contact_companies WHERE company_id = $1 AND contact_id = ANY($2::uuid[]) RETURNING contact_id
			)
			INSERT INTO contact_segment_queue (contact_id, queued_at)
			SELECT contact_id, CURRENT_TIMESTAMP FROM d ORDER BY contact_id
			ON CONFLICT (contact_id) DO UPDATE SET queued_at = EXCLUDED.queued_at`, picked.ID, pq.Array(ids))
		if err != nil {
			return out, fmt.Errorf("failed to remove the company's links: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return out, err
		}
		out.LinksRemoved = int(n)
	}
	if err := tx.Commit(); err != nil {
		return out, fmt.Errorf("failed to commit the deletion batch: %w", err)
	}
	out.Outcome = domain.CompanyBackgroundDone
	return out, nil
}

// finalize deletes the company's row once it has no link left. It does nothing when another
// worker deleted it first, or when a link remains.
func (r *companyBackgroundRepository) finalize(ctx context.Context, db *sql.DB, companyID string, statementTimeout time.Duration) (bool, error) {
	tx, err := beginCompanyBackground(ctx, db, statementTimeout)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	var id string
	err = tx.QueryRowContext(ctx, `SELECT id FROM companies WHERE id = $1 AND deleting_at IS NOT NULL FOR UPDATE`, companyID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var linked bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM contact_companies WHERE company_id = $1)`, companyID).Scan(&linked); err != nil {
		return false, err
	}
	if linked {
		return false, tx.Commit()
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM companies WHERE id = $1`, companyID); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}
