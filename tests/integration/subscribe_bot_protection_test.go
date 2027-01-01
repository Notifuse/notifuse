//go:build integration
// +build integration

package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/app"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/tests/testutil"
)

// fakeCloudflare answers Turnstile checks as Cloudflare does: "good" tokens pass, "bad" ones
// fail, "outage" answers 500, and a secret key named "wrong-secret" is unknown.
type fakeCloudflare struct {
	server  *httptest.Server
	mu      sync.Mutex
	secrets []string
}

func newFakeCloudflare(t *testing.T) *fakeCloudflare {
	f := &fakeCloudflare{}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.NoError(t, r.ParseForm())
		secret, token := r.PostForm.Get("secret"), r.PostForm.Get("response")
		f.mu.Lock()
		f.secrets = append(f.secrets, secret)
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case secret == "wrong-secret":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"success":false,"error-codes":["invalid-input-secret"]}`))
		case token == "outage":
			w.WriteHeader(http.StatusInternalServerError)
		case token == "good":
			_, _ = w.Write([]byte(`{"success":true}`))
		default:
			_, _ = w.Write([]byte(`{"success":false,"error-codes":["invalid-input-response"]}`))
		}
	}))
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakeCloudflare) lastSecret() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.secrets) == 0 {
		return ""
	}
	return f.secrets[len(f.secrets)-1]
}

// signupFixture is a workspace with a public double opt-in list, a blog on its own domain and a
// Turnstile integration, served by an app whose Turnstile checks go to a fake Cloudflare.
type signupFixture struct {
	t          *testing.T
	suite      *testutil.IntegrationTestSuite
	cloudflare *fakeCloudflare
	workspace  *domain.Workspace
	blogHost   string
	listID     string
	templateID string
	turnstile  string
}

func newSignupFixture(t *testing.T) *signupFixture {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	t.Cleanup(testutil.CleanupTestEnvironment)

	cloudflare := newFakeCloudflare(t)
	suite := testutil.NewIntegrationTestSuite(t, func(cfg *config.Config) testutil.AppInterface {
		return app.NewApp(cfg, app.WithTurnstileVerifyURL(cloudflare.server.URL))
	})
	t.Cleanup(func() { suite.Cleanup() })
	factory := suite.DataFactory
	client := suite.APIClient

	blogHost := "signup-" + uuid.New().String()[:8] + ".blog"
	user, err := factory.CreateUser()
	require.NoError(t, err)
	workspace, err := factory.CreateWorkspace(testutil.WithCustomDomain("https://"+blogHost), testutil.WithBlogEnabled(true))
	require.NoError(t, err)
	require.NoError(t, factory.AddUserToWorkspace(user.ID, workspace.ID, "owner"))
	_, err = factory.SetupWorkspaceWithSMTPProvider(workspace.ID)
	require.NoError(t, err)
	_, err = factory.CreateBlogTheme(workspace.ID, testutil.WithThemePublished(true))
	require.NoError(t, err)
	require.NoError(t, client.Login(user.Email, "password"))
	client.SetWorkspaceID(workspace.ID)

	template, err := factory.CreateTemplate(workspace.ID,
		testutil.WithTemplateSubject("Confirm "+uuid.New().String()[:8]),
		testutil.WithCodeModeTemplate(`<mjml><mj-body><mj-section><mj-column><mj-text><a href="{{ confirm_subscription_url }}">Confirm</a></mj-text></mj-column></mj-section></mj-body></mjml>`))
	require.NoError(t, err)
	listID := "doi" + strings.ReplaceAll(uuid.New().String(), "-", "")[:20]
	resp, err := client.CreateList(map[string]interface{}{
		"workspace_id":          workspace.ID,
		"id":                    listID,
		"name":                  "Newsletter",
		"is_double_optin":       true,
		"is_public":             true,
		"double_optin_template": map[string]interface{}{"id": template.ID, "version": 1},
	})
	require.NoError(t, err)
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	require.Equalf(t, http.StatusCreated, resp.StatusCode, "lists.create: %s", raw)

	f := &signupFixture{t: t, suite: suite, cloudflare: cloudflare, workspace: workspace, blogHost: blogHost, listID: listID, templateID: template.ID}
	f.turnstile = f.createTurnstile("Blog widget", "0x4AAA-site", "good-secret")
	return f
}

// post sends an authenticated API call and decodes its JSON answer.
func (f *signupFixture) post(path string, body interface{}) (int, map[string]interface{}) {
	resp, err := f.suite.APIClient.Post(path, body)
	require.NoError(f.t, err)
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	decoded := map[string]interface{}{}
	_ = json.Unmarshal(raw, &decoded)
	return resp.StatusCode, decoded
}

func (f *signupFixture) createTurnstile(name, siteKey, secret string) string {
	status, body := f.post("/api/workspaces.createIntegration", map[string]interface{}{
		"workspace_id":       f.workspace.ID,
		"name":               name,
		"type":               "turnstile",
		"turnstile_settings": map[string]interface{}{"site_key": siteKey, "secret_key": secret},
	})
	require.Equalf(f.t, http.StatusCreated, status, "createIntegration: %v", body)
	id, _ := body["integration_id"].(string)
	require.NotEmpty(f.t, id)
	return id
}

func (f *signupFixture) setProtection(integrationID string) (int, map[string]interface{}) {
	return f.post("/api/workspaces.setBotProtection", map[string]interface{}{
		"workspace_id":   f.workspace.ID,
		"integration_id": integrationID,
	})
}

func (f *signupFixture) storedWorkspace() *domain.Workspace {
	ws, err := f.suite.ServerManager.GetApp().GetWorkspaceRepository().GetByID(context.Background(), f.workspace.ID)
	require.NoError(f.t, err)
	return ws
}

// subscribe posts to the public endpoint as a visitor's browser does.
func (f *signupFixture) subscribe(email string, extra map[string]interface{}, listIDs ...string) *http.Response {
	if len(listIDs) == 0 {
		listIDs = []string{f.listID}
	}
	body := map[string]interface{}{
		"workspace_id": f.workspace.ID,
		"contact":      map[string]interface{}{"email": email},
		"list_ids":     listIDs,
	}
	for key, value := range extra {
		body[key] = value
	}
	payload, err := json.Marshal(body)
	require.NoError(f.t, err)
	req, err := http.NewRequest(http.MethodPost, f.suite.ServerManager.GetURL()+"/subscribe", bytes.NewReader(payload))
	require.NoError(f.t, err)
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	require.NoError(f.t, err)
	f.t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

func decode(t *testing.T, resp *http.Response) map[string]interface{} {
	raw, _ := io.ReadAll(resp.Body)
	decoded := map[string]interface{}{}
	require.NoErrorf(t, json.Unmarshal(raw, &decoded), "body: %s", raw)
	return decoded
}

func (f *signupFixture) contactExists(email string) bool {
	db, err := f.suite.DataFactory.GetWorkspaceDB(f.workspace.ID)
	require.NoError(f.t, err)
	var exists bool
	require.NoError(f.t, db.QueryRowContext(context.Background(),
		`SELECT EXISTS (SELECT 1 FROM contacts WHERE email = $1)`, email).Scan(&exists))
	return exists
}

func (f *signupFixture) confirmationsSent(email string) int {
	db, err := f.suite.DataFactory.GetWorkspaceDB(f.workspace.ID)
	require.NoError(f.t, err)
	var count int
	require.NoError(f.t, db.QueryRowContext(context.Background(),
		`SELECT COUNT(*) FROM message_history WHERE contact_email = $1 AND template_id = $2`, email, f.templateID).Scan(&count))
	return count
}

func (f *signupFixture) blogHome() string {
	resp, err := f.suite.APIClient.MakeRequestWithHost(http.MethodGet, "/", f.blogHost, nil)
	require.NoError(f.t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(f.t, http.StatusOK, resp.StatusCode)
	raw, err := io.ReadAll(resp.Body)
	require.NoError(f.t, err)
	return string(raw)
}

func newEmail(prefix string) string {
	return fmt.Sprintf("%s-%s@example.com", prefix, uuid.New().String()[:8])
}

func TestSubscribeBotProtection(t *testing.T) {
	f := newSignupFixture(t)

	t.Run("switched off, an anonymous sign-up works as before and the blog carries no script", func(t *testing.T) {
		email := newEmail("off")
		resp := f.subscribe(email, nil)
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.True(t, f.contactExists(email))
		// Also fills the page cache that switching the protection on must drop.
		assert.NotContains(t, f.blogHome(), "subscribe-protection.js")
	})

	t.Run("a secret key Cloudflare rejects cannot be selected", func(t *testing.T) {
		wrong := f.createTurnstile("Wrong widget", "0x4AAA-wrong", "wrong-secret")
		status, body := f.setProtection(wrong)
		assert.Equal(t, http.StatusBadRequest, status)
		assert.Contains(t, body["error"], "Cloudflare rejected the secret key")
		assert.Empty(t, f.storedWorkspace().Settings.BotProtectionIntegrationID)
	})

	t.Run("an id that is not a Turnstile integration cannot be selected", func(t *testing.T) {
		status, _ := f.setProtection("not-an-integration")
		assert.Equal(t, http.StatusBadRequest, status)
		assert.Empty(t, f.storedWorkspace().Settings.BotProtectionIntegrationID)
	})

	t.Run("the repository refuses an unknown id and an integration of another type", func(t *testing.T) {
		var other string
		for _, integration := range f.storedWorkspace().Integrations {
			if integration.Type != domain.IntegrationTypeTurnstile {
				other = integration.ID
			}
		}
		require.NotEmpty(t, other, "the fixture has an email provider integration")
		repo := f.suite.ServerManager.GetApp().GetWorkspaceRepository()
		for _, id := range []string{"not-an-integration", other} {
			written, err := repo.SetBotProtection(context.Background(), f.workspace.ID, id)
			require.NoError(t, err)
			assert.Falsef(t, written, "id %s", id)
			assert.Empty(t, f.storedWorkspace().Settings.BotProtectionIntegrationID)
		}

		// A workspace created without integrations stores a JSON null, not an array.
		bare, err := f.suite.DataFactory.CreateWorkspace()
		require.NoError(t, err)
		_, err = f.suite.ServerManager.GetApp().GetDB().ExecContext(context.Background(),
			`UPDATE workspaces SET integrations = 'null'::jsonb WHERE id = $1`, bare.ID)
		require.NoError(t, err)
		written, err := repo.SetBotProtection(context.Background(), bare.ID, "not-an-integration")
		require.NoError(t, err)
		assert.False(t, written)
	})

	t.Run("switched on, the blog carries the script at once", func(t *testing.T) {
		status, body := f.setProtection(f.turnstile)
		require.Equalf(t, http.StatusOK, status, "setBotProtection: %v", body)
		assert.Equal(t, f.turnstile, f.storedWorkspace().Settings.BotProtectionIntegrationID)

		page := f.blogHome()
		assert.Contains(t, page, `src="/notification-center/subscribe-protection.js"`)
		assert.Contains(t, page, `data-site-key="0x4AAA-site"`)
		assert.Contains(t, page, `data-workspace-id="`+f.workspace.ID+`"`)
		assert.Contains(t, page, `data-endpoint="https://`+f.blogHost+`"`)
		assert.NotContains(t, page, "good-secret")
	})

	t.Run("without a token a sign-up is refused and nothing is written", func(t *testing.T) {
		email := newEmail("no-token")
		resp := f.subscribe(email, nil)
		assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
		body := decode(t, resp)
		assert.Equal(t, "bot_protection_failed", body["code"])
		assert.Equal(t, "We could not verify that you are human. Please try again.", body["error"])
		assert.False(t, f.contactExists(email))
	})

	t.Run("a token Cloudflare accepts lets the sign-up through", func(t *testing.T) {
		email := newEmail("good")
		resp := f.subscribe(email, map[string]interface{}{"bot_protection_token": "good"})
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.True(t, f.contactExists(email))
		assert.Equal(t, "good-secret", f.cloudflare.lastSecret())
	})

	t.Run("a token Cloudflare refuses is refused", func(t *testing.T) {
		email := newEmail("bad")
		resp := f.subscribe(email, map[string]interface{}{"bot_protection_token": "bad"})
		assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
		assert.False(t, f.contactExists(email))
	})

	t.Run("a Cloudflare outage refuses with 503 and Retry-After", func(t *testing.T) {
		email := newEmail("outage")
		resp := f.subscribe(email, map[string]interface{}{"bot_protection_token": "outage"})
		assert.Equal(t, http.StatusServiceUnavailable, resp.StatusCode)
		assert.Equal(t, "30", resp.Header.Get("Retry-After"))
		assert.Equal(t, "bot_protection_unavailable", decode(t, resp)["code"])
		assert.False(t, f.contactExists(email))
	})

	t.Run("a signed request needs no token", func(t *testing.T) {
		email := newEmail("signed")
		secret := f.storedWorkspace().Settings.SecretKey
		payload := map[string]interface{}{
			"workspace_id": f.workspace.ID,
			"contact":      map[string]interface{}{"email": email, "email_hmac": domain.ComputeEmailHMAC(email, secret)},
			"list_ids":     []string{f.listID},
		}
		raw, err := json.Marshal(payload)
		require.NoError(t, err)
		resp, err := http.Post(f.suite.ServerManager.GetURL()+"/subscribe", "application/json", bytes.NewReader(raw))
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.True(t, f.contactExists(email))
	})

	t.Run("a filled honeypot is answered as a success and nothing is written", func(t *testing.T) {
		email := newEmail("honeypot")
		resp := f.subscribe(email, map[string]interface{}{"honeypot": "https://spam.example", "bot_protection_token": "good"})
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Equal(t, true, decode(t, resp)["success"])
		assert.False(t, f.contactExists(email))
	})

	t.Run("an update without the secret key keeps the stored one", func(t *testing.T) {
		status, body := f.post("/api/workspaces.updateIntegration", map[string]interface{}{
			"workspace_id":       f.workspace.ID,
			"integration_id":     f.turnstile,
			"name":               "Blog widget renamed",
			"turnstile_settings": map[string]interface{}{"site_key": "0x4AAA-site"},
		})
		require.Equalf(t, http.StatusOK, status, "updateIntegration: %v", body)
		integration := f.storedWorkspace().GetIntegrationByID(f.turnstile)
		require.NotNil(t, integration)
		assert.Equal(t, "good-secret", integration.TurnstileSettings.SecretKey)

		email := newEmail("after-update")
		resp := f.subscribe(email, map[string]interface{}{"bot_protection_token": "good"})
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Equal(t, "good-secret", f.cloudflare.lastSecret())
	})

	t.Run("a new secret key Cloudflare rejects on the integration in use is refused", func(t *testing.T) {
		status, _ := f.post("/api/workspaces.updateIntegration", map[string]interface{}{
			"workspace_id":       f.workspace.ID,
			"integration_id":     f.turnstile,
			"name":               "Blog widget",
			"turnstile_settings": map[string]interface{}{"site_key": "0x4AAA-site", "secret_key": "wrong-secret"},
		})
		assert.Equal(t, http.StatusBadRequest, status)
		assert.Equal(t, "good-secret", f.storedWorkspace().GetIntegrationByID(f.turnstile).TurnstileSettings.SecretKey)
	})

	t.Run("a workspace update from an older copy keeps the selection", func(t *testing.T) {
		stale := f.storedWorkspace()
		stale.Settings.BotProtectionIntegrationID = ""
		require.NoError(t, f.suite.ServerManager.GetApp().GetWorkspaceRepository().Update(context.Background(), stale))
		assert.Equal(t, f.turnstile, f.storedWorkspace().Settings.BotProtectionIntegrationID)
	})

	t.Run("the integration in use cannot be deleted", func(t *testing.T) {
		status, body := f.post("/api/workspaces.deleteIntegration", map[string]interface{}{
			"workspace_id":   f.workspace.ID,
			"integration_id": f.turnstile,
		})
		assert.Equal(t, http.StatusConflict, status)
		assert.Contains(t, body["error"], "Turn the captcha off first")
		assert.NotNil(t, f.storedWorkspace().GetIntegrationByID(f.turnstile))
	})

	t.Run("switched off again, anonymous sign-ups work and the blog drops the script", func(t *testing.T) {
		status, _ := f.setProtection("")
		require.Equal(t, http.StatusOK, status)
		assert.Empty(t, f.storedWorkspace().Settings.BotProtectionIntegrationID)
		assert.NotContains(t, f.blogHome(), "subscribe-protection.js")
		email := newEmail("off-again")
		assert.Equal(t, http.StatusOK, f.subscribe(email, nil).StatusCode)
	})

	t.Run("a workspace update carrying the setting does not switch the protection on", func(t *testing.T) {
		// A copy read while the protection was on, saved after it was switched off.
		stale := f.storedWorkspace()
		stale.Settings.BotProtectionIntegrationID = f.turnstile
		require.NoError(t, f.suite.ServerManager.GetApp().GetWorkspaceRepository().Update(context.Background(), stale))
		assert.Empty(t, f.storedWorkspace().Settings.BotProtectionIntegrationID)

		// workspaces.update with the setting in its body.
		current := f.storedWorkspace()
		settings := map[string]interface{}{}
		raw, err := json.Marshal(current.Settings)
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(raw, &settings))
		// The factory's workspace has no languages, which workspaces.update requires.
		settings["default_language"] = "en"
		settings["languages"] = []string{"en"}
		settings["bot_protection_integration_id"] = f.turnstile
		status, body := f.post("/api/workspaces.update", map[string]interface{}{
			"id":       current.ID,
			"name":     current.Name,
			"settings": settings,
		})
		require.Equalf(t, http.StatusOK, status, "workspaces.update: %v", body)
		assert.Empty(t, f.storedWorkspace().Settings.BotProtectionIntegrationID)

		db := f.suite.ServerManager.GetApp().GetDB()
		var present bool
		require.NoError(t, db.QueryRowContext(context.Background(),
			`SELECT settings ? 'bot_protection_integration_id' FROM workspaces WHERE id = $1`, f.workspace.ID).Scan(&present))
		assert.False(t, present)
	})

	t.Run("a protected workspace can be deleted", func(t *testing.T) {
		status, _ := f.setProtection(f.turnstile)
		require.Equal(t, http.StatusOK, status)
		status, body := f.post("/api/workspaces.delete", map[string]interface{}{"id": f.workspace.ID})
		assert.Equalf(t, http.StatusOK, status, "workspaces.delete: %v", body)
	})
}

// TestDoubleOptInResendIsSpaced: anonymous sign-ups for one address get one confirmation email
// per 10 minutes, whatever repeats them: the same form sent twice, a list named twice, or a
// contact who had unsubscribed.
func TestDoubleOptInResendIsSpaced(t *testing.T) {
	f := newSignupFixture(t)

	t.Run("two sign-ups of a new address send one confirmation", func(t *testing.T) {
		email := newEmail("twice")
		require.Equal(t, http.StatusOK, f.subscribe(email, nil).StatusCode)
		require.Equal(t, http.StatusOK, f.subscribe(email, nil).StatusCode)
		assert.Equal(t, 1, f.confirmationsSent(email))
	})

	t.Run("a list named twice sends one confirmation", func(t *testing.T) {
		email := newEmail("repeated")
		require.Equal(t, http.StatusOK, f.subscribe(email, nil, f.listID, f.listID).StatusCode)
		assert.Equal(t, 1, f.confirmationsSent(email))
	})

	t.Run("an unsubscribed contact signing up twice gets one confirmation", func(t *testing.T) {
		email := newEmail("unsubscribed")
		_, err := f.suite.DataFactory.CreateContact(f.workspace.ID, testutil.WithContactEmail(email))
		require.NoError(t, err)
		_, err = f.suite.DataFactory.CreateContactList(f.workspace.ID,
			testutil.WithContactListEmail(email), testutil.WithContactListListID(f.listID),
			testutil.WithContactListStatus(domain.ContactListStatusUnsubscribed))
		require.NoError(t, err)

		require.Equal(t, http.StatusOK, f.subscribe(email, nil).StatusCode)
		require.Equal(t, http.StatusOK, f.subscribe(email, nil).StatusCode)
		assert.Equal(t, 1, f.confirmationsSent(email))
	})

	t.Run("the history read sees recent, successful sends of the same template to the same address only", func(t *testing.T) {
		email := newEmail("history")
		require.Equal(t, http.StatusOK, f.subscribe(email, nil).StatusCode)
		require.Equal(t, 1, f.confirmationsSent(email))

		repo := f.suite.ServerManager.GetApp().GetMessageHistoryRepository()
		ctx := context.Background()
		recent, err := repo.HasRecentForTemplate(ctx, f.workspace.ID, email, f.templateID, time.Now().Add(-10*time.Minute))
		require.NoError(t, err)
		assert.True(t, recent, "sent within the window")

		later, err := repo.HasRecentForTemplate(ctx, f.workspace.ID, email, f.templateID, time.Now().Add(time.Minute))
		require.NoError(t, err)
		assert.False(t, later, "sent before the window")

		other, err := repo.HasRecentForTemplate(ctx, f.workspace.ID, email, "another-template", time.Now().Add(-10*time.Minute))
		require.NoError(t, err)
		assert.False(t, other, "another template")

		stranger, err := repo.HasRecentForTemplate(ctx, f.workspace.ID, newEmail("stranger"), f.templateID, time.Now().Add(-10*time.Minute))
		require.NoError(t, err)
		assert.False(t, stranger, "another address")

		db, err := f.suite.DataFactory.GetWorkspaceDB(f.workspace.ID)
		require.NoError(t, err)
		_, err = db.ExecContext(ctx, `UPDATE message_history SET failed_at = NOW() WHERE contact_email = $1`, email)
		require.NoError(t, err)
		failed, err := repo.HasRecentForTemplate(ctx, f.workspace.ID, email, f.templateID, time.Now().Add(-10*time.Minute))
		require.NoError(t, err)
		assert.False(t, failed, "a failed send does not count")

		// And a failed confirmation is sent again at once.
		require.Equal(t, http.StatusOK, f.subscribe(email, nil).StatusCode)
		assert.Equal(t, 2, f.confirmationsSent(email))

		// So is one that never left.
		for i, status := range []domain.MessageStatus{domain.MessageStatusExpired, domain.MessageStatusSkipped, domain.MessageStatusCancelled} {
			mustExec(t, db, `UPDATE message_history SET status = $2 WHERE contact_email = $1`, email, status)
			require.Equal(t, http.StatusOK, f.subscribe(email, nil).StatusCode)
			assert.Equal(t, 3+i, f.confirmationsSent(email), "status %s", status)
		}
	})
}
