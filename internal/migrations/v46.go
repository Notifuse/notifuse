package migrations

import (
	"context"

	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/domain"
)

// V46Migration is the one migration of 46.0. Version 45.2 was never released: 46.0 ships
// its work, and each project that changes the schema before 46.0 is released adds its part
// here, in its own pull request, turning on HasSystemUpdate when it adds a system part.
//
// The dispatcher runs only migrations above the database's version and then stamps it
// (manager.go, RunMigrations), so a database that already ran a 46.0 build from dev never
// runs a part added to this file afterwards. Until 46.0 is released:
//
//   - every part must be safe to run again on a database that already has it
//     (IF NOT EXISTS, CREATE OR REPLACE, guarded DO blocks, updates that rewrite nothing the
//     second time);
//   - after a part is merged, each database already stamped 46 (the preview, local
//     development databases) is put back to 45 so that it runs the whole of v46 again:
//     UPDATE settings SET value = '45', updated_at = CURRENT_TIMESTAMP WHERE key = 'db_version' AND value = '46'
//
// Once 46.0 is released this file is frozen like every shipped migration: a fix to a
// database at 46 is a new major.
//
// Parts so far:
//
//   - contact identity (precheck, system, workspace): contacts get an id as primary key, their
//     email becomes a unique column that can change, external_id becomes unique, and every
//     table that named a contact by its address names it by that id (v46_contact_id.go). It
//     refuses to start on a workspace with duplicated external_id values, a broadcast that is
//     sending or a segment that no longer compiles (v46_contact_id_precheck.go). It runs
//     first in the workspace update: the parts after it see the converted schema.
//   - companies (workspace, after contact identity): companies, company_domains and
//     contact_companies, which names the contact by its id (v46_companies.go).
//   - template webhooks (workspace, last): the trigger on templates that sends
//     template.created, template.updated and template.deleted to the webhook subscriptions
//     (v46_template_webhooks.go).
type V46Migration struct{}

func (m *V46Migration) GetMajorVersion() float64 { return 46.0 }

func (m *V46Migration) HasSystemUpdate() bool { return true }

func (m *V46Migration) HasWorkspaceUpdate() bool { return true }

func (m *V46Migration) ShouldRestartServer() bool { return false }

// Precheck returns the reasons 46.0 cannot start on a workspace (MigrationPrechecker).
func (m *V46Migration) Precheck(ctx context.Context, cfg *config.Config, systemDB DBQuerier, workspace *domain.Workspace, workspaceDB DBQuerier) ([]string, error) {
	return precheckContactIdentityV46(ctx, systemDB, workspace, workspaceDB)
}

func (m *V46Migration) UpdateSystem(ctx context.Context, cfg *config.Config, db DBExecutor) error {
	// Contact identity: the tasks that walk contacts by address restart (v46_contact_id.go).
	return applyContactIdentitySystemV46(ctx, db)
}

func (m *V46Migration) UpdateWorkspace(ctx context.Context, cfg *config.Config, workspace *domain.Workspace, db DBExecutor) error {
	// Contact identity: contacts.id and contact_id everywhere (v46_contact_id.go). First, so
	// that the parts after it see the converted schema.
	if err := applyContactIdentityWorkspaceV46(ctx, workspace, db); err != nil {
		return err
	}
	// Companies: the tables of companies, their domains and the links of contacts to them
	// (v46_companies.go). After contact identity, whose contacts.id the links name.
	if err := applyCompaniesWorkspaceV46(ctx, db); err != nil {
		return err
	}
	// Template webhooks: the trigger on templates (v46_template_webhooks.go). Last, so that
	// its lock on templates is held only for the commit.
	if err := applyTemplateWebhooksWorkspaceV46(ctx, db); err != nil {
		return err
	}
	return nil
}

func init() {
	Register(&V46Migration{})
}
