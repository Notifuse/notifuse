package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/Notifuse/notifuse/internal/database/schema"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/lib/pq"
)

// contactUpsertAttempts is how many times UpsertContact runs before it gives up on a write
// that keeps meeting concurrent ones.
const contactUpsertAttempts = 3

// UpsertContact creates the contact, or updates the one its identifiers designate.
//
// The identifiers of the request (id, email, external_id) are looked up, and
// domain.ResolveContactUpsert decides between a creation and an update. Nothing is locked
// by that lookup, so two things can happen before the write:
//
//   - a creation meets a contact another call created first, and fails on
//     contacts_email_key or contacts_external_id_key;
//   - the contact to update changes hands: the update locks its row by id, runs the lookup
//     again under the lock, and wants the answer it had. An upsert by email alone that ran
//     over a concurrent change of that email would otherwise undo it.
//
// In both cases the call starts again from the lookup, contactUpsertAttempts times in all.
//
// On success contact carries the id and the email of the stored row.
func (r *contactRepository) UpsertContact(ctx context.Context, workspaceID string, contact *domain.Contact, opts ...domain.ContactUpsertOption) (isNew bool, err error) {
	options := domain.ApplyContactUpsertOptions(opts...)
	if options.EmailOnly {
		// The caller designates a contact by its email alone: what else it sent is neither
		// looked up nor written.
		contact.ID = ""
		contact.ExternalID = nil
	}

	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return false, fmt.Errorf("failed to get workspace connection: %w", err)
	}

	for attempt := 0; attempt < contactUpsertAttempts; attempt++ {
		isNew, err = r.upsertContactOnce(ctx, workspaceDB, contact, options)
		if !errors.Is(err, domain.ErrContactUpsertRetry) {
			return isNew, err
		}
	}
	if options.EmailOnly || options.NoRename {
		return false, domain.ErrContactUpsertConflict
	}
	return false, &domain.ErrContactIdentityConflict{}
}

// contactConflict is the unique constraint of contacts a write ran into.
type contactConflict int

const (
	contactConflictNone contactConflict = iota
	// contactConflictEmail: another contact holds the email.
	contactConflictEmail
	// contactConflictExternalID: another contact holds the external_id.
	contactConflictExternalID
)

// contactUniqueViolation tells which unique constraint of contacts err violates, if any.
func contactUniqueViolation(err error) contactConflict {
	var pqErr *pq.Error
	if err == nil || !errors.As(err, &pqErr) || pqErr.Code != "23505" {
		return contactConflictNone
	}
	switch pqErr.Constraint {
	case schema.ContactsEmailKeyName:
		return contactConflictEmail
	case schema.ContactsExternalIDKeyName:
		return contactConflictExternalID
	}
	return contactConflictNone
}

// contactDeadlock tells whether PostgreSQL ended the transaction of err to break a deadlock.
func contactDeadlock(err error) bool {
	var pqErr *pq.Error
	return err != nil && errors.As(err, &pqErr) && pqErr.Code == "40P01"
}

// contactUpsertLookupSQL reads, in one statement and so from one snapshot, the contact each
// identifier designates. An identifier not given is NULL and designates nobody.
const contactUpsertLookupSQL = `SELECT
	(SELECT c.id::text FROM contacts c WHERE c.id = $1::uuid),
	(SELECT c.id::text FROM contacts c WHERE c.email = $2::text),
	(SELECT c.id::text FROM contacts c WHERE c.external_id = $3::text)`

// lookupContactUpsert reads what the identifiers of contact designate.
func lookupContactUpsert(ctx context.Context, tx *sql.Tx, contact *domain.Contact) (domain.ContactUpsertLookup, error) {
	lookup := domain.ContactUpsertLookup{
		ID:         contact.ID,
		Email:      contact.Email,
		ExternalID: contactExternalIDArg(contact.ExternalID).String,
	}
	var byID, byEmail, byExternalID sql.NullString
	err := tx.QueryRowContext(ctx, contactUpsertLookupSQL,
		sql.NullString{String: lookup.ID, Valid: lookup.ID != ""},
		sql.NullString{String: lookup.Email, Valid: lookup.Email != ""},
		sql.NullString{String: lookup.ExternalID, Valid: lookup.ExternalID != ""},
	).Scan(&byID, &byEmail, &byExternalID)
	if err != nil {
		return lookup, fmt.Errorf("failed to look the contact up: %w", err)
	}
	lookup.ByID, lookup.ByEmail, lookup.ByExternalID = byID.String, byEmail.String, byExternalID.String
	return lookup, nil
}

// upsertContactOnce is one attempt of the upsert, in a transaction of its own.
func (r *contactRepository) upsertContactOnce(ctx context.Context, workspaceDB *sql.DB, contact *domain.Contact, options domain.ContactUpsertOptions) (isNew bool, err error) {
	// No transaction for an id that cannot designate anybody.
	if contact.ID != "" && !domain.IsContactID(contact.ID) {
		return false, domain.ErrContactNotFound
	}

	tx, err := workspaceDB.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("failed to begin transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }() // Rollback if there's a panic or error

	stored := *contact
	isNew, err = upsertContactInTx(ctx, tx, &stored, options)
	if err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("failed to commit transaction: %w", err)
	}

	contactUpsertAfterCommit(ctx, stored.ID)

	// The caller reads the contact back by this id: the email it sent can designate
	// another contact a moment later.
	contact.ID, contact.Email = stored.ID, stored.Email
	return isNew, nil
}

// UpsertContactInTx is one attempt of the upsert rule in a transaction the caller opened,
// for a write that must commit together with the contact (its links to other rows).
//
// On success contact carries the id and the email of the stored row, and that row is
// locked FOR UPDATE until the caller's transaction ends. Nothing is retried here:
//
//   - domain.ErrContactUpsertRetry: what the identifiers designate changed between the
//     lookup and the write. The caller rolls its transaction back and starts it again.
//     domain.ErrContactUpsertUniqueViolation is the same, after a unique violation that
//     aborted the transaction;
//   - domain.ErrContactNotFound, *domain.ErrContactIdentityConflict,
//     domain.ErrContactEmailRequired: the refusals of domain.ResolveContactUpsert, which
//     another attempt would meet again.
//
// The options are those of UpsertContact: with ContactUpsertEmailOnly the id and the
// external_id of contact are dropped, and with ContactUpsertKeepNulls a field given as null
// keeps the value stored.
func UpsertContactInTx(ctx context.Context, tx *sql.Tx, contact *domain.Contact, opts ...domain.ContactUpsertOption) (isNew bool, err error) {
	options := domain.ApplyContactUpsertOptions(opts...)
	if options.EmailOnly {
		contact.ID = ""
		contact.ExternalID = nil
	}
	return upsertContactInTx(ctx, tx, contact, options)
}

func upsertContactInTx(ctx context.Context, tx *sql.Tx, contact *domain.Contact, options domain.ContactUpsertOptions) (isNew bool, err error) {
	// An id that is not a UUID designates nobody, and PostgreSQL would refuse to compare it.
	if contact.ID != "" && !domain.IsContactID(contact.ID) {
		return false, domain.ErrContactNotFound
	}

	lookup, err := lookupContactUpsert(ctx, tx, contact)
	if err != nil {
		return false, err
	}
	decision, err := domain.ResolveContactUpsert(lookup, !options.NoRename)
	if err != nil {
		return false, err
	}

	var id, email string
	if decision.Action == domain.ContactUpsertCreate {
		contactUpsertAfterLookup(ctx, contact.Email)
		id, email, err = insertContact(ctx, tx, contact)
		isNew = true
	} else {
		contactUpsertBeforeLock(ctx, decision.ContactID)
		update := contact
		if options.KeepNulls {
			update = contact.WithoutNulls()
		}
		id, email, err = updateContactUnderLock(ctx, tx, decision.ContactID, lookup, update)
	}
	if err != nil {
		return false, err
	}
	contact.ID, contact.Email = id, email
	return isNew, nil
}

// insertContact creates the contact and returns the id the database gave it. Another call
// that created a contact with the same email or external_id first makes it
// domain.ErrContactUpsertRetry.
func insertContact(ctx context.Context, tx *sql.Tx, contact *domain.Contact) (id, email string, err error) {
	if err := contactJSONError(contact); err != nil {
		return "", "", err
	}
	placeholders := make([]string, contactInsertFieldCount)
	for i := range placeholders {
		placeholders[i] = "$" + strconv.Itoa(i+1)
	}
	query := `INSERT INTO contacts (
		` + contactInsertColumns + `
	) VALUES (` + strings.Join(placeholders, ", ") + `)
	RETURNING id, email`

	err = tx.QueryRowContext(ctx, query, contactInsertArgs(contact, time.Now().UTC())...).Scan(&id, &email)
	if err != nil {
		if contactUniqueViolation(err) != contactConflictNone {
			return "", "", domain.ErrContactUpsertUniqueViolation
		}
		return "", "", fmt.Errorf("failed to insert contact: %w", err)
	}
	return id, email, nil
}

// updateContactUnderLock locks the contact the lookup designated, checks that the
// identifiers still designate what they did, and merges update into the stored contact:
// its email and its external_id included, when update gives others.
func updateContactUnderLock(ctx context.Context, tx *sql.Tx, contactID string, lookup domain.ContactUpsertLookup, update *domain.Contact) (id, email string, err error) {
	psql := sq.StatementBuilder.PlaceholderFormat(sq.Dollar)

	selectQuery, selectArgs, err := psql.Select(contactColumnsWithPrefix("c")...).
		From("contacts c").
		Where(sq.Eq{"c.id": contactID}).
		Suffix("FOR UPDATE").
		ToSql()
	if err != nil {
		return "", "", fmt.Errorf("failed to build select for update query: %w", err)
	}
	existing, err := domain.ScanContact(tx.QueryRowContext(ctx, selectQuery, selectArgs...))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			// Deleted since the lookup.
			return "", "", domain.ErrContactUpsertRetry
		}
		return "", "", fmt.Errorf("failed to lock the contact: %w", err)
	}

	// Under the lock nobody can change this contact's email or external_id, so what the
	// identifiers designate now is what the write will meet: each one that designated this
	// contact still must, and each other one still must designate nobody.
	again, err := lookupContactUpsert(ctx, tx, update)
	if err != nil {
		return "", "", err
	}
	if again != lookup {
		return "", "", domain.ErrContactUpsertRetry
	}

	now := time.Now().UTC()
	existing.DBUpdatedAt = now

	// Merge replaces pointers in place, so the consents as stored are kept first.
	storedConsent := &domain.Contact{
		TrackingOpensConsent:     existing.TrackingOpensConsent,
		TrackingClicksConsent:    existing.TrackingClicksConsent,
		TrackingConsentUpdatedAt: existing.TrackingConsentUpdatedAt,
		TrackingConsentSource:    existing.TrackingConsentSource,
	}
	existing.Merge(update)
	settleTrackingConsentUpdate(existing, storedConsent, update, now)
	if err := contactJSONError(existing); err != nil {
		return "", "", err
	}

	updatedAt := now
	if !update.UpdatedAt.IsZero() {
		updatedAt = update.UpdatedAt.UTC()
	}

	updateQuery, updateArgs, err := psql.Update("contacts").
		SetMap(contactUpdateValues(existing, updatedAt)).
		Where(sq.Eq{"id": existing.ID}).
		ToSql()
	if err != nil {
		return "", "", fmt.Errorf("failed to build update query: %w", err)
	}
	if _, err := tx.ExecContext(ctx, updateQuery, updateArgs...); err != nil {
		// A contact created since the second lookup took the new email or external_id.
		if contactUniqueViolation(err) != contactConflictNone {
			return "", "", domain.ErrContactUpsertUniqueViolation
		}
		return "", "", fmt.Errorf("failed to update contact: %w", err)
	}
	return existing.ID, existing.Email, nil
}

// contactJSONError reports a custom JSON field that cannot be written. contactToNullJSON
// would store NULL in its place, and an upsert must not lose a value silently.
func contactJSONError(contact *domain.Contact) error {
	for i, field := range []*domain.NullableJSON{
		contact.CustomJSON1, contact.CustomJSON2, contact.CustomJSON3, contact.CustomJSON4, contact.CustomJSON5,
	} {
		if field == nil || field.IsNull {
			continue
		}
		if _, err := json.Marshal(field.Data); err != nil {
			return fmt.Errorf("failed to marshal custom_json_%d: %w", i+1, err)
		}
	}
	return nil
}

// contactUpdateValues is every column an update of a contact writes, from the contact as
// merged. email is among them: the row is found by its id, and a merge that changed the
// email renames the contact.
func contactUpdateValues(contact *domain.Contact, updatedAt time.Time) map[string]interface{} {
	return map[string]interface{}{
		"email":             contact.Email,
		"external_id":       contactExternalIDArg(contact.ExternalID),
		"timezone":          contactToNullString(contact.Timezone),
		"language":          contactToNullString(contact.Language),
		"first_name":        contactToNullString(contact.FirstName),
		"last_name":         contactToNullString(contact.LastName),
		"full_name":         contactToNullString(contact.FullName),
		"phone":             contactToNullString(contact.Phone),
		"address_line_1":    contactToNullString(contact.AddressLine1),
		"address_line_2":    contactToNullString(contact.AddressLine2),
		"country":           contactToNullString(contact.Country),
		"postcode":          contactToNullString(contact.Postcode),
		"state":             contactToNullString(contact.State),
		"job_title":         contactToNullString(contact.JobTitle),
		"custom_string_1":   contactToNullString(contact.CustomString1),
		"custom_string_2":   contactToNullString(contact.CustomString2),
		"custom_string_3":   contactToNullString(contact.CustomString3),
		"custom_string_4":   contactToNullString(contact.CustomString4),
		"custom_string_5":   contactToNullString(contact.CustomString5),
		"custom_number_1":   contactToNullFloat64(contact.CustomNumber1),
		"custom_number_2":   contactToNullFloat64(contact.CustomNumber2),
		"custom_number_3":   contactToNullFloat64(contact.CustomNumber3),
		"custom_number_4":   contactToNullFloat64(contact.CustomNumber4),
		"custom_number_5":   contactToNullFloat64(contact.CustomNumber5),
		"custom_datetime_1": contactToNullTime(contact.CustomDatetime1),
		"custom_datetime_2": contactToNullTime(contact.CustomDatetime2),
		"custom_datetime_3": contactToNullTime(contact.CustomDatetime3),
		"custom_datetime_4": contactToNullTime(contact.CustomDatetime4),
		"custom_datetime_5": contactToNullTime(contact.CustomDatetime5),
		"custom_json_1":     contactToNullJSON(contact.CustomJSON1),
		"custom_json_2":     contactToNullJSON(contact.CustomJSON2),
		"custom_json_3":     contactToNullJSON(contact.CustomJSON3),
		"custom_json_4":     contactToNullJSON(contact.CustomJSON4),
		"custom_json_5":     contactToNullJSON(contact.CustomJSON5),
		"updated_at":        updatedAt,
		"db_updated_at":     contact.DBUpdatedAt,

		"tracking_opens_consent":      contactToNullString(contact.TrackingOpensConsent),
		"tracking_clicks_consent":     contactToNullString(contact.TrackingClicksConsent),
		"tracking_consent_updated_at": contactToNullTime(contact.TrackingConsentUpdatedAt),
		"tracking_consent_source":     contactToNullString(contact.TrackingConsentSource),
	}
}
