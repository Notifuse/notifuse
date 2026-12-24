//go:build integration
// +build integration

package integration

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/repository"
	"github.com/Notifuse/notifuse/internal/service"
	"github.com/Notifuse/notifuse/tests/testutil"
)

// fanOutAPIFixture is a workspace reached through the HTTP API, with its fan-out repository.
type fanOutAPIFixture struct {
	companyBackgroundFixture
	suite *testutil.IntegrationTestSuite
	h     *companyAPIHarness
}

func newFanOutAPIFixture(t *testing.T) fanOutAPIFixture {
	suite := newCompanyAPISuite(t)
	h := newCompanyAPIHarness(t, suite)
	wsRepo := suite.ServerManager.GetApp().GetWorkspaceRepository()
	return fanOutAPIFixture{
		companyBackgroundFixture: companyBackgroundFixture{
			companyRepoFixture: companyRepoFixture{repo: repository.NewCompanyRepository(wsRepo), ws: h.ws, db: h.db},
			bg:                 repository.NewCompanyBackgroundRepository(wsRepo),
		},
		suite: suite,
		h:     h,
	}
}

// installQueuePause makes an insert into contact_segment_queue for contact, by a statement
// that contains fragment, wait on the advisory lock key: the test holds it to stop that
// statement just before that row, the rows it wrote before held.
func installQueuePause(t *testing.T, db *sql.DB, contact, fragment string, key int64) {
	t.Helper()
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS test_queue_pause (contact_id uuid, fragment text, key bigint)`,
		`CREATE OR REPLACE FUNCTION test_queue_pause() RETURNS trigger AS $$
		DECLARE k bigint;
		BEGIN
			FOR k IN SELECT p.key FROM test_queue_pause p WHERE p.contact_id = NEW.contact_id AND strpos(current_query(), p.fragment) > 0 LOOP
				PERFORM pg_advisory_xact_lock_shared(k);
			END LOOP;
			RETURN NEW;
		END; $$ LANGUAGE plpgsql`,
		`DROP TRIGGER IF EXISTS test_queue_pause ON contact_segment_queue`,
		`CREATE TRIGGER test_queue_pause BEFORE INSERT ON contact_segment_queue FOR EACH ROW EXECUTE FUNCTION test_queue_pause()`,
	} {
		_, err := db.Exec(stmt)
		require.NoError(t, err)
	}
	_, err := db.Exec(`INSERT INTO test_queue_pause VALUES ($1::uuid, $2, $3)`, contact, fragment, key)
	require.NoError(t, err)
}

// holdAdvisory takes the advisory lock key on a connection of its own and returns its release.
func holdAdvisory(t *testing.T, db *sql.DB, key int64) func() {
	t.Helper()
	conn, err := db.Conn(context.Background())
	require.NoError(t, err)
	_, err = conn.ExecContext(context.Background(), `SELECT pg_advisory_lock($1)`, key)
	require.NoError(t, err)
	var once bool
	release := func() {
		if once {
			return
		}
		once = true
		_, err := conn.ExecContext(context.Background(), `SELECT pg_advisory_unlock($1)`, key)
		assert.NoError(t, err)
		_ = conn.Close()
	}
	t.Cleanup(release)
	return release
}

func isDeadlockError(err error) bool {
	var pqErr *pq.Error
	return errors.As(err, &pqErr) && pqErr.Code == "40P01"
}

// A fan-out batch and a provider's status batch that write the same two queue rows in crossed
// orders deadlock. Whichever waits first is the victim: the fan-out retries within its deadline
// and succeeds; the status batch returns the error, so the provider's webhook answers 500 and
// the provider's redelivery applies the statuses again.
func TestCompanyFanOutDuringStatusBatchRetriesDeadlock(t *testing.T) {
	const pauseKey = 71001
	setUp := func(t *testing.T) (f fanOutAPIFixture, acme string, contacts []string, updates []domain.MessageEventUpdate) {
		f = newFanOutAPIFixture(t)
		acme = f.company(t, &domain.Company{Name: "Acme"})
		f.linkMany(t, acme, 2, "acme")
		contacts = f.companyContacts(t, acme)
		// The status batch writes b's row, then a's; the fan-out writes them in id order.
		for _, id := range []string{contacts[1], contacts[0]} {
			var email string
			require.NoError(t, f.db.QueryRow(`SELECT email FROM contacts WHERE id = $1::uuid`, id).Scan(&email))
			m, err := f.suite.DataFactory.CreateMessageHistory(f.ws, testutil.WithMessageContact(email), testutil.WithMessageTemplate("tpl-fanout"))
			require.NoError(t, err)
			updates = append(updates, domain.MessageEventUpdate{ID: m.ID, Event: domain.MessageEventOpened, Timestamp: time.Now().UTC()})
		}
		_, err := f.db.Exec(`DELETE FROM contact_segment_queue`)
		require.NoError(t, err)
		f.requestRefresh(t, acme)
		return f, acme, contacts, updates
	}
	messages := func(f fanOutAPIFixture) domain.MessageHistoryRepository {
		return f.suite.ServerManager.GetApp().GetMessageHistoryRepository()
	}
	goStatuses := func(f fanOutAPIFixture, updates []domain.MessageEventUpdate) chan error {
		out := make(chan error, 1)
		go func() { out <- messages(f).SetStatusesIfNotSet(context.Background(), f.ws, updates) }()
		return out
	}
	opened := func(t *testing.T, f fanOutAPIFixture) int {
		return f.count(t, `SELECT count(*) FROM message_history WHERE opened_at IS NOT NULL`)
	}

	t.Run("the fan-out waits first and retries", func(t *testing.T) {
		f, acme, contacts, updates := setUp(t)
		release := holdAdvisory(t, f.db, pauseKey)
		installQueuePause(t, f.db, contacts[0], "UPDATE message_history", pauseKey)
		before := deadlockCount(t, f.db)

		statuses := goStatuses(f, updates)
		statusPID := waitForAdvisoryWaiter(t, f.db, pauseKey)
		ctx, cancel := context.WithTimeout(context.Background(), service.DefaultCompanyBackgroundAttemptTimeout)
		defer cancel()
		batch := f.goFanOut(ctx, nil)
		fanPID := waitForLockWaiter(t, f.db, "segment_swept_revision")
		assert.Equal(t, []int{statusPID}, blockingPIDs(t, f.db, fanPID), "the fan-out waits for the status batch's row")
		release()

		done := <-batch
		require.NoError(t, done.err)
		assert.Equal(t, domain.CompanyBackgroundDone, done.attempt.Outcome, "the fan-out retried after the deadlock")
		assert.Equal(t, acme, *done.attempt.Tried)
		require.NoError(t, <-statuses)
		assert.Equal(t, int64(1), deadlockCount(t, f.db)-before, "one deadlock, the fan-out its victim")
		assert.Equal(t, contacts, f.queued(t))
		assert.Equal(t, 2, opened(t, f))
		assert.Equal(t, sweep{refresh: 1, swept: 1}, f.sweepOf(t, acme))
	})

	t.Run("the status batch waits first and is redelivered", func(t *testing.T) {
		f, acme, contacts, updates := setUp(t)
		release := holdAdvisory(t, f.db, pauseKey)
		installQueuePause(t, f.db, contacts[1], "segment_swept_revision", pauseKey)
		before := deadlockCount(t, f.db)

		ctx, cancel := context.WithTimeout(context.Background(), service.DefaultCompanyBackgroundAttemptTimeout)
		defer cancel()
		batch := f.goFanOut(ctx, nil)
		fanPID := waitForAdvisoryWaiter(t, f.db, pauseKey)
		statuses := goStatuses(f, updates)
		statusPID := waitForLockWaiter(t, f.db, "UPDATE message_history")
		assert.Equal(t, []int{fanPID}, blockingPIDs(t, f.db, statusPID), "the status batch waits for the fan-out's row")
		release()

		statusErr := <-statuses
		require.Error(t, statusErr)
		assert.True(t, isDeadlockError(statusErr), "the status batch is the victim: %v", statusErr)
		done := <-batch
		require.NoError(t, done.err)
		assert.Equal(t, domain.CompanyBackgroundDone, done.attempt.Outcome)
		assert.Equal(t, int64(1), deadlockCount(t, f.db)-before)
		assert.Zero(t, opened(t, f), "the status batch was rolled back")

		require.NoError(t, messages(f).SetStatusesIfNotSet(context.Background(), f.ws, updates), "the redelivery applies the statuses")
		assert.Equal(t, 2, opened(t, f))
		assert.Equal(t, contacts, f.queued(t))
		assert.Equal(t, sweep{refresh: 1, swept: 1}, f.sweepOf(t, acme))
	})
}

// A fan-out batch stopped after its statement, its locks held, until the attempt's deadline:
// the deadline cancels it, its locks go, and a contact upsert and a send to contacts of the batch
// finish within the deadline plus half a second. The attempt is abandoned and the sweep does
// not move.
func TestCompanyFanOutDuringMessageHistoryUpsertKeepsSendWaitBounded(t *testing.T) {
	f := newFanOutAPIFixture(t)
	acme := f.company(t, &domain.Company{Name: "Acme"})
	f.linkMany(t, acme, 3, "acme")
	contacts := f.companyContacts(t, acme)
	emails := make([]string, len(contacts))
	for i, id := range contacts {
		require.NoError(t, f.db.QueryRow(`SELECT email FROM contacts WHERE id = $1::uuid`, id).Scan(&emails[i]))
	}
	f.requestRefresh(t, acme)

	const deadline = service.DefaultCompanyBackgroundAttemptTimeout
	reached := make(chan time.Time, 1)
	repository.SetCompanyFanOutAfterBatchHook(func(ctx context.Context, companyID string) {
		if companyID != acme {
			return
		}
		reached <- time.Now()
		<-ctx.Done()
		// The transaction's own context is cancelled just after ctx: a commit in between
		// would still go through. Wait for the rollback, so that the deadline always wins.
		waitForNoPausedBatch(t, f.db)
	})
	t.Cleanup(func() { repository.SetCompanyFanOutAfterBatchHook(nil) })

	worker := service.NewCompanyBackgroundWorker(f.bg, f.suite.ServerManager.GetApp().GetLogger(), deadline)
	start := time.Now()
	outcome := make(chan domain.CompanyBackgroundOutcome, 1)
	go func() {
		outcome <- worker.Attempt(context.Background(), worker.NewPass(f.ws), time.Now().Add(time.Minute))
	}()
	<-reached
	batchPID := pausedBatchPID(t, f.db)

	upserted := make(chan time.Time, 1)
	go func() {
		resp, err := f.h.client.Post("/api/contacts.upsert", map[string]any{"workspace_id": f.ws, "contact": map[string]any{"email": emails[0], "first_name": "Ada"}})
		if err == nil {
			_ = resp.Body.Close()
		}
		upserted <- time.Now()
	}()
	sent := make(chan time.Time, 1)
	go func() {
		_, err := f.suite.DataFactory.CreateMessageHistory(f.ws, testutil.WithMessageContact(emails[1]), testutil.WithMessageTemplate("tpl-fanout"))
		assert.NoError(t, err)
		sent <- time.Now()
	}()
	require.Eventually(t, func() bool {
		var n int
		require.NoError(t, f.db.QueryRow(`SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND $1 = ANY(pg_blocking_pids(pid))`, batchPID).Scan(&n))
		return n >= 2
	}, 5*time.Second, 10*time.Millisecond, "the upsert and the send wait for the batch")

	assert.Equal(t, domain.CompanyBackgroundAbandoned, <-outcome)
	require.Eventually(t, func() bool {
		var n int
		require.NoError(t, f.db.QueryRow(`SELECT count(*) FROM pg_locks WHERE pid = $1 AND locktype IN ('relation', 'tuple', 'transactionid') AND mode <> 'AccessShareLock'`, batchPID).Scan(&n))
		return n == 0
	}, 5*time.Second, 10*time.Millisecond)
	limit := deadline + 500*time.Millisecond
	assert.Less(t, time.Since(start), limit+time.Second, "the attempt ends at its deadline")
	assert.Less(t, (<-upserted).Sub(start), limit, "the upsert waits at most the deadline")
	assert.Less(t, (<-sent).Sub(start), limit, "the send waits at most the deadline")

	assert.Equal(t, sweep{refresh: 1}, f.sweepOf(t, acme), "the abandoned batch does not move the sweep")
	// That the batch's statement_timeout ends with its transaction is checked on the batch's
	// own connection by TestCompanyFanOutBatchKeepsSessionStatementTimeout.
}
