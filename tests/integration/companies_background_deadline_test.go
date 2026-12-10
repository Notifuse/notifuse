//go:build integration
// +build integration

package integration

import (
	"context"
	"database/sql"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/repository"
	"github.com/Notifuse/notifuse/internal/service"
)

// ---------------------------------------------------------------------------------------
// Fixture: a workspace, its connection settings, and contacts whose ids set the order in
// which a batch takes them.

type deadlineFixture struct {
	companyBackgroundFixture
	wsRepo domain.WorkspaceRepository
	dbCfg  struct {
		host, user, password, name, sslMode string
		port                                int
	}
}

func newCompanyDeadlineSuite(t *testing.T) func(t *testing.T) deadlineFixture {
	suite, fixture := newCompanyRepoSuite(t)
	wsRepo := suite.ServerManager.GetApp().GetWorkspaceRepository()
	bg := repository.NewCompanyBackgroundRepository(wsRepo)
	cfg := suite.DBManager.GetConfig()
	return func(t *testing.T) deadlineFixture {
		f := deadlineFixture{companyBackgroundFixture: companyBackgroundFixture{companyRepoFixture: fixture(t), bg: bg}, wsRepo: wsRepo}
		f.dbCfg.host, f.dbCfg.port, f.dbCfg.user, f.dbCfg.password, f.dbCfg.sslMode = cfg.Host, cfg.Port, cfg.User, cfg.Password, cfg.SSLMode
		if f.dbCfg.sslMode == "" {
			f.dbCfg.sslMode = "disable"
		}
		require.NoError(t, f.db.QueryRow(`SELECT current_database()`).Scan(&f.dbCfg.name))
		return f
	}
}

// open opens a pool of one connection to the workspace database through host:port.
func (f deadlineFixture) open(t *testing.T, host string, port int) *sql.DB {
	t.Helper()
	db, err := sql.Open("postgres", fmt.Sprintf("host=%s port=%d user=%s password=%s dbname=%s sslmode=%s",
		host, port, f.dbCfg.user, f.dbCfg.password, f.dbCfg.name, f.dbCfg.sslMode))
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.Ping())
	return db
}

// orderedContacts creates n contacts whose ids sort in creation order, linked to the
// company, and clears the queue rows their creation added.
func (f deadlineFixture) orderedContacts(t *testing.T, companyID string, n int) []string {
	t.Helper()
	ids := make([]string, n)
	for i := range ids {
		ids[i] = fmt.Sprintf("00000000-0000-4000-8000-%012d", i+1)
		_, err := f.db.Exec(`INSERT INTO contacts (id, email) VALUES ($1::uuid, $2)`, ids[i], fmt.Sprintf("c%d@example.test", i+1))
		require.NoError(t, err)
		_, err = f.db.Exec(`INSERT INTO contact_companies (contact_id, company_id, is_primary, source) VALUES ($1::uuid, $2, true, 'api')`, ids[i], companyID)
		require.NoError(t, err)
	}
	_, err := f.db.Exec(`DELETE FROM contact_segment_queue`)
	require.NoError(t, err)
	return ids
}

// queueState returns each queued contact with when it was queued.
func (f deadlineFixture) queueState(t *testing.T) map[string]time.Time {
	t.Helper()
	rows, err := f.db.Query(`SELECT contact_id::text, queued_at FROM contact_segment_queue`)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	out := map[string]time.Time{}
	for rows.Next() {
		var id string
		var at time.Time
		require.NoError(t, rows.Scan(&id, &at))
		out[id] = at
	}
	require.NoError(t, rows.Err())
	return out
}

func (f deadlineFixture) deletingAt(t *testing.T, companyID string) time.Time {
	t.Helper()
	var at time.Time
	require.NoError(t, f.db.QueryRow(`SELECT deleting_at FROM companies WHERE id = $1`, companyID).Scan(&at))
	return at
}

// holder is a transaction of the test that holds one row.
type holder struct {
	tx  *sql.Tx
	pid int
}

func (f deadlineFixture) hold(t *testing.T, query string, args ...any) *holder {
	t.Helper()
	tx, err := f.db.Begin()
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback() })
	h := &holder{tx: tx}
	require.NoError(t, tx.QueryRow(`SELECT pg_backend_pid()`).Scan(&h.pid))
	_, err = tx.Exec(query, args...)
	require.NoError(t, err)
	return h
}

// waiterBlockedBy returns the pid of a backend that waits on a lock the holder pid holds,
// or 0.
func waiterBlockedBy(db *sql.DB, pid int) int {
	var waiter int
	if err := db.QueryRow(`SELECT pid FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'
		AND $1 = ANY(pg_blocking_pids(pid)) LIMIT 1`, pid).Scan(&waiter); err != nil {
		return 0
	}
	return waiter
}

// heldLocks counts the locks on rows, tuples and transactions the backend holds or waits on.
func heldLocks(t *testing.T, db *sql.DB, pid int) int {
	t.Helper()
	var n int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM pg_locks WHERE pid = $1 AND locktype IN ('relation', 'tuple', 'transactionid')`, pid).Scan(&n))
	return n
}

// fixedConnectionRepo gives the background repository a pool of the test's choosing for the
// workspace, and the real repository for everything else.
type fixedConnectionRepo struct {
	domain.WorkspaceRepository
	db *sql.DB
}

func (r fixedConnectionRepo) GetConnection(ctx context.Context, workspaceID string) (*sql.DB, error) {
	return r.db, nil
}

// ---------------------------------------------------------------------------------------
// The deadline of an attempt bounds the whole transaction, whatever the number of waits.

// TestCompanyDeleteBatchDuringSuccessiveLockWaitsKeepsDeadline: two contacts and two queue
// rows of a deletion batch are each held by a transaction of the test, released after the batch
// has waited on it 0.7 s for a contact and 0.9 s for a queue row (or at once if the attempt
// ended). Waits that each stay under a second, and under two per statement, add up past the
// attempt's deadline (2 s) during the third one, on the first queue row: the attempt is cancelled at its deadline, its locks are gone within 2.5 s of their
// taking, and it changed nothing; the next attempts, once the rows are free, finish the
// deletion.
func TestCompanyDeleteBatchDuringSuccessiveLockWaitsKeepsDeadline(t *testing.T) {
	const (
		attemptTimeout = service.DefaultCompanyBackgroundAttemptTimeout
		contactWait    = 700 * time.Millisecond
		queueRowWait   = 900 * time.Millisecond
		bound          = 2500 * time.Millisecond
	)
	fixture := newCompanyDeadlineSuite(t)
	f := fixture(t)
	z := f.company(t, &domain.Company{Name: "Z"})
	c := f.orderedContacts(t, z, 4)
	queuedBefore := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	for _, id := range c[2:] {
		_, err := f.db.Exec(`INSERT INTO contact_segment_queue (contact_id, queued_at) VALUES ($1::uuid, $2)`, id, queuedBefore)
		require.NoError(t, err)
	}
	f.markDeleting(t, z)
	markedAt := f.deletingAt(t, z)

	// The batch takes its contacts in id order, then their queue rows in the same order.
	holders := []*holder{
		f.hold(t, `SELECT id FROM contacts WHERE id = $1::uuid FOR UPDATE`, c[0]),
		f.hold(t, `SELECT id FROM contacts WHERE id = $1::uuid FOR UPDATE`, c[1]),
		f.hold(t, `SELECT contact_id FROM contact_segment_queue WHERE contact_id = $1::uuid FOR UPDATE`, c[2]),
		f.hold(t, `SELECT contact_id FROM contact_segment_queue WHERE contact_id = $1::uuid FOR UPDATE`, c[3]),
	}

	log := newTimedLogger()
	worker := service.NewCompanyBackgroundWorker(f.bg, log, attemptTimeout)
	pass := worker.NewPass(f.ws)
	type result struct {
		outcome domain.CompanyBackgroundOutcome
		at      time.Time
	}
	done := make(chan result, 1)
	started := time.Now()
	go func() {
		outcome := worker.Attempt(context.Background(), pass, time.Now().Add(time.Minute))
		done <- result{outcome, time.Now()}
	}()

	// Release each holder once the batch has waited on it for its duration, or as soon as the
	// attempt has ended.
	waitFor := []time.Duration{contactWait, contactWait, queueRowWait, queueRowWait}
	var got result
	finished := false
	waits := 0
	batchPID := 0
	for i, h := range holders {
		var waiter int
		for waiter == 0 && !finished {
			select {
			case got = <-done:
				finished = true
			case <-time.After(5 * time.Millisecond):
				waiter = waiterBlockedBy(f.db, h.pid)
			}
		}
		if finished {
			break
		}
		if batchPID == 0 {
			batchPID = waiter
		}
		assert.Equal(t, batchPID, waiter, "the same transaction waits in turn")
		waits++
		select {
		case got = <-done:
			finished = true
		case <-time.After(waitFor[i]):
		}
		require.NoError(t, h.tx.Rollback())
		if finished {
			break
		}
	}
	if !finished {
		got = <-done
	}
	locksAt := time.Now()
	locks := heldLocks(t, f.db, batchPID)

	elapsed := got.at.Sub(started)
	t.Logf("waits: %d, attempt returned after %v", waits, elapsed)
	assert.Equal(t, 3, waits, "the batch waited on both contacts, then on a queue row, where its deadline fell")
	assert.Equal(t, domain.CompanyBackgroundAbandoned, got.outcome, "cancelled at its deadline")
	assert.GreaterOrEqual(t, elapsed, attemptTimeout-50*time.Millisecond, "the waits ran up to the deadline")
	assert.Less(t, elapsed, bound, "the deadline ends the transaction, whatever the number of waits")
	assert.Less(t, locksAt.Sub(started), bound)
	assert.Zero(t, locks, "the batch's locks left pg_locks")
	entries := log.abandons(z)
	if assert.Len(t, entries, 1) {
		assert.Equal(t, "deadline", entries[0].fields["cause"])
	}

	// Nothing changed: links, queue, and the company's mark.
	for _, h := range holders {
		_ = h.tx.Rollback()
	}
	assert.Equal(t, 4, f.count(t, `SELECT count(*) FROM contact_companies WHERE company_id = $1`, z))
	queue := f.queueState(t)
	assert.Len(t, queue, 2, "no contact was queued")
	for _, id := range c[2:] {
		assert.True(t, queue[id].Equal(queuedBefore), "queue row of %s untouched", id)
	}
	assert.True(t, markedAt.Equal(f.deletingAt(t, z)), "the company's mark is unchanged")

	// Then resumed to the end, in a later pass.
	for i := 0; i < 4 && f.count(t, `SELECT count(*) FROM companies WHERE id = $1`, z) == 1; i++ {
		assert.Equal(t, domain.CompanyBackgroundDone, worker.Attempt(context.Background(), worker.NewPass(f.ws), time.Now().Add(time.Minute)))
	}
	assert.Zero(t, f.count(t, `SELECT count(*) FROM companies WHERE id = $1`, z), "the deletion finished")
	assert.Zero(t, f.count(t, `SELECT count(*) FROM contact_companies`))
	queue = f.queueState(t)
	assert.Len(t, queue, 4, "every contact whose link was removed is queued")
	for _, id := range c {
		assert.True(t, queue[id].After(queuedBefore), "contact %s queued by the batch", id)
	}
}

// TestCompanyDeleteBatchAfterCommitKeepsSessionStatementTimeout: the server-side statement
// timeout of a background transaction is local to it. On a pool of one connection whose
// session has its own statement_timeout, after a batch, an end step, an empty attempt and a
// statement ended by the server-side timeout, the same connection shows the session's value.
func TestCompanyDeleteBatchAfterCommitKeepsSessionStatementTimeout(t *testing.T) {
	fixture := newCompanyDeadlineSuite(t)
	f := fixture(t)
	single := f.open(t, f.dbCfg.host, f.dbCfg.port)
	_, err := single.Exec(`SET statement_timeout = '7777ms'`)
	require.NoError(t, err)
	var pid int
	require.NoError(t, single.QueryRow(`SELECT pg_backend_pid()`).Scan(&pid))
	bg := repository.NewCompanyBackgroundRepository(fixedConnectionRepo{WorkspaceRepository: f.wsRepo, db: single})
	session := func(step string) {
		t.Helper()
		var now int
		var timeout string
		require.NoError(t, single.QueryRow(`SELECT pg_backend_pid()`).Scan(&now))
		require.NoError(t, single.QueryRow(`SHOW statement_timeout`).Scan(&timeout))
		assert.Equal(t, pid, now, "%s: the same connection", step)
		assert.Equal(t, "7777ms", timeout, "%s: the session's statement_timeout", step)
	}
	attempt := func(statementTimeout time.Duration) (domain.CompanyDeletionAttempt, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return bg.RunCompanyDeletionAttempt(ctx, f.ws, nil, nil, statementTimeout)
	}

	z := f.company(t, &domain.Company{Name: "Z"})
	c := f.orderedContacts(t, z, 2)
	f.markDeleting(t, z)

	got, err := attempt(5 * time.Second)
	require.NoError(t, err)
	require.Equal(t, domain.CompanyBackgroundDone, got.Outcome)
	require.Equal(t, 2, got.LinksRemoved)
	session("after a batch")

	got, err = attempt(5 * time.Second)
	require.NoError(t, err)
	require.True(t, got.Finalized)
	session("after the end step")

	got, err = attempt(5 * time.Second)
	require.NoError(t, err)
	require.Equal(t, domain.CompanyBackgroundEmpty, got.Outcome)
	session("after an empty attempt")

	// The server-side timeout ends a lock wait while the context is alive: the transaction
	// rolls back on the same connection.
	y := f.company(t, &domain.Company{Name: "Y"})
	_, err = f.db.Exec(`INSERT INTO contact_companies (contact_id, company_id, is_primary, source) VALUES ($1::uuid, $2, false, 'api')`, c[0], y)
	require.NoError(t, err)
	f.markDeleting(t, y)
	h := f.hold(t, `SELECT id FROM contacts WHERE id = $1::uuid FOR UPDATE`, c[0])
	started := time.Now()
	got, err = attempt(300 * time.Millisecond)
	assert.Error(t, err)
	assert.Equal(t, domain.CompanyBackgroundAbandoned, got.Outcome)
	assert.Less(t, time.Since(started), 2*time.Second, "the transaction's own statement_timeout ended the wait")
	require.NoError(t, h.tx.Rollback())
	session("after a statement ended by the server")
}

// TestCompanyFanOutBatchKeepsSessionStatementTimeout: the same for a fan-out batch. On a pool
// of one connection whose session has its own statement_timeout, after a committed batch, an
// empty attempt and a batch ended by the server-side timeout, the same connection shows the
// session's value.
func TestCompanyFanOutBatchKeepsSessionStatementTimeout(t *testing.T) {
	fixture := newCompanyDeadlineSuite(t)
	f := fixture(t)
	single := f.open(t, f.dbCfg.host, f.dbCfg.port)
	_, err := single.Exec(`SET statement_timeout = '7777ms'`)
	require.NoError(t, err)
	var pid int
	require.NoError(t, single.QueryRow(`SELECT pg_backend_pid()`).Scan(&pid))
	bg := repository.NewCompanyBackgroundRepository(fixedConnectionRepo{WorkspaceRepository: f.wsRepo, db: single})
	session := func(step string) {
		t.Helper()
		var now int
		var timeout string
		require.NoError(t, single.QueryRow(`SELECT pg_backend_pid()`).Scan(&now))
		require.NoError(t, single.QueryRow(`SHOW statement_timeout`).Scan(&timeout))
		assert.Equal(t, pid, now, "%s: the same connection", step)
		assert.Equal(t, "7777ms", timeout, "%s: the session's statement_timeout", step)
	}
	attempt := func(statementTimeout time.Duration) (domain.CompanyFanOutAttempt, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return bg.RunCompanyFanOutAttempt(ctx, f.ws, nil, nil, statementTimeout)
	}

	z := f.company(t, &domain.Company{Name: "Z"})
	c := f.orderedContacts(t, z, 2)
	_, err = f.db.Exec(`UPDATE companies SET segment_refresh_revision = segment_refresh_revision + 1 WHERE id = $1`, z)
	require.NoError(t, err)

	got, err := attempt(5 * time.Second)
	require.NoError(t, err)
	require.Equal(t, domain.CompanyBackgroundDone, got.Outcome)
	session("after a batch")

	got, err = attempt(5 * time.Second)
	require.NoError(t, err)
	require.Equal(t, domain.CompanyBackgroundEmpty, got.Outcome)
	session("after an empty attempt")

	// The server-side timeout ends the batch's wait for a contact another transaction holds,
	// while the context is alive: the transaction rolls back on the same connection.
	_, err = f.db.Exec(`UPDATE companies SET segment_refresh_revision = segment_refresh_revision + 1 WHERE id = $1`, z)
	require.NoError(t, err)
	h := f.hold(t, `SELECT id FROM contacts WHERE id = $1::uuid FOR UPDATE`, c[0])
	started := time.Now()
	got, err = attempt(300 * time.Millisecond)
	assert.Error(t, err)
	assert.Equal(t, domain.CompanyBackgroundAbandoned, got.Outcome)
	assert.Less(t, time.Since(started), 2*time.Second, "the transaction's own statement_timeout ended the wait")
	require.NoError(t, h.tx.Rollback())
	session("after a statement ended by the server")
}

// ---------------------------------------------------------------------------------------
// The server-side net under the deadline.

// cancelDroppingRelay forwards TCP connections to PostgreSQL, except the cancellation
// requests, which it reads and drops, as a TCP balancer or a pooler that does not relay them.
type cancelDroppingRelay struct {
	ln      net.Listener
	target  string
	cancels atomic.Int32
	mu      sync.Mutex
	conns   []net.Conn
}

// postgresCancelRequestCode opens a CancelRequest message of the PostgreSQL protocol.
const postgresCancelRequestCode = 80877102

func startCancelDroppingRelay(t *testing.T, target string) *cancelDroppingRelay {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	r := &cancelDroppingRelay{ln: ln, target: target}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			r.track(conn)
			go r.serve(conn)
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		r.mu.Lock()
		defer r.mu.Unlock()
		for _, c := range r.conns {
			_ = c.Close()
		}
	})
	return r
}

func (r *cancelDroppingRelay) port() int { return r.ln.Addr().(*net.TCPAddr).Port }

func (r *cancelDroppingRelay) track(c net.Conn) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.conns = append(r.conns, c)
}

func (r *cancelDroppingRelay) serve(client net.Conn) {
	defer func() { _ = client.Close() }()
	head := make([]byte, 8)
	if _, err := io.ReadFull(client, head); err != nil {
		return
	}
	if binary.BigEndian.Uint32(head[0:4]) == 16 && binary.BigEndian.Uint32(head[4:8]) == postgresCancelRequestCode {
		_, _ = io.CopyN(io.Discard, client, 8)
		r.cancels.Add(1)
		return
	}
	server, err := net.Dial("tcp", r.target)
	if err != nil {
		return
	}
	r.track(server)
	defer func() { _ = server.Close() }()
	if _, err := server.Write(head); err != nil {
		return
	}
	go func() {
		_, _ = io.Copy(server, client)
		_ = server.Close()
	}()
	_, _ = io.Copy(client, server)
}

// TestCompanyDeleteBatchDuringLostCancelKeepsStatementTimeoutBound: the workspace's
// connections go through a relay that drops the cancellation requests. A batch waits on a
// contact held by the test past its deadline: the cancellation sent at the deadline does not
// reach the server, and the transaction's server-side statement_timeout (deadline + 3 s)
// ends the wait; the attempt is abandoned at its deadline cause, its locks are gone, and it
// changed nothing.
func TestCompanyDeleteBatchDuringLostCancelKeepsStatementTimeoutBound(t *testing.T) {
	const (
		attemptTimeout = service.DefaultCompanyBackgroundAttemptTimeout
		netBound       = attemptTimeout + 3*time.Second
	)
	fixture := newCompanyDeadlineSuite(t)
	f := fixture(t)
	relay := startCancelDroppingRelay(t, fmt.Sprintf("%s:%d", f.dbCfg.host, f.dbCfg.port))
	relayed := f.open(t, "127.0.0.1", relay.port())
	bg := repository.NewCompanyBackgroundRepository(fixedConnectionRepo{WorkspaceRepository: f.wsRepo, db: relayed})

	z := f.company(t, &domain.Company{Name: "Z"})
	c := f.orderedContacts(t, z, 2)
	f.markDeleting(t, z)
	h := f.hold(t, `SELECT id FROM contacts WHERE id = $1::uuid FOR UPDATE`, c[0])

	log := newTimedLogger()
	worker := service.NewCompanyBackgroundWorker(bg, log, attemptTimeout)
	done := make(chan domain.CompanyBackgroundOutcome, 1)
	started := time.Now()
	go func() {
		done <- worker.Attempt(context.Background(), worker.NewPass(f.ws), time.Now().Add(time.Minute))
	}()

	waiter := 0
	for waiter == 0 {
		require.Less(t, time.Since(started), attemptTimeout, "the batch waits on the held contact")
		waiter = waiterBlockedBy(f.db, h.pid)
		time.Sleep(5 * time.Millisecond)
	}
	// Past the deadline, the cancellation was sent and dropped: the batch still waits.
	time.Sleep(time.Until(started.Add(attemptTimeout + 500*time.Millisecond)))
	assert.Positive(t, relay.cancels.Load(), "the cancellation was sent, and dropped")
	assert.Equal(t, waiter, waiterBlockedBy(f.db, h.pid), "the batch still waits after its deadline")

	var outcome domain.CompanyBackgroundOutcome
	select {
	case outcome = <-done:
	case <-time.After(time.Until(started.Add(netBound + 1500*time.Millisecond))):
		require.FailNow(t, "the server-side statement_timeout did not end the wait")
	}
	elapsed := time.Since(started)
	t.Logf("attempt returned after %v, cancellations dropped: %d", elapsed, relay.cancels.Load())
	assert.GreaterOrEqual(t, elapsed, netBound-200*time.Millisecond, "ended by the statement_timeout, not by the cancellation")
	assert.Equal(t, domain.CompanyBackgroundAbandoned, outcome)
	entries := log.abandons(z)
	if assert.Len(t, entries, 1) {
		assert.Equal(t, "deadline", entries[0].fields["cause"])
	}
	gone := false
	for end := time.Now().Add(time.Second); time.Now().Before(end) && !gone; time.Sleep(10 * time.Millisecond) {
		gone = heldLocks(t, f.db, waiter) == 0
	}
	assert.True(t, gone, "the batch's locks left pg_locks")
	assert.Zero(t, waiterBlockedBy(f.db, h.pid), "nothing waits on the held contact any more")
	assert.Equal(t, 2, f.count(t, `SELECT count(*) FROM contact_companies WHERE company_id = $1`, z), "nothing removed")
	assert.Empty(t, f.queueState(t), "nothing queued")

	require.NoError(t, h.tx.Rollback())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	again, err := f.bg.RunCompanyDeletionAttempt(ctx, f.ws, nil, nil, 5*time.Second)
	require.NoError(t, err)
	assert.Equal(t, 2, again.LinksRemoved, "resumed once released")
}
