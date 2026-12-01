//go:build integration

package http

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// entryChunkPattern finds the entry chunk Vite writes into index.html.
var entryChunkPattern = regexp.MustCompile(`<script[^>]+type="module"[^>]+src="/console/(assets/[^"]+\.js)"`)

// TestConsoleAssetsFromBuildAreCompressedAndCached serves a real console build
// through RootHandler's own routes on a ServeMux (without the app's
// middleware) and an HTTP connection, so the precompression step of
// the build and the handler are checked together. It needs console/dist
// (`npm run build` in console/) and is skipped without it.
func TestConsoleAssetsFromBuildAreCompressedAndCached(t *testing.T) {
	dist, err := filepath.Abs(filepath.Join("..", "..", "console", "dist"))
	require.NoError(t, err)
	indexHTML, err := os.ReadFile(filepath.Join(dist, "index.html"))
	if err != nil {
		t.Skipf("no console build at %s: run `npm run build` in console/ first", dist)
	}

	match := entryChunkPattern.FindSubmatch(indexHTML)
	require.NotNil(t, match, "index.html names no module entry chunk")
	entryChunk := string(match[1])
	entryBytes, err := os.ReadFile(filepath.Join(dist, filepath.FromSlash(entryChunk)))
	require.NoError(t, err)
	_, err = os.Stat(filepath.Join(dist, filepath.FromSlash(entryChunk)) + ".gz")
	require.NoError(t, err, "the build wrote no .gz beside the entry chunk")

	mux := http.NewServeMux()
	newConsoleTestHandler(dist).RegisterRoutes(mux)
	server := httptest.NewServer(mux)
	defer server.Close()

	// Setting Accept-Encoding by hand stops the transport from decompressing
	// on its own, so the test sees the encoding the server chose.
	get := func(t *testing.T, path, acceptEncoding string) (*http.Response, []byte) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, server.URL+path, nil)
		require.NoError(t, err)
		if acceptEncoding != "" {
			req.Header.Set("Accept-Encoding", acceptEncoding)
		}
		resp, err := server.Client().Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		var body io.Reader = resp.Body
		if resp.Header.Get("Content-Encoding") == "gzip" {
			zr, err := gzip.NewReader(resp.Body)
			require.NoError(t, err)
			body = zr
		}
		data, err := io.ReadAll(body)
		require.NoError(t, err)
		return resp, data
	}

	t.Run("the entry chunk answers gzip with the immutable header", func(t *testing.T) {
		resp, body := get(t, "/console/"+entryChunk, "gzip, deflate, br")
		require.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Equal(t, "gzip", resp.Header.Get("Content-Encoding"))
		assert.Equal(t, "public, max-age=31536000, immutable", resp.Header.Get("Cache-Control"))
		assert.Contains(t, resp.Header.Get("Content-Type"), "javascript")
		assert.Contains(t, strings.Join(resp.Header.Values("Vary"), ","), "Accept-Encoding")
		assert.Equal(t, entryBytes, body)
	})

	t.Run("the entry chunk answers identity to a client without gzip", func(t *testing.T) {
		resp, body := get(t, "/console/"+entryChunk, "identity")
		require.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Empty(t, resp.Header.Get("Content-Encoding"))
		assert.Equal(t, "public, max-age=31536000, immutable", resp.Header.Get("Cache-Control"))
		assert.Equal(t, entryBytes, body)
	})

	t.Run("index.html is revalidated on every load", func(t *testing.T) {
		for _, path := range []string{"/console/", "/console/workspace/w1/broadcasts"} {
			resp, body := get(t, path, "gzip")
			require.Equal(t, http.StatusOK, resp.StatusCode, path)
			assert.Equal(t, "no-cache", resp.Header.Get("Cache-Control"), path)
			assert.Equal(t, indexHTML, body, path)
		}
	})

	t.Run("a chunk the build does not hold answers 404", func(t *testing.T) {
		resp, body := get(t, "/console/assets/index-00000000.js", "gzip")
		assert.Equal(t, http.StatusNotFound, resp.StatusCode)
		assert.NotContains(t, resp.Header.Get("Cache-Control"), "immutable")
		assert.NotEqual(t, indexHTML, body)
	})
}
