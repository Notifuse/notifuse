package domain

import (
	"fmt"
	"strings"
)

// CompaniesLeafSource is the leaf source of the company condition.
const CompaniesLeafSource = "companies"

// Scopes of a company condition: any company of the contact, or its main company.
const (
	CompanyConditionScopeAny     = "any"
	CompanyConditionScopePrimary = "primary"
)

// Role operators of a company condition. An absent or empty operator means any role.
const (
	CompanyRoleOperatorAny      = "any"
	CompanyRoleOperatorContains = "contains"
	CompanyRoleOperatorEquals   = "equals"
	CompanyRoleOperatorIsNotSet = "is_not_set"
)

// MaxCompanyConditionFilters bounds the filters of one company condition.
const MaxCompanyConditionFilters = 20

// CompanyDomainFilterField is the pseudo-field that matches one of the company's domains.
const CompanyDomainFilterField = "domain"

// CompanyFilterField is a company field a segment condition can filter on.
type CompanyFilterField struct {
	// Type is the field's type: string, number, time or json.
	Type string
}

// CompanyFilterFields are the fields a company condition can filter on, by name: the business
// columns of companies, and the domain pseudo-field. The query builder and the MCP description
// are derived from it.
var CompanyFilterFields = func() map[string]CompanyFilterField {
	fields := map[string]CompanyFilterField{CompanyDomainFilterField: {Type: "string"}}
	add := func(t string, names ...string) {
		for _, n := range names {
			fields[n] = CompanyFilterField{Type: t}
		}
	}
	add("string", "name", "external_id", "industry", "phone", "address_line_1", "address_line_2",
		"postcode", "city", "state", "country",
		"custom_string_1", "custom_string_2", "custom_string_3", "custom_string_4", "custom_string_5")
	add("number", "employee_count", "annual_revenue",
		"custom_number_1", "custom_number_2", "custom_number_3", "custom_number_4", "custom_number_5")
	add("time", "created_at", "updated_at",
		"custom_datetime_1", "custom_datetime_2", "custom_datetime_3", "custom_datetime_4", "custom_datetime_5")
	add("json", "custom_json_1", "custom_json_2", "custom_json_3", "custom_json_4", "custom_json_5")
	return fields
}()

// companyFilterOperators are the operators a company field of each type takes, as the console
// offers them for contact fields. JSON columns are checked by DimensionFilter.Validate and the
// query builder, as for contacts.
var companyFilterOperators = map[string][]string{
	"string": {"is_set", "is_not_set", "equals", "not_equals", "contains", "not_contains"},
	"number": {"is_set", "is_not_set", "equals", "not_equals", "gt", "lt", "gte", "lte"},
	"time":   {"is_set", "is_not_set", "before_date", "after_date", "in_date_range", "not_in_date_range", "in_the_last_days", "not_in_the_last_days"},
}

// CompanyCondition matches a contact that has (in) or has not (not_in) a company, or a main
// company, meeting every filter, with the role given. All the filters of one condition apply to
// the same company.
type CompanyCondition struct {
	Operator     string             `json:"operator"` // in | not_in
	Scope        string             `json:"scope"`    // any | primary
	RoleOperator *string            `json:"role_operator,omitempty"`
	RoleValue    *string            `json:"role_value,omitempty"`
	Filters      []*DimensionFilter `json:"filters,omitempty"`
}

// EffectiveRoleOperator returns the role operator, any when absent or empty.
func (c *CompanyCondition) EffectiveRoleOperator() string {
	if c.RoleOperator == nil || *c.RoleOperator == "" {
		return CompanyRoleOperatorAny
	}
	return *c.RoleOperator
}

// Validate checks the condition.
func (c *CompanyCondition) Validate() error {
	if c.Operator != "in" && c.Operator != "not_in" {
		return fmt.Errorf("invalid company condition operator: %q (must be 'in' or 'not_in')", c.Operator)
	}
	if c.Scope != CompanyConditionScopeAny && c.Scope != CompanyConditionScopePrimary {
		return fmt.Errorf("invalid company condition scope: %q (must be 'any' or 'primary')", c.Scope)
	}
	hasValue := c.RoleValue != nil && strings.TrimSpace(*c.RoleValue) != ""
	switch op := c.EffectiveRoleOperator(); op {
	case CompanyRoleOperatorContains, CompanyRoleOperatorEquals:
		if !hasValue {
			return fmt.Errorf("role_value is required for the role operator %s", op)
		}
		if err := checkLength("role_value", *c.RoleValue, MaxContactCompanyRoleLength); err != nil {
			return err
		}
	case CompanyRoleOperatorAny, CompanyRoleOperatorIsNotSet:
		if hasValue {
			return fmt.Errorf("role_value is only used with the role operators contains and equals")
		}
	default:
		return fmt.Errorf("invalid role_operator: %q (must be 'any', 'contains', 'equals' or 'is_not_set')", op)
	}
	if len(c.Filters) > MaxCompanyConditionFilters {
		return fmt.Errorf("a company condition takes at most %d filters", MaxCompanyConditionFilters)
	}
	for i, f := range c.Filters {
		if f == nil {
			return fmt.Errorf("company filter %d is nil", i)
		}
		if err := validateCompanyFilter(f); err != nil {
			return fmt.Errorf("company filter %d: %w", i, err)
		}
	}
	return nil
}

func validateCompanyFilter(f *DimensionFilter) error {
	field, ok := CompanyFilterFields[f.FieldName]
	if !ok {
		return fmt.Errorf("invalid company field: %s", f.FieldName)
	}
	if err := f.Validate(); err != nil {
		return err
	}
	if field.Type == "json" {
		return nil
	}
	if f.FieldType != field.Type {
		return fmt.Errorf("field %s is a %s field, not %s", f.FieldName, field.Type, f.FieldType)
	}
	if !containsString(companyFilterOperators[field.Type], f.Operator) {
		return fmt.Errorf("operator %s cannot be used with the %s field %s", f.Operator, field.Type, f.FieldName)
	}
	if f.FieldName == CompanyDomainFilterField {
		return validateCompanyDomainFilter(f)
	}
	return nil
}

func validateCompanyDomainFilter(f *DimensionFilter) error {
	switch f.Operator {
	case "equals", "not_equals":
		// One value, as every other field's equality takes (the query builder and the editor too).
		if len(f.StringValues) != 1 {
			return fmt.Errorf("a domain filter with operator %s takes exactly one value", f.Operator)
		}
		for _, v := range f.StringValues {
			if _, err := normalizeCompanyDomainSyntax(v); err != nil {
				return fmt.Errorf("invalid domain %q: %w", v, err)
			}
		}
	case "contains", "not_contains":
		for _, v := range f.StringValues {
			if strings.TrimSpace(v) == "" {
				return fmt.Errorf("a domain filter value cannot be empty")
			}
		}
	}
	return nil
}

// NormalizedCompanyDomainValues returns the values of a domain filter as they compare with the
// stored domains: normalized like a company's domains for equals and not_equals, trimmed and in
// lower case for contains and not_contains. The filter must have passed Validate.
func NormalizedCompanyDomainValues(f *DimensionFilter) []string {
	out := make([]string, 0, len(f.StringValues))
	for _, v := range f.StringValues {
		switch f.Operator {
		case "equals", "not_equals":
			if d, err := normalizeCompanyDomainSyntax(v); err == nil {
				out = append(out, d)
			}
		default:
			out = append(out, strings.ToLower(strings.TrimSpace(v)))
		}
	}
	return out
}

// HasRelativeDates reports whether a filter of the condition moves with the clock.
func (c *CompanyCondition) HasRelativeDates() bool {
	return c != nil && filtersHaveRelativeDates(c.Filters)
}
