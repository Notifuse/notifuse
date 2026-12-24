package domain

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// integrationWithEverySlot is an integration whose every settings block exists, with value in
// each encrypted credential.
func integrationWithEverySlot(value string) *Integration {
	i := &Integration{
		ID: "int-1", Name: "Every block", Type: IntegrationTypeEmail,
		EmailProvider: EmailProvider{
			SES: &AmazonSESSettings{}, SMTP: &SMTPSettings{}, SparkPost: &SparkPostSettings{}, Postmark: &PostmarkSettings{},
			Mailgun: &MailgunSettings{}, Mailjet: &MailjetSettings{}, SendGrid: &SendGridSettings{},
		},
		SupabaseSettings:  &SupabaseIntegrationSettings{},
		LLMProvider:       &LLMProvider{Anthropic: &AnthropicSettings{}, OpenAI: &OpenAISettings{}, Gemini: &GeminiSettings{}},
		FirecrawlSettings: &FirecrawlSettings{},
		TurnstileSettings: &TurnstileSettings{},
	}
	for _, slot := range credentialSlots(i, "") {
		slot.encrypted.SetString(value)
	}
	return i
}

func updateRequestFrom(i *Integration) *UpdateIntegrationRequest {
	return &UpdateIntegrationRequest{WorkspaceID: "ws", IntegrationID: i.ID, Name: i.Name, Provider: i.EmailProvider,
		SupabaseSettings: i.SupabaseSettings, LLMProvider: i.LLMProvider, FirecrawlSettings: i.FirecrawlSettings,
		TurnstileSettings: i.TurnstileSettings}
}

// A credential the slots miss would be accepted encrypted from any caller, and served.
func TestCredentialSlots_CoverEveryStoredCredential(t *testing.T) {
	_, stored := EncryptedFieldPaths()
	var paths []string
	for _, slot := range credentialSlots(integrationWithEverySlot(""), "") {
		paths = append(paths, "[]."+slot.path)
		assert.True(t, slot.plain.IsValid() && slot.plain.Kind() == reflect.String,
			"%s has no field holding the credential in clear", slot.path)
	}
	assert.ElementsMatch(t, stored, paths)
}

func TestCreateIntegrationRequest_RefusesEveryEncryptedCredential(t *testing.T) {
	for _, slot := range integrationSlotPaths() {
		t.Run(slot, func(t *testing.T) {
			i := integrationWithEverySlot("")
			setSlot(t, i, slot, "copied")
			req := &CreateIntegrationRequest{WorkspaceID: "ws", Name: "Copy", Type: IntegrationTypeEmail,
				Provider: i.EmailProvider, SupabaseSettings: i.SupabaseSettings, LLMProvider: i.LLMProvider,
				FirecrawlSettings: i.FirecrawlSettings, TurnstileSettings: i.TurnstileSettings}

			var refused ValidationError
			require.ErrorAs(t, req.Validate("passphrase"), &refused)
			assert.Contains(t, refused.Message, slot+" is not accepted")
		})
	}
}

func TestUpdateIntegrationRequest_CheckSentCiphertexts(t *testing.T) {
	for _, path := range integrationSlotPaths() {
		t.Run(path, func(t *testing.T) {
			sent := integrationWithEverySlot("")
			setSlot(t, sent, path, "copied")
			var refused ValidationError
			require.ErrorAs(t, updateRequestFrom(sent).CheckSentCiphertexts(integrationWithEverySlot("stored")), &refused)
			assert.Contains(t, refused.Message, path+" is not accepted")
			assert.Error(t, updateRequestFrom(sent).CheckSentCiphertexts(&Integration{}), "nothing is stored there")

			setSlot(t, sent, path, "stored")
			assert.NoError(t, updateRequestFrom(sent).CheckSentCiphertexts(integrationWithEverySlot("stored")),
				"a client sending back what is stored changes nothing")
		})
	}

	t.Run("a value stored in another field is refused", func(t *testing.T) {
		stored := &Integration{EmailProvider: EmailProvider{SMTP: &SMTPSettings{EncryptedPassword: "stored-password"}}}
		req := &UpdateIntegrationRequest{Provider: EmailProvider{SMTP: &SMTPSettings{EncryptedUsername: "stored-password"}}}
		assert.Error(t, req.CheckSentCiphertexts(stored), "the username is shown: it would show the password")
	})

	t.Run("next to the credential in clear, it is dropped", func(t *testing.T) {
		req := &UpdateIntegrationRequest{Provider: EmailProvider{SMTP: &SMTPSettings{
			Username: "postmaster", EncryptedUsername: "copied"}}}
		require.NoError(t, req.CheckSentCiphertexts(&Integration{}))
		assert.Equal(t, "postmaster", req.Provider.SMTP.Username)
		assert.Empty(t, req.Provider.SMTP.EncryptedUsername)
	})
}

func TestFileManagerSettings_CheckSentCiphertext(t *testing.T) {
	stored := FileManagerSettings{EncryptedSecretKey: "stored"}
	assert.Error(t, (&FileManagerSettings{EncryptedSecretKey: "copied"}).CheckSentCiphertext(stored))
	assert.Error(t, (&FileManagerSettings{EncryptedSecretKey: "copied"}).CheckSentCiphertext(FileManagerSettings{}))
	assert.NoError(t, (&FileManagerSettings{EncryptedSecretKey: "stored"}).CheckSentCiphertext(stored))
	assert.NoError(t, (&FileManagerSettings{}).CheckSentCiphertext(stored))
}

// Every credential is served as a name only. The SMTP username is the exception: it is shown.
func TestIntegrationRedact_NamesEveryConfiguredCredential(t *testing.T) {
	i := integrationWithEverySlot("SENTINEL-ciphertext")
	slots := len(credentialSlots(i, ""))
	i.Redact()

	out, err := json.Marshal(i)
	require.NoError(t, err)
	assert.NotContains(t, string(out), "SENTINEL-ciphertext")
	assert.NotContains(t, string(out), "encrypted_")
	assert.Len(t, i.ConfiguredCredentials, slots-1, "every credential but the SMTP username has a name")

	empty := integrationWithEverySlot("")
	empty.Redact()
	assert.Empty(t, empty.ConfiguredCredentials)
}

func TestIntegrationBeforeSave_DropsConfiguredCredentials(t *testing.T) {
	i := &Integration{Type: IntegrationTypeFirecrawl, ConfiguredCredentials: []string{"firecrawl.api_key"}}
	require.NoError(t, i.BeforeSave("passphrase"))
	assert.Nil(t, i.ConfiguredCredentials, "computed on read, never stored")
}

func requestSlots(i *Integration) []credentialSlot {
	return integrationCredentialSlots(&i.EmailProvider, i.SupabaseSettings, i.LLMProvider, i.FirecrawlSettings, i.TurnstileSettings)
}

func integrationSlotPaths() []string {
	var paths []string
	for _, slot := range requestSlots(integrationWithEverySlot("")) {
		paths = append(paths, slot.path)
	}
	return paths
}

func setSlot(t *testing.T, i *Integration, path, value string) {
	t.Helper()
	require.True(t, strings.Contains(path, "encrypted_"))
	for _, slot := range requestSlots(i) {
		if slot.path == path {
			slot.encrypted.SetString(value)
			return
		}
	}
	t.Fatalf("no credential at %s", path)
}
