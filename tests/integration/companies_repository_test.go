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

	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/app"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/repository"
	"github.com/Notifuse/notifuse/tests/testutil"
)

type companyRepoFixture struct {
	repo domain.CompanyRepository
	ws   string
	db   *sql.DB
}

func newCompanyRepoSuite(t *testing.T) (*testutil.IntegrationTestSuite, func(t *testing.T) companyRepoFixture) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	t.Cleanup(testutil.CleanupTestEnvironment)
	suite := testutil.NewIntegrationTestSuite(t, func(cfg *config.Config) testutil.AppInterface { return app.NewApp(cfg) })
	t.Cleanup(func() { suite.Cleanup() })
	wsRepo := suite.ServerManager.GetApp().GetWorkspaceRepository()
	repo := repository.NewCompanyRepository(wsRepo)
	return suite, func(t *testing.T) companyRepoFixture {
		ws, err := suite.DataFactory.CreateWorkspace()
		require.NoError(t, err)
		db, err := suite.DataFactory.GetWorkspaceDB(ws.ID)
		require.NoError(t, err)
		return companyRepoFixture{repo: repo, ws: ws.ID, db: db}
	}
}

func (f companyRepoFixture) domains(t *testing.T, companyID string) (all []string, primary string) {
	t.Helper()
	rows, err := f.db.Query(`SELECT domain, is_primary FROM company_domains WHERE company_id = $1 ORDER BY domain`, companyID)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var d string
		var p bool
		require.NoError(t, rows.Scan(&d, &p))
		all = append(all, d)
		if p {
			require.Empty(t, primary, "one primary domain")
			primary = d
		}
	}
	require.NoError(t, rows.Err())
	return all, primary
}

func (f companyRepoFixture) revision(t *testing.T, companyID string) int64 {
	t.Helper()
	var r int64
	require.NoError(t, f.db.QueryRow(`SELECT segment_refresh_revision FROM companies WHERE id = $1`, companyID).Scan(&r))
	return r
}

func (f companyRepoFixture) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	require.NoError(t, f.db.QueryRow(query, args...).Scan(&n))
	return n
}

func TestCompanyRepositoryUpsert(t *testing.T) {
	_, fixture := newCompanyRepoSuite(t)
	ctx := context.Background()

	t.Run("creates by domain, then finds it again by its first domain", func(t *testing.T) {
		f := fixture(t)
		created, isNew, err := f.repo.UpsertCompany(ctx, f.ws, &domain.Company{Name: "Acme", Domains: []string{"acme.com", "acme.fr"}, City: ns("Lyon")})
		require.NoError(t, err)
		assert.True(t, isNew)
		assert.Len(t, created.ID, 32)
		all, primary := f.domains(t, created.ID)
		assert.Equal(t, []string{"acme.com", "acme.fr"}, all)
		assert.Equal(t, "acme.com", primary, "the first domain of a new company is its primary")
		assert.Equal(t, int64(0), f.revision(t, created.ID))

		again, isNew, err := f.repo.UpsertCompany(ctx, f.ws, &domain.Company{Domains: []string{"acme.com"}, City: ns("Paris")})
		require.NoError(t, err)
		assert.False(t, isNew)
		assert.Equal(t, created.ID, again.ID)
		assert.Equal(t, "Acme", again.Name, "a name left out keeps the stored one")
		assert.Equal(t, "Paris", again.City.String)
		all, primary = f.domains(t, created.ID)
		assert.Equal(t, []string{"acme.com"}, all, "the list replaces the domains")
		assert.Equal(t, "acme.com", primary)
		assert.Equal(t, int64(1), f.revision(t, created.ID), "a field and a domain changed: one revision")
	})

	t.Run("an upsert that changes nothing keeps the revision and updated_at", func(t *testing.T) {
		f := fixture(t)
		c, _, err := f.repo.UpsertCompany(ctx, f.ws, &domain.Company{Name: "Acme", Domains: []string{"acme.com"}, Industry: ns("Retail")})
		require.NoError(t, err)
		var before time.Time
		require.NoError(t, f.db.QueryRow(`SELECT db_updated_at FROM companies WHERE id = $1`, c.ID).Scan(&before))
		_, isNew, err := f.repo.UpsertCompany(ctx, f.ws, &domain.Company{ID: c.ID, Name: "Acme", Domains: []string{"acme.com"}, Industry: ns("Retail")})
		require.NoError(t, err)
		assert.False(t, isNew)
		var after time.Time
		require.NoError(t, f.db.QueryRow(`SELECT db_updated_at FROM companies WHERE id = $1`, c.ID).Scan(&after))
		assert.True(t, before.Equal(after), "nothing written")
		assert.Equal(t, int64(0), f.revision(t, c.ID))
	})

	t.Run("external_id finds the company, an empty one is null", func(t *testing.T) {
		f := fixture(t)
		c, _, err := f.repo.UpsertCompany(ctx, f.ws, &domain.Company{Name: "Beta", ExternalID: ns("crm-1")})
		require.NoError(t, err)
		again, isNew, err := f.repo.UpsertCompany(ctx, f.ws, &domain.Company{ExternalID: ns("crm-1"), Name: "Beta SA"})
		require.NoError(t, err)
		assert.False(t, isNew)
		assert.Equal(t, c.ID, again.ID)
		assert.Equal(t, "Beta SA", again.Name)

		_, _, err = f.repo.UpsertCompany(ctx, f.ws, &domain.Company{Name: "No key 1", ExternalID: ns("")})
		require.NoError(t, err)
		_, _, err = f.repo.UpsertCompany(ctx, f.ws, &domain.Company{Name: "No key 2", ExternalID: ns("")})
		require.NoError(t, err, "two empty external_ids do not collide")
		assert.Equal(t, 2, f.count(t, `SELECT count(*) FROM companies WHERE external_id IS NULL`))
	})

	t.Run("a creation needs a name", func(t *testing.T) {
		f := fixture(t)
		_, _, err := f.repo.UpsertCompany(ctx, f.ws, &domain.Company{Domains: []string{"nameless.com"}})
		assert.ErrorIs(t, err, domain.ErrCompanyNameRequired)
		assert.Zero(t, f.count(t, `SELECT count(*) FROM companies`))
	})

	t.Run("identifiers of two companies conflict and write nothing", func(t *testing.T) {
		f := fixture(t)
		a, _, err := f.repo.UpsertCompany(ctx, f.ws, &domain.Company{Name: "A", ExternalID: ns("a"), Domains: []string{"a.com"}})
		require.NoError(t, err)
		_, _, err = f.repo.UpsertCompany(ctx, f.ws, &domain.Company{Name: "B", ExternalID: ns("b"), Domains: []string{"b.com"}})
		require.NoError(t, err)
		_, _, err = f.repo.UpsertCompany(ctx, f.ws, &domain.Company{ID: a.ID, ExternalID: ns("b"), Name: "changed"})
		assert.ErrorIs(t, err, domain.ErrCompanyIdentityConflict)
		_, _, err = f.repo.UpsertCompany(ctx, f.ws, &domain.Company{ExternalID: ns("a"), Domains: []string{"b.com"}, Name: "changed"})
		assert.ErrorIs(t, err, domain.ErrCompanyIdentityConflict)
		assert.Zero(t, f.count(t, `SELECT count(*) FROM companies WHERE name = 'changed'`))
	})

	t.Run("a domain of another company is refused, naming it, and nothing is written", func(t *testing.T) {
		f := fixture(t)
		owner, _, err := f.repo.UpsertCompany(ctx, f.ws, &domain.Company{Name: "Owner", Domains: []string{"taken.com"}})
		require.NoError(t, err)
		_, _, err = f.repo.UpsertCompany(ctx, f.ws, &domain.Company{Name: "New", Domains: []string{"free.example.com", "taken.com"}})
		var taken *domain.ErrCompanyDomainTaken
		require.True(t, errors.As(err, &taken), "got %v", err)
		assert.Equal(t, "taken.com", taken.Domain)
		assert.Equal(t, owner.ID, taken.CompanyID)
		assert.Equal(t, 1, f.count(t, `SELECT count(*) FROM companies`))
		assert.Zero(t, f.count(t, `SELECT count(*) FROM company_domains WHERE domain = 'free.example.com'`))
	})

	t.Run("primary domain: designated, kept, or the first of the new list", func(t *testing.T) {
		f := fixture(t)
		c, _, err := f.repo.UpsertCompany(ctx, f.ws, &domain.Company{Name: "X", Domains: []string{"a.com", "b.com"}, PrimaryDomain: "b.com"})
		require.NoError(t, err)
		_, primary := f.domains(t, c.ID)
		assert.Equal(t, "b.com", primary)

		_, _, err = f.repo.UpsertCompany(ctx, f.ws, &domain.Company{ID: c.ID, Domains: []string{"a.com", "b.com", "c.com"}})
		require.NoError(t, err)
		all, primary := f.domains(t, c.ID)
		assert.Equal(t, []string{"a.com", "b.com", "c.com"}, all)
		assert.Equal(t, "b.com", primary, "kept while still listed")

		_, _, err = f.repo.UpsertCompany(ctx, f.ws, &domain.Company{ID: c.ID, Domains: []string{"c.com", "a.com"}})
		require.NoError(t, err)
		_, primary = f.domains(t, c.ID)
		assert.Equal(t, "c.com", primary, "removed: the first domain of the new list")

		_, _, err = f.repo.UpsertCompany(ctx, f.ws, &domain.Company{ID: c.ID, PrimaryDomain: "a.com"})
		require.NoError(t, err)
		_, primary = f.domains(t, c.ID)
		assert.Equal(t, "a.com", primary, "designated among the current domains")

		_, _, err = f.repo.UpsertCompany(ctx, f.ws, &domain.Company{ID: c.ID, PrimaryDomain: "z.com"})
		assert.ErrorIs(t, err, domain.ErrPrimaryDomainNotOwned)

		_, _, err = f.repo.UpsertCompany(ctx, f.ws, &domain.Company{ID: c.ID, Domains: []string{}})
		require.NoError(t, err)
		all, _ = f.domains(t, c.ID)
		assert.Empty(t, all, "an empty list removes every domain")
	})

	t.Run("a company being deleted cannot be updated by id, and frees its external_id", func(t *testing.T) {
		f := fixture(t)
		c, _, err := f.repo.UpsertCompany(ctx, f.ws, &domain.Company{Name: "Gone", ExternalID: ns("gone")})
		require.NoError(t, err)
		_, err = f.db.Exec(`UPDATE companies SET deleting_at = now() WHERE id = $1`, c.ID)
		require.NoError(t, err)
		_, _, err = f.repo.UpsertCompany(ctx, f.ws, &domain.Company{ID: c.ID, Name: "Back"})
		assert.ErrorIs(t, err, domain.ErrCompanyNotFound)
		fresh, isNew, err := f.repo.UpsertCompany(ctx, f.ws, &domain.Company{Name: "New", ExternalID: ns("gone")})
		require.NoError(t, err)
		assert.True(t, isNew)
		assert.NotEqual(t, c.ID, fresh.ID)
		_, err = f.repo.GetCompany(ctx, f.ws, domain.CompanyLookup{ID: c.ID})
		assert.ErrorIs(t, err, domain.ErrCompanyNotFound)
	})

	t.Run("an unknown id is not found", func(t *testing.T) {
		f := fixture(t)
		_, _, err := f.repo.UpsertCompany(ctx, f.ws, &domain.Company{ID: "0123456789abcdef0123456789abcdef", Name: "X"})
		assert.ErrorIs(t, err, domain.ErrCompanyNotFound)
	})
}

func TestCompanyRepositoryGetAndFindDomains(t *testing.T) {
	_, fixture := newCompanyRepoSuite(t)
	ctx := context.Background()
	f := fixture(t)
	c, _, err := f.repo.UpsertCompany(ctx, f.ws, &domain.Company{Name: "Acme", ExternalID: ns("crm-9"), Domains: []string{"acme.com", "acme.fr"}, PrimaryDomain: "acme.fr", EmployeeCount: &domain.NullableFloat64{Float64: 42}})
	require.NoError(t, err)
	d, _, err := f.repo.UpsertCompany(ctx, f.ws, &domain.Company{Name: "Doomed", Domains: []string{"doomed.com"}})
	require.NoError(t, err)

	for _, lookup := range []domain.CompanyLookup{{ID: c.ID}, {ExternalID: "crm-9"}, {Domain: "acme.com"}, {Domain: "ACME.fr"}} {
		got, err := f.repo.GetCompany(ctx, f.ws, lookup)
		require.NoError(t, err, lookup)
		assert.Equal(t, c.ID, got.ID)
		assert.Equal(t, []string{"acme.fr", "acme.com"}, got.Domains, "primary first")
		assert.Equal(t, "acme.fr", got.PrimaryDomain)
		assert.Equal(t, float64(42), got.EmployeeCount.Float64)
	}
	_, err = f.repo.GetCompany(ctx, f.ws, domain.CompanyLookup{Domain: "nobody.com"})
	assert.ErrorIs(t, err, domain.ErrCompanyNotFound)

	found, err := f.repo.FindVisibleCompanyDomains(ctx, f.ws, []string{"acme.com", "doomed.com", "nobody.com"})
	require.NoError(t, err)
	assert.Equal(t, map[string]bool{"acme.com": true, "doomed.com": true}, found)
	_, err = f.db.Exec(`UPDATE companies SET deleting_at = now() WHERE id = $1`, d.ID)
	require.NoError(t, err)
	found, err = f.repo.FindVisibleCompanyDomains(ctx, f.ws, []string{"acme.com", "doomed.com"})
	require.NoError(t, err)
	assert.Equal(t, map[string]bool{"acme.com": true}, found, "a company being deleted is not visible")
}

// Two creations by the same new domain: the second sees its domain missing from RETURNING,
// resolves again and updates the company the first one created.
func TestCompanyUpsertDuringConcurrentCreateUpdatesTheNewCompany(t *testing.T) {
	_, fixture := newCompanyRepoSuite(t)
	ctx := context.Background()
	f := fixture(t)
	defer repository.SetCompanyUpsertAfterResolveHook(nil)

	var mu sync.Mutex
	reached, acted := 0, false
	repository.SetCompanyUpsertAfterResolveHook(func(_ context.Context, firstDomain string) {
		if firstDomain != "race.com" {
			return
		}
		mu.Lock()
		reached++
		act := !acted
		acted = true
		mu.Unlock()
		if act {
			// Another call creates the company between this call's resolution and its insert.
			_, _, err := f.repo.UpsertCompany(ctx, f.ws, &domain.Company{Name: "First", Domains: []string{"race.com"}})
			require.NoError(t, err)
		}
	})
	second, isNew, err := f.repo.UpsertCompany(ctx, f.ws, &domain.Company{Name: "Second", Domains: []string{"race.com"}, City: ns("Nantes")})
	require.NoError(t, err)
	assert.False(t, isNew, "the second call updates the company the first one created")
	assert.GreaterOrEqual(t, reached, 3, "the hook ran for the outer call, the inner call and the outer retry")
	assert.Equal(t, 1, f.count(t, `SELECT count(*) FROM companies`))
	assert.Equal(t, "Second", second.Name)
	assert.Equal(t, "Nantes", second.City.String)
	all, primary := f.domains(t, second.ID)
	assert.Equal(t, []string{"race.com"}, all)
	assert.Equal(t, "race.com", primary)
}

func ns(s string) *domain.NullableString { return &domain.NullableString{String: s} }
