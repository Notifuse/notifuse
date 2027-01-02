package http

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"

	"github.com/Notifuse/notifuse/internal/domain/mocks"
	pkgmocks "github.com/Notifuse/notifuse/pkg/mocks"

	"github.com/golang/mock/gomock"

	"github.com/stretchr/testify/assert"

	"github.com/stretchr/testify/require"
)

// Helper function to set up the test environment for transactional handler tests
func setupTransactionalHandlerTest(t *testing.T) (*mocks.MockTransactionalNotificationService, *pkgmocks.MockLogger, *TransactionalNotificationHandler) {
	ctrl := gomock.NewController(t)
	mockService := mocks.NewMockTransactionalNotificationService(ctrl)
	mockLogger := pkgmocks.NewMockLogger(ctrl)

	// For tests we don't need the actual key, we can create a new one
	jwtSecret := []byte("test-jwt-secret-key-for-testing-32bytes")
	handler := NewTransactionalNotificationHandler(mockService, func() ([]byte, error) { return jwtSecret, nil }, mockLogger, false)

	return mockService, mockLogger, handler
}

// Helper to create a sample transactional notification
func createTestTransactionalNotification() *domain.TransactionalNotification {
	now := time.Now().UTC()
	return &domain.TransactionalNotification{
		ID:          "test-notification",
		Name:        "Test Notification",
		Description: "Test notification description",
		Channels: domain.ChannelTemplates{
			domain.TransactionalChannelEmail: {
				TemplateID: "template-123",
				Settings: domain.MapOfAny{
					"subject": "Test Subject",
				},
			},
		},
		Metadata:  domain.MapOfAny{"category": "test"},
		CreatedAt: now,
		UpdatedAt: now,
	}
}

func TestNewTransactionalNotificationHandler(t *testing.T) {
	// Arrange
	ctrl := gomock.NewController(t)
	mockService := mocks.NewMockTransactionalNotificationService(ctrl)
	mockLogger := pkgmocks.NewMockLogger(ctrl)

	jwtSecret := []byte("test-jwt-secret-key-for-testing-32bytes")
	// Act
	handler := NewTransactionalNotificationHandler(mockService, func() ([]byte, error) { return jwtSecret, nil }, mockLogger, false)

	// Assert
	assert.NotNil(t, handler)
	assert.Equal(t, mockService, handler.service)
	assert.NotNil(t, handler.getJWTSecret)
	assert.Equal(t, mockLogger, handler.logger)
}

func TestTransactionalNotificationHandler_RegisterRoutes(t *testing.T) {
	// Arrange
	_, _, handler := setupTransactionalHandlerTest(t)

	// Create a multiplexer to register routes with
	mux := http.NewServeMux()

	// Act - Register routes with the mux
	handler.RegisterRoutes(mux)

	// Create a test server with the mux
	server := httptest.NewServer(mux)
	defer server.Close()

	// Test routes (we'll make unauthenticated requests which should return 401)
	routesToTest := []string{
		"/api/transactional.list",
		"/api/transactional.get",
		"/api/transactional.create",
		"/api/transactional.update",
		"/api/transactional.delete",
		"/api/transactional.send",
	}

	// Make requests to verify routes are registered
	for _, route := range routesToTest {
		t.Run(route, func(t *testing.T) {
			req, err := http.NewRequest(routeMethod(route), server.URL+route, nil)
			require.NoError(t, err)

			client := &http.Client{}
			resp, err := client.Do(req)
			require.NoError(t, err)
			defer func() { _ = resp.Body.Close() }()

			// We expect 401 Unauthorized since we didn't authenticate
			// The important part is that the route exists and returns a response
			assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
		})
	}
}

// Helper to determine appropriate method for testing routes
func routeMethod(route string) string {
	if strings.HasSuffix(route, ".list") || strings.HasSuffix(route, ".get") {
		return http.MethodGet
	}
	return http.MethodPost
}

func TestTransactionalNotificationHandler_HandleList(t *testing.T) {
	mockService, mockLogger, handler := setupTransactionalHandlerTest(t)

	workspaceID := "workspace1"

	testCases := []struct {
		name           string
		method         string
		queryParams    url.Values
		setupMock      func()
		expectedStatus int
		checkResponse  func(t *testing.T, response map[string]interface{})
	}{
		{
			name:   "method not allowed",
			method: http.MethodPost,
			queryParams: url.Values{
				"workspace_id": []string{workspaceID},
			},
			setupMock:      func() {},
			expectedStatus: http.StatusMethodNotAllowed,
			checkResponse:  nil,
		},
		{
			name:           "missing workspace ID",
			method:         http.MethodGet,
			queryParams:    url.Values{},
			setupMock:      func() {},
			expectedStatus: http.StatusBadRequest,
			checkResponse:  nil,
		},
		{
			name:   "successful empty list",
			method: http.MethodGet,
			queryParams: url.Values{
				"workspace_id": []string{workspaceID},
			},
			setupMock: func() {
				mockService.EXPECT().
					ListNotifications(gomock.Any(), workspaceID, gomock.Any(), gomock.Any(), gomock.Any()).
					Return([]*domain.TransactionalNotification{}, 0, nil)
			},
			expectedStatus: http.StatusOK,
			checkResponse: func(t *testing.T, response map[string]interface{}) {
				notifications, ok := response["notifications"].([]interface{})
				assert.True(t, ok)
				assert.Empty(t, notifications)
				assert.Equal(t, float64(0), response["total"])
			},
		},
		{
			name:   "successful list with notifications",
			method: http.MethodGet,
			queryParams: url.Values{
				"workspace_id": []string{workspaceID},
				"limit":        []string{"10"},
				"offset":       []string{"0"},
			},
			setupMock: func() {
				notification := createTestTransactionalNotification()
				mockService.EXPECT().
					ListNotifications(
						gomock.Any(),
						workspaceID,
						gomock.Any(),
						10,
						0,
					).
					Return([]*domain.TransactionalNotification{notification}, 1, nil)
			},
			expectedStatus: http.StatusOK,
			checkResponse: func(t *testing.T, response map[string]interface{}) {
				notifications, ok := response["notifications"].([]interface{})
				assert.True(t, ok)
				assert.Len(t, notifications, 1)
				assert.Equal(t, float64(1), response["total"])

				notification := notifications[0].(map[string]interface{})
				assert.Equal(t, "test-notification", notification["id"])
				assert.Equal(t, "Test Notification", notification["name"])
			},
		},
		{
			name:   "service error",
			method: http.MethodGet,
			queryParams: url.Values{
				"workspace_id": []string{workspaceID},
			},
			setupMock: func() {
				mockService.EXPECT().
					ListNotifications(gomock.Any(), workspaceID, gomock.Any(), gomock.Any(), gomock.Any()).
					Return(nil, 0, errors.New("service error"))

				mockLogger.EXPECT().
					WithField("error", "service error").
					Return(mockLogger)
				mockLogger.EXPECT().
					Error("Failed to list transactional notifications")
			},
			expectedStatus: http.StatusInternalServerError,
			checkResponse:  nil,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			// Setup mock expectations
			tc.setupMock()

			// Create request
			req := httptest.NewRequest(tc.method, "/api/transactional.list?"+tc.queryParams.Encode(), nil)
			w := httptest.NewRecorder()

			// Call handler method
			handler.handleList(w, req)

			// Check status code
			assert.Equal(t, tc.expectedStatus, w.Code)

			// Check response content
			if tc.checkResponse != nil {
				var response map[string]interface{}
				err := json.NewDecoder(w.Body).Decode(&response)
				require.NoError(t, err)
				tc.checkResponse(t, response)
			}
		})
	}
}

func TestTransactionalNotificationHandler_HandleGet(t *testing.T) {
	mockService, mockLogger, handler := setupTransactionalHandlerTest(t)

	workspaceID := "workspace1"
	notificationID := "test-notification"

	testCases := []struct {
		name           string
		method         string
		queryParams    url.Values
		setupMock      func()
		expectedStatus int
		checkResponse  func(t *testing.T, response map[string]interface{})
	}{
		{
			name:   "method not allowed",
			method: http.MethodPost,
			queryParams: url.Values{
				"workspace_id": []string{workspaceID},
				"id":           []string{notificationID},
			},
			setupMock:      func() {},
			expectedStatus: http.StatusMethodNotAllowed,
			checkResponse:  nil,
		},
		{
			name:   "missing workspace ID",
			method: http.MethodGet,
			queryParams: url.Values{
				"id": []string{notificationID},
			},
			setupMock:      func() {},
			expectedStatus: http.StatusBadRequest,
			checkResponse:  nil,
		},
		{
			name:   "missing notification ID",
			method: http.MethodGet,
			queryParams: url.Values{
				"workspace_id": []string{workspaceID},
			},
			setupMock:      func() {},
			expectedStatus: http.StatusBadRequest,
			checkResponse:  nil,
		},
		{
			name:   "notification not found",
			method: http.MethodGet,
			queryParams: url.Values{
				"workspace_id": []string{workspaceID},
				"id":           []string{notificationID},
			},
			setupMock: func() {
				mockService.EXPECT().
					GetNotification(gomock.Any(), workspaceID, notificationID).
					Return(nil, &domain.ErrNotFound{Entity: "transactional_notification", ID: notificationID})
			},
			expectedStatus: http.StatusNotFound,
			checkResponse: func(t *testing.T, response map[string]interface{}) {
				assert.Equal(t, "transactional_notification not found with ID: "+notificationID, response["error"])
			},
		},
		{
			name:   "successful get",
			method: http.MethodGet,
			queryParams: url.Values{
				"workspace_id": []string{workspaceID},
				"id":           []string{notificationID},
			},
			setupMock: func() {
				notification := createTestTransactionalNotification()
				mockService.EXPECT().
					GetNotification(gomock.Any(), workspaceID, notificationID).
					Return(notification, nil)
			},
			expectedStatus: http.StatusOK,
			checkResponse: func(t *testing.T, response map[string]interface{}) {
				notification, ok := response["notification"].(map[string]interface{})
				assert.True(t, ok)
				assert.Equal(t, notificationID, notification["id"])
				assert.Equal(t, "Test Notification", notification["name"])
				assert.Equal(t, "Test notification description", notification["description"])
			},
		},
		{
			name:   "service error",
			method: http.MethodGet,
			queryParams: url.Values{
				"workspace_id": []string{workspaceID},
				"id":           []string{notificationID},
			},
			setupMock: func() {
				mockService.EXPECT().
					GetNotification(gomock.Any(), workspaceID, notificationID).
					Return(nil, errors.New("service error"))

				mockLogger.EXPECT().
					WithField(gomock.Eq("error"), gomock.Eq("service error")).
					Return(mockLogger)
				mockLogger.EXPECT().
					Error(gomock.Eq("Failed to get transactional notification"))
			},
			expectedStatus: http.StatusInternalServerError,
			checkResponse:  nil,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			// Setup mock expectations
			tc.setupMock()

			// Create request
			req := httptest.NewRequest(tc.method, "/api/transactional.get?"+tc.queryParams.Encode(), nil)
			w := httptest.NewRecorder()

			// Call handler method
			handler.handleGet(w, req)

			// Check status code
			assert.Equal(t, tc.expectedStatus, w.Code)

			// Check response content
			if tc.checkResponse != nil {
				var response map[string]interface{}
				err := json.NewDecoder(w.Body).Decode(&response)
				require.NoError(t, err)
				tc.checkResponse(t, response)
			}
		})
	}
}

func TestTransactionalNotificationHandler_HandleCreate(t *testing.T) {
	mockService, mockLogger, handler := setupTransactionalHandlerTest(t)

	workspaceID := "workspace1"

	// Valid request body for creation
	validCreateParams := domain.TransactionalNotificationCreateParams{
		ID:          "test-notification",
		Name:        "Test Notification",
		Description: "Test notification description",
		Channels: domain.ChannelTemplates{
			domain.TransactionalChannelEmail: {
				TemplateID: "template-123",
				Settings: domain.MapOfAny{
					"subject": "Test Subject",
				},
			},
		},
	}

	validReqBody := domain.CreateTransactionalRequest{
		WorkspaceID:  workspaceID,
		Notification: validCreateParams,
	}

	testCases := []struct {
		name           string
		method         string
		requestBody    interface{}
		setupMock      func()
		expectedStatus int
		checkResponse  func(t *testing.T, response map[string]interface{})
	}{
		{
			name:           "method not allowed",
			method:         http.MethodGet,
			requestBody:    nil,
			setupMock:      func() {},
			expectedStatus: http.StatusMethodNotAllowed,
			checkResponse:  nil,
		},
		{
			name:        "invalid request body",
			method:      http.MethodPost,
			requestBody: "invalid json",
			setupMock: func() {
				mockLogger.EXPECT().
					WithField("error", gomock.Any()).
					Return(mockLogger)
				mockLogger.EXPECT().
					Error("Failed to decode request body")
			},
			expectedStatus: http.StatusBadRequest,
			checkResponse:  nil,
		},
		{
			name:   "missing required fields",
			method: http.MethodPost,
			requestBody: domain.CreateTransactionalRequest{
				WorkspaceID:  workspaceID,
				Notification: domain.TransactionalNotificationCreateParams{
					// Missing required fields
				},
			},
			setupMock:      func() {},
			expectedStatus: http.StatusBadRequest,
			checkResponse:  nil,
		},
		{
			name:        "successful creation",
			method:      http.MethodPost,
			requestBody: validReqBody,
			setupMock: func() {
				notification := createTestTransactionalNotification()
				mockService.EXPECT().
					CreateNotification(gomock.Any(), workspaceID, gomock.Any()).
					Return(notification, nil)
			},
			expectedStatus: http.StatusCreated,
			checkResponse: func(t *testing.T, response map[string]interface{}) {
				notification, ok := response["notification"].(map[string]interface{})
				assert.True(t, ok)
				assert.Equal(t, "test-notification", notification["id"])
				assert.Equal(t, "Test Notification", notification["name"])
			},
		},
		{
			name:        "an ID held by a deleted notification",
			method:      http.MethodPost,
			requestBody: validReqBody,
			setupMock: func() {
				mockService.EXPECT().
					CreateNotification(gomock.Any(), workspaceID, gomock.Any()).
					Return(nil, fmt.Errorf("failed to create notification: %w",
						domain.NewAlreadyExistsError("transactional_notification", "test-notification", true)))
			},
			expectedStatus: http.StatusConflict,
			checkResponse: func(t *testing.T, response map[string]interface{}) {
				assert.Equal(t, map[string]interface{}{
					"entity": "transactional_notification", "id": "test-notification", "deleted": true,
				}, response["already_exists"])
			},
		},
		{
			name:        "template validation error",
			method:      http.MethodPost,
			requestBody: validReqBody,
			setupMock: func() {
				mockService.EXPECT().
					CreateNotification(gomock.Any(), workspaceID, gomock.Any()).
					Return(nil, errors.New("invalid template: missing required field"))

				mockLogger.EXPECT().
					WithField("error", "invalid template: missing required field").
					Return(mockLogger)
				mockLogger.EXPECT().
					Error("Failed to create transactional notification")
			},
			expectedStatus: http.StatusBadRequest,
			checkResponse:  nil,
		},
		{
			name:        "service error",
			method:      http.MethodPost,
			requestBody: validReqBody,
			setupMock: func() {
				mockService.EXPECT().
					CreateNotification(gomock.Any(), workspaceID, gomock.Any()).
					Return(nil, errors.New("service error"))

				mockLogger.EXPECT().
					WithField("error", "service error").
					Return(mockLogger)
				mockLogger.EXPECT().
					Error("Failed to create transactional notification")
			},
			expectedStatus: http.StatusInternalServerError,
			checkResponse:  nil,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			// Setup mock expectations
			tc.setupMock()

			// Create request body
			var reqBody []byte
			var err error

			switch body := tc.requestBody.(type) {
			case string:
				reqBody = []byte(body)
			default:
				reqBody, err = json.Marshal(body)
				require.NoError(t, err)
			}

			// Create request
			req := httptest.NewRequest(tc.method, "/api/transactional.create", bytes.NewBuffer(reqBody))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()

			// Call handler method
			handler.handleCreate(w, req)

			// Check status code
			assert.Equal(t, tc.expectedStatus, w.Code)

			// Check response content
			if tc.checkResponse != nil {
				var response map[string]interface{}
				err := json.NewDecoder(w.Body).Decode(&response)
				require.NoError(t, err)
				tc.checkResponse(t, response)
			}
		})
	}
}

func TestTransactionalNotificationHandler_HandleUpdate(t *testing.T) {
	mockService, mockLogger, handler := setupTransactionalHandlerTest(t)

	workspaceID := "workspace1"
	notificationID := "test-notification"

	// Valid request body for update
	updatedDescription := "Updated description"
	validUpdateParams := domain.TransactionalNotificationUpdateParams{
		Name:        "Updated Notification",
		Description: &updatedDescription,
	}

	validReqBody := domain.UpdateTransactionalRequest{
		WorkspaceID: workspaceID,
		ID:          notificationID,
		Updates:     validUpdateParams,
	}

	testCases := []struct {
		name           string
		method         string
		requestBody    interface{}
		setupMock      func()
		expectedStatus int
		checkResponse  func(t *testing.T, response map[string]interface{})
	}{
		{
			name:           "method not allowed",
			method:         http.MethodGet,
			requestBody:    nil,
			setupMock:      func() {},
			expectedStatus: http.StatusMethodNotAllowed,
			checkResponse:  nil,
		},
		{
			name:        "invalid request body",
			method:      http.MethodPost,
			requestBody: "invalid json",
			setupMock: func() {
				mockLogger.EXPECT().
					WithField(gomock.Eq("error"), gomock.Any()).
					Return(mockLogger)
				mockLogger.EXPECT().
					Error(gomock.Eq("Failed to decode request body"))
			},
			expectedStatus: http.StatusBadRequest,
			checkResponse:  nil,
		},
		{
			name:        "missing required fields",
			method:      http.MethodPost,
			requestBody: domain.UpdateTransactionalRequest{
				// Missing required fields
			},
			setupMock:      func() {},
			expectedStatus: http.StatusBadRequest,
			checkResponse:  nil,
		},
		{
			name:        "notification not found",
			method:      http.MethodPost,
			requestBody: validReqBody,
			setupMock: func() {
				mockService.EXPECT().
					UpdateNotification(gomock.Any(), workspaceID, notificationID, gomock.Any()).
					Return(nil, &domain.ErrNotFound{Entity: "transactional_notification", ID: notificationID})
			},
			expectedStatus: http.StatusNotFound,
			checkResponse: func(t *testing.T, response map[string]interface{}) {
				assert.Equal(t, "transactional_notification not found with ID: "+notificationID, response["error"])
			},
		},
		{
			name:        "successful update",
			method:      http.MethodPost,
			requestBody: validReqBody,
			setupMock: func() {
				updatedNotification := createTestTransactionalNotification()
				updatedNotification.Name = "Updated Notification"
				updatedNotification.Description = "Updated description"

				mockService.EXPECT().
					UpdateNotification(gomock.Any(), workspaceID, notificationID, gomock.Any()).
					Return(updatedNotification, nil)
			},
			expectedStatus: http.StatusOK,
			checkResponse: func(t *testing.T, response map[string]interface{}) {
				notification, ok := response["notification"].(map[string]interface{})
				assert.True(t, ok)
				assert.Equal(t, notificationID, notification["id"])
				assert.Equal(t, "Updated Notification", notification["name"])
				assert.Equal(t, "Updated description", notification["description"])
			},
		},
		{
			name:        "template validation error",
			method:      http.MethodPost,
			requestBody: validReqBody,
			setupMock: func() {
				mockService.EXPECT().
					UpdateNotification(gomock.Any(), workspaceID, notificationID, gomock.Any()).
					Return(nil, errors.New("invalid template: missing required field"))
			},
			expectedStatus: http.StatusBadRequest,
			checkResponse:  nil,
		},
		{
			name:        "service error",
			method:      http.MethodPost,
			requestBody: validReqBody,
			setupMock: func() {
				mockService.EXPECT().
					UpdateNotification(gomock.Any(), workspaceID, notificationID, gomock.Any()).
					Return(nil, errors.New("service error"))

				mockLogger.EXPECT().
					WithField(gomock.Eq("error"), gomock.Eq("service error")).
					Return(mockLogger)
				mockLogger.EXPECT().
					Error(gomock.Eq("Failed to update transactional notification"))
			},
			expectedStatus: http.StatusInternalServerError,
			checkResponse:  nil,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			// Setup mock expectations
			tc.setupMock()

			// Create request body
			var reqBody []byte
			var err error

			switch body := tc.requestBody.(type) {
			case string:
				reqBody = []byte(body)
			default:
				reqBody, err = json.Marshal(body)
				require.NoError(t, err)
			}

			// Create request
			req := httptest.NewRequest(tc.method, "/api/transactional.update", bytes.NewBuffer(reqBody))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()

			// Call handler method
			handler.handleUpdate(w, req)

			// Check status code
			assert.Equal(t, tc.expectedStatus, w.Code)

			// Check response content
			if tc.checkResponse != nil {
				var response map[string]interface{}
				err := json.NewDecoder(w.Body).Decode(&response)
				require.NoError(t, err)
				tc.checkResponse(t, response)
			}
		})
	}
}

// The handler decodes the body the console sends: an empty description reaches the service as an
// instruction to clear it, an absent one as nothing to change.
func TestTransactionalNotificationHandler_HandleUpdate_Description(t *testing.T) {
	tests := []struct {
		name string
		body string
		// nil when the service must receive no description
		want *string
	}{
		{name: "empty clears", body: `{"workspace_id":"workspace1","id":"n1","updates":{"description":""}}`, want: ptrToString("")},
		{name: "absent keeps", body: `{"workspace_id":"workspace1","id":"n1","updates":{"name":"Renamed"}}`, want: nil},
		{name: "text replaces", body: `{"workspace_id":"workspace1","id":"n1","updates":{"description":"New"}}`, want: ptrToString("New")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mockService, _, handler := setupTransactionalHandlerTest(t)
			mockService.EXPECT().
				UpdateNotification(gomock.Any(), "workspace1", "n1", gomock.Any()).
				DoAndReturn(func(_ context.Context, _, _ string, params domain.TransactionalNotificationUpdateParams) (*domain.TransactionalNotification, error) {
					if tt.want == nil {
						assert.Nil(t, params.Description)
					} else {
						require.NotNil(t, params.Description)
						assert.Equal(t, *tt.want, *params.Description)
					}
					return createTestTransactionalNotification(), nil
				})

			req := httptest.NewRequest(http.MethodPost, "/api/transactional.update", bytes.NewBufferString(tt.body))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			handler.handleUpdate(w, req)
			assert.Equal(t, http.StatusOK, w.Code)
		})
	}
}

func ptrToString(s string) *string { return &s }

func TestTransactionalNotificationHandler_HandleDelete(t *testing.T) {
	mockService, mockLogger, handler := setupTransactionalHandlerTest(t)

	workspaceID := "workspace1"
	notificationID := "test-notification"

	validReqBody := domain.DeleteTransactionalRequest{
		WorkspaceID: workspaceID,
		ID:          notificationID,
	}

	testCases := []struct {
		name           string
		method         string
		requestBody    interface{}
		setupMock      func()
		expectedStatus int
		checkResponse  func(t *testing.T, response map[string]interface{})
	}{
		{
			name:           "method not allowed",
			method:         http.MethodGet,
			requestBody:    nil,
			setupMock:      func() {},
			expectedStatus: http.StatusMethodNotAllowed,
			checkResponse:  nil,
		},
		{
			name:        "invalid request body",
			method:      http.MethodPost,
			requestBody: "invalid json",
			setupMock: func() {
				mockLogger.EXPECT().
					WithField(gomock.Eq("error"), gomock.Any()).
					Return(mockLogger)
				mockLogger.EXPECT().
					Error(gomock.Eq("Failed to decode request body"))
			},
			expectedStatus: http.StatusBadRequest,
			checkResponse:  nil,
		},
		{
			name:        "missing required fields",
			method:      http.MethodPost,
			requestBody: domain.DeleteTransactionalRequest{
				// Missing required fields
			},
			setupMock:      func() {},
			expectedStatus: http.StatusBadRequest,
			checkResponse:  nil,
		},
		{
			name:        "notification not found",
			method:      http.MethodPost,
			requestBody: validReqBody,
			setupMock: func() {
				mockService.EXPECT().
					DeleteNotification(gomock.Any(), workspaceID, notificationID).
					Return(&domain.ErrNotFound{Entity: "transactional_notification", ID: notificationID})
			},
			expectedStatus: http.StatusNotFound,
			checkResponse: func(t *testing.T, response map[string]interface{}) {
				assert.Equal(t, "transactional_notification not found with ID: "+notificationID, response["error"])
			},
		},
		{
			name:        "successful deletion",
			method:      http.MethodPost,
			requestBody: validReqBody,
			setupMock: func() {
				mockService.EXPECT().
					DeleteNotification(gomock.Any(), workspaceID, notificationID).
					Return(nil)
			},
			expectedStatus: http.StatusOK,
			checkResponse: func(t *testing.T, response map[string]interface{}) {
				success, ok := response["success"].(bool)
				assert.True(t, ok)
				assert.True(t, success)
			},
		},
		{
			name:        "service error",
			method:      http.MethodPost,
			requestBody: validReqBody,
			setupMock: func() {
				mockService.EXPECT().
					DeleteNotification(gomock.Any(), workspaceID, notificationID).
					Return(errors.New("service error"))

				mockLogger.EXPECT().
					WithField(gomock.Eq("error"), gomock.Eq("service error")).
					Return(mockLogger)
				mockLogger.EXPECT().
					Error(gomock.Eq("Failed to delete transactional notification"))
			},
			expectedStatus: http.StatusInternalServerError,
			checkResponse:  nil,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			// Setup mock expectations
			tc.setupMock()

			// Create request body
			var reqBody []byte
			var err error

			switch body := tc.requestBody.(type) {
			case string:
				reqBody = []byte(body)
			default:
				reqBody, err = json.Marshal(body)
				require.NoError(t, err)
			}

			// Create request
			req := httptest.NewRequest(tc.method, "/api/transactional.delete", bytes.NewBuffer(reqBody))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()

			// Call handler method
			handler.handleDelete(w, req)

			// Check status code
			assert.Equal(t, tc.expectedStatus, w.Code)

			// Check response content
			if tc.checkResponse != nil {
				var response map[string]interface{}
				err := json.NewDecoder(w.Body).Decode(&response)
				require.NoError(t, err)
				tc.checkResponse(t, response)
			}
		})
	}
}

func TestTransactionalNotificationHandler_HandleSend(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockService := mocks.NewMockTransactionalNotificationService(ctrl)
	mockLogger := pkgmocks.NewMockLogger(ctrl)

	// For tests we don't need the actual key, we can create a new one
	jwtSecret := []byte("test-jwt-secret-key-for-testing-32bytes")
	handler := NewTransactionalNotificationHandler(mockService, func() ([]byte, error) { return jwtSecret, nil }, mockLogger, false)

	workspaceID := "workspace1"
	notificationID := "test-notification"

	validReqBody := domain.SendTransactionalRequest{
		WorkspaceID: workspaceID,
		Notification: domain.TransactionalNotificationSendParams{
			ID: notificationID,
			Contact: &domain.Contact{
				Email: "test@example.com",
			},
			Data: domain.MapOfAny{
				"name": "Test User",
			},
			Channels: []domain.TransactionalChannel{domain.TransactionalChannelEmail}, // Required field
		},
	}

	testCases := []struct {
		name           string
		method         string
		requestBody    interface{}
		setupMock      func()
		expectedStatus int
		checkResponse  func(t *testing.T, response map[string]interface{})
	}{
		{
			name:           "method not allowed",
			method:         http.MethodGet,
			requestBody:    nil,
			setupMock:      func() {},
			expectedStatus: http.StatusMethodNotAllowed,
			checkResponse:  nil,
		},
		{
			name:        "invalid request body",
			method:      http.MethodPost,
			requestBody: "invalid json",
			setupMock: func() {
				// Set expectation for logger mock
				mockLogger.EXPECT().
					WithField(gomock.Eq("error"), gomock.Any()).
					Return(mockLogger)
				mockLogger.EXPECT().
					Error(gomock.Eq("Failed to decode request body"))
			},
			expectedStatus: http.StatusBadRequest,
			checkResponse:  nil,
		},
		{
			name:   "missing required fields",
			method: http.MethodPost,
			requestBody: domain.SendTransactionalRequest{
				WorkspaceID:  workspaceID,
				Notification: domain.TransactionalNotificationSendParams{
					// Missing ID and Contact
				},
			},
			setupMock:      func() {},
			expectedStatus: http.StatusBadRequest,
			checkResponse:  nil,
		},
		{
			name:   "invalid contact",
			method: http.MethodPost,
			requestBody: domain.SendTransactionalRequest{
				WorkspaceID: workspaceID,
				Notification: domain.TransactionalNotificationSendParams{
					ID:       notificationID,
					Contact:  &domain.Contact{}, // Empty contact
					Channels: []domain.TransactionalChannel{domain.TransactionalChannelEmail},
				},
			},
			setupMock:      func() {},
			expectedStatus: http.StatusBadRequest,
			checkResponse:  nil,
		},
		{
			name:        "notification not found",
			method:      http.MethodPost,
			requestBody: validReqBody,
			setupMock: func() {
				mockService.EXPECT().
					SendNotificationWithResult(gomock.Any(), gomock.Eq(workspaceID), gomock.Any()).
					Return(domain.TransactionalSendResult{}, fmt.Errorf("failed to get notification: %w", &domain.ErrNotFound{Entity: "transactional_notification", ID: notificationID}))
			},
			// Found by type, and kept at the 400 the send documents.
			expectedStatus: http.StatusBadRequest,
			checkResponse: func(t *testing.T, response map[string]interface{}) {
				assert.Equal(t, "failed to get notification: transactional_notification not found with ID: "+notificationID, response["error"])
			},
		},
		{
			name:   "sender chosen in email_options that the integration does not have",
			method: http.MethodPost,
			requestBody: map[string]interface{}{
				"workspace_id": workspaceID,
				"notification": map[string]interface{}{
					"id":            notificationID,
					"contact":       map[string]interface{}{"email": "test@example.com"},
					"channels":      []string{"email"},
					"email_options": map[string]interface{}{"sender_id": "no-such-sender"},
				},
			},
			setupMock: func() {
				mockService.EXPECT().
					SendNotificationWithResult(gomock.Any(), gomock.Eq(workspaceID), gomock.Any()).
					DoAndReturn(func(_ context.Context, _ string, params domain.TransactionalNotificationSendParams) (domain.TransactionalSendResult, error) {
						assert.Equal(t, "no-such-sender", params.EmailOptions.SenderID)
						return domain.TransactionalSendResult{}, fmt.Errorf("%w: %s", domain.ErrSenderNotFound, params.EmailOptions.SenderID)
					})

				mockLogger.EXPECT().
					WithField(gomock.Eq("error"), gomock.Any()).
					Return(mockLogger)
				mockLogger.EXPECT().
					Error(gomock.Eq("Failed to send transactional notification"))
			},
			expectedStatus: http.StatusBadRequest,
			checkResponse: func(t *testing.T, response map[string]interface{}) {
				assert.Equal(t, "sender not found: no-such-sender", response["error"])
			},
		},
		{
			name:        "notification inactive",
			method:      http.MethodPost,
			requestBody: validReqBody,
			setupMock: func() {
				mockService.EXPECT().
					SendNotificationWithResult(gomock.Any(), gomock.Eq(workspaceID), gomock.Any()).
					Return(domain.TransactionalSendResult{}, errors.New("notification not active"))

				mockLogger.EXPECT().
					WithField(gomock.Eq("error"), gomock.Any()).
					Return(mockLogger)
				mockLogger.EXPECT().
					Error(gomock.Eq("Failed to send transactional notification"))
			},
			expectedStatus: http.StatusBadRequest,
			checkResponse:  nil,
		},
		{
			name:        "no valid channels",
			method:      http.MethodPost,
			requestBody: validReqBody,
			setupMock: func() {
				mockService.EXPECT().
					SendNotificationWithResult(gomock.Any(), gomock.Eq(workspaceID), gomock.Any()).
					Return(domain.TransactionalSendResult{}, errors.New("no valid channels"))

				mockLogger.EXPECT().
					WithField(gomock.Eq("error"), gomock.Any()).
					Return(mockLogger)
				mockLogger.EXPECT().
					Error(gomock.Eq("Failed to send transactional notification"))
			},
			expectedStatus: http.StatusBadRequest,
			checkResponse:  nil,
		},
		{
			name:        "successful send",
			method:      http.MethodPost,
			requestBody: validReqBody,
			setupMock: func() {
				mockService.EXPECT().
					SendNotificationWithResult(gomock.Any(), gomock.Eq(workspaceID), gomock.Any()).
					Return(domain.TransactionalSendResult{MessageID: "msg_123"}, nil)
			},
			expectedStatus: http.StatusOK,
			checkResponse: func(t *testing.T, response map[string]interface{}) {
				success, ok := response["success"].(bool)
				assert.True(t, ok)
				assert.True(t, success)

				messageID, ok := response["message_id"].(string)
				assert.True(t, ok)
				assert.Equal(t, "msg_123", messageID)
			},
		},
		{
			name:   "with cc and bcc valid emails",
			method: http.MethodPost,
			requestBody: domain.SendTransactionalRequest{
				WorkspaceID: workspaceID,
				Notification: domain.TransactionalNotificationSendParams{
					ID: notificationID,
					Contact: &domain.Contact{
						Email: "test@example.com",
					},
					Data: domain.MapOfAny{
						"name": "Test User",
					},
					Channels: []domain.TransactionalChannel{domain.TransactionalChannelEmail},
					EmailOptions: domain.EmailOptions{
						CC:  []string{"cc1@example.com", "cc2@example.com"},
						BCC: []string{"bcc@example.com"},
					},
				},
			},
			setupMock: func() {
				mockService.EXPECT().
					SendNotificationWithResult(gomock.Any(), gomock.Eq(workspaceID), gomock.Any()).
					DoAndReturn(func(ctx context.Context, wsID string, params domain.TransactionalNotificationSendParams) (domain.TransactionalSendResult, error) {
						// Verify cc and bcc are passed correctly
						assert.Equal(t, []string{"cc1@example.com", "cc2@example.com"}, params.EmailOptions.CC)
						assert.Equal(t, []string{"bcc@example.com"}, params.EmailOptions.BCC)
						assert.Contains(t, params.Channels, domain.TransactionalChannelEmail)
						return domain.TransactionalSendResult{MessageID: "msg_with_cc_bcc"}, nil
					})
			},
			expectedStatus: http.StatusOK,
			checkResponse: func(t *testing.T, response map[string]interface{}) {
				success, ok := response["success"].(bool)
				assert.True(t, ok)
				assert.True(t, success)

				messageID, ok := response["message_id"].(string)
				assert.True(t, ok)
				assert.Equal(t, "msg_with_cc_bcc", messageID)
			},
		},
		{
			name:   "with invalid cc email",
			method: http.MethodPost,
			requestBody: domain.SendTransactionalRequest{
				WorkspaceID: workspaceID,
				Notification: domain.TransactionalNotificationSendParams{
					ID: notificationID,
					Contact: &domain.Contact{
						Email: "test@example.com",
					},
					Channels: []domain.TransactionalChannel{domain.TransactionalChannelEmail},
					EmailOptions: domain.EmailOptions{
						CC: []string{"invalid-email"},
					},
				},
			},
			setupMock:      func() {},
			expectedStatus: http.StatusBadRequest,
			checkResponse:  nil,
		},
		{
			name:   "with invalid bcc email",
			method: http.MethodPost,
			requestBody: domain.SendTransactionalRequest{
				WorkspaceID: workspaceID,
				Notification: domain.TransactionalNotificationSendParams{
					ID: notificationID,
					Contact: &domain.Contact{
						Email: "test@example.com",
					},
					Channels: []domain.TransactionalChannel{domain.TransactionalChannelEmail},
					EmailOptions: domain.EmailOptions{
						BCC: []string{"invalid-email"},
					},
				},
			},
			setupMock:      func() {},
			expectedStatus: http.StatusBadRequest,
			checkResponse:  nil,
		},
		{
			// The catch-all for every send failure the email service reports, with the real
			// cause logged and dropped. It stays a 500 on purpose: a provider that was
			// briefly down is a server-side failure the caller should be free to retry, and
			// a 400 would name nothing it could act on anyway.
			name:        "a send no channel accepted stays a server fault",
			method:      http.MethodPost,
			requestBody: validReqBody,
			setupMock: func() {
				mockService.EXPECT().
					SendNotificationWithResult(gomock.Any(), gomock.Eq(workspaceID), gomock.Any()).
					Return(domain.TransactionalSendResult{}, errors.New("failed to send notification through any channel"))

				mockLogger.EXPECT().
					WithField(gomock.Eq("error"), gomock.Any()).
					Return(mockLogger)
				mockLogger.EXPECT().
					Error(gomock.Eq("Failed to send transactional notification"))
			},
			expectedStatus: http.StatusInternalServerError,
			checkResponse:  nil,
		},
		{
			// A template that does not render with the data of the send names what the caller
			// has to change, and is the same at every retry.
			name:        "a template that does not render is reported as unprocessable, with its error",
			method:      http.MethodPost,
			requestBody: validReqBody,
			setupMock: func() {
				mockService.EXPECT().
					SendNotificationWithResult(gomock.Any(), gomock.Eq(workspaceID), gomock.Any()).
					Return(domain.TransactionalSendResult{}, fmt.Errorf("failed to send notification through any channel: %w",
						&domain.TemplateRenderError{Message: "template compilation failed: Liquid error: divided by 0"}))
			},
			expectedStatus: http.StatusUnprocessableEntity,
			checkResponse: func(t *testing.T, response map[string]interface{}) {
				assert.Equal(t, "template compilation failed: Liquid error: divided by 0", response["error"])
			},
		},
		{
			name:        "no email provider configured is reported as a bad request",
			method:      http.MethodPost,
			requestBody: validReqBody,
			setupMock: func() {
				mockService.EXPECT().
					SendNotificationWithResult(gomock.Any(), gomock.Eq(workspaceID), gomock.Any()).
					Return(domain.TransactionalSendResult{}, errors.New("no email provider configured for transactional notifications"))

				mockLogger.EXPECT().
					WithField(gomock.Eq("error"), gomock.Any()).
					Return(mockLogger)
				mockLogger.EXPECT().
					Error(gomock.Eq("Failed to send transactional notification"))
			},
			expectedStatus: http.StatusBadRequest,
			checkResponse:  nil,
		},
		{
			name:        "service error",
			method:      http.MethodPost,
			requestBody: validReqBody,
			setupMock: func() {
				mockService.EXPECT().
					SendNotificationWithResult(gomock.Any(), gomock.Eq(workspaceID), gomock.Any()).
					Return(domain.TransactionalSendResult{}, errors.New("service error"))

				mockLogger.EXPECT().
					WithField(gomock.Eq("error"), gomock.Any()).
					Return(mockLogger)
				mockLogger.EXPECT().
					Error(gomock.Eq("Failed to send transactional notification"))
			},
			expectedStatus: http.StatusInternalServerError,
			checkResponse:  nil,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			// Setup mock expectations
			tc.setupMock()

			// Create request body
			var reqBody []byte
			var err error

			switch body := tc.requestBody.(type) {
			case string:
				reqBody = []byte(body)
			default:
				reqBody, err = json.Marshal(body)
				require.NoError(t, err)
			}

			// Create request
			req := httptest.NewRequest(tc.method, "/api/transactional.send", bytes.NewBuffer(reqBody))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()

			// Call handler method
			handler.handleSend(w, req)

			// Check status code
			assert.Equal(t, tc.expectedStatus, w.Code)

			// Check response content
			if tc.checkResponse != nil {
				var response map[string]interface{}
				err := json.NewDecoder(w.Body).Decode(&response)
				require.NoError(t, err)
				tc.checkResponse(t, response)
			}
		})
	}
}

// The answer says so only when an earlier email of the same external_id may have arrived.
//
// Requirements: SEND-045.
func TestTransactionalSendTellsAPossibleDuplicate(t *testing.T) {
	for _, possible := range []bool{false, true} {
		service := mocks.NewMockTransactionalNotificationService(gomock.NewController(t))
		service.EXPECT().SendNotificationWithResult(gomock.Any(), "workspace1", gomock.Any()).
			Return(domain.TransactionalSendResult{MessageID: "msg-2", PossibleDuplicate: possible}, nil)
		handler := NewTransactionalNotificationHandler(service, nil, nil, false)
		w := httptest.NewRecorder()
		handler.handleSend(w, httptest.NewRequest(http.MethodPost, "/api/transactional.send",
			strings.NewReader(`{"workspace_id":"workspace1","notification":{"id":"order","external_id":"order-1","contact":{"email":"ada@example.test"},"channels":["email"]}}`)))
		want := `{"message_id":"msg-2","success":true}`
		if possible {
			want = `{"message_id":"msg-2","success":true,"possible_duplicate":true}`
		}
		assert.Equal(t, http.StatusOK, w.Code)
		assert.JSONEq(t, want, w.Body.String())
	}
}

// Requirements: SEND-044, SEND-046.
func TestTransactionalSendAnswer(t *testing.T) {
	for name, tt := range map[string]struct {
		result     domain.TransactionalSendResult
		err        error
		status     int
		want       string
		retryAfter string
	}{
		"in the queue": {result: domain.TransactionalSendResult{MessageID: "m", Status: domain.MessageStatusPending}, status: http.StatusOK,
			want: `{"message_id":"m","success":true,"status":"pending"}`},
		"known": {result: domain.TransactionalSendResult{MessageID: "m", Deduplicated: true, Status: domain.MessageStatusSent}, status: http.StatusOK,
			want: `{"message_id":"m","success":true,"status":"sent","already":true}`},
		"known from the previous version": {result: domain.TransactionalSendResult{MessageID: "m", Deduplicated: true}, status: http.StatusOK,
			want: `{"message_id":"m","success":true,"already":true,"previous_version":true}`},
		"too many emails wait": {err: fmt.Errorf("the queue of db-7 is full: %w", domain.ErrSendingBusy), status: http.StatusServiceUnavailable,
			want: `{"error":"the email cannot be taken now: try again later"}`, retryAfter: "10"},
		"being upgraded": {err: fmt.Errorf("db-7: %w", domain.ErrSendingDraining), status: http.StatusServiceUnavailable,
			want: `{"error":"the workspace is being upgraded: the email cannot be taken now: try again later"}`, retryAfter: "10"},
	} {
		t.Run(name, func(t *testing.T) {
			service := mocks.NewMockTransactionalNotificationService(gomock.NewController(t))
			service.EXPECT().SendNotificationWithResult(gomock.Any(), "workspace1", gomock.Any()).Return(tt.result, tt.err)
			w := httptest.NewRecorder()
			NewTransactionalNotificationHandler(service, nil, nil, false).handleSend(w, httptest.NewRequest(http.MethodPost, "/api/transactional.send",
				strings.NewReader(`{"workspace_id":"workspace1","notification":{"id":"order","contact":{"email":"ada@example.test"},"channels":["email"]}}`)))
			assert.Equal(t, tt.status, w.Code)
			assert.JSONEq(t, tt.want, w.Body.String())
			assert.Equal(t, tt.retryAfter, w.Header().Get("Retry-After"))
		})
	}
}

func TestTransactionalNotificationHandler_HandleTestTemplate(t *testing.T) {
	// Create a mock controller for the entire test function
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	// Create the mock logger once for the entire test function
	mockLogger := pkgmocks.NewMockLogger(ctrl)

	tests := []struct {
		name           string
		method         string
		reqBody        interface{}
		setupMock      func(*mocks.MockTransactionalNotificationService, *pkgmocks.MockLogger)
		expectedStatus int
		expectedResp   *domain.TestTemplateResponse
	}{
		{
			name:           "Method not allowed",
			method:         http.MethodGet,
			reqBody:        nil,
			setupMock:      func(m *mocks.MockTransactionalNotificationService, l *pkgmocks.MockLogger) {},
			expectedStatus: http.StatusMethodNotAllowed,
			expectedResp:   nil,
		},
		{
			name:    "Invalid request body",
			method:  http.MethodPost,
			reqBody: "invalid json",
			setupMock: func(m *mocks.MockTransactionalNotificationService, l *pkgmocks.MockLogger) {
				l.EXPECT().
					WithField("error", "invalid character 'i' looking for beginning of value").
					Return(l)
				l.EXPECT().
					Error("Failed to decode request body")
			},
			expectedStatus: http.StatusBadRequest,
			expectedResp:   nil,
		},
		{
			name:   "Missing recipient email",
			method: http.MethodPost,
			reqBody: domain.TestTemplateRequest{
				WorkspaceID:   "workspace123",
				TemplateID:    "template123",
				IntegrationID: "marketing",
				// Missing RecipientEmail field
			},
			setupMock:      func(m *mocks.MockTransactionalNotificationService, l *pkgmocks.MockLogger) {},
			expectedStatus: http.StatusBadRequest,
			expectedResp:   nil,
		},
		{
			name:   "Missing workspace ID",
			method: http.MethodPost,
			reqBody: domain.TestTemplateRequest{
				TemplateID:     "template123",
				IntegrationID:  "marketing",
				RecipientEmail: "test@example.com",
				// Missing WorkspaceID field
			},
			setupMock:      func(m *mocks.MockTransactionalNotificationService, l *pkgmocks.MockLogger) {},
			expectedStatus: http.StatusBadRequest,
			expectedResp:   nil,
		},
		{
			name:   "Invalid provider type",
			method: http.MethodPost,
			reqBody: domain.TestTemplateRequest{
				WorkspaceID:    "workspace123",
				TemplateID:     "template123",
				IntegrationID:  "invalid",
				SenderID:       "sender123",
				RecipientEmail: "test@example.com",
			},
			setupMock: func(m *mocks.MockTransactionalNotificationService, l *pkgmocks.MockLogger) {
				m.EXPECT().
					TestTemplate(
						gomock.Any(),
						"workspace123",
						"template123",
						"invalid",
						"sender123",
						"test@example.com",
						"",
						"",
						false,
						domain.EmailOptions{},
					).
					Return(fmt.Errorf("integration not found: invalid"))

				l.EXPECT().
					WithFields(map[string]interface{}{
						"error":        "integration not found: invalid",
						"workspace_id": "workspace123",
						"template_id":  "template123",
					}).
					Return(l)
				l.EXPECT().
					Error("Failed to test template")
			},
			expectedStatus: http.StatusOK,
			expectedResp: &domain.TestTemplateResponse{
				Success: false,
				Error:   "integration not found: invalid",
			},
		},
		{
			name:   "Service error",
			method: http.MethodPost,
			reqBody: domain.TestTemplateRequest{
				WorkspaceID:    "workspace123",
				TemplateID:     "template123",
				IntegrationID:  "marketing",
				SenderID:       "sender123",
				RecipientEmail: "test@example.com",
			},
			setupMock: func(m *mocks.MockTransactionalNotificationService, l *pkgmocks.MockLogger) {
				m.EXPECT().
					TestTemplate(
						gomock.Any(),
						"workspace123",
						"template123",
						"marketing",
						"sender123",
						"test@example.com",
						"",
						"",
						false,
						domain.EmailOptions{},
					).
					Return(errors.New("service error"))

				l.EXPECT().
					WithFields(map[string]interface{}{
						"error":        "service error",
						"workspace_id": "workspace123",
						"template_id":  "template123",
					}).
					Return(l)
				l.EXPECT().
					Error("Failed to test template")
			},
			expectedStatus: http.StatusOK,
			expectedResp: &domain.TestTemplateResponse{
				Success: false,
				Error:   "service error",
			},
		},
		{
			name:   "Template not found",
			method: http.MethodPost,
			reqBody: domain.TestTemplateRequest{
				WorkspaceID:    "workspace123",
				TemplateID:     "template123",
				IntegrationID:  "marketing",
				SenderID:       "sender123",
				RecipientEmail: "test@example.com",
			},
			setupMock: func(m *mocks.MockTransactionalNotificationService, l *pkgmocks.MockLogger) {
				m.EXPECT().
					TestTemplate(
						gomock.Any(),
						"workspace123",
						"template123",
						"marketing",
						"sender123",
						"test@example.com",
						"",
						"",
						false,
						domain.EmailOptions{},
					).
					Return(&domain.ErrTemplateNotFound{Message: "not found"})
			},
			expectedStatus: http.StatusNotFound,
			expectedResp:   nil,
		},
		{
			name:   "Success with CC and BCC",
			method: http.MethodPost,
			reqBody: domain.TestTemplateRequest{
				WorkspaceID:    "workspace123",
				TemplateID:     "template123",
				IntegrationID:  "marketing",
				SenderID:       "sender123",
				RecipientEmail: "test@example.com",
				EmailOptions: domain.EmailOptions{
					CC:  []string{"cc1@example.com", "cc2@example.com"},
					BCC: []string{"bcc@example.com"},
				},
			},
			setupMock: func(m *mocks.MockTransactionalNotificationService, l *pkgmocks.MockLogger) {
				m.EXPECT().
					TestTemplate(
						gomock.Any(),
						"workspace123",
						"template123",
						"marketing",
						"sender123",
						"test@example.com",
						"",
						"",
						false,
						domain.EmailOptions{
							CC:  []string{"cc1@example.com", "cc2@example.com"},
							BCC: []string{"bcc@example.com"},
						},
					).
					Return(nil)
			},
			expectedStatus: http.StatusOK,
			expectedResp: &domain.TestTemplateResponse{
				Success: true,
			},
		},
		{
			name:   "Success",
			method: http.MethodPost,
			reqBody: domain.TestTemplateRequest{
				WorkspaceID:    "workspace123",
				TemplateID:     "template123",
				IntegrationID:  "marketing",
				SenderID:       "sender123",
				RecipientEmail: "test@example.com",
			},
			setupMock: func(m *mocks.MockTransactionalNotificationService, l *pkgmocks.MockLogger) {
				m.EXPECT().
					TestTemplate(
						gomock.Any(),
						"workspace123",
						"template123",
						"marketing",
						"sender123",
						"test@example.com",
						"",
						"",
						false,
						domain.EmailOptions{},
					).
					Return(nil)
			},
			expectedStatus: http.StatusOK,
			expectedResp: &domain.TestTemplateResponse{
				Success: true,
			},
		},
		{
			name:   "Success with ReplyTo",
			method: http.MethodPost,
			reqBody: domain.TestTemplateRequest{
				WorkspaceID:    "workspace123",
				TemplateID:     "template123",
				IntegrationID:  "marketing",
				SenderID:       "sender123",
				RecipientEmail: "test@example.com",
				EmailOptions: domain.EmailOptions{
					ReplyTo: "custom-reply@example.com",
				},
			},
			setupMock: func(m *mocks.MockTransactionalNotificationService, l *pkgmocks.MockLogger) {
				m.EXPECT().
					TestTemplate(
						gomock.Any(),
						"workspace123",
						"template123",
						"marketing",
						"sender123",
						"test@example.com",
						"",
						"",
						false,
						domain.EmailOptions{
							ReplyTo: "custom-reply@example.com",
						},
					).
					Return(nil)
			},
			expectedStatus: http.StatusOK,
			expectedResp: &domain.TestTemplateResponse{
				Success: true,
			},
		},
		{
			name:   "Invalid ReplyTo format",
			method: http.MethodPost,
			reqBody: domain.TestTemplateRequest{
				WorkspaceID:    "workspace123",
				TemplateID:     "template123",
				IntegrationID:  "marketing",
				RecipientEmail: "test@example.com",
				EmailOptions: domain.EmailOptions{
					ReplyTo: "invalid-email", // Invalid email format
				},
			},
			setupMock:      func(m *mocks.MockTransactionalNotificationService, l *pkgmocks.MockLogger) {},
			expectedStatus: http.StatusBadRequest,
			expectedResp:   nil,
		},
		{
			name:   "Success with all parameters",
			method: http.MethodPost,
			reqBody: domain.TestTemplateRequest{
				WorkspaceID:    "workspace123",
				TemplateID:     "template123",
				IntegrationID:  "marketing",
				SenderID:       "sender123",
				RecipientEmail: "test@example.com",
				EmailOptions: domain.EmailOptions{
					CC:      []string{"cc@example.com"},
					BCC:     []string{"bcc@example.com"},
					ReplyTo: "reply@example.com",
				},
			},
			setupMock: func(m *mocks.MockTransactionalNotificationService, l *pkgmocks.MockLogger) {
				m.EXPECT().
					TestTemplate(
						gomock.Any(),
						"workspace123",
						"template123",
						"marketing",
						"sender123",
						"test@example.com",
						"",
						"",
						false,
						domain.EmailOptions{
							CC:      []string{"cc@example.com"},
							BCC:     []string{"bcc@example.com"},
							ReplyTo: "reply@example.com",
						},
					).
					Return(nil)
			},
			expectedStatus: http.StatusOK,
			expectedResp: &domain.TestTemplateResponse{
				Success: true,
			},
		},
		{
			name:   "Success with language",
			method: http.MethodPost,
			reqBody: domain.TestTemplateRequest{
				WorkspaceID:    "workspace123",
				TemplateID:     "template123",
				IntegrationID:  "marketing",
				SenderID:       "sender123",
				RecipientEmail: "test@example.com",
				Language:       "fr",
			},
			setupMock: func(m *mocks.MockTransactionalNotificationService, l *pkgmocks.MockLogger) {
				m.EXPECT().
					TestTemplate(
						gomock.Any(),
						"workspace123",
						"template123",
						"marketing",
						"sender123",
						"test@example.com",
						"fr",
						"",
						false,
						domain.EmailOptions{},
					).
					Return(nil)
			},
			expectedStatus: http.StatusOK,
			expectedResp: &domain.TestTemplateResponse{
				Success: true,
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			mockService := mocks.NewMockTransactionalNotificationService(ctrl)
			tc.setupMock(mockService, mockLogger)

			// Create a JWT secret key
			jwtSecret := []byte("test-jwt-secret-key-for-testing-32bytes")
			// Create the handler
			handler := &TransactionalNotificationHandler{
				service:      mockService,
				logger:       mockLogger,
				getJWTSecret: func() ([]byte, error) { return jwtSecret, nil },
			}

			// Create request
			var reqBody []byte
			var err error

			if tc.reqBody != nil {
				if strBody, ok := tc.reqBody.(string); ok {
					reqBody = []byte(strBody)
				} else {
					reqBody, err = json.Marshal(tc.reqBody)
					require.NoError(t, err)
				}
			}

			req := httptest.NewRequest(tc.method, "/api/email.testTemplate", bytes.NewReader(reqBody))
			req.Header.Set("Content-Type", "application/json")

			// Create a response recorder
			w := httptest.NewRecorder()

			// Act - call the handler directly instead of through the mux
			handler.handleTestTemplate(w, req)

			// Assert
			assert.Equal(t, tc.expectedStatus, w.Code)

			if tc.expectedResp != nil {
				var response domain.TestTemplateResponse
				err = json.NewDecoder(w.Body).Decode(&response)
				require.NoError(t, err)
				assert.Equal(t, tc.expectedResp.Success, response.Success)
				if tc.expectedResp.Error != "" {
					assert.Equal(t, tc.expectedResp.Error, response.Error)
				}
			}
		})
	}
}

// TestTransactionalNotificationHandler_PermissionErrorMapping pins every endpoint to a
// 403 for a permission denial. Every route checks transactional permissions except
// send, and create, update and send also reach template or contact permissions through
// another service and wrap the result ("invalid template for channel %s: %w"), so the
// denial can arrive here wrapped — which the substring branches would otherwise
// classify as a 400, or as a 200 carrying it in the body.
func TestTransactionalNotificationHandler_PermissionErrorMapping(t *testing.T) {
	const denialMessage = "Insufficient permissions: read access to templates required"

	newDenial := func() error {
		return domain.NewPermissionError(
			domain.PermissionResourceTemplates,
			domain.PermissionTypeRead,
			denialMessage,
		)
	}

	testCases := []struct {
		name       string
		serviceErr error
		invoke     func(*mocks.MockTransactionalNotificationService, *TransactionalNotificationHandler, error) *httptest.ResponseRecorder
	}{
		{
			name:       "list",
			serviceErr: newDenial(),
			invoke: func(m *mocks.MockTransactionalNotificationService, h *TransactionalNotificationHandler, svcErr error) *httptest.ResponseRecorder {
				m.EXPECT().
					ListNotifications(gomock.Any(), "workspace1", gomock.Any(), gomock.Any(), gomock.Any()).
					Return(nil, 0, svcErr)
				params := url.Values{"workspace_id": []string{"workspace1"}}
				req := httptest.NewRequest(http.MethodGet, "/api/transactional.list?"+params.Encode(), nil)
				w := httptest.NewRecorder()
				h.handleList(w, req)
				return w
			},
		},
		{
			name:       "get",
			serviceErr: newDenial(),
			invoke: func(m *mocks.MockTransactionalNotificationService, h *TransactionalNotificationHandler, svcErr error) *httptest.ResponseRecorder {
				m.EXPECT().
					GetNotification(gomock.Any(), "workspace1", "test-notification").
					Return(nil, svcErr)
				params := url.Values{
					"workspace_id": []string{"workspace1"},
					"id":           []string{"test-notification"},
				}
				req := httptest.NewRequest(http.MethodGet, "/api/transactional.get?"+params.Encode(), nil)
				w := httptest.NewRecorder()
				h.handleGet(w, req)
				return w
			},
		},
		{
			name:       "create with the denial wrapped by the template check",
			serviceErr: fmt.Errorf("invalid template for channel email: %w", newDenial()),
			invoke: func(m *mocks.MockTransactionalNotificationService, h *TransactionalNotificationHandler, svcErr error) *httptest.ResponseRecorder {
				m.EXPECT().
					CreateNotification(gomock.Any(), "workspace1", gomock.Any()).
					Return(nil, svcErr)
				body, err := json.Marshal(domain.CreateTransactionalRequest{
					WorkspaceID: "workspace1",
					Notification: domain.TransactionalNotificationCreateParams{
						ID:   "test-notification",
						Name: "Test Notification",
						Channels: domain.ChannelTemplates{
							domain.TransactionalChannelEmail: {TemplateID: "template-123"},
						},
					},
				})
				require.NoError(t, err)
				req := httptest.NewRequest(http.MethodPost, "/api/transactional.create", bytes.NewReader(body))
				w := httptest.NewRecorder()
				h.handleCreate(w, req)
				return w
			},
		},
		{
			name:       "update with the denial wrapped by the template check",
			serviceErr: fmt.Errorf("invalid template for channel email: %w", newDenial()),
			invoke: func(m *mocks.MockTransactionalNotificationService, h *TransactionalNotificationHandler, svcErr error) *httptest.ResponseRecorder {
				m.EXPECT().
					UpdateNotification(gomock.Any(), "workspace1", "test-notification", gomock.Any()).
					Return(nil, svcErr)
				body, err := json.Marshal(domain.UpdateTransactionalRequest{
					WorkspaceID: "workspace1",
					ID:          "test-notification",
					Updates: domain.TransactionalNotificationUpdateParams{
						Name: "Updated Notification",
					},
				})
				require.NoError(t, err)
				req := httptest.NewRequest(http.MethodPost, "/api/transactional.update", bytes.NewReader(body))
				w := httptest.NewRecorder()
				h.handleUpdate(w, req)
				return w
			},
		},
		{
			name:       "delete",
			serviceErr: newDenial(),
			invoke: func(m *mocks.MockTransactionalNotificationService, h *TransactionalNotificationHandler, svcErr error) *httptest.ResponseRecorder {
				m.EXPECT().
					DeleteNotification(gomock.Any(), "workspace1", "test-notification").
					Return(svcErr)
				body, err := json.Marshal(domain.DeleteTransactionalRequest{
					WorkspaceID: "workspace1",
					ID:          "test-notification",
				})
				require.NoError(t, err)
				req := httptest.NewRequest(http.MethodPost, "/api/transactional.delete", bytes.NewReader(body))
				w := httptest.NewRecorder()
				h.handleDelete(w, req)
				return w
			},
		},
		{
			name:       "send",
			serviceErr: newDenial(),
			invoke: func(m *mocks.MockTransactionalNotificationService, h *TransactionalNotificationHandler, svcErr error) *httptest.ResponseRecorder {
				m.EXPECT().
					SendNotificationWithResult(gomock.Any(), "workspace1", gomock.Any()).
					Return(domain.TransactionalSendResult{}, svcErr)
				body, err := json.Marshal(domain.SendTransactionalRequest{
					WorkspaceID: "workspace1",
					Notification: domain.TransactionalNotificationSendParams{
						ID: "test-notification",
						Contact: &domain.Contact{
							Email: "test@example.com",
						},
						Channels: []domain.TransactionalChannel{domain.TransactionalChannelEmail},
					},
				})
				require.NoError(t, err)
				req := httptest.NewRequest(http.MethodPost, "/api/transactional.send", bytes.NewReader(body))
				w := httptest.NewRecorder()
				h.handleSend(w, req)
				return w
			},
		},
		{
			name:       "testTemplate with the denial wrapped by the template lookup",
			serviceErr: fmt.Errorf("failed to retrieve template: %w", newDenial()),
			invoke: func(m *mocks.MockTransactionalNotificationService, h *TransactionalNotificationHandler, svcErr error) *httptest.ResponseRecorder {
				m.EXPECT().
					TestTemplate(gomock.Any(), "workspace123", "template123", "marketing", "sender123", "test@example.com", gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
					Return(svcErr)
				body, err := json.Marshal(domain.TestTemplateRequest{
					WorkspaceID:    "workspace123",
					TemplateID:     "template123",
					IntegrationID:  "marketing",
					SenderID:       "sender123",
					RecipientEmail: "test@example.com",
				})
				require.NoError(t, err)
				req := httptest.NewRequest(http.MethodPost, "/api/transactional.testTemplate", bytes.NewReader(body))
				w := httptest.NewRecorder()
				h.handleTestTemplate(w, req)
				return w
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			mockService, mockLogger, handler := setupTransactionalHandlerTest(t)
			mockLogger.EXPECT().WithField(gomock.Any(), gomock.Any()).Return(mockLogger).AnyTimes()
			mockLogger.EXPECT().WithFields(gomock.Any()).Return(mockLogger).AnyTimes()
			mockLogger.EXPECT().Error(gomock.Any()).AnyTimes()

			w := tc.invoke(mockService, handler, tc.serviceErr)

			assert.Equal(t, http.StatusForbidden, w.Code)

			var response map[string]string
			require.NoError(t, json.NewDecoder(w.Body).Decode(&response))
			// The denial itself, not the wrapping prose the service added around it.
			assert.Equal(t, denialMessage, response["error"])
		})
	}
}

// The service wraps the template lookup ("failed to retrieve template: %w"), so the
// not-found branch has to unwrap too — a type assertion would let a missing template
// fall through to a 200 carrying the message in the response body.
func TestTransactionalNotificationHandler_HandleTestTemplate_WrappedTemplateNotFound(t *testing.T) {
	mockService, mockLogger, handler := setupTransactionalHandlerTest(t)
	mockLogger.EXPECT().WithField(gomock.Any(), gomock.Any()).Return(mockLogger).AnyTimes()
	mockLogger.EXPECT().WithFields(gomock.Any()).Return(mockLogger).AnyTimes()
	mockLogger.EXPECT().Error(gomock.Any()).AnyTimes()

	mockService.EXPECT().
		TestTemplate(gomock.Any(), "workspace123", "template123", "marketing", "sender123", "test@example.com", gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		Return(fmt.Errorf("failed to retrieve template: %w", &domain.ErrTemplateNotFound{Message: "template not found"}))

	body, err := json.Marshal(domain.TestTemplateRequest{
		WorkspaceID:    "workspace123",
		TemplateID:     "template123",
		IntegrationID:  "marketing",
		SenderID:       "sender123",
		RecipientEmail: "test@example.com",
	})
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodPost, "/api/transactional.testTemplate", bytes.NewReader(body))
	w := httptest.NewRecorder()
	handler.handleTestTemplate(w, req)

	assert.Equal(t, http.StatusNotFound, w.Code)

	var response map[string]string
	require.NoError(t, json.NewDecoder(w.Body).Decode(&response))
	assert.Equal(t, "Template not found", response["error"])
}

func TestTransactionalNotificationHandler_HandleTestTemplate_List(t *testing.T) {
	send := func(t *testing.T, handler *TransactionalNotificationHandler, body domain.TestTemplateRequest) *httptest.ResponseRecorder {
		raw, err := json.Marshal(body)
		require.NoError(t, err)
		req := httptest.NewRequest(http.MethodPost, "/api/transactional.testTemplate", bytes.NewReader(raw))
		w := httptest.NewRecorder()
		handler.handleTestTemplate(w, req)
		return w
	}
	base := domain.TestTemplateRequest{
		WorkspaceID:    "workspace123",
		TemplateID:     "template123",
		IntegrationID:  "marketing",
		SenderID:       "sender123",
		RecipientEmail: "test@example.com",
	}

	t.Run("passes the list and the header choice to the service", func(t *testing.T) {
		mockService, _, handler := setupTransactionalHandlerTest(t)
		mockService.EXPECT().
			TestTemplate(gomock.Any(), "workspace123", "template123", "marketing", "sender123", "test@example.com", "", "newsletter", true, gomock.Any()).
			Return(nil)

		body := base
		body.ListID = "newsletter"
		body.OmitListUnsubscribeHeader = true
		w := send(t, handler, body)

		assert.Equal(t, http.StatusOK, w.Code)
		var response domain.TestTemplateResponse
		require.NoError(t, json.NewDecoder(w.Body).Decode(&response))
		assert.True(t, response.Success)
	})

	t.Run("without a list the service gets no list and the header", func(t *testing.T) {
		mockService, _, handler := setupTransactionalHandlerTest(t)
		mockService.EXPECT().
			TestTemplate(gomock.Any(), "workspace123", "template123", "marketing", "sender123", "test@example.com", "", "", false, gomock.Any()).
			Return(nil)

		w := send(t, handler, base)

		assert.Equal(t, http.StatusOK, w.Code)
	})

	t.Run("a wrapped list not found answers 404", func(t *testing.T) {
		mockService, mockLogger, handler := setupTransactionalHandlerTest(t)
		mockLogger.EXPECT().WithField(gomock.Any(), gomock.Any()).Return(mockLogger).AnyTimes()
		mockLogger.EXPECT().WithFields(gomock.Any()).Return(mockLogger).AnyTimes()
		mockLogger.EXPECT().Error(gomock.Any()).AnyTimes()
		mockService.EXPECT().
			TestTemplate(gomock.Any(), "workspace123", "template123", "marketing", "sender123", "test@example.com", "", "gone", false, gomock.Any()).
			Return(fmt.Errorf("failed to get list: %w", &domain.ErrListNotFound{Message: "list not found"}))

		body := base
		body.ListID = "gone"
		w := send(t, handler, body)

		assert.Equal(t, http.StatusNotFound, w.Code)
		var response map[string]string
		require.NoError(t, json.NewDecoder(w.Body).Decode(&response))
		assert.Equal(t, "List not found", response["error"])
	})
}

// An id or name longer than its column is refused before the service runs, with the
// reason, instead of failing in the insert as a server error.
func TestTransactionalNotificationHandler_LengthLimits(t *testing.T) {
	channels := domain.ChannelTemplates{
		domain.TransactionalChannelEmail: {TemplateID: "template-123"},
	}

	testCases := []struct {
		name    string
		path    string
		body    interface{}
		handle  func(h *TransactionalNotificationHandler, w http.ResponseWriter, r *http.Request)
		wantErr string
	}{
		{
			name: "create with an id over 32 characters",
			path: "/api/transactional.create",
			body: domain.CreateTransactionalRequest{
				WorkspaceID: "workspace1",
				Notification: domain.TransactionalNotificationCreateParams{
					ID: strings.Repeat("a", 33), Name: "Password reset", Channels: channels,
				},
			},
			handle:  (*TransactionalNotificationHandler).handleCreate,
			wantErr: "validation error: notification.id length must be between 1 and 32",
		},
		{
			name: "create with a name over 255 characters",
			path: "/api/transactional.create",
			body: domain.CreateTransactionalRequest{
				WorkspaceID: "workspace1",
				Notification: domain.TransactionalNotificationCreateParams{
					ID: "password_reset", Name: strings.Repeat("a", 256), Channels: channels,
				},
			},
			handle:  (*TransactionalNotificationHandler).handleCreate,
			wantErr: "validation error: notification.name length must be between 1 and 255",
		},
		{
			name: "update with a name over 255 characters",
			path: "/api/transactional.update",
			body: domain.UpdateTransactionalRequest{
				WorkspaceID: "workspace1",
				ID:          "password_reset",
				Updates:     domain.TransactionalNotificationUpdateParams{Name: strings.Repeat("a", 256)},
			},
			handle:  (*TransactionalNotificationHandler).handleUpdate,
			wantErr: "validation error: updates.name length must be between 1 and 255",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			// No expectation is set on the service: reaching it fails the test.
			_, _, handler := setupTransactionalHandlerTest(t)

			reqBody, err := json.Marshal(tc.body)
			require.NoError(t, err)
			req := httptest.NewRequest(http.MethodPost, tc.path, bytes.NewBuffer(reqBody))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()

			tc.handle(handler, w, req)

			assert.Equal(t, http.StatusBadRequest, w.Code)
			var response map[string]string
			require.NoError(t, json.NewDecoder(w.Body).Decode(&response))
			assert.Equal(t, tc.wantErr, response["error"])
		})
	}
}

// A refusal to change or delete a notification managed by an integration answers 400 with its
// reason rather than 500. The logger mock is strict: the 400 must not log an error.
func TestTransactionalNotificationHandler_IntegrationManagedRefusal(t *testing.T) {
	refusal := func(what string) error {
		return fmt.Errorf("service: %w", domain.NewValidationError(what+": notification is managed by integration supabase"))
	}

	t.Run("update", func(t *testing.T) {
		mockService, _, handler := setupTransactionalHandlerTest(t)
		mockService.EXPECT().
			UpdateNotification(gomock.Any(), "workspace1", "magic-link", gomock.Any()).
			Return(nil, refusal("cannot update channels of integration-managed notification"))

		body, err := json.Marshal(map[string]interface{}{
			"workspace_id": "workspace1",
			"id":           "magic-link",
			"updates": map[string]interface{}{
				"channels": map[string]interface{}{"email": map[string]interface{}{"template_id": "tpl-other"}},
			},
		})
		require.NoError(t, err)
		w := httptest.NewRecorder()
		handler.handleUpdate(w, httptest.NewRequest(http.MethodPost, "/api/transactional.update", bytes.NewReader(body)))

		require.Equal(t, http.StatusBadRequest, w.Code)
		var resp map[string]interface{}
		require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
		assert.Equal(t, "validation error: cannot update channels of integration-managed notification: notification is managed by integration supabase", resp["error"])
	})

	t.Run("delete", func(t *testing.T) {
		mockService, _, handler := setupTransactionalHandlerTest(t)
		mockService.EXPECT().
			DeleteNotification(gomock.Any(), "workspace1", "magic-link").
			Return(refusal("cannot delete integration-managed notification"))

		body, err := json.Marshal(map[string]interface{}{"workspace_id": "workspace1", "id": "magic-link"})
		require.NoError(t, err)
		w := httptest.NewRecorder()
		handler.handleDelete(w, httptest.NewRequest(http.MethodPost, "/api/transactional.delete", bytes.NewReader(body)))

		require.Equal(t, http.StatusBadRequest, w.Code)
		var resp map[string]interface{}
		require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
		assert.Equal(t, "validation error: cannot delete integration-managed notification: notification is managed by integration supabase", resp["error"])
	})
}

// A send that designates its contact by an id nobody has answers 404, and by identifiers of
// different contacts 409: neither is a failed send.
func TestTransactionalNotificationHandler_HandleSend_ContactIdentityErrors(t *testing.T) {
	for _, tc := range []struct {
		name       string
		serviceErr error
		status     int
	}{
		{"an id that is nobody's", fmt.Errorf("failed to upsert contact: %w", domain.ErrContactNotFound), http.StatusNotFound},
		{"identifiers of different contacts", fmt.Errorf("failed to upsert contact: %w", &domain.ErrContactIdentityConflict{
			Lookup: domain.ContactUpsertLookup{
				ID: "0f8fad5b-d9cb-469f-a165-70867728950e", ByID: "0f8fad5b-d9cb-469f-a165-70867728950e",
				Email: "other@example.com", ByEmail: "7c9e6679-7425-40de-944b-e07fc1f90ae7",
			},
		}), http.StatusConflict},
		{"an external_id nobody holds and no email", fmt.Errorf("failed to upsert contact: %w", domain.ErrContactEmailRequired), http.StatusBadRequest},
		{"an id that is not a UUID, from a key that may designate by id", fmt.Errorf("failed to upsert contact: %w", domain.ErrContactIDNotUUID), http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			defer ctrl.Finish()

			mockService := mocks.NewMockTransactionalNotificationService(ctrl)
			mockLogger := pkgmocks.NewMockLogger(ctrl)
			mockLogger.EXPECT().WithField(gomock.Any(), gomock.Any()).Return(mockLogger).AnyTimes()
			mockLogger.EXPECT().Error(gomock.Any()).AnyTimes()
			handler := NewTransactionalNotificationHandler(mockService, func() ([]byte, error) { return []byte("test-jwt-secret-key-for-testing-32bytes"), nil }, mockLogger, false)

			mockService.EXPECT().
				SendNotificationWithResult(gomock.Any(), "workspace1", gomock.Any()).
				Return(domain.TransactionalSendResult{}, tc.serviceErr)

			body, err := json.Marshal(domain.SendTransactionalRequest{
				WorkspaceID: "workspace1",
				Notification: domain.TransactionalNotificationSendParams{
					ID:       "test-notification",
					Contact:  &domain.Contact{ID: "0f8fad5b-d9cb-469f-a165-70867728950e", Email: "other@example.com"},
					Channels: []domain.TransactionalChannel{domain.TransactionalChannelEmail},
				},
			})
			require.NoError(t, err)
			w := httptest.NewRecorder()
			handler.handleSend(w, httptest.NewRequest(http.MethodPost, "/api/transactional.send", bytes.NewReader(body)))

			assert.Equal(t, tc.status, w.Code, w.Body.String())
		})
	}
}
