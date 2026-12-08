package domain

import (
	"errors"
	"fmt"
	"strings"
)

// Since 46.0 a contact has an id, and a request can designate a contact by its id, its email
// or its external_id. The email of a contact found by its id or its external_id can change;
// a request that gives an email alone never renames anybody: an unknown email is a new
// contact.

var (
	// ErrContactEmailRequired: the identifiers given designate nobody, and a contact cannot
	// be created without an email.
	ErrContactEmailRequired = errors.New("email is required to create a contact")
	// ErrContactIdentifierRequired: a request must give an id, an email or an external_id.
	ErrContactIdentifierRequired = errors.New("a contact id, email or external_id is required")
	// ErrContactUpsertConflict: the write kept meeting concurrent writes of the same
	// contact, or of its identifiers, and gave up. It says nothing of who holds what: it is
	// what a caller that designates contacts by their email alone gets.
	ErrContactUpsertConflict = errors.New("the contact was changed by another request at the same time: try again")
	// ErrContactUpsertRetry is what one attempt of an upsert returns when another write
	// changed, between its lookup and its write, what its identifiers designate: the
	// attempt wrote nothing, and its transaction is to be rolled back and started again
	// from the lookup.
	ErrContactUpsertRetry = errors.New("the contact changed during the upsert")
	// ErrContactUpsertUniqueViolation is the ErrContactUpsertRetry of a write that ran into
	// the unique index of the email or of the external_id. PostgreSQL has aborted the
	// transaction it ran in.
	ErrContactUpsertUniqueViolation = fmt.Errorf("%w: another contact took the email or the external_id first", ErrContactUpsertRetry)
)

// ContactUpsertLookup is what a request gives to designate a contact, and the contact each
// identifier designates today.
type ContactUpsertLookup struct {
	// The identifiers as given; empty when the request does not give one.
	ID         string
	Email      string
	ExternalID string
	// The id of the contact each given identifier designates; empty when it designates
	// nobody.
	ByID         string
	ByEmail      string
	ByExternalID string
}

// ContactUpsertAction is what an upsert does once its identifiers are resolved.
type ContactUpsertAction string

const (
	ContactUpsertCreate ContactUpsertAction = "create"
	ContactUpsertUpdate ContactUpsertAction = "update"
)

// ContactUpsertDecision is the outcome of ResolveContactUpsert: create a contact, or update
// the one whose id it gives.
type ContactUpsertDecision struct {
	Action    ContactUpsertAction
	ContactID string
}

// ErrContactIdentityConflict is returned when the identifiers of a request cannot designate
// one contact: they designate several, or the one they designate has another email and the
// request may not change it. Lookup says which identifier designates which contact.
type ErrContactIdentityConflict struct {
	Lookup ContactUpsertLookup
	// RenameRefused: one contact is designated, by its id or external_id, under another
	// email than the one given, and the caller may not change a contact's email.
	RenameRefused bool
}

func (e *ErrContactIdentityConflict) Error() string {
	l := e.Lookup
	var parts []string
	if l.ID != "" && l.ByID != "" {
		parts = append(parts, fmt.Sprintf("id %q is contact %s", l.ID, l.ByID))
	}
	if l.Email != "" && l.ByEmail != "" {
		parts = append(parts, fmt.Sprintf("email %q is contact %s", l.Email, l.ByEmail))
	}
	if l.ExternalID != "" && l.ByExternalID != "" {
		parts = append(parts, fmt.Sprintf("external_id %q is contact %s", l.ExternalID, l.ByExternalID))
	}
	if len(parts) == 0 {
		// Three attempts met a concurrent write each time, and none could say who holds what.
		return "the contact was changed by another request at the same time: try again"
	}
	if e.RenameRefused {
		return fmt.Sprintf("%s, whose email is not %q, and this request cannot change the email of a contact", strings.Join(parts, ", "), l.Email)
	}
	return "the identifiers given designate different contacts: " + strings.Join(parts, ", ")
}

// ResolveContactUpsert decides what an upsert does from what its identifiers designate.
// canRename says whether the caller may change the email of an existing contact.
//
//   - an id that designates nobody: ErrContactNotFound, whatever else is given;
//   - nobody designated: a creation, which needs an email;
//   - one contact designated: an update of that contact. An email given that designates nobody
//     becomes its email, when canRename allows it; an external_id given that designates
//     nobody becomes its external_id;
//   - several contacts designated: ErrContactIdentityConflict.
//
// It reads, for each identifier, only what a given identifier designates.
func ResolveContactUpsert(l ContactUpsertLookup, canRename bool) (ContactUpsertDecision, error) {
	if l.ID == "" && l.Email == "" && l.ExternalID == "" {
		return ContactUpsertDecision{}, ErrContactIdentifierRequired
	}
	if l.ID != "" && l.ByID == "" {
		return ContactUpsertDecision{}, ErrContactNotFound
	}

	found := ""
	for _, designated := range []struct{ given, contact string }{
		{l.ID, l.ByID}, {l.Email, l.ByEmail}, {l.ExternalID, l.ByExternalID},
	} {
		if designated.given == "" || designated.contact == "" {
			continue
		}
		if found != "" && found != designated.contact {
			return ContactUpsertDecision{}, &ErrContactIdentityConflict{Lookup: l}
		}
		found = designated.contact
	}

	if found == "" {
		if l.Email == "" {
			return ContactUpsertDecision{}, ErrContactEmailRequired
		}
		return ContactUpsertDecision{Action: ContactUpsertCreate}, nil
	}

	// The contact was found by its id or external_id, and the email given is not its own
	// (it would have designated it): the update changes its email.
	if l.Email != "" && l.ByEmail == "" && !canRename {
		return ContactUpsertDecision{}, &ErrContactIdentityConflict{Lookup: l, RenameRefused: true}
	}
	return ContactUpsertDecision{Action: ContactUpsertUpdate, ContactID: found}, nil
}

// ContactUpsertOptions narrow what an upsert may do, for the callers that do not have the
// right to designate a contact by anything but its email, or to change an email.
type ContactUpsertOptions struct {
	// EmailOnly: the caller designates a contact by its email alone. The id and the
	// external_id of its request are dropped before any lookup, and are not written.
	EmailOnly bool
	// NoRename: the caller may designate a contact by its id or external_id, but not change
	// its email.
	NoRename bool
	// KeepNulls: a field given as null keeps the value stored, as a field not given does.
	// An import applies it: its bulk statement writes only the fields a row fills, and a
	// row applied on its own must write the same.
	KeepNulls bool
}

// ContactUpsertOption sets one of the ContactUpsertOptions.
type ContactUpsertOption func(*ContactUpsertOptions)

// ContactUpsertEmailOnly is for the public form, signed links and API calls without the right
// to write contacts: they never see a contact not found or an identity conflict.
func ContactUpsertEmailOnly() ContactUpsertOption {
	return func(o *ContactUpsertOptions) { o.EmailOnly = true }
}

// ContactUpsertNoRename is for the Supabase sign-up hook, whose user id must not move a
// contact imported earlier under another address.
func ContactUpsertNoRename() ContactUpsertOption {
	return func(o *ContactUpsertOptions) { o.NoRename = true }
}

// ContactUpsertKeepNulls is for an import row applied on its own: a null (an empty cell of
// a CSV file) erases nothing.
func ContactUpsertKeepNulls() ContactUpsertOption {
	return func(o *ContactUpsertOptions) { o.KeepNulls = true }
}

// ApplyContactUpsertOptions folds options into their settings.
func ApplyContactUpsertOptions(opts ...ContactUpsertOption) ContactUpsertOptions {
	var o ContactUpsertOptions
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	return o
}
