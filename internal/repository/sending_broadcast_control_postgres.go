package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
)

// allOfThem cancels the emails of a broadcast without a limit: creation bounds how many there are.
const allOfThem = 1 << 30

// standingSQL reads what decides whether an action is accepted, and what a user sets. The first ranks are the
// sample, so that the last recipient tells whether someone is out of it.
const standingSQL = `SELECT b.status, b.ab_phase, b.copy_state = 'ready', b.completed_at IS NOT NULL,
		b.copy_state IN ('purging', 'purged') OR ` + createdEmailSQL + `, b.scheduled_at IS NOT NULL,
		b.execution_token IS NOT NULL AND b.execution_lease_until > clock_timestamp(),
		EXISTS (SELECT 1 FROM send_requests s WHERE s.source_kind = 'broadcast' AND s.source_id = b.id AND s.status = 'claimed' AND s.lease_until > clock_timestamp()),
		b.copy_state = 'ready' AND COALESCE((
			SELECT r.is_ab_sample FROM broadcast_recipients r WHERE r.broadcast_id = b.id AND r.departure_seq = b.departure_seq ORDER BY r.recipient_rank DESC LIMIT 1), true),
		b.name, b.commercial, b.audience, b.test_settings, b.utm_parameters, b.data_feed, COALESCE(b.tracking_mode, ''), b.metadata, COALESCE(b.winning_template, '')
	FROM broadcasts b WHERE b.id = $1 AND b.deleted_at IS NULL`

func readStanding(ctx context.Context, rows sendingRows, broadcastID string) (domain.BroadcastStanding, domain.BroadcastSettings, error) {
	var standing domain.BroadcastStanding
	var settings domain.BroadcastSettings
	err := rows.QueryRowContext(ctx, standingSQL, broadcastID).Scan(
		&standing.Status, &standing.Phase, &standing.Copied, &standing.Announced, &standing.HasEmails, &standing.Dated, &standing.Running, &standing.Leaving, &standing.SampleIsAll,
		&settings.Name, &settings.Commercial, &settings.Audience, &settings.Test, &settings.UTM, &settings.DataFeed, &settings.TrackingMode, &settings.Metadata, &settings.Winner)
	if errors.Is(err, sql.ErrNoRows) {
		return standing, settings, &domain.ErrBroadcastNotFound{ID: broadcastID}
	}
	if err != nil {
		return standing, settings, fmt.Errorf("failed to read the broadcast: %w", err)
	}
	standing.AutomaticWinner = settings.Test.AutoSendWinner
	settings.Audience.ExcludeUnsubscribed = settings.Commercial // what the previous version kept there
	return standing, settings, nil
}

// act does what a user asks of a broadcast in one transaction, once it is locked and allowed.
func (r *SendingRepository) act(ctx context.Context, workspaceID, broadcastID string, allowed func(domain.BroadcastStanding) error, write func(tx *sql.Tx, standing domain.BroadcastStanding, settings domain.BroadcastSettings) error) error {
	return r.inTx(ctx, workspaceID, false, func(tx *sql.Tx) error {
		if err := lockBroadcast(ctx, tx, broadcastID); err != nil {
			return err
		}
		standing, settings, err := readStanding(ctx, tx, broadcastID)
		if err != nil {
			return err
		}
		if err := allowed(standing); err != nil {
			return err
		}
		return write(tx, standing, settings)
	})
}

func execOnBroadcast(ctx context.Context, tx *sql.Tx, statement string, args ...interface{}) error {
	if _, err := tx.ExecContext(ctx, statement, args...); err != nil {
		return fmt.Errorf("failed to write the broadcast: %w", err)
	}
	return nil
}

// ReadBroadcast reads a broadcast as its user sees it, without locking it.
func (r *SendingRepository) ReadBroadcast(ctx context.Context, workspaceID, broadcastID string) (domain.BroadcastStanding, domain.BroadcastSettings, error) {
	db, err := r.connection(ctx, workspaceID)
	if err != nil {
		return domain.BroadcastStanding{}, domain.BroadcastSettings{}, err
	}
	return readStanding(ctx, db, broadcastID)
}

// ListName returns the name of a list, or "" when it does not exist.
func (r *SendingRepository) ListName(ctx context.Context, workspaceID, listID string) (string, error) {
	db, err := r.connection(ctx, workspaceID)
	if err != nil {
		return "", err
	}
	var name string
	err = db.QueryRowContext(ctx, `SELECT COALESCE((SELECT name FROM lists WHERE id = $1 AND deleted_at IS NULL), '')`, listID).Scan(&name)
	if err != nil {
		return "", fmt.Errorf("failed to read the list of the broadcast: %w", err)
	}
	return name, nil
}

// uncreatedCountSQL counts the recipients of the broadcast b whose email is still to be created.
const uncreatedCountSQL = `(SELECT count(*) FROM broadcast_recipients r WHERE r.broadcast_id = b.id AND r.departure_seq = b.departure_seq AND r.status = 'pending' AND b.copy_state = 'ready')`

// relaunchableCountSQL counts the emails of the broadcast b that can be sent again. It reads the messages
// of the broadcast, as its statistics do, and looks only the ones that failed up in the copy.
const relaunchableCountSQL = `(SELECT count(*) FROM message_history m
		JOIN broadcast_recipients r ON r.broadcast_id = m.broadcast_id AND r.contact_id = m.contact_id AND r.request_id = m.id
		WHERE m.broadcast_id = b.id AND r.departure_seq = b.departure_seq AND b.copy_state = 'ready' AND ` + relaunchableSQL + `)`

// BroadcastUnfinished counts the emails of a broadcast that failed or expired, that wait since it failed,
// or that were never created. An attempt under way is left out: its outcome is not known. Nothing is locked
// meanwhile.
func (r *SendingRepository) BroadcastUnfinished(ctx context.Context, workspaceID, broadcastID string) (int, error) {
	db, err := r.connection(ctx, workspaceID)
	if err != nil {
		return 0, err
	}
	var unfinished int
	err = db.QueryRowContext(ctx, `SELECT `+uncreatedCountSQL+` + `+relaunchableCountSQL+`
			+ (SELECT count(*) FROM send_requests q WHERE q.source_kind = 'broadcast' AND q.source_id = b.id
				AND (q.status <> 'claimed' OR q.lease_until < clock_timestamp()))
		FROM broadcasts b WHERE b.id = $1`, broadcastID).Scan(&unfinished)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("failed to count the emails to send again: %w", err)
	}
	return unfinished, nil
}

func writeSettings(ctx context.Context, tx *sql.Tx, broadcastID string, settings domain.BroadcastSettings) error {
	return execOnBroadcast(ctx, tx, `UPDATE broadcasts SET name = $2, commercial = $3, audience = $4, test_settings = $5, utm_parameters = $6, data_feed = $7,
			tracking_mode = $8, winning_template = $9, metadata = $10, updated_at = clock_timestamp()
		WHERE id = $1`, broadcastID, settings.Name, settings.Commercial, settings.Audience, settings.Test, settings.UTM, settings.DataFeed,
		settings.TrackingMode, orNull(settings.Winner), settings.Metadata)
}

// ScheduleBroadcast plans when a broadcast starts: at once when at is zero or past. A departure under way is given up.
func (r *SendingRepository) ScheduleBroadcast(ctx context.Context, workspaceID, broadcastID string, at time.Time, change domain.BroadcastChange) error {
	return r.act(ctx, workspaceID, broadcastID, accepted, func(tx *sql.Tx, standing domain.BroadcastStanding, settings domain.BroadcastSettings) error {
		changed, err := change(standing, settings)
		if err != nil {
			return err
		}
		if err := writeSettings(ctx, tx, broadcastID, changed); err != nil {
			return err
		}
		return execOnBroadcast(ctx, tx, `UPDATE broadcasts b SET status = 'scheduled', scheduled_at = at.time, next_due_at = at.time, execution_attempts = 0,
				execution_token = NULL, execution_lease_until = NULL
			FROM (SELECT GREATEST($2::timestamptz, clock_timestamp()) AS time) at WHERE b.id = $1`, broadcastID, sql.NullTime{Time: at, Valid: !at.IsZero()})
	})
}

// accepted lets the write itself decide.
func accepted(domain.BroadcastStanding) error { return nil }

// EditBroadcast changes the settings of a broadcast. A departure under way is given up: it would copy the
// audience of before.
func (r *SendingRepository) EditBroadcast(ctx context.Context, workspaceID, broadcastID string, change domain.BroadcastChange) error {
	return r.act(ctx, workspaceID, broadcastID, accepted, func(tx *sql.Tx, standing domain.BroadcastStanding, settings domain.BroadcastSettings) error {
		changed, err := change(standing, settings)
		if err != nil {
			return err
		}
		if err := writeSettings(ctx, tx, broadcastID, changed); err != nil {
			return err
		}
		return execOnBroadcast(ctx, tx, `UPDATE broadcasts SET execution_token = NULL, execution_lease_until = NULL, execution_attempts = 0,
				next_due_at = CASE WHEN status = 'scheduled' THEN scheduled_at ELSE next_due_at END
			WHERE id = $1`, broadcastID)
	})
}

// DraftBroadcast makes a broadcast a draft again. The rows of its copy stay: the next departure has others.
func (r *SendingRepository) DraftBroadcast(ctx context.Context, workspaceID, broadcastID string, allowed func(domain.BroadcastStanding) error) error {
	return r.act(ctx, workspaceID, broadcastID, allowed, func(tx *sql.Tx, _ domain.BroadcastStanding, _ domain.BroadcastSettings) error {
		return execOnBroadcast(ctx, tx, `UPDATE broadcasts SET status = 'draft', copy_state = 'none', audience_total = 0, started_at = NULL,
				paused_at = NULL, pause_cause = NULL, pause_reason = NULL, failed_at = NULL, failure_reason = NULL, deadline_reached_at = NULL,
				ab_phase = 'none', test_sent_at = NULL, winning_template = NULL, winner_selection_origin = NULL, winner_sent_at = NULL,
				relaunch_active = false, relaunch_cursor = NULL, execution_attempts = 0,
				execution_token = NULL, execution_lease_until = NULL, next_due_at = NULL, updated_at = clock_timestamp()
			WHERE id = $1`, broadcastID)
	})
}

// PauseBroadcast pauses a broadcast for its user.
func (r *SendingRepository) PauseBroadcast(ctx context.Context, workspaceID, broadcastID string, allowed func(domain.BroadcastStanding) error) error {
	return r.act(ctx, workspaceID, broadcastID, allowed, func(tx *sql.Tx, _ domain.BroadcastStanding, _ domain.BroadcastSettings) error {
		return writePause(ctx, tx, broadcastID, domain.BroadcastPauseCauseUserManual)
	})
}

// wakeBroadcastEmails gives every email of a broadcast that has no outcome a new deadline, and puts those
// that waited back in the queue. They keep their attempts, when the next one is, and their integration.
func wakeBroadcastEmails(ctx context.Context, tx *sql.Tx, broadcastID string, validity time.Duration) error {
	return execOnBroadcast(ctx, tx, `UPDATE send_requests SET expires_at = clock_timestamp() + $2::interval,
			status = CASE WHEN status <> 'paused' THEN status WHEN attempts > 0 THEN 'retry' ELSE 'queued' END
		WHERE id IN (SELECT id FROM send_requests WHERE source_kind = 'broadcast' AND source_id = $1 ORDER BY id FOR UPDATE)`, broadcastID, interval(validity))
}

// ResumeBroadcast makes a paused broadcast go on, with the current version of its templates. One that had
// not started is scheduled again, at its time, or now when that is past: its user wants it to leave.
func (r *SendingRepository) ResumeBroadcast(ctx context.Context, workspaceID, broadcastID string, validity time.Duration, change domain.BroadcastChange) error {
	return r.act(ctx, workspaceID, broadcastID, accepted, func(tx *sql.Tx, standing domain.BroadcastStanding, settings domain.BroadcastSettings) error {
		changed, err := change(standing, settings)
		if err != nil {
			return err
		}
		if !standing.Copied {
			if err := writeSettings(ctx, tx, broadcastID, changed); err != nil {
				return err
			}
			return execOnBroadcast(ctx, tx, `UPDATE broadcasts SET status = 'scheduled', scheduled_at = GREATEST(scheduled_at, clock_timestamp()),
					next_due_at = GREATEST(scheduled_at, clock_timestamp()), paused_at = NULL, pause_cause = NULL, pause_reason = NULL,
					execution_attempts = 0, updated_at = clock_timestamp()
				WHERE id = $1`, broadcastID)
		}
		if err := wakeBroadcastEmails(ctx, tx, broadcastID, validity); err != nil {
			return err
		}
		return execOnBroadcast(ctx, tx, `UPDATE broadcasts b SET status = 'sending', resume_seq = b.resume_seq + 1,
				active_paused_seconds = b.active_paused_seconds + paused.seconds,
				test_paused_seconds = COALESCE(b.test_paused_seconds, 0) + CASE WHEN b.ab_phase = 'waiting_winner' THEN paused.seconds ELSE 0 END,
				test_settings = `+versionedVariationsSQL+`, paused_at = NULL, pause_cause = NULL, pause_reason = NULL,
				execution_attempts = 0, next_due_at = clock_timestamp(), updated_at = clock_timestamp()
			FROM (SELECT GREATEST(EXTRACT(EPOCH FROM clock_timestamp() - paused_at), 0)::integer AS seconds FROM broadcasts WHERE id = $1) paused
			WHERE b.id = $1`, broadcastID)
	})
}

// CancelBroadcast stops a broadcast for good. Its next runs cancel the emails left, then announce its end.
func (r *SendingRepository) CancelBroadcast(ctx context.Context, workspaceID, broadcastID string, allowed func(domain.BroadcastStanding) error) error {
	return r.act(ctx, workspaceID, broadcastID, allowed, func(tx *sql.Tx, _ domain.BroadcastStanding, _ domain.BroadcastSettings) error {
		return execOnBroadcast(ctx, tx, `UPDATE broadcasts SET status = 'cancelled', cancelled_at = clock_timestamp(), completed_at = NULL,
				paused_at = NULL, pause_cause = NULL, pause_reason = NULL, relaunch_active = false, relaunch_cursor = NULL, execution_attempts = 0,
				execution_token = NULL, execution_lease_until = NULL, next_due_at = clock_timestamp(), updated_at = clock_timestamp()
			WHERE id = $1`, broadcastID)
	})
}

// RelaunchBroadcast makes a broadcast that ended go on: its next runs send again the emails that failed or
// expired, then create those that were not. All the time since its start counts as a pause.
func (r *SendingRepository) RelaunchBroadcast(ctx context.Context, workspaceID, broadcastID string, validity time.Duration, allowed func(domain.BroadcastStanding) error) error {
	return r.act(ctx, workspaceID, broadcastID, allowed, func(tx *sql.Tx, _ domain.BroadcastStanding, _ domain.BroadcastSettings) error {
		if err := wakeBroadcastEmails(ctx, tx, broadcastID, validity); err != nil {
			return err
		}
		return execOnBroadcast(ctx, tx, `UPDATE broadcasts b SET status = 'sending', resume_seq = b.resume_seq + 1,
				active_paused_seconds = COALESCE(EXTRACT(EPOCH FROM clock_timestamp() - b.started_at), 0)::integer,
				test_paused_seconds = COALESCE(b.test_paused_seconds, 0) + CASE WHEN b.ab_phase = 'waiting_winner'
					THEN COALESCE(GREATEST(EXTRACT(EPOCH FROM clock_timestamp() - COALESCE(b.failed_at, b.completed_at)), 0), 0)::integer ELSE 0 END,
				test_settings = `+versionedVariationsSQL+`, completed_at = NULL, failed_at = NULL, failure_reason = NULL, deadline_reached_at = NULL,
				settled_expired_count = 0, settled_cancelled_count = 0, relaunch_active = true, relaunch_cursor = NULL, execution_attempts = 0,
				execution_token = NULL, execution_lease_until = NULL, next_due_at = clock_timestamp(), updated_at = clock_timestamp()
			WHERE b.id = $1`, broadcastID)
	})
}

// ChooseBroadcastWinner writes the variation its user chose. Choosing the winner again does nothing.
func (r *SendingRepository) ChooseBroadcastWinner(ctx context.Context, workspaceID, broadcastID, templateID string, allowed func(domain.BroadcastStanding) error) error {
	return r.inTx(ctx, workspaceID, false, func(tx *sql.Tx) error {
		if err := lockBroadcast(ctx, tx, broadcastID); err != nil {
			return err
		}
		standing, settings, err := readStanding(ctx, tx, broadcastID)
		if err != nil {
			return err
		}
		switch settings.Winner {
		case "":
		case templateID:
			return nil
		default:
			return &domain.ErrBroadcastActionRefused{Reason: domain.BroadcastRefusalWinnerChosen, Status: standing.Status}
		}
		if err := allowed(standing); err != nil {
			return err
		}
		known := false
		for _, variation := range settings.Test.Variations {
			known = known || variation.TemplateID == templateID
		}
		if !known {
			return &domain.ErrNotFound{Entity: "broadcast_variation", ID: templateID}
		}
		_, err = writeWinner(ctx, tx, broadcastID, domain.BroadcastWinner{TemplateID: templateID, Origin: domain.BroadcastWinnerOriginManual})
		return err
	})
}

// DeleteBroadcast hides a broadcast from every read. The emails it had left are cancelled, and no event
// says so.
func (r *SendingRepository) DeleteBroadcast(ctx context.Context, workspaceID, broadcastID string, allowed func(domain.BroadcastStanding) error) error {
	return r.act(ctx, workspaceID, broadcastID, allowed, func(tx *sql.Tx, standing domain.BroadcastStanding, _ domain.BroadcastSettings) error {
		if _, err := cancelBroadcastEmails(ctx, tx, broadcastID, allOfThem); err != nil {
			return err
		}
		// A claim that was being written when the broadcast was read has ended by now.
		var left bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM send_requests WHERE source_kind = 'broadcast' AND source_id = $1)`, broadcastID).Scan(&left); err != nil {
			return fmt.Errorf("failed to look for the emails of the broadcast: %w", err)
		}
		if left {
			return &domain.ErrBroadcastActionRefused{Reason: domain.BroadcastRefusalRunning, Status: standing.Status}
		}
		return execOnBroadcast(ctx, tx, `UPDATE broadcasts SET deleted_at = clock_timestamp(), execution_token = NULL, execution_lease_until = NULL, next_due_at = NULL,
				updated_at = clock_timestamp() WHERE id = $1`, broadcastID)
	})
}
