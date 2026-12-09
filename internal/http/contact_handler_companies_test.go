package http

import (
	"context"
	"encoding/json"
	"errors"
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

func newContactHandlerWithoutDefaults(t *testing.T) (*mocks.MockContactService, *ContactHandler) {
	ctrl := gomock.NewController(t)
	service := mocks.NewMockContactService(ctrl)
	log := pkgmocks.NewMockLogger(ctrl)
	log.EXPECT().WithField(gomock.Any(), gomock.Any()).Return(log).AnyTimes()
	log.EXPECT().Error(gomock.Any()).AnyTimes()
	return service, NewContactHandler(service, func() ([]byte, error) { return []byte("test-jwt-secret-key-for-testing-32bytes"), nil }, log)
}

func TestContactReadsReturnTheContactsCompanies(t *testing.T) {
	contact := &domain.Contact{ID: "id-1", Email: "ada@acme.com"}
	withCompanies := []*domain.ContactWithCompanies{{Contact: contact, Companies: []domain.ContactCompany{{CompanyID: "co", Name: "Acme", IsPrimary: true}}}}

	for name, tc := range map[string]struct {
		target string
		expect func(*mocks.MockContactService)
		call   func(*ContactHandler) http.HandlerFunc
	}{
		"getByEmail": {"/x?workspace_id=ws&email=ada@acme.com", func(s *mocks.MockContactService) {
			s.EXPECT().GetContactByEmail(gomock.Any(), "ws", "ada@acme.com").Return(contact, nil)
		}, func(h *ContactHandler) http.HandlerFunc { return h.handleGetByEmail }},
		"getByExternalID": {"/x?workspace_id=ws&external_id=crm-1", func(s *mocks.MockContactService) {
			s.EXPECT().GetContactByExternalID(gomock.Any(), "ws", "crm-1").Return(contact, nil)
		}, func(h *ContactHandler) http.HandlerFunc { return h.handleGetByExternalID }},
		"getByID": {"/x?workspace_id=ws&id=id-1", func(s *mocks.MockContactService) {
			s.EXPECT().GetContactByID(gomock.Any(), "ws", "id-1").Return(contact, nil)
		}, func(h *ContactHandler) http.HandlerFunc { return h.handleGetByID }},
	} {
		t.Run(name, func(t *testing.T) {
			service, h := newContactHandlerWithoutDefaults(t)
			tc.expect(service)
			service.EXPECT().ContactsWithCompanies(gomock.Any(), "ws", []*domain.Contact{contact}).Return(withCompanies, nil)
			rr := httptest.NewRecorder()
			tc.call(h)(rr, httptest.NewRequest(http.MethodGet, tc.target, nil))
			require.Equal(t, http.StatusOK, rr.Code)
			var body struct {
				Contact map[string]interface{} `json:"contact"`
			}
			require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &body))
			assert.Equal(t, "ada@acme.com", body.Contact["email"])
			companies := body.Contact["companies"].([]interface{})
			require.Len(t, companies, 1)
			assert.Equal(t, "Acme", companies[0].(map[string]interface{})["name"])
		})
	}

	t.Run("a companies read error answers an error, not the contact without them", func(t *testing.T) {
		service, h := newContactHandlerWithoutDefaults(t)
		service.EXPECT().GetContactByID(gomock.Any(), "ws", "id-1").Return(contact, nil)
		service.EXPECT().ContactsWithCompanies(gomock.Any(), "ws", gomock.Any()).Return(nil, errors.New("boom"))
		rr := httptest.NewRecorder()
		h.handleGetByID(rr, httptest.NewRequest(http.MethodGet, "/x?workspace_id=ws&id=id-1", nil))
		assert.Equal(t, http.StatusInternalServerError, rr.Code)
	})
}

func TestContactListWithCompanies(t *testing.T) {
	contacts := []*domain.Contact{{ID: "a", Email: "a@x.io"}}

	t.Run("with_companies adds each contact's companies and keeps the cursor", func(t *testing.T) {
		service, h := newContactHandlerWithoutDefaults(t)
		service.EXPECT().GetContacts(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, req *domain.GetContactsRequest) (*domain.GetContactsResponse, error) {
			assert.Equal(t, "co", req.CompanyID)
			assert.True(t, req.WithCompanies)
			return &domain.GetContactsResponse{Contacts: contacts, NextCursor: "n"}, nil
		})
		service.EXPECT().ContactsWithCompanies(gomock.Any(), "ws", contacts).Return([]*domain.ContactWithCompanies{{Contact: contacts[0], Companies: []domain.ContactCompany{}}}, nil)
		rr := httptest.NewRecorder()
		h.handleList(rr, httptest.NewRequest(http.MethodGet, "/x?workspace_id=ws&company_id=co&with_companies=true", nil))
		require.Equal(t, http.StatusOK, rr.Code)
		var body map[string]interface{}
		require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &body))
		assert.Equal(t, "n", body["next_cursor"])
		first := body["contacts"].([]interface{})[0].(map[string]interface{})
		assert.Equal(t, []interface{}{}, first["companies"])
	})

	t.Run("with_companies on the last page leaves next_cursor out, as without it", func(t *testing.T) {
		service, h := newContactHandlerWithoutDefaults(t)
		service.EXPECT().GetContacts(gomock.Any(), gomock.Any()).Return(&domain.GetContactsResponse{Contacts: contacts}, nil)
		service.EXPECT().ContactsWithCompanies(gomock.Any(), "ws", contacts).Return([]*domain.ContactWithCompanies{{Contact: contacts[0], Companies: []domain.ContactCompany{}}}, nil)
		rr := httptest.NewRecorder()
		h.handleList(rr, httptest.NewRequest(http.MethodGet, "/x?workspace_id=ws&with_companies=true", nil))
		require.Equal(t, http.StatusOK, rr.Code)
		var body map[string]interface{}
		require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &body))
		assert.NotContains(t, body, "next_cursor")
	})

	t.Run("without it the contacts carry no companies field", func(t *testing.T) {
		service, h := newContactHandlerWithoutDefaults(t)
		service.EXPECT().GetContacts(gomock.Any(), gomock.Any()).Return(&domain.GetContactsResponse{Contacts: contacts}, nil)
		rr := httptest.NewRecorder()
		h.handleList(rr, httptest.NewRequest(http.MethodGet, "/x?workspace_id=ws", nil))
		require.Equal(t, http.StatusOK, rr.Code)
		assert.NotContains(t, rr.Body.String(), `"companies"`)
	})

	t.Run("a permission error on the companies is a 403", func(t *testing.T) {
		service, h := newContactHandlerWithoutDefaults(t)
		service.EXPECT().GetContacts(gomock.Any(), gomock.Any()).Return(&domain.GetContactsResponse{Contacts: contacts}, nil)
		service.EXPECT().ContactsWithCompanies(gomock.Any(), "ws", gomock.Any()).Return(nil,
			domain.NewPermissionError(domain.PermissionResourceContacts, domain.PermissionTypeRead, "Insufficient permissions: read access to contacts required"))
		rr := httptest.NewRecorder()
		h.handleList(rr, httptest.NewRequest(http.MethodGet, "/x?workspace_id=ws&with_companies=true", nil))
		assert.Equal(t, http.StatusForbidden, rr.Code)
	})
}
