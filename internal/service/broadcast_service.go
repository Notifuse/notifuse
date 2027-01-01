package service

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service/broadcast"
	"github.com/Notifuse/notifuse/internal/service/templatecompanies"
	"github.com/Notifuse/notifuse/pkg/logger"
	"github.com/Notifuse/notifuse/pkg/notifuse_mjml"
	"github.com/google/uuid"
)

// BroadcastService handles all broadcast-related operations
type BroadcastService struct {
	logger             logger.Logger
	repo               domain.BroadcastRepository
	workspaceRepo      domain.WorkspaceRepository
	contactRepo        domain.ContactRepository
	emailSvc           domain.EmailServiceInterface
	templateSvc        domain.TemplateService
	taskService        domain.TaskService
	taskRepo           domain.TaskRepository
	authService        domain.AuthService
	eventBus           domain.EventBus
	messageHistoryRepo domain.MessageHistoryRepository
	emailQueueRepo     domain.EmailQueueRepository
	listService        domain.ListService
	dataFeedFetcher    broadcast.DataFeedFetcher
	apiEndpoint        string
	// companyReader reads the companies templates show (contact.company, contact.companies)
	companyReader domain.TemplateCompanyReader
}

// NewBroadcastService creates a new broadcast service
func NewBroadcastService(
	logger logger.Logger,
	repository domain.BroadcastRepository,
	workspaceRepository domain.WorkspaceRepository,
	emailService domain.EmailServiceInterface,
	contactRepository domain.ContactRepository,
	templateService domain.TemplateService,
	taskService domain.TaskService,
	taskRepository domain.TaskRepository,
	authService domain.AuthService,
	eventBus domain.EventBus,
	messageHistoryRepository domain.MessageHistoryRepository,
	emailQueueRepository domain.EmailQueueRepository,
	listService domain.ListService,
	dataFeedFetcher broadcast.DataFeedFetcher,
	apiEndpoint string,
	templateCompanyReader domain.TemplateCompanyReader,
) *BroadcastService {
	return &BroadcastService{
		logger:             logger,
		repo:               repository,
		workspaceRepo:      workspaceRepository,
		emailSvc:           emailService,
		contactRepo:        contactRepository,
		templateSvc:        templateService,
		taskService:        taskService,
		taskRepo:           taskRepository,
		authService:        authService,
		eventBus:           eventBus,
		messageHistoryRepo: messageHistoryRepository,
		emailQueueRepo:     emailQueueRepository,
		listService:        listService,
		dataFeedFetcher:    dataFeedFetcher,
		apiEndpoint:        apiEndpoint,
		companyReader:      templateCompanyReader,
	}
}

// SetTaskService sets the task service (used to avoid circular dependencies)
func (s *BroadcastService) SetTaskService(taskService domain.TaskService) {
	s.taskService = taskService
}

// CreateBroadcast creates a new broadcast
func (s *BroadcastService) CreateBroadcast(ctx context.Context, request *domain.CreateBroadcastRequest) (*domain.Broadcast, error) {
	// Authenticate user for workspace
	var err error
	ctx, _, userWorkspace, err := s.authService.AuthenticateUserForWorkspace(ctx, request.WorkspaceID)
	if err != nil {
		s.logger.Error("Failed to authenticate user for workspace")
		return nil, fmt.Errorf("failed to authenticate user: %w", err)
	}

	// Check permission for writing broadcasts
	if !userWorkspace.HasPermission(domain.PermissionResourceBroadcasts, domain.PermissionTypeWrite) {
		return nil, domain.NewPermissionError(
			domain.PermissionResourceBroadcasts,
			domain.PermissionTypeWrite,
			"Insufficient permissions: write access to broadcasts required",
		)
	}

	// Validate the request
	broadcast, err := request.Validate()
	if err != nil {
		s.logger.Error("Failed to validate broadcast creation request")
		return nil, err
	}

	if err := requireContactsReadForRecipientFeed(userWorkspace, nil, recipientFeedOf(broadcast)); err != nil {
		return nil, err
	}

	if err := s.requireKnownVariationSenders(ctx, request.WorkspaceID, broadcast.TestSettings.Variations); err != nil {
		return nil, err
	}

	// Generate a unique ID for the broadcast if not provided
	if broadcast.ID == "" {
		// Create a random ID
		id := make([]byte, 16)
		_, err := rand.Read(id)
		if err != nil {
			return nil, fmt.Errorf("failed to generate ID: %w", err)
		}
		broadcast.ID = fmt.Sprintf("%x", id)[:32]
	}

	// Set default values
	broadcast.Status = domain.BroadcastStatusDraft
	now := time.Now().UTC()
	broadcast.CreatedAt = now
	broadcast.UpdatedAt = now

	// Set scheduled time if needed
	if broadcast.Schedule.IsScheduled && (broadcast.Schedule.ScheduledDate != "" && broadcast.Schedule.ScheduledTime != "") {
		// Set status to scheduled if the broadcast is scheduled
		broadcast.Status = domain.BroadcastStatusScheduled
	}

	// Persist the broadcast
	err = s.repo.CreateBroadcast(ctx, broadcast)
	if err != nil {
		s.logger.Error("Failed to create broadcast in repository")
		return nil, err
	}

	s.logger.Info("Broadcast created successfully")

	return broadcast, nil
}

// recipientFeedOf returns a copy of the broadcast's per-recipient feed, or nil without one.
func recipientFeedOf(broadcast *domain.Broadcast) *domain.RecipientFeedSettings {
	if broadcast == nil || broadcast.DataFeed == nil || broadcast.DataFeed.RecipientFeed == nil {
		return nil
	}
	feed := *broadcast.DataFeed.RecipientFeed
	return &feed
}

// requireContactsReadForRecipientFeed refuses to turn a per-recipient feed on, or to point one
// that is on to another URL, without read access to contacts: the feed's URL receives the record
// of each recipient. A save that leaves the feed as it was passes, so a member without that access
// can still edit the rest of the broadcast.
func requireContactsReadForRecipientFeed(userWorkspace *domain.UserWorkspace, before, after *domain.RecipientFeedSettings) error {
	if after == nil || !after.Enabled {
		return nil
	}
	if before != nil && before.Enabled && before.URL == after.URL {
		return nil
	}
	if userWorkspace.HasPermission(domain.PermissionResourceContacts, domain.PermissionTypeRead) {
		return nil
	}
	return domain.NewPermissionError(
		domain.PermissionResourceContacts,
		domain.PermissionTypeRead,
		"Insufficient permissions: read access to contacts required to turn on a per-recipient data feed or change its URL",
	)
}

// requireKnownVariationSenders refuses variations whose chosen sender is not on the workspace's
// marketing email integration. The workspace is only read when a variation chooses one.
func (s *BroadcastService) requireKnownVariationSenders(ctx context.Context, workspaceID string, variations []domain.BroadcastVariation) error {
	chosen := false
	for _, variation := range variations {
		if variation.SenderID != "" {
			chosen = true
			break
		}
	}
	if !chosen {
		return nil
	}

	workspace, err := s.workspaceRepo.GetByID(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to get workspace: %w", err)
	}
	provider, err := workspace.GetEmailProvider(true)
	if err != nil {
		return fmt.Errorf("failed to get email provider: %w", err)
	}
	return domain.CheckVariationSenders(provider, variations)
}

// GetBroadcast retrieves a broadcast by ID, with its variations' templates when opts asks for
// them and the member may read templates.
func (s *BroadcastService) GetBroadcast(ctx context.Context, workspaceID, broadcastID string, opts domain.GetBroadcastOptions) (*domain.Broadcast, error) {
	// Authenticate user for workspace
	var err error
	ctx, _, userWorkspace, err := s.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
	if err != nil {
		s.logger.WithField("broadcast_id", broadcastID).Error("Failed to authenticate user for workspace")
		return nil, fmt.Errorf("failed to authenticate user: %w", err)
	}

	// Check permission for reading broadcasts
	if !userWorkspace.HasPermission(domain.PermissionResourceBroadcasts, domain.PermissionTypeRead) {
		return nil, domain.NewPermissionError(
			domain.PermissionResourceBroadcasts,
			domain.PermissionTypeRead,
			"Insufficient permissions: read access to broadcasts required",
		)
	}

	broadcast, err := s.repo.GetBroadcast(ctx, workspaceID, broadcastID)
	if err != nil {
		return nil, err
	}
	if opts.WithTemplates && userWorkspace.HasPermission(domain.PermissionResourceTemplates, domain.PermissionTypeRead) {
		s.setVariationTemplates(ctx, workspaceID, broadcast)
	}
	return broadcast, nil
}

// setVariationTemplates sets on each variation the latest version of its template, the one
// that is sent. A template that cannot be read leaves its variation without it, and the
// broadcast is still answered. The caller checks Templates read first: without it every
// lookup would be refused and logged.
func (s *BroadcastService) setVariationTemplates(ctx context.Context, workspaceID string, broadcast *domain.Broadcast) {
	for i, variation := range broadcast.TestSettings.Variations {
		if variation.TemplateID == "" {
			continue
		}
		template, err := s.templateSvc.GetTemplateByID(ctx, workspaceID, variation.TemplateID, 0)
		if err != nil {
			s.logger.WithFields(map[string]interface{}{
				"error":        err.Error(),
				"broadcast_id": broadcast.ID,
				"template_id":  variation.TemplateID,
			}).Warn("Failed to fetch template for broadcast variation")
			continue
		}
		broadcast.SetTemplateForVariation(i, template)
	}
}

// UpdateBroadcast updates an existing broadcast
func (s *BroadcastService) UpdateBroadcast(ctx context.Context, request *domain.UpdateBroadcastRequest) (*domain.Broadcast, error) {
	// Authenticate user for workspace
	var err error
	ctx, _, userWorkspace, err := s.authService.AuthenticateUserForWorkspace(ctx, request.WorkspaceID)
	if err != nil {
		s.logger.WithField("broadcast_id", request.ID).Error("Failed to authenticate user for workspace")
		return nil, fmt.Errorf("failed to authenticate user: %w", err)
	}

	// Check permission for writing broadcasts
	if !userWorkspace.HasPermission(domain.PermissionResourceBroadcasts, domain.PermissionTypeWrite) {
		return nil, domain.NewPermissionError(
			domain.PermissionResourceBroadcasts,
			domain.PermissionTypeWrite,
			"Insufficient permissions: write access to broadcasts required",
		)
	}

	// The broadcast is read locked and written in one transaction: the write carries every
	// column, status and schedule included, so an unlocked read let a save landing next to a
	// status change (UnscheduleBroadcast sending it back to draft) write the old status back,
	// and a scheduled broadcast whose task was deleted would never send.
	var updatedBroadcast *domain.Broadcast
	err = s.repo.WithTransaction(ctx, request.WorkspaceID, func(tx *sql.Tx) error {
		existingBroadcast, err := s.repo.GetBroadcastForUpdateTx(ctx, tx, request.WorkspaceID, request.ID)
		if err != nil {
			s.logger.Error("Failed to get broadcast for update")
			return err
		}

		// Validate writes the request into existingBroadcast: the stored feed is copied before.
		storedFeed := recipientFeedOf(existingBroadcast)

		// Validate and update broadcast fields
		updatedBroadcast, err = request.Validate(existingBroadcast)
		if err != nil {
			s.logger.Error("Failed to validate broadcast update request")
			return err
		}

		if err := requireContactsReadForRecipientFeed(userWorkspace, storedFeed, recipientFeedOf(updatedBroadcast)); err != nil {
			return err
		}

		// Only senders the request sets are checked: a patch that leaves test_settings out
		// keeps the stored variations and must not be blocked by a sender removed since.
		if request.TestSettingsProvided() {
			if err := s.requireKnownVariationSenders(ctx, request.WorkspaceID, updatedBroadcast.TestSettings.Variations); err != nil {
				return err
			}
		}

		updatedBroadcast.UpdatedAt = time.Now().UTC()
		if err := s.repo.UpdateBroadcastTx(ctx, tx, updatedBroadcast); err != nil {
			s.logger.Error("Failed to update broadcast in repository")
			return err
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	s.logger.Info("Broadcast updated successfully")

	return updatedBroadcast, nil
}

// EstimateAudience counts the recipients of an audience with CountContactsForBroadcast, the
// count the send uses. An unknown list or segment counts 0.
func (s *BroadcastService) EstimateAudience(ctx context.Context, workspaceID string, audience domain.AudienceSettings) (int, error) {
	ctx, _, userWorkspace, err := s.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
	if err != nil {
		return 0, fmt.Errorf("failed to authenticate user: %w", err)
	}

	required := []domain.PermissionResource{domain.PermissionResourceBroadcasts, domain.PermissionResourceLists}
	if len(audience.Segments) > 0 {
		required = append(required, domain.PermissionResourceSegments)
	}
	for _, resource := range required {
		if !userWorkspace.HasPermission(resource, domain.PermissionTypeRead) {
			return 0, domain.NewPermissionError(resource, domain.PermissionTypeRead,
				fmt.Sprintf("Insufficient permissions: read access to %s required", resource))
		}
	}

	count, err := s.contactRepo.CountContactsForBroadcast(ctx, workspaceID, audience)
	if err != nil {
		return 0, fmt.Errorf("failed to estimate audience: %w", err)
	}
	return count, nil
}

// ListBroadcasts retrieves a list of broadcasts with pagination
func (s *BroadcastService) ListBroadcasts(ctx context.Context, params domain.ListBroadcastsParams) (*domain.BroadcastListResponse, error) {
	// Authenticate user for workspace
	var err error
	ctx, _, userWorkspace, err := s.authService.AuthenticateUserForWorkspace(ctx, params.WorkspaceID)
	if err != nil {
		s.logger.Error("Failed to authenticate user for workspace")
		return nil, fmt.Errorf("failed to authenticate user: %w", err)
	}

	// Check permission for reading broadcasts
	if !userWorkspace.HasPermission(domain.PermissionResourceBroadcasts, domain.PermissionTypeRead) {
		return nil, domain.NewPermissionError(
			domain.PermissionResourceBroadcasts,
			domain.PermissionTypeRead,
			"Insufficient permissions: read access to broadcasts required",
		)
	}

	// Apply default values for pagination if not provided
	if params.Limit <= 0 {
		params.Limit = 50 // Default limit
	}
	if params.Limit > 100 {
		params.Limit = 100 // Maximum limit
	}
	if params.Offset < 0 {
		params.Offset = 0 // Ensure offset is not negative
	}

	response, err := s.repo.ListBroadcasts(ctx, params)
	if err != nil {
		s.logger.Error("Failed to list broadcasts from repository")
		return nil, err
	}

	// Without Templates read the broadcasts come back without their templates.
	if params.WithTemplates && userWorkspace.HasPermission(domain.PermissionResourceTemplates, domain.PermissionTypeRead) {
		for _, broadcast := range response.Broadcasts {
			s.setVariationTemplates(ctx, params.WorkspaceID, broadcast)
		}
	}

	s.logger.Info("Broadcasts listed successfully")

	return response, nil
}

// ScheduleBroadcast schedules a broadcast for sending
func (s *BroadcastService) ScheduleBroadcast(ctx context.Context, request *domain.ScheduleBroadcastRequest) error {
	// Authenticate user for workspace
	var err error
	ctx, _, userWorkspace, err := s.authService.AuthenticateUserForWorkspace(ctx, request.WorkspaceID)
	if err != nil {
		s.logger.WithField("broadcast_id", request.ID).Error("Failed to authenticate user for workspace")
		return fmt.Errorf("failed to authenticate user: %w", err)
	}

	// Check permission for writing broadcasts
	if !userWorkspace.HasPermission(domain.PermissionResourceBroadcasts, domain.PermissionTypeWrite) {
		return domain.NewPermissionError(
			domain.PermissionResourceBroadcasts,
			domain.PermissionTypeWrite,
			"Insufficient permissions: write access to broadcasts required",
		)
	}

	// Validate the request
	if err := request.Validate(); err != nil {
		s.logger.Error("Failed to validate schedule broadcast request")
		return err
	}

	// Get workspace to check for email provider configuration
	workspace, err := s.workspaceRepo.GetByID(ctx, request.WorkspaceID)
	if err != nil {
		s.logger.Error("Failed to get workspace for scheduling broadcast")
		return fmt.Errorf("failed to get workspace: %w", err)
	}

	// Check if workspace has a marketing email provider configured
	emailProvider, err := workspace.GetEmailProvider(true) // true for marketing emails
	if err != nil {
		s.logger.Error("Failed to get email provider configuration")
		return fmt.Errorf("failed to get email provider: %w", err)
	}

	if emailProvider == nil {
		s.logger.Error("Cannot schedule broadcast: no marketing email provider configured for workspace")
		return fmt.Errorf("no marketing email provider configured for this workspace")
	}

	// The task is written in the request, before the broadcast commits: a task that cannot
	// be written fails the request and rolls the broadcast back, instead of leaving a
	// scheduled broadcast nothing sends. A task left by a broadcast write that then rolls
	// back finds a draft, which the orchestrator never sends.
	var taskID string
	err = s.repo.WithTransaction(ctx, request.WorkspaceID, func(tx *sql.Tx) error {
		// The broadcast is read with its lock: two schedules of the same draft would both
		// read it as a draft, and the second would start its task over under the first.
		bcast, err := s.repo.GetBroadcastForUpdateTx(ctx, tx, request.WorkspaceID, request.ID)
		if err != nil {
			s.logger.Error("Failed to get broadcast for scheduling")
			return err
		}

		// Only draft broadcasts can be scheduled
		if bcast.Status != domain.BroadcastStatusDraft {
			err := domain.NewInvalidStateError("broadcast", bcast.ID, "schedule", string(bcast.Status))
			s.logger.Error("Cannot schedule broadcast with non-draft status")
			return err
		}

		// A sender chosen on a variation may have left the integration since the broadcast
		// was saved: refuse rather than send from another address.
		if err := domain.CheckVariationSenders(emailProvider, bcast.TestSettings.Variations); err != nil {
			return err
		}

		// Fetch global feed if configured
		if bcast.DataFeed != nil && bcast.DataFeed.GlobalFeed != nil && bcast.DataFeed.GlobalFeed.Enabled {
			// Get list information for the payload
			var listName string
			if bcast.Audience.List != "" {
				list, listErr := s.listService.GetListByID(ctx, request.WorkspaceID, bcast.Audience.List)
				if listErr != nil {
					s.logger.WithField("list_id", bcast.Audience.List).Warn("Failed to get list for global feed payload")
				} else if list != nil {
					listName = list.Name
				}
			}

			payload := &domain.GlobalFeedRequestPayload{
				Broadcast: domain.GlobalFeedBroadcast{
					ID:   bcast.ID,
					Name: bcast.Name,
				},
				List: domain.GlobalFeedList{
					ID:   bcast.Audience.List,
					Name: listName,
				},
				Workspace: domain.GlobalFeedWorkspace{
					ID:   workspace.ID,
					Name: workspace.Name,
				},
			}

			feedData, fetchErr := s.dataFeedFetcher.FetchGlobal(ctx, bcast.DataFeed.GlobalFeed, payload)
			if fetchErr != nil {
				s.logger.WithFields(map[string]interface{}{
					"broadcast_id": bcast.ID,
					"url":          bcast.DataFeed.GlobalFeed.URL,
					"error":        fetchErr.Error(),
				}).Error("Failed to fetch global feed")
				return fmt.Errorf("failed to fetch global feed: %w", fetchErr)
			}

			// If feedData is nil, the feed was disabled or not configured
			if feedData != nil {
				now := time.Now().UTC()
				bcast.DataFeed.GlobalFeedData = feedData
				bcast.DataFeed.GlobalFeedFetchedAt = &now

				s.logger.WithFields(map[string]interface{}{
					"broadcast_id": bcast.ID,
					"data_keys":    len(feedData),
				}).Info("Global feed data fetched successfully")
			}
		}

		// Update broadcast status and scheduling info
		bcast.Status = domain.BroadcastStatusScheduled
		bcast.UpdatedAt = time.Now().UTC()

		if request.SendNow {
			// If sending immediately, set status to sending
			bcast.Status = domain.BroadcastStatusProcessing
			now := time.Now().UTC()
			bcast.StartedAt = &now
		} else {
			// Update the schedule settings with the requested settings
			bcast.Schedule.IsScheduled = true
			bcast.Schedule.ScheduledDate = request.ScheduledDate
			bcast.Schedule.ScheduledTime = request.ScheduledTime
			bcast.Schedule.Timezone = request.Timezone
			bcast.Schedule.UseRecipientTimezone = request.UseRecipientTimezone
		}

		// Persist the changes
		err = s.repo.UpdateBroadcastTx(ctx, tx, bcast)
		if err != nil {
			s.logger.Error("Failed to update broadcast in repository")
			return err
		}

		var scheduledAt *time.Time
		if !request.SendNow && bcast.Schedule.IsScheduled {
			if scheduledTime, parseErr := bcast.Schedule.ParseScheduledDateTime(); parseErr == nil && !scheduledTime.IsZero() {
				scheduledAt = &scheduledTime
			}
		}
		taskID, err = s.taskService.ScheduleBroadcastTask(ctx, request.WorkspaceID, request.ID, request.SendNow, scheduledAt)
		return err
	})
	if err != nil {
		return err
	}

	// Sent now: this broadcast's task runs once the broadcast has committed.
	if request.SendNow {
		s.taskService.RunTaskNow(request.WorkspaceID, taskID)
	}
	return nil
}

// pausableBroadcastStatuses are the statuses of a broadcast that is sending: its task queues
// recipients (processing, and an A/B test's testing and winner_selected), it waits for the
// winner of its A/B test (test_completed), or the queue still sends what was queued
// (processed). A pause stops all of it, and a resume goes back to where it was.
var pausableBroadcastStatuses = []domain.BroadcastStatus{
	domain.BroadcastStatusProcessing,
	domain.BroadcastStatusProcessed,
	domain.BroadcastStatusTesting,
	domain.BroadcastStatusTestCompleted,
	domain.BroadcastStatusWinnerSelected,
}

// undeletableBroadcastStatuses are the statuses of a broadcast whose task can still queue
// emails, or whose queued emails wait for a resume. Deleting it touches neither, so emails
// could still go out for a broadcast nobody can see, or wait forever. Cancelling it first
// empties its queue.
var undeletableBroadcastStatuses = []domain.BroadcastStatus{
	domain.BroadcastStatusProcessing,
	domain.BroadcastStatusPaused,
	domain.BroadcastStatusTesting,
	domain.BroadcastStatusTestCompleted,
	domain.BroadcastStatusWinnerSelected,
}

// cancellableBroadcastStatuses are the statuses a broadcast can be cancelled from: scheduled,
// paused, or sending.
var cancellableBroadcastStatuses = append([]domain.BroadcastStatus{
	domain.BroadcastStatusScheduled,
	domain.BroadcastStatusPaused,
}, pausableBroadcastStatuses...)

// PauseBroadcast pauses a sending broadcast
func (s *BroadcastService) PauseBroadcast(ctx context.Context, request *domain.PauseBroadcastRequest) error {
	// Authenticate user for workspace
	var err error
	ctx, _, userWorkspace, err := s.authService.AuthenticateUserForWorkspace(ctx, request.WorkspaceID)
	if err != nil {
		s.logger.WithField("broadcast_id", request.ID).Error("Failed to authenticate user for workspace")
		return fmt.Errorf("failed to authenticate user: %w", err)
	}

	// Check permission for writing broadcasts
	if !userWorkspace.HasPermission(domain.PermissionResourceBroadcasts, domain.PermissionTypeWrite) {
		return domain.NewPermissionError(
			domain.PermissionResourceBroadcasts,
			domain.PermissionTypeWrite,
			"Insufficient permissions: write access to broadcasts required",
		)
	}

	// Validate the request
	if err := request.Validate(); err != nil {
		s.logger.Error("Failed to validate pause broadcast request")
		return err
	}

	// Using a channel to wait for the event callback
	done := make(chan error, 1)

	// Use transaction to retrieve, update the broadcast, and publish the event
	err = s.repo.WithTransaction(ctx, request.WorkspaceID, func(tx *sql.Tx) error {
		// Retrieve the broadcast
		broadcast, err := s.repo.GetBroadcastForUpdateTx(ctx, tx, request.WorkspaceID, request.ID)
		if err != nil {
			s.logger.Error("Failed to get broadcast for pausing")
			return err
		}

		// Only a sending broadcast can be paused: its task queuing recipients (Phase 1), an
		// A/B test at any step, or the queue draining what was queued (Phase 2, processed).
		if !slices.Contains(pausableBroadcastStatuses, broadcast.Status) {
			err := domain.NewInvalidStateError("broadcast", broadcast.ID, "pause", string(broadcast.Status))
			s.logger.Error("Cannot pause broadcast with invalid status")
			return err
		}

		// Update broadcast status and pause info
		broadcast.Status = domain.BroadcastStatusPaused
		now := time.Now().UTC()
		broadcast.PausedAt = &now
		broadcast.UpdatedAt = now

		// Use status-only update so we can pause a broadcast that's already
		// in the Processed phase-2 state. UpdateBroadcastTx rejects terminal states.
		err = s.repo.UpdateBroadcastStatusTx(ctx, tx, broadcast)
		if err != nil {
			s.logger.Error("Failed to update broadcast in repository")
			return err
		}

		// Pause queued email rows for this broadcast so the worker skips them.
		pausedCount, pauseErr := s.emailQueueRepo.PauseBySourceTx(ctx, tx, domain.EmailQueueSourceBroadcast, broadcast.ID)
		if pauseErr != nil {
			s.logger.WithField("broadcast_id", broadcast.ID).Error("Failed to pause email queue entries")
			return pauseErr
		}
		s.logger.WithFields(map[string]interface{}{
			"broadcast_id":       broadcast.ID,
			"paused_queue_count": pausedCount,
		}).Info("Broadcast paused successfully")

		// Create an event with acknowledgment callback
		eventPayload := domain.EventPayload{
			Type:        domain.EventBroadcastPaused,
			WorkspaceID: request.WorkspaceID,
			EntityID:    request.ID,
			Data: map[string]interface{}{
				"broadcast_id": request.ID,
			},
		}

		// Publish the event with callback within the transaction
		s.eventBus.PublishWithAck(ctx, eventPayload, func(eventErr error) {
			if eventErr != nil {
				// Event processing failed, log the error
				s.logger.WithFields(map[string]interface{}{
					"broadcast_id": request.ID,
					"workspace_id": request.WorkspaceID,
					"error":        eventErr.Error(),
				}).Error("Failed to process pause broadcast event")

				// Since we're still in the same transaction, we don't need to rollback explicitly
				// The outer transaction will be rolled back when we return an error

				done <- fmt.Errorf("failed to process pause event: %w", eventErr)
			} else {
				s.logger.WithField("broadcast_id", request.ID).Info("Pause broadcast event processed successfully")
				done <- nil
			}
		})

		// Wait for the event processing to complete
		select {
		case eventErr := <-done:
			if eventErr != nil {
				// If the event processing failed, roll back the transaction by returning an error
				return eventErr
			}
			// If event processing succeeded, commit the transaction
			return nil
		case <-ctx.Done():
			// If context is cancelled, roll back transaction by returning an error
			return ctx.Err()
		}
	})

	return err
}

// ResumeBroadcast resumes a paused broadcast
func (s *BroadcastService) ResumeBroadcast(ctx context.Context, request *domain.ResumeBroadcastRequest) error {
	// Authenticate user for workspace
	var err error
	ctx, _, userWorkspace, err := s.authService.AuthenticateUserForWorkspace(ctx, request.WorkspaceID)
	if err != nil {
		s.logger.WithField("broadcast_id", request.ID).Error("Failed to authenticate user for workspace")
		return fmt.Errorf("failed to authenticate user: %w", err)
	}

	// Check permission for writing broadcasts
	if !userWorkspace.HasPermission(domain.PermissionResourceBroadcasts, domain.PermissionTypeWrite) {
		return domain.NewPermissionError(
			domain.PermissionResourceBroadcasts,
			domain.PermissionTypeWrite,
			"Insufficient permissions: write access to broadcasts required",
		)
	}

	// Validate the request
	if err := request.Validate(); err != nil {
		s.logger.Error("Failed to validate resume broadcast request")
		return err
	}

	// Determined in the transaction, published once it commits.
	startNow := false

	err = s.repo.WithTransaction(ctx, request.WorkspaceID, func(tx *sql.Tx) error {
		// The broadcast is read with its lock: the status write below has no condition, so
		// two resumes reading it unlocked would both pass the paused check and both act.
		broadcast, err := s.repo.GetBroadcastForUpdateTx(ctx, tx, request.WorkspaceID, request.ID)
		if err != nil {
			s.logger.Error("Failed to get broadcast for resuming")
			return err
		}

		// Only paused broadcasts can be resumed
		if broadcast.Status != domain.BroadcastStatusPaused {
			err := domain.NewInvalidStateError("broadcast", broadcast.ID, "resume", string(broadcast.Status))
			s.logger.Error("Cannot resume broadcast with invalid status")
			return err
		}

		// A broadcast with recipients still to enqueue resolves their sender again, which
		// may have left the integration during the pause. One whose recipients are all
		// queued only releases emails that already carry their sender: its completion
		// date, or its task's cursor at the end of the list when the pause came before
		// the run wrote that date.
		// The task is read only while the run may still have recipients to enqueue: a
		// broadcast past its completion date has a completed task.
		var task *domain.Task
		if broadcast.CompletedAt == nil {
			found, readErr := s.taskRepo.GetTaskByBroadcastID(ctx, request.WorkspaceID, broadcast.ID)
			switch {
			case readErr == nil:
				task = found
			case !errors.Is(readErr, domain.ErrTaskNotFound):
				// The budget is then reset by the resume event alone, after the commit.
				s.logger.WithFields(map[string]interface{}{
					"broadcast_id": broadcast.ID,
					"error":        readErr.Error(),
				}).Warn("Failed to read the task of the broadcast to resume")
			}
			if !allRecipientsQueued(task) {
				if err := s.requireKnownVariationSenders(ctx, request.WorkspaceID, broadcast.VariationsToSend()); err != nil {
					return err
				}
			}
		}

		// Update broadcast status
		now := time.Now().UTC()
		broadcast.UpdatedAt = now

		// Determine the new status based on pause phase and scheduling.
		startNow = false

		if broadcast.CompletedAt != nil {
			// Phase-2 pause: orchestrator already finished enqueueing. Restore to processed
			// so the worker can drain remaining (now un-paused) queue rows.
			// Do NOT set start_now — the task is completed and must not be re-run.
			broadcast.Status = domain.BroadcastStatusProcessed
			s.logger.Info("Broadcast resumed to processed status (Phase 2)")
		} else if abStatus, ok := resumedABStatus(broadcast); ok {
			// An A/B test goes back to the step it was paused at; its task, parked by the
			// pause, is woken by the resume event.
			broadcast.Status = abStatus
			startNow = true
			if err := s.countTestPause(ctx, tx, broadcast, now); err != nil {
				return err
			}
			s.logger.WithField("status", string(abStatus)).Info("A/B test broadcast resumed")
		} else if broadcast.Schedule.IsScheduled {
			// Phase-1 pause: originally scheduled flow.
			scheduledTime, err := broadcast.Schedule.ParseScheduledDateTime()
			isScheduledInFuture := err == nil && scheduledTime.After(now) && broadcast.StartedAt == nil

			if isScheduledInFuture {
				broadcast.Status = domain.BroadcastStatusScheduled
				s.logger.Info("Broadcast resumed to scheduled status")
			} else {
				// If scheduled time has passed or there was an error parsing it
				broadcast.Status = domain.BroadcastStatusProcessing
				startNow = true
				if broadcast.StartedAt == nil {
					broadcast.StartedAt = &now
				}
				s.logger.Info("Broadcast resumed to sending status")
			}
		} else {
			// Phase-1 pause: not scheduled, resume sending.
			broadcast.Status = domain.BroadcastStatusProcessing
			startNow = true
			if broadcast.StartedAt == nil {
				broadcast.StartedAt = &now
			}
			s.logger.Info("Broadcast resumed to sending status")
		}

		// Clear the paused timestamp and reason
		broadcast.PausedAt = nil
		broadcast.PauseReason = nil

		// Status-only update — Phase-2 resume target is Processed, which the
		// general UpdateBroadcastTx would reject.
		err = s.repo.UpdateBroadcastStatusTx(ctx, tx, broadcast)
		if err != nil {
			s.logger.Error("Failed to update broadcast in repository")
			return err
		}

		// Un-pause queued email rows for this broadcast so the worker picks them up again.
		resumedCount, resumeErr := s.emailQueueRepo.ResumeBySourceTx(ctx, tx, domain.EmailQueueSourceBroadcast, broadcast.ID)
		if resumeErr != nil {
			s.logger.WithField("broadcast_id", broadcast.ID).Error("Failed to resume email queue entries")
			return resumeErr
		}
		s.logger.WithFields(map[string]interface{}{
			"broadcast_id":        broadcast.ID,
			"resumed_queue_count": resumedCount,
		}).Info("Broadcast resumed successfully")

		// The task's fresh retry budget is written before the resume commits (the task
		// lives in the system database, outside this transaction). A run that fails while
		// the broadcast is paused reads the broadcast, then its task, before it fails the
		// broadcast for good: a broadcast read as resumed means the task read sees the
		// budget. Reset after the commit, by the resume event, the run could read the
		// broadcast resumed and the task at its last attempt, and fail a resumed broadcast.
		// A failed read of the task or a failed reset is logged: the resume event resets the
		// budget again, after the commit.
		if task != nil && task.Status != domain.TaskStatusCompleted {
			if resetErr := s.taskRepo.ResetRetryBudget(ctx, request.WorkspaceID, task.ID); resetErr != nil {
				s.logger.WithFields(map[string]interface{}{
					"broadcast_id": broadcast.ID,
					"task_id":      task.ID,
					"error":        resetErr.Error(),
				}).Error("Failed to reset the retry budget of the resumed broadcast's task")
			}
		}

		return nil
	})
	if err != nil {
		return err
	}

	// The wake of the broadcast's task follows the commit: a run that found the broadcast
	// paused parks its task, and either this wake finds the parked task or the run's own
	// read after its park sees the resume. Published inside the transaction, the wake could
	// find the task before the resume was visible to that read, and the task stayed parked.
	// The resume is committed by now, so a failed acknowledgment is logged, not returned.
	eventPayload := domain.EventPayload{
		Type:        domain.EventBroadcastResumed,
		WorkspaceID: request.WorkspaceID,
		EntityID:    request.ID,
		Data: map[string]interface{}{
			"broadcast_id": request.ID,
			"start_now":    startNow,
		},
	}
	done := make(chan error, 1)
	s.eventBus.PublishWithAck(ctx, eventPayload, func(eventErr error) { done <- eventErr })
	var eventErr error
	select {
	case eventErr = <-done:
	case <-ctx.Done():
		eventErr = ctx.Err()
	}
	if eventErr != nil {
		s.logger.WithFields(map[string]interface{}{
			"broadcast_id": request.ID,
			"workspace_id": request.WorkspaceID,
			"error":        eventErr.Error(),
		}).Error("Failed to process resume broadcast event after the resume committed")
	}
	return nil
}

// resumedABStatus is the status a paused A/B test resumes in, when its sending started: the
// winner chosen, winner_selected; its test sent and no winner yet, test_completed; its test
// under way, testing. A winner and a test sent are written only once the sending started,
// so they are enough whatever the start date; a test under way is told by the start date.
// ok is false for a broadcast without an A/B test, or one that never started sending, which
// resume as before.
func resumedABStatus(broadcast *domain.Broadcast) (status domain.BroadcastStatus, ok bool) {
	if !broadcast.TestSettings.Enabled {
		return "", false
	}
	switch {
	case broadcast.WinningTemplate != nil:
		return domain.BroadcastStatusWinnerSelected, true
	case broadcast.TestSentAt != nil:
		return domain.BroadcastStatusTestCompleted, true
	case broadcast.StartedAt != nil:
		return domain.BroadcastStatusTesting, true
	}
	return "", false
}

// countTestPause adds the time a test waiting for its winner spent paused to its
// test_paused_seconds, so the automatic winner is not picked on a sample whose emails the
// pause held. The test's clock starts at test_sent_at, the end of its sample: a pause before
// it, or once a winner is chosen, counts nothing. The write holds only while the broadcast is
// the paused one this resume read (its read takes no lock): a second resume is refused.
func (s *BroadcastService) countTestPause(ctx context.Context, tx *sql.Tx, broadcast *domain.Broadcast, now time.Time) error {
	if broadcast.Status != domain.BroadcastStatusTestCompleted || broadcast.TestSentAt == nil || broadcast.PausedAt == nil {
		return nil
	}
	seconds := int(math.Ceil(now.Sub(*broadcast.PausedAt).Seconds()))
	if seconds <= 0 {
		return nil
	}
	counted, err := s.repo.AddTestPauseTx(ctx, tx, broadcast.WorkspaceID, broadcast.ID, *broadcast.PausedAt, seconds)
	if err != nil {
		s.logger.WithField("broadcast_id", broadcast.ID).Error("Failed to count the time the A/B test spent paused")
		return err
	}
	if !counted {
		return domain.NewValidationError("the broadcast is no longer paused")
	}
	broadcast.TestPausedSeconds += seconds
	return nil
}

// allRecipientsQueued reports whether the broadcast's task has queued every recipient: its
// state is past the test phase and its cursor at the end of the list. No task (one that
// could not be read) answers false, so the caller keeps its check.
func allRecipientsQueued(task *domain.Task) bool {
	if task == nil || task.State == nil || task.State.SendBroadcast == nil {
		return false
	}
	state := task.State.SendBroadcast
	return (state.Phase == "single" || state.Phase == "winner") &&
		state.TotalRecipients > 0 && state.RecipientOffset >= int64(state.TotalRecipients)
}

// CancelBroadcast cancels a scheduled broadcast
func (s *BroadcastService) CancelBroadcast(ctx context.Context, request *domain.CancelBroadcastRequest) error {
	// Authenticate user for workspace
	var err error
	ctx, _, userWorkspace, err := s.authService.AuthenticateUserForWorkspace(ctx, request.WorkspaceID)
	if err != nil {
		s.logger.WithField("broadcast_id", request.ID).Error("Failed to authenticate user for workspace")
		return fmt.Errorf("failed to authenticate user: %w", err)
	}

	// Check permission for writing broadcasts
	if !userWorkspace.HasPermission(domain.PermissionResourceBroadcasts, domain.PermissionTypeWrite) {
		return domain.NewPermissionError(
			domain.PermissionResourceBroadcasts,
			domain.PermissionTypeWrite,
			"Insufficient permissions: write access to broadcasts required",
		)
	}

	// Validate the request
	if err := request.Validate(); err != nil {
		s.logger.Error("Failed to validate cancel broadcast request")
		return err
	}

	// Using a channel to wait for the event callback
	done := make(chan error, 1)

	// Use transaction to retrieve, update the broadcast, and publish the event
	err = s.repo.WithTransaction(ctx, request.WorkspaceID, func(tx *sql.Tx) error {
		// Retrieve the broadcast
		broadcast, err := s.repo.GetBroadcastForUpdateTx(ctx, tx, request.WorkspaceID, request.ID)
		if err != nil {
			s.logger.Error("Failed to get broadcast for cancellation")
			return err
		}

		// Cancel is allowed from scheduled, paused, or any sending status: processing
		// (mid-enqueue), an A/B test at any step, or processed (mid-drain).
		if !slices.Contains(cancellableBroadcastStatuses, broadcast.Status) {
			err := domain.NewInvalidStateError("broadcast", broadcast.ID, "cancel", string(broadcast.Status))
			s.logger.Error("Cannot cancel broadcast with invalid status")
			return err
		}

		// Update broadcast status and cancellation info
		broadcast.Status = domain.BroadcastStatusCancelled
		now := time.Now().UTC()
		broadcast.CancelledAt = &now
		broadcast.UpdatedAt = now

		// Status-only update — cancellation from Processed needs to bypass the
		// terminal-state guard in UpdateBroadcastTx.
		err = s.repo.UpdateBroadcastStatusTx(ctx, tx, broadcast)
		if err != nil {
			s.logger.Error("Failed to update broadcast in repository")
			return err
		}

		// Delete any queued email rows for this broadcast. Processing rows are left alone —
		// they'll complete naturally (bounded tail, ≤ batch size).
		cancelledCount, deleteErr := s.emailQueueRepo.DeleteBySourceTx(ctx, tx, domain.EmailQueueSourceBroadcast, broadcast.ID)
		if deleteErr != nil {
			s.logger.WithField("broadcast_id", broadcast.ID).Error("Failed to delete email queue entries")
			return deleteErr
		}
		s.logger.WithFields(map[string]interface{}{
			"broadcast_id":          broadcast.ID,
			"cancelled_queue_count": cancelledCount,
		}).Info("Broadcast cancelled successfully")

		// Create an event with acknowledgment callback
		eventPayload := domain.EventPayload{
			Type:        domain.EventBroadcastCancelled,
			WorkspaceID: request.WorkspaceID,
			EntityID:    request.ID,
			Data: map[string]interface{}{
				"broadcast_id": request.ID,
			},
		}

		// Publish the event with callback within the transaction
		s.eventBus.PublishWithAck(ctx, eventPayload, func(eventErr error) {
			if eventErr != nil {
				// Event processing failed, log the error
				s.logger.WithFields(map[string]interface{}{
					"broadcast_id": request.ID,
					"workspace_id": request.WorkspaceID,
					"error":        eventErr.Error(),
				}).Error("Failed to process cancel broadcast event")

				// Since we're still in the same transaction, we don't need to rollback explicitly
				// The outer transaction will be rolled back when we return an error

				done <- fmt.Errorf("failed to process cancel event: %w", eventErr)
			} else {
				s.logger.WithField("broadcast_id", request.ID).Info("Cancel broadcast event processed successfully")
				done <- nil
			}
		})

		// Wait for the event processing to complete
		select {
		case eventErr := <-done:
			if eventErr != nil {
				// If the event processing failed, roll back the transaction by returning an error
				return eventErr
			}
			// If event processing succeeded, commit the transaction
			return nil
		case <-ctx.Done():
			// If context is cancelled, roll back transaction by returning an error
			return ctx.Err()
		}
	})

	return err
}

// errUnscheduleSendStarted refuses to send a broadcast back to draft once its sending started:
// the emails already queued or sent would stay out, and a new schedule would send to the whole
// audience again. Pause refuses a scheduled broadcast, so Cancel is the way out.
var errUnscheduleSendStarted = domain.NewValidationError("the broadcast has started sending: cancel it instead")

// taskShowsSendStarted reports whether a broadcast's task shows its sending started: it is
// running or completed, a run holds its lease, a run took place since it was (re)scheduled, or it
// saved progress. A rescheduled task keeps the last_run_at of an earlier run but gets a new
// created_at (ResetBroadcastTaskTx), so only a run after that date counts.
func taskShowsSendStarted(task *domain.Task, now time.Time) bool {
	if task.Status == domain.TaskStatusRunning || task.Status == domain.TaskStatusCompleted {
		return true
	}
	if task.TimeoutAfter != nil && task.TimeoutAfter.After(now) {
		return true
	}
	if task.LastRunAt != nil && task.LastRunAt.After(task.CreatedAt) {
		return true
	}
	if task.State != nil && task.State.SendBroadcast != nil {
		progress := task.State.SendBroadcast
		if progress.RecipientOffset > 0 || progress.EnqueuedCount > 0 {
			return true
		}
	}
	return false
}

// UnscheduleBroadcast sends a scheduled broadcast whose sending has not started back to draft,
// keeping its date and time, and deletes its send task.
//
// The broadcast lives in the workspace database and its task in the system one. The locks are
// taken in the order ScheduleBroadcast and CancelBroadcast use, broadcast then task, so two of
// these flows cannot wait on each other across the two databases, where PostgreSQL cannot see the
// cycle. The tasks are deleted while the broadcast is locked, but that deletion commits after the
// draft: a draft that fails to commit keeps its task, and a system commit that fails after the
// draft leaves a task for a draft, which the orchestrator never sends (refuseDraft) and a second
// call deletes. The other commit order could leave a scheduled broadcast with no task, which
// would never send.
//
// A scheduled broadcast leaves scheduled when its task's first sending run starts, and its
// start date can be missing (a failed write), while a send under way at the upgrade keeps
// scheduled until its next run, so "not started" is read from the start date, the emails
// queued or sent, and the task together. A broadcast in a sending status, or paused after its
// start, started sending: it is refused with the error that sends to Cancel. One paused with no
// start date (a run's last attempt before it started, or a start date that failed to be written)
// is refused with its own error, which also points to Cancel.
func (s *BroadcastService) UnscheduleBroadcast(ctx context.Context, request *domain.UnscheduleBroadcastRequest) error {
	var err error
	ctx, _, userWorkspace, err := s.authService.AuthenticateUserForWorkspace(ctx, request.WorkspaceID)
	if err != nil {
		s.logger.WithField("broadcast_id", request.ID).Error("Failed to authenticate user for workspace")
		return fmt.Errorf("failed to authenticate user: %w", err)
	}

	if !userWorkspace.HasPermission(domain.PermissionResourceBroadcasts, domain.PermissionTypeWrite) {
		return domain.NewPermissionError(
			domain.PermissionResourceBroadcasts,
			domain.PermissionTypeWrite,
			"Insufficient permissions: write access to broadcasts required",
		)
	}

	if err := request.Validate(); err != nil {
		return err
	}

	// The system transaction opens first but locks nothing until the broadcast is locked, and
	// commits last.
	return s.taskRepo.WithTransaction(ctx, func(taskTx *sql.Tx) error {
		return s.repo.WithTransaction(ctx, request.WorkspaceID, func(tx *sql.Tx) error {
			bcast, err := s.repo.GetBroadcastForUpdateTx(ctx, tx, request.WorkspaceID, request.ID)
			if err != nil {
				return err
			}

			switch bcast.Status {
			case domain.BroadcastStatusScheduled:
				if bcast.StartedAt != nil {
					return errUnscheduleSendStarted
				}
				active, err := s.repo.HasSendActivityTx(ctx, tx, bcast.ID)
				if err != nil {
					return err
				}
				if active {
					return errUnscheduleSendStarted
				}
			case domain.BroadcastStatusDraft:
				// Already a draft: an earlier call whose task deletion failed. Only its task is
				// left to delete, below.
			case domain.BroadcastStatusPaused:
				// No start date: a run's last attempt can pause a broadcast that never started.
				if bcast.StartedAt == nil {
					return domain.NewValidationError("the broadcast is paused: cancel it instead")
				}
				return errUnscheduleSendStarted
			case domain.BroadcastStatusProcessing, domain.BroadcastStatusProcessed,
				domain.BroadcastStatusTesting, domain.BroadcastStatusTestCompleted, domain.BroadcastStatusWinnerSelected:
				return errUnscheduleSendStarted
			default:
				return domain.NewValidationError(fmt.Sprintf(
					"only scheduled broadcasts can be sent back to draft, current status: %s", bcast.Status))
			}

			task, err := s.taskRepo.GetTaskByBroadcastIDTx(ctx, taskTx, request.WorkspaceID, bcast.ID)
			switch {
			case errors.Is(err, domain.ErrTaskNotFound):
				task = nil
			case err != nil:
				return err
			}

			if bcast.Status == domain.BroadcastStatusDraft && task == nil {
				return &domain.BroadcastNotScheduledError{ID: bcast.ID}
			}
			if bcast.Status == domain.BroadcastStatusScheduled && task != nil && taskShowsSendStarted(task, time.Now().UTC()) {
				return errUnscheduleSendStarted
			}

			// The tasks are deleted while the broadcast is still locked: deleted after its lock
			// was released, a schedule of the new draft could commit its task in between and lose
			// it to this deletion. The deletion commits with the system transaction, after the
			// draft: a draft that fails to commit keeps its task.
			deleted, err := s.taskRepo.DeleteBroadcastTasksTx(ctx, taskTx, request.WorkspaceID, bcast.ID)
			if err != nil {
				return err
			}
			s.logger.WithFields(map[string]interface{}{
				"broadcast_id":  bcast.ID,
				"deleted_tasks": deleted,
			}).Info("Broadcast sent back to draft")

			if bcast.Status == domain.BroadcastStatusDraft {
				return nil
			}
			// The date, time and timezone stay: the broadcast opens on the same schedule.
			bcast.Status = domain.BroadcastStatusDraft
			bcast.Schedule.IsScheduled = false
			bcast.UpdatedAt = time.Now().UTC()
			return s.repo.UpdateBroadcastTx(ctx, tx, bcast)
		})
	})
}

// DeleteBroadcast deletes a broadcast
func (s *BroadcastService) DeleteBroadcast(ctx context.Context, request *domain.DeleteBroadcastRequest) error {
	// Authenticate user for workspace
	var err error
	ctx, _, userWorkspace, err := s.authService.AuthenticateUserForWorkspace(ctx, request.WorkspaceID)
	if err != nil {
		s.logger.WithField("broadcast_id", request.ID).Error("Failed to authenticate user for workspace")
		return fmt.Errorf("failed to authenticate user: %w", err)
	}

	// Check permission for writing broadcasts
	if !userWorkspace.HasPermission(domain.PermissionResourceBroadcasts, domain.PermissionTypeWrite) {
		return domain.NewPermissionError(
			domain.PermissionResourceBroadcasts,
			domain.PermissionTypeWrite,
			"Insufficient permissions: write access to broadcasts required",
		)
	}

	// Validate the request
	if err := request.Validate(); err != nil {
		s.logger.Error("Failed to validate delete broadcast request")
		return err
	}

	// The status, the queue and the delete are read and written under the broadcast's
	// row lock, so a cancel, pause or resume cannot change either between the check and
	// the delete.
	err = s.repo.WithTransaction(ctx, request.WorkspaceID, func(tx *sql.Tx) error {
		broadcast, err := s.repo.GetBroadcastForUpdateTx(ctx, tx, request.WorkspaceID, request.ID)
		if err != nil {
			s.logger.Error("Failed to get broadcast for deletion")
			return err
		}

		// Its send task would outlive it; unscheduling removes the task.
		if broadcast.Status == domain.BroadcastStatusScheduled {
			s.logger.Error("Cannot delete a scheduled broadcast")
			return &domain.InvalidStateError{
				Entity: "broadcast", ID: broadcast.ID, Action: "delete", Status: string(broadcast.Status),
				Reason: "Unschedule it first: unscheduling removes its send task.",
			}
		}

		if slices.Contains(undeletableBroadcastStatuses, broadcast.Status) {
			s.logger.Error("Cannot delete a broadcast that can still send")
			return &domain.InvalidStateError{
				Entity: "broadcast", ID: broadcast.ID, Action: "delete", Status: string(broadcast.Status),
				Reason: "Cancel it first: cancelling empties its email queue.",
			}
		}

		// The queue worker sends a row without looking at its broadcast, and nothing
		// resumes a paused row once the broadcast is gone. Rows given up on send
		// nothing and do not count.
		counts, err := s.emailQueueRepo.GetSourceCountsTx(ctx, tx, domain.EmailQueueSourceBroadcast, broadcast.ID)
		if err != nil {
			s.logger.Error("Failed to count the broadcast's queued emails")
			return err
		}
		if waiting := counts.InFlight(); waiting > 0 {
			noun := "emails"
			if waiting == 1 {
				noun = "email"
			}
			reason := fmt.Sprintf("Its email queue still holds %d %s to send: ", waiting, noun)
			// Cancelling removes every waiting row but leaves those being sent.
			if slices.Contains(cancellableBroadcastStatuses, broadcast.Status) && waiting > counts.Processing {
				reason += "cancel it first, which empties the queue."
			} else {
				reason += "wait for the queue to empty."
			}
			s.logger.Error("Cannot delete a broadcast whose emails are still queued")
			return &domain.InvalidStateError{
				Entity: "broadcast", ID: broadcast.ID, Action: "delete", Status: string(broadcast.Status),
				Reason: reason,
			}
		}

		// The rows given up on would otherwise stay in the queue with no broadcast.
		if _, err := s.emailQueueRepo.DeleteTerminallyFailedBySourceTx(ctx, tx, domain.EmailQueueSourceBroadcast, broadcast.ID); err != nil {
			s.logger.Error("Failed to delete the broadcast's abandoned queue rows")
			return err
		}
		if err := s.repo.DeleteBroadcastTx(ctx, tx, request.WorkspaceID, request.ID); err != nil {
			s.logger.Error("Failed to delete broadcast from repository")
			return err
		}
		return nil
	})
	if err != nil {
		return err
	}

	s.logger.Info("Broadcast deleted successfully")

	return nil
}

// PauseForCircuitBreaker stops the broadcasts riding on an integration whose circuit
// has just opened, and tells the workspace owners why.
//
// This restores a behaviour the documentation still described but which stopped
// happening when broadcasts moved to the queue: the orchestrator's own breaker is
// unreachable now, and the queue worker's only rescheduled entries, silently. Left
// alone it is not a breaker at all — it resets after its cooldown and lets five more
// real attempts through every minute, so a provider that is down or over quota eats a
// campaign's retries a few at a time until there are none left.
//
// There is no user behind this call, so it authenticates nobody. It is idempotent by
// design: the breaker re-opens once per cooldown for as long as the outage lasts, and
// a broadcast already paused is left exactly as it is, pause reason included.
func (s *BroadcastService) PauseForCircuitBreaker(ctx context.Context, workspaceID, integrationID, reason string) error {
	sourceIDs, err := s.emailQueueRepo.ListActiveSourcesByIntegration(ctx, workspaceID, domain.EmailQueueSourceBroadcast, integrationID)
	if err != nil {
		return fmt.Errorf("failed to list broadcasts affected by the open circuit: %w", err)
	}

	for _, broadcastID := range sourceIDs {
		broadcast, err := s.repo.GetBroadcast(ctx, workspaceID, broadcastID)
		if err != nil {
			s.logger.WithFields(map[string]interface{}{
				"broadcast_id": broadcastID,
				"workspace_id": workspaceID,
				"error":        err.Error(),
			}).Error("Failed to load broadcast for circuit breaker pause")
			continue
		}

		// Only a broadcast that is actually going out can be stopped, an A/B test at any
		// step included. Anything else either has not started or has already been dealt with.
		if !slices.Contains(pausableBroadcastStatuses, broadcast.Status) {
			continue
		}

		now := time.Now().UTC()
		pauseReason := fmt.Sprintf("Circuit breaker triggered: %s", reason)
		broadcast.Status = domain.BroadcastStatusPaused
		broadcast.PausedAt = &now
		broadcast.PauseReason = &pauseReason
		broadcast.UpdatedAt = now

		err = s.repo.WithTransaction(ctx, workspaceID, func(tx *sql.Tx) error {
			if err := s.repo.UpdateBroadcastStatusTx(ctx, tx, broadcast); err != nil {
				return err
			}
			// Stop the queue too, or the worker keeps grinding through the same
			// integration and spending attempts the pause is meant to protect.
			_, err := s.emailQueueRepo.PauseBySourceTx(ctx, tx, domain.EmailQueueSourceBroadcast, broadcastID)
			return err
		})
		if err != nil {
			s.logger.WithFields(map[string]interface{}{
				"broadcast_id": broadcastID,
				"workspace_id": workspaceID,
				"error":        err.Error(),
			}).Error("Failed to pause broadcast for circuit breaker")
			continue
		}

		s.logger.WithFields(map[string]interface{}{
			"broadcast_id": broadcastID,
			"workspace_id": workspaceID,
			"pause_reason": pauseReason,
		}).Warn("Broadcast paused because the provider circuit opened")

		if s.eventBus != nil {
			// The alert to the workspace owners hangs off this event; the handler and
			// its email template already exist and were simply never reached.
			s.eventBus.Publish(ctx, domain.EventPayload{
				Type:        domain.EventBroadcastCircuitBreaker,
				WorkspaceID: workspaceID,
				EntityID:    broadcastID,
				Data: map[string]interface{}{
					"broadcast_id": broadcastID,
					"reason":       pauseReason,
					"error":        reason,
				},
			})
			s.eventBus.Publish(ctx, domain.EventPayload{
				Type:        domain.EventBroadcastPaused,
				WorkspaceID: workspaceID,
				EntityID:    broadcastID,
				Data: map[string]interface{}{
					"broadcast_id": broadcastID,
					"reason":       "circuit_breaker",
				},
			})
		}
	}

	return nil
}

// RetryFailedRecipients requeues the recipients this broadcast gave up on.
//
// It exists because the alternative was nothing: an entry that spent its attempts used
// to be deleted, so a campaign a provider had refused mid-flight simply reported itself
// complete, with no list of who had missed it and no way to try again. Those entries
// are now kept in a terminal state, and this is the only thing that revives them.
func (s *BroadcastService) RetryFailedRecipients(ctx context.Context, request *domain.RetryFailedBroadcastRequest) (int64, error) {
	ctx, _, userWorkspace, err := s.authService.AuthenticateUserForWorkspace(ctx, request.WorkspaceID)
	if err != nil {
		return 0, fmt.Errorf("failed to authenticate user: %w", err)
	}

	if !userWorkspace.HasPermission(domain.PermissionResourceBroadcasts, domain.PermissionTypeWrite) {
		return 0, domain.NewPermissionError(
			domain.PermissionResourceBroadcasts,
			domain.PermissionTypeWrite,
			"Insufficient permissions: write access to broadcasts required",
		)
	}

	if err := request.Validate(); err != nil {
		return 0, err
	}

	// The checks and the reset run under the broadcast's row lock, the one a delete
	// takes too, so a delete cannot commit between them and leave requeued emails for
	// a broadcast that no longer exists.
	var requeued int64
	err = s.repo.WithTransaction(ctx, request.WorkspaceID, func(tx *sql.Tx) error {
		broadcast, err := s.repo.GetBroadcastForUpdateTx(ctx, tx, request.WorkspaceID, request.ID)
		if err != nil {
			s.logger.WithField("broadcast_id", request.ID).Error("Failed to get broadcast for retry")
			return err
		}

		// A paused broadcast is resumed, not retried: resetting entries underneath a pause
		// would start sending again while the operator believes it is stopped. Every other
		// state either has not finished enqueueing or was deliberately abandoned.
		if broadcast.Status != domain.BroadcastStatusProcessed && broadcast.Status != domain.BroadcastStatusFailed {
			return &domain.ErrBroadcastRetryNotAllowed{
				Reason: fmt.Sprintf("only a broadcast that has finished sending can be retried, current status: %s", broadcast.Status),
			}
		}

		// Retrying is for a queue that has stopped, not one still working. Requeueing
		// mid-flight would reset attempt counters underneath the worker and could send to
		// recipients it is about to reach anyway.
		counts, err := s.emailQueueRepo.GetSourceCountsTx(ctx, tx, domain.EmailQueueSourceBroadcast, request.ID)
		if err != nil {
			return fmt.Errorf("failed to read broadcast queue counts: %w", err)
		}
		if counts.InFlight() > 0 {
			return &domain.ErrBroadcastRetryNotAllowed{
				Reason: fmt.Sprintf("this broadcast is still sending: %d messages are still queued", counts.InFlight()),
			}
		}
		if counts.FailedTerminal == 0 {
			return nil
		}

		// The provider has to be there to retry into. Same guard as the send path: a
		// workspace that lost its marketing provider would requeue into nothing.
		workspace, err := s.workspaceRepo.GetByID(ctx, request.WorkspaceID)
		if err != nil {
			return err
		}
		emailProvider, integrationID, err := workspace.GetEmailProviderWithIntegrationID(true)
		if err != nil {
			return fmt.Errorf("failed to get email provider: %w", err)
		}
		if emailProvider == nil {
			return &domain.ErrBroadcastRetryNotAllowed{
				Reason: "no marketing email provider configured for this workspace",
			}
		}

		// Rebind the requeued rows to the marketing provider as it stands now. They carry
		// the integration they were enqueued with, and the reason a retry is being asked
		// for is often that the old provider is the thing that broke — swapping it out is
		// the fix, and without this the retry would go straight back to an integration
		// that may no longer exist, spend all three fresh attempts on
		// "integration not found" and abandon the recipients a second time.
		requeued, err = s.emailQueueRepo.ResetTerminallyFailedBySourceTx(ctx, tx, domain.EmailQueueSourceBroadcast, request.ID, integrationID)
		if err != nil {
			return fmt.Errorf("failed to requeue failed recipients: %w", err)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}

	s.logger.WithFields(map[string]interface{}{
		"broadcast_id": request.ID,
		"workspace_id": request.WorkspaceID,
		"requeued":     requeued,
	}).Info("Requeued failed broadcast recipients")

	return requeued, nil
}

// SendToIndividual sends a broadcast to an individual recipient
func (s *BroadcastService) SendToIndividual(ctx context.Context, request *domain.SendToIndividualRequest) error {
	// Authenticate user for workspace
	var err error
	ctx, _, userWorkspace, err := s.authService.AuthenticateUserForWorkspace(ctx, request.WorkspaceID)
	if err != nil {
		s.logger.WithField("broadcast_id", request.BroadcastID).Error("Failed to authenticate user for workspace")
		return fmt.Errorf("failed to authenticate user: %w", err)
	}

	// Check permission for writing broadcasts
	if !userWorkspace.HasPermission(domain.PermissionResourceBroadcasts, domain.PermissionTypeWrite) {
		return domain.NewPermissionError(
			domain.PermissionResourceBroadcasts,
			domain.PermissionTypeWrite,
			"Insufficient permissions: write access to broadcasts required",
		)
	}

	// Validate the request
	if err := request.Validate(); err != nil {
		s.logger.Error("Failed to validate send to individual request")
		return err
	}

	// get workspace
	workspace, err := s.workspaceRepo.GetByID(ctx, request.WorkspaceID)
	if err != nil {
		s.logger.Error("Failed to get workspace for individual sending")
		return err
	}

	// Check if workspace has a marketing email provider configured
	emailProvider, integrationID, err := workspace.GetEmailProviderWithIntegrationID(true) // true for marketing emails
	if err != nil {
		s.logger.Error("Failed to get email provider configuration")
		return fmt.Errorf("failed to get email provider: %w", err)
	}

	if emailProvider == nil {
		s.logger.Error("Cannot send broadcast: no marketing email provider configured for workspace")
		return fmt.Errorf("no marketing email provider configured for this workspace")
	}

	// Retrieve the broadcast
	broadcast, err := s.repo.GetBroadcast(ctx, request.WorkspaceID, request.BroadcastID)
	if err != nil {
		s.logger.Error("Failed to get broadcast for individual sending")
		return err
	}

	// Determine which variation to use
	templateID := request.TemplateID
	if templateID == "" && len(broadcast.TestSettings.Variations) > 0 {
		// If no variation ID specified, use the first one
		templateID = broadcast.TestSettings.Variations[0].TemplateID
		s.logger.Debug("No variation specified, using first variation")
	} else if templateID == "" {
		err := fmt.Errorf("broadcast has no variations")
		s.logger.Error("Cannot send broadcast with no variations")
		return err
	}

	// Find the specified variation
	var variation *domain.BroadcastVariation
	for _, v := range broadcast.TestSettings.Variations {
		if v.TemplateID == templateID {
			variation = &v
			break
		}
	}

	if variation == nil {
		err := &domain.ErrNotFound{Entity: "broadcast_variation", ID: templateID}
		s.logger.Error("Variation not found in broadcast")
		return err
	}

	// The recipient: the contact an id designates, at the address it holds now, or an
	// address, with the contact that holds it when somebody does.
	recipient := request.RecipientEmail
	var contact *domain.Contact
	if request.ContactID != "" {
		contact, err = designatedContact(ctx, s.contactRepo, request.WorkspaceID, domain.ContactDesignation{ContactID: request.ContactID, Email: request.RecipientEmail})
		if err != nil {
			return err
		}
		recipient = contact.Email
	} else {
		var contactErr error
		contact, contactErr = s.contactRepo.GetContactByEmail(ctx, request.WorkspaceID, request.RecipientEmail)
		if contactErr != nil {
			// Just log the error, don't return it
			contact = nil
			s.logger.Info("Contact not found, using email address only")
		}
	}

	// Fetch the template with latest version
	template, err := s.templateSvc.GetTemplateByID(ctx, request.WorkspaceID, variation.TemplateID, 0)
	if err != nil {
		s.logger.Error("Failed to fetch template for broadcast")
		return err
	}

	// Resolve language variant based on contact language
	contactLanguage := ""
	if contact != nil && contact.Language != nil && !contact.Language.IsNull {
		contactLanguage = contact.Language.String
	}
	emailContent := template.ResolveEmailContent(contactLanguage, workspace.Settings.DefaultLanguage)
	if emailContent == nil {
		return fmt.Errorf("email content not available after language resolution")
	}

	emailSender, err := emailProvider.ResolveSender(variation.SenderID, emailContent.SenderID)
	if err != nil {
		s.logger.Error("Failed to get sender for broadcast")
		return fmt.Errorf("failed to get sender for broadcast: %w", err)
	}

	messageID := uuid.New().String()

	// Resolve the tracking/base endpoint: custom endpoint if set, else the API endpoint.
	endpoint := workspace.Settings.ResolveEndpoint(s.apiEndpoint)

	// Deliberately no identity token on these settings, unlike the broadcast
	// senders in service/broadcast, which mint one per recipient. RecipientEmail
	// here is typed by an operator into the send-to-individual box, and the
	// contact lookup above is allowed to fail — the send continues on the address
	// alone — so what this path holds is an inbox, not necessarily the contact it
	// resembles. A token is a bearer credential valid for
	// domain.WebIdentifyTokenTTL that every tracked link pointing at an allowlisted
	// host would carry: minting one would record whoever clicks from that inbox as
	// the contact whose address was typed, and with the contact bridge on, their
	// web goals become that contact's timeline entries, segment recomputations and
	// automation enrolments. TestTemplate in transactional_service.go does not mint
	// either, on the same reasoning. The cost is that these sends contribute no
	// visit attribution, which is the cheaper failure.
	//
	// Pinned by TestBroadcastService_SendToIndividual_NeverMintsIdentityToken.
	//
	// Opens and clicks follow the recipient's consent when the address is a
	// contact, and the workspace's choice for unknown consent when it is not.
	trackingSettings := notifuse_mjml.TrackingSettings{
		Endpoint:    endpoint,
		WorkspaceID: request.WorkspaceID,
		MessageID:   messageID,
		SigningKey:  domain.TrackingSigningKey(workspace.Settings.SecretKey),
	}
	decision := domain.ResolveEmailTracking(workspace.Settings.TrackingPolicy(), contact, broadcast.TrackingMode)
	decision.Apply(&trackingSettings)

	// Add UTM parameters if available
	if broadcast.UTMParameters != nil {
		trackingSettings.UTMSource = broadcast.UTMParameters.Source
		trackingSettings.UTMMedium = broadcast.UTMParameters.Medium
		trackingSettings.UTMCampaign = broadcast.UTMParameters.Campaign
		trackingSettings.UTMContent = broadcast.UTMParameters.Content
		trackingSettings.UTMTerm = broadcast.UTMParameters.Term
	}

	req := domain.TemplateDataRequest{
		WorkspaceID:         request.WorkspaceID,
		WorkspaceSecretKey:  workspace.Settings.SecretKey,
		WorkspaceWebsiteURL: workspace.Settings.WebsiteURL,
		ContactWithList: domain.ContactWithList{
			Contact:  contact,
			ListID:   broadcast.Audience.List, // Use list from broadcast audience for unsubscribe URL
			ListName: "",
		},
		MessageID:        messageID,
		TrackingSettings: trackingSettings,
		Broadcast:        broadcast,
		// A test send is recorded without the broadcast (see below), and the web version page
		// serves only broadcast and automation messages, so a link would lead to a page not found.
		WebVersion: false,
	}
	templateData, err := domain.BuildTemplateData(req)
	if err != nil {
		s.logger.Error("Failed to build template data for broadcast")
		return err
	}

	// The contact's companies, when the content this recipient gets shows them. A read
	// skipped or failed sends without them.
	if contact != nil && contact.ID != "" && emailContent.ReferencesCompanies(nil, nil) {
		deadline, hasDeadline := ctx.Deadline()
		companies, _ := templatecompanies.Load(ctx, s.companyReader, s.logger, request.WorkspaceID, []string{contact.ID}, deadline, hasDeadline)
		domain.AddCompaniesToTemplateData(templateData, companies[contact.ID])
	}

	// Compile the template
	compileReq := domain.CompileTemplateRequest{
		WorkspaceID:      request.WorkspaceID,
		MessageID:        messageID,
		TemplateData:     notifuse_mjml.MapOfAny(templateData),
		TrackingSettings: trackingSettings,
	}
	// Wires the resolved variant's tree/source + its inbox-preview override.
	emailContent.ApplyToCompileRequest(&compileReq, nil)
	compiledTemplate, err := s.templateSvc.CompileTemplate(ctx, compileReq)
	if err != nil {
		s.logger.Error("Failed to compile template for broadcast")
		return err
	}

	if !compiledTemplate.Success || compiledTemplate.HTML == nil {
		errMsg := "Template compilation failed"
		if compiledTemplate.Error != nil {
			errMsg = compiledTemplate.Error.Message
		}
		s.logger.Error("Failed to generate HTML from template")
		return &domain.TemplateRenderError{Message: fmt.Sprintf("template compilation failed: %s", errMsg)}
	}
	if compiledTemplate.TextError != "" {
		s.logger.WithFields(map[string]interface{}{
			"broadcast_id":     request.BroadcastID,
			"workspace_id":     request.WorkspaceID,
			"template_id":      template.ID,
			"template_version": template.Version,
			"error":            compiledTemplate.TextError,
		}).Warn("Custom text version could not be used, sending the automatic one")
	}

	// The subject is rendered with the same data as the body, as a real send renders it.
	subject, err := notifuse_mjml.ProcessLiquidTemplate(emailContent.Subject, templateData, "email_subject")
	if err != nil {
		s.logger.Error("Failed to process the subject for broadcast")
		return &domain.TemplateRenderError{Message: fmt.Sprintf("failed to process subject: %v", err)}
	}

	// Create SendEmailProviderRequest
	emailRequest := domain.SendEmailProviderRequest{
		WorkspaceID:   request.WorkspaceID,
		IntegrationID: integrationID,
		MessageID:     messageID,
		FromAddress:   emailSender.Email,
		FromName:      emailSender.Name,
		To:            recipient,
		Subject:       subject,
		Content:       *compiledTemplate.HTML,
		TextContent:   compiledTemplate.CustomText(),
		Provider:      emailProvider,
		EmailOptions: domain.EmailOptions{
			ReplyTo: emailContent.ReplyTo,
		},
		DKIMSnapshot: workspace.DKIMSnapshot(),
	}

	// The test send carries the List-Unsubscribe header the recipients will get.
	emailRequest.EmailOptions.ListUnsubscribeURL = broadcast.ListUnsubscribeURL(templateData)

	// Send the email
	err = s.emailSvc.SendEmail(ctx, emailRequest, true)
	if err != nil {
		s.logger.Error("Failed to send message")
		return err
	}

	// No broadcast_id: a test send is not part of the broadcast and must not count in its
	// opens, clicks and sends.
	now := time.Now().UTC()
	listID := broadcast.Audience.List
	message := &domain.MessageHistory{
		ID:              messageID,
		ContactEmail:    recipient,
		ContactID:       contact.IDPointer(),
		ListID:          &listID,
		TemplateID:      template.ID,
		TemplateVersion: template.Version,
		Channel:         "email",
		MessageData: domain.MessageData{
			Data: templateData,
		},
		SentAt:    now,
		CreatedAt: now,
		UpdatedAt: now,
	}
	message.OpensTracked, message.ClicksTracked = decision.TrackedFlags()

	// Record message in history
	return s.messageHistoryRepo.Create(ctx, request.WorkspaceID, workspace.Settings.SecretKey, message)
}

// GetTestResults retrieves A/B test results for a broadcast
func (s *BroadcastService) GetTestResults(ctx context.Context, workspaceID, broadcastID string) (*domain.TestResultsResponse, error) {
	// Authenticate user
	ctx, _, userWorkspace, err := s.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
	if err != nil {
		return nil, err
	}

	// Check permission for reading broadcasts
	if !userWorkspace.HasPermission(domain.PermissionResourceBroadcasts, domain.PermissionTypeRead) {
		return nil, domain.NewPermissionError(
			domain.PermissionResourceBroadcasts,
			domain.PermissionTypeRead,
			"Insufficient permissions: read access to broadcasts required",
		)
	}

	// Get broadcast
	broadcast, err := s.repo.GetBroadcast(ctx, workspaceID, broadcastID)
	if err != nil {
		return nil, err
	}

	// Validate status - allow viewing results during active sending and completed states
	if broadcast.Status != domain.BroadcastStatusTestCompleted &&
		broadcast.Status != domain.BroadcastStatusWinnerSelected &&
		broadcast.Status != domain.BroadcastStatusProcessed &&
		broadcast.Status != domain.BroadcastStatusProcessing &&
		broadcast.Status != domain.BroadcastStatusTesting {
		return nil, fmt.Errorf("broadcast test results not available for status: %s", broadcast.Status)
	}

	// Calculate metrics for each variation using message_history aggregation
	variationResults := make(map[string]*domain.VariationResult)
	var recommendedWinner string
	bestScore := -1.0

	for _, variation := range broadcast.TestSettings.Variations {
		// Use existing message history repository method with TemplateID
		stats, err := s.messageHistoryRepo.GetBroadcastVariationStats(ctx, workspaceID, broadcastID, variation.TemplateID)
		if err != nil {
			s.logger.WithFields(map[string]interface{}{
				"template_id": variation.TemplateID,
				"error":       err.Error(),
			}).Warn("Failed to get variation stats")
			continue // Skip failed variations
		}

		// Rates are measured over the emails that could record them: an email
		// sent without the pixel (or the redirects) cannot open (or click). Each
		// rate has its own guard, and a rate with no tracked email is left out of
		// the recommendation score.
		openRate := 0.0
		clickRate := 0.0
		if stats.TotalOpensTracked > 0 {
			openRate = float64(stats.TotalOpened) / float64(stats.TotalOpensTracked)
		}
		if stats.TotalClicksTracked > 0 {
			clickRate = float64(stats.TotalClicked) / float64(stats.TotalClicksTracked)
		}

		variationResults[variation.TemplateID] = &domain.VariationResult{
			TemplateID:    variation.TemplateID,
			TemplateName:  "Template " + variation.TemplateID, // Could fetch actual template name
			Recipients:    stats.TotalSent,
			Delivered:     stats.TotalDelivered,
			Opens:         stats.TotalOpened,
			Clicks:        stats.TotalClicked,
			OpenRate:      openRate,
			ClickRate:     clickRate,
			OpensTracked:  stats.TotalOpensTracked,
			ClicksTracked: stats.TotalClicksTracked,
		}

		// Calculate score for recommendation (if not auto-send winner mode). A
		// variation with no tracked email at all is not recommended.
		if !broadcast.TestSettings.AutoSendWinner && broadcast.WinningTemplate == nil &&
			(stats.TotalOpensTracked > 0 || stats.TotalClicksTracked > 0) {
			score := 0.0
			if stats.TotalClicksTracked > 0 {
				score += clickRate * 0.7
			}
			if stats.TotalOpensTracked > 0 {
				score += openRate * 0.3
			}
			if score > bestScore {
				bestScore = score
				recommendedWinner = variation.TemplateID
			}
		}
	}

	// Get winning template as string for response
	winningTemplate := ""
	if broadcast.WinningTemplate != nil {
		winningTemplate = *broadcast.WinningTemplate
	}

	return &domain.TestResultsResponse{
		BroadcastID:       broadcastID,
		Status:            string(broadcast.Status),
		TestStartedAt:     broadcast.StartedAt,
		TestCompletedAt:   broadcast.TestSentAt,
		VariationResults:  variationResults,
		RecommendedWinner: recommendedWinner,
		WinningTemplate:   winningTemplate, // Include actual winner if selected
		IsAutoSendWinner:  broadcast.TestSettings.AutoSendWinner,
	}, nil
}

// SelectWinner manually selects the winning variation for an A/B test
func (s *BroadcastService) SelectWinner(ctx context.Context, workspaceID, broadcastID, templateID string) error {
	// Authenticate user
	ctx, _, userWorkspace, err := s.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
	if err != nil {
		return err
	}

	// Check permission for writing broadcasts
	if !userWorkspace.HasPermission(domain.PermissionResourceBroadcasts, domain.PermissionTypeWrite) {
		return domain.NewPermissionError(
			domain.PermissionResourceBroadcasts,
			domain.PermissionTypeWrite,
			"Insufficient permissions: write access to broadcasts required",
		)
	}

	err = s.repo.WithTransaction(ctx, workspaceID, func(tx *sql.Tx) error {
		// Get broadcast
		// Locked: the automatic evaluation reads and writes the winner the same way,
		// and the two take turns rather than one writing over the other.
		broadcast, err := s.repo.GetBroadcastForUpdateTx(ctx, tx, workspaceID, broadcastID)
		if err != nil {
			return err
		}

		// The pick already recorded saves nothing again and only wakes the task
		// below, so an owner whose wake failed after the save can repeat it.
		if broadcast.Status == domain.BroadcastStatusWinnerSelected &&
			broadcast.WinningTemplate != nil && *broadcast.WinningTemplate == templateID {
			return nil
		}

		// Validate status - allow winner selection during testing phase if auto_send_winner is false
		validForWinnerSelection := false
		if broadcast.Status == domain.BroadcastStatusTestCompleted {
			validForWinnerSelection = true
		} else if broadcast.Status == domain.BroadcastStatusTesting && !broadcast.TestSettings.AutoSendWinner {
			// Allow manual winner selection during test phase when auto_send_winner is false
			validForWinnerSelection = true
		} else if broadcast.Status == domain.BroadcastStatusProcessing && broadcast.TestSettings.Enabled && !broadcast.TestSettings.AutoSendWinner {
			// Allow manual winner selection during sending phase for A/B tests when auto_send_winner is false
			// This handles the case where the test phase is very short and the status hasn't been updated to "testing" yet
			validForWinnerSelection = true
		}

		if !validForWinnerSelection {
			return domain.NewInvalidStateError("broadcast", broadcast.ID, "select_winner", string(broadcast.Status))
		}

		// Validate template ID
		validTemplate := false
		for _, variation := range broadcast.TestSettings.Variations {
			if variation.TemplateID == templateID {
				validTemplate = true
				break
			}
		}
		if !validTemplate {
			return &domain.ErrNotFound{Entity: "broadcast_variation", ID: templateID}
		}

		// Update broadcast with winning template
		broadcast.WinningTemplate = &templateID // Store the winning TemplateID
		broadcast.Status = domain.BroadcastStatusWinnerSelected
		broadcast.UpdatedAt = time.Now().UTC()

		return s.repo.UpdateBroadcastTx(ctx, tx, broadcast)
	})
	if err != nil {
		return err
	}

	// Resume the associated task by finding it and waking it, once the winner is
	// committed: the broadcast row stays locked until then, and the task lives in
	// the system database.
	task, err := s.taskRepo.GetTaskByBroadcastID(ctx, workspaceID, broadcastID)
	if err != nil {
		s.logger.WithField("broadcast_id", broadcastID).Debug("No task found for broadcast")
		return nil // Not an error if no task exists
	}

	// A task its run still holds is left to that run, which switches to the
	// winner on its next refresh. Writing the task back as pending handed it
	// to a second execution that enqueued everyone past the cursor it read
	// a second time.
	woken, wakeErr := s.taskRepo.WakeTask(ctx, workspaceID, task.ID, time.Now().UTC())
	if errors.Is(wakeErr, domain.ErrTaskNotFound) {
		s.logger.WithField("broadcast_id", broadcastID).Debug("No task found for broadcast")
		return nil
	}
	if wakeErr != nil {
		return wakeErr
	}
	if !woken {
		s.logger.WithFields(map[string]interface{}{
			"broadcast_id": broadcastID,
			"task_id":      task.ID,
		}).Info("Winner selected while the broadcast's run holds its task - the run switches to the winner")
		return nil
	}

	// The winner phase starts now, on this broadcast's task and no other due one.
	s.taskService.RunTaskNow(workspaceID, task.ID)

	return nil
}

// RefreshGlobalFeed refreshes the global feed data for a broadcast
func (s *BroadcastService) RefreshGlobalFeed(ctx context.Context, request *domain.RefreshGlobalFeedRequest) (*domain.RefreshGlobalFeedResponse, error) {
	// Validate the request
	if err := request.Validate(); err != nil {
		return nil, err
	}

	// Authenticate user for workspace
	ctx, _, userWorkspace, err := s.authService.AuthenticateUserForWorkspace(ctx, request.WorkspaceID)
	if err != nil {
		s.logger.WithField("broadcast_id", request.BroadcastID).Error("Failed to authenticate user for workspace")
		return nil, fmt.Errorf("failed to authenticate user: %w", err)
	}

	// Check permission for writing broadcasts. Fetching an arbitrary feed URL makes
	// the server perform an outbound request on the caller's behalf, so it requires
	// the same write access as creating or editing a broadcast.
	if !userWorkspace.HasPermission(domain.PermissionResourceBroadcasts, domain.PermissionTypeWrite) {
		return nil, domain.NewPermissionError(
			domain.PermissionResourceBroadcasts,
			domain.PermissionTypeWrite,
			"Insufficient permissions: write access to broadcasts required",
		)
	}

	// Get the broadcast (needed for payload: broadcast name, audience list)
	broadcast, err := s.repo.GetBroadcast(ctx, request.WorkspaceID, request.BroadcastID)
	if err != nil {
		return nil, err
	}

	// Build feed settings from request
	feedSettings := &domain.GlobalFeedSettings{
		Enabled: true,
		URL:     request.URL,
		Headers: request.Headers,
	}

	// Get workspace and list information for the payload
	workspace, err := s.workspaceRepo.GetByID(ctx, request.WorkspaceID)
	if err != nil {
		s.logger.WithField("workspace_id", request.WorkspaceID).Error("Failed to get workspace for global feed refresh")
		return nil, fmt.Errorf("failed to get workspace: %w", err)
	}

	var listName string
	if broadcast.Audience.List != "" {
		list, listErr := s.listService.GetListByID(ctx, request.WorkspaceID, broadcast.Audience.List)
		if listErr != nil {
			s.logger.WithField("list_id", broadcast.Audience.List).Warn("Failed to get list for global feed payload")
		} else if list != nil {
			listName = list.Name
		}
	}

	// Build the payload
	payload := &domain.GlobalFeedRequestPayload{
		Broadcast: domain.GlobalFeedBroadcast{
			ID:   broadcast.ID,
			Name: broadcast.Name,
		},
		List: domain.GlobalFeedList{
			ID:   broadcast.Audience.List,
			Name: listName,
		},
		Workspace: domain.GlobalFeedWorkspace{
			ID:   workspace.ID,
			Name: workspace.Name,
		},
	}

	// Fetch the global feed data
	feedData, fetchErr := s.dataFeedFetcher.FetchGlobal(ctx, feedSettings, payload)
	if fetchErr != nil {
		s.logger.WithFields(map[string]interface{}{
			"broadcast_id": broadcast.ID,
			"url":          request.URL,
			"error":        fetchErr.Error(),
		}).Error("Failed to fetch global feed")

		return &domain.RefreshGlobalFeedResponse{
			Success: false,
			Error:   fmt.Sprintf("failed to fetch global feed: %s", fetchErr.Error()),
		}, nil
	}

	now := time.Now().UTC()

	s.logger.WithFields(map[string]interface{}{
		"broadcast_id": broadcast.ID,
		"data_keys":    len(feedData),
	}).Info("Global feed data fetched successfully")

	return &domain.RefreshGlobalFeedResponse{
		Success:   true,
		Data:      feedData,
		FetchedAt: &now,
	}, nil
}

// TestRecipientFeed tests the recipient feed configuration with a sample or specified contact
func (s *BroadcastService) TestRecipientFeed(ctx context.Context, request *domain.TestRecipientFeedRequest) (*domain.TestRecipientFeedResponse, error) {
	// Validate the request
	if err := request.Validate(); err != nil {
		return nil, err
	}

	// Authenticate user for workspace
	ctx, _, userWorkspace, err := s.authService.AuthenticateUserForWorkspace(ctx, request.WorkspaceID)
	if err != nil {
		s.logger.WithField("broadcast_id", request.BroadcastID).Error("Failed to authenticate user for workspace")
		return nil, fmt.Errorf("failed to authenticate user: %w", err)
	}

	// Check permission for writing broadcasts. Fetching an arbitrary feed URL makes
	// the server perform an outbound request on the caller's behalf, so it requires
	// the same write access as creating or editing a broadcast.
	if !userWorkspace.HasPermission(domain.PermissionResourceBroadcasts, domain.PermissionTypeWrite) {
		return nil, domain.NewPermissionError(
			domain.PermissionResourceBroadcasts,
			domain.PermissionTypeWrite,
			"Insufficient permissions: write access to broadcasts required",
		)
	}

	// The URL of the request receives the contact's record, so naming a contact is a contact
	// read. Checked before the lookup: its answer would otherwise say who is a contact. Without
	// one, the test sends the sample contact below.
	if (request.ContactID != "" || request.ContactEmail != "") &&
		!userWorkspace.HasPermission(domain.PermissionResourceContacts, domain.PermissionTypeRead) {
		return nil, domain.NewPermissionError(
			domain.PermissionResourceContacts,
			domain.PermissionTypeRead,
			"Insufficient permissions: read access to contacts required to test the feed with a contact",
		)
	}

	// Get the broadcast (needed for payload: broadcast name, audience list)
	broadcast, err := s.repo.GetBroadcast(ctx, request.WorkspaceID, request.BroadcastID)
	if err != nil {
		return nil, err
	}

	// Build feed settings from request
	feedSettings := &domain.RecipientFeedSettings{
		Enabled: true,
		URL:     request.URL,
		Headers: request.Headers,
	}

	// Get or create a sample contact for testing
	var contact *domain.Contact
	var contactEmail string

	if request.ContactID != "" {
		contact, err = designatedContact(ctx, s.contactRepo, request.WorkspaceID, domain.ContactDesignation{ContactID: request.ContactID, Email: request.ContactEmail})
		if err != nil {
			return nil, err
		}
		contactEmail = contact.Email
	} else if request.ContactEmail != "" {
		// Use the specified contact
		contact, err = s.contactRepo.GetContactByEmail(ctx, request.WorkspaceID, request.ContactEmail)
		if err != nil {
			if err == domain.ErrContactNotFound {
				return nil, &domain.ErrContactNotFoundForFeed{Email: request.ContactEmail}
			}
			s.logger.WithFields(map[string]interface{}{
				"workspace_id": request.WorkspaceID,
				"email":        request.ContactEmail,
				"error":        err.Error(),
			}).Error("Failed to get contact for recipient feed test")
			return nil, fmt.Errorf("failed to get contact: %w", err)
		}
		contactEmail = contact.Email
	} else {
		// Create a sample contact for testing (not persisted)
		contact = &domain.Contact{
			Email:     "sample@example.com",
			FirstName: &domain.NullableString{String: "Sample", IsNull: false},
			LastName:  &domain.NullableString{String: "Contact", IsNull: false},
			CreatedAt: time.Now().UTC(),
			UpdatedAt: time.Now().UTC(),
		}
		contactEmail = contact.Email
	}

	// Get workspace and list information for the payload
	workspace, err := s.workspaceRepo.GetByID(ctx, request.WorkspaceID)
	if err != nil {
		s.logger.WithField("workspace_id", request.WorkspaceID).Error("Failed to get workspace for recipient feed test")
		return nil, fmt.Errorf("failed to get workspace: %w", err)
	}

	var listName string
	if broadcast.Audience.List != "" {
		list, listErr := s.listService.GetListByID(ctx, request.WorkspaceID, broadcast.Audience.List)
		if listErr != nil {
			s.logger.WithField("list_id", broadcast.Audience.List).Warn("Failed to get list for recipient feed payload")
		} else if list != nil {
			listName = list.Name
		}
	}

	// Build the recipient feed payload
	payload := &domain.RecipientFeedRequestPayload{
		Contact: domain.BuildRecipientFeedContact(contact),
		Broadcast: domain.RecipientFeedBroadcast{
			ID:   broadcast.ID,
			Name: broadcast.Name,
		},
		List: domain.RecipientFeedList{
			ID:   broadcast.Audience.List,
			Name: listName,
		},
		Workspace: domain.RecipientFeedWorkspace{
			ID: workspace.ID,
		},
	}

	// Fetch the recipient feed data
	feedData, fetchErr := s.dataFeedFetcher.FetchRecipient(ctx, feedSettings, payload)
	if fetchErr != nil {
		s.logger.WithFields(map[string]interface{}{
			"broadcast_id": broadcast.ID,
			"url":          request.URL,
			"error":        fetchErr.Error(),
		}).Warn("Failed to fetch recipient feed during test")

		// Return a response with the error (not a hard error, since we want to communicate the fetch error)
		return &domain.TestRecipientFeedResponse{
			Success:      false,
			Error:        fmt.Sprintf("failed to fetch recipient feed: %s", fetchErr.Error()),
			ContactEmail: contactEmail,
		}, nil
	}

	now := time.Now().UTC()
	s.logger.WithFields(map[string]interface{}{
		"broadcast_id":  broadcast.ID,
		"contact_email": contactEmail,
		"data_keys":     len(feedData),
	}).Info("Recipient feed test completed successfully")

	return &domain.TestRecipientFeedResponse{
		Success:      true,
		Data:         feedData,
		FetchedAt:    &now,
		ContactEmail: contactEmail,
	}, nil
}

// ValidateSlug checks if slug is valid format (no nanoid - clean slugs)
func ValidateSlug(slug string) error {
	if slug == "" {
		return fmt.Errorf("slug cannot be empty")
	}

	if len(slug) > 100 {
		return fmt.Errorf("slug too long (max 100 characters)")
	}

	// Check format: lowercase letters, numbers, and hyphens only
	for _, r := range slug {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
			return fmt.Errorf("slug must contain only lowercase letters, numbers, and hyphens")
		}
	}

	return nil
}
