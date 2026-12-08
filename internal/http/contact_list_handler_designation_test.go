package http

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
)

// Every contactLists route that takes a contact accepts contact_id, alone or with the
// email. An id that designates nobody answers 404, and an id whose contact does not hold
// the email given with it answers 409.
func TestContactListRoutesDesignateAContactByItsID(t *testing.T) {
	const id = "0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"
	conflict := &domain.ErrContactIdentityConflict{
		Lookup:        domain.ContactUpsertLookup{ID: id, ByID: id, Email: "before@example.com"},
		RenameRefused: true,
	}

	routes := []struct {
		name string
		// request builds the request of the route for a contact_id and an email.
		request func(contactID, email string) *http.Request
		serve   func(h *ContactListHandler, w http.ResponseWriter, r *http.Request)
		// expect sets the call the service receives, and what it answers.
		expect func(m *mocks.MockContactListService, d domain.ContactDesignation, err error)
	}{
		{
			name: "contactLists.getByIDs",
			request: func(contactID, email string) *http.Request {
				q := url.Values{"workspace_id": {"ws"}, "list_id": {"list1"}, "contact_id": {contactID}, "email": {email}}
				return httptest.NewRequest(http.MethodGet, "/api/contactLists.getByIDs?"+q.Encode(), nil)
			},
			serve: func(h *ContactListHandler, w http.ResponseWriter, r *http.Request) { h.handleGetByIDs(w, r) },
			expect: func(m *mocks.MockContactListService, d domain.ContactDesignation, err error) {
				m.EXPECT().GetContactListByIDs(gomock.Any(), "ws", d, "list1").Return(&domain.ContactList{ContactID: id, ListID: "list1"}, err)
			},
		},
		{
			name: "contactLists.getListsByContact",
			request: func(contactID, email string) *http.Request {
				q := url.Values{"workspace_id": {"ws"}, "contact_id": {contactID}, "email": {email}}
				return httptest.NewRequest(http.MethodGet, "/api/contactLists.getListsByContact?"+q.Encode(), nil)
			},
			serve: func(h *ContactListHandler, w http.ResponseWriter, r *http.Request) { h.handleGetListsByContact(w, r) },
			expect: func(m *mocks.MockContactListService, d domain.ContactDesignation, err error) {
				m.EXPECT().GetListsByContact(gomock.Any(), "ws", d).Return([]*domain.ContactList{}, err)
			},
		},
		{
			name: "contactLists.updateStatus",
			request: func(contactID, email string) *http.Request {
				body := `{"workspace_id":"ws","list_id":"list1","status":"unsubscribed","contact_id":"` + contactID + `","email":"` + email + `"}`
				return httptest.NewRequest(http.MethodPost, "/api/contactLists.updateStatus", strings.NewReader(body))
			},
			serve: func(h *ContactListHandler, w http.ResponseWriter, r *http.Request) { h.handleUpdateStatus(w, r) },
			expect: func(m *mocks.MockContactListService, d domain.ContactDesignation, err error) {
				m.EXPECT().UpdateContactListStatus(gomock.Any(), "ws", d, "list1", domain.ContactListStatusUnsubscribed, false).
					Return(&domain.UpdateContactListStatusResult{Success: true, Found: true}, err)
			},
		},
		{
			name: "contactLists.removeContact",
			request: func(contactID, email string) *http.Request {
				body := `{"workspace_id":"ws","list_id":"list1","contact_id":"` + contactID + `","email":"` + email + `"}`
				return httptest.NewRequest(http.MethodPost, "/api/contactLists.removeContact", strings.NewReader(body))
			},
			serve: func(h *ContactListHandler, w http.ResponseWriter, r *http.Request) { h.handleRemoveContact(w, r) },
			expect: func(m *mocks.MockContactListService, d domain.ContactDesignation, err error) {
				m.EXPECT().RemoveContactFromList(gomock.Any(), "ws", d, "list1").Return(err)
			},
		},
	}

	for _, route := range routes {
		answered := func(t *testing.T, contactID, email string, expect func(m *mocks.MockContactListService)) *httptest.ResponseRecorder {
			t.Helper()
			service, _, handler := setupContactListHandlerTest(t)
			if expect != nil {
				expect(service)
			}
			rec := httptest.NewRecorder()
			route.serve(handler, rec, route.request(contactID, email))
			return rec
		}

		t.Run(route.name+" by contact_id", func(t *testing.T) {
			rec := answered(t, id, "", func(m *mocks.MockContactListService) {
				route.expect(m, domain.ContactDesignation{ContactID: id}, nil)
			})
			assert.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		})

		t.Run(route.name+" by contact_id and email", func(t *testing.T) {
			rec := answered(t, strings.ToUpper(id), "now@example.com", func(m *mocks.MockContactListService) {
				route.expect(m, domain.ContactDesignation{ContactID: id, Email: "now@example.com"}, nil)
			})
			assert.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		})

		t.Run(route.name+" by a contact_id that designates nobody: 404", func(t *testing.T) {
			rec := answered(t, id, "", func(m *mocks.MockContactListService) {
				route.expect(m, domain.ContactDesignation{ContactID: id}, domain.ErrContactNotFound)
			})
			assert.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
			assert.JSONEq(t, `{"error":"Contact not found"}`, rec.Body.String())
		})

		t.Run(route.name+" by a contact_id and an email its contact does not hold: 409", func(t *testing.T) {
			rec := answered(t, id, "before@example.com", func(m *mocks.MockContactListService) {
				route.expect(m, domain.ContactDesignation{ContactID: id, Email: "before@example.com"}, conflict)
			})
			assert.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
			assert.Contains(t, rec.Body.String(), "before@example.com")
		})

		t.Run(route.name+" by neither, or by a contact_id that is not one: 400, and nothing asked", func(t *testing.T) {
			rec := answered(t, "", "", nil)
			assert.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
			assert.JSONEq(t, `{"error":"contact_id or email is required"}`, rec.Body.String())

			rec = answered(t, "42", "now@example.com", nil)
			assert.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
			assert.JSONEq(t, `{"error":"invalid contact_id format"}`, rec.Body.String())
		})
	}
}
