package schema

// Companies: a company, its domains, and the links of contacts to it. Shared verbatim by
// internal/database/init.go and the companies part of the v46 migration, so a fresh install
// and an upgraded one cannot drift.
//
// contact_companies names the contact by contacts.id, like every per-contact table since the
// contact identity part of v46, and has no foreign key to contacts: the transaction that
// deletes a contact deletes its links. Its foreign key to companies is NO ACTION: the
// background deletion removes a company's links first, in batches that queue their contacts
// for their segments and record no timeline entry and send no webhook, then the row.

// CompaniesTableDefinitions returns the DDL of companies, company_domains and
// contact_companies, their indexes and their foreign keys.
func CompaniesTableDefinitions() []string {
	return []string{
		`CREATE TABLE IF NOT EXISTS companies (
	id VARCHAR(32) PRIMARY KEY,
	external_id VARCHAR(255),
	name VARCHAR(255) NOT NULL,
	industry VARCHAR(100),
	employee_count INTEGER,
	annual_revenue DECIMAL,
	phone VARCHAR(50),
	address_line_1 VARCHAR(255),
	address_line_2 VARCHAR(255),
	postcode VARCHAR(20),
	city VARCHAR(100),
	state VARCHAR(100),
	country VARCHAR(100),
	custom_string_1 VARCHAR(255),
	custom_string_2 VARCHAR(255),
	custom_string_3 VARCHAR(255),
	custom_string_4 VARCHAR(255),
	custom_string_5 VARCHAR(255),
	custom_number_1 DECIMAL,
	custom_number_2 DECIMAL,
	custom_number_3 DECIMAL,
	custom_number_4 DECIMAL,
	custom_number_5 DECIMAL,
	custom_datetime_1 TIMESTAMPTZ,
	custom_datetime_2 TIMESTAMPTZ,
	custom_datetime_3 TIMESTAMPTZ,
	custom_datetime_4 TIMESTAMPTZ,
	custom_datetime_5 TIMESTAMPTZ,
	custom_json_1 JSONB,
	custom_json_2 JSONB,
	custom_json_3 JSONB,
	custom_json_4 JSONB,
	custom_json_5 JSONB,
	segment_refresh_revision BIGINT NOT NULL DEFAULT 0,
	segment_swept_revision BIGINT NOT NULL DEFAULT 0,
	segment_refresh_cursor UUID,
	deleting_at TIMESTAMPTZ,
	created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
	updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
	db_created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
	db_updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
)`,
		// A company being deleted frees its external_id at once, so that a new company can
		// take it while the old one's links are removed.
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_companies_external_id ON companies(external_id) WHERE external_id IS NOT NULL AND deleting_at IS NULL`,
		`CREATE INDEX IF NOT EXISTS idx_companies_created_at_id ON companies(created_at DESC, id DESC)`,
		// The companies whose contacts' segments are to be recomputed, or are being.
		`CREATE INDEX IF NOT EXISTS idx_companies_segment_refresh ON companies(id) WHERE deleting_at IS NULL AND (segment_refresh_revision > segment_swept_revision OR segment_refresh_cursor IS NOT NULL)`,
		// The companies being deleted, oldest first.
		`CREATE INDEX IF NOT EXISTS idx_companies_deleting ON companies(deleting_at, id) WHERE deleting_at IS NOT NULL`,

		// The primary key makes a domain belong to one company at most.
		`CREATE TABLE IF NOT EXISTS company_domains (
	domain VARCHAR(255) PRIMARY KEY,
	company_id VARCHAR(32) NOT NULL,
	is_primary BOOLEAN NOT NULL DEFAULT FALSE,
	created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
)`,
		`CREATE INDEX IF NOT EXISTS idx_company_domains_company_id ON company_domains(company_id)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_company_domains_primary ON company_domains(company_id) WHERE is_primary`,
		oauthForeignKey("company_domains", "company_domains_company_id_fkey", "company_id", "companies(id)", "CASCADE"),

		// clock_timestamp(): links written one after another usually get increasing created_at
		// values, but two can tie; reads then order the tied links by company ID.
		`CREATE TABLE IF NOT EXISTS contact_companies (
	contact_id UUID NOT NULL,
	company_id VARCHAR(32) NOT NULL,
	is_primary BOOLEAN NOT NULL DEFAULT FALSE,
	role VARCHAR(100),
	source VARCHAR(20) NOT NULL,
	created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
	updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
	PRIMARY KEY (contact_id, company_id)
)`,
		// At most one explicit primary company per contact.
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_contact_companies_primary ON contact_companies(contact_id) WHERE is_primary`,
		// The links of a company in contact order: background batches walk it without a sort.
		`CREATE INDEX IF NOT EXISTS idx_contact_companies_company ON contact_companies(company_id, contact_id)`,
		oauthForeignKey("contact_companies", "contact_companies_company_id_fkey", "company_id", "companies(id)", "NO ACTION"),
	}
}
