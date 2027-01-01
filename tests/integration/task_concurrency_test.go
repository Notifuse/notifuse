//go:build integration
// +build integration

package integration

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Notifuse/notifuse/tests/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// What keeps a task from running twice, and from ending with the request that started it, on the real server.
// The task builds a segment, and a gate stops it inside the write of its first member.

// taskExecutePath is the one endpoint these helpers have to sign.
const taskExecutePath = "/api/tasks.execute"

// postJSON issues a request without testify assertions, so it is safe to call
// from a goroutine (require.FailNow outside the test goroutine is undefined).
// A dispatch to taskExecutePath carries the signature that endpoint is
// authenticated by, since it has no session to authenticate against.
func postJSON(ctx context.Context, url, body string) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if strings.HasSuffix(url, taskExecutePath) {
		for name, value := range testutil.TaskExecuteHeaders(taskExecutePath, []byte(body), testutil.TestSecretKey) {
			req.Header.Set(name, value)
		}
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode, nil
}

// stoppedBuild is a segment whose build stops at the gate, on a server that runs no task by itself.
type stoppedBuild struct {
	t           *testing.T
	suite       *testutil.IntegrationTestSuite
	db          *sql.DB
	workspaceID string
	segmentID   string
	taskID      string
	contacts    int
	gate        *rowGate
}

func newStoppedBuild(t *testing.T) *stoppedBuild {
	t.Helper()
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	t.Cleanup(testutil.CleanupTestEnvironment)
	suite := testutil.NewIntegrationTestSuite(t, appFactory)
	t.Cleanup(func() { suite.Cleanup() })
	ctx := context.Background()

	workspace, err := suite.DataFactory.CreateWorkspace()
	require.NoError(t, err)
	db, err := suite.DataFactory.GetWorkspaceDB(workspace.ID)
	require.NoError(t, err)
	b := &stoppedBuild{t: t, suite: suite, db: db, workspaceID: workspace.ID, contacts: 3}
	for i := 0; i < b.contacts; i++ {
		_, err := suite.DataFactory.CreateContact(workspace.ID)
		require.NoError(t, err)
	}
	segment, err := suite.DataFactory.CreateSegment(workspace.ID)
	require.NoError(t, err)
	b.segmentID = segment.ID
	b.taskID = createBuildTask(t, ctx, suite.ServerManager.GetApp().GetTaskRepository(), workspace.ID, segment.ID, segment.Version)
	b.gate = holdRows(t, ctx, db, "contact_segments", "INSERT", textIs("NEW.segment_id", segment.ID))
	return b
}

func (b *stoppedBuild) dispatch(ctx context.Context) (int, error) {
	return postJSON(ctx, b.suite.ServerManager.GetURL()+taskExecutePath, fmt.Sprintf(`{"workspace_id":%q,"id":%q}`, b.workspaceID, b.taskID))
}

// cron calls the cron endpoint, and reports whether a run was already in progress.
func (b *stoppedBuild) cron() (status int, alreadyRunning bool) {
	b.t.Helper()
	resp, err := http.Get(b.suite.ServerManager.GetURL() + "/api/cron?max_tasks=10")
	require.NoError(b.t, err)
	defer resp.Body.Close()
	var body struct {
		AlreadyRunning bool `json:"already_running"`
	}
	require.NoError(b.t, json.NewDecoder(resp.Body).Decode(&body))
	return resp.StatusCode, body.AlreadyRunning
}

func (b *stoppedBuild) task() string {
	return queryString(b.t, b.suite.DBManager.GetDB(),
		`SELECT status || ' ' || retry_count || ' ' || COALESCE(error_message, '') FROM tasks WHERE id = $1`, b.taskID)
}

// requireFinished waits for the end of the run, which leaves neither a retry nor an error.
func (b *stoppedBuild) requireFinished() {
	b.t.Helper()
	require.Eventually(b.t, func() bool { return b.task() == "completed 0 " }, 30*time.Second, 50*time.Millisecond, "the task should finish")
	assert.Equal(b.t, b.contacts, queryInt(b.t, b.db, `SELECT count(*) FROM contact_segments WHERE segment_id = $1`, b.segmentID))
}

func TestSecondDispatchDuringATaskIsRefused(t *testing.T) {
	b := newStoppedBuild(t)
	first := make(chan int, 1)
	running := inBackground(t, "the first dispatch", func() {
		status, err := b.dispatch(context.Background())
		assert.NoError(t, err)
		first <- status
	})
	b.gate.waitHeld("the task should stop at its first member")

	status, err := b.dispatch(context.Background())
	require.NoError(t, err)
	assert.Equal(t, http.StatusConflict, status, "the task is taken")
	assert.Equal(t, 1, b.gate.held(), "nothing else writes the segment")

	b.gate.release()
	running()
	assert.Equal(t, http.StatusOK, <-first)
	b.requireFinished()
}

func TestCallerHangingUpDuringATaskKeepsItRunning(t *testing.T) {
	b := newStoppedBuild(t)
	ctx, hangUp := context.WithCancel(context.Background())
	defer hangUp()
	gone := make(chan error, 1)
	go func() {
		_, err := b.dispatch(ctx)
		gone <- err
	}()
	b.gate.waitHeld("the task should stop at its first member")
	hangUp()
	require.ErrorIs(t, <-gone, context.Canceled)

	// A run bound to the request would be cancelled within this time.
	assert.Never(t, func() bool { return b.gate.held() != 1 }, 500*time.Millisecond, 50*time.Millisecond, "the statement goes on")
	b.gate.release()
	b.requireFinished()
}

// The endpoint is public: this guard is all that stands between it and any number of runs.
func TestSecondCronDuringARunStartsNothing(t *testing.T) {
	b := newStoppedBuild(t)
	status, already := b.cron()
	assert.Equal(t, http.StatusAccepted, status, "cron answers while its tasks run")
	assert.False(t, already)
	b.gate.waitHeld("the task should stop at its first member")

	status, already = b.cron()
	assert.Equal(t, http.StatusAccepted, status)
	assert.True(t, already)
	assert.Equal(t, 1, b.gate.held())

	b.gate.release()
	b.requireFinished()
}

// A server died in the middle of a task, long ago: the task still says that it runs.
func TestTaskLeftRunningByALostServerIsTakenAgain(t *testing.T) {
	b := newStoppedBuild(t)
	b.gate.release()
	mustExec(t, b.suite.DBManager.GetDB(), `UPDATE tasks SET status = 'running', next_run_after = NULL, timeout_after = now() - INTERVAL '20 days' WHERE id = $1`, b.taskID)
	b.cron()
	b.requireFinished()
}
