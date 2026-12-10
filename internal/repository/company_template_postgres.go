package repository

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/google/uuid"
	"github.com/lib/pq"

	"github.com/Notifuse/notifuse/internal/domain"
)

// templateCompaniesSQL reads, in one statement, the companies templates show for each
// contact: its links to companies that are not being deleted, ranked like the API ranks them
// (effective primary first, domain.EffectivePrimaryCompany), the first ten. The fixed and
// custom fields are projected for the primary only (rn = 1); numbers come as float8.
const templateCompaniesSQL = `WITH ranked AS (
	SELECT l.contact_id, l.company_id, l.role,
		ROW_NUMBER() OVER (PARTITION BY l.contact_id ORDER BY l.is_primary DESC, l.created_at, l.company_id) AS rn
	FROM contact_companies l
	JOIN companies c ON c.id = l.company_id AND c.deleting_at IS NULL
	WHERE l.contact_id = ANY($1::uuid[])
)
SELECT r.contact_id::text, c.id, c.external_id, c.name,
	(SELECT d.domain FROM company_domains d WHERE d.company_id = c.id AND d.is_primary),
	r.role,
	CASE WHEN r.rn = 1 THEN c.industry END,
	CASE WHEN r.rn = 1 THEN c.employee_count::float8 END,
	CASE WHEN r.rn = 1 THEN c.annual_revenue::float8 END,
	CASE WHEN r.rn = 1 THEN c.phone END,
	CASE WHEN r.rn = 1 THEN c.address_line_1 END,
	CASE WHEN r.rn = 1 THEN c.address_line_2 END,
	CASE WHEN r.rn = 1 THEN c.postcode END,
	CASE WHEN r.rn = 1 THEN c.city END,
	CASE WHEN r.rn = 1 THEN c.state END,
	CASE WHEN r.rn = 1 THEN c.country END,
	CASE WHEN r.rn = 1 THEN c.custom_string_1 END,
	CASE WHEN r.rn = 1 THEN c.custom_string_2 END,
	CASE WHEN r.rn = 1 THEN c.custom_string_3 END,
	CASE WHEN r.rn = 1 THEN c.custom_string_4 END,
	CASE WHEN r.rn = 1 THEN c.custom_string_5 END,
	CASE WHEN r.rn = 1 THEN c.custom_number_1::float8 END,
	CASE WHEN r.rn = 1 THEN c.custom_number_2::float8 END,
	CASE WHEN r.rn = 1 THEN c.custom_number_3::float8 END,
	CASE WHEN r.rn = 1 THEN c.custom_number_4::float8 END,
	CASE WHEN r.rn = 1 THEN c.custom_number_5::float8 END,
	CASE WHEN r.rn = 1 THEN c.custom_datetime_1 END,
	CASE WHEN r.rn = 1 THEN c.custom_datetime_2 END,
	CASE WHEN r.rn = 1 THEN c.custom_datetime_3 END,
	CASE WHEN r.rn = 1 THEN c.custom_datetime_4 END,
	CASE WHEN r.rn = 1 THEN c.custom_datetime_5 END
FROM ranked r
JOIN companies c ON c.id = r.company_id
WHERE r.rn <= 10
ORDER BY r.contact_id, r.rn`

type templateCompanyRepository struct {
	workspaceRepo domain.WorkspaceRepository
}

// NewTemplateCompanyRepository returns the PostgreSQL reader of the companies templates show.
func NewTemplateCompanyRepository(workspaceRepo domain.WorkspaceRepository) domain.TemplateCompanyReader {
	return &templateCompanyRepository{workspaceRepo: workspaceRepo}
}

var _ domain.TemplateCompanyReader = (*templateCompanyRepository)(nil)

// GetTemplateCompanies reads the companies of the given contacts. It locks and writes
// nothing; the caller bounds it through ctx. Ids that are not UUIDs are left out, since no
// contact has one.
func (r *templateCompanyRepository) GetTemplateCompanies(ctx context.Context, workspaceID string, contactIDs []string) (map[string][]domain.TemplateCompany, error) {
	out := map[string][]domain.TemplateCompany{}
	ids := make([]string, 0, len(contactIDs))
	for _, id := range contactIDs {
		if _, err := uuid.Parse(id); err == nil {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return out, nil
	}
	db, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to get workspace connection: %w", err)
	}
	rows, err := db.QueryContext(ctx, templateCompaniesSQL, pq.Array(ids))
	if err != nil {
		return nil, fmt.Errorf("failed to read the contacts' companies for templates: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var contactID string
		var c domain.TemplateCompany
		var externalID, primaryDomain, role sql.NullString
		var text [15]sql.NullString // industry, phone .. country, custom_string_1..5
		var numbers [7]sql.NullFloat64
		var dates [5]sql.NullTime
		if err := rows.Scan(&contactID, &c.ID, &externalID, &c.Name, &primaryDomain, &role,
			&text[0], &numbers[0], &numbers[1], &text[1], &text[2], &text[3], &text[4], &text[5], &text[6], &text[7],
			&text[8], &text[9], &text[10], &text[11], &text[12],
			&numbers[2], &numbers[3], &numbers[4], &numbers[5], &numbers[6],
			&dates[0], &dates[1], &dates[2], &dates[3], &dates[4]); err != nil {
			return nil, fmt.Errorf("failed to read a contact's company for templates: %w", err)
		}
		c.ExternalID = nullStringPtr(externalID)
		c.Domain = nullStringPtr(primaryDomain)
		c.Role = nullStringPtr(role)
		c.Industry = nullStringPtr(text[0])
		c.Phone = nullStringPtr(text[1])
		c.AddressLine1 = nullStringPtr(text[2])
		c.AddressLine2 = nullStringPtr(text[3])
		c.Postcode = nullStringPtr(text[4])
		c.City = nullStringPtr(text[5])
		c.State = nullStringPtr(text[6])
		c.Country = nullStringPtr(text[7])
		c.CustomString1 = nullStringPtr(text[8])
		c.CustomString2 = nullStringPtr(text[9])
		c.CustomString3 = nullStringPtr(text[10])
		c.CustomString4 = nullStringPtr(text[11])
		c.CustomString5 = nullStringPtr(text[12])
		c.EmployeeCount = nullFloat64Ptr(numbers[0])
		c.AnnualRevenue = nullFloat64Ptr(numbers[1])
		c.CustomNumber1 = nullFloat64Ptr(numbers[2])
		c.CustomNumber2 = nullFloat64Ptr(numbers[3])
		c.CustomNumber3 = nullFloat64Ptr(numbers[4])
		c.CustomNumber4 = nullFloat64Ptr(numbers[5])
		c.CustomNumber5 = nullFloat64Ptr(numbers[6])
		c.CustomDatetime1 = nullTime(dates[0])
		c.CustomDatetime2 = nullTime(dates[1])
		c.CustomDatetime3 = nullTime(dates[2])
		c.CustomDatetime4 = nullTime(dates[3])
		c.CustomDatetime5 = nullTime(dates[4])
		out[contactID] = append(out[contactID], c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to read the contacts' companies for templates: %w", err)
	}
	return out, nil
}

func nullFloat64Ptr(v sql.NullFloat64) *float64 {
	if !v.Valid {
		return nil
	}
	f := v.Float64
	return &f
}
