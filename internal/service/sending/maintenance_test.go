package sending

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/Notifuse/notifuse/internal/domain"
)

// purgeCall is what a fake store answers to one slice.
type purgeCall struct {
	more bool
	err  error
}

// fakePurgeStore answers the slices of each table in their order, then that nothing is left.
type fakePurgeStore struct {
	answers map[domain.SendPurge][]purgeCall
	calls   []domain.SendPurge
	during  func()
}

var _ MaintenanceStore = (*fakePurgeStore)(nil)

func (s *fakePurgeStore) Purge(_ context.Context, _ string, purge domain.SendPurge, _ int) (int64, bool, error) {
	s.calls = append(s.calls, purge)
	if s.during != nil {
		s.during()
	}
	if len(s.answers[purge]) == 0 {
		return 0, false, nil
	}
	answer := s.answers[purge][0]
	s.answers[purge] = s.answers[purge][1:]
	return 0, answer.more, answer.err
}

func (s *fakePurgeStore) take() []domain.SendPurge {
	calls := s.calls
	s.calls = nil
	return calls
}

// Requirements: SEND-105.
func TestMaintenancePurgesEveryTableOnceAnInterval(t *testing.T) {
	store := &fakePurgeStore{answers: map[domain.SendPurge][]purgeCall{domain.SendPurges[1]: {{more: true}, {more: true}}}}
	maintenance := NewMaintenance(store, testLogger(), MaintenanceConfig{Interval: 50 * time.Millisecond, Budget: time.Minute})
	maintenance.Run(context.Background(), "a")
	want := append([]domain.SendPurge{domain.SendPurges[0], domain.SendPurges[1], domain.SendPurges[1]}, domain.SendPurges[1:]...)
	assert.Equal(t, want, store.take(), "a table is purged until nothing is left")
	maintenance.Run(context.Background(), "a")
	assert.Empty(t, store.take(), "the workspace is left alone")
	maintenance.Run(context.Background(), "b")
	assert.Equal(t, domain.SendPurges, store.take(), "another one is not")
	time.Sleep(60 * time.Millisecond)
	maintenance.Run(context.Background(), "a")
	assert.Equal(t, domain.SendPurges, store.take())
}

func TestLargeTableDoesNotHoldTheOthers(t *testing.T) {
	first := domain.SendPurges[0]
	store := &fakePurgeStore{answers: map[domain.SendPurge][]purgeCall{first: {{more: true}, {more: true}}}}
	maintenance := NewMaintenance(store, testLogger(), MaintenanceConfig{Budget: time.Nanosecond})
	var calls []domain.SendPurge
	for range len(domain.SendPurges) + 2 {
		maintenance.Run(context.Background(), "a")
		run := store.take()
		assert.Len(t, run, 1, "the budget is over after one slice")
		calls = append(calls, run...)
	}
	want := append(append([]domain.SendPurge{first}, domain.SendPurges[1:]...), first, first)
	assert.Equal(t, want, calls)
	maintenance.Run(context.Background(), "a")
	assert.Empty(t, store.take(), "the pass is over")
}

// A table that never ends does not keep the others from their next turn.
func TestTableThatNeverEndsLeavesTheOthersTheirTurn(t *testing.T) {
	endless, other := domain.SendPurges[1], domain.SendPurges[0]
	store := &fakePurgeStore{answers: map[domain.SendPurge][]purgeCall{endless: slices.Repeat([]purgeCall{{more: true}}, 1000)}}
	maintenance := NewMaintenance(store, testLogger(), MaintenanceConfig{Interval: 20 * time.Millisecond, Budget: time.Nanosecond})
	turns := 0
	for start := time.Now(); turns < 3 && time.Since(start) < 5*time.Second; time.Sleep(time.Millisecond) {
		maintenance.Run(context.Background(), "a")
		for _, purge := range store.take() {
			if purge == other {
				turns++
			}
		}
	}
	assert.Equal(t, 3, turns)
	assert.NotEmpty(t, store.answers[endless], "it never ended")
}

func TestTableThatFailsWaitsForTheNextPass(t *testing.T) {
	store := &fakePurgeStore{answers: map[domain.SendPurge][]purgeCall{domain.SendPurges[0]: {{more: true, err: nil}, {err: errors.New("lock timeout")}}}}
	maintenance := NewMaintenance(store, testLogger(), MaintenanceConfig{Budget: time.Minute})
	maintenance.Run(context.Background(), "a")
	assert.Equal(t, append([]domain.SendPurge{domain.SendPurges[0]}, domain.SendPurges...), store.take())
	maintenance.Run(context.Background(), "a")
	assert.Empty(t, store.take())
}

func TestUpgradeOrStopLeavesThePurgeWhereItIs(t *testing.T) {
	t.Run("upgrade", func(t *testing.T) {
		store := &fakePurgeStore{answers: map[domain.SendPurge][]purgeCall{domain.SendPurges[2]: {{err: domain.ErrSendingDraining}}}}
		maintenance := NewMaintenance(store, testLogger(), MaintenanceConfig{Budget: time.Minute})
		maintenance.Run(context.Background(), "a")
		assert.Equal(t, domain.SendPurges[:3], store.take())
		maintenance.Run(context.Background(), "a")
		assert.Equal(t, domain.SendPurges[2:], store.take())
	})
	t.Run("stop", func(t *testing.T) {
		ctx, stop := context.WithCancel(context.Background())
		store := &fakePurgeStore{during: stop}
		maintenance := NewMaintenance(store, testLogger(), MaintenanceConfig{Budget: time.Minute})
		maintenance.Run(ctx, "a")
		assert.Equal(t, domain.SendPurges[:1], store.take())
		store.during = nil
		maintenance.Run(context.Background(), "a")
		assert.Equal(t, domain.SendPurges, store.take())
	})
}

// Requirements: SEND-105.
func TestTablesArePurgedEveryHour(t *testing.T) {
	assert.Equal(t, time.Hour, MaintenanceConfig{}.withDefaults().Interval)
}
