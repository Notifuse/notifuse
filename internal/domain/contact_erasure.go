package domain

//go:generate mockgen -destination mocks/mock_contact_erasure_repository.go -package mocks github.com/Notifuse/notifuse/internal/domain ContactErasureRepository,SendErasureRepository

import (
	"context"
	"time"
)

// OptOutHashSource says what recorded an opt-out hash.
type OptOutHashSource string

const (
	// OptOutHashSourceDelete is contacts.delete.
	OptOutHashSourceDelete OptOutHashSource = "delete"
	// OptOutHashSourceRetention is the data retention purge of inactive contacts.
	OptOutHashSourceRetention OptOutHashSource = "retention"
	// OptOutHashSourceMigration is the upgrade to 46.0, for an address no contact holds.
	OptOutHashSourceMigration OptOutHashSource = "migration"
	// OptOutHashSourceUnsubscribe is an unsubscribe link, for an address no contact holds, or a
	// list that could not be written.
	OptOutHashSourceUnsubscribe OptOutHashSource = "unsubscribe"
)

// OptOutHashRetentionYears is how long a deleted contact's opt-outs are remembered, in
// calendar years. The CNIL asks for an opposition list kept at least three years with only
// the data it needs.
const OptOutHashRetentionYears = 3

// OptOutHashExpiry returns the recording date before which an opt-out hash is deleted.
// Calendar years, not a count of days: three years span a leap day or not.
func OptOutHashExpiry(now time.Time) time.Time {
	return now.AddDate(-OptOutHashRetentionYears, 0, 0)
}

// ErasureRequest is a row of the erasure queue: a contact whose deletion has started and
// whose rows are still being erased. Once the contact row is gone it is what keeps the
// contact's id and the address it held. A request written before 46.0, or for an address
// no contact holds, has no ContactID.
//
// A request outlives the first pass that finishes it. A write that was in flight when the
// contact was deleted can land after that pass, so the request is closed only by a pass that
// starts at least ErasureSettleTime after the deletion: in practice, the next daily run.
type ErasureRequest struct {
	ID        string
	Email     string
	ContactID string
	// EnqueuedAt is when the contact was deleted, or when a pass last failed. Only
	// ErasureQueue fills it.
	EnqueuedAt time.Time
}

// ErasureSettleTime is how long after a deletion a write in flight may still land.
const ErasureSettleTime = time.Hour

// Scope is what finishing the request erases in the tables that keep an address.
func (r ErasureRequest) Scope() ErasureScope {
	return ErasureScope{ContactID: r.ContactID, Email: r.Email}
}

// ErasureScope says which rows an erasure reaches in a table that keeps an address beside a
// contact id (queued emails, message history, provider events, web analytics rows).
//
// While the contact still exists (ContactAlive, the steps before its row is deleted): the
// rows noted with its id, and the rows noted with no contact at its address, as long as
// the contact still holds that address when the statement runs.
//
// Once the contact row is gone: the rows noted with its id, and the rows at the address
// noted with no contact, or with a contact that no longer exists, as long as no contact
// holds the address. The rows of another contact that took the address carry that
// contact's id and are never reached. Without a ContactID, only that second part applies.
type ErasureScope struct {
	ContactID    string
	Email        string
	ContactAlive bool
}

// ContactErasureRepository holds the erasure steps of a contact that span tables no other
// repository owns: the erasure requests, the transaction that deletes the contact row, their
// automation journeys, the webhook deliveries that carry them, and the hashes that keep
// their opt-outs once they are deleted.
type ContactErasureRepository interface {
	// OpenRequest writes the erasure request of a contact that is about to be deleted. A
	// request already there for that contact (a deletion given up earlier) is taken over
	// and keeps its address, which DeleteContact replaces with the one it reads under the lock.
	OpenRequest(ctx context.Context, workspaceID, contactID, email string) (*ErasureRequest, error)

	// OpenRequestForAddress writes an erasure request for an address no contact holds.
	OpenRequestForAddress(ctx context.Context, workspaceID, email string) (*ErasureRequest, error)

	// ResumableRequests returns the requests a deletion can finish, none of which names a
	// contact that still exists: the request of the contact id when the designation gives
	// one, otherwise every request at the address, and only if no contact holds it.
	ResumableRequests(ctx context.Context, workspaceID string, contact ContactDesignation) ([]ErasureRequest, error)

	// RequestIsSettled reports whether a request is at least ErasureSettleTime old, by the
	// clock of the database. A request that is no longer there is not settled.
	RequestIsSettled(ctx context.Context, workspaceID, requestID string) (bool, error)

	// CloseRequest removes a request whose erasure is finished: a pass that began once the
	// request was settled went to its end.
	CloseRequest(ctx context.Context, workspaceID, requestID string) error

	// DeleteContact deletes the contact row of a request, in one transaction: the row is
	// locked and its address read again under the lock (it may have changed since the
	// request was written); the contact's list rows are deleted, their unsubscribed, bounced
	// and complained ones (removed ones included) copied to contact_opt_out_hashes under the
	// keyed hash of that address, or, with forgetOptOuts, the hashes of that address
	// forgotten; the contact row goes; the request takes that address and the time of the
	// deletion. It returns the address, and false when the contact was already gone.
	DeleteContact(ctx context.Context, workspaceID string, request ErasureRequest, forgetOptOuts bool, source OptOutHashSource) (email string, deleted bool, err error)

	// ForgetOptOutHashes deletes every hash kept for the address, such as one an earlier
	// attempt to delete the contact recorded: forget_opt_outs keeps nothing.
	ForgetOptOutHashes(ctx context.Context, workspaceID, email string) error

	// DeleteJourneys deletes the contact's automation journeys (their step executions
	// cascade) and their automation_trigger_log rows.
	DeleteJourneys(ctx context.Context, workspaceID, contactID string) error

	// DeleteEngagement deletes the contact's engagement row (the data retention clock).
	DeleteEngagement(ctx context.Context, workspaceID, contactID string) error

	// DeleteWebhookDeliveries deletes the webhook deliveries that carry the contact,
	// whatever their status, except the two kinds the deletion itself sends, contact.deleted
	// and segment.left: they are how subscribers learn of it. A payload that carries a
	// contact id is chosen by it alone; one written before 46.0, which carries none, by its
	// address, and only if no contact holds that address.
	DeleteWebhookDeliveries(ctx context.Context, workspaceID string, scope ErasureScope) (int64, error)

	// DeleteWebhookDeliveriesOf is DeleteWebhookDeliveries for several contacts that are gone, in
	// one reading of the table.
	DeleteWebhookDeliveriesOf(ctx context.Context, workspaceID string, scopes []ErasureScope) (int64, error)

	// PurgeOptOutHashes deletes the hashes recorded before recordedBefore, and those of
	// lists that were deleted since. It reports how many it deleted.
	PurgeOptOutHashes(ctx context.Context, workspaceID string, recordedBefore time.Time) (int64, error)
}

// SendErasureRepository erases what the sending engine keeps of a contact. The row of the contact
// decides: whatever the engine writes about somebody locks it first, and writes nothing personal
// once it is gone.
type SendErasureRepository interface {
	// EndContactEmails ends the emails that wait for a contact about to be deleted, and empties the
	// messages at the address that name no contact: nothing would link them to this one later. An
	// email that an attempt holds is left to it.
	EndContactEmails(ctx context.Context, workspaceID string, scope ErasureScope) error

	// EraseContactEmails erases the rest once the contact is gone. It reports false while an attempt
	// still holds one of the emails: the erasure is then finished by a later pass.
	EraseContactEmails(ctx context.Context, workspaceID string, scope ErasureScope) (done bool, err error)
}
