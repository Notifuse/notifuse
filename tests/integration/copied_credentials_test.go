//go:build integration

package integration

import (
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service"
	"github.com/Notifuse/notifuse/tests/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Every workspace encrypts its credentials with the key of the instance. An owner of one
// workspace must not turn an encrypted credential of another into something they can read
// or use, whatever field they put it in, and no response may hand one out.
func TestCredentialsCopiedFromAnotherWorkspaceAreRefused(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	suite := testutil.NewIntegrationTestSuite(t, appFactory)
	defer func() { suite.Cleanup() }()
	factory := suite.DataFactory
	authService := suite.ServerManager.GetApp().GetAuthService().(*service.AuthService)

	const secret = "victim-smtp-password-7Qz4"
	victim, err := factory.CreateWorkspace()
	require.NoError(t, err)
	other, err := factory.CreateWorkspace()
	require.NoError(t, err)

	client := testutil.NewAPIClient(suite.ServerManager.GetURL())
	client.SetToken(performCompleteSignInFlow(t, client, suite.ServerManager.GetApp().GetConfig().RootEmail))
	root := suite.ServerManager.GetApp().GetConfig().RootEmail
	var rootID string
	require.NoError(t, suite.DBManager.GetDB().QueryRow(`SELECT id FROM users WHERE email = $1`, root).Scan(&rootID))
	require.NoError(t, factory.AddUserToWorkspace(rootID, victim.ID, "owner"))
	require.NoError(t, factory.AddUserToWorkspace(rootID, other.ID, "owner"))

	post := func(t *testing.T, path, body string) (int, string) {
		t.Helper()
		resp, err := client.Post(path, json.RawMessage(body))
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		raw, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp.StatusCode, string(raw)
	}
	get := func(t *testing.T, workspaceID string) string {
		t.Helper()
		resp, err := client.Get("/api/workspaces.get", map[string]string{"id": workspaceID})
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		raw, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, resp.StatusCode, string(raw))
		return string(raw)
	}
	smtp := func(fields string) string {
		return `{"kind":"smtp","rate_limit_per_minute":25,"senders":[{"id":"s1","email":"a@example.com","name":"A","is_default":true}],
			"smtp":{"host":"smtp.example.com","port":587,"use_tls":true,` + fields + `}}`
	}
	create := func(t *testing.T, workspaceID, provider string) (int, string) {
		t.Helper()
		return post(t, "/api/workspaces.createIntegration",
			`{"workspace_id":"`+workspaceID+`","name":"Relay","type":"email","provider":`+provider+`}`)
	}
	update := func(t *testing.T, workspaceID, integrationID, provider string) (int, string) {
		t.Helper()
		return post(t, "/api/workspaces.updateIntegration",
			`{"workspace_id":"`+workspaceID+`","integration_id":"`+integrationID+`","name":"Relay","provider":`+provider+`}`)
	}
	created := func(t *testing.T, workspaceID, provider string) string {
		t.Helper()
		status, raw := create(t, workspaceID, provider)
		require.Equal(t, http.StatusCreated, status, raw)
		var answer struct {
			ID string `json:"integration_id"`
		}
		require.NoError(t, json.Unmarshal([]byte(raw), &answer))
		return answer.ID
	}
	// storedPassword reads the encrypted password as the database holds it.
	storedPassword := func(t *testing.T, workspaceID, integrationID string) string {
		t.Helper()
		var value string
		require.NoError(t, suite.DBManager.GetDB().QueryRow(`
			SELECT i->'email_provider'->'smtp'->>'encrypted_password'
			FROM workspaces, jsonb_array_elements(integrations) i WHERE id = $1 AND i->>'id' = $2`,
			workspaceID, integrationID).Scan(&value))
		require.NotEmpty(t, value)
		return value
	}

	victimID := created(t, victim.ID, smtp(`"username":"postmaster","password":"`+secret+`"`))
	copied := storedPassword(t, victim.ID, victimID)
	ownID := created(t, other.ID, smtp(`"username":"me","password":"own-password-1234"`))
	ownStored := storedPassword(t, other.ID, ownID)

	t.Run("no response carries a credential, encrypted or not", func(t *testing.T) {
		body := get(t, victim.ID)
		assert.NotContains(t, body, copied)
		assert.NotContains(t, body, secret)
		assert.Contains(t, body, `"configured_credentials":["smtp.password"]`)
	})

	t.Run("a copied credential is refused in every field and nothing is written", func(t *testing.T) {
		for _, fields := range []string{
			`"encrypted_username":"` + copied + `"`, // the username is shown: it would show the password
			`"username":"me","encrypted_password":"` + copied + `"`,
			`"username":"me","auth_type":"oauth2","oauth2_provider":"microsoft","oauth2_tenant_id":"t","oauth2_client_id":"c","encrypted_oauth2_client_secret":"` + copied + `"`,
		} {
			status, raw := create(t, other.ID, smtp(fields))
			assert.Equal(t, http.StatusBadRequest, status, raw)
			assert.Contains(t, raw, "is not accepted")
			status, raw = update(t, other.ID, ownID, smtp(fields))
			assert.Equal(t, http.StatusBadRequest, status, raw)
			assert.Contains(t, raw, "is not accepted")
		}
		status, raw := post(t, "/api/workspaces.createIntegration", `{"workspace_id":"`+other.ID+`","name":"AI","type":"llm",
			"llm_provider":{"kind":"openai","openai":{"model":"m","base_url":"https://example.com/v1","encrypted_api_key":"`+copied+`"}}}`)
		assert.Equal(t, http.StatusBadRequest, status, raw)
		status, raw = post(t, "/api/workspaces.update", `{"id":"`+other.ID+`","name":"Other","settings":{"timezone":"UTC","default_language":"en",
			"languages":["en"],"file_manager":{"endpoint":"https://s3.example.com","bucket":"b","access_key":"k","encrypted_secret_key":"`+copied+`"}}}`)
		assert.Equal(t, http.StatusBadRequest, status, raw)

		body := get(t, other.ID)
		assert.NotContains(t, body, secret)
		var holders int
		require.NoError(t, suite.DBManager.GetDB().QueryRow(
			`SELECT count(*) FROM workspaces WHERE id = $1 AND (integrations::text || settings::text) LIKE '%' || $2 || '%'`,
			other.ID, copied).Scan(&holders))
		assert.Zero(t, holders)
		assert.Equal(t, ownStored, storedPassword(t, other.ID, ownID))
	})

	t.Run("an update may leave the credential out, or send back the stored one", func(t *testing.T) {
		for _, fields := range []string{`"username":"renamed"`, `"username":"renamed","encrypted_password":"` + ownStored + `"`} {
			status, raw := update(t, other.ID, ownID, smtp(fields))
			require.Equal(t, http.StatusOK, status, raw)
			assert.Equal(t, ownStored, storedPassword(t, other.ID, ownID))
			assert.Contains(t, get(t, other.ID), `"username":"renamed"`)
		}
	})

	t.Run("an update may leave out a credential the provider requires", func(t *testing.T) {
		google := `"username":"me@example.com","auth_type":"oauth2","oauth2_provider":"google","oauth2_client_id":"c"`
		id := created(t, other.ID, smtp(google+`,"oauth2_client_secret":"client-secret","oauth2_refresh_token":"refresh-token"`))
		status, raw := update(t, other.ID, id, smtp(google))
		assert.Equal(t, http.StatusOK, status, raw)

		status, raw = post(t, "/api/workspaces.createIntegration", `{"workspace_id":"`+other.ID+`","name":"Crawl","type":"firecrawl",
			"firecrawl_settings":{"api_key":"fc-key-12345678"}}`)
		require.Equal(t, http.StatusCreated, status, raw)
		var answer struct {
			ID string `json:"integration_id"`
		}
		require.NoError(t, json.Unmarshal([]byte(raw), &answer))
		status, raw = post(t, "/api/workspaces.updateIntegration", `{"workspace_id":"`+other.ID+`","integration_id":"`+answer.ID+`",
			"name":"Crawl","firecrawl_settings":{"base_url":"https://api.firecrawl.dev"}}`)
		assert.Equal(t, http.StatusOK, status, raw)
		assert.Contains(t, get(t, other.ID), `"firecrawl.api_key"`)

		// The key was entered for the first server: another one asks for it again.
		status, raw = post(t, "/api/workspaces.updateIntegration", `{"workspace_id":"`+other.ID+`","integration_id":"`+answer.ID+`",
			"name":"Crawl","firecrawl_settings":{"base_url":"https://crawl.example.com"}}`)
		assert.Equal(t, http.StatusBadRequest, status, raw)
		assert.Contains(t, raw, "enter the Firecrawl API key again")
	})

	t.Run("a list membership is read with access to both the list and the contact", func(t *testing.T) {
		list, err := factory.CreateList(other.ID)
		require.NoError(t, err)
		contact, err := factory.CreateContact(other.ID)
		require.NoError(t, err)
		_, err = factory.CreateContactList(other.ID, testutil.WithContactListEmail(contact.Email), testutil.WithContactListListID(list.ID))
		require.NoError(t, err)

		both := domain.UserPermissions{
			domain.PermissionResourceLists:    {Read: true},
			domain.PermissionResourceContacts: {Read: true},
		}
		listsOnly := domain.UserPermissions{domain.PermissionResourceLists: {Read: true}}
		for want, permissions := range map[int]domain.UserPermissions{http.StatusOK: both, http.StatusForbidden: listsOnly} {
			key, err := factory.CreateAPIKey(other.ID, func(uw *domain.UserWorkspace) { uw.Permissions = permissions })
			require.NoError(t, err)
			reader := testutil.NewAPIClient(suite.ServerManager.GetURL())
			reader.SetToken(authService.GenerateAPIAuthToken(key))
			resp, err := reader.GetContactListByIDs(other.ID, contact.Email, list.ID)
			require.NoError(t, err)
			raw, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			assert.Equal(t, want, resp.StatusCode, string(raw))
		}
	})
}
