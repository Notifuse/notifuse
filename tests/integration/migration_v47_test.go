package integration

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/migrations"
	"github.com/Notifuse/notifuse/pkg/crypto"
	"github.com/Notifuse/notifuse/pkg/logger"
	"github.com/Notifuse/notifuse/tests/testutil"
)

// These tests run the upgrade to 47.0 through the migration manager, on a throwaway installation
// that version 46.0 left.

const v47SecretKey = "a secret key of thirty-two bytes"

type v46Installation struct {
	*migrationSystem
	admin *sql.DB
}

func newV46Installation(t *testing.T) *v46Installation {
	t.Helper()
	testutil.SkipIfShort(t)
	admin := openAdmin(t, testDatabaseConfig())
	system := newMigrationSystem(t, admin)
	system.setVersion(t, 46)
	return &v46Installation{migrationSystem: system, admin: admin}
}

func (s *v46Installation) upgrade(ctx context.Context) error {
	return migrations.NewManager(logger.NewLoggerWithLevel("disabled"), migrations.WithRelease(47, &migrations.V47Migration{})).RunMigrations(ctx, s.cfg, s.db)
}

// applyV46Schema gives an empty database the workspace schema that Notifuse 46 created.
func applyV46Schema(t *testing.T, db *sql.DB) {
	t.Helper()
	fixture, err := os.ReadFile("testdata/workspace_schema_v46.sql")
	require.NoError(t, err)
	for i, statement := range strings.Split(string(fixture), "\n-- statement\n") {
		if i == 0 {
			continue // the header
		}
		_, err := db.Exec(statement)
		require.NoError(t, err, "statement %d of the 46 schema: %.120s", i, statement)
	}
	require.Equal(t, 1, queryInt(t, db, `SELECT count(*) WHERE to_regclass('email_queue') IS NOT NULL AND to_regclass('engine_state') IS NULL`), "the fixture must build a workspace that 46 left")
}

// workspace adds a workspace whose marketing emails go through the integration "smtp".
func (s *v46Installation) workspace(t *testing.T) (string, *sql.DB) {
	t.Helper()
	id := uniqueID("v47")
	name := s.cfg.Database.Prefix + "_ws_" + id
	createEmptyDatabase(t, s.admin, name)
	db := openDatabase(t, &s.cfg.Database, name)
	applyV46Schema(t, db)
	s.register(t, id)
	_, err := s.db.Exec(`UPDATE workspaces SET
		settings = '{"timezone": "UTC", "marketing_email_provider_id": "smtp", "transactional_email_provider_id": "smtp"}',
		integrations = '[{"id": "smtp", "name": "SMTP", "type": "email", "email_provider": {"kind": "smtp", "rate_limit_per_minute": 60,
			"senders": [{"id": "team", "email": "team@example.test", "name": "Team", "is_default": true}]}}]' WHERE id = $1`, id)
	require.NoError(t, err)
	return id, db
}

func execSQL(t *testing.T, db *sql.DB, statement string, args ...interface{}) {
	t.Helper()
	_, err := db.Exec(statement, args...)
	require.NoError(t, err, "%.200s", statement)
}

// insertV46Broadcast adds a broadcast to the list "news", with one template, "letter".
func insertV46Broadcast(t *testing.T, db *sql.DB, id, status, schedule string) {
	t.Helper()
	execSQL(t, db, `INSERT INTO broadcasts (id, workspace_id, name, status, audience, schedule, test_settings, created_at, updated_at)
		VALUES ($1::text, 'ws', $1::text, $2, '{"list": "news", "exclude_unsubscribed": true}', $3,
			'{"enabled": false, "variations": [{"template_id": "letter"}]}', now() - interval '3 days', now() - interval '2 days')`, id, status, schedule)
}

// Requirements: SEND-191.
func TestUpgradedAndNewDatabasesHaveTheSameSchema(t *testing.T) {
	system := newV46Installation(t)
	_, upgraded := system.workspace(t)
	insertV46Broadcast(t, upgraded, "sent", "processed", `{}`)
	require.NoError(t, system.upgrade(context.Background()))

	want, got := dumpWorkspaceSchema(t, newWorkspaceDatabase(t)), dumpWorkspaceSchema(t, upgraded)
	require.Greater(t, len(want), 300, "the dump must cover the schema")
	assert.Equal(t, want, got)
}

func v46ScheduleAt(at time.Time) string {
	schedule, _ := json.Marshal(map[string]interface{}{
		"is_scheduled": true, "scheduled_date": at.Format("2006-01-02"), "scheduled_time": at.Format("15:04"), "timezone": "Asia/Tokyo",
	})
	return string(schedule)
}

// Requirements: SEND-051, SEND-109.
func TestScheduledBroadcastLeavesAtItsTimeAfterTheUpgrade(t *testing.T) {
	system := newV46Installation(t)
	_, db := system.workspace(t)
	tokyo, err := time.LoadLocation("Asia/Tokyo")
	require.NoError(t, err)
	at := time.Now().In(tokyo).Add(48 * time.Hour).Truncate(time.Minute)
	insertV46Broadcast(t, db, "later", "scheduled", v46ScheduleAt(at))
	insertV46Broadcast(t, db, "late", "scheduled", v46ScheduleAt(at.Add(-96*time.Hour)))
	insertV46Broadcast(t, db, "undated", "scheduled", `{"is_scheduled": true, "scheduled_date": "soon", "scheduled_time": "10:00"}`)
	insertV46Broadcast(t, db, "year-zero", "scheduled", `{"is_scheduled": true, "scheduled_date": "0000-01-01", "scheduled_time": "10:00"}`)
	insertV46Broadcast(t, db, "draft", "draft", v46ScheduleAt(at))
	insertV46Broadcast(t, db, "done", "processed", `{}`)
	execSQL(t, db, `UPDATE broadcasts SET completed_at = now() - interval '1 day', enqueued_count = 12 WHERE id = 'done'`)

	require.NoError(t, system.upgrade(context.Background()))
	assert.Equal(t, "47", system.version(t))

	var due, scheduled time.Time
	require.NoError(t, db.QueryRow(`SELECT next_due_at, scheduled_at FROM broadcasts WHERE id = 'later' AND status = 'scheduled'`).Scan(&due, &scheduled))
	assert.True(t, due.Equal(at), "%s, not %s", due, at)
	assert.True(t, scheduled.Equal(at))
	assert.Equal(t, 3, queryInt(t, db, `SELECT count(*) FROM broadcasts WHERE id IN ('late', 'undated', 'year-zero') AND status = 'paused' AND pause_cause = 'upgrade' AND next_due_at IS NULL`))
	assert.Equal(t, 1, queryInt(t, db, `SELECT count(*) FROM broadcasts WHERE id = 'draft' AND status = 'draft' AND next_due_at IS NULL AND scheduled_at IS NOT NULL`))
	assert.Equal(t, 1, queryInt(t, db, `SELECT count(*) FROM broadcasts WHERE id = 'done' AND status = 'completed' AND copy_state = 'purged' AND audience_total = 12 AND completed_at IS NOT NULL`))
	assert.Equal(t, 0, queryInt(t, db, `SELECT count(*) FROM information_schema.tables WHERE table_name = 'email_queue' AND table_schema = 'public'`))
}

// insertV46AutomationEmail adds an email of the automation "welcome" to the queue, for the contact ada.
func insertV46AutomationEmail(t *testing.T, db *sql.DB, messageID, status string, attempts int) {
	t.Helper()
	execSQL(t, db, `INSERT INTO email_queue (id, status, source_type, source_id, integration_id, provider_kind, contact_email, contact_id, message_id, template_id, payload, attempts, max_attempts)
		SELECT gen_random_uuid(), $2, 'automation', 'welcome', 'smtp', 'smtp', c.email, c.id, $1, 'letter',
			'{"from_address": "team@example.test", "template_version": 1, "list_id": "news", "html_content": "<p>Hello</p>", "template_data": {"trigger_event": {"kind": "order"}}}', $3, 3
		FROM contacts c WHERE c.email = 'ada@example.test'`, messageID, status, attempts)
}

// Requirements: SEND-051, SEND-108.
func TestWaitingAutomationEmailsLeaveAfterTheUpgrade(t *testing.T) {
	system := newV46Installation(t)
	id, db := system.workspace(t)
	execSQL(t, db, `INSERT INTO contacts (id, email) VALUES (gen_random_uuid(), 'ada@example.test')`)
	insertV45Automation(t, db, id, "welcome", "", map[string]interface{}{}, "", []map[string]interface{}{})
	execSQL(t, db, `UPDATE automations SET status = 'paused'`)
	execSQL(t, db, `INSERT INTO contact_automations (id, automation_id, contact_id, status, entered_at)
		SELECT 'journey', 'welcome', id, 'completed', now() - interval '1 hour' FROM contacts`)
	insertV46AutomationEmail(t, db, "waiting", "pending", 0)
	insertV46AutomationEmail(t, db, "in-flight", "processing", 1)
	insertV46AutomationEmail(t, db, "given-up", "failed", 3)
	insertV46AutomationEmail(t, db, "delivered", "processing", 1)
	execSQL(t, db, `INSERT INTO message_history (id, contact_email, contact_id, automation_id, template_id, template_version, channel, message_data, sent_at, delivered_at)
		SELECT m, email, id, 'welcome', 'letter', 1, 'email', '{}', now(), CASE m WHEN 'delivered' THEN now() END FROM contacts, unnest(ARRAY['delivered', 'in-flight']) m`)
	timeline := queryInt(t, db, `SELECT count(*) FROM contact_timeline`)

	require.NoError(t, system.upgrade(context.Background()))

	assert.Equal(t, 1, queryInt(t, db, `SELECT count(*) FROM send_requests WHERE id = 'waiting' AND status = 'queued' AND contact_automation_id = 'journey'
		AND pinned_integration_id IS NULL AND attempts = 0 AND max_attempts = 8 AND commercial AND expires_at = created_at + interval '6 days'`))
	assert.Equal(t, 1, queryInt(t, db, `SELECT count(*) FROM send_requests WHERE id = 'in-flight' AND status = 'retry' AND pinned_integration_id = 'smtp' AND attempts = 1`))
	assert.Equal(t, 2, queryInt(t, db, `SELECT count(*) FROM send_requests`))
	assert.Equal(t, 2, queryInt(t, db, `SELECT count(*) FROM send_request_inputs`))
	assert.Equal(t, 1, queryInt(t, db, `SELECT count(*) FROM message_history WHERE id = 'in-flight' AND status = 'pending' AND sent_at IS NULL AND ambiguous_seen AND integration_id = 'smtp'`))
	assert.Equal(t, 1, queryInt(t, db, `SELECT count(*) FROM message_history WHERE id = 'given-up' AND status = 'failed' AND failed_at IS NOT NULL`))
	assert.Equal(t, 1, queryInt(t, db, `SELECT count(*) FROM message_history WHERE id = 'delivered' AND status IS NULL AND sent_at IS NOT NULL`))
	assert.Equal(t, timeline, queryInt(t, db, `SELECT count(*) FROM contact_timeline`), "the upgrade announces nothing")
}

func insertV46Task(t *testing.T, db *sql.DB, workspaceID, broadcastID, status string) error {
	t.Helper()
	_, err := db.Exec(`INSERT INTO tasks (id, workspace_id, type, status, state, created_at, updated_at, last_run_at, broadcast_id)
		VALUES (gen_random_uuid(), $1, 'send_broadcast', $2, '{}', now(), now(), now(), $3)`, workspaceID, status, broadcastID)
	return err
}

func hasEmailQueue(t *testing.T, db *sql.DB) bool {
	t.Helper()
	return queryInt(t, db, `SELECT count(*) FROM information_schema.tables WHERE table_name = 'email_queue' AND table_schema = 'public'`) == 1
}

func (s *v46Installation) unfinished(t *testing.T) bool {
	t.Helper()
	return queryInt(t, s.db, `SELECT count(*) FROM settings WHERE key = 'db_version_resume_from'`) == 1
}

// Requirements: SEND-052.
func TestUpgradeRefusesABroadcastStillSending(t *testing.T) {
	for _, status := range []string{"processing", "testing", "test_completed", "winner_selected", "paused"} {
		t.Run(status, func(t *testing.T) {
			system := newV46Installation(t)
			_, db := system.workspace(t)
			insertV46Broadcast(t, db, "running", status, `{}`)
			execSQL(t, db, `UPDATE broadcasts SET started_at = now() - interval '1 hour', enqueued_count = 10`)

			err := system.upgrade(context.Background())
			var refused *migrations.PrecheckError
			require.ErrorAs(t, err, &refused)
			assert.Contains(t, err.Error(), "running")
			assert.Contains(t, err.Error(), "version 46")
			assert.Equal(t, "46", system.version(t))
			assert.False(t, system.unfinished(t))
			assert.True(t, hasEmailQueue(t, db))
			assert.Equal(t, 1, queryInt(t, db, `SELECT count(*) FROM broadcasts WHERE status = $1`, status))

			execSQL(t, db, `UPDATE broadcasts SET status = 'cancelled', cancelled_at = now()`)
			require.NoError(t, system.upgrade(context.Background()))
			assert.Equal(t, "47", system.version(t))
			assert.False(t, hasEmailQueue(t, db))
		})
	}
}

// Requirements: SEND-052.
func TestUpgradeAcceptsFinishedBroadcastsAndTheirTasks(t *testing.T) {
	system := newV46Installation(t)
	id, db := system.workspace(t)
	insertV46Broadcast(t, db, "done", "processed", `{}`)
	insertV46Broadcast(t, db, "stopped", "cancelled", `{}`)
	execSQL(t, db, `UPDATE broadcasts SET started_at = now(), completed_at = now(), enqueued_count = 2 WHERE id = 'done'`)
	insertV45QueueRow(t, db, "done", "failed", 3, 3)
	require.NoError(t, insertV46Task(t, system.db, id, "done", "completed"))
	require.NoError(t, insertV46Task(t, system.db, id, "stopped", "failed"))

	require.NoError(t, system.upgrade(context.Background()))
	assert.Equal(t, 0, queryInt(t, system.db, `SELECT count(*) FROM tasks WHERE type = 'send_broadcast'`))
	assert.Equal(t, 1, queryInt(t, db, `SELECT count(*) FROM message_history WHERE broadcast_id = 'done' AND status = 'failed'`), "an email that failed keeps a history")
	assert.Error(t, insertV46Task(t, system.db, id, "done", "pending"), "no broadcast runs as a task any more")
}

// Requirements: SEND-050, SEND-051.
func TestInterruptedUpgradeFinishesOnTheNextStart(t *testing.T) {
	system := newV46Installation(t)
	_, first := system.workspace(t)
	_, second := system.workspace(t)
	insertV46Broadcast(t, second, "later", "scheduled", v46ScheduleAt(time.Now().Add(48*time.Hour)))
	holder, err := second.Begin()
	require.NoError(t, err)
	defer func() { _ = holder.Rollback() }()
	_, err = holder.Exec(`LOCK TABLE broadcasts IN ROW EXCLUSIVE MODE`)
	require.NoError(t, err)

	require.ErrorContains(t, system.upgrade(context.Background()), "start this version again")
	assert.Equal(t, "47", system.version(t))
	assert.True(t, system.unfinished(t))
	require.False(t, hasEmailQueue(t, first), "the first workspace is converted")
	require.True(t, hasEmailQueue(t, second), "the second one is not")

	require.NoError(t, holder.Rollback())
	require.NoError(t, system.upgrade(context.Background()))
	assert.False(t, system.unfinished(t))
	assert.False(t, hasEmailQueue(t, second))
	assert.Equal(t, 1, queryInt(t, second, `SELECT count(*) FROM broadcasts WHERE id = 'later' AND status = 'scheduled' AND next_due_at > now()`))
}

// Requirements: SEND-050.
func TestFailedUpgradeWithNothingConvertedLetsThePreviousVersionStart(t *testing.T) {
	system := newV46Installation(t)
	id, db := system.workspace(t)
	insertV46Broadcast(t, db, "later", "scheduled", v46ScheduleAt(time.Now().Add(48*time.Hour)))
	holder, err := db.Begin()
	require.NoError(t, err)
	defer func() { _ = holder.Rollback() }()
	_, err = holder.Exec(`LOCK TABLE broadcasts IN ROW EXCLUSIVE MODE`)
	require.NoError(t, err)

	require.ErrorContains(t, system.upgrade(context.Background()), "No workspace was converted")
	assert.Equal(t, "46", system.version(t))
	assert.False(t, system.unfinished(t))
	assert.True(t, hasEmailQueue(t, db))
	assert.NoError(t, insertV46Task(t, system.db, id, "later", "pending"), "the previous version can run its broadcasts")
}

// Requirements: SEND-052, SEND-108.
func TestBroadcastStartedDuringTheUpgradeStopsItBeforeAnyWorkspace(t *testing.T) {
	for name, test := range map[string]struct {
		isolation string
		started   bool
	}{
		"the broadcast is started":    {"read committed", true},
		"only its task says so":       {"read committed", false},
		"isolated by default, a task": {"repeatable read", false},
	} {
		t.Run(name, func(t *testing.T) { broadcastStartedDuringTheUpgrade(t, test.isolation, test.started) })
	}
}

func broadcastStartedDuringTheUpgrade(t *testing.T, isolation string, started bool) {
	system := newV46Installation(t)
	id, db := system.workspace(t)
	execSQL(t, system.admin, `ALTER DATABASE `+pq.QuoteIdentifier(system.cfg.Database.DBName)+` SET default_transaction_isolation = '`+isolation+`'`)
	system.db.SetMaxIdleConns(0) // the setting holds for new connections
	insertV46Broadcast(t, db, "starting", "scheduled", v46ScheduleAt(time.Now().Add(time.Minute)))
	// A server of the previous version is writing the task of the broadcast.
	server, err := system.db.Begin()
	require.NoError(t, err)
	defer func() { _ = server.Rollback() }()
	_, err = server.Exec(`INSERT INTO tasks (id, workspace_id, type, status, state, created_at, updated_at, last_run_at, broadcast_id)
		VALUES (gen_random_uuid(), $1, 'send_broadcast', 'running', '{}', now(), now(), now(), 'starting')`, id)
	require.NoError(t, err)

	done := make(chan error, 1)
	go func() { done <- system.upgrade(context.Background()) }()
	require.Eventually(t, func() bool {
		return queryInt(t, system.db, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock' AND query LIKE '%ALTER TABLE tasks%'`) == 1
	}, 4*time.Second, 20*time.Millisecond, "the upgrade reached its point of no return")
	if started {
		execSQL(t, db, `UPDATE broadcasts SET status = 'processing', started_at = now()`)
	}
	require.NoError(t, server.Commit())

	var refused *migrations.PrecheckError
	require.ErrorAs(t, <-done, &refused)
	assert.Equal(t, "46", system.version(t))
	assert.False(t, system.unfinished(t))
	assert.True(t, hasEmailQueue(t, db))
	assert.Equal(t, 1, queryInt(t, system.db, `SELECT count(*) FROM tasks WHERE status = 'running'`))
}

// storeSecretKey gives a workspace a key of its own, encrypted under key.
func (s *v46Installation) storeSecretKey(t *testing.T, workspaceID, key string) {
	t.Helper()
	sealed, err := crypto.EncryptString("the key of the workspace", key)
	require.NoError(t, err)
	execSQL(t, s.db, `UPDATE workspaces SET settings = settings || jsonb_build_object('encrypted_secret_key', $2::text) WHERE id = $1`, workspaceID, sealed)
}

// Requirements: SEND-050.
func TestUpgradeWithAWrongSecretKeyConvertsNothing(t *testing.T) {
	system := newV46Installation(t)
	firstID, first := system.workspace(t)
	secondID, second := system.workspace(t)
	// In this order: the workspaces are converted in that of their last write.
	system.storeSecretKey(t, firstID, v47SecretKey)
	system.storeSecretKey(t, secondID, v47SecretKey)

	system.cfg.Security.SecretKey = "another key"
	require.ErrorContains(t, system.upgrade(context.Background()), "SECRET_KEY")
	assert.Equal(t, "46", system.version(t))
	assert.True(t, hasEmailQueue(t, first))

	// With the right key, the upgrade stops half way: a wrong key does not go on with it.
	holder, err := second.Begin()
	require.NoError(t, err)
	defer func() { _ = holder.Rollback() }()
	_, err = holder.Exec(`LOCK TABLE broadcasts IN ROW EXCLUSIVE MODE`)
	require.NoError(t, err)
	system.cfg.Security.SecretKey = v47SecretKey
	require.Error(t, system.upgrade(context.Background()))
	require.True(t, system.unfinished(t))
	require.NoError(t, holder.Rollback())

	system.cfg.Security.SecretKey = "another key"
	require.ErrorContains(t, system.upgrade(context.Background()), "SECRET_KEY")
	assert.True(t, hasEmailQueue(t, second))

	// The key the data is under may come second in a list.
	system.cfg.Security.SecretKeyIsList = true
	system.cfg.Security.PreviousSecretKeys = []string{v47SecretKey}
	require.NoError(t, system.upgrade(context.Background()))
	assert.False(t, hasEmailQueue(t, second))
}

// Requirements: SEND-050, SEND-051.
func TestWorkspaceCreatedDuringTheUpgradeIsConverted(t *testing.T) {
	system := newV46Installation(t)
	_, first := system.workspace(t)
	holder, err := first.Begin()
	require.NoError(t, err)
	defer func() { _ = holder.Rollback() }()
	_, err = holder.Exec(`LOCK TABLE broadcasts IN ROW EXCLUSIVE MODE`)
	require.NoError(t, err)

	done := make(chan error, 1)
	go func() { done <- system.upgrade(context.Background()) }()
	require.Eventually(t, func() bool {
		return queryInt(t, first, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock' AND query LIKE 'LOCK TABLE broadcasts%'`) == 1
	}, 4*time.Second, 20*time.Millisecond, "the upgrade is converting the first workspace")
	require.True(t, system.unfinished(t), "past its point of no return")
	// The list of the workspaces is read already: only the last pass can find this one.
	_, created := system.workspace(t)
	insertV46Broadcast(t, created, "later", "scheduled", v46ScheduleAt(time.Now().Add(48*time.Hour)))
	require.NoError(t, holder.Rollback())

	require.NoError(t, <-done)
	assert.False(t, hasEmailQueue(t, created))
	assert.Equal(t, 1, queryInt(t, created, `SELECT count(*) FROM broadcasts WHERE status = 'scheduled' AND next_due_at > now()`))
	assert.False(t, system.unfinished(t))
}

// Requirements: SEND-051.
func TestJourneysFailedByThePreviousVersionGoOnAfterTheUpgrade(t *testing.T) {
	system := newV46Installation(t)
	id, db := system.workspace(t)
	_, other := system.workspace(t)
	insertV45Automation(t, db, id, "welcome", "", map[string]interface{}{}, "", []map[string]interface{}{})
	execSQL(t, db, `UPDATE automations SET status = 'paused'`)
	execSQL(t, db, `INSERT INTO contacts (id, email) SELECT gen_random_uuid(), n || '@example.test' FROM unnest(ARRAY['stopped', 'french', 'retrying', 'before', 'otherwise', 'webhook', 'exited']) n`)
	holder, err := other.Begin()
	require.NoError(t, err)
	defer func() { _ = holder.Rollback() }()
	_, err = holder.Exec(`LOCK TABLE broadcasts IN ROW EXCLUSIVE MODE`)
	require.NoError(t, err)
	require.Error(t, system.upgrade(context.Background()))
	require.False(t, hasEmailQueue(t, db), "the queue is gone")
	require.True(t, system.unfinished(t))

	// What a server of the previous version, still running, writes on its journeys.
	const missing = `node execution failed: failed to enqueue email: failed to insert queue entries: pq: relation "email_queue" does not exist`
	execSQL(t, db, `INSERT INTO contact_automations (id, automation_id, contact_id, current_node_id, status, scheduled_at, retry_count, last_error, last_retry_at)
		SELECT split_part(email, '@', 1), 'welcome', id, 'mail',
			CASE split_part(email, '@', 1) WHEN 'retrying' THEN 'active' WHEN 'exited' THEN 'exited' ELSE 'failed' END,
			CASE split_part(email, '@', 1) WHEN 'retrying' THEN now() + interval '4 minutes' END,
			CASE split_part(email, '@', 1) WHEN 'retrying' THEN 2 ELSE 3 END,
			CASE split_part(email, '@', 1) WHEN 'otherwise' THEN 'template not found' WHEN 'webhook' THEN 'node execution failed: webhook returned server error: 500 ' || $1
				WHEN 'french' THEN replace($1, 'relation "email_queue" does not exist', 'la relation « email_queue » n''existe pas') ELSE $1 END,
			CASE split_part(email, '@', 1) WHEN 'before' THEN now() - interval '1 day' ELSE now() END
		FROM contacts`, missing)
	require.NoError(t, holder.Rollback())
	require.NoError(t, system.upgrade(context.Background()))

	assert.Equal(t, []string{"french", "retrying", "stopped"}, queryStrings(t, db, `SELECT id FROM contact_automations
		WHERE status = 'active' AND retry_count = 0 AND last_error IS NULL AND scheduled_at <= now() AND current_node_id = 'mail' ORDER BY id`))
	assert.Equal(t, []string{"before", "otherwise", "webhook"}, queryStrings(t, db, `SELECT id FROM contact_automations WHERE status = 'failed' ORDER BY id`))
	assert.Equal(t, 1, queryInt(t, db, `SELECT count(*) FROM contact_automations WHERE id = 'exited' AND status = 'exited'`))
}

// Requirements: SEND-018, SEND-109.
func TestScheduledBroadcastThatCannotLeaveIsPausedByTheUpgrade(t *testing.T) {
	system := newV46Installation(t)
	_, db := system.workspace(t)
	later := v46ScheduleAt(time.Now().Add(48 * time.Hour))
	for _, id := range []string{"good", "sender-gone", "no-list", "same-template"} {
		insertV46Broadcast(t, db, id, "scheduled", later)
	}
	execSQL(t, db, `INSERT INTO templates (id, name, version, channel, email, category, created_at, updated_at)
		SELECT id, id, 1, 'email', jsonb_build_object('sender_id', sender, 'subject', 'Hello'), 'marketing', now(), now()
		FROM (VALUES ('letter', 'team'), ('orphan', 'gone')) AS t(id, sender)`)
	execSQL(t, db, `UPDATE broadcasts SET test_settings = '{"enabled": false, "variations": [{"template_id": "orphan"}]}' WHERE id = 'sender-gone'`)
	execSQL(t, db, `UPDATE broadcasts SET audience = '{"exclude_unsubscribed": true}' WHERE id = 'no-list'`)
	execSQL(t, db, `UPDATE broadcasts SET test_settings = '{"enabled": true, "sample_percentage": 50, "test_duration_hours": 200,
		"variations": [{"template_id": "letter"}, {"template_id": "letter"}]}' WHERE id = 'same-template'`)

	require.NoError(t, system.upgrade(context.Background()))
	assert.Equal(t, []string{"good"}, queryStrings(t, db, `SELECT id FROM broadcasts WHERE status = 'scheduled'`))
	assert.Equal(t, []string{"no-list", "same-template", "sender-gone"}, queryStrings(t, db, `SELECT id FROM broadcasts
		WHERE status = 'paused' AND pause_cause = 'upgrade' AND next_due_at IS NULL AND scheduled_at > now() ORDER BY id`))
	assert.Equal(t, 72, queryInt(t, db, `SELECT (test_settings->>'test_duration_hours')::int FROM broadcasts WHERE id = 'same-template'`))
}

// Requirements: SEND-051.
func TestNonCommercialBroadcastKeepsItsAudience(t *testing.T) {
	system := newV46Installation(t)
	_, db := system.workspace(t)
	for id, audience := range map[string]string{
		"open": `{"list": "news", "exclude_unsubscribed": false}`, "closed": `{"list": "news", "exclude_unsubscribed": true}`, "unsaid": `{"list": "news"}`,
	} {
		insertV46Broadcast(t, db, id, "draft", `{}`)
		execSQL(t, db, `UPDATE broadcasts SET audience = $2 WHERE id = $1`, id, audience)
	}
	require.NoError(t, system.upgrade(context.Background()))
	assert.Equal(t, []string{"closed", "unsaid"}, queryStrings(t, db, `SELECT id FROM broadcasts WHERE commercial ORDER BY id`))
}

// Requirements: SEND-110, SEND-192, SEND-198.
func TestRefusalsOfThePreviousVersionStopEmailsAfterTheUpgrade(t *testing.T) {
	system := newV46Installation(t)
	_, db := system.workspace(t)
	execSQL(t, db, `INSERT INTO lists (id, name, is_double_optin, is_public, created_at, updated_at) SELECT l, l, false, false, now(), now() FROM unnest(ARRAY['news', 'offers']) l`)
	execSQL(t, db, `INSERT INTO contacts (id, email) SELECT gen_random_uuid(), n || '@example.test'
		FROM unnest(ARRAY['hard', 'soft', 'unknown', 'complained', 'both', 'moved', 'active', 'gone', 'gone-hard', 'gone-complained']) n`)
	execSQL(t, db, `INSERT INTO contact_lists (contact_id, list_id, status, updated_at)
		SELECT id, 'news', CASE split_part(email, '@', 1) WHEN 'active' THEN 'active' WHEN 'complained' THEN 'complained' WHEN 'both' THEN 'complained'
			WHEN 'gone-complained' THEN 'complained' ELSE 'bounced' END, now() - interval '1 day' FROM contacts`)
	execSQL(t, db, `INSERT INTO contact_lists (contact_id, list_id, status, updated_at, deleted_at)
		SELECT id, 'offers', 'bounced', now() - interval '1 day', now() FROM contacts WHERE email = 'hard@example.test'`)
	// Mailgun says plainly whether a bounce is permanent.
	execSQL(t, db, `INSERT INTO inbound_webhook_events (id, type, source, integration_id, recipient_email, contact_id, message_id, timestamp, raw_payload, bounce_type, bounce_category, created_at)
		SELECT gen_random_uuid(), 'bounce', 'mailgun', 'smtp', e.address, c.id, 'mail-' || e.n, now() - interval '2 days', '{}', 'Failed', e.category, now() - interval '2 days'
		FROM (VALUES (1, 'hard@example.test', 'hard', 'permanent'), (2, 'soft@example.test', 'soft', 'temporary'), (3, 'soft@example.test', 'soft', 'temporary'),
			(4, 'both@example.test', 'both', 'permanent'), (5, 'old@example.test', 'moved', 'permanent'), (6, 'gone-hard@example.test', 'gone-hard', 'permanent'))
			AS e(n, address, contact, category) JOIN contacts c ON c.email = e.contact || '@example.test'`)
	// What deleting a contact keeps of their lists.
	execSQL(t, db, `INSERT INTO contact_opt_out_hashes (email_hash, list_id, status, removed, opted_out_at, source)
		SELECT contact_opt_out_hash(c.email), cl.list_id, cl.status, false, cl.updated_at, 'delete' FROM contact_lists cl JOIN contacts c ON c.id = cl.contact_id WHERE c.email LIKE 'gone%'`)
	execSQL(t, db, `DELETE FROM contact_lists WHERE contact_id IN (SELECT id FROM contacts WHERE email LIKE 'gone%')`)
	execSQL(t, db, `DELETE FROM contacts WHERE email LIKE 'gone%'`)
	require.Equal(t, 3, queryInt(t, db, `SELECT count(*) FROM contact_opt_out_hashes WHERE status IN ('bounced', 'complained')`))
	execSQL(t, db, `DELETE FROM contact_segment_queue`)
	execSQL(t, db, `INSERT INTO webhook_subscriptions (id, name, url, secret, settings) VALUES ('hook', 'Hook', 'https://hook.example.test', 's', '{"event_types": ["list.unsubscribed", "list.bounced", "list.complained"]}')`)
	timeline, webhooks := queryInt(t, db, `SELECT count(*) FROM contact_timeline`), queryInt(t, db, `SELECT count(*) FROM webhook_deliveries`)

	require.NoError(t, system.upgrade(context.Background()))

	blocks := func(address string) []string {
		return queryStrings(t, db, `SELECT cause FROM suppressions WHERE address_hash = contact_opt_out_hash($1) AND active AND origin = 'migration' ORDER BY cause`, address+"@example.test")
	}
	for address, want := range map[string][]string{
		"hard": {"hard_bounce"}, "soft": {"soft_bounce"}, "unknown": {"soft_bounce"}, "complained": {"complaint"}, "both": {"complaint", "hard_bounce"},
		"gone": {"soft_bounce"}, "gone-hard": {"hard_bounce"}, "gone-complained": {"complaint"},
	} {
		assert.Equal(t, want, blocks(address), address)
	}
	assert.Empty(t, blocks("moved"), "the bounce is about the address the contact left")
	assert.Empty(t, blocks("active"))
	assert.Equal(t, 2, queryInt(t, db, `SELECT count(*) FROM soft_bounces WHERE address_hash = contact_opt_out_hash('soft@example.test')`))

	assert.Equal(t, 0, queryInt(t, db, `SELECT count(*) FROM contact_lists WHERE status IN ('bounced', 'complained')`))
	assert.Equal(t, 1, queryInt(t, db, `SELECT count(*) FROM contact_lists WHERE status = 'active'`))
	assert.Equal(t, 1, queryInt(t, db, `SELECT count(*) FROM contact_lists WHERE list_id = 'offers' AND status = 'unsubscribed' AND deleted_at IS NOT NULL`), "a contact removed from a list stays so")
	assert.Equal(t, 3, queryInt(t, db, `SELECT count(*) FROM contact_opt_out_hashes WHERE status = 'unsubscribed'`))
	assert.Equal(t, 6, queryInt(t, db, `SELECT count(*) FROM contact_segment_queue`), "the segments that read these statuses are computed again")
	assert.Equal(t, timeline, queryInt(t, db, `SELECT count(*) FROM contact_timeline`))
	assert.Equal(t, webhooks, queryInt(t, db, `SELECT count(*) FROM webhook_deliveries`))

	// The triggers are back: a later change is recorded.
	execSQL(t, db, `UPDATE contact_lists SET status = 'unsubscribed' WHERE status = 'active'`)
	assert.Greater(t, queryInt(t, db, `SELECT count(*) FROM contact_timeline`), timeline)
	assert.Greater(t, queryInt(t, db, `SELECT count(*) FROM webhook_deliveries`), webhooks)
	// Someone who comes back finds their refusal.
	execSQL(t, db, `INSERT INTO contacts (id, email) VALUES (gen_random_uuid(), 'gone@example.test')`)
	assert.Equal(t, 1, queryInt(t, db, `SELECT count(*) FROM contact_lists cl JOIN contacts c ON c.id = cl.contact_id WHERE c.email = 'gone@example.test' AND cl.status = 'unsubscribed'`))
}

// The previous version left a broadcast scheduled for ever when its task was gone.
//
// Requirements: SEND-050, SEND-109.
func TestLateScheduledBroadcastIsPausedByTheUpgrade(t *testing.T) {
	system := newV46Installation(t)
	_, first := system.workspace(t)
	_, second := system.workspace(t)
	now := time.Now().In(time.FixedZone("Tokyo", 9*3600))
	for id, at := range map[string]time.Time{
		"forgotten": now.AddDate(0, -1, 0), "just-over": now.Add(-24*time.Hour - time.Minute), "just-under": now.Add(-24*time.Hour + 5*time.Minute), "later": now.Add(48 * time.Hour),
	} {
		insertV46Broadcast(t, first, id, "scheduled", v46ScheduleAt(at))
	}
	holder, err := second.Begin()
	require.NoError(t, err)
	defer func() { _ = holder.Rollback() }()
	_, err = holder.Exec(`LOCK TABLE broadcasts IN ROW EXCLUSIVE MODE`)
	require.NoError(t, err)
	require.Error(t, system.upgrade(context.Background()))
	require.False(t, hasEmailQueue(t, first), "the first workspace is converted")

	scheduled := func() []string {
		return queryStrings(t, first, `SELECT id FROM broadcasts WHERE status = 'scheduled' AND next_due_at IS NOT NULL ORDER BY id`)
	}
	assert.Equal(t, []string{"just-under", "later"}, scheduled())

	// The upgrade is finished three days after it stopped.
	execSQL(t, first, `UPDATE broadcasts SET next_due_at = next_due_at - interval '3 days', scheduled_at = scheduled_at - interval '3 days' WHERE status = 'scheduled'`)
	execSQL(t, first, `UPDATE broadcasts SET next_due_at = now() - interval '23 hours' WHERE id = 'later'`)
	require.NoError(t, holder.Rollback())
	require.NoError(t, system.upgrade(context.Background()))
	assert.False(t, system.unfinished(t))
	assert.Equal(t, []string{"later"}, scheduled())
	assert.Equal(t, []string{"forgotten", "just-over", "just-under"}, queryStrings(t, first, `SELECT id FROM broadcasts
		WHERE status = 'paused' AND pause_cause = 'upgrade' AND next_due_at IS NULL AND paused_at IS NOT NULL ORDER BY id`))
}

// Requirements: SEND-110, SEND-192.
func TestContactWhoMovedToARefusedAddressIsBlockedAfterTheUpgrade(t *testing.T) {
	system := newV46Installation(t)
	_, db := system.workspace(t)
	execSQL(t, db, `INSERT INTO lists (id, name) VALUES ('news', 'News')`)
	execSQL(t, db, `INSERT INTO contacts (id, email) SELECT gen_random_uuid(), n || '@example.test' FROM unnest(ARRAY['taken', 'free']) n`)
	execSQL(t, db, `INSERT INTO contact_lists (contact_id, list_id, status, updated_at) SELECT id, 'news', 'bounced', now() - interval '2 days' FROM contacts`)
	execSQL(t, db, `INSERT INTO inbound_webhook_events (id, type, source, integration_id, recipient_email, contact_id, message_id, timestamp, raw_payload, bounce_type, bounce_category, created_at)
		SELECT gen_random_uuid(), 'bounce', 'mailgun', 'smtp', 'old-' || email, id, 'mail-' || email, now() - interval '3 days', '{}', 'Failed', 'permanent', now() FROM contacts`)
	// Somebody deleted since had bounced at the address one of them moved to.
	execSQL(t, db, `INSERT INTO contact_opt_out_hashes (email_hash, list_id, status, removed, opted_out_at, source)
		VALUES (contact_opt_out_hash('taken@example.test'), 'news', 'bounced', false, now() - interval '1 day', 'delete')`)

	require.NoError(t, system.upgrade(context.Background()))
	blocked := func(address string) int {
		return queryInt(t, db, `SELECT count(*) FROM suppressions WHERE address_hash = contact_opt_out_hash($1) AND active AND cause = 'soft_bounce'`, address)
	}
	assert.Equal(t, 1, blocked("taken@example.test"))
	assert.Equal(t, 0, blocked("free@example.test"), "only the address they left had bounced")
}

// The reason of a bounce can be in its diagnostic alone, of a few words or lost in a long one.
//
// Requirements: SEND-192.
func TestReasonOfABounceDecidesTheBlockAfterTheUpgrade(t *testing.T) {
	system := newV46Installation(t)
	_, db := system.workspace(t)
	execSQL(t, db, `INSERT INTO lists (id, name) VALUES ('news', 'News')`)
	long := " while talking to the mail server of the recipient, which was asked again and again for hours"
	reasons := map[string]struct{ source, bounceType, category, diagnostic, cause string }{
		"unsubscribed":  {"mailgun", "Failed", "permanent", "suppress-unsubscribe", "soft_bounce"},
		"rejected":      {"mailgun", "Failed", "permanent", "suppress-bounce", "hard_bounce"},
		"dropped":       {"sendgrid", "dropped", "", "Unsubscribed Address", "soft_bounce"},
		"expired":       {"ses", "Transient", "General", "Message expired", "hard_bounce"},
		"expired-long":  {"ses", "Transient", "General", "smtp; 550 MESSAGE EXPIRED" + long, "hard_bounce"},
		"given-up-long": {"ses", "Transient", "General", "smtp; 550 4.4.7" + long, "hard_bounce"},
		"other-long":    {"ses", "Transient", "General", "smtp; 450 14.4.70" + long, "soft_bounce"},
		"mailjet-hard":  {"mailjet", "HardBounce", "recipient", "user unknown", "hard_bounce"},
		"mailjet-soft":  {"mailjet", "SoftBounce", "mailbox", "mailbox full", "soft_bounce"},
		"sparkpost-10":  {"sparkpost", "Bounce", "10", "550 user unknown", "hard_bounce"},
		"sparkpost-30":  {"sparkpost", "Bounce", "30", "550 no MX", "hard_bounce"},
		"sparkpost-90":  {"sparkpost", "Bounce", "90", "unsubscribe", "hard_bounce"},
		"sparkpost-22":  {"sparkpost", "Bounce", "22", "452 mailbox full", "soft_bounce"},
	}
	for name, r := range reasons {
		execSQL(t, db, `INSERT INTO contacts (id, email) VALUES (gen_random_uuid(), $1 || '@example.test')`, name)
		execSQL(t, db, `INSERT INTO inbound_webhook_events (id, type, source, integration_id, recipient_email, contact_id, message_id, timestamp, raw_payload, bounce_type, bounce_category, bounce_diagnostic, created_at)
			SELECT gen_random_uuid(), 'bounce', $2, 'smtp', email, id, 'mail', now(), '{}', $3, $4, $5, now() FROM contacts WHERE email = $1 || '@example.test'`, name, r.source, r.bounceType, r.category, r.diagnostic)
	}
	execSQL(t, db, `INSERT INTO contact_lists (contact_id, list_id, status) SELECT id, 'news', 'bounced' FROM contacts`)
	require.NoError(t, system.upgrade(context.Background()))
	for name, r := range reasons {
		assert.Equal(t, []string{r.cause}, queryStrings(t, db, `SELECT cause FROM suppressions WHERE address_hash = contact_opt_out_hash($1) AND active`, name+"@example.test"), name)
	}
}
