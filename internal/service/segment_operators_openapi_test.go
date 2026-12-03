package service

import (
	"encoding/json"
	"os"
	"sort"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestOpenAPISegmentFilterOperatorsMatchQueryBuilder pins the operators the API
// reference lists for a segment filter to the query builder's whitelist, in both
// directions. The builder is where an operator is accepted or refused (the tree's
// own validation does not check it), so it is the list a client must see.
//
// A failure is fixed in openapi/components/schemas/segment.yaml, then
// `make openapi-bundle`; never by editing openapi.json.
func TestOpenAPISegmentFilterOperatorsMatchQueryBuilder(t *testing.T) {
	raw, err := os.ReadFile("../../openapi.json")
	require.NoError(t, err, "cannot read the generated OpenAPI bundle; run `make openapi-bundle`")

	var spec struct {
		Components struct {
			Schemas map[string]struct {
				Properties map[string]struct {
					Enum []string `json:"enum"`
				} `json:"properties"`
			} `json:"schemas"`
		} `json:"components"`
	}
	require.NoError(t, json.Unmarshal(raw, &spec))

	filter, ok := spec.Components.Schemas["SegmentDimensionFilter"]
	require.True(t, ok, "openapi.json has no SegmentDimensionFilter schema")
	documented := append([]string(nil), filter.Properties["operator"].Enum...)
	sort.Strings(documented)

	var accepted []string
	for operator := range NewQueryBuilder().allowedOperators {
		accepted = append(accepted, operator)
	}
	sort.Strings(accepted)
	require.NotEmpty(t, accepted)

	require.Equal(t, accepted, documented,
		"SegmentDimensionFilter.operator must list exactly the operators the query builder accepts")
}
