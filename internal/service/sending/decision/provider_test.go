package decision

import (
	"testing"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/stretchr/testify/assert"
)

var allRefusalTargets = []domain.RefusalTarget{
	domain.RefusalTargetProvider, domain.RefusalTargetRate, domain.RefusalTargetDailyQuota,
	domain.RefusalTargetAccount, domain.RefusalTargetRecipient, domain.RefusalTargetContent,
	domain.RefusalTargetLocal, domain.RefusalTargetUnknown, "", "something_else",
}

// Requirements: SEND-005, SEND-095, SEND-096, SEND-164.
func TestAfterAttempt(t *testing.T) {
	refused := map[domain.RefusalTarget]AttemptOutcome{
		domain.RefusalTargetProvider:   OutcomeNextProvider,
		domain.RefusalTargetAccount:    OutcomeNextProvider,
		domain.RefusalTargetRate:       OutcomeDeferred,
		domain.RefusalTargetDailyQuota: OutcomeDeferred,
		domain.RefusalTargetRecipient:  OutcomeFailed,
		domain.RefusalTargetContent:    OutcomeFailed,
		domain.RefusalTargetUnknown:    OutcomeSameProvider,
		domain.RefusalTargetLocal:      OutcomeSameProvider,
		"":                             OutcomeSameProvider,
		"something_else":               OutcomeSameProvider,
	}
	for _, target := range allRefusalTargets {
		assert.Equal(t, refused[target], AfterAttempt(domain.AttemptPhaseRefused, target), "refused, %q", target)
		assert.Equal(t, OutcomeSent, AfterAttempt(domain.AttemptPhaseAccepted, target), "accepted, %q", target)
		// The provider may have taken the email: another one would send it twice.
		for _, phase := range []domain.AttemptPhase{domain.AttemptPhaseNoAnswer, domain.AttemptPhaseUnknown, "", "something_else"} {
			assert.Equal(t, OutcomeSameProvider, AfterAttempt(phase, target), "%q, %q", phase, target)
		}
	}
}

// Requirements: SEND-038.
func TestCountsForBreaker(t *testing.T) {
	refused := map[domain.RefusalTarget]bool{
		domain.RefusalTargetProvider: true,
		domain.RefusalTargetAccount:  true,
	}
	for _, target := range allRefusalTargets {
		for _, probe := range []bool{false, true} {
			assert.Equal(t, refused[target], CountsForBreaker(domain.AttemptPhaseRefused, target, probe), "refused, %q, probe %v", target, probe)
			assert.False(t, CountsForBreaker(domain.AttemptPhaseAccepted, target, probe), "accepted, %q", target)
			assert.False(t, CountsForBreaker("", target, probe), "no phase, %q", target)
			assert.False(t, CountsForBreaker("something_else", target, probe), "other phase, %q", target)
		}
		for _, phase := range []domain.AttemptPhase{domain.AttemptPhaseNoAnswer, domain.AttemptPhaseUnknown} {
			assert.True(t, CountsForBreaker(phase, target, false), "%q, %q", phase, target)
			assert.False(t, CountsForBreaker(phase, target, true), "%q, %q, probe", phase, target)
		}
	}
}

// Requirements: SEND-006, SEND-164.
func TestAttemptCost(t *testing.T) {
	assert.Equal(t, 0, AttemptCost(OutcomeDeferred))
	for _, outcome := range []AttemptOutcome{OutcomeSent, OutcomeFailed, OutcomeNextProvider, OutcomeSameProvider, "", "something_else"} {
		assert.Equal(t, 1, AttemptCost(outcome), "%q", outcome)
	}
}

func TestValidRate(t *testing.T) {
	assert.False(t, ValidRate(-1))
	assert.False(t, ValidRate(0))
	assert.True(t, ValidRate(1))
	assert.True(t, ValidRate(1_000_000_000_000))
}

// Requirements: SEND-040, SEND-164.
func TestReducedRate(t *testing.T) {
	tests := []struct {
		name               string
		active, configured int64
		want               int64
	}{
		{"half", 1000, 1000, 500},
		{"half, rounded down", 251, 1000, 125},
		{"just above twice the floor", 201, 1000, 100},
		{"twice the floor", 200, 1000, 100},
		{"below twice the floor", 199, 1000, 100},
		{"at the floor", 100, 1000, 100},
		{"configured at the floor", 100, 100, 100},
		{"configured below the floor", 99, 99, 99},
		{"slowest rate", 1, 1, 1},
		{"active above configured", 1000, 150, 100},
		{"active far above configured", 9000, 1000, 500},
		{"active above a configured rate below the floor", 1000, 40, 40},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, ReducedRate(tt.active, tt.configured))
		})
	}
}

// Requirements: SEND-035.
func TestValidChain(t *testing.T) {
	for links, want := range map[int]bool{-1: false, 0: false, 1: true, 2: true, 3: true, 4: true, 5: false} {
		assert.Equal(t, want, ValidChain(links, true), "%d links", links)
		assert.False(t, ValidChain(links, false), "%d links without a primary one", links)
	}
}

// Requirements: SEND-041.
func TestCapReached(t *testing.T) {
	tests := []struct {
		name  string
		usage CapUsage
		want  domain.DeferReason
	}{
		{"no cap", CapUsage{Sent24h: 50, SentMonth: 90}, ""},
		{"nothing sent, no cap", CapUsage{}, ""},
		{"below both", CapUsage{Sent24h: 4, Cap24h: 5, SentMonth: 9, CapMonth: 10}, ""},
		{"at the 24 hour cap", CapUsage{Sent24h: 5, Cap24h: 5, SentMonth: 9, CapMonth: 10}, domain.DeferReasonCap24h},
		{"above the 24 hour cap, no monthly cap", CapUsage{Sent24h: 6, Cap24h: 5, SentMonth: 90}, domain.DeferReasonCap24h},
		{"at the monthly cap", CapUsage{Sent24h: 4, Cap24h: 5, SentMonth: 10, CapMonth: 10}, domain.DeferReasonCapMonth},
		{"above the monthly cap, no 24 hour cap", CapUsage{Sent24h: 50, SentMonth: 11, CapMonth: 10}, domain.DeferReasonCapMonth},
		{"at both", CapUsage{Sent24h: 5, Cap24h: 5, SentMonth: 10, CapMonth: 10}, domain.DeferReasonCapMonth},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, CapReached(tt.usage))
		})
	}
}

func TestIsSMTPHardBounce(t *testing.T) {
	for _, unknown := range []bool{false, true} {
		assert.True(t, IsSMTPHardBounce(true, "5.1.1", unknown))
		assert.Equal(t, unknown, IsSMTPHardBounce(true, "5.4.1", unknown))
		for _, code := range []string{"5.1.2", "5.1.7", "5.1.8", "5.1.10", "5.2.1", "5.2.2", "5.7.1", "4.1.1", "511", "5.1.1 ", ""} {
			assert.False(t, IsSMTPHardBounce(true, code, unknown), "%q", code)
		}
		// Refused before or after the recipient command: the answer is not about the address.
		for _, code := range []string{"5.1.1", "5.4.1", "5.1.2", ""} {
			assert.False(t, IsSMTPHardBounce(false, code, unknown), "%q outside the recipient command", code)
		}
	}
}

func TestAnnouncesHardBounce(t *testing.T) {
	forEachFlags(t, []flagRow[bool]{{"y-", true}, {"ny", true}, {"nn", false}},
		func(t *testing.T, flags []bool, want bool) {
			assert.Equal(t, want, AnnouncesHardBounce(flags[0], flags[1]))
		})
}

func TestAfterSourceRemoved(t *testing.T) {
	assert.Equal(t, SourceRemovedPausesBroadcast, AfterSourceRemoved(domain.SendSourceBroadcast))
	for _, source := range []domain.SendSource{
		domain.SendSourceAutomation, domain.SendSourceTransactional, domain.SendSourceSMTPRelay,
		domain.SendSourceAuthHook, domain.SendSourceDoubleOptin, "", "something_else",
	} {
		assert.Equal(t, SourceRemovedFailsEmail, AfterSourceRemoved(source), "%q", source)
	}
}

// Requirements: SEND-035.
func TestValidFallback(t *testing.T) {
	assert.True(t, ValidFallback(3, 3))
	assert.True(t, ValidFallback(0, 0))
	assert.False(t, ValidFallback(3, 2))
	assert.False(t, ValidFallback(3, 0))
	assert.False(t, ValidFallback(3, 4))
	assert.False(t, ValidFallback(-1, -1))
}

// Requirements: SEND-043.
func TestShouldAlertChainDown(t *testing.T) {
	assert.False(t, ShouldAlertChainDown(domain.SendRoleTransactional, 0))
	assert.False(t, ShouldAlertChainDown(domain.SendRoleTransactional, 2*time.Minute-time.Nanosecond))
	assert.True(t, ShouldAlertChainDown(domain.SendRoleTransactional, 2*time.Minute))
	for _, role := range []domain.SendRole{domain.SendRoleMarketing, "", "something_else"} {
		assert.False(t, ShouldAlertChainDown(role, 2*time.Minute), "%q", role)
		assert.False(t, ShouldAlertChainDown(role, 15*time.Minute-time.Nanosecond), "%q", role)
		assert.True(t, ShouldAlertChainDown(role, 15*time.Minute), "%q", role)
	}
}
