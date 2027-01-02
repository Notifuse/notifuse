package http

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	"github.com/Notifuse/notifuse/pkg/logger"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
)

// Requirements: SEND-014, SEND-048.
func TestRelaunchMessageAnswers(t *testing.T) {
	const request = `{"workspace_id":"ws1","id":"msg1"}`
	pending := domain.DirectSendResult{MessageID: "msg1", Status: domain.MessageStatusPending}
	duplicate := pending
	duplicate.PossibleDuplicate = true
	for name, tt := range map[string]struct {
		method, body string
		called       bool
		result       domain.DirectSendResult
		err          error
		status       int
		answer       string
		retryAfter   string
	}{
		"sent again":             {called: true, result: pending, status: http.StatusOK, answer: `{"message_id":"msg1","status":"pending"}`},
		"a possible duplicate":   {called: true, result: duplicate, status: http.StatusOK, answer: `{"message_id":"msg1","status":"pending","possible_duplicate":true}`},
		"refused":                {called: true, err: &domain.ErrRelaunchRefused{Reason: "already_accepted"}, status: http.StatusConflict, answer: `{"error":"the email cannot be sent again: a provider accepted it","reason":"already_accepted"}`},
		"no such message":        {called: true, err: domain.ErrMessageHistoryNotFound, status: http.StatusNotFound, answer: `{"error":"Message not found"}`},
		"a full queue":           {called: true, err: domain.ErrSendingBusy, status: http.StatusServiceUnavailable, answer: `{"error":"` + domain.ErrSendingBusy.Error() + `"}`, retryAfter: "10"},
		"a failure":              {called: true, err: errors.New("password=secret"), status: http.StatusInternalServerError, answer: `{"error":"Failed to send the message again"}`},
		"no permission":          {called: true, err: domain.NewPermissionError(domain.PermissionResourceTransactional, domain.PermissionTypeWrite, "no"), status: http.StatusForbidden},
		"another method":         {method: http.MethodGet, status: http.StatusMethodNotAllowed},
		"a body that is no JSON": {body: "{", status: http.StatusBadRequest},
		"no workspace":           {body: `{"id":"msg1"}`, status: http.StatusBadRequest},
		"no message":             {body: `{"workspace_id":"ws1"}`, status: http.StatusBadRequest},
	} {
		t.Run(name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			service := mocks.NewMockMessageHistoryService(ctrl)
			if tt.called {
				service.EXPECT().RelaunchMessage(gomock.Any(), "ws1", "msg1").Return(tt.result, tt.err)
			}
			handler := NewMessageHistoryHandler(service, mocks.NewMockAuthService(ctrl), nil, logger.NewLoggerWithLevel("disabled"))
			method, body := http.MethodPost, request
			if tt.method != "" {
				method = tt.method
			}
			if tt.body != "" {
				body = tt.body
			}
			w := httptest.NewRecorder()
			handler.handleRelaunch(w, httptest.NewRequest(method, "/api/messages.relaunch", strings.NewReader(body)))
			assert.Equal(t, tt.status, w.Code)
			assert.Equal(t, tt.retryAfter, w.Header().Get("Retry-After"))
			if tt.answer != "" {
				assert.JSONEq(t, tt.answer, w.Body.String())
			}
		})
	}
}
