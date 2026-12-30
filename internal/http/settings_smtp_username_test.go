package http

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A username that is also the password is read back masked, and follows the password.
func TestSettingsHandler_SMTPUsernameThatIsThePassword(t *testing.T) {
	handler, _, _, _ := setupSettingsHandler(t)
	stored := func() *service.SystemConfig {
		c, err := handler.settingService.GetSystemConfig(t.Context(), handler.secretKey)
		require.NoError(t, err)
		return c
	}
	read := func() string {
		w := httptest.NewRecorder()
		handler.handleGet(w, reqWithUserContext(httptest.NewRequest(http.MethodGet, "/api/settings.get", nil), "root-user-id"))
		require.Equal(t, http.StatusOK, w.Code)
		return w.Body.String()
	}
	save := func(fields map[string]any) {
		require.Equal(t, http.StatusOK, postSettingsFields(t, handler, fields).Code)
	}

	save(map[string]any{"root_email": testRootEmail, "smtp_host": "smtp.example.com", "smtp_port": 587, "smtp_use_tls": true,
		"smtp_username": "the-token", "smtp_password": "the-token", "smtp_from_email": "a@example.com"})
	assert.NotContains(t, read(), "the-token")
	assert.Contains(t, read(), domain.SMTPUsernameMask)

	save(map[string]any{"smtp_username": domain.SMTPUsernameMask, "smtp_password": passwordMask})
	assert.Equal(t, "the-token", stored().SMTPUsername, "saving what was shown changes nothing")

	save(map[string]any{"smtp_username": domain.SMTPUsernameMask, "smtp_password": "token-2"})
	assert.Equal(t, "token-2", stored().SMTPUsername, "the username follows a new token")

	save(map[string]any{"smtp_host": "other.example.com", "smtp_password": "token-3"})
	assert.Equal(t, "token-3", stored().SMTPUsername, "the old token does not go to another server")

	withSMTPEnv(handler, &service.EnvironmentConfig{SMTPUsername: "env-token", SMTPPassword: "env-token"})
	assert.NotContains(t, read(), "env-token")
	save(map[string]any{"smtp_username": domain.SMTPUsernameMask, "smtp_password": passwordMask})
	assert.Equal(t, "token-3", stored().SMTPUsername)

	save(map[string]any{"smtp_username": "user@example.com"})
	withSMTPEnv(handler, &service.EnvironmentConfig{})
	assert.Contains(t, read(), "user@example.com", "an ordinary username stays readable")
}
