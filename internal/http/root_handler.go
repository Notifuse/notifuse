package http

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Notifuse/notifuse/internal/blogfeed"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/pkg/branding"
	"github.com/Notifuse/notifuse/pkg/cache"
	"github.com/Notifuse/notifuse/pkg/logger"
)

type RootHandler struct {
	consoleDir            string
	notificationCenterDir string
	logger                logger.Logger
	apiEndpoint           string
	version               string
	rootEmail             string
	isInstalledPtr        *bool // Pointer to installation status that updates dynamically
	smtpBridgeEnabled     bool
	smtpBridgeDomain      string
	smtpBridgePort        int
	smtpBridgeTLSMode     string // "off", "starttls", or "implicit"
	workspaceRepo         domain.WorkspaceRepository
	blogService           domain.BlogService
	cache                 cache.Cache
	// oidcEnabled is asked on every /config.js request rather than snapshotted at
	// construction, and it is wired to OIDCService.IsEnabled — the same function
	// /api/user.oidc.start consults. Two reads of one function, so the button the console
	// paints and the endpoint it leads to cannot disagree.
	//
	// A predicate rather than a bool because the answer moves at runtime: config.OIDC is
	// resolved once at boot, but IsEnabled also asks the licence, and a key pasted into
	// the console takes effect immediately. A bool here would hide the button an operator
	// had just paid for until somebody restarted the process.
	//
	// nil means disabled. Every caller that has an OIDC service passes its IsEnabled.
	oidcEnabled     func() bool
	oidcButtonLabel string
	// webhookAllowPrivateHosts is WEBHOOK_DELIVERY_ALLOW_PRIVATE_HOSTS. The console
	// reads it to decide whether a webhook node aimed at a private address is an
	// error to show and a save to block. The server enforces the setting itself, on
	// save and at dial time, whatever the console shows.
	webhookAllowPrivateHosts bool
	// mcpEnabled is MCP_ENABLED and isDemo the demo flag: /mcp answers only when
	// the first is on and the second off, and the console's MCP tab says so.
	mcpEnabled bool
	isDemo     bool
	// branding answers the identity to show, on every request; see SetBranding.
	branding func() branding.Resolved
}

// NewRootHandler creates a root handler that serves both console and notification center static files
func NewRootHandler(
	consoleDir string,
	notificationCenterDir string,
	logger logger.Logger,
	apiEndpoint string,
	version string,
	rootEmail string,
	isInstalledPtr *bool,
	smtpBridgeEnabled bool,
	smtpBridgeDomain string,
	smtpBridgePort int,
	smtpBridgeTLSMode string,
	workspaceRepo domain.WorkspaceRepository,
	blogService domain.BlogService,
	cache cache.Cache,
	oidcEnabled func() bool,
	oidcButtonLabel string,
	webhookAllowPrivateHosts bool,
	mcpEnabled bool,
	isDemo bool,
) *RootHandler {
	return &RootHandler{
		consoleDir:               consoleDir,
		notificationCenterDir:    notificationCenterDir,
		logger:                   logger,
		apiEndpoint:              apiEndpoint,
		version:                  version,
		rootEmail:                rootEmail,
		isInstalledPtr:           isInstalledPtr,
		smtpBridgeEnabled:        smtpBridgeEnabled,
		smtpBridgeDomain:         smtpBridgeDomain,
		smtpBridgePort:           smtpBridgePort,
		smtpBridgeTLSMode:        smtpBridgeTLSMode,
		workspaceRepo:            workspaceRepo,
		blogService:              blogService,
		cache:                    cache,
		oidcEnabled:              oidcEnabled,
		oidcButtonLabel:          oidcButtonLabel,
		webhookAllowPrivateHosts: webhookAllowPrivateHosts,
		mcpEnabled:               mcpEnabled,
		isDemo:                   isDemo,
	}
}

func (h *RootHandler) Handle(w http.ResponseWriter, r *http.Request) {
	// 1. Handle /config.js
	if r.URL.Path == "/config.js" {
		h.serveConfigJS(w, r)
		return
	}

	// 2. Handle /console/* - serve console SPA
	if strings.HasPrefix(r.URL.Path, "/console") {
		h.serveConsole(w, r)
		return
	}

	// 3. Handle /notification-center/*
	if strings.HasPrefix(r.URL.Path, "/notification-center") || strings.Contains(r.Header.Get("Referer"), "/notification-center") {
		h.serveNotificationCenter(w, r)
		return
	}

	// 4. Handle /api/*
	if strings.HasPrefix(r.URL.Path, "/api") {
		// Default API root response
		if r.URL.Path == "/api" || r.URL.Path == "/api/" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{
				"status": "api running",
			})
		}
		// Other API routes handled by other handlers
		return
	}

	// 5. Check if this is a custom domain for a workspace with blog enabled
	host := hostWithoutPort(r.Host)

	workspace := h.detectWorkspaceByHost(r.Context(), host)
	if workspace != nil && workspace.Settings.BlogEnabled && h.blogService != nil {
		h.serveBlog(w, r, workspace)
		return
	}

	// 6. ROOT PATH LOGIC: Default behavior is to redirect to console
	http.Redirect(w, r, "/console", http.StatusTemporaryRedirect)
}

// serveConfigJS generates and serves the config.js file with environment variables
func (h *RootHandler) serveConfigJS(w http.ResponseWriter, r *http.Request) {
	if !allowGetHead(w, r) {
		return
	}
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate, max-age=0")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("Expires", "0")
	// Prevent 304 responses by removing ETag and setting a dynamic Last-Modified
	w.Header().Del("ETag")
	w.Header().Del("Last-Modified")

	isInstalledStr := "false"
	if h.isInstalledPtr != nil && *h.isInstalledPtr {
		isInstalledStr = "true"
	}

	// Serialize timezones to JSON
	timezonesJSON, err := json.Marshal(domain.Timezones)
	if err != nil {
		h.logger.WithField("error", err).Error("Failed to marshal timezones")
		timezonesJSON = []byte("[]")
	}

	smtpBridgeEnabledStr := "false"
	if h.smtpBridgeEnabled {
		smtpBridgeEnabledStr = "true"
	}

	oidcEnabledStr := "false"
	if h.oidcEnabled != nil && h.oidcEnabled() {
		oidcEnabledStr = "true"
	}
	// Only flags reach the browser — NEVER the client_id, issuer, or secret. The
	// label is operator text; %q escapes the JS-string literal, and the SPA must
	// render it as React text content (never dangerouslySetInnerHTML).
	oidcButtonLabel := h.oidcButtonLabel
	if oidcButtonLabel == "" {
		oidcButtonLabel = "Sign in with SSO"
	}

	// Only the flag: which hosts it would allow, and why, stay on the server.
	webhookAllowPrivateHostsStr := "false"
	if h.webhookAllowPrivateHosts {
		webhookAllowPrivateHostsStr = "true"
	}

	// The MCP tab shows the URL clients connect to and, when the OAuth
	// authorization server cannot run on this API_ENDPOINT, why. Both come from
	// the canonical endpoint /mcp and /oauth/* use, so the tab and the server
	// agree. An API_ENDPOINT that does not parse leaves the URL empty.
	// MCP_DISABLED_REASON says why MCP is off, so the console points the
	// administrator at MCP_ENABLED only when that setting is what turns it off:
	// "" when on, "instance" when MCP_ENABLED is off, "demo" on a demo
	// deployment, where MCP stays off whatever MCP_ENABLED says.
	mcpEnabledStr := "false"
	mcpDisabledReason := ""
	switch {
	case h.isDemo:
		mcpDisabledReason = "demo"
	case !h.mcpEnabled:
		mcpDisabledReason = "instance"
	default:
		mcpEnabledStr = "true"
	}
	mcpURL := ""
	mcpOAuthUnavailableReason := ""
	if endpoint, err := domain.CanonicalAPIEndpoint(h.apiEndpoint); err == nil {
		mcpURL = endpoint.MCPURL()
		mcpOAuthUnavailableReason = endpoint.OAuthUnavailableReason()
	} else {
		mcpOAuthUnavailableReason = err.Error()
	}

	configJS := fmt.Sprintf(
		"window.API_ENDPOINT = %q;\nwindow.VERSION = %q;\nwindow.ROOT_EMAIL = %q;\nwindow.IS_INSTALLED = %s;\nwindow.TIMEZONES = %s;\nwindow.SMTP_BRIDGE_ENABLED = %s;\nwindow.SMTP_BRIDGE_DOMAIN = %q;\nwindow.SMTP_BRIDGE_PORT = %d;\nwindow.SMTP_BRIDGE_TLS_MODE = %q;\nwindow.OIDC_ENABLED = %s;\nwindow.OIDC_BUTTON_LABEL = %q;\nwindow.WEBHOOK_DELIVERY_ALLOW_PRIVATE_HOSTS = %s;\nwindow.MCP_ENABLED = %s;\nwindow.MCP_DISABLED_REASON = %q;\nwindow.MCP_URL = %q;\nwindow.MCP_OAUTH_UNAVAILABLE_REASON = %q;",
		h.apiEndpoint,
		h.version,
		h.rootEmail,
		isInstalledStr,
		string(timezonesJSON),
		smtpBridgeEnabledStr,
		h.smtpBridgeDomain,
		h.smtpBridgePort,
		h.smtpBridgeTLSMode,
		oidcEnabledStr,
		oidcButtonLabel,
		webhookAllowPrivateHostsStr,
		mcpEnabledStr,
		mcpDisabledReason,
		mcpURL,
		mcpOAuthUnavailableReason,
	)
	configJS += "\n" + instanceBrandingJS(h.effectiveBranding())
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write([]byte(configJS))
}

// noReferrerConsolePaths are the console pages whose URL can carry an OAuth
// request ID: the authorization page, and the sign-in page, whose return_to
// names it. After sign-in the console reaches the authorization page by
// client-side navigation, which keeps the sign-in document's policy.
var noReferrerConsolePaths = map[string]bool{
	"/console/oauth/authorize":  true,
	"/console/oauth/authorize/": true,
	"/console/signin":           true,
	"/console/signin/":          true,
}

// consoleAssetCacheControl is sent with every file under /console/assets/. Vite
// names those files after a hash of their content, so a URL never changes
// meaning and a browser may keep it for a year without asking again.
const consoleAssetCacheControl = "public, max-age=31536000, immutable"

// serveConsole handles serving static files, with a fallback for SPA routing.
// No console page may be framed by another site, and a page whose URL names an
// OAuth authorization request never sends it in a Referer.
//
// The build writes a gzip copy beside each large text file (console/scripts/
// precompress.ts); a client that accepts gzip gets that copy, so a binary
// without a compressing proxy in front of it no longer sends the console's
// JavaScript uncompressed.
func (h *RootHandler) serveConsole(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'")
	w.Header().Set("X-Frame-Options", "DENY")
	if noReferrerConsolePaths[r.URL.Path] {
		w.Header().Set("Referrer-Policy", "no-referrer")
	}
	// The brand-dependent paths answer HEAD too, so they are taken before the GET-only guard.
	if h.serveBrandingAsset(w, r) {
		return
	}
	if r.Method != http.MethodGet {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Cleaning a rooted path removes every "..", and the files are opened
	// through an os.Root, which refuses a name or a symlink leading out of
	// consoleDir, and any absolute symlink.
	requested := path.Clean("/" + strings.TrimPrefix(r.URL.Path, "/console"))
	isAsset := requested == "/assets" || strings.HasPrefix(requested, "/assets/")

	served := requested
	file, info := h.openConsoleFile(served)
	if file == nil {
		if isAsset {
			// No SPA fallback under /assets/: a chunk missing after a deploy
			// must fail fast, and HTML must never be stored under a .js URL.
			// no-store keeps a proxy from remembering the miss once a newer
			// replica has the file.
			w.Header().Set("Cache-Control", "no-store")
			http.NotFound(w, r)
			return
		}
		// Client-side routes, and directories, which are never listed.
		served = "/index.html"
		file, info = h.openConsoleFile(served)
		if file == nil {
			http.NotFound(w, r)
			return
		}
	}
	defer func() { _ = file.Close() }()

	switch {
	case isAsset:
		w.Header().Set("Cache-Control", consoleAssetCacheControl)
	case served == "/index.html":
		// index.html carries the inline bootstrap that paints the brand before React, so a
		// browser revalidates it on every load and picks up a new build at once.
		w.Header().Set("Cache-Control", "no-cache")
	}

	h.logger.WithField("original_path", r.URL.Path).WithField("served_path", served).Debug("Serving console")

	gz, gzInfo := h.openConsoleFile(served + ".gz")
	if gz != nil && gzInfo.ModTime().Before(info.ModTime()) {
		// Older than its file (edited after the build, or copied in a way that
		// reset the dates): it may hold the previous content, so the file
		// itself is sent.
		_ = gz.Close()
		gz = nil
	}
	if gz != nil {
		defer func() { _ = gz.Close() }()
		// Two representations share this URL from here on. Vary is added rather
		// than set: the CORS middleware may already have written Vary: Origin.
		w.Header().Add("Vary", "Accept-Encoding")
		contentType := mime.TypeByExtension(filepath.Ext(served))
		if contentType != "" && acceptsGzip(r.Header.Get("Accept-Encoding")) {
			serveGzipVariant(w, r, gz, gzInfo, contentType)
			return
		}
		// Each encoding has its own tag, so a cache revalidating one body is
		// never told it holds the other. http.ServeContent honours a tag set
		// before it runs.
		w.Header().Set("ETag", consoleETag(info, ""))
	}

	http.ServeContent(w, r, served, info.ModTime(), file)
}

// consoleRelPath maps a cleaned, rooted console path to a name relative to
// consoleDir. It refuses a backslash or a colon, which no build file name
// holds. On Windows filepath.Localize already refuses both (one is a separator
// path.Clean does not see, the other names a drive or a stream); refusing them
// here makes every platform answer alike.
func consoleRelPath(cleaned string) (string, bool) {
	rel := strings.TrimPrefix(cleaned, "/")
	if rel == "" {
		rel = "."
	}
	if strings.ContainsAny(rel, `\:`) {
		return "", false
	}
	local, err := filepath.Localize(rel)
	if err != nil {
		return "", false
	}
	return local, true
}

// openConsoleFile opens the console file at a cleaned, rooted path when it is
// a regular file inside consoleDir, and returns nil for anything else
// (missing, a directory, unreadable, a name or symlink leading out of
// consoleDir, an absolute symlink, or no consoleDir at all). The size and date
// come from the open file itself, so they describe the bytes that will be
// sent.
func (h *RootHandler) openConsoleFile(cleaned string) (*os.File, os.FileInfo) {
	rel, ok := consoleRelPath(cleaned)
	if !ok {
		return nil, nil
	}
	if h.consoleDir == "" {
		return nil, nil
	}
	f, err := os.OpenInRoot(h.consoleDir, rel)
	if err != nil {
		return nil, nil
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, nil
	}
	return f, info
}

// consoleETag builds a validator from the size and modification time of the
// file sent, with a suffix naming the encoding.
func consoleETag(info os.FileInfo, suffix string) string {
	return fmt.Sprintf(`"%d-%d%s"`, info.Size(), info.ModTime().UnixNano(), suffix)
}

// serveGzipVariant writes the precompressed file as the gzip-encoded response.
//
// Like WebAnalyticsHandler.serveSDK, it does not use http.ServeContent, which
// advertises Accept-Ranges and refuses to set Content-Length once
// Content-Encoding is set. With no range advertised, net/http never answers a
// 206 here, so a slice of the compressed body cannot be spliced into a
// client's identity copy; the per-encoding ETag closes the same hole again.
func serveGzipVariant(w http.ResponseWriter, r *http.Request, gz *os.File, gzInfo os.FileInfo, contentType string) {
	etag := consoleETag(gzInfo, "-gz")
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("ETag", etag)

	if etagMatches(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}

	// After the 304 check: a 304 has no body to encode.
	w.Header().Set("Content-Encoding", "gzip")
	w.Header().Set("Content-Length", strconv.FormatInt(gzInfo.Size(), 10))
	// CopyN holds the body to the length announced, should the file be
	// rewritten while it is being sent.
	_, _ = io.CopyN(w, gz, gzInfo.Size())
}

// serveNotificationCenter handles serving notification center static files, with a fallback for SPA routing
func (h *RootHandler) serveNotificationCenter(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Strip the prefix to match the file structure
	r.URL.Path = strings.TrimPrefix(r.URL.Path, "/notification-center")
	if r.URL.Path == "" {
		r.URL.Path = "/"
	}

	// Create file server for notification center files
	fs := http.FileServer(http.Dir(h.notificationCenterDir))

	path := h.notificationCenterDir + r.URL.Path
	log.Println("path", path)
	if _, err := os.Stat(path); os.IsNotExist(err) {
		// If the requested file doesn't exist, serve index.html for SPA routing
		r.URL.Path = "/"
	}

	fs.ServeHTTP(w, r)
}

// serveBlog handles blog content requests
func (h *RootHandler) serveBlog(w http.ResponseWriter, r *http.Request, workspace *domain.Workspace) {
	ctx := context.WithValue(r.Context(), domain.WorkspaceIDKey, workspace.ID)

	// Handle special paths
	switch r.URL.Path {
	case "/robots.txt":
		h.serveBlogRobots(w, r)
		return
	case "/sitemap.xml":
		h.serveBlogSitemap(w, r, workspace)
		return
	case "/feed.xml":
		h.serveBlogFeed(w, r, workspace, nil, feedFormatRSS)
		return
	case "/feed.json":
		h.serveBlogFeed(w, r, workspace, nil, feedFormatJSON)
		return
	case "/":
		h.serveBlogHome(w, r, workspace)
		return
	}

	// Try to parse URL parts
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")

	// Handle /{category-slug}/feed.xml or /{category-slug}/feed.json
	if len(parts) == 2 && (parts[1] == "feed.xml" || parts[1] == "feed.json") {
		slug := parts[0]
		format := feedFormatRSS
		if parts[1] == "feed.json" {
			format = feedFormatJSON
		}
		h.serveBlogFeed(w, r, workspace, &slug, format)
		return
	}

	// Handle /{category-slug} - category page
	if len(parts) == 1 && parts[0] != "" {
		categorySlug := parts[0]
		// Try to get the category (public access, no authentication required)
		category, err := h.blogService.GetPublicCategoryBySlug(ctx, categorySlug)
		if err == nil && category != nil {
			h.serveBlogCategory(w, r, workspace, categorySlug)
			return
		}
	}

	// Handle /{category-slug}/{post-slug} - post page
	if len(parts) == 2 {
		categorySlug := parts[0]
		postSlug := parts[1]

		// Try to get the post (public access, no authentication required)
		post, err := h.blogService.GetPublicPostByCategoryAndSlug(ctx, categorySlug, postSlug)
		if err == nil && post != nil {
			h.serveBlogPost(w, r, workspace, post)
			return
		}
	}

	// Not found
	h.serveBlog404(w, r)
}

// serveBlogHome serves the blog home page with a list of posts
func (h *RootHandler) serveBlogHome(w http.ResponseWriter, r *http.Request, workspace *domain.Workspace) {
	ctx := context.WithValue(r.Context(), domain.WorkspaceIDKey, workspace.ID)

	// Extract page parameter from query string
	pageStr := r.URL.Query().Get("page")
	page := 1
	if pageStr != "" {
		var err error
		page, err = strconv.Atoi(pageStr)
		if err != nil || page < 1 {
			// Invalid page parameter, redirect to page 1
			http.Redirect(w, r, "/", http.StatusFound)
			return
		}
	}

	// Redirect ?page=1 to base URL to avoid duplicate content
	if page == 1 && pageStr != "" {
		http.Redirect(w, r, "/", http.StatusMovedPermanently)
		return
	}

	// Extract preview_theme_version
	var themeVersion *int
	if versionStr := r.URL.Query().Get("preview_theme_version"); versionStr != "" {
		if v, err := strconv.Atoi(versionStr); err == nil {
			themeVersion = &v
		}
	}

	// Try cache first (include page in cache key)
	// Skip cache if previewing
	cacheKey := fmt.Sprintf("%s:/?page=%d", r.Host, page)
	if h.cache != nil && themeVersion == nil {
		if cached, found := h.cache.Get(cacheKey); found {
			if html, ok := cached.(string); ok {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.Header().Set("X-Cache", "HIT")
				_, _ = w.Write([]byte(html))
				return
			}
		}
	}

	// Cache miss - render the page. The instant is taken before it, for the cache's bound.
	renderedAt := time.Now().UTC()
	html, err := h.blogService.RenderHomePage(ctx, workspace.ID, page, themeVersion)
	if err != nil {
		// Map error codes to HTTP status codes (includes 404 for invalid pages)
		if blogErr, ok := err.(*domain.BlogRenderError); ok {
			h.handleBlogRenderError(w, blogErr)
			return
		}
		// Fallback for unexpected errors
		h.logger.WithField("error", err.Error()).Error("Failed to render blog home page")
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}

	// Store in cache (skip if previewing), no longer than until the next scheduled post goes live
	if h.cache != nil && themeVersion == nil {
		if ttl := h.blogPageTTL(ctx, renderedAt); ttl > 0 {
			h.cache.Set(cacheKey, html, ttl)
		}
	}

	// Serve the rendered HTML
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if themeVersion != nil {
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		w.Header().Set("X-Cache", "BYPASS")
	} else {
		w.Header().Set("X-Cache", "MISS")
	}
	_, _ = w.Write([]byte(html))
}

// serveBlogCategory serves a blog category page with posts in that category
func (h *RootHandler) serveBlogCategory(w http.ResponseWriter, r *http.Request, workspace *domain.Workspace, categorySlug string) {
	ctx := context.WithValue(r.Context(), domain.WorkspaceIDKey, workspace.ID)

	// Extract page parameter from query string
	pageStr := r.URL.Query().Get("page")
	page := 1
	if pageStr != "" {
		var err error
		page, err = strconv.Atoi(pageStr)
		if err != nil || page < 1 {
			// Invalid page parameter, redirect to page 1
			http.Redirect(w, r, "/"+categorySlug, http.StatusFound)
			return
		}
	}

	// Redirect ?page=1 to base URL to avoid duplicate content
	if page == 1 && pageStr != "" {
		http.Redirect(w, r, "/"+categorySlug, http.StatusMovedPermanently)
		return
	}

	// Extract preview_theme_version
	var themeVersion *int
	if versionStr := r.URL.Query().Get("preview_theme_version"); versionStr != "" {
		if v, err := strconv.Atoi(versionStr); err == nil {
			themeVersion = &v
		}
	}

	// Try cache first (include page in cache key)
	// Skip cache if previewing
	cacheKey := fmt.Sprintf("%s:/%s?page=%d", r.Host, categorySlug, page)
	if h.cache != nil && themeVersion == nil {
		if cached, found := h.cache.Get(cacheKey); found {
			if html, ok := cached.(string); ok {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.Header().Set("X-Cache", "HIT")
				_, _ = w.Write([]byte(html))
				return
			}
		}
	}

	// Cache miss - render the page. The instant is taken before it, for the cache's bound.
	renderedAt := time.Now().UTC()
	html, err := h.blogService.RenderCategoryPage(ctx, workspace.ID, categorySlug, page, themeVersion)
	if err != nil {
		// Map error codes to HTTP status codes
		if blogErr, ok := err.(*domain.BlogRenderError); ok {
			h.handleBlogRenderError(w, blogErr)
			return
		}
		// Fallback for unexpected errors
		h.logger.WithField("error", err.Error()).Error("Failed to render blog category page")
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}

	// Store in cache (skip if previewing), no longer than until the next scheduled post goes live
	if h.cache != nil && themeVersion == nil {
		if ttl := h.blogPageTTL(ctx, renderedAt); ttl > 0 {
			h.cache.Set(cacheKey, html, ttl)
		}
	}

	// Serve the rendered HTML
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if themeVersion != nil {
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		w.Header().Set("X-Cache", "BYPASS")
	} else {
		w.Header().Set("X-Cache", "MISS")
	}
	_, _ = w.Write([]byte(html))
}

// serveBlogPost serves a single blog post
func (h *RootHandler) serveBlogPost(w http.ResponseWriter, r *http.Request, workspace *domain.Workspace, post *domain.BlogPost) {
	ctx := context.WithValue(r.Context(), domain.WorkspaceIDKey, workspace.ID)

	// Get category from post to build proper URL
	// Extract category slug and post slug from URL
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(parts) != 2 {
		h.serveBlog404(w, r)
		return
	}
	categorySlug := parts[0]
	postSlug := parts[1]

	// Extract preview_theme_version
	var themeVersion *int
	if versionStr := r.URL.Query().Get("preview_theme_version"); versionStr != "" {
		if v, err := strconv.Atoi(versionStr); err == nil {
			themeVersion = &v
		}
	}

	// Try cache first
	// Skip cache if previewing
	cacheKey := fmt.Sprintf("%s:/%s/%s", r.Host, categorySlug, postSlug)
	if h.cache != nil && themeVersion == nil {
		if cached, found := h.cache.Get(cacheKey); found {
			if html, ok := cached.(string); ok {
				h.logger.WithFields(map[string]interface{}{
					"cache_key":     cacheKey,
					"cache_size":    h.cache.Size(),
					"category_slug": categorySlug,
					"post_slug":     postSlug,
				}).Info("Blog post cache HIT")

				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.Header().Set("X-Cache", "HIT")
				_, _ = w.Write([]byte(html))
				return
			}
		}
	}

	// Cache miss - render the page
	html, err := h.blogService.RenderPostPage(ctx, workspace.ID, categorySlug, postSlug, themeVersion)
	if err != nil {
		// Map error codes to HTTP status codes
		if blogErr, ok := err.(*domain.BlogRenderError); ok {
			h.handleBlogRenderError(w, blogErr)
			return
		}
		// Fallback for unexpected errors
		h.logger.WithField("error", err.Error()).Error("Failed to render blog post page")
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}

	// Store in cache (skip if previewing)
	if h.cache != nil && themeVersion == nil {
		h.cache.Set(cacheKey, html, domain.BlogCacheTTL)
	}

	// Serve the rendered HTML
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if themeVersion != nil {
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		w.Header().Set("X-Cache", "BYPASS")
	} else {
		w.Header().Set("X-Cache", "MISS")
	}
	_, _ = w.Write([]byte(html))
}

// refuseBlogMethod answers 405, with the methods allowed, a request to a blog file that is
// neither GET nor HEAD, and reports whether it did.
func refuseBlogMethod(w http.ResponseWriter, r *http.Request) bool {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return false
	}
	w.Header().Set("Allow", "GET, HEAD")
	http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
	return true
}

// serveBlogRobots serves robots.txt for the blog. The sitemap is named by its absolute URL,
// as the sitemaps protocol requires of a robots.txt entry.
func (h *RootHandler) serveBlogRobots(w http.ResponseWriter, r *http.Request) {
	if refuseBlogMethod(w, r) {
		return
	}
	w.Header().Set("Content-Type", "text/plain")
	_, _ = fmt.Fprintf(w, "User-agent: *\nAllow: /\n\nSitemap: https://%s/sitemap.xml\n", blogHost(r))
}

// serveBlogSitemap serves sitemap.xml for the blog, cached per workspace and per host (in
// lower case, without its port), with the pages' TTL.
func (h *RootHandler) serveBlogSitemap(w http.ResponseWriter, r *http.Request, workspace *domain.Workspace) {
	if refuseBlogMethod(w, r) {
		return
	}
	ctx := context.WithValue(r.Context(), domain.WorkspaceIDKey, workspace.ID)
	host := blogHost(r)

	cacheKey := "sitemap:" + workspace.ID + ":" + host
	if h.cache != nil {
		if cached, found := h.cache.Get(cacheKey); found {
			if sitemap, ok := cached.(string); ok {
				w.Header().Set("Content-Type", "application/xml")
				w.Header().Set("X-Cache", "HIT")
				_, _ = io.WriteString(w, sitemap)
				return
			}
		}
	}

	now := time.Now().UTC()
	posts, err := h.blogService.ListPublicSitemapPosts(ctx)
	if err != nil {
		h.logger.WithField("error", err.Error()).Error("Failed to list posts for sitemap")
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}

	var builder strings.Builder
	writeBlogSitemap(&builder, host, posts, domain.BlogSitemapMaxURLs)
	sitemap := builder.String()

	if h.cache != nil {
		if ttl := h.blogPageTTL(ctx, now); ttl > 0 {
			h.cache.Set(cacheKey, sitemap, ttl)
		}
	}

	w.Header().Set("Content-Type", "application/xml")
	w.Header().Set("X-Cache", "MISS")
	_, _ = io.WriteString(w, sitemap)
}

// blogPageTTL is how long a public page whose build started at now may stay cached, called
// just before the entry is set: domain.BlogCacheTTL, or less when a scheduled post goes live
// sooner, and at least one second. The next publication is read after now, so a post that
// goes live while the page is built shortens the entry; the time left is counted from this
// call, as the cache counts the TTL from the Set, not from the build. Zero when the next
// publication cannot be read: the page is then not cached.
func (h *RootHandler) blogPageTTL(ctx context.Context, now time.Time) time.Duration {
	next, err := h.blogService.NextScheduledPublishAt(ctx, now)
	if err != nil {
		h.logger.WithField("error", err.Error()).Warn("Blog: failed to read the next scheduled publication; the page is not cached")
		return 0
	}
	ttl := domain.BlogCacheTTL
	if next != nil {
		if untilNext := time.Until(*next); untilNext < ttl {
			ttl = untilNext
		}
	}
	if ttl < time.Second {
		ttl = time.Second
	}
	return ttl
}

// blogHost is the request's host in lower case and without its port: the custom domain the
// workspace was found by. What follows the colon is not checked, and would be repeated in
// every URL.
func blogHost(r *http.Request) string {
	return strings.ToLower(hostWithoutPort(r.Host))
}

// writeBlogSitemap writes the sitemap of a blog: the home page, the posts newest first, the
// main feed, then the page and the feed of each category with a listed post. It lists at most
// maxURLs URLs (the home page and the main feed always, so at least two): past them, the
// oldest posts are left out, and a category is listed only with a post of its own. An
// address another route answers is left out (domain.BlogCategorySlugRouteOf): the page of a
// category whose slug is an exact route, whose posts and feed are listed, and every address
// of a category whose slug starts a route that takes the whole subtree.
func writeBlogSitemap(w io.Writer, host string, posts []*domain.BlogSitemapPost, maxURLs int) {
	writeURL := func(path, lastmod, changefreq, priority string) {
		_, _ = io.WriteString(w, "  <url>\n")
		_, _ = fmt.Fprintf(w, "    <loc>https://%s%s</loc>\n", host, path)
		if lastmod != "" {
			_, _ = fmt.Fprintf(w, "    <lastmod>%s</lastmod>\n", lastmod)
		}
		_, _ = fmt.Fprintf(w, "    <changefreq>%s</changefreq>\n", changefreq)
		_, _ = fmt.Fprintf(w, "    <priority>%s</priority>\n", priority)
		_, _ = io.WriteString(w, "  </url>\n")
	}

	_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?>`+"\n")
	_, _ = io.WriteString(w, `<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">`+"\n")

	writeURL("/", "", "daily", "1.0")

	// The home page and the main feed are always listed.
	budget := maxURLs - 2
	var categories []string
	seen := map[string]struct{}{}
	for _, post := range posts {
		route := domain.BlogCategorySlugRouteOf(post.CategorySlug)
		if route == domain.BlogCategorySlugSubtreeTaken {
			continue
		}
		cost := 1
		_, known := seen[post.CategorySlug]
		if !known {
			cost++ // the category's feed
			if route == domain.BlogCategorySlugFree {
				cost++ // and its page
			}
		}
		if cost > budget {
			break
		}
		budget -= cost
		if !known {
			seen[post.CategorySlug] = struct{}{}
			categories = append(categories, post.CategorySlug)
		}
		lastModified := post.LastModified
		if lastModified.Before(post.PublishedAt) {
			lastModified = post.PublishedAt
		}
		writeURL("/"+post.CategorySlug+"/"+post.PostSlug, lastModified.UTC().Format("2006-01-02"), "monthly", "0.8")
	}

	writeURL("/feed.xml", "", "daily", "0.3")
	for _, slug := range categories {
		if domain.BlogCategorySlugRouteOf(slug) == domain.BlogCategorySlugFree {
			writeURL("/"+slug, "", "daily", "0.5")
		}
		writeURL("/"+slug+"/feed.xml", "", "daily", "0.3")
	}

	_, _ = io.WriteString(w, "</urlset>")
}

type feedFormat int

const (
	feedFormatRSS feedFormat = iota
	feedFormatJSON
)

func (h *RootHandler) serveBlogFeed(w http.ResponseWriter, r *http.Request, workspace *domain.Workspace, categorySlug *string, format feedFormat) {
	if refuseBlogMethod(w, r) {
		return
	}

	maxUpdatedAt, etag, err := h.blogService.GetFeedFingerprint(r.Context(), workspace.ID, categorySlug)
	if err != nil {
		h.logger.WithField("error", err.Error()).Error("Feed: fingerprint failed")
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}

	lastModified := maxUpdatedAt.UTC().Format(http.TimeFormat)

	// Conditional GET: 304 without building the feed. If-None-Match, when sent, decides
	// alone: If-Modified-Since is read only without it (RFC 9110 §13.1.3).
	notModified := false
	if match := r.Header.Get("If-None-Match"); match != "" {
		notModified = etagMatches(match, etag)
	} else if ims := r.Header.Get("If-Modified-Since"); ims != "" {
		if t, err := http.ParseTime(ims); err == nil && !maxUpdatedAt.After(t) {
			notModified = true
		}
	}
	if notModified {
		w.Header().Set("ETag", etag)
		w.Header().Set("Last-Modified", lastModified)
		w.Header().Set("Cache-Control", "public, max-age=0, s-maxage=300, must-revalidate")
		w.WriteHeader(http.StatusNotModified)
		return
	}

	feed, err := h.blogService.BuildFeed(r.Context(), workspace.ID, categorySlug)
	if err != nil {
		h.logger.WithField("error", err.Error()).Error("Feed: build failed")
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}

	// BuildFeed defaults SelfURL/FeedURL to /feed.xml. Fix up for JSON.
	if format == feedFormatJSON {
		jsonSelf := strings.Replace(feed.Meta.SelfURL, "/feed.xml", "/feed.json", 1)
		feed.Meta.SelfURL = jsonSelf
		feed.Meta.FeedURL = jsonSelf
	}

	var body []byte
	var contentType string
	switch format {
	case feedFormatJSON:
		body, err = blogfeed.RenderJSON(feed)
		contentType = "application/feed+json; charset=utf-8"
	default:
		body, err = blogfeed.RenderRSS(feed)
		contentType = "application/rss+xml; charset=utf-8"
	}
	if err != nil {
		h.logger.WithField("error", err.Error()).Error("Feed: render failed")
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", contentType)
	w.Header().Set("ETag", etag)
	w.Header().Set("Last-Modified", lastModified)
	w.Header().Set("Cache-Control", "public, max-age=0, s-maxage=300, must-revalidate")
	w.Header().Set("Vary", "Accept-Encoding")

	// HEAD builds and renders the whole feed and only then drops the body. The
	// cheaper short-circuit — bailing out before BuildFeed — would let HEAD answer
	// 200 for a feed whose GET fails with 500, and would have to duplicate the
	// header block to stay honest. A feed is small and this path is cached.
	if r.Method == http.MethodHead {
		return
	}

	if acceptsGzip(r.Header.Get("Accept-Encoding")) {
		w.Header().Set("Content-Encoding", "gzip")
		gz := gzip.NewWriter(w)
		defer gz.Close()
		_, _ = gz.Write(body)
		return
	}
	_, _ = w.Write(body)
}

// serveBlog404 serves a 404 page for blog
func (h *RootHandler) serveBlog404(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusNotFound)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(`<!DOCTYPE html>
<html>
<head>
<meta charset="UTF-8">
<meta name="viewport" content="width=device-width, initial-scale=1.0">
<title>404 Not Found</title>
</head>
<body>
<h1>404 Not Found</h1>
<p>The page you're looking for doesn't exist.</p>
<p><a href="/">Go back home</a></p>
</body>
</html>`))
}

// hostWithoutPort returns the host of a Host header, without its port if it has one
func hostWithoutPort(host string) string {
	if colonIdx := strings.Index(host, ":"); colonIdx != -1 {
		return host[:colonIdx]
	}
	return host
}

// detectWorkspaceByHost finds a workspace by matching the custom endpoint URL hostname
func (h *RootHandler) detectWorkspaceByHost(ctx context.Context, host string) *domain.Workspace {
	// Return nil if workspace repo not configured (e.g., in tests)
	if h.workspaceRepo == nil {
		return nil
	}

	// Use optimized repository method to find workspace by custom domain
	workspace, err := h.workspaceRepo.GetWorkspaceByCustomDomain(ctx, host)
	if err != nil {
		h.logger.WithField("error", err.Error()).Error("Failed to get workspace by custom domain")
		return nil
	}

	if workspace == nil {
		h.logger.WithField("host", host).Debug("No workspace found for host")
		return nil
	}

	h.logger.
		WithField("workspace_id", workspace.ID).
		WithField("workspace_name", workspace.Name).
		WithField("host", host).
		Debug("Workspace detected by host")
	return workspace
}

// handleBlogRenderError maps blog render error codes to HTTP status codes
func (h *RootHandler) handleBlogRenderError(w http.ResponseWriter, blogErr *domain.BlogRenderError) {
	// Log the error
	h.logger.WithFields(map[string]interface{}{
		"error_code": blogErr.Code,
		"message":    blogErr.Message,
		"details":    blogErr.Details,
	}).Error("Blog render error")

	// Map error codes to HTTP status codes
	switch blogErr.Code {
	case domain.ErrCodeThemeNotFound, domain.ErrCodeThemeNotPublished:
		// Service unavailable - blog not properly configured
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`<!DOCTYPE html>
<html>
<head>
<meta charset="UTF-8">
<meta name="viewport" content="width=device-width, initial-scale=1.0">
<title>Blog Unavailable</title>
</head>
<body>
<h1>Blog Temporarily Unavailable</h1>
<p>The blog is currently being set up. Please check back later.</p>
</body>
</html>`))

	case domain.ErrCodePostNotFound, domain.ErrCodeCategoryNotFound:
		// Not found
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`<!DOCTYPE html>
<html>
<head>
<meta charset="UTF-8">
<meta name="viewport" content="width=device-width, initial-scale=1.0">
<title>404 Not Found</title>
</head>
<body>
<h1>404 Not Found</h1>
<p>The page you're looking for doesn't exist.</p>
<p><a href="/">Go back home</a></p>
</body>
</html>`))

	case domain.ErrCodeRenderFailed, domain.ErrCodeInvalidLiquidSyntax:
		// Internal server error
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`<!DOCTYPE html>
<html>
<head>
<meta charset="UTF-8">
<meta name="viewport" content="width=device-width, initial-scale=1.0">
<title>Error</title>
</head>
<body>
<h1>Something Went Wrong</h1>
<p>We're sorry, but something went wrong. Please try again later.</p>
</body>
</html>`))

	default:
		// Unknown error - treat as internal server error
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
	}
}

func (h *RootHandler) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/config.js", h.serveConfigJS)
	// catch all route
	mux.HandleFunc("/", h.Handle)
}
