package broadcast

import (
	"context"
	crand "crypto/rand"
	"fmt"
	"math/big"
	"strings"
	"sync"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/pkg/logger"
	"github.com/Notifuse/notifuse/pkg/notifuse_mjml"
	"github.com/google/uuid"
	"golang.org/x/sync/semaphore"
)

//go:generate mockgen -destination=./mocks/mock_message_sender.go -package=mocks github.com/Notifuse/notifuse/internal/service/broadcast MessageSender

// MessageSender is the interface for sending messages to recipients
//
// The senders never see the workspace, so the two values the web analytics
// identity needs travel with the send: workspaceSecretKey encrypts the token
// and webAnalytics decides whether there is one to mint at all.
type MessageSender interface {
	// SendToRecipient sends a message to a single recipient
	//
	// decision is what this email to this recipient tracks, resolved by the
	// caller from the workspace policy and the recipient's consent.
	SendToRecipient(ctx context.Context, workspaceID string, integrationID string, workspaceSecretKey string, endpoint string, decision domain.EmailTrackingDecision, webAnalytics *domain.WebAnalyticsSettings, broadcast *domain.Broadcast, messageID string, email string,
		template *domain.Template, data map[string]interface{}, emailProvider *domain.EmailProvider, timeoutAt time.Time, contactLanguage string, workspaceDefaultLanguage string) error

	// SendBatch sends messages to a batch of recipients. trackingPolicy is the
	// workspace half of the tracking decision; each recipient's consent and the
	// broadcast's tracking mode complete it.
	SendBatch(ctx context.Context, workspaceID string, integrationID string, workspaceSecretKey string, endpoint string, websiteURL string, trackingPolicy domain.EmailTrackingPolicy, webAnalytics *domain.WebAnalyticsSettings, broadcastID string, recipients []*domain.ContactWithList,
		templates map[string]*domain.Template, emailProvider *domain.EmailProvider, timeoutAt time.Time, workspaceDefaultLanguage string) (sent int, failed int, err error)
}

// mintIdentifyToken builds the web analytics identity of ONE recipient — the
// encrypted nf_id appended to tracked links, which identifies the visitor on
// landing without a line of customer code — together with the hosts it may be
// handed to.
//
// It belongs at the one place per send path where the compiled email is about
// to be produced for a single contact — SendToRecipient for the direct sender,
// buildQueueEntry for the queue sender — because only the settings handed to
// the compiler carry the token onto the links. The token names the contact it
// was minted for, so one minted per batch instead of per recipient would
// attribute every visit of the campaign to its first recipient.
//
// contactID is the recipient's contact id: the token then names the contact as
// well as the address, and its visits stay with the contact whatever address it
// holds later. Empty, for a send that names no contact, the token carries the
// address alone.
//
// An empty allowlist is not "no opinion": the workspace-level reading of the
// same list, WebAnalyticsSettings.MatchesAllowedDomain, answers true for every
// hostname when it is empty, so a workspace that enabled web analytics without
// declaring a domain must mint nothing here rather than inherit that fail-open.
// The link rewriter reads the list the opposite way — notifuse_mjml.
// MatchesAllowedHost treats empty as "no host at all" — but leaving the whole
// gate to it would still mint a live per-recipient credential, and hold it out
// of the email's links by that one downstream check alone.
func mintIdentifyToken(email string, contactID string, workspaceSecretKey string, webAnalytics *domain.WebAnalyticsSettings) (token string, allowedHosts []string, err error) {
	// The workspace has to have asked for this. Every other identity path starts
	// in the customer's own code — identify() takes their secret to sign —
	// whereas this token is minted by us, for every recipient of every tracked
	// send, and identifying someone ties their browsing to their contact record:
	// timeline entries, goals, automation enrolments. Enabling web analytics and
	// leaving link tracking on is not a decision to do that.
	if workspaceSecretKey == "" || !webAnalytics.CanIdentifyFromEmailLinks() {
		return "", nil, nil
	}

	token, err = domain.BuildWebIdentifyToken(email, contactID, workspaceSecretKey, domain.WebIdentifyTokenTTL, time.Now().UTC())
	if err != nil {
		return "", nil, err
	}

	return token, webAnalytics.AllowedDomains, nil
}

// CircuitBreaker provides circuit breaking functionality
type CircuitBreaker struct {
	failures       int
	threshold      int
	cooldownPeriod time.Duration
	lastFailure    time.Time
	lastError      error
	isOpen         bool
	mutex          sync.RWMutex
}

// NewCircuitBreaker creates a new circuit breaker
func NewCircuitBreaker(threshold int, cooldownPeriod time.Duration) *CircuitBreaker {
	return &CircuitBreaker{
		threshold:      threshold,
		cooldownPeriod: cooldownPeriod,
	}
}

// IsOpen checks if the circuit is open (preventing further calls)
func (cb *CircuitBreaker) IsOpen() bool {
	cb.mutex.RLock()
	defer cb.mutex.RUnlock()

	// If circuit is open, check if cooldown period has passed
	if cb.isOpen {
		if time.Since(cb.lastFailure) > cb.cooldownPeriod {
			// Reset circuit after cooldown
			cb.mutex.RUnlock()
			cb.mutex.Lock()
			cb.isOpen = false
			cb.failures = 0
			cb.lastError = nil
			cb.mutex.Unlock()
			cb.mutex.RLock()
		}
	}

	return cb.isOpen
}

// RecordSuccess records a successful call
func (cb *CircuitBreaker) RecordSuccess() {
	cb.mutex.Lock()
	defer cb.mutex.Unlock()

	cb.failures = 0
	cb.lastError = nil
	cb.isOpen = false
}

// RecordFailure records a failed call and opens circuit if threshold is reached
func (cb *CircuitBreaker) RecordFailure(err error) {
	cb.mutex.Lock()
	defer cb.mutex.Unlock()

	cb.failures++
	cb.lastFailure = time.Now()
	cb.lastError = err

	if cb.failures >= cb.threshold {
		cb.isOpen = true
	}
}

// GetLastError returns the last error that caused a failure
func (cb *CircuitBreaker) GetLastError() error {
	cb.mutex.RLock()
	defer cb.mutex.RUnlock()
	return cb.lastError
}

// messageSender implements the MessageSender interface
type messageSender struct {
	broadcastRepo      domain.BroadcastRepository
	messageHistoryRepo domain.MessageHistoryRepository
	templateRepo       domain.TemplateRepository
	emailService       domain.EmailServiceInterface
	dataFeedFetcher    DataFeedFetcher
	logger             logger.Logger
	config             *Config
	circuitBreaker     *CircuitBreaker
	rateLimiter        *semaphore.Weighted
	lastSendTime       time.Time
	sendMutex          sync.Mutex
	apiEndpoint        string
	// companyReader reads the companies the templates show; nil shows none.
	companyReader domain.TemplateCompanyReader
}

// NewMessageSender creates a new message sender
func NewMessageSender(broadcastRepo domain.BroadcastRepository, messageHistoryRepo domain.MessageHistoryRepository, templateRepo domain.TemplateRepository,
	emailService domain.EmailServiceInterface, dataFeedFetcher DataFeedFetcher, logger logger.Logger, config *Config, apiEndpoint string, opts ...SenderOption) MessageSender {
	if config == nil {
		config = DefaultConfig()
	}
	options := applySenderOptions(opts)

	var cb *CircuitBreaker
	if config.EnableCircuitBreaker {
		cb = NewCircuitBreaker(config.CircuitBreakerThreshold, config.CircuitBreakerCooldown)
	}

	// Calculate permits per second based on rate limit (per minute)
	permitsPerSecond := int64(config.DefaultRateLimit) / 60
	if permitsPerSecond < 1 {
		permitsPerSecond = 1
	}

	return &messageSender{
		broadcastRepo:      broadcastRepo,
		messageHistoryRepo: messageHistoryRepo,
		templateRepo:       templateRepo,
		emailService:       emailService,
		dataFeedFetcher:    dataFeedFetcher,
		logger:             logger,
		config:             config,
		circuitBreaker:     cb,
		rateLimiter:        semaphore.NewWeighted(permitsPerSecond),
		lastSendTime:       time.Now(),
		apiEndpoint:        apiEndpoint,
		companyReader:      options.companyReader,
	}
}

// enforceRateLimit applies rate limiting to message sending
func (s *messageSender) enforceRateLimit(ctx context.Context, integrationRateLimit int) error {
	// Use integration rate limit (required field, should always be > 0)
	effectiveRateLimit := integrationRateLimit
	if effectiveRateLimit <= 0 {
		// Fallback to config default if somehow not set (shouldn't happen due to validation)
		effectiveRateLimit = s.config.DefaultRateLimit
	}

	// If rate limiting is disabled, return immediately
	if effectiveRateLimit <= 0 {
		return nil
	}

	// Calculate permits per second based on rate limit (per minute)
	permitsPerSecond := float64(effectiveRateLimit) / 60.0

	// Calculate the ideal time between messages
	// Convert to nanoseconds first to avoid truncation for rates < 60/min
	timeBetweenMessages := time.Duration(float64(time.Second) / permitsPerSecond)

	s.sendMutex.Lock()
	defer s.sendMutex.Unlock()

	// Calculate how long to wait
	elapsed := time.Since(s.lastSendTime)
	if elapsed < timeBetweenMessages {
		sleepTime := timeBetweenMessages - elapsed

		// Create a timer for the sleep duration
		timer := time.NewTimer(sleepTime)
		defer timer.Stop()

		// Wait for either the timer to expire or the context to be canceled
		select {
		case <-timer.C:
			// Timer expired, continue
		case <-ctx.Done():
			// Context canceled
			return ctx.Err()
		}
	}

	// Update last send time
	s.lastSendTime = time.Now()
	return nil
}

// SendToRecipient sends a message to a single recipient
func (s *messageSender) SendToRecipient(ctx context.Context, workspaceID string, integrationID string, workspaceSecretKey string, endpoint string, decision domain.EmailTrackingDecision, webAnalytics *domain.WebAnalyticsSettings, broadcast *domain.Broadcast, messageID string, email string,
	template *domain.Template, data map[string]interface{}, emailProvider *domain.EmailProvider, timeoutAt time.Time, contactLanguage string, workspaceDefaultLanguage string) error {
	return s.sendToRecipient(ctx, workspaceID, integrationID, workspaceSecretKey, endpoint, decision, webAnalytics, broadcast, messageID, email, "",
		template, data, emailProvider, timeoutAt, contactLanguage, workspaceDefaultLanguage)
}

// sendToRecipient sends one email. contactID is the recipient's contact id when
// the caller knows it (a batch does), so the identity its links carry names the
// contact; empty, the identity carries the address alone.
func (s *messageSender) sendToRecipient(ctx context.Context, workspaceID string, integrationID string, workspaceSecretKey string, endpoint string, decision domain.EmailTrackingDecision, webAnalytics *domain.WebAnalyticsSettings, broadcast *domain.Broadcast, messageID string, email string, contactID string,
	template *domain.Template, data map[string]interface{}, emailProvider *domain.EmailProvider, timeoutAt time.Time, contactLanguage string, workspaceDefaultLanguage string) error {

	// Ensure UTM parameters object is present to avoid nil dereference
	if broadcast.UTMParameters == nil {
		empty := &domain.UTMParameters{}
		broadcast.UTMParameters = empty
	}

	// Check circuit breaker
	if s.circuitBreaker != nil && s.circuitBreaker.IsOpen() {
		lastError := s.circuitBreaker.GetLastError()
		logFields := map[string]interface{}{
			"broadcast_id": broadcast.ID,
			"workspace_id": workspaceID,
			"recipient":    email,
		}
		if lastError != nil {
			logFields["last_error"] = lastError.Error()
		}
		s.logger.WithFields(logFields).Warn("Circuit breaker open, skipping send")
		return NewBroadcastError(ErrCodeCircuitOpen, "circuit breaker is open", true, lastError)
	}

	// Apply rate limiting
	if err := s.enforceRateLimit(ctx, emailProvider.RateLimitPerMinute); err != nil {
		s.logger.WithFields(map[string]interface{}{
			"broadcast_id":           broadcast.ID,
			"workspace_id":           workspaceID,
			"recipient":              email,
			"integration_rate_limit": emailProvider.RateLimitPerMinute,
			"error":                  err.Error(),
		}).Warn("Rate limiting interrupted by context cancellation")
		return NewBroadcastError(ErrCodeRateLimitExceeded, "rate limiting interrupted", true, err)
	}

	// Default utm_content on a per-recipient copy: the broadcast is shared across
	// recipients and A/B variants differ per recipient, so the shared UTM
	// parameters must never be mutated.
	utmParams := *broadcast.UTMParameters
	if utmParams.Content == "" {
		utmParams.Content = template.ID
	}

	// Identity of this recipient, for the links this email carries, when their
	// click consent allows it. Analytics identification is a nicety: a mint
	// failure is logged and the email goes out without it, never at the cost of
	// the send.
	var identifyToken string
	var identifyAllowedHosts []string
	if decision.Identify {
		var identifyErr error
		identifyToken, identifyAllowedHosts, identifyErr = mintIdentifyToken(email, contactID, workspaceSecretKey, webAnalytics)
		if identifyErr != nil {
			s.logger.WithFields(map[string]interface{}{
				"broadcast_id": broadcast.ID,
				"workspace_id": workspaceID,
				"recipient":    email,
				"error":        identifyErr.Error(),
			}).Warn("Failed to mint web analytics identity token, sending without it")
		}
	}

	trackingSettings := notifuse_mjml.TrackingSettings{
		Endpoint:             endpoint,
		UTMSource:            utmParams.Source,
		UTMMedium:            utmParams.Medium,
		UTMCampaign:          utmParams.Campaign,
		UTMContent:           utmParams.Content,
		UTMTerm:              utmParams.Term,
		WorkspaceID:          workspaceID,
		MessageID:            messageID,
		IdentifyToken:        identifyToken,
		IdentifyAllowedHosts: identifyAllowedHosts,
		SigningKey:           domain.TrackingSigningKey(workspaceSecretKey),
	}
	decision.Apply(&trackingSettings)

	// Resolve language variant
	emailContent := template.ResolveEmailContent(contactLanguage, workspaceDefaultLanguage)
	if emailContent == nil {
		return NewBroadcastError(ErrCodeTemplateCompile, "email content not available after language resolution", true, nil)
	}

	// Compile template with the provided data
	compileReq := notifuse_mjml.CompileTemplateRequest{
		WorkspaceID:      workspaceID,
		MessageID:        messageID,
		TemplateData:     data,
		TrackingSettings: trackingSettings,
	}
	// Wires the resolved variant's tree/source + its inbox-preview override.
	emailContent.ApplyToCompileRequest(&compileReq, nil)
	compiledTemplate, err := notifuse_mjml.CompileTemplate(compileReq)

	if err != nil {
		s.logger.WithFields(map[string]interface{}{
			"broadcast_id": broadcast.ID,
			"workspace_id": workspaceID,
			"recipient":    email,
			"template_id":  template.ID,
			"error":        err.Error(),
		}).Error("Failed to compile template")
		return NewBroadcastError(ErrCodeTemplateCompile, "failed to compile template", true, err)
	}

	if !compiledTemplate.Success || compiledTemplate.HTML == nil {
		errMsg := "Template compilation failed"
		if compiledTemplate.Error != nil {
			errMsg = compiledTemplate.Error.Message
		}
		s.logger.WithFields(map[string]interface{}{
			"broadcast_id": broadcast.ID,
			"workspace_id": workspaceID,
			"recipient":    email,
			"template_id":  template.ID,
			"error":        errMsg,
		}).Error("Failed to generate HTML from template")
		return NewBroadcastError(ErrCodeTemplateCompile, errMsg, true, nil)
	}

	if compiledTemplate.TextError != "" {
		s.logger.WithFields(map[string]interface{}{
			"broadcast_id":     broadcast.ID,
			"workspace_id":     workspaceID,
			"template_id":      template.ID,
			"template_version": template.Version,
			"error":            compiledTemplate.TextError,
		}).Warn("Custom text version could not be used, sending the automatic one")
	}

	// The variation's sender wins over the template's; a chosen sender that has gone is an
	// error rather than the default sender.
	emailSender, senderErr := emailProvider.ResolveSender(broadcast.VariationSenderID(template.ID), emailContent.SenderID)
	if senderErr != nil {
		s.logger.WithFields(map[string]interface{}{
			"broadcast_id":       broadcast.ID,
			"workspace_id":       workspaceID,
			"sender_id":          broadcast.VariationSenderID(template.ID),
			"template_sender_id": emailContent.SenderID,
			"recipient":          email,
			"error":              senderErr.Error(),
		}).Error("Sender not found")
		return NewBroadcastError(ErrCodeSenderNotFound, "sender not found", true, senderErr)
	}

	// Process subject line through Liquid templating if it contains Liquid tags
	processedSubject, err := notifuse_mjml.ProcessLiquidTemplate(
		emailContent.Subject,
		data,
		"email_subject",
	)
	if err != nil {
		s.logger.WithFields(map[string]interface{}{
			"broadcast_id": broadcast.ID,
			"workspace_id": workspaceID,
			"recipient":    email,
			"subject":      emailContent.Subject,
			"error":        err.Error(),
		}).Error("Failed to process subject line with Liquid templating")
		return NewBroadcastError(ErrCodeTemplateCompile, "failed to process subject with Liquid", true, err)
	}

	// Create SendEmailProviderRequest
	emailRequest := domain.SendEmailProviderRequest{
		WorkspaceID:   workspaceID,
		IntegrationID: integrationID,
		MessageID:     messageID,
		FromAddress:   emailSender.Email,
		FromName:      emailSender.Name,
		To:            email,
		Subject:       processedSubject,
		Content:       *compiledTemplate.HTML,
		TextContent:   compiledTemplate.CustomText(),
		Provider:      emailProvider,
		EmailOptions: domain.EmailOptions{
			ReplyTo: emailContent.ReplyTo,
		},
	}

	emailRequest.EmailOptions.ListUnsubscribeURL = broadcast.ListUnsubscribeURL(data)

	// Now send email directly using compiled HTML rather than passing template to broadcastRepo
	// Note: Context is checked by SendEmail; in rare cancellation cases we may complete
	// template compilation (~50-100ms) before detecting cancellation. This is acceptable
	// as cancellations are infrequent and the work minimal.
	err = s.emailService.SendEmail(ctx, emailRequest, true)

	if err != nil {
		// Record failure in circuit breaker
		if s.circuitBreaker != nil {
			s.circuitBreaker.RecordFailure(err)
		}

		s.logger.WithFields(map[string]interface{}{
			"broadcast_id": broadcast.ID,
			"workspace_id": workspaceID,
			"recipient":    email,
			"error":        err.Error(),
		}).Error("Failed to send message")
		return NewBroadcastError(ErrCodeSendFailed, "failed to send message", true, err)
	}

	// Record success in circuit breaker
	if s.circuitBreaker != nil {
		s.circuitBreaker.RecordSuccess()
	}

	s.logger.WithFields(map[string]interface{}{
		"broadcast_id": broadcast.ID,
		"workspace_id": workspaceID,
		"recipient":    email,
	}).Debug("Message sent successfully")

	return nil
}

// SendBatch sends messages to a batch of recipients
func (s *messageSender) SendBatch(ctx context.Context, workspaceID string, integrationID string, workspaceSecretKey string, endpoint string, websiteURL string, trackingPolicy domain.EmailTrackingPolicy, webAnalytics *domain.WebAnalyticsSettings, broadcastID string, recipients []*domain.ContactWithList,
	templates map[string]*domain.Template, emailProvider *domain.EmailProvider, timeoutAt time.Time, workspaceDefaultLanguage string) (sent int, failed int, err error) {

	// Track specific error types for better reporting
	errorCounts := map[string]int{
		"template_not_found":    0,
		"template_data_failed":  0,
		"send_failed":           0,
		"empty_email":           0,
		"context_cancelled":     0,
		"recipient_feed_failed": 0,
		"recipient_skipped":     0,
	}
	var firstError error

	defer func() {
		s.logger.WithFields(map[string]interface{}{
			"broadcast_id": broadcastID,
			"workspace_id": workspaceID,
			"total":        len(recipients),
			"sent":         sent,
			"failed":       failed,
		}).Info("Batch send completed")
	}()

	// Check if we have any recipients
	if len(recipients) == 0 {
		return 0, 0, nil
	}

	// Check circuit breaker
	if s.circuitBreaker != nil && s.circuitBreaker.IsOpen() {
		lastError := s.circuitBreaker.GetLastError()
		logFields := map[string]interface{}{
			"broadcast_id": broadcastID,
			"workspace_id": workspaceID,
			"recipients":   len(recipients),
		}
		if lastError != nil {
			logFields["last_error"] = lastError.Error()
		}
		s.logger.WithFields(logFields).Warn("Circuit breaker open, skipping batch")
		return 0, 0, NewBroadcastError(ErrCodeCircuitOpen, "circuit breaker is open", true, lastError)
	}

	// Get the broadcast to determine variations and templates
	broadcast, err := s.broadcastRepo.GetBroadcast(ctx, workspaceID, broadcastID)
	if err != nil {
		s.logger.WithFields(map[string]interface{}{
			"broadcast_id": broadcastID,
			"workspace_id": workspaceID,
			"error":        err.Error(),
		}).Error("Failed to get broadcast for sending")
		return 0, 0, NewBroadcastError(ErrCodeBroadcastNotFound, "broadcast not found", false, err)
	}
	if broadcast == nil {
		// Defensive: repository returned nil without error
		s.logger.WithFields(map[string]interface{}{
			"broadcast_id": broadcastID,
			"workspace_id": workspaceID,
		}).Error("Nil broadcast returned from repository")
		return 0, 0, NewBroadcastError(ErrCodeBroadcastNotFound, "broadcast not found", false, fmt.Errorf("nil broadcast"))
	}

	// A sender chosen on a variation that has left the integration stops the batch before
	// any recipient: the broadcast pauses and the batch is sent once the sender is fixed.
	if senderErr := findUnavailableVariationSender(broadcast, templates, emailProvider); senderErr != nil {
		return 0, 0, senderErr
	}

	// Ensure UTM parameters is non-nil for downstream usage
	if broadcast.UTMParameters == nil {
		broadcast.UTMParameters = &domain.UTMParameters{}
	}

	// Log rate limiting configuration for this broadcast
	integrationRateLimit := emailProvider.RateLimitPerMinute
	if integrationRateLimit <= 0 {
		integrationRateLimit = s.config.DefaultRateLimit
	}

	s.logger.WithFields(map[string]interface{}{
		"broadcast_id":           broadcastID,
		"workspace_id":           workspaceID,
		"integration_rate_limit": integrationRateLimit,
		"recipients":             len(recipients),
	}).Info("Starting batch send with rate limiting")

	// Draw each recipient's variation once, before anything is counted, so that the
	// companies are read for the content each recipient is really sent, in one read.
	chosenIDs := make([]string, len(recipients))
	chosen := make([]*domain.Template, len(recipients))
	for i, contactWithList := range recipients {
		if contactWithList == nil || contactWithList.Contact == nil || contactWithList.Contact.Email == "" {
			continue
		}
		chosenIDs[i] = legacyVariationTemplateID(broadcast, contactWithList.Contact)
		chosen[i] = templates[chosenIDs[i]]
	}
	companies, concerned, fellBack := loadBatchCompanies(ctx, s.companyReader, s.logger, workspaceID, recipients, chosen, workspaceDefaultLanguage, timeoutAt)
	// Sent recipients whose content shows companies, sent without them
	companiesFallback := 0
	defer func() {
		recordCompaniesFallback(ctx, companiesFallback)
		if companiesFallback > 0 {
			s.logger.WithFields(map[string]interface{}{
				"broadcast_id":       broadcastID,
				"workspace_id":       workspaceID,
				"companies_fallback": companiesFallback,
			}).Debug("Batch recipients sent without their companies")
		}
	}()

	// Send to each recipient
	for i, contactWithList := range recipients {
		// Extract the contact from the ContactWithList
		contact := contactWithList.Contact

		// Skip empty emails (shouldn't happen, but just in case)
		if contact == nil || contact.Email == "" {
			failed++
			errorCounts["empty_email"]++
			if firstError == nil {
				firstError = fmt.Errorf("contact has empty email")
			}
			continue
		}

		// Check time-based timeout instead of context cancellation
		if time.Now().After(timeoutAt) {
			// Note: This is NOT an error - just time limit reached
			s.logger.WithField("broadcast_id", broadcastID).Info("Time limit reached in batch processing")
			return sent, failed, nil // Return current progress, no error
		}

		// The variation drawn for this contact above
		templateID := chosenIDs[i]

		// Skip if no template ID was found or template is missing
		if templateID == "" || templates[templateID] == nil {
			s.logger.WithFields(map[string]interface{}{
				"broadcast_id": broadcastID,
				"workspace_id": workspaceID,
				"recipient":    contact.Email,
			}).Error("No template found for recipient")
			failed++
			errorCounts["template_not_found"]++
			if firstError == nil {
				firstError = fmt.Errorf("template not found for template_id: %s", templateID)
			}
			continue
		}

		// Generate a unique message ID for tracking
		messageID := generateMessageID(workspaceID)

		// Default utm_content on a per-recipient copy before building the tracking
		// settings, so this recipient's template data carries their own variant and
		// the shared broadcast is never mutated across recipients.
		utmParams := *broadcast.UTMParameters
		if utmParams.Content == "" {
			utmParams.Content = templateID
		}

		// Deliberately no identity token on these settings: they are handed to
		// BuildTemplateData alone, which reads the endpoint and the UTM fields and
		// never looks at IdentifyToken. The settings the link rewriter actually
		// sees are built inside SendToRecipient below, which mints this
		// recipient's own token there. Minting a second one here would encrypt a
		// live per-recipient credential once more per contact in the send loop and
		// park it in a struct nothing reads.
		//
		// The tracking decision is applied before BuildTemplateData, which leaves
		// tracking_opens_url empty for a recipient whose opens are not tracked.
		decision := domain.ResolveEmailTracking(trackingPolicy, contact, broadcast.TrackingMode)
		trackingSettings := notifuse_mjml.TrackingSettings{
			Endpoint:    endpoint,
			UTMSource:   utmParams.Source,
			UTMMedium:   utmParams.Medium,
			UTMCampaign: utmParams.Campaign,
			UTMContent:  utmParams.Content,
			UTMTerm:     utmParams.Term,
			WorkspaceID: workspaceID,
			MessageID:   messageID,
		}
		decision.Apply(&trackingSettings)

		// Build the template data with all options
		req := domain.TemplateDataRequest{
			WorkspaceID:         workspaceID,
			WorkspaceSecretKey:  workspaceSecretKey,
			WorkspaceWebsiteURL: websiteURL,
			ContactWithList:     *contactWithList,
			MessageID:           messageID,
			TrackingSettings:    trackingSettings,
			Broadcast:           broadcast,
			WebVersion:          true,
		}
		recipientData, err := domain.BuildTemplateData(req)
		if err != nil {
			s.logger.WithFields(map[string]interface{}{
				"broadcast_id": broadcastID,
				"workspace_id": workspaceID,
				"recipient":    contact.Email,
				"error":        err.Error(),
			}).Error("Failed to build template data")
			failed++
			errorCounts["template_data_failed"]++
			if firstError == nil {
				firstError = fmt.Errorf("template data build failed: %w", err)
			}
			continue
		}
		domain.AddCompaniesToTemplateData(recipientData, companies[contact.ID])

		// Note: global_feed data is now injected by BuildTemplateData (domain/template.go)

		// Fetch recipient feed if configured and enabled
		if broadcast.DataFeed != nil && broadcast.DataFeed.RecipientFeed != nil && broadcast.DataFeed.RecipientFeed.Enabled && s.dataFeedFetcher != nil {
			// Build the recipient feed payload
			payload := &domain.RecipientFeedRequestPayload{
				Contact: domain.BuildRecipientFeedContact(contact),
				List: domain.RecipientFeedList{
					ID:   contactWithList.ListID,
					Name: contactWithList.ListName,
				},
				Broadcast: domain.RecipientFeedBroadcast{
					ID:   broadcast.ID,
					Name: broadcast.Name,
				},
				Workspace: domain.RecipientFeedWorkspace{
					ID: workspaceID,
				},
			}

			feedData, feedErr := s.dataFeedFetcher.FetchRecipient(ctx, broadcast.DataFeed.RecipientFeed, payload)
			if feedErr != nil {
				// Feed failed after retries - pause broadcast immediately
				// If feed data is configured, it's mandatory - no skipping, no sending without data
				s.logger.WithFields(map[string]interface{}{
					"broadcast_id": broadcastID,
					"workspace_id": workspaceID,
					"recipient":    contact.Email,
					"error":        feedErr.Error(),
				}).Error("Recipient feed fetch failed, pausing broadcast")

				return sent, failed, fmt.Errorf("%w: recipient feed failed for %s: %v",
					ErrBroadcastShouldPause, contact.Email, feedErr)
			}

			// Success - add feed data to template context
			recipientData["recipient_feed"] = feedData
		}

		// Extract contact language for variant resolution
		contactLanguage := recipientLanguage(contact)

		// Send to the recipient
		err = s.sendToRecipient(ctx, workspaceID, integrationID, workspaceSecretKey, endpoint, decision, webAnalytics, broadcast, messageID, contact.Email, contact.ID, templates[templateID], recipientData, emailProvider, timeoutAt, contactLanguage, workspaceDefaultLanguage)
		if err != nil {
			// SendToRecipient already logs errors
			failed++
			errorCounts["send_failed"]++
			if firstError == nil {
				firstError = fmt.Errorf("send failed: %w", err)
			}
		} else {
			sent++
			if fellBack && concerned[contact.ID] {
				companiesFallback++
			}
		}

		now := time.Now().UTC()
		listID := broadcast.Audience.List
		message := &domain.MessageHistory{
			ID:              messageID,
			ContactEmail:    contact.Email,
			ContactID:       contact.IDPointer(),
			BroadcastID:     &broadcastID,
			ListID:          &listID,
			TemplateID:      templateID,
			TemplateVersion: templates[templateID].Version,
			Channel:         "email",
			MessageData: domain.MessageData{
				Data: recipientData,
			},
			SentAt:    now,
			CreatedAt: now,
			UpdatedAt: now,
		}
		message.OpensTracked, message.ClicksTracked = decision.TrackedFlags()

		if err != nil {
			message.FailedAt = &now
			errStr := fmt.Sprintf("%.255s", err.Error())
			message.StatusInfo = &errStr
		}

		// Record the message
		if err := s.messageHistoryRepo.Create(ctx, workspaceID, workspaceSecretKey, message); err != nil {
			s.logger.WithFields(map[string]interface{}{
				"broadcast_id": broadcastID,
				"workspace_id": workspaceID,
				"recipient":    contact.Email,
				"message_id":   messageID,
				"error":        err.Error(),
			}).Warn("Failed to record message history, but email was sent")
			// Don't return an error here since the message was already sent successfully
		} else {
			s.logger.WithFields(map[string]interface{}{
				"broadcast_id": broadcastID,
				"workspace_id": workspaceID,
				"recipient":    contact.Email,
				"message_id":   messageID,
			}).Debug("Message history recorded successfully")
		}
	}

	// Record success/failure in circuit breaker based on overall success rate
	if s.circuitBreaker != nil {
		if failed > sent {
			// Create detailed error message with breakdown
			var errorDetails []string
			for errorType, count := range errorCounts {
				if count > 0 {
					errorDetails = append(errorDetails, fmt.Sprintf("%s: %d", errorType, count))
				}
			}

			var detailedError error
			if len(errorDetails) > 0 {
				detailedError = fmt.Errorf("batch send failed (sent: %d, failed: %d) - errors: %s. First error: %v",
					sent, failed, strings.Join(errorDetails, ", "), firstError)
			} else {
				detailedError = fmt.Errorf("batch send failed (sent: %d, failed: %d). First error: %v",
					sent, failed, firstError)
			}

			s.circuitBreaker.RecordFailure(detailedError)
		} else if sent > 0 {
			s.circuitBreaker.RecordSuccess()
		}
	}

	return sent, failed, nil
}

// generateMessageID creates a unique message ID for tracking
func generateMessageID(workspaceID string) string {
	return fmt.Sprintf("%s_%s", workspaceID, uuid.New().String())
}

// legacyVariationTemplateID is the variation a recipient of the direct sender gets: the
// winner once chosen, a random variation during an A/B test, otherwise the first one.
func legacyVariationTemplateID(broadcast *domain.Broadcast, contact *domain.Contact) string {
	if broadcast.WinningTemplate != nil {
		return *broadcast.WinningTemplate
	}
	variations := broadcast.TestSettings.Variations
	if len(variations) == 0 {
		return ""
	}
	if !broadcast.TestSettings.Enabled {
		return variations[0].TemplateID
	}
	if r, err := crand.Int(crand.Reader, big.NewInt(int64(len(variations)))); err == nil {
		return variations[int(r.Int64())].TemplateID
	}
	// Fallback: deterministic mapping if randomness fails
	return variations[int(contact.Email[0])%len(variations)].TemplateID
}
