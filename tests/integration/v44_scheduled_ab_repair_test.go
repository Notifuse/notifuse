//go:build integration

package integration

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/migrations"
	"github.com/Notifuse/notifuse/pkg/logger"
	"github.com/Notifuse/notifuse/tests/testutil"
	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Before 44, a scheduled A/B broadcast sent every variation to its whole audience, completed
// its task with no phase and stayed scheduled. The upgrade, run by the migration manager from
// 43, marks it completed, when its task did, and started at its first message. A scheduled
// broadcast still to send keeps its date. The workspace database's sessions are not in UTC.
//
// The upgrade goes on past 46.0, which does not start while a broadcast is sending: the
// broadcast sent before 44 does not stop it, since 44.0 finishes it on the way, but a scheduled
// broadcast with emails already sent and no finished task does, until it is cancelled.
//
// Plan: Notifuse/architecture plans/notifuse/fix-scheduled-ab-repair-and-pause-clock-plan.md
func TestV44RepairsTheScheduledABBroadcastsSentBefore44(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	suite := testutil.NewIntegrationTestSuite(t, appFactory)
	defer func() { suite.Cleanup() }()
	ctx := context.Background()
	systemDB := suite.DBManager.GetDB()

	workspace, wsDB := newV45Workspace(t, suite)

	var wsName, sysName string
	require.NoError(t, wsDB.QueryRow(`SELECT current_database()`).Scan(&wsName))
	require.NoError(t, systemDB.QueryRow(`SELECT current_database()`).Scan(&sysName))
	for _, name := range []string{wsName, sysName} {
		_, err := systemDB.Exec(fmt.Sprintf(`ALTER DATABASE %q SET timezone = 'America/New_York'`, name))
		require.NoError(t, err)
	}

	firstMessage := time.Now().UTC().Add(-48 * time.Hour).Truncate(time.Microsecond)
	taskDone := time.Now().UTC().Add(-47 * time.Hour).Truncate(time.Microsecond)

	leavesAt := time.Now().UTC().Add(48 * time.Hour).Truncate(time.Minute)

	// A scheduled A/B broadcast as a workspace of 43 holds it, with or without emails sent.
	abScheduled := func(name string, sent bool) string {
		t.Helper()
		id := uuid.New().String()
		_, err := wsDB.Exec(`
			INSERT INTO broadcasts (id, workspace_id, name, status, audience, schedule, test_settings, created_at, updated_at)
			VALUES ($1, $2, $3, 'scheduled', '{"list": "news", "exclude_unsubscribed": true}',
			        jsonb_build_object('is_scheduled', true, 'scheduled_date', $4::text, 'scheduled_time', $5::text, 'timezone', 'UTC'),
			        '{"enabled": true, "sample_percentage": 20, "variations": [{"variation_name": "A", "template_id": "tpl"}, {"variation_name": "B", "template_id": "other"}]}',
			        NOW(), NOW())`, id, workspace.ID, name, leavesAt.Format("2006-01-02"), leavesAt.Format("15:04"))
		require.NoError(t, err)
		if sent {
			seedWithoutTriggers(t, wsDB, fmt.Sprintf(`
				INSERT INTO message_history (id, contact_email, broadcast_id, template_id, template_version, channel, message_data, sent_at, created_at, updated_at)
				VALUES ('%s', 'ada@example.test', '%s', 'tpl', 1, 'email', '{}', '%[3]s', '%[3]s', '%[3]s')`,
				uuid.New().String(), id, firstMessage.Format(time.RFC3339Nano)))
		}
		return id
	}
	task := func(broadcastID, status, phase string, completedAt *time.Time) {
		t.Helper()
		_, err := systemDB.Exec(`INSERT INTO tasks (id, workspace_id, type, status, state, created_at, updated_at, completed_at, broadcast_id)
			VALUES ($1, $2, 'send_broadcast', $3, jsonb_build_object('send_broadcast', jsonb_build_object('broadcast_id', $5::text, 'phase', $4::text)),
			        now(), now(), $6, $5)`,
			uuid.New().String(), workspace.ID, status, phase, broadcastID, completedAt)
		require.NoError(t, err)
	}

	sentBefore44 := abScheduled("Sent before 44", true)
	task(sentBefore44, "completed", "", &taskDone)
	stillToSend := abScheduled("Still to send", false)
	task(stillToSend, "pending", "", nil)
	underWay := abScheduled("Under way", true)
	task(underWay, "completed", "test", &taskDone)
	noTask := abScheduled("No task", true)

	// The manager migrates every registered workspace: this test's is the only one with a database.
	_, err := systemDB.Exec(`DELETE FROM workspaces WHERE id <> $1`, workspace.ID)
	require.NoError(t, err)
	cfg := &config.Config{Database: *suite.DBManager.GetConfig(), Security: config.SecurityConfig{SecretKey: testutil.TestSecretKey}}
	upgradeFrom43 := func() error {
		_, err := systemDB.Exec(`UPDATE settings SET value = '43' WHERE key = 'db_version'`)
		require.NoError(t, err)
		err = migrations.NewManager(logger.NewLoggerWithLevel("disabled")).RunMigrations(ctx, cfg, systemDB)
		if err == migrations.ErrRestartRequired {
			return nil
		}
		return err
	}
	row := func(id string) (status string, completedAt, startedAt sql.NullTime) {
		t.Helper()
		require.NoError(t, wsDB.QueryRow(`SELECT status, completed_at, started_at FROM broadcasts WHERE id = $1`, id).
			Scan(&status, &completedAt, &startedAt))
		return
	}

	// With emails sent and no finished send, a broadcast is sending: the upgrade does not
	// start, and changes nothing. The one sent before 44 and the one still to send do not
	// stop it.
	err = upgradeFrom43()
	var refusal *migrations.PrecheckError
	require.ErrorAs(t, err, &refusal)
	require.Len(t, refusal.Reasons, 2)
	stopped := refusal.Reasons[0] + refusal.Reasons[1]
	assert.Contains(t, stopped, `broadcast "Under way"`)
	assert.Contains(t, stopped, `broadcast "No task"`)
	status, _, _ := row(sentBefore44)
	assert.Equal(t, "scheduled", status, "a refused upgrade changes nothing")

	// The operator cancels them with the previous version, and starts again.
	_, err = wsDB.Exec(`UPDATE broadcasts SET status = 'cancelled' WHERE id = ANY($1)`, pq.Array([]string{underWay, noTask}))
	require.NoError(t, err)
	require.NoError(t, upgradeFrom43())

	status, completedAt, startedAt := row(sentBefore44)
	assert.Equal(t, "completed", status, "the broadcast sent before 44 is over")
	require.True(t, completedAt.Valid)
	assert.True(t, taskDone.Equal(completedAt.Time), "completed when its task did: got %s, want %s", completedAt.Time, taskDone)
	require.True(t, startedAt.Valid)
	assert.True(t, firstMessage.Equal(startedAt.Time), "started at its first message")

	status, completedAt, _ = row(stillToSend)
	assert.Equal(t, "scheduled", status, "a send still to run is left scheduled")
	assert.False(t, completedAt.Valid)
	var due time.Time
	require.NoError(t, wsDB.QueryRow(`SELECT next_due_at FROM broadcasts WHERE id = $1 AND scheduled_at = next_due_at`, stillToSend).Scan(&due))
	assert.True(t, leavesAt.Equal(due), "it leaves at its date: got %s, want %s", due, leavesAt)
	for name, id := range map[string]string{"a send with a phase": underWay, "no task": noTask} {
		status, _, _ := row(id)
		assert.Equal(t, "cancelled", status, "%s is left as the operator put it", name)
	}
}
