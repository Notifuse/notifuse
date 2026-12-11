package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/pkg/logger"
)

// CompanyService manages companies and the links of contacts to them. Companies follow the
// contacts permission: reads need contacts:read and writes contacts:write.
type CompanyService struct {
	companies   domain.CompanyRepository
	links       domain.ContactCompanyRepository
	authService domain.AuthService
	logger      logger.Logger
}

var _ domain.CompanyService = (*CompanyService)(nil)

// NewCompanyService builds the service.
func NewCompanyService(companies domain.CompanyRepository, links domain.ContactCompanyRepository, authService domain.AuthService, logger logger.Logger) *CompanyService {
	return &CompanyService{companies: companies, links: links, authService: authService, logger: logger}
}

// authorize authenticates the caller and checks its contacts permission. It returns the
// source a link it writes records: mcp for an MCP tool, api for another API key call,
// console otherwise.
func (s *CompanyService) authorize(ctx context.Context, workspaceID string, permission domain.PermissionType) (context.Context, string, error) {
	fromMCP := domain.MCPCallerFromContext(ctx) != nil
	ctx, user, userWorkspace, err := s.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
	if err != nil {
		return ctx, "", fmt.Errorf("failed to authenticate user: %w", err)
	}
	if !userWorkspace.HasPermission(domain.PermissionResourceContacts, permission) {
		return ctx, "", domain.NewPermissionError(domain.PermissionResourceContacts, permission,
			fmt.Sprintf("Insufficient permissions: %s access to contacts required", permission))
	}
	source := domain.ContactCompanySourceConsole
	switch {
	case fromMCP:
		source = domain.ContactCompanySourceMCP
	case user != nil && user.Type == domain.UserTypeAPIKey:
		source = domain.ContactCompanySourceAPI
	}
	return ctx, source, nil
}

func (s *CompanyService) ListCompanies(ctx context.Context, workspaceID string, query domain.CompanyListQuery) (*domain.CompanyListResponse, error) {
	ctx, _, err := s.authorize(ctx, workspaceID, domain.PermissionTypeRead)
	if err != nil {
		return nil, err
	}
	if err := query.Validate(); err != nil {
		return nil, domain.ValidationError{Message: err.Error()}
	}
	companies, next, total, err := s.companies.ListCompanies(ctx, workspaceID, query)
	if err != nil {
		return nil, fmt.Errorf("failed to list companies: %w", err)
	}
	if companies == nil {
		companies = []*domain.Company{}
	}
	return &domain.CompanyListResponse{Companies: companies, NextCursor: next, Total: total}, nil
}

// validateLookup checks that the lookup gives exactly one identifier, and normalizes it.
func validateLookup(lookup domain.CompanyLookup) (domain.CompanyLookup, error) {
	ref := domain.CompanyRef{ID: lookup.ID, ExternalID: lookup.ExternalID, Domain: lookup.Domain}
	if err := ref.Validate(); err != nil {
		return lookup, domain.ValidationError{Message: err.Error()}
	}
	return domain.CompanyLookup{ID: ref.ID, ExternalID: ref.ExternalID, Domain: ref.Domain}, nil
}

func (s *CompanyService) GetCompany(ctx context.Context, workspaceID string, lookup domain.CompanyLookup) (*domain.Company, error) {
	ctx, _, err := s.authorize(ctx, workspaceID, domain.PermissionTypeRead)
	if err != nil {
		return nil, err
	}
	if lookup, err = validateLookup(lookup); err != nil {
		return nil, err
	}
	company, err := s.companies.GetCompany(ctx, workspaceID, lookup)
	if err != nil {
		return nil, fmt.Errorf("failed to get company: %w", err)
	}
	stats, err := s.companies.CompanyStats(ctx, workspaceID, []string{company.ID})
	if err != nil {
		return nil, fmt.Errorf("failed to count the company's contacts: %w", err)
	}
	st := stats[company.ID]
	company.Stats = &st
	return company, nil
}

func (s *CompanyService) UpsertCompany(ctx context.Context, workspaceID string, company *domain.Company, options domain.UpsertCompanyOptions) (*domain.Company, bool, error) {
	ctx, _, err := s.authorize(ctx, workspaceID, domain.PermissionTypeWrite)
	if err != nil {
		return nil, false, err
	}
	return s.upsert(ctx, workspaceID, company, options)
}

func (s *CompanyService) upsert(ctx context.Context, workspaceID string, company *domain.Company, options domain.UpsertCompanyOptions) (*domain.Company, bool, error) {
	if company == nil {
		return nil, false, domain.ValidationError{Message: "company is required"}
	}
	if err := company.Validate(); err != nil {
		return nil, false, domain.ValidationError{Message: err.Error()}
	}
	if options.CreateOnly && company.ID != "" {
		return nil, false, domain.ValidationError{Message: domain.ErrCreateOnlyWithID.Error()}
	}
	result, created, err := s.companies.UpsertCompany(ctx, workspaceID, company, options)
	if err != nil {
		return nil, false, fmt.Errorf("failed to upsert company: %w", err)
	}
	return result, created, nil
}

func (s *CompanyService) DeleteCompany(ctx context.Context, workspaceID, companyID string) error {
	ctx, _, err := s.authorize(ctx, workspaceID, domain.PermissionTypeWrite)
	if err != nil {
		return err
	}
	if companyID = strings.TrimSpace(companyID); companyID == "" {
		return domain.ValidationError{Message: "id is required"}
	}
	// A deletion already under way is the state the caller asked for.
	if _, err := s.companies.MarkCompanyDeleting(ctx, workspaceID, companyID); err != nil {
		return fmt.Errorf("failed to delete company: %w", err)
	}
	return nil
}

// ImportCompanies upserts each company on its own, in the order given: a row's error is its
// own, and the rows before and after it are written.
func (s *CompanyService) ImportCompanies(ctx context.Context, workspaceID string, companies []json.RawMessage) ([]domain.CompanyImportResult, error) {
	ctx, _, err := s.authorize(ctx, workspaceID, domain.PermissionTypeWrite)
	if err != nil {
		return nil, err
	}
	if len(companies) == 0 {
		return nil, domain.ValidationError{Message: "companies is required"}
	}
	if len(companies) > domain.MaxCompaniesPerImport {
		return nil, domain.ValidationError{Message: fmt.Sprintf("at most %d companies per call", domain.MaxCompaniesPerImport)}
	}
	results := make([]domain.CompanyImportResult, 0, len(companies))
	for i, raw := range companies {
		result := domain.CompanyImportResult{Index: i}
		company, err := domain.CompanyFromJSON(raw)
		if err == nil {
			var created bool
			company, created, err = s.upsert(ctx, workspaceID, company, domain.UpsertCompanyOptions{})
			if err == nil {
				result.CompanyID = company.ID
				result.Action = domain.CompanyImportActionUpdate
				if created {
					result.Action = domain.CompanyImportActionCreate
				}
			}
		}
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return nil, err
			}
			result.Action = domain.CompanyImportActionError
			result.Error = companyRowError(err)
		}
		results = append(results, result)
	}
	return results, nil
}

// companyRowError is the message of a row's error: the sentinel's own text when it is a
// known one, without the wrapping that names internal steps.
func companyRowError(err error) string {
	var validation domain.ValidationError
	if errors.As(err, &validation) {
		return validation.Message
	}
	var taken *domain.ErrCompanyDomainTaken
	if errors.As(err, &taken) {
		return taken.Error()
	}
	for _, known := range []error{
		domain.ErrCompanyNotFound, domain.ErrCompanyNameRequired, domain.ErrCompanyNameEmpty, domain.ErrCompanyIdentityConflict,
		domain.ErrCompanyConflict, domain.ErrPrimaryDomainNotOwned, domain.ErrFreeMailCompanyDomain,
	} {
		if errors.Is(err, known) {
			return known.Error()
		}
	}
	return err.Error()
}

func (s *CompanyService) ListCompanyContacts(ctx context.Context, workspaceID string, query domain.CompanyContactsQuery) (*domain.CompanyContactsResponse, error) {
	ctx, _, err := s.authorize(ctx, workspaceID, domain.PermissionTypeRead)
	if err != nil {
		return nil, err
	}
	if err := query.Validate(); err != nil {
		return nil, domain.ValidationError{Message: err.Error()}
	}
	// A company that is not visible answers 404 rather than an empty page.
	if _, err := s.companies.GetCompany(ctx, workspaceID, domain.CompanyLookup{ID: query.CompanyID}); err != nil {
		return nil, fmt.Errorf("failed to get company: %w", err)
	}
	contacts, next, err := s.links.ListCompanyContacts(ctx, workspaceID, query)
	if err != nil {
		return nil, fmt.Errorf("failed to list the company's contacts: %w", err)
	}
	if contacts == nil {
		contacts = []domain.CompanyContact{}
	}
	return &domain.CompanyContactsResponse{Contacts: contacts, NextCursor: next}, nil
}

func (s *CompanyService) LinkContacts(ctx context.Context, request domain.CompanyLinkRequest) ([]domain.CompanyLinkResult, error) {
	return s.writeLinks(ctx, request, domain.ContactLinkOperationLink)
}

func (s *CompanyService) UnlinkContacts(ctx context.Context, request domain.CompanyLinkRequest) ([]domain.CompanyLinkResult, error) {
	// Unlink takes neither a role nor a primary flag.
	request.Role, request.SetPrimary = nil, nil
	return s.writeLinks(ctx, request, domain.ContactLinkOperationUnlink)
}

// writeLinks runs the common link protocol once per contact, in the order of the request.
// The call is not atomic across contacts; each result is given once its contact's
// transaction committed.
func (s *CompanyService) writeLinks(ctx context.Context, request domain.CompanyLinkRequest, op domain.ContactLinkOperation) ([]domain.CompanyLinkResult, error) {
	ctx, source, err := s.authorize(ctx, request.WorkspaceID, domain.PermissionTypeWrite)
	if err != nil {
		return nil, err
	}
	if err := request.Validate(); err != nil {
		return nil, domain.ValidationError{Message: err.Error()}
	}
	if request.Source != "" {
		source = request.Source
	}
	// An unknown company fails the whole call. Each contact still resolves it again in its
	// own transaction, so a company deleted during the call fails the contacts after it.
	ref := request.Company
	if _, err := s.companies.GetCompany(ctx, request.WorkspaceID, domain.CompanyLookup{ID: ref.ID, ExternalID: ref.ExternalID, Domain: ref.Domain}); err != nil {
		return nil, fmt.Errorf("failed to get company: %w", err)
	}
	entry := request.Entry()
	results := make([]domain.CompanyLinkResult, 0, len(request.Contacts))
	for _, contact := range request.Contacts {
		written, err := s.links.WriteContactLinks(ctx, request.WorkspaceID, domain.ContactLinkRequest{
			Operation: op,
			Contact:   domain.ContactDesignation{ContactID: contact.ContactID, Email: contact.Email},
			Entries:   []domain.ContactCompanyEntry{entry},
			Source:    source,
		})
		if err != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
			return nil, err
		}
		result := linkResult(contact, written, err)
		if result.Status == domain.CompanyLinkResultError && result.Error == companyLinkFailedMessage {
			s.logger.WithField("workspace_id", request.WorkspaceID).Error(fmt.Sprintf("Failed to write a contact's link to a company: %v", err))
		}
		results = append(results, result)
	}
	return results, nil
}

// linkResult turns one contact's write into its result.
func linkResult(contact domain.CompanyLinkContact, written domain.ContactLinkResult, err error) domain.CompanyLinkResult {
	// A failed write answers with the contact as the request designated it: what the write
	// read of the contact (an email that is not the one given) is not the caller's to see.
	r := domain.CompanyLinkResult{ContactID: contact.ContactID, Email: contact.Email}
	if err == nil {
		r.ContactID, r.Email = written.ContactID, written.Email
	}
	var identity *domain.ErrContactIdentityConflict
	switch {
	case err == nil:
		r.Status = domain.CompanyLinkResultStatus(written.Status)
	case errors.Is(err, domain.ErrContactNotFound):
		r.Status = domain.CompanyLinkResultContactNotFound
	case errors.As(err, &identity):
		r.Status = domain.CompanyLinkResultContactIdentityConflict
		r.Error = contactIdentityConflictMessage
	case errors.Is(err, domain.ErrTooManyCompanies):
		r.Status = domain.CompanyLinkResultTooManyCompanies
		r.Error = domain.ErrTooManyCompanies.Error()
	default:
		r.Status = domain.CompanyLinkResultError
		r.Error = companyLinkError(err)
	}
	return r
}

// contactIdentityConflictMessage names the conflict without the ids of the contacts involved.
const contactIdentityConflictMessage = "contact_id and email designate different contacts"

// companyLinkFailedMessage answers an unexpected failure of a link write, whose details (a
// database error) stay in the log.
const companyLinkFailedMessage = "the contact's link could not be written"

func companyLinkError(err error) string {
	for _, known := range []error{domain.ErrCompanyNotFound, domain.ErrCompanyAliasConflict, domain.ErrContactLinkRetryable, domain.ErrContactNotLinked} {
		if errors.Is(err, known) {
			return known.Error()
		}
	}
	return companyLinkFailedMessage
}

// SetPrimaryCompany makes the company the contact's explicit primary. Its errors are the
// call's: 404 for an unknown contact or company or a contact not linked to it, 409 for an
// email and a contact_id of two contacts.
func (s *CompanyService) SetPrimaryCompany(ctx context.Context, request domain.SetPrimaryCompanyRequest) (*domain.CompanyLinkResult, error) {
	ctx, source, err := s.authorize(ctx, request.WorkspaceID, domain.PermissionTypeWrite)
	if err != nil {
		return nil, err
	}
	if err := request.Validate(); err != nil {
		return nil, domain.ValidationError{Message: err.Error()}
	}
	if request.Source != "" {
		source = request.Source
	}
	written, err := s.links.WriteContactLinks(ctx, request.WorkspaceID, domain.ContactLinkRequest{
		Operation: domain.ContactLinkOperationSetPrimary,
		Contact:   domain.ContactDesignation{ContactID: request.ContactID, Email: request.Email},
		Entries:   []domain.ContactCompanyEntry{{Company: request.Ref()}},
		Source:    source,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to set the primary company: %w", err)
	}
	return &domain.CompanyLinkResult{ContactID: written.ContactID, Email: written.Email, Status: domain.CompanyLinkResultStatus(written.Status)}, nil
}
