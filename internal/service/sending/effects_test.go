package sending

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

func TestEffectsClaimOnlyTheKindsTheyApply(t *testing.T) {
	store := NewMockEffectStore(gomock.NewController(t))
	store.EXPECT().ClaimEffects(gomock.Any(), testWorkspace, []domain.SendEffectKind{domain.SendEffectKindTimelineEvent, domain.SendEffectKindOutgoingWebhook, domain.SendEffectKindChainDownAlert, domain.SendEffectKindAutomationExitOnReply,
		domain.SendEffectKindBroadcastAnnotation, domain.SendEffectKindBroadcastFinishedWebhook}, effectsBatch).Return(nil, nil)
	again, err := NewEffects(store, nil, testLogger()).Run(context.Background(), testWorkspace)
	require.NoError(t, err)
	assert.False(t, again)
}

// Requirements: SEND-053, SEND-138.
func TestFailedEffectWaitsLongerEachTimeThenIsGivenUp(t *testing.T) {
	failure := errors.New("the trigger failed")
	tests := []struct {
		name      string
		effect    domain.SendEffect
		delay     time.Duration
		abandoned bool
	}{
		{"first failure", domain.SendEffect{Attempts: 1, Age: time.Second}, 10 * time.Second, false},
		{"second failure", domain.SendEffect{Attempts: 2, Age: time.Minute}, 20 * time.Second, false},
		{"many failures", domain.SendEffect{Attempts: 40, Age: 72*time.Hour - time.Second}, time.Hour, false},
		{"three days", domain.SendEffect{Kind: domain.SendEffectKindOutgoingWebhook, Attempts: 40, Age: 72 * time.Hour}, 0, true},
		{"exit of a journey after three days", domain.SendEffect{Kind: domain.SendEffectKindAutomationExitOnReply, Attempts: 40, Age: 1000 * time.Hour}, time.Hour, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			startCounting(t)
			store := NewMockEffectStore(gomock.NewController(t))
			store.EXPECT().ClaimEffects(gomock.Any(), testWorkspace, gomock.Any(), gomock.Any()).Return([]domain.SendEffect{tt.effect}, nil)
			store.EXPECT().ApplyEffect(gomock.Any(), testWorkspace, tt.effect).Return(failure)
			if tt.abandoned {
				store.EXPECT().AbandonEffect(gomock.Any(), testWorkspace, tt.effect).Return(nil)
			} else {
				store.EXPECT().RetryEffect(gomock.Any(), testWorkspace, tt.effect, tt.delay).Return(nil)
			}
			effects := NewEffects(store, nil, testLogger())
			_, err := effects.Run(context.Background(), testWorkspace)
			require.NoError(t, err)
			assert.Equal(t, tt.abandoned, effects.Abandoned() == 1)
			want := map[string]float64{}
			if tt.abandoned {
				want["reason=outgoing_webhook workspace=ws1"] = 1
			}
			assert.Equal(t, want, counted(t, "sending/effects_abandoned"))
		})
	}
}

// An effect that used all the time of its write is still put off, or given up after three days.
func TestEffectThatTakesTooLongIsPutOff(t *testing.T) {
	for name, tt := range map[string]struct {
		effect    domain.SendEffect
		abandoned bool
	}{"the first time": {domain.SendEffect{Attempts: 1}, false}, "after three days": {domain.SendEffect{Attempts: 40, Age: 72 * time.Hour}, true}} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			store := NewMockEffectStore(gomock.NewController(t))
			store.EXPECT().ClaimEffects(gomock.Any(), testWorkspace, gomock.Any(), gomock.Any()).Return([]domain.SendEffect{tt.effect}, nil)
			store.EXPECT().ApplyEffect(gomock.Any(), testWorkspace, tt.effect).DoAndReturn(func(applying context.Context, _ string, _ domain.SendEffect) error {
				cancel() // its time is over
				<-applying.Done()
				return applying.Err()
			})
			if tt.abandoned {
				store.EXPECT().AbandonEffect(gomock.Any(), testWorkspace, tt.effect).DoAndReturn(func(ctx context.Context, _ string, _ domain.SendEffect) error { return ctx.Err() })
			} else {
				store.EXPECT().RetryEffect(gomock.Any(), testWorkspace, tt.effect, minEffectDelay).DoAndReturn(func(ctx context.Context, _ string, _ domain.SendEffect, _ time.Duration) error {
					assert.NoError(t, ctx.Err(), "it has a time of its own")
					return nil
				})
			}
			effects := NewEffects(store, nil, testLogger())
			_, err := effects.Run(ctx, testWorkspace)
			require.NoError(t, err)
			assert.Equal(t, tt.abandoned, effects.Abandoned() == 1)
		})
	}
}

func TestEffectHeldByAnotherWorkerIsLeftAlone(t *testing.T) {
	store := NewMockEffectStore(gomock.NewController(t))
	effects := []domain.SendEffect{{ID: "a", Age: 100 * time.Hour}, {ID: "b"}}
	store.EXPECT().ClaimEffects(gomock.Any(), testWorkspace, gomock.Any(), gomock.Any()).Return(effects, nil)
	store.EXPECT().ApplyEffect(gomock.Any(), testWorkspace, effects[0]).Return(domain.ErrSendLeaseLost)
	store.EXPECT().ApplyEffect(gomock.Any(), testWorkspace, effects[1]).Return(nil)
	_, err := NewEffects(store, nil, testLogger()).Run(context.Background(), testWorkspace)
	require.NoError(t, err)
}

func TestEffectsWaitWhileTheWorkspaceIsUpgraded(t *testing.T) {
	store := NewMockEffectStore(gomock.NewController(t))
	effects := []domain.SendEffect{{ID: "a", Age: 100 * time.Hour}, {ID: "b"}}
	store.EXPECT().ClaimEffects(gomock.Any(), testWorkspace, gomock.Any(), gomock.Any()).Return(effects, nil)
	store.EXPECT().ApplyEffect(gomock.Any(), testWorkspace, effects[0]).Return(domain.ErrSendingDraining)
	_, err := NewEffects(store, nil, testLogger()).Run(context.Background(), testWorkspace)
	require.ErrorIs(t, err, domain.ErrSendingDraining)
}

func TestEffectsAreAppliedTogetherUnlessOneFails(t *testing.T) {
	timeline := domain.SendEffect{ID: "a", Kind: domain.SendEffectKindTimelineEvent, Attempts: 1}
	exit := domain.SendEffect{ID: "b", Kind: domain.SendEffectKindAutomationExitOnReply}
	webhook := domain.SendEffect{ID: "c", Kind: domain.SendEffectKindOutgoingWebhook}
	run := func(effects []domain.SendEffect, expect func(*MockEffectStore)) {
		t.Helper()
		store := NewMockEffectStore(gomock.NewController(t))
		store.EXPECT().ClaimEffects(gomock.Any(), testWorkspace, gomock.Any(), gomock.Any()).Return(effects, nil)
		expect(store)
		again, err := NewEffects(store, nil, testLogger()).Run(context.Background(), testWorkspace)
		require.NoError(t, err)
		assert.Equal(t, len(effects) == effectsBatch, again, "a full batch is followed by another")
	}
	alone := func(store *MockEffectStore, effect domain.SendEffect, err error) {
		store.EXPECT().ApplyEffect(gomock.Any(), testWorkspace, effect).Return(err)
	}
	run([]domain.SendEffect{timeline, webhook}, func(store *MockEffectStore) {
		store.EXPECT().ApplyEffects(gomock.Any(), testWorkspace, []domain.SendEffect{timeline, webhook}).Return(nil)
	})
	run([]domain.SendEffect{timeline, exit, webhook}, func(store *MockEffectStore) {
		store.EXPECT().ApplyEffects(gomock.Any(), testWorkspace, []domain.SendEffect{timeline, webhook}).Return(nil)
		alone(store, exit, nil)
	})
	run([]domain.SendEffect{timeline, exit, webhook}, func(store *MockEffectStore) {
		store.EXPECT().ApplyEffects(gomock.Any(), testWorkspace, gomock.Any()).Return(errors.New("the trigger failed"))
		alone(store, timeline, errors.New("the trigger failed"))
		store.EXPECT().RetryEffect(gomock.Any(), testWorkspace, timeline, minEffectDelay).Return(nil)
		alone(store, exit, nil)
		alone(store, webhook, nil)
	})
	run([]domain.SendEffect{webhook}, func(store *MockEffectStore) { alone(store, webhook, nil) })
	run(slices.Repeat([]domain.SendEffect{webhook}, effectsBatch), func(store *MockEffectStore) {
		store.EXPECT().ApplyEffects(gomock.Any(), testWorkspace, gomock.Len(effectsBatch)).Return(nil)
	})
}
