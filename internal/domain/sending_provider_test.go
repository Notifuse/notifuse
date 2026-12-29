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
		email("ses", EmailProviderKindSES), email("smtp", EmailProviderKindSMTP), email("mailjet", EmailProviderKindMailjet), email("empty", ""),
		{ID: "llm", Name: "llm", Type: IntegrationTypeLLM},
	}}
}

func TestSendChainKeepsTheIntegrationsThatCanSend(t *testing.T) {
	tests := []struct {
		name      string
		primary   string
		fallbacks []string
		role      SendRole
		want      []string
	}{
		{"primary alone", "ses", nil, SendRoleTransactional, []string{"ses"}},
		{"in order", "smtp", []string{"mailjet", "ses"}, SendRoleTransactional, []string{"smtp", "mailjet", "ses"}},
		{"only transactional", "smtp", []string{"mailjet", "ses"}, SendRoleMarketing, []string{"smtp", "ses"}},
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
