//go:build integration
// +build integration

package integration

import (
	"context"
	"database/sql"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/repository"
	"github.com/Notifuse/notifuse/internal/service"
)

func companyLeaf(c domain.CompanyCondition) *domain.TreeNode {
	return &domain.TreeNode{Kind: "leaf", Leaf: &domain.TreeNodeLeaf{Source: domain.CompaniesLeafSource, Company: &c}}
}

func strp(s string) *string { return &s }

// conditionModes evaluates a tree in the three ways the product compiles it: a segment
// (BuildSQL), an automation branch or filter step (BuildDefensiveSQL), and an automation's
// trigger function (PL/pgSQL with NEW.contact_id). Each returns the matching contacts' emails,
// sorted, or the error the database raised.
type conditionMode struct {
	name string
	eval func(t *testing.T, db *sql.DB, tree *domain.TreeNode) ([]string, error)
}

func companyConditionModes() []conditionMode {
	qb := service.NewQueryBuilder()
	byQuery := func(build func(*domain.TreeNode) (string, []interface{}, error)) func(t *testing.T, db *sql.DB, tree *domain.TreeNode) ([]string, error) {
		return func(t *testing.T, db *sql.DB, tree *domain.TreeNode) ([]string, error) {
			query, args, err := build(tree)
			require.NoError(t, err)
			return emailsOf(db, `SELECT email FROM contacts WHERE id IN (`+query+`) ORDER BY email`, args...)
		}
	}
	generator := service.NewAutomationTriggerGenerator(qb)
	return []conditionMode{
		{"segment", byQuery(qb.BuildSQL)},
		{"automation step", byQuery(qb.BuildDefensiveSQL)},
		{"trigger function", func(t *testing.T, db *sql.DB, tree *domain.TreeNode) ([]string, error) {
			cond, err := generator.CompileConditions(tree, "NEW.contact_id")
			require.NoError(t, err)
			_, err = db.Exec(`CREATE OR REPLACE FUNCTION test_company_condition(p uuid) RETURNS boolean AS $cond$
				DECLARE NEW record;
				BEGIN
					SELECT p AS contact_id INTO NEW;
					RETURN (` + cond + `);
				END $cond$ LANGUAGE plpgsql`)
			require.NoError(t, err)
			return emailsOf(db, `SELECT email FROM contacts WHERE test_company_condition(id) ORDER BY email`)
		}},
	}
}

func emailsOf(db *sql.DB, query string, args ...any) ([]string, error) {
	rows, err := db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []string{}
	for rows.Next() {
		var e string
		if err := rows.Scan(&e); err != nil {
			return nil, err
		}
		out = append(out, strings.TrimSuffix(e, "@example.test"))
	}
	return out, rows.Err()
}

func nf(v float64) *domain.NullableFloat64 { return &domain.NullableFloat64{Float64: v} }

// companyConditionWorld sets up, in SQL, contacts whose answer to each condition is known:
//
//	ada: Acme (explicit primary, role "Head of Purchasing"), Beta (role "CTO")
//	bob: Beta alone, no role
//	cid: no company
//	dan: Gone (explicit primary, being deleted), Beta (role `50%_a\b x`): effective primary Beta
//	eve: Acme (oldest, role "500_ab"), Beta (no role): effective primary Acme
type companyConditionWorld struct {
	f                      companyRepoFixture
	acme, beta, gone       string
	ada, bob, cid, dan, ev string
}

func newCompanyConditionWorld(t *testing.T, f companyRepoFixture) companyConditionWorld {
	t.Helper()
	w := companyConditionWorld{f: f}
	jan := time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC)
	w.acme = f.company(t, &domain.Company{Name: "Acme", Domains: []string{"acme.com", "acme.fr"}, Industry: ns("Health"), City: ns("Lyon"),
		EmployeeCount: nf(50), CustomDatetime1: &domain.NullableTime{Time: jan}, CustomJSON1: &domain.NullableJSON{Data: map[string]any{"tier": 2}}})
	w.beta = f.company(t, &domain.Company{Name: "Beta", Domains: []string{"beta.io"}, Industry: ns("Retail"), City: ns("Paris"),
		EmployeeCount: nf(10), CustomJSON1: &domain.NullableJSON{Data: map[string]any{"tier": "gold"}}})
	w.gone = f.company(t, &domain.Company{Name: "Gone", Domains: []string{"gone.org"}, Industry: ns("Health"), City: ns("Lyon")})
	w.ada, w.bob, w.cid, w.dan, w.ev = f.contact(t, "ada@example.test"), f.contact(t, "bob@example.test"), f.contact(t, "cid@example.test"), f.contact(t, "dan@example.test"), f.contact(t, "eve@example.test")
	base := time.Now().Add(-time.Hour)
	f.linkAt(t, w.ada, w.acme, true, "Head of Purchasing", base)
	f.linkAt(t, w.ada, w.beta, false, "CTO", base.Add(time.Minute))
	f.linkAt(t, w.bob, w.beta, false, nil, base)
	f.linkAt(t, w.dan, w.gone, true, nil, base)
	f.linkAt(t, w.dan, w.beta, false, `50%_a\b x`, base.Add(time.Minute))
	f.linkAt(t, w.ev, w.acme, false, "500_ab", base)
	f.linkAt(t, w.ev, w.beta, false, nil, base.Add(time.Minute))
	_, err := f.repo.MarkCompanyDeleting(context.Background(), f.ws, w.gone)
	require.NoError(t, err)
	return w
}

// Every company condition, run against a real database in the three ways the product compiles
// it, against contacts whose answer is known; and every field with every operator its type takes
// compiles and runs, the three ways agreeing.
func TestCompanySegmentConditionCases(t *testing.T) {
	suite, fixture := newCompanyRepoSuite(t)
	f := fixture(t)
	w := newCompanyConditionWorld(t, f)
	modes := companyConditionModes()
	str := func(field, op string, values ...string) *domain.DimensionFilter {
		return &domain.DimensionFilter{FieldName: field, FieldType: "string", Operator: op, StringValues: values}
	}
	num := func(field, op string, v float64) *domain.DimensionFilter {
		return &domain.DimensionFilter{FieldName: field, FieldType: "number", Operator: op, NumberValues: []float64{v}}
	}
	in := func(scope string, filters ...*domain.DimensionFilter) domain.CompanyCondition {
		return domain.CompanyCondition{Operator: "in", Scope: scope, Filters: filters}
	}
	role := func(op, value string) domain.CompanyCondition {
		c := domain.CompanyCondition{Operator: "in", Scope: "any", RoleOperator: &op}
		if value != "" {
			c.RoleValue = &value
		}
		return c
	}

	cases := []struct {
		name string
		cond domain.CompanyCondition
		want []string
	}{
		{"any company in Health, a company being deleted left out", in("any", str("industry", "equals", "Health")), []string{"ada", "eve"}},
		{"main company in Lyon", in("primary", str("city", "equals", "Lyon")), []string{"ada", "eve"}},
		{"main company in Retail, the explicit main company being deleted", in("primary", str("industry", "equals", "Retail")), []string{"bob", "dan"}},
		{"no company", domain.CompanyCondition{Operator: "not_in", Scope: "any"}, []string{"cid"}},
		{"main company not in Health, or none", domain.CompanyCondition{Operator: "not_in", Scope: "primary", Filters: []*domain.DimensionFilter{str("industry", "equals", "Health")}}, []string{"bob", "cid", "dan"}},
		{"role contains, any case", role("contains", "purchas"), []string{"ada"}},
		{"role equals, any case", role("equals", " cto "), []string{"ada"}},
		{"role not set", role("is_not_set", ""), []string{"bob", "eve"}},
		{"role contains % _ and backslash taken literally", role("contains", `50%_a\b`), []string{"dan"}},
		{"domain equals, normalized", in("any", str("domain", "equals", "Acme.com")), []string{"ada", "eve"}},
		{"domain contains", in("any", str("domain", "contains", "beta")), []string{"ada", "bob", "dan", "eve"}},
		{"no domain of the company equals", in("any", str("domain", "not_equals", "acme.com")), []string{"ada", "bob", "dan", "eve"}},
		{"domain of a company being deleted left out", in("any", str("domain", "equals", "gone.org")), []string{}},
		{"employee count above 10.5", in("any", num("employee_count", "gt", 10.5)), []string{"ada", "eve"}},
		{"employee count below 10.5", in("any", num("employee_count", "lt", 10.5)), []string{"ada", "bob", "dan", "eve"}},
		{"two filters on the same company", in("any", str("industry", "equals", "Health"), str("city", "equals", "Paris")), []string{}},
		{"datetime before a date", in("any", &domain.DimensionFilter{FieldName: "custom_datetime_1", FieldType: "time", Operator: "before_date", StringValues: []string{"2026-02-01"}}), []string{"ada", "eve"}},
		{"JSON string", in("any", &domain.DimensionFilter{FieldName: "custom_json_1", FieldType: "json", Operator: "equals", JSONPath: []string{"tier"}, StringValues: []string{"gold"}}), []string{"ada", "bob", "dan", "eve"}},
	}
	for _, tc := range cases {
		for _, mode := range modes {
			t.Run(tc.name+"/"+mode.name, func(t *testing.T) {
				got, err := mode.eval(t, f.db, companyLeaf(tc.cond))
				require.NoError(t, err)
				assert.Equal(t, tc.want, got)
			})
		}
	}

	// is_set and is_not_set on a nested JSON key read the whole path, for a company's custom field
	// and a contact's alike, in the three ways a condition compiles; is_not_set takes an empty field.
	t.Run("JSON is_set and is_not_set check the whole path", func(t *testing.T) {
		g := fixture(t)
		withBilling := g.company(t, &domain.Company{Name: "No plan", CustomJSON1: &domain.NullableJSON{Data: map[string]any{"billing": map[string]any{}}}})
		nullPlan := g.company(t, &domain.Company{Name: "Null plan", CustomJSON1: &domain.NullableJSON{Data: map[string]any{"billing": map[string]any{"plan": nil}}}})
		empty := g.company(t, &domain.Company{Name: "Empty"})
		xan, yul, zoe := g.contact(t, "xan@example.test"), g.contact(t, "yul@example.test"), g.contact(t, "zoe@example.test")
		g.contact(t, "wes@example.test")
		g.linkAt(t, xan, withBilling, true, nil, time.Now().Add(-time.Hour))
		g.linkAt(t, yul, nullPlan, true, nil, time.Now().Add(-time.Hour))
		g.linkAt(t, zoe, empty, true, nil, time.Now().Add(-time.Hour))
		for email, value := range map[string]string{"xan": `{"billing":{}}`, "yul": `{"billing":{"plan":null}}`, "zoe": `{"billing":"plan"}`} {
			_, err := g.db.Exec(`UPDATE contacts SET custom_json_1 = $2::jsonb WHERE email = $1`, email+"@example.test", value)
			require.NoError(t, err)
		}
		plan := func(op string) *domain.DimensionFilter {
			return &domain.DimensionFilter{FieldName: "custom_json_1", FieldType: "json", Operator: op, JSONPath: []string{"billing", "plan"}}
		}
		contactLeaf := func(op string) *domain.TreeNode {
			return &domain.TreeNode{Kind: "leaf", Leaf: &domain.TreeNodeLeaf{Source: "contacts", Contact: &domain.ContactCondition{Filters: []*domain.DimensionFilter{plan(op)}}}}
		}
		for _, mode := range modes {
			got, err := mode.eval(t, g.db, companyLeaf(in("any", plan("is_set"))))
			require.NoError(t, err, mode.name)
			assert.Equal(t, []string{"yul"}, got, mode.name+": company is_set")
			got, err = mode.eval(t, g.db, companyLeaf(in("any", plan("is_not_set"))))
			require.NoError(t, err, mode.name)
			assert.Equal(t, []string{"xan", "zoe"}, got, mode.name+": company is_not_set")

			got, err = mode.eval(t, g.db, contactLeaf("is_set"))
			require.NoError(t, err, mode.name)
			assert.Equal(t, []string{"yul"}, got, mode.name+": contact is_set")
			got, err = mode.eval(t, g.db, contactLeaf("is_not_set"))
			require.NoError(t, err, mode.name)
			assert.Equal(t, []string{"wes", "xan", "zoe"}, got, mode.name+": contact is_not_set, an empty field included")
		}
	})

	t.Run("a JSON value that cannot be converted raises in a segment and reads as absent elsewhere", func(t *testing.T) {
		tree := companyLeaf(in("any", &domain.DimensionFilter{FieldName: "custom_json_1", FieldType: "number", Operator: "gt", JSONPath: []string{"tier"}, NumberValues: []float64{1}}))
		_, err := modes[0].eval(t, f.db, tree)
		require.Error(t, err, "Beta's tier is not a number")
		for _, mode := range modes[1:] {
			got, err := mode.eval(t, f.db, tree)
			require.NoError(t, err, mode.name)
			assert.Equal(t, []string{"ada", "eve"}, got, mode.name)
		}
	})

	t.Run("the main company is the one contact reads show", func(t *testing.T) {
		links := repository.NewContactCompanyRepository(suite.ServerManager.GetApp().GetWorkspaceRepository())
		read, err := links.ListContactCompanies(context.Background(), f.ws, []string{w.ada, w.bob, w.dan, w.ev})
		require.NoError(t, err)
		for _, company := range []string{w.acme, w.beta} {
			var name string
			require.NoError(t, f.db.QueryRow(`SELECT name FROM companies WHERE id = $1`, company).Scan(&name))
			want := []string{}
			for contact, email := range map[string]string{w.ada: "ada", w.bob: "bob", w.dan: "dan", w.ev: "eve"} {
				for _, c := range read[contact] {
					if c.IsPrimary && c.CompanyID == company {
						want = append(want, email)
					}
				}
			}
			sort.Strings(want)
			got, err := modes[0].eval(t, f.db, companyLeaf(in("primary", str("name", "equals", name))))
			require.NoError(t, err)
			assert.Equal(t, want, got, name)
		}
	})

	t.Run("every field with every operator of its type", func(t *testing.T) {
		values := map[string]func(field, op string) *domain.DimensionFilter{
			"string": func(field, op string) *domain.DimensionFilter {
				if op == "is_set" || op == "is_not_set" {
					return str(field, op)
				}
				// A value that is also a valid domain, so that every string field takes it.
				return str(field, op, "acme.com")
			},
			"number": func(field, op string) *domain.DimensionFilter {
				if op == "is_set" || op == "is_not_set" {
					return &domain.DimensionFilter{FieldName: field, FieldType: "number", Operator: op}
				}
				return num(field, op, 10.5)
			},
			"time": func(field, op string) *domain.DimensionFilter {
				switch op {
				case "is_set", "is_not_set":
					return &domain.DimensionFilter{FieldName: field, FieldType: "time", Operator: op}
				case "in_date_range", "not_in_date_range":
					return &domain.DimensionFilter{FieldName: field, FieldType: "time", Operator: op, StringValues: []string{"2026-01-01", "2026-02-01"}}
				case "in_the_last_days", "not_in_the_last_days":
					return &domain.DimensionFilter{FieldName: field, FieldType: "time", Operator: op, StringValues: []string{"30"}}
				default:
					return &domain.DimensionFilter{FieldName: field, FieldType: "time", Operator: op, StringValues: []string{"2026-02-01"}}
				}
			},
			"json": func(field, op string) *domain.DimensionFilter {
				switch op {
				case "is_set", "is_not_set":
					return &domain.DimensionFilter{FieldName: field, FieldType: "json", Operator: op, JSONPath: []string{"tier"}}
				case "in_array":
					return &domain.DimensionFilter{FieldName: field, FieldType: "json", Operator: op, JSONPath: []string{"tags"}, StringValues: []string{"vip"}}
				default:
					return &domain.DimensionFilter{FieldName: field, FieldType: "json", Operator: op, JSONPath: []string{"tier"}, StringValues: []string{"gold"}}
				}
			},
		}
		operators := map[string][]string{
			"string": {"is_set", "is_not_set", "equals", "not_equals", "contains", "not_contains"},
			"number": {"is_set", "is_not_set", "equals", "not_equals", "gt", "lt", "gte", "lte"},
			"time":   {"is_set", "is_not_set", "before_date", "after_date", "in_date_range", "not_in_date_range", "in_the_last_days", "not_in_the_last_days"},
			"json":   {"is_set", "is_not_set", "equals", "not_equals", "contains", "not_contains", "in_array"},
		}
		var fields []string
		for name := range domain.CompanyFilterFields {
			fields = append(fields, name)
		}
		sort.Strings(fields)
		ran, want := 0, 0
		for _, field := range fields {
			typ := domain.CompanyFilterFields[field].Type
			require.Contains(t, operators, typ, "field %s", field)
			want += 2 * len(operators[typ])
			for _, op := range operators[typ] {
				for _, scope := range []string{"any", "primary"} {
					tree := companyLeaf(in(scope, values[typ](field, op)))
					require.NoError(t, tree.Validate(), "%s %s %s", field, op, scope)
					var first []string
					for i, mode := range modes {
						got, err := mode.eval(t, f.db, tree)
						require.NoError(t, err, "%s %s %s, %s", field, op, scope, mode.name)
						if i == 0 {
							first = got
						} else {
							assert.Equal(t, first, got, "%s %s %s: %s agrees with the segment", field, op, scope, mode.name)
						}
					}
					ran++
				}
			}
		}
		assert.Equal(t, want, ran, "every field ran with every operator of its type, in both scopes")
	})
}
