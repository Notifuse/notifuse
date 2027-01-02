package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

// reply gives a reply with these headers, and this subject, to the service.
func (f *deliveryFixture) reply(messageHeaders, subject string) error {
	form := mailgunInboundForm(messageHeaders)
	if subject != "" {
		form.Set("subject", subject)
	}
	return f.service.ProcessInboundReply(context.Background(), "ws", "int", &domain.InboundRequest{Form: form})
}

func (f *deliveryFixture) answers(smtpMessageID string, message *domain.MessageHistory) {
	f.history.EXPECT().GetBySMTPMessageID(gomock.Any(), "ws", smtpMessageID).Return(message, nil)
}

func TestReplyIsReadAsWhatItIs(t *testing.T) {
	answered := &domain.MessageHistory{ID: "m1", ContactEmail: "jane@example.com"}
	for name, tt := range map[string]struct {
		headers, subject string
		want             domain.SendReturnKind
	}{
		"a reply":                {`[["In-Reply-To","<orig-1@example.com>"],["Message-Id","<reply-1@x>"]]`, "", domain.SendReturnKindReply},
		"a reply that says stop": {`[["In-Reply-To","<orig-1@example.com>"],["Message-Id","<reply-1@x>"]]`, "Re: STOP", domain.SendReturnKindReply},
		"an automatic reply":     {`[["Auto-Submitted","auto-replied"],["In-Reply-To","<orig-1@example.com>"],["Message-Id","<reply-1@x>"]]`, "", domain.SendReturnKindAutoReply},
	} {
		t.Run(name, func(t *testing.T) {
			f := newDeliveryFixture(t, domain.EmailProviderKindMailgun, "")
			f.answers("orig-1@example.com", answered)
			f.expect(nil)
			require.NoError(t, f.reply(tt.headers, tt.subject))
			require.Len(t, f.received, 1)
			require.Len(t, f.received[0].Events, 1)
			got := f.received[0].Events[0]
			assert.Equal(t, []any{tt.want, "m1", "jane@example.com", "reply-1@x"}, []any{got.Kind, got.MessageID, got.Address, got.ReplyMessageID})
		})
	}
}

func TestReplyToAnSESEmailIsFoundWhateverTheHost(t *testing.T) {
	// SES names an email by its identifier, before a host that can change.
	for _, host := range []string{"email.amazonses.com", "mail.amazonses.com", "us-east-1.amazonses.com"} {
		t.Run(host, func(t *testing.T) {
			f := newDeliveryFixture(t, domain.EmailProviderKindMailgun, "")
			f.answers("ses-mid-123@"+host, nil)
			f.answers("ses-mid-123", &domain.MessageHistory{ID: "m1", ContactEmail: "jane@example.com"})
			f.expect(nil)
			require.NoError(t, f.reply(`[["In-Reply-To","<ses-mid-123@`+host+`>"],["Message-Id","<reply-9@x>"]]`, ""))
			assert.Equal(t, "m1", f.received[0].Events[0].MessageID)
		})
	}
}

func TestReplyWithoutAnIdentifierIsTheSameEachTimeItIsDelivered(t *testing.T) {
	f := newDeliveryFixture(t, domain.EmailProviderKindMailgun, "")
	event := func(headers, subject string) domain.SendReturn {
		f.answers("orig-1@example.com", &domain.MessageHistory{ID: "m1", ContactEmail: "jane@example.com"})
		f.expect(nil)
		require.NoError(t, f.reply(headers, subject))
		return f.received[len(f.received)-1].Events[0]
	}
	const unnamed = `[["In-Reply-To","<orig-1@example.com>"]]`
	first, again, other := event(unnamed, "Hello"), event(unnamed, "Hello"), event(unnamed, "Goodbye")
	assert.NotEmpty(t, first.ReplyMessageID)
	assert.Equal(t, first.EventID, again.EventID)
	assert.NotEqual(t, first.EventID, other.EventID)

	long := event(`[["In-Reply-To","<orig-1@example.com>"],["Message-Id","<`+strings.Repeat("a", 300)+`@x>"]]`, "")
	assert.Equal(t, strings.Repeat("a", 255), long.ReplyMessageID, "the longest identifier that can be stored")
}

// None of these reaches the engine: its mock refuses any call.
func TestReplyThatAnswersNoEmailIsAcknowledged(t *testing.T) {
	for name, headers := range map[string]string{
		"it names no email":         `[["Message-Id","<r@x>"]]`,
		"it is a bounce":            `[["Content-Type","multipart/report; report-type=delivery-status"]]`,
		"it names an unknown email": `[["In-Reply-To","<ghost@example.com>"],["Message-Id","<r@x>"]]`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newDeliveryFixture(t, domain.EmailProviderKindMailgun, "")
			if name == "it names an unknown email" {
				f.answers("ghost@example.com", nil)
			}
			require.NoError(t, f.reply(headers, ""))
		})
	}
}

func TestReplyThatCannotBeProcessedIsDeliveredAgain(t *testing.T) {
	const headers = `[["In-Reply-To","<orig-1@example.com>"],["Message-Id","<r@x>"]]`
	f := newDeliveryFixture(t, domain.EmailProviderKindMailgun, "")
	f.history.EXPECT().GetBySMTPMessageID(gomock.Any(), "ws", "orig-1@example.com").Return(nil, errors.New("db down"))
	require.ErrorContains(t, f.reply(headers, ""), "db down")

	f.answers("orig-1@example.com", &domain.MessageHistory{ID: "m1", ContactEmail: "jane@example.com"})
	f.expect(domain.ErrSendReturnRetry)
	require.ErrorIs(t, f.reply(headers, ""), domain.ErrSendReturnRetry)

	f = newDeliveryFixture(t, domain.EmailProviderKindPostmark, "")
	require.ErrorIs(t, f.reply(headers, ""), domain.ErrInboundProviderUnsupported)
}

// controlParser reports a provider control message, such as an SNS subscription confirmation.
type controlParser struct{}

func (controlParser) Source() domain.WebhookSource { return domain.WebhookSourceSES }
func (controlParser) Verify(*domain.InboundRequest, *domain.Integration) error {
	return domain.ErrInboundControlMessage
}
func (controlParser) Parse(*domain.InboundRequest) (*domain.InboundReply, error) {
	return nil, errors.New("Parse must not be called for a control message")
}

func TestControlMessageOfAProviderIsAcknowledged(t *testing.T) {
	f := newDeliveryFixture(t, domain.EmailProviderKindSES, "")
	f.service.replyParsers[domain.EmailProviderKindSES] = controlParser{}
	require.NoError(t, f.service.ProcessInboundReply(context.Background(), "ws", "int", &domain.InboundRequest{}))
}
