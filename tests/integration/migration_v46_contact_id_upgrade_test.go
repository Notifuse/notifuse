package integration

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"testing"
	"time"

	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/config"
	intdb "github.com/Notifuse/notifuse/internal/database"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/migrations"
	"github.com/Notifuse/notifuse/tests/testutil"
)

// These tests run the upgrade to 46.0 the way a start of Notifuse does, through the migration
// manager, on a throwaway installation: a system database, and workspace databases built from
// the schema Notifuse 45 created.

// newV45WorkspaceIn registers a workspace in sys and gives its database the schema of 45.
func newV45WorkspaceIn(t *testing.T, admin *sql.DB, sys *migrationSystem, prefix string) (*domain.Workspace, *sql.DB) {
	t.Helper()
	id := uniqueID(prefix)
	name := sys.cfg.Database.Prefix + "_ws_" + id
	createEmptyDatabase(t, admin, name)
	db := openDatabase(t, &sys.cfg.Database, name)
	applyV45Schema(t, db)
	sys.register(t, id)
	return &domain.Workspace{ID: id}, db
}

func keyedByContactID(t *testing.T, db *sql.DB) bool {
	t.Helper()
	return queryInt(t, db, `SELECT count(*) FROM information_schema.columns WHERE table_schema = 'public' AND table_name = 'contacts' AND column_name = 'id'`) == 1
}

func codeVersionStamp(t *testing.T) string {
	t.Helper()
	codeVersion, err := migrations.GetCurrentCodeVersion()
	require.NoError(t, err)
	return fmt.Sprintf("%.0f", codeVersion)
}

// dumpWorkspaceSchema lists what a workspace database is made of, one line per column,
// constraint, index, function and trigger, sorted. Columns are compared as a set: an upgraded
// table has its new columns last, a new one has them where the definition puts them. The
// monthly partitions are left out: they depend on the day a database was created, and take
// their columns, indexes and triggers from their parent. NOT NULL shows on the column line;
// PostgreSQL 18 also records it as a named constraint, left out so that both versions agree.
func dumpWorkspaceSchema(t *testing.T, db *sql.DB) []string {
	t.Helper()
	var lines []string
	for _, query := range []string{
		`SELECT 'COLUMN ' || c.relname || '.' || a.attname || ' ' || format_type(a.atttypid, a.atttypmod)
		        || CASE WHEN a.attnotnull THEN ' NOT NULL' ELSE '' END
		        || COALESCE(' DEFAULT ' || pg_get_expr(d.adbin, d.adrelid), '')
		 FROM pg_class c
		 JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
		 LEFT JOIN pg_attrdef d ON d.adrelid = c.oid AND d.adnum = a.attnum
		 WHERE c.relnamespace = 'public'::regnamespace AND c.relkind IN ('r', 'p') AND NOT c.relispartition`,
		`SELECT 'CONSTRAINT ' || c.relname || ' ' || o.conname || ' ' || pg_get_constraintdef(o.oid)
		 FROM pg_constraint o
		 JOIN pg_class c ON c.oid = o.conrelid
		 WHERE c.relnamespace = 'public'::regnamespace AND NOT c.relispartition AND o.contype <> 'n'`,
		`SELECT 'INDEX ' || pg_get_indexdef(i.indexrelid)
		 FROM pg_index i
		 JOIN pg_class c ON c.oid = i.indrelid
		 WHERE c.relnamespace = 'public'::regnamespace AND NOT c.relispartition`,
		`SELECT 'FUNCTION ' || p.oid::regprocedure || E'\n' || pg_get_functiondef(p.oid)
		 FROM pg_proc p
		 WHERE p.pronamespace = 'public'::regnamespace AND p.prokind = 'f'
		   AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.objid = p.oid AND d.deptype = 'e')`,
		`SELECT 'TRIGGER ' || c.relname || ' enabled=' || t.tgenabled::text || ' ' || pg_get_triggerdef(t.oid)
		 FROM pg_trigger t
		 JOIN pg_class c ON c.oid = t.tgrelid
		 WHERE c.relnamespace = 'public'::regnamespace AND NOT c.relispartition AND NOT t.tgisinternal`,
	} {
		lines = append(lines, queryStrings(t, db, query)...)
	}
	sort.Strings(lines)
	return lines
}

// A workspace upgraded from 45 and a workspace created by 46 have the same schema: the same
// columns, keys, indexes, functions and triggers, under the same names.
func TestV46UpgradeGivesAWorkspaceTheSchemaOfANewOne(t *testing.T) {
	testutil.SkipIfShort(t)
	ctx := context.Background()
	admin := openAdmin(t, testDatabaseConfig())
	sys := newMigrationSystem(t, admin)
	dbCfg := &sys.cfg.Database

	_, upgraded := newV45WorkspaceIn(t, admin, sys, "v46up")
	// A few rows, so that the conversion has addresses to resolve and rows to rewrite.
	_, err := upgraded.ExecContext(ctx, `INSERT INTO contacts (email, external_id) VALUES ('ada@example.test', 'crm-1'), ('bob@example.test', '')`)
	require.NoError(t, err)
	_, err = upgraded.ExecContext(ctx, `INSERT INTO lists (id, name) VALUES ('news', 'News')`)
	require.NoError(t, err)
	seedWithoutTriggers(t, upgraded,
		`INSERT INTO contact_lists (email, list_id, status, created_at, updated_at) VALUES
			('ada@example.test', 'news', 'active', NOW(), NOW()), ('Bob@Example.test', 'news', 'active', NOW(), NOW())`,
		`INSERT INTO data_retention_erasure_queue (email, run_id) VALUES ('erased@example.test', gen_random_uuid())`)

	sys.setVersion(t, 45)
	require.NoError(t, sys.run(ctx))
	assert.Equal(t, codeVersionStamp(t), sys.version(t))
	require.True(t, keyedByContactID(t, upgraded))

	freshName := dbCfg.Prefix + "_ws_" + uniqueID("v46new")
	createEmptyDatabase(t, admin, freshName)
	fresh := openDatabase(t, dbCfg, freshName)
	require.NoError(t, intdb.InitializeWorkspaceDatabase(fresh))

	want, got := dumpWorkspaceSchema(t, fresh), dumpWorkspaceSchema(t, upgraded)
	require.Greater(t, len(want), 300, "the dump must cover the schema")
	t.Logf("%d schema lines compared", len(want))
	assert.Equal(t, want, got, "a workspace upgraded from 45 must have the schema of a new one")

	// The monthly partitions of the upgraded workspace took the new column from their parent.
	assert.Zero(t, queryInt(t, upgraded, `
		SELECT count(*) FROM pg_class c
		WHERE c.relnamespace = 'public'::regnamespace AND c.relispartition AND c.relkind = 'r'
		  AND c.relname ~ '^web_(sessions|pages|goals)_'
		  AND NOT EXISTS (SELECT 1 FROM pg_attribute a WHERE a.attrelid = c.oid AND a.attname = 'contact_id' AND NOT a.attisdropped)`))
}

func insertV45Broadcast(t *testing.T, db *sql.DB, id, status string, startedAt interface{}) {
	t.Helper()
	_, err := db.Exec(`
		INSERT INTO broadcasts (id, workspace_id, name, status, audience, schedule, test_settings, created_at, updated_at, started_at)
		VALUES ($1::text, 'ws', $1::text, $2, '{}', '{}', '{}', NOW(), NOW(), $3)`, id, status, startedAt)
	require.NoError(t, err)
}

func insertV45QueueRow(t *testing.T, db *sql.DB, broadcastID, status string, attempts, maxAttempts int) {
	t.Helper()
	_, err := db.Exec(`
		INSERT INTO email_queue (id, status, source_type, source_id, integration_id, provider_kind, contact_email, message_id, template_id, payload, attempts, max_attempts)
		VALUES (gen_random_uuid(), $2::text, 'broadcast', $1::text, 'int', 'smtp', 'ada@example.test', 'm-' || $1::text || '-' || $2::text, 'tpl', '{}', $3, $4)`,
		broadcastID, status, attempts, maxAttempts)
	require.NoError(t, err)
}

func insertSendTask(t *testing.T, sys *migrationSystem, workspaceID, broadcastID, status, state string, ran bool) {
	t.Helper()
	_, err := sys.db.Exec(`
		INSERT INTO tasks (id, workspace_id, type, status, state, created_at, updated_at, last_run_at, broadcast_id)
		VALUES (gen_random_uuid(), $1, 'send_broadcast', $2, $3::jsonb,
		        (NOW() AT TIME ZONE 'UTC') - INTERVAL '1 hour', NOW() AT TIME ZONE 'UTC',
		        CASE WHEN $4 THEN NOW() AT TIME ZONE 'UTC' END, $5)`,
		workspaceID, status, state, ran, broadcastID)
	require.NoError(t, err)
}

// An upgrade that finds an external_id held by several contacts, a broadcast that is sending
// or a segment that no longer compiles does not start: it says what to fix, changes nothing,
// and starts once that is fixed.
func TestV46UpgradeRefusesToStartAndChangesNothing(t *testing.T) {
	testutil.SkipIfShort(t)
	ctx := context.Background()
	admin := openAdmin(t, testDatabaseConfig())
	sys := newMigrationSystem(t, admin)

	ready, readyDB := newV45WorkspaceIn(t, admin, sys, "v46ok")
	workspace, db := newV45WorkspaceIn(t, admin, sys, "v46no")
	_ = ready

	_, err := db.ExecContext(ctx, `
		INSERT INTO contacts (email, external_id) VALUES
			('ada@example.test', 'dup'), ('bob@example.test', 'dup'),
			('cleo@example.test', ''), ('dana@example.test', ''), ('eve@example.test', NULL), ('fay@example.test', NULL)`)
	require.NoError(t, err)

	now := sql.NullTime{}
	require.NoError(t, db.QueryRowContext(ctx, `SELECT NOW()`).Scan(&now.Time))
	now.Valid = true

	// Broadcasts that do not block: nothing was sent, or everything was.
	insertV45Broadcast(t, db, "ok-draft", "draft", nil)
	insertV45Broadcast(t, db, "ok-scheduled", "scheduled", nil)
	insertSendTask(t, sys, workspace.ID, "ok-scheduled", "pending", `{"send_broadcast":{"recipient_offset":0,"enqueued_count":0}}`, false)
	insertV45Broadcast(t, db, "ok-processed", "processed", now)
	insertV45QueueRow(t, db, "ok-processed", "sent", 1, 3)
	insertV45QueueRow(t, db, "ok-processed", "failed", 3, 3)
	// The provider refused it for good: nothing retries it, though it has attempts left.
	insertV45Broadcast(t, db, "ok-refused", "processed", now)
	insertV45QueueRow(t, db, "ok-refused", "failed", 1, 3)
	insertV45Broadcast(t, db, "ok-cancelled", "cancelled", now)
	insertSendTask(t, sys, workspace.ID, "ok-cancelled", "completed", `{"send_broadcast":{"recipient_offset":40,"last_processed_email":"m@example.test"}}`, true)
	insertV45Broadcast(t, db, "ok-failed", "failed", now)

	// Broadcasts that block, each for one reason.
	for _, status := range []string{"processing", "paused", "testing", "test_completed", "winner_selected", "sending"} {
		insertV45Broadcast(t, db, "no-status-"+status, status, now)
	}
	insertV45Broadcast(t, db, "no-queue-pending", "processed", now)
	insertV45QueueRow(t, db, "no-queue-pending", "pending", 0, 3)
	insertV45Broadcast(t, db, "no-queue-retry", "cancelled", now)
	insertV45QueueRow(t, db, "no-queue-retry", "failed", 1, 3)
	_, err = db.ExecContext(ctx, `UPDATE email_queue SET next_retry_at = NOW() + INTERVAL '1 hour' WHERE source_id = 'no-queue-retry'`)
	require.NoError(t, err)
	insertV45Broadcast(t, db, "no-started-at", "scheduled", now)
	insertV45Broadcast(t, db, "no-started-queued", "draft", nil)
	insertV45QueueRow(t, db, "no-started-queued", "sent", 1, 3)
	insertV45Broadcast(t, db, "no-started-history", "scheduled", nil)
	seedWithoutTriggers(t, db, `
		INSERT INTO message_history (id, contact_email, broadcast_id, template_id, template_version, channel, message_data, sent_at, created_at, updated_at)
		VALUES ('m1', 'ada@example.test', 'no-started-history', 'tpl', 1, 'email', '{}', NOW(), NOW(), NOW())`)
	insertV45Broadcast(t, db, "no-task-ran", "scheduled", nil)
	insertSendTask(t, sys, workspace.ID, "no-task-ran", "pending", `{}`, true)
	insertV45Broadcast(t, db, "no-task-cursor", "scheduled", nil)
	insertSendTask(t, sys, workspace.ID, "no-task-cursor", "paused", `{"send_broadcast":{"last_processed_email":"m@example.test"}}`, false)
	insertV45Broadcast(t, db, "no-task-offset", "scheduled", nil)
	insertSendTask(t, sys, workspace.ID, "no-task-offset", "pending", `{"send_broadcast":{"recipient_offset":12}}`, false)
	// A task of another workspace says nothing about this one.
	insertV45Broadcast(t, db, "ok-other-workspace", "scheduled", nil)
	insertSendTask(t, sys, "elsewhere", "ok-other-workspace", "running", `{}`, true)

	_, err = db.ExecContext(ctx, `
		INSERT INTO segments (id, name, color, tree, timezone, version, status, generated_sql, generated_args) VALUES
			('fine', 'Fine', 'blue',
			 '{"kind":"leaf","leaf":{"source":"contacts","contact":{"filters":[{"field_name":"country","field_type":"string","operator":"equals","string_values":["FR"]}]}}}',
			 'UTC', 1, 'active', 'SELECT email FROM contacts WHERE country = $1', '["FR"]'),
			('broken', 'Broken', 'red', '{"kind":"leaf"}', 'UTC', 1, 'active', 'SELECT email FROM contacts', '[]'),
			('odd', 'Odd status', 'red', '{"kind":"leaf"}', 'UTC', 1, 'archived', 'SELECT email FROM contacts', '[]'),
			('gone', 'Deleted', 'red', '{"kind":"leaf"}', 'UTC', 1, 'deleted', 'SELECT email FROM contacts', '[]')`)
	require.NoError(t, err)

	sys.setVersion(t, 45)
	err = sys.run(ctx)
	require.Error(t, err)
	var refusal *migrations.PrecheckError
	require.True(t, errors.As(err, &refusal), "the upgrade must be refused by the precheck, got: %v", err)

	broadcast := func(id, status, state string) string {
		fix := "With the previous version of Notifuse, let it finish or cancel it, then start the upgrade again."
		if status == "draft" {
			fix = "With the previous version of Notifuse, delete it, then start the upgrade again."
		}
		return fmt.Sprintf("workspace %s: broadcast %q (%s, status %s) %s. %s", workspace.ID, id, id, status, state, fix)
	}
	const sending, queue, started = "is sending, paused or in an A/B test", "still has emails in the queue", "has started sending"
	require.Len(t, refusal.Reasons, 17)
	assert.Contains(t, refusal.Reasons[0], fmt.Sprintf(`workspace %s: 1 external_id value(s) are held by several contacts`, workspace.ID))
	assert.Contains(t, refusal.Reasons[0], `they are "dup" (2 contacts).`)
	assert.Equal(t, []string{
		broadcast("no-queue-pending", "processed", queue),
		broadcast("no-queue-retry", "cancelled", queue),
		broadcast("no-started-at", "scheduled", started),
		broadcast("no-started-history", "scheduled", started),
		broadcast("no-started-queued", "draft", started),
		broadcast("no-status-paused", "paused", sending),
		broadcast("no-status-processing", "processing", sending),
		broadcast("no-status-sending", "sending", sending),
		broadcast("no-status-test_completed", "test_completed", sending),
		broadcast("no-status-testing", "testing", sending),
		broadcast("no-status-winner_selected", "winner_selected", sending),
		broadcast("no-task-cursor", "scheduled", started),
		broadcast("no-task-offset", "scheduled", started),
		broadcast("no-task-ran", "scheduled", started),
	}, refusal.Reasons[1:15])
	assert.Contains(t, refusal.Reasons[15], fmt.Sprintf(`workspace %s: segment "Broken" (broken) cannot be recompiled: `, workspace.ID))
	assert.Contains(t, refusal.Reasons[16], fmt.Sprintf(`workspace %s: segment "Odd status" (odd) cannot be recompiled: `, workspace.ID),
		"every segment the conversion recompiles is checked, whatever its status")

	// Nothing changed, in the workspace that blocks or in the one that was ready.
	assert.Equal(t, "45", sys.version(t))
	assert.False(t, keyedByContactID(t, db))
	assert.False(t, keyedByContactID(t, readyDB), "no workspace is converted while another one blocks the upgrade")

	// The operator fixes what was listed, with the previous version, and starts again.
	_, err = db.ExecContext(ctx, `UPDATE contacts SET external_id = NULL WHERE email = 'bob@example.test'`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `UPDATE broadcasts SET status = 'cancelled' WHERE id LIKE 'no-%'`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `DELETE FROM email_queue WHERE status IN ('pending', 'failed') AND source_id LIKE 'no-%'`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `UPDATE segments SET status = 'deleted' WHERE id IN ('broken', 'odd')`)
	require.NoError(t, err)

	require.NoError(t, sys.run(ctx))
	assert.Equal(t, codeVersionStamp(t), sys.version(t))
	assert.True(t, keyedByContactID(t, db))
	assert.True(t, keyedByContactID(t, readyDB))
	assert.Equal(t, 1, queryInt(t, db, `SELECT count(*) FROM contacts WHERE external_id = 'dup'`))
}

// The precheck runs before the migrations of every version between the database's and 46:
// it reads a workspace that does not have yet the queue, the start date of a broadcast or
// external_id, and says what it can tell from what is there.
func TestV46PrecheckReadsAWorkspaceOfAnEarlierShape(t *testing.T) {
	testutil.SkipIfShort(t)
	ctx := context.Background()
	admin := openAdmin(t, testDatabaseConfig())
	sys := newMigrationSystem(t, admin)

	workspace, db := newV45WorkspaceIn(t, admin, sys, "v46old")
	_, err := db.ExecContext(ctx, `INSERT INTO contacts (email, external_id) VALUES ('ada@example.test', 'dup'), ('bob@example.test', 'dup')`)
	require.NoError(t, err)
	insertV45Broadcast(t, db, "processing", "processing", nil)
	insertV45Broadcast(t, db, "scheduled", "scheduled", nil)
	insertV45Broadcast(t, db, "sent", "sent", nil)
	seedWithoutTriggers(t, db, `
		INSERT INTO message_history (id, contact_email, broadcast_id, template_id, template_version, channel, message_data, sent_at, created_at, updated_at)
		VALUES ('m1', 'ada@example.test', 'scheduled', 'tpl', 1, 'email', '{}', NOW(), NOW(), NOW()),
		       ('m2', 'ada@example.test', 'sent', 'tpl', 1, 'email', '{}', NOW(), NOW(), NOW())`)
	for _, statement := range []string{
		`DROP TABLE email_queue CASCADE`,
		`ALTER TABLE broadcasts DROP COLUMN started_at`,
		`ALTER TABLE contacts DROP COLUMN external_id`,
		`DROP TABLE contact_segments, contact_segment_queue, segments CASCADE`,
	} {
		_, err := db.ExecContext(ctx, statement)
		require.NoError(t, err, statement)
	}

	reasons, err := (&migrations.V46Migration{}).Precheck(ctx, &config.Config{}, sys.db, workspace, db)
	require.NoError(t, err)
	require.Len(t, reasons, 2)
	assert.Contains(t, reasons[0], `broadcast "processing" (processing, status processing) is sending, paused or in an A/B test`)
	assert.Contains(t, reasons[1], `broadcast "scheduled" (scheduled, status scheduled) has started sending`)

	t.Run("a database that is no workspace gives no reason", func(t *testing.T) {
		name := sys.cfg.Database.Prefix + "_ws_" + uniqueID("v46none")
		createEmptyDatabase(t, admin, name)
		other := openDatabase(t, &sys.cfg.Database, name)
		_, err := other.ExecContext(ctx, `CREATE TABLE unrelated (id int)`)
		require.NoError(t, err)
		reasons, err := (&migrations.V46Migration{}).Precheck(ctx, &config.Config{}, sys.db, &domain.Workspace{ID: "none"}, other)
		require.NoError(t, err)
		assert.Empty(t, reasons)
	})
}

// The tasks that walked contacts in the order of their address restart from the first
// contact, counters included; every other task is left as it was, and so is everything on a
// second run.
func TestV46SystemPartRestartsTheTasksThatWalkedContactsByAddress(t *testing.T) {
	testutil.SkipIfShort(t)
	ctx := context.Background()
	admin := openAdmin(t, testDatabaseConfig())
	sys := newMigrationSystem(t, admin)

	tasks := []struct {
		name, taskType, status string
		state                  interface{}
		wantState              string // empty: unchanged
	}{
		{"segment build with a cursor", "build_segment", "pending",
			`{"progress": 12, "build_segment": {"segment_id": "s", "version": 2, "last_email": "m@example.test", "contact_offset": 500, "processed_count": 500, "matched_count": 20, "total_contacts": 900}}`,
			`{"build_segment": {"segment_id": "s", "version": 2, "contact_offset": 0, "processed_count": 0, "matched_count": 0, "total_contacts": 900}}`},
		{"segment build saved before the cursor existed", "build_segment", "paused",
			`{"build_segment": {"segment_id": "s", "contact_offset": 100, "processed_count": 100, "matched_count": 3}}`,
			`{"build_segment": {"segment_id": "s", "contact_offset": 0, "processed_count": 0, "matched_count": 0}}`},
		{"failed segment build, which a retry resumes", "build_segment", "failed",
			`{"build_segment": {"segment_id": "s", "last_email": "m@example.test", "contact_offset": 7, "processed_count": 7, "matched_count": 1}}`,
			`{"build_segment": {"segment_id": "s", "contact_offset": 0, "processed_count": 0, "matched_count": 0}}`},
		{"finished segment build", "build_segment", "completed",
			`{"build_segment": {"segment_id": "s", "last_email": "z@example.test", "contact_offset": 900, "processed_count": 900, "matched_count": 31}}`, ""},
		{"segment build already walking by id", "build_segment", "pending",
			`{"build_segment": {"segment_id": "s", "last_contact_id": "0193f0a0-0000-7000-8000-000000000001", "contact_offset": 300, "processed_count": 300, "matched_count": 7}}`, ""},
		{"segment build that has not started", "build_segment", "pending",
			`{"build_segment": {"segment_id": "s", "contact_offset": 0, "processed_count": 0, "matched_count": 0}}`, ""},
		{"segment build with a state that is no object", "build_segment", "pending", `{"build_segment": "garbage"}`, ""},
		{"segment build with no state", "build_segment", "pending", nil, ""},
		{"engagement backfill with a cursor", "data_retention_backfill", "pending",
			`{"progress": 40, "data_retention_backfill": {"after_email": "k@example.test", "contacts": 40, "engaged": 12}}`,
			`{"data_retention_backfill": {"contacts": 0, "engaged": 0}}`},
		{"finished engagement backfill", "data_retention_backfill", "completed",
			`{"data_retention_backfill": {"after_email": "z@example.test", "contacts": 90, "engaged": 30}}`, ""},
		{"engagement backfill that has not started", "data_retention_backfill", "pending",
			`{"data_retention_backfill": {"contacts": 0, "engaged": 0}}`, ""},
		// A send in flight is not restarted: the precheck refuses the upgrade instead.
		{"send of a broadcast", "send_broadcast", "paused",
			`{"send_broadcast": {"last_processed_email": "m@example.test", "recipient_offset": 40}}`, ""},
	}
	for _, task := range tasks {
		_, err := sys.db.ExecContext(ctx, `
			INSERT INTO tasks (id, workspace_id, type, status, progress, state, error_message, created_at, updated_at)
			VALUES (gen_random_uuid(), 'ws', $1, $2, 55, $3::jsonb, $4, '2026-11-01 10:00:00', '2026-11-01 10:00:00')`,
			task.taskType, task.status, task.state, task.name)
		require.NoError(t, err, task.name)
	}

	runSystemPart := func() {
		tx, err := sys.db.BeginTx(ctx, nil)
		require.NoError(t, err)
		defer func() { _ = tx.Rollback() }()
		require.NoError(t, (&migrations.V46Migration{}).UpdateSystem(ctx, &config.Config{}, tx))
		require.NoError(t, tx.Commit())
	}
	snapshot := func() []string {
		return queryStrings(t, sys.db, `SELECT error_message || ' | ' || progress || ' | ' || COALESCE(state::text, 'null') || ' | ' || updated_at FROM tasks ORDER BY error_message`)
	}

	runSystemPart()

	for _, task := range tasks {
		var unchanged bool
		var progress float64
		var sameState sql.NullBool
		want := task.wantState
		if want == "" {
			if s, ok := task.state.(string); ok {
				want = s
			}
		}
		require.NoError(t, sys.db.QueryRowContext(ctx, `
			SELECT updated_at = '2026-11-01 10:00:00', progress, state = $2::jsonb FROM tasks WHERE error_message = $1`,
			task.name, sql.NullString{String: want, Valid: want != ""}).Scan(&unchanged, &progress, &sameState))
		if task.wantState == "" {
			assert.True(t, unchanged, "%s: must be left alone", task.name)
			assert.Equal(t, 55.0, progress, task.name)
			if want != "" {
				assert.True(t, sameState.Bool, "%s: its state must not change", task.name)
			}
			continue
		}
		assert.False(t, unchanged, "%s: must restart", task.name)
		assert.Zero(t, progress, task.name)
		assert.True(t, sameState.Bool, "%s: state is %s", task.name,
			queryString(t, sys.db, `SELECT state::text FROM tasks WHERE error_message = $1`, task.name))
	}

	after := snapshot()
	runSystemPart()
	assert.Equal(t, after, snapshot(), "a second run changes nothing")
}

// Between the precheck and the conversion of a workspace, an instance of the previous version
// that was not stopped can still start a send or write a duplicate. Under its locks the
// conversion looks again, and leaves the workspace exactly as it was.
func TestV46ConversionLeavesAWorkspaceThatChangedSinceThePrecheck(t *testing.T) {
	testutil.SkipIfShort(t)
	ctx := context.Background()
	admin := openAdmin(t, testDatabaseConfig())
	sys := newMigrationSystem(t, admin)

	for name, change := range map[string]struct {
		statement string
		says      string
	}{
		"a broadcast started": {
			`INSERT INTO broadcasts (id, workspace_id, name, status, audience, schedule, test_settings, created_at, updated_at)
			 VALUES ('b1', 'ws', 'Launch', 'processing', '{}', '{}', '{}', NOW(), NOW())`,
			`broadcast "Launch" (b1, status processing) is sending, paused or in an A/B test`},
		"a duplicated external_id was written": {
			`UPDATE contacts SET external_id = 'crm-1' WHERE email = 'bob@example.test'`,
			`1 external_id value(s) are held by several contacts`},
	} {
		t.Run(name, func(t *testing.T) {
			workspace, db := newV45WorkspaceIn(t, admin, sys, "v46chg")
			_, err := db.ExecContext(ctx, `INSERT INTO contacts (email, external_id) VALUES ('ada@example.test', 'crm-1'), ('bob@example.test', ''), ('cleo@example.test', '')`)
			require.NoError(t, err)

			reasons, err := (&migrations.V46Migration{}).Precheck(ctx, &config.Config{}, sys.db, workspace, db)
			require.NoError(t, err)
			require.Empty(t, reasons)

			_, err = db.ExecContext(ctx, change.statement)
			require.NoError(t, err)
			before := dumpWorkspaceSchema(t, db)
			timeline := queryInt(t, db, `SELECT count(*) FROM contact_timeline`)
			emptyExternalIDs := queryInt(t, db, `SELECT count(*) FROM contacts WHERE external_id = ''`)
			require.Positive(t, emptyExternalIDs)

			err = runV46Workspace(t, db, workspace)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "the workspace changed since it was checked, nothing was changed in it: workspace "+workspace.ID)
			assert.Contains(t, err.Error(), change.says)

			assert.Equal(t, before, dumpWorkspaceSchema(t, db), "the schema, its triggers and their state are as they were")
			assert.Equal(t, timeline, queryInt(t, db, `SELECT count(*) FROM contact_timeline`))
			assert.Equal(t, emptyExternalIDs, queryInt(t, db, `SELECT count(*) FROM contacts WHERE external_id = ''`), "an empty external_id is still as 45 wrote it")
		})
	}
}

// An upgrade stopped on one workspace (here by a session of the previous version that still
// holds a table) keeps the workspaces it already converted, leaves the version where it was,
// and finishes when Notifuse starts again.
func TestV46UpgradeStoppedOnOneWorkspaceFinishesAtTheNextStart(t *testing.T) {
	testutil.SkipIfShort(t)
	ctx := context.Background()
	admin := openAdmin(t, testDatabaseConfig())
	sys := newMigrationSystem(t, admin)

	_, firstDB := newV45WorkspaceIn(t, admin, sys, "v46first")
	_, secondDB := newV45WorkspaceIn(t, admin, sys, "v46second")
	for _, db := range []*sql.DB{firstDB, secondDB} {
		_, err := db.ExecContext(ctx, `INSERT INTO contacts (email) VALUES ('ada@example.test')`)
		require.NoError(t, err)
	}
	// A segment build that had a cursor by address: the system part restarts it, in the
	// transaction the failure rolls back.
	_, err := sys.db.ExecContext(ctx, `
		INSERT INTO tasks (id, workspace_id, type, status, state, created_at, updated_at)
		VALUES (gen_random_uuid(), 'ws', 'build_segment', 'pending', '{"build_segment": {"last_email": "m@example.test", "contact_offset": 5}}', NOW(), NOW())`)
	require.NoError(t, err)

	// What an instance of 45 that was not stopped does: it holds a table of the second
	// workspace in a transaction.
	holder, err := secondDB.Conn(ctx)
	require.NoError(t, err)
	defer func() { _ = holder.Close() }()
	_, err = holder.ExecContext(ctx, `BEGIN`)
	require.NoError(t, err)
	_, err = holder.ExecContext(ctx, `LOCK TABLE contact_lists IN ROW EXCLUSIVE MODE`)
	require.NoError(t, err)

	sys.setVersion(t, 45)
	err = sys.run(ctx)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "contact identity (v46): lock the tables:")
	assert.Contains(t, err.Error(), "lock timeout", "the wait behind the other session is bounded")

	assert.Equal(t, "45", sys.version(t))
	assert.True(t, keyedByContactID(t, firstDB), "a converted workspace stays converted")
	assert.False(t, keyedByContactID(t, secondDB))
	assert.Equal(t, 1, queryInt(t, sys.db, `SELECT count(*) FROM tasks WHERE state->'build_segment' ? 'last_email'`),
		"the system part went back with its transaction")
	firstID := queryString(t, firstDB, `SELECT id::text FROM contacts WHERE email = 'ada@example.test'`)

	_, err = holder.ExecContext(ctx, `ROLLBACK`)
	require.NoError(t, err)

	require.NoError(t, sys.run(ctx))
	assert.Equal(t, codeVersionStamp(t), sys.version(t))
	assert.True(t, keyedByContactID(t, secondDB))
	assert.Equal(t, firstID, queryString(t, firstDB, `SELECT id::text FROM contacts WHERE email = 'ada@example.test'`),
		"the workspace converted by the first start is not converted again")
	assert.Zero(t, queryInt(t, sys.db, `SELECT count(*) FROM tasks WHERE state->'build_segment' ? 'last_email'`))
}

// A database several versions behind runs every migration in between, then 46.0. The
// migrations before 46 no longer recompile segments or rebuild automation triggers themselves
// (their compiler now writes queries by contact id, which a workspace still keyed by email
// could not run): 46.0 does it for all of them, once the workspace is converted.
//
// The workspace here has the tables of 45, since that is the only earlier schema kept as a
// fixture, with the data of the older version: the kinds 36.0 renamed, queries and triggers by
// email. What these runs show is that the chain of migrations ends on a converted, working
// workspace whatever version it starts from.
func TestV46UpgradeFromEarlierVersions(t *testing.T) {
	testutil.SkipIfShort(t)
	ctx := context.Background()
	admin := openAdmin(t, testDatabaseConfig())

	for _, from := range []float64{35, 43, 44} {
		t.Run(fmt.Sprintf("from %.0f", from), func(t *testing.T) {
			sys := newMigrationSystem(t, admin)
			workspace, db := newV45WorkspaceIn(t, admin, sys, "v46from")

			clicked := "email.clicked"
			if from < 36 {
				clicked = "click_email" // the name 36.0 replaced
			}
			_, err := db.ExecContext(ctx, `INSERT INTO contacts (email, country) VALUES ('ada@example.test', 'FR'), ('bob@example.test', 'DE')`)
			require.NoError(t, err)
			_, err = db.ExecContext(ctx, `
				INSERT INTO segments (id, name, color, tree, timezone, version, status, generated_sql, generated_args) VALUES
					('fr', 'France', 'blue',
					 '{"kind":"leaf","leaf":{"source":"contacts","contact":{"filters":[{"field_name":"country","field_type":"string","operator":"equals","string_values":["FR"]}]}}}',
					 'UTC', 1, 'active', 'SELECT email FROM contacts WHERE country = $1', '["FR"]'),
					('clickers', 'Clickers', 'red',
					 '{"kind":"leaf","leaf":{"source":"contact_timeline","contact_timeline":{"kind":"`+clicked+`","count_operator":"at_least","count_value":1}}}',
					 'UTC', 1, 'active', 'SELECT email FROM contacts WHERE EXISTS (SELECT 1 FROM contact_timeline WHERE email = contacts.email)', '[]')`)
			require.NoError(t, err)
			_, err = db.ExecContext(ctx, `
				INSERT INTO automations (id, workspace_id, name, status, trigger_config, root_node_id)
				VALUES ('welcome', $1, 'Welcome', 'live', '{"event_kind":"contact.created","frequency":"once"}', 'n1')`, workspace.ID)
			require.NoError(t, err)
			_, err = db.ExecContext(ctx, `CREATE FUNCTION automation_trigger_welcome() RETURNS TRIGGER AS $$
				BEGIN
					PERFORM automation_enroll_contact('welcome', NEW.email, 'n1', 'once', '{}'::jsonb);
					RETURN NEW;
				END; $$ LANGUAGE plpgsql`)
			require.NoError(t, err)
			_, err = db.ExecContext(ctx, `CREATE TRIGGER automation_trigger_welcome AFTER INSERT ON contact_timeline
				FOR EACH ROW WHEN (NEW.kind = 'contact.created') EXECUTE FUNCTION automation_trigger_welcome()`)
			require.NoError(t, err)
			seedWithoutTriggers(t, db, `
				INSERT INTO contact_timeline (email, operation, entity_type, kind, created_at)
				VALUES ('ada@example.test', 'insert', 'message_history', '`+clicked+`', '2026-01-01')`)

			sys.setVersion(t, from)
			require.NoError(t, sys.run(ctx))
			assert.Equal(t, codeVersionStamp(t), sys.version(t))
			require.True(t, keyedByContactID(t, db))

			ada := queryString(t, db, `SELECT id::text FROM contacts WHERE email = 'ada@example.test'`)
			assert.Equal(t, 1, queryInt(t, db, `SELECT count(*) FROM contact_timeline WHERE contact_id = $1 AND kind = 'email.clicked'`, ada))

			// Every segment has the query this version compiles, and it runs.
			assert.Equal(t, "email.clicked", queryString(t, db, `SELECT tree->'leaf'->'contact_timeline'->>'kind' FROM segments WHERE id = 'clickers'`))
			for _, segment := range []struct{ id, member string }{{"fr", ada}, {"clickers", ada}} {
				var generated, args string
				require.NoError(t, db.QueryRowContext(ctx, `SELECT generated_sql, generated_args::text FROM segments WHERE id = $1`, segment.id).Scan(&generated, &args))
				assert.Contains(t, generated, "SELECT id FROM contacts", segment.id)
				assert.NotContains(t, generated, "email FROM contacts", segment.id)
				members := queryStrings(t, db, `SELECT id::text FROM contacts WHERE id IN (`+generated+`)`, segmentArgs(t, args)...)
				assert.Equal(t, []string{segment.member}, members, segment.id)
			}

			// The automation enrols again, by id.
			assert.Contains(t, queryString(t, db, `SELECT prosrc FROM pg_proc WHERE proname = 'automation_trigger_-welcome'`), "NEW.contact_id")
			assert.Equal(t, "live", queryString(t, db, `SELECT status FROM automations WHERE id = 'welcome'`))
			_, err = db.ExecContext(ctx, `INSERT INTO contacts (email) VALUES ('eve@example.test')`)
			require.NoError(t, err)
			assert.Equal(t, 1, queryInt(t, db, `
				SELECT count(*) FROM contact_automations j JOIN contacts c ON c.id = j.contact_id
				WHERE c.email = 'eve@example.test' AND j.automation_id = 'welcome'`))
		})
	}
}

// segmentArgs turns the stored arguments of a segment query into query arguments.
func segmentArgs(t *testing.T, stored string) []interface{} {
	t.Helper()
	var values []interface{}
	require.NoError(t, json.Unmarshal([]byte(stored), &values))
	return values
}

// An installation whose databases end long transactions (transaction_timeout) is upgraded all
// the same: the transactions of the upgrade outlive the limit. A session of the test holds a
// table of a workspace, so that the upgrade waits, inside its transactions, for longer than the
// limit. A second workspace has an empty database: the upgrade looks it up again in the system
// transaction, where one that had been ended meanwhile shows.
func TestV46UpgradeOutlivesTheTransactionTimeout(t *testing.T) {
	testutil.SkipIfShort(t)
	const limit, held = 500 * time.Millisecond, 1200 * time.Millisecond

	for name, tc := range map[string]struct {
		limitSystem bool   // the database the limit is set on: the system one, or the workspace's
		lock        string // what the session of the test takes on contacts
	}{
		// Readers pass, the exclusive lock of the conversion waits.
		"the transaction of the workspace":                         {lock: "ACCESS SHARE"},
		"the system transaction, while the workspace is converted": {limitSystem: true, lock: "ACCESS SHARE"},
		// Readers wait too: the checks made before anything is written.
		"the system transaction, while the workspace is checked": {limitSystem: true, lock: "ACCESS EXCLUSIVE"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			admin := openAdmin(t, testDatabaseConfig())
			sys := newMigrationSystem(t, admin)
			sys.setVersion(t, 45)
			workspace, db := newV45WorkspaceIn(t, admin, sys, "v46tt")
			_, err := db.ExecContext(ctx, `INSERT INTO contacts (email) VALUES ('ada@example.test')`)
			require.NoError(t, err)
			database := sys.cfg.Database.Prefix + "_ws_" + workspace.ID

			// Registered last, never updated: the upgrade reads it after the other.
			empty := uniqueID("v46zz")
			createEmptyDatabase(t, admin, sys.cfg.Database.Prefix+"_ws_"+empty)
			sys.register(t, empty)

			limited := database
			if tc.limitSystem {
				limited = sys.cfg.Database.DBName
			}
			_, err = admin.ExecContext(ctx, fmt.Sprintf(`ALTER DATABASE %s SET transaction_timeout = '%dms'`, pq.QuoteIdentifier(limited), limit.Milliseconds()))
			require.NoError(t, err)
			// The setting applies to new connections only.
			sys.db.SetMaxIdleConns(0)
			if tc.limitSystem {
				var setting string
				require.NoError(t, sys.db.QueryRowContext(ctx, `SHOW transaction_timeout`).Scan(&setting))
				require.Equal(t, "500ms", setting)
			}

			holder, err := db.BeginTx(ctx, nil)
			require.NoError(t, err)
			defer func() { _ = holder.Rollback() }()
			_, err = holder.ExecContext(ctx, `SELECT set_config('transaction_timeout', '0', true)`)
			require.NoError(t, err)
			_, err = holder.ExecContext(ctx, `LOCK TABLE contacts IN `+tc.lock+` MODE`)
			require.NoError(t, err)

			done := make(chan error, 1)
			go func() { done <- sys.run(ctx) }()

			require.Eventually(t, func() bool {
				var waiting int
				err := admin.QueryRowContext(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname = $1 AND wait_event_type = 'Lock'`, database).Scan(&waiting)
				return err == nil && waiting > 0
			}, 30*time.Second, 20*time.Millisecond, "the upgrade must wait for the table")
			time.Sleep(held)
			select {
			case err := <-done:
				require.FailNow(t, "the upgrade ended while the table was held", "%v", err)
			default:
			}
			require.NoError(t, holder.Commit())

			require.NoError(t, <-done)
			assert.Equal(t, codeVersionStamp(t), sys.version(t))
			assert.True(t, keyedByContactID(t, db))
		})
	}
}
