package http

import (
	"errors"
	"net/http"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/http/middleware"
	"github.com/Notifuse/notifuse/pkg/logger"
)

// SendingStatusHandler serves how the email integrations do. Only the console reads it: it is not
// part of the public API.
type SendingStatusHandler struct {
	service      domain.SendingStatusService
	logger       logger.Logger
	getJWTSecret func() ([]byte, error)
}

func NewSendingStatusHandler(service domain.SendingStatusService, getJWTSecret func() ([]byte, error), logger logger.Logger) *SendingStatusHandler {
	return &SendingStatusHandler{service: service, getJWTSecret: getJWTSecret, logger: logger}
}

func (h *SendingStatusHandler) RegisterRoutes(mux *http.ServeMux) {
	requireAuth := middleware.NewAuthMiddleware(h.getJWTSecret).RequireAuth()
	mux.Handle("/api/workspaces.sendingStatus", requireAuth(http.HandlerFunc(h.handleGet)))
}

func (h *SendingStatusHandler) handleGet(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	status, err := h.service.GetSendingStatus(r.Context(), r.URL.Query().Get("workspace_id"))
	if err != nil {
		var invalid domain.ValidationError
		switch {
		case errors.As(err, &invalid):
			WriteJSONError(w, invalid.Error(), http.StatusBadRequest)
		case writeServiceError(w, err, "Access denied"):
		default:
			h.logger.WithField("error", err.Error()).Error("Failed to read the sending status")
			WriteJSONError(w, "Failed to read the sending status", http.StatusInternalServerError)
		}
		return
	}
	writeJSON(w, http.StatusOK, status)
}
