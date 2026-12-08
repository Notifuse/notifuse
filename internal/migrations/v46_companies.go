package migrations

import (
	"context"
	"fmt"

	"github.com/Notifuse/notifuse/internal/database/schema"
)

// companiesWorkspaceV46Statements is the companies part of the v46 workspace migration:
// companies, company_domains and contact_companies, their indexes and foreign keys, in the
// texts a new workspace runs (schema.CompaniesTableDefinitions). Every statement is
// idempotent. It runs after the contact identity part, whose contacts.id the links name.
func companiesWorkspaceV46Statements() []string {
	return schema.CompaniesTableDefinitions()
}

// applyCompaniesWorkspaceV46 runs the companies part of the v46 workspace migration in the
// migration's transaction.
func applyCompaniesWorkspaceV46(ctx context.Context, db DBExecutor) error {
	for _, statement := range companiesWorkspaceV46Statements() {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("companies (v46): %w", err)
		}
	}
	return nil
}
