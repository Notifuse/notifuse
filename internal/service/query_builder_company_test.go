package service

import (
	"fmt"
	"testing"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func companyLeaf(c *domain.CompanyCondition) *domain.TreeNode {
	return &domain.TreeNode{Kind: "leaf", Leaf: &domain.TreeNodeLeaf{Source: domain.CompaniesLeafSource, Company: c}}
}

func roleOp(s string) *string { return &s }

const companyPrimarySubquery = "cc.company_id = (SELECT cc2.company_id FROM contact_companies cc2 JOIN companies co2 ON co2.id = cc2.company_id WHERE cc2.contact_id = %s AND co2.deleting_at IS NULL ORDER BY cc2.is_primary DESC, cc2.created_at, cc2.company_id LIMIT 1)"

func TestQueryBuilderCompanyConditionSQL(t *testing.T) {
	qb := NewQueryBuilder()
	exists := func(ref, extra string) string {
		where := fmt.Sprintf("cc.contact_id = %s AND co.deleting_at IS NULL", ref)
		if extra != "" {
			where += " AND " + extra
		}
		return "EXISTS (SELECT 1 FROM contact_companies cc JOIN companies co ON co.id = cc.company_id WHERE " + where + ")"
	}

	cases := []struct {
		name  string
		cond  *domain.CompanyCondition
		extra func(ref string) string
		args  []interface{}
		not   bool
	}{
		{
			name:  "any company",
			cond:  &domain.CompanyCondition{Operator: "in", Scope: "any"},
			extra: func(string) string { return "" },
		},
		{
			name:  "no company",
			cond:  &domain.CompanyCondition{Operator: "not_in", Scope: "any"},
			extra: func(string) string { return "" },
			not:   true,
		},
		{
			name:  "primary company",
			cond:  &domain.CompanyCondition{Operator: "in", Scope: "primary"},
			extra: func(ref string) string { return fmt.Sprintf(companyPrimarySubquery, ref) },
		},
		{
			name:  "role any",
			cond:  &domain.CompanyCondition{Operator: "in", Scope: "any", RoleOperator: roleOp("any")},
			extra: func(string) string { return "" },
		},
		{
			name:  "role contains, escaped",
			cond:  &domain.CompanyCondition{Operator: "in", Scope: "any", RoleOperator: roleOp("contains"), RoleValue: roleOp(` 50%_a\b `)},
			extra: func(string) string { return `cc.role ILIKE $1 ESCAPE '\'` },
			args:  []interface{}{`%50\%\_a\\b%`},
		},
		{
			name:  "role equals",
			cond:  &domain.CompanyCondition{Operator: "in", Scope: "any", RoleOperator: roleOp("equals"), RoleValue: roleOp(" Achat ")},
			extra: func(string) string { return "lower(cc.role) = lower($1)" },
			args:  []interface{}{"Achat"},
		},
		{
			name:  "role not set",
			cond:  &domain.CompanyCondition{Operator: "in", Scope: "any", RoleOperator: roleOp("is_not_set")},
			extra: func(string) string { return "(cc.role IS NULL OR cc.role = '')" },
		},
		{
			name: "field filter",
			cond: &domain.CompanyCondition{Operator: "in", Scope: "any", Filters: []*domain.DimensionFilter{
				{FieldName: "city", FieldType: "string", Operator: "equals", StringValues: []string{"Lyon"}},
			}},
			extra: func(string) string { return "co.city = $1" },
			args:  []interface{}{"Lyon"},
		},
		{
			name: "integer column compared as numeric",
			cond: &domain.CompanyCondition{Operator: "in", Scope: "any", Filters: []*domain.DimensionFilter{
				{FieldName: "employee_count", FieldType: "number", Operator: "gt", NumberValues: []float64{10.5}},
			}},
			extra: func(string) string { return "co.employee_count::numeric > $1" },
			args:  []interface{}{10.5},
		},
		{
			name: "domain equals, normalized",
			cond: &domain.CompanyCondition{Operator: "in", Scope: "any", Filters: []*domain.DimensionFilter{
				{FieldName: "domain", FieldType: "string", Operator: "equals", StringValues: []string{"https://Acme.com/x", "beta.io"}},
			}},
			extra: func(string) string {
				return "EXISTS (SELECT 1 FROM company_domains d WHERE d.company_id = co.id AND (d.domain = $1 OR d.domain = $2))"
			},
			args: []interface{}{"acme.com", "beta.io"},
		},
		{
			name: "domain not equals: no domain of that company matches",
			cond: &domain.CompanyCondition{Operator: "in", Scope: "any", Filters: []*domain.DimensionFilter{
				{FieldName: "domain", FieldType: "string", Operator: "not_equals", StringValues: []string{"acme.com"}},
			}},
			extra: func(string) string {
				return "NOT EXISTS (SELECT 1 FROM company_domains d WHERE d.company_id = co.id AND d.domain = $1)"
			},
			args: []interface{}{"acme.com"},
		},
		{
			name: "domain contains, escaped",
			cond: &domain.CompanyCondition{Operator: "in", Scope: "any", Filters: []*domain.DimensionFilter{
				{FieldName: "domain", FieldType: "string", Operator: "contains", StringValues: []string{" A_ME "}},
			}},
			extra: func(string) string {
				return `EXISTS (SELECT 1 FROM company_domains d WHERE d.company_id = co.id AND d.domain LIKE $1 ESCAPE '\')`
			},
			args: []interface{}{`%a\_me%`},
		},
		{
			name: "domain not contains",
			cond: &domain.CompanyCondition{Operator: "in", Scope: "any", Filters: []*domain.DimensionFilter{
				{FieldName: "domain", FieldType: "string", Operator: "not_contains", StringValues: []string{"acme"}},
			}},
			extra: func(string) string {
				return `NOT EXISTS (SELECT 1 FROM company_domains d WHERE d.company_id = co.id AND d.domain LIKE $1 ESCAPE '\')`
			},
			args: []interface{}{`%acme%`},
		},
		{
			name: "domain set and not set",
			cond: &domain.CompanyCondition{Operator: "in", Scope: "any", Filters: []*domain.DimensionFilter{
				{FieldName: "domain", FieldType: "string", Operator: "is_set"},
				{FieldName: "domain", FieldType: "string", Operator: "is_not_set"},
			}},
			extra: func(string) string {
				return "EXISTS (SELECT 1 FROM company_domains d WHERE d.company_id = co.id) AND NOT EXISTS (SELECT 1 FROM company_domains d WHERE d.company_id = co.id)"
			},
		},
		{
			name: "primary, role and two filters on the same company",
			cond: &domain.CompanyCondition{Operator: "not_in", Scope: "primary", RoleOperator: roleOp("equals"), RoleValue: roleOp("CTO"), Filters: []*domain.DimensionFilter{
				{FieldName: "industry", FieldType: "string", Operator: "equals", StringValues: []string{"Santé"}},
				{FieldName: "created_at", FieldType: "time", Operator: "in_the_last_days", StringValues: []string{"7"}},
			}},
			extra: func(ref string) string {
				return fmt.Sprintf(companyPrimarySubquery, ref) + " AND lower(cc.role) = lower($1) AND co.industry = $2 AND co.created_at > NOW() - INTERVAL '7 days'"
			},
			args: []interface{}{"CTO", "Santé"},
			not:  true,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			for _, ref := range []string{"contacts.id", "NEW.contact_id", "NULL::uuid"} {
				want := exists(ref, c.extra(ref))
				if c.not {
					want = "NOT " + want
				}
				var got string
				var args []interface{}
				var err error
				if ref == "contacts.id" {
					got, args, err = qb.BuildSQL(companyLeaf(c.cond))
					require.NoError(t, err)
					assert.Equal(t, "SELECT id FROM contacts WHERE "+want, got)
				} else {
					got, args, err = qb.BuildTriggerCondition(companyLeaf(c.cond), ref)
					require.NoError(t, err)
					assert.Equal(t, want, got)
				}
				assert.Equal(t, c.args, args, ref)
			}
		})
	}
}

func TestQueryBuilderCompanyConditionInBranchNumbersParameters(t *testing.T) {
	qb := NewQueryBuilder()
	tree := &domain.TreeNode{Kind: "branch", Branch: &domain.TreeNodeBranch{Operator: "and", Leaves: []*domain.TreeNode{
		{Kind: "leaf", Leaf: &domain.TreeNodeLeaf{Source: "contacts", Contact: &domain.ContactCondition{Filters: []*domain.DimensionFilter{
			{FieldName: "country", FieldType: "string", Operator: "equals", StringValues: []string{"FR"}},
		}}}},
		companyLeaf(&domain.CompanyCondition{Operator: "in", Scope: "any", RoleOperator: roleOp("equals"), RoleValue: roleOp("CTO"), Filters: []*domain.DimensionFilter{
			{FieldName: "city", FieldType: "string", Operator: "equals", StringValues: []string{"Lyon"}},
		}}),
		{Kind: "leaf", Leaf: &domain.TreeNodeLeaf{Source: "contacts", Contact: &domain.ContactCondition{Filters: []*domain.DimensionFilter{
			{FieldName: "language", FieldType: "string", Operator: "equals", StringValues: []string{"fr"}},
		}}}},
	}}}

	sql, args, err := qb.BuildSQL(tree)
	require.NoError(t, err)
	assert.Contains(t, sql, "country = $1")
	assert.Contains(t, sql, "lower(cc.role) = lower($2) AND co.city = $3")
	assert.Contains(t, sql, "language = $4")
	assert.Equal(t, []interface{}{"FR", "CTO", "Lyon", "fr"}, args)
}

func TestQueryBuilderCompanyConditionJSONFieldCastMode(t *testing.T) {
	qb := NewQueryBuilder()
	tree := companyLeaf(&domain.CompanyCondition{Operator: "in", Scope: "any", Filters: []*domain.DimensionFilter{
		{FieldName: "custom_json_1", FieldType: "number", Operator: "gt", JSONPath: []string{"seats"}, NumberValues: []float64{5}},
	}})

	strict, _, err := qb.BuildSQL(tree)
	require.NoError(t, err)
	defensive, _, err := qb.BuildDefensiveSQL(tree)
	require.NoError(t, err)
	trigger, _, err := qb.BuildTriggerCondition(tree, "NEW.contact_id")
	require.NoError(t, err)

	assert.Contains(t, strict, "co.custom_json_1")
	assert.NotEqual(t, strict, defensive, "the defensive build casts a JSON value without raising")
	assert.Contains(t, trigger, "co.custom_json_1")
	assert.NotContains(t, trigger, "::numeric >", "a trigger casts defensively, never straight")
}

func TestQueryBuilderCompanyFieldsFollowDomainList(t *testing.T) {
	qb := NewQueryBuilder()
	for name, field := range domain.CompanyFilterFields {
		if name == domain.CompanyDomainFilterField {
			_, ok := qb.companyFields[name]
			assert.False(t, ok, "the domain pseudo-field is compiled apart")
			continue
		}
		cfg, ok := qb.companyFields[name]
		require.True(t, ok, name)
		assert.Equal(t, field.Type, cfg.fieldType, name)
		assert.Contains(t, cfg.dbColumn, "co."+name, name)
	}
	assert.Len(t, qb.companyFields, len(domain.CompanyFilterFields)-1)
}

func TestQueryBuilderCompanyConditionRefusesInvalidCondition(t *testing.T) {
	qb := NewQueryBuilder()
	_, _, err := qb.BuildSQL(companyLeaf(&domain.CompanyCondition{Operator: "in", Scope: "everyone"}))
	assert.Error(t, err)
	_, _, err = qb.BuildTriggerCondition(companyLeaf(&domain.CompanyCondition{Operator: "in", Scope: "any", Filters: []*domain.DimensionFilter{
		{FieldName: "deleting_at", FieldType: "time", Operator: "is_set"},
	}}), "NEW.contact_id")
	assert.Error(t, err)
}
