package service

import (
	"context"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/pkg/logger"
)

const (
	// companyBackgroundAttemptsPerPass bounds the background attempts of one pass made while a
	// request of the queue is claimable (K).
	companyBackgroundAttemptsPerPass = 20
	// segmentQueuePause is the pause between two rounds of a pass that has work.
	segmentQueuePause = 100 * time.Millisecond
	// segmentQueueMaxSleep is the longest sleep of a pass with nothing to do.
	segmentQueueMaxSleep = 10 * time.Second
)

// ContactSegmentQueueTaskProcessor handles the execution of contact segment queue processing tasks
// This is a permanent, recurring task that runs for each workspace
type ContactSegmentQueueTaskProcessor struct {
	queueProcessor *ContactSegmentQueueProcessor
	taskRepo       domain.TaskRepository
	logger         logger.Logger
	// background, when set, runs the background work on companies between the batches.
	background      *CompanyBackgroundWorker
	attemptsPerPass int
	sleep           func(time.Duration)
	now             func() time.Time
}

// ContactSegmentQueueTaskOption configures a ContactSegmentQueueTaskProcessor.
type ContactSegmentQueueTaskOption func(*ContactSegmentQueueTaskProcessor)

// WithCompanyBackgroundWorker makes each pass run the background work on companies: one
// attempt before the first batch, then one after each batch while it has work, at most
// companyBackgroundAttemptsPerPass of them while a request of the queue is claimable.
func WithCompanyBackgroundWorker(worker *CompanyBackgroundWorker) ContactSegmentQueueTaskOption {
	return func(p *ContactSegmentQueueTaskProcessor) { p.background = worker }
}

// WithClock sets the clock a pass reads to know how much time it has left.
func WithClock(now func() time.Time) ContactSegmentQueueTaskOption {
	return func(p *ContactSegmentQueueTaskProcessor) { p.now = now }
}

// NewContactSegmentQueueTaskProcessor creates a new contact segment queue task processor
func NewContactSegmentQueueTaskProcessor(
	queueProcessor *ContactSegmentQueueProcessor,
	taskRepo domain.TaskRepository,
	logger logger.Logger,
	opts ...ContactSegmentQueueTaskOption,
) *ContactSegmentQueueTaskProcessor {
	p := &ContactSegmentQueueTaskProcessor{
		queueProcessor:  queueProcessor,
		taskRepo:        taskRepo,
		logger:          logger,
		attemptsPerPass: companyBackgroundAttemptsPerPass,
		sleep:           time.Sleep,
		now:             time.Now,
	}
	for _, opt := range opts {
		opt(p)
	}
	return p
}

// CanProcess returns whether this processor can handle the given task type
func (p *ContactSegmentQueueTaskProcessor) CanProcess(taskType string) bool {
	return taskType == "process_contact_segment_queue"
}

// passBackground is the background work of one pass: the categories that still have work, and
// the attempts counted against K.
type passBackground struct {
	worker *CompanyBackgroundWorker
	pass   *CompanyBackgroundPass
	limit  int
	// counted is the number of attempts made while a request was claimable.
	counted int
	// off: an attempt could not start for lack of time, so the pass makes no other.
	off bool
}

// allowed tells whether the pass may make a background attempt: it has work, and either no
// request is claimable or fewer than K attempts were counted.
func (b *passBackground) allowed(claimable bool) bool {
	return b != nil && !b.off && !b.pass.Empty() && (!claimable || b.counted < b.limit)
}

// try makes one background attempt when one is allowed, and tells whether it ran.
func (b *passBackground) try(ctx context.Context, claimable bool, latest time.Time) bool {
	if ctx.Err() != nil || !b.allowed(claimable) {
		return false
	}
	switch b.worker.Attempt(ctx, b.pass, latest) {
	case domain.CompanyBackgroundEmpty:
		return false
	case domain.CompanyBackgroundNotStarted:
		b.off = true
		return false
	}
	if claimable {
		b.counted++
	}
	return true
}

// segmentQueueIdleSleep is how long a pass with nothing to do sleeps: until the oldest request
// becomes claimable, at least segmentQueuePause and at most segmentQueueMaxSleep.
func segmentQueueIdleSleep(state domain.ContactSegmentQueueClaimState) time.Duration {
	if state.Empty || state.Wait > segmentQueueMaxSleep {
		return segmentQueueMaxSleep
	}
	if state.Wait < segmentQueuePause {
		return segmentQueuePause
	}
	return state.Wait
}

// Process executes the contact segment queue processing task
// This task is permanent and recurring - it always reschedules itself for the next run
// It processes batches continuously until the timeout is reached
func (p *ContactSegmentQueueTaskProcessor) Process(ctx context.Context, task *domain.Task, timeoutAt time.Time) (bool, error) {
	p.logger.WithFields(map[string]interface{}{
		"task_id":      task.ID,
		"workspace_id": task.WorkspaceID,
	}).Info("Processing contact segment queue")

	// Keep track of statistics
	totalProcessed := 0
	batchCount := 0

	// Process batches until we're close to the timeout
	// Leave 5 seconds buffer before timeout to ensure cleanup; a pass stops 6 seconds before
	// it, so that a background attempt, cut at the buffer, still has a second.
	bufferDuration := 5 * time.Second
	stopDuration := 6 * time.Second

	// The background work on companies: one attempt before the first batch, so that a busy
	// queue cannot starve it, then one after each batch while it has work. The first attempt
	// counts against K, as if a request were claimable.
	var background *passBackground
	if p.background != nil {
		background = &passBackground{worker: p.background, pass: p.background.NewPass(task.WorkspaceID), limit: p.attemptsPerPass}
		background.try(ctx, true, timeoutAt.Add(-bufferDuration))
	}

	for {
		// Check if we're approaching the timeout
		if p.now().Add(stopDuration).After(timeoutAt) {
			p.logger.WithFields(map[string]interface{}{
				"task_id":         task.ID,
				"workspace_id":    task.WorkspaceID,
				"batch_count":     batchCount,
				"total_processed": totalProcessed,
			}).Info("Approaching timeout, stopping queue processing")
			break
		}

		// Check if context is done
		if ctx.Err() != nil {
			p.logger.WithFields(map[string]interface{}{
				"task_id":      task.ID,
				"workspace_id": task.WorkspaceID,
				"error":        ctx.Err().Error(),
			}).Info("Context cancelled, stopping queue processing")
			break
		}

		// Process the queue for this workspace (one batch)
		processedCount, err := p.queueProcessor.ProcessQueue(ctx, task.WorkspaceID)
		if err != nil {
			p.logger.WithFields(map[string]interface{}{
				"task_id":      task.ID,
				"workspace_id": task.WorkspaceID,
				"error":        err.Error(),
			}).Error("Failed to process contact segment queue batch")
			// Don't fail the task - just log the error and continue to next batch
		}

		// When does the next request become claimable? Requests wait the claim delay first,
		// so a queue holding only recent ones has nothing to claim yet.
		claim, err := p.queueProcessor.NextClaimable(ctx, task.WorkspaceID)
		if err != nil {
			p.logger.WithFields(map[string]interface{}{
				"task_id":      task.ID,
				"workspace_id": task.WorkspaceID,
				"error":        err.Error(),
			}).Warn("Failed to read when the segment queue has a claimable request")
			// Without it the pass cannot tell whether to wait, so it stops to be safe
			break
		}

		batchCount++
		totalProcessed += processedCount

		claimable := claim.Claimable()
		if background.try(ctx, claimable, timeoutAt.Add(-bufferDuration)) || claimable {
			// Small delay between batches to avoid hammering the database
			p.sleep(segmentQueuePause)
			continue
		}

		// Nothing to claim and no background attempt allowed: sleep until the oldest request
		// becomes claimable, if the pass has that time plus the buffer left.
		wait := segmentQueueIdleSleep(claim)
		if p.now().Add(wait + bufferDuration).After(timeoutAt) {
			break
		}
		p.sleep(wait)
		if background != nil {
			background.pass.MarkNonEmpty()
		}
	}

	// This is a permanent recurring task - return false with progress to keep it as "pending"
	// This allows it to be picked up again on the next cron run
	// The task's NextRunAfter is set to NOW in the EnsureTask function, so it's immediately available
	task.Progress = 0 // Reset progress for next run
	return false, nil // false = task is not complete, will be marked as "pending" and re-run
}
