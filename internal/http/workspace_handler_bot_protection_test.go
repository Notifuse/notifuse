package http

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

func postWorkspaceRoute(mux *http.ServeMux, path, token, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func TestWorkspaceHandler_SetBotProtection(t *testing.T) {
	const path = "/api/workspaces.setBotProtection"

	t.Run("closed in demo mode before the service is reached", func(t *testing.T) {
		_, _, demoMux, secretKey, _ := setupDemoTest(t)
		rec := postWorkspaceRoute(demoMux, path, createTestToken(t, secretKey, "owner"), `{"workspace_id":"ws1","integration_id":"t1"}`)
		assert.Equal(t, http.StatusBadRequest, rec.Code)
		assert.Contains(t, rec.Body.String(), demoRestrictedError)
	})

	t.Run("requires authentication", func(t *testing.T) {
		_, _, mux, _, _ := setupTest(t)
		rec := postWorkspaceRoute(mux, path, "", `{"workspace_id":"ws1","integration_id":"t1"}`)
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

	t.Run("malformed and incomplete bodies are 400s", func(t *testing.T) {
		_, _, mux, secretKey, _ := setupTest(t)
		token := createTestToken(t, secretKey, "owner")
		for _, body := range []string{`{`, `{"integration_id":"t1"}`} {
			rec := postWorkspaceRoute(mux, path, token, body)
			assert.Equal(t, http.StatusBadRequest, rec.Code, body)
		}
	})

	t.Run("the owner selects an integration", func(t *testing.T) {
		_, workspaceSvc, mux, secretKey, _ := setupTest(t)
		workspaceSvc.EXPECT().SetBotProtection(gomock.Any(), "ws1", "t1").Return(nil)

		rec := postWorkspaceRoute(mux, path, createTestToken(t, secretKey, "owner"), `{"workspace_id":"ws1","integration_id":" t1 "}`)
		require.Equal(t, http.StatusOK, rec.Code)
		assert.JSONEq(t, `{"bot_protection_integration_id":"t1"}`, rec.Body.String())
	})

	t.Run("an empty id switches the protection off", func(t *testing.T) {
		_, workspaceSvc, mux, secretKey, _ := setupTest(t)
		workspaceSvc.EXPECT().SetBotProtection(gomock.Any(), "ws1", "").Return(nil)

		rec := postWorkspaceRoute(mux, path, createTestToken(t, secretKey, "owner"), `{"workspace_id":"ws1"}`)
		require.Equal(t, http.StatusOK, rec.Code)
		assert.JSONEq(t, `{"bot_protection_integration_id":""}`, rec.Body.String())
	})

	t.Run("an unknown integration or a rejected secret key is a 400 with the message", func(t *testing.T) {
		_, workspaceSvc, mux, secretKey, _ := setupTest(t)
		workspaceSvc.EXPECT().SetBotProtection(gomock.Any(), "ws1", "gone").
			Return(domain.ValidationError{Message: "Cloudflare rejected the secret key"})

		rec := postWorkspaceRoute(mux, path, createTestToken(t, secretKey, "owner"), `{"workspace_id":"ws1","integration_id":"gone"}`)
		assert.Equal(t, http.StatusBadRequest, rec.Code)
		assert.Contains(t, rec.Body.String(), "Cloudflare rejected the secret key")
	})

	t.Run("a member is refused with 403", func(t *testing.T) {
		_, workspaceSvc, mux, secretKey, _ := setupTest(t)
		workspaceSvc.EXPECT().SetBotProtection(gomock.Any(), "ws1", "t1").
			Return(&domain.ErrUnauthorized{Message: "Only workspace owners can change sign-up protection"})

		rec := postWorkspaceRoute(mux, path, createTestToken(t, secretKey, "member"), `{"workspace_id":"ws1","integration_id":"t1"}`)
		assert.Equal(t, http.StatusForbidden, rec.Code)
		assert.Contains(t, rec.Body.String(), "Only workspace owners can change sign-up protection")
	})

	t.Run("a failure is a 500", func(t *testing.T) {
		_, workspaceSvc, mux, secretKey, _ := setupTest(t)
		workspaceSvc.EXPECT().SetBotProtection(gomock.Any(), "ws1", "t1").Return(errors.New("db"))

		rec := postWorkspaceRoute(mux, path, createTestToken(t, secretKey, "owner"), `{"workspace_id":"ws1","integration_id":"t1"}`)
		assert.Equal(t, http.StatusInternalServerError, rec.Code)
	})
}

func TestWorkspaceHandler_TurnstileIntegration(t *testing.T) {
	t.Run("an update without the secret key reaches the service and answers 200", func(t *testing.T) {
		_, workspaceSvc, mux, secretKey, _ := setupTest(t)
		workspaceSvc.EXPECT().UpdateIntegration(gomock.Any(), gomock.Any()).
			DoAndReturn(func(_ interface{}, req domain.UpdateIntegrationRequest) error {
				require.NotNil(t, req.TurnstileSettings)
				assert.Equal(t, "0x4AAA", req.TurnstileSettings.SiteKey)
				assert.Empty(t, req.TurnstileSettings.EncryptedSecretKey)
				return nil
			})

		rec := postWorkspaceRoute(mux, "/api/workspaces.updateIntegration", createTestToken(t, secretKey, "owner"),
			`{"workspace_id":"ws1","integration_id":"t1","name":"Turnstile","turnstile_settings":{"site_key":"0x4AAA"}}`)
		assert.Equal(t, http.StatusOK, rec.Code)
	})

	t.Run("an update whose secret key Cloudflare rejects is a 400 with the message", func(t *testing.T) {
		_, workspaceSvc, mux, secretKey, _ := setupTest(t)
		workspaceSvc.EXPECT().UpdateIntegration(gomock.Any(), gomock.Any()).
			Return(domain.ValidationError{Message: "Cloudflare rejected the secret key"})

		rec := postWorkspaceRoute(mux, "/api/workspaces.updateIntegration", createTestToken(t, secretKey, "owner"),
			`{"workspace_id":"ws1","integration_id":"t1","name":"Turnstile","turnstile_settings":{"site_key":"0x4AAA","secret_key":"wrong"}}`)
		assert.Equal(t, http.StatusBadRequest, rec.Code)
		assert.Contains(t, rec.Body.String(), "Cloudflare rejected the secret key")
	})

	t.Run("deleting the integration that protects sign-ups is a 409 with the reason", func(t *testing.T) {
		_, workspaceSvc, mux, secretKey, _ := setupTest(t)
		workspaceSvc.EXPECT().DeleteIntegration(gomock.Any(), "ws1", "t1").Return(&domain.InvalidStateError{
			Entity: "integration", ID: "t1", Action: "delete", Status: "in use", Reason: "Disable sign-up protection first",
		})

		rec := postWorkspaceRoute(mux, "/api/workspaces.deleteIntegration", createTestToken(t, secretKey, "owner"),
			`{"workspace_id":"ws1","integration_id":"t1"}`)
		assert.Equal(t, http.StatusConflict, rec.Code)
		assert.Contains(t, rec.Body.String(), "Disable sign-up protection first")
	})

	t.Run("an unexpected delete failure is still a 500", func(t *testing.T) {
		_, workspaceSvc, mux, secretKey, _ := setupTest(t)
		workspaceSvc.EXPECT().DeleteIntegration(gomock.Any(), "ws1", "t1").Return(fmt.Errorf("integration not found"))

		rec := postWorkspaceRoute(mux, "/api/workspaces.deleteIntegration", createTestToken(t, secretKey, "owner"),
			`{"workspace_id":"ws1","integration_id":"t1"}`)
		assert.Equal(t, http.StatusInternalServerError, rec.Code)
	})
}
