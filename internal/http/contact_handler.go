package http

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/http/middleware"
	"github.com/Notifuse/notifuse/pkg/logger"
)

type ContactHandler struct {
	service      domain.ContactService
	logger       logger.Logger
	getJWTSecret func() ([]byte, error)
}

func NewContactHandler(service domain.ContactService, getJWTSecret func() ([]byte, error), logger logger.Logger) *ContactHandler {
	return &ContactHandler{
		service:      service,
		getJWTSecret: getJWTSecret,
		logger:       logger,
	}
}

func (h *ContactHandler) RegisterRoutes(mux *http.ServeMux) {
	// Create auth middleware
	authMiddleware := middleware.NewAuthMiddleware(h.getJWTSecret)
	requireAuth := authMiddleware.RequireAuth()

	// Register RPC-style endpoints with dot notation
	mux.Handle("/api/contacts.list", requireAuth(http.HandlerFunc(h.handleList)))
	mux.Handle("/api/contacts.count", requireAuth(http.HandlerFunc(h.handleCount)))
	mux.Handle("/api/contacts.getByEmail", requireAuth(http.HandlerFunc(h.handleGetByEmail)))
	mux.Handle("/api/contacts.getByExternalID", requireAuth(http.HandlerFunc(h.handleGetByExternalID)))
	mux.Handle("/api/contacts.getByID", requireAuth(http.HandlerFunc(h.handleGetByID)))
	mux.Handle("/api/contacts.delete", requireAuth(http.HandlerFunc(h.handleDelete)))
	mux.Handle("/api/contacts.import", requireAuth(http.HandlerFunc(h.handleImport)))
	mux.Handle("/api/contacts.upsert", requireAuth(http.HandlerFunc(h.handleUpsert)))
}

func (h *ContactHandler) handleList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Convert to domain request
	domainReq := &domain.GetContactsRequest{}
	if err := domainReq.FromQueryParams(r.URL.Query()); err != nil {
		WriteJSONError(w, fmt.Sprintf("Invalid request: %v", err), http.StatusBadRequest)
		return
	}

	// Validate and set defaults (e.g. default limit)
	if err := domainReq.Validate(); err != nil {
		WriteJSONError(w, fmt.Sprintf("Invalid request: %v", err), http.StatusBadRequest)
		return
	}

	// Get contacts from service
	response, err := h.service.GetContacts(r.Context(), domainReq)
	if err != nil {
		h.logger.Error(fmt.Sprintf("Failed to get contacts: %v", err))
		if writeServiceError(w, err, "You do not have access to this workspace") {
			return
		}
		WriteJSONError(w, "Failed to get contacts", http.StatusInternalServerError)
		return
	}

	var body interface{} = response
	if domainReq.WithCompanies {
		withCompanies, err := h.service.ContactsWithCompanies(r.Context(), domainReq.WorkspaceID, response.Contacts)
		if err != nil {
			h.logger.Error(fmt.Sprintf("Failed to read the contacts' companies: %v", err))
			if writeServiceError(w, err, "You do not have access to this workspace") {
				return
			}
			WriteJSONError(w, "Failed to get contacts", http.StatusInternalServerError)
			return
		}
		body = contactsWithCompaniesResponse{Contacts: withCompanies, NextCursor: response.NextCursor}
	}

	// Write response
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(body); err != nil {
		// The status line and part of the body are already on the wire, so this
		// cannot answer with an error status — log it and let the truncated body
		// fail the client's parse.
		h.logger.Error(fmt.Sprintf("Failed to encode response: %v", err))
	}
}

// contactsWithCompaniesResponse is contacts.list with with_companies: the cursor is left out
// on the last page, as without it.
type contactsWithCompaniesResponse struct {
	Contacts   []*domain.ContactWithCompanies `json:"contacts"`
	NextCursor string                         `json:"next_cursor,omitempty"`
}

func (h *ContactHandler) handleCount(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Get workspace_id from query params
	workspaceID := r.URL.Query().Get("workspace_id")
	if workspaceID == "" {
		WriteJSONError(w, "Missing workspace ID", http.StatusBadRequest)
		return
	}

	count, err := h.service.CountContacts(r.Context(), workspaceID)
	if err != nil {
		h.logger.WithField("error", err.Error()).Error("Failed to count contacts")
		if writeServiceError(w, err, "You do not have access to this workspace") {
			return
		}
		WriteJSONError(w, "Failed to count contacts", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"total_contacts": count,
	})
}

func (h *ContactHandler) handleGetByEmail(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Get email from query params
	workspaceID := r.URL.Query().Get("workspace_id")
	if workspaceID == "" {
		WriteJSONError(w, "Missing workspace ID", http.StatusBadRequest)
		return
	}
	email := r.URL.Query().Get("email")
	if email == "" {
		WriteJSONError(w, "Missing email", http.StatusBadRequest)
		return
	}

	contact, err := h.service.GetContactByEmail(r.Context(), workspaceID, email)
	if err != nil {
		if strings.Contains(err.Error(), "contact not found") {
			WriteJSONError(w, "Contact not found", http.StatusNotFound)
			return
		}
		h.logger.WithField("error", err.Error()).Error("Failed to get contact by email")
		if writeServiceError(w, err, "You do not have access to this workspace") {
			return
		}
		WriteJSONError(w, "Failed to get contact by email", http.StatusInternalServerError)
		return
	}

	h.writeContactWithCompanies(w, r, workspaceID, contact)
}

func (h *ContactHandler) handleGetByExternalID(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Get external ID from query params
	workspaceID := r.URL.Query().Get("workspace_id")
	if workspaceID == "" {
		WriteJSONError(w, "Missing workspace ID", http.StatusBadRequest)
		return
	}
	externalID := r.URL.Query().Get("external_id")
	if externalID == "" {
		WriteJSONError(w, "Missing external ID", http.StatusBadRequest)
		return
	}

	contact, err := h.service.GetContactByExternalID(r.Context(), workspaceID, externalID)
	if err != nil {
		if strings.Contains(err.Error(), "contact not found") {
			WriteJSONError(w, "Contact not found", http.StatusNotFound)
			return
		}
		h.logger.WithField("error", err.Error()).Error("Failed to get contact by external ID")
		if writeServiceError(w, err, "You do not have access to this workspace") {
			return
		}
		WriteJSONError(w, "Failed to get contact by external ID", http.StatusInternalServerError)
		return
	}

	h.writeContactWithCompanies(w, r, workspaceID, contact)
}

// handleGetByID returns the contact that has this id. The id of a contact never changes:
// its email and its external_id can.
func (h *ContactHandler) handleGetByID(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	workspaceID := r.URL.Query().Get("workspace_id")
	if workspaceID == "" {
		WriteJSONError(w, "Missing workspace ID", http.StatusBadRequest)
		return
	}
	id := r.URL.Query().Get("id")
	if id == "" {
		WriteJSONError(w, "Missing contact id", http.StatusBadRequest)
		return
	}

	contact, err := h.service.GetContactByID(r.Context(), workspaceID, id)
	if err != nil {
		// A missing contact answers 404 through writeServiceError, and is not a failure.
		if !errors.Is(err, domain.ErrContactNotFound) {
			h.logger.WithField("error", err.Error()).Error("Failed to get contact by id")
		}
		if writeServiceError(w, err, "You do not have access to this workspace") {
			return
		}
		WriteJSONError(w, "Failed to get contact by id", http.StatusInternalServerError)
		return
	}

	h.writeContactWithCompanies(w, r, workspaceID, contact)
}

// writeContactWithCompanies answers a contact read with the contact and its companies.
func (h *ContactHandler) writeContactWithCompanies(w http.ResponseWriter, r *http.Request, workspaceID string, contact *domain.Contact) {
	withCompanies, err := h.service.ContactsWithCompanies(r.Context(), workspaceID, []*domain.Contact{contact})
	if err != nil || len(withCompanies) != 1 {
		if err == nil {
			err = fmt.Errorf("no companies read for the contact")
		}
		h.logger.WithField("error", err.Error()).Error("Failed to read the contact's companies")
		if writeServiceError(w, err, "You do not have access to this workspace") {
			return
		}
		WriteJSONError(w, "Failed to read the contact's companies", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"contact": withCompanies[0],
	})
}

func (h *ContactHandler) handleDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req domain.DeleteContactRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.logger.WithField("error", err.Error()).Error("Failed to decode request body")
		WriteJSONError(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	if err := req.Validate(); err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}

	if err := h.service.DeleteContact(r.Context(), req.WorkspaceID, req.Contact(), domain.DeleteContactOptions{ForgetOptOuts: req.ForgetOptOuts}); err != nil {
		if strings.Contains(err.Error(), "contact not found") {
			WriteJSONError(w, "Contact not found", http.StatusNotFound)
			return
		}
		if errors.Is(err, domain.ErrSendingBusy) {
			WriteJSONError(w, "The contact cannot be deleted right now, try again in a moment", http.StatusServiceUnavailable)
			return
		}
		h.logger.WithField("error", err.Error()).Error("Failed to delete contact")
		if writeServiceError(w, err, "You do not have access to this workspace") {
			return
		}
		WriteJSONError(w, "Failed to delete contact", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"success": true,
	})
}

func (h *ContactHandler) handleImport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Read the request body
	body, err := io.ReadAll(r.Body)
	if err != nil {
		h.logger.WithField("error", err.Error()).Error("Failed to read request body")
		WriteJSONError(w, "Failed to read request body", http.StatusBadRequest)
		return
	}

	var req domain.BatchImportContactsRequest
	if err := json.Unmarshal(body, &req); err != nil {
		h.logger.WithField("error", err.Error()).Error("Failed to decode request body")
		WriteJSONError(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	contacts, workspaceID, err := req.Validate()
	if err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}

	result := h.service.BatchImportContacts(r.Context(), workspaceID, contacts, req.SubscribeToLists, domain.ContactImportOptions{
		LinkCompaniesByEmailDomain: req.LinkCompaniesByEmailDomain,
	})
	if result.Error != "" {
		h.logger.WithField("error", result.Error).Error("Failed to import contacts")
		// The import reports its refusal through the response rather than an error
		// return, so the denial is read off result.Err — the string in result.Error
		// carries no type to match on.
		if writeServiceError(w, result.Err, "You do not have access to this workspace") {
			return
		}
		WriteJSONError(w, result.Error, http.StatusInternalServerError)
		return
	}

	// Write success response
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if err := json.NewEncoder(w).Encode(result); err != nil {
		WriteJSONError(w, "Failed to encode response", http.StatusInternalServerError)
		return
	}
}

func (h *ContactHandler) handleUpsert(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Read the request body
	body, err := io.ReadAll(r.Body)
	if err != nil {
		WriteJSONError(w, "Failed to read request body", http.StatusBadRequest)
		return
	}

	// Parse the request body to get workspace_id and contact
	var requestData struct {
		WorkspaceID string          `json:"workspace_id"`
		Contact     json.RawMessage `json:"contact"`
	}
	if err := json.Unmarshal(body, &requestData); err != nil {
		WriteJSONError(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	// Create the request with the parsed data
	req := domain.UpsertContactRequest{
		WorkspaceID: requestData.WorkspaceID,
		Contact:     requestData.Contact,
	}

	contact, workspaceID, err := req.Validate()
	if err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}

	result := h.service.UpsertContact(r.Context(), workspaceID, contact)
	if result.Action == domain.UpsertContactOperationError {
		h.logger.WithField("error", result.Error).Error("Failed to upsert contact")
		// Same as the import route: the operation struct is the only channel the
		// service has, so the typed denial travels on result.Err.
		if writeServiceError(w, result.Err, "You do not have access to this workspace") {
			return
		}
		WriteJSONError(w, result.Error, http.StatusBadRequest)
		return
	}

	writeJSON(w, http.StatusOK, result)
}
