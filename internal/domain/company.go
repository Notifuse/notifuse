package domain

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// MaxDomainsPerCompany bounds the domains one company holds, and so one request's list.
const MaxDomainsPerCompany = 100

// ErrCompanyNameRequired: a company is created with a name.
var ErrCompanyNameRequired = errors.New("name is required to create a company")

// ErrCompanyNameEmpty: a name given empty or null; a company's name can change, not be emptied.
var ErrCompanyNameEmpty = errors.New("name cannot be empty")

// Company is a company that contacts are linked to. Its domains belong to it alone.
type Company struct {
	ID         string          `json:"id,omitempty"`
	ExternalID *NullableString `json:"external_id,omitempty"`
	Name       string          `json:"name,omitempty"`

	Industry      *NullableString  `json:"industry,omitempty"`
	EmployeeCount *NullableFloat64 `json:"employee_count,omitempty"`
	// AnnualRevenue carries no currency.
	AnnualRevenue *NullableFloat64 `json:"annual_revenue,omitempty"`
	Phone         *NullableString  `json:"phone,omitempty"`
	AddressLine1  *NullableString  `json:"address_line_1,omitempty"`
	AddressLine2  *NullableString  `json:"address_line_2,omitempty"`
	Postcode      *NullableString  `json:"postcode,omitempty"`
	City          *NullableString  `json:"city,omitempty"`
	State         *NullableString  `json:"state,omitempty"`
	Country       *NullableString  `json:"country,omitempty"`

	CustomString1 *NullableString `json:"custom_string_1,omitempty"`
	CustomString2 *NullableString `json:"custom_string_2,omitempty"`
	CustomString3 *NullableString `json:"custom_string_3,omitempty"`
	CustomString4 *NullableString `json:"custom_string_4,omitempty"`
	CustomString5 *NullableString `json:"custom_string_5,omitempty"`

	CustomNumber1 *NullableFloat64 `json:"custom_number_1,omitempty"`
	CustomNumber2 *NullableFloat64 `json:"custom_number_2,omitempty"`
	CustomNumber3 *NullableFloat64 `json:"custom_number_3,omitempty"`
	CustomNumber4 *NullableFloat64 `json:"custom_number_4,omitempty"`
	CustomNumber5 *NullableFloat64 `json:"custom_number_5,omitempty"`

	CustomDatetime1 *NullableTime `json:"custom_datetime_1,omitempty"`
	CustomDatetime2 *NullableTime `json:"custom_datetime_2,omitempty"`
	CustomDatetime3 *NullableTime `json:"custom_datetime_3,omitempty"`
	CustomDatetime4 *NullableTime `json:"custom_datetime_4,omitempty"`
	CustomDatetime5 *NullableTime `json:"custom_datetime_5,omitempty"`

	CustomJSON1 *NullableJSON `json:"custom_json_1,omitempty"`
	CustomJSON2 *NullableJSON `json:"custom_json_2,omitempty"`
	CustomJSON3 *NullableJSON `json:"custom_json_3,omitempty"`
	CustomJSON4 *NullableJSON `json:"custom_json_4,omitempty"`
	CustomJSON5 *NullableJSON `json:"custom_json_5,omitempty"`

	// CreatedAt and UpdatedAt are set by the server.
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`

	// Domains, in a request, replaces the company's list when given (nil leaves it alone, an
	// empty list removes every domain). In a response it lists them, the primary one first.
	Domains []string `json:"domains,omitempty"`
	// PrimaryDomain designates, in a request, the domain to make primary; in a response it is
	// the primary domain.
	PrimaryDomain string `json:"primary_domain,omitempty"`

	// Stats, in a response that asks for them, are the figures of the company's card. A
	// request ignores them.
	Stats *CompanyStats `json:"stats,omitempty"`
}

// CompanyStats are the figures of a company's card, over the contacts linked to it.
type CompanyStats struct {
	ContactCount int `json:"contact_count"`
	// PrimaryContactCount counts the contacts whose effective primary company it is.
	PrimaryContactCount int        `json:"primary_contact_count"`
	LastLinkedAt        *time.Time `json:"last_linked_at,omitempty"`
}

// NewCompanyID returns a new company id: a random UUID v4 without dashes.
func NewCompanyID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(fmt.Sprintf("crypto/rand failed: %v", err))
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return hex.EncodeToString(b[:])
}

// Validate normalizes the company in place (trimmed name and external_id, an empty
// external_id made null, domains normalized and deduplicated in their order) and checks the
// lengths the columns allow. It does not require a name: RequireName does, at creation.
func (c *Company) Validate() error {
	c.ID = strings.TrimSpace(c.ID)
	if utf8.RuneCountInString(c.ID) > 32 {
		return fmt.Errorf("id must be at most 32 characters")
	}
	c.Name = strings.TrimSpace(c.Name)
	if c.ExternalID != nil && !c.ExternalID.IsNull {
		c.ExternalID.String = strings.TrimSpace(c.ExternalID.String)
		if c.ExternalID.String == "" {
			c.ExternalID = &NullableString{IsNull: true}
		}
	}
	if err := checkLength("name", c.Name, 255); err != nil {
		return err
	}
	for _, f := range []struct {
		name  string
		value *NullableString
		max   int
	}{
		{"external_id", c.ExternalID, 255},
		{"industry", c.Industry, 100},
		{"phone", c.Phone, 50},
		{"address_line_1", c.AddressLine1, 255},
		{"address_line_2", c.AddressLine2, 255},
		{"postcode", c.Postcode, 20},
		{"city", c.City, 100},
		{"state", c.State, 100},
		{"country", c.Country, 100},
		{"custom_string_1", c.CustomString1, 255},
		{"custom_string_2", c.CustomString2, 255},
		{"custom_string_3", c.CustomString3, 255},
		{"custom_string_4", c.CustomString4, 255},
		{"custom_string_5", c.CustomString5, 255},
	} {
		if f.value != nil && !f.value.IsNull {
			if err := checkLength(f.name, f.value.String, f.max); err != nil {
				return err
			}
		}
	}
	if n := c.EmployeeCount; n != nil && !n.IsNull {
		if math.IsNaN(n.Float64) || n.Float64 < 0 || n.Float64 > math.MaxInt32 || n.Float64 != math.Trunc(n.Float64) {
			return fmt.Errorf("employee_count must be a whole number from 0 to %d", math.MaxInt32)
		}
	}
	for _, f := range []struct {
		name  string
		value *NullableFloat64
	}{
		{"annual_revenue", c.AnnualRevenue},
		{"custom_number_1", c.CustomNumber1},
		{"custom_number_2", c.CustomNumber2},
		{"custom_number_3", c.CustomNumber3},
		{"custom_number_4", c.CustomNumber4},
		{"custom_number_5", c.CustomNumber5},
	} {
		if f.value != nil && !f.value.IsNull && (math.IsNaN(f.value.Float64) || math.IsInf(f.value.Float64, 0)) {
			return fmt.Errorf("%s must be a finite number", f.name)
		}
	}

	if c.Domains != nil {
		if len(c.Domains) > MaxDomainsPerCompany {
			return fmt.Errorf("domains: at most %d per company", MaxDomainsPerCompany)
		}
		normalized := make([]string, 0, len(c.Domains))
		seen := map[string]bool{}
		for i, raw := range c.Domains {
			d, err := NormalizeCompanyDomain(raw)
			if err != nil {
				return fmt.Errorf("domains[%d]: %w", i, err)
			}
			if !seen[d] {
				seen[d] = true
				normalized = append(normalized, d)
			}
		}
		c.Domains = normalized
	}
	if c.PrimaryDomain = strings.TrimSpace(c.PrimaryDomain); c.PrimaryDomain != "" {
		d, err := NormalizeCompanyDomain(c.PrimaryDomain)
		if err != nil {
			return fmt.Errorf("primary_domain: %w", err)
		}
		c.PrimaryDomain = d
		if c.Domains != nil && !containsString(c.Domains, d) {
			return fmt.Errorf("primary_domain must be one of domains")
		}
	}
	return nil
}

// RequireName refuses a company without a name, for a creation.
func (c *Company) RequireName() error {
	if strings.TrimSpace(c.Name) == "" {
		return ErrCompanyNameRequired
	}
	return nil
}

func checkLength(field, value string, max int) error {
	if utf8.RuneCountInString(value) > max {
		return fmt.Errorf("%s must be at most %d characters", field, max)
	}
	return nil
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// FinalPrimaryDomain is the company's primary domain after a request: the designated one,
// otherwise the current primary if it stays, otherwise the first domain of the resulting
// list. requested nil keeps the current domains.
func FinalPrimaryDomain(current []string, currentPrimary string, requested []string, designated string) string {
	final := requested
	if final == nil {
		final = current
	}
	if designated != "" && containsString(final, designated) {
		return designated
	}
	if currentPrimary != "" && containsString(final, currentPrimary) {
		return currentPrimary
	}
	if len(final) > 0 {
		return final[0]
	}
	return ""
}

// PlanCompanyDomains returns the domains to add and to remove, each in domain order (the order
// writers lock them in), to go from current to requested. requested nil changes nothing.
func PlanCompanyDomains(current, requested []string) (add, remove []string) {
	if requested == nil {
		return nil, nil
	}
	for _, d := range requested {
		if !containsString(current, d) {
			add = append(add, d)
		}
	}
	for _, d := range current {
		if !containsString(requested, d) {
			remove = append(remove, d)
		}
	}
	sort.Strings(add)
	sort.Strings(remove)
	return add, remove
}
