package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
)

const (
	listCompaniesName = "list_companies"
	getCompanyName    = "get_company"
)

// companyFieldDescriptions are the fields of a company an upsert can write, with their
// argument description. The custom fields are added by companyFieldSchema.
var companyFieldDescriptions = map[string]string{
	"industry":       "The company's industry.",
	"phone":          "The company's phone number.",
	"address_line_1": "First line of the address.",
	"address_line_2": "Second line of the address.",
	"postcode":       "Postcode.",
	"city":           "City.",
	"state":          "State or region.",
	"country":        "Country.",
}

// companyClearableFields are the fields clear_fields can empty. The name cannot be emptied.
func companyClearableFields() []string {
	fields := []string{"external_id", "industry", "employee_count", "annual_revenue", "phone", "address_line_1", "address_line_2", "postcode", "city", "state", "country"}
	for _, kind := range []string{"string", "number", "datetime", "json"} {
		for i := 1; i <= 5; i++ {
			fields = append(fields, fmt.Sprintf("custom_%s_%d", kind, i))
		}
	}
	return fields
}

// companyFieldSchema is the schema of the company fields of upsert_company.
func companyFieldSchema() map[string]any {
	properties := map[string]any{
		"workspace_id":   map[string]any{"type": "string", "description": "Workspace ID from list_workspaces."},
		"id":             map[string]any{"type": "string", "description": "The ID of the company to update, as list_companies and get_company return it."},
		"external_id":    map[string]any{"type": "string", "description": "The company's ID in your own system, at most 255 characters. Designates the company to update, or is set on a new one."},
		"name":           map[string]any{"type": "string", "description": "The company's name, required to create one."},
		"domains":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "The company's email domains, such as acme.com. Replaces the stored list; an empty list removes every domain. Free email domains such as gmail.com are refused. Without id or external_id, the first domain designates the company to update."},
		"primary_domain": map[string]any{"type": "string", "description": "The domain to show first, one of the company's domains."},
		"employee_count": map[string]any{"type": "integer", "minimum": 0, "description": "Number of employees, a whole number."},
		"annual_revenue": map[string]any{"type": "number", "description": "Annual revenue, a plain number with no currency."},
		"clear_fields": map[string]any{
			"type":        "array",
			"items":       map[string]any{"type": "string", "enum": companyClearableFields()},
			"description": "Fields to empty.",
		},
	}
	for field, description := range companyFieldDescriptions {
		properties[field] = map[string]any{"type": "string", "description": description}
	}
	for i := 1; i <= 5; i++ {
		properties[fmt.Sprintf("custom_string_%d", i)] = map[string]any{"type": "string", "description": "A custom text field."}
		properties[fmt.Sprintf("custom_number_%d", i)] = map[string]any{"type": "number", "description": "A custom number field."}
		properties[fmt.Sprintf("custom_datetime_%d", i)] = map[string]any{"type": "string", "description": "A custom date field, as an RFC 3339 date and time."}
		properties[fmt.Sprintf("custom_json_%d", i)] = map[string]any{"description": "A custom JSON field: any JSON value."}
	}
	return properties
}

// companyRecord is a company as the company tools return it.
type companyRecord struct {
	ID            string   `json:"id"`
	ExternalID    string   `json:"external_id,omitempty"`
	Name          string   `json:"name"`
	Domains       []string `json:"domains"`
	PrimaryDomain string   `json:"primary_domain,omitempty"`

	Industry      string   `json:"industry,omitempty"`
	EmployeeCount *float64 `json:"employee_count,omitempty"`
	AnnualRevenue *float64 `json:"annual_revenue,omitempty"`
	Phone         string   `json:"phone,omitempty"`
	AddressLine1  string   `json:"address_line_1,omitempty"`
	AddressLine2  string   `json:"address_line_2,omitempty"`
	Postcode      string   `json:"postcode,omitempty"`
	City          string   `json:"city,omitempty"`
	State         string   `json:"state,omitempty"`
	Country       string   `json:"country,omitempty"`

	// CustomFields holds the custom fields that have a value, by name.
	CustomFields map[string]any `json:"custom_fields,omitempty"`

	Stats     *domain.CompanyStats `json:"stats,omitempty"`
	CreatedAt time.Time            `json:"created_at"`
	UpdatedAt time.Time            `json:"updated_at"`
	Truncation
}

func projectCompany(company *domain.Company) companyRecord {
	out := companyRecord{
		ID:        company.ID,
		Domains:   []string{},
		Stats:     company.Stats,
		CreatedAt: company.CreatedAt,
		UpdatedAt: company.UpdatedAt,
	}
	text := func(path string, value *domain.NullableString) string {
		if value == nil || value.IsNull {
			return ""
		}
		return out.Text(path, value.String)
	}
	number := func(value *domain.NullableFloat64) *float64 {
		if value == nil || value.IsNull {
			return nil
		}
		n := value.Float64
		return &n
	}
	out.Name = out.Text("name", company.Name)
	out.ExternalID = text("external_id", company.ExternalID)
	out.Domains = append(out.Domains, company.Domains...)
	out.PrimaryDomain = company.PrimaryDomain
	out.Industry = text("industry", company.Industry)
	out.EmployeeCount = number(company.EmployeeCount)
	out.AnnualRevenue = number(company.AnnualRevenue)
	out.Phone = text("phone", company.Phone)
	out.AddressLine1 = text("address_line_1", company.AddressLine1)
	out.AddressLine2 = text("address_line_2", company.AddressLine2)
	out.Postcode = text("postcode", company.Postcode)
	out.City = text("city", company.City)
	out.State = text("state", company.State)
	out.Country = text("country", company.Country)

	custom := map[string]any{}
	strings5 := []*domain.NullableString{company.CustomString1, company.CustomString2, company.CustomString3, company.CustomString4, company.CustomString5}
	numbers5 := []*domain.NullableFloat64{company.CustomNumber1, company.CustomNumber2, company.CustomNumber3, company.CustomNumber4, company.CustomNumber5}
	dates5 := []*domain.NullableTime{company.CustomDatetime1, company.CustomDatetime2, company.CustomDatetime3, company.CustomDatetime4, company.CustomDatetime5}
	json5 := []*domain.NullableJSON{company.CustomJSON1, company.CustomJSON2, company.CustomJSON3, company.CustomJSON4, company.CustomJSON5}
	for i := 0; i < 5; i++ {
		if name := fmt.Sprintf("custom_string_%d", i+1); strings5[i] != nil && !strings5[i].IsNull {
			custom[name] = out.Text("custom_fields."+name, strings5[i].String)
		}
		if n := number(numbers5[i]); n != nil {
			custom[fmt.Sprintf("custom_number_%d", i+1)] = *n
		}
		if dates5[i] != nil && !dates5[i].IsNull {
			custom[fmt.Sprintf("custom_datetime_%d", i+1)] = dates5[i].Time
		}
		if name := fmt.Sprintf("custom_json_%d", i+1); json5[i] != nil && !json5[i].IsNull && json5[i].Data != nil {
			custom[name] = out.JSON("custom_fields."+name, json5[i].Data)
		}
	}
	if len(custom) > 0 {
		out.CustomFields = custom
	}
	return out
}

// companyRefArgs are the arguments that designate one company.
type companyRefArgs struct {
	CompanyID  string `json:"company_id"`
	ExternalID string `json:"external_id"`
	Domain     string `json:"domain"`
}

func (a companyRefArgs) ref() (domain.CompanyRef, *ToolError) {
	ref := domain.CompanyRef{ID: strings.TrimSpace(a.CompanyID), ExternalID: strings.TrimSpace(a.ExternalID), Domain: strings.TrimSpace(a.Domain)}
	given := 0
	for _, v := range []string{ref.ID, ref.ExternalID, ref.Domain} {
		if v != "" {
			given++
		}
	}
	if given != 1 {
		return ref, validationError("give exactly one of company_id, external_id or domain")
	}
	if err := ref.Validate(); err != nil {
		// The one identifier given is refused: a malformed or webmail domain.
		return ref, validationError("%v", err)
	}
	return ref, nil
}

func companyRefProperties(action string) map[string]any {
	return map[string]any{
		"company_id":  map[string]any{"type": "string", "description": "The ID of the company " + action + ", as list_companies returns it."},
		"external_id": map[string]any{"type": "string", "description": "The company's ID in your own system."},
		"domain":      map[string]any{"type": "string", "description": "One of the company's domains, such as acme.com."},
	}
}

func (s *Server) listCompaniesTool() *Tool {
	return &Tool{
		Name:  listCompaniesName,
		Title: "List companies",
		Description: "Lists the companies of a workspace, most recently created first, with how many contacts each has. " +
			"search matches part of the name, of the external_id or of a domain; domain and external_id find one company. " +
			"get_workspace_overview gives the labels of the custom fields in company_custom_field_labels. " +
			"To get the next page, pass next_cursor back as cursor, with the same filters.",
		Class: ClassRead,
		Pairs: []Pair{{Resource: domain.PermissionResourceContacts, Verb: domain.PermissionTypeRead}},
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"workspace_id": map[string]any{"type": "string", "description": "Workspace ID from list_workspaces."},
				"search":       map[string]any{"type": "string", "description": "Part of the company's name, external_id or one of its domains."},
				"domain":       map[string]any{"type": "string", "description": "One of the company's domains, such as acme.com."},
				"external_id":  map[string]any{"type": "string", "description": "The company's ID in your own system."},
				"limit":        map[string]any{"type": "integer", "description": "1 to 50, default 20."},
				"cursor":       map[string]any{"type": "string", "description": "next_cursor of the previous page."},
			},
			"required":             []string{"workspace_id"},
			"additionalProperties": false,
		},
		Handler: s.listCompanies,
	}
}

type listCompaniesArgs struct {
	Search     string `json:"search"`
	Domain     string `json:"domain"`
	ExternalID string `json:"external_id"`
	Limit      *int   `json:"limit"`
	Cursor     string `json:"cursor"`
}

type listCompaniesOutput struct {
	Workspace  WorkspaceRef    `json:"workspace"`
	Companies  []companyRecord `json:"companies"`
	NextCursor string          `json:"next_cursor,omitempty"`
}

func (s *Server) listCompanies(ctx context.Context, call *Call) (any, error) {
	var args listCompaniesArgs
	if err := call.DecodeArgs(&args); err != nil {
		return nil, validationError("invalid arguments: %v", err)
	}
	limit, toolErr := PageLimit(args.Limit)
	if toolErr != nil {
		return nil, toolErr
	}
	filters := map[string]any{"search": args.Search, "domain": args.Domain, "external_id": args.ExternalID}
	query := domain.CompanyListQuery{Search: args.Search, Domain: args.Domain, ExternalID: args.ExternalID, Limit: limit, WithStats: true}
	if args.Cursor != "" {
		if toolErr := DecodeCursor(args.Cursor, listCompaniesName, call.WorkspaceID, filters, &query.Cursor); toolErr != nil {
			return nil, toolErr
		}
	}
	if err := query.Validate(); err != nil {
		return nil, validationError("%v", err)
	}
	page, err := s.deps.Companies.ListCompanies(ctx, call.WorkspaceID, query)
	if err != nil {
		return nil, err
	}
	out := listCompaniesOutput{Workspace: call.WorkspaceRef(), Companies: []companyRecord{}}
	for _, company := range page.Companies {
		if company != nil {
			out.Companies = append(out.Companies, projectCompany(company))
		}
	}
	if page.NextCursor != "" {
		next, err := EncodeCursor(listCompaniesName, call.WorkspaceID, filters, page.NextCursor)
		if err != nil {
			return nil, err
		}
		out.NextCursor = next
	}
	return out, nil
}

func (s *Server) getCompanyTool() *Tool {
	properties := companyRefProperties("to read")
	properties["workspace_id"] = map[string]any{"type": "string", "description": "Workspace ID from list_workspaces."}
	properties["contacts_limit"] = map[string]any{"type": "integer", "description": "How many of its contacts to return, 1 to 50, default 20."}
	properties["contacts_cursor"] = map[string]any{"type": "string", "description": "contacts_next_cursor of the previous call, for the next contacts."}
	return &Tool{
		Name:  getCompanyName,
		Title: "Get company",
		Description: "Reads one company, designated by exactly one of company_id, external_id or domain, with its figures and its contacts. " +
			"Each contact has its role at the company, and is_primary when the company is its main one. " +
			"To get more contacts, call again with contacts_next_cursor as contacts_cursor.",
		Class: ClassRead,
		Pairs: []Pair{{Resource: domain.PermissionResourceContacts, Verb: domain.PermissionTypeRead}},
		InputSchema: map[string]any{
			"type":                 "object",
			"properties":           properties,
			"required":             []string{"workspace_id"},
			"additionalProperties": false,
		},
		Handler: s.getCompany,
	}
}

type getCompanyArgs struct {
	companyRefArgs
	ContactsLimit  *int   `json:"contacts_limit"`
	ContactsCursor string `json:"contacts_cursor"`
}

type companyContactRecord struct {
	ContactID string    `json:"contact_id"`
	Email     string    `json:"email"`
	FirstName string    `json:"first_name,omitempty"`
	LastName  string    `json:"last_name,omitempty"`
	Role      string    `json:"role,omitempty"`
	IsPrimary bool      `json:"is_primary"`
	LinkedAt  time.Time `json:"linked_at"`
}

type getCompanyOutput struct {
	Workspace          WorkspaceRef           `json:"workspace"`
	Company            companyRecord          `json:"company"`
	Contacts           []companyContactRecord `json:"contacts"`
	ContactsNextCursor string                 `json:"contacts_next_cursor,omitempty"`
}

func (s *Server) getCompany(ctx context.Context, call *Call) (any, error) {
	var args getCompanyArgs
	if err := call.DecodeArgs(&args); err != nil {
		return nil, validationError("invalid arguments: %v", err)
	}
	ref, toolErr := args.ref()
	if toolErr != nil {
		return nil, toolErr
	}
	limit, toolErr := PageLimit(args.ContactsLimit)
	if toolErr != nil {
		return nil, toolErr
	}
	company, err := s.deps.Companies.GetCompany(ctx, call.WorkspaceID, domain.CompanyLookup{ID: ref.ID, ExternalID: ref.ExternalID, Domain: ref.Domain})
	if err != nil {
		return nil, err
	}
	query := domain.CompanyContactsQuery{CompanyID: company.ID, Limit: limit}
	// The cursor is bound to the company, so that it cannot page another one.
	filters := map[string]any{"company_id": company.ID}
	if args.ContactsCursor != "" {
		if toolErr := DecodeCursor(args.ContactsCursor, getCompanyName, call.WorkspaceID, filters, &query.Cursor); toolErr != nil {
			return nil, toolErr
		}
	}
	page, err := s.deps.Companies.ListCompanyContacts(ctx, call.WorkspaceID, query)
	if err != nil {
		return nil, err
	}
	out := getCompanyOutput{Workspace: call.WorkspaceRef(), Company: projectCompany(company), Contacts: []companyContactRecord{}}
	for i, contact := range page.Contacts {
		record := companyContactRecord{ContactID: contact.ContactID, IsPrimary: contact.IsPrimary, LinkedAt: contact.CreatedAt}
		path := fmt.Sprintf("contacts[%d].", i)
		record.Email = out.Company.Text(path+"email", contact.Email)
		record.FirstName = optionalText(&out.Company.Truncation, path+"first_name", contact.FirstName)
		record.LastName = optionalText(&out.Company.Truncation, path+"last_name", contact.LastName)
		record.Role = optionalText(&out.Company.Truncation, path+"role", contact.Role)
		out.Contacts = append(out.Contacts, record)
	}
	if page.NextCursor != "" {
		next, err := EncodeCursor(getCompanyName, call.WorkspaceID, filters, page.NextCursor)
		if err != nil {
			return nil, err
		}
		out.ContactsNextCursor = next
	}
	return out, nil
}

func optionalText(t *Truncation, path string, value *string) string {
	if value == nil {
		return ""
	}
	return t.Text(path, *value)
}

func (s *Server) upsertCompanyTool() *Tool {
	return &Tool{
		Name:  "upsert_company",
		Title: "Create or update company",
		Description: "Creates a company, or updates the one its id, else its external_id, else the first of its domains designates. " +
			"Only the fields you give change; the others keep their stored value. Use clear_fields to empty a field. " +
			"domains replaces the company's whole list of domains. A domain that belongs to another company answers a conflict. " +
			"get_workspace_overview gives the labels of the custom fields in company_custom_field_labels. " +
			"Calling it again with the same id, external_id or domains changes nothing more; a call that gives only a name creates a new company each time, so give an identifier to update one. " +
			"Returns create or update, and the company as stored.",
		Class:       ClassWrite,
		Idempotent:  boolPtr(false),
		Pairs:       []Pair{{Resource: domain.PermissionResourceContacts, Verb: domain.PermissionTypeWrite}},
		AuditAction: "companies.upsert",
		InputSchema: map[string]any{
			"type":                 "object",
			"properties":           companyFieldSchema(),
			"required":             []string{"workspace_id"},
			"additionalProperties": false,
		},
		Handler: s.upsertCompany,
	}
}

type upsertCompanyOutput struct {
	Workspace WorkspaceRef  `json:"workspace"`
	Action    string        `json:"action"`
	Company   companyRecord `json:"company"`
}

func (s *Server) upsertCompany(ctx context.Context, call *Call) (any, error) {
	// The company is decoded from a JSON object, as companies.upsert decodes its body: a
	// given field is written, a null one emptied, an absent one kept.
	fields := make(map[string]any, len(call.Args))
	for key, value := range call.Args {
		if key != "workspace_id" && key != "clear_fields" {
			fields[key] = value
		}
	}
	cleared, _ := call.Args["clear_fields"].([]any)
	for _, item := range cleared {
		field, _ := item.(string)
		if _, given := fields[field]; given {
			return nil, validationError("%s is both given and in clear_fields", field)
		}
		fields[field] = nil
	}
	if id, ok := fields["id"].(string); ok {
		call.Audit.SetTarget(domain.AuditTargetCompany, strings.TrimSpace(id), "")
	}
	data, err := json.Marshal(fields)
	if err != nil {
		return nil, err
	}
	request := domain.UpsertCompanyRequest{WorkspaceID: call.WorkspaceID, Company: data}
	company, err := request.Validate()
	if err != nil {
		return nil, validationError("%v", err)
	}
	result, created, err := s.deps.Companies.UpsertCompany(ctx, call.WorkspaceID, company, domain.UpsertCompanyOptions{})
	if err != nil {
		return nil, err
	}
	action := "update"
	if created {
		action = "create"
	}
	call.Audit.SetTarget(domain.AuditTargetCompany, result.ID, result.Name)
	call.Audit.AddMetadata("action", action)
	return upsertCompanyOutput{Workspace: call.WorkspaceRef(), Action: action, Company: projectCompany(result)}, nil
}

// companyLinkSchema is the schema of link_contact_to_company and unlink_contact_from_company.
func companyLinkSchema(action string, extra map[string]any) map[string]any {
	properties := companyRefProperties(action)
	properties["workspace_id"] = map[string]any{"type": "string", "description": "Workspace ID from list_workspaces."}
	properties["contact_id"] = map[string]any{"type": "string", "description": "The contact's ID, as get_contact and search_contacts return it."}
	properties["email"] = map[string]any{"type": "string", "description": "The contact's email address."}
	for key, value := range extra {
		properties[key] = value
	}
	return map[string]any{
		"type":                 "object",
		"properties":           properties,
		"required":             []string{"workspace_id"},
		"additionalProperties": false,
	}
}

func (s *Server) linkContactToCompanyTool() *Tool {
	return &Tool{
		Name:  "link_contact_to_company",
		Title: "Link contact to company",
		Description: "Links a contact to a company, or updates the link's role. " +
			"Give the company by exactly one of company_id, external_id or domain, and the contact by contact_id or email; with both, the contact must hold this address. " +
			"A contact's first company becomes its main one; set_primary makes this one its main company. " +
			"Leave role out to keep the stored role. " +
			"Returns linked, updated or unchanged, so calling it again changes nothing more.",
		Class:       ClassWrite,
		Idempotent:  boolPtr(true),
		Pairs:       []Pair{{Resource: domain.PermissionResourceContacts, Verb: domain.PermissionTypeWrite}},
		AuditAction: "companies.link",
		InputSchema: companyLinkSchema("to link the contact to", map[string]any{
			"role":        map[string]any{"type": "string", "description": "The contact's role at the company, such as CTO, at most 100 characters. An empty text removes it."},
			"set_primary": map[string]any{"type": "boolean", "description": "Makes this company the contact's main one."},
		}),
		Handler: s.linkContactToCompany,
	}
}

func (s *Server) unlinkContactFromCompanyTool() *Tool {
	return &Tool{
		Name:  "unlink_contact_from_company",
		Title: "Unlink contact from company",
		Description: "Removes the link between a contact and a company; the contact and the company stay. " +
			"Give the company by exactly one of company_id, external_id or domain, and the contact by contact_id or email. " +
			"When it was the contact's main company, its oldest remaining company becomes the main one. " +
			"Returns unlinked, or not_linked when there was no link, which is also what a repeated call answers.",
		Class:       ClassWrite,
		Idempotent:  boolPtr(true),
		Pairs:       []Pair{{Resource: domain.PermissionResourceContacts, Verb: domain.PermissionTypeWrite}},
		AuditAction: "companies.unlink",
		InputSchema: companyLinkSchema("to unlink the contact from", nil),
		Handler:     s.unlinkContactFromCompany,
	}
}

type companyLinkArgs struct {
	companyRefArgs
	ContactID  string  `json:"contact_id"`
	Email      string  `json:"email"`
	Role       *string `json:"role"`
	SetPrimary *bool   `json:"set_primary"`
}

type companyLinkOutput struct {
	Workspace WorkspaceRef `json:"workspace"`
	// Company is the company as the call designated it.
	Company   map[string]string `json:"company"`
	ContactID string            `json:"contact_id,omitempty"`
	Email     string            `json:"email,omitempty"`
	Status    string            `json:"status"`
}

func (s *Server) linkContactToCompany(ctx context.Context, call *Call) (any, error) {
	return s.writeCompanyLink(ctx, call, true)
}

func (s *Server) unlinkContactFromCompany(ctx context.Context, call *Call) (any, error) {
	return s.writeCompanyLink(ctx, call, false)
}

// writeCompanyLink links or unlinks one contact. Its audit row names the contact: the
// address as a snapshot, and its id in the metadata.
func (s *Server) writeCompanyLink(ctx context.Context, call *Call, link bool) (any, error) {
	var args companyLinkArgs
	if err := call.DecodeArgs(&args); err != nil {
		return nil, validationError("invalid arguments: %v", err)
	}
	ref, toolErr := args.ref()
	if toolErr != nil {
		return nil, toolErr
	}
	designation, toolErr := contactArgument(call.Args)
	if toolErr != nil {
		return nil, toolErr
	}
	auditContactArgument(call, designation)
	call.Audit.AddMetadata("company", companyRefMetadata(ref))

	request := domain.CompanyLinkRequest{
		WorkspaceID: call.WorkspaceID,
		Company:     ref,
		Contacts:    []domain.CompanyLinkContact{{ContactID: designation.ContactID, Email: designation.Email}},
	}
	if link {
		if args.Role != nil {
			role := strings.TrimSpace(*args.Role)
			request.Role = &domain.NullableString{String: role, IsNull: role == ""}
		}
		request.SetPrimary = args.SetPrimary
	}
	if err := request.Validate(); err != nil {
		return nil, validationError("%v", err)
	}
	var results []domain.CompanyLinkResult
	var err error
	if link {
		results, err = s.deps.Companies.LinkContacts(ctx, request)
	} else {
		results, err = s.deps.Companies.UnlinkContacts(ctx, request)
	}
	if err != nil {
		return nil, err
	}
	if len(results) != 1 {
		return nil, fmt.Errorf("expected one link result, got %d", len(results))
	}
	result := results[0]
	// The audit row names the contact, the call's own designation when the write failed.
	call.Audit.NameContact(result.ContactID, result.Email)
	switch result.Status {
	case domain.CompanyLinkResultContactNotFound:
		return nil, domain.ErrContactNotFound
	case domain.CompanyLinkResultContactIdentityConflict:
		return nil, &ToolError{Code: CodeConflict, Message: result.Error}
	case domain.CompanyLinkResultTooManyCompanies:
		return nil, validationError("%s", result.Error)
	case domain.CompanyLinkResultError:
		return nil, companyLinkResultError(result.Error)
	}
	call.Audit.AddMetadata("status", string(result.Status))
	return companyLinkOutput{
		Workspace: call.WorkspaceRef(),
		Company:   companyRefMetadata(ref),
		ContactID: result.ContactID,
		Email:     result.Email,
		Status:    string(result.Status),
	}, nil
}

// companyLinkResultError gives back the error a link result names, so that a company deleted
// under the write answers not_found and a write that kept meeting concurrent writes answers a
// conflict the agent can retry; any other cause stays internal.
func companyLinkResultError(message string) error {
	for _, known := range []error{domain.ErrCompanyNotFound, domain.ErrCompanyAliasConflict, domain.ErrContactLinkRetryable, domain.ErrContactNotLinked} {
		if message == known.Error() {
			return known
		}
	}
	return fmt.Errorf("link failed: %s", message)
}

func companyRefMetadata(ref domain.CompanyRef) map[string]string {
	switch {
	case ref.ID != "":
		return map[string]string{"company_id": ref.ID}
	case ref.ExternalID != "":
		return map[string]string{"external_id": ref.ExternalID}
	default:
		return map[string]string{"domain": ref.Domain}
	}
}
