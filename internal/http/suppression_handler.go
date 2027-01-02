package http

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/http/middleware"
	"github.com/Notifuse/notifuse/pkg/logger"
)

// SuppressionHandler serves the addresses that emails no longer go to.
type SuppressionHandler struct {
	service      domain.SuppressionService
	logger       logger.Logger
	getJWTSecret func() ([]byte, error)
}

func NewSuppressionHandler(service domain.SuppressionService, getJWTSecret func() ([]byte, error), logger logger.Logger) *SuppressionHandler {
	return &SuppressionHandler{service: service, getJWTSecret: getJWTSecret, logger: logger}
}

func (h *SuppressionHandler) RegisterRoutes(mux *http.ServeMux) {
	requireAuth := middleware.NewAuthMiddleware(h.getJWTSecret).RequireAuth()
	mux.Handle("/api/suppressions.get", requireAuth(http.HandlerFunc(h.handleGet)))
	mux.Handle("/api/suppressions.lift", requireAuth(http.HandlerFunc(h.handleLift)))
}

func (h *SuppressionHandler) handleGet(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	query := r.URL.Query()
	request := domain.SuppressionsRequest{WorkspaceID: query.Get("workspace_id"), Email: query.Get("email")}
	suppressions, err := h.service.GetSuppressions(r.Context(), request)
	if err != nil {
		h.writeError(w, err, "Failed to read the suppressions")
		return
	}
	if suppressions == nil {
		suppressions = []domain.Suppression{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"suppressions": suppressions})
}

func (h *SuppressionHandler) handleLift(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var request domain.LiftSuppressionRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		WriteJSONError(w, "Invalid request body", http.StatusBadRequest)
		return
	}
	lifted, err := h.service.LiftSuppression(r.Context(), request)
	if err != nil {
		h.writeError(w, err, "Failed to lift the suppression")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"lifted": lifted})
}

func (h *SuppressionHandler) writeError(w http.ResponseWriter, err error, failure string) {
	var invalid domain.ValidationError
	switch {
	case errors.As(err, &invalid):
		WriteJSONError(w, invalid.Error(), http.StatusBadRequest)
	case writeServiceError(w, err, "Access denied"):
	default:
		h.logger.WithField("error", err.Error()).Error(failure)
		WriteJSONError(w, failure, http.StatusInternalServerError)
	}
}
