package domain

import (
	"context"
	"fmt"
	"net/url"
	"time"

	"github.com/asaskevich/govalidator"
)

//go:generate mockgen -destination mocks/mock_contact_list_service.go -package mocks github.com/Notifuse/notifuse/internal/domain ContactListService
//go:generate mockgen -destination mocks/mock_contact_list_repository.go -package mocks github.com/Notifuse/notifuse/internal/domain ContactListRepository

// ContactListStatus represents the status of a contact's subscription to a list
type ContactListStatus string

const (
	// ContactListStatusActive indicates an active subscription
	ContactListStatusActive ContactListStatus = "active"
	// ContactListStatusPending indicates a pending subscription (e.g., waiting for double opt-in)
	ContactListStatusPending ContactListStatus = "pending"
	// ContactListStatusUnsubscribed indicates an unsubscribed status
	ContactListStatusUnsubscribed ContactListStatus = "unsubscribed"
	// ContactListStatusBounced indicates the contact's email has bounced
	ContactListStatusBounced ContactListStatus = "bounced"
	// ContactListStatusComplained indicates the contact has complained (e.g., marked as spam)
	ContactListStatusComplained ContactListStatus = "complained"
)

// IsTerminalContactListStatus returns true for statuses that should not be overwritten
// (bounced and complained contacts must stay suppressed for deliverability and compliance)
func IsTerminalContactListStatus(status ContactListStatus) bool {
	return status == ContactListStatusBounced || status == ContactListStatusComplained
}

// IsOptOutContactListStatus reports whether a status records that the contact must not be
// mailed on the list: an unsubscribe, a bounce or a complaint. Nothing writes a contact
// out of one of them implicitly; see ContactListStatusTransitionAllowed.
func IsOptOutContactListStatus(status ContactListStatus) bool {
	return status == ContactListStatusUnsubscribed || IsTerminalContactListStatus(status)
}

// OptOutContactListStatuses returns the statuses IsOptOutContactListStatus recognizes.
func OptOutContactListStatuses() []ContactListStatus {
	return []ContactListStatus{ContactListStatusUnsubscribed, ContactListStatusBounced, ContactListStatusComplained}
}

// ContactListStatusTransitionAllowed reports whether a plain status change, one that does
// not ask to re-subscribe, may move a row from one status to another. A row that is not
// opted out may go anywhere. An opted-out row may only move to a stronger opt-out:
// unsubscribed to bounced or complained, bounced to complained. A complaint is final.
// Leaving an opt-out for active is a re-subscription, which only an explicit
// resubscribe flag performs (ResubscribeContactToList).
func ContactListStatusTransitionAllowed(from, to ContactListStatus) bool {
	if from == to || !IsOptOutContactListStatus(from) {
		return true
	}
	switch from {
	case ContactListStatusUnsubscribed:
		return IsTerminalContactListStatus(to)
	case ContactListStatusBounced:
		return to == ContactListStatusComplained
	}
	return false
}

// ContactList represents the relationship between a contact and a list
type ContactList struct {
	// ContactID is the contact the row belongs to. Email is that contact's email, read
	// through the contact: the row itself is keyed by the id.
	ContactID string            `json:"contact_id,omitempty"`
	Email     string            `json:"email"`
	ListID    string            `json:"list_id"`
	ListName  string            `json:"list_name"`
	Status    ContactListStatus `json:"status"`
	CreatedAt time.Time         `json:"created_at"`
	UpdatedAt time.Time         `json:"updated_at"`
	DeletedAt *time.Time        `json:"deleted_at"`
}

// Validate performs validation on the contact list fields
func (cl *ContactList) Validate() error {
	// Check required fields
	if cl.Email == "" {
		return fmt.Errorf("email is required")
	}
	if !govalidator.IsEmail(cl.Email) {
		return fmt.Errorf("invalid email format: %s", cl.Email)
	}

	if cl.ListID == "" {
		return fmt.Errorf("list_id is required")
	}
	if len(cl.ListID) > 20 {
		return fmt.Errorf("list_id length must be between 1 and 20")
	}

	if cl.Status == "" {
		return fmt.Errorf("status is required")
	}

	// Validate status is one of the allowed values
	validStatus := false
	for _, status := range []ContactListStatus{
		ContactListStatusActive,
		ContactListStatusPending,
		ContactListStatusUnsubscribed,
		ContactListStatusBounced,
		ContactListStatusComplained,
	} {
		if cl.Status == status {
			validStatus = true
			break
		}
	}

	if !validStatus {
		return fmt.Errorf("invalid status: %s", cl.Status)
	}

	return nil
}

// For database scanning
type dbContactList struct {
	ContactID string
	Email     string
	ListID    string
	Status    string
	CreatedAt time.Time
	UpdatedAt time.Time
	DeletedAt *time.Time
}

// ScanContactList scans a contact list from the database: the id of its contact, the email
// that contact holds, then the columns of the row.
func ScanContactList(scanner interface {
	Scan(dest ...interface{}) error
}) (*ContactList, error) {
	var dbcl dbContactList
	if err := scanner.Scan(
		&dbcl.ContactID,
		&dbcl.Email,
		&dbcl.ListID,
		&dbcl.Status,
		&dbcl.CreatedAt,
		&dbcl.UpdatedAt,
		&dbcl.DeletedAt,
	); err != nil {
		return nil, err
	}

	cl := &ContactList{
		ContactID: dbcl.ContactID,
		Email:     dbcl.Email,
		ListID:    dbcl.ListID,
		Status:    ContactListStatus(dbcl.Status),
		CreatedAt: dbcl.CreatedAt,
		UpdatedAt: dbcl.UpdatedAt,
		DeletedAt: dbcl.DeletedAt,
	}

	return cl, nil
}

// // Request/Response types
// type AddContactToListRequest struct {
// 	WorkspaceID string `json:"workspace_id"`
// 	Email       string `json:"email"`
// 	ListID      string `json:"list_id"`
// 	Status      string `json:"status"`
// }

// func (r *AddContactToListRequest) Validate() (contactList *ContactList, workspaceID string, err error) {
// 	if r.WorkspaceID == "" {
// 		return nil, "", fmt.Errorf("workspace_id is required")
// 	}

// 	if r.Email == "" {
// 		return nil, "", fmt.Errorf("email is required")
// 	}
// 	if !govalidator.IsEmail(r.Email) {
// 		return nil, "", fmt.Errorf("invalid email format: %s", r.Email)
// 	}

// 	if r.ListID == "" {
// 		return nil, "", fmt.Errorf("list_id is required")
// 	}

// 	if r.Status == "" {
// 		return nil, "", fmt.Errorf("status is required")
// 	}

// 	// Validate status is one of the allowed values
// 	validStatus := false
// 	for _, status := range []string{"active", "pending", "unsubscribed", "blacklisted"} {
// 		if r.Status == status {
// 			validStatus = true
// 			break
// 		}
// 	}

// 	if !validStatus {
// 		return nil, "", fmt.Errorf("invalid status: %s", r.Status)
// 	}

// 	return &ContactList{
// 		Email:  r.Email,
// 		ListID: r.ListID,
// 		Status: ContactListStatus(r.Status),
// 	}, r.WorkspaceID, nil
// }

// GetContactListRequest designates the contact by contact_id, by email, or by both.
type GetContactListRequest struct {
	WorkspaceID string `json:"workspace_id"`
	ContactID   string `json:"contact_id,omitempty"`
	Email       string `json:"email,omitempty"`
	ListID      string `json:"list_id"`
}

// Contact is the contact the request designates.
func (r *GetContactListRequest) Contact() ContactDesignation {
	return ContactDesignation{ContactID: r.ContactID, Email: r.Email}
}

func (r *GetContactListRequest) FromURLParams(queryParams url.Values) (err error) {
	r.WorkspaceID = queryParams.Get("workspace_id")
	r.ContactID = queryParams.Get("contact_id")
	r.Email = queryParams.Get("email")
	r.ListID = queryParams.Get("list_id")

	if r.WorkspaceID == "" {
		return fmt.Errorf("workspace_id is required")
	}

	if err := validateContactDesignation(&r.ContactID, r.Email); err != nil {
		return err
	}

	if r.ListID == "" {
		return fmt.Errorf("list_id is required")
	}

	return nil
}

type GetContactsByListRequest struct {
	WorkspaceID string `json:"workspace_id"`
	ListID      string `json:"list_id"`
}

func (r *GetContactsByListRequest) FromURLParams(queryParams url.Values) (err error) {
	r.WorkspaceID = queryParams.Get("workspace_id")
	r.ListID = queryParams.Get("list_id")

	if r.WorkspaceID == "" {
		return fmt.Errorf("workspace_id is required")
	}

	if r.ListID == "" {
		return fmt.Errorf("list_id is required")
	}

	if !govalidator.IsAlphanumeric(r.ListID) {
		return fmt.Errorf("list_id must be alphanumeric")
	}

	return nil
}

// GetListsByContactRequest designates the contact by contact_id, by email, or by both.
type GetListsByContactRequest struct {
	WorkspaceID string `json:"workspace_id"`
	ContactID   string `json:"contact_id,omitempty"`
	Email       string `json:"email,omitempty"`
}

// Contact is the contact the request designates.
func (r *GetListsByContactRequest) Contact() ContactDesignation {
	return ContactDesignation{ContactID: r.ContactID, Email: r.Email}
}

func (r *GetListsByContactRequest) FromURLParams(queryParams url.Values) (err error) {
	r.WorkspaceID = queryParams.Get("workspace_id")
	r.ContactID = queryParams.Get("contact_id")
	r.Email = queryParams.Get("email")

	if r.WorkspaceID == "" {
		return fmt.Errorf("workspace_id is required")
	}

	return validateContactDesignation(&r.ContactID, r.Email)
}

// validateContactDesignation validates the contact_id and the email of a request as a
// ContactDesignation, and writes the id in its canonical form.
func validateContactDesignation(contactID *string, email string) error {
	designation := ContactDesignation{ContactID: *contactID, Email: email}
	if err := designation.Validate(); err != nil {
		return err
	}
	*contactID = designation.ContactID
	return nil
}

// UpdateContactListStatusRequest designates the contact by contact_id, by email, or by both.
type UpdateContactListStatusRequest struct {
	WorkspaceID string `json:"workspace_id"`
	ContactID   string `json:"contact_id,omitempty"`
	Email       string `json:"email,omitempty"`
	ListID      string `json:"list_id"`
	Status      string `json:"status"`
	// Resubscribe sets an unsubscribed row back to active, which a plain status change
	// refuses. Only with status active. A console user may also clear a bounce this
	// way; an API key may not, and nobody can clear a complaint.
	Resubscribe bool `json:"resubscribe,omitempty"`
}

// Contact is the contact the request designates.
func (r *UpdateContactListStatusRequest) Contact() ContactDesignation {
	return ContactDesignation{ContactID: r.ContactID, Email: r.Email}
}

func (r *UpdateContactListStatusRequest) Validate() (workspaceID string, list *ContactList, err error) {
	if r.WorkspaceID == "" {
		return "", nil, fmt.Errorf("workspace_id is required")
	}

	if err := validateContactDesignation(&r.ContactID, r.Email); err != nil {
		return "", nil, err
	}

	if r.ListID == "" {
		return "", nil, fmt.Errorf("list_id is required")
	}

	if r.Status == "" {
		return "", nil, fmt.Errorf("status is required")
	}

	// Validate status is one of the allowed values
	validStatus := false
	for _, status := range []string{
		string(ContactListStatusActive),
		string(ContactListStatusPending),
		string(ContactListStatusUnsubscribed),
		string(ContactListStatusBounced),
		string(ContactListStatusComplained),
	} {
		if r.Status == status {
			validStatus = true
			break
		}
	}

	if !validStatus {
		return "", nil, fmt.Errorf("invalid status: %s", r.Status)
	}

	if r.Resubscribe && r.Status != string(ContactListStatusActive) {
		return "", nil, fmt.Errorf("resubscribe requires status %q", ContactListStatusActive)
	}

	return r.WorkspaceID, &ContactList{
		ContactID: r.ContactID,
		Email:     r.Email,
		ListID:    r.ListID,
		Status:    ContactListStatus(r.Status),
	}, nil
}

// RemoveContactFromListRequest designates the contact by contact_id, by email, or by both.
type RemoveContactFromListRequest struct {
	WorkspaceID string `json:"workspace_id"`
	ContactID   string `json:"contact_id,omitempty"`
	Email       string `json:"email,omitempty"`
	ListID      string `json:"list_id"`
}

// Contact is the contact the request designates.
func (r *RemoveContactFromListRequest) Contact() ContactDesignation {
	return ContactDesignation{ContactID: r.ContactID, Email: r.Email}
}

func (r *RemoveContactFromListRequest) Validate() (err error) {
	if r.WorkspaceID == "" {
		return fmt.Errorf("workspace_id is required")
	}

	if err := validateContactDesignation(&r.ContactID, r.Email); err != nil {
		return err
	}

	if r.ListID == "" {
		return fmt.Errorf("list_id is required")
	}

	return nil
}

// ContactListService provides operations for managing contact list relationships
type ContactListService interface {

	// Each method that takes a contact answers ErrContactNotFound for an id that
	// designates nobody, and *ErrContactIdentityConflict when the contact its id
	// designates does not hold the email given with it.

	// GetContactListByIDs retrieves the row of a contact on a list
	GetContactListByIDs(ctx context.Context, workspaceID string, contact ContactDesignation, listID string) (*ContactList, error)

	// GetContactsByListID retrieves all contacts for a list
	GetContactsByListID(ctx context.Context, workspaceID string, listID string) ([]*ContactList, error)

	// GetListsByContact retrieves all lists for a contact
	GetListsByContact(ctx context.Context, workspaceID string, contact ContactDesignation) ([]*ContactList, error)

	// UpdateContactListStatus updates the status of a contact on a list
	// A change out of an opt-out returns ErrContactListOptedOut, unless resubscribe
	// asks for one the caller may make.
	UpdateContactListStatus(ctx context.Context, workspaceID string, contact ContactDesignation, listID string, status ContactListStatus, resubscribe bool) (*UpdateContactListStatusResult, error)

	// RemoveContactFromList removes a contact from a list
	RemoveContactFromList(ctx context.Context, workspaceID string, contact ContactDesignation, listID string) error
}

type ContactListRepository interface {
	// The rows belong to a contact, by its id. Where a method takes a contact, the caller
	// gives that id, or an email: the contact that holds the email when the statement
	// runs. A ContactList to write designates its contact by ContactID, or by Email when
	// ContactID is empty.

	// AddContactToList adds a contact to a list. A row that is unsubscribed, bounced or
	// complained keeps its status: the write is skipped without an error. It sets the
	// ContactID and the Email of contactList to those of the contact, and returns
	// ErrContactNotFound when nobody is designated.
	AddContactToList(ctx context.Context, workspaceID string, contactList *ContactList) error

	// ResubscribeContactToList writes contactList's status over an unsubscribed row, and
	// over a bounced one when clearBounce is set, never over a complaint. It is the one
	// way out of an opt-out, for the contact's own subscription and the explicit
	// resubscribe flag. It reports whether a row was written.
	ResubscribeContactToList(ctx context.Context, workspaceID string, contactList *ContactList, clearBounce bool) (bool, error)

	// BulkAddContactsToLists adds the contacts that have these ids to each of the lists
	// in a single operation. An id that designates nobody gets no row.
	BulkAddContactsToLists(ctx context.Context, workspaceID string, contactIDs []string, listIDs []string, status ContactListStatus) error

	// GetContactListByIDs retrieves the row of a contact on a list
	GetContactListByIDs(ctx context.Context, workspaceID string, contact, listID string) (*ContactList, error)

	// GetContactListIncludingRemoved retrieves the contact's row on the list even when
	// they were removed from it (DeletedAt set), for checks that read the status a
	// removal leaves in place: unsubscribed, bounced or complained
	GetContactListIncludingRemoved(ctx context.Context, workspaceID string, contact, listID string) (*ContactList, error)

	// GetOptOutsRestoredOnInsert returns the rows that inserting the address into
	// contacts would put back now on the given lists: the unsubscribes, bounces and
	// complaints a deleted contact left, kept as hashes until the address comes back
	// (restore_contact_opt_outs). A row of a contact removed from the list has DeletedAt
	// set. It returns none while the address is a contact, since only an insert restores.
	GetOptOutsRestoredOnInsert(ctx context.Context, workspaceID string, email string, listIDs []string) ([]*ContactList, error)

	// GetContactsByListID retrieves all contacts for a list
	GetContactsByListID(ctx context.Context, workspaceID string, listID string) ([]*ContactList, error)

	// GetListsByEmail retrieves all lists for a contact
	GetListsByEmail(ctx context.Context, workspaceID string, contact string) ([]*ContactList, error)

	// UpdateContactListStatus updates the status of a contact on a list
	// A row that is opted out only moves to a stronger opt-out
	// (ContactListStatusTransitionAllowed); otherwise ErrContactListOptedOut.
	UpdateContactListStatus(ctx context.Context, workspaceID string, contact, listID string, status ContactListStatus) error

	// MarkContactListUnsubscribed records a contact's opt-out on their row on the list
	// and reports whether a row took it. A bounced or complained row is kept, and a
	// removed row stays removed: unlike UpdateContactListStatus it never adds the
	// contact back. A non-zero unchangedSince also keeps a row whose updated_at is
	// after it, so an opt-out the provider posts again never overrides a newer
	// subscription change; zero sets no such condition. It reports false both for a
	// kept row and for no row at all.
	MarkContactListUnsubscribed(ctx context.Context, workspaceID string, contact, listID string, unchangedSince time.Time) (bool, error)

	// UnsubscribeActiveOrPendingContactList ends, in one statement, the membership of a
	// contact that is active or pending on the list and not removed from it. It returns
	// what an undo needs to put the row back, nil when no row was in that state.
	UnsubscribeActiveOrPendingContactList(ctx context.Context, workspaceID string, contact, listID string) (*ListUnsubscription, error)

	// RestoreUnsubscribedContactList puts an unsubscribed row that was not removed back
	// to the status an unsubscribe ended (active or pending), in one statement, and
	// reports whether it did. A non-zero leftAt, the updated_at that unsubscribe left,
	// keeps a row written since.
	RestoreUnsubscribedContactList(ctx context.Context, workspaceID string, contact, listID string, to ContactListStatus, leftAt time.Time) (bool, error)

	// RemoveContactFromList removes a contact from a list
	RemoveContactFromList(ctx context.Context, workspaceID string, contact, listID string) error

	// DeleteForEmail deletes every row of a contact
	DeleteForEmail(ctx context.Context, workspaceID, contact string) error
}

// ErrContactListNotFound is returned when a contact list is not found
type ErrContactListNotFound struct {
	Message string
}

func (e *ErrContactListNotFound) Error() string {
	return e.Message
}

// ErrContactListOptedOut is a status change refused because the contact opted out of the
// list: the row stays in Status. The handler answers 409.
type ErrContactListOptedOut struct {
	Status ContactListStatus
}

func (e *ErrContactListOptedOut) Error() string {
	switch e.Status {
	case ContactListStatusUnsubscribed:
		return "the contact unsubscribed from this list: set resubscribe to true to subscribe them again"
	case ContactListStatusBounced:
		return "the contact's address bounced on this list: only a console user can re-subscribe them"
	default:
		return fmt.Sprintf("the contact is %s on this list, which cannot be changed", e.Status)
	}
}

// UpdateContactListStatusResult represents the result of updating a contact list status
type UpdateContactListStatusResult struct {
	Success bool   `json:"success"`
	Message string `json:"message"`
	Found   bool   `json:"found"` // Whether the contact was found in the list
}
