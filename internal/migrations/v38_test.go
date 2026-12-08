package migrations

import (
	"context"
	"errors"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/database/schema"
	"github.com/Notifuse/notifuse/internal/domain"
)

func TestV38Migration_Metadata(t *testing.T) {
	m := &V38Migration{}
	assert.Equal(t, 38.0, m.GetMajorVersion())
	assert.True(t, m.HasSystemUpdate())
	assert.True(t, m.HasWorkspaceUpdate())
	assert.False(t, m.ShouldRestartServer())
}

func TestV38Migration_IsRegistered(t *testing.T) {
	migration, ok := GetRegisteredMigration(38.0)
	require.True(t, ok, "v38 must be registered so it runs on startup")
	assert.IsType(t, &V38Migration{}, migration)
}

// Both statements must grant web_analytics and keep the two guards: the
// object check (a scalar would concatenate into an array and corrupt the row)
// and the "already granted" check (so a re-run cannot revoke a narrowed grant).
const (
	v38UserWorkspacesGrant = `(?s)UPDATE user_workspaces.*` +
		`"web_analytics": \{"read": true, "write": true\}.*` +
		`jsonb_typeof\(permissions\) = 'object'.*` +
		`NOT permissions \? 'web_analytics'`
	v38InvitationsGrant = `(?s)UPDATE workspace_invitations.*` +
		`"web_analytics": \{"read": true, "write": true\}.*` +
		`jsonb_typeof\(permissions\) = 'object'.*` +
		`NOT permissions \? 'web_analytics'`
)

func TestV38Migration_UpdateSystem(t *testing.T) {
	m := &V38Migration{}
	ctx := context.Background()

	t.Run("grants web_analytics to existing members and pending invitations", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer db.Close()

		// Without this, HasPermission denies web_analytics for every non-owner
		// member: their stored permission map predates the resource.
		mock.ExpectExec(v38UserWorkspacesGrant).WillReturnResult(sqlmock.NewResult(0, 3))
		mock.ExpectExec(v38InvitationsGrant).WillReturnResult(sqlmock.NewResult(0, 1))

		require.NoError(t, m.UpdateSystem(ctx, &config.Config{}, db))
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("reports a failed user_workspaces backfill", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer db.Close()

		mock.ExpectExec(v38UserWorkspacesGrant).WillReturnError(errors.New("boom"))

		err = m.UpdateSystem(ctx, &config.Config{}, db)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "user workspaces")
	})

	t.Run("reports a failed invitations backfill", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer db.Close()

		mock.ExpectExec(v38UserWorkspacesGrant).WillReturnResult(sqlmock.NewResult(0, 3))
		mock.ExpectExec(v38InvitationsGrant).WillReturnError(errors.New("boom"))

		err = m.UpdateSystem(ctx, &config.Config{}, db)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "workspace invitations")
	})
}

func expectV38WorkspaceDDL(mock sqlmock.Sqlmock) {
	// Nothing follows the schema: the installed automation triggers were rebuilt here until
	// 46.0, and the contact identity part of v46 now regenerates every one of them.
	expectV38SchemaDDL(mock)
}

// expectV38SchemaDDL expects every DDL statement UpdateWorkspace issues, in the
// order it issues them: annotations, then the web analytics parents, then the
// usage meter, then the shared functions and the monthly partitions.
func expectV38SchemaDDL(mock sqlmock.Sqlmock) {
	expectV38AnnotationsDDL(mock)
	expectV38WebAnalyticsDDL(mock)
	expectV38UsageDDL(mock)
	expectV38WebAnalyticsFunctionsDDL(mock)
	expectV38WebAnalyticsPartitionDDL(mock)
}

// Pinned by name rather than by the generic shape, for the same reason as the
// annotations statements: the monthly_usage table and the partial index the
// timeline meter counts through must each fail here individually if dropped.
// The index predicate is pinned too — losing it does not break the meter's
// query, it just silently degrades it to a seq scan of contact_timeline.
func expectV38UsageDDL(mock sqlmock.Sqlmock) {
	mock.ExpectExec("CREATE TABLE IF NOT EXISTS monthly_usage").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("(?s)CREATE INDEX IF NOT EXISTS idx_contact_timeline_billable.*WHERE entity_type NOT IN").
		WillReturnResult(sqlmock.NewResult(0, 0))
}

// The annotations statements are pinned by name rather than by the generic
// "CREATE ... IF NOT EXISTS" shape used below, so that dropping one of them
// fails here instead of being absorbed by the web analytics expectations. The
// unique index expectation also pins its partial predicate: without WHERE
// source_id IS NOT NULL the index is no longer the arbiter CreateFromSource
// names in its ON CONFLICT, and every automatic annotation raises 42P10.
func expectV38AnnotationsDDL(mock sqlmock.Sqlmock) {
	mock.ExpectExec("CREATE TABLE IF NOT EXISTS annotations").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("CREATE INDEX IF NOT EXISTS idx_annotations_annotated_at").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("CREATE UNIQUE INDEX IF NOT EXISTS idx_annotations_source .*WHERE source_id IS NOT NULL").
		WillReturnResult(sqlmock.NewResult(0, 0))
}

func expectV38WebAnalyticsDDL(mock sqlmock.Sqlmock) {
	for range schema.WebAnalyticsTableDefinitions() {
		mock.ExpectExec("(?s)CREATE (TABLE|INDEX) IF NOT EXISTS").WillReturnResult(sqlmock.NewResult(0, 0))
	}
}

func expectV38WebAnalyticsFunctionsDDL(mock sqlmock.Sqlmock) {
	// Upgrading workspaces must also pick up the webhook trigger body that keeps
	// bridged web goals from fanning out to third-party subscribers — the
	// new-workspace path installs the same function from the same source.
	mock.ExpectExec("(?s)CREATE OR REPLACE FUNCTION webhook_custom_events_trigger").
		WillReturnResult(sqlmock.NewResult(0, 0))
	// And the enrolment guard. A trigger outlives its automation being live — Pause drops it
	// only after writing the status, Delete discards a failed drop, and two concurrent
	// transitions can leave it installed against a paused row — so the function every
	// installed trigger calls is where "is this automation still running?" has to be asked.
	// The regex pins the guard, not just the install: a body that lost it would still match
	// on the name alone.
	mock.ExpectExec("(?s)CREATE OR REPLACE FUNCTION automation_enroll_contact.*status = 'live'").
		WillReturnResult(sqlmock.NewResult(0, 0))
}

func expectV38WebAnalyticsPartitionDDL(mock sqlmock.Sqlmock) {
	now := time.Now().UTC()
	for _, month := range []time.Time{now, now.AddDate(0, 1, 0)} {
		for _, table := range schema.WebAnalyticsTableNames {
			mock.ExpectExec(regexp.QuoteMeta(schema.WebAnalyticsPartitionName(table, month)) + " PARTITION OF").
				WillReturnResult(sqlmock.NewResult(0, 0))
		}
	}
}

func TestV38Migration_UpdateWorkspace(t *testing.T) {
	workspace := &domain.Workspace{ID: "ws1"}

	t.Run("creates parents, indexes, and current+next partitions", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer db.Close()

		expectV38WorkspaceDDL(mock)

		m := &V38Migration{}
		require.NoError(t, m.UpdateWorkspace(context.Background(), &config.Config{}, workspace, db))
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("re-run is harmless (every statement is IF NOT EXISTS)", func(t *testing.T) {
		for _, stmt := range schema.WebAnalyticsTableDefinitions() {
			assert.Contains(t, stmt, "IF NOT EXISTS")
		}
		for _, stmt := range schema.AnnotationsTableDefinitions() {
			assert.Contains(t, stmt, "IF NOT EXISTS")
		}
		for _, stmt := range schema.UsageTableDefinitions() {
			assert.Contains(t, stmt, "IF NOT EXISTS")
		}
		// expectV38AnnotationsDDL and expectV38UsageDDL name each of their
		// statements individually, so an extra definition would arrive there
		// unexpected.
		require.Len(t, schema.AnnotationsTableDefinitions(), 3)
		require.Len(t, schema.UsageTableDefinitions(), 2)
		assert.Contains(t, schema.WebAnalyticsPartitionDDL("web_sessions", time.Now()), "IF NOT EXISTS")

		// And executing twice issues the same idempotent statements again.
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer db.Close()
		expectV38WorkspaceDDL(mock)
		expectV38WorkspaceDDL(mock)

		m := &V38Migration{}
		require.NoError(t, m.UpdateWorkspace(context.Background(), &config.Config{}, workspace, db))
		require.NoError(t, m.UpdateWorkspace(context.Background(), &config.Config{}, workspace, db))
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("surfaces DDL failures with the workspace id", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer db.Close()

		// The first statement UpdateWorkspace issues is the annotations CREATE TABLE;
		// this pins the error wrapping, not which table failed.
		mock.ExpectExec("(?s)CREATE (TABLE|INDEX) IF NOT EXISTS").WillReturnError(errors.New("boom"))

		m := &V38Migration{}
		err = m.UpdateWorkspace(context.Background(), &config.Config{}, workspace, db)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "ws1")
		assert.Contains(t, err.Error(), "boom")
	})
}
