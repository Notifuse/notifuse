//go:build integration
// +build integration

package integration

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/repository"
)

// fixedContact inserts a contact with the id given and links it to the companies given.
func (f fanOutAPIFixture) fixedContact(t *testing.T, id, email string, companies ...string) {
	t.Helper()
	_, err := f.db.Exec(`INSERT INTO contacts (id, email) VALUES ($1::uuid, $2)`, id, email)
	require.NoError(t, err)
	for _, c := range companies {
		_, err := f.db.Exec(`INSERT INTO contact_companies (contact_id, company_id, is_primary, source) VALUES ($1::uuid, $2, false, 'api')`, id, c)
		require.NoError(t, err)
	}
}

// reverseOrderContacts inserts n contacts linked to the company, their ids in the reverse
// order of their insertion, and returns their emails in insertion order and their ids sorted.
func (f fanOutAPIFixture) reverseOrderContacts(t *testing.T, companyID string, n int) (emails, ids []string) {
	t.Helper()
	for i := 0; i < n; i++ {
		ids = append(ids, uuid.NewString())
	}
	sort.Strings(ids)
	for i := 0; i < n; i++ {
		email := fmt.Sprintf("bulk-%03d@example.test", i)
		f.fixedContact(t, ids[n-1-i], email, companyID)
		emails = append(emails, email)
	}
	return emails, ids
}

// apiCall is an API request running in its own goroutine.
type apiCall struct {
	done   chan struct{}
	status int
	body   string
	err    error
}

func (f fanOutAPIFixture) goPost(endpoint string, body map[string]any) *apiCall {
	c := &apiCall{done: make(chan struct{})}
	body["workspace_id"] = f.ws
	go func() {
		defer close(c.done)
		resp, err := f.h.client.Post(endpoint, body)
		if err != nil {
			c.err = err
			return
		}
		defer func() { _ = resp.Body.Close() }()
		raw, _ := io.ReadAll(resp.Body)
		c.status, c.body = resp.StatusCode, string(raw)
	}()
	return c
}

func (c *apiCall) wait(t *testing.T) (int, string) {
	t.Helper()
	select {
	case <-c.done:
	case <-time.After(60 * time.Second):
		require.FailNow(t, "the request did not finish")
	}
	require.NoError(t, c.err)
	return c.status, c.body
}

// waitersBlockedBy waits until at least n backends wait on a lock the backend pid holds.
func waitersBlockedBy(t *testing.T, f fanOutAPIFixture, pid, n int) {
	t.Helper()
	require.Eventually(t, func() bool {
		var got int
		require.NoError(t, f.db.QueryRow(`SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND $1 = ANY(pg_blocking_pids(pid))`, pid).Scan(&got))
		return got >= n
	}, 15*time.Second, 20*time.Millisecond, "%d backends wait for %d", n, pid)
}

// waitForBlockedBy waits until a backend, other than the given ones, whose statement contains
// fragment (any statement when empty) waits for a lock one of them holds, and returns its pid.
func waitForBlockedBy(t *testing.T, db *sql.DB, fragment string, pids ...int) int {
	t.Helper()
	list := make([]int64, len(pids))
	for i, p := range pids {
		list[i] = int64(p)
	}
	var pid int
	require.Eventually(t, func() bool {
		err := db.QueryRow(`SELECT pid FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'
			AND NOT (pid = ANY($1)) AND pg_blocking_pids(pid) && $1::int[] AND ($2 = '' OR strpos(query, $2) > 0) LIMIT 1`,
			pq.Array(list), fragment).Scan(&pid)
		if errors.Is(err, sql.ErrNoRows) {
			return false
		}
		require.NoError(t, err)
		return true
	}, 15*time.Second, 20*time.Millisecond, "a backend running %q waits for %v", fragment, pids)
	return pid
}

func bulkImportLines(emails []string, firstName string) []map[string]any {
	lines := make([]map[string]any, len(emails))
	for i, e := range emails {
		lines[i] = map[string]any{"email": e, "first_name": firstName}
	}
	return lines
}

// A fan-out batch stopped after its first queue row, its contacts held, while link writers,
// an import with companies and a bulk import of contacts of the batch run: they wait for the
// batch at most, and no deadlock happens.
func TestUnlinkDuringCompanyFanOutKeepsNoDeadlock(t *testing.T) {
	const pauseKey = 71101
	f := newFanOutAPIFixture(t)
	links := repository.NewContactCompanyRepository(f.suite.ServerManager.GetApp().GetWorkspaceRepository())
	acme := f.company(t, &domain.Company{Name: "Acme"})
	beta := f.company(t, &domain.Company{Name: "Beta"})
	c := []string{"00000000-0000-0000-0000-000000000001", "00000000-0000-0000-0000-000000000002", "00000000-0000-0000-0000-000000000003", "00000000-0000-0000-0000-000000000004"}
	for i, id := range c {
		f.fixedContact(t, id, fmt.Sprintf("c%d@example.test", i), acme)
	}
	bulk, _ := f.reverseOrderContacts(t, acme, 200)
	_, err := f.db.Exec(`DELETE FROM contact_segment_queue`)
	require.NoError(t, err)
	f.requestRefresh(t, acme)

	release := holdAdvisory(t, f.db, pauseKey)
	installQueuePause(t, f.db, c[1], "segment_swept_revision", pauseKey)
	before := deadlockCount(t, f.db)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	batch := f.goFanOut(ctx, nil)
	fanPID := waitForAdvisoryWaiter(t, f.db, pauseKey)

	unlink := goLink(func() (domain.ContactLinkResult, error) {
		return links.WriteContactLinks(context.Background(), f.ws, domain.ContactLinkRequest{Operation: domain.ContactLinkOperationUnlink,
			Contact: domain.ContactDesignation{ContactID: c[0]}, Entries: []domain.ContactCompanyEntry{companyEntry(acme)}, Source: domain.ContactCompanySourceAPI})
	})
	link := goLink(func() (domain.ContactLinkResult, error) {
		return links.WriteContactLinks(context.Background(), f.ws, domain.ContactLinkRequest{Operation: domain.ContactLinkOperationLink,
			Contact: domain.ContactDesignation{ContactID: c[1]}, Entries: []domain.ContactCompanyEntry{primaryCompanyEntry(beta)}, Source: domain.ContactCompanySourceAPI})
	})
	imported := f.goPost("/api/contacts.import", map[string]any{"contacts": []map[string]any{
		{"email": "c2@example.test", "first_name": "Changed", "companies": []any{map[string]any{"company_id": beta}}},
		{"email": "c3@example.test", "companies": []any{map[string]any{"company_id": acme}}},
	}})
	bulkImported := f.goPost("/api/contacts.import", map[string]any{"contacts": bulkImportLines(bulk, "Bulk")})

	// Three writers wait for the batch: the unlink of its first contact on the batch's queue
	// row, the import with companies and the bulk import on the contacts the batch holds.
	waitersBlockedBy(t, f, fanPID, 3)
	waitForBlockedBy(t, f.db, "FROM contacts c WHERE c.email = ANY", fanPID)
	release()

	done := <-batch
	require.NoError(t, done.err)
	assert.Equal(t, domain.CompanyBackgroundDone, done.attempt.Outcome)
	_, err = unlink.wait(t)
	require.NoError(t, err)
	_, err = link.wait(t)
	require.NoError(t, err)
	status, body := imported.wait(t)
	require.Equal(t, http.StatusOK, status, body)
	status, body = bulkImported.wait(t)
	require.Equal(t, http.StatusOK, status, body)

	assert.Zero(t, deadlockCount(t, f.db)-before, "no deadlock")
	assert.Empty(t, f.links(t, c[0]), "unlinked")
	assert.Equal(t, []string{beta}, f.explicitPrimaries(t, c[1]))
	assert.Equal(t, 200, f.count(t, `SELECT count(*) FROM contacts WHERE first_name = 'Bulk'`))
	assert.Equal(t, 1, f.count(t, `SELECT count(*) FROM contacts WHERE email = 'c2@example.test' AND first_name = 'Changed'`))
}

// liveLinkAutomation creates and activates an automation started by event on every company.
func (f fanOutAPIFixture) liveLinkAutomation(t *testing.T, event string) string {
	t.Helper()
	s := &segmentFlow{companyAPIHarness: f.h, suite: f.suite, f: f.companyBackgroundFixture}
	return s.createLinkAutomation(event, "", nil)
}

// A link write stopped before its commit, holding contact b's queue row; a fan-out of X, which
// holds a's queue row and waits for b's; and a link write or a change of main company on a,
// which waits for the fan-out on a's queue row before it enrols anyone. Everything finishes, no
// deadlock happens and each contact is enrolled once. The same with, in place of the stopped
// link, a session that writes queue rows in contact order without locking the contacts.
func TestLinkDuringFanOutAndAutomationEnrolKeepsNoDeadlock(t *testing.T) {
	for _, tc := range []struct {
		name       string
		holder     string // "link": a link of b stopped before its commit; "sorted writer": a test session
		aWriter    string // "link" or "set primary"
		automation string
	}{
		{"stopped link, then link", "link", "link", "company.linked"},
		{"stopped link, then main company", "link", "set primary", "company.link_updated"},
		{"sorted writer, then link", "sorted writer", "link", "company.linked"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFanOutAPIFixture(t)
			links := repository.NewContactCompanyRepository(f.suite.ServerManager.GetApp().GetWorkspaceRepository())
			x := f.company(t, &domain.Company{Name: "X"})
			y := f.company(t, &domain.Company{Name: "Y"})
			a, b := "00000000-0000-0000-0000-00000000000a", "00000000-0000-0000-0000-00000000000b"
			f.fixedContact(t, a, "a@example.test", x)
			f.fixedContact(t, b, "b@example.test", x)
			if tc.aWriter == "set primary" {
				_, err := f.db.Exec(`INSERT INTO contact_companies (contact_id, company_id, is_primary, source, created_at) VALUES ($1::uuid, $2, false, 'api', NOW() + INTERVAL '1 minute')`, a, y)
				require.NoError(t, err)
			}
			automation := f.liveLinkAutomation(t, tc.automation)
			linkedB := f.liveLinkAutomation(t, "company.linked")
			_, err := f.db.Exec(`DELETE FROM contact_segment_queue`)
			require.NoError(t, err)
			f.requestRefresh(t, x)
			before := deadlockCount(t, f.db)

			// 1. b's queue row held.
			var holderDone func() error
			holderReached := make(chan struct{})
			holderRelease := make(chan struct{})
			switch tc.holder {
			case "link":
				stopBeforeCommit(t, b, func() {
					close(holderReached)
					<-holderRelease
				})
				l := goLink(func() (domain.ContactLinkResult, error) {
					return links.WriteContactLinks(context.Background(), f.ws, domain.ContactLinkRequest{Operation: domain.ContactLinkOperationLink,
						Contact: domain.ContactDesignation{ContactID: b}, Entries: []domain.ContactCompanyEntry{companyEntry(y)}, Source: domain.ContactCompanySourceAPI})
				})
				holderDone = func() error { _, err := l.wait(t); return err }
				<-holderReached
			case "sorted writer":
				tx, err := f.db.Begin()
				require.NoError(t, err)
				_, err = tx.Exec(`INSERT INTO contact_segment_queue (contact_id, queued_at) SELECT id, NOW() FROM contacts WHERE id = $1::uuid ORDER BY id
					ON CONFLICT (contact_id) DO UPDATE SET queued_at = EXCLUDED.queued_at`, b)
				require.NoError(t, err)
				holderDone = func() error { <-holderRelease; return tx.Commit() }
			}

			// 2. The fan-out of X takes a's row and waits for b's.
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			batch := f.goFanOut(ctx, nil)
			fanPID := waitForLockWaiter(t, f.db, "segment_swept_revision")

			// 3. The writer on a waits for the fan-out on a's queue row.
			aWrite := goLink(func() (domain.ContactLinkResult, error) {
				op, entry := domain.ContactLinkOperationLink, companyEntry(y)
				if tc.aWriter == "set primary" {
					op = domain.ContactLinkOperationSetPrimary
				}
				return links.WriteContactLinks(context.Background(), f.ws, domain.ContactLinkRequest{Operation: op,
					Contact: domain.ContactDesignation{ContactID: a}, Entries: []domain.ContactCompanyEntry{entry}, Source: domain.ContactCompanySourceAPI})
			})
			waitersBlockedBy(t, f, fanPID, 1)
			assert.Zero(t, f.count(t, `SELECT count(*) FROM contact_automations WHERE contact_id = $1::uuid`, a), "nobody enrolled a while it waits")

			close(holderRelease)
			require.NoError(t, holderDone())
			done := <-batch
			require.NoError(t, done.err)
			assert.Equal(t, domain.CompanyBackgroundDone, done.attempt.Outcome)
			_, err = aWrite.wait(t)
			require.NoError(t, err)

			assert.Zero(t, deadlockCount(t, f.db)-before, "no deadlock")
			assert.Equal(t, 1, f.count(t, `SELECT count(*) FROM contact_automations WHERE automation_id = $1 AND contact_id = $2::uuid`, automation, a), "a enrolled once")
			if tc.holder == "link" {
				assert.Equal(t, 1, f.count(t, `SELECT count(*) FROM contact_automations WHERE automation_id = $1 AND contact_id = $2::uuid`, linkedB, b), "b enrolled once")
			}
			var stats string
			require.NoError(t, f.db.QueryRow(`SELECT stats::text FROM automations WHERE id = $1`, automation).Scan(&stats))
			var parsed map[string]any
			require.NoError(t, json.Unmarshal([]byte(stats), &parsed))
			// The stopped link of b to Y fires company.linked too, so that automation also enrolled b.
			wantEnrolled := 1
			if tc.holder == "link" && tc.automation == "company.linked" {
				wantEnrolled = 2
			}
			assert.EqualValues(t, wantEnrolled, parsed["enrolled"], "the automation counted each enrolment once")
		})
	}
}

// A bulk import of existing contacts whose ids run in the reverse order of the file, while a
// third party writes their queue rows in contact order without locking the contacts and waits
// in its statement behind a test session: no deadlock, both finish.
func TestBulkImportDuringSortedQueueWriterKeepsNoDeadlock(t *testing.T) {
	f := newFanOutAPIFixture(t)
	acme := f.company(t, &domain.Company{Name: "Acme"})
	emails, ids := f.reverseOrderContacts(t, acme, 200)
	_, err := f.db.Exec(`DELETE FROM contact_segment_queue`)
	require.NoError(t, err)
	before := deadlockCount(t, f.db)

	holder, err := f.db.Begin()
	require.NoError(t, err)
	t.Cleanup(func() { _ = holder.Rollback() })
	_, err = holder.Exec(`INSERT INTO contact_segment_queue (contact_id, queued_at) VALUES ($1::uuid, NOW())`, ids[1])
	require.NoError(t, err)

	sorted := make(chan error, 1)
	go func() {
		_, err := f.db.Exec(`INSERT INTO contact_segment_queue (contact_id, queued_at)
			SELECT id, NOW() FROM contacts WHERE id = ANY($1::uuid[]) ORDER BY id
			ON CONFLICT (contact_id) DO UPDATE SET queued_at = EXCLUDED.queued_at`, "{"+joinComma(ids)+"}")
		sorted <- err
	}()
	sortedPID := waitForLockWaiter(t, f.db, "SELECT id, NOW() FROM contacts WHERE id = ANY")
	var holderPID int
	require.NoError(t, holder.QueryRow(`SELECT pg_backend_pid()`).Scan(&holderPID))

	// The import waits, for the sorted writer or the test's session, before the session commits.
	imported := f.goPost("/api/contacts.import", map[string]any{"contacts": bulkImportLines(emails, "Bulk")})
	importPID := waitForBlockedBy(t, f.db, "", sortedPID, holderPID)
	assert.NotEqual(t, sortedPID, importPID)
	require.NoError(t, holder.Commit())

	require.NoError(t, <-sorted)
	status, body := imported.wait(t)
	require.Equal(t, http.StatusOK, status, body)
	assert.Zero(t, deadlockCount(t, f.db)-before, "no deadlock")
	assert.Equal(t, 200, f.count(t, `SELECT count(*) FROM contacts WHERE first_name = 'Bulk'`))
}

func joinComma(ids []string) string {
	out := ""
	for i, id := range ids {
		if i > 0 {
			out += ","
		}
		out += id
	}
	return out
}

var _ sync.Mutex
