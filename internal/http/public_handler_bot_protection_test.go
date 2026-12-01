package http

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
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

// levelLogger keeps every line with its level, for the tests that check which level a
// refusal is logged at.
type levelLogger struct {
	mu     *sync.Mutex
	lines  *[]string
	fields string
}

func newLevelLogger() *levelLogger { return &levelLogger{mu: &sync.Mutex{}, lines: &[]string{}} }

func (l *levelLogger) record(level, msg string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	*l.lines = append(*l.lines, level+" "+msg+l.fields)
}
func (l *levelLogger) Debug(msg string) { l.record("DEBUG", msg) }
func (l *levelLogger) Info(msg string)  { l.record("INFO", msg) }
func (l *levelLogger) Warn(msg string)  { l.record("WARN", msg) }
func (l *levelLogger) Error(msg string) { l.record("ERROR", msg) }
func (l *levelLogger) Fatal(msg string) { l.record("FATAL", msg) }
func (l *levelLogger) WithField(key string, value interface{}) logger.Logger {
	return &levelLogger{mu: l.mu, lines: l.lines, fields: fmt.Sprintf("%s %s=%v", l.fields, key, value)}
}
func (l *levelLogger) WithFields(fields map[string]interface{}) logger.Logger {
	return &levelLogger{mu: l.mu, lines: l.lines, fields: fmt.Sprintf("%s %v", l.fields, fields)}
}

// at returns the lines logged at level.
func (l *levelLogger) at(level string) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, line := range *l.lines {
		if strings.HasPrefix(line, level+" ") {
			out = append(out, line)
		}
	}
	return out
}

type subscribeHandlerFixture struct {
	handler *NotificationCenterHandler
	lists   *mocks.MockListService
	logs    *levelLogger
	limiter *ratelimiter.RateLimiter
}

// newSubscribeHandlerFixture allows one subscribe per email and per address, so that a
// request which consumed a limit makes the next one fail.
func newSubscribeHandlerFixture(t *testing.T) *subscribeHandlerFixture {
	ctrl := gomock.NewController(t)
	f := &subscribeHandlerFixture{
		lists:   mocks.NewMockListService(ctrl),
		logs:    newLevelLogger(),
		limiter: ratelimiter.NewRateLimiter(),
	}
	t.Cleanup(f.limiter.Stop)
	f.limiter.SetPolicy("subscribe:email", 1, time.Minute)
	f.limiter.SetPolicy("subscribe:ip", 1, time.Minute)
	f.handler = NewNotificationCenterHandler(mocks.NewMockNotificationCenterService(ctrl), f.lists, f.logs, f.limiter)
	return f
}

func (f *subscribeHandlerFixture) post(body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/subscribe", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "203.0.113.9:4242"
	rec := httptest.NewRecorder()
	f.handler.handleSubscribe(rec, req)
	return rec
}

const subscribeBody = `{"workspace_id":"ws1","contact":{"email":"a@example.com"},"list_ids":["l1"]}`

func TestHandleSubscribe_Honeypot(t *testing.T) {
	t.Run("a filled honeypot answers success without subscribing or spending the limits", func(t *testing.T) {
		f := newSubscribeHandlerFixture(t)
		// Only the second request reaches the service.
		f.lists.EXPECT().SubscribeToLists(gomock.Any(), gomock.Any(), false).Return(nil).Times(1)

		rec := f.post(`{"workspace_id":"ws1","contact":{"email":"a@example.com"},"list_ids":["l1"],"honeypot":"https://spam.example"}`)
		assert.Equal(t, http.StatusOK, rec.Code)
		assert.JSONEq(t, `{"success":true}`, rec.Body.String())
		info := f.logs.at("INFO")
		require.Len(t, info, 1)
		assert.Contains(t, info[0], "203.0.113.9")
		assert.NotContains(t, info[0], "a@example.com", "the email is not logged")

		assert.Equal(t, http.StatusOK, f.post(subscribeBody).Code, "the limits were not spent by the honeypot")
	})

	t.Run("a honeypot made of spaces is empty", func(t *testing.T) {
		f := newSubscribeHandlerFixture(t)
		f.lists.EXPECT().SubscribeToLists(gomock.Any(), gomock.Any(), false).Return(nil)
		rec := f.post(`{"workspace_id":"ws1","contact":{"email":"a@example.com"},"list_ids":["l1"],"honeypot":"  "}`)
		assert.Equal(t, http.StatusOK, rec.Code)
	})
}

func TestHandleSubscribe_BotProtection(t *testing.T) {
	t.Run("the client address is passed to the service, never the one from the body", func(t *testing.T) {
		f := newSubscribeHandlerFixture(t)
		var seen *domain.SubscribeToListsRequest
		f.lists.EXPECT().SubscribeToLists(gomock.Any(), gomock.Any(), false).
			DoAndReturn(func(_ context.Context, req *domain.SubscribeToListsRequest, _ bool) error {
				seen = req
				return nil
			})

		rec := f.post(`{"workspace_id":"ws1","contact":{"email":"a@example.com"},"list_ids":["l1"],"bot_protection_token":"tok","RemoteIP":"198.51.100.1","remote_ip":"198.51.100.1"}`)
		require.Equal(t, http.StatusOK, rec.Code)
		require.NotNil(t, seen)
		assert.Equal(t, "203.0.113.9", seen.RemoteIP)
		assert.Equal(t, "tok", seen.BotProtectionToken)
	})

	refusals := []struct {
		name       string
		err        error
		status     int
		body       string
		retryAfter string
		level      string
	}{
		{"a missing token", fmt.Errorf("wrapped: %w", domain.ErrBotProtectionRequired), http.StatusBadRequest,
			`{"error":"We could not verify that you are human. Please try again.","code":"bot_protection_failed"}`, "", "INFO"},
		{"a refused token", domain.ErrBotProtectionFailed, http.StatusBadRequest,
			`{"error":"We could not verify that you are human. Please try again.","code":"bot_protection_failed"}`, "", "INFO"},
		{"a Cloudflare outage", domain.ErrBotProtectionUnavailable, http.StatusServiceUnavailable,
			`{"error":"Sign-up is temporarily unavailable. Please try again in a moment.","code":"bot_protection_unavailable"}`, "30", "WARN"},
		{"a misconfigured protection", domain.ErrBotProtectionMisconfigured, http.StatusServiceUnavailable,
			`{"error":"Sign-up is temporarily unavailable. Please try again in a moment.","code":"bot_protection_unavailable"}`, "30", "ERROR"},
	}
	for _, tc := range refusals {
		t.Run(tc.name+" answers "+fmt.Sprint(tc.status), func(t *testing.T) {
			f := newSubscribeHandlerFixture(t)
			f.lists.EXPECT().SubscribeToLists(gomock.Any(), gomock.Any(), false).Return(tc.err)

			rec := f.post(subscribeBody)
			assert.Equal(t, tc.status, rec.Code)
			assert.JSONEq(t, tc.body, rec.Body.String())
			assert.Equal(t, tc.retryAfter, rec.Header().Get("Retry-After"))
			assert.Len(t, f.logs.at(tc.level), 1, "logged once at %s", tc.level)
			if tc.level != "ERROR" {
				assert.Empty(t, f.logs.at("ERROR"), "a refusal that is not a fault of ours is not an error")
			}
		})
	}
}
