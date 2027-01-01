package http

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/http/middleware"
	"github.com/Notifuse/notifuse/pkg/botdetection"
	"github.com/Notifuse/notifuse/pkg/logger"
	"github.com/Notifuse/notifuse/pkg/trackingtoken"
)

// paddedTrackingPixel is a 1x1 transparent PNG padded with tEXt metadata
// to avoid the well-known 67-68 byte tracking pixel fingerprint used by pixel blockers.
var paddedTrackingPixel = []byte{
	0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A, 0x00, 0x00, 0x00, 0x0D, 0x49, 0x48, 0x44, 0x52,
	0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01, 0x08, 0x06, 0x00, 0x00, 0x00, 0x1F, 0x15, 0xC4,
	0x89, 0x00, 0x00, 0x00, 0x24, 0x74, 0x45, 0x58, 0x74, 0x53, 0x6F, 0x66, 0x74, 0x77, 0x61, 0x72,
	0x65, 0x00, 0x45, 0x6D, 0x61, 0x69, 0x6C, 0x20, 0x52, 0x65, 0x6E, 0x64, 0x65, 0x72, 0x69, 0x6E,
	0x67, 0x20, 0x45, 0x6E, 0x67, 0x69, 0x6E, 0x65, 0x20, 0x76, 0x33, 0x2E, 0x32, 0xC0, 0x18, 0x62,
	0xBD, 0x00, 0x00, 0x00, 0x22, 0x74, 0x45, 0x58, 0x74, 0x43, 0x72, 0x65, 0x61, 0x74, 0x69, 0x6F,
	0x6E, 0x20, 0x54, 0x69, 0x6D, 0x65, 0x00, 0x32, 0x30, 0x32, 0x34, 0x2D, 0x30, 0x31, 0x2D, 0x31,
	0x35, 0x54, 0x30, 0x30, 0x3A, 0x30, 0x30, 0x3A, 0x30, 0x30, 0x5A, 0xED, 0xF6, 0x5A, 0xFD, 0x00,
	0x00, 0x00, 0x7D, 0x74, 0x45, 0x58, 0x74, 0x44, 0x65, 0x73, 0x63, 0x72, 0x69, 0x70, 0x74, 0x69,
	0x6F, 0x6E, 0x00, 0x54, 0x72, 0x61, 0x6E, 0x73, 0x70, 0x61, 0x72, 0x65, 0x6E, 0x74, 0x20, 0x73,
	0x70, 0x61, 0x63, 0x65, 0x72, 0x20, 0x69, 0x6D, 0x61, 0x67, 0x65, 0x20, 0x75, 0x73, 0x65, 0x64,
	0x20, 0x66, 0x6F, 0x72, 0x20, 0x65, 0x6D, 0x61, 0x69, 0x6C, 0x20, 0x6C, 0x61, 0x79, 0x6F, 0x75,
	0x74, 0x20, 0x63, 0x6F, 0x6D, 0x70, 0x61, 0x74, 0x69, 0x62, 0x69, 0x6C, 0x69, 0x74, 0x79, 0x20,
	0x61, 0x63, 0x72, 0x6F, 0x73, 0x73, 0x20, 0x64, 0x69, 0x66, 0x66, 0x65, 0x72, 0x65, 0x6E, 0x74,
	0x20, 0x65, 0x6D, 0x61, 0x69, 0x6C, 0x20, 0x63, 0x6C, 0x69, 0x65, 0x6E, 0x74, 0x73, 0x20, 0x61,
	0x6E, 0x64, 0x20, 0x72, 0x65, 0x6E, 0x64, 0x65, 0x72, 0x69, 0x6E, 0x67, 0x20, 0x65, 0x6E, 0x67,
	0x69, 0x6E, 0x65, 0x73, 0x91, 0xB9, 0x1B, 0x74, 0x00, 0x00, 0x01, 0x0F, 0x74, 0x45, 0x58, 0x74,
	0x43, 0x6F, 0x6D, 0x6D, 0x65, 0x6E, 0x74, 0x00, 0x54, 0x68, 0x69, 0x73, 0x20, 0x69, 0x6D, 0x61,
	0x67, 0x65, 0x20, 0x65, 0x6E, 0x73, 0x75, 0x72, 0x65, 0x73, 0x20, 0x70, 0x72, 0x6F, 0x70, 0x65,
	0x72, 0x20, 0x73, 0x70, 0x61, 0x63, 0x69, 0x6E, 0x67, 0x20, 0x61, 0x6E, 0x64, 0x20, 0x61, 0x6C,
	0x69, 0x67, 0x6E, 0x6D, 0x65, 0x6E, 0x74, 0x20, 0x69, 0x6E, 0x20, 0x74, 0x61, 0x62, 0x6C, 0x65,
	0x2D, 0x62, 0x61, 0x73, 0x65, 0x64, 0x20, 0x65, 0x6D, 0x61, 0x69, 0x6C, 0x20, 0x6C, 0x61, 0x79,
	0x6F, 0x75, 0x74, 0x73, 0x2E, 0x20, 0x43, 0x6F, 0x6D, 0x70, 0x61, 0x74, 0x69, 0x62, 0x6C, 0x65,
	0x20, 0x77, 0x69, 0x74, 0x68, 0x20, 0x61, 0x6C, 0x6C, 0x20, 0x6D, 0x61, 0x6A, 0x6F, 0x72, 0x20,
	0x65, 0x6D, 0x61, 0x69, 0x6C, 0x20, 0x63, 0x6C, 0x69, 0x65, 0x6E, 0x74, 0x73, 0x20, 0x69, 0x6E,
	0x63, 0x6C, 0x75, 0x64, 0x69, 0x6E, 0x67, 0x20, 0x47, 0x6D, 0x61, 0x69, 0x6C, 0x2C, 0x20, 0x4F,
	0x75, 0x74, 0x6C, 0x6F, 0x6F, 0x6B, 0x2C, 0x20, 0x41, 0x70, 0x70, 0x6C, 0x65, 0x20, 0x4D, 0x61,
	0x69, 0x6C, 0x2C, 0x20, 0x61, 0x6E, 0x64, 0x20, 0x59, 0x61, 0x68, 0x6F, 0x6F, 0x20, 0x4D, 0x61,
	0x69, 0x6C, 0x2E, 0x20, 0x4F, 0x70, 0x74, 0x69, 0x6D, 0x69, 0x7A, 0x65, 0x64, 0x20, 0x66, 0x6F,
	0x72, 0x20, 0x6D, 0x69, 0x6E, 0x69, 0x6D, 0x61, 0x6C, 0x20, 0x62, 0x61, 0x6E, 0x64, 0x77, 0x69,
	0x64, 0x74, 0x68, 0x20, 0x75, 0x73, 0x61, 0x67, 0x65, 0x20, 0x77, 0x68, 0x69, 0x6C, 0x65, 0x20,
	0x6D, 0x61, 0x69, 0x6E, 0x74, 0x61, 0x69, 0x6E, 0x69, 0x6E, 0x67, 0x20, 0x63, 0x72, 0x6F, 0x73,
	0x73, 0x2D, 0x63, 0x6C, 0x69, 0x65, 0x6E, 0x74, 0x20, 0x72, 0x65, 0x6E, 0x64, 0x65, 0x72, 0x69,
	0x6E, 0x67, 0x20, 0x63, 0x6F, 0x6E, 0x73, 0x69, 0x73, 0x74, 0x65, 0x6E, 0x63, 0x79, 0x2E, 0xCF,
	0xD7, 0xEB, 0x08, 0x00, 0x00, 0x00, 0x1C, 0x74, 0x45, 0x58, 0x74, 0x41, 0x75, 0x74, 0x68, 0x6F,
	0x72, 0x00, 0x45, 0x6D, 0x61, 0x69, 0x6C, 0x20, 0x54, 0x65, 0x6D, 0x70, 0x6C, 0x61, 0x74, 0x65,
	0x20, 0x53, 0x79, 0x73, 0x74, 0x65, 0x6D, 0x0C, 0x22, 0x90, 0x38, 0x00, 0x00, 0x00, 0x3C, 0x74,
	0x45, 0x58, 0x74, 0x53, 0x6F, 0x75, 0x72, 0x63, 0x65, 0x00, 0x47, 0x65, 0x6E, 0x65, 0x72, 0x61,
	0x74, 0x65, 0x64, 0x20, 0x66, 0x6F, 0x72, 0x20, 0x63, 0x72, 0x6F, 0x73, 0x73, 0x2D, 0x70, 0x6C,
	0x61, 0x74, 0x66, 0x6F, 0x72, 0x6D, 0x20, 0x65, 0x6D, 0x61, 0x69, 0x6C, 0x20, 0x74, 0x65, 0x6D,
	0x70, 0x6C, 0x61, 0x74, 0x65, 0x20, 0x72, 0x65, 0x6E, 0x64, 0x65, 0x72, 0x69, 0x6E, 0x67, 0xE2,
	0x7B, 0x1F, 0x71, 0x00, 0x00, 0x00, 0x2C, 0x74, 0x45, 0x58, 0x74, 0x43, 0x6F, 0x70, 0x79, 0x72,
	0x69, 0x67, 0x68, 0x74, 0x00, 0x50, 0x75, 0x62, 0x6C, 0x69, 0x63, 0x20, 0x44, 0x6F, 0x6D, 0x61,
	0x69, 0x6E, 0x20, 0x2D, 0x20, 0x4E, 0x6F, 0x20, 0x72, 0x69, 0x67, 0x68, 0x74, 0x73, 0x20, 0x72,
	0x65, 0x73, 0x65, 0x72, 0x76, 0x65, 0x64, 0x4E, 0xD4, 0x59, 0x8F, 0x00, 0x00, 0x00, 0x3C, 0x74,
	0x45, 0x58, 0x74, 0x44, 0x69, 0x73, 0x63, 0x6C, 0x61, 0x69, 0x6D, 0x65, 0x72, 0x00, 0x53, 0x74,
	0x61, 0x6E, 0x64, 0x61, 0x72, 0x64, 0x20, 0x73, 0x70, 0x61, 0x63, 0x65, 0x72, 0x20, 0x65, 0x6C,
	0x65, 0x6D, 0x65, 0x6E, 0x74, 0x20, 0x66, 0x6F, 0x72, 0x20, 0x48, 0x54, 0x4D, 0x4C, 0x20, 0x65,
	0x6D, 0x61, 0x69, 0x6C, 0x20, 0x66, 0x6F, 0x72, 0x6D, 0x61, 0x74, 0x74, 0x69, 0x6E, 0x67, 0x17,
	0x9A, 0x52, 0x93, 0x00, 0x00, 0x00, 0x0B, 0x49, 0x44, 0x41, 0x54, 0x78, 0xDA, 0x63, 0x60, 0x00,
	0x02, 0x00, 0x00, 0x05, 0x00, 0x01, 0xE9, 0xFA, 0xDC, 0xD8, 0x00, 0x00, 0x00, 0x00, 0x49, 0x45,
	0x4E, 0x44, 0xAE, 0x42, 0x60, 0x82,
}

//go:generate mockgen -destination=./mocks/mock_tracking_workspaces.go -package=mocks github.com/Notifuse/notifuse/internal/http TrackingWorkspaces

// TrackingWorkspaces tells the click routes a workspace's tracking key and custom
// endpoint host. Lookup may serve a cached entry; Refresh re-reads a workspace whose key
// failed to verify a tag, at a bounded rate.
type TrackingWorkspaces interface {
	Lookup(ctx context.Context, workspaceID string) (trackingtoken.Workspace, trackingtoken.WorkspaceStatus)
	Refresh(ctx context.Context, workspaceID string) (trackingtoken.Workspace, trackingtoken.WorkspaceStatus)
}

// EmailHandler handles HTTP requests for email operations
type EmailHandler struct {
	emailService       domain.EmailServiceInterface
	getJWTSecret       func() ([]byte, error)
	logger             logger.Logger
	secretKey          string
	trackingWorkspaces TrackingWorkspaces
	// apiHost is the hostname of API_ENDPOINT, one of the installation's own hosts a
	// link that cannot be verified may still redirect to.
	apiHost string
	// isDemo turns email.testProvider off: see SetDemo.
	isDemo bool
}

// SetDemo turns email.testProvider off in demo mode. Call it before RegisterRoutes.
func (h *EmailHandler) SetDemo(isDemo bool) {
	h.isDemo = isDemo
}

// NewEmailHandler creates a new email handler. apiEndpoint is the API_ENDPOINT URL.
func NewEmailHandler(
	emailService domain.EmailServiceInterface,
	getJWTSecret func() ([]byte, error),
	logger logger.Logger,
	secretKey string,
	trackingWorkspaces TrackingWorkspaces,
	apiEndpoint string,
) *EmailHandler {
	return &EmailHandler{
		emailService:       emailService,
		getJWTSecret:       getJWTSecret,
		logger:             logger,
		secretKey:          secretKey,
		trackingWorkspaces: trackingWorkspaces,
		apiHost:            trackingtoken.HostOf(apiEndpoint),
	}
}

// RegisterRoutes registers all workspace RPC-style routes with authentication middleware
func (h *EmailHandler) RegisterRoutes(mux *http.ServeMux) {
	// Create auth middleware
	authMiddleware := middleware.NewAuthMiddleware(h.getJWTSecret)
	requireAuth := authMiddleware.RequireAuth()

	// New encrypted tracking endpoints
	mux.Handle("/t/", http.HandlerFunc(h.handleEncryptedOpen))
	mux.Handle("/r/", http.HandlerFunc(h.handleEncryptedClick))

	// Legacy tracking endpoints (backward compat for already-sent emails)
	mux.Handle("/visit", http.HandlerFunc(h.handleClickRedirection))
	mux.Handle("/opens", http.HandlerFunc(h.handleOpens))

	mux.Handle("/api/email.testProvider", middleware.RestrictedInDemo(h.isDemo)(requireAuth(http.HandlerFunc(h.handleTestEmailProvider))))
}

// Add the handler for testEmailProvider
func (h *EmailHandler) handleTestEmailProvider(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req domain.TestEmailProviderRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		WriteJSONError(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	if req.To == "" {
		WriteJSONError(w, "Missing recipient email (to)", http.StatusBadRequest)
		return
	}

	if req.WorkspaceID == "" {
		WriteJSONError(w, "Missing workspace ID", http.StatusBadRequest)
		return
	}

	err := h.emailService.TestEmailProvider(r.Context(), req.WorkspaceID, req.IntegrationID, req.Provider, req.To)
	// A denial is answered with the status, not folded into the success payload:
	// the provider was never contacted, so reporting it as a failed test would
	// point the caller at their credentials instead of their permissions.
	if err != nil && writeServiceError(w, err, "You do not have access to this workspace") {
		return
	}
	resp := domain.TestEmailProviderResponse{Success: err == nil}
	if err != nil {
		resp.Error = err.Error()
	}
	writeJSON(w, http.StatusOK, resp)
}

// handleClickRedirection serves the legacy /visit links of emails sent before 29.2. Its
// query parameters are unsigned, so anyone can forge one: the destination always goes
// through classifyTrackedDestination, and the clicked URL is never recorded per link.
func (h *EmailHandler) handleClickRedirection(w http.ResponseWriter, r *http.Request) {
	messageID := r.URL.Query().Get("mid")
	workspaceID := r.URL.Query().Get("wid")
	redirectTo := r.URL.Query().Get("url")

	if redirectTo == "" {
		http.Error(w, "Missing redirect URL", http.StatusBadRequest)
		return
	}

	// Classified once without the workspace, so a refused destination costs no lookup.
	decision, target, parsed, scheme := classifyTrackedDestination(redirectTo, r.Host, h.apiHost, "")
	if decision == decisionReject {
		http.Error(w, "Invalid redirect URL", http.StatusBadRequest)
		return
	}

	status := trackingtoken.WorkspaceUnknown
	var ws trackingtoken.Workspace
	if messageID != "" && workspaceID != "" {
		ws, status = h.trackingWorkspaces.Lookup(r.Context(), workspaceID)
		if status == trackingtoken.WorkspaceKnown && ws.EndpointHost != "" && decision != decisionRedirect {
			// The workspace's custom domain is one of the installation's hosts too.
			decision, target, parsed, scheme = classifyTrackedDestination(redirectTo, r.Host, h.apiHost, ws.EndpointHost)
		}
	}

	// Record only for a message of a workspace that may exist, and only if the click
	// passes bot detection. Aggregate only: the URL comes from forgeable parameters.
	if status != trackingtoken.WorkspaceUnknown {
		ts, _ := strconv.ParseInt(r.URL.Query().Get("ts"), 10, 64)
		if h.passesBotChecks(r, ts, messageID, "click") {
			// No URL is recorded, so there are no own hosts to compare it with.
			_ = h.emailService.VisitLink(r.Context(), messageID, workspaceID, "", nil, false)
		}
	}

	h.answerTrackedDestination(w, r, decision, target, parsed, scheme)
}

// clickOwnHosts returns the instance's hosts as a click knows them: the request's Host,
// the last maxForwardedHosts hosts of each forwarded header (X-Forwarded-Host, then the
// host parameters of Forwarded, see forwardedHosts), the API endpoint's host and the workspace's custom endpoint
// host, the ones classifyTrackedDestination redirects to. A link back to any of them is
// the email's own (unsubscribe, notification center, web version) and is not recorded
// per link. All of them: behind a proxy that forwards its upstream name as Host, the
// email's links use the forwarded host or, with no forwarded header, one of the endpoint
// hosts, and a direct request keeps its own Host whatever forwarded value a client adds.
func clickOwnHosts(r *http.Request, apiHost, endpointHost string) []string {
	hosts := append([]string{r.Host}, forwardedHosts(r.Header)...)
	for _, host := range []string{apiHost, endpointHost} {
		if host == "" {
			continue
		}
		// HostOf writes an IPv6 literal bare ("2001:db8::1"): read again as a
		// host[:port] value, its last group would be taken for a port.
		if strings.Contains(host, ":") {
			host = "[" + host + "]"
		}
		hosts = append(hosts, host)
	}
	return hosts
}

// answerTrackedDestination answers a click whose destination was classified.
func (h *EmailHandler) answerTrackedDestination(w http.ResponseWriter, r *http.Request, decision trackedDecision, target string, parsed *url.URL, scheme string) {
	if decision == decisionRedirect {
		http.Redirect(w, r, target, http.StatusSeeOther)
		return
	}
	writeRedirectInterstitial(w, parsed, scheme)
}

// passesBotChecks reports whether an open or click should be recorded: not from a known
// bot user agent, and not within 7 seconds of the send. A timestamp of 0 (missing or not
// numeric) skips the time check rather than rejecting the event.
func (h *EmailHandler) passesBotChecks(r *http.Request, sentTimestamp int64, messageID, event string) bool {
	userAgent := r.Header.Get("User-Agent")
	if botdetection.IsBotUserAgent(userAgent) {
		h.logger.WithField("user_agent", userAgent).Debug("Bot detected by user agent - not recording " + event)
		return false
	}
	if sentTimestamp != 0 {
		timeSinceSent := time.Since(time.Unix(sentTimestamp, 0))
		if timeSinceSent < 7*time.Second {
			h.logger.WithFields(map[string]interface{}{
				"time_since_sent": timeSinceSent.Seconds(),
				"message_id":      messageID,
			}).Debug("Too fast - not recording " + event + " (likely bot)")
			return false
		}
	}
	return true
}

func (h *EmailHandler) handleOpens(w http.ResponseWriter, r *http.Request) {
	// Get the message id (mid) and workspace id (wid) from the query parameters
	messageID := r.URL.Query().Get("mid")
	workspaceID := r.URL.Query().Get("wid")

	if messageID == "" || workspaceID == "" {
		http.Error(w, "Missing message ID or workspace ID", http.StatusBadRequest)
		return
	}

	// A missing or non-numeric ts reads as 0, which skips the time check.
	ts, _ := strconv.ParseInt(r.URL.Query().Get("ts"), 10, 64)
	if h.passesBotChecks(r, ts, messageID, "open") {
		_ = h.emailService.OpenEmail(r.Context(), messageID, workspaceID)
	}

	// Always return pixel regardless of whether we recorded
	writeTrackingPixel(w)
}

// writeTrackingPixel writes the padded tracking pixel PNG with cache-prevention headers.
func writeTrackingPixel(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("Expires", "0")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(paddedTrackingPixel)
}

// handleEncryptedOpen handles open tracking via encrypted path tokens: GET /t/{token}.
// The tag is not checked: an open is recorded for any token that parses, signed or not,
// so the high-volume open path needs no workspace lookup.
func (h *EmailHandler) handleEncryptedOpen(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimPrefix(r.URL.Path, "/t/")
	if token == "" {
		writeTrackingPixel(w)
		return
	}

	tok, err := trackingtoken.Parse(token, trackingtoken.PurposeOpen)
	if err != nil {
		// Invalid token — return pixel silently, don't leak errors
		writeTrackingPixel(w)
		return
	}

	if h.passesBotChecks(r, tok.Timestamp, tok.MessageID, "open") {
		_ = h.emailService.OpenEmail(r.Context(), tok.MessageID, tok.WorkspaceID)
	}

	writeTrackingPixel(w)
}

// handleEncryptedClick handles click tracking via encrypted path tokens: GET /r/{token}.
// A token signed by its workspace redirects to exactly the destination it was minted
// with. Any other token (minted before 42.2, unsigned, forged, or for a workspace that
// is gone) goes through classifyTrackedDestination.
func (h *EmailHandler) handleEncryptedClick(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimPrefix(r.URL.Path, "/r/")
	if token == "" {
		http.Error(w, "Missing token", http.StatusBadRequest)
		return
	}

	tok, err := trackingtoken.Parse(token, trackingtoken.PurposeClick)
	if err != nil {
		http.Error(w, "Invalid token", http.StatusBadRequest)
		return
	}

	if tok.URL == "" {
		http.Error(w, "Missing redirect URL", http.StatusBadRequest)
		return
	}

	ws, status := h.trackingWorkspaces.Lookup(r.Context(), tok.WorkspaceID)
	verified := false
	if status == trackingtoken.WorkspaceKnown && tok.Tag != "" {
		verified = tok.Verify(ws.Key, trackingtoken.PurposeClick)
		if !verified {
			// The cached key may be stale, for a workspace re-created under its ID.
			ws, status = h.trackingWorkspaces.Refresh(r.Context(), tok.WorkspaceID)
			verified = status == trackingtoken.WorkspaceKnown && tok.Verify(ws.Key, trackingtoken.PurposeClick)
		}
	}

	decision, target := decisionRedirect, tok.URL
	var parsed *url.URL
	var scheme string
	if verified && blockedSchemes[trackingtoken.SchemeOf(tok.URL)] {
		// TrackLinks skips these schemes only when written plainly; whatever slipped
		// through, no tracked link leads to them, signed or not.
		http.Error(w, "Invalid redirect URL", http.StatusBadRequest)
		return
	}
	endpointHost := ""
	if status == trackingtoken.WorkspaceKnown {
		endpointHost = ws.EndpointHost
	}
	if !verified {
		decision, target, parsed, scheme = classifyTrackedDestination(tok.URL, r.Host, h.apiHost, endpointHost)
		if decision == decisionReject {
			http.Error(w, "Invalid redirect URL", http.StatusBadRequest)
			return
		}
	}

	if status != trackingtoken.WorkspaceUnknown && h.passesBotChecks(r, tok.Timestamp, tok.MessageID, "click") {
		_ = h.emailService.VisitLink(r.Context(), tok.MessageID, tok.WorkspaceID, tok.URL, clickOwnHosts(r, h.apiHost, endpointHost), verified)
	}

	h.answerTrackedDestination(w, r, decision, target, parsed, scheme)
}
