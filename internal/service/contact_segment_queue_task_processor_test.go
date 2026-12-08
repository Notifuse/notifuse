package service

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	pkgmocks "github.com/Notifuse/notifuse/pkg/mocks"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewContactSegmentQueueTaskProcessor(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockQueueProcessor := NewContactSegmentQueueProcessor(
		mocks.NewMockContactSegmentQueueRepository(ctrl),
		mocks.NewMockSegmentRepository(ctrl),
		mocks.NewMockContactRepository(ctrl),
		mocks.NewMockWorkspaceRepository(ctrl),
		pkgmocks.NewMockLogger(ctrl),
	)
	mockTaskRepo := mocks.NewMockTaskRepository(ctrl)
	mockLogger := pkgmocks.NewMockLogger(ctrl)

	processor := NewContactSegmentQueueTaskProcessor(
		mockQueueProcessor,
		mockTaskRepo,
		mockLogger,
	)

	assert.NotNil(t, processor)
	assert.NotNil(t, processor.queueProcessor)
	assert.NotNil(t, processor.taskRepo)
	assert.NotNil(t, processor.logger)
}

func TestContactSegmentQueueTaskProcessor_CanProcess(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockQueueProcessor := NewContactSegmentQueueProcessor(
		mocks.NewMockContactSegmentQueueRepository(ctrl),
		mocks.NewMockSegmentRepository(ctrl),
		mocks.NewMockContactRepository(ctrl),
		mocks.NewMockWorkspaceRepository(ctrl),
		pkgmocks.NewMockLogger(ctrl),
	)
	mockTaskRepo := mocks.NewMockTaskRepository(ctrl)
	mockLogger := pkgmocks.NewMockLogger(ctrl)

	processor := NewContactSegmentQueueTaskProcessor(
		mockQueueProcessor,
		mockTaskRepo,
		mockLogger,
	)

	// Test with correct task type
	assert.True(t, processor.CanProcess("process_contact_segment_queue"))

	// Test with incorrect task types
	assert.False(t, processor.CanProcess("send_broadcast"))
	assert.False(t, processor.CanProcess("build_segment"))
	assert.False(t, processor.CanProcess("import_contacts"))
	assert.False(t, processor.CanProcess(""))
}

func TestContactSegmentQueueTaskProcessor_Process_Success(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockQueueRepo := mocks.NewMockContactSegmentQueueRepository(ctrl)
	mockSegmentRepo := mocks.NewMockSegmentRepository(ctrl)
	mockContactRepo := mocks.NewMockContactRepository(ctrl)
	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockTaskRepo := mocks.NewMockTaskRepository(ctrl)
	mockLogger := pkgmocks.NewMockLogger(ctrl)

	// Create queue processor
	queueProcessor := NewContactSegmentQueueProcessor(
		mockQueueRepo,
		mockSegmentRepo,
		mockContactRepo,
		mockWorkspaceRepo,
		mockLogger,
	)

	processor := NewContactSegmentQueueTaskProcessor(
		queueProcessor,
		mockTaskRepo,
		mockLogger,
	)

	ctx := context.Background()
	workspaceID := "workspace-1"
	task := &domain.Task{
		ID:          "task-1",
		WorkspaceID: workspaceID,
		Type:        "process_contact_segment_queue",
		Status:      domain.TaskStatusRunning,
		Progress:    50, // Will be reset to 0
	}
	timeoutAt := time.Now().Add(50 * time.Second)

	// Mock expectations - ProcessQueue will be called but we need to set up the mocks
	// For simplicity, we'll expect it to fail gracefully when getting connection
	mockWorkspaceRepo.EXPECT().
		GetConnection(gomock.Any(), workspaceID).
		Return(nil, errors.New("connection error")).
		AnyTimes()

	// Expect logging for the initial info, error in ProcessQueue, and final info
	mockLogger.EXPECT().
		WithFields(gomock.Any()).
		Return(mockLogger).
		AnyTimes()

	mockLogger.EXPECT().
		Info(gomock.Any()).
		AnyTimes()

	mockLogger.EXPECT().
		Error(gomock.Any()).
		AnyTimes()

	mockLogger.EXPECT().
		Warn(gomock.Any()).
		AnyTimes()

	// GetQueueSize to be called - return error on second call to stop the loop after wait
	gomock.InOrder(
		mockQueueRepo.EXPECT().
			GetQueueSize(gomock.Any(), workspaceID).
			Return(0, nil), // First call: queue is empty
		mockQueueRepo.EXPECT().
			GetQueueSize(gomock.Any(), workspaceID).
			Return(0, errors.New("stop processing")), // Second call after wait: error to stop
	)

	// Execute
	completed, err := processor.Process(ctx, task, timeoutAt)

	// Verify
	assert.NoError(t, err)
	assert.False(t, completed, "Task should return false to keep it as permanent recurring task")
	assert.Equal(t, float64(0), task.Progress, "Progress should be reset to 0")
}

func TestContactSegmentQueueTaskProcessor_Process_QueueProcessorError(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockQueueRepo := mocks.NewMockContactSegmentQueueRepository(ctrl)
	mockSegmentRepo := mocks.NewMockSegmentRepository(ctrl)
	mockContactRepo := mocks.NewMockContactRepository(ctrl)
	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockTaskRepo := mocks.NewMockTaskRepository(ctrl)
	mockLogger := pkgmocks.NewMockLogger(ctrl)

	queueProcessor := NewContactSegmentQueueProcessor(
		mockQueueRepo,
		mockSegmentRepo,
		mockContactRepo,
		mockWorkspaceRepo,
		mockLogger,
	)

	processor := NewContactSegmentQueueTaskProcessor(
		queueProcessor,
		mockTaskRepo,
		mockLogger,
	)

	ctx := context.Background()
	workspaceID := "workspace-1"
	task := &domain.Task{
		ID:          "task-1",
		WorkspaceID: workspaceID,
		Type:        "process_contact_segment_queue",
		Status:      domain.TaskStatusRunning,
		Progress:    0,
	}
	timeoutAt := time.Now().Add(50 * time.Second)

	// Mock queue processing to fail
	mockWorkspaceRepo.EXPECT().
		GetConnection(gomock.Any(), workspaceID).
		Return(nil, errors.New("database connection failed"))

	// Expect logging - use AnyTimes for flexibility
	mockLogger.EXPECT().
		WithFields(gomock.Any()).
		Return(mockLogger).
		AnyTimes()

	mockLogger.EXPECT().
		Info(gomock.Any()).
		AnyTimes()

	mockLogger.EXPECT().
		Error(gomock.Any())

	// GetQueueSize also fails - this causes the loop to exit
	mockQueueRepo.EXPECT().
		GetQueueSize(gomock.Any(), workspaceID).
		Return(0, errors.New("queue size error"))

	mockLogger.EXPECT().
		Warn(gomock.Any())

	// Execute
	completed, err := processor.Process(ctx, task, timeoutAt)

	// Should not fail the task, just log errors
	assert.NoError(t, err)
	assert.False(t, completed, "Task should return false even on errors")
	assert.Equal(t, float64(0), task.Progress)
}

func TestContactSegmentQueueTaskProcessor_Process_GetQueueSizeError(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockQueueRepo := mocks.NewMockContactSegmentQueueRepository(ctrl)
	mockSegmentRepo := mocks.NewMockSegmentRepository(ctrl)
	mockContactRepo := mocks.NewMockContactRepository(ctrl)
	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockTaskRepo := mocks.NewMockTaskRepository(ctrl)
	mockLogger := pkgmocks.NewMockLogger(ctrl)

	queueProcessor := NewContactSegmentQueueProcessor(
		mockQueueRepo,
		mockSegmentRepo,
		mockContactRepo,
		mockWorkspaceRepo,
		mockLogger,
	)

	processor := NewContactSegmentQueueTaskProcessor(
		queueProcessor,
		mockTaskRepo,
		mockLogger,
	)

	ctx := context.Background()
	workspaceID := "workspace-1"
	task := &domain.Task{
		ID:          "task-1",
		WorkspaceID: workspaceID,
		Type:        "process_contact_segment_queue",
		Status:      domain.TaskStatusRunning,
		Progress:    25,
	}
	timeoutAt := time.Now().Add(50 * time.Second)

	// Mock queue processing fails
	mockWorkspaceRepo.EXPECT().
		GetConnection(gomock.Any(), workspaceID).
		Return(nil, errors.New("connection error"))

	mockLogger.EXPECT().
		WithFields(gomock.Any()).
		Return(mockLogger).
		AnyTimes()

	mockLogger.EXPECT().
		Info(gomock.Any()).
		AnyTimes()

	mockLogger.EXPECT().
		Error(gomock.Any())

	// GetQueueSize fails - this causes the loop to exit
	mockQueueRepo.EXPECT().
		GetQueueSize(gomock.Any(), workspaceID).
		Return(0, errors.New("failed to get queue size"))

	mockLogger.EXPECT().
		Warn(gomock.Any())

	// Execute
	completed, err := processor.Process(ctx, task, timeoutAt)

	// Verify - should handle error gracefully
	assert.NoError(t, err)
	assert.False(t, completed)
	assert.Equal(t, float64(0), task.Progress, "Progress should be reset")
}

func newBackgroundTaskProcessor(t *testing.T) (*ContactSegmentQueueTaskProcessor, *mocks.MockContactSegmentQueueRepository, *mocks.MockWorkspaceRepository, *mocks.MockCompanyBackgroundRepository) {
	ctrl := gomock.NewController(t)
	queueRepo := mocks.NewMockContactSegmentQueueRepository(ctrl)
	workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	bgRepo := mocks.NewMockCompanyBackgroundRepository(ctrl)
	log := pkgmocks.NewMockLogger(ctrl)
	log.EXPECT().WithFields(gomock.Any()).Return(log).AnyTimes()
	log.EXPECT().Info(gomock.Any()).AnyTimes()
	log.EXPECT().Error(gomock.Any()).AnyTimes()
	log.EXPECT().Warn(gomock.Any()).AnyTimes()
	queueProcessor := NewContactSegmentQueueProcessor(queueRepo, mocks.NewMockSegmentRepository(ctrl), mocks.NewMockContactRepository(ctrl), workspaceRepo, log)
	worker := NewCompanyBackgroundWorker(bgRepo, log, 0)
	p := NewContactSegmentQueueTaskProcessor(queueProcessor, mocks.NewMockTaskRepository(ctrl), log, WithCompanyBackgroundWorker(worker))
	return p, queueRepo, workspaceRepo, bgRepo
}

// A pass makes one background attempt before its first batch, then one after each batch,
// and at most K of them that are not empty.
func TestContactSegmentQueueTaskProcessor_BackgroundAttemptsBeforeTheFirstBatchAndAtMostK(t *testing.T) {
	p, queueRepo, workspaceRepo, bgRepo := newBackgroundTaskProcessor(t)
	p.sleep = func(time.Duration) { time.Sleep(time.Millisecond) }
	var calls []string
	workspaceRepo.EXPECT().GetConnection(gomock.Any(), "ws").DoAndReturn(func(context.Context, string) (*sql.DB, error) {
		calls = append(calls, "batch")
		return nil, errors.New("no connection")
	}).AnyTimes()
	queueRepo.EXPECT().GetQueueSize(gomock.Any(), "ws").Return(5, nil).AnyTimes()
	bgRepo.EXPECT().RunCompanyDeletionAttempt(gomock.Any(), "ws", gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(context.Context, string, *domain.CompanyDeletionCursor, []string, time.Duration) (domain.CompanyDeletionAttempt, error) {
			calls = append(calls, "background")
			return domain.CompanyDeletionAttempt{Outcome: domain.CompanyBackgroundDone, Tried: &domain.CompanyDeletionCursor{ID: "c"}}, nil
		}).Times(companyBackgroundAttemptsPerPass)

	task := &domain.Task{ID: "t", WorkspaceID: "ws"}
	_, err := p.Process(context.Background(), task, time.Now().Add(6*time.Second+500*time.Millisecond))
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(calls), 2*companyBackgroundAttemptsPerPass)
	assert.Equal(t, []string{"background", "batch", "background", "batch"}, calls[:4])
}

// With the queue and the background work empty the pass sleeps, then tries the background
// work again.
func TestContactSegmentQueueTaskProcessor_SleepsOnlyWhenTheBackgroundIsEmptyToo(t *testing.T) {
	p, queueRepo, workspaceRepo, bgRepo := newBackgroundTaskProcessor(t)
	var slept []time.Duration
	p.sleep = func(d time.Duration) { slept = append(slept, d) }
	workspaceRepo.EXPECT().GetConnection(gomock.Any(), "ws").Return(nil, errors.New("no connection")).AnyTimes()
	empty := domain.CompanyDeletionAttempt{Outcome: domain.CompanyBackgroundEmpty}
	gomock.InOrder(
		bgRepo.EXPECT().RunCompanyDeletionAttempt(gomock.Any(), "ws", gomock.Any(), gomock.Any(), gomock.Any()).
			Return(domain.CompanyDeletionAttempt{Outcome: domain.CompanyBackgroundDone, Tried: &domain.CompanyDeletionCursor{ID: "c"}}, nil),
		queueRepo.EXPECT().GetQueueSize(gomock.Any(), "ws").Return(0, nil),
		bgRepo.EXPECT().RunCompanyDeletionAttempt(gomock.Any(), "ws", gomock.Any(), gomock.Any(), gomock.Any()).
			Return(domain.CompanyDeletionAttempt{Outcome: domain.CompanyBackgroundDone, Tried: &domain.CompanyDeletionCursor{ID: "c"}}, nil),
		queueRepo.EXPECT().GetQueueSize(gomock.Any(), "ws").Return(0, nil),
		bgRepo.EXPECT().RunCompanyDeletionAttempt(gomock.Any(), "ws", gomock.Any(), gomock.Any(), gomock.Any()).Return(empty, nil),
		queueRepo.EXPECT().GetQueueSize(gomock.Any(), "ws").Return(0, nil),
		bgRepo.EXPECT().RunCompanyDeletionAttempt(gomock.Any(), "ws", gomock.Any(), gomock.Any(), gomock.Any()).Return(empty, nil),
		queueRepo.EXPECT().GetQueueSize(gomock.Any(), "ws").Return(0, errors.New("stop")),
	)
	task := &domain.Task{ID: "t", WorkspaceID: "ws"}
	_, err := p.Process(context.Background(), task, time.Now().Add(50*time.Second))
	require.NoError(t, err)
	assert.Equal(t, []time.Duration{100 * time.Millisecond, 10 * time.Second, 10 * time.Second}, slept,
		"a pause while the background had work, a sleep once it was empty, and an attempt again after the sleep")
}
