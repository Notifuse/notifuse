package service

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service/broadcast"
	"github.com/Notifuse/notifuse/internal/service/sending"
)

// SendingEmailBuilder builds the emails of the sending engine and gives them to the providers,
// with the code the other sends use.
type SendingEmailBuilder struct {
	emails      *EmailService
	automations *automationEmailBuilder
	broadcasts  *broadcastEmailBuilder
	templates   domain.TemplateRepository
	lists       domain.ListRepository
	apiEndpoint string
}

var (
	_ sending.Builder   = (*SendingEmailBuilder)(nil)
	_ sending.Transport = (*SendingEmailBuilder)(nil)
)

// NewSendingEmailBuilder returns a SendingEmailBuilder.
func NewSendingEmailBuilder(emails *EmailService, templates domain.TemplateRepository, lists domain.ListRepository, broadcasts domain.BroadcastRepository, versions BroadcastTemplateVersions, feeds broadcast.DataFeedFetcher) *SendingEmailBuilder {
	return &SendingEmailBuilder{
		emails: emails,
		automations: &automationEmailBuilder{
			listRepo: lists, companyReader: emails.companyReader, apiEndpoint: emails.apiEndpoint, logger: emails.logger,
		},
		broadcasts: newBroadcastEmailBuilder(broadcasts, versions, templates, lists,
			broadcast.NewEmailRenderer(feeds, emails.companyReader, emails.logger), emails.apiEndpoint),
		templates:   templates,
		lists:       lists,
		apiEndpoint: emails.apiEndpoint,
	}
}

// Build renders an email from its inputs or from its broadcast, for its contact and its template as they
// are now.
func (b *SendingEmailBuilder) Build(ctx context.Context, request sending.BuildRequest) (*sending.BuiltEmail, error) {
	if request.Broadcast != nil {
		return b.broadcasts.build(ctx, request)
	}
	envelope, provider := request.Inputs.Envelope, request.Provider
	options := envelope.Options
	options.Attachments = request.Inputs.Attachments
	if envelope.SenderID != "" || envelope.SenderEmail != "" {
		sender := keptSender(request.Provider, envelope, request.SenderByAddress)
		if sender == nil {
			return nil, &domain.SendBuildError{
				Cause: domain.NotSentCauseSenderRemoved,
				Err:   fmt.Errorf("%w: %s", domain.ErrSenderNotFound, envelope.SenderEmail),
			}
		}
		// The rendering knows this sender only: its ID can be empty, or shared with another one.
		only, alone := *provider, *sender
		alone.IsDefault = true
		only.Senders = []domain.EmailSender{alone}
		request.Provider, options.SenderID = &only, alone.ID
	}

	var built *sending.BuiltEmail
	var err error
	if envelope.Source == domain.SendSourceAutomation {
		built, err = b.buildAutomation(ctx, request, options)
	} else {
		built, err = b.buildTemplate(ctx, request, options)
	}
	if err != nil {
		return nil, buildFailure(ctx, err)
	}
	built.Request.Provider = provider
	return built, nil
}

// keptSender returns the sender an email was taken with, or nil when the integration has it no
// more. Its address decides. Without byAddress, a sender whose address was corrected meanwhile is
// followed by its ID, which means nothing in another integration.
func keptSender(provider *domain.EmailProvider, envelope domain.SendEnvelope, byAddress bool) *domain.EmailSender {
	for i := range provider.Senders {
		if envelope.SenderEmail != "" && strings.EqualFold(provider.Senders[i].Email, envelope.SenderEmail) {
			return &provider.Senders[i]
		}
	}
	for i := range provider.Senders {
		if !byAddress && envelope.SenderID != "" && provider.Senders[i].ID == envelope.SenderID {
			return &provider.Senders[i]
		}
	}
	return nil
}

func (b *SendingEmailBuilder) buildTemplate(ctx context.Context, request sending.BuildRequest, options domain.EmailOptions) (*sending.BuiltEmail, error) {
	envelope := request.Inputs.Envelope
	tracking := envelope.Tracking
	var data domain.MapOfAny
	var err error
	if envelope.Source == domain.SendSourceDoubleOptin {
		list, listErr := b.lists.GetListByID(ctx, request.Workspace.ID, envelope.ListID)
		if listErr != nil {
			return nil, &emailReadError{fmt.Errorf("failed to get list: %w", listErr)}
		}
		tracking, data, err = doubleOptinEmailData(request.Workspace, request.Contact, b.apiEndpoint, request.MessageID, list.ID, list.Name)
	} else {
		tracking, data, err = notificationEmailData(request.Workspace, request.Contact, b.apiEndpoint, request.MessageID, tracking, request.Inputs.Data)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to build template data: %w", err)
	}

	email, err := b.emails.buildTemplateEmail(ctx, domain.SendEmailRequest{
		WorkspaceID:      request.Workspace.ID,
		IntegrationID:    request.IntegrationID,
		MessageID:        request.MessageID,
		Contact:          request.Contact,
		TemplateConfig:   domain.ChannelTemplate{TemplateID: envelope.TemplateID},
		MessageData:      domain.MessageData{Data: data, Metadata: request.Inputs.Metadata},
		TrackingSettings: tracking,
		EmailProvider:    request.Provider,
		EmailOptions:     options,
	}, request.Workspace)
	if err != nil {
		return nil, err
	}
	return &sending.BuiltEmail{
		Request: email.Request, SenderID: email.SenderID, TemplateVersion: email.TemplateVersion, MessageData: email.MessageData,
		ChannelOptions: email.ChannelOptions, OpensTracked: email.OpensTracked, ClicksTracked: email.ClicksTracked,
	}, nil
}

func (b *SendingEmailBuilder) buildAutomation(ctx context.Context, request sending.BuildRequest, options domain.EmailOptions) (*sending.BuiltEmail, error) {
	envelope := request.Inputs.Envelope
	template, err := b.templates.GetTemplateByID(ctx, request.Workspace.ID, envelope.TemplateID, 0)
	if err != nil {
		return nil, &emailReadError{fmt.Errorf("failed to get template: %w", err)}
	}
	trigger, _ := request.Inputs.Data["trigger_event"].(map[string]interface{})
	email, err := b.automations.buildAutomationEmail(ctx, automationEmailInput{
		Workspace:      request.Workspace,
		Provider:       request.Provider,
		SenderID:       options.SenderID,
		Template:       template,
		Contact:        request.Contact,
		ListID:         envelope.ListID,
		AutomationID:   envelope.SourceID,
		AutomationName: envelope.AutomationName,
		TriggerEvent:   trigger,
		MessageID:      request.MessageID,
	})
	if err != nil {
		return nil, err
	}
	built := &sending.BuiltEmail{
		Request: domain.SendEmailProviderRequest{
			WorkspaceID:   request.Workspace.ID,
			IntegrationID: request.IntegrationID,
			MessageID:     request.MessageID,
			FromAddress:   email.Sender.Email,
			FromName:      email.Sender.Name,
			To:            request.Contact.Email,
			Subject:       email.Subject,
			Content:       email.HTML,
			TextContent:   email.Text,
			Provider:      request.Provider,
			EmailOptions:  email.Options,
			DKIMSnapshot:  request.Workspace.DKIMSnapshot(),
		},
		SenderID:        email.Sender.ID,
		TemplateVersion: template.Version,
		MessageData: domain.MessageData{
			Data:     email.TemplateData,
			Metadata: map[string]interface{}{domain.MessageMetadataRenderedLanguage: email.RenderedLanguage},
		},
	}
	built.OpensTracked, built.ClicksTracked = email.Tracking.TrackedFlags()
	return built, nil
}

// buildFailure tells a failure that comes back at every try from one that can pass.
func buildFailure(ctx context.Context, err error) error {
	var read *emailReadError
	var noTemplate *domain.ErrTemplateNotFound
	var noList *domain.ErrListNotFound
	cause := domain.NotSentCauseBuildError
	switch {
	case errors.As(err, &noTemplate):
		cause = domain.NotSentCauseTemplateDeleted
	case errors.As(err, &noList):
		cause = domain.NotSentCauseListDeleted
	case errors.As(err, &read), ctx.Err() != nil:
		return err
	}
	return &domain.SendBuildError{Cause: cause, Err: err}
}

// Prepare completes an email before its provider gets it: its text version and its signature.
func (b *SendingEmailBuilder) Prepare(ctx context.Context, request *domain.SendEmailProviderRequest) error {
	if err := b.emails.prepareProviderRequest(ctx, request); err != nil {
		return buildFailure(ctx, err)
	}
	return nil
}

// Transmit gives a prepared email to its provider.
func (b *SendingEmailBuilder) Transmit(ctx context.Context, request domain.SendEmailProviderRequest) error {
	provider, err := b.emails.getProviderService(request.Provider.Kind)
	if err != nil {
		return &domain.SendAttemptError{Phase: domain.AttemptPhaseRefused, Target: domain.RefusalTargetAccount, Err: err}
	}
	return provider.SendEmail(ctx, request)
}
