package domain

import (
	"errors"
	"fmt"
	"strings"

	"github.com/Notifuse/notifuse/pkg/crypto"
)

// The outcomes of a sign-up protection check that refuse a public subscribe.
var (
	// ErrBotProtectionRequired: the workspace protects its sign-ups and the request carries no token.
	ErrBotProtectionRequired = errors.New("bot protection token required")
	// ErrBotProtectionFailed: Cloudflare did not accept the token.
	ErrBotProtectionFailed = errors.New("bot protection verification failed")
	// ErrBotProtectionUnavailable: Cloudflare could not be asked or could not answer. The
	// subscribe is refused rather than let through while the check is down.
	ErrBotProtectionUnavailable = errors.New("bot protection verification unavailable")
	// ErrBotProtectionMisconfigured: the selected integration is missing, of another type,
	// or has a secret key Cloudflare rejects. Never the visitor's fault.
	ErrBotProtectionMisconfigured = errors.New("bot protection misconfigured")
)

// TurnstileSettings is a Cloudflare Turnstile widget: its public site key, which pages
// render the widget with, and its secret key, which the server verifies tokens with.
type TurnstileSettings struct {
	SiteKey            string `json:"site_key"`
	EncryptedSecretKey string `json:"encrypted_secret_key,omitempty"`

	// Decoded secret key, not stored in the database
	SecretKey string `json:"secret_key,omitempty"`
}

// Validate checks the settings of a new integration and encrypts the secret key: the site
// key and a secret key, in clear or already encrypted, are required.
func (t *TurnstileSettings) Validate(passphrase string) error {
	t.SiteKey = strings.TrimSpace(t.SiteKey)
	t.SecretKey = strings.TrimSpace(t.SecretKey)
	if t.SiteKey == "" {
		return fmt.Errorf("site key is required for Cloudflare Turnstile")
	}
	if t.SecretKey == "" && t.EncryptedSecretKey == "" {
		return fmt.Errorf("secret key is required for Cloudflare Turnstile")
	}
	return t.EncryptSecretKeys(passphrase)
}

// ValidateForUpdate checks the settings of an update, where the secret key may be left out:
// the stored one is then kept by the service.
func (t *TurnstileSettings) ValidateForUpdate(passphrase string) error {
	t.SiteKey = strings.TrimSpace(t.SiteKey)
	t.SecretKey = strings.TrimSpace(t.SecretKey)
	if t.SiteKey == "" {
		return fmt.Errorf("site key is required for Cloudflare Turnstile")
	}
	return t.EncryptSecretKeys(passphrase)
}

// EncryptSecretKeys encrypts the secret key, if one is given in clear, and clears it.
func (t *TurnstileSettings) EncryptSecretKeys(passphrase string) error {
	if t.SecretKey == "" {
		return nil
	}
	encrypted, err := crypto.EncryptString(t.SecretKey, passphrase)
	if err != nil {
		return fmt.Errorf("failed to encrypt Turnstile secret key: %w", err)
	}
	t.EncryptedSecretKey = encrypted
	t.SecretKey = ""
	return nil
}

// DecryptSecretKeys decrypts the stored secret key.
func (t *TurnstileSettings) DecryptSecretKeys(passphrase string) error {
	if t.EncryptedSecretKey == "" {
		return nil
	}
	secret, err := crypto.DecryptFromHexString(t.EncryptedSecretKey, passphrase)
	if err != nil {
		return fmt.Errorf("failed to decrypt Turnstile secret key: %w", err)
	}
	t.SecretKey = secret
	return nil
}
