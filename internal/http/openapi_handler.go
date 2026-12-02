package http

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/pkg/logger"
)

// OpenAPIHandler serves, at /api/openapi.json, the OpenAPI document of the API
// the instance runs, so client generators, API gateways and Swagger UI can read
// it from the instance rather than from the repository at the matching tag. The document is public — it is
// published in the repository and describes no customer data — so the route
// takes no authentication.
type OpenAPIHandler struct {
	body     []byte
	gzipBody []byte
	etag     string
	gzipETag string
}

// NewOpenAPIHandler prepares the document once: spec is the bundled
// openapi.json, version the server's version and apiEndpoint its API_ENDPOINT.
//
// The document then names this server's version in info.version, and this
// instance as its only server when apiEndpoint is an absolute http(s) URL. A
// document that cannot be rewritten is served as it is: an exact copy of the
// published spec is still more useful than no spec. An empty spec registers no
// route.
func NewOpenAPIHandler(spec []byte, version, apiEndpoint string, log logger.Logger) *OpenAPIHandler {
	h := &OpenAPIHandler{}
	if len(spec) == 0 {
		return h
	}

	body, err := rewriteOpenAPISpec(spec, version, apiEndpoint)
	if err != nil {
		log.WithField("error", err.Error()).Error("OpenAPI document could not be rewritten; serving it unchanged")
		body = append([]byte(nil), spec...)
	}

	sum := sha256.Sum256(body)
	hash := hex.EncodeToString(sum[:])[:12]
	h.body = body
	h.etag = `"` + hash + `"`
	h.gzipETag = `"` + hash + `-gzip"`
	h.gzipBody = gzipBytes(body)
	return h
}

// RegisterRoutes registers the public document route when there is a document.
func (h *OpenAPIHandler) RegisterRoutes(mux *http.ServeMux) {
	if len(h.body) == 0 {
		return
	}
	// A literal, so the audit route classification test finds it.
	mux.Handle("/api/openapi.json", http.HandlerFunc(h.handle))
}

// handle writes the precomputed document in the encoding the client accepts.
// Like serveSDK it does not use http.ServeContent, so no range is advertised and
// a slice of the gzip body can never reach a client expecting identity.
func (h *OpenAPIHandler) handle(w http.ResponseWriter, r *http.Request) {
	if !allowGetHead(w, r) {
		return
	}

	body, etag, encoding := h.body, h.etag, ""
	if h.gzipBody != nil && acceptsGzip(r.Header.Get("Accept-Encoding")) {
		body, etag, encoding = h.gzipBody, h.gzipETag, "gzip"
	}

	// Set before the 304 return, which must carry them too. The document is the
	// same for every caller, so any origin may read it, and without credentials:
	// a Swagger UI on another site must load it even when CORS_ALLOW_ORIGIN pins
	// the global middleware to the console.
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	// Revalidate every time: the ETag makes that a 304, and a client never keeps
	// the previous release's document after an upgrade.
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Del("Access-Control-Allow-Credentials")
	w.Header().Add("Vary", "Accept-Encoding")
	w.Header().Set("ETag", etag)

	if etagMatches(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}

	if encoding != "" {
		w.Header().Set("Content-Encoding", encoding)
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(body)
}

// openAPIServer is one entry of the document's servers list.
type openAPIServer struct {
	URL         string `json:"url"`
	Description string `json:"description"`
}

// rewriteOpenAPISpec returns spec with info.version set to version and servers
// set to apiEndpoint, each only when given, indented with two spaces like the
// committed file. Keys keep their order and every other value its content.
func rewriteOpenAPISpec(spec []byte, version, apiEndpoint string) ([]byte, error) {
	top := map[string]json.RawMessage{}

	if version != "" {
		var info json.RawMessage = []byte("{}")
		existing, err := jsonObjectValue(spec, "info")
		if err != nil {
			return nil, err
		}
		if existing != nil {
			info = existing
		}
		v, err := marshalNoEscape(version)
		if err != nil {
			return nil, err
		}
		info, err = replaceJSONObjectKeys(info, []string{"version"}, map[string]json.RawMessage{"version": v})
		if err != nil {
			return nil, fmt.Errorf("info: %w", err)
		}
		top["info"] = info
	}

	if server, ok := instanceServerURL(apiEndpoint); ok {
		servers, err := marshalNoEscape([]openAPIServer{{URL: server, Description: "This Notifuse instance"}})
		if err != nil {
			return nil, err
		}
		top["servers"] = servers
	}

	out, err := replaceJSONObjectKeys(spec, []string{"info", "servers"}, top)
	if err != nil {
		return nil, err
	}
	var indented bytes.Buffer
	if err := json.Indent(&indented, out, "", "  "); err != nil {
		return nil, err
	}
	return indented.Bytes(), nil
}

// instanceServerURL returns the canonical form of API_ENDPOINT, the address the
// server is reached at and the base of every path in the document, when it is
// an http(s) URL; config.js derives MCP_URL with the same function.
func instanceServerURL(apiEndpoint string) (string, bool) {
	if strings.TrimSpace(apiEndpoint) == "" {
		return "", false
	}
	canonical, err := domain.CanonicalAPIEndpoint(apiEndpoint)
	if err != nil {
		return "", false
	}
	return canonical.URL, true
}

func marshalNoEscape(v interface{}) (json.RawMessage, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// jsonObjectValue returns the raw value of key in the JSON object raw, or nil
// when the key is absent.
func jsonObjectValue(raw []byte, key string) (json.RawMessage, error) {
	var found json.RawMessage
	err := walkJSONObject(raw, func(k string, v json.RawMessage) error {
		if k == key {
			found = v
		}
		return nil
	})
	return found, err
}

// replaceJSONObjectKeys rewrites the JSON object raw compactly, in its own key
// order, with the values of replacements in place of the existing ones; a
// replacement whose key is absent is appended, in the order of keys. A key
// being replaced that the object holds twice is refused, since which value wins
// would be up to the reader.
func replaceJSONObjectKeys(raw []byte, keys []string, replacements map[string]json.RawMessage) ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	seen := map[string]bool{}
	first := true
	write := func(k string, v json.RawMessage) error {
		if !first {
			buf.WriteByte(',')
		}
		first = false
		name, err := marshalNoEscape(k)
		if err != nil {
			return err
		}
		buf.Write(name)
		buf.WriteByte(':')
		return json.Compact(&buf, v)
	}

	err := walkJSONObject(raw, func(k string, v json.RawMessage) error {
		if replacement, ok := replacements[k]; ok {
			if seen[k] {
				return fmt.Errorf("duplicate key %q", k)
			}
			seen[k] = true
			v = replacement
		}
		return write(k, v)
	})
	if err != nil {
		return nil, err
	}

	for _, k := range keys {
		if replacement, ok := replacements[k]; ok && !seen[k] {
			if err := write(k, replacement); err != nil {
				return nil, err
			}
		}
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

// walkJSONObject calls fn for each member of the JSON object raw, in document
// order, and refuses anything that is not exactly one object.
func walkJSONObject(raw []byte, fn func(key string, value json.RawMessage) error) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if tok != json.Delim('{') {
		return errors.New("not a JSON object")
	}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		key, ok := tok.(string)
		if !ok {
			return errors.New("object key is not a string")
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return err
		}
		if err := fn(key, value); err != nil {
			return err
		}
	}
	if _, err := dec.Token(); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("data after the JSON object")
	}
	return nil
}
