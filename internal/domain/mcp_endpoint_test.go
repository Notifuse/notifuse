package domain

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCanonicalAPIEndpoint(t *testing.T) {
	for raw, want := range map[string]CanonicalEndpoint{
		"https://notifuse.example.com:443/": {URL: "https://notifuse.example.com", Origin: "https://notifuse.example.com", Host: "notifuse.example.com", Scheme: "https", Hostname: "notifuse.example.com"},
		"HTTPS://Notifuse.Example.COM":      {URL: "https://notifuse.example.com", Origin: "https://notifuse.example.com", Host: "notifuse.example.com", Scheme: "https", Hostname: "notifuse.example.com"},
		"http://localhost:8080":             {URL: "http://localhost:8080", Origin: "http://localhost:8080", Host: "localhost:8080", HasPort: true, Scheme: "http", Hostname: "localhost"},
		"http://[::1]:80/":                  {URL: "http://[::1]", Origin: "http://[::1]", Host: "[::1]", Scheme: "http", Hostname: "::1"},
		" https://example.com/notifuse/ ":   {URL: "https://example.com/notifuse", Origin: "https://example.com", Host: "example.com", Scheme: "https", Hostname: "example.com", Path: "/notifuse"},
	} {
		got, err := CanonicalAPIEndpoint(raw)
		require.NoError(t, err, raw)
		assert.Equal(t, want, got, raw)
	}
	for _, raw := range []string{"", "notifuse.example.com", "ftp://example.com", "https://"} {
		_, err := CanonicalAPIEndpoint(raw)
		assert.Error(t, err, raw)
	}
}

func TestCanonicalEndpoint_MatchesHost(t *testing.T) {
	endpoint, err := CanonicalAPIEndpoint("https://notifuse.example.com")
	require.NoError(t, err)
	assert.True(t, endpoint.MatchesHost("NOTIFUSE.example.com"))
	assert.True(t, endpoint.MatchesHost("notifuse.example.com:443"), "no port in the canonical URL: the request's is not compared")
	assert.False(t, endpoint.MatchesHost("other.example.com"))

	withPort, err := CanonicalAPIEndpoint("http://localhost:8080")
	require.NoError(t, err)
	assert.True(t, withPort.MatchesHost("localhost:8080"))
	assert.False(t, withPort.MatchesHost("localhost:9090"))
	assert.False(t, withPort.MatchesHost("localhost"))
}

func TestCanonicalEndpoint_MCPURLAndOAuthAvailability(t *testing.T) {
	endpoint, err := CanonicalAPIEndpoint("https://Notifuse.example.com/")
	require.NoError(t, err)
	assert.Equal(t, "https://notifuse.example.com/mcp", endpoint.MCPURL())
	assert.Equal(t, "", endpoint.OAuthUnavailableReason())

	for raw, reason := range map[string]string{
		"http://notifuse.example.com":    "API_ENDPOINT is not https",
		"http://10.0.0.5:8080":           "API_ENDPOINT is not https",
		"https://example.com/notifuse":   "API_ENDPOINT has a path",
		"http://localhost:8080":          "",
		"http://127.0.0.1:8080":          "",
		"http://[::1]:8080":              "",
		"http://localhost:8080/notifuse": "API_ENDPOINT has a path",
	} {
		endpoint, err := CanonicalAPIEndpoint(raw)
		require.NoError(t, err, raw)
		assert.Equal(t, reason, endpoint.OAuthUnavailableReason(), raw)
	}
}

func TestCanonicalResource(t *testing.T) {
	for raw, want := range map[string]string{
		"https://notifuse.example.com/mcp":      "https://notifuse.example.com/mcp",
		"HTTPS://Notifuse.Example.com:443/mcp/": "https://notifuse.example.com/mcp",
		"https://notifuse.example.com/MCP":      "https://notifuse.example.com/MCP",
	} {
		got, err := CanonicalResource(raw)
		require.NoError(t, err, raw)
		assert.Equal(t, want, got, raw)
	}
	for _, raw := range []string{
		"https://notifuse.example.com/mcp?x=1",
		"https://notifuse.example.com/mcp?",
		"https://notifuse.example.com/mcp#x",
		"https://user@notifuse.example.com/mcp",
		"mcp",
		"urn:notifuse",
	} {
		_, err := CanonicalResource(raw)
		assert.Error(t, err, raw)
	}
}

func TestValidMCPWorkspaceID(t *testing.T) {
	for id, want := range map[string]bool{
		"abc":                   true,
		"ABC1":                  true,
		"a1b2c3d4e5f6g7h8i9j0":  true,
		"a1b2c3d4e5f6g7h8i9j0k": false,
		"":                      false,
		"a-b":                   false,
		"a/b":                   false,
		"a b":                   false,
		"%61":                   false,
		"é":                     false,
	} {
		assert.Equal(t, want, ValidMCPWorkspaceID(id), id)
	}
}

func TestMCPPathWorkspace(t *testing.T) {
	type result struct {
		id string
		ok bool
	}
	for path, want := range map[string]result{
		"/mcp":                       {"", true},
		"/mcp/abc":                   {"abc", true},
		"/mcp/ABC1":                  {"ABC1", true},
		"/mcp/a1b2c3d4e5f6g7h8i9j0":  {"a1b2c3d4e5f6g7h8i9j0", true},
		"/mcp/a1b2c3d4e5f6g7h8i9j0k": {"", false},
		"/mcp/":                      {"", false},
		"/mcp/abc/":                  {"", false},
		"/mcp/a/b":                   {"", false},
		"/mcp/a-b":                   {"", false},
		"/mcp/%61":                   {"", false},
		"/mcpx":                      {"", false},
		"/mcpabc":                    {"", false},
		"":                           {"", false},
		"/":                          {"", false},
	} {
		id, ok := MCPPathWorkspace(path)
		assert.Equal(t, want, result{id, ok}, path)
	}
}

func TestCanonicalEndpoint_WorkspaceMCPURLs(t *testing.T) {
	endpoint, err := CanonicalAPIEndpoint("https://notifuse.example.com")
	require.NoError(t, err)
	assert.Equal(t, "https://notifuse.example.com/mcp/abc", endpoint.WorkspaceMCPURL("abc"))
	assert.Equal(t, "https://notifuse.example.com/mcp", endpoint.WorkspaceMCPURL(""), "no workspace: the instance URL")
}

func TestCanonicalEndpoint_MCPResourceWorkspace(t *testing.T) {
	endpoint, err := CanonicalAPIEndpoint("https://notifuse.example.com")
	require.NoError(t, err)
	type result struct {
		id string
		ok bool
	}
	for resource, want := range map[string]result{
		"https://notifuse.example.com/mcp":                       {"", true},
		"https://notifuse.example.com/mcp/abc":                   {"abc", true},
		"https://notifuse.example.com/mcp/ABC1":                  {"ABC1", true},
		"https://notifuse.example.com/mcp/":                      {"", false},
		"https://notifuse.example.com/mcp/a/b":                   {"", false},
		"https://notifuse.example.com/mcp/a-b":                   {"", false},
		"https://notifuse.example.com/mcp/%61bc":                 {"", false},
		"https://notifuse.example.com/mcp/a1b2c3d4e5f6g7h8i9j0k": {"", false},
		"https://notifuse.example.com/mcpabc":                    {"", false},
		"https://other.example.com/mcp/abc":                      {"", false},
		"http://notifuse.example.com/mcp/abc":                    {"", false},
		"https://notifuse.example.com/notifuse/mcp/abc":          {"", false},
		"": {"", false},
	} {
		id, ok := endpoint.MCPResourceWorkspace(resource)
		assert.Equal(t, want, result{id, ok}, resource)
	}
}

func TestCanonicalEndpoint_GrantResourceValid(t *testing.T) {
	endpoint, err := CanonicalAPIEndpoint("https://notifuse.example.com")
	require.NoError(t, err)
	for _, tc := range []struct {
		resource, workspaceID string
		want                  bool
	}{
		{"https://notifuse.example.com/mcp", "abc", true},
		{"https://notifuse.example.com/mcp", "", true},
		{"https://notifuse.example.com/mcp/abc", "abc", true},
		{"https://notifuse.example.com/mcp/abc", "other", false},
		{"https://notifuse.example.com/mcp/ABC", "abc", false},
		{"https://notifuse.example.com/mcp/abc", "", false},
		{"https://other.example.com/mcp", "abc", false},
		{"https://notifuse.example.com/mcp/a-b", "a-b", false},
		{"", "abc", false},
	} {
		assert.Equal(t, tc.want, endpoint.GrantResourceValid(tc.resource, tc.workspaceID), "%s for %q", tc.resource, tc.workspaceID)
	}
}
