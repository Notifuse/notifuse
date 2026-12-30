package service

import (
	"context"
	"errors"
	"fmt"
	"html"
	"net/url"
	"strings"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/pkg/logger"
	"github.com/Notifuse/notifuse/pkg/tracing"
	"github.com/Notifuse/notifuse/pkg/trackingtoken"
	"github.com/google/uuid"
	"go.opencensus.io/trace"
)

type EmailService struct {
	// brandName returns the instance brand for the provider test email; nil means Notifuse.
	brandName func() string
	// engagement records what the contact does themselves (data retention); nil records nothing.
	engagement *EngagementRecorder
	// companyReader reads the companies templates show (contact.company, contact.companies)
	companyReader    domain.TemplateCompanyReader
	logger           logger.Logger
	authService      domain.AuthService
	secretKey        string
	isDemo           bool
	workspaceRepo    domain.WorkspaceRepository
	templateRepo     domain.TemplateRepository
	templateService  domain.TemplateService
	messageRepo      domain.MessageHistoryRepository
	httpClient       domain.HTTPClient
	webhookEndpoint  string
	apiEndpoint      string
	smtpService      domain.EmailProviderService
	sesService       domain.EmailProviderService
	sparkPostService domain.EmailProviderService
	postmarkService  domain.EmailProviderService
	mailgunService   domain.EmailProviderService
	mailjetService   domain.EmailProviderService
	sendGridService  domain.EmailProviderService
	// dkimKeys resolves the key SMTP sends are signed with; nil signs nothing.
	dkimKeys *DKIMKeyStore
	// interactions records the opens and the clicks; nil records them as before.
	interactions domain.SendInteractions
}

// SetSendInteractions makes the sending engine record the opens and the clicks.
func (s *EmailService) SetSendInteractions(interactions domain.SendInteractions) {
	s.interactions = interactions
}

// SetBrandName supplies the instance brand the provider test email names. It is read at each
// send, so a brand or licence change needs no restart.
func (s *EmailService) SetBrandName(brandName func() string) {
	s.brandName = brandName
}

// SetDKIMKeyStore makes SendEmail sign the emails of the providers Notifuse signs for
// with the key of the sender's domain. DKIMService must share the same store.
func (s *EmailService) SetDKIMKeyStore(store *DKIMKeyStore) {
	s.dkimKeys = store
}

// NewEmailService creates a new EmailService instance
func NewEmailService(
	logger logger.Logger,
	authService domain.AuthService,
	secretKey string,
	isDemo bool,
	workspaceRepo domain.WorkspaceRepository,
	templateRepo domain.TemplateRepository,
	templateService domain.TemplateService,
	messageRepo domain.MessageHistoryRepository,
	httpClient domain.HTTPClient,
	webhookEndpoint string,
	apiEndpoint string,
	templateCompanyReader domain.TemplateCompanyReader,
) *EmailService {
	// Initialize OAuth2 token service for SMTP OAuth2 support
	oauth2TokenService := NewOAuth2TokenService(logger)

	// Initialize provider services
	smtpService := NewSMTPServiceWithOAuth2(logger, oauth2TokenService)
	sesService := NewSESService(authService, logger)
	sparkPostService := NewSparkPostService(httpClient, authService, logger)
	postmarkService := NewPostmarkService(httpClient, authService, logger)
	mailgunService := NewMailgunService(httpClient, authService, logger, webhookEndpoint)
	mailjetService := NewMailjetService(httpClient, authService, logger)
	sendGridService := NewSendGridService(httpClient, authService, logger)

	return &EmailService{
		companyReader:    templateCompanyReader,
		logger:           logger,
		authService:      authService,
		secretKey:        secretKey,
		isDemo:           isDemo,
		workspaceRepo:    workspaceRepo,
		templateRepo:     templateRepo,
		templateService:  templateService,
		messageRepo:      messageRepo,
		httpClient:       httpClient,
		webhookEndpoint:  webhookEndpoint,
		apiEndpoint:      apiEndpoint,
		smtpService:      smtpService,
		sesService:       sesService,
		sparkPostService: sparkPostService,
		postmarkService:  postmarkService,
		mailgunService:   mailgunService,
		mailjetService:   mailjetService,
		sendGridService:  sendGridService,
	}
}

// TestEmailProvider sends a test email to verify the provider configuration works
func (s *EmailService) TestEmailProvider(ctx context.Context, workspaceID string, integrationID string, provider domain.EmailProvider, to string) error {
	ctx, span := tracing.StartServiceSpan(ctx, "EmailService", "TestEmailProvider")
	defer tracing.EndSpan(span, nil)

	// Authenticate user
	ctx, _, userWorkspace, err := s.authService.AuthenticateUserForWorkspace(ctx, workspaceID)
	if err != nil {
		tracing.MarkSpanError(ctx, err)
		return err
	}

	// Testing a provider is configuring one: the request carries the provider's
	// settings and is completed with the saved integration's. It takes the role
	// that creates and updates integrations (platform admins are synthesized as
	// owners), as SECURITY.md describes for provider settings.
	//
	// Not logged: a denial is the caller's error, not ours.
	if userWorkspace.Role != "owner" {
		err := &domain.ErrUnauthorized{Message: "user is not an owner of the workspace"}
		tracing.MarkSpanError(ctx, err)
		return err
	}

	// Fill in credentials the client could not send. Workspaces do not serve
	// decrypted credentials, so a client testing a SAVED integration posts blanks
	// — and a test that authenticates with an empty key fails against
	// configuration that works, which accuses the wrong thing.
	//
	// Skipped when no integration is named: the provider is not saved yet, so the
	// client still holds whatever it typed and there is nothing to fill from.
	if integrationID != "" {
		if workspace, wsErr := s.workspaceRepo.GetByID(ctx, workspaceID); wsErr == nil && workspace != nil {
			if stored := workspace.GetIntegrationByID(integrationID); stored != nil {
				hydrateEmailProviderCredentials(&provider, &stored.EmailProvider)
			}
		}
		// A lookup failure is deliberately not fatal: the test then runs with
		// whatever the client sent and fails on its own terms, which is a clearer
		// report than an error about loading a workspace.
	}

	// Validate the provider has the required fields
	if len(provider.Senders) == 0 {
		return fmt.Errorf("at least one sender is required for the provider")
	}

	// Use the first sender in the list
	defaultSender := provider.Senders[0]

	// Ensure sender has ID
	if defaultSender.ID == "" {
		defaultSender.ID = uuid.New().String()
		provider.Senders[0] = defaultSender
	}

	// Generate email content
	brand := "Notifuse"
	if s.brandName != nil {
		if name := s.brandName(); name != "" {
			brand = name
		}
	}
	subject := brand + ": Test Email Provider"
	escaped := html.EscapeString(brand)
	content := "<h1>" + escaped + ": Test Email Provider</h1><p>This is a test email from " + escaped + ". Your provider is working!</p>"

	// Send email with the provider details
	messageID := uuid.New().String()

	// Create SendEmailProviderRequest for testing
	request := domain.SendEmailProviderRequest{
		WorkspaceID:   workspaceID,
		IntegrationID: "test-integration", // For testing purposes
		MessageID:     messageID,
		FromAddress:   defaultSender.Email,
		FromName:      defaultSender.Name,
		To:            to,
		Subject:       subject,
		Content:       content,
		Provider:      &provider,
		EmailOptions: domain.EmailOptions{
			ReplyTo: "",
			CC:      nil,
			BCC:     nil,
		},
	}

	err = s.SendEmail(ctx, request, false)

	if err != nil {
		tracing.MarkSpanError(ctx, err)
		return fmt.Errorf("failed to test provider: %w", err)
	}

	return nil
}

// SendEmail sends an email using the specified provider
func (s *EmailService) SendEmail(ctx context.Context, request domain.SendEmailProviderRequest, isMarketing bool) error {
	if s.isDemo {
		return nil
	}

	if err := s.prepareProviderRequest(ctx, &request); err != nil {
		return err
	}

	// Get the appropriate provider service
	providerService, err := s.getProviderService(request.Provider.Kind)
	if err != nil {
		return err
	}

	// Delegate to the provider-specific implementation
	return providerService.SendEmail(ctx, request)
}

// getProviderService returns the appropriate email provider service based on provider kind
func (s *EmailService) getProviderService(providerKind domain.EmailProviderKind) (domain.EmailProviderService, error) {
	switch providerKind {
	case domain.EmailProviderKindSMTP:
		return s.smtpService, nil
	case domain.EmailProviderKindSES:
		return s.sesService, nil
	case domain.EmailProviderKindSparkPost:
		return s.sparkPostService, nil
	case domain.EmailProviderKindPostmark:
		return s.postmarkService, nil
	case domain.EmailProviderKindMailgun:
		return s.mailgunService, nil
	case domain.EmailProviderKindMailjet:
		return s.mailjetService, nil
	case domain.EmailProviderKindSendGrid:
		return s.sendGridService, nil
	default:
		return nil, fmt.Errorf("unsupported provider kind: %s", providerKind)
	}
}

// maxRecordedClickedURLLength bounds the destination URLs persisted in clicked_links
const maxRecordedClickedURLLength = domain.MaxClickedURLLength

// failureStatusWriteTimeout bounds the write that records a provider failure on the message.
// It runs detached from the request, so it needs a deadline of its own.
const failureStatusWriteTimeout = 5 * time.Second

// VisitLink records a click on a tracked link. ownHosts are the instance's hosts as the
// click route knows them, each a host[:port] value: the request's Host, the last
// forwarded hosts of each of X-Forwarded-Host and Forwarded, the API endpoint's host and
// the workspace's custom endpoint host. verified says the token was signed by the workspace, so the email really
// carried clickedURL; see MessageHistoryRepository.SetClicked.
func (s *EmailService) VisitLink(ctx context.Context, messageID string, workspaceID string, clickedURL string, ownHosts []string, verified bool) error {
	// find the message by id
	now := time.Now()
	recorded := sanitizeClickedURL(clickedURL, ownHosts)
	if s.interactions != nil {
		if err := s.interactions.RecordClick(ctx, workspaceID, messageID, recorded, verified); err != nil {
			s.logger.Error(err.Error())
			return fmt.Errorf("failed to record a click: %w", err)
		}
		return nil
	}
	err := s.messageRepo.SetClicked(ctx, workspaceID, messageID, now, recorded, verified)
	if err != nil {
		s.logger.Error(err.Error())
		return fmt.Errorf("failed to set clicked: %w", err)
	}

	// A click is the contact's own action, and counts for the engagement clock, when its
	// token is verified (a forged click URL proves nothing) and it leads to a real
	// destination. A link back to the instance (unsubscribe, preferences, web version)
	// records no destination: an unsubscribe is an opposition, not an interest.
	if verified && recorded != "" {
		s.engagement.TouchForMessage(ctx, workspaceID, messageID, now)
	}

	return nil
}

// sanitizeClickedURL decides whether a clicked destination URL may be recorded
// per-link; it returns "" (aggregate-only) when the URL is not a plausible
// http(s) destination or when it points back at the instance: all links of one
// email (tracking redirect, unsubscribe, notification center, web version) are
// built from the same send-time endpoint, and the unsubscribe and notification
// center ones embed the recipient's raw email address, which must not be
// persisted in clicked_links keys, nor start an automation on any link.
//
// The request's Host is that send-time endpoint when nothing rewrites it, and
// stays right after the workspace endpoint is reconfigured. Behind a reverse
// proxy that forwards its upstream name as Host, the forwarded host is, and with
// no forwarded header the API endpoint or the workspace's current custom domain
// is, unless the email was sent before the one it used changed. A link whose
// hostname is any of ownHosts is left out, on any port: a client adding its own
// forwarded value can only leave out more of its own clicks, never get a link
// back to the Host it reached recorded.
//
// It also strips the web analytics identity token from the URLs it does keep.
// A recorded URL becomes a JSONB *key* in clicked_links and per-link reporting
// aggregates those keys across a broadcast, but the token is minted per
// recipient over a fresh random nonce: left in place it would turn one row per
// link into one row per recipient, and persist a bearer identity credential in
// the workspace database — the same two hazards the own-host check avoids
// for the unsubscribe links.
func sanitizeClickedURL(clickedURL string, ownHosts []string) string {
	// The destination is read as the click route reads it: a leading space or a stray
	// '%' (https://shop.com/50%off) makes net/url refuse a link that browsers open and
	// the route redirects to. A host holding a '%' is refused there, so a
	// "click.example.com%" host cannot slip past the own-host check.
	s, parsed := trackingtoken.ParseLenient(clickedURL)
	if parsed == nil || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return ""
	}

	// The recorded key is the link as written, never the repaired form: it is what the
	// template ships, and what per-link reporting and segment filters match against.
	// Only a link net/url refuses as written is keyed by its preprocessed form. One it
	// reads as it is, a trailing space included, keeps the key it was always recorded
	// under: a broadcast sent before the upgrade, whose links TrackLinks minted with the
	// space, keeps a single row per link in its stats. Emails sent since are minted
	// trimmed, so their clicks were never recorded under the old key.
	key := clickedURL
	if _, err := url.Parse(clickedURL); err != nil {
		key = s
	}

	// Hostnames are compared as HostOf writes them, lowercase and in Punycode, so a
	// link written in Unicode matches the endpoint host the route was given.
	linkHost := trackingtoken.HostOf(parsed.Scheme + "://" + parsed.Host)
	for _, host := range ownHosts {
		if trackingtoken.SameHostname(linkHost, trackingtoken.HostOf(host)) {
			return ""
		}
	}

	// The parameter name has to be the one notifuse_mjml WRITES onto a tracked
	// link, not a copy of the literal: a second definition drifting from the
	// first would silently stop matching, and the per-recipient credential the
	// strip exists to remove would become a clicked_links JSONB key.
	recorded := stripQueryParam(key, domain.WebIdentifyQueryParam)

	// The cap is measured on what we are about to persist, not on what arrived:
	// it exists to bound the clicked_links key, and the token adds ~150
	// characters that never reach that key. Checking the raw URL first would
	// drop an otherwise recordable click for the length of a parameter this
	// function has just removed.
	if len(recorded) > maxRecordedClickedURLLength {
		return ""
	}

	return recorded
}

// stripQueryParam removes every occurrence of one query parameter from a URL,
// working on the raw string rather than re-serialising a parsed url.URL. A
// template link can reach here still carrying an unrendered Liquid placeholder,
// and url.URL.String() would percent-escape its braces and spaces — recording a
// link under a key that no longer matches the one the template ships. Raw
// surgery also keeps parameter order, the fragment, userinfo and the port
// exactly as they were, and leaves URLs without the parameter byte-identical,
// so keys recorded before this existed keep aggregating with new ones.
func stripQueryParam(rawURL string, name string) string {
	// The query is what sits between the first '?' and the fragment. Anything
	// after '#' stays untouched: a token there is not what the SDK reads, and
	// the fragment never reaches the customer's server anyway.
	head, fragment := rawURL, ""
	if hash := strings.IndexByte(rawURL, '#'); hash >= 0 {
		head, fragment = rawURL[:hash], rawURL[hash:]
	}

	mark := strings.IndexByte(head, '?')
	if mark < 0 {
		return rawURL
	}

	base, query := head[:mark], head[mark+1:]
	pairs := strings.Split(query, "&")
	kept := make([]string, 0, len(pairs))
	for _, pair := range pairs {
		key := pair
		if eq := strings.IndexByte(pair, '='); eq >= 0 {
			key = pair[:eq]
		}
		if key == name {
			continue
		}
		kept = append(kept, pair)
	}

	if len(kept) == len(pairs) {
		return rawURL
	}
	if len(kept) == 0 {
		// The '?' goes with the last parameter: a link that carried nothing but
		// the token must record as the bare destination, not as "…/product?".
		return base + fragment
	}

	return base + "?" + strings.Join(kept, "&") + fragment
}

func (s *EmailService) OpenEmail(ctx context.Context, messageID string, workspaceID string) error {
	if s.interactions != nil {
		if err := s.interactions.RecordOpen(ctx, workspaceID, messageID); err != nil {
			return fmt.Errorf("failed to record an open: %w", err)
		}
		return nil
	}
	// find the message by id
	err := s.messageRepo.SetOpened(ctx, workspaceID, messageID, time.Now())
	if err != nil {
		return fmt.Errorf("failed to update message opened: %w", err)
	}
	return nil
}

// SendEmailForTemplate handles sending through the email channel
func (s *EmailService) SendEmailForTemplate(ctx context.Context, request domain.SendEmailRequest) error {
	ctx, span := tracing.StartServiceSpan(ctx, "EmailService", "SendEmailForTemplate")
	defer span.End()

	// Validate request
	if err := request.Validate(); err != nil {
		return fmt.Errorf("invalid request: %w", err)
	}

	span.AddAttributes(
		trace.StringAttribute("workspace", request.WorkspaceID),
		trace.StringAttribute("message_id", request.MessageID),
		trace.StringAttribute("contact.email", request.Contact.Email),
		trace.StringAttribute("template_id", request.TemplateConfig.TemplateID),
	)

	s.logger.WithFields(map[string]interface{}{
		"workspace":   request.WorkspaceID,
		"message_id":  request.MessageID,
		"contact":     request.Contact.Email,
		"template_id": request.TemplateConfig.TemplateID,
	}).Debug("Preparing to send email notification")

	email, err := s.buildTemplateEmail(ctx, request, nil)
	if err != nil {
		return err
	}

	now := time.Now().UTC()

	// Create message history record, with what the compiled HTML tracks
	messageHistory := &domain.MessageHistory{
		ID:                          request.MessageID,
		ExternalID:                  request.ExternalID,
		ContactEmail:                request.Contact.Email,
		ContactID:                   request.Contact.IDPointer(),
		AutomationID:                request.AutomationID,
		TransactionalNotificationID: request.TransactionalNotificationID,
		TemplateID:                  request.TemplateConfig.TemplateID,
		TemplateVersion:             email.TemplateVersion, // the latest when the email was built: the one sent
		Channel:                     "email",
		MessageData:                 email.MessageData,
		ChannelOptions:              email.ChannelOptions,
		OpensTracked:                email.OpensTracked,
		ClicksTracked:               email.ClicksTracked,
		SentAt:                      now,
		CreatedAt:                   now,
		UpdatedAt:                   now,
	}

	// Save to message history. The row is written before the provider call, so that a
	// concurrent send with the same external_id finds the key taken here and sends nothing.
	if err := s.messageRepo.Create(ctx, request.WorkspaceID, email.WorkspaceSecretKey, messageHistory); err != nil {
		var taken *domain.ErrExternalIDTaken
		if errors.As(err, &taken) {
			s.logger.WithFields(map[string]interface{}{
				"message_id":  request.MessageID,
				"external_id": taken.ExternalID,
			}).Info("Another message holds this external_id, not sending")
			return fmt.Errorf("failed to create message history: %w", err)
		}
		s.logger.WithFields(map[string]interface{}{
			"error":      err.Error(),
			"message_id": request.MessageID,
		}).Error("Failed to create message history")

		tracing.MarkSpanError(ctx, err)
		return fmt.Errorf("failed to create message history: %w", err)
	}

	tracing.AddAttribute(ctx, "message_history.created", true)

	// Send the email using the email service
	s.logger.WithFields(map[string]interface{}{
		"to":         request.Contact.Email,
		"from":       email.Request.FromAddress,
		"subject":    email.Request.Subject,
		"message_id": request.MessageID,
	}).Debug("Sending email")

	tracing.AddAttribute(ctx, "email.sending", true)

	err = s.SendEmail(ctx, email.Request, false)

	if err != nil {
		// Record the failure with a targeted status write, not a whole-row update.
		// Create() encrypted message_data on the way in and left this struct
		// holding the plaintext template data, so writing the row back from it
		// would store the blob in clear — and would restore every other column
		// from a copy taken before the send. The queue worker's upsert leaves the
		// same columns alone on a retry for the same reason.
		//
		// The write runs detached from the request: a caller that hung up during the provider
		// call cancelled ctx, and the row would otherwise keep looking like a send in flight.
		// The message keeps its external_id: a replay of the key answers this failed message.
		errorMsg := err.Error()
		statusCtx, cancelStatus := context.WithTimeout(context.WithoutCancel(ctx), failureStatusWriteTimeout)
		updateErr := s.messageRepo.SetStatusesIfNotSet(statusCtx, request.WorkspaceID, []domain.MessageEventUpdate{{
			ID:         request.MessageID,
			Event:      domain.MessageEventFailed,
			Timestamp:  now,
			StatusInfo: &errorMsg,
		}})
		cancelStatus()
		if updateErr != nil {
			s.logger.WithFields(map[string]interface{}{
				"error":      updateErr.Error(),
				"message_id": request.MessageID,
			}).Error("Failed to update message history with error status")

			tracing.AddAttribute(ctx, "message_history.update_error", updateErr.Error())
		}

		s.logger.WithFields(map[string]interface{}{
			"error":      err.Error(),
			"message_id": request.MessageID,
			"to":         request.Contact.Email,
		}).Error("Failed to send email")

		tracing.MarkSpanError(ctx, err)
		tracing.AddAttribute(ctx, "email.error", err.Error())
		return fmt.Errorf("failed to send email: %w", err)
	}

	s.logger.WithFields(map[string]interface{}{
		"message_id": request.MessageID,
		"to":         request.Contact.Email,
	}).Info("Email sent successfully")

	tracing.AddAttribute(ctx, "email.sent", true)
	return nil
}

// SetEngagementRecorder supplies the recorder of the data retention engagement clock.
func (s *EmailService) SetEngagementRecorder(recorder *EngagementRecorder) {
	s.engagement = recorder
}
