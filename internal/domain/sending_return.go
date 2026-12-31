package domain

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
)

// SendReturnKind is what came back about an email.
type SendReturnKind string

const (
	SendReturnKindDelivered  SendReturnKind = "delivered"
	SendReturnKindHardBounce SendReturnKind = "hard_bounce"
	// SendReturnKindSoftBounce is a bounce that counts against the address.
	SendReturnKindSoftBounce SendReturnKind = "soft_bounce"
	// SendReturnKindOtherBounce is a bounce that says nothing of the address.
	SendReturnKindOtherBounce SendReturnKind = "other_bounce"
	SendReturnKindComplaint   SendReturnKind = "complaint"
	SendReturnKindUnsubscribe SendReturnKind = "unsubscribe"
	SendReturnKindOpen        SendReturnKind = "open"
	SendReturnKindClick       SendReturnKind = "click"
	SendReturnKindReply       SendReturnKind = "reply"
	SendReturnKindAutoReply   SendReturnKind = "auto_reply"
)

var (
	// ErrSendReturnTokenReused is an event that carries the signature of another one. Nothing
	// was written.
	ErrSendReturnTokenReused = errors.New("the signature of the event was already used")
	// ErrSendReturnUnsigned is a delivery whose signature is missing or wrong.
	ErrSendReturnUnsigned = errors.New("the signature of the delivery is not valid")
	// ErrSendReturnRetry is a delivery to send again: a part of it could not be applied now.
	ErrSendReturnRetry = errors.New("the delivery could not be applied entirely, send it again")
)

// SendReturnError is a write that PostgreSQL refused, without its text, which can quote a row.
type SendReturnError struct{ Code, Name string }

func (e *SendReturnError) Error() string { return "PostgreSQL error " + e.Code + " (" + e.Name + ")" }

// SendReturn is an event of a provider about an email of the workspace.
type SendReturn struct {
	Kind SendReturnKind
	// EventID is the identifier the event has each time it is delivered (ProviderEventID).
	EventID string
	// TokenID identifies the token that signed the event, or is "" when its provider signs the
	// whole body, or nothing.
	TokenID       string
	IntegrationID string
	MessageID     string
	// Address is the one the event is about, written as the history of the email has it.
	Address string
	// Copy tells that Address received a copy of the email.
	Copy bool
	// At is when the provider says it happened, or zero when it does not say.
	At time.Time
	// Detail is what the provider says of a bounce or a complaint.
	Detail string
	// ProviderMessageID and SMTPMessageID identify the email at its provider, when the event
	// tells them.
	ProviderMessageID string
	SMTPMessageID     string
	// Source is the provider a reply came through, and ReplyMessageID the Message-ID of the reply.
	Source         WebhookSource
	ReplyMessageID string
}

// sendReturnTokenNamespace is the UUID namespace of SendReturnTokenID. It must never change: a
// token already used would be accepted again.
var sendReturnTokenNamespace = uuid.MustParse("b7c1f0de-5a92-5c3e-8f14-62d09a7be351")

// SendReturnTokenID identifies the token that signed an event of an integration, without
// keeping it.
func SendReturnTokenID(integrationID, token string) string {
	return uuid.NewSHA1(sendReturnTokenNamespace, []byte(integrationID+"\x00"+token)).String()
}

// SendReturnOutcome is what became of an event.
type SendReturnOutcome string

const (
	// SendReturnApplied is an event applied now.
	SendReturnApplied SendReturnOutcome = "applied"
	// SendReturnKnown is an event that was applied before.
	SendReturnKnown SendReturnOutcome = "known"
	// SendReturnErased is an event about a recipient whose personal data was erased.
	SendReturnErased SendReturnOutcome = "erased"
)

// SendUnsubscribe asks that an address leaves lists, by the signed link of an email.
type SendUnsubscribe struct {
	// Address is the one the link is signed for.
	Address string
	// ListIDs are lists that exist.
	ListIDs []string
	// MessageID is the email the link names, or "".
	MessageID string
	// EventID and TokenID are set when a provider reports it (SendReturn). It is then sent again
	// when it fails.
	EventID string
	TokenID string
	// At is when it happened, or zero for now.
	At time.Time
}

// SendUnsubscribed is what became of a SendUnsubscribe.
type SendUnsubscribed struct {
	// Lists has one entry for each list where a subscription ended.
	Lists []SendUnsubscribedList
	// KeptAside is why a list could not be written, or nil. The unsubscribe is kept beside it, and
	// stops its emails.
	KeptAside error
}

// SendUnsubscribedList is a list where a subscription ended.
type SendUnsubscribedList struct {
	ListID string
	// Ended are the subscriptions that ended, which can be put back.
	Ended []ListUnsubscription
	// HolderEnded tells that the contact who holds the address had one of them.
	HolderEnded bool
}

// SendSubscribe is a contact subscribed to a list again on purpose, by the contact or by the
// workspace. An import is not one.
type SendSubscribe struct {
	// Contact is the id of the contact, or its address.
	Contact string
	ListID  string
	// Confirmed tells that the contact followed the link of a double opt-in: its address works.
	Confirmed bool
	// MembersOnly refuses, with ErrNotOnList, a contact who is not on the list, or no longer: the link of a
	// contact brings nobody to a private list.
	MembersOnly bool
}

// ErrNotOnList is the answer to a SendSubscribe that only a member of the list can ask for.
var ErrNotOnList = errors.New("the contact is not on the list")

// SendSubscribed is what a SendSubscribe did.
type SendSubscribed struct {
	// RefusalLifted tells that it ended a refusal kept beside the list, which its status did not show.
	RefusalLifted bool
}

// SendUndo puts back the status that an unsubscribe ended.
type SendUndo struct {
	// Contact is the id of the contact, or its address.
	Contact string
	ListID  string
	To      ContactListStatus
	// LeftAt is when that unsubscribe was written, or zero when it is not known.
	LeftAt time.Time
}

// SendDelivery is what a provider delivers in one request.
type SendDelivery struct {
	WorkspaceID   string
	IntegrationID string
	Provider      EmailProviderKind
	// Events have the address as the provider writes it. Copy is not known yet.
	Events []SendReturn
}

// SendReturnedEmail is an email that an event names.
type SendReturnedEmail struct {
	Address string
	Copies  []string
	// ListID is the list the email was sent for, or "" when it was for none, or for one that was
	// deleted since.
	ListID string
}

//go:generate mockgen -destination mocks/mock_send_returns.go -package mocks github.com/Notifuse/notifuse/internal/domain SendReturns

// SendReturns applies what the providers deliver, for the sending engine.
type SendReturns interface {
	// Receive applies each event of a delivery once. It returns ErrSendReturnRetry when some could
	// not be applied now: the others are, and will be left out when it is delivered again.
	Receive(ctx context.Context, delivery SendDelivery) error
}

//go:generate mockgen -destination mocks/mock_send_interactions.go -package mocks github.com/Notifuse/notifuse/internal/domain SendInteractions

// SendInteractions records what the readers of the emails do, for the sending engine.
type SendInteractions interface {
	// RecordOpen records that the pixel of an email was read.
	RecordOpen(ctx context.Context, workspaceID, messageID string) error
	// RecordClick records a click. link is "" for one that has no destination to keep, and verified
	// tells that the workspace signed it.
	RecordClick(ctx context.Context, workspaceID, messageID, link string, verified bool) error
}

//go:generate mockgen -destination mocks/mock_send_subscriptions.go -package mocks github.com/Notifuse/notifuse/internal/domain SendSubscriptions

// SendSubscriptions writes what the contacts want of the lists, for the sending engine.
type SendSubscriptions interface {
	// Unsubscribe keeps the refusal of every list, even when the list cannot be written.
	Unsubscribe(ctx context.Context, workspaceID string, request SendUnsubscribe) (SendUnsubscribed, error)
	// RecordUnsubscribe tells that an email made someone unsubscribe, when the lists are already
	// written.
	RecordUnsubscribe(ctx context.Context, workspaceID, messageID string) error
	// Subscribe subscribes the contact, whatever its status on the list was: what keeps an address from being
	// written to is not on the lists. It returns ErrContactNotFound when there is no such contact.
	Subscribe(ctx context.Context, workspaceID string, request SendSubscribe) (SendSubscribed, error)
	// UndoUnsubscribe reports whether the status was put back. A row written since is left alone.
	UndoUnsubscribe(ctx context.Context, workspaceID string, request SendUndo) (bool, error)
}
