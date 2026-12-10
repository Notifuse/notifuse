package domain

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func fullTemplateCompany(id string) TemplateCompany {
	s := func(v string) *string { return &v }
	f := func(v float64) *float64 { return &v }
	at := time.Date(2026, 12, 10, 8, 30, 0, 123456000, time.UTC)
	return TemplateCompany{
		ID: id, ExternalID: s("ext-" + id), Name: "Acme " + id, Domain: s(id + ".example"), Role: s("buyer"),
		Industry: s("Retail"), EmployeeCount: f(50), AnnualRevenue: f(1250000.5), Phone: s("+33 1 23 45 67 89"),
		AddressLine1: s("1 rue de la Paix"), AddressLine2: s("Bât. B"), Postcode: s("75002"), City: s("Paris"),
		State: s("IDF"), Country: s("FR"),
		CustomString1: s("a"), CustomString2: s("b"), CustomString3: s("c"), CustomString4: s("d"), CustomString5: s("e"),
		CustomNumber1: f(1), CustomNumber2: f(2), CustomNumber3: f(3), CustomNumber4: f(4), CustomNumber5: f(5),
		CustomDatetime1: &at, CustomDatetime2: &at, CustomDatetime3: &at, CustomDatetime4: &at, CustomDatetime5: &at,
	}
}

// jsonRoundTrip gives v as the compiler and the stored data see it after JSON.
func jsonRoundTrip(t *testing.T, v any) any {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	var out any
	require.NoError(t, json.Unmarshal(b, &out))
	return out
}

func TestBuildCompanyTemplateData(t *testing.T) {
	t.Run("no company", func(t *testing.T) {
		company, list := BuildCompanyTemplateData(nil)
		assert.Nil(t, company)
		assert.Nil(t, list)
		company, list = BuildCompanyTemplateData([]TemplateCompany{})
		assert.Nil(t, company)
		assert.Nil(t, list)
	})

	t.Run("one company with every field", func(t *testing.T) {
		company, list := BuildCompanyTemplateData([]TemplateCompany{fullTemplateCompany("c1")})
		require.NotNil(t, company)
		require.Len(t, list, 1)
		assert.Equal(t, company, list[0], "the primary carries the same fields in both")
		assert.Equal(t, "c1", company["id"])
		assert.Equal(t, "ext-c1", company["external_id"])
		assert.Equal(t, "Acme c1", company["name"])
		assert.Equal(t, "c1.example", company["domain"])
		assert.Equal(t, "buyer", company["role"])
		assert.Equal(t, true, company["is_primary"])
		assert.Equal(t, float64(50), company["employee_count"])
		assert.Equal(t, 1250000.5, company["annual_revenue"])
		assert.Equal(t, "Paris", company["city"])
		assert.Equal(t, "e", company["custom_string_5"])
		assert.Equal(t, float64(5), company["custom_number_5"])
		// Dates are written to the second, like NullableTime (the API and the contact's own dates).
		assert.Equal(t, "2026-12-10T08:30:00Z", company["custom_datetime_1"])
		want, err := json.Marshal(NullableTime{Time: time.Date(2026, 12, 10, 8, 30, 0, 123456000, time.UTC)})
		require.NoError(t, err)
		assert.Equal(t, `"`+company["custom_datetime_1"].(string)+`"`, string(want))
		for _, k := range []string{"custom_json_1", "domains", "created_at", "updated_at"} {
			assert.NotContains(t, company, k)
		}
	})

	t.Run("output is stable under a JSON round trip", func(t *testing.T) {
		company, list := BuildCompanyTemplateData([]TemplateCompany{fullTemplateCompany("c1"), fullTemplateCompany("c2")})
		assert.Equal(t, jsonRoundTrip(t, company), any(company))
		assert.Equal(t, jsonRoundTrip(t, list), any(list))
	})

	t.Run("null columns are left out, is_primary stays", func(t *testing.T) {
		company, list := BuildCompanyTemplateData([]TemplateCompany{{ID: "c1", Name: "Acme"}, {ID: "c2", Name: "Beta"}})
		assert.Equal(t, map[string]any{"id": "c1", "name": "Acme", "is_primary": true}, company)
		require.Len(t, list, 2)
		other := list[1].(map[string]any)
		assert.Equal(t, map[string]any{"id": "c2", "name": "Beta", "is_primary": false}, other)
	})

	t.Run("other companies carry identity fields only", func(t *testing.T) {
		_, list := BuildCompanyTemplateData([]TemplateCompany{fullTemplateCompany("c1"), fullTemplateCompany("c2")})
		require.Len(t, list, 2)
		assert.Equal(t, map[string]any{
			"id": "c2", "external_id": "ext-c2", "name": "Acme c2", "domain": "c2.example", "role": "buyer", "is_primary": false,
		}, list[1])
	})

	t.Run("the first company is the effective primary, without any flag", func(t *testing.T) {
		company, list := BuildCompanyTemplateData([]TemplateCompany{{ID: "old", Name: "Old"}, {ID: "new", Name: "New"}})
		assert.Equal(t, "old", company["id"])
		assert.Equal(t, true, list[0].(map[string]any)["is_primary"])
		assert.Equal(t, false, list[1].(map[string]any)["is_primary"])
	})

	t.Run("at most ten companies", func(t *testing.T) {
		var in []TemplateCompany
		for i := 0; i < 11; i++ {
			in = append(in, TemplateCompany{ID: string(rune('a' + i)), Name: "N"})
		}
		_, list := BuildCompanyTemplateData(in)
		require.Len(t, list, MaxTemplateCompanies)
		assert.Equal(t, "j", list[9].(map[string]any)["id"])
		_, list = BuildCompanyTemplateData(in[:10])
		assert.Len(t, list, 10)
	})

	t.Run("non-finite numbers are left out", func(t *testing.T) {
		nan, inf, ninf := math.NaN(), math.Inf(1), math.Inf(-1)
		c := TemplateCompany{ID: "c1", Name: "Acme", EmployeeCount: &nan, AnnualRevenue: &inf, CustomNumber1: &ninf}
		company, _ := BuildCompanyTemplateData([]TemplateCompany{c})
		for _, k := range []string{"employee_count", "annual_revenue", "custom_number_1"} {
			assert.NotContains(t, company, k)
		}
	})

	t.Run("text to escape and four-byte characters", func(t *testing.T) {
		name := `<b>"Acme" 😀</b>` + " "
		company, list := BuildCompanyTemplateData([]TemplateCompany{{ID: "c1", Name: name}})
		assert.Equal(t, name, company["name"])
		_, err := json.Marshal(map[string]any{"company": company, "companies": list})
		assert.NoError(t, err)
	})
}

func TestBuildCompanyTemplateDataSizeCap(t *testing.T) {
	size := func(company map[string]any, list []any) int {
		b, err := json.Marshal(map[string]any{"company": company, "companies": list})
		require.NoError(t, err)
		return len(b)
	}
	big := func(id string) TemplateCompany {
		c := fullTemplateCompany(id)
		long := strings.Repeat("😀", 255)
		for _, p := range []**string{&c.ExternalID, &c.Domain, &c.Role, &c.Industry, &c.Phone, &c.AddressLine1, &c.AddressLine2,
			&c.Postcode, &c.City, &c.State, &c.Country, &c.CustomString1, &c.CustomString2, &c.CustomString3, &c.CustomString4, &c.CustomString5} {
			v := long
			*p = &v
		}
		c.Name = strings.Repeat("<", 255)
		return c
	}

	t.Run("small data is kept whole", func(t *testing.T) {
		in := []TemplateCompany{fullTemplateCompany("c1"), fullTemplateCompany("c2")}
		company, list := BuildCompanyTemplateData(in)
		assert.Len(t, list, 2)
		assert.Contains(t, company, "custom_string_1")
	})

	t.Run("other companies go first, from the end", func(t *testing.T) {
		in := []TemplateCompany{fullTemplateCompany("p")}
		for i := 0; i < 9; i++ {
			c := big(string(rune('a' + i)))
			in = append(in, c)
		}
		company, list := BuildCompanyTemplateData(in)
		assert.LessOrEqual(t, size(company, list), MaxTemplateCompaniesBytes)
		assert.Less(t, len(list), 10)
		assert.Contains(t, company, "custom_string_1", "the primary keeps its fields")
		for i, item := range list[1:] {
			assert.Equal(t, string(rune('a'+i)), item.(map[string]any)["id"], "kept in order from the start")
		}
	})

	t.Run("then the primary's custom fields, then its identity only", func(t *testing.T) {
		company, list := BuildCompanyTemplateData([]TemplateCompany{big("p"), big("q")})
		assert.LessOrEqual(t, size(company, list), MaxTemplateCompaniesBytes)
		assert.Len(t, list, 1)
		assert.Equal(t, company, list[0])
		assert.Equal(t, "p", company["id"])
		assert.Equal(t, strings.Repeat("<", 255), company["name"])
		assert.NotContains(t, company, "custom_string_1")
	})

	t.Run("identity only when custom fields are not enough", func(t *testing.T) {
		company, list := BuildCompanyTemplateData([]TemplateCompany{big("p")})
		assert.LessOrEqual(t, size(company, list), MaxTemplateCompaniesBytes)
		keys := []string{}
		for k := range company {
			keys = append(keys, k)
		}
		assert.ElementsMatch(t, []string{"id", "name", "domain", "is_primary"}, keys)
	})

	t.Run("custom fields alone are enough", func(t *testing.T) {
		c := fullTemplateCompany("p")
		long := strings.Repeat("😀", 255)
		for _, p := range []**string{&c.CustomString1, &c.CustomString2, &c.CustomString3, &c.CustomString4, &c.CustomString5,
			&c.AddressLine1, &c.AddressLine2} {
			v := long
			*p = &v
		}
		short := strings.Repeat("😀", 100)
		for _, p := range []**string{&c.Industry, &c.City, &c.State, &c.Country} {
			v := short
			*p = &v
		}
		company, list := BuildCompanyTemplateData([]TemplateCompany{c})
		assert.LessOrEqual(t, size(company, list), MaxTemplateCompaniesBytes)
		assert.NotContains(t, company, "custom_string_1")
		assert.NotContains(t, company, "custom_number_1")
		assert.Contains(t, company, "city")
	})
}

func TestAddCompaniesToTemplateData(t *testing.T) {
	companies := []TemplateCompany{{ID: "c1", Name: "Acme"}, {ID: "c2", Name: "Beta"}}

	t.Run("contact as MapOfAny", func(t *testing.T) {
		data := MapOfAny{"contact": MapOfAny{"email": "a@example.com"}}
		AddCompaniesToTemplateData(data, companies)
		contact := data["contact"].(MapOfAny)
		assert.Equal(t, "Acme", contact["company"].(map[string]any)["name"])
		assert.Len(t, contact["companies"], 2)
		assert.Equal(t, "a@example.com", contact["email"])
	})

	t.Run("contact as a plain map", func(t *testing.T) {
		data := MapOfAny{"contact": map[string]interface{}{"email": "a@example.com"}}
		AddCompaniesToTemplateData(data, companies)
		contact := data["contact"].(map[string]interface{})
		assert.Equal(t, "Acme", contact["company"].(map[string]any)["name"])
	})

	t.Run("no contact key: nothing", func(t *testing.T) {
		data := MapOfAny{"broadcast": "x"}
		AddCompaniesToTemplateData(data, companies)
		assert.Equal(t, MapOfAny{"broadcast": "x"}, data)
		AddCompaniesToTemplateData(nil, companies)
	})

	t.Run("no company: keys absent", func(t *testing.T) {
		data := MapOfAny{"contact": MapOfAny{"email": "a@example.com"}}
		AddCompaniesToTemplateData(data, nil)
		assert.Equal(t, MapOfAny{"email": "a@example.com"}, data["contact"])
	})

	t.Run("the contact stays stable under a JSON round trip", func(t *testing.T) {
		data := MapOfAny{"contact": map[string]any{"email": "a@example.com"}}
		AddCompaniesToTemplateData(data, []TemplateCompany{fullTemplateCompany("c1"), fullTemplateCompany("c2")})
		assert.Equal(t, jsonRoundTrip(t, data["contact"]), data["contact"])
	})
}
