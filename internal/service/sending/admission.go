package sending

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service/sending/decision"
	"github.com/Notifuse/notifuse/pkg/logger"
)

const (
	// maxWaiting is how many direct emails of a workspace may wait. Beyond it, a new one is
	// refused and its caller told to come back.
	maxWaiting = 100_000
	// trialBuildTimeout bounds the build that checks an email before it is taken.
	trialBuildTimeout = 5 * time.Second
	// admissionTimeout bounds the transaction that writes an email.
	admissionTimeout = 5 * time.Second
	// admissionAttempts is how many times an admission that meets concurrent writes runs.
	admissionAttempts = 3
)

// AdmissionConfig is what an Admission needs besides the interfaces it calls.
type AdmissionConfig struct {
	// SecretKey is the key of the installation, which encrypts the inputs.
	SecretKey string
	// PreviousSecretKeys are the keys it replaced: an email stored before is still sealed with one of them.
	PreviousSecretKeys []string
	DemoMode           bool
	// MaxWaiting replaces maxWaiting when it is not 0.
	MaxWaiting int
}

// Admission takes the emails: it checks them, then stores them.
type Admission struct {
	store         AdmissionStore
	builder       Builder
	workspaces    Workspaces
	notifications Notifications
	hints         Hints
	logger        logger.Logger
	config        AdmissionConfig
}

var _ domain.DirectSender = (*Admission)(nil)

// NewAdmission returns an Admission.
func NewAdmission(store AdmissionStore, builder Builder, workspaces Workspaces, notifications Notifications, hints Hints, logger logger.Logger, config AdmissionConfig) *Admission {
	if config.MaxWaiting == 0 {
		config.MaxWaiting = maxWaiting
	}
	return &Admission{store: store, builder: builder, workspaces: workspaces, notifications: notifications, hints: hints, logger: logger, config: config}
}

// sourceProfile is what a source decides of its emails.
type sourceProfile struct {
	role       domain.SendRole
	commercial bool
	priority   int
}

func profileOf(source domain.SendSource) (sourceProfile, error) {
	switch source {
	case domain.SendSourceAuthHook:
		return sourceProfile{role: domain.SendRoleTransactional, priority: 1}, nil
	case domain.SendSourceTransactional, domain.SendSourceSMTPRelay, domain.SendSourceDoubleOptin:
		return sourceProfile{role: domain.SendRoleTransactional, priority: 2}, nil
	case domain.SendSourceAutomation:
		// Every email of an automation is a marketing one, whatever its template: it
		// respects the refusals of its recipient.
		return sourceProfile{role: domain.SendRoleMarketing, commercial: true, priority: 1}, nil
	}
	return sourceProfile{}, fmt.Errorf("a direct send cannot come from %q", source)
}

// Send takes an email: it builds it once to report the errors of its template, then stores it.
// Nothing is written when it returns an error.
func (a *Admission) Send(ctx context.Context, send domain.DirectSend) (domain.DirectSendResult, error) {
	var result domain.DirectSendResult
	if a.config.DemoMode {
		return result, domain.ErrSendingDemo
	}
	profile, err := profileOf(send.Source)
	if err != nil {
		return result, err
	}
	if send, err = checkSend(send); err != nil {
		return result, err
	}

	for attempt := 0; attempt < admissionAttempts; attempt++ {
		result, err = a.sendOnce(ctx, send, profile)
		if !errors.Is(err, domain.ErrSendAdmissionRetry) {
			break
		}
	}
	if err != nil {
		return domain.DirectSendResult{}, a.busyWhenSlow(ctx, err)
	}
	if !result.AlreadyKnown {
		a.announce(ctx, send.WorkspaceID, profile.role)
	}
	return result, nil
}

// checkSend checks what the caller gave, and returns it ready to use, with a contact of its own.
func checkSend(send domain.DirectSend) (domain.DirectSend, error) {
	if send.Contact == nil {
		return send, errors.New("contact is required")
	}
	if send.ExternalID != nil && *send.ExternalID == "" {
		send.ExternalID = nil
	}
	if err := domain.ValidateAttachments(send.EmailOptions.Attachments); err != nil {
		return send, fmt.Errorf("invalid attachments: %w", err)
	}
	if send.ContactIsStored() {
		return send, nil
	}

	contact := *send.Contact
	if !send.CanWriteContacts {
		contact = domain.Contact{Email: contact.Email}
		if domain.NormalizeEmail(contact.Email) == "" {
			return send, fmt.Errorf("failed to upsert contact: %w", domain.ErrContactEmailRequired)
		}
	}
	if contact.Companies != nil && len(contact.Companies.Entries) > 0 {
		return send, errors.New("a send cannot link its contact to companies")
	}
	contact.DefaultTrackingConsentSource(domain.TrackingConsentSourceAPI)
	if err := contact.Validate(); err != nil {
		return send, fmt.Errorf("failed to upsert contact: %w", err)
	}
	send.Contact = &contact
	return send, nil
}

func (a *Admission) sendOnce(ctx context.Context, send domain.DirectSend, profile sourceProfile) (domain.DirectSendResult, error) {
	var none domain.DirectSendResult

	contact := send.Contact
	var refused error
	if !send.ContactIsStored() {
		preview, err := a.store.PreviewContact(ctx, send.WorkspaceID, send.Contact, !send.CanWriteContacts)
		if err != nil {
			return none, fmt.Errorf("failed to upsert contact: %w", err)
		}
		if _, refused = domain.ResolveContactUpsert(preview.Lookup, true); refused != nil {
			refused = fmt.Errorf("failed to upsert contact: %w", refused)
		}
		contact = preview.Contact
	}

	var conflict *domain.ErrContactIdentityConflict
	request := decision.AdmissionRequest{ConflictingIdentifiers: errors.As(refused, &conflict), Limit: a.config.MaxWaiting}
	var known domain.SendKeyState
	var err error
	if !request.ConflictingIdentifiers && send.ExternalID != nil {
		if known, err = a.store.ExternalIDState(ctx, send.WorkspaceID, *send.ExternalID); err != nil {
			return none, fmt.Errorf("failed to check for existing message: %w", err)
		}
		request.AlreadyKnown = known.MessageID != ""
	}
	if !request.ConflictingIdentifiers && !request.AlreadyKnown && profile.role == domain.SendRoleTransactional {
		if request.Waiting, err = a.store.CountWaiting(ctx, send.WorkspaceID, a.config.MaxWaiting); err != nil {
			return none, err
		}
	}
	switch decision.Admit(request) {
	case decision.AdmissionReturnExisting:
		return domain.DirectSendResult{MessageID: known.MessageID, AlreadyKnown: true, Status: known.Status}, nil
	case decision.AdmissionRefuseConflict:
		return none, refused
	case decision.AdmissionRefuseBusy:
		return none, fmt.Errorf("too many emails are waiting: %w", domain.ErrSendingBusy)
	}
	if refused != nil {
		return none, refused
	}

	admission, err := a.prepare(ctx, send, profile, contact)
	if err != nil {
		return none, err
	}

	writeCtx, cancel := context.WithTimeout(ctx, admissionTimeout)
	defer cancel()
	result, err := a.store.Admit(writeCtx, send.WorkspaceID, *admission)
	return result, outOfTime(writeCtx, err)
}

// prepare builds the email once for contact, and returns what must be stored.
func (a *Admission) prepare(ctx context.Context, send domain.DirectSend, profile sourceProfile, contact *domain.Contact) (*domain.SendAdmission, error) {
	workspace, err := a.workspaces.GetByID(ctx, send.WorkspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to get workspace: %w", err)
	}

	envelope := domain.SendEnvelope{
		Source: send.Source, Role: profile.role, Commercial: profile.commercial, Priority: profile.priority,
		MaxAttempts: decision.MaxAttempts(send.Source), TemplateID: send.TemplateID, ListID: send.ListID,
		OverrideHardBounce: send.Source == domain.SendSourceAuthHook, Options: send.EmailOptions,
	}
	envelope.Options.Attachments = nil
	data := send.Data
	var configuredValidity time.Duration
	switch {
	case send.Journey != nil:
		envelope.SourceID = send.Journey.AutomationID
		envelope.AutomationName = send.Journey.AutomationName
		envelope.ContactAutomationID = send.Journey.Advance.Next.ID
		data = nil
		if send.Journey.TriggerEvent != nil {
			data = domain.MapOfAny{"trigger_event": send.Journey.TriggerEvent}
		}
	case send.NotificationID != "":
		envelope.SourceID = send.NotificationID
		notification, err := a.notifications.Get(ctx, send.WorkspaceID, send.NotificationID)
		if err != nil {
			return nil, fmt.Errorf("failed to get notification: %w", err)
		}
		channel, ok := notification.Channels[domain.TransactionalChannelEmail]
		if !ok || len(send.Channels) > 0 && !slices.Contains(send.Channels, domain.TransactionalChannelEmail) {
			return nil, errors.New("no valid channels to send notification")
		}
		envelope.TemplateID = channel.TemplateID
		envelope.Tracking = notification.TrackingSettings
		settings, err := a.store.NotificationSettings(ctx, send.WorkspaceID, send.NotificationID)
		if err != nil {
			return nil, fmt.Errorf("failed to get notification: %w", err)
		}
		configuredValidity = settings.Validity
		envelope.OverrideHardBounce = envelope.OverrideHardBounce || settings.OverrideHardBounce
	default:
		envelope.SourceID = send.ListID
	}
	envelope.Validity = decision.Lifetime(send.Source, configuredValidity)

	envelope.ForcedIntegrationID = send.IntegrationID
	provider, integrationID, err := chooseIntegration(workspace, envelope)
	if err != nil {
		return nil, err
	}

	inputs := &domain.SendInputs{Envelope: envelope, Data: data, Metadata: send.Metadata, Attachments: send.EmailOptions.Attachments}
	// The trial builds from what the attempt will read: the data as it comes back from JSON.
	if err := asStored(inputs); err != nil {
		return nil, err
	}

	messageID := send.MessageID
	if messageID == "" {
		messageID = uuid.New().String()
	}
	buildCtx, cancel := context.WithTimeout(ctx, trialBuildTimeout)
	defer cancel()
	built, err := a.builder.Build(buildCtx, BuildRequest{
		Workspace: workspace, IntegrationID: integrationID, Provider: provider, MessageID: messageID, Contact: contact, Inputs: inputs,
	})
	if err != nil {
		return nil, outOfTime(buildCtx, err)
	}

	inputs.Envelope.SenderID = built.SenderID
	inputs.Envelope.SenderEmail = built.Request.FromAddress
	sealed, err := SealInputs(inputs, messageID, a.config.SecretKey)
	if err != nil {
		return nil, err
	}
	traces, err := attachmentTraces(inputs.Attachments)
	if err != nil {
		return nil, fmt.Errorf("invalid attachments: %w", err)
	}

	request := requestOf(inputs.Envelope, messageID)
	request.TemplateVersion = built.TemplateVersion
	request.ContactID, request.ContactEmail = contact.ID, contact.Email
	admission := &domain.SendAdmission{
		Request: request, Validity: envelope.Validity, ExternalID: send.ExternalID,
		Contact: send.Contact, ContactIsStored: send.ContactIsStored(), EmailOnly: !send.CanWriteContacts,
		ChannelOptions: built.ChannelOptions, Attachments: traces, Inputs: sealed,
	}
	if send.Journey != nil {
		admission.Journey = &send.Journey.Advance
	}
	return admission, nil
}

// chooseIntegration returns the integration that sends an email: the one its source chose, or
// the one of its role.
func chooseIntegration(workspace *domain.Workspace, envelope domain.SendEnvelope) (*domain.EmailProvider, string, error) {
	if envelope.ForcedIntegrationID != "" {
		integration := workspace.GetIntegrationByID(envelope.ForcedIntegrationID)
		if integration == nil {
			return nil, "", fmt.Errorf("integration %s not found in workspace", envelope.ForcedIntegrationID)
		}
		if integration.Type != domain.IntegrationTypeEmail {
			return nil, "", fmt.Errorf("integration %s is not an email provider", envelope.ForcedIntegrationID)
		}
		return &integration.EmailProvider, integration.ID, nil
	}
	provider, integrationID, err := workspace.GetEmailProviderWithIntegrationID(envelope.Marketing())
	if err != nil {
		return nil, "", err
	}
	if provider == nil || provider.Kind == "" {
		if envelope.Marketing() {
			return nil, "", fmt.Errorf("%w for marketing emails", domain.ErrSendingNoProvider)
		}
		return nil, "", fmt.Errorf("%w for transactional notifications", domain.ErrSendingNoProvider)
	}
	return provider, integrationID, nil
}

// asStored replaces the data of inputs with what reading it back would give.
func asStored(inputs *domain.SendInputs) error {
	text, err := json.Marshal(storedTemplateData{Data: inputs.Data, Metadata: inputs.Metadata})
	if err != nil {
		return fmt.Errorf("failed to encode the template data: %w", err)
	}
	var data storedTemplateData
	if err := json.Unmarshal(text, &data); err != nil {
		return fmt.Errorf("failed to decode the template data: %w", err)
	}
	inputs.Data, inputs.Metadata = data.Data, data.Metadata
	return nil
}

// requestOf returns the request an envelope describes, without its recipient.
func requestOf(envelope domain.SendEnvelope, messageID string) domain.SendRequest {
	return domain.SendRequest{
		ID: messageID, Source: envelope.Source, SourceID: envelope.SourceID, Role: envelope.Role, Commercial: envelope.Commercial,
		Priority: envelope.Priority, ListID: envelope.ListID, ContactAutomationID: envelope.ContactAutomationID,
		TemplateID: envelope.TemplateID, Status: domain.SendRequestStatusQueued, MaxAttempts: envelope.MaxAttempts,
		ForcedIntegrationID: envelope.ForcedIntegrationID, OverrideHardBounce: envelope.OverrideHardBounce,
	}
}

// outOfTime says that err comes from the deadline of ctx. A query that it interrupts returns the
// error of the database, which does not tell.
func outOfTime(ctx context.Context, err error) error {
	if err == nil || !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return err
	}
	return fmt.Errorf("%w: %w", context.DeadlineExceeded, err)
}

// busyWhenSlow tells the caller to come back when the engine gave up on a concurrent write or
// ran out of time, its own or the one the caller gave.
func (a *Admission) busyWhenSlow(ctx context.Context, err error) error {
	err = outOfTime(ctx, err)
	if errors.Is(err, domain.ErrSendAdmissionRetry) || errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w: %w", domain.ErrSendingBusy, err)
	}
	return err
}

// announce tells the workers that a workspace has work. The email is stored: a failure here
// only delays it.
func (a *Admission) announce(ctx context.Context, workspaceID string, role domain.SendRole) {
	hintCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	if err := a.hints.WorkAdded(hintCtx, workspaceID, role); err != nil {
		a.logger.WithFields(map[string]interface{}{"workspace_id": workspaceID, "error": err.Error()}).
			Warn("Failed to announce an email to the workers, the periodic sweep will find it")
	}
}
