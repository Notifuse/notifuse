//go:build integration
// +build integration

package integration

import (
	"context"
	"database/sql"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/repository"
)

// ---------------------------------------------------------------------------------------
// A link that names a company by its external_id and by its domain, while both move to
// another company.

// aliasWorld holds two companies, P and Q. Both aliases of the link, the external_id crm-x and
// the domain xcorp.io, start on P.
type aliasWorld struct {
	f    companyRepoFixture
	p, q string
}

func newAliasWorld(t *testing.T, fixture func(t *testing.T) companyRepoFixture) aliasWorld {
	t.Helper()
	w := aliasWorld{f: fixture(t)}
	w.p = w.f.company(t, &domain.Company{Name: "P", ExternalID: ns("crm-x"), Domains: []string{"xcorp.io"}})
	w.q = w.f.company(t, &domain.Company{Name: "Q", ExternalID: ns("crm-q"), Domains: []string{"qcorp.io"}})
	return w
}

// sqlExecer is a transaction or a database.
type sqlExecer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// move gives crm-x and xcorp.io to company to, and the spare external_id to company from, in
// three statements of the caller's transaction.
func (w aliasWorld) move(ex sqlExecer, from, spare, to string) error {
	ctx := context.Background()
	if _, err := ex.ExecContext(ctx, `UPDATE companies SET external_id = $2 WHERE id = $1`, from, spare); err != nil {
		return err
	}
	if _, err := ex.ExecContext(ctx, `UPDATE companies SET external_id = 'crm-x' WHERE id = $1`, to); err != nil {
		return err
	}
	_, err := ex.ExecContext(ctx, `UPDATE company_domains SET company_id = $1, is_primary = false WHERE domain = 'xcorp.io'`, to)
	return err
}

func (w aliasWorld) toQ(ex sqlExecer) error { return w.move(ex, w.p, "crm-p", w.q) }
func (w aliasWorld) toP(ex sqlExecer) error { return w.move(ex, w.q, "crm-q", w.p) }

// commit runs a move in its own transaction.
func (w aliasWorld) commit(move func(sqlExecer) error) error {
	tx, err := w.f.db.Begin()
	if err != nil {
		return err
	}
	if err := move(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// aliasTable is a table the alias resolution reads, and the text of the query that reads it.
type aliasTable struct {
	name  string
	query string
}

// The two tables the alias resolution reads. Locking either one makes the read wait before it
// has read the other.
var aliasTables = []aliasTable{
	{name: "company_domains", query: "FROM company_domains d WHERE d.domain = ANY"},
	{name: "companies", query: "FROM companies c WHERE c.external_id = ANY"},
}

// tableLock is a transaction of the test that holds a table in ACCESS EXCLUSIVE mode, on its
// own connection, so that its backend is known.
type tableLock struct {
	conn  *sql.Conn
	tx    *sql.Tx
	pid   int
	table aliasTable
}

func lockAliasTable(t *testing.T, db *sql.DB, table aliasTable) *tableLock {
	t.Helper()
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	require.NoError(t, err)
	l := &tableLock{conn: conn, table: table}
	t.Cleanup(func() {
		_ = l.tx.Rollback()
		_ = conn.Close()
	})
	l.tx, err = conn.BeginTx(ctx, nil)
	require.NoError(t, err)
	require.NoError(t, l.tx.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&l.pid))
	_, err = l.tx.ExecContext(ctx, `LOCK TABLE `+table.name+` IN ACCESS EXCLUSIVE MODE`)
	require.NoError(t, err)
	return l
}

// readWaits reports whether a backend reading the locked table for the alias resolution waits
// on it, in pg_locks, blocked by the test's transaction.
func (l *tableLock) readWaits(db *sql.DB) bool {
	var n int
	err := db.QueryRow(`SELECT count(*) FROM pg_locks w
		JOIN pg_stat_activity a ON a.pid = w.pid
		WHERE NOT w.granted AND w.locktype = 'relation' AND w.relation = $1::regclass
		  AND $2 = ANY(pg_blocking_pids(w.pid))
		  AND strpos(a.query, $3) > 0`, l.table.name, l.pid, l.table.query).Scan(&n)
	return err == nil && n > 0
}

// aliasReadCounter counts the attempts of the contact's link writes and their alias reads.
type aliasReadCounter struct {
	attempt atomic.Int32 // the attempt running
	reads   atomic.Int32 // alias reads, every attempt
}

// countAliasReads installs the hooks that count the attempts and the alias reads of the
// contact's link writes; onRead runs after each read, with the attempt and the read number.
func countAliasReads(t *testing.T, contactID string, onRead func(attempt, read int)) *aliasReadCounter {
	t.Helper()
	c := &aliasReadCounter{}
	c.attempt.Store(1)
	repository.SetContactLinksBeforeRetryHook(func(_ context.Context, attempt int) { c.attempt.Store(int32(attempt)) })
	repository.SetContactLinksAfterAliasReadHook(func(_ context.Context, id string, read int) {
		if id != contactID {
			return
		}
		c.reads.Add(1)
		if onRead != nil {
			onRead(int(c.attempt.Load()), read)
		}
	})
	t.Cleanup(func() {
		repository.SetContactLinksBeforeRetryHook(nil)
		repository.SetContactLinksAfterAliasReadHook(nil)
	})
	return c
}

var aliasEntries = []domain.ContactCompanyEntry{
	{Company: domain.CompanyRef{ExternalID: "crm-x"}},
	{Company: domain.CompanyRef{Domain: "xcorp.io"}},
}

// TestLinkAliasMovedDuringOneReadKeepsOneSnapshot moves both aliases of a link from P to Q
// while the link's read of them waits on the lock of one of the two tables it reads
// (company_domains, then companies, in turn). The read takes its snapshot once it
// has its locks, so it sees both aliases on Q, or both on P: never the external_id on one
// company and the domain on the other.
func TestLinkAliasMovedDuringOneReadKeepsOneSnapshot(t *testing.T) {
	races, fixture := newLinkRaces(t)

	for _, table := range aliasTables {
		t.Run(table.name+" locked: the first read waits for the move, one attempt, linked to Q alone", func(t *testing.T) {
			w := newAliasWorld(t, fixture)
			ada := w.f.contact(t, "ada@example.test")
			counter := countAliasReads(t, ada, nil)

			lock := lockAliasTable(t, w.f.db, table)
			link := goLink(func() (domain.ContactLinkResult, error) {
				return races.write(w.f, domain.ContactLinkOperationLink, domain.ContactDesignation{ContactID: ada}, aliasEntries...)
			})
			require.Eventually(t, func() bool { return lock.readWaits(w.f.db) }, 10*time.Second, 20*time.Millisecond,
				"the link's alias read waits on %s, blocked by the test's transaction", table.name)
			assert.Zero(t, counter.reads.Load(), "no alias read finished before the move")

			require.NoError(t, w.toQ(lock.tx))
			require.NoError(t, lock.tx.Commit())

			res, err := link.wait(t)
			require.NoError(t, err)
			assert.Equal(t, domain.ContactLinkStatusLinked, res.Status)
			assert.Equal(t, int32(1), counter.attempt.Load(), "both reads of the first attempt agree: no attempt started again")
			assert.Equal(t, int32(2), counter.reads.Load())
			got := w.f.links(t, ada)
			assert.Equal(t, []string{w.q}, keys(got), "both aliases read on Q: the contact is linked to Q alone")
			assert.True(t, got[w.q].IsPrimary)
		})

		t.Run(table.name+" locked: the read of the last attempt waits for the move, linked to Q alone, no conflict", func(t *testing.T) {
			w := newAliasWorld(t, fixture)
			ada := w.f.contact(t, "ada@example.test")

			// Attempts 1 and 2 start again: the aliases move to Q after the first read of
			// attempt 1, and back to P after the first read of attempt 2. Before attempt 3, the
			// last, the test locks the table; once attempt 3's first read waits on it, the
			// aliases move to Q in the test's transaction, which commits.
			var moverDone sync.WaitGroup
			var waited atomic.Bool
			var moveMu sync.Mutex
			var moveErrs []error
			record := func(err error) {
				if err != nil {
					moveMu.Lock()
					moveErrs = append(moveErrs, err)
					moveMu.Unlock()
				}
			}
			counter := countAliasReads(t, ada, func(attempt, read int) {
				if read != 1 {
					return
				}
				switch attempt {
				case 1:
					record(w.commit(w.toQ))
				case 2:
					record(w.commit(w.toP))
				}
			})
			repository.SetContactLinksBeforeRetryHook(func(_ context.Context, attempt int) {
				counter.attempt.Store(int32(attempt))
				if attempt != 3 {
					return
				}
				// The transaction of attempt 2 has ended: the lock is granted at once.
				lock := lockAliasTable(t, w.f.db, table)
				moverDone.Add(1)
				go func() {
					defer moverDone.Done()
					deadline := time.Now().Add(10 * time.Second)
					for time.Now().Before(deadline) && !lock.readWaits(w.f.db) {
						time.Sleep(20 * time.Millisecond)
					}
					waited.Store(lock.readWaits(w.f.db))
					record(w.toQ(lock.tx))
					record(lock.tx.Commit())
				}()
			})

			res, err := races.write(w.f, domain.ContactLinkOperationLink, domain.ContactDesignation{ContactID: ada}, aliasEntries...)
			moverDone.Wait()
			require.Empty(t, moveErrs)
			require.True(t, waited.Load(), "the last attempt's alias read waited on %s, blocked by the test's transaction", table.name)
			require.NoError(t, err, "the last attempt read both aliases from one snapshot")
			assert.Equal(t, domain.ContactLinkStatusLinked, res.Status)
			assert.Equal(t, int32(3), counter.attempt.Load())
			assert.Equal(t, int32(6), counter.reads.Load(), "three attempts, two reads each")
			assert.Equal(t, []string{w.q}, keys(w.f.links(t, ada)), "both aliases read on Q: the contact is linked to Q alone")
		})
	}
}

// ---------------------------------------------------------------------------------------
// A company deletion batch while the retention purge erases one of its contacts.

// TestCompanyDeleteBatchDuringPurgeQueuesOnlyDeletedLinks lets the retention purge erase a
// contact once a deletion batch has read the company's links and before it locks their
// contacts. The batch queues for their segments only the contacts whose link it really
// removed.
func TestCompanyDeleteBatchDuringPurgeQueuesOnlyDeletedLinks(t *testing.T) {
	fixture := newCompanyDeleteRaceSuite(t)
	f := fixture(t)
	z := f.company(t, &domain.Company{Name: "Z"})
	const purgedID, keptA, keptB = "10000000-0000-4000-8000-000000000000", "20000000-0000-4000-8000-000000000000", "30000000-0000-4000-8000-000000000000"
	f.contactWithID(t, purgedID, "gone@example.test")
	f.contactWithID(t, keptA, "ann@example.test")
	f.contactWithID(t, keptB, "bob@example.test")
	for _, id := range []string{purgedID, keptA, keptB} {
		f.linkSQL(t, id, z, false)
	}
	f.expire(t, purgedID)
	f.mark(t, z)

	// The purge runs, and commits, while the batch is stopped between its read of the links
	// and the lock of their contacts. The queue is emptied once the purge has committed, so
	// that every row found afterwards comes from the batch.
	var reached atomic.Bool
	var batchRead []string
	var purged []string
	var purgeErr error
	var queuedByPurge int
	repository.SetCompanyDeletionAfterLinkReadHook(func(_ context.Context, companyID string, contactIDs []string) {
		if companyID != z || !reached.CompareAndSwap(false, true) {
			return
		}
		batchRead = append([]string(nil), contactIDs...)
		done := make(chan struct{})
		go func() {
			defer close(done)
			purged, purgeErr = f.purge(purgedID)
		}()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			purgeErr = assert.AnError
			return
		}
		_ = f.db.QueryRow(`SELECT count(*) FROM contact_segment_queue`).Scan(&queuedByPurge)
		_, _ = f.db.Exec(`DELETE FROM contact_segment_queue`)
	})
	t.Cleanup(func() { repository.SetCompanyDeletionAfterLinkReadHook(nil) })

	_, err := f.db.Exec(`DELETE FROM contact_segment_queue`)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	got, err := f.bg.RunCompanyDeletionAttempt(ctx, f.ws, nil, nil, 20*time.Second)
	require.NoError(t, err)

	require.True(t, reached.Load(), "the batch stopped between its read of the links and the lock of their contacts")
	require.NoError(t, purgeErr, "the purge finished while the batch was stopped")
	sort.Strings(batchRead)
	assert.Equal(t, []string{purgedID, keptA, keptB}, batchRead, "the batch read the purged contact's link")
	assert.Equal(t, []string{purgedID}, purged)
	assert.False(t, f.contactExists(t, purgedID))
	t.Logf("queue rows written by the purge itself: %d", queuedByPurge)

	assert.Equal(t, domain.CompanyBackgroundDone, got.Outcome)
	assert.Equal(t, 2, got.LinksRemoved, "the purge removed the third link, not the batch")
	var queued []string
	rows, err := f.db.Query(`SELECT contact_id::text FROM contact_segment_queue ORDER BY contact_id`)
	require.NoError(t, err)
	for rows.Next() {
		var id string
		require.NoError(t, rows.Scan(&id))
		queued = append(queued, id)
	}
	require.NoError(t, rows.Close())
	assert.Equal(t, []string{keptA, keptB}, queued, "the contacts whose link the batch removed are queued, the purged one is not")

	// The deletion finishes: the company's row goes, the other contacts stay, unlinked.
	f.runDeletion(t, z)
	assert.Zero(t, f.count(t, `SELECT count(*) FROM contact_companies`))
	assert.True(t, f.contactExists(t, keptA))
	assert.True(t, f.contactExists(t, keptB))
	assert.Zero(t, f.count(t, `SELECT count(*) FROM contact_segment_queue WHERE contact_id = $1::uuid`, purgedID),
		"the purged contact is never queued again")
}
