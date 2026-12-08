package http

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"

	"github.com/Notifuse/notifuse/internal/domain/mocks"
	pkgmocks "github.com/Notifuse/notifuse/pkg/mocks"

	"github.com/golang/mock/gomock"

	"github.com/stretchr/testify/assert"

	"github.com/stretchr/testify/require"
	"go.opencensus.io/trace"
)

func TestContactTimelineHandler_handleList(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	// Setup mocks
	mockService := mocks.NewMockContactTimelineService(ctrl)
	mockAuthService := mocks.NewMockAuthService(ctrl)
	mockLogger := pkgmocks.NewMockLogger(ctrl)
	mockTracer := pkgmocks.NewMockTracer(ctrl)

	// Mock tracer expectations for all test cases
	mockSpan := &trace.Span{}
	mockTracer.EXPECT().
		StartSpan(gomock.Any(), "ContactTimelineHandler.handleList").
		Return(context.Background(), mockSpan).
		AnyTimes()
	mockTracer.EXPECT().
		EndSpan(mockSpan, nil).
		AnyTimes()
	mockTracer.EXPECT().
		MarkSpanError(gomock.Any(), gomock.Any()).
		AnyTimes()

	// Generate test keys
	jwtSecret := []byte("test-jwt-secret-key-for-testing-32bytes")
	handler := NewContactTimelineHandlerWithTracer(
		mockService,
		mockAuthService,
		func() ([]byte, error) { return jwtSecret, nil },
		mockLogger,
		mockTracer,
	)

	t.Run("Success - List timeline entries", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/timeline.list?workspace_id=ws1&email=user@example.com&limit=10", nil)
		w := httptest.NewRecorder()

		// Mock authentication
		mockAuthService.EXPECT().
			AuthenticateUserForWorkspace(gomock.Any(), "ws1").
			Return(context.Background(), &domain.User{ID: "user1"}, &domain.UserWorkspace{WorkspaceID: "ws1"}, nil)

		// Mock service response
		cursor := "cursor123"
		now := time.Now()
		entries := []*domain.ContactTimelineEntry{
			{
				ID:          "entry1",
				Email:       "user@example.com",
				Operation:   "insert",
				EntityType:  "contact",
				Kind:        "insert_contact",
				Changes:     nil,
				CreatedAt:   now,
				DBCreatedAt: now,
			},
			{
				ID:          "entry2",
				Email:       "user@example.com",
				Operation:   "update",
				EntityType:  "contact",
				Kind:        "update_contact",
				Changes:     map[string]interface{}{"first_name": map[string]interface{}{"old": "John", "new": "Jane"}},
				CreatedAt:   now,
				DBCreatedAt: now,
			},
		}
		mockService.EXPECT().
			List(gomock.Any(), "ws1", domain.ContactDesignation{Email: "user@example.com"}, 10, (*string)(nil), []string(nil)).
			Return(entries, &cursor, nil)

		handler.handleList(w, req)

		assert.Equal(t, http.StatusOK, w.Code)

		var response domain.TimelineListResponse
		err := json.NewDecoder(w.Body).Decode(&response)
		require.NoError(t, err)

		assert.Len(t, response.Timeline, 2)
		assert.NotNil(t, response.NextCursor)
		assert.Equal(t, "cursor123", *response.NextCursor)
		assert.Equal(t, "entry1", response.Timeline[0].ID)
		assert.Equal(t, "insert", response.Timeline[0].Operation)
	})

	t.Run("Success - With cursor pagination", func(t *testing.T) {
		cursor := "existing_cursor"
		req := httptest.NewRequest(http.MethodGet, "/api/timeline.list?workspace_id=ws1&email=user@example.com&cursor="+cursor, nil)
		w := httptest.NewRecorder()

		mockAuthService.EXPECT().
			AuthenticateUserForWorkspace(gomock.Any(), "ws1").
			Return(context.Background(), &domain.User{ID: "user1"}, &domain.UserWorkspace{WorkspaceID: "ws1"}, nil)

		entries := []*domain.ContactTimelineEntry{}
		mockService.EXPECT().
			List(gomock.Any(), "ws1", domain.ContactDesignation{Email: "user@example.com"}, 50, &cursor, []string(nil)).
			Return(entries, nil, nil)

		handler.handleList(w, req)

		assert.Equal(t, http.StatusOK, w.Code)

		var response domain.TimelineListResponse
		err := json.NewDecoder(w.Body).Decode(&response)
		require.NoError(t, err)

		assert.Empty(t, response.Timeline)
		assert.Nil(t, response.NextCursor)
	})

	t.Run("Error - Method not allowed", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/timeline.list?workspace_id=ws1&email=user@example.com", nil)
		w := httptest.NewRecorder()

		handler.handleList(w, req)

		assert.Equal(t, http.StatusMethodNotAllowed, w.Code)
	})

	t.Run("Error - Missing workspace_id", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/timeline.list?email=user@example.com", nil)
		w := httptest.NewRecorder()

		handler.handleList(w, req)

		assert.Equal(t, http.StatusBadRequest, w.Code)
		assert.Contains(t, w.Body.String(), "workspace_id is required")
	})

	t.Run("Error - Missing contact_id and email", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/timeline.list?workspace_id=ws1", nil)
		w := httptest.NewRecorder()

		handler.handleList(w, req)

		assert.Equal(t, http.StatusBadRequest, w.Code)
		assert.Contains(t, w.Body.String(), "contact_id or email is required")
	})

	t.Run("Error - Invalid limit", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/timeline.list?workspace_id=ws1&email=user@example.com&limit=invalid", nil)
		w := httptest.NewRecorder()

		handler.handleList(w, req)

		assert.Equal(t, http.StatusBadRequest, w.Code)
		assert.Contains(t, w.Body.String(), "invalid limit parameter")
	})

	t.Run("Error - Limit exceeds maximum", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/timeline.list?workspace_id=ws1&email=user@example.com&limit=150", nil)
		w := httptest.NewRecorder()

		handler.handleList(w, req)

		assert.Equal(t, http.StatusBadRequest, w.Code)
		assert.Contains(t, w.Body.String(), "limit cannot exceed 100")
	})

	// Only a dead session answers 401: the console signs out on any 401.
	for name, tc := range map[string]struct {
		err    error
		status int
	}{
		"Error - Session expired":             {fmt.Errorf("%w: expired", domain.ErrSessionAuthFailed), http.StatusUnauthorized},
		"Error - Second factor required":      {domain.ErrTwoFactorRequired, http.StatusForbidden},
		"Error - Authentication lookup fails": {assert.AnError, http.StatusInternalServerError},
	} {
		t.Run(name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/timeline.list?workspace_id=ws1&email=user@example.com", nil)
			w := httptest.NewRecorder()

			mockAuthService.EXPECT().
				AuthenticateUserForWorkspace(gomock.Any(), "ws1").
				Return(context.Background(), nil, nil, tc.err)

			mockLogger.EXPECT().Error(gomock.Any())

			handler.handleList(w, req)

			assert.Equal(t, tc.status, w.Code)
		})
	}

	t.Run("Error - Service error", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/timeline.list?workspace_id=ws1&email=user@example.com", nil)
		w := httptest.NewRecorder()

		mockAuthService.EXPECT().
			AuthenticateUserForWorkspace(gomock.Any(), "ws1").
			Return(context.Background(), &domain.User{ID: "user1"}, &domain.UserWorkspace{WorkspaceID: "ws1"}, nil)

		mockService.EXPECT().
			List(gomock.Any(), "ws1", domain.ContactDesignation{Email: "user@example.com"}, 50, (*string)(nil), []string(nil)).
			Return(nil, nil, assert.AnError)

		mockLogger.EXPECT().Error(gomock.Any())

		handler.handleList(w, req)

		assert.Equal(t, http.StatusInternalServerError, w.Code)
		assert.Contains(t, w.Body.String(), "Failed to list timeline entries")
	})

	t.Run("Error - Permission denied", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/timeline.list?workspace_id=ws1&email=user@example.com", nil)
		w := httptest.NewRecorder()

		mockAuthService.EXPECT().
			AuthenticateUserForWorkspace(gomock.Any(), "ws1").
			Return(context.Background(), &domain.User{ID: "user1"}, &domain.UserWorkspace{WorkspaceID: "ws1"}, nil)

		mockService.EXPECT().
			List(gomock.Any(), "ws1", domain.ContactDesignation{Email: "user@example.com"}, 50, (*string)(nil), []string(nil)).
			Return(nil, nil, domain.NewPermissionError(
				domain.PermissionResourceContacts,
				domain.PermissionTypeRead,
				"Insufficient permissions: read access to contacts required",
			))

		mockLogger.EXPECT().Error(gomock.Any())

		handler.handleList(w, req)

		assert.Equal(t, http.StatusForbidden, w.Code)

		var body map[string]interface{}
		require.NoError(t, json.NewDecoder(w.Body).Decode(&body))
		assert.Equal(t, string(domain.PermissionResourceContacts), body["resource"])
		assert.Equal(t, string(domain.PermissionTypeRead), body["permission"])
	})

	t.Run("Success - entity_types passed to the service", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/timeline.list?workspace_id=ws1&email=user@example.com&entity_types=contact,message_history", nil)
		w := httptest.NewRecorder()

		mockAuthService.EXPECT().
			AuthenticateUserForWorkspace(gomock.Any(), "ws1").
			Return(context.Background(), &domain.User{ID: "user1"}, &domain.UserWorkspace{WorkspaceID: "ws1"}, nil)
		mockService.EXPECT().
			List(gomock.Any(), "ws1", domain.ContactDesignation{Email: "user@example.com"}, 50, (*string)(nil), []string{"contact", "message_history"}).
			Return([]*domain.ContactTimelineEntry{}, nil, nil)

		handler.handleList(w, req)

		assert.Equal(t, http.StatusOK, w.Code)
	})

	t.Run("Error - unknown entity type", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/timeline.list?workspace_id=ws1&email=user@example.com&entity_types=contact,bogus", nil)
		w := httptest.NewRecorder()

		handler.handleList(w, req)

		assert.Equal(t, http.StatusBadRequest, w.Code)
		assert.Contains(t, w.Body.String(), "bogus")
	})
}

func TestContactTimelineHandler_RegisterRoutes(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockService := mocks.NewMockContactTimelineService(ctrl)
	mockAuthService := mocks.NewMockAuthService(ctrl)
	mockLogger := pkgmocks.NewMockLogger(ctrl)

	jwtSecret := []byte("test-jwt-secret-key-for-testing-32bytes")
	handler := NewContactTimelineHandler(
		mockService,
		mockAuthService,
		func() ([]byte, error) { return jwtSecret, nil },
		mockLogger,
	)

	mux := http.NewServeMux()
	handler.RegisterRoutes(mux)

	// Test that route is registered
	req := httptest.NewRequest(http.MethodGet, "/api/timeline.list", nil)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	// Should not be 404 (route exists)
	assert.NotEqual(t, http.StatusNotFound, w.Code)
}

// The timeline is asked for a contact by its id as well as by its email: an id nobody has
// answers 404, and an id given with an email its contact does not hold answers 409.
func TestContactTimelineHandler_DesignatesTheContactByID(t *testing.T) {
	const contactID = "0198c0de-0000-7000-8000-00000000000a"

	setup := func(t *testing.T) (*mocks.MockContactTimelineService, *ContactTimelineHandler) {
		ctrl := gomock.NewController(t)
		t.Cleanup(ctrl.Finish)
		mockService := mocks.NewMockContactTimelineService(ctrl)
		mockAuthService := mocks.NewMockAuthService(ctrl)
		mockLogger := pkgmocks.NewMockLogger(ctrl)
		mockLogger.EXPECT().Error(gomock.Any()).AnyTimes()
		mockTracer := pkgmocks.NewMockTracer(ctrl)
		mockSpan := &trace.Span{}
		mockTracer.EXPECT().StartSpan(gomock.Any(), gomock.Any()).Return(context.Background(), mockSpan).AnyTimes()
		mockTracer.EXPECT().EndSpan(mockSpan, nil).AnyTimes()
		mockTracer.EXPECT().MarkSpanError(gomock.Any(), gomock.Any()).AnyTimes()
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), "ws1").
			Return(context.Background(), &domain.User{ID: "user1"}, &domain.UserWorkspace{WorkspaceID: "ws1"}, nil).AnyTimes()
		handler := NewContactTimelineHandlerWithTracer(mockService, mockAuthService,
			func() ([]byte, error) { return []byte("test-jwt-secret-key-for-testing-32bytes"), nil }, mockLogger, mockTracer)
		return mockService, handler
	}
	get := func(handler *ContactTimelineHandler, query string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		handler.handleList(w, httptest.NewRequest(http.MethodGet, "/api/timeline.list?"+query, nil))
		return w
	}

	t.Run("contact_id is passed on, and each entry gives it back with the email", func(t *testing.T) {
		mockService, handler := setup(t)
		mockService.EXPECT().
			List(gomock.Any(), "ws1", domain.ContactDesignation{ContactID: contactID}, 50, (*string)(nil), []string(nil)).
			Return([]*domain.ContactTimelineEntry{{ID: "e1", ContactID: contactID, Email: "user@example.com", Kind: "contact.created"}}, nil, nil)

		w := get(handler, "workspace_id=ws1&contact_id="+contactID)

		require.Equal(t, http.StatusOK, w.Code)
		var response struct {
			Timeline []map[string]interface{} `json:"timeline"`
		}
		require.NoError(t, json.NewDecoder(w.Body).Decode(&response))
		require.Len(t, response.Timeline, 1)
		assert.Equal(t, contactID, response.Timeline[0]["contact_id"])
		assert.Equal(t, "user@example.com", response.Timeline[0]["email"])
	})

	t.Run("an id nobody has answers 404", func(t *testing.T) {
		mockService, handler := setup(t)
		mockService.EXPECT().List(gomock.Any(), "ws1", gomock.Any(), 50, gomock.Any(), gomock.Any()).Return(nil, nil, domain.ErrContactNotFound)

		assert.Equal(t, http.StatusNotFound, get(handler, "workspace_id=ws1&contact_id="+contactID).Code)
	})

	t.Run("an id and an email that designate different contacts answer 409", func(t *testing.T) {
		mockService, handler := setup(t)
		mockService.EXPECT().
			List(gomock.Any(), "ws1", domain.ContactDesignation{ContactID: contactID, Email: "other@example.com"}, 50, gomock.Any(), gomock.Any()).
			Return(nil, nil, &domain.ErrContactIdentityConflict{
				Lookup:        domain.ContactUpsertLookup{ID: contactID, ByID: contactID, Email: "other@example.com"},
				RenameRefused: true,
			})

		assert.Equal(t, http.StatusConflict, get(handler, "workspace_id=ws1&contact_id="+contactID+"&email=other@example.com").Code)
	})

	t.Run("a contact_id that is not an id answers 400", func(t *testing.T) {
		_, handler := setup(t)
		w := get(handler, "workspace_id=ws1&contact_id=42")
		assert.Equal(t, http.StatusBadRequest, w.Code)
		assert.Contains(t, w.Body.String(), "invalid contact_id format")
	})
}
