//go:build integration

package integration

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/config"
	intdb "github.com/Notifuse/notifuse/internal/database"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/migrations"
	"github.com/Notifuse/notifuse/pkg/logger"
	"github.com/Notifuse/notifuse/tests/testutil"
)

// These tests upgrade the database of a server that still runs the previous version.

// steppedMigration runs a step of the test inside the upgrade to 47.0. A nil step does nothing.
type steppedMigration struct {
	*migrations.V47Migration
	closed    func() error // past the point of no return, before anything is converted
	converted func() error // in the transaction of each workspace, once it is converted
	reopen    func() error // before the point of no return is taken back
}

func (m *steppedMigration) UpdateSystem(ctx context.Context, cfg *config.Config, db migrations.DBExecutor) error {
	if m.closed != nil {
		if err := m.closed(); err != nil {
			return err
		}
	}
	return m.V47Migration.UpdateSystem(ctx, cfg, db)
}

func (m *steppedMigration) UpdateWorkspace(ctx context.Context, cfg *config.Config, workspace *domain.Workspace, db migrations.DBExecutor) error {
	if err := m.V47Migration.UpdateWorkspace(ctx, cfg, workspace, db); err != nil || m.converted == nil {
		return err
	}
	return m.converted()
}

func (m *steppedMigration) Reopen(ctx context.Context, db migrations.DBExecutor) error {
	if m.reopen != nil {
		if err := m.reopen(); err != nil {
			return err
		}
	}
	return m.V47Migration.Reopen(ctx, db)
}

func runRelease(ctx context.Context, cfg *config.Config, db *sql.DB, version float64, steps ...migrations.MajorMigrationInterface) error {
	return migrations.NewManager(logger.NewLoggerWithLevel("disabled"), migrations.WithRelease(version, steps...)).RunMigrations(ctx, cfg, db)
}

// upgradeUnder upgrades the installation of a running server, stopped in closed.
func upgradeUnder(t *testing.T, h *phase2Harness, closed func() error) error {
	t.Helper()
	system := h.suite.DBManager.GetDB()
	execSQL(t, system, `DELETE FROM workspaces WHERE id <> $1`, h.workspaceID)
	cfg := &config.Config{Database: *h.suite.DBManager.GetConfig(), Security: h.suite.Config.Security}
	return runRelease(context.Background(), cfg, system, 47, &steppedMigration{V47Migration: &migrations.V47Migration{}, closed: closed})
}

// A request of the previous version is stopped between its two databases: it holds the broadcast,
// and is about to write or delete its task.
//
// Requirements: SEND-050, SEND-052, SEND-108.
func TestScheduleDuringTheUpgradeFailsWithoutBlockingIt(t *testing.T) {
	later := time.Now().UTC().Add(48 * time.Hour)
	for name, test := range map[string]struct {
		scheduled bool
		call      func(h *phase2Harness) (*http.Response, error)
		accepted  bool
		status    string
	}{
		"send now": {false, func(h *phase2Harness) (*http.Response, error) {
			return h.client.ScheduleBroadcast(map[string]interface{}{"workspace_id": h.workspaceID, "id": h.broadcastID, "send_now": true})
		}, false, "draft"},
		"schedule": {false, func(h *phase2Harness) (*http.Response, error) {
			return h.client.ScheduleBroadcast(map[string]interface{}{"workspace_id": h.workspaceID, "id": h.broadcastID, "send_now": false,
				"scheduled_date": later.Format("2006-01-02"), "scheduled_time": later.Format("15:04"), "timezone": "UTC"})
		}, false, "draft"},
		"back to draft": {true, func(h *phase2Harness) (*http.Response, error) {
			return h.client.UnscheduleBroadcast(map[string]interface{}{"workspace_id": h.workspaceID, "id": h.broadcastID})
		}, true, "draft"},
		"cancel": {true, func(h *phase2Harness) (*http.Response, error) {
			return h.client.CancelBroadcast(map[string]interface{}{"workspace_id": h.workspaceID, "id": h.broadcastID})
		}, true, "cancelled"},
	} {
		t.Run(name, func(t *testing.T) {
			h := setupPhase2(t, 2, 600)
			defer testutil.CleanupTestEnvironment()
			defer func() { h.suite.Cleanup() }()
			ctx := context.Background()
			system := h.suite.DBManager.GetDB()
			db, err := h.factory.GetWorkspaceDB(h.workspaceID)
			require.NoError(t, err)
			if test.scheduled {
				response, err := h.client.ScheduleBroadcast(map[string]interface{}{"workspace_id": h.workspaceID, "id": h.broadcastID, "send_now": false,
					"scheduled_date": later.Format("2006-01-02"), "scheduled_time": later.Format("15:04"), "timezone": "UTC"})
				require.NoError(t, err)
				_ = response.Body.Close()
				require.Equal(t, http.StatusOK, response.StatusCode)
			}
			execSQL(t, system, `CREATE FUNCTION hold_the_task() RETURNS trigger AS $$ BEGIN
				PERFORM pg_advisory_xact_lock(4747);
				RETURN COALESCE(NEW, OLD);
			END $$ LANGUAGE plpgsql`)
			execSQL(t, system, `CREATE TRIGGER hold_the_task BEFORE INSERT OR UPDATE OR DELETE ON tasks FOR EACH ROW EXECUTE FUNCTION hold_the_task()`)
			gate, err := system.Begin()
			require.NoError(t, err)
			defer func() { _ = gate.Rollback() }()
			_, err = gate.Exec(`SELECT pg_advisory_xact_lock(4747)`)
			require.NoError(t, err)

			status := make(chan int, 1)
			var background sync.WaitGroup
			err = upgradeUnder(t, h, func() error {
				background.Add(2)
				go func() {
					defer background.Done()
					response, err := test.call(h)
					if err != nil {
						status <- 0
						return
					}
					_ = response.Body.Close()
					status <- response.StatusCode
				}()
				if !assert.Eventually(t, func() bool { return sessionsWaitingOnLock(ctx, system, "tasks") == 1 }, 10*time.Second, 10*time.Millisecond, "the request writes its task") {
					return errors.New("the request never reached its task")
				}
				go func() {
					defer background.Done()
					assert.Eventually(t, func() bool { return sessionsWaitingOnLock(ctx, db, "LOCK TABLE broadcasts") == 1 }, 4*time.Second, 5*time.Millisecond, "the upgrade waits for the request")
					_ = gate.Rollback()
				}()
				return nil
			})
			background.Wait()
			require.NoError(t, err)
			assert.Equal(t, test.accepted, <-status == http.StatusOK)
			assert.Equal(t, test.status, queryStrings(t, db, `SELECT status FROM broadcasts WHERE id = $1`, h.broadcastID)[0])
			assert.Equal(t, 0, queryInt(t, system, `SELECT count(*) FROM tasks WHERE type = 'send_broadcast'`))
			assert.Equal(t, 0, queryInt(t, system, `SELECT count(*) FROM settings WHERE key = 'db_version_resume_from'`))
			assert.False(t, hasEmailQueue(t, db))
		})
	}
}

// Requirements: SEND-051, SEND-108.
func TestRetryFailedDuringTheUpgradeKeepsTheFailures(t *testing.T) {
	h := setupPhase2(t, 2, 600)
	defer testutil.CleanupTestEnvironment()
	defer func() { h.suite.Cleanup() }()
	db, err := h.factory.GetWorkspaceDB(h.workspaceID)
	require.NoError(t, err)
	execSQL(t, db, `UPDATE broadcasts SET status = 'processed', started_at = now(), completed_at = now(), enqueued_count = 2 WHERE id = $1`, h.broadcastID)
	insertV45QueueRow(t, db, h.broadcastID, "failed", 3, 3)
	execSQL(t, db, `UPDATE email_queue SET message_id = 'first'`)
	insertV45QueueRow(t, db, h.broadcastID, "failed", 3, 3)

	err = upgradeUnder(t, h, func() error {
		response, err := h.client.Post("/api/broadcasts.retryFailed", map[string]interface{}{"workspace_id": h.workspaceID, "id": h.broadcastID})
		if err != nil {
			return err
		}
		_ = response.Body.Close()
		assert.Equal(t, http.StatusOK, response.StatusCode)
		assert.Equal(t, 0, queryInt(t, db, `SELECT count(*) FROM email_queue WHERE status = 'failed' AND attempts >= max_attempts`), "the previous version queued them again")
		execSQL(t, db, `UPDATE email_queue SET status = 'processing' WHERE id = (SELECT id FROM email_queue ORDER BY id LIMIT 1)`)
		return nil
	})
	require.NoError(t, err)
	assert.False(t, hasEmailQueue(t, db))
	assert.Equal(t, 2, queryInt(t, db, `SELECT count(*) FROM message_history WHERE broadcast_id = $1 AND (status = 'failed' OR sent_at IS NOT NULL)`, h.broadcastID), "each of them keeps a history")
	assert.Equal(t, 1, queryInt(t, db, `SELECT count(*) FROM broadcasts WHERE id = $1 AND status = 'completed'`, h.broadcastID))
	assert.Equal(t, 0, queryInt(t, db, `SELECT count(*) FROM send_requests`), "none of them leaves by itself")
}

// Two servers start on the new version. The first one stops, and takes nothing back.
//
// Requirements: SEND-050.
func TestSecondServerResumesTheUpgradeOfAStoppedOne(t *testing.T) {
	stopped := errors.New("the server is stopped")
	for name, convertedFirst := range map[string]int{"after the point of no return": 0, "after a workspace": 1} {
		t.Run(name, func(t *testing.T) {
			system := newV46Installation(t)
			var databases []*sql.DB
			for range 3 {
				_, db := system.workspace(t)
				insertV46Broadcast(t, db, "later", "scheduled", v46ScheduleAt(time.Now().Add(48*time.Hour)))
				databases = append(databases, db)
			}
			converted := func() (n int) {
				for _, db := range databases {
					if !hasEmailQueue(t, db) {
						n++
					}
				}
				return n
			}
			second := make(chan error, 1)
			startSecond := func() {
				go func() { second <- system.upgrade(context.Background()) }()
				system.waitForMigrationLockWaiters(t, 1)
				assert.Empty(t, second, "the second server waits for the first")
			}
			first := &steppedMigration{V47Migration: &migrations.V47Migration{}, reopen: func() error { return stopped }}
			if convertedFirst == 0 {
				first.closed = func() error { startSecond(); return stopped }
			} else {
				calls := 0
				first.converted = func() error {
					if calls++; calls <= convertedFirst {
						return nil
					}
					assert.Equal(t, convertedFirst, converted())
					startSecond()
					return stopped
				}
			}
			require.ErrorIs(t, runRelease(context.Background(), system.cfg, system.db, 47, first), stopped)
			require.NoError(t, <-second)
			assert.Equal(t, "47", system.version(t))
			assert.False(t, system.unfinished(t))
			assert.Equal(t, 3, converted())
			for _, db := range databases {
				assert.Equal(t, 1, queryInt(t, db, `SELECT count(*) FROM broadcasts WHERE status = 'scheduled' AND next_due_at > now()`))
			}
		})
	}
}

// loseMigrationLock ends the session that holds the migration lock, as a network failure would. The
// migration it protects goes on.
func (s *v46Installation) loseMigrationLock(t *testing.T) {
	t.Helper()
	require.Equal(t, 1, s.migrationLockCount(t, true))
	execSQL(t, s.db, `SELECT pg_terminate_backend(pid) FROM pg_locks WHERE locktype = 'advisory' AND granted AND objsubid = 1
		AND database = (SELECT oid FROM pg_database WHERE datname = current_database())
		AND classid = ($1::bigint >> 32)::oid AND objid = ($1::bigint & 4294967295)::oid`, intdb.MigrationLockKey)
	require.Eventually(t, func() bool { return s.migrationLockCount(t, true) == 0 }, barrierTimeout, 10*time.Millisecond)
}

// A server loses the migration lock past the point of no return, another one goes on, and the first
// one fails: it takes nothing back.
//
// Requirements: SEND-050.
func TestServerThatLostTheMigrationLockKeepsTheUpgradeOfAnother(t *testing.T) {
	stopped := errors.New("the server is stopped")
	for name, tt := range map[string]struct{ finished, goesOn bool }{
		"the other one finished":                                             {finished: true},
		"the other one stopped after a workspace":                            {},
		"the other one stopped after a workspace, and this one converts all": {goesOn: true},
	} {
		t.Run(name, func(t *testing.T) {
			finished := tt.finished
			system := newV46Installation(t)
			_, first := system.workspace(t)
			_, last := system.workspace(t)
			calls := 0
			other := &steppedMigration{V47Migration: &migrations.V47Migration{}, converted: func() error {
				if calls++; calls == 1 || finished {
					return nil
				}
				return stopped
			}}
			overtaken := false
			err := runRelease(context.Background(), system.cfg, system.db, 47, &steppedMigration{V47Migration: &migrations.V47Migration{}, closed: func() error {
				system.loseMigrationLock(t)
				err := runRelease(context.Background(), system.cfg, system.db, 47, other)
				assert.Equal(t, finished, err == nil, "%v", err)
				overtaken = true
				if tt.goesOn {
					return nil
				}
				return stopped
			}})
			require.True(t, overtaken)
			assert.Equal(t, !tt.goesOn, errors.Is(err, stopped), "%v", err)
			assert.ErrorContains(t, err, "another server took the upgrade on")
			assert.Equal(t, "47", system.version(t))
			assert.False(t, hasEmailQueue(t, first))
			assert.Equal(t, !finished && !tt.goesOn, hasEmailQueue(t, last))
			assert.Equal(t, !finished, system.unfinished(t), "only the start that took the upgrade on last ends it")
			require.Error(t, runRelease(context.Background(), system.cfg, system.db, 46), "the previous version cannot start")
			require.NoError(t, system.upgrade(context.Background()))
			assert.False(t, hasEmailQueue(t, last))
			assert.False(t, system.unfinished(t))
		})
	}
}

// Requirements: SEND-050.
func TestPreviousVersionCannotStartAfterAConvertedWorkspace(t *testing.T) {
	system := newV46Installation(t)
	_, first := system.workspace(t)
	system.workspace(t)
	calls := 0
	stopped := errors.New("the server is stopped")
	require.ErrorIs(t, runRelease(context.Background(), system.cfg, system.db, 47, &steppedMigration{V47Migration: &migrations.V47Migration{}, converted: func() error {
		if calls++; calls == 1 {
			return nil
		}
		return stopped
	}}), stopped)
	require.True(t, system.unfinished(t))
	previous := func() error { return runRelease(context.Background(), system.cfg, system.db, 46) }
	require.Error(t, previous(), "part of the way through")
	require.NoError(t, system.upgrade(context.Background()))
	require.Error(t, previous(), "once it is finished")
	assert.Equal(t, "47", system.version(t))
	assert.False(t, hasEmailQueue(t, first))
}

// A server of the previous version, still running, goes on sending the emails of the API. It keeps
// their history in a workspace that is converted, without a timeline nor a webhook.
//
// Requirements: SEND-143.
func TestTransactionalEmailOfThePreviousVersionKeepsItsHistoryAfterTheUpgrade(t *testing.T) {
	system := newV46Installation(t)
	_, db := system.workspace(t)
	execSQL(t, db, `INSERT INTO contacts (id, email) VALUES (gen_random_uuid(), 'ada@example.test')`)
	execSQL(t, db, `INSERT INTO webhook_subscriptions (id, name, url, secret, settings, enabled) VALUES ('hook', 'Hook', 'https://hook.example.test', 'secret', '{"event_types": ["email.sent"]}', true)`)
	send := func(id string) {
		// The columns the previous version writes, and what a provider reports to it afterwards.
		execSQL(t, db, `INSERT INTO message_history (id, external_id, contact_email, transactional_notification_id, template_id, template_version, channel, message_data, sent_at, created_at, updated_at, smtp_message_id, opens_tracked, clicks_tracked, contact_id)
			SELECT $1::text, 'key-' || $1::text, email, 'receipt', 'letter', 1, 'email', '{}', now(), now(), now(), NULL, true, true, id FROM contacts`, id)
		execSQL(t, db, `UPDATE message_history SET delivered_at = now(), updated_at = now() WHERE id = $1`, id)
	}
	told := func() [2]int {
		return [2]int{queryInt(t, db, `SELECT count(*) FROM contact_timeline WHERE entity_type = 'message_history'`), queryInt(t, db, `SELECT count(*) FROM webhook_deliveries`)}
	}
	send("before")
	before := told()
	require.Positive(t, before[0])
	require.Positive(t, before[1])

	require.NoError(t, system.upgrade(context.Background()))
	send("after")
	assert.Equal(t, before, told())
	assert.Equal(t, []string{"after", "before"}, queryStrings(t, db, `SELECT id FROM message_history WHERE delivered_at IS NOT NULL ORDER BY id`))
}

// A server of the previous version leaves a broadcast in any state behind the point of no return.
// Each one gets a status that the engine knows, and none that may have sent leaves again.
//
// Requirements: SEND-052, SEND-108, SEND-109.
func TestEveryStateOfABroadcastIsConverted(t *testing.T) {
	system := newV46Installation(t)
	_, db := system.workspace(t)
	const failed, completed, due = "failed", "completed", "scheduled, due"
	// By status: with no email, with emails, completed with no email, completed with emails.
	states := map[string][4]string{
		"draft":           {"draft", "draft", "draft", "draft"},
		"scheduled":       {"scheduled", failed, "scheduled", failed},
		"paused":          {"paused", failed, completed, completed},
		"processing":      {due, failed, due, failed},
		"sending":         {due, failed, due, failed},
		"testing":         {failed, failed, failed, failed},
		"test_completed":  {failed, failed, failed, failed},
		"winner_selected": {failed, failed, failed, failed},
		"processed":       {completed, completed, completed, completed},
		"sent":            {completed, completed, completed, completed},
		"cancelled":       {"cancelled", "cancelled", "cancelled", "cancelled"},
		"failed":          {failed, failed, failed, failed},
		"":                {failed, failed, failed, failed},
		"unheard_of":      {failed, failed, failed, failed},
	}
	require.NoError(t, runRelease(context.Background(), system.cfg, system.db, 47, &steppedMigration{V47Migration: &migrations.V47Migration{}, closed: func() error {
		for status := range states {
			for i := range 4 {
				insertV46Broadcast(t, db, fmt.Sprintf("%s-%d", status, i), status, v46ScheduleAt(time.Now().Add(48*time.Hour)))
				execSQL(t, db, `UPDATE broadcasts SET enqueued_count = $2, completed_at = CASE WHEN $3 THEN now() END WHERE id = $1`, fmt.Sprintf("%s-%d", status, i), 5*(i%2), i >= 2)
			}
		}
		return nil
	}}))
	for status, want := range states {
		for i := range 4 {
			id := fmt.Sprintf("%s-%d", status, i)
			assert.Equal(t, want[i], queryStrings(t, db, `SELECT status || CASE WHEN next_due_at <= now() THEN ', due' ELSE '' END FROM broadcasts WHERE id = $1`, id)[0], id)
		}
	}
	assert.Equal(t, 0, queryInt(t, db, `SELECT count(*) FROM broadcasts WHERE (next_due_at IS NOT NULL) <> (status = 'scheduled')`), "only a scheduled broadcast wakes the engine")
	assert.Equal(t, 0, queryInt(t, db, `SELECT count(*) FROM broadcasts WHERE status IN ('completed', 'failed', 'cancelled') AND completed_at IS NULL AND failed_at IS NULL`), "one that is over has an end")
}
