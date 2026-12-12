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
	// DefaultCompanyBackgroundAttemptTimeout (D) bounds each category's try within a background
	// attempt: an attempt whose first category turns out empty tries the other with a deadline of
	// its own, so it can last up to twice D. The pass's latest still cuts both.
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

// companyBackgroundCategory is a kind of background work on companies.
type companyBackgroundCategory int

const (
	// companyCategoryDeletion removes the links of companies being deleted, then their rows.
	companyCategoryDeletion companyBackgroundCategory = iota
	// companyCategoryFanOut queues the contacts of changed companies for their segments.
	companyCategoryFanOut
	companyCategoryCount
)

func (c companyBackgroundCategory) other() companyBackgroundCategory {
	return (c + 1) % companyCategoryCount
}

func (c companyBackgroundCategory) String() string {
	if c == companyCategoryFanOut {
		return "fan-out"
	}
	return "deletion"
}

// companyBackgroundState is what the worker keeps between passes for one workspace: where the
// round robin of each category stands, which category the next attempt tries first, and how
// many attempts in a row each company had abandoned. It is lost at a restart, which only
// delays work.
type companyBackgroundState struct {
	deletionCursor *domain.CompanyDeletionCursor
	fanOutCursor   *string
	next           companyBackgroundCategory
	abandons       [companyCategoryCount]map[string]int
}

// CompanyBackgroundWorker runs the background work on companies, one attempt at a time,
// inside the segment queue task: the deletion of companies, in batches of links, and the
// fan-out of a changed company to its contacts' segments, in turn.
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

// AttemptTimeout is how long one background attempt may run.
func (w *CompanyBackgroundWorker) AttemptTimeout() time.Duration { return w.attemptTimeout }

// CompanyBackgroundPass is the background work of one pass of the segment queue task for
// one workspace: for each category, whether it was found empty, whether it is stopped for the
// pass, and the companies abandoned in this pass, which it does not try again.
type CompanyBackgroundPass struct {
	workspaceID string
	empty       [companyCategoryCount]bool
	stopped     [companyCategoryCount]bool
	abandoned   [companyCategoryCount][]string
}

// NewPass starts the background work of a pass: every category is marked non-empty.
func (w *CompanyBackgroundWorker) NewPass(workspaceID string) *CompanyBackgroundPass {
	return &CompanyBackgroundPass{workspaceID: workspaceID}
}

func (p *CompanyBackgroundPass) usable(c companyBackgroundCategory) bool {
	return !p.empty[c] && !p.stopped[c]
}

// Empty reports whether no category can be worked on any more in this pass: each was found
// empty or is stopped.
func (p *CompanyBackgroundPass) Empty() bool {
	for c := companyBackgroundCategory(0); c < companyCategoryCount; c++ {
		if p.usable(c) {
			return false
		}
	}
	return true
}

// MarkNonEmpty marks every category non-empty again, after the task slept. A category stopped
// for the pass stays stopped.
func (p *CompanyBackgroundPass) MarkNonEmpty() {
	p.empty = [companyCategoryCount]bool{}
}

func (w *CompanyBackgroundWorker) state(workspaceID string) *companyBackgroundState {
	s, ok := w.states[workspaceID]
	if !ok {
		s = &companyBackgroundState{}
		w.states[workspaceID] = s
	}
	return s
}

// categoryAttempt is the result of one attempt in one category.
type categoryAttempt struct {
	outcome domain.CompanyBackgroundOutcome
	// tried is the company the attempt took, empty when it took none.
	tried string
	err   error
}

// Attempt runs one background attempt of the pass. Each category it tries gets a deadline of the
// attempt timeout, cut to what remains before latest, so an attempt can last up to twice the
// timeout when its first category is empty. It tries the workspace's category whose turn it is, and the
// other one when that one is empty or stopped; the turn then passes to the other category. An
// attempt that cannot get companyBackgroundMinAttempt does not start. An empty attempt marks
// its category empty for the pass; an attempt abandoned before it took a company (the
// workspace's database could not be reached) stops its category for the pass.
func (w *CompanyBackgroundWorker) Attempt(ctx context.Context, pass *CompanyBackgroundPass, latest time.Time) domain.CompanyBackgroundOutcome {
	if pass.Empty() {
		return domain.CompanyBackgroundEmpty
	}

	w.mu.Lock()
	first := w.state(pass.workspaceID).next
	w.mu.Unlock()

	for _, category := range []companyBackgroundCategory{first, first.other()} {
		if !pass.usable(category) {
			continue
		}
		timeout := w.attemptTimeout
		if left := time.Until(latest); left < timeout {
			timeout = left
		}
		if timeout < companyBackgroundMinAttempt {
			return domain.CompanyBackgroundNotStarted
		}
		result := w.attemptCategory(ctx, pass, category, timeout)
		switch result.outcome {
		case domain.CompanyBackgroundEmpty:
			pass.empty[category] = true
			continue
		case domain.CompanyBackgroundNotStarted:
			return result.outcome
		}
		w.mu.Lock()
		w.state(pass.workspaceID).next = category.other()
		w.mu.Unlock()
		return result.outcome
	}
	return domain.CompanyBackgroundEmpty
}

// attemptCategory runs one attempt in category and records what it did: the round robin's
// pointer, the abandons in a row, the companies abandoned in the pass.
func (w *CompanyBackgroundWorker) attemptCategory(ctx context.Context, pass *CompanyBackgroundPass, category companyBackgroundCategory, timeout time.Duration) categoryAttempt {
	attemptCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	statementTimeout := w.attemptTimeout + companyBackgroundStatementSlack

	var result categoryAttempt
	w.mu.Lock()
	state := w.state(pass.workspaceID)
	deletionCursor, fanOutCursor := state.deletionCursor, state.fanOutCursor
	w.mu.Unlock()

	switch category {
	case companyCategoryDeletion:
		attempt, err := w.repo.RunCompanyDeletionAttempt(attemptCtx, pass.workspaceID, deletionCursor, pass.abandoned[category], statementTimeout)
		result = categoryAttempt{outcome: attempt.Outcome, err: err}
		if attempt.Tried != nil {
			result.tried = attempt.Tried.ID
			w.mu.Lock()
			w.state(pass.workspaceID).deletionCursor = attempt.Tried
			w.mu.Unlock()
		}
	case companyCategoryFanOut:
		attempt, err := w.repo.RunCompanyFanOutAttempt(attemptCtx, pass.workspaceID, fanOutCursor, pass.abandoned[category], statementTimeout)
		result = categoryAttempt{outcome: attempt.Outcome, err: err}
		if attempt.Tried != nil {
			result.tried = *attempt.Tried
			w.mu.Lock()
			w.state(pass.workspaceID).fanOutCursor = attempt.Tried
			w.mu.Unlock()
		}
	}

	switch result.outcome {
	case domain.CompanyBackgroundDone, domain.CompanyBackgroundEmpty, domain.CompanyBackgroundAbandoned, domain.CompanyBackgroundNotStarted:
	default:
		// An outcome the worker does not know is taken as abandoned, so that the company is
		// skipped for the rest of the pass rather than tried in a loop.
		w.logger.WithFields(map[string]interface{}{"workspace_id": pass.workspaceID, "category": category.String(), "outcome": string(result.outcome)}).
			Error("Company background attempt returned an unknown outcome")
		result.outcome = domain.CompanyBackgroundAbandoned
	}

	consecutive := 0
	if result.tried != "" {
		w.mu.Lock()
		state := w.state(pass.workspaceID)
		switch result.outcome {
		case domain.CompanyBackgroundAbandoned:
			if state.abandons[category] == nil {
				state.abandons[category] = map[string]int{}
			}
			state.abandons[category][result.tried]++
			consecutive = state.abandons[category][result.tried]
		case domain.CompanyBackgroundDone:
			delete(state.abandons[category], result.tried)
		}
		w.mu.Unlock()
	}
	if result.outcome == domain.CompanyBackgroundAbandoned {
		if result.tried != "" {
			pass.abandoned[category] = append(pass.abandoned[category], result.tried)
		} else {
			pass.stopped[category] = true
		}
	}
	if result.err != nil {
		w.logAttemptError(attemptCtx, pass, category, result, consecutive)
	}
	return result
}

func (w *CompanyBackgroundWorker) logAttemptError(attemptCtx context.Context, pass *CompanyBackgroundPass, category companyBackgroundCategory, result categoryAttempt, consecutive int) {
	fields := map[string]interface{}{"workspace_id": pass.workspaceID, "category": category.String(), "outcome": string(result.outcome), "error": result.err.Error()}
	if result.tried != "" {
		fields["company_id"] = result.tried
	}
	if consecutive > 0 {
		fields["consecutive_abandons"] = consecutive
	}
	cause := "error"
	var pqErr *pq.Error
	if attemptCtx.Err() != nil || errors.Is(result.err, domain.ErrCompanyBackgroundTooLate) {
		cause = "deadline"
	} else if errors.As(result.err, &pqErr) && pqErr.Code == "40P01" {
		cause = "deadlock"
	}
	fields["cause"] = cause
	name := "Company deletion"
	if category == companyCategoryFanOut {
		name = "Company fan-out"
	}
	log := w.logger.WithFields(fields)
	switch {
	case result.outcome == domain.CompanyBackgroundNotStarted:
		log.Warn(name + " attempt did not start: too little time left in the pass")
	case consecutive > companyBackgroundAbandonErrorThreshold:
		log.Error(name + " keeps being abandoned")
	case cause == "deadline":
		log.Warn(name + " attempt reached its deadline")
	case cause == "deadlock":
		log.Warn(name + " attempt kept meeting deadlocks")
	case result.tried == "":
		log.Error(name + " attempt could not take a company; the category stops for this pass")
	default:
		log.Error(name + " attempt failed")
	}
}
