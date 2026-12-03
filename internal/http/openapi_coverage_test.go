package http

import (
	"encoding/json"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// The route half of the OpenAPI drift guard for the list, segment, automation and
// contact-list handlers. openapi.json is what customers generate their clients from
// and what the API reference renders, and a route these handlers register without
// a path item there is one an integration cannot find. Reading the handler source
// rather than a hand-kept table is the point: a route added to one of these files
// fails here until it is documented.
//
// A failure is fixed in openapi/paths/*.yaml, then `make openapi-bundle`; never by
// editing openapi.json.

// documentedHandlerFiles are the handlers whose every route must be published.
var documentedHandlerFiles = []string{
	"list_handler.go",
	"segment_handler.go",
	"automation_handler.go",
	"contact_list_handler.go",
}

var muxRoutePattern = regexp.MustCompile(`\.Handle(?:Func)?\(\s*"(/api/[^"]+)"`)

// documentedRoutePrefixes are the route families these handlers own, for the
// reverse check: a path the bundle publishes under one of them must be served.
var documentedRoutePrefixes = []string{"/api/lists.", "/api/segments.", "/api/automations.", "/api/contactLists."}

func TestOpenAPIDocumentsEveryRouteOfTheseHandlers(t *testing.T) {
	raw, err := os.ReadFile("../../openapi.json")
	require.NoError(t, err, "cannot read the generated OpenAPI bundle; run `make openapi-bundle`")

	var spec struct {
		Paths map[string]json.RawMessage `json:"paths"`
	}
	require.NoError(t, json.Unmarshal(raw, &spec))

	served := map[string]bool{}
	for _, file := range documentedHandlerFiles {
		t.Run(file, func(t *testing.T) {
			source, err := os.ReadFile(file)
			require.NoError(t, err)

			matches := muxRoutePattern.FindAllStringSubmatch(string(source), -1)
			require.NotEmpty(t, matches, "%s registers no route the pattern recognises; the guard would pass without checking anything", file)

			var missing []string
			for _, m := range matches {
				served[m[1]] = true
				if _, ok := spec.Paths[m[1]]; !ok {
					missing = append(missing, m[1])
				}
			}
			sort.Strings(missing)
			require.Empty(t, missing, "%s registers routes that openapi.json does not publish", file)
		})
	}

	// The other way round: a documented path of these families that no handler
	// serves would send integrations to a 404.
	var unserved []string
	for path := range spec.Paths {
		for _, prefix := range documentedRoutePrefixes {
			if strings.HasPrefix(path, prefix) && !served[path] {
				unserved = append(unserved, path)
			}
		}
	}
	sort.Strings(unserved)
	require.Empty(t, unserved, "openapi.json publishes routes these handlers do not serve")
}
