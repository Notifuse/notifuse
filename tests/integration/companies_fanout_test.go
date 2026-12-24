//go:build integration
// +build integration

package integration

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/repository"
)

// fanOut runs one fan-out attempt of the workspace.
func (f companyBackgroundFixture) fanOut(t *testing.T, after *string, skip ...string) domain.CompanyFanOutAttempt {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	got, err := f.bg.RunCompanyFanOutAttempt(ctx, f.ws, after, skip, 8*time.Second)
	require.NoError(t, err)
	return got
}

// sweep is a company's fan-out state: refresh and swept revisions, and the sweep's cursor.
type sweep struct {
	refresh, swept int64
	cursor         sql.NullString
}

func (f companyBackgroundFixture) sweepOf(t *testing.T, companyID string) sweep {
	t.Helper()
	var s sweep
	require.NoError(t, f.db.QueryRow(`SELECT segment_refresh_revision, segment_swept_revision, segment_refresh_cursor::text FROM companies WHERE id = $1`, companyID).
		Scan(&s.refresh, &s.swept, &s.cursor))
	return s
}

// requestRefresh raises the company's refresh revision, as a change of the company does.
func (f companyBackgroundFixture) requestRefresh(t *testing.T, companyID string) {
	t.Helper()
	_, err := f.db.Exec(`UPDATE companies SET segment_refresh_revision = segment_refresh_revision + 1 WHERE id = $1`, companyID)
	require.NoError(t, err)
}

// companyContacts lists the company's contacts in id order.
func (f companyBackgroundFixture) companyContacts(t *testing.T, companyID string) []string {
	t.Helper()
	rows, err := f.db.Query(`SELECT contact_id::text FROM contact_companies WHERE company_id = $1 ORDER BY contact_id`, companyID)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		require.NoError(t, rows.Scan(&id))
		ids = append(ids, id)
	}
	require.NoError(t, rows.Err())
	return ids
}

// queued lists the contacts in the segment queue, in id order.
func (f companyBackgroundFixture) queued(t *testing.T) []string {
	t.Helper()
	rows, err := f.db.Query(`SELECT contact_id::text FROM contact_segment_queue ORDER BY contact_id`)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		require.NoError(t, rows.Scan(&id))
		ids = append(ids, id)
	}
	require.NoError(t, rows.Err())
	return ids
}

func (f companyBackgroundFixture) companyTimes(t *testing.T, companyID string) (updatedAt, dbUpdatedAt time.Time) {
	t.Helper()
	require.NoError(t, f.db.QueryRow(`SELECT updated_at, db_updated_at FROM companies WHERE id = $1`, companyID).Scan(&updatedAt, &dbUpdatedAt))
	return updatedAt, dbUpdatedAt
}

// A sweep's first batch starts at the company's first contact and stops after a batch; the
// cursor keeps the last contact queued.
func TestCompanyFanOutFirstBatchQueuesFirstContact(t *testing.T) {
	fixture := newCompanyBackgroundSuite(t)
	f := fixture(t)
	acme := f.company(t, &domain.Company{Name: "Acme"})
	f.linkMany(t, acme, domain.CompanyFanOutBatchSize+1, "acme")
	// The lowest id a contact can have above the nil UUID, which bounds a first batch.
	const lowest = "00000000-0000-0000-0000-000000000001"
	_, err := f.db.Exec(`INSERT INTO contacts (id, email) VALUES ($1::uuid, 'lowest@example.test')`, lowest)
	require.NoError(t, err)
	_, err = f.db.Exec(`INSERT INTO contact_companies (contact_id, company_id, is_primary, source) VALUES ($1::uuid, $2, false, 'api')`, lowest, acme)
	require.NoError(t, err)
	_, err = f.db.Exec(`DELETE FROM contact_segment_queue`)
	require.NoError(t, err)
	f.requestRefresh(t, acme)
	contacts := f.companyContacts(t, acme)
	require.Equal(t, lowest, contacts[0])

	got := f.fanOut(t, nil)
	require.Equal(t, domain.CompanyBackgroundDone, got.Outcome)
	require.NotNil(t, got.Tried)
	assert.Equal(t, acme, *got.Tried)
	assert.Equal(t, domain.CompanyFanOutBatchSize, got.Selected)
	assert.False(t, got.SweepDone)

	assert.Equal(t, contacts[:domain.CompanyFanOutBatchSize], f.queued(t), "the first batch holds the company's first contacts, the first one included")
	s := f.sweepOf(t, acme)
	assert.Equal(t, sweep{refresh: 1, swept: 1, cursor: sql.NullString{String: contacts[domain.CompanyFanOutBatchSize-1], Valid: true}}, s,
		"the first batch acknowledges the revision and keeps the last contact queued")
}

// A batch of a sweep under way takes only the contacts after the cursor, and keeps the swept
// revision: a change made during the sweep starts another sweep after it.
func TestCompanyFanOutLateBatchStaysBoundedByCursor(t *testing.T) {
	fixture := newCompanyBackgroundSuite(t)

	for _, tc := range []struct {
		name    string
		refresh int64
	}{
		{name: "no change during the sweep", refresh: 1},
		{name: "a change during the sweep", refresh: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := fixture(t)
			acme := f.company(t, &domain.Company{Name: "Acme"})
			f.linkMany(t, acme, 501, "acme")
			contacts := f.companyContacts(t, acme)
			_, err := f.db.Exec(`UPDATE companies SET segment_refresh_revision = $2, segment_swept_revision = 1, segment_refresh_cursor = $3::uuid WHERE id = $1`,
				acme, tc.refresh, contacts[249])
			require.NoError(t, err)

			got := f.fanOut(t, nil)
			require.Equal(t, domain.CompanyBackgroundDone, got.Outcome)
			assert.Equal(t, 251, got.Selected)
			assert.True(t, got.SweepDone)
			assert.Equal(t, contacts[250:], f.queued(t), "only the contacts after the cursor")
			assert.Equal(t, sweep{refresh: tc.refresh, swept: 1}, f.sweepOf(t, acme), "the sweep ends and keeps the revision it acknowledged")

			next := f.fanOut(t, got.Tried)
			if tc.refresh == 1 {
				assert.Equal(t, domain.CompanyBackgroundEmpty, next.Outcome)
				return
			}
			require.Equal(t, domain.CompanyBackgroundDone, next.Outcome, "the change made during the sweep starts another one")
			assert.Equal(t, domain.CompanyFanOutBatchSize, next.Selected)
			assert.Equal(t, contacts[0], f.queued(t)[0], "from the first contact")
			assert.Equal(t, int64(2), f.sweepOf(t, acme).swept)
		})
	}
}

// A full sweep of a company with more contacts than two batches queues each of them once, in
// three batches, ends with no cursor and the revision acknowledged, and leaves the company's
// timestamps alone.
func TestCompanyFanOutSweepCoversEveryContact(t *testing.T) {
	fixture := newCompanyBackgroundSuite(t)
	f := fixture(t)
	acme := f.company(t, &domain.Company{Name: "Acme"})
	other := f.company(t, &domain.Company{Name: "Other"})
	f.linkMany(t, acme, 1234, "acme")
	f.linkMany(t, other, 3, "other")
	f.requestRefresh(t, acme)
	updatedAt, dbUpdatedAt := f.companyTimes(t, acme)

	var selected []int
	var after *string
	for i := 0; i < 3; i++ {
		got := f.fanOut(t, after)
		require.Equal(t, domain.CompanyBackgroundDone, got.Outcome)
		require.Equal(t, acme, *got.Tried)
		selected = append(selected, got.Selected)
		assert.Equal(t, i == 2, got.SweepDone)
		after = got.Tried
	}
	assert.Equal(t, []int{500, 500, 234}, selected)
	assert.Equal(t, domain.CompanyBackgroundEmpty, f.fanOut(t, after).Outcome)

	assert.Equal(t, f.companyContacts(t, acme), f.queued(t), "each contact of the company queued once, and no other")
	assert.Equal(t, sweep{refresh: 1, swept: 1}, f.sweepOf(t, acme))
	u, d := f.companyTimes(t, acme)
	assert.True(t, updatedAt.Equal(u), "updated_at unchanged")
	assert.True(t, dbUpdatedAt.Equal(d), "db_updated_at unchanged")
}

// A request already waiting keeps its queued_at, so that a company changed often does not push
// it back.
func TestCompanyFanOutKeepsQueuedAtOfWaitingRequest(t *testing.T) {
	fixture := newCompanyBackgroundSuite(t)
	f := fixture(t)
	acme := f.company(t, &domain.Company{Name: "Acme"})
	f.linkMany(t, acme, 2, "acme")
	contacts := f.companyContacts(t, acme)
	waiting := time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond)
	_, err := f.db.Exec(`INSERT INTO contact_segment_queue (contact_id, queued_at) VALUES ($1::uuid, $2)`, contacts[0], waiting)
	require.NoError(t, err)
	f.requestRefresh(t, acme)

	before := time.Now()
	require.Equal(t, domain.CompanyBackgroundDone, f.fanOut(t, nil).Outcome)

	var kept, fresh time.Time
	require.NoError(t, f.db.QueryRow(`SELECT queued_at FROM contact_segment_queue WHERE contact_id = $1::uuid`, contacts[0]).Scan(&kept))
	require.NoError(t, f.db.QueryRow(`SELECT queued_at FROM contact_segment_queue WHERE contact_id = $1::uuid`, contacts[1]).Scan(&fresh))
	assert.True(t, waiting.Equal(kept), "the waiting request keeps its place")
	assert.WithinDuration(t, before, fresh, 5*time.Second, "a new request is queued now")
}

// A company being deleted is not fanned out, including one marked while a batch of it runs:
// the mark waits for the batch, then the next attempt passes the company over.
func TestCompanyFanOutSkipsCompanyBeingDeleted(t *testing.T) {
	fixture := newCompanyBackgroundSuite(t)

	t.Run("marked before", func(t *testing.T) {
		f := fixture(t)
		acme := f.company(t, &domain.Company{Name: "Acme"})
		f.linkMany(t, acme, 2, "acme")
		f.requestRefresh(t, acme)
		f.markDeleting(t, acme)
		assert.Equal(t, domain.CompanyBackgroundEmpty, f.fanOut(t, nil).Outcome)
		assert.Empty(t, f.queued(t))
	})

	t.Run("marked during a batch", func(t *testing.T) {
		f := fixture(t)
		acme := f.company(t, &domain.Company{Name: "Acme"})
		f.linkMany(t, acme, domain.CompanyFanOutBatchSize+10, "acme")
		f.requestRefresh(t, acme)

		release := make(chan struct{})
		reached := make(chan struct{})
		var once sync.Once
		repository.SetCompanyFanOutAfterBatchHook(func(_ context.Context, companyID string) {
			if companyID != acme {
				return
			}
			once.Do(func() {
				close(reached)
				<-release
			})
		})
		t.Cleanup(func() { repository.SetCompanyFanOutAfterBatchHook(nil) })

		attempt := make(chan domain.CompanyFanOutAttempt, 1)
		go func() {
			got, err := f.bg.RunCompanyFanOutAttempt(context.Background(), f.ws, nil, nil, 8*time.Second)
			assert.NoError(t, err)
			attempt <- got
		}()
		<-reached
		var batchPID int
		require.NoError(t, f.db.QueryRow(`SELECT pid FROM pg_stat_activity WHERE datname = current_database() AND state = 'idle in transaction' AND strpos(query, 'segment_swept_revision') > 0`).Scan(&batchPID))

		marked := make(chan error, 1)
		go func() {
			_, err := f.repo.MarkCompanyDeleting(context.Background(), f.ws, acme)
			marked <- err
		}()
		markPID := waitForLockWaiter(t, f.db, "SELECT deleting_at FROM companies WHERE id = $1 FOR UPDATE")
		assert.Equal(t, []int{batchPID}, blockingPIDs(t, f.db, markPID), "the mark waits for the batch")

		close(release)
		got := <-attempt
		require.NoError(t, <-marked)
		assert.Equal(t, domain.CompanyBackgroundDone, got.Outcome)
		assert.False(t, got.SweepDone)
		assert.Len(t, f.queued(t), domain.CompanyFanOutBatchSize, "the batch committed")

		assert.Equal(t, domain.CompanyBackgroundEmpty, f.fanOut(t, got.Tried).Outcome, "the sweep under way stops at the mark")
		assert.Len(t, f.queued(t), domain.CompanyFanOutBatchSize)
	})
}

// The fan-out takes the companies in id order after the round robin's pointer, back to the
// start at the end, and passes over those listed to skip and those another worker holds.
func TestCompanyFanOutRoundRobinWrapsAndSkips(t *testing.T) {
	fixture := newCompanyBackgroundSuite(t)
	f := fixture(t)
	assert.Equal(t, domain.CompanyBackgroundEmpty, f.fanOut(t, nil).Outcome, "nothing to fan out")

	var ids []string
	for i := 0; i < 3; i++ {
		id := f.company(t, &domain.Company{Name: fmt.Sprintf("C%d", i)})
		f.linkMany(t, id, 1, fmt.Sprintf("c%d-", i))
		f.requestRefresh(t, id)
		ids = append(ids, id)
	}
	sort.Strings(ids)
	f.company(t, &domain.Company{Name: "Unchanged"})

	assert.Equal(t, ids[1], *f.fanOut(t, nil, ids[0]).Tried, "a skipped company is passed over")
	assert.Equal(t, domain.CompanyBackgroundEmpty, f.fanOut(t, nil, ids...).Outcome)

	holder, err := f.db.Begin()
	require.NoError(t, err)
	_, err = holder.Exec(`SELECT id FROM companies WHERE id = $1 FOR NO KEY UPDATE`, ids[0])
	require.NoError(t, err)
	assert.Equal(t, ids[2], *f.fanOut(t, nil).Tried, "a company another worker holds is passed over")
	require.NoError(t, holder.Rollback())

	wrapped := f.fanOut(t, &ids[2])
	assert.Equal(t, ids[0], *wrapped.Tried, "back to the start after the last company")
	assert.Equal(t, domain.CompanyBackgroundEmpty, f.fanOut(t, wrapped.Tried).Outcome)
}

// pauseFanOutBatch stops the first fan-out batch of the company once its statement has run,
// its locks held, until release is closed. reached is closed when the batch stops.
func pauseFanOutBatch(t *testing.T, companyID string) (reached, release chan struct{}) {
	t.Helper()
	reached, release = make(chan struct{}), make(chan struct{})
	var once sync.Once
	repository.SetCompanyFanOutAfterBatchHook(func(_ context.Context, id string) {
		if id != companyID {
			return
		}
		once.Do(func() {
			close(reached)
			<-release
		})
	})
	t.Cleanup(func() { repository.SetCompanyFanOutAfterBatchHook(nil) })
	return reached, release
}

// pausedBatchPID is the backend of the fan-out batch stopped by pauseFanOutBatch.
func pausedBatchPID(t *testing.T, db *sql.DB) int {
	t.Helper()
	var pid int
	require.NoError(t, db.QueryRow(`SELECT pid FROM pg_stat_activity WHERE datname = current_database() AND state = 'idle in transaction' AND strpos(query, 'segment_swept_revision') > 0`).Scan(&pid))
	return pid
}

// waitForNoPausedBatch waits until no fan-out batch is paused in its transaction. It is called
// from a hook, outside the test's goroutine, so it reports a failure without stopping the test.
func waitForNoPausedBatch(t *testing.T, db *sql.DB) {
	t.Helper()
	assert.Eventually(t, func() bool {
		var n int
		err := db.QueryRow(`SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND state = 'idle in transaction' AND strpos(query, 'segment_swept_revision') > 0`).Scan(&n)
		return err == nil && n == 0
	}, 5*time.Second, 5*time.Millisecond, "the deadline rolls the paused batch back")
}

// goFanOut runs a fan-out attempt in the background.
func (f companyBackgroundFixture) goFanOut(ctx context.Context, after *string) chan fanOutResult {
	out := make(chan fanOutResult, 1)
	go func() {
		got, err := f.bg.RunCompanyFanOutAttempt(ctx, f.ws, after, nil, 8*time.Second)
		out <- fanOutResult{got, err}
	}()
	return out
}

type fanOutResult struct {
	attempt domain.CompanyFanOutAttempt
	err     error
}

// finishSweep runs attempts until the company's sweep under way ends.
func (f companyBackgroundFixture) finishSweep(t *testing.T, companyID string) {
	t.Helper()
	for i := 0; f.sweepOf(t, companyID).cursor.Valid; i++ {
		require.Less(t, i, 100)
		require.Equal(t, domain.CompanyBackgroundDone, f.fanOut(t, &companyID).Outcome)
	}
}

// fanOutUntilEmpty runs attempts until the fan-out has nothing left.
func (f companyBackgroundFixture) fanOutUntilEmpty(t *testing.T) {
	t.Helper()
	var after *string
	for i := 0; ; i++ {
		require.Less(t, i, 100)
		got := f.fanOut(t, after)
		if got.Outcome == domain.CompanyBackgroundEmpty {
			return
		}
		require.Equal(t, domain.CompanyBackgroundDone, got.Outcome)
		after = got.Tried
	}
}

// The batch's plan bounds the contacts by the cursor in the index scan, under a custom and a
// generic plan, a merge join included, so that a late batch costs what an early one does.
func TestCompanyFanOutBatchPlanBoundsContactsByCursor(t *testing.T) {
	fixture := newCompanyBackgroundSuite(t)
	f := fixture(t)
	acme := f.company(t, &domain.Company{Name: "Acme"})
	other := f.company(t, &domain.Company{Name: "Other"})
	f.linkMany(t, acme, 2000, "acme")
	f.linkMany(t, other, 200, "other")
	_, err := f.db.Exec(`ANALYZE contacts; ANALYZE contact_companies`)
	require.NoError(t, err)
	cursor := f.companyContacts(t, acme)[1500]

	ctx := context.Background()
	conn, err := f.db.Conn(ctx)
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	_, err = conn.ExecContext(ctx, `PREPARE fan_out_batch(text, text, bigint, bigint) AS `+repository.CompanyFanOutBatchStatement)
	require.NoError(t, err)

	bounded := regexp.MustCompile(`(Index Scan using|Index Only Scan using|Bitmap Index Scan on) contacts_pkey[^\n]*\n\s*Index Cond: \(id > `)
	for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
		for _, merge := range []bool{false, true} {
			name := fmt.Sprintf("%s/merge=%v", mode, merge)
			// Sequential scans are off: on a table this small the planner may prefer one, and the
			// property is about the index scan a large table gets.
			_, err = conn.ExecContext(ctx, `SELECT set_config('plan_cache_mode', $1, false), set_config('enable_nestloop', $2, false), set_config('enable_hashjoin', $2, false), set_config('enable_seqscan', 'off', false)`,
				mode, map[bool]string{true: "off", false: "on"}[merge])
			require.NoError(t, err)
			rows, err := conn.QueryContext(ctx, fmt.Sprintf(`EXPLAIN EXECUTE fan_out_batch(%s, %s, 1, 500)`, pq.QuoteLiteral(acme), pq.QuoteLiteral(cursor)))
			require.NoError(t, err)
			var lines []string
			for rows.Next() {
				var line string
				require.NoError(t, rows.Scan(&line))
				lines = append(lines, line)
			}
			require.NoError(t, rows.Err())
			_ = rows.Close()
			plan := strings.Join(lines, "\n")
			if merge {
				assert.Contains(t, plan, "Merge Join", name)
			}
			assert.True(t, bounded.MatchString(plan) || (!merge && strings.Contains(plan, "Nested Loop")),
				"%s: the cursor bounds the contacts' index scan:\n%s", name, plan)
		}
	}
}

// A change of a company during a fan-out batch waits for the batch, then leaves a refresh
// requested: the sweep under way ends, and the next sweep covers every contact.
func TestCompanyUpdateDuringFanOutKeepsRefreshRequested(t *testing.T) {
	fixture := newCompanyBackgroundSuite(t)

	for _, tc := range []struct {
		name     string
		midSweep bool
	}{
		{name: "during the first batch"},
		{name: "during a later batch", midSweep: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := fixture(t)
			acme := f.company(t, &domain.Company{Name: "Acme"})
			f.linkMany(t, acme, 1200, "acme")
			f.requestRefresh(t, acme)
			if tc.midSweep {
				require.Equal(t, domain.CompanyBackgroundDone, f.fanOut(t, nil).Outcome)
			}

			reached, release := pauseFanOutBatch(t, acme)
			batch := f.goFanOut(context.Background(), nil)
			<-reached
			batchPID := pausedBatchPID(t, f.db)

			updated := make(chan error, 1)
			go func() {
				_, _, err := f.repo.UpsertCompany(context.Background(), f.ws, &domain.Company{ID: acme, Name: "Acme", Industry: ns("Health")}, domain.UpsertCompanyOptions{})
				updated <- err
			}()
			updatePID := waitForLockWaiter(t, f.db, "SELECT deleting_at IS NOT NULL FROM companies WHERE id = $1 FOR NO KEY UPDATE")
			assert.Equal(t, []int{batchPID}, blockingPIDs(t, f.db, updatePID), "the change waits for the batch")
			close(release)
			done := <-batch
			require.NoError(t, done.err)
			require.Equal(t, domain.CompanyBackgroundDone, done.attempt.Outcome)
			require.NoError(t, <-updated)

			s := f.sweepOf(t, acme)
			assert.Equal(t, int64(2), s.refresh, "the change raised the revision after the batch")
			assert.Equal(t, int64(1), s.swept, "the batch acknowledged the revision it read")
			assert.True(t, s.cursor.Valid, "the sweep under way goes on")

			f.finishSweep(t, acme)
			s = f.sweepOf(t, acme)
			assert.Equal(t, sweep{refresh: 2, swept: 1}, s, "a refresh stays requested once the sweep ends")
			_, err := f.db.Exec(`DELETE FROM contact_segment_queue`)
			require.NoError(t, err)

			f.fanOutUntilEmpty(t)
			assert.Equal(t, f.companyContacts(t, acme), f.queued(t), "the next sweep covers every contact")
			assert.Equal(t, sweep{refresh: 2, swept: 2}, f.sweepOf(t, acme))
		})
	}
}

// A fan-out stopped after a batch's commit resumes at the stored cursor, by a worker that keeps
// no pointer; stopped before the commit, the batch is replayed.
func TestCompanyFanOutInterruptedResumesFromCursor(t *testing.T) {
	fixture := newCompanyBackgroundSuite(t)

	t.Run("after the commit", func(t *testing.T) {
		f := fixture(t)
		acme := f.company(t, &domain.Company{Name: "Acme"})
		f.linkMany(t, acme, 1200, "acme")
		f.requestRefresh(t, acme)
		contacts := f.companyContacts(t, acme)
		require.Equal(t, domain.CompanyBackgroundDone, f.fanOut(t, nil).Outcome)
		_, err := f.db.Exec(`DELETE FROM contact_segment_queue`)
		require.NoError(t, err)

		got := f.fanOut(t, nil)
		require.Equal(t, domain.CompanyBackgroundDone, got.Outcome)
		assert.Equal(t, contacts[500:1000], f.queued(t), "the second batch, from the stored cursor")
	})

	t.Run("before the commit", func(t *testing.T) {
		f := fixture(t)
		acme := f.company(t, &domain.Company{Name: "Acme"})
		f.linkMany(t, acme, 1200, "acme")
		f.requestRefresh(t, acme)
		contacts := f.companyContacts(t, acme)

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		hooked := 0
		repository.SetCompanyFanOutAfterBatchHook(func(context.Context, string) {
			hooked++
			cancel()
		})
		got, err := f.bg.RunCompanyFanOutAttempt(ctx, f.ws, nil, nil, 8*time.Second)
		repository.SetCompanyFanOutAfterBatchHook(nil)
		require.Error(t, err)
		assert.Equal(t, 1, hooked, "the batch ran its statement and stopped before its commit")
		assert.Equal(t, domain.CompanyBackgroundAbandoned, got.Outcome)
		assert.Equal(t, acme, *got.Tried)
		assert.Empty(t, f.queued(t), "nothing of the batch is kept")
		assert.Equal(t, sweep{refresh: 1}, f.sweepOf(t, acme), "the sweep did not move")

		require.Equal(t, domain.CompanyBackgroundDone, f.fanOut(t, nil).Outcome)
		assert.Equal(t, contacts[:500], f.queued(t), "the batch is replayed")
	})
}

// A contact deleted while a fan-out batch that holds it runs: the deletion waits for the batch,
// then removes the request the batch queued, and no request is left for the erased contact.
func TestCompanyFanOutDuringContactDeleteQueuesNothingAfterErase(t *testing.T) {
	api := newFanOutAPIFixture(t)
	f, h := api.companyBackgroundFixture, api.h
	acme := f.company(t, &domain.Company{Name: "Acme"})
	f.linkMany(t, acme, 3, "acme")
	f.requestRefresh(t, acme)
	var ada string
	require.NoError(t, f.db.QueryRow(`SELECT contact_id::text FROM contact_companies WHERE company_id = $1 ORDER BY contact_id LIMIT 1`, acme).Scan(&ada))
	var adaEmail string
	require.NoError(t, f.db.QueryRow(`SELECT email FROM contacts WHERE id = $1::uuid`, ada).Scan(&adaEmail))

	reached, release := pauseFanOutBatch(t, acme)
	batch := f.goFanOut(context.Background(), nil)
	<-reached
	batchPID := pausedBatchPID(t, f.db)

	deleted := make(chan int, 1)
	go func() {
		resp, err := h.client.Post("/api/contacts.delete", map[string]any{"workspace_id": h.ws, "email": adaEmail})
		if err != nil {
			deleted <- 0
			return
		}
		_ = resp.Body.Close()
		deleted <- resp.StatusCode
	}()
	deletePID := waitForLockWaiter(t, f.db, "FROM contacts")
	assert.Equal(t, []int{batchPID}, blockingPIDs(t, f.db, deletePID), "the deletion waits for the batch that holds the contact")

	close(release)
	done := <-batch
	require.NoError(t, done.err)
	require.Equal(t, domain.CompanyBackgroundDone, done.attempt.Outcome)
	require.Equal(t, 200, <-deleted)

	assert.False(t, f.contactExists(t, ada))
	assert.Zero(t, f.count(t, `SELECT count(*) FROM contact_segment_queue WHERE contact_id = $1::uuid`, ada), "no request left for the erased contact")
	assert.Len(t, f.queued(t), 2, "the other contacts stay queued")
}

// The background batches write only the companies' sweep and deletion columns: a fan-out sweep
// and a deletion's batches send no company.updated, and a deleted company sends one
// company.deleted, at its mark, before the company.created of a company recreated on its domain.
func TestCompanyBatchUpdateEmitsNoCompanyUpdated(t *testing.T) {
	fixture := newCompanyBackgroundSuite(t)
	f := fixture(t)
	f.subscribe(t, "companies", "company.created", "company.updated", "company.deleted")
	acme := f.company(t, &domain.Company{Name: "Acme", Domains: []string{"acme.com"}})
	f.linkMany(t, acme, domain.CompanyFanOutBatchSize+domain.CompanyDeleteBatchSize+1, "acme")
	_, _, err := f.repo.UpsertCompany(context.Background(), f.ws, &domain.Company{ID: acme, Name: "Acme", Industry: ns("Health")}, domain.UpsertCompanyOptions{})
	require.NoError(t, err)
	assert.Equal(t, []string{"company.created", "company.updated"}, kinds(f.deliveries(t, "companies")))
	f.clearDeliveries(t)

	f.fanOutUntilEmpty(t)
	assert.Equal(t, sweep{refresh: 1, swept: 1}, f.sweepOf(t, acme), "the sweep ran")
	assert.Empty(t, f.deliveries(t, "companies"), "a fan-out sweep sends nothing")

	f.markDeleting(t, acme)
	var after *domain.CompanyDeletionCursor
	for i := 0; f.count(t, `SELECT count(*) FROM companies WHERE id = $1`, acme) == 1; i++ {
		require.Less(t, i, 100)
		got := f.attempt(t, after)
		require.Equal(t, domain.CompanyBackgroundDone, got.Outcome)
		after = got.Tried
	}
	f.company(t, &domain.Company{Name: "Acme again", Domains: []string{"acme.com"}})
	assert.Equal(t, []string{"company.deleted", "company.created"}, kinds(f.deliveries(t, "companies")),
		"one company.deleted at the mark, no company.updated from the batches, then the new company")
}
