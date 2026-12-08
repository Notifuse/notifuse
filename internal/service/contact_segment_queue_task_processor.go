package service

import (
	"context"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/pkg/logger"
)

// companyBackgroundAttemptsPerPass bounds the background attempts of one pass (K), the
// empty ones left out.
const companyBackgroundAttemptsPerPass = 20

// ContactSegmentQueueTaskProcessor handles the execution of contact segment queue processing tasks
// This is a permanent, recurring task that runs for each workspace
type ContactSegmentQueueTaskProcessor struct {
	queueProcessor *ContactSegmentQueueProcessor
	taskRepo       domain.TaskRepository
	logger         logger.Logger
	// background, when set, runs the background work on companies between the batches.
	background *CompanyBackgroundWorker
	sleep      func(time.Duration)
}

// ContactSegmentQueueTaskOption configures a ContactSegmentQueueTaskProcessor.
type ContactSegmentQueueTaskOption func(*ContactSegmentQueueTaskProcessor)

// WithCompanyBackgroundWorker makes each pass run the background work on companies: one
// attempt before the first batch, then one after each batch, at most
// companyBackgroundAttemptsPerPass per pass.
func WithCompanyBackgroundWorker(worker *CompanyBackgroundWorker) ContactSegmentQueueTaskOption {
	return func(p *ContactSegmentQueueTaskProcessor) { p.background = worker }
}

// NewContactSegmentQueueTaskProcessor creates a new contact segment queue task processor
func NewContactSegmentQueueTaskProcessor(
	queueProcessor *ContactSegmentQueueProcessor,
	taskRepo domain.TaskRepository,
	logger logger.Logger,
	opts ...ContactSegmentQueueTaskOption,
) *ContactSegmentQueueTaskProcessor {
	p := &ContactSegmentQueueTaskProcessor{
		queueProcessor: queueProcessor,
		taskRepo:       taskRepo,
		logger:         logger,
		sleep:          time.Sleep,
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
	// queue cannot starve it, then one after each batch, at most K per pass.
	var pass *CompanyBackgroundPass
	attempts := 0
	background := func() {
		if pass == nil || pass.Empty() || attempts >= companyBackgroundAttemptsPerPass || ctx.Err() != nil {
			return
		}
		if p.background.Attempt(ctx, pass, timeoutAt.Add(-bufferDuration)) != domain.CompanyBackgroundEmpty {
			attempts++
		}
	}
	if p.background != nil {
		pass = p.background.NewPass(task.WorkspaceID)
		background()
	}

	for {
		// Check if we're approaching the timeout
		if time.Now().Add(stopDuration).After(timeoutAt) {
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

		// Get queue size to check if we should continue
		queueSize, err := p.queueProcessor.GetQueueSize(ctx, task.WorkspaceID)
		if err != nil {
			p.logger.WithFields(map[string]interface{}{
				"task_id":      task.ID,
				"workspace_id": task.WorkspaceID,
				"error":        err.Error(),
			}).Warn("Failed to get queue size")
			// If we can't get queue size, stop processing to be safe
			break
		}

		batchCount++
		totalProcessed += processedCount

		background()

		// If the queue and the background work are empty, check if we have time to wait and
		// check again
		if queueSize == 0 && (pass == nil || pass.Empty()) {
			// Check if we have enough time to wait 10 seconds + buffer
			waitDuration := 10 * time.Second
			if time.Now().Add(waitDuration + bufferDuration).After(timeoutAt) {
				// Not enough time to wait, stop processing
				break
			}

			// We have time, wait 10 seconds and check again
			p.sleep(waitDuration)
			if pass != nil {
				pass.MarkNonEmpty()
			}
			continue
		}

		// Small delay between batches to avoid hammering the database
		p.sleep(100 * time.Millisecond)
	}

	// This is a permanent recurring task - return false with progress to keep it as "pending"
	// This allows it to be picked up again on the next cron run
	// The task's NextRunAfter is set to NOW in the EnsureTask function, so it's immediately available
	task.Progress = 0 // Reset progress for next run
	return false, nil // false = task is not complete, will be marked as "pending" and re-run
}
