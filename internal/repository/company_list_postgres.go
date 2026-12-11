package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/lib/pq"

	"github.com/Notifuse/notifuse/internal/domain"
)

// likePattern is a pattern ILIKE matches s anywhere with, its wildcards escaped.
func likePattern(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + r.Replace(s) + "%"
}

func (r *companyRepository) ListCompanies(ctx context.Context, workspaceID string, q domain.CompanyListQuery) ([]*domain.Company, string, *int, error) {
	db, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return nil, "", nil, fmt.Errorf("failed to get workspace connection: %w", err)
	}
	where := []string{"c.deleting_at IS NULL"}
	var args []any
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	if q.Search != "" {
		p := arg(likePattern(q.Search))
		where = append(where, `(c.name ILIKE `+p+` ESCAPE '\' OR c.external_id ILIKE `+p+` ESCAPE '\'
			OR EXISTS (SELECT 1 FROM company_domains d WHERE d.company_id = c.id AND d.domain ILIKE `+p+` ESCAPE '\'))`)
	}
	if q.Domain != "" {
		where = append(where, "c.id = (SELECT company_id FROM company_domains WHERE domain = "+arg(q.Domain)+")")
	}
	if q.ExternalID != "" {
		where = append(where, "c.external_id = "+arg(q.ExternalID))
	}
	// The total is counted in the same statement, so under the same snapshot as the page,
	// and only on the first page: the cursor is not one of its filters.
	withTotal := q.WithTotal && q.Cursor == ""
	columns := companySelectColumns
	if withTotal {
		columns += `, (SELECT count(*) FROM companies c WHERE ` + strings.Join(where, " AND ") + `) AS total`
	}
	if q.Cursor != "" {
		at, id, err := domain.DecodeCompanyCursor(q.Cursor)
		if err != nil {
			return nil, "", nil, err
		}
		where = append(where, "(c.created_at, c.id) < ("+arg(at)+"::timestamptz, "+arg(id)+")")
	}
	limit := q.Limit
	if limit <= 0 {
		limit = domain.DefaultCompanyListLimit
	}
	query := `SELECT ` + columns + ` FROM companies c WHERE ` + strings.Join(where, " AND ") +
		` ORDER BY c.created_at DESC, c.id DESC LIMIT ` + arg(limit+1)

	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, "", nil, fmt.Errorf("failed to list companies: %w", err)
	}
	var companies []*domain.Company
	var count int64
	for rows.Next() {
		c := &domain.Company{}
		targets := companyScanTargets(c)
		if withTotal {
			targets = append(targets, &count)
		}
		if err := rows.Scan(targets...); err != nil {
			_ = rows.Close()
			return nil, "", nil, fmt.Errorf("failed to read a company: %w", err)
		}
		companies = append(companies, c)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return nil, "", nil, fmt.Errorf("failed to list companies: %w", err)
	}
	// An empty first page has no row to carry the count, and no company matches.
	var total *int
	if withTotal {
		n := int(count)
		total = &n
	}

	next := ""
	if len(companies) > limit {
		companies = companies[:limit]
		last := companies[limit-1]
		next = domain.EncodeCompanyCursor(last.CreatedAt, last.ID)
	}
	if len(companies) == 0 {
		return []*domain.Company{}, "", total, nil
	}

	ids := make([]string, len(companies))
	byID := make(map[string]*domain.Company, len(companies))
	for i, c := range companies {
		ids[i] = c.ID
		byID[c.ID] = c
	}
	if err := readCompanyDomains(ctx, db, ids, byID); err != nil {
		return nil, "", nil, err
	}
	if q.WithStats {
		stats, err := companyStats(ctx, db, ids)
		if err != nil {
			return nil, "", nil, err
		}
		for _, c := range companies {
			s := stats[c.ID]
			c.Stats = &s
		}
	}
	return companies, next, total, nil
}

// readCompanyDomains fills the domains of the companies, the primary one first.
func readCompanyDomains(ctx context.Context, q queryer, ids []string, byID map[string]*domain.Company) error {
	rows, err := q.QueryContext(ctx, `SELECT company_id, domain, is_primary FROM company_domains
		WHERE company_id = ANY($1::text[]) ORDER BY company_id, is_primary DESC, domain`, pq.Array(ids))
	if err != nil {
		return fmt.Errorf("failed to read the companies' domains: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id, d string
		var primary bool
		if err := rows.Scan(&id, &d, &primary); err != nil {
			return err
		}
		c := byID[id]
		c.Domains = append(c.Domains, d)
		if primary {
			c.PrimaryDomain = d
		}
	}
	return rows.Err()
}

// companyStatsSQL counts, for each company, its linked contacts and those whose effective
// primary it is: the contact's explicit primary among its visible links, else its oldest
// visible link, ties broken by company id (domain.EffectivePrimaryCompany).
const companyStatsSQL = `SELECT l.company_id, count(*),
		count(*) FILTER (WHERE l.company_id = (
			SELECT p.company_id FROM contact_companies p JOIN companies pc ON pc.id = p.company_id AND pc.deleting_at IS NULL
			WHERE p.contact_id = l.contact_id
			ORDER BY p.is_primary DESC, p.created_at, p.company_id LIMIT 1)),
		max(l.created_at)
	FROM contact_companies l
	WHERE l.company_id = ANY($1::text[])
	GROUP BY l.company_id`

func companyStats(ctx context.Context, q queryer, ids []string) (map[string]domain.CompanyStats, error) {
	out := make(map[string]domain.CompanyStats, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := q.QueryContext(ctx, companyStatsSQL, pq.Array(ids))
	if err != nil {
		return nil, fmt.Errorf("failed to count the companies' contacts: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id string
		var s domain.CompanyStats
		var last sql.NullTime
		if err := rows.Scan(&id, &s.ContactCount, &s.PrimaryContactCount, &last); err != nil {
			return nil, err
		}
		if last.Valid {
			t := last.Time
			s.LastLinkedAt = &t
		}
		out[id] = s
	}
	return out, rows.Err()
}

func (r *companyRepository) CompanyStats(ctx context.Context, workspaceID string, companyIDs []string) (map[string]domain.CompanyStats, error) {
	db, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to get workspace connection: %w", err)
	}
	return companyStats(ctx, db, companyIDs)
}

// MarkCompanyDeleting takes the company's row FOR UPDATE, which waits for the link writers
// that hold it FOR KEY SHARE and makes the next ones wait, then sets deleting_at (the
// companies trigger sends company.deleted) and removes its domains, in one transaction. An
// UPDATE alone would take FOR NO KEY UPDATE, which a link writer's FOR KEY SHARE does not
// wait for.
func (r *companyRepository) MarkCompanyDeleting(ctx context.Context, workspaceID, companyID string) (bool, error) {
	db, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return false, fmt.Errorf("failed to get workspace connection: %w", err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("failed to begin the deletion: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var deletingAt sql.NullTime
	err = tx.QueryRowContext(ctx, `SELECT deleting_at FROM companies WHERE id = $1 FOR UPDATE`, companyID).Scan(&deletingAt)
	if errors.Is(err, sql.ErrNoRows) {
		return false, domain.ErrCompanyNotFound
	}
	if err != nil {
		return false, fmt.Errorf("failed to lock the company: %w", err)
	}
	if deletingAt.Valid {
		return true, nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE companies SET deleting_at = now(), db_updated_at = now() WHERE id = $1`, companyID); err != nil {
		return false, fmt.Errorf("failed to mark the company: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM company_domains WHERE company_id = $1`, companyID); err != nil {
		return false, fmt.Errorf("failed to remove the company's domains: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("failed to mark the company: %w", err)
	}
	return false, nil
}
