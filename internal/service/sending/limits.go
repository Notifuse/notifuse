package sending

import (
	"context"
	"sync"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service/sending/decision"
)

// limits keeps for a moment what the integrations with a cap sent: it is asked for at each
// claim, and moves slowly next to a cap.
type limits struct {
	store IntegrationStore

	mu    sync.Mutex
	known map[slotKey]knownUsage
}

type knownUsage struct {
	sent   domain.IntegrationUsage
	month  time.Time
	readAt time.Time
}

func newLimits(store IntegrationStore) *limits {
	return &limits{store: store, known: map[slotKey]knownUsage{}}
}

// remaining returns how many emails each integration may still send before one of its caps.
func (l *limits) remaining(ctx context.Context, workspace *domain.Workspace, integrations []*domain.Integration) (map[string]int64, error) {
	now, month := time.Now(), monthStart(workspace)
	left := map[string]int64{}
	var stale []string
	l.mu.Lock()
	for _, integration := range integrations {
		if !hasCap(integration) {
			left[integration.ID] = decision.NoCap
			continue
		}
		known, read := l.known[slotKey{workspace.ID, integration.ID}]
		left[integration.ID] = capRemaining(integration, known.sent)
		if !read || !known.month.Equal(month) || decision.CapUsageStale(now.Sub(known.readAt), left[integration.ID], integration.SendRate()) {
			stale = append(stale, integration.ID)
		}
	}
	l.mu.Unlock()
	if len(stale) == 0 {
		return left, nil
	}
	usage, err := l.store.IntegrationUsage(ctx, workspace.ID, stale, month)
	if err != nil {
		return nil, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, id := range stale {
		l.known[slotKey{workspace.ID, id}] = knownUsage{sent: usage[id], month: month, readAt: now}
		left[id] = capRemaining(workspace.GetIntegrationByID(id), usage[id])
	}
	return left, nil
}

func hasCap(integration *domain.Integration) bool {
	settings := integration.SendingSettings()
	return settings.Cap24h > 0 || settings.CapMonth > 0
}

func capRemaining(integration *domain.Integration, sent domain.IntegrationUsage) int64 {
	settings := integration.SendingSettings()
	return decision.CapRemaining(decision.CapUsage{Sent24h: sent.Sent24h, Cap24h: settings.Cap24h, SentMonth: sent.SentMonth, CapMonth: settings.CapMonth})
}

// monthStart returns when the current month began for a workspace.
func monthStart(workspace *domain.Workspace) time.Time {
	zone, err := time.LoadLocation(workspace.Settings.Timezone)
	if err != nil {
		zone = time.UTC
	}
	return decision.MonthStart(time.Now(), zone)
}

// readyPlaces tells which integrations of a chain take the emails that follow it.
func readyPlaces(chain []*domain.Integration, states map[string]domain.IntegrationState, left map[string]int64) []bool {
	ready := make([]bool, len(chain))
	for i, integration := range chain {
		availability, _ := decision.IntegrationAvailability(states[integration.ID])
		ready[i] = availability == decision.AvailabilityReady && !integration.SendingSettings().Disabled && left[integration.ID] > 0
	}
	return ready
}

func integrationIDs(integrations []*domain.Integration) []string {
	ids := make([]string, len(integrations))
	for i, integration := range integrations {
		ids[i] = integration.ID
	}
	return ids
}
