package http

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	notifuse "github.com/Notifuse/notifuse"
	"github.com/Notifuse/notifuse/pkg/logger"
	pkgmocks "github.com/Notifuse/notifuse/pkg/mocks"
)

const openAPITestSpec = `{
  "openapi": "3.0.3",
  "info": {
    "title": "Notifuse API",
    "version": "1.0.0",
    "contact": {"name": "Support"}
  },
  "servers": [
    {"url": "https://{notifuseDomain}"}
  ],
  "paths": {
    "/api/contacts.list": {"get": {"summary": "List <contacts> & more"}}
  },
  "components": {}
}`

// topLevelKeys returns the keys of a JSON object in document order.
func topLevelKeys(t *testing.T, raw []byte) []string {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	require.NoError(t, err)
	require.Equal(t, json.Delim('{'), tok)
	var keys []string
	for dec.More() {
		tok, err := dec.Token()
		require.NoError(t, err)
		keys = append(keys, tok.(string))
		var skip json.RawMessage
		require.NoError(t, dec.Decode(&skip))
	}
	return keys
}

func objectAt(t *testing.T, raw []byte, key string) json.RawMessage {
	t.Helper()
	var doc map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &doc))
	return doc[key]
}

func TestRewriteOpenAPISpec(t *testing.T) {
	t.Run("sets the version and the instance's server", func(t *testing.T) {
		out, err := rewriteOpenAPISpec([]byte(openAPITestSpec), "45.1", "https://emails.example.com/")
		require.NoError(t, err)

		var doc struct {
			Info struct {
				Title   string `json:"title"`
				Version string `json:"version"`
			} `json:"info"`
			Servers []openAPIServer `json:"servers"`
		}
		require.NoError(t, json.Unmarshal(out, &doc))
		assert.Equal(t, "45.1", doc.Info.Version)
		assert.Equal(t, "Notifuse API", doc.Info.Title)
		assert.Equal(t, []openAPIServer{{URL: "https://emails.example.com", Description: "This Notifuse instance"}}, doc.Servers)
	})

	t.Run("keeps the order of the top-level and info keys", func(t *testing.T) {
		out, err := rewriteOpenAPISpec([]byte(openAPITestSpec), "45.1", "https://emails.example.com")
		require.NoError(t, err)
		assert.Equal(t, []string{"openapi", "info", "servers", "paths", "components"}, topLevelKeys(t, out))
		assert.Equal(t, []string{"title", "version", "contact"}, topLevelKeys(t, objectAt(t, out, "info")))
	})

	t.Run("leaves every other value as it was", func(t *testing.T) {
		out, err := rewriteOpenAPISpec([]byte(openAPITestSpec), "45.1", "https://emails.example.com")
		require.NoError(t, err)
		assert.JSONEq(t, string(objectAt(t, []byte(openAPITestSpec), "paths")), string(objectAt(t, out, "paths")))
		assert.Contains(t, string(out), "List <contacts> & more", "HTML characters are not escaped")
		assert.True(t, strings.HasPrefix(string(out), "{\n  \"openapi\": \"3.0.3\",\n  \"info\": {\n    \"title\""), "indented with two spaces")
	})

	t.Run("does not escape an endpoint's HTML characters", func(t *testing.T) {
		out, err := rewriteOpenAPISpec([]byte(openAPITestSpec), "45.1", "https://emails.example.com/a&b")
		require.NoError(t, err)
		assert.Contains(t, string(out), `"url": "https://emails.example.com/a&b"`)
	})

	t.Run("keeps the document's version when the server has none", func(t *testing.T) {
		out, err := rewriteOpenAPISpec([]byte(openAPITestSpec), "", "https://emails.example.com")
		require.NoError(t, err)
		assert.Contains(t, string(objectAt(t, out, "info")), `"version": "1.0.0"`)
	})

	for _, endpoint := range []string{"", "   ", "/relative", "emails.example.com", "ftp://emails.example.com", "https://", "http://[::1"} {
		t.Run("keeps the document's servers for endpoint "+strconv.Quote(endpoint), func(t *testing.T) {
			out, err := rewriteOpenAPISpec([]byte(openAPITestSpec), "45.1", endpoint)
			require.NoError(t, err)
			var servers []openAPIServer
			require.NoError(t, json.Unmarshal(objectAt(t, out, "servers"), &servers))
			assert.Equal(t, []openAPIServer{{URL: "https://{notifuseDomain}"}}, servers)
		})
	}

	t.Run("names the endpoint in its canonical form", func(t *testing.T) {
		out, err := rewriteOpenAPISpec([]byte(openAPITestSpec), "45.1", " HTTPS://user:pw@Emails.Example.com:443/notifuse/?q=1#top ")
		require.NoError(t, err)
		assert.Contains(t, string(out), `"url": "https://emails.example.com/notifuse"`)
	})

	t.Run("changes nothing else in the shipped document", func(t *testing.T) {
		out, err := rewriteOpenAPISpec(notifuse.OpenAPISpec(), "", "")
		require.NoError(t, err)
		assert.Equal(t, notifuse.OpenAPISpec(), out, "a rewrite with nothing to set reproduces the bundled file byte for byte")
	})

	t.Run("accepts an http endpoint", func(t *testing.T) {
		out, err := rewriteOpenAPISpec([]byte(openAPITestSpec), "45.1", "http://localhost:8080")
		require.NoError(t, err)
		assert.Contains(t, string(out), `"url": "http://localhost:8080"`)
	})

	t.Run("adds servers and info when the document has none", func(t *testing.T) {
		out, err := rewriteOpenAPISpec([]byte(`{"openapi":"3.0.3","paths":{}}`), "45.1", "https://emails.example.com")
		require.NoError(t, err)
		assert.Equal(t, []string{"openapi", "paths", "info", "servers"}, topLevelKeys(t, out))
		assert.JSONEq(t, `{"version":"45.1"}`, string(objectAt(t, out, "info")))
	})

	for name, spec := range map[string]string{
		"malformed JSON":         `{"openapi": "3.0.3",`,
		"an array":               `[1, 2]`,
		"info that is a string":  `{"openapi":"3.0.3","info":"nope"}`,
		"trailing data":          `{"openapi":"3.0.3"} {}`,
		"empty input":            ``,
		"duplicate replaced key": `{"info":{"version":"1"},"info":{"version":"2"}}`,
	} {
		t.Run("refuses "+name, func(t *testing.T) {
			_, err := rewriteOpenAPISpec([]byte(spec), "45.1", "https://emails.example.com")
			assert.Error(t, err)
		})
	}
}

func newOpenAPIMux(t *testing.T, spec []byte) (*OpenAPIHandler, *http.ServeMux) {
	t.Helper()
	h := NewOpenAPIHandler(spec, "45.1", "https://emails.example.com", logger.NewLogger())
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)
	return h, mux
}

func serveOpenAPI(mux http.Handler, method string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/api/openapi.json", nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func TestOpenAPIHandler(t *testing.T) {
	want, err := rewriteOpenAPISpec([]byte(openAPITestSpec), "45.1", "https://emails.example.com")
	require.NoError(t, err)

	t.Run("GET answers the rewritten document", func(t *testing.T) {
		_, mux := newOpenAPIMux(t, []byte(openAPITestSpec))
		rec := serveOpenAPI(mux, http.MethodGet, nil)

		assert.Equal(t, http.StatusOK, rec.Code)
		assert.Equal(t, want, rec.Body.Bytes())
		assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))
		assert.Equal(t, "nosniff", rec.Header().Get("X-Content-Type-Options"))
		assert.Equal(t, strconv.Itoa(len(want)), rec.Header().Get("Content-Length"))
		assert.Equal(t, "no-cache", rec.Header().Get("Cache-Control"))
		assert.Equal(t, "*", rec.Header().Get("Access-Control-Allow-Origin"))
		assert.Contains(t, rec.Header().Values("Vary"), "Accept-Encoding")
		assert.Empty(t, rec.Header().Get("Content-Encoding"))
		assert.Empty(t, rec.Header().Get("Accept-Ranges"))
		assert.Regexp(t, `^"[0-9a-f]{12}"$`, rec.Header().Get("ETag"))
	})

	t.Run("overrides the credentialed CORS answer of the middleware", func(t *testing.T) {
		_, mux := newOpenAPIMux(t, []byte(openAPITestSpec))
		pinned := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Access-Control-Allow-Origin", "https://console.example.com")
			w.Header().Set("Access-Control-Allow-Credentials", "true")
			mux.ServeHTTP(w, r)
		})
		for _, headers := range []map[string]string{nil, {"If-None-Match": "*"}} {
			rec := serveOpenAPI(pinned, http.MethodGet, headers)
			assert.Equal(t, "*", rec.Header().Get("Access-Control-Allow-Origin"))
			assert.Empty(t, rec.Header().Values("Access-Control-Allow-Credentials"))
		}
	})

	t.Run("gzip when the client accepts it", func(t *testing.T) {
		_, mux := newOpenAPIMux(t, []byte(openAPITestSpec))
		identity := serveOpenAPI(mux, http.MethodGet, nil)
		rec := serveOpenAPI(mux, http.MethodGet, map[string]string{"Accept-Encoding": "br, gzip"})

		assert.Equal(t, http.StatusOK, rec.Code)
		assert.Equal(t, "gzip", rec.Header().Get("Content-Encoding"))
		assert.Equal(t, strconv.Itoa(rec.Body.Len()), rec.Header().Get("Content-Length"))
		assert.Equal(t, strings.TrimSuffix(identity.Header().Get("ETag"), `"`)+`-gzip"`, rec.Header().Get("ETag"))
		zr, err := gzip.NewReader(rec.Body)
		require.NoError(t, err)
		plain, err := io.ReadAll(zr)
		require.NoError(t, err)
		assert.Equal(t, want, plain)
	})

	t.Run("identity when the client refuses gzip", func(t *testing.T) {
		_, mux := newOpenAPIMux(t, []byte(openAPITestSpec))
		rec := serveOpenAPI(mux, http.MethodGet, map[string]string{"Accept-Encoding": "gzip;q=0"})
		assert.Empty(t, rec.Header().Get("Content-Encoding"))
		assert.Equal(t, want, rec.Body.Bytes())
	})

	t.Run("HEAD answers GET's headers without a body", func(t *testing.T) {
		_, mux := newOpenAPIMux(t, []byte(openAPITestSpec))
		for _, enc := range []string{"", "gzip"} {
			get := serveOpenAPI(mux, http.MethodGet, map[string]string{"Accept-Encoding": enc})
			head := serveOpenAPI(mux, http.MethodHead, map[string]string{"Accept-Encoding": enc})
			assert.Equal(t, http.StatusOK, head.Code)
			assert.Zero(t, head.Body.Len())
			for _, h := range []string{"Content-Type", "Content-Length", "Content-Encoding", "ETag", "Cache-Control", "Access-Control-Allow-Origin"} {
				assert.Equal(t, get.Header().Get(h), head.Header().Get(h), "%s with Accept-Encoding %q", h, enc)
			}
		}
	})

	t.Run("304 when the client holds the current version", func(t *testing.T) {
		_, mux := newOpenAPIMux(t, []byte(openAPITestSpec))
		for _, enc := range []string{"", "gzip"} {
			etag := serveOpenAPI(mux, http.MethodGet, map[string]string{"Accept-Encoding": enc}).Header().Get("ETag")
			rec := serveOpenAPI(mux, http.MethodGet, map[string]string{"Accept-Encoding": enc, "If-None-Match": etag})
			assert.Equal(t, http.StatusNotModified, rec.Code)
			assert.Zero(t, rec.Body.Len())
			assert.Equal(t, etag, rec.Header().Get("ETag"))
			assert.Equal(t, "*", rec.Header().Get("Access-Control-Allow-Origin"))
			assert.Empty(t, rec.Header().Get("Content-Encoding"))
		}
		rec := serveOpenAPI(mux, http.MethodGet, map[string]string{"If-None-Match": `"000000000000"`})
		assert.Equal(t, http.StatusOK, rec.Code)
	})

	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		t.Run(method+" is refused", func(t *testing.T) {
			_, mux := newOpenAPIMux(t, []byte(openAPITestSpec))
			rec := serveOpenAPI(mux, method, nil)
			assert.Equal(t, http.StatusMethodNotAllowed, rec.Code)
			assert.Equal(t, "GET, HEAD", rec.Header().Get("Allow"))
		})
	}

	t.Run("serves a document it cannot rewrite as it is, and logs it", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		log := pkgmocks.NewMockLogger(ctrl)
		log.EXPECT().WithField("error", gomock.Any()).Return(log)
		log.EXPECT().Error(gomock.Any())

		broken := []byte(`{"openapi": "3.0.3", "info": "nope"}`)
		h := NewOpenAPIHandler(broken, "45.1", "https://emails.example.com", log)
		mux := http.NewServeMux()
		h.RegisterRoutes(mux)
		rec := serveOpenAPI(mux, http.MethodGet, nil)
		assert.Equal(t, http.StatusOK, rec.Code)
		assert.Equal(t, broken, rec.Body.Bytes())
	})

	t.Run("registers no route without a document", func(t *testing.T) {
		_, mux := newOpenAPIMux(t, nil)
		_, pattern := mux.Handler(httptest.NewRequest(http.MethodGet, "/api/openapi.json", nil))
		assert.Empty(t, pattern)
	})

	t.Run("the shipped document comes out valid, with the instance's version and address", func(t *testing.T) {
		_, mux := newOpenAPIMux(t, notifuse.OpenAPISpec())
		rec := serveOpenAPI(mux, http.MethodGet, nil)
		require.Equal(t, http.StatusOK, rec.Code)

		var doc struct {
			Info    struct{ Version string }   `json:"info"`
			Servers []openAPIServer            `json:"servers"`
			Paths   map[string]json.RawMessage `json:"paths"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &doc))
		assert.Equal(t, "45.1", doc.Info.Version)
		assert.Equal(t, "https://emails.example.com", doc.Servers[0].URL)

		var original struct {
			Paths map[string]json.RawMessage `json:"paths"`
		}
		require.NoError(t, json.Unmarshal(notifuse.OpenAPISpec(), &original))
		assert.Equal(t, len(original.Paths), len(doc.Paths))
		assert.Contains(t, doc.Paths, "/api/transactional.send")
	})
}
