package service

import (
	"context"
	"fmt"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
)

// Account tiers of the demo's companies, by headcount.
const (
	demoTierSmallBusiness = "Small business"
	demoTierBusiness      = "Business"
	demoTierEnterprise    = "Enterprise"

	demoEnterpriseEmployees = 500
	demoBusinessEmployees   = 50
)

// demoCompanyFieldLabels names the custom fields the demo's companies fill.
var demoCompanyFieldLabels = map[string]string{
	"custom_string_1":   "Account tier",
	"custom_number_1":   "Devices in service",
	"custom_datetime_1": "Contract renewal",
}

// demoCompany is a business customer of the demo's store.
type demoCompany struct {
	name, slug, industry string
	employees            int
	// revenue is in millions.
	revenue              float64
	city, state, country string
}

// domain is under .example, a top-level domain RFC 2606 reserves, for the reason emailDomains
// only holds reserved ones.
func (c demoCompany) domain() string { return c.slug + ".example" }

func (c demoCompany) tier() string {
	switch {
	case c.employees >= demoEnterpriseEmployees:
		return demoTierEnterprise
	case c.employees >= demoBusinessEmployees:
		return demoTierBusiness
	}
	return demoTierSmallBusiness
}

// seats weighs how many of the demo's contacts work there.
func (c demoCompany) seats() int {
	switch c.tier() {
	case demoTierEnterprise:
		return 4
	case demoTierBusiness:
		return 2
	}
	return 1
}

var demoCompanies = []demoCompany{
	{"Alderfinch Architects", "alderfinch", "Architecture", 85, 14, "Boston", "MA", "US"},
	{"Bluequay Logistics", "bluequay", "Logistics", 2400, 610, "Hamburg", "", "DE"},
	{"Brightmoss Schools", "brightmoss", "Education", 1300, 95, "Manchester", "", "GB"},
	{"Calderwick & Rowe", "calderwick-rowe", "Legal services", 210, 48, "London", "", "GB"},
	{"Canopée Studio", "canopee-studio", "Design", 18, 2.1, "Lyon", "", "FR"},
	{"Cedarline Health", "cedarline", "Healthcare", 5200, 1400, "Chicago", "IL", "US"},
	{"Clearbrook Dental", "clearbrook", "Healthcare", 34, 5.2, "Toronto", "ON", "CA"},
	{"Coralbank Resorts", "coralbank", "Hospitality", 900, 130, "Cairns", "QLD", "AU"},
	{"Duskfield Games", "duskfield", "Software", 120, 31, "Montréal", "QC", "CA"},
	{"Elmstead Accounting", "elmstead", "Accounting", 42, 6.8, "Leeds", "", "GB"},
	{"Fernhollow Press", "fernhollow", "Publishing", 27, 3.4, "Portland", "OR", "US"},
	{"Fjellhaus Möbel", "fjellhaus", "Retail", 640, 155, "Munich", "", "DE"},
	{"Granitepoint Insurance", "granitepoint", "Insurance", 3100, 2200, "Hartford", "CT", "US"},
	{"Harrowgate Films", "harrowgate", "Media", 65, 12, "Bristol", "", "GB"},
	{"Hinode Robotics", "hinode-robotics", "Manufacturing", 780, 240, "Osaka", "", "JP"},
	{"Isolabella Viaggi", "isolabella", "Travel", 22, 4.6, "Milan", "", "IT"},
	{"Juniper Row Coffee", "juniperrow", "Food and beverage", 160, 19, "Seattle", "WA", "US"},
	{"Kestrel Aerial", "kestrel-aerial", "Media", 12, 1.3, "Denver", "CO", "US"},
	{"Larkmoor Farms", "larkmoor", "Agriculture", 75, 16, "Winnipeg", "MB", "CA"},
	{"Lumenfold", "lumenfold", "Software", 310, 72, "Berlin", "", "DE"},
	{"Maison Verdelet", "maison-verdelet", "Retail", 95, 21, "Paris", "", "FR"},
	{"Marisma Arquitectura", "marisma", "Architecture", 31, 3.9, "Seville", "", "ES"},
	{"Mosswood Veterinary", "mosswood", "Healthcare", 16, 1.8, "Austin", "TX", "US"},
	{"Nettlecombe College", "nettlecombe", "Education", 560, 58, "Oxford", "", "GB"},
	{"Northpass Outfitters", "northpass", "Retail", 230, 44, "Vancouver", "BC", "CA"},
	{"Oakhurst Realty", "oakhurst", "Real estate", 48, 9.5, "Atlanta", "GA", "US"},
	{"Orbiter Analytics", "orbiter", "Software", 57, 11, "Madrid", "", "ES"},
	{"Palmar Energia", "palmar-energia", "Energy", 1900, 870, "Recife", "PE", "BR"},
	{"Pinecrest Builders", "pinecrest", "Construction", 145, 38, "Phoenix", "AZ", "US"},
	{"Quillmark Consulting", "quillmark", "Consulting", 68, 13, "New York", "NY", "US"},
	{"Ravenscar Museum", "ravenscar", "Arts and culture", 110, 8.7, "Edinburgh", "", "GB"},
	{"Rivelto Bikes", "rivelto", "Manufacturing", 88, 17, "Turin", "", "IT"},
	{"Saltmarsh Brewing", "saltmarsh", "Food and beverage", 39, 5.9, "Melbourne", "VIC", "AU"},
	{"Silverfen Bank", "silverfen", "Financial services", 4300, 3100, "Frankfurt", "", "DE"},
	{"Stonewharf Hotels", "stonewharf", "Hospitality", 1150, 205, "Sydney", "NSW", "AU"},
	{"Tallgrass Nonprofit Fund", "tallgrass", "Nonprofit", 24, 2.7, "Omaha", "NE", "US"},
	{"Thistledown Yoga", "thistledown", "Wellness", 9, 0.6, "Boulder", "CO", "US"},
	{"Umbra Lichtdesign", "umbra-licht", "Design", 14, 1.6, "Cologne", "", "DE"},
	{"Valbruna Tessuti", "valbruna", "Manufacturing", 175, 29, "Florence", "", "IT"},
	{"Willowgate Dance", "willowgate", "Arts and culture", 11, 0.8, "Savannah", "GA", "US"},
}

// demoCompanyRoles are given in turn to a company's contacts; the empty one is a link without
// a role.
var demoCompanyRoles = []string{
	"Head of IT", "Office Manager", "Procurement Manager", "Finance Director", "Operations Lead",
	"", "Team Lead", "Designer", "Developer", "HR Manager",
}

// demoAdvisorRole is the role of the contacts who also work with a second company.
const demoAdvisorRole = "Consultant"

const (
	// One contact in demoCompanyContactEvery works at a company.
	demoCompanyContactEvery = 3
	// One of those in demoAdvisorEvery is also linked to a second company.
	demoAdvisorEvery = 10
)

// demoCompanyOfContact is the company the index-th generated contact works at, nil for one who
// buys for themselves.
func demoCompanyOfContact(index int) *demoCompany {
	if index%demoCompanyContactEvery != 0 {
		return nil
	}
	total := 0
	for _, c := range demoCompanies {
		total += c.seats()
	}
	seat := index / demoCompanyContactEvery % total
	for i := range demoCompanies {
		if seat -= demoCompanies[i].seats(); seat < 0 {
			return &demoCompanies[i]
		}
	}
	return nil
}

// seedCompanies creates the demo's companies and links to each the contacts whose address is
// at its domain (see generateSampleContactsBatch), a few of them to a second company too. Then
// it dates the companies and the links from the contacts.
func (s *DemoService) seedCompanies(ctx context.Context, workspaceID string, now time.Time) error {
	if err := s.workspaceService.SetCompanyCustomFieldLabels(ctx, workspaceID, demoCompanyFieldLabels); err != nil {
		return fmt.Errorf("failed to name the companies' custom fields: %w", err)
	}

	ids := make([]string, len(demoCompanies))
	byDomain := map[string]int{}
	for i, c := range demoCompanies {
		company, _, err := s.companyService.UpsertCompany(ctx, workspaceID, demoCompanyRecord(i, c, now), domain.UpsertCompanyOptions{})
		if err != nil {
			return fmt.Errorf("failed to create the demo company %s: %w", c.name, err)
		}
		ids[i], byDomain[c.domain()] = company.ID, i
	}

	// Every page: with the workspace's owner, the contacts are one more than a page holds.
	var contacts []*domain.Contact
	for page := (&domain.GetContactsRequest{WorkspaceID: workspaceID, Limit: 1000}); ; {
		response, err := s.contactService.GetContacts(ctx, page)
		if err != nil {
			return fmt.Errorf("failed to get contacts: %w", err)
		}
		contacts = append(contacts, response.Contacts...)
		if page.Cursor = response.NextCursor; page.Cursor == "" {
			break
		}
	}
	requests := demoCompanyLinks(workspaceID, contacts, ids, byDomain)
	if len(requests) == 0 {
		return nil
	}
	for _, request := range requests {
		results, err := s.companyService.LinkContacts(ctx, request)
		if err != nil {
			return fmt.Errorf("failed to link contacts to a demo company: %w", err)
		}
		for _, result := range results {
			if result.Status != domain.CompanyLinkResultLinked {
				return fmt.Errorf("failed to link %s to a demo company: %s %s", result.Email, result.Status, result.Error)
			}
		}
	}

	db, err := s.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to get workspace connection: %w", err)
	}
	for _, query := range demoBackdateCompaniesQueries {
		if _, err := db.ExecContext(ctx, query); err != nil {
			return fmt.Errorf("failed to date the demo companies: %w", err)
		}
	}
	return nil
}

func demoCompanyRecord(i int, c demoCompany, now time.Time) *domain.Company {
	str := func(v string) *domain.NullableString {
		if v == "" {
			return nil
		}
		return &domain.NullableString{String: v}
	}
	// Renewals spread over the year ahead, on a day of their own.
	renewal := now.Truncate(24*time.Hour).AddDate(0, 0, 10+i*9)
	return &domain.Company{
		Name:            c.name,
		ExternalID:      str(fmt.Sprintf("ACC-%d", 1001+i)),
		Industry:        str(c.industry),
		EmployeeCount:   &domain.NullableFloat64{Float64: float64(c.employees)},
		AnnualRevenue:   &domain.NullableFloat64{Float64: c.revenue * 1_000_000},
		City:            str(c.city),
		State:           str(c.state),
		Country:         str(c.country),
		CustomString1:   str(c.tier()),
		CustomNumber1:   &domain.NullableFloat64{Float64: float64(c.employees + c.employees/4)},
		CustomDatetime1: &domain.NullableTime{Time: renewal},
		Domains:         []string{c.domain()},
	}
}

// demoCompanyLinks are the link requests of the contacts, the main companies first: a contact
// linked twice was at its main company before advising the other.
func demoCompanyLinks(workspaceID string, contacts []*domain.Contact, ids []string, byDomain map[string]int) []domain.CompanyLinkRequest {
	type link struct {
		company int
		role    string
	}
	var order, advised []link
	grouped := map[link][]domain.CompanyLinkContact{}
	add := func(list *[]link, l link, email string) {
		if grouped[l] == nil {
			*list = append(*list, l)
		}
		grouped[l] = append(grouped[l], domain.CompanyLinkContact{Email: email})
	}
	staff, linked := map[int]int{}, 0
	for _, contact := range contacts {
		company, ok := byDomain[domain.EmailDomain(contact.Email)]
		if !ok {
			continue
		}
		add(&order, link{company, demoCompanyRoles[staff[company]%len(demoCompanyRoles)]}, contact.Email)
		staff[company]++
		if linked++; linked%demoAdvisorEvery == 0 {
			add(&advised, link{(company + 1) % len(ids), demoAdvisorRole}, contact.Email)
		}
	}

	requests := make([]domain.CompanyLinkRequest, 0, len(order)+len(advised))
	for i, l := range append(order, advised...) {
		primary := i < len(order)
		request := domain.CompanyLinkRequest{
			WorkspaceID: workspaceID,
			Company:     domain.CompanyRef{ID: ids[l.company]},
			Contacts:    grouped[l],
			SetPrimary:  &primary,
		}
		if l.role != "" {
			request.Role = &domain.NullableString{String: l.role}
		}
		requests = append(requests, request)
	}
	return requests
}

// demoBackdateCompaniesQueries date what seedCompanies wrote as if it had happened over the
// demo's history: a contact joined their main company as they signed up, and the second one a
// month later; the timeline entry is dated at its link, and the company at its first link.
var demoBackdateCompaniesQueries = []string{
	`UPDATE contact_companies l
	SET created_at = d.at, updated_at = d.at
	FROM (
		SELECT k.contact_id, k.company_id,
			LEAST(c.created_at + CASE WHEN k.is_primary THEN INTERVAL '1 minute' ELSE INTERVAL '30 days' END, NOW()) AS at
		FROM contact_companies k JOIN contacts c ON c.id = k.contact_id
	) d
	WHERE d.contact_id = l.contact_id AND d.company_id = l.company_id`,
	`UPDATE contact_timeline t
	SET created_at = l.created_at
	FROM contact_companies l
	WHERE t.entity_type = 'contact_company' AND t.kind = 'company.linked'
		AND t.contact_id = l.contact_id AND t.entity_id = l.company_id`,
	`UPDATE companies co
	SET created_at = f.at, updated_at = f.at
	FROM (SELECT company_id, MIN(created_at) AS at FROM contact_companies GROUP BY company_id) f
	WHERE f.company_id = co.id`,
}
