package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service/sending/decision"
)

// webhookDeliveries gives the deliveries of the providers to the sending engine.
type webhookDeliveries struct {
	returns    domain.SendReturns
	signatures *webhookSignatures
	budget     time.Duration
	unsigned   atomic.Int64
}

var _ domain.WebhookReceiver = (*InboundWebhookEventService)(nil)

// SetReturns makes the sending engine apply what the providers deliver. budget bounds the work of
// one delivery.
func (s *InboundWebhookEventService) SetReturns(returns domain.SendReturns, budget time.Duration) {
	s.returns, s.budget, s.signatures = returns, budget, newWebhookSignatures(s.httpClient)
}

// UnsignedDeliveries returns how many deliveries were refused since the start because of their
// signature.
func (s *InboundWebhookEventService) UnsignedDeliveries() int64 { return s.unsigned.Load() }

// SameAddress reports whether an address that a provider reports is the one an email was sent to.
func SameAddress(stored, reported string) bool { return sameAddress(stored, reported) }

type webhookParser func(integrationID string, rawPayload []byte) ([]*domain.InboundWebhookEvent, error)

// webhookParser returns nil for a kind that sends no events.
func (s *InboundWebhookEventService) webhookParser(kind domain.EmailProviderKind) webhookParser {
	switch kind {
	case domain.EmailProviderKindSES:
		return s.processSESWebhook
	case domain.EmailProviderKindPostmark:
		return s.processPostmarkWebhook
	case domain.EmailProviderKindMailgun:
		return s.processMailgunWebhook
	case domain.EmailProviderKindSparkPost:
		return s.processSparkPostWebhook
	case domain.EmailProviderKindMailjet:
		return s.processMailjetWebhook
	case domain.EmailProviderKindSMTP:
		return s.processSMTPWebhook
	case domain.EmailProviderKindSendGrid:
		return s.processSendGridWebhook
	}
	return nil
}

// ReceiveWebhook checks who sent a delivery, reads it, and gives its events to the sending engine.
func (s *InboundWebhookEventService) ReceiveWebhook(ctx context.Context, workspaceID, integrationID string, header http.Header, body []byte) error {
	ctx, cancel := context.WithTimeout(ctx, s.budget)
	defer cancel()

	workspace, err := s.workspaceRepo.GetByID(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to get workspace: %w", err)
	}
	integration := workspace.GetIntegrationByID(integrationID)
	if integration == nil {
		return domain.ErrInboundIntegrationNotFound
	}
	parse := s.webhookParser(integration.EmailProvider.Kind)
	if parse == nil {
		return domain.ErrWebhookProviderUnsupported
	}
	token, err := s.signatures.check(ctx, integration, header, body)
	if err != nil {
		if errors.Is(err, domain.ErrSendReturnUnsigned) {
			s.unsigned.Add(1)
		}
		return err
	}
	events, err := s.readDelivery(workspaceID, integration, parse, body)
	if err != nil {
		var ours *webhookServerError
		if errors.As(err, &ours) {
			return domain.ErrSendReturnRetry
		}
		return domain.ErrWebhookPayloadInvalid
	}
	delivery := domain.SendDelivery{WorkspaceID: workspaceID, IntegrationID: integrationID, Provider: integration.EmailProvider.Kind}
	for _, event := range events {
		returned := returnOf(delivery.Provider, event)
		if token != "" {
			returned.TokenID = domain.SendReturnTokenID(integrationID, token)
		}
		delivery.Events = append(delivery.Events, returned)
	}
	return s.returns.Receive(ctx, delivery)
}

// readDelivery reads the events of a delivery. One that cannot be read does not stop the others.
func (s *InboundWebhookEventService) readDelivery(workspaceID string, integration *domain.Integration, parse webhookParser, body []byte) ([]*domain.InboundWebhookEvent, error) {
	var elements []json.RawMessage
	switch integration.EmailProvider.Kind {
	case domain.EmailProviderKindSendGrid, domain.EmailProviderKindSparkPost, domain.EmailProviderKindMailjet:
		// The parser refuses a body that is no array, and reads the only event of one.
		_ = json.Unmarshal(body, &elements)
	}
	if len(elements) < 2 {
		return parse(integration.ID, body)
	}
	var events []*domain.InboundWebhookEvent
	malformed, unknown := 0, 0
	for _, element := range elements {
		read, err := parse(integration.ID, append(append([]byte{'['}, element...), ']'))
		var wrongType *json.UnmarshalTypeError
		switch {
		case err == nil:
			events = append(events, read...)
		case errors.As(err, &wrongType):
			malformed++
		default:
			unknown++
		}
	}
	if malformed+unknown > 0 {
		s.logger.WithField("workspace_id", workspaceID).
			WithField("integration_id", integration.ID).
			WithField("provider", string(integration.EmailProvider.Kind)).
			WithField("malformed", malformed).
			WithField("unknown", unknown).
			Warn("Left out events that could not be read")
	}
	return events, nil
}

// maxProviderMessageID is the longest identifier of an email kept as its provider gives it.
const maxProviderMessageID = 255

// returnOf returns what an event says for the sending engine.
func returnOf(provider domain.EmailProviderKind, event *domain.InboundWebhookEvent) domain.SendReturn {
	returned := domain.SendReturn{
		EventID: event.ID, IntegrationID: event.IntegrationID, Address: storable(event.RecipientEmail), At: event.Timestamp, Source: event.Source,
	}
	if event.MessageID != nil {
		returned.MessageID = storable(*event.MessageID)
	}
	if event.Undated {
		returned.At = time.Time{}
	}
	if id := storable(event.ProviderMessageID); len(id) <= maxProviderMessageID {
		returned.ProviderMessageID = id
		if provider == domain.EmailProviderKindSES {
			// A reply names the email by this identifier.
			returned.SMTPMessageID = domain.SESStoredMessageID(id)
		}
	}
	switch event.Type {
	case domain.EmailEventDelivered:
		returned.Kind = domain.SendReturnKindDelivered
	case domain.EmailEventBounce:
		returned.Kind = decision.ClassifyBounce(domain.BounceInput{
			Provider: provider, Type: event.BounceType, Subtype: event.BounceCategory, Diagnostic: event.BounceDiagnostic,
		})
		returned.Detail = storable(fmt.Sprintf("%s %s %s", event.BounceType, event.BounceCategory, event.BounceDiagnostic))
	case domain.EmailEventComplaint:
		returned.Kind = domain.SendReturnKindComplaint
		returned.Detail = storable(event.ComplaintFeedbackType)
	case domain.EmailEventUnsubscribe:
		returned.Kind = domain.SendReturnKindUnsubscribe
	case domain.EmailEventReply:
		returned.Kind = domain.SendReturnKindReply
	case domain.EmailEventAutoReply:
		returned.Kind = domain.SendReturnKindAutoReply
	}
	return returned
}

// storable drops the zero character, which JSON can carry and PostgreSQL refuses.
func storable(text string) string { return strings.ReplaceAll(text, "\x00", "") }

// receiveReply gives a reply to an email to the sending engine. event is the one the previous
// engine stores.
func (s *InboundWebhookEventService) receiveReply(ctx context.Context, workspaceID string, integration *domain.Integration, req *domain.InboundRequest, answered *domain.MessageHistory, event *domain.InboundWebhookEvent) error {
	ctx, cancel := context.WithTimeout(ctx, s.budget)
	defer cancel()

	returned := returnOf(integration.EmailProvider.Kind, event)
	returned.ReplyMessageID = returned.MessageID
	returned.MessageID = answered.ID
	returned.EventID = domain.ProviderEventID(integration.ID, event.Source, event.Type, returned.ReplyMessageID)
	if event.Source == domain.WebhookSourceMailgun && integration.WebhookSecret != "" {
		returned.TokenID = domain.SendReturnTokenID(integration.ID, req.Form.Get("token"))
	}
	return s.returns.Receive(ctx, domain.SendDelivery{
		WorkspaceID: workspaceID, IntegrationID: integration.ID, Provider: integration.EmailProvider.Kind, Events: []domain.SendReturn{returned},
	})
}
