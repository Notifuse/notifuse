package domain

import (
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func ns(s string) *NullableString { return &NullableString{String: s} }

func TestCompanyValidateLengths(t *testing.T) {
	long := func(n int) string { return strings.Repeat("a", n) }
	fields := []struct {
		name string
		max  int
		set  func(c *Company, v string)
	}{
		{"name", 255, func(c *Company, v string) { c.Name = v }},
		{"external_id", 255, func(c *Company, v string) { c.ExternalID = ns(v) }},
		{"industry", 100, func(c *Company, v string) { c.Industry = ns(v) }},
		{"phone", 50, func(c *Company, v string) { c.Phone = ns(v) }},
		{"address_line_1", 255, func(c *Company, v string) { c.AddressLine1 = ns(v) }},
		{"address_line_2", 255, func(c *Company, v string) { c.AddressLine2 = ns(v) }},
		{"postcode", 20, func(c *Company, v string) { c.Postcode = ns(v) }},
		{"city", 100, func(c *Company, v string) { c.City = ns(v) }},
		{"state", 100, func(c *Company, v string) { c.State = ns(v) }},
		{"country", 100, func(c *Company, v string) { c.Country = ns(v) }},
		{"custom_string_1", 255, func(c *Company, v string) { c.CustomString1 = ns(v) }},
		{"custom_string_5", 255, func(c *Company, v string) { c.CustomString5 = ns(v) }},
	}
	for _, f := range fields {
		t.Run(f.name, func(t *testing.T) {
			ok := &Company{Name: "Acme"}
			f.set(ok, long(f.max))
			require.NoError(t, ok.Validate())

			tooLong := &Company{Name: "Acme"}
			f.set(tooLong, long(f.max+1))
			err := tooLong.Validate()
			require.Error(t, err)
			assert.Contains(t, err.Error(), f.name)
		})
	}
	t.Run("lengths count characters, not bytes", func(t *testing.T) {
		require.NoError(t, (&Company{Name: "Acme", City: ns(strings.Repeat("é", 100))}).Validate())
	})
}

func TestCompanyValidateName(t *testing.T) {
	c := &Company{Name: "  Groupe Martin  "}
	require.NoError(t, c.Validate())
	assert.Equal(t, "Groupe Martin", c.Name, "trimmed")

	// A name can be left out of an update; a creation needs one (RequireName).
	blank := &Company{Name: "   "}
	require.NoError(t, blank.Validate())
	assert.Equal(t, "", blank.Name)
	assert.ErrorIs(t, blank.RequireName(), ErrCompanyNameRequired)
	assert.NoError(t, c.RequireName())
}

func TestCompanyValidateExternalID(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   *NullableString
		want *NullableString
	}{
		{"absent", nil, nil},
		{"null", &NullableString{IsNull: true}, &NullableString{IsNull: true}},
		{"empty becomes null", ns(""), &NullableString{IsNull: true}},
		{"blank becomes null", ns("   "), &NullableString{IsNull: true}},
		{"trimmed", ns(" crm-1 "), ns("crm-1")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &Company{Name: "Acme", ExternalID: tc.in}
			require.NoError(t, c.Validate())
			assert.Equal(t, tc.want, c.ExternalID)
		})
	}
}

func TestCompanyValidateNumbers(t *testing.T) {
	for _, tc := range []struct {
		name  string
		count *NullableFloat64
		ok    bool
	}{
		{"absent", nil, true},
		{"null", &NullableFloat64{IsNull: true}, true},
		{"zero", &NullableFloat64{Float64: 0}, true},
		{"whole", &NullableFloat64{Float64: 1200}, true},
		{"largest integer", &NullableFloat64{Float64: math.MaxInt32}, true},
		{"fraction", &NullableFloat64{Float64: 12.5}, false},
		{"negative", &NullableFloat64{Float64: -1}, false},
		{"beyond an integer column", &NullableFloat64{Float64: math.MaxInt32 + 1}, false},
		{"not a number", &NullableFloat64{Float64: math.NaN()}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := (&Company{Name: "Acme", EmployeeCount: tc.count}).Validate()
			if tc.ok {
				assert.NoError(t, err)
			} else {
				require.Error(t, err)
				assert.Contains(t, err.Error(), "employee_count")
			}
		})
	}
	assert.Error(t, (&Company{Name: "Acme", AnnualRevenue: &NullableFloat64{Float64: math.Inf(1)}}).Validate())
	assert.NoError(t, (&Company{Name: "Acme", AnnualRevenue: &NullableFloat64{Float64: 1.5e9}}).Validate())
	assert.Error(t, (&Company{Name: "Acme", CustomNumber3: &NullableFloat64{Float64: math.NaN()}}).Validate())
}

func TestCompanyValidateDomains(t *testing.T) {
	t.Run("normalized, deduplicated, order kept", func(t *testing.T) {
		c := &Company{Name: "Acme", Domains: []string{"https://www.Acme.com/about", "acme.fr", "ACME.com", "acme.fr."}}
		require.NoError(t, c.Validate())
		assert.Equal(t, []string{"acme.com", "acme.fr"}, c.Domains)
	})
	t.Run("absent list leaves the domains alone, empty list removes them", func(t *testing.T) {
		absent := &Company{Name: "Acme"}
		require.NoError(t, absent.Validate())
		assert.Nil(t, absent.Domains)
		empty := &Company{Name: "Acme", Domains: []string{}}
		require.NoError(t, empty.Validate())
		assert.NotNil(t, empty.Domains)
		assert.Empty(t, empty.Domains)
	})
	t.Run("webmail refused with its position", func(t *testing.T) {
		err := (&Company{Name: "Acme", Domains: []string{"acme.com", "gmail.com"}}).Validate()
		require.Error(t, err)
		assert.True(t, errors.Is(err, ErrFreeMailCompanyDomain))
		assert.Contains(t, err.Error(), "domains[1]")
	})
	t.Run("invalid domain refused", func(t *testing.T) {
		err := (&Company{Name: "Acme", Domains: []string{"not a domain"}}).Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "domains[0]")
	})
	t.Run("too many domains", func(t *testing.T) {
		many := make([]string, MaxDomainsPerCompany+1)
		for i := range many {
			many[i] = "d" + strings.Repeat("x", i%7) + string(rune('a'+i%26)) + ".acme" + string(rune('a'+i/26)) + ".com"
		}
		err := (&Company{Name: "Acme", Domains: many}).Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "domains")
	})
	t.Run("primary domain normalized and in the list", func(t *testing.T) {
		c := &Company{Name: "Acme", Domains: []string{"acme.com", "acme.fr"}, PrimaryDomain: "WWW.ACME.FR"}
		require.NoError(t, c.Validate())
		assert.Equal(t, "acme.fr", c.PrimaryDomain)

		err := (&Company{Name: "Acme", Domains: []string{"acme.com"}, PrimaryDomain: "acme.fr"}).Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "primary_domain")
	})
	t.Run("primary domain without a list designates one of the current domains", func(t *testing.T) {
		c := &Company{Name: "Acme", PrimaryDomain: "acme.fr"}
		require.NoError(t, c.Validate())
		assert.Equal(t, "acme.fr", c.PrimaryDomain)
	})
}

func TestCompanyValidateID(t *testing.T) {
	assert.NoError(t, (&Company{ID: "0123456789abcdef0123456789abcdef"}).Validate())
	err := (&Company{ID: strings.Repeat("a", 33)}).Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "id")
}

func TestNewCompanyID(t *testing.T) {
	a, b := NewCompanyID(), NewCompanyID()
	assert.Len(t, a, 32)
	assert.NotEqual(t, a, b)
	assert.Equal(t, strings.ToLower(a), a)
	assert.NotContains(t, a, "-")
}

func TestFinalPrimaryDomain(t *testing.T) {
	for _, tc := range []struct {
		name               string
		current, requested []string
		currentPrimary     string
		designated         string
		want               string
	}{
		{"first domain of a new company", nil, []string{"a.com", "b.com"}, "", "", "a.com"},
		{"designated wins", []string{"a.com"}, []string{"a.com", "b.com"}, "a.com", "b.com", "b.com"},
		{"current primary kept when still listed", []string{"a.com", "b.com"}, []string{"a.com", "b.com", "c.com"}, "b.com", "", "b.com"},
		{"current primary removed: first of the new list", []string{"a.com", "b.com"}, []string{"c.com", "a.com"}, "b.com", "", "c.com"},
		{"no list: current domains, designated", []string{"a.com", "b.com"}, nil, "a.com", "b.com", "b.com"},
		{"no list: current kept", []string{"a.com", "b.com"}, nil, "a.com", "", "a.com"},
		{"no list, no current primary: first current", []string{"a.com", "b.com"}, nil, "", "", "a.com"},
		{"empty list: none", []string{"a.com"}, []string{}, "a.com", "", ""},
		{"no domains at all", nil, nil, "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, FinalPrimaryDomain(tc.current, tc.currentPrimary, tc.requested, tc.designated))
		})
	}
}

func TestPlanCompanyDomains(t *testing.T) {
	add, remove := PlanCompanyDomains([]string{"a.com", "b.com", "c.com"}, []string{"d.com", "b.com", "a.com"})
	assert.Equal(t, []string{"d.com"}, add)
	assert.Equal(t, []string{"c.com"}, remove)

	add, remove = PlanCompanyDomains([]string{"a.com"}, nil)
	assert.Empty(t, add, "no list in the request: the domains do not change")
	assert.Empty(t, remove)

	add, remove = PlanCompanyDomains([]string{"b.com", "a.com"}, []string{})
	assert.Empty(t, add)
	assert.Equal(t, []string{"a.com", "b.com"}, remove, "in domain order, the lock order")

	add, _ = PlanCompanyDomains(nil, []string{"z.com", "m.com"})
	assert.Equal(t, []string{"m.com", "z.com"}, add, "inserted in domain order")
}
