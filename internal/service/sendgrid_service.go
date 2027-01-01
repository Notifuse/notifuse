package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/pkg/logger"
)

const (
	sendgridAPIBaseURL = "https://api.sendgrid.com"
)

// SendGridService implements the domain.SendGridServiceInterface
type SendGridService struct {
	httpClient  domain.HTTPClient
	authService domain.AuthService
	logger      logger.Logger
}

// NewSendGridService creates a new instance of SendGridService
func NewSendGridService(httpClient domain.HTTPClient, authService domain.AuthService, logger logger.Logger) *SendGridService {
	return &SendGridService{
		httpClient:  httpClient,
		authService: authService,
		logger:      logger,
	}
}

// GetWebhookSettings retrieves the current webhook configuration from SendGrid
func (s *SendGridService) GetWebhookSettings(ctx context.Context, config domain.SendGridSettings) (*domain.SendGridWebhookSettings, error) {
	apiURL := fmt.Sprintf("%s/v3/user/webhooks/event/settings", sendgridAPIBaseURL)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	if err != nil {
		s.logger.Error(fmt.Sprintf("Failed to create request for getting SendGrid webhook settings: %v", err))
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Authorization", fmt.Sprintf("Bearer %s", config.APIKey))
	req.Header.Set("Accept", "application/json")

	resp, err := s.httpClient.Do(req)
	if err != nil {
		s.logger.Error(fmt.Sprintf("Failed to execute request for getting SendGrid webhook settings: %v", err))
		return nil, fmt.Errorf("failed to execute request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		s.logger.Error(fmt.Sprintf("SendGrid API returned non-OK status code %d: %s", resp.StatusCode, string(body)))
		return nil, fmt.Errorf("API returned non-OK status code %d", resp.StatusCode)
	}

	var settings domain.SendGridWebhookSettings
	if err := json.NewDecoder(resp.Body).Decode(&settings); err != nil {
		s.logger.Error(fmt.Sprintf("Failed to decode SendGrid webhook settings response: %v", err))
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return &settings, nil
}

// UpdateWebhookSettings updates the webhook configuration in SendGrid
func (s *SendGridService) UpdateWebhookSettings(ctx context.Context, config domain.SendGridSettings, settings domain.SendGridWebhookSettings) error {
	apiURL := fmt.Sprintf("%s/v3/user/webhooks/event/settings", sendgridAPIBaseURL)

	requestBody, err := json.Marshal(settings)
	if err != nil {
		s.logger.Error(fmt.Sprintf("Failed to marshal webhook settings: %v", err))
		return fmt.Errorf("failed to marshal webhook settings: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPatch, apiURL, bytes.NewBuffer(requestBody))
	if err != nil {
		s.logger.Error(fmt.Sprintf("Failed to create request for updating SendGrid webhook settings: %v", err))
		return fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Authorization", fmt.Sprintf("Bearer %s", config.APIKey))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := s.httpClient.Do(req)
	if err != nil {
		s.logger.Error(fmt.Sprintf("Failed to execute request for updating SendGrid webhook settings: %v", err))
		return fmt.Errorf("failed to execute request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		s.logger.Error(fmt.Sprintf("SendGrid API returned non-OK status code %d: %s", resp.StatusCode, string(body)))
		return fmt.Errorf("API returned non-OK status code %d", resp.StatusCode)
	}

	return nil
}

// signEvents makes SendGrid sign the events of the webhook, and returns the public key that checks
// them. SendGrid keeps the same key when the events are already signed.
func (s *SendGridService) signEvents(ctx context.Context, config domain.SendGridSettings) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPatch, sendgridAPIBaseURL+"/v3/user/webhooks/event/settings/signed", strings.NewReader(`{"enabled":true}`))
	if err != nil {
		return "", fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+config.APIKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("failed to execute request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("API returned non-OK status code %d", resp.StatusCode)
	}
	var signed struct {
		PublicKey string `json:"public_key"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&signed); err != nil {
		return "", fmt.Errorf("failed to decode response: %w", err)
	}
	if signed.PublicKey == "" {
		return "", errors.New("the response holds no public key")
	}
	return signed.PublicKey, nil
}

// RegisterWebhooks implements the domain.WebhookProvider interface for SendGrid
func (s *SendGridService) RegisterWebhooks(
	ctx context.Context,
	workspaceID string,
	integrationID string,
	baseURL string,
	eventTypes []domain.EmailEventType,
	providerConfig *domain.EmailProvider,
) (*domain.WebhookRegistrationStatus, error) {
	// Validate the provider configuration
	if providerConfig == nil || providerConfig.SendGrid == nil || providerConfig.SendGrid.APIKey == "" {
		return nil, fmt.Errorf("SendGrid configuration is missing or invalid")
	}

	// Generate webhook URL that includes workspace_id and integration_id
	webhookURL := domain.GenerateWebhookCallbackURL(baseURL, domain.EmailProviderKindSendGrid, workspaceID, integrationID)

	// Build webhook settings from requested event types
	settings := domain.SendGridWebhookSettings{
		Enabled: true,
		URL:     webhookURL,
	}

	// Map our event types to SendGrid webhook event flags
	for _, eventType := range eventTypes {
		switch eventType {
		case domain.EmailEventDelivered:
			settings.Delivered = true
		case domain.EmailEventBounce:
			settings.Bounce = true
			settings.Dropped = true // Include dropped events as they're delivery failures
		case domain.EmailEventComplaint:
			settings.SpamReport = true
		}
	}

	// Also enable deferred events for better tracking
	settings.Deferred = true

	// Update webhook settings in SendGrid
	if err := s.UpdateWebhookSettings(ctx, *providerConfig.SendGrid, settings); err != nil {
		return nil, fmt.Errorf("failed to update SendGrid webhook settings: %w", err)
	}

	publicKey, err := s.signEvents(ctx, *providerConfig.SendGrid)
	if err != nil {
		return nil, fmt.Errorf("the webhook is set up, but SendGrid did not sign its events: %w", err)
	}

	// Create webhook registration status
	status := &domain.WebhookRegistrationStatus{
		EmailProviderKind: domain.EmailProviderKindSendGrid,
		IsRegistered:      true,
		Endpoints:         []domain.WebhookEndpointStatus{},
		ProviderDetails: map[string]interface{}{
			"integration_id": integrationID,
			"workspace_id":   workspaceID,
		},
		WebhookSecret: publicKey,
	}

	// Add endpoints for each event type
	for _, eventType := range eventTypes {
		status.Endpoints = append(status.Endpoints, domain.WebhookEndpointStatus{
			URL:       webhookURL,
			EventType: eventType,
			Active:    true,
		})
	}

	return status, nil
}

// GetWebhookStatus implements the domain.WebhookProvider interface for SendGrid
func (s *SendGridService) GetWebhookStatus(
	ctx context.Context,
	workspaceID string,
	integrationID string,
	providerConfig *domain.EmailProvider,
) (*domain.WebhookRegistrationStatus, error) {
	// Validate the provider configuration
	if providerConfig == nil || providerConfig.SendGrid == nil || providerConfig.SendGrid.APIKey == "" {
		return nil, fmt.Errorf("SendGrid configuration is missing or invalid")
	}

	// Get current webhook settings from SendGrid
	settings, err := s.GetWebhookSettings(ctx, *providerConfig.SendGrid)
	if err != nil {
		return nil, fmt.Errorf("failed to get SendGrid webhook settings: %w", err)
	}

	// Create webhook status response
	status := &domain.WebhookRegistrationStatus{
		EmailProviderKind: domain.EmailProviderKindSendGrid,
		IsRegistered:      settings.Enabled,
		Endpoints:         []domain.WebhookEndpointStatus{},
		ProviderDetails: map[string]interface{}{
			"integration_id": integrationID,
			"workspace_id":   workspaceID,
			"url":            settings.URL,
		},
	}

	// Add endpoints based on enabled event types
	if settings.Enabled {
		if settings.Delivered {
			status.Endpoints = append(status.Endpoints, domain.WebhookEndpointStatus{
				URL:       settings.URL,
				EventType: domain.EmailEventDelivered,
				Active:    true,
			})
		}
		if settings.Bounce {
			status.Endpoints = append(status.Endpoints, domain.WebhookEndpointStatus{
				URL:       settings.URL,
				EventType: domain.EmailEventBounce,
				Active:    true,
			})
		}
		if settings.SpamReport {
			status.Endpoints = append(status.Endpoints, domain.WebhookEndpointStatus{
				URL:       settings.URL,
				EventType: domain.EmailEventComplaint,
				Active:    true,
			})
		}
	}

	return status, nil
}

// UnregisterWebhooks implements the domain.WebhookProvider interface for SendGrid
func (s *SendGridService) UnregisterWebhooks(
	ctx context.Context,
	workspaceID string,
	integrationID string,
	providerConfig *domain.EmailProvider,
) error {
	// Validate the provider configuration
	if providerConfig == nil || providerConfig.SendGrid == nil || providerConfig.SendGrid.APIKey == "" {
		return fmt.Errorf("SendGrid configuration is missing or invalid")
	}

	// Disable webhooks by setting enabled to false
	settings := domain.SendGridWebhookSettings{
		Enabled: false,
	}

	if err := s.UpdateWebhookSettings(ctx, *providerConfig.SendGrid, settings); err != nil {
		return fmt.Errorf("failed to disable SendGrid webhooks: %w", err)
	}

	return nil
}

// SendEmail sends an email using SendGrid
func (s *SendGridService) SendEmail(ctx context.Context, request domain.SendEmailProviderRequest) error {
	// Validate the request
	if err := request.Validate(); err != nil {
		return refusedAttempt(domain.RefusalTargetContent, fmt.Errorf("invalid request: %w", err))
	}

	if request.Provider.SendGrid == nil {
		return refusedAttempt(domain.RefusalTargetAccount, fmt.Errorf("SendGrid provider is not configured"))
	}

	// Build the SendGrid mail send request
	// https://docs.sendgrid.com/api-reference/mail-send/mail-send

	type EmailAddress struct {
		Email string `json:"email"`
		Name  string `json:"name,omitempty"`
	}

	type Personalization struct {
		To  []EmailAddress `json:"to"`
		CC  []EmailAddress `json:"cc,omitempty"`
		BCC []EmailAddress `json:"bcc,omitempty"`
	}

	type Content struct {
		Type  string `json:"type"`
		Value string `json:"value"`
	}

	type Attachment struct {
		Content     string `json:"content"` // Base64 encoded
		Filename    string `json:"filename"`
		Type        string `json:"type,omitempty"`
		Disposition string `json:"disposition,omitempty"` // "attachment" or "inline"
		ContentID   string `json:"content_id,omitempty"`  // For inline images
	}

	type Setting struct {
		Enable bool `json:"enable"`
	}
	type TrackingSettings struct {
		SubscriptionTracking Setting `json:"subscription_tracking"`
	}
	type MailSendRequest struct {
		Personalizations []Personalization `json:"personalizations"`
		From             EmailAddress      `json:"from"`
		ReplyTo          *EmailAddress     `json:"reply_to,omitempty"`
		Subject          string            `json:"subject"`
		Content          []Content         `json:"content"`
		CustomArgs       map[string]string `json:"custom_args,omitempty"`
		Headers          map[string]string `json:"headers,omitempty"`
		Attachments      []Attachment      `json:"attachments,omitempty"`
		TrackingSettings TrackingSettings  `json:"tracking_settings"`
	}

	// Build personalizations (recipients)
	personalization := Personalization{
		To: []EmailAddress{{Email: request.To}},
	}

	// Add CC recipients
	for _, cc := range request.EmailOptions.CC {
		if cc != "" {
			personalization.CC = append(personalization.CC, EmailAddress{Email: cc})
		}
	}

	// Add BCC recipients
	for _, bcc := range request.EmailOptions.BCC {
		if bcc != "" {
			personalization.BCC = append(personalization.BCC, EmailAddress{Email: bcc})
		}
	}

	// SendGrid requires text/plain, when present, to come before text/html.
	var content []Content
	if request.TextContent != "" {
		content = append(content, Content{Type: "text/plain", Value: request.TextContent})
	}
	content = append(content, Content{Type: "text/html", Value: request.Content})

	// Build the mail request. SendGrid adds no unsubscribe link of its own, even when the account asks for one:
	// it would only be known to SendGrid. Notifuse puts its link and its headers where they belong.
	mailReq := MailSendRequest{
		Personalizations: []Personalization{personalization},
		From: EmailAddress{
			Email: request.FromAddress,
			Name:  request.FromName,
		},
		Subject: request.Subject,
		Content: content,
		CustomArgs: map[string]string{
			"notifuse_message_id": request.MessageID,
		},
	}

	// Add reply-to if specified
	if request.EmailOptions.ReplyTo != "" {
		mailReq.ReplyTo = &EmailAddress{Email: request.EmailOptions.ReplyTo}
	}

	// Add RFC-8058 List-Unsubscribe headers for one-click unsubscribe
	if request.EmailOptions.ListUnsubscribeURL != "" {
		mailReq.Headers = map[string]string{
			"List-Unsubscribe":      fmt.Sprintf("<%s>", request.EmailOptions.ListUnsubscribeURL),
			"List-Unsubscribe-Post": "List-Unsubscribe=One-Click",
		}
	}

	// Add attachments if specified
	if len(request.EmailOptions.Attachments) > 0 {
		for i, att := range request.EmailOptions.Attachments {
			// Validate content can be decoded
			content, err := att.DecodeContent()
			if err != nil {
				return refusedAttempt(domain.RefusalTargetContent, fmt.Errorf("attachment %d: failed to decode content: %w", i, err))
			}

			contentType := att.ContentType
			if contentType == "" {
				contentType = "application/octet-stream"
			}

			disposition := att.Disposition
			if disposition == "" {
				disposition = "attachment"
			}

			sgAttachment := Attachment{
				Content:     att.Content, // Already base64 encoded
				Filename:    att.Filename,
				Type:        contentType,
				Disposition: disposition,
			}

			// For inline attachments, use the caller-provided content_id, else filename
			if disposition == "inline" {
				sgAttachment.ContentID = att.EffectiveContentID()
			}

			mailReq.Attachments = append(mailReq.Attachments, sgAttachment)

			s.logger.WithField("attachment_size", len(content)).
				WithField("filename", att.Filename).
				Debug("Added attachment to SendGrid request")
		}
	}

	// Convert to JSON
	jsonData, err := json.Marshal(mailReq)
	if err != nil {
		return refusedAttempt(domain.RefusalTargetContent, fmt.Errorf("failed to marshal email request: %w", err))
	}

	// Create HTTP request
	apiURL := fmt.Sprintf("%s/v3/mail/send", sendgridAPIBaseURL)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiURL, bytes.NewBuffer(jsonData))
	if err != nil {
		s.logger.Error(fmt.Sprintf("Failed to create request for sending SendGrid email: %v", err))
		return refusedAttempt(domain.RefusalTargetAccount, fmt.Errorf("failed to create request: %w", err))
	}

	// Set headers
	req.Header.Set("Authorization", fmt.Sprintf("Bearer %s", request.Provider.SendGrid.APIKey))
	req.Header.Set("Content-Type", "application/json")

	// Send the request
	resp, sent, err := callEmailAPI(s.httpClient, req, request.ExactOutcome)
	if err != nil {
		s.logger.Error(fmt.Sprintf("Failed to execute request for sending SendGrid email: %v", err))
		return sent.failure(fmt.Errorf("failed to execute request: %w", err))
	}
	defer func() { _ = resp.Body.Close() }()

	// SendGrid returns 202 Accepted on success
	success := resp.StatusCode == http.StatusAccepted || resp.StatusCode == http.StatusOK
	if success && !request.ExactOutcome {
		return nil
	}
	answer := readHTTPAnswer(resp)
	return answer.conclude(s.logger, "SendGrid", success, request.ExactOutcome, readSendGridAnswer(answer, request))
}

// sendGridRecipientPattern finds the main recipient in the path of a field, such as
// personalizations.0.to.0.email.
var sendGridRecipientPattern = regexp.MustCompile(`(?i)(?:^|\.)to(?:\.|$)`)

// readSendGridAnswer reads what SendGrid says of an email. It gives no code, only a text and
// the field it is about. An acceptance has no body.
func readSendGridAnswer(answer httpAnswer, request domain.SendEmailProviderRequest) domain.SendAttemptError {
	var body struct {
		Errors []struct {
			Message string `json:"message"`
			Field   string `json:"field"`
		} `json:"errors"`
	}
	_ = answer.decode(&body)

	switch answer.status {
	case http.StatusOK, http.StatusAccepted:
		if answer.readErr != nil {
			return domain.SendAttemptError{Phase: domain.AttemptPhaseNoAnswer}
		}
		return domain.SendAttemptError{Phase: domain.AttemptPhaseAccepted}
	case http.StatusTooManyRequests:
		now := time.Now()
		if delay := retryAfterDelay(answer.header, now); delay > 0 {
			return rateRefusal(delay)
		}
		return rateRefusal(rateResetDelay(answer.header, time.Second, now))
	case http.StatusUnavailableForLegalReasons:
		return refusal(domain.RefusalTargetAccount)
	}
	for _, e := range body.Errors {
		text := strings.ToLower(e.Message)
		switch {
		case answer.status == http.StatusUnauthorized && strings.Contains(text, "maximum credits exceeded"):
			return refusal(domain.RefusalTargetDailyQuota)
		case answer.status == http.StatusForbidden && strings.Contains(text, "temporarily blocked"):
			return refusal(domain.RefusalTargetRate)
		case answer.status == http.StatusBadRequest && strings.Contains(text, "valid") &&
			(sendGridRecipientPattern.MatchString(e.Field) || strings.HasPrefix(text, "the to array must")):
			return recipientRefusal(request.To)
		}
	}
	return answer.byStatus()
}
