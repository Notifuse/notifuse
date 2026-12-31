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
)

func TestChainIsDownWhenNoneOfItsIntegrationsWorks(t *testing.T) {
	now := time.Now()
	open := domain.IntegrationState{Now: now, Breaker: domain.CircuitBreakerStateOpen, OpenUntil: now.Add(time.Minute)}
	testable := domain.IntegrationState{Now: now, Breaker: domain.CircuitBreakerStateOpen, OpenUntil: now}
	noQuota := domain.IntegrationState{Now: now, QuotaUntil: now.Add(time.Hour)}
	disabled, capped := emailIntegration("second", domain.EmailProviderKindSES), emailIntegration("second", domain.EmailProviderKindSES)
	disabled.Sending = &domain.IntegrationSending{Disabled: true}
	capped.Sending = &domain.IntegrationSending{Cap24h: 10}
	second := emailIntegration("second", domain.EmailProviderKindSES)
	tests := []struct {
		name   string
		second domain.Integration
		states map[string]domain.IntegrationState
		down   bool
	}{
		{"both work", second, nil, false},
		{"one works", second, map[string]domain.IntegrationState{"first": open}, false},
		{"both are stopped", second, map[string]domain.IntegrationState{"first": open, "second": noQuota}, true},
		{"one can only be tested", second, map[string]domain.IntegrationState{"first": open, "second": testable}, true},
		{"the other is disabled", disabled, map[string]domain.IntegrationState{"first": open}, true},
		{"the other is at its cap", capped, map[string]domain.IntegrationState{"first": open}, true},
	}
	first := emailIntegration("first", domain.EmailProviderKindSES)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			verdict := decideChain(domain.SendRoleTransactional, []*domain.Integration{&first, &tt.second},
				domain.SendChainWatch{Now: now, States: tt.states, Usage: map[string]domain.IntegrationUsage{"second": {Sent24h: 10}}})
			assert.Equal(t, domain.SendChainVerdict{Down: tt.down}, verdict, "an outage that starts gives no alert yet")
		})
	}
	assert.False(t, decideChain(domain.SendRoleTransactional, nil, domain.SendChainWatch{Now: now}).Down, "a role without a chain")
}

// Requirements: SEND-043.
func TestAlertWaitsForTheOutageToLast(t *testing.T) {
	now := time.Now()
	disabled := emailIntegration("first", domain.EmailProviderKindSES)
	disabled.Sending = &domain.IntegrationSending{Disabled: true}
	for role, after := range map[domain.SendRole]time.Duration{domain.SendRoleTransactional: 2 * time.Minute, domain.SendRoleMarketing: 15 * time.Minute} {
		for since, want := range map[time.Duration]bool{after - time.Second: false, after: true} {
			verdict := decideChain(role, []*domain.Integration{&disabled}, domain.SendChainWatch{Now: now, DownSince: now.Add(-since)})
			assert.Equal(t, domain.SendChainVerdict{Down: true, Alert: want}, verdict, "%s after %s", role, since)
		}
	}
}

func TestBothChainsAreWatched(t *testing.T) {
	workspace := workspaceWith(emailIntegration("first", domain.EmailProviderKindSES), emailIntegration("second", domain.EmailProviderKindSES))
	run := func(t *testing.T, transactional, marketing bool, failure error) (bool, error) {
		ctrl := gomock.NewController(t)
		store, workspaces := NewMockChainStore(ctrl), NewMockWorkspaces(ctrl)
		workspaces.EXPECT().GetByID(gomock.Any(), testWorkspace).Return(workspace, nil)
		store.EXPECT().WatchChain(gomock.Any(), testWorkspace, domain.SendRoleTransactional, []string{"first"}, gomock.Any(), gomock.Any()).Return(transactional, nil)
		store.EXPECT().WatchChain(gomock.Any(), testWorkspace, domain.SendRoleMarketing, []string{"second"}, gomock.Any(), gomock.Any()).Return(marketing, failure)
		return NewChainAlerts(store, workspaces).Run(context.Background(), testWorkspace)
	}
	asked, err := run(t, true, false, nil)
	require.NoError(t, err)
	assert.True(t, asked)
	asked, err = run(t, false, false, nil)
	require.NoError(t, err)
	assert.False(t, asked)
	failure := errors.New("database away")
	_, err = run(t, false, false, failure)
	assert.ErrorIs(t, err, failure)
}

func TestAlertIsSentAwayFromTheVisit(t *testing.T) {
	effect := domain.SendEffect{ID: "alert", Kind: domain.SendEffectKindChainDownAlert, Attempts: 1}
	failure := errors.New("the mail server is away")
	tests := []struct {
		name   string
		expect func(*MockEffectStore, *MockOwners)
	}{
		{"told", func(store *MockEffectStore, owners *MockOwners) {
			store.EXPECT().ChainAlert(gomock.Any(), testWorkspace, effect).Return(domain.SendChainAlert{Role: domain.SendRoleMarketing}, nil)
			owners.EXPECT().ChainDown(gomock.Any(), testWorkspace, domain.SendRoleMarketing).Return(nil)
			store.EXPECT().FinishEffect(gomock.Any(), testWorkspace, effect).Return(nil)
		}},
		{"the outage is over", func(store *MockEffectStore, _ *MockOwners) {
			store.EXPECT().ChainAlert(gomock.Any(), testWorkspace, effect).Return(domain.SendChainAlert{Role: domain.SendRoleMarketing, Over: true}, nil)
			store.EXPECT().FinishEffect(gomock.Any(), testWorkspace, effect).Return(nil)
		}},
		{"nobody could be told", func(store *MockEffectStore, owners *MockOwners) {
			store.EXPECT().ChainAlert(gomock.Any(), testWorkspace, effect).Return(domain.SendChainAlert{Role: domain.SendRoleMarketing}, nil)
			owners.EXPECT().ChainDown(gomock.Any(), testWorkspace, domain.SendRoleMarketing).Return(failure)
			store.EXPECT().RetryEffect(gomock.Any(), testWorkspace, effect, minEffectDelay).Return(nil)
		}},
		{"another server holds it", func(store *MockEffectStore, _ *MockOwners) {
			store.EXPECT().ChainAlert(gomock.Any(), testWorkspace, effect).Return(domain.SendChainAlert{}, domain.ErrSendLeaseLost)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			store, owners := NewMockEffectStore(ctrl), NewMockOwners(ctrl)
			store.EXPECT().ClaimEffects(gomock.Any(), testWorkspace, gomock.Any(), gomock.Any()).Return([]domain.SendEffect{effect}, nil)
			tt.expect(store, owners)
			effects := NewEffects(store, owners, testLogger())
			_, err := effects.Run(context.Background(), testWorkspace)
			require.NoError(t, err)
			effects.Wait()
		})
	}
}

func TestSlowAlertDoesNotHoldTheVisit(t *testing.T) {
	ctrl := gomock.NewController(t)
	store, owners := NewMockEffectStore(ctrl), NewMockOwners(ctrl)
	store.EXPECT().ClaimEffects(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return([]domain.SendEffect{{Kind: domain.SendEffectKindChainDownAlert}}, nil)
	store.EXPECT().ChainAlert(gomock.Any(), gomock.Any(), gomock.Any()).Return(domain.SendChainAlert{}, nil)
	told := make(chan struct{})
	owners.EXPECT().ChainDown(gomock.Any(), gomock.Any(), gomock.Any()).DoAndReturn(func(ctx context.Context, _ string, _ domain.SendRole) error {
		<-told
		assert.NoError(t, ctx.Err(), "the end of the visit does not stop it")
		return nil
	})
	store.EXPECT().FinishEffect(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil)
	effects := NewEffects(store, owners, testLogger())
	ctx, end := context.WithCancel(context.Background())
	_, err := effects.Run(ctx, testWorkspace)
	require.NoError(t, err)
	end()
	close(told)
	effects.Wait()
}
