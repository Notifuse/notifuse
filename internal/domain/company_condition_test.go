package domain

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func companyFilter(field, fieldType, operator string, values ...string) *DimensionFilter {
	return &DimensionFilter{FieldName: field, FieldType: fieldType, Operator: operator, StringValues: values}
}

func TestCompanyConditionValidateOperatorScopeAndRole(t *testing.T) {
	operators := map[string]bool{"in": true, "not_in": true, "": false, "maybe": false}
	scopes := map[string]bool{"any": true, "primary": true, "": false, "all": false}
	type role struct {
		operator *string
		needs    bool // contains and equals take a value
		valid    bool
	}
	roles := map[string]role{
		"absent":     {nil, false, true},
		"empty":      {strPtr(""), false, true},
		"any":        {strPtr("any"), false, true},
		"contains":   {strPtr("contains"), true, true},
		"equals":     {strPtr("equals"), true, true},
		"is_not_set": {strPtr("is_not_set"), false, true},
		"unknown":    {strPtr("not_equals"), false, false},
	}
	type value struct {
		value  *string
		filled bool
		valid  bool // whether the value itself is acceptable when one is needed
	}
	values := map[string]value{
		"absent":      {nil, false, false},
		"empty":       {strPtr(""), false, false},
		"blank":       {strPtr("   "), false, false},
		"value":       {strPtr("achat"), true, true},
		"max length":  {strPtr(strings.Repeat("a", MaxContactCompanyRoleLength)), true, true},
		"over length": {strPtr(strings.Repeat("a", MaxContactCompanyRoleLength+1)), true, false},
	}

	for op, opValid := range operators {
		for scope, scopeValid := range scopes {
			for roleName, r := range roles {
				for valueName, v := range values {
					name := fmt.Sprintf("operator=%q scope=%q role=%s value=%s", op, scope, roleName, valueName)
					t.Run(name, func(t *testing.T) {
						c := &CompanyCondition{Operator: op, Scope: scope, RoleOperator: r.operator, RoleValue: v.value}
						want := opValid && scopeValid && r.valid
						if r.valid {
							if r.needs {
								want = want && v.filled && v.valid
							} else {
								// A value is refused when the role operator takes none.
								want = want && !v.filled
							}
						}
						err := c.Validate()
						if want {
							assert.NoError(t, err)
						} else {
							assert.Error(t, err)
						}
					})
				}
			}
		}
	}
}

func TestCompanyConditionValidateFilters(t *testing.T) {
	base := func(filters ...*DimensionFilter) *CompanyCondition {
		return &CompanyCondition{Operator: "in", Scope: "any", Filters: filters}
	}

	t.Run("every field with its own type and an operator of that type", func(t *testing.T) {
		for name, field := range CompanyFilterFields {
			var f *DimensionFilter
			switch field.Type {
			case "string":
				f = companyFilter(name, "string", "equals", "x.com")
			case "number":
				f = &DimensionFilter{FieldName: name, FieldType: "number", Operator: "gt", NumberValues: []float64{1}}
			case "time":
				f = companyFilter(name, "time", "in_the_last_days", "7")
			case "json":
				f = &DimensionFilter{FieldName: name, FieldType: "string", Operator: "equals", JSONPath: []string{"plan"}, StringValues: []string{"pro"}}
			default:
				t.Fatalf("field %s has an unknown type %s", name, field.Type)
			}
			assert.NoError(t, base(f).Validate(), name)
		}
	})

	t.Run("every field with a mismatched type", func(t *testing.T) {
		for name, field := range CompanyFilterFields {
			wrong := "number"
			if field.Type == "number" || field.Type == "json" {
				wrong = "time"
			}
			if field.Type == "json" {
				// A JSON column is read as string, number or time through its path; json is
				// the uncast form. Only a type outside the four is refused.
				wrong = "boolean"
			}
			f := companyFilter(name, wrong, "is_set")
			assert.Error(t, base(f).Validate(), name)
		}
	})

	t.Run("operators by type", func(t *testing.T) {
		cases := []struct {
			filter *DimensionFilter
			valid  bool
		}{
			{companyFilter("name", "string", "contains", "acme"), true},
			{companyFilter("name", "string", "gt", "a"), false},
			{companyFilter("name", "string", "in_array", "a"), false},
			{companyFilter("name", "string", "in_the_last_days", "3"), false},
			{&DimensionFilter{FieldName: "employee_count", FieldType: "number", Operator: "lte", NumberValues: []float64{10.5}}, true},
			{&DimensionFilter{FieldName: "employee_count", FieldType: "number", Operator: "contains", NumberValues: []float64{1}}, false},
			{companyFilter("created_at", "time", "in_date_range", "2026-01-01T00:00:00Z", "2026-02-01T00:00:00Z"), true},
			{companyFilter("created_at", "time", "not_in_the_last_days", "3"), true},
			{companyFilter("created_at", "time", "equals", "2026-01-01T00:00:00Z"), false},
		}
		for _, c := range cases {
			err := base(c.filter).Validate()
			if c.valid {
				assert.NoError(t, err, "%s %s", c.filter.FieldName, c.filter.Operator)
			} else {
				assert.Error(t, err, "%s %s", c.filter.FieldName, c.filter.Operator)
			}
		}
	})

	t.Run("domain operators", func(t *testing.T) {
		for _, op := range []string{"equals", "not_equals", "contains", "not_contains"} {
			assert.NoError(t, base(companyFilter("domain", "string", op, "acme.com")).Validate(), op)
		}
		for _, op := range []string{"is_set", "is_not_set"} {
			assert.NoError(t, base(companyFilter("domain", "string", op)).Validate(), op)
		}
		for _, op := range []string{"gt", "in_array", "in_the_last_days", ""} {
			assert.Error(t, base(companyFilter("domain", "string", op, "acme.com")).Validate(), op)
		}
		assert.Error(t, base(companyFilter("domain", "number", "equals", "acme.com")).Validate())
	})

	t.Run("domain equals values are normalized like stored domains", func(t *testing.T) {
		f := companyFilter("domain", "string", "equals", "  https://WWW.Acme.com/pricing ")
		require.NoError(t, base(f).Validate())
		assert.Equal(t, []string{"acme.com"}, NormalizedCompanyDomainValues(f))
		f = companyFilter("domain", "string", "not_equals", "Beta.io")
		require.NoError(t, base(f).Validate())
		assert.Equal(t, []string{"beta.io"}, NormalizedCompanyDomainValues(f))

		// A webmail domain is no company's, but the filter stays valid: it matches nothing.
		assert.NoError(t, base(companyFilter("domain", "string", "equals", "gmail.com")).Validate())
		assert.Error(t, base(companyFilter("domain", "string", "equals", "not a domain")).Validate())
		assert.Error(t, base(companyFilter("domain", "string", "not_equals", "")).Validate())
	})

	t.Run("domain equals takes exactly one value, like every other field", func(t *testing.T) {
		for _, op := range []string{"equals", "not_equals"} {
			assert.Error(t, base(companyFilter("domain", "string", op, "acme.com", "beta.io")).Validate(), op)
			assert.Error(t, base(companyFilter("domain", "string", op)).Validate(), op)
		}
	})

	t.Run("domain contains values are trimmed and lowered", func(t *testing.T) {
		f := companyFilter("domain", "string", "contains", "  ACME ")
		require.NoError(t, base(f).Validate())
		assert.Equal(t, []string{"acme"}, NormalizedCompanyDomainValues(f))
		assert.Error(t, base(companyFilter("domain", "string", "contains", "  ")).Validate())
	})

	t.Run("unknown and technical fields are refused", func(t *testing.T) {
		for _, name := range []string{"unknown", "id", "deleting_at", "segment_refresh_revision", "db_updated_at", "email"} {
			assert.Error(t, base(companyFilter(name, "string", "equals", "x")).Validate(), name)
		}
	})

	t.Run("filter count", func(t *testing.T) {
		filters := make([]*DimensionFilter, MaxCompanyConditionFilters)
		for i := range filters {
			filters[i] = companyFilter("name", "string", "is_set")
		}
		assert.NoError(t, base(filters...).Validate())
		assert.Error(t, base(append(filters, companyFilter("name", "string", "is_set"))...).Validate())
	})

	t.Run("nil filter", func(t *testing.T) {
		assert.Error(t, base(nil).Validate())
	})

	t.Run("no filter is a valid condition: any company, or none with not_in", func(t *testing.T) {
		assert.NoError(t, base().Validate())
		assert.NoError(t, (&CompanyCondition{Operator: "not_in", Scope: "any"}).Validate())
	})
}

func TestCompanyLeafValidate(t *testing.T) {
	t.Run("companies leaf without its condition", func(t *testing.T) {
		assert.Error(t, (&TreeNodeLeaf{Source: CompaniesLeafSource}).Validate())
	})
	t.Run("companies leaf with its condition", func(t *testing.T) {
		leaf := &TreeNodeLeaf{Source: CompaniesLeafSource, Company: &CompanyCondition{Operator: "in", Scope: "primary"}}
		assert.NoError(t, leaf.Validate())
	})
	t.Run("companies leaf with an invalid condition", func(t *testing.T) {
		leaf := &TreeNodeLeaf{Source: CompaniesLeafSource, Company: &CompanyCondition{Operator: "in", Scope: "nope"}}
		assert.Error(t, leaf.Validate())
	})
	t.Run("a contacts leaf carrying a company condition is refused", func(t *testing.T) {
		leaf := &TreeNodeLeaf{
			Source:  "contacts",
			Contact: &ContactCondition{Filters: []*DimensionFilter{companyFilter("email", "string", "is_set")}},
			Company: &CompanyCondition{Operator: "in", Scope: "any"},
		}
		assert.Error(t, leaf.Validate())
	})
}

func TestCompanyLeafHasRelativeDates(t *testing.T) {
	leaf := func(filters ...*DimensionFilter) *TreeNode {
		return &TreeNode{Kind: "leaf", Leaf: &TreeNodeLeaf{Source: CompaniesLeafSource, Company: &CompanyCondition{Operator: "in", Scope: "any", Filters: filters}}}
	}
	assert.True(t, leaf(companyFilter("created_at", "time", "in_the_last_days", "7")).HasRelativeDates())
	assert.True(t, leaf(companyFilter("created_at", "time", "not_in_the_last_days", "7")).HasRelativeDates())
	assert.False(t, leaf(companyFilter("created_at", "time", "in_date_range", "2026-01-01T00:00:00Z", "2026-02-01T00:00:00Z")).HasRelativeDates())
	assert.False(t, leaf().HasRelativeDates())

	branch := &TreeNode{Kind: "branch", Branch: &TreeNodeBranch{Operator: "and", Leaves: []*TreeNode{
		{Kind: "leaf", Leaf: &TreeNodeLeaf{Source: "contacts", Contact: &ContactCondition{Filters: []*DimensionFilter{companyFilter("email", "string", "is_set")}}}},
		leaf(companyFilter("created_at", "time", "in_the_last_days", "7")),
	}}}
	assert.True(t, branch.HasRelativeDates())
}
