//go:build integration
// +build integration

package integration

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/repository"
)

// upsertCallKey marks the context of the call a test stops in the upsert hook, so that the
// hook can tell it from the calls the test makes while it is stopped.
type upsertCallKey struct{}

func markedUpsert() context.Context {
	return context.WithValue(context.Background(), upsertCallKey{}, true)
}

func isMarkedUpsert(ctx context.Context) bool {
	marked, _ := ctx.Value(upsertCallKey{}).(bool)
	return marked
}

func TestUpsertCompanyDuringUpsertKeepsOneCompany(t *testing.T) {
	_, fixture := newCompanyRepoSuite(t)
	t.Cleanup(func() { repository.SetCompanyUpsertAfterResolveHook(nil) })

	// Two creations by the same external_id resolve to nothing; the second one's insert meets
	// the first one's row on the external_id index and starts again, then updates it.
	t.Run("two empty resolutions of one external_id end in one company", func(t *testing.T) {
		f := fixture(t)
		var mu sync.Mutex
		var outerCalls, emptyResolutions int
		var inner *domain.Company
		repository.SetCompanyUpsertAfterResolveHook(func(ctx context.Context, _ string) {
			stored := f.count(t, `SELECT count(*) FROM companies WHERE external_id = 'crm-race' AND deleting_at IS NULL`)
			mu.Lock()
			if stored == 0 {
				emptyResolutions++
			}
			first := false
			if isMarkedUpsert(ctx) {
				outerCalls++
				first = outerCalls == 1
			}
			mu.Unlock()
			if first {
				created, isNew, err := f.repo.UpsertCompany(context.Background(), f.ws, &domain.Company{Name: "First", ExternalID: ns("crm-race")}, domain.UpsertCompanyOptions{})
				require.NoError(t, err)
				require.True(t, isNew)
				inner = created
			}
		})
		t.Cleanup(func() { repository.SetCompanyUpsertAfterResolveHook(nil) })

		got, isNew, err := f.repo.UpsertCompany(markedUpsert(), f.ws, &domain.Company{Name: "Second", ExternalID: ns("crm-race"), City: ns("Nantes")}, domain.UpsertCompanyOptions{})
		require.NoError(t, err)
		require.NotNil(t, inner)
		assert.Equal(t, 2, emptyResolutions, "the stopped call and the call made meanwhile both resolved to nothing")
		assert.Equal(t, 2, outerCalls, "the stopped call started again once")
		assert.False(t, isNew, "the second call updates the company the first one created")
		assert.Equal(t, inner.ID, got.ID)
		assert.Equal(t, "Second", got.Name)
		assert.Equal(t, "Nantes", got.City.String)
		assert.Equal(t, 1, f.count(t, `SELECT count(*) FROM companies`))
	})

	// The resolution sees a domain free; another call gives it to a new company before the
	// target is locked. The revalidation under the lock sees the change and the call starts
	// again, which now refuses the domain, naming its owner, and writes nothing.
	t.Run("a domain taken between the resolution and the lock is refused at the next attempt", func(t *testing.T) {
		f := fixture(t)
		x := f.company(t, &domain.Company{Name: "X", ExternalID: ns("crm-x"), Domains: []string{"x.com"}})
		var outerCalls int
		var y string
		repository.SetCompanyUpsertAfterResolveHook(func(ctx context.Context, _ string) {
			if !isMarkedUpsert(ctx) {
				return
			}
			outerCalls++
			if outerCalls == 1 {
				y = f.company(t, &domain.Company{Name: "Y", Domains: []string{"moved.com"}})
			}
		})
		t.Cleanup(func() { repository.SetCompanyUpsertAfterResolveHook(nil) })

		_, _, err := f.repo.UpsertCompany(markedUpsert(), f.ws, &domain.Company{ExternalID: ns("crm-x"), Domains: []string{"x.com", "moved.com"}, City: ns("Lille")}, domain.UpsertCompanyOptions{})
		var taken *domain.ErrCompanyDomainTaken
		require.True(t, errors.As(err, &taken), "got %v", err)
		assert.Equal(t, "moved.com", taken.Domain)
		assert.Equal(t, y, taken.CompanyID)
		// The second attempt refuses at its resolution, before the hook.
		assert.Equal(t, 1, outerCalls)
		all, primary := f.domains(t, x)
		assert.Equal(t, []string{"x.com"}, all)
		assert.Equal(t, "x.com", primary)
		assert.Zero(t, f.count(t, `SELECT count(*) FROM companies WHERE id = $1 AND city IS NOT NULL`, x), "nothing written to X")
		assert.Equal(t, int64(0), f.revision(t, x))
	})

	// A call by domain alone resolves to the domain's owner; the domain moves to another
	// company before the lock. The call starts again and updates the domain's new owner.
	t.Run("a call by domain follows the domain moved between the resolution and the lock", func(t *testing.T) {
		f := fixture(t)
		x := f.company(t, &domain.Company{Name: "X", Domains: []string{"d.com"}})
		var outerCalls int
		var y string
		repository.SetCompanyUpsertAfterResolveHook(func(ctx context.Context, _ string) {
			if !isMarkedUpsert(ctx) {
				return
			}
			outerCalls++
			if outerCalls == 1 {
				_, _, err := f.repo.UpsertCompany(context.Background(), f.ws, &domain.Company{ID: x, Domains: []string{}}, domain.UpsertCompanyOptions{})
				require.NoError(t, err)
				y = f.company(t, &domain.Company{Name: "Y", Domains: []string{"d.com"}})
			}
		})
		t.Cleanup(func() { repository.SetCompanyUpsertAfterResolveHook(nil) })

		got, isNew, err := f.repo.UpsertCompany(markedUpsert(), f.ws, &domain.Company{Domains: []string{"d.com"}, City: ns("Brest")}, domain.UpsertCompanyOptions{})
		require.NoError(t, err)
		assert.False(t, isNew)
		assert.Equal(t, y, got.ID, "the domain's owner at the second attempt")
		assert.Equal(t, 2, outerCalls)
		assert.Equal(t, "Brest", got.City.String)
		assert.Zero(t, f.count(t, `SELECT count(*) FROM companies WHERE id = $1 AND city IS NOT NULL`, x), "nothing written to the old owner")
	})

	// Two creations claim x.com and y.com, listed in opposite orders. Both insert their
	// domains in domain order, so the second waits on the first's x.com and never holds y.com
	// while the first wants it: no circular wait. A test trigger stops each insert before its
	// second domain until the test lets it go. The second then finds both domains taken,
	// resolves again and updates the company the first one created.
	t.Run("crossed domain lists wait in domain order", func(t *testing.T) {
		f := fixture(t)
		_, err := f.db.Exec(`CREATE FUNCTION hold_second_company_domain() RETURNS trigger AS $$
			BEGIN
				IF NEW.domain IN ('x.com', 'y.com') THEN
					IF current_setting('notifuse_test.domain_seen', true) = 'on' THEN
						PERFORM pg_advisory_xact_lock_shared(73101);
					END IF;
					PERFORM set_config('notifuse_test.domain_seen', 'on', true);
				END IF;
				RETURN NEW;
			END; $$ LANGUAGE plpgsql`)
		require.NoError(t, err)
		_, err = f.db.Exec(`CREATE TRIGGER hold_second_company_domain BEFORE INSERT ON company_domains FOR EACH ROW EXECUTE FUNCTION hold_second_company_domain()`)
		require.NoError(t, err)
		t.Cleanup(func() { _, _ = f.db.Exec(`DROP TRIGGER IF EXISTS hold_second_company_domain ON company_domains`) })

		gate := holdAdvisoryLock(t, f.db, 73101)
		deadlocksBefore := deadlockCount(t, f.db)
		watch := watchForCircularWait(t, f.db)

		type outcome struct {
			company *domain.Company
			err     error
		}
		results := make(chan outcome, 2)
		upsert := func(name string, domains []string) {
			c, _, err := f.repo.UpsertCompany(context.Background(), f.ws, &domain.Company{Name: name, Domains: domains}, domain.UpsertCompanyOptions{})
			results <- outcome{c, err}
		}
		go upsert("Ascending", []string{"x.com", "y.com"})
		first := waitForAdvisoryWaiter(t, f.db, 73101)
		go upsert("Descending", []string{"y.com", "x.com"})
		second := waitForLockWaiterOtherThan(t, f.db, "INSERT INTO company_domains", first)
		assert.Contains(t, blockingPIDs(t, f.db, second), first, "the second insert waits for the first one's x.com")
		assert.Equal(t, "transactionid", waitingLockType(t, f.db, second), "it waits on the first transaction, not on the gate")

		gate.release()
		ids := map[string]bool{}
		for i := 0; i < 2; i++ {
			select {
			case r := <-results:
				require.NoError(t, r.err)
				ids[r.company.ID] = true
			case <-time.After(15 * time.Second):
				require.FailNow(t, "the two upserts did not finish")
			}
		}
		watch.assertNone(t)
		assert.Equal(t, deadlocksBefore, deadlockCount(t, f.db), "no deadlock detected")
		assert.Len(t, ids, 1, "both calls end on the same company")
		assert.Equal(t, 1, f.count(t, `SELECT count(*) FROM companies`))
		assert.Equal(t, 1, f.count(t, `SELECT count(*) FROM companies WHERE name = 'Descending'`), "the second call updated it")
		assert.Equal(t, 1, f.count(t, `SELECT count(DISTINCT company_id) FROM company_domains WHERE domain IN ('x.com', 'y.com')`))
	})
}

func TestCompanyUpsertByDomainOnlyFindsExisting(t *testing.T) {
	_, fixture := newCompanyRepoSuite(t)
	ctx := context.Background()

	// Two concurrent creations by the same domain alone are
	// TestCompanyUpsertDuringConcurrentCreateUpdatesTheNewCompany.

	t.Run("an import replayed with only the domain finds the same company", func(t *testing.T) {
		f := fixture(t)
		first, isNew, err := f.repo.UpsertCompany(ctx, f.ws, &domain.Company{Name: "Acme", Domains: []string{"acme.com"}}, domain.UpsertCompanyOptions{})
		require.NoError(t, err)
		require.True(t, isNew)
		again, isNew, err := f.repo.UpsertCompany(ctx, f.ws, &domain.Company{Name: "Acme", Domains: []string{"ACME.com"}}, domain.UpsertCompanyOptions{})
		require.NoError(t, err)
		assert.False(t, isNew)
		assert.Equal(t, first.ID, again.ID)
		assert.Equal(t, 1, f.count(t, `SELECT count(*) FROM companies`))
	})

	t.Run("a free domain listed before a taken one is refused and writes nothing", func(t *testing.T) {
		f := fixture(t)
		owner := f.company(t, &domain.Company{Name: "Owner", Domains: []string{"taken.com"}})
		_, _, err := f.repo.UpsertCompany(ctx, f.ws, &domain.Company{Name: "New", Domains: []string{"free.com", "taken.com"}}, domain.UpsertCompanyOptions{})
		var taken *domain.ErrCompanyDomainTaken
		require.True(t, errors.As(err, &taken), "got %v", err)
		assert.Equal(t, "taken.com", taken.Domain)
		assert.Equal(t, owner, taken.CompanyID)
		assert.Equal(t, 1, f.count(t, `SELECT count(*) FROM companies`))
		all, _ := f.domains(t, owner)
		assert.Equal(t, []string{"taken.com"}, all, "the owner keeps its domains")
		assert.Zero(t, f.count(t, `SELECT count(*) FROM company_domains WHERE domain = 'free.com'`))
	})

	t.Run("the primary domain replaced by a new one, by a secondary one, or removed", func(t *testing.T) {
		f := fixture(t)
		x := f.company(t, &domain.Company{Name: "X", Domains: []string{"a.com", "b.com"}})

		_, _, err := f.repo.UpsertCompany(ctx, f.ws, &domain.Company{Domains: []string{"a.com", "b.com", "n.com"}, PrimaryDomain: "n.com"}, domain.UpsertCompanyOptions{})
		require.NoError(t, err)
		all, primary := f.domains(t, x)
		assert.Equal(t, []string{"a.com", "b.com", "n.com"}, all)
		assert.Equal(t, "n.com", primary, "a new domain designated as primary")

		_, _, err = f.repo.UpsertCompany(ctx, f.ws, &domain.Company{Domains: []string{"a.com"}, PrimaryDomain: "b.com"}, domain.UpsertCompanyOptions{})
		require.Error(t, err, "a primary not in the new list is refused")
		_, _, err = f.repo.UpsertCompany(ctx, f.ws, &domain.Company{ID: x, PrimaryDomain: "b.com"}, domain.UpsertCompanyOptions{})
		require.NoError(t, err)
		all, primary = f.domains(t, x)
		assert.Equal(t, []string{"a.com", "b.com", "n.com"}, all, "no list: the domains stay")
		assert.Equal(t, "b.com", primary, "a secondary domain designated as primary")

		_, _, err = f.repo.UpsertCompany(ctx, f.ws, &domain.Company{ID: x, Domains: []string{"n.com", "c.com", "a.com"}}, domain.UpsertCompanyOptions{})
		require.NoError(t, err)
		all, primary = f.domains(t, x)
		assert.Equal(t, []string{"a.com", "c.com", "n.com"}, all)
		assert.Equal(t, "n.com", primary, "the primary removed without a designated one: the first of the new list")
	})

	t.Run("a list that keeps the primary and adds a domain inserts that domain alone, at the first attempt", func(t *testing.T) {
		f := fixture(t)
		x := f.company(t, &domain.Company{Name: "X", Domains: []string{"a.com", "b.com"}, PrimaryDomain: "b.com"})
		_, err := f.db.Exec(`UPDATE company_domains SET created_at = '2020-01-01T00:00:00Z' WHERE company_id = $1`, x)
		require.NoError(t, err)
		attempts := 0
		repository.SetCompanyUpsertAfterResolveHook(func(ctx context.Context, _ string) {
			if isMarkedUpsert(ctx) {
				attempts++
			}
		})
		t.Cleanup(func() { repository.SetCompanyUpsertAfterResolveHook(nil) })

		got, isNew, err := f.repo.UpsertCompany(markedUpsert(), f.ws, &domain.Company{Domains: []string{"a.com", "b.com", "c.com"}}, domain.UpsertCompanyOptions{})
		require.NoError(t, err)
		assert.False(t, isNew)
		assert.Equal(t, x, got.ID)
		assert.Equal(t, 1, attempts, "no retry")
		all, primary := f.domains(t, x)
		assert.Equal(t, []string{"a.com", "b.com", "c.com"}, all)
		assert.Equal(t, "b.com", primary, "the primary stays")
		assert.Equal(t, 1, f.count(t, `SELECT count(*) FROM company_domains WHERE company_id = $1 AND created_at > '2020-01-01T00:00:00Z'`, x), "c.com alone inserted")
	})

	t.Run("a request without a list keeps the domains; a domain of another company is refused", func(t *testing.T) {
		f := fixture(t)
		x := f.company(t, &domain.Company{Name: "X", ExternalID: ns("crm-x"), Domains: []string{"a.com", "b.com"}})
		w := f.company(t, &domain.Company{Name: "W", Domains: []string{"w.com"}})

		_, _, err := f.repo.UpsertCompany(ctx, f.ws, &domain.Company{ExternalID: ns("crm-x"), City: ns("Metz")}, domain.UpsertCompanyOptions{})
		require.NoError(t, err)
		all, primary := f.domains(t, x)
		assert.Equal(t, []string{"a.com", "b.com"}, all)
		assert.Equal(t, "a.com", primary)

		_, _, err = f.repo.UpsertCompany(ctx, f.ws, &domain.Company{ID: x, Domains: []string{"a.com", "w.com"}}, domain.UpsertCompanyOptions{})
		var taken *domain.ErrCompanyDomainTaken
		require.True(t, errors.As(err, &taken), "got %v", err)
		assert.Equal(t, w, taken.CompanyID)
		all, _ = f.domains(t, x)
		assert.Equal(t, []string{"a.com", "b.com"}, all, "nothing written")
		all, _ = f.domains(t, w)
		assert.Equal(t, []string{"w.com"}, all)
	})
}

// advisoryGate is an advisory lock the test holds on its own connection.
type advisoryGate struct {
	conn     *sql.Conn
	key      int64
	released bool
}

func holdAdvisoryLock(t *testing.T, db *sql.DB, key int64) *advisoryGate {
	t.Helper()
	conn, err := db.Conn(context.Background())
	require.NoError(t, err)
	_, err = conn.ExecContext(context.Background(), `SELECT pg_advisory_lock($1)`, key)
	require.NoError(t, err)
	g := &advisoryGate{conn: conn, key: key}
	t.Cleanup(g.release)
	return g
}

func (g *advisoryGate) release() {
	if g.released {
		return
	}
	g.released = true
	_, _ = g.conn.ExecContext(context.Background(), `SELECT pg_advisory_unlock($1)`, g.key)
	_ = g.conn.Close()
}
