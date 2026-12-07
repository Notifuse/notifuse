package http

import (
	"errors"
	"net/http"
	"testing"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

// /mcp/<workspace ID> serves the same MCP server as /mcp, for the workspace
// it names: an OAuth token must have been issued for that URL, an API key
// must belong to that workspace, and the caller reaches that workspace only.

const (
	mcpTestWS1Resource = "https://notifuse.example.com/mcp/ws1"
	mcpTestWS1PRM      = `resource_metadata="https://notifuse.example.com/.well-known/oauth-protected-resource/mcp/ws1", scope="mcp"`
	mcpTestAccessToken = "nfmcp_at_abcdefghijklmnopqrstuvwxyz0123456789ABCDEFG"
)

func TestMCPHandler_WorkspaceURL_AnonymousCallersLearnNothing(t *testing.T) {
	// The memberships mock expects no call: whether the workspace exists is
	// never read for a request without a credential.
	f := newMCPHandlerFixture(t, nil)
	for _, path := range []string{"/mcp/ws1", "/mcp/nonexistent1"} {
		w := f.serve(mcpRequest{path: path})
		assert.Equal(t, http.StatusUnauthorized, w.Code, path)
		assert.Equal(t, "A valid API key or OAuth access token is required", decodeJSONBody(t, w)["error"], path)
	}
	w := f.serve(mcpRequest{path: "/mcp/ws1"})
	assert.Equal(t, "Bearer "+mcpTestWS1PRM, w.Header().Get("WWW-Authenticate"), "the challenge names the URL's own metadata")
	w = f.serve(mcpRequest{path: "/mcp/ws1", authorization: "Bearer nfmcp_rt_abcdefghijklmnopqrstuvwxyz0123456789ABCDEFG"})
	assert.Equal(t, "Bearer "+mcpTestWS1PRM+`, error="invalid_token"`, w.Header().Get("WWW-Authenticate"))
	assert.Equal(t, 0, f.reached)
}

func TestMCPHandler_WorkspaceURL_OAuthTokenIssuedForTheURL(t *testing.T) {
	f := newMCPHandlerFixture(t, nil)
	f.oauth.EXPECT().ResolveAccessToken(gomock.Any(), mcpTestAccessToken, mcpTestWS1Resource).Return(&domain.OAuthAccess{
		Grant: &domain.OAuthGrant{ID: "grant-1", APIKeyUserID: "key-1", WorkspaceID: "ws1", ClientName: "Claude", Resource: mcpTestWS1Resource},
		Key:   &domain.User{ID: "key-1", Type: domain.UserTypeAPIKey},
	}, nil)

	w := f.serve(mcpRequest{path: "/mcp/ws1", authorization: "Bearer " + mcpTestAccessToken})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, 1, f.reached)
	assert.Equal(t, &domain.MCPCaller{Kind: domain.MCPCredentialOAuth, APIKeyUserID: "key-1", GrantID: "grant-1", ClientName: "Claude", WorkspaceID: "ws1"}, domain.MCPCallerFromContext(f.reachedCx))
	assert.Equal(t, "key-1", f.reachedCx.Value(domain.UserIDKey))
}

func TestMCPHandler_WorkspaceURL_OAuthTokenOfAnotherURLIsRefused(t *testing.T) {
	// The service checks the audience; the handler passes the request's own URL
	// and answers its refusal as any invalid token.
	f := newMCPHandlerFixture(t, nil)
	f.oauth.EXPECT().ResolveAccessToken(gomock.Any(), mcpTestAccessToken, "https://notifuse.example.com/mcp/ws2").Return(nil, domain.ErrOAuthInvalidToken)
	w := f.serve(mcpRequest{path: "/mcp/ws2", authorization: "Bearer " + mcpTestAccessToken})
	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Contains(t, w.Header().Get("WWW-Authenticate"), `error="invalid_token"`)
	assert.Equal(t, 0, f.reached)
}

func TestMCPHandler_WorkspaceURL_GrantOfAnotherWorkspaceIsRefused(t *testing.T) {
	// The service never returns such a grant; the handler still refuses it.
	f := newMCPHandlerFixture(t, nil)
	f.oauth.EXPECT().ResolveAccessToken(gomock.Any(), mcpTestAccessToken, mcpTestWS1Resource).Return(&domain.OAuthAccess{
		Grant: &domain.OAuthGrant{ID: "grant-1", APIKeyUserID: "key-1", WorkspaceID: "ws2", Resource: mcpTestWS1Resource},
		Key:   &domain.User{ID: "key-1", Type: domain.UserTypeAPIKey},
	}, nil)
	w := f.serve(mcpRequest{path: "/mcp/ws1", authorization: "Bearer " + mcpTestAccessToken})
	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Equal(t, 0, f.reached)
}

func TestMCPHandler_WorkspaceURL_APIKeyOfTheWorkspace(t *testing.T) {
	f := newMCPHandlerFixture(t, nil)
	f.expectKey("key-1")
	f.memberships.EXPECT().GetUserWorkspace(gomock.Any(), "key-1", "ws1").Return(&domain.UserWorkspace{UserID: "key-1", WorkspaceID: "ws1", Role: "member"}, nil)

	w := f.serve(mcpRequest{path: "/mcp/ws1", authorization: "Bearer " + apiKeyToken(t, "key-1")})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, &domain.MCPCaller{Kind: domain.MCPCredentialHeader, APIKeyUserID: "key-1", WorkspaceID: "ws1"}, domain.MCPCallerFromContext(f.reachedCx))
}

func TestMCPHandler_WorkspaceURL_APIKeyOfAnotherWorkspaceIsForbidden(t *testing.T) {
	// A nonexistent workspace answers the same: only a holder of a valid key
	// gets this far.
	for _, path := range []string{"/mcp/ws2", "/mcp/nonexistent1", "/mcp/tools"} {
		f := newMCPHandlerFixture(t, nil)
		f.expectKey("key-1")
		f.memberships.EXPECT().GetUserWorkspace(gomock.Any(), "key-1", path[len("/mcp/"):]).Return(nil, domain.ErrUserNotInWorkspace)
		w := f.serve(mcpRequest{path: path, authorization: "Bearer " + apiKeyToken(t, "key-1")})
		assert.Equal(t, http.StatusForbidden, w.Code, path)
		assert.Equal(t, "This API key belongs to another workspace than the one in the URL", decodeJSONBody(t, w)["error"], path)
		assert.Empty(t, w.Header().Get("WWW-Authenticate"), "a 401 would make the client drop a valid key")
		assert.Equal(t, 0, f.reached, path)
	}
}

func TestMCPHandler_WorkspaceURL_MembershipThatCannotBeReadIsA500(t *testing.T) {
	f := newMCPHandlerFixture(t, nil)
	f.expectKey("key-1")
	f.memberships.EXPECT().GetUserWorkspace(gomock.Any(), "key-1", "ws1").Return(nil, errors.New("connection reset"))
	w := f.serve(mcpRequest{path: "/mcp/ws1", authorization: "Bearer " + apiKeyToken(t, "key-1")})
	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Equal(t, 0, f.reached)

	t.Run("and so is a handler built without a membership reader", func(t *testing.T) {
		f := newMCPHandlerFixture(t, func(cfg *MCPHandlerConfig) { cfg.Memberships = nil })
		f.expectKey("key-1")
		w := f.serve(mcpRequest{path: "/mcp/ws1", authorization: "Bearer " + apiKeyToken(t, "key-1")})
		assert.Equal(t, http.StatusInternalServerError, w.Code)
		assert.Equal(t, 0, f.reached)
	})
}

func TestMCPHandler_WorkspaceURL_CaseIsKept(t *testing.T) {
	f := newMCPHandlerFixture(t, nil)
	f.oauth.EXPECT().ResolveAccessToken(gomock.Any(), mcpTestAccessToken, "https://notifuse.example.com/mcp/WS1").Return(nil, domain.ErrOAuthInvalidToken)
	w := f.serve(mcpRequest{path: "/mcp/WS1", authorization: "Bearer " + mcpTestAccessToken})
	assert.Equal(t, http.StatusUnauthorized, w.Code)
}

func TestMCPHandler_InstanceURLIsUnchanged(t *testing.T) {
	// /mcp pins no workspace and reads no membership.
	f := newMCPHandlerFixture(t, nil)
	f.expectKey("key-1")
	w := f.serve(mcpRequest{authorization: "Bearer " + apiKeyToken(t, "key-1")})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Empty(t, domain.MCPCallerFromContext(f.reachedCx).WorkspaceID)
}
