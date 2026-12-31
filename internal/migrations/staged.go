package migrations

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/pkg/logger"
)

// StagedMigration is a migration that a server of the previous version, still running, could
// upset. The manager runs it in stages, each committed on its own:
//
//  1. Precheck, on every workspace, as for any migration.
//  2. The point of no return: Close, then Precheck again behind it, then the version. A server
//     of the previous version does not start any more, and one that runs is stopped by what
//     Close put in place.
//  3. UpdateSystem, then UpdateWorkspace on each workspace. It leaves a workspace that is
//     already converted as it is.
//  4. The workspaces are listed again, for one created meanwhile: UpdateWorkspace, then
//     FinishWorkspace, on all of them.
//  5. FinishSystem.
//
// A start that finds the version recorded and the upgrade unfinished goes on from stage 3.
type StagedMigration interface {
	MajorMigrationInterface
	MigrationPrechecker
	// CheckStart says why this server cannot run the migration, whether it begins or goes on.
	// It runs before anything is written.
	CheckStart(ctx context.Context, cfg *config.Config, systemDB *sql.DB) error
	// Close stops the previous version from starting what the conversion cannot take over, and
	// Reopen lets it again.
	Close(ctx context.Context, systemDB DBExecutor) error
	Reopen(ctx context.Context, systemDB DBExecutor) error
	// FinishWorkspace runs once every workspace is converted. closedAt is when the previous
	// version was stopped.
	FinishWorkspace(ctx context.Context, cfg *config.Config, workspace *domain.Workspace, db DBExecutor, closedAt time.Time) error
	// FinishSystem runs in the transaction that ends the upgrade.
	FinishSystem(ctx context.Context, cfg *config.Config, systemDB DBExecutor) error
}

// loggingMigration is implemented by a migration that says what it did.
type loggingMigration interface {
	SetLogger(logger logger.Logger)
}

// ErrUpgradeUnfinished is returned when the database is part of the way through an upgrade that
// this build does not go on with.
var ErrUpgradeUnfinished = errors.New("the database is part of the way through an upgrade")

// resumeFromKey is the setting that marks an upgrade, from its point of no return until its end. It
// holds the version the upgrade started from, then a word of its own to each start that takes the
// upgrade on: one that lost the migration lock sees there that another went on.
const resumeFromKey = "db_version_resume_from"

func (m *Manager) newUpgradeMark(from float64) string {
	return fmt.Sprintf("%.0f %s", from, m.newToken())
}

// errTakenOver is returned to a start that lost the migration lock, once another took the upgrade on.
var errTakenOver = errors.New("another server took the upgrade on meanwhile")

// unfinishedUpgrade is the upgrade a start found under way.
type unfinishedUpgrade struct {
	from     float64
	closedAt time.Time
}

// readUnfinishedUpgrade returns the upgrade the database is part of the way through, or nil.
func readUnfinishedUpgrade(ctx context.Context, db DBQuerier) (*unfinishedUpgrade, error) {
	var from string
	var unfinished unfinishedUpgrade
	err := db.QueryRowContext(ctx, `SELECT value, updated_at::timestamptz FROM settings WHERE key = '`+resumeFromKey+`'`).Scan(&from, &unfinished.closedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to look for an unfinished upgrade: %w", err)
	}
	version, _, _ := strings.Cut(from, " ")
	if unfinished.from, err = strconv.ParseFloat(version, 64); err != nil {
		return nil, fmt.Errorf("%w, and the version it started from, %q in the setting %s, cannot be read: restore the backup taken before the upgrade", ErrUpgradeUnfinished, from, resumeFromKey)
	}
	return &unfinished, nil
}

// migrationToResume returns the migration that finishes an upgrade. Only the version that started
// it can: a later one would run its own migrations on workspaces of two versions.
func migrationToResume(registered []MajorMigrationInterface, dbVersion float64, versionFound bool, codeVersion float64, unfinished unfinishedUpgrade) (StagedMigration, error) {
	if versionFound && unfinished.from < dbVersion {
		if dbVersion == codeVersion {
			for _, migration := range registered {
				if staged, ok := migration.(StagedMigration); ok && migration.GetMajorVersion() == dbVersion {
					return staged, nil
				}
			}
		} else if dbVersion < codeVersion {
			return nil, fmt.Errorf("%w, from version %.0f to version %.0f, and this build is version %.0f: start version %.0f to finish it, then this one", ErrUpgradeUnfinished, unfinished.from, dbVersion, codeVersion, dbVersion)
		}
	}
	found := "none"
	if versionFound {
		found = fmt.Sprintf("%.0f", dbVersion)
	}
	return nil, fmt.Errorf("%w, and its settings do not agree: db_version is %s and %s is %.0f, on version %.0f of Notifuse. Restore the backup taken before the upgrade", ErrUpgradeUnfinished, found, resumeFromKey, unfinished.from, codeVersion)
}

// stagedLockTimeout bounds each wait for a lock of a staged migration: a server of the previous
// version can hold one while it waits for another that the migration holds in another database,
// which PostgreSQL does not see.
const stagedLockTimeout = 5 * time.Second

// inStagedTx runs fn in a transaction that nothing but its locks bounds. Each statement must see what
// was committed while the ones before it waited, whatever the server isolates by default.
func inStagedTx(ctx context.Context, db *sql.DB, fn func(tx *sql.Tx) error) (committing bool, err error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return false, fmt.Errorf("failed to start transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, set := range []string{liftIdleTimeout, liftTransactionTimeout, `SET LOCAL statement_timeout = 0`,
		fmt.Sprintf(`SET LOCAL lock_timeout = '%dms'`, stagedLockTimeout.Milliseconds())} {
		if _, err := tx.ExecContext(ctx, set); err != nil {
			return false, fmt.Errorf("failed to start transaction: %w", err)
		}
	}
	if err := fn(tx); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return true, fmt.Errorf("failed to commit transaction: %w", err)
	}
	return true, nil
}

// startStaged runs a staged migration from its point of no return, on a database at version from.
func (m *Manager) startStaged(ctx context.Context, cfg *config.Config, db *sql.DB, migration StagedMigration, from float64) error {
	version, mark := migration.GetMajorVersion(), m.newUpgradeMark(from)
	m.logger.WithField("version", fmt.Sprintf("%.0f", version)).Info("Executing migration")
	closing, err := inStagedTx(ctx, db, func(tx *sql.Tx) error {
		if err := migration.Close(ctx, tx); err != nil {
			return fmt.Errorf("failed to stop the previous version: %w", err)
		}
		recorded, err := lockSetting(ctx, tx, "db_version")
		if err != nil {
			return err
		}
		if recorded != fmt.Sprintf("%.0f", from) {
			return fmt.Errorf("%w: the database is at version %s", errTakenOver, recorded)
		}
		// Through this transaction only: Close may stop every other one from reading.
		reasons, err := m.precheckWorkspaces(ctx, cfg, tx, tx, []MajorMigrationInterface{migration}, closedPrecheckTimeout)
		if err != nil {
			return err
		}
		if len(reasons) > 0 {
			return &PrecheckError{Reasons: reasons}
		}
		for _, setting := range [][2]string{{"db_version", fmt.Sprintf("%.0f", version)}, {resumeFromKey, mark}} {
			if _, err := tx.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES ($1, $2)
				ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = CURRENT_TIMESTAMP`, setting[0], setting[1]); err != nil {
				return fmt.Errorf("failed to record the start of the upgrade: %w", err)
			}
		}
		return nil
	})
	if err != nil && !closing {
		return err
	}
	converting := false
	if err == nil {
		converting, err = m.convertStaged(ctx, cfg, db, migration, mark)
	}
	if err == nil {
		return nil
	}
	if converting {
		return unfinishedError(err, version)
	}
	if reopenErr := m.reopen(context.WithoutCancel(ctx), db, migration, from, mark); reopenErr != nil {
		return unfinishedError(errors.Join(err, reopenErr), version)
	}
	return fmt.Errorf("%w. No workspace was converted: the database is at version %.0f, which can start again", err, from)
}

const (
	// reopenTimeout bounds taking back the point of no return.
	reopenTimeout = time.Minute
	// closedPrecheckTimeout bounds the check of one workspace behind Close, which holds the previous
	// version back: a table locked there must not stop it for as long.
	closedPrecheckTimeout = time.Minute
)

// lockSetting returns a setting, or "" without one, and keeps it as it is until the transaction ends.
func lockSetting(ctx context.Context, tx *sql.Tx, key string) (string, error) {
	var value string
	err := tx.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = $1 FOR UPDATE`, key).Scan(&value)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("failed to read the setting %s: %w", key, err)
	}
	return value, nil
}

// reopen takes back the point of no return that mark tells, when this start converted no workspace.
// It leaves everything as it is once another start took the upgrade on.
func (m *Manager) reopen(ctx context.Context, db *sql.DB, migration StagedMigration, from float64, mark string) error {
	ctx, cancel := context.WithTimeout(ctx, reopenTimeout)
	defer cancel()
	_, err := inStagedTx(ctx, db, func(tx *sql.Tx) error {
		// In this order: a point of no return whose commit is under way is waited for.
		recorded, err := lockSetting(ctx, tx, "db_version")
		if err != nil {
			return err
		}
		marked, err := lockSetting(ctx, tx, resumeFromKey)
		if err != nil {
			return err
		}
		if marked == "" && recorded == fmt.Sprintf("%.0f", from) {
			return nil // it was not committed
		}
		if marked != mark {
			return errTakenOver
		}
		if err := migration.Reopen(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE settings SET value = $1, updated_at = CURRENT_TIMESTAMP WHERE key = 'db_version'`, fmt.Sprintf("%.0f", from)); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM settings WHERE key = '`+resumeFromKey+`'`)
		return err
	})
	if err != nil {
		return fmt.Errorf("failed to go back to version %.0f: %w", from, err)
	}
	return nil
}

func unfinishedError(err error, version float64) error {
	return fmt.Errorf("%w. The upgrade to version %.0f is not finished, and an earlier version can no longer start on this database: start this version again to finish it, or restore the backup taken before the upgrade", err, version)
}

// resumeStaged finishes an upgrade that an earlier start left.
func (m *Manager) resumeStaged(ctx context.Context, cfg *config.Config, db *sql.DB, migration StagedMigration, from float64) error {
	version := migration.GetMajorVersion()
	m.logger.WithField("version", fmt.Sprintf("%.0f", version)).WithField("from", fmt.Sprintf("%.0f", from)).
		Warn("An earlier start left this upgrade unfinished: going on with it")
	m.giveLogger(migration)
	if err := migration.CheckStart(ctx, cfg, db); err != nil {
		return unfinishedError(err, version)
	}
	mark := m.newUpgradeMark(from)
	if _, err := inStagedTx(ctx, db, func(tx *sql.Tx) error { return takeOver(ctx, tx, mark) }); err != nil {
		return unfinishedError(err, version)
	}
	if _, err := m.convertStaged(ctx, cfg, db, migration, mark); err != nil {
		return unfinishedError(err, version)
	}
	return nil
}

// takeOver puts the mark of this start on an unfinished upgrade: the start that began it, if it still
// runs, can no longer take it back, nor end it.
func takeOver(ctx context.Context, tx *sql.Tx, mark string) error {
	marked, err := lockSetting(ctx, tx, resumeFromKey)
	if err != nil {
		return err
	}
	if marked == "" {
		return errors.New("the upgrade ended, or was taken back, as this start was about to go on with it")
	}
	if _, err := tx.ExecContext(ctx, `UPDATE settings SET value = $1 WHERE key = '`+resumeFromKey+`'`, mark); err != nil {
		return fmt.Errorf("failed to record that the upgrade goes on: %w", err)
	}
	return nil
}

func (m *Manager) giveLogger(migration MajorMigrationInterface) {
	if logging, ok := migration.(loggingMigration); ok {
		logging.SetLogger(m.logger)
	}
}

// convertStaged runs a staged migration past its point of no return, and ends it if the upgrade still
// bears the mark of this start. converting tells that the commit of a workspace was tried: whether it
// is converted is then not known.
func (m *Manager) convertStaged(ctx context.Context, cfg *config.Config, db *sql.DB, migration StagedMigration, mark string) (converting bool, err error) {
	unfinished, err := readUnfinishedUpgrade(ctx, db)
	if err != nil {
		return false, err
	}
	if unfinished == nil {
		return false, fmt.Errorf("the start of the upgrade is not recorded in the setting %s", resumeFromKey)
	}
	if migration.HasSystemUpdate() {
		if _, err := inStagedTx(ctx, db, func(tx *sql.Tx) error { return migration.UpdateSystem(ctx, cfg, tx) }); err != nil {
			return false, fmt.Errorf("system migration failed: %w", err)
		}
	}
	for _, last := range []bool{false, true} {
		workspaces, err := m.getAllWorkspaces(ctx, db)
		if err != nil {
			return converting, fmt.Errorf("failed to get workspaces: %w", err)
		}
		for i := range workspaces {
			tried, err := m.convertWorkspace(ctx, cfg, db, migration, &workspaces[i], last, unfinished.closedAt)
			converting = converting || tried
			if err != nil {
				return converting, fmt.Errorf("workspace migration failed for workspace %s: %w", workspaces[i].ID, err)
			}
		}
	}
	_, err = inStagedTx(ctx, db, func(tx *sql.Tx) error {
		marked, err := lockSetting(ctx, tx, resumeFromKey)
		if err != nil {
			return err
		}
		if marked != mark {
			return errTakenOver
		}
		if err := migration.FinishSystem(ctx, cfg, tx); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM settings WHERE key = '`+resumeFromKey+`'`)
		return err
	})
	if err != nil {
		// Without a workspace, this is the only commit, and it may have ended the upgrade.
		return true, fmt.Errorf("failed to end the migration: %w", err)
	}
	m.logger.WithField("version", fmt.Sprintf("%.0f", migration.GetMajorVersion())).Info("Migration completed successfully")
	return true, nil
}

func (m *Manager) convertWorkspace(ctx context.Context, cfg *config.Config, db *sql.DB, migration StagedMigration, workspace *domain.Workspace, last bool, closedAt time.Time) (committing bool, err error) {
	workspaceDB, migrate, err := m.connectForMigration(ctx, cfg, db, workspace.ID)
	if err != nil || !migrate {
		return false, err
	}
	defer func() { _ = workspaceDB.Close() }()
	return inStagedTx(ctx, workspaceDB, func(tx *sql.Tx) error {
		if err := migration.UpdateWorkspace(ctx, cfg, workspace, tx); err != nil {
			return err
		}
		if last {
			return migration.FinishWorkspace(ctx, cfg, workspace, tx, closedAt)
		}
		return nil
	})
}
