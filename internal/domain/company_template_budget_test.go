package domain

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// Requirements: SEND-113.
func TestTemplateCompaniesBudget(t *testing.T) {
	now := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	tests := []struct {
		name        string
		remaining   time.Duration
		hasDeadline bool
		want        time.Duration
		read        bool
	}{
		{name: "far deadline", remaining: time.Minute, hasDeadline: true, want: 2 * time.Second, read: true},
		{name: "four seconds left", remaining: 4 * time.Second, hasDeadline: true, want: time.Second, read: true},
		{name: "399 ms left: skipped", remaining: 399 * time.Millisecond, hasDeadline: true, want: 0, read: false},
		{name: "400 ms left: 100 ms", remaining: 400 * time.Millisecond, hasDeadline: true, want: 100 * time.Millisecond, read: true},
		{name: "deadline passed", remaining: -time.Second, hasDeadline: true, want: 0, read: false},
		{name: "no deadline", hasDeadline: false, want: 2 * time.Second, read: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var deadline time.Time
			if tt.hasDeadline {
				deadline = now.Add(tt.remaining)
			}
			got, read := TemplateCompaniesBudget(now, deadline, tt.hasDeadline)
			assert.Equal(t, tt.read, read)
			assert.Equal(t, tt.want, got)
		})
	}
}
