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
