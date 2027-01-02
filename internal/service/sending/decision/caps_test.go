package decision

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Requirements: SEND-042.
func TestMonthStart(t *testing.T) {
	tests := []struct{ zone, now, want string }{
		{"UTC", "2026-12-28T10:00:00Z", "2026-12-01T00:00:00Z"},
		{"UTC", "2026-12-01T00:00:00Z", "2026-12-01T00:00:00Z"},
		{"UTC", "2026-11-30T23:59:59Z", "2026-11-01T00:00:00Z"},
		{"Europe/Paris", "2026-11-30T23:30:00Z", "2026-11-30T23:00:00Z"}, // already December there
		{"Europe/Paris", "2026-10-31T12:00:00Z", "2026-09-30T22:00:00Z"}, // the clocks changed since
		{"America/New_York", "2026-12-01T04:59:00Z", "2026-11-01T04:00:00Z"},
		{"Asia/Kolkata", "2026-12-10T00:00:00Z", "2026-11-30T18:00:00Z"}, // half an hour early
		{"Pacific/Kiritimati", "2026-12-31T10:00:00Z", "2026-12-31T10:00:00Z"},
	}
	for _, tt := range tests {
		t.Run(tt.zone+" "+tt.now, func(t *testing.T) {
			zone, err := time.LoadLocation(tt.zone)
			require.NoError(t, err)
			now, err := time.Parse(time.RFC3339, tt.now)
			require.NoError(t, err)
			assert.Equal(t, tt.want, MonthStart(now, zone).Format(time.RFC3339))
		})
	}
}

func TestCapRemaining(t *testing.T) {
	assert.EqualValues(t, NoCap, CapRemaining(CapUsage{Sent24h: 5, SentMonth: 9}))
	assert.EqualValues(t, 3, CapRemaining(CapUsage{Sent24h: 7, Cap24h: 10, SentMonth: 9}))
	assert.EqualValues(t, 1, CapRemaining(CapUsage{Sent24h: 7, Cap24h: 10, SentMonth: 9, CapMonth: 10}))
	assert.EqualValues(t, 0, CapRemaining(CapUsage{Sent24h: 7, Cap24h: 5}), "a cap lowered under what already left")
	for _, usage := range []CapUsage{{Sent24h: 9, Cap24h: 10}, {Sent24h: 10, Cap24h: 10}, {SentMonth: 11, CapMonth: 10}, {}} {
		assert.Equal(t, CapReached(usage) != "", CapRemaining(usage) == 0)
	}
}

func TestCapUsageStale(t *testing.T) {
	assert.False(t, CapUsageStale(10*time.Second, 301, 10_000))
	assert.True(t, CapUsageStale(10*time.Second, 300, 10_000), "the rest can leave in 30 seconds")
	assert.True(t, CapUsageStale(0, 0, 1))
	assert.True(t, CapUsageStale(30*time.Second, 1_000_000, 1))
	assert.True(t, CapUsageStale(-time.Second, 1_000_000, 1), "the clock went back")
}
