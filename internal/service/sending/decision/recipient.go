package decision

import (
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

// Unsubscribed reports whether a contact refused a list, from its status there and from the one kept for its
// address. Any other status leaves the list open, even one that says the contact bounced or complained: what
// stops an address is not kept on its lists.
func Unsubscribed(contact, kept domain.ContactListStatus) bool {
	return contact == domain.ContactListStatusUnsubscribed || kept == domain.ContactListStatusUnsubscribed
}

// softBounceThreshold is the number of different emails that must soft bounce in a row, with
// no delivery in between, before an address is blocked.
const softBounceThreshold = 5

// BlocksForSoftBounces reports whether an address has soft bounced enough to be blocked.
func BlocksForSoftBounces(emails int) bool {
	return emails >= softBounceThreshold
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
