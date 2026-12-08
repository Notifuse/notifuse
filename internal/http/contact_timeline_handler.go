package http

import (
	"net/http"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/http/middleware"
	"github.com/Notifuse/notifuse/pkg/logger"
	"github.com/Notifuse/notifuse/pkg/tracing"
)

// ContactTimelineHandler handles HTTP requests for contact timeline
type ContactTimelineHandler struct {
	service      domain.ContactTimelineService
	authService  domain.AuthService
	logger       logger.Logger
	getJWTSecret func() ([]byte, error)
	tracer       tracing.Tracer
}

// NewContactTimelineHandler creates a new contact timeline handler
func NewContactTimelineHandler(
	service domain.ContactTimelineService,
	authService domain.AuthService,
	getJWTSecret func() ([]byte, error),
	logger logger.Logger,
) *ContactTimelineHandler {
	return &ContactTimelineHandler{
		service:      service,
		authService:  authService,
		logger:       logger,
		getJWTSecret: getJWTSecret,
		tracer:       tracing.GetTracer(),
	}
}

// NewContactTimelineHandlerWithTracer creates a new contact timeline handler with a custom tracer
func NewContactTimelineHandlerWithTracer(
	service domain.ContactTimelineService,
	authService domain.AuthService,
	getJWTSecret func() ([]byte, error),
	logger logger.Logger,
	tracer tracing.Tracer,
) *ContactTimelineHandler {
	return &ContactTimelineHandler{
		service:      service,
		authService:  authService,
		logger:       logger,
		getJWTSecret: getJWTSecret,
		tracer:       tracer,
	}
}

// RegisterRoutes registers the contact timeline HTTP endpoints
func (h *ContactTimelineHandler) RegisterRoutes(mux *http.ServeMux) {
	// Create auth middleware
	authMiddleware := middleware.NewAuthMiddleware(h.getJWTSecret)
	requireAuth := authMiddleware.RequireAuth()

	// Register RPC-style endpoints with dot notation
	mux.Handle("/api/timeline.list", requireAuth(http.HandlerFunc(h.handleList)))
}

// handleList handles requests to list contact timeline with pagination
func (h *ContactTimelineHandler) handleList(w http.ResponseWriter, r *http.Request) {
	// codecov:ignore:start
	ctx, span := h.tracer.StartSpan(r.Context(), "ContactTimelineHandler.handleList")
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

	// Parse and validate request parameters
	var req domain.TimelineListRequest
	if err := req.FromQuery(r.URL.Query()); err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}

	// Authenticate user for the workspace, so a caller who is not a member gets a
	// 401 rather than the service's generic failure. The service authenticates
	// again and owns the permission check; this call seeds the context it reuses.
	var err error
	ctx, _, _, err = h.authService.AuthenticateUserForWorkspace(ctx, req.WorkspaceID)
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

	// Call service to get the timeline entries
	entries, nextCursor, err := h.service.List(ctx, req.WorkspaceID, req.Contact(), req.Limit, req.Cursor, req.EntityTypes)
	if err != nil {
		// codecov:ignore:start
		h.logger.Error(err.Error())
		if span != nil {
			h.tracer.MarkSpanError(ctx, err)
		}
		// codecov:ignore:end
		// A contact_id nobody has answers 404, and one given with an email its contact
		// does not hold 409.
		if writeServiceError(w, err, "Insufficient permissions") {
			return
		}
		WriteJSONError(w, "Failed to list timeline entries", http.StatusInternalServerError)
		return
	}

	// Return JSON response
	response := domain.TimelineListResponse{
		Timeline:   entries,
		NextCursor: nextCursor,
	}
	writeJSON(w, http.StatusOK, response)
}
