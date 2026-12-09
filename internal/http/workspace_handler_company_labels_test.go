package http

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

func TestWorkspaceHandler_SetCompanyCustomFieldLabels(t *testing.T) {
	const path = "/api/workspaces.setCompanyCustomFieldLabels"
	const body = `{"workspace_id":"ws1","company_custom_field_labels":{"custom_string_1":"Sector"}}`

	t.Run("requires authentication", func(t *testing.T) {
		_, _, mux, _, _ := setupTest(t)
		rec := postWorkspaceRoute(mux, path, "", body)
		assert.Equal(t, http.StatusUnauthorized, rec.Code)
	})

	t.Run("only POST", func(t *testing.T) {
		_, _, mux, secretKey, _ := setupTest(t)
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+createTestToken(t, secretKey, "owner"))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		assert.Equal(t, http.StatusMethodNotAllowed, rec.Code)
	})

	t.Run("malformed, incomplete and invalid bodies are 400s before the service", func(t *testing.T) {
		_, _, mux, secretKey, _ := setupTest(t)
		token := createTestToken(t, secretKey, "owner")
		for _, b := range []string{
			`{`,
			`{"company_custom_field_labels":{"custom_string_1":"Sector"}}`,
			`{"workspace_id":"ws1","company_custom_field_labels":{"not_a_field":"Sector"}}`,
		} {
			rec := postWorkspaceRoute(mux, path, token, b)
			assert.Equal(t, http.StatusBadRequest, rec.Code, b)
		}
	})

	t.Run("sets the labels", func(t *testing.T) {
		_, workspaceSvc, mux, secretKey, _ := setupTest(t)
		workspaceSvc.EXPECT().SetCompanyCustomFieldLabels(gomock.Any(), "ws1", map[string]string{"custom_string_1": "Sector"}).Return(nil)

		rec := postWorkspaceRoute(mux, path, createTestToken(t, secretKey, "owner"), body)
		require.Equal(t, http.StatusOK, rec.Code)
		assert.JSONEq(t, `{"status":"success"}`, rec.Body.String())
	})

	t.Run("a refused permission is a 403", func(t *testing.T) {
		_, workspaceSvc, mux, secretKey, _ := setupTest(t)
		workspaceSvc.EXPECT().SetCompanyCustomFieldLabels(gomock.Any(), "ws1", gomock.Any()).
			Return(&domain.PermissionError{Resource: domain.PermissionResourceWorkspace, Permission: domain.PermissionTypeWrite, Message: "no write"})

		rec := postWorkspaceRoute(mux, path, createTestToken(t, secretKey, "member"), body)
		assert.Equal(t, http.StatusForbidden, rec.Code)
	})

	t.Run("an unknown workspace is a 404", func(t *testing.T) {
		_, workspaceSvc, mux, secretKey, _ := setupTest(t)
		workspaceSvc.EXPECT().SetCompanyCustomFieldLabels(gomock.Any(), "ws1", gomock.Any()).
			Return(&domain.ErrWorkspaceNotFound{WorkspaceID: "ws1"})

		rec := postWorkspaceRoute(mux, path, createTestToken(t, secretKey, "owner"), body)
		assert.Equal(t, http.StatusNotFound, rec.Code)
	})

	t.Run("a failure is a 500", func(t *testing.T) {
		_, workspaceSvc, mux, secretKey, _ := setupTest(t)
		workspaceSvc.EXPECT().SetCompanyCustomFieldLabels(gomock.Any(), "ws1", gomock.Any()).Return(errors.New("db"))

		rec := postWorkspaceRoute(mux, path, createTestToken(t, secretKey, "owner"), body)
		assert.Equal(t, http.StatusInternalServerError, rec.Code)
	})
}
