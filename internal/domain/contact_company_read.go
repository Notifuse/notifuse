package domain

import (
	"encoding/base64"
	"fmt"
	"strings"
	"time"
)

// ContactCompany is a link of a contact to a company, as a response gives it: the company's
// identity, its primary domain, and the link.
type ContactCompany struct {
	CompanyID  string  `json:"company_id"`
	ExternalID *string `json:"external_id,omitempty"`
	Name       string  `json:"name"`
	// Domain is the company's primary domain.
	Domain *string `json:"domain,omitempty"`
	Role   *string `json:"role,omitempty"`
	// IsPrimary: this company is the contact's effective primary, explicit or not.
	IsPrimary bool `json:"is_primary"`
	// PrimaryExplicit: the primary was set on this link, rather than taken as the oldest.
	PrimaryExplicit bool      `json:"primary_explicit"`
	Source          string    `json:"source"`
	CreatedAt       time.Time `json:"created_at"`
}

// ContactWithCompanies is a contact as the contact reads return it: the contact and its
// links to companies that are not being deleted, the effective primary first.
type ContactWithCompanies struct {
	*Contact
	Companies []ContactCompany `json:"companies"`
}

// CompanyContact is a contact linked to a company, as companies.contacts returns it.
type CompanyContact struct {
	ContactID       string    `json:"contact_id"`
	Email           string    `json:"email"`
	FirstName       *string   `json:"first_name,omitempty"`
	LastName        *string   `json:"last_name,omitempty"`
	Role            *string   `json:"role,omitempty"`
	IsPrimary       bool      `json:"is_primary"`
	PrimaryExplicit bool      `json:"primary_explicit"`
	Source          string    `json:"source"`
	CreatedAt       time.Time `json:"created_at"`
}

// Bounds of a companies.contacts page.
const (
	DefaultCompanyContactsLimit = 50
	MaxCompanyContactsLimit     = 1000
)

// CompanyContactsQuery pages the contacts of one company by contact id.
type CompanyContactsQuery struct {
	CompanyID string
	Cursor    string
	Limit     int
}

// Validate checks the company id, the cursor and the limit, and sets the default limit.
func (q *CompanyContactsQuery) Validate() error {
	q.CompanyID = strings.TrimSpace(q.CompanyID)
	if q.CompanyID == "" {
		return fmt.Errorf("company_id is required")
	}
	if q.Limit == 0 {
		q.Limit = DefaultCompanyContactsLimit
	}
	if q.Limit < 1 || q.Limit > MaxCompanyContactsLimit {
		return fmt.Errorf("limit must be between 1 and %d", MaxCompanyContactsLimit)
	}
	if q.Cursor != "" {
		if _, err := DecodeCompanyContactsCursor(q.Cursor); err != nil {
			return err
		}
	}
	return nil
}

// EncodeCompanyContactsCursor is the cursor of the page that follows the contact contactID.
func EncodeCompanyContactsCursor(contactID string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(contactID))
}

// DecodeCompanyContactsCursor reads a cursor EncodeCompanyContactsCursor wrote.
func DecodeCompanyContactsCursor(cursor string) (string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil || !IsContactID(string(raw)) {
		return "", ErrInvalidCompanyCursor
	}
	return string(raw), nil
}
