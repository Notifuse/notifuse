package sending

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"go.opencensus.io/tag"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service/sending/decision"
	"github.com/Notifuse/notifuse/pkg/logger"
)

const (
	// effectsBatch is how many effects a worker takes at once.
	effectsBatch = 50

	minEffectDelay = 10 * time.Second
	maxEffectDelay = time.Hour

	// alertTimeout is how long new emails to the owners may start, and effectWriteTimeout bounds what is
	// written after them, or after an effect that failed. A stopping server waits for both.
	alertTimeout       = 20 * time.Second
	effectWriteTimeout = 5 * time.Second
)

// appliedEffects are the kinds of effects this version knows how to carry out. The others wait.
var appliedEffects = []domain.SendEffectKind{domain.SendEffectKindTimelineEvent, domain.SendEffectKindOutgoingWebhook, domain.SendEffectKindChainDownAlert,
	domain.SendEffectKindAutomationExitOnReply, domain.SendEffectKindBroadcastAnnotation, domain.SendEffectKindBroadcastFinishedWebhook}

// Effects carries out the side effects of sending: the timeline, the outgoing webhooks, the marks of
// the broadcasts on the charts, the alerts to the owners and the exit of the journeys whose contact
// replied.
type Effects struct {
	store     EffectStore
	owners    Owners
	logger    logger.Logger
	abandoned atomic.Int64
	// alerts counts the emails to the owners that are leaving.
	alerts sync.WaitGroup
}

// NewEffects returns an Effects.
func NewEffects(store EffectStore, owners Owners, logger logger.Logger) *Effects {
	return &Effects{store: store, owners: owners, logger: logger}
}

// Wait waits for the alerts that are leaving.
func (e *Effects) Wait() { e.alerts.Wait() }

// Abandoned counts the effects given up since this server started.
func (e *Effects) Abandoned() int64 { return e.abandoned.Load() }

// Run carries out one batch, and reports whether it was full: others are then due already.
func (e *Effects) Run(ctx context.Context, workspaceID string) (bool, error) {
	effects, err := e.store.ClaimEffects(ctx, workspaceID, appliedEffects, effectsBatch)
	if err != nil {
		return false, err
	}
	full := len(effects) == effectsBatch
	effects = e.applyTogether(ctx, workspaceID, effects)
	for _, effect := range effects {
		if ctx.Err() != nil {
			break // the lease of the others ends by itself
		}
		if effect.Kind == domain.SendEffectKindChainDownAlert {
			// A slow mail server must not hold the emails of the workspace.
			e.alerts.Add(1)
			go func() {
				defer e.alerts.Done()
				e.alert(context.WithoutCancel(ctx), workspaceID, effect)
			}()
			continue
		}
		err := e.store.ApplyEffect(ctx, workspaceID, effect)
		if errors.Is(err, domain.ErrSendingDraining) {
			return false, err // the others are refused too, until the workspace is upgraded
		}
		if err != nil && !errors.Is(err, domain.ErrSendLeaseLost) {
			// With a time of its own: an effect that is too long for its step has to wait too.
			writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), effectWriteTimeout)
			e.postpone(writeCtx, workspaceID, effect, err)
			cancel()
		}
	}
	return full, nil
}

// applyTogether carries out at once the effects that are only rows to write, and returns those that
// are left. One that fails makes all of them go one by one, where it waits alone.
func (e *Effects) applyTogether(ctx context.Context, workspaceID string, effects []domain.SendEffect) (left []domain.SendEffect) {
	var together []domain.SendEffect
	for _, effect := range effects {
		if effect.Kind == domain.SendEffectKindTimelineEvent || effect.Kind == domain.SendEffectKindOutgoingWebhook {
			together = append(together, effect)
		} else {
			left = append(left, effect)
		}
	}
	if len(together) < 2 || e.store.ApplyEffects(ctx, workspaceID, together) != nil {
		return effects
	}
	return left
}

// alert tells the owners that a chain is down, unless it works again. When this server stops
// before the effect ends, they are told twice.
func (e *Effects) alert(ctx context.Context, workspaceID string, effect domain.SendEffect) {
	tellCtx, cancel := context.WithTimeout(ctx, alertTimeout)
	defer cancel()
	outage, err := e.store.ChainAlert(tellCtx, workspaceID, effect)
	if err == nil && !outage.Over {
		err = e.owners.ChainDown(tellCtx, workspaceID, outage.Role)
	}
	// With a time of its own: the owners may have used all of theirs.
	writeCtx, cancel := context.WithTimeout(ctx, effectWriteTimeout)
	defer cancel()
	if err == nil {
		err = e.store.FinishEffect(writeCtx, workspaceID, effect)
	}
	if err != nil && !errors.Is(err, domain.ErrSendLeaseLost) {
		e.postpone(writeCtx, workspaceID, effect, err)
	}
}

// postpone makes a failed effect wait, or gives it up when it is too old.
func (e *Effects) postpone(ctx context.Context, workspaceID string, effect domain.SendEffect, cause error) {
	log := e.logger.WithFields(map[string]interface{}{
		"workspace_id": workspaceID, "effect_id": effect.ID, "kind": string(effect.Kind), "attempt": effect.Attempts, "error": cause.Error(),
	})
	var err error
	if decision.EffectAbandoned(effect.Kind, effect.Age) {
		if err = e.store.AbandonEffect(ctx, workspaceID, effect); err == nil {
			e.abandoned.Add(1)
			count(effectsAbandoned, 1, tag.Upsert(workspaceTag, workspaceID), tag.Upsert(reasonTag, string(effect.Kind)))
			log.Error("An effect of an email was given up")
		}
	} else {
		if err = e.store.RetryEffect(ctx, workspaceID, effect, effectDelay(effect.Attempts)); err == nil {
			log.Warn("An effect of an email failed, it is tried again later")
		}
	}
	if err != nil && !errors.Is(err, domain.ErrSendLeaseLost) {
		log.WithField("write_error", err.Error()).Warn("A failed effect could not be put back, it is tried again when its lease ends")
	}
}

// effectDelay returns how long an effect waits after attempts attempts.
func effectDelay(attempts int) time.Duration {
	delay := minEffectDelay
	for i := 1; i < attempts && delay < maxEffectDelay; i++ {
		delay *= 2
	}
	return min(delay, maxEffectDelay)
}
