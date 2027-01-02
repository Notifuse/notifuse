package repository

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	"github.com/Notifuse/notifuse/internal/service"
)

// WithTransaction is a documented placeholder: workspace-scoped transactions
// must go through GetConnection, so the generic helper must keep refusing
// instead of silently running fn outside a transaction.
func TestAutomationRepository_WithTransaction_Refuses(t *testing.T) {
	_, _, repo := setupAutomationMock(t)
	called := false
	err := repo.WithTransaction(context.Background(), func(tx *sql.Tx) error {
		called = true
		return nil
	})
	require.EqualError(t, err, "use workspace-specific transactions via GetConnection")
	assert.False(t, called, "fn must not run outside a real transaction")
}

// NewAutomationRepository (the production constructor) leaves db nil, so
// getDB must resolve connections through the workspace repository.
func TestAutomationRepository_NewRoutesThroughWorkspaceRepo(t *testing.T) {
	ctrl := gomock.NewController(t)
	wsRepo := mocks.NewMockWorkspaceRepository(ctrl)
	repo := NewAutomationRepository(wsRepo, service.NewAutomationTriggerGenerator(service.NewQueryBuilder()))

	sentinel := errors.New("no pool for workspace")
	wsRepo.EXPECT().GetConnection(gomock.Any(), "ws-1").Return(nil, sentinel).Times(1)

	err := repo.IncrementAutomationStat(context.Background(), "ws-1", "auto-1", "enrolled")
	require.ErrorContains(t, err, "failed to get database connection:")
	assert.ErrorIs(t, err, sentinel)
}

func TestAutomationRepository_IncrementAutomationStat(t *testing.T) {
	ctx := context.Background()

	t.Run("invalid stat names are rejected before any SQL runs", func(t *testing.T) {
		_, mock, repo := setupAutomationMock(t)
		for _, stat := range []string{"", "opened", "ENROLLED", "enrolled; DROP TABLE automations"} {
			err := repo.IncrementAutomationStat(ctx, "ws-1", "auto-1", stat)
			require.EqualError(t, err, "invalid stat name: "+stat, "stat %q", stat)
		}
		// No expectations were set: any Exec would have failed the test, and
		// this confirms nothing was left pending either. The stat name is
		// interpolated into the query, so this whitelist is the injection guard.
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("each valid stat increments and reports success", func(t *testing.T) {
		for _, stat := range []string{"enrolled", "completed", "exited", "failed"} {
			_, mock, repo := setupAutomationMock(t)
			mock.ExpectExec(regexp.QuoteMeta("UPDATE automations")).
				WithArgs(sqlmock.AnyArg(), "auto-1", "ws-1").
				WillReturnResult(sqlmock.NewResult(0, 1))
			require.NoError(t, repo.IncrementAutomationStat(ctx, "ws-1", "auto-1", stat), "stat %s", stat)
			require.NoError(t, mock.ExpectationsWereMet())
		}
	})

	t.Run("zero rows affected means the automation does not exist", func(t *testing.T) {
		_, mock, repo := setupAutomationMock(t)
		mock.ExpectExec(regexp.QuoteMeta("UPDATE automations")).
			WillReturnResult(sqlmock.NewResult(0, 0))
		err := repo.IncrementAutomationStat(ctx, "ws-1", "ghost", "enrolled")
		require.EqualError(t, err, "automation not found: ghost")
	})

	t.Run("exec failure is wrapped", func(t *testing.T) {
		_, mock, repo := setupAutomationMock(t)
		sentinel := errors.New("connection reset")
		mock.ExpectExec(regexp.QuoteMeta("UPDATE automations")).WillReturnError(sentinel)
		err := repo.IncrementAutomationStat(ctx, "ws-1", "auto-1", "failed")
		require.ErrorContains(t, err, "failed to increment automation stat:")
		assert.ErrorIs(t, err, sentinel)
	})
}

func TestAutomationRepository_UpdateContactAutomationIfActive(t *testing.T) {
	ctx := context.Background()
	node, next := "node-1", "node-2"
	token := time.Date(2026, 12, 28, 8, 0, 0, 123456000, time.UTC)
	resumeAt := time.Date(2026, 12, 28, 9, 0, 0, 123456789, time.UTC)
	from := domain.JourneyPosition{NodeID: &node, ScheduledAt: &token}
	ca := func() *domain.ContactAutomation {
		return &domain.ContactAutomation{
			ID: "ca-1", AutomationID: "auto-1", ContactEmail: "a@example.com",
			CurrentNodeID: &next, ScheduledAt: &resumeAt,
			Status: domain.ContactAutomationStatusActive, MaxRetries: 3,
			Context: map[string]interface{}{"step": float64(2)},
		}
	}
	// The status, the node and the time are the lock: without one of them, a run that outlived
	// its claim, or that a reply interrupted, would move the journey.
	guarded := `UPDATE contact_automations\s.*WHERE id = \$10 AND status = 'active'\s+AND current_node_id IS NOT DISTINCT FROM \$11 AND scheduled_at IS NOT DISTINCT FROM \$12\s+RETURNING scheduled_at`

	t.Run("one row updated means the caller still owns the journey", func(t *testing.T) {
		_, mock, repo := setupAutomationMock(t)
		stored := resumeAt.Truncate(time.Microsecond)
		mock.ExpectQuery(guarded).
			WithArgs(&next, domain.ContactAutomationStatusActive, nil, &resumeAt, sqlmock.AnyArg(), 0, nil, nil, 3, "ca-1", &node, &token).
			WillReturnRows(sqlmock.NewRows([]string{"scheduled_at"}).AddRow(stored))
		journey := ca()
		updated, err := repo.UpdateContactAutomationIfActive(ctx, "ws-1", from, journey)
		require.NoError(t, err)
		assert.True(t, updated)
		assert.Equal(t, stored, *journey.ScheduledAt, "the next write gives the time as stored")
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("a journey that ends has no time left", func(t *testing.T) {
		_, mock, repo := setupAutomationMock(t)
		mock.ExpectQuery(guarded).WillReturnRows(sqlmock.NewRows([]string{"scheduled_at"}).AddRow(nil))
		journey := ca()
		journey.Status, journey.ScheduledAt = domain.ContactAutomationStatusCompleted, nil
		updated, err := repo.UpdateContactAutomationIfActive(ctx, "ws-1", from, journey)
		require.NoError(t, err)
		assert.True(t, updated, "an empty time is not an absent row")
		assert.Nil(t, journey.ScheduledAt)
	})

	t.Run("zero rows updated means the journey ended or was taken over, without error", func(t *testing.T) {
		// This false-without-error contract is what stops the executor from
		// resurrecting an exited journey; turning it into an error (or true)
		// would break the reply-interrupt race handling.
		_, mock, repo := setupAutomationMock(t)
		mock.ExpectQuery(guarded).WillReturnRows(sqlmock.NewRows([]string{"scheduled_at"}))
		updated, err := repo.UpdateContactAutomationIfActive(ctx, "ws-1", from, ca())
		require.NoError(t, err)
		assert.False(t, updated)
	})

	t.Run("query failure is wrapped and reports not-updated", func(t *testing.T) {
		_, mock, repo := setupAutomationMock(t)
		sentinel := errors.New("deadlock detected")
		mock.ExpectQuery(guarded).WillReturnError(sentinel)
		updated, err := repo.UpdateContactAutomationIfActive(ctx, "ws-1", from, ca())
		assert.False(t, updated)
		require.ErrorContains(t, err, "failed to update contact automation:")
		assert.ErrorIs(t, err, sentinel)
	})
}

func scheduledRow(id, email string, entered time.Time) []driver.Value {
	nodeID := "node-1"
	return []driver.Value{
		id, "auto-1", journeyContactID, email, nodeID, string(domain.ContactAutomationStatusActive),
		nil, entered, entered, []byte(`{"step":1}`), 0, nil, nil, 3,
	}
}

var scheduledCols = []string{
	"id", "automation_id", "contact_id", "contact_email", "current_node_id", "status",
	"exit_reason", "entered_at", "scheduled_at", "context", "retry_count",
	"last_error", "last_retry_at", "max_retries",
}

func TestAutomationRepository_ClaimScheduledContactAutomationsGlobal(t *testing.T) {
	ctx := context.Background()
	const lease = 5 * time.Minute
	leaseMs := lease.Milliseconds()

	newGlobalRepo := func(t *testing.T, wsRepo *mocks.MockWorkspaceRepository) (sqlmock.Sqlmock, *AutomationRepository) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		repo := &AutomationRepository{
			workspaceRepo:    wsRepo,
			db:               db,
			triggerGenerator: service.NewAutomationTriggerGenerator(service.NewQueryBuilder()),
		}
		return mock, repo
	}

	t.Run("a missing workspace repository is an explicit error", func(t *testing.T) {
		_, _, repo := setupAutomationMock(t) // db-only repo: workspaceRepo is nil
		_, err := repo.ClaimScheduledContactAutomationsGlobal(ctx, 10, lease)
		require.EqualError(t, err, "workspace repository is required for global scheduling")
	})

	t.Run("workspace list failure is wrapped", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		wsRepo := mocks.NewMockWorkspaceRepository(ctrl)
		_, repo := newGlobalRepo(t, wsRepo)
		sentinel := errors.New("cannot list workspaces")
		wsRepo.EXPECT().List(gomock.Any()).Return(nil, sentinel).Times(1)
		_, err := repo.ClaimScheduledContactAutomationsGlobal(ctx, 10, lease)
		require.ErrorContains(t, err, "failed to get workspaces:")
		assert.ErrorIs(t, err, sentinel)
	})

	t.Run("no workspaces means no work, not an error", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		wsRepo := mocks.NewMockWorkspaceRepository(ctrl)
		_, repo := newGlobalRepo(t, wsRepo)
		wsRepo.EXPECT().List(gomock.Any()).Return(nil, nil).Times(1)
		got, err := repo.ClaimScheduledContactAutomationsGlobal(ctx, 10, lease)
		require.NoError(t, err)
		assert.Nil(t, got)
	})

	t.Run("one workspace is asked for the whole batch, not one more", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		wsRepo := mocks.NewMockWorkspaceRepository(ctrl)
		mock, repo := newGlobalRepo(t, wsRepo)
		wsRepo.EXPECT().List(gomock.Any()).Return([]*domain.Workspace{{ID: "ws-a"}}, nil).Times(1)

		mock.ExpectQuery(regexp.QuoteMeta("FROM contact_automations")).
			WithArgs(50, leaseMs).
			WillReturnRows(sqlmock.NewRows(scheduledCols))

		_, err := repo.ClaimScheduledContactAutomationsGlobal(ctx, 50, lease)
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("round-robin asks each workspace only for the room left, and tags each row", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		wsRepo := mocks.NewMockWorkspaceRepository(ctrl)
		mock, repo := newGlobalRepo(t, wsRepo)
		wsRepo.EXPECT().List(gomock.Any()).Return([]*domain.Workspace{
			{ID: "ws-a"}, {ID: "ws-b"}, {ID: "ws-c"},
		}, nil).Times(1)

		// limit=3 over 3 workspaces -> a share of 3/3+1 = 2. ws-a fills 2, so ws-b is asked
		// for the 1 left and ws-c for nothing: no claimed journey is left out of the batch.
		entered := time.Now().UTC()
		mock.ExpectQuery(regexp.QuoteMeta("FROM contact_automations")).
			WithArgs(2, leaseMs).
			WillReturnRows(sqlmock.NewRows(scheduledCols).
				AddRow(scheduledRow("ca-1", "a1@example.com", entered)...).
				AddRow(scheduledRow("ca-2", "a2@example.com", entered)...))
		mock.ExpectQuery(regexp.QuoteMeta("FROM contact_automations")).
			WithArgs(1, leaseMs).
			WillReturnRows(sqlmock.NewRows(scheduledCols).
				AddRow(scheduledRow("ca-3", "b1@example.com", entered)...))

		got, err := repo.ClaimScheduledContactAutomationsGlobal(ctx, 3, lease)
		require.NoError(t, err)
		require.Len(t, got, 3)
		assert.Equal(t, "ws-a", got[0].WorkspaceID)
		assert.Equal(t, "ca-1", got[0].ID)
		assert.Equal(t, "ws-a", got[1].WorkspaceID)
		assert.Equal(t, "ws-b", got[2].WorkspaceID)
		assert.Equal(t, "ca-3", got[2].ID)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("a failing workspace is skipped and its error returned with the others' journeys", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		wsRepo := mocks.NewMockWorkspaceRepository(ctrl)
		mock, repo := newGlobalRepo(t, wsRepo)
		wsRepo.EXPECT().List(gomock.Any()).Return([]*domain.Workspace{
			{ID: "ws-bad"}, {ID: "ws-good"},
		}, nil).Times(1)

		entered := time.Now().UTC()
		mock.ExpectQuery(regexp.QuoteMeta("FROM contact_automations")).
			WillReturnError(errors.New("workspace db down"))
		mock.ExpectQuery(regexp.QuoteMeta("FROM contact_automations")).
			WillReturnRows(sqlmock.NewRows(scheduledCols).
				AddRow(scheduledRow("ca-9", "g1@example.com", entered)...))

		got, err := repo.ClaimScheduledContactAutomationsGlobal(ctx, 10, lease)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "workspace ws-bad")
		assert.Contains(t, err.Error(), "workspace db down")
		require.Len(t, got, 1, "one bad workspace must not starve the scheduler")
		assert.Equal(t, "ws-good", got[0].WorkspaceID)
		assert.Equal(t, "g1@example.com", got[0].ContactEmail)
	})
}

// ListContactAutomations builds count and data queries from the same filter:
// the status list and scheduled bound must reach both, with context decoded
// from JSONB. UpdateContactAutomationTx pins the full column set and maps a
// zero-row update to not-found.
func TestAutomationRepository_ListAndUpdateContactAutomations(t *testing.T) {
	ctx := context.Background()
	cols := []string{"id", "automation_id", "contact_id", "contact_email", "current_node_id", "status", "exit_reason", "entered_at", "scheduled_at", "context", "retry_count", "last_error", "last_retry_at", "max_retries"}
	now := time.Now().Truncate(time.Second)
	row := func(id, status string) []driver.Value {
		return []driver.Value{id, "auto-1", journeyContactID, "a@example.com", "n1", status, nil, now, nil, []byte(`{"k":1}`), int64(0), nil, nil, int64(3)}
	}

	t.Run("filter reaches both queries and rows decode", func(t *testing.T) {
		_, mock, repo := setupAutomationMock(t)
		mock.ExpectQuery(`SELECT COUNT\(\*\) FROM contact_automations WHERE`).
			WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(2))
		mock.ExpectQuery(regexp.QuoteMeta("ORDER BY entered_at DESC")).
			WillReturnRows(sqlmock.NewRows(cols).
				AddRow(row("ca-1", "active")...).
				AddRow(row("ca-2", "completed")...))

		scheduledBy := now.Add(time.Hour)
		cas, count, err := repo.ListContactAutomations(ctx, "ws-1", domain.ContactAutomationFilter{
			AutomationID: "auto-1", Status: []domain.ContactAutomationStatus{domain.ContactAutomationStatusActive},
			ScheduledBy: &scheduledBy, Limit: 10, Offset: 5,
		})
		require.NoError(t, err)
		assert.Equal(t, 2, count)
		require.Len(t, cas, 2)
		assert.Equal(t, "active", string(cas[0].Status))
		assert.Equal(t, float64(1), cas[0].Context["k"])
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("update with a nil transaction writes all mutable columns", func(t *testing.T) {
		_, mock, repo := setupAutomationMock(t)
		mock.ExpectExec(regexp.QuoteMeta(`UPDATE contact_automations SET current_node_id = $1, status = $2, exit_reason = $3, scheduled_at = $4, context = $5, retry_count = $6, last_error = $7, last_retry_at = $8, max_retries = $9 WHERE id = $10`)).
			WithArgs("n2", domain.ContactAutomationStatus("paused"), nil, nil, []byte(`{"a":2}`), 1, nil, nil, 3, "ca-9").
			WillReturnResult(sqlmock.NewResult(0, 1))
		node := "n2"
		err := repo.UpdateContactAutomationTx(ctx, nil, "ws-1", &domain.ContactAutomation{
			ID: "ca-9", CurrentNodeID: &node, Status: domain.ContactAutomationStatus("paused"),
			Context: map[string]interface{}{"a": float64(2)}, RetryCount: 1, MaxRetries: 3,
		})
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("zero-row update reports not found by id", func(t *testing.T) {
		_, mock, repo := setupAutomationMock(t)
		mock.ExpectExec(`UPDATE contact_automations`).WillReturnResult(sqlmock.NewResult(0, 0))
		err := repo.UpdateContactAutomationTx(ctx, nil, "ws-1", &domain.ContactAutomation{ID: "gone"})
		require.EqualError(t, err, "contact automation not found: gone")
		require.NoError(t, mock.ExpectationsWereMet())
	})
}
