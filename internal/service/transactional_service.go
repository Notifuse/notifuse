package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service/templatecompanies"
	"github.com/Notifuse/notifuse/pkg/logger"
	"github.com/Notifuse/notifuse/pkg/notifuse_mjml"
	"github.com/Notifuse/notifuse/pkg/tracing"
	"go.opencensus.io/trace"
)

// TransactionalNotificationService provides operations for managing and sending transactional notifications
type TransactionalNotificationService struct {
	transactionalRepo  domain.TransactionalNotificationRepository
	messageHistoryRepo domain.MessageHistoryRepository
	templateService    domain.TemplateService
	contactService     domain.ContactService
	emailService       domain.EmailServiceInterface
	authService        domain.AuthService
	logger             logger.Logger
	workspaceRepo      domain.WorkspaceRepository
	listRepo           domain.ListRepository
	apiEndpoint        string

	// companyReader reads the companies the test of a template shows (contact.company,
	// contact.companies); nil shows none. A real send reads them in the email service.
	companyReader domain.TemplateCompanyReader

	// directSender takes the emails; nil sends them within the call.
	directSender domain.DirectSender
	// testSends records the tests of a template; nil writes their history alone.
	testSends domain.TestSendRecorder
}

// SetTestSendRecorder makes the sending engine record the tests of a template.
func (s *TransactionalNotificationService) SetTestSendRecorder(recorder domain.TestSendRecorder) {
	s.testSends = recorder
}

// SetDirectSender makes the notifications go through the sending engine.
func (s *TransactionalNotificationService) SetDirectSender(sender domain.DirectSender) {
	s.directSender = sender
}

// SetTemplateCompanyReader supplies the reader of the companies shown by the test of a template.
func (s *TransactionalNotificationService) SetTemplateCompanyReader(reader domain.TemplateCompanyReader) {
	s.companyReader = reader
}

// NewTransactionalNotificationService creates a new instance of the transactional notification service
func NewTransactionalNotificationService(
	transactionalRepo domain.TransactionalNotificationRepository,
	messageHistoryRepo domain.MessageHistoryRepository,
	templateService domain.TemplateService,
	contactService domain.ContactService,
	emailService domain.EmailServiceInterface,
	authService domain.AuthService,
	logger logger.Logger,
	workspaceRepo domain.WorkspaceRepository,
	listRepo domain.ListRepository,
	apiEndpoint string,
) *TransactionalNotificationService {
	return &TransactionalNotificationService{
		transactionalRepo:  transactionalRepo,
		messageHistoryRepo: messageHistoryRepo,
		templateService:    templateService,
		contactService:     contactService,
		emailService:       emailService,
		authService:        authService,
		logger:             logger,
		workspaceRepo:      workspaceRepo,
		listRepo:           listRepo,
		apiEndpoint:        apiEndpoint,
	}
}

// recipientTrackingSettings returns a copy of a notification's stored tracking
// settings with the tracking decision for one recipient applied: the
// workspace's opens and clicks switches, the recipient's consent, and the
// notification's tracking mode (disabled rewrites nothing, no_tracking keeps the
// UTM parameters only). No mode can turn on what the workspace turned off.
//
// The stored settings are never modified: they describe the notification, and
// the decision belongs to one recipient.
func recipientTrackingSettings(workspace *domain.Workspace, contact *domain.Contact, stored notifuse_mjml.TrackingSettings) notifuse_mjml.TrackingSettings {
	settings := stored
	decision := domain.ResolveEmailTracking(workspace.Settings.TrackingPolicy(), contact, stored.TrackingMode)
	decision.Apply(&settings)
	return settings
}

// canonicalTrackingMode normalizes the tri-state for storage: an explicit
// "inherit" and the absent value are the same state, stored as "".
func canonicalTrackingMode(mode string) string {
	if mode == notifuse_mjml.TrackingModeInherit {
		return ""
	}
	return mode
}

// CreateNotification creates a new transactional notification
func (s *TransactionalNotificationService) CreateNotification(
	ctx context.Context,
	workspace string,
	params domain.TransactionalNotificationCreateParams,
) (*domain.TransactionalNotification, error) {
	ctx, span := tracing.StartServiceSpan(ctx, "TransactionalNotificationService", "CreateNotification")
	defer span.End()

	span.AddAttributes(
		trace.StringAttribute("workspace", workspace),
		trace.StringAttribute("notification_id", params.ID),
		trace.StringAttribute("notification_name", params.Name),
	)

	// Authenticate user for workspace
	var err error
	ctx, _, userWorkspace, err := s.authService.AuthenticateUserForWorkspace(ctx, workspace)
	if err != nil {
		return nil, fmt.Errorf("failed to authenticate user for workspace: %w", err)
	}

	// Check permission for writing transactional notifications
	if !userWorkspace.HasPermission(domain.PermissionResourceTransactional, domain.PermissionTypeWrite) {
		return nil, domain.NewPermissionError(
			domain.PermissionResourceTransactional,
			domain.PermissionTypeWrite,
			"Insufficient permissions: write access to transactional notifications required",
		)
	}

	s.logger.WithFields(map[string]interface{}{
		"workspace": workspace,
		"id":        params.ID,
		"name":      params.Name,
	}).Debug("Creating new transactional notification")

	params.TrackingSettings.TrackingMode = canonicalTrackingMode(params.TrackingSettings.TrackingMode)

	// Create the notification object
	notification := &domain.TransactionalNotification{
		ID:               params.ID,
		Name:             params.Name,
		Description:      params.Description,
		Channels:         params.Channels,
		TrackingSettings: params.TrackingSettings,
		Metadata:         params.Metadata,
	}

	// Validate the notification templates exist
	for channel, template := range notification.Channels {
		tracing.AddAttribute(ctx, fmt.Sprintf("channel.%s.template_id", channel), template.TemplateID)

		_, err := s.templateService.GetTemplateByID(ctx, workspace, template.TemplateID, 0)
		if err != nil {
			s.logger.WithFields(map[string]interface{}{
				"error":       err.Error(),
				"channel":     channel,
				"template_id": template.TemplateID,
			}).Error("Invalid template for channel")

			tracing.MarkSpanError(ctx, err)
			return nil, fmt.Errorf("invalid template for channel %s: %w", channel, err)
		}
	}

	// Save the notification to the repository
	if err := s.transactionalRepo.Create(ctx, workspace, notification); err != nil {
		s.logger.WithFields(map[string]interface{}{
			"error":     err.Error(),
			"workspace": workspace,
			"id":        notification.ID,
		}).Error("Failed to create notification")

		tracing.MarkSpanError(ctx, err)
		return nil, fmt.Errorf("failed to create notification: %w", err)
	}

	s.logger.WithFields(map[string]interface{}{
		"workspace": workspace,
		"id":        notification.ID,
		"name":      notification.Name,
	}).Info("Transactional notification created successfully")
	return notification, nil
}

// UpdateNotification updates an existing transactional notification
func (s *TransactionalNotificationService) UpdateNotification(
	ctx context.Context,
	workspace, id string,
	params domain.TransactionalNotificationUpdateParams,
) (*domain.TransactionalNotification, error) {
	ctx, span := tracing.StartServiceSpan(ctx, "TransactionalNotificationService", "UpdateNotification")
	defer span.End()

	span.AddAttributes(
		trace.StringAttribute("workspace", workspace),
		trace.StringAttribute("notification_id", id),
	)

	// Authenticate user for workspace
	var err error
	var userWorkspace *domain.UserWorkspace
	ctx, _, userWorkspace, err = s.authService.AuthenticateUserForWorkspace(ctx, workspace)
	if err != nil {
		return nil, fmt.Errorf("failed to authenticate user for workspace: %w", err)
	}

	// Check permission for writing transactional notifications
	if !userWorkspace.HasPermission(domain.PermissionResourceTransactional, domain.PermissionTypeWrite) {
		return nil, domain.NewPermissionError(
			domain.PermissionResourceTransactional,
			domain.PermissionTypeWrite,
			"Insufficient permissions: write access to transactional notifications required",
		)
	}

	s.logger.WithFields(map[string]interface{}{
		"workspace": workspace,
		"id":        id,
	}).Debug("Updating transactional notification")

	// Get the existing notification
	notification, err := s.transactionalRepo.Get(ctx, workspace, id)
	if err != nil {
		s.logger.WithFields(map[string]interface{}{
			"error":     err.Error(),
			"workspace": workspace,
			"id":        id,
		}).Error("Failed to get notification for update")

		tracing.MarkSpanError(ctx, err)
		return nil, fmt.Errorf("failed to get notification: %w", err)
	}

	// For integration-managed notifications, only allow updates to description and tracking_settings
	isIntegrationManaged := notification.IntegrationID != nil && *notification.IntegrationID != ""
	if isIntegrationManaged {
		// Prevent updating name and channels for integration-managed notifications
		if params.Name != "" && params.Name != notification.Name {
			err := domain.NewValidationError(fmt.Sprintf("cannot update name of integration-managed notification: notification is managed by integration %s", *notification.IntegrationID))
			tracing.MarkSpanError(ctx, err)
			return nil, err
		}
		if params.Channels != nil {
			err := domain.NewValidationError(fmt.Sprintf("cannot update channels of integration-managed notification: notification is managed by integration %s", *notification.IntegrationID))
			tracing.MarkSpanError(ctx, err)
			return nil, err
		}

		// Allow updates to description and tracking_settings
		if params.Description != nil {
			notification.Description = *params.Description
		}
	} else {
		// For non-integration-managed notifications, allow all updates
		if params.Name != "" {
			notification.Name = params.Name
		}
		// An explicit "" clears the description; an absent one leaves it.
		if params.Description != nil {
			notification.Description = *params.Description
		}
		// Validate the updated templates exist
		if params.Channels != nil {
			for channel, template := range params.Channels {
				tracing.AddAttribute(ctx, fmt.Sprintf("channel.%s.template_id", channel), template.TemplateID)

				_, err := s.templateService.GetTemplateByID(ctx, workspace, template.TemplateID, int64(0))
				if err != nil {
					s.logger.WithFields(map[string]interface{}{
						"error":       err.Error(),
						"channel":     channel,
						"template_id": template.TemplateID,
					}).Error("Invalid template for channel in update")

					tracing.MarkSpanError(ctx, err)
					return nil, fmt.Errorf("invalid template for channel %s: %w", channel, err)
				}
			}
			notification.Channels = params.Channels
		}
	}

	// The whole params struct is a patch: a client that submits only the field it
	// edited must not have the blocks it left out overwritten with their zero
	// value. Channels especially — stripping them leaves the notification
	// unsendable, and these carry password resets and magic links.
	//
	// Tracking settings turn on what the body said rather than on what it contains.
	// Their zero value is a real instruction — tracking off, no UTMs — so treating
	// an empty block as "nothing to do" would answer 200 to a caller switching
	// tracking off and leave every link still rewritten with the old campaign, with
	// nothing in the response to say so.
	if params.TrackingSettingsSpecified() {
		// tracking_mode is tri-state; an absent field (console UTM-only edits, API
		// clients that don't know it) must not wipe a stored opt-out, while an
		// explicit "inherit" is the deliberate reset (stored canonically as "").
		switch params.TrackingSettings.TrackingMode {
		case "":
			params.TrackingSettings.TrackingMode = notification.TrackingSettings.TrackingMode
		case notifuse_mjml.TrackingModeInherit:
			params.TrackingSettings.TrackingMode = ""
		}
		notification.TrackingSettings = params.TrackingSettings
	}
	if params.Metadata != nil {
		notification.Metadata = params.Metadata
	}

	// Save the updated notification
	if err := s.transactionalRepo.Update(ctx, workspace, notification); err != nil {
		s.logger.WithFields(map[string]interface{}{
			"error":     err.Error(),
			"workspace": workspace,
			"id":        notification.ID,
		}).Error("Failed to update notification")

		tracing.MarkSpanError(ctx, err)
		return nil, fmt.Errorf("failed to update notification: %w", err)
	}

	s.logger.WithFields(map[string]interface{}{
		"workspace": workspace,
		"id":        notification.ID,
	}).Info("Transactional notification updated successfully")
	return notification, nil
}

// GetNotification retrieves a transactional notification by ID
func (s *TransactionalNotificationService) GetNotification(
	ctx context.Context,
	workspace, id string,
) (*domain.TransactionalNotification, error) {
	ctx, span := tracing.StartServiceSpan(ctx, "TransactionalNotificationService", "GetNotification")
	defer span.End()

	// Authenticate user for workspace
	var err error
	ctx, _, userWorkspace, err := s.authService.AuthenticateUserForWorkspace(ctx, workspace)
	if err != nil {
		return nil, fmt.Errorf("failed to authenticate user for workspace: %w", err)
	}

	// Check permission for reading transactional notifications
	if !userWorkspace.HasPermission(domain.PermissionResourceTransactional, domain.PermissionTypeRead) {
		return nil, domain.NewPermissionError(
			domain.PermissionResourceTransactional,
			domain.PermissionTypeRead,
			"Insufficient permissions: read access to transactional notifications required",
		)
	}

	span.AddAttributes(
		trace.StringAttribute("workspace", workspace),
		trace.StringAttribute("notification_id", id),
	)

	s.logger.WithFields(map[string]interface{}{
		"workspace": workspace,
		"id":        id,
	}).Debug("Retrieving transactional notification")

	notification, err := s.transactionalRepo.Get(ctx, workspace, id)
	if err != nil {
		s.logger.WithFields(map[string]interface{}{
			"error":     err.Error(),
			"workspace": workspace,
			"id":        id,
		}).Error("Failed to get notification")

		tracing.MarkSpanError(ctx, err)
		return nil, fmt.Errorf("failed to get notification: %w", err)
	}

	// Add notification details to span
	span.AddAttributes(
		trace.StringAttribute("notification.name", notification.Name),
		trace.Int64Attribute("notification.channels_count", int64(len(notification.Channels))),
	)

	return notification, nil
}

// ListNotifications retrieves all transactional notifications with optional filtering
func (s *TransactionalNotificationService) ListNotifications(
	ctx context.Context,
	workspace string,
	filter map[string]interface{},
	limit, offset int,
) ([]*domain.TransactionalNotification, int, error) {
	ctx, span := tracing.StartServiceSpan(ctx, "TransactionalNotificationService", "ListNotifications")
	defer span.End()

	// Authenticate user for workspace
	var err error
	var userWorkspace *domain.UserWorkspace
	ctx, _, userWorkspace, err = s.authService.AuthenticateUserForWorkspace(ctx, workspace)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to authenticate user for workspace: %w", err)
	}

	// Check permission for reading transactional notifications
	if !userWorkspace.HasPermission(domain.PermissionResourceTransactional, domain.PermissionTypeRead) {
		return nil, 0, domain.NewPermissionError(
			domain.PermissionResourceTransactional,
			domain.PermissionTypeRead,
			"Insufficient permissions: read access to transactional notifications required",
		)
	}

	span.AddAttributes(
		trace.StringAttribute("workspace", workspace),
		trace.Int64Attribute("limit", int64(limit)),
		trace.Int64Attribute("offset", int64(offset)),
	)

	// Add filter keys to span
	if filter != nil {
		filterKeys := make([]string, 0, len(filter))
		for k := range filter {
			filterKeys = append(filterKeys, k)
		}
		tracing.AddAttribute(ctx, "filter.keys", filterKeys)
	}

	s.logger.WithFields(map[string]interface{}{
		"workspace": workspace,
		"limit":     limit,
		"offset":    offset,
		"filter":    filter,
	}).Debug("Listing transactional notifications")

	notifications, total, err := s.transactionalRepo.List(ctx, workspace, filter, limit, offset)
	if err != nil {
		s.logger.WithFields(map[string]interface{}{
			"error":     err.Error(),
			"workspace": workspace,
		}).Error("Failed to list notifications")

		tracing.MarkSpanError(ctx, err)
		return nil, 0, fmt.Errorf("failed to list notifications: %w", err)
	}

	s.logger.WithFields(map[string]interface{}{
		"workspace": workspace,
		"count":     len(notifications),
		"total":     total,
	}).Debug("Successfully retrieved notifications list")

	span.AddAttributes(
		trace.Int64Attribute("result.count", int64(len(notifications))),
		trace.Int64Attribute("result.total", int64(total)),
	)

	return notifications, total, nil
}

// DeleteNotification soft-deletes a transactional notification
func (s *TransactionalNotificationService) DeleteNotification(
	ctx context.Context,
	workspace, id string,
) error {
	ctx, span := tracing.StartServiceSpan(ctx, "TransactionalNotificationService", "DeleteNotification")
	defer span.End()

	span.AddAttributes(
		trace.StringAttribute("workspace", workspace),
		trace.StringAttribute("notification_id", id),
	)

	// Authenticate user for workspace
	var err error
	var userWorkspace *domain.UserWorkspace
	ctx, _, userWorkspace, err = s.authService.AuthenticateUserForWorkspace(ctx, workspace)
	if err != nil {
		return fmt.Errorf("failed to authenticate user for workspace: %w", err)
	}

	// Check permission for writing transactional notifications
	if !userWorkspace.HasPermission(domain.PermissionResourceTransactional, domain.PermissionTypeWrite) {
		return domain.NewPermissionError(
			domain.PermissionResourceTransactional,
			domain.PermissionTypeWrite,
			"Insufficient permissions: write access to transactional notifications required",
		)
	}

	s.logger.WithFields(map[string]interface{}{
		"workspace": workspace,
		"id":        id,
	}).Debug("Deleting transactional notification")

	// Get the notification to check if it's integration-managed
	notification, err := s.transactionalRepo.Get(ctx, workspace, id)
	if err != nil {
		s.logger.WithFields(map[string]interface{}{
			"error":     err.Error(),
			"workspace": workspace,
			"id":        id,
		}).Error("Failed to get notification")

		tracing.MarkSpanError(ctx, err)
		return fmt.Errorf("failed to get notification: %w", err)
	}

	// Prevent deletion of integration-managed notifications
	if notification.IntegrationID != nil && *notification.IntegrationID != "" {
		err := domain.NewValidationError(fmt.Sprintf("cannot delete integration-managed notification: notification is managed by integration %s", *notification.IntegrationID))
		tracing.MarkSpanError(ctx, err)
		return err
	}

	if err := s.transactionalRepo.Delete(ctx, workspace, id); err != nil {
		s.logger.WithFields(map[string]interface{}{
			"error":     err.Error(),
			"workspace": workspace,
			"id":        id,
		}).Error("Failed to delete notification")

		tracing.MarkSpanError(ctx, err)
		return fmt.Errorf("failed to delete notification: %w", err)
	}

	s.logger.WithFields(map[string]interface{}{
		"workspace": workspace,
		"id":        id,
	}).Info("Transactional notification deleted successfully")
	return nil
}

// SendNotification sends a transactional notification to a contact and returns the message's
// ID: the new message's, or that of the message that already holds the send's external_id.
func (s *TransactionalNotificationService) SendNotification(
	ctx context.Context,
	workspaceID string,
	params domain.TransactionalNotificationSendParams,
) (string, error) {
	result, err := s.SendNotificationWithResult(ctx, workspaceID, params)
	return result.MessageID, err
}

// sendDirect gives a notification to the sending engine, once the rights of its caller are
// checked. The engine reads the notification itself: an external_id already used answers even
// when the notification is gone.
func (s *TransactionalNotificationService) sendDirect(ctx context.Context, workspaceID string, params domain.TransactionalNotificationSendParams, canWriteContacts bool) (domain.TransactionalSendResult, error) {
	source := params.Source
	if source == "" {
		source = domain.SendSourceTransactional
	}
	result, err := s.directSender.Send(ctx, domain.DirectSend{
		WorkspaceID: workspaceID, Source: source, ExternalID: params.ExternalID, Contact: params.Contact, CanWriteContacts: canWriteContacts,
		NotificationID: params.ID, Channels: params.Channels, Data: params.Data, Metadata: params.Metadata, EmailOptions: params.EmailOptions,
	})
	if err != nil {
		return domain.TransactionalSendResult{}, err
	}
	return domain.TransactionalSendResult{MessageID: result.MessageID, Deduplicated: result.AlreadyKnown, PossibleDuplicate: result.PossibleDuplicate}, nil
}

// SendNotificationWithResult sends a transactional notification to a contact. Its result says
// whether the send's external_id was already used, in which case nothing was sent.
func (s *TransactionalNotificationService) SendNotificationWithResult(
	ctx context.Context,
	workspaceID string,
	params domain.TransactionalNotificationSendParams,
) (domain.TransactionalSendResult, error) {
	ctx, span := tracing.StartServiceSpan(ctx, "TransactionalNotificationService", "SendNotification")
	defer span.End()

	span.AddAttributes(
		trace.StringAttribute("workspace", workspaceID),
		trace.StringAttribute("notification_id", params.ID),
	)

	// The nested contact upsert and lookup below run under a system subcontext, which skips
	// their own gates. These two flags are what keeps that subcontext from turning a
	// send-only key into a read/write primitive over arbitrary contact records, so they must
	// be captured here, before the context switch. A genuine system call (Supabase) gets
	// both, exactly as it does today.
	hasContactsRead := true
	hasContactsWrite := true

	// Authenticate user for workspace (skip for system calls)
	var err error
	if ctx.Value(domain.SystemCallKey) == nil {
		var userWorkspace *domain.UserWorkspace
		ctx, _, userWorkspace, err = s.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
		if err != nil {
			return domain.TransactionalSendResult{}, fmt.Errorf("failed to authenticate user for workspace: %w", err)
		}

		// The permission check belongs inside this branch: a system call never obtains a
		// UserWorkspace, so a check outside it would dereference a nil pointer.
		if !userWorkspace.HasPermission(domain.PermissionResourceTransactional, domain.PermissionTypeWrite) {
			return domain.TransactionalSendResult{}, domain.NewPermissionError(
				domain.PermissionResourceTransactional,
				domain.PermissionTypeWrite,
				"Insufficient permissions: write access to transactional notifications required",
			)
		}

		hasContactsRead = userWorkspace.HasPermission(domain.PermissionResourceContacts, domain.PermissionTypeRead)
		hasContactsWrite = userWorkspace.HasPermission(domain.PermissionResourceContacts, domain.PermissionTypeWrite)
	}

	// The rendered subject is Liquid-evaluated against the whole contact record, so any
	// extra recipient turns a send into a contact read. Without CC or BCC the only reader
	// is the contact itself, which also keeps its notification_center_url HMAC to itself.
	if !hasContactsRead && (len(params.EmailOptions.CC) > 0 || len(params.EmailOptions.BCC) > 0) {
		return domain.TransactionalSendResult{}, domain.NewPermissionError(
			domain.PermissionResourceContacts,
			domain.PermissionTypeRead,
			"Insufficient permissions: read access to contacts required to set cc or bcc",
		)
	}

	// Add contact info to span if available
	if params.Contact != nil {
		span.AddAttributes(
			trace.StringAttribute("contact.email", params.Contact.Email),
		)
	}

	// Add channel info to span
	if len(params.Channels) > 0 {
		channelList := make([]string, 0, len(params.Channels))
		for _, ch := range params.Channels {
			channelList = append(channelList, string(ch))
		}
		tracing.AddAttribute(ctx, "channels", channelList)
	}

	if s.directSender != nil {
		result, err := s.sendDirect(ctx, workspaceID, params, hasContactsWrite)
		if err != nil {
			tracing.MarkSpanError(ctx, err)
		}
		return result, err
	}

	// Get the workspace to retrieve email provider settings
	workspace, err := s.workspaceRepo.GetByID(ctx, workspaceID)
	if err != nil {
		tracing.MarkSpanError(ctx, err)
		return domain.TransactionalSendResult{}, fmt.Errorf("failed to get workspace: %w", err)
	}

	// Get the notification
	notification, err := s.transactionalRepo.Get(ctx, workspaceID, params.ID)
	if err != nil {
		tracing.MarkSpanError(ctx, err)
		return domain.TransactionalSendResult{}, fmt.Errorf("failed to get notification: %w", err)
	}

	span.AddAttributes(
		trace.StringAttribute("notification.name", notification.Name),
	)

	// A sender chosen for this message is checked before anything is written: an unknown one
	// must not create or update the contact, nor be swallowed by the channel loop below.
	if err := checkChosenSender(workspace, notification, params); err != nil {
		tracing.MarkSpanError(ctx, err)
		return domain.TransactionalSendResult{}, err
	}

	// Upsert the contact first
	if params.Contact == nil {
		err := fmt.Errorf("contact is required")
		tracing.MarkSpanError(ctx, err)
		return domain.TransactionalSendResult{}, err
	}

	// An empty external_id is no key: such a send is neither looked up nor deduplicated.
	if params.ExternalID != nil && *params.ExternalID == "" {
		params.ExternalID = nil
	}

	// A send whose external_id a message already holds answers that message's ID and sends
	// nothing, whatever became of that send: a key is never released, and a client retries a
	// failed send under a new key. The check comes before the contact upsert, so a replay that
	// arrives after the first send changes no contact. Two calls arriving together can both pass
	// it and both upsert the contact; the unique index on external_id then lets only one of them
	// write its message (see the email channel below).
	if existingID, found, err := s.messageForExternalID(ctx, workspaceID, workspace.Settings.SecretKey, params.ExternalID); err != nil {
		tracing.MarkSpanError(ctx, err)
		return domain.TransactionalSendResult{}, err
	} else if found {
		span.AddAttributes(
			trace.StringAttribute("existing_message_id", existingID),
			trace.BoolAttribute("idempotent_response", true),
		)
		return domain.TransactionalSendResult{MessageID: existingID, Deduplicated: true}, nil
	}

	// The recipient upsert and lookup are an implementation detail of sending, not a
	// separate contacts operation the caller asked for. Running them as system calls is
	// what lets a key holding only transactional:write send.
	contactCtx := context.WithValue(ctx, domain.SystemCallKey, true)

	// Without contacts:write the send may still create the recipient, but it must not carry
	// the caller's fields into an existing record: the repository merges every non-nil
	// pointer, so the full request body would overwrite an unrelated stored contact.
	//
	// With contacts:write, a tracking consent in the body is recorded like any other
	// field. The upsert runs as a system call, which ContactService does not attribute,
	// so the source defaults to "api" here when the caller gave none.
	//
	// Without contacts:write the recipient is also designated by its email alone: an id
	// or an external_id in the body is neither looked up nor written.
	upsertTarget := params.Contact
	var upsertOptions []domain.ContactUpsertOption
	if !hasContactsWrite {
		// Its email is then all that designates it: without one the send designates nobody,
		// which the caller corrects, rather than a failed send.
		if domain.NormalizeEmail(params.Contact.Email) == "" {
			tracing.MarkSpanError(ctx, domain.ErrContactEmailRequired)
			return domain.TransactionalSendResult{}, fmt.Errorf("failed to upsert contact: %w", domain.ErrContactEmailRequired)
		}
		upsertTarget = &domain.Contact{Email: params.Contact.Email}
		upsertOptions = append(upsertOptions, domain.ContactUpsertEmailOnly())
	} else if params.Contact.ID != "" && !domain.IsContactID(strings.ToLower(strings.TrimSpace(params.Contact.ID))) {
		// An id that is not a UUID is no contact's: the request validation left it for here,
		// where the rights are known.
		tracing.MarkSpanError(ctx, domain.ErrContactIDNotUUID)
		return domain.TransactionalSendResult{}, fmt.Errorf("failed to upsert contact: %w", domain.ErrContactIDNotUUID)
	} else if params.Contact.ProvidesTrackingConsent() && domain.TrackingConsentValue(params.Contact.TrackingConsentSource) == "" {
		withSource := *params.Contact
		withSource.TrackingConsentSource = &domain.NullableString{String: domain.TrackingConsentSourceAPI}
		upsertTarget = &withSource
	}

	contactOperation := s.contactService.UpsertContact(contactCtx, workspaceID, upsertTarget, upsertOptions...)
	if contactOperation.Action == domain.UpsertContactOperationError {
		err := fmt.Errorf("failed to upsert contact: %s", contactOperation.Error)
		// An id that designates nobody and identifiers of different contacts stay typed:
		// the caller answers them as such, not as a failed send.
		if isContactIdentityError(contactOperation.Err) {
			err = fmt.Errorf("failed to upsert contact: %w", contactOperation.Err)
		}
		tracing.MarkSpanError(ctx, err)
		return domain.TransactionalSendResult{}, err
	}

	tracing.AddAttribute(ctx, "contact.operation", string(contactOperation.Action))

	// The email goes to the contact the upsert wrote, as it was stored. The upsert read it
	// back by its id; when that read failed it is read again, by id as well: the email of
	// the request can designate another contact by now, or nobody when the request moved
	// the contact to another address.
	contact := contactOperation.Contact
	if contact == nil {
		contact, err = s.contactService.GetContactByID(contactCtx, workspaceID, contactOperation.ContactID)
		if err != nil {
			tracing.MarkSpanError(ctx, err)
			return domain.TransactionalSendResult{}, fmt.Errorf("contact not found after upsert: %w", err)
		}
	}

	// Determine which channels to send through
	channelsToSend := make(map[domain.TransactionalChannel]struct{})
	if len(params.Channels) > 0 {
		// Use the specified channels
		for _, channel := range params.Channels {
			if _, ok := notification.Channels[channel]; ok {
				channelsToSend[channel] = struct{}{}
			}
		}
	} else {
		// Use all configured channels
		for channel := range notification.Channels {
			channelsToSend[channel] = struct{}{}
		}
	}

	if len(channelsToSend) == 0 {
		err := fmt.Errorf("no valid channels to send notification")
		tracing.MarkSpanError(ctx, err)
		return domain.TransactionalSendResult{}, err
	}

	// Create message history entry
	messageID := uuid.New().String()

	successfulChannels := 0
	// renderErr is the email channel's error when its template did not render.
	var renderErr *domain.TemplateRenderError

	span.AddAttributes(
		trace.StringAttribute("message_id", messageID),
		trace.Int64Attribute("channels_to_send", int64(len(channelsToSend))),
	)

	// Process each channel
	for channel := range channelsToSend {
		templateConfig := notification.Channels[channel]

		childCtx, childSpan := tracing.StartSpan(ctx, fmt.Sprintf("Send.%s", channel))
		childSpan.AddAttributes(
			trace.StringAttribute("channel", string(channel)),
			trace.StringAttribute("template_id", templateConfig.TemplateID),
		)

		// Prepare message data with contact and custom data
		trackingSettings, templateData, err := notificationEmailData(workspace, contact, s.apiEndpoint, messageID, notification.TrackingSettings, params.Data)
		if err != nil {
			tracing.MarkSpanError(childCtx, err)
			childSpan.End()
			return domain.TransactionalSendResult{}, fmt.Errorf("failed to build template data: %w", err)
		}

		messageData := domain.MessageData{
			Data: templateData,
		}

		// Add metadata if provided
		if params.Metadata != nil {
			messageData.Metadata = params.Metadata
		}

		// Send the message based on channel type
		if channel == domain.TransactionalChannelEmail {

			// Get the email provider and integration ID using the workspace's GetEmailProviderWithIntegrationID method
			emailProvider, integrationID, err := workspace.GetEmailProviderWithIntegrationID(false)
			if err != nil {
				tracing.MarkSpanError(childCtx, err)
				childSpan.End()
				return domain.TransactionalSendResult{}, err
			}

			// Validate that the provider is configured
			if emailProvider == nil || emailProvider.Kind == "" {
				err := fmt.Errorf("no email provider configured for transactional notifications")
				tracing.MarkSpanError(childCtx, err)
				childSpan.End()
				return domain.TransactionalSendResult{}, err
			}

			childSpan.AddAttributes(
				trace.StringAttribute("provider.kind", string(emailProvider.Kind)),
				trace.StringAttribute("integration_id", integrationID),
			)

			notificationID := params.ID
			request := domain.SendEmailRequest{
				WorkspaceID:                 workspaceID,
				IntegrationID:               integrationID,
				MessageID:                   messageID,
				ExternalID:                  params.ExternalID,
				TransactionalNotificationID: &notificationID,
				Contact:                     contact,
				TemplateConfig:              templateConfig,
				MessageData:                 messageData,
				TrackingSettings:            trackingSettings,
				EmailProvider:               emailProvider,
				EmailOptions:                params.EmailOptions,
			}
			err = s.emailService.SendEmailForTemplate(childCtx, request)
			var taken *domain.ErrExternalIDTaken
			if errors.As(err, &taken) {
				// A concurrent call with the same external_id wrote its message first, and
				// this one sent nothing: answer with that message, as a replay is answered.
				childSpan.End()
				existingID, found, lookupErr := s.messageForExternalID(ctx, workspaceID, workspace.Settings.SecretKey, params.ExternalID)
				if lookupErr == nil && !found {
					// Keys are never released and messages never deleted, so the row that
					// refused this one is there. Not finding it is a fault, not a replay.
					lookupErr = fmt.Errorf("the message holding external_id %s could not be read", *params.ExternalID)
				}
				if lookupErr != nil {
					tracing.MarkSpanError(ctx, lookupErr)
					return domain.TransactionalSendResult{}, lookupErr
				}
				span.AddAttributes(
					trace.StringAttribute("existing_message_id", existingID),
					trace.BoolAttribute("idempotent_response", true),
				)
				return domain.TransactionalSendResult{MessageID: existingID, Deduplicated: true}, nil
			}
			if err == nil {
				successfulChannels++
				childSpan.End()
			} else {
				var templateErr *domain.TemplateRenderError
				if errors.As(err, &templateErr) {
					renderErr = templateErr
				}
				// Log the error but continue with other channels
				s.logger.WithFields(map[string]interface{}{
					"error":        err.Error(),
					"channel":      channel,
					"notification": notification.ID,
					"contact":      contact.Email,
					"message_id":   messageID,
				}).Error("Failed to send email notification")

				tracing.MarkSpanError(childCtx, err)
				childSpan.End()
			}
		}
		// Add other channel handling here as needed
	}

	if successfulChannels == 0 {
		err := fmt.Errorf("failed to send notification through any channel")
		// A template that does not render with this data names what the caller has to
		// change, and is the same at every retry: it comes back to the caller. Any other
		// failure, such as a provider outage, keeps the generic error.
		if renderErr != nil {
			err = fmt.Errorf("failed to send notification through any channel: %w", renderErr)
		}
		tracing.MarkSpanError(ctx, err)
		return domain.TransactionalSendResult{}, err
	}

	span.AddAttributes(
		trace.Int64Attribute("successful_channels", int64(successfulChannels)),
	)

	return domain.TransactionalSendResult{MessageID: messageID}, nil
}

// messageForExternalID returns the ID of the message that holds externalID, and whether one
// does. A nil or empty externalID names no message. Only ErrMessageHistoryNotFound means no
// message: any other lookup error is returned, whatever its text says.
func (s *TransactionalNotificationService) messageForExternalID(ctx context.Context, workspaceID, secretKey string, externalID *string) (string, bool, error) {
	if externalID == nil || *externalID == "" {
		return "", false, nil
	}
	existingMessage, err := s.messageHistoryRepo.GetByExternalID(ctx, workspaceID, secretKey, *externalID)
	if err != nil {
		if errors.Is(err, domain.ErrMessageHistoryNotFound) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("failed to check for existing message: %w", err)
	}
	if existingMessage == nil {
		return "", false, nil
	}
	s.logger.WithFields(map[string]interface{}{
		"workspace":   workspaceID,
		"external_id": *externalID,
		"message_id":  existingMessage.ID,
	}).Info("Message with external_id already exists, returning existing message")
	return existingMessage.ID, true, nil
}

// TestTemplate sends a test email with a template to verify it works. With listID the test is
// sent for that mailing list, as a real send to the list is: it carries the list's links and,
// unless omitListUnsubscribeHeader is set, its List-Unsubscribe header, and those act on the
// list for the recipient.
func (s *TransactionalNotificationService) TestTemplate(ctx context.Context, workspaceID string, templateID string, integrationID string, senderID string, recipientEmail string, language string, listID string, omitListUnsubscribeHeader bool, emailOptions domain.EmailOptions) error {
	// Authenticate user
	var err error
	var userWorkspace *domain.UserWorkspace
	ctx, _, userWorkspace, err = s.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to authenticate user for workspace: %w", err)
	}

	// This sends a real email through the workspace's provider
	if !userWorkspace.HasPermission(domain.PermissionResourceTransactional, domain.PermissionTypeWrite) {
		return domain.NewPermissionError(
			domain.PermissionResourceTransactional,
			domain.PermissionTypeWrite,
			"Insufficient permissions: write access to transactional notifications required",
		)
	}

	// Same reasoning as SendNotification: the lookup below is system-scoped, and the
	// subject is Liquid-evaluated against the recipient's whole record, so an extra
	// recipient would make this a contact read. The upsert here already carries nothing
	// but the email, so there is no write primitive to close.
	if !userWorkspace.HasPermission(domain.PermissionResourceContacts, domain.PermissionTypeRead) &&
		(len(emailOptions.CC) > 0 || len(emailOptions.BCC) > 0) {
		return domain.NewPermissionError(
			domain.PermissionResourceContacts,
			domain.PermissionTypeRead,
			"Insufficient permissions: read access to contacts required to set cc or bcc",
		)
	}

	// The list's name goes into the email and its preferences page, so choosing one is a
	// list read.
	if listID != "" && !userWorkspace.HasPermission(domain.PermissionResourceLists, domain.PermissionTypeRead) {
		return domain.NewPermissionError(
			domain.PermissionResourceLists,
			domain.PermissionTypeRead,
			"Insufficient permissions: read access to lists required to send a test for a list",
		)
	}

	// Get the template
	template, err := s.templateService.GetTemplateByID(ctx, workspaceID, templateID, int64(0))
	if err != nil {
		return fmt.Errorf("failed to retrieve template: %w", err)
	}

	// Ensure the template has email content
	if template.Email == nil {
		return errors.New("template does not contain email content")
	}

	// Get the email provider for the workspace
	workspace, err := s.workspaceRepo.GetByID(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to get workspace: %w", err)
	}

	// Resolve email content for the selected language (falls back to base template)
	emailContent := template.ResolveEmailContent(language, workspace.Settings.DefaultLanguage)

	// Find the integration
	var emailProvider *domain.EmailProvider
	for _, integration := range workspace.Integrations {
		if integration.ID == integrationID {
			emailProvider = &integration.EmailProvider
			break
		}
	}

	if emailProvider == nil {
		return fmt.Errorf("integration not found: %s", integrationID)
	}

	// Find the emailSender
	emailSender := emailProvider.GetSender(senderID)

	if emailSender == nil {
		return fmt.Errorf("sender not found: %s", senderID)
	}

	// Look the list up before the contact is upserted, so an unknown or deleted list leaves
	// nothing behind.
	var list *domain.List
	if listID != "" {
		list, err = s.listRepo.GetListByID(ctx, workspaceID, listID)
		if err != nil {
			return fmt.Errorf("failed to get list: %w", err)
		}
	}

	// upsert the contact — system-scoped for the same reason as SendNotification, so
	// transactional:write alone is enough to send a test
	contactCtx := context.WithValue(ctx, domain.SystemCallKey, true)

	contactOperation := s.contactService.UpsertContact(contactCtx, workspaceID, &domain.Contact{
		Email: recipientEmail,
	})

	if contactOperation.Action == domain.UpsertContactOperationError {
		return fmt.Errorf("failed to upsert contact: %s", contactOperation.Error)
	}

	// The full contact record, as the upsert stored it (same pattern as SendNotification)
	contact := contactOperation.Contact
	if contact == nil {
		// Fallback to minimal contact - test emails should still work. Its address is
		// stored the way the contact's is, so the history and the links agree. It
		// keeps the id the upsert returned, so the message names its contact.
		contact = &domain.Contact{
			ID:    contactOperation.ContactID,
			Email: domain.NormalizeEmail(recipientEmail),
		}
	}

	// Without a list the links point at a placeholder list.
	contactWithList := domain.ContactWithList{
		Contact:  contact,
		ListID:   "foo",
		ListName: "bar",
	}
	if list != nil {
		contactWithList.ListID = list.ID
		contactWithList.ListName = list.Name
	}

	// Use fixed messageID for testing
	messageID := uuid.New().String()

	// Resolve the tracking/base endpoint: custom endpoint if set, else the API endpoint.
	endpoint := workspace.Settings.ResolveEndpoint(s.apiEndpoint)

	// The test recipient's consent applies as for a real send.
	trackingSettings := recipientTrackingSettings(workspace, contact, notifuse_mjml.TrackingSettings{
		Endpoint:    endpoint,
		WorkspaceID: workspaceID,
		MessageID:   messageID,
		SigningKey:  domain.TrackingSigningKey(workspace.Settings.SecretKey),
	})
	opensTracked, clicksTracked := domain.TrackedFlagsFromSettings(trackingSettings)

	req := domain.TemplateDataRequest{
		WorkspaceID:         workspace.ID,
		WorkspaceSecretKey:  workspace.Settings.SecretKey,
		WorkspaceWebsiteURL: workspace.Settings.WebsiteURL,
		ContactWithList:     contactWithList,
		MessageID:           messageID,
		TrackingSettings:    trackingSettings,
		Broadcast:           nil,
		ProvidedData:        template.TestData,
	}
	messageData, err := domain.BuildTemplateData(req)

	if err != nil {
		return fmt.Errorf("failed to build template data: %w", err)
	}

	// The contact's companies, when the template shows them, as a real send adds them
	if contact.ID != "" && emailContent.ReferencesCompanies(emailOptions.Subject, emailOptions.SubjectPreview) {
		deadline, hasDeadline := ctx.Deadline()
		companies, _ := templatecompanies.Load(ctx, s.companyReader, s.logger, workspaceID, []string{contact.ID}, deadline, hasDeadline)
		domain.AddCompaniesToTemplateData(messageData, companies[contact.ID])
	}

	// Compile the template with the test data
	compileReq := domain.CompileTemplateRequest{
		WorkspaceID:      workspaceID,
		MessageID:        messageID,
		TemplateData:     notifuse_mjml.MapOfAny(messageData),
		TrackingSettings: trackingSettings,
	}
	// Wires the resolved variant's tree/source + its inbox-preview override;
	// an explicit per-send override from the test modal still wins.
	emailContent.ApplyToCompileRequest(&compileReq, emailOptions.SubjectPreview)
	compiledResult, err := s.templateService.CompileTemplate(ctx, compileReq)

	if err != nil {
		return fmt.Errorf("failed to compile template: %w", err)
	}

	if !compiledResult.Success || compiledResult.HTML == nil {
		errMsg := "Unknown error"
		if compiledResult.Error != nil {
			errMsg = compiledResult.Error.Message
		}
		return fmt.Errorf("template compilation failed: %s", errMsg)
	}

	if compiledResult.TextError != "" {
		s.logger.WithFields(map[string]interface{}{
			"workspace_id":     workspaceID,
			"template_id":      template.ID,
			"template_version": template.Version,
			"error":            compiledResult.TextError,
		}).Warn("Custom text version could not be used, sending the automatic one")
	}

	// Process subject line through Liquid templating if it contains Liquid tags
	processedSubject, err := notifuse_mjml.ProcessLiquidTemplate(
		emailContent.Subject,
		messageData,
		"email_subject",
	)
	if err != nil {
		return fmt.Errorf("failed to process subject with Liquid: %w", err)
	}

	// Allow override of subject via email options
	if emailOptions.Subject != nil && *emailOptions.Subject != "" {
		overrideSubject, err := notifuse_mjml.ProcessLiquidTemplate(
			*emailOptions.Subject,
			messageData,
			"email_subject_override",
		)
		if err != nil {
			return fmt.Errorf("failed to process subject override with Liquid: %w", err)
		}
		processedSubject = overrideSubject
	}

	// A test for a list carries the list's one-click header, as a real send to the list does,
	// in place of any URL the caller passed; a test that leaves the header out carries none.
	if list != nil {
		emailOptions.ListUnsubscribeURL = ""
		if !omitListUnsubscribeHeader {
			if unsubscribeURL, ok := messageData["oneclick_unsubscribe_url"].(string); ok {
				emailOptions.ListUnsubscribeURL = unsubscribeURL
			}
		}
	}

	// Fall back to the template's reply-to; an explicit one still wins
	if emailOptions.ReplyTo == "" && emailContent.ReplyTo != "" {
		emailOptions.ReplyTo = emailContent.ReplyTo
	}

	// Create SendEmailProviderRequest
	emailRequest := domain.SendEmailProviderRequest{
		WorkspaceID:   workspaceID,
		IntegrationID: integrationID,
		MessageID:     messageID,
		FromAddress:   emailSender.Email,
		FromName:      emailSender.Name,
		To:            recipientEmail,
		Subject:       processedSubject,
		Content:       *compiledResult.HTML,
		TextContent:   compiledResult.CustomText(),
		Provider:      emailProvider,
		EmailOptions:  emailOptions,
		DKIMSnapshot:  workspace.DKIMSnapshot(),
	}

	// Allow override of from name via email options
	if emailOptions.FromName != nil && *emailOptions.FromName != "" {
		emailRequest.FromName = *emailOptions.FromName
	}

	// Send the email
	err = s.emailService.SendEmail(ctx, emailRequest, false)

	if err != nil {
		return fmt.Errorf("failed to send test email: %w", err)
	}

	// Record the message history under the contact's address, the one its links carry: the
	// one-click unsubscribe and bounces look the email up by it. The list makes the
	// unsubscribe valid for a recipient who is not on it yet.
	var historyListID *string
	if list != nil {
		historyListID = &list.ID
	}
	trace := &domain.MessageHistory{
		ID:              messageID,
		ExternalID:      nil, // No external ID for test messages
		ContactEmail:    contact.Email,
		ContactID:       contact.IDPointer(),
		ListID:          historyListID,
		TemplateID:      templateID,
		TemplateVersion: template.Version,
		Channel:         "email",
		MessageData: domain.MessageData{
			Data: messageData,
		},
		ChannelOptions: emailOptions.ToChannelOptions(),
		OpensTracked:   opensTracked,
		ClicksTracked:  clicksTracked,
		SentAt:         time.Now().UTC(),
		CreatedAt:      time.Now().UTC(),
		UpdatedAt:      time.Now().UTC(),
	}
	if s.testSends != nil {
		return s.testSends.RecordTestSend(ctx, workspaceID, workspace.Settings.SecretKey, integrationID, trace)
	}
	return s.messageHistoryRepo.Create(ctx, workspaceID, workspace.Settings.SecretKey, trace)
}

// checkChosenSender returns an error wrapping domain.ErrSenderNotFound when the send chooses a
// sender (email_options.sender_id) that the transactional email integration does not have.
// A send that does not go out by email, or a workspace without that integration, is left to
// the checks that already handle it.
func checkChosenSender(workspace *domain.Workspace, notification *domain.TransactionalNotification, params domain.TransactionalNotificationSendParams) error {
	if params.EmailOptions.SenderID == "" {
		return nil
	}
	if _, ok := notification.Channels[domain.TransactionalChannelEmail]; !ok {
		return nil
	}
	if len(params.Channels) > 0 && !slices.Contains(params.Channels, domain.TransactionalChannelEmail) {
		return nil
	}
	provider, err := workspace.GetEmailProvider(false)
	if err != nil || provider == nil {
		return nil
	}
	if !provider.HasSender(params.EmailOptions.SenderID) {
		return fmt.Errorf("%w: %s", domain.ErrSenderNotFound, params.EmailOptions.SenderID)
	}
	return nil
}
