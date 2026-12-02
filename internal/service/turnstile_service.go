package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/pkg/logger"
)

// TurnstileVerifyURL is Cloudflare's endpoint that checks a Turnstile token.
const TurnstileVerifyURL = "https://challenges.cloudflare.com/turnstile/v0/siteverify"

const (
	// turnstileVerifyTimeout bounds a token check: a sign-up waits on it.
	turnstileVerifyTimeout = 5 * time.Second
	// turnstileMaxResponseBytes bounds what is read of Cloudflare's answer, a few hundred bytes.
	turnstileMaxResponseBytes = 64 << 10
	// turnstileSecretCheckResponse is the token sent to check a secret key alone: Cloudflare
	// answers invalid-input-response (status 200) with a good key, and invalid-input-secret
	// (status 400) with a bad one.
	turnstileSecretCheckResponse = "notifuse-secret-check"
)

// turnstileVerifyResponse is the part of Cloudflare's answer the check reads.
type turnstileVerifyResponse struct {
	Success    bool     `json:"success"`
	ErrorCodes []string `json:"error-codes"`
}

// TurnstileService checks Cloudflare Turnstile tokens for the workspaces that protect their
// public sign-ups.
type TurnstileService struct {
	httpClient *http.Client
	verifyURL  string
	logger     logger.Logger
}

// NewTurnstileService builds the check. A nil client gets one with the check's timeout, and
// an empty URL is Cloudflare's; tests pass a local server's. The client is an ordinary one
// rather than safehttpclient: the URL is fixed, not user-supplied.
func NewTurnstileService(httpClient *http.Client, verifyURL string, logger logger.Logger) *TurnstileService {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: turnstileVerifyTimeout}
	}
	if verifyURL == "" {
		verifyURL = TurnstileVerifyURL
	}
	return &TurnstileService{httpClient: httpClient, verifyURL: verifyURL, logger: logger}
}

// Verify checks a public sign-up's token against the workspace's selected Turnstile
// integration. It returns nil when the workspace does not protect its sign-ups, and one of
// the domain.ErrBotProtection* errors when the sign-up must be refused. A Cloudflare outage
// refuses the sign-up rather than letting it through.
func (s *TurnstileService) Verify(ctx context.Context, ws *domain.Workspace, token, remoteIP string) error {
	if ws == nil {
		return domain.ErrBotProtectionMisconfigured
	}
	if ws.Settings.BotProtectionIntegrationID == "" {
		return nil
	}
	integration := ws.BotProtectionIntegration()
	if integration == nil || integration.TurnstileSettings.SecretKey == "" {
		return domain.ErrBotProtectionMisconfigured
	}
	if token == "" {
		return domain.ErrBotProtectionRequired
	}
	return s.siteverify(ctx, integration.TurnstileSettings.SecretKey, token, remoteIP)
}

// CheckSecret asks Cloudflare whether it knows a secret key, with a token that cannot be
// valid. It returns domain.ErrBotProtectionMisconfigured only when Cloudflare names the key
// wrong; any other answer, an outage included, is nil: the key cannot be judged then.
func (s *TurnstileService) CheckSecret(ctx context.Context, secret string) error {
	err := s.siteverify(ctx, secret, turnstileSecretCheckResponse, "")
	if errors.Is(err, domain.ErrBotProtectionMisconfigured) {
		return domain.ErrBotProtectionMisconfigured
	}
	if errors.Is(err, domain.ErrBotProtectionUnavailable) {
		s.logger.Warn("Could not reach Cloudflare to check a Turnstile secret key, accepting it")
	}
	return nil
}

// siteverify posts a token to Cloudflare and maps its answer.
func (s *TurnstileService) siteverify(ctx context.Context, secret, token, remoteIP string) error {
	form := url.Values{}
	form.Set("secret", secret)
	form.Set("response", token)
	if remoteIP != "" {
		form.Set("remoteip", remoteIP)
	}

	ctx, cancel := context.WithTimeout(ctx, turnstileVerifyTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, s.verifyURL, strings.NewReader(form.Encode()))
	if err != nil {
		return fmt.Errorf("%w: %v", domain.ErrBotProtectionUnavailable, err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	response, err := s.httpClient.Do(request)
	if err != nil {
		s.logger.WithField("error", err.Error()).Warn("Turnstile verification request failed")
		return domain.ErrBotProtectionUnavailable
	}
	defer func() { _ = response.Body.Close() }()

	// Cloudflare answers a secret key it does not know with 400, the error code in the body:
	// the body is read whatever the status.
	body, err := io.ReadAll(io.LimitReader(response.Body, turnstileMaxResponseBytes+1))
	if err != nil || len(body) > turnstileMaxResponseBytes {
		return domain.ErrBotProtectionUnavailable
	}
	var answer turnstileVerifyResponse
	parsed := json.Unmarshal(body, &answer) == nil
	if parsed && hasSecretError(answer.ErrorCodes) {
		return domain.ErrBotProtectionMisconfigured
	}
	if response.StatusCode < 200 || response.StatusCode > 299 {
		s.logger.WithField("status", response.StatusCode).Warn("Turnstile verification answered an error status")
		return domain.ErrBotProtectionUnavailable
	}
	if !parsed {
		return domain.ErrBotProtectionUnavailable
	}
	if answer.Success {
		return nil
	}
	for _, code := range answer.ErrorCodes {
		if code == "internal-error" {
			return domain.ErrBotProtectionUnavailable
		}
	}
	return domain.ErrBotProtectionFailed
}

// hasSecretError reports whether Cloudflare names the secret key wrong or missing.
func hasSecretError(codes []string) bool {
	for _, code := range codes {
		if code == "invalid-input-secret" || code == "missing-input-secret" {
			return true
		}
	}
	return false
}
