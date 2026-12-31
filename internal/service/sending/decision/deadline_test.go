package decision

import (
	"testing"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/stretchr/testify/assert"
)

// An attempt must be over before its lease is, and a server before the platform kills it.
//
// Requirements: SEND-009, SEND-130.
func TestBudgetsFit(t *testing.T) {
	assert.Equal(t, 70*time.Second, AttemptBudget)
	assert.Equal(t, 90*time.Second, LeaseDuration)
	assert.Less(t, AttemptBudget, LeaseDuration)
	assert.Equal(t, 40*time.Second, ShutdownBudget)
	assert.Equal(t, 60*time.Second, ShutdownGrace)
	assert.Less(t, ShutdownBudget, ShutdownGrace)
	// The shortest validity leaves room for a whole attempt.
	assert.Less(t, AttemptBudget, MinValidity)
}

// Requirements: SEND-007.
func TestValidValidity(t *testing.T) {
	for validity, want := range map[time.Duration]bool{
		-time.Second:                    false,
		0:                               false,
		119 * time.Second:               false,
		2*time.Minute - time.Nanosecond: false,
		2 * time.Minute:                 true,
		time.Hour:                       true,
		144 * time.Hour:                 true,
		144*time.Hour + time.Nanosecond: false,
	} {
		assert.Equal(t, want, ValidValidity(validity), "%s", validity)
	}
}

// Requirements: SEND-007, SEND-163.
func TestLifetime(t *testing.T) {
	const day = 24 * time.Hour
	unset := map[domain.SendSource]time.Duration{
		domain.SendSourceBroadcast:     6 * day,
		domain.SendSourceAutomation:    6 * day,
		domain.SendSourceDoubleOptin:   day,
		domain.SendSourceTransactional: day,
		domain.SendSourceSMTPRelay:     day,
		domain.SendSourceAuthHook:      15 * time.Minute,
		"":                             day,
		"something_else":               day,
	}
	configurable := map[domain.SendSource]bool{
		domain.SendSourceTransactional: true,
		domain.SendSourceSMTPRelay:     true,
		domain.SendSourceAuthHook:      true,
		"":                             true,
		"something_else":               true,
	}
	for source, byDefault := range unset {
		assert.Equal(t, byDefault, Lifetime(source, 0), "%q", source)
		for _, refused := range []time.Duration{-time.Hour, time.Minute, 7 * day} {
			assert.Equal(t, byDefault, Lifetime(source, refused), "%q configured to %s", source, refused)
		}
		for _, accepted := range []time.Duration{2 * time.Minute, 3 * time.Hour, 6 * day} {
			want := byDefault
			if configurable[source] {
				want = accepted
			}
			assert.Equal(t, want, Lifetime(source, accepted), "%q configured to %s", source, accepted)
		}
	}
}

// Requirements: SEND-009.
func TestCanTransmit(t *testing.T) {
	now := time.Date(2026, 3, 1, 12, 0, 0, 123456000, time.UTC)
	enough, short, plenty := now.Add(35*time.Second), now.Add(35*time.Second-time.Microsecond), now.Add(time.Hour)
	tests := []struct {
		name               string
		deadline, leaseEnd time.Time
		want               bool
	}{
		{"plenty on both", plenty, plenty, true},
		{"just enough on both", enough, enough, true},
		{"just enough on the deadline", enough, plenty, true},
		{"just enough on the lease", plenty, enough, true},
		{"a microsecond short on the deadline", short, plenty, false},
		{"a microsecond short on the lease", plenty, short, false},
		{"short on both", short, short, false},
		{"deadline passed", now.Add(-time.Second), plenty, false},
		{"lease passed", plenty, now.Add(-time.Second), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, CanTransmit(now, tt.deadline, tt.leaseEnd))
		})
	}
}

// Requirements: SEND-008.
func TestMaxAttempts(t *testing.T) {
	assert.Equal(t, 5, MaxAttempts(domain.SendSourceAuthHook))
	for _, source := range []domain.SendSource{
		domain.SendSourceBroadcast, domain.SendSourceAutomation, domain.SendSourceTransactional,
		domain.SendSourceSMTPRelay, domain.SendSourceDoubleOptin, "", "something_else",
	} {
		assert.Equal(t, 8, MaxAttempts(source), "%q", source)
	}
}

// Requirements: SEND-008.
func TestBackoff(t *testing.T) {
	for attempts, seconds := range []int{30, 30, 60, 120, 240, 480, 960, 1920, 3600, 3600} {
		for _, source := range []domain.SendSource{
			domain.SendSourceBroadcast, domain.SendSourceAutomation, domain.SendSourceTransactional,
			domain.SendSourceSMTPRelay, domain.SendSourceDoubleOptin, "", "something_else",
		} {
			assert.Equal(t, time.Duration(seconds)*time.Second, Backoff(source, attempts), "%q after %d attempts", source, attempts)
		}
	}
	for attempts, seconds := range []int{10, 10, 20, 40, 80, 120, 120} {
		assert.Equal(t, time.Duration(seconds)*time.Second, Backoff(domain.SendSourceAuthHook, attempts), "after %d attempts", attempts)
	}
	assert.Equal(t, time.Hour, Backoff(domain.SendSourceTransactional, 1_000_000))
	assert.Equal(t, 2*time.Minute, Backoff(domain.SendSourceAuthHook, 1_000_000))
	assert.Equal(t, 30*time.Second, Backoff(domain.SendSourceTransactional, -1))
	assert.Equal(t, 10*time.Second, Backoff(domain.SendSourceAuthHook, -1))
}

// Requirements: SEND-008.
func TestRetryDelay(t *testing.T) {
	const s = time.Second
	tests := []struct {
		name                       string
		requested, backoff, jitter time.Duration
		want                       time.Duration
	}{
		{"the provider decides", 600 * s, 100 * s, 40 * s, 600 * s},
		{"the provider asks for less than the backoff", s, 100 * s, 40 * s, s},
		{"no random part", 0, 100 * s, 0, 100 * s},
		{"a random part", 0, 100 * s, 40 * s, 140 * s},
		{"the largest random part", 0, 100 * s, 50 * s, 150 * s},
		{"a random part too large", 0, 100 * s, 60 * s, 150 * s},
		{"a negative random part", 0, 100 * s, -s, 100 * s},
		{"a negative request", -s, 100 * s, 0, 100 * s},
		{"no backoff", 0, 0, 40 * s, 0},
		{"a negative backoff", 0, -s, 40 * s, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, RetryDelay(tt.requested, tt.backoff, tt.jitter))
		})
	}
}

// Requirements: SEND-053, SEND-138.
func TestEffectAbandoned(t *testing.T) {
	for _, kind := range []domain.SendEffectKind{
		domain.SendEffectKindTimelineEvent, domain.SendEffectKindOutgoingWebhook, domain.SendEffectKindBroadcastAnnotation,
		domain.SendEffectKindBroadcastFinishedWebhook, domain.SendEffectKindChainDownAlert, "", "unknown",
	} {
		assert.False(t, EffectAbandoned(kind, -time.Hour), string(kind))
		assert.False(t, EffectAbandoned(kind, 0), string(kind))
		assert.False(t, EffectAbandoned(kind, 72*time.Hour-time.Nanosecond), string(kind))
		assert.True(t, EffectAbandoned(kind, 72*time.Hour), string(kind))
		assert.True(t, EffectAbandoned(kind, 1000*time.Hour), string(kind))
	}
	assert.False(t, EffectAbandoned(domain.SendEffectKindAutomationExitOnReply, 1000*time.Hour))
}

func TestCompaniesReadTimeout(t *testing.T) {
	const ms = time.Millisecond
	for remaining, want := range map[time.Duration]time.Duration{
		-time.Second: 0,
		0:            0,
		399 * ms:     0,
		400 * ms:     100 * ms,
		4000 * ms:    1000 * ms,
		7996 * ms:    1999 * ms,
		8000 * ms:    2000 * ms,
		time.Hour:    2000 * ms,
	} {
		assert.Equal(t, want, CompaniesReadTimeout(remaining), "%s left", remaining)
	}
}
