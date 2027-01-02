package http

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	"github.com/Notifuse/notifuse/pkg/logger"
)

func TestSuppressionRoutes(t *testing.T) {
	address := domain.SuppressionsRequest{WorkspaceID: "ws1", Email: "ada@example.com"}
	lift := domain.LiftSuppressionRequest{SuppressionsRequest: address, Cause: domain.SuppressionCauseSoftBounce}
	at := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	const (
		read     = "/api/suppressions.get?workspace_id=ws1&email=ada%40example.com"
		liftPath = "/api/suppressions.lift"
		body     = `{"workspace_id":"ws1","email":"ada@example.com","cause":"soft_bounce"}`
	)
	denied := domain.NewPermissionError(domain.PermissionResourceContacts, domain.PermissionTypeWrite, "no")

	for name, tt := range map[string]struct {
		method, path, body string
		expect             func(*mocks.MockSuppressionService)
		status             int
		answer             string
	}{
		"blocked": {method: http.MethodGet, path: read, status: http.StatusOK,
			expect: func(s *mocks.MockSuppressionService) {
				s.EXPECT().GetSuppressions(gomock.Any(), address).Return([]domain.Suppression{
					{Cause: domain.SuppressionCauseComplaint, Active: true, SuppressedAt: &at, Origin: "provider_webhook"},
					{Cause: domain.SuppressionCauseSoftBounce, SuppressedAt: &at, Origin: "soft_bounce_threshold", LiftedAt: &at, LiftedOrigin: "manual", LiftedBy: "owner"},
				}, nil)
			},
			answer: `{"suppressions":[{"cause":"complaint","active":true,"suppressed_at":"2027-01-02T03:04:05Z","origin":"provider_webhook"},
				{"cause":"soft_bounce","active":false,"suppressed_at":"2027-01-02T03:04:05Z","origin":"soft_bounce_threshold","lifted_at":"2027-01-02T03:04:05Z","lifted_origin":"manual","lifted_by":"owner"}]}`},
		"never blocked": {method: http.MethodGet, path: read, status: http.StatusOK, answer: `{"suppressions":[]}`,
			expect: func(s *mocks.MockSuppressionService) {
				s.EXPECT().GetSuppressions(gomock.Any(), address).Return(nil, nil)
			}},
		"a read that is refused": {method: http.MethodGet, path: "/api/suppressions.get", status: http.StatusBadRequest, answer: `{"error":"validation error: email is required"}`,
			expect: func(s *mocks.MockSuppressionService) {
				s.EXPECT().GetSuppressions(gomock.Any(), domain.SuppressionsRequest{}).Return(nil, domain.NewValidationError("email is required"))
			}},
		"a read that fails": {method: http.MethodGet, path: read, status: http.StatusInternalServerError, answer: `{"error":"Failed to read the suppressions"}`,
			expect: func(s *mocks.MockSuppressionService) {
				s.EXPECT().GetSuppressions(gomock.Any(), address).Return(nil, errors.New("password=secret"))
			}},
		"a read by POST": {method: http.MethodPost, path: read, status: http.StatusMethodNotAllowed},
		"lifted": {method: http.MethodPost, path: liftPath, body: body, status: http.StatusOK, answer: `{"lifted":true}`,
			expect: func(s *mocks.MockSuppressionService) {
				s.EXPECT().LiftSuppression(gomock.Any(), lift).Return(true, nil)
			}},
		"nothing to lift": {method: http.MethodPost, path: liftPath, body: body, status: http.StatusOK, answer: `{"lifted":false}`,
			expect: func(s *mocks.MockSuppressionService) {
				s.EXPECT().LiftSuppression(gomock.Any(), lift).Return(false, nil)
			}},
		"a lift without permission": {method: http.MethodPost, path: liftPath, body: body, status: http.StatusForbidden,
			expect: func(s *mocks.MockSuppressionService) {
				s.EXPECT().LiftSuppression(gomock.Any(), lift).Return(false, denied)
			}},
		"a lift that is no JSON": {method: http.MethodPost, path: liftPath, body: "{", status: http.StatusBadRequest},
		"a lift by GET":          {method: http.MethodGet, path: liftPath, status: http.StatusMethodNotAllowed},
	} {
		t.Run(name, func(t *testing.T) {
			service := mocks.NewMockSuppressionService(gomock.NewController(t))
			if tt.expect != nil {
				tt.expect(service)
			}
			handler := NewSuppressionHandler(service, nil, logger.NewLoggerWithLevel("disabled"))
			serve := handler.handleGet
			if strings.HasPrefix(tt.path, liftPath) {
				serve = handler.handleLift
			}
			w := httptest.NewRecorder()
			serve(w, httptest.NewRequest(tt.method, tt.path, strings.NewReader(tt.body)))
			assert.Equal(t, tt.status, w.Code, w.Body.String())
			if tt.answer != "" {
				assert.JSONEq(t, tt.answer, w.Body.String())
			}
		})
	}
}
