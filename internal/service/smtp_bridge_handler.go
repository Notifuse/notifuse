package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"mime/multipart"
	"net/mail"
	"strings"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/pkg/logger"
	"github.com/Notifuse/notifuse/pkg/ratelimiter"
	"github.com/emersion/go-smtp"
	"github.com/golang-jwt/jwt/v5"
)

// SMTPBridgeHandlerService handles incoming SMTP bridge messages and converts them to transactional notifications
type SMTPBridgeHandlerService struct {
	authService                      *AuthService
	transactionalNotificationService domain.TransactionalNotificationService
	workspaceRepo                    domain.WorkspaceRepository
	logger                           logger.Logger
	jwtSecret                        []byte
	rateLimiter                      *ratelimiter.RateLimiter
	// timeout bounds the processing of a message.
	timeout time.Duration
}

// NewSMTPBridgeHandlerService creates a new SMTP bridge handler service
func NewSMTPBridgeHandlerService(
	authService *AuthService,
	transactionalNotificationService domain.TransactionalNotificationService,
	workspaceRepo domain.WorkspaceRepository,
	logger logger.Logger,
	jwtSecret []byte,
	rateLimiter *ratelimiter.RateLimiter,
) *SMTPBridgeHandlerService {
	return &SMTPBridgeHandlerService{
		authService:                      authService,
		transactionalNotificationService: transactionalNotificationService,
		workspaceRepo:                    workspaceRepo,
		logger:                           logger,
		jwtSecret:                        jwtSecret,
		rateLimiter:                      rateLimiter,
		timeout:                          30 * time.Second,
	}
}

// Authenticate validates the SMTP credentials (api_email and api_key)
// Returns the user_id if authentication succeeds
// Note: workspace_id will be extracted from the JSON payload in the email body
func (s *SMTPBridgeHandlerService) Authenticate(username, password string) (string, error) {
	apiEmail := username
	apiKey := password

	// Check rate limit
	if !s.rateLimiter.Allow("smtp", apiEmail) {
		s.logger.WithField("api_email", apiEmail).Warn("SMTP bridge: Rate limit exceeded")
		return "", fmt.Errorf("rate limit exceeded")
	}

	// Validate the API key (JWT token)
	claims := &UserClaims{}
	token, err := jwt.ParseWithClaims(apiKey, claims, func(token *jwt.Token) (interface{}, error) {
		// Verify signing method to prevent algorithm confusion
		if _, ok := token.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("unexpected signing method: %v", token.Header["alg"])
		}
		return s.jwtSecret, nil
	})

	if err != nil {
		s.logger.WithFields(map[string]interface{}{
			"api_email": apiEmail,
			"error":     err.Error(),
		}).Warn("SMTP bridge: Invalid API key token")
		return "", fmt.Errorf("invalid API key: %w", err)
	}

	if !token.Valid {
		s.logger.WithField("api_email", apiEmail).Warn("SMTP bridge: Invalid API key token")
		return "", fmt.Errorf("invalid API key token")
	}

	// Validate that the user is an API key type
	if claims.Type != string(domain.UserTypeAPIKey) {
		s.logger.WithFields(map[string]interface{}{
			"api_email": apiEmail,
			"user_type": claims.Type,
		}).Warn("SMTP bridge: Token is not an API key")
		return "", fmt.Errorf("token must be an API key")
	}

	// Verify the email in the token matches the provided username
	if claims.Email != apiEmail {
		s.logger.WithFields(map[string]interface{}{
			"api_email":   apiEmail,
			"token_email": claims.Email,
			"user_id":     claims.UserID,
		}).Warn("SMTP bridge: Email mismatch")
		return "", fmt.Errorf("email does not match token")
	}

	// The claims say API key; the account they name must be one too. Checked by the
	// same rule as the HTTP API: a revoked key's account is gone, and a person's
	// account is not a key.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ctx = context.WithValue(ctx, domain.UserIDKey, claims.UserID)
	ctx = context.WithValue(ctx, domain.UserTypeKey, claims.Type)
	if _, err := s.authService.AuthenticateUserFromContext(ctx); err != nil {
		if !errors.Is(err, domain.ErrAPIKeyRevoked) {
			return "", fmt.Errorf("failed to verify API key: %w", err)
		}
		s.logger.WithFields(map[string]interface{}{
			"api_email": apiEmail,
			"user_id":   claims.UserID,
		}).Warn("SMTP bridge: Token does not name an API key account")
		return "", fmt.Errorf("invalid API key")
	}

	s.logger.WithFields(map[string]interface{}{
		"api_email": apiEmail,
		"user_id":   claims.UserID,
	}).Info("SMTP bridge: Authentication successful")

	// Reset rate limit on successful authentication
	s.rateLimiter.Reset("smtp", apiEmail)

	// Return the user_id which will be used to look up workspaces when processing the message
	return claims.UserID, nil
}

// HandleMessage processes an incoming SMTP message and triggers a transactional notification
// The userID parameter is the authenticated API key user's ID
func (s *SMTPBridgeHandlerService) HandleMessage(userID string, from string, to []string, data []byte) error {
	s.logger.WithFields(map[string]interface{}{
		"user_id": userID,
		"from":    from,
		"to":      to,
		"size":    len(data),
	}).Debug("SMTP bridge: Processing message")

	// Parse the email message
	msg, err := mail.ReadMessage(bytes.NewReader(data))
	if err != nil {
		s.logger.WithFields(map[string]interface{}{
			"user_id": userID,
			"error":   err.Error(),
		}).Error("SMTP bridge: Failed to parse email message")
		return fmt.Errorf("failed to parse email: %w", err)
	}

	// Extract Message-ID header for idempotency
	messageID := msg.Header.Get("Message-ID")
	if messageID != "" {
		// Clean up Message-ID (remove angle brackets if present)
		messageID = strings.Trim(messageID, "<>")
	}

	// Extract email headers for CC, BCC, and Reply-To
	emailHeaders := s.extractEmailHeaders(msg)

	// Extract the JSON payload from the email body
	jsonPayload, err := s.extractJSONPayload(msg)
	if err != nil {
		s.logger.WithFields(map[string]interface{}{
			"user_id": userID,
			"error":   err.Error(),
		}).Error("SMTP bridge: Failed to extract JSON payload")
		return fmt.Errorf("failed to extract JSON payload: %w", err)
	}

	// Parse the notification parameters (includes workspace_id)
	var payload struct {
		WorkspaceID  string                                     `json:"workspace_id"`
		Notification domain.TransactionalNotificationSendParams `json:"notification"`
	}

	if err := json.Unmarshal(jsonPayload, &payload); err != nil {
		s.logger.WithFields(map[string]interface{}{
			"user_id": userID,
			"error":   err.Error(),
		}).Error("SMTP bridge: Failed to parse JSON payload")
		return fmt.Errorf("email body is not valid JSON: %w", err)
	}

	// Validate workspace_id is provided
	if payload.WorkspaceID == "" {
		s.logger.WithField("user_id", userID).Error("SMTP bridge: Missing workspace_id in payload")
		return fmt.Errorf("workspace_id is required in JSON payload")
	}

	workspaceID := payload.WorkspaceID

	// Create context with timeout for processing
	ctx, cancel := context.WithTimeout(context.Background(), s.timeout)
	defer cancel()

	// Verify the user has access to the workspace.
	// Note: no platform-admin (ROOT_EMAIL) override here on purpose — this path
	// authenticates an API-key identity (validated above), and ROOT_EMAIL configures
	// human operator accounts, which never authenticate through the SMTP bridge.
	userWorkspace, err := s.workspaceRepo.GetUserWorkspace(ctx, userID, workspaceID)
	if err != nil {
		s.logger.WithFields(map[string]interface{}{
			"user_id":      userID,
			"workspace_id": workspaceID,
			"error":        err.Error(),
		}).Warn("SMTP bridge: User does not have access to workspace")
		if ctx.Err() != nil {
			return tryAgainLater() // the database did not answer in time
		}
		return fmt.Errorf("user does not have access to workspace: %w", err)
	}

	if userWorkspace == nil {
		s.logger.WithFields(map[string]interface{}{
			"user_id":      userID,
			"workspace_id": workspaceID,
		}).Warn("SMTP bridge: User workspace not found")
		return fmt.Errorf("user does not have access to workspace")
	}

	// Merge email headers with the JSON payload (JSON takes precedence)
	s.mergeEmailHeaders(&payload.Notification, emailHeaders)

	// Set external_id from Message-ID if not provided in JSON
	if payload.Notification.ExternalID == nil && messageID != "" {
		payload.Notification.ExternalID = &messageID
		s.logger.WithFields(map[string]interface{}{
			"user_id":    userID,
			"message_id": messageID,
		}).Debug("SMTP bridge: Using Message-ID as external_id")
	}

	// Validate the notification parameters
	if payload.Notification.ID == "" {
		return fmt.Errorf("notification.id is required")
	}
	if payload.Notification.Contact == nil {
		return fmt.Errorf("notification.contact is required")
	}
	if payload.Notification.Contact.Email == "" {
		return fmt.Errorf("notification.contact.email is required")
	}

	// Seed the identity we already resolved instead of stamping SystemCallKey, so
	// AuthenticateUserForWorkspace short-circuits onto it and SendNotification runs the
	// same permission gate as the HTTP path rather than skipping authorization entirely.
	// The workspace ID seeded into WorkspaceUserKey and WorkspaceMembershipKey must be the
	// one passed to SendNotification below: both keys are workspace-scoped, and a mismatch
	// silently falls through to a full authentication that this context cannot satisfy.
	authCtx := context.WithValue(ctx, domain.WorkspaceUserKey(workspaceID),
		&domain.User{ID: userID, Type: domain.UserTypeAPIKey})
	authCtx = context.WithValue(authCtx, domain.WorkspaceMembershipKey(workspaceID), userWorkspace)

	payload.Notification.Source = domain.SendSourceSMTPRelay

	// Send the transactional notification
	sentMessageID, err := s.transactionalNotificationService.SendNotification(authCtx, workspaceID, payload.Notification)
	if err != nil {
		s.logger.WithFields(map[string]interface{}{
			"workspace_id":    workspaceID,
			"notification_id": payload.Notification.ID,
			"error":           err.Error(),
		}).Error("SMTP bridge: Failed to send notification")
		if errors.Is(err, domain.ErrSendingBusy) {
			return tryAgainLater()
		}
		return fmt.Errorf("failed to send notification: %w", err)
	}

	s.logger.WithFields(map[string]interface{}{
		"workspace_id":    workspaceID,
		"notification_id": payload.Notification.ID,
		"message_id":      sentMessageID,
	}).Info("SMTP bridge: Notification sent successfully")

	return nil
}

// extractJSONPayload extracts the JSON payload from the email body
func (s *SMTPBridgeHandlerService) extractJSONPayload(msg *mail.Message) ([]byte, error) {
	contentType := msg.Header.Get("Content-Type")

	// Handle multipart messages
	if strings.HasPrefix(contentType, "multipart/") {
		mediaType, params, err := mime.ParseMediaType(contentType)
		if err != nil {
			return nil, fmt.Errorf("failed to parse content type: %w", err)
		}

		if strings.HasPrefix(mediaType, "multipart/") {
			boundary := params["boundary"]
			mr := multipart.NewReader(msg.Body, boundary)

			// Iterate through parts to find JSON content
			for {
				part, err := mr.NextPart()
				if err != nil {
					break
				}

				partContentType := part.Header.Get("Content-Type")

				// Look for text/plain or application/json parts
				if strings.HasPrefix(partContentType, "text/plain") ||
					strings.HasPrefix(partContentType, "application/json") {
					data := new(bytes.Buffer)
					if _, err := data.ReadFrom(part); err != nil {
						continue
					}

					// Try to parse as JSON
					var test interface{}
					if json.Unmarshal(data.Bytes(), &test) == nil {
						return data.Bytes(), nil
					}
				}
			}
		}
	}

	// Handle simple text/plain messages
	body := new(bytes.Buffer)
	if _, err := body.ReadFrom(msg.Body); err != nil {
		return nil, fmt.Errorf("failed to read body: %w", err)
	}

	bodyBytes := body.Bytes()

	// Validate it's JSON
	var test interface{}
	if err := json.Unmarshal(bodyBytes, &test); err != nil {
		return nil, fmt.Errorf("email body is not valid JSON: %w", err)
	}

	return bodyBytes, nil
}

// extractedEmailHeaders holds email headers extracted from the message
type extractedEmailHeaders struct {
	CC      []string
	BCC     []string
	ReplyTo string
}

// extractEmailHeaders extracts CC, BCC, and Reply-To from email headers
func (s *SMTPBridgeHandlerService) extractEmailHeaders(msg *mail.Message) *extractedEmailHeaders {
	headers := &extractedEmailHeaders{}

	// Extract CC
	if ccHeader := msg.Header.Get("Cc"); ccHeader != "" {
		headers.CC = parseEmailAddresses(ccHeader)
	}

	// Extract BCC
	if bccHeader := msg.Header.Get("Bcc"); bccHeader != "" {
		headers.BCC = parseEmailAddresses(bccHeader)
	}

	// Extract Reply-To
	if replyToHeader := msg.Header.Get("Reply-To"); replyToHeader != "" {
		addresses := parseEmailAddresses(replyToHeader)
		if len(addresses) > 0 {
			headers.ReplyTo = addresses[0] // Take the first Reply-To address
		}
	}

	return headers
}

// parseEmailAddresses parses a comma-separated list of email addresses
// Handles formats like: "user@example.com, User <user2@example.com>"
func parseEmailAddresses(addressList string) []string {
	addresses := []string{}

	// Split by comma
	parts := strings.Split(addressList, ",")
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}

		// Try to parse as RFC 5322 address
		addr, err := mail.ParseAddress(part)
		if err == nil {
			addresses = append(addresses, addr.Address)
		} else {
			// If parsing fails, use the string as-is (might be a simple email)
			// Basic email validation could be added here
			if strings.Contains(part, "@") {
				addresses = append(addresses, part)
			}
		}
	}

	return addresses
}

// mergeEmailHeaders merges extracted email headers into the notification payload
// JSON payload takes precedence over email headers
func (s *SMTPBridgeHandlerService) mergeEmailHeaders(
	notification *domain.TransactionalNotificationSendParams,
	headers *extractedEmailHeaders,
) {
	// Only set CC if not already specified in JSON and headers have values
	if len(notification.EmailOptions.CC) == 0 && len(headers.CC) > 0 {
		notification.EmailOptions.CC = headers.CC
		s.logger.WithField("cc", headers.CC).Debug("SMTP bridge: Using CC from email headers")
	}

	// Only set BCC if not already specified in JSON and headers have values
	if len(notification.EmailOptions.BCC) == 0 && len(headers.BCC) > 0 {
		notification.EmailOptions.BCC = headers.BCC
		s.logger.WithField("bcc", headers.BCC).Debug("SMTP bridge: Using BCC from email headers")
	}

	// Only set Reply-To if not already specified in JSON and header has a value
	if notification.EmailOptions.ReplyTo == "" && headers.ReplyTo != "" {
		notification.EmailOptions.ReplyTo = headers.ReplyTo
		s.logger.WithField("reply_to", headers.ReplyTo).Debug("SMTP bridge: Using Reply-To from email headers")
	}
}

// tryAgainLater asks the client to send its message again. It is not wrapped: the server refuses
// for good any error that is not an SMTPError.
func tryAgainLater() error {
	return &smtp.SMTPError{Code: 451, EnhancedCode: smtp.EnhancedCode{4, 3, 2}, Message: "Try again later"}
}
