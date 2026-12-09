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
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	shortuuid "github.com/lithammer/shortuuid/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/repository"
	"github.com/Notifuse/notifuse/internal/service"
	"github.com/Notifuse/notifuse/tests/testutil"
)

// The contact writes that carry companies (contacts.upsert and the import) against the
// writers they meet: another upsert, the retention purge, a contact created or renamed
// meanwhile, a company deleted or a domain moved. Each test sets its starting state in
// SQL, stops one actor at a hook, a lock or a test trigger, proves that the other one
// waited, and checks the whole state left behind.

// contactWriteFixture is a workspace, its database, a signed-in owner and the running app.
type contactWriteFixture struct {
	*contactIdentityFixture
	suite *testutil.IntegrationTestSuite
}

// newContactWriteFixture sets up the fixture; every hook is removed when the test ends.
func newContactWriteFixture(t *testing.T) *contactWriteFixture {
	t.Helper()
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	t.Cleanup(testutil.CleanupTestEnvironment)

	suite := testutil.NewIntegrationTestSuite(t, appFactory)
	t.Cleanup(suite.Cleanup)
	t.Cleanup(func() {
		repository.SetContactUpsertAfterLookupHook(nil)
		repository.SetContactUpsertBeforeLockHook(nil)
		repository.SetContactUpsertAfterCommitHook(nil)
		repository.SetContactBulkUpsertAfterLockHook(nil)
		repository.SetContactLinksBetweenAliasReadsHook(nil)
		repository.SetContactLinksBeforeRetryHook(nil)
		repository.SetContactLinksBeforeCommitHook(nil)
		service.SetContactImportAfterDomainReadHook(nil)
		service.SetContactsWithCompaniesBeforeReadHook(nil)
	})

	user, err := suite.DataFactory.CreateUser()
	require.NoError(t, err)
	workspace, err := suite.DataFactory.CreateWorkspace()
	require.NoError(t, err)
	require.NoError(t, suite.DataFactory.AddUserToWorkspace(user.ID, workspace.ID, "owner"))
	require.NoError(t, suite.APIClient.Login(user.Email, "password"))
	suite.APIClient.SetWorkspaceID(workspace.ID)
	db, err := suite.DataFactory.GetWorkspaceDB(workspace.ID)
	require.NoError(t, err)

	return &contactWriteFixture{
		contactIdentityFixture: &contactIdentityFixture{
			t: t, client: suite.APIClient, factory: suite.DataFactory, workspace: workspace, db: db,
			serverURL: suite.ServerManager.GetURL(),
			run:       strings.ToLower(uuid.New().String()[:8]),
		},
		suite: suite,
	}
}

func (f *contactWriteFixture) workspaceRepo() domain.WorkspaceRepository {
	return f.suite.ServerManager.GetApp().GetWorkspaceRepository()
}

func (f *contactWriteFixture) exec(query string, args ...any) {
	f.t.Helper()
	_, err := f.db.Exec(query, args...)
	require.NoError(f.t, err, query)
}

func (f *contactWriteFixture) count(query string, args ...any) int {
	f.t.Helper()
	var n int
	require.NoError(f.t, f.db.QueryRow(query, args...).Scan(&n), query)
	return n
}

// contactAt inserts a contact with the given id and email.
func (f *contactWriteFixture) contactAt(id, email string) string {
	f.t.Helper()
	f.exec(`INSERT INTO contacts (id, email) VALUES ($1::uuid, $2)`, id, email)
	return id
}

// companies inserts companies by id, each named after its id.
func (f *contactWriteFixture) companies(ids ...string) {
	f.t.Helper()
	for _, id := range ids {
		f.exec(`INSERT INTO companies (id, name) VALUES ($1, $1)`, id)
	}
}

// links returns the company ids a contact is linked to, its explicit primary marked "*".
func (f *contactWriteFixture) links(contactID string) []string {
	f.t.Helper()
	rows, err := f.db.Query(`SELECT company_id, is_primary FROM contact_companies WHERE contact_id = $1::uuid ORDER BY company_id`, contactID)
	require.NoError(f.t, err)
	defer func() { _ = rows.Close() }()
	out := []string{}
	for rows.Next() {
		var id string
		var primary bool
		require.NoError(f.t, rows.Scan(&id, &primary))
		if primary {
			id += "*"
		}
		out = append(out, id)
	}
	require.NoError(f.t, rows.Err())
	return out
}

// noOrphanLink fails when a link points to a contact that does not exist, and when a
// contact has more than one explicit primary or more than the cap of visible links.
func (f *contactWriteFixture) linksStayConsistent() {
	f.t.Helper()
	assert.Zero(f.t, f.count(`SELECT count(*) FROM contact_companies cc WHERE NOT EXISTS (SELECT 1 FROM contacts c WHERE c.id = cc.contact_id)`), "a link without its contact")
	assert.Zero(f.t, f.count(`SELECT count(*) FROM (SELECT contact_id FROM contact_companies WHERE is_primary GROUP BY contact_id HAVING count(*) > 1) p`), "two explicit primaries")
	assert.Zero(f.t, f.count(`SELECT count(*) FROM (SELECT cc.contact_id FROM contact_companies cc JOIN companies co ON co.id = cc.company_id
		WHERE co.deleting_at IS NULL GROUP BY cc.contact_id HAVING count(*) > $1) p`, domain.MaxCompaniesPerContact), "more visible links than the cap")
}

// subscribeWebhook adds an enabled webhook subscription to the given events.
func (f *contactWriteFixture) subscribeWebhook(id string, events ...string) {
	f.t.Helper()
	settings, err := json.Marshal(map[string]any{"event_types": events})
	require.NoError(f.t, err)
	f.exec(`INSERT INTO webhook_subscriptions (id, name, url, secret, settings, enabled) VALUES ($1, $1, 'https://hooks.example.test', 'secret', $2, true)`, id, settings)
}

// webhookEvents returns the deliveries of a subscription, oldest first.
func (f *contactWriteFixture) webhookEvents(subscriptionID string) []companyEvent {
	f.t.Helper()
	rows, err := f.db.Query(`SELECT event_type, payload FROM webhook_deliveries WHERE subscription_id = $1 ORDER BY created_at, event_type`, subscriptionID)
	require.NoError(f.t, err)
	defer func() { _ = rows.Close() }()
	var out []companyEvent
	for rows.Next() {
		var e companyEvent
		var raw []byte
		require.NoError(f.t, rows.Scan(&e.Kind, &raw))
		require.NoError(f.t, json.Unmarshal(raw, &e.Payload))
		out = append(out, e)
	}
	require.NoError(f.t, rows.Err())
	return out
}

// post sends a JSON body with the workspace to an API route, without failing the test, so
// that a goroutine can call it.
func (f *contactWriteFixture) post(endpoint string, fields map[string]any) (int, string, error) {
	fields["workspace_id"] = f.workspace.ID
	body, err := json.Marshal(fields)
	if err != nil {
		return 0, "", err
	}
	resp, err := f.client.PostRaw(endpoint, string(body))
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	return resp.StatusCode, string(raw), err
}

// importAnswer is what contacts.import answers.
type importAnswer struct {
	Status     int
	Raw        string
	Operations []struct {
		ContactID string `json:"contact_id"`
		Email     string `json:"email"`
		Action    string `json:"action"`
		Error     string `json:"error"`
	} `json:"operations"`
	LinkedByEmailDomain int    `json:"linked_by_email_domain"`
	Error               string `json:"error"`
}

// errors returns the error of each operation in error.
func (a importAnswer) errors() []string {
	var out []string
	for _, op := range a.Operations {
		if op.Action == domain.UpsertContactOperationError {
			out = append(out, op.Error)
		}
	}
	return out
}

// importContacts posts lines to contacts.import, with the options in extra, without failing
// the test.
func (f *contactWriteFixture) importContacts(lines []map[string]any, extra map[string]any) (importAnswer, error) {
	fields := map[string]any{"contacts": lines}
	for k, v := range extra {
		fields[k] = v
	}
	status, raw, err := f.post("/api/contacts.import", fields)
	answer := importAnswer{Status: status, Raw: raw}
	if err != nil {
		return answer, err
	}
	return answer, json.Unmarshal([]byte(raw), &answer)
}

// importOK imports lines and wants every line written.
func (f *contactWriteFixture) importOK(lines []map[string]any, extra map[string]any) importAnswer {
	f.t.Helper()
	answer, err := f.importContacts(lines, extra)
	require.NoError(f.t, err, answer.Raw)
	require.Equalf(f.t, http.StatusOK, answer.Status, "contacts.import: %s", answer.Raw)
	require.Empty(f.t, answer.errors(), answer.Raw)
	return answer
}

// lockWaiter is a backend waiting on a lock.
type lockWaiter struct {
	PID      int
	Blockers []int64
}

// waitForLockWait waits until a backend of the workspace database waits on a lock while it
// runs a query that contains fragment, and returns it with the backends that block it. The
// test's own sessions tag their queries "/* aux */" and are never matched.
func (f *contactWriteFixture) waitForLockWait(fragment, waitEvent string) lockWaiter {
	f.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		var w lockWaiter
		var blockers []byte
		err := f.db.QueryRow(`SELECT pid, array_to_json(pg_blocking_pids(pid)) FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock' AND ($2 = '' OR wait_event = $2)
			  AND strpos(query, $1) > 0 AND strpos(query, '/* aux */') = 0 LIMIT 1`, fragment, waitEvent).Scan(&w.PID, &blockers)
		if err == nil {
			require.NoError(f.t, json.Unmarshal(blockers, &w.Blockers))
			return w
		}
		require.ErrorIs(f.t, err, sql.ErrNoRows)
		time.Sleep(20 * time.Millisecond)
	}
	require.FailNow(f.t, "no backend waits on a lock running "+fragment)
	return lockWaiter{}
}

func (w lockWaiter) blockedBy(pid int) bool {
	for _, b := range w.Blockers {
		if int(b) == pid {
			return true
		}
	}
	return false
}

// deadlocks is the count of deadlocks PostgreSQL detected in the workspace database.
func (f *contactWriteFixture) deadlocks() int64 {
	f.t.Helper()
	var n int64
	require.NoError(f.t, f.db.QueryRow(`SELECT deadlocks FROM pg_stat_database WHERE datname = current_database()`).Scan(&n))
	return n
}

// statsFlushDelay is how long a backend can keep its statistics before it reports them:
// PostgreSQL flushes them at most once a second, and an idle backend within ten seconds.
const statsFlushDelay = 11 * time.Second

// noDeadlockSince waits for every backend to report its statistics and wants no deadlock
// counted since before.
func (f *contactWriteFixture) noDeadlockSince(before int64) {
	f.t.Helper()
	time.Sleep(statsFlushDelay)
	assert.Equal(f.t, before, f.deadlocks(), "PostgreSQL detected a deadlock")
}

// deadlockSince waits until a deadlock counted since before reaches the statistics.
func (f *contactWriteFixture) deadlockSince(before int64) bool {
	f.t.Helper()
	deadline := time.Now().Add(statsFlushDelay + 4*time.Second)
	for time.Now().Before(deadline) {
		if f.deadlocks() > before {
			return true
		}
		time.Sleep(200 * time.Millisecond)
	}
	return false
}

// auxSession is a transaction of the test on its own connection, whose deadlock_timeout is
// longer than the server's, so that the other side of a deadlock is the one PostgreSQL ends.
type auxSession struct {
	t    *testing.T
	conn *sql.Conn
	tx   *sql.Tx
	pid  int
}

func (f *contactWriteFixture) auxSession() *auxSession {
	f.t.Helper()
	ctx := context.Background()
	conn, err := f.db.Conn(ctx)
	require.NoError(f.t, err)
	tx, err := conn.BeginTx(ctx, nil)
	require.NoError(f.t, err)
	a := &auxSession{t: f.t, conn: conn, tx: tx}
	_, err = tx.Exec(`/* aux */ SET LOCAL deadlock_timeout = '30s'`)
	require.NoError(f.t, err)
	require.NoError(f.t, tx.QueryRow(`/* aux */ SELECT pg_backend_pid()`).Scan(&a.pid))
	f.t.Cleanup(func() {
		_ = a.tx.Rollback()
		_ = a.conn.Close()
	})
	return a
}

// exec runs a statement of the session; the caller tags it "/* aux */".
func (a *auxSession) exec(query string, args ...any) error {
	_, err := a.tx.Exec(query, args...)
	return err
}

func (a *auxSession) mustExec(query string, args ...any) {
	a.t.Helper()
	require.NoError(a.t, a.exec(query, args...), query)
}

// advisoryHold holds a session advisory lock on its own connection until released.
type advisoryHold struct {
	conn *sql.Conn
	key  int64
}

func (f *contactWriteFixture) holdAdvisory(key int64) *advisoryHold {
	f.t.Helper()
	conn, err := f.db.Conn(context.Background())
	require.NoError(f.t, err)
	_, err = conn.ExecContext(context.Background(), `/* aux */ SELECT pg_advisory_lock($1)`, key)
	require.NoError(f.t, err)
	h := &advisoryHold{conn: conn, key: key}
	f.t.Cleanup(h.release)
	return h
}

func (h *advisoryHold) release() {
	if h.conn == nil {
		return
	}
	_, _ = h.conn.ExecContext(context.Background(), `/* aux */ SELECT pg_advisory_unlock($1)`, h.key)
	_ = h.conn.Close()
	h.conn = nil
}

// holdUpdatesOf makes every UPDATE of the contact holding email wait, holding the contact's
// row, until the advisory lock key is free: a test trigger, dropped when the test ends.
func (f *contactWriteFixture) holdUpdatesOf(email string, key int64) {
	f.t.Helper()
	f.exec(fmt.Sprintf(`CREATE FUNCTION test_hold_contact_update() RETURNS trigger AS $$
		BEGIN PERFORM pg_advisory_xact_lock(%d); RETURN NEW; END; $$ LANGUAGE plpgsql`, key))
	f.exec(fmt.Sprintf(`CREATE TRIGGER test_hold_contact_update BEFORE UPDATE ON contacts FOR EACH ROW
		WHEN (OLD.email = '%s') EXECUTE FUNCTION test_hold_contact_update()`, strings.ReplaceAll(email, "'", "''")))
	f.t.Cleanup(func() {
		_, _ = f.db.Exec(`DROP TRIGGER IF EXISTS test_hold_contact_update ON contacts`)
		_, _ = f.db.Exec(`DROP FUNCTION IF EXISTS test_hold_contact_update()`)
	})
}

// expire makes the contacts old enough and unengaged for the retention purge.
func (f *contactWriteFixture) expire(ids ...string) {
	f.t.Helper()
	for _, id := range ids {
		f.exec(`UPDATE contacts SET created_at = NOW() - INTERVAL '2 years', db_created_at = NOW() - INTERVAL '2 years' WHERE id = $1::uuid`, id)
		f.exec(`DELETE FROM contact_engagement WHERE contact_id = $1::uuid`, id)
	}
}

// Ids chosen in SQL so that their order is the reverse of the order of the file.
const (
	lowContactID  = "00000000-0000-4000-8000-000000000001"
	midContactID  = "00000000-0000-4000-8000-000000000002"
	highContactID = "00000000-0000-4000-8000-000000000003"
)

// An import and the retention purge on the same existing contacts, the file listing them in
// the reverse order of their ids. The purge locks them in id order; so does the bulk import
// before its single statement, and a line with companies holds one contact at a time: the
// two wait for each other, never in a circle.
func TestContactImportWithCompaniesDuringRetentionPurgeKeepsNoDeadlock(t *testing.T) {
	f := newContactWriteFixture(t)
	retention := repository.NewDataRetentionRepository(f.workspaceRepo())
	ctx := context.Background()
	const key = 917001

	// run imports the lines while the import's update of the high contact is held, then
	// purges both contacts, which waits for the import, and lets the import go on.
	run := func(t *testing.T, lines []map[string]any, highEmail string) (importAnswer, []string, error) {
		f.holdUpdatesOf(highEmail, key)
		hold := f.holdAdvisory(key)

		var answer importAnswer
		var importErr error
		importDone := make(chan struct{})
		go func() {
			defer close(importDone)
			answer, importErr = f.importContacts(lines, nil)
		}()
		f.waitForLockWait("", "advisory")

		var purged []string
		var purgeErr error
		purgeDone := make(chan struct{})
		go func() {
			defer close(purgeDone)
			purged, _, purgeErr = retention.DeleteExpiredContacts(ctx, f.workspace.ID, uuid.NewString(),
				domain.ExpiredContactsQuery{EngagedBefore: time.Now()}, []string{lowContactID, highContactID})
		}()
		waiter := f.waitForLockWait("FOR UPDATE OF c", "")
		require.NotEmpty(t, waiter.Blockers, "the purge waits for the import")

		hold.release()
		<-importDone
		<-purgeDone
		require.NoError(t, importErr, answer.Raw)
		return answer, purged, purgeErr
	}

	t.Run("bulk import without companies", func(t *testing.T) {
		low, high := f.email("bulk-low"), f.email("bulk-high")
		f.contactAt(lowContactID, low)
		f.contactAt(highContactID, high)
		f.expire(lowContactID, highContactID)
		before := f.deadlocks()

		answer, purged, purgeErr := run(t, []map[string]any{
			{"email": high, "first_name": "Imported"},
			{"email": low, "first_name": "Imported"},
		}, high)

		require.NoError(t, purgeErr, "the purge was not ended to break a deadlock")
		require.Equalf(t, http.StatusOK, answer.Status, "%s", answer.Raw)
		assert.Empty(t, answer.errors(), answer.Raw)
		assert.Len(t, answer.Operations, 2, "the bulk path: one operation per address")
		assert.ElementsMatch(t, []string{lowContactID, highContactID}, purged, "the purge ran after the import's commit, on contacts still expired")
		f.noDeadlockSince(before)
		f.linksStayConsistent()
		f.exec(`DROP TRIGGER test_hold_contact_update ON contacts`)
		f.exec(`DROP FUNCTION test_hold_contact_update()`)
	})

	t.Run("import with companies, one transaction per line", func(t *testing.T) {
		f.companies("purge-a")
		low, high := f.email("rows-low"), f.email("rows-high")
		f.contactAt(lowContactID, low)
		f.contactAt(highContactID, high)
		f.expire(lowContactID, highContactID)
		before := f.deadlocks()

		companies := []any{map[string]any{"company_id": "purge-a"}}
		answer, purged, purgeErr := run(t, []map[string]any{
			{"email": high, "first_name": "Imported", "companies": companies},
			{"email": low, "first_name": "Imported", "companies": companies},
		}, high)

		require.NoError(t, purgeErr, "the purge was not ended to break a deadlock")
		require.Equalf(t, http.StatusOK, answer.Status, "%s", answer.Raw)
		assert.Empty(t, answer.errors(), answer.Raw)
		require.Len(t, answer.Operations, 2)
		assert.ElementsMatch(t, []string{lowContactID, highContactID}, purged)
		// The high line committed before the purge; the low line waited for the purge, met a
		// deleted contact and created a new one at its address, with its link.
		assert.Equal(t, "update", answer.Operations[0].Action)
		assert.Equal(t, "create", answer.Operations[1].Action)
		_, found := f.byEmail(high)
		assert.False(t, found, "the purge deleted the contact the first line updated")
		recreated, found := f.byEmail(low)
		require.True(t, found)
		assert.NotEqual(t, lowContactID, recreated.ID)
		assert.Equal(t, []string{"purge-a*"}, f.links(recreated.ID))
		f.noDeadlockSince(before)
		f.linksStayConsistent()
	})
}

// A bulk import locks the stored contacts of its chunk, and before its statement another
// request creates a contact at an address of the chunk, with an id below the locked ones. A
// session of the test holds that contact and asks for a locked one: the import's statement,
// which meets the new contact out of id order, closes the circle and is the one PostgreSQL
// ends. The chunk is replayed line by line, waits for the session, and writes every line.
func TestImportDuringContactCreateReplaysChunkRowByRow(t *testing.T) {
	t.Run("a contact created between the lock and the write", func(t *testing.T) {
		f := newContactWriteFixture(t)
		p1, p2, newcomer := f.email("locked-1"), f.email("locked-2"), f.email("newcomer")
		f.contactAt(midContactID, p1)
		f.contactAt(highContactID, p2)
		before := f.deadlocks()

		aux := f.auxSession()
		auxGot := make(chan error, 1)
		var reached atomic.Int32
		repository.SetContactBulkUpsertAfterLockHook(func(_ context.Context, emails []string) {
			if reached.Add(1) != 1 {
				return
			}
			// Created by another request after the lock, below the locked ids.
			f.exec(`INSERT INTO contacts (id, email, first_name) VALUES ($1::uuid, $2, 'Other request')`, lowContactID, newcomer)
			aux.mustExec(`/* aux */ SELECT id FROM contacts WHERE id = $1::uuid FOR UPDATE`, lowContactID)
			go func() { auxGot <- aux.exec(`/* aux */ SELECT id FROM contacts WHERE id = $1::uuid FOR UPDATE`, midContactID) }()
			// The session waits for the import, which holds the locked contacts.
			deadline := time.Now().Add(10 * time.Second)
			for time.Now().Before(deadline) {
				var waiting bool
				_ = f.db.QueryRow(`SELECT wait_event_type = 'Lock' FROM pg_stat_activity WHERE pid = $1`, aux.pid).Scan(&waiting)
				if waiting {
					return
				}
				time.Sleep(20 * time.Millisecond)
			}
		})

		var answer importAnswer
		var importErr error
		done := make(chan struct{})
		go func() {
			defer close(done)
			answer, importErr = f.importContacts([]map[string]any{
				{"email": p2, "first_name": "Imported"},
				{"email": newcomer, "first_name": "Imported"},
				{"email": p1, "first_name": "Imported"},
			}, nil)
		}()

		// The statement was ended: the session holds both contacts now, and the replayed
		// lines wait for it.
		require.NoError(t, <-auxGot, "the session was not the one ended")
		replayed := f.waitForLockWait("FOR UPDATE", "")
		assert.True(t, replayed.blockedBy(aux.pid), "a replayed line waits for the session")
		require.NoError(t, aux.tx.Commit())
		<-done

		require.Equal(t, int32(1), reached.Load(), "one bulk statement, then the lines one by one")
		require.NoError(t, importErr)
		require.Equalf(t, http.StatusOK, answer.Status, "%s", answer.Raw)
		assert.Empty(t, answer.errors(), "no line in error: %s", answer.Raw)
		assert.Len(t, answer.Operations, 3, "line by line, every line gives its operation")
		for _, email := range []string{p1, p2, newcomer} {
			stored, found := f.byEmail(email)
			require.True(t, found, email)
			assert.Equal(t, "Imported", stored.FirstName, email)
		}
		stored, _ := f.byEmail(newcomer)
		assert.Equal(t, lowContactID, stored.ID, "the line updated the contact the other request created")
		assert.True(t, f.deadlockSince(before), "PostgreSQL detected the deadlock")
		f.identifiersAreUnique()
	})

	t.Run("an insert held at a new address while a contact is renamed to another one", func(t *testing.T) {
		f := newContactWriteFixture(t)
		automationID := f.liveContactUpdatedAutomation()
		existing, renamed := f.email("existing"), f.email("renamed")
		newOne, newTwo := f.email("new-1"), f.email("new-2")
		f.contactAt(lowContactID, existing)
		f.contactAt(highContactID, renamed)
		before := f.deadlocks()

		// An insert at the first new address, not committed.
		aux := f.auxSession()
		aux.mustExec(`/* aux */ INSERT INTO contacts (email) VALUES ($1)`, newOne)

		var answer importAnswer
		var importErr error
		importDone := make(chan struct{})
		go func() {
			defer close(importDone)
			answer, importErr = f.importContacts([]map[string]any{
				{"email": existing, "first_name": "Changed"},
				{"email": newOne, "first_name": "New one"},
				{"email": newTwo, "first_name": "New two"},
			}, nil)
		}()
		waiter := f.waitForLockWait("INSERT INTO contacts", "")
		require.True(t, waiter.blockedBy(aux.pid), "the import waits for the insert held at the first new address")

		// A rename to the second new address, sent while the import waits.
		var renameStatus int
		var renameRaw string
		renameDone := make(chan struct{})
		go func() {
			defer close(renameDone)
			renameStatus, renameRaw, _ = f.post("/api/contacts.upsert", map[string]any{"contact": map[string]any{"id": highContactID, "email": newTwo}})
		}()
		select {
		case <-renameDone:
		case <-time.After(3 * time.Second):
			// A rename blocked behind the import: release the import anyway; the deadlock
			// that follows is what the assertions below catch.
		}
		require.NoError(t, aux.tx.Rollback())
		<-importDone
		<-renameDone

		require.NoError(t, importErr)
		require.Equalf(t, http.StatusOK, renameStatus, "the rename: %s", renameRaw)
		assert.NotContains(t, renameRaw, "deadlock")
		require.Equalf(t, http.StatusOK, answer.Status, "%s", answer.Raw)
		assert.Empty(t, answer.errors(), "%s", answer.Raw)
		assert.NotContains(t, answer.Raw, "deadlock")
		assert.Len(t, answer.Operations, 3, "the bulk path wrote the chunk")
		stored, _ := f.byEmail(existing)
		assert.Equal(t, "Changed", stored.FirstName)
		stored, _ = f.byEmail(newOne)
		assert.Equal(t, "New one", stored.FirstName)
		stored, _ = f.byEmail(newTwo)
		assert.Equal(t, highContactID, stored.ID, "the line of the second new address updated the renamed contact")
		assert.Equal(t, "New two", stored.FirstName)
		assert.NotZero(t, f.count(`SELECT count(*) FROM contact_automations WHERE automation_id = $1 AND contact_id = $2::uuid`, automationID, lowContactID),
			"the automation enrolled the contact the chunk changed")
		f.noDeadlockSince(before)
		f.identifiersAreUnique()
	})
}

// liveContactUpdatedAutomation creates and activates an automation that enrols every
// contact.updated.
func (f *contactWriteFixture) liveContactUpdatedAutomation() string {
	f.t.Helper()
	list, err := f.factory.CreateList(f.workspace.ID)
	require.NoError(f.t, err)
	template, err := f.factory.CreateTemplate(f.workspace.ID)
	require.NoError(f.t, err)
	automationID, triggerNodeID, emailNodeID := shortuuid.New(), shortuuid.New(), shortuuid.New()
	status, raw, err := f.post("/api/automations.create", map[string]any{
		"automation": map[string]any{
			"id": automationID, "workspace_id": f.workspace.ID, "name": "On contact.updated", "status": "draft", "list_id": list.ID,
			"trigger":      map[string]any{"event_kind": "contact.updated", "frequency": "every_time"},
			"root_node_id": triggerNodeID,
			"nodes": []map[string]any{
				{"id": triggerNodeID, "automation_id": automationID, "type": "trigger", "config": map[string]any{},
					"next_node_id": emailNodeID, "position": map[string]any{"x": 0, "y": 0}},
				{"id": emailNodeID, "automation_id": automationID, "type": "email",
					"config": map[string]any{"template_id": template.ID}, "position": map[string]any{"x": 0, "y": 100}},
			},
			"stats": map[string]any{"enrolled": 0, "completed": 0, "exited": 0, "failed": 0},
		},
	})
	require.NoError(f.t, err)
	require.Equalf(f.t, http.StatusCreated, status, "create automation: %s", raw)
	status, raw, err = f.post("/api/automations.activate", map[string]any{"automation_id": automationID})
	require.NoError(f.t, err)
	require.Equalf(f.t, http.StatusOK, status, "activate automation: %s", raw)
	return automationID
}


// capCompanies inserts the companies cap1 to cap50 and returns the companies field that
// links a contact to all of them, cap1 as its explicit primary.
func (f *contactWriteFixture) capCompanies() []any {
	f.t.Helper()
	entries := make([]any, 0, domain.MaxCompaniesPerContact)
	for i := 1; i <= domain.MaxCompaniesPerContact; i++ {
		id := fmt.Sprintf("cap%d", i)
		f.companies(id)
		entry := map[string]any{"company_id": id}
		if i == 1 {
			entry["set_primary"] = true
		}
		entries = append(entries, entry)
	}
	return entries
}

// An import line looked its contact up and found nobody; before its insert, contacts.upsert
// creates the contact with a primary and 50 links and is held before its commit. The line's
// insert waits for it, fails on the unique constraint, and its next attempt finds the contact
// and computes the links under its lock: the 51st is refused, and neither the profile nor a
// link of the line is written.
func TestContactImportDuringContactUpsertWithCompaniesKeepsPrimaryAndCap(t *testing.T) {
	f := newContactWriteFixture(t)
	capped := f.capCompanies()
	f.companies("c51")

	// race stops the import line after its lookup, runs the upsert until it holds its
	// links before its commit, then lets the line insert, waits until the insert waits for
	// the upsert, and commits the upsert.
	race := func(t *testing.T, line map[string]any, upsert map[string]any, lookupEmail string) (importAnswer, int, string, int32) {
		upsertHeld, releaseUpsert := make(chan struct{}), make(chan struct{})
		var held atomic.Bool
		repository.SetContactLinksBeforeCommitHook(func(context.Context, string) {
			if held.CompareAndSwap(false, true) {
				close(upsertHeld)
				<-releaseUpsert
			}
		})
		var upsertStatus int
		var upsertRaw string
		upsertDone := make(chan struct{})
		hook, reached := once(func() string { return lookupEmail }, func() {
			go func() {
				defer close(upsertDone)
				upsertStatus, upsertRaw, _ = f.post("/api/contacts.upsert", map[string]any{"contact": upsert})
			}()
			<-upsertHeld
		})
		repository.SetContactUpsertAfterLookupHook(hook)
		defer repository.SetContactUpsertAfterLookupHook(nil)
		defer repository.SetContactLinksBeforeCommitHook(nil)

		var answer importAnswer
		var importErr error
		importDone := make(chan struct{})
		go func() {
			defer close(importDone)
			answer, importErr = f.importContacts([]map[string]any{line}, nil)
		}()
		waiter := f.waitForLockWait("INSERT INTO contacts", "")
		assert.NotEmpty(t, waiter.Blockers, "the line's insert waits for the upsert")
		close(releaseUpsert)
		<-upsertDone
		<-importDone
		require.NoError(t, importErr, answer.Raw)
		return answer, upsertStatus, upsertRaw, reached.Load()
	}

	t.Run("same email", func(t *testing.T) {
		email := f.email("same-email")
		answer, upsertStatus, upsertRaw, reached := race(t,
			map[string]any{"email": email, "first_name": "Import", "companies": []any{map[string]any{"company_id": "c51"}}},
			map[string]any{"email": email, "first_name": "Upsert", "companies": capped},
			email)

		// The line's first lookup, then the upsert's; the line's second attempt found the
		// contact and took the update path.
		require.Equal(t, int32(2), reached)
		require.Equalf(t, http.StatusOK, upsertStatus, "%s", upsertRaw)
		require.Equalf(t, http.StatusOK, answer.Status, "%s", answer.Raw)
		require.Len(t, answer.errors(), 1, answer.Raw)
		assert.Contains(t, answer.errors()[0], domain.ErrTooManyCompanies.Error())
		assert.Contains(t, answer.errors()[0], "at index 0")
		stored, found := f.byEmail(email)
		require.True(t, found)
		assert.Equal(t, "Upsert", stored.FirstName, "the refused line wrote no profile")
		links := f.links(stored.ID)
		assert.Len(t, links, domain.MaxCompaniesPerContact)
		assert.Contains(t, links, "cap1*", "the primary is intact")
		assert.NotContains(t, links, "c51")
		f.linksStayConsistent()
	})

	t.Run("same external_id, two emails", func(t *testing.T) {
		lineEmail, upsertEmail, externalID := f.email("line"), f.email("upserted"), "crm-"+f.run
		f.exec(`DELETE FROM contact_companies`)
		answer, upsertStatus, upsertRaw, reached := race(t,
			map[string]any{"email": lineEmail, "external_id": externalID, "first_name": "Import", "companies": []any{map[string]any{"company_id": "c51"}}},
			map[string]any{"email": upsertEmail, "external_id": externalID, "first_name": "Upsert", "companies": capped},
			lineEmail)

		require.Equal(t, int32(1), reached, "the line's second attempt found the contact by its external_id")
		require.Equalf(t, http.StatusOK, upsertStatus, "%s", upsertRaw)
		require.Equalf(t, http.StatusOK, answer.Status, "%s", answer.Raw)
		require.Len(t, answer.errors(), 1, answer.Raw)
		assert.Contains(t, answer.errors()[0], domain.ErrTooManyCompanies.Error())
		stored, found := f.byEmail(upsertEmail)
		require.True(t, found, "the refusal undid the line's rename")
		assert.Equal(t, storedContact{ID: stored.ID, Email: upsertEmail, ExternalID: externalID, FirstName: "Upsert"}, stored)
		_, found = f.byEmail(lineEmail)
		assert.False(t, found)
		links := f.links(stored.ID)
		assert.Len(t, links, domain.MaxCompaniesPerContact)
		assert.Contains(t, links, "cap1*")
		f.linksStayConsistent()
		f.identifiersAreUnique()
	})
}

// An import applies its lines in the order of the file as soon as one line carries
// companies: each line sees what the lines before it wrote.
func TestImportMixedLinesOfSameContactKeepFileOrder(t *testing.T) {
	f := newContactWriteFixture(t)
	f.companies("order-a")
	withA := []any{map[string]any{"company_id": "order-a"}}

	t.Run("a line without companies and a line with, on one contact, in both orders", func(t *testing.T) {
		email, externalID := f.email("both"), "both-"+f.run
		id := f.created(fmt.Sprintf(`{"email": %q, "external_id": %q, "first_name": "Start"}`, email, externalID))

		f.importOK([]map[string]any{
			{"email": email, "first_name": "X"},
			{"external_id": externalID, "first_name": "Y", "companies": withA},
		}, nil)
		stored, _ := f.byID(id)
		assert.Equal(t, "Y", stored.FirstName, "the last line wins")
		assert.Equal(t, []string{"order-a*"}, f.links(id))

		f.importOK([]map[string]any{
			{"external_id": externalID, "first_name": "Y2", "companies": withA},
			{"email": email, "first_name": "X2"},
		}, nil)
		stored, _ = f.byID(id)
		assert.Equal(t, "X2", stored.FirstName, "the last line wins")
	})

	t.Run("a rename frees an address a later line with companies takes", func(t *testing.T) {
		x, y := f.email("x"), f.email("y")
		e1, e2 := "e1-"+f.run, "e2-"+f.run
		c1 := f.created(fmt.Sprintf(`{"email": %q, "external_id": %q}`, x, e1))

		f.importOK([]map[string]any{
			{"external_id": e1, "email": y},
			{"email": x, "external_id": e2, "companies": withA},
		}, nil)
		stored, _ := f.byID(c1)
		assert.Equal(t, storedContact{ID: c1, Email: y, ExternalID: e1}, stored)
		assert.Empty(t, f.links(c1))
		newcomer, found := f.byEmail(x)
		require.True(t, found)
		assert.NotEqual(t, c1, newcomer.ID)
		assert.Equal(t, e2, newcomer.ExternalID)
		assert.Equal(t, []string{"order-a*"}, f.links(newcomer.ID))
	})

	t.Run("a line creates the contact a later line links by its external_id", func(t *testing.T) {
		email, externalID := f.email("created"), "created-"+f.run
		answer := f.importOK([]map[string]any{
			{"email": email, "external_id": externalID},
			{"external_id": externalID, "companies": withA},
		}, nil)
		require.Len(t, answer.Operations, 2)
		assert.Equal(t, "create", answer.Operations[0].Action)
		assert.Equal(t, "update", answer.Operations[1].Action)
		stored, found := f.byEmail(email)
		require.True(t, found)
		assert.Equal(t, answer.Operations[0].ContactID, stored.ID)
		assert.Equal(t, []string{"order-a*"}, f.links(stored.ID))
	})

	t.Run("an import without companies keeps the bulk path", func(t *testing.T) {
		email := f.email("bulk")
		answer := f.importOK([]map[string]any{{"email": email}, {"email": email, "first_name": "Last"}}, nil)
		assert.Len(t, answer.Operations, 1, "the bulk path keeps one line per address")
		stored, _ := f.byEmail(email)
		assert.Equal(t, "Last", stored.FirstName)
	})
	f.linksStayConsistent()
	f.identifiersAreUnique()
}

// moveDomain gives a domain to another company, in a statement of its own.
func (f *contactWriteFixture) moveDomain(d, companyID string) {
	f.t.Helper()
	f.exec(`UPDATE company_domains SET company_id = $2 WHERE domain = $1`, d, companyID)
}

// contacts.upsert and an import line with companies retry their whole transaction from the
// request: a contact that changed under the identity check, a domain that changed owner
// between the two reads of the identifiers, or a contact renamed between two attempts. The
// next attempt starts from a fresh copy of the request, never from the id an attempt that
// was rolled back left on it; the contact and its links are written once.
func TestUpsertWithCompaniesRetriesIdentityThenLinks(t *testing.T) {
	f := newContactWriteFixture(t)
	f.companies("retry-a", "retry-b")
	f.subscribeWebhook("w", "contact.created", "company.linked")

	retries := func() (func(context.Context, int), *atomic.Int32) {
		var n atomic.Int32
		return func(context.Context, int) { n.Add(1) }, &n
	}
	// moveOnce moves d to retry-b in the first attempt of the write, between its two reads.
	moveOnce := func(d string) *atomic.Int32 {
		var n atomic.Int32
		repository.SetContactLinksBetweenAliasReadsHook(func(context.Context, string) {
			if n.Add(1) == 1 {
				f.moveDomain(d, "retry-b")
			}
		})
		return &n
	}
	events := func(kind string) int {
		return f.count(`SELECT count(*) FROM webhook_deliveries WHERE subscription_id = 'w' AND event_type = $1`, kind)
	}

	t.Run("the identity check fails once, then the contact is updated", func(t *testing.T) {
		email, moved := f.email("checked"), f.email("checked-moved")
		id := f.created(fmt.Sprintf(`{"email": %q}`, email))
		hook, reached := once(func() string { return id }, func() { f.rename(id, moved) })
		repository.SetContactUpsertBeforeLockHook(hook)
		retry, retried := retries()
		repository.SetContactLinksBeforeRetryHook(retry)

		answer := f.upsert(fmt.Sprintf(`{"id": %q, "email": %q, "first_name": "Checked", "companies": [{"company_id": "retry-a"}]}`, id, email))
		repository.SetContactUpsertBeforeLockHook(nil)
		repository.SetContactLinksBeforeRetryHook(nil)

		require.Equal(t, int32(3), reached.Load(), "the first attempt, the rename, then the second attempt")
		assert.Equal(t, int32(1), retried.Load())
		require.Equalf(t, http.StatusOK, answer.Status, "%s", answer.Raw)
		assert.Equal(t, "update", answer.Action)
		assert.Equal(t, id, answer.ContactID)
		stored, _ := f.byID(id)
		assert.Equal(t, storedContact{ID: id, Email: email, FirstName: "Checked"}, stored)
		assert.Equal(t, []string{"retry-a*"}, f.links(id))
	})

	// createdAfterMove: an upsert by email alone that creates its contact, whose first attempt
	// is rolled back by a domain that changed owner.
	createdAfterMove := func(t *testing.T, write func(email, d string) (action, contactID string)) {
		email := f.email("created-" + uuid.NewString()[:6])
		d := strings.SplitN(email, "@", 2)[0] + ".example"
		f.exec(`INSERT INTO company_domains (domain, company_id, is_primary) VALUES ($1, 'retry-a', false)`, d)
		createdBefore, linkedBefore := events("contact.created"), events("company.linked")
		moves := moveOnce(d)
		retry, retried := retries()
		repository.SetContactLinksBeforeRetryHook(retry)

		action, contactID := write(email, d)
		repository.SetContactLinksBetweenAliasReadsHook(nil)
		repository.SetContactLinksBeforeRetryHook(nil)

		require.Equal(t, int32(2), moves.Load(), "two attempts reached the identifiers")
		assert.Equal(t, int32(1), retried.Load())
		assert.Equal(t, "create", action)
		stored, found := f.byEmail(email)
		require.True(t, found)
		assert.Equal(t, contactID, stored.ID)
		assert.Equal(t, []string{"retry-b*"}, f.links(stored.ID), "linked to the domain's owner at the second attempt")
		assert.Equal(t, 1, events("contact.created")-createdBefore, "the contact is written once")
		assert.Equal(t, 1, events("company.linked")-linkedBefore, "the link is written once")
	}

	// renamedBetweenAttempts: an upsert by email of an existing contact, whose first attempt
	// is rolled back by a domain that changed owner; the contact is renamed before the
	// second attempt, which creates a contact at the address and links it.
	renamedBetweenAttempts := func(t *testing.T, write func(email, d string) (action, contactID string)) {
		tag := uuid.NewString()[:6]
		email, moved := f.email("renamed-"+tag), f.email("renamed-moved-"+tag)
		d := strings.SplitN(email, "@", 2)[0] + ".example"
		f.exec(`INSERT INTO company_domains (domain, company_id, is_primary) VALUES ($1, 'retry-a', false)`, d)
		id := f.created(fmt.Sprintf(`{"email": %q, "first_name": "Kept"}`, email))
		moves := moveOnce(d)
		var retried atomic.Int32
		repository.SetContactLinksBeforeRetryHook(func(context.Context, int) {
			if retried.Add(1) == 1 {
				f.rename(id, moved)
			}
		})

		action, contactID := write(email, d)
		repository.SetContactLinksBetweenAliasReadsHook(nil)
		repository.SetContactLinksBeforeRetryHook(nil)

		require.Equal(t, int32(2), moves.Load())
		require.Equal(t, int32(1), retried.Load())
		assert.Equal(t, "create", action)
		stored, _ := f.byID(id)
		assert.Equal(t, storedContact{ID: id, Email: moved, FirstName: "Kept"}, stored, "the renamed contact keeps its new address")
		assert.Empty(t, f.links(id))
		newcomer, found := f.byEmail(email)
		require.True(t, found)
		assert.NotEqual(t, id, newcomer.ID)
		assert.Equal(t, contactID, newcomer.ID)
		assert.Equal(t, []string{"retry-b*"}, f.links(newcomer.ID))
	}

	byUpsert := func(t *testing.T) func(email, d string) (string, string) {
		return func(email, d string) (string, string) {
			answer := f.upsert(fmt.Sprintf(`{"email": %q, "companies": [{"domain": %q}]}`, email, d))
			require.Equalf(t, http.StatusOK, answer.Status, "%s", answer.Raw)
			return answer.Action, answer.ContactID
		}
	}
	byImport := func(t *testing.T) func(email, d string) (string, string) {
		return func(email, d string) (string, string) {
			answer := f.importOK([]map[string]any{{"email": email, "companies": []any{map[string]any{"domain": d}}}}, nil)
			require.Len(t, answer.Operations, 1)
			return answer.Operations[0].Action, answer.Operations[0].ContactID
		}
	}

	t.Run("contacts.upsert creates the contact at its second attempt", func(t *testing.T) { createdAfterMove(t, byUpsert(t)) })
	t.Run("contacts.upsert of a contact renamed between its attempts", func(t *testing.T) { renamedBetweenAttempts(t, byUpsert(t)) })
	t.Run("an import line creates the contact at its second attempt", func(t *testing.T) { createdAfterMove(t, byImport(t)) })
	t.Run("an import line of a contact renamed between its attempts", func(t *testing.T) { renamedBetweenAttempts(t, byImport(t)) })
	f.linksStayConsistent()
	f.identifiersAreUnique()
}

// contacts.upsert by id with a new email and companies: the contact.updated event carries
// both addresses, and the link events, sent at the commit, the new one.
func TestUpsertRenamingContactWithCompaniesEmitsNewEmail(t *testing.T) {
	f := newContactWriteFixture(t)
	f.companies("rename-a")
	old, renamed := f.email("old"), f.email("new")
	id := f.created(fmt.Sprintf(`{"email": %q}`, old))
	f.subscribeWebhook("w", "contact.updated", "company.linked")

	answer := f.upsert(fmt.Sprintf(`{"id": %q, "email": %q, "companies": [{"company_id": "rename-a"}]}`, id, renamed))
	require.Equalf(t, http.StatusOK, answer.Status, "%s", answer.Raw)
	assert.Equal(t, "update", answer.Action)
	assert.Equal(t, id, answer.ContactID)
	assert.Equal(t, renamed, answer.Email)

	byKind := map[string][]map[string]any{}
	for _, e := range f.webhookEvents("w") {
		byKind[e.Kind] = append(byKind[e.Kind], e.Payload)
	}
	require.Len(t, byKind["contact.updated"], 1, "one contact.updated")
	require.Len(t, byKind["company.linked"], 1, "one company.linked")
	updated := byKind["contact.updated"][0]
	assert.Equal(t, old, updated["previous_email"])
	assert.Equal(t, renamed, updated["contact"].(map[string]any)["email"])
	linked := byKind["company.linked"][0]
	assert.Equal(t, renamed, linked["email"], "the link event carries the address at the commit")
	assert.Equal(t, id, linked["contact_id"])
	assert.Equal(t, []string{"rename-a*"}, f.links(id))
}
