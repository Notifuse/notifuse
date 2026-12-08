package domain

import (
	"context"
	"errors"
	"fmt"
)

var (
	// ErrCompanyIdentityConflict: the identifiers of a request designate two different
	// companies (an id and an external_id, or an external_id and the first domain).
	ErrCompanyIdentityConflict = errors.New("the identifiers designate different companies")
	// ErrCompanyConflict: the company kept changing under the request, three times.
	ErrCompanyConflict = errors.New("the company changed during the request: try again")
	// ErrPrimaryDomainNotOwned: the designated primary domain is not one of the company's.
	ErrPrimaryDomainNotOwned = errors.New("primary_domain must be one of the company's domains")
)

// ErrCompanyDomainTaken: a requested domain belongs to another company.
type ErrCompanyDomainTaken struct {
	Domain    string
	CompanyID string
}

func (e *ErrCompanyDomainTaken) Error() string {
	return fmt.Sprintf("domain %s already belongs to company %s", e.Domain, e.CompanyID)
}

// CompanyLookup designates one company by its id, its external_id or one of its domains.
type CompanyLookup struct {
	ID         string
	ExternalID string
	Domain     string
}

// CompanyRepository reads and writes companies and their domains.
//
//go:generate mockgen -destination mocks/mock_company_repository.go -package mocks github.com/Notifuse/notifuse/internal/domain CompanyRepository
type CompanyRepository interface {
	// UpsertCompany finds the company by its id, else its external_id, else the first domain
	// of its list, and updates it, or creates it when none is designated. created tells which.
	UpsertCompany(ctx context.Context, workspaceID string, company *Company) (result *Company, created bool, err error)
	// GetCompany returns a company that is not being deleted, or ErrCompanyNotFound.
	GetCompany(ctx context.Context, workspaceID string, lookup CompanyLookup) (*Company, error)
	// FindVisibleCompanyDomains returns which of the domains belong to a company that is not
	// being deleted. It reads nothing for an empty list.
	FindVisibleCompanyDomains(ctx context.Context, workspaceID string, domains []string) (map[string]bool, error)
}
