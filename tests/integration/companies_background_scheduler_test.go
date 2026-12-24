//go:build integration
// +build integration

package integration

import (
	"context"
	"database/sql"
	"encoding/json"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/app"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/repository"
	"github.com/Notifuse/notifuse/pkg/logger"
	"github.com/Notifuse/notifuse/tests/testutil"
)

// ---------------------------------------------------------------------------------------
// A logger that keeps every entry with the time it was written, so that a test can split
// what the server logged into the passes of a task.

type timedLogEntry struct {
	at         time.Time
	level, msg string
	fields     map[string]interface{}
}

type timedLogger struct {
	mu      *sync.Mutex
	entries *[]timedLogEntry
	fields  map[string]interface{}
}

func newTimedLogger() timedLogger {
	return timedLogger{mu: &sync.Mutex{}, entries: &[]timedLogEntry{}}
}

func (l timedLogger) log(level, msg string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	*l.entries = append(*l.entries, timedLogEntry{at: time.Now(), level: level, msg: msg, fields: l.fields})
}
func (l timedLogger) Debug(msg string) { l.log("debug", msg) }
func (l timedLogger) Info(msg string)  { l.log("info", msg) }
func (l timedLogger) Warn(msg string)  { l.log("warn", msg) }
func (l timedLogger) Error(msg string) { l.log("error", msg) }
func (l timedLogger) Fatal(msg string) { l.log("fatal", msg) }
func (l timedLogger) WithField(key string, value interface{}) logger.Logger {
	return l.WithFields(map[string]interface{}{key: value})
}
func (l timedLogger) WithFields(fields map[string]interface{}) logger.Logger {
	merged := map[string]interface{}{}
	for k, v := range l.fields {
		merged[k] = v
	}
	for k, v := range fields {
		merged[k] = v
	}
	return timedLogger{mu: l.mu, entries: l.entries, fields: merged}
}

var _ logger.Logger = timedLogger{}

// matching returns the entries for which keep is true, in the order they were written.
func (l timedLogger) matching(keep func(timedLogEntry) bool) []timedLogEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []timedLogEntry
	for _, e := range *l.entries {
		if keep(e) {
			out = append(out, e)
		}
	}
	return out
}

// passStarts returns when each pass of the segment queue task of the workspace started: the
// task processor logs it with the task's id, the queue processor's batches log the same
// message with a count instead.
func (l timedLogger) passStarts(workspaceID string) []time.Time {
	var out []time.Time
	for _, e := range l.matching(func(e timedLogEntry) bool {
		_, isTask := e.fields["task_id"]
		return isTask && e.msg == "Processing contact segment queue" && e.fields["workspace_id"] == workspaceID
	}) {
		out = append(out, e.at)
	}
	return out
}

// queueBatches returns when the queue processor of the workspace claimed a non-empty batch.
func (l timedLogger) queueBatches(workspaceID string) []time.Time {
	var out []time.Time
	for _, e := range l.matching(func(e timedLogEntry) bool {
		_, isBatch := e.fields["count"]
		return isBatch && e.msg == "Processing contact segment queue" && e.fields["workspace_id"] == workspaceID
	}) {
		out = append(out, e.at)
	}
	return out
}

// abandons returns when the background worker logged an abandoned attempt on the company.
func (l timedLogger) abandons(companyID string) []timedLogEntry {
	return l.matching(func(e timedLogEntry) bool {
		return e.fields["company_id"] == companyID && e.fields["outcome"] == string(domain.CompanyBackgroundAbandoned)
	})
}

// countIn counts the times in [from, to).
func countIn(times []time.Time, from, to time.Time) int {
	n := 0
	for _, at := range times {
		if !at.Before(from) && at.Before(to) {
			n++
		}
	}
	return n
}

// ---------------------------------------------------------------------------------------
// The two ways production runs tasks.

type schedulerMode struct {
	name string
	cron bool
	new  func(t *testing.T, log logger.Logger) *testutil.IntegrationTestSuite
}

func schedulerModes() []schedulerMode {
	factory := func(log logger.Logger) func(cfg *config.Config) testutil.AppInterface {
		return func(cfg *config.Config) testutil.AppInterface { return app.NewApp(cfg, app.WithLogger(log)) }
	}
	return []schedulerMode{
		{"in-process scheduler", false, func(t *testing.T, log logger.Logger) *testutil.IntegrationTestSuite {
			return testutil.NewIntegrationTestSuiteWithDirectScheduler(t, factory(log))
		}},
		{"external cron", true, func(t *testing.T, log logger.Logger) *testutil.IntegrationTestSuite {
			return testutil.NewIntegrationTestSuite(t, factory(log))
		}},
	}
}

// createSegmentQueueTask inserts the workspace's segment queue task with a short runtime and
// a run far in the future, so that no pass runs before the test sets its state; startTask
// then makes it due.
func createSegmentQueueTask(t *testing.T, systemDB *sql.DB, workspaceID string, maxRuntimeSeconds int) string {
	t.Helper()
	state, err := json.Marshal(&domain.TaskState{Message: domain.PermanentTaskMessage(domain.TaskTypeProcessContactSegmentQueue)})
	require.NoError(t, err)
	id := uuid.NewString()
	_, err = systemDB.Exec(`INSERT INTO tasks (
			id, workspace_id, type, status, progress, state,
			created_at, updated_at, next_run_after,
			max_runtime, max_retries, retry_count, retry_interval
		) VALUES ($1, $2, $3, 'pending', 0, $4, NOW(), NOW(), NOW() + INTERVAL '1 day', $5, $6, 0, $7)`,
		id, workspaceID, domain.TaskTypeProcessContactSegmentQueue, state,
		maxRuntimeSeconds, domain.PermanentTaskMaxRetries, domain.PermanentTaskRetryInterval)
	require.NoError(t, err)
	return id
}

func startTask(t *testing.T, systemDB *sql.DB, taskID string) {
	t.Helper()
	_, err := systemDB.Exec(`UPDATE tasks SET next_run_after = NOW() WHERE id = $1`, taskID)
	require.NoError(t, err)
}

// recordDeletionBatches makes every statement that removes links record, per company, how
// many it removed and when, in deletion_batches_seen.
func recordDeletionBatches(t *testing.T, db *sql.DB) {
	t.Helper()
	for _, stmt := range []string{
		`CREATE TABLE deletion_batches_seen (company_id TEXT NOT NULL, links INT NOT NULL, at TIMESTAMPTZ NOT NULL)`,
		`CREATE FUNCTION record_deletion_batch() RETURNS trigger AS $$
			BEGIN
				INSERT INTO deletion_batches_seen (company_id, links, at)
				SELECT company_id, count(*), clock_timestamp() FROM removed_links GROUP BY company_id;
				RETURN NULL;
			END; $$ LANGUAGE plpgsql`,
		`CREATE TRIGGER record_deletion_batch AFTER DELETE ON contact_companies
			REFERENCING OLD TABLE AS removed_links FOR EACH STATEMENT EXECUTE FUNCTION record_deletion_batch()`,
	} {
		_, err := db.Exec(stmt)
		require.NoError(t, err)
	}
}

// deletionBatchTimes returns when each batch that removed links of the company committed its
// statement, in order.
func deletionBatchTimes(t *testing.T, db *sql.DB, companyID string) []time.Time {
	t.Helper()
	rows, err := db.Query(`SELECT at FROM deletion_batches_seen WHERE company_id = $1 ORDER BY at`, companyID)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	var out []time.Time
	for rows.Next() {
		var at time.Time
		require.NoError(t, rows.Scan(&at))
		out = append(out, at)
	}
	require.NoError(t, rows.Err())
	return out
}

// TestBackgroundWorkSharesPassBudget runs the segment queue task the way production does,
// through the scheduler, in both modes, on a loaded queue. A, the oldest deletion, has a
// contact held past an attempt's deadline; B has more batches than one pass can take. A is
// abandoned once per pass and never twice, B advances in every pass and finishes, the queue
// advances in every pass, the loop keeps its pause between attempts, and once the contact is
// released A finishes.
func TestBackgroundWorkSharesPassBudget(t *testing.T) {
	const (
		// A pass runs until 6 s before its end: 4 s of work, of which A's abandon takes
		// the attempt's deadline (2 s by default).
		maxRuntimeSeconds = 10
		// More batches than the attempts of a pass (K = 20, A's abandon included).
		bBatches     = 25
		queueLoad    = 60000
		heldPasses   = 2 // full passes with A alone held, after B finished
		pauseBetween = 100 * time.Millisecond
	)
	for _, mode := range schedulerModes() {
		t.Run(mode.name, func(t *testing.T) {
			testutil.SkipIfShort(t)
			testutil.SetupTestEnvironment()
			t.Cleanup(testutil.CleanupTestEnvironment)
			log := newTimedLogger()
			suite := mode.new(t, log)
			t.Cleanup(func() { suite.Cleanup() })
			systemDB := suite.DBManager.GetDB()
			wsRepo := suite.ServerManager.GetApp().GetWorkspaceRepository()
			ws, err := suite.DataFactory.CreateWorkspace()
			require.NoError(t, err)
			db, err := suite.DataFactory.GetWorkspaceDB(ws.ID)
			require.NoError(t, err)
			f := companyBackgroundFixture{companyRepoFixture: companyRepoFixture{repo: repository.NewCompanyRepository(wsRepo), ws: ws.ID, db: db}}

			a := f.company(t, &domain.Company{Name: "A"})
			b := f.company(t, &domain.Company{Name: "B"})
			f.linkMany(t, a, 3, "a")
			f.linkMany(t, b, bBatches*domain.CompanyDeleteBatchSize, "b")
			for i, id := range []string{a, b} {
				f.markDeleting(t, id)
				_, err := db.Exec(`UPDATE companies SET deleting_at = $2 WHERE id = $1`, id, time.Date(2026, 12, 1, i, 0, 0, 0, time.UTC))
				require.NoError(t, err)
			}
			exists := func(id string) bool { return f.count(t, `SELECT count(*) FROM companies WHERE id = $1`, id) == 1 }
			linksOf := func(id string) int {
				return f.count(t, `SELECT count(*) FROM contact_companies WHERE company_id = $1`, id)
			}

			// The normal queue, claimable at once, more than the test's passes can take.
			_, err = db.Exec(`INSERT INTO contact_segment_queue (contact_id, queued_at)
				SELECT gen_random_uuid(), NOW() - INTERVAL '1 hour' FROM generate_series(1, $1)`, queueLoad)
			require.NoError(t, err)
			oldQueue := func() int {
				return f.count(t, `SELECT count(*) FROM contact_segment_queue WHERE queued_at < NOW() - INTERVAL '30 minutes'`)
			}
			recordDeletionBatches(t, db)

			var held string
			require.NoError(t, db.QueryRow(`SELECT contact_id::text FROM contact_companies WHERE company_id = $1 ORDER BY contact_id LIMIT 1`, a).Scan(&held))
			holder, err := db.Begin()
			require.NoError(t, err)
			t.Cleanup(func() { _ = holder.Rollback() })
			var holderPID int
			require.NoError(t, holder.QueryRow(`SELECT pg_backend_pid()`).Scan(&holderPID))
			_, err = holder.Exec(`SELECT id FROM contacts WHERE id = $1::uuid FOR UPDATE`, held)
			require.NoError(t, err)

			taskID := createSegmentQueueTask(t, systemDB, ws.ID, maxRuntimeSeconds)
			startTask(t, systemDB, taskID)

			// Drive the task: in external cron mode the test is the cron.
			stop := make(chan struct{})
			cronDone := make(chan struct{})
			go func() {
				defer close(cronDone)
				for {
					select {
					case <-stop:
						return
					case <-time.After(300 * time.Millisecond):
					}
					if mode.cron {
						if resp, err := suite.APIClient.ExecutePendingTasks(10); err == nil {
							_ = resp.Body.Close()
						}
					}
				}
			}()
			halt := func() {
				select {
				case <-stop:
				default:
					close(stop)
				}
				<-cronDone
			}
			t.Cleanup(halt)

			// The waits of A's attempts are on the held contact, and only there.
			waitedOnHolder := false
			deadline := time.Now().Add(180 * time.Second)
			var bGone time.Time
			for {
				require.True(t, time.Now().Before(deadline), "B did not finish, or the passes after it did not run; B's links left: %d", linksOf(b))
				if !waitedOnHolder {
					var pid int
					if db.QueryRow(`SELECT pid FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock' AND $1 = ANY(pg_blocking_pids(pid)) LIMIT 1`, holderPID).Scan(&pid) == nil {
						waitedOnHolder = true
					}
				}
				if bGone.IsZero() && !exists(b) {
					bGone = time.Now()
				}
				if !bGone.IsZero() && len(log.passStarts(ws.ID)) > 0 && countIn(log.passStarts(ws.ID), bGone, time.Now().Add(time.Hour)) > heldPasses {
					break
				}
				time.Sleep(50 * time.Millisecond)
			}
			assert.True(t, waitedOnHolder, "an attempt on A waited on the held contact")
			require.True(t, exists(a), "A is held")
			assert.Equal(t, 3, linksOf(a), "A's abandoned attempts removed nothing")
			oldQueueAtRelease := oldQueue()

			released := time.Now()
			require.NoError(t, holder.Rollback())
			for exists(a) {
				require.True(t, time.Now().Before(deadline.Add(60*time.Second)), "A did not finish once released; links left: %d", linksOf(a))
				time.Sleep(50 * time.Millisecond)
			}
			aGone := time.Now()
			halt()

			starts := log.passStarts(ws.ID)
			queueBatches := log.queueBatches(ws.ID)
			abandons := log.abandons(a)
			bBatchTimes := deletionBatchTimes(t, db, b)
			t.Logf("passes: %d, A abandons: %d, B batches: %d, queue batches: %d, claimable queue left at release: %d",
				len(starts), len(abandons), len(bBatchTimes), len(queueBatches), oldQueueAtRelease)

			// The complete passes that ran with A held.
			type pass struct{ from, to time.Time }
			var heldWindow []pass
			for i := 0; i+1 < len(starts); i++ {
				if starts[i+1].Before(released) {
					heldWindow = append(heldWindow, pass{starts[i], starts[i+1]})
				}
			}
			require.GreaterOrEqual(t, len(heldWindow), heldPasses+2, "B took more than one pass, then the passes after it ran with A held")

			abandonTimes := make([]time.Time, 0, len(abandons))
			for _, e := range abandons {
				abandonTimes = append(abandonTimes, e.at)
				assert.Equal(t, "deadline", e.fields["cause"], "A is abandoned at its deadline")
			}
			bPasses := 0
			for i, p := range heldWindow {
				// Never: A tried twice in a pass. And A is tried in each one: the first
				// attempt of a pass goes round the deletions back to it.
				assert.Equal(t, 1, countIn(abandonTimes, p.from, p.to), "pass %d: A abandoned exactly once", i+1)
				// The queue advances in every pass.
				assert.Positive(t, countIn(queueBatches, p.from, p.to), "pass %d: the queue advanced", i+1)
				// B advances in every pass that started before it finished.
				if p.from.Before(bGone) {
					n := countIn(bBatchTimes, p.from, p.to)
					assert.Positive(t, n, "pass %d: B advanced", i+1)
					if n > 0 {
						bPasses++
					}
				}
			}
			assert.GreaterOrEqual(t, bPasses, 2, "B's deletion spans passes")
			assert.Len(t, bBatchTimes, bBatches, "B's links went in batches of %d", domain.CompanyDeleteBatchSize)
			assert.True(t, bGone.Before(released), "B finished while A was held")
			assert.Less(t, oldQueueAtRelease, queueLoad, "the queue advanced")

			// The pause between two attempts: consecutive batches of B are at least 100 ms apart.
			gaps := make([]time.Duration, 0, len(bBatchTimes))
			for i := 1; i < len(bBatchTimes); i++ {
				gaps = append(gaps, bBatchTimes[i].Sub(bBatchTimes[i-1]))
			}
			sort.Slice(gaps, func(i, j int) bool { return gaps[i] < gaps[j] })
			if assert.NotEmpty(t, gaps) {
				assert.GreaterOrEqual(t, gaps[0], pauseBetween, "the loop keeps its pause between two attempts")
			}

			// Finishes: A's links went in one batch once released, and no link or company is
			// left. (The queueing of the removed links' contacts is checked by the deletion
			// tests that run an attempt directly.)
			assert.Zero(t, f.count(t, `SELECT count(*) FROM contact_companies`))
			assert.Zero(t, f.count(t, `SELECT count(*) FROM companies`))
			assert.Len(t, deletionBatchTimes(t, db, a), 1, "A's links went in one batch, after the release")
			assert.True(t, deletionBatchTimes(t, db, a)[0].After(released), "A's batch ran after the release")
			assert.True(t, aGone.After(released))
			assert.Zero(t, countIn(abandonTimes, released.Add(100*time.Millisecond), aGone.Add(time.Hour)), "no abandon of A once released")
		})
	}
}

// recordFanOutBatches makes every fan-out batch record, per company, when it committed its
// statement, in fanout_batches_seen: a batch always moves the company's swept revision or its
// cursor, and nothing else writes them.
func recordFanOutBatches(t *testing.T, db *sql.DB) {
	t.Helper()
	for _, stmt := range []string{
		`CREATE TABLE fanout_batches_seen (company_id TEXT NOT NULL, at TIMESTAMPTZ NOT NULL)`,
		`CREATE FUNCTION record_fanout_batch() RETURNS trigger AS $$
			BEGIN
				INSERT INTO fanout_batches_seen (company_id, at) VALUES (NEW.id, clock_timestamp());
				RETURN NULL;
			END; $$ LANGUAGE plpgsql`,
		`CREATE TRIGGER record_fanout_batch AFTER UPDATE ON companies FOR EACH ROW
			WHEN (OLD.segment_swept_revision IS DISTINCT FROM NEW.segment_swept_revision
				OR OLD.segment_refresh_cursor IS DISTINCT FROM NEW.segment_refresh_cursor)
			EXECUTE FUNCTION record_fanout_batch()`,
	} {
		_, err := db.Exec(stmt)
		require.NoError(t, err)
	}
}

func fanOutBatchTimes(t *testing.T, db *sql.DB, companyID string) []time.Time {
	t.Helper()
	rows, err := db.Query(`SELECT at FROM fanout_batches_seen WHERE company_id = $1 ORDER BY at`, companyID)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	var out []time.Time
	for rows.Next() {
		var at time.Time
		require.NoError(t, rows.Scan(&at))
		out = append(out, at)
	}
	require.NoError(t, rows.Err())
	return out
}

// TestBackgroundCategoriesAlternateAcrossWorkspaces runs the segment queue tasks of two
// workspaces through the scheduler, in both modes, with the same processor. In the first, the
// queue is loaded and claimable, a deletion always has batches left, and two companies with
// many contacts have a fan-out under way. One of them is changed every 5 s: a batch skips it
// while that change holds its row, and takes the other. So the fan-out always has work: every
// pass makes background
// attempts, deletion and fan-out batches alternate one by one, across passes too, and the
// fan-out advances. In the second, nothing is claimable: its deletion runs more batches in one
// pass than the bound on attempts made while requests wait, and finishes.
func TestBackgroundCategoriesAlternateAcrossWorkspaces(t *testing.T) {
	const (
		busyRuntimeSeconds = 10
		idleRuntimeSeconds = 16
		busyDeleteBatches  = 30
		fanOutContacts     = 5 * domain.CompanyFanOutBatchSize
		// With F's first sweep, more batches than D's deletion has.
		steadyContacts    = 28 * domain.CompanyFanOutBatchSize
		idleDeleteBatches = 40
		queueLoad         = 60000
		// The bound on the attempts of a pass made while a request is claimable.
		attemptsPerPass = 20
	)
	for _, mode := range schedulerModes() {
		t.Run(mode.name, func(t *testing.T) {
			testutil.SkipIfShort(t)
			testutil.SetupTestEnvironment()
			t.Cleanup(testutil.CleanupTestEnvironment)
			log := newTimedLogger()
			suite := mode.new(t, log)
			t.Cleanup(func() { suite.Cleanup() })
			systemDB := suite.DBManager.GetDB()
			wsRepo := suite.ServerManager.GetApp().GetWorkspaceRepository()
			newWorkspace := func() companyBackgroundFixture {
				ws, err := suite.DataFactory.CreateWorkspace()
				require.NoError(t, err)
				db, err := suite.DataFactory.GetWorkspaceDB(ws.ID)
				require.NoError(t, err)
				return companyBackgroundFixture{companyRepoFixture: companyRepoFixture{repo: repository.NewCompanyRepository(wsRepo), ws: ws.ID, db: db}}
			}
			busy, idle := newWorkspace(), newWorkspace()

			// The busy workspace.
			d := busy.company(t, &domain.Company{Name: "D"})
			busy.linkMany(t, d, busyDeleteBatches*domain.CompanyDeleteBatchSize, "d")
			fo := busy.company(t, &domain.Company{Name: "F"})
			busy.linkMany(t, fo, fanOutContacts, "f")
			g := busy.company(t, &domain.Company{Name: "G"})
			busy.linkMany(t, g, steadyContacts, "g")
			_, err := busy.db.Exec(`UPDATE companies SET segment_swept_revision = segment_refresh_revision, segment_refresh_cursor = NULL`)
			require.NoError(t, err)
			busy.markDeleting(t, d)
			busy.requestRefresh(t, fo)
			busy.requestRefresh(t, g)
			_, err = busy.db.Exec(`INSERT INTO contact_segment_queue (contact_id, queued_at)
				SELECT gen_random_uuid(), NOW() - INTERVAL '1 hour' FROM generate_series(1, $1)`, queueLoad)
			require.NoError(t, err)
			recordDeletionBatches(t, busy.db)
			recordFanOutBatches(t, busy.db)
			startRevision := busy.sweepOf(t, fo).swept

			// The idle workspace: a deletion, nothing in the queue.
			e := idle.company(t, &domain.Company{Name: "E"})
			idle.linkMany(t, e, idleDeleteBatches*domain.CompanyDeleteBatchSize, "e")
			idle.markDeleting(t, e)
			_, err = idle.db.Exec(`DELETE FROM contact_segment_queue`)
			require.NoError(t, err)
			recordDeletionBatches(t, idle.db)

			busyTask := createSegmentQueueTask(t, systemDB, busy.ws, busyRuntimeSeconds)
			idleTask := createSegmentQueueTask(t, systemDB, idle.ws, idleRuntimeSeconds)
			startTask(t, systemDB, busyTask)
			startTask(t, systemDB, idleTask)

			// Drive the tasks (in external cron mode the test is the cron), and change F
			// every 5 s through the repository, as an API call does.
			stop := make(chan struct{})
			driverDone := make(chan struct{})
			go func() {
				defer close(driverDone)
				lastChange := time.Now()
				for i := 1; ; {
					select {
					case <-stop:
						return
					case <-time.After(300 * time.Millisecond):
					}
					if mode.cron {
						if resp, err := suite.APIClient.ExecutePendingTasks(10); err == nil {
							_ = resp.Body.Close()
						}
					}
					if time.Since(lastChange) >= 5*time.Second {
						name := "F " + time.Now().Format(time.RFC3339Nano)
						if _, _, err := busy.repo.UpsertCompany(context.Background(), busy.ws, &domain.Company{ID: fo, Name: name}, domain.UpsertCompanyOptions{}); err != nil {
							t.Errorf("change of F %d: %v", i, err)
						}
						lastChange = time.Now()
						i++
					}
				}
			}()
			halt := func() {
				select {
				case <-stop:
				default:
					close(stop)
				}
				<-driverDone
			}
			t.Cleanup(halt)

			exists := func(f companyBackgroundFixture, id string) bool {
				return f.count(t, `SELECT count(*) FROM companies WHERE id = $1`, id) == 1
			}
			deadline := time.Now().Add(240 * time.Second)
			for exists(busy, d) || exists(idle, e) {
				require.True(t, time.Now().Before(deadline), "the deletions did not finish: D %v, E %v", exists(busy, d), exists(idle, e))
				time.Sleep(100 * time.Millisecond)
			}
			halt()
			endRevision := busy.sweepOf(t, fo).swept

			busyStarts := log.passStarts(busy.ws)
			dBatches := deletionBatchTimes(t, busy.db, d)
			fBatches := append(fanOutBatchTimes(t, busy.db, fo), fanOutBatchTimes(t, busy.db, g)...)
			idleStarts := log.passStarts(idle.ws)
			eBatches := deletionBatchTimes(t, idle.db, e)
			t.Logf("busy: %d passes, %d deletion and %d fan-out batches, swept revision %d -> %d; idle: %d passes, %d deletion batches",
				len(busyStarts), len(dBatches), len(fBatches), startRevision, endRevision, len(idleStarts), len(eBatches))

			// Busy workspace. Every complete pass that ran while D had batches left made
			// background attempts.
			require.Len(t, dBatches, busyDeleteBatches)
			last := dBatches[len(dBatches)-1]
			complete := 0
			for i := 0; i+1 < len(busyStarts); i++ {
				from, to := busyStarts[i], busyStarts[i+1]
				if !to.Before(last) {
					break
				}
				complete++
				assert.Positive(t, countIn(dBatches, from, to)+countIn(fBatches, from, to), "pass %d made background attempts", i+1)
				assert.LessOrEqual(t, countIn(dBatches, from, to)+countIn(fBatches, from, to), attemptsPerPass, "pass %d kept the bound while requests waited", i+1)
			}
			assert.GreaterOrEqual(t, complete, 2, "D's deletion spans passes")

			// The categories alternate one batch at a time while D has batches left, across
			// passes too: between two batches of D there is exactly one batch of F or G.
			for i := 1; i < len(dBatches); i++ {
				assert.Equal(t, 1, countIn(fBatches, dBatches[i-1], dBatches[i]), "one fan-out batch between deletion batches %d and %d", i, i+1)
			}
			// The fan-out advances: F's first sweep acknowledges the request made before the run,
			// the next ones the changes made during it.
			assert.Greater(t, endRevision, startRevision+1, "F's fan-out acknowledged later changes")
			assert.GreaterOrEqual(t, len(fBatches), busyDeleteBatches-1)

			// Idle workspace: with nothing claimable, one pass runs more attempts than the
			// bound, and E finishes.
			require.Len(t, eBatches, idleDeleteBatches)
			most := 0
			for i := range idleStarts {
				to := time.Now().Add(time.Hour)
				if i+1 < len(idleStarts) {
					to = idleStarts[i+1]
				}
				if n := countIn(eBatches, idleStarts[i], to); n > most {
					most = n
				}
			}
			assert.Greater(t, most, attemptsPerPass, "with nothing claimable, a pass goes past the bound")
			assert.Zero(t, idle.count(t, `SELECT count(*) FROM contact_companies`))
		})
	}
}
