package repository

import (
	"database/sql"
	"errors"
	"fmt"
	"testing"

	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"

	"github.com/Notifuse/notifuse/internal/database/schema"
	"github.com/Notifuse/notifuse/internal/domain"
)

// An empty external_id is no key: it is stored as NULL, which the unique index on
// contacts.external_id leaves out, so any number of contacts can be without one.
func TestContactExternalIDArg(t *testing.T) {
	cases := []struct {
		name string
		in   *domain.NullableString
		want sql.NullString
	}{
		{"absent", nil, sql.NullString{}},
		{"explicit null", &domain.NullableString{IsNull: true}, sql.NullString{}},
		{"empty", &domain.NullableString{String: ""}, sql.NullString{}},
		{"value", &domain.NullableString{String: "user-42"}, sql.NullString{String: "user-42", Valid: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, contactExternalIDArg(tc.in))
		})
	}
}

// Every writer of contacts.external_id goes through contactExternalIDArg: the bulk insert's
// arguments carry NULL for an empty external_id.
func TestContactInsertArgsStoresEmptyExternalIDAsNull(t *testing.T) {
	contact := &domain.Contact{Email: "a@example.com", ExternalID: &domain.NullableString{String: ""}}
	args := contactInsertArgs(contact, contact.CreatedAt)
	assert.Equal(t, sql.NullString{}, args[1])
}

// A unique violation on contacts is told apart by its constraint: on the email key or on the
// external_id key, another contact took the identifier first and the upsert runs again;
// anything else is passed on as it is.
func TestContactUniqueViolation(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want contactConflict
	}{
		{"nil", nil, contactConflictNone},
		{"not a pq error", errors.New("boom"), contactConflictNone},
		{"email key", &pq.Error{Code: "23505", Constraint: "contacts_email_key"}, contactConflictEmail},
		{"external_id key", &pq.Error{Code: "23505", Constraint: "contacts_external_id_key"}, contactConflictExternalID},
		{"wrapped external_id key", fmt.Errorf("insert: %w", &pq.Error{Code: "23505", Constraint: "contacts_external_id_key"}), contactConflictExternalID},
		{"primary key", &pq.Error{Code: "23505", Constraint: "contacts_pkey"}, contactConflictNone},
		{"other table", &pq.Error{Code: "23505", Constraint: "contact_lists_pkey"}, contactConflictNone},
		{"empty constraint", &pq.Error{Code: "23505"}, contactConflictNone},
		{"other code on the email key", &pq.Error{Code: "23503", Constraint: "contacts_email_key"}, contactConflictNone},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, contactUniqueViolation(tc.err))
		})
	}
}

// The constraint names the repository matches are the ones the schema creates.
func TestContactConstraintNamesMatchSchema(t *testing.T) {
	assert.Equal(t, "contacts_email_key", schema.ContactsEmailKeyName)
	assert.Equal(t, "contacts_external_id_key", schema.ContactsExternalIDKeyName)
}
