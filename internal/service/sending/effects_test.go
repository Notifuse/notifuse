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

func TestEffectsClaimOnlyTheKindsTheyApply(t *testing.T) {
	store := NewMockEffectStore(gomock.NewController(t))
	store.EXPECT().ClaimEffects(gomock.Any(), testWorkspace, []domain.SendEffectKind{domain.SendEffectKindTimelineEvent, domain.SendEffectKindOutgoingWebhook, domain.SendEffectKindChainDownAlert}, effectsBatch).Return(nil, nil)
	again, err := NewEffects(store, nil, testLogger()).Run(context.Background(), testWorkspace)
	require.NoError(t, err)
	assert.False(t, again)
}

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
		{"three days", domain.SendEffect{Attempts: 40, Age: 72 * time.Hour}, 0, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := NewMockEffectStore(gomock.NewController(t))
			store.EXPECT().ClaimEffects(gomock.Any(), testWorkspace, gomock.Any(), gomock.Any()).Return([]domain.SendEffect{tt.effect}, nil)
			store.EXPECT().ApplyEffect(gomock.Any(), testWorkspace, tt.effect).Return(failure)
			if tt.abandoned {
				store.EXPECT().AbandonEffect(gomock.Any(), testWorkspace, tt.effect).Return(nil)
			} else {
				store.EXPECT().RetryEffect(gomock.Any(), testWorkspace, tt.effect, tt.delay).Return(nil)
			}
			effects := NewEffects(store, nil, testLogger())
			again, err := effects.Run(context.Background(), testWorkspace)
			require.NoError(t, err)
			assert.True(t, again)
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
