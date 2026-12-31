package decision

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/Notifuse/notifuse/internal/domain"
)

var stateNow = time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)

func TestTakeTokensGrantsHalfASecondOfTheBucket(t *testing.T) {
	tests := []struct {
		name       string
		state      domain.IntegrationState
		configured int64
		wanted     int
		granted    int
		left       int64
		wait       time.Duration
	}{
		{"never used", domain.IntegrationState{}, 10_000, 50, 5, 5000, 100 * time.Millisecond},
		{"fewer than it could", domain.IntegrationState{}, 10_000, 2, 2, 8000, 0},
		{"nothing wanted", domain.IntegrationState{}, 10_000, 0, 0, 10_000, 0},
		{"a low rate holds one email", domain.IntegrationState{}, 100, 3, 1, 0, 10 * time.Second},
		{"half gained", domain.IntegrationState{TokensAt: stateNow.Add(-5 * time.Second)}, 100, 3, 0, 500, 5 * time.Second},
		{"just gained", domain.IntegrationState{TokensAt: stateNow.Add(-10 * time.Second)}, 100, 3, 1, 0, 10 * time.Second},
		{"the bucket does not overflow", domain.IntegrationState{TokensMilli: 9000, TokensAt: stateNow.Add(-time.Hour)}, 10_000, 5, 5, 5000, 0},
		{"unused for years at a huge rate", domain.IntegrationState{TokensMilli: 1, TokensAt: stateNow.AddDate(-20, 0, 0)}, math.MaxInt32 * 1000 / 60, 7, 7, math.MaxInt32*1000/60 - 7000, 0},
		{"the clock went back", domain.IntegrationState{TokensMilli: 1000, TokensAt: stateNow.Add(time.Minute)}, 1000, 2, 1, 0, time.Second},
		{"the configured rate went down", domain.IntegrationState{TokensMilli: 50_000, TokensAt: stateNow, RateMilli: 50_000}, 2000, 9, 1, 1000, 500 * time.Millisecond},
		{"the configured rate went up", domain.IntegrationState{TokensAt: stateNow.Add(-time.Second), RateMilli: 1000}, 8000, 9, 4, 4000, 125 * time.Millisecond},
		{"a reduced rate holds", domain.IntegrationState{TokensAt: stateNow.Add(-time.Second), RateMilli: 2000, RateReducedAt: stateNow.Add(-299 * time.Second)}, 8000, 9, 1, 1000, 500 * time.Millisecond},
		{"a reduced rate comes back", domain.IntegrationState{TokensAt: stateNow.Add(-time.Second), RateMilli: 2000, RateReducedAt: stateNow.Add(-300 * time.Second)}, 8000, 9, 4, 4000, 125 * time.Millisecond},
		{"no rate at all", domain.IntegrationState{TokensAt: stateNow}, 0, 1, 0, 0, 1000 * time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.state.Now = stateNow
			next, granted, wait := TakeTokens(tt.state, tt.configured, tt.wanted)
			assert.Equal(t, tt.granted, granted)
			assert.Equal(t, tt.left, next.TokensMilli)
			assert.Equal(t, tt.wait, wait)
			assert.Equal(t, stateNow, next.TokensAt)
		})
	}
}

func TestTokensAreSpentAtTheConfiguredRate(t *testing.T) {
	for _, rate := range []int64{416, 1000, 7333, 200_000} {
		state, sent := domain.IntegrationState{Now: stateNow}, 0
		const seconds = 600
		for step := 0; step < seconds*20; step++ {
			state.Now = stateNow.Add(time.Duration(step) * 50 * time.Millisecond)
			next, granted, _ := TakeTokens(state, rate, 1000)
			if granted > 0 {
				state, sent = next, sent+granted
			}
		}
		allowed := float64(rate)/1000*seconds + max(float64(rate)/1000, 1)
		assert.LessOrEqual(t, float64(sent), allowed, "at %d", rate)
		assert.GreaterOrEqual(t, float64(sent), 0.97*allowed, "at %d", rate)
	}
}

// Requirements: SEND-130.
func TestIntegrationAvailability(t *testing.T) {
	later, before := stateNow.Add(20*time.Second), stateNow.Add(-time.Second)
	tests := []struct {
		name  string
		state domain.IntegrationState
		want  Availability
		wait  time.Duration
	}{
		{"never used", domain.IntegrationState{}, AvailabilityReady, 0},
		{"closed", domain.IntegrationState{Breaker: domain.CircuitBreakerStateClosed, Failures: 4}, AvailabilityReady, 0},
		{"open", domain.IntegrationState{Breaker: domain.CircuitBreakerStateOpen, OpenUntil: later}, AvailabilityStopped, 20 * time.Second},
		{"open long enough", domain.IntegrationState{Breaker: domain.CircuitBreakerStateOpen, OpenUntil: stateNow}, AvailabilityProbe, 0},
		{"open without a date", domain.IntegrationState{Breaker: domain.CircuitBreakerStateOpen}, AvailabilityProbe, 0},
		{"probing", domain.IntegrationState{Breaker: domain.CircuitBreakerStateProbing, ProbeUntil: later}, AvailabilityStopped, 20 * time.Second},
		{"its probe died", domain.IntegrationState{Breaker: domain.CircuitBreakerStateProbing, ProbeUntil: before}, AvailabilityProbe, 0},
		{"no quota", domain.IntegrationState{QuotaUntil: later}, AvailabilityStopped, 20 * time.Second},
		{"no quota, and could be probed", domain.IntegrationState{Breaker: domain.CircuitBreakerStateOpen, OpenUntil: before, QuotaUntil: later}, AvailabilityStopped, 20 * time.Second},
		{"quota back", domain.IntegrationState{QuotaUntil: stateNow}, AvailabilityReady, 0},
		{"unknown state", domain.IntegrationState{Breaker: "half_open"}, AvailabilityStopped, breakerPause},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.state.Now = stateNow
			got, wait := IntegrationAvailability(tt.state)
			assert.Equal(t, tt.want, got)
			assert.Equal(t, tt.wait, wait)
		})
	}
}

// Requirements: SEND-099, SEND-100.
func TestLetsLeave(t *testing.T) {
	probing := domain.IntegrationState{Now: stateNow, Breaker: domain.CircuitBreakerStateProbing, ProbeToken: "mine", ProbeUntil: stateNow.Add(time.Minute)}
	assert.Empty(t, LetsLeave(domain.IntegrationState{Now: stateNow}, ""))
	assert.Empty(t, LetsLeave(probing, "mine"))
	assert.Equal(t, domain.DeferReasonCircuitOpen, LetsLeave(probing, "another"))
	assert.Equal(t, domain.DeferReasonCircuitOpen, LetsLeave(probing, ""))
	withoutToken := probing
	withoutToken.ProbeToken = ""
	assert.Equal(t, domain.DeferReasonCircuitOpen, LetsLeave(withoutToken, ""))
	died := probing
	died.ProbeUntil = stateNow
	assert.Equal(t, domain.DeferReasonCircuitOpen, LetsLeave(died, ""), "only a new claim may probe")
	probing.QuotaUntil = stateNow.Add(time.Second)
	assert.Equal(t, domain.DeferReasonDailyQuota, LetsLeave(probing, "mine"))
}

// allAnswers is every phase with every target, unknown ones included.
func allAnswers() []ProviderAnswer {
	var answers []ProviderAnswer
	for _, phase := range []domain.AttemptPhase{domain.AttemptPhaseAccepted, domain.AttemptPhaseRefused, domain.AttemptPhaseNoAnswer, domain.AttemptPhaseUnknown, "", "something_else"} {
		for _, target := range allRefusalTargets {
			answers = append(answers, ProviderAnswer{Phase: phase, Target: target, ConfiguredRate: 10_000})
		}
	}
	return answers
}

// Requirements: SEND-038, SEND-099.
func TestFifthFailureInARowStopsTheIntegration(t *testing.T) {
	for _, answer := range allAnswers() {
		state, changes := domain.IntegrationState{Now: stateNow}, 0
		for range breakerFailures {
			if next, changed := AfterAnswer(state, answer); changed {
				state, changes = next, changes+1
			}
		}
		if CountsForBreaker(answer.Phase, answer.Target, false) {
			assert.Equal(t, breakerFailures, changes)
			assert.Equal(t, domain.CircuitBreakerStateOpen, state.Breaker, "%+v", answer)
			assert.Equal(t, stateNow.Add(time.Minute), state.OpenUntil)
		} else {
			assert.NotEqual(t, domain.CircuitBreakerStateOpen, state.Breaker, "%+v", answer)
			assert.Zero(t, state.Failures)
		}
	}
	state := domain.IntegrationState{Now: stateNow, Breaker: domain.CircuitBreakerStateClosed, Failures: 4}
	state, changed := AfterAnswer(state, ProviderAnswer{Phase: domain.AttemptPhaseAccepted})
	assert.True(t, changed)
	assert.Zero(t, state.Failures, "an accepted email starts the count again")
	_, changed = AfterAnswer(state, ProviderAnswer{Phase: domain.AttemptPhaseAccepted})
	assert.False(t, changed, "nothing is written for the next one")
}

// Requirements: SEND-099.
func TestEmailsInFlightDoNotTouchAStoppedIntegration(t *testing.T) {
	open := domain.IntegrationState{Now: stateNow, Breaker: domain.CircuitBreakerStateOpen, Failures: 5, OpenUntil: stateNow.Add(10 * time.Second)}
	probing := domain.IntegrationState{Now: stateNow, Breaker: domain.CircuitBreakerStateProbing, Failures: 5, ProbeToken: "new", ProbeUntil: stateNow.Add(time.Minute)}
	for _, state := range []domain.IntegrationState{open, probing} {
		for _, token := range []string{"", "old"} {
			for _, answer := range allAnswers() {
				answer.ProbeToken = token
				next, _ := AfterAnswer(state, answer)
				assert.Equal(t, state.Breaker, next.Breaker, "%+v", answer)
				assert.Equal(t, state.OpenUntil, next.OpenUntil)
				assert.Equal(t, state.ProbeToken, next.ProbeToken)
				assert.Equal(t, state.ProbeUntil, next.ProbeUntil)
				assert.Equal(t, state.Failures, next.Failures)
			}
		}
	}
}

// Requirements: SEND-130.
func TestProbeDecidesAlone(t *testing.T) {
	probing := StartProbe(domain.IntegrationState{Now: stateNow, Breaker: domain.CircuitBreakerStateOpen, Failures: 5, OpenUntil: stateNow})
	assert.Equal(t, stateNow.Add(domain.SendLeaseDuration), probing.ProbeUntil)
	probing.ProbeToken = "mine"
	for _, answer := range allAnswers() {
		answer.ProbeToken = "mine"
		next, _ := AfterAnswer(probing, answer)
		refused := answer.Phase == domain.AttemptPhaseRefused
		switch {
		case answer.Phase == domain.AttemptPhaseAccepted:
			assert.Equal(t, domain.CircuitBreakerStateClosed, next.Breaker)
			assert.Zero(t, next.Failures)
			assert.Empty(t, next.ProbeToken)
		case refused && (answer.Target == domain.RefusalTargetAccount || answer.Target == domain.RefusalTargetProvider):
			assert.Equal(t, domain.CircuitBreakerStateOpen, next.Breaker)
			assert.Equal(t, stateNow.Add(time.Minute), next.OpenUntil)
			assert.Empty(t, next.ProbeToken)
		default:
			assert.Equal(t, domain.CircuitBreakerStateProbing, next.Breaker, "%+v", answer)
			assert.Equal(t, "mine", next.ProbeToken)
		}
		assert.Equal(t, refused && answer.Target == domain.RefusalTargetDailyQuota, next.QuotaUntil.After(stateNow), "%+v", answer)
		assert.Equal(t, refused && answer.Target == domain.RefusalTargetRate, !next.RateReducedAt.IsZero(), "%+v", answer)
	}
}

// Requirements: SEND-100.
func TestQuotaPauseIsNeverShortened(t *testing.T) {
	refusal := func(after time.Duration) ProviderAnswer {
		return ProviderAnswer{Phase: domain.AttemptPhaseRefused, Target: domain.RefusalTargetDailyQuota, RetryAfter: after}
	}
	for after, want := range map[time.Duration]time.Duration{0: time.Hour, -time.Minute: time.Hour, 5 * time.Hour: 5 * time.Hour, 24 * 40 * time.Hour: 24 * time.Hour} {
		state, changed := AfterAnswer(domain.IntegrationState{Now: stateNow}, refusal(after))
		assert.True(t, changed)
		assert.Equal(t, stateNow.Add(want), state.QuotaUntil)
	}
	state, _ := AfterAnswer(domain.IntegrationState{Now: stateNow}, refusal(5*time.Hour))
	_, changed := AfterAnswer(state, refusal(time.Hour))
	assert.False(t, changed)
}

// Requirements: SEND-040, SEND-164.
func TestRateIsHalvedOnceASecond(t *testing.T) {
	refusal := ProviderAnswer{Phase: domain.AttemptPhaseRefused, Target: domain.RefusalTargetRate, ConfiguredRate: 10_000}
	state, changed := AfterAnswer(domain.IntegrationState{Now: stateNow}, refusal)
	assert.True(t, changed)
	assert.EqualValues(t, 5000, state.RateMilli)
	state.Now = stateNow.Add(999 * time.Millisecond)
	_, changed = AfterAnswer(state, refusal)
	assert.False(t, changed)
	state.Now = stateNow.Add(time.Second)
	state, changed = AfterAnswer(state, refusal)
	assert.True(t, changed)
	assert.EqualValues(t, 2500, state.RateMilli)

	state.RateMilli, state.Now = rateFloorMilliPerSec, stateNow.Add(time.Minute)
	state, changed = AfterAnswer(state, refusal)
	assert.True(t, changed, "a refusal at the floor still pushes the return back")
	assert.EqualValues(t, rateFloorMilliPerSec, state.RateMilli)
	assert.Equal(t, stateNow.Add(time.Minute), state.RateReducedAt)
}
