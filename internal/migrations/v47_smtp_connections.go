package migrations

import (
	"context"
	"fmt"

	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/domain"
)

// v47SetSMTPConnections gives a number of connections to the SMTP integrations that have none.
const v47SetSMTPConnections = `UPDATE workspaces w SET integrations = (
		SELECT jsonb_agg(CASE WHEN ` + v47SMTPWithoutConnections + ` THEN jsonb_set(i, '{email_provider,smtp,max_connections}', to_jsonb($1::int)) ELSE i END ORDER BY place)
		FROM jsonb_array_elements(w.integrations) WITH ORDINALITY AS every(i, place)
	)
	WHERE jsonb_typeof(w.integrations) = 'array' AND EXISTS (
		SELECT 1 FROM jsonb_array_elements(CASE WHEN jsonb_typeof(w.integrations) = 'array' THEN w.integrations ELSE '[]' END) i WHERE ` + v47SMTPWithoutConnections + `
	)`

const v47SMTPWithoutConnections = `i->>'type' = 'email' AND i->'email_provider'->>'kind' = 'smtp'
	AND jsonb_typeof(i->'email_provider'->'smtp') = 'object' AND NOT i->'email_provider'->'smtp' ? 'max_connections'`

// copySMTPConcurrency copies EMAIL_QUEUE_SMTP_CONCURRENCY, which held for every SMTP integration, to
// each of them. An installation that did not raise it has nothing to copy.
func (m *V47Migration) copySMTPConcurrency(ctx context.Context, cfg *config.Config, systemDB DBExecutor) error {
	if cfg == nil || cfg.EmailQueue.FormerSMTPConcurrency <= 1 {
		return nil
	}
	connections := min(cfg.EmailQueue.FormerSMTPConcurrency, domain.MaxSMTPConnections)
	result, err := systemDB.ExecContext(ctx, v47SetSMTPConnections, connections)
	if err != nil {
		return fmt.Errorf("failed to give the SMTP integrations their number of connections: %w", err)
	}
	workspaces, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to count the workspaces with an SMTP integration: %w", err)
	}
	m.log().WithFields(map[string]interface{}{"connections": connections, "workspaces": workspaces}).
		Info("EMAIL_QUEUE_SMTP_CONCURRENCY is now a setting of each SMTP integration: its value is copied there. The variable can be removed once the upgrade is complete")
	return nil
}
