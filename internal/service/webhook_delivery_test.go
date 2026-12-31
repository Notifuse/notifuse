package service

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	"github.com/Notifuse/notifuse/pkg/logger"
)

type deliveryFixture struct {
	service  *InboundWebhookEventService
	returns  *mocks.MockSendReturns
	history  *mocks.MockMessageHistoryRepository
	received []domain.SendDelivery
}

// newDeliveryFixture returns a service that gives the deliveries of an integration to the engine.
func newDeliveryFixture(t *testing.T, kind domain.EmailProviderKind, secret string) *deliveryFixture {
	ctrl := gomock.NewController(t)
	workspaces := mocks.NewMockWorkspaceRepository(ctrl)
	workspaces.EXPECT().GetByID(gomock.Any(), "ws").Return(&domain.Workspace{ID: "ws", Integrations: domain.Integrations{
		{ID: "int", Type: domain.IntegrationTypeEmail, EmailProvider: domain.EmailProvider{Kind: kind}, WebhookSecret: secret},
	}}, nil).AnyTimes()
	f := &deliveryFixture{returns: mocks.NewMockSendReturns(ctrl), history: mocks.NewMockMessageHistoryRepository(ctrl)}
	f.service = NewInboundWebhookEventService(mocks.NewMockInboundWebhookEventRepository(ctrl), nil, logger.NewLoggerWithLevel("disabled"),
		workspaces, f.history, nil, nil, nil)
	f.service.SetReturns(f.returns, time.Minute)
	return f
}

func (f *deliveryFixture) expect(answer error) {
	f.returns.EXPECT().Receive(gomock.Any(), gomock.Any()).DoAndReturn(func(ctx context.Context, delivery domain.SendDelivery) error {
		if _, bounded := ctx.Deadline(); !bounded {
			return errors.New("the delivery has no budget")
		}
		f.received = append(f.received, delivery)
		return answer
	})
}

func (f *deliveryFixture) receive(body string) error {
	return f.service.ReceiveWebhook(context.Background(), "ws", "int", http.Header{}, []byte(body))
}

// Requirements: SEND-148.
func TestDeliveryOfEachProviderReachesTheEngine(t *testing.T) {
	at := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	unix := strconv.FormatInt(at.Unix(), 10)
	ses := func(event string) string {
		return `{"Type":"Notification","MessageId":"sns-1","TopicArn":"arn","Message":` + strconv.Quote(event) + `}`
	}
	tests := []struct {
		name     string
		provider domain.EmailProviderKind
		body     string
		want     domain.SendReturn
	}{
		{"SES", domain.EmailProviderKindSES,
			ses(`{"eventType":"Bounce","bounce":{"bounceType":"Permanent","bounceSubType":"General","timestamp":"2026-12-29T12:00:00Z","bouncedRecipients":[{"emailAddress":"ada@example.test","diagnosticCode":"550 unknown"}]},"mail":{"messageId":"ses-1","tags":{"notifuse_message_id":["m1"]}}}`),
			domain.SendReturn{Kind: domain.SendReturnKindHardBounce, At: at, Detail: "Permanent General 550 unknown", ProviderMessageID: "ses-1", SMTPMessageID: "ses-1", Source: domain.WebhookSourceSES}},
		{"SES without a date", domain.EmailProviderKindSES,
			ses(`{"eventType":"Delivery","delivery":{"recipients":["ada@example.test"]},"mail":{"messageId":"ses-1","tags":{"notifuse_message_id":["m1"]}}}`),
			domain.SendReturn{Kind: domain.SendReturnKindDelivered, ProviderMessageID: "ses-1", SMTPMessageID: "ses-1", Source: domain.WebhookSourceSES}},
		{"Postmark", domain.EmailProviderKindPostmark,
			`{"RecordType":"SpamComplaint","ID":7,"MessageID":"pm-1","Email":"ada@example.test","Type":"SpamComplaint","ComplainedAt":"2026-12-29T12:00:00Z","Metadata":{"notifuse_message_id":"m1"}}`,
			domain.SendReturn{Kind: domain.SendReturnKindComplaint, At: at, Detail: "SpamComplaint", ProviderMessageID: "pm-1", Source: domain.WebhookSourcePostmark}},
		{"Postmark without a date", domain.EmailProviderKindPostmark,
			`{"RecordType":"Delivery","MessageID":"pm-1","Recipient":"ada@example.test","Metadata":{"notifuse_message_id":"m1"}}`,
			domain.SendReturn{Kind: domain.SendReturnKindDelivered, ProviderMessageID: "pm-1", Source: domain.WebhookSourcePostmark}},
		{"Mailgun", domain.EmailProviderKindMailgun,
			`{"event-data":{"event":"delivered","id":"mg-e","timestamp":` + unix + `,"recipient":"ada@example.test","message":{"headers":{"message-id":"mg-1"}},"user-variables":{"notifuse_message_id":"m1"}}}`,
			domain.SendReturn{Kind: domain.SendReturnKindDelivered, At: at, ProviderMessageID: "mg-1", Source: domain.WebhookSourceMailgun}},
		{"SparkPost without a date", domain.EmailProviderKindSparkPost,
			`[{"msys":{"message_event":{"type":"delivery","event_id":"sp-e","message_id":"sp-1","rcpt_to":"ada@example.test","rcpt_meta":{"notifuse_message_id":"m1"}}}}]`,
			domain.SendReturn{Kind: domain.SendReturnKindDelivered, ProviderMessageID: "sp-1", Source: domain.WebhookSourceSparkPost}},
		{"Mailjet", domain.EmailProviderKindMailjet,
			`{"event":"unsub","time":` + unix + `,"MessageID":42,"email":"ada@example.test","CustomID":"m1"}`,
			domain.SendReturn{Kind: domain.SendReturnKindUnsubscribe, At: at, ProviderMessageID: "42", Source: domain.WebhookSourceMailjet}},
		{"SendGrid", domain.EmailProviderKindSendGrid,
			`[{"event":"bounce","type":"blocked","email":"ada@example.test","timestamp":` + unix + `,"sg_event_id":"sg-e","sg_message_id":"sg-1","notifuse_message_id":"m1","reason":"spam\u0000 content","bounce_classification":"Content"}]`,
			domain.SendReturn{Kind: domain.SendReturnKindOtherBounce, At: at, Detail: "blocked Content spam content", ProviderMessageID: "sg-1", Source: domain.WebhookSourceSendGrid}},
		{"SMTP without a date", domain.EmailProviderKindSMTP,
			`{"event":"delivered","message_id":"m1","recipient":"ada@example.test"}`,
			domain.SendReturn{Kind: domain.SendReturnKindDelivered, Source: domain.WebhookSourceSMTP}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newDeliveryFixture(t, tt.provider, "")
			f.expect(nil)
			require.NoError(t, f.receive(tt.body))
			delivery := f.received[0]
			require.Len(t, delivery.Events, 1)
			got := delivery.Events[0]
			assert.NotEmpty(t, got.EventID)
			assert.True(t, tt.want.At.Equal(got.At), "%s is not %s", got.At, tt.want.At)
			tt.want.EventID, tt.want.At = got.EventID, got.At
			tt.want.IntegrationID, tt.want.MessageID, tt.want.Address = "int", "m1", "ada@example.test"
			assert.Equal(t, tt.want, got)
			assert.Equal(t, []any{"ws", "int", tt.provider}, []any{delivery.WorkspaceID, delivery.IntegrationID, delivery.Provider})
		})
	}
}

// Requirements: SEND-028.
func TestUnreadableEventKeepsTheOthersOfItsDelivery(t *testing.T) {
	sendGrid := func(kind, id string) string {
		return `{"event":"` + kind + `","email":"ada@example.test","timestamp":1767009600,"sg_event_id":"` + id + `","notifuse_message_id":"` + id + `"}`
	}
	mailjet := func(kind, id string) string {
		return `{"event":"` + kind + `","time":1767009600,"MessageID":42,"email":"ada@example.test","CustomID":"` + id + `"}`
	}
	for name, tt := range map[string]struct {
		provider domain.EmailProviderKind
		body     string
	}{
		"SendGrid": {domain.EmailProviderKindSendGrid, `[` + sendGrid("delivered", "a") + `,{"event":"delivered","timestamp":"soon"},` + sendGrid("processed", "x") + `,` + sendGrid("bounce", "b") + `]`},
		"Mailjet":  {domain.EmailProviderKindMailjet, `[` + mailjet("sent", "a") + `,{"event":7},` + mailjet("brand new", "x") + `,` + mailjet("bounce", "b") + `]`},
	} {
		t.Run(name, func(t *testing.T) {
			f := newDeliveryFixture(t, tt.provider, "")
			f.expect(nil)
			require.NoError(t, f.receive(tt.body))
			var read []string
			for _, event := range f.received[0].Events {
				read = append(read, event.MessageID)
			}
			assert.Equal(t, []string{"a", "b"}, read)
		})
	}
}

func TestDeliveryThatCannotBeReadIsRefused(t *testing.T) {
	for name, tt := range map[string]struct {
		provider domain.EmailProviderKind
		body     string
	}{
		"not JSON":                         {domain.EmailProviderKindSendGrid, `hello`},
		"not an array":                     {domain.EmailProviderKindSendGrid, `{}`},
		"its only event is malformed":      {domain.EmailProviderKindSendGrid, `[{"timestamp":"soon"}]`},
		"its only event is not a kind":     {domain.EmailProviderKindMailjet, `{"event":"brand new"}`},
		"its only record is not a kind":    {domain.EmailProviderKindPostmark, `{"RecordType":"Open"}`},
		"confirmation of a hostile domain": {domain.EmailProviderKindSES, `{"Type":"SubscriptionConfirmation","SubscribeURL":"https://example.com/"}`},
	} {
		t.Run(name, func(t *testing.T) {
			require.ErrorIs(t, newDeliveryFixture(t, tt.provider, "").receive(tt.body), domain.ErrWebhookPayloadInvalid)
		})
	}
	require.ErrorIs(t, newDeliveryFixture(t, "", "").receive(`{}`), domain.ErrWebhookProviderUnsupported)
	f := newDeliveryFixture(t, domain.EmailProviderKindSES, "")
	require.ErrorIs(t, f.service.ReceiveWebhook(context.Background(), "ws", "other", nil, []byte(`{}`)), domain.ErrInboundIntegrationNotFound)
}

func TestSubscriptionThatAWSDoesNotConfirmIsDeliveredAgain(t *testing.T) {
	f := newDeliveryFixture(t, domain.EmailProviderKindSES, "")
	f.service.httpClient = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("no route") })}
	err := f.receive(`{"Type":"SubscriptionConfirmation","SubscribeURL":"https://sns.eu-west-1.amazonaws.com/?Action=ConfirmSubscription"}`)
	require.ErrorIs(t, err, domain.ErrSendReturnRetry)
}

func mailgunSigned(key, token string, at time.Time) domain.MailgunSignature {
	timestamp := strconv.FormatInt(at.Unix(), 10)
	mac := hmac.New(sha256.New, []byte(key))
	_, _ = mac.Write([]byte(timestamp + token))
	return domain.MailgunSignature{Timestamp: timestamp, Token: token, Signature: hex.EncodeToString(mac.Sum(nil))}
}

func TestSignedDeliveryCarriesItsToken(t *testing.T) {
	body := func(signed domain.MailgunSignature) string {
		return fmt.Sprintf(`{"signature":{"timestamp":%q,"token":%q,"signature":%q},"event-data":{"event":"delivered","id":"e","timestamp":1767009600,"recipient":"ada@example.test","user-variables":{"notifuse_message_id":"m1"}}}`,
			signed.Timestamp, signed.Token, signed.Signature)
	}
	f := newDeliveryFixture(t, domain.EmailProviderKindMailgun, "signing-key")
	f.expect(domain.ErrSendReturnRetry)
	require.ErrorIs(t, f.receive(body(mailgunSigned("signing-key", "tok", time.Now()))), domain.ErrSendReturnRetry)
	assert.Equal(t, domain.SendReturnTokenID("int", "tok"), f.received[0].Events[0].TokenID)
	assert.Zero(t, f.service.UnsignedDeliveries())

	require.ErrorIs(t, f.receive(body(mailgunSigned("another-key", "tok", time.Now()))), domain.ErrSendReturnUnsigned)
	require.ErrorIs(t, f.receive(`{}`), domain.ErrSendReturnUnsigned)
	assert.EqualValues(t, 2, f.service.UnsignedDeliveries())
}

func TestReplyGoesToTheEngine(t *testing.T) {
	form := mailgunInboundForm(`[["Message-Id","<reply-1@mail.example.com>"],["In-Reply-To","<orig-1@example.com>"]]`)
	signed := mailgunSigned("signing-key", "tok", time.Now())
	form.Set("timestamp", signed.Timestamp)
	form.Set("token", signed.Token)
	form.Set("signature", signed.Signature)

	f := newDeliveryFixture(t, domain.EmailProviderKindMailgun, "signing-key")
	f.history.EXPECT().GetBySMTPMessageID(gomock.Any(), "ws", "orig-1@example.com").Return(&domain.MessageHistory{ID: "m1", ContactEmail: "ada@example.test"}, nil)
	f.expect(nil)
	reply := func(form url.Values) error {
		return f.service.ProcessInboundReply(context.Background(), "ws", "int", &domain.InboundRequest{Form: form})
	}
	require.NoError(t, reply(form))
	event := f.received[0].Events[0]
	seconds, err := strconv.ParseInt(signed.Timestamp, 10, 64)
	require.NoError(t, err)
	assert.Equal(t, domain.SendReturn{
		Kind: domain.SendReturnKindReply, IntegrationID: "int", MessageID: "m1", Address: "ada@example.test", At: time.Unix(seconds, 0).UTC(),
		EventID: domain.ProviderEventID("int", domain.WebhookSourceMailgun, domain.EmailEventReply, "reply-1@mail.example.com"),
		TokenID: domain.SendReturnTokenID("int", "tok"), Source: domain.WebhookSourceMailgun, ReplyMessageID: "reply-1@mail.example.com",
	}, event)

	form.Set("signature", "00")
	require.ErrorIs(t, reply(form), domain.ErrSendReturnUnsigned)
	form.Del("signature")
	require.ErrorIs(t, reply(form), domain.ErrSendReturnUnsigned)
}

func TestMailgunReplySignature(t *testing.T) {
	parser := &MailgunReplyParser{}
	signed := mailgunSigned("signing-key", "tok", time.Now())
	good := url.Values{"timestamp": {signed.Timestamp}, "token": {signed.Token}, "signature": {signed.Signature}}
	with := func(secret string) *domain.Integration { return &domain.Integration{WebhookSecret: secret} }
	require.NoError(t, parser.Verify(&domain.InboundRequest{Form: good}, with("signing-key")))
	require.NoError(t, parser.Verify(&domain.InboundRequest{Form: url.Values{}}, with("")), "no key to check with")
	require.ErrorIs(t, parser.Verify(&domain.InboundRequest{Form: good}, with("another-key")), domain.ErrSendReturnUnsigned)
	require.ErrorIs(t, parser.Verify(&domain.InboundRequest{Form: url.Values{}}, with("signing-key")), domain.ErrSendReturnUnsigned)
	require.ErrorIs(t, parser.Verify(nil, with("signing-key")), domain.ErrSendReturnUnsigned)
}
