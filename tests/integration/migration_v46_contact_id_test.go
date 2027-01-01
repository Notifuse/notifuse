package integration

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/migrations"
	"github.com/Notifuse/notifuse/tests/testutil"
)

// newV45Workspace creates a workspace and gives its database the schema Notifuse 45 created
// (testdata/workspace_schema_v45.sql), in place of the current one.
func newV45Workspace(t *testing.T, suite *testutil.IntegrationTestSuite) (*domain.Workspace, *sql.DB) {
	t.Helper()
	ctx := context.Background()

	workspace, err := suite.DataFactory.CreateWorkspace()
	require.NoError(t, err)
	db, err := suite.DataFactory.GetWorkspaceDB(workspace.ID)
	require.NoError(t, err)

	_, err = db.ExecContext(ctx, `DROP SCHEMA public CASCADE; CREATE SCHEMA public`)
	require.NoError(t, err)
	applyV45Schema(t, db)
	return workspace, db
}

// applyV45Schema gives an empty database the workspace schema of Notifuse 45.
func applyV45Schema(t *testing.T, db *sql.DB) {
	t.Helper()
	ctx := context.Background()

	fixture, err := os.ReadFile("testdata/workspace_schema_v45.sql")
	require.NoError(t, err)
	for i, statement := range strings.Split(string(fixture), "\n-- statement\n") {
		if strings.TrimSpace(statement) == "" || i == 0 {
			continue // the header
		}
		_, err := db.ExecContext(ctx, statement)
		require.NoError(t, err, "statement %d of the 45 schema: %.120s", i, statement)
	}

	var keyedByEmail bool
	require.NoError(t, db.QueryRowContext(ctx, `
		SELECT NOT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name = 'contacts' AND column_name = 'id')
		   AND EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name = 'contact_lists' AND column_name = 'email')`).Scan(&keyedByEmail))
	require.True(t, keyedByEmail, "the fixture must build a workspace keyed by email")
}

// The rows of a workspace of 45 are written in SQL: the test factory writes through the
// repositories of this version, which read and write the schema of 46.

func insertV45Contact(t *testing.T, db *sql.DB, email string) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO contacts (email) VALUES ($1)`, email)
	require.NoError(t, err)
}

// insertV45Message writes an email sent to email, as the queue worker of 45 stored it, and
// returns its id.
func insertV45Message(t *testing.T, db *sql.DB, email string) string {
	t.Helper()
	id := uuid.New().String()
	_, err := db.Exec(`
		INSERT INTO message_history (id, contact_email, template_id, template_version, channel, message_data, sent_at)
		VALUES ($1, $2, 'tpl-v45', 1, 'email', '{}'::jsonb, NOW())`, id, email)
	require.NoError(t, err)
	return id
}

// insertV45Segment writes an active segment of every contact, compiled as 45 compiled it, and
// returns its id.
func insertV45Segment(t *testing.T, db *sql.DB, id string) string {
	t.Helper()
	_, err := db.Exec(`
		INSERT INTO segments (id, name, color, tree, timezone, version, status, generated_sql, generated_args, db_created_at, db_updated_at)
		VALUES ($1, $1, '#00BFFF', '{"kind":"leaf","leaf":{"source":"contacts","contact":{"filters":[{"field_name":"email","field_type":"string","operator":"is_set"}]}}}'::jsonb,
			'UTC', 1, 'active', 'SELECT email FROM contacts WHERE email IS NOT NULL', '[]'::jsonb, NOW(), NOW())`, id)
	require.NoError(t, err)
	return id
}

// insertV45TimelineEvent writes a timeline entry of a message, as the factory's
// CreateContactTimelineEvent does on the current schema.
func insertV45TimelineEvent(t *testing.T, db *sql.DB, email, kind string, changes string) {
	t.Helper()
	_, err := db.Exec(`
		INSERT INTO contact_timeline (email, operation, entity_type, kind, changes, created_at)
		VALUES ($1, 'insert', 'message_history', $2, $3::jsonb, NOW())`, email, kind, changes)
	require.NoError(t, err)
}

func countV45TimelineEvents(t *testing.T, db *sql.DB, email, kind string) int {
	t.Helper()
	return queryInt(t, db, `SELECT count(*) FROM contact_timeline WHERE email = $1 AND kind = $2`, email, kind)
}

// seedWithoutTriggers runs statements with every trigger and foreign key check off: the way
// to write rows the application of 45 could no longer write, but that older versions left.
func seedWithoutTriggers(t *testing.T, db *sql.DB, statements ...string) {
	t.Helper()
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	_, err = tx.ExecContext(ctx, `SET LOCAL session_replication_role = replica`)
	require.NoError(t, err)
	for _, statement := range statements {
		_, err := tx.ExecContext(ctx, statement)
		require.NoError(t, err, "%.200s", statement)
	}
	require.NoError(t, tx.Commit())
}

// insertV45Automation writes a live automation as 45 stored it, its nodes in the row. It
// installs no trigger: see installOldAutomationTrigger.
func insertV45Automation(t *testing.T, db *sql.DB, workspaceID, id, listID string, trigger map[string]interface{}, rootID string, nodes []map[string]interface{}) {
	t.Helper()
	triggerJSON, err := json.Marshal(trigger)
	require.NoError(t, err)
	nodesJSON, err := json.Marshal(nodes)
	require.NoError(t, err)
	_, err = db.Exec(`
		INSERT INTO automations (id, workspace_id, name, status, list_id, trigger_config, root_node_id, nodes)
		VALUES ($1, $2, $1, 'live', NULLIF($3, ''), $4, $5, $6)`,
		id, workspaceID, listID, triggerJSON, rootID, nodesJSON)
	require.NoError(t, err)
}

// installOldAutomationTrigger installs, for an automation of a workspace keyed by email, the
// trigger a version before 46 generated: a WHEN clause (when) and a body (body) that reads
// NEW.email. The function and the trigger take the generator's name for the automation.
func installOldAutomationTrigger(t *testing.T, db *sql.DB, automationID, when, body string) {
	t.Helper()
	name := strings.ToLower("automation_trigger_" + strings.ReplaceAll(automationID, "-", ""))
	_, err := db.Exec(`CREATE OR REPLACE FUNCTION ` + name + `() RETURNS TRIGGER AS $fn$
		BEGIN
			` + body + `
			RETURN NEW;
		END;
		$fn$ LANGUAGE plpgsql`)
	require.NoError(t, err)
	_, err = db.Exec(`CREATE TRIGGER ` + name + ` AFTER INSERT ON contact_timeline
		FOR EACH ROW WHEN (` + when + `) EXECUTE FUNCTION ` + name + `()`)
	require.NoError(t, err)
}

// runV46Workspace runs the workspace part of v46 the way the manager does: in one
// transaction, committed when it succeeds.
func runV46Workspace(t *testing.T, db *sql.DB, workspace *domain.Workspace) error {
	t.Helper()
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	if err := (&migrations.V46Migration{}).UpdateWorkspace(ctx, &config.Config{}, workspace, tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// runV47Workspace converts a workspace of 46, as the manager does once the secret key is checked.
func runV47Workspace(t *testing.T, suite *testutil.IntegrationTestSuite, db *sql.DB, workspace *domain.Workspace) {
	t.Helper()
	ctx := context.Background()
	migration := &migrations.V47Migration{}
	require.NoError(t, migration.CheckStart(ctx, suite.Config, suite.DBManager.GetDB()))
	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	require.NoError(t, migration.UpdateWorkspace(ctx, suite.Config, workspace, tx))
	require.NoError(t, tx.Commit())
}

func queryStrings(t *testing.T, db *sql.DB, query string, args ...interface{}) []string {
	t.Helper()
	rows, err := db.QueryContext(context.Background(), query, args...)
	require.NoError(t, err, query)
	defer func() { _ = rows.Close() }()
	out := []string{}
	for rows.Next() {
		var s sql.NullString
		require.NoError(t, rows.Scan(&s))
		out = append(out, s.String)
	}
	require.NoError(t, rows.Err())
	return out
}

func queryString(t *testing.T, db *sql.DB, query string, args ...interface{}) string {
	t.Helper()
	var s sql.NullString
	require.NoError(t, db.QueryRowContext(context.Background(), query, args...).Scan(&s), query)
	return s.String
}

func queryInt(t *testing.T, db *sql.DB, query string, args ...interface{}) int {
	t.Helper()
	var n int
	require.NoError(t, db.QueryRowContext(context.Background(), query, args...).Scan(&n), query)
	return n
}

// TestV46ContactIdentityConvertsAWorkspace builds a workspace as 45 left it, with rows only
// older versions could write (addresses in another case, rows of no contact), converts it,
// and reads every table back.
func TestV46ContactIdentityConvertsAWorkspace(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	suite := testutil.NewIntegrationTestSuite(t, appFactory)
	defer func() { suite.Cleanup() }()
	ctx := context.Background()

	workspace, db := newV45Workspace(t, suite)

	// A subscription to every event a conversion could wrongly announce.
	_, err := db.ExecContext(ctx, `
		INSERT INTO webhook_subscriptions (id, name, url, secret, settings)
		VALUES ('sub1', 'all', 'https://example.test/hook', 'secret', '{"event_types": [
			"contact.created", "contact.updated", "contact.deleted", "list.subscribed", "list.unsubscribed",
			"segment.joined", "segment.left", "custom_event.created", "custom_event.updated", "email.sent"]}')`)
	require.NoError(t, err)

	// The contacts, written the way 45 wrote them: their triggers run.
	_, err = db.ExecContext(ctx, `
		INSERT INTO contacts (email, external_id, first_name) VALUES
			('ada@example.test',   'crm-1', 'Ada'),
			('bob@example.test',   '',      'Bob'),
			('cleo@example.test',  NULL,    'Cleo'),
			('dana@example.test',  '',      'Dana')`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO lists (id, name) VALUES ('news', 'News'), ('promo', 'Promo')`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `
		INSERT INTO segments (id, name, color, tree, timezone, version, status, generated_sql, generated_args, last_error, last_error_at) VALUES
			('fr', 'France', 'blue',
			 '{"kind":"leaf","leaf":{"source":"contacts","contact":{"filters":[{"field_name":"country","field_type":"string","operator":"equals","string_values":["FR"]}]}}}',
			 'UTC', 1, 'active', 'SELECT email FROM contacts WHERE country = $1', '["FR"]',
			 '{"kind":"evaluation","email":"ada@example.test","cause":"boom"}', '2026-11-01 10:00:00+00'),
			('gone', 'Deleted', 'red', '{"kind":"leaf","leaf":{}}', 'UTC', 1, 'deleted', 'SELECT email FROM contacts', '[]', NULL, NULL),
			('err', 'Other error', 'red',
			 '{"kind":"leaf","leaf":{"source":"contacts","contact":{"filters":[{"field_name":"country","field_type":"string","operator":"equals","string_values":["DE"]}]}}}',
			 'UTC', 1, 'active', 'SELECT email FROM contacts WHERE country = $1', '["DE"]',
			 '{"kind":"evaluation","email":"nobody@example.test"}', '2026-11-02 10:00:00+00')`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `
		INSERT INTO automations (id, workspace_id, name, status, trigger_config, root_node_id) VALUES
			('live-plain',   $1, 'Welcome',  'live',   '{"event_kind":"contact.created","frequency":"once"}', 'n1'),
			('live-narrow',  $1, 'Renamed',  'live',   '{"event_kind":"contact.updated","frequency":"every_time"}', 'n1'),
			('live-unarmed', $1, 'Unarmed',  'live',   '{"event_kind":"contact.created","frequency":"once"}', 'n1'),
			('paused-stale', $1, 'Paused',   'paused', '{"event_kind":"contact.created","frequency":"once"}', 'n1')`, workspace.ID)
	require.NoError(t, err)
	// The triggers of 45: bodies that read NEW.email. live-narrow has a trigger that filters on
	// a changed field its stored configuration no longer names; paused-stale kept its trigger.
	for _, id := range []string{"liveplain", "livenarrow", "pausedstale"} {
		when := `NEW.kind = 'contact.created'`
		if id == "livenarrow" {
			when = `NEW.kind = 'contact.updated' AND NEW.changes ? 'first_name'`
		}
		_, err = db.ExecContext(ctx, `CREATE FUNCTION automation_trigger_`+id+`() RETURNS TRIGGER AS $$
			BEGIN
				PERFORM automation_enroll_contact('x', NEW.email, 'n1', 'once', '{}'::jsonb);
				RETURN NEW;
			END; $$ LANGUAGE plpgsql`)
		require.NoError(t, err)
		_, err = db.ExecContext(ctx, `CREATE TRIGGER automation_trigger_`+id+` AFTER INSERT ON contact_timeline
			FOR EACH ROW WHEN (`+when+`) EXECUTE FUNCTION automation_trigger_`+id+`()`)
		require.NoError(t, err)
	}
	// What a workspace created before 42 still has.
	_, err = db.ExecContext(ctx, `CREATE FUNCTION update_contact_lists_on_status_change() RETURNS TRIGGER AS $$
		BEGIN UPDATE contact_lists SET status = 'bounced' WHERE email = NEW.contact_email; RETURN NEW; END; $$ LANGUAGE plpgsql`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `CREATE TRIGGER message_history_status_trigger AFTER UPDATE ON message_history
		FOR EACH ROW EXECUTE FUNCTION update_contact_lists_on_status_change()`)
	require.NoError(t, err)

	seedWithoutTriggers(t, db,
		// Subscriptions: one of nobody, and two spellings of Dana on promo, the later one
		// unsubscribed.
		`INSERT INTO contact_lists (email, list_id, status, created_at, updated_at) VALUES
			('ada@example.test',   'news',  'active',       '2026-01-01', '2026-01-01'),
			('ghost@example.test', 'news',  'active',       '2026-01-01', '2026-01-01'),
			('dana@example.test',  'promo', 'active',       '2026-01-01', '2026-01-01'),
			('Dana@Example.test',  'promo', 'unsubscribed', '2026-02-01', '2026-02-01'),
			('DANA@example.test',  'news',  'active',       '2026-03-01', '2026-03-01')`,
		`INSERT INTO contact_segments (email, segment_id, version, matched_at) VALUES
			('ada@example.test',   'fr', 1, '2026-01-01'),
			('dana@example.test',  'fr', 1, '2026-02-01'),
			('Dana@Example.test',  'fr', 1, '2026-01-01'),
			('ghost@example.test', 'fr', 1, '2026-01-01')`,
		`DELETE FROM contact_segment_queue`,
		`INSERT INTO contact_segment_queue (email, queued_at) VALUES
			('ada@example.test',   '2026-01-01'),
			('Dana@Example.test',  '2026-01-01'),
			('DANA@example.test',  '2026-01-02'),
			('ghost@example.test', '2026-01-01')`,
		`INSERT INTO contact_engagement (email, last_engaged_at) VALUES
			('ada@example.test',   '2026-05-01'),
			('dana@example.test',  '2026-03-01'),
			('Dana@Example.test',  '2026-06-01'),
			('ghost@example.test', '2026-05-01')`,
		// Journeys: three of Dana in one automation at the same instant, a fourth one
		// microsecond later, and one of nobody with an execution.
		`INSERT INTO contact_automations (id, automation_id, contact_email, entered_at) VALUES
			('j-ada',   'live-plain', 'ada@example.test',   '2026-01-01 00:00:00+00'),
			('j-dana1', 'live-plain', 'dana@example.test',  '2026-01-01 00:00:00+00'),
			('j-dana2', 'live-plain', 'Dana@Example.test',  '2026-01-01 00:00:00+00'),
			('j-dana3', 'live-plain', 'DANA@example.test',  '2026-01-01 00:00:00+00'),
			('j-dana4', 'live-plain', 'dana@example.test',  '2026-01-01 00:00:00.000001+00'),
			('j-ghost', 'live-plain', 'ghost@example.test', '2026-01-01 00:00:00+00')`,
		`INSERT INTO automation_node_executions (id, contact_automation_id, automation_id, node_id, node_type, action) VALUES
			('e-ghost', 'j-ghost', 'live-plain', 'n1', 'trigger', 'entered'),
			('e-dana2', 'j-dana2', 'live-plain', 'n1', 'trigger', 'entered')`,
		`INSERT INTO automation_trigger_log (id, automation_id, contact_email, triggered_at) VALUES
			('t-ada',   'live-plain', 'ada@example.test',   '2026-01-01'),
			('t-dana1', 'live-plain', 'Dana@Example.test',  '2026-01-01'),
			('t-dana2', 'live-plain', 'DANA@example.test',  '2026-01-02'),
			('t-ghost', 'live-plain', 'ghost@example.test', '2026-01-01')`,
		`INSERT INTO contact_timeline (email, operation, entity_type, kind, created_at) VALUES
			('Dana@Example.test',  'insert', 'custom_event', 'custom_event.signup', '2026-01-01'),
			('ghost@example.test', 'insert', 'contact',      'contact.created',     '2026-01-01')`,
		`INSERT INTO custom_events (event_name, external_id, email, occurred_at) VALUES
			('signup', 'ev-ada',   'ada@example.test',   '2026-01-01'),
			('signup', 'ev-dana',  'Dana@Example.test',  '2026-01-01'),
			('signup', 'ev-ghost', 'ghost@example.test', '2026-01-01')`,
		// Addressed to an email: the exact holder is noted, nobody else.
		`INSERT INTO message_history (id, contact_email, template_id, template_version, channel, message_data, sent_at, created_at, updated_at) VALUES
			('m-ada',   'ada@example.test',   'tpl', 1, 'email', '{}', NOW(), NOW(), NOW()),
			('m-dana',  'Dana@Example.test',  'tpl', 1, 'email', '{}', NOW(), NOW(), NOW()),
			('m-ghost', 'ghost@example.test', 'tpl', 1, 'email', '{}', NOW(), NOW(), NOW())`,
		`INSERT INTO email_queue (id, source_type, source_id, integration_id, provider_kind, contact_email, message_id, template_id, payload) VALUES
			('q-ada',   'automation', 'live-plain', 'int', 'smtp', 'ada@example.test',   'm-1', 'tpl', '{}'),
			('q-ghost', 'automation', 'live-plain', 'int', 'smtp', 'ghost@example.test', 'm-2', 'tpl', '{}')`,
		`INSERT INTO inbound_webhook_events (id, type, source, integration_id, recipient_email, timestamp, raw_payload, created_at) VALUES
			(gen_random_uuid(), 'bounce', 'ses', 'int', 'ada@example.test',   NOW(), '{}', NOW()),
			(gen_random_uuid(), 'bounce', 'ses', 'int', 'ghost@example.test', NOW(), '{}', NOW())`,
		`INSERT INTO web_sessions (session_date, id, created_at, updated_at, contact_email) VALUES
			('2026-12-05', gen_random_uuid(), NOW(), NOW(), 'ada@example.test'),
			('2026-12-05', gen_random_uuid(), NOW(), NOW(), NULL),
			('2027-01-05', gen_random_uuid(), NOW(), NOW(), 'ghost@example.test')`,
		`INSERT INTO web_pages (session_date, session_id, page_number, entered_at, exited_at, contact_email) VALUES
			('2026-12-05', gen_random_uuid(), 1, NOW(), NOW(), 'ada@example.test'),
			('2026-12-05', gen_random_uuid(), 1, NOW(), NOW(), NULL)`,
		`INSERT INTO web_goals (session_date, session_id, goal_name, client_ts_ms, goal_at, contact_email) VALUES
			('2026-12-05', gen_random_uuid(), 'signup', 1, NOW(), 'ada@example.test')`,
		`INSERT INTO data_retention_erasure_queue (email, run_id) VALUES ('erased@example.test', gen_random_uuid())`,
		`INSERT INTO contact_opt_out_hashes (email_hash, list_id, status, opted_out_at, source) VALUES
			(contact_opt_out_hash('left@example.test'), 'news', 'unsubscribed', NOW(), 'delete')`,
	)

	timelineBefore := queryInt(t, db, `SELECT count(*) FROM contact_timeline`)
	deliveriesBefore := queryInt(t, db, `SELECT count(*) FROM webhook_deliveries`)
	require.Positive(t, deliveriesBefore, "the subscription must be one the triggers deliver to")

	reasons, err := (&migrations.V46Migration{}).Precheck(ctx, &config.Config{}, suite.DBManager.GetDB(), workspace, db)
	require.NoError(t, err)
	require.Empty(t, reasons, "nothing in this workspace blocks the upgrade")

	require.NoError(t, runV46Workspace(t, db, workspace))

	contactID := func(email string) string {
		return queryString(t, db, `SELECT id::text FROM contacts WHERE email = $1`, email)
	}
	ada, bob, dana := contactID("ada@example.test"), contactID("bob@example.test"), contactID("dana@example.test")

	t.Run("contacts have an id, a unique email and a unique external_id", func(t *testing.T) {
		assert.Equal(t, 4, queryInt(t, db, `SELECT count(DISTINCT id) FROM contacts`))
		assert.Equal(t, []string{"contacts_email_key", "contacts_pkey"},
			queryStrings(t, db, `SELECT conname FROM pg_constraint WHERE conrelid = 'contacts'::regclass AND contype IN ('p', 'u') ORDER BY conname`))
		assert.Equal(t, "PRIMARY KEY (id)", queryString(t, db, `SELECT pg_get_constraintdef(oid) FROM pg_constraint WHERE conname = 'contacts_pkey'`))
		// An empty external_id was no identifier: it is NULL now, so that Bob and Dana do
		// not collide on the unique index.
		assert.Equal(t, 0, queryInt(t, db, `SELECT count(*) FROM contacts WHERE external_id = ''`))
		assert.Equal(t, "crm-1", queryString(t, db, `SELECT external_id FROM contacts WHERE id = $1`, ada))
		assert.Equal(t,
			"CREATE UNIQUE INDEX contacts_external_id_key ON public.contacts USING btree (external_id) WHERE (external_id IS NOT NULL)",
			queryString(t, db, `SELECT indexdef FROM pg_indexes WHERE indexname = 'contacts_external_id_key'`))
		assert.Empty(t, queryStrings(t, db, `SELECT indexname FROM pg_indexes WHERE indexname = 'idx_contacts_external_id'`))
		_, err := db.ExecContext(ctx, `UPDATE contacts SET external_id = 'crm-1' WHERE id = $1`, bob)
		require.Error(t, err, "a second contact cannot take an external_id")
		assert.Contains(t, err.Error(), "contacts_external_id_key")
	})

	t.Run("subscriptions follow their contact, and the most restrictive status wins", func(t *testing.T) {
		assert.Equal(t, []string{ada + " news active", dana + " news active", dana + " promo unsubscribed"},
			queryStrings(t, db, `SELECT contact_id || ' ' || list_id || ' ' || status FROM contact_lists ORDER BY (SELECT email FROM contacts WHERE id = contact_id), list_id`))
		assert.Equal(t, "PRIMARY KEY (contact_id, list_id)",
			queryString(t, db, `SELECT pg_get_constraintdef(oid) FROM pg_constraint WHERE conname = 'contact_lists_pkey'`))
	})

	t.Run("segment memberships, the queue and engagement keep one row per contact", func(t *testing.T) {
		// The row at the contact's own spelling stays, whatever its date.
		assert.Equal(t, []string{ada + " 2026-01-01", dana + " 2026-02-01"},
			queryStrings(t, db, `SELECT contact_id || ' ' || matched_at::date FROM contact_segments ORDER BY (SELECT email FROM contacts WHERE id = contact_id)`))
		// No row at the contact's own spelling: the oldest stays.
		assert.Equal(t, []string{ada + " 2026-01-01", dana + " 2026-01-01"},
			queryStrings(t, db, `SELECT contact_id || ' ' || queued_at::date FROM contact_segment_queue ORDER BY (SELECT email FROM contacts WHERE id = contact_id)`))
		// The latest engagement is the contact's.
		assert.Equal(t, []string{ada + " 2026-05-01", dana + " 2026-06-01"},
			queryStrings(t, db, `SELECT contact_id || ' ' || last_engaged_at::date FROM contact_engagement ORDER BY (SELECT email FROM contacts WHERE id = contact_id)`))
	})

	t.Run("every journey is kept, and those that shared a start are moved apart", func(t *testing.T) {
		assert.Equal(t, []string{
			"j-ada " + ada + " 2026-01-01 00:00:00.000000",
			"j-dana1 " + dana + " 2026-01-01 00:00:00.000000",
			// The next microsecond is j-dana4's: j-dana2 takes the one after, j-dana3 the next.
			"j-dana2 " + dana + " 2026-01-01 00:00:00.000002",
			"j-dana3 " + dana + " 2026-01-01 00:00:00.000003",
			"j-dana4 " + dana + " 2026-01-01 00:00:00.000001",
		}, queryStrings(t, db, `SELECT id || ' ' || contact_id || ' ' || to_char(entered_at AT TIME ZONE 'UTC', 'YYYY-MM-DD HH24:MI:SS.US') FROM contact_automations ORDER BY id`))
		// The executions of a journey of nobody went with it; the others stay.
		assert.Equal(t, []string{"e-dana2"}, queryStrings(t, db, `SELECT id FROM automation_node_executions ORDER BY id`))
		assert.Equal(t, "UNIQUE (automation_id, contact_id, entered_at)",
			queryString(t, db, `SELECT pg_get_constraintdef(oid) FROM pg_constraint WHERE conname = 'contact_automations_automation_id_contact_id_entered_at_key'`))
	})

	t.Run("the trigger log keeps the oldest entry of a contact", func(t *testing.T) {
		assert.Equal(t, []string{"t-ada " + ada, "t-dana1 " + dana},
			queryStrings(t, db, `SELECT id || ' ' || contact_id FROM automation_trigger_log ORDER BY id`))
	})

	t.Run("the timeline and custom events follow their contact, and rows of nobody are gone", func(t *testing.T) {
		assert.Equal(t, 0, queryInt(t, db, `SELECT count(*) FROM contact_timeline t WHERE NOT EXISTS (SELECT 1 FROM contacts c WHERE c.id = t.contact_id)`))
		assert.Equal(t, timelineBefore-1, queryInt(t, db, `SELECT count(*) FROM contact_timeline`),
			"only the entry of nobody is deleted, and the conversion writes none")
		assert.Equal(t, dana, queryString(t, db, `SELECT contact_id::text FROM contact_timeline WHERE kind = 'custom_event.signup'`))
		assert.Equal(t, []string{"ev-ada " + ada, "ev-dana " + dana},
			queryStrings(t, db, `SELECT external_id || ' ' || contact_id FROM custom_events ORDER BY external_id`))
	})

	t.Run("what was addressed to an email keeps it, with the contact that holds it exactly", func(t *testing.T) {
		assert.Equal(t, []string{"m-ada ada@example.test " + ada, "m-dana Dana@Example.test ", "m-ghost ghost@example.test "},
			queryStrings(t, db, `SELECT id || ' ' || contact_email || ' ' || COALESCE(contact_id::text, '') FROM message_history ORDER BY id`))
		// A queued email of nobody would be sent without a check: it goes, its history stays.
		assert.Equal(t, []string{"q-ada " + ada},
			queryStrings(t, db, `SELECT id || ' ' || COALESCE(contact_id::text, '') FROM email_queue ORDER BY id`))
		assert.Equal(t, []string{"ada@example.test " + ada, "ghost@example.test "},
			queryStrings(t, db, `SELECT recipient_email || ' ' || COALESCE(contact_id::text, '') FROM inbound_webhook_events ORDER BY recipient_email`))
		for _, table := range []string{"web_sessions", "web_pages", "web_goals"} {
			assert.Equal(t, []string{ada}, queryStrings(t, db, `SELECT DISTINCT contact_id::text FROM `+table+` WHERE contact_id IS NOT NULL`), table)
			assert.Equal(t, 0, queryInt(t, db, `SELECT count(*) FROM `+table+` WHERE contact_id IS NOT NULL AND contact_email IS DISTINCT FROM 'ada@example.test'`), table)
		}
	})

	t.Run("an erasure request written before keeps its address and has no contact", func(t *testing.T) {
		assert.Equal(t, "erased@example.test  true", queryString(t, db,
			`SELECT email || ' ' || COALESCE(contact_id::text, '') || ' ' || (id IS NOT NULL AND run_id IS NOT NULL) FROM data_retention_erasure_queue`))
		// A manual deletion has no run, and two contacts deleted at one address leave two requests.
		_, err := db.ExecContext(ctx, `INSERT INTO data_retention_erasure_queue (email, contact_id) VALUES ('erased@example.test', gen_random_uuid())`)
		require.NoError(t, err)
	})

	t.Run("an opt-out hash can come from an email change", func(t *testing.T) {
		_, err := db.ExecContext(ctx, `INSERT INTO contact_opt_out_hashes (email_hash, list_id, status, opted_out_at, source)
			VALUES (contact_opt_out_hash('renamed@example.test'), 'news', 'unsubscribed', NOW(), 'rename')`)
		require.NoError(t, err)
		_, err = db.ExecContext(ctx, `INSERT INTO contact_opt_out_hashes (email_hash, list_id, status, opted_out_at, source)
			VALUES (contact_opt_out_hash('other@example.test'), 'news', 'unsubscribed', NOW(), 'import')`)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "contact_opt_out_hashes_source_check")
	})

	t.Run("the conversion announces nothing", func(t *testing.T) {
		assert.Equal(t, deliveriesBefore, queryInt(t, db, `SELECT count(*) FROM webhook_deliveries`))
		assert.Equal(t, 0, queryInt(t, db, `SELECT count(*) FROM contact_automations WHERE id NOT LIKE 'j-%'`))
	})

	t.Run("every trigger is enabled again, and the leftovers of before 42 are gone", func(t *testing.T) {
		assert.Empty(t, queryStrings(t, db, `SELECT tgname FROM pg_trigger WHERE NOT tgisinternal AND tgenabled <> 'O'`))
		assert.Empty(t, queryStrings(t, db, `SELECT tgname FROM pg_trigger WHERE tgname = 'message_history_status_trigger'`))
		assert.Empty(t, queryStrings(t, db, `SELECT proname FROM pg_proc WHERE proname IN ('update_contact_lists_on_status_change', 'v46_contact_id', 'v46_contact_id_exact', 'v46_move_colliding_journeys')`))
		assert.Empty(t, queryStrings(t, db, `SELECT tablename FROM pg_tables WHERE tablename = 'v46_loose_addresses'`))
	})

	t.Run("automation triggers are rebuilt for the id, or their automation is paused", func(t *testing.T) {
		// Only the automation that was live with a trigger its configuration still builds
		// has a trigger: the stale trigger of the paused one is gone with the others.
		assert.Equal(t, []string{"automation_trigger_-live-plain"},
			queryStrings(t, db, `SELECT tgname FROM pg_trigger WHERE tgname LIKE 'automation_trigger_%' ORDER BY tgname`))
		assert.Equal(t, []string{"automation_trigger_-live-plain"},
			queryStrings(t, db, `SELECT proname FROM pg_proc WHERE proname LIKE 'automation_trigger_%' ORDER BY proname`))
		body := queryString(t, db, `SELECT prosrc FROM pg_proc WHERE proname = 'automation_trigger_-live-plain'`)
		assert.Contains(t, body, "NEW.contact_id")
		assert.NotContains(t, body, "NEW.email")
		// A trigger installed before 44 enrolled without the event that fired it; the
		// rebuilt one passes it.
		assert.Contains(t, body, "'entity_id', NEW.entity_id")
		// The stored configuration of live-narrow no longer names the field its trigger
		// filtered on: rebuilding it would enrol on every update. It is paused instead.
		assert.Equal(t, []string{"live-narrow paused", "live-plain live", "live-unarmed live", "paused-stale paused"},
			queryStrings(t, db, `SELECT id || ' ' || status FROM automations ORDER BY id`))
		assert.Equal(t, []string{"automation_enroll_contact(character varying,uuid,character varying,character varying,jsonb)"},
			queryStrings(t, db, `SELECT oid::regprocedure::text FROM pg_proc WHERE proname = 'automation_enroll_contact'`))
	})

	t.Run("segments are recompiled and marked for a rebuild", func(t *testing.T) {
		assert.Equal(t, []string{"err SELECT id FROM contacts WHERE (country = $1) true", "fr SELECT id FROM contacts WHERE (country = $1) true", "gone SELECT email FROM contacts false"},
			queryStrings(t, db, `SELECT id || ' ' || generated_sql || ' ' || (recompute_after IS NOT NULL) FROM segments ORDER BY id`))
		// The contact an error names is noted by id; the error and its date stay.
		assert.Equal(t, ada+" boom 2026-11-01", queryString(t, db,
			`SELECT (last_error->>'contact_id') || ' ' || (last_error->>'cause') || ' ' || (last_error_at AT TIME ZONE 'UTC')::date FROM segments WHERE id = 'fr'`))
		assert.Equal(t, `{"kind": "evaluation", "email": "nobody@example.test"}`,
			queryString(t, db, `SELECT last_error::text FROM segments WHERE id = 'err'`))
	})

	t.Run("running it again changes nothing", func(t *testing.T) {
		before := queryString(t, db, `SELECT string_agg(id::text || email, ',' ORDER BY email) FROM contacts`)
		require.NoError(t, runV46Workspace(t, db, workspace))
		assert.Equal(t, before, queryString(t, db, `SELECT string_agg(id::text || email, ',' ORDER BY email) FROM contacts`))
		assert.Equal(t, []string{"automation_trigger_-live-plain"},
			queryStrings(t, db, `SELECT tgname FROM pg_trigger WHERE tgname LIKE 'automation_trigger_%' ORDER BY tgname`))
	})

	t.Run("legacy SQL identifiers fold ASCII I independently of the column locale", func(t *testing.T) {
		if queryInt(t, db, `SELECT count(*) FROM pg_collation WHERE collname='tr-x-icu'`) == 0 {
			t.Skip("Turkish ICU collation unavailable")
		}
		old, legacyDB := newV45Workspace(t, suite)
		_, err := legacyDB.Exec(`ALTER TABLE automations ALTER COLUMN id TYPE varchar(36) COLLATE "tr-x-icu"`)
		require.NoError(t, err)
		insertV45Automation(t, legacyDB, old.ID, "ID-1", "", map[string]interface{}{"event_kind": "contact.created", "frequency": "once"}, "root", nil)
		installOldAutomationTrigger(t, legacyDB, "ID-1", "NEW.kind = 'contact.created'", `PERFORM automation_enroll_contact('ID-1', NEW.email, 'root', 'once', '{}'::jsonb);`)
		require.NoError(t, runV46Workspace(t, legacyDB, old))
		_, err = legacyDB.Exec("INSERT INTO contacts(email) VALUES ('locale@example.test')")
		require.NoError(t, err)
		assert.Equal(t, 1, queryInt(t, legacyDB, "SELECT count(*) FROM contact_automations WHERE automation_id='ID-1'"))
	})

	for _, otherStatus := range []string{"live", "paused", "deleted"} {
		t.Run("ambiguous legacy trigger with "+otherStatus+" owner", func(t *testing.T) {
			old, legacyDB := newV45Workspace(t, suite)
			for _, id := range []string{"Start-1", "start1"} {
				insertV45Automation(t, legacyDB, old.ID, id, "", map[string]interface{}{"event_kind": "contact.created", "frequency": "once"}, "root", nil)
			}
			installOldAutomationTrigger(t, legacyDB, "Start-1", "NEW.kind = 'contact.created'", `PERFORM automation_enroll_contact('Start-1', NEW.email, 'root', 'once', '{}'::jsonb);`)
			if otherStatus == "paused" {
				_, err := legacyDB.Exec("UPDATE automations SET status='paused' WHERE id='Start-1'")
				require.NoError(t, err)
			} else if otherStatus == "deleted" {
				_, err := legacyDB.Exec("UPDATE automations SET deleted_at=now() WHERE id='Start-1'")
				require.NoError(t, err)
			}
			require.NoError(t, runV46Workspace(t, legacyDB, old))
			assert.Zero(t, queryInt(t, legacyDB, `SELECT count(*) FROM automations WHERE status='live' AND deleted_at IS NULL`))
			assert.Empty(t, queryStrings(t, legacyDB, `SELECT tgname FROM pg_trigger WHERE tgname LIKE 'automation_trigger_%'`))
			_, err := legacyDB.Exec("INSERT INTO contacts(email) VALUES ('nobody@example.test')")
			require.NoError(t, err)
			assert.Zero(t, queryInt(t, legacyDB, "SELECT count(*) FROM contact_automations"))
		})
	}

	t.Run("rerunning v46 upgrades legacy names on an already converted workspace", func(t *testing.T) {
		before := queryString(t, db, `SELECT oid::text FROM pg_trigger WHERE tgname='automation_trigger_-live-plain'`)
		insertV45Automation(t, db, workspace.ID, "Mixed-ID", "", map[string]interface{}{"event_kind": "contact.created", "frequency": "every_time"}, "root", nil)
		installOldAutomationTrigger(t, db, "Mixed-ID", "NEW.kind = 'contact.created'", `PERFORM automation_enroll_contact('Mixed-ID', NEW.contact_id, 'root', 'every_time', '{}'::jsonb);`)
		for range 2 {
			require.NoError(t, runV46Workspace(t, db, workspace))
		}
		assert.Equal(t, before, queryString(t, db, `SELECT oid::text FROM pg_trigger WHERE tgname='automation_trigger_-live-plain'`))
		assert.Zero(t, queryInt(t, db, "SELECT count(*) FROM pg_proc WHERE proname='automation_trigger_mixedid'"))
		assert.Zero(t, queryInt(t, db, "SELECT count(*) FROM pg_trigger WHERE tgname='automation_trigger_mixedid'"))
		tx, err := db.Begin()
		require.NoError(t, err)
		defer tx.Rollback()
		result, err := migrations.RegenerateAutomationTriggerBodies(ctx, tx)
		require.NoError(t, err)
		require.Equal(t, 2, result.Replaced)
		require.NoError(t, tx.Commit())
		_, err = db.Exec("INSERT INTO contacts(email) VALUES ('rerun@example.test')")
		require.NoError(t, err)
		assert.Equal(t, 1, queryInt(t, db, "SELECT count(*) FROM contact_automations WHERE automation_id='Mixed-ID'"))
	})

	t.Run("the converted workspace works: a new contact is recorded and enrolled by id", func(t *testing.T) {
		_, err := db.ExecContext(ctx, `INSERT INTO contacts (email, first_name) VALUES ('eve@example.test', 'Eve')`)
		require.NoError(t, err)
		eve := contactID("eve@example.test")
		assert.Equal(t, 1, queryInt(t, db, `SELECT count(*) FROM contact_timeline WHERE contact_id = $1 AND kind = 'contact.created'`, eve))
		assert.Equal(t, 1, queryInt(t, db, `SELECT count(*) FROM contact_automations WHERE contact_id = $1 AND automation_id = 'live-plain'`, eve))
		assert.Equal(t, 1, queryInt(t, db, `SELECT count(*) FROM contact_segment_queue WHERE contact_id = $1`, eve))

		// Its email can change: the timeline, the webhook and its rows follow the id.
		_, err = db.ExecContext(ctx, `UPDATE contacts SET email = 'eve@new.example.test' WHERE id = $1`, eve)
		require.NoError(t, err)
		assert.Equal(t, 1, queryInt(t, db, `SELECT count(*) FROM contact_timeline WHERE contact_id = $1 AND kind = 'contact.updated' AND changes ? 'email'`, eve))
	})
}
