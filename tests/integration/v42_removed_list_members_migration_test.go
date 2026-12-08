//go:build integration
// +build integration

package integration

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/app"
	"github.com/Notifuse/notifuse/internal/migrations"
	"github.com/Notifuse/notifuse/tests/testutil"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestV42RemovedListMembersMigration builds the state a workspace is in before 42, on the
// schema of 45 (keyed by email) — stored segment SQL and an installed automation trigger
// function that count removed list members, and the old contact_lists trigger functions —
// then runs the v42 migration the way the manager does. Everything is written in SQL: the
// running code writes for contacts keyed by id, which this database does not have yet.
func TestV42RemovedListMembersMigration(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	suite := testutil.NewIntegrationTestSuite(t, func(cfg *config.Config) testutil.AppInterface {
		return app.NewApp(cfg)
	})
	defer suite.Cleanup()

	bg := context.Background()
	workspace, db := newV45Workspace(t, suite)
	tag := strings.ToLower(strings.ReplaceAll(uuid.New().String(), "-", ""))[:8]

	exec := func(t *testing.T, query string, args ...interface{}) {
		t.Helper()
		_, err := db.ExecContext(bg, query, args...)
		require.NoError(t, err, query)
	}
	newList := func(t *testing.T, name string) string {
		t.Helper()
		id := "v42" + name + tag
		exec(t, `INSERT INTO lists (id, name) VALUES ($1, $1)`, id)
		return id
	}
	newContact := func(t *testing.T, name string) string {
		t.Helper()
		email := fmt.Sprintf("v42-%s-%s@example.com", name, tag)
		insertV45Contact(t, db, email)
		return email
	}
	addTo := func(t *testing.T, email, listID string, removed bool) {
		t.Helper()
		exec(t, `INSERT INTO contact_lists (email, list_id, status, deleted_at)
			VALUES ($1, $2, 'active', CASE WHEN $3 THEN NOW() END)`, email, listID, removed)
	}
	queued := func(t *testing.T, email string) bool {
		t.Helper()
		var n int
		require.NoError(t, db.QueryRowContext(bg,
			`SELECT COUNT(*) FROM contact_segment_queue WHERE email = $1`, email).Scan(&n))
		return n == 1
	}
	storedSQL := func(t *testing.T, segmentID string) string {
		t.Helper()
		var s sql.NullString
		require.NoError(t, db.QueryRowContext(bg,
			`SELECT generated_sql FROM segments WHERE id = $1`, segmentID).Scan(&s))
		return s.String
	}
	storedArgs := func(t *testing.T, segmentID string) string {
		t.Helper()
		var raw []byte
		require.NoError(t, db.QueryRowContext(bg,
			`SELECT generated_args FROM segments WHERE id = $1`, segmentID).Scan(&raw))
		return string(raw)
	}
	versionAndStatus := func(t *testing.T, segmentID string) string {
		t.Helper()
		var version int
		var status string
		require.NoError(t, db.QueryRowContext(bg,
			`SELECT version, status FROM segments WHERE id = $1`, segmentID).Scan(&version, &status))
		return fmt.Sprintf("%d/%s", version, status)
	}
	// matched runs a segment's stored SQL with its stored arguments, as the segment queue
	// of 45 does, and returns the emails it matches.
	matched := func(t *testing.T, segmentID string) []string {
		t.Helper()
		var args []interface{}
		require.NoError(t, json.Unmarshal([]byte(storedArgs(t, segmentID)), &args))
		rows, err := db.QueryContext(bg, storedSQL(t, segmentID), args...)
		require.NoError(t, err, "segment %s: stored SQL must execute", segmentID)
		defer func() { _ = rows.Close() }()
		var emails []string
		for rows.Next() {
			var email string
			require.NoError(t, rows.Scan(&email))
			emails = append(emails, email)
		}
		require.NoError(t, rows.Err())
		return emails
	}
	listLeaf := func(operator, listID, status string) map[string]interface{} {
		contactList := map[string]interface{}{"operator": operator, "list_id": listID}
		if status != "" {
			contactList["status"] = status
		}
		return map[string]interface{}{
			"kind": "leaf",
			"leaf": map[string]interface{}{"source": "contact_lists", "contact_list": contactList},
		}
	}
	insertSegment := func(t *testing.T, name string, tree interface{}, generated string, args []interface{}) string {
		t.Helper()
		id := "v42" + name + tag
		exec(t, `
			INSERT INTO segments (id, name, color, tree, timezone, version, status, generated_sql, generated_args, db_created_at, db_updated_at)
			VALUES ($1, $1, '#00BFFF', $2, 'UTC', 1, 'active', $3, $4, NOW(), NOW())`,
			id, mustJSON(t, tree), generated, mustJSON(t, args))
		return id
	}
	functionName := func(automationID string) string {
		return strings.ToLower("automation_trigger_" + automationID)
	}
	functionSource := func(t *testing.T, automationID string) string {
		t.Helper()
		var src string
		require.NoError(t, db.QueryRowContext(bg,
			`SELECT prosrc FROM pg_proc WHERE proname = $1`, functionName(automationID)).Scan(&src))
		return src
	}
	triggerOID := func(t *testing.T, automationID string) int64 {
		t.Helper()
		var oid int64
		require.NoError(t, db.QueryRowContext(bg,
			`SELECT oid FROM pg_trigger WHERE tgname = $1 AND NOT tgisinternal`, functionName(automationID)).Scan(&oid))
		return oid
	}
	timelineInserts := func(t *testing.T, email, kind, listID string) int {
		t.Helper()
		var n int
		require.NoError(t, db.QueryRowContext(bg,
			`SELECT COUNT(*) FROM contact_timeline WHERE email = $1 AND kind = $2 AND entity_id = $3 AND operation = 'insert'`,
			email, kind, listID).Scan(&n))
		return n
	}
	subscribeWebhook := func(t *testing.T, name, eventType, listID string) string {
		t.Helper()
		id := "v42" + name + tag
		exec(t, `INSERT INTO webhook_subscriptions (id, name, url, secret, settings)
			VALUES ($1, $1, 'https://hooks.example.com/v42', 'secret', $2)`,
			id, mustJSON(t, map[string]interface{}{"event_types": []string{eventType}, "list_ids": []string{listID}}))
		return id
	}
	runV42 := func(t *testing.T) {
		t.Helper()
		// Each workspace migration runs in its own transaction, which v42's savepoints need.
		tx, err := db.BeginTx(bg, nil)
		require.NoError(t, err)
		if mErr := (&migrations.V42Migration{}).UpdateWorkspace(bg, &config.Config{}, workspace, tx); mErr != nil {
			_ = tx.Rollback()
			t.Fatalf("v42 UpdateWorkspace failed: %v", mErr)
		}
		require.NoError(t, tx.Commit())
	}

	// --- pre-42 state ----------------------------------------------------------------

	listX := newList(t, "x")
	listW := newList(t, "w")

	member := newContact(t, "member")
	addTo(t, member, listX, false)
	removed := newContact(t, "removed")
	addTo(t, removed, listX, true)
	wRemoved := newContact(t, "wremoved")
	addTo(t, wRemoved, listW, true)

	const (
		oldIn    = "SELECT email FROM contacts WHERE EXISTS (SELECT 1 FROM contact_lists cl JOIN lists l ON cl.list_id = l.id WHERE cl.email = contacts.email AND cl.list_id = $1 AND cl.status = $2 AND l.deleted_at IS NULL)"
		newIn    = "SELECT email FROM contacts WHERE EXISTS (SELECT 1 FROM contact_lists cl JOIN lists l ON cl.list_id = l.id WHERE cl.email = contacts.email AND cl.list_id = $1 AND cl.status = $2 AND cl.deleted_at IS NULL AND l.deleted_at IS NULL)"
		oldNotIn = "SELECT email FROM contacts WHERE NOT EXISTS (SELECT 1 FROM contact_lists cl JOIN lists l ON cl.list_id = l.id WHERE cl.email = contacts.email AND cl.list_id = $1 AND l.deleted_at IS NULL)"
		newNotIn = "SELECT email FROM contacts WHERE NOT EXISTS (SELECT 1 FROM contact_lists cl JOIN lists l ON cl.list_id = l.id WHERE cl.email = contacts.email AND cl.list_id = $1 AND cl.deleted_at IS NULL AND l.deleted_at IS NULL)"
		newW     = "SELECT email FROM contacts WHERE EXISTS (SELECT 1 FROM contact_lists cl JOIN lists l ON cl.list_id = l.id WHERE cl.email = contacts.email AND cl.list_id = $1 AND cl.deleted_at IS NULL AND l.deleted_at IS NULL)"
		// Saved by an older builder: a custom_json key check compiled before the builder
		// started guarding it with jsonb_typeof.
		oldOlder = "SELECT email FROM contacts WHERE (EXISTS (SELECT 1 FROM contact_lists cl JOIN lists l ON cl.list_id = l.id WHERE cl.email = contacts.email AND cl.list_id = $1 AND cl.status = $2 AND l.deleted_at IS NULL) AND NOT (custom_json_1 ? $3))"
		newOlder = "SELECT email FROM contacts WHERE (EXISTS (SELECT 1 FROM contact_lists cl JOIN lists l ON cl.list_id = l.id WHERE cl.email = contacts.email AND cl.list_id = $1 AND cl.status = $2 AND cl.deleted_at IS NULL AND l.deleted_at IS NULL) AND NOT (custom_json_1 ? $3))"
	)
	inSegment := insertSegment(t, "in", listLeaf("in", listX, "active"), oldIn, []interface{}{listX, "active"})
	notInSegment := insertSegment(t, "notin", listLeaf("not_in", listX, ""), oldNotIn, []interface{}{listX})
	// Stands for a segment v36 or v37 already recompiled with the fixed builder.
	wSegment := insertSegment(t, "w", listLeaf("in", listW, ""), newW, []interface{}{listW})
	olderSegment := insertSegment(t, "older", map[string]interface{}{
		"kind": "branch",
		"branch": map[string]interface{}{"operator": "and", "leaves": []interface{}{
			listLeaf("in", listX, "active"),
			map[string]interface{}{"kind": "leaf", "leaf": map[string]interface{}{
				"source": "contacts",
				"contact": map[string]interface{}{"filters": []interface{}{map[string]interface{}{
					"field_name": "custom_json_1", "field_type": "json", "operator": "is_not_set",
					"json_path": []string{"tier"},
				}}},
			}},
		}},
	}, oldOlder, []interface{}{listX, "active", "tier"})
	// A segment whose tree no longer compiles (a list condition without a list), with old
	// SQL.
	uncompilable := insertSegment(t, "broken", listLeaf("in", "", "active"), oldIn, []interface{}{listX, "active"})

	// The live automation's function, as the generator installed it before 42, and a paused
	// automation, which has none.
	liveID := "v42live" + tag
	eventName := "v42_condition_" + tag
	insertV45Automation(t, db, workspace.ID, liveID, "",
		map[string]interface{}{"event_kind": "custom_event", "custom_event_name": eventName, "frequency": "once",
			"conditions": listLeaf("in", listX, "active")},
		"n1", []map[string]interface{}{{"id": "n1", "automation_id": liveID, "type": "trigger",
			"config": map[string]interface{}{}, "position": map[string]interface{}{"x": 0, "y": 0}}})
	oldCondition := "EXISTS (SELECT 1 FROM contact_lists cl JOIN lists l ON cl.list_id = l.id WHERE cl.email = NEW.email AND cl.list_id = '" + listX + "' AND cl.status = 'active' AND l.deleted_at IS NULL)"
	installOldAutomationTrigger(t, db, liveID, "NEW.kind = 'custom_event."+eventName+"'",
		`IF (`+oldCondition+`) THEN
				PERFORM automation_enroll_contact('`+liveID+`', NEW.email, 'n1', 'once', NULL);
			END IF;`)
	pausedID := "v42paused" + tag
	insertV45Automation(t, db, workspace.ID, pausedID, "",
		map[string]interface{}{"event_kind": "custom_event", "custom_event_name": "v42_paused_" + tag, "frequency": "once",
			"conditions": listLeaf("in", listX, "active")},
		"n1", []map[string]interface{}{{"id": "n1", "automation_id": pausedID, "type": "trigger",
			"config": map[string]interface{}{}, "position": map[string]interface{}{"x": 0, "y": 0}}})
	exec(t, `UPDATE automations SET status = 'paused' WHERE id = $1`, pausedID)
	oidBefore := triggerOID(t, liveID)

	// The old contact_lists timeline function is the real old code: v23 installed it.
	require.NoError(t, (&migrations.V23Migration{}).UpdateWorkspace(bg, &config.Config{}, workspace, db))
	// A stub, so asserting that v42 installs the webhook function means something.
	exec(t, `CREATE OR REPLACE FUNCTION webhook_contact_lists_trigger()
		RETURNS TRIGGER AS $$ BEGIN RETURN NEW; END; $$ LANGUAGE plpgsql`)
	subscriptionID := subscribeWebhook(t, "subscribed", "list.subscribed", listX)

	// The segment queue of 45 drained what the fixture's writes queued.
	exec(t, `DELETE FROM contact_segment_queue`)

	// The old behaviour: a removed contact stays in "in list".
	require.Contains(t, matched(t, inSegment), removed, "pre-42, a removed contact stays in \"in list\"")
	require.NotContains(t, matched(t, notInSegment), removed)
	require.False(t, queued(t, member))

	// --- migrate ---------------------------------------------------------------------

	segments := []string{inSegment, notInSegment, wSegment, olderSegment, uncompilable}
	argsBefore := map[string]string{}
	stateBefore := map[string]string{}
	for _, segmentID := range segments {
		argsBefore[segmentID] = storedArgs(t, segmentID)
		stateBefore[segmentID] = versionAndStatus(t, segmentID)
	}

	runV42(t)

	t.Run("stored segment SQL is patched in place and still executes", func(t *testing.T) {
		assert.Equal(t, newIn, storedSQL(t, inSegment))
		assert.Equal(t, newNotIn, storedSQL(t, notInSegment))
		assert.Equal(t, newW, storedSQL(t, wSegment), "an already-fixed segment is left alone")
		assert.Equal(t, newIn, storedSQL(t, uncompilable), "a segment whose tree no longer compiles is patched too")
		assert.Equal(t, newOlder, storedSQL(t, olderSegment),
			"only the list condition changes: no other builder change since the segment was saved is applied")

		assert.Equal(t, []string{member}, matched(t, inSegment), "the removed contact leaves \"in list\"")
		assert.Contains(t, matched(t, notInSegment), removed, "and joins \"not in list\"")
		assert.NotContains(t, matched(t, notInSegment), member)
		matched(t, olderSegment)

		for _, segmentID := range segments {
			assert.Equal(t, argsBefore[segmentID], storedArgs(t, segmentID), "segment %s: generated_args untouched", segmentID)
			assert.Equal(t, stateBefore[segmentID], versionAndStatus(t, segmentID), "segment %s: version and status untouched", segmentID)
		}
	})

	t.Run("removed members of lists segments use are re-queued", func(t *testing.T) {
		assert.True(t, queued(t, removed))
		assert.True(t, queued(t, wRemoved), "list IDs come from every segment, including one already fixed")
		assert.False(t, queued(t, member))
	})

	t.Run("the live automation's function is patched in place", func(t *testing.T) {
		assert.Contains(t, functionSource(t, liveID),
			"IF (EXISTS (SELECT 1 FROM contact_lists cl JOIN lists l ON cl.list_id = l.id WHERE cl.email = NEW.email AND cl.list_id = '"+listX+"' AND cl.status = 'active' AND cl.deleted_at IS NULL AND l.deleted_at IS NULL)) THEN")
		assert.Equal(t, oidBefore, triggerOID(t, liveID), "the trigger itself is untouched")

		// The patched function enrols the member and not the removed contact.
		for _, email := range []string{member, removed} {
			exec(t, `INSERT INTO custom_events (event_name, external_id, email, occurred_at) VALUES ($1, $2, $3, NOW())`,
				eventName, uuid.New().String(), email)
		}
		assert.Equal(t, []string{member}, queryStrings(t, db,
			`SELECT contact_email FROM contact_automations WHERE automation_id = $1`, liveID))

		assert.Empty(t, queryStrings(t, db, `SELECT tgname FROM pg_trigger WHERE tgname = $1`, functionName(pausedID)),
			"a paused automation is not armed by the migration")
	})

	t.Run("a re-add records a subscription on the timeline and as a webhook", func(t *testing.T) {
		before := timelineInserts(t, removed, "list.subscribed", listX)
		exec(t, `UPDATE contact_lists SET deleted_at = NULL, updated_at = NOW() WHERE email = $1 AND list_id = $2`, removed, listX)
		assert.Equal(t, before+1, timelineInserts(t, removed, "list.subscribed", listX))

		deliveries := b24Deliveries(t, db, subscriptionID, removed)
		require.Len(t, deliveries, 1)
		assert.Equal(t, "list.subscribed", deliveries[0].eventType)
		prev, present := deliveries[0].payload["previous_status"]
		assert.True(t, present)
		assert.Nil(t, prev)

		// Back to the removed state for the re-run check.
		exec(t, `UPDATE contact_lists SET deleted_at = NOW(), updated_at = NOW() WHERE email = $1 AND list_id = $2`, removed, listX)
	})

	t.Run("a contact who unsubscribed and subscribes again sends list.pending", func(t *testing.T) {
		resubList := newList(t, "resub")
		pendingSubscription := subscribeWebhook(t, "pending", "list.pending", resubList)
		resub := newContact(t, "resub")
		exec(t, `INSERT INTO contact_lists (email, list_id, status) VALUES ($1, $2, 'unsubscribed')`, resub, resubList)

		exec(t, `UPDATE contact_lists SET status = 'pending', updated_at = NOW() WHERE email = $1 AND list_id = $2`, resub, resubList)

		deliveries := b24Deliveries(t, db, pendingSubscription, resub)
		require.Len(t, deliveries, 1)
		assert.Equal(t, "list.pending", deliveries[0].eventType)
		assert.Equal(t, "pending", deliveries[0].payload["status"])
		assert.Equal(t, "unsubscribed", deliveries[0].payload["previous_status"])
	})

	t.Run("re-running the migration changes nothing", func(t *testing.T) {
		sqlBefore := map[string]string{}
		for _, segmentID := range segments {
			sqlBefore[segmentID] = storedSQL(t, segmentID)
		}
		body := functionSource(t, liveID)

		runV42(t)

		for _, segmentID := range segments {
			assert.Equal(t, sqlBefore[segmentID], storedSQL(t, segmentID), "segment %s", segmentID)
		}
		assert.Equal(t, body, functionSource(t, liveID))
		assert.Equal(t, []string{member}, matched(t, inSegment))
	})
}
