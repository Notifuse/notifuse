package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/Notifuse/notifuse/internal/domain"
)

// sweepCandidatesSQL finds the requests nobody will send: their deadline passed, or their
// attempt died and no other one may follow. It locks nothing: each one is read again.
const sweepCandidatesSQL = `(SELECT id FROM send_requests
		WHERE status IN ('queued', 'retry') AND expires_at <= statement_timestamp() LIMIT $1)
	UNION ALL
	(SELECT q.id FROM send_requests q
		WHERE q.status = 'claimed' AND q.lease_until <= statement_timestamp()
			AND (q.expires_at <= statement_timestamp() OR q.attempts >= q.max_attempts
				OR EXISTS (SELECT 1 FROM message_history m WHERE m.id = q.id AND m.status = 'sent')) LIMIT $1)
	LIMIT $1`

// SweepCandidates returns up to limit requests to look at.
func (r *SendingRepository) SweepCandidates(ctx context.Context, workspaceID string, limit int) ([]string, error) {
	var ids []string
	err := r.inTx(ctx, workspaceID, false, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, sweepCandidatesSQL, limit)
		if err != nil {
			return fmt.Errorf("failed to find the requests to sweep: %w", err)
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return fmt.Errorf("failed to find the requests to sweep: %w", err)
			}
			ids = append(ids, id)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return ids, nil
}

// SweepRequest reads a request again, under lock, and writes what decide answers.
func (r *SendingRepository) SweepRequest(ctx context.Context, workspaceID, requestID string, decide func(domain.SendSweepState) domain.SendSweepVerdict) error {
	return r.inTx(ctx, workspaceID, false, func(tx *sql.Tx) error {
		// The contact is locked first, so its id is read before, without a lock.
		var contactID sql.NullString
		err := tx.QueryRowContext(ctx, `SELECT contact_id FROM send_requests WHERE id = $1`, requestID).Scan(&contactID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil // concluded meanwhile
		}
		if err != nil {
			return fmt.Errorf("failed to read the request: %w", err)
		}
		contact, err := lockSendContact(ctx, tx, contactID.String)
		if err != nil {
			return err
		}
		message, err := lockSendTrace(ctx, tx, requestID)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `SELECT 1 FROM send_requests WHERE id = $1 FOR UPDATE`, requestID); err != nil {
			return fmt.Errorf("failed to lock the request: %w", err)
		}
		state := domain.SendSweepState{MessageStatus: domain.MessageStatus(message.String)}
		var leaseUntil sql.NullTime
		err = tx.QueryRowContext(ctx, `SELECT clock_timestamp(), status, lease_until, expires_at, attempts, max_attempts FROM send_requests WHERE id = $1`,
			requestID).Scan(&state.Now, &state.Status, &leaseUntil, &state.ExpiresAt, &state.Attempts, &state.MaxAttempts)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("failed to read the request: %w", err)
		}
		state.LeaseUntil = leaseUntil.Time

		verdict := decide(state)
		switch {
		case verdict.Conclusion != nil:
			return writeNotSent(ctx, tx, requestID, contactID.String, uuid.New().String(), contact.Valid, *verdict.Conclusion)
		case verdict.Delete:
			return deleteRequest(ctx, tx, requestID, contact.Valid && state.MessageStatus == domain.MessageStatusFailed)
		}
		return nil
	})
}
