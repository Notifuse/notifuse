package service

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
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
	authService        domain.AuthService
	engine             BroadcastEngine
	messageHistoryRepo domain.MessageHistoryRepository
	listService        domain.ListService
	dataFeedFetcher    broadcast.DataFeedFetcher
	apiEndpoint        string
	// companyReader reads the companies templates show (contact.company, contact.companies)
	companyReader domain.TemplateCompanyReader
	// testSends records the tests of a broadcast
	testSends domain.TestSendRecorder
}

//go:generate mockgen -destination=./mocks/mock_broadcast_engine.go -package=mocks github.com/Notifuse/notifuse/internal/service BroadcastEngine

// BroadcastEngine does what the users ask of the broadcasts. An action that the broadcast refuses returns
// domain.ErrBroadcastActionRefused.
type BroadcastEngine interface {
	Schedule(ctx context.Context, workspaceID, broadcastID string, at time.Time) error
	Edit(ctx context.Context, workspaceID, broadcastID string, edit domain.BroadcastEdit) error
	Draft(ctx context.Context, workspaceID, broadcastID string) error
	Pause(ctx context.Context, workspaceID, broadcastID string) error
	Resume(ctx context.Context, workspaceID, broadcastID string) error
	Cancel(ctx context.Context, workspaceID, broadcastID string) error
	Relaunch(ctx context.Context, workspaceID, broadcastID string) (int, error)
	ChooseWinner(ctx context.Context, workspaceID, broadcastID, templateID string) error
	Delete(ctx context.Context, workspaceID, broadcastID string) error
	CountAudience(ctx context.Context, workspaceID string, audience domain.AudienceSettings, commercial bool) (int, error)
}

// NewBroadcastService creates a new broadcast service
func NewBroadcastService(
	logger logger.Logger,
	repository domain.BroadcastRepository,
	workspaceRepository domain.WorkspaceRepository,
	emailService domain.EmailServiceInterface,
	contactRepository domain.ContactRepository,
	templateService domain.TemplateService,
	authService domain.AuthService,
	engine BroadcastEngine,
	testSends domain.TestSendRecorder,
	messageHistoryRepository domain.MessageHistoryRepository,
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
		authService:        authService,
		engine:             engine,
		testSends:          testSends,
		messageHistoryRepo: messageHistoryRepository,
		listService:        listService,
		dataFeedFetcher:    dataFeedFetcher,
		apiEndpoint:        apiEndpoint,
		companyReader:      templateCompanyReader,
	}
}

// authorize identifies the caller, and checks what it may do with the broadcasts of the workspace.
func (s *BroadcastService) authorize(ctx context.Context, workspaceID string, permission domain.PermissionType) (context.Context, *domain.UserWorkspace, error) {
	ctx, _, userWorkspace, err := s.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
	if err != nil {
		return ctx, nil, fmt.Errorf("failed to authenticate user: %w", err)
	}
	if !userWorkspace.HasPermission(domain.PermissionResourceBroadcasts, permission) {
		return ctx, nil, domain.NewPermissionError(domain.PermissionResourceBroadcasts, permission,
			fmt.Sprintf("Insufficient permissions: %s access to broadcasts required", permission))
	}
	return ctx, userWorkspace, nil
}

// broadcastRefusals says what a refusal means, when the status of the broadcast does not.
var broadcastRefusals = map[domain.BroadcastRefusal]string{
	domain.BroadcastRefusalHasEmails:         "Some of its emails exist already, so it cannot go back to draft",
	domain.BroadcastRefusalNoCopy:            "Its list of recipients is no longer kept",
	domain.BroadcastRefusalNoDate:            "It never started and has no date to start at. Send it back to draft, then schedule it",
	domain.BroadcastRefusalNothingToRelaunch: "It has no failed or expired email to send again",
	domain.BroadcastRefusalNoTest:            "It has no A/B test waiting for a winner",
	domain.BroadcastRefusalAutomaticWinner:   "The winner of its A/B test is chosen automatically",
	domain.BroadcastRefusalSampleIsAll:       "Everyone receives the A/B test, so nobody is left to receive the winner",
	domain.BroadcastRefusalWinnerChosen:      "Another winner was chosen already",
	domain.BroadcastRefusalNoIntegration:     "The workspace needs an email integration for marketing and one for transactional emails",
	domain.BroadcastRefusalFrozen:            "Once it started, its audience, its tracking, its A/B test and whether it is commercial cannot change",
	domain.BroadcastRefusalRunning:           "Some of its emails are leaving. Try again in a moment",
}

// refusalOf turns the refusal of an action into an error that says the status of the broadcast and what to do.
func refusalOf(broadcastID, action string, err error) error {
	var refused *domain.ErrBroadcastActionRefused
	if !errors.As(err, &refused) {
		return err
	}
	return &domain.InvalidStateError{Entity: "broadcast", ID: broadcastID, Action: action, Status: string(refused.Status), Reason: broadcastRefusals[refused.Reason]}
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

	if err := requireContactsReadForRecipientFeed(userWorkspace, nil, broadcast.DataFeed); err != nil {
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

	// Persist the broadcast
	err = s.repo.CreateBroadcast(ctx, broadcast)
	if err != nil {
		s.logger.Error("Failed to create broadcast in repository")
		return nil, err
	}

	s.logger.Info("Broadcast created successfully")

	return broadcast, nil
}

// requireContactsReadForRecipientFeed refuses to turn a per-recipient feed on, or to point one
// that is on to another URL, without read access to contacts: the feed's URL receives the record
// of each recipient. A save that leaves the feed as it was passes, so a member without that access
// can still edit the rest of the broadcast.
func requireContactsReadForRecipientFeed(userWorkspace *domain.UserWorkspace, before, after *domain.DataFeedSettings) error {
	if after == nil || after.RecipientFeed == nil || !after.RecipientFeed.Enabled {
		return nil
	}
	if before != nil && before.RecipientFeed != nil && before.RecipientFeed.Enabled && before.RecipientFeed.URL == after.RecipientFeed.URL {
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
	hideFeedHeaders(userWorkspace, broadcast)
	return broadcast, nil
}

// hideFeedHeaders removes the values of the data feed headers from a broadcast answered to a
// member who cannot edit broadcasts.
func hideFeedHeaders(member *domain.UserWorkspace, broadcast *domain.Broadcast) {
	if !member.HasPermission(domain.PermissionResourceBroadcasts, domain.PermissionTypeWrite) {
		broadcast.DataFeed = broadcast.DataFeed.WithoutHeaderValues()
	}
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

// UpdateBroadcast changes the settings of a broadcast that the request names.
func (s *BroadcastService) UpdateBroadcast(ctx context.Context, request *domain.UpdateBroadcastRequest) (*domain.Broadcast, error) {
	ctx, userWorkspace, err := s.authorize(ctx, request.WorkspaceID, domain.PermissionTypeWrite)
	if err != nil {
		return nil, err
	}
	if err := request.Validate(); err != nil {
		return nil, domain.NewValidationError(err.Error())
	}
	edit := request.Edit()
	if feed := edit.DataFeed; feed != nil && feed.RecipientFeed != nil {
		edit.Allow = func(before, after domain.BroadcastSettings) error {
			return requireContactsReadForRecipientFeed(userWorkspace, before.DataFeed, after.DataFeed)
		}
	}
	// Only senders the request sets are checked: a patch that leaves test_settings out keeps the stored
	// variations and must not be blocked by a sender removed since.
	if edit.Test != nil {
		if err := s.requireKnownVariationSenders(ctx, request.WorkspaceID, edit.Test.Variations); err != nil {
			return nil, err
		}
	}
	if err := s.engine.Edit(ctx, request.WorkspaceID, request.ID, edit); err != nil {
		return nil, refusalOf(request.ID, "update", err)
	}
	return s.repo.GetBroadcast(ctx, request.WorkspaceID, request.ID)
}

// EstimateAudience counts the recipients of an audience with the query that a broadcast reads its
// audience with. An unknown list or segment counts 0.
func (s *BroadcastService) EstimateAudience(ctx context.Context, workspaceID string, audience domain.AudienceSettings, commercial bool) (int, error) {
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

	count, err := s.engine.CountAudience(ctx, workspaceID, audience, commercial)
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

	for _, broadcast := range response.Broadcasts {
		hideFeedHeaders(userWorkspace, broadcast)
	}

	s.logger.Info("Broadcasts listed successfully")

	return response, nil
}

// ScheduleBroadcast plans when a broadcast starts: at once, or at the date of the request.
func (s *BroadcastService) ScheduleBroadcast(ctx context.Context, request *domain.ScheduleBroadcastRequest) error {
	ctx, _, err := s.authorize(ctx, request.WorkspaceID, domain.PermissionTypeWrite)
	if err != nil {
		return err
	}
	if err := request.Validate(); err != nil {
		return domain.NewValidationError(err.Error())
	}
	at, err := request.At()
	if err != nil {
		return domain.NewValidationError(err.Error())
	}
	return refusalOf(request.ID, "schedule", s.engine.Schedule(ctx, request.WorkspaceID, request.ID, at))
}

// PauseBroadcast stops a broadcast until it is resumed.
func (s *BroadcastService) PauseBroadcast(ctx context.Context, request *domain.PauseBroadcastRequest) error {
	ctx, _, err := s.authorize(ctx, request.WorkspaceID, domain.PermissionTypeWrite)
	if err != nil {
		return err
	}
	if err := request.Validate(); err != nil {
		return domain.NewValidationError(err.Error())
	}
	return refusalOf(request.ID, "pause", s.engine.Pause(ctx, request.WorkspaceID, request.ID))
}

// ResumeBroadcast makes a paused broadcast go on.
func (s *BroadcastService) ResumeBroadcast(ctx context.Context, request *domain.ResumeBroadcastRequest) error {
	ctx, _, err := s.authorize(ctx, request.WorkspaceID, domain.PermissionTypeWrite)
	if err != nil {
		return err
	}
	if err := request.Validate(); err != nil {
		return domain.NewValidationError(err.Error())
	}
	return refusalOf(request.ID, "resume", s.engine.Resume(ctx, request.WorkspaceID, request.ID))
}

// CancelBroadcast stops a broadcast for good.
func (s *BroadcastService) CancelBroadcast(ctx context.Context, request *domain.CancelBroadcastRequest) error {
	ctx, _, err := s.authorize(ctx, request.WorkspaceID, domain.PermissionTypeWrite)
	if err != nil {
		return err
	}
	if err := request.Validate(); err != nil {
		return domain.NewValidationError(err.Error())
	}
	return refusalOf(request.ID, "cancel", s.engine.Cancel(ctx, request.WorkspaceID, request.ID))
}

// UnscheduleBroadcast makes a broadcast a draft again, as long as none of its emails exists.
func (s *BroadcastService) UnscheduleBroadcast(ctx context.Context, request *domain.UnscheduleBroadcastRequest) error {
	ctx, _, err := s.authorize(ctx, request.WorkspaceID, domain.PermissionTypeWrite)
	if err != nil {
		return err
	}
	if err := request.Validate(); err != nil {
		return domain.NewValidationError(err.Error())
	}
	return refusalOf(request.ID, "unschedule", s.engine.Draft(ctx, request.WorkspaceID, request.ID))
}

// DeleteBroadcast removes a broadcast that is over, or that never started.
func (s *BroadcastService) DeleteBroadcast(ctx context.Context, request *domain.DeleteBroadcastRequest) error {
	ctx, _, err := s.authorize(ctx, request.WorkspaceID, domain.PermissionTypeWrite)
	if err != nil {
		return err
	}
	if err := request.Validate(); err != nil {
		return domain.NewValidationError(err.Error())
	}
	return refusalOf(request.ID, "delete", s.engine.Delete(ctx, request.WorkspaceID, request.ID))
}

// RetryFailedRecipients sends again the emails of a broadcast that failed or expired and those it never sent,
// and returns how many there were.
func (s *BroadcastService) RetryFailedRecipients(ctx context.Context, request *domain.RetryFailedBroadcastRequest) (int, error) {
	ctx, _, err := s.authorize(ctx, request.WorkspaceID, domain.PermissionTypeWrite)
	if err != nil {
		return 0, err
	}
	if err := request.Validate(); err != nil {
		return 0, domain.NewValidationError(err.Error())
	}
	unfinished, err := s.engine.Relaunch(ctx, request.WorkspaceID, request.ID)
	if err != nil {
		return 0, refusalOf(request.ID, "retry", err)
	}
	return unfinished, nil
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

	return s.testSends.RecordTestSend(ctx, request.WorkspaceID, workspace.Settings.SecretKey, integrationID, message)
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

	if broadcast.Status == domain.BroadcastStatusDraft || broadcast.Status == domain.BroadcastStatusScheduled {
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

// SelectWinner chooses the variation of an A/B test that everyone else receives.
func (s *BroadcastService) SelectWinner(ctx context.Context, workspaceID, broadcastID, templateID string) error {
	ctx, _, err := s.authorize(ctx, workspaceID, domain.PermissionTypeWrite)
	if err != nil {
		return err
	}
	return refusalOf(broadcastID, "select_winner", s.engine.ChooseWinner(ctx, workspaceID, broadcastID, templateID))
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
