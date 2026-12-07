//go:build integration
// +build integration

package integration

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service"
	"github.com/Notifuse/notifuse/tests/testutil"
)

// workspaceIDs reads the IDs list_workspaces returns.
func workspaceIDs(t *testing.T, result mcpToolResult) []string {
	t.Helper()
	require.False(t, result.IsError, string(result.StructuredContent))
	var out struct {
		Workspaces []struct {
			ID string `json:"id"`
		} `json:"workspaces"`
	}
	require.NoError(t, json.Unmarshal(result.StructuredContent, &out))
	ids := []string{}
	for _, workspace := range out.Workspaces {
		ids = append(ids, workspace.ID)
	}
	return ids
}

// authorizeResource starts an authorization request for a resource and
// returns its ID and binding cookie.
func (c oauthHTTP) authorizeResource(resource, state string) (requestID, cookie string) {
	c.t.Helper()
	query := url.Values{
		"response_type":         {"code"},
		"client_id":             {oauthClientID},
		"redirect_uri":          {oauthRedirectURI},
		"state":                 {state},
		"code_challenge":        {domain.PKCEChallengeS256(oauthVerifier)},
		"code_challenge_method": {"S256"},
		"scope":                 {"mcp offline_access"},
	}
	if resource != "" {
		query.Set("resource", resource)
	}
	resp := c.get("/oauth/authorize?"+query.Encode(), nil)
	require.Equal(c.t, http.StatusFound, resp.status, resp.body)
	location, err := url.Parse(resp.header.Get("Location"))
	require.NoError(c.t, err)
	requestID = location.Query().Get("request")
	cookies := (&http.Response{Header: resp.header}).Cookies()
	require.Len(c.t, cookies, 1)
	return requestID, cookies[0].Name + "=" + cookies[0].Value
}

func (c oauthHTTP) exchangeFor(code, resource string) oauthResponse {
	return c.form("/oauth/token", url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"client_id":     {oauthClientID},
		"redirect_uri":  {oauthRedirectURI},
		"code_verifier": {oauthVerifier},
		"resource":      {resource},
	})
}

// connectResource runs the whole flow with a pasted key on a resource.
func (c oauthHTTP) connectResource(resource, apiKey, state string) oauthTokens {
	c.t.Helper()
	requestID, cookie := c.authorizeResource(resource, state)
	params := c.redirectParams(c.call("/api/oauth.approveWithKey",
		fmt.Sprintf(`{"request_id":%q,"api_key":%q}`, requestID, apiKey), map[string]string{"Cookie": cookie}))
	return c.tokens(c.exchangeFor(params.Get("code"), resource))
}

// Each workspace has its own MCP URL, /mcp/<workspace ID>, so that an
// assistant holding one connection per URL can connect several workspaces of
// one instance. The URL decides the workspace: OAuth connections and API keys
// reach that workspace only, and /mcp keeps working as before.
func TestMCPWorkspaceURLConnectsEachWorkspaceSeparately(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	suite, c := oauthSuite(t, mcpAppFactory)
	defer func() { suite.Cleanup() }()
	base := c.url
	factory := suite.DataFactory
	authService := suite.ServerManager.GetApp().GetAuthService().(*service.AuthService)

	owner, err := factory.CreateUser()
	require.NoError(t, err)
	workspaceA, err := factory.CreateWorkspace()
	require.NoError(t, err)
	workspaceB, err := factory.CreateWorkspace()
	require.NoError(t, err)
	require.NoError(t, factory.AddUserToWorkspace(owner.ID, workspaceA.ID, "owner"))
	require.NoError(t, factory.AddUserToWorkspace(owner.ID, workspaceB.ID, "owner"))
	ownerClient := testutil.NewAPIClient(base)
	require.NoError(t, ownerClient.Login(owner.Email, "password"))
	ownerSession := map[string]string{"Authorization": "Bearer " + ownerClient.GetToken()}

	keyA, err := factory.CreateAPIKey(workspaceA.ID)
	require.NoError(t, err)
	keyB, err := factory.CreateAPIKey(workspaceB.ID)
	require.NoError(t, err)
	tokenA := authService.GenerateAPIAuthToken(keyA)
	tokenB := authService.GenerateAPIAuthToken(keyB)
	urlA := base + "/mcp/" + workspaceA.ID
	urlB := base + "/mcp/" + workspaceB.ID
	pathA := "/mcp/" + workspaceA.ID
	pathB := "/mcp/" + workspaceB.ID

	// A connection made on /mcp before, still working afterwards.
	legacy := c.connectWithKey(tokenA, "legacy")

	t.Run("the discovery of a workspace URL names it as the resource", func(t *testing.T) {
		resp := c.get("/.well-known/oauth-protected-resource"+pathA, map[string]string{"Origin": "https://claude.ai"})
		require.Equal(t, http.StatusOK, resp.status, resp.body)
		assert.JSONEq(t, fmt.Sprintf(`{"resource":%q,"authorization_servers":[%q],"scopes_supported":["mcp"],"bearer_methods_supported":["header"]}`, urlA, base), resp.body)

		for _, path := range []string{pathA, "/mcp/nonexistent1"} {
			req, err := http.NewRequest(http.MethodPost, base+path, strings.NewReader(`{}`))
			require.NoError(t, err)
			httpResp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			_ = httpResp.Body.Close()
			assert.Equal(t, http.StatusUnauthorized, httpResp.StatusCode, path)
			assert.Equal(t, fmt.Sprintf(`Bearer resource_metadata="%s/.well-known/oauth-protected-resource%s", scope="mcp"`, base, path), httpResp.Header.Get("WWW-Authenticate"), path)
		}
	})

	t.Run("two connections at once, one per workspace", func(t *testing.T) {
		tokensA := c.connectResource(urlA, tokenA, "a")
		tokensB := c.connectResource(urlB, tokenB, "b")

		onA := &mcpClient{t: t, url: base, token: tokensA.AccessToken, path: pathA}
		onB := &mcpClient{t: t, url: base, token: tokensB.AccessToken, path: pathB}
		assert.Equal(t, []string{workspaceA.ID}, workspaceIDs(t, onA.call("list_workspaces", `{}`)))
		assert.Equal(t, []string{workspaceB.ID}, workspaceIDs(t, onB.call("list_workspaces", `{}`)))

		// A token works on its own URL only.
		for _, path := range []string{pathB, "/mcp"} {
			wrong := &mcpClient{t: t, url: base, token: tokensA.AccessToken, path: path}
			assert.Equal(t, http.StatusUnauthorized, wrong.post("server/discover", "", "").status, path)
		}
		wrong := &mcpClient{t: t, url: base, token: legacy.AccessToken, path: pathA}
		assert.Equal(t, http.StatusUnauthorized, wrong.post("server/discover", "", "").status, "a /mcp token on a workspace URL")

		// Refresh keeps the binding.
		refreshed := c.tokens(c.form("/oauth/token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {tokensA.RefreshToken}, "client_id": {oauthClientID}, "resource": {urlA}}))
		onA = &mcpClient{t: t, url: base, token: refreshed.AccessToken, path: pathA}
		assert.Equal(t, []string{workspaceA.ID}, workspaceIDs(t, onA.call("list_workspaces", `{}`)))

		// The /mcp connection made before is untouched.
		old := &mcpClient{t: t, url: base, token: legacy.AccessToken}
		assert.Equal(t, []string{workspaceA.ID}, workspaceIDs(t, old.call("list_workspaces", `{}`)))
	})

	t.Run("a key of another workspace is refused on the page, and the request stays usable", func(t *testing.T) {
		requestID, cookie := c.authorizeResource(urlA, "wrong-key")
		view := c.get("/api/oauth.getAuthorizationRequest?request_id="+url.QueryEscape(requestID), ownerSession).json(t)
		assert.Equal(t, workspaceA.ID, view["workspace_id"])
		owned := view["owned_workspaces"].([]interface{})
		require.Len(t, owned, 1, "the owner of both workspaces is offered the URL's only")
		assert.Equal(t, workspaceA.ID, owned[0].(map[string]interface{})["id"])

		resp := c.call("/api/oauth.approveWithKey", fmt.Sprintf(`{"request_id":%q,"api_key":%q}`, requestID, tokenB), map[string]string{"Cookie": cookie})
		assert.Equal(t, http.StatusBadRequest, resp.status)
		assert.Equal(t, "oauth_wrong_workspace", resp.json(t)["error"])

		resp = c.call("/api/oauth.createKeyAndApprove", fmt.Sprintf(`{"request_id":%q,"workspace_id":%q,"name":"wrong-shortcut"}`, requestID, workspaceB.ID), map[string]string{"Cookie": cookie, "Authorization": ownerSession["Authorization"]})
		assert.Equal(t, http.StatusBadRequest, resp.status)
		assert.Equal(t, "oauth_wrong_workspace", resp.json(t)["error"])

		params := c.redirectParams(c.call("/api/oauth.approveWithKey", fmt.Sprintf(`{"request_id":%q,"api_key":%q}`, requestID, tokenA), map[string]string{"Cookie": cookie}))
		c.tokens(c.exchangeFor(params.Get("code"), urlA))
	})

	t.Run("the owner shortcut creates the key in the URL's workspace", func(t *testing.T) {
		requestID, cookie := c.authorizeResource(urlB, "shortcut")
		params := c.redirectParams(c.call("/api/oauth.createKeyAndApprove", fmt.Sprintf(`{"request_id":%q,"workspace_id":%q,"name":"shortcut-b"}`, requestID, workspaceB.ID), map[string]string{"Cookie": cookie, "Authorization": ownerSession["Authorization"]}))
		tokens := c.tokens(c.exchangeFor(params.Get("code"), urlB))
		onB := &mcpClient{t: t, url: base, token: tokens.AccessToken, path: pathB}
		assert.Equal(t, []string{workspaceB.ID}, workspaceIDs(t, onB.call("list_workspaces", `{}`)))
	})

	t.Run("a client that sends no resource is bound to /mcp", func(t *testing.T) {
		tokens := c.connectResource("", tokenA, "no-resource")
		onA := &mcpClient{t: t, url: base, token: tokens.AccessToken, path: pathA}
		assert.Equal(t, http.StatusUnauthorized, onA.post("server/discover", "", "").status)
	})

	t.Run("API keys in the header reach the URL's workspace only", func(t *testing.T) {
		onA := &mcpClient{t: t, url: base, token: tokenA, path: pathA}
		assert.Equal(t, []string{workspaceA.ID}, workspaceIDs(t, onA.call("list_workspaces", `{}`)))
		for _, path := range []string{pathB, "/mcp/nonexistent1", "/mcp/" + strings.ToUpper(workspaceA.ID)} {
			wrong := &mcpClient{t: t, url: base, token: tokenA, path: path}
			resp := wrong.post("server/discover", "", "")
			assert.Equal(t, http.StatusForbidden, resp.status, path)
			assert.Contains(t, resp.body, "This API key belongs to another workspace than the one in the URL", path)
		}
		onInstance := &mcpClient{t: t, url: base, token: tokenA}
		assert.Equal(t, []string{workspaceA.ID}, workspaceIDs(t, onInstance.call("list_workspaces", `{}`)))
	})

	t.Run("a key that is a member of two workspaces sees the URL's one only", func(t *testing.T) {
		both, err := factory.CreateAPIKey(workspaceA.ID)
		require.NoError(t, err)
		require.NoError(t, factory.AddUserToWorkspaceWithPermissions(both.ID, workspaceB.ID, "member", domain.NewFullPermissions()))
		tokenBoth := authService.GenerateAPIAuthToken(both)

		onInstance := &mcpClient{t: t, url: base, token: tokenBoth}
		assert.ElementsMatch(t, []string{workspaceA.ID, workspaceB.ID}, workspaceIDs(t, onInstance.call("list_workspaces", `{}`)), "on /mcp the key sees both")

		// On B's URL too: whichever membership the database lists first, one of
		// the two connections (B here, A below) is on the other workspace.
		onB := &mcpClient{t: t, url: base, token: c.connectResource(urlB, tokenBoth, "both-b").AccessToken, path: pathB}
		assert.Equal(t, []string{workspaceB.ID}, workspaceIDs(t, onB.call("list_workspaces", `{}`)), "the grant is B's, not the key's first workspace")
		var grantWorkspace string
		require.NoError(t, suite.DBManager.GetDB().QueryRow(
			`SELECT workspace_id FROM oauth_grants WHERE api_key_user_id = $1 AND resource = $2`, both.ID, urlB).Scan(&grantWorkspace))
		assert.Equal(t, workspaceB.ID, grantWorkspace)

		for _, credential := range map[string]string{
			"an API key":     tokenBoth,
			"an OAuth token": c.connectResource(urlA, tokenBoth, "both").AccessToken,
		} {
			onA := &mcpClient{t: t, url: base, token: credential, path: pathA}
			assert.Equal(t, []string{workspaceA.ID}, workspaceIDs(t, onA.call("list_workspaces", `{}`)))
			result := onA.call("count_contacts", fmt.Sprintf(`{"workspace_id":%q}`, workspaceB.ID))
			assert.Equal(t, "not_found", result.errorCode(t), "the other workspace is out of reach")
			result = onA.call("count_contacts", fmt.Sprintf(`{"workspace_id":%q}`, workspaceA.ID))
			assert.False(t, result.IsError, string(result.StructuredContent))
		}
	})
}
