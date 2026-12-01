package http

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	"github.com/Notifuse/notifuse/pkg/cache"
	"github.com/Notifuse/notifuse/pkg/logger"
	pkgmocks "github.com/Notifuse/notifuse/pkg/mocks"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewRootHandler(t *testing.T) {
	// Create a test logger
	testLogger := logger.NewLogger()

	// Create handler with both console and notification center
	isInstalled := false
	handler := NewRootHandler(
		"console_test",
		"notification_center_test",
		testLogger,
		"https://api.example.com",
		"1.0",
		"root@example.com",
		&isInstalled,
		false,
		"",
		0,
		"off",
		nil,          // workspaceRepo
		nil,          // blogService
		nil,          // cache
		nil,          // oidcEnabled
		"",           // oidcButtonLabel
		false,        // webhookAllowPrivateHosts
		false, false, // mcpEnabled, isDemo
	)

	// Assert fields are set correctly
	assert.Equal(t, "console_test", handler.consoleDir)
	assert.Equal(t, "notification_center_test", handler.notificationCenterDir)
}

func TestServeConfigJS_OIDC(t *testing.T) {
	isInstalled := true
	newHandler := func(enabled func() bool, label string) *RootHandler {
		return NewRootHandler(
			"console_test", "notification_center_test", logger.NewLogger(),
			"https://api.example.com", "1.0", "root@example.com", &isInstalled,
			false, "", 0, "off",
			nil, nil, nil,
			enabled, label,
			false,        // webhookAllowPrivateHosts
			false, false, // mcpEnabled, isDemo
		)
	}
	always := func(v bool) func() bool { return func() bool { return v } }

	t.Run("enabled exposes flag + label, never secrets", func(t *testing.T) {
		h := newHandler(always(true), "Sign in with Google")
		rec := httptest.NewRecorder()
		h.serveConfigJS(rec, httptest.NewRequest("GET", "/config.js", nil))
		body := rec.Body.String()
		assert.Contains(t, body, "window.OIDC_ENABLED = true;")
		assert.Contains(t, body, `window.OIDC_BUTTON_LABEL = "Sign in with Google";`)
		// Defense: no provider secrets ever reach the browser.
		assert.NotContains(t, body, "client_id")
		assert.NotContains(t, body, "client_secret")
		assert.NotContains(t, body, "issuer")
	})

	// The reason the parameter is a predicate and not a bool. config.OIDC.Enabled is a boot
	// snapshot, but OIDCService.IsEnabled also asks the licence, and a key pasted into the
	// console takes effect with no restart. A handler that captured the answer at
	// construction would hide the sign-in button an operator had just paid for until
	// somebody bounced the process — and would keep showing it for a licence that lapsed.
	t.Run("the flag is re-asked on every request, not snapshotted at construction", func(t *testing.T) {
		licensed := false
		h := newHandler(func() bool { return licensed }, "")

		serve := func() string {
			rec := httptest.NewRecorder()
			h.serveConfigJS(rec, httptest.NewRequest("GET", "/config.js", nil))
			return rec.Body.String()
		}

		assert.Contains(t, serve(), "window.OIDC_ENABLED = false;")

		licensed = true // a key was pasted; no restart, no new handler
		assert.Contains(t, serve(), "window.OIDC_ENABLED = true;",
			"config.js must reflect a licence installed after the handler was built")

		licensed = false // and it must go back down when the key lapses
		assert.Contains(t, serve(), "window.OIDC_ENABLED = false;")
	})

	// nil is how a caller with no OIDC service at all says "off". It must read as disabled
	// rather than panic: /config.js is served before anything is authenticated, so a nil
	// dereference here is an unreachable console, not a failed feature.
	t.Run("a nil predicate emits false", func(t *testing.T) {
		h := newHandler(nil, "")
		rec := httptest.NewRecorder()
		h.serveConfigJS(rec, httptest.NewRequest("GET", "/config.js", nil))
		assert.Contains(t, rec.Body.String(), "window.OIDC_ENABLED = false;")
	})

	t.Run("disabled emits false", func(t *testing.T) {
		h := newHandler(always(false), "")
		rec := httptest.NewRecorder()
		h.serveConfigJS(rec, httptest.NewRequest("GET", "/config.js", nil))
		body := rec.Body.String()
		assert.Contains(t, body, "window.OIDC_ENABLED = false;")
		// Empty label falls back to the default so the SPA never renders a blank button.
		assert.Contains(t, body, `window.OIDC_BUTTON_LABEL = "Sign in with SSO";`)
	})
}

// The console reads this flag to decide whether a webhook node aimed at a private
// address deserves an error in the editor. Only the flag reaches the browser, and
// it only steers the editor: the server enforces the setting itself, on save and
// at dial time, whatever the console shows.
func TestServeConfigJS_WebhookPrivateHosts(t *testing.T) {
	isInstalled := true
	serve := func(allowPrivateHosts bool) string {
		h := NewRootHandler(
			"console_test", "notification_center_test", logger.NewLogger(),
			"https://api.example.com", "1.0", "root@example.com", &isInstalled,
			false, "", 0, "off",
			nil, nil, nil,
			nil, "",
			allowPrivateHosts,
			false, false, // mcpEnabled, isDemo
		)
		rec := httptest.NewRecorder()
		h.serveConfigJS(rec, httptest.NewRequest("GET", "/config.js", nil))
		return rec.Body.String()
	}

	assert.Contains(t, serve(false), "window.WEBHOOK_DELIVERY_ALLOW_PRIVATE_HOSTS = false;")
	assert.Contains(t, serve(true), "window.WEBHOOK_DELIVERY_ALLOW_PRIVATE_HOSTS = true;")
}

func TestServeConfigJS_MCP(t *testing.T) {
	isInstalled := true
	serve := func(apiEndpoint string, mcpEnabled, isDemo bool) string {
		h := NewRootHandler(
			"console_test", "notification_center_test", logger.NewLogger(),
			apiEndpoint, "1.0", "root@example.com", &isInstalled,
			false, "", 0, "off",
			nil, nil, nil,
			nil, "",
			false,
			mcpEnabled, isDemo,
		)
		rec := httptest.NewRecorder()
		h.serveConfigJS(rec, httptest.NewRequest("GET", "/config.js", nil))
		return rec.Body.String()
	}

	t.Run("enabled on an https endpoint", func(t *testing.T) {
		body := serve("https://API.Example.com:443/", true, false)
		assert.Contains(t, body, "window.MCP_ENABLED = true;")
		assert.Contains(t, body, `window.MCP_DISABLED_REASON = "";`)
		assert.Contains(t, body, `window.MCP_URL = "https://api.example.com/mcp";`)
		assert.Contains(t, body, `window.MCP_OAUTH_UNAVAILABLE_REASON = "";`)
	})

	t.Run("off when MCP_ENABLED is off", func(t *testing.T) {
		body := serve("https://api.example.com", false, false)
		assert.Contains(t, body, "window.MCP_ENABLED = false;")
		assert.Contains(t, body, `window.MCP_DISABLED_REASON = "instance";`)
		assert.Contains(t, body, `window.MCP_URL = "https://api.example.com/mcp";`)
	})

	t.Run("off on a demo deployment", func(t *testing.T) {
		body := serve("https://api.example.com", true, true)
		assert.Contains(t, body, "window.MCP_ENABLED = false;")
		assert.Contains(t, body, `window.MCP_DISABLED_REASON = "demo";`)
	})

	t.Run("demo wins over MCP_ENABLED off", func(t *testing.T) {
		body := serve("https://api.example.com", false, true)
		assert.Contains(t, body, `window.MCP_DISABLED_REASON = "demo";`)
	})

	t.Run("http endpoint has no OAuth", func(t *testing.T) {
		body := serve("http://notifuse.example.com", true, false)
		assert.Contains(t, body, `window.MCP_URL = "http://notifuse.example.com/mcp";`)
		assert.Contains(t, body, `window.MCP_OAUTH_UNAVAILABLE_REASON = "API_ENDPOINT is not https";`)
	})

	t.Run("endpoint with a path has no OAuth", func(t *testing.T) {
		body := serve("https://example.com/notifuse/", true, false)
		assert.Contains(t, body, `window.MCP_URL = "https://example.com/notifuse/mcp";`)
		assert.Contains(t, body, `window.MCP_OAUTH_UNAVAILABLE_REASON = "API_ENDPOINT has a path";`)
	})

	t.Run("loopback http endpoint keeps OAuth", func(t *testing.T) {
		body := serve("http://localhost:4000", true, false)
		assert.Contains(t, body, `window.MCP_URL = "http://localhost:4000/mcp";`)
		assert.Contains(t, body, `window.MCP_OAUTH_UNAVAILABLE_REASON = "";`)
	})

	t.Run("endpoint that does not parse leaves the URL empty", func(t *testing.T) {
		body := serve("not a url", true, false)
		assert.Contains(t, body, `window.MCP_URL = "";`)
		assert.Contains(t, body, `window.MCP_OAUTH_UNAVAILABLE_REASON = "API_ENDPOINT is not an http(s) URL";`)
	})
}

func TestRootHandler_Handle(t *testing.T) {
	// Create a test logger
	testLogger := logger.NewLogger()
	isInstalled := false
	handler := NewRootHandler(
		"console_test",
		"notification_center_test",
		testLogger,
		"https://api.example.com",
		"1.0",
		"root@example.com",
		&isInstalled,
		false,
		"",
		0,
		"off",
		nil,          // workspaceRepo
		nil,          // blogService
		nil,          // cache
		nil,          // oidcEnabled
		"",           // oidcButtonLabel
		false,        // webhookAllowPrivateHosts
		false, false, // mcpEnabled, isDemo
	)

	// Create a test request
	req := httptest.NewRequest("GET", "/api", nil)
	w := httptest.NewRecorder()

	// Call the handler
	handler.Handle(w, req)

	// Assert response
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "application/json", w.Header().Get("Content-Type"))

	// Decode response body
	var response map[string]string
	err := json.NewDecoder(w.Body).Decode(&response)
	require.NoError(t, err)

	// Assert response content
	assert.Equal(t, "api running", response["status"])
}

func TestRootHandler_RegisterRoutes(t *testing.T) {

	// Create a test logger
	testLogger := logger.NewLogger()
	isInstalled := false
	handler := NewRootHandler(
		"console_test",
		"notification_center_test",
		testLogger,
		"https://api.example.com",
		"1.0",
		"root@example.com",
		&isInstalled,
		false,
		"",
		0,
		"off",
		nil,          // workspaceRepo
		nil,          // blogService
		nil,          // cache
		nil,          // oidcEnabled
		"",           // oidcButtonLabel
		false,        // webhookAllowPrivateHosts
		false, false, // mcpEnabled, isDemo
	)
	mux := http.NewServeMux()

	// Register routes
	handler.RegisterRoutes(mux)

	// Create a test server
	server := httptest.NewServer(mux)
	defer server.Close()

	// Send a request
	resp, err := http.Get(server.URL + "/api")
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()

	// Assert response
	assert.Equal(t, http.StatusOK, resp.StatusCode)

	// Decode response body
	var response map[string]string
	err = json.NewDecoder(resp.Body).Decode(&response)
	require.NoError(t, err)

	// Assert response content
	assert.Equal(t, "api running", response["status"])
}

func TestRootHandler_RegisterRoutesWithNotificationCenter(t *testing.T) {
	// Create a test logger
	testLogger := logger.NewLogger()

	// Create handler with both console and notification center
	isInstalled := false
	handler := NewRootHandler(
		"console_test",
		"notification_center_test",
		testLogger,
		"https://api.example.com",
		"1.0",
		"root@example.com",
		&isInstalled,
		false,
		"",
		0,
		"off",
		nil,          // workspaceRepo
		nil,          // blogService
		nil,          // cache
		nil,          // oidcEnabled
		"",           // oidcButtonLabel
		false,        // webhookAllowPrivateHosts
		false, false, // mcpEnabled, isDemo
	)

	mux := http.NewServeMux()

	// Register routes
	handler.RegisterRoutes(mux)

	// Test that routes were registered (we can't directly check the mux routes)
	// but we can check that the handler handles the routes correctly
	req := httptest.NewRequest("GET", "/notification-center/", nil)
	rr := httptest.NewRecorder()

	mux.ServeHTTP(rr, req)

	// We expect a 404 because the directory doesn't exist in the test environment
	// but this confirms the route is registered
	assert.Equal(t, http.StatusNotFound, rr.Code)
}

func TestRootHandler_ServeConfigJS(t *testing.T) {
	// Create a test logger
	testLogger := logger.NewLogger()

	// Create a handler with a test API endpoint
	testAPIEndpoint := "https://api.example.com"
	isInstalled := false
	handler := NewRootHandler(
		"console_test",
		"notification_center_test",
		testLogger,
		testAPIEndpoint,
		"1.0",
		"root@example.com",
		&isInstalled,
		false,
		"",
		0,
		"off",
		nil,          // workspaceRepo
		nil,          // blogService
		nil,          // cache
		nil,          // oidcEnabled
		"",           // oidcButtonLabel
		false,        // webhookAllowPrivateHosts
		false, false, // mcpEnabled, isDemo
	)

	// Create a request to /config.js
	req := httptest.NewRequest("GET", "/config.js", nil)
	rr := httptest.NewRecorder()

	// Call the handler directly
	handler.serveConfigJS(rr, req)

	// Check the status code
	assert.Equal(t, http.StatusOK, rr.Code)

	// Check the content type
	assert.Equal(t, "application/javascript; charset=utf-8", rr.Header().Get("Content-Type"))

	// Check cache control headers
	assert.Equal(t, "no-cache, no-store, must-revalidate, max-age=0", rr.Header().Get("Cache-Control"))
	assert.Equal(t, "no-cache", rr.Header().Get("Pragma"))
	assert.Equal(t, "0", rr.Header().Get("Expires"))

	// Check the body contains the expected JavaScript
	body := rr.Body.String()
	assert.Contains(t, body, "window.API_ENDPOINT = \"https://api.example.com\"")
	assert.Contains(t, body, "window.VERSION = \"1.0\"")
	assert.Contains(t, body, "window.ROOT_EMAIL = \"root@example.com\"")
	assert.Contains(t, body, "window.IS_INSTALLED = false")
	assert.Contains(t, body, "window.TIMEZONES = [", "Should contain TIMEZONES array")

	// Verify some known timezones are in the list
	assert.Contains(t, body, "\"UTC\"", "Should contain UTC timezone")
	assert.Contains(t, body, "\"America/New_York\"", "Should contain America/New_York timezone")
	assert.Contains(t, body, "\"Europe/London\"", "Should contain Europe/London timezone")
}

func TestRootHandler_Handle_ConfigJS(t *testing.T) {
	// Create a test logger
	testLogger := logger.NewLogger()

	// Create a handler with a test API endpoint
	testAPIEndpoint := "https://api.example.com"
	isInstalled := false
	handler := NewRootHandler(
		"console_test",
		"notification_center_test",
		testLogger,
		testAPIEndpoint,
		"1.0",
		"root@example.com",
		&isInstalled,
		false,
		"",
		0,
		"off",
		nil,          // workspaceRepo
		nil,          // blogService
		nil,          // cache
		nil,          // oidcEnabled
		"",           // oidcButtonLabel
		false,        // webhookAllowPrivateHosts
		false, false, // mcpEnabled, isDemo
	)

	// Create a request to /config.js
	req := httptest.NewRequest("GET", "/config.js", nil)
	rr := httptest.NewRecorder()

	// Call the general handle method
	handler.Handle(rr, req)

	// Check the status code
	assert.Equal(t, http.StatusOK, rr.Code)

	// Check the content type
	assert.Equal(t, "application/javascript; charset=utf-8", rr.Header().Get("Content-Type"))

	// Check the body contains the expected JavaScript
	body := rr.Body.String()
	assert.Contains(t, body, "window.API_ENDPOINT = \"https://api.example.com\"")
	assert.Contains(t, body, "window.VERSION = \"1.0\"")
	assert.Contains(t, body, "window.ROOT_EMAIL = \"root@example.com\"")
	assert.Contains(t, body, "window.IS_INSTALLED = false")
	assert.Contains(t, body, "window.TIMEZONES = [")

	// Verify some known timezones are in the list
	assert.Contains(t, body, "\"UTC\"")
	assert.Contains(t, body, "\"America/New_York\"")
}

func TestRootHandler_ServeNotificationCenter(t *testing.T) {
	// Create a temporary directory for test notification center files
	tempDir, err := os.MkdirTemp("", "notification_center_test")
	require.NoError(t, err)
	defer func() { _ = os.RemoveAll(tempDir) }()

	// Create a test index.html file
	indexContent := "<html><body>Notification Center Test</body></html>"
	err = os.WriteFile(filepath.Join(tempDir, "index.html"), []byte(indexContent), 0644)
	require.NoError(t, err)

	// Create a test logger
	testLogger := logger.NewLogger()

	// Create handler with notification center directory
	isInstalled := false
	handler := NewRootHandler(
		"console_test",
		tempDir,
		testLogger,
		"https://api.example.com",
		"1.0",
		"root@example.com",
		&isInstalled,
		false,
		"",
		0,
		"off",
		nil,          // workspaceRepo
		nil,          // blogService
		nil,          // cache
		nil,          // oidcEnabled
		"",           // oidcButtonLabel
		false,        // webhookAllowPrivateHosts
		false, false, // mcpEnabled, isDemo
	)

	t.Run("ServeExactPath", func(t *testing.T) {
		// Create a request to /notification-center/
		req := httptest.NewRequest("GET", "/notification-center/", nil)
		rr := httptest.NewRecorder()

		// Call the handler
		handler.Handle(rr, req)

		// Check status code and content
		assert.Equal(t, http.StatusOK, rr.Code)
		assert.Contains(t, rr.Body.String(), "Notification Center Test")
	})

	t.Run("ServeSPAFallback", func(t *testing.T) {
		// Create a request to a non-existent path
		req := httptest.NewRequest("GET", "/notification-center/non-existent-path", nil)
		rr := httptest.NewRecorder()

		// Call the handler
		handler.Handle(rr, req)

		// Check it falls back to index.html for SPA routing
		assert.Equal(t, http.StatusOK, rr.Code)
		assert.Contains(t, rr.Body.String(), "Notification Center Test")
	})

	t.Run("MethodNotAllowed", func(t *testing.T) {
		// Create a POST request which should not be allowed
		req := httptest.NewRequest("POST", "/notification-center/", nil)
		rr := httptest.NewRecorder()

		// Call the handler
		handler.Handle(rr, req)

		// Check method not allowed
		assert.Equal(t, http.StatusMethodNotAllowed, rr.Code)
	})
}

func TestRootHandler_ServeConsole(t *testing.T) {
	// Create a temporary directory for test console files
	tempDir, err := os.MkdirTemp("", "console_test")
	require.NoError(t, err)
	defer func() { _ = os.RemoveAll(tempDir) }()

	// Create a test index.html file
	indexContent := "<html><body>Console Test</body></html>"
	err = os.WriteFile(filepath.Join(tempDir, "index.html"), []byte(indexContent), 0644)
	require.NoError(t, err)

	// Create a test CSS file
	cssContent := "body { background-color: #fff; }"
	err = os.WriteFile(filepath.Join(tempDir, "style.css"), []byte(cssContent), 0644)
	require.NoError(t, err)

	// Create a test logger
	testLogger := logger.NewLogger()

	// Create handler with console directory
	isInstalled := false
	handler := NewRootHandler(
		tempDir,
		"notification_center_test",
		testLogger,
		"https://api.example.com",
		"1.0",
		"root@example.com",
		&isInstalled,
		false,
		"",
		0,
		"off",
		nil,          // workspaceRepo
		nil,          // blogService
		nil,          // cache
		nil,          // oidcEnabled
		"",           // oidcButtonLabel
		false,        // webhookAllowPrivateHosts
		false, false, // mcpEnabled, isDemo
	)

	t.Run("ServeExactPath", func(t *testing.T) {
		// Create a request to /console (which should serve index.html)
		req := httptest.NewRequest("GET", "/console", nil)
		rr := httptest.NewRecorder()

		// Call the handler
		handler.Handle(rr, req)

		// Check status code and content
		assert.Equal(t, http.StatusOK, rr.Code)
		assert.Contains(t, rr.Body.String(), "Console Test")
	})

	t.Run("ServeStaticFile", func(t *testing.T) {
		// Create a request to a static file under /console
		req := httptest.NewRequest("GET", "/console/style.css", nil)
		rr := httptest.NewRecorder()

		// Call the handler
		handler.Handle(rr, req)

		// Check status code and content
		assert.Equal(t, http.StatusOK, rr.Code)
		assert.Contains(t, rr.Body.String(), "body { background-color: #fff; }")
	})

	t.Run("ServeSPAFallback", func(t *testing.T) {
		// Create a request to a non-existent path under /console
		req := httptest.NewRequest("GET", "/console/non-existent-path", nil)
		rr := httptest.NewRecorder()

		// Call the handler
		handler.Handle(rr, req)

		// Check it falls back to index.html for SPA routing
		assert.Equal(t, http.StatusOK, rr.Code)
		assert.Contains(t, rr.Body.String(), "Console Test")
	})

	t.Run("MethodNotAllowed", func(t *testing.T) {
		// Create a POST request which should not be allowed
		req := httptest.NewRequest("POST", "/console", nil)
		rr := httptest.NewRecorder()

		// Call the serveConsole method directly
		handler.serveConsole(rr, req)

		// Check method not allowed
		assert.Equal(t, http.StatusMethodNotAllowed, rr.Code)
	})

	// No console page may be framed by another site; the OAuth authorization
	// page and the sign-in page, whose return_to can name a request, also keep
	// their URL out of the Referer.
	t.Run("FramingAndReferrerHeaders", func(t *testing.T) {
		for path, referrerPolicy := range map[string]string{
			"/console":                  "",
			"/console/style.css":        "",
			"/console/workspace/w1":     "",
			"/console/signin/extra":     "",
			"/console/oauth/authorize":  "no-referrer",
			"/console/oauth/authorize/": "no-referrer",
			"/console/signin":           "no-referrer",
			"/console/signin/":          "no-referrer",
		} {
			rr := httptest.NewRecorder()
			handler.Handle(rr, httptest.NewRequest(http.MethodGet, path+"?request=abc", nil))
			assert.Equal(t, http.StatusOK, rr.Code, path)
			assert.Equal(t, "frame-ancestors 'none'", rr.Header().Get("Content-Security-Policy"), path)
			assert.Equal(t, "DENY", rr.Header().Get("X-Frame-Options"), path)
			assert.Equal(t, referrerPolicy, rr.Header().Get("Referrer-Policy"), path)
		}
	})
}

func TestRootHandler_Handle_Comprehensive(t *testing.T) {
	// Create temporary directories
	consoleDir, err := os.MkdirTemp("", "console_test")
	require.NoError(t, err)
	defer func() { _ = os.RemoveAll(consoleDir) }()

	notificationCenterDir, err := os.MkdirTemp("", "nc_test")
	require.NoError(t, err)
	defer func() { _ = os.RemoveAll(notificationCenterDir) }()

	// Create test index files
	consoleIndexContent := "<html><body>Console Test</body></html>"
	err = os.WriteFile(filepath.Join(consoleDir, "index.html"), []byte(consoleIndexContent), 0644)
	require.NoError(t, err)

	ncIndexContent := "<html><body>Notification Center Test</body></html>"
	err = os.WriteFile(filepath.Join(notificationCenterDir, "index.html"), []byte(ncIndexContent), 0644)
	require.NoError(t, err)

	// Create a test logger
	testLogger := logger.NewLogger()

	// Create handler with both console and notification center
	isInstalled := false
	handler := NewRootHandler(
		consoleDir,
		notificationCenterDir,
		testLogger,
		"https://api.example.com",
		"1.0",
		"root@example.com",
		&isInstalled,
		false,
		"",
		0,
		"off",
		nil,          // workspaceRepo
		nil,          // blogService
		nil,          // cache
		nil,          // oidcEnabled
		"",           // oidcButtonLabel
		false,        // webhookAllowPrivateHosts
		false, false, // mcpEnabled, isDemo
	)

	t.Run("NotFoundAPIPath", func(t *testing.T) {
		// Create a request to an non-existent API endpoint
		req := httptest.NewRequest("GET", "/api/invalid-endpoint", nil)
		rr := httptest.NewRecorder()

		// Call the handler
		handler.Handle(rr, req)

		// Since it starts with /api but doesn't match known endpoints,
		// the root handler returns early (after checking /api/ and /api paths)
		// and other handlers would handle it or return 404
		// In this test, no API routes are registered, so we expect nothing to be written
		// But since Handle() returns early for /api/* paths, the response may be empty
		// or the status might be 200 (default). The actual 404 would be from the mux.
		// For this test, we're just checking that /api/* paths are handled differently
		// Let's verify the path handling doesn't panic
		assert.NotPanics(t, func() {
			handler.Handle(httptest.NewRecorder(), req)
		})
	})

	t.Run("RootAPIPath", func(t *testing.T) {
		// Create a request to /api/
		req := httptest.NewRequest("GET", "/api/", nil)
		rr := httptest.NewRecorder()

		// Call the handler
		handler.Handle(rr, req)

		// Check the response is the API status response
		assert.Equal(t, http.StatusOK, rr.Code)

		// Check content type and body
		assert.Equal(t, "application/json", rr.Header().Get("Content-Type"))
		var response map[string]string
		err := json.NewDecoder(rr.Body).Decode(&response)
		require.NoError(t, err)
		assert.Equal(t, "api running", response["status"])
	})

	t.Run("ConfigJSPath", func(t *testing.T) {
		// Create a request to /config.js
		req := httptest.NewRequest("GET", "/config.js", nil)
		rr := httptest.NewRecorder()

		// Call the handler
		handler.Handle(rr, req)

		// Check status and content
		assert.Equal(t, http.StatusOK, rr.Code)
		assert.Contains(t, rr.Body.String(), "window.API_ENDPOINT")
		assert.Contains(t, rr.Body.String(), "window.VERSION")
	})

	t.Run("NotificationCenterPath", func(t *testing.T) {
		// Create a request to /notification-center
		req := httptest.NewRequest("GET", "/notification-center", nil)
		rr := httptest.NewRecorder()

		// Call the handler
		handler.Handle(rr, req)

		// Check status and content
		assert.Equal(t, http.StatusOK, rr.Code)
		assert.Contains(t, rr.Body.String(), "Notification Center Test")
	})

	t.Run("ConsolePath", func(t *testing.T) {
		// Create a request to a console path
		req := httptest.NewRequest("GET", "/console/dashboard", nil)
		rr := httptest.NewRecorder()

		// Call the handler
		handler.Handle(rr, req)

		// Check console is served with SPA fallback
		assert.Equal(t, http.StatusOK, rr.Code)
		assert.Contains(t, rr.Body.String(), "Console Test")
	})

	t.Run("RootRedirectsToConsole", func(t *testing.T) {
		// Create a request to root path (no workspace matched)
		req := httptest.NewRequest("GET", "/", nil)
		rr := httptest.NewRecorder()

		// Call the handler
		handler.Handle(rr, req)

		// Should redirect to /console since no workspace repo is configured
		assert.Equal(t, http.StatusTemporaryRedirect, rr.Code)
		assert.Equal(t, "/console", rr.Header().Get("Location"))
	})
}

func TestRootHandler_CacheIntegration(t *testing.T) {
	// This test verifies that the cache parameter is properly initialized
	// The actual cache behavior is tested in pkg/cache/cache_test.go
	testLogger := logger.NewLogger()
	isInstalled := false

	t.Run("handler works without cache", func(t *testing.T) {
		handler := NewRootHandler(
			"console_test",
			"notification_center_test",
			testLogger,
			"https://api.example.com",
			"1.0",
			"root@example.com",
			&isInstalled,
			false,
			"",
			0,
			"off",
			nil,          // workspaceRepo
			nil,          // blogService
			nil,          // cache - nil is allowed
			nil,          // oidcEnabled
			"",           // oidcButtonLabel
			false,        // webhookAllowPrivateHosts
			false, false, // mcpEnabled, isDemo
		)

		// Verify handler is created successfully
		assert.NotNil(t, handler)
		assert.Nil(t, handler.cache)
	})

	// Note: Full integration tests for blog caching would require:
	// - A mock BlogService to return rendered HTML
	// - A mock WorkspaceRepository to return workspaces with custom domains
	// - Setting up the cache and verifying cache hits/misses
	// These are better suited for integration tests rather than unit tests
}

// setupBlogHandlerTest creates a test handler with mocks for blog-related tests
func setupBlogHandlerTest(t *testing.T) (*mocks.MockBlogService, *pkgmocks.MockLogger, cache.Cache, *domain.Workspace, *RootHandler) {
	ctrl := gomock.NewController(t)
	t.Cleanup(ctrl.Finish)

	mockBlogService := mocks.NewMockBlogService(ctrl)
	mockLogger := pkgmocks.NewMockLogger(ctrl)

	// Setup common logger expectations
	mockLogger.EXPECT().WithField(gomock.Any(), gomock.Any()).Return(mockLogger).AnyTimes()
	mockLogger.EXPECT().WithFields(gomock.Any()).Return(mockLogger).AnyTimes()
	mockLogger.EXPECT().Info(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Warn(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Error(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Fatal(gomock.Any()).AnyTimes()

	// Create in-memory cache
	testCache := cache.NewInMemoryCache(1 * time.Minute)
	t.Cleanup(func() { testCache.Stop() })

	// Create test workspace with blog enabled
	now := time.Now().UTC()
	workspace := &domain.Workspace{
		ID:   "test-workspace-id",
		Name: "Test Workspace",
		Settings: domain.WorkspaceSettings{
			BlogEnabled: true,
			BlogSettings: &domain.BlogSettings{
				Title: "Test Blog",
			},
			Timezone: "UTC",
		},
		CreatedAt: now,
		UpdatedAt: now,
	}

	isInstalled := false
	handler := NewRootHandler(
		"console_test",
		"notification_center_test",
		mockLogger,
		"https://api.example.com",
		"1.0",
		"root@example.com",
		&isInstalled,
		false,
		"",
		0,
		"off",
		nil, // workspaceRepo
		mockBlogService,
		testCache,
		nil,          // oidcEnabled
		"",           // oidcButtonLabel
		false,        // webhookAllowPrivateHosts
		false, false, // mcpEnabled, isDemo
	)

	return mockBlogService, mockLogger, testCache, workspace, handler
}

func TestRootHandler_serveBlogRobots(t *testing.T) {
	t.Run("names the sitemap by its absolute URL on the lower-case host", func(t *testing.T) {
		_, _, _, _, handler := setupBlogHandlerTest(t)

		req := httptest.NewRequest("GET", "/robots.txt", nil)
		req.Host = "Blog.Example.com:8080"
		w := httptest.NewRecorder()

		handler.serveBlogRobots(w, req)

		assert.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, "text/plain", w.Header().Get("Content-Type"))
		assert.Equal(t, "User-agent: *\nAllow: /\n\nSitemap: https://blog.example.com/sitemap.xml\n", w.Body.String())
	})

	t.Run("answers 405 outside GET and HEAD", func(t *testing.T) {
		_, _, _, _, handler := setupBlogHandlerTest(t)
		for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
			req := httptest.NewRequest(method, "/robots.txt", nil)
			req.Host = "example.com"
			w := httptest.NewRecorder()

			handler.serveBlogRobots(w, req)

			assert.Equal(t, http.StatusMethodNotAllowed, w.Code, method)
			assert.Equal(t, "GET, HEAD", w.Header().Get("Allow"), method)
		}
	})

	t.Run("answers HEAD", func(t *testing.T) {
		_, _, _, _, handler := setupBlogHandlerTest(t)
		req := httptest.NewRequest(http.MethodHead, "/robots.txt", nil)
		req.Host = "example.com"
		w := httptest.NewRecorder()

		handler.serveBlogRobots(w, req)

		assert.Equal(t, http.StatusOK, w.Code)
	})
}

// expectNoScheduledPost lets a page be cached for domain.BlogCacheTTL: no post is scheduled.
func expectNoScheduledPost(m *mocks.MockBlogService) {
	m.EXPECT().NextScheduledPublishAt(gomock.Any(), gomock.Any()).Return(nil, nil)
}

func TestRootHandler_serveBlog404(t *testing.T) {
	_, _, _, _, handler := setupBlogHandlerTest(t)

	req := httptest.NewRequest("GET", "/nonexistent", nil)
	req.Host = "example.com"
	w := httptest.NewRecorder()

	handler.serveBlog404(w, req)

	assert.Equal(t, http.StatusNotFound, w.Code)
	assert.Equal(t, "text/html; charset=utf-8", w.Header().Get("Content-Type"))
	body := w.Body.String()
	assert.Contains(t, body, "404 Not Found")
	assert.Contains(t, body, "The page you're looking for doesn't exist")
	assert.Contains(t, body, `<a href="/">Go back home</a>`)
}

func TestRootHandler_serveBlogSitemap(t *testing.T) {
	newest := time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	older := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	oldest := time.Date(2026, 10, 20, 9, 0, 0, 0, time.UTC)

	serve := func(t *testing.T, handler *RootHandler, workspace *domain.Workspace) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest("GET", "/sitemap.xml", nil)
		req.Host = "example.com"
		w := httptest.NewRecorder()
		handler.serveBlogSitemap(w, req, workspace)
		return w
	}

	t.Run("lists every post at its category's address and each category's page and feed once", func(t *testing.T) {
		// The strict mock fails on any other call: GetCategory, which needs a user, is not used.
		mockBlogService, _, _, workspace, handler := setupBlogHandlerTest(t)
		mockBlogService.EXPECT().
			ListPublicSitemapPosts(gomock.Any()).
			DoAndReturn(func(ctx context.Context) ([]*domain.BlogSitemapPost, error) {
				assert.Equal(t, workspace.ID, ctx.Value(domain.WorkspaceIDKey))
				return []*domain.BlogSitemapPost{
					{CategorySlug: "tech", PostSlug: "first-post", PublishedAt: newest, LastModified: newest},
					{CategorySlug: "design", PostSlug: "colors", PublishedAt: older, LastModified: older},
					{CategorySlug: "tech", PostSlug: "second-post", PublishedAt: oldest, LastModified: oldest},
				}, nil
			})
		expectNoScheduledPost(mockBlogService)

		w := serve(t, handler, workspace)

		assert.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, "application/xml", w.Header().Get("Content-Type"))
		assert.Equal(t, "MISS", w.Header().Get("X-Cache"))
		body := w.Body.String()
		assert.True(t, strings.HasPrefix(body, `<?xml version="1.0" encoding="UTF-8"?>`))
		assert.Contains(t, body, `<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">`)
		assert.True(t, strings.HasSuffix(body, "</urlset>"))
		assert.Contains(t, body, "<loc>https://example.com/tech/first-post</loc>\n    <lastmod>2026-11-10</lastmod>")
		assert.Contains(t, body, "<loc>https://example.com/design/colors</loc>\n    <lastmod>2026-11-02</lastmod>")
		assert.Contains(t, body, "<loc>https://example.com/tech/second-post</loc>\n    <lastmod>2026-10-20</lastmod>")
		for _, loc := range []string{"/tech", "/tech/feed.xml", "/design", "/design/feed.xml"} {
			assert.Equal(t, 1, strings.Count(body, "<loc>https://example.com"+loc+"</loc>"), loc)
		}
		// Home page, three posts, main feed, two category pages and their feeds.
		assert.Equal(t, 9, strings.Count(body, "<loc>"))

		// Home page, posts newest first, main feed, then each category's page and feed in
		// order of first post.
		order := []string{
			"<loc>https://example.com/</loc>",
			"<loc>https://example.com/tech/first-post</loc>",
			"<loc>https://example.com/design/colors</loc>",
			"<loc>https://example.com/tech/second-post</loc>",
			"<loc>https://example.com/feed.xml</loc>",
			"<loc>https://example.com/tech</loc>",
			"<loc>https://example.com/tech/feed.xml</loc>",
			"<loc>https://example.com/design</loc>",
			"<loc>https://example.com/design/feed.xml</loc>",
		}
		last := -1
		for _, loc := range order {
			at := strings.Index(body, loc)
			require.NotEqual(t, -1, at, loc)
			assert.Greater(t, at, last, loc)
			last = at
		}
	})

	t.Run("lists the home page and the main feed when there is no post", func(t *testing.T) {
		mockBlogService, _, _, workspace, handler := setupBlogHandlerTest(t)
		mockBlogService.EXPECT().ListPublicSitemapPosts(gomock.Any()).Return(nil, nil)
		expectNoScheduledPost(mockBlogService)

		w := serve(t, handler, workspace)

		assert.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, "application/xml", w.Header().Get("Content-Type"))
		body := w.Body.String()
		assert.Contains(t, body, "<loc>https://example.com/</loc>")
		assert.Contains(t, body, "<loc>https://example.com/feed.xml</loc>")
		assert.Equal(t, 2, strings.Count(body, "<loc>"))
	})

	t.Run("builds its URLs from the host in lower case, without what follows its colon", func(t *testing.T) {
		// The workspace is found by the host before the colon, whatever its case; the rest of
		// the header is not checked, and would otherwise be repeated, unescaped, in every URL.
		mockBlogService, _, _, workspace, handler := setupBlogHandlerTest(t)
		mockBlogService.EXPECT().ListPublicSitemapPosts(gomock.Any()).Return([]*domain.BlogSitemapPost{
			{CategorySlug: "tech", PostSlug: "first-post", PublishedAt: newest, LastModified: newest},
		}, nil)
		expectNoScheduledPost(mockBlogService)
		req := httptest.NewRequest("GET", "/sitemap.xml", nil)
		req.Host = "Example.COM:&x"
		w := httptest.NewRecorder()

		handler.serveBlogSitemap(w, req, workspace)

		require.Equal(t, http.StatusOK, w.Code)
		var sitemap struct {
			URLs []struct {
				Loc string `xml:"loc"`
			} `xml:"url"`
		}
		require.NoError(t, xml.Unmarshal(w.Body.Bytes(), &sitemap))
		var locs []string
		for _, u := range sitemap.URLs {
			locs = append(locs, u.Loc)
		}
		assert.Equal(t, []string{
			"https://example.com/",
			"https://example.com/tech/first-post",
			"https://example.com/feed.xml",
			"https://example.com/tech",
			"https://example.com/tech/feed.xml",
		}, locs)
	})

	t.Run("stays within the sitemap protocol's URL limit", func(t *testing.T) {
		mockBlogService, _, _, workspace, handler := setupBlogHandlerTest(t)
		posts := make([]*domain.BlogSitemapPost, domain.BlogSitemapMaxPosts)
		for i := range posts {
			posts[i] = &domain.BlogSitemapPost{CategorySlug: "tech", PostSlug: fmt.Sprintf("p%d", i), PublishedAt: newest}
		}
		mockBlogService.EXPECT().ListPublicSitemapPosts(gomock.Any()).Return(posts, nil)
		expectNoScheduledPost(mockBlogService)

		w := serve(t, handler, workspace)

		require.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, 50000, strings.Count(w.Body.String(), "<loc>"))
	})

	t.Run("answers 500 when the posts cannot be listed", func(t *testing.T) {
		mockBlogService, _, _, workspace, handler := setupBlogHandlerTest(t)
		mockBlogService.EXPECT().ListPublicSitemapPosts(gomock.Any()).Return(nil, assert.AnError)

		w := serve(t, handler, workspace)

		assert.Equal(t, http.StatusInternalServerError, w.Code)
	})

	t.Run("answers 405 outside GET and HEAD", func(t *testing.T) {
		_, _, _, workspace, handler := setupBlogHandlerTest(t)
		req := httptest.NewRequest(http.MethodPost, "/sitemap.xml", nil)
		req.Host = "example.com"
		w := httptest.NewRecorder()

		handler.serveBlogSitemap(w, req, workspace)

		assert.Equal(t, http.StatusMethodNotAllowed, w.Code)
		assert.Equal(t, "GET, HEAD", w.Header().Get("Allow"))
	})

	t.Run("serves a second request from the cache, per workspace and host", func(t *testing.T) {
		mockBlogService, _, _, workspace, handler := setupBlogHandlerTest(t)
		mockBlogService.EXPECT().ListPublicSitemapPosts(gomock.Any()).Return(nil, nil).Times(3)
		mockBlogService.EXPECT().NextScheduledPublishAt(gomock.Any(), gomock.Any()).Return(nil, nil).Times(3)

		first := serve(t, handler, workspace)
		req := httptest.NewRequest("GET", "/sitemap.xml", nil)
		req.Host = "EXAMPLE.com:443"
		second := httptest.NewRecorder()
		handler.serveBlogSitemap(second, req, workspace)

		assert.Equal(t, "MISS", first.Header().Get("X-Cache"))
		assert.Equal(t, "HIT", second.Header().Get("X-Cache"), "the same host, normalised")
		assert.Equal(t, first.Body.String(), second.Body.String())
		assert.Equal(t, "application/xml", second.Header().Get("Content-Type"))

		// Another workspace on the same host is built again.
		other := *workspace
		other.ID = "other-workspace-id"
		third := serve(t, handler, &other)
		assert.Equal(t, "MISS", third.Header().Get("X-Cache"))

		// So is another host of the same workspace.
		req = httptest.NewRequest("GET", "/sitemap.xml", nil)
		req.Host = "blog.example.org"
		fourth := httptest.NewRecorder()
		handler.serveBlogSitemap(fourth, req, workspace)
		assert.Equal(t, "MISS", fourth.Header().Get("X-Cache"))
		assert.Contains(t, fourth.Body.String(), "<loc>https://blog.example.org/</loc>")
	})

	t.Run("answers HEAD", func(t *testing.T) {
		mockBlogService, _, _, workspace, handler := setupBlogHandlerTest(t)
		mockBlogService.EXPECT().ListPublicSitemapPosts(gomock.Any()).Return(nil, nil)
		expectNoScheduledPost(mockBlogService)
		req := httptest.NewRequest(http.MethodHead, "/sitemap.xml", nil)
		req.Host = "example.com"
		w := httptest.NewRecorder()

		handler.serveBlogSitemap(w, req, workspace)

		assert.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, "application/xml", w.Header().Get("Content-Type"))
	})
}

func TestWriteBlogSitemap_URLBudget(t *testing.T) {
	at := time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	posts := []*domain.BlogSitemapPost{
		{CategorySlug: "tech", PostSlug: "p1", PublishedAt: at},
		{CategorySlug: "tech", PostSlug: "p2", PublishedAt: at},
		{CategorySlug: "design", PostSlug: "p3", PublishedAt: at},
		{CategorySlug: "tech", PostSlug: "p4", PublishedAt: at},
	}
	write := func(maxURLs int) string {
		var b strings.Builder
		writeBlogSitemap(&b, "example.com", posts, maxURLs)
		return b.String()
	}

	t.Run("lists everything when it fits exactly", func(t *testing.T) {
		// Home, main feed, four posts, two category pages and two category feeds.
		body := write(10)
		assert.Equal(t, 10, strings.Count(body, "<loc>"))
		assert.Contains(t, body, "<loc>https://example.com/tech/p4</loc>")
	})

	t.Run("counts a new category's page and feed against the budget and keeps the newest posts", func(t *testing.T) {
		// Home, main feed, p1 and p2 with the tech page and feed take 6; p3 needs 3 more (its
		// post, the design page and feed), so the sitemap stops before it, and p4 is not listed
		// after it.
		body := write(8)
		assert.Equal(t, 6, strings.Count(body, "<loc>"))
		assert.Contains(t, body, "<loc>https://example.com/tech/p1</loc>")
		assert.Contains(t, body, "<loc>https://example.com/tech/p2</loc>")
		assert.Contains(t, body, "<loc>https://example.com/tech</loc>")
		assert.Contains(t, body, "<loc>https://example.com/tech/feed.xml</loc>")
		assert.NotContains(t, body, "p3")
		assert.NotContains(t, body, "design")
		assert.NotContains(t, body, "p4")
	})

	t.Run("stops at the first post that does not fit", func(t *testing.T) {
		// Home, main feed, p1 and the tech page and feed take 5; p2 does not fit in 5.
		body := write(5)
		assert.Equal(t, 5, strings.Count(body, "<loc>"))
		assert.Contains(t, body, "<loc>https://example.com/tech/p1</loc>")
		assert.Contains(t, body, "<loc>https://example.com/tech/feed.xml</loc>")
		assert.NotContains(t, body, "p2")
	})

	t.Run("a new category whose page is an exact route costs its post and its feed", func(t *testing.T) {
		// Home, main feed, p1 and the track feed take 4. At a budget of 4 a dearer track
		// category would not fit; at 6 a cheaper one would leave room for p2 and its category
		// (3 more). The same 4 addresses at both budgets pin the cost from both sides.
		for _, budget := range []int{4, 6} {
			var b strings.Builder
			writeBlogSitemap(&b, "example.com", []*domain.BlogSitemapPost{
				{CategorySlug: "track", PostSlug: "p1", PublishedAt: at},
				{CategorySlug: "tech", PostSlug: "p2", PublishedAt: at},
			}, budget)
			body := b.String()
			assert.Equal(t, 4, strings.Count(body, "<loc>"), "budget %d", budget)
			assert.Contains(t, body, "<loc>https://example.com/track/p1</loc>", "budget %d", budget)
			assert.Contains(t, body, "<loc>https://example.com/track/feed.xml</loc>", "budget %d", budget)
			assert.NotContains(t, body, "p2", "budget %d", budget)
		}
	})

	t.Run("a post under a route that takes the subtree costs nothing", func(t *testing.T) {
		var b strings.Builder
		writeBlogSitemap(&b, "example.com", []*domain.BlogSitemapPost{
			{CategorySlug: "v", PostSlug: "p1", PublishedAt: at},
			{CategorySlug: "tech", PostSlug: "p2", PublishedAt: at},
		}, 5)
		body := b.String()
		// Home, main feed, p2 with the tech page and feed take 5, exactly the budget.
		assert.Equal(t, 5, strings.Count(body, "<loc>"))
		assert.Contains(t, body, "<loc>https://example.com/tech/p2</loc>")
	})

	t.Run("lists the home page and the main feed only when nothing else fits", func(t *testing.T) {
		for _, maxURLs := range []int{2, 3, 4} {
			body := write(maxURLs)
			assert.Equal(t, 2, strings.Count(body, "<loc>"), "maxURLs %d", maxURLs)
			assert.Contains(t, body, "<loc>https://example.com/</loc>")
			assert.Contains(t, body, "<loc>https://example.com/feed.xml</loc>")
		}
	})
}

func TestWriteBlogSitemap_Content(t *testing.T) {
	published := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
	edited := time.Date(2026, 11, 3, 18, 30, 0, 0, time.UTC)
	write := func(posts ...*domain.BlogSitemapPost) string {
		var b strings.Builder
		writeBlogSitemap(&b, "example.com", posts, domain.BlogSitemapMaxURLs)
		return b.String()
	}

	t.Run("an edited post's lastmod is its edit date", func(t *testing.T) {
		body := write(&domain.BlogSitemapPost{CategorySlug: "tech", PostSlug: "p1", PublishedAt: published, LastModified: edited})
		assert.Contains(t, body, "<loc>https://example.com/tech/p1</loc>\n    <lastmod>2026-11-03</lastmod>")
	})

	t.Run("a post never edited after its publication has its publication date", func(t *testing.T) {
		body := write(&domain.BlogSitemapPost{CategorySlug: "tech", PostSlug: "p1", PublishedAt: published, LastModified: published})
		assert.Contains(t, body, "<loc>https://example.com/tech/p1</loc>\n    <lastmod>2026-10-01</lastmod>")
	})

	t.Run("a category's page is listed once, whatever its number of posts", func(t *testing.T) {
		body := write(
			&domain.BlogSitemapPost{CategorySlug: "tech", PostSlug: "p1", PublishedAt: published},
			&domain.BlogSitemapPost{CategorySlug: "tech", PostSlug: "p2", PublishedAt: published},
		)
		assert.Equal(t, 1, strings.Count(body, "<loc>https://example.com/tech</loc>"))
	})

	t.Run("a post read without its edit date has its publication date", func(t *testing.T) {
		body := write(&domain.BlogSitemapPost{CategorySlug: "tech", PostSlug: "p1", PublishedAt: published})
		assert.Contains(t, body, "<loc>https://example.com/tech/p1</loc>\n    <lastmod>2026-10-01</lastmod>")
	})

	t.Run("a category whose page is an exact route keeps its posts and feed", func(t *testing.T) {
		body := write(
			&domain.BlogSitemapPost{CategorySlug: "track", PostSlug: "p1", PublishedAt: published},
			&domain.BlogSitemapPost{CategorySlug: "health", PostSlug: "p2", PublishedAt: published},
		)
		assert.NotContains(t, body, "<loc>https://example.com/track</loc>")
		assert.NotContains(t, body, "<loc>https://example.com/health</loc>")
		assert.Contains(t, body, "<loc>https://example.com/track/p1</loc>")
		assert.Contains(t, body, "<loc>https://example.com/track/feed.xml</loc>")
		assert.Contains(t, body, "<loc>https://example.com/health/p2</loc>")
		assert.Contains(t, body, "<loc>https://example.com/health/feed.xml</loc>")
		// Home, main feed, and each category's post and feed.
		assert.Equal(t, 6, strings.Count(body, "<loc>"))
	})

	t.Run("a category under a route that takes the subtree is left out with its posts", func(t *testing.T) {
		body := write(
			&domain.BlogSitemapPost{CategorySlug: "v", PostSlug: "p1", PublishedAt: published},
			&domain.BlogSitemapPost{CategorySlug: "apis", PostSlug: "p2", PublishedAt: published},
			&domain.BlogSitemapPost{CategorySlug: "tracking", PostSlug: "p3", PublishedAt: published},
		)
		assert.NotContains(t, body, "/v/")
		assert.NotContains(t, body, "/v<")
		assert.NotContains(t, body, "/apis")
		assert.Contains(t, body, "<loc>https://example.com/tracking/p3</loc>")
		// Home, main feed, p3 with the tracking page and feed.
		assert.Equal(t, 5, strings.Count(body, "<loc>"))
	})
}

func TestRootHandler_serveBlogHome(t *testing.T) {
	t.Run("successful rendering page 1", func(t *testing.T) {
		mockBlogService, _, _, workspace, handler := setupBlogHandlerTest(t)

		expectedHTML := "<html><body>Home Page</body></html>"
		mockBlogService.EXPECT().
			RenderHomePage(gomock.Any(), workspace.ID, 1, nil).
			Return(expectedHTML, nil)
		expectNoScheduledPost(mockBlogService)

		req := httptest.NewRequest("GET", "/", nil)
		req.Host = "example.com"
		w := httptest.NewRecorder()

		handler.serveBlogHome(w, req, workspace)

		assert.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, "text/html; charset=utf-8", w.Header().Get("Content-Type"))
		assert.Empty(t, w.Header().Get("Cache-Control"), "Cache-Control should not be set for normal responses")
		assert.Equal(t, "MISS", w.Header().Get("X-Cache"))
		assert.Equal(t, expectedHTML, w.Body.String())
	})

	t.Run("successful rendering page 2", func(t *testing.T) {
		mockBlogService, _, _, workspace, handler := setupBlogHandlerTest(t)

		expectedHTML := "<html><body>Home Page 2</body></html>"
		mockBlogService.EXPECT().
			RenderHomePage(gomock.Any(), workspace.ID, 2, nil).
			Return(expectedHTML, nil)
		expectNoScheduledPost(mockBlogService)

		req := httptest.NewRequest("GET", "/?page=2", nil)
		req.Host = "example.com"
		w := httptest.NewRecorder()

		handler.serveBlogHome(w, req, workspace)

		assert.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, expectedHTML, w.Body.String())
	})

	t.Run("invalid page parameter redirects", func(t *testing.T) {
		_, _, _, workspace, handler := setupBlogHandlerTest(t)

		req := httptest.NewRequest("GET", "/?page=invalid", nil)
		req.Host = "example.com"
		w := httptest.NewRecorder()

		handler.serveBlogHome(w, req, workspace)

		assert.Equal(t, http.StatusFound, w.Code)
		assert.Equal(t, "/", w.Header().Get("Location"))
	})

	t.Run("page=1 redirects to base URL", func(t *testing.T) {
		_, _, _, workspace, handler := setupBlogHandlerTest(t)

		req := httptest.NewRequest("GET", "/?page=1", nil)
		req.Host = "example.com"
		w := httptest.NewRecorder()

		handler.serveBlogHome(w, req, workspace)

		assert.Equal(t, http.StatusMovedPermanently, w.Code)
		assert.Equal(t, "/", w.Header().Get("Location"))
	})

	t.Run("cache hit", func(t *testing.T) {
		_, _, testCache, workspace, handler := setupBlogHandlerTest(t)

		cachedHTML := "<html><body>Cached</body></html>"
		cacheKey := "example.com:/?page=1"
		testCache.Set(cacheKey, cachedHTML, 5*time.Minute)

		req := httptest.NewRequest("GET", "/", nil)
		req.Host = "example.com"
		w := httptest.NewRecorder()

		handler.serveBlogHome(w, req, workspace)

		assert.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, "HIT", w.Header().Get("X-Cache"))
		assert.Equal(t, cachedHTML, w.Body.String())
	})

	t.Run("theme preview bypasses cache", func(t *testing.T) {
		mockBlogService, _, _, workspace, handler := setupBlogHandlerTest(t)

		expectedHTML := "<html><body>Preview</body></html>"
		themeVersion := 5
		mockBlogService.EXPECT().
			RenderHomePage(gomock.Any(), workspace.ID, 1, &themeVersion).
			Return(expectedHTML, nil)

		req := httptest.NewRequest("GET", "/?preview_theme_version=5", nil)
		req.Host = "example.com"
		w := httptest.NewRecorder()

		handler.serveBlogHome(w, req, workspace)

		assert.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, "BYPASS", w.Header().Get("X-Cache"))
		assert.Equal(t, "no-store, no-cache, must-revalidate", w.Header().Get("Cache-Control"))
		assert.Equal(t, expectedHTML, w.Body.String())
	})

	t.Run("BlogRenderError handling", func(t *testing.T) {
		testCases := []struct {
			name           string
			errorCode      string
			expectedStatus int
		}{
			{
				name:           "theme not found",
				errorCode:      domain.ErrCodeThemeNotFound,
				expectedStatus: http.StatusServiceUnavailable,
			},
			{
				name:           "theme not published",
				errorCode:      domain.ErrCodeThemeNotPublished,
				expectedStatus: http.StatusServiceUnavailable,
			},
			{
				name:           "post not found",
				errorCode:      domain.ErrCodePostNotFound,
				expectedStatus: http.StatusNotFound,
			},
			{
				name:           "category not found",
				errorCode:      domain.ErrCodeCategoryNotFound,
				expectedStatus: http.StatusNotFound,
			},
			{
				name:           "render failed",
				errorCode:      domain.ErrCodeRenderFailed,
				expectedStatus: http.StatusInternalServerError,
			},
			{
				name:           "invalid liquid syntax",
				errorCode:      domain.ErrCodeInvalidLiquidSyntax,
				expectedStatus: http.StatusInternalServerError,
			},
		}

		for _, tc := range testCases {
			t.Run(tc.name, func(t *testing.T) {
				mockBlogService, _, _, workspace, handler := setupBlogHandlerTest(t)

				blogErr := &domain.BlogRenderError{
					Code:    tc.errorCode,
					Message: "Test error",
				}
				mockBlogService.EXPECT().
					RenderHomePage(gomock.Any(), workspace.ID, 1, nil).
					Return("", blogErr)

				req := httptest.NewRequest("GET", "/", nil)
				req.Host = "example.com"
				w := httptest.NewRecorder()

				handler.serveBlogHome(w, req, workspace)

				assert.Equal(t, tc.expectedStatus, w.Code)
			})
		}
	})

	t.Run("unexpected error handling", func(t *testing.T) {
		mockBlogService, _, _, workspace, handler := setupBlogHandlerTest(t)

		mockBlogService.EXPECT().
			RenderHomePage(gomock.Any(), workspace.ID, 1, nil).
			Return("", assert.AnError)

		req := httptest.NewRequest("GET", "/", nil)
		req.Host = "example.com"
		w := httptest.NewRecorder()

		handler.serveBlogHome(w, req, workspace)

		assert.Equal(t, http.StatusInternalServerError, w.Code)
	})

	t.Run("negative page redirects", func(t *testing.T) {
		_, _, _, workspace, handler := setupBlogHandlerTest(t)

		req := httptest.NewRequest("GET", "/?page=-1", nil)
		req.Host = "example.com"
		w := httptest.NewRecorder()

		handler.serveBlogHome(w, req, workspace)

		assert.Equal(t, http.StatusFound, w.Code)
		assert.Equal(t, "/", w.Header().Get("Location"))
	})
}

func TestRootHandler_serveBlogCategory(t *testing.T) {
	t.Run("successful rendering", func(t *testing.T) {
		mockBlogService, _, _, workspace, handler := setupBlogHandlerTest(t)

		expectedHTML := "<html><body>Category Page</body></html>"
		mockBlogService.EXPECT().
			RenderCategoryPage(gomock.Any(), workspace.ID, "tech", 1, nil).
			Return(expectedHTML, nil)
		expectNoScheduledPost(mockBlogService)

		req := httptest.NewRequest("GET", "/tech", nil)
		req.Host = "example.com"
		w := httptest.NewRecorder()

		handler.serveBlogCategory(w, req, workspace, "tech")

		assert.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, "text/html; charset=utf-8", w.Header().Get("Content-Type"))
		assert.Equal(t, expectedHTML, w.Body.String())
	})

	t.Run("pagination page 2", func(t *testing.T) {
		mockBlogService, _, _, workspace, handler := setupBlogHandlerTest(t)

		expectedHTML := "<html><body>Category Page 2</body></html>"
		mockBlogService.EXPECT().
			RenderCategoryPage(gomock.Any(), workspace.ID, "tech", 2, nil).
			Return(expectedHTML, nil)
		expectNoScheduledPost(mockBlogService)

		req := httptest.NewRequest("GET", "/tech?page=2", nil)
		req.Host = "example.com"
		w := httptest.NewRecorder()

		handler.serveBlogCategory(w, req, workspace, "tech")

		assert.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, expectedHTML, w.Body.String())
	})

	t.Run("invalid page parameter redirects", func(t *testing.T) {
		_, _, _, workspace, handler := setupBlogHandlerTest(t)

		req := httptest.NewRequest("GET", "/tech?page=invalid", nil)
		req.Host = "example.com"
		w := httptest.NewRecorder()

		handler.serveBlogCategory(w, req, workspace, "tech")

		assert.Equal(t, http.StatusFound, w.Code)
		assert.Equal(t, "/tech", w.Header().Get("Location"))
	})

	t.Run("page=1 redirects", func(t *testing.T) {
		_, _, _, workspace, handler := setupBlogHandlerTest(t)

		req := httptest.NewRequest("GET", "/tech?page=1", nil)
		req.Host = "example.com"
		w := httptest.NewRecorder()

		handler.serveBlogCategory(w, req, workspace, "tech")

		assert.Equal(t, http.StatusMovedPermanently, w.Code)
		assert.Equal(t, "/tech", w.Header().Get("Location"))
	})

	t.Run("cache hit", func(t *testing.T) {
		_, _, testCache, workspace, handler := setupBlogHandlerTest(t)

		cachedHTML := "<html><body>Cached Category</body></html>"
		cacheKey := "example.com:/tech?page=1"
		testCache.Set(cacheKey, cachedHTML, 5*time.Minute)

		req := httptest.NewRequest("GET", "/tech", nil)
		req.Host = "example.com"
		w := httptest.NewRecorder()

		handler.serveBlogCategory(w, req, workspace, "tech")

		assert.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, "HIT", w.Header().Get("X-Cache"))
		assert.Equal(t, cachedHTML, w.Body.String())
	})

	t.Run("theme preview bypasses cache", func(t *testing.T) {
		mockBlogService, _, _, workspace, handler := setupBlogHandlerTest(t)

		expectedHTML := "<html><body>Preview Category</body></html>"
		themeVersion := 3
		mockBlogService.EXPECT().
			RenderCategoryPage(gomock.Any(), workspace.ID, "tech", 1, &themeVersion).
			Return(expectedHTML, nil)

		req := httptest.NewRequest("GET", "/tech?preview_theme_version=3", nil)
		req.Host = "example.com"
		w := httptest.NewRecorder()

		handler.serveBlogCategory(w, req, workspace, "tech")

		assert.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, "BYPASS", w.Header().Get("X-Cache"))
		assert.Equal(t, "no-store, no-cache, must-revalidate", w.Header().Get("Cache-Control"))
		assert.Equal(t, expectedHTML, w.Body.String())
	})

	t.Run("BlogRenderError handling", func(t *testing.T) {
		mockBlogService, _, _, workspace, handler := setupBlogHandlerTest(t)

		blogErr := &domain.BlogRenderError{
			Code:    domain.ErrCodeCategoryNotFound,
			Message: "Category not found",
		}
		mockBlogService.EXPECT().
			RenderCategoryPage(gomock.Any(), workspace.ID, "tech", 1, nil).
			Return("", blogErr)

		req := httptest.NewRequest("GET", "/tech", nil)
		req.Host = "example.com"
		w := httptest.NewRecorder()

		handler.serveBlogCategory(w, req, workspace, "tech")

		assert.Equal(t, http.StatusNotFound, w.Code)
	})

	t.Run("unexpected error handling", func(t *testing.T) {
		mockBlogService, _, _, workspace, handler := setupBlogHandlerTest(t)

		mockBlogService.EXPECT().
			RenderCategoryPage(gomock.Any(), workspace.ID, "tech", 1, nil).
			Return("", assert.AnError)

		req := httptest.NewRequest("GET", "/tech", nil)
		req.Host = "example.com"
		w := httptest.NewRecorder()

		handler.serveBlogCategory(w, req, workspace, "tech")

		assert.Equal(t, http.StatusInternalServerError, w.Code)
	})
}

func TestRootHandler_serveBlogPost(t *testing.T) {
	t.Run("successful rendering", func(t *testing.T) {
		mockBlogService, _, _, workspace, handler := setupBlogHandlerTest(t)

		now := time.Now().UTC()
		post := &domain.BlogPost{
			ID:          "post-1",
			CategoryID:  "cat-1",
			Slug:        "my-post",
			PublishedAt: &now,
			CreatedAt:   now,
			UpdatedAt:   now,
		}

		expectedHTML := "<html><body>Post Page</body></html>"
		mockBlogService.EXPECT().
			RenderPostPage(gomock.Any(), workspace.ID, "tech", "my-post", nil).
			Return(expectedHTML, nil)

		req := httptest.NewRequest("GET", "/tech/my-post", nil)
		req.Host = "example.com"
		w := httptest.NewRecorder()

		handler.serveBlogPost(w, req, workspace, post)

		assert.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, "text/html; charset=utf-8", w.Header().Get("Content-Type"))
		assert.Equal(t, expectedHTML, w.Body.String())
	})

	t.Run("cache hit", func(t *testing.T) {
		_, _, testCache, workspace, handler := setupBlogHandlerTest(t)

		now := time.Now().UTC()
		post := &domain.BlogPost{
			ID:          "post-1",
			CategoryID:  "cat-1",
			Slug:        "my-post",
			PublishedAt: &now,
			CreatedAt:   now,
			UpdatedAt:   now,
		}

		cachedHTML := "<html><body>Cached Post</body></html>"
		cacheKey := "example.com:/tech/my-post"
		testCache.Set(cacheKey, cachedHTML, 5*time.Minute)

		req := httptest.NewRequest("GET", "/tech/my-post", nil)
		req.Host = "example.com"
		w := httptest.NewRecorder()

		handler.serveBlogPost(w, req, workspace, post)

		assert.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, "HIT", w.Header().Get("X-Cache"))
		assert.Equal(t, cachedHTML, w.Body.String())
	})

	t.Run("theme preview bypasses cache", func(t *testing.T) {
		mockBlogService, _, _, workspace, handler := setupBlogHandlerTest(t)

		now := time.Now().UTC()
		post := &domain.BlogPost{
			ID:          "post-1",
			CategoryID:  "cat-1",
			Slug:        "my-post",
			PublishedAt: &now,
			CreatedAt:   now,
			UpdatedAt:   now,
		}

		expectedHTML := "<html><body>Preview Post</body></html>"
		themeVersion := 2
		mockBlogService.EXPECT().
			RenderPostPage(gomock.Any(), workspace.ID, "tech", "my-post", &themeVersion).
			Return(expectedHTML, nil)

		req := httptest.NewRequest("GET", "/tech/my-post?preview_theme_version=2", nil)
		req.Host = "example.com"
		w := httptest.NewRecorder()

		handler.serveBlogPost(w, req, workspace, post)

		assert.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, "BYPASS", w.Header().Get("X-Cache"))
		assert.Equal(t, expectedHTML, w.Body.String())
	})

	t.Run("invalid URL path calls 404", func(t *testing.T) {
		_, _, _, workspace, handler := setupBlogHandlerTest(t)

		now := time.Now().UTC()
		post := &domain.BlogPost{
			ID:          "post-1",
			CategoryID:  "cat-1",
			Slug:        "my-post",
			PublishedAt: &now,
			CreatedAt:   now,
			UpdatedAt:   now,
		}

		req := httptest.NewRequest("GET", "/invalid-path", nil)
		req.Host = "example.com"
		w := httptest.NewRecorder()

		handler.serveBlogPost(w, req, workspace, post)

		assert.Equal(t, http.StatusNotFound, w.Code)
	})

	t.Run("BlogRenderError handling", func(t *testing.T) {
		mockBlogService, _, _, workspace, handler := setupBlogHandlerTest(t)

		now := time.Now().UTC()
		post := &domain.BlogPost{
			ID:          "post-1",
			CategoryID:  "cat-1",
			Slug:        "my-post",
			PublishedAt: &now,
			CreatedAt:   now,
			UpdatedAt:   now,
		}

		blogErr := &domain.BlogRenderError{
			Code:    domain.ErrCodePostNotFound,
			Message: "Post not found",
		}
		mockBlogService.EXPECT().
			RenderPostPage(gomock.Any(), workspace.ID, "tech", "my-post", nil).
			Return("", blogErr)

		req := httptest.NewRequest("GET", "/tech/my-post", nil)
		req.Host = "example.com"
		w := httptest.NewRecorder()

		handler.serveBlogPost(w, req, workspace, post)

		assert.Equal(t, http.StatusNotFound, w.Code)
	})

	t.Run("unexpected error handling", func(t *testing.T) {
		mockBlogService, _, _, workspace, handler := setupBlogHandlerTest(t)

		now := time.Now().UTC()
		post := &domain.BlogPost{
			ID:          "post-1",
			CategoryID:  "cat-1",
			Slug:        "my-post",
			PublishedAt: &now,
			CreatedAt:   now,
			UpdatedAt:   now,
		}

		mockBlogService.EXPECT().
			RenderPostPage(gomock.Any(), workspace.ID, "tech", "my-post", nil).
			Return("", assert.AnError)

		req := httptest.NewRequest("GET", "/tech/my-post", nil)
		req.Host = "example.com"
		w := httptest.NewRecorder()

		handler.serveBlogPost(w, req, workspace, post)

		assert.Equal(t, http.StatusInternalServerError, w.Code)
	})
}

func TestRootHandler_serveBlog(t *testing.T) {
	t.Run("routing to robots.txt", func(t *testing.T) {
		_, _, _, workspace, handler := setupBlogHandlerTest(t)

		req := httptest.NewRequest("GET", "/robots.txt", nil)
		req.Host = "example.com"
		w := httptest.NewRecorder()

		handler.serveBlog(w, req, workspace)

		assert.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, "text/plain", w.Header().Get("Content-Type"))
		assert.Contains(t, w.Body.String(), "User-agent: *")
	})

	t.Run("routing to sitemap.xml", func(t *testing.T) {
		mockBlogService, _, _, workspace, handler := setupBlogHandlerTest(t)

		mockBlogService.EXPECT().ListPublicSitemapPosts(gomock.Any()).Return(nil, nil)
		expectNoScheduledPost(mockBlogService)

		req := httptest.NewRequest("GET", "/sitemap.xml", nil)
		req.Host = "example.com"
		w := httptest.NewRecorder()

		handler.serveBlog(w, req, workspace)

		assert.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, "application/xml", w.Header().Get("Content-Type"))
	})

	t.Run("routing to home page", func(t *testing.T) {
		mockBlogService, _, _, workspace, handler := setupBlogHandlerTest(t)

		mockBlogService.EXPECT().
			RenderHomePage(gomock.Any(), workspace.ID, 1, nil).
			Return("<html><body>Home</body></html>", nil)
		expectNoScheduledPost(mockBlogService)

		req := httptest.NewRequest("GET", "/", nil)
		req.Host = "example.com"
		w := httptest.NewRecorder()

		handler.serveBlog(w, req, workspace)

		assert.Equal(t, http.StatusOK, w.Code)
		assert.Contains(t, w.Body.String(), "Home")
	})

	t.Run("routing to category page", func(t *testing.T) {
		mockBlogService, _, _, workspace, handler := setupBlogHandlerTest(t)

		now := time.Now().UTC()
		category := &domain.BlogCategory{
			ID:   "cat-1",
			Slug: "tech",
			Settings: domain.BlogCategorySettings{
				Name: "Technology",
			},
			CreatedAt: now,
			UpdatedAt: now,
		}

		mockBlogService.EXPECT().
			GetPublicCategoryBySlug(gomock.Any(), "tech").
			Return(category, nil)

		mockBlogService.EXPECT().
			RenderCategoryPage(gomock.Any(), workspace.ID, "tech", 1, nil).
			Return("<html><body>Category</body></html>", nil)
		expectNoScheduledPost(mockBlogService)

		req := httptest.NewRequest("GET", "/tech", nil)
		req.Host = "example.com"
		w := httptest.NewRecorder()

		handler.serveBlog(w, req, workspace)

		assert.Equal(t, http.StatusOK, w.Code)
		assert.Contains(t, w.Body.String(), "Category")
	})

	t.Run("routing to post page", func(t *testing.T) {
		mockBlogService, _, _, workspace, handler := setupBlogHandlerTest(t)

		now := time.Now().UTC()
		post := &domain.BlogPost{
			ID:          "post-1",
			CategoryID:  "cat-1",
			Slug:        "my-post",
			PublishedAt: &now,
			CreatedAt:   now,
			UpdatedAt:   now,
		}

		mockBlogService.EXPECT().
			GetPublicPostByCategoryAndSlug(gomock.Any(), "tech", "my-post").
			Return(post, nil)

		mockBlogService.EXPECT().
			RenderPostPage(gomock.Any(), workspace.ID, "tech", "my-post", nil).
			Return("<html><body>Post</body></html>", nil)

		req := httptest.NewRequest("GET", "/tech/my-post", nil)
		req.Host = "example.com"
		w := httptest.NewRecorder()

		handler.serveBlog(w, req, workspace)

		assert.Equal(t, http.StatusOK, w.Code)
		assert.Contains(t, w.Body.String(), "Post")
	})

	t.Run("category not found returns 404", func(t *testing.T) {
		mockBlogService, _, _, workspace, handler := setupBlogHandlerTest(t)

		mockBlogService.EXPECT().
			GetPublicCategoryBySlug(gomock.Any(), "nonexistent").
			Return(nil, assert.AnError)

		req := httptest.NewRequest("GET", "/nonexistent", nil)
		req.Host = "example.com"
		w := httptest.NewRecorder()

		handler.serveBlog(w, req, workspace)

		assert.Equal(t, http.StatusNotFound, w.Code)
	})

	t.Run("post not found returns 404", func(t *testing.T) {
		mockBlogService, _, _, workspace, handler := setupBlogHandlerTest(t)

		mockBlogService.EXPECT().
			GetPublicPostByCategoryAndSlug(gomock.Any(), "tech", "nonexistent").
			Return(nil, assert.AnError)

		req := httptest.NewRequest("GET", "/tech/nonexistent", nil)
		req.Host = "example.com"
		w := httptest.NewRecorder()

		handler.serveBlog(w, req, workspace)

		assert.Equal(t, http.StatusNotFound, w.Code)
	})

	t.Run("invalid path returns 404", func(t *testing.T) {
		_, _, _, workspace, handler := setupBlogHandlerTest(t)

		req := httptest.NewRequest("GET", "/too/many/segments", nil)
		req.Host = "example.com"
		w := httptest.NewRecorder()

		handler.serveBlog(w, req, workspace)

		assert.Equal(t, http.StatusNotFound, w.Code)
	})

	t.Run("context has WorkspaceIDKey set", func(t *testing.T) {
		mockBlogService, _, _, workspace, handler := setupBlogHandlerTest(t)

		mockBlogService.EXPECT().
			RenderHomePage(gomock.Any(), workspace.ID, 1, nil).
			DoAndReturn(func(ctx context.Context, workspaceID string, page int, themeVersion *int) (string, error) {
				// Verify context has WorkspaceIDKey
				ctxWorkspaceID := ctx.Value(domain.WorkspaceIDKey)
				assert.Equal(t, workspace.ID, ctxWorkspaceID)
				return "<html><body>Home</body></html>", nil
			})
		expectNoScheduledPost(mockBlogService)

		req := httptest.NewRequest("GET", "/", nil)
		req.Host = "example.com"
		w := httptest.NewRecorder()

		handler.serveBlog(w, req, workspace)

		assert.Equal(t, http.StatusOK, w.Code)
	})
}

func TestRootHandler_handleBlogRenderError(t *testing.T) {
	testCases := []struct {
		name                string
		errorCode           string
		expectedStatus      int
		expectedBody        string
		expectedContentType string
	}{
		{
			name:                "theme not found",
			errorCode:           domain.ErrCodeThemeNotFound,
			expectedStatus:      http.StatusServiceUnavailable,
			expectedBody:        "Blog Temporarily Unavailable",
			expectedContentType: "text/html; charset=utf-8",
		},
		{
			name:                "theme not published",
			errorCode:           domain.ErrCodeThemeNotPublished,
			expectedStatus:      http.StatusServiceUnavailable,
			expectedBody:        "Blog Temporarily Unavailable",
			expectedContentType: "text/html; charset=utf-8",
		},
		{
			name:                "post not found",
			errorCode:           domain.ErrCodePostNotFound,
			expectedStatus:      http.StatusNotFound,
			expectedBody:        "404 Not Found",
			expectedContentType: "text/html; charset=utf-8",
		},
		{
			name:                "category not found",
			errorCode:           domain.ErrCodeCategoryNotFound,
			expectedStatus:      http.StatusNotFound,
			expectedBody:        "404 Not Found",
			expectedContentType: "text/html; charset=utf-8",
		},
		{
			name:                "render failed",
			errorCode:           domain.ErrCodeRenderFailed,
			expectedStatus:      http.StatusInternalServerError,
			expectedBody:        "Something Went Wrong",
			expectedContentType: "text/html; charset=utf-8",
		},
		{
			name:                "invalid liquid syntax",
			errorCode:           domain.ErrCodeInvalidLiquidSyntax,
			expectedStatus:      http.StatusInternalServerError,
			expectedBody:        "Something Went Wrong",
			expectedContentType: "text/html; charset=utf-8",
		},
		{
			name:                "unknown error code",
			errorCode:           "unknown_error",
			expectedStatus:      http.StatusInternalServerError,
			expectedBody:        "Internal Server Error",
			expectedContentType: "text/plain; charset=utf-8",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, _, _, handler := setupBlogHandlerTest(t)

			blogErr := &domain.BlogRenderError{
				Code:    tc.errorCode,
				Message: "Test error message",
				Details: nil,
			}

			req := httptest.NewRequest("GET", "/", nil)
			req.Host = "example.com"
			w := httptest.NewRecorder()

			handler.handleBlogRenderError(w, blogErr)

			assert.Equal(t, tc.expectedStatus, w.Code)
			assert.Equal(t, tc.expectedContentType, w.Header().Get("Content-Type"))
			body := w.Body.String()
			assert.Contains(t, body, tc.expectedBody)
		})
	}
}

func TestRootHandler_serveBlogFeed(t *testing.T) {
	now := time.Now().UTC()
	etag := `W/"abc123"`

	feedPayload := &domain.BlogFeed{
		Meta: domain.BlogFeedMeta{
			Title:     "Test Blog",
			SiteURL:   "https://example.com",
			FeedURL:   "https://example.com/feed.xml",
			SelfURL:   "https://example.com/feed.xml",
			Language:  "en",
			UpdatedAt: now,
			ETag:      etag,
		},
		Items: []domain.BlogFeedItem{
			{
				GUID:        "p1",
				Title:       "Hello",
				URL:         "https://example.com/tech/hello",
				ContentHTML: "<p>Hi</p>",
				Excerpt:     "hi",
				PublishedAt: now,
				UpdatedAt:   now,
			},
		},
	}

	t.Run("200 RSS with valid XML", func(t *testing.T) {
		mockBlogService, _, _, workspace, handler := setupBlogHandlerTest(t)

		mockBlogService.EXPECT().GetFeedFingerprint(gomock.Any(), workspace.ID, nil).Return(now, etag, nil)
		mockBlogService.EXPECT().BuildFeed(gomock.Any(), workspace.ID, nil).Return(feedPayload, nil)

		req := httptest.NewRequest("GET", "/feed.xml", nil)
		w := httptest.NewRecorder()
		handler.serveBlogFeed(w, req, workspace, nil, feedFormatRSS)

		assert.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, "application/rss+xml; charset=utf-8", w.Header().Get("Content-Type"))
		assert.Equal(t, etag, w.Header().Get("ETag"))
		assert.Contains(t, w.Body.String(), "<rss")
		assert.Contains(t, w.Body.String(), "<title>Test Blog</title>")
	})

	t.Run("200 JSON Feed", func(t *testing.T) {
		mockBlogService, _, _, workspace, handler := setupBlogHandlerTest(t)

		mockBlogService.EXPECT().GetFeedFingerprint(gomock.Any(), workspace.ID, nil).Return(now, etag, nil)
		mockBlogService.EXPECT().BuildFeed(gomock.Any(), workspace.ID, nil).Return(feedPayload, nil)

		req := httptest.NewRequest("GET", "/feed.json", nil)
		w := httptest.NewRecorder()
		handler.serveBlogFeed(w, req, workspace, nil, feedFormatJSON)

		assert.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, "application/feed+json; charset=utf-8", w.Header().Get("Content-Type"))
		assert.Contains(t, w.Body.String(), `"version"`)
	})

	t.Run("304 on matching ETag", func(t *testing.T) {
		mockBlogService, _, _, workspace, handler := setupBlogHandlerTest(t)

		mockBlogService.EXPECT().GetFeedFingerprint(gomock.Any(), workspace.ID, nil).Return(now, etag, nil)
		// BuildFeed must NOT be called on the 304 path.

		req := httptest.NewRequest("GET", "/feed.xml", nil)
		req.Header.Set("If-None-Match", etag)
		w := httptest.NewRecorder()
		handler.serveBlogFeed(w, req, workspace, nil, feedFormatRSS)

		assert.Equal(t, http.StatusNotModified, w.Code)
		assert.Equal(t, etag, w.Header().Get("ETag"))
		assert.NotEmpty(t, w.Header().Get("Last-Modified"))
		assert.Empty(t, w.Body.String())
	})

	t.Run("304 on If-Modified-Since", func(t *testing.T) {
		mockBlogService, _, _, workspace, handler := setupBlogHandlerTest(t)

		mockBlogService.EXPECT().GetFeedFingerprint(gomock.Any(), workspace.ID, nil).Return(now, etag, nil)

		req := httptest.NewRequest("GET", "/feed.xml", nil)
		req.Header.Set("If-Modified-Since", now.Add(time.Hour).UTC().Format(http.TimeFormat))
		w := httptest.NewRecorder()
		handler.serveBlogFeed(w, req, workspace, nil, feedFormatRSS)

		assert.Equal(t, http.StatusNotModified, w.Code)
	})

	t.Run("a stale ETag answers 200 even with a recent If-Modified-Since", func(t *testing.T) {
		// RFC 9110 §13.1.3: If-None-Match, when sent, decides alone.
		mockBlogService, _, _, workspace, handler := setupBlogHandlerTest(t)

		mockBlogService.EXPECT().GetFeedFingerprint(gomock.Any(), workspace.ID, nil).Return(now, etag, nil)
		mockBlogService.EXPECT().BuildFeed(gomock.Any(), workspace.ID, nil).Return(feedPayload, nil)

		req := httptest.NewRequest("GET", "/feed.xml", nil)
		req.Header.Set("If-None-Match", `W/"stale"`)
		req.Header.Set("If-Modified-Since", now.Add(time.Hour).UTC().Format(http.TimeFormat))
		w := httptest.NewRecorder()
		handler.serveBlogFeed(w, req, workspace, nil, feedFormatRSS)

		assert.Equal(t, http.StatusOK, w.Code)
		assert.Contains(t, w.Body.String(), "<rss")
	})

	t.Run("304 on a list naming the ETag, compared weakly, and on *", func(t *testing.T) {
		for _, match := range []string{`"other", "abc123"`, `"abc123"`, `*`} {
			mockBlogService, _, _, workspace, handler := setupBlogHandlerTest(t)
			mockBlogService.EXPECT().GetFeedFingerprint(gomock.Any(), workspace.ID, nil).Return(now, etag, nil)

			req := httptest.NewRequest("GET", "/feed.xml", nil)
			req.Header.Set("If-None-Match", match)
			w := httptest.NewRecorder()
			handler.serveBlogFeed(w, req, workspace, nil, feedFormatRSS)

			assert.Equal(t, http.StatusNotModified, w.Code, match)
		}
	})

	t.Run("405 on POST", func(t *testing.T) {
		_, _, _, workspace, handler := setupBlogHandlerTest(t)

		req := httptest.NewRequest("POST", "/feed.xml", nil)
		w := httptest.NewRecorder()
		handler.serveBlogFeed(w, req, workspace, nil, feedFormatRSS)

		assert.Equal(t, http.StatusMethodNotAllowed, w.Code)
		assert.Equal(t, "GET, HEAD", w.Header().Get("Allow"))
	})

	t.Run("HEAD returns headers but empty body", func(t *testing.T) {
		mockBlogService, _, _, workspace, handler := setupBlogHandlerTest(t)

		mockBlogService.EXPECT().GetFeedFingerprint(gomock.Any(), workspace.ID, nil).Return(now, etag, nil)
		mockBlogService.EXPECT().BuildFeed(gomock.Any(), workspace.ID, nil).Return(feedPayload, nil)

		req := httptest.NewRequest("HEAD", "/feed.xml", nil)
		w := httptest.NewRecorder()
		handler.serveBlogFeed(w, req, workspace, nil, feedFormatRSS)

		assert.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, etag, w.Header().Get("ETag"))
		assert.Empty(t, w.Body.String())
	})

	t.Run("per-category feed", func(t *testing.T) {
		mockBlogService, _, _, workspace, handler := setupBlogHandlerTest(t)
		slug := "tech"

		mockBlogService.EXPECT().GetFeedFingerprint(gomock.Any(), workspace.ID, &slug).Return(now, etag, nil)
		mockBlogService.EXPECT().BuildFeed(gomock.Any(), workspace.ID, &slug).Return(feedPayload, nil)

		req := httptest.NewRequest("GET", "/tech/feed.xml", nil)
		w := httptest.NewRecorder()
		handler.serveBlogFeed(w, req, workspace, &slug, feedFormatRSS)

		assert.Equal(t, http.StatusOK, w.Code)
	})

	t.Run("Cache-Control header set correctly", func(t *testing.T) {
		mockBlogService, _, _, workspace, handler := setupBlogHandlerTest(t)

		mockBlogService.EXPECT().GetFeedFingerprint(gomock.Any(), workspace.ID, nil).Return(now, etag, nil)
		mockBlogService.EXPECT().BuildFeed(gomock.Any(), workspace.ID, nil).Return(feedPayload, nil)

		req := httptest.NewRequest("GET", "/feed.xml", nil)
		w := httptest.NewRecorder()
		handler.serveBlogFeed(w, req, workspace, nil, feedFormatRSS)

		assert.Equal(t, "public, max-age=0, s-maxage=300, must-revalidate", w.Header().Get("Cache-Control"))
	})

	t.Run("gzip response when Accept-Encoding set", func(t *testing.T) {
		mockBlogService, _, _, workspace, handler := setupBlogHandlerTest(t)

		mockBlogService.EXPECT().GetFeedFingerprint(gomock.Any(), workspace.ID, nil).Return(now, etag, nil)
		mockBlogService.EXPECT().BuildFeed(gomock.Any(), workspace.ID, nil).Return(feedPayload, nil)

		req := httptest.NewRequest("GET", "/feed.xml", nil)
		req.Header.Set("Accept-Encoding", "gzip")
		w := httptest.NewRecorder()
		handler.serveBlogFeed(w, req, workspace, nil, feedFormatRSS)

		assert.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, "gzip", w.Header().Get("Content-Encoding"))
		assert.Equal(t, "Accept-Encoding", w.Header().Get("Vary"))

		// Decompress and verify valid XML
		gr, err := gzip.NewReader(w.Body)
		require.NoError(t, err, "response must be valid gzip")
		decompressed, err := io.ReadAll(gr)
		require.NoError(t, err)
		assert.Contains(t, string(decompressed), "<rss")
	})

	t.Run("identity response when gzip is explicitly refused", func(t *testing.T) {
		mockBlogService, _, _, workspace, handler := setupBlogHandlerTest(t)

		mockBlogService.EXPECT().GetFeedFingerprint(gomock.Any(), workspace.ID, nil).Return(now, etag, nil)
		mockBlogService.EXPECT().BuildFeed(gomock.Any(), workspace.ID, nil).Return(feedPayload, nil)

		req := httptest.NewRequest("GET", "/feed.xml", nil)
		req.Header.Set("Accept-Encoding", "gzip;q=0")
		w := httptest.NewRecorder()
		handler.serveBlogFeed(w, req, workspace, nil, feedFormatRSS)

		assert.Equal(t, http.StatusOK, w.Code)
		assert.Empty(t, w.Header().Get("Content-Encoding"))
		assert.Contains(t, w.Body.String(), "<rss")
	})

	t.Run("GetFeedFingerprint error returns 500", func(t *testing.T) {
		mockBlogService, _, _, workspace, handler := setupBlogHandlerTest(t)

		mockBlogService.EXPECT().GetFeedFingerprint(gomock.Any(), workspace.ID, nil).
			Return(time.Time{}, "", assert.AnError)

		req := httptest.NewRequest("GET", "/feed.xml", nil)
		w := httptest.NewRecorder()
		handler.serveBlogFeed(w, req, workspace, nil, feedFormatRSS)

		assert.Equal(t, http.StatusInternalServerError, w.Code)
	})
}

// ttlRecordingCache records the TTL of each entry it is given.
type ttlRecordingCache struct {
	cache.Cache
	ttls map[string]time.Duration
}

func (c *ttlRecordingCache) Set(key string, value interface{}, ttl time.Duration) {
	c.ttls[key] = ttl
	c.Cache.Set(key, value, ttl)
}

// The home, category and sitemap entries live no longer than until the next scheduled post
// goes live, and at least a second; without a scheduled post, domain.BlogCacheTTL.
func TestRootHandler_BlogCacheTTL(t *testing.T) {
	// Each page takes at least this long to build, so that an entry counted from the instant
	// before the build would outlive the publication by as much.
	const buildTime = 50 * time.Millisecond
	serve := func(t *testing.T, next func(now time.Time) (*time.Time, error)) map[string]time.Duration {
		t.Helper()
		ttls := map[string]time.Duration{}
		for _, path := range []string{"/", "/tech", "/sitemap.xml"} {
			mockBlogService, _, testCache, workspace, handler := setupBlogHandlerTest(t)
			recorder := &ttlRecordingCache{Cache: testCache, ttls: ttls}
			handler.cache = recorder
			var renderedAfter time.Time
			switch path {
			case "/":
				mockBlogService.EXPECT().RenderHomePage(gomock.Any(), workspace.ID, 1, nil).
					DoAndReturn(func(context.Context, string, int, *int) (string, error) {
						time.Sleep(buildTime)
						renderedAfter = time.Now().UTC()
						return "<html></html>", nil
					})
			case "/tech":
				mockBlogService.EXPECT().GetPublicCategoryBySlug(gomock.Any(), "tech").Return(&domain.BlogCategory{Slug: "tech"}, nil)
				mockBlogService.EXPECT().RenderCategoryPage(gomock.Any(), workspace.ID, "tech", 1, nil).
					DoAndReturn(func(context.Context, string, string, int, *int) (string, error) {
						time.Sleep(buildTime)
						renderedAfter = time.Now().UTC()
						return "<html></html>", nil
					})
			case "/sitemap.xml":
				mockBlogService.EXPECT().ListPublicSitemapPosts(gomock.Any()).
					DoAndReturn(func(context.Context) ([]*domain.BlogSitemapPost, error) {
						time.Sleep(buildTime)
						renderedAfter = time.Now().UTC()
						return nil, nil
					})
			}
			mockBlogService.EXPECT().NextScheduledPublishAt(gomock.Any(), gomock.Any()).
				DoAndReturn(func(ctx context.Context, now time.Time) (*time.Time, error) {
					assert.Equal(t, workspace.ID, ctx.Value(domain.WorkspaceIDKey), path)
					assert.False(t, now.After(renderedAfter), "%s: the instant is taken before the page is built", path)
					return next(now)
				})

			req := httptest.NewRequest("GET", path, nil)
			req.Host = "example.com"
			w := httptest.NewRecorder()
			handler.serveBlog(w, req, workspace)
			require.Equal(t, http.StatusOK, w.Code, path)
		}
		return ttls
	}
	keys := []string{"example.com:/?page=1", "example.com:/tech?page=1", "sitemap:test-workspace-id:example.com"}

	t.Run("a post due in 30 s bounds the entries to what is left of the 30 s once the page is built", func(t *testing.T) {
		ttls := serve(t, func(now time.Time) (*time.Time, error) {
			at := now.Add(30 * time.Second)
			return &at, nil
		})
		for _, key := range keys {
			assert.LessOrEqual(t, ttls[key], 30*time.Second-buildTime, key)
			assert.Greater(t, ttls[key], 25*time.Second, key)
		}
	})

	t.Run("a post due after the cache's TTL leaves it as it is", func(t *testing.T) {
		ttls := serve(t, func(now time.Time) (*time.Time, error) {
			at := now.Add(time.Hour)
			return &at, nil
		})
		for _, key := range keys {
			assert.Equal(t, domain.BlogCacheTTL, ttls[key], key)
		}
	})

	t.Run("no scheduled post leaves the cache's TTL", func(t *testing.T) {
		ttls := serve(t, func(time.Time) (*time.Time, error) { return nil, nil })
		for _, key := range keys {
			assert.Equal(t, domain.BlogCacheTTL, ttls[key], key)
		}
	})

	t.Run("a post already due keeps the entry a second", func(t *testing.T) {
		ttls := serve(t, func(now time.Time) (*time.Time, error) {
			at := now.Add(-time.Second)
			return &at, nil
		})
		for _, key := range keys {
			assert.Equal(t, time.Second, ttls[key], key)
		}
	})

	t.Run("a failed read leaves the page out of the cache", func(t *testing.T) {
		ttls := serve(t, func(time.Time) (*time.Time, error) { return nil, assert.AnError })
		assert.Empty(t, ttls)
	})
}

// consoleAssetsFixture is a console build in miniature: a hashed chunk with its
// precompressed sibling, a stylesheet without one, an index.html with one, a
// plain static file, a directory under /assets/, a directory outside it, and a
// chunk whose ".gz" is a directory rather than a file.
type consoleAssetsFixture struct {
	consoleDir string
	files      map[string][]byte // path under consoleDir -> original bytes
}

func gzipFixtureBytes(t *testing.T, data []byte) []byte {
	t.Helper()
	var buf strings.Builder
	zw, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	require.NoError(t, err)
	_, err = zw.Write(data)
	require.NoError(t, err)
	require.NoError(t, zw.Close())
	return []byte(buf.String())
}

func newConsoleAssetsFixture(t *testing.T) consoleAssetsFixture {
	t.Helper()
	// The console sits one level down so a traversal that escaped it would
	// reach secret.txt, which the traversal test looks for in every body.
	root := t.TempDir()
	consoleDir := filepath.Join(root, "console")
	require.NoError(t, os.WriteFile(filepath.Join(root, "secret.txt"), []byte("outside-the-console-dir"), 0o644))

	f := consoleAssetsFixture{
		consoleDir: consoleDir,
		files: map[string][]byte{
			"index.html":         []byte("<!doctype html><html><body>" + strings.Repeat("console index ", 200) + "</body></html>"),
			"assets/app-abc.js":  []byte(strings.Repeat("export const answer = 42;\n", 200)),
			"assets/plain.css":   []byte(strings.Repeat("body { margin: 0; }\n", 100)),
			"assets/dirgz-1.js":  []byte(strings.Repeat("console.log('dir gz');\n", 100)),
			"assets/sub/deep.js": []byte("export {}\n"),
			"fonts/inter.woff2":  []byte("not really a font"),
			// A legal name on Linux, a path on Windows: refused everywhere.
			`assets/back\slash.js`: []byte("backslash-file"),
			// The four bytes of an ICO header: its type comes from the host's
			// MIME table when it maps .ico, and is sniffed otherwise, as before.
			"favicon.ico": append([]byte{0x00, 0x00, 0x01, 0x00}, make([]byte, 60)...),
		},
	}
	for name, data := range f.files {
		full := filepath.Join(consoleDir, filepath.FromSlash(name))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
		require.NoError(t, os.WriteFile(full, data, 0o644))
	}
	for _, name := range []string{"index.html", "assets/app-abc.js"} {
		full := filepath.Join(consoleDir, filepath.FromSlash(name))
		require.NoError(t, os.WriteFile(full+".gz", gzipFixtureBytes(t, f.files[name]), 0o644))
	}
	require.NoError(t, os.MkdirAll(filepath.Join(consoleDir, "assets", "dirgz-1.js.gz"), 0o755))
	return f
}

func newConsoleTestHandler(consoleDir string) *RootHandler {
	isInstalled := true
	return NewRootHandler(
		consoleDir,
		"notification_center_test",
		logger.NewLogger(),
		"https://api.example.com",
		"1.0",
		"root@example.com",
		&isInstalled,
		false,
		"",
		0,
		"off",
		nil,          // workspaceRepo
		nil,          // blogService
		nil,          // cache
		nil,          // oidcEnabled
		"",           // oidcButtonLabel
		false,        // webhookAllowPrivateHosts
		false, false, // mcpEnabled, isDemo
	)
}

func serveConsoleRequest(h *RootHandler, target string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, target, nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rr := httptest.NewRecorder()
	h.Handle(rr, req)
	return rr
}

// decodedBody returns the body as the browser would see it: gunzipped when the
// response says it is gzip-encoded.
func decodedBody(t *testing.T, rr *httptest.ResponseRecorder) []byte {
	t.Helper()
	if rr.Header().Get("Content-Encoding") != "gzip" {
		return rr.Body.Bytes()
	}
	zr, err := gzip.NewReader(strings.NewReader(rr.Body.String()))
	require.NoError(t, err)
	out, err := io.ReadAll(zr)
	require.NoError(t, err)
	return out
}

func varyHas(h http.Header, token string) bool {
	for _, v := range h.Values("Vary") {
		for _, part := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(part), token) {
				return true
			}
		}
	}
	return false
}

func TestRootHandler_ServeConsoleAssets(t *testing.T) {
	f := newConsoleAssetsFixture(t)
	h := newConsoleTestHandler(f.consoleDir)

	const immutable = "public, max-age=31536000, immutable"

	type pathCase struct {
		path         string
		file         string // file under consoleDir whose bytes are served
		hasGz        bool
		cacheControl string
	}
	paths := []pathCase{
		{path: "/console/assets/app-abc.js", file: "assets/app-abc.js", hasGz: true, cacheControl: immutable},
		{path: "/console/assets/plain.css", file: "assets/plain.css", hasGz: false, cacheControl: immutable},
		{path: "/console/", file: "index.html", hasGz: true, cacheControl: "no-cache"},
		{path: "/console", file: "index.html", hasGz: true, cacheControl: "no-cache"},
		{path: "/console/broadcasts", file: "index.html", hasGz: true, cacheControl: "no-cache"},
		{path: "/console/favicon.ico", file: "favicon.ico", hasGz: false, cacheControl: ""},
		// A directory outside /assets/ is never listed: the SPA answers it.
		{path: "/console/fonts/", file: "index.html", hasGz: true, cacheControl: "no-cache"},
		// A ".gz" that is a directory is not a compressed variant.
		{path: "/console/assets/dirgz-1.js", file: "assets/dirgz-1.js", hasGz: false, cacheControl: immutable},
	}
	encodings := []struct {
		header string
		gzip   bool
	}{
		{header: "", gzip: false},
		{header: "gzip", gzip: true},
		{header: "gzip;q=0", gzip: false},
		{header: "br", gzip: false},
		{header: "gzip, br", gzip: true},
	}

	for _, p := range paths {
		for _, enc := range encodings {
			t.Run(p.path+" accept="+enc.header, func(t *testing.T) {
				headers := map[string]string{}
				if enc.header != "" {
					headers["Accept-Encoding"] = enc.header
				}
				rr := serveConsoleRequest(h, p.path, headers)
				original := f.files[p.file]

				require.Equal(t, http.StatusOK, rr.Code)
				wantGzip := p.hasGz && enc.gzip
				if wantGzip {
					assert.Equal(t, "gzip", rr.Header().Get("Content-Encoding"))
					// A byte range of the compressed body must never be spliced
					// into a client's identity buffer, so none is advertised.
					assert.Empty(t, rr.Header().Get("Accept-Ranges"))
				} else {
					assert.Empty(t, rr.Header().Get("Content-Encoding"))
				}
				assert.Equal(t, p.cacheControl, rr.Header().Get("Cache-Control"))

				wantType := mime.TypeByExtension(filepath.Ext(p.file))
				if wantType == "" {
					wantType = http.DetectContentType(original)
				}
				assert.Equal(t, wantType, rr.Header().Get("Content-Type"))
				assert.Equal(t, strconv.Itoa(rr.Body.Len()), rr.Header().Get("Content-Length"))
				assert.Equal(t, p.hasGz, varyHas(rr.Header(), "Accept-Encoding"))
				assert.Equal(t, original, decodedBody(t, rr))
				// The framing headers stay on every console response.
				assert.Equal(t, "DENY", rr.Header().Get("X-Frame-Options"))
			})
		}
	}

	t.Run("a range request on the compressed variant gets the whole body", func(t *testing.T) {
		rr := serveConsoleRequest(h, "/console/assets/app-abc.js", map[string]string{
			"Accept-Encoding": "gzip",
			"Range":           "bytes=0-9",
		})
		require.Equal(t, http.StatusOK, rr.Code)
		assert.Equal(t, "gzip", rr.Header().Get("Content-Encoding"))
		assert.Equal(t, f.files["assets/app-abc.js"], decodedBody(t, rr))
	})

	t.Run("CORS Vary is kept beside Accept-Encoding", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/console/assets/app-abc.js", nil)
		req.Header.Set("Accept-Encoding", "gzip")
		rr := httptest.NewRecorder()
		rr.Header().Add("Vary", "Origin")
		h.Handle(rr, req)
		assert.True(t, varyHas(rr.Header(), "Origin"))
		assert.True(t, varyHas(rr.Header(), "Accept-Encoding"))
	})
}

func TestRootHandler_ServeConsoleMissingAssets(t *testing.T) {
	f := newConsoleAssetsFixture(t)
	h := newConsoleTestHandler(f.consoleDir)

	// A stale chunk after a deploy must fail fast rather than come back as the
	// SPA's HTML under a .js URL, which a proxy could then keep for a year.
	for _, path := range []string{
		"/console/assets/missing-123.js",
		"/console/assets/sub/",
		"/console/assets/sub",
		"/console/assets/",
		"/console/assets",
		"/console/assets/dirgz-1.js.gz",
	} {
		for _, accept := range []string{"", "gzip"} {
			t.Run(path+" accept="+accept, func(t *testing.T) {
				rr := serveConsoleRequest(h, path, map[string]string{"Accept-Encoding": accept})
				assert.Equal(t, http.StatusNotFound, rr.Code)
				assert.Equal(t, "no-store", rr.Header().Get("Cache-Control"))
				assert.NotContains(t, rr.Body.String(), "console index")
				assert.NotContains(t, rr.Body.String(), "deep.js")
				assert.Empty(t, rr.Header().Get("Content-Encoding"))
			})
		}
	}
}

func TestRootHandler_ServeConsoleETags(t *testing.T) {
	f := newConsoleAssetsFixture(t)
	h := newConsoleTestHandler(f.consoleDir)

	for _, path := range []string{"/console/assets/app-abc.js", "/console/"} {
		t.Run(path, func(t *testing.T) {
			gz := serveConsoleRequest(h, path, map[string]string{"Accept-Encoding": "gzip"})
			raw := serveConsoleRequest(h, path, nil)
			gzETag, rawETag := gz.Header().Get("ETag"), raw.Header().Get("ETag")
			require.NotEmpty(t, gzETag)
			require.NotEmpty(t, rawETag)
			assert.NotEqual(t, gzETag, rawETag)

			// Each variant revalidates against its own tag.
			rr := serveConsoleRequest(h, path, map[string]string{"Accept-Encoding": "gzip", "If-None-Match": gzETag})
			assert.Equal(t, http.StatusNotModified, rr.Code)
			assert.Empty(t, rr.Body.Bytes())
			assert.True(t, varyHas(rr.Header(), "Accept-Encoding"))

			rr = serveConsoleRequest(h, path, map[string]string{"If-None-Match": rawETag})
			assert.Equal(t, http.StatusNotModified, rr.Code)

			// A cache holding the compressed body must not be told it is the
			// identity one, nor the other way round.
			rr = serveConsoleRequest(h, path, map[string]string{"If-None-Match": gzETag})
			assert.Equal(t, http.StatusOK, rr.Code)
			assert.Equal(t, f.files[map[string]string{"/console/assets/app-abc.js": "assets/app-abc.js", "/console/": "index.html"}[path]], decodedBody(t, rr))

			rr = serveConsoleRequest(h, path, map[string]string{"Accept-Encoding": "gzip", "If-None-Match": rawETag})
			assert.Equal(t, http.StatusOK, rr.Code)
			assert.Equal(t, "gzip", rr.Header().Get("Content-Encoding"))
		})
	}
}

func TestRootHandler_ServeConsoleTraversal(t *testing.T) {
	f := newConsoleAssetsFixture(t)
	h := newConsoleTestHandler(f.consoleDir)

	// Given straight to the handler. Through the mux, Go redirects the literal
	// ".." forms to the cleaned path, but the encoded ones reach the handler
	// decoded: TestRootHandler_ServeConsoleTraversalThroughRoutes sends those.
	for _, target := range []string{
		"/console/../secret.txt",
		"/console/assets/../../secret.txt",
		"/console/assets/..%2f..%2fsecret.txt",
		"/console/assets/..%2F..%2F..%2Fsecret.txt",
		"/console/assets/../../etc/passwd",
		"/console/assets/..%2f..%2f..%2f..%2fetc%2fpasswd",
		"/console/assets/../../../../../../etc/passwd",
		"/console/assets/..\\..\\secret.txt",
	} {
		for _, accept := range []string{"", "gzip"} {
			t.Run(target+" accept="+accept, func(t *testing.T) {
				rr := serveConsoleRequest(h, target, map[string]string{"Accept-Encoding": accept})
				body := string(decodedBody(t, rr))
				assert.NotContains(t, body, "outside-the-console-dir")
				assert.NotContains(t, body, "root:")
				// Whatever answers is the console's own index or a 404.
				if rr.Code == http.StatusOK {
					assert.Equal(t, string(f.files["index.html"]), body)
				} else {
					assert.Equal(t, http.StatusNotFound, rr.Code)
				}
			})
		}
	}
}

func TestConsoleRelPath(t *testing.T) {
	for _, tc := range []struct {
		cleaned string
		rel     string
		ok      bool
	}{
		{"/", ".", true},
		{"/index.html", "index.html", true},
		{"/assets/app-abc.js", filepath.FromSlash("assets/app-abc.js"), true},
		// On Windows a backslash is a separator that path.Clean does not see,
		// and a colon names a drive or a stream: neither is in a build's names.
		{`/assets/..\..\..\.env`, "", false},
		{`/assets/back\slash.js`, "", false},
		{"/assets/c:secret", "", false},
		{"/assets/\x00.js", "", false},
	} {
		t.Run(tc.cleaned, func(t *testing.T) {
			rel, ok := consoleRelPath(tc.cleaned)
			assert.Equal(t, tc.ok, ok)
			assert.Equal(t, tc.rel, rel)
		})
	}
}

func TestRootHandler_ServeConsoleRefusesBackslashNames(t *testing.T) {
	f := newConsoleAssetsFixture(t)
	h := newConsoleTestHandler(f.consoleDir)

	for _, target := range []string{"/console/assets/back%5cslash.js", "/console/assets/back%5Cslash.js"} {
		rr := serveConsoleRequest(h, target, nil)
		assert.Equal(t, http.StatusNotFound, rr.Code, target)
		assert.NotContains(t, rr.Body.String(), "backslash-file", target)
	}
}

func TestRootHandler_ServeConsoleTraversalThroughRoutes(t *testing.T) {
	f := newConsoleAssetsFixture(t)
	h := newConsoleTestHandler(f.consoleDir)
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)

	for _, target := range []string{
		"/console/assets/..%2f..%2fsecret.txt",
		"/console/assets/..%2F..%2F..%2Fsecret.txt",
		"/console/assets/..%5c..%5csecret.txt",
		"/console/..%2fsecret.txt",
		"/console/assets/..%2f..%2f..%2f..%2fetc%2fpasswd",
	} {
		for _, accept := range []string{"", "gzip"} {
			t.Run(target+" accept="+accept, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodGet, target, nil)
				req.Header.Set("Accept-Encoding", accept)
				rr := httptest.NewRecorder()
				mux.ServeHTTP(rr, req)
				body := string(decodedBody(t, rr))
				assert.NotContains(t, body, "outside-the-console-dir")
				assert.NotContains(t, body, "root:")
				if rr.Code == http.StatusOK {
					assert.Equal(t, string(f.files["index.html"]), body)
				} else {
					assert.Equal(t, http.StatusNotFound, rr.Code)
				}
			})
		}
	}
}

func TestRootHandler_ServeConsoleIgnoresStaleGzip(t *testing.T) {
	f := newConsoleAssetsFixture(t)
	h := newConsoleTestHandler(f.consoleDir)

	// An operator edits index.html after the build: its .gz is now older and
	// would serve the previous page to every browser that accepts gzip.
	edited := []byte("<!doctype html><html><body>" + strings.Repeat("edited index ", 200) + "</body></html>")
	index := filepath.Join(f.consoleDir, "index.html")
	require.NoError(t, os.WriteFile(index, edited, 0o644))
	built := time.Now().Add(-time.Hour)
	require.NoError(t, os.Chtimes(index+".gz", built, built))

	rr := serveConsoleRequest(h, "/console/", map[string]string{"Accept-Encoding": "gzip"})
	assert.Equal(t, http.StatusOK, rr.Code)
	assert.Empty(t, rr.Header().Get("Content-Encoding"))
	assert.Equal(t, edited, decodedBody(t, rr))

	// A .gz dated exactly like its file, as a copy that keeps only whole
	// seconds often leaves them, is still used.
	chunk := filepath.Join(f.consoleDir, "assets", "app-abc.js")
	same := time.Now().Truncate(time.Second)
	require.NoError(t, os.Chtimes(chunk, same, same))
	require.NoError(t, os.Chtimes(chunk+".gz", same, same))
	rr = serveConsoleRequest(h, "/console/assets/app-abc.js", map[string]string{"Accept-Encoding": "gzip"})
	assert.Equal(t, "gzip", rr.Header().Get("Content-Encoding"))
	assert.Equal(t, f.files["assets/app-abc.js"], decodedBody(t, rr))
}

func TestRootHandler_ServeConsoleKeepsSymlinksInside(t *testing.T) {
	f := newConsoleAssetsFixture(t)
	h := newConsoleTestHandler(f.consoleDir)
	secret := filepath.Join(filepath.Dir(f.consoleDir), "secret.txt")

	links := map[string]string{
		"assets/rel-out.js": filepath.Join("..", "..", "secret.txt"),
		"assets/abs-out.js": secret,
		"up":                "..",
		// Inside the folder, but absolute: refused like any absolute link.
		"assets/abs-in.js": filepath.Join(f.consoleDir, "assets", "app-abc.js"),
		// Inside the folder, relative: served.
		"assets/rel-in.js": "app-abc.js",
	}
	for name, target := range links {
		if err := os.Symlink(target, filepath.Join(f.consoleDir, filepath.FromSlash(name))); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	}

	for _, target := range []string{
		"/console/assets/rel-out.js",
		"/console/assets/abs-out.js",
		"/console/up/secret.txt",
		"/console/assets/abs-in.js",
	} {
		for _, accept := range []string{"", "gzip"} {
			t.Run(target+" accept="+accept, func(t *testing.T) {
				rr := serveConsoleRequest(h, target, map[string]string{"Accept-Encoding": accept})
				body := string(decodedBody(t, rr))
				assert.NotContains(t, body, "outside-the-console-dir")
				if rr.Code == http.StatusOK {
					assert.Equal(t, string(f.files["index.html"]), body)
				} else {
					assert.Equal(t, http.StatusNotFound, rr.Code)
				}
			})
		}
	}

	rr := serveConsoleRequest(h, "/console/assets/rel-in.js", nil)
	assert.Equal(t, http.StatusOK, rr.Code)
	assert.Equal(t, f.files["assets/app-abc.js"], rr.Body.Bytes())
}

func TestRootHandler_ServeConsoleWithoutFolderServesNothing(t *testing.T) {
	// The working directory holds a console of its own: an empty consoleDir
	// must not be read as this one.
	cwd := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "index.html"), []byte("working-directory index"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(cwd, "assets"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "assets", "x.js"), []byte("working-directory asset"), 0o644))
	t.Chdir(cwd)

	h := newConsoleTestHandler("")
	for _, target := range []string{"/console/", "/console/index.html", "/console/assets/x.js"} {
		rr := serveConsoleRequest(h, target, nil)
		assert.Equal(t, http.StatusNotFound, rr.Code, target)
		assert.NotContains(t, rr.Body.String(), "working-directory", target)
	}
}
