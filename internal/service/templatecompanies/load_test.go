package templatecompanies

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

func setClock(t *testing.T, at time.Time) {
	t.Helper()
	previous := now
	now = func() time.Time { return at }
	t.Cleanup(func() { now = previous })
}

func newLogger(t *testing.T) *pkgmocks.MockLogger {
	l := pkgmocks.NewMockLogger(gomock.NewController(t))
	l.EXPECT().WithField(gomock.Any(), gomock.Any()).Return(l).AnyTimes()
	l.EXPECT().WithFields(gomock.Any()).Return(l).AnyTimes()
	return l
}

// Requirements: SEND-113.
func TestLoad(t *testing.T) {
	at := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	companies := map[string][]domain.TemplateCompany{"c1": {{ID: "co1", Name: "Acme"}}}

	t.Run("no contact: no read, no fallback", func(t *testing.T) {
		reader := mocks.NewMockTemplateCompanyReader(gomock.NewController(t))
		got, fallback := Load(context.Background(), reader, newLogger(t), "ws", nil, time.Time{}, false)
		assert.Nil(t, got)
		assert.False(t, fallback)
	})

	t.Run("no reader: no read, no fallback", func(t *testing.T) {
		got, fallback := Load(context.Background(), nil, newLogger(t), "ws", []string{"c1"}, time.Time{}, false)
		assert.Nil(t, got)
		assert.False(t, fallback)
	})

	t.Run("budget skipped: no read, fallback and a warning", func(t *testing.T) {
		setClock(t, at)
		reader := mocks.NewMockTemplateCompanyReader(gomock.NewController(t))
		log := newLogger(t)
		log.EXPECT().Warn(gomock.Any()).Times(1)
		got, fallback := Load(context.Background(), reader, log, "ws", []string{"c1"}, at.Add(399*time.Millisecond), true)
		assert.Nil(t, got)
		assert.True(t, fallback)
	})

	t.Run("read error: fallback, empty result and a warning", func(t *testing.T) {
		setClock(t, at)
		reader := mocks.NewMockTemplateCompanyReader(gomock.NewController(t))
		reader.EXPECT().GetTemplateCompanies(gomock.Any(), "ws", []string{"c1"}).Return(nil, errors.New("boom"))
		log := newLogger(t)
		log.EXPECT().Warn(gomock.Any()).Times(1)
		got, fallback := Load(context.Background(), reader, log, "ws", []string{"c1"}, at.Add(time.Minute), true)
		assert.Empty(t, got)
		assert.True(t, fallback)
	})

	t.Run("read past its budget: returns within the budget with a fallback", func(t *testing.T) {
		// The real clock: the reader waits for its context.
		reader := mocks.NewMockTemplateCompanyReader(gomock.NewController(t))
		reader.EXPECT().GetTemplateCompanies(gomock.Any(), "ws", []string{"c1"}).DoAndReturn(
			func(ctx context.Context, _ string, _ []string) (map[string][]domain.TemplateCompany, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			})
		log := newLogger(t)
		log.EXPECT().Warn(gomock.Any()).Times(1)
		start := time.Now()
		got, fallback := Load(context.Background(), reader, log, "ws", []string{"c1"}, start.Add(800*time.Millisecond), true)
		elapsed := time.Since(start)
		assert.Empty(t, got)
		assert.True(t, fallback)
		assert.GreaterOrEqual(t, elapsed, 190*time.Millisecond)
		assert.Less(t, elapsed, 600*time.Millisecond, "the read is cut at a quarter of the remaining time")
	})

	t.Run("success: companies, no fallback, the reader's deadline is now plus the budget", func(t *testing.T) {
		setClock(t, at)
		reader := mocks.NewMockTemplateCompanyReader(gomock.NewController(t))
		before := time.Now()
		reader.EXPECT().GetTemplateCompanies(gomock.Any(), "ws", []string{"c1"}).DoAndReturn(
			func(ctx context.Context, _ string, _ []string) (map[string][]domain.TemplateCompany, error) {
				d, ok := ctx.Deadline()
				require.True(t, ok)
				// The budget is 1 s (4 s left on the injected clock); the context runs on the
				// real clock from the call.
				assert.WithinDuration(t, before.Add(time.Second), d, 200*time.Millisecond)
				return companies, nil
			})
		got, fallback := Load(context.Background(), reader, newLogger(t), "ws", []string{"c1"}, at.Add(4*time.Second), true)
		assert.Equal(t, companies, got)
		assert.False(t, fallback)
	})

	t.Run("no deadline: a 2 s budget", func(t *testing.T) {
		reader := mocks.NewMockTemplateCompanyReader(gomock.NewController(t))
		before := time.Now()
		reader.EXPECT().GetTemplateCompanies(gomock.Any(), "ws", []string{"c1"}).DoAndReturn(
			func(ctx context.Context, _ string, _ []string) (map[string][]domain.TemplateCompany, error) {
				d, ok := ctx.Deadline()
				require.True(t, ok)
				assert.WithinDuration(t, before.Add(2*time.Second), d, 200*time.Millisecond)
				return companies, nil
			})
		_, fallback := Load(context.Background(), reader, newLogger(t), "ws", []string{"c1"}, time.Time{}, false)
		assert.False(t, fallback)
	})
}
