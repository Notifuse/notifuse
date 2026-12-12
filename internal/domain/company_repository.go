package domain

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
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

// ErrCompanyAlreadyExists: a creation (create_only) designates, by its external_id or its
// first domain, a company that exists.
type ErrCompanyAlreadyExists struct {
	CompanyID string
}

func (e *ErrCompanyAlreadyExists) Error() string {
	return "company already exists"
}

// UpsertCompanyOptions are the options of an upsert.
type UpsertCompanyOptions struct {
	// CreateOnly refuses, with ErrCompanyAlreadyExists, to update the company the request
	// designates: the upsert only creates.
	CreateOnly bool
}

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

// Bounds of a companies.list page.
const (
	DefaultCompanyListLimit = 20
	MaxCompanyListLimit     = 100
)

// ErrInvalidCompanyCursor: the cursor of a companies.list request is not one a page returned.
var ErrInvalidCompanyCursor = errors.New("invalid cursor")

// CompanyListQuery filters and pages companies.list, newest first. Search matches the name,
// the external_id or a domain; Domain and ExternalID match exactly.
type CompanyListQuery struct {
	Search     string
	Domain     string
	ExternalID string
	Cursor     string
	Limit      int
	WithStats  bool
	// WithTotal asks, on the first page (no cursor), for the number of companies that match
	// the filters.
	WithTotal bool
}

// Validate trims the filters, normalizes the domain and sets the default limit.
func (q *CompanyListQuery) Validate() error {
	q.Search = strings.TrimSpace(q.Search)
	q.ExternalID = strings.TrimSpace(q.ExternalID)
	q.Domain = strings.TrimSpace(q.Domain)
	if utf8.RuneCountInString(q.Search) > 255 {
		return fmt.Errorf("search must be at most 255 characters")
	}
	if utf8.RuneCountInString(q.ExternalID) > 255 {
		return fmt.Errorf("external_id must be at most 255 characters")
	}
	if q.Domain != "" {
		d, err := NormalizeCompanyDomain(q.Domain)
		if err != nil {
			return err
		}
		q.Domain = d
	}
	if q.Limit == 0 {
		q.Limit = DefaultCompanyListLimit
	}
	if q.Limit < 1 || q.Limit > MaxCompanyListLimit {
		return fmt.Errorf("limit must be between 1 and %d", MaxCompanyListLimit)
	}
	if q.Cursor != "" {
		if _, _, err := DecodeCompanyCursor(q.Cursor); err != nil {
			return err
		}
	}
	return nil
}

// EncodeCompanyCursor is the cursor of the page that follows the company created at
// createdAt with id.
func EncodeCompanyCursor(createdAt time.Time, id string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(createdAt.UTC().Format(time.RFC3339Nano) + "|" + id))
}

// DecodeCompanyCursor reads a cursor EncodeCompanyCursor wrote.
func DecodeCompanyCursor(cursor string) (time.Time, string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return time.Time{}, "", ErrInvalidCompanyCursor
	}
	at, id, ok := strings.Cut(string(raw), "|")
	if !ok || id == "" {
		return time.Time{}, "", ErrInvalidCompanyCursor
	}
	t, err := time.Parse(time.RFC3339Nano, at)
	if err != nil {
		return time.Time{}, "", ErrInvalidCompanyCursor
	}
	return t, id, nil
}

// CompanyRepository reads and writes companies and their domains.
//
//go:generate mockgen -destination mocks/mock_company_repository.go -package mocks github.com/Notifuse/notifuse/internal/domain CompanyRepository
type CompanyRepository interface {
	// UpsertCompany finds the company by its id, else its external_id, else the first domain
	// of its list, and updates it, or creates it when none is designated. created tells which.
	// With options.CreateOnly, a company found is refused with ErrCompanyAlreadyExists before
	// any write.
	UpsertCompany(ctx context.Context, workspaceID string, company *Company, options UpsertCompanyOptions) (result *Company, created bool, err error)
	// GetCompany returns a company that is not being deleted, or ErrCompanyNotFound.
	GetCompany(ctx context.Context, workspaceID string, lookup CompanyLookup) (*Company, error)
	// FindVisibleCompanyDomains returns which of the domains belong to a company that is not
	// being deleted. It reads nothing for an empty list.
	FindVisibleCompanyDomains(ctx context.Context, workspaceID string, domains []string) (map[string]bool, error)
	// ListCompanies returns a page of the companies that are not being deleted, newest
	// first, with their domains (and their stats when the query asks), and the cursor of the
	// next page, empty on the last one. total is the number of companies the filters match,
	// read only when the query asks for it on its first page, nil otherwise. The query is
	// validated.
	ListCompanies(ctx context.Context, workspaceID string, query CompanyListQuery) (companies []*Company, nextCursor string, total *int, err error)
	// CompanyStats returns the stats of the given companies, over their links to contacts.
	CompanyStats(ctx context.Context, workspaceID string, companyIDs []string) (map[string]CompanyStats, error)
	// MarkCompanyDeleting starts the deletion of a company: deleting_at set and its domains
	// removed, under the company's FOR UPDATE lock. It returns ErrCompanyNotFound when no
	// such company exists, and alreadyDeleting without writing when its deletion has begun.
	MarkCompanyDeleting(ctx context.Context, workspaceID, companyID string) (alreadyDeleting bool, err error)
}
