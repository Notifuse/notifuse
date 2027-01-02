package migrations

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/pkg/logger"
)

// stagedRecord is a staged migration that notes what it is asked, and fails where it is told.
type stagedRecord struct {
	recordedPrecheckedMigration
	failAt   string
	secondly []string // what the precheck behind Close answers
	closed   bool
	logger   logger.Logger
	closedAt time.Time
	bounded  []bool // whether each precheck had to answer in time
}

var errStage = errors.New("stage failed")

func newStagedRecord(version float64, journal *[]string) *stagedRecord {
	return &stagedRecord{recordedPrecheckedMigration: recordedPrecheckedMigration{recordedMigration{version: version, journal: journal}}}
}

func (m *stagedRecord) note(what string) error {
	*m.journal = append(*m.journal, what)
	if m.failAt == what {
		return errStage
	}
	return nil
}

func (m *stagedRecord) SetLogger(l logger.Logger) { m.logger = l }
func (m *stagedRecord) HasSystemUpdate() bool     { return true }
func (m *stagedRecord) CheckStart(context.Context, *config.Config, *sql.DB) error {
	return m.note("check")
}
func (m *stagedRecord) Reopen(context.Context, DBExecutor) error { return m.note("reopen") }
func (m *stagedRecord) UpdateSystem(context.Context, *config.Config, DBExecutor) error {
	return m.note("system")
}
func (m *stagedRecord) FinishSystem(context.Context, *config.Config, DBExecutor) error {
	return m.note("finish")
}

func (m *stagedRecord) Close(context.Context, DBExecutor) error {
	m.closed = true
	return m.note("close")
}

func (m *stagedRecord) Precheck(ctx context.Context, _ *config.Config, _ DBQuerier, workspace *domain.Workspace, _ DBQuerier) ([]string, error) {
	_, bounded := ctx.Deadline()
	m.bounded = append(m.bounded, bounded)
	if err := m.note("precheck " + workspace.ID); err != nil {
		return nil, err
	}
	if m.closed {
		return m.secondly, nil
	}
	return nil, nil
}

func (m *stagedRecord) UpdateWorkspace(_ context.Context, _ *config.Config, workspace *domain.Workspace, _ DBExecutor) error {
	return m.note("update " + workspace.ID)
}

func (m *stagedRecord) FinishWorkspace(_ context.Context, _ *config.Config, workspace *domain.Workspace, _ DBExecutor, closedAt time.Time) error {
	m.closedAt = closedAt
	return m.note("finish " + workspace.ID)
}

var _ StagedMigration = (*stagedRecord)(nil)

// tx expects a transaction of a staged migration. end is how it finishes.
func expectStagedTx(mock sqlmock.Sqlmock, end error, within ...func()) {
	mock.ExpectBegin()
	for _, set := range []string{liftIdleTimeout, liftTransactionTimeout, `SET LOCAL statement_timeout = 0`, `SET LOCAL lock_timeout = '5000ms'`} {
		mock.ExpectExec(regexp.QuoteMeta(set)).WillReturnResult(sqlmock.NewResult(0, 0))
	}
	for _, expect := range within {
		expect()
	}
	switch {
	case end == nil:
		mock.ExpectCommit()
	case errors.Is(end, errStage):
		mock.ExpectRollback()
	default:
		mock.ExpectCommit().WillReturnError(end)
	}
}

func stagedWorkspaceDB(t *testing.T, end error) *sql.DB {
	db, mock := workspaceDB(t)
	expectWorkspaceHoldsTables(mock, true)
	expectStagedTx(mock, end)
	mock.ExpectClose()
	return db
}

var stagedClosedAt = time.Date(2026, 12, 31, 18, 0, 0, 0, time.UTC)

// stagedRun is a start of version 902 whose only migration is a staged one.
type stagedRun struct {
	t         *testing.T
	mock      sqlmock.Sqlmock
	db        *sql.DB
	conn      *scriptedConnector
	manager   *Manager
	migration *stagedRecord
	journal   []string
}

func newStagedRun(t *testing.T, version, resumeFrom string) *stagedRun {
	r := &stagedRun{t: t}
	var err error
	r.db, r.mock, err = sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = r.db.Close() })
	r.conn, r.migration = newScriptedConnector(t), newStagedRecord(902, &r.journal)
	r.manager = NewManager(newRecordingLogger(), WithRelease(902, r.migration))
	r.manager.connector = r.conn
	r.manager.newToken = func() string { return "mine" }
	expectMigrationLockGranted(r.mock)
	r.mock.ExpectQuery(selectVersion).WillReturnRows(sqlmock.NewRows([]string{"value"}).AddRow(version))
	if resumeFrom == "" {
		expectNoUnfinishedUpgrade(r.mock)
	} else {
		r.unfinished(resumeFrom)
	}
	return r
}

func (r *stagedRun) unfinished(from string) {
	r.mock.ExpectQuery("FROM settings WHERE key = 'db_version_resume_from'").
		WillReturnRows(sqlmock.NewRows([]string{"value", "updated_at"}).AddRow(from, stagedClosedAt))
}

// expectLockedSetting expects a setting to be read and locked. Without a value, it is not there.
func expectLockedSetting(mock sqlmock.Sqlmock, key string, values ...string) {
	rows := sqlmock.NewRows([]string{"value"})
	for _, value := range values {
		rows.AddRow(value)
	}
	mock.ExpectQuery(`SELECT value FROM settings WHERE key = \$1 FOR UPDATE`).WithArgs(key).WillReturnRows(rows)
}

// checkedAgain expects the check behind the point of no return.
func (r *stagedRun) checkedAgain(ids ...string) func() {
	return func() {
		expectLockedSetting(r.mock, "db_version", "901")
		r.workspaces(ids...)()
	}
}

// takesOver expects a start to go on with the upgrade of another.
func (r *stagedRun) takesOver() {
	expectStagedTx(r.mock, nil, func() {
		expectLockedSetting(r.mock, "db_version_resume_from", "901 another")
		r.mock.ExpectExec(`UPDATE settings SET value = \$1 WHERE key = 'db_version_resume_from'`).WithArgs("901 mine").WillReturnResult(sqlmock.NewResult(0, 1))
	})
}

func (r *stagedRun) workspaces(ids ...string) func() {
	return func() { r.mock.ExpectQuery(selectWorkspaces).WillReturnRows(workspaceRows(ids...)) }
}

func (r *stagedRun) firstCheck(ids ...string) {
	r.mock.ExpectBegin()
	r.mock.ExpectExec(regexp.QuoteMeta(liftIdleTimeout)).WillReturnResult(sqlmock.NewResult(0, 0))
	r.mock.ExpectExec(regexp.QuoteMeta(liftTransactionTimeout)).WillReturnResult(sqlmock.NewResult(0, 0))
	r.workspaces(ids...)()
	r.mock.ExpectRollback()
}

func (r *stagedRun) marks() {
	r.mock.ExpectExec("INSERT INTO settings").WithArgs("db_version", "902").WillReturnResult(sqlmock.NewResult(0, 1))
	r.mock.ExpectExec("INSERT INTO settings").WithArgs("db_version_resume_from", "901 mine").WillReturnResult(sqlmock.NewResult(0, 1))
}

func (r *stagedRun) unmarks() {
	expectLockedSetting(r.mock, "db_version", "902")
	expectLockedSetting(r.mock, "db_version_resume_from", "901 mine")
	r.mock.ExpectExec("UPDATE settings SET value = \\$1").WithArgs("901").WillReturnResult(sqlmock.NewResult(0, 1))
	r.clears()
}

func (r *stagedRun) clears() {
	r.mock.ExpectExec("DELETE FROM settings WHERE key = 'db_version_resume_from'").WillReturnResult(sqlmock.NewResult(0, 1))
}

// ends expects the upgrade to end, under the mark of this start.
func (r *stagedRun) ends() {
	expectLockedSetting(r.mock, "db_version_resume_from", "901 mine")
	r.clears()
}

func (r *stagedRun) run() error {
	err := r.manager.RunMigrations(context.Background(), emptyWorkspaceTestConfig(), r.db)
	require.NoError(r.t, r.mock.ExpectationsWereMet())
	return err
}

func TestStagedMigrationRunsItsStagesInOrder(t *testing.T) {
	r := newStagedRun(t, "901", "")
	r.conn.script("a", connectorAnswer{db: emptyDB(t, true)}, connectorAnswer{db: emptyDB(t, true)}, connectorAnswer{db: stagedWorkspaceDB(t, nil)}, connectorAnswer{db: stagedWorkspaceDB(t, nil)})
	r.conn.script("late", connectorAnswer{db: stagedWorkspaceDB(t, nil)})
	r.firstCheck("a")
	expectStagedTx(r.mock, nil, r.checkedAgain("a"), r.marks)
	r.unfinished("901")
	expectStagedTx(r.mock, nil) // the system database
	r.workspaces("a")()
	r.workspaces("a", "late")()
	expectStagedTx(r.mock, nil, r.ends)
	r.mock.ExpectCommit() // the migration lock

	require.NoError(t, r.run())
	assert.Equal(t, []string{"check", "precheck a", "close", "precheck a", "system", "update a",
		"update a", "finish a", "update late", "finish late", "finish"}, r.journal)
	assert.Equal(t, stagedClosedAt, r.migration.closedAt)
	assert.NotNil(t, r.migration.logger)
	assert.Equal(t, []bool{false, true}, r.migration.bounded, "a check that holds the previous version back is bounded")
}

func TestStagedMigrationRefusedBehindItsPointOfNoReturnChangesNothing(t *testing.T) {
	r := newStagedRun(t, "901", "")
	r.migration.secondly = []string{"a broadcast started"}
	r.conn.script("a", connectorAnswer{db: emptyDB(t, true)}, connectorAnswer{db: emptyDB(t, true)})
	r.firstCheck("a")
	expectStagedTx(r.mock, errStage, r.checkedAgain("a"))
	r.mock.ExpectRollback() // the migration lock

	err := r.run()
	var refused *PrecheckError
	require.ErrorAs(t, err, &refused)
	assert.Equal(t, []string{"a broadcast started"}, refused.Reasons)
	assert.ErrorContains(t, err, "nothing was changed")
	assert.Equal(t, []string{"check", "precheck a", "close", "precheck a"}, r.journal)
}

func TestStagedMigrationThatCannotStartChecksNothingElse(t *testing.T) {
	r := newStagedRun(t, "901", "")
	r.migration.failAt = "check"
	r.mock.ExpectRollback()

	assert.ErrorContains(t, r.run(), "the upgrade to version 902 cannot start, and nothing was changed: stage failed")
	assert.Equal(t, []string{"check"}, r.journal)
}

// Until the commit of a workspace is tried, nothing is converted: the previous version may start again.
func TestStagedMigrationThatFailsBeforeAnyCommitGoesBack(t *testing.T) {
	lost := errors.New("connection lost")
	tests := map[string]func(*stagedRun){
		"the commit of the point of no return": func(r *stagedRun) {
			expectStagedTx(r.mock, lost, r.checkedAgain("a"), r.marks)
		},
		"the system database": func(r *stagedRun) {
			r.migration.failAt = "system"
			expectStagedTx(r.mock, nil, r.checkedAgain("a"), r.marks)
			r.unfinished("901")
			expectStagedTx(r.mock, errStage)
		},
		"the first workspace": func(r *stagedRun) {
			r.migration.failAt = "update a"
			expectStagedTx(r.mock, nil, r.checkedAgain("a"), r.marks)
			r.unfinished("901")
			expectStagedTx(r.mock, nil)
			r.workspaces("a")()
			r.conn.script("a", connectorAnswer{db: stagedWorkspaceDB(t, errStage)})
		},
	}
	for name, script := range tests {
		t.Run(name, func(t *testing.T) {
			r := newStagedRun(t, "901", "")
			r.conn.script("a", connectorAnswer{db: emptyDB(t, true)}, connectorAnswer{db: emptyDB(t, true)})
			r.firstCheck("a")
			script(r)
			expectStagedTx(r.mock, nil, r.unmarks)
			r.mock.ExpectRollback()

			err := r.run()
			assert.ErrorContains(t, err, "No workspace was converted: the database is at version 901, which can start again")
			assert.Equal(t, "reopen", r.journal[len(r.journal)-1])
		})
	}
}

func TestStagedMigrationThatCannotGoBackSaysSo(t *testing.T) {
	r := newStagedRun(t, "901", "")
	r.migration.failAt = "system"
	r.firstCheck()
	expectStagedTx(r.mock, nil, r.checkedAgain(), r.marks)
	r.unfinished("901")
	expectStagedTx(r.mock, errStage)
	r.mock.ExpectBegin().WillReturnError(errors.New("connection lost"))
	r.mock.ExpectRollback()

	err := r.run()
	assert.ErrorIs(t, err, errStage)
	assert.ErrorContains(t, err, "failed to go back to version 901")
	assert.ErrorContains(t, err, "start this version again to finish it")
}

// A start that lost the migration lock takes nothing back once another went on with its upgrade.
func TestStagedMigrationTakenOverIsNotTakenBack(t *testing.T) {
	const from, mark = "db_version", "db_version_resume_from"
	for name, found := range map[string]func(*stagedRun){
		"another goes on": func(r *stagedRun) {
			expectLockedSetting(r.mock, from, "902")
			expectLockedSetting(r.mock, mark, "901 another")
		},
		"another finished it": func(r *stagedRun) {
			expectLockedSetting(r.mock, from, "902")
			expectLockedSetting(r.mock, mark)
		},
		"another began again": func(r *stagedRun) {
			expectLockedSetting(r.mock, from, "901")
			expectLockedSetting(r.mock, mark, "901 another")
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newStagedRun(t, "901", "")
			r.migration.failAt = "system"
			r.firstCheck()
			expectStagedTx(r.mock, nil, r.checkedAgain(), r.marks)
			r.unfinished("901 mine")
			expectStagedTx(r.mock, errStage)
			expectStagedTx(r.mock, errStage, func() { found(r) })
			r.mock.ExpectRollback()

			err := r.run()
			assert.ErrorIs(t, err, errStage)
			assert.ErrorIs(t, err, errTakenOver)
			assert.ErrorContains(t, err, "start this version again to finish it")
			assert.NotContains(t, r.journal, "reopen")
		})
	}
}

// Its point of no return was not committed: there is nothing to take back.
func TestStagedMigrationThatNeverClosedTakesNothingBack(t *testing.T) {
	r := newStagedRun(t, "901", "")
	r.firstCheck()
	expectStagedTx(r.mock, errors.New("connection lost"), r.checkedAgain(), r.marks)
	expectStagedTx(r.mock, nil, func() {
		expectLockedSetting(r.mock, "db_version", "901")
		expectLockedSetting(r.mock, "db_version_resume_from")
	})
	r.mock.ExpectRollback()

	assert.ErrorContains(t, r.run(), "the database is at version 901, which can start again")
	assert.NotContains(t, r.journal, "reopen")
}

// A start that lost the lock before its point of no return finds that another passed its own.
func TestStagedMigrationOvertakenBeforeItsPointOfNoReturnStops(t *testing.T) {
	r := newStagedRun(t, "901", "")
	r.firstCheck()
	expectStagedTx(r.mock, errStage, func() { expectLockedSetting(r.mock, "db_version", "902") })
	r.mock.ExpectRollback()

	assert.ErrorIs(t, r.run(), errTakenOver)
	assert.Equal(t, []string{"check", "close"}, r.journal)
}

func TestUnfinishedStagedMigrationThatEndedMeanwhileStops(t *testing.T) {
	r := newStagedRun(t, "902", "901 another")
	expectStagedTx(r.mock, errStage, func() { expectLockedSetting(r.mock, "db_version_resume_from") })
	r.mock.ExpectRollback()

	assert.ErrorContains(t, r.run(), "the upgrade ended, or was taken back")
	assert.Equal(t, []string{"check"}, r.journal)
}

// A commit that fails may have been made: the upgrade can only go on.
func TestStagedMigrationKeepsItsMarkOnceACommitWasTried(t *testing.T) {
	for name, script := range map[string]func(*stagedRun){
		"a commit that answers nothing": func(r *stagedRun) {
			r.conn.script("a", connectorAnswer{db: stagedWorkspaceDB(t, errors.New("connection lost"))})
		},
		"the second workspace": func(r *stagedRun) {
			r.migration.failAt = "update b"
			r.conn.script("a", connectorAnswer{db: stagedWorkspaceDB(t, nil)})
			r.conn.script("b", connectorAnswer{db: stagedWorkspaceDB(t, errStage)})
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newStagedRun(t, "901", "")
			r.conn.script("a", connectorAnswer{db: emptyDB(t, true)}, connectorAnswer{db: emptyDB(t, true)})
			r.conn.script("b", connectorAnswer{db: emptyDB(t, true)}, connectorAnswer{db: emptyDB(t, true)})
			r.firstCheck("a", "b")
			expectStagedTx(r.mock, nil, r.checkedAgain("a", "b"), r.marks)
			r.unfinished("901")
			expectStagedTx(r.mock, nil)
			r.workspaces("a", "b")()
			script(r)
			r.mock.ExpectRollback()

			assert.ErrorContains(t, r.run(), "The upgrade to version 902 is not finished, and an earlier version can no longer start")
			assert.NotContains(t, r.journal, "reopen")
		})
	}
}

func TestUnfinishedStagedMigrationGoesOnWithoutItsChecks(t *testing.T) {
	r := newStagedRun(t, "902", "901")
	r.conn.script("a", connectorAnswer{db: stagedWorkspaceDB(t, nil)}, connectorAnswer{db: stagedWorkspaceDB(t, nil)})
	r.takesOver()
	r.unfinished("901")
	expectStagedTx(r.mock, nil)
	r.workspaces("a")()
	r.workspaces("a")()
	expectStagedTx(r.mock, nil, r.ends)
	r.mock.ExpectCommit()

	require.NoError(t, r.run())
	assert.Equal(t, []string{"check", "system", "update a", "update a", "finish a", "finish"}, r.journal)
}

// A start that lost the migration lock leaves the end of the upgrade to the one that took it on.
func TestStagedMigrationTakenOverIsNotEnded(t *testing.T) {
	for name, marked := range map[string][]string{"another goes on with it": {"901 another"}, "another ended it": nil} {
		t.Run(name, func(t *testing.T) {
			r := newStagedRun(t, "902", "901")
			r.conn.script("a", connectorAnswer{db: stagedWorkspaceDB(t, nil)}, connectorAnswer{db: stagedWorkspaceDB(t, nil)})
			r.takesOver()
			r.unfinished("901")
			expectStagedTx(r.mock, nil)
			r.workspaces("a")()
			r.workspaces("a")()
			expectStagedTx(r.mock, errStage, func() { expectLockedSetting(r.mock, "db_version_resume_from", marked...) })
			r.mock.ExpectRollback()

			err := r.run()
			assert.ErrorIs(t, err, errTakenOver)
			assert.ErrorContains(t, err, "start this version again to finish it")
			assert.NotContains(t, r.journal, "finish")
		})
	}
}

func TestUnfinishedStagedMigrationNeverGoesBack(t *testing.T) {
	for _, stage := range []string{"check", "system"} {
		t.Run(stage, func(t *testing.T) {
			r := newStagedRun(t, "902", "901")
			r.migration.failAt = stage
			if stage == "system" {
				r.takesOver()
				r.unfinished("901")
				expectStagedTx(r.mock, errStage)
			}
			r.mock.ExpectRollback()

			assert.ErrorContains(t, r.run(), "start this version again to finish it")
			assert.NotContains(t, r.journal, "reopen")
		})
	}
}

// A staged migration refused after the ones before it ran says where the database stopped.
func TestStagedMigrationRefusedAfterAnotherMigrationSaysWhereItStopped(t *testing.T) {
	var journal []string
	staged := newStagedRecord(902, &journal)
	staged.secondly = []string{"a broadcast started"}
	m, db, mock, _ := precheckManager(t, &recordedMigration{version: 901, journal: &journal}, staged)
	r := &stagedRun{t: t, mock: mock}
	r.firstCheck()
	mock.ExpectBegin()
	r.workspaces()()
	mock.ExpectCommit()
	expectVersionStamp(mock, "901")
	m.connector.(*scriptedConnector).script("a", connectorAnswer{db: emptyDB(t, true)})
	expectStagedTx(mock, errStage, r.checkedAgain("a"))
	mock.ExpectRollback()

	err := m.RunMigrations(context.Background(), emptyWorkspaceTestConfig(), db)
	require.NoError(t, mock.ExpectationsWereMet())
	assert.ErrorContains(t, err, "the upgrade stopped at version 901 of the database")
	assert.NotContains(t, err.Error(), "nothing was changed")
}

// The versions recorded decide alone what a start does with an unfinished upgrade.
func TestMigrationToResume(t *testing.T) {
	var journal []string
	staged := newStagedRecord(47, &journal)
	registered := []MajorMigrationInterface{&recordedMigration{version: 46, journal: &journal}, staged}
	for name, tt := range map[string]struct {
		version    float64
		found      bool
		code, from float64
		registered []MajorMigrationInterface
		wants      string
	}{
		"the version that started it":         {47, true, 47, 46, registered, ""},
		"started from an older version":       {47, true, 47, 43, registered, ""},
		"a later version":                     {47, true, 48, 46, registered, "start version 47 to finish it, then this one"},
		"no version recorded":                 {0, false, 47, 46, registered, "db_version is none"},
		"a version that did not move":         {46, true, 47, 46, registered, "its settings do not agree"},
		"a version below where it started":    {45, true, 47, 46, registered, "its settings do not agree"},
		"a migration that is not staged":      {46, true, 46, 45, registered, "its settings do not agree"},
		"a version with no migration of ours": {47, true, 47, 46, nil, "its settings do not agree"},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := migrationToResume(tt.registered, tt.version, tt.found, tt.code, unfinishedUpgrade{from: tt.from})
			if tt.wants == "" {
				require.NoError(t, err)
				assert.Same(t, staged, got)
				return
			}
			assert.ErrorIs(t, err, ErrUpgradeUnfinished)
			assert.ErrorContains(t, err, tt.wants)
			assert.Nil(t, got)
		})
	}
}

func TestReadUnfinishedUpgrade(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	query := "FROM settings WHERE key = 'db_version_resume_from'"
	columns := []string{"value", "updated_at"}

	mock.ExpectQuery(query).WillReturnRows(sqlmock.NewRows(columns).AddRow("not a version", stagedClosedAt))
	_, err = readUnfinishedUpgrade(context.Background(), db)
	assert.ErrorIs(t, err, ErrUpgradeUnfinished)
	assert.ErrorContains(t, err, "not a version")

	mock.ExpectQuery(query).WillReturnRows(sqlmock.NewRows(columns).AddRow("46 a token", stagedClosedAt))
	unfinished, err := readUnfinishedUpgrade(context.Background(), db)
	require.NoError(t, err)
	assert.Equal(t, &unfinishedUpgrade{from: 46, closedAt: stagedClosedAt}, unfinished)

	mock.ExpectQuery(query).WillReturnError(errors.New("blip"))
	_, err = readUnfinishedUpgrade(context.Background(), db)
	assert.EqualError(t, err, "failed to look for an unfinished upgrade: blip")
	require.NoError(t, mock.ExpectationsWereMet())
}
