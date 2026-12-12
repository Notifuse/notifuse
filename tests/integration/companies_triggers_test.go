//go:build integration
// +build integration

package integration

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/database/schema"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/repository"
)

type companyEvent struct {
	Kind    string
	Payload map[string]any
}

// subscribe adds an enabled webhook subscription to the given events.
func (f companyRepoFixture) subscribe(t *testing.T, id string, events ...string) {
	t.Helper()
	settings, err := json.Marshal(map[string]any{"event_types": events})
	require.NoError(t, err)
	_, err = f.db.Exec(`INSERT INTO webhook_subscriptions (id, name, url, secret, settings, enabled) VALUES ($1, $1, 'https://hooks.example.test', 'secret', $2, true)`, id, settings)
	require.NoError(t, err)
}

func (f companyRepoFixture) deliveries(t *testing.T, subscriptionID string) []companyEvent {
	t.Helper()
	rows, err := f.db.Query(`SELECT event_type, payload FROM webhook_deliveries WHERE subscription_id = $1 ORDER BY created_at, event_type`, subscriptionID)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	var out []companyEvent
	for rows.Next() {
		var e companyEvent
		var raw []byte
		require.NoError(t, rows.Scan(&e.Kind, &raw))
		require.NoError(t, json.Unmarshal(raw, &e.Payload))
		out = append(out, e)
	}
	require.NoError(t, rows.Err())
	return out
}

func (f companyRepoFixture) timelineKinds(t *testing.T, contactID string) []string {
	t.Helper()
	rows, err := f.db.Query(`SELECT kind FROM contact_timeline WHERE contact_id = $1::uuid AND entity_type = 'contact_company' ORDER BY db_created_at, kind`, contactID)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var k string
		require.NoError(t, rows.Scan(&k))
		out = append(out, k)
	}
	require.NoError(t, rows.Err())
	return out
}

func kinds(events []companyEvent) []string {
	out := make([]string, 0, len(events))
	for _, e := range events {
		out = append(out, e.Kind)
	}
	return out
}

func TestContactCompanyLinkTriggersRecordTimelineAndWebhooks(t *testing.T) {
	suite, fixture := newCompanyRepoSuite(t)
	wsRepo := suite.ServerManager.GetApp().GetWorkspaceRepository()
	links := repository.NewContactCompanyRepository(wsRepo)
	timeline := repository.NewContactTimelineRepository(wsRepo)
	ctx := context.Background()

	write := func(f companyRepoFixture, op domain.ContactLinkOperation, contactID string, entries ...domain.ContactCompanyEntry) {
		t.Helper()
		_, err := links.WriteContactLinks(ctx, f.ws, domain.ContactLinkRequest{
			Operation: op, Contact: domain.ContactDesignation{ContactID: contactID}, Entries: entries, Source: domain.ContactCompanySourceAPI,
		})
		require.NoError(t, err)
	}

	t.Run("linked, updated and unlinked, once each and nothing for an unchanged link", func(t *testing.T) {
		f := fixture(t)
		f.subscribe(t, "links", "company.linked", "company.link_updated", "company.unlinked")
		f.subscribe(t, "other", "contact.updated")
		ada := f.contact(t, "ada@example.test")
		acme := f.company(t, &domain.Company{Name: "Acme", ExternalID: &domain.NullableString{String: "crm-acme"}})

		write(f, domain.ContactLinkOperationLink, ada, domain.ContactCompanyEntry{Company: domain.CompanyRef{ID: acme}, Role: ns("CTO")})
		write(f, domain.ContactLinkOperationLink, ada, domain.ContactCompanyEntry{Company: domain.CompanyRef{ID: acme}, Role: ns("CTO")})
		_, err := f.db.Exec(`UPDATE contact_companies SET updated_at = clock_timestamp(), source = 'console' WHERE contact_id = $1::uuid`, ada)
		require.NoError(t, err)
		write(f, domain.ContactLinkOperationLink, ada, domain.ContactCompanyEntry{Company: domain.CompanyRef{ID: acme}, Role: ns("CEO")})
		write(f, domain.ContactLinkOperationUnlink, ada, domain.ContactCompanyEntry{Company: domain.CompanyRef{ID: acme}})

		assert.Equal(t, []string{"company.linked", "company.link_updated", "company.unlinked"}, f.timelineKinds(t, ada))
		got := f.deliveries(t, "links")
		require.Equal(t, []string{"company.linked", "company.link_updated", "company.unlinked"}, kinds(got))
		assert.Equal(t, ada, got[0].Payload["contact_id"])
		assert.Equal(t, "ada@example.test", got[0].Payload["email"])
		assert.Equal(t, map[string]any{"id": acme, "external_id": "crm-acme", "name": "Acme"}, got[0].Payload["company"])
		assert.NotContains(t, got[0].Payload, "company_id")
		assert.Equal(t, "CTO", got[0].Payload["role"])
		assert.Equal(t, true, got[0].Payload["is_primary"], "the first link of a contact is its primary")
		assert.Equal(t, "CEO", got[1].Payload["role"])
		assert.Equal(t, "CTO", got[1].Payload["previous_role"])
		assert.Equal(t, "CEO", got[2].Payload["role"])
		assert.Empty(t, f.deliveries(t, "other"))

		entries, _, err := timeline.List(ctx, f.ws, nil, ada, 10, nil, domain.TimelineEntityTypeFilter{Only: []string{domain.TimelineEntityContactCompany}})
		require.NoError(t, err)
		require.Len(t, entries, 3)
		for _, e := range entries {
			assert.Equal(t, map[string]any{"id": acme, "name": "Acme"}, e.EntityData)
			require.NotNil(t, e.EntityID)
			assert.Equal(t, acme, *e.EntityID)
		}
	})

	t.Run("a primary moved between two links records both", func(t *testing.T) {
		f := fixture(t)
		f.subscribe(t, "links", "company.link_updated")
		ada := f.contact(t, "ada@example.test")
		a := f.company(t, &domain.Company{Name: "A"})
		b := f.company(t, &domain.Company{Name: "B"})
		write(f, domain.ContactLinkOperationLink, ada, domain.ContactCompanyEntry{Company: domain.CompanyRef{ID: a}})
		write(f, domain.ContactLinkOperationLink, ada, domain.ContactCompanyEntry{Company: domain.CompanyRef{ID: b}})
		write(f, domain.ContactLinkOperationSetPrimary, ada, domain.ContactCompanyEntry{Company: domain.CompanyRef{ID: b}})

		got := f.deliveries(t, "links")
		require.Len(t, got, 2)
		byCompany := map[string]map[string]any{}
		for _, e := range got {
			byCompany[e.Payload["company"].(map[string]any)["id"].(string)] = e.Payload
		}
		assert.Equal(t, false, byCompany[a]["is_primary"])
		assert.Equal(t, true, byCompany[a]["previous_is_primary"])
		assert.Equal(t, true, byCompany[b]["is_primary"])
		assert.Equal(t, false, byCompany[b]["previous_is_primary"])
	})

	t.Run("nothing for a contact deleted before the commit", func(t *testing.T) {
		f := fixture(t)
		f.subscribe(t, "links", "company.linked", "company.unlinked")
		ada := f.contact(t, "ada@example.test")
		acme := f.company(t, &domain.Company{Name: "Acme"})
		tx, err := f.db.Begin()
		require.NoError(t, err)
		_, err = tx.Exec(`INSERT INTO contact_companies (contact_id, company_id, is_primary, source) VALUES ($1::uuid, $2, true, 'api')`, ada, acme)
		require.NoError(t, err)
		_, err = tx.Exec(`DELETE FROM contact_companies WHERE contact_id = $1::uuid`, ada)
		require.NoError(t, err)
		_, err = tx.Exec(`DELETE FROM contacts WHERE id = $1::uuid`, ada)
		require.NoError(t, err)
		require.NoError(t, tx.Commit())
		assert.Empty(t, f.deliveries(t, "links"))
		assert.Zero(t, f.count(t, `SELECT count(*) FROM contact_timeline WHERE entity_type = 'contact_company'`))
	})

	for _, guc := range []string{schema.RetentionPurgeGUC, schema.CompanyDeleteGUC} {
		t.Run("nothing under "+guc, func(t *testing.T) {
			f := fixture(t)
			f.subscribe(t, "links", "company.unlinked")
			ada := f.contact(t, "ada@example.test")
			acme := f.company(t, &domain.Company{Name: "Acme"})
			write(f, domain.ContactLinkOperationLink, ada, domain.ContactCompanyEntry{Company: domain.CompanyRef{ID: acme}})
			tx, err := f.db.Begin()
			require.NoError(t, err)
			_, err = tx.Exec(`SELECT set_config($1, 'on', true)`, guc)
			require.NoError(t, err)
			_, err = tx.Exec(`DELETE FROM contact_companies WHERE contact_id = $1::uuid`, ada)
			require.NoError(t, err)
			require.NoError(t, tx.Commit())
			assert.Empty(t, f.deliveries(t, "links"))
			assert.Equal(t, []string{"company.linked"}, f.timelineKinds(t, ada))
		})
	}

	t.Run("nothing for the link of a company being deleted", func(t *testing.T) {
		f := fixture(t)
		f.subscribe(t, "links", "company.linked", "company.link_updated", "company.unlinked")
		ada := f.contact(t, "ada@example.test")
		bob := f.contact(t, "bob@example.test")
		acme := f.company(t, &domain.Company{Name: "Acme"})
		write(f, domain.ContactLinkOperationLink, ada, domain.ContactCompanyEntry{Company: domain.CompanyRef{ID: acme}})
		_, err := f.db.Exec(`UPDATE companies SET deleting_at = now() WHERE id = $1`, acme)
		require.NoError(t, err)

		_, err = f.db.Exec(`UPDATE contact_companies SET role = 'CEO' WHERE contact_id = $1::uuid`, ada)
		require.NoError(t, err)
		_, err = f.db.Exec(`INSERT INTO contact_companies (contact_id, company_id, is_primary, source) VALUES ($1::uuid, $2, true, 'api')`, bob, acme)
		require.NoError(t, err)
		_, err = f.db.Exec(`DELETE FROM contact_companies WHERE company_id = $1`, acme)
		require.NoError(t, err)

		assert.Equal(t, []string{"company.linked"}, kinds(f.deliveries(t, "links")))
		assert.Equal(t, []string{"company.linked"}, f.timelineKinds(t, ada))
		assert.Empty(t, f.timelineKinds(t, bob))
	})

	t.Run("a link queues its contact through the timeline", func(t *testing.T) {
		f := fixture(t)
		ada := f.contact(t, "ada@example.test")
		acme := f.company(t, &domain.Company{Name: "Acme"})
		_, err := f.db.Exec(`DELETE FROM contact_segment_queue`)
		require.NoError(t, err)
		_, err = f.db.Exec(`INSERT INTO contact_companies (contact_id, company_id, is_primary, source) VALUES ($1::uuid, $2, true, 'api')`, ada, acme)
		require.NoError(t, err)
		assert.Equal(t, 1, f.count(t, `SELECT count(*) FROM contact_segment_queue WHERE contact_id = $1::uuid`, ada))
	})
}

func TestCompanyWebhookTriggerSendsCreatedUpdatedAndDeletedOnce(t *testing.T) {
	_, fixture := newCompanyRepoSuite(t)
	ctx := context.Background()
	f := fixture(t)
	f.subscribe(t, "companies", "company.created", "company.updated", "company.deleted")

	created, _, err := f.repo.UpsertCompany(ctx, f.ws, &domain.Company{Name: "Acme", ExternalID: ns("crm-acme"), Domains: []string{"acme.com"}}, domain.UpsertCompanyOptions{})
	require.NoError(t, err)
	_, _, err = f.repo.UpsertCompany(ctx, f.ws, &domain.Company{ID: created.ID, Name: "Acme Corp"}, domain.UpsertCompanyOptions{})
	require.NoError(t, err)

	// Technical columns and updated_at alone send nothing.
	_, err = f.db.Exec(`UPDATE companies SET segment_refresh_revision = segment_refresh_revision + 1, segment_swept_revision = segment_swept_revision + 1, segment_refresh_cursor = gen_random_uuid(), updated_at = now(), db_updated_at = now() WHERE id = $1`, created.ID)
	require.NoError(t, err)

	// The mark sends company.deleted once; nothing while deleting, nothing at the final DELETE.
	_, err = f.db.Exec(`UPDATE companies SET deleting_at = now() WHERE id = $1`, created.ID)
	require.NoError(t, err)
	_, err = f.db.Exec(`UPDATE companies SET deleting_at = now(), name = 'Gone' WHERE id = $1`, created.ID)
	require.NoError(t, err)
	_, err = f.db.Exec(`DELETE FROM companies WHERE id = $1`, created.ID)
	require.NoError(t, err)

	got := f.deliveries(t, "companies")
	require.Equal(t, []string{"company.created", "company.updated", "company.deleted"}, kinds(got))
	company := func(i int) map[string]any { return got[i].Payload["company"].(map[string]any) }
	assert.Equal(t, created.ID, company(0)["id"])
	assert.Equal(t, "crm-acme", company(0)["external_id"])
	assert.Equal(t, "Acme", company(0)["name"])
	assert.Equal(t, "Acme Corp", company(1)["name"])
	assert.Equal(t, created.ID, company(2)["id"])
	assert.Equal(t, "crm-acme", company(2)["external_id"])
	for i := range got {
		assert.NotContains(t, company(i), "segment_refresh_revision")
		assert.NotContains(t, company(i), "deleting_at")
	}
}
