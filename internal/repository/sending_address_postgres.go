package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service/sending/decision"
)

// addressState is what an address did last, read under the lock of its row in address_states.
// Everything written about an address holds that lock, so two events about it follow each other.
type addressState struct {
	hash        []byte
	now         time.Time
	deliveredAt *time.Time
	// resetAt is when its soft bounces were last forgotten.
	resetAt *time.Time
}

// lockAddress locks the row of an address, which it creates when there is none, and records
// deliveredAt when it is the latest delivery. The time is read once the lock is held.
func lockAddress(ctx context.Context, tx *sql.Tx, address string, deliveredAt *time.Time) (addressState, error) {
	var state addressState
	err := tx.QueryRowContext(ctx, `INSERT INTO address_states AS a (address_hash, last_delivered_at, last_activity_at)
		VALUES (contact_opt_out_hash($1), $2, clock_timestamp())
		ON CONFLICT (address_hash) DO UPDATE
		SET last_delivered_at = GREATEST(a.last_delivered_at, EXCLUDED.last_delivered_at), last_activity_at = clock_timestamp()
		RETURNING address_hash, clock_timestamp(), last_delivered_at, soft_bounce_reset_at`,
		address, deliveredAt).Scan(&state.hash, &state.now, &state.deliveredAt, &state.resetAt)
	if err != nil {
		return state, fmt.Errorf("failed to lock the address: %w", err)
	}
	return state, nil
}

// blockAddress records a refusal of an address, unless its cause was lifted since. A refusal
// without a date happens now.
func blockAddress(ctx context.Context, tx *sql.Tx, address string, cause domain.SuppressionCause, origin domain.SuppressionOrigin, at time.Time) error {
	state, err := lockAddress(ctx, tx, address, nil)
	if err != nil {
		return err
	}
	if at.IsZero() {
		at = state.now
	}
	var liftedAt *time.Time
	err = tx.QueryRowContext(ctx, `SELECT lifted_at FROM suppressions WHERE address_hash = $1 AND cause = $2`, state.hash, cause).Scan(&liftedAt)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("failed to read a suppression: %w", err)
	}
	if !decision.Suppresses(at, liftedAt) {
		return nil
	}
	return writeSuppression(ctx, tx, state, cause, origin, at)
}

// blockRefusedAddress blocks the address that a server said does not exist, if any.
func blockRefusedAddress(ctx context.Context, tx *sql.Tx, address string) error {
	if address == "" {
		return nil
	}
	return blockAddress(ctx, tx, address, domain.SuppressionCauseHardBounce, domain.SuppressionOriginSMTPRcptRefusal, time.Time{})
}

// writeSuppression makes a cause active. One that already is keeps what first told it, and the
// date of its latest refusal. When it was last lifted stays known.
func writeSuppression(ctx context.Context, tx *sql.Tx, state addressState, cause domain.SuppressionCause, origin domain.SuppressionOrigin, at time.Time) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO suppressions AS s (address_hash, cause, active, suppressed_at, origin)
		VALUES ($1, $2, true, $3, $4)
		ON CONFLICT (address_hash, cause) DO UPDATE
		SET active = true,
			suppressed_at = CASE WHEN s.active THEN GREATEST(s.suppressed_at, EXCLUDED.suppressed_at) ELSE EXCLUDED.suppressed_at END,
			origin = CASE WHEN s.active THEN s.origin ELSE EXCLUDED.origin END`,
		state.hash, cause, at, origin)
	if err != nil {
		return fmt.Errorf("failed to block an address: %w", err)
	}
	return nil
}

// countSoftBounce counts an email that soft bounced, once, and blocks the address when enough of
// them did in a row. A bounce without a date happens now. Only the soft bounces that count are kept: a delivery and a lift delete those
// that came before them. An older one that arrives late is therefore judged against these two
// dates, and not against the end of the block, which can come later than bounces that still count.
func countSoftBounce(ctx context.Context, tx *sql.Tx, address, messageID string, at time.Time) error {
	state, err := lockAddress(ctx, tx, address, nil)
	if err != nil {
		return err
	}
	if at.IsZero() {
		at = state.now
	}
	if !decision.Suppresses(at, state.deliveredAt) || !decision.Suppresses(at, state.resetAt) {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO soft_bounces (address_hash, message_id, bounced_at) VALUES ($1, $2, $3)
		ON CONFLICT (address_hash, message_id) DO NOTHING`, state.hash, messageID, at); err != nil {
		return fmt.Errorf("failed to count a soft bounce: %w", err)
	}
	var emails int
	var latest time.Time
	if err := tx.QueryRowContext(ctx, `SELECT count(*), max(bounced_at) FROM soft_bounces WHERE address_hash = $1`, state.hash).Scan(&emails, &latest); err != nil {
		return fmt.Errorf("failed to count the soft bounces: %w", err)
	}
	if !decision.BlocksForSoftBounces(emails) {
		return nil
	}
	return writeSuppression(ctx, tx, state, domain.SuppressionCauseSoftBounce, domain.SuppressionOriginSoftBounceThreshold, latest)
}

// recordDelivery records that an email reached an address: the soft bounces that came before no
// longer count, nor does the one of this email, and the block they caused goes with them: see
// decision.RecountLiftsSoftBlock.
func recordDelivery(ctx context.Context, tx *sql.Tx, address, messageID string, role domain.SendRole, at time.Time) error {
	state, err := lockAddress(ctx, tx, address, &at)
	if err != nil {
		return err
	}
	var emails int
	var blocked bool
	var blockedAt sql.NullTime
	var blockOrigin sql.NullString
	err = tx.QueryRowContext(ctx, `WITH forgotten AS (
			DELETE FROM soft_bounces WHERE address_hash = $1 AND (message_id = $2 OR bounced_at <= $3)
		)
		SELECT (SELECT count(*) FROM soft_bounces WHERE address_hash = $1 AND message_id <> $2 AND bounced_at > $3), s.address_hash IS NOT NULL, s.suppressed_at, s.origin
		FROM (SELECT 1) one LEFT JOIN suppressions s ON s.address_hash = $1 AND s.cause = 'soft_bounce' AND s.active`,
		state.hash, messageID, state.deliveredAt).Scan(&emails, &blocked, &blockedAt, &blockOrigin)
	if err != nil {
		return fmt.Errorf("failed to count the soft bounces: %w", err)
	}
	if !blocked || !decision.RecountLiftsSoftBlock(domain.SuppressionOrigin(blockOrigin.String), at, blockedAt.Time, emails) {
		return nil
	}
	origin := domain.SuppressionLiftOriginSoftBounceRecount
	if decision.DeliveryLiftsSoftBlock(role, at, blockedAt.Time) {
		origin = domain.SuppressionLiftOriginTransactionalDelivery
	}
	_, err = liftCause(ctx, tx, state, domain.SuppressionCauseSoftBounce, origin, "")
	return err
}

// liftAddress lifts one cause of an address, and reports whether it was blocked by it. Lifting the
// soft bounces forgets them, even when they do not block the address yet.
func liftAddress(ctx context.Context, tx *sql.Tx, address string, cause domain.SuppressionCause, origin domain.SuppressionLiftOrigin, by string) (bool, error) {
	state, err := lockAddress(ctx, tx, address, nil)
	if err != nil {
		return false, err
	}
	if cause == domain.SuppressionCauseSoftBounce {
		if _, err := tx.ExecContext(ctx, `UPDATE address_states SET soft_bounce_reset_at = $2 WHERE address_hash = $1`, state.hash, state.now); err != nil {
			return false, fmt.Errorf("failed to reset the soft bounces: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM soft_bounces WHERE address_hash = $1`, state.hash); err != nil {
			return false, fmt.Errorf("failed to forget the soft bounces: %w", err)
		}
	}
	return liftCause(ctx, tx, state, cause, origin, by)
}

func liftCause(ctx context.Context, tx *sql.Tx, state addressState, cause domain.SuppressionCause, origin domain.SuppressionLiftOrigin, by string) (bool, error) {
	outcome, err := tx.ExecContext(ctx, `UPDATE suppressions SET active = false, lifted_at = $3, lifted_origin = $4, lifted_by = $5
		WHERE address_hash = $1 AND cause = $2 AND active`, state.hash, cause, state.now, origin, orNull(by))
	if err != nil {
		return false, fmt.Errorf("failed to lift a suppression: %w", err)
	}
	lifted, err := outcome.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("failed to lift a suppression: %w", err)
	}
	return lifted > 0, nil
}

// LiftSuppression lets the emails that a cause stopped go to an address again. by is who asked for
// it. The other causes stay, and so do the refusals of the lists. It reports whether the cause
// blocked the address.
func (r *SendingRepository) LiftSuppression(ctx context.Context, workspaceID, address string, cause domain.SuppressionCause, by string) (bool, error) {
	lifted := false
	err := r.inTx(ctx, workspaceID, false, func(tx *sql.Tx) error {
		var err error
		lifted, err = liftAddress(ctx, tx, address, cause, domain.SuppressionLiftOriginManual, by)
		return err
	})
	return lifted && err == nil, err
}

// ListSuppressions returns what blocks an address, or did.
func (r *SendingRepository) ListSuppressions(ctx context.Context, workspaceID, address string) ([]domain.Suppression, error) {
	db, err := r.connection(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT cause, active, suppressed_at, origin, lifted_at, lifted_origin, lifted_by
		FROM suppressions WHERE address_hash = contact_opt_out_hash($1) ORDER BY active DESC, cause`, address)
	if err != nil {
		return nil, fmt.Errorf("failed to read the suppressions: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var found []domain.Suppression
	for rows.Next() {
		var s domain.Suppression
		if err := rows.Scan(&s.Cause, &s.Active, &s.SuppressedAt, orZero[domain.SuppressionOrigin]{&s.Origin}, &s.LiftedAt,
			orZero[domain.SuppressionLiftOrigin]{&s.LiftedOrigin}, orZero[string]{&s.LiftedBy}); err != nil {
			return nil, fmt.Errorf("failed to read a suppression: %w", err)
		}
		found = append(found, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to read the suppressions: %w", err)
	}
	return found, nil
}
