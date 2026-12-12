//go:build integration
// +build integration

package integration

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/repository"
)

type linkRow struct {
	CompanyID string
	IsPrimary bool
	Role      *string
	Source    string
}

func (f companyRepoFixture) links(t *testing.T, contactID string) map[string]linkRow {
	t.Helper()
	rows, err := f.db.Query(`SELECT company_id, is_primary, role, source FROM contact_companies WHERE contact_id = $1::uuid`, contactID)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	out := map[string]linkRow{}
	for rows.Next() {
		var l linkRow
		require.NoError(t, rows.Scan(&l.CompanyID, &l.IsPrimary, &l.Role, &l.Source))
		out[l.CompanyID] = l
	}
	require.NoError(t, rows.Err())
	return out
}

func (f companyRepoFixture) contact(t *testing.T, email string) string {
	t.Helper()
	var id string
	require.NoError(t, f.db.QueryRow(`INSERT INTO contacts (email) VALUES ($1) RETURNING id::text`, email).Scan(&id))
	return id
}

func (f companyRepoFixture) company(t *testing.T, c *domain.Company) string {
	t.Helper()
	created, _, err := f.repo.UpsertCompany(context.Background(), f.ws, c, domain.UpsertCompanyOptions{})
	require.NoError(t, err)
	return created.ID
}

func boolp(b bool) *bool { return &b }

func TestContactCompanyRepositoryWrites(t *testing.T) {
	suite, fixture := newCompanyRepoSuite(t)
	links := repository.NewContactCompanyRepository(suite.ServerManager.GetApp().GetWorkspaceRepository())
	ctx := context.Background()

	link := func(f companyRepoFixture, designation domain.ContactDesignation, entries ...domain.ContactCompanyEntry) (domain.ContactLinkResult, error) {
		return links.WriteContactLinks(ctx, f.ws, domain.ContactLinkRequest{
			Operation: domain.ContactLinkOperationLink, Contact: designation, Entries: entries, Source: domain.ContactCompanySourceAPI,
		})
	}

	t.Run("link by id, email or alias, set the primary, update the role", func(t *testing.T) {
		f := fixture(t)
		ada := f.contact(t, "ada@example.test")
		acme := f.company(t, &domain.Company{Name: "Acme", ExternalID: ns("crm-acme"), Domains: []string{"acme.com"}})
		beta := f.company(t, &domain.Company{Name: "Beta", Domains: []string{"beta.com"}})

		res, err := link(f, domain.ContactDesignation{ContactID: ada}, domain.ContactCompanyEntry{Company: domain.CompanyRef{ID: acme}, Role: ns("CTO")})
		require.NoError(t, err)
		assert.Equal(t, domain.ContactLinkStatusLinked, res.Status)
		assert.Equal(t, ada, res.ContactID)
		assert.Equal(t, "ada@example.test", res.Email)

		res, err = link(f, domain.ContactDesignation{Email: "ADA@example.test"}, domain.ContactCompanyEntry{Company: domain.CompanyRef{Domain: "www.beta.com"}, SetPrimary: boolp(true)})
		require.NoError(t, err)
		assert.Equal(t, domain.ContactLinkStatusLinked, res.Status)
		got := f.links(t, ada)
		require.Len(t, got, 2)
		assert.Equal(t, "CTO", *got[acme].Role)
		assert.False(t, got[acme].IsPrimary)
		assert.True(t, got[beta].IsPrimary)
		assert.Equal(t, "api", got[beta].Source)
		assert.Equal(t, 1, f.count(t, `SELECT count(*) FROM contact_segment_queue WHERE contact_id = $1::uuid`, ada), "queued for its segments")

		res, err = link(f, domain.ContactDesignation{ContactID: ada}, domain.ContactCompanyEntry{Company: domain.CompanyRef{ExternalID: "crm-acme"}})
		require.NoError(t, err)
		assert.Equal(t, domain.ContactLinkStatusUnchanged, res.Status, "linked again: nothing written")

		res, err = link(f, domain.ContactDesignation{ContactID: ada}, domain.ContactCompanyEntry{Company: domain.CompanyRef{ID: acme}, Role: &domain.NullableString{IsNull: true}})
		require.NoError(t, err)
		assert.Equal(t, domain.ContactLinkStatusUpdated, res.Status)
		assert.Nil(t, f.links(t, ada)[acme].Role, "null clears the role")
	})

	t.Run("unlink and set primary", func(t *testing.T) {
		f := fixture(t)
		ada := f.contact(t, "ada@example.test")
		a := f.company(t, &domain.Company{Name: "A"})
		b := f.company(t, &domain.Company{Name: "B"})
		_, err := link(f, domain.ContactDesignation{ContactID: ada}, domain.ContactCompanyEntry{Company: domain.CompanyRef{ID: a}, SetPrimary: boolp(true)})
		require.NoError(t, err)
		_, err = link(f, domain.ContactDesignation{ContactID: ada}, domain.ContactCompanyEntry{Company: domain.CompanyRef{ID: b}})
		require.NoError(t, err)

		res, err := links.WriteContactLinks(ctx, f.ws, domain.ContactLinkRequest{Operation: domain.ContactLinkOperationSetPrimary, Contact: domain.ContactDesignation{ContactID: ada}, Entries: []domain.ContactCompanyEntry{{Company: domain.CompanyRef{ID: b}}}, Source: "api"})
		require.NoError(t, err)
		assert.Equal(t, domain.ContactLinkStatusUpdated, res.Status)
		got := f.links(t, ada)
		assert.False(t, got[a].IsPrimary)
		assert.True(t, got[b].IsPrimary)

		res, err = links.WriteContactLinks(ctx, f.ws, domain.ContactLinkRequest{Operation: domain.ContactLinkOperationUnlink, Contact: domain.ContactDesignation{ContactID: ada}, Entries: []domain.ContactCompanyEntry{{Company: domain.CompanyRef{ID: b}}}, Source: "api"})
		require.NoError(t, err)
		assert.Equal(t, domain.ContactLinkStatusUnlinked, res.Status)
		res, err = links.WriteContactLinks(ctx, f.ws, domain.ContactLinkRequest{Operation: domain.ContactLinkOperationUnlink, Contact: domain.ContactDesignation{ContactID: ada}, Entries: []domain.ContactCompanyEntry{{Company: domain.CompanyRef{ID: b}}}, Source: "api"})
		require.NoError(t, err)
		assert.Equal(t, domain.ContactLinkStatusNotLinked, res.Status)
		assert.Len(t, f.links(t, ada), 1)

		_, err = links.WriteContactLinks(ctx, f.ws, domain.ContactLinkRequest{Operation: domain.ContactLinkOperationSetPrimary, Contact: domain.ContactDesignation{ContactID: ada}, Entries: []domain.ContactCompanyEntry{{Company: domain.CompanyRef{ID: b}}}, Source: "api"})
		assert.ErrorIs(t, err, domain.ErrContactNotLinked)
	})

	t.Run("refusals write nothing", func(t *testing.T) {
		f := fixture(t)
		ada := f.contact(t, "ada@example.test")
		bob := f.contact(t, "bob@example.test")
		a := f.company(t, &domain.Company{Name: "A"})

		queuedBefore := f.count(t, `SELECT count(*) FROM contact_segment_queue`)
		_, err := link(f, domain.ContactDesignation{ContactID: ada}, domain.ContactCompanyEntry{Company: domain.CompanyRef{ID: "0123456789abcdef0123456789abcdef"}})
		assert.ErrorIs(t, err, domain.ErrCompanyNotFound)
		_, err = link(f, domain.ContactDesignation{ContactID: ada}, domain.ContactCompanyEntry{Company: domain.CompanyRef{Domain: "nobody.com"}})
		assert.ErrorIs(t, err, domain.ErrCompanyNotFound)
		_, err = link(f, domain.ContactDesignation{Email: "nobody@example.test"}, domain.ContactCompanyEntry{Company: domain.CompanyRef{ID: a}})
		assert.ErrorIs(t, err, domain.ErrContactNotFound)
		_, err = link(f, domain.ContactDesignation{ContactID: "not-a-uuid"}, domain.ContactCompanyEntry{Company: domain.CompanyRef{ID: a}})
		assert.ErrorIs(t, err, domain.ErrContactNotFound)
		_, err = link(f, domain.ContactDesignation{ContactID: ada, Email: "bob@example.test"}, domain.ContactCompanyEntry{Company: domain.CompanyRef{ID: a}})
		var identity *domain.ErrContactIdentityConflict
		assert.True(t, errors.As(err, &identity), "id and another contact's email: %v", err)
		_ = bob

		_, err = f.db.Exec(`UPDATE companies SET deleting_at = now() WHERE id = $1`, a)
		require.NoError(t, err)
		_, err = link(f, domain.ContactDesignation{ContactID: ada}, domain.ContactCompanyEntry{Company: domain.CompanyRef{ID: a}})
		assert.ErrorIs(t, err, domain.ErrCompanyNotFound, "a company being deleted is refused when requested")
		assert.Empty(t, f.links(t, ada))
		assert.Equal(t, queuedBefore, f.count(t, `SELECT count(*) FROM contact_segment_queue`), "nothing queued")
	})

	t.Run("the cap of 50 visible links", func(t *testing.T) {
		f := fixture(t)
		ada := f.contact(t, "ada@example.test")
		var ids []string
		for i := 0; i < domain.MaxCompaniesPerContact+1; i++ {
			ids = append(ids, f.company(t, &domain.Company{Name: "C"}))
		}
		for _, id := range ids[:domain.MaxCompaniesPerContact] {
			_, err := link(f, domain.ContactDesignation{ContactID: ada}, domain.ContactCompanyEntry{Company: domain.CompanyRef{ID: id}})
			require.NoError(t, err)
		}
		_, err := link(f, domain.ContactDesignation{ContactID: ada}, domain.ContactCompanyEntry{Company: domain.CompanyRef{ID: ids[domain.MaxCompaniesPerContact]}})
		assert.ErrorIs(t, err, domain.ErrTooManyCompanies)
		_, err = f.db.Exec(`UPDATE companies SET deleting_at = now() WHERE id = $1`, ids[0])
		require.NoError(t, err)
		_, err = link(f, domain.ContactDesignation{ContactID: ada}, domain.ContactCompanyEntry{Company: domain.CompanyRef{ID: ids[domain.MaxCompaniesPerContact]}})
		assert.NoError(t, err, "a link to a company being deleted leaves the cap")
	})

	t.Run("upsert writes the contact and its links together", func(t *testing.T) {
		f := fixture(t)
		acme := f.company(t, &domain.Company{Name: "Acme", Domains: []string{"acme.com"}})
		res, err := links.WriteContactLinks(ctx, f.ws, domain.ContactLinkRequest{
			Operation: domain.ContactLinkOperationUpsert,
			Upsert:    &domain.Contact{Email: "new@example.test", FirstName: ns("Neo")},
			Entries:   []domain.ContactCompanyEntry{{Company: domain.CompanyRef{Domain: "acme.com"}, Role: ns("Buyer")}},
			Source:    domain.ContactCompanySourceImport,
		})
		require.NoError(t, err)
		assert.True(t, res.ContactCreated)
		assert.Equal(t, domain.ContactLinkStatusLinked, res.Status)
		got := f.links(t, res.ContactID)
		require.Contains(t, got, acme)
		assert.Equal(t, "import", got[acme].Source)

		_, err = links.WriteContactLinks(ctx, f.ws, domain.ContactLinkRequest{
			Operation: domain.ContactLinkOperationUpsert,
			Upsert:    &domain.Contact{Email: "other@example.test"},
			Entries:   []domain.ContactCompanyEntry{{Company: domain.CompanyRef{Domain: "nobody.com"}}},
			Source:    "api",
		})
		assert.ErrorIs(t, err, domain.ErrCompanyNotFound)
		assert.Zero(t, f.count(t, `SELECT count(*) FROM contacts WHERE email = 'other@example.test'`), "a refusal writes neither the profile nor the links")
	})

	t.Run("a derived entry is dropped without error", func(t *testing.T) {
		f := fixture(t)
		acme := f.company(t, &domain.Company{Name: "Acme", Domains: []string{"acme.com"}})
		upsert := func(email, d string) (domain.ContactLinkResult, error) {
			return links.WriteContactLinks(ctx, f.ws, domain.ContactLinkRequest{
				Operation: domain.ContactLinkOperationUpsert, Upsert: &domain.Contact{Email: email},
				UpsertOptions: []domain.ContactUpsertOption{domain.ContactUpsertKeepNulls()},
				Entries:       []domain.ContactCompanyEntry{{Company: domain.CompanyRef{Domain: d}, Derived: true}},
				Source:        domain.ContactCompanySourceImport,
			})
		}
		res, err := upsert("jean@acme.com", "acme.com")
		require.NoError(t, err)
		assert.Equal(t, 1, res.DerivedLinks)
		got := f.links(t, res.ContactID)
		require.Len(t, got, 1)
		assert.True(t, got[acme].IsPrimary, "the first link of a contact without companies is its explicit primary")

		res, err = upsert("jean@acme.com", "acme.com")
		require.NoError(t, err)
		assert.Equal(t, 0, res.DerivedLinks, "an existing link does not count")

		res, err = upsert("marie@gone.com", "gone.com")
		require.NoError(t, err, "a domain without a company drops the entry")
		assert.Empty(t, f.links(t, res.ContactID))
		assert.Equal(t, 1, f.count(t, `SELECT count(*) FROM contacts WHERE email = 'marie@gone.com'`), "the contact is written")
	})
}
