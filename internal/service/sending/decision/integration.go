package decision

import (
	"math"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
)

const (
	// breakerFailures is how many failures in a row stop an integration, and breakerPause how
	// long before one email tests it.
	breakerFailures = 5
	breakerPause    = time.Minute

	// rateRestoredAfter is how long after the last refusal an integration goes back to its
	// configured rate, and rateReducedEvery how often its rate can be reduced: the emails in
	// flight are refused together.
	rateRestoredAfter = 5 * time.Minute
	rateReducedEvery  = time.Second

	// defaultQuotaPause is how long a used up quota stops an integration when the provider does
	// not say, and maxQuotaPause the longest it can: a date read wrong must not stop it for weeks.
	defaultQuotaPause = time.Hour
	maxQuotaPause     = 24 * time.Hour
)

// Availability is whether an integration takes emails.
type Availability string

const (
	// AvailabilityReady is an integration that takes emails.
	AvailabilityReady Availability = "ready"
	// AvailabilityProbe is a stopped integration that one email may test.
	AvailabilityProbe Availability = "probe"
	// AvailabilityStopped is an integration that takes none.
	AvailabilityStopped Availability = "stopped"
)

// IntegrationAvailability returns whether an integration takes emails, and how long it stays
// stopped. A state it does not know is stopped.
func IntegrationAvailability(state domain.IntegrationState) (Availability, time.Duration) {
	stoppedUntil := func(until time.Time) (Availability, time.Duration) {
		if wait := until.Sub(state.Now); wait > 0 {
			return AvailabilityStopped, wait
		}
		return AvailabilityProbe, 0
	}
	if wait := state.QuotaUntil.Sub(state.Now); wait > 0 {
		return AvailabilityStopped, wait
	}
	switch state.Breaker {
	case "", domain.CircuitBreakerStateClosed:
		return AvailabilityReady, 0
	case domain.CircuitBreakerStateOpen:
		return stoppedUntil(state.OpenUntil)
	case domain.CircuitBreakerStateProbing:
		return stoppedUntil(state.ProbeUntil)
	}
	return AvailabilityStopped, breakerPause
}

// LetsLeave returns why an email may no longer leave by the integration it was claimed for, or
// an empty reason. probeToken is its right to test the integration, if it has one.
func LetsLeave(state domain.IntegrationState, probeToken string) domain.DeferReason {
	if state.QuotaUntil.After(state.Now) {
		return domain.DeferReasonDailyQuota
	}
	if probeToken != "" && isProbe(state, probeToken) {
		return ""
	}
	if availability, _ := IntegrationAvailability(state); availability != AvailabilityReady {
		return domain.DeferReasonCircuitOpen
	}
	return ""
}

func isProbe(state domain.IntegrationState, token string) bool {
	return token != "" && state.Breaker == domain.CircuitBreakerStateProbing && state.ProbeToken == token
}

// refilled returns a state with its rate and its bucket as they are now. The bucket holds one
// second of sending, and always one email.
func refilled(state domain.IntegrationState, configured int64) domain.IntegrationState {
	if state.RateReducedAt.IsZero() || state.Now.Sub(state.RateReducedAt) >= rateRestoredAfter {
		state.RateMilli, state.RateReducedAt = configured, time.Time{}
	} else {
		state.RateMilli = min(max(state.RateMilli, 1), configured)
	}
	capacity := max(state.RateMilli, 1000)
	tokens := capacity
	if !state.TokensAt.IsZero() {
		gained := float64(state.RateMilli) * max(state.Now.Sub(state.TokensAt), 0).Seconds()
		tokens = min(state.TokensMilli+int64(min(gained, float64(capacity))), capacity)
	}
	state.TokensMilli, state.TokensAt = tokens, state.Now
	return state
}

// TakeTokens returns the state once emails were granted: up to wanted, and up to half a second
// of sending at a time so that the servers share the rate. configured is the rate of the
// settings. When fewer than wanted are granted, wait is when to ask for the others: when the next
// one is gained, or after the time of one email when the bucket still holds some. A state that
// granted nothing must not be written: at a low rate, the rounding would eat what it gained.
func TakeTokens(state domain.IntegrationState, configured int64, wanted int) (next domain.IntegrationState, granted int, wait time.Duration) {
	configured = max(configured, 1)
	next = refilled(state, configured)
	granted = int(min(int64(max(wanted, 0)), max(next.RateMilli/2000, 1), next.TokensMilli/1000))
	next.TokensMilli -= int64(granted) * 1000
	if granted < wanted {
		missing := 1000 - next.TokensMilli
		if missing <= 0 {
			missing = 1000
		}
		wait = time.Duration(math.Ceil(float64(missing) / float64(next.RateMilli) * float64(time.Second)))
	}
	return next, granted, wait
}

// StartProbe gives an email the right to test an integration. The token is written by the
// claim, which knows it.
func StartProbe(state domain.IntegrationState) domain.IntegrationState {
	state.Breaker, state.ProbeToken, state.ProbeUntil = domain.CircuitBreakerStateProbing, "", state.Now.Add(domain.SendLeaseDuration)
	return state
}

// ProviderAnswer is what an attempt learned about an integration.
type ProviderAnswer struct {
	Phase      domain.AttemptPhase
	Target     domain.RefusalTarget
	RetryAfter time.Duration
	// ProbeToken is the right the email had to test the integration, or "".
	ProbeToken string
	// ConfiguredRate is the rate of the settings, in thousandths of an email per second.
	ConfiguredRate int64
}

// AfterAnswer returns the state of an integration after an answer, and whether it changed. An
// email that left before its integration was stopped neither starts it again nor stops it for
// longer.
func AfterAnswer(state domain.IntegrationState, answer ProviderAnswer) (domain.IntegrationState, bool) {
	probe := isProbe(state, answer.ProbeToken)
	closed := state.Breaker == "" || state.Breaker == domain.CircuitBreakerStateClosed
	switch {
	case answer.Phase == domain.AttemptPhaseAccepted:
		if !probe && (!closed || state.Failures == 0) {
			return state, false
		}
		state.Breaker, state.Failures = domain.CircuitBreakerStateClosed, 0
		state.OpenUntil, state.ProbeToken, state.ProbeUntil = time.Time{}, "", time.Time{}
		return state, true

	case CountsForBreaker(answer.Phase, answer.Target, answer.ProbeToken != ""):
		switch {
		case probe:
		case closed:
			state.Failures++
			if state.Failures < breakerFailures {
				state.Breaker = domain.CircuitBreakerStateClosed
				return state, true
			}
		default:
			return state, false
		}
		state.Breaker, state.OpenUntil = domain.CircuitBreakerStateOpen, state.Now.Add(breakerPause)
		state.ProbeToken, state.ProbeUntil = "", time.Time{}
		return state, true

	case answer.Phase != domain.AttemptPhaseRefused:
		return state, false

	case answer.Target == domain.RefusalTargetDailyQuota:
		pause := answer.RetryAfter
		if pause <= 0 {
			pause = defaultQuotaPause
		}
		until := state.Now.Add(min(pause, maxQuotaPause))
		if !until.After(state.QuotaUntil) {
			return state, false
		}
		state.QuotaUntil = until
		return state, true

	case answer.Target == domain.RefusalTargetRate:
		if !state.RateReducedAt.IsZero() && state.Now.Sub(state.RateReducedAt) < rateReducedEvery {
			return state, false
		}
		configured := max(answer.ConfiguredRate, 1)
		state = refilled(state, configured)
		state.RateMilli, state.RateReducedAt = ReducedRate(state.RateMilli, configured), state.Now
		return state, true
	}
	return state, false
}
