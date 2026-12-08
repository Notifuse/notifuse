package http

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/http/middleware"
	"github.com/Notifuse/notifuse/pkg/logger"
)

// MissingParameterError is an error type for missing URL parameters
type MissingParameterError struct {
	Param string
}

// Error returns the error message
func (e *MissingParameterError) Error() string {
	return fmt.Sprintf("Missing parameter: %s", e.Param)
}

type BroadcastHandler struct {
	service      domain.BroadcastService
	logger       logger.Logger
	getJWTSecret func() ([]byte, error)
	isDemo       bool
}

func NewBroadcastHandler(service domain.BroadcastService, getJWTSecret func() ([]byte, error), logger logger.Logger, isDemo bool) *BroadcastHandler {
	return &BroadcastHandler{
		service:      service,
		logger:       logger,
		getJWTSecret: getJWTSecret,
		isDemo:       isDemo,
	}
}

func (h *BroadcastHandler) RegisterRoutes(mux *http.ServeMux) {
	// Create auth middleware
	authMiddleware := middleware.NewAuthMiddleware(h.getJWTSecret)
	requireAuth := authMiddleware.RequireAuth()

	restrictedInDemo := middleware.RestrictedInDemo(h.isDemo)

	// Register RPC-style endpoints with dot notation
	mux.Handle("/api/broadcasts.list", requireAuth(http.HandlerFunc(h.HandleList)))
	mux.Handle("/api/broadcasts.estimateAudience", requireAuth(http.HandlerFunc(h.HandleEstimateAudience)))
	mux.Handle("/api/broadcasts.get", requireAuth(http.HandlerFunc(h.HandleGet)))
	mux.Handle("/api/broadcasts.create", requireAuth(http.HandlerFunc(h.HandleCreate)))
	mux.Handle("/api/broadcasts.update", requireAuth(http.HandlerFunc(h.HandleUpdate)))
	mux.Handle("/api/broadcasts.schedule", restrictedInDemo(requireAuth(http.HandlerFunc(h.HandleSchedule))))
	mux.Handle("/api/broadcasts.pause", requireAuth(http.HandlerFunc(h.HandlePause)))
	mux.Handle("/api/broadcasts.resume", requireAuth(http.HandlerFunc(h.HandleResume)))
	mux.Handle("/api/broadcasts.cancel", requireAuth(http.HandlerFunc(h.HandleCancel)))
	// Blocked in demo as schedule is: a demo broadcast sent back to draft could not be scheduled again.
	mux.Handle("/api/broadcasts.unschedule", restrictedInDemo(requireAuth(http.HandlerFunc(h.HandleUnschedule))))
	mux.Handle("/api/broadcasts.retryFailed", restrictedInDemo(requireAuth(http.HandlerFunc(h.HandleRetryFailed))))
	mux.Handle("/api/broadcasts.sendToIndividual", restrictedInDemo(requireAuth(http.HandlerFunc(h.HandleSendToIndividual))))
	mux.Handle("/api/broadcasts.delete", requireAuth(http.HandlerFunc(h.HandleDelete)))
	// A/B Testing endpoints
	mux.Handle("/api/broadcasts.getTestResults", requireAuth(http.HandlerFunc(h.HandleGetTestResults)))
	mux.Handle("/api/broadcasts.selectWinner", restrictedInDemo(requireAuth(http.HandlerFunc(h.HandleSelectWinner))))
	// Global feed endpoints
	mux.Handle("/api/broadcasts.refreshGlobalFeed", requireAuth(http.HandlerFunc(h.HandleRefreshGlobalFeed)))
	// Recipient feed endpoints
	mux.Handle("/api/broadcasts.testRecipientFeed", requireAuth(http.HandlerFunc(h.HandleTestRecipientFeed)))
}

// HandleList handles the broadcast list request
func (h *BroadcastHandler) HandleList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req domain.GetBroadcastsRequest
	if err := req.FromURLParams(r.URL.Query()); err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}

	params := domain.ListBroadcastsParams{
		WorkspaceID:      req.WorkspaceID,
		Status:           domain.BroadcastStatus(req.Status),
		Search:           req.Search,
		Limit:            req.Limit,
		Offset:           req.Offset,
		WithTemplates:    req.WithTemplates,
		WithStatusCounts: req.WithStatusCounts,
		StartedAfter:     req.StartedAfter,
	}
	for _, s := range req.Statuses {
		params.Statuses = append(params.Statuses, domain.BroadcastStatus(s))
	}

	response, err := h.service.ListBroadcasts(r.Context(), params)
	if err != nil {
		if writePermissionError(w, err) {
			return
		}
		h.logger.WithField("error", err.Error()).Error("Failed to list broadcasts")
		WriteJSONError(w, "Failed to list broadcasts", http.StatusInternalServerError)
		return
	}

	// Ensure broadcasts serializes as [] (not null) when empty so the response
	// always matches the documented array shape, e.g. when a status filter or
	// search matches nothing.
	broadcasts := response.Broadcasts
	if broadcasts == nil {
		broadcasts = []*domain.Broadcast{}
	}

	body := map[string]interface{}{
		"broadcasts":  broadcasts,
		"total_count": response.TotalCount,
	}
	// When asked for, status_counts is always an object, {} when nothing matches.
	if req.WithStatusCounts {
		statusCounts := response.StatusCounts
		if statusCounts == nil {
			statusCounts = map[domain.BroadcastStatus]int{}
		}
		body["status_counts"] = statusCounts
	}
	writeJSON(w, http.StatusOK, body)
}

// HandleEstimateAudience counts the recipients a broadcast with this audience would have.
func (h *BroadcastHandler) HandleEstimateAudience(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req domain.EstimateAudienceRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		WriteJSONError(w, "Invalid request body", http.StatusBadRequest)
		return
	}
	if err := req.Validate(); err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}

	count, err := h.service.EstimateAudience(r.Context(), req.WorkspaceID, req.Audience)
	if err != nil {
		if writePermissionError(w, err) {
			return
		}
		h.logger.WithField("error", err.Error()).Error("Failed to estimate broadcast audience")
		WriteJSONError(w, "Failed to estimate audience", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"count": count})
}

// HandleGet handles the broadcast get request
func (h *BroadcastHandler) HandleGet(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req domain.GetBroadcastRequest
	if err := req.FromURLParams(r.URL.Query()); err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}

	broadcast, err := h.service.GetBroadcast(r.Context(), req.WorkspaceID, req.ID, domain.GetBroadcastOptions{WithTemplates: req.WithTemplates})
	if err != nil {
		if writePermissionError(w, err) {
			return
		}
		if _, ok := err.(*domain.ErrBroadcastNotFound); ok {
			WriteJSONError(w, "Broadcast not found", http.StatusNotFound)
			return
		}
		h.logger.WithField("error", err.Error()).Error("Failed to get broadcast")
		WriteJSONError(w, "Failed to get broadcast", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"broadcast": broadcast,
	})
}

// HandleCreate handles the broadcast create request
func (h *BroadcastHandler) HandleCreate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req domain.CreateBroadcastRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.logger.WithField("error", err.Error()).Error("Failed to decode request body")
		WriteJSONError(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	_, err := req.Validate()
	if err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}

	broadcast, err := h.service.CreateBroadcast(r.Context(), &req)
	if err != nil {
		if writePermissionError(w, err) {
			return
		}
		if writeSenderError(w, err) {
			return
		}
		h.logger.WithField("error", err.Error()).Error("Failed to create broadcast")
		WriteJSONError(w, "Failed to create broadcast", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusCreated, map[string]interface{}{
		"broadcast": broadcast,
	})
}

// HandleUpdate handles the broadcast update request
func (h *BroadcastHandler) HandleUpdate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req domain.UpdateBroadcastRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.logger.WithField("error", err.Error()).Error("Failed to decode request body")
		WriteJSONError(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	// Get the existing broadcast to pass to Validate
	existingBroadcast, err := h.service.GetBroadcast(r.Context(), req.WorkspaceID, req.ID, domain.GetBroadcastOptions{})
	if err != nil {
		if writePermissionError(w, err) {
			return
		}
		if _, ok := err.(*domain.ErrBroadcastNotFound); ok {
			WriteJSONError(w, "Broadcast not found", http.StatusNotFound)
			return
		}
		h.logger.WithField("error", err.Error()).Error("Failed to get existing broadcast")
		WriteJSONError(w, "Failed to get existing broadcast", http.StatusInternalServerError)
		return
	}

	_, err = req.Validate(existingBroadcast)
	if err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}

	updatedBroadcast, err := h.service.UpdateBroadcast(r.Context(), &req)
	if err != nil {
		if writePermissionError(w, err) {
			return
		}
		if writeSenderError(w, err) {
			return
		}
		h.logger.WithField("error", err.Error()).Error("Failed to update broadcast")
		WriteJSONError(w, "Failed to update broadcast", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"broadcast": updatedBroadcast,
	})
}

// HandleSchedule handles the broadcast schedule request
func (h *BroadcastHandler) HandleSchedule(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req domain.ScheduleBroadcastRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.logger.WithField("error", err.Error()).Error("Failed to decode request body")
		WriteJSONError(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	if err := req.Validate(); err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}

	err := h.service.ScheduleBroadcast(r.Context(), &req)
	if err != nil {
		if writeServiceError(w, err, "Failed to schedule broadcast") {
			return
		}
		if writeSenderError(w, err) {
			return
		}
		if _, ok := err.(*domain.ErrBroadcastNotFound); ok {
			WriteJSONError(w, "Broadcast not found", http.StatusNotFound)
			return
		}
		h.logger.WithField("error", err.Error()).Error("Failed to schedule broadcast")
		WriteJSONError(w, "Failed to schedule broadcast", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"success": true,
	})
}

// HandleRetryFailed handles the POST /api/broadcasts.retryFailed request
func (h *BroadcastHandler) HandleRetryFailed(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req domain.RetryFailedBroadcastRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.logger.WithField("error", err.Error()).Error("Failed to decode request body")
		WriteJSONError(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	if err := req.Validate(); err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}

	requeued, err := h.service.RetryFailedRecipients(r.Context(), &req)
	if err != nil {
		if writePermissionError(w, err) {
			return
		}
		if _, ok := err.(*domain.ErrBroadcastNotFound); ok {
			WriteJSONError(w, "Broadcast not found", http.StatusNotFound)
			return
		}
		// Only a refusal about the broadcast's own state is the caller's to fix, and
		// only its reason is safe to echo back. Anything else is ours, and answering
		// 400 for it would tell an API client its request was wrong when the database
		// was simply unreachable.
		if notAllowed, ok := err.(*domain.ErrBroadcastRetryNotAllowed); ok {
			WriteJSONError(w, notAllowed.Reason, http.StatusBadRequest)
			return
		}
		h.logger.WithField("error", err.Error()).Error("Failed to retry failed recipients")
		WriteJSONError(w, "Failed to retry failed recipients", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"status":   "success",
		"requeued": requeued,
	})
}

// HandlePause handles the broadcast pause request
func (h *BroadcastHandler) HandlePause(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req domain.PauseBroadcastRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.logger.WithField("error", err.Error()).Error("Failed to decode request body")
		WriteJSONError(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	if err := req.Validate(); err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}

	err := h.service.PauseBroadcast(r.Context(), &req)
	if err != nil {
		if writeServiceError(w, err, "Failed to pause broadcast") {
			return
		}
		if _, ok := err.(*domain.ErrBroadcastNotFound); ok {
			WriteJSONError(w, "Broadcast not found", http.StatusNotFound)
			return
		}
		h.logger.WithField("error", err.Error()).Error("Failed to pause broadcast")
		WriteJSONError(w, "Failed to pause broadcast", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"success": true,
	})
}

// HandleResume handles the broadcast resume request
func (h *BroadcastHandler) HandleResume(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req domain.ResumeBroadcastRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.logger.WithField("error", err.Error()).Error("Failed to decode request body")
		WriteJSONError(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	if err := req.Validate(); err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}

	err := h.service.ResumeBroadcast(r.Context(), &req)
	if err != nil {
		if writeServiceError(w, err, "Failed to resume broadcast") {
			return
		}
		if writeSenderError(w, err) {
			return
		}
		if _, ok := err.(*domain.ErrBroadcastNotFound); ok {
			WriteJSONError(w, "Broadcast not found", http.StatusNotFound)
			return
		}
		h.logger.WithField("error", err.Error()).Error("Failed to resume broadcast")
		WriteJSONError(w, "Failed to resume broadcast", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"success": true,
	})
}

// HandleCancel handles the broadcast cancel request
func (h *BroadcastHandler) HandleCancel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req domain.CancelBroadcastRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.logger.WithField("error", err.Error()).Error("Failed to decode request body")
		WriteJSONError(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	if err := req.Validate(); err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}

	err := h.service.CancelBroadcast(r.Context(), &req)
	if err != nil {
		if writeServiceError(w, err, "Failed to cancel broadcast") {
			return
		}
		if _, ok := err.(*domain.ErrBroadcastNotFound); ok {
			WriteJSONError(w, "Broadcast not found", http.StatusNotFound)
			return
		}
		h.logger.WithField("error", err.Error()).Error("Failed to cancel broadcast")
		WriteJSONError(w, "Failed to cancel broadcast", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"success": true,
	})
}

// HandleUnschedule sends a scheduled broadcast whose sending has not started back to draft.
// A broadcast that has started sending, or is not scheduled, answers 400 with the reason.
func (h *BroadcastHandler) HandleUnschedule(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req domain.UnscheduleBroadcastRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		WriteJSONError(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	if err := req.Validate(); err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}

	if err := h.service.UnscheduleBroadcast(r.Context(), &req); err != nil {
		if writePermissionError(w, err) {
			return
		}
		var notFound *domain.ErrBroadcastNotFound
		if errors.As(err, &notFound) {
			WriteJSONError(w, "Broadcast not found", http.StatusNotFound)
			return
		}
		var validationErr domain.ValidationError
		if errors.As(err, &validationErr) {
			WriteJSONError(w, validationErr.Message, http.StatusBadRequest)
			return
		}
		h.logger.WithField("error", err.Error()).Error("Failed to send the broadcast back to draft")
		WriteJSONError(w, "Failed to send the broadcast back to draft", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"success": true,
	})
}

// HandleSendToIndividual handles the broadcast send to individual request
func (h *BroadcastHandler) HandleSendToIndividual(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req domain.SendToIndividualRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.logger.WithField("error", err.Error()).Error("Failed to decode request body")
		WriteJSONError(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	if err := req.Validate(); err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}

	err := h.service.SendToIndividual(r.Context(), &req)
	if err != nil {
		if writeServiceError(w, err, "Failed to send broadcast to individual") {
			return
		}
		if writeSenderError(w, err) {
			return
		}
		if writeTemplateRenderError(w, err) {
			return
		}
		if _, ok := err.(*domain.ErrBroadcastNotFound); ok {
			WriteJSONError(w, "Broadcast not found", http.StatusNotFound)
			return
		}
		h.logger.WithField("error", err.Error()).Error("Failed to send broadcast to individual")
		WriteJSONError(w, "Failed to send broadcast to individual", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"success": true,
	})
}

// HandleDelete handles the broadcast delete request
func (h *BroadcastHandler) HandleDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req domain.DeleteBroadcastRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.logger.WithField("error", err.Error()).Error("Failed to decode request body")
		WriteJSONError(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	if err := req.Validate(); err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}

	err := h.service.DeleteBroadcast(r.Context(), &req)
	if err != nil {
		if writeServiceError(w, err, "Failed to delete broadcast") {
			return
		}
		if _, ok := err.(*domain.ErrBroadcastNotFound); ok {
			WriteJSONError(w, "Broadcast not found", http.StatusNotFound)
			return
		}
		h.logger.WithField("error", err.Error()).Error("Failed to delete broadcast")
		WriteJSONError(w, "Failed to delete broadcast", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"success": true,
	})
}

// HandleGetTestResults handles the A/B test results request
func (h *BroadcastHandler) HandleGetTestResults(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req domain.GetTestResultsRequest
	if err := req.FromURLParams(r.URL.Query()); err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}

	if err := req.Validate(); err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}

	results, err := h.service.GetTestResults(r.Context(), req.WorkspaceID, req.ID)
	if err != nil {
		if writePermissionError(w, err) {
			return
		}
		h.logger.WithFields(map[string]interface{}{
			"workspace_id": req.WorkspaceID,
			"broadcast_id": req.ID,
			"error":        err.Error(),
		}).Error("Failed to get test results")
		WriteJSONError(w, "Failed to get test results", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, results)
}

// HandleSelectWinner handles the winner selection request
func (h *BroadcastHandler) HandleSelectWinner(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req domain.SelectWinnerRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.logger.WithField("error", err.Error()).Error("Failed to decode request body")
		WriteJSONError(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	if err := req.Validate(); err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}

	err := h.service.SelectWinner(r.Context(), req.WorkspaceID, req.ID, req.TemplateID)
	if err != nil {
		if writeServiceError(w, err, "Failed to select winner") {
			return
		}
		var notFound *domain.ErrBroadcastNotFound
		if errors.As(err, &notFound) {
			WriteJSONError(w, "Broadcast not found", http.StatusNotFound)
			return
		}
		h.logger.WithFields(map[string]interface{}{
			"workspace_id": req.WorkspaceID,
			"broadcast_id": req.ID,
			"template_id":  req.TemplateID,
			"error":        err.Error(),
		}).Error("Failed to select winner")
		WriteJSONError(w, "Failed to select winner", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"success": true,
	})
}

// HandleRefreshGlobalFeed handles the POST /api/broadcasts.refreshGlobalFeed request
func (h *BroadcastHandler) HandleRefreshGlobalFeed(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req domain.RefreshGlobalFeedRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.logger.WithField("error", err.Error()).Error("Failed to decode request body")
		WriteJSONError(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	if err := req.Validate(); err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}

	response, err := h.service.RefreshGlobalFeed(r.Context(), &req)
	if err != nil {
		// Check for specific error types
		if writePermissionError(w, err) {
			return
		}
		if _, ok := err.(*domain.ErrBroadcastNotFound); ok {
			WriteJSONError(w, "Broadcast not found", http.StatusNotFound)
			return
		}
		h.logger.WithField("error", err.Error()).Error("Failed to refresh global feed")
		WriteJSONError(w, "Failed to refresh global feed", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, response)
}

// HandleTestRecipientFeed handles the POST /api/broadcasts.testRecipientFeed request
func (h *BroadcastHandler) HandleTestRecipientFeed(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req domain.TestRecipientFeedRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.logger.WithField("error", err.Error()).Error("Failed to decode request body")
		WriteJSONError(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	if err := req.Validate(); err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}

	response, err := h.service.TestRecipientFeed(r.Context(), &req)
	if err != nil {
		// Check for specific error types: a permission error, or a contact id that
		// designates nobody (404) or a contact that does not hold the address given (409).
		if writeServiceError(w, err, "Failed to test recipient feed") {
			return
		}
		if _, ok := err.(*domain.ErrBroadcastNotFound); ok {
			WriteJSONError(w, "Broadcast not found", http.StatusNotFound)
			return
		}
		if _, ok := err.(*domain.ErrContactNotFoundForFeed); ok {
			WriteJSONError(w, "Contact not found", http.StatusNotFound)
			return
		}
		h.logger.WithField("error", err.Error()).Error("Failed to test recipient feed")
		WriteJSONError(w, "Failed to test recipient feed", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, response)
}

// writeSenderError answers 400 when a broadcast chooses a sender the marketing email integration
// does not have: the caller fixes it by choosing another sender. The service reports that as a
// domain.ValidationError, or as domain.ErrSenderNotFound on a send to one recipient; any
// ValidationError is the caller's input, so all of them answer 400. It reports whether it wrote.
func writeSenderError(w http.ResponseWriter, err error) bool {
	var validationErr domain.ValidationError
	if errors.As(err, &validationErr) {
		WriteJSONError(w, validationErr.Error(), http.StatusBadRequest)
		return true
	}
	if errors.Is(err, domain.ErrSenderNotFound) {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return true
	}
	return false
}
