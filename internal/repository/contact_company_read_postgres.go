package repository

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/lib/pq"

	"github.com/Notifuse/notifuse/internal/domain"
)

// contactCompaniesSQL reads the links of the given contacts to companies that are not being
// deleted, each contact's effective primary first: its explicit primary among these links,
// else its oldest one, ties broken by company id (domain.EffectivePrimaryCompany).
const contactCompaniesSQL = `SELECT l.contact_id::text, c.id, c.external_id, c.name,
		(SELECT d.domain FROM company_domains d WHERE d.company_id = c.id AND d.is_primary),
		l.role, l.is_primary, l.source, l.created_at
	FROM contact_companies l
	JOIN companies c ON c.id = l.company_id AND c.deleting_at IS NULL
	WHERE l.contact_id = ANY($1::uuid[])
	ORDER BY l.contact_id, l.is_primary DESC, l.created_at, l.company_id`

func (r *contactCompanyRepository) ListContactCompanies(ctx context.Context, workspaceID string, contactIDs []string) (map[string][]domain.ContactCompany, error) {
	out := map[string][]domain.ContactCompany{}
	if len(contactIDs) == 0 {
		return out, nil
	}
	db, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to get workspace connection: %w", err)
	}
	rows, err := db.QueryContext(ctx, contactCompaniesSQL, pq.Array(contactIDs))
	if err != nil {
		return nil, fmt.Errorf("failed to read the contacts' companies: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var contactID string
		var c domain.ContactCompany
		var externalID, primaryDomain, role sql.NullString
		if err := rows.Scan(&contactID, &c.CompanyID, &externalID, &c.Name, &primaryDomain, &role, &c.PrimaryExplicit, &c.Source, &c.CreatedAt); err != nil {
			return nil, fmt.Errorf("failed to read a contact's company: %w", err)
		}
		c.ExternalID = nullStringPtr(externalID)
		c.Domain = nullStringPtr(primaryDomain)
		c.Role = nullStringPtr(role)
		// Rows come effective primary first for each contact.
		c.IsPrimary = len(out[contactID]) == 0
		out[contactID] = append(out[contactID], c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to read the contacts' companies: %w", err)
	}
	return out, nil
}

// companyContactsSQL reads a page of the contacts linked to a company that is not being
// deleted, by contact id, with whether the company is each one's effective primary.
const companyContactsSQL = `SELECT ct.id::text, ct.email, ct.first_name, ct.last_name, l.role, l.is_primary,
		l.company_id = (
			SELECT p.company_id FROM contact_companies p JOIN companies pc ON pc.id = p.company_id AND pc.deleting_at IS NULL
			WHERE p.contact_id = l.contact_id
			ORDER BY p.is_primary DESC, p.created_at, p.company_id LIMIT 1),
		l.source, l.created_at
	FROM contact_companies l
	JOIN companies c ON c.id = l.company_id AND c.deleting_at IS NULL
	JOIN contacts ct ON ct.id = l.contact_id
	WHERE l.company_id = $1 %s
	ORDER BY l.contact_id
	LIMIT $2`

// companyContactsAfterSQL bounds the page past the cursor: a plain lower bound, which stays
// an index bound under a generic plan.
const companyContactsAfterSQL = `AND l.contact_id > $3::uuid`

func (r *contactCompanyRepository) ListCompanyContacts(ctx context.Context, workspaceID string, query domain.CompanyContactsQuery) ([]domain.CompanyContact, string, error) {
	var after interface{}
	if query.Cursor != "" {
		id, err := domain.DecodeCompanyContactsCursor(query.Cursor)
		if err != nil {
			return nil, "", err
		}
		after = id
	}
	limit := query.Limit
	if limit <= 0 {
		limit = domain.DefaultCompanyContactsLimit
	}
	db, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return nil, "", fmt.Errorf("failed to get workspace connection: %w", err)
	}
	statement, args := fmt.Sprintf(companyContactsSQL, ""), []interface{}{query.CompanyID, limit + 1}
	if after != nil {
		statement, args = fmt.Sprintf(companyContactsSQL, companyContactsAfterSQL), append(args, after)
	}
	rows, err := db.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, "", fmt.Errorf("failed to read the company's contacts: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []domain.CompanyContact{}
	for rows.Next() {
		var c domain.CompanyContact
		var first, last, role sql.NullString
		var isPrimary sql.NullBool
		if err := rows.Scan(&c.ContactID, &c.Email, &first, &last, &role, &c.PrimaryExplicit, &isPrimary, &c.Source, &c.CreatedAt); err != nil {
			return nil, "", fmt.Errorf("failed to read a company's contact: %w", err)
		}
		c.FirstName, c.LastName, c.Role = nullStringPtr(first), nullStringPtr(last), nullStringPtr(role)
		c.IsPrimary = isPrimary.Valid && isPrimary.Bool
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, "", fmt.Errorf("failed to read the company's contacts: %w", err)
	}
	next := ""
	if len(out) > limit {
		out = out[:limit]
		next = domain.EncodeCompanyContactsCursor(out[len(out)-1].ContactID)
	}
	return out, next, nil
}

func nullStringPtr(s sql.NullString) *string {
	if !s.Valid {
		return nil
	}
	v := s.String
	return &v
}
