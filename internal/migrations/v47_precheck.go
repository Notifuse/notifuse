package migrations

import (
	"context"
	"fmt"

	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/domain"
)

// Precheck refuses the upgrade while a broadcast is sending: nothing in the previous version says
// who of its audience is left. Below 46.0, the precheck of that version gives the same reasons.
func (m *V47Migration) Precheck(ctx context.Context, _ *config.Config, systemDB DBQuerier, workspace *domain.Workspace, workspaceDB DBQuerier) ([]string, error) {
	version, err := v47StoredVersion(ctx, systemDB)
	if err != nil || version < 46 {
		return nil, err
	}
	if converted, err := v47Converted(ctx, workspaceDB); err != nil || converted {
		return nil, err
	}
	shape, err := readV46ContactIdentityShape(ctx, workspaceDB)
	if err != nil {
		return nil, err
	}
	started, err := v46BroadcastsWithAStartedTask(ctx, systemDB, workspace.ID)
	if err != nil {
		return nil, err
	}
	reasons, err := v46BroadcastsInFlight(ctx, workspaceDB, shape, workspace.ID, fmt.Sprintf("version %.0f of Notifuse, started again if it is stopped", version), started, nil)
	if err != nil || len(reasons) > 0 || m.announced[workspace.ID] {
		return reasons, err
	}
	if err := m.announce(ctx, v47WithoutRemovedProviders(workspace), workspaceDB); err != nil {
		return nil, err
	}
	return nil, nil
}

func v47StoredVersion(ctx context.Context, systemDB DBQuerier) (float64, error) {
	var version float64
	if err := systemDB.QueryRowContext(ctx, `SELECT value::float8 FROM settings WHERE key = 'db_version'`).Scan(&version); err != nil {
		return 0, fmt.Errorf("failed to read the version of the database: %w", err)
	}
	return version, nil
}

// announce logs, once per workspace, what the upgrade changes that a user may want to act on
// before it.
func (m *V47Migration) announce(ctx context.Context, workspace *domain.Workspace, workspaceDB DBQuerier) error {
	var relaunchable, refusals, scheduled int64
	err := workspaceDB.QueryRowContext(ctx, `SELECT
		(SELECT count(DISTINCT source_id) FROM email_queue WHERE source_type = 'broadcast' AND status = 'failed'),
		(SELECT count(*) FROM contact_lists WHERE status IN ('bounced', 'complained') AND deleted_at IS NULL),
		(SELECT count(*) FROM broadcasts WHERE status = 'scheduled')`).Scan(&relaunchable, &refusals, &scheduled)
	if err != nil {
		return fmt.Errorf("failed to count what the upgrade changes: %w", err)
	}
	if m.announced == nil {
		m.announced = map[string]bool{}
	}
	m.announced[workspace.ID] = true
	if relaunchable > 0 || refusals > 0 {
		m.log().WithFields(map[string]interface{}{
			"workspace_id": workspace.ID, "broadcasts_with_failed_emails": relaunchable, "bounced_or_complained_subscriptions": refusals,
		}).Warn("After this upgrade, the failed emails of these broadcasts can no longer be sent again, and these subscriptions are unsubscribed")
	}
	if scheduled > 0 && (len(workspace.SendChain(domain.SendRoleMarketing)) == 0 || len(workspace.SendChain(domain.SendRoleTransactional)) == 0) {
		m.log().WithFields(map[string]interface{}{"workspace_id": workspace.ID, "scheduled_broadcasts": scheduled}).
			Warn("After this upgrade, a broadcast leaves only when its workspace has an email integration for marketing and one for transactional emails: these wait until it does, and are paused after a day")
	}
	return nil
}
