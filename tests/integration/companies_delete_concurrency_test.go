//go:build integration
// +build integration

package integration

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"sort"
	"strings"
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
	"github.com/Notifuse/notifuse/internal/service"
	"github.com/Notifuse/notifuse/pkg/logger"
	"github.com/Notifuse/notifuse/tests/testutil"
)

// ---------------------------------------------------------------------------------------
// Lock observation helpers.

// purgeLocksContacts is the statement by which the retention purge locks the contacts it deletes.
const purgeLocksContacts = "SELECT 1 FROM contacts WHERE id = ANY($1::uuid[]) ORDER BY id FOR UPDATE"

// waitForLockWaiter waits until a backend of this database whose query contains fragment
// waits on a lock, and returns its pid.
func waitForLockWaiter(t *testing.T, db *sql.DB, fragment string) int {
	t.Helper()
	return waitForLockWaiterOtherThan(t, db, fragment, 0)
}

// waitForLockWaiterOtherThan is waitForLockWaiter for a backend other than pid other.
func waitForLockWaiterOtherThan(t *testing.T, db *sql.DB, fragment string, other int) int {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		var pid int
		err := db.QueryRow(`SELECT pid FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock' AND strpos(query, $1) > 0 AND pid <> $2
			ORDER BY backend_start LIMIT 1`, fragment, other).Scan(&pid)
		if err == nil {
			return pid
		}
		require.ErrorIs(t, err, sql.ErrNoRows)
		time.Sleep(10 * time.Millisecond)
	}
	require.FailNow(t, "no backend waits on a lock running "+fragment)
	return 0
}

// waitForAdvisoryWaiter waits until a backend of this database waits on the advisory lock
// key, and returns its pid.
func waitForAdvisoryWaiter(t *testing.T, db *sql.DB, key int64) int {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		var pid int
		err := db.QueryRow(`SELECT l.pid FROM pg_locks l JOIN pg_database d ON d.oid = l.database
			WHERE d.datname = current_database() AND l.locktype = 'advisory' AND NOT l.granted AND l.objid = $1 LIMIT 1`, key).Scan(&pid)
		if err == nil {
			return pid
		}
		require.ErrorIs(t, err, sql.ErrNoRows)
		time.Sleep(10 * time.Millisecond)
	}
	require.FailNow(t, fmt.Sprintf("no backend waits on advisory lock %d", key))
	return 0
}

func blockingPIDs(t *testing.T, db *sql.DB, pid int) []int {
	t.Helper()
	var raw string
	require.NoError(t, db.QueryRow(`SELECT array_to_string(pg_blocking_pids($1), ',')`, pid).Scan(&raw))
	var out []int
	for _, s := range strings.Split(raw, ",") {
		if s == "" {
			continue
		}
		var p int
		_, err := fmt.Sscan(s, &p)
		require.NoError(t, err)
		out = append(out, p)
	}
	return out
}

func waitingLockType(t *testing.T, db *sql.DB, pid int) string {
	t.Helper()
	var kind string
	require.NoError(t, db.QueryRow(`SELECT locktype FROM pg_locks WHERE pid = $1 AND NOT granted LIMIT 1`, pid).Scan(&kind))
	return kind
}

// deadlockCount reads the deadlocks PostgreSQL detected in this database.
func deadlockCount(t *testing.T, db *sql.DB) int64 {
	t.Helper()
	conn, err := db.Conn(context.Background())
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	_, err = conn.ExecContext(context.Background(), `SELECT pg_stat_clear_snapshot()`)
	require.NoError(t, err)
	var n int64
	require.NoError(t, conn.QueryRowContext(context.Background(), `SELECT deadlocks FROM pg_stat_database WHERE datname = current_database()`).Scan(&n))
	return n
}

// circularWaitWatch polls the lock waits of the database and records any cycle among them:
// a cycle lasts until the deadlock detector breaks it (deadlock_timeout, 1 s by default), far
// longer than the polling interval.
type circularWaitWatch struct {
	stop  chan struct{}
	done  chan struct{}
	mu    sync.Mutex
	cycle string
}

func watchForCircularWait(t *testing.T, db *sql.DB) *circularWaitWatch {
	t.Helper()
	w := &circularWaitWatch{stop: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(w.done)
		for {
			select {
			case <-w.stop:
				return
			case <-time.After(10 * time.Millisecond):
			}
			if c := findCircularWait(db); c != "" {
				w.mu.Lock()
				if w.cycle == "" {
					w.cycle = c
				}
				w.mu.Unlock()
			}
		}
	}()
	t.Cleanup(w.halt)
	return w
}

func (w *circularWaitWatch) halt() {
	select {
	case <-w.stop:
	default:
		close(w.stop)
	}
	<-w.done
}

func (w *circularWaitWatch) assertNone(t *testing.T) {
	t.Helper()
	w.halt()
	w.mu.Lock()
	defer w.mu.Unlock()
	assert.Empty(t, w.cycle, "a circular wait formed")
}

func findCircularWait(db *sql.DB) string {
	rows, err := db.Query(`SELECT pid, array_to_string(pg_blocking_pids(pid), ',') FROM pg_stat_activity
		WHERE datname = current_database() AND wait_event_type = 'Lock'`)
	if err != nil {
		return ""
	}
	defer func() { _ = rows.Close() }()
	graph := map[int][]int{}
	for rows.Next() {
		var pid int
		var raw string
		if rows.Scan(&pid, &raw) != nil {
			return ""
		}
		for _, s := range strings.Split(raw, ",") {
			var p int
			if _, err := fmt.Sscan(s, &p); err == nil {
				graph[pid] = append(graph[pid], p)
			}
		}
	}
	const (
		unseen = iota
		onPath
		finished
	)
	state := map[int]int{}
	var path []int
	var visit func(int) string
	visit = func(p int) string {
		state[p] = onPath
		path = append(path, p)
		for _, q := range graph[p] {
			if state[q] == onPath {
				return fmt.Sprintf("%v -> %d", path, q)
			}
			if state[q] == unseen {
				if c := visit(q); c != "" {
					return c
				}
			}
		}
		path = path[:len(path)-1]
		state[p] = finished
		return ""
	}
	for p := range graph {
		if state[p] == unseen {
			if c := visit(p); c != "" {
				return c
			}
		}
	}
	return ""
}

// ---------------------------------------------------------------------------------------
// Fixture.

type companyDeleteRaceFixture struct {
	companyRepoFixture
	bg        domain.CompanyBackgroundRepository
	linkRepo  domain.ContactCompanyRepository
	retention domain.DataRetentionRepository
}

func newCompanyDeleteRaceSuite(t *testing.T) func(t *testing.T) companyDeleteRaceFixture {
	suite, fixture := newCompanyRepoSuite(t)
	wsRepo := suite.ServerManager.GetApp().GetWorkspaceRepository()
	bg := repository.NewCompanyBackgroundRepository(wsRepo)
	links := repository.NewContactCompanyRepository(wsRepo)
	retention := repository.NewDataRetentionRepository(wsRepo, repository.NewSendingRepository(wsRepo))
	return func(t *testing.T) companyDeleteRaceFixture {
		return companyDeleteRaceFixture{companyRepoFixture: fixture(t), bg: bg, linkRepo: links, retention: retention}
	}
}

func (f companyDeleteRaceFixture) contactWithID(t *testing.T, id, email string) string {
	t.Helper()
	_, err := f.db.Exec(`INSERT INTO contacts (id, email) VALUES ($1::uuid, $2)`, id, email)
	require.NoError(t, err)
	return id
}

// expire makes the contacts due for the retention purge.
func (f companyDeleteRaceFixture) expire(t *testing.T, ids ...string) {
	t.Helper()
	for _, id := range ids {
		_, err := f.db.Exec(`UPDATE contacts SET created_at = NOW() - INTERVAL '2 years', db_created_at = NOW() - INTERVAL '2 years' WHERE id = $1::uuid`, id)
		require.NoError(t, err)
		_, err = f.db.Exec(`DELETE FROM contact_engagement WHERE contact_id = $1::uuid`, id)
		require.NoError(t, err)
	}
}

func (f companyDeleteRaceFixture) purge(ids ...string) ([]string, error) {
	deleted, _, err := f.retention.DeleteExpiredContacts(context.Background(), f.ws, uuid.NewString(), domain.ExpiredContactsQuery{EngagedBefore: time.Now()}, ids)
	return deleted, err
}

func (f companyDeleteRaceFixture) linkSQL(t *testing.T, contactID, companyID string, primary bool) {
	t.Helper()
	_, err := f.db.Exec(`INSERT INTO contact_companies (contact_id, company_id, is_primary, source) VALUES ($1::uuid, $2, $3, 'api')`, contactID, companyID, primary)
	require.NoError(t, err)
}

func (f companyDeleteRaceFixture) write(op domain.ContactLinkOperation, contactID string, entries ...domain.ContactCompanyEntry) (domain.ContactLinkResult, error) {
	return f.linkRepo.WriteContactLinks(context.Background(), f.ws, domain.ContactLinkRequest{
		Operation: op, Contact: domain.ContactDesignation{ContactID: contactID}, Entries: entries, Source: domain.ContactCompanySourceAPI,
	})
}

func (f companyDeleteRaceFixture) mark(t *testing.T, companyID string) {
	t.Helper()
	_, err := f.repo.MarkCompanyDeleting(context.Background(), f.ws, companyID)
	require.NoError(t, err)
}

// runDeletion runs attempts, from the cursor of the previous one, until the company's row is
// gone, and returns how many it took.
func (f companyDeleteRaceFixture) runDeletion(t *testing.T, companyID string) int {
	t.Helper()
	var after *domain.CompanyDeletionCursor
	for i := 1; i <= 20; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		got, err := f.bg.RunCompanyDeletionAttempt(ctx, f.ws, after, nil, 8*time.Second)
		cancel()
		require.NoError(t, err)
		after = got.Tried
		if f.count(t, `SELECT count(*) FROM companies WHERE id = $1`, companyID) == 0 {
			return i
		}
	}
	require.FailNow(t, "the deletion did not finish")
	return 0
}

func (f companyDeleteRaceFixture) companyEvents(t *testing.T, subscriptionID, companyID string) []string {
	t.Helper()
	var out []string
	for _, e := range f.deliveries(t, subscriptionID) {
		if c, ok := e.Payload["company"].(map[string]any); ok && c["id"] == companyID {
			out = append(out, e.Kind)
		}
	}
	return out
}

func entry(companyID string) domain.ContactCompanyEntry {
	return domain.ContactCompanyEntry{Company: domain.CompanyRef{ID: companyID}}
}

// recordingLogger keeps every entry logged with fields.
type recordingLogger struct {
	mu      *sync.Mutex
	entries *[]logEntry
	fields  map[string]interface{}
}

type logEntry struct {
	level, msg string
	fields     map[string]interface{}
}

func newRecordingLogger() recordingLogger {
	return recordingLogger{mu: &sync.Mutex{}, entries: &[]logEntry{}}
}

func (l recordingLogger) log(level, msg string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	*l.entries = append(*l.entries, logEntry{level: level, msg: msg, fields: l.fields})
}
func (l recordingLogger) Debug(msg string) { l.log("debug", msg) }
func (l recordingLogger) Info(msg string)  { l.log("info", msg) }
func (l recordingLogger) Warn(msg string)  { l.log("warn", msg) }
func (l recordingLogger) Error(msg string) { l.log("error", msg) }
func (l recordingLogger) Fatal(msg string) { l.log("fatal", msg) }
func (l recordingLogger) WithField(key string, value interface{}) logger.Logger {
	return l.WithFields(map[string]interface{}{key: value})
}
func (l recordingLogger) WithFields(fields map[string]interface{}) logger.Logger {
	merged := map[string]interface{}{}
	for k, v := range l.fields {
		merged[k] = v
	}
	for k, v := range fields {
		merged[k] = v
	}
	return recordingLogger{mu: l.mu, entries: l.entries, fields: merged}
}

// forCompany returns the entries that name the company.
func (l recordingLogger) forCompany(companyID string) []logEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []logEntry
	for _, e := range *l.entries {
		if e.fields["company_id"] == companyID {
			out = append(out, e)
		}
	}
	return out
}

var _ logger.Logger = recordingLogger{}

// ---------------------------------------------------------------------------------------
// The deletion mark against link writers.

func TestLinkDuringCompanyDeleteMarkIsRefused(t *testing.T) {
	fixture := newCompanyDeleteRaceSuite(t)

	t.Run("a link write in progress makes the mark wait, and its event precedes the mark", func(t *testing.T) {
		f := fixture(t)
		f.subscribe(t, "events", "company.linked", "company.deleted")
		ada := f.contact(t, "ada@example.test")
		z := f.company(t, &domain.Company{Name: "Z"})

		var wg sync.WaitGroup
		var markErr error
		reached := false
		repository.SetContactLinksBeforeCommitHook(func(_ context.Context, contactID string) {
			if contactID != ada || reached {
				return
			}
			reached = true
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, markErr = f.repo.MarkCompanyDeleting(context.Background(), f.ws, z)
			}()
			markPID := waitForLockWaiter(t, f.db, "FROM companies WHERE id = $1 FOR UPDATE")
			assert.NotEmpty(t, blockingPIDs(t, f.db, markPID), "the mark waits for the link write")
		})
		t.Cleanup(func() { repository.SetContactLinksBeforeCommitHook(nil) })

		res, err := f.write(domain.ContactLinkOperationLink, ada, entry(z))
		require.NoError(t, err)
		wg.Wait()
		require.True(t, reached)
		require.NoError(t, markErr)
		assert.Equal(t, domain.ContactLinkStatusLinked, res.Status)
		assert.Contains(t, f.links(t, ada), z, "the link committed before the mark; the background deletion removes it")
		assert.Equal(t, []string{"company.linked", "company.deleted"}, f.companyEvents(t, "events", z))

		f.runDeletion(t, z)
		assert.Empty(t, f.links(t, ada))
		assert.Equal(t, []string{"company.linked", "company.deleted"}, f.companyEvents(t, "events", z), "no event from the deletion")
	})

	t.Run("a link write after the mark finds no company", func(t *testing.T) {
		f := fixture(t)
		f.subscribe(t, "events", "company.linked", "company.deleted")
		ada := f.contact(t, "ada@example.test")
		z := f.company(t, &domain.Company{Name: "Z", ExternalID: ns("crm-z"), Domains: []string{"z.com"}})
		f.mark(t, z)

		for _, ref := range []domain.CompanyRef{{ID: z}, {ExternalID: "crm-z"}, {Domain: "z.com"}} {
			_, err := f.write(domain.ContactLinkOperationLink, ada, domain.ContactCompanyEntry{Company: ref})
			assert.ErrorIs(t, err, domain.ErrCompanyNotFound, "%+v", ref)
		}
		assert.Empty(t, f.links(t, ada))
		assert.Equal(t, []string{"company.deleted"}, f.companyEvents(t, "events", z))
	})
}

// ---------------------------------------------------------------------------------------
// Link writers and deletion batches against the retention purge.

// companies.link takes its contacts one transaction each, in the order of the request; the
// purge locks them in id order. A link stopped on the contact with the larger id, listed
// first, makes the purge wait, and nothing waits in a circle.
func TestLinkBatchDuringRetentionPurgeKeepsNoDeadlock(t *testing.T) {
	suite := newCompanyAPISuite(t)
	h := newCompanyAPIHarness(t, suite)
	retention := repository.NewDataRetentionRepository(suite.ServerManager.GetApp().GetWorkspaceRepository(), repository.NewSendingRepository(suite.ServerManager.GetApp().GetWorkspaceRepository()))
	const low, high = "10000000-0000-4000-8000-000000000000", "20000000-0000-4000-8000-000000000000"
	h.exec(`INSERT INTO companies (id, name) VALUES ('z', 'Z')`)
	h.exec(`INSERT INTO contacts (id, email) VALUES ($1::uuid, 'low@example.test'), ($2::uuid, 'high@example.test')`, low, high)
	h.exec(`UPDATE contacts SET created_at = NOW() - INTERVAL '2 years', db_created_at = NOW() - INTERVAL '2 years'`)
	h.exec(`DELETE FROM contact_engagement`)

	reached := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	repository.SetContactLinksBeforeCommitHook(func(_ context.Context, contactID string) {
		if contactID != high {
			return
		}
		once.Do(func() {
			close(reached)
			select {
			case <-release:
			case <-time.After(20 * time.Second):
			}
		})
	})
	t.Cleanup(func() { repository.SetContactLinksBeforeCommitHook(nil) })

	deadlocksBefore := deadlockCount(t, h.db)
	watch := watchForCircularWait(t, h.db)
	type linkOutcome struct {
		status int
		body   map[string]any
	}
	linked := make(chan linkOutcome, 1)
	go func() {
		status, body := h.post("/api/companies.link", map[string]any{"company_id": "z", "contacts": []any{
			map[string]any{"contact_id": high}, map[string]any{"contact_id": low},
		}})
		linked <- linkOutcome{status, body}
	}()
	select {
	case <-reached:
	case <-time.After(15 * time.Second):
		require.FailNow(t, "the link write did not reach its commit")
	}

	purged := make(chan error, 1)
	var deleted []string
	go func() {
		var err error
		deleted, _, err = retention.DeleteExpiredContacts(context.Background(), h.ws, uuid.NewString(), domain.ExpiredContactsQuery{EngagedBefore: time.Now()}, []string{low, high})
		purged <- err
	}()
	purgePID := waitForLockWaiter(t, h.db, purgeLocksContacts)
	require.NotEmpty(t, blockingPIDs(t, h.db, purgePID), "the purge waits for the link write's contact")
	close(release)

	var out linkOutcome
	select {
	case out = <-linked:
	case <-time.After(15 * time.Second):
		require.FailNow(t, "the link call did not finish")
	}
	select {
	case err := <-purged:
		require.NoError(t, err)
	case <-time.After(15 * time.Second):
		require.FailNow(t, "the purge did not finish")
	}
	watch.assertNone(t)
	assert.Equal(t, deadlocksBefore, deadlockCount(t, h.db), "no deadlock detected")
	require.Equal(t, http.StatusOK, out.status, out.body)
	assert.Equal(t, []string{"linked", "contact_not_found"}, resultStatuses(t, out.body),
		"the first contact linked before the purge, the second found gone after it")
	sort.Strings(deleted)
	assert.Equal(t, []string{low, high}, deleted)
	assert.Zero(t, h.count(`SELECT count(*) FROM contact_companies`), "no link without its contact")
}

// A deletion batch and the purge lock the same contacts, both in id order, which is not the
// order of their emails. A test transaction holds one contact FOR KEY SHARE, which the purge
// (FOR UPDATE) waits for and the batch (FOR NO KEY UPDATE) does not: each arrangement makes
// a locker that took the contacts in another order hold one contact while it waits for the
// other.
func TestCompanyDeleteBatchDuringRetentionPurgeKeepsNoDeadlock(t *testing.T) {
	fixture := newCompanyDeleteRaceSuite(t)
	// The contact with the smaller id has the larger email.
	const low, high = "10000000-0000-4000-8000-000000000000", "20000000-0000-4000-8000-000000000000"

	setup := func(t *testing.T) (companyDeleteRaceFixture, string) {
		f := fixture(t)
		z := f.company(t, &domain.Company{Name: "Z"})
		f.contactWithID(t, low, "zed@example.test")
		f.contactWithID(t, high, "abe@example.test")
		f.linkSQL(t, low, z, false)
		f.linkSQL(t, high, z, false)
		f.expire(t, low, high)
		f.mark(t, z)
		return f, z
	}
	hold := func(t *testing.T, f companyDeleteRaceFixture, id string) *sql.Tx {
		tx, err := f.db.Begin()
		require.NoError(t, err)
		t.Cleanup(func() { _ = tx.Rollback() })
		_, err = tx.Exec(`SELECT id FROM contacts WHERE id = $1::uuid FOR KEY SHARE`, id)
		require.NoError(t, err)
		return tx
	}
	attempt := func(f companyDeleteRaceFixture, out chan<- domain.CompanyDeletionAttempt, errs chan<- error) {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		got, err := f.bg.RunCompanyDeletionAttempt(ctx, f.ws, nil, nil, 20*time.Second)
		out <- got
		errs <- err
	}

	t.Run("the purge holds the first contact: the batch waits for it", func(t *testing.T) {
		f, z := setup(t)
		holder := hold(t, f, high)
		deadlocksBefore := deadlockCount(t, f.db)
		watch := watchForCircularWait(t, f.db)

		purged := make(chan error, 1)
		go func() { _, err := f.purge(low, high); purged <- err }()
		purgePID := waitForLockWaiter(t, f.db, purgeLocksContacts)
		attempts, errs := make(chan domain.CompanyDeletionAttempt, 1), make(chan error, 1)
		go attempt(f, attempts, errs)
		batchPID := waitForLockWaiter(t, f.db, "FROM contacts WHERE id = ANY($1::uuid[]) ORDER BY id FOR NO KEY UPDATE")
		assert.Contains(t, blockingPIDs(t, f.db, batchPID), purgePID, "the batch waits for the purge's lock on the first contact")
		require.NoError(t, holder.Rollback())

		require.NoError(t, <-purged)
		got := <-attempts
		require.NoError(t, <-errs)
		watch.assertNone(t)
		assert.Equal(t, deadlocksBefore, deadlockCount(t, f.db), "no deadlock detected")
		assert.Equal(t, domain.CompanyBackgroundDone, got.Outcome)
		assert.Zero(t, got.LinksRemoved, "the purge removed the links with their contacts")
		assert.True(t, got.Finalized)
		assert.Zero(t, f.count(t, `SELECT count(*) FROM contacts`))
		assert.Zero(t, f.count(t, `SELECT count(*) FROM contact_companies`))
		assert.Zero(t, f.count(t, `SELECT count(*) FROM companies WHERE id = $1`, z))
	})

	t.Run("the purge waits on the first contact: the batch takes both and passes", func(t *testing.T) {
		f, z := setup(t)
		holder := hold(t, f, low)
		deadlocksBefore := deadlockCount(t, f.db)
		watch := watchForCircularWait(t, f.db)

		purged := make(chan error, 1)
		go func() { _, err := f.purge(low, high); purged <- err }()
		waitForLockWaiter(t, f.db, purgeLocksContacts)
		attempts, errs := make(chan domain.CompanyDeletionAttempt, 1), make(chan error, 1)
		go attempt(f, attempts, errs)
		var got domain.CompanyDeletionAttempt
		select {
		case got = <-attempts:
			require.NoError(t, <-errs)
		case <-time.After(10 * time.Second):
			require.FailNow(t, "the batch waited")
		}
		assert.Equal(t, 2, got.LinksRemoved)
		require.NoError(t, holder.Rollback())
		require.NoError(t, <-purged)
		watch.assertNone(t)
		assert.Equal(t, deadlocksBefore, deadlockCount(t, f.db), "no deadlock detected")
		assert.Zero(t, f.count(t, `SELECT count(*) FROM contacts`))
		f.runDeletion(t, z)
		assert.Zero(t, f.count(t, `SELECT count(*) FROM contact_companies`))
	})
}

// ---------------------------------------------------------------------------------------
// A link write that updates a link then inserts one, against each step of a deletion.

func TestLinkUpdateThenInsertDuringCompanyDeleteKeepsNoDeadlock(t *testing.T) {
	fixture := newCompanyDeleteRaceSuite(t)
	role := func(s string) *domain.NullableString { return &domain.NullableString{String: s} }

	t.Run("during the mark", func(t *testing.T) {
		f := fixture(t)
		ada := f.contact(t, "ada@example.test")
		a := f.company(t, &domain.Company{Name: "A"})
		z := f.company(t, &domain.Company{Name: "Z"})
		f.linkSQL(t, ada, a, false)
		deadlocksBefore := deadlockCount(t, f.db)
		watch := watchForCircularWait(t, f.db)

		var wg sync.WaitGroup
		var markErr error
		reached := false
		repository.SetContactLinksBeforeCommitHook(func(_ context.Context, contactID string) {
			if contactID != ada || reached {
				return
			}
			reached = true
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, markErr = f.repo.MarkCompanyDeleting(context.Background(), f.ws, z)
			}()
			waitForLockWaiter(t, f.db, "FROM companies WHERE id = $1 FOR UPDATE")
		})
		t.Cleanup(func() { repository.SetContactLinksBeforeCommitHook(nil) })

		res, err := f.write(domain.ContactLinkOperationLink, ada,
			domain.ContactCompanyEntry{Company: domain.CompanyRef{ID: a}, Role: role("CTO")}, entry(z))
		require.NoError(t, err)
		wg.Wait()
		require.True(t, reached)
		require.NoError(t, markErr)
		watch.assertNone(t)
		assert.Equal(t, deadlocksBefore, deadlockCount(t, f.db), "no deadlock detected")
		assert.Equal(t, domain.ContactLinkStatusLinked, res.Status)
		links := f.links(t, ada)
		require.Contains(t, links, a)
		assert.Equal(t, "CTO", *links[a].Role)
		assert.Contains(t, links, z)
	})

	t.Run("during a deletion batch", func(t *testing.T) {
		f := fixture(t)
		ada := f.contactWithID(t, "10000000-0000-4000-8000-000000000000", "ada@example.test")
		bob := f.contactWithID(t, "20000000-0000-4000-8000-000000000000", "bob@example.test")
		a := f.company(t, &domain.Company{Name: "A"})
		b := f.company(t, &domain.Company{Name: "B"})
		z := f.company(t, &domain.Company{Name: "Z"})
		f.linkSQL(t, ada, a, false)
		f.linkSQL(t, ada, z, true)
		f.linkSQL(t, bob, z, false)
		f.mark(t, z)
		deadlocksBefore := deadlockCount(t, f.db)
		watch := watchForCircularWait(t, f.db)

		var wg sync.WaitGroup
		var batch domain.CompanyDeletionAttempt
		var batchErr error
		reached := false
		repository.SetContactLinksBeforeCommitHook(func(_ context.Context, contactID string) {
			if contactID != ada || reached {
				return
			}
			reached = true
			wg.Add(1)
			go func() {
				defer wg.Done()
				ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				defer cancel()
				batch, batchErr = f.bg.RunCompanyDeletionAttempt(ctx, f.ws, nil, nil, 20*time.Second)
			}()
			batchPID := waitForLockWaiter(t, f.db, "FROM contacts WHERE id = ANY($1::uuid[]) ORDER BY id FOR NO KEY UPDATE")
			assert.NotEmpty(t, blockingPIDs(t, f.db, batchPID))
		})
		t.Cleanup(func() { repository.SetContactLinksBeforeCommitHook(nil) })

		// The old primary, on Z, is written to false first, then A's role, then B inserted.
		res, err := f.write(domain.ContactLinkOperationLink, ada,
			domain.ContactCompanyEntry{Company: domain.CompanyRef{ID: a}, Role: role("CTO")},
			domain.ContactCompanyEntry{Company: domain.CompanyRef{ID: b}, SetPrimary: boolp(true)})
		require.NoError(t, err)
		wg.Wait()
		require.True(t, reached)
		require.NoError(t, batchErr)
		watch.assertNone(t)
		assert.Equal(t, deadlocksBefore, deadlockCount(t, f.db), "no deadlock detected")
		assert.Equal(t, domain.ContactLinkStatusLinked, res.Status)
		assert.Equal(t, 2, batch.LinksRemoved)
		links := f.links(t, ada)
		assert.Len(t, links, 2)
		assert.True(t, links[b].IsPrimary)
		assert.Equal(t, 1, f.count(t, `SELECT count(*) FROM contact_companies WHERE is_primary`))
		f.runDeletion(t, z)
	})

	t.Run("during the end step", func(t *testing.T) {
		f := fixture(t)
		ada := f.contact(t, "ada@example.test")
		a := f.company(t, &domain.Company{Name: "A"})
		z := f.company(t, &domain.Company{Name: "Z"})
		f.linkSQL(t, ada, a, false)
		f.mark(t, z)
		_, err := f.db.Exec(`CREATE FUNCTION hold_company_delete() RETURNS trigger AS $$
			BEGIN PERFORM pg_advisory_xact_lock_shared(73102); RETURN OLD; END; $$ LANGUAGE plpgsql`)
		require.NoError(t, err)
		_, err = f.db.Exec(`CREATE TRIGGER hold_company_delete BEFORE DELETE ON companies FOR EACH ROW EXECUTE FUNCTION hold_company_delete()`)
		require.NoError(t, err)
		t.Cleanup(func() { _, _ = f.db.Exec(`DROP TRIGGER IF EXISTS hold_company_delete ON companies`) })
		gate := holdAdvisoryLock(t, f.db, 73102)
		deadlocksBefore := deadlockCount(t, f.db)
		watch := watchForCircularWait(t, f.db)

		attempts, errs := make(chan domain.CompanyDeletionAttempt, 1), make(chan error, 1)
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			got, err := f.bg.RunCompanyDeletionAttempt(ctx, f.ws, nil, nil, 20*time.Second)
			attempts <- got
			errs <- err
		}()
		finalizePID := waitForAdvisoryWaiter(t, f.db, 73102)
		written := make(chan error, 1)
		go func() {
			_, err := f.write(domain.ContactLinkOperationLink, ada,
				domain.ContactCompanyEntry{Company: domain.CompanyRef{ID: a}, Role: role("CTO")}, entry(z))
			written <- err
		}()
		writerPID := waitForLockWaiter(t, f.db, "FOR KEY SHARE")
		assert.Contains(t, blockingPIDs(t, f.db, writerPID), finalizePID, "the writer waits for the end step's lock on Z")
		gate.release()

		got := <-attempts
		require.NoError(t, <-errs)
		assert.True(t, got.Finalized)
		assert.ErrorIs(t, <-written, domain.ErrCompanyNotFound, "Z is gone when the writer gets its lock")
		watch.assertNone(t)
		assert.Equal(t, deadlocksBefore, deadlockCount(t, f.db), "no deadlock detected")
		links := f.links(t, ada)
		assert.Len(t, links, 1)
		assert.Nil(t, links[a].Role, "the refused write wrote nothing")
	})
}

// ---------------------------------------------------------------------------------------
// The background deletion: interruption, two workers, recreation, blocked companies.

func TestCompanyDeleteInterruptedResumes(t *testing.T) {
	fixture := newCompanyDeleteRaceSuite(t)
	f := fixture(t)
	bgFixture := companyBackgroundFixture{companyRepoFixture: f.companyRepoFixture, bg: f.bg}
	f.subscribe(t, "events", "company.deleted", "company.unlinked")
	z := f.company(t, &domain.Company{Name: "Z"})
	other := f.company(t, &domain.Company{Name: "Other"})
	total := 2*domain.CompanyDeleteBatchSize + 7
	bgFixture.linkMany(t, z, total, "z")
	_, err := f.db.Exec(`INSERT INTO contact_companies (contact_id, company_id, is_primary, source)
		SELECT contact_id, $2, false, 'api' FROM contact_companies WHERE company_id = $1`, z, other)
	require.NoError(t, err)
	f.mark(t, z)
	links := func() int { return f.count(t, `SELECT count(*) FROM contact_companies WHERE company_id = $1`, z) }
	// The queue holds one row per contact, and writing the links queued them: emptied, so that
	// what the batches queue shows.
	_, err = f.db.Exec(`DELETE FROM contact_segment_queue`)
	require.NoError(t, err)
	queued := func() int { return f.count(t, `SELECT count(*) FROM contact_segment_queue`) }

	first := service.NewCompanyBackgroundWorker(f.bg, newRecordingLogger(), 5*time.Second)
	second := service.NewCompanyBackgroundWorker(f.bg, newRecordingLogger(), 5*time.Second)
	latest := func() time.Time { return time.Now().Add(time.Minute) }

	// The first worker does a batch.
	require.Equal(t, domain.CompanyBackgroundDone, first.Attempt(context.Background(), first.NewPass(f.ws), latest()))
	require.Equal(t, total-domain.CompanyDeleteBatchSize, links())
	require.Equal(t, domain.CompanyDeleteBatchSize, queued(), "the batch queued its contacts")

	// Its next batch is stopped inside, on a contact a test transaction holds, and the second
	// worker, meanwhile, finds nothing it can take.
	var held string
	require.NoError(t, f.db.QueryRow(`SELECT contact_id::text FROM contact_companies WHERE company_id = $1 ORDER BY contact_id LIMIT 1`, z).Scan(&held))
	holder, err := f.db.Begin()
	require.NoError(t, err)
	t.Cleanup(func() { _ = holder.Rollback() })
	_, err = holder.Exec(`SELECT id FROM contacts WHERE id = $1::uuid FOR UPDATE`, held)
	require.NoError(t, err)
	stopCtx, stop := context.WithCancel(context.Background())
	stopped := make(chan domain.CompanyBackgroundOutcome, 1)
	go func() { stopped <- first.Attempt(stopCtx, first.NewPass(f.ws), latest()) }()
	waitForLockWaiter(t, f.db, "FROM contacts WHERE id = ANY($1::uuid[]) ORDER BY")
	assert.Equal(t, domain.CompanyBackgroundEmpty, second.Attempt(context.Background(), second.NewPass(f.ws), latest()),
		"the company held by the first worker is not taken twice")

	// The first worker stops in the middle of its batch: nothing of it is kept.
	stop()
	assert.Equal(t, domain.CompanyBackgroundAbandoned, <-stopped)
	require.NoError(t, holder.Rollback())
	assert.Equal(t, total-domain.CompanyDeleteBatchSize, links(), "the interrupted batch removed nothing")
	assert.Equal(t, domain.CompanyDeleteBatchSize, queued(), "the interrupted batch queued nothing")

	// The second worker resumes from the stored state and ends the deletion.
	for i := 0; i < 10 && f.count(t, `SELECT count(*) FROM companies WHERE id = $1`, z) == 1; i++ {
		second.Attempt(context.Background(), second.NewPass(f.ws), latest())
	}
	assert.Zero(t, f.count(t, `SELECT count(*) FROM companies WHERE id = $1`, z), "the deletion finished")
	assert.Zero(t, links())
	assert.Equal(t, total, f.count(t, `SELECT count(*) FROM contact_companies WHERE company_id = $1`, other), "the contacts keep their other links")
	assert.Equal(t, total, queued(), "each contact queued once its link was removed")
	assert.Equal(t, []string{"company.deleted"}, kinds(f.deliveries(t, "events")), "one company.deleted, no company.unlinked")
}

func TestCompanyFinalizeTwiceKeepsOneDelivery(t *testing.T) {
	fixture := newCompanyDeleteRaceSuite(t)
	t.Cleanup(func() { repository.SetCompanyDeletionBeforeFinalizeHook(nil) })

	t.Run("two workers end the same company: one deletes it, one delivery per subscription", func(t *testing.T) {
		f := fixture(t)
		f.subscribe(t, "s1", "company.deleted")
		f.subscribe(t, "s2", "company.deleted", "company.created")
		z := f.company(t, &domain.Company{Name: "Z"})
		ada := f.contact(t, "ada@example.test")
		f.linkSQL(t, ada, z, true)
		f.mark(t, z)
		assert.Equal(t, []string{"company.deleted"}, kinds(f.deliveries(t, "s1")), "written at the mark")

		ctx := context.Background()
		batch, err := f.bg.RunCompanyDeletionAttempt(ctx, f.ws, nil, nil, 8*time.Second)
		require.NoError(t, err)
		require.Equal(t, 1, batch.LinksRemoved)

		var inner domain.CompanyDeletionAttempt
		hooked := 0
		repository.SetCompanyDeletionBeforeFinalizeHook(func(ctx context.Context, companyID string) {
			if companyID != z {
				return
			}
			hooked++
			if hooked == 1 {
				var err error
				inner, err = f.bg.RunCompanyDeletionAttempt(context.Background(), f.ws, nil, nil, 8*time.Second)
				require.NoError(t, err)
			}
		})
		outer, err := f.bg.RunCompanyDeletionAttempt(ctx, f.ws, batch.Tried, nil, 8*time.Second)
		require.NoError(t, err)
		assert.Equal(t, 2, hooked, "both workers reached the end step")
		assert.True(t, inner.Finalized, "the second worker deleted the company")
		assert.False(t, outer.Finalized, "the first one found no row")
		assert.Equal(t, domain.CompanyBackgroundDone, outer.Outcome)
		assert.Zero(t, f.count(t, `SELECT count(*) FROM companies WHERE id = $1`, z))
		assert.Equal(t, []string{"company.deleted"}, f.companyEvents(t, "s1", z))
		assert.Equal(t, []string{"company.created", "company.deleted"}, f.companyEvents(t, "s2", z), "none at the final DELETE")
	})

	t.Run("a recreation by the same external_id: company.deleted is written before company.created", func(t *testing.T) {
		f := fixture(t)
		repository.SetCompanyDeletionBeforeFinalizeHook(nil)
		f.subscribe(t, "s1", "company.deleted", "company.created")
		old := f.company(t, &domain.Company{Name: "Old", ExternalID: ns("crm-r")})
		f.mark(t, old)
		fresh, isNew, err := f.repo.UpsertCompany(context.Background(), f.ws, &domain.Company{Name: "Fresh", ExternalID: ns("crm-r")}, domain.UpsertCompanyOptions{})
		require.NoError(t, err)
		require.True(t, isNew)
		f.runDeletion(t, old)

		events := f.deliveries(t, "s1")
		require.Equal(t, []string{"company.created", "company.deleted", "company.created"}, kinds(events))
		ids := make([]any, 0, len(events))
		for _, e := range events {
			ids = append(ids, e.Payload["company"].(map[string]any)["id"])
		}
		assert.Equal(t, []any{old, old, fresh.ID}, ids, "each payload carries the company's id")
	})
}

func TestCompanyDeleteDuringRecreateByExternalIDCreatesNewCompany(t *testing.T) {
	fixture := newCompanyDeleteRaceSuite(t)
	f := fixture(t)
	bgFixture := companyBackgroundFixture{companyRepoFixture: f.companyRepoFixture, bg: f.bg}
	f.subscribe(t, "events", "company.deleted", "company.created")
	old := f.company(t, &domain.Company{Name: "Old", ExternalID: ns("crm-e")})
	bgFixture.linkMany(t, old, domain.CompanyDeleteBatchSize+5, "old")
	f.mark(t, old)

	// A batch stopped inside its transaction, on a contact a test transaction holds.
	var held string
	require.NoError(t, f.db.QueryRow(`SELECT contact_id::text FROM contact_companies WHERE company_id = $1 ORDER BY contact_id LIMIT 1`, old).Scan(&held))
	holder, err := f.db.Begin()
	require.NoError(t, err)
	t.Cleanup(func() { _ = holder.Rollback() })
	_, err = holder.Exec(`SELECT id FROM contacts WHERE id = $1::uuid FOR UPDATE`, held)
	require.NoError(t, err)
	batches := make(chan domain.CompanyDeletionAttempt, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		got, err := f.bg.RunCompanyDeletionAttempt(ctx, f.ws, nil, nil, 20*time.Second)
		assert.NoError(t, err)
		batches <- got
	}()
	waitForLockWaiter(t, f.db, "FROM contacts WHERE id = ANY($1::uuid[]) ORDER BY")

	fresh, isNew, err := f.repo.UpsertCompany(context.Background(), f.ws, &domain.Company{Name: "Fresh", ExternalID: ns("crm-e")}, domain.UpsertCompanyOptions{})
	require.NoError(t, err, "the external_id is free as soon as the mark committed")
	assert.True(t, isNew)
	assert.NotEqual(t, old, fresh.ID)
	select {
	case <-batches:
		require.FailNow(t, "the batch should still be waiting")
	default:
	}
	require.NoError(t, holder.Rollback())
	assert.Equal(t, domain.CompanyDeleteBatchSize, (<-batches).LinksRemoved)

	f.runDeletion(t, old)
	got, err := f.repo.GetCompany(context.Background(), f.ws, domain.CompanyLookup{ExternalID: "crm-e"})
	require.NoError(t, err)
	assert.Equal(t, fresh.ID, got.ID)
	assert.Equal(t, []string{"company.created", "company.deleted"}, f.companyEvents(t, "events", old), "one company.deleted for the old company")
	assert.Equal(t, []string{"company.created"}, f.companyEvents(t, "events", fresh.ID))
}

// A and B are being deleted, A the oldest. A contact of A's first batch is held longer than
// an attempt's deadline: A is abandoned once per pass at most, B advances and finishes, and
// the abandons of A in a row are counted until an error is logged.
func TestCompanyDeleteBlockedDoesNotStarveOthers(t *testing.T) {
	fixture := newCompanyDeleteRaceSuite(t)
	f := fixture(t)
	bgFixture := companyBackgroundFixture{companyRepoFixture: f.companyRepoFixture, bg: f.bg}
	a := f.company(t, &domain.Company{Name: "A"})
	b := f.company(t, &domain.Company{Name: "B"})
	c := f.company(t, &domain.Company{Name: "C"})
	bgFixture.linkMany(t, a, 3, "a")
	bgFixture.linkMany(t, b, domain.CompanyDeleteBatchSize+1, "b")
	bgFixture.linkMany(t, c, domain.CompanyDeleteBatchSize+1, "c")
	for i, id := range []string{a, b, c} {
		f.mark(t, id)
		_, err := f.db.Exec(`UPDATE companies SET deleting_at = $2 WHERE id = $1`, id, time.Date(2026, 12, 1, i, 0, 0, 0, time.UTC))
		require.NoError(t, err)
	}
	linksOf := func(id string) int {
		return f.count(t, `SELECT count(*) FROM contact_companies WHERE company_id = $1`, id)
	}
	exists := func(id string) bool { return f.count(t, `SELECT count(*) FROM companies WHERE id = $1`, id) == 1 }

	var held string
	require.NoError(t, f.db.QueryRow(`SELECT contact_id::text FROM contact_companies WHERE company_id = $1 ORDER BY contact_id LIMIT 1`, a).Scan(&held))
	holder, err := f.db.Begin()
	require.NoError(t, err)
	t.Cleanup(func() { _ = holder.Rollback() })
	_, err = holder.Exec(`SELECT id FROM contacts WHERE id = $1::uuid FOR UPDATE`, held)
	require.NoError(t, err)

	log := newRecordingLogger()
	worker := service.NewCompanyBackgroundWorker(f.bg, log, 300*time.Millisecond)
	ctx := context.Background()
	latest := func() time.Time { return time.Now().Add(time.Minute) }

	// First pass: A abandoned, then B and C take turns.
	pass := worker.NewPass(f.ws)
	require.Equal(t, domain.CompanyBackgroundAbandoned, worker.Attempt(ctx, pass, latest()))
	require.Len(t, log.forCompany(a), 1)
	require.Equal(t, domain.CompanyBackgroundDone, worker.Attempt(ctx, pass, latest()))
	assert.Equal(t, 1, linksOf(b), "B's first batch")
	assert.Equal(t, domain.CompanyDeleteBatchSize+1, linksOf(c))
	require.Equal(t, domain.CompanyBackgroundDone, worker.Attempt(ctx, pass, latest()))
	assert.Equal(t, 1, linksOf(c), "then C's, before B's second")
	for i := 0; i < 8 && (exists(b) || exists(c)); i++ {
		worker.Attempt(ctx, pass, latest())
	}
	assert.False(t, exists(b), "B finished while A is blocked")
	assert.False(t, exists(c), "C finished while A is blocked")
	assert.Equal(t, domain.CompanyBackgroundEmpty, worker.Attempt(ctx, pass, latest()), "A is not tried again in this pass")
	assert.Len(t, log.forCompany(a), 1, "A abandoned once in the pass")

	// Later passes: one abandon of A each, counted in a row, an error past the threshold.
	const passes = 11
	for i := 0; i < passes-1; i++ {
		pass := worker.NewPass(f.ws)
		assert.Equal(t, domain.CompanyBackgroundAbandoned, worker.Attempt(ctx, pass, latest()))
		assert.Equal(t, domain.CompanyBackgroundEmpty, worker.Attempt(ctx, pass, latest()))
	}
	entries := log.forCompany(a)
	require.Len(t, entries, passes, "one abandon per pass")
	for i, e := range entries {
		assert.Equal(t, i+1, e.fields["consecutive_abandons"])
		assert.Equal(t, "deadline", e.fields["cause"])
		if i < passes-1 {
			assert.Equal(t, "warn", e.level, "abandon %d", i+1)
		} else {
			assert.Equal(t, "error", e.level, "abandon %d is past the threshold", i+1)
		}
	}

	// The lock released, A resumes and finishes.
	require.NoError(t, holder.Rollback())
	pass = worker.NewPass(f.ws)
	for i := 0; i < 4 && exists(a); i++ {
		worker.Attempt(ctx, pass, latest())
	}
	assert.False(t, exists(a), "A finished once released")
	assert.Zero(t, f.count(t, `SELECT count(*) FROM contact_companies`))
}

// TestCompanyFinalizeBlockedDuringPassIsAbandonedOnce: a company with no link left whose end
// step cannot take its row (another transaction holds it FOR KEY SHARE, as a link writer
// does) is abandoned once in the pass, like a blocked batch, and finishes once released.
func TestCompanyFinalizeBlockedDuringPassIsAbandonedOnce(t *testing.T) {
	fixture := newCompanyDeleteRaceSuite(t)
	f := fixture(t)
	bgFixture := companyBackgroundFixture{companyRepoFixture: f.companyRepoFixture, bg: f.bg}
	z := f.company(t, &domain.Company{Name: "Z"})
	b := f.company(t, &domain.Company{Name: "B"})
	bgFixture.linkMany(t, b, 1, "b")
	for i, id := range []string{z, b} {
		f.mark(t, id)
		_, err := f.db.Exec(`UPDATE companies SET deleting_at = $2 WHERE id = $1`, id, time.Date(2026, 12, 1, i, 0, 0, 0, time.UTC))
		require.NoError(t, err)
	}
	exists := func(id string) bool { return f.count(t, `SELECT count(*) FROM companies WHERE id = $1`, id) == 1 }

	holder, err := f.db.Begin()
	require.NoError(t, err)
	t.Cleanup(func() { _ = holder.Rollback() })
	var holderPID int
	require.NoError(t, holder.QueryRow(`SELECT pg_backend_pid()`).Scan(&holderPID))
	_, err = holder.Exec(`SELECT id FROM companies WHERE id = $1 FOR KEY SHARE`, z)
	require.NoError(t, err)

	log := newRecordingLogger()
	worker := service.NewCompanyBackgroundWorker(f.bg, log, 500*time.Millisecond)
	ctx := context.Background()
	latest := func() time.Time { return time.Now().Add(time.Minute) }

	pass := worker.NewPass(f.ws)
	first := make(chan domain.CompanyBackgroundOutcome, 1)
	go func() { first <- worker.Attempt(ctx, pass, latest()) }()
	waiter := waitForLockWaiter(t, f.db, "deleting_at IS NOT NULL FOR UPDATE")
	assert.Contains(t, blockingPIDs(t, f.db, waiter), holderPID, "the end step waits on the held row")
	require.Equal(t, domain.CompanyBackgroundAbandoned, <-first, "a blocked end step abandons the attempt")
	require.Len(t, log.forCompany(z), 1)
	assert.Equal(t, "deadline", log.forCompany(z)[0].fields["cause"])
	assert.Equal(t, 1, log.forCompany(z)[0].fields["consecutive_abandons"])

	for i := 0; i < 4 && exists(b); i++ {
		require.Equal(t, domain.CompanyBackgroundDone, worker.Attempt(ctx, pass, latest()))
	}
	assert.False(t, exists(b), "B finished while Z is blocked")
	assert.Equal(t, domain.CompanyBackgroundEmpty, worker.Attempt(ctx, pass, latest()), "Z is not tried again in this pass")
	assert.Len(t, log.forCompany(z), 1, "Z abandoned once in the pass")
	assert.True(t, exists(z))

	require.NoError(t, holder.Rollback())
	pass = worker.NewPass(f.ws)
	require.Equal(t, domain.CompanyBackgroundDone, worker.Attempt(ctx, pass, latest()))
	assert.False(t, exists(z), "Z finished once released")
	assert.Equal(t, domain.CompanyBackgroundEmpty, worker.Attempt(ctx, pass, latest()))
}

// ---------------------------------------------------------------------------------------
// A company being deleted that is a contact's explicit primary.

func TestLinkPrimaryDuringCompanyDeleteKeepsOnePrimary(t *testing.T) {
	suite := newCompanyAPISuite(t)
	h := newCompanyAPIHarness(t, suite)
	h.exec(`INSERT INTO webhook_subscriptions (id, name, url, secret, settings, enabled)
		VALUES ('events', 'events', 'https://hooks.example.test', 'secret', '{"event_types": ["company.linked", "company.link_updated", "company.unlinked"]}', true)`)
	h.exec(`INSERT INTO companies (id, name) VALUES ('z', 'Z'), ('b', 'B'), ('c', 'C')`)
	// Each case has its contact, whose explicit primary is Z; Z is then marked, and the
	// background deletion does not run in this suite.
	h.exec(`INSERT INTO contacts (email) VALUES ('link@x.io'), ('import@x.io'), ('primary@x.io'), ('field@x.io'), ('cap@x.io')`)
	h.exec(`INSERT INTO contact_companies (contact_id, company_id, is_primary, source) SELECT id, 'z', true, 'api' FROM contacts`)
	h.exec(`INSERT INTO contact_companies (contact_id, company_id, is_primary, source) SELECT id, 'b', false, 'api' FROM contacts WHERE email = 'primary@x.io'`)
	h.exec(`INSERT INTO companies (id, name) SELECT 'cap' || g, 'Cap ' || g FROM generate_series(1, 50) g`)
	h.exec(`INSERT INTO contact_companies (contact_id, company_id, is_primary, source)
		SELECT c.id, 'cap' || g, false, 'api' FROM contacts c, generate_series(1, 49) g WHERE c.email = 'cap@x.io'`)
	status, body := h.post("/api/companies.delete", map[string]any{"id": "z"})
	require.Equal(t, http.StatusOK, status, body)
	h.exec(`DELETE FROM webhook_deliveries`)
	h.exec(`DELETE FROM contact_timeline`)

	primaries := func(email string) []string {
		rows, err := h.db.Query(`SELECT cc.company_id FROM contact_companies cc JOIN contacts c ON c.id = cc.contact_id WHERE c.email = $1 AND cc.is_primary`, email)
		require.NoError(t, err)
		defer func() { _ = rows.Close() }()
		var out []string
		for rows.Next() {
			var id string
			require.NoError(t, rows.Scan(&id))
			out = append(out, id)
		}
		return out
	}
	noEventOnZ := func() {
		t.Helper()
		assert.Zero(t, h.count(`SELECT count(*) FROM contact_timeline WHERE entity_type = 'contact_company' AND entity_id = 'z'`), "no timeline entry for Z")
		assert.Zero(t, h.count(`SELECT count(*) FROM webhook_deliveries WHERE payload->'company'->>'id' = 'z'`), "no webhook for Z")
	}

	t.Run("link with set_primary", func(t *testing.T) {
		status, body := h.post("/api/companies.link", map[string]any{"company_id": "b", "contacts": []any{map[string]any{"email": "link@x.io"}}, "set_primary": true})
		require.Equal(t, http.StatusOK, status, body)
		assert.Equal(t, []string{"linked"}, resultStatuses(t, body))
		assert.Equal(t, []string{"b"}, primaries("link@x.io"))
		noEventOnZ()
	})

	t.Run("import with a first visible link", func(t *testing.T) {
		status, body := h.post("/api/contacts.import", map[string]any{"contacts": []map[string]any{
			{"email": "import@x.io", "companies": []any{map[string]any{"company_id": "c"}}},
		}})
		require.Equal(t, http.StatusOK, status, body)
		for _, op := range body["operations"].([]any) {
			assert.NotEqual(t, "error", op.(map[string]any)["action"], op)
		}
		assert.Equal(t, map[string]string{"Z": "api", "C": "import,primary"}, h.linkedCompanies("import@x.io"))
		noEventOnZ()
	})

	t.Run("setPrimary", func(t *testing.T) {
		status, body := h.post("/api/companies.setPrimary", map[string]any{"company_id": "b", "email": "primary@x.io"})
		require.Equal(t, http.StatusOK, status, body)
		assert.Equal(t, []string{"b"}, primaries("primary@x.io"))
		noEventOnZ()
	})

	t.Run("contacts.upsert of a field alone", func(t *testing.T) {
		status, body := h.post("/api/contacts.upsert", map[string]any{"contact": map[string]any{"email": "field@x.io", "first_name": "Field"}})
		require.Equal(t, http.StatusOK, status, body)
		assert.Equal(t, []string{"z"}, primaries("field@x.io"), "the links are not touched")
		noEventOnZ()
	})

	t.Run("a link to a company being deleted is not counted in the cap", func(t *testing.T) {
		status, body := h.post("/api/companies.link", map[string]any{"company_id": "cap50", "contacts": []any{map[string]any{"email": "cap@x.io"}}})
		require.Equal(t, http.StatusOK, status, body)
		assert.Equal(t, []string{"linked"}, resultStatuses(t, body), "the fiftieth visible link")
		status, body = h.post("/api/companies.link", map[string]any{"company_id": "b", "contacts": []any{map[string]any{"email": "cap@x.io"}}})
		require.Equal(t, http.StatusOK, status, body)
		assert.Equal(t, []string{"too_many_companies"}, resultStatuses(t, body))
		noEventOnZ()
	})

	assert.Zero(t, h.count(`SELECT count(*) FROM (SELECT contact_id FROM contact_companies WHERE is_primary GROUP BY contact_id HAVING count(*) > 1) x`), "one explicit primary at most")
}

// setPrimary(B) demotes the explicit primary Z. Marked before, Z's demotion is silent;
// marked after, the mark waits for the link transaction, stopped inside its commit, and Z's
// event is visible before the mark is.
func TestSetPrimaryDuringCompanyDeleteMarkKeepsNoEventForHiddenCompany(t *testing.T) {
	fixture := newCompanyDeleteRaceSuite(t)
	setup := func(t *testing.T) (companyDeleteRaceFixture, string, string, string) {
		f := fixture(t)
		f.subscribe(t, "events", "company.link_updated", "company.deleted")
		ada := f.contact(t, "ada@example.test")
		b := f.company(t, &domain.Company{Name: "B"})
		z := f.company(t, &domain.Company{Name: "Z"})
		f.linkSQL(t, ada, z, true)
		f.linkSQL(t, ada, b, false)
		_, err := f.db.Exec(`DELETE FROM contact_timeline; DELETE FROM webhook_deliveries`)
		require.NoError(t, err)
		return f, ada, b, z
	}
	timelineFor := func(f companyDeleteRaceFixture, companyID string) int {
		return f.count(t, `SELECT count(*) FROM contact_timeline WHERE entity_type = 'contact_company' AND entity_id = $1`, companyID)
	}

	t.Run("mark committed before: the demotion of Z is silent", func(t *testing.T) {
		f, ada, b, z := setup(t)
		f.mark(t, z)
		res, err := f.write(domain.ContactLinkOperationSetPrimary, ada, entry(b))
		require.NoError(t, err)
		assert.Equal(t, domain.ContactLinkStatusUpdated, res.Status)
		links := f.links(t, ada)
		assert.False(t, links[z].IsPrimary, "Z's explicit flag is taken off")
		assert.True(t, links[b].IsPrimary)
		assert.Zero(t, timelineFor(f, z))
		assert.Equal(t, 1, timelineFor(f, b))
		assert.Equal(t, []string{"company.deleted"}, f.companyEvents(t, "events", z))
		assert.Equal(t, []string{"company.link_updated"}, f.companyEvents(t, "events", b))
	})

	t.Run("mark after: it waits for the link transaction, whose event of Z comes first", func(t *testing.T) {
		f, ada, b, z := setup(t)
		_, err := f.db.Exec(`CREATE FUNCTION hold_link_commit() RETURNS trigger AS $$
			BEGIN PERFORM pg_advisory_xact_lock_shared(73103); RETURN NULL; END; $$ LANGUAGE plpgsql`)
		require.NoError(t, err)
		_, err = f.db.Exec(`CREATE CONSTRAINT TRIGGER hold_link_commit AFTER INSERT ON contact_timeline DEFERRABLE INITIALLY DEFERRED
			FOR EACH ROW WHEN (NEW.entity_type = 'contact_company') EXECUTE FUNCTION hold_link_commit()`)
		require.NoError(t, err)
		t.Cleanup(func() { _, _ = f.db.Exec(`DROP TRIGGER IF EXISTS hold_link_commit ON contact_timeline`) })
		gate := holdAdvisoryLock(t, f.db, 73103)

		written := make(chan error, 1)
		go func() {
			_, err := f.write(domain.ContactLinkOperationSetPrimary, ada, entry(b))
			written <- err
		}()
		linkPID := waitForAdvisoryWaiter(t, f.db, 73103)

		var zEventsAtMark int
		marked := make(chan error, 1)
		go func() {
			_, err := f.repo.MarkCompanyDeleting(context.Background(), f.ws, z)
			zEventsAtMark = timelineFor(f, z)
			marked <- err
		}()
		markPID := waitForLockWaiter(t, f.db, "FROM companies WHERE id = $1 FOR UPDATE")
		assert.Contains(t, blockingPIDs(t, f.db, markPID), linkPID, "the mark waits for the link transaction in its commit")
		gate.release()

		require.NoError(t, <-written)
		require.NoError(t, <-marked)
		assert.Equal(t, 1, zEventsAtMark, "Z's event was visible when the mark committed")
		links := f.links(t, ada)
		assert.False(t, links[z].IsPrimary)
		assert.True(t, links[b].IsPrimary)
		assert.Equal(t, 1, timelineFor(f, b))
		assert.Equal(t, []string{"company.link_updated", "company.deleted"}, f.companyEvents(t, "events", z))
		assert.Equal(t, []string{"company.link_updated"}, f.companyEvents(t, "events", b))
	})
}

// ---------------------------------------------------------------------------------------
// The deletion through the scheduler, with a failed save of the task's state.

// The segment queue task runs the deletion one attempt per run (a max_runtime of 6 s leaves
// time for the attempt before the first batch only). The save of the task's state after the
// first run fails, in the system database, once that run's batch is committed in the
// workspace: the task stays running until its lease expires, then the next runs resume from
// the worker's cursor and end the deletion, with one company.deleted.
func TestCompanyBackgroundTaskStateSaveFailureResumes(t *testing.T) {
	modes := []struct {
		name string
		cron bool
		new  func(t *testing.T) *testutil.IntegrationTestSuite
	}{
		{"in-process scheduler", false, func(t *testing.T) *testutil.IntegrationTestSuite {
			return testutil.NewIntegrationTestSuiteWithDirectScheduler(t, func(cfg *config.Config) testutil.AppInterface { return app.NewApp(cfg) })
		}},
		{"external cron", true, func(t *testing.T) *testutil.IntegrationTestSuite {
			return testutil.NewIntegrationTestSuite(t, func(cfg *config.Config) testutil.AppInterface { return app.NewApp(cfg) })
		}},
	}
	for _, mode := range modes {
		t.Run(mode.name, func(t *testing.T) {
			testutil.SkipIfShort(t)
			testutil.SetupTestEnvironment()
			t.Cleanup(testutil.CleanupTestEnvironment)
			suite := mode.new(t)
			t.Cleanup(func() { suite.Cleanup() })
			systemDB := suite.DBManager.GetDB()
			wsRepo := suite.ServerManager.GetApp().GetWorkspaceRepository()
			ws, err := suite.DataFactory.CreateWorkspace()
			require.NoError(t, err)
			db, err := suite.DataFactory.GetWorkspaceDB(ws.ID)
			require.NoError(t, err)
			f := companyBackgroundFixture{companyRepoFixture: companyRepoFixture{repo: repository.NewCompanyRepository(wsRepo), ws: ws.ID, db: db}}
			f.subscribe(t, "events", "company.deleted", "company.unlinked")
			z := f.company(t, &domain.Company{Name: "Z"})
			total := 2*domain.CompanyDeleteBatchSize + 3
			f.linkMany(t, z, total, "z")
			links := func() int { return f.count(t, `SELECT count(*) FROM contact_companies WHERE company_id = $1`, z) }

			var taskID string
			_, err = systemDB.Exec(`CREATE SEQUENCE IF NOT EXISTS test_task_save_failures`)
			require.NoError(t, err)
			_, err = systemDB.Exec(`CREATE OR REPLACE FUNCTION fail_first_task_save() RETURNS trigger AS $$
				BEGIN
					IF NEW.id::text = TG_ARGV[0] AND OLD.status = 'running' AND NEW.status = 'pending' AND nextval('test_task_save_failures') = 1 THEN
						RAISE EXCEPTION 'injected failure of the task state save';
					END IF;
					RETURN NEW;
				END; $$ LANGUAGE plpgsql`)
			require.NoError(t, err)
			t.Cleanup(func() {
				_, _ = systemDB.Exec(`DROP TRIGGER IF EXISTS fail_first_task_save ON tasks`)
				_, _ = systemDB.Exec(`DROP SEQUENCE IF EXISTS test_task_save_failures`)
			})

			f.markDeleting(t, z)
			require.NoError(t, suite.DataFactory.EnsurePermanentTask(ws.ID, domain.TaskTypeProcessContactSegmentQueue))
			require.NoError(t, systemDB.QueryRow(`SELECT id FROM tasks WHERE workspace_id = $1 AND type = $2`, ws.ID, domain.TaskTypeProcessContactSegmentQueue).Scan(&taskID))
			_, err = systemDB.Exec(`CREATE TRIGGER fail_first_task_save BEFORE UPDATE ON tasks FOR EACH ROW EXECUTE FUNCTION fail_first_task_save('` + taskID + `')`)
			require.NoError(t, err)
			_, err = systemDB.Exec(`UPDATE tasks SET max_runtime = 6, next_run_after = NOW() WHERE id = $1`, taskID)
			require.NoError(t, err)

			failed := func() bool {
				var calls int64
				var called bool
				require.NoError(t, systemDB.QueryRow(`SELECT last_value, is_called FROM test_task_save_failures`).Scan(&calls, &called))
				return called
			}
			leaseExpired := false
			linksAtFailure := -1
			deadline := time.Now().Add(150 * time.Second)
			for f.count(t, `SELECT count(*) FROM companies WHERE id = $1`, z) == 1 {
				require.True(t, time.Now().Before(deadline), "the deletion did not finish; links left: %d", links())
				if mode.cron {
					resp, err := suite.APIClient.ExecutePendingTasks(10)
					require.NoError(t, err)
					_ = resp.Body.Close()
				}
				time.Sleep(300 * time.Millisecond)
				if !leaseExpired && failed() {
					// The run whose save failed has returned once the failure is recorded; its
					// task stays running until the lease expires, which the test brings forward.
					var status string
					require.NoError(t, systemDB.QueryRow(`SELECT status FROM tasks WHERE id = $1`, taskID).Scan(&status))
					require.Equal(t, string(domain.TaskStatusRunning), status, "the failed save left the task running")
					linksAtFailure = links()
					_, err := systemDB.Exec(`UPDATE tasks SET timeout_after = NOW() - INTERVAL '1 second' WHERE id = $1`, taskID)
					require.NoError(t, err)
					leaseExpired = true
				}
			}
			require.True(t, leaseExpired, "the save failed once")
			assert.Equal(t, total-domain.CompanyDeleteBatchSize, linksAtFailure, "the first run's batch stayed committed")
			assert.Zero(t, links())
			assert.Equal(t, []string{"company.deleted"}, kinds(f.deliveries(t, "events")), "one company.deleted")
		})
	}
}
