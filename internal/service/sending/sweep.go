package sending

import (
	"context"
	"errors"

	"github.com/Notifuse/notifuse/internal/domain"
)

// sweepBatch is how many requests a sweep looks at.
const sweepBatch = 100

// Sweep ends the requests nobody will send.
type Sweep struct {
	store SweepStore
}

// NewSweep returns a Sweep.
func NewSweep(store SweepStore) *Sweep { return &Sweep{store: store} }

// Run sweeps one batch, and reports whether another one may follow. A request that fails does
// not keep the others from being swept.
func (s *Sweep) Run(ctx context.Context, workspaceID string) (bool, error) {
	ids, err := s.store.SweepCandidates(ctx, workspaceID, sweepBatch)
	if err != nil {
		return false, err
	}
	var failures []error
	for _, id := range ids {
		var state domain.SendSweepState
		var verdict domain.SendSweepVerdict
		err := s.store.SweepRequest(ctx, workspaceID, id, func(read domain.SendSweepState) domain.SendSweepVerdict {
			state, verdict = read, decideSweep(read)
			return verdict
		})
		if err != nil {
			failures = append(failures, err)
			if ctx.Err() != nil {
				break
			}
			continue
		}
		if verdict.Conclusion != nil {
			countAttempt(workspaceID, state.Role, "", *verdict.Conclusion)
		}
	}
	return len(ids) == sweepBatch && len(failures) == 0, errors.Join(failures...)
}

// decideSweep says what becomes of a request read under lock.
func decideSweep(state domain.SendSweepState) domain.SendSweepVerdict {
	switch state.Status {
	case domain.SendRequestStatusQueued, domain.SendRequestStatusRetry, domain.SendRequestStatusPaused:
	case domain.SendRequestStatusClaimed:
		if state.LeaseUntil.After(state.Now) {
			return domain.SendSweepVerdict{} // an attempt holds it
		}
	default:
		return domain.SendSweepVerdict{}
	}
	if state.MessageStatus != domain.MessageStatusPending {
		return domain.SendSweepVerdict{Delete: true} // concluded, or without a history: nothing can be sent
	}
	switch {
	case state.Status == domain.SendRequestStatusPaused, state.Stopped:
		return domain.SendSweepVerdict{}
	case !state.ExpiresAt.After(state.Now):
		return domain.SendSweepVerdict{Conclusion: &domain.SendConclusion{Status: domain.MessageStatusExpired, Cause: domain.NotSentCauseExpired}}
	case state.Status == domain.SendRequestStatusClaimed && state.Attempts >= state.MaxAttempts:
		return domain.SendSweepVerdict{Conclusion: failed(domain.NotSentCauseMaxAttemptsExhausted)}
	}
	return domain.SendSweepVerdict{}
}
