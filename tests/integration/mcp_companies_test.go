//go:build integration
// +build integration

package integration

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service"
	"github.com/Notifuse/notifuse/tests/testutil"
)

// The company tools through /mcp: a company created and found again, a contact linked to it
// with mcp as the link's source, read back from the company, unlinked, and an audit row with
// channel mcp for each write. A key that only reads contacts sees the read tools only.
func TestMCPCompanyTools(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	suite := testutil.NewIntegrationTestSuite(t, mcpAppFactory)
	defer func() { suite.Cleanup() }()
	suite.Config.APIEndpoint = suite.ServerManager.GetURL()

	factory := suite.DataFactory
	authService := suite.ServerManager.GetApp().GetAuthService().(*service.AuthService)
	url := suite.ServerManager.GetURL()

	owner, err := factory.CreateUser()
	require.NoError(t, err)
	workspace, err := factory.CreateWorkspace()
	require.NoError(t, err)
	require.NoError(t, factory.AddUserToWorkspace(owner.ID, workspace.ID, "owner"))
	db, err := factory.GetWorkspaceDB(workspace.ID)
	require.NoError(t, err)
	ownerClient := testutil.NewAPIClient(url)
	require.NoError(t, ownerClient.Login(owner.Email, "password"))

	newKey := func(permissions domain.UserPermissions) *mcpClient {
		var options []testutil.APIKeyOption
		if permissions != nil {
			options = append(options, testutil.WithAPIKeyPermissions(permissions))
		}
		key, err := factory.CreateAPIKey(workspace.ID, options...)
		require.NoError(t, err)
		return &mcpClient{t: t, url: url, token: authService.GenerateAPIAuthToken(key)}
	}
	full := newKey(nil)
	reader := newKey(domain.UserPermissions{domain.PermissionResourceContacts: {Read: true}})

	args := func(fields string) string {
		return fmt.Sprintf(`{"workspace_id":%q,%s}`, workspace.ID, fields)
	}
	structured := func(t *testing.T, result mcpToolResult) map[string]any {
		t.Helper()
		require.False(t, result.IsError, string(result.StructuredContent))
		var out map[string]any
		require.NoError(t, json.Unmarshal(result.StructuredContent, &out))
		return out
	}

	out := structured(t, full.call("upsert_company", args(`"name":"Acme","external_id":"crm-acme","domains":["acme.com"],"city":"Lyon","custom_string_1":"Retail"`)))
	assert.Equal(t, "create", out["action"])
	companyID := out["company"].(map[string]any)["id"].(string)

	out = structured(t, full.call("upsert_company", args(`"external_id":"crm-acme","clear_fields":["city"]`)))
	assert.Equal(t, "update", out["action"])
	company := out["company"].(map[string]any)
	assert.Equal(t, companyID, company["id"])
	assert.Nil(t, company["city"], "city was cleared")
	assert.Equal(t, map[string]any{"custom_string_1": "Retail"}, company["custom_fields"])

	resp, err := ownerClient.Post("/api/contacts.upsert", map[string]any{"workspace_id": workspace.ID, "contact": map[string]any{"email": "ada@acme.com"}})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	_ = resp.Body.Close()

	out = structured(t, full.call("link_contact_to_company", args(`"domain":"acme.com","email":"ada@acme.com","role":"CTO"`)))
	assert.Equal(t, "linked", out["status"])
	contactID := out["contact_id"].(string)
	require.True(t, domain.IsContactID(contactID))
	var source, role string
	require.NoError(t, db.QueryRow(`SELECT source, role FROM contact_companies WHERE contact_id = $1 AND company_id = $2`, contactID, companyID).Scan(&source, &role))
	assert.Equal(t, domain.ContactCompanySourceMCP, source)
	assert.Equal(t, "CTO", role)

	out = structured(t, full.call("link_contact_to_company", args(fmt.Sprintf(`"company_id":%q,"contact_id":%q`, companyID, contactID))))
	assert.Equal(t, "unchanged", out["status"], "a repeated call changes nothing")

	out = structured(t, reader.call("get_company", args(`"external_id":"crm-acme"`)))
	contacts := out["contacts"].([]any)
	require.Len(t, contacts, 1)
	assert.Equal(t, contactID, contacts[0].(map[string]any)["contact_id"])
	assert.Equal(t, "CTO", contacts[0].(map[string]any)["role"])
	assert.Equal(t, true, contacts[0].(map[string]any)["is_primary"], "its first company is its main one")
	assert.Equal(t, float64(1), out["company"].(map[string]any)["stats"].(map[string]any)["contact_count"])

	out = structured(t, reader.call("list_companies", args(`"search":"acm"`)))
	require.Len(t, out["companies"].([]any), 1)

	out = structured(t, full.call("unlink_contact_from_company", args(fmt.Sprintf(`"company_id":%q,"email":"ada@acme.com"`, companyID))))
	assert.Equal(t, "unlinked", out["status"])
	out = structured(t, full.call("unlink_contact_from_company", args(fmt.Sprintf(`"company_id":%q,"email":"ada@acme.com"`, companyID))))
	assert.Equal(t, "not_linked", out["status"])

	result := full.call("get_company", args(`"domain":"nobody.example"`))
	require.True(t, result.IsError)
	assert.Contains(t, string(result.StructuredContent), `"not_found"`)

	// Every write left a row with channel mcp; the link rows name the contact.
	for action, target := range map[string]string{"companies.upsert": companyID, "companies.link": "ada@acme.com", "companies.unlink": "ada@acme.com"} {
		page := listAuditLogs(t, ownerClient, map[string]string{"workspace_id": workspace.ID, "actions": action, "target_id": target, "limit": "100"})
		require.NotEmpty(t, page.Logs, action)
		for _, row := range page.Logs {
			assert.Equal(t, "mcp", row.Metadata["channel"], action)
		}
	}

	// A key that only reads contacts sees no company write tool.
	names := reader.toolNames()
	assert.Contains(t, names, "get_company")
	assert.Contains(t, names, "list_companies")
	assert.NotContains(t, names, "upsert_company")
	assert.NotContains(t, names, "link_contact_to_company")
}
