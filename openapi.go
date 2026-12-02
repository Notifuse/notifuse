// Package notifuse holds what the server ships from the repository root.
//
// It lives at the root because //go:embed cannot reach a parent directory, and
// openapi.json stays where `make openapi-bundle` writes it.
package notifuse

import _ "embed"

//go:embed openapi.json
var openAPISpec []byte

// OpenAPISpec returns the OpenAPI document of this build's API, as bundled from
// openapi/ by `make openapi-bundle`. Each call returns its own copy.
func OpenAPISpec() []byte {
	return append([]byte(nil), openAPISpec...)
}
