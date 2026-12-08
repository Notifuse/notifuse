package http

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/http/middleware"
	"github.com/Notifuse/notifuse/pkg/logger"
)

// AutomationHandler handles HTTP requests for automation management
type AutomationHandler struct {
	service      domain.AutomationService
	logger       logger.Logger
	getJWTSecret func() ([]byte, error)
}

// NewAutomationHandler creates a new AutomationHandler
func NewAutomationHandler(service domain.AutomationService, getJWTSecret func() ([]byte, error), logger logger.Logger) *AutomationHandler {
	return &AutomationHandler{
		service:      service,
		logger:       logger,
		getJWTSecret: getJWTSecret,
	}
}

// RegisterRoutes registers the automation routes on the given mux
func (h *AutomationHandler) RegisterRoutes(mux *http.ServeMux) {
	authMiddleware := middleware.NewAuthMiddleware(h.getJWTSecret)
	requireAuth := authMiddleware.RequireAuth()

	// Automation CRUD
	mux.Handle("/api/automations.create", requireAuth(http.HandlerFunc(h.handleCreate)))
	mux.Handle("/api/automations.get", requireAuth(http.HandlerFunc(h.handleGet)))
	mux.Handle("/api/automations.list", requireAuth(http.HandlerFunc(h.handleList)))
	mux.Handle("/api/automations.update", requireAuth(http.HandlerFunc(h.handleUpdate)))
	mux.Handle("/api/automations.delete", requireAuth(http.HandlerFunc(h.handleDelete)))

	// Automation status management
	mux.Handle("/api/automations.activate", requireAuth(http.HandlerFunc(h.handleActivate)))
	mux.Handle("/api/automations.pause", requireAuth(http.HandlerFunc(h.handlePause)))

	// Node executions/debugging
	mux.Handle("/api/automations.nodeExecutions", requireAuth(http.HandlerFunc(h.handleGetContactNodeExecutions)))
	mux.Handle("/api/automations.nodeStats", requireAuth(http.HandlerFunc(h.handleNodeStats)))
}

func (h *AutomationHandler) handleCreate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req domain.CreateAutomationRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.logger.WithField("error", err.Error()).Error("Failed to decode request body")
		WriteJSONError(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	if err := req.Validate(); err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}

	if err := h.service.Create(r.Context(), req.WorkspaceID, req.Automation); err != nil {
		h.logger.WithField("error", err.Error()).Error("Failed to create automation")
		if writePermissionError(w, err) {
			return
		}
		// The caller's own input, such as a webhook node aimed at an internal
		// address: say why, rather than a 500 that blames the server.
		var validationErr domain.ValidationError
		if errors.As(err, &validationErr) {
			WriteJSONError(w, validationErr.Message, http.StatusBadRequest)
			return
		}
		WriteJSONError(w, "Failed to create automation", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusCreated, map[string]interface{}{
		"automation": req.Automation,
	})
}

func (h *AutomationHandler) handleGet(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req domain.GetAutomationRequest
	if err := req.FromURLParams(r.URL.Query()); err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}

	automation, err := h.service.Get(r.Context(), req.WorkspaceID, req.AutomationID)
	if err != nil {
		var notFound *domain.ErrNotFound
		if errors.As(err, &notFound) {
			h.logger.WithField("error", err.Error()).Warn("Automation not found")
		} else {
			h.logger.WithField("error", err.Error()).Error("Failed to get automation")
		}
		if writePermissionError(w, err) {
			return
		}
		if notFound != nil {
			WriteJSONError(w, "Automation not found", http.StatusNotFound)
			return
		}
		WriteJSONError(w, "Failed to get automation", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"automation": automation,
	})
}

func (h *AutomationHandler) handleList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req domain.ListAutomationsRequest
	if err := req.FromURLParams(r.URL.Query()); err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}

	automations, total, err := h.service.List(r.Context(), req.WorkspaceID, req.ToFilter())
	if err != nil {
		h.logger.WithField("error", err.Error()).Error("Failed to list automations")
		if writePermissionError(w, err) {
			return
		}
		WriteJSONError(w, "Failed to list automations", http.StatusInternalServerError)
		return
	}

	response := map[string]interface{}{
		"automations": automations,
		"total":       total,
	}
	if req.WithJourneyCounts {
		ids := make([]string, 0, len(automations))
		for _, a := range automations {
			ids = append(ids, a.ID)
		}
		counts, err := h.service.CountJourneys(r.Context(), req.WorkspaceID, ids)
		if err != nil {
			h.logger.WithField("error", err.Error()).Error("Failed to count automation journeys")
			if writePermissionError(w, err) {
				return
			}
			WriteJSONError(w, "Failed to count automation journeys", http.StatusInternalServerError)
			return
		}
		if counts == nil {
			counts = map[string]domain.JourneyCounts{}
		}
		response["journey_counts"] = counts
	}

	writeJSON(w, http.StatusOK, response)
}

// handleNodeStats answers the counters of every step of an automation, over a period or all time.
func (h *AutomationHandler) handleNodeStats(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req domain.NodeStatsRequest
	if err := req.FromURLParams(r.URL.Query()); err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}

	stats, err := h.service.GetNodeStats(r.Context(), req.WorkspaceID, req.AutomationID, req.Since, req.Until)
	if err != nil {
		if writePermissionError(w, err) {
			return
		}
		var notFound *domain.ErrNotFound
		if errors.As(err, &notFound) {
			WriteJSONError(w, "Automation not found", http.StatusNotFound)
			return
		}
		h.logger.WithField("error", err.Error()).Error("Failed to get automation node stats")
		WriteJSONError(w, "Failed to get automation node stats", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, stats)
}

func (h *AutomationHandler) handleUpdate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req domain.UpdateAutomationRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.logger.WithField("error", err.Error()).Error("Failed to decode request body")
		WriteJSONError(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	if err := req.Validate(); err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}

	if err := h.service.Update(r.Context(), req.WorkspaceID, req.Automation); err != nil {
		// A live automation changed to use a deleted list: a refusal the caller acts on, not
		// a failure to log.
		if writeDeletedListError(w, err) {
			return
		}
		h.logger.WithField("error", err.Error()).Error("Failed to update automation")
		if writePermissionError(w, err) {
			return
		}
		var validationErr domain.ValidationError
		if errors.As(err, &validationErr) {
			WriteJSONError(w, validationErr.Message, http.StatusBadRequest)
			return
		}
		// An update to a live automation regenerates its trigger, so the same
		// caller-supplied trigger configuration can fail here too.
		var conditionErr *domain.TriggerConditionError
		if errors.As(err, &conditionErr) {
			writeUpdateFailure(w, err, conditionErr.Error(), http.StatusBadRequest)
			return
		}
		// A transition that lost a race to another admin: nothing is broken and nothing
		// about the request was wrong, so this is a 409 the caller can retry after
		// reloading — not a 500 and not a 400.
		var conflictErr *domain.AutomationConflictError
		if errors.As(err, &conflictErr) {
			WriteJSONError(w, conflictErr.Error(), http.StatusConflict)
			return
		}
		if writeAutomationNotFound(w, err) {
			return
		}
		writeUpdateFailure(w, err, "Failed to update automation", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"automation": req.Automation,
	})
}

// writeAutomationNotFound answers 404 for an automation that does not exist (or was deleted),
// reporting whether it wrote the response.
func writeAutomationNotFound(w http.ResponseWriter, err error) bool {
	var notFound *domain.ErrNotFound
	if !errors.As(err, &notFound) {
		return false
	}
	WriteJSONError(w, "Automation not found", http.StatusNotFound)
	return true
}

// writeUpdateFailure answers an update that failed with message and status. An update that
// failed once it was stored, then undone by pausing the automation or not undone at all, is
// answered as the failure it is, and says what became of the automation, or the caller would
// take it for live and running what it stores. It says so in the message, and in fields a client
// reads without parsing it: paused, with the lists that kept the previous version from going
// back live when that is why, or running_previous_trigger.
func writeUpdateFailure(w http.ResponseWriter, err error, message string, status int) {
	var paused *domain.AutomationPausedError
	var undoFailed *domain.AutomationUndoFailedError
	switch {
	case errors.As(err, &paused):
		body := map[string]interface{}{
			"error":  message + "; " + paused.PauseNotice(),
			"paused": true,
		}
		if len(paused.Lists) > 0 {
			body["lists"] = paused.Lists
		}
		writeJSON(w, status, body)
	case errors.As(err, &undoFailed):
		writeJSON(w, status, map[string]interface{}{
			"error":                    message + "; " + undoFailed.UndoNotice(),
			"running_previous_trigger": true,
		})
	default:
		WriteJSONError(w, message, status)
	}
}

func (h *AutomationHandler) handleDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req domain.DeleteAutomationRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.logger.WithField("error", err.Error()).Error("Failed to decode request body")
		WriteJSONError(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	if err := req.Validate(); err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}

	if err := h.service.Delete(r.Context(), req.WorkspaceID, req.AutomationID); err != nil {
		h.logger.WithField("error", err.Error()).Error("Failed to delete automation")
		if writePermissionError(w, err) {
			return
		}
		if writeAutomationNotFound(w, err) {
			return
		}
		WriteJSONError(w, "Failed to delete automation", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"success": true,
	})
}

func (h *AutomationHandler) handleActivate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req domain.ActivateAutomationRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.logger.WithField("error", err.Error()).Error("Failed to decode request body")
		WriteJSONError(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	if err := req.Validate(); err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}

	if err := h.service.Activate(r.Context(), req.WorkspaceID, req.AutomationID); err != nil {
		// An automation that uses a deleted list: a refusal the caller acts on, not a
		// failure to log.
		if writeDeletedListError(w, err) {
			return
		}
		h.logger.WithField("error", err.Error()).Error("Failed to activate automation")
		if writePermissionError(w, err) {
			return
		}
		// The trigger configuration is the caller's input, and PostgreSQL's complaint
		// about it is the only thing that makes it diagnosable. errors.As, not a type
		// assertion: the service wraps this on its way up.
		var conditionErr *domain.TriggerConditionError
		if errors.As(err, &conditionErr) {
			WriteJSONError(w, conditionErr.Error(), http.StatusBadRequest)
			return
		}
		// A transition that lost a race to another admin: nothing is broken and nothing
		// about the request was wrong, so this is a 409 the caller can retry after
		// reloading — not a 500 and not a 400.
		var conflictErr *domain.AutomationConflictError
		if errors.As(err, &conflictErr) {
			WriteJSONError(w, conflictErr.Error(), http.StatusConflict)
			return
		}
		if writeAutomationNotFound(w, err) {
			return
		}
		// A configuration that cannot go live: the bare message, as create and update send it.
		var validationErr domain.ValidationError
		if errors.As(err, &validationErr) {
			WriteJSONError(w, validationErr.Message, http.StatusBadRequest)
			return
		}
		// An automation whose status refuses the action (409).
		if writeServiceError(w, err, "Failed to activate automation") {
			return
		}
		WriteJSONError(w, "Failed to activate automation", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"success": true,
	})
}

// writeDeletedListError answers a write that would leave an automation live on a deleted list,
// or on one that does not exist, reporting whether it wrote the response. A 400 like a trigger
// configuration that cannot be installed — the automation is what has to change — carrying the
// lists by id and name, and marking missing the ones that do not exist.
func writeDeletedListError(w http.ResponseWriter, err error) bool {
	var deletedList *domain.AutomationDeletedListError
	if !errors.As(err, &deletedList) {
		return false
	}
	writeJSON(w, http.StatusBadRequest, map[string]interface{}{
		"error": deletedList.Error(),
		"lists": deletedList.Lists,
	})
	return true
}

func (h *AutomationHandler) handlePause(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req domain.PauseAutomationRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.logger.WithField("error", err.Error()).Error("Failed to decode request body")
		WriteJSONError(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	if err := req.Validate(); err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}

	if err := h.service.Pause(r.Context(), req.WorkspaceID, req.AutomationID); err != nil {
		h.logger.WithField("error", err.Error()).Error("Failed to pause automation")
		if writePermissionError(w, err) {
			return
		}
		// A transition that lost a race to another admin: nothing is broken and nothing
		// about the request was wrong, so this is a 409 the caller can retry after
		// reloading — not a 500 and not a 400.
		var conflictErr *domain.AutomationConflictError
		if errors.As(err, &conflictErr) {
			WriteJSONError(w, conflictErr.Error(), http.StatusConflict)
			return
		}
		if writeAutomationNotFound(w, err) {
			return
		}
		// An automation whose status refuses the action (409), or whose configuration does (400).
		if writeServiceError(w, err, "Failed to pause automation") {
			return
		}
		WriteJSONError(w, "Failed to pause automation", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"success": true,
	})
}

func (h *AutomationHandler) handleGetContactNodeExecutions(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req domain.GetContactNodeExecutionsRequest
	if err := req.FromURLParams(r.URL.Query()); err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}

	contactAutomation, nodeExecutions, err := h.service.GetContactNodeExecutions(r.Context(), req.WorkspaceID, req.AutomationID, req.Contact())
	if err != nil {
		// An unknown or deleted automation, a contact it never enrolled or a contact_id nobody
		// has: 404. A contact_id given with an email its contact does not hold: 409.
		if writeServiceError(w, err, "Failed to get contact node executions") {
			return
		}
		h.logger.WithField("error", err.Error()).Error("Failed to get contact node executions")
		WriteJSONError(w, "Failed to get contact node executions", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"contact_automation": contactAutomation,
		"node_executions":    nodeExecutions,
	})
}
