package integration

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/migrations"
	"github.com/Notifuse/notifuse/pkg/crypto"
)

// Each email of an automation belongs to one journey: given to another, it could leave although its
// contact stopped the right one.
//
// Requirements: SEND-051, SEND-108.
func TestWaitingAutomationEmailKeepsItsJourneyAfterTheUpgrade(t *testing.T) {
	system := newV46Installation(t)
	id, db := system.workspace(t)
	execSQL(t, db, `INSERT INTO lists (id, name) VALUES ('news', 'News')`)
	execSQL(t, db, `INSERT INTO contacts (id, email) SELECT gen_random_uuid(), n || '@example.test' FROM unnest(ARRAY['ada', 'twice', 'gone', 'moved']) n`)
	insertV45Automation(t, db, id, "welcome", "news", map[string]interface{}{}, "", []map[string]interface{}{
		{"id": "free", "type": "email", "config": map[string]interface{}{"template_id": "letter"}},
		{"id": "imposed", "type": "email", "config": map[string]interface{}{"template_id": "letter", "integration_id": "smtp"}},
	})
	execSQL(t, db, `UPDATE automations SET status = 'paused'`)
	execSQL(t, db, `INSERT INTO contact_automations (id, automation_id, contact_id, status, entered_at)
		SELECT j.id, 'welcome', c.id, 'completed', now() - j.age FROM contacts c
		JOIN (VALUES ('only', 'ada', interval '1 hour'), ('later', 'ada', interval '-1 hour'), ('first', 'twice', interval '2 hours'), ('second', 'twice', interval '1 hour'),
			('of-gone', 'gone', interval '1 hour'), ('of-moved', 'moved', interval '1 hour')) AS j(id, contact, age) ON c.email = j.contact || '@example.test'`)

	email := func(messageID, contact, payload string) {
		insertV46AutomationEmail(t, db, messageID, "pending", 0)
		execSQL(t, db, `UPDATE email_queue q SET contact_id = c.id, contact_email = c.email, payload = q.payload || $3::jsonb FROM contacts c WHERE q.message_id = $1 AND c.email = $2::text || '@example.test'`, messageID, contact, payload)
	}
	step := func(messageID, journey, node string) {
		execSQL(t, db, `INSERT INTO automation_node_executions (id, contact_automation_id, automation_id, node_id, node_type, action, output)
			VALUES ($1::text, $2, 'welcome', $3, 'email', 'completed', jsonb_build_object('message_id', $1::text))`, messageID, journey, node)
	}
	email("alone", "ada", `{}`)
	email("named", "twice", `{"contact_automation_id": "second"}`)
	email("named-gone", "ada", `{"contact_automation_id": "deleted since"}`)
	email("stepped", "twice", `{}`)
	step("stepped", "first", "imposed")
	email("stepped-free", "twice", `{}`)
	step("stepped-free", "second", "free")
	email("ambiguous", "twice", `{}`)
	email("capitals", "ada", `{}`)
	execSQL(t, db, `UPDATE email_queue SET contact_email = 'Ada@Example.test' WHERE message_id = 'capitals'`)
	email("no-list", "ada", `{"list_id": null}`)
	email("contact-gone", "gone", `{}`)
	email("contact-moved", "moved", `{}`)
	email("told", "ada", `{}`)
	execSQL(t, db, `INSERT INTO inbound_webhook_events (id, type, source, integration_id, recipient_email, message_id, timestamp, raw_payload, created_at)
		VALUES (gen_random_uuid(), 'delivered', 'mailgun', 'smtp', 'ada@example.test', 'told', now(), '{}', now())`)
	execSQL(t, db, `INSERT INTO message_history (id, contact_email, contact_id, automation_id, template_id, template_version, channel, message_data, status_info, sent_at)
		SELECT q.message_id, q.contact_email, q.contact_id, 'welcome', 'letter', 1, 'email', '{"data": {"name": "Ada"}}', 'refused by moved@example.test', now()
		FROM email_queue q WHERE q.message_id IN ('alone', 'contact-moved')`)
	execSQL(t, db, `UPDATE contacts SET email = 'elsewhere@example.test' WHERE email = 'moved@example.test'`)
	execSQL(t, db, `UPDATE email_queue SET contact_email = 'moved@example.test' WHERE message_id = 'contact-moved'`)
	execSQL(t, db, `DELETE FROM contacts WHERE email = 'gone@example.test'`)

	require.NoError(t, system.upgrade(context.Background()))

	assert.Equal(t, []string{"alone only", "capitals only", "named second", "no-list only", "stepped first", "stepped-free second"},
		queryStrings(t, db, `SELECT id || ' ' || contact_automation_id FROM send_requests ORDER BY id`))
	assert.Equal(t, []string{"stepped-free"}, queryStrings(t, db, `SELECT id FROM send_requests WHERE forced_integration_id IS DISTINCT FROM 'smtp'`),
		"a provider that a step with this template imposes holds, unless the email is known to come from another step")
	assert.Equal(t, 0, queryInt(t, db, `SELECT count(*) FROM send_requests WHERE list_id IS DISTINCT FROM 'news'`), "the refusals of the list hold for every one of them")
	assert.Equal(t, []string{"ambiguous automation_exited", "contact-gone contact_deleted", "contact-moved address_changed", "named-gone automation_exited"},
		queryStrings(t, db, `SELECT id || ' ' || cause FROM message_history WHERE status = 'skipped' ORDER BY id`))
	assert.Equal(t, 0, queryInt(t, db, `SELECT count(*) FROM message_history WHERE id = 'told'`), "nothing is written of an email that left")
	assert.Equal(t, 1, queryInt(t, db, `SELECT count(*) FROM message_history WHERE id = 'contact-moved' AND message_data = '{}' AND status_info IS NULL`))
	assert.Equal(t, 1, queryInt(t, db, `SELECT count(*) FROM message_history WHERE id = 'alone' AND message_data->'data'->>'name' = 'Ada'`))
	assert.Equal(t, 0, queryInt(t, db, `SELECT count(*) FROM message_history WHERE id = 'contact-gone' AND (contact_email LIKE 'gone%' OR contact_id IS NOT NULL)`))
}

// Requirements: SEND-050, SEND-108.
func TestLongQueueOfAutomationEmailsIsConvertedWhole(t *testing.T) {
	system := newV46Installation(t)
	id, db := system.workspace(t)
	insertV45Automation(t, db, id, "welcome", "news", map[string]interface{}{}, "", []map[string]interface{}{})
	execSQL(t, db, `UPDATE automations SET status = 'paused'`)
	execSQL(t, db, `INSERT INTO contacts (id, email) SELECT gen_random_uuid(), 'c' || n || '@example.test' FROM generate_series(1, 1203) n`)
	execSQL(t, db, `INSERT INTO contact_automations (id, automation_id, contact_id, status, entered_at) SELECT 'j-' || split_part(email, '@', 1), 'welcome', id, 'completed', now() - interval '1 hour' FROM contacts`)
	execSQL(t, db, `INSERT INTO email_queue (id, status, source_type, source_id, integration_id, provider_kind, contact_email, contact_id, message_id, template_id, payload)
		SELECT gen_random_uuid(), 'pending', 'automation', 'welcome', 'smtp', 'smtp', email, id, 'm-' || split_part(email, '@', 1), 'letter', '{"from_address": "team@example.test"}' FROM contacts`)
	require.NoError(t, system.upgrade(context.Background()))
	assert.Equal(t, 1203, queryInt(t, db, `SELECT count(*) FROM send_requests r JOIN send_request_inputs i ON i.request_id = r.id JOIN message_history m ON m.id = r.id AND m.status = 'pending'
		WHERE substr(r.id, 3) = substr(r.contact_automation_id, 3) AND r.contact_email = substr(r.id, 3) || '@example.test'`))
}

// The new key is put in front of the old one, the upgrade stops half way, and it is finished with
// the old key alone: every email that waits still opens.
//
// Requirements: SEND-050, SEND-108.
func TestUpgradeFinishedWithAnotherListOfKeysKeepsItsEmails(t *testing.T) {
	system := newV46Installation(t)
	firstID, first := system.workspace(t)
	secondID, second := system.workspace(t)
	// The upgrade reads the workspaces in the order they were last written.
	for i, db := range []*sql.DB{first, second} {
		id := []string{firstID, secondID}[i]
		system.storeSecretKey(t, id, v47SecretKey)
		execSQL(t, db, `INSERT INTO contacts (id, email) VALUES (gen_random_uuid(), 'ada@example.test')`)
		insertV45Automation(t, db, id, "welcome", "", map[string]interface{}{}, "", []map[string]interface{}{})
		execSQL(t, db, `UPDATE automations SET status = 'paused'`)
		execSQL(t, db, `INSERT INTO contact_automations (id, automation_id, contact_id, status, entered_at) SELECT 'journey', 'welcome', id, 'completed', now() - interval '1 hour' FROM contacts`)
		insertV46AutomationEmail(t, db, "waiting", "pending", 0)
	}
	holder, err := second.Begin()
	require.NoError(t, err)
	defer func() { _ = holder.Rollback() }()
	_, err = holder.Exec(`LOCK TABLE broadcasts IN ROW EXCLUSIVE MODE`)
	require.NoError(t, err)
	security := system.cfg.Security
	system.cfg.Security.SecretKey, system.cfg.Security.SecretKeyIsList = "a new key, not in use before now!", true
	system.cfg.Security.PreviousSecretKeys = []string{v47SecretKey}
	require.Error(t, system.upgrade(context.Background()))
	require.False(t, hasEmailQueue(t, first))
	require.True(t, system.unfinished(t))

	require.NoError(t, holder.Rollback())
	system.cfg.Security = security
	require.NoError(t, system.upgrade(context.Background()))
	for _, db := range []*sql.DB{first, second} {
		var envelope string
		require.NoError(t, db.QueryRow(`SELECT encrypted_envelope FROM send_request_inputs WHERE request_id = 'waiting'`).Scan(&envelope))
		_, _, err := crypto.DecryptWithKeysAAD(envelope, []string{v47SecretKey}, "send_request_inputs:waiting:envelope")
		assert.NoError(t, err)
	}
}

// Each sign alone tells that a broadcast is sending.
//
// Requirements: SEND-052.
func TestUpgradeRefusesABroadcastThatOneSignSaysIsSending(t *testing.T) {
	system := newV46Installation(t)
	id, db := system.workspace(t)
	insertV46Broadcast(t, db, "one", "scheduled", v46ScheduleAt(time.Now().Add(48*time.Hour)))
	for _, sign := range []struct{ name, workspace, undo string }{
		{"its status", `UPDATE broadcasts SET status = 'processing'`, `UPDATE broadcasts SET status = 'scheduled'`},
		{"an email that waits", `INSERT INTO email_queue (id, status, source_type, source_id, integration_id, provider_kind, contact_email, message_id, template_id, payload)
			VALUES (gen_random_uuid(), 'pending', 'broadcast', 'one', 'smtp', 'smtp', 'ada@example.test', 'm', 'letter', '{}')`, `DELETE FROM email_queue`},
		{"a history", `INSERT INTO message_history (id, contact_email, broadcast_id, template_id, template_version, channel, message_data, sent_at)
			VALUES ('m', 'ada@example.test', 'one', 'letter', 1, 'email', '{}', now())`, `DELETE FROM message_history`},
		{"its start", `UPDATE broadcasts SET started_at = now()`, `UPDATE broadcasts SET started_at = NULL`},
		{"its task", ``, ``},
	} {
		if sign.workspace != "" {
			execSQL(t, db, sign.workspace)
		} else {
			require.NoError(t, insertV46Task(t, system.db, id, "one", "running"))
		}
		var refused *migrations.PrecheckError
		require.ErrorAs(t, system.upgrade(context.Background()), &refused, sign.name)
		assert.Len(t, refused.Reasons, 1, sign.name)
		assert.Equal(t, "46", system.version(t))
		if sign.undo != "" {
			execSQL(t, db, sign.undo)
		}
	}
	execSQL(t, system.db, `DELETE FROM tasks WHERE type = 'send_broadcast'`)
	require.NoError(t, system.upgrade(context.Background()), "without any of them")
}
