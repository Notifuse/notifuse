package domain

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"net/url"
	"strconv"
	"strings"
	"time"
)

//go:generate mockgen -destination mocks/mock_task_service.go -package mocks github.com/Notifuse/notifuse/internal/domain TaskService
//go:generate mockgen -destination mocks/mock_task_repository.go -package mocks github.com/Notifuse/notifuse/internal/domain TaskRepository
//go:generate mockgen -destination mocks/mock_task_processor.go -package mocks github.com/Notifuse/notifuse/internal/domain TaskProcessor

// TaskStatus represents the current state of a task
type TaskStatus string

const (
	// TaskStatusPending is for tasks that haven't started yet
	TaskStatusPending TaskStatus = "pending"
	// TaskStatusRunning is for tasks that are currently running
	TaskStatusRunning TaskStatus = "running"
	// TaskStatusCompleted is for tasks that have completed successfully
	TaskStatusCompleted TaskStatus = "completed"
	// TaskStatusFailed is for tasks that have failed
	TaskStatusFailed TaskStatus = "failed"
	// TaskStatusPaused is for tasks that were paused due to timeout
	TaskStatusPaused TaskStatus = "paused"
)

// Task error sentinels
var (
	// ErrTaskNotFound is returned when a task cannot be found
	ErrTaskNotFound = errors.New("task not found")

	// ErrTaskNotRunning is returned when an operation that only the owning
	// execution may perform finds the task in some other state — typically
	// because something else (a cancelled broadcast, a pause) already moved it
	// on. The caller should leave that write alone rather than treat it as a
	// failure.
	ErrTaskNotRunning = errors.New("task is no longer running")
)

// Note: ErrTaskAlreadyRunning is defined in errors.go as a struct type with TaskID context

// Error type constants for integration sync error classification
const (
	// ErrorTypeTransient indicates a temporary error that should be retried (network timeouts, rate limits)
	ErrorTypeTransient = "transient"
	// ErrorTypePermanent indicates a permanent error that should not be retried (invalid API key, disabled integration)
	ErrorTypePermanent = "permanent"
	// ErrorTypeUnknown indicates an unknown error type, treated as transient
	ErrorTypeUnknown = "unknown"
)

// TaskState represents the state of a task, with specialized fields for different task types
type TaskState struct {
	// Common fields for all task types
	Progress float64 `json:"progress,omitempty"`
	Message  string  `json:"message,omitempty"`

	// Specialized states for different task types - only one will be used based on task type
	SendBroadcast         *SendBroadcastState         `json:"send_broadcast,omitempty"`
	BuildSegment          *BuildSegmentState          `json:"build_segment,omitempty"`
	IntegrationSync       *IntegrationSyncState       `json:"integration_sync,omitempty"`
	WebAnalyticsBackfill  *WebAnalyticsBackfillState  `json:"web_analytics_backfill,omitempty"`
	DataRetentionBackfill *DataRetentionBackfillState `json:"data_retention_backfill,omitempty"`
}

// WebAnalyticsBackfillState is the resumable state of an attribution-rules
// backfill: partitions of web_sessions and web_goals rewritten one per step.
type WebAnalyticsBackfillState struct {
	FiltersVersion string   `json:"filters_version"`      // rule-set hash the run applies
	Partitions     []string `json:"partitions,omitempty"` // remaining work, resolved at start
	PartitionIndex int      `json:"partition_index"`
	RowsUpdated    int64    `json:"rows_updated"`
}

// Value implements the driver.Valuer interface for TaskState
func (s TaskState) Value() (driver.Value, error) {
	return json.Marshal(s)
}

// Scan implements the sql.Scanner interface for TaskState
func (s *TaskState) Scan(value interface{}) error {
	if value == nil {
		*s = TaskState{}
		return nil
	}

	b, ok := value.([]byte)
	if !ok {
		return fmt.Errorf("expected []byte, got %T", value)
	}

	cloned := bytes.Clone(b)
	return json.Unmarshal(cloned, &s)
}

// SendBroadcastState contains state specific to broadcast enqueueing tasks
type SendBroadcastState struct {
	BroadcastID     string `json:"broadcast_id"`
	TotalRecipients int    `json:"total_recipients"`
	EnqueuedCount   int    `json:"enqueued_count"` // Emails added to queue (was SentCount)
	FailedCount     int    `json:"failed_count"`   // Template/build failures during enqueueing
	ChannelType     string `json:"channel_type"`
	RecipientOffset int64  `json:"recipient_offset"`
	// LastProcessedID is the cursor for keyset pagination: the id of the last contact
	// processed, so that pagination is deterministic across task executions. An id never
	// changes: a contact whose email changes during the send is served once.
	LastProcessedID string `json:"last_processed_id,omitempty"`
	// LastProcessedEmail is the cursor releases before 46.0 saved, the address of the last
	// recipient. The upgrade to 46.0 refuses to start while a send task holds one, and a
	// run that finds one stops: it cannot be turned into a place among the ids, and
	// starting again from the first contact would send the broadcast twice.
	LastProcessedEmail string `json:"last_processed_email,omitempty"`
	// New fields for A/B testing phases
	Phase                     string `json:"phase"` // "test", "winner", or "single"
	TestPhaseCompleted        bool   `json:"test_phase_completed"`
	TestPhaseRecipientCount   int    `json:"test_phase_recipient_count"`
	WinnerPhaseRecipientCount int    `json:"winner_phase_recipient_count"`
	// WinnerPhaseStartOffset is the recipient offset at which the winner phase began:
	// the recipients the test phase actually reached, 0 when a winner was picked before
	// any test email went out. Unset in a state saved before it was recorded.
	WinnerPhaseStartOffset *int64 `json:"winner_phase_start_offset,omitempty"`
}

// BuildSegmentState contains state specific to segment building tasks
type BuildSegmentState struct {
	SegmentID      string `json:"segment_id"`
	Version        int64  `json:"version"`
	TotalContacts  int    `json:"total_contacts"`
	ProcessedCount int    `json:"processed_count"`
	MatchedCount   int    `json:"matched_count"`
	ContactOffset  int64  `json:"contact_offset"` // Contacts scanned so far
	// LastContactID is the id of the last contact of the last fully processed batch: the build
	// resumes after it. Empty before the first batch.
	LastContactID string `json:"last_contact_id,omitempty"`
	BatchSize     int    `json:"batch_size"` // Contacts per batch
	StartedAt     string `json:"started_at"`
}

// IntegrationSyncState contains state for integration sync tasks (recurring polling tasks)
type IntegrationSyncState struct {
	IntegrationID   string     `json:"integration_id"`
	IntegrationType string     `json:"integration_type"` // e.g., "staminads"
	Cursor          string     `json:"cursor,omitempty"` // Pagination cursor for incremental sync
	LastSyncAt      *time.Time `json:"last_sync_at,omitempty"`
	LastSuccessAt   *time.Time `json:"last_success_at,omitempty"` // Last successful sync (distinct from LastSyncAt)
	EventsImported  int64      `json:"events_imported"`           // Total events imported
	LastEventCount  int        `json:"last_event_count"`          // Events imported in last run
	ConsecErrors    int        `json:"consec_errors"`             // Consecutive error count
	LastError       *string    `json:"last_error,omitempty"`
	LastErrorType   string     `json:"last_error_type,omitempty"` // "transient", "permanent", or "unknown"
}

// Task represents a background task that can be executed in multiple steps
type Task struct {
	ID            string     `json:"id"`
	WorkspaceID   string     `json:"workspace_id"`
	Type          string     `json:"type"`
	Status        TaskStatus `json:"status"`
	Progress      float64    `json:"progress"`
	State         *TaskState `json:"state,omitempty"` // Typed state struct
	ErrorMessage  *string    `json:"error_message,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
	LastRunAt     *time.Time `json:"last_run_at,omitempty"`
	CompletedAt   *time.Time `json:"completed_at,omitempty"`
	NextRunAfter  *time.Time `json:"next_run_after,omitempty"`
	TimeoutAfter  *time.Time `json:"timeout_after,omitempty"`
	MaxRuntime    int        `json:"max_runtime"` // Maximum runtime in seconds
	MaxRetries    int        `json:"max_retries"`
	RetryCount    int        `json:"retry_count"`
	RetryInterval int        `json:"retry_interval"`         // Retry interval in seconds
	BroadcastID   *string    `json:"broadcast_id,omitempty"` // Optional reference to a broadcast

	// Recurring task support
	RecurringInterval *int64  `json:"recurring_interval,omitempty"` // Interval in seconds (nil = not recurring)
	IntegrationID     *string `json:"integration_id,omitempty"`     // Link to integration for management
}

// IsRecurring returns true if this task has a valid recurring interval
func (t *Task) IsRecurring() bool {
	return t.RecurringInterval != nil && *t.RecurringInterval > 0
}

// HasRetriesLeft reports whether a failure of the current attempt is retried:
// MarkAsFailed schedules another attempt while the count of failed attempts in a
// row is below MaxRetries, and marks the task failed otherwise. A permanent task
// is retried whatever the count (see RetryDelay).
func (t *Task) HasRetriesLeft() bool {
	return t.RetryCount < t.MaxRetries
}

// The task types every workspace runs for ever. Their processor never reports done, so each
// run ends pending and due again at once.
const (
	TaskTypeProcessContactSegmentQueue = "process_contact_segment_queue"
	TaskTypeCheckSegmentRecompute      = "check_segment_recompute"
)

// PermanentTaskTypes are the task types each workspace keeps one task of for ever. Nothing
// but TaskRepository.RestorePermanentTasks creates them, and they never stay failed: a
// workspace whose segment queue task stopped would have its segments frozen, with nothing to
// tell anyone.
var PermanentTaskTypes = []string{
	TaskTypeProcessContactSegmentQueue,
	TaskTypeCheckSegmentRecompute,
}

// The settings every permanent task is created with: one slice of a scheduler pass, retried
// a minute after a failure.
const (
	PermanentTaskMaxRuntime    = 50
	PermanentTaskMaxRetries    = 3
	PermanentTaskRetryInterval = 60
)

// PermanentTaskMessage is the state message a permanent task of taskType is created with.
func PermanentTaskMessage(taskType string) string {
	switch taskType {
	case TaskTypeProcessContactSegmentQueue:
		return "Contact segment queue processing task"
	case TaskTypeCheckSegmentRecompute:
		return "Check segments for daily recompute"
	}
	return ""
}

// PermanentTaskRestore counts what TaskRepository.RestorePermanentTasks changed.
type PermanentTaskRestore struct {
	// Revived is the number of permanent tasks set back to pending, due now.
	Revived int64
	// Created is the number of permanent tasks created for workspaces that lacked them.
	Created int64
	// Removed is the number of permanent tasks deleted because their workspace is gone.
	Removed int64
}

// Changed reports whether the restore wrote anything.
func (r PermanentTaskRestore) Changed() bool {
	return r.Revived > 0 || r.Created > 0 || r.Removed > 0
}

// IsPermanentTaskType reports whether taskType is one of PermanentTaskTypes.
func IsPermanentTaskType(taskType string) bool {
	for _, permanent := range PermanentTaskTypes {
		if taskType == permanent {
			return true
		}
	}
	return false
}

// Retry delays of a failed task.
const (
	// DefaultTaskRetryInterval is the delay used when a task has no positive RetryInterval.
	DefaultTaskRetryInterval = 60 * time.Second
	// MaxPermanentTaskRetryDelay caps the delay of a permanent task failing again and again,
	// such as one whose workspace database is down.
	MaxPermanentTaskRetryDelay = 15 * time.Minute
)

// RetryDelay is how long after a failed attempt the next one runs, read before the failure
// is counted. While retries are left it is RetryInterval. A permanent task past its retries
// waits twice as long after each further failure, up to MaxPermanentTaskRetryDelay: it is
// never given up, and a lasting failure must not hold the scheduler, whose direct execution
// waits for every task of its batch. RetryDelay is meaningless for a task with no retry left
// that is not permanent.
func (t *Task) RetryDelay() time.Duration {
	interval := time.Duration(t.RetryInterval) * time.Second
	if interval <= 0 {
		interval = DefaultTaskRetryInterval
	}
	if t.HasRetriesLeft() {
		return interval
	}
	doublings := t.RetryCount - t.MaxRetries + 1
	if doublings > 4 {
		doublings = 4
	}
	delay := interval << doublings
	if delay > MaxPermanentTaskRetryDelay {
		delay = MaxPermanentTaskRetryDelay
	}
	return delay
}

type TaskService interface {
	RegisterProcessor(processor TaskProcessor)
	GetProcessor(taskType string) (TaskProcessor, error)
	CreateTask(ctx context.Context, workspace string, task *Task) error
	GetTask(ctx context.Context, workspace, id string) (*Task, error)
	ListTasks(ctx context.Context, workspace string, filter TaskFilter) (*TaskListResponse, error)
	DeleteTask(ctx context.Context, workspace, id string) error
	ExecutePendingTasks(ctx context.Context, maxTasks int) error
	ExecuteTask(ctx context.Context, workspace, taskID string, timeoutAt time.Time) error
	GetLastCronRun(ctx context.Context) (*time.Time, error)
	SubscribeToBroadcastEvents(eventBus EventBus)
	IsAutoExecuteEnabled() bool

	// ScheduleBroadcastTask creates the task of a broadcast being scheduled, or starts its
	// existing task over, and returns the task's ID. A send-now task is due shortly after
	// the call (RunTaskNow starts it at once); a scheduled one at scheduledAt. It fails, and
	// writes nothing, when an execution holds the broadcast's task.
	ScheduleBroadcastTask(ctx context.Context, workspaceID, broadcastID string, sendNow bool, scheduledAt *time.Time) (string, error)
	// RunTaskNow starts an execution of the given task in the background, whatever its next
	// run, when this instance executes its tasks itself; otherwise the scheduler or the
	// cron dispatches it.
	RunTaskNow(workspaceID, taskID string)

	// Recurring task operations
	ResetTask(ctx context.Context, workspace, taskID string) error
	TriggerTask(ctx context.Context, workspace, taskID string) error
}

// TaskRepository defines methods for task persistence
type TaskRepository interface {
	// Transaction support
	WithTransaction(ctx context.Context, fn func(*sql.Tx) error) error

	// Create adds a new task
	Create(ctx context.Context, workspace string, task *Task) error
	CreateTx(ctx context.Context, tx *sql.Tx, workspace string, task *Task) error

	// Get retrieves a task by ID
	Get(ctx context.Context, workspace, id string) (*Task, error)
	GetTx(ctx context.Context, tx *sql.Tx, workspace, id string) (*Task, error)

	// Get a task by broadcast ID
	GetTaskByBroadcastID(ctx context.Context, workspace, broadcastID string) (*Task, error)
	GetTaskByBroadcastIDTx(ctx context.Context, tx *sql.Tx, workspace, broadcastID string) (*Task, error)

	// Update updates an existing task
	Update(ctx context.Context, workspace string, task *Task) error
	UpdateTx(ctx context.Context, tx *sql.Tx, workspace string, task *Task) error

	// Delete removes a task
	Delete(ctx context.Context, workspace, id string) error
	// DeleteBroadcastTasksTx removes every send_broadcast task of a broadcast, within a
	// transaction, and reports how many it removed.
	DeleteBroadcastTasksTx(ctx context.Context, tx *sql.Tx, workspace, broadcastID string) (int64, error)
	DeleteAll(ctx context.Context, workspace string) error

	// List retrieves tasks with optional filtering
	List(ctx context.Context, workspace string, filter TaskFilter) ([]*Task, int, error)

	// GetNextBatch retrieves tasks that are ready to be processed
	GetNextBatch(ctx context.Context, limit int) ([]*Task, error)

	// MarkAsRunning marks a task as running and sets timeout
	MarkAsRunning(ctx context.Context, workspace, id string, timeoutAfter time.Time) error
	MarkAsRunningTx(ctx context.Context, tx *sql.Tx, workspace, id string, timeoutAfter time.Time) error

	// SaveState saves the current state of a running task. When ctx carries the run's lease
	// (WithTaskLease), only the execution that holds that lease writes: once the task was
	// handed to another execution, nothing is written. It returns ErrTaskNotRunning when no
	// row was written.
	SaveState(ctx context.Context, workspace, id string, progress float64, state *TaskState) error
	SaveStateTx(ctx context.Context, tx *sql.Tx, workspace, id string, progress float64, state *TaskState) error

	// MarkAsCompleted marks a task as completed and saves the final state
	MarkAsCompleted(ctx context.Context, workspace, id string, state *TaskState) error
	MarkAsCompletedTx(ctx context.Context, tx *sql.Tx, workspace, id string, state *TaskState) error

	// RestorePermanentTasks makes the permanent tasks of every workspace runnable, or of the
	// one workspace named when workspaceID is not empty: it sets the stuck ones pending and
	// due now, creates the missing ones and deletes those whose workspace is gone.
	RestorePermanentTasks(ctx context.Context, workspaceID string) (PermanentTaskRestore, error)

	// MarkAsFailed marks a task as failed
	MarkAsFailed(ctx context.Context, workspace, id string, errorMsg string) error
	MarkAsFailedTx(ctx context.Context, tx *sql.Tx, workspace, id string, errorMsg string) error

	// MarkAsPaused marks a task as paused until nextRunAfter. It returns
	// ErrTaskAlreadyRunning, and changes nothing, for a task an execution holds
	// (running, or waiting with a live lease, unless the lease has expired) and
	// for a completed one, and ErrTaskNotFound for a missing one. It writes
	// neither the state nor the progress: they belong to the execution that
	// saves them.
	MarkAsPaused(ctx context.Context, workspace, id string, nextRunAfter time.Time) error
	MarkAsPausedTx(ctx context.Context, tx *sql.Tx, workspace, id string, nextRunAfter time.Time) error

	// MarkAsPending marks a task as pending (e.g., for recurring tasks)
	MarkAsPending(ctx context.Context, workspace, id string, nextRunAfter time.Time, progress float64, state *TaskState) error
	MarkAsPendingTx(ctx context.Context, tx *sql.Tx, workspace, id string, nextRunAfter time.Time, progress float64, state *TaskState) error

	// ReleaseTask re-queues a task whose execution was interrupted by something
	// outside its control (shutdown, a dispatcher hanging up) without consuming
	// its retry budget or touching its saved progress.
	ReleaseTask(ctx context.Context, workspace, id string, reason string, nextRunAfter time.Time) error
	ReleaseTaskTx(ctx context.Context, tx *sql.Tx, workspace, id string, reason string, nextRunAfter time.Time) error

	// RequeueTask hands a running task back for a later run without counting a failed
	// attempt: status (pending, or paused to park it), progress, state and next run are
	// written, the lease is cleared, and the retry count is kept, so a run that was the
	// last attempt leaves its successor the last attempt too. It returns ErrTaskNotRunning,
	// and changes nothing, when the task is no longer running: a cancel marked it failed
	// meanwhile, and that decision stands.
	RequeueTask(ctx context.Context, workspace, id string, status TaskStatus, nextRunAfter time.Time, progress float64, state *TaskState) error

	// ResetBroadcastTaskTx starts a broadcast's task over for a new schedule: pending, due at
	// nextRunAfter, with the given state, no progress, a fresh retry budget, no error and
	// a creation date of now (the age the orchestrator reads to tell a task waiting for its
	// schedule's commit from an orphan). It returns ErrTaskAlreadyRunning, and changes
	// nothing, for a task an execution holds.
	ResetBroadcastTaskTx(ctx context.Context, tx *sql.Tx, workspace, id string, state *TaskState, nextRunAfter time.Time) error

	// WakeTask puts a waiting task back in the queue: pending, due at nextRunAfter,
	// with a fresh retry budget and no error message. It returns false, and changes
	// nothing, for a task an execution holds (running, or waiting with a live
	// lease, unless the lease has expired) and for a completed one. It writes neither the state nor the
	// progress: they belong to the execution that saves them.
	WakeTask(ctx context.Context, workspace, id string, nextRunAfter time.Time) (bool, error)

	// ResetRetryBudget gives a task a fresh retry budget and changes nothing else:
	// not its status, schedule, lease, state or progress, so it leaves a task an
	// execution holds to that execution. It leaves a completed task alone, and
	// does nothing for a missing one.
	ResetRetryBudget(ctx context.Context, workspace, id string) error

	// GetTaskByIntegrationID retrieves the active task for a specific integration
	GetTaskByIntegrationID(ctx context.Context, workspace, integrationID string) (*Task, error)
	GetTaskByIntegrationIDTx(ctx context.Context, tx *sql.Tx, workspace, integrationID string) (*Task, error)
}

// TaskFilter defines the filtering criteria for task listing
type TaskFilter struct {
	Status        []TaskStatus
	Type          []string
	CreatedAfter  *time.Time
	CreatedBefore *time.Time
	Limit         int
	Offset        int
}

// TaskProcessor defines the interface for task execution
type TaskProcessor interface {
	// Process executes or continues a task, returns whether the task has been completed
	//
	// Cancellation contract: an error that wraps context.Canceled means "this
	// run was cut short from outside" — the task service re-queues the task
	// without consuming its retry budget. A processor must therefore never
	// surface a cancellation it caused itself (e.g. from its own
	// context.WithCancel) as the returned error, or the task will retry
	// forever. Bound internal work with context.WithTimeout instead, whose
	// context.DeadlineExceeded is correctly treated as a real failure.
	//
	// Recurring tasks invert what "completed" reads like, and this catches
	// people out. For a task with a RecurringInterval, completed=true does not
	// mean "succeeded" — it means "this run is over, schedule the next one".
	// So a TRANSIENT failure should return (true, nil) after recording the
	// failure in the task state: the service then reschedules with backoff
	// derived from that state. Returning an error instead marks the task
	// failed and stops it recurring at all, which is what you want only for a
	// permanent failure — bad credentials, a deleted resource — or once
	// consecutive failures have gone past the point of being worth retrying.
	Process(ctx context.Context, task *Task, timeoutAt time.Time) (completed bool, err error)

	// CanProcess returns whether this processor can handle the given task type
	CanProcess(taskType string) bool
}

// TaskExecutor is responsible for executing tasks
type TaskExecutor interface {
	// ExecutePendingTasks finds and executes pending tasks
	ExecutePendingTasks(ctx context.Context, maxTasks int) error

	// ExecuteTask executes a specific task
	ExecuteTask(ctx context.Context, workspaceID, taskID string, timeoutAt time.Time) error

	// RegisterProcessor registers a task processor for a specific task type
	RegisterProcessor(processor TaskProcessor)
}

// CreateTaskRequest defines the request to create a new task
type CreateTaskRequest struct {
	WorkspaceID   string     `json:"workspace_id"`
	Type          string     `json:"type"`
	State         *TaskState `json:"state,omitempty"` // New typed state struct
	MaxRuntime    int        `json:"max_runtime"`
	MaxRetries    int        `json:"max_retries"`
	RetryInterval int        `json:"retry_interval"`
	NextRunAfter  *time.Time `json:"next_run_after,omitempty"`

	// Recurring task fields
	RecurringInterval *int64  `json:"recurring_interval,omitempty"` // Interval in seconds (nil = not recurring)
	IntegrationID     *string `json:"integration_id,omitempty"`     // Link to integration for management
}

// Validate validates the create task request
func (r *CreateTaskRequest) Validate() (*Task, error) {
	if r.WorkspaceID == "" {
		return nil, fmt.Errorf("workspace_id is required")
	}

	if r.Type == "" {
		return nil, fmt.Errorf("task type is required")
	}

	task := &Task{
		WorkspaceID:       r.WorkspaceID,
		Type:              r.Type,
		Status:            TaskStatusPending,
		State:             r.State,
		MaxRuntime:        r.MaxRuntime,
		MaxRetries:        r.MaxRetries,
		RetryInterval:     r.RetryInterval,
		NextRunAfter:      r.NextRunAfter,
		RecurringInterval: r.RecurringInterval,
		IntegrationID:     r.IntegrationID,
		CreatedAt:         time.Now().UTC(),
		UpdatedAt:         time.Now().UTC(),
	}

	// Set defaults if not provided
	if task.MaxRuntime <= 0 {
		task.MaxRuntime = 50 // 50 seconds default
	}

	if task.MaxRetries <= 0 {
		task.MaxRetries = 3
	}

	if task.RetryInterval <= 0 {
		task.RetryInterval = 300 // 5 minutes default
	}

	return task, nil
}

// TaskListResponse defines the response for listing tasks
type TaskListResponse struct {
	Tasks      []*Task `json:"tasks"`
	TotalCount int     `json:"total_count"`
	Limit      int     `json:"limit"`
	Offset     int     `json:"offset"`
	HasMore    bool    `json:"has_more"`
}

// GetTaskRequest is used to extract query parameters for getting a single task
type GetTaskRequest struct {
	WorkspaceID string `json:"workspace_id"`
	ID          string `json:"id"`
}

// FromURLParams parses URL query parameters into the request
func (r *GetTaskRequest) FromURLParams(values url.Values) error {
	r.WorkspaceID = values.Get("workspace_id")
	if r.WorkspaceID == "" {
		return fmt.Errorf("workspace_id is required")
	}

	r.ID = values.Get("id")
	if r.ID == "" {
		return fmt.Errorf("id is required")
	}

	return validateTaskID(r.ID)
}

// DeleteTaskRequest defines the request to delete a task
type DeleteTaskRequest struct {
	WorkspaceID string `json:"workspace_id"`
	ID          string `json:"id"`
}

// FromURLParams parses URL query parameters into the request
func (r *DeleteTaskRequest) FromURLParams(values url.Values) error {
	r.WorkspaceID = values.Get("workspace_id")
	if r.WorkspaceID == "" {
		return fmt.Errorf("workspace_id is required")
	}

	r.ID = values.Get("id")
	if r.ID == "" {
		return fmt.Errorf("id is required")
	}

	return validateTaskID(r.ID)
}

// ListTasksRequest is used to extract query parameters for listing tasks
type ListTasksRequest struct {
	WorkspaceID   string   `json:"workspace_id"`
	Status        []string `json:"status,omitempty"`
	Type          []string `json:"type,omitempty"`
	CreatedAfter  string   `json:"created_after,omitempty"`
	CreatedBefore string   `json:"created_before,omitempty"`
	Limit         int      `json:"limit,omitempty"`
	Offset        int      `json:"offset,omitempty"`
}

// FromURLParams parses URL query parameters into the request
func (r *ListTasksRequest) FromURLParams(values url.Values) error {
	r.WorkspaceID = values.Get("workspace_id")
	if r.WorkspaceID == "" {
		return fmt.Errorf("workspace_id is required")
	}

	if statusParam := values.Get("status"); statusParam != "" {
		r.Status = splitAndTrim(statusParam)
	}

	if typeParam := values.Get("type"); typeParam != "" {
		r.Type = splitAndTrim(typeParam)
	}

	r.CreatedAfter = values.Get("created_after")
	r.CreatedBefore = values.Get("created_before")

	if limitStr := values.Get("limit"); limitStr != "" {
		limit, err := strconv.Atoi(limitStr)
		if err != nil {
			return fmt.Errorf("invalid limit parameter: %w", err)
		}
		r.Limit = limit
	}

	if offsetStr := values.Get("offset"); offsetStr != "" {
		offset, err := strconv.Atoi(offsetStr)
		if err != nil {
			return fmt.Errorf("invalid offset parameter: %w", err)
		}
		r.Offset = offset
	}

	return nil
}

// ToFilter converts the request to a TaskFilter
func (r *ListTasksRequest) ToFilter() TaskFilter {
	filter := TaskFilter{
		Limit:  r.Limit,
		Offset: r.Offset,
	}

	// Set default limit if not provided
	if filter.Limit <= 0 {
		filter.Limit = 100 // Default page size
	}

	// Convert status strings to TaskStatus
	if len(r.Status) > 0 {
		filter.Status = make([]TaskStatus, len(r.Status))
		for i, s := range r.Status {
			filter.Status[i] = TaskStatus(s)
		}
	}

	filter.Type = r.Type

	// Parse date filters
	if r.CreatedAfter != "" {
		if t, err := time.Parse(time.RFC3339, r.CreatedAfter); err == nil {
			filter.CreatedAfter = &t
		}
	}

	if r.CreatedBefore != "" {
		if t, err := time.Parse(time.RFC3339, r.CreatedBefore); err == nil {
			filter.CreatedBefore = &t
		}
	}

	return filter
}

// splitAndTrim splits a comma-separated string into an array and trims spaces
func splitAndTrim(s string) []string {
	if s == "" {
		return nil
	}

	parts := make([]string, 0)
	for _, part := range strings.Split(s, ",") {
		trimmed := strings.TrimSpace(part)
		if trimmed != "" {
			parts = append(parts, trimmed)
		}
	}
	return parts
}

// ExecutePendingTasksRequest defines the request to execute pending tasks
type ExecutePendingTasksRequest struct {
	MaxTasks int `json:"max_tasks,omitempty"`
}

// FromURLParams parses URL query parameters into the request
func (r *ExecutePendingTasksRequest) FromURLParams(values url.Values) error {
	if maxTasksStr := values.Get("max_tasks"); maxTasksStr != "" {
		maxTasks, err := strconv.Atoi(maxTasksStr)
		if err != nil {
			return fmt.Errorf("invalid max_tasks parameter: %w", err)
		}
		r.MaxTasks = maxTasks
	} else {
		r.MaxTasks = 100 // default value
	}

	return nil
}

// ExecuteTaskRequest defines the request to execute a specific task
type ExecuteTaskRequest struct {
	WorkspaceID string `json:"workspace_id"`
	ID          string `json:"id"`
}

// Validate validates the execute task request
func (r *ExecuteTaskRequest) Validate() error {
	if r.WorkspaceID == "" {
		return fmt.Errorf("workspace_id is required")
	}

	if r.ID == "" {
		return fmt.Errorf("task id is required")
	}

	return validateTaskID(r.ID)
}

// validateTaskID refuses a task ID that is not a UUID in its 36-character form: tasks.id is a
// UUID column, so another ID would reach the database only to fail there. uuid.Parse also
// reads forms PostgreSQL refuses, such as urn:uuid:<uuid>.
func validateTaskID(id string) error {
	if len(id) != 36 {
		return fmt.Errorf("task id must be a UUID")
	}
	if _, err := uuid.Parse(id); err != nil {
		return fmt.Errorf("task id must be a UUID")
	}
	return nil
}

// ResetTaskRequest defines the request to reset a failed recurring task
type ResetTaskRequest struct {
	WorkspaceID string `json:"workspace_id"`
	ID          string `json:"id"`
}

// Validate validates the reset task request
func (r *ResetTaskRequest) Validate() error {
	if r.WorkspaceID == "" {
		return fmt.Errorf("workspace_id is required")
	}

	if r.ID == "" {
		return fmt.Errorf("id is required")
	}

	return validateTaskID(r.ID)
}

// TriggerTaskRequest defines the request to trigger immediate execution of a recurring task
type TriggerTaskRequest struct {
	WorkspaceID string `json:"workspace_id"`
	ID          string `json:"id"`
}

// Validate validates the trigger task request
func (r *TriggerTaskRequest) Validate() error {
	if r.WorkspaceID == "" {
		return fmt.Errorf("workspace_id is required")
	}

	if r.ID == "" {
		return fmt.Errorf("id is required")
	}

	return validateTaskID(r.ID)
}

type taskLeaseKey struct{}

// WithTaskLease returns ctx carrying the lease (timeout_after) that the execution running a
// task stored when it claimed it. A write that must come from that execution only, such as
// TaskRepository.SaveState, matches it.
func WithTaskLease(ctx context.Context, lease time.Time) context.Context {
	return context.WithValue(ctx, taskLeaseKey{}, lease)
}

// TaskLeaseFrom returns the lease WithTaskLease put in ctx.
func TaskLeaseFrom(ctx context.Context) (time.Time, bool) {
	lease, ok := ctx.Value(taskLeaseKey{}).(time.Time)
	return lease, ok
}
