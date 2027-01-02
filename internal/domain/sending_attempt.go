package domain

import (
	"errors"
	"time"
)

var (
	// ErrSendLeaseLost is an attempt that no longer holds its email: another one took it over,
	// or it is concluded. Nothing was written.
	ErrSendLeaseLost = errors.New("the email is held by another attempt")
	// ErrSendAlreadyAccepted is an attempt on an email a provider is known to have taken. What
	// was left of the request is deleted.
	ErrSendAlreadyAccepted = errors.New("a provider already took the email")
)

// SendLeaseDuration is how long a claimed email or effect belongs to the worker that claimed it.
const SendLeaseDuration = 90 * time.Second

// ErrIntegrationBusy is an integration whose state another server held for too long. Nothing
// was written.
var ErrIntegrationBusy = errors.New("the state of the integration is held by another server")

// SendClaimQuery chooses the requests a worker takes for one integration. Those that name the
// integration are always among them.
type SendClaimQuery struct {
	IntegrationID string
	Limit         int
	// CountedLimit is how many of them may count towards a cap: all those that no automation
	// forces to this integration.
	CountedLimit int
	// Chains tells, for each role the integration is in the chain of, which other requests come
	// to it.
	Chains map[SendRole]SendChainClaim
	// Probe takes one request only, one that can wait.
	Probe bool
}

// SendChainClaim is the place of an integration in the chain of a role.
type SendChainClaim struct {
	Length int
	Place  int
	// Starts are the places from which a request looking for an integration comes to this one.
	Starts []int
}

// SendClaimable is how many requests of each role are due, up to the limit of the query, with
// the state of their integration under lock.
type SendClaimable struct {
	State         IntegrationState
	Transactional int
	Marketing     int
}

// SendClaimVerdict is how many of them are taken, and the state the integration goes to.
type SendClaimVerdict struct {
	State         IntegrationState
	Transactional int
	Marketing     int
	// Probe gives the right to probe to the request that is taken.
	Probe bool
}

// SendClaim is an attempt on a request: it holds the request until its lease ends.
type SendClaim struct {
	Request SendRequest
	// IntegrationID is the integration the request was taken for, or "" when the one it
	// requires does not exist any more, or when its role has none.
	IntegrationID string
	// Provider is the kind of that integration.
	Provider EmailProviderKind
	// Probe tells that the request tests an integration whose circuit breaker is open: its
	// claim token is the right to do so.
	Probe bool
}

// SendAttemptInputs is what an attempt reads before it builds the email.
type SendAttemptInputs struct {
	Sealed SealedSendInputs
	// Contact is nil when it was deleted.
	Contact *Contact
}

// SendAddressState is why an address may no longer receive emails.
type SendAddressState struct {
	HardBounced       bool
	Complained        bool
	SoftBounceBlocked bool
}

// SendFinalCheck is what is read under lock just before an email is given to its provider.
type SendFinalCheck struct {
	Now            time.Time
	ExpiresAt      time.Time
	LeaseUntil     time.Time
	ContactGone    bool
	AddressChanged bool
	// Addresses holds the state of the recipient and of the copies that have one, by address as
	// it was given.
	Addresses map[string]SendAddressState
	// ListStatus is the status of the contact on the list of the email, and KeptListStatus the
	// one kept for its address. Both are "" when there is none. Only an unsubscribe counts.
	ListStatus     ContactListStatus
	KeptListStatus ContactListStatus
	// JourneyStatus is the status of the journey of the email, or "" when it does not exist.
	JourneyStatus ContactAutomationStatus
	// ReplyPending tells that the contact replied, and that the reply will end the journey.
	ReplyPending bool
	// BroadcastStatus is the status of the broadcast of the email, or "" when it was deleted, and
	// BroadcastResumeSeq how many times it was resumed.
	BroadcastStatus    BroadcastStatus
	BroadcastResumeSeq int
	// OutsideAudience is why the contact is no longer one that the list of the broadcast reaches, or "".
	OutsideAudience NotSentCause
	// Integration is the state of the integration the email leaves by. It is not locked.
	Integration IntegrationState
}

// SendVerdict is what a SendFinalCheck leads to: Trace when the email leaves, or Conclusion.
type SendVerdict struct {
	Trace      *SendTrace
	Conclusion *SendConclusion
}

// SendTrace is what the history keeps of an email that is about to leave.
type SendTrace struct {
	SMTPMessageID string
	// TemplateID is the template of the email, or "" for the one the history has.
	TemplateID      string
	TemplateVersion int64
	MessageData     MessageData
	// SecretKey is the key of the workspace, which encrypts MessageData.
	SecretKey      string
	ChannelOptions *ChannelOptions
	OpensTracked   *bool
	ClicksTracked  *bool
}

// SendConclusion is what an attempt writes when it ends.
type SendConclusion struct {
	// Status is what became of the email, or "" when it waits for another attempt.
	Status MessageStatus
	Cause  NotSentCause
	// Detail is the text of the provider.
	Detail string
	// EraseContent empties what the history holds about the recipient.
	EraseContent bool
	// IntegrationID is the integration that was called, or "" when none was.
	IntegrationID string
	// Ambiguous tells that the email may have been taken by IntegrationID: every other attempt
	// goes there.
	Ambiguous bool
	// SMTPMessageID and ProviderMessageID are what the provider answered, when it did.
	SMTPMessageID     string
	ProviderMessageID string
	// RefusedAddress is the recipient, or the copy, that the server said does not exist. It is
	// blocked whatever became of the email.
	RefusedAddress string

	RetryIn     time.Duration
	DeferReason DeferReason
	// FreeAttempt gives the attempt back.
	FreeAttempt bool
	// ChainPlace is where in the chain the next attempt starts, or nil to leave it there.
	ChainPlace *int

	// FromContent tells that the content of the email is at fault. When its broadcast was stopped or
	// resumed since the claim, the email goes back to the queue at no cost instead: the content can have
	// been corrected.
	FromContent bool
	// PauseBroadcast pauses the broadcast of the email, for this cause, unless it was stopped or resumed
	// since the claim.
	PauseBroadcast BroadcastPauseCause
}

// SendSweepState is what is read under lock of a request that a sweep looks at.
type SendSweepState struct {
	Now  time.Time
	Role SendRole
	// MessageStatus is "" when the history has no row, or one without a status.
	MessageStatus MessageStatus
	Status        SendRequestStatus
	LeaseUntil    time.Time
	ExpiresAt     time.Time
	Attempts      int
	MaxAttempts   int
	// Stopped tells that the broadcast of the email does not send now.
	Stopped bool
}

// SendSweepVerdict is what a SendSweepState leads to. An empty one leaves the request.
type SendSweepVerdict struct {
	// Delete removes a request whose email is already concluded.
	Delete     bool
	Conclusion *SendConclusion
}

// SendEffect is a side effect of sending, taken by a worker (table outbox).
type SendEffect struct {
	ID         string
	Kind       SendEffectKind
	ClaimToken string
	ContactID  string
	// Attempts counts the attempts started, the one under way included.
	Attempts int
	// Age is how long ago the effect was asked for.
	Age time.Duration
}

// SendWorkspaceWork is a workspace the workers have to look at.
type SendWorkspaceWork struct {
	WorkspaceID string
	// HintSeq changes each time work is announced. It is -1 when the workspace has no row.
	HintSeq int64
	ReadAt  time.Time
}

// SendWorkspaceActivity is a workspace and whether it has work due.
type SendWorkspaceActivity struct {
	WorkspaceID string
	Busy        bool
}

// SendGauges is what waits in a workspace.
type SendGauges struct {
	// Requests counts the emails by role and status, and leaves out those that have none.
	Requests map[SendRole]map[SendRequestStatus]int64
	// OldestDue is for how long the first email that could leave has been waiting.
	OldestDue map[SendRole]time.Duration
	// Effects counts the side effects to carry out, and OldestEffect is the age of the first.
	Effects      int64
	OldestEffect time.Duration
}

// SendDueQuery tells which requests an integration can take now. The others wait for it, and only
// their deadline counts.
type SendDueQuery struct {
	// Known are the integrations that exist. A request that requires another one is given up.
	Known []string
	// Ready are those that take the requests that name them, and ReadyForForced those that only
	// take the ones an automation forces, once at their cap.
	Ready          []string
	ReadyForForced []string
	// Chains gives the places from which a request finds an integration, for each role. A role
	// that is not in it has no chain.
	Chains map[SendRole]SendChainClaim
}

// SendNextDue is when a workspace has work again, for each kind of it. nil is never.
type SendNextDue struct {
	Transactional *time.Time
	General       *time.Time
	// Within is how long before an integration that waits can send again, or 0 when none does.
	Within time.Duration
}
