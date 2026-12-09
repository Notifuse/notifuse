//go:build integration
// +build integration

package integration

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

func (h *companyAPIHarness) get(endpoint string, params map[string]string) (int, map[string]any) {
	h.t.Helper()
	params["workspace_id"] = h.ws
	resp, err := h.client.Get(endpoint, params)
	require.NoError(h.t, err)
	defer func() { _ = resp.Body.Close() }()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func resultStatuses(t *testing.T, body map[string]any) []string {
	t.Helper()
	results, ok := body["results"].([]any)
	require.True(t, ok, "results: %v", body)
	out := make([]string, 0, len(results))
	for _, r := range results {
		out = append(out, r.(map[string]any)["status"].(string))
	}
	return out
}

// TestCompaniesAPI walks the companies routes through the HTTP server, as a client sees them.
func TestCompaniesAPI(t *testing.T) {
	suite := newCompanyAPISuite(t)
	h := newCompanyAPIHarness(t, suite)

	// Create, then find by domain with the card's figures.
	code, body := h.post("/api/companies.upsert", map[string]any{"company": map[string]any{
		"name": "Acme", "external_id": "crm-acme", "domains": []string{"acme.com", "acme.fr"}, "primary_domain": "acme.fr", "city": "Lyon",
	}})
	require.Equal(t, http.StatusOK, code, body)
	assert.Equal(t, true, body["created"])
	acme := body["company"].(map[string]any)["id"].(string)

	code, body = h.post("/api/companies.upsert", map[string]any{"company": map[string]any{"external_id": "crm-acme", "city": nil}})
	require.Equal(t, http.StatusOK, code, body)
	assert.Equal(t, false, body["created"], "found again by its external_id")
	assert.Nil(t, body["company"].(map[string]any)["city"], "null clears the city")

	code, body = h.post("/api/companies.upsert", map[string]any{"company": map[string]any{"name": "Gmail", "domains": []string{"gmail.com"}}})
	assert.Equal(t, http.StatusBadRequest, code, body)

	// Contacts, linked by email, by id, and one unknown.
	for _, email := range []string{"ada@acme.com", "bob@acme.com"} {
		code, body = h.post("/api/contacts.upsert", map[string]any{"contact": map[string]any{"email": email}})
		require.Equal(t, http.StatusOK, code, body)
	}
	bob := h.contactID("bob@acme.com")
	code, body = h.post("/api/companies.link", map[string]any{"domain": "acme.com", "role": "CTO",
		"contacts": []map[string]any{{"email": "ada@acme.com"}, {"contact_id": bob}, {"email": "nobody@acme.com"}, {"contact_id": bob, "email": "ada@acme.com"}}})
	require.Equal(t, http.StatusOK, code, body)
	assert.Equal(t, []string{"linked", "linked", "contact_not_found", "contact_identity_conflict"}, resultStatuses(t, body))

	code, body = h.post("/api/companies.link", map[string]any{"company_id": acme, "contacts": []map[string]any{{"email": "ada@acme.com"}}})
	require.Equal(t, http.StatusOK, code, body)
	assert.Equal(t, []string{"unchanged"}, resultStatuses(t, body), "linking again is idempotent")

	code, body = h.post("/api/companies.link", map[string]any{"company_id": "nope", "contacts": []map[string]any{{"email": "ada@acme.com"}}})
	assert.Equal(t, http.StatusNotFound, code, body)

	code, body = h.get("/api/companies.get", map[string]string{"domain": "acme.fr"})
	require.Equal(t, http.StatusOK, code, body)
	company := body["company"].(map[string]any)
	assert.Equal(t, acme, company["id"])
	stats := company["stats"].(map[string]any)
	assert.EqualValues(t, 2, stats["contact_count"])
	assert.EqualValues(t, 2, stats["primary_contact_count"], "a first link becomes the contact's primary")

	code, body = h.get("/api/companies.contacts", map[string]string{"company_id": acme, "limit": "1"})
	require.Equal(t, http.StatusOK, code, body)
	page := body["contacts"].([]any)
	require.Len(t, page, 1)
	assert.Equal(t, "CTO", page[0].(map[string]any)["role"])
	require.NotEmpty(t, body["next_cursor"])
	code, body = h.get("/api/companies.contacts", map[string]string{"company_id": acme, "cursor": body["next_cursor"].(string)})
	require.Equal(t, http.StatusOK, code, body)
	assert.Len(t, body["contacts"], 1)
	assert.Empty(t, body["next_cursor"])

	// A second company, made Ada's explicit primary.
	code, body = h.post("/api/companies.import", map[string]any{"companies": []any{
		map[string]any{"name": "Beta", "domains": []string{"beta.io"}},
		map[string]any{"external_id": "crm-acme", "domains": []string{"beta.io"}},
		map[string]any{"domains": []string{"nameless.io"}},
	}})
	require.Equal(t, http.StatusOK, code, body)
	results := body["results"].([]any)
	require.Len(t, results, 3)
	assert.Equal(t, "create", results[0].(map[string]any)["action"])
	assert.Equal(t, "error", results[1].(map[string]any)["action"], "an external_id and a domain of two companies")
	assert.Equal(t, "error", results[2].(map[string]any)["action"], "a creation without a name")
	beta := results[0].(map[string]any)["company_id"].(string)

	code, body = h.post("/api/companies.setPrimary", map[string]any{"company_id": beta, "email": "ada@acme.com"})
	assert.Equal(t, http.StatusNotFound, code, "Ada is not linked to Beta yet: %v", body)
	code, body = h.post("/api/companies.link", map[string]any{"company_id": beta, "contacts": []map[string]any{{"email": "ada@acme.com"}}})
	require.Equal(t, http.StatusOK, code, body)
	code, body = h.post("/api/companies.setPrimary", map[string]any{"company_id": beta, "email": "ada@acme.com"})
	require.Equal(t, http.StatusOK, code, body)
	assert.Equal(t, "updated", body["status"])
	assert.Equal(t, "beta,console,primary acme,console", func() string {
		links := h.linkedCompanies("ada@acme.com")
		return "beta," + links["Beta"] + " acme," + links["Acme"]
	}(), "an owner's session links as console")

	code, body = h.get("/api/companies.list", map[string]string{"search": "ac", "with_stats": "true"})
	require.Equal(t, http.StatusOK, code, body)
	list := body["companies"].([]any)
	require.Len(t, list, 1)
	assert.EqualValues(t, 1, list[0].(map[string]any)["stats"].(map[string]any)["primary_contact_count"], "only Bob keeps Acme as primary")

	// Unlink, then delete.
	code, body = h.post("/api/companies.unlink", map[string]any{"company_id": acme, "contacts": []map[string]any{{"email": "ada@acme.com"}, {"email": "ada@acme.com"}}})
	require.Equal(t, http.StatusOK, code, body)
	assert.Equal(t, []string{"unlinked", "not_linked"}, resultStatuses(t, body))

	code, body = h.post("/api/companies.delete", map[string]any{"id": acme})
	require.Equal(t, http.StatusOK, code, body)
	assert.Equal(t, "deleting", body["status"])
	code, _ = h.get("/api/companies.get", map[string]string{"id": acme})
	assert.Equal(t, http.StatusNotFound, code, "a company being deleted is hidden at once")
	code, _ = h.get("/api/companies.contacts", map[string]string{"company_id": acme})
	assert.Equal(t, http.StatusNotFound, code)
	code, _ = h.post("/api/companies.delete", map[string]any{"id": acme})
	assert.Equal(t, http.StatusOK, code, "a deletion under way is not an error")
	code, _ = h.post("/api/companies.delete", map[string]any{"id": "nope"})
	assert.Equal(t, http.StatusNotFound, code)

	// Deletion and import are recorded; link writes are not.
	audited := func(action, targetID string) int {
		var n int
		require.NoError(t, suite.DBManager.GetDB().QueryRow(
			`SELECT count(*) FROM audit_logs WHERE workspace_id = $1 AND action = $2 AND ($3 = '' OR (target_type = 'company' AND target_id = $3))`,
			h.ws, action, targetID).Scan(&n))
		return n
	}
	require.Eventually(t, func() bool { return audited("companies.delete", acme) >= 1 && audited("companies.import", "") == 1 }, 5*time.Second, 50*time.Millisecond)
	for _, action := range []string{"companies.upsert", "companies.link", "companies.unlink", "companies.setPrimary"} {
		assert.Zero(t, audited(action, ""), action)
	}
}

func TestCompaniesAPIFollowsTheContactsPermission(t *testing.T) {
	suite := newCompanyAPISuite(t)
	owner := newCompanyAPIHarness(t, suite)
	code, body := owner.post("/api/companies.upsert", map[string]any{"company": map[string]any{"name": "Acme"}})
	require.Equal(t, http.StatusOK, code, body)
	acme := body["company"].(map[string]any)["id"].(string)

	member, err := suite.DataFactory.CreateUser()
	require.NoError(t, err)
	require.NoError(t, suite.DataFactory.AddUserToWorkspace(member.ID, owner.ws, "member"))
	setPerms := func(p domain.ResourcePermissions) {
		perms := domain.NewEmptyPermissions()
		perms[domain.PermissionResourceContacts] = p
		raw, err := json.Marshal(perms)
		require.NoError(t, err)
		_, err = suite.DBManager.GetDB().Exec(`UPDATE user_workspaces SET permissions = $1 WHERE user_id = $2 AND workspace_id = $3`, raw, member.ID, owner.ws)
		require.NoError(t, err)
	}
	require.NoError(t, suite.APIClient.Login(member.Email, "password"))

	setPerms(domain.ResourcePermissions{Read: true})
	code, _ = owner.get("/api/companies.list", map[string]string{})
	assert.Equal(t, http.StatusOK, code)
	code, _ = owner.get("/api/companies.get", map[string]string{"id": acme})
	assert.Equal(t, http.StatusOK, code)
	for endpoint, payload := range map[string]map[string]any{
		"/api/companies.upsert":     {"company": map[string]any{"name": "B"}},
		"/api/companies.delete":     {"id": acme},
		"/api/companies.import":     {"companies": []any{map[string]any{"name": "C"}}},
		"/api/companies.link":       {"company_id": acme, "contacts": []map[string]any{{"email": "a@b.io"}}},
		"/api/companies.unlink":     {"company_id": acme, "contacts": []map[string]any{{"email": "a@b.io"}}},
		"/api/companies.setPrimary": {"company_id": acme, "email": "a@b.io"},
	} {
		code, body := owner.post(endpoint, payload)
		assert.Equal(t, http.StatusForbidden, code, "%s with contacts:read only: %v", endpoint, body)
	}

	setPerms(domain.ResourcePermissions{})
	code, _ = owner.get("/api/companies.list", map[string]string{})
	assert.Equal(t, http.StatusForbidden, code, "no contacts access, no companies")
	code, _ = owner.get("/api/companies.contacts", map[string]string{"company_id": acme})
	assert.Equal(t, http.StatusForbidden, code)
}

func TestContactReadsCarryTheirCompanies(t *testing.T) {
	suite := newCompanyAPISuite(t)
	h := newCompanyAPIHarness(t, suite)

	code, body := h.post("/api/companies.upsert", map[string]any{"company": map[string]any{"name": "Acme", "domains": []string{"acme.com"}}})
	require.Equal(t, http.StatusOK, code, body)
	acme := body["company"].(map[string]any)["id"].(string)
	code, body = h.post("/api/companies.upsert", map[string]any{"company": map[string]any{"name": "Gone"}})
	require.Equal(t, http.StatusOK, code, body)
	gone := body["company"].(map[string]any)["id"].(string)

	code, body = h.post("/api/contacts.upsert", map[string]any{"contact": map[string]any{"email": "ada@acme.com", "external_id": "crm-ada",
		"companies": []map[string]any{{"company_id": gone}, {"domain": "acme.com", "role": "CTO", "set_primary": true}}}})
	require.Equal(t, http.StatusOK, code, body)
	code, body = h.post("/api/contacts.upsert", map[string]any{"contact": map[string]any{"email": "bob@beta.io"}})
	require.Equal(t, http.StatusOK, code, body)
	ada := h.contactID("ada@acme.com")
	code, body = h.post("/api/companies.delete", map[string]any{"id": gone})
	require.Equal(t, http.StatusOK, code, body)

	for _, read := range []struct {
		endpoint string
		params   map[string]string
	}{
		{"/api/contacts.getByEmail", map[string]string{"email": "ada@acme.com"}},
		{"/api/contacts.getByExternalID", map[string]string{"external_id": "crm-ada"}},
		{"/api/contacts.getByID", map[string]string{"id": ada}},
	} {
		code, body := h.get(read.endpoint, read.params)
		require.Equal(t, http.StatusOK, code, "%s: %v", read.endpoint, body)
		contact := body["contact"].(map[string]any)
		assert.Equal(t, "ada@acme.com", contact["email"])
		companies := contact["companies"].([]any)
		require.Len(t, companies, 1, "%s hides the company being deleted", read.endpoint)
		c := companies[0].(map[string]any)
		assert.Equal(t, acme, c["company_id"])
		assert.Equal(t, "acme.com", c["domain"])
		assert.Equal(t, "CTO", c["role"])
		assert.Equal(t, true, c["is_primary"])
		assert.Equal(t, true, c["primary_explicit"])
	}
	// A contact as read can be sent back unchanged: each company is designated by its company_id.
	code, body = h.get("/api/contacts.getByEmail", map[string]string{"email": "ada@acme.com"})
	require.Equal(t, http.StatusOK, code, body)
	readCompanies := body["contact"].(map[string]any)["companies"]
	code, body = h.post("/api/contacts.upsert", map[string]any{"contact": map[string]any{"email": "ada@acme.com", "companies": readCompanies}})
	require.Equal(t, http.StatusOK, code, "a read contact sent back is accepted: %v", body)
	code, body = h.get("/api/contacts.getByEmail", map[string]string{"email": "ada@acme.com"})
	require.Equal(t, http.StatusOK, code, body)
	assert.Equal(t, readCompanies, body["contact"].(map[string]any)["companies"], "sending a read contact back leaves its links as they were")

	code, body = h.get("/api/contacts.getByEmail", map[string]string{"email": "bob@beta.io"})
	require.Equal(t, http.StatusOK, code, body)
	assert.Equal(t, []any{}, body["contact"].(map[string]any)["companies"], "a contact with no company has an empty list")

	code, body = h.get("/api/contacts.list", map[string]string{"company_id": acme, "with_companies": "true"})
	require.Equal(t, http.StatusOK, code, body)
	list := body["contacts"].([]any)
	require.Len(t, list, 1, "only the contacts linked to Acme")
	assert.Equal(t, "ada@acme.com", list[0].(map[string]any)["email"])
	assert.Len(t, list[0].(map[string]any)["companies"], 1)

	code, body = h.get("/api/contacts.list", map[string]string{"company_id": gone})
	require.Equal(t, http.StatusOK, code, body)
	assert.Empty(t, body["contacts"], "a company being deleted filters to nobody")

	code, body = h.get("/api/contacts.list", map[string]string{})
	require.Equal(t, http.StatusOK, code, body)
	assert.Len(t, body["contacts"], 2)
	assert.NotContains(t, body["contacts"].([]any)[0].(map[string]any), "companies", "no companies unless asked")
}

func TestCompanyUpsertRefusesToEmptyTheName(t *testing.T) {
	suite := newCompanyAPISuite(t)
	h := newCompanyAPIHarness(t, suite)
	code, body := h.post("/api/companies.upsert", map[string]any{"company": map[string]any{"name": "Acme", "external_id": "crm-acme"}})
	require.Equal(t, http.StatusOK, code, body)
	id := body["company"].(map[string]any)["id"].(string)

	for _, name := range []any{"", "  ", nil} {
		code, body = h.post("/api/companies.upsert", map[string]any{"company": map[string]any{"id": id, "name": name}})
		assert.Equal(t, http.StatusBadRequest, code, "%q: %v", name, body)
	}
	code, body = h.post("/api/companies.import", map[string]any{"companies": []any{map[string]any{"external_id": "crm-acme", "name": ""}}})
	require.Equal(t, http.StatusOK, code, body)
	result := body["results"].([]any)[0].(map[string]any)
	assert.Equal(t, "error", result["action"])
	var stored string
	require.NoError(t, h.db.QueryRow(`SELECT name FROM companies WHERE id = $1`, id).Scan(&stored))
	assert.Equal(t, "Acme", stored, "the stored name is kept")
}
