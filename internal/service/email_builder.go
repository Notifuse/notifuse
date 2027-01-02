package service

import (
	"context"
	"fmt"
	"strings"
	"time"

	"go.opencensus.io/trace"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service/templatecompanies"
	"github.com/Notifuse/notifuse/pkg/notifuse_mjml"
	"github.com/Notifuse/notifuse/pkg/plaintext"
	"github.com/Notifuse/notifuse/pkg/tracing"
)

// templateEmail is an email rendered for one recipient, with what its history keeps of it.
type templateEmail struct {
	SenderID           string
	Request            domain.SendEmailProviderRequest
	TemplateVersion    int64
	MessageData        domain.MessageData
	ChannelOptions     *domain.ChannelOptions
	OpensTracked       *bool
	ClicksTracked      *bool
	WorkspaceSecretKey string
}

// emailReadError is a failure to read what an email is rendered from. Any other error of a
// rendering comes from the template or its data, and is the same at every try.
type emailReadError struct{ err error }

func (e *emailReadError) Error() string { return e.err.Error() }
func (e *emailReadError) Unwrap() error { return e.err }

// notificationEmailData returns the tracking settings and the template data of an email that
// a transactional notification sends to contact. stored are the notification's own settings,
// and data is what the call gave.
func notificationEmailData(workspace *domain.Workspace, contact *domain.Contact, apiEndpoint, messageID string, stored notifuse_mjml.TrackingSettings, data domain.MapOfAny) (notifuse_mjml.TrackingSettings, domain.MapOfAny, error) {
	// The tracking decision is applied to a copy, before BuildTemplateData, which leaves
	// tracking_opens_url empty when opens are not tracked.
	trackingSettings := recipientTrackingSettings(workspace, contact, stored)

	// Resolve the tracking/base endpoint: custom endpoint if set, else the API endpoint.
	trackingSettings.Endpoint = workspace.Settings.ResolveEndpoint(apiEndpoint)
	trackingSettings.WorkspaceID = workspace.ID
	trackingSettings.MessageID = messageID

	templateData, err := domain.BuildTemplateData(domain.TemplateDataRequest{
		WorkspaceID:         workspace.ID,
		WorkspaceSecretKey:  workspace.Settings.SecretKey,
		WorkspaceWebsiteURL: workspace.Settings.WebsiteURL,
		ContactWithList:     domain.ContactWithList{Contact: contact},
		MessageID:           messageID,
		ProvidedData:        data,
		TrackingSettings:    trackingSettings,
	})
	return trackingSettings, templateData, err
}

// doubleOptinEmailData returns the tracking settings and the template data of the email that
// asks contact to confirm its subscription to a list.
func doubleOptinEmailData(workspace *domain.Workspace, contact *domain.Contact, apiEndpoint, messageID, listID, listName string) (notifuse_mjml.TrackingSettings, domain.MapOfAny, error) {
	// The recipient's consent applies here like on any marketing send.
	// utm_content carries the message ID, an identifier of this recipient on
	// the landing page, so it is left empty (the template ID is used then)
	// when their clicks are not tracked.
	decision := domain.ResolveEmailTracking(workspace.Settings.TrackingPolicy(), contact, "")
	utmContent := messageID
	if !decision.Clicks {
		utmContent = ""
	}
	trackingSettings := notifuse_mjml.TrackingSettings{
		// Custom endpoint if set, else the API endpoint.
		Endpoint:    workspace.Settings.ResolveEndpoint(apiEndpoint),
		UTMSource:   workspace.Settings.WebsiteURL,
		UTMMedium:   "email",
		UTMCampaign: listName,
		UTMContent:  utmContent,
		WorkspaceID: workspace.ID,
		MessageID:   messageID,
	}
	decision.Apply(&trackingSettings)

	templateData, err := domain.BuildTemplateData(domain.TemplateDataRequest{
		WorkspaceID:         workspace.ID,
		WorkspaceSecretKey:  workspace.Settings.SecretKey,
		WorkspaceWebsiteURL: workspace.Settings.WebsiteURL,
		ContactWithList:     domain.ContactWithList{Contact: contact, ListID: listID, ListName: listName},
		MessageID:           messageID,
		TrackingSettings:    trackingSettings,
	})
	return trackingSettings, templateData, err
}

// buildTemplateEmail renders the latest version of a template for the contact of the request.
// It reads and computes only: nothing is written and nothing is sent. workspace is read when
// the caller gives none.
func (s *EmailService) buildTemplateEmail(ctx context.Context, request domain.SendEmailRequest, workspace *domain.Workspace) (*templateEmail, error) {
	// Get the template (mark as system call to bypass authentication)
	systemCtx := context.WithValue(ctx, domain.SystemCallKey, true)
	template, err := s.templateService.GetTemplateByID(systemCtx, request.WorkspaceID, request.TemplateConfig.TemplateID, int64(0))
	if err != nil {
		s.logger.WithFields(map[string]interface{}{
			"error":       err.Error(),
			"template_id": request.TemplateConfig.TemplateID,
		}).Error("Failed to get template")

		tracing.MarkSpanError(ctx, err)
		return nil, &emailReadError{fmt.Errorf("failed to get template: %w", err)}
	}

	// Resolve language variant based on contact's language
	contactLang := ""
	if request.Contact != nil && request.Contact.Language != nil && !request.Contact.Language.IsNull {
		contactLang = request.Contact.Language.String
	}

	// Get workspace to check for custom endpoint URL and default language
	if workspace == nil {
		workspace, err = s.workspaceRepo.GetByID(ctx, request.WorkspaceID)
		if err != nil {
			return nil, &emailReadError{fmt.Errorf("failed to get workspace: %w", err)}
		}
	}

	emailContent := template.ResolveEmailContent(contactLang, workspace.Settings.DefaultLanguage)

	// The contact's companies, when what this send renders shows them: added to the data
	// before the compilation and before the history row, which keeps what was rendered.
	// A read skipped or failed sends without them.
	if request.Contact != nil && request.Contact.ID != "" && emailContent.ReferencesCompanies(request.EmailOptions.Subject, request.EmailOptions.SubjectPreview) {
		deadline, hasDeadline := ctx.Deadline()
		companies, fallback := templatecompanies.Load(ctx, s.companyReader, s.logger, request.WorkspaceID, []string{request.Contact.ID}, deadline, hasDeadline)
		domain.AddCompaniesToTemplateData(request.MessageData.Data, companies[request.Contact.ID])
		trace.FromContext(ctx).AddAttributes(trace.BoolAttribute("companies_fallback", fallback))
	}

	// The sender the send chooses wins over the template's; a chosen sender that is not one
	// of the integration's is an error rather than the default sender.
	emailSender, err := request.EmailProvider.ResolveSender(request.EmailOptions.SenderID, emailContent.SenderID)
	if err != nil {
		return nil, err
	}

	trace.FromContext(ctx).AddAttributes(
		trace.StringAttribute("template.subject", emailContent.Subject),
		trace.StringAttribute("template.from_email", emailSender.Email),
	)

	// set utm_content to the template id if not set
	if request.TrackingSettings.UTMContent == "" {
		request.TrackingSettings.UTMContent = template.ID
	}

	// Resolve the tracking/base endpoint: custom endpoint if set, else the API endpoint.
	endpoint := workspace.Settings.ResolveEndpoint(s.apiEndpoint)

	// Mint the web analytics identity for THIS recipient, so the rebuild below
	// can carry it as one more field: what is not listed in that literal is what
	// gets silently dropped.
	//
	// The gate is the feature being on AND at least one declared destination.
	// The emptiness check is deliberately not delegated: an empty allowlist means
	// "accept beats from any host" to the tracker, and carrying that reading over
	// here would append a contact's identity to every link in the email, whoever
	// it points at. The per-link host match runs later, in TrackLinks, against
	// these same hosts.
	//
	// The third condition is who receives the message. The token names exactly
	// one contact, every tracked link in the body carries that same token, and
	// this send delivers the body to To plus every CC and BCC address — which
	// arrive verbatim from the transactional.send request (and from the SMTP
	// bridge's own headers, see smtp_bridge_handler.go). So a notification
	// configured with a CC would hand each of those inboxes a working, week-long
	// bearer identity for the actual recipient: whoever clicks from there is
	// recorded as that contact, and with the contact bridge on, their web goals
	// become that contact's timeline entries, segment recomputations and
	// automation enrolments. Nothing downstream can tell those clicks apart, so
	// the only safe reading is that a message with additional recipients cannot
	// promise it reaches only the contact it identifies. No token at all costs
	// that send its visit attribution, which is the cheaper failure.
	singleRecipient := len(request.EmailOptions.CC) == 0 && len(request.EmailOptions.BCC) == 0

	// The last condition is the per-notification opt-out. TrackLinks returns the
	// HTML untouched on TrackingModeDisabled — no redirect, no UTM and no nf_id —
	// so a token minted for such a send is a live credential, valid for
	// domain.WebIdentifyTokenTTL, that no link in the email can ever carry. The
	// Supabase auth notifications are all configured that way, so without this
	// term every signup confirmation, magic link and recovery mail on a workspace
	// running web analytics mints one and throws it away.
	//
	// Only the explicit opt-out counts here: an absent mode and "inherit" are the
	// same state, and EnableTracking being false is not one — a workspace can run
	// web analytics with email click tracking off and still need the recipient
	// identified on landing, which is why TrackLinks treats an identity token as
	// its own reason to rewrite the links.
	//
	// The caller's tracking decision counts too: SuppressIdentify is set when the
	// recipient's click consent does not allow tracking, and no_tracking tracks
	// nothing, the identity included.
	trackingOptedOut := request.TrackingSettings.TrackingMode == notifuse_mjml.TrackingModeDisabled ||
		request.TrackingSettings.TrackingMode == notifuse_mjml.TrackingModeNoTracking ||
		request.TrackingSettings.SuppressIdentify

	var identifyToken string
	var identifyAllowedHosts []string
	if wa := workspace.Settings.WebAnalytics; singleRecipient && !trackingOptedOut && wa.CanIdentifyFromEmailLinks() {
		token, err := domain.BuildWebIdentifyToken(
			request.Contact.Email,
			request.Contact.ID,
			workspace.Settings.SecretKey,
			domain.WebIdentifyTokenTTL,
			time.Now().UTC(),
		)
		if err != nil {
			// Identity is an analytics enrichment on top of the send; the send is
			// the legitimate work. A token that cannot be built costs the visit its
			// attribution, never the email.
			s.logger.WithFields(map[string]interface{}{
				"error":      err.Error(),
				"workspace":  request.WorkspaceID,
				"message_id": request.MessageID,
			}).Error("Failed to mint the web analytics identity token, sending without it")
		} else {
			identifyToken = token
			identifyAllowedHosts = wa.AllowedDomains
		}
	}

	trackingSettings := notifuse_mjml.TrackingSettings{
		Endpoint:       endpoint,
		EnableTracking: request.TrackingSettings.EnableTracking,
		// TrackingMode must survive this rebuild: it carries the per-notification
		// full veto that TrackLinks enforces (no redirect, no pixel, no UTM) —
		// without it, the UTMContent default above would still rewrite opted-out
		// single-use auth URLs.
		TrackingMode: request.TrackingSettings.TrackingMode,
		// The caller's per-recipient decision (consent, workspace switches) must
		// survive the rebuild as well, or a recipient who refused tracking would
		// get the pixel and the redirects back.
		SuppressOpens:    request.TrackingSettings.SuppressOpens,
		SuppressClicks:   request.TrackingSettings.SuppressClicks,
		SuppressIdentify: request.TrackingSettings.SuppressIdentify,
		UTMSource:        request.TrackingSettings.UTMSource,
		UTMMedium:        request.TrackingSettings.UTMMedium,
		UTMCampaign:      request.TrackingSettings.UTMCampaign,
		UTMContent:       request.TrackingSettings.UTMContent,
		UTMTerm:          request.TrackingSettings.UTMTerm,
		WorkspaceID:      request.WorkspaceID,
		MessageID:        request.MessageID,
		// Request-scoped, and both json:"-": the credential reaches the compiler
		// without ever reaching a stored tracking_settings row.
		IdentifyToken:        identifyToken,
		IdentifyAllowedHosts: identifyAllowedHosts,
		SigningKey:           domain.TrackingSigningKey(workspace.Settings.SecretKey),
	}

	compileTemplateRequest := domain.CompileTemplateRequest{
		WorkspaceID:      request.WorkspaceID,
		MessageID:        request.MessageID,
		TemplateData:     request.MessageData.Data,
		TrackingSettings: trackingSettings,
	}
	// Wires the resolved variant's tree/source + its inbox-preview override;
	// an explicit per-send override from EmailOptions still wins.
	emailContent.ApplyToCompileRequest(&compileTemplateRequest, request.EmailOptions.SubjectPreview)

	// Compile the template with the message data (use system context to bypass authentication)
	compiledTemplate, err := s.templateService.CompileTemplate(systemCtx, compileTemplateRequest)
	if err != nil {
		s.logger.WithFields(map[string]interface{}{
			"error":       err.Error(),
			"template_id": request.TemplateConfig.TemplateID,
		}).Error("Failed to compile template")

		tracing.MarkSpanError(ctx, err)
		return nil, fmt.Errorf("failed to compile template: %w", err)
	}

	tracing.AddAttribute(ctx, "template.compilation_success", compiledTemplate.Success)

	if !compiledTemplate.Success || compiledTemplate.HTML == nil {
		errMsg := "Unknown error"
		if compiledTemplate.Error != nil {
			errMsg = compiledTemplate.Error.Message
		}
		s.logger.WithField("error", errMsg).Error("Template compilation failed")

		err := &domain.TemplateRenderError{Message: fmt.Sprintf("template compilation failed: %s", errMsg)}
		tracing.MarkSpanError(ctx, err)
		return nil, err
	}

	// Get necessary email information from the template
	fromEmail := emailSender.Email
	fromName := emailSender.Name

	// Allow override of from name via email options
	if request.EmailOptions.FromName != nil && *request.EmailOptions.FromName != "" {
		s.logger.WithFields(map[string]interface{}{
			"message_id":         request.MessageID,
			"default_from_name":  emailSender.Name,
			"override_from_name": *request.EmailOptions.FromName,
		}).Debug("Using from_name override")
		fromName = *request.EmailOptions.FromName
	}

	// Process subject line through Liquid templating if it contains Liquid tags
	subject, err := notifuse_mjml.ProcessLiquidTemplate(
		emailContent.Subject,
		request.MessageData.Data,
		"email_subject",
	)
	if err != nil {
		s.logger.WithFields(map[string]interface{}{
			"error":       err.Error(),
			"message_id":  request.MessageID,
			"template_id": request.TemplateConfig.TemplateID,
		}).Error("Failed to process subject line with Liquid templating")
		tracing.MarkSpanError(ctx, err)
		return nil, &domain.TemplateRenderError{Message: fmt.Sprintf("failed to process subject with Liquid: %v", err)}
	}

	// Allow override of subject via email options
	if request.EmailOptions.Subject != nil && *request.EmailOptions.Subject != "" {
		overrideSubject, err := notifuse_mjml.ProcessLiquidTemplate(
			*request.EmailOptions.Subject,
			request.MessageData.Data,
			"email_subject_override",
		)
		if err != nil {
			s.logger.WithFields(map[string]interface{}{
				"error":       err.Error(),
				"message_id":  request.MessageID,
				"template_id": request.TemplateConfig.TemplateID,
			}).Error("Failed to process subject override with Liquid templating")
			tracing.MarkSpanError(ctx, err)
			return nil, &domain.TemplateRenderError{Message: fmt.Sprintf("failed to process subject override with Liquid: %v", err)}
		}
		s.logger.WithField("message_id", request.MessageID).Debug("Using subject override")
		subject = overrideSubject
	}

	if compiledTemplate.TextError != "" {
		s.logger.WithFields(map[string]interface{}{
			"message_id":       request.MessageID,
			"workspace_id":     request.WorkspaceID,
			"template_id":      template.ID,
			"template_version": template.Version,
			"error":            compiledTemplate.TextError,
		}).Warn("Custom text version could not be used, sending the automatic one")
	}

	// The history keeps the options the send was given, not the template's own reply-to.
	channelOptions := request.EmailOptions.ToChannelOptions()

	// The template's reply-to applies when the send gives none of its own
	if request.EmailOptions.ReplyTo == "" && emailContent.ReplyTo != "" {
		request.EmailOptions.ReplyTo = emailContent.ReplyTo
	}

	opensTracked, clicksTracked := domain.TrackedFlagsFromSettings(trackingSettings)
	return &templateEmail{
		SenderID: emailSender.ID,
		Request: domain.SendEmailProviderRequest{
			WorkspaceID:   request.WorkspaceID,
			IntegrationID: request.IntegrationID,
			MessageID:     request.MessageID,
			FromAddress:   fromEmail,
			FromName:      fromName,
			To:            request.Contact.Email,
			Subject:       subject,
			Content:       *compiledTemplate.HTML,
			TextContent:   compiledTemplate.CustomText(),
			Provider:      request.EmailProvider,
			EmailOptions:  request.EmailOptions,
			DKIMSnapshot:  workspace.DKIMSnapshot(),
		},
		TemplateVersion:    template.Version,
		MessageData:        request.MessageData,
		ChannelOptions:     channelOptions,
		OpensTracked:       opensTracked,
		ClicksTracked:      clicksTracked,
		WorkspaceSecretKey: workspace.Settings.SecretKey,
	}, nil
}

// prepareProviderRequest completes a rendered email before a provider gets it: the default
// sender, the plain-text version and the DKIM key.
func (s *EmailService) prepareProviderRequest(ctx context.Context, request *domain.SendEmailProviderRequest) error {
	if err := request.Validate(); err != nil {
		return fmt.Errorf("invalid request: %w", err)
	}

	// If fromAddress is not provided, use the first sender's email from the provider
	if request.FromAddress == "" && len(request.Provider.Senders) > 0 {
		request.FromAddress = request.Provider.Senders[0].Email
	}

	// If fromName is not provided, use the first sender's name from the provider
	if request.FromName == "" && len(request.Provider.Senders) > 0 {
		request.FromName = request.Provider.Senders[0].Name
	}

	// Every email goes out with a plain-text version. Generating it here, from the final
	// HTML, covers every send path at once and keeps its links identical to the HTML's.
	// An HTML with nothing to read yields "", and the email goes out HTML-only.
	if strings.TrimSpace(request.TextContent) == "" {
		request.TextContent = plaintext.FromHTML(request.Content)
	}

	// Every send path goes through here, so this is where the key is resolved. A key
	// that should sign and cannot is an error (dkim.ErrSign): the email never goes out
	// unsigned instead.
	request.DKIM = nil
	if request.Provider.Kind.SignsWithNotifuseDKIM() && s.dkimKeys != nil {
		key, err := s.dkimKeys.SigningKey(ctx, request.WorkspaceID, request.DKIMSnapshot, request.FromAddress)
		if err != nil {
			return err
		}
		request.DKIM = key
	}
	return nil
}
