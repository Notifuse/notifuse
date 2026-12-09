package schema

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func companiesStatement(t *testing.T, prefix string) string {
	t.Helper()
	var found []string
	for _, stmt := range CompaniesTableDefinitions() {
		if strings.HasPrefix(strings.TrimSpace(stmt), prefix) {
			found = append(found, stmt)
		}
	}
	require.Len(t, found, 1, "exactly one statement starting with %q", prefix)
	return found[0]
}

func TestCompaniesTableDefinitions_Idempotent(t *testing.T) {
	for _, stmt := range CompaniesTableDefinitions() {
		idempotent := strings.Contains(stmt, "IF NOT EXISTS")
		assert.True(t, idempotent, "every statement must be safe to run again: %s", stmt)
	}
}

func TestCompaniesTableDefinitions_TablesCarryNoInlineConstraints(t *testing.T) {
	// New tables add their foreign keys through guarded DO blocks, never inline, so that a
	// rerun on a database that already has the table adds a missing key.
	for _, prefix := range []string{
		"CREATE TABLE IF NOT EXISTS companies (",
		"CREATE TABLE IF NOT EXISTS company_domains (",
		"CREATE TABLE IF NOT EXISTS contact_companies (",
	} {
		stmt := companiesStatement(t, prefix)
		assert.NotContains(t, stmt, "REFERENCES", prefix)
		assert.NotContains(t, stmt, "CHECK", prefix)
	}
}

func TestCompaniesTableDefinitions_Companies(t *testing.T) {
	stmt := companiesStatement(t, "CREATE TABLE IF NOT EXISTS companies (")
	for _, column := range []string{
		"id VARCHAR(32) PRIMARY KEY",
		"external_id VARCHAR(255)",
		"name VARCHAR(255) NOT NULL",
		"industry VARCHAR(100)",
		"employee_count INTEGER",
		"annual_revenue DECIMAL",
		"phone VARCHAR(50)",
		"address_line_1 VARCHAR(255)",
		"address_line_2 VARCHAR(255)",
		"postcode VARCHAR(20)",
		"city VARCHAR(100)",
		"state VARCHAR(100)",
		"country VARCHAR(100)",
		"segment_refresh_revision BIGINT NOT NULL DEFAULT 0",
		"segment_swept_revision BIGINT NOT NULL DEFAULT 0",
		"segment_refresh_cursor UUID",
		"deleting_at TIMESTAMPTZ",
		"created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP",
		"updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP",
		"db_created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP",
		"db_updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP",
	} {
		assert.Contains(t, stmt, column)
	}
	for i := 1; i <= 5; i++ {
		n := string(rune('0' + i))
		assert.Contains(t, stmt, "custom_string_"+n+" VARCHAR(255)")
		assert.Contains(t, stmt, "custom_number_"+n+" DECIMAL")
		assert.Contains(t, stmt, "custom_datetime_"+n+" TIMESTAMPTZ")
		assert.Contains(t, stmt, "custom_json_"+n+" JSONB")
	}
	assert.NotContains(t, stmt, "segment_refresh_requested_at", "replaced by a revision: two equal timestamps cannot be told apart")
}

func TestCompaniesTableDefinitions_CompanyIndexes(t *testing.T) {
	external := companiesStatement(t, "CREATE UNIQUE INDEX IF NOT EXISTS idx_companies_external_id")
	assert.Contains(t, external, "ON companies(external_id) WHERE external_id IS NOT NULL AND deleting_at IS NULL",
		"a company being deleted frees its external_id at once")
	assert.Contains(t, companiesStatement(t, "CREATE INDEX IF NOT EXISTS idx_companies_created_at_id"), "ON companies(created_at DESC, id DESC)")
	assert.Contains(t, companiesStatement(t, "CREATE INDEX IF NOT EXISTS idx_companies_segment_refresh"),
		"ON companies(id) WHERE deleting_at IS NULL AND (segment_refresh_revision > segment_swept_revision OR segment_refresh_cursor IS NOT NULL)")
	assert.Contains(t, companiesStatement(t, "CREATE INDEX IF NOT EXISTS idx_companies_deleting"),
		"ON companies(deleting_at, id) WHERE deleting_at IS NOT NULL")
}

func TestCompaniesTableDefinitions_CompanyDomains(t *testing.T) {
	stmt := companiesStatement(t, "CREATE TABLE IF NOT EXISTS company_domains (")
	assert.Contains(t, stmt, "domain VARCHAR(255) PRIMARY KEY", "one company per domain, enforced by the key")
	assert.Contains(t, stmt, "company_id VARCHAR(32) NOT NULL")
	assert.Contains(t, stmt, "is_primary BOOLEAN NOT NULL DEFAULT FALSE")
	assert.Contains(t, companiesStatement(t, "CREATE INDEX IF NOT EXISTS idx_company_domains_company_id"), "ON company_domains(company_id)")
	assert.Contains(t, companiesStatement(t, "CREATE UNIQUE INDEX IF NOT EXISTS idx_company_domains_primary"), "ON company_domains(company_id) WHERE is_primary")
}

func TestCompaniesTableDefinitions_ContactCompanies(t *testing.T) {
	stmt := companiesStatement(t, "CREATE TABLE IF NOT EXISTS contact_companies (")
	for _, column := range []string{
		"contact_id UUID NOT NULL",
		"company_id VARCHAR(32) NOT NULL",
		"is_primary BOOLEAN NOT NULL DEFAULT FALSE",
		"role VARCHAR(100)",
		"source VARCHAR(20) NOT NULL",
		"created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()",
		"updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()",
		"PRIMARY KEY (contact_id, company_id)",
	} {
		assert.Contains(t, stmt, column)
	}
	assert.NotContains(t, stmt, "email", "links name the contact by its id: an email change keeps them")
	assert.Contains(t, companiesStatement(t, "CREATE UNIQUE INDEX IF NOT EXISTS idx_contact_companies_primary"), "ON contact_companies(contact_id) WHERE is_primary")
	assert.Contains(t, companiesStatement(t, "CREATE INDEX IF NOT EXISTS idx_contact_companies_company"), "ON contact_companies(company_id, contact_id)")
}

func TestCompaniesTableDefinitions_ForeignKeys(t *testing.T) {
	joined := strings.Join(CompaniesTableDefinitions(), "\n")
	assert.Contains(t, joined, "ALTER TABLE company_domains ADD CONSTRAINT company_domains_company_id_fkey\n\t\t\tFOREIGN KEY (company_id) REFERENCES companies(id) ON DELETE CASCADE")
	// Links are removed by the background deletion before the company row, in batches that
	// queue their contacts for their segments: a cascade would remove them all at once, and
	// queue nobody.
	assert.Contains(t, joined, "ALTER TABLE contact_companies ADD CONSTRAINT contact_companies_company_id_fkey\n\t\t\tFOREIGN KEY (company_id) REFERENCES companies(id) ON DELETE NO ACTION")
	assert.NotContains(t, joined, "REFERENCES contacts", "per-contact tables have no foreign key to contacts")
}

func TestCompaniesTableDefinitions_Order(t *testing.T) {
	defs := CompaniesTableDefinitions()
	index := func(prefix string) int {
		for i, stmt := range defs {
			if strings.Contains(stmt, prefix) {
				return i
			}
		}
		t.Fatalf("missing %q", prefix)
		return -1
	}
	assert.Less(t, index("CREATE TABLE IF NOT EXISTS companies ("), index("CREATE TABLE IF NOT EXISTS company_domains ("))
	assert.Less(t, index("CREATE TABLE IF NOT EXISTS company_domains ("), index("company_domains_company_id_fkey"))
	assert.Less(t, index("CREATE TABLE IF NOT EXISTS contact_companies ("), index("contact_companies_company_id_fkey"))
}
