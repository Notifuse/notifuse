//go:build integration
// +build integration

package integration

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/repository"
)

// Statements of the link writers, as pg_stat_activity shows them: a waiter is recognised by
// the statement it waits in, a holder by the statement it runs or ran last.
const (
	linkLockByID      = "FROM contacts WHERE id = $1::uuid FOR NO KEY UPDATE"
	linkLockByEmail   = "FROM contacts WHERE email = $1 FOR NO KEY UPDATE"
	upsertLockByID    = "FROM contacts c WHERE c.id = $1 FOR UPDATE"
	linkWrite         = "contact_companies"
	linkPrimaryUpdate = "UPDATE contact_companies SET is_primary"
	linkDelete        = "DELETE FROM contact_companies"
	contactRename     = "UPDATE contacts"
)

// linkRaces holds the repositories the link races call.
type linkRaces struct {
	links    domain.ContactCompanyRepository
	contacts domain.ContactRepository
	ctx      context.Context
}

func newLinkRaces(t *testing.T) (linkRaces, func(t *testing.T) companyRepoFixture) {
	suite, fixture := newCompanyRepoSuite(t)
	app := suite.ServerManager.GetApp()
	return linkRaces{
		links:    repository.NewContactCompanyRepository(app.GetWorkspaceRepository()),
		contacts: app.GetContactRepository(),
		ctx:      context.Background(),
	}, fixture
}

func (r linkRaces) write(f companyRepoFixture, op domain.ContactLinkOperation, designation domain.ContactDesignation, entries ...domain.ContactCompanyEntry) (domain.ContactLinkResult, error) {
	return r.links.WriteContactLinks(r.ctx, f.ws, domain.ContactLinkRequest{
		Operation: op, Contact: designation, Entries: entries, Source: domain.ContactCompanySourceAPI,
	})
}

func (r linkRaces) upsert(f companyRepoFixture, contact *domain.Contact, entries ...domain.ContactCompanyEntry) (domain.ContactLinkResult, error) {
	return r.links.WriteContactLinks(r.ctx, f.ws, domain.ContactLinkRequest{
		Operation: domain.ContactLinkOperationUpsert, Upsert: contact, Entries: entries, Source: domain.ContactCompanySourceAPI,
	})
}

// effectivePrimary is the company the contact's reads give as its primary ("" without links).
func (r linkRaces) effectivePrimary(t *testing.T, f companyRepoFixture, contactID string) string {
	t.Helper()
	got, err := r.links.ListContactCompanies(r.ctx, f.ws, []string{contactID})
	require.NoError(t, err)
	for _, c := range got[contactID] {
		if c.IsPrimary {
			return c.CompanyID
		}
	}
	return ""
}

func companyEntry(id string) domain.ContactCompanyEntry {
	return domain.ContactCompanyEntry{Company: domain.CompanyRef{ID: id}}
}

func primaryCompanyEntry(id string) domain.ContactCompanyEntry {
	return domain.ContactCompanyEntry{Company: domain.CompanyRef{ID: id}, SetPrimary: boolp(true)}
}

// explicitPrimaries lists the companies whose link to the contact is flagged primary.
func (f companyRepoFixture) explicitPrimaries(t *testing.T, contactID string) []string {
	t.Helper()
	var out []string
	for id, l := range f.links(t, contactID) {
		if l.IsPrimary {
			out = append(out, id)
		}
	}
	return out
}

// linkAged writes a link in SQL, created some time ago, so that the oldest link is known.
func (f companyRepoFixture) linkAged(t *testing.T, contactID, companyID string, primary bool, age time.Duration) {
	t.Helper()
	f.linkAt(t, contactID, companyID, primary, nil, time.Now().Add(-age))
}

// clearDeliveries forgets the webhook deliveries of the set-up, so that a test reads only those
// of the race.
func (f companyRepoFixture) clearDeliveries(t *testing.T) {
	t.Helper()
	_, err := f.db.Exec(`DELETE FROM webhook_deliveries`)
	require.NoError(t, err)
}

// waitBlockedBy waits until a backend running a statement that contains waiting waits on a
// lock held by a backend whose statement contains one of holding: the proof that the interleaving the
// test forces really happened. It reports a failure without stopping the test, so that what
// the racing call then does is still checked.
func waitBlockedBy(t *testing.T, f companyRepoFixture, waiting string, holding ...string) bool {
	t.Helper()
	return assert.Eventually(t, func() bool {
		var n int
		err := f.db.QueryRow(`SELECT count(*) FROM pg_stat_activity w
			JOIN pg_stat_activity h ON h.pid = ANY(pg_blocking_pids(w.pid))
			WHERE w.datname = current_database() AND w.wait_event_type = 'Lock'
			  AND strpos(w.query, $1) > 0
			  AND EXISTS (SELECT 1 FROM unnest($2::text[]) AS f(fragment) WHERE strpos(h.query, f.fragment) > 0)`,
			waiting, pq.Array(holding)).Scan(&n)
		return err == nil && n > 0
	}, 10*time.Second, 20*time.Millisecond, "a backend running %q waits for one running any of %q", waiting, holding)
}

// asyncLink is a link write running in its own goroutine.
type asyncLink struct {
	res  domain.ContactLinkResult
	err  error
	done chan struct{}
}

func goLink(fn func() (domain.ContactLinkResult, error)) *asyncLink {
	a := &asyncLink{done: make(chan struct{})}
	go func() {
		defer close(a.done)
		a.res, a.err = fn()
	}()
	return a
}

func (a *asyncLink) wait(t *testing.T) (domain.ContactLinkResult, error) {
	t.Helper()
	select {
	case <-a.done:
	case <-time.After(30 * time.Second):
		require.FailNow(t, "the racing write did not finish")
	}
	return a.res, a.err
}

// stopBeforeCommit stops the first link write of the contact that reaches its commit, with its
// locks and its link writes, runs during, and lets it commit once during returns. The returned
// function tells whether the writer was stopped.
func stopBeforeCommit(t *testing.T, contactID string, during func()) func() bool {
	t.Helper()
	var armed, reached atomic.Bool
	armed.Store(true)
	repository.SetContactLinksBeforeCommitHook(func(_ context.Context, id string) {
		if id != contactID || !armed.CompareAndSwap(true, false) {
			return
		}
		reached.Store(true)
		during()
	})
	t.Cleanup(func() { repository.SetContactLinksBeforeCommitHook(nil) })
	return reached.Load
}

// holdRename starts renaming the contact through contacts.upsert and stops it inside its
// UPDATE, once it holds the contact's row: the returned function lets it commit and returns
// its error.
func (r linkRaces) holdRename(t *testing.T, f companyRepoFixture, contactID, to string) func() error {
	t.Helper()
	gate := holdRows(t, r.ctx, f.db, "contacts", "UPDATE", uuidIs("OLD.id", contactID))
	done := make(chan error, 1)
	go func() {
		_, err := r.contacts.UpsertContact(r.ctx, f.ws, &domain.Contact{ID: contactID, Email: to})
		done <- err
	}()
	gate.waitHeld("the rename holds the contact, stopped inside its UPDATE")
	return func() error {
		gate.open()
		select {
		case err := <-done:
			return err
		case <-time.After(30 * time.Second):
			require.FailNow(t, "the rename did not finish")
			return nil
		}
	}
}

func TestSetPrimaryDuringSetPrimaryKeepsOnePrimary(t *testing.T) {
	races, fixture := newLinkRaces(t)
	setPrimary := func(f companyRepoFixture, contactID, companyID string) (domain.ContactLinkResult, error) {
		return races.write(f, domain.ContactLinkOperationSetPrimary, domain.ContactDesignation{ContactID: contactID}, companyEntry(companyID))
	}

	t.Run("two companies: the second waits on the contact, the last one wins alone", func(t *testing.T) {
		f := fixture(t)
		ada := f.contact(t, "ada@example.test")
		a := f.company(t, &domain.Company{Name: "A"})
		b := f.company(t, &domain.Company{Name: "B"})
		c := f.company(t, &domain.Company{Name: "C"})
		f.linkAged(t, ada, a, true, 3*time.Second)
		f.linkAged(t, ada, b, false, 2*time.Second)
		f.linkAged(t, ada, c, false, time.Second)
		f.subscribe(t, "links", "company.link_updated")

		var second *asyncLink
		stopped := stopBeforeCommit(t, ada, func() {
			second = goLink(func() (domain.ContactLinkResult, error) { return setPrimary(f, ada, c) })
			waitBlockedBy(t, f, linkLockByID, linkPrimaryUpdate)
		})
		res, err := setPrimary(f, ada, b)
		require.True(t, stopped(), "the first set_primary stopped before its commit")
		require.NoError(t, err)
		assert.Equal(t, domain.ContactLinkStatusUpdated, res.Status)
		res, err = second.wait(t)
		require.NoError(t, err, "the second set_primary waited, then read the committed primary")
		assert.Equal(t, domain.ContactLinkStatusUpdated, res.Status)

		assert.Equal(t, []string{c}, f.explicitPrimaries(t, ada), "one explicit primary, the last one")
		assert.Equal(t, c, races.effectivePrimary(t, f, ada))
		got := map[string]int{}
		for _, e := range f.deliveries(t, "links") {
			got[e.Payload["company"].(map[string]any)["id"].(string)+":"+map[bool]string{true: "primary", false: "secondary"}[e.Payload["is_primary"] == true]]++
		}
		assert.Equal(t, map[string]int{a + ":secondary": 1, b + ":primary": 1, b + ":secondary": 1, c + ":primary": 1}, got,
			"each set_primary moved the primary once")
	})

	t.Run("the same company: the second finds it primary already", func(t *testing.T) {
		f := fixture(t)
		ada := f.contact(t, "ada@example.test")
		a := f.company(t, &domain.Company{Name: "A"})
		b := f.company(t, &domain.Company{Name: "B"})
		f.linkAged(t, ada, a, true, 2*time.Second)
		f.linkAged(t, ada, b, false, time.Second)
		f.subscribe(t, "links", "company.link_updated")

		var second *asyncLink
		stopped := stopBeforeCommit(t, ada, func() {
			second = goLink(func() (domain.ContactLinkResult, error) { return setPrimary(f, ada, b) })
			waitBlockedBy(t, f, linkLockByID, linkPrimaryUpdate)
		})
		_, err := setPrimary(f, ada, b)
		require.True(t, stopped())
		require.NoError(t, err)
		res, err := second.wait(t)
		require.NoError(t, err)
		assert.Equal(t, domain.ContactLinkStatusUnchanged, res.Status)
		assert.Equal(t, []string{b}, f.explicitPrimaries(t, ada))
		assert.Len(t, f.deliveries(t, "links"), 2, "only the first set_primary wrote")
	})
}

func TestLinkPrimaryDuringSetPrimaryKeepsOnePrimary(t *testing.T) {
	races, fixture := newLinkRaces(t)

	// The contact's explicit primary is Z, and it is linked to B; A is not linked yet.
	setUp := func(t *testing.T) (f companyRepoFixture, ada, z, a, b string) {
		f = fixture(t)
		ada = f.contact(t, "ada@example.test")
		z = f.company(t, &domain.Company{Name: "Z"})
		a = f.company(t, &domain.Company{Name: "A"})
		b = f.company(t, &domain.Company{Name: "B"})
		f.linkAged(t, ada, z, true, 2*time.Second)
		f.linkAged(t, ada, b, false, time.Second)
		f.subscribe(t, "links", "company.linked", "company.link_updated")
		return f, ada, z, a, b
	}
	link := func(f companyRepoFixture, ada, a string) (domain.ContactLinkResult, error) {
		return races.write(f, domain.ContactLinkOperationLink, domain.ContactDesignation{ContactID: ada}, primaryCompanyEntry(a))
	}
	setPrimary := func(f companyRepoFixture, ada, b string) (domain.ContactLinkResult, error) {
		return races.write(f, domain.ContactLinkOperationSetPrimary, domain.ContactDesignation{Email: "ada@example.test"}, companyEntry(b))
	}

	t.Run("a link with set_primary holds the contact: set_primary waits, then moves the primary", func(t *testing.T) {
		f, ada, z, a, b := setUp(t)
		var second *asyncLink
		stopped := stopBeforeCommit(t, ada, func() {
			second = goLink(func() (domain.ContactLinkResult, error) { return setPrimary(f, ada, b) })
			waitBlockedBy(t, f, linkLockByEmail, linkWrite)
		})
		res, err := link(f, ada, a)
		require.True(t, stopped(), "the link stopped before its commit")
		require.NoError(t, err)
		assert.Equal(t, domain.ContactLinkStatusLinked, res.Status)
		res, err = second.wait(t)
		require.NoError(t, err, "set_primary read the link's primary under the contact's lock")
		assert.Equal(t, domain.ContactLinkStatusUpdated, res.Status)

		assert.Equal(t, []string{b}, f.explicitPrimaries(t, ada))
		assert.Equal(t, b, races.effectivePrimary(t, f, ada))
		assert.Len(t, f.links(t, ada), 3)
		assert.False(t, f.links(t, ada)[z].IsPrimary)
	})

	t.Run("set_primary holds the contact: the link waits, then takes the primary", func(t *testing.T) {
		f, ada, z, a, b := setUp(t)
		var second *asyncLink
		stopped := stopBeforeCommit(t, ada, func() {
			second = goLink(func() (domain.ContactLinkResult, error) { return link(f, ada, a) })
			waitBlockedBy(t, f, linkLockByID, linkPrimaryUpdate)
		})
		res, err := setPrimary(f, ada, b)
		require.True(t, stopped(), "set_primary stopped before its commit")
		require.NoError(t, err)
		assert.Equal(t, domain.ContactLinkStatusUpdated, res.Status)
		res, err = second.wait(t)
		require.NoError(t, err, "the link read set_primary's primary under the contact's lock")
		assert.Equal(t, domain.ContactLinkStatusLinked, res.Status)

		assert.Equal(t, []string{a}, f.explicitPrimaries(t, ada))
		assert.Equal(t, a, races.effectivePrimary(t, f, ada))
		got := f.links(t, ada)
		assert.False(t, got[z].IsPrimary)
		assert.False(t, got[b].IsPrimary)
	})
}

func TestSetPrimaryDuringUnlinkKeepsEffectivePrimary(t *testing.T) {
	races, fixture := newLinkRaces(t)

	// A is the explicit primary and the oldest link, then B, then C.
	setUp := func(t *testing.T) (f companyRepoFixture, ada, a, b, c string) {
		f = fixture(t)
		ada = f.contact(t, "ada@example.test")
		a = f.company(t, &domain.Company{Name: "A"})
		b = f.company(t, &domain.Company{Name: "B"})
		c = f.company(t, &domain.Company{Name: "C"})
		f.linkAged(t, ada, a, true, 3*time.Second)
		f.linkAged(t, ada, b, false, 2*time.Second)
		f.linkAged(t, ada, c, false, time.Second)
		return f, ada, a, b, c
	}
	designation := domain.ContactDesignation{Email: "ada@example.test"}
	unlink := func(f companyRepoFixture, companyID string) func() (domain.ContactLinkResult, error) {
		return func() (domain.ContactLinkResult, error) {
			return races.write(f, domain.ContactLinkOperationUnlink, designation, companyEntry(companyID))
		}
	}
	setPrimary := func(f companyRepoFixture, companyID string) func() (domain.ContactLinkResult, error) {
		return func() (domain.ContactLinkResult, error) {
			return races.write(f, domain.ContactLinkOperationSetPrimary, designation, companyEntry(companyID))
		}
	}

	// race stops first before its commit, runs second meanwhile, and checks that second waited on
	// the contact for first.
	race := func(t *testing.T, f companyRepoFixture, ada string, first, second func() (domain.ContactLinkResult, error), firstHolds string) (firstRes domain.ContactLinkResult, firstErr error, secondRes domain.ContactLinkResult, secondErr error) {
		var other *asyncLink
		stopped := stopBeforeCommit(t, ada, func() {
			other = goLink(second)
			waitBlockedBy(t, f, linkLockByEmail, firstHolds)
		})
		firstRes, firstErr = first()
		require.True(t, stopped(), "the first writer stopped before its commit")
		secondRes, secondErr = other.wait(t)
		return
	}

	t.Run("unlink of the explicit primary during set_primary of another", func(t *testing.T) {
		f, ada, a, b, c := setUp(t)
		r1, e1, r2, e2 := race(t, f, ada, setPrimary(f, b), unlink(f, a), linkPrimaryUpdate)
		require.NoError(t, e1)
		assert.Equal(t, domain.ContactLinkStatusUpdated, r1.Status)
		require.NoError(t, e2)
		assert.Equal(t, domain.ContactLinkStatusUnlinked, r2.Status)
		assert.ElementsMatch(t, []string{b, c}, keys(f.links(t, ada)))
		assert.Equal(t, []string{b}, f.explicitPrimaries(t, ada))
		assert.Equal(t, b, races.effectivePrimary(t, f, ada))
	})

	t.Run("set_primary of another during unlink of the explicit primary", func(t *testing.T) {
		f, ada, _, b, c := setUp(t)
		r1, e1, r2, e2 := race(t, f, ada, unlink(f, f.explicitPrimaries(t, ada)[0]), setPrimary(f, b), linkDelete)
		require.NoError(t, e1)
		assert.Equal(t, domain.ContactLinkStatusUnlinked, r1.Status)
		require.NoError(t, e2)
		assert.Equal(t, domain.ContactLinkStatusUpdated, r2.Status)
		assert.ElementsMatch(t, []string{b, c}, keys(f.links(t, ada)))
		assert.Equal(t, []string{b}, f.explicitPrimaries(t, ada))
		assert.Equal(t, b, races.effectivePrimary(t, f, ada))
	})

	t.Run("unlink of the company set_primary is promoting: no explicit primary, the oldest link is effective", func(t *testing.T) {
		f, ada, a, b, c := setUp(t)
		r1, e1, r2, e2 := race(t, f, ada, setPrimary(f, b), unlink(f, b), linkPrimaryUpdate)
		require.NoError(t, e1)
		assert.Equal(t, domain.ContactLinkStatusUpdated, r1.Status)
		require.NoError(t, e2)
		assert.Equal(t, domain.ContactLinkStatusUnlinked, r2.Status)
		assert.ElementsMatch(t, []string{a, c}, keys(f.links(t, ada)))
		assert.Empty(t, f.explicitPrimaries(t, ada), "an unlinked primary promotes nobody")
		assert.Equal(t, a, races.effectivePrimary(t, f, ada), "the oldest visible link")
	})

	t.Run("set_primary of a company being unlinked finds no link and keeps the primary", func(t *testing.T) {
		f, ada, a, b, c := setUp(t)
		r1, e1, _, e2 := race(t, f, ada, unlink(f, b), setPrimary(f, b), linkDelete)
		require.NoError(t, e1)
		assert.Equal(t, domain.ContactLinkStatusUnlinked, r1.Status)
		assert.ErrorIs(t, e2, domain.ErrContactNotLinked)
		assert.ElementsMatch(t, []string{a, c}, keys(f.links(t, ada)))
		assert.Equal(t, []string{a}, f.explicitPrimaries(t, ada))
		assert.Equal(t, a, races.effectivePrimary(t, f, ada))
	})
}

func keys(m map[string]linkRow) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestLinkDuringContactUpsertKeepsBothWrites(t *testing.T) {
	races, fixture := newLinkRaces(t)

	setUp := func(t *testing.T) (f companyRepoFixture, ada, a, b string) {
		f = fixture(t)
		ada = f.contact(t, "ada@example.test")
		a = f.company(t, &domain.Company{Name: "A"})
		b = f.company(t, &domain.Company{Name: "B"})
		f.subscribe(t, "links", "company.linked")
		return f, ada, a, b
	}
	upsert := func(f companyRepoFixture, a string) func() (domain.ContactLinkResult, error) {
		return func() (domain.ContactLinkResult, error) {
			return races.upsert(f, &domain.Contact{Email: "ada@example.test", FirstName: ns("Ada")}, companyEntry(a))
		}
	}
	link := func(f companyRepoFixture, designation domain.ContactDesignation, b string) func() (domain.ContactLinkResult, error) {
		return func() (domain.ContactLinkResult, error) {
			return races.write(f, domain.ContactLinkOperationLink, designation, companyEntry(b))
		}
	}
	firstName := func(t *testing.T, f companyRepoFixture, id string) string {
		var name *string
		require.NoError(t, f.db.QueryRow(`SELECT first_name FROM contacts WHERE id = $1::uuid`, id).Scan(&name))
		if name == nil {
			return ""
		}
		return *name
	}

	t.Run("the upsert holds the contact: the link waits, then links too", func(t *testing.T) {
		f, ada, a, b := setUp(t)
		var other *asyncLink
		stopped := stopBeforeCommit(t, ada, func() {
			other = goLink(link(f, domain.ContactDesignation{Email: "ada@example.test"}, b))
			waitBlockedBy(t, f, linkLockByEmail, linkWrite)
		})
		res, err := upsert(f, a)()
		require.True(t, stopped(), "the upsert stopped before its commit")
		require.NoError(t, err)
		assert.False(t, res.ContactCreated)
		assert.Equal(t, ada, res.ContactID)
		assert.Equal(t, domain.ContactLinkStatusLinked, res.Status)
		res, err = other.wait(t)
		require.NoError(t, err)
		assert.Equal(t, domain.ContactLinkStatusLinked, res.Status)

		assert.Equal(t, "Ada", firstName(t, f, ada), "the profile the upsert wrote")
		got := f.links(t, ada)
		require.Len(t, got, 2)
		assert.True(t, got[a].IsPrimary, "the first link of a contact without companies")
		assert.False(t, got[b].IsPrimary)
		assert.Equal(t, []string{"company.linked", "company.linked"}, kinds(f.deliveries(t, "links")))
	})

	t.Run("the link holds the contact: the upsert waits, then writes its profile and link", func(t *testing.T) {
		f, ada, a, b := setUp(t)
		var other *asyncLink
		stopped := stopBeforeCommit(t, ada, func() {
			other = goLink(upsert(f, a))
			waitBlockedBy(t, f, upsertLockByID, linkWrite)
		})
		res, err := link(f, domain.ContactDesignation{ContactID: ada}, b)()
		require.True(t, stopped(), "the link stopped before its commit")
		require.NoError(t, err)
		assert.Equal(t, domain.ContactLinkStatusLinked, res.Status)
		res, err = other.wait(t)
		require.NoError(t, err)
		assert.False(t, res.ContactCreated)
		assert.Equal(t, domain.ContactLinkStatusLinked, res.Status)

		assert.Equal(t, "Ada", firstName(t, f, ada))
		got := f.links(t, ada)
		require.Len(t, got, 2)
		assert.True(t, got[b].IsPrimary, "the link committed first")
		assert.False(t, got[a].IsPrimary)
		assert.Equal(t, 1, f.count(t, `SELECT count(*) FROM contacts WHERE email = 'ada@example.test'`), "no second contact")
	})
}

func TestRenameDuringLinkKeepsLinksOnContact(t *testing.T) {
	races, fixture := newLinkRaces(t)

	cases := []struct {
		name      string
		op        domain.ContactLinkOperation
		entry     func(k, l, m string) domain.ContactCompanyEntry
		status    domain.ContactLinkStatus
		event     string
		wantLinks func(k, l, m string) []string
	}{
		{"link", domain.ContactLinkOperationLink, func(_, _, m string) domain.ContactCompanyEntry { return companyEntry(m) },
			domain.ContactLinkStatusLinked, "company.linked", func(k, l, m string) []string { return []string{k, l, m} }},
		{"unlink", domain.ContactLinkOperationUnlink, func(_, l, _ string) domain.ContactCompanyEntry { return companyEntry(l) },
			domain.ContactLinkStatusUnlinked, "company.unlinked", func(k, _, _ string) []string { return []string{k} }},
		{"set_primary", domain.ContactLinkOperationSetPrimary, func(_, l, _ string) domain.ContactCompanyEntry { return companyEntry(l) },
			domain.ContactLinkStatusUpdated, "company.link_updated", func(k, l, _ string) []string { return []string{k, l} }},
	}
	for _, tc := range cases {
		t.Run(tc.name+" waits for the rename: by the old email it finds nobody, by contact_id it writes", func(t *testing.T) {
			f := fixture(t)
			x := f.contact(t, "x@example.test")
			k := f.company(t, &domain.Company{Name: "K"})
			l := f.company(t, &domain.Company{Name: "L"})
			m := f.company(t, &domain.Company{Name: "M"})
			f.linkAged(t, x, k, true, 2*time.Second)
			f.linkAged(t, x, l, false, time.Second)
			f.subscribe(t, "links", tc.event)
			f.clearDeliveries(t)

			release := races.holdRename(t, f, x, "y@example.test")
			byEmail := goLink(func() (domain.ContactLinkResult, error) {
				return races.write(f, tc.op, domain.ContactDesignation{Email: "x@example.test"}, tc.entry(k, l, m))
			})
			waitBlockedBy(t, f, linkLockByEmail, contactRename)
			byID := goLink(func() (domain.ContactLinkResult, error) {
				return races.write(f, tc.op, domain.ContactDesignation{ContactID: x}, tc.entry(k, l, m))
			})
			// Behind the rename, or queued behind the call by email on the same row.
			waitBlockedBy(t, f, linkLockByID, contactRename, linkLockByEmail)
			require.NoError(t, release(), "the rename commits")

			_, err := byEmail.wait(t)
			assert.ErrorIs(t, err, domain.ErrContactNotFound, "the address the contact left designates nobody")
			res, err := byID.wait(t)
			require.NoError(t, err)
			assert.Equal(t, tc.status, res.Status)
			assert.Equal(t, x, res.ContactID)
			assert.Equal(t, "y@example.test", res.Email, "the email read under the lock")

			assert.ElementsMatch(t, tc.wantLinks(k, l, m), keys(f.links(t, x)), "the links stay on the contact through its rename")
			assert.Equal(t, 1, f.count(t, `SELECT count(*) FROM contacts WHERE id = $1::uuid AND email = 'y@example.test'`, x))
			got := f.deliveries(t, "links")
			require.NotEmpty(t, got, "the write by contact_id sent its event")
			for _, e := range got {
				assert.Equal(t, "y@example.test", e.Payload["email"], "the event carries the new email")
				assert.Equal(t, x, e.Payload["contact_id"])
			}
			assert.Contains(t, f.timelineKinds(t, x), tc.event, "recorded on the contact's timeline")
		})
	}
}

func TestLinkByEmailAndIdMismatchReturnsIdentityConflict(t *testing.T) {
	races, fixture := newLinkRaces(t)
	f := fixture(t)
	ada := f.contact(t, "ada@example.test")
	bob := f.contact(t, "bob@example.test")
	a := f.company(t, &domain.Company{Name: "A"})
	b := f.company(t, &domain.Company{Name: "B"})
	link := func(designation domain.ContactDesignation, companyID string) (domain.ContactLinkResult, error) {
		return races.write(f, domain.ContactLinkOperationLink, designation, companyEntry(companyID))
	}
	isIdentityConflict := func(err error) bool {
		var identity *domain.ErrContactIdentityConflict
		return errors.As(err, &identity)
	}

	for _, op := range []domain.ContactLinkOperation{domain.ContactLinkOperationLink, domain.ContactLinkOperationUnlink, domain.ContactLinkOperationSetPrimary} {
		_, err := races.write(f, op, domain.ContactDesignation{ContactID: ada, Email: "bob@example.test"}, companyEntry(a))
		assert.True(t, isIdentityConflict(err), "%s: contact_id of one contact, email of another: %v", op, err)
	}
	_, err := link(domain.ContactDesignation{ContactID: ada, Email: "nobody@example.test"}, a)
	assert.True(t, isIdentityConflict(err), "a known contact_id with an email nobody holds: %v", err)
	_, err = link(domain.ContactDesignation{ContactID: "0b3a5c9e-0000-4000-8000-000000000001", Email: "ada@example.test"}, a)
	assert.ErrorIs(t, err, domain.ErrContactNotFound, "an unknown contact_id, whatever the email")
	assert.Empty(t, f.links(t, ada), "nothing written")
	assert.Empty(t, f.links(t, bob))

	res, err := link(domain.ContactDesignation{ContactID: ada, Email: "ADA@Example.TEST"}, a)
	require.NoError(t, err, "the same contact, the email in another case")
	assert.Equal(t, domain.ContactLinkStatusLinked, res.Status)
	assert.Equal(t, "ada@example.test", res.Email)

	res, err = link(domain.ContactDesignation{Email: "BOB@EXAMPLE.TEST"}, a)
	require.NoError(t, err, "an email in capitals finds the contact")
	assert.Equal(t, bob, res.ContactID)
	res, err = link(domain.ContactDesignation{ContactID: "  " + toUpper(bob) + " "}, b)
	require.NoError(t, err, "a contact_id in capitals finds the contact")
	assert.Equal(t, bob, res.ContactID)
	assert.Equal(t, domain.ContactLinkStatusLinked, res.Status)

	for _, designation := range []domain.ContactDesignation{{ContactID: "not-a-uuid"}, {ContactID: "not-a-uuid", Email: "ada@example.test"}} {
		_, err = link(designation, b)
		assert.ErrorIs(t, err, domain.ErrContactNotFound, "a contact_id that is not a UUID designates nobody")
		var pqErr *pq.Error
		assert.False(t, errors.As(err, &pqErr), "no SQL error: %v", err)
	}

	// A rename in progress: the call waits for it, then reads the new email under the lock.
	release := races.holdRename(t, f, ada, "ada.new@example.test")
	during := goLink(func() (domain.ContactLinkResult, error) {
		return link(domain.ContactDesignation{ContactID: ada, Email: "ada@example.test"}, b)
	})
	waitBlockedBy(t, f, linkLockByID, contactRename)
	require.NoError(t, release())
	_, err = during.wait(t)
	assert.True(t, isIdentityConflict(err), "as if the call came after the rename: %v", err)
	assert.Equal(t, []string{a}, keys(f.links(t, ada)), "nothing written by the conflict")
}

func toUpper(s string) string {
	out := []byte(s)
	for i, c := range out {
		if c >= 'a' && c <= 'z' {
			out[i] = c - 'a' + 'A'
		}
	}
	return string(out)
}

func TestLinkAliasResolvedFromOneSnapshot(t *testing.T) {
	races, fixture := newLinkRaces(t)
	ctx := context.Background()

	// Two companies, P and Q. In the state "P" P holds the external_id crm-x and the domain
	// xcorp.io; in the state "Q" Q holds both. A link that names crm-x and xcorp.io designates one
	// company in each state; a map read from two snapshots could designate both.
	type world struct {
		f      companyRepoFixture
		p, q   string
		atP    bool
		toggle func(t *testing.T)
	}
	setUp := func(t *testing.T) *world {
		w := &world{f: fixture(t), atP: true}
		w.p = w.f.company(t, &domain.Company{Name: "P", ExternalID: ns("crm-x"), Domains: []string{"xcorp.io"}})
		w.q = w.f.company(t, &domain.Company{Name: "Q", ExternalID: ns("crm-q"), Domains: []string{"qcorp.io"}})
		upsert := func(t *testing.T, id, externalID, d string) {
			_, _, err := w.f.repo.UpsertCompany(ctx, w.f.ws, &domain.Company{ID: id, ExternalID: ns(externalID), Domains: []string{d}}, domain.UpsertCompanyOptions{})
			require.NoError(t, err)
		}
		// Each move is a pair of companies.upsert, the holder first, so that each commits.
		w.toggle = func(t *testing.T) {
			if w.atP {
				upsert(t, w.p, "crm-p", "pcorp.io")
				upsert(t, w.q, "crm-x", "xcorp.io")
			} else {
				upsert(t, w.q, "crm-q", "qcorp.io")
				upsert(t, w.p, "crm-x", "xcorp.io")
			}
			w.atP = !w.atP
		}
		return w
	}
	entries := []domain.ContactCompanyEntry{
		{Company: domain.CompanyRef{ExternalID: "crm-x"}},
		{Company: domain.CompanyRef{Domain: "xcorp.io"}},
	}
	// moveAfterReads moves the aliases after each of the first n reads of the contact's link.
	moveAfterReads := func(t *testing.T, w *world, contactID string, n int) *atomic.Int32 {
		var reads atomic.Int32
		repository.SetContactLinksAfterAliasReadHook(func(_ context.Context, id string, _ int) {
			if id != contactID {
				return
			}
			if int(reads.Add(1)) <= n {
				w.toggle(t)
			}
		})
		t.Cleanup(func() { repository.SetContactLinksAfterAliasReadHook(nil) })
		return &reads
	}

	t.Run("aliases moved during both reads of two attempts: the third links one company", func(t *testing.T) {
		w := setUp(t)
		ada := w.f.contact(t, "ada@example.test")
		reads := moveAfterReads(t, w, ada, 4)

		res, err := races.write(w.f, domain.ContactLinkOperationLink, domain.ContactDesignation{ContactID: ada}, entries...)
		require.NoError(t, err)
		assert.Equal(t, domain.ContactLinkStatusLinked, res.Status)
		assert.GreaterOrEqual(t, int(reads.Load()), 6, "two attempts started again, the third read the aliases twice")
		require.True(t, w.atP, "four moves bring the aliases back to P")
		got := w.f.links(t, ada)
		assert.Equal(t, []string{w.p}, keys(got), "both aliases resolved in one snapshot: one company")
		assert.True(t, got[w.p].IsPrimary)
	})

	t.Run("aliases moved during every read: alias conflict and nothing written", func(t *testing.T) {
		w := setUp(t)
		ada := w.f.contact(t, "ada@example.test")
		// The queue holds one row per contact: emptied, so that a row the write left would show.
		_, err := w.f.db.Exec(`DELETE FROM contact_segment_queue`)
		require.NoError(t, err)
		reads := moveAfterReads(t, w, ada, 1000)

		_, err = races.write(w.f, domain.ContactLinkOperationLink, domain.ContactDesignation{ContactID: ada}, entries...)
		assert.ErrorIs(t, err, domain.ErrCompanyAliasConflict)
		assert.Equal(t, 6, int(reads.Load()), "three attempts, two reads each")
		assert.Empty(t, w.f.links(t, ada))
		assert.Zero(t, w.f.count(t, `SELECT count(*) FROM contact_segment_queue WHERE contact_id = $1::uuid`, ada), "no queue row")
	})
}

func TestLinkCommitErrorReturnsNoResult(t *testing.T) {
	suite, fixture := newCompanyRepoSuite(t)
	links := repository.NewContactCompanyRepository(suite.ServerManager.GetApp().GetWorkspaceRepository())
	ctx := context.Background()

	// install makes the commit of any link write fail in a deferred trigger that runs after
	// the timeline and webhook triggers (deferred triggers of one event run in name order): its
	// message says whether it saw their rows, written in the same transaction.
	install := func(t *testing.T, f companyRepoFixture) {
		t.Helper()
		for _, statement := range []string{
			`CREATE FUNCTION zz_fail_link_commit() RETURNS trigger AS $$
			BEGIN
				IF EXISTS (SELECT 1 FROM contact_timeline WHERE contact_id = NEW.contact_id AND entity_type = 'contact_company')
				   AND EXISTS (SELECT 1 FROM webhook_deliveries WHERE event_type = 'company.linked') THEN
					RAISE EXCEPTION 'injected after the timeline and the delivery';
				END IF;
				RAISE EXCEPTION 'injected before the timeline or the delivery';
			END $$ LANGUAGE plpgsql`,
			`CREATE CONSTRAINT TRIGGER zz_fail_link_commit AFTER INSERT ON contact_companies DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION zz_fail_link_commit()`,
		} {
			_, err := f.db.Exec(statement)
			require.NoError(t, err)
		}
	}
	nothingKept := func(t *testing.T, f companyRepoFixture, queuedBefore int) {
		t.Helper()
		assert.Zero(t, f.count(t, `SELECT count(*) FROM contact_companies`), "no link")
		assert.Zero(t, f.count(t, `SELECT count(*) FROM contact_timeline WHERE entity_type = 'contact_company'`), "no timeline entry")
		assert.Empty(t, f.deliveries(t, "links"), "no webhook delivery")
		assert.Equal(t, queuedBefore, f.count(t, `SELECT count(*) FROM contact_segment_queue`), "no queue row")
	}

	t.Run("link: the error, and no linked result", func(t *testing.T) {
		f := fixture(t)
		f.subscribe(t, "links", "company.linked")
		ada := f.contact(t, "ada@example.test")
		acme := f.company(t, &domain.Company{Name: "Acme"})
		install(t, f)
		// The queue holds one row per contact: emptied, so that a row the write left would show.
		_, err := f.db.Exec(`DELETE FROM contact_segment_queue`)
		require.NoError(t, err)
		queued := 0

		res, err := links.WriteContactLinks(ctx, f.ws, domain.ContactLinkRequest{
			Operation: domain.ContactLinkOperationLink, Contact: domain.ContactDesignation{ContactID: ada},
			Entries: []domain.ContactCompanyEntry{companyEntry(acme)}, Source: domain.ContactCompanySourceAPI,
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "injected after the timeline and the delivery", "the deferred triggers wrote, then the commit failed")
		assert.Empty(t, res.Status, "no result for a write that did not commit")
		assert.Zero(t, res.DerivedLinks)
		nothingKept(t, f, queued)
	})

	t.Run("upsert: neither the contact nor its links", func(t *testing.T) {
		f := fixture(t)
		f.subscribe(t, "links", "company.linked")
		acme := f.company(t, &domain.Company{Name: "Acme"})
		install(t, f)
		// The queue holds one row per contact: emptied, so that a row the write left would show.
		_, err := f.db.Exec(`DELETE FROM contact_segment_queue`)
		require.NoError(t, err)
		queued := 0

		res, err := links.WriteContactLinks(ctx, f.ws, domain.ContactLinkRequest{
			Operation: domain.ContactLinkOperationUpsert, Upsert: &domain.Contact{Email: "new@example.test", FirstName: ns("Neo")},
			Entries: []domain.ContactCompanyEntry{companyEntry(acme)}, Source: domain.ContactCompanySourceAPI,
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "injected after the timeline and the delivery")
		assert.Empty(t, res.Status)
		assert.False(t, res.ContactCreated, "no contact reported created")
		assert.Empty(t, res.ContactID, "no id of a contact that does not exist")
		assert.Zero(t, f.count(t, `SELECT count(*) FROM contacts WHERE email = 'new@example.test'`), "the contact was rolled back")
		nothingKept(t, f, queued)
	})

	t.Run("through the API: an error result, never linked", func(t *testing.T) {
		h := newCompanyAPIHarness(t, suite)
		f := companyRepoFixture{repo: repository.NewCompanyRepository(suite.ServerManager.GetApp().GetWorkspaceRepository()), ws: h.ws, db: h.db}
		f.subscribe(t, "links", "company.linked")
		f.contact(t, "ada@example.test")
		acme := f.company(t, &domain.Company{Name: "Acme"})
		install(t, f)
		// The queue holds one row per contact: emptied, so that a row the write left would show.
		_, err := f.db.Exec(`DELETE FROM contact_segment_queue`)
		require.NoError(t, err)
		queued := 0

		code, body := h.post("/api/companies.link", map[string]any{"company_id": acme, "contacts": []map[string]any{{"email": "ada@example.test"}}})
		require.Equal(t, 200, code, body)
		assert.Equal(t, []string{"error"}, resultStatuses(t, body))

		code, body = h.post("/api/contacts.upsert", map[string]any{"contact": map[string]any{
			"email": "new@example.test", "companies": []map[string]any{{"company_id": acme}},
		}})
		assert.GreaterOrEqual(t, code, 400, body)
		assert.Zero(t, f.count(t, `SELECT count(*) FROM contacts WHERE email = 'new@example.test'`))
		nothingKept(t, f, queued)
	})

	t.Run("an automation enrolled by the link is rolled back with it", func(t *testing.T) {
		h := newCompanyAPIHarness(t, suite)
		f := companyRepoFixture{repo: repository.NewCompanyRepository(suite.ServerManager.GetApp().GetWorkspaceRepository()), ws: h.ws, db: h.db}
		ada := f.contact(t, "ada@example.test")
		acme := f.company(t, &domain.Company{Name: "Acme"})
		flow := &segmentFlow{companyAPIHarness: h, suite: suite, f: companyBackgroundFixture{companyRepoFixture: f}}
		automation := flow.createLinkAutomation("company.linked", "", nil)
		// The commit fails after the automation's trigger enrolled the contact in the same
		// transaction.
		for _, statement := range []string{
			`CREATE FUNCTION zz_fail_link_commit() RETURNS trigger AS $$
			BEGIN
				IF EXISTS (SELECT 1 FROM contact_automations WHERE contact_id = NEW.contact_id) THEN
					RAISE EXCEPTION 'injected after the enrolment';
				END IF;
				RAISE EXCEPTION 'injected before the enrolment';
			END $$ LANGUAGE plpgsql`,
			`CREATE CONSTRAINT TRIGGER zz_fail_link_commit AFTER INSERT ON contact_companies DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION zz_fail_link_commit()`,
		} {
			_, err := f.db.Exec(statement)
			require.NoError(t, err)
		}

		_, err := links.WriteContactLinks(ctx, f.ws, domain.ContactLinkRequest{
			Operation: domain.ContactLinkOperationLink, Contact: domain.ContactDesignation{ContactID: ada},
			Entries: []domain.ContactCompanyEntry{companyEntry(acme)}, Source: domain.ContactCompanySourceAPI,
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "injected after the enrolment", "the automation enrolled the contact, then the commit failed")
		assert.Zero(t, f.count(t, `SELECT count(*) FROM contact_automations`), "no enrolment kept")
		assert.Zero(t, f.count(t, `SELECT count(*) FROM contact_companies`), "no link kept")
		assert.Zero(t, f.count(t, `SELECT COALESCE((stats->>'enrolled')::int, 0) FROM automations WHERE id = $1`, automation), "the automation counted no enrolment")
	})
}

// Two contacts change their main company in opposite directions, A to B and B to A, while two
// live automations enrol every company.link_updated, one on A and one on B. Each commit runs
// its deferred link triggers in the order it wrote the links, so the two enrolments lock the
// automations' rows in opposite orders. Both commits are held after their first enrolment,
// then released together: PostgreSQL ends one with a deadlock, its write retries, and both
// contacts end with their new main company, each enrolled once in each automation.
func TestSetPrimaryCrossedDuringAutomationEnrolRetriesDeadlock(t *testing.T) {
	suite, _ := newCompanyRepoSuite(t)
	links := repository.NewContactCompanyRepository(suite.ServerManager.GetApp().GetWorkspaceRepository())
	h := newCompanyAPIHarness(t, suite)
	f := companyRepoFixture{repo: repository.NewCompanyRepository(suite.ServerManager.GetApp().GetWorkspaceRepository()), ws: h.ws, db: h.db}
	a := f.company(t, &domain.Company{Name: "A"})
	b := f.company(t, &domain.Company{Name: "B"})
	first := f.contact(t, "first@example.test")
	second := f.contact(t, "second@example.test")
	f.linkAged(t, first, a, true, time.Hour)
	f.linkAged(t, first, b, false, time.Hour)
	f.linkAged(t, second, b, true, time.Hour)
	f.linkAged(t, second, a, false, time.Hour)
	flow := &segmentFlow{companyAPIHarness: h, suite: suite, f: companyBackgroundFixture{companyRepoFixture: f}}
	onA := flow.createLinkAutomation("company.link_updated", a, nil)
	onB := flow.createLinkAutomation("company.link_updated", b, nil)

	// A contact's second enrolment of a transaction waits for the advisory lock the test holds.
	const key = 717171
	for _, stmt := range []string{
		`CREATE FUNCTION test_hold_second_enrolment() RETURNS trigger AS $$
		BEGIN
			IF EXISTS (SELECT 1 FROM contact_automations WHERE contact_id = NEW.contact_id) THEN
				PERFORM pg_advisory_xact_lock_shared(717171);
			END IF;
			RETURN NEW;
		END; $$ LANGUAGE plpgsql`,
		`CREATE TRIGGER test_hold_second_enrolment BEFORE INSERT ON contact_automations FOR EACH ROW EXECUTE FUNCTION test_hold_second_enrolment()`,
	} {
		_, err := f.db.Exec(stmt)
		require.NoError(t, err)
	}
	release := holdAdvisory(t, f.db, key)
	var deadlocks int64
	require.NoError(t, f.db.QueryRow(`SELECT deadlocks FROM pg_stat_database WHERE datname = current_database()`).Scan(&deadlocks))

	var retries atomic.Int32
	repository.SetContactLinksBeforeRetryHook(func(ctx context.Context, attempt int) { retries.Add(1) })
	t.Cleanup(func() { repository.SetContactLinksBeforeRetryHook(nil) })

	setPrimary := func(contactID, companyID string) chan error {
		done := make(chan error, 1)
		go func() {
			_, err := links.WriteContactLinks(context.Background(), f.ws, domain.ContactLinkRequest{
				Operation: domain.ContactLinkOperationSetPrimary, Contact: domain.ContactDesignation{ContactID: contactID},
				Entries: []domain.ContactCompanyEntry{{Company: domain.CompanyRef{ID: companyID}}}, Source: domain.ContactCompanySourceAPI,
			})
			done <- err
		}()
		return done
	}
	toB := setPrimary(first, b)
	toA := setPrimary(second, a)

	// Both commits hold the row of their first automation and wait at their second enrolment.
	deadline := time.Now().Add(15 * time.Second)
	for f.count(t, `SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND NOT granted AND objid = $1`, key) < 2 {
		require.True(t, time.Now().Before(deadline), "both commits wait at their second enrolment")
		time.Sleep(20 * time.Millisecond)
	}
	release()

	require.NoError(t, <-toB)
	require.NoError(t, <-toA)
	assert.Equal(t, int32(1), retries.Load(), "one write retried")
	assert.Eventually(t, func() bool {
		var n int64
		return f.db.QueryRow(`SELECT deadlocks FROM pg_stat_database WHERE datname = current_database()`).Scan(&n) == nil && n > deadlocks
	}, 15*time.Second, 200*time.Millisecond, "PostgreSQL detected the deadlock")

	assert.Equal(t, []string{b}, f.explicitPrimaries(t, first))
	assert.Equal(t, []string{a}, f.explicitPrimaries(t, second))
	for _, automation := range []string{onA, onB} {
		for _, contact := range []string{first, second} {
			assert.Equal(t, 1, f.count(t, `SELECT count(*) FROM contact_automations WHERE automation_id = $1 AND contact_id = $2::uuid`, automation, contact), "each contact enrolled once")
		}
		assert.Equal(t, 2, f.count(t, `SELECT COALESCE((stats->>'enrolled')::int, 0) FROM automations WHERE id = $1`, automation), "each enrolment counted once")
	}
}
