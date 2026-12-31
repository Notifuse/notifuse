package repository

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
)

// WorkspaceWorkRepository tells the servers which workspaces have emails to send (table
// workspace_work of the system database).
type WorkspaceWorkRepository struct {
	systemDB *sql.DB
}

// NewWorkspaceWorkRepository returns a WorkspaceWorkRepository.
func NewWorkspaceWorkRepository(systemDB *sql.DB) *WorkspaceWorkRepository {
	return &WorkspaceWorkRepository{systemDB: systemDB}
}

// WorkAdded makes a workspace due now for a role. hint_seq keeps a server that is finishing its
// visit from putting the workspace off.
func (r *WorkspaceWorkRepository) WorkAdded(ctx context.Context, workspaceID string, role domain.SendRole) error {
	column := "general_next_due_at"
	if role == domain.SendRoleTransactional {
		column = "tx_next_due_at"
	}
	_, err := r.systemDB.ExecContext(ctx, `INSERT INTO workspace_work (workspace_id, `+column+`, hint_seq) VALUES ($1, clock_timestamp(), 1)
		ON CONFLICT (workspace_id) DO UPDATE
		SET `+column+` = LEAST(workspace_work.`+column+`, EXCLUDED.`+column+`), hint_seq = workspace_work.hint_seq + 1`, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to announce work: %w", err)
	}
	return nil
}

// DueWorkspaces returns the workspaces with work due, and those nobody looked at for
// staleAfter. It starts from the workspaces: the first announcement of one can be lost.
func (r *WorkspaceWorkRepository) DueWorkspaces(ctx context.Context, staleAfter time.Duration) ([]domain.SendWorkspaceWork, error) {
	rows, err := r.systemDB.QueryContext(ctx, `SELECT w.id, COALESCE(k.hint_seq, -1), clock_timestamp()
		FROM workspaces w LEFT JOIN workspace_work k ON k.workspace_id = w.id
		WHERE k.last_swept_at IS NULL OR k.last_swept_at <= statement_timestamp() - $1::interval
			OR k.tx_next_due_at <= statement_timestamp() OR k.general_next_due_at <= statement_timestamp()
		ORDER BY w.id`, interval(staleAfter))
	if err != nil {
		return nil, fmt.Errorf("failed to list the workspaces with work: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var due []domain.SendWorkspaceWork
	for rows.Next() {
		var work domain.SendWorkspaceWork
		if err := rows.Scan(&work.WorkspaceID, &work.HintSeq, &work.ReadAt); err != nil {
			return nil, fmt.Errorf("failed to scan a workspace with work: %w", err)
		}
		due = append(due, work)
	}
	return due, rows.Err()
}

// SendActivity returns every workspace, and tells which have work due.
func (r *WorkspaceWorkRepository) SendActivity(ctx context.Context) ([]domain.SendWorkspaceActivity, error) {
	rows, err := r.systemDB.QueryContext(ctx, `SELECT w.id, COALESCE(LEAST(k.tx_next_due_at, k.general_next_due_at) <= statement_timestamp(), false)
		FROM workspaces w LEFT JOIN workspace_work k ON k.workspace_id = w.id ORDER BY w.id`)
	if err != nil {
		return nil, fmt.Errorf("failed to list the workspaces: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var workspaces []domain.SendWorkspaceActivity
	for rows.Next() {
		var workspace domain.SendWorkspaceActivity
		if err := rows.Scan(&workspace.WorkspaceID, &workspace.Busy); err != nil {
			return nil, fmt.Errorf("failed to scan a workspace: %w", err)
		}
		workspaces = append(workspaces, workspace)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to list the workspaces: %w", err)
	}
	return workspaces, nil
}

// Settle records that a workspace was looked at, and when it has work again. It writes nothing
// when work was announced since the workspace was read.
func (r *WorkspaceWorkRepository) Settle(ctx context.Context, work domain.SendWorkspaceWork, next domain.SendNextDue) error {
	statement := `UPDATE workspace_work
		SET tx_next_due_at = $2, general_next_due_at = LEAST($3, clock_timestamp() + $5::interval), last_swept_at = $4, hint_seq = hint_seq + 1
		WHERE workspace_id = $1 AND hint_seq = $6`
	within := sql.NullString{String: interval(next.Within), Valid: next.Within > 0}
	args := []interface{}{work.WorkspaceID, next.Transactional, next.General, work.ReadAt, within, work.HintSeq}
	if work.HintSeq < 0 {
		statement = `INSERT INTO workspace_work (workspace_id, tx_next_due_at, general_next_due_at, last_swept_at)
			VALUES ($1, $2, LEAST($3, clock_timestamp() + $5::interval), $4) ON CONFLICT (workspace_id) DO NOTHING`
		args = args[:5]
	}
	if _, err := r.systemDB.ExecContext(ctx, statement, args...); err != nil {
		return fmt.Errorf("failed to settle a workspace: %w", err)
	}
	return nil
}
