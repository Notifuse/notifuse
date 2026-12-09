package http

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/http/middleware"
	"github.com/Notifuse/notifuse/pkg/logger"
)

// WorkspaceHandler handles HTTP requests for workspace operations
type WorkspaceHandler struct {
	workspaceService domain.WorkspaceServiceInterface
	authService      domain.AuthService
	getJWTSecret     func() ([]byte, error)
	logger           logger.Logger
	secretKey        string

	// webAnalyticsCacheInvalidator, when set, drops the ingest path's cached
	// settings of a workspace after they change.
	webAnalyticsCacheInvalidator func(workspaceID string)

	isDemo bool
}

// WithWebAnalyticsCacheInvalidator wires the ingest settings-cache
// invalidation callback (optional).
func (h *WorkspaceHandler) WithWebAnalyticsCacheInvalidator(fn func(workspaceID string)) *WorkspaceHandler {
	h.webAnalyticsCacheInvalidator = fn
	return h
}

// NewWorkspaceHandler creates a new workspace handler.
// isDemo closes the mutating workspace routes on a demo instance; it is a
// constructor parameter so that forgetting it is a compile error.
func NewWorkspaceHandler(
	workspaceService domain.WorkspaceServiceInterface,
	authService domain.AuthService,
	getJWTSecret func() ([]byte, error),
	logger logger.Logger,
	secretKey string,
	isDemo bool,
) *WorkspaceHandler {
	return &WorkspaceHandler{
		workspaceService: workspaceService,
		authService:      authService,
		getJWTSecret:     getJWTSecret,
		logger:           logger,
		secretKey:        secretKey,
		isDemo:           isDemo,
	}
}

// RegisterRoutes registers all workspace RPC-style routes with authentication middleware
func (h *WorkspaceHandler) RegisterRoutes(mux *http.ServeMux) {
	// Create auth middleware
	authMiddleware := middleware.NewAuthMiddleware(h.getJWTSecret)
	requireAuth := authMiddleware.RequireAuth()

	// The demo instance is publicly writable, so every mutating endpoint is closed
	// there — membership, API keys and integrations hand out durable credentials to
	// whoever asks, and the rest reconfigures the single shared workspace. Reads
	// stay open: the demo exists to be browsed.
	restrictedInDemo := middleware.RestrictedInDemo(h.isDemo)

	// Register RPC-style endpoints with dot notation
	mux.Handle("/api/workspaces.list", requireAuth(http.HandlerFunc(h.handleList)))
	mux.Handle("/api/workspaces.get", requireAuth(http.HandlerFunc(h.handleGet)))
	mux.Handle("/api/workspaces.create", restrictedInDemo(requireAuth(http.HandlerFunc(h.handleCreate))))
	mux.Handle("/api/workspaces.update", restrictedInDemo(requireAuth(http.HandlerFunc(h.handleUpdate))))
	mux.Handle("/api/workspaces.delete", restrictedInDemo(requireAuth(http.HandlerFunc(h.handleDelete))))
	mux.Handle("/api/workspaces.members", requireAuth(http.HandlerFunc(h.handleMembers)))
	mux.Handle("/api/workspaces.inviteMember", restrictedInDemo(requireAuth(http.HandlerFunc(h.handleInviteMember))))
	mux.Handle("/api/workspaces.createAPIKey", restrictedInDemo(requireAuth(http.HandlerFunc(h.handleCreateAPIKey))))
	mux.Handle("/api/workspaces.removeMember", restrictedInDemo(requireAuth(http.HandlerFunc(h.handleRemoveMember))))
	mux.Handle("/api/workspaces.deleteInvitation", restrictedInDemo(requireAuth(http.HandlerFunc(h.handleDeleteInvitation))))
	// The signed-in invitee's side: what they are invited to, and joining it without the link.
	mux.Handle("/api/workspaces.pendingInvitations", requireAuth(http.HandlerFunc(h.handlePendingInvitations)))
	mux.Handle("/api/workspaces.joinInvitation", restrictedInDemo(requireAuth(http.HandlerFunc(h.handleJoinInvitation))))
	mux.Handle("/api/workspaces.setUserPermissions", restrictedInDemo(requireAuth(http.HandlerFunc(h.handleSetUserPermissions))))
	mux.Handle("/api/workspaces.setCustomFieldLabels", restrictedInDemo(requireAuth(http.HandlerFunc(h.handleSetCustomFieldLabels))))
	mux.Handle("/api/workspaces.setCompanyCustomFieldLabels", restrictedInDemo(requireAuth(http.HandlerFunc(h.handleSetCompanyCustomFieldLabels))))
	mux.Handle("/api/workspaces.setBlogSettings", restrictedInDemo(requireAuth(http.HandlerFunc(h.handleSetBlogSettings))))
	mux.Handle("/api/workspaces.setWebAnalyticsSettings", restrictedInDemo(requireAuth(http.HandlerFunc(h.handleSetWebAnalyticsSettings))))
	mux.Handle("/api/workspaces.setAuditLogSettings", restrictedInDemo(requireAuth(http.HandlerFunc(h.handleSetAuditLogSettings))))
	mux.Handle("/api/workspaces.setMCPSettings", restrictedInDemo(requireAuth(http.HandlerFunc(h.handleSetMCPSettings))))
	mux.Handle("/api/workspaces.setBotProtection", restrictedInDemo(requireAuth(http.HandlerFunc(h.handleSetBotProtection))))

	// Public invitation routes (no authentication required)
	mux.Handle("/api/workspaces.verifyInvitationToken", http.HandlerFunc(h.handleVerifyInvitationToken))
	mux.Handle("/api/workspaces.acceptInvitation", http.HandlerFunc(h.handleAcceptInvitation))

	// Integration management routes
	mux.Handle("/api/workspaces.createIntegration", restrictedInDemo(requireAuth(http.HandlerFunc(h.handleCreateIntegration))))
	mux.Handle("/api/workspaces.updateIntegration", restrictedInDemo(requireAuth(http.HandlerFunc(h.handleUpdateIntegration))))
	mux.Handle("/api/workspaces.deleteIntegration", restrictedInDemo(requireAuth(http.HandlerFunc(h.handleDeleteIntegration))))
	mux.Handle("/api/workspaces.connectZapier", restrictedInDemo(requireAuth(http.HandlerFunc(h.handleConnectZapier))))
}

func (h *WorkspaceHandler) handleList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	workspaces, err := h.workspaceService.ListWorkspaces(r.Context())
	if err != nil {
		if writeServiceError(w, err, "Failed to list workspaces") {
			return
		}
		WriteJSONError(w, "Failed to list workspaces", http.StatusInternalServerError)
		return
	}

	// Credentials are decrypted on load for the sending path; they must not leave
	// the process. See redactWorkspace.
	//
	// This endpoint is the one an integration reaches for first — it is the only
	// workspace endpoint no permission gates, so it is how a key discovers what it
	// is attached to.
	for _, ws := range workspaces {
		redactWorkspace(ws)
	}
	writeJSON(w, http.StatusOK, workspaces)
}

func (h *WorkspaceHandler) handleGet(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Get workspace ID from query params
	workspaceID := r.URL.Query().Get("id")
	if workspaceID == "" {
		WriteJSONError(w, "Missing workspace ID", http.StatusBadRequest)
		return
	}

	workspace, err := h.workspaceService.GetWorkspace(r.Context(), workspaceID)
	if err != nil {
		if writeServiceError(w, err, "You do not have access to this workspace") {
			return
		}
		WriteJSONError(w, "Failed to get workspace", http.StatusInternalServerError)
		return
	}
	if workspace == nil {
		WriteJSONError(w, "Workspace not found", http.StatusNotFound)
		return
	}

	redactWorkspace(workspace)

	// Wrap the workspace in a response object with a workspace field to match frontend expectations
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"workspace": workspace,
	})
}

func (h *WorkspaceHandler) handleCreate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req domain.CreateWorkspaceRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		WriteJSONError(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	if err := req.Validate(h.secretKey); err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}

	workspace, err := h.workspaceService.CreateWorkspace(
		r.Context(),
		req.ID,
		req.Name,
		req.Settings.WebsiteURL,
		req.Settings.LogoURL,
		req.Settings.CoverURL,
		req.Settings.Timezone,
		req.Settings.FileManager,
		req.Settings.DefaultLanguage,
		req.Settings.Languages,
	)
	if err != nil {
		// Tested before ErrWorkspaceLimitReached, which keeps its 403 untouched. The two
		// refusals are not the same thing: the older one is the operator's own MAX_WORKSPACES
		// ceiling, where nothing is for sale, while this one is the licence quota and the
		// console keys its purchase component off the 402.
		//
		// Spelled out here rather than inherited from the shared seam because this handler
		// does not call writeServiceError — it runs its own error chain and falls through to
		// a 500. The body itself is the seam's, so the two can never disagree about the shape
		// the console reads. No required_tier: which plan lifts the ceiling depends on how
		// many workspaces the deployment already holds.
		var quotaErr *domain.ErrWorkspaceQuotaReached
		if errors.As(err, &quotaErr) {
			writeLicenseRequired(w, licenseQuotaFeature, "", quotaErr.Error())
			return
		}
		var limitErr *domain.ErrWorkspaceLimitReached
		if errors.As(err, &limitErr) {
			WriteJSONError(w, limitErr.Error(), http.StatusForbidden)
			return
		}
		if writeStaleCredential(w, err) {
			return
		}
		if errors.Is(err, domain.ErrWorkspaceAlreadyExists) {
			WriteJSONError(w, "Workspace already exists", http.StatusConflict)
			return
		}
		// A leftover database holding tables: the message names the ID and the database,
		// which the console shows as is.
		var notEmptyErr *domain.ErrWorkspaceDatabaseNotEmpty
		if errors.As(err, &notEmptyErr) {
			WriteJSONError(w, notEmptyErr.Error(), http.StatusConflict)
			return
		}
		// A session that is gone (401), one that has not passed the second factor the
		// instance or the root user requires (403), or a caller who is not root (403).
		if writeServiceError(w, err, "Only the root user can create workspaces") {
			return
		}
		WriteJSONError(w, "Failed to create workspace", http.StatusInternalServerError)
		return
	}

	redactWorkspace(workspace)
	writeJSON(w, http.StatusCreated, workspace)
}

// Helper function to get bytes from request body
func getBytesFromBody(body io.ReadCloser) []byte {
	buf := new(bytes.Buffer)
	_, _ = buf.ReadFrom(body)
	return buf.Bytes()
}

func (h *WorkspaceHandler) handleUpdate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req domain.UpdateWorkspaceRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		WriteJSONError(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	if err := req.Validate(h.secretKey); err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}

	workspace, err := h.workspaceService.UpdateWorkspace(
		r.Context(),
		req.ID,
		req.Name,
		req.Settings,
	)
	if err != nil {
		// Before writeServiceError, which answers a validation error with its "validation
		// error: " prefix: this endpoint has always sent the bare message (e.g., DNS
		// verification failed).
		var validationErr domain.ValidationError
		if errors.As(err, &validationErr) {
			WriteJSONError(w, validationErr.Message, http.StatusBadRequest)
			return
		}
		if writeServiceError(w, err, "You are not allowed to update this workspace") {
			return
		}
		if writeStaleCredential(w, err) {
			return
		}
		WriteJSONError(w, "Failed to update workspace", http.StatusInternalServerError)
		return
	}
	if workspace == nil {
		WriteJSONError(w, "Workspace not found", http.StatusNotFound)
		return
	}

	redactWorkspace(workspace)
	writeJSON(w, http.StatusOK, workspace)
}

func (h *WorkspaceHandler) handleDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req domain.DeleteWorkspaceRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		WriteJSONError(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	if err := req.Validate(); err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}

	err := h.workspaceService.DeleteWorkspace(r.Context(), req.ID)
	if err != nil {
		if writeServiceError(w, err, "You are not allowed to delete this workspace") {
			return
		}
		WriteJSONError(w, "Failed to delete workspace", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{"status": "success"})
}

// handleMembers handles the request to get members of a workspace
func (h *WorkspaceHandler) handleMembers(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Get workspace ID from query params
	workspaceID := r.URL.Query().Get("id")
	if workspaceID == "" {
		WriteJSONError(w, "Missing workspace ID", http.StatusBadRequest)
		return
	}

	// Use the new method that includes emails
	members, err := h.workspaceService.GetWorkspaceMembersWithEmail(r.Context(), workspaceID)
	if err != nil {
		if writeServiceError(w, err, "You do not have access to this workspace") {
			return
		}
		WriteJSONError(w, "Failed to get workspace members", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"members": members,
	})
}

// handleInviteMember handles the request to invite a member to a workspace
func (h *WorkspaceHandler) handleInviteMember(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req domain.InviteMemberRequest

	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		WriteJSONError(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	if err := req.Validate(); err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}

	// Create the invitation or add the user directly if they already exist
	invitation, token, err := h.workspaceService.InviteMember(r.Context(), req.WorkspaceID, req.Email, req.Permissions)
	if err != nil {
		var limitErr *domain.ErrTeamMemberLimitReached
		if errors.As(err, &limitErr) {
			WriteJSONError(w, limitErr.Error(), http.StatusForbidden)
			return
		}
		if writeServiceError(w, err, "Only workspace owners can invite members") {
			return
		}
		h.logger.WithField("workspace_id", req.WorkspaceID).WithField("email", req.Email).WithField("error", err.Error()).Error("Failed to invite member")
		WriteJSONError(w, "Failed to invite member", http.StatusInternalServerError)
		return
	}

	// If invitation is nil, it means the user was directly added to the workspace
	if invitation == nil {
		writeJSON(w, http.StatusOK, map[string]string{
			"status":  "success",
			"message": "User added to workspace",
		})
		return
	}

	// Return the invitation details and token
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"status":     "success",
		"message":    "Invitation sent",
		"invitation": invitation,
		"token":      token,
	})
}

// handleSetUserPermissions handles the request to set permissions for a user
func (h *WorkspaceHandler) handleSetUserPermissions(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req domain.SetUserPermissionsRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		WriteJSONError(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	// Validate here rather than leaving it to the service: the request carries a
	// permission map, and an unknown resource key is a malformed request (400), not
	// an internal failure.
	if err := req.Validate(); err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}

	// Call service to set user permissions
	err := h.workspaceService.SetUserPermissions(r.Context(), req.WorkspaceID, req.UserID, req.Permissions)
	if err != nil {
		if writeServiceError(w, err, "Only workspace owners can manage user permissions") {
			return
		}
		h.logger.WithField("workspace_id", req.WorkspaceID).WithField("user_id", req.UserID).WithField("error", err.Error()).Error("Failed to set user permissions")
		WriteJSONError(w, "Failed to set user permissions", http.StatusInternalServerError)
		return
	}

	// Return success response
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"status":  "success",
		"message": "User permissions updated successfully",
	})
}

func (h *WorkspaceHandler) handleSetCustomFieldLabels(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req domain.SetCustomFieldLabelsRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		WriteJSONError(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	workspaceID, labels, err := req.Validate()
	if err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}

	if err := h.workspaceService.SetCustomFieldLabels(r.Context(), workspaceID, labels); err != nil {
		if writePermissionError(w, err) {
			return
		}
		var unauthorized *domain.ErrUnauthorized
		if errors.As(err, &unauthorized) {
			WriteJSONError(w, unauthorized.Message, http.StatusForbidden)
			return
		}
		h.logger.WithField("workspace_id", workspaceID).WithField("error", err.Error()).Error("Failed to set custom field labels")
		WriteJSONError(w, "Failed to set custom field labels", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"status":  "success",
		"message": "Custom field labels updated successfully",
	})
}

// handleSetCompanyCustomFieldLabels sets the labels of the companies' custom fields.
func (h *WorkspaceHandler) handleSetCompanyCustomFieldLabels(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req domain.SetCompanyCustomFieldLabelsRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		WriteJSONError(w, "Invalid request body", http.StatusBadRequest)
		return
	}
	if err := req.Validate(); err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := h.workspaceService.SetCompanyCustomFieldLabels(r.Context(), req.WorkspaceID, req.CompanyCustomFieldLabels); err != nil {
		if writeServiceError(w, err, "You do not have access to this workspace") {
			return
		}
		h.logger.WithField("workspace_id", req.WorkspaceID).WithField("error", err.Error()).Error("Failed to set company custom field labels")
		WriteJSONError(w, "Failed to set company custom field labels", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"status": "success"})
}

// handleSetBlogSettings handles the request to set workspace blog settings (the
// enable flag plus title/SEO/pagination/feed config) via the dedicated, blog:write
// gated endpoint. Unlike workspaces.update (owner-only), this lets a member with
// blog:write manage blog configuration.
func (h *WorkspaceHandler) handleSetBlogSettings(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req domain.SetBlogSettingsRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		WriteJSONError(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	workspaceID, enabled, settings, settingsSpecified, err := req.Validate()
	if err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}

	// settingsSpecified travels with the settings rather than being resolved here: blog_settings
	// is not part of the replace when the body leaves it out, and the merge belongs to the write,
	// which already holds the workspace it is about to save. Clearing the configuration
	// deliberately stays expressible, as an explicit null.
	if err := h.workspaceService.SetBlogSettings(r.Context(), workspaceID, enabled, settings, settingsSpecified); err != nil {
		if writePermissionError(w, err) {
			return
		}
		var unauthorized *domain.ErrUnauthorized
		if errors.As(err, &unauthorized) {
			WriteJSONError(w, unauthorized.Message, http.StatusForbidden)
			return
		}
		h.logger.WithField("workspace_id", workspaceID).WithField("error", err.Error()).Error("Failed to set blog settings")
		WriteJSONError(w, "Failed to set blog settings", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"status":  "success",
		"message": "Blog settings updated successfully",
	})
}

// handleSetWebAnalyticsSettings replaces a workspace's web analytics settings
// via the dedicated, web_analytics:write gated endpoint (mirrors the blog
// settings pattern: members with the feature permission manage it without
// workspace:write).
// POST /api/workspaces.setAuditLogSettings — the workspace's audit retention.
func (h *WorkspaceHandler) handleSetAuditLogSettings(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req domain.SetAuditLogSettingsRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		WriteJSONError(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	workspaceID, settings, err := req.Validate()
	if err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}

	if err := h.workspaceService.SetAuditLogSettings(r.Context(), workspaceID, settings); err != nil {
		if writeServiceError(w, err, "Failed to set audit log settings") {
			return
		}
		h.logger.WithField("workspace_id", workspaceID).WithField("error", err.Error()).Error("Failed to set audit log settings")
		WriteJSONError(w, "Failed to set audit log settings", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"status":  "success",
		"message": "Audit log settings updated successfully",
	})
}

// handleSetMCPSettings switches MCP access to the workspace on or off. Owners
// only; answers the stored settings.
// POST /api/workspaces.setMCPSettings
func (h *WorkspaceHandler) handleSetMCPSettings(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req domain.SetMCPSettingsRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		WriteJSONError(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	workspaceID, settings, err := req.Validate()
	if err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}

	stored, err := h.workspaceService.SetMCPSettings(r.Context(), workspaceID, settings)
	if err != nil {
		if writeValidationError(w, err) {
			return
		}
		if writeServiceError(w, err, "Failed to set MCP settings") {
			return
		}
		h.logger.WithField("workspace_id", workspaceID).WithField("error", err.Error()).Error("Failed to set MCP settings")
		WriteJSONError(w, "Failed to set MCP settings", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"mcp": stored,
	})
}

// handleSetBotProtection selects the Turnstile integration that protects public sign-ups,
// or switches the protection off with an empty integration_id.
func (h *WorkspaceHandler) handleSetBotProtection(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req domain.SetBotProtectionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		WriteJSONError(w, "Invalid request body", http.StatusBadRequest)
		return
	}
	if err := req.Validate(); err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}

	if err := h.workspaceService.SetBotProtection(r.Context(), req.WorkspaceID, req.IntegrationID); err != nil {
		if writeServiceError(w, err, "Failed to set sign-up protection") {
			return
		}
		h.logger.WithField("workspace_id", req.WorkspaceID).WithField("error", err.Error()).Error("Failed to set sign-up protection")
		WriteJSONError(w, "Failed to set sign-up protection", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"bot_protection_integration_id": req.IntegrationID,
	})
}

func (h *WorkspaceHandler) handleSetWebAnalyticsSettings(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req domain.SetWebAnalyticsSettingsRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		WriteJSONError(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	workspaceID, settings, err := req.Validate()
	if err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}

	if err := h.workspaceService.SetWebAnalyticsSettings(r.Context(), workspaceID, settings); err != nil {
		if writePermissionError(w, err) {
			return
		}
		var unauthorized *domain.ErrUnauthorized
		if errors.As(err, &unauthorized) {
			WriteJSONError(w, unauthorized.Message, http.StatusForbidden)
			return
		}
		h.logger.WithField("workspace_id", workspaceID).WithField("error", err.Error()).Error("Failed to set web analytics settings")
		WriteJSONError(w, "Failed to set web analytics settings", http.StatusInternalServerError)
		return
	}

	// The ingest path caches settings for a minute; apply changes promptly.
	if h.webAnalyticsCacheInvalidator != nil {
		h.webAnalyticsCacheInvalidator(workspaceID)
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"status":  "success",
		"message": "Web analytics settings updated successfully",
	})
}

// handleCreateAPIKey handles the request to create an API key for a workspace
func (h *WorkspaceHandler) handleCreateAPIKey(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req domain.CreateAPIKeyRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		WriteJSONError(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	if err := req.Validate(); err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}

	// Use the workspace service to create the API key. An absent or null permissions
	// map means full access, which is what the endpoint granted before it took one.
	token, apiEmail, err := h.workspaceService.CreateAPIKey(r.Context(), req.WorkspaceID, req.EmailPrefix, req.Permissions)
	if err != nil {
		h.logger.WithField("workspace_id", req.WorkspaceID).WithField("error", err.Error()).Error("Failed to create API key")

		// A dead session (401), a missing second factor or grant (403), a licence (402).
		if writePermissionError(w, err) {
			return
		}

		// The RBAC gate lives inside CreateAPIKey: a key asking for a scope narrower than
		// FullPermissions is refused on a deployment without the rbac feature. Spelled out
		// here, and first, because this handler runs its own error chain and calls neither
		// writeServiceError nor writePermissionError — so the shared 402 seam that reaches
		// twenty-four other handler files does not reach this one. Without this branch the
		// refusal fell through to the 500 at the end of the chain, which tells the console
		// the server is broken rather than that the deployment has something to buy, and
		// the purchase component keys off the status code alone.
		//
		// Ahead of the ErrUnauthorized branch for the same reason the shared seam orders
		// them that way: 403 says the caller lacks a grant, 402 says the caller's grants
		// are fine and the deployment has not bought the capability. Nothing on this path
		// returns both, but the order is what makes that guarantee readable.
		var notLicensed *domain.ErrFeatureNotLicensed
		if errors.As(err, &notLicensed) {
			writeLicenseRequired(w, string(notLicensed.Feature), notLicensed.RequiredTier, notLicensed.Message)
			return
		}

		// Check if it's an authorization error
		var unauthorized *domain.ErrUnauthorized
		if errors.As(err, &unauthorized) {
			WriteJSONError(w, "Only workspace owners can create API keys", http.StatusForbidden)
			return
		}

		// users.email is unique across the deployment, so a prefix can be claimed once.
		var userExists *domain.ErrUserExists
		if errors.As(err, &userExists) {
			WriteJSONError(w, err.Error(), http.StatusConflict)
			return
		}

		WriteJSONError(w, err.Error(), http.StatusInternalServerError)
		return
	}

	// Return the token and API details
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"status": "success",
		"token":  token,
		"email":  apiEmail,
	})
}

// RemoveMemberRequest defines the request structure for removing a member
type RemoveMemberRequest struct {
	WorkspaceID string `json:"workspace_id"`
	UserID      string `json:"user_id"`
}

// VerifyInvitationTokenRequest defines the request structure for verifying invitation tokens
type VerifyInvitationTokenRequest struct {
	Token string `json:"token"`
}

// AcceptInvitationRequest defines the request structure for accepting invitations
type AcceptInvitationRequest struct {
	Token string `json:"token"`
}

func (h *WorkspaceHandler) handleRemoveMember(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req RemoveMemberRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		WriteJSONError(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	// Validate request
	if req.WorkspaceID == "" {
		WriteJSONError(w, "Missing workspace_id", http.StatusBadRequest)
		return
	}
	if req.UserID == "" {
		WriteJSONError(w, "Missing user_id", http.StatusBadRequest)
		return
	}

	// Call service to remove the member
	err := h.workspaceService.RemoveMember(r.Context(), req.WorkspaceID, req.UserID)
	if err != nil {
		if writePermissionError(w, err) {
			return
		}
		var unauthorized *domain.ErrUnauthorized
		if errors.As(err, &unauthorized) {
			WriteJSONError(w, unauthorized.Message, http.StatusForbidden)
			return
		}
		h.logger.WithField("workspace_id", req.WorkspaceID).WithField("user_id", req.UserID).WithField("error", err.Error()).Error("Failed to remove member from workspace")
		WriteJSONError(w, "Failed to remove member from workspace", http.StatusInternalServerError)
		return
	}

	// Return success response
	writeJSON(w, http.StatusOK, map[string]string{
		"status":  "success",
		"message": "Member removed successfully",
	})
}

// writeStaleCredential answers a save refused because it carries a credential the
// instance key does not open. An API client that read the workspace before a SECRET_KEY
// rotation and sends back the encrypted forms it read sends one, and reading the
// workspace again gives them under the new key; a stored value that no longer opens,
// kept when an integration switches provider, has to be entered again.
func writeStaleCredential(w http.ResponseWriter, err error) bool {
	if !errors.Is(err, domain.ErrStaleCredential) {
		return false
	}
	WriteJSONError(w, "A saved credential of this workspace changed or can no longer be read. "+
		"Read the workspace again before saving, or enter the credential again.", http.StatusBadRequest)
	return true
}

// handleCreateIntegration handles the request to create a new integration
func (h *WorkspaceHandler) handleCreateIntegration(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req domain.CreateIntegrationRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		WriteJSONError(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	if err := req.Validate(h.secretKey); err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}

	integrationID, err := h.workspaceService.CreateIntegration(r.Context(), req)
	if err != nil {
		h.logger.WithField("workspace_id", req.WorkspaceID).WithField("error", err.Error()).Error("Failed to create integration")

		// A dead session (401), a missing second factor or grant (403), a licence (402).
		if writePermissionError(w, err) {
			return
		}

		var unauthorized *domain.ErrUnauthorized
		if errors.As(err, &unauthorized) {
			WriteJSONError(w, unauthorized.Message, http.StatusForbidden)
			return
		}
		if writeStaleCredential(w, err) {
			return
		}

		WriteJSONError(w, "Failed to create integration", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusCreated, map[string]interface{}{
		"status":         "success",
		"integration_id": integrationID,
	})
}

// handleUpdateIntegration handles the request to update an existing integration
func (h *WorkspaceHandler) handleUpdateIntegration(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req domain.UpdateIntegrationRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		WriteJSONError(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	if err := req.Validate(h.secretKey); err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}

	err := h.workspaceService.UpdateIntegration(r.Context(), req)
	if err != nil {
		h.logger.WithField("workspace_id", req.WorkspaceID).WithField("integration_id", req.IntegrationID).WithField("error", err.Error()).Error("Failed to update integration")

		// A dead session (401), a missing second factor or grant (403), a licence (402).
		if writePermissionError(w, err) {
			return
		}

		var unauthorized *domain.ErrUnauthorized
		if errors.As(err, &unauthorized) {
			WriteJSONError(w, unauthorized.Message, http.StatusForbidden)
			return
		}
		if writeStaleCredential(w, err) {
			return
		}
		// A secret key Cloudflare rejects is a 400 with its message.
		if writeServiceError(w, err, "Failed to update integration") {
			return
		}

		WriteJSONError(w, "Failed to update integration", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{
		"status":  "success",
		"message": "Integration updated successfully",
	})
}

// handleDeleteIntegration handles the request to delete an integration
func (h *WorkspaceHandler) handleDeleteIntegration(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req domain.DeleteIntegrationRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		WriteJSONError(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	if err := req.Validate(); err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}

	err := h.workspaceService.DeleteIntegration(
		r.Context(),
		req.WorkspaceID,
		req.IntegrationID,
	)
	if err != nil {
		h.logger.WithField("workspace_id", req.WorkspaceID).WithField("integration_id", req.IntegrationID).WithField("error", err.Error()).Error("Failed to delete integration")

		// A dead session (401), a missing second factor or grant (403), a licence (402).
		if writePermissionError(w, err) {
			return
		}

		var unauthorized *domain.ErrUnauthorized
		if errors.As(err, &unauthorized) {
			WriteJSONError(w, unauthorized.Message, http.StatusForbidden)
			return
		}
		// The integration that protects sign-ups is refused with a 409 and its reason.
		if writeServiceError(w, err, "Failed to delete integration") {
			return
		}

		WriteJSONError(w, "Failed to delete integration", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{
		"status":  "success",
		"message": "Integration deleted successfully",
	})
}

// ConnectZapierRequest defines the request structure for connecting Zapier to a workspace.
//
// The label is all the caller gets to choose: it names the card and seeds the address of the
// key minted for it, which the server derives itself so that no client can claim an address
// belonging to a key it did not create.
type ConnectZapierRequest struct {
	WorkspaceID string `json:"workspace_id"`
	Label       string `json:"label"`
}

// Validate checks the two fields the service cannot supply for itself.
//
// The label check is not cosmetic. ConnectZapier mints the API key before it builds the
// integration, and Integration.Validate rejects a nameless one, so a blank label that got
// this far would cost a key minted and then revoked by the compensation path.
func (r *ConnectZapierRequest) Validate() error {
	if r.WorkspaceID == "" {
		return errors.New("workspace_id is required")
	}

	if r.Label == "" {
		return errors.New("label is required")
	}

	return nil
}

// handleConnectZapier mints an API key for a Zapier connection and records it on the workspace
// as a zapier integration, in one call. The token is in the response once and is unrecoverable
// afterwards — nothing stores it.
//
// This is a control-plane endpoint the console alone calls, so it is deliberately absent from
// openapi/, which documents the customer-facing API only.
//
// It stays in the workspaces.* namespace rather than taking a zapier.* one of its own. The
// vendor precedent — ses.enableTenantIsolation and its siblings on their own handler — is a
// real one, but those proxy an external AWS API. This calls nothing external: it mints a
// workspace API key and writes the workspace row, both WorkspaceService concerns.
func (h *WorkspaceHandler) handleConnectZapier(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req ConnectZapierRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		WriteJSONError(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	if err := req.Validate(); err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}

	token, apiEmail, integrationID, err := h.workspaceService.ConnectZapier(r.Context(), req.WorkspaceID, req.Label)
	if err != nil {
		h.logger.WithField("workspace_id", req.WorkspaceID).WithField("error", err.Error()).Error("Failed to connect Zapier")

		// A dead session (401), a missing second factor or grant (403), a licence (402).
		if writePermissionError(w, err) {
			return
		}

		var unauthorized *domain.ErrUnauthorized
		if errors.As(err, &unauthorized) {
			WriteJSONError(w, unauthorized.Message, http.StatusForbidden)
			return
		}

		// users.email is unique across the deployment, so an address can be claimed once.
		// The service already retried with fresh randomness and still wraps *ErrUserExists
		// when it gives up. Nothing else on this path knows the type — writeServiceError
		// has no case for it either — so without this a conflict reads as a 500.
		var userExists *domain.ErrUserExists
		if errors.As(err, &userExists) {
			WriteJSONError(w, err.Error(), http.StatusConflict)
			return
		}

		WriteJSONError(w, "Failed to connect Zapier", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"status":         "success",
		"token":          token,
		"email":          apiEmail,
		"integration_id": integrationID,
	})
}

// writeInvitationUnavailable answers a link that does not open an invitation: a
// token that is expired, malformed or signed with another key, or an invitation
// that is gone or no longer matches. 404, never 401: the console treats any 401 as
// a lost session and would sign out a member who opened the link while signed in.
func writeInvitationUnavailable(w http.ResponseWriter) {
	WriteJSONError(w, "Invitation not found or no longer valid", http.StatusNotFound)
}

// handleVerifyInvitationToken verifies an invitation token and returns invitation details
func (h *WorkspaceHandler) handleVerifyInvitationToken(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req VerifyInvitationTokenRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		WriteJSONError(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	if req.Token == "" {
		WriteJSONError(w, "Token is required", http.StatusBadRequest)
		return
	}

	// Validate the invitation token
	invitationID, workspaceID, email, err := h.authService.ValidateInvitationToken(req.Token)
	if err != nil {
		h.logger.WithField("error", err.Error()).Error("Failed to validate invitation token")
		writeInvitationUnavailable(w)
		return
	}

	// Get invitation details from database
	invitation, err := h.workspaceService.GetInvitationByID(r.Context(), invitationID)
	if err != nil {
		h.logger.WithField("invitation_id", invitationID).WithField("error", err.Error()).Error("Failed to get invitation")
		writeInvitationUnavailable(w)
		return
	}

	// Verify that the invitation details match the token
	if invitation.WorkspaceID != workspaceID || invitation.Email != email {
		h.logger.WithField("invitation_id", invitationID).Error("Invitation details mismatch")
		writeInvitationUnavailable(w)
		return
	}

	// The stored expiry is authoritative, as it is when the invitation is accepted.
	// The token's own expiry is the stored one, so this only answers an expiry
	// shortened in the database.
	if !time.Now().Before(invitation.ExpiresAt) {
		writeInvitationUnavailable(w)
		return
	}

	// Get workspace details using system context to bypass authentication for invitation verification
	systemCtx := context.WithValue(r.Context(), domain.SystemCallKey, true)
	workspace, err := h.workspaceService.GetWorkspace(systemCtx, workspaceID)
	if err != nil {
		// Check if it's a workspace not found error
		var workspaceNotFoundErr *domain.ErrWorkspaceNotFound
		if errors.As(err, &workspaceNotFoundErr) {
			h.logger.WithField("workspace_id", workspaceID).WithField("error", err.Error()).Error("Workspace not found for invitation verification")
			WriteJSONError(w, "Workspace not found", http.StatusNotFound)
			return
		}
		h.logger.WithField("workspace_id", workspaceID).WithField("error", err.Error()).Error("Failed to get workspace")
		WriteJSONError(w, "Failed to get workspace", http.StatusInternalServerError)
		return
	}

	// This route is public — no authentication at all (see RegisterRoutes) — so it
	// redacts harder than the member-facing ones: no integrations, no credential
	// hints, no S3 secret. The page shows the workspace's name.
	workspace.RedactForPublic()

	// Return invitation and workspace details
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"status":     "success",
		"invitation": invitation,
		"workspace":  workspace,
		"valid":      true,
	})
}

// handleAcceptInvitation processes an invitation token to create user and add to workspace
func (h *WorkspaceHandler) handleAcceptInvitation(w http.ResponseWriter, r *http.Request) {
	// A public route: a request that names no invitation is no action, and stays out of the
	// audit log, so an anonymous client cannot write rows into a workspace's log.
	if r.Method != http.MethodPost {
		domain.AuditFromContext(r.Context()).Skip()
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req AcceptInvitationRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		domain.AuditFromContext(r.Context()).Skip()
		WriteJSONError(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	if req.Token == "" {
		domain.AuditFromContext(r.Context()).Skip()
		WriteJSONError(w, "Token is required", http.StatusBadRequest)
		return
	}

	// Validate the invitation token
	invitationID, workspaceID, email, err := h.authService.ValidateInvitationToken(req.Token)
	if err != nil {
		h.logger.WithField("error", err.Error()).Error("Failed to validate invitation token")
		// A token that names nothing is no action, only the workspace the body claims: as
		// the 401 this answered before, it stays out of the audit log, so an anonymous
		// client cannot write rows into a workspace's log.
		domain.AuditFromContext(r.Context()).Skip()
		writeInvitationUnavailable(w)
		return
	}

	// Process the invitation acceptance
	authResponse, err := h.workspaceService.AcceptInvitation(r.Context(), invitationID, workspaceID, email)
	if err == nil && authResponse.Challenge != nil {
		// The invitee has two-factor authentication: the invitation is accepted once the
		// challenge passes (user.twoFactor.verify). No token yet.
		writeChallenge(w, authResponse.Challenge)
		return
	}
	if err != nil {
		var limitErr *domain.ErrTeamMemberLimitReached
		if errors.As(err, &limitErr) {
			WriteJSONError(w, limitErr.Error(), http.StatusForbidden)
			return
		}
		if errors.Is(err, domain.ErrInvitationUnavailable) {
			writeInvitationUnavailable(w)
			return
		}
		h.logger.WithField("invitation_id", invitationID).WithField("workspace_id", workspaceID).WithField("email", email).WithField("error", err.Error()).Error("Failed to accept invitation")
		WriteJSONError(w, "Failed to accept invitation", http.StatusInternalServerError)
		return
	}

	// Return success response with auth token
	noStore(w)
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"status":       "success",
		"message":      "Invitation accepted successfully",
		"workspace_id": workspaceID,
		"email":        email,
		"token":        authResponse.Token,
		"user":         authResponse.User,
		"expires_at":   authResponse.ExpiresAt,
	})
}

// handlePendingInvitations lists the invitations addressed to the signed-in user's email.
func (h *WorkspaceHandler) handlePendingInvitations(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	invitations, err := h.workspaceService.ListPendingInvitations(r.Context())
	if err != nil {
		if writeServiceError(w, err, "Failed to list pending invitations") {
			return
		}
		h.logger.WithField("error", err.Error()).Error("Failed to list pending invitations")
		WriteJSONError(w, "Failed to list pending invitations", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"invitations": invitations,
	})
}

// handleJoinInvitation joins the workspace of an invitation addressed to the signed-in user.
func (h *WorkspaceHandler) handleJoinInvitation(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		InvitationID string `json:"invitation_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		WriteJSONError(w, "Invalid request body", http.StatusBadRequest)
		return
	}
	if req.InvitationID == "" {
		WriteJSONError(w, "invitation_id is required", http.StatusBadRequest)
		return
	}

	workspaceID, err := h.workspaceService.JoinInvitation(r.Context(), req.InvitationID)
	if err != nil {
		if errors.Is(err, domain.ErrInvitationUnavailable) {
			writeInvitationUnavailable(w)
			return
		}
		var limitErr *domain.ErrTeamMemberLimitReached
		if errors.As(err, &limitErr) {
			WriteJSONError(w, limitErr.Error(), http.StatusForbidden)
			return
		}
		if writeServiceError(w, err, "Failed to join workspace") {
			return
		}
		h.logger.WithField("invitation_id", req.InvitationID).WithField("error", err.Error()).Error("Failed to join workspace from invitation")
		WriteJSONError(w, "Failed to join workspace", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"status":       "success",
		"workspace_id": workspaceID,
	})
}

// handleDeleteInvitation processes the deletion of a workspace invitation
func (h *WorkspaceHandler) handleDeleteInvitation(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		InvitationID string `json:"invitation_id"`
	}

	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.logger.WithField("error", err.Error()).Error("Failed to parse delete invitation request")
		WriteJSONError(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	if req.InvitationID == "" {
		WriteJSONError(w, "invitation_id is required", http.StatusBadRequest)
		return
	}

	// Delete the invitation
	err := h.workspaceService.DeleteInvitation(r.Context(), req.InvitationID)
	if err != nil {
		if writeServiceError(w, err, "You do not have access to this workspace") {
			return
		}
		h.logger.WithField("invitation_id", req.InvitationID).WithField("error", err.Error()).Error("Failed to delete invitation")
		WriteJSONError(w, "Failed to delete invitation", http.StatusInternalServerError)
		return
	}

	// Return success response
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"status":  "success",
		"message": "Invitation deleted successfully",
	})
}
