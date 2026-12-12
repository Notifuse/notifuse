//go:build integration
// +build integration

package integration

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/repository"
)

func companyNames(list []*domain.Company) []string {
	out := make([]string, 0, len(list))
	for _, c := range list {
		out = append(out, c.Name)
	}
	return out
}

func TestCompanyRepositoryList(t *testing.T) {
	_, fixture := newCompanyRepoSuite(t)
	ctx := context.Background()
	f := fixture(t)

	ids := map[string]string{}
	for i, c := range []*domain.Company{
		{Name: "Acme", ExternalID: ns("crm-acme"), Domains: []string{"acme.com", "acme.fr"}, PrimaryDomain: "acme.fr"},
		{Name: "Beta 100%", Domains: []string{"beta.io"}},
		{Name: "Gamma_Labs", ExternalID: ns("crm-gamma")},
		{Name: "Delta", Domains: []string{"delta-acme.com"}},
		{Name: "Gone"},
	} {
		created := f.company(t, c)
		ids[c.Name] = created
		// Distinct creation times, oldest first.
		_, err := f.db.Exec(`UPDATE companies SET created_at = $2 WHERE id = $1`, created, time.Date(2026, 1, 1+i, 0, 0, 0, 0, time.UTC))
		require.NoError(t, err)
	}
	_, err := f.db.Exec(`UPDATE companies SET deleting_at = now() WHERE id = $1`, ids["Gone"])
	require.NoError(t, err)

	list := func(q domain.CompanyListQuery) ([]*domain.Company, string) {
		t.Helper()
		require.NoError(t, q.Validate())
		got, next, _, err := f.repo.ListCompanies(ctx, f.ws, q)
		require.NoError(t, err)
		return got, next
	}
	total := func(q domain.CompanyListQuery) *int {
		t.Helper()
		require.NoError(t, q.Validate())
		_, _, n, err := f.repo.ListCompanies(ctx, f.ws, q)
		require.NoError(t, err)
		return n
	}

	t.Run("newest first, without the companies being deleted, with their domains", func(t *testing.T) {
		got, next := list(domain.CompanyListQuery{})
		assert.Equal(t, []string{"Delta", "Gamma_Labs", "Beta 100%", "Acme"}, companyNames(got))
		assert.Empty(t, next)
		acme := got[3]
		assert.Equal(t, []string{"acme.fr", "acme.com"}, acme.Domains, "the primary domain first")
		assert.Equal(t, "acme.fr", acme.PrimaryDomain)
		assert.Equal(t, "crm-acme", acme.ExternalID.String)
		assert.Nil(t, acme.Stats, "no stats unless asked")
	})

	t.Run("pages follow the cursor without gaps or repeats", func(t *testing.T) {
		var names []string
		q := domain.CompanyListQuery{Limit: 3}
		pages := 0
		for {
			got, next := list(q)
			names = append(names, companyNames(got)...)
			pages++
			if next == "" {
				break
			}
			q.Cursor = next
		}
		assert.Equal(t, 2, pages)
		assert.Equal(t, []string{"Delta", "Gamma_Labs", "Beta 100%", "Acme"}, names)
	})

	t.Run("filters", func(t *testing.T) {
		cases := []struct {
			q    domain.CompanyListQuery
			want []string
		}{
			{domain.CompanyListQuery{Search: "acme"}, []string{"Delta", "Acme"}},
			{domain.CompanyListQuery{Search: "CRM-GAM"}, []string{"Gamma_Labs"}},
			{domain.CompanyListQuery{Search: "100%"}, []string{"Beta 100%"}},
			{domain.CompanyListQuery{Search: "%"}, []string{"Beta 100%"}},
			{domain.CompanyListQuery{Search: "a_l"}, []string{"Gamma_Labs"}},
			{domain.CompanyListQuery{Search: "gone"}, []string{}},
			{domain.CompanyListQuery{Domain: "www.acme.fr"}, []string{"Acme"}},
			{domain.CompanyListQuery{Domain: "acme.org"}, []string{}},
			{domain.CompanyListQuery{ExternalID: "crm-acme"}, []string{"Acme"}},
			{domain.CompanyListQuery{ExternalID: "crm"}, []string{}},
		}
		for _, tc := range cases {
			got, _ := list(tc.q)
			assert.Equal(t, tc.want, companyNames(got), "%+v", tc.q)
		}
	})

	t.Run("with_total counts the visible companies matching the filters, beyond the page", func(t *testing.T) {
		cases := []struct {
			q    domain.CompanyListQuery
			want int
		}{
			{domain.CompanyListQuery{Limit: 1, WithTotal: true}, 4},
			{domain.CompanyListQuery{Search: "acme", Limit: 1, WithTotal: true}, 2},
			{domain.CompanyListQuery{Search: "gone", WithTotal: true}, 0},
			{domain.CompanyListQuery{Domain: "acme.org", WithTotal: true}, 0},
			{domain.CompanyListQuery{ExternalID: "crm-acme", WithTotal: true}, 1},
		}
		for _, tc := range cases {
			n := total(tc.q)
			require.NotNil(t, n, "%+v", tc.q)
			assert.Equal(t, tc.want, *n, "%+v", tc.q)
		}
		assert.Nil(t, total(domain.CompanyListQuery{}), "no total unless asked")
		_, next := list(domain.CompanyListQuery{Limit: 1})
		require.NotEmpty(t, next)
		assert.Nil(t, total(domain.CompanyListQuery{Limit: 1, Cursor: next, WithTotal: true}), "no total after the first page")
	})
}

func TestCompanyRepositoryStats(t *testing.T) {
	suite, fixture := newCompanyRepoSuite(t)
	links := repository.NewContactCompanyRepository(suite.ServerManager.GetApp().GetWorkspaceRepository())
	ctx := context.Background()
	f := fixture(t)
	link := func(contactID, companyID string, primary *bool) {
		t.Helper()
		_, err := links.WriteContactLinks(ctx, f.ws, domain.ContactLinkRequest{
			Operation: domain.ContactLinkOperationLink, Contact: domain.ContactDesignation{ContactID: contactID},
			Entries: []domain.ContactCompanyEntry{{Company: domain.CompanyRef{ID: companyID}, SetPrimary: primary}}, Source: domain.ContactCompanySourceAPI,
		})
		require.NoError(t, err)
	}
	acme := f.company(t, &domain.Company{Name: "Acme"})
	beta := f.company(t, &domain.Company{Name: "Beta"})
	gone := f.company(t, &domain.Company{Name: "Gone"})
	empty := f.company(t, &domain.Company{Name: "Empty"})

	ada := f.contact(t, "ada@example.test") // gone (explicit primary, being deleted), then acme
	bob := f.contact(t, "bob@example.test") // acme, then beta made primary
	cy := f.contact(t, "cy@example.test")   // beta only
	link(ada, gone, nil)
	link(ada, acme, nil)
	link(bob, acme, nil)
	link(bob, beta, boolp(true))
	link(cy, beta, nil)
	_, err := f.db.Exec(`UPDATE companies SET deleting_at = now() WHERE id = $1`, gone)
	require.NoError(t, err)

	stats, err := f.repo.CompanyStats(ctx, f.ws, []string{acme, beta, empty})
	require.NoError(t, err)
	assert.Equal(t, 2, stats[acme].ContactCount)
	assert.Equal(t, 1, stats[acme].PrimaryContactCount, "ada's explicit primary is being deleted, so acme, her oldest visible link, is her effective primary")
	assert.Equal(t, 2, stats[beta].ContactCount)
	assert.Equal(t, 2, stats[beta].PrimaryContactCount)
	require.NotNil(t, stats[beta].LastLinkedAt)
	assert.Equal(t, domain.CompanyStats{}, stats[empty])

	got, _, _, err := f.repo.ListCompanies(ctx, f.ws, domain.CompanyListQuery{Limit: 10, WithStats: true})
	require.NoError(t, err)
	for _, c := range got {
		require.NotNil(t, c.Stats, c.Name)
		assert.Equal(t, stats[c.ID], *c.Stats, c.Name)
	}
}

func TestCompanyRepositoryMarkDeleting(t *testing.T) {
	_, fixture := newCompanyRepoSuite(t)
	ctx := context.Background()
	f := fixture(t)
	f.subscribe(t, "companies", "company.deleted")
	acme := f.company(t, &domain.Company{Name: "Acme", ExternalID: ns("crm-acme"), Domains: []string{"acme.com"}})

	already, err := f.repo.MarkCompanyDeleting(ctx, f.ws, acme)
	require.NoError(t, err)
	assert.False(t, already)
	assert.Equal(t, 1, f.count(t, `SELECT count(*) FROM companies WHERE id = $1 AND deleting_at IS NOT NULL`, acme))
	all, _ := f.domains(t, acme)
	assert.Empty(t, all, "its domains are removed at the mark")
	_, err = f.repo.GetCompany(ctx, f.ws, domain.CompanyLookup{ID: acme})
	assert.ErrorIs(t, err, domain.ErrCompanyNotFound)

	already, err = f.repo.MarkCompanyDeleting(ctx, f.ws, acme)
	require.NoError(t, err)
	assert.True(t, already, "a repeat writes nothing")
	assert.Equal(t, []string{"company.deleted"}, kinds(f.deliveries(t, "companies")))

	_, err = f.repo.MarkCompanyDeleting(ctx, f.ws, "nope")
	assert.ErrorIs(t, err, domain.ErrCompanyNotFound)

	// The external_id and the domain are free at once.
	again := f.company(t, &domain.Company{Name: "Acme again", ExternalID: ns("crm-acme"), Domains: []string{"acme.com"}})
	assert.NotEqual(t, acme, again)
}
