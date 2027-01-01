package http

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Notifuse/notifuse/internal/service"
	"github.com/Notifuse/notifuse/pkg/logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func postSettingsFields(t *testing.T, h *SettingsHandler, fields map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(fields)
	require.NoError(t, err)
	return postSettingsUpdate(t, h, string(body))
}

// Another SMTP server or SSO issuer asks for its secret again.
func TestSettingsHandler_StoredSecretsStayWithTheirServer(t *testing.T) {
	handler, repo, _, _ := setupSettingsHandler(t)
	require.Equal(t, http.StatusOK, postSettingsFields(t, handler, map[string]any{
		"root_email": testRootEmail, "smtp_host": "smtp.example.com", "smtp_port": 587, "smtp_use_tls": true,
		"smtp_username": "u", "smtp_password": "stored-password", "smtp_from_email": "a@example.com",
		"oidc_issuer_url": "https://idp.example.com", "oidc_client_id": "c", "oidc_client_secret": "stored-secret",
	}).Code)
	require.NotEmpty(t, repo.settings["encrypted_smtp_password"])
	require.NotEmpty(t, repo.settings["encrypted_oidc_client_secret"])

	for name, fields := range map[string]map[string]any{
		"masked password":     {"smtp_host": "other.example", "smtp_password": passwordMask},
		"password left out":   {"smtp_host": "other.example"},
		"TLS turned off":      {"smtp_use_tls": false},
		"masked SSO secret":   {"oidc_issuer_url": "https://other.example", "oidc_client_secret": passwordMask},
		"SSO secret left out": {"oidc_issuer_url": "https://other.example"},
		"null password":       {"smtp_host": "other.example", "smtp_password": nil},
		"null, TLS off":       {"smtp_use_tls": false, "smtp_password": nil},
		"null SSO secret":     {"oidc_issuer_url": "https://other.example", "oidc_client_secret": nil},
	} {
		t.Run(name, func(t *testing.T) {
			before := maps.Clone(repo.settings)
			w := postSettingsFields(t, handler, fields)
			assert.Equal(t, http.StatusBadRequest, w.Code)
			assert.Contains(t, w.Body.String(), "again")
			assert.Equal(t, before, repo.settings, "nothing is saved")
		})
	}

	w := postSettingsTestSMTP(t, handler, `{"smtp_host":"127.0.0.1","smtp_port":1,"smtp_username":"u","smtp_password":"`+passwordMask+`"}`)
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), "enter the SMTP password again")

	assert.Equal(t, http.StatusOK, postSettingsFields(t, handler, map[string]any{
		"smtp_host": "other.example.com", "smtp_password": "typed"}).Code, "a password typed again is accepted")
	assert.Equal(t, "other.example.com", repo.settings["smtp_host"])
	assert.Equal(t, http.StatusOK, postSettingsFields(t, handler, map[string]any{
		"oidc_issuer_url": "https://other.example.com", "oidc_client_secret": "typed"}).Code, "a secret typed again is accepted")
	assert.Equal(t, "https://other.example.com", repo.settings["oidc_issuer_url"])
}

// settings.get shows the environment's server: saving what it showed is not a change.
func TestSettingsHandler_Update_AcceptsTheServerSetByTheEnvironment(t *testing.T) {
	handler, _, _, _ := setupSettingsHandler(t)
	require.Equal(t, http.StatusOK, postSettingsFields(t, handler, map[string]any{
		"root_email": testRootEmail, "smtp_host": "smtp.example.com", "smtp_port": 587,
		"smtp_username": "u", "smtp_password": "stored-password", "smtp_from_email": "a@example.com"}).Code)
	withSMTPEnv(handler, &service.EnvironmentConfig{SMTPHost: "env.example.com"})

	assert.Equal(t, http.StatusOK, postSettingsFields(t, handler, map[string]any{
		"smtp_host": "env.example.com", "smtp_password": passwordMask}).Code)
	assert.Equal(t, http.StatusBadRequest, postSettingsFields(t, handler, map[string]any{
		"smtp_host": "other.example", "smtp_password": passwordMask}).Code)
}

// SMTP_PASSWORD and OIDC_CLIENT_SECRET win over the form: a secret typed there would not be
// the one sent, so another server is refused either way.
func TestSettingsHandler_Update_SecretsSetByTheEnvironmentStayWithTheirServer(t *testing.T) {
	handler, repo, _, _ := setupSettingsHandler(t)
	require.Equal(t, http.StatusOK, postSettingsFields(t, handler, map[string]any{
		"root_email": testRootEmail, "smtp_host": "smtp.example.com", "smtp_port": 587, "smtp_from_email": "a@example.com",
		"oidc_issuer_url": "https://idp.example.com", "oidc_client_id": "c"}).Code)
	withSMTPEnv(handler, &service.EnvironmentConfig{SMTPUsername: "u", SMTPPassword: "env-password", OIDCClientSecret: "env-secret"})
	before := maps.Clone(repo.settings)

	for _, password := range []string{passwordMask, "typed"} {
		w := postSettingsFields(t, handler, map[string]any{"smtp_host": "other.example", "smtp_username": "u", "smtp_password": password})
		assert.Equal(t, http.StatusBadRequest, w.Code)
		assert.Contains(t, w.Body.String(), "SMTP_PASSWORD")

		w = postSettingsFields(t, handler, map[string]any{"oidc_issuer_url": "https://other.example", "oidc_client_secret": password})
		assert.Equal(t, http.StatusBadRequest, w.Code)
		assert.Contains(t, w.Body.String(), "OIDC_CLIENT_SECRET")
	}
	assert.Equal(t, before, repo.settings, "nothing is saved")
}

// Credentials set in the environment are tested with the server in force.
func TestSettingsHandler_TestSMTP_PasswordSetByTheEnvironment(t *testing.T) {
	const refusal = "the SMTP password is set by SMTP_PASSWORD"
	body := func(host, password string) string {
		return `{"smtp_host":"` + host + `","smtp_port":1,"smtp_username":"u","smtp_password":"` + password + `"}`
	}
	handler, _, _, _ := setupSettingsHandler(t)
	require.Equal(t, http.StatusOK, postSettingsFields(t, handler, map[string]any{
		"root_email": testRootEmail, "smtp_host": "127.0.0.1", "smtp_port": 1, "smtp_use_tls": true, "smtp_from_email": "a@example.com"}).Code)

	withSMTPEnv(handler, &service.EnvironmentConfig{SMTPUsername: "u", SMTPPassword: "env-password"})
	for _, password := range []string{passwordMask, "typed", ""} {
		assert.Contains(t, postSettingsTestSMTP(t, handler, body("localhost", password)).Body.String(), refusal)
		assert.Contains(t, postSettingsTestSMTP(t, handler, body("127.0.0.1", password)).Body.String(), "SMTP connection failed", "the server in force is tried")
	}
	assert.Contains(t, postSettingsTestSMTP(t, handler, `{"smtp_host":"127.0.0.1","smtp_port":1,"smtp_use_tls":false,"smtp_username":"u"}`).Body.String(), refusal)

	// SMTP_HOST wins over the stored host too.
	withSMTPEnv(handler, &service.EnvironmentConfig{SMTPHost: "localhost", SMTPUsername: "u", SMTPPassword: "env-password"})
	assert.Contains(t, postSettingsTestSMTP(t, handler, body("127.0.0.1", passwordMask)).Body.String(), refusal)
	assert.Contains(t, postSettingsTestSMTP(t, handler, body("localhost", passwordMask)).Body.String(), "SMTP connection failed")
}

// SMTP_USERNAME may hold the token that is also the stored password. An ordinary username leaves
// the server free.
func TestSettingsHandler_SMTPUsernameSetByTheEnvironmentAndTheServer(t *testing.T) {
	handler, _, _, _ := setupSettingsHandler(t)
	require.Equal(t, http.StatusOK, postSettingsFields(t, handler, map[string]any{
		"root_email": testRootEmail, "smtp_host": "127.0.0.1", "smtp_port": 1, "smtp_use_tls": true,
		"smtp_username": "the-token", "smtp_password": "the-token", "smtp_from_email": "a@example.com"}).Code)
	const test = `{"smtp_host":"localhost","smtp_port":1,"smtp_username":"u","smtp_password":"typed"}`
	move := map[string]any{"smtp_host": "localhost", "smtp_password": "typed"}

	withSMTPEnv(handler, &service.EnvironmentConfig{SMTPUsername: "the-token"})
	assert.Contains(t, postSettingsTestSMTP(t, handler, test).Body.String(), "set by SMTP_USERNAME")
	w := postSettingsFields(t, handler, move)
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), "set by SMTP_USERNAME")

	withSMTPEnv(handler, &service.EnvironmentConfig{SMTPUsername: "user@example.com"})
	assert.Contains(t, postSettingsTestSMTP(t, handler, test).Body.String(), "SMTP connection failed")
	assert.Equal(t, http.StatusOK, postSettingsFields(t, handler, move).Code)
}

// The setup wizard follows the same rule, before anything is stored.
func TestSetupHandler_TestSMTP_CredentialsSetByTheEnvironment(t *testing.T) {
	const refusal = "the SMTP credentials are set in the environment"
	settings, _, _, _ := setupSettingsHandler(t)
	send := func(env *service.EnvironmentConfig, host string) string {
		withSMTPEnv(settings, env)
		handler := NewSetupHandler(settings.setupService, settings.settingService, logger.NewLogger(), newMockAppShutdowner())
		w := httptest.NewRecorder()
		handler.TestSMTP(w, httptest.NewRequest(http.MethodPost, "/api/setup.testSmtp",
			strings.NewReader(`{"smtp_host":"`+host+`","smtp_port":1,"smtp_username":"u","smtp_password":"typed"}`)))
		assert.Equal(t, http.StatusBadRequest, w.Code)
		return w.Body.String()
	}

	password := &service.EnvironmentConfig{SMTPHost: "127.0.0.1", SMTPPassword: "env-password"}
	assert.Contains(t, send(password, "localhost"), refusal)
	assert.Contains(t, send(password, "127.0.0.1"), "SMTP connection failed")
	assert.Contains(t, send(&service.EnvironmentConfig{SMTPPassword: "env-password"}, "localhost"), refusal)
	assert.Contains(t, send(&service.EnvironmentConfig{SMTPUsername: "the-token"}, "localhost"), refusal)
	assert.Contains(t, send(&service.EnvironmentConfig{}, "127.0.0.1"), "SMTP connection failed")
}

// An empty SMTP host leaves the stored one in place, and turning TLS off still asks for the password.
// An SSO issuer can be cleared: the next one then asks for the secret.
func TestSettingsHandler_Update_AnEmptyServerDoesNotFreeItsSecret(t *testing.T) {
	handler, repo, _, _ := setupSettingsHandler(t)
	require.Equal(t, http.StatusOK, postSettingsFields(t, handler, map[string]any{
		"root_email": testRootEmail, "smtp_host": "smtp.example.com", "smtp_port": 587, "smtp_username": "u", "smtp_use_tls": true,
		"smtp_password": "stored-password", "smtp_from_email": "a@example.com",
		"oidc_issuer_url": "https://idp.example.com", "oidc_client_id": "c", "oidc_client_secret": "stored-secret"}).Code)

	assert.Equal(t, http.StatusOK, postSettingsFields(t, handler, map[string]any{"smtp_host": "", "smtp_password": passwordMask}).Code)
	assert.Equal(t, "smtp.example.com", repo.settings["smtp_host"])
	assert.Equal(t, http.StatusBadRequest, postSettingsFields(t, handler, map[string]any{"smtp_host": "", "smtp_use_tls": false}).Code)
	assert.Equal(t, "true", repo.settings["smtp_use_tls"])

	assert.Equal(t, http.StatusOK, postSettingsFields(t, handler, map[string]any{"oidc_issuer_url": "", "oidc_client_secret": passwordMask}).Code)
	assert.Empty(t, repo.settings["oidc_issuer_url"])
	assert.Equal(t, http.StatusBadRequest, postSettingsFields(t, handler, map[string]any{"oidc_issuer_url": "https://other.example"}).Code)

	fromEnv, _, _, _ := setupSettingsHandler(t)
	require.Equal(t, http.StatusOK, postSettingsFields(t, fromEnv, map[string]any{
		"root_email": testRootEmail, "smtp_host": "smtp.example.com", "smtp_port": 587, "smtp_from_email": "a@example.com",
		"oidc_issuer_url": "https://idp.example.com", "oidc_client_id": "c"}).Code)
	withSMTPEnv(fromEnv, &service.EnvironmentConfig{OIDCClientSecret: "env-secret"})
	assert.Equal(t, http.StatusBadRequest, postSettingsFields(t, fromEnv, map[string]any{"oidc_issuer_url": ""}).Code)
}

// The setup wizard stores OIDC_CLIENT_SECRET even with SSO off and no issuer. The form cannot
// take the secret again, so the refusal names the variable to set.
func TestSettingsHandler_Update_FirstIssuerWithASecretSetByTheEnvironment(t *testing.T) {
	handler, _, _, _ := setupSettingsHandler(t)
	require.Equal(t, http.StatusOK, postSettingsFields(t, handler, map[string]any{
		"root_email": testRootEmail, "smtp_host": "smtp.example.com", "smtp_port": 587, "smtp_from_email": "a@example.com",
		"oidc_client_secret": "env-secret"}).Code)
	withSMTPEnv(handler, &service.EnvironmentConfig{OIDCClientSecret: "env-secret"})

	w := postSettingsFields(t, handler, map[string]any{"oidc_issuer_url": "https://idp.example.com", "oidc_client_secret": passwordMask})
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), "OIDC_ISSUER_URL")
}
