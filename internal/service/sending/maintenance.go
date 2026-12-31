package sending

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"go.opencensus.io/tag"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/pkg/logger"
)

// MaintenanceConfig bounds what a Maintenance does. A zero field takes its default.
type MaintenanceConfig struct {
	// Interval is how long a table is left alone once it was purged.
	Interval time.Duration
	// Budget is how long one run lasts: the slice under way when it is over is the last one.
	Budget time.Duration
	// Slice is how many rows are deleted at once.
	Slice int
	// StepTimeout bounds one slice.
	StepTimeout time.Duration
}

func (c MaintenanceConfig) withDefaults() MaintenanceConfig {
	if c.Interval == 0 {
		c.Interval = time.Hour
	}
	if c.Budget == 0 {
		c.Budget = 500 * time.Millisecond
	}
	if c.Slice == 0 {
		c.Slice = 2500
	}
	if c.StepTimeout == 0 {
		c.StepTimeout = 15 * time.Second
	}
	return c
}

// Maintenance deletes the rows of the engine that nothing needs any more, a little at each run.
type Maintenance struct {
	store  MaintenanceStore
	logger logger.Logger
	config MaintenanceConfig

	mu     sync.Mutex
	passes map[string]*purgePass
}

// purgePass is where the purge of a workspace is.
type purgePass struct {
	// left are the tables to purge, in this order.
	left []domain.SendPurge
	// next is when each of the others is purged again: one that never ends does not keep them waiting.
	next map[domain.SendPurge]time.Time
}

// NewMaintenance returns a Maintenance.
func NewMaintenance(store MaintenanceStore, logger logger.Logger, config MaintenanceConfig) *Maintenance {
	return &Maintenance{store: store, logger: logger, config: config.withDefaults(), passes: map[string]*purgePass{}}
}

// Run goes on with the purge of a workspace. It must not run twice at once for the same one. A table that
// fails waits for its next turn, and the others do not wait for it.
func (m *Maintenance) Run(ctx context.Context, workspaceID string) {
	m.mu.Lock()
	pass := m.passes[workspaceID]
	if pass == nil {
		pass = &purgePass{next: map[domain.SendPurge]time.Time{}}
		m.passes[workspaceID] = pass
	}
	m.mu.Unlock()

	for _, purge := range domain.SendPurges {
		if !slices.Contains(pass.left, purge) && !time.Now().Before(pass.next[purge]) {
			pass.left = append(pass.left, purge)
		}
	}
	for start := time.Now(); len(pass.left) > 0; {
		purge := pass.left[0]
		stepCtx, cancel := context.WithTimeout(ctx, m.config.StepTimeout)
		deleted, more, err := m.store.Purge(stepCtx, workspaceID, purge, m.config.Slice)
		cancel()
		if deleted > 0 {
			count(rowsPurged, deleted, tag.Upsert(workspaceTag, workspaceID), tag.Upsert(tableTag, string(purge)))
		}
		switch {
		case ctx.Err() != nil, errors.Is(err, domain.ErrSendingDraining):
			return // it goes on from there
		case err != nil:
			m.logger.WithFields(map[string]interface{}{"workspace_id": workspaceID, "table": string(purge), "error": err.Error()}).
				Error("Failed to purge a table of the sending engine, it is tried again later")
		}
		over := time.Since(start) >= m.config.Budget
		switch {
		case !more:
			pass.left = pass.left[1:]
			pass.next[purge] = time.Now().Add(m.config.Interval)
		case over:
			pass.left = append(pass.left[1:], purge) // a large one does not hold the others
		}
		if over {
			break
		}
	}
}
