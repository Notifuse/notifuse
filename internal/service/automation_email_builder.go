package service

import (
	"context"
	"fmt"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service/templatecompanies"
	"github.com/Notifuse/notifuse/pkg/logger"
	"github.com/Notifuse/notifuse/pkg/notifuse_mjml"
)

// automationEmailBuilder renders the emails of automations. It reads and computes only:
// nothing is written and nothing is sent.
type automationEmailBuilder struct {
	listRepo domain.ListRepository
	// companyReader reads the companies templates show (contact.company, contact.companies)
	companyReader domain.TemplateCompanyReader
	apiEndpoint   string
	logger        logger.Logger
}

// automationEmailInput is what the email of a journey is rendered from.
type automationEmailInput struct {
	Workspace *domain.Workspace
	Provider  *domain.EmailProvider
	// SenderID is a sender chosen beforehand. When it is empty, the template's applies.
	SenderID string
	Template *domain.Template
	Contact  *domain.Contact
	// ListID is the list of the automation, or empty.
	ListID         string
	AutomationID   string
	AutomationName string
	// TriggerEvent is the event that started this journey, which the enrolment stored (see
	// schema.AutomationEnrollContactWithTriggerFunction): a custom event's properties, the
	// list or segment the contact joined, the link clicked. A journey that started before
	// 44.0 has none, and {{ trigger_event }} is then simply absent.
	TriggerEvent map[string]interface{}
	MessageID    string
}

// automationEmail is an email rendered for the contact of a journey.
type automationEmail struct {
	Sender           *domain.EmailSender
	Subject          string
	HTML             string
	Text             string
	Options          domain.EmailOptions
	TemplateData     domain.MapOfAny
	RenderedLanguage string
	Tracking         domain.EmailTrackingDecision
}

// buildAutomationEmail renders the email of a journey for its contact.
func (b *automationEmailBuilder) buildAutomationEmail(ctx context.Context, in automationEmailInput) (*automationEmail, error) {
	// The tracking settings, including this contact's web analytics identity
	trackingSettings, decision := b.trackingSettings(in, in.Template.ID)

	// Build template data using shared domain.BuildTemplateData
	var listID, listName string
	if in.ListID != "" {
		list, err := b.listRepo.GetListByID(ctx, in.Workspace.ID, in.ListID)
		if err != nil {
			return nil, &emailReadError{fmt.Errorf("failed to get list: %w", err)}
		}
		listID = list.ID
		listName = list.Name
	}

	providedData := domain.MapOfAny{
		"automation_id":   in.AutomationID,
		"automation_name": in.AutomationName,
	}
	if in.TriggerEvent != nil {
		providedData["trigger_event"] = in.TriggerEvent
	}

	templateData, err := domain.BuildTemplateData(domain.TemplateDataRequest{
		WorkspaceID:         in.Workspace.ID,
		WorkspaceSecretKey:  in.Workspace.Settings.SecretKey,
		WorkspaceWebsiteURL: in.Workspace.Settings.WebsiteURL,
		ContactWithList:     domain.ContactWithList{Contact: in.Contact, ListID: listID, ListName: listName},
		MessageID:           in.MessageID,
		TrackingSettings:    trackingSettings,
		ProvidedData:        providedData,
		WebVersion:          true,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to build template data: %w", err)
	}

	// Resolve language variant based on contact's language
	contactLang := ""
	if in.Contact.Language != nil && !in.Contact.Language.IsNull {
		contactLang = in.Contact.Language.String
	}
	renderedLanguage := in.Template.ResolvedLanguage(contactLang, in.Workspace.Settings.DefaultLanguage)
	emailContent := in.Template.EmailContentForLanguage(renderedLanguage)

	// The contact's companies, when the content this contact gets shows them. A read
	// skipped or failed sends without them.
	if in.Contact.ID != "" && emailContent.ReferencesCompanies(nil, nil) {
		deadline, hasDeadline := ctx.Deadline()
		companies, _ := templatecompanies.Load(ctx, b.companyReader, b.logger, in.Workspace.ID, []string{in.Contact.ID}, deadline, hasDeadline)
		domain.AddCompaniesToTemplateData(templateData, companies[in.Contact.ID])
	}

	// Compile template
	compileReq := notifuse_mjml.CompileTemplateRequest{
		WorkspaceID:      in.Workspace.ID,
		MessageID:        in.MessageID,
		TemplateData:     notifuse_mjml.MapOfAny(templateData),
		TrackingSettings: trackingSettings,
	}
	// Wires the resolved variant's tree/source + its inbox-preview override.
	emailContent.ApplyToCompileRequest(&compileReq, nil)
	compiledTemplate, err := notifuse_mjml.CompileTemplate(compileReq)
	if err != nil {
		return nil, fmt.Errorf("failed to compile template: %w", err)
	}
	if !compiledTemplate.Success || compiledTemplate.HTML == nil {
		errMsg := "template compilation failed"
		if compiledTemplate.Error != nil {
			errMsg = compiledTemplate.Error.Message
		}
		return nil, fmt.Errorf("%s", errMsg)
	}
	if compiledTemplate.TextError != "" {
		b.logger.WithFields(map[string]interface{}{
			"automation_id":    in.AutomationID,
			"workspace_id":     in.Workspace.ID,
			"template_id":      in.Template.ID,
			"template_version": in.Template.Version,
			"error":            compiledTemplate.TextError,
		}).Warn("Custom text version could not be used, sending the automatic one")
	}

	// Process subject line through Liquid templating
	subject, err := notifuse_mjml.ProcessLiquidTemplate(
		emailContent.Subject,
		templateData,
		"email_subject",
	)
	if err != nil {
		return nil, fmt.Errorf("failed to process subject: %w", err)
	}

	// Get sender
	sender, err := in.Provider.ResolveSender(in.SenderID, emailContent.SenderID)
	if err != nil {
		return nil, err
	}

	options := domain.EmailOptions{ReplyTo: emailContent.ReplyTo}
	// The List-Unsubscribe header, for RFC-8058 compliance
	if url, ok := templateData["oneclick_unsubscribe_url"].(string); ok && url != "" {
		options.ListUnsubscribeURL = url
	}

	return &automationEmail{
		Sender:           sender,
		Subject:          subject,
		HTML:             *compiledTemplate.HTML,
		Text:             compiledTemplate.CustomText(),
		Options:          options,
		TemplateData:     templateData,
		RenderedLanguage: renderedLanguage,
		Tracking:         decision,
	}, nil
}

// trackingSettings assembles the settings one automation email is compiled
// with: the endpoint its links are rewritten against, the automation's UTM
// tagging, and the web analytics identity minted for THIS contact — one
// enrolment, one recipient, one token.
//
// The identity gate is the feature being on AND at least one declared
// destination. An empty allowlist is not "no opinion": the workspace-level
// reading of the same list, WebAnalyticsSettings.MatchesAllowedDomain, answers
// true for every hostname when it is empty, so a workspace that enabled web
// analytics without naming a domain must mint nothing here rather than inherit
// that fail-open. The per-link host match runs later, in TrackLinks, against
// these same hosts. The token is also withheld from a contact whose click
// consent does not allow tracking: it identifies them on the site.
//
// Opens and clicks follow the workspace policy and the contact's consent; the
// decision is returned so the queue entry records what the email tracks.
//
// Splitting this out of buildAutomationEmail is what makes that gate testable: with the
// emptiness check gone, a token is minted but applyIdentityParam still writes
// nothing, because it returns early on an empty host list too. The compiled HTML
// therefore looks identical either way — what changed is that these settings now
// carry a live per-contact credential into the compiler, held out of the email's
// links by that one downstream check alone.
func (b *automationEmailBuilder) trackingSettings(in automationEmailInput, templateID string) (notifuse_mjml.TrackingSettings, domain.EmailTrackingDecision) {
	decision := domain.ResolveEmailTracking(in.Workspace.Settings.TrackingPolicy(), in.Contact, "")

	var identifyToken string
	var identifyAllowedHosts []string
	if wa := in.Workspace.Settings.WebAnalytics; decision.Identify && wa.CanIdentifyFromEmailLinks() {
		token, err := domain.BuildWebIdentifyToken(
			in.Contact.Email,
			in.Contact.ID,
			in.Workspace.Settings.SecretKey,
			domain.WebIdentifyTokenTTL,
			time.Now().UTC(),
		)
		if err != nil {
			// Identity is an analytics enrichment on top of the send; the send is
			// the legitimate work. A token that cannot be built costs the visit its
			// attribution, never the automation's email.
			b.logger.WithFields(map[string]interface{}{
				"error":         err.Error(),
				"workspace_id":  in.Workspace.ID,
				"automation_id": in.AutomationID,
				"message_id":    in.MessageID,
			}).Error("Failed to mint the web analytics identity token, sending without it")
		} else {
			identifyToken = token
			identifyAllowedHosts = wa.AllowedDomains
		}
	}

	settings := notifuse_mjml.TrackingSettings{
		// Custom endpoint if set, else the API endpoint.
		Endpoint:    in.Workspace.Settings.ResolveEndpoint(b.apiEndpoint),
		UTMSource:   "automation",
		UTMMedium:   "email",
		UTMCampaign: in.AutomationName,
		UTMContent:  templateID,
		WorkspaceID: in.Workspace.ID,
		MessageID:   in.MessageID,
		// Request-scoped, and both json:"-": the credential reaches the compiler
		// without ever reaching a stored tracking_settings row. That says nothing
		// about the HTML the compiler returns, which EmailNodeExecutor does persist
		// — see the queue entry it builds.
		IdentifyToken:        identifyToken,
		IdentifyAllowedHosts: identifyAllowedHosts,
		SigningKey:           domain.TrackingSigningKey(in.Workspace.Settings.SecretKey),
	}
	decision.Apply(&settings)
	return settings, decision
}
