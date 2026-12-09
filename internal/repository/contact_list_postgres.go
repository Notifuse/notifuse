package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/lib/pq"
)

type contactListRepository struct {
	workspaceRepo domain.WorkspaceRepository
}

// NewContactListRepository creates a new PostgreSQL contact list repository
func NewContactListRepository(workspaceRepo domain.WorkspaceRepository) domain.ContactListRepository {
	return &contactListRepository{
		workspaceRepo: workspaceRepo,
	}
}

// The rows of contact_lists belong to a contact, by its id. A caller designates that contact
// by its id, or by its email: the contact that holds the email when the statement runs.

// contactIDOf is the SQL expression of the id of the contact ref designates, ref being
// bound to placeholder: NULL when nobody holds the email.
func contactIDOf(ref, placeholder string) string {
	if domain.IsContactID(ref) {
		return placeholder + "::uuid"
	}
	return "(SELECT designated.id FROM contacts designated WHERE designated.email = " + placeholder + ")"
}

// lockedContactIDOf is contactIDOf for a statement that writes the contact's rows: the
// contact that holds the email is locked FOR KEY SHARE, as writeContactList locks it. A write
// that names an address while its contact moves away from it waits for the move, then finds
// nobody there, instead of changing the rows of the contact at the address it moves to.
func lockedContactIDOf(ref, placeholder string) string {
	if domain.IsContactID(ref) {
		return placeholder + "::uuid"
	}
	return "(SELECT designated.id FROM contacts designated WHERE designated.email = " + placeholder + " FOR KEY SHARE)"
}

// contactIs is the SQL condition that the contacts row aliased c is the one ref designates.
func contactIs(ref, placeholder string) string {
	if domain.IsContactID(ref) {
		return "c.id = " + placeholder + "::uuid"
	}
	return "c.email = " + placeholder
}

// contactListRef is how a row to write designates its contact: by the id when it has one.
func contactListRef(contactList *domain.ContactList) string {
	if contactList.ContactID != "" {
		return contactList.ContactID
	}
	return contactList.Email
}

// contactListColumns reads a row with the email its contact holds now.
const contactListColumns = `cl.contact_id::text, c.email, cl.list_id, cl.status, cl.created_at, cl.updated_at, cl.deleted_at`

// writeContactList runs an insert of contactList guarded by onConflict, for the contact
// the row designates, and reports whether a row was written. The contact must exist: a
// row is never written for an id or an email nobody has. The contact row is locked FOR KEY
// SHARE, so that a deletion of the contact waits for this write, or this write for the
// deletion, which then leaves nobody to write for.
func writeContactList(ctx context.Context, db *sql.DB, contactList *domain.ContactList, onConflict string, extra ...interface{}) (bool, error) {
	ref := contactListRef(contactList)
	query := `
		WITH target AS (
			SELECT c.id, c.email FROM contacts c WHERE ` + contactIs(ref, "$1") + ` FOR KEY SHARE
		), written AS (
			INSERT INTO contact_lists (contact_id, list_id, status, created_at, updated_at, deleted_at)
			SELECT target.id, $2::text, $3::text, $4::timestamptz, $5::timestamptz, NULL FROM target
			ON CONFLICT (contact_id, list_id) DO UPDATE
			SET status = EXCLUDED.status, updated_at = EXCLUDED.updated_at, deleted_at = NULL
			WHERE ` + onConflict + `
			RETURNING 1
		)
		SELECT target.id::text, target.email, (SELECT count(*) FROM written) FROM target
	`
	args := append([]interface{}{ref, contactList.ListID, contactList.Status, contactList.CreatedAt, contactList.UpdatedAt}, extra...)

	var id, email string
	var written int
	err := db.QueryRowContext(ctx, query, args...).Scan(&id, &email, &written)
	if errors.Is(err, sql.ErrNoRows) {
		return false, domain.ErrContactNotFound
	}
	if err != nil {
		return false, err
	}
	contactList.ContactID, contactList.Email = id, email
	return written > 0, nil
}

func (r *contactListRepository) AddContactToList(ctx context.Context, workspaceID string, contactList *domain.ContactList) error {

	// Get the workspace database connection
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to get workspace connection: %w", err)
	}

	now := time.Now().UTC()
	contactList.CreatedAt = now
	contactList.UpdatedAt = now

	// An opted-out row keeps its status, like the bulk path below: an unsubscribe is
	// only undone by ResubscribeContactToList, never by an ordinary add.
	_, err = writeContactList(ctx, workspaceDB, contactList,
		`contact_lists.status NOT IN ('unsubscribed', 'bounced', 'complained')`)
	if err != nil {
		return fmt.Errorf("failed to add contact to list: %w", err)
	}

	return nil
}

// ResubscribeContactToList is AddContactToList without the guard on unsubscribed: the
// write the contact's own subscription and the explicit resubscribe flag make. A bounced
// row is overwritten only with clearBounce, and a complained row never is.
func (r *contactListRepository) ResubscribeContactToList(ctx context.Context, workspaceID string, contactList *domain.ContactList, clearBounce bool) (bool, error) {
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return false, fmt.Errorf("failed to get workspace connection: %w", err)
	}

	now := time.Now().UTC()
	contactList.CreatedAt = now
	contactList.UpdatedAt = now

	written, err := writeContactList(ctx, workspaceDB, contactList,
		`contact_lists.status <> 'complained' AND (contact_lists.status <> 'bounced' OR $6::boolean)`, clearBounce)
	if err != nil {
		return false, fmt.Errorf("failed to resubscribe contact to list: %w", err)
	}

	return written, nil
}

// RestoreUnsubscribedContactList atomically moves a non-removed unsubscribed row back to
// the status an unsubscribe ended (to: active or pending). Putting both status =
// 'unsubscribed' and deleted_at IS NULL in the UPDATE's own WHERE prevents a concurrent
// admin removal, bounce, or complaint from being overwritten. A non-zero leftAt, the
// updated_at that unsubscribe left on the row, also keeps a row written since: an
// unsubscribe made after the one being undone is not undone with it.
func (r *contactListRepository) RestoreUnsubscribedContactList(ctx context.Context, workspaceID, contact, listID string, to domain.ContactListStatus, leftAt time.Time) (bool, error) {
	if to != domain.ContactListStatusActive && to != domain.ContactListStatusPending {
		return false, fmt.Errorf("failed to restore unsubscribed contact list: %q is not a status an unsubscribe ends", to)
	}
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return false, fmt.Errorf("failed to get workspace connection: %w", err)
	}

	query := `
		UPDATE contact_lists
		SET status = $4, updated_at = $1
		WHERE contact_id = ` + lockedContactIDOf(contact, "$2") + ` AND list_id = $3
		AND status = 'unsubscribed'
		AND deleted_at IS NULL
		AND ($5::timestamptz IS NULL OR updated_at = $5::timestamptz)
	`
	var unchangedSince interface{}
	if !leftAt.IsZero() {
		unchangedSince = leftAt.UTC()
	}
	result, err := workspaceDB.ExecContext(ctx, query, time.Now().UTC(), contact, listID, string(to), unchangedSince)
	if err != nil {
		return false, fmt.Errorf("failed to restore unsubscribed contact list: %w", err)
	}

	rows, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("failed to get affected rows: %w", err)
	}

	return rows > 0, nil
}

// unsubscribeActiveOrPendingSQL ends a membership and returns what an undo needs: whose
// row it was, the status it had and the updated_at it now has. The row is locked before it
// is read, so the status returned is the one this statement replaced.
func unsubscribeActiveOrPendingSQL(contact string) string {
	return `
		WITH ended AS (
			SELECT cl.contact_id, cl.status
			FROM contact_lists cl
			WHERE cl.contact_id = ` + lockedContactIDOf(contact, "$2") + ` AND cl.list_id = $3
			AND cl.status IN ('active', 'pending')
			AND cl.deleted_at IS NULL
			FOR UPDATE
		)
		UPDATE contact_lists cl
		SET status = 'unsubscribed', updated_at = $1
		FROM ended
		WHERE cl.contact_id = ended.contact_id AND cl.list_id = $3
		RETURNING cl.contact_id::text, ended.status, cl.updated_at
	`
}

// UnsubscribeActiveOrPendingContactList atomically transitions a non-removed active or
// pending membership to unsubscribed and returns that transition, nil when there was none.
// Using a single statement guarantees undo tokens and private list names are only emitted
// when a genuine active/pending -> unsubscribed transition occurred.
func (r *contactListRepository) UnsubscribeActiveOrPendingContactList(ctx context.Context, workspaceID, contact, listID string) (*domain.ListUnsubscription, error) {
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to get workspace connection: %w", err)
	}

	var ended domain.ListUnsubscription
	var previous string
	// PostgreSQL keeps microseconds, and the undo compares the time it is given back.
	at := time.Now().UTC().Truncate(time.Microsecond)
	err = workspaceDB.QueryRowContext(ctx, unsubscribeActiveOrPendingSQL(contact), at, contact, listID).
		Scan(&ended.ContactID, &previous, &ended.At)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to unsubscribe active or pending contact list: %w", err)
	}
	ended.PreviousStatus = domain.ContactListStatus(previous)
	ended.At = ended.At.UTC()
	return &ended, nil
}

// bulkAddContactsToListsSQL adds each contact of $1 to each list of $2. The contacts are
// read from contacts and locked FOR KEY SHARE, so one deleted since the caller learned its
// id gets no row, and a deletion running beside waits for this write or makes it skip the
// contact. They are taken in the order of their id, as every writer of several contacts
// takes them.
const bulkAddContactsToListsSQL = `
	INSERT INTO contact_lists (contact_id, list_id, status, created_at, updated_at, deleted_at)
	SELECT c.id, l.list_id, $3::text, $4::timestamptz, $4::timestamptz, NULL
	FROM contacts c CROSS JOIN unnest($2::text[]) AS l(list_id)
	WHERE c.id = ANY($1::uuid[])
	ORDER BY c.id, l.list_id
	FOR KEY SHARE OF c
	ON CONFLICT (contact_id, list_id) DO UPDATE
	SET status = EXCLUDED.status, updated_at = EXCLUDED.updated_at, deleted_at = NULL
	WHERE contact_lists.status NOT IN ('unsubscribed', 'bounced', 'complained')`

// BulkAddContactsToLists adds the contacts that have these ids to each of the lists: the
// cross-product of contactIDs x listIDs, written in batches.
func (r *contactListRepository) BulkAddContactsToLists(ctx context.Context, workspaceID string, contactIDs []string, listIDs []string, status domain.ContactListStatus) error {
	if len(contactIDs) == 0 || len(listIDs) == 0 {
		return nil // Nothing to do
	}

	// Get the workspace database connection
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to get workspace connection: %w", err)
	}

	now := time.Now().UTC()

	// One statement writes at most BulkListAssignMaxRows rows.
	contactsPerBatch := domain.BulkListAssignMaxRows / len(listIDs)
	if contactsPerBatch < 1 {
		contactsPerBatch = 1
	}

	for i := 0; i < len(contactIDs); i += contactsPerBatch {
		end := i + contactsPerBatch
		if end > len(contactIDs) {
			end = len(contactIDs)
		}

		_, err = workspaceDB.ExecContext(ctx, bulkAddContactsToListsSQL,
			pq.Array(contactIDs[i:end]), pq.Array(listIDs), status, now)
		if err != nil {
			return fmt.Errorf("failed to bulk add contacts to lists: %w", err)
		}
	}

	return nil
}

func (r *contactListRepository) GetContactListByIDs(ctx context.Context, workspaceID string, contact, listID string) (*domain.ContactList, error) {

	// Get the workspace database connection
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to get workspace connection: %w", err)
	}

	query := `
		SELECT ` + contactListColumns + `
		FROM contact_lists cl JOIN contacts c ON c.id = cl.contact_id
		WHERE ` + contactIs(contact, "$1") + ` AND cl.list_id = $2 AND cl.deleted_at IS NULL
	`

	row := workspaceDB.QueryRowContext(ctx, query, contact, listID)
	contactList, err := domain.ScanContactList(row)

	if err == sql.ErrNoRows {
		return nil, &domain.ErrContactListNotFound{Message: "contact list not found"}
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get contact list: %w", err)
	}

	return contactList, nil
}

// GetContactListIncludingRemoved returns the contact's row on the list even when they
// were removed from it (DeletedAt set). A removal ends membership, so GetContactListByIDs
// hides the row, but it doesn't end the unsubscribe, bounce or complaint recorded on it.
func (r *contactListRepository) GetContactListIncludingRemoved(ctx context.Context, workspaceID string, contact, listID string) (*domain.ContactList, error) {
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to get workspace connection: %w", err)
	}

	query := `
		SELECT ` + contactListColumns + `
		FROM contact_lists cl JOIN contacts c ON c.id = cl.contact_id
		WHERE ` + contactIs(contact, "$1") + ` AND cl.list_id = $2
	`

	contactList, err := domain.ScanContactList(workspaceDB.QueryRowContext(ctx, query, contact, listID))
	if err == sql.ErrNoRows {
		return nil, &domain.ErrContactListNotFound{Message: "contact list not found"}
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get contact list: %w", err)
	}

	return contactList, nil
}

// optOutsRestoredOnInsertSQL selects what restore_contact_opt_outs would insert for the
// address, on the given lists, if it were inserted into contacts now. The hash is computed
// by contact_opt_out_hash() in SQL, as the trigger does.
const optOutsRestoredOnInsertSQL = `SELECT o.list_id, o.status, o.removed
	FROM contact_opt_out_hashes o
	JOIN lists l ON l.id = o.list_id AND l.deleted_at IS NULL
	WHERE o.email_hash = contact_opt_out_hash($1)
	AND o.list_id = ANY($2::text[])
	AND NOT EXISTS (SELECT 1 FROM contacts c WHERE c.email = $1)
	ORDER BY o.list_id`

// GetOptOutsRestoredOnInsert returns the opt-outs a deleted contact left on the given
// lists, as the rows inserting the address would put back now.
func (r *contactListRepository) GetOptOutsRestoredOnInsert(ctx context.Context, workspaceID string, email string, listIDs []string) ([]*domain.ContactList, error) {
	if len(listIDs) == 0 {
		return nil, nil
	}
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to get workspace connection: %w", err)
	}

	rows, err := workspaceDB.QueryContext(ctx, optOutsRestoredOnInsertSQL, email, pq.Array(listIDs))
	if err != nil {
		return nil, fmt.Errorf("failed to read stored opt-outs: %w", err)
	}
	defer func() { _ = rows.Close() }()

	now := time.Now().UTC()
	var restored []*domain.ContactList
	for rows.Next() {
		var listID, status string
		var removed bool
		if err := rows.Scan(&listID, &status, &removed); err != nil {
			return nil, fmt.Errorf("failed to scan stored opt-out: %w", err)
		}
		row := &domain.ContactList{
			Email:     email,
			ListID:    listID,
			Status:    domain.ContactListStatus(status),
			CreatedAt: now,
			UpdatedAt: now,
		}
		if removed {
			deletedAt := now
			row.DeletedAt = &deletedAt
		}
		restored = append(restored, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to read stored opt-outs: %w", err)
	}
	return restored, nil
}

func (r *contactListRepository) GetContactsByListID(ctx context.Context, workspaceID string, listID string) ([]*domain.ContactList, error) {

	// Get the workspace database connection
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to get workspace connection: %w", err)
	}

	query := `
		SELECT ` + contactListColumns + `
		FROM contact_lists cl JOIN contacts c ON c.id = cl.contact_id
		WHERE cl.list_id = $1 AND cl.deleted_at IS NULL
		ORDER BY cl.created_at DESC
	`

	rows, err := workspaceDB.QueryContext(ctx, query, listID)
	if err != nil {
		return nil, fmt.Errorf("failed to get contacts for list: %w", err)
	}
	defer func() { _ = rows.Close() }()

	contactLists := make([]*domain.ContactList, 0)
	for rows.Next() {
		contactList, err := domain.ScanContactList(rows)
		if err != nil {
			return nil, fmt.Errorf("failed to scan contact list: %w", err)
		}
		contactLists = append(contactLists, contactList)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating contact list rows: %w", err)
	}

	return contactLists, nil
}

func (r *contactListRepository) GetListsByEmail(ctx context.Context, workspaceID string, contact string) ([]*domain.ContactList, error) {

	// Get the workspace database connection
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to get workspace connection: %w", err)
	}

	query := `
		SELECT ` + contactListColumns + `
		FROM contact_lists cl JOIN contacts c ON c.id = cl.contact_id
		WHERE ` + contactIs(contact, "$1") + ` AND cl.deleted_at IS NULL
		ORDER BY cl.created_at DESC
	`

	rows, err := workspaceDB.QueryContext(ctx, query, contact)
	if err != nil {
		return nil, fmt.Errorf("failed to get lists for contact: %w", err)
	}
	defer func() { _ = rows.Close() }()

	contactLists := make([]*domain.ContactList, 0)
	for rows.Next() {
		contactList, err := domain.ScanContactList(rows)
		if err != nil {
			return nil, fmt.Errorf("failed to scan contact list: %w", err)
		}
		contactLists = append(contactLists, contactList)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating contact list rows: %w", err)
	}

	return contactLists, nil
}

func (r *contactListRepository) UpdateContactListStatus(ctx context.Context, workspaceID string, contact, listID string, status domain.ContactListStatus) error {

	// Get the workspace database connection
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to get workspace connection: %w", err)
	}

	now := time.Now().UTC()

	// The status rule of domain.ContactListStatusTransitionAllowed, in SQL, so that a
	// row opted out between the caller's read and this write still keeps its opt-out.
	query := `
		UPDATE contact_lists
		SET status = $1, updated_at = $2, deleted_at = NULL
		WHERE contact_id = ` + lockedContactIDOf(contact, "$3") + ` AND list_id = $4
		AND (
			status = $1
			OR status NOT IN ('unsubscribed', 'bounced', 'complained')
			OR (status = 'unsubscribed' AND $1 IN ('bounced', 'complained'))
			OR (status = 'bounced' AND $1 = 'complained')
		)
	`

	result, err := workspaceDB.ExecContext(ctx, query,
		status,
		now,
		contact,
		listID,
	)

	if err != nil {
		return fmt.Errorf("failed to update contact list status: %w", err)
	}

	rows, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to get affected rows: %w", err)
	}

	if rows == 0 {
		// No row, or one the guard kept: read it to tell the two apart.
		var stored domain.ContactListStatus
		err := workspaceDB.QueryRowContext(ctx,
			`SELECT status FROM contact_lists WHERE contact_id = `+contactIDOf(contact, "$1")+` AND list_id = $2`,
			contact, listID,
		).Scan(&stored)
		if errors.Is(err, sql.ErrNoRows) {
			return &domain.ErrContactListNotFound{Message: "contact list not found"}
		}
		if err != nil {
			return fmt.Errorf("failed to read contact list status: %w", err)
		}
		if !domain.IsOptOutContactListStatus(stored) {
			// The row changed between the update and this read: not a refusal to report.
			return fmt.Errorf("contact list status changed concurrently (now %s), retry", stored)
		}
		return &domain.ErrContactListOptedOut{Status: stored}
	}

	return nil
}

// MarkContactListUnsubscribed records an opt-out without the read-then-write that would
// let a complaint saved in between be overwritten: the statement's own WHERE keeps a
// bounce or complaint. It leaves deleted_at alone, so an unsubscribe link in an email sent
// before a contact's removal doesn't add them back to the list. A non-zero unchangedSince
// also keeps a row changed after it.
func (r *contactListRepository) MarkContactListUnsubscribed(ctx context.Context, workspaceID string, contact, listID string, unchangedSince time.Time) (bool, error) {
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return false, fmt.Errorf("failed to get workspace connection: %w", err)
	}

	query := `
		UPDATE contact_lists
		SET status = 'unsubscribed', updated_at = $1
		WHERE contact_id = ` + lockedContactIDOf(contact, "$2") + ` AND list_id = $3
		AND status NOT IN ('bounced', 'complained')
		AND ($4::timestamptz IS NULL OR updated_at <= $4::timestamptz)
	`

	var since interface{}
	if !unchangedSince.IsZero() {
		since = unchangedSince
	}

	result, err := workspaceDB.ExecContext(ctx, query, time.Now().UTC(), contact, listID, since)
	if err != nil {
		return false, fmt.Errorf("failed to unsubscribe contact from list: %w", err)
	}

	rows, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("failed to get affected rows: %w", err)
	}

	return rows > 0, nil
}

func (r *contactListRepository) RemoveContactFromList(ctx context.Context, workspaceID string, contact, listID string) error {

	// Get the workspace database connection
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to get workspace connection: %w", err)
	}

	query := `UPDATE contact_lists SET deleted_at = $1 WHERE contact_id = ` + lockedContactIDOf(contact, "$2") + ` AND list_id = $3`

	result, err := workspaceDB.ExecContext(ctx, query, time.Now().UTC(), contact, listID)
	if err != nil {
		return fmt.Errorf("failed to remove contact from list: %w", err)
	}

	rows, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to get affected rows: %w", err)
	}

	if rows == 0 {
		return &domain.ErrContactListNotFound{Message: "contact list not found"}
	}

	return nil
}

// DeleteForEmail deletes every row of the contact: the one that has this id, or that holds
// this email.
func (r *contactListRepository) DeleteForEmail(ctx context.Context, workspaceID, contact string) error {
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to get workspace connection: %w", err)
	}

	query := `DELETE FROM contact_lists WHERE contact_id = ` + lockedContactIDOf(contact, "$1")

	result, err := workspaceDB.ExecContext(ctx, query, contact)
	if err != nil {
		return fmt.Errorf("failed to delete contact list relationships: %w", err)
	}

	rows, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to get affected rows: %w", err)
	}

	// Note: We don't return an error if no rows were affected since the contact might not have been in any lists
	_ = rows

	return nil
}
