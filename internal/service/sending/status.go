package sending

import (
	"context"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service/sending/decision"
)

// ReadStatus returns how the email integrations of a workspace do, by the rules the workers follow.
func ReadStatus(ctx context.Context, store domain.SendingStatusStore, workspace *domain.Workspace) (domain.SendingStatus, error) {
	status := domain.SendingStatus{
		Integrations: map[string]domain.IntegrationSendingStatus{},
		Chains:       map[domain.SendRole]domain.SendChainStatus{},
	}
	var integrations []*domain.Integration
	for i := range workspace.Integrations {
		if workspace.Integrations[i].Type == domain.IntegrationTypeEmail {
			integrations = append(integrations, &workspace.Integrations[i])
		}
	}
	if len(integrations) == 0 {
		return status, nil
	}
	ids := integrationIDs(integrations)
	states, err := store.IntegrationStates(ctx, workspace.ID, ids)
	if err != nil {
		return status, err
	}
	usage, err := store.IntegrationUsage(ctx, workspace.ID, ids, monthStart(workspace))
	if err != nil {
		return status, err
	}
	downSince, err := store.ChainsDownSince(ctx, workspace.ID)
	if err != nil {
		return status, err
	}

	left := map[string]int64{}
	for _, integration := range integrations {
		left[integration.ID] = capRemaining(integration, usage[integration.ID])
		status.Integrations[integration.ID] = integrationStatus(integration, states[integration.ID], usage[integration.ID])
	}
	for _, role := range sendRoles {
		chain := workspace.SendChain(role)
		if len(chain) == 0 {
			continue
		}
		at := domain.SendChainStatus{Down: decision.ChainDown(readyPlaces(chain, states, left))}
		if since, noticed := downSince[role]; noticed && at.Down {
			at.DownSince = &since
		}
		status.Chains[role] = at
	}
	return status, nil
}

// integrationStatus says why an integration takes no email: what the user set comes first, then
// its caps, then what its provider answered.
func integrationStatus(integration *domain.Integration, state domain.IntegrationState, sent domain.IntegrationUsage) domain.IntegrationSendingStatus {
	settings := integration.SendingSettings()
	status := domain.IntegrationSendingStatus{Sent24h: sent.Sent24h, SentMonth: sent.SentMonth}
	if settings.Disabled {
		status.Stopped = domain.DeferReasonIntegrationDisabled
		return status
	}
	if status.Stopped = decision.CapReached(decision.CapUsage{Sent24h: sent.Sent24h, Cap24h: settings.Cap24h, SentMonth: sent.SentMonth, CapMonth: settings.CapMonth}); status.Stopped != "" {
		return status
	}
	availability, wait := decision.IntegrationAvailability(state)
	if availability == decision.AvailabilityReady {
		return status
	}
	status.Stopped = domain.DeferReasonCircuitOpen
	if state.QuotaUntil.After(state.Now) {
		status.Stopped = domain.DeferReasonDailyQuota
	}
	if wait > 0 {
		until := state.Now.Add(wait)
		status.Until = &until
	}
	return status
}
