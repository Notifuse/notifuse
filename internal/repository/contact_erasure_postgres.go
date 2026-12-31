package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/lib/pq"

	"github.com/Notifuse/notifuse/internal/domain"
)

type contactErasureRepository struct {
	workspaceRepo domain.WorkspaceRepository
	// sendingSchema tells that the workspaces have the tables of the sending engine.
	sendingSchema bool
}

// ContactErasureOption changes how the contact erasure repository works.
type ContactErasureOption func(*contactErasureRepository)

// WithSendingSchema makes it forget what the sending engine knows of an address as well.
func WithSendingSchema() ContactErasureOption {
	return func(r *contactErasureRepository) { r.sendingSchema = true }
}

// NewContactErasureRepository creates the PostgreSQL contact erasure repository.
func NewContactErasureRepository(workspaceRepo domain.WorkspaceRepository, options ...ContactErasureOption) domain.ContactErasureRepository {
	r := &contactErasureRepository{workspaceRepo: workspaceRepo}
	for _, option := range options {
		option(r)
	}
	return r
}

// The hash is computed by contact_opt_out_hash() in SQL only, never in Go: Go's
// strings.ToLower and PostgreSQL's lower() can differ, and the restore trigger hashes with
// the SQL function. The rows are deleted and hashed in one statement: the DELETE locks them,
// so an opt-out written meanwhile waits and is then either hashed or never deleted. $1 is
// the contact, $2 the address it holds (read under the lock on its row), $3 the source.
const deleteListRowsKeepingOptOutsSQL = `WITH gone AS (
		DELETE FROM contact_lists WHERE contact_id = $1::uuid
		RETURNING list_id, status, deleted_at, updated_at
	)
	INSERT INTO contact_opt_out_hashes (email_hash, list_id, status, removed, opted_out_at, recorded_at, source)
	SELECT contact_opt_out_hash($2), gone.list_id, gone.status, gone.deleted_at IS NOT NULL, gone.updated_at, NOW(), $3
	FROM gone
	WHERE gone.status IN ('unsubscribed', 'bounced', 'complained')
	ON CONFLICT (email_hash, list_id) DO UPDATE
	SET status = EXCLUDED.status, removed = EXCLUDED.removed, opted_out_at = EXCLUDED.opted_out_at,
		recorded_at = EXCLUDED.recorded_at, source = EXCLUDED.source
	WHERE EXCLUDED.opted_out_at >= contact_opt_out_hashes.opted_out_at`

// onlyUnsubscribes makes a statement that keeps the opt-outs of deleted contacts keep the unsubscribes alone,
// for the sending engine: nothing else closes a list, and a bounce must not replace an unsubscribe.
var onlyUnsubscribes = strings.NewReplacer(
	`.status IN ('unsubscribed', 'bounced', 'complained')`, `.status = 'unsubscribed'`,
	`WHERE EXCLUDED.opted_out_at >= contact_opt_out_hashes.opted_out_at`, `WHERE EXCLUDED.opted_out_at >= contact_opt_out_hashes.opted_out_at OR contact_opt_out_hashes.status <> 'unsubscribed'`)

const forgetOptOutHashesSQL = `DELETE FROM contact_opt_out_hashes WHERE email_hash = contact_opt_out_hash($1)`

// activeSuppressionSQL is true of an address a that something still stops.
const activeSuppressionSQL = `EXISTS (SELECT 1 FROM suppressions s WHERE s.address_hash = a.address_hash AND s.active)`

// leaveAddressSQL is what the deletion of a contact leaves of its address: why it is stopped, for as long
// from now as the opt-outs are kept, or nothing when nothing stops it. Whoever writes about the address
// holds its row in address_states, which is locked first.
var leaveAddressSQL = []string{
	`UPDATE address_states SET last_activity_at = clock_timestamp() WHERE address_hash = contact_opt_out_hash($1)`,
	`DELETE FROM soft_bounces WHERE address_hash = contact_opt_out_hash($1)`,
	`DELETE FROM suppressions a WHERE a.address_hash = contact_opt_out_hash($1) AND NOT ` + activeSuppressionSQL,
	`DELETE FROM address_states a WHERE a.address_hash = contact_opt_out_hash($1) AND NOT ` + activeSuppressionSQL,
}

// forgetAddressSQL forgets what the sending engine knows of an address, in the same order.
var forgetAddressSQL = []string{
	`DELETE FROM address_states WHERE address_hash = contact_opt_out_hash($1)`,
	`DELETE FROM suppressions WHERE address_hash = contact_opt_out_hash($1)`,
	`DELETE FROM soft_bounces WHERE address_hash = contact_opt_out_hash($1)`,
}

// forgetAddress runs the statements that forget an address, when the workspaces have what they delete.
func (r *contactErasureRepository) forgetAddress(ctx context.Context, tx *sql.Tx, email string, forgetAddressSQL []string) error {
	if !r.sendingSchema {
		return nil
	}
	for _, statement := range forgetAddressSQL {
		if _, err := tx.ExecContext(ctx, statement, email); err != nil {
			return fmt.Errorf("failed to forget the address: %w", err)
		}
	}
	return nil
}

// The unique index on contact_id is partial, and PostgreSQL only takes it for the conflict
// with its predicate repeated. A request that exists keeps its address: the deletion writes the
// one it reads with the contact row locked, and a call that read the contact before a change of
// address must not replace that one.
const openErasureRequestSQL = `INSERT INTO data_retention_erasure_queue (email, contact_id)
	VALUES ($1, $2::uuid)
	ON CONFLICT (contact_id) WHERE contact_id IS NOT NULL DO UPDATE SET email = data_retention_erasure_queue.email
	RETURNING id::text, email`

func (r *contactErasureRepository) OpenRequest(ctx context.Context, workspaceID, contactID, email string) (*domain.ErasureRequest, error) {
	db, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to get workspace connection: %w", err)
	}
	request := &domain.ErasureRequest{ContactID: contactID}
	if err := db.QueryRowContext(ctx, openErasureRequestSQL, email, contactID).Scan(&request.ID, &request.Email); err != nil {
		return nil, fmt.Errorf("failed to write the erasure request: %w", err)
	}
	return request, nil
}

func (r *contactErasureRepository) OpenRequestForAddress(ctx context.Context, workspaceID, email string) (*domain.ErasureRequest, error) {
	db, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to get workspace connection: %w", err)
	}
	request := &domain.ErasureRequest{Email: email}
	if err := db.QueryRowContext(ctx,
		`INSERT INTO data_retention_erasure_queue (email) VALUES ($1) RETURNING id::text`, email).Scan(&request.ID); err != nil {
		return nil, fmt.Errorf("failed to write the erasure request: %w", err)
	}
	return request, nil
}

// A request is resumable only when the contact it names is gone: the request of a contact
// that still exists (a deletion that stopped before the contact row, or one in progress)
// belongs to that contact, whatever address it shows.
const (
	resumableRequestsByIDSQL = `SELECT q.id::text, q.email, COALESCE(q.contact_id::text, '')
		FROM data_retention_erasure_queue q
		WHERE q.contact_id = $1::uuid
			AND NOT EXISTS (SELECT 1 FROM contacts c WHERE c.id = q.contact_id)
		ORDER BY q.enqueued_at, q.id`

	resumableRequestsByEmailSQL = `SELECT q.id::text, q.email, COALESCE(q.contact_id::text, '')
		FROM data_retention_erasure_queue q
		WHERE q.email = $1
			AND (q.contact_id IS NULL OR NOT EXISTS (SELECT 1 FROM contacts c WHERE c.id = q.contact_id))
			AND NOT EXISTS (SELECT 1 FROM contacts holder WHERE holder.email = $1)
		ORDER BY q.enqueued_at, q.id`
)

func (r *contactErasureRepository) ResumableRequests(ctx context.Context, workspaceID string, contact domain.ContactDesignation) ([]domain.ErasureRequest, error) {
	db, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to get workspace connection: %w", err)
	}
	query, arg := resumableRequestsByEmailSQL, contact.Email
	if contact.ContactID != "" {
		query, arg = resumableRequestsByIDSQL, contact.ContactID
	}
	rows, err := db.QueryContext(ctx, query, arg)
	if err != nil {
		return nil, fmt.Errorf("failed to read the erasure requests: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var requests []domain.ErasureRequest
	for rows.Next() {
		var request domain.ErasureRequest
		if err := rows.Scan(&request.ID, &request.Email, &request.ContactID); err != nil {
			return nil, fmt.Errorf("failed to read the erasure requests: %w", err)
		}
		requests = append(requests, request)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to read the erasure requests: %w", err)
	}
	return requests, nil
}

func (r *contactErasureRepository) RequestIsSettled(ctx context.Context, workspaceID, requestID string) (bool, error) {
	db, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return false, fmt.Errorf("failed to get workspace connection: %w", err)
	}
	var settled bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM data_retention_erasure_queue
			WHERE id = $1::uuid AND enqueued_at <= NOW() - make_interval(secs => $2)
		)`, requestID, domain.ErasureSettleTime.Seconds()).Scan(&settled); err != nil {
		return false, fmt.Errorf("failed to read the age of the erasure request: %w", err)
	}
	return settled, nil
}

func (r *contactErasureRepository) CloseRequest(ctx context.Context, workspaceID, requestID string) error {
	db, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to get workspace connection: %w", err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM data_retention_erasure_queue WHERE id = $1::uuid`, requestID); err != nil {
		return fmt.Errorf("failed to remove the erasure request: %w", err)
	}
	return nil
}

func (r *contactErasureRepository) DeleteContact(ctx context.Context, workspaceID string, request domain.ErasureRequest, forgetOptOuts bool, source domain.OptOutHashSource) (string, bool, error) {
	db, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return "", false, fmt.Errorf("failed to get workspace connection: %w", err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return "", false, fmt.Errorf("failed to begin the deletion: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// The lock makes an email change in progress finish first, and a later one wait and then
	// find no contact. The address read under it is the one the contact holds now, and
	// nobody else can have left an opt-out hash at it while the contact holds it.
	var email string
	err = tx.QueryRowContext(ctx, `SELECT email FROM contacts WHERE id = $1::uuid FOR UPDATE`, request.ContactID).Scan(&email)
	if errors.Is(err, sql.ErrNoRows) {
		return request.Email, false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("failed to lock the contact: %w", err)
	}

	if forgetOptOuts {
		if err := r.forgetAddress(ctx, tx, email, forgetAddressSQL); err != nil {
			return "", false, err
		}
		// Nothing is kept, not even a hash an earlier, interrupted attempt recorded.
		if _, err := tx.ExecContext(ctx, forgetOptOutHashesSQL, email); err != nil {
			return "", false, fmt.Errorf("failed to forget opt-out hashes: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM contact_lists WHERE contact_id = $1::uuid`, request.ContactID); err != nil {
			return "", false, fmt.Errorf("failed to delete contact list relationships: %w", err)
		}
	} else {
		if err := r.forgetAddress(ctx, tx, email, leaveAddressSQL); err != nil {
			return "", false, err
		}
		statement := deleteListRowsKeepingOptOutsSQL
		if r.sendingSchema {
			statement = onlyUnsubscribes.Replace(statement)
		}
		if _, err := tx.ExecContext(ctx, statement, request.ContactID, email, string(source)); err != nil {
			return "", false, fmt.Errorf("failed to record opt-out hashes: %w", err)
		}
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM contacts WHERE id = $1::uuid`, request.ContactID); err != nil {
		return "", false, fmt.Errorf("failed to delete contact: %w", err)
	}
	// Its links to companies go in the same transaction, under the contact's lock: a link
	// writer that comes after finds no contact, so no link is left behind.
	if _, err := tx.ExecContext(ctx, `DELETE FROM contact_companies WHERE contact_id = $1::uuid`, request.ContactID); err != nil {
		return "", false, fmt.Errorf("failed to delete the contact's company links: %w", err)
	}
	// The request keeps the address once the contact is gone, the one read under the lock,
	// and the time of the deletion. It comes last, with the time of the clock and not of the
	// transaction: any statement above may have waited for a lock.
	if _, err := tx.ExecContext(ctx,
		`UPDATE data_retention_erasure_queue SET email = $2, enqueued_at = clock_timestamp() WHERE id = $1::uuid`, request.ID, email); err != nil {
		return "", false, fmt.Errorf("failed to update the erasure request: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return "", false, fmt.Errorf("failed to delete contact: %w", err)
	}
	return email, true, nil
}

func (r *contactErasureRepository) ForgetOptOutHashes(ctx context.Context, workspaceID, email string) error {
	db, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to get workspace connection: %w", err)
	}
	if !r.sendingSchema {
		if _, err := db.ExecContext(ctx, forgetOptOutHashesSQL, email); err != nil {
			return fmt.Errorf("failed to forget opt-out hashes: %w", err)
		}
		return nil
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("failed to begin transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := r.forgetAddress(ctx, tx, email, forgetAddressSQL); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, forgetOptOutHashesSQL, email); err != nil {
		return fmt.Errorf("failed to forget opt-out hashes: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("failed to forget opt-out hashes: %w", err)
	}
	return nil
}

func (r *contactErasureRepository) DeleteJourneys(ctx context.Context, workspaceID, contactID string) error {
	db, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to get workspace connection: %w", err)
	}
	// automation_node_executions cascades from contact_automations. The trigger log goes
	// with the contact: it is what keeps a "once" automation from enrolling them again,
	// and a contact who comes back is a new contact.
	if _, err := db.ExecContext(ctx, `DELETE FROM contact_automations WHERE contact_id = $1::uuid`, contactID); err != nil {
		return fmt.Errorf("failed to delete automation journeys: %w", err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM automation_trigger_log WHERE contact_id = $1::uuid`, contactID); err != nil {
		return fmt.Errorf("failed to delete automation trigger log: %w", err)
	}
	return nil
}

func (r *contactErasureRepository) DeleteEngagement(ctx context.Context, workspaceID, contactID string) error {
	db, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to get workspace connection: %w", err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM contact_engagement WHERE contact_id = $1::uuid`, contactID); err != nil {
		return fmt.Errorf("failed to delete contact engagement: %w", err)
	}
	return nil
}

// A delivery written since 46.0 names its contact: at the top level of list, segment and
// email payloads, under contact for contact events, and under custom_event for custom
// events. It is chosen by that id alone. A delivery written before carries no id, only the
// address at the same three places: it is chosen by the address, and only if no contact
// holds it, since it may be the delivery of the contact that took the address since.
const (
	webhookDeliveryContactID = `COALESCE(d.payload->>'contact_id', d.payload->'contact'->>'id', d.payload->'custom_event'->>'contact_id')`
	webhookDeliveryHasEmail  = `(d.payload->>'email' = %[1]s OR d.payload->'contact'->>'email' = %[1]s OR d.payload->'custom_event'->>'email' = %[1]s)`
)

// deleteWebhookDeliveriesSQL keeps the two kinds of event the deletion itself sends:
// contact.deleted, and segment.left for each segment the contact leaves, which is how
// subscribers learn of it.
func deleteWebhookDeliveriesSQL(scope domain.ErasureScope) (string, []interface{}) {
	args := &statementArgs{}
	byID := ""
	if scope.ContactID != "" {
		byID = webhookDeliveryContactID + " = " + args.add(scope.ContactID) + " OR "
	}
	email := args.add(scope.Email)
	return `DELETE FROM webhook_deliveries d
	WHERE d.event_type NOT IN ('contact.deleted', 'segment.left')
	AND (` + byID + `(` + webhookDeliveryContactID + ` IS NULL
		AND ` + fmt.Sprintf(webhookDeliveryHasEmail, email) + `
		AND NOT EXISTS (SELECT 1 FROM contacts holder WHERE holder.email = ` + email + `)))`, args.values
}

func (r *contactErasureRepository) DeleteWebhookDeliveries(ctx context.Context, workspaceID string, scope domain.ErasureScope) (int64, error) {
	db, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return 0, fmt.Errorf("failed to get workspace connection: %w", err)
	}
	query, args := deleteWebhookDeliveriesSQL(scope)
	result, err := db.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, fmt.Errorf("failed to delete webhook deliveries: %w", err)
	}
	return result.RowsAffected()
}

// deleteWebhookDeliveriesOfSQL is deleteWebhookDeliveriesSQL for the contacts $1, gone, whose addresses were $2.
var deleteWebhookDeliveriesOfSQL = `WITH free AS MATERIALIZED (
		SELECT array_agg(gone.email) AS emails FROM unnest($2::text[]) AS gone(email) WHERE NOT EXISTS (SELECT 1 FROM contacts holder WHERE holder.email = gone.email)
	)
	DELETE FROM webhook_deliveries d
	WHERE d.event_type NOT IN ('contact.deleted', 'segment.left')
	AND (` + webhookDeliveryContactID + ` = ANY($1::text[]) OR (` + webhookDeliveryContactID + ` IS NULL
		AND (d.payload->>'email' = ANY((SELECT emails FROM free)::text[]) OR d.payload->'contact'->>'email' = ANY((SELECT emails FROM free)::text[])
			OR d.payload->'custom_event'->>'email' = ANY((SELECT emails FROM free)::text[]))))`

func (r *contactErasureRepository) DeleteWebhookDeliveriesOf(ctx context.Context, workspaceID string, scopes []domain.ErasureScope) (int64, error) {
	if len(scopes) == 0 {
		return 0, nil
	}
	db, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return 0, fmt.Errorf("failed to get workspace connection: %w", err)
	}
	contactIDs, emails := []string{}, make([]string, len(scopes))
	for i, scope := range scopes {
		emails[i] = scope.Email
		if scope.ContactID != "" {
			contactIDs = append(contactIDs, scope.ContactID)
		}
	}
	result, err := db.ExecContext(ctx, deleteWebhookDeliveriesOfSQL, pq.Array(contactIDs), pq.Array(emails))
	if err != nil {
		return 0, fmt.Errorf("failed to delete webhook deliveries: %w", err)
	}
	return result.RowsAffected()
}

const purgeOptOutHashesSQL = `DELETE FROM contact_opt_out_hashes o
	WHERE o.recorded_at < $1
	OR NOT EXISTS (SELECT 1 FROM lists l WHERE l.id = o.list_id AND l.deleted_at IS NULL)`

// keepHeldOptOutsSQL dates again the old hashes beside a contact, which stop the emails of a list
// its row could not stop. Only an unsubscribe link and a change of address leave one there.
const keepHeldOptOutsSQL = `UPDATE contact_opt_out_hashes o SET recorded_at = NOW()
	FROM contacts c
	WHERE o.recorded_at < $1 AND o.source IN ('unsubscribe', 'rename') AND o.email_hash = contact_opt_out_hash(c.email)`

func (r *contactErasureRepository) PurgeOptOutHashes(ctx context.Context, workspaceID string, recordedBefore time.Time) (int64, error) {
	db, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return 0, fmt.Errorf("failed to get workspace connection: %w", err)
	}
	if r.sendingSchema {
		if _, err := db.ExecContext(ctx, keepHeldOptOutsSQL, recordedBefore); err != nil {
			return 0, fmt.Errorf("failed to keep the opt-out hashes of contacts: %w", err)
		}
	}
	if r.sendingSchema {
		if err := purgeLoneAddresses(ctx, db, recordedBefore); err != nil {
			return 0, err
		}
	}
	result, err := db.ExecContext(ctx, purgeOptOutHashesSQL, recordedBefore)
	if err != nil {
		return 0, fmt.Errorf("failed to purge opt-out hashes: %w", err)
	}
	return result.RowsAffected()
}

const (
	// loneAddressesPurged bounds how many addresses that no contact holds a day forgets.
	loneAddressesPurged = 100_000
	// loneAddressesAtOnce is how many of them one statement deletes.
	loneAddressesAtOnce = 5000
)

// overAddressSQL is true of an address a that did nothing for a while. One that something stops is kept as
// long as the opt-outs, $1, counted from when its contact left it.
const overAddressSQL = `a.last_activity_at < statement_timestamp() - $2::interval AND (a.last_activity_at < $1 OR NOT ` + activeSuppressionSQL + `)`

// purgeLoneAddresses forgets the addresses that no contact holds. The contacts are read once. Whatever is
// written about an address dates its row first: once it is locked, one used meanwhile is not old any more.
func purgeLoneAddresses(ctx context.Context, db *sql.DB, stoppedBefore time.Time) error {
	rows, err := db.QueryContext(ctx, `SELECT a.address_hash FROM address_states a
		WHERE `+overAddressSQL+` AND NOT EXISTS (SELECT 1 FROM contacts c WHERE contact_opt_out_hash(c.email) = a.address_hash)
		ORDER BY a.address_hash LIMIT $3`, stoppedBefore, interval(addressRetention), loneAddressesPurged)
	if err != nil {
		return fmt.Errorf("failed to find the addresses to forget: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var hashes [][]byte
	for rows.Next() {
		var hash []byte
		if err := rows.Scan(&hash); err != nil {
			return fmt.Errorf("failed to find the addresses to forget: %w", err)
		}
		hashes = append(hashes, hash)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("failed to find the addresses to forget: %w", err)
	}
	for some := range slices.Chunk(hashes, loneAddressesAtOnce) {
		if _, err := db.ExecContext(ctx, `WITH over AS (
				SELECT a.address_hash FROM address_states a WHERE a.address_hash = ANY($3) AND `+overAddressSQL+` ORDER BY a.address_hash FOR UPDATE OF a
			), bounces AS (
				DELETE FROM soft_bounces b USING over WHERE b.address_hash = over.address_hash
			), causes AS (
				DELETE FROM suppressions s USING over WHERE s.address_hash = over.address_hash
			)
			DELETE FROM address_states a USING over WHERE a.address_hash = over.address_hash`, stoppedBefore, interval(addressRetention), pq.Array(some)); err != nil {
			return fmt.Errorf("failed to forget addresses: %w", err)
		}
	}
	return nil
}
