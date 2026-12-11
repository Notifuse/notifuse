package http

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	pkgmocks "github.com/Notifuse/notifuse/pkg/mocks"
)

func setupCompanyHandlerTest(t *testing.T) (*mocks.MockCompanyService, *CompanyHandler) {
	ctrl := gomock.NewController(t)
	service := mocks.NewMockCompanyService(ctrl)
	log := pkgmocks.NewMockLogger(ctrl)
	log.EXPECT().WithField(gomock.Any(), gomock.Any()).Return(log).AnyTimes()
	log.EXPECT().Error(gomock.Any()).AnyTimes()
	return service, NewCompanyHandler(service, func() ([]byte, error) { return []byte("test-jwt-secret-key-for-testing-32bytes"), nil }, log)
}

func companyCall(h http.HandlerFunc, method, target, body string) *httptest.ResponseRecorder {
	rr := httptest.NewRecorder()
	h(rr, httptest.NewRequest(method, target, bytes.NewBufferString(body)))
	return rr
}

func decodeCompanyResponse(t *testing.T, rr *httptest.ResponseRecorder) map[string]interface{} {
	t.Helper()
	var m map[string]interface{}
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &m))
	return m
}

func TestCompanyHandler_RegisterRoutes(t *testing.T) {
	_, h := setupCompanyHandlerTest(t)
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)
	for _, route := range []string{"list", "get", "contacts", "upsert", "delete", "import", "link", "unlink", "setPrimary"} {
		req := httptest.NewRequest(http.MethodGet, "/api/companies."+route, nil)
		_, pattern := mux.Handler(req)
		assert.Equal(t, "/api/companies."+route, pattern)
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, req)
		assert.Equal(t, http.StatusUnauthorized, rr.Code, "%s requires authentication", route)
	}
}

func TestCompanyHandler_WrongMethod(t *testing.T) {
	_, h := setupCompanyHandlerTest(t)
	for name, tc := range map[string]struct {
		fn     http.HandlerFunc
		method string
	}{
		"list": {h.handleList, http.MethodPost}, "get": {h.handleGet, http.MethodPost}, "contacts": {h.handleContacts, http.MethodPost},
		"upsert": {h.handleUpsert, http.MethodGet}, "delete": {h.handleDelete, http.MethodGet}, "import": {h.handleImport, http.MethodGet},
		"link": {h.handleLink, http.MethodGet}, "unlink": {h.handleUnlink, http.MethodGet}, "setPrimary": {h.handleSetPrimary, http.MethodGet},
	} {
		assert.Equal(t, http.StatusMethodNotAllowed, companyCall(tc.fn, tc.method, "/x", "").Code, name)
	}
}

func TestCompanyHandler_Reads(t *testing.T) {
	t.Run("list passes the filters and the page", func(t *testing.T) {
		service, h := setupCompanyHandlerTest(t)
		service.EXPECT().ListCompanies(gomock.Any(), "ws", domain.CompanyListQuery{Search: "ac", Domain: "acme.com", ExternalID: "crm", Cursor: "c", Limit: 5, WithStats: true}).
			Return(&domain.CompanyListResponse{Companies: []*domain.Company{{ID: "co", Name: "Acme"}}, NextCursor: "n"}, nil)
		rr := companyCall(h.handleList, http.MethodGet, "/x?workspace_id=ws&search=ac&domain=acme.com&external_id=crm&cursor=c&limit=5&with_stats=true", "")
		require.Equal(t, http.StatusOK, rr.Code)
		m := decodeCompanyResponse(t, rr)
		assert.Equal(t, "n", m["next_cursor"])
		assert.Len(t, m["companies"], 1)
	})

	t.Run("list passes with_total and answers total, also 0", func(t *testing.T) {
		service, h := setupCompanyHandlerTest(t)
		zero := 0
		service.EXPECT().ListCompanies(gomock.Any(), "ws", domain.CompanyListQuery{Search: "zz", WithTotal: true}).
			Return(&domain.CompanyListResponse{Companies: []*domain.Company{}, Total: &zero}, nil)
		rr := companyCall(h.handleList, http.MethodGet, "/x?workspace_id=ws&search=zz&with_total=true", "")
		require.Equal(t, http.StatusOK, rr.Code)
		m := decodeCompanyResponse(t, rr)
		assert.Equal(t, float64(0), m["total"])
	})

	t.Run("list without with_total answers no total", func(t *testing.T) {
		service, h := setupCompanyHandlerTest(t)
		service.EXPECT().ListCompanies(gomock.Any(), "ws", domain.CompanyListQuery{}).
			Return(&domain.CompanyListResponse{Companies: []*domain.Company{}}, nil)
		rr := companyCall(h.handleList, http.MethodGet, "/x?workspace_id=ws", "")
		require.Equal(t, http.StatusOK, rr.Code)
		_, present := decodeCompanyResponse(t, rr)["total"]
		assert.False(t, present)
	})

	t.Run("list without workspace or with a bad limit is a 400", func(t *testing.T) {
		_, h := setupCompanyHandlerTest(t)
		assert.Equal(t, http.StatusBadRequest, companyCall(h.handleList, http.MethodGet, "/x", "").Code)
		assert.Equal(t, http.StatusBadRequest, companyCall(h.handleList, http.MethodGet, "/x?workspace_id=ws&limit=ten", "").Code)
		assert.Equal(t, http.StatusBadRequest, companyCall(h.handleContacts, http.MethodGet, "/x?workspace_id=ws&limit=ten", "").Code)
		assert.Equal(t, http.StatusBadRequest, companyCall(h.handleGet, http.MethodGet, "/x", "").Code)
		assert.Equal(t, http.StatusBadRequest, companyCall(h.handleContacts, http.MethodGet, "/x", "").Code)
	})

	t.Run("a validation error from the service is a 400", func(t *testing.T) {
		service, h := setupCompanyHandlerTest(t)
		service.EXPECT().ListCompanies(gomock.Any(), "ws", gomock.Any()).Return(nil, domain.ValidationError{Message: "limit must be between 1 and 100"})
		rr := companyCall(h.handleList, http.MethodGet, "/x?workspace_id=ws&limit=500", "")
		assert.Equal(t, http.StatusBadRequest, rr.Code)
		assert.Contains(t, rr.Body.String(), "limit must be between 1 and 100")
	})

	t.Run("get by domain, and an unknown company is a 404", func(t *testing.T) {
		service, h := setupCompanyHandlerTest(t)
		service.EXPECT().GetCompany(gomock.Any(), "ws", domain.CompanyLookup{Domain: "acme.com"}).Return(&domain.Company{ID: "co", Stats: &domain.CompanyStats{ContactCount: 2}}, nil)
		rr := companyCall(h.handleGet, http.MethodGet, "/x?workspace_id=ws&domain=acme.com", "")
		require.Equal(t, http.StatusOK, rr.Code)
		company := decodeCompanyResponse(t, rr)["company"].(map[string]interface{})
		assert.Equal(t, "co", company["id"])
		assert.NotNil(t, company["stats"])

		service.EXPECT().GetCompany(gomock.Any(), "ws", domain.CompanyLookup{ID: "nope"}).Return(nil, domain.ErrCompanyNotFound)
		rr = companyCall(h.handleGet, http.MethodGet, "/x?workspace_id=ws&id=nope", "")
		assert.Equal(t, http.StatusNotFound, rr.Code)
	})

	t.Run("contacts of a company", func(t *testing.T) {
		service, h := setupCompanyHandlerTest(t)
		service.EXPECT().ListCompanyContacts(gomock.Any(), "ws", domain.CompanyContactsQuery{CompanyID: "co", Cursor: "c", Limit: 10}).
			Return(&domain.CompanyContactsResponse{Contacts: []domain.CompanyContact{{ContactID: "id", Email: "a@b.io"}}}, nil)
		rr := companyCall(h.handleContacts, http.MethodGet, "/x?workspace_id=ws&company_id=co&cursor=c&limit=10", "")
		require.Equal(t, http.StatusOK, rr.Code)
		assert.Len(t, decodeCompanyResponse(t, rr)["contacts"], 1)
	})

	t.Run("a permission error is a 403", func(t *testing.T) {
		service, h := setupCompanyHandlerTest(t)
		service.EXPECT().ListCompanyContacts(gomock.Any(), "ws", gomock.Any()).Return(nil,
			domain.NewPermissionError(domain.PermissionResourceContacts, domain.PermissionTypeRead, "Insufficient permissions: read access to contacts required"))
		rr := companyCall(h.handleContacts, http.MethodGet, "/x?workspace_id=ws&company_id=co", "")
		assert.Equal(t, http.StatusForbidden, rr.Code)
	})

	t.Run("an unexpected error is a 500 that does not leak it", func(t *testing.T) {
		service, h := setupCompanyHandlerTest(t)
		service.EXPECT().ListCompanies(gomock.Any(), "ws", gomock.Any()).Return(nil, errors.New("pq: secret detail"))
		rr := companyCall(h.handleList, http.MethodGet, "/x?workspace_id=ws", "")
		assert.Equal(t, http.StatusInternalServerError, rr.Code)
		assert.NotContains(t, rr.Body.String(), "secret")
	})
}

func TestCompanyHandler_Writes(t *testing.T) {
	t.Run("upsert decodes the company and answers whether it was created", func(t *testing.T) {
		service, h := setupCompanyHandlerTest(t)
		service.EXPECT().UpsertCompany(gomock.Any(), "ws", gomock.Any(), domain.UpsertCompanyOptions{}).DoAndReturn(func(_ context.Context, _ string, c *domain.Company, _ domain.UpsertCompanyOptions) (*domain.Company, bool, error) {
			assert.Equal(t, "Acme", c.Name)
			require.NotNil(t, c.City)
			assert.True(t, c.City.IsNull, "null clears")
			return &domain.Company{ID: "co", Name: "Acme"}, true, nil
		})
		rr := companyCall(h.handleUpsert, http.MethodPost, "/x", `{"workspace_id":"ws","company":{"name":"Acme","city":null}}`)
		require.Equal(t, http.StatusOK, rr.Code)
		m := decodeCompanyResponse(t, rr)
		assert.Equal(t, true, m["created"])
		assert.Equal(t, "co", m["company"].(map[string]interface{})["id"])
	})

	t.Run("upsert refuses a bad body or company before the service", func(t *testing.T) {
		_, h := setupCompanyHandlerTest(t)
		assert.Equal(t, http.StatusBadRequest, companyCall(h.handleUpsert, http.MethodPost, "/x", `{`).Code)
		assert.Equal(t, http.StatusBadRequest, companyCall(h.handleUpsert, http.MethodPost, "/x", `{"workspace_id":"ws"}`).Code)
		rr := companyCall(h.handleUpsert, http.MethodPost, "/x", `{"workspace_id":"ws","company":{"name":"A","domains":["gmail.com"]}}`)
		assert.Equal(t, http.StatusBadRequest, rr.Code)
		assert.Contains(t, rr.Body.String(), "webmail")
	})

	t.Run("upsert conflicts are 409", func(t *testing.T) {
		for _, err := range []error{domain.ErrCompanyIdentityConflict, &domain.ErrCompanyDomainTaken{Domain: "acme.com", CompanyID: "x"}, domain.ErrCompanyConflict, &domain.ErrCompanyAlreadyExists{CompanyID: "x"}} {
			service, h := setupCompanyHandlerTest(t)
			service.EXPECT().UpsertCompany(gomock.Any(), "ws", gomock.Any(), gomock.Any()).Return(nil, false, err)
			assert.Equal(t, http.StatusConflict, companyCall(h.handleUpsert, http.MethodPost, "/x", `{"workspace_id":"ws","company":{"name":"A"}}`).Code)
		}
	})

	t.Run("upsert with create_only passes it, and a company found is a 409 that names it", func(t *testing.T) {
		service, h := setupCompanyHandlerTest(t)
		service.EXPECT().UpsertCompany(gomock.Any(), "ws", gomock.Any(), domain.UpsertCompanyOptions{CreateOnly: true}).
			Return(nil, false, fmt.Errorf("failed to upsert company: %w", &domain.ErrCompanyAlreadyExists{CompanyID: "co"}))
		rr := companyCall(h.handleUpsert, http.MethodPost, "/x", `{"workspace_id":"ws","create_only":true,"company":{"name":"Acme","domains":["acme.com"]}}`)
		require.Equal(t, http.StatusConflict, rr.Code)
		m := decodeCompanyResponse(t, rr)
		assert.Equal(t, "company already exists", m["error"])
		assert.Equal(t, "co", m["company_id"])
	})

	t.Run("upsert with create_only and an id is a 400 before the service", func(t *testing.T) {
		_, h := setupCompanyHandlerTest(t)
		rr := companyCall(h.handleUpsert, http.MethodPost, "/x", `{"workspace_id":"ws","create_only":true,"company":{"id":"co","name":"Acme"}}`)
		assert.Equal(t, http.StatusBadRequest, rr.Code)
		assert.Contains(t, rr.Body.String(), "create_only cannot be used with an id")
	})

	t.Run("delete answers deleting, and 404 for an unknown company", func(t *testing.T) {
		service, h := setupCompanyHandlerTest(t)
		service.EXPECT().DeleteCompany(gomock.Any(), "ws", "co").Return(nil)
		rr := companyCall(h.handleDelete, http.MethodPost, "/x", `{"workspace_id":"ws","id":"co"}`)
		require.Equal(t, http.StatusOK, rr.Code)
		assert.Equal(t, "deleting", decodeCompanyResponse(t, rr)["status"])
		service.EXPECT().DeleteCompany(gomock.Any(), "ws", "nope").Return(domain.ErrCompanyNotFound)
		assert.Equal(t, http.StatusNotFound, companyCall(h.handleDelete, http.MethodPost, "/x", `{"workspace_id":"ws","id":"nope"}`).Code)
		assert.Equal(t, http.StatusBadRequest, companyCall(h.handleDelete, http.MethodPost, "/x", `{"workspace_id":"ws"}`).Code)
		assert.Equal(t, http.StatusBadRequest, companyCall(h.handleDelete, http.MethodPost, "/x", `[`).Code)
	})

	t.Run("import answers one result per row", func(t *testing.T) {
		service, h := setupCompanyHandlerTest(t)
		service.EXPECT().ImportCompanies(gomock.Any(), "ws", gomock.Len(2)).Return([]domain.CompanyImportResult{
			{Index: 0, Action: domain.CompanyImportActionCreate, CompanyID: "a"}, {Index: 1, Action: domain.CompanyImportActionError, Error: "x"},
		}, nil)
		rr := companyCall(h.handleImport, http.MethodPost, "/x", `{"workspace_id":"ws","companies":[{"name":"A"},{"name":1}]}`)
		require.Equal(t, http.StatusOK, rr.Code)
		assert.Len(t, decodeCompanyResponse(t, rr)["results"], 2)
		assert.Equal(t, http.StatusBadRequest, companyCall(h.handleImport, http.MethodPost, "/x", `{"workspace_id":"ws","companies":[]}`).Code)
		assert.Equal(t, http.StatusBadRequest, companyCall(h.handleImport, http.MethodPost, "/x", `{`).Code)
	})

	for _, route := range []string{"link", "unlink"} {
		t.Run(route+" answers one result per contact", func(t *testing.T) {
			service, h := setupCompanyHandlerTest(t)
			fn := h.handleLink
			call := service.EXPECT().LinkContacts
			if route == "unlink" {
				fn, call = h.handleUnlink, service.EXPECT().UnlinkContacts
			}
			call(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, req domain.CompanyLinkRequest) ([]domain.CompanyLinkResult, error) {
				assert.Equal(t, "ws", req.WorkspaceID)
				assert.Equal(t, domain.CompanyRef{ExternalID: "crm-1"}, req.Company)
				assert.Equal(t, []domain.CompanyLinkContact{{Email: "a@b.io"}, {ContactID: "x"}}, req.Contacts)
				return []domain.CompanyLinkResult{{Email: "a@b.io", Status: domain.CompanyLinkResultLinked}, {ContactID: "x", Status: domain.CompanyLinkResultContactNotFound}}, nil
			})
			rr := companyCall(fn, http.MethodPost, "/x", `{"workspace_id":"ws","external_id":"crm-1","contacts":[{"email":"a@b.io"},{"contact_id":"x"}]}`)
			require.Equal(t, http.StatusOK, rr.Code)
			results := decodeCompanyResponse(t, rr)["results"].([]interface{})
			assert.Equal(t, "contact_not_found", results[1].(map[string]interface{})["status"])

			assert.Equal(t, http.StatusBadRequest, companyCall(fn, http.MethodPost, "/x", `{"workspace_id":"ws","external_id":"crm-1"}`).Code)
			assert.Equal(t, http.StatusBadRequest, companyCall(fn, http.MethodPost, "/x", `{"workspace_id":"ws","contacts":[{"email":"a@b.io"}]}`).Code)
			assert.Equal(t, http.StatusBadRequest, companyCall(fn, http.MethodPost, "/x", `{`).Code)
		})
	}

	t.Run("link to an unknown company is a 404", func(t *testing.T) {
		service, h := setupCompanyHandlerTest(t)
		service.EXPECT().LinkContacts(gomock.Any(), gomock.Any()).Return(nil, domain.ErrCompanyNotFound)
		assert.Equal(t, http.StatusNotFound, companyCall(h.handleLink, http.MethodPost, "/x", `{"workspace_id":"ws","company_id":"co","contacts":[{"email":"a@b.io"}]}`).Code)
	})

	t.Run("setPrimary answers the result, and its errors with their status", func(t *testing.T) {
		service, h := setupCompanyHandlerTest(t)
		service.EXPECT().SetPrimaryCompany(gomock.Any(), gomock.Any()).Return(&domain.CompanyLinkResult{ContactID: "id", Email: "a@b.io", Status: domain.CompanyLinkResultUpdated}, nil)
		rr := companyCall(h.handleSetPrimary, http.MethodPost, "/x", `{"workspace_id":"ws","company_id":"co","email":"a@b.io"}`)
		require.Equal(t, http.StatusOK, rr.Code)
		assert.Equal(t, "updated", decodeCompanyResponse(t, rr)["status"])

		for err, code := range map[error]int{
			domain.ErrContactNotFound:            http.StatusNotFound,
			domain.ErrContactNotLinked:           http.StatusNotFound,
			domain.ErrCompanyNotFound:            http.StatusNotFound,
			&domain.ErrContactIdentityConflict{}: http.StatusConflict,
			domain.ErrContactLinkRetryable:       http.StatusServiceUnavailable,
		} {
			service.EXPECT().SetPrimaryCompany(gomock.Any(), gomock.Any()).Return(nil, err)
			assert.Equal(t, code, companyCall(h.handleSetPrimary, http.MethodPost, "/x", `{"workspace_id":"ws","company_id":"co","email":"a@b.io"}`).Code, err.Error())
		}
		assert.Equal(t, http.StatusBadRequest, companyCall(h.handleSetPrimary, http.MethodPost, "/x", `{"workspace_id":"ws","company_id":"co"}`).Code)
		assert.Equal(t, http.StatusBadRequest, companyCall(h.handleSetPrimary, http.MethodPost, "/x", `{`).Code)
	})
}
