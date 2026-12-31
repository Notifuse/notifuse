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
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/domain"
)

// recordedMigration is a migration that notes, in a shared journal, each call it
// receives, so that a test can assert the order of prechecks, updates and version stamps.
type recordedMigration struct {
	version      float64
	journal      *[]string
	reasons      map[string][]string // workspace ID -> reasons its precheck returns
	precheckErr  error
	workspaceErr error
}

func (m *recordedMigration) GetMajorVersion() float64  { return m.version }
func (m *recordedMigration) HasSystemUpdate() bool     { return false }
func (m *recordedMigration) HasWorkspaceUpdate() bool  { return true }
func (m *recordedMigration) ShouldRestartServer() bool { return false }

func (m *recordedMigration) UpdateSystem(ctx context.Context, cfg *config.Config, db DBExecutor) error {
	return nil
}

func (m *recordedMigration) UpdateWorkspace(ctx context.Context, cfg *config.Config, workspace *domain.Workspace, db DBExecutor) error {
	*m.journal = append(*m.journal, "update "+versionLabel(m.version)+" "+workspace.ID)
	return m.workspaceErr
}

// recordedPrecheckedMigration is a recordedMigration that also has a precheck.
type recordedPrecheckedMigration struct {
	recordedMigration
}

func (m *recordedPrecheckedMigration) Precheck(ctx context.Context, cfg *config.Config, systemDB DBQuerier, workspace *domain.Workspace, workspaceDB DBQuerier) ([]string, error) {
	*m.journal = append(*m.journal, "precheck "+versionLabel(m.version)+" "+workspace.ID)
	if m.precheckErr != nil {
		return nil, m.precheckErr
	}
	return m.reasons[workspace.ID], nil
}

func versionLabel(v float64) string { return fmt.Sprintf("%.0f", v) }

var workspaceColumns = []string{"id", "name", "settings", "integrations", "created_at", "updated_at"}

func workspaceRows(ids ...string) *sqlmock.Rows {
	now := time.Now()
	rows := sqlmock.NewRows(workspaceColumns)
	for _, id := range ids {
		rows.AddRow(id, id, []byte("{}"), []byte("[]"), now, now)
	}
	return rows
}

const (
	selectVersion    = "SELECT value FROM settings WHERE key = 'db_version'"
	selectWorkspaces = "SELECT id, name, settings, integrations, created_at, updated_at FROM workspaces"
	insertVersion    = `INSERT INTO settings \(key, value\) VALUES \('db_version', \$1\)`
)

// precheckManager returns a manager at code version 902 whose registry holds the given
// migrations, with the system database at version 900 once the migration lock is held.
func precheckManager(t *testing.T, registered ...MajorMigrationInterface) (*Manager, *sql.DB, sqlmock.Sqlmock, *scriptedConnector) {
	t.Helper()
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	conn := newScriptedConnector(t)
	m := NewManager(newRecordingLogger())
	m.connector = conn
	m.codeVersion = func() (float64, error) { return 902, nil }
	m.registered = func() []MajorMigrationInterface { return registered }

	expectMigrationLockGranted(mock)
	mock.ExpectQuery(selectVersion).WillReturnRows(sqlmock.NewRows([]string{"value"}).AddRow("900"))
	expectNoUnfinishedUpgrade(mock)
	return m, db, mock, conn
}

func expectVersionStamp(mock sqlmock.Sqlmock, version string) {
	mock.ExpectExec(insertVersion).WithArgs(version).WillReturnResult(sqlmock.NewResult(1, 1))
}

func TestManager_RunMigrations_RunsEveryPrecheckBeforeAnyMigration(t *testing.T) {
	var journal []string
	first := &recordedMigration{version: 901, journal: &journal}
	second := &recordedPrecheckedMigration{recordedMigration{version: 902, journal: &journal}}
	m, db, mock, conn := precheckManager(t, first, second)
	conn.script("ws1", connectorAnswer{db: emptyDB(t, true)}, connectorAnswer{db: migratableDB(t)}, connectorAnswer{db: migratableDB(t)})
	conn.script("ws2", connectorAnswer{db: emptyDB(t, true)}, connectorAnswer{db: migratableDB(t)}, connectorAnswer{db: migratableDB(t)})

	// The prechecks: a read-only transaction on the system database, rolled back.
	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta(liftIdleTimeout)).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(regexp.QuoteMeta(liftTransactionTimeout)).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(selectWorkspaces).WillReturnRows(workspaceRows("ws1", "ws2"))
	mock.ExpectRollback()
	// Migration 901, then its version; migration 902, then its version.
	mock.ExpectBegin()
	mock.ExpectQuery(selectWorkspaces).WillReturnRows(workspaceRows("ws1", "ws2"))
	mock.ExpectCommit()
	expectVersionStamp(mock, "901")
	mock.ExpectBegin()
	mock.ExpectQuery(selectWorkspaces).WillReturnRows(workspaceRows("ws1", "ws2"))
	mock.ExpectCommit()
	expectVersionStamp(mock, "902")
	mock.ExpectCommit() // the migration lock

	err := m.RunMigrations(context.Background(), emptyWorkspaceTestConfig(), db)

	require.NoError(t, err)
	assert.NoError(t, mock.ExpectationsWereMet())
	assert.Equal(t, []string{
		"precheck 902 ws1", "precheck 902 ws2",
		"update 901 ws1", "update 901 ws2",
		"update 902 ws1", "update 902 ws2",
	}, journal)
}

func TestManager_RunMigrations_PrecheckReasonsStopBeforeAnyWrite(t *testing.T) {
	var journal []string
	first := &recordedMigration{version: 901, journal: &journal}
	second := &recordedPrecheckedMigration{recordedMigration{version: 902, journal: &journal, reasons: map[string][]string{
		"ws1": {"workspace ws1: 2 external_id values are carried by several contacts"},
		"ws2": {"workspace ws2: broadcast b1 is still sending", "workspace ws2: segment s1 does not compile"},
	}}}
	m, db, mock, conn := precheckManager(t, first, second)
	conn.script("ws1", connectorAnswer{db: emptyDB(t, true)})
	conn.script("ws2", connectorAnswer{db: emptyDB(t, true)})

	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta(liftIdleTimeout)).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(regexp.QuoteMeta(liftTransactionTimeout)).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(selectWorkspaces).WillReturnRows(workspaceRows("ws1", "ws2"))
	mock.ExpectRollback()
	// Nothing else: no migration transaction, no version written (sqlmock fails an
	// unexpected statement).
	mock.ExpectRollback() // the migration lock

	err := m.RunMigrations(context.Background(), emptyWorkspaceTestConfig(), db)

	require.Error(t, err)
	var refused *PrecheckError
	require.ErrorAs(t, err, &refused)
	assert.Equal(t, []string{
		"workspace ws1: 2 external_id values are carried by several contacts",
		"workspace ws2: broadcast b1 is still sending",
		"workspace ws2: segment s1 does not compile",
	}, refused.Reasons)
	// Every reason is in the message an operator reads.
	for _, reason := range refused.Reasons {
		assert.Contains(t, err.Error(), reason)
	}
	assert.Equal(t, []string{"precheck 902 ws1", "precheck 902 ws2"}, journal)
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestManager_RunMigrations_PrecheckSkipsAnEmptyWorkspaceAndReportsAMissingDatabase(t *testing.T) {
	t.Run("an empty workspace database is not prechecked", func(t *testing.T) {
		var journal []string
		only := &recordedPrecheckedMigration{recordedMigration{version: 902, journal: &journal}}
		m, db, mock, conn := precheckManager(t, only)
		lock := newFakeNameLock(t)
		m.workspaceLock = lock.lock
		// Precheck: empty, looked at again under the name lock, still empty. Migration: the same.
		conn.script("ws1",
			connectorAnswer{db: emptyDB(t, false)}, connectorAnswer{db: emptyDB(t, false)},
			connectorAnswer{db: emptyDB(t, false)}, connectorAnswer{db: emptyDB(t, false)})
		lock.expectDatabaseExists("notifuse_ws_ws1", true)
		lock.expectDatabaseExists("notifuse_ws_ws1", true)

		mock.ExpectBegin()
		mock.ExpectExec(regexp.QuoteMeta(liftIdleTimeout)).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec(regexp.QuoteMeta(liftTransactionTimeout)).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(selectWorkspaces).WillReturnRows(workspaceRows("ws1"))
		expectRegisteredInTx(mock, "ws1", true)
		mock.ExpectRollback()
		mock.ExpectBegin()
		mock.ExpectQuery(selectWorkspaces).WillReturnRows(workspaceRows("ws1"))
		expectRegisteredInTx(mock, "ws1", true)
		mock.ExpectCommit()
		expectVersionStamp(mock, "902")
		mock.ExpectCommit() // the migration lock

		err := m.RunMigrations(context.Background(), emptyWorkspaceTestConfig(), db)

		require.NoError(t, err)
		assert.Empty(t, journal)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("a missing workspace database is an error, before any write", func(t *testing.T) {
		var journal []string
		only := &recordedPrecheckedMigration{recordedMigration{version: 902, journal: &journal}}
		m, db, mock, conn := precheckManager(t, only)
		lock := newFakeNameLock(t)
		m.workspaceLock = lock.lock
		conn.script("ws1", connectorAnswer{err: missingDatabase})
		lock.expectDatabaseExists("notifuse_ws_ws1", false)

		mock.ExpectBegin()
		mock.ExpectExec(regexp.QuoteMeta(liftIdleTimeout)).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec(regexp.QuoteMeta(liftTransactionTimeout)).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(selectWorkspaces).WillReturnRows(workspaceRows("ws1"))
		expectRegisteredInTx(mock, "ws1", true)
		mock.ExpectRollback()
		mock.ExpectRollback() // the migration lock

		err := m.RunMigrations(context.Background(), emptyWorkspaceTestConfig(), db)

		require.Error(t, err)
		assert.Contains(t, err.Error(), "notifuse_ws_ws1")
		assert.Empty(t, journal)
		assert.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestManager_RunMigrations_PrecheckErrorStopsTheRun(t *testing.T) {
	var journal []string
	only := &recordedPrecheckedMigration{recordedMigration{version: 902, journal: &journal, precheckErr: errors.New("relation contacts does not exist")}}
	m, db, mock, conn := precheckManager(t, only)
	conn.script("ws1", connectorAnswer{db: emptyDB(t, true)})

	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta(liftIdleTimeout)).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(regexp.QuoteMeta(liftTransactionTimeout)).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(selectWorkspaces).WillReturnRows(workspaceRows("ws1"))
	mock.ExpectRollback()
	mock.ExpectRollback() // the migration lock

	err := m.RunMigrations(context.Background(), emptyWorkspaceTestConfig(), db)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "precheck of migration 902 failed for workspace ws1")
	assert.Contains(t, err.Error(), "relation contacts does not exist")
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestManager_RunMigrations_NoPrecheckerOpensNoPrecheckTransaction(t *testing.T) {
	var journal []string
	only := &recordedMigration{version: 902, journal: &journal}
	m, db, mock, conn := precheckManager(t, only)
	conn.script("ws1", connectorAnswer{db: migratableDB(t)})

	mock.ExpectBegin()
	mock.ExpectQuery(selectWorkspaces).WillReturnRows(workspaceRows("ws1"))
	mock.ExpectCommit()
	expectVersionStamp(mock, "902")
	mock.ExpectCommit() // the migration lock

	require.NoError(t, m.RunMigrations(context.Background(), emptyWorkspaceTestConfig(), db))
	assert.Equal(t, []string{"update 902 ws1"}, journal)
	assert.NoError(t, mock.ExpectationsWereMet())
}

// A run from 900 to 902 that stops in 902 must leave the database at 901, so that the
// next start runs 902 alone: 901 is never run again on workspaces it already converted.
func TestManager_RunMigrations_StampsTheVersionAfterEachMigration(t *testing.T) {
	t.Run("a failure in the second migration leaves the first one's version", func(t *testing.T) {
		var journal []string
		first := &recordedMigration{version: 901, journal: &journal}
		second := &recordedMigration{version: 902, journal: &journal, workspaceErr: errors.New("lock timeout")}
		m, db, mock, conn := precheckManager(t, first, second)
		conn.script("ws1", connectorAnswer{db: migratableDB(t)}, connectorAnswer{db: failedMigrationDB(t)})

		mock.ExpectBegin()
		mock.ExpectQuery(selectWorkspaces).WillReturnRows(workspaceRows("ws1"))
		mock.ExpectCommit()
		expectVersionStamp(mock, "901")
		mock.ExpectBegin()
		mock.ExpectQuery(selectWorkspaces).WillReturnRows(workspaceRows("ws1"))
		mock.ExpectRollback()
		mock.ExpectRollback() // the migration lock

		err := m.RunMigrations(context.Background(), emptyWorkspaceTestConfig(), db)

		require.Error(t, err)
		assert.Contains(t, err.Error(), "migration failed for version 902")
		assert.Contains(t, err.Error(), "lock timeout")
		assert.Equal(t, []string{"update 901 ws1", "update 902 ws1"}, journal)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("a version write that fails stops the run before the next migration", func(t *testing.T) {
		var journal []string
		first := &recordedMigration{version: 901, journal: &journal}
		second := &recordedMigration{version: 902, journal: &journal}
		m, db, mock, conn := precheckManager(t, first, second)
		conn.script("ws1", connectorAnswer{db: migratableDB(t)})

		mock.ExpectBegin()
		mock.ExpectQuery(selectWorkspaces).WillReturnRows(workspaceRows("ws1"))
		mock.ExpectCommit()
		mock.ExpectExec(insertVersion).WithArgs("901").WillReturnError(errors.New("connection reset"))
		mock.ExpectRollback() // the migration lock

		err := m.RunMigrations(context.Background(), emptyWorkspaceTestConfig(), db)

		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to record database version 901")
		assert.Equal(t, []string{"update 901 ws1"}, journal)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("a code version above the last migration is stamped at the end", func(t *testing.T) {
		var journal []string
		only := &recordedMigration{version: 901, journal: &journal}
		m, db, mock, conn := precheckManager(t, only)
		conn.script("ws1", connectorAnswer{db: migratableDB(t)})

		mock.ExpectBegin()
		mock.ExpectQuery(selectWorkspaces).WillReturnRows(workspaceRows("ws1"))
		mock.ExpectCommit()
		expectVersionStamp(mock, "901")
		expectVersionStamp(mock, "902")
		mock.ExpectCommit() // the migration lock

		require.NoError(t, m.RunMigrations(context.Background(), emptyWorkspaceTestConfig(), db))
		assert.NoError(t, mock.ExpectationsWereMet())
	})
}

// migratableDB is a workspace database that holds tables and expects one migration
// transaction, committed.
func migratableDB(t *testing.T) *sql.DB {
	t.Helper()
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	expectWorkspaceHoldsTables(mock, true)
	mock.ExpectBegin()
	mock.ExpectCommit()
	mock.ExpectClose()
	t.Cleanup(func() { assert.NoError(t, mock.ExpectationsWereMet()) })
	return db
}

// failedMigrationDB is a workspace database whose migration transaction is rolled back.
func failedMigrationDB(t *testing.T) *sql.DB {
	t.Helper()
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	expectWorkspaceHoldsTables(mock, true)
	mock.ExpectBegin()
	mock.ExpectRollback()
	mock.ExpectClose()
	t.Cleanup(func() { assert.NoError(t, mock.ExpectationsWereMet()) })
	return db
}
