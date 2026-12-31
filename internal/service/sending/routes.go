package sending

import (
	"context"
	"math"
	"slices"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service/sending/decision"
)

var sendRoles = []domain.SendRole{domain.SendRoleTransactional, domain.SendRoleMarketing}

// maxSettledWait is the longest a workspace whose emails wait for an integration is left alone:
// a setting that is raised takes effect after this at most.
const maxSettledWait = time.Minute

// view is what a look at a workspace found about its integrations.
type view struct {
	routes []*route
	known  []string
	// chains is the length of the chain of each role that has one.
	chains       map[domain.SendRole]int
	withoutChain []domain.SendRole
	// lookAgain is how long before the same visit has something to look for: an integration that
	// has emails waiting can send again, or one that had none is searched again. 0 is never.
	lookAgain time.Duration
}

// lookIn has the visit look again after a delay at most. 0 asks for nothing.
func (v *view) lookIn(delay time.Duration) {
	if delay > 0 && (v.lookAgain == 0 || delay < v.lookAgain) {
		v.lookAgain = delay
	}
}

// route is how the emails of a workspace reach one of its integrations.
type route struct {
	query    domain.SendClaimQuery
	provider domain.EmailProviderKind
	rate     int64
	slots    int
	// stopped is an integration that takes no email now.
	stopped bool
	// capped is one that only takes the emails an automation forces.
	capped bool
	// wait is how long before it takes emails again, or 0 when it does now.
	wait time.Duration
}

// see reads the settings and the state of the integrations of a workspace.
func (w *Worker) see(ctx context.Context, workspace *domain.Workspace) (*view, error) {
	var integrations []*domain.Integration
	for i := range workspace.Integrations {
		// An email that asks for a retired provider is claimed as one of a deleted integration, and fails.
		if workspace.Integrations[i].Type == domain.IntegrationTypeEmail && !workspace.Integrations[i].EmailProvider.Kind.IsRetired() {
			integrations = append(integrations, &workspace.Integrations[i])
		}
	}
	seen := &view{known: integrationIDs(integrations), chains: map[domain.SendRole]int{}}
	states, left := map[string]domain.IntegrationState{}, map[string]int64{}
	if len(integrations) > 0 {
		var err error
		if states, err = w.queue.IntegrationStates(ctx, workspace.ID, seen.known); err != nil {
			return nil, err
		}
		if left, err = w.limits.remaining(ctx, workspace, integrations); err != nil {
			return nil, err
		}
	}

	routes := map[string]*route{}
	for _, integration := range integrations {
		slots := w.config.PerIntegration
		if integration.EmailProvider.Kind == domain.EmailProviderKindSMTP {
			slots = w.config.PerSMTP
		}
		r := newRoute(integration, states[integration.ID], left[integration.ID], slots)
		routes[integration.ID] = r
		seen.routes = append(seen.routes, r)
	}
	for _, role := range sendRoles {
		chain := workspace.SendChain(role)
		if len(chain) == 0 {
			seen.withoutChain = append(seen.withoutChain, role)
			continue
		}
		seen.chains[role] = len(chain)
		ready := readyPlaces(chain, states, left)
		// An email tests the first integration that it meets: a fallback that is still down would
		// otherwise take the emails that test the primary one.
		usable := make([]bool, len(chain))
		for place, integration := range chain {
			r := routes[integration.ID]
			usable[place] = !r.stopped && !r.capped
		}
		for place, integration := range chain {
			if !usable[place] {
				continue
			}
			stops, r := ready, routes[integration.ID]
			if r.query.Probe {
				stops = usable
			}
			r.query.Chains[role] = domain.SendChainClaim{Length: len(chain), Place: place, Starts: decision.PlacesLeadingTo(place, stops)}
		}
	}
	return seen, nil
}

func newRoute(integration *domain.Integration, state domain.IntegrationState, left int64, slots int) *route {
	availability, wait := decision.IntegrationAvailability(state)
	r := &route{
		query: domain.SendClaimQuery{
			IntegrationID: integration.ID, CountedLimit: int(min(left, math.MaxInt32)),
			Chains: map[domain.SendRole]domain.SendChainClaim{}, Probe: availability == decision.AvailabilityProbe,
		},
		provider: integration.EmailProvider.Kind, rate: integration.SendRate(), slots: slots, capped: left <= 0,
		stopped: availability == decision.AvailabilityStopped, wait: wait,
	}
	if integration.SendingSettings().Disabled {
		r.stopped, r.wait = true, maxSettledWait
	}
	return r
}

// dueQuery tells which requests an integration can take now.
func (v *view) dueQuery() domain.SendDueQuery {
	query := domain.SendDueQuery{Known: v.known, Chains: map[domain.SendRole]domain.SendChainClaim{}}
	for role, length := range v.chains {
		query.Chains[role] = domain.SendChainClaim{Length: length}
	}
	for _, r := range v.routes {
		switch {
		case r.stopped || r.wait > 0:
			continue
		case r.capped:
			query.ReadyForForced = append(query.ReadyForForced, r.query.IntegrationID)
			continue
		}
		query.Ready = append(query.Ready, r.query.IntegrationID)
		for role, claim := range r.query.Chains {
			chain := query.Chains[role]
			for _, start := range claim.Starts {
				if !slices.Contains(chain.Starts, start) {
					chain.Starts = append(chain.Starts, start)
				}
			}
			slices.Sort(chain.Starts)
			query.Chains[role] = chain
		}
	}
	return query
}

// nextChange returns how long before an integration that waits can take emails again, or 0 when
// none waits.
func (v *view) nextChange() time.Duration {
	next := time.Duration(0)
	for _, r := range v.routes {
		wait := r.wait
		if r.capped && wait == 0 {
			wait = maxSettledWait
		}
		if wait > 0 && (next == 0 || wait < next) {
			next = wait
		}
	}
	return min(next, maxSettledWait)
}

// claimGrant is what a claim may take, and how long before the integration can send more when
// that is not everything.
type claimGrant struct {
	verdict domain.SendClaimVerdict
	wait    time.Duration
}

// grantClaim says how many of the requests that are due leave. limit is how many slots are free,
// and run how many transactional emails left since the last marketing one.
func grantClaim(due domain.SendClaimable, rate int64, probe bool, limit, run int) claimGrant {
	availability, stopped := decision.IntegrationAvailability(due.State)
	wanted := min(due.Transactional+due.Marketing, limit)
	switch {
	case availability == decision.AvailabilityStopped:
		return claimGrant{wait: stopped}
	case availability == decision.AvailabilityProbe && !probe:
		return claimGrant{} // the requests were not chosen for a test: the next look chooses one
	case availability == decision.AvailabilityProbe:
		wanted = min(wanted, 1)
	}
	next, granted, wait := decision.TakeTokens(due.State, rate, wanted)
	if granted == 0 {
		return claimGrant{wait: wait}
	}
	verdict := domain.SendClaimVerdict{State: next}
	if availability == decision.AvailabilityProbe {
		verdict.State, verdict.Probe = decision.StartProbe(next), true
	}
	share, _ := shareSlots(granted, run)
	verdict.Transactional = min(share, due.Transactional)
	verdict.Marketing = min(granted-verdict.Transactional, due.Marketing)
	verdict.Transactional = min(granted-verdict.Marketing, due.Transactional)
	return claimGrant{verdict: verdict, wait: wait}
}
