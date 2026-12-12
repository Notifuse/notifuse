package http

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/http/middleware"
	"github.com/Notifuse/notifuse/pkg/logger"
)

// CompanyHandler serves the companies.* routes.
type CompanyHandler struct {
	service      domain.CompanyService
	logger       logger.Logger
	getJWTSecret func() ([]byte, error)
}

// NewCompanyHandler builds the handler.
func NewCompanyHandler(service domain.CompanyService, getJWTSecret func() ([]byte, error), logger logger.Logger) *CompanyHandler {
	return &CompanyHandler{service: service, getJWTSecret: getJWTSecret, logger: logger}
}

func (h *CompanyHandler) RegisterRoutes(mux *http.ServeMux) {
	requireAuth := middleware.NewAuthMiddleware(h.getJWTSecret).RequireAuth()
	mux.Handle("/api/companies.list", requireAuth(http.HandlerFunc(h.handleList)))
	mux.Handle("/api/companies.get", requireAuth(http.HandlerFunc(h.handleGet)))
	mux.Handle("/api/companies.contacts", requireAuth(http.HandlerFunc(h.handleContacts)))
	mux.Handle("/api/companies.upsert", requireAuth(http.HandlerFunc(h.handleUpsert)))
	mux.Handle("/api/companies.delete", requireAuth(http.HandlerFunc(h.handleDelete)))
	mux.Handle("/api/companies.import", requireAuth(http.HandlerFunc(h.handleImport)))
	mux.Handle("/api/companies.link", requireAuth(http.HandlerFunc(h.handleLink)))
	mux.Handle("/api/companies.unlink", requireAuth(http.HandlerFunc(h.handleUnlink)))
	mux.Handle("/api/companies.setPrimary", requireAuth(http.HandlerFunc(h.handleSetPrimary)))
}

// fail answers a service error: a typed one with its status, any other with 500.
func (h *CompanyHandler) fail(w http.ResponseWriter, err error, action string) {
	if writeServiceError(w, err, "You do not have access to this workspace") {
		return
	}
	h.logger.WithField("error", err.Error()).Error("Failed to " + action)
	WriteJSONError(w, "Failed to "+action, http.StatusInternalServerError)
}

func companyQueryLimit(r *http.Request) (int, error) {
	raw := r.URL.Query().Get("limit")
	if raw == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("limit must be a number")
	}
	return n, nil
}

func companyQueryWorkspace(w http.ResponseWriter, r *http.Request) (string, bool) {
	ws := r.URL.Query().Get("workspace_id")
	if ws == "" {
		WriteJSONError(w, "workspace_id is required", http.StatusBadRequest)
		return "", false
	}
	return ws, true
}

func (h *CompanyHandler) handleList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	ws, ok := companyQueryWorkspace(w, r)
	if !ok {
		return
	}
	limit, err := companyQueryLimit(r)
	if err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}
	q := r.URL.Query()
	resp, err := h.service.ListCompanies(r.Context(), ws, domain.CompanyListQuery{
		Search:     q.Get("search"),
		Domain:     q.Get("domain"),
		ExternalID: q.Get("external_id"),
		Cursor:     q.Get("cursor"),
		Limit:      limit,
		WithStats:  q.Get("with_stats") == "true",
		WithTotal:  q.Get("with_total") == "true",
	})
	if err != nil {
		h.fail(w, err, "list companies")
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (h *CompanyHandler) handleGet(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	ws, ok := companyQueryWorkspace(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	company, err := h.service.GetCompany(r.Context(), ws, domain.CompanyLookup{ID: q.Get("id"), ExternalID: q.Get("external_id"), Domain: q.Get("domain")})
	if err != nil {
		h.fail(w, err, "get company")
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"company": company})
}

func (h *CompanyHandler) handleContacts(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	ws, ok := companyQueryWorkspace(w, r)
	if !ok {
		return
	}
	limit, err := companyQueryLimit(r)
	if err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}
	q := r.URL.Query()
	resp, err := h.service.ListCompanyContacts(r.Context(), ws, domain.CompanyContactsQuery{CompanyID: q.Get("company_id"), Cursor: q.Get("cursor"), Limit: limit})
	if err != nil {
		h.fail(w, err, "list the company's contacts")
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// decodeBody reads a JSON body into v, answering 400 when it cannot.
func decodeCompanyBody(w http.ResponseWriter, r *http.Request, v interface{}) bool {
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		WriteJSONError(w, "Invalid request body", http.StatusBadRequest)
		return false
	}
	return true
}

func (h *CompanyHandler) handleUpsert(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req domain.UpsertCompanyRequest
	if !decodeCompanyBody(w, r, &req) {
		return
	}
	company, err := req.Validate()
	if err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}
	result, created, err := h.service.UpsertCompany(r.Context(), req.WorkspaceID, company, req.Options())
	if err != nil {
		h.fail(w, err, "upsert company")
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"company": result, "created": created})
}

func (h *CompanyHandler) handleDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req domain.DeleteCompanyRequest
	if !decodeCompanyBody(w, r, &req) {
		return
	}
	if err := req.Validate(); err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := h.service.DeleteCompany(r.Context(), req.WorkspaceID, req.ID); err != nil {
		h.fail(w, err, "delete company")
		return
	}
	// The company is hidden at once; its links are removed in the background.
	writeJSON(w, http.StatusOK, map[string]interface{}{"status": "deleting"})
}

func (h *CompanyHandler) handleImport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req domain.ImportCompaniesRequest
	if !decodeCompanyBody(w, r, &req) {
		return
	}
	if err := req.Validate(); err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}
	results, err := h.service.ImportCompanies(r.Context(), req.WorkspaceID, req.Companies)
	if err != nil {
		h.fail(w, err, "import companies")
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"results": results})
}

func (h *CompanyHandler) handleLink(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	h.writeLinks(w, r, h.service.LinkContacts, "link contacts")
}

func (h *CompanyHandler) handleUnlink(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	h.writeLinks(w, r, h.service.UnlinkContacts, "unlink contacts")
}

// writeLinks decodes a link or unlink body and answers one result per contact.
func (h *CompanyHandler) writeLinks(w http.ResponseWriter, r *http.Request, write func(ctx context.Context, req domain.CompanyLinkRequest) ([]domain.CompanyLinkResult, error), action string) {
	var req domain.CompanyLinkRequest
	if !decodeCompanyBody(w, r, &req) {
		return
	}
	if err := req.Validate(); err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}
	results, err := write(r.Context(), req)
	if err != nil {
		h.fail(w, err, action)
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"results": results})
}

func (h *CompanyHandler) handleSetPrimary(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSONError(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req domain.SetPrimaryCompanyRequest
	if !decodeCompanyBody(w, r, &req) {
		return
	}
	if err := req.Validate(); err != nil {
		WriteJSONError(w, err.Error(), http.StatusBadRequest)
		return
	}
	result, err := h.service.SetPrimaryCompany(r.Context(), req)
	if err != nil {
		h.fail(w, err, "set the primary company")
		return
	}
	writeJSON(w, http.StatusOK, result)
}
