package service

import (
	"testing"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The console sends back the masked username it was shown: it stands for the password.
func TestMaskedSMTPUsernameFollowsThePassword(t *testing.T) {
	provider := func(host, username, password string) domain.EmailProvider {
		return domain.EmailProvider{Kind: domain.EmailProviderKindSMTP,
			SMTP: &domain.SMTPSettings{Host: host, UseTLS: true, Username: username, Password: password}}
	}
	stored := provider("smtp.example.com", "token", "token")
	stored.SMTP.EncryptedPassword = "cipher"

	for name, c := range map[string]struct {
		host, username, password, want string
		refused                        bool
	}{
		"kept":                              {"smtp.example.com", domain.SMTPUsernameMask, "", "token", false},
		"new token":                         {"smtp.example.com", domain.SMTPUsernameMask, "new", "new", false},
		"new token on another server":       {"other.example.com", domain.SMTPUsernameMask, "new", "new", false},
		"another server without a token":    {"other.example", domain.SMTPUsernameMask, "", "", true},
		"a typed username is left as typed": {"smtp.example.com", "user", "new", "user", false},
	} {
		t.Run(name, func(t *testing.T) {
			tested := provider(c.host, c.username, c.password)
			err := hydrateEmailProviderCredentials(&tested, &stored)
			saved := domain.Integration{EmailProvider: provider(c.host, c.username, c.password)}
			saveErr := preserveEmailProviderSecrets(&saved, &domain.Integration{EmailProvider: stored})
			if c.refused {
				require.Error(t, err)
				require.Error(t, saveErr)
				return
			}
			require.NoError(t, err)
			require.NoError(t, saveErr)
			assert.Equal(t, c.want, tested.SMTP.Username)
			assert.Equal(t, c.want, saved.EmailProvider.SMTP.Username)
		})
	}
}
