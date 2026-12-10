package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/golang/mock/gomock"
	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	pkgmocks "github.com/Notifuse/notifuse/pkg/mocks"
)

func newTestCompanyBackgroundWorker(t *testing.T) (*CompanyBackgroundWorker, *mocks.MockCompanyBackgroundRepository, *pkgmocks.MockLogger) {
	ctrl := gomock.NewController(t)
	repo := mocks.NewMockCompanyBackgroundRepository(ctrl)
	log := pkgmocks.NewMockLogger(ctrl)
	log.EXPECT().WithFields(gomock.Any()).Return(log).AnyTimes()
	return NewCompanyBackgroundWorker(repo, log, 0), repo, log
}

// noFanOut makes the fan-out category always empty, for the tests of the deletions alone.
func noFanOut(repo *mocks.MockCompanyBackgroundRepository) {
	repo.EXPECT().RunCompanyFanOutAttempt(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		Return(domain.CompanyFanOutAttempt{Outcome: domain.CompanyBackgroundEmpty}, nil).AnyTimes()
}

func TestCompanyBackgroundWorkerDefaults(t *testing.T) {
	w, _, _ := newTestCompanyBackgroundWorker(t)
	assert.Equal(t, DefaultCompanyBackgroundAttemptTimeout, w.attemptTimeout)
}

func TestCompanyBackgroundWorkerAttempt(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	a := &domain.CompanyDeletionCursor{DeletingAt: at, ID: "a"}
	b := &domain.CompanyDeletionCursor{DeletingAt: at, ID: "b"}

	t.Run("the cursor follows the company tried, per workspace, across passes", func(t *testing.T) {
		w, repo, _ := newTestCompanyBackgroundWorker(t)
		noFanOut(repo)
		gomock.InOrder(
			repo.EXPECT().RunCompanyDeletionAttempt(gomock.Any(), "ws1", nil, nil, 5*time.Second).
				DoAndReturn(func(ctx context.Context, _ string, _ *domain.CompanyDeletionCursor, _ []string, _ time.Duration) (domain.CompanyDeletionAttempt, error) {
					deadline, ok := ctx.Deadline()
					require.True(t, ok)
					assert.InDelta(t, DefaultCompanyBackgroundAttemptTimeout.Seconds(), time.Until(deadline).Seconds(), 0.2, "D bounds the attempt")
					return domain.CompanyDeletionAttempt{Outcome: domain.CompanyBackgroundDone, Tried: a}, nil
				}),
			repo.EXPECT().RunCompanyDeletionAttempt(gomock.Any(), "ws2", nil, nil, gomock.Any()).
				Return(domain.CompanyDeletionAttempt{Outcome: domain.CompanyBackgroundDone, Tried: b}, nil),
			repo.EXPECT().RunCompanyDeletionAttempt(gomock.Any(), "ws1", a, nil, gomock.Any()).
				Return(domain.CompanyDeletionAttempt{Outcome: domain.CompanyBackgroundDone, Tried: b}, nil),
		)
		latest := time.Now().Add(time.Minute)
		assert.Equal(t, domain.CompanyBackgroundDone, w.Attempt(ctx, w.NewPass("ws1"), latest))
		assert.Equal(t, domain.CompanyBackgroundDone, w.Attempt(ctx, w.NewPass("ws2"), latest))
		assert.Equal(t, domain.CompanyBackgroundDone, w.Attempt(ctx, w.NewPass("ws1"), latest), "a new pass keeps the cursor")
	})

	t.Run("an abandoned company is skipped for the rest of the pass, and the cursor moves past it", func(t *testing.T) {
		w, repo, log := newTestCompanyBackgroundWorker(t)
		noFanOut(repo)
		log.EXPECT().Error(gomock.Any())
		gomock.InOrder(
			repo.EXPECT().RunCompanyDeletionAttempt(gomock.Any(), "ws", nil, nil, gomock.Any()).
				Return(domain.CompanyDeletionAttempt{Outcome: domain.CompanyBackgroundAbandoned, Tried: a}, errors.New("deadlock")),
			repo.EXPECT().RunCompanyDeletionAttempt(gomock.Any(), "ws", a, []string{"a"}, gomock.Any()).
				Return(domain.CompanyDeletionAttempt{Outcome: domain.CompanyBackgroundEmpty}, nil),
		)
		pass := w.NewPass("ws")
		assert.Equal(t, domain.CompanyBackgroundAbandoned, w.Attempt(ctx, pass, time.Now().Add(time.Minute)))
		assert.False(t, pass.Empty())
		assert.Equal(t, domain.CompanyBackgroundEmpty, w.Attempt(ctx, pass, time.Now().Add(time.Minute)))
		assert.True(t, pass.Empty())
		assert.Equal(t, domain.CompanyBackgroundEmpty, w.Attempt(ctx, pass, time.Now().Add(time.Minute)), "an empty category is not tried again in the pass")
		pass.MarkNonEmpty()
		assert.False(t, pass.Empty())
	})

	t.Run("the deadline is cut to what remains, and too little starts nothing", func(t *testing.T) {
		w, repo, log := newTestCompanyBackgroundWorker(t)
		noFanOut(repo)
		log.EXPECT().Warn(gomock.Any())
		repo.EXPECT().RunCompanyDeletionAttempt(gomock.Any(), "ws", nil, nil, gomock.Any()).
			DoAndReturn(func(ctx context.Context, _ string, _ *domain.CompanyDeletionCursor, _ []string, _ time.Duration) (domain.CompanyDeletionAttempt, error) {
				deadline, _ := ctx.Deadline()
				assert.Less(t, time.Until(deadline), 600*time.Millisecond)
				<-ctx.Done()
				return domain.CompanyDeletionAttempt{Outcome: domain.CompanyBackgroundAbandoned}, ctx.Err()
			})
		assert.Equal(t, domain.CompanyBackgroundAbandoned, w.Attempt(ctx, w.NewPass("ws"), time.Now().Add(500*time.Millisecond)))
		assert.Equal(t, domain.CompanyBackgroundNotStarted, w.Attempt(ctx, w.NewPass("ws"), time.Now().Add(50*time.Millisecond)))
	})

	t.Run("abandons in a row of one company are counted: warnings, then errors past the threshold", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		repo := mocks.NewMockCompanyBackgroundRepository(ctrl)
		log := pkgmocks.NewMockLogger(ctrl)
		w := NewCompanyBackgroundWorker(repo, log, 0)
		noFanOut(repo)
		var logged []map[string]interface{}
		log.EXPECT().WithFields(gomock.Any()).DoAndReturn(func(fields map[string]interface{}) *pkgmocks.MockLogger {
			logged = append(logged, fields)
			return log
		}).AnyTimes()
		var levels []string
		log.EXPECT().Warn(gomock.Any()).Do(func(string) { levels = append(levels, "warn") }).AnyTimes()
		log.EXPECT().Error(gomock.Any()).Do(func(string) { levels = append(levels, "error") }).AnyTimes()

		deadline := func(ctx context.Context, _ string, _ *domain.CompanyDeletionCursor, _ []string, _ time.Duration) (domain.CompanyDeletionAttempt, error) {
			return domain.CompanyDeletionAttempt{Outcome: domain.CompanyBackgroundAbandoned, Tried: a}, context.DeadlineExceeded
		}
		repo.EXPECT().RunCompanyDeletionAttempt(gomock.Any(), "ws", gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, ws string, c *domain.CompanyDeletionCursor, s []string, d time.Duration) (domain.CompanyDeletionAttempt, error) {
				<-ctx.Done()
				return deadline(ctx, ws, c, s, d)
			}).Times(companyBackgroundAbandonErrorThreshold + 1)
		w.attemptTimeout = 150 * time.Millisecond
		for i := 0; i <= companyBackgroundAbandonErrorThreshold; i++ {
			assert.Equal(t, domain.CompanyBackgroundAbandoned, w.Attempt(ctx, w.NewPass("ws"), time.Now().Add(time.Minute)))
		}
		require.Len(t, levels, companyBackgroundAbandonErrorThreshold+1)
		for i := 0; i < companyBackgroundAbandonErrorThreshold; i++ {
			assert.Equal(t, "warn", levels[i], "abandon %d", i+1)
		}
		assert.Equal(t, "error", levels[companyBackgroundAbandonErrorThreshold])
		last := logged[len(logged)-1]
		assert.Equal(t, "a", last["company_id"])
		assert.Equal(t, companyBackgroundAbandonErrorThreshold+1, last["consecutive_abandons"])
		assert.Equal(t, "deadline", last["cause"])

		// A batch done resets the count; a deadlock is named as the cause.
		gomock.InOrder(
			repo.EXPECT().RunCompanyDeletionAttempt(gomock.Any(), "ws", gomock.Any(), gomock.Any(), gomock.Any()).
				Return(domain.CompanyDeletionAttempt{Outcome: domain.CompanyBackgroundDone, Tried: a}, nil),
			repo.EXPECT().RunCompanyDeletionAttempt(gomock.Any(), "ws", gomock.Any(), gomock.Any(), gomock.Any()).
				Return(domain.CompanyDeletionAttempt{Outcome: domain.CompanyBackgroundAbandoned, Tried: a}, &pq.Error{Code: "40P01"}),
		)
		assert.Equal(t, domain.CompanyBackgroundDone, w.Attempt(ctx, w.NewPass("ws"), time.Now().Add(time.Minute)))
		assert.Equal(t, domain.CompanyBackgroundAbandoned, w.Attempt(ctx, w.NewPass("ws"), time.Now().Add(time.Minute)))
		last = logged[len(logged)-1]
		assert.Equal(t, 1, last["consecutive_abandons"], "the count starts again after a batch done")
		assert.Equal(t, "deadlock", last["cause"])
		assert.Equal(t, "warn", levels[len(levels)-1], "an isolated abandon on deadlocks is a warning")

		// Another failure is an error at once.
		repo.EXPECT().RunCompanyDeletionAttempt(gomock.Any(), "ws", gomock.Any(), gomock.Any(), gomock.Any()).
			Return(domain.CompanyDeletionAttempt{Outcome: domain.CompanyBackgroundAbandoned, Tried: a}, &pq.Error{Code: "57014"})
		assert.Equal(t, domain.CompanyBackgroundAbandoned, w.Attempt(ctx, w.NewPass("ws"), time.Now().Add(time.Minute)))
		assert.Equal(t, "error", logged[len(logged)-1]["cause"])
		assert.Equal(t, "error", levels[len(levels)-1], "a failure other than the deadline or deadlocks stays an error")

		// Too little time left to start the end step counts as the deadline.
		repo.EXPECT().RunCompanyDeletionAttempt(gomock.Any(), "ws", gomock.Any(), gomock.Any(), gomock.Any()).
			Return(domain.CompanyDeletionAttempt{Outcome: domain.CompanyBackgroundAbandoned, Tried: a}, domain.ErrCompanyBackgroundTooLate)
		assert.Equal(t, domain.CompanyBackgroundAbandoned, w.Attempt(ctx, w.NewPass("ws"), time.Now().Add(time.Minute)))
		last = logged[len(logged)-1]
		assert.Equal(t, 3, last["consecutive_abandons"], "the deadlocks, the failure and this one")
		assert.Equal(t, "deadline", last["cause"])
		assert.Equal(t, "warn", levels[len(levels)-1])
	})
}

func TestCompanyBackgroundWorkerCategories(t *testing.T) {
	ctx := context.Background()
	latest := func() time.Time { return time.Now().Add(time.Minute) }
	at := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	companyA := "a"
	deletionDone := domain.CompanyDeletionAttempt{Outcome: domain.CompanyBackgroundDone, Tried: &domain.CompanyDeletionCursor{DeletingAt: at, ID: "d"}}

	type outcomeCase struct {
		name     string
		attempt  domain.CompanyFanOutAttempt
		err      error
		want     domain.CompanyBackgroundOutcome
		triesDel bool // the deletion category is tried in the same attempt
		empty    bool // the fan-out category is marked empty
		stopped  bool // the fan-out category is stopped for the pass
		skipped  bool // the company is skipped for the rest of the pass
		turn     companyBackgroundCategory
	}
	cases := []outcomeCase{
		{name: "done", attempt: domain.CompanyFanOutAttempt{Outcome: domain.CompanyBackgroundDone, Tried: &companyA}, want: domain.CompanyBackgroundDone, turn: companyCategoryDeletion},
		{name: "empty", attempt: domain.CompanyFanOutAttempt{Outcome: domain.CompanyBackgroundEmpty}, want: domain.CompanyBackgroundDone, triesDel: true, empty: true, turn: companyCategoryFanOut},
		{name: "abandoned with a company", attempt: domain.CompanyFanOutAttempt{Outcome: domain.CompanyBackgroundAbandoned, Tried: &companyA}, err: &pq.Error{Code: "40P01"}, want: domain.CompanyBackgroundAbandoned, skipped: true, turn: companyCategoryDeletion},
		{name: "abandoned without a company", attempt: domain.CompanyFanOutAttempt{Outcome: domain.CompanyBackgroundAbandoned}, err: errors.New("connection refused"), want: domain.CompanyBackgroundAbandoned, stopped: true, turn: companyCategoryDeletion},
		{name: "not started", attempt: domain.CompanyFanOutAttempt{Outcome: domain.CompanyBackgroundNotStarted}, err: domain.ErrCompanyBackgroundTooLate, want: domain.CompanyBackgroundNotStarted, turn: companyCategoryFanOut},
		{name: "empty string", attempt: domain.CompanyFanOutAttempt{Outcome: "", Tried: &companyA}, want: domain.CompanyBackgroundAbandoned, skipped: true, turn: companyCategoryDeletion},
		{name: "unknown", attempt: domain.CompanyFanOutAttempt{Outcome: "postponed", Tried: &companyA}, want: domain.CompanyBackgroundAbandoned, skipped: true, turn: companyCategoryDeletion},
	}
	for _, c := range cases {
		t.Run("fan-out's turn, "+c.name, func(t *testing.T) {
			w, repo, log := newTestCompanyBackgroundWorker(t)
			log.EXPECT().Warn(gomock.Any()).AnyTimes()
			log.EXPECT().Error(gomock.Any()).AnyTimes()
			w.state("ws").next = companyCategoryFanOut
			repo.EXPECT().RunCompanyFanOutAttempt(gomock.Any(), "ws", nil, nil, gomock.Any()).Return(c.attempt, c.err)
			if c.triesDel {
				repo.EXPECT().RunCompanyDeletionAttempt(gomock.Any(), "ws", nil, nil, gomock.Any()).Return(deletionDone, nil)
			}
			pass := w.NewPass("ws")
			assert.Equal(t, c.want, w.Attempt(ctx, pass, latest()))
			assert.Equal(t, c.empty, pass.empty[companyCategoryFanOut], "empty")
			assert.Equal(t, c.stopped, pass.stopped[companyCategoryFanOut], "stopped")
			if c.skipped {
				assert.Equal(t, []string{"a"}, pass.abandoned[companyCategoryFanOut])
			} else {
				assert.Empty(t, pass.abandoned[companyCategoryFanOut])
			}
			wantTurn := c.turn
			if c.triesDel {
				wantTurn = companyCategoryFanOut // the deletion was tried, so the turn passes back
			}
			assert.Equal(t, wantTurn, w.state("ws").next)
			if c.attempt.Tried != nil {
				require.NotNil(t, w.state("ws").fanOutCursor)
				assert.Equal(t, "a", *w.state("ws").fanOutCursor, "the pointer follows the company tried, whatever the outcome")
			}
		})
	}

	t.Run("the categories alternate, and an empty one gives up its turn", func(t *testing.T) {
		w, repo, _ := newTestCompanyBackgroundWorker(t)
		gomock.InOrder(
			repo.EXPECT().RunCompanyDeletionAttempt(gomock.Any(), "ws", nil, nil, gomock.Any()).Return(deletionDone, nil),
			repo.EXPECT().RunCompanyFanOutAttempt(gomock.Any(), "ws", nil, nil, gomock.Any()).
				Return(domain.CompanyFanOutAttempt{Outcome: domain.CompanyBackgroundDone, Tried: &companyA}, nil),
			repo.EXPECT().RunCompanyDeletionAttempt(gomock.Any(), "ws", deletionDone.Tried, nil, gomock.Any()).
				Return(domain.CompanyDeletionAttempt{Outcome: domain.CompanyBackgroundEmpty}, nil),
			repo.EXPECT().RunCompanyFanOutAttempt(gomock.Any(), "ws", &companyA, nil, gomock.Any()).
				Return(domain.CompanyFanOutAttempt{Outcome: domain.CompanyBackgroundDone, Tried: &companyA}, nil),
			repo.EXPECT().RunCompanyFanOutAttempt(gomock.Any(), "ws", &companyA, nil, gomock.Any()).
				Return(domain.CompanyFanOutAttempt{Outcome: domain.CompanyBackgroundEmpty}, nil),
		)
		pass := w.NewPass("ws")
		assert.Equal(t, domain.CompanyBackgroundDone, w.Attempt(ctx, pass, latest()), "deletion")
		assert.Equal(t, domain.CompanyBackgroundDone, w.Attempt(ctx, pass, latest()), "fan-out")
		assert.Equal(t, domain.CompanyBackgroundDone, w.Attempt(ctx, pass, latest()), "deletion empty, so fan-out")
		assert.False(t, pass.Empty())
		assert.Equal(t, domain.CompanyBackgroundEmpty, w.Attempt(ctx, pass, latest()), "fan-out empty too")
		assert.True(t, pass.Empty())
		assert.Equal(t, domain.CompanyBackgroundEmpty, w.Attempt(ctx, pass, latest()), "nothing tried once both are empty")
		pass.MarkNonEmpty()
		assert.False(t, pass.Empty())
	})

	t.Run("a stopped category stays stopped after the task slept", func(t *testing.T) {
		w, repo, log := newTestCompanyBackgroundWorker(t)
		log.EXPECT().Error(gomock.Any())
		repo.EXPECT().RunCompanyDeletionAttempt(gomock.Any(), "ws", nil, nil, gomock.Any()).
			Return(domain.CompanyDeletionAttempt{Outcome: domain.CompanyBackgroundAbandoned}, errors.New("connection refused"))
		repo.EXPECT().RunCompanyFanOutAttempt(gomock.Any(), "ws", nil, nil, gomock.Any()).
			Return(domain.CompanyFanOutAttempt{Outcome: domain.CompanyBackgroundEmpty}, nil)
		pass := w.NewPass("ws")
		assert.Equal(t, domain.CompanyBackgroundAbandoned, w.Attempt(ctx, pass, latest()))
		assert.Equal(t, domain.CompanyBackgroundEmpty, w.Attempt(ctx, pass, latest()))
		assert.True(t, pass.Empty())
		pass.MarkNonEmpty()
		assert.True(t, pass.stopped[companyCategoryDeletion])
		assert.False(t, pass.Empty(), "the fan-out can be tried again")
	})

	t.Run("too little time: not started, nothing tried", func(t *testing.T) {
		w, _, _ := newTestCompanyBackgroundWorker(t)
		assert.Equal(t, domain.CompanyBackgroundNotStarted, w.Attempt(ctx, w.NewPass("ws"), time.Now().Add(50*time.Millisecond)))
	})

	t.Run("abandons in a row of a fan-out are counted apart from deletions, errors past the threshold", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		repo := mocks.NewMockCompanyBackgroundRepository(ctrl)
		log := pkgmocks.NewMockLogger(ctrl)
		w := NewCompanyBackgroundWorker(repo, log, 0)
		var logged []map[string]interface{}
		log.EXPECT().WithFields(gomock.Any()).DoAndReturn(func(fields map[string]interface{}) *pkgmocks.MockLogger {
			logged = append(logged, fields)
			return log
		}).AnyTimes()
		var levels []string
		log.EXPECT().Warn(gomock.Any()).Do(func(string) { levels = append(levels, "warn") }).AnyTimes()
		log.EXPECT().Error(gomock.Any()).Do(func(string) { levels = append(levels, "error") }).AnyTimes()
		repo.EXPECT().RunCompanyDeletionAttempt(gomock.Any(), "ws", gomock.Any(), gomock.Any(), gomock.Any()).
			Return(domain.CompanyDeletionAttempt{Outcome: domain.CompanyBackgroundEmpty}, nil).AnyTimes()
		repo.EXPECT().RunCompanyFanOutAttempt(gomock.Any(), "ws", gomock.Any(), gomock.Any(), gomock.Any()).
			Return(domain.CompanyFanOutAttempt{Outcome: domain.CompanyBackgroundAbandoned, Tried: &companyA}, &pq.Error{Code: "40P01"}).
			Times(companyBackgroundAbandonErrorThreshold + 1)
		for i := 0; i <= companyBackgroundAbandonErrorThreshold; i++ {
			assert.Equal(t, domain.CompanyBackgroundAbandoned, w.Attempt(ctx, w.NewPass("ws"), latest()))
		}
		assert.Equal(t, "error", levels[len(levels)-1])
		last := logged[len(logged)-1]
		assert.Equal(t, "fan-out", last["category"])
		assert.Equal(t, companyBackgroundAbandonErrorThreshold+1, last["consecutive_abandons"])
		assert.Empty(t, w.state("ws").abandons[companyCategoryDeletion])
	})
}

func TestCompanyBackgroundWorkerWorkspacesInParallel(t *testing.T) {
	ctrl := gomock.NewController(t)
	repo := mocks.NewMockCompanyBackgroundRepository(ctrl)
	log := pkgmocks.NewMockLogger(ctrl)
	w := NewCompanyBackgroundWorker(repo, log, 0)
	company := "c"
	repo.EXPECT().RunCompanyDeletionAttempt(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		Return(domain.CompanyDeletionAttempt{Outcome: domain.CompanyBackgroundDone, Tried: &domain.CompanyDeletionCursor{ID: "d"}}, nil).AnyTimes()
	repo.EXPECT().RunCompanyFanOutAttempt(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		Return(domain.CompanyFanOutAttempt{Outcome: domain.CompanyBackgroundDone, Tried: &company}, nil).AnyTimes()

	const workspaces, attempts = 4, 20
	done := make(chan struct{})
	for i := 0; i < workspaces; i++ {
		go func(ws string) {
			defer func() { done <- struct{}{} }()
			pass := w.NewPass(ws)
			for j := 0; j < attempts; j++ {
				w.Attempt(context.Background(), pass, time.Now().Add(time.Minute))
			}
		}(string(rune('a' + i)))
	}
	for i := 0; i < workspaces; i++ {
		<-done
	}
	for i := 0; i < workspaces; i++ {
		// An even number of attempts in each workspace leaves its turn where it started.
		assert.Equal(t, companyCategoryDeletion, w.state(string(rune('a'+i))).next)
	}
}
