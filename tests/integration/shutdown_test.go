//go:build integration

package integration

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/repository"
	"github.com/Notifuse/notifuse/internal/service/sending"
	"github.com/Notifuse/notifuse/tests/testutil"
)

// The page view that arrives while a flush is stuck is written too, before the databases close.
//
// Requirements: SEND-106.
func TestShutdownDuringAFlushKeepsTheLastPageViews(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()
	suite, workspace := setupAnalyticsOwner(t, appFactory, func(w *domain.Workspace) {
		w.Settings.WebAnalytics = &domain.WebAnalyticsSettings{Enabled: true, Filters: domain.DefaultWebFilters()}
	})
	defer func() { suite.Cleanup() }()
	app := suite.ServerManager.GetApp()
	db, err := suite.DBManager.GetWorkspaceDB(workspace.ID)
	require.NoError(t, err)
	now := time.Now().UTC()
	view := func(suffix byte) {
		t.Helper()
		body := fmt.Sprintf(`{"workspace_id": %q, "session_id": %q, "tab_id": 1, "seq": 1,
			"actions": [{"type": "pageview", "path": "/", "page_number": 1, "duration": 1000, "scroll": 50, "entered_at": %d, "exited_at": %d}],
			"attributes": {"landing_page": "https://shop.example.com/", "user_agent": "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 Chrome/126.0.0.0 Safari/537.36"},
			"created_at": %d, "updated_at": %d, "sent_at": %d, "sdk_version": "1.0.0"}`,
			workspace.ID, waUUIDv7At(now.Add(-2*time.Minute), suffix), now.Add(-time.Minute).UnixMilli(), now.UnixMilli(), now.Add(-2*time.Minute).UnixMilli(), now.UnixMilli(), now.UnixMilli())
		decoded := waCloseAndDecode(t, waPostBeat(t, suite.ServerManager.GetURL(), []byte(body), nil))
		require.Equal(t, true, decoded["success"], "%v", decoded)
	}

	view(0x91)
	tx, err := db.Begin()
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	_, err = tx.Exec(`LOCK TABLE web_sessions IN ACCESS EXCLUSIVE MODE`)
	require.NoError(t, err)
	flushed := inBackground(t, "the flush", func() { app.GetWebAnalyticsBuffer().FlushAll(context.Background()) })
	require.Eventually(t, func() bool {
		return queryInt(t, db, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`) > 0
	}, raceTimeout, 20*time.Millisecond, "the flush waits for the table")
	view(0x92)

	over := make(chan struct{})
	stopped := inBackground(t, "the shutdown", func() {
		defer close(over)
		ctx, cancel := context.WithTimeout(context.Background(), raceTimeout)
		defer cancel()
		assert.NoError(t, app.Shutdown(ctx))
	})
	select {
	case <-over:
		t.Fatal("the shutdown did not wait for the flush")
	case <-time.After(200 * time.Millisecond):
	}
	require.NoError(t, tx.Commit())
	flushed()
	stopped()
	assert.Equal(t, 2, queryInt(t, db, `SELECT count(*) FROM web_sessions`))
}

// A stop during the copy of an audience undoes it at once. The next server copies it again, and everybody
// gets the broadcast once.
//
// Requirements: SEND-049.
func TestShutdownDuringAnAudienceCopyStartsItAgain(t *testing.T) {
	b := newBroadcastBench(t)
	b.addSubscribers("news", 5)
	id := b.addBroadcast(testBroadcast{})
	copied := newBarrier(t, "the copy of the audience")
	hookBroadcasts(t, repository.SendingHooks{AfterAudienceCopy: copied.hook})
	worker := b.start(sending.WorkerConfig{})
	require.NoError(t, b.index.WorkAdded(context.Background(), b.id, domain.SendRoleMarketing))
	copied.wait()
	start := time.Now()
	stopped := inBackground(t, "the stop", worker.Stop)
	time.Sleep(50 * time.Millisecond) // Stop cancels first, then waits
	copied.open()
	stopped()
	assert.Less(t, time.Since(start), 5*time.Second)
	assert.Zero(t, b.copies(id))
	assert.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM message_history`))
	assert.Empty(t, b.marketing.received())

	mustExec(t, b.db, `UPDATE broadcasts SET execution_lease_until = clock_timestamp() - INTERVAL '1 second' WHERE execution_token IS NOT NULL`)
	b.finishBroadcast(id)
	assert.Equal(t, []string{"sent 5"}, b.statuses())
	assert.Len(t, b.marketing.received(), 5)
	b.requireConsistent()
}

// The relay takes an email while the server stops, and the database is slow to record it: the
// shutdown waits for both, and nobody sends the email again.
//
// Requirements: SEND-049, SEND-106.
func TestShutdownDuringASendKeepsItsOutcome(t *testing.T) {
	a := newSendingApplication(t, testutil.NewIntegrationTestSuite(t, appFactory))
	leaving := newBarrier(t, "the email is with the relay")
	a.relay.onMessage(func(relayMessage) string { leaving.hold(); return "250 2.0.0 taken" })
	a.startWorkers()
	status, _ := a.send("ada@example.test")
	require.Equal(t, http.StatusOK, status)
	leaving.wait()

	tx, err := a.db.Begin()
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	_, err = tx.Exec(`LOCK TABLE message_history IN SHARE MODE`)
	require.NoError(t, err)
	over := make(chan struct{})
	stopped := inBackground(t, "the shutdown", func() {
		defer close(over)
		ctx, cancel := context.WithTimeout(context.Background(), raceTimeout)
		defer cancel()
		assert.NoError(t, a.ServerManager.GetApp().Shutdown(ctx))
	})
	waits := func(what string) {
		t.Helper()
		select {
		case <-over:
			t.Fatal("the shutdown did not wait for " + what)
		case <-time.After(200 * time.Millisecond):
		}
	}
	waits("the answer of the relay")
	leaving.open()
	require.Eventually(t, func() bool {
		return queryInt(t, a.db, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`) > 0
	}, raceTimeout, 20*time.Millisecond, "the outcome waits for the table")
	waits("the outcome")
	require.NoError(t, tx.Commit())
	stopped()
	assert.Len(t, a.relay.received(), 1)
	assert.Zero(t, queryInt(t, a.db, `SELECT count(*) FROM send_requests`))
	assert.Equal(t, 1, queryInt(t, a.db, `SELECT count(*) FROM message_history WHERE contact_email = 'ada@example.test' AND sent_at IS NOT NULL AND failed_at IS NULL`))
}
