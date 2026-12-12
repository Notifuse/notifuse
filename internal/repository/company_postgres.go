package repository

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/lib/pq"

	"github.com/Notifuse/notifuse/internal/domain"
)

// companyUpsertAttempts is how many times UpsertCompany resolves and writes before it gives
// up: a revalidation that sees another owner, a domain taken between the resolution and its
// insert, an external_id taken by a concurrent creation, or a deadlock start it again.
const companyUpsertAttempts = 3

var errCompanyUpsertRetry = errors.New("company changed during the upsert")

type companyRepository struct {
	workspaceRepo domain.WorkspaceRepository
}

// NewCompanyRepository returns the PostgreSQL company repository.
func NewCompanyRepository(workspaceRepo domain.WorkspaceRepository) domain.CompanyRepository {
	return &companyRepository{workspaceRepo: workspaceRepo}
}

var _ domain.CompanyRepository = (*companyRepository)(nil)

// companyField is a business column of companies and the Company field that holds it.
type companyField struct {
	column string
	field  func(c *domain.Company) any // address of the field: **domain.NullableX
}

// companyFields are the business columns besides id and name. A change to any of them is a
// change a segment condition can see, and moves the segment refresh revision.
var companyFields = func() []companyField {
	fields := []companyField{
		{"external_id", func(c *domain.Company) any { return &c.ExternalID }},
		{"industry", func(c *domain.Company) any { return &c.Industry }},
		{"employee_count", func(c *domain.Company) any { return &c.EmployeeCount }},
		{"annual_revenue", func(c *domain.Company) any { return &c.AnnualRevenue }},
		{"phone", func(c *domain.Company) any { return &c.Phone }},
		{"address_line_1", func(c *domain.Company) any { return &c.AddressLine1 }},
		{"address_line_2", func(c *domain.Company) any { return &c.AddressLine2 }},
		{"postcode", func(c *domain.Company) any { return &c.Postcode }},
		{"city", func(c *domain.Company) any { return &c.City }},
		{"state", func(c *domain.Company) any { return &c.State }},
		{"country", func(c *domain.Company) any { return &c.Country }},
		{"custom_string_1", func(c *domain.Company) any { return &c.CustomString1 }},
		{"custom_string_2", func(c *domain.Company) any { return &c.CustomString2 }},
		{"custom_string_3", func(c *domain.Company) any { return &c.CustomString3 }},
		{"custom_string_4", func(c *domain.Company) any { return &c.CustomString4 }},
		{"custom_string_5", func(c *domain.Company) any { return &c.CustomString5 }},
		{"custom_number_1", func(c *domain.Company) any { return &c.CustomNumber1 }},
		{"custom_number_2", func(c *domain.Company) any { return &c.CustomNumber2 }},
		{"custom_number_3", func(c *domain.Company) any { return &c.CustomNumber3 }},
		{"custom_number_4", func(c *domain.Company) any { return &c.CustomNumber4 }},
		{"custom_number_5", func(c *domain.Company) any { return &c.CustomNumber5 }},
		{"custom_datetime_1", func(c *domain.Company) any { return &c.CustomDatetime1 }},
		{"custom_datetime_2", func(c *domain.Company) any { return &c.CustomDatetime2 }},
		{"custom_datetime_3", func(c *domain.Company) any { return &c.CustomDatetime3 }},
		{"custom_datetime_4", func(c *domain.Company) any { return &c.CustomDatetime4 }},
		{"custom_datetime_5", func(c *domain.Company) any { return &c.CustomDatetime5 }},
		{"custom_json_1", func(c *domain.Company) any { return &c.CustomJSON1 }},
		{"custom_json_2", func(c *domain.Company) any { return &c.CustomJSON2 }},
		{"custom_json_3", func(c *domain.Company) any { return &c.CustomJSON3 }},
		{"custom_json_4", func(c *domain.Company) any { return &c.CustomJSON4 }},
		{"custom_json_5", func(c *domain.Company) any { return &c.CustomJSON5 }},
	}
	return fields
}()

// companySelectColumns is the column list companies are read with, prefixed by alias c. The
// domains come in the same statement as the row, so one snapshot: a read never returns the name
// of one version with the domains of another.
var companySelectColumns = func() string {
	cols := []string{"c.id", "c.name"}
	for _, f := range companyFields {
		cols = append(cols, "c."+f.column)
	}
	return strings.Join(append(cols, "c.created_at", "c.updated_at",
		`ARRAY(SELECT d.domain FROM company_domains d WHERE d.company_id = c.id ORDER BY d.is_primary DESC, d.domain)`,
		`(SELECT d.domain FROM company_domains d WHERE d.company_id = c.id AND d.is_primary)`), ", ")
}()

// companyRow scans a row of companySelectColumns into a Company.
type companyRow struct {
	c       *domain.Company
	domains pq.StringArray
	primary sql.NullString
}

func newCompanyRow(c *domain.Company) *companyRow { return &companyRow{c: c} }

func (r *companyRow) targets() []any {
	targets := []any{&r.c.ID, &r.c.Name}
	for _, f := range companyFields {
		targets = append(targets, f.field(r.c))
	}
	return append(targets, &r.c.CreatedAt, &r.c.UpdatedAt, &r.domains, &r.primary)
}

// finish sets the domains read with the row: none leaves Domains nil.
func (r *companyRow) finish() {
	if len(r.domains) > 0 {
		r.c.Domains = []string(r.domains)
	}
	r.c.PrimaryDomain = r.primary.String
}

// fieldValue is the value a Company field writes: nil when the field is absent (not given)
// as well as when it is null; given tells the two apart.
func fieldValue(fieldAddr any) (value driver.Value, given bool, err error) {
	v := reflect.ValueOf(fieldAddr).Elem()
	if v.IsNil() {
		return nil, false, nil
	}
	valuer, ok := v.Interface().(driver.Valuer)
	if !ok {
		return nil, false, fmt.Errorf("company field %T is not a driver.Valuer", v.Interface())
	}
	value, err = valuer.Value()
	return value, true, err
}

// sameValue compares two values as PostgreSQL stores them.
func sameValue(a, b driver.Value) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	switch av := a.(type) {
	case time.Time:
		bv, ok := b.(time.Time)
		return ok && av.Equal(bv)
	case []byte:
		bv, ok := b.([]byte)
		if !ok {
			return false
		}
		var ad, bd any
		if json.Unmarshal(av, &ad) == nil && json.Unmarshal(bv, &bd) == nil {
			return reflect.DeepEqual(ad, bd)
		}
		return string(av) == string(bv)
	}
	return reflect.DeepEqual(a, b)
}

// companyResolveSQL reads, in one statement and so from one snapshot, the company each
// identifier designates and the current owner of each requested domain. Domains belong only
// to companies that are not being deleted: the deletion mark removes them.
const companyResolveSQL = `SELECT
	(SELECT c.id FROM companies c WHERE c.id = $1::text),
	COALESCE((SELECT c.deleting_at IS NOT NULL FROM companies c WHERE c.id = $1::text), false),
	(SELECT c.id FROM companies c WHERE c.external_id = $2::text AND c.deleting_at IS NULL),
	(SELECT d.company_id FROM company_domains d WHERE d.domain = $3::text),
	COALESCE((SELECT json_object_agg(d.domain, d.company_id) FROM company_domains d WHERE d.domain = ANY($4::text[])), '{}'::json)::text`

type companyResolution struct {
	byID, byExternalID, byDomain string
	idDeleting                   bool
	owners                       map[string]string
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func resolveCompany(ctx context.Context, tx *sql.Tx, c *domain.Company) (companyResolution, error) {
	var r companyResolution
	var byID, byExternalID, byDomain sql.NullString
	var owners string
	externalID := ""
	if c.ExternalID != nil && !c.ExternalID.IsNull {
		externalID = c.ExternalID.String
	}
	firstDomain := ""
	if len(c.Domains) > 0 {
		firstDomain = c.Domains[0]
	}
	domains := c.Domains
	if domains == nil {
		domains = []string{}
	}
	err := tx.QueryRowContext(ctx, companyResolveSQL, nullIfEmpty(c.ID), nullIfEmpty(externalID), nullIfEmpty(firstDomain), pq.Array(domains)).
		Scan(&byID, &r.idDeleting, &byExternalID, &byDomain, &owners)
	if err != nil {
		return r, err
	}
	r.byID, r.byExternalID, r.byDomain = byID.String, byExternalID.String, byDomain.String
	if err := json.Unmarshal([]byte(owners), &r.owners); err != nil {
		return r, fmt.Errorf("failed to read domain owners: %w", err)
	}
	return r, nil
}

func sameResolution(a, b companyResolution) bool {
	return a.byID == b.byID && a.idDeleting == b.idDeleting && a.byExternalID == b.byExternalID &&
		a.byDomain == b.byDomain && reflect.DeepEqual(a.owners, b.owners)
}

// target returns the company the request designates ("" for a creation) or a business error.
// With options.CreateOnly, a company designated is refused, after an identity conflict and
// before a domain of another company.
func (r companyResolution) target(c *domain.Company, options domain.UpsertCompanyOptions) (string, error) {
	if c.ID != "" && (r.byID == "" || r.idDeleting) {
		return "", domain.ErrCompanyNotFound
	}
	target := ""
	for _, candidate := range []string{r.byID, r.byExternalID, r.byDomain} {
		if candidate == "" {
			continue
		}
		if target != "" && candidate != target {
			return "", domain.ErrCompanyIdentityConflict
		}
		target = candidate
	}
	if options.CreateOnly && target != "" {
		return "", &domain.ErrCompanyAlreadyExists{CompanyID: target}
	}
	for _, d := range c.Domains {
		if owner, ok := r.owners[d]; ok && owner != target {
			return "", &domain.ErrCompanyDomainTaken{Domain: d, CompanyID: owner}
		}
	}
	return target, nil
}

func (r *companyRepository) UpsertCompany(ctx context.Context, workspaceID string, company *domain.Company, options domain.UpsertCompanyOptions) (*domain.Company, bool, error) {
	if err := company.Validate(); err != nil {
		return nil, false, err
	}
	db, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return nil, false, fmt.Errorf("failed to get workspace connection: %w", err)
	}
	for attempt := 0; attempt < companyUpsertAttempts; attempt++ {
		result, created, err := r.upsertCompanyOnce(ctx, db, company, options)
		if !errors.Is(err, errCompanyUpsertRetry) {
			return result, created, err
		}
	}
	return nil, false, domain.ErrCompanyConflict
}

// retryable turns the errors a concurrent writer causes into a retry.
func companyRetryable(err error) error {
	var pqErr *pq.Error
	if errors.As(err, &pqErr) && (pqErr.Code == "40P01" || (pqErr.Code == "23505" && pqErr.Constraint == "idx_companies_external_id")) {
		return errCompanyUpsertRetry
	}
	return err
}

func (r *companyRepository) upsertCompanyOnce(ctx context.Context, db *sql.DB, c *domain.Company, options domain.UpsertCompanyOptions) (result *domain.Company, created bool, err error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, fmt.Errorf("failed to begin the company upsert: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	resolution, err := resolveCompany(ctx, tx, c)
	if err != nil {
		return nil, false, companyRetryable(fmt.Errorf("failed to resolve the company: %w", err))
	}
	target, err := resolution.target(c, options)
	if err != nil {
		return nil, false, err
	}
	firstDomain := ""
	if len(c.Domains) > 0 {
		firstDomain = c.Domains[0]
	}
	companyUpsertAfterResolve(ctx, firstDomain)

	if target == "" {
		result, err = r.createCompany(ctx, tx, c)
		created = true
	} else {
		result, err = r.updateCompany(ctx, tx, c, target, resolution)
	}
	if err != nil {
		return nil, false, companyRetryable(err)
	}
	if err := tx.Commit(); err != nil {
		return nil, false, companyRetryable(fmt.Errorf("failed to commit the company: %w", err))
	}
	return result, created, nil
}

func (r *companyRepository) createCompany(ctx context.Context, tx *sql.Tx, c *domain.Company) (*domain.Company, error) {
	if err := c.RequireName(); err != nil {
		return nil, err
	}
	primary := domain.FinalPrimaryDomain(nil, "", c.Domains, c.PrimaryDomain)
	if c.PrimaryDomain != "" && primary != c.PrimaryDomain {
		return nil, domain.ErrPrimaryDomainNotOwned
	}
	id := domain.NewCompanyID()
	columns := []string{"id", "name"}
	args := []any{id, c.Name}
	for _, f := range companyFields {
		value, given, err := fieldValue(f.field(c))
		if err != nil {
			return nil, err
		}
		if given {
			columns = append(columns, f.column)
			args = append(args, value)
		}
	}
	placeholders := make([]string, len(args))
	for i := range args {
		placeholders[i] = fmt.Sprintf("$%d", i+1)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO companies (`+strings.Join(columns, ", ")+`) VALUES (`+strings.Join(placeholders, ", ")+`)`, args...); err != nil {
		return nil, fmt.Errorf("failed to create the company: %w", err)
	}
	add, _ := domain.PlanCompanyDomains(nil, c.Domains)
	if err := insertCompanyDomains(ctx, tx, id, add); err != nil {
		return nil, err
	}
	if primary != "" {
		if _, err := tx.ExecContext(ctx, `UPDATE company_domains SET is_primary = true WHERE domain = $1 AND company_id = $2`, primary, id); err != nil {
			return nil, fmt.Errorf("failed to set the primary domain: %w", err)
		}
	}
	return getCompanyTx(ctx, tx, domain.CompanyLookup{ID: id})
}

// insertCompanyDomains inserts domains, already in domain order, as secondary domains. A domain
// another company took since the resolution is missing from RETURNING: the upsert starts again.
func insertCompanyDomains(ctx context.Context, tx *sql.Tx, companyID string, domains []string) error {
	if len(domains) == 0 {
		return nil
	}
	rows, err := tx.QueryContext(ctx, `INSERT INTO company_domains (domain, company_id, is_primary)
		SELECT d, $2, false FROM unnest($1::text[]) AS d ORDER BY d
		ON CONFLICT (domain) DO NOTHING RETURNING domain`, pq.Array(domains), companyID)
	if err != nil {
		return fmt.Errorf("failed to add the company's domains: %w", err)
	}
	inserted := 0
	for rows.Next() {
		inserted++
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("failed to add the company's domains: %w", err)
	}
	if inserted != len(domains) {
		return errCompanyUpsertRetry
	}
	return nil
}

func (r *companyRepository) updateCompany(ctx context.Context, tx *sql.Tx, c *domain.Company, target string, resolution companyResolution) (*domain.Company, error) {
	// FOR NO KEY UPDATE on the target alone: link writers hold it in KEY SHARE and go on.
	var deleting bool
	if err := tx.QueryRowContext(ctx, `SELECT deleting_at IS NOT NULL FROM companies WHERE id = $1 FOR NO KEY UPDATE`, target).Scan(&deleting); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, errCompanyUpsertRetry
		}
		return nil, fmt.Errorf("failed to lock the company: %w", err)
	}
	again, err := resolveCompany(ctx, tx, c)
	if err != nil {
		return nil, fmt.Errorf("failed to revalidate the company: %w", err)
	}
	if deleting || !sameResolution(resolution, again) {
		return nil, errCompanyUpsertRetry
	}
	stored, err := getCompanyTx(ctx, tx, domain.CompanyLookup{ID: target})
	if err != nil {
		return nil, err
	}
	currentPrimary := stored.PrimaryDomain
	current := append([]string(nil), stored.Domains...)
	add, remove := domain.PlanCompanyDomains(current, c.Domains)
	primary := domain.FinalPrimaryDomain(current, currentPrimary, c.Domains, c.PrimaryDomain)
	if c.PrimaryDomain != "" && primary != c.PrimaryDomain {
		return nil, domain.ErrPrimaryDomainNotOwned
	}

	var sets []string
	var args []any
	if c.Name != "" && c.Name != stored.Name {
		args = append(args, c.Name)
		sets = append(sets, fmt.Sprintf("name = $%d", len(args)))
	}
	for _, f := range companyFields {
		value, given, err := fieldValue(f.field(c))
		if err != nil {
			return nil, err
		}
		if !given {
			continue
		}
		storedValue, _, err := fieldValue(f.field(stored))
		if err != nil {
			return nil, err
		}
		if sameValue(value, storedValue) {
			continue
		}
		args = append(args, value)
		sets = append(sets, fmt.Sprintf("%s = $%d", f.column, len(args)))
	}
	domainsChange := len(add) > 0 || len(remove) > 0
	if len(sets) == 0 && !domainsChange && primary == currentPrimary {
		return stored, nil
	}
	if len(sets) > 0 {
		sets = append(sets, "updated_at = CURRENT_TIMESTAMP")
	}
	if len(sets) > 0 || domainsChange {
		sets = append(sets, "segment_refresh_revision = segment_refresh_revision + 1", "db_updated_at = CURRENT_TIMESTAMP")
		args = append(args, target)
		if _, err := tx.ExecContext(ctx, `UPDATE companies SET `+strings.Join(sets, ", ")+fmt.Sprintf(` WHERE id = $%d`, len(args)), args...); err != nil {
			return nil, fmt.Errorf("failed to update the company: %w", err)
		}
	}

	if len(remove) > 0 {
		// DELETE has no ORDER BY: lock in domain order first.
		if _, err := tx.ExecContext(ctx, `SELECT domain FROM company_domains WHERE company_id = $1 AND domain = ANY($2::text[]) ORDER BY domain FOR UPDATE`, target, pq.Array(remove)); err != nil {
			return nil, fmt.Errorf("failed to lock the removed domains: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM company_domains WHERE company_id = $1 AND domain = ANY($2::text[])`, target, pq.Array(remove)); err != nil {
			return nil, fmt.Errorf("failed to remove domains: %w", err)
		}
	}
	primaryChanges := primary != currentPrimary
	if primaryChanges && currentPrimary != "" && !containsDomain(remove, currentPrimary) {
		if _, err := tx.ExecContext(ctx, `UPDATE company_domains SET is_primary = false WHERE domain = $1 AND company_id = $2`, currentPrimary, target); err != nil {
			return nil, fmt.Errorf("failed to demote the primary domain: %w", err)
		}
	}
	if err := insertCompanyDomains(ctx, tx, target, add); err != nil {
		return nil, err
	}
	if primaryChanges && primary != "" {
		if _, err := tx.ExecContext(ctx, `UPDATE company_domains SET is_primary = true WHERE domain = $1 AND company_id = $2`, primary, target); err != nil {
			return nil, fmt.Errorf("failed to set the primary domain: %w", err)
		}
	}
	return getCompanyTx(ctx, tx, domain.CompanyLookup{ID: target})
}

func containsDomain(list []string, d string) bool {
	for _, v := range list {
		if v == d {
			return true
		}
	}
	return false
}

type queryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func getCompanyTx(ctx context.Context, q queryer, lookup domain.CompanyLookup) (*domain.Company, error) {
	var where string
	var arg any
	switch {
	case lookup.ID != "":
		where, arg = "c.id = $1", lookup.ID
	case lookup.ExternalID != "":
		where, arg = "c.external_id = $1", lookup.ExternalID
	case lookup.Domain != "":
		d, err := domain.NormalizeCompanyDomain(lookup.Domain)
		if err != nil {
			return nil, domain.ErrCompanyNotFound
		}
		where, arg = "c.id = (SELECT company_id FROM company_domains WHERE domain = $1)", d
	default:
		return nil, domain.ErrCompanyNotFound
	}
	c := &domain.Company{}
	row := newCompanyRow(c)
	err := q.QueryRowContext(ctx, `SELECT `+companySelectColumns+` FROM companies c WHERE `+where+` AND c.deleting_at IS NULL`, arg).Scan(row.targets()...)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrCompanyNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("failed to read the company: %w", err)
	}
	companyReadAfterRows(ctx)
	row.finish()
	return c, nil
}

func (r *companyRepository) GetCompany(ctx context.Context, workspaceID string, lookup domain.CompanyLookup) (*domain.Company, error) {
	db, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to get workspace connection: %w", err)
	}
	return getCompanyTx(ctx, db, lookup)
}

func (r *companyRepository) FindVisibleCompanyDomains(ctx context.Context, workspaceID string, domains []string) (map[string]bool, error) {
	found := map[string]bool{}
	if len(domains) == 0 {
		return found, nil
	}
	db, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to get workspace connection: %w", err)
	}
	rows, err := db.QueryContext(ctx, `SELECT d.domain FROM company_domains d JOIN companies c ON c.id = d.company_id
		WHERE c.deleting_at IS NULL AND d.domain = ANY($1::text[])`, pq.Array(domains))
	if err != nil {
		return nil, fmt.Errorf("failed to read company domains: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			return nil, err
		}
		found[d] = true
	}
	return found, rows.Err()
}
