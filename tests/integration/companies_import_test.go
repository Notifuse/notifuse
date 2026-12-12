//go:build integration
// +build integration

package integration

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/app"
	"github.com/Notifuse/notifuse/tests/testutil"
)

type companyAPIHarness struct {
	t      *testing.T
	client *testutil.APIClient
	db     *sql.DB
	ws     string
}

func newCompanyAPIHarness(t *testing.T, suite *testutil.IntegrationTestSuite) *companyAPIHarness {
	t.Helper()
	user, err := suite.DataFactory.CreateUser()
	require.NoError(t, err)
	workspace, err := suite.DataFactory.CreateWorkspace()
	require.NoError(t, err)
	require.NoError(t, suite.DataFactory.AddUserToWorkspace(user.ID, workspace.ID, "owner"))
	require.NoError(t, suite.APIClient.Login(user.Email, "password"))
	suite.APIClient.SetWorkspaceID(workspace.ID)
	db, err := suite.DataFactory.GetWorkspaceDB(workspace.ID)
	require.NoError(t, err)
	return &companyAPIHarness{t: t, client: suite.APIClient, db: db, ws: workspace.ID}
}

func newCompanyAPISuite(t *testing.T) *testutil.IntegrationTestSuite {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	t.Cleanup(testutil.CleanupTestEnvironment)
	suite := testutil.NewIntegrationTestSuite(t, func(cfg *config.Config) testutil.AppInterface { return app.NewApp(cfg) })
	t.Cleanup(func() { suite.Cleanup() })
	return suite
}

func (h *companyAPIHarness) exec(query string, args ...any) {
	h.t.Helper()
	_, err := h.db.Exec(query, args...)
	require.NoError(h.t, err)
}

func (h *companyAPIHarness) count(query string, args ...any) int {
	h.t.Helper()
	var n int
	require.NoError(h.t, h.db.QueryRow(query, args...).Scan(&n))
	return n
}

func (h *companyAPIHarness) post(endpoint string, body map[string]any) (int, map[string]any) {
	h.t.Helper()
	body["workspace_id"] = h.ws
	resp, err := h.client.Post(endpoint, body)
	require.NoError(h.t, err)
	defer func() { _ = resp.Body.Close() }()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func (h *companyAPIHarness) contactID(email string) string {
	h.t.Helper()
	var id string
	require.NoError(h.t, h.db.QueryRow(`SELECT id::text FROM contacts WHERE email = $1`, email).Scan(&id))
	return id
}

// linkedCompanies returns the names of the companies a contact (by email) is linked to,
// with the primary marked and the source of each link.
func (h *companyAPIHarness) linkedCompanies(email string) map[string]string {
	h.t.Helper()
	rows, err := h.db.Query(`SELECT co.name, cc.is_primary, cc.source FROM contact_companies cc
		JOIN contacts c ON c.id = cc.contact_id JOIN companies co ON co.id = cc.company_id WHERE c.email = $1`, email)
	require.NoError(h.t, err)
	defer func() { _ = rows.Close() }()
	out := map[string]string{}
	for rows.Next() {
		var name, source string
		var primary bool
		require.NoError(h.t, rows.Scan(&name, &primary, &source))
		if primary {
			source += ",primary"
		}
		out[name] = source
	}
	require.NoError(h.t, rows.Err())
	return out
}

// importByEmailDomainStates sets, in SQL, the states the import by email domain must handle,
// including those the API refuses: a company owning a webmail domain and one owning a
// disposable domain, and a company being deleted whose domain row is still there.
func (h *companyAPIHarness) importByEmailDomainStates() (cappedEmail string, byIDContact string) {
	h.exec(`INSERT INTO companies (id, name) VALUES ('a', 'A'), ('w', 'W'), ('j', 'J'), ('d', 'D'), ('b', 'B')`)
	h.exec(`INSERT INTO company_domains (domain, company_id, is_primary) VALUES
		('acme.com', 'a', true), ('gmail.com', 'w', true), ('mailinator.com', 'j', true), ('old.com', 'd', true), ('beta.com', 'b', true)`)
	h.exec(`UPDATE companies SET deleting_at = now() WHERE id = 'd'`)
	// A contact already linked to A, and one at the cap of 50 links.
	h.exec(`INSERT INTO contacts (email) VALUES ('linked@acme.com'), ('cap@acme.com'), ('noemail@elsewhere.org')`)
	h.exec(`INSERT INTO contact_companies (contact_id, company_id, is_primary, source) SELECT id, 'a', true, 'api' FROM contacts WHERE email = 'linked@acme.com'`)
	h.exec(`INSERT INTO companies (id, name) SELECT 'cap' || g, 'Cap ' || g FROM generate_series(1, 50) g`)
	h.exec(`INSERT INTO contact_companies (contact_id, company_id, is_primary, source)
		SELECT c.id, 'cap' || g, g = 1, 'api' FROM contacts c, generate_series(1, 50) g WHERE c.email = 'cap@acme.com'`)
	h.exec(`DELETE FROM contact_segment_queue`)
	return "cap@acme.com", h.contactID("noemail@elsewhere.org")
}

func importByEmailDomainLines(byID string) []map[string]any {
	return []map[string]any{
		{"email": "new@acme.com"},
		{"email": "x@unknown.io"},
		{"email": "g@gmail.com"},
		{"email": "j@mailinator.com"},
		{"email": "o@old.com"},
		{"email": "e@acme.com", "companies": []any{}},
		{"email": "b2@acme.com", "companies": []any{map[string]any{"company_id": "b"}}},
		{"id": byID, "first_name": "By id"},
		{"email": "linked@acme.com"},
		{"email": "cap@acme.com"},
		{"email": "dup@acme.com"},
		{"email": "dup@acme.com", "first_name": "Again"},
	}
}

func TestImportByEmailDomainLinksOnlyExistingCompanies(t *testing.T) {
	suite := newCompanyAPISuite(t)

	t.Run("with the option", func(t *testing.T) {
		h := newCompanyAPIHarness(t, suite)
		_, byID := h.importByEmailDomainStates()
		// Subscribed after the starting states, so that only the import's links are delivered.
		h.exec(`INSERT INTO webhook_subscriptions (id, name, url, secret, settings, enabled) VALUES ('s', 's', 'https://hooks.example.test', 'x', '{"event_types":["company.linked"]}', true)`)

		status, body := h.post("/api/contacts.import", map[string]any{"contacts": importByEmailDomainLines(byID), "link_companies_by_email_domain": true})
		require.Equal(t, http.StatusOK, status, body)
		assert.Equal(t, float64(2), body["linked_by_email_domain"])
		ops := body["operations"].([]any)
		require.Len(t, ops, 12, "row by row: every line gives its operation")
		for i, op := range ops {
			assert.NotEqual(t, "error", op.(map[string]any)["action"], "line %d: %v", i, op)
		}

		assert.Equal(t, map[string]string{"A": "import,primary"}, h.linkedCompanies("new@acme.com"))
		assert.Equal(t, map[string]string{"A": "import,primary"}, h.linkedCompanies("dup@acme.com"))
		for _, email := range []string{"x@unknown.io", "g@gmail.com", "j@mailinator.com", "o@old.com", "e@acme.com", "noemail@elsewhere.org"} {
			assert.Empty(t, h.linkedCompanies(email), email)
		}
		assert.Equal(t, map[string]string{"B": "import,primary"}, h.linkedCompanies("b2@acme.com"), "declared companies only")
		assert.Equal(t, map[string]string{"A": "api,primary"}, h.linkedCompanies("linked@acme.com"), "an existing link unchanged")
		assert.Len(t, h.linkedCompanies("cap@acme.com"), 50, "the derived entry is dropped at the cap, without error")
		assert.Zero(t, h.count(`SELECT count(*) FROM companies WHERE id NOT IN ('a','w','j','d','b') AND id NOT LIKE 'cap%'`), "no company created")
		assert.Equal(t, 3, h.count(`SELECT count(*) FROM webhook_deliveries WHERE event_type = 'company.linked'`), "one company.linked per link")
	})

	t.Run("without the option, the same call links the declared companies only", func(t *testing.T) {
		h := newCompanyAPIHarness(t, suite)
		_, byID := h.importByEmailDomainStates()
		status, body := h.post("/api/contacts.import", map[string]any{"contacts": importByEmailDomainLines(byID)})
		require.Equal(t, http.StatusOK, status, body)
		assert.Equal(t, float64(0), body["linked_by_email_domain"])
		assert.Equal(t, map[string]string{"B": "import,primary"}, h.linkedCompanies("b2@acme.com"))
		assert.Empty(t, h.linkedCompanies("new@acme.com"))
		assert.Empty(t, h.linkedCompanies("dup@acme.com"))
	})

	t.Run("by email alone with no domain found keeps the bulk path", func(t *testing.T) {
		h := newCompanyAPIHarness(t, suite)
		h.importByEmailDomainStates()
		status, body := h.post("/api/contacts.import", map[string]any{
			"contacts":                       []map[string]any{{"email": "a@nowhere.io"}, {"email": "a@nowhere.io", "first_name": "Last"}},
			"link_companies_by_email_domain": true,
		})
		require.Equal(t, http.StatusOK, status, body)
		assert.Len(t, body["operations"].([]any), 1, "the bulk path keeps the last line of an address")
	})
}

func TestContactImportWithCompaniesKeepsImportSemantics(t *testing.T) {
	suite := newCompanyAPISuite(t)
	h := newCompanyAPIHarness(t, suite)
	h.exec(`INSERT INTO companies (id, name) VALUES ('a', 'A')`)
	h.exec(`INSERT INTO company_domains (domain, company_id, is_primary) VALUES ('acme.com', 'a', true)`)
	h.exec(`INSERT INTO contacts (email, first_name, last_name, created_at) VALUES ('ada@x.io', 'Ada', 'Lovelace', '2020-01-01T00:00:00Z')`)

	status, body := h.post("/api/contacts.import", map[string]any{"contacts": []map[string]any{
		{"email": "ada@x.io", "first_name": nil, "last_name": "King", "companies": []any{map[string]any{"domain": "acme.com", "role": "CTO"}}},
		{"email": "new@x.io", "companies": []any{map[string]any{"company_id": "missing"}}},
		{"email": "bad@x.io", "companies": "acme"},
	}})
	require.Equal(t, http.StatusOK, status, body)
	ops := body["operations"].([]any)
	require.Len(t, ops, 3)

	var first, last sql.NullString
	var created string
	require.NoError(t, h.db.QueryRow(`SELECT first_name, last_name, created_at::date::text FROM contacts WHERE email = 'ada@x.io'`).Scan(&first, &last, &created))
	assert.Equal(t, "Ada", first.String, "a null cell keeps the stored value")
	assert.Equal(t, "King", last.String)
	assert.Equal(t, "2020-01-01", created, "created_at is kept when the line does not give it")
	var role string
	require.NoError(t, h.db.QueryRow(`SELECT role FROM contact_companies WHERE company_id = 'a'`).Scan(&role))
	assert.Equal(t, "CTO", role)

	errOps := map[string]string{}
	for _, op := range ops {
		m := op.(map[string]any)
		if m["action"] == "error" {
			errOps[m["email"].(string)] = m["error"].(string)
		}
	}
	assert.Contains(t, errOps["new@x.io"], "at index 1")
	assert.Contains(t, errOps["bad@x.io"], "at index 2")
	assert.Zero(t, h.count(`SELECT count(*) FROM contacts WHERE email IN ('new@x.io', 'bad@x.io')`), "a line in error writes nothing")
}

func TestContactUpsertWithCompanies(t *testing.T) {
	suite := newCompanyAPISuite(t)
	h := newCompanyAPIHarness(t, suite)
	h.exec(`INSERT INTO companies (id, name, external_id) VALUES ('a', 'A', 'crm-a'), ('b', 'B', NULL)`)

	status, body := h.post("/api/contacts.upsert", map[string]any{"contact": map[string]any{
		"email": "ada@x.io", "companies": []any{map[string]any{"external_id": "crm-a"}, map[string]any{"company_id": "b", "set_primary": true}},
	}})
	require.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, map[string]string{"A": "console", "B": "console,primary"}, h.linkedCompanies("ada@x.io"))

	status, body = h.post("/api/contacts.upsert", map[string]any{"contact": map[string]any{
		"email": "ada@x.io", "companies": []any{map[string]any{"company_id": "missing"}},
	}})
	assert.Equal(t, http.StatusNotFound, status, body)

	status, body = h.post("/api/contacts.upsert", map[string]any{"contact": map[string]any{
		"email": "new@x.io", "companies": []any{map[string]any{"company_id": "missing"}},
	}})
	assert.Equal(t, http.StatusNotFound, status, body)
	assert.Zero(t, h.count(`SELECT count(*) FROM contacts WHERE email = 'new@x.io'`), "the refused link writes no contact")
}

// Every path normalizes a domain the same way, however many "www." it carries: a company imported
// with www.www.www.acme.com owns acme.com, the same company a second line names by acme.com, and
// a contact at www.acme.com (exact email-domain match) is linked to no company.
func TestImportNormalizesRepeatedWWWOnEveryPath(t *testing.T) {
	suite := newCompanyAPISuite(t)
	h := newCompanyAPIHarness(t, suite)

	status, body := h.post("/api/companies.import", map[string]any{"companies": []any{
		map[string]any{"name": "A", "domains": []string{"www.www.www.acme.com"}},
		map[string]any{"name": "B", "domains": []string{"acme.com"}},
	}})
	require.Equal(t, http.StatusOK, status, body)
	results := body["results"].([]any)
	require.Len(t, results, 2)
	assert.Equal(t, "create", results[0].(map[string]any)["action"])
	assert.Equal(t, "update", results[1].(map[string]any)["action"], "the same company: acme.com both times")
	assert.Equal(t, results[0].(map[string]any)["company_id"], results[1].(map[string]any)["company_id"])
	assert.Equal(t, 1, h.count(`SELECT count(*) FROM company_domains WHERE domain = 'acme.com'`))
	assert.Zero(t, h.count(`SELECT count(*) FROM company_domains WHERE domain LIKE 'www.%'`))

	status, body = h.post("/api/contacts.import", map[string]any{
		"contacts":                       []map[string]any{{"email": "jean@www.acme.com"}, {"email": "ana@acme.com"}},
		"link_companies_by_email_domain": true,
	})
	require.Equal(t, http.StatusOK, status, body)
	assert.Empty(t, h.linkedCompanies("jean@www.acme.com"), "www.acme.com is not acme.com for an email")
	assert.Len(t, h.linkedCompanies("ana@acme.com"), 1)
}
