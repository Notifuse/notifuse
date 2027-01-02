package repository

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
)

const (
	// effectsRetention is how long an effect that was carried out stays: what asks for it again finds it.
	effectsRetention = 24 * time.Hour
	// providerEventsRetention is longer than any provider sends an event again.
	providerEventsRetention = 31 * 24 * time.Hour
	// capBucketsRetention covers the longest month, in any timezone.
	capBucketsRetention = 32 * 24 * time.Hour
	// addressRetention is how long an address that nothing stops is known.
	addressRetention = 31 * 24 * time.Hour

	// maxInputsPurged bounds the size of the inputs that one slice deletes, in bytes: they can be large.
	maxInputsPurged = 50 << 20
)

// tablePurge deletes the rows of a table that nothing needs any more. Its statements take the size of a
// slice as $1, then args. A row that is locked is left to a later pass.
type tablePurge struct {
	statements []string
	args       []interface{}
	// anySize tells that a slice can be smaller than its limit while other rows are left.
	anySize bool
}

// inputsOverSQL is the history of an email that is over for good: one that failed can be sent again for a
// while. No email of the previous engine has inputs.
const inputsOverSQL = `(m.status = 'failed' AND m.failed_at <= statement_timestamp() - $2::interval OR m.status NOT IN ('pending', 'failed'))`

var tablePurges = map[domain.SendPurge]tablePurge{
	domain.SendPurgeInputs: {anySize: true, args: []interface{}{interval(domain.SendInputsRetention)}, statements: []string{
		// The history is locked: a relaunch comes before, and leaves a request, or after, and is refused.
		`WITH due AS (
			SELECT i.request_id, i.total_size_bytes FROM send_request_inputs i JOIN message_history m ON m.id = i.request_id
			WHERE ` + inputsOverSQL + ` AND NOT EXISTS (SELECT 1 FROM send_requests q WHERE q.id = i.request_id)
			ORDER BY i.request_id LIMIT $1
		), sized AS (
			SELECT request_id, COALESCE(sum(total_size_bytes) OVER (ORDER BY request_id ROWS BETWEEN UNBOUNDED PRECEDING AND 1 PRECEDING), 0) AS before FROM due
		), over AS (
			SELECT m.id FROM message_history m JOIN sized s ON s.request_id = m.id
			WHERE s.before < ` + fmt.Sprint(maxInputsPurged) + ` AND ` + inputsOverSQL + ` ORDER BY m.id FOR UPDATE OF m SKIP LOCKED
		)
		DELETE FROM send_request_inputs i USING over WHERE i.request_id = over.id`,
		`WITH stray AS (
			SELECT i.request_id FROM send_request_inputs i
			WHERE $2::interval IS NOT NULL AND NOT EXISTS (SELECT 1 FROM message_history m WHERE m.id = i.request_id) AND NOT EXISTS (SELECT 1 FROM send_requests q WHERE q.id = i.request_id)
			ORDER BY i.request_id LIMIT $1 FOR UPDATE OF i SKIP LOCKED
		)
		DELETE FROM send_request_inputs i USING stray WHERE i.request_id = stray.request_id`,
	}},
	domain.SendPurgeEffects: {args: []interface{}{interval(effectsRetention)}, statements: []string{
		`WITH old AS (
			SELECT id FROM outbox WHERE done_at < statement_timestamp() - $2::interval ORDER BY done_at LIMIT $1 FOR UPDATE SKIP LOCKED
		)
		DELETE FROM outbox o USING old WHERE o.id = old.id`,
	}},
	domain.SendPurgeProviderEvents: {args: []interface{}{interval(providerEventsRetention)}, statements: []string{
		`WITH old AS (
			SELECT id FROM provider_events WHERE received_at < statement_timestamp() - $2::interval ORDER BY received_at LIMIT $1 FOR UPDATE SKIP LOCKED
		)
		DELETE FROM provider_events e USING old WHERE e.id = old.id`,
	}},
	domain.SendPurgeCapBuckets: {args: []interface{}{interval(capBucketsRetention)}, statements: []string{
		`WITH old AS (
			SELECT integration_id, bucket_start FROM integration_cap_buckets WHERE bucket_start < statement_timestamp() - $2::interval
			ORDER BY bucket_start LIMIT $1 FOR UPDATE SKIP LOCKED
		)
		DELETE FROM integration_cap_buckets b USING old WHERE b.integration_id = old.integration_id AND b.bucket_start = old.bucket_start`,
	}},
	// Whatever is written about an address dates its row first: once it is locked, one that was used
	// meanwhile is not old any more. A soft bounce counts until enough of them block the address, however far
	// apart they are.
	domain.SendPurgeAddresses: {args: []interface{}{interval(addressRetention)}, statements: []string{
		`WITH old AS (
			SELECT a.address_hash FROM address_states a
			WHERE a.last_activity_at < statement_timestamp() - $2::interval
				AND NOT EXISTS (SELECT 1 FROM suppressions s WHERE s.address_hash = a.address_hash AND s.active)
				AND NOT EXISTS (SELECT 1 FROM soft_bounces b WHERE b.address_hash = a.address_hash)
			ORDER BY a.last_activity_at LIMIT $1 FOR UPDATE OF a SKIP LOCKED
		), lifted AS (
			DELETE FROM suppressions s USING old WHERE s.address_hash = old.address_hash
		)
		DELETE FROM address_states a USING old WHERE a.address_hash = old.address_hash`,
	}},
}

// Purge deletes up to limit rows of a table that nothing needs any more. It reports how many, and whether
// others can be left.
func (r *SendingRepository) Purge(ctx context.Context, workspaceID string, purge domain.SendPurge, limit int) (deleted int64, more bool, err error) {
	err = r.inTx(ctx, workspaceID, false, func(tx *sql.Tx) error {
		var err error
		switch purge {
		case domain.SendPurgeCopies:
			deleted, more, err = purgeCopy(ctx, tx, limit)
			return err
		case domain.SendPurgeStrayCopies:
			deleted, err = purgeStrayCopy(ctx, tx, limit)
			more = deleted > 0
			return err
		}
		table, known := tablePurges[purge]
		if !known {
			return fmt.Errorf("unknown purge %q", purge)
		}
		for _, statement := range table.statements {
			result, err := tx.ExecContext(ctx, statement, append([]interface{}{limit}, table.args...)...)
			if err != nil {
				return fmt.Errorf("failed to purge %s: %w", purge, err)
			}
			rows, err := result.RowsAffected()
			if err != nil {
				return fmt.Errorf("failed to purge %s: %w", purge, err)
			}
			deleted += rows
			more = more || rows >= int64(limit) || table.anySize && rows > 0
		}
		return nil
	})
	if err != nil {
		return 0, false, err
	}
	return deleted, more, nil
}
