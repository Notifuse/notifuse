package broadcast

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

func TestMintIdentifyToken(t *testing.T) {
	const secret, contactID = "workspace-secret-key-of-the-tests", "0478251b-bc5f-4bdc-8014-fbc975011fa5"
	open := func() *domain.WebAnalyticsSettings {
		return &domain.WebAnalyticsSettings{Enabled: true, AllowedDomains: []string{"example.com", "*.shop.example.com"}, IdentifyFromEmailLinks: true}
	}
	for name, closed := range map[string]struct {
		secret string
		change func(*domain.WebAnalyticsSettings)
	}{
		"web analytics is off":                {secret, func(s *domain.WebAnalyticsSettings) { s.Enabled = false }},
		"no domain is allowed":                {secret, func(s *domain.WebAnalyticsSettings) { s.AllowedDomains = nil }},
		"the workspace has no secret key":     {"", func(*domain.WebAnalyticsSettings) {}},
		"the workspace did not ask for links": {secret, func(s *domain.WebAnalyticsSettings) { s.IdentifyFromEmailLinks = false }},
	} {
		t.Run(name, func(t *testing.T) {
			settings := open()
			closed.change(settings)
			token, hosts, err := mintIdentifyToken("ada@example.test", contactID, closed.secret, settings)
			require.NoError(t, err)
			assert.Empty(t, token)
			assert.Empty(t, hosts)
		})
	}
	t.Run("no settings", func(t *testing.T) {
		token, hosts, err := mintIdentifyToken("ada@example.test", contactID, secret, nil)
		require.NoError(t, err)
		assert.Empty(t, token)
		assert.Empty(t, hosts)
	})
	for name, contact := range map[string]string{"it names the contact": contactID, "without a contact, it names the address": ""} {
		t.Run(name, func(t *testing.T) {
			token, hosts, err := mintIdentifyToken("ada@example.test", contact, secret, open())
			require.NoError(t, err)
			assert.Equal(t, open().AllowedDomains, hosts)
			identity, ok := domain.ResolveWebIdentity(&domain.WebTrackPayload{IdentifyToken: &token}, secret, time.Now())
			require.True(t, ok)
			assert.Equal(t, "ada@example.test", identity.Email)
			assert.Equal(t, contact, identity.ContactID)
		})
	}
}
