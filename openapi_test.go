package notifuse

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The binary serves the very document `make openapi-bundle` writes, so an
// instance always describes the API it runs.
func TestOpenAPISpecIsTheBundledDocument(t *testing.T) {
	onDisk, err := os.ReadFile("openapi.json")
	require.NoError(t, err)

	spec := OpenAPISpec()
	require.NotEmpty(t, spec)
	assert.Equal(t, onDisk, spec)

	var doc struct {
		OpenAPI string                     `json:"openapi"`
		Paths   map[string]json.RawMessage `json:"paths"`
	}
	require.NoError(t, json.Unmarshal(spec, &doc))
	assert.True(t, strings.HasPrefix(doc.OpenAPI, "3."), "openapi version %q", doc.OpenAPI)
	assert.Contains(t, doc.Paths, "/api/transactional.send")
}

// A caller that edits what it got cannot change what the next caller gets.
func TestOpenAPISpecReturnsACopy(t *testing.T) {
	first := OpenAPISpec()
	first[0] = 'X'
	assert.Equal(t, byte('{'), OpenAPISpec()[0])
}
