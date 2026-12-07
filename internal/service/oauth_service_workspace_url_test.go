package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

// A workspace MCP URL, /mcp/<workspace ID>, names the workspace a connection
// is for: the authorization page accepts a key of that workspace only, and
// the grant and its tokens work on that URL only.

const oauthTestWS1Resource = "https://notifuse.example.com/mcp/ws1"

// authorizeFor starts a request whose resource is the given one.
func (e *oauthTestEnv) authorizeFor(resource string) *domain.OAuthAuthorizationStarted {
	e.t.Helper()
	p := e.params()
	p.Resource = resource
	started, err := e.svc.CreateAuthorizationRequest(context.Background(), p)
	require.NoError(e.t, err)
	return started
}

func (e *oauthTestEnv) approveWith(started *domain.OAuthAuthorizationStarted, key string) (*domain.OAuthRedirect, error) {
	return e.svc.ApproveWithKey(context.Background(), domain.OAuthApproveWithKeyRequest{RequestID: started.RequestID, APIKey: key, BrowserBinding: started.BrowserBinding}, oauthTestMeta)
}

// connectTo runs the whole flow on a resource with the test key.
func (e *oauthTestEnv) connectTo(resource string) *domain.OAuthTokenResponse {
	e.t.Helper()
	redirect, err := e.approveWith(e.authorizeFor(resource), oauthTestKeyToken)
	require.NoError(e.t, err)
	tokens, err := e.svc.ExchangeCode(context.Background(), e.exchangeRequest(redirectParams(e.t, redirect).Get("code")), oauthTestMeta)
	require.NoError(e.t, err)
	return tokens
}

// addKey adds an API key account with memberships in the given workspaces.
func (e *oauthTestEnv) addKey(id, token string, workspaceIDs ...string) {
	e.auth.accounts[id] = &domain.User{ID: id, Email: id + "@notifuse.example.com", Type: domain.UserTypeAPIKey}
	e.auth.apiKeys[token] = id
	e.auth.memberships[id] = map[string]*domain.UserWorkspace{}
	for _, workspaceID := range workspaceIDs {
		e.auth.memberships[id][workspaceID] = &domain.UserWorkspace{UserID: id, WorkspaceID: workspaceID, Role: "member"}
	}
}

func TestOAuthService_WorkspaceURL_AuthorizationRequest(t *testing.T) {
	t.Run("a workspace URL is accepted and stored canonically", func(t *testing.T) {
		for sent, stored := range map[string]string{
			oauthTestWS1Resource:                       oauthTestWS1Resource,
			"HTTPS://Notifuse.Example.com:443/mcp/ws1": oauthTestWS1Resource,
			"https://notifuse.example.com/mcp/WS1":     "https://notifuse.example.com/mcp/WS1",
			"https://notifuse.example.com/mcp":         oauthTestResource,
			"https://notifuse.example.com/mcp/":        oauthTestResource,
			"":                                         oauthTestResource,
		} {
			e := newOAuthTestEnv(t)
			started := e.authorizeFor(sent)
			assert.Equal(t, stored, e.repo.request(started.RequestID).Resource, sent)
		}
	})

	t.Run("anything else is refused without looking up a workspace", func(t *testing.T) {
		for _, sent := range []string{
			"https://notifuse.example.com/mcp/ws-1",
			"https://notifuse.example.com/mcp/ws1/tools",
			"https://notifuse.example.com/mcp/%77s1",
			"https://notifuse.example.com/mcp/a1b2c3d4e5f6g7h8i9j0k",
			"https://notifuse.example.com/mcpws1",
			"https://other.example.com/mcp/ws1",
			"https://notifuse.example.com/mcp/ws1?x=1",
		} {
			e := newOAuthTestEnv(t)
			p := e.params()
			p.Resource = sent
			_, err := e.svc.CreateAuthorizationRequest(context.Background(), p)
			requireAuthorizeReason(t, err, domain.OAuthAuthorizeInvalidResource)
			assert.Contains(t, err.Error(), oauthTestResource+"/<workspace_id>", sent)
			assert.Empty(t, e.repo.requests, sent)
			assert.Zero(t, e.ws.lookups.Load(), sent)
		}
	})

	t.Run("a workspace that does not exist is not disclosed", func(t *testing.T) {
		e := newOAuthTestEnv(t)
		started := e.authorizeFor("https://notifuse.example.com/mcp/nope")
		assert.Equal(t, "https://notifuse.example.com/mcp/nope", e.repo.request(started.RequestID).Resource)
		assert.Zero(t, e.ws.lookups.Load(), "no workspace is looked up")
	})
}

func TestOAuthService_WorkspaceURL_AuthorizationPage(t *testing.T) {
	e := newOAuthTestEnv(t)
	started := e.authorizeFor(oauthTestWS1Resource)

	view, err := e.svc.GetAuthorizationRequest(context.Background(), started.RequestID)
	require.NoError(t, err)
	assert.Equal(t, "ws1", view.WorkspaceID)
	assert.Empty(t, view.OwnedWorkspaces)

	// The owner of ws1 and ws-off is offered ws1 only.
	view, err = e.svc.GetAuthorizationRequest(oauthSessionCtx(oauthTestOwnerID), started.RequestID)
	require.NoError(t, err)
	assert.Equal(t, []domain.OAuthOwnedWorkspace{{ID: "ws1", Name: "Acme"}}, view.OwnedWorkspaces)

	view, err = e.svc.GetAuthorizationRequest(oauthSessionCtx(oauthTestRootID), started.RequestID)
	require.NoError(t, err)
	assert.Equal(t, []domain.OAuthOwnedWorkspace{{ID: "ws1", Name: "Acme"}}, view.OwnedWorkspaces, "root too")

	// The owner of ws2 only gets no shortcut, and no name of ws1.
	view, err = e.svc.GetAuthorizationRequest(oauthSessionCtx(oauthTestStrangerID), started.RequestID)
	require.NoError(t, err)
	assert.Empty(t, view.OwnedWorkspaces)

	// /mcp names no workspace.
	view, err = e.svc.GetAuthorizationRequest(oauthSessionCtx(oauthTestOwnerID), e.authorize().RequestID)
	require.NoError(t, err)
	assert.Empty(t, view.WorkspaceID)
	assert.Len(t, view.OwnedWorkspaces, 2)
}

func TestOAuthService_WorkspaceURL_ApproveWithKey(t *testing.T) {
	t.Run("a key of the URL's workspace makes a grant bound to the URL", func(t *testing.T) {
		e := newOAuthTestEnv(t)
		redirect, err := e.approveWith(e.authorizeFor(oauthTestWS1Resource), oauthTestKeyToken)
		require.NoError(t, err)
		grant := e.repo.onlyGrant()
		assert.Equal(t, "ws1", grant.WorkspaceID)
		assert.Equal(t, oauthTestWS1Resource, grant.Resource)
		code := e.repo.codes[domain.HashOAuthSecret(redirectParams(t, redirect).Get("code"))]
		assert.Equal(t, oauthTestWS1Resource, code.Resource)
	})

	t.Run("a key of another workspace is refused and the request stays usable", func(t *testing.T) {
		e := newOAuthTestEnv(t)
		e.addKey("key-ws2", "key-ws2-token", "ws2")
		e.addKey("key-off", "key-off-token", "ws-off")
		for _, resource := range []string{"https://notifuse.example.com/mcp/ws2", "https://notifuse.example.com/mcp/nope", "https://notifuse.example.com/mcp/WS1"} {
			started := e.authorizeFor(resource)
			_, err := e.approveWith(started, oauthTestKeyToken)
			assert.ErrorIs(t, err, domain.ErrOAuthWrongWorkspace, resource)
			assert.Nil(t, e.repo.request(started.RequestID).ConsumedAt, resource)
		}
		started := e.authorizeFor(oauthTestWS1Resource)
		_, err := e.approveWith(started, "key-off-token")
		assert.ErrorIs(t, err, domain.ErrOAuthWrongWorkspace, "checked before the other workspace's switch")
		_, err = e.approveWith(started, "key-ws2-token")
		assert.ErrorIs(t, err, domain.ErrOAuthWrongWorkspace)
		_, err = e.approveWith(started, oauthTestKeyToken)
		require.NoError(t, err, "the right key on the same request")
		grants, _ := e.repo.counts()
		assert.Equal(t, 1, grants)
		assert.Len(t, e.recorder.all(), 1)
	})

	t.Run("the URL's workspace with MCP off is answered as such", func(t *testing.T) {
		e := newOAuthTestEnv(t)
		e.ws.workspaces["wsoff"] = &domain.Workspace{ID: "wsoff", Name: "Off", Settings: domain.WorkspaceSettings{MCP: &domain.MCPSettings{Disabled: true}}}
		e.addKey("key-off", "key-off-token", "wsoff")
		_, err := e.approveWith(e.authorizeFor("https://notifuse.example.com/mcp/wsoff"), "key-off-token")
		assert.ErrorIs(t, err, domain.ErrOAuthWorkspaceMCPDisabled)
	})

	t.Run("a key with several memberships is bound to the URL's workspace", func(t *testing.T) {
		// The fake lists memberships in ID order: ws1 comes first, so the
		// connection on ws2's URL shows the pinned membership is taken.
		e := newOAuthTestEnv(t)
		e.addKey("key-both", "key-both-token", "ws2", "ws1")
		for _, ws := range []string{"ws1", "ws2"} {
			_, err := e.approveWith(e.authorizeFor("https://notifuse.example.com/mcp/"+ws), "key-both-token")
			require.NoError(t, err, ws)
		}
		byWorkspace := map[string]domain.OAuthGrant{}
		for _, grant := range e.repo.grants {
			byWorkspace[grant.WorkspaceID] = grant
		}
		require.Len(t, byWorkspace, 2)
		assert.Equal(t, "https://notifuse.example.com/mcp/ws1", byWorkspace["ws1"].Resource)
		assert.Equal(t, "https://notifuse.example.com/mcp/ws2", byWorkspace["ws2"].Resource)
		rows := e.recorder.all()
		require.Len(t, rows, 2)
		assert.ElementsMatch(t, []string{"ws1", "ws2"}, []string{rows[0].WorkspaceID, rows[1].WorkspaceID}, "the audit row names the URL's workspace")
	})
}

func TestOAuthService_WorkspaceURL_OwnerShortcut(t *testing.T) {
	e := newOAuthTestEnv(t)
	started := e.authorizeFor(oauthTestWS1Resource)

	_, err := e.createKey(oauthSessionCtx(oauthTestOwnerID), started, "ws-off", nil)
	assert.ErrorIs(t, err, domain.ErrOAuthWrongWorkspace)
	_, err = e.createKey(oauthSessionCtx(oauthTestRootID), started, "ws2", nil)
	assert.ErrorIs(t, err, domain.ErrOAuthWrongWorkspace)
	grants, keys := e.repo.counts()
	assert.Zero(t, grants)
	assert.Zero(t, keys, "no key created")
	assert.Nil(t, e.repo.request(started.RequestID).ConsumedAt)

	_, err = e.createKey(oauthSessionCtx(oauthTestOwnerID), started, "ws1", nil)
	require.NoError(t, err)
	grant := e.repo.onlyGrant()
	assert.Equal(t, "ws1", grant.WorkspaceID)
	assert.Equal(t, oauthTestWS1Resource, grant.Resource)
}

func TestOAuthService_WorkspaceURL_ExchangeCode(t *testing.T) {
	codeFor := func(e *oauthTestEnv) domain.OAuthCodeExchange {
		redirect, err := e.approveWith(e.authorizeFor(oauthTestWS1Resource), oauthTestKeyToken)
		require.NoError(t, err)
		return e.exchangeRequest(redirectParams(t, redirect).Get("code"))
	}

	for name, resource := range map[string]string{"omitted": "", "the URL": oauthTestWS1Resource, "the URL, not canonical": "HTTPS://notifuse.example.com/mcp/ws1"} {
		t.Run("the resource "+name+" is accepted", func(t *testing.T) {
			e := newOAuthTestEnv(t)
			request := codeFor(e)
			request.Resource = resource
			_, err := e.svc.ExchangeCode(context.Background(), request, oauthTestMeta)
			require.NoError(t, err)
		})
	}

	for name, resource := range map[string]string{"/mcp": oauthTestResource, "another workspace's URL": "https://notifuse.example.com/mcp/ws2"} {
		t.Run(name+" is not the code's resource", func(t *testing.T) {
			e := newOAuthTestEnv(t)
			request := codeFor(e)
			request.Resource = resource
			_, err := e.svc.ExchangeCode(context.Background(), request, oauthTestMeta)
			requireInvalidGrant(t, err)
			assert.Empty(t, e.repo.tokens)
		})
	}

	t.Run("a grant of another workspace than its URL issues nothing, and the code is burnt", func(t *testing.T) {
		e := newOAuthTestEnv(t)
		request := codeFor(e)
		grant := e.repo.onlyGrant()
		grant.WorkspaceID = "ws2"
		e.repo.grants[grant.ID] = grant
		_, err := e.svc.ExchangeCode(context.Background(), request, oauthTestMeta)
		requireInvalidGrant(t, err)
		assert.Empty(t, e.repo.tokens)
		assert.NotNil(t, e.repo.codes[domain.HashOAuthSecret(request.Code)].UsedAt)
	})

	t.Run("a code whose resource differs from its grant's issues nothing", func(t *testing.T) {
		e := newOAuthTestEnv(t)
		request := codeFor(e)
		grant := e.repo.onlyGrant()
		grant.Resource = oauthTestResource
		e.repo.grants[grant.ID] = grant
		_, err := e.svc.ExchangeCode(context.Background(), request, oauthTestMeta)
		requireInvalidGrant(t, err)
		assert.Empty(t, e.repo.tokens)
	})
}

func TestOAuthService_WorkspaceURL_Refresh(t *testing.T) {
	refresh := func(e *oauthTestEnv, token, resource string) error {
		_, err := e.svc.Refresh(context.Background(), domain.OAuthRefresh{RefreshToken: token, ClientID: oauthTestClientID, Resource: resource}, oauthTestMeta)
		return err
	}

	e := newOAuthTestEnv(t)
	tokens := e.connectTo(oauthTestWS1Resource)
	requireInvalidGrant(t, refresh(e, tokens.RefreshToken, oauthTestResource))
	requireInvalidGrant(t, refresh(e, tokens.RefreshToken, "https://notifuse.example.com/mcp/ws2"))
	assert.False(t, e.repo.onlyGrant().Revoked(), "a wrong resource is no reuse")
	require.NoError(t, refresh(e, tokens.RefreshToken, oauthTestWS1Resource))

	t.Run("a grant of another workspace than its URL is refused", func(t *testing.T) {
		e := newOAuthTestEnv(t)
		tokens := e.connectTo(oauthTestWS1Resource)
		grant := e.repo.onlyGrant()
		grant.WorkspaceID = "ws2"
		e.repo.grants[grant.ID] = grant
		requireInvalidGrant(t, refresh(e, tokens.RefreshToken, ""))
	})
}

func TestOAuthService_WorkspaceURL_ResolveAccessToken(t *testing.T) {
	e := newOAuthTestEnv(t)
	pinned := e.connectTo(oauthTestWS1Resource)
	legacy := e.connect()
	var pinnedGrant domain.OAuthGrant
	for _, grant := range e.repo.grants {
		if grant.Resource == oauthTestWS1Resource {
			pinnedGrant = grant
		}
	}
	require.NotEmpty(t, pinnedGrant.ID)

	for _, tc := range []struct {
		name, token, resource string
		ok                    bool
	}{
		{"a workspace token on its URL", pinned.AccessToken, oauthTestWS1Resource, true},
		{"a workspace token on /mcp", pinned.AccessToken, oauthTestResource, false},
		{"a workspace token on another workspace's URL", pinned.AccessToken, "https://notifuse.example.com/mcp/ws2", false},
		{"a workspace token on its URL in another case", pinned.AccessToken, "https://notifuse.example.com/mcp/WS1", false},
		{"a /mcp token on /mcp", legacy.AccessToken, oauthTestResource, true},
		{"a /mcp token on a workspace URL", legacy.AccessToken, oauthTestWS1Resource, false},
		{"no resource", pinned.AccessToken, "", false},
	} {
		_, err := e.svc.ResolveAccessToken(context.Background(), tc.token, tc.resource)
		if tc.ok {
			assert.NoError(t, err, tc.name)
		} else {
			assert.ErrorIs(t, err, domain.ErrOAuthInvalidToken, tc.name)
		}
	}

	t.Run("a refused call does not count as a use of the connection", func(t *testing.T) {
		e := newOAuthTestEnv(t)
		tokens := e.connectTo(oauthTestWS1Resource)
		before := e.repo.onlyGrant().LastUsedAt
		e.advance(domain.OAuthLastUsedInterval * 2)
		_, err := e.svc.ResolveAccessToken(context.Background(), tokens.AccessToken, oauthTestResource)
		require.ErrorIs(t, err, domain.ErrOAuthInvalidToken)
		assert.Equal(t, before, e.repo.onlyGrant().LastUsedAt)
	})

	t.Run("a grant of another workspace than its URL is refused", func(t *testing.T) {
		e := newOAuthTestEnv(t)
		tokens := e.connectTo(oauthTestWS1Resource)
		grant := e.repo.onlyGrant()
		grant.WorkspaceID = "ws2"
		e.repo.grants[grant.ID] = grant
		_, err := e.svc.ResolveAccessToken(context.Background(), tokens.AccessToken, oauthTestWS1Resource)
		assert.ErrorIs(t, err, domain.ErrOAuthInvalidToken)
	})
}
