package migrations

import (
	"context"
	"fmt"

	"github.com/Notifuse/notifuse/internal/database/schema"
)

// templateWebhooksWorkspaceV46Statements is the template webhooks part of the v46 workspace
// migration: the function that sends template.created, template.updated and
// template.deleted, and the trigger that attaches it to templates, in the texts a new
// workspace runs (schema.WebhookTemplatesTriggerFunction, schema.WebhookTemplatesTrigger).
//
// CREATE OR REPLACE TRIGGER takes a SHARE ROW EXCLUSIVE lock on templates, held until the
// workspace commits: template saves wait, reads (every send) do not. The part runs last in
// the workspace update so that the lock is taken just before the commit. A rerun takes it
// again. lock_timeout bounds the wait behind a transaction already writing a template: past
// 5 seconds the migration fails and is retried at the next start. It is saved first and
// restored afterwards, so a part added after this one keeps the value the transaction had.
func templateWebhooksWorkspaceV46Statements() []string {
	return []string{
		`SELECT set_config('notifuse.v46_template_webhooks_lock_timeout', current_setting('lock_timeout'), true)`,
		`SET LOCAL lock_timeout = '5s'`,
		schema.WebhookTemplatesTriggerFunction(),
		schema.WebhookTemplatesTrigger,
		`SELECT set_config('lock_timeout', current_setting('notifuse.v46_template_webhooks_lock_timeout'), true)`,
	}
}

// applyTemplateWebhooksWorkspaceV46 runs the template webhooks part of the v46 workspace
// migration in the migration's transaction. It is idempotent.
func applyTemplateWebhooksWorkspaceV46(ctx context.Context, db DBExecutor) error {
	for _, statement := range templateWebhooksWorkspaceV46Statements() {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("template webhooks (v46): %w", err)
		}
	}
	return nil
}
