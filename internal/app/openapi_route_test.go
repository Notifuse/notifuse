package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Notifuse/notifuse/config"
	pkgDatabase "github.com/Notifuse/notifuse/pkg/database"
	pkgmocks "github.com/Notifuse/notifuse/pkg/mocks"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The instance publishes its OpenAPI document, naming its own version and
// address, without authentication.
func TestInitHandlersServesTheOpenAPISpec(t *testing.T) {
	doc := servedOpenAPIDocument(t, config.VERSION, "https://emails.example.com")
	assert.Equal(t, config.VERSION, doc.Info.Version)
	require.Len(t, doc.Servers, 1)
	assert.Equal(t, "https://emails.example.com", doc.Servers[0].URL)
}

// The document describes the build: a VERSION environment variable such as
// "44.0-custom", or none at all, does not change the version it names.
func TestInitHandlersServesTheOpenAPISpecWithTheBuildVersion(t *testing.T) {
	for _, configured := range []string{"", "44.0-custom"} {
		doc := servedOpenAPIDocument(t, configured, "")
		assert.Equal(t, config.VERSION, doc.Info.Version, "configured version %q", configured)
	}
	doc := servedOpenAPIDocument(t, "", "")
	require.Len(t, doc.Servers, 1)
	assert.Equal(t, "https://{notifuseDomain}", doc.Servers[0].URL, "the document's own server without an API endpoint")
}

type openAPIRouteDocument struct {
	Info    struct{ Version string } `json:"info"`
	Servers []struct{ URL string }   `json:"servers"`
}

func servedOpenAPIDocument(t *testing.T, version, apiEndpoint string) openAPIRouteDocument {
	t.Helper()
	mockDB, _, err := setupTestDBMock()
	require.NoError(t, err)
	defer func() { _ = mockDB.Close() }()

	cfg := createTestConfig()
	cfg.Version = version
	cfg.APIEndpoint = apiEndpoint
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockLogger := pkgmocks.NewMockLogger(ctrl)
	mockLogger.EXPECT().WithField(gomock.Any(), gomock.Any()).Return(mockLogger).AnyTimes()
	mockLogger.EXPECT().WithFields(gomock.Any()).Return(mockLogger).AnyTimes()
	mockLogger.EXPECT().Info(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Warn(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Error(gomock.Any()).Times(0)
	mockLogger.EXPECT().Fatal(gomock.Any()).AnyTimes()

	app := NewApp(cfg, WithLogger(mockLogger), WithMockDB(mockDB))
	require.NoError(t, pkgDatabase.InitializeConnectionManager(cfg, mockDB))
	defer pkgDatabase.ResetConnectionManager()
	require.NoError(t, app.InitRepositories())
	require.NoError(t, app.InitServices())
	require.NoError(t, app.InitHandlers())

	_, pattern := app.GetMux().Handler(httptest.NewRequest(http.MethodGet, "/api/openapi.json", nil))
	assert.Equal(t, "/api/openapi.json", pattern)

	rec := httptest.NewRecorder()
	app.GetMux().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/openapi.json", nil))
	require.Equal(t, http.StatusOK, rec.Code)

	var doc openAPIRouteDocument
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &doc))
	return doc
}
