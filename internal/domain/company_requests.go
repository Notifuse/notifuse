package domain

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"
)

// CompanyFromJSON decodes a company of a request. A field given as null clears the stored
// value and a field left out keeps it: encoding/json alone reads both as a nil pointer. The
// figures and dates a response carries are ignored.
func CompanyFromJSON(raw json.RawMessage) (*Company, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil, fmt.Errorf("company is required")
	}
	var c Company
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, fmt.Errorf("invalid company: %w", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, fmt.Errorf("invalid company: %w", err)
	}
	if name, given := fields["name"]; given {
		var text *string
		if err := json.Unmarshal(name, &text); err != nil || text == nil || strings.TrimSpace(*text) == "" {
			return nil, ErrCompanyNameEmpty
		}
	}
	v := reflect.ValueOf(&c).Elem()
	t := v.Type()
	for i := 0; i < t.NumField(); i++ {
		name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ",")
		value, given := fields[name]
		if !given || !bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			continue
		}
		f := v.Field(i)
		if f.Kind() != reflect.Ptr {
			continue
		}
		null := reflect.New(f.Type().Elem())
		if isNull := null.Elem().FieldByName("IsNull"); isNull.IsValid() && isNull.Kind() == reflect.Bool {
			isNull.SetBool(true)
			f.Set(null)
		}
	}
	c.Stats = nil
	c.CreatedAt, c.UpdatedAt = time.Time{}, time.Time{}
	return &c, nil
}

// MaxCompaniesPerImport bounds one companies.import call.
const MaxCompaniesPerImport = 1000

// MaxContactsPerCompanyLink bounds the contacts of one companies.link or companies.unlink call.
const MaxContactsPerCompanyLink = 1000

// UpsertCompanyRequest is the body of companies.upsert.
type UpsertCompanyRequest struct {
	WorkspaceID string          `json:"workspace_id"`
	Company     json.RawMessage `json:"company"`
	// CreateOnly refuses to update a company the external_id or the first domain designates.
	CreateOnly bool `json:"create_only,omitempty"`
}

// ErrCreateOnlyWithID: create_only creates, and an id designates a company to update.
var ErrCreateOnlyWithID = errors.New("create_only cannot be used with an id")

// Validate decodes and checks the company.
func (r *UpsertCompanyRequest) Validate() (*Company, error) {
	if r.WorkspaceID == "" {
		return nil, fmt.Errorf("workspace_id is required")
	}
	c, err := CompanyFromJSON(r.Company)
	if err != nil {
		return nil, err
	}
	if err := c.Validate(); err != nil {
		return nil, err
	}
	if r.CreateOnly && c.ID != "" {
		return nil, ErrCreateOnlyWithID
	}
	return c, nil
}

// Options are the upsert options the request sets.
func (r *UpsertCompanyRequest) Options() UpsertCompanyOptions {
	return UpsertCompanyOptions{CreateOnly: r.CreateOnly}
}

// ImportCompaniesRequest is the body of companies.import.
type ImportCompaniesRequest struct {
	WorkspaceID string            `json:"workspace_id"`
	Companies   []json.RawMessage `json:"companies"`
}

// Validate checks the call; each company is checked on its own row.
func (r *ImportCompaniesRequest) Validate() error {
	if r.WorkspaceID == "" {
		return fmt.Errorf("workspace_id is required")
	}
	if len(r.Companies) == 0 {
		return fmt.Errorf("companies is required")
	}
	if len(r.Companies) > MaxCompaniesPerImport {
		return fmt.Errorf("at most %d companies per call", MaxCompaniesPerImport)
	}
	return nil
}

// CompanyImportAction is what an import row did.
type CompanyImportAction string

const (
	CompanyImportActionCreate CompanyImportAction = "create"
	CompanyImportActionUpdate CompanyImportAction = "update"
	CompanyImportActionError  CompanyImportAction = "error"
)

// CompanyImportResult is the outcome of one import row.
type CompanyImportResult struct {
	Index     int                 `json:"index"`
	Action    CompanyImportAction `json:"action"`
	CompanyID string              `json:"company_id,omitempty"`
	Error     string              `json:"error,omitempty"`
}

// DeleteCompanyRequest is the body of companies.delete.
type DeleteCompanyRequest struct {
	WorkspaceID string `json:"workspace_id"`
	ID          string `json:"id"`
}

// Validate checks the request.
func (r *DeleteCompanyRequest) Validate() error {
	if r.WorkspaceID == "" {
		return fmt.Errorf("workspace_id is required")
	}
	if r.ID = strings.TrimSpace(r.ID); r.ID == "" {
		return fmt.Errorf("id is required")
	}
	return nil
}

// CompanyLinkContact designates one contact of companies.link or companies.unlink.
type CompanyLinkContact struct {
	ContactID string `json:"contact_id,omitempty"`
	Email     string `json:"email,omitempty"`
}

// CompanyLinkRequest is the body of companies.link and companies.unlink: one company, by
// company_id, external_id or domain, and the contacts. Role and set_primary are read by link
// only; role left out keeps each link's role, null clears it.
type CompanyLinkRequest struct {
	WorkspaceID string
	Company     CompanyRef
	Contacts    []CompanyLinkContact
	Role        *NullableString
	SetPrimary  *bool
	// Source records where the links come from; empty, the service chooses api or console.
	Source string
}

// UnmarshalJSON reads the body, telling a role left out from a role given as null.
func (r *CompanyLinkRequest) UnmarshalJSON(data []byte) error {
	var body struct {
		WorkspaceID string               `json:"workspace_id"`
		CompanyID   string               `json:"company_id"`
		ExternalID  string               `json:"external_id"`
		Domain      string               `json:"domain"`
		Contacts    []CompanyLinkContact `json:"contacts"`
		Role        json.RawMessage      `json:"role"`
		SetPrimary  *bool                `json:"set_primary"`
	}
	if err := json.Unmarshal(data, &body); err != nil {
		return err
	}
	*r = CompanyLinkRequest{
		WorkspaceID: body.WorkspaceID,
		Company:     CompanyRef{ID: body.CompanyID, ExternalID: body.ExternalID, Domain: body.Domain},
		Contacts:    body.Contacts,
		SetPrimary:  body.SetPrimary,
	}
	if body.Role != nil {
		role := &NullableString{}
		if err := json.Unmarshal(body.Role, role); err != nil {
			return fmt.Errorf("role: %w", err)
		}
		r.Role = role
	}
	return nil
}

// Validate checks the request: the company, one to MaxContactsPerCompanyLink contacts each
// designated by contact_id, email or both, and the role's length. A contact_id or an email
// that is not well formed designates nobody: its result says so, as for one that is unknown.
func (r *CompanyLinkRequest) Validate() error {
	if r.WorkspaceID == "" {
		return fmt.Errorf("workspace_id is required")
	}
	if err := r.Company.Validate(); err != nil {
		return err
	}
	if len(r.Contacts) == 0 {
		return fmt.Errorf("contacts is required")
	}
	if len(r.Contacts) > MaxContactsPerCompanyLink {
		return fmt.Errorf("at most %d contacts per call", MaxContactsPerCompanyLink)
	}
	for i := range r.Contacts {
		c := &r.Contacts[i]
		c.ContactID, c.Email = strings.TrimSpace(c.ContactID), strings.TrimSpace(c.Email)
		if c.ContactID == "" && c.Email == "" {
			return fmt.Errorf("contacts[%d]: contact_id or email is required", i)
		}
	}
	entries := []ContactCompanyEntry{r.entry()}
	return ValidateContactCompanyEntries(entries)
}

func (r *CompanyLinkRequest) entry() ContactCompanyEntry {
	return ContactCompanyEntry{Company: r.Company, Role: r.Role, SetPrimary: r.SetPrimary}
}

// Entry is the link entry each contact of the request gets.
func (r *CompanyLinkRequest) Entry() ContactCompanyEntry {
	e := r.entry()
	if e.Role != nil && !e.Role.IsNull {
		e.Role = &NullableString{String: strings.TrimSpace(e.Role.String)}
	}
	return e
}

// SetPrimaryCompanyRequest is the body of companies.setPrimary: one contact, one company.
type SetPrimaryCompanyRequest struct {
	WorkspaceID string `json:"workspace_id"`
	CompanyID   string `json:"company_id"`
	ExternalID  string `json:"external_id"`
	Domain      string `json:"domain"`
	ContactID   string `json:"contact_id"`
	Email       string `json:"email"`
	Source      string `json:"-"`
}

// Validate checks the request and normalizes the company and the contact.
func (r *SetPrimaryCompanyRequest) Validate() error {
	if r.WorkspaceID == "" {
		return fmt.Errorf("workspace_id is required")
	}
	ref := r.Ref()
	if err := ref.Validate(); err != nil {
		return err
	}
	r.CompanyID, r.ExternalID, r.Domain = ref.ID, ref.ExternalID, ref.Domain
	r.ContactID, r.Email = strings.TrimSpace(r.ContactID), strings.TrimSpace(r.Email)
	if r.ContactID == "" && r.Email == "" {
		return fmt.Errorf("contact_id or email is required")
	}
	return nil
}

// Ref is the company the request designates.
func (r *SetPrimaryCompanyRequest) Ref() CompanyRef {
	return CompanyRef{ID: r.CompanyID, ExternalID: r.ExternalID, Domain: r.Domain}
}

// CompanyLinkResultStatus is the outcome of one contact of a link call.
type CompanyLinkResultStatus string

const (
	CompanyLinkResultLinked                  CompanyLinkResultStatus = "linked"
	CompanyLinkResultUpdated                 CompanyLinkResultStatus = "updated"
	CompanyLinkResultUnchanged               CompanyLinkResultStatus = "unchanged"
	CompanyLinkResultUnlinked                CompanyLinkResultStatus = "unlinked"
	CompanyLinkResultNotLinked               CompanyLinkResultStatus = "not_linked"
	CompanyLinkResultContactNotFound         CompanyLinkResultStatus = "contact_not_found"
	CompanyLinkResultContactIdentityConflict CompanyLinkResultStatus = "contact_identity_conflict"
	CompanyLinkResultTooManyCompanies        CompanyLinkResultStatus = "too_many_companies"
	CompanyLinkResultError                   CompanyLinkResultStatus = "error"
)

// CompanyLinkResult is the outcome of one contact of companies.link, companies.unlink or
// companies.setPrimary, given only once its transaction committed.
type CompanyLinkResult struct {
	ContactID string                  `json:"contact_id,omitempty"`
	Email     string                  `json:"email,omitempty"`
	Status    CompanyLinkResultStatus `json:"status"`
	Error     string                  `json:"error,omitempty"`
}

// CompanyListResponse is the body companies.list answers.
type CompanyListResponse struct {
	Companies  []*Company `json:"companies"`
	NextCursor string     `json:"next_cursor,omitempty"`
	// Total is the number of companies the filters match, given on the first page when the
	// request asks for it (with_total).
	Total *int `json:"total,omitempty"`
}

// CompanyContactsResponse is the body companies.contacts answers.
type CompanyContactsResponse struct {
	Contacts   []CompanyContact `json:"contacts"`
	NextCursor string           `json:"next_cursor,omitempty"`
}

// CompanyService manages companies and the links of contacts to them. Reads need
// contacts:read and writes contacts:write.
//
//go:generate mockgen -destination mocks/mock_company_service.go -package mocks github.com/Notifuse/notifuse/internal/domain CompanyService
type CompanyService interface {
	ListCompanies(ctx context.Context, workspaceID string, query CompanyListQuery) (*CompanyListResponse, error)
	// GetCompany returns the company with its stats.
	GetCompany(ctx context.Context, workspaceID string, lookup CompanyLookup) (*Company, error)
	UpsertCompany(ctx context.Context, workspaceID string, company *Company, options UpsertCompanyOptions) (result *Company, created bool, err error)
	// DeleteCompany starts the deletion; its links are removed in the background.
	DeleteCompany(ctx context.Context, workspaceID, companyID string) error
	ImportCompanies(ctx context.Context, workspaceID string, companies []json.RawMessage) ([]CompanyImportResult, error)
	ListCompanyContacts(ctx context.Context, workspaceID string, query CompanyContactsQuery) (*CompanyContactsResponse, error)
	LinkContacts(ctx context.Context, request CompanyLinkRequest) ([]CompanyLinkResult, error)
	UnlinkContacts(ctx context.Context, request CompanyLinkRequest) ([]CompanyLinkResult, error)
	SetPrimaryCompany(ctx context.Context, request SetPrimaryCompanyRequest) (*CompanyLinkResult, error)
}
