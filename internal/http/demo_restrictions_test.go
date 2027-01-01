package http

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// The instance settings and the email tests are off in demo mode.
func TestDemoRefusesInstanceSettingsAndSMTPTests(t *testing.T) {
	routes := []string{
		"/api/settings.update", "/api/settings.testSmtp", "/api/dataRetention.setDefaults",
		"/api/licence.set", "/api/email.testProvider",
	}
	for _, isDemo := range []bool{true, false} {
		settings, _, _, _ := setupSettingsHandler(t)
		_, _, email, _ := setupEmailHandlerTest(t)
		settings.SetDemo(isDemo)
		email.SetDemo(isDemo)
		mux := http.NewServeMux()
		settings.RegisterRoutes(mux)
		email.RegisterRoutes(mux)

		for _, route := range routes {
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, httptest.NewRequest(http.MethodPost, route, strings.NewReader(`{}`)))
			if isDemo {
				assert.Equal(t, http.StatusBadRequest, w.Code, route)
				assert.Contains(t, w.Body.String(), "not allowed in demo mode", route)
			} else {
				assert.Equal(t, http.StatusUnauthorized, w.Code, route)
			}
		}
	}
}
