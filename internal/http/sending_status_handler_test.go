package http

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	"github.com/Notifuse/notifuse/pkg/logger"
)

func TestSendingStatusRoute(t *testing.T) {
	at := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	for name, tt := range map[string]struct {
		method string
		status domain.SendingStatus
		err    error
		code   int
		answer string
	}{
		"read": {method: http.MethodGet, code: http.StatusOK,
			status: domain.SendingStatus{
				Integrations: map[string]domain.IntegrationSendingStatus{"ses": {Stopped: domain.DeferReasonDailyQuota, Until: &at, Sent24h: 3, SentMonth: 7}, "smtp": {}},
				Chains:       map[domain.SendRole]domain.SendChainStatus{domain.SendRoleMarketing: {Down: true, DownSince: &at}, domain.SendRoleTransactional: {}}},
			answer: `{"integrations":{"ses":{"stopped":"daily_quota","until":"2027-01-02T03:04:05Z","sent_24h":3,"sent_month":7},"smtp":{"sent_24h":0,"sent_month":0}},
				"chains":{"marketing":{"down":true,"down_since":"2027-01-02T03:04:05Z"},"transactional":{"down":false}}}`},
		"refused": {method: http.MethodGet, err: domain.NewPermissionError(domain.PermissionResourceWorkspace, domain.PermissionTypeRead, "no"), code: http.StatusForbidden},
		"invalid": {method: http.MethodGet, err: domain.NewValidationError("workspace_id is required"), code: http.StatusBadRequest, answer: `{"error":"validation error: workspace_id is required"}`},
		"failed":  {method: http.MethodGet, err: errors.New("password=secret"), code: http.StatusInternalServerError, answer: `{"error":"Failed to read the sending status"}`},
		"by POST": {method: http.MethodPost, code: http.StatusMethodNotAllowed},
	} {
		t.Run(name, func(t *testing.T) {
			service := mocks.NewMockSendingStatusService(gomock.NewController(t))
			if tt.method == http.MethodGet {
				service.EXPECT().GetSendingStatus(gomock.Any(), "ws1").Return(tt.status, tt.err)
			}
			recorder := httptest.NewRecorder()
			NewSendingStatusHandler(service, nil, logger.NewLoggerWithLevel("disabled")).
				handleGet(recorder, httptest.NewRequest(tt.method, "/api/workspaces.sendingStatus?workspace_id=ws1", nil))
			assert.Equal(t, tt.code, recorder.Code)
			if tt.answer != "" {
				assert.JSONEq(t, tt.answer, recorder.Body.String())
			}
		})
	}
}
