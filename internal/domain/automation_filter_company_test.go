package domain

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// filterNode is a Filter node whose config holds the conditions as a request decodes them.
func filterNode(t *testing.T, conditions string) *AutomationNode {
	t.Helper()
	n := validAutomationNode()
	n.Type = NodeTypeFilter
	n.Config = map[string]interface{}{"continue_node_id": "", "exit_node_id": ""}
	if conditions != "" {
		var decoded interface{}
		require.NoError(t, json.Unmarshal([]byte(conditions), &decoded))
		n.Config["conditions"] = decoded
	}
	return n
}

func TestAutomationNode_Validate_FilterCompanyConditions(t *testing.T) {
	companyLeaf := func(company string) string {
		return `{"kind":"leaf","leaf":{"source":"companies","company":` + company + `}}`
	}
	inBranch := func(leaves ...string) string {
		out := `{"kind":"branch","branch":{"operator":"and","leaves":[`
		for i, leaf := range leaves {
			if i > 0 {
				out += ","
			}
			out += leaf
		}
		return out + `]}}`
	}
	contactLeaf := `{"kind":"leaf","leaf":{"source":"contacts","contact":{"filters":[{"field_name":"country","field_type":"string","operator":"equals","string_values":["FR"]}]}}}`

	tests := []struct {
		name       string
		conditions string
		wantErr    string
	}{
		{name: "no conditions", conditions: ""},
		{name: "a contact condition only", conditions: contactLeaf},
		{name: "a valid company condition", conditions: companyLeaf(`{"operator":"in","scope":"any","filters":[{"field_name":"domain","field_type":"string","operator":"equals","string_values":["acme.com"]}]}`)},
		{name: "a company condition without filters", conditions: companyLeaf(`{"operator":"not_in","scope":"primary"}`)},
		{
			name:       "an invalid domain at the root",
			conditions: companyLeaf(`{"operator":"in","scope":"any","filters":[{"field_name":"domain","field_type":"string","operator":"equals","string_values":["not a domain"]}]}`),
			wantErr:    "invalid company condition",
		},
		{
			name:       "an invalid domain nested in a branch, after a valid contact condition",
			conditions: inBranch(contactLeaf, inBranch(companyLeaf(`{"operator":"in","scope":"any","filters":[{"field_name":"domain","field_type":"string","operator":"not_equals","string_values":["exa mple.com"]}]}`))),
			wantErr:    "invalid company condition",
		},
		{
			name:       "a role operator that needs a value",
			conditions: companyLeaf(`{"operator":"in","scope":"any","role_operator":"equals","role_value":"  "}`),
			wantErr:    "invalid company condition",
		},
		{
			name:       "an unknown scope",
			conditions: companyLeaf(`{"operator":"in","scope":"all"}`),
			wantErr:    "invalid company condition",
		},
		// Left to the run, like the rest of an unfinished draft: the save only refuses what can
		// never run.
		{name: "an incomplete contact condition", conditions: `{"kind":"leaf","leaf":{"source":"contacts","contact":{"filters":[]}}}`},
		{name: "a company leaf without its condition", conditions: `{"kind":"leaf","leaf":{"source":"companies"}}`},
		{name: "conditions that are not a tree", conditions: `"nonsense"`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := filterNode(t, tc.conditions).Validate()
			if tc.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErr)
		})
	}
}

func TestAutomation_Validate_RefusesFilterNodeWithInvalidCompanyCondition(t *testing.T) {
	a := validAutomation()
	node := filterNode(t, `{"kind":"leaf","leaf":{"source":"companies","company":{"operator":"in","scope":"any","filters":[{"field_name":"domain","field_type":"string","operator":"equals","string_values":["-bad-.com"]}]}}}`)
	node.AutomationID = a.ID
	a.Nodes = []*AutomationNode{node}
	a.RootNodeID = node.ID
	err := a.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid node "+node.ID)
	assert.Contains(t, err.Error(), "invalid company condition")
}
