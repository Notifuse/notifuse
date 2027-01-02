package domain

import (
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/base64"
	"regexp"
	"strings"
	"unicode"
)

// WebhookSecretMissing stands for the webhook secret of an integration whose provider signs its
// events and that does not have it yet: its events are refused. An integration created before
// secrets were kept has no secret at all, and its events are accepted unchecked.
const WebhookSecretMissing = "missing"

var snsTopicARN = regexp.MustCompile(`^arn:aws[a-z-]*:sns:[a-z0-9-]+:[0-9]{12}:[A-Za-z0-9_-]{1,256}$`)

// SignsEvents tells whether a provider signs the events it sends.
func (k EmailProviderKind) SignsEvents() bool {
	return k == EmailProviderKindSES || k == EmailProviderKindSendGrid || k == EmailProviderKindMailgun
}

// SetWebhookSecret gives the integration the secret that checks its events. An empty one keeps
// what the integration has.
func (i *Integration) SetWebhookSecret(secret string) error {
	secret = strings.TrimSpace(secret)
	if secret == "" {
		return nil
	}
	if i.Type != IntegrationTypeEmail || !i.EmailProvider.Kind.SignsEvents() {
		return NewValidationError("webhook_secret: only Amazon SES, SendGrid and Mailgun sign their events")
	}
	switch i.EmailProvider.Kind {
	case EmailProviderKindSES:
		if !snsTopicARN.MatchString(secret) {
			return NewValidationError("webhook_secret: expected the ARN of the Amazon SNS topic that delivers the events")
		}
	case EmailProviderKindSendGrid:
		der, err := base64.StdEncoding.DecodeString(secret)
		var key interface{}
		if err == nil {
			key, err = x509.ParsePKIXPublicKey(der)
		}
		if _, ok := key.(*ecdsa.PublicKey); err != nil || !ok {
			return NewValidationError("webhook_secret: expected the public key that SendGrid shows for its signed event webhook")
		}
	case EmailProviderKindMailgun:
		if secret == WebhookSecretMissing || strings.IndexFunc(secret, unicode.IsSpace) >= 0 {
			return NewValidationError("webhook_secret: expected the HTTP webhook signing key of Mailgun")
		}
	}
	i.WebhookSecret = secret
	return nil
}

// RequireWebhookSecret is for a new integration: what it has no secret for is refused from its
// first event. Registering the webhooks finds the secret of Amazon SES and SendGrid, and only the
// owner can give the one of Mailgun.
func (i *Integration) RequireWebhookSecret() error {
	if i.Type != IntegrationTypeEmail || !i.EmailProvider.Kind.SignsEvents() || i.WebhookSecret != "" {
		return nil
	}
	if i.EmailProvider.Kind == EmailProviderKindMailgun {
		return NewValidationError("webhook_secret is required for Mailgun: copy the HTTP webhook signing key from its API security page")
	}
	i.WebhookSecret = WebhookSecretMissing
	return nil
}
