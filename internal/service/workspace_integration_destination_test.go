package service

import (
	"context"
	"strings"
	"testing"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Changing the address of an integration asks for its credential again.
func TestWorkspaceService_UpdateIntegration_StoredCredentialStaysWithItsServer(t *testing.T) {
	const other = "https://other.example"
	senders := []domain.EmailSender{{ID: "s1", Email: "no-reply@example.com", Name: "Acme"}}
	openAI := func(baseURL, key, encrypted string) *domain.LLMProvider {
		return &domain.LLMProvider{Kind: domain.LLMProviderKindOpenAI, OpenAI: &domain.OpenAISettings{
			Model: "m", BaseURL: baseURL, APIKey: key, EncryptedAPIKey: encrypted}}
	}
	sparkPost := func(endpoint, key, encrypted string) domain.EmailProvider {
		return domain.EmailProvider{Kind: domain.EmailProviderKindSparkPost, RateLimitPerMinute: 25, Senders: senders,
			SparkPost: &domain.SparkPostSettings{Endpoint: endpoint, APIKey: key, EncryptedAPIKey: encrypted}}
	}
	smtp := func(host, password, encrypted string) domain.EmailProvider {
		return domain.EmailProvider{Kind: domain.EmailProviderKindSMTP, RateLimitPerMinute: 25, Senders: senders,
			SMTP: &domain.SMTPSettings{Host: host, Port: 587, UseTLS: true, Username: "u", Password: password, EncryptedPassword: encrypted}}
	}

	storedLLM := domain.Integration{ID: "i", Name: "n", Type: domain.IntegrationTypeLLM, LLMProvider: openAI("https://openrouter.ai/api/v1", "", "cipher")}
	storedFirecrawl := domain.Integration{ID: "i", Name: "n", Type: domain.IntegrationTypeFirecrawl, FirecrawlSettings: &domain.FirecrawlSettings{EncryptedAPIKey: "cipher"}}
	storedSparkPost := domain.Integration{ID: "i", Name: "n", Type: domain.IntegrationTypeEmail, EmailProvider: sparkPost("https://api.eu.sparkpost.com", "", "cipher")}
	storedSMTP := domain.Integration{ID: "i", Name: "n", Type: domain.IntegrationTypeEmail, EmailProvider: smtp("smtp.example.com", "", "cipher")}

	cases := []struct {
		name    string
		stored  domain.Integration
		req     domain.UpdateIntegrationRequest
		refused bool
	}{
		{"llm, other server", storedLLM, domain.UpdateIntegrationRequest{LLMProvider: openAI(other, "", "")}, true},
		{"llm, back to the default server", storedLLM, domain.UpdateIntegrationRequest{LLMProvider: openAI("", "", "")}, true},
		{"llm, other server with the stored ciphertext", storedLLM, domain.UpdateIntegrationRequest{LLMProvider: openAI(other, "", "cipher")}, true},
		{"llm, other server with a new key", storedLLM, domain.UpdateIntegrationRequest{LLMProvider: openAI(other, "typed", "")}, false},
		{"llm, same server", storedLLM, domain.UpdateIntegrationRequest{LLMProvider: openAI("https://openrouter.ai/api/v1", "", "")}, false},
		{"firecrawl, other server", storedFirecrawl, domain.UpdateIntegrationRequest{FirecrawlSettings: &domain.FirecrawlSettings{BaseURL: "http://127.0.0.1:8080"}}, true},
		{"firecrawl, same server", storedFirecrawl, domain.UpdateIntegrationRequest{FirecrawlSettings: &domain.FirecrawlSettings{}}, false},
		{"sparkpost, other server", storedSparkPost, domain.UpdateIntegrationRequest{Provider: sparkPost(other, "", "")}, true},
		{"sparkpost, same server", storedSparkPost, domain.UpdateIntegrationRequest{Provider: sparkPost("https://api.eu.sparkpost.com", "", "")}, false},
		{"smtp, other server", storedSMTP, domain.UpdateIntegrationRequest{Provider: smtp("other.example", "", "")}, true},
		{"smtp, other server with a new password", storedSMTP, domain.UpdateIntegrationRequest{Provider: smtp("other.example", "typed", "")}, false},
		{"smtp, same server", storedSMTP, domain.UpdateIntegrationRequest{Provider: smtp("smtp.example.com", "", "")}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newWorkspaceAuditFixture(t)
			ctx, _ := auditContext()
			var saved domain.Integration
			f.auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), "ws1").
				Return(ctx, &domain.User{ID: "o"}, &domain.UserWorkspace{Role: "owner"}, nil)
			f.repo.EXPECT().GetByID(gomock.Any(), "ws1").
				Return(&domain.Workspace{ID: "ws1", Name: "Acme", Integrations: []domain.Integration{tc.stored}}, nil)
			if !tc.refused {
				f.repo.EXPECT().Update(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, w *domain.Workspace) error {
					saved = w.Integrations[0]
					return nil
				})
			}
			tc.req.WorkspaceID, tc.req.IntegrationID, tc.req.Name = "ws1", "i", "n"

			err := f.service.UpdateIntegration(ctx, tc.req)
			if !tc.refused {
				require.NoError(t, err)
				if strings.HasSuffix(tc.name, "same server") {
					assert.Equal(t, "cipher", storedCipher(saved), "the stored credential is kept")
				} else {
					assert.NotContains(t, []string{"", "cipher"}, storedCipher(saved), "the new credential replaces it")
				}
				return
			}
			var validation domain.ValidationError
			require.ErrorAs(t, err, &validation)
			assert.Contains(t, err.Error(), "again")
		})
	}
}

func storedCipher(i domain.Integration) string {
	switch {
	case i.LLMProvider != nil:
		return i.LLMProvider.OpenAI.EncryptedAPIKey
	case i.FirecrawlSettings != nil:
		return i.FirecrawlSettings.EncryptedAPIKey
	case i.EmailProvider.SparkPost != nil:
		return i.EmailProvider.SparkPost.EncryptedAPIKey
	default:
		return i.EmailProvider.SMTP.EncryptedPassword
	}
}

// A stored username sent back encrypted belongs to its server like the password.
func TestPreserveEmailProviderSecrets_EncryptedUsername(t *testing.T) {
	update := func(host string) *domain.SMTPSettings {
		updated := domain.Integration{EmailProvider: domain.EmailProvider{Kind: domain.EmailProviderKindSMTP,
			SMTP: &domain.SMTPSettings{Host: host, UseTLS: true, EncryptedUsername: "cipher", Password: "typed"}}}
		require.NoError(t, preserveEmailProviderSecrets(&updated, &domain.Integration{EmailProvider: domain.EmailProvider{
			Kind: domain.EmailProviderKindSMTP, SMTP: &domain.SMTPSettings{Host: "smtp.example.com", UseTLS: true, EncryptedUsername: "cipher"}}}))
		return updated.EmailProvider.SMTP
	}
	assert.Empty(t, update("other.example").EncryptedUsername)
	assert.Equal(t, "cipher", update("smtp.example.com").EncryptedUsername)
}

// Testing another server asks for its credential.
func TestHydrateEmailProviderCredentials_RefusesAnotherServer(t *testing.T) {
	stored := domain.EmailProvider{
		SMTP:      &domain.SMTPSettings{Host: "smtp.example.com", Port: 587, Username: "u", Password: "stored"},
		SparkPost: &domain.SparkPostSettings{APIKey: "stored"},
	}
	smtp := domain.EmailProvider{SMTP: &domain.SMTPSettings{Host: "other.example", Port: 587, Username: "u"}}
	require.Error(t, hydrateEmailProviderCredentials(&smtp, &stored))
	assert.Empty(t, smtp.SMTP.Password)

	noAuth := domain.EmailProvider{SMTP: &domain.SMTPSettings{Host: "localhost", Port: 1025}}
	require.NoError(t, hydrateEmailProviderCredentials(&noAuth, &stored), "a server without sign-in needs no secret")
	assert.Empty(t, noAuth.SMTP.Password)
	assert.Empty(t, noAuth.SMTP.Username)

	sparkPost := domain.EmailProvider{SparkPost: &domain.SparkPostSettings{Endpoint: "https://other.example"}}
	require.Error(t, hydrateEmailProviderCredentials(&sparkPost, &stored))
	assert.Empty(t, sparkPost.SparkPost.APIKey)
}
