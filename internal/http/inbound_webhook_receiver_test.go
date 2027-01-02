package http

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	"github.com/Notifuse/notifuse/pkg/logger"
	"github.com/Notifuse/notifuse/pkg/ratelimiter"
)

type receiverFunc func(ctx context.Context, workspaceID, integrationID string, header http.Header, body []byte) error

var _ domain.WebhookReceiver = receiverFunc(nil)

func (f receiverFunc) ReceiveWebhook(ctx context.Context, workspaceID, integrationID string, header http.Header, body []byte) error {
	return f(ctx, workspaceID, integrationID, header, body)
}

// countingBody tells whether it was read.
type countingBody struct {
	*strings.Reader
	reads int
}

func (b *countingBody) Read(p []byte) (int, error) { b.reads++; return b.Reader.Read(p) }

func postWebhook(handler *InboundWebhookEventHandler, path, workspaceID, ip string, body *countingBody) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, path+"?provider=sendgrid&integration_id=int&workspace_id="+workspaceID, body)
	request.Header.Set(headerOfTest, "signed")
	request.RemoteAddr = ip + ":1234"
	response := httptest.NewRecorder()
	handler.handleIncomingWebhook(response, request)
	return response
}

const headerOfTest = "X-Twilio-Email-Event-Webhook-Signature"

// Requirements: SEND-028.
func TestWebhookAnswersTellTheProviderWhatToDo(t *testing.T) {
	for name, tt := range map[string]struct {
		err  error
		want int
	}{
		"applied":             {nil, http.StatusOK},
		"unsigned":            {fmt.Errorf("refused: %w", domain.ErrSendReturnUnsigned), http.StatusUnauthorized},
		"signature used":      {domain.ErrSendReturnTokenReused, http.StatusUnauthorized},
		"to deliver again":    {fmt.Errorf("busy: %w", domain.ErrSendReturnRetry), http.StatusServiceUnavailable},
		"not readable":        {domain.ErrWebhookPayloadInvalid, http.StatusBadRequest},
		"unknown integration": {domain.ErrInboundIntegrationNotFound, http.StatusNotFound},
		"unknown failure":     {errors.New("no connection"), http.StatusInternalServerError},
	} {
		t.Run(name, func(t *testing.T) {
			handler := NewInboundWebhookEventHandler(mocks.NewMockInboundWebhookEventServiceInterface(gomock.NewController(t)), receiverFunc(func(_ context.Context, workspaceID, integrationID string, header http.Header, body []byte) error {
				assert.Equal(t, []string{"ws", "int"}, []string{workspaceID, integrationID})
				assert.Equal(t, "signed", header.Get(headerOfTest))
				assert.Equal(t, "[]", string(body))
				return tt.err
			}), nil, nil, logger.NewLoggerWithLevel("disabled"))
			response := postWebhook(handler, "/webhooks/email", "ws", "203.0.113.1", &countingBody{Reader: strings.NewReader("[]")})
			assert.Equal(t, tt.want, response.Code)
		})
	}
}

func TestReplyAnswersTellTheProviderWhatToDo(t *testing.T) {
	for want, err := range map[int]error{
		http.StatusUnauthorized:       fmt.Errorf("refused: %w", domain.ErrSendReturnUnsigned),
		http.StatusServiceUnavailable: domain.ErrSendReturnRetry,
	} {
		service := mocks.NewMockInboundWebhookEventServiceInterface(gomock.NewController(t))
		service.EXPECT().ProcessInboundReply(gomock.Any(), "ws", "int", gomock.Any()).Return(err)
		handler := NewInboundWebhookEventHandler(service, nil, nil, nil, logger.NewLoggerWithLevel("disabled"))
		response := httptest.NewRecorder()
		handler.handleIncomingReply(response, httptest.NewRequest(http.MethodPost, "/webhooks/email/inbound?workspace_id=ws&integration_id=int", strings.NewReader("{}")))
		assert.Equal(t, want, response.Code)
	}
}

// Requirements: SEND-185.
func TestWebhookFloodIsRefusedBeforeItsBody(t *testing.T) {
	limiter := ratelimiter.NewRateLimiter()
	defer limiter.Stop()
	limiter.SetPolicy(WebhookIPRateLimitNamespace, 2, time.Hour)
	limiter.SetPolicy(WebhookWorkspaceRateLimitNamespace, 3, time.Hour)
	received := 0
	receiver := receiverFunc(func(context.Context, string, string, http.Header, []byte) error { received++; return nil })
	handler := NewInboundWebhookEventHandler(mocks.NewMockInboundWebhookEventServiceInterface(gomock.NewController(t)), receiver, nil, limiter, logger.NewLoggerWithLevel("disabled"))

	send := func(workspaceID, ip string) (int, int) {
		body := &countingBody{Reader: strings.NewReader("[]")}
		response := postWebhook(handler, "/webhooks/email", workspaceID, ip, body)
		if response.Code == http.StatusTooManyRequests {
			assert.NotEmpty(t, response.Header().Get("Retry-After"))
		}
		return response.Code, body.reads
	}
	for range 2 {
		code, _ := send("ws", "203.0.113.1")
		require.Equal(t, http.StatusOK, code)
	}
	code, reads := send("ws", "203.0.113.1")
	assert.Equal(t, http.StatusTooManyRequests, code, "one address sends too much")
	assert.Zero(t, reads)

	code, _ = send("ws", "203.0.113.2")
	require.Equal(t, http.StatusOK, code, "another address is not held back")
	code, reads = send("ws", "203.0.113.3")
	assert.Equal(t, http.StatusTooManyRequests, code, "the workspace receives too much")
	assert.Zero(t, reads)
	code, _ = send("another", "203.0.113.4")
	assert.Equal(t, http.StatusOK, code)
	assert.Equal(t, 4, received)
}
