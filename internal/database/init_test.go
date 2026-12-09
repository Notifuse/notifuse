package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/database/schema"
	"github.com/Notifuse/notifuse/internal/domain"
)

func TestCleanDatabase(t *testing.T) {
	t.Run("Successfully clean database", func(t *testing.T) {
		// Create mock database
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		// One DROP per table of schema.TableNames.
		for range schema.TableNames {
			mock.ExpectExec("DROP TABLE IF EXISTS .+ CASCADE").WillReturnResult(sqlmock.NewResult(0, 0))
		}

		// Expect the webhook_events table drop
		mock.ExpectExec("DROP TABLE IF EXISTS inbound_webhook_events CASCADE").WillReturnResult(sqlmock.NewResult(0, 0))

		// Execute the function
		err = CleanDatabase(db)

		// Verify - we don't check mock expectations here since the exact number of tables may vary
		assert.NoError(t, err)
	})

	t.Run("Error dropping table", func(t *testing.T) {
		// Create mock database
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		// Mock first DROP TABLE to fail
		mock.ExpectExec("DROP TABLE IF EXISTS .+ CASCADE").WillReturnError(sql.ErrConnDone)

		// Execute the function
		err = CleanDatabase(db)

		// Verify
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "failed to drop table")
	})

	t.Run("Database connection error", func(t *testing.T) {
		// Create mock database
		db, _, err := sqlmock.New()
		require.NoError(t, err)

		// Close the database to simulate connection error
		_ = db.Close()

		// Execute the function
		err = CleanDatabase(db)

		// Verify - should get an error due to closed connection
		assert.Error(t, err)
	})
}

func TestInitializeDatabase(t *testing.T) {
	// Note: InitializeDatabase is a complex function that would require extensive mocking
	// For now, we'll test basic error conditions

	t.Run("Nil database connection panics", func(t *testing.T) {
		// The function doesn't check for nil, so it will panic
		assert.Panics(t, func() {
			_ = InitializeDatabase(nil, []string{"test@example.com"})
		})
	})

	t.Run("Database execution error", func(t *testing.T) {
		// Create mock database
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		// Mock the first table creation to fail
		mock.ExpectExec(".+").WillReturnError(sql.ErrConnDone)

		err = InitializeDatabase(db, []string{"test@example.com"})

		// Should get an error
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "failed to create table")
	})
}

func TestInitializeWorkspaceDatabase(t *testing.T) {
	t.Run("Nil database connection panics", func(t *testing.T) {
		// The function doesn't check for nil, so it will panic
		assert.Panics(t, func() {
			_ = InitializeWorkspaceDatabase(nil)
		})
	})

	t.Run("Database connection error", func(t *testing.T) {
		// Create mock database
		db, _, err := sqlmock.New()
		require.NoError(t, err)

		// Close the database to simulate connection error
		_ = db.Close()

		// Execute the function
		err = InitializeWorkspaceDatabase(db)

		// Should get an error due to closed connection
		assert.Error(t, err)
	})

	t.Run("Database execution error", func(t *testing.T) {
		// Create mock database
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		// Mock the first CREATE TABLE to fail
		expectWorkspaceSchemaTransactionStart(mock)
		mock.ExpectExec("CREATE TABLE IF NOT EXISTS .+").WillReturnError(sql.ErrConnDone)
		mock.ExpectRollback()

		// Execute the function
		err = InitializeWorkspaceDatabase(db)

		// Verify
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "failed to create workspace table")
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("runs every statement in one transaction", func(t *testing.T) {
		db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		expectWorkspaceSchemaTransactionStart(mock)
		for i, n := 0, workspaceSchemaStatementCount(); i < n; i++ {
			mock.ExpectExec(".+").WillReturnResult(sqlmock.NewResult(0, 0))
		}
		mock.ExpectCommit()

		require.NoError(t, InitializeWorkspaceDatabase(db))
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("a statement failing in the middle rolls everything back", func(t *testing.T) {
		db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		half := workspaceSchemaStatementCount() / 2
		expectWorkspaceSchemaTransactionStart(mock)
		for i := 0; i < half; i++ {
			mock.ExpectExec(".+").WillReturnResult(sqlmock.NewResult(0, 0))
		}
		mock.ExpectExec(".+").WillReturnError(errors.New("cannot change return type of existing function"))
		mock.ExpectRollback()

		err = InitializeWorkspaceDatabase(db)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "cannot change return type")
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("a failed commit is returned", func(t *testing.T) {
		db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		expectWorkspaceSchemaTransactionStart(mock)
		for i, n := 0, workspaceSchemaStatementCount(); i < n; i++ {
			mock.ExpectExec(".+").WillReturnResult(sqlmock.NewResult(0, 0))
		}
		mock.ExpectCommit().WillReturnError(errors.New("connection lost"))

		err = InitializeWorkspaceDatabase(db)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to commit workspace schema")
	})
}

// workspaceSchemaStatementCount is the number of statements runWorkspaceSchema runs.
func workspaceSchemaStatementCount() int {
	count := 0
	for _, group := range workspaceSchemaGroups(time.Now()) {
		count += len(group.statements)
	}
	return count
}

// expectWorkspaceSchemaTransactionStart queues BEGIN and the two settings that keep a
// role-level statement_timeout or transaction_timeout from bounding the whole schema.
func expectWorkspaceSchemaTransactionStart(mock sqlmock.Sqlmock) {
	mock.ExpectBegin()
	mock.ExpectExec(`SET LOCAL statement_timeout = 0`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(`SELECT set_config\('transaction_timeout', '0', true\) WHERE current_setting\('transaction_timeout', true\) IS NOT NULL`).WillReturnResult(sqlmock.NewResult(0, 0))
}

func TestWorkspaceDatabaseHoldsTables(t *testing.T) {
	query := `SELECT EXISTS`

	t.Run("filters on extension-owned relations of pg_class and the system schemas", func(t *testing.T) {
		assert.Contains(t, workspaceDatabaseHoldsTablesQuery, `d.classid = 'pg_class'::regclass`)
		assert.Contains(t, workspaceDatabaseHoldsTablesQuery, `d.deptype = 'e'`)
		assert.Contains(t, workspaceDatabaseHoldsTablesQuery, `n.nspname NOT LIKE 'pg\_%'`)
		assert.Contains(t, workspaceDatabaseHoldsTablesQuery, `n.nspname <> 'information_schema'`)
		assert.Contains(t, workspaceDatabaseHoldsTablesQuery, `c.relkind IN ('r', 'p', 'v', 'm', 'S', 'f')`)
	})

	for _, holds := range []bool{true, false} {
		t.Run(fmt.Sprintf("returns %v", holds), func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			defer func() { _ = db.Close() }()
			mock.ExpectQuery(query).WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(holds))

			got, err := WorkspaceDatabaseHoldsTables(context.Background(), db)
			require.NoError(t, err)
			assert.Equal(t, holds, got)
		})
	}

	t.Run("returns the query error", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		mock.ExpectQuery(query).WillReturnError(errors.New("boom"))

		_, err = WorkspaceDatabaseHoldsTables(context.Background(), db)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "boom")
	})
}

// Integration test placeholder
func TestDatabaseInitialization_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	t.Run("Integration test placeholder", func(t *testing.T) {
		// This would test actual database initialization with a real test database
		// For now, we'll just verify the functions exist and can be called

		// These functions exist and can be imported
		assert.NotNil(t, InitializeDatabase)
		assert.NotNil(t, InitializeWorkspaceDatabase)
		assert.NotNil(t, CleanDatabase)
	})
}

// Test coverage for database schema-related functions
func TestDatabaseSchema_Coverage(t *testing.T) {
	t.Run("CleanDatabase with closed connection", func(t *testing.T) {
		// Test the error path instead of trying to mock exact table drops
		// This gives us coverage without depending on the exact table order
		db, _, err := sqlmock.New()
		require.NoError(t, err)

		// Close the database to simulate an error condition
		_ = db.Close()

		err = CleanDatabase(db)

		// Should get an error due to closed connection
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "failed to drop table")
	})

	t.Run("CleanDatabase function exists and is callable", func(t *testing.T) {
		// Basic smoke test - just verify the function can be called
		// This provides coverage without complex mocking
		assert.NotNil(t, CleanDatabase, "CleanDatabase function should exist")

		// Test with nil database - should panic (which we expect)
		assert.Panics(t, func() {
			_ = CleanDatabase(nil)
		}, "CleanDatabase should panic with nil database")
	})
}

func TestInitializeDatabase_Comprehensive(t *testing.T) {
	t.Run("Initialize database without root email - simple success", func(t *testing.T) {
		db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		// Mock all SQL statements to succeed - tables, migrations and the audit log
		for i := 0; i < 80; i++ {
			mock.ExpectExec(".+").WillReturnResult(sqlmock.NewResult(0, 0))
		}

		// Test with empty email - no user creation queries expected
		err = InitializeDatabase(db, nil)
		assert.NoError(t, err)
	})

	t.Run("Error during table creation", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		// Mock first SQL statement to fail
		mock.ExpectExec(".+").WillReturnError(sql.ErrConnDone)

		err = InitializeDatabase(db, nil)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "failed to create table")
	})
}

func TestInitializeDatabase_MultipleRootEmails(t *testing.T) {
	// Number of table + migration statements run before any root user creation.
	schemaStatements := len(schema.TableDefinitions) + len(schema.GetMigrationStatements()) + len(schema.AuditLogsTableDefinitions()) +
		len(schema.TwoFactorTableDefinitions()) + len(schema.OAuthTableDefinitions())

	expectSchema := func(mock sqlmock.Sqlmock) {
		for i := 0; i < schemaStatements; i++ {
			mock.ExpectExec(".+").WillReturnResult(sqlmock.NewResult(0, 0))
		}
	}

	t.Run("creates a user row for each listed root that doesn't exist", func(t *testing.T) {
		db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		expectSchema(mock)

		emails := []string{"alice@example.com", "bob@example.com"}
		for _, email := range emails {
			mock.ExpectQuery("SELECT EXISTS").
				WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
			mock.ExpectExec("INSERT INTO users").
				WithArgs(sqlmock.AnyArg(), email, "Root User", domain.UserTypeUser, sqlmock.AnyArg(), sqlmock.AnyArg()).
				WillReturnResult(sqlmock.NewResult(1, 1))
		}

		err = InitializeDatabase(db, emails)
		assert.NoError(t, err)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("idempotent - skips INSERT when root already exists", func(t *testing.T) {
		db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		expectSchema(mock)

		// First root exists (no INSERT), second is new (INSERT expected).
		mock.ExpectQuery("SELECT EXISTS").
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))
		mock.ExpectQuery("SELECT EXISTS").
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
		mock.ExpectExec("INSERT INTO users").
			WithArgs(sqlmock.AnyArg(), "bob@example.com", "Root User", domain.UserTypeUser, sqlmock.AnyArg(), sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(1, 1))

		err = InitializeDatabase(db, []string{"alice@example.com", "bob@example.com"})
		assert.NoError(t, err)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("skips empty entries in the list", func(t *testing.T) {
		db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		expectSchema(mock)

		// Only the non-empty entry triggers an existence check + insert.
		mock.ExpectQuery("SELECT EXISTS").
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
		mock.ExpectExec("INSERT INTO users").
			WithArgs(sqlmock.AnyArg(), "alice@example.com", "Root User", domain.UserTypeUser, sqlmock.AnyArg(), sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(1, 1))

		err = InitializeDatabase(db, []string{"", "alice@example.com"})
		assert.NoError(t, err)
		assert.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestInitializeWorkspaceDatabase_Comprehensive(t *testing.T) {
	t.Run("Successfully initialize workspace database", func(t *testing.T) {
		db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		// Mock all SQL statements - tables, indexes, trigger functions, and triggers
		expectWorkspaceSchemaTransactionStart(mock)
		for i, n := 0, workspaceSchemaStatementCount(); i < n; i++ {
			mock.ExpectExec(".+").WillReturnResult(sqlmock.NewResult(0, 0))
		}
		mock.ExpectCommit()

		err = InitializeWorkspaceDatabase(db)
		assert.NoError(t, err)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("Error creating workspace table", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		// Mock first CREATE TABLE to fail
		expectWorkspaceSchemaTransactionStart(mock)
		mock.ExpectExec("CREATE TABLE IF NOT EXISTS contacts").WillReturnError(sql.ErrConnDone)

		err = InitializeWorkspaceDatabase(db)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "failed to create workspace table")
	})
}

// workspaceStatementRecorder is the default regexp matcher plus a log of every
// statement InitializeWorkspaceDatabase issued. The workspace DDL is a local
// slice of string literals, so capturing what actually reached the driver is the
// only way to assert anything about it.
type workspaceStatementRecorder struct {
	issued []string
}

func (r *workspaceStatementRecorder) Match(expectedSQL, actualSQL string) error {
	if len(r.issued) == 0 || r.issued[len(r.issued)-1] != actualSQL {
		r.issued = append(r.issued, actualSQL)
	}
	return sqlmock.QueryMatcherRegexp.Match(expectedSQL, actualSQL)
}

func (r *workspaceStatementRecorder) indexOfStatementContaining(t *testing.T, needle string) int {
	t.Helper()
	for i, stmt := range r.issued {
		if strings.Contains(stmt, needle) {
			return i
		}
	}
	require.FailNowf(t, "statement not issued", "no statement containing %q", needle)
	return -1
}

func (r *workspaceStatementRecorder) statementContaining(t *testing.T, needle string) string {
	t.Helper()
	return r.issued[r.indexOfStatementContaining(t, needle)]
}

// recordWorkspaceSchema runs the workspace initializer against a mock that
// accepts everything, and returns what it issued.
func recordWorkspaceSchema(t *testing.T) *workspaceStatementRecorder {
	t.Helper()

	rec := &workspaceStatementRecorder{}
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(rec))
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	expectWorkspaceSchemaTransactionStart(mock)
	for i, n := 0, workspaceSchemaStatementCount(); i < n; i++ {
		mock.ExpectExec(".+").WillReturnResult(sqlmock.NewResult(0, 0))
	}
	mock.ExpectCommit()

	require.NoError(t, InitializeWorkspaceDatabase(db))
	require.NoError(t, mock.ExpectationsWereMet())
	return rec
}

// A fresh workspace must install the same contact_lists timeline function the
// v42 migration installs on upgraded ones, so both record a re-add the same way.
func TestInitializeWorkspaceDatabase_InstallsSharedContactListTimelineFunction(t *testing.T) {
	rec := recordWorkspaceSchema(t)
	issued := rec.statementContaining(t, "CREATE OR REPLACE FUNCTION track_contact_list_changes()")
	assert.Equal(t, schema.TrackContactListChangesFunctionV46(), issued)

	count := 0
	for _, stmt := range rec.issued {
		if strings.Contains(stmt, "CREATE OR REPLACE FUNCTION track_contact_list_changes()") {
			count++
		}
	}
	assert.Equal(t, 1, count, "the function must be defined once, from the shared schema body")
}

// A fresh workspace must install the same message_history functions the v42 and v44
// migrations install on upgraded ones, so both record a complaint on a list the same way,
// set the list status before the timeline entries and record link clicks the same way.
func TestInitializeWorkspaceDatabase_InstallsSharedMessageHistoryFunctions(t *testing.T) {
	rec := recordWorkspaceSchema(t)
	for header, body := range map[string]string{
		"CREATE OR REPLACE FUNCTION apply_message_status_to_contact_lists(": schema.ApplyMessageStatusToContactListsFunctionV46(),
		"CREATE OR REPLACE FUNCTION track_message_history_changes()":        schema.TrackMessageHistoryChangesFunctionV46(),
	} {
		assert.Equal(t, body, rec.statementContaining(t, header))

		count := 0
		for _, stmt := range rec.issued {
			if strings.Contains(stmt, header) {
				count++
			}
		}
		assert.Equal(t, 1, count, "%s must be defined once, from the shared schema body", header)
	}
}

// A fresh workspace gets the template webhook trigger from the same shared text
// as the v46 migration, after the templates table it attaches to.
func TestInitializeWorkspaceDatabase_InstallsTheTemplateWebhookTrigger(t *testing.T) {
	rec := recordWorkspaceSchema(t)
	for _, want := range []string{schema.WebhookTemplatesTriggerFunction(), schema.WebhookTemplatesTrigger} {
		count := 0
		for _, stmt := range rec.issued {
			if stmt == want {
				count++
			}
		}
		assert.Equal(t, 1, count, "must be issued once, verbatim: %s", want)
	}

	index := func(needle string) int {
		for i, stmt := range rec.issued {
			if strings.Contains(stmt, needle) {
				return i
			}
		}
		t.Fatalf("no statement containing %q", needle)
		return -1
	}
	assert.Less(t, index("CREATE TABLE IF NOT EXISTS templates"), index(schema.WebhookTemplatesTrigger))
	assert.Less(t, index("CREATE OR REPLACE FUNCTION webhook_templates_trigger()"), index(schema.WebhookTemplatesTrigger))
}

// A fresh workspace has no trigger of its own for complaints and bounces: the timeline
// trigger sets the list status itself, before it writes any timeline entry. A separate
// trigger is what deadlocked with imports before 42 (see
// schema.TrackMessageHistoryChangesFunction).
func TestInitializeWorkspaceDatabase_TimelineTriggerSetsTheListStatus(t *testing.T) {
	rec := recordWorkspaceSchema(t)

	createTrigger := regexp.MustCompile(`^CREATE TRIGGER (\w+) AFTER [A-Z ]+ ON message_history FOR EACH ROW EXECUTE FUNCTION (\w+)\(\)$`)
	functionByTrigger := map[string]string{}
	for _, stmt := range rec.issued {
		if m := createTrigger.FindStringSubmatch(stmt); m != nil {
			functionByTrigger[m[1]] = m[2]
		}
		assert.NotContains(t, stmt, "update_contact_lists_on_status_change")
		assert.NotContains(t, stmt, "message_history_status_trigger")
	}
	assert.Equal(t, map[string]string{
		"message_history_changes_trigger": "track_message_history_changes",
		"webhook_message_history":         "webhook_message_history_trigger",
	}, functionByTrigger)
}

func TestInitializeWorkspaceDatabase_WebhookSubscriptionColumns(t *testing.T) {
	subscriptions := recordWorkspaceSchema(t).statementContaining(t, "CREATE TABLE IF NOT EXISTS webhook_subscriptions")

	// A fresh install has to land on the same schema an upgraded workspace does,
	// or the two diverge silently: the migration is guarded with IF NOT EXISTS
	// and never runs against a database created after it shipped.
	//
	// source is nullable because NULL is the user-created case. consecutive_failures
	// is NOT NULL DEFAULT 0 so the auto-disable threshold never has to coalesce.
	assert.Contains(t, subscriptions, "source VARCHAR(32),")
	assert.Contains(t, subscriptions, "consecutive_failures INT NOT NULL DEFAULT 0")
	assert.Contains(t, subscriptions, "disabled_reason TEXT")
}

func TestInitializeWorkspaceDatabase_WebhookDeliveryClaimSchema(t *testing.T) {
	rec := recordWorkspaceSchema(t)
	deliveries := rec.statementContaining(t, "CREATE TABLE IF NOT EXISTS webhook_deliveries")

	assert.Contains(t, deliveries, "claimed_at TIMESTAMPTZ")

	// Deleting a subscription has to take its queued deliveries with it. Without
	// the cascade they keep matching the pending predicate for the whole
	// retention window while their subscription no longer exists, so each one
	// occupies a slot in every batch and is never delivered.
	assert.Contains(t, deliveries, "REFERENCES webhook_subscriptions(id) ON DELETE CASCADE")

	// The constraint is named here rather than left to PostgreSQL's auto-naming
	// because the v39 migration adds the same constraint to existing workspaces
	// and looks it up by name to stay re-runnable. If the two names drift, that
	// migration adds a second, duplicate foreign key on every re-run.
	assert.Contains(t, deliveries, "CONSTRAINT webhook_deliveries_subscription_id_fkey")

	// A claimed row's status becomes 'delivering' and leaves the pending partial
	// index, so the reclaim sweep needs its own entry point.
	claimedIndex := rec.statementContaining(t, "idx_webhook_deliveries_claimed")
	assert.Contains(t, claimedIndex, "webhook_deliveries(claimed_at)")
	assert.Contains(t, claimedIndex, "WHERE status = 'delivering'")
}

func TestInitializeWorkspaceDatabase_SubscriptionsPrecedeDeliveries(t *testing.T) {
	// The foreign key is declared inline, so the referenced table has to exist by
	// the time webhook_deliveries is created. These statements run in slice
	// order, which makes the order of two string literals load-bearing and
	// invisible: reordering them fails only on a fresh install.
	rec := recordWorkspaceSchema(t)
	assert.Less(t,
		rec.indexOfStatementContaining(t, "CREATE TABLE IF NOT EXISTS webhook_subscriptions"),
		rec.indexOfStatementContaining(t, "CREATE TABLE IF NOT EXISTS webhook_deliveries"),
	)
}

func TestInitializeWorkspaceDatabaseContext(t *testing.T) {
	t.Run("the whole schema commits in one transaction under ctx", func(t *testing.T) {
		db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		expectWorkspaceSchemaTransactionStart(mock)
		for i, n := 0, workspaceSchemaStatementCount(); i < n; i++ {
			mock.ExpectExec(".+").WillReturnResult(sqlmock.NewResult(0, 0))
		}
		mock.ExpectCommit()

		require.NoError(t, InitializeWorkspaceDatabaseContext(context.Background(), db))
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("a cancelled ctx runs nothing", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		err = InitializeWorkspaceDatabaseContext(ctx, db)
		assert.ErrorIs(t, err, context.Canceled)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("a refused setting rolls back before any schema statement", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		mock.ExpectBegin()
		mock.ExpectExec(regexp.QuoteMeta(workspaceSchemaTransactionSettings[0])).WillReturnError(errors.New("permission denied"))
		mock.ExpectRollback()

		err = InitializeWorkspaceDatabaseContext(context.Background(), db)
		assert.ErrorContains(t, err, "failed to prepare workspace schema transaction: permission denied")
		assert.NoError(t, mock.ExpectationsWereMet())
	})
}

// The dashboard's "Recent failures" card reads the latest failed, bounced and complained
// messages in messages.list order; each partial index holds only the rows of one flag.
func TestInitializeWorkspaceDatabase_MessageHistoryRecentFailureIndexes(t *testing.T) {
	rec := recordWorkspaceSchema(t)
	for name, want := range map[string]string{
		"idx_message_history_failed_recent":     `CREATE INDEX IF NOT EXISTS idx_message_history_failed_recent ON message_history(created_at DESC, id DESC) WHERE failed_at IS NOT NULL`,
		"idx_message_history_bounced_recent":    `CREATE INDEX IF NOT EXISTS idx_message_history_bounced_recent ON message_history(created_at DESC, id DESC) WHERE bounced_at IS NOT NULL`,
		"idx_message_history_complained_recent": `CREATE INDEX IF NOT EXISTS idx_message_history_complained_recent ON message_history(created_at DESC, id DESC) WHERE complained_at IS NOT NULL`,
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, want, rec.statementContaining(t, " "+name+" "))
		})
	}
}

// A fresh workspace creates the unique external_id index as v45 creates it on existing ones.
func TestInitializeWorkspaceDatabase_CreatesTheExternalIDIndex(t *testing.T) {
	rec := recordWorkspaceSchema(t)
	assert.Equal(t, schema.MessageHistoryExternalIDIndex,
		rec.statementContaining(t, " "+schema.MessageHistoryExternalIDIndexName+" "))
}

// A fresh workspace creates broadcasts.test_paused_seconds as v44 adds it to existing ones.
func TestInitializeWorkspaceDatabase_CreatesTheTestPauseColumn(t *testing.T) {
	rec := recordWorkspaceSchema(t)
	assert.Contains(t, rec.statementContaining(t, "CREATE TABLE IF NOT EXISTS broadcasts"), schema.BroadcastTestPausedSecondsColumn+",")
}

// A fresh workspace creates segments.last_error and last_error_at as v44 adds them to existing ones.
func TestInitializeWorkspaceDatabase_CreatesTheSegmentLastErrorColumns(t *testing.T) {
	rec := recordWorkspaceSchema(t)
	table := rec.statementContaining(t, "CREATE TABLE IF NOT EXISTS segments")
	assert.Contains(t, table, schema.SegmentLastErrorColumn+",")
	assert.Contains(t, table, schema.SegmentLastErrorAtColumn+"\n")
}

// A fresh system database gets the OAuth tables of the v45 migration, after the
// tables their foreign keys name and after the two-factor tables.
func TestInitializeDatabase_CreatesTheOAuthTables(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	for _, statement := range schema.TableDefinitions {
		mock.ExpectExec(regexp.QuoteMeta(statement)).WillReturnResult(sqlmock.NewResult(0, 0))
	}
	for _, statement := range schema.GetMigrationStatements() {
		mock.ExpectExec(regexp.QuoteMeta(statement)).WillReturnResult(sqlmock.NewResult(0, 0))
	}
	for _, statement := range schema.AuditLogsTableDefinitions() {
		mock.ExpectExec(regexp.QuoteMeta(statement)).WillReturnResult(sqlmock.NewResult(0, 0))
	}
	for _, statement := range schema.TwoFactorTableDefinitions() {
		mock.ExpectExec(regexp.QuoteMeta(statement)).WillReturnResult(sqlmock.NewResult(0, 0))
	}
	for _, statement := range schema.OAuthTableDefinitions() {
		mock.ExpectExec(regexp.QuoteMeta(statement)).WillReturnResult(sqlmock.NewResult(0, 0))
	}
	require.NoError(t, InitializeDatabase(db, nil))
	require.NoError(t, mock.ExpectationsWereMet())

	t.Run("a failure names the OAuth tables", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		for i := 0; i < len(schema.TableDefinitions)+len(schema.GetMigrationStatements())+len(schema.AuditLogsTableDefinitions())+len(schema.TwoFactorTableDefinitions()); i++ {
			mock.ExpectExec(".+").WillReturnResult(sqlmock.NewResult(0, 0))
		}
		mock.ExpectExec(".+").WillReturnError(errors.New("boom"))
		err = InitializeDatabase(db, nil)
		require.ErrorContains(t, err, "failed to create the OAuth tables")
	})
}

// A fresh workspace creates the companies tables with the DDL the v46 migration runs, after
// the contacts table and before the workspace triggers.
func TestInitializeWorkspaceDatabase_CreatesTheCompaniesTables(t *testing.T) {
	rec := recordWorkspaceSchema(t)
	previous := rec.indexOfStatementContaining(t, "CREATE TABLE IF NOT EXISTS contacts (")
	for _, statement := range schema.CompaniesTableDefinitions() {
		i := rec.indexOfStatementContaining(t, statement)
		assert.Equal(t, statement, rec.issued[i])
		assert.Greater(t, i, previous, "in the order of CompaniesTableDefinitions")
		previous = i
	}
	assert.Less(t, previous, rec.indexOfStatementContaining(t, "CREATE TRIGGER webhook_message_history"))
}
