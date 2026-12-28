package decision

import (
	"net/http"

	"github.com/Notifuse/notifuse/internal/domain"
)

// Category is what an email is, for the rules that protect its recipient.
type Category string

const (
	// CategoryTransactional is an email the recipient caused, such as a receipt.
	CategoryTransactional Category = "transactional"
	// CategoryNonCommercialBroadcast is a broadcast that sells nothing, such as a legal notice.
	CategoryNonCommercialBroadcast Category = "non_commercial_broadcast"
	// CategoryCommercial is a commercial broadcast or an automation.
	CategoryCommercial Category = "commercial"
)

// RecipientState is what is known of a recipient just before an email is sent to them.
type RecipientState struct {
	HardBounced         bool
	Complained          bool
	SoftBounceBlocked   bool
	Unsubscribed        bool
	OutsideAudience     bool
	OverridesHardBounce bool
}

// RecipientBlock is why a recipient cannot receive an email.
type RecipientBlock string

const (
	RecipientAllowed           RecipientBlock = ""
	RecipientHardBounced       RecipientBlock = "hard_bounce"
	RecipientComplained        RecipientBlock = "complaint"
	RecipientSoftBounceBlocked RecipientBlock = "soft_bounce_block"
	RecipientUnsubscribed      RecipientBlock = "unsubscribed"
	RecipientOutsideAudience   RecipientBlock = "outside_audience"
)

// Authorize returns RecipientAllowed, or the first reason not to send, in the order of the
// fields of RecipientState. Only a transactional email can override a hard bounce. A category
// it does not know is commercial, the strictest one.
func Authorize(category Category, recipient RecipientState) RecipientBlock {
	transactional := category == CategoryTransactional
	commercial := !transactional && category != CategoryNonCommercialBroadcast
	overridden := transactional && recipient.OverridesHardBounce

	switch {
	case recipient.HardBounced && !overridden:
		return RecipientHardBounced
	case commercial && recipient.Complained:
		return RecipientComplained
	case commercial && recipient.SoftBounceBlocked:
		return RecipientSoftBounceBlocked
	case commercial && recipient.Unsubscribed:
		return RecipientUnsubscribed
	case !transactional && recipient.OutsideAudience:
		return RecipientOutsideAudience
	}
	return RecipientAllowed
}

// SkipWithoutRecipient reports whether an email has nobody left to go to: neither its
// recipient nor any of its copies may receive it.
func SkipWithoutRecipient(recipientAllowed bool, allowedCopies int) bool {
	return !recipientAllowed && allowedCopies <= 0
}

// listStatusRank orders the statuses of a list from the least to the most severe, and returns
// -1 for a status it does not know.
func listStatusRank(status domain.ContactListStatus) int {
	switch status {
	case domain.ContactListStatusActive, domain.ContactListStatusPending:
		return 0
	case domain.ContactListStatusUnsubscribed:
		return 1
	case domain.ContactListStatusBounced:
		return 2
	case domain.ContactListStatusComplained:
		return 3
	}
	return -1
}

// StrongerListStatus returns the more severe of the status of a contact and the one kept for
// its address. The contact keeps its own when both are as severe, or when neither is known.
func StrongerListStatus(contact, kept domain.ContactListStatus) domain.ContactListStatus {
	if listStatusRank(contact) < listStatusRank(kept) {
		return kept
	}
	return contact
}

// softBounceThreshold is the number of different emails that must soft bounce in a row, with
// no delivery in between, before an address is blocked.
const softBounceThreshold = 5

// BlocksForSoftBounces reports whether an address has soft bounced enough to be blocked.
func BlocksForSoftBounces(emails int) bool {
	return emails >= softBounceThreshold
}

// Feedback is what a recipient, or their mail server, sent back.
type Feedback string

const (
	FeedbackHardBounce  Feedback = "hard_bounce"
	FeedbackComplaint   Feedback = "complaint"
	FeedbackUnsubscribe Feedback = "unsubscribe"
)

// Scope is which later emails a feedback stops.
type Scope string

const (
	ScopeNothing    Scope = "nothing"
	ScopeList       Scope = "list"
	ScopeAllLists   Scope = "all_lists"
	ScopeMarketing  Scope = "marketing"
	ScopeEverything Scope = "everything"
)

// FeedbackScope returns which later emails a feedback stops, hasList telling whether the email
// it is about was sent to a list. A feedback it does not know stops nothing.
func FeedbackScope(feedback Feedback, hasList bool) Scope {
	switch feedback {
	case FeedbackHardBounce:
		return ScopeEverything
	case FeedbackComplaint:
		return ScopeMarketing
	case FeedbackUnsubscribe:
		if hasList {
			return ScopeList
		}
		return ScopeAllLists
	}
	return ScopeNothing
}

// UnsubscribesOnMethod reports whether an HTTP request to the one-click link unsubscribes.
// Only a POST does: mail scanners follow links with GET and HEAD.
func UnsubscribesOnMethod(method string) bool {
	return method == http.MethodPost
}

// HasOneClickHeader reports whether an email carries the one-click unsubscribe header. A
// category it does not know carries it.
func HasOneClickHeader(category Category) bool {
	return category != CategoryTransactional && category != CategoryNonCommercialBroadcast
}

// ProviderEventCheck is what is known of an event received from a provider.
type ProviderEventCheck struct {
	// ProviderSigns tells whether this provider signs its events at all.
	ProviderSigns bool
	// HasSecret tells whether the integration holds the secret that checks them.
	HasSecret bool
	// ValidSignature tells whether the signature was checked and is right.
	ValidSignature bool
	// PredatesSigning tells whether the integration was created before secrets were kept.
	PredatesSigning bool
}

// AcceptsProviderEvent reports whether an event received from a provider is applied.
func AcceptsProviderEvent(check ProviderEventCheck) bool {
	switch {
	case !check.ProviderSigns:
		return true
	case check.HasSecret:
		return check.ValidSignature
	}
	return check.PredatesSigning
}

// AcceptsAuthHook reports whether a call to an authentication hook is accepted. Without a
// secret it never is: the call decides what is sent, and to whom.
func AcceptsAuthHook(hasSecret, validSignature bool) bool {
	return hasSecret && validSignature
}
