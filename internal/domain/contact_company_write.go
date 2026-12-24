package domain

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

var (
	// ErrCompanyAliasConflict: an external_id or a domain of the request moved to another
	// company while the request ran, three times.
	ErrCompanyAliasConflict = errors.New("a company identifier of the request changed owner during the request: try again")
	// ErrContactLinkRetryable: the contact's links could not be written because of
	// concurrent writes (deadlocks), three times.
	ErrContactLinkRetryable = errors.New("the contact's companies could not be written because of concurrent writes: try again")
)

// CompanyRef designates a company in a link request: by its id, its external_id or one of its
// domains, exactly one of them.
type CompanyRef struct {
	ID         string `json:"id,omitempty"`
	ExternalID string `json:"external_id,omitempty"`
	Domain     string `json:"domain,omitempty"`
}

// Validate checks that the reference gives exactly one identifier and normalizes the domain
// as companies.upsert does: a webmail domain is refused with ErrFreeMailCompanyDomain.
func (r *CompanyRef) Validate() error {
	r.ID = strings.TrimSpace(r.ID)
	r.ExternalID = strings.TrimSpace(r.ExternalID)
	r.Domain = strings.TrimSpace(r.Domain)
	given := 0
	for _, v := range []string{r.ID, r.ExternalID, r.Domain} {
		if v != "" {
			given++
		}
	}
	if given != 1 {
		return fmt.Errorf("a company is designated by exactly one of company_id (id in companies.get), external_id or domain")
	}
	if r.Domain != "" {
		// The same normalization as companies.upsert, so that what it stored designates it.
		d, err := NormalizeCompanyDomain(r.Domain)
		if err != nil {
			return fmt.Errorf("domain: %w", err)
		}
		r.Domain = d
	}
	return nil
}

// ContactCompanyEntry is one company of a request that links a contact.
type ContactCompanyEntry struct {
	Company CompanyRef
	// Role: nil keeps the stored role, null clears it, a value sets it.
	Role *NullableString
	// SetPrimary: nil leaves the primary as it is, true makes this company the explicit
	// primary, false takes the explicit flag off this link.
	SetPrimary *bool
	// Derived: the entry was found by the domain of the contact's email (import option). It is
	// dropped, without error, when its company is gone, when it would be one link too many, or
	// when its domain changes owner on the last attempt.
	Derived bool
}

// MaxContactCompanyRoleLength is the length of contact_companies.role.
const MaxContactCompanyRoleLength = 100

// ValidateContactCompanyEntries checks the entries of one contact: each company reference,
// the role length, at most one set_primary true.
func ValidateContactCompanyEntries(entries []ContactCompanyEntry) error {
	primaries := 0
	for i := range entries {
		e := &entries[i]
		if err := e.Company.Validate(); err != nil {
			return fmt.Errorf("companies[%d]: %w", i, err)
		}
		if e.Role != nil && !e.Role.IsNull {
			e.Role.String = strings.TrimSpace(e.Role.String)
			if err := checkLength(fmt.Sprintf("companies[%d].role", i), e.Role.String, MaxContactCompanyRoleLength); err != nil {
				return err
			}
		}
		if e.SetPrimary != nil && *e.SetPrimary {
			primaries++
		}
	}
	if primaries > 1 {
		return ErrMultiplePrimaryCompanies
	}
	return nil
}

// ContactLinkOperation is what a link write does.
type ContactLinkOperation string

const (
	// ContactLinkOperationLink adds or updates the links of the entries.
	ContactLinkOperationLink ContactLinkOperation = "link"
	// ContactLinkOperationUnlink removes the link to the one entry's company.
	ContactLinkOperationUnlink ContactLinkOperation = "unlink"
	// ContactLinkOperationSetPrimary makes the one entry's company the explicit primary.
	ContactLinkOperationSetPrimary ContactLinkOperation = "set_primary"
	// ContactLinkOperationUpsert writes the contact (contacts.upsert or an import line) and
	// adds or updates the links of the entries, in one transaction.
	ContactLinkOperationUpsert ContactLinkOperation = "upsert"
)

// Sources of a link, stored in contact_companies.source.
const (
	ContactCompanySourceAPI     = "api"
	ContactCompanySourceConsole = "console"
	ContactCompanySourceImport  = "import"
	ContactCompanySourceMCP     = "mcp"
)

// ContactLinkRequest is one contact's link write.
type ContactLinkRequest struct {
	Operation ContactLinkOperation
	// Contact designates the contact of a link, unlink or set_primary.
	Contact ContactDesignation
	// Upsert is the contact an upsert writes; UpsertOptions are those of UpsertContact.
	Upsert        *Contact
	UpsertOptions []ContactUpsertOption
	Entries       []ContactCompanyEntry
	Source        string
}

// ContactLinkStatus is what a link write did to the contact's links.
type ContactLinkStatus string

const (
	ContactLinkStatusLinked    ContactLinkStatus = "linked"
	ContactLinkStatusUpdated   ContactLinkStatus = "updated"
	ContactLinkStatusUnchanged ContactLinkStatus = "unchanged"
	ContactLinkStatusUnlinked  ContactLinkStatus = "unlinked"
	ContactLinkStatusNotLinked ContactLinkStatus = "not_linked"
)

// ContactLinkResult is the outcome of one committed link write.
type ContactLinkResult struct {
	ContactID string
	Email     string
	// ContactCreated: an upsert created the contact.
	ContactCreated bool
	Status         ContactLinkStatus
	// DerivedLinks counts the links created from a derived entry, after the commit.
	DerivedLinks int
}

// ContactCompanyRepository writes the links of a contact to companies.
//
//go:generate mockgen -destination mocks/mock_contact_company_repository.go -package mocks github.com/Notifuse/notifuse/internal/domain ContactCompanyRepository
type ContactCompanyRepository interface {
	// WriteContactLinks runs one contact's link write in its own transaction, at most three
	// times. The result is returned only after the commit.
	WriteContactLinks(ctx context.Context, workspaceID string, request ContactLinkRequest) (ContactLinkResult, error)
	// ListContactCompanies returns, for each of the contacts, its links to companies that are
	// not being deleted, the effective primary first. A contact with no link has no entry.
	ListContactCompanies(ctx context.Context, workspaceID string, contactIDs []string) (map[string][]ContactCompany, error)
	// ListCompanyContacts returns a page of the contacts linked to a company that is not being
	// deleted, by contact id, and the cursor of the next page, empty on the last one. The query
	// is validated.
	ListCompanyContacts(ctx context.Context, workspaceID string, query CompanyContactsQuery) ([]CompanyContact, string, error)
}
