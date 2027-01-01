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
	"github.com/Notifuse/notifuse/internal/domain/mocks"
)

func TestIntegrationStatusSaysWhatStopsIt(t *testing.T) {
	now := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	soon := now.Add(time.Minute)
	open := domain.IntegrationState{Now: now, Breaker: domain.CircuitBreakerStateOpen, OpenUntil: soon}
	for name, tt := range map[string]struct {
		settings domain.IntegrationSending
		state    domain.IntegrationState
		sent     domain.IntegrationUsage
		stopped  domain.DeferReason
		until    *time.Time
	}{
		"it was never used":                  {},
		"it works":                           {state: domain.IntegrationState{Now: now, Breaker: domain.CircuitBreakerStateClosed}},
		"it is under its caps":               {settings: domain.IntegrationSending{Cap24h: 10, CapMonth: 20}, sent: domain.IntegrationUsage{Sent24h: 9, SentMonth: 19}},
		"its 24 hour cap":                    {settings: domain.IntegrationSending{Cap24h: 10}, sent: domain.IntegrationUsage{Sent24h: 10, SentMonth: 30}, stopped: domain.DeferReasonCap24h},
		"its monthly cap, which lasts more":  {settings: domain.IntegrationSending{Cap24h: 10, CapMonth: 20}, sent: domain.IntegrationUsage{Sent24h: 10, SentMonth: 20}, stopped: domain.DeferReasonCapMonth},
		"the quota of the provider":          {state: domain.IntegrationState{Now: now, QuotaUntil: soon}, stopped: domain.DeferReasonDailyQuota, until: &soon},
		"a quota that is over":               {state: domain.IntegrationState{Now: now, QuotaUntil: now}},
		"it does not answer":                 {state: open, stopped: domain.DeferReasonCircuitOpen, until: &soon},
		"it does not answer, and is tested":  {state: domain.IntegrationState{Now: now, Breaker: domain.CircuitBreakerStateOpen, OpenUntil: now}, stopped: domain.DeferReasonCircuitOpen},
		"the user, whatever its provider is": {settings: domain.IntegrationSending{Disabled: true, Cap24h: 10}, state: open, sent: domain.IntegrationUsage{Sent24h: 10}, stopped: domain.DeferReasonIntegrationDisabled},
	} {
		t.Run(name, func(t *testing.T) {
			integration := emailIntegration("mail", domain.EmailProviderKindSES)
			integration.Sending = &tt.settings
			assert.Equal(t, domain.IntegrationSendingStatus{Stopped: tt.stopped, Until: tt.until, Sent24h: tt.sent.Sent24h, SentMonth: tt.sent.SentMonth},
				integrationStatus(&integration, tt.state, tt.sent))
		})
	}
}

func TestStatusOfAWorkspace(t *testing.T) {
	ctx, now := context.Background(), time.Now()
	since := now.Add(-time.Hour)
	first, second := emailIntegration("first", domain.EmailProviderKindSES), emailIntegration("second", domain.EmailProviderKindSES)
	workspace := &domain.Workspace{ID: "ws1", Integrations: domain.Integrations{first, second, {ID: "llm", Type: domain.IntegrationTypeLLM}}}
	workspace.Settings.TransactionalEmailProviderID, workspace.Settings.TransactionalFallbackIDs = "first", []string{"second"}
	ids := []string{"first", "second"}
	open := domain.IntegrationState{Now: now, Breaker: domain.CircuitBreakerStateOpen, OpenUntil: now.Add(time.Minute)}

	read := func(states map[string]domain.IntegrationState) domain.SendingStatus {
		store := mocks.NewMockSendingStatusStore(gomock.NewController(t))
		store.EXPECT().IntegrationStates(ctx, "ws1", ids).Return(states, nil)
		store.EXPECT().IntegrationUsage(ctx, "ws1", ids, gomock.Any()).Return(map[string]domain.IntegrationUsage{"first": {Sent24h: 3, SentMonth: 7}}, nil)
		store.EXPECT().ChainsDownSince(ctx, "ws1").Return(map[domain.SendRole]time.Time{domain.SendRoleTransactional: since}, nil)
		status, err := ReadStatus(ctx, store, workspace)
		require.NoError(t, err)
		return status
	}

	status := read(map[string]domain.IntegrationState{"first": open})
	assert.Len(t, status.Integrations, len(ids), "only the ones that send emails")
	assert.Equal(t, int64(7), status.Integrations["first"].SentMonth)
	assert.Equal(t, map[domain.SendRole]domain.SendChainStatus{domain.SendRoleTransactional: {}}, status.Chains,
		"the fallback sends, whatever the last sweep noted, and marketing has nothing to send with")

	status = read(map[string]domain.IntegrationState{"first": open, "second": open})
	assert.Equal(t, map[domain.SendRole]domain.SendChainStatus{domain.SendRoleTransactional: {Down: true, DownSince: &since}}, status.Chains)

	status, err := ReadStatus(ctx, nil, &domain.Workspace{ID: "ws1"})
	require.NoError(t, err, "nothing is read for a workspace without an integration")
	assert.NotNil(t, status.Integrations)
	assert.NotNil(t, status.Chains)
}

func TestStatusReportsAFailedRead(t *testing.T) {
	ctx, down := context.Background(), errors.New("connection refused")
	workspace := &domain.Workspace{ID: "ws1", Integrations: domain.Integrations{emailIntegration("first", domain.EmailProviderKindSES)}}
	for failing := range 3 {
		answer := func(read int) error {
			if read == failing {
				return down
			}
			return nil
		}
		store := mocks.NewMockSendingStatusStore(gomock.NewController(t))
		store.EXPECT().IntegrationStates(ctx, "ws1", gomock.Any()).Return(nil, answer(0))
		store.EXPECT().IntegrationUsage(ctx, "ws1", gomock.Any(), gomock.Any()).Return(nil, answer(1)).MaxTimes(1)
		store.EXPECT().ChainsDownSince(ctx, "ws1").Return(nil, answer(2)).MaxTimes(1)
		_, err := ReadStatus(ctx, store, workspace)
		assert.ErrorIs(t, err, down)
	}
}
