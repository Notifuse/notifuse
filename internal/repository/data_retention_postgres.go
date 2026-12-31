package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/lib/pq"

	"github.com/Notifuse/notifuse/internal/database/schema"
	"github.com/Notifuse/notifuse/internal/domain"
)

type dataRetentionRepository struct {
	workspaceRepo domain.WorkspaceRepository
	// sending is the repository of the sending engine, or nil while the workspaces do not have its tables.
	sending *SendingRepository
}

// DataRetentionOption changes how the repository of the retention engine works.
type DataRetentionOption func(*dataRetentionRepository)

// WithSendingEngine keeps what the emails of the sending engine still need, and ends those that wait.
func WithSendingEngine(sending *SendingRepository) DataRetentionOption {
	return func(r *dataRetentionRepository) { r.sending = sending }
}

// NewDataRetentionRepository creates the PostgreSQL repository of the retention engine.
func NewDataRetentionRepository(workspaceRepo domain.WorkspaceRepository, options ...DataRetentionOption) domain.DataRetentionRepository {
	r := &dataRetentionRepository{workspaceRepo: workspaceRepo}
	for _, option := range options {
		option(r)
	}
	return r
}

// inPurge runs fn in a transaction with notifuse.retention_purge on: the segment triggers
// write no segment.left for an erased contact, and the contacts webhook announces a deleted
// contact by its address only.
func inPurge(ctx context.Context, db *sql.DB, fn func(tx *sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SELECT set_config('`+schema.RetentionPurgeGUC+`', 'on', true)`); err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// inPurge is inPurge for a workspace of the sending engine too: an upgrade refuses it.
func (r *dataRetentionRepository) inPurge(ctx context.Context, db *sql.DB, fn func(tx *sql.Tx) error) error {
	return inPurge(ctx, db, func(tx *sql.Tx) error {
		if r.sending != nil {
			if err := enterEngine(ctx, tx, false, 0); err != nil {
				return err
			}
		}
		return fn(tx)
	})
}

// expiredContactPredicate is the D5 clock against $2, on contacts c joined with their
// engagement row e: the later of their collection, their last engagement and their last
// designated custom event ($3; a future date counts as now, a soft-deleted event not at all)
// is before $2. Never within RetentionContactFloor of the contact being stored, and never a
// member of an exempt list ($4, any status, not removed) or segment ($5).
const expiredContactPredicate = `
	c.db_created_at <= NOW() - INTERVAL '7 days'
	AND GREATEST(
		COALESCE(e.last_engaged_at, '-infinity'::timestamptz),
		LEAST(c.created_at, c.db_created_at),
		COALESCE((
			SELECT MAX(LEAST(ce.occurred_at, NOW())) FROM custom_events ce
			WHERE ce.contact_id = c.id AND ce.event_name = ANY($3::text[]) AND ce.deleted_at IS NULL
		), '-infinity'::timestamptz)
	) < $2
	AND NOT EXISTS (
		SELECT 1 FROM contact_lists cl
		WHERE cl.contact_id = c.id AND cl.list_id = ANY($4::text[]) AND cl.deleted_at IS NULL
	)
	AND NOT EXISTS (
		SELECT 1 FROM contact_segments cs WHERE cs.contact_id = c.id AND cs.segment_id = ANY($5::text[])
	)`

// expiredContactsFrom reads contacts c with their engagement row e, after the cursor $1 (a
// contact id, or empty for the start).
const expiredContactsFrom = `FROM contacts c
		LEFT JOIN contact_engagement e ON e.contact_id = c.id
		WHERE ($1::text = '' OR c.id > NULLIF($1::text, '')::uuid) AND `

func expiredArgs(q domain.ExpiredContactsQuery) []interface{} {
	return []interface{}{q.AfterContactID, q.EngagedBefore,
		pq.Array(nonNil(q.EngagementEventNames)), pq.Array(nonNil(q.ExemptListIDs)), pq.Array(nonNil(q.ExemptSegmentIDs))}
}

func nonNil(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

func (r *dataRetentionRepository) db(ctx context.Context, workspaceID string) (*sql.DB, error) {
	db, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to get workspace connection: %w", err)
	}
	return db, nil
}

func (r *dataRetentionRepository) ListExpiredContacts(ctx context.Context, workspaceID string, q domain.ExpiredContactsQuery) ([]string, error) {
	if q.AfterContactID != "" && !domain.IsContactID(q.AfterContactID) {
		return nil, fmt.Errorf("failed to list expired contacts: %q is not a contact id", q.AfterContactID)
	}
	db, err := r.db(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT c.id::text `+expiredContactsFrom+expiredContactPredicate+`
		ORDER BY c.id LIMIT $6`, append(expiredArgs(q), q.Limit)...)
	if err != nil {
		return nil, fmt.Errorf("failed to list expired contacts: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (r *dataRetentionRepository) CountExpiredContacts(ctx context.Context, workspaceID string, q domain.ExpiredContactsQuery) (int64, int64, error) {
	db, err := r.db(ctx, workspaceID)
	if err != nil {
		return 0, 0, err
	}
	q.AfterContactID = ""
	var contacts, optOuts int64
	query := `WITH expired AS (
			SELECT c.id ` + expiredContactsFrom + expiredContactPredicate + `
		)
		SELECT (SELECT COUNT(*) FROM expired),
			(SELECT COUNT(*) FROM contact_lists cl JOIN expired x ON x.id = cl.contact_id
			 WHERE cl.status IN ('unsubscribed', 'bounced', 'complained'))`
	if r.sending != nil {
		query = onlyUnsubscribes.Replace(query)
	}
	if err := db.QueryRowContext(ctx, query, expiredArgs(q)...).Scan(&contacts, &optOuts); err != nil {
		return 0, 0, fmt.Errorf("failed to count expired contacts: %w", err)
	}
	return contacts, optOuts, nil
}

// dateLeftAddressesSQL dates the addresses $1 that something stops, when their contacts are deleted: they
// are known for as long from now as the opt-outs are.
const dateLeftAddressesSQL = `WITH stopped AS (
		SELECT a.address_hash FROM address_states a
		WHERE a.address_hash IN (SELECT contact_opt_out_hash(gone.email) FROM unnest($1::text[]) AS gone(email)) AND ` + activeSuppressionSQL + `
		ORDER BY a.address_hash FOR UPDATE OF a
	)
	UPDATE address_states a SET last_activity_at = clock_timestamp() FROM stopped WHERE a.address_hash = stopped.address_hash`

// The statements of the purge transaction take the contacts it deletes as two arrays of the
// same order: $1 their ids, $2 the address each one holds, read under the lock on its row.
const (
	// The unique index on contact_id is partial, and PostgreSQL only takes it for the
	// conflict with its predicate repeated. A request the contact already had (a manual
	// deletion given up before the contact row) is taken over, with the address of now and
	// the time of this deletion. The clock's time, not the transaction's, which may have
	// waited for a lock.
	queueExpiredContactsSQL = `INSERT INTO data_retention_erasure_queue (email, contact_id, run_id, enqueued_at)
		SELECT doomed.email, doomed.id, $3, clock_timestamp()
		FROM unnest($1::uuid[], $2::text[]) AS doomed(id, email)
		ON CONFLICT (contact_id) WHERE contact_id IS NOT NULL
		DO UPDATE SET email = EXCLUDED.email, run_id = EXCLUDED.run_id, enqueued_at = EXCLUDED.enqueued_at`

	// deleteExpiredListRowsSQL is Lot 0's delete-and-hash statement in its batch form: the
	// rows are deleted and their opt-outs hashed in one statement.
	deleteExpiredListRowsSQL = `WITH gone AS (
		DELETE FROM contact_lists cl
		USING unnest($1::uuid[], $2::text[]) AS doomed(id, email)
		WHERE cl.contact_id = doomed.id
		RETURNING doomed.email, cl.list_id, cl.status, cl.deleted_at, cl.updated_at
	)
	INSERT INTO contact_opt_out_hashes (email_hash, list_id, status, removed, opted_out_at, recorded_at, source)
	SELECT contact_opt_out_hash(gone.email), gone.list_id, gone.status, gone.deleted_at IS NOT NULL, gone.updated_at, NOW(), $3
	FROM gone
	WHERE gone.status IN ('unsubscribed', 'bounced', 'complained')
	ON CONFLICT (email_hash, list_id) DO UPDATE
	SET status = EXCLUDED.status, removed = EXCLUDED.removed, opted_out_at = EXCLUDED.opted_out_at,
		recorded_at = EXCLUDED.recorded_at, source = EXCLUDED.source
	WHERE EXCLUDED.opted_out_at >= contact_opt_out_hashes.opted_out_at`

	// Their queued mail: the rows noted with their id, and the rows noted with no contact
	// at the address they hold, which the lock on their row keeps theirs.
	deleteExpiredQueuedMailSQL = `DELETE FROM email_queue q
		USING unnest($1::uuid[], $2::text[]) AS doomed(id, email)
		WHERE q.contact_id = doomed.id OR (q.contact_id IS NULL AND q.contact_email = doomed.email)`
)

// DeleteExpiredContacts runs the short transaction of the batch erasure. The contacts are
// locked and checked again (one may have engaged since it was listed); those still expired
// get an erasure request for the rest of their history, then lose their list rows (opt-outs
// hashed), their queued mail, their segment memberships and their contact row. The rest of
// their history is erased from the requests afterwards, statement by statement: a crash
// leaves the requests to finish from.
func (r *dataRetentionRepository) DeleteExpiredContacts(ctx context.Context, workspaceID, runID string, q domain.ExpiredContactsQuery, contactIDs []string) ([]string, int64, error) {
	if len(contactIDs) == 0 {
		return nil, 0, nil
	}
	db, err := r.db(ctx, workspaceID)
	if err != nil {
		return nil, 0, err
	}
	var deleted, emails []string
	var optOuts int64
	q.AfterContactID = "" // the recheck covers the given contacts, wherever the listing stood
	err = r.inPurge(ctx, db, func(tx *sql.Tx) error {
		// The exemptions are locked for the transaction and checked again: an exempt list or
		// segment deleted since the run started, or a segment being rebuilt, would let its
		// members through the NOT EXISTS below. Deleting or rebuilding one waits for this
		// transaction; one already gone stops the category.
		if err := lockExemptions(ctx, tx, q.ExemptListIDs, q.ExemptSegmentIDs); err != nil {
			return err
		}
		if r.sending != nil {
			// Locked in a statement of their own: the check that follows sees whatever they did until then.
			if _, err := tx.ExecContext(ctx, `SELECT 1 FROM contacts WHERE id = ANY($1::uuid[]) ORDER BY id FOR UPDATE`, pq.Array(contactIDs)); err != nil {
				return fmt.Errorf("failed to lock expired contacts: %w", err)
			}
		}
		args := append(expiredArgs(q), pq.Array(contactIDs))
		rows, err := tx.QueryContext(ctx, `SELECT c.id::text, c.email `+expiredContactsFrom+`c.id = ANY($6::uuid[]) AND `+expiredContactPredicate+`
			ORDER BY c.id
			FOR UPDATE OF c`, args...)
		if err != nil {
			return fmt.Errorf("failed to lock expired contacts: %w", err)
		}
		for rows.Next() {
			var id, email string
			if err := rows.Scan(&id, &email); err != nil {
				_ = rows.Close()
				return err
			}
			deleted = append(deleted, id)
			emails = append(emails, email)
		}
		_ = rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if len(deleted) == 0 {
			return nil
		}
		doomed, addresses := pq.Array(deleted), pq.Array(emails)
		deleteListRows := deleteExpiredListRowsSQL
		if r.sending != nil {
			deleteListRows = onlyUnsubscribes.Replace(deleteListRows)
			if err := emptyUnnamedMessages(ctx, tx, emails); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, dateLeftAddressesSQL, addresses); err != nil {
				return fmt.Errorf("failed to date the addresses of expired contacts: %w", err)
			}
		}
		result, err := tx.ExecContext(ctx, deleteListRows, doomed, addresses, string(domain.OptOutHashSourceRetention))
		if err != nil {
			return fmt.Errorf("failed to record opt-out hashes: %w", err)
		}
		if optOuts, err = result.RowsAffected(); err != nil {
			return err
		}
		// The sending engine ends the emails that wait from the requests, one by one: their last
		// check finds nobody meanwhile.
		if r.sending == nil {
			if _, err := tx.ExecContext(ctx, deleteExpiredQueuedMailSQL, doomed, addresses); err != nil {
				return fmt.Errorf("failed to delete expired contacts: %w", err)
			}
		}
		for _, statement := range []string{
			`DELETE FROM contact_segments WHERE contact_id = ANY($1::uuid[])`,
			`DELETE FROM contacts WHERE id = ANY($1::uuid[])`,
			// Their links to companies, under the same locks; the purge records no timeline.
			`DELETE FROM contact_companies WHERE contact_id = ANY($1::uuid[])`,
		} {
			if _, err := tx.ExecContext(ctx, statement, doomed); err != nil {
				return fmt.Errorf("failed to delete expired contacts: %w", err)
			}
		}
		// Last, so that each request carries the time its contact was deleted.
		if _, err := tx.ExecContext(ctx, queueExpiredContactsSQL, doomed, addresses, runID); err != nil {
			return fmt.Errorf("failed to queue the erasure: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, 0, err
	}
	return deleted, optOuts, nil
}

func lockExemptions(ctx context.Context, tx *sql.Tx, listIDs, segmentIDs []string) error {
	check := func(query string, ids []string) error {
		if len(ids) == 0 {
			return nil
		}
		want := map[string]struct{}{}
		for _, id := range ids {
			want[id] = struct{}{}
		}
		var found int
		if err := tx.QueryRowContext(ctx, query, pq.Array(ids)).Scan(&found); err != nil {
			return err
		}
		if found != len(want) {
			return domain.ErrRetentionExemptionUnavailable
		}
		return nil
	}
	if err := check(`SELECT COUNT(*) FROM (SELECT id FROM lists WHERE id = ANY($1::text[]) AND deleted_at IS NULL FOR SHARE) l`, listIDs); err != nil {
		return err
	}
	return check(`SELECT COUNT(*) FROM (SELECT id FROM segments WHERE id = ANY($1::text[]) AND status = 'active' FOR SHARE) s`, segmentIDs)
}

func (r *dataRetentionRepository) Requeue(ctx context.Context, workspaceID, requestID string) error {
	db, err := r.db(ctx, workspaceID)
	if err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx, `UPDATE data_retention_erasure_queue SET enqueued_at = NOW() WHERE id = $1::uuid`, requestID); err != nil {
		return fmt.Errorf("failed to requeue: %w", err)
	}
	return nil
}

// The requests whose contact still exists are left out before the limit: a manual deletion
// that stopped before the contact row leaves its request for as long as the contact lives,
// and any number of those must not hide the requests to finish.
const erasureQueueSQL = `SELECT q.id::text, q.email, COALESCE(q.contact_id::text, ''), q.enqueued_at
	FROM data_retention_erasure_queue q
	WHERE (q.contact_id IS NULL OR NOT EXISTS (SELECT 1 FROM contacts c WHERE c.id = q.contact_id))
	AND q.enqueued_at <= $1
	AND ($2::timestamptz IS NULL OR (q.enqueued_at, q.id) > ($2::timestamptz, $3::uuid))
	ORDER BY q.enqueued_at, q.id LIMIT $4`

func (r *dataRetentionRepository) ErasureQueueBound(ctx context.Context, workspaceID string) (time.Time, error) {
	db, err := r.db(ctx, workspaceID)
	if err != nil {
		return time.Time{}, err
	}
	var now time.Time
	if err := db.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return time.Time{}, fmt.Errorf("failed to read the time of the database: %w", err)
	}
	return now, nil
}

func (r *dataRetentionRepository) ErasureQueue(ctx context.Context, workspaceID string, until time.Time, after *domain.ErasureRequest, limit int) ([]domain.ErasureRequest, error) {
	db, err := r.db(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	var afterTime, afterID interface{}
	if after != nil {
		afterTime, afterID = after.EnqueuedAt, after.ID
	}
	rows, err := db.QueryContext(ctx, erasureQueueSQL, until, afterTime, afterID, limit)
	if err != nil {
		return nil, fmt.Errorf("failed to read the erasure queue: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var requests []domain.ErasureRequest
	for rows.Next() {
		var request domain.ErasureRequest
		if err := rows.Scan(&request.ID, &request.Email, &request.ContactID, &request.EnqueuedAt); err != nil {
			return nil, err
		}
		requests = append(requests, request)
	}
	return requests, rows.Err()
}

// The purge statement of each category: $1 the date before which rows go, $2 the batch size.
// Each selects a bounded batch by its own date and deletes it by primary key.
var purgeStatements = map[domain.RetentionCategory]string{
	domain.RetentionContactTimeline: `WITH doomed AS (
			SELECT id FROM contact_timeline WHERE created_at < $1 ORDER BY created_at LIMIT $2
		)
		DELETE FROM contact_timeline t USING doomed WHERE t.id = doomed.id`,
	domain.RetentionInboundWebhookEvents: `WITH doomed AS (
			SELECT id FROM inbound_webhook_events WHERE timestamp < $1 ORDER BY timestamp LIMIT $2
		)
		DELETE FROM inbound_webhook_events t USING doomed WHERE t.id = doomed.id`,
	domain.RetentionWebhookDeliveries: `WITH doomed AS (
			SELECT id FROM webhook_deliveries WHERE created_at < $1 ORDER BY created_at LIMIT $2
		)
		DELETE FROM webhook_deliveries t USING doomed WHERE t.id = doomed.id`,
	// The rows the queue gave up on, as its own sweep selects them.
	domain.RetentionFailedEmails: `WITH doomed AS (
			SELECT id FROM email_queue
			WHERE status = 'failed' AND next_retry_at IS NULL AND processed_at IS NOT NULL AND processed_at < $1
			ORDER BY processed_at LIMIT $2
		)
		DELETE FROM email_queue t USING doomed WHERE t.id = doomed.id`,
	// Finished journeys only (their node executions cascade). Never the trigger log: it is
	// what keeps a "once" automation from enrolling a contact twice.
	domain.RetentionAutomationHistory: `WITH doomed AS (
			SELECT id FROM contact_automations
			WHERE status IN ('completed', 'exited', 'failed') AND entered_at < $1
			ORDER BY entered_at LIMIT $2
		)
		DELETE FROM contact_automations t USING doomed WHERE t.id = doomed.id`,
	// Designated events are folded into the contact's engagement date before they go (D10),
	// so the custom-events period cannot shorten a contact's clock. $3 holds the names.
	domain.RetentionCustomEvents: `WITH doomed AS (
			SELECT event_name, external_id, contact_id, occurred_at, deleted_at FROM custom_events
			WHERE occurred_at < $1 OR (deleted_at IS NOT NULL AND deleted_at < $1)
			ORDER BY occurred_at LIMIT $2
			FOR UPDATE
		), folded AS (
			INSERT INTO contact_engagement (contact_id, last_engaged_at)
			SELECT d.contact_id, MAX(LEAST(d.occurred_at, NOW())) FROM doomed d
			WHERE d.event_name = ANY($3::text[]) AND d.deleted_at IS NULL
				AND EXISTS (SELECT 1 FROM contacts c WHERE c.id = d.contact_id FOR KEY SHARE)
			GROUP BY d.contact_id
			ORDER BY d.contact_id
			ON CONFLICT (contact_id) DO UPDATE
			SET last_engaged_at = GREATEST(contact_engagement.last_engaged_at, EXCLUDED.last_engaged_at)
		)
		DELETE FROM custom_events ce USING doomed d
		WHERE ce.event_name = d.event_name AND ce.external_id = d.external_id`,
}

// With the sending engine, a journey stays while one of its emails can still leave: the last check of the
// email reads it. The email is stored with the end of its journey, so whoever sees one sees the other.
// In no order: sorting would read every journey and its emails again for each slice.
const (
	finishedJourneysSQL = `FROM contact_automations ca
		WHERE ca.status IN ('completed', 'exited', 'failed') AND ca.entered_at < $1 AND NOT ` + journeyEmailCanLeaveSQL
	purgeFinishedJourneysSQL = `WITH doomed AS (SELECT ca.id ` + finishedJourneysSQL + ` LIMIT $2)
		DELETE FROM contact_automations t USING doomed WHERE t.id = doomed.id`
	countFinishedJourneysSQL = `SELECT COUNT(*) ` + finishedJourneysSQL
)

var countStatements = map[domain.RetentionCategory]string{
	domain.RetentionMessageHistory:       `SELECT COUNT(*) FROM message_history WHERE created_at < $1 AND contact_email <> 'DELETED_EMAIL'`,
	domain.RetentionContactTimeline:      `SELECT COUNT(*) FROM contact_timeline WHERE created_at < $1`,
	domain.RetentionInboundWebhookEvents: `SELECT COUNT(*) FROM inbound_webhook_events WHERE timestamp < $1`,
	domain.RetentionWebhookDeliveries:    `SELECT COUNT(*) FROM webhook_deliveries WHERE created_at < $1`,
	domain.RetentionFailedEmails: `SELECT COUNT(*) FROM email_queue
		WHERE status = 'failed' AND next_retry_at IS NULL AND processed_at IS NOT NULL AND processed_at < $1`,
	domain.RetentionAutomationHistory: `SELECT COUNT(*) FROM contact_automations
		WHERE status IN ('completed', 'exited', 'failed') AND entered_at < $1`,
	domain.RetentionCustomEvents: `SELECT COUNT(*) FROM custom_events
		WHERE occurred_at < $1 OR (deleted_at IS NOT NULL AND deleted_at < $1)`,
}

// redactMessageHistorySQL redacts a batch of messages older than $1, walking a keyset cursor
// on (created_at, id) that starts after ($2, $3). It wipes what P5 lists and keeps the row,
// whose timestamps the broadcast statistics read. The attachment files only these messages
// held are deleted with them; one another message or a queued email still names is kept.
// It returns the rows redacted and the new cursor.
const redactMessageHistorySQL = `WITH batch AS (
		SELECT id, created_at FROM message_history
		WHERE created_at < $1 AND (created_at, id) > ($2::timestamptz, $3::varchar)
			AND contact_email <> 'DELETED_EMAIL'
		ORDER BY created_at, id
		LIMIT $4
	), files AS (
		SELECT DISTINCT elem->>'checksum' AS checksum
		FROM message_history mh
		JOIN batch b ON b.id = mh.id,
			jsonb_array_elements(CASE WHEN jsonb_typeof(mh.attachments) = 'array' THEN mh.attachments ELSE '[]'::jsonb END) elem
	), redacted AS (
		UPDATE message_history mh
		SET contact_email = 'DELETED_EMAIL', contact_id = NULL, clicked_links = NULL, message_data = '{}'::jsonb,
			channel_options = NULL, status_info = NULL, attachments = NULL
		FROM batch b WHERE mh.id = b.id
		RETURNING mh.id
	), gone_files AS (
		DELETE FROM message_attachments a
		USING files f
		WHERE a.checksum = f.checksum
		AND NOT EXISTS (
			SELECT 1 FROM message_history other
			WHERE other.id NOT IN (SELECT id FROM batch)
			AND other.attachments @> jsonb_build_array(jsonb_build_object('checksum', a.checksum))
		)
		AND NOT EXISTS (SELECT 1 FROM email_queue q WHERE strpos(q.payload::text, a.checksum) > 0)
	), last AS (
		SELECT created_at, id FROM batch ORDER BY created_at DESC, id DESC LIMIT 1
	)
	SELECT (SELECT COUNT(*) FROM redacted), (SELECT created_at FROM last), (SELECT id FROM last)`

// timelineCreatedAtIndex is the plain index the timeline purge needs (the partial
// idx_contact_timeline_billable leaves out web rows). It is built CONCURRENTLY the first time
// the category runs on a workspace, not by the migration: a blocking build on the busiest
// table would stop writes, and every workspace would pay it for an opt-in feature.
const timelineCreatedAtIndex = "idx_contact_timeline_created_at"

func (r *dataRetentionRepository) ensureTimelineIndex(ctx context.Context, db *sql.DB) error {
	var valid sql.NullBool
	err := db.QueryRowContext(ctx, `SELECT i.indisvalid FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid
		WHERE c.relname = $1`, timelineCreatedAtIndex).Scan(&valid)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err == nil && valid.Bool {
		return nil
	}
	if err == nil {
		// A build interrupted earlier leaves an invalid index behind.
		if _, err := db.ExecContext(ctx, `DROP INDEX CONCURRENTLY IF EXISTS `+timelineCreatedAtIndex); err != nil {
			return err
		}
	}
	_, err = db.ExecContext(ctx, `CREATE INDEX CONCURRENTLY IF NOT EXISTS `+timelineCreatedAtIndex+` ON contact_timeline(created_at)`)
	return err
}

func (r *dataRetentionRepository) PurgeCategory(ctx context.Context, workspaceID string, category domain.RetentionCategory, before time.Time, limit int, engagementEventNames []string) (int64, error) {
	db, err := r.db(ctx, workspaceID)
	if err != nil {
		return 0, err
	}
	statement, ok := purgeStatements[category]
	if r.sending != nil && category == domain.RetentionAutomationHistory {
		statement = purgeFinishedJourneysSQL
	}
	if !ok {
		return 0, fmt.Errorf("no purge statement for %s", category)
	}
	if category == domain.RetentionContactTimeline {
		if err := r.ensureTimelineIndex(ctx, db); err != nil {
			return 0, fmt.Errorf("failed to build the timeline index: %w", err)
		}
	}
	args := []interface{}{before, limit}
	if category == domain.RetentionCustomEvents {
		args = append(args, pq.Array(nonNil(engagementEventNames)))
	}
	var affected int64
	err = r.inPurge(ctx, db, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, statement, args...)
		if err != nil {
			return err
		}
		affected, err = result.RowsAffected()
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("failed to purge %s: %w", category, err)
	}
	return affected, nil
}

func (r *dataRetentionRepository) redactMessageHistory(ctx context.Context, db *sql.DB, before time.Time, limit int) (int64, error) {
	var redacted int64
	err := inPurge(ctx, db, func(tx *sql.Tx) error {
		var cursorAt sql.NullTime
		var cursorID sql.NullString
		err := tx.QueryRowContext(ctx, `SELECT message_history_cursor_at, message_history_cursor_id FROM data_retention_state WHERE id = 1 FOR UPDATE`).
			Scan(&cursorAt, &cursorID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		from := time.Time{}
		if cursorAt.Valid {
			from = cursorAt.Time
		}
		var lastAt sql.NullTime
		var lastID sql.NullString
		if err := tx.QueryRowContext(ctx, redactMessageHistorySQL, before, from, cursorID.String, limit).Scan(&redacted, &lastAt, &lastID); err != nil {
			return err
		}
		if !lastAt.Valid {
			return nil
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO data_retention_state (id, message_history_cursor_at, message_history_cursor_id) VALUES (1, $1, $2)
			ON CONFLICT (id) DO UPDATE SET message_history_cursor_at = EXCLUDED.message_history_cursor_at,
				message_history_cursor_id = EXCLUDED.message_history_cursor_id`, lastAt.Time, lastID.String)
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("failed to redact message history: %w", err)
	}
	return redacted, nil
}

func (r *dataRetentionRepository) EmptyOldMessages(ctx context.Context, workspaceID string, before time.Time, from domain.OldMessagesPosition, limit int) (int64, domain.OldMessagesPosition, bool, error) {
	if r.sending != nil {
		return r.sending.emptyOldMessages(ctx, workspaceID, before, from, limit)
	}
	db, err := r.db(ctx, workspaceID)
	if err != nil {
		return 0, from, false, err
	}
	redacted, err := r.redactMessageHistory(ctx, db, before, limit)
	return redacted, from, redacted >= int64(limit), err
}

func (r *dataRetentionRepository) CountCategory(ctx context.Context, workspaceID string, category domain.RetentionCategory, before time.Time) (int64, error) {
	db, err := r.db(ctx, workspaceID)
	if err != nil {
		return 0, err
	}
	statement, ok := countStatements[category]
	if r.sending != nil && category == domain.RetentionAutomationHistory {
		statement = countFinishedJourneysSQL
	}
	if !ok {
		return 0, fmt.Errorf("no count statement for %s", category)
	}
	var n int64
	if err := db.QueryRowContext(ctx, statement, before).Scan(&n); err != nil {
		return 0, fmt.Errorf("failed to count %s: %w", category, err)
	}
	return n, nil
}

func monthStart(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}

func (r *dataRetentionRepository) WebAnalyticsMonthsBefore(ctx context.Context, workspaceID string, month time.Time) ([]time.Time, error) {
	db, err := r.db(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT c.relname FROM pg_inherits i
		JOIN pg_class c ON c.oid = i.inhrelid
		JOIN pg_class p ON p.oid = i.inhparent
		WHERE p.relname IN ('web_sessions', 'web_pages', 'web_goals')`)
	if err != nil {
		return nil, fmt.Errorf("failed to list web analytics partitions: %w", err)
	}
	defer func() { _ = rows.Close() }()
	limit := monthStart(month)
	seen := map[time.Time]struct{}{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		if _, m, ok := schema.ParseWebAnalyticsPartitionName(name); ok && m.Before(limit) {
			seen[m] = struct{}{}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	months := make([]time.Time, 0, len(seen))
	for m := range seen {
		months = append(months, m)
	}
	sort.Slice(months, func(i, j int) bool { return months[i].Before(months[j]) })
	return months, nil
}

// DropWebAnalyticsMonth drops one month's partitions with a short lock_timeout: a DROP takes
// an ACCESS EXCLUSIVE lock on the parent and would otherwise queue behind a dashboard read,
// stalling ingestion behind it. A timeout fails the month, which the next run retries.
func (r *dataRetentionRepository) DropWebAnalyticsMonth(ctx context.Context, workspaceID string, month time.Time, now time.Time) error {
	month = monthStart(month)
	if !month.Before(monthStart(now)) {
		return fmt.Errorf("refusing to drop the web analytics partitions of %s: not a past month", month.Format("2006-01"))
	}
	db, err := r.db(ctx, workspaceID)
	if err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SET LOCAL lock_timeout = '5s'`); err != nil {
		return err
	}
	for _, table := range []string{"web_goals", "web_pages", "web_sessions"} {
		name := schema.WebAnalyticsPartitionName(table, month)
		if _, _, ok := schema.ParseWebAnalyticsPartitionName(name); !ok {
			return fmt.Errorf("unexpected partition name %q", name)
		}
		if _, err := tx.ExecContext(ctx, `DROP TABLE IF EXISTS `+pq.QuoteIdentifier(name)); err != nil {
			return fmt.Errorf("failed to drop %s: %w", name, err)
		}
	}
	return tx.Commit()
}

// WriteContactPolicyMirror writes the mirror and marks the segments that use the retention
// condition for a rebuild in the same transaction: their members change with the policy.
func (r *dataRetentionRepository) WriteContactPolicyMirror(ctx context.Context, workspaceID string, mirror domain.ContactPolicyMirror) error {
	db, err := r.db(ctx, workspaceID)
	if err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `INSERT INTO data_retention_state (id, contacts_days, exempt_list_ids, exempt_segment_ids,
			engagement_event_names, contacts_pending_days, contacts_pending_at, pending_exempt_list_ids,
			pending_exempt_segment_ids, pending_engagement_event_names)
		VALUES (1, $1, $2, $3, $4, $5, $6, $7, $8, $9)
		ON CONFLICT (id) DO UPDATE SET contacts_days = EXCLUDED.contacts_days,
			exempt_list_ids = EXCLUDED.exempt_list_ids, exempt_segment_ids = EXCLUDED.exempt_segment_ids,
			engagement_event_names = EXCLUDED.engagement_event_names,
			contacts_pending_days = EXCLUDED.contacts_pending_days, contacts_pending_at = EXCLUDED.contacts_pending_at,
			pending_exempt_list_ids = EXCLUDED.pending_exempt_list_ids,
			pending_exempt_segment_ids = EXCLUDED.pending_exempt_segment_ids,
			pending_engagement_event_names = EXCLUDED.pending_engagement_event_names`,
		mirror.Days, pq.Array(nonNil(mirror.ExemptListIDs)), pq.Array(nonNil(mirror.ExemptSegmentIDs)),
		pq.Array(nonNil(mirror.EngagementEventNames)), mirror.PendingDays, mirror.PendingAt,
		pq.Array(nonNil(mirror.PendingExemptListIDs)), pq.Array(nonNil(mirror.PendingExemptSegmentIDs)),
		pq.Array(nonNil(mirror.PendingEngagementEventNames))); err != nil {
		return fmt.Errorf("failed to write the contact policy mirror: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE segments SET recompute_after = NOW()
		WHERE status <> 'deleted' AND jsonb_path_exists(tree, '$.** ? (@.source == "retention")')`); err != nil {
		return fmt.Errorf("failed to queue the segments that use the retention condition: %w", err)
	}
	return tx.Commit()
}

func (r *dataRetentionRepository) SegmentsUsingRetentionCondition(ctx context.Context, workspaceID string, segmentIDs []string) ([]string, error) {
	if len(segmentIDs) == 0 {
		return nil, nil
	}
	db, err := r.db(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT id FROM segments
		WHERE id = ANY($1::text[]) AND jsonb_path_exists(tree, '$.** ? (@.source == "retention")') ORDER BY id`, pq.Array(segmentIDs))
	if err != nil {
		return nil, fmt.Errorf("failed to check the exempt segments: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (r *dataRetentionRepository) CustomEventNames(ctx context.Context, workspaceID string, limit int) ([]string, error) {
	db, err := r.db(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	// A skip scan along the primary key (event_name, external_id): one index probe per
	// distinct name, rather than reading every event. Soft-deleted events are not filtered out:
	// a name they carry is still a name the workspace sends.
	rows, err := db.QueryContext(ctx, `WITH RECURSIVE names AS (
			(SELECT event_name FROM custom_events ORDER BY event_name LIMIT 1)
			UNION ALL
			SELECT (SELECT c.event_name FROM custom_events c WHERE c.event_name > n.event_name ORDER BY c.event_name LIMIT 1)
			FROM names n WHERE n.event_name IS NOT NULL
		)
		SELECT event_name FROM names WHERE event_name IS NOT NULL LIMIT $1`, limit)
	if err != nil {
		return nil, fmt.Errorf("failed to list custom event names: %w", err)
	}
	defer func() { _ = rows.Close() }()
	names := []string{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		names = append(names, name)
	}
	return names, rows.Err()
}

func (r *dataRetentionRepository) BackfillCompleted(ctx context.Context, workspaceID string) (bool, error) {
	db, err := r.db(ctx, workspaceID)
	if err != nil {
		return false, err
	}
	var done bool
	err = db.QueryRowContext(ctx, `SELECT backfill_completed_at IS NOT NULL FROM data_retention_state WHERE id = 1`).Scan(&done)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("failed to read the engagement backfill state: %w", err)
	}
	return done, nil
}

func (r *dataRetentionRepository) MissingExemptions(ctx context.Context, workspaceID string, listIDs, segmentIDs []string) ([]string, error) {
	if len(listIDs) == 0 && len(segmentIDs) == 0 {
		return nil, nil
	}
	db, err := r.db(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	found := map[string]bool{}
	collect := func(query string, ids []string, prefix string) error {
		if len(ids) == 0 {
			return nil
		}
		rows, err := db.QueryContext(ctx, query, pq.Array(ids))
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			found[prefix+id] = true
		}
		return rows.Err()
	}
	if err := collect(`SELECT id FROM lists WHERE id = ANY($1::text[]) AND deleted_at IS NULL`, listIDs, "list:"); err != nil {
		return nil, fmt.Errorf("failed to check the exempt lists: %w", err)
	}
	// A segment being rebuilt has an incomplete membership: not to be trusted as an exemption.
	if err := collect(`SELECT id FROM segments WHERE id = ANY($1::text[]) AND status = 'active'`, segmentIDs, "segment:"); err != nil {
		return nil, fmt.Errorf("failed to check the exempt segments: %w", err)
	}
	var missing []string
	for _, id := range listIDs {
		if !found["list:"+id] {
			missing = append(missing, "list:"+id)
		}
	}
	for _, id := range segmentIDs {
		if !found["segment:"+id] {
			missing = append(missing, "segment:"+id)
		}
	}
	return missing, nil
}

// retentionLockKey is the advisory lock of a workspace's retention run. Each workspace has its
// own database, so one key per database is enough.
const retentionLockKey = "notifuse.data_retention"

// TryLock takes a session-level advisory lock on a connection of its own, held for the whole
// run. Behind a transaction-mode pooler a session lock does not hold; the docs say so.
func (r *dataRetentionRepository) TryLock(ctx context.Context, workspaceID string) (func(), bool, error) {
	db, err := r.db(ctx, workspaceID)
	if err != nil {
		return nil, false, err
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, false, fmt.Errorf("failed to take a connection for the retention lock: %w", err)
	}
	var ok bool
	if err := conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock(hashtext($1))`, retentionLockKey).Scan(&ok); err != nil {
		_ = conn.Close()
		return nil, false, fmt.Errorf("failed to take the retention lock: %w", err)
	}
	if !ok {
		_ = conn.Close()
		return nil, false, nil
	}
	release := func() {
		// A fresh context: the run's may be cancelled by then, and the lock must go.
		unlockCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = conn.ExecContext(unlockCtx, `SELECT pg_advisory_unlock(hashtext($1))`, retentionLockKey)
		_ = conn.Close()
	}
	return release, true, nil
}

func (r *dataRetentionRepository) InsertRun(ctx context.Context, workspaceID string, run *domain.RetentionRun) error {
	db, err := r.db(ctx, workspaceID)
	if err != nil {
		return err
	}
	policy, err := json.Marshal(run.Policy)
	if err != nil {
		return err
	}
	// A run still "running" here was cut short (a restart, a crash): the caller holds the
	// workspace's lock, so no other run is in progress.
	if _, err := db.ExecContext(ctx, `UPDATE data_retention_runs SET status = 'failed', finished_at = NOW(),
		error = 'interrupted before it finished' WHERE status = 'running'`); err != nil {
		return fmt.Errorf("failed to close interrupted retention runs: %w", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO data_retention_runs (id, started_at, status, policy) VALUES ($1, $2, $3, $4)`,
		run.ID, run.StartedAt, string(run.Status), policy); err != nil {
		return fmt.Errorf("failed to record the retention run: %w", err)
	}
	return nil
}

func (r *dataRetentionRepository) FinishRun(ctx context.Context, workspaceID string, run *domain.RetentionRun) error {
	db, err := r.db(ctx, workspaceID)
	if err != nil {
		return err
	}
	results, err := json.Marshal(run.Results)
	if err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx, `UPDATE data_retention_runs SET finished_at = $2, status = $3, results = $4, error = NULLIF($5, '') WHERE id = $1`,
		run.ID, run.FinishedAt, string(run.Status), results, run.Error); err != nil {
		return fmt.Errorf("failed to record the retention run: %w", err)
	}
	return nil
}

func (r *dataRetentionRepository) ListRuns(ctx context.Context, workspaceID string, limit int) ([]*domain.RetentionRun, error) {
	db, err := r.db(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT id, started_at, finished_at, status, policy, results, COALESCE(error, '')
		FROM data_retention_runs ORDER BY started_at DESC LIMIT $1`, limit)
	if err != nil {
		return nil, fmt.Errorf("failed to list retention runs: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var runs []*domain.RetentionRun
	for rows.Next() {
		run := &domain.RetentionRun{}
		var finished sql.NullTime
		var status string
		var policy, results []byte
		if err := rows.Scan(&run.ID, &run.StartedAt, &finished, &status, &policy, &results, &run.Error); err != nil {
			return nil, err
		}
		run.Status = domain.RetentionRunStatus(status)
		if finished.Valid {
			t := finished.Time
			run.FinishedAt = &t
		}
		if err := json.Unmarshal(policy, &run.Policy); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(results, &run.Results); err != nil {
			return nil, err
		}
		runs = append(runs, run)
	}
	return runs, rows.Err()
}
