package domain

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A username that is also the password is masked with it.
func TestSMTPUsernameThatIsThePasswordIsHidden(t *testing.T) {
	smtp := func(username, password string) *EmailProvider {
		return &EmailProvider{Kind: EmailProviderKindSMTP, SMTP: &SMTPSettings{Host: "smtp.example.com", Username: username, Password: password}}
	}

	token := smtp("the-token", "the-token")
	token.Redact()
	assert.Equal(t, SMTPUsernameMask, token.SMTP.Username)

	named := smtp("user@example.com", "secret")
	named.Redact()
	assert.Equal(t, "user@example.com", named.SMTP.Username, "an ordinary username stays readable")

	// The audit log, for nested settings and for flat ones.
	changes := AuditDiff(
		map[string]any{"email_provider": smtp("the-token", "the-token"), "SMTPUsername": "the-token", "SMTPPassword": "the-token"},
		map[string]any{"email_provider": smtp("new-token", "new-token"), "SMTPUsername": "new-token", "SMTPPassword": "new-token"},
	)
	require.Contains(t, changes, "SMTPUsername", "the change itself is still recorded")
	logged, err := json.Marshal(changes)
	require.NoError(t, err)
	assert.NotContains(t, string(logged), "the-token")
	assert.NotContains(t, string(logged), "new-token")
}

// An update that leaves the password out carries it on one side only.
func TestAuditDiffHidesAUsernameThatIsThePasswordOfTheOtherSide(t *testing.T) {
	provider := func(username, password string) map[string]any {
		return map[string]any{"email_provider": &EmailProvider{Kind: EmailProviderKindSMTP, SMTP: &SMTPSettings{
			Host: "smtp.example.com", Username: username, EncryptedUsername: "username-cipher",
			Password: password, EncryptedPassword: "password-cipher"}}}
	}
	logged := func(before, after map[string]any) string {
		out, err := json.Marshal(AuditDiff(before, after))
		require.NoError(t, err)
		return string(out)
	}

	kept := logged(provider("the-token", "the-token"), provider("the-token", ""))
	assert.NotContains(t, kept, "the-token")
	assert.NotContains(t, kept, "cipher")
	assert.Contains(t, kept, "smtp.example.com", "the other fields stay readable")

	assert.Contains(t, logged(provider("user@example.com", "secret"), provider("user@example.com", "")), "user@example.com",
		"an ordinary username stays readable")
	assert.Contains(t, logged(
		map[string]any{"field": map[string]any{"key": "country", "name": "country", "type": "text"}},
		map[string]any{"field": map[string]any{"key": "country", "name": "country", "type": "number"}}), `"name":"country"`,
		"only a username is compared with the secrets")
}
