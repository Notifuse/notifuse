package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/pkg/logger"
)

// fakeSiteverify is a local stand-in for Cloudflare's siteverify endpoint.
type fakeSiteverify struct {
	server *httptest.Server
	calls  atomic.Int32
	last   atomic.Value // url.Values
}

func newFakeSiteverify(t *testing.T, handler func(w http.ResponseWriter, form url.Values)) *fakeSiteverify {
	f := &fakeSiteverify{}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.calls.Add(1)
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "application/x-www-form-urlencoded", r.Header.Get("Content-Type"))
		require.NoError(t, r.ParseForm())
		f.last.Store(r.PostForm)
		handler(w, r.PostForm)
	}))
	t.Cleanup(f.server.Close)
	return f
}

func answer(body string) func(http.ResponseWriter, url.Values) {
	return func(w http.ResponseWriter, _ url.Values) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}
}

// answerWithStatus answers with a status of its own, as Cloudflare does for a secret key it
// does not know (400).
func answerWithStatus(status int, body string) func(http.ResponseWriter, url.Values) {
	return func(w http.ResponseWriter, _ url.Values) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}
}

func protectedWorkspace(secret string) *domain.Workspace {
	return &domain.Workspace{
		ID:       "ws1",
		Settings: domain.WorkspaceSettings{BotProtectionIntegrationID: "t1"},
		Integrations: domain.Integrations{{
			ID:                "t1",
			Name:              "Turnstile",
			Type:              domain.IntegrationTypeTurnstile,
			TurnstileSettings: &domain.TurnstileSettings{SiteKey: "0x4AAA", SecretKey: secret},
		}},
	}
}

func newTestTurnstileService(verifyURL string) *TurnstileService {
	return NewTurnstileService(&http.Client{Timeout: time.Second}, verifyURL, logger.NewLoggerWithLevel("disabled"))
}

func TestTurnstileService_Verify(t *testing.T) {
	ctx := context.Background()

	t.Run("an accepted token passes and the secret, token and address are sent", func(t *testing.T) {
		fake := newFakeSiteverify(t, answer(`{"success":true}`))
		err := newTestTurnstileService(fake.server.URL).Verify(ctx, protectedWorkspace("secret"), "token", "203.0.113.9")
		require.NoError(t, err)
		form := fake.last.Load().(url.Values)
		assert.Equal(t, "secret", form.Get("secret"))
		assert.Equal(t, "token", form.Get("response"))
		assert.Equal(t, "203.0.113.9", form.Get("remoteip"))
	})

	t.Run("no address is sent when none is known", func(t *testing.T) {
		fake := newFakeSiteverify(t, answer(`{"success":true}`))
		require.NoError(t, newTestTurnstileService(fake.server.URL).Verify(ctx, protectedWorkspace("secret"), "token", ""))
		_, sent := fake.last.Load().(url.Values)["remoteip"]
		assert.False(t, sent)
	})

	// Cloudflare answers a token it refuses with 200, and a secret key it does not know with
	// 400, the error code in the body either way.
	answers := []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"a refused token fails", http.StatusOK, `{"success":false,"error-codes":["invalid-input-response"]}`, domain.ErrBotProtectionFailed},
		{"a token already used fails", http.StatusOK, `{"success":false,"error-codes":["timeout-or-duplicate"]}`, domain.ErrBotProtectionFailed},
		{"a wrong secret key is a misconfiguration", http.StatusBadRequest, `{"success":false,"error-codes":["invalid-input-secret"]}`, domain.ErrBotProtectionMisconfigured},
		{"a missing secret key is a misconfiguration", http.StatusBadRequest, `{"success":false,"error-codes":["missing-input-secret"]}`, domain.ErrBotProtectionMisconfigured},
		{"a wrong secret key answered with 5xx is a misconfiguration", http.StatusBadGateway, `{"success":false,"error-codes":["invalid-input-secret"]}`, domain.ErrBotProtectionMisconfigured},
		{"a wrong secret key answered with 200 is a misconfiguration", http.StatusOK, `{"success":false,"error-codes":["invalid-input-secret"]}`, domain.ErrBotProtectionMisconfigured},
		{"a Cloudflare internal error is an outage", http.StatusOK, `{"success":false,"error-codes":["internal-error"]}`, domain.ErrBotProtectionUnavailable},
		{"an unreadable answer is an outage", http.StatusOK, `not json`, domain.ErrBotProtectionUnavailable},
		{"another refusal with an error status is an outage", http.StatusBadRequest, `{"success":false,"error-codes":["bad-request"]}`, domain.ErrBotProtectionUnavailable},
		{"an unreadable error status is an outage", http.StatusBadRequest, `not json`, domain.ErrBotProtectionUnavailable},
		{"a success with an error status is an outage", http.StatusBadGateway, `{"success":true}`, domain.ErrBotProtectionUnavailable},
	}
	for _, tc := range answers {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFakeSiteverify(t, answerWithStatus(tc.status, tc.body))
			err := newTestTurnstileService(fake.server.URL).Verify(ctx, protectedWorkspace("secret"), "token", "")
			assert.ErrorIs(t, err, tc.want)
		})
	}

	t.Run("an error status is an outage", func(t *testing.T) {
		fake := newFakeSiteverify(t, func(w http.ResponseWriter, _ url.Values) { w.WriteHeader(http.StatusInternalServerError) })
		err := newTestTurnstileService(fake.server.URL).Verify(ctx, protectedWorkspace("secret"), "token", "")
		assert.ErrorIs(t, err, domain.ErrBotProtectionUnavailable)
	})

	t.Run("an answer over 64 KB is an outage", func(t *testing.T) {
		fake := newFakeSiteverify(t, answer(`{"success":true,"pad":"`+strings.Repeat("x", 70<<10)+`"}`))
		err := newTestTurnstileService(fake.server.URL).Verify(ctx, protectedWorkspace("secret"), "token", "")
		assert.ErrorIs(t, err, domain.ErrBotProtectionUnavailable)
	})

	t.Run("a slow answer is an outage", func(t *testing.T) {
		release := make(chan struct{})
		fake := newFakeSiteverify(t, func(w http.ResponseWriter, _ url.Values) { <-release })
		defer close(release)
		service := NewTurnstileService(&http.Client{Timeout: 50 * time.Millisecond}, fake.server.URL, logger.NewLoggerWithLevel("disabled"))
		err := service.Verify(ctx, protectedWorkspace("secret"), "token", "")
		assert.ErrorIs(t, err, domain.ErrBotProtectionUnavailable)
	})

	t.Run("an unreachable server is an outage", func(t *testing.T) {
		fake := newFakeSiteverify(t, answer(`{"success":true}`))
		fake.server.Close()
		err := newTestTurnstileService(fake.server.URL).Verify(ctx, protectedWorkspace("secret"), "token", "")
		assert.ErrorIs(t, err, domain.ErrBotProtectionUnavailable)
	})

	t.Run("a workspace without protection passes without asking Cloudflare", func(t *testing.T) {
		fake := newFakeSiteverify(t, answer(`{"success":false}`))
		ws := protectedWorkspace("secret")
		ws.Settings.BotProtectionIntegrationID = ""
		require.NoError(t, newTestTurnstileService(fake.server.URL).Verify(ctx, ws, "", ""))
		assert.Zero(t, fake.calls.Load())
	})

	t.Run("an empty token is required, without asking Cloudflare", func(t *testing.T) {
		fake := newFakeSiteverify(t, answer(`{"success":true}`))
		err := newTestTurnstileService(fake.server.URL).Verify(ctx, protectedWorkspace("secret"), "", "")
		assert.ErrorIs(t, err, domain.ErrBotProtectionRequired)
		assert.Zero(t, fake.calls.Load())
	})

	misconfigured := map[string]func(ws *domain.Workspace) *domain.Workspace{
		"no workspace":                     func(*domain.Workspace) *domain.Workspace { return nil },
		"the selected integration is gone": func(ws *domain.Workspace) *domain.Workspace { ws.Integrations = nil; return ws },
		"the selected integration is of another type": func(ws *domain.Workspace) *domain.Workspace {
			ws.Integrations[0].Type = domain.IntegrationTypeFirecrawl
			return ws
		},
		"the selected integration has no settings": func(ws *domain.Workspace) *domain.Workspace {
			ws.Integrations[0].TurnstileSettings = nil
			return ws
		},
		"the selected integration has no secret key": func(ws *domain.Workspace) *domain.Workspace {
			ws.Integrations[0].TurnstileSettings.SecretKey = ""
			return ws
		},
	}
	for name, mutate := range misconfigured {
		t.Run(name+" is a misconfiguration", func(t *testing.T) {
			fake := newFakeSiteverify(t, answer(`{"success":true}`))
			err := newTestTurnstileService(fake.server.URL).Verify(ctx, mutate(protectedWorkspace("secret")), "token", "")
			assert.ErrorIs(t, err, domain.ErrBotProtectionMisconfigured)
			assert.Zero(t, fake.calls.Load())
		})
	}
}

func TestTurnstileService_CheckSecret(t *testing.T) {
	ctx := context.Background()

	t.Run("a secret key Cloudflare rejects is a misconfiguration", func(t *testing.T) {
		fake := newFakeSiteverify(t, answerWithStatus(http.StatusBadRequest, `{"success":false,"error-codes":["invalid-input-secret"]}`))
		err := newTestTurnstileService(fake.server.URL).CheckSecret(ctx, "wrong")
		assert.ErrorIs(t, err, domain.ErrBotProtectionMisconfigured)
		form := fake.last.Load().(url.Values)
		assert.Equal(t, "wrong", form.Get("secret"))
		assert.NotEmpty(t, form.Get("response"))
	})

	t.Run("a good secret key, refused token, passes", func(t *testing.T) {
		fake := newFakeSiteverify(t, answer(`{"success":false,"error-codes":["invalid-input-response"]}`))
		assert.NoError(t, newTestTurnstileService(fake.server.URL).CheckSecret(ctx, "good"))
	})

	t.Run("an outage cannot judge the key and passes", func(t *testing.T) {
		fake := newFakeSiteverify(t, func(w http.ResponseWriter, _ url.Values) { w.WriteHeader(http.StatusBadGateway) })
		assert.NoError(t, newTestTurnstileService(fake.server.URL).CheckSecret(ctx, "good"))
	})
}

func TestNewTurnstileService_Defaults(t *testing.T) {
	service := NewTurnstileService(nil, "", logger.NewLoggerWithLevel("disabled"))
	assert.Equal(t, TurnstileVerifyURL, service.verifyURL)
	require.NotNil(t, service.httpClient)
	assert.Equal(t, turnstileVerifyTimeout, service.httpClient.Timeout)
}
