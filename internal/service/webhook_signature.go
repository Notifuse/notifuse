package service

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/hmac"
	"crypto/rsa"
	"crypto/sha1" //nolint:gosec // SNS SignatureVersion 1 mandates SHA-1; v2 (SHA-256) also supported.
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service/sending/decision"
)

const (
	sendGridSignatureHeader = "X-Twilio-Email-Event-Webhook-Signature"
	sendGridTimestampHeader = "X-Twilio-Email-Event-Webhook-Timestamp"

	// maxMailgunSignatureAge covers the 8 hours during which Mailgun sends an event again.
	maxMailgunSignatureAge = 24 * time.Hour
	// maxMailgunSignatureLead is how far the clock of Mailgun may be ahead.
	maxMailgunSignatureLead = 5 * time.Minute
)

// webhookSignatures checks that a delivery comes from the provider of an integration.
type webhookSignatures struct {
	sns snsVerifier
	now func() time.Time
}

func newWebhookSignatures(client *http.Client) *webhookSignatures {
	return &webhookSignatures{sns: snsVerifier{httpClient: client}, now: time.Now}
}

// check returns the token that signed the delivery, for a provider whose signature covers a token
// and not the body. It returns domain.ErrSendReturnUnsigned when the signature is missing or
// wrong, and domain.ErrSendReturnRetry when nothing could be told. Neither error holds anything
// of the delivery.
func (s *webhookSignatures) check(ctx context.Context, integration *domain.Integration, header http.Header, body []byte) (string, error) {
	secret := integration.WebhookSecret
	event := decision.ProviderEventCheck{
		HasSecret: secret != "",
		// Every integration does until its owner can give a secret.
		PredatesSigning: true,
	}
	var token string
	var err error
	switch integration.EmailProvider.Kind {
	case domain.EmailProviderKindSendGrid:
		event.ProviderSigns = true
		if event.HasSecret {
			err = checkSendGridSignature(secret, header, body)
		}
	case domain.EmailProviderKindMailgun:
		event.ProviderSigns = true
		if event.HasSecret {
			var payload struct {
				Signature domain.MailgunSignature `json:"signature"`
			}
			if json.Unmarshal(body, &payload) != nil {
				err = errors.New("the body holds no signature")
				break
			}
			token = payload.Signature.Token
			err = checkMailgunSignature(secret, payload.Signature, s.now())
		}
	case domain.EmailProviderKindSES:
		event.ProviderSigns = true
		if event.HasSecret {
			err = s.checkSNS(ctx, secret, body)
		}
	}
	var certificate *snsCertificateError
	if errors.As(err, &certificate) {
		return "", fmt.Errorf("the certificate of AWS could not be read: %w", domain.ErrSendReturnRetry)
	}
	event.ValidSignature = err == nil
	if !decision.AcceptsProviderEvent(event) {
		return "", domain.ErrSendReturnUnsigned
	}
	return token, nil
}

// checkSendGridSignature checks the signature of the timestamp followed by the raw body.
func checkSendGridSignature(publicKey string, header http.Header, body []byte) error {
	der, err := base64.StdEncoding.DecodeString(strings.TrimSpace(publicKey))
	if err != nil {
		return errors.New("the public key is not base64")
	}
	parsed, err := x509.ParsePKIXPublicKey(der)
	if err != nil {
		return errors.New("the public key cannot be read")
	}
	key, ok := parsed.(*ecdsa.PublicKey)
	if !ok {
		return errors.New("the public key is not an ECDSA key")
	}
	signature, err := base64.StdEncoding.DecodeString(header.Get(sendGridSignatureHeader))
	if err != nil {
		return errors.New("the signature is not base64")
	}
	digest := sha256.New()
	_, _ = io.WriteString(digest, header.Get(sendGridTimestampHeader))
	_, _ = digest.Write(body)
	if !ecdsa.VerifyASN1(key, digest.Sum(nil), signature) {
		return errors.New("the signature is wrong")
	}
	return nil
}

// checkMailgunSignature checks the signature of the timestamp followed by the token. It says
// nothing of the rest of the delivery: the token must then be used once.
func checkMailgunSignature(signingKey string, signed domain.MailgunSignature, now time.Time) error {
	if signed.Token == "" {
		return errors.New("the token is missing")
	}
	signature, err := hex.DecodeString(signed.Signature)
	if err != nil {
		return errors.New("the signature is not hexadecimal")
	}
	mac := hmac.New(sha256.New, []byte(signingKey))
	_, _ = io.WriteString(mac, signed.Timestamp+signed.Token)
	if !hmac.Equal(mac.Sum(nil), signature) {
		return errors.New("the signature is wrong")
	}
	seconds, err := strconv.ParseInt(signed.Timestamp, 10, 64)
	if err != nil {
		return errors.New("the timestamp is not a number")
	}
	at := time.Unix(seconds, 0)
	if at.Before(now.Add(-maxMailgunSignatureAge)) || at.After(now.Add(maxMailgunSignatureLead)) {
		return errors.New("the signature is too old, or not valid yet")
	}
	return nil
}

// checkSNS checks the topic before the signature, whose certificate has to be fetched. Anyone can
// create a topic with the same name in another account, so the whole ARN counts.
func (s *webhookSignatures) checkSNS(ctx context.Context, topicARN string, body []byte) error {
	var envelope domain.SESWebhookPayload
	if json.Unmarshal(body, &envelope) != nil {
		return errors.New("the body is not an SNS message")
	}
	if envelope.TopicARN != topicARN {
		return errors.New("the message comes from another topic")
	}
	ctx, cancel := context.WithTimeout(ctx, sesInboundFetchTimeout)
	defer cancel()
	return s.sns.verifySNSSignature(ctx, &envelope)
}

// snsVerifier checks the signature of SNS messages.
type snsVerifier struct {
	httpClient *http.Client // SSRF-safe
	certCache  sync.Map     // SigningCertURL -> *rsa.PublicKey
}

// snsCertificateError is a certificate that could not be read: it says nothing of the signature.
type snsCertificateError struct{ err error }

func (e *snsCertificateError) Error() string { return e.err.Error() }
func (e *snsCertificateError) Unwrap() error { return e.err }

// snsHostRe matches a legitimate Amazon SNS host for SigningCertURL / SubscribeURL, so a
// forged message can't point us at an arbitrary host (defence in depth alongside the
// SSRF-safe HTTP client and the signature check).
var snsHostRe = regexp.MustCompile(`^sns\.[a-z0-9-]+\.amazonaws\.com(\.cn)?$`)

// verifySNSSignature validates the SNS RSA signature over the canonical string-to-sign.
func (p *snsVerifier) verifySNSSignature(ctx context.Context, env *domain.SESWebhookPayload) error {
	sts, err := snsStringToSign(env)
	if err != nil {
		return err
	}
	sig, err := base64.StdEncoding.DecodeString(env.Signature)
	if err != nil {
		return fmt.Errorf("invalid signature encoding: %w", err)
	}
	pub, err := p.signingKey(ctx, env.SigningCertURL)
	if err != nil {
		return err
	}

	switch env.SignatureVersion {
	case "1":
		sum := sha1.Sum([]byte(sts)) //nolint:gosec // AWS SNS v1 mandates SHA-1.
		err = rsa.VerifyPKCS1v15(pub, crypto.SHA1, sum[:], sig)
	case "2":
		sum := sha256.Sum256([]byte(sts))
		err = rsa.VerifyPKCS1v15(pub, crypto.SHA256, sum[:], sig)
	default:
		return fmt.Errorf("unsupported SNS signature version %q", env.SignatureVersion)
	}
	if err != nil {
		return fmt.Errorf("SNS signature verification failed: %w", err)
	}
	return nil
}

// snsStringToSign builds the canonical string AWS signs: each included field as
// "Name\nValue\n", in AWS's fixed key order (which differs for control vs notification).
func snsStringToSign(env *domain.SESWebhookPayload) (string, error) {
	var keys []string
	switch env.Type {
	case "Notification":
		keys = []string{"Message", "MessageId", "Subject", "Timestamp", "TopicArn", "Type"}
	case "SubscriptionConfirmation", "UnsubscribeConfirmation":
		keys = []string{"Message", "MessageId", "SubscribeURL", "Timestamp", "Token", "TopicArn", "Type"}
	default:
		return "", fmt.Errorf("unsupported SNS message type %q", env.Type)
	}
	values := map[string]string{
		"Message":      env.Message,
		"MessageId":    env.MessageID,
		"Subject":      env.Subject,
		"SubscribeURL": env.SubscribeURL,
		"Timestamp":    env.Timestamp,
		"Token":        env.Token,
		"TopicArn":     env.TopicARN,
		"Type":         env.Type,
	}
	var b strings.Builder
	for _, k := range keys {
		v := values[k]
		// Subject is only part of the signed string when present in the message.
		if k == "Subject" && v == "" {
			continue
		}
		b.WriteString(k)
		b.WriteByte('\n')
		b.WriteString(v)
		b.WriteByte('\n')
	}
	return b.String(), nil
}

// signingKey fetches (and caches) the RSA public key from the SNS signing certificate,
// validating the URL is a genuine AWS SNS host first.
func (p *snsVerifier) signingKey(ctx context.Context, certURL string) (*rsa.PublicKey, error) {
	if v, ok := p.certCache.Load(certURL); ok {
		return v.(*rsa.PublicKey), nil
	}
	if err := validateSNSURL(certURL); err != nil {
		return nil, fmt.Errorf("signing cert: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, certURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := p.httpClient.Do(req)
	if err != nil {
		return nil, &snsCertificateError{err: fmt.Errorf("fetch signing cert: %w", err)}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, &snsCertificateError{err: fmt.Errorf("signing cert fetch returned status %d", resp.StatusCode)}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, &snsCertificateError{err: fmt.Errorf("read signing cert: %w", err)}
	}
	block, _ := pem.Decode(body)
	if block == nil {
		return nil, &snsCertificateError{err: fmt.Errorf("signing cert is not valid PEM")}
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, &snsCertificateError{err: fmt.Errorf("parse signing cert: %w", err)}
	}
	pub, ok := cert.PublicKey.(*rsa.PublicKey)
	if !ok {
		return nil, &snsCertificateError{err: fmt.Errorf("signing cert public key is not RSA")}
	}
	p.certCache.Store(certURL, pub)
	return pub, nil
}

// validateSNSURL ensures the URL is https and a genuine AWS SNS host.
func validateSNSURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("invalid URL: %w", err)
	}
	if u.Scheme != "https" || !snsHostRe.MatchString(u.Host) {
		return fmt.Errorf("URL is not a valid AWS SNS host: %q", raw)
	}
	return nil
}
