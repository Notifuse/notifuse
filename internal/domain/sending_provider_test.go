package domain

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func chainWorkspace() *Workspace {
	email := func(id string, kind EmailProviderKind) Integration {
		return Integration{ID: id, Name: id, Type: IntegrationTypeEmail, EmailProvider: EmailProvider{Kind: kind}}
	}
	return &Workspace{Integrations: Integrations{
		email("ses", EmailProviderKindSES), email("smtp", EmailProviderKindSMTP), email("postmark", EmailProviderKindPostmark),
		email("mailjet", EmailProviderKindMailjet), email("sparkpost", EmailProviderKindSparkPost), email("empty", ""),
		{ID: "llm", Name: "llm", Type: IntegrationTypeLLM},
	}}
}

// Requirements: SEND-035.
func TestSendChainKeepsTheIntegrationsThatCanSend(t *testing.T) {
	tests := []struct {
		name      string
		primary   string
		fallbacks []string
		role      SendRole
		want      []string
	}{
		{"primary alone", "ses", nil, SendRoleTransactional, []string{"ses"}},
		{"in order", "smtp", []string{"postmark", "ses"}, SendRoleTransactional, []string{"smtp", "postmark", "ses"}},
		{"retired", "smtp", []string{"mailjet", "sparkpost", "ses"}, SendRoleTransactional, []string{"smtp", "ses"}},
		{"twice the same", "ses", []string{"ses", "smtp", "smtp"}, SendRoleTransactional, []string{"ses", "smtp"}},
		{"unknown, not an email one, not configured", "ses", []string{"gone", "llm", "empty", "smtp"}, SendRoleTransactional, []string{"ses", "smtp"}},
		{"primary that cannot send", "mailjet", []string{"ses"}, SendRoleMarketing, []string{"ses"}},
		{"no primary", "", []string{"ses"}, SendRoleTransactional, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			workspace := chainWorkspace()
			// The other role is set to something else, which must not matter.
			workspace.Settings.TransactionalEmailProviderID, workspace.Settings.MarketingEmailProviderID = "empty", "empty"
			if tt.role == SendRoleMarketing {
				workspace.Settings.MarketingEmailProviderID, workspace.Settings.MarketingFallbackIDs = tt.primary, tt.fallbacks
			} else {
				workspace.Settings.TransactionalEmailProviderID, workspace.Settings.TransactionalFallbackIDs = tt.primary, tt.fallbacks
			}
			var ids []string
			for _, integration := range workspace.SendChain(tt.role) {
				ids = append(ids, integration.ID)
			}
			assert.Equal(t, tt.want, ids)
		})
	}
}

func TestNoChainCause(t *testing.T) {
	workspace := chainWorkspace()
	for primary, want := range map[string]NotSentCause{
		"": NotSentCauseIntegrationDeleted, "gone": NotSentCauseIntegrationDeleted, "empty": NotSentCauseIntegrationDeleted,
		"mailjet": NotSentCauseProviderRetired, "sparkpost": NotSentCauseProviderRetired,
	} {
		workspace.Settings.TransactionalEmailProviderID, workspace.Settings.MarketingEmailProviderID = primary, "smtp"
		assert.Equal(t, want, workspace.NoChainCause(SendRoleTransactional), primary)
		workspace.Settings.TransactionalEmailProviderID, workspace.Settings.MarketingEmailProviderID = "smtp", primary
		assert.Equal(t, want, workspace.NoChainCause(SendRoleMarketing), primary)
	}
}

// Requirements: SEND-098.
func TestSendChainUses(t *testing.T) {
	workspace := chainWorkspace()
	workspace.Settings.TransactionalEmailProviderID, workspace.Settings.MarketingEmailProviderID = "smtp", "ses"
	for _, id := range []string{"smtp", "ses", "mailjet"} {
		assert.False(t, workspace.SendChainUses(id), "a chain of one integration is broken as before")
	}
	workspace.Settings.MarketingFallbackIDs = []string{"mailjet"}
	assert.True(t, workspace.SendChainUses("ses"))
	assert.True(t, workspace.SendChainUses("mailjet"))
	assert.False(t, workspace.SendChainUses("smtp"))
	workspace.Settings.MarketingFallbackIDs, workspace.Settings.TransactionalFallbackIDs = nil, []string{"ses"}
	assert.True(t, workspace.SendChainUses("smtp"))
}

func TestSendRate(t *testing.T) {
	for perMinute, want := range map[int]int64{0: 1, 1: 16, 25: 416, 60: 1000, 12_000: 200_000} {
		integration := Integration{EmailProvider: EmailProvider{RateLimitPerMinute: perMinute}}
		assert.Equal(t, want, integration.SendRate(), "%d a minute", perMinute)
	}
}

func TestIntegrationWithoutSendingBlockIsInUse(t *testing.T) {
	var integration Integration
	require.NoError(t, json.Unmarshal([]byte(`{"id":"ses"}`), &integration))
	assert.Equal(t, IntegrationSending{}, integration.SendingSettings())
	written, err := json.Marshal(integration)
	require.NoError(t, err)
	assert.NotContains(t, string(written), "sending")

	require.NoError(t, json.Unmarshal([]byte(`{"id":"ses","sending":{"disabled":true,"cap_24h":5,"cap_month":9}}`), &integration))
	assert.Equal(t, IntegrationSending{Disabled: true, Cap24h: 5, CapMonth: 9}, integration.SendingSettings())
}

func TestWebhookSecretIsStoredEncryptedAndNeverServed(t *testing.T) {
	integration := Integration{ID: "a", Name: "A", Type: IntegrationTypeEmail, WebhookSecret: "signing-secret"}
	require.NoError(t, integration.BeforeSave("passphrase"))
	assert.Empty(t, integration.WebhookSecret)
	stored, err := json.Marshal(integration)
	require.NoError(t, err)
	assert.Contains(t, string(stored), `"encrypted_webhook_secret"`)
	assert.NotContains(t, string(stored), "signing-secret")

	var loaded Integration
	require.NoError(t, json.Unmarshal(stored, &loaded))
	require.NoError(t, loaded.AfterLoad("passphrase"))
	assert.Equal(t, "signing-secret", loaded.WebhookSecret)
	require.Error(t, (&Integration{Type: IntegrationTypeEmail, EncryptedWebhookSecret: loaded.EncryptedWebhookSecret}).AfterLoad("another"))

	encrypted := loaded.EncryptedWebhookSecret
	loaded.Redact()
	served, err := json.Marshal(loaded)
	require.NoError(t, err)
	assert.NotContains(t, string(served), "signing-secret")
	assert.NotContains(t, string(served), encrypted)
	assert.Empty(t, loaded.CredentialHints, "not even its last characters")
	assert.Contains(t, string(served), "webhook_secret", "its owner can tell that it is set")
	assert.Empty(t, loaded.WebhookSecret)
}
