package sending

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service/sending/decision"
)

func TestUsageOfACapIsReadAgainWhenItIsOldOrTheCapIsClose(t *testing.T) {
	store := NewMockQueueStore(gomock.NewController(t))
	free, capped := emailIntegration("free", domain.EmailProviderKindSES), emailIntegration("capped", domain.EmailProviderKindSES)
	capped.EmailProvider.RateLimitPerMinute = 60
	capped.Sending = &domain.IntegrationSending{Cap24h: 1000}
	workspace := workspaceWith(free, capped)
	limits := newLimits(store)
	reads := func(sent int64, err error) {
		store.EXPECT().IntegrationUsage(gomock.Any(), testWorkspace, []string{"capped"}, gomock.Any()).Return(map[string]domain.IntegrationUsage{"capped": {Sent24h: sent}}, err)
	}
	remaining := func() (map[string]int64, error) {
		return limits.remaining(context.Background(), workspace, []*domain.Integration{&workspace.Integrations[0], &workspace.Integrations[1]})
	}
	requireLeft := func(want int64) {
		t.Helper()
		left, err := remaining()
		require.NoError(t, err)
		assert.Equal(t, map[string]int64{"free": decision.NoCap, "capped": want}, left)
	}

	reads(100, nil)
	requireLeft(900)
	requireLeft(900) // kept

	key := slotKey{testWorkspace, "capped"}
	old := limits.known[key]
	old.readAt = time.Now().Add(-time.Minute)
	limits.known[key] = old
	reads(990, nil)
	requireLeft(10)
	reads(1000, nil) // ten emails could be gone already
	requireLeft(0)

	failure := errors.New("database away")
	reads(0, failure)
	_, err := remaining()
	assert.ErrorIs(t, err, failure)
}

// Requirements: SEND-042.
func TestMonthOfAWorkspaceStartsInItsTimezone(t *testing.T) {
	workspace := workspaceWith()
	workspace.Settings.Timezone = "Pacific/Auckland"
	start := monthStart(workspace)
	zone, err := time.LoadLocation("Pacific/Auckland")
	require.NoError(t, err)
	assert.Equal(t, []int{1, 0, 0}, []int{start.In(zone).Day(), start.In(zone).Hour(), start.In(zone).Minute()})
	workspace.Settings.Timezone = "nowhere"
	assert.Equal(t, 1, monthStart(workspace).UTC().Day())
}

// Requirements: SEND-042.
func TestUsageOfTheMonthIsReadAgainWhenTheMonthChanges(t *testing.T) {
	store := NewMockQueueStore(gomock.NewController(t))
	capped := emailIntegration("capped", domain.EmailProviderKindSES)
	capped.EmailProvider.RateLimitPerMinute = 60
	capped.Sending = &domain.IntegrationSending{CapMonth: 1000}
	workspace := workspaceWith(capped)
	limits := newLimits(store)
	// What was read a moment ago, before midnight.
	limits.known[slotKey{testWorkspace, "capped"}] = knownUsage{
		sent: domain.IntegrationUsage{SentMonth: 900}, month: monthStart(workspace).AddDate(0, -1, 0), readAt: time.Now(),
	}
	store.EXPECT().IntegrationUsage(gomock.Any(), testWorkspace, []string{"capped"}, monthStart(workspace)).Return(map[string]domain.IntegrationUsage{}, nil)
	for range 2 {
		left, err := limits.remaining(context.Background(), workspace, []*domain.Integration{&workspace.Integrations[0]})
		require.NoError(t, err)
		assert.Equal(t, map[string]int64{"capped": 1000}, left)
	}
}
