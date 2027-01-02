package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/Notifuse/notifuse/internal/service/sending/decision"
)

// copyRetention is how long the copy of an audience is kept once its broadcast is over: a relaunch needs it.
const copyRetention = 7 * 24 * time.Hour

// What decides whether the copy of a broadcast b goes, $1 being copyRetention.
const (
	copyOldSQL = `COALESCE(b.deleted_at <= clock_timestamp() - $1::interval OR b.status IN ('completed', 'cancelled') AND b.completed_at <= clock_timestamp() - $1::interval
		OR b.status = 'failed' AND b.failed_at <= clock_timestamp() - $1::interval, false)`
	copyRunningSQL = `(b.execution_token IS NOT NULL AND b.execution_lease_until > clock_timestamp())`
	copyLeavingSQL = `EXISTS (SELECT 1 FROM send_requests s WHERE s.source_kind = 'broadcast' AND s.source_id = b.id AND s.status = 'claimed' AND s.lease_until > clock_timestamp())`

	// createdEmailSQL tells whether an email of a broadcast b was created. A test of its content is not one,
	// and erasing a contact leaves the history of its email.
	createdEmailSQL = `EXISTS (SELECT 1 FROM message_history m WHERE m.broadcast_id = b.id AND m.source_kind = 'broadcast')`
)

// purgeCopy does the next step of the purge of one copy: those already begun first. It reports how many
// recipients it deleted, and whether there can be another step.
func purgeCopy(ctx context.Context, tx *sql.Tx, limit int) (int64, bool, error) {
	var broadcastID string
	err := tx.QueryRowContext(ctx, `SELECT b.id FROM broadcasts b
		WHERE b.copy_state = 'purging' OR b.copy_state = 'ready' AND `+copyOldSQL+` AND NOT `+copyRunningSQL+` AND NOT `+copyLeavingSQL+`
		ORDER BY b.copy_state = 'purging' DESC, b.id LIMIT 1 FOR UPDATE OF b SKIP LOCKED`, interval(copyRetention)).Scan(&broadcastID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("failed to find a copy to purge: %w", err)
	}
	sendingAfterCopyLock(ctx, broadcastID)
	// Its emails are read once it is locked: no claim nor relaunch can begin any more.
	var at decision.CopyStanding
	err = tx.QueryRowContext(ctx, `SELECT b.status, b.copy_state, b.deleted_at IS NOT NULL, `+copyOldSQL+`, `+copyRunningSQL+`, `+copyLeavingSQL+`, `+createdEmailSQL+`
		FROM broadcasts b WHERE b.id = $2`, interval(copyRetention), broadcastID).
		Scan(&at.Status, &at.Copy, &at.Deleted, &at.Old, &at.Running, &at.Leaving, &at.HasEmails)
	if err != nil {
		return 0, false, fmt.Errorf("failed to read the copy to purge: %w", err)
	}
	switch decision.NextCopyPurge(at) {
	case decision.CopyPurgeForget:
		// Its rows go with those that belong to no departure.
		return 0, true, execOnBroadcast(ctx, tx, `UPDATE broadcasts SET copy_state = 'none', audience_total = 0, relaunch_active = false, relaunch_cursor = NULL WHERE id = $1`, broadcastID)
	case decision.CopyPurgeMark:
		return 0, true, markCopy(ctx, tx, broadcastID)
	case decision.CopyPurgeDelete:
		return deleteCopy(ctx, tx, broadcastID, limit)
	}
	return 0, false, nil
}

// markCopy ends what is left of a broadcast that is locked. One that failed still has the emails that waited
// for a relaunch, and never counted the recipients it did not write to.
func markCopy(ctx context.Context, tx *sql.Tx, broadcastID string) error {
	if _, err := cancelBroadcastEmails(ctx, tx, broadcastID, allOfThem); err != nil {
		return err
	}
	return execOnBroadcast(ctx, tx, `UPDATE broadcasts b SET copy_state = 'purging', relaunch_active = false, relaunch_cursor = NULL,
			settled_cancelled_count = CASE WHEN b.status <> 'failed' THEN b.settled_cancelled_count ELSE (
				SELECT count(*)::integer FROM broadcast_recipients r WHERE r.broadcast_id = b.id AND r.departure_seq = b.departure_seq AND r.status = 'pending') END
		WHERE b.id = $1`, broadcastID)
}

// deleteCopy deletes the next recipients of a copy that is marked, whatever their departure, and records its
// end.
func deleteCopy(ctx context.Context, tx *sql.Tx, broadcastID string, limit int) (int64, bool, error) {
	var deleted, chosen int64
	err := tx.QueryRowContext(ctx, `WITH next AS MATERIALIZED (
			SELECT departure_seq, recipient_rank FROM broadcast_recipients WHERE broadcast_id = $1 ORDER BY departure_seq, recipient_rank LIMIT $2
		), deleted AS (
			DELETE FROM broadcast_recipients r USING next WHERE r.broadcast_id = $1 AND r.departure_seq = next.departure_seq AND r.recipient_rank = next.recipient_rank RETURNING 1
		)
		SELECT (SELECT count(*) FROM deleted), (SELECT count(*) FROM next)`, broadcastID, limit).Scan(&deleted, &chosen)
	if err != nil {
		return 0, false, fmt.Errorf("failed to delete the copy of an audience: %w", err)
	}
	// The erasure of a contact can delete one of them first: the slice was full all the same.
	if chosen < int64(limit) {
		err = execOnBroadcast(ctx, tx, `UPDATE broadcasts SET copy_state = 'purged', copy_purged_at = clock_timestamp() WHERE id = $1`, broadcastID)
	}
	return deleted, true, err
}

// purgeStrayCopy deletes recipients of a copy that no broadcast uses: it went back to draft, it departed again
// since, or it does not exist. None ever uses it again, because each departure has a number of its own: there
// is nothing to lock. It goes from one copy to the next through the primary key, without reading their rows.
func purgeStrayCopy(ctx context.Context, tx *sql.Tx, limit int) (int64, error) {
	var broadcastID string
	var departureSeq int
	err := tx.QueryRowContext(ctx, `WITH RECURSIVE copies AS (
			(SELECT broadcast_id, departure_seq FROM broadcast_recipients ORDER BY broadcast_id, departure_seq LIMIT 1)
			UNION ALL
			SELECT following.broadcast_id, following.departure_seq FROM copies c CROSS JOIN LATERAL (
				SELECT r.broadcast_id, r.departure_seq FROM broadcast_recipients r WHERE (r.broadcast_id, r.departure_seq) > (c.broadcast_id, c.departure_seq)
				ORDER BY r.broadcast_id, r.departure_seq LIMIT 1) following
		)
		SELECT c.broadcast_id, c.departure_seq FROM copies c LEFT JOIN broadcasts b ON b.id = c.broadcast_id
		WHERE b.id IS NULL OR c.departure_seq < b.departure_seq OR b.copy_state = 'none' LIMIT 1`).Scan(&broadcastID, &departureSeq)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("failed to find a copy that no broadcast uses: %w", err)
	}
	result, err := tx.ExecContext(ctx, `WITH next AS MATERIALIZED (
			SELECT recipient_rank FROM broadcast_recipients WHERE broadcast_id = $1 AND departure_seq = $2 ORDER BY recipient_rank LIMIT $3
		)
		DELETE FROM broadcast_recipients r USING next WHERE r.broadcast_id = $1 AND r.departure_seq = $2 AND r.recipient_rank = next.recipient_rank`, broadcastID, departureSeq, limit)
	if err != nil {
		return 0, fmt.Errorf("failed to delete a copy that no broadcast uses: %w", err)
	}
	return result.RowsAffected()
}
