package migrations

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/pkg/logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The dispatch window (currentDBVersion, codeVersion] is the safety core of
// the migration system: selecting one version too many replays DDL, one too
// few silently skips schema. These tests drive RunMigrations at the window
// edge of 46.0 (db one version behind => exactly v46 is selected) with a fake
// workspace connector. v47 runs in steps of its own: staged_test.go covers them.

type fakeWorkspaceConnector struct {
	db  *sql.DB
	err error
}

func (f fakeWorkspaceConnector) connectToWorkspace(ctx context.Context, cfg *config.DatabaseConfig, workspaceID string) (*sql.DB, error) {
	return f.db, f.err
}

func managerOneVersionBehind(t *testing.T) (*Manager, sqlmock.Sqlmock, *sql.DB, float64) {
	t.Helper()
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	const target = 46.0
	expectMigrationLockGranted(mock)
	mock.ExpectQuery("SELECT value FROM settings WHERE key = 'db_version'").
		WillReturnRows(sqlmock.NewRows([]string{"value"}).AddRow(fmt.Sprintf("%.0f", target-1)))
	expectNoUnfinishedUpgrade(mock)
	return NewManager(logger.NewLoggerWithLevel("disabled"), WithRelease(target, &V46Migration{})), mock, db, target
}

// expectV46Precheck expects the precheck of v46 on an
// installation where it finds no workspace to check: a read-only transaction, the list of
// workspaces, a rollback. What it does with a workspace is tested with the manager's own
// precheck tests and with v46's.
func expectV46Precheck(t *testing.T, mock sqlmock.Sqlmock) {
	t.Helper()
	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta(liftIdleTimeout)).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(regexp.QuoteMeta(liftTransactionTimeout)).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery("FROM workspaces").WillReturnRows(
		sqlmock.NewRows([]string{"id", "name", "settings", "integrations", "created_at", "updated_at"}))
	mock.ExpectRollback()
}

// expectV46SystemUpdate expects the system update of v46: its contact identity part.
func expectV46SystemUpdate(t *testing.T, mock sqlmock.Sqlmock) {
	t.Helper()
	for _, statement := range contactIdentitySystemV46Statements() {
		mock.ExpectExec(regexp.QuoteMeta(statement)).WillReturnResult(sqlmock.NewResult(0, 0))
	}
}

func TestManager_RunMigrations_WindowFailures(t *testing.T) {
	ctx := context.Background()
	cfg := &config.Config{}

	t.Run("workspace listing failure names the migration version", func(t *testing.T) {
		manager, mock, db, migrationVersion := managerOneVersionBehind(t)
		sentinel := errors.New("workspaces table gone")
		expectV46Precheck(t, mock)
		mock.ExpectBegin()
		expectV46SystemUpdate(t, mock)
		mock.ExpectQuery("FROM workspaces").WillReturnError(sentinel)
		mock.ExpectRollback()
		mock.ExpectRollback() // the migration lock

		err := manager.RunMigrations(ctx, cfg, db)
		require.ErrorContains(t, err, fmt.Sprintf("migration failed for version %.0f:", migrationVersion))
		require.ErrorContains(t, err, "failed to get workspaces:")
		assert.ErrorIs(t, err, sentinel)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("workspace connection failure names the workspace", func(t *testing.T) {
		manager, mock, db, _ := managerOneVersionBehind(t)
		sentinel := errors.New("workspace db unreachable")
		manager.connector = fakeWorkspaceConnector{err: sentinel}

		expectV46Precheck(t, mock)
		mock.ExpectBegin()
		expectV46SystemUpdate(t, mock)
		mock.ExpectQuery("FROM workspaces").WillReturnRows(
			sqlmock.NewRows([]string{"id", "name", "settings", "integrations", "created_at", "updated_at"}).
				AddRow("ws-1", "Demo", []byte("{}"), []byte("[]"), time.Now(), time.Now()))
		mock.ExpectRollback()
		mock.ExpectRollback() // the migration lock

		err := manager.RunMigrations(ctx, cfg, db)
		require.ErrorContains(t, err, "failed to connect to workspace database ws-1:")
		assert.ErrorIs(t, err, sentinel)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("a failing workspace migration rolls back and names both", func(t *testing.T) {
		manager, mock, db, migrationVersion := managerOneVersionBehind(t)

		wsDB, wsMock, err := sqlmock.New()
		require.NoError(t, err)
		manager.connector = fakeWorkspaceConnector{db: wsDB}

		expectV46Precheck(t, mock)
		mock.ExpectBegin()
		expectV46SystemUpdate(t, mock)
		mock.ExpectQuery("FROM workspaces").WillReturnRows(
			sqlmock.NewRows([]string{"id", "name", "settings", "integrations", "created_at", "updated_at"}).
				AddRow("ws-1", "Demo", []byte("{}"), []byte("[]"), time.Now(), time.Now()))
		mock.ExpectRollback()

		sentinel := errors.New("cannot replace function")
		expectWorkspaceHoldsTables(wsMock, true)
		wsMock.ExpectBegin()
		expectV46RunStart(wsMock, v46ConvertedShape)
		expectLegacyAutomationCheck(wsMock)
		expectCompaniesWorkspaceV46(wsMock)
		wsMock.ExpectExec(regexp.QuoteMeta(templateWebhooksWorkspaceV46Statements()[0])).WillReturnError(sentinel)
		wsMock.ExpectRollback()
		mock.ExpectRollback() // the migration lock

		err = manager.RunMigrations(ctx, cfg, db)
		require.ErrorContains(t, err, fmt.Sprintf("migration failed for version %.0f:", migrationVersion))
		require.ErrorContains(t, err, "workspace migration failed for workspace ws-1:")
		require.ErrorContains(t, err, "template webhooks (v46):")
		assert.ErrorIs(t, err, sentinel)
		require.NoError(t, mock.ExpectationsWereMet())
		require.NoError(t, wsMock.ExpectationsWereMet())
	})
}
