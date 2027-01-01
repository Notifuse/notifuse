package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
)

// ClaimBroadcast takes the broadcast that has been due for the longest, or returns nil. One that has to
// copy its audience is held for departureLease.
func (r *SendingRepository) ClaimBroadcast(ctx context.Context, workspaceID string, lease, departureLease time.Duration) (*domain.BroadcastRun, error) {
	var run *domain.BroadcastRun
	err := r.inTx(ctx, workspaceID, false, func(tx *sql.Tx) error {
		var claimed domain.BroadcastRun
		err := tx.QueryRowContext(ctx, `WITH chosen AS (
				SELECT id FROM broadcasts
				WHERE next_due_at <= statement_timestamp() AND deleted_at IS NULL AND (execution_lease_until IS NULL OR execution_lease_until <= statement_timestamp())
				ORDER BY next_due_at LIMIT 1 FOR UPDATE SKIP LOCKED
			)
			UPDATE broadcasts b SET execution_token = gen_random_uuid(), execution_attempts = b.execution_attempts + 1,
				execution_lease_until = clock_timestamp() + CASE b.status WHEN 'scheduled' THEN $2::interval ELSE $1::interval END
			FROM chosen WHERE b.id = chosen.id
			RETURNING b.id, b.execution_token, b.execution_attempts`,
			interval(lease), interval(departureLease)).Scan(&claimed.BroadcastID, &claimed.Token, &claimed.Failures)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("failed to claim a broadcast: %w", err)
		}
		run = &claimed
		return nil
	})
	if err != nil {
		return nil, err
	}
	return run, nil
}

// broadcastStateSQL reads a broadcast its run still holds. When the row is locked, it must be a statement
// that follows the one that locks: the time could otherwise be the one before the wait.
const broadcastStateSQL = `SELECT name, status, ab_phase, copy_state = 'ready', commercial, audience, test_settings, departure_seq, resume_seq,
		status = 'scheduled' AND scheduled_at <= clock_timestamp(),
		status = 'scheduled' AND scheduled_at < clock_timestamp() - INTERVAL '24 hours',
		COALESCE(EXTRACT(EPOCH FROM clock_timestamp() - started_at) - active_paused_seconds, 0)::float8,
		COALESCE(EXTRACT(EPOCH FROM clock_timestamp() - test_sent_at) - test_paused_seconds, 0)::float8,
		deadline_reached_at IS NOT NULL, completed_at IS NOT NULL, COALESCE(winning_template, ''), relaunch_active, relaunch_cursor
	FROM broadcasts
	WHERE id = $1 AND deleted_at IS NULL AND execution_token = $2 AND execution_lease_until > clock_timestamp()`

func readBroadcastState(ctx context.Context, rows sendingRows, run domain.BroadcastRun) (domain.BroadcastState, error) {
	var state domain.BroadcastState
	var lasted, tested float64
	var relaunchedTo sql.NullString
	err := rows.QueryRowContext(ctx, broadcastStateSQL, run.BroadcastID, run.Token).Scan(
		&state.Name, &state.Status, &state.Phase, &state.Copied, &state.Commercial, &state.Audience, &state.Test, &state.DepartureSeq, &state.ResumeSeq,
		&state.Due, &state.Late, &lasted, &tested, &state.CreationStopped, &state.Ended, &state.Winner, &state.Relaunching, &relaunchedTo)
	if errors.Is(err, sql.ErrNoRows) {
		return state, domain.ErrBroadcastRunLost
	}
	if err != nil {
		return state, fmt.Errorf("failed to read the broadcast: %w", err)
	}
	state.Lasted, state.Tested = seconds(lasted), seconds(tested)
	if state.RelaunchedTo, err = relaunchedTill(relaunchedTo); err != nil {
		return state, err
	}
	return state, nil
}

func seconds(value float64) time.Duration { return time.Duration(value * float64(time.Second)) }

// relaunchedTill is the last rank a relaunch looked at. The column holds a text.
func relaunchedTill(cursor sql.NullString) (int, error) {
	if !cursor.Valid || cursor.String == "" {
		return -1, nil
	}
	rank, err := strconv.Atoi(cursor.String)
	if err != nil {
		return 0, fmt.Errorf("failed to read where the relaunch is: %w", err)
	}
	return rank, nil
}

// BroadcastState reads a broadcast that run holds, without locking it.
func (r *SendingRepository) BroadcastState(ctx context.Context, workspaceID string, run domain.BroadcastRun) (domain.BroadcastState, error) {
	db, err := r.connection(ctx, workspaceID)
	if err != nil {
		return domain.BroadcastState{}, err
	}
	return readBroadcastState(ctx, db, run)
}

// lockBroadcast locks a broadcast until the transaction ends. A deleted one is not found.
func lockBroadcast(ctx context.Context, tx *sql.Tx, broadcastID string) error {
	var one int
	err := tx.QueryRowContext(ctx, `SELECT 1 FROM broadcasts WHERE id = $1 AND deleted_at IS NULL FOR UPDATE`, broadcastID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return &domain.ErrBroadcastNotFound{ID: broadcastID}
	}
	if err != nil {
		return fmt.Errorf("failed to lock the broadcast: %w", err)
	}
	return nil
}

// lockRun locks the broadcast of a run and reads it, or returns ErrBroadcastRunLost.
func lockRun(ctx context.Context, tx *sql.Tx, run domain.BroadcastRun) (domain.BroadcastState, error) {
	err := lockBroadcast(ctx, tx, run.BroadcastID)
	var gone *domain.ErrBroadcastNotFound
	if errors.As(err, &gone) {
		return domain.BroadcastState{}, domain.ErrBroadcastRunLost
	}
	if err != nil {
		return domain.BroadcastState{}, err
	}
	return readBroadcastState(ctx, tx, run)
}

// versionedVariationsSQL is the test settings of a broadcast, with the version of each template as it is
// now: the emails keep it when the template is saved again.
const versionedVariationsSQL = `CASE WHEN jsonb_typeof(test_settings->'variations') = 'array' AND test_settings->'variations' <> '[]'::jsonb THEN jsonb_set(test_settings, '{variations}', (
		SELECT jsonb_agg(v.variation || jsonb_build_object('template_version', (SELECT max(t.version) FROM templates t WHERE t.id = v.variation->>'template_id')) ORDER BY v.place)
		FROM jsonb_array_elements(test_settings->'variations') WITH ORDINALITY AS v(variation, place)
	)) ELSE test_settings END`

// DepartBroadcast copies the audience of a broadcast and starts it, in one transaction: a broadcast is never
// sending without its whole audience. The broadcast is locked once the copy is written, so that its user does
// not wait for it; whatever the user did meanwhile took the broadcast from the run, which then writes nothing.
func (r *SendingRepository) DepartBroadcast(ctx context.Context, workspaceID string, run domain.BroadcastRun, departure domain.BroadcastDeparture) error {
	return r.inTx(ctx, workspaceID, false, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `SELECT set_config('transaction_timeout', $1, true)`, strconv.FormatInt(departure.Within.Milliseconds(), 10)); err != nil {
			return fmt.Errorf("failed to bound the copy of the audience: %w", err)
		}
		broadcast, err := readBroadcastState(ctx, tx, run)
		if err != nil {
			return err
		}
		if !broadcast.Due {
			return domain.ErrBroadcastRunLost
		}
		// The broadcast starts at the time its delay is measured at. One that became late since the run read it
		// is left to the next run, which pauses it.
		var readAt time.Time
		var late bool
		err = tx.QueryRowContext(ctx, `SELECT statement_timestamp(), scheduled_at < statement_timestamp() - INTERVAL '24 hours'
			FROM broadcasts WHERE id = $1`, run.BroadcastID).Scan(&readAt, &late)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("failed to read the time of the copy: %w", err)
		}
		if late || err != nil {
			return domain.ErrBroadcastRunLost
		}
		departureSeq := broadcast.DepartureSeq + 1
		total, err := copyAudience(ctx, tx, run.BroadcastID, departureSeq, broadcast)
		if err != nil {
			return err
		}
		sendingAfterAudienceCopy(ctx, run.BroadcastID)
		if err := requireAudience(ctx, tx, broadcast); err != nil {
			return err
		}

		locked, err := lockRun(ctx, tx, run)
		if err != nil {
			return err
		}
		if !locked.Due || locked.DepartureSeq != broadcast.DepartureSeq {
			return domain.ErrBroadcastRunLost
		}
		phase := domain.BroadcastABPhaseNone
		if locked.HasTest() {
			phase = domain.BroadcastABPhaseTesting
		}
		_, err = tx.ExecContext(ctx, `UPDATE broadcasts SET status = 'sending', started_at = $2, departure_seq = $3, audience_total = $4, ab_phase = $5,
				copy_state = 'ready', copy_purged_at = NULL, test_settings = `+versionedVariationsSQL+`,
				winning_template = NULL, winner_selection_origin = NULL, test_sent_at = NULL, winner_sent_at = NULL, test_paused_seconds = 0,
				active_paused_seconds = 0, deadline_reached_at = NULL, completed_at = NULL, failed_at = NULL, failure_reason = NULL,
				settled_expired_count = 0, settled_cancelled_count = 0, relaunch_active = false, relaunch_cursor = NULL,
				execution_attempts = 0, next_due_at = clock_timestamp(), updated_at = clock_timestamp()
			WHERE id = $1`, run.BroadcastID, readAt, departureSeq, total, phase)
		if err != nil {
			return fmt.Errorf("failed to start the broadcast: %w", err)
		}
		if total == 0 {
			return nil // nothing leaves: there is nothing to show on the charts
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO outbox (id, idempotency_key, kind, payload)
			VALUES (gen_random_uuid(), 'broadcast:' || $1::text || ':started:' || $2::text, 'broadcast_annotation',
				jsonb_build_object('broadcast_id', $1::text, 'at', $3::timestamptz, 'timezone', $4::text))
			ON CONFLICT (idempotency_key) DO NOTHING`, run.BroadcastID, strconv.Itoa(departureSeq), readAt, departure.Timezone)
		if err != nil {
			return fmt.Errorf("failed to write the annotation of the broadcast: %w", err)
		}
		return nil
	})
}

// FailBroadcast ends a broadcast that cannot go on. Its emails wait for the user, without expiring.
func (r *SendingRepository) FailBroadcast(ctx context.Context, workspaceID string, run domain.BroadcastRun, reason domain.BroadcastFailureReason) error {
	return r.inTx(ctx, workspaceID, false, func(tx *sql.Tx) error {
		sendingBeforeBroadcastFailure(ctx, run.BroadcastID)
		broadcast, err := lockRun(ctx, tx, run)
		if err != nil {
			return err
		}
		if broadcast.Status != domain.BroadcastStatusScheduled && broadcast.Status != domain.BroadcastStatusSending {
			return domain.ErrBroadcastRunLost
		}
		if err := pauseBroadcastEmails(ctx, tx, run.BroadcastID); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE broadcasts SET status = 'failed', failed_at = clock_timestamp(), failure_reason = $2,
				execution_token = NULL, execution_lease_until = NULL, next_due_at = NULL, updated_at = clock_timestamp()
			WHERE id = $1`, run.BroadcastID, reason)
		if err != nil {
			return fmt.Errorf("failed to write the failure of the broadcast: %w", err)
		}
		return nil
	})
}

// pauseBroadcastEmails puts aside the emails of a broadcast that no attempt holds. Only a transaction that
// holds the broadcast calls it, so it cannot follow a resume.
func pauseBroadcastEmails(ctx context.Context, tx *sql.Tx, broadcastID string) error {
	_, err := tx.ExecContext(ctx, `UPDATE send_requests SET status = 'paused' WHERE id IN (
			SELECT id FROM send_requests WHERE source_kind = 'broadcast' AND source_id = $1 AND status IN ('queued', 'retry') ORDER BY id FOR UPDATE
		)`, broadcastID)
	if err != nil {
		return fmt.Errorf("failed to pause the emails of the broadcast: %w", err)
	}
	return nil
}

// BroadcastTemplateVersions reads the version of the template of each variation, in their order. It is 0 for
// a template that did not exist when it was fixed.
func (r *SendingRepository) BroadcastTemplateVersions(ctx context.Context, workspaceID, broadcastID string) ([]int64, error) {
	db, err := r.connection(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT COALESCE((v.variation->>'template_version')::bigint, 0)
		FROM broadcasts b CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(b.test_settings->'variations') = 'array' THEN b.test_settings->'variations' ELSE '[]'::jsonb END)
			WITH ORDINALITY AS v(variation, place)
		WHERE b.id = $1 ORDER BY v.place`, broadcastID)
	if err != nil {
		return nil, fmt.Errorf("failed to read the versions of the templates: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var versions []int64
	for rows.Next() {
		var version int64
		if err := rows.Scan(&version); err != nil {
			return nil, fmt.Errorf("failed to read the version of a template: %w", err)
		}
		versions = append(versions, version)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to read the versions of the templates: %w", err)
	}
	return versions, nil
}
