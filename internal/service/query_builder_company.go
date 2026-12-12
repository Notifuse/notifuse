package service

import (
	"fmt"
	"strings"

	"github.com/Notifuse/notifuse/internal/domain"
)

// initializeCompanyFields derives the company fields from domain.CompanyFilterFields. The domain
// pseudo-field is compiled apart (companyDomainCondition).
func (qb *QueryBuilder) initializeCompanyFields() {
	for name, field := range domain.CompanyFilterFields {
		if name == domain.CompanyDomainFilterField {
			continue
		}
		column := "co." + name
		// employee_count is an INTEGER, while a number filter binds a float64 that lib/pq sends
		// as text: a value like 10.5 would raise 22P02 against the bare column.
		if name == "employee_count" {
			column += "::numeric"
		}
		qb.companyFields[name] = fieldConfig{dbColumn: column, fieldType: field.Type}
	}
}

// companyEffectivePrimary is the contact's main company among its links to companies not being
// deleted: the explicit one, otherwise the oldest link. It orders the links as
// domain.EffectivePrimaryCompany and the reads of the links do.
const companyEffectivePrimary = "cc.company_id = (SELECT cc2.company_id FROM contact_companies cc2 JOIN companies co2 ON co2.id = cc2.company_id WHERE cc2.contact_id = %s AND co2.deleting_at IS NULL ORDER BY cc2.is_primary DESC, cc2.created_at, cc2.company_id LIMIT 1)"

// parseCompanyCondition compiles a company condition for the contact contactRef designates:
// contacts.id in a segment, NEW.contact_id in an automation trigger, NULL::uuid in its probe. A
// company being deleted no longer counts, for the main company either. All the filters apply to
// the same company.
func (qb *QueryBuilder) parseCompanyCondition(cond *domain.CompanyCondition, argIndex int, mode castMode, contactRef string) (string, []interface{}, int, error) {
	if err := cond.Validate(); err != nil {
		return "", nil, argIndex, err
	}

	conditions := []string{fmt.Sprintf("cc.contact_id = %s", contactRef), "co.deleting_at IS NULL"}
	var args []interface{}

	if cond.Scope == domain.CompanyConditionScopePrimary {
		conditions = append(conditions, fmt.Sprintf(companyEffectivePrimary, contactRef))
	}

	switch cond.EffectiveRoleOperator() {
	case domain.CompanyRoleOperatorContains:
		conditions = append(conditions, fmt.Sprintf(`cc.role ILIKE $%d ESCAPE '\'`, argIndex))
		args = append(args, "%"+escapeLikePattern(strings.TrimSpace(*cond.RoleValue))+"%")
		argIndex++
	case domain.CompanyRoleOperatorEquals:
		conditions = append(conditions, fmt.Sprintf("lower(cc.role) = lower($%d)", argIndex))
		args = append(args, strings.TrimSpace(*cond.RoleValue))
		argIndex++
	case domain.CompanyRoleOperatorIsNotSet:
		conditions = append(conditions, "(cc.role IS NULL OR cc.role = '')")
	}

	for _, filter := range cond.Filters {
		var condition string
		var filterArgs []interface{}
		var err error
		if filter.FieldName == domain.CompanyDomainFilterField {
			condition, filterArgs, argIndex, err = qb.companyDomainCondition(filter, argIndex)
		} else {
			condition, filterArgs, argIndex, err = qb.parseFilterIn(qb.companyFields, filter, argIndex, mode)
		}
		if err != nil {
			return "", nil, argIndex, err
		}
		conditions = append(conditions, condition)
		args = append(args, filterArgs...)
	}

	clause := "EXISTS (SELECT 1 FROM contact_companies cc JOIN companies co ON co.id = cc.company_id WHERE " +
		strings.Join(conditions, " AND ") + ")"
	if cond.Operator == "not_in" {
		clause = "NOT " + clause
	}
	return clause, args, argIndex, nil
}

// companyDomainCondition compiles a filter on the company's domains. A positive operator holds
// when one of its domains matches; a negative one when none does.
func (qb *QueryBuilder) companyDomainCondition(filter *domain.DimensionFilter, argIndex int) (string, []interface{}, int, error) {
	const domains = "SELECT 1 FROM company_domains d WHERE d.company_id = co.id"
	values := domain.NormalizedCompanyDomainValues(filter)
	var args []interface{}

	match := func(op string) string {
		parts := make([]string, 0, len(values))
		for _, v := range values {
			if op == "=" {
				parts = append(parts, fmt.Sprintf("d.domain = $%d", argIndex))
				args = append(args, v)
			} else {
				parts = append(parts, fmt.Sprintf(`d.domain LIKE $%d ESCAPE '\'`, argIndex))
				args = append(args, "%"+escapeLikePattern(v)+"%")
			}
			argIndex++
		}
		if len(parts) == 1 {
			return parts[0]
		}
		return "(" + strings.Join(parts, " OR ") + ")"
	}

	switch filter.Operator {
	case "is_set":
		return "EXISTS (" + domains + ")", nil, argIndex, nil
	case "is_not_set":
		return "NOT EXISTS (" + domains + ")", nil, argIndex, nil
	case "equals", "not_equals", "contains", "not_contains":
		if len(values) == 0 {
			return "", nil, argIndex, fmt.Errorf("a domain filter with operator %s needs a value", filter.Operator)
		}
		op := "="
		if filter.Operator == "contains" || filter.Operator == "not_contains" {
			op = "LIKE"
		}
		clause := "EXISTS (" + domains + " AND " + match(op) + ")"
		if strings.HasPrefix(filter.Operator, "not_") {
			clause = "NOT " + clause
		}
		return clause, args, argIndex, nil
	default:
		return "", nil, argIndex, fmt.Errorf("invalid operator for the domain filter: %s", filter.Operator)
	}
}

// escapeLikePattern escapes the LIKE wildcards of a value matched literally, with \ as the
// escape character.
func escapeLikePattern(v string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(v)
}
