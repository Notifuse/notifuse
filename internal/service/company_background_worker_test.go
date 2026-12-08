package service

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
	pkgmocks "github.com/Notifuse/notifuse/pkg/mocks"
)

func newTestCompanyBackgroundWorker(t *testing.T) (*CompanyBackgroundWorker, *mocks.MockCompanyBackgroundRepository, *pkgmocks.MockLogger) {
	ctrl := gomock.NewController(t)
	repo := mocks.NewMockCompanyBackgroundRepository(ctrl)
	log := pkgmocks.NewMockLogger(ctrl)
	log.EXPECT().WithFields(gomock.Any()).Return(log).AnyTimes()
	return NewCompanyBackgroundWorker(repo, log, 0), repo, log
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
		log.EXPECT().Info(gomock.Any())
		repo.EXPECT().RunCompanyDeletionAttempt(gomock.Any(), "ws", nil, nil, gomock.Any()).
			DoAndReturn(func(ctx context.Context, _ string, _ *domain.CompanyDeletionCursor, _ []string, _ time.Duration) (domain.CompanyDeletionAttempt, error) {
				deadline, _ := ctx.Deadline()
				assert.Less(t, time.Until(deadline), 600*time.Millisecond)
				<-ctx.Done()
				return domain.CompanyDeletionAttempt{Outcome: domain.CompanyBackgroundAbandoned}, ctx.Err()
			})
		assert.Equal(t, domain.CompanyBackgroundAbandoned, w.Attempt(ctx, w.NewPass("ws"), time.Now().Add(500*time.Millisecond)))
		assert.Equal(t, domain.CompanyBackgroundAbandoned, w.Attempt(ctx, w.NewPass("ws"), time.Now().Add(50*time.Millisecond)))
	})
}
