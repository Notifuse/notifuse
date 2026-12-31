package integration

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"testing"
	"time"

	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	intdb "github.com/Notifuse/notifuse/internal/database"
	"github.com/Notifuse/notifuse/internal/database/schema"
	"github.com/Notifuse/notifuse/tests/testutil"
)

// These tests run the statements of the sending engine on databases created the way Notifuse
// creates them, in one transaction, as an upgrade would.

var sendingWorkspaceTables = []string{
	"send_requests", "send_request_inputs", "broadcast_recipients", "outbox", "provider_events", "address_states",
	"suppressions", "soft_bounces", "integration_state", "integration_cap_buckets", "role_chain_state", "engine_state",
}

var sendingSystemTables = []string{"workspace_work", "engine_release_state"}

// newWorkspaceDatabase returns the database of a new workspace, without the sending engine.
func newWorkspaceDatabase(t *testing.T) *sql.DB {
	t.Helper()
	cfg := testDatabaseConfig()
	name := cfg.Prefix + "_ws_" + uniqueID("sending")
	createEmptyDatabase(t, openAdmin(t, cfg), name)
	db := openDatabase(t, cfg, name)
	require.NoError(t, intdb.InitializeWorkspaceDatabase(db))
	return db
}

func runInOneTransaction(t *testing.T, db *sql.DB, statements []string) error {
	t.Helper()
	tx, err := db.BeginTx(context.Background(), nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	for _, statement := range statements {
		if _, err := tx.Exec(statement); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// newSendingWorkspace returns the database of a new workspace with the sending engine.
func newSendingWorkspace(t *testing.T) *sql.DB {
	t.Helper()
	db := newWorkspaceDatabase(t)
	require.NoError(t, runInOneTransaction(t, db, schema.SendingWorkspaceStatements()))
	return db
}

func mustExec(t *testing.T, db *sql.DB, query string, args ...interface{}) {
	t.Helper()
	_, err := db.Exec(query, args...)
	require.NoError(t, err, "%.200s", query)
}

func existingTables(t *testing.T, db *sql.DB, names []string) []string {
	t.Helper()
	return queryStrings(t, db, `SELECT table_name FROM information_schema.tables
		WHERE table_schema = 'public' AND table_name = ANY($1) ORDER BY table_name`, pq.Array(names))
}

// dumpRows returns every row of the tables, in no order that matters but always the same.
func dumpRows(t *testing.T, db *sql.DB, tables []string) map[string][]string {
	t.Helper()
	rows := map[string][]string{}
	for _, table := range tables {
		rows[table] = queryStrings(t, db, `SELECT to_jsonb(t)::text FROM `+pq.QuoteIdentifier(table)+` t ORDER BY 1`)
	}
	return rows
}

func requireViolation(t *testing.T, err error, code, constraint string) {
	t.Helper()
	var pgErr *pq.Error
	require.True(t, errors.As(err, &pgErr), "expected a PostgreSQL error, got %v", err)
	assert.Equal(t, code, string(pgErr.Code))
	assert.Equal(t, constraint, pgErr.Constraint)
}

// Until the engine is switched on, an installation has none of it.
func TestNewInstallationHasNoSendingTables(t *testing.T) {
	testutil.SkipIfShort(t)
	workspace := newWorkspaceDatabase(t)
	system := newMigrationSystem(t, openAdmin(t, testDatabaseConfig()))

	assert.Empty(t, existingTables(t, workspace, sendingWorkspaceTables))
	assert.Empty(t, existingTables(t, system.db, sendingSystemTables))
}

// An upgrade interrupted before the version is written runs again on the workspaces already
// done. The rows of every new table stand for whatever a later step of the upgrade wrote.
//
// Requirements: SEND-191.
func TestSendingSchemaRunsAgainOnAMigratedWorkspace(t *testing.T) {
	testutil.SkipIfShort(t)
	db := newWorkspaceDatabase(t)

	contactID := queryString(t, db, `INSERT INTO contacts (email) VALUES ('ada@example.test') RETURNING id`)
	mustExec(t, db, `INSERT INTO lists (id, name) VALUES ('news', 'News')`)
	mustExec(t, db, `INSERT INTO contact_lists (contact_id, list_id, status) VALUES ($1, 'news', 'active')`, contactID)
	mustExec(t, db, `INSERT INTO broadcasts (id, workspace_id, name, status, audience, schedule, test_settings, created_at, updated_at)
		VALUES ('b-old', 'ws', 'Old', 'processed', '{"list": "news"}', '{}', '{}', NOW(), NOW())`)
	mustExec(t, db, `INSERT INTO message_history (id, contact_email, contact_id, external_id, template_id, template_version, channel, message_data, sent_at)
		VALUES ('m-old', 'ada@example.test', $1, 'order-1', 'tpl', 1, 'email', '{}', NOW())`, contactID)
	mustExec(t, db, `INSERT INTO contact_opt_out_hashes (email_hash, list_id, status, opted_out_at, source)
		VALUES (contact_opt_out_hash('left@example.test'), 'news', 'bounced', NOW(), 'rename')`)

	require.NoError(t, runInOneTransaction(t, db, schema.SendingWorkspaceStatements()))
	assert.ElementsMatch(t, sendingWorkspaceTables, existingTables(t, db, sendingWorkspaceTables))
	assert.Equal(t, "1 ready", queryString(t, db, `SELECT active_version || ' ' || migration_status FROM engine_state`))
	assert.Equal(t, 1, queryInt(t, db, `SELECT count(*) FROM message_history
		WHERE id = 'm-old' AND status IS NULL AND delivery_state IS NULL AND NOT ambiguous_seen AND sent_at IS NOT NULL`))
	assert.Equal(t, 1, queryInt(t, db, `SELECT count(*) FROM broadcasts
		WHERE id = 'b-old' AND status = 'processed' AND commercial AND ab_phase = 'none' AND copy_state = 'none' AND departure_seq = 0`))

	// Rows in every new table and column, which running again must leave alone.
	mustExec(t, db, `UPDATE engine_state SET active_version = 2, migration_status = 'draining', marked_at = NOW()`)
	mustExec(t, db, `INSERT INTO message_history (id, contact_email, contact_id, external_id, channel, message_data, status, source_kind)
		VALUES ('m-new', 'ada@example.test', $1, 'order-2', 'email', '{}', 'pending', 'transactional')`, contactID)
	mustExec(t, db, `INSERT INTO send_requests (id, source_kind, role, commercial, priority, contact_id, contact_email, status, eligible_at, expires_at, max_attempts)
		VALUES ('m-new', 'transactional', 'transactional', false, 1, $1, 'ada@example.test', 'queued', NOW(), NOW() + INTERVAL '1 day', 8)`, contactID)
	mustExec(t, db, `INSERT INTO send_request_inputs (request_id, encrypted_envelope, total_size_bytes) VALUES ('m-new', 'sealed', 6)`)
	mustExec(t, db, `INSERT INTO broadcast_recipients (broadcast_id, departure_seq, recipient_rank, contact_id) VALUES ('b-new', 1, 1, $1)`, contactID)
	mustExec(t, db, `INSERT INTO outbox (id, idempotency_key, kind, payload) VALUES (gen_random_uuid(), 'k', 'outgoing_webhook', '{}')`)
	mustExec(t, db, `INSERT INTO provider_events (id) VALUES (gen_random_uuid())`)
	mustExec(t, db, `INSERT INTO address_states (address_hash) VALUES (contact_opt_out_hash('ada@example.test'))`)
	mustExec(t, db, `INSERT INTO suppressions (address_hash, cause, active, suppressed_at, origin) VALUES (contact_opt_out_hash('ada@example.test'), 'complaint', true, NOW(), 'provider_webhook')`)
	mustExec(t, db, `INSERT INTO soft_bounces (address_hash, message_id, bounced_at) VALUES (contact_opt_out_hash('ada@example.test'), 'm-old', NOW())`)
	mustExec(t, db, `INSERT INTO integration_state (integration_id, tokens_milli, tokens_updated_at, effective_rate_milli_per_sec, cb_state) VALUES ('int', 5000000000, NOW(), 9000000000, 'open')`)
	mustExec(t, db, `INSERT INTO integration_cap_buckets (integration_id, bucket_start, counted_sends) VALUES ('int', date_trunc('hour', NOW()), 3)`)
	mustExec(t, db, `INSERT INTO role_chain_state (role, chain_down_since) VALUES ('marketing', NOW())`)
	mustExec(t, db, `UPDATE broadcasts SET commercial = false, departure_seq = 2, copy_state = 'ready' WHERE id = 'b-old'`)
	mustExec(t, db, `UPDATE contact_lists SET resubscribed_at = NOW()`)
	mustExec(t, db, `INSERT INTO contact_opt_out_hashes (email_hash, list_id, status, opted_out_at, source)
		VALUES (contact_opt_out_hash('gone@example.test'), 'news', 'unsubscribed', NOW(), 'unsubscribe')`)

	tables := append([]string{"message_history", "broadcasts", "contact_lists", "contact_opt_out_hashes", "contact_timeline", "webhook_deliveries"}, sendingWorkspaceTables...)
	schemaBefore, rowsBefore := dumpWorkspaceSchema(t, db), dumpRows(t, db, tables)
	for _, table := range sendingWorkspaceTables {
		require.NotEmpty(t, rowsBefore[table], "the test must write to %s", table)
	}

	require.NoError(t, runInOneTransaction(t, db, schema.SendingWorkspaceStatements()))
	assert.Equal(t, schemaBefore, dumpWorkspaceSchema(t, db))
	assert.Equal(t, rowsBefore, dumpRows(t, db, tables))
}

// Requirements: SEND-191.
func TestSendingSystemSchemaRunsAgain(t *testing.T) {
	testutil.SkipIfShort(t)
	db := newMigrationSystem(t, openAdmin(t, testDatabaseConfig())).db

	require.NoError(t, runInOneTransaction(t, db, schema.SendingSystemStatements()))
	assert.ElementsMatch(t, sendingSystemTables, existingTables(t, db, sendingSystemTables))
	assert.Equal(t, 1, queryInt(t, db, `SELECT count(*) FROM engine_release_state WHERE active_version = 1 AND target_version IS NULL`))

	mustExec(t, db, `UPDATE engine_release_state SET target_version = 2, marked_at = NOW()`)
	mustExec(t, db, `INSERT INTO workspace_work (workspace_id, tx_next_due_at, hint_seq) VALUES ('ws', NOW(), 5000000000)`)
	schemaBefore, rowsBefore := dumpWorkspaceSchema(t, db), dumpRows(t, db, sendingSystemTables)

	require.NoError(t, runInOneTransaction(t, db, schema.SendingSystemStatements()))
	assert.Equal(t, schemaBefore, dumpWorkspaceSchema(t, db))
	assert.Equal(t, rowsBefore, dumpRows(t, db, sendingSystemTables))
}

// A later step of the upgrade can fail: the workspace must then still work with the version it
// had, triggers and old index included.
func TestSendingSchemaRollsBackAsAWhole(t *testing.T) {
	testutil.SkipIfShort(t)
	db := newWorkspaceDatabase(t)
	before := dumpWorkspaceSchema(t, db)

	err := runInOneTransaction(t, db, append(schema.SendingWorkspaceStatements(), `SELECT 1 / 0`))
	require.ErrorContains(t, err, "division by zero")
	assert.Equal(t, before, dumpWorkspaceSchema(t, db))
}

// The triggers of the previous engine announce an email as sent as soon as its row is written,
// which the new engine does before it sends.
func TestSendingSchemaStopsHistoryTriggers(t *testing.T) {
	testutil.SkipIfShort(t)
	db := newWorkspaceDatabase(t)
	contactID := queryString(t, db, `INSERT INTO contacts (email) VALUES ('ada@example.test') RETURNING id`)
	mustExec(t, db, `INSERT INTO webhook_subscriptions (id, name, url, secret, settings, enabled)
		VALUES ('sub', 'sub', 'https://hooks.example.test', 'secret', '{"event_types": ["email.sent", "email.bounced"]}', true)`)
	mustExec(t, db, `INSERT INTO lists (id, name) VALUES ('news', 'News')`)
	mustExec(t, db, `INSERT INTO contact_lists (contact_id, list_id, status) VALUES ($1, 'news', 'active')`, contactID)

	writeAndBounce := func(id string) {
		mustExec(t, db, `INSERT INTO message_history (id, contact_email, contact_id, list_id, template_id, template_version, channel, message_data, sent_at)
			VALUES ($1, 'ada@example.test', $2, 'news', 'tpl', 1, 'email', '{}', NOW())`, id, contactID)
		mustExec(t, db, `UPDATE message_history SET bounced_at = NOW() WHERE id = $1`, id)
	}
	timeline := func(id string) int {
		return queryInt(t, db, `SELECT count(*) FROM contact_timeline WHERE entity_type = 'message_history' AND entity_id = $1`, id)
	}
	webhooks := func(id string) []string {
		return queryStrings(t, db, `SELECT event_type FROM webhook_deliveries WHERE payload->>'message_id' = $1 ORDER BY event_type`, id)
	}

	writeAndBounce("m-before")
	require.Equal(t, 2, timeline("m-before"), "the previous engine relies on the triggers")
	require.Equal(t, []string{"email.bounced", "email.sent"}, webhooks("m-before"))
	mustExec(t, db, `UPDATE contact_lists SET status = 'active'`)

	require.NoError(t, runInOneTransaction(t, db, schema.SendingWorkspaceStatements()))
	writeAndBounce("m-after")
	assert.Zero(t, timeline("m-after"))
	assert.Empty(t, webhooks("m-after"))
	assert.Equal(t, "active", queryString(t, db, `SELECT status FROM contact_lists`))
	assert.Empty(t, queryStrings(t, db, `SELECT tgname FROM pg_trigger WHERE tgrelid = 'message_history'::regclass AND NOT tgisinternal`))
}

const insertPendingMessage = `INSERT INTO message_history (id, contact_email, external_id, channel, message_data, status)
	VALUES ($1, 'ada@example.test', $2, 'email', '{}', 'pending')`

// The index alone does not protect a key whose email is over: a caller reads those after its
// insert.
//
// Requirements: SEND-102.
func TestExternalIDIsUniqueAmongPendingMessagesOnly(t *testing.T) {
	testutil.SkipIfShort(t)
	db := newSendingWorkspace(t)

	mustExec(t, db, insertPendingMessage, "first", "order-1")
	_, err := db.Exec(insertPendingMessage, "second", "order-1")
	requireViolation(t, err, "23505", schema.MessageHistoryPendingExternalIDIndexName)
	mustExec(t, db, insertPendingMessage, "other-key", "order-2")

	for _, status := range []sql.NullString{
		{String: "sent", Valid: true}, {String: "failed", Valid: true}, {String: "expired", Valid: true},
		{String: "skipped", Valid: true}, {String: "cancelled", Valid: true}, {},
	} {
		key := "over-" + status.String
		mustExec(t, db, `INSERT INTO message_history (id, contact_email, external_id, channel, message_data, status)
			VALUES ($1 || '-1', 'ada@example.test', $1, 'email', '{}', $2), ($1 || '-2', 'ada@example.test', $1, 'email', '{}', $2)`, key, status)
		mustExec(t, db, insertPendingMessage, key+"-3", key)
	}

	for i := 0; i < 2; i++ {
		_, err := db.Exec(`INSERT INTO message_history (id, contact_email, channel, message_data, status)
			VALUES (gen_random_uuid()::text, 'ada@example.test', 'email', '{}', 'pending')`)
		require.NoError(t, err, "a message without a key never conflicts")
	}
}

// Two calls with the same key at the same time: the second waits for the first, then fails if
// the first is still being sent, and goes on if the first was cancelled.
func TestSecondPendingInsertWaitsForTheFirst(t *testing.T) {
	testutil.SkipIfShort(t)
	db := newSendingWorkspace(t)
	ctx, cancel := context.WithTimeout(context.Background(), barrierTimeout)
	defer cancel()

	for _, tt := range []struct {
		name   string
		finish func(*sql.Tx) error
		fails  bool
	}{
		{"committed", (*sql.Tx).Commit, true},
		{"rolled back", (*sql.Tx).Rollback, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			first, err := db.BeginTx(ctx, nil)
			require.NoError(t, err)
			defer func() { _ = first.Rollback() }()
			_, err = first.ExecContext(ctx, insertPendingMessage, tt.name+"-1", tt.name)
			require.NoError(t, err)
			var firstPID int
			require.NoError(t, first.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&firstPID))

			second := make(chan error, 1)
			go func() {
				_, err := db.ExecContext(ctx, insertPendingMessage, tt.name+"-2", tt.name)
				second <- err
			}()
			require.Eventually(t, func() bool {
				var waiting int
				err := db.QueryRowContext(ctx, `SELECT count(*) FROM pg_stat_activity
					WHERE datname = current_database() AND $1 = ANY(pg_blocking_pids(pid))`, firstPID).Scan(&waiting)
				return err == nil && waiting == 1
			}, barrierTimeout, 10*time.Millisecond, "the second insert must wait for the first")
			require.Empty(t, second)

			require.NoError(t, tt.finish(first))
			err = <-second
			if tt.fails {
				requireViolation(t, err, "23505", schema.MessageHistoryPendingExternalIDIndexName)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, 1, queryInt(t, db, `SELECT count(*) FROM message_history WHERE external_id = $1`, tt.name))
		})
	}
}

// The write that records an accepted email must not fail on the identifier the provider chose.
func TestLongProviderMessageIDIsStored(t *testing.T) {
	testutil.SkipIfShort(t)
	db := newSendingWorkspace(t)
	random := make([]byte, 5000)
	_, err := rand.Read(random)
	require.NoError(t, err)
	long := hex.EncodeToString(random)
	require.Len(t, long, 10_000)

	mustExec(t, db, insertPendingMessage, "m", "order-1")
	mustExec(t, db, `UPDATE message_history SET status = 'sent', sent_at = NOW(), provider_message_id = $1 WHERE id = 'm'`, long)
	assert.Equal(t, "m", queryString(t, db, `SELECT id FROM message_history WHERE provider_message_id = $1`, long))
}

func TestSuppressionIsFoundByAddressInAnyCase(t *testing.T) {
	testutil.SkipIfShort(t)
	db := newSendingWorkspace(t)
	mustExec(t, db, `INSERT INTO suppressions (address_hash, cause, active) VALUES (contact_opt_out_hash('Ada@Example.test'), 'hard_bounce', true)`)

	for address, want := range map[string]int{"ada@example.test": 1, "ADA@EXAMPLE.TEST": 1, "bob@example.test": 0} {
		assert.Equal(t, want, queryInt(t, db, `SELECT count(*) FROM suppressions WHERE address_hash = contact_opt_out_hash($1)`, address), address)
	}
}

func TestOptOutHashAcceptsUnsubscribeSource(t *testing.T) {
	testutil.SkipIfShort(t)
	db := newSendingWorkspace(t)
	const insert = `INSERT INTO contact_opt_out_hashes (email_hash, list_id, status, opted_out_at, source)
		VALUES (contact_opt_out_hash($1::text || '@example.test'), 'news', 'unsubscribed', NOW(), $1)`

	for _, source := range []string{"delete", "retention", "rename", "migration", "unsubscribe"} {
		mustExec(t, db, insert, source)
	}
	_, err := db.Exec(insert, "other")
	requireViolation(t, err, "23514", schema.OptOutHashSourceCheck)
}

// A broadcast written with nothing but the columns that have always been required.
func TestMinimalBroadcastIsAccepted(t *testing.T) {
	testutil.SkipIfShort(t)
	db := newSendingWorkspace(t)
	mustExec(t, db, `INSERT INTO broadcasts (id, workspace_id, name, status, audience, schedule, test_settings, created_at, updated_at)
		VALUES ('b', 'ws', 'B', 'draft', '{}', '{}', '{}', NOW(), NOW())`)

	assert.JSONEq(t, `{
		"commercial": true, "ab_phase": "none", "active_paused_seconds": 0, "test_paused_seconds": 0, "resume_seq": 0,
		"departure_seq": 0, "copy_state": "none", "audience_total": 0, "settled_expired_count": 0, "settled_cancelled_count": 0,
		"closure_seq": 0, "execution_attempts": 0, "relaunch_active": false
	}`, queryString(t, db, `SELECT jsonb_strip_nulls(to_jsonb(b)
		- ARRAY['id', 'workspace_id', 'name', 'status', 'audience', 'schedule', 'test_settings', 'created_at', 'updated_at',
			'test_phase_recipient_count', 'winner_phase_recipient_count', 'enqueued_count'])::text FROM broadcasts b`))
}
