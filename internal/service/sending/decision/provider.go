package decision

import (
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
)

// AttemptOutcome is what follows an attempt.
type AttemptOutcome string

const (
	// OutcomeSent ends the email: the provider took it.
	OutcomeSent AttemptOutcome = "sent"
	// OutcomeFailed ends the email: no provider would take it.
	OutcomeFailed AttemptOutcome = "failed"
	// OutcomeNextProvider tries the next provider of the chain, or waits after the last one.
	OutcomeNextProvider AttemptOutcome = "next_provider"
	// OutcomeSameProvider tries again at the same provider only.
	OutcomeSameProvider AttemptOutcome = "same_provider"
	// OutcomeDeferred waits, and does not count the attempt.
	OutcomeDeferred AttemptOutcome = "deferred"
)

// AfterAttempt returns what follows an attempt that stopped at phase, target being what a
// refusal is about. An email that may have been taken is only ever tried again at the same
// provider: some recognize an email they already took, and another provider never does. A phase it
// does not know is treated the same way, and so is a refusal without a cause we can tell: another
// provider would refuse it too if the email is at fault.
func AfterAttempt(phase domain.AttemptPhase, target domain.RefusalTarget) AttemptOutcome {
	switch phase {
	case domain.AttemptPhaseAccepted:
		return OutcomeSent
	case domain.AttemptPhaseRefused:
		switch target {
		case domain.RefusalTargetRecipient, domain.RefusalTargetContent:
			return OutcomeFailed
		case domain.RefusalTargetProvider, domain.RefusalTargetAccount:
			return OutcomeNextProvider
		case domain.RefusalTargetRate, domain.RefusalTargetDailyQuota:
			return OutcomeDeferred
		}
	}
	return OutcomeSameProvider
}

// CountsForBreaker reports whether an attempt counts as a failure of the integration. A probe
// that never got its answer does not: the probe runs again. A phase it does not know does not
// count, nor does a refusal whose target it does not know.
func CountsForBreaker(phase domain.AttemptPhase, target domain.RefusalTarget, probe bool) bool {
	switch phase {
	case domain.AttemptPhaseNoAnswer, domain.AttemptPhaseUnknown:
		return !probe
	case domain.AttemptPhaseRefused:
		return target == domain.RefusalTargetProvider || target == domain.RefusalTargetAccount
	}
	return false
}

// AttemptCost returns how many attempts an outcome uses up: none when the email was deferred.
func AttemptCost(outcome AttemptOutcome) int {
	if outcome == OutcomeDeferred {
		return 0
	}
	return 1
}

// rateFloorMilliPerSec is the rate a throttled integration never goes below, 0.1 email per
// second, unless its configured rate is lower.
const rateFloorMilliPerSec = 100

// ValidRate reports whether a configured rate, in thousandths of an email per second, sends
// anything at all.
func ValidRate(milliPerSec int64) bool {
	return milliPerSec >= 1
}

// ReducedRate returns the rate to use after a provider asked to slow down: half the active
// one, never below the floor nor above the configured rate. An active rate above the
// configured one, which an edit of the integration can leave behind, counts as the configured.
func ReducedRate(active, configured int64) int64 {
	if configured < rateFloorMilliPerSec {
		return configured
	}
	return max(min(active, configured)/2, rateFloorMilliPerSec)
}

// maxChainLinks is the number of integrations a chain can hold, the primary one included.
const maxChainLinks = 4

// ValidChain reports whether a chain has a primary integration and an accepted length.
func ValidChain(links int, hasPrimary bool) bool {
	return hasPrimary && links >= 1 && links <= maxChainLinks
}

// CapUsage is what an integration sent, next to its caps. A cap of 0 is no cap.
type CapUsage struct {
	Sent24h   int64
	Cap24h    int64
	SentMonth int64
	CapMonth  int64
}

// CapReached returns the cap that stops an integration, the monthly one first because it lasts
// longer, or an empty reason.
func CapReached(usage CapUsage) domain.DeferReason {
	switch {
	case usage.CapMonth > 0 && usage.SentMonth >= usage.CapMonth:
		return domain.DeferReasonCapMonth
	case usage.Cap24h > 0 && usage.Sent24h >= usage.Cap24h:
		return domain.DeferReasonCap24h
	}
	return ""
}

// IsSMTPHardBounce reports whether an SMTP refusal says that the address does not exist. Only
// an answer to the recipient command (RCPT TO) says so: 5.1.1, or 5.4.1 when the text says that
// the address is unknown. Every other code can be about the sender, the domain or the content.
func IsSMTPHardBounce(atRecipient bool, enhancedCode string, saysAddressUnknown bool) bool {
	if !atRecipient {
		return false
	}
	switch enhancedCode {
	case "5.1.1":
		return true
	case "5.4.1":
		return saysAddressUnknown
	}
	return false
}

// AnnouncesHardBounce reports whether a bounce is announced as a hard one: the provider said
// so, or the address has reached the soft bounce threshold.
func AnnouncesHardBounce(providerSaysHard, softThresholdReached bool) bool {
	return providerSaysHard || softThresholdReached
}

// SourceRemovedAction is what happens to an email whose sender or template no longer exists.
type SourceRemovedAction string

const (
	// SourceRemovedPausesBroadcast pauses the broadcast, which can be edited and resumed.
	SourceRemovedPausesBroadcast SourceRemovedAction = "pause_broadcast"
	// SourceRemovedFailsEmail fails the email alone.
	SourceRemovedFailsEmail SourceRemovedAction = "fail_email"
)

// AfterSourceRemoved returns what to do with an email whose sender or template was deleted.
func AfterSourceRemoved(source domain.SendSource) SourceRemovedAction {
	if source == domain.SendSourceBroadcast {
		return SourceRemovedPausesBroadcast
	}
	return SourceRemovedFailsEmail
}

// ValidFallback reports whether an integration can back up another: it knows every sender of
// the primary one. A count that cannot be right is refused.
func ValidFallback(primarySenders, knownByFallback int) bool {
	return primarySenders >= 0 && knownByFallback == primarySenders
}

const (
	transactionalChainAlertAfter = 2 * time.Minute
	marketingChainAlertAfter     = 15 * time.Minute
)

// ShouldAlertChainDown reports whether a chain has had no usable integration for long enough
// to tell the user.
func ShouldAlertChainDown(role domain.SendRole, downFor time.Duration) bool {
	if role == domain.SendRoleTransactional {
		return downFor >= transactionalChainAlertAfter
	}
	return downFor >= marketingChainAlertAfter
}
