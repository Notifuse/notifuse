package migrations

import (
	"context"
	"fmt"
	"slices"

	"github.com/lib/pq"

	"github.com/Notifuse/notifuse/internal/domain"
)

// v47RemovedProviders are the kinds of email provider that Notifuse no longer supports.
var v47RemovedProviders = []string{"mailjet", "sparkpost"}

// v47WithoutRemovedProviders returns a workspace without the integrations that the end of the
// upgrade deletes: its emails are converted as if they were gone already.
func v47WithoutRemovedProviders(workspace *domain.Workspace) *domain.Workspace {
	kept := *workspace
	kept.Integrations = slices.DeleteFunc(slices.Clone(workspace.Integrations), func(integration domain.Integration) bool {
		return integration.Type == domain.IntegrationTypeEmail && slices.Contains(v47RemovedProviders, string(integration.EmailProvider.Kind))
	})
	return &kept
}

// v47DeleteRemovedProviders deletes the integrations of the removed providers, and leaves without a
// provider the roles that used them. It runs once the previous version can no longer start.
const v47DeleteRemovedProviders = `WITH removed AS (
		SELECT w.id, string_agg(DISTINCT i->'email_provider'->>'kind', ', ') AS kinds,
			coalesce(bool_or(i->>'id' = w.settings->>'marketing_email_provider_id'), false) AS marketing,
			coalesce(bool_or(i->>'id' = w.settings->>'transactional_email_provider_id'), false) AS transactional
		FROM workspaces w, jsonb_array_elements(CASE WHEN jsonb_typeof(w.integrations) = 'array' THEN w.integrations ELSE '[]' END) i
		WHERE i->>'type' = 'email' AND i->'email_provider'->>'kind' = ANY($1)
		GROUP BY w.id
	)
	UPDATE workspaces w SET
		integrations = coalesce((SELECT jsonb_agg(i ORDER BY place) FROM jsonb_array_elements(w.integrations) WITH ORDINALITY AS kept(i, place) WHERE (i->>'type' = 'email' AND i->'email_provider'->>'kind' = ANY($1)) IS NOT TRUE), '[]'),
		settings = w.settings - array_remove(ARRAY[
			CASE WHEN r.marketing THEN 'marketing_email_provider_id' END,
			CASE WHEN r.transactional THEN 'transactional_email_provider_id' END
		], NULL)
	FROM removed r WHERE r.id = w.id
	RETURNING w.id, r.kinds, r.marketing, r.transactional`

func (m *V47Migration) deleteRemovedProviders(ctx context.Context, systemDB DBExecutor) error {
	rows, err := systemDB.QueryContext(ctx, v47DeleteRemovedProviders, pq.Array(v47RemovedProviders))
	if err != nil {
		return fmt.Errorf("failed to delete the integrations of the removed providers: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var workspaceID, kinds string
		var marketing, transactional bool
		if err := rows.Scan(&workspaceID, &kinds, &marketing, &transactional); err != nil {
			return fmt.Errorf("failed to read a deleted integration: %w", err)
		}
		m.log().WithFields(map[string]interface{}{
			"workspace_id": workspaceID, "providers": kinds, "marketing_has_no_provider": marketing, "transactional_has_no_provider": transactional,
		}).Warn("Notifuse no longer supports these email providers: their integrations are deleted. A role without a provider sends nothing until an owner chooses another one")
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("failed to read the deleted integrations: %w", err)
	}
	return nil
}
