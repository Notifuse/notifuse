package service

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service/sending/decision"
)

// sendingWorkHints tells the sending engine that a workspace may have emails to send.
type sendingWorkHints interface {
	WorkAdded(ctx context.Context, workspaceID string, role domain.SendRole) error
}

// SetSendingWorkHints sets what hears that the sending chains or the caps of a workspace changed.
func (s *WorkspaceService) SetSendingWorkHints(hints sendingWorkHints) {
	s.sendingWorkHints = hints
}

// checkSendingSettings refuses a save that leaves a sending chain that cannot work, or that needs
// a licence this deployment does not have. before is the workspace as stored.
func (s *WorkspaceService) checkSendingSettings(before, after *domain.Workspace) error {
	for _, role := range domain.SendRoles {
		if err := checkSendChain(role, before, after); err != nil {
			return err
		}
	}
	for i := range after.Integrations {
		if settings := after.Integrations[i].SendingSettings(); settings.Cap24h < 0 || settings.CapMonth < 0 {
			return domain.NewValidationError("a sending cap cannot be negative, and 0 removes it")
		}
	}
	if sendingNeedsLicence(before, after) && !s.isLicensedFor(domain.FeatureFallback) {
		return domain.NewFeatureNotLicensedError(domain.FeatureFallback)
	}
	return nil
}

// checkSendChain checks the chain of a role. A primary integration that was already there is kept
// as it is: a workspace saved before these rules can still change its other settings.
func checkSendChain(role domain.SendRole, before, after *domain.Workspace) error {
	primaryID, fallbackIDs := after.SendChainIDs(role)
	refuse := func(format string, args ...any) error {
		return domain.NewValidationError(fmt.Sprintf("%s emails: ", role) + fmt.Sprintf(format, args...))
	}
	usable := func(id string) (*domain.Integration, error) {
		integration := after.GetIntegrationByID(id)
		if integration == nil || integration.Type != domain.IntegrationTypeEmail || integration.EmailProvider.Kind == "" {
			return nil, refuse("%q is not an email integration of this workspace", id)
		}
		kind := integration.EmailProvider.Kind
		if kind.IsRetired() {
			return nil, refuse("emails no longer leave through %s, choose another integration than %q", kind, integration.Name)
		}
		if role == domain.SendRoleMarketing && kind.IsTransactionalOnly() {
			return nil, refuse("%s can only be used as a transactional email provider, not a marketing provider", kind)
		}
		return integration, nil
	}

	previousID, _ := before.SendChainIDs(role)
	if primaryID != "" && primaryID != previousID {
		if _, err := usable(primaryID); err != nil {
			return err
		}
	}
	if len(fallbackIDs) == 0 {
		return nil
	}
	if !decision.ValidChain(1+len(fallbackIDs), primaryID != "") {
		if primaryID == "" {
			return refuse("choose a main integration before its fallbacks")
		}
		return refuse("a chain holds at most %d fallbacks", decision.MaxFallbacks)
	}
	primary, err := usable(primaryID)
	if err != nil {
		return err
	}
	for i, id := range fallbackIDs {
		if id == primaryID || slices.Contains(fallbackIDs[:i], id) {
			return refuse("an integration appears twice in the chain")
		}
		fallback, err := usable(id)
		if err != nil {
			return err
		}
		if missing := unknownSenders(primary, fallback); !decision.ValidFallback(len(primary.EmailProvider.Senders), len(primary.EmailProvider.Senders)-len(missing)) {
			return refuse("%q cannot back up %q, add these senders to it first: %s", fallback.Name, primary.Name, strings.Join(missing, ", "))
		}
	}
	return nil
}

// unknownSenders returns the sender addresses of an integration that another does not have.
func unknownSenders(integration, other *domain.Integration) []string {
	var missing []string
	for _, sender := range integration.EmailProvider.Senders {
		if !slices.ContainsFunc(other.EmailProvider.Senders, func(known domain.EmailSender) bool {
			return strings.EqualFold(known.Email, sender.Email)
		}) {
			missing = append(missing, sender.Email)
		}
	}
	return missing
}

// sendingNeedsLicence reports whether a save gives a chain a fallback it did not have, or sets or
// raises a cap. Reordering a chain, its main integration included, adds nothing.
func sendingNeedsLicence(before, after *domain.Workspace) bool {
	for _, role := range domain.SendRoles {
		previous, previousFallbacks := before.SendChainIDs(role)
		_, fallbacks := after.SendChainIDs(role)
		if len(fallbacks) > len(previousFallbacks) {
			return true
		}
		for _, id := range fallbacks {
			if id != previous && !slices.Contains(previousFallbacks, id) {
				return true
			}
		}
	}
	raised := func(cap, previous int64) bool { return cap > 0 && (previous == 0 || cap > previous) }
	for i := range after.Integrations {
		settings := after.Integrations[i].SendingSettings()
		var previous domain.IntegrationSending
		if stored := before.GetIntegrationByID(after.Integrations[i].ID); stored != nil {
			previous = stored.SendingSettings()
		}
		if raised(settings.Cap24h, previous.Cap24h) || raised(settings.CapMonth, previous.CapMonth) {
			return true
		}
	}
	return false
}

// sendingSettingsChanged reports whether a save changed a chain, or how an integration is used.
func sendingSettingsChanged(before, after *domain.Workspace) bool {
	for _, role := range domain.SendRoles {
		previous, previousFallbacks := before.SendChainIDs(role)
		primary, fallbacks := after.SendChainIDs(role)
		if primary != previous || !slices.Equal(fallbacks, previousFallbacks) {
			return true
		}
	}
	return slices.ContainsFunc(after.Integrations, func(integration domain.Integration) bool {
		stored := before.GetIntegrationByID(integration.ID)
		return stored != nil && integration.SendingSettings() != stored.SendingSettings()
	})
}

// changeSending changes a workspace, its sending settings included: it refuses what
// checkSendingSettings refuses, and wakes the sending engine when they changed.
func (s *WorkspaceService) changeSending(ctx context.Context, workspaceID string, change func(*domain.Workspace) error) (*domain.Workspace, error) {
	changed := false
	workspace, err := s.repo.Change(ctx, workspaceID, func(workspace *domain.Workspace) error {
		before := *workspace
		before.Integrations = slices.Clone(workspace.Integrations)
		if err := change(workspace); err != nil {
			return err
		}
		changed = sendingSettingsChanged(&before, workspace)
		return s.checkSendingSettings(&before, workspace)
	})
	if err != nil {
		return nil, err
	}
	if changed && s.sendingWorkHints != nil {
		for _, role := range domain.SendRoles {
			// The save stands. Without this, the emails that wait leave at the next round.
			if err := s.sendingWorkHints.WorkAdded(context.WithoutCancel(ctx), workspaceID, role); err != nil {
				s.logger.WithField("workspace_id", workspaceID).WithField("error", err.Error()).Warn("Failed to tell the sending engine that the settings changed")
			}
		}
	}
	return workspace, nil
}
