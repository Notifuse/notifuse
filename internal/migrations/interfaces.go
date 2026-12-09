package migrations

import (
	"context"
	"database/sql"
	"strings"

	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/domain"
)

// DBExecutor represents a database connection that can execute queries
type DBExecutor interface {
	ExecContext(ctx context.Context, query string, args ...interface{}) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...interface{}) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...interface{}) *sql.Row
}

// MajorMigrationInterface defines a major version migration
type MajorMigrationInterface interface {
	GetMajorVersion() float64
	HasSystemUpdate() bool
	HasWorkspaceUpdate() bool
	ShouldRestartServer() bool
	UpdateSystem(ctx context.Context, config *config.Config, db DBExecutor) error
	UpdateWorkspace(ctx context.Context, config *config.Config, workspace *domain.Workspace, db DBExecutor) error
}

// DBQuerier is a database connection a precheck reads from. It has no way to write.
type DBQuerier interface {
	QueryContext(ctx context.Context, query string, args ...interface{}) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...interface{}) *sql.Row
}

// MigrationPrechecker is implemented by a migration that can refuse to start. The
// manager calls Precheck for every pending migration, on every workspace whose database
// holds tables, before the first pending migration runs and before any write: a
// migration several versions ahead stops the whole upgrade, not the upgrade half-way.
//
// Precheck returns the reasons the upgrade cannot start on this workspace, each one a
// sentence an operator can act on; none means the workspace is ready. It reads only, and
// its queries must tolerate the schema of every version the migration can start from.
// An error is a check that could not be made, and stops the upgrade as well.
type MigrationPrechecker interface {
	Precheck(ctx context.Context, cfg *config.Config, systemDB DBQuerier, workspace *domain.Workspace, workspaceDB DBQuerier) ([]string, error)
}

// PrecheckError is returned by RunMigrations when a precheck gave reasons. Nothing was
// written: no migration ran, and the database version is unchanged.
type PrecheckError struct {
	Reasons []string
}

func (e *PrecheckError) Error() string {
	var b strings.Builder
	b.WriteString("the upgrade cannot start, and nothing was changed. Fix the following, then start Notifuse again:")
	for _, reason := range e.Reasons {
		b.WriteString("\n  - ")
		b.WriteString(reason)
	}
	return b.String()
}

// MigrationManager interface for managing migrations
type MigrationManager interface {
	GetCurrentDBVersion(ctx context.Context, db *sql.DB) (float64, error, bool)
	SetCurrentDBVersion(ctx context.Context, db *sql.DB, version float64) error
	RunMigrations(ctx context.Context, config *config.Config, db *sql.DB) error
}

// MigrationRegistry manages registered migrations
type MigrationRegistry interface {
	Register(migration MajorMigrationInterface)
	GetMigrations() []MajorMigrationInterface
	GetMigration(version float64) (MajorMigrationInterface, bool)
}
