//go:build integration
// +build integration

package integration

import (
	"context"
	"sort"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/repository"
)

func (f companyRepoFixture) linkAt(t *testing.T, contactID, companyID string, primary bool, role any, at time.Time) {
	t.Helper()
	_, err := f.db.Exec(`INSERT INTO contact_companies (contact_id, company_id, is_primary, role, source, created_at) VALUES ($1::uuid, $2, $3, $4, 'api', $5)`,
		contactID, companyID, primary, role, at)
	require.NoError(t, err)
}

func TestContactCompanyRepositoryReads(t *testing.T) {
	suite, fixture := newCompanyRepoSuite(t)
	ctx := context.Background()
	links := repository.NewContactCompanyRepository(suite.ServerManager.GetApp().GetWorkspaceRepository())
	f := fixture(t)

	acme := f.company(t, &domain.Company{Name: "Acme", ExternalID: ns("crm-acme"), Domains: []string{"acme.com", "acme.fr"}, PrimaryDomain: "acme.fr"})
	beta := f.company(t, &domain.Company{Name: "Beta"})
	gone := f.company(t, &domain.Company{Name: "Gone", Domains: []string{"gone.io"}})
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	ada := f.contact(t, "ada@acme.com")
	bob := f.contact(t, "bob@acme.com")
	cyd := f.contact(t, "cyd@beta.io")
	lone := f.contact(t, "lone@x.io")
	_, err := f.db.Exec(`UPDATE contacts SET first_name = 'Ada', last_name = 'Lovelace' WHERE id = $1::uuid`, ada)
	require.NoError(t, err)

	// Ada: Gone is her explicit primary but is being deleted, so her oldest visible link
	// (Beta) is her effective primary. Bob: Acme explicit. Cyd: Beta only, not explicit.
	f.linkAt(t, ada, gone, true, nil, t0)
	f.linkAt(t, ada, beta, false, nil, t0.Add(time.Hour))
	f.linkAt(t, ada, acme, false, "CTO", t0.Add(2*time.Hour))
	f.linkAt(t, bob, beta, false, nil, t0)
	f.linkAt(t, bob, acme, true, "CEO", t0.Add(time.Hour))
	f.linkAt(t, cyd, beta, false, nil, t0)
	_, err = f.db.Exec(`UPDATE companies SET deleting_at = now() WHERE id = $1`, gone)
	require.NoError(t, err)

	t.Run("a contact's companies hide those being deleted, the effective primary first", func(t *testing.T) {
		got, err := links.ListContactCompanies(ctx, f.ws, []string{ada, bob, cyd, lone})
		require.NoError(t, err)
		_, hasLone := got[lone]
		assert.False(t, hasLone, "a contact with no link has no entry")

		require.Len(t, got[ada], 2)
		assert.Equal(t, beta, got[ada][0].CompanyID)
		assert.True(t, got[ada][0].IsPrimary, "the oldest visible link is the effective primary")
		assert.False(t, got[ada][0].PrimaryExplicit)
		assert.Equal(t, acme, got[ada][1].CompanyID)
		assert.False(t, got[ada][1].IsPrimary)
		require.NotNil(t, got[ada][1].Role)
		assert.Equal(t, "CTO", *got[ada][1].Role)
		assert.Equal(t, "Acme", got[ada][1].Name)
		require.NotNil(t, got[ada][1].Domain)
		assert.Equal(t, "acme.fr", *got[ada][1].Domain, "the company's primary domain")
		require.NotNil(t, got[ada][1].ExternalID)
		assert.Equal(t, "crm-acme", *got[ada][1].ExternalID)
		assert.Equal(t, "api", got[ada][1].Source)
		assert.True(t, got[ada][1].CreatedAt.Equal(t0.Add(2*time.Hour)))

		require.Len(t, got[bob], 2)
		assert.Equal(t, acme, got[bob][0].CompanyID)
		assert.True(t, got[bob][0].IsPrimary)
		assert.True(t, got[bob][0].PrimaryExplicit)
		assert.Nil(t, got[bob][1].Domain, "Beta has no domain")

		require.Len(t, got[cyd], 1)
		assert.True(t, got[cyd][0].IsPrimary)
	})

	t.Run("no contact reads nothing", func(t *testing.T) {
		got, err := links.ListContactCompanies(ctx, f.ws, nil)
		require.NoError(t, err)
		assert.Empty(t, got)
	})

	t.Run("a company's contacts, by contact id, with the effective primary", func(t *testing.T) {
		q := domain.CompanyContactsQuery{CompanyID: beta}
		require.NoError(t, q.Validate())
		got, next, err := links.ListCompanyContacts(ctx, f.ws, q)
		require.NoError(t, err)
		assert.Empty(t, next)
		want := []string{ada, bob, cyd}
		sort.Strings(want)
		require.Len(t, got, 3)
		byID := map[string]domain.CompanyContact{}
		for i, c := range got {
			assert.Equal(t, want[i], c.ContactID, "ordered by contact id")
			byID[c.ContactID] = c
		}
		assert.True(t, byID[ada].IsPrimary, "Beta is Ada's effective primary while Gone is being deleted")
		assert.False(t, byID[ada].PrimaryExplicit)
		assert.Equal(t, "ada@acme.com", byID[ada].Email)
		require.NotNil(t, byID[ada].FirstName)
		assert.Equal(t, "Ada", *byID[ada].FirstName)
		assert.False(t, byID[bob].IsPrimary, "Bob's primary is Acme")
		assert.True(t, byID[cyd].IsPrimary)
	})

	t.Run("pages follow the cursor without gaps or repeats", func(t *testing.T) {
		var seen []string
		q := domain.CompanyContactsQuery{CompanyID: beta, Limit: 2}
		pages := 0
		for {
			require.NoError(t, q.Validate())
			got, next, err := links.ListCompanyContacts(ctx, f.ws, q)
			require.NoError(t, err)
			for _, c := range got {
				seen = append(seen, c.ContactID)
			}
			pages++
			if next == "" {
				break
			}
			q.Cursor = next
		}
		assert.Equal(t, 2, pages)
		want := []string{ada, bob, cyd}
		sort.Strings(want)
		assert.Equal(t, want, seen)
	})

	t.Run("a company being deleted, or unknown, has no contacts", func(t *testing.T) {
		for _, id := range []string{gone, "nope"} {
			q := domain.CompanyContactsQuery{CompanyID: id}
			require.NoError(t, q.Validate())
			got, next, err := links.ListCompanyContacts(ctx, f.ws, q)
			require.NoError(t, err)
			assert.Empty(t, got)
			assert.Empty(t, next)
		}
	})
}

// onceAfterCompanyRows installs a read hook that runs write the first time a company read has read
// its company rows, and reports whether it ran. The write's own reads re-enter the hook and pass
// straight through, as do all later reads.
func onceAfterCompanyRows(t *testing.T, write func()) *atomic.Bool {
	t.Helper()
	var armed, ran atomic.Bool
	armed.Store(true)
	repository.SetCompanyReadAfterRowsHook(func(ctx context.Context) {
		if armed.CompareAndSwap(true, false) {
			write()
			ran.Store(true)
		}
	})
	t.Cleanup(func() { repository.SetCompanyReadAfterRowsHook(nil) })
	return &ran
}

func TestCompanyGetDuringUpsertKeepsOneVersion(t *testing.T) {
	_, fixture := newCompanyRepoSuite(t)
	ctx := context.Background()

	for _, by := range []string{"id", "domain"} {
		t.Run("by "+by, func(t *testing.T) {
			f := fixture(t)
			id := f.company(t, &domain.Company{Name: "Old name", Domains: []string{"old.com"}})
			ran := onceAfterCompanyRows(t, func() {
				_, _, err := f.repo.UpsertCompany(ctx, f.ws, &domain.Company{ID: id, Name: "New name", Domains: []string{"new.com"}}, domain.UpsertCompanyOptions{})
				require.NoError(t, err)
			})

			lookup := domain.CompanyLookup{ID: id}
			if by == "domain" {
				lookup = domain.CompanyLookup{Domain: "old.com"}
			}
			got, err := f.repo.GetCompany(ctx, f.ws, lookup)
			require.NoError(t, err)
			require.True(t, ran.Load(), "the upsert ran between the read's company row and its end")
			assert.Equal(t, "Old name", got.Name)
			assert.Equal(t, []string{"old.com"}, got.Domains, "the domains of the same version as the name")
			assert.Equal(t, "old.com", got.PrimaryDomain)

			after, err := f.repo.GetCompany(ctx, f.ws, domain.CompanyLookup{ID: id})
			require.NoError(t, err)
			assert.Equal(t, "New name", after.Name)
			assert.Equal(t, []string{"new.com"}, after.Domains)
		})
	}
}

func TestCompanyListDuringUpsertKeepsOneVersion(t *testing.T) {
	_, fixture := newCompanyRepoSuite(t)
	ctx := context.Background()
	f := fixture(t)
	id := f.company(t, &domain.Company{Name: "Old name", Domains: []string{"old.com"}})
	ran := onceAfterCompanyRows(t, func() {
		_, _, err := f.repo.UpsertCompany(ctx, f.ws, &domain.Company{ID: id, Name: "New name", Domains: []string{"new.com"}}, domain.UpsertCompanyOptions{})
		require.NoError(t, err)
	})

	list, _, _, err := f.repo.ListCompanies(ctx, f.ws, domain.CompanyListQuery{})
	require.NoError(t, err)
	require.True(t, ran.Load(), "the upsert ran between the list's company rows and its end")
	require.Len(t, list, 1)
	assert.Equal(t, "Old name", list[0].Name)
	assert.Equal(t, []string{"old.com"}, list[0].Domains)
	assert.Equal(t, "old.com", list[0].PrimaryDomain)
}

func TestCompanyGetDuringDeletionKeepsOneVersion(t *testing.T) {
	_, fixture := newCompanyRepoSuite(t)
	ctx := context.Background()
	f := fixture(t)
	id := f.company(t, &domain.Company{Name: "Acme", Domains: []string{"acme.com", "acme.fr"}, PrimaryDomain: "acme.fr"})
	ran := onceAfterCompanyRows(t, func() {
		already, err := f.repo.MarkCompanyDeleting(ctx, f.ws, id)
		require.NoError(t, err)
		require.False(t, already)
	})

	got, err := f.repo.GetCompany(ctx, f.ws, domain.CompanyLookup{ID: id})
	require.NoError(t, err)
	require.True(t, ran.Load(), "the deletion ran between the read's company row and its end")
	assert.Equal(t, []string{"acme.fr", "acme.com"}, got.Domains, "the company as it was before the deletion, domains included")
	assert.Equal(t, "acme.fr", got.PrimaryDomain)

	_, err = f.repo.GetCompany(ctx, f.ws, domain.CompanyLookup{ID: id})
	assert.ErrorIs(t, err, domain.ErrCompanyNotFound)
}

func TestCompanyListDuringDeletionKeepsOneVersion(t *testing.T) {
	_, fixture := newCompanyRepoSuite(t)
	ctx := context.Background()
	f := fixture(t)
	id := f.company(t, &domain.Company{Name: "Acme", Domains: []string{"acme.com"}})
	ran := onceAfterCompanyRows(t, func() {
		_, err := f.repo.MarkCompanyDeleting(ctx, f.ws, id)
		require.NoError(t, err)
	})

	list, _, _, err := f.repo.ListCompanies(ctx, f.ws, domain.CompanyListQuery{})
	require.NoError(t, err)
	require.True(t, ran.Load())
	require.Len(t, list, 1)
	assert.Equal(t, []string{"acme.com"}, list[0].Domains)
}
