package service

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/lib/pq"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/pkg/logger"
)

const (
	// DefaultCompanyBackgroundAttemptTimeout bounds one background attempt (D).
	DefaultCompanyBackgroundAttemptTimeout = 2 * time.Second
	// companyBackgroundStatementSlack is added to D for the server-side statement timeout,
	// which only plays when the cancellation of a statement does not reach the server.
	companyBackgroundStatementSlack = 3 * time.Second
	// companyBackgroundMinAttempt is the least time an attempt starts with.
	companyBackgroundMinAttempt = 100 * time.Millisecond
	// companyBackgroundAbandonErrorThreshold is how many abandons in a row of one company
	// stay warnings; each one past it is logged as an error.
	companyBackgroundAbandonErrorThreshold = 10
)

// companyBackgroundState is what the worker keeps between passes for one workspace: where
// the round robin of deletions stands, and how many attempts in a row each company had
// abandoned. It is lost at a restart, which only delays work.
type companyBackgroundState struct {
	deletionCursor *domain.CompanyDeletionCursor
	abandons       map[string]int
}

// CompanyBackgroundWorker runs the background work on companies, one attempt at a time,
// inside the segment queue task: today the deletion of companies, in batches of links.
type CompanyBackgroundWorker struct {
	repo           domain.CompanyBackgroundRepository
	logger         logger.Logger
	attemptTimeout time.Duration

	mu     sync.Mutex
	states map[string]*companyBackgroundState
}

// NewCompanyBackgroundWorker returns a worker whose attempts last at most attemptTimeout
// (DefaultCompanyBackgroundAttemptTimeout when zero).
func NewCompanyBackgroundWorker(repo domain.CompanyBackgroundRepository, logger logger.Logger, attemptTimeout time.Duration) *CompanyBackgroundWorker {
	if attemptTimeout <= 0 {
		attemptTimeout = DefaultCompanyBackgroundAttemptTimeout
	}
	return &CompanyBackgroundWorker{repo: repo, logger: logger, attemptTimeout: attemptTimeout, states: map[string]*companyBackgroundState{}}
}

// CompanyBackgroundPass is the background work of one pass of the segment queue task for
// one workspace: which categories were found empty, and the companies abandoned in this
// pass, which it does not try again.
type CompanyBackgroundPass struct {
	workspaceID        string
	deletionsEmpty     bool
	abandonedDeletions []string
}

// NewPass starts the background work of a pass: every category is marked non-empty.
func (w *CompanyBackgroundWorker) NewPass(workspaceID string) *CompanyBackgroundPass {
	return &CompanyBackgroundPass{workspaceID: workspaceID}
}

// Empty reports whether every category was found empty in this pass.
func (p *CompanyBackgroundPass) Empty() bool { return p.deletionsEmpty }

// MarkNonEmpty marks every category non-empty again, after the task slept.
func (p *CompanyBackgroundPass) MarkNonEmpty() { p.deletionsEmpty = false }

func (w *CompanyBackgroundWorker) state(workspaceID string) *companyBackgroundState {
	s, ok := w.states[workspaceID]
	if !ok {
		s = &companyBackgroundState{}
		w.states[workspaceID] = s
	}
	return s
}

// Attempt runs one background attempt of the pass, with a deadline of the attempt timeout,
// cut to what remains before latest. An attempt that cannot get companyBackgroundMinAttempt
// is abandoned without starting. An empty attempt marks its category empty for the pass.
func (w *CompanyBackgroundWorker) Attempt(ctx context.Context, pass *CompanyBackgroundPass, latest time.Time) domain.CompanyBackgroundOutcome {
	if pass.deletionsEmpty {
		return domain.CompanyBackgroundEmpty
	}
	timeout := w.attemptTimeout
	if left := time.Until(latest); left < timeout {
		timeout = left
	}
	if timeout < companyBackgroundMinAttempt {
		return domain.CompanyBackgroundAbandoned
	}

	w.mu.Lock()
	cursor := w.state(pass.workspaceID).deletionCursor
	w.mu.Unlock()

	attemptCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	result, err := w.repo.RunCompanyDeletionAttempt(attemptCtx, pass.workspaceID, cursor, pass.abandonedDeletions, w.attemptTimeout+companyBackgroundStatementSlack)

	consecutive := 0
	if result.Tried != nil {
		w.mu.Lock()
		state := w.state(pass.workspaceID)
		state.deletionCursor = result.Tried
		switch result.Outcome {
		case domain.CompanyBackgroundAbandoned:
			if state.abandons == nil {
				state.abandons = map[string]int{}
			}
			state.abandons[result.Tried.ID]++
			consecutive = state.abandons[result.Tried.ID]
		case domain.CompanyBackgroundDone:
			delete(state.abandons, result.Tried.ID)
		}
		w.mu.Unlock()
	}
	switch result.Outcome {
	case domain.CompanyBackgroundEmpty:
		pass.deletionsEmpty = true
	case domain.CompanyBackgroundAbandoned:
		if result.Tried != nil {
			pass.abandonedDeletions = append(pass.abandonedDeletions, result.Tried.ID)
		}
	}
	if err != nil {
		fields := map[string]interface{}{"workspace_id": pass.workspaceID, "outcome": string(result.Outcome), "error": err.Error()}
		if result.Tried != nil {
			fields["company_id"] = result.Tried.ID
		}
		if consecutive > 0 {
			fields["consecutive_abandons"] = consecutive
		}
		cause := "error"
		var pqErr *pq.Error
		if attemptCtx.Err() != nil || errors.Is(err, domain.ErrCompanyBackgroundTooLate) {
			cause = "deadline"
		} else if errors.As(err, &pqErr) && pqErr.Code == "40P01" {
			cause = "deadlock"
		}
		fields["cause"] = cause
		switch {
		case consecutive > companyBackgroundAbandonErrorThreshold:
			w.logger.WithFields(fields).Error("Company deletion keeps being abandoned")
		case cause == "deadline":
			w.logger.WithFields(fields).Warn("Company deletion attempt reached its deadline")
		case cause == "deadlock":
			w.logger.WithFields(fields).Warn("Company deletion attempt kept meeting deadlocks")
		default:
			w.logger.WithFields(fields).Error("Company deletion attempt failed")
		}
	}
	return result.Outcome
}
