package integration

import (
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	notifuse "github.com/Notifuse/notifuse"
	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/app"
	"github.com/Notifuse/notifuse/tests/testutil"
)

type servedOpenAPISpec struct {
	Info struct {
		Version string `json:"version"`
	} `json:"info"`
	Servers []struct {
		URL string `json:"url"`
	} `json:"servers"`
	Paths map[string]json.RawMessage `json:"paths"`
}

// getOpenAPISpec asks the running server for its document, without credentials
// and without the transparent decompression of the default client.
func getOpenAPISpec(t *testing.T, baseURL string, headers map[string]string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, baseURL+"/api/openapi.json", nil)
	require.NoError(t, err)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	client := &http.Client{Transport: &http.Transport{DisableCompression: true}}
	resp, err := client.Do(req)
	require.NoError(t, err)
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

func decodeServedOpenAPISpec(t *testing.T, body io.Reader) servedOpenAPISpec {
	t.Helper()
	var doc servedOpenAPISpec
	require.NoError(t, json.NewDecoder(body).Decode(&doc))
	return doc
}

func TestOpenAPISpecIsServedByTheInstance(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	var original servedOpenAPISpec
	require.NoError(t, json.Unmarshal(notifuse.OpenAPISpec(), &original))

	t.Run("names the instance as its server, with the running version", func(t *testing.T) {
		suite := testutil.NewIntegrationTestSuite(t, func(cfg *config.Config) testutil.AppInterface {
			cfg.APIEndpoint = "https://emails.example.com/"
			return app.NewApp(cfg)
		})
		defer func() { suite.Cleanup() }()

		resp := getOpenAPISpec(t, suite.ServerManager.GetURL(), nil)
		require.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Equal(t, "application/json", resp.Header.Get("Content-Type"))
		assert.Equal(t, "*", resp.Header.Get("Access-Control-Allow-Origin"))
		assert.Empty(t, resp.Header.Get("Access-Control-Allow-Credentials"))

		doc := decodeServedOpenAPISpec(t, resp.Body)
		assert.Equal(t, config.VERSION, doc.Info.Version)
		require.Len(t, doc.Servers, 1)
		assert.Equal(t, "https://emails.example.com", doc.Servers[0].URL)
		assert.Equal(t, len(original.Paths), len(doc.Paths))
		assert.Contains(t, doc.Paths, "/api/transactional.send")
	})

	t.Run("keeps the document's server when no API endpoint is set, and serves gzip and 304", func(t *testing.T) {
		suite := testutil.NewIntegrationTestSuite(t, func(cfg *config.Config) testutil.AppInterface {
			return app.NewApp(cfg)
		})
		defer func() { suite.Cleanup() }()
		baseURL := suite.ServerManager.GetURL()

		resp := getOpenAPISpec(t, baseURL, map[string]string{"Accept-Encoding": "gzip"})
		require.Equal(t, http.StatusOK, resp.StatusCode)
		require.Equal(t, "gzip", resp.Header.Get("Content-Encoding"))
		zr, err := gzip.NewReader(resp.Body)
		require.NoError(t, err)
		doc := decodeServedOpenAPISpec(t, zr)
		assert.Equal(t, config.VERSION, doc.Info.Version)
		assert.Equal(t, original.Servers, doc.Servers)

		etag := resp.Header.Get("ETag")
		require.NotEmpty(t, etag)
		again := getOpenAPISpec(t, baseURL, map[string]string{"Accept-Encoding": "gzip", "If-None-Match": etag})
		assert.Equal(t, http.StatusNotModified, again.StatusCode)
	})
}
