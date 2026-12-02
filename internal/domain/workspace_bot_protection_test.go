package domain

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func turnstileIntegration(id, siteKey, secret string) Integration {
	return Integration{
		ID:                id,
		Name:              "Turnstile",
		Type:              IntegrationTypeTurnstile,
		TurnstileSettings: &TurnstileSettings{SiteKey: siteKey, SecretKey: secret},
	}
}

func TestIntegration_Turnstile(t *testing.T) {
	t.Run("Validate requires the settings", func(t *testing.T) {
		integration := Integration{ID: "t1", Name: "Turnstile", Type: IntegrationTypeTurnstile}
		err := integration.Validate(turnstileTestPassphrase)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "turnstile settings are required")
	})

	t.Run("Validate checks the settings and encrypts the secret", func(t *testing.T) {
		integration := turnstileIntegration("t1", "0x4AAA", "secret")
		require.NoError(t, integration.Validate(turnstileTestPassphrase))
		assert.Empty(t, integration.TurnstileSettings.SecretKey)
		assert.NotEmpty(t, integration.TurnstileSettings.EncryptedSecretKey)

		missingSite := turnstileIntegration("t1", "", "secret")
		require.Error(t, missingSite.Validate(turnstileTestPassphrase))
	})

	t.Run("the secret is encrypted on save and decrypted on load", func(t *testing.T) {
		integration := turnstileIntegration("t1", "0x4AAA", "secret-value")
		require.NoError(t, integration.BeforeSave(turnstileTestPassphrase))
		assert.Empty(t, integration.TurnstileSettings.SecretKey)

		stored, err := json.Marshal(integration)
		require.NoError(t, err)
		assert.NotContains(t, string(stored), "secret-value")

		var loaded Integration
		require.NoError(t, json.Unmarshal(stored, &loaded))
		require.NoError(t, loaded.AfterLoad(turnstileTestPassphrase))
		assert.Equal(t, "secret-value", loaded.TurnstileSettings.SecretKey)
		assert.Equal(t, "0x4AAA", loaded.TurnstileSettings.SiteKey)
	})

	t.Run("save and load without settings do nothing", func(t *testing.T) {
		integration := Integration{ID: "t1", Type: IntegrationTypeTurnstile}
		require.NoError(t, integration.BeforeSave(turnstileTestPassphrase))
		require.NoError(t, integration.AfterLoad(turnstileTestPassphrase))
	})
}

func TestCreateIntegrationRequest_Turnstile(t *testing.T) {
	request := CreateIntegrationRequest{WorkspaceID: "ws", Name: "Turnstile", Type: IntegrationTypeTurnstile}
	err := request.Validate(turnstileTestPassphrase)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "turnstile settings are required")

	request.TurnstileSettings = &TurnstileSettings{SiteKey: "0x4AAA"}
	require.Error(t, request.Validate(turnstileTestPassphrase), "a new integration needs its secret key")

	request.TurnstileSettings = &TurnstileSettings{SiteKey: "0x4AAA", SecretKey: "secret"}
	require.NoError(t, request.Validate(turnstileTestPassphrase))
	assert.Empty(t, request.TurnstileSettings.SecretKey)
	assert.NotEmpty(t, request.TurnstileSettings.EncryptedSecretKey)
}

func TestUpdateIntegrationRequest_Turnstile(t *testing.T) {
	t.Run("an update without the secret key is accepted", func(t *testing.T) {
		request := UpdateIntegrationRequest{WorkspaceID: "ws", IntegrationID: "t1", Name: "Turnstile",
			TurnstileSettings: &TurnstileSettings{SiteKey: "0x4AAA"}}
		require.NoError(t, request.Validate(turnstileTestPassphrase))
		assert.Empty(t, request.TurnstileSettings.EncryptedSecretKey)
	})

	t.Run("a new secret key is encrypted", func(t *testing.T) {
		request := UpdateIntegrationRequest{WorkspaceID: "ws", IntegrationID: "t1", Name: "Turnstile",
			TurnstileSettings: &TurnstileSettings{SiteKey: "0x4AAA", SecretKey: "new"}}
		require.NoError(t, request.Validate(turnstileTestPassphrase))
		assert.Empty(t, request.TurnstileSettings.SecretKey)
		assert.NotEmpty(t, request.TurnstileSettings.EncryptedSecretKey)
	})

	t.Run("an empty site key is refused", func(t *testing.T) {
		request := UpdateIntegrationRequest{WorkspaceID: "ws", IntegrationID: "t1", Name: "Turnstile",
			TurnstileSettings: &TurnstileSettings{}}
		require.Error(t, request.Validate(turnstileTestPassphrase))
	})
}

func TestSetBotProtectionRequest_Validate(t *testing.T) {
	require.Error(t, (&SetBotProtectionRequest{IntegrationID: "t1"}).Validate())

	request := &SetBotProtectionRequest{WorkspaceID: "ws", IntegrationID: " t1 "}
	require.NoError(t, request.Validate())
	assert.Equal(t, "t1", request.IntegrationID)

	off := &SetBotProtectionRequest{WorkspaceID: "ws"}
	require.NoError(t, off.Validate(), "an empty integration switches the protection off")
}

func TestWorkspace_TurnstileSiteKey(t *testing.T) {
	selected := turnstileIntegration("t1", "0x4AAA", "")
	other := Integration{ID: "f1", Name: "Firecrawl", Type: IntegrationTypeFirecrawl, FirecrawlSettings: &FirecrawlSettings{}}
	bare := Integration{ID: "t2", Name: "Bare", Type: IntegrationTypeTurnstile}

	cases := []struct {
		name       string
		selectedID string
		want       string
	}{
		{"protection off", "", ""},
		{"selected integration missing", "gone", ""},
		{"selected integration of another type", "f1", ""},
		{"selected integration without settings", "t2", ""},
		{"selected Turnstile integration", "t1", "0x4AAA"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ws := &Workspace{
				Settings:     WorkspaceSettings{BotProtectionIntegrationID: tc.selectedID},
				Integrations: Integrations{selected, other, bare},
			}
			assert.Equal(t, tc.want, ws.TurnstileSiteKey())
		})
	}

	var nilWorkspace *Workspace
	assert.Empty(t, nilWorkspace.TurnstileSiteKey())
}

func TestSubscribeToListsRequest_BotProtectionFields(t *testing.T) {
	var request SubscribeToListsRequest
	require.NoError(t, json.Unmarshal([]byte(`{
		"workspace_id": "ws",
		"contact": {"email": "a@example.com"},
		"list_ids": ["l1"],
		"honeypot": "filled",
		"bot_protection_token": "token",
		"RemoteIP": "203.0.113.9",
		"remote_ip": "203.0.113.9"
	}`), &request))
	assert.Equal(t, "filled", request.Honeypot)
	assert.Equal(t, "token", request.BotProtectionToken)
	assert.Empty(t, request.RemoteIP, "the client address is never read from the body")
}
