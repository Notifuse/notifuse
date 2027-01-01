package http

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/http/middleware"
	"github.com/Notifuse/notifuse/pkg/logger"
	"github.com/Notifuse/notifuse/pkg/tracing"
)

// MessageHistoryHandler handles HTTP requests for message history
type MessageHistoryHandler struct {
	service      domain.MessageHistoryService
	authService  domain.AuthService
	logger       logger.Logger
	getJWTSecret func() ([]byte, error)
	tracer       tracing.Tracer
}

// NewMessageHistoryHandler creates a new message history handler
func NewMessageHistoryHandler(
	service domain.MessageHistoryService,
	authService domain.AuthService,
	getJWTSecret func() ([]byte, error),
	logger logger.Logger,
) *MessageHistoryHandler {
	return &MessageHistoryHandler{
		service:      service,
		authService:  authService,
		logger:       logger,
		getJWTSecret: getJWTSecret,
		tracer:       tracing.GetTracer(),
	}
}

// NewMessageHistoryHandlerWithTracer creates a new message history handler with a custom tracer
func NewMessageHistoryHandlerWithTracer(
	service domain.MessageHistoryService,
	authService domain.AuthService,
	getJWTSecret func() ([]byte, error),
	logger logger.Logger,
	tracer tracing.Tracer,
) *MessageHistoryHandler {
	return &MessageHistoryHandler{
		service:      service,
		authService:  authService,
		logger:       logger,
		getJWTSecret: getJWTSecret,
		tracer:       tracer,
	}
}

// RegisterRoutes registers the message history HTTP endpoints
func (h *MessageHistoryHandler) RegisterRoutes(mux *http.ServeMux) {
	// Create auth middleware
	authMiddleware := middleware.NewAuthMiddleware(h.getJWTSecret)
	requireAuth := authMiddleware.RequireAuth()

	// Register RPC-style endpoints with dot notation
	mux.Handle("/api/messages.list", requireAuth(http.HandlerFunc(h.handleList)))
	mux.Handle("/api/messages.count", requireAuth(http.HandlerFunc(h.handleCount)))
	mux.Handle("/api/messages.relaunch", requireAuth(http.HandlerFunc(h.handleRelaunch)))
	mux.Handle("/api/messages.broadcastStats", requireAuth(http.HandlerFunc(h.handleBroadcastStats)))
	mux.Handle("/api/messages.broadcastVariationStats", requireAuth(http.HandlerFunc(h.handleBroadcastVariationStats)))
	mux.Handle("/api/messages.broadcastLinkStats", requireAuth(http.HandlerFunc(h.handleBroadcastLinkStats)))
}

// relaunchRefusal is the 409 answer of messages.relaunch.
type relaunchRefusal struct {
	Error  string `json:"error"`
	Reason string `json:"reason"`
}

// handleRelaunch sends again a message that failed.
func (h *MessageHistoryHandler) handleRelaunch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req domain.RelaunchMessageRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		WriteJSONError(w, "Invalid request body", http.StatusBadRequest)
		return
	}
	if err := req.Validate(); err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}

	result, err := h.service.RelaunchMessage(r.Context(), req.WorkspaceID, req.ID)
	var refused *domain.ErrRelaunchRefused
	switch {
	case err == nil:
		answer := map[string]any{"message_id": result.MessageID, "status": result.Status}
		if result.PossibleDuplicate {
			answer["possible_duplicate"] = true
		}
		writeJSON(w, http.StatusOK, answer)
	case errors.As(err, &refused):
		writeJSON(w, http.StatusConflict, relaunchRefusal{Error: refused.Error(), Reason: refused.Reason})
	case errors.Is(err, domain.ErrMessageHistoryNotFound):
		WriteJSONError(w, "Message not found", http.StatusNotFound)
	case writeServiceError(w, err, "Access denied"):
	default:
		h.logger.WithField("error", err.Error()).Error("Failed to send a message again")
		WriteJSONError(w, "Failed to send the message again", http.StatusInternalServerError)
	}
}

// handleList handles requests to list message history with pagination and filtering
func (h *MessageHistoryHandler) handleList(w http.ResponseWriter, r *http.Request) {
	// codecov:ignore:start
	ctx, span := h.tracer.StartSpan(r.Context(), "MessageHistoryHandler.handleList")
	defer func() {
		if span != nil {
			h.tracer.EndSpan(span, nil)
		}
	}()
	// codecov:ignore:end

	// Only accept GET requests
	if r.Method != http.MethodGet {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Get workspace ID from query parameters
	workspaceID := r.URL.Query().Get("workspace_id")
	if workspaceID == "" {
		WriteJSONError(w, "Missing workspace ID", http.StatusBadRequest)
		return
	}

	// Authenticate user for the workspace
	var err error
	ctx, _, _, err = h.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
	if err != nil {
		// codecov:ignore:start
		h.logger.Error(err.Error())
		if span != nil {
			h.tracer.MarkSpanError(ctx, err)
		}
		// codecov:ignore:end
		// A dead session answers 401, a refusal 403 (two_factor_required included), and
		// anything else, such as a database that did not answer, 500: a 401 would sign
		// the console out.
		if !writeServiceError(w, err, "Access denied") {
			WriteJSONError(w, "Failed to authenticate", http.StatusInternalServerError)
		}
		return
	}

	// Create and parse query parameters
	var params domain.MessageListParams
	if err := params.FromQuery(r.URL.Query()); err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}

	// Call service to get the messages with pagination and filtering
	result, err := h.service.ListMessages(ctx, workspaceID, params)
	if err != nil {
		if writePermissionError(w, err) {
			return
		}
		if errors.Is(err, domain.ErrInvalidCursor) {
			WriteJSONError(w, err.Error(), http.StatusBadRequest)
			return
		}
		// codecov:ignore:start
		h.logger.Error(err.Error())
		if span != nil {
			h.tracer.MarkSpanError(ctx, err)
		}
		// codecov:ignore:end
		WriteJSONError(w, "Failed to list messages", http.StatusInternalServerError)
		return
	}

	// Return JSON response
	writeJSON(w, http.StatusOK, result)
}

// handleCount counts the messages matching the filters of messages.list, in total and by
// status. cursor and limit are ignored; the filter must be bounded by created_after or an
// indexed filter.
func (h *MessageHistoryHandler) handleCount(w http.ResponseWriter, r *http.Request) {
	// codecov:ignore:start
	ctx, span := h.tracer.StartSpan(r.Context(), "MessageHistoryHandler.handleCount")
	defer func() {
		if span != nil {
			h.tracer.EndSpan(span, nil)
		}
	}()
	// codecov:ignore:end

	if r.Method != http.MethodGet {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	workspaceID := r.URL.Query().Get("workspace_id")
	if workspaceID == "" {
		WriteJSONError(w, "Missing workspace ID", http.StatusBadRequest)
		return
	}

	var err error
	ctx, _, _, err = h.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
	if err != nil {
		// codecov:ignore:start
		h.logger.Error(err.Error())
		if span != nil {
			h.tracer.MarkSpanError(ctx, err)
		}
		// codecov:ignore:end
		// A dead session answers 401, a refusal 403 (two_factor_required included), and
		// anything else, such as a database that did not answer, 500: a 401 would sign
		// the console out.
		if !writeServiceError(w, err, "Access denied") {
			WriteJSONError(w, "Failed to authenticate", http.StatusInternalServerError)
		}
		return
	}

	filter, err := domain.ParseMessageCountQuery(r.URL.Query())
	if err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}

	counts, err := h.service.CountMessages(ctx, workspaceID, filter)
	if err != nil {
		if writePermissionError(w, err) {
			return
		}
		// codecov:ignore:start
		h.logger.Error(err.Error())
		if span != nil {
			h.tracer.MarkSpanError(ctx, err)
		}
		// codecov:ignore:end
		WriteJSONError(w, "Failed to count messages", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, counts)
}

func (h *MessageHistoryHandler) handleBroadcastStats(w http.ResponseWriter, r *http.Request) {
	// codecov:ignore:start
	ctx, span := h.tracer.StartSpan(r.Context(), "MessageHistoryHandler.handleBroadcastStats")
	defer func() {
		if span != nil {
			h.tracer.EndSpan(span, nil)
		}
	}()
	// codecov:ignore:end

	if r.Method != http.MethodGet {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	broadcastID := r.URL.Query().Get("broadcast_id")
	if broadcastID == "" {
		WriteJSONError(w, "broadcast_id is required", http.StatusBadRequest)
		return
	}

	workspaceID := r.URL.Query().Get("workspace_id")
	if workspaceID == "" {
		WriteJSONError(w, "workspace_id is required", http.StatusBadRequest)
		return
	}

	stats, err := h.service.GetBroadcastStats(ctx, workspaceID, broadcastID)
	if err != nil {
		if writePermissionError(w, err) {
			return
		}
		h.logger.WithField("error", err.Error()).Error("Failed to get stats")
		WriteJSONError(w, "Failed to get stats", http.StatusInternalServerError)
		return
	}

	// The map is built by hand, so the struct's omitempty does not apply: a nil
	// pointer here would serialise as "queue": null, which the console types as
	// impossible. Leave the key out instead, so absent stays absent.
	response := map[string]interface{}{
		"broadcast_id": broadcastID,
		"stats":        stats.Stats,
	}
	if stats.Queue != nil {
		response["queue"] = stats.Queue
	}
	writeJSON(w, http.StatusOK, response)
}

func (h *MessageHistoryHandler) handleBroadcastVariationStats(w http.ResponseWriter, r *http.Request) {
	// codecov:ignore:start
	ctx, span := h.tracer.StartSpan(r.Context(), "MessageHistoryHandler.handleBroadcastVariationStats")
	defer func() {
		if span != nil {
			h.tracer.EndSpan(span, nil)
		}
	}()
	// codecov:ignore:end

	if r.Method != http.MethodGet {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	broadcastID := r.URL.Query().Get("broadcast_id")
	if broadcastID == "" {
		WriteJSONError(w, "broadcast_id is required", http.StatusBadRequest)
		return
	}

	workspaceID := r.URL.Query().Get("workspace_id")
	if workspaceID == "" {
		WriteJSONError(w, "workspace_id is required", http.StatusBadRequest)
		return
	}

	templateID := r.URL.Query().Get("template_id")
	if templateID == "" {
		WriteJSONError(w, "template_id is required", http.StatusBadRequest)
		return
	}

	stats, err := h.service.GetBroadcastVariationStats(ctx, workspaceID, broadcastID, templateID)
	if err != nil {
		if writePermissionError(w, err) {
			return
		}
		h.logger.WithField("error", err.Error()).Error("Failed to get variation stats")
		WriteJSONError(w, "Failed to get variation stats", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"broadcast_id": broadcastID,
		"template_id":  templateID,
		"stats":        stats,
	})
}

func (h *MessageHistoryHandler) handleBroadcastLinkStats(w http.ResponseWriter, r *http.Request) {
	// codecov:ignore:start
	ctx, span := h.tracer.StartSpan(r.Context(), "MessageHistoryHandler.handleBroadcastLinkStats")
	defer func() {
		if span != nil {
			h.tracer.EndSpan(span, nil)
		}
	}()
	// codecov:ignore:end

	if r.Method != http.MethodGet {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	broadcastID := r.URL.Query().Get("broadcast_id")
	if broadcastID == "" {
		WriteJSONError(w, "broadcast_id is required", http.StatusBadRequest)
		return
	}

	workspaceID := r.URL.Query().Get("workspace_id")
	if workspaceID == "" {
		WriteJSONError(w, "workspace_id is required", http.StatusBadRequest)
		return
	}

	// Optional: scope the breakdown to a single A/B variation. Empty ⇒ whole broadcast.
	templateID := r.URL.Query().Get("template_id")

	linkStats, err := h.service.GetBroadcastLinkStats(ctx, workspaceID, broadcastID, templateID)
	if err != nil {
		if writePermissionError(w, err) {
			return
		}
		h.logger.WithField("error", err.Error()).Error("Failed to get link stats")
		WriteJSONError(w, "Failed to get link stats", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"link_stats": linkStats,
	})
}
