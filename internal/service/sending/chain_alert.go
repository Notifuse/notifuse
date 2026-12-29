package sending

import (
	"context"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service/sending/decision"
)

// ChainAlerts notices the chains that cannot send any more, and asks for an alert.
type ChainAlerts struct {
	store      ChainStore
	workspaces Workspaces
}

// NewChainAlerts returns a ChainAlerts.
func NewChainAlerts(store ChainStore, workspaces Workspaces) *ChainAlerts {
	return &ChainAlerts{store: store, workspaces: workspaces}
}

// Run looks at both chains of a workspace, and reports whether it asked for an alert.
func (c *ChainAlerts) Run(ctx context.Context, workspaceID string) (bool, error) {
	workspace, err := c.workspaces.GetByID(ctx, workspaceID)
	if err != nil {
		return false, err
	}
	asked := false
	for _, role := range sendRoles {
		chain := workspace.SendChain(role)
		alerted, err := c.store.WatchChain(ctx, workspaceID, role, integrationIDs(chain), monthStart(workspace), func(watch domain.SendChainWatch) domain.SendChainVerdict {
			return decideChain(role, chain, watch)
		})
		if err != nil {
			return asked, err
		}
		asked = asked || alerted
	}
	return asked, nil
}

// decideChain says whether a chain is down, and since long enough to tell the owners. An
// integration whose circuit breaker is open counts as stopped even when it can be probed: the
// outage would otherwise seem to end every minute.
func decideChain(role domain.SendRole, chain []*domain.Integration, watch domain.SendChainWatch) domain.SendChainVerdict {
	left := map[string]int64{}
	for _, integration := range chain {
		left[integration.ID] = capRemaining(integration, watch.Usage[integration.ID])
	}
	down := decision.ChainDown(readyPlaces(chain, watch.States, left))
	return domain.SendChainVerdict{
		Down:  down,
		Alert: down && !watch.DownSince.IsZero() && decision.ShouldAlertChainDown(role, watch.Now.Sub(watch.DownSince)),
	}
}
