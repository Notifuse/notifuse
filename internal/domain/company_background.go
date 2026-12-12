package domain

import (
	"context"
	"errors"
	"time"
)

// CompanyDeleteBatchSize is how many links one deletion attempt removes.
const CompanyDeleteBatchSize = 500

// ErrCompanyBackgroundTooLate: too little time was left before the attempt's deadline to
// start a transaction, so the attempt is abandoned as if its deadline had passed.
var ErrCompanyBackgroundTooLate = errors.New("too little time left before the attempt's deadline")

// CompanyBackgroundOutcome is the result of one background attempt.
type CompanyBackgroundOutcome string

const (
	// CompanyBackgroundDone: a batch or a finalization was committed.
	CompanyBackgroundDone CompanyBackgroundOutcome = "done"
	// CompanyBackgroundEmpty: nothing free to work on in the category, even from the start.
	CompanyBackgroundEmpty CompanyBackgroundOutcome = "empty"
	// CompanyBackgroundAbandoned: the attempt's deadline passed, or it kept deadlocking, or
	// it failed; it removed no link and deleted no company.
	CompanyBackgroundAbandoned CompanyBackgroundOutcome = "abandoned"
	// CompanyBackgroundNotStarted: too little time was left to start the attempt's first
	// transaction; nothing was tried.
	CompanyBackgroundNotStarted CompanyBackgroundOutcome = "not_started"
)

// CompanyFanOutBatchSize is how many contacts one fan-out attempt queues for their segments.
const CompanyFanOutBatchSize = 500

// CompanyFanOutAttempt is what one fan-out attempt did.
type CompanyFanOutAttempt struct {
	Outcome CompanyBackgroundOutcome
	// Tried is the id of the company the attempt took, which the round robin moves to whatever
	// the outcome; nil when nothing was taken.
	Tried *string
	// Selected counts the contacts of the committed batch. Those already queued keep their
	// request, so fewer queue rows may have been written.
	Selected int
	// SweepDone: the batch was the last of the company's sweep, whose cursor is cleared.
	SweepDone bool
}

// CompanyDeletionCursor is where the round robin over the companies being deleted stands:
// the last company tried, by (deleting_at, id).
type CompanyDeletionCursor struct {
	DeletingAt time.Time
	ID         string
}

// CompanyDeletionAttempt is what one deletion attempt did.
type CompanyDeletionAttempt struct {
	Outcome CompanyBackgroundOutcome
	// Tried is the company the attempt took, which the cursor moves to whatever the
	// outcome; nil when the outcome is empty.
	Tried *CompanyDeletionCursor
	// LinksRemoved counts the links the committed batch removed.
	LinksRemoved int
	// Finalized: the company had no link left and its row was deleted.
	Finalized bool
}

// CompanyBackgroundRepository runs the background work on companies.
//
//go:generate mockgen -destination mocks/mock_company_background_repository.go -package mocks github.com/Notifuse/notifuse/internal/domain CompanyBackgroundRepository
type CompanyBackgroundRepository interface {
	// RunCompanyDeletionAttempt takes the next company being deleted after the cursor (from
	// the start when none is left after it), skipping those in skip and those another worker
	// holds, and removes a batch of its links, or deletes its row when it has none left.
	// The context's deadline bounds the whole attempt; statementTimeout bounds each
	// statement on the server, should the cancellation not reach it. The error, when not
	// nil, explains an abandoned attempt.
	RunCompanyDeletionAttempt(ctx context.Context, workspaceID string, after *CompanyDeletionCursor, skip []string, statementTimeout time.Duration) (CompanyDeletionAttempt, error)
	// RunCompanyFanOutAttempt takes the next company, by id after the round robin's pointer
	// (from the start when none is left after it), whose segments must be recomputed and that
	// is not being deleted, skipping those in skip and those another worker holds, and queues
	// a batch of its contacts for their segments. The context's deadline and statementTimeout
	// bound it as for a deletion attempt.
	RunCompanyFanOutAttempt(ctx context.Context, workspaceID string, after *string, skip []string, statementTimeout time.Duration) (CompanyFanOutAttempt, error)
}
