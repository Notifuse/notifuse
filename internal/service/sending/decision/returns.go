package decision

import (
	"strings"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
)

// deliveryRank orders what a provider can report of an email, and returns -1 for a state it does
// not know. A delivery comes after a soft bounce: an email put off and then delivered is delivered.
func deliveryRank(state domain.DeliveryState) int {
	switch state {
	case "", domain.DeliveryStateNone:
		return 0
	case domain.DeliveryStateSoftBounced:
		return 1
	case domain.DeliveryStateDelivered:
		return 2
	case domain.DeliveryStateHardBounced:
		return 3
	case domain.DeliveryStateComplained:
		return 4
	}
	return -1
}

// NextDeliveryState returns the state of an email once its provider reported another one: the
// furthest of the two, whatever the order they came in.
func NextDeliveryState(current, reported domain.DeliveryState) domain.DeliveryState {
	if deliveryRank(reported) > deliveryRank(current) {
		return reported
	}
	return current
}

// CountsSoftBounce reports whether a soft bounce of an email counts: not once a provider said that
// the email went further.
func CountsSoftBounce(current domain.DeliveryState) bool {
	rank := deliveryRank(current)
	return rank == 0 || rank == deliveryRank(domain.DeliveryStateSoftBounced)
}

// ReportedDeliveryState returns the state an event reports, or "" when it reports none.
func ReportedDeliveryState(kind domain.SendReturnKind) domain.DeliveryState {
	switch kind {
	case domain.SendReturnKindDelivered:
		return domain.DeliveryStateDelivered
	case domain.SendReturnKindSoftBounce:
		return domain.DeliveryStateSoftBounced
	case domain.SendReturnKindHardBounce:
		return domain.DeliveryStateHardBounced
	case domain.SendReturnKindComplaint:
		return domain.DeliveryStateComplained
	}
	return ""
}

// PreviousEngineDeliveryState returns the state of an email of the previous engine, which only
// kept when each thing happened.
func PreviousEngineDeliveryState(delivered, bounced, complained bool) domain.DeliveryState {
	switch {
	case complained:
		return domain.DeliveryStateComplained
	case bounced:
		return domain.DeliveryStateHardBounced
	case delivered:
		return domain.DeliveryStateDelivered
	}
	return domain.DeliveryStateNone
}

// AcceptanceClue is what is known of a return, to tell whether its email left.
type AcceptanceClue struct {
	Kind domain.SendReturnKind
	// Signed tells that a click or an unsubscribe carries a signature made for this email and its
	// recipient.
	Signed bool
	// Tracked tells that the email was prepared with the pixel, for an open, or with the links,
	// for a click. It is only known just before the provider is called.
	Tracked bool
}

// ProvesAcceptance reports whether a return proves that a provider took the email. Anyone who
// knows the identifier of an email can forge an open or an unsigned click, so these prove nothing
// of an email that was never prepared. A kind it does not know proves nothing.
func ProvesAcceptance(clue AcceptanceClue) bool {
	switch clue.Kind {
	case domain.SendReturnKindDelivered, domain.SendReturnKindSoftBounce, domain.SendReturnKindHardBounce,
		domain.SendReturnKindOtherBounce, domain.SendReturnKindComplaint, domain.SendReturnKindReply, domain.SendReturnKindAutoReply:
		return true
	case domain.SendReturnKindUnsubscribe:
		return clue.Signed
	case domain.SendReturnKindOpen:
		return clue.Tracked
	case domain.SendReturnKindClick:
		return clue.Signed || clue.Tracked
	}
	return false
}

// maxEventLead is how far ahead of our clock the date of an event can be and still be believed.
const maxEventLead = 5 * time.Minute

// EventTime returns when to consider that an event happened, now being the time of the database.
// It is never later than now. believed is false for an event without a date, or too far ahead: such
// an event can block an address, and lifts nothing.
func EventTime(reported, now time.Time) (at time.Time, believed bool) {
	switch {
	case reported.IsZero() || reported.Unix() <= 0 || reported.After(now.Add(maxEventLead)):
		return now, false
	case reported.After(now):
		return now, true
	}
	return reported, true
}

// Suppresses reports whether a refusal of an address counts, liftedAt being when the same cause
// was last lifted, or nil. At the same instant the lift wins.
func Suppresses(refusedAt time.Time, liftedAt *time.Time) bool {
	return liftedAt == nil || refusedAt.After(*liftedAt)
}

// Unsubscribes reports whether a refusal of a list counts, resubscribedAt being when the contact
// last chose to subscribe again, or nil. At the same instant the refusal wins.
func Unsubscribes(refusedAt time.Time, resubscribedAt *time.Time) bool {
	return resubscribedAt == nil || !resubscribedAt.After(refusedAt)
}

// RoleOfEmail returns the role of an email from what its history says. An email of the previous
// engine has no source: only the transactional ones name a notification.
func RoleOfEmail(source domain.SendSource, hasNotification bool) domain.SendRole {
	switch source {
	case domain.SendSourceBroadcast, domain.SendSourceAutomation:
		return domain.SendRoleMarketing
	case "":
		if !hasNotification {
			return domain.SendRoleMarketing
		}
	}
	return domain.SendRoleTransactional
}

// DeliveryLiftsSoftBlock reports whether the delivery of an email lifts a block set by soft
// bounces: only the delivery of a transactional email does, and only when it came no earlier.
func DeliveryLiftsSoftBlock(role domain.SendRole, deliveredAt, blockedAt time.Time) bool {
	return role == domain.SendRoleTransactional && !deliveredAt.Before(blockedAt)
}

// RecountLiftsSoftBlock reports whether a delivery lifts a block set by soft bounces once too few of them are
// left. The upgrade knows some of the bounces behind the blocks it made, not always all: for those, only a
// delivery that came no earlier than the block tells anything.
func RecountLiftsSoftBlock(origin domain.SuppressionOrigin, deliveredAt, blockedAt time.Time, left int) bool {
	return !BlocksForSoftBounces(left) && (origin != domain.SuppressionOriginMigration || !deliveredAt.Before(blockedAt))
}

// ClassifyBounce returns what a bounce reported by a provider says of the address. What the
// provider itself blames on the email, on its sender or on its own list of refusals says nothing
// of the address. domain.ClassifyBounce judges the rest.
func ClassifyBounce(bounce domain.BounceInput) domain.SendReturnKind {
	if blamesTheEmail(bounce) {
		return domain.SendReturnKindOtherBounce
	}
	switch domain.ClassifyBounce(bounce) {
	case domain.BounceClassificationHard:
		return domain.SendReturnKindHardBounce
	case domain.BounceClassificationSoftCount:
		return domain.SendReturnKindSoftBounce
	}
	return domain.SendReturnKindOtherBounce
}

func blamesTheEmail(bounce domain.BounceInput) bool {
	kind, category, reason := foldReason(bounce.Type), foldReason(bounce.Subtype), foldReason(bounce.Diagnostic)
	switch bounce.Provider {
	case domain.EmailProviderKindSendGrid:
		switch category {
		case "content", "reputation", "frequency/volume":
			return true
		}
		if kind == "dropped" {
			switch reason {
			case "unsubscribed address", "group unsubscribe", "spam reporting address", "invalid smtpapi header",
				"invalid template", "template render failure", "domain is not allowed", "expired":
				return true
			}
		}
	case domain.EmailProviderKindMailgun:
		return reason == "suppress-unsubscribe" || reason == "suppress-complaint"
	}
	return false
}

func foldReason(text string) string { return strings.ToLower(strings.TrimSpace(text)) }

// PassingFailure reports whether a failed write can succeed later, sqlState being the code
// PostgreSQL gave, or "" when it gave none: the connection was lost, or time ran out, and what was
// written is not known.
func PassingFailure(sqlState string) bool {
	if len(sqlState) < 2 {
		return true
	}
	switch sqlState[:2] {
	case "08", // connection
		"40", // serialization, deadlock
		"53", // resources
		"55", // lock not available
		"57", // query cancelled, server stopping
		"58": // system error
		return true
	}
	return false
}
