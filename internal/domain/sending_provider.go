package domain

import (
	"slices"
	"time"
)

// IntegrationSending is how the sending engine uses an email integration. A missing block is
// an integration in use, without a cap.
type IntegrationSending struct {
	Disabled bool `json:"disabled,omitempty"`
	// Cap24h and CapMonth are how many emails may leave in any 24 hours, and in a calendar
	// month. 0 is no cap.
	Cap24h   int64 `json:"cap_24h,omitempty"`
	CapMonth int64 `json:"cap_month,omitempty"`
}

// SendingSettings returns how the engine uses the integration.
func (i *Integration) SendingSettings() IntegrationSending {
	if i.Sending == nil {
		return IntegrationSending{}
	}
	return *i.Sending
}

// SendRate returns the configured rate of the integration, in thousandths of an email per
// second. It is never 0, which would send nothing for ever.
func (i *Integration) SendRate() int64 {
	return max(int64(i.EmailProvider.RateLimitPerMinute)*1000/60, 1)
}

// SendChain returns the integrations that send the emails of a role, in the order they are
// tried: the primary one, then its fallbacks. The ones that cannot send for the role are left
// out. A role without a primary integration has no chain.
func (w *Workspace) SendChain(role SendRole) []*Integration {
	primary, fallbacks := w.Settings.TransactionalEmailProviderID, w.Settings.TransactionalFallbackIDs
	if role == SendRoleMarketing {
		primary, fallbacks = w.Settings.MarketingEmailProviderID, w.Settings.MarketingFallbackIDs
	}
	if primary == "" {
		return nil
	}
	var chain []*Integration
	for _, id := range append([]string{primary}, fallbacks...) {
		integration := w.GetIntegrationByID(id)
		if integration == nil || integration.Type != IntegrationTypeEmail || integration.EmailProvider.Kind == "" ||
			integration.EmailProvider.Kind.IsRetired() ||
			slices.ContainsFunc(chain, func(known *Integration) bool { return known.ID == id }) {
			continue
		}
		chain = append(chain, integration)
	}
	return chain
}

// NoChainCause returns why the emails of a role that has no chain fail.
func (w *Workspace) NoChainCause(role SendRole) NotSentCause {
	primary := w.Settings.TransactionalEmailProviderID
	if role == SendRoleMarketing {
		primary = w.Settings.MarketingEmailProviderID
	}
	if integration := w.GetIntegrationByID(primary); integration != nil && integration.EmailProvider.Kind.IsRetired() {
		return NotSentCauseProviderRetired
	}
	return NotSentCauseIntegrationDeleted
}

// SendChainUses reports whether deleting an integration would break a chain that has
// fallbacks: it is one of them, or the primary integration they back up.
func (w *Workspace) SendChainUses(integrationID string) bool {
	uses := func(primary string, fallbacks []string) bool {
		return len(fallbacks) > 0 && (primary == integrationID || slices.Contains(fallbacks, integrationID))
	}
	return uses(w.Settings.TransactionalEmailProviderID, w.Settings.TransactionalFallbackIDs) ||
		uses(w.Settings.MarketingEmailProviderID, w.Settings.MarketingFallbackIDs)
}

// IntegrationState is what the servers share about an integration: its rate, its quota and its
// circuit breaker (table integration_state). One that was never used has a zero state.
type IntegrationState struct {
	// Now is when the state was read, by the clock of the database.
	Now time.Time

	// TokensMilli is how much could leave at TokensAt, in thousandths of an email. A zero
	// TokensAt is a full bucket.
	TokensMilli int64
	TokensAt    time.Time
	// RateMilli is the rate in use, lower than the configured one after a refusal at
	// RateReducedAt.
	RateMilli     int64
	RateReducedAt time.Time

	QuotaUntil time.Time

	// Breaker is "" for an integration that was never used, which is closed.
	Breaker    CircuitBreakerState
	Failures   int
	OpenUntil  time.Time
	ProbeToken string
	ProbeUntil time.Time
}

// IntegrationUpdate returns the state an integration goes to, and whether it changed. It can be
// called twice for one write: on the state as it is, then on the same one under lock.
type IntegrationUpdate func(IntegrationState) (IntegrationState, bool)

// SendChainWatch is what is read under lock to tell whether a chain can send.
type SendChainWatch struct {
	Now time.Time
	// DownSince and AlertedAt are zero while the chain works.
	DownSince time.Time
	AlertedAt time.Time
	// States and Usage are by integration. One that was never used is in neither.
	States map[string]IntegrationState
	Usage  map[string]IntegrationUsage
}

// SendChainVerdict is what a SendChainWatch leads to.
type SendChainVerdict struct {
	Down  bool
	Alert bool
}

// IntegrationUsage is what an integration sent, for its caps.
type IntegrationUsage struct {
	Sent24h   int64
	SentMonth int64
}

// SendChainAlert is the outage an alert is about.
type SendChainAlert struct {
	Role SendRole
	// Over tells that the chain works again, or that another outage began.
	Over bool
}
