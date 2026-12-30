package decision

import (
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
)

const (
	// LeaseDuration is how long a claimed email belongs to the attempt that claimed it.
	LeaseDuration = domain.SendLeaseDuration
	// AttemptBudget is the longest an attempt can take, from the claim to its last write.
	AttemptBudget = 70 * time.Second
	// TransmitMargin is the time that must be left, on the lease and on the deadline of the
	// email, to call the provider and write the outcome.
	TransmitMargin = 35 * time.Second
	// ShutdownBudget is the longest a stopping server waits for its work in progress.
	ShutdownBudget = 40 * time.Second
	// ShutdownGrace is what the platform must leave a server before it kills it.
	ShutdownGrace = 60 * time.Second

	// MinValidity and MaxValidity bound how long an email can be configured to stay valid.
	MinValidity = 2 * time.Minute
	MaxValidity = 6 * 24 * time.Hour
)

const (
	defaultTransactionalValidity = 24 * time.Hour
	defaultAuthHookValidity      = 15 * time.Minute
	doubleOptinValidity          = 24 * time.Hour
)

// ValidValidity reports whether a configured validity is accepted.
func ValidValidity(validity time.Duration) bool {
	return validity >= MinValidity && validity <= MaxValidity
}

// Lifetime returns how long an email can wait before it expires. Only a transactional email,
// from the API or the SMTP relay, and an authentication email can be configured; a configured
// value that is not accepted counts as none. A source it does not know is transactional.
func Lifetime(source domain.SendSource, configured time.Duration) time.Duration {
	switch source {
	case domain.SendSourceBroadcast, domain.SendSourceAutomation:
		return MaxValidity
	case domain.SendSourceDoubleOptin:
		return doubleOptinValidity
	}
	if ValidValidity(configured) {
		return configured
	}
	if source == domain.SendSourceAuthHook {
		return defaultAuthHookValidity
	}
	return defaultTransactionalValidity
}

// CanTransmit reports whether enough time is left, on the lease and on the deadline of the
// email, to call the provider. The three times come from the same clock, unrounded.
func CanTransmit(now, deadline, leaseEnd time.Time) bool {
	end := now.Add(TransmitMargin)
	return !end.After(deadline) && !end.After(leaseEnd)
}

// MaxAttempts returns how many attempts an email gets: fewer for an authentication email,
// which someone is waiting for.
func MaxAttempts(source domain.SendSource) int {
	if source == domain.SendSourceAuthHook {
		return 5
	}
	return 8
}

// Backoff returns the delay after attempts counted attempts, the one that just ended included:
// the base after the first, then twice as long each time, up to a bound.
func Backoff(source domain.SendSource, attempts int) time.Duration {
	delay, bound := 30*time.Second, time.Hour
	if source == domain.SendSourceAuthHook {
		delay, bound = 10*time.Second, 2*time.Minute
	}
	for i := 1; i < attempts && delay < bound; i++ {
		delay *= 2
	}
	return min(delay, bound)
}

// RetryDelay returns how long to wait before the next attempt: what the provider asked for, or
// the delay Backoff returned plus a random part, so that emails that failed together do not come back
// together. The random part is held between 0 and half the backoff.
func RetryDelay(requested, backoff, jitter time.Duration) time.Duration {
	if requested > 0 {
		return requested
	}
	backoff = max(backoff, 0)
	return backoff + min(max(jitter, 0), backoff/2)
}

// effectAbandonedAfter is how long a side effect, such as an outgoing webhook, is retried.
const effectAbandonedAfter = 3 * 24 * time.Hour

// EffectAbandoned reports whether a side effect is too old to be tried again. The exit of a journey
// after a reply is never given up: the emails that it holds back would leave.
func EffectAbandoned(kind domain.SendEffectKind, age time.Duration) bool {
	return kind != domain.SendEffectKindAutomationExitOnReply && age >= effectAbandonedAfter
}

const (
	minCompaniesReadTimeout = 100 * time.Millisecond
	maxCompaniesReadTimeout = 2 * time.Second
)

// CompaniesReadTimeout returns how long to spend reading the companies of a contact: a quarter
// of the time left. It returns 0 when that is too short to be worth it, and the email is then
// sent without them.
func CompaniesReadTimeout(remaining time.Duration) time.Duration {
	quarter := remaining / 4
	if quarter < minCompaniesReadTimeout {
		return 0
	}
	return min(quarter, maxCompaniesReadTimeout)
}
