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
	contactList.Status = contactList.Status.Stored()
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
	// only undone by SendSubscriptions.Subscribe, never by an ordinary add.
	_, err = writeContactList(ctx, workspaceDB, contactList,
		`contact_lists.status NOT IN ('unsubscribed', 'bounced', 'complained')`)
	if err != nil {
		return fmt.Errorf("failed to add contact to list: %w", err)
	}

	return nil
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
			pq.Array(contactIDs[i:end]), pq.Array(listIDs), status.Stored(), now)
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
		status.Stored(),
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
