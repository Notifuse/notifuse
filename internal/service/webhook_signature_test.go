package service

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

// The key, the body and the signature that the libraries of SendGrid publish as their example.
const (
	sendGridExampleKey       = "MFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAE83T4O/n84iotIvIW4mdBgQ/7dAfSmpqIM8kF9mN1flpVKS3GRqe62gw+2fNNRaINXvVpiglSI8eNEc6wEA3F+g=="
	sendGridExampleSignature = "MEUCIGHQVtGj+Y3LkG9fLcxf3qfI10QysgDWmMOVmxG0u6ZUAiEAyBiXDWzM+uOe5W0JuG+luQAbPIqHh89M15TluLtEZtM="
	sendGridExampleTimestamp = "1600112502"
	sendGridExampleBody      = `[{"email":"hello@world.com","event":"dropped","reason":"Bounced Address","sg_event_id":"ZHJvcC0xMDk5NDkxOS1MUnpYbF9OSFN0T0doUTRrb2ZTbV9BLTA","sg_message_id":"LRzXl_NHStOGhQ4kofSm_A.filterdrecv-p3mdw1-756b745b58-kmzbl-18-5F5FC76C-9.0","smtp-id":"<LRzXl_NHStOGhQ4kofSm_A@ismtpd0039p1iad1.sendgrid.net>","timestamp":1600112492}]` + "\r\n"
)

func signedIntegration(kind domain.EmailProviderKind, secret string) *domain.Integration {
	return &domain.Integration{Type: domain.IntegrationTypeEmail, EmailProvider: domain.EmailProvider{Kind: kind}, WebhookSecret: secret}
}

// Requirements: SEND-094, SEND-185.
func TestSendGridSignature(t *testing.T) {
	signed := func() http.Header {
		header := http.Header{}
		header.Set(sendGridSignatureHeader, sendGridExampleSignature)
		header.Set(sendGridTimestampHeader, sendGridExampleTimestamp)
		return header
	}
	check := func(secret string, header http.Header, body string) error {
		_, err := newWebhookSignatures(nil).check(context.Background(), signedIntegration(domain.EmailProviderKindSendGrid, secret), header, []byte(body))
		return err
	}
	require.NoError(t, check(sendGridExampleKey, signed(), sendGridExampleBody))

	later := signed()
	later.Set(sendGridTimestampHeader, "1600112503")
	garbled := signed()
	garbled.Set(sendGridSignatureHeader, "not base64!")
	for name, err := range map[string]error{
		"one byte changed":       check(sendGridExampleKey, signed(), strings.Replace(sendGridExampleBody, "hello", "hellO", 1)),
		"final line break lost":  check(sendGridExampleKey, signed(), strings.TrimSpace(sendGridExampleBody)),
		"another timestamp":      check(sendGridExampleKey, later, sendGridExampleBody),
		"no signature":           check(sendGridExampleKey, http.Header{}, sendGridExampleBody),
		"unreadable signature":   check(sendGridExampleKey, garbled, sendGridExampleBody),
		"key that is not base64": check("not base64!", signed(), sendGridExampleBody),
		"key that is not a key":  check("aGVsbG8=", signed(), sendGridExampleBody),
	} {
		assert.ErrorIs(t, err, domain.ErrSendReturnUnsigned, name)
	}
	assert.NoError(t, check("", http.Header{}, sendGridExampleBody), "nothing can be checked without the key")
}

// Requirements: SEND-094, SEND-185.
func TestMailgunSignature(t *testing.T) {
	const key, token, signature = "key-test-signing", "c0ffee-token", "1c09b45962dc7a891aef7f4062563568a3f0613f581cbac3c38636427ca5c879"
	at := time.Unix(1767000000, 0)
	check := func(now time.Time, secret string, signed domain.MailgunSignature) (string, error) {
		signatures := newWebhookSignatures(nil)
		signatures.now = func() time.Time { return now }
		body, err := json.Marshal(domain.MailgunWebhookPayload{Signature: signed})
		require.NoError(t, err)
		return signatures.check(context.Background(), signedIntegration(domain.EmailProviderKindMailgun, secret), nil, body)
	}
	good := domain.MailgunSignature{Timestamp: "1767000000", Token: token, Signature: signature}

	for name, now := range map[string]time.Time{"now": at, "a day later": at.Add(24 * time.Hour), "clock behind": at.Add(-5 * time.Minute)} {
		used, err := check(now, key, good)
		require.NoError(t, err, name)
		assert.Equal(t, token, used, name)
	}
	refused := map[string]func() (string, error){
		"too old":      func() (string, error) { return check(at.Add(24*time.Hour+time.Second), key, good) },
		"too early":    func() (string, error) { return check(at.Add(-5*time.Minute-time.Second), key, good) },
		"another key":  func() (string, error) { return check(at, "key-other", good) },
		"no signature": func() (string, error) { return check(at, key, domain.MailgunSignature{}) },
		"another token": func() (string, error) {
			return check(at, key, domain.MailgunSignature{Timestamp: good.Timestamp, Token: "x", Signature: signature})
		},
		"another timestamp": func() (string, error) {
			return check(at, key, domain.MailgunSignature{Timestamp: "1767000001", Token: token, Signature: signature})
		},
		"not hexadecimal": func() (string, error) {
			return check(at, key, domain.MailgunSignature{Timestamp: good.Timestamp, Token: token, Signature: "zz"})
		},
	}
	for name, call := range refused {
		used, err := call()
		assert.ErrorIs(t, err, domain.ErrSendReturnUnsigned, name)
		assert.Empty(t, used, name)
	}
	used, err := check(at, "", good)
	require.NoError(t, err)
	assert.Empty(t, used, "a token that nothing checked is not registered")
}

// Requirements: SEND-094, SEND-185.
func TestSNSSignature(t *testing.T) {
	const topic, certURL = "arn:aws:sns:eu-west-1:111122223333:notifuse-email-webhooks", "https://sns.eu-west-1.amazonaws.com/cert.pem"
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	template := &x509.Certificate{SerialNumber: big.NewInt(1)}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	require.NoError(t, err)
	certificate := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})

	answer := func(status int, body []byte, failure error) *http.Client {
		return &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			if failure != nil {
				return nil, failure
			}
			return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(string(body))), Header: http.Header{}}, nil
		})}
	}
	message := func(change func(*domain.SESWebhookPayload)) []byte {
		envelope := &domain.SESWebhookPayload{Type: "Notification", MessageID: "m1", TopicARN: topic, Message: "{}",
			Timestamp: "2026-12-29T12:00:00Z", SigningCertURL: certURL}
		signSNS(t, key, envelope, "2")
		if change != nil {
			change(envelope)
		}
		body, err := json.Marshal(envelope)
		require.NoError(t, err)
		return body
	}
	check := func(client *http.Client, body []byte) error {
		_, err := newWebhookSignatures(client).check(context.Background(), signedIntegration(domain.EmailProviderKindSES, topic), nil, body)
		return err
	}
	works := answer(http.StatusOK, certificate, nil)
	require.NoError(t, check(works, message(nil)))

	unreached := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Error("the certificate of a message from another topic is not fetched")
		return nil, errors.New("not reached")
	})}
	for name, err := range map[string]error{
		"changed message": check(works, message(func(e *domain.SESWebhookPayload) { e.Message = "{ }" })),
		"no signature":    check(works, message(func(e *domain.SESWebhookPayload) { e.Signature = "" })),
		"certificate elsewhere": check(works, message(func(e *domain.SESWebhookPayload) {
			e.SigningCertURL = "https://example.com/cert.pem"
		})),
		"same topic name in another account": check(unreached, message(func(e *domain.SESWebhookPayload) {
			e.TopicARN = "arn:aws:sns:eu-west-1:999999999999:notifuse-email-webhooks"
			signSNS(t, key, e, "2")
		})),
		"not an SNS message": check(unreached, []byte("hello")),
	} {
		assert.ErrorIs(t, err, domain.ErrSendReturnUnsigned, name)
	}
	for name, client := range map[string]*http.Client{
		"AWS cannot be reached": answer(0, nil, errors.New("no route")),
		"AWS fails":             answer(http.StatusBadGateway, nil, nil),
		"AWS answers something": answer(http.StatusOK, []byte("<html>"), nil),
	} {
		err := check(client, message(nil))
		assert.ErrorIs(t, err, domain.ErrSendReturnRetry, name)
		assert.NotErrorIs(t, err, domain.ErrSendReturnUnsigned, name)
	}
}

// Requirements: SEND-148.
func TestProvidersThatSignNothingAreAccepted(t *testing.T) {
	for _, kind := range []domain.EmailProviderKind{domain.EmailProviderKindPostmark, domain.EmailProviderKindMailjet,
		domain.EmailProviderKindSparkPost, domain.EmailProviderKindSMTP} {
		_, err := newWebhookSignatures(nil).check(context.Background(), signedIntegration(kind, base64.StdEncoding.EncodeToString([]byte("unused"))), nil, []byte("{}"))
		assert.NoError(t, err, kind)
	}
}

// Requirements: SEND-094.
func TestEventsAreRefusedUntilANewIntegrationHasItsSecret(t *testing.T) {
	for _, kind := range []domain.EmailProviderKind{domain.EmailProviderKindSES, domain.EmailProviderKindSendGrid, domain.EmailProviderKindMailgun} {
		body := []byte(`{"signature":{"token":"t"}}`)
		_, err := newWebhookSignatures(nil).check(context.Background(), signedIntegration(kind, domain.WebhookSecretMissing), http.Header{}, body)
		assert.ErrorIs(t, err, domain.ErrSendReturnUnsigned, kind)
		_, err = newWebhookSignatures(nil).check(context.Background(), signedIntegration(kind, ""), http.Header{}, body)
		assert.NoError(t, err, "%s: created before secrets were kept", kind)
	}
}
