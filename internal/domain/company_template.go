package domain

import (
	"context"
	"encoding/json"
	"math"
	"time"
)

// Bounds of the companies a template sees for one recipient.
const (
	// MaxTemplateCompanies is the number of companies contact.companies holds: the effective
	// primary, then the next ones in link order.
	MaxTemplateCompanies = 10
	// MaxTemplateCompaniesBytes caps contact.company and contact.companies together, as JSON.
	MaxTemplateCompaniesBytes = 16384
)

// TemplateCompany is a company linked to a contact, as templates see it. The fields after
// Role are read for the contact's effective primary only.
type TemplateCompany struct {
	ID         string
	ExternalID *string
	Name       string
	// Domain is the company's primary domain.
	Domain *string
	// Role is the role of the contact's link to the company.
	Role *string

	Industry      *string
	EmployeeCount *float64
	AnnualRevenue *float64
	Phone         *string
	AddressLine1  *string
	AddressLine2  *string
	Postcode      *string
	City          *string
	State         *string
	Country       *string

	CustomString1 *string
	CustomString2 *string
	CustomString3 *string
	CustomString4 *string
	CustomString5 *string

	CustomNumber1 *float64
	CustomNumber2 *float64
	CustomNumber3 *float64
	CustomNumber4 *float64
	CustomNumber5 *float64

	CustomDatetime1 *time.Time
	CustomDatetime2 *time.Time
	CustomDatetime3 *time.Time
	CustomDatetime4 *time.Time
	CustomDatetime5 *time.Time
}

// TemplateCompanyReader reads the companies templates show for a set of contacts. It lives
// here, like the company repositories, so that the three packages that send share one mock.
//
//go:generate mockgen -destination mocks/mock_template_company_reader.go -package mocks github.com/Notifuse/notifuse/internal/domain TemplateCompanyReader
type TemplateCompanyReader interface {
	// GetTemplateCompanies returns, per contact id, its companies that are not being deleted,
	// the effective primary first, at most MaxTemplateCompanies. A contact without companies
	// has no entry.
	GetTemplateCompanies(ctx context.Context, workspaceID string, contactIDs []string) (map[string][]TemplateCompany, error)
}

// templateCompanyIdentity is what every company of contact.companies carries.
type templateCompanyIdentity struct {
	ID         string  `json:"id"`
	ExternalID *string `json:"external_id,omitempty"`
	Name       string  `json:"name"`
	Domain     *string `json:"domain,omitempty"`
	Role       *string `json:"role,omitempty"`
	IsPrimary  bool    `json:"is_primary"`
}

type templateCompanyFixed struct {
	Industry      *string  `json:"industry,omitempty"`
	EmployeeCount *float64 `json:"employee_count,omitempty"`
	AnnualRevenue *float64 `json:"annual_revenue,omitempty"`
	Phone         *string  `json:"phone,omitempty"`
	AddressLine1  *string  `json:"address_line_1,omitempty"`
	AddressLine2  *string  `json:"address_line_2,omitempty"`
	Postcode      *string  `json:"postcode,omitempty"`
	City          *string  `json:"city,omitempty"`
	State         *string  `json:"state,omitempty"`
	Country       *string  `json:"country,omitempty"`
}

// templateCompanyCustom holds the custom fields. Dates are NullableTime so that they are
// written to the second, like the API and the contact's own custom dates.
type templateCompanyCustom struct {
	CustomString1   *string       `json:"custom_string_1,omitempty"`
	CustomString2   *string       `json:"custom_string_2,omitempty"`
	CustomString3   *string       `json:"custom_string_3,omitempty"`
	CustomString4   *string       `json:"custom_string_4,omitempty"`
	CustomString5   *string       `json:"custom_string_5,omitempty"`
	CustomNumber1   *float64      `json:"custom_number_1,omitempty"`
	CustomNumber2   *float64      `json:"custom_number_2,omitempty"`
	CustomNumber3   *float64      `json:"custom_number_3,omitempty"`
	CustomNumber4   *float64      `json:"custom_number_4,omitempty"`
	CustomNumber5   *float64      `json:"custom_number_5,omitempty"`
	CustomDatetime1 *NullableTime `json:"custom_datetime_1,omitempty"`
	CustomDatetime2 *NullableTime `json:"custom_datetime_2,omitempty"`
	CustomDatetime3 *NullableTime `json:"custom_datetime_3,omitempty"`
	CustomDatetime4 *NullableTime `json:"custom_datetime_4,omitempty"`
	CustomDatetime5 *NullableTime `json:"custom_datetime_5,omitempty"`
}

type templatePrimaryCompany struct {
	templateCompanyIdentity
	*templateCompanyFixed
	*templateCompanyCustom
}

// templatePrimaryMinimal is the primary once nothing else fits.
type templatePrimaryMinimal struct {
	ID        string  `json:"id"`
	Name      string  `json:"name"`
	Domain    *string `json:"domain,omitempty"`
	IsPrimary bool    `json:"is_primary"`
}

func finite(v *float64) *float64 {
	if v == nil || math.IsNaN(*v) || math.IsInf(*v, 0) {
		return nil
	}
	return v
}

func templateTime(t *time.Time) *NullableTime {
	if t == nil {
		return nil
	}
	return &NullableTime{Time: *t}
}

func identityOf(c TemplateCompany, primary bool) templateCompanyIdentity {
	return templateCompanyIdentity{ID: c.ID, ExternalID: c.ExternalID, Name: c.Name, Domain: c.Domain, Role: c.Role, IsPrimary: primary}
}

// BuildCompanyTemplateData builds contact.company (the first company, the effective primary,
// with its fixed and custom fields) and contact.companies (the primary, then at most nine
// others with their identity fields). The values are those a JSON round trip gives (text,
// float64, bool, dates as RFC 3339 to the second), so every render path sees the same thing.
// Above MaxTemplateCompaniesBytes it drops the other companies from the end, then the
// primary's custom fields, then keeps only its id, name, domain and is_primary.
// It returns nil, nil without companies.
func BuildCompanyTemplateData(companies []TemplateCompany) (map[string]any, []any) {
	if len(companies) == 0 {
		return nil, nil
	}
	if len(companies) > MaxTemplateCompanies {
		companies = companies[:MaxTemplateCompanies]
	}
	first := companies[0]
	primary := templatePrimaryCompany{
		templateCompanyIdentity: identityOf(first, true),
		templateCompanyFixed: &templateCompanyFixed{
			Industry: first.Industry, EmployeeCount: finite(first.EmployeeCount), AnnualRevenue: finite(first.AnnualRevenue),
			Phone: first.Phone, AddressLine1: first.AddressLine1, AddressLine2: first.AddressLine2, Postcode: first.Postcode,
			City: first.City, State: first.State, Country: first.Country,
		},
		templateCompanyCustom: &templateCompanyCustom{
			CustomString1: first.CustomString1, CustomString2: first.CustomString2, CustomString3: first.CustomString3,
			CustomString4: first.CustomString4, CustomString5: first.CustomString5,
			CustomNumber1: finite(first.CustomNumber1), CustomNumber2: finite(first.CustomNumber2), CustomNumber3: finite(first.CustomNumber3),
			CustomNumber4: finite(first.CustomNumber4), CustomNumber5: finite(first.CustomNumber5),
			CustomDatetime1: templateTime(first.CustomDatetime1), CustomDatetime2: templateTime(first.CustomDatetime2),
			CustomDatetime3: templateTime(first.CustomDatetime3), CustomDatetime4: templateTime(first.CustomDatetime4),
			CustomDatetime5: templateTime(first.CustomDatetime5),
		},
	}
	others := make([]templateCompanyIdentity, 0, len(companies)-1)
	for _, c := range companies[1:] {
		others = append(others, identityOf(c, false))
	}

	encode := func(p any, others []templateCompanyIdentity) (map[string]any, []any, int, bool) {
		list := make([]any, 0, 1+len(others))
		list = append(list, p)
		for _, o := range others {
			list = append(list, o)
		}
		raw, err := json.Marshal(struct {
			Company   any   `json:"company"`
			Companies []any `json:"companies"`
		}{p, list})
		if err != nil {
			return nil, nil, 0, false
		}
		var out struct {
			Company   map[string]any `json:"company"`
			Companies []any          `json:"companies"`
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			return nil, nil, 0, false
		}
		return out.Company, out.Companies, len(raw), true
	}

	for {
		company, list, size, ok := encode(primary, others)
		if ok && size <= MaxTemplateCompaniesBytes {
			return company, list
		}
		if len(others) == 0 {
			break
		}
		others = others[:len(others)-1]
	}
	primary.templateCompanyCustom = nil
	if company, list, size, ok := encode(primary, nil); ok && size <= MaxTemplateCompaniesBytes {
		return company, list
	}
	minimal := templatePrimaryMinimal{ID: first.ID, Name: first.Name, Domain: first.Domain, IsPrimary: true}
	company, list, _, ok := encode(minimal, nil)
	if !ok {
		return nil, nil
	}
	return company, list
}

// AddCompaniesToTemplateData sets contact.company and contact.companies in template data
// already built. Without a contact map or without companies it leaves the data as it is.
func AddCompaniesToTemplateData(data MapOfAny, companies []TemplateCompany) {
	if data == nil || len(companies) == 0 {
		return
	}
	var contact map[string]any
	switch c := data["contact"].(type) {
	case MapOfAny:
		contact = c
	case map[string]any:
		contact = c
	default:
		return
	}
	company, list := BuildCompanyTemplateData(companies)
	if company == nil {
		return
	}
	contact["company"] = company
	contact["companies"] = list
}
