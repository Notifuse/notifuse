package http

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// The route half of the OpenAPI drift guard for the list, segment, automation,
// contact-list and company handlers. openapi.json is what customers generate their clients from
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
	"company_handler.go",
}

var muxRoutePattern = regexp.MustCompile(`\.Handle(?:Func)?\(\s*"(/api/[^"]+)"`)

// documentedRoutePrefixes are the route families these handlers own, for the
// reverse check: a path the bundle publishes under one of them must be served.
var documentedRoutePrefixes = []string{"/api/lists.", "/api/segments.", "/api/automations.", "/api/contactLists.", "/api/companies."}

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

var muxHandlerPattern = regexp.MustCompile(`\.Handle(?:Func)?\(\s*"(/api/[^"]+)"[^\n]*HandlerFunc\(h\.(\w+)\)`)

// handlerMethods reads, for each method of the handler type in file, the
// http.Method* constants its body refers to: the method its guard accepts.
func handlerMethods(t *testing.T, file string) map[string][]string {
	t.Helper()
	parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
	require.NoError(t, err)
	methods := map[string][]string{}
	for _, decl := range parsed.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv == nil || fn.Body == nil {
			continue
		}
		seen := map[string]bool{}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "http" && strings.HasPrefix(sel.Sel.Name, "Method") {
				name := strings.ToLower(strings.TrimPrefix(sel.Sel.Name, "Method"))
				if !seen[name] {
					seen[name] = true
					methods[fn.Name.Name] = append(methods[fn.Name.Name], name)
				}
			}
			return true
		})
	}
	return methods
}

// TestOpenAPIDocumentsTheMethodEachHandlerAccepts reads the method each route's
// handler checks for in its source, and requires the bundle to publish that
// method and no other on the path: the server answers any other one with 405,
// so a client generated from a wrong method fails on every call.
func TestOpenAPIDocumentsTheMethodEachHandlerAccepts(t *testing.T) {
	raw, err := os.ReadFile("../../openapi.json")
	require.NoError(t, err, "cannot read the generated OpenAPI bundle; run `make openapi-bundle`")

	var spec struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	require.NoError(t, json.Unmarshal(raw, &spec))

	for _, file := range documentedHandlerFiles {
		t.Run(file, func(t *testing.T) {
			source, err := os.ReadFile(file)
			require.NoError(t, err)
			methods := handlerMethods(t, file)

			routes := muxHandlerPattern.FindAllStringSubmatch(string(source), -1)
			require.Len(t, routes, len(muxRoutePattern.FindAllStringSubmatch(string(source), -1)),
				"%s registers a route whose handler this test cannot name; it would go unchecked", file)

			for _, route := range routes {
				path, handler := route[1], route[2]
				accepted := methods[handler]
				require.Lenf(t, accepted, 1, "%s: handler %s should check exactly one HTTP method, found %v", path, handler, accepted)

				var published []string
				for key := range spec.Paths[path] {
					switch key {
					case "get", "post", "put", "patch", "delete", "head", "options", "trace":
						published = append(published, key)
					}
				}
				require.Equalf(t, accepted, published, "%s: the handler accepts %s, but openapi.json publishes %v", path, strings.ToUpper(accepted[0]), published)
			}
		})
	}
}
