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
//   - template webhooks (workspace, last): the trigger on templates that sends
//     template.created, template.updated and template.deleted to the webhook subscriptions
//     (v46_template_webhooks.go).
type V46Migration struct{}

func (m *V46Migration) GetMajorVersion() float64 { return 46.0 }

func (m *V46Migration) HasSystemUpdate() bool { return false }

func (m *V46Migration) HasWorkspaceUpdate() bool { return true }

func (m *V46Migration) ShouldRestartServer() bool { return false }

func (m *V46Migration) UpdateSystem(ctx context.Context, cfg *config.Config, db DBExecutor) error {
	return nil
}

func (m *V46Migration) UpdateWorkspace(ctx context.Context, cfg *config.Config, workspace *domain.Workspace, db DBExecutor) error {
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
