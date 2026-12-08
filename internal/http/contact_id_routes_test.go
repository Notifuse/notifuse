package http

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	"github.com/Notifuse/notifuse/pkg/logger"
)

func newBroadcastHandlerForContactIDTest(t *testing.T) (*BroadcastHandler, *mocks.MockBroadcastService) {
	t.Helper()
	ctrl := gomock.NewController(t)
	t.Cleanup(ctrl.Finish)
	service := mocks.NewMockBroadcastService(ctrl)
	handler := NewBroadcastHandler(service, func() ([]byte, error) {
		return []byte("0123456789abcdef0123456789abcdef"), nil
	}, logger.NewLogger(), false)
	return handler, service
}

// The routes that take a contact_id answer 404 when it designates nobody, and 409 when
// the contact it designates does not hold the address given with it.
func TestContactIDRoutesNotFoundAndConflict(t *testing.T) {
	const contactID = "0190d5a4-1c2b-4000-8000-0000000000a1"
	conflict := &domain.ErrContactIdentityConflict{
		Lookup:        domain.ContactUpsertLookup{ID: contactID, ByID: contactID, Email: "other@example.com"},
		RenameRefused: true,
	}
	outcomes := []struct {
		name   string
		err    error
		status int
	}{
		{"an id nobody has", domain.ErrContactNotFound, http.StatusNotFound},
		{"an id and the address of another contact", conflict, http.StatusConflict},
	}

	for _, outcome := range outcomes {
		t.Run("broadcasts.sendToIndividual: "+outcome.name, func(t *testing.T) {
			handler, service := newBroadcastHandlerForContactIDTest(t)
			service.EXPECT().SendToIndividual(gomock.Any(), gomock.Any()).DoAndReturn(
				func(_ interface{}, req *domain.SendToIndividualRequest) error {
					assert.Equal(t, contactID, req.ContactID)
					return outcome.err
				})
			body := `{"workspace_id":"ws1","broadcast_id":"b1","contact_id":"` + contactID + `","recipient_email":"other@example.com"}`
			rec := httptest.NewRecorder()
			handler.HandleSendToIndividual(rec, httptest.NewRequest(http.MethodPost, "/api/broadcasts.sendToIndividual", bytes.NewBufferString(body)))
			assert.Equal(t, outcome.status, rec.Code, rec.Body.String())
		})

		t.Run("broadcasts.testRecipientFeed: "+outcome.name, func(t *testing.T) {
			handler, service := newBroadcastHandlerForContactIDTest(t)
			service.EXPECT().TestRecipientFeed(gomock.Any(), gomock.Any()).DoAndReturn(
				func(_ interface{}, req *domain.TestRecipientFeedRequest) (*domain.TestRecipientFeedResponse, error) {
					assert.Equal(t, contactID, req.ContactID)
					return nil, outcome.err
				})
			body := `{"workspace_id":"ws1","broadcast_id":"b1","contact_id":"` + contactID + `","contact_email":"other@example.com","url":"https://example.com/feed","headers":[]}`
			rec := httptest.NewRecorder()
			handler.HandleTestRecipientFeed(rec, httptest.NewRequest(http.MethodPost, "/api/broadcasts.testRecipientFeed", bytes.NewBufferString(body)))
			assert.Equal(t, outcome.status, rec.Code, rec.Body.String())
		})

		t.Run("webAnalytics.contactVisits: "+outcome.name, func(t *testing.T) {
			handler, visits := newContactVisitsHandlerForTest(t)
			visits.EXPECT().ContactVisits(gomock.Any(), gomock.Any()).DoAndReturn(
				func(_ interface{}, req domain.ContactVisitsRequest) (*domain.ContactVisitsResponse, error) {
					assert.Equal(t, contactID, req.ContactID)
					return nil, outcome.err
				})
			rec := httptest.NewRecorder()
			handler.handleContactVisits(rec, httptest.NewRequest(http.MethodGet,
				"/api/webAnalytics.contactVisits?workspace_id=ws1&email=other@example.com&contact_id="+contactID, nil))
			assert.Equal(t, outcome.status, rec.Code, rec.Body.String())
		})

		t.Run("webAnalytics.contactSessionPages: "+outcome.name, func(t *testing.T) {
			handler, visits := newContactVisitsHandlerForTest(t)
			visits.EXPECT().ContactSessionPages(gomock.Any(), gomock.Any()).DoAndReturn(
				func(_ interface{}, req domain.ContactSessionPagesRequest) (*domain.ContactSessionPagesResponse, error) {
					assert.Equal(t, contactID, req.ContactID)
					return nil, outcome.err
				})
			rec := httptest.NewRecorder()
			handler.handleContactSessionPages(rec, httptest.NewRequest(http.MethodGet,
				"/api/webAnalytics.contactSessionPages?workspace_id=ws1&session_id=0190d5a4-1c2b-7000-8000-000000000001&session_date=2026-11-03&contact_id="+contactID, nil))
			assert.Equal(t, outcome.status, rec.Code, rec.Body.String())
		})
	}

	t.Run("a contact_id that is not one is a 400", func(t *testing.T) {
		handler, _ := newBroadcastHandlerForContactIDTest(t)
		rec := httptest.NewRecorder()
		handler.HandleSendToIndividual(rec, httptest.NewRequest(http.MethodPost, "/api/broadcasts.sendToIndividual",
			bytes.NewBufferString(`{"workspace_id":"ws1","broadcast_id":"b1","contact_id":"ann@example.com"}`)))
		assert.Equal(t, http.StatusBadRequest, rec.Code)
		assert.Contains(t, rec.Body.String(), "invalid contact_id format")

		visitsHandler, _ := newContactVisitsHandlerForTest(t)
		rec = httptest.NewRecorder()
		visitsHandler.handleContactVisits(rec, httptest.NewRequest(http.MethodGet, "/api/webAnalytics.contactVisits?workspace_id=ws1&contact_id=nope", nil))
		assert.Equal(t, http.StatusBadRequest, rec.Code)
		assert.Contains(t, rec.Body.String(), "invalid contact_id format")
	})
}
