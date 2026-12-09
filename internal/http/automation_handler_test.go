package http

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	pkgmocks "github.com/Notifuse/notifuse/pkg/mocks"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setupAutomationTest(t *testing.T) (*AutomationHandler, *mocks.MockAutomationService, *http.ServeMux, []byte) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()
	automationSvc := mocks.NewMockAutomationService(ctrl)
	jwtSecret := []byte("test-jwt-secret-key-for-testing-32bytes")

	mockLogger := pkgmocks.NewMockLogger(ctrl)
	mockLogger.EXPECT().WithField(gomock.Any(), gomock.Any()).Return(mockLogger).AnyTimes()
	mockLogger.EXPECT().WithFields(gomock.Any()).Return(mockLogger).AnyTimes()
	mockLogger.EXPECT().Error(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Info(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Warn(gomock.Any()).AnyTimes()

	handler := NewAutomationHandler(automationSvc, func() ([]byte, error) { return jwtSecret, nil }, mockLogger)

	mux := http.NewServeMux()
	handler.RegisterRoutes(mux)

	return handler, automationSvc, mux, jwtSecret
}

func createTestAutomation(id, workspaceID string) *domain.Automation {
	now := time.Now().UTC()
	return &domain.Automation{
		ID:          id,
		WorkspaceID: workspaceID,
		Name:        "Test Automation",
		Status:      domain.AutomationStatusDraft,
		ListID:      "list-123",
		Trigger: &domain.TimelineTriggerConfig{
			EventKind: "email.opened",
			Frequency: domain.TriggerFrequencyOnce,
		},
		RootNodeID: "node-root",
		Stats:      &domain.AutomationStats{},
		CreatedAt:  now,
		UpdatedAt:  now,
	}
}

func TestAutomationHandler_Create(t *testing.T) {
	_, automationSvc, mux, secretKey := setupAutomationTest(t)

	t.Run("successful create", func(t *testing.T) {
		automation := createTestAutomation("auto-123", "workspace-123")

		automationSvc.EXPECT().Create(gomock.Any(), "workspace-123", gomock.Any()).Return(nil)

		reqBody := domain.CreateAutomationRequest{
			WorkspaceID: "workspace-123",
			Automation:  automation,
		}
		body, err := json.Marshal(reqBody)
		require.NoError(t, err)

		req := httptest.NewRequest(http.MethodPost, "/api/automations.create", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+createTestToken(t, secretKey, "test-user"))

		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)

		assert.Equal(t, http.StatusCreated, w.Code)
	})

	t.Run("validation error", func(t *testing.T) {
		reqBody := domain.CreateAutomationRequest{
			WorkspaceID: "",
			Automation:  nil,
		}
		body, err := json.Marshal(reqBody)
		require.NoError(t, err)

		req := httptest.NewRequest(http.MethodPost, "/api/automations.create", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+createTestToken(t, secretKey, "test-user"))

		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)

		assert.Equal(t, http.StatusBadRequest, w.Code)
	})

	t.Run("service error", func(t *testing.T) {
		automation := createTestAutomation("auto-123", "workspace-123")

		automationSvc.EXPECT().Create(gomock.Any(), "workspace-123", gomock.Any()).Return(errors.New("service error"))

		reqBody := domain.CreateAutomationRequest{
			WorkspaceID: "workspace-123",
			Automation:  automation,
		}
		body, err := json.Marshal(reqBody)
		require.NoError(t, err)

		req := httptest.NewRequest(http.MethodPost, "/api/automations.create", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+createTestToken(t, secretKey, "test-user"))

		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)

		assert.Equal(t, http.StatusInternalServerError, w.Code)
	})

	t.Run("method not allowed", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/automations.create", nil)
		req.Header.Set("Authorization", "Bearer "+createTestToken(t, secretKey, "test-user"))

		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)

		assert.Equal(t, http.StatusMethodNotAllowed, w.Code)
	})
}

func TestAutomationHandler_Get(t *testing.T) {
	_, automationSvc, mux, secretKey := setupAutomationTest(t)

	t.Run("successful get", func(t *testing.T) {
		expectedAutomation := createTestAutomation("auto-123", "workspace-123")

		automationSvc.EXPECT().Get(gomock.Any(), "workspace-123", "auto-123").Return(expectedAutomation, nil)

		req := httptest.NewRequest(http.MethodGet, "/api/automations.get?workspace_id=workspace-123&automation_id=auto-123", nil)
		req.Header.Set("Authorization", "Bearer "+createTestToken(t, secretKey, "test-user"))

		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)

		assert.Equal(t, http.StatusOK, w.Code)

		var response struct {
			Automation *domain.Automation `json:"automation"`
		}
		err := json.NewDecoder(w.Body).Decode(&response)
		require.NoError(t, err)
		assert.Equal(t, expectedAutomation.ID, response.Automation.ID)
	})

	t.Run("validation error - missing workspace_id", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/automations.get?automation_id=auto-123", nil)
		req.Header.Set("Authorization", "Bearer "+createTestToken(t, secretKey, "test-user"))

		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)

		assert.Equal(t, http.StatusBadRequest, w.Code)
	})

	t.Run("not found answers 404", func(t *testing.T) {
		notFound := &domain.ErrNotFound{Entity: "automation", ID: "nonexistent"}
		automationSvc.EXPECT().Get(gomock.Any(), "workspace-123", "nonexistent").
			Return(nil, fmt.Errorf("failed to get automation: %w", notFound))

		req := httptest.NewRequest(http.MethodGet, "/api/automations.get?workspace_id=workspace-123&automation_id=nonexistent", nil)
		req.Header.Set("Authorization", "Bearer "+createTestToken(t, secretKey, "test-user"))

		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)

		assert.Equal(t, http.StatusNotFound, w.Code)
		assert.Contains(t, w.Body.String(), "Automation not found")
	})

	t.Run("untyped error answers 500", func(t *testing.T) {
		automationSvc.EXPECT().Get(gomock.Any(), "workspace-123", "broken").Return(nil, errors.New("connection refused"))

		req := httptest.NewRequest(http.MethodGet, "/api/automations.get?workspace_id=workspace-123&automation_id=broken", nil)
		req.Header.Set("Authorization", "Bearer "+createTestToken(t, secretKey, "test-user"))

		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)

		assert.Equal(t, http.StatusInternalServerError, w.Code)
	})
}

func TestAutomationHandler_List(t *testing.T) {
	_, automationSvc, mux, secretKey := setupAutomationTest(t)

	t.Run("successful list", func(t *testing.T) {
		expectedAutomations := []*domain.Automation{
			createTestAutomation("auto-1", "workspace-123"),
			createTestAutomation("auto-2", "workspace-123"),
		}

		automationSvc.EXPECT().List(gomock.Any(), "workspace-123", gomock.Any()).Return(expectedAutomations, 2, nil)

		req := httptest.NewRequest(http.MethodGet, "/api/automations.list?workspace_id=workspace-123", nil)
		req.Header.Set("Authorization", "Bearer "+createTestToken(t, secretKey, "test-user"))

		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)

		assert.Equal(t, http.StatusOK, w.Code)

		var response struct {
			Automations []*domain.Automation `json:"automations"`
			Total       int                  `json:"total"`
		}
		err := json.NewDecoder(w.Body).Decode(&response)
		require.NoError(t, err)
		assert.Len(t, response.Automations, 2)
		assert.Equal(t, 2, response.Total)
	})

	t.Run("validation error - missing workspace_id", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/automations.list", nil)
		req.Header.Set("Authorization", "Bearer "+createTestToken(t, secretKey, "test-user"))

		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)

		assert.Equal(t, http.StatusBadRequest, w.Code)
	})
}

func TestAutomationHandler_Update(t *testing.T) {
	_, automationSvc, mux, secretKey := setupAutomationTest(t)

	t.Run("successful update", func(t *testing.T) {
		automation := createTestAutomation("auto-123", "workspace-123")
		automation.Name = "Updated Automation"

		automationSvc.EXPECT().Update(gomock.Any(), "workspace-123", gomock.Any()).Return(nil)

		reqBody := domain.UpdateAutomationRequest{
			WorkspaceID: "workspace-123",
			Automation:  automation,
		}
		body, err := json.Marshal(reqBody)
		require.NoError(t, err)

		req := httptest.NewRequest(http.MethodPost, "/api/automations.update", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+createTestToken(t, secretKey, "test-user"))

		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)

		assert.Equal(t, http.StatusOK, w.Code)
	})

	t.Run("validation error", func(t *testing.T) {
		reqBody := domain.UpdateAutomationRequest{
			WorkspaceID: "",
			Automation:  nil,
		}
		body, err := json.Marshal(reqBody)
		require.NoError(t, err)

		req := httptest.NewRequest(http.MethodPost, "/api/automations.update", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+createTestToken(t, secretKey, "test-user"))

		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)

		assert.Equal(t, http.StatusBadRequest, w.Code)
	})
}

func TestAutomationHandler_Delete(t *testing.T) {
	_, automationSvc, mux, secretKey := setupAutomationTest(t)

	t.Run("successful delete", func(t *testing.T) {
		automationSvc.EXPECT().Delete(gomock.Any(), "workspace-123", "auto-123").Return(nil)

		reqBody := domain.DeleteAutomationRequest{
			WorkspaceID:  "workspace-123",
			AutomationID: "auto-123",
		}
		body, err := json.Marshal(reqBody)
		require.NoError(t, err)

		req := httptest.NewRequest(http.MethodPost, "/api/automations.delete", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+createTestToken(t, secretKey, "test-user"))

		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)

		assert.Equal(t, http.StatusOK, w.Code)
	})

	t.Run("cannot delete live automation", func(t *testing.T) {
		automationSvc.EXPECT().Delete(gomock.Any(), "workspace-123", "auto-123").Return(errors.New("cannot delete live automation"))

		reqBody := domain.DeleteAutomationRequest{
			WorkspaceID:  "workspace-123",
			AutomationID: "auto-123",
		}
		body, err := json.Marshal(reqBody)
		require.NoError(t, err)

		req := httptest.NewRequest(http.MethodPost, "/api/automations.delete", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+createTestToken(t, secretKey, "test-user"))

		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)

		assert.Equal(t, http.StatusInternalServerError, w.Code)
	})
}

func TestAutomationHandler_Activate(t *testing.T) {
	_, automationSvc, mux, secretKey := setupAutomationTest(t)

	t.Run("successful activate", func(t *testing.T) {
		automationSvc.EXPECT().Activate(gomock.Any(), "workspace-123", "auto-123").Return(nil)

		reqBody := domain.ActivateAutomationRequest{
			WorkspaceID:  "workspace-123",
			AutomationID: "auto-123",
		}
		body, err := json.Marshal(reqBody)
		require.NoError(t, err)

		req := httptest.NewRequest(http.MethodPost, "/api/automations.activate", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+createTestToken(t, secretKey, "test-user"))

		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)

		assert.Equal(t, http.StatusOK, w.Code)
	})

	t.Run("already active error", func(t *testing.T) {
		automationSvc.EXPECT().Activate(gomock.Any(), "workspace-123", "auto-123").Return(errors.New("already live"))

		reqBody := domain.ActivateAutomationRequest{
			WorkspaceID:  "workspace-123",
			AutomationID: "auto-123",
		}
		body, err := json.Marshal(reqBody)
		require.NoError(t, err)

		req := httptest.NewRequest(http.MethodPost, "/api/automations.activate", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+createTestToken(t, secretKey, "test-user"))

		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)

		assert.Equal(t, http.StatusInternalServerError, w.Code)
	})
}

// decodeErrorMessage reads the {"error": "..."} body written by WriteJSONError.
func decodeErrorMessage(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var response struct {
		Error string `json:"error"`
	}
	require.NoError(t, json.NewDecoder(w.Body).Decode(&response))
	return response.Error
}

func TestAutomationHandler_Activate_ErrorMapping(t *testing.T) {
	_, automationSvc, mux, secretKey := setupAutomationTest(t)

	const conditionMessage = "invalid trigger conditions: pq: column \"c.countryy\" does not exist"

	testCases := []struct {
		name            string
		serviceErr      error
		expectedStatus  int
		expectedMessage string
	}{
		{
			name:            "trigger condition error is surfaced verbatim as 400",
			serviceErr:      domain.NewTriggerConditionError(conditionMessage),
			expectedStatus:  http.StatusBadRequest,
			expectedMessage: conditionMessage,
		},
		{
			// The service wraps this error on its way up, which is why the handler
			// matches with errors.As rather than a type assertion.
			name:            "wrapped trigger condition error is surfaced verbatim as 400",
			serviceErr:      fmt.Errorf("failed to create automation trigger: %w", domain.NewTriggerConditionError(conditionMessage)),
			expectedStatus:  http.StatusBadRequest,
			expectedMessage: conditionMessage,
		},
		{
			name:            "unrelated error stays a generic 500",
			serviceErr:      errors.New("database connection lost"),
			expectedStatus:  http.StatusInternalServerError,
			expectedMessage: "Failed to activate automation",
		},
		{
			name:            "permission error stays 403",
			serviceErr:      domain.NewPermissionError(domain.PermissionResourceAutomations, domain.PermissionTypeWrite, "user lacks automations:write"),
			expectedStatus:  http.StatusForbidden,
			expectedMessage: "user lacks automations:write",
		},
		{
			// The permission check sits next to an authenticate step that already wraps,
			// so the handler matches with errors.As rather than a type assertion: a
			// wrapped denial must stay a 403 instead of degrading into a generic 500.
			name:            "wrapped permission error stays 403",
			serviceErr:      fmt.Errorf("failed to authorize automation: %w", domain.NewPermissionError(domain.PermissionResourceAutomations, domain.PermissionTypeWrite, "user lacks automations:write")),
			expectedStatus:  http.StatusForbidden,
			expectedMessage: "user lacks automations:write",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			automationSvc.EXPECT().Activate(gomock.Any(), "workspace-123", "auto-123").Return(tc.serviceErr)

			body, err := json.Marshal(domain.ActivateAutomationRequest{
				WorkspaceID:  "workspace-123",
				AutomationID: "auto-123",
			})
			require.NoError(t, err)

			req := httptest.NewRequest(http.MethodPost, "/api/automations.activate", bytes.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+createTestToken(t, secretKey, "test-user"))

			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)

			assert.Equal(t, tc.expectedStatus, w.Code)
			assert.Equal(t, tc.expectedMessage, decodeErrorMessage(t, w))
		})
	}
}

const webhookTargetMessage = "webhook node node-hook: URL must not target a private or internal address (10.0.0.5); set WEBHOOK_DELIVERY_ALLOW_PRIVATE_HOSTS=true to deliver webhooks to your own network"

func TestAutomationHandler_Create_ErrorMapping(t *testing.T) {
	_, automationSvc, mux, secretKey := setupAutomationTest(t)

	testCases := []struct {
		name            string
		serviceErr      error
		expectedStatus  int
		expectedMessage string
	}{
		{
			name:            "validation error is surfaced as 400 with its message",
			serviceErr:      domain.NewValidationError(webhookTargetMessage),
			expectedStatus:  http.StatusBadRequest,
			expectedMessage: webhookTargetMessage,
		},
		{
			// The service wraps it, so the handler has to see through %w.
			name:            "wrapped validation error is surfaced as 400 with its message",
			serviceErr:      fmt.Errorf("invalid automation: %w", domain.NewValidationError(webhookTargetMessage)),
			expectedStatus:  http.StatusBadRequest,
			expectedMessage: webhookTargetMessage,
		},
		{
			name:            "unrelated error stays a generic 500",
			serviceErr:      errors.New("database connection lost"),
			expectedStatus:  http.StatusInternalServerError,
			expectedMessage: "Failed to create automation",
		},
		{
			name:            "permission error stays 403",
			serviceErr:      domain.NewPermissionError(domain.PermissionResourceAutomations, domain.PermissionTypeWrite, "user lacks automations:write"),
			expectedStatus:  http.StatusForbidden,
			expectedMessage: "user lacks automations:write",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			automationSvc.EXPECT().Create(gomock.Any(), "workspace-123", gomock.Any()).Return(tc.serviceErr)

			body, err := json.Marshal(domain.CreateAutomationRequest{
				WorkspaceID: "workspace-123",
				Automation:  createTestAutomation("auto-123", "workspace-123"),
			})
			require.NoError(t, err)

			req := httptest.NewRequest(http.MethodPost, "/api/automations.create", bytes.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+createTestToken(t, secretKey, "test-user"))

			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)

			assert.Equal(t, tc.expectedStatus, w.Code)
			assert.Equal(t, tc.expectedMessage, decodeErrorMessage(t, w))
		})
	}
}

func TestAutomationHandler_Update_ErrorMapping(t *testing.T) {
	_, automationSvc, mux, secretKey := setupAutomationTest(t)

	const conditionMessage = "invalid trigger conditions: cannot use subquery in trigger WHEN condition"

	testCases := []struct {
		name            string
		serviceErr      error
		expectedStatus  int
		expectedMessage string
	}{
		{
			name:            "trigger condition error is surfaced verbatim as 400",
			serviceErr:      domain.NewTriggerConditionError(conditionMessage),
			expectedStatus:  http.StatusBadRequest,
			expectedMessage: conditionMessage,
		},
		{
			// Updating a live automation regenerates its trigger, and the service wraps
			// the failure before returning it.
			name:            "wrapped trigger condition error is surfaced verbatim as 400",
			serviceErr:      fmt.Errorf("failed to create automation trigger: %w", domain.NewTriggerConditionError(conditionMessage)),
			expectedStatus:  http.StatusBadRequest,
			expectedMessage: conditionMessage,
		},
		{
			// A webhook node aimed at an internal target is refused on save; the caller
			// has to be told why, and how a deployment opts out.
			name:            "validation error is surfaced as 400 with its message",
			serviceErr:      domain.NewValidationError(webhookTargetMessage),
			expectedStatus:  http.StatusBadRequest,
			expectedMessage: webhookTargetMessage,
		},
		{
			name:            "wrapped validation error is surfaced as 400 with its message",
			serviceErr:      fmt.Errorf("invalid automation: %w", domain.NewValidationError(webhookTargetMessage)),
			expectedStatus:  http.StatusBadRequest,
			expectedMessage: webhookTargetMessage,
		},
		{
			name:            "unrelated error stays a generic 500",
			serviceErr:      errors.New("database connection lost"),
			expectedStatus:  http.StatusInternalServerError,
			expectedMessage: "Failed to update automation",
		},
		{
			name:            "permission error stays 403",
			serviceErr:      domain.NewPermissionError(domain.PermissionResourceAutomations, domain.PermissionTypeWrite, "user lacks automations:write"),
			expectedStatus:  http.StatusForbidden,
			expectedMessage: "user lacks automations:write",
		},
		{
			// The permission check sits next to an authenticate step that already wraps,
			// so the handler matches with errors.As rather than a type assertion: a
			// wrapped denial must stay a 403 instead of degrading into a generic 500.
			name:            "wrapped permission error stays 403",
			serviceErr:      fmt.Errorf("failed to authorize automation: %w", domain.NewPermissionError(domain.PermissionResourceAutomations, domain.PermissionTypeWrite, "user lacks automations:write")),
			expectedStatus:  http.StatusForbidden,
			expectedMessage: "user lacks automations:write",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			automationSvc.EXPECT().Update(gomock.Any(), "workspace-123", gomock.Any()).Return(tc.serviceErr)

			body, err := json.Marshal(domain.UpdateAutomationRequest{
				WorkspaceID: "workspace-123",
				Automation:  createTestAutomation("auto-123", "workspace-123"),
			})
			require.NoError(t, err)

			req := httptest.NewRequest(http.MethodPost, "/api/automations.update", bytes.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+createTestToken(t, secretKey, "test-user"))

			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)

			assert.Equal(t, tc.expectedStatus, w.Code)
			assert.Equal(t, tc.expectedMessage, decodeErrorMessage(t, w))
		})
	}
}

func TestAutomationHandler_Pause(t *testing.T) {
	_, automationSvc, mux, secretKey := setupAutomationTest(t)

	t.Run("successful pause", func(t *testing.T) {
		automationSvc.EXPECT().Pause(gomock.Any(), "workspace-123", "auto-123").Return(nil)

		reqBody := domain.PauseAutomationRequest{
			WorkspaceID:  "workspace-123",
			AutomationID: "auto-123",
		}
		body, err := json.Marshal(reqBody)
		require.NoError(t, err)

		req := httptest.NewRequest(http.MethodPost, "/api/automations.pause", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+createTestToken(t, secretKey, "test-user"))

		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)

		assert.Equal(t, http.StatusOK, w.Code)
	})

	t.Run("not active error", func(t *testing.T) {
		automationSvc.EXPECT().Pause(gomock.Any(), "workspace-123", "auto-123").Return(errors.New("not live"))

		reqBody := domain.PauseAutomationRequest{
			WorkspaceID:  "workspace-123",
			AutomationID: "auto-123",
		}
		body, err := json.Marshal(reqBody)
		require.NoError(t, err)

		req := httptest.NewRequest(http.MethodPost, "/api/automations.pause", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+createTestToken(t, secretKey, "test-user"))

		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)

		assert.Equal(t, http.StatusInternalServerError, w.Code)
	})
}

func TestAutomationHandler_GetContactNodeExecutions(t *testing.T) {
	_, automationSvc, mux, secretKey := setupAutomationTest(t)

	t.Run("successful get contact node executions", func(t *testing.T) {
		contactAutomation := &domain.ContactAutomation{
			ID:           "ca-123",
			AutomationID: "auto-123",
			ContactEmail: "test@example.com",
			Status:       domain.ContactAutomationStatusActive,
		}
		nodeExecutions := []*domain.NodeExecution{
			{
				ID:                  "entry-1",
				ContactAutomationID: "ca-123",
				NodeID:              "node-1",
				NodeType:            domain.NodeTypeTrigger,
				Action:              domain.NodeActionEntered,
			},
		}

		automationSvc.EXPECT().GetContactNodeExecutions(gomock.Any(), "workspace-123", "auto-123", domain.ContactDesignation{Email: "test@example.com"}).Return(contactAutomation, nodeExecutions, nil)

		req := httptest.NewRequest(http.MethodGet, "/api/automations.nodeExecutions?workspace_id=workspace-123&automation_id=auto-123&email=test@example.com", nil)
		req.Header.Set("Authorization", "Bearer "+createTestToken(t, secretKey, "test-user"))

		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)

		assert.Equal(t, http.StatusOK, w.Code)

		var response struct {
			ContactAutomation *domain.ContactAutomation `json:"contact_automation"`
			NodeExecutions    []*domain.NodeExecution   `json:"node_executions"`
		}
		err := json.NewDecoder(w.Body).Decode(&response)
		require.NoError(t, err)
		assert.NotNil(t, response.ContactAutomation)
		assert.Len(t, response.NodeExecutions, 1)
	})

	// The journey is asked for by contact id as well as by email, and gives the id back.
	t.Run("contact_id designates the contact", func(t *testing.T) {
		const contactID = "0198c0de-0000-7000-8000-00000000000a"
		automationSvc.EXPECT().
			GetContactNodeExecutions(gomock.Any(), "workspace-123", "auto-123", domain.ContactDesignation{ContactID: contactID}).
			Return(&domain.ContactAutomation{ID: "ca-123", AutomationID: "auto-123", ContactID: contactID, ContactEmail: "test@example.com"}, nil, nil)

		req := httptest.NewRequest(http.MethodGet, "/api/automations.nodeExecutions?workspace_id=workspace-123&automation_id=auto-123&contact_id="+contactID, nil)
		req.Header.Set("Authorization", "Bearer "+createTestToken(t, secretKey, "test-user"))

		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)

		require.Equal(t, http.StatusOK, w.Code)
		var response struct {
			ContactAutomation map[string]interface{} `json:"contact_automation"`
		}
		require.NoError(t, json.NewDecoder(w.Body).Decode(&response))
		assert.Equal(t, contactID, response.ContactAutomation["contact_id"])
		assert.Equal(t, "test@example.com", response.ContactAutomation["contact_email"])
	})

	t.Run("a contact_id nobody has answers 404", func(t *testing.T) {
		const contactID = "0198c0de-0000-7000-8000-00000000000a"
		automationSvc.EXPECT().
			GetContactNodeExecutions(gomock.Any(), "workspace-123", "auto-123", domain.ContactDesignation{ContactID: contactID}).
			Return(nil, nil, domain.ErrContactNotFound)

		req := httptest.NewRequest(http.MethodGet, "/api/automations.nodeExecutions?workspace_id=workspace-123&automation_id=auto-123&contact_id="+contactID, nil)
		req.Header.Set("Authorization", "Bearer "+createTestToken(t, secretKey, "test-user"))

		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)

		assert.Equal(t, http.StatusNotFound, w.Code)
	})

	t.Run("a contact_id and an email that designate different contacts answer 409", func(t *testing.T) {
		const contactID = "0198c0de-0000-7000-8000-00000000000a"
		automationSvc.EXPECT().
			GetContactNodeExecutions(gomock.Any(), "workspace-123", "auto-123",
				domain.ContactDesignation{ContactID: contactID, Email: "other@example.com"}).
			Return(nil, nil, &domain.ErrContactIdentityConflict{
				Lookup:        domain.ContactUpsertLookup{ID: contactID, ByID: contactID, Email: "other@example.com"},
				RenameRefused: true,
			})

		req := httptest.NewRequest(http.MethodGet, "/api/automations.nodeExecutions?workspace_id=workspace-123&automation_id=auto-123&email=other@example.com&contact_id="+contactID, nil)
		req.Header.Set("Authorization", "Bearer "+createTestToken(t, secretKey, "test-user"))

		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)

		assert.Equal(t, http.StatusConflict, w.Code)
	})

	t.Run("a contact_id that is not a UUID answers 400", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/automations.nodeExecutions?workspace_id=workspace-123&automation_id=auto-123&contact_id=nope", nil)
		req.Header.Set("Authorization", "Bearer "+createTestToken(t, secretKey, "test-user"))

		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)

		assert.Equal(t, http.StatusBadRequest, w.Code)
	})

	t.Run("validation error", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/automations.nodeExecutions?workspace_id=workspace-123&automation_id=auto-123", nil)
		req.Header.Set("Authorization", "Bearer "+createTestToken(t, secretKey, "test-user"))

		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)

		assert.Equal(t, http.StatusBadRequest, w.Code)
	})

	t.Run("unknown or deleted automation answers 404", func(t *testing.T) {
		automationSvc.EXPECT().GetContactNodeExecutions(gomock.Any(), "workspace-123", "auto-123", domain.ContactDesignation{Email: "notfound@example.com"}).
			Return(nil, nil, fmt.Errorf("failed to get automation: %w", &domain.ErrNotFound{Entity: "automation", ID: "auto-123"}))

		req := httptest.NewRequest(http.MethodGet, "/api/automations.nodeExecutions?workspace_id=workspace-123&automation_id=auto-123&email=notfound@example.com", nil)
		req.Header.Set("Authorization", "Bearer "+createTestToken(t, secretKey, "test-user"))

		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)

		assert.Equal(t, http.StatusNotFound, w.Code)
		assert.Equal(t, "automation not found with ID: auto-123", decodeErrorMessage(t, w))
	})

	t.Run("a contact the automation never enrolled answers 404", func(t *testing.T) {
		automationSvc.EXPECT().GetContactNodeExecutions(gomock.Any(), "workspace-123", "auto-123", domain.ContactDesignation{Email: "notfound@example.com"}).
			Return(nil, nil, fmt.Errorf("failed to get contact automation: %w", &domain.ErrNotFound{Entity: "contact_automation", ID: "notfound@example.com"}))

		req := httptest.NewRequest(http.MethodGet, "/api/automations.nodeExecutions?workspace_id=workspace-123&automation_id=auto-123&email=notfound@example.com", nil)
		req.Header.Set("Authorization", "Bearer "+createTestToken(t, secretKey, "test-user"))

		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)

		assert.Equal(t, http.StatusNotFound, w.Code)
	})

	t.Run("any other failure stays a 500", func(t *testing.T) {
		automationSvc.EXPECT().GetContactNodeExecutions(gomock.Any(), "workspace-123", "auto-123", domain.ContactDesignation{Email: "notfound@example.com"}).
			Return(nil, nil, errors.New("database connection lost"))

		req := httptest.NewRequest(http.MethodGet, "/api/automations.nodeExecutions?workspace_id=workspace-123&automation_id=auto-123&email=notfound@example.com", nil)
		req.Header.Set("Authorization", "Bearer "+createTestToken(t, secretKey, "test-user"))

		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)

		assert.Equal(t, http.StatusInternalServerError, w.Code)
	})
}

// An automation whose status refuses the action answers 409 with the state; one whose
// configuration refuses activation answers 400. Both answered 500.
func TestAutomationHandler_InvalidStateMapping(t *testing.T) {
	_, automationSvc, mux, secretKey := setupAutomationTest(t)
	body := `{"workspace_id":"workspace-123","automation_id":"auto-123"}`

	post := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader([]byte(body)))
		req.Header.Set("Authorization", "Bearer "+createTestToken(t, secretKey, "test-user"))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w
	}

	t.Run("activate of a live automation answers 409", func(t *testing.T) {
		automationSvc.EXPECT().Activate(gomock.Any(), "workspace-123", "auto-123").
			Return(domain.NewInvalidStateError("automation", "auto-123", "activate", "live"))

		w := post("/api/automations.activate")

		assert.Equal(t, http.StatusConflict, w.Code)
		assert.JSONEq(t, `{
			"error": "cannot activate automation auto-123: its status is live",
			"invalid_state": {"entity": "automation", "id": "auto-123", "action": "activate", "status": "live"}
		}`, w.Body.String())
	})

	t.Run("pause of a draft answers 409", func(t *testing.T) {
		automationSvc.EXPECT().Pause(gomock.Any(), "workspace-123", "auto-123").
			Return(domain.NewInvalidStateError("automation", "auto-123", "pause", "draft"))

		w := post("/api/automations.pause")

		assert.Equal(t, http.StatusConflict, w.Code)
		assert.JSONEq(t, `{
			"error": "cannot pause automation auto-123: its status is draft",
			"invalid_state": {"entity": "automation", "id": "auto-123", "action": "pause", "status": "draft"}
		}`, w.Body.String())
	})

	t.Run("activate of email nodes without a list answers 400", func(t *testing.T) {
		automationSvc.EXPECT().Activate(gomock.Any(), "workspace-123", "auto-123").
			Return(domain.NewValidationError("cannot activate automation with email nodes when list_id is not set"))

		w := post("/api/automations.activate")

		assert.Equal(t, http.StatusBadRequest, w.Code)
		assert.Equal(t, "cannot activate automation with email nodes when list_id is not set", decodeErrorMessage(t, w))
	})
}

// A transition that lost a race is the one automation failure the caller can actually do
// something about: reload and retry. A 500 tells them the server is broken, and a 400 tells
// them their request was — neither is true, and neither invites the retry that would work.
func TestAutomationHandler_ConflictMapping(t *testing.T) {
	_, automationSvc, mux, secretKey := setupAutomationTest(t)

	conflict := domain.NewAutomationConflictError("auto-123", domain.AutomationStatusLive)
	wrapped := fmt.Errorf("failed to update automation status: %w", conflict)

	testCases := []struct {
		name     string
		endpoint string
		expect   func()
		body     func(t *testing.T) []byte
	}{
		{
			name:     "update",
			endpoint: "/api/automations.update",
			expect: func() {
				automationSvc.EXPECT().Update(gomock.Any(), "workspace-123", gomock.Any()).Return(wrapped)
			},
			body: func(t *testing.T) []byte {
				body, err := json.Marshal(domain.UpdateAutomationRequest{
					WorkspaceID: "workspace-123",
					Automation:  createTestAutomation("auto-123", "workspace-123"),
				})
				require.NoError(t, err)
				return body
			},
		},
		{
			name:     "activate",
			endpoint: "/api/automations.activate",
			expect: func() {
				automationSvc.EXPECT().Activate(gomock.Any(), "workspace-123", "auto-123").Return(wrapped)
			},
			body: func(t *testing.T) []byte {
				body, err := json.Marshal(domain.ActivateAutomationRequest{
					WorkspaceID:  "workspace-123",
					AutomationID: "auto-123",
				})
				require.NoError(t, err)
				return body
			},
		},
		{
			name:     "pause",
			endpoint: "/api/automations.pause",
			expect: func() {
				automationSvc.EXPECT().Pause(gomock.Any(), "workspace-123", "auto-123").Return(wrapped)
			},
			body: func(t *testing.T) []byte {
				body, err := json.Marshal(domain.PauseAutomationRequest{
					WorkspaceID:  "workspace-123",
					AutomationID: "auto-123",
				})
				require.NoError(t, err)
				return body
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			tc.expect()

			req := httptest.NewRequest(http.MethodPost, tc.endpoint, bytes.NewReader(tc.body(t)))
			req.Header.Set("Authorization", "Bearer "+createTestToken(t, secretKey, "test-user"))

			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)

			assert.Equal(t, http.StatusConflict, w.Code)
			assert.Equal(t, conflict.Error(), decodeErrorMessage(t, w))
		})
	}
}

// An activation, or a change to a live automation, refused because a list it requires is
// deleted: a 400 carrying the message the console shows and the lists by id and name. Not the
// 409 of a lost race, which a retry could fix, and not a 500.
func TestAutomationHandler_DeletedListMapping(t *testing.T) {
	ctrl := gomock.NewController(t)
	automationSvc := mocks.NewMockAutomationService(ctrl)
	secretKey := []byte("test-jwt-secret-key-for-testing-32bytes")
	// A refusal the caller acts on, not a failure of the server: nothing is logged as an error.
	log := pkgmocks.NewMockLogger(ctrl)
	log.EXPECT().WithField(gomock.Any(), gomock.Any()).Return(log).AnyTimes()
	log.EXPECT().WithFields(gomock.Any()).Return(log).AnyTimes()
	log.EXPECT().Debug(gomock.Any()).AnyTimes()
	log.EXPECT().Info(gomock.Any()).AnyTimes()
	log.EXPECT().Warn(gomock.Any()).AnyTimes()
	log.EXPECT().Error(gomock.Any()).Times(0)
	mux := http.NewServeMux()
	NewAutomationHandler(automationSvc, func() ([]byte, error) { return secretKey, nil }, log).RegisterRoutes(mux)

	refusal := domain.NewAutomationDeletedListError("auto-123", []domain.ListRef{
		{ID: "news", Name: "Newsletter"},
		{ID: "gone", Missing: true},
	})
	wrapped := fmt.Errorf("failed to update automation status: %w", refusal)

	testCases := []struct {
		name     string
		endpoint string
		expect   func()
		body     func(t *testing.T) []byte
	}{
		{
			name:     "update",
			endpoint: "/api/automations.update",
			expect: func() {
				automationSvc.EXPECT().Update(gomock.Any(), "workspace-123", gomock.Any()).Return(wrapped)
			},
			body: func(t *testing.T) []byte {
				body, err := json.Marshal(domain.UpdateAutomationRequest{
					WorkspaceID: "workspace-123",
					Automation:  createTestAutomation("auto-123", "workspace-123"),
				})
				require.NoError(t, err)
				return body
			},
		},
		{
			name:     "activate",
			endpoint: "/api/automations.activate",
			expect: func() {
				automationSvc.EXPECT().Activate(gomock.Any(), "workspace-123", "auto-123").Return(wrapped)
			},
			body: func(t *testing.T) []byte {
				body, err := json.Marshal(domain.ActivateAutomationRequest{
					WorkspaceID:  "workspace-123",
					AutomationID: "auto-123",
				})
				require.NoError(t, err)
				return body
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			tc.expect()

			req := httptest.NewRequest(http.MethodPost, tc.endpoint, bytes.NewReader(tc.body(t)))
			req.Header.Set("Authorization", "Bearer "+createTestToken(t, secretKey, "test-user"))

			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)

			assert.Equal(t, http.StatusBadRequest, w.Code)

			var response struct {
				Error string           `json:"error"`
				Lists []domain.ListRef `json:"lists"`
			}
			require.NoError(t, json.NewDecoder(w.Body).Decode(&response))
			assert.Equal(t, refusal.Error(), response.Error)
			assert.Contains(t, response.Error, `the deleted list "Newsletter", and the list "gone", which does not exist`)
			// The list with no row is marked as such.
			assert.Equal(t, refusal.Lists, response.Lists)
		})
	}
}

// An update that failed once it was stored: undone by pausing the automation, or not undone at
// all. The answer is the failure's own, its status and its message, and it says what became of
// the automation, in the message and in fields a client reads without parsing it: told only of
// the failure, the caller would save again and take the success for an automation still live,
// and running what it stores.
func TestAutomationHandler_UpdateFailedOnceStored(t *testing.T) {
	_, automationSvc, mux, secretKey := setupAutomationTest(t)

	lists := []domain.ListRef{{ID: "news", Name: "Newsletter"}, {ID: "gone", Missing: true}}
	condition := domain.NewTriggerConditionError("invalid trigger conditions: operator does not exist")
	conditionFailure := fmt.Errorf("failed to update automation trigger: %w", condition)
	serverFailure := fmt.Errorf("failed to update automation trigger: %w", errors.New("lock timeout"))
	undoNotice := "the automation is still live, storing this version but running the previous version's trigger: pause it and activate it again"
	conditionUndoNotice := "the automation is still live, storing this version but running the previous version's trigger: correct its trigger conditions and save it again"

	testCases := []struct {
		name   string
		err    error
		status int
		body   string
	}{
		{
			name:   "a trigger configuration that cannot be installed, paused on lists its previous version cannot use",
			err:    domain.NewAutomationPausedError("auto-123", lists, conditionFailure),
			status: http.StatusBadRequest,
			body: `{
				"error": ` + strconv.Quote(condition.Error()+`; the automation was paused, because its previous version uses the deleted list "Newsletter", and the list "gone", which does not exist`) + `,
				"paused": true,
				"lists": [{"id": "news", "name": "Newsletter"}, {"id": "gone", "name": "", "missing": true}]
			}`,
		},
		{
			name:   "a failure of the server, paused as the previous version could not be put back",
			err:    domain.NewAutomationPausedError("auto-123", nil, serverFailure),
			status: http.StatusInternalServerError,
			body: `{
				"error": "Failed to update automation; the automation was paused, because its previous version could not be put back",
				"paused": true
			}`,
		},
		{
			name:   "a trigger configuration that cannot be installed, not undone",
			err:    domain.NewAutomationUndoFailedError("auto-123", conditionFailure),
			status: http.StatusBadRequest,
			body: `{
				"error": ` + strconv.Quote(condition.Error()+"; "+conditionUndoNotice) + `,
				"running_previous_trigger": true
			}`,
		},
		{
			name:   "a failure of the server, not undone",
			err:    domain.NewAutomationUndoFailedError("auto-123", serverFailure),
			status: http.StatusInternalServerError,
			body: `{
				"error": ` + strconv.Quote("Failed to update automation; "+undoNotice) + `,
				"running_previous_trigger": true
			}`,
		},
		// Undone by putting the previous version back: the failure, and nothing else to say.
		{
			name:   "a failure of the server, undone",
			err:    serverFailure,
			status: http.StatusInternalServerError,
			body:   `{"error": "Failed to update automation"}`,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			automationSvc.EXPECT().Update(gomock.Any(), "workspace-123", gomock.Any()).
				Return(fmt.Errorf("failed to update automation: %w", tc.err))

			body, err := json.Marshal(domain.UpdateAutomationRequest{
				WorkspaceID: "workspace-123",
				Automation:  createTestAutomation("auto-123", "workspace-123"),
			})
			require.NoError(t, err)
			req := httptest.NewRequest(http.MethodPost, "/api/automations.update", bytes.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+createTestToken(t, secretKey, "test-user"))

			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)

			assert.Equal(t, tc.status, w.Code)
			assert.JSONEq(t, tc.body, w.Body.String())
		})
	}
}

func TestAutomationHandler_ListWithJourneyCounts(t *testing.T) {
	t.Run("journey counts of the listed automations when asked", func(t *testing.T) {
		_, automationSvc, mux, secretKey := setupAutomationTest(t)
		listed := []*domain.Automation{createTestAutomation("auto-1", "workspace-123"), createTestAutomation("auto-2", "workspace-123")}
		automationSvc.EXPECT().List(gomock.Any(), "workspace-123", gomock.Any()).Return(listed, 2, nil)
		automationSvc.EXPECT().CountJourneys(gomock.Any(), "workspace-123", []string{"auto-1", "auto-2"}).
			Return(map[string]domain.JourneyCounts{"auto-1": {Active: 3, Total: 3}, "auto-2": {}}, nil)

		req := httptest.NewRequest(http.MethodGet, "/api/automations.list?workspace_id=workspace-123&with_journey_counts=true", nil)
		req.Header.Set("Authorization", "Bearer "+createTestToken(t, secretKey, "test-user"))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)

		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var response struct {
			JourneyCounts map[string]domain.JourneyCounts `json:"journey_counts"`
		}
		require.NoError(t, json.NewDecoder(w.Body).Decode(&response))
		assert.Equal(t, map[string]domain.JourneyCounts{"auto-1": {Active: 3, Total: 3}, "auto-2": {}}, response.JourneyCounts)
	})

	t.Run("an empty page has an empty object", func(t *testing.T) {
		_, automationSvc, mux, secretKey := setupAutomationTest(t)
		automationSvc.EXPECT().List(gomock.Any(), "workspace-123", gomock.Any()).Return([]*domain.Automation{}, 0, nil)
		automationSvc.EXPECT().CountJourneys(gomock.Any(), "workspace-123", []string{}).Return(map[string]domain.JourneyCounts{}, nil)

		req := httptest.NewRequest(http.MethodGet, "/api/automations.list?workspace_id=workspace-123&with_journey_counts=true", nil)
		req.Header.Set("Authorization", "Bearer "+createTestToken(t, secretKey, "test-user"))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)

		require.Equal(t, http.StatusOK, w.Code)
		assert.Contains(t, w.Body.String(), `"journey_counts":{}`)
	})

	t.Run("not asked: no count and no journey_counts", func(t *testing.T) {
		_, automationSvc, mux, secretKey := setupAutomationTest(t)
		automationSvc.EXPECT().List(gomock.Any(), "workspace-123", gomock.Any()).
			Return([]*domain.Automation{createTestAutomation("auto-1", "workspace-123")}, 1, nil)

		req := httptest.NewRequest(http.MethodGet, "/api/automations.list?workspace_id=workspace-123", nil)
		req.Header.Set("Authorization", "Bearer "+createTestToken(t, secretKey, "test-user"))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)

		require.Equal(t, http.StatusOK, w.Code)
		assert.NotContains(t, w.Body.String(), "journey_counts")
	})

	t.Run("an invalid with_journey_counts is a 400", func(t *testing.T) {
		_, _, mux, secretKey := setupAutomationTest(t)
		req := httptest.NewRequest(http.MethodGet, "/api/automations.list?workspace_id=workspace-123&with_journey_counts=maybe", nil)
		req.Header.Set("Authorization", "Bearer "+createTestToken(t, secretKey, "test-user"))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)

		assert.Equal(t, http.StatusBadRequest, w.Code)
	})

	t.Run("a count error is a 500, a permission error a 403", func(t *testing.T) {
		_, automationSvc, mux, secretKey := setupAutomationTest(t)
		automationSvc.EXPECT().List(gomock.Any(), "workspace-123", gomock.Any()).
			Return([]*domain.Automation{createTestAutomation("auto-1", "workspace-123")}, 1, nil).Times(2)
		automationSvc.EXPECT().CountJourneys(gomock.Any(), "workspace-123", []string{"auto-1"}).Return(nil, errors.New("db down"))
		automationSvc.EXPECT().CountJourneys(gomock.Any(), "workspace-123", []string{"auto-1"}).
			Return(nil, domain.NewPermissionError(domain.PermissionResourceAutomations, domain.PermissionTypeRead, "no"))

		for _, want := range []int{http.StatusInternalServerError, http.StatusForbidden} {
			req := httptest.NewRequest(http.MethodGet, "/api/automations.list?workspace_id=workspace-123&with_journey_counts=true", nil)
			req.Header.Set("Authorization", "Bearer "+createTestToken(t, secretKey, "test-user"))
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)
			assert.Equal(t, want, w.Code)
		}
	})
}

func TestAutomationHandler_NodeStats(t *testing.T) {
	const path = "/api/automations.nodeStats?workspace_id=workspace-123&automation_id=auto-1"

	get := func(t *testing.T, mux *http.ServeMux, secretKey []byte, method, url string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, url, nil)
		req.Header.Set("Authorization", "Bearer "+createTestToken(t, secretKey, "test-user"))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w
	}

	t.Run("the stats of every node, with the period", func(t *testing.T) {
		_, automationSvc, mux, secretKey := setupAutomationTest(t)
		since := time.Date(2026, 10, 11, 22, 0, 0, 0, time.UTC)
		until := time.Date(2026, 11, 10, 22, 59, 59, 0, time.UTC)
		email := domain.NewNodeStats(domain.NodeTypeEmail)
		email.Visits = 4
		email.Email = &domain.NodeEmailStats{Sent: 3}
		stats := domain.NewNodeStatsResponse("auto-1", &since, &until)
		stats.Nodes["email-1"] = email
		automationSvc.EXPECT().GetNodeStats(gomock.Any(), "workspace-123", "auto-1", &since, &until).Return(stats, nil)

		w := get(t, mux, secretKey, http.MethodGet, path+"&since=2026-10-12T00:00:00%2B02:00&until=2026-11-10T22:59:59Z")
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var response domain.NodeStatsResponse
		require.NoError(t, json.NewDecoder(w.Body).Decode(&response))
		assert.Equal(t, "auto-1", response.AutomationID)
		require.NotNil(t, response.Since)
		assert.True(t, since.Equal(*response.Since))
		require.Contains(t, response.Nodes, "email-1")
		assert.Equal(t, int64(4), response.Nodes["email-1"].Visits)
		assert.Equal(t, int64(3), response.Nodes["email-1"].Email.Sent)
	})

	t.Run("all time without a period", func(t *testing.T) {
		_, automationSvc, mux, secretKey := setupAutomationTest(t)
		automationSvc.EXPECT().GetNodeStats(gomock.Any(), "workspace-123", "auto-1", nil, nil).
			Return(domain.NewNodeStatsResponse("auto-1", nil, nil), nil)

		w := get(t, mux, secretKey, http.MethodGet, path)
		require.Equal(t, http.StatusOK, w.Code)
		assert.NotContains(t, w.Body.String(), `"since"`)
	})

	t.Run("a non-GET is a 405", func(t *testing.T) {
		_, _, mux, secretKey := setupAutomationTest(t)
		assert.Equal(t, http.StatusMethodNotAllowed, get(t, mux, secretKey, http.MethodPost, path).Code)
	})

	t.Run("an invalid query is a 400", func(t *testing.T) {
		_, _, mux, secretKey := setupAutomationTest(t)
		for _, url := range []string{
			"/api/automations.nodeStats?workspace_id=workspace-123",
			path + "&since=2026-10-12T00:00:00Z",
			path + "&since=yesterday&until=2026-11-10T22:59:59Z",
			path + "&since=2026-11-12T00:00:00Z&until=2026-11-10T22:59:59Z",
		} {
			w := get(t, mux, secretKey, http.MethodGet, url)
			assert.Equal(t, http.StatusBadRequest, w.Code, url)
		}
	})

	t.Run("service errors: 401, 403, 404, 500", func(t *testing.T) {
		_, automationSvc, mux, secretKey := setupAutomationTest(t)
		cases := []struct {
			err  error
			want int
		}{
			{fmt.Errorf("failed to authenticate user: %w", domain.ErrAPIKeyRevoked), http.StatusUnauthorized},
			{domain.NewPermissionError(domain.PermissionResourceAutomations, domain.PermissionTypeRead, "no"), http.StatusForbidden},
			{fmt.Errorf("get node stats: %w", domain.NewPermissionError(domain.PermissionResourceAutomations, domain.PermissionTypeRead, "no")), http.StatusForbidden},
			{fmt.Errorf("get automation: %w", &domain.ErrNotFound{Entity: "automation", ID: "auto-1"}), http.StatusNotFound},
			{errors.New("db down"), http.StatusInternalServerError},
		}
		for _, c := range cases {
			automationSvc.EXPECT().GetNodeStats(gomock.Any(), "workspace-123", "auto-1", nil, nil).Return(nil, c.err)
			w := get(t, mux, secretKey, http.MethodGet, path)
			assert.Equal(t, c.want, w.Code, c.err.Error())
			assert.NotContains(t, w.Body.String(), "db down", "the internal error stays in the log")
		}
	})
}

// An unknown or deleted automation is a 404 on update, delete, activate and pause, as on get.
func TestAutomationHandler_NotFoundMapping(t *testing.T) {
	_, automationSvc, mux, secretKey := setupAutomationTest(t)

	wrapped := fmt.Errorf("failed to get automation: %w", &domain.ErrNotFound{Entity: "automation", ID: "auto-123"})
	idBody := func(t *testing.T) []byte {
		body, err := json.Marshal(map[string]string{"workspace_id": "workspace-123", "automation_id": "auto-123"})
		require.NoError(t, err)
		return body
	}

	testCases := []struct {
		name     string
		endpoint string
		expect   func()
		body     func(t *testing.T) []byte
	}{
		{
			name:     "update",
			endpoint: "/api/automations.update",
			expect: func() {
				automationSvc.EXPECT().Update(gomock.Any(), "workspace-123", gomock.Any()).Return(wrapped)
			},
			body: func(t *testing.T) []byte {
				body, err := json.Marshal(domain.UpdateAutomationRequest{
					WorkspaceID: "workspace-123",
					Automation:  createTestAutomation("auto-123", "workspace-123"),
				})
				require.NoError(t, err)
				return body
			},
		},
		{
			name:     "delete",
			endpoint: "/api/automations.delete",
			expect: func() {
				automationSvc.EXPECT().Delete(gomock.Any(), "workspace-123", "auto-123").Return(wrapped)
			},
			body: idBody,
		},
		{
			name:     "activate",
			endpoint: "/api/automations.activate",
			expect: func() {
				automationSvc.EXPECT().Activate(gomock.Any(), "workspace-123", "auto-123").Return(wrapped)
			},
			body: idBody,
		},
		{
			name:     "pause",
			endpoint: "/api/automations.pause",
			expect: func() {
				automationSvc.EXPECT().Pause(gomock.Any(), "workspace-123", "auto-123").Return(wrapped)
			},
			body: idBody,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			tc.expect()

			req := httptest.NewRequest(http.MethodPost, tc.endpoint, bytes.NewReader(tc.body(t)))
			req.Header.Set("Authorization", "Bearer "+createTestToken(t, secretKey, "test-user"))

			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)

			assert.Equal(t, http.StatusNotFound, w.Code)
			assert.Equal(t, "Automation not found", decodeErrorMessage(t, w))
		})
	}
}
