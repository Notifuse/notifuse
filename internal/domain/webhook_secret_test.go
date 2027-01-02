package domain

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testSendGridKey = "MFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAE83T4O/n84iotIvIW4mdBgQ/7dAfSmpqIM8kF9mN1flpVKS3GRqe62gw+2fNNRaINXvVpiglSI8eNEc6wEA3F+g=="
	testTopicARN    = "arn:aws:sns:eu-west-1:123456789012:notifuse-ses-1"
)

func TestSetWebhookSecret(t *testing.T) {
	for name, tt := range map[string]struct {
		kind    EmailProviderKind
		secret  string
		refusal string
	}{
		"topic":                     {EmailProviderKindSES, testTopicARN, ""},
		"topic in China":            {EmailProviderKindSES, "arn:aws-cn:sns:cn-north-1:123456789012:t", ""},
		"topic name alone":          {EmailProviderKindSES, "notifuse-ses-1", "ARN of the Amazon SNS topic"},
		"ARN of something else":     {EmailProviderKindSES, "arn:aws:sqs:eu-west-1:123456789012:q", "ARN of the Amazon SNS topic"},
		"public key":                {EmailProviderKindSendGrid, "  " + testSendGridKey + "\n", ""},
		"API key for a public key":  {EmailProviderKindSendGrid, "SG.key", "public key that SendGrid shows"},
		"base64 that is no key":     {EmailProviderKindSendGrid, "aGVsbG8=", "public key that SendGrid shows"},
		"signing key":               {EmailProviderKindMailgun, "abc123", ""},
		"two words":                 {EmailProviderKindMailgun, "abc 123", "signing key of Mailgun"},
		"what stands for none":      {EmailProviderKindMailgun, WebhookSecretMissing, "signing key of Mailgun"},
		"provider without signing":  {EmailProviderKindPostmark, "abc", "only Amazon SES, SendGrid and Mailgun"},
		"provider that is no email": {"", "abc", "only Amazon SES, SendGrid and Mailgun"},
	} {
		t.Run(name, func(t *testing.T) {
			integration := Integration{Type: IntegrationTypeEmail, EmailProvider: EmailProvider{Kind: tt.kind}, WebhookSecret: "before"}
			err := integration.SetWebhookSecret(tt.secret)
			if tt.refusal == "" {
				require.NoError(t, err)
				assert.NotEqual(t, "before", integration.WebhookSecret)
				assert.NotContains(t, integration.WebhookSecret, "\n")
				return
			}
			var refused ValidationError
			require.ErrorAs(t, err, &refused)
			assert.Contains(t, refused.Message, tt.refusal)
			assert.NotContains(t, refused.Message, tt.secret)
			assert.Equal(t, "before", integration.WebhookSecret)
		})
	}
	integration := Integration{Type: IntegrationTypeEmail, EmailProvider: EmailProvider{Kind: EmailProviderKindPostmark}, WebhookSecret: "before"}
	require.NoError(t, integration.SetWebhookSecret(" "))
	assert.Equal(t, "before", integration.WebhookSecret, "none given, none changed")
}

func TestRequireWebhookSecret(t *testing.T) {
	for kind, want := range map[EmailProviderKind]string{
		EmailProviderKindSES: WebhookSecretMissing, EmailProviderKindSendGrid: WebhookSecretMissing,
		EmailProviderKindPostmark: "", EmailProviderKindSMTP: "",
	} {
		integration := Integration{Type: IntegrationTypeEmail, EmailProvider: EmailProvider{Kind: kind}}
		require.NoError(t, integration.RequireWebhookSecret())
		assert.Equal(t, want, integration.WebhookSecret, kind)
	}
	mailgun := Integration{Type: IntegrationTypeEmail, EmailProvider: EmailProvider{Kind: EmailProviderKindMailgun}}
	var refused ValidationError
	require.ErrorAs(t, mailgun.RequireWebhookSecret(), &refused)
	mailgun.WebhookSecret = "key"
	require.NoError(t, mailgun.RequireWebhookSecret())
	assert.Equal(t, "key", mailgun.WebhookSecret)
	other := Integration{Type: IntegrationTypeLLM}
	require.NoError(t, other.RequireWebhookSecret())
	assert.Empty(t, other.WebhookSecret)
}

func TestWebhookSecretIsStoredEncryptedAndNeverAnswered(t *testing.T) {
	const passphrase = "a passphrase"
	integration := Integration{ID: "i", Type: IntegrationTypeEmail, EmailProvider: EmailProvider{Kind: EmailProviderKindMailgun}, WebhookSecret: "signing-key"}
	require.NoError(t, integration.BeforeSave(passphrase))
	stored, err := json.Marshal(integration)
	require.NoError(t, err)
	assert.NotContains(t, string(stored), "signing-key")
	require.NoError(t, integration.AfterLoad(passphrase))
	assert.Equal(t, "signing-key", integration.WebhookSecret)
	integration.Redact()
	answered, err := json.Marshal(integration)
	require.NoError(t, err)
	assert.NotContains(t, string(answered), "encrypted_webhook_secret")
	assert.Contains(t, string(answered), `"webhook_secret"`, "it is listed as configured")

	missing := Integration{ID: "i", Type: IntegrationTypeEmail, EmailProvider: EmailProvider{Kind: EmailProviderKindSES}}
	require.NoError(t, missing.RequireWebhookSecret())
	require.NoError(t, missing.BeforeSave(passphrase))
	require.NoError(t, missing.AfterLoad(passphrase))
	missing.Redact()
	answered, err = json.Marshal(missing)
	require.NoError(t, err)
	assert.NotContains(t, string(answered), "webhook_secret")
}
