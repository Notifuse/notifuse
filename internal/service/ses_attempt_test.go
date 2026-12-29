package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	awsv2 "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/retry"
	"github.com/aws/aws-sdk-go-v2/service/sesv2"
	"github.com/aws/aws-sdk-go/aws"
	"github.com/aws/aws-sdk-go/aws/request"
	"github.com/aws/aws-sdk-go/aws/session"
	"github.com/aws/aws-sdk-go/service/ses"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
)

func sesRequest(exact, raw bool) domain.SendEmailProviderRequest {
	email := domain.SendEmailProviderRequest{
		WorkspaceID: "ws", IntegrationID: "int", MessageID: "msg", FromAddress: "from@example.com", FromName: "From", To: "to@example.net",
		Subject: "Hello", Content: "<p>Hello</p>", TextContent: "Hello", ExactOutcome: exact,
		Provider: &domain.EmailProvider{Kind: domain.EmailProviderKindSES, SES: &domain.AmazonSESSettings{
			Region: "eu-west-1", AccessKey: "access", SecretKey: "secret-key", ConfigurationSetName: "set",
		}},
	}
	if raw {
		email.EmailOptions.ListUnsubscribeURL = "https://example.com/unsubscribe"
	}
	return email
}

// sesAt returns a service whose SDK client is the one of production, sent to a local server and
// without its pauses between two attempts.
func sesAt(address string) *SESService {
	service := NewSESService(nil, silentLogger())
	service.sesV2ClientFactory = func(config domain.AmazonSESSettings) domain.SESv2Client {
		return sesv2.New(newSESv2Client(config).(*sesv2.Client).Options(), func(o *sesv2.Options) {
			o.BaseEndpoint = awsv2.String(address)
			o.Retryer = retry.AddWithMaxBackoffDelay(o.Retryer, time.Millisecond)
		})
	}
	return service
}

func serveSES(t *testing.T, handler http.HandlerFunc) *SESService {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	return sesAt(server.URL)
}

func forEachSESPath(t *testing.T, run func(t *testing.T, raw bool, action string)) {
	t.Run("simple", func(t *testing.T) { run(t, false, "failed to send email: ") })
	t.Run("raw", func(t *testing.T) { run(t, true, "failed to send raw email: ") })
}

func TestSESAnswers(t *testing.T) {
	const (
		refused  = domain.AttemptPhaseRefused
		noAnswer = domain.AttemptPhaseNoAnswer
		account  = domain.RefusalTargetAccount
		content  = domain.RefusalTargetContent
		unknown  = domain.RefusalTargetUnknown
		failed   = "Email address is not verified. The following identities failed the check in region EU-WEST-1: "
	)
	cases := []struct {
		status    int
		code      string
		message   string
		header    string
		phase     domain.AttemptPhase
		target    domain.RefusalTarget
		recipient string
		delay     time.Duration
	}{
		{status: 400, code: "ThrottlingException", message: "Daily message quota exceeded.", phase: refused, target: domain.RefusalTargetDailyQuota},
		{status: 429, code: "TooManyRequestsException", message: "Daily message quota exceeded.", phase: refused, target: domain.RefusalTargetDailyQuota},
		{status: 400, code: "ThrottlingException", message: "Maximum sending rate exceeded.", header: "1500", phase: refused, target: domain.RefusalTargetRate, delay: 1500 * time.Millisecond},
		{status: 429, code: "TooManyRequestsException", message: "Maximum in-flight message depth exceeded", phase: refused, target: domain.RefusalTargetRate},
		{status: 400, code: "MessageRejected", message: failed + "from@example.com, to@example.net", phase: refused, target: account},
		{status: 400, code: "MessageRejected", message: failed + "From <FROM@example.com>", phase: refused, target: account},
		{status: 400, code: "MessageRejected", message: failed + "example.com", phase: refused, target: account},
		{status: 400, code: "MessageRejected", message: failed + "to@example.net", phase: refused, target: domain.RefusalTargetRecipient, recipient: "to@example.net"},
		{status: 400, code: "MessageRejected", message: failed + "cc@example.net", phase: refused, target: domain.RefusalTargetRecipient, recipient: "cc@example.net"},
		{status: 400, code: "MessageRejected", message: "Transaction failed: Expected disposition", phase: refused, target: content},
		{status: 400, code: "AccountSuspendedException", message: "no", phase: refused, target: account},
		{status: 400, code: "SendingPausedException", message: "no", phase: refused, target: account},
		{status: 400, code: "MailFromDomainNotVerifiedException", message: "no", phase: refused, target: account},
		{status: 404, code: "NotFoundException", message: "Configuration set <set> does not exist.", phase: refused, target: account},
		{status: 403, code: "AccessDeniedException", message: "no", phase: refused, target: account},
		{status: 403, code: "ExpiredTokenException", message: "no", phase: refused, target: account},
		{status: 403, code: "IncompleteSignature", message: "no", phase: refused, target: account},
		{status: 403, code: "UnrecognizedClientException", message: "no", phase: refused, target: account},
		{status: 403, code: "OptInRequired", message: "no", phase: refused, target: account},
		{status: 401, code: "NotAuthorized", message: "no", phase: refused, target: account},
		{status: 403, code: "SomethingNew", message: "no", phase: refused, target: account},
		{status: 400, code: "BadRequestException", message: "no", phase: refused, target: content},
		{status: 400, code: "ValidationError", message: "no", phase: refused, target: content},
		{status: 400, code: "MalformedHttpRequestException", message: "no", phase: refused, target: content},
		{status: 413, code: "RequestEntityTooLargeException", message: "no", phase: refused, target: content},
		{status: 404, code: "UnknownOperationException", message: "no", phase: refused, target: unknown},
		{status: 400, code: "LimitExceededException", message: "no", phase: refused, target: unknown},
		{status: 400, code: "SomethingNew", message: "no", phase: refused, target: unknown},
		{status: 400, code: "RequestAbortedException", message: "no", phase: noAnswer},
		{status: 408, code: "RequestTimeoutException", message: "no", phase: noAnswer},
		{status: 500, code: "InternalFailure", message: "no", phase: noAnswer},
		{status: 503, code: "ServiceUnavailable", message: "no", phase: noAnswer},
		{status: 503, code: "ThrottlingException", message: "no", phase: noAnswer},
	}
	// The SDK has a type for these errors, and words the others in its own way.
	typedBySDK := []string{
		"AccountSuspendedException", "BadRequestException", "LimitExceededException", "MailFromDomainNotVerifiedException",
		"MessageRejected", "NotFoundException", "SendingPausedException", "TooManyRequestsException",
	}
	forEachSESPath(t, func(t *testing.T, raw bool, _ string) {
		for _, tc := range cases {
			t.Run(fmt.Sprintf("%d %s %s", tc.status, tc.code, tc.message), func(t *testing.T) {
				service := serveSES(t, func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("X-Amzn-ErrorType", tc.code)
					if tc.header != "" {
						w.Header().Set("X-Amz-Retry-After", tc.header)
					}
					w.WriteHeader(tc.status)
					_, _ = fmt.Fprintf(w, `{"message":%q}`, tc.message)
				})
				text := "SES error: " + tc.code + ": " + tc.message
				if !slices.Contains(typedBySDK, tc.code) {
					text = "SES error: api error " + tc.code + ": " + tc.message
				}
				for _, exact := range []bool{false, true} {
					email := sesRequest(exact, raw)
					email.EmailOptions.CC = []string{"cc@example.net"}
					err := service.SendEmail(context.Background(), email)
					require.EqualError(t, err, text)
					assertClassifiedAs(t, errors.New(text), err, domain.EmailProviderKindSES)
					if !exact {
						continue
					}
					got := domain.ClassifySendError(err)
					assert.Equal(t, tc.phase, got.Phase)
					assert.Equal(t, tc.target, got.Target)
					assert.Equal(t, tc.status, got.Code)
					assert.Equal(t, tc.recipient, got.Recipient)
					assert.Equal(t, tc.delay, got.RetryAfter)
				}
			})
		}
	})
}

func TestSESTriesOnceForAnExactOutcome(t *testing.T) {
	forEachSESPath(t, func(t *testing.T, raw bool, _ string) {
		var calls atomic.Int32
		service := serveSES(t, func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			w.Header().Set("X-Amzn-ErrorType", "InternalFailure")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"message":"no"}`)
		})
		require.Error(t, service.SendEmail(context.Background(), sesRequest(false, raw)))
		assert.EqualValues(t, 4, calls.Swap(0))
		require.Error(t, service.SendEmail(context.Background(), sesRequest(true, raw)))
		assert.EqualValues(t, 1, calls.Load())
	})
}

func TestSESAcceptance(t *testing.T) {
	forEachSESPath(t, func(t *testing.T, raw bool, action string) {
		answer := `{"MessageId":"abc"}`
		service := serveSES(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, answer) })
		for _, exact := range []bool{false, true} {
			var captured string
			email := sesRequest(exact, raw)
			email.CapturedMessageID = &captured
			require.NoError(t, service.SendEmail(context.Background(), email))
			assert.Equal(t, "abc", captured)
		}

		answer = `{}`
		require.NoError(t, service.SendEmail(context.Background(), sesRequest(false, raw)))
		err := service.SendEmail(context.Background(), sesRequest(true, raw))
		require.EqualError(t, err, action+"SES answered without a message ID")
		assert.Equal(t, domain.AttemptPhaseNoAnswer, domain.ClassifySendError(err).Phase)

		answer = `{"MessageId":"ab`
		for _, exact := range []bool{false, true} {
			err := service.SendEmail(context.Background(), sesRequest(exact, raw))
			require.ErrorContains(t, err, action+"operation error SESv2: SendEmail")
			assert.Equal(t, domain.AttemptPhaseNoAnswer, domain.ClassifySendError(err).Phase)
		}
	})
}

func TestSESAnswerWithoutItsUsualBody(t *testing.T) {
	for status, want := range map[int]domain.SendAttemptError{
		400: {Phase: domain.AttemptPhaseRefused, Target: domain.RefusalTargetUnknown},
		403: {Phase: domain.AttemptPhaseRefused, Target: domain.RefusalTargetAccount},
		413: {Phase: domain.AttemptPhaseRefused, Target: domain.RefusalTargetUnknown},
		502: {Phase: domain.AttemptPhaseNoAnswer},
	} {
		service := serveSES(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, "<html>no</html>")
		})
		err := service.SendEmail(context.Background(), sesRequest(true, false))
		require.Error(t, err)
		got := domain.ClassifySendError(err)
		assert.Equal(t, want.Phase, got.Phase, status)
		assert.Equal(t, want.Target, got.Target, status)
		assert.Equal(t, status, got.Code)
	}
}

func TestSESAttemptWithoutAnAnswer(t *testing.T) {
	forEachSESPath(t, func(t *testing.T, raw bool, action string) {
		cut := serveSES(t, func(w http.ResponseWriter, _ *http.Request) { hangUp(t, w, "") })
		for _, exact := range []bool{false, true} {
			err := cut.SendEmail(context.Background(), sesRequest(exact, raw))
			require.ErrorContains(t, err, action+"operation error SESv2: SendEmail")
			got := domain.ClassifySendError(err)
			assert.Equal(t, domain.AttemptPhaseNoAnswer, got.Phase)
			assertClassifiedAs(t, got.Err, err, domain.EmailProviderKindSES)
		}

		closed := httptest.NewServer(http.NotFoundHandler())
		closed.Close()
		err := sesAt(closed.URL).SendEmail(context.Background(), sesRequest(true, raw))
		require.ErrorContains(t, err, action)
		got := domain.ClassifySendError(err)
		assert.Equal(t, domain.AttemptPhaseRefused, got.Phase)
		assert.Equal(t, domain.RefusalTargetProvider, got.Target)

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		err = sesAt(closed.URL).SendEmail(ctx, sesRequest(true, raw))
		require.ErrorIs(t, err, context.Canceled)
		assert.Equal(t, domain.RefusalTargetLocal, domain.ClassifySendError(err).Target)
	})
}

func TestSESLookupOfTheConfigurationSetIsNotTheSend(t *testing.T) {
	var lookups atomic.Int32
	lookup := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { lookups.Add(1) }))
	t.Cleanup(lookup.Close)
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()

	client := mocks.NewMockSESWebhookClient(gomock.NewController(t))
	client.EXPECT().ListConfigurationSetsWithContext(gomock.Any(), gomock.Any()).
		DoAndReturn(func(ctx aws.Context, _ *ses.ListConfigurationSetsInput, _ ...request.Option) (*ses.ListConfigurationSetsOutput, error) {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, lookup.URL, nil)
			if err != nil {
				return nil, err
			}
			resp, err := lookup.Client().Do(req)
			if err != nil {
				return nil, err
			}
			return &ses.ListConfigurationSetsOutput{}, resp.Body.Close()
		})
	service := sesAt(closed.URL)
	service.sesClientFactory = func(*session.Session) domain.SESWebhookClient { return client }

	email := sesRequest(true, false)
	email.Provider.SES.ConfigurationSetName = ""
	err := service.SendEmail(context.Background(), email)
	require.EqualValues(t, 1, lookups.Load())
	got := domain.ClassifySendError(err)
	assert.Equal(t, domain.AttemptPhaseRefused, got.Phase)
	assert.Equal(t, domain.RefusalTargetProvider, got.Target)
}

func TestSESWithoutCredentials(t *testing.T) {
	email := sesRequest(true, false)
	email.Provider.SES.SecretKey = ""
	err := NewSESService(nil, silentLogger()).SendEmail(context.Background(), email)
	require.ErrorIs(t, err, ErrInvalidAWSCredentials)
	assert.Equal(t, domain.RefusalTargetAccount, domain.ClassifySendError(err).Target)
}
