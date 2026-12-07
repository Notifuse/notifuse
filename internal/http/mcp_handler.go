package http

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/http/middleware"
	"github.com/Notifuse/notifuse/internal/mcp"
	"github.com/Notifuse/notifuse/internal/service"
)

// MCPAuthFailRateLimitNamespace bounds, per IP, the requests to /mcp whose
// credential fails, and with them the database lookups an attacker can cause.
const MCPAuthFailRateLimitNamespace = "mcp_auth_fail"

// MCPAuthenticator resolves an API key token: a JWT of type api_key, signed
// by this installation, whose account still exists and is an API key.
type MCPAuthenticator interface {
	AuthenticateAPIKeyToken(ctx context.Context, token string) (*domain.User, error)
}

// MCPTokenResolver resolves an OAuth access token presented on a resource,
// the canonical URL of the request, to its grant and key.
type MCPTokenResolver interface {
	Unavailable() string
	ResolveAccessToken(ctx context.Context, token, resource string) (*domain.OAuthAccess, error)
}

// MCPMembershipReader reads an API key's membership in the workspace a
// workspace MCP URL names. A key without one gets domain.ErrUserNotInWorkspace.
type MCPMembershipReader interface {
	GetUserWorkspace(ctx context.Context, userID string, workspaceID string) (*domain.UserWorkspace, error)
}

// MCPRateLimiter is the process's rate limiter, as /mcp uses it.
type MCPRateLimiter interface {
	Allow(namespace, key string) bool
}

// MCPHandlerConfig configures the /mcp handler.
type MCPHandlerConfig struct {
	// Enabled is MCP_ENABLED.
	Enabled bool
	// IsDemo turns MCP off whatever Enabled says.
	IsDemo bool
	// APIEndpoint returns API_ENDPOINT, the URL clients reach this server at.
	APIEndpoint func() string
	// AllowedOrigins is MCP_ALLOWED_ORIGINS.
	AllowedOrigins []string
	Auth           MCPAuthenticator
	// OAuth resolves OAuth access tokens; nil refuses them.
	OAuth MCPTokenResolver
	// Memberships checks that an API key sent to a workspace MCP URL belongs
	// to that workspace; nil answers such a key with a 500.
	Memberships MCPMembershipReader
	RateLimiter MCPRateLimiter
	// Server is the MCP server's Streamable HTTP handler.
	Server http.Handler
}

// MCPHandler serves /mcp and the workspace MCP URLs, /mcp/<workspace ID>,
// which a client can hold one connection each. It runs, in this order: the instance switch and
// demo mode, the host check, the path, the Origin check, CORS and its
// preflight, the per-IP bucket of failed credentials, the credential, and
// only then the MCP server. Nothing reads a credential before the Origin is
// accepted, and no JSON-RPC message is read before the credential is.
type MCPHandler struct {
	cfg MCPHandlerConfig
}

// NewMCPHandler builds the /mcp handler.
func NewMCPHandler(cfg MCPHandlerConfig) *MCPHandler {
	return &MCPHandler{cfg: cfg}
}

// RegisterRoutes mounts /mcp, and /mcp/ for the workspace MCP URLs and so
// that any other path under it answers JSON rather than the console redirect.
func (h *MCPHandler) RegisterRoutes(mux *http.ServeMux) {
	mux.Handle(middleware.MCPPath, h)
	mux.Handle(middleware.MCPPath+"/", h)
}

func (h *MCPHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !h.cfg.Enabled || h.cfg.IsDemo {
		WriteJSONError(w, "MCP is not enabled on this server", http.StatusNotFound)
		return
	}

	endpoint, err := domain.CanonicalAPIEndpoint(h.apiEndpoint())
	if err != nil {
		WriteJSONError(w, "MCP needs API_ENDPOINT to be set to this server's public URL", http.StatusNotFound)
		return
	}
	if !endpoint.MatchesHost(r.Host) {
		writeJSON(w, http.StatusNotFound, map[string]string{
			"error":         "MCP is served on " + endpoint.Host + " only",
			"expected_host": endpoint.Host,
		})
		return
	}
	mcpURL := endpoint.MCPURL()
	// The escaped path, so that a percent-encoded workspace ID is refused here
	// as it is in an OAuth resource.
	workspaceID, ok := domain.MCPPathWorkspace(r.URL.EscapedPath())
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{
			"error":             "not found: the MCP endpoint is " + mcpURL + ", or " + mcpURL + "/<workspace_id> for one workspace",
			"mcp_url":           mcpURL,
			"workspace_mcp_url": mcpURL + "/<workspace_id>",
		})
		return
	}
	resource := endpoint.WorkspaceMCPURL(workspaceID)

	if origin := r.Header.Get("Origin"); origin != "" && !h.originAllowed(endpoint, origin) {
		WriteJSONError(w, "Origin not allowed", http.StatusForbidden)
		return
	}
	if middleware.ApplyMCPCORS(w, r) {
		return
	}

	// The failed-credential bucket is charged on a refusal only, and read only
	// then: a valid key is never refused because of the bucket, so a caller who
	// forges X-Forwarded-For cannot lock someone else out. Only a token signed
	// with this installation's secret reaches the database, so the bucket runs
	// after the signature check. It is keyed on middleware.ClientIP, which
	// trusts the first X-Forwarded-For entry. A caller who sends a new value on
	// each request gets a new bucket each time, so the bucket bounds guessing
	// only behind a proxy that overwrites that header.
	clientIP := middleware.ClientIP(r)
	caller, outcome := h.authenticate(r, resource, workspaceID)
	switch outcome {
	case mcpCredentialRefused:
		w.Header().Set("WWW-Authenticate", h.challenge(endpoint, workspaceID, r))
		if !h.cfg.RateLimiter.Allow(MCPAuthFailRateLimitNamespace, clientIP) {
			WriteJSONError(w, "Too many failed authentication attempts", http.StatusTooManyRequests)
			return
		}
		WriteJSONError(w, "A valid API key or OAuth access token is required", http.StatusUnauthorized)
		return
	case mcpCredentialUnchecked:
		// Our failure, not the caller's: a 401 would make a client drop a good key.
		WriteJSONError(w, "The credential could not be checked, try again", http.StatusInternalServerError)
		return
	case mcpCredentialOtherWorkspace:
		// A valid key, on the URL of a workspace it does not belong to: a 401
		// would make the client drop it.
		WriteJSONError(w, "This API key belongs to another workspace than the one in the URL", http.StatusForbidden)
		return
	}
	caller.WorkspaceID = workspaceID

	// The key's claims, as RequireAuth sets them for an API key: never a
	// session ID or a system-call marker.
	ctx := context.WithValue(r.Context(), domain.UserIDKey, caller.APIKeyUserID)
	ctx = context.WithValue(ctx, domain.UserTypeKey, string(domain.UserTypeAPIKey))
	ctx = domain.WithMCPCaller(ctx, caller)
	ctx = mcp.WithRequestMeta(ctx, mcp.RequestMeta{
		IP:        clientIP,
		UserAgent: r.UserAgent(),
		RequestID: w.Header().Get(middleware.RequestIDHeader),
	})
	h.cfg.Server.ServeHTTP(w, r.WithContext(ctx))
}

func (h *MCPHandler) apiEndpoint() string {
	if h.cfg.APIEndpoint == nil {
		return ""
	}
	return h.cfg.APIEndpoint()
}

// originAllowed accepts the canonical origin and MCP_ALLOWED_ORIGINS, compared
// as a browser serializes an origin.
func (h *MCPHandler) originAllowed(endpoint domain.CanonicalEndpoint, origin string) bool {
	origin = strings.ToLower(origin)
	if origin == endpoint.Origin {
		return true
	}
	for _, allowed := range h.cfg.AllowedOrigins {
		if origin == strings.ToLower(strings.TrimRight(allowed, "/")) {
			return true
		}
	}
	return false
}

// challenge is the WWW-Authenticate of a refusal: Bearer, with the protected
// resource metadata of the requested URL that starts OAuth discovery when the
// authorization server is available (RFC 9728 §5.1), and invalid_token when a
// credential was sent.
func (h *MCPHandler) challenge(endpoint domain.CanonicalEndpoint, workspaceID string, r *http.Request) string {
	params := []string{}
	if h.cfg.OAuth != nil && h.cfg.OAuth.Unavailable() == "" {
		params = append(params, `resource_metadata="`+WorkspaceProtectedResourceMetadataURL(endpoint, workspaceID)+`"`, `scope="`+domain.OAuthScope+`"`)
	}
	if strings.TrimSpace(r.Header.Get("Authorization")) != "" {
		params = append(params, `error="invalid_token"`)
	}
	if len(params) == 0 {
		return "Bearer"
	}
	return "Bearer " + strings.Join(params, ", ")
}

type mcpCredentialOutcome int

const (
	mcpCredentialAccepted mcpCredentialOutcome = iota
	// mcpCredentialRefused: no bearer, an API key token that is not one of
	// this installation or whose account is gone, an OAuth access token that
	// does not resolve, a refresh token, or anything else.
	mcpCredentialRefused
	// mcpCredentialUnchecked: the server could not check it (secret or database).
	mcpCredentialUnchecked
	// mcpCredentialOtherWorkspace: a valid API key sent to the MCP URL of a
	// workspace it has no membership in.
	mcpCredentialOtherWorkspace
)

// authenticate resolves the bearer credential into the MCP caller: an OAuth
// access token (nfmcp_at_) issued for resource, through its grant to an API
// key, or an API key token, which on a workspace MCP URL must belong to that
// workspace. A refresh token, a console session, an invitation, a revoked key
// and anything else fail. Only a token signed by this installation, or one
// with the access token prefix, reaches the database.
func (h *MCPHandler) authenticate(r *http.Request, resource, workspaceID string) (*domain.MCPCaller, mcpCredentialOutcome) {
	scheme, token, found := strings.Cut(r.Header.Get("Authorization"), " ")
	token = strings.TrimSpace(token)
	if !found || !strings.EqualFold(scheme, "Bearer") || token == "" {
		return nil, mcpCredentialRefused
	}

	switch {
	case strings.HasPrefix(token, domain.OAuthAccessTokenPrefix):
		if h.cfg.OAuth == nil {
			return nil, mcpCredentialRefused
		}
		access, err := h.cfg.OAuth.ResolveAccessToken(r.Context(), token, resource)
		switch {
		case errors.Is(err, domain.ErrOAuthInvalidToken):
			return nil, mcpCredentialRefused
		case err != nil:
			return nil, mcpCredentialUnchecked
		case access == nil || access.Grant == nil || access.Key == nil || access.Key.Type != domain.UserTypeAPIKey:
			return nil, mcpCredentialRefused
		case workspaceID != "" && access.Grant.WorkspaceID != workspaceID:
			return nil, mcpCredentialRefused
		}
		return &domain.MCPCaller{
			Kind:         domain.MCPCredentialOAuth,
			APIKeyUserID: access.Key.ID,
			GrantID:      access.Grant.ID,
			ClientName:   access.Grant.ClientName,
		}, mcpCredentialAccepted
	case strings.HasPrefix(token, domain.OAuthRefreshTokenPrefix):
		// A refresh token is for the token endpoint only.
		return nil, mcpCredentialRefused
	}

	user, err := h.cfg.Auth.AuthenticateAPIKeyToken(r.Context(), token)
	switch {
	case errors.Is(err, domain.ErrNotAnAPIKey), errors.Is(err, service.ErrUserNotFound), errors.Is(err, domain.ErrAPIKeyRevoked):
		return nil, mcpCredentialRefused
	case err != nil:
		return nil, mcpCredentialUnchecked
	case user == nil || user.Type != domain.UserTypeAPIKey:
		return nil, mcpCredentialRefused
	}
	if workspaceID != "" {
		if h.cfg.Memberships == nil {
			return nil, mcpCredentialUnchecked
		}
		_, err := h.cfg.Memberships.GetUserWorkspace(r.Context(), user.ID, workspaceID)
		switch {
		case errors.Is(err, domain.ErrUserNotInWorkspace):
			return nil, mcpCredentialOtherWorkspace
		case err != nil:
			return nil, mcpCredentialUnchecked
		}
	}
	return &domain.MCPCaller{Kind: domain.MCPCredentialHeader, APIKeyUserID: user.ID}, mcpCredentialAccepted
}
