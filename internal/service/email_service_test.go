package service

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	"github.com/Notifuse/notifuse/pkg/crypto"
	pkgmocks "github.com/Notifuse/notifuse/pkg/mocks"
	"github.com/Notifuse/notifuse/pkg/notifuse_mjml"
	"github.com/Notifuse/safe-mjml/mjml"
	"github.com/golang/mock/gomock"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEmailService_NewEmailService(t *testing.T) {
	// Setup the controller
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	// Setup mocks
	mockLogger := pkgmocks.NewMockLogger(ctrl)
	mockAuthService := mocks.NewMockAuthService(ctrl)
	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
	mockTemplateService := mocks.NewMockTemplateService(ctrl)
	mockHTTPClient := mocks.NewMockHTTPClient(ctrl)

	secretKey := "test-secret-key"
	webhookEndpoint := "https://webhook.test"
	apiEndpoint := "https://api.test"
	isDemo := false

	t.Run("successful service creation with all dependencies", func(t *testing.T) {
		// Call the constructor
		service := NewEmailService(
			mockLogger,
			mockAuthService,
			secretKey,
			isDemo,
			mockWorkspaceRepo,
			mockTemplateRepo,
			mockTemplateService,
			mockHTTPClient,
			webhookEndpoint,
			apiEndpoint, nil)

		// Verify the service is created and all fields are properly set
		require.NotNil(t, service)
		require.Equal(t, mockLogger, service.logger)
		require.Equal(t, mockAuthService, service.authService)
		require.Equal(t, secretKey, service.secretKey)
		require.Equal(t, mockWorkspaceRepo, service.workspaceRepo)
		require.Equal(t, mockTemplateRepo, service.templateRepo)
		require.Equal(t, mockTemplateService, service.templateService)
		require.Equal(t, mockHTTPClient, service.httpClient)
		require.Equal(t, webhookEndpoint, service.webhookEndpoint)
		require.Equal(t, apiEndpoint, service.apiEndpoint)

		// Verify all provider services are initialized
		require.NotNil(t, service.smtpService)
		require.NotNil(t, service.sesService)
		require.NotNil(t, service.sparkPostService)
		require.NotNil(t, service.postmarkService)
		require.NotNil(t, service.mailgunService)
		require.NotNil(t, service.mailjetService)
	})

	t.Run("service creation with nil dependencies", func(t *testing.T) {
		// Test that the constructor handles nil dependencies gracefully
		service := NewEmailService(
			nil,
			nil,
			"",
			false,
			nil,
			nil,
			nil,
			nil,
			"",
			"", nil)

		// Verify the service is still created (constructor doesn't validate inputs)
		require.NotNil(t, service)
		require.Nil(t, service.logger)
		require.Nil(t, service.authService)
		require.Equal(t, "", service.secretKey)
		require.Nil(t, service.workspaceRepo)
		require.Nil(t, service.templateRepo)
		require.Nil(t, service.templateService)
		require.Nil(t, service.httpClient)
		require.Equal(t, "", service.webhookEndpoint)
		require.Equal(t, "", service.apiEndpoint)

		// Provider services should still be initialized (they handle nil dependencies internally)
		require.NotNil(t, service.smtpService)
		require.NotNil(t, service.sesService)
		require.NotNil(t, service.sparkPostService)
		require.NotNil(t, service.postmarkService)
		require.NotNil(t, service.mailgunService)
		require.NotNil(t, service.mailjetService)
	})

	t.Run("service creation with empty string parameters", func(t *testing.T) {
		// Test with empty strings for string parameters
		service := NewEmailService(
			mockLogger,
			mockAuthService,
			"",
			false,
			mockWorkspaceRepo,
			mockTemplateRepo,
			mockTemplateService,
			mockHTTPClient,
			"",
			"", nil)

		require.NotNil(t, service)
		require.Equal(t, "", service.secretKey)
		require.Equal(t, "", service.webhookEndpoint)
		require.Equal(t, "", service.apiEndpoint)

		// Other dependencies should be set correctly
		require.Equal(t, mockLogger, service.logger)
		require.Equal(t, mockAuthService, service.authService)
		require.Equal(t, mockWorkspaceRepo, service.workspaceRepo)
	})

	t.Run("verify provider service initialization", func(t *testing.T) {
		service := NewEmailService(
			mockLogger,
			mockAuthService,
			secretKey,
			false,
			mockWorkspaceRepo,
			mockTemplateRepo,
			mockTemplateService,
			mockHTTPClient,
			webhookEndpoint,
			apiEndpoint, nil)

		// Test that getProviderService works for all provider types
		smtpService, err := service.getProviderService(domain.EmailProviderKindSMTP)
		require.NoError(t, err)
		require.NotNil(t, smtpService)
		require.Equal(t, service.smtpService, smtpService)

		sesService, err := service.getProviderService(domain.EmailProviderKindSES)
		require.NoError(t, err)
		require.NotNil(t, sesService)
		require.Equal(t, service.sesService, sesService)

		sparkPostService, err := service.getProviderService(domain.EmailProviderKindSparkPost)
		require.NoError(t, err)
		require.NotNil(t, sparkPostService)
		require.Equal(t, service.sparkPostService, sparkPostService)

		postmarkService, err := service.getProviderService(domain.EmailProviderKindPostmark)
		require.NoError(t, err)
		require.NotNil(t, postmarkService)
		require.Equal(t, service.postmarkService, postmarkService)

		mailgunService, err := service.getProviderService(domain.EmailProviderKindMailgun)
		require.NoError(t, err)
		require.NotNil(t, mailgunService)
		require.Equal(t, service.mailgunService, mailgunService)

		mailjetService, err := service.getProviderService(domain.EmailProviderKindMailjet)
		require.NoError(t, err)
		require.NotNil(t, mailjetService)
		require.Equal(t, service.mailjetService, mailjetService)
	})

	t.Run("verify service type and interface compliance", func(t *testing.T) {
		service := NewEmailService(
			mockLogger,
			mockAuthService,
			secretKey,
			false,
			mockWorkspaceRepo,
			mockTemplateRepo,
			mockTemplateService,
			mockHTTPClient,
			webhookEndpoint,
			apiEndpoint, nil)

		// Verify the service implements the expected interface (compile-time check)
		var _ domain.EmailServiceInterface = service

		// Verify the service is of the correct type
		require.IsType(t, &EmailService{}, service)
	})

	t.Run("verify constructor parameters are used correctly", func(t *testing.T) {
		// Use specific values to verify they're set correctly
		specificSecretKey := "specific-secret-key-12345"
		specificWebhookEndpoint := "https://specific-webhook.example.com/webhook"
		specificAPIEndpoint := "https://specific-api.example.com/api"

		service := NewEmailService(
			mockLogger,
			mockAuthService,
			specificSecretKey,
			false,
			mockWorkspaceRepo,
			mockTemplateRepo,
			mockTemplateService,
			mockHTTPClient,
			specificWebhookEndpoint,
			specificAPIEndpoint, nil)

		// Verify specific values are set correctly
		require.Equal(t, specificSecretKey, service.secretKey)
		require.Equal(t, specificWebhookEndpoint, service.webhookEndpoint)
		require.Equal(t, specificAPIEndpoint, service.apiEndpoint)
	})
}

// emailOwner builds an owner row, for the cases that exercise TestEmailProvider
// past its role gate: testing a provider is reserved to the owner.
func emailOwner() *domain.UserWorkspace {
	return &domain.UserWorkspace{
		UserID:      "user-123",
		WorkspaceID: "workspace-123",
		Role:        "owner",
	}
}

func TestEmailService_TestEmailProvider(t *testing.T) {
	// Setup the controller
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	// Setup mocks
	mockLogger := pkgmocks.NewMockLogger(ctrl)
	mockAuthService := mocks.NewMockAuthService(ctrl)
	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
	mockTemplateService := mocks.NewMockTemplateService(ctrl)
	mockHTTPClient := mocks.NewMockHTTPClient(ctrl)

	// Create a mock email provider service using the generated mock
	mockSESService := mocks.NewMockEmailProviderService(ctrl)

	secretKey := "test-secret-key"
	webhookEndpoint := "https://webhook.test"

	// Create the email service with the generated mock
	emailService := EmailService{
		logger:          mockLogger,
		authService:     mockAuthService,
		secretKey:       secretKey,
		workspaceRepo:   mockWorkspaceRepo,
		templateRepo:    mockTemplateRepo,
		templateService: mockTemplateService,
		httpClient:      mockHTTPClient,
		webhookEndpoint: webhookEndpoint,
		sesService:      mockSESService,
	}

	ctx := context.Background()
	workspaceID := "workspace-123"
	toEmail := "test@example.com"

	t.Run("Success with SES provider", func(t *testing.T) {
		// Create a provider for testing
		provider := domain.EmailProvider{
			Kind: domain.EmailProviderKindSES,
			Senders: []domain.EmailSender{
				{
					Email: "sender@example.com",
					Name:  "Test Sender",
				},
			},
			SES: &domain.AmazonSESSettings{
				Region:    "us-east-1",
				AccessKey: "test-access-key",
				SecretKey: "test-secret-key",
			},
		}

		// Set up authentication mock
		mockAuthService.EXPECT().
			AuthenticateUserForWorkspace(gomock.Any(), workspaceID).
			Return(ctx, &domain.User{ID: "user-123"}, emailOwner(), nil)

		// Provider should send an email - use gomock's Any matcher to be flexible
		mockSESService.EXPECT().
			SendEmail(
				gomock.Any(),
				gomock.Any(),
			).Return(nil)

		// Call method under test
		err := emailService.TestEmailProvider(ctx, workspaceID, "", provider, toEmail)

		// Assertions
		require.NoError(t, err)
	})

	t.Run("Authentication failure", func(t *testing.T) {
		provider := domain.EmailProvider{
			Kind: domain.EmailProviderKindSES,
			Senders: []domain.EmailSender{
				{
					Email: "sender@example.com",
					Name:  "Test Sender",
				},
			},
			SES: &domain.AmazonSESSettings{
				Region:    "us-east-1",
				AccessKey: "test-access-key",
				SecretKey: "test-secret-key",
			},
		}

		mockAuthService.EXPECT().
			AuthenticateUserForWorkspace(gomock.Any(), workspaceID).
			Return(ctx, nil, nil, assert.AnError)

		// Call method under test
		err := emailService.TestEmailProvider(ctx, workspaceID, "", provider, toEmail)

		// Assertions
		require.Error(t, err)
	})

	t.Run("Provider validation failure", func(t *testing.T) {
		// Create an invalid provider with no senders
		provider := domain.EmailProvider{
			Kind:    domain.EmailProviderKindSES,
			Senders: []domain.EmailSender{}, // No senders at all
			SES: &domain.AmazonSESSettings{
				Region:    "us-east-1",
				AccessKey: "test-access-key",
				SecretKey: "test-secret-key",
			},
		}

		mockAuthService.EXPECT().
			AuthenticateUserForWorkspace(gomock.Any(), workspaceID).
			Return(ctx, &domain.User{ID: "user-123"}, emailOwner(), nil)

		// Call method under test
		err := emailService.TestEmailProvider(ctx, workspaceID, "", provider, toEmail)

		// Assertions
		require.Error(t, err)
		assert.Contains(t, err.Error(), "at least one sender is required")
	})

	t.Run("Email sending failure", func(t *testing.T) {
		provider := domain.EmailProvider{
			Kind: domain.EmailProviderKindSES,
			Senders: []domain.EmailSender{
				{
					Email: "sender@example.com",
					Name:  "Test Sender",
				},
			},
			SES: &domain.AmazonSESSettings{
				Region:    "us-east-1",
				AccessKey: "test-access-key",
				SecretKey: "test-secret-key",
			},
		}

		mockAuthService.EXPECT().
			AuthenticateUserForWorkspace(gomock.Any(), workspaceID).
			Return(ctx, &domain.User{ID: "user-123"}, emailOwner(), nil)

		mockSESService.EXPECT().
			SendEmail(
				gomock.Any(),
				gomock.Any(),
			).Return(assert.AnError)

		// Call method under test
		err := emailService.TestEmailProvider(ctx, workspaceID, "", provider, toEmail)

		// Assertions
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to test provider")
	})

	t.Run("Owner testing a saved integration sends with its stored secret", func(t *testing.T) {
		// The console cannot echo a stored secret back, so it posts the saved
		// integration with the secret blank; the test must still authenticate with
		// the stored one, or it reports a working provider as broken.
		const integrationID = "integration-ses"
		provider := domain.EmailProvider{
			Kind:    domain.EmailProviderKindSES,
			Senders: []domain.EmailSender{{Email: "sender@example.com", Name: "Test Sender"}},
			SES: &domain.AmazonSESSettings{
				Region:    "us-east-1",
				AccessKey: "test-access-key",
				SecretKey: "",
			},
		}
		workspace := &domain.Workspace{
			ID: workspaceID,
			Integrations: []domain.Integration{{
				ID:   integrationID,
				Type: domain.IntegrationTypeEmail,
				EmailProvider: domain.EmailProvider{
					Kind:    domain.EmailProviderKindSES,
					Senders: []domain.EmailSender{{Email: "sender@example.com", Name: "Test Sender"}},
					SES: &domain.AmazonSESSettings{
						Region:    "us-east-1",
						AccessKey: "test-access-key",
						SecretKey: "stored-secret-key",
					},
				},
			}},
		}

		mockAuthService.EXPECT().
			AuthenticateUserForWorkspace(gomock.Any(), workspaceID).
			Return(ctx, &domain.User{ID: "user-123"}, emailOwner(), nil)
		mockWorkspaceRepo.EXPECT().GetByID(gomock.Any(), workspaceID).Return(workspace, nil)

		var sent domain.SendEmailProviderRequest
		mockSESService.EXPECT().
			SendEmail(gomock.Any(), gomock.Any()).
			DoAndReturn(func(_ context.Context, request domain.SendEmailProviderRequest) error {
				sent = request
				return nil
			})

		err := emailService.TestEmailProvider(ctx, workspaceID, integrationID, provider, toEmail)

		require.NoError(t, err)
		require.NotNil(t, sent.Provider)
		require.NotNil(t, sent.Provider.SES)
		assert.Equal(t, "stored-secret-key", sent.Provider.SES.SecretKey)
	})
}

func TestEmailService_SendEmail(t *testing.T) {
	// Setup the controller
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	// Setup mocks
	mockLogger := pkgmocks.NewMockLogger(ctrl)
	mockAuthService := mocks.NewMockAuthService(ctrl)
	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
	mockTemplateService := mocks.NewMockTemplateService(ctrl)
	mockHTTPClient := mocks.NewMockHTTPClient(ctrl)

	// Create mocks for each email provider service using generated mocks
	mockSESService := mocks.NewMockEmailProviderService(ctrl)

	// Create the email service
	emailService := EmailService{
		logger:          mockLogger,
		authService:     mockAuthService,
		secretKey:       "test-secret-key",
		workspaceRepo:   mockWorkspaceRepo,
		templateRepo:    mockTemplateRepo,
		templateService: mockTemplateService,
		httpClient:      mockHTTPClient,
		webhookEndpoint: "https://webhook.test",
		sesService:      mockSESService,
	}

	ctx := context.Background()
	workspaceID := "workspace-123"
	fromAddress := "sender@example.com"
	fromName := "Test Sender"
	toEmail := "recipient@example.com"
	subject := "Test Subject"
	content := "<html><body>Test content</body></html>"
	messageID := uuid.New().String()
	options := domain.EmailOptions{
		ReplyTo: "",
		CC:      nil,
		BCC:     nil,
	}

	t.Run("Basic SES provider", func(t *testing.T) {
		provider := domain.EmailProvider{
			Kind: domain.EmailProviderKindSES,
			Senders: []domain.EmailSender{
				{
					ID:    uuid.New().String(),
					Email: "default@example.com",
					Name:  "Default Sender",
				},
			},
			SES: &domain.AmazonSESSettings{
				Region:    "us-east-1",
				AccessKey: "test-access-key",
				SecretKey: "test-secret-key",
			},
		}

		// Set expectation
		mockSESService.EXPECT().
			SendEmail(
				gomock.Any(),
				gomock.Any(),
			).Return(nil)

		// Call method under test
		request := domain.SendEmailProviderRequest{
			WorkspaceID:   workspaceID,
			IntegrationID: "test-integration-id",
			MessageID:     messageID,
			FromAddress:   fromAddress,
			FromName:      fromName,
			To:            toEmail,
			Subject:       subject,
			Content:       content,
			Provider:      &provider,
			EmailOptions:  options,
		}
		err := emailService.SendEmail(ctx, request, false)

		// Assertions
		require.NoError(t, err)
	})

	t.Run("Unsupported provider kind", func(t *testing.T) {
		provider := domain.EmailProvider{
			Kind: "unsupported",
		}

		// Call method under test
		request := domain.SendEmailProviderRequest{
			WorkspaceID:   workspaceID,
			IntegrationID: "test-integration-id",
			MessageID:     messageID,
			FromAddress:   fromAddress,
			FromName:      fromName,
			To:            toEmail,
			Subject:       subject,
			Content:       content,
			Provider:      &provider,
			EmailOptions:  options,
		}
		err := emailService.SendEmail(ctx, request, false)

		// Assertions
		require.Error(t, err)
		assert.Contains(t, err.Error(), "unsupported provider kind")
	})
}

func TestEmailService_getProviderService(t *testing.T) {
	// Setup the controller
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	// Setup mocks
	mockLogger := pkgmocks.NewMockLogger(ctrl)
	mockAuthService := mocks.NewMockAuthService(ctrl)
	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
	mockTemplateService := mocks.NewMockTemplateService(ctrl)
	mockHTTPClient := mocks.NewMockHTTPClient(ctrl)

	// Email provider services using generated mocks
	mockSMTPService := mocks.NewMockEmailProviderService(ctrl)
	mockSESService := mocks.NewMockEmailProviderService(ctrl)
	mockSparkPostService := mocks.NewMockEmailProviderService(ctrl)
	mockPostmarkService := mocks.NewMockEmailProviderService(ctrl)
	mockMailgunService := mocks.NewMockEmailProviderService(ctrl)
	mockMailjetService := mocks.NewMockEmailProviderService(ctrl)

	// Create the email service
	emailService := EmailService{
		logger:           mockLogger,
		authService:      mockAuthService,
		workspaceRepo:    mockWorkspaceRepo,
		templateRepo:     mockTemplateRepo,
		templateService:  mockTemplateService,
		httpClient:       mockHTTPClient,
		smtpService:      mockSMTPService,
		sesService:       mockSESService,
		sparkPostService: mockSparkPostService,
		postmarkService:  mockPostmarkService,
		mailgunService:   mockMailgunService,
		mailjetService:   mockMailjetService,
	}

	tests := []struct {
		name         string
		providerKind domain.EmailProviderKind
		expected     domain.EmailProviderService
		expectError  bool
	}{
		{
			name:         "SMTP provider",
			providerKind: domain.EmailProviderKindSMTP,
			expected:     mockSMTPService,
			expectError:  false,
		},
		{
			name:         "SES provider",
			providerKind: domain.EmailProviderKindSES,
			expected:     mockSESService,
			expectError:  false,
		},
		{
			name:         "SparkPost provider",
			providerKind: domain.EmailProviderKindSparkPost,
			expected:     mockSparkPostService,
			expectError:  false,
		},
		{
			name:         "Postmark provider",
			providerKind: domain.EmailProviderKindPostmark,
			expected:     mockPostmarkService,
			expectError:  false,
		},
		{
			name:         "Mailgun provider",
			providerKind: domain.EmailProviderKindMailgun,
			expected:     mockMailgunService,
			expectError:  false,
		},
		{
			name:         "Mailjet provider",
			providerKind: domain.EmailProviderKindMailjet,
			expected:     mockMailjetService,
			expectError:  false,
		},
		{
			name:         "Unsupported provider",
			providerKind: "unsupported",
			expected:     nil,
			expectError:  true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			providerService, err := emailService.getProviderService(tc.providerKind)

			if tc.expectError {
				assert.Error(t, err)
				assert.Nil(t, providerService)
			} else {
				assert.NoError(t, err)
				assert.Equal(t, tc.expected, providerService)
			}
		})
	}
}

func TestEmailService_VisitLink(t *testing.T) {
	const host = "click.notifuse.test"
	const shop = "https://shop.example.com/product?utm_source=news"
	// The unsubscribe and preferences links hold the raw email of the recipient, and are built on
	// the host that serves the redirect.
	for name, tc := range map[string]struct {
		link  string
		hosts []string
		want  string
	}{
		"a destination":                         {shop, []string{host}, shop},
		"a destination, behind a proxy":         {shop, []string{"notifuse:8080", host}, shop},
		"a destination, no known host":          {shop, nil, shop},
		"no link":                               {"", []string{host}, ""},
		"not http":                              {"mailto:someone@example.com", []string{host}, ""},
		"too long":                              {"https://example.com/?q=" + strings.Repeat("a", 2048), []string{host}, ""},
		"back at the instance":                  {"https://click.notifuse.test/unsubscribe?email=someone@example.com", []string{host}, ""},
		"back at the instance, in capitals":     {"https://Click.Notifuse.Test/notification-center?email=someone@example.com", []string{host}, ""},
		"back at a forwarded host":              {"https://click.notifuse.test/unsubscribe?email=someone@example.com", []string{"notifuse:8080", host}, ""},
		"back at the Host, forwarded ones next": {"https://click.notifuse.test/unsubscribe?email=someone@example.com", []string{host, "edge.example"}, ""},
		"own host, link with a port":            {"https://click.notifuse.test:8443/unsubscribe?email=someone@example.com", []string{host}, ""},
		"own host with a port, link without":    {"http://notifuse/unsubscribe?email=someone@example.com", []string{"notifuse:8080"}, ""},
		"own host with a trailing dot":          {"https://click.notifuse.test./unsubscribe?email=someone@example.com", []string{host}, ""},
		"own host in Punycode, link in Unicode": {"https://café.example/unsubscribe?email=someone@example.com", []string{"xn--caf-dma.example"}, ""},
		"own host in IPv6":                      {"http://[2001:db8::1]:8080/unsubscribe-oneclick?email=someone@example.com", []string{"127.0.0.1:8080", "[2001:db8::1]"}, ""},
		"a host that only ends like an own one": {"https://evil-click.notifuse.test/landing", []string{host, "api.notifuse.test"}, "https://evil-click.notifuse.test/landing"},
	} {
		t.Run(name, func(t *testing.T) {
			for _, verified := range []bool{true, false} {
				interactions := mocks.NewMockSendInteractions(gomock.NewController(t))
				interactions.EXPECT().RecordClick(gomock.Any(), "ws", "msg", tc.want, verified).Return(nil)
				service := EmailService{}
				service.SetSendInteractions(interactions)
				require.NoError(t, service.VisitLink(context.Background(), "msg", "ws", tc.link, tc.hosts, verified))
			}
		})
	}
}

// TestSanitizeClickedURL_CollapsesPerRecipientIdentityTokens is the assertion the
// whole strip exists for. The recorded URL becomes a JSONB key in clicked_links
// and per-link reporting groups by that key, so a token that varies per
// recipient would turn one row per link into one row per recipient.
func TestSanitizeClickedURL_CollapsesPerRecipientIdentityTokens(t *testing.T) {
	const secretKey = "workspace-secret-key-32-chars-min!"
	const link = "https://shop.example.com/product?utm_source=news"
	const requestHost = "click.notifuse.test"

	now := time.Now()

	t.Run("Two recipients clicking the same link record one key", func(t *testing.T) {
		aliceToken, err := domain.BuildWebIdentifyToken("alice@example.com", "", secretKey, domain.WebIdentifyTokenTTL, now)
		require.NoError(t, err)
		bobToken, err := domain.BuildWebIdentifyToken("bob@example.com", "", secretKey, domain.WebIdentifyTokenTTL, now)
		require.NoError(t, err)

		aliceURL := link + "&" + domain.WebIdentifyQueryParam + "=" + aliceToken
		bobURL := link + "&" + domain.WebIdentifyQueryParam + "=" + bobToken
		require.NotEqual(t, aliceURL, bobURL, "the two recipients must not share a destination URL, or the test proves nothing")

		recordedForAlice := sanitizeClickedURL(aliceURL, []string{requestHost})
		recordedForBob := sanitizeClickedURL(bobURL, []string{requestHost})

		assert.Equal(t, link, recordedForAlice)
		assert.Equal(t, recordedForAlice, recordedForBob, "both clicks must aggregate under a single clicked_links key")
		assert.NotContains(t, recordedForAlice, domain.WebIdentifyQueryParam, "no bearer identity credential may reach the workspace database")
	})

	t.Run("Two sends to the same recipient also record one key", func(t *testing.T) {
		// The token is encrypted over a fresh random nonce per call, so even one
		// recipient receiving the same campaign twice carries two distinct URLs.
		first, err := domain.BuildWebIdentifyToken("alice@example.com", "", secretKey, domain.WebIdentifyTokenTTL, now)
		require.NoError(t, err)
		second, err := domain.BuildWebIdentifyToken("alice@example.com", "", secretKey, domain.WebIdentifyTokenTTL, now)
		require.NoError(t, err)
		require.NotEqual(t, first, second, "EncryptString must seed a fresh nonce per call")

		assert.Equal(t,
			sanitizeClickedURL(link+"&"+domain.WebIdentifyQueryParam+"="+first, []string{requestHost}),
			sanitizeClickedURL(link+"&"+domain.WebIdentifyQueryParam+"="+second, []string{requestHost}))
	})
}

func TestSanitizeClickedURL_IdentifyTokenStripping(t *testing.T) {
	const requestHost = "click.notifuse.test"

	testCases := []struct {
		name     string
		url      string
		expected string
	}{
		{
			name:     "URL without an identify token is recorded byte-identical",
			url:      "https://shop.example.com/product?utm_source=news&utm_medium=email",
			expected: "https://shop.example.com/product?utm_source=news&utm_medium=email",
		},
		{
			name:     "Identify token as the only parameter leaves no dangling question mark",
			url:      "https://shop.example.com/product?nf_id=abc123",
			expected: "https://shop.example.com/product",
		},
		{
			name:     "Identify token among other parameters keeps their order",
			url:      "https://shop.example.com/product?utm_source=news&nf_id=abc123&utm_medium=email",
			expected: "https://shop.example.com/product?utm_source=news&utm_medium=email",
		},
		{
			name:     "Identify token first",
			url:      "https://shop.example.com/product?nf_id=abc123&utm_source=news",
			expected: "https://shop.example.com/product?utm_source=news",
		},
		{
			name:     "Identify token without a value",
			url:      "https://shop.example.com/product?nf_id&utm_source=news",
			expected: "https://shop.example.com/product?utm_source=news",
		},
		{
			name:     "A parameter merely starting with the token name is kept",
			url:      "https://shop.example.com/product?nf_ident=1&nf_id=abc123",
			expected: "https://shop.example.com/product?nf_ident=1",
		},
		{
			name:     "The fragment is not a query string",
			url:      "https://shop.example.com/product?utm_source=news#nf_id=abc123",
			expected: "https://shop.example.com/product?utm_source=news#nf_id=abc123",
		},
		{
			name:     "The fragment survives the strip",
			url:      "https://shop.example.com/product?nf_id=abc123#reviews",
			expected: "https://shop.example.com/product#reviews",
		},
		{
			name:     "An unrendered Liquid placeholder is preserved verbatim",
			url:      "https://shop.example.com/{{ contact.first_name }}?nf_id=abc123&utm_source=news",
			expected: "https://shop.example.com/{{ contact.first_name }}?utm_source=news",
		},
		{
			name:     "Userinfo and port are preserved",
			url:      "http://user:pw@shop.example.com:8443/product?nf_id=abc123",
			expected: "http://user:pw@shop.example.com:8443/product",
		},
		{
			name:     "A stray percent sign is recorded as written",
			url:      "https://shop.example.com/50%off?nf_id=abc123&utm_source=news",
			expected: "https://shop.example.com/50%off?utm_source=news",
		},
		{
			name:     "An invalid escape is recorded as written",
			url:      "https://shop.example.com/%zz",
			expected: "https://shop.example.com/%zz",
		},
		{
			name:     "Surrounding spaces and line breaks are trimmed from the recorded key",
			url:      " https://shop.example.com/sa\r\nle?nf_id=abc123 ",
			expected: "https://shop.example.com/sale",
		},
		{
			name:     "A trailing space net/url accepts keeps the key it was always recorded under",
			url:      "https://shop.example.com/sale ",
			expected: "https://shop.example.com/sale ",
		},
		{
			name:     "A percent sign in the host is not a destination",
			url:      "https://click.notifuse.test%/unsubscribe?email=someone@example.com",
			expected: "",
		},
		{
			name:     "A percent sign in the host is not a destination, escaped either",
			url:      "https://click.notifuse.test%25/unsubscribe?email=someone@example.com",
			expected: "",
		},
		{
			name:     "An IPv6 zone is not refused for its percent sign",
			url:      "https://[fe80::1%25en0]/50%off",
			expected: "https://[fe80::1%25en0]/50%off",
		},
		{
			name:     "A stray percent sign does not rescue a link back to the request host",
			url:      "https://click.notifuse.test/50%off",
			expected: "",
		},
		{
			name:     "A stray percent sign does not rescue a non-http scheme",
			url:      "ftp://files.example.com/50%off",
			expected: "",
		},
		{
			name:     "Unparseable URL degrades to aggregate-only",
			url:      "https://shop example.com/product?nf_id=abc123",
			expected: "",
		},
		{
			name:     "A token on a link back to the request host does not rescue it",
			url:      "https://click.notifuse.test/unsubscribe?email=someone@example.com&nf_id=abc123",
			expected: "",
		},
		{
			name:     "A token on a non-http scheme does not rescue it",
			url:      "ftp://files.example.com/report.pdf?nf_id=abc123",
			expected: "",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.expected, sanitizeClickedURL(tc.url, []string{requestHost}))
		})
	}
}

func TestSanitizeClickedURL_LengthCapIgnoresTheIdentifyToken(t *testing.T) {
	const secretKey = "workspace-secret-key-32-chars-min!"
	const requestHost = "click.notifuse.test"

	token, err := domain.BuildWebIdentifyToken("alice@example.com", "", secretKey, domain.WebIdentifyTokenTTL, time.Now())
	require.NoError(t, err)

	t.Run("A URL only over the cap because of the token is still recorded", func(t *testing.T) {
		prefix := "https://shop.example.com/product?q="
		atCap := prefix + strings.Repeat("a", maxRecordedClickedURLLength-len(prefix))
		withToken := atCap + "&" + domain.WebIdentifyQueryParam + "=" + token

		require.Len(t, atCap, maxRecordedClickedURLLength)
		require.Greater(t, len(withToken), maxRecordedClickedURLLength, "the token must be what pushes this URL over the cap")

		assert.Equal(t, atCap, sanitizeClickedURL(withToken, []string{requestHost}))
	})

	t.Run("A URL still over the cap once stripped degrades to aggregate-only", func(t *testing.T) {
		prefix := "https://shop.example.com/product?q="
		overCap := prefix + strings.Repeat("a", maxRecordedClickedURLLength-len(prefix)+1)
		withToken := overCap + "&" + domain.WebIdentifyQueryParam + "=" + token

		assert.Empty(t, sanitizeClickedURL(withToken, []string{requestHost}))
	})
}

func TestEmailServiceLeavesOpensAndClicksToTheSendingEngine(t *testing.T) {
	ctrl := gomock.NewController(t)
	log := pkgmocks.NewMockLogger(ctrl)
	log.EXPECT().Error(gomock.Any()).AnyTimes()
	svc := EmailService{logger: log}
	interactions := mocks.NewMockSendInteractions(ctrl)
	svc.SetSendInteractions(interactions)
	ctx, failure := context.Background(), errors.New("the database is away")

	interactions.EXPECT().RecordOpen(ctx, "ws", "msg").Return(nil)
	require.NoError(t, svc.OpenEmail(ctx, "msg", "ws"))
	interactions.EXPECT().RecordOpen(ctx, "ws", "msg").Return(failure)
	require.ErrorIs(t, svc.OpenEmail(ctx, "msg", "ws"), failure)

	interactions.EXPECT().RecordClick(ctx, "ws", "msg", "https://shop.test/a", true).Return(nil)
	require.NoError(t, svc.VisitLink(ctx, "msg", "ws", "https://shop.test/a", []string{"mail.test"}, true))
	interactions.EXPECT().RecordClick(ctx, "ws", "msg", "", true).Return(nil)
	require.NoError(t, svc.VisitLink(ctx, "msg", "ws", "https://mail.test/unsubscribe", []string{"mail.test"}, true), "a link back to the instance is not kept")
	interactions.EXPECT().RecordClick(ctx, "ws", "msg", "", false).Return(failure)
	require.ErrorIs(t, svc.VisitLink(ctx, "msg", "ws", "", nil, false), failure)
}

func TestEmailService_SendEmail_RefusesARetiredProvider(t *testing.T) {
	for _, kind := range []domain.EmailProviderKind{domain.EmailProviderKindMailjet, domain.EmailProviderKindSparkPost} {
		t.Run(string(kind), func(t *testing.T) {
			provider := mocks.NewMockEmailProviderService(gomock.NewController(t)) // called by nobody
			emailService := EmailService{mailjetService: provider, sparkPostService: provider}

			err := emailService.SendEmail(context.Background(), domain.SendEmailProviderRequest{Provider: &domain.EmailProvider{Kind: kind}}, false)

			var retired *domain.ErrProviderRetired
			require.ErrorAs(t, err, &retired)
			assert.Equal(t, kind, retired.Kind)
			assert.EqualError(t, err, "provider_retired: emails no longer leave through "+string(kind)+", choose another email integration")
		})
	}
}

func TestEmailService_SendEmail_PlainTextVersion(t *testing.T) {
	provider := domain.EmailProvider{
		Kind:    domain.EmailProviderKindSES,
		Senders: []domain.EmailSender{{ID: "s1", Email: "default@example.com", Name: "Default Sender"}},
		SES:     &domain.AmazonSESSettings{Region: "us-east-1", AccessKey: "k", SecretKey: "s"},
	}
	newRequest := func(content, text string) domain.SendEmailProviderRequest {
		return domain.SendEmailProviderRequest{
			WorkspaceID:   "workspace-123",
			IntegrationID: "integration-1",
			MessageID:     "message-1",
			FromAddress:   "sender@example.com",
			FromName:      "Sender",
			To:            "recipient@example.com",
			Subject:       "Subject",
			Content:       content,
			TextContent:   text,
			Provider:      &provider,
		}
	}

	tests := []struct {
		name     string
		content  string
		text     string
		wantText string
	}{
		{
			name:     "an empty text is generated from the HTML",
			content:  `<html><body><p>Hello Camille</p><a href="https://example.com/track">Track</a></body></html>`,
			wantText: "Hello Camille\n\nTrack (https://example.com/track)\n",
		},
		{
			name:     "a whitespace-only text is generated from the HTML",
			content:  "<p>Hello</p>",
			text:     " \n\t",
			wantText: "Hello\n",
		},
		{
			name:     "a text given by the caller is sent as is",
			content:  "<p>Hello</p>",
			text:     "Custom text {{ kept }}",
			wantText: "Custom text {{ kept }}",
		},
		{
			name:     "HTML with nothing to read gives no text",
			content:  `<img src="https://example.com/pixel.gif" alt="">`,
			wantText: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			defer ctrl.Finish()

			mockSESService := mocks.NewMockEmailProviderService(ctrl)
			emailService := EmailService{sesService: mockSESService}

			var got domain.SendEmailProviderRequest
			mockSESService.EXPECT().SendEmail(gomock.Any(), gomock.Any()).
				DoAndReturn(func(_ context.Context, req domain.SendEmailProviderRequest) error {
					got = req
					return nil
				})

			err := emailService.SendEmail(context.Background(), newRequest(tt.content, tt.text), true)

			require.NoError(t, err)
			assert.Equal(t, tt.wantText, got.TextContent)
			assert.Equal(t, tt.content, got.Content, "the HTML is never changed")
		})
	}

	t.Run("demo mode sends nothing", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		mockSESService := mocks.NewMockEmailProviderService(ctrl)
		emailService := EmailService{sesService: mockSESService, isDemo: true}

		require.NoError(t, emailService.SendEmail(context.Background(), newRequest("<p>Hello</p>", ""), true))
	})
}

// buildFixture builds one email with buildTemplateEmail, and keeps what the compiler was given.
type buildFixture struct {
	workspace *domain.Workspace
	template  *domain.Template
	request   domain.SendEmailRequest
	companies domain.TemplateCompanyReader
	// What the compiler answers, and how many warnings the build logs.
	response     *domain.CompileTemplateResponse
	compileError error
	warnings     int

	compiled domain.CompileTemplateRequest
}

func newBuildFixture() *buildFixture {
	html := "<h1>Welcome!</h1>"
	return &buildFixture{
		workspace: &domain.Workspace{ID: "ws", Settings: domain.WorkspaceSettings{DefaultLanguage: "en", SecretKey: referenceSecret}},
		template: &domain.Template{ID: "tpl", Version: 7, Email: &domain.EmailTemplate{
			Subject:          "Welcome {{ name }}",
			VisualEditorTree: &notifuse_mjml.MJMLBlock{BaseBlock: notifuse_mjml.NewBaseBlock("root", notifuse_mjml.MJMLComponentMjml)},
		}},
		request: domain.SendEmailRequest{
			WorkspaceID: "ws", IntegrationID: "tx", MessageID: builderMessageID, Contact: &domain.Contact{Email: "ada@example.com"},
			TemplateConfig:   domain.ChannelTemplate{TemplateID: "tpl"},
			MessageData:      domain.MessageData{Data: domain.MapOfAny{"name": "Ada"}},
			TrackingSettings: notifuse_mjml.TrackingSettings{EnableTracking: true},
			EmailProvider: &domain.EmailProvider{
				Kind: domain.EmailProviderKindSES, SES: &domain.AmazonSESSettings{Region: "us-east-1"},
				Senders: []domain.EmailSender{{ID: "main", Email: "hello@example.com", Name: "Hello", IsDefault: true}},
			},
		},
		response: &domain.CompileTemplateResponse{Success: true, HTML: &html},
	}
}

func (f *buildFixture) build(t *testing.T) (*templateEmail, error) {
	t.Helper()
	ctrl := gomock.NewController(t)
	log := pkgmocks.NewMockLogger(ctrl)
	log.EXPECT().WithFields(gomock.Any()).Return(log).AnyTimes()
	log.EXPECT().WithField(gomock.Any(), gomock.Any()).Return(log).AnyTimes()
	log.EXPECT().Debug(gomock.Any()).AnyTimes()
	log.EXPECT().Error(gomock.Any()).AnyTimes()
	log.EXPECT().Warn(gomock.Any()).Times(f.warnings)
	templates := mocks.NewMockTemplateService(ctrl)
	templates.EXPECT().GetTemplateByID(gomock.Any(), "ws", "tpl", int64(0)).Return(f.template, nil)
	templates.EXPECT().CompileTemplate(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, request domain.CompileTemplateRequest) (*domain.CompileTemplateResponse, error) {
		f.compiled = request
		return f.response, f.compileError
	}).AnyTimes()
	service := &EmailService{logger: log, templateService: templates, companyReader: f.companies, apiEndpoint: "https://track.notifuse.test"}
	return service.buildTemplateEmail(context.Background(), f.request, f.workspace)
}

func TestTemplateEmailContent(t *testing.T) {
	t.Run("the version and the data it was made of", func(t *testing.T) {
		f := newBuildFixture()
		email, err := f.build(t)
		require.NoError(t, err)
		assert.EqualValues(t, 7, email.TemplateVersion)
		assert.Equal(t, f.request.MessageData, email.MessageData)
		assert.Equal(t, "ada@example.com", email.Request.To)
		assert.Equal(t, *f.response.HTML, email.Request.Content)
		assert.Equal(t, domain.TrackingSigningKey(referenceSecret), f.compiled.TrackingSettings.SigningKey, "its links are signed")
	})
	for name, tt := range map[string]struct {
		subject, preview *string
		want             string
	}{
		"nothing chosen by the send":  {nil, nil, "Welcome Ada"},
		"an empty subject is none":    {strPtr(""), nil, "Welcome Ada"},
		"a subject of the send":       {strPtr("Changed {{ name }}"), nil, "Changed Ada"},
		"a preview text for the send": {nil, strPtr("Changed preview"), "Welcome Ada"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newBuildFixture()
			f.request.EmailOptions = domain.EmailOptions{Subject: tt.subject, SubjectPreview: tt.preview}
			email, err := f.build(t)
			require.NoError(t, err)
			assert.Equal(t, tt.want, email.Request.Subject)
			assert.Equal(t, tt.preview, f.compiled.SubjectPreviewOverride)
		})
	}
}

func TestTemplateEmailThatDoesNotRender(t *testing.T) {
	var render *domain.TemplateRenderError
	for name, tt := range map[string]struct {
		edit    func(*buildFixture)
		wantErr string
		wantAs  any
	}{
		"compiler away": {func(f *buildFixture) { f.response, f.compileError = nil, errors.New("away") }, "failed to compile template: away", nil},
		"template refused": {func(f *buildFixture) {
			f.response = &domain.CompileTemplateResponse{Error: &mjml.Error{Message: "bad tag"}}
		}, "template compilation failed: bad tag", &render},
		"no HTML": {func(f *buildFixture) { f.response.HTML = nil }, "template compilation failed", &render},
		"subject of the send": {func(f *buildFixture) { f.request.EmailOptions.Subject = strPtr("{% if %}") },
			"failed to process subject override with Liquid", &render},
	} {
		t.Run(name, func(t *testing.T) {
			f := newBuildFixture()
			tt.edit(f)
			email, err := f.build(t)
			require.ErrorContains(t, err, tt.wantErr)
			assert.Nil(t, email)
			if tt.wantAs != nil {
				assert.ErrorAs(t, err, tt.wantAs)
			}
		})
	}
}

func webAnalyticsOnShop() *domain.WebAnalyticsSettings {
	return &domain.WebAnalyticsSettings{Enabled: true, IdentifyFromEmailLinks: true, AllowedDomains: []string{"shop.example.com", "*.blog.example.com"}}
}

// The links of an email carry a token that names its recipient on the site of the workspace. It is
// a credential: it is made only for an email that a single inbox gets and whose links can carry it,
// and handed only to the hosts the workspace declared.
func TestTemplateEmailIdentifiesItsRecipient(t *testing.T) {
	type settings = notifuse_mjml.TrackingSettings
	for name, tt := range map[string]struct {
		analytics func(*domain.WebAnalyticsSettings)
		options   domain.EmailOptions
		tracking  settings
		noSecret  bool
		want      bool
	}{
		"declared domains":               {tracking: settings{EnableTracking: true}, want: true},
		"analytics off":                  {analytics: func(a *domain.WebAnalyticsSettings) { a.Enabled = false }, tracking: settings{EnableTracking: true}},
		"identification not asked for":   {analytics: func(a *domain.WebAnalyticsSettings) { a.IdentifyFromEmailLinks = false }, tracking: settings{EnableTracking: true}},
		"no declared domain":             {analytics: func(a *domain.WebAnalyticsSettings) { a.AllowedDomains = nil }, tracking: settings{EnableTracking: true}},
		"no secret: sent without it":     {noSecret: true, tracking: settings{EnableTracking: true}},
		"a copy":                         {options: domain.EmailOptions{CC: []string{"a@example.com"}}, tracking: settings{EnableTracking: true}},
		"a hidden copy":                  {options: domain.EmailOptions{BCC: []string{"b@example.com"}}, tracking: settings{EnableTracking: true}},
		"other options, empty copies":    {options: domain.EmailOptions{Subject: strPtr("Changed"), ReplyTo: "s@example.com", CC: []string{}, BCC: []string{}}, tracking: settings{EnableTracking: true}, want: true},
		"disabled":                       {tracking: settings{TrackingMode: notifuse_mjml.TrackingModeDisabled}},
		"disabled, flagged on":           {tracking: settings{TrackingMode: notifuse_mjml.TrackingModeDisabled, EnableTracking: true}},
		"no_tracking":                    {tracking: settings{TrackingMode: notifuse_mjml.TrackingModeNoTracking}},
		"inherit":                        {tracking: settings{TrackingMode: notifuse_mjml.TrackingModeInherit, EnableTracking: true}, want: true},
		"tracking off, not opted out":    {tracking: settings{}, want: true},
		"inherit, tracking off":          {tracking: settings{TrackingMode: notifuse_mjml.TrackingModeInherit}, want: true},
		"clicks refused by the contact":  {tracking: settings{EnableTracking: true, SuppressClicks: true, SuppressIdentify: true}},
		"clicks turned off by workspace": {tracking: settings{EnableTracking: true, SuppressClicks: true}, want: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newBuildFixture()
			f.workspace.Settings.WebAnalytics = webAnalyticsOnShop()
			if tt.analytics != nil {
				tt.analytics(f.workspace.Settings.WebAnalytics)
			}
			if tt.noSecret {
				f.workspace.Settings.SecretKey = ""
			}
			f.request.EmailOptions, f.request.TrackingSettings = tt.options, tt.tracking
			_, err := f.build(t)
			require.NoError(t, err)

			got := f.compiled.TrackingSettings
			if !tt.want {
				assert.Empty(t, got.IdentifyToken)
				assert.Empty(t, got.IdentifyAllowedHosts)
				return
			}
			assert.Equal(t, []string{"shop.example.com", "*.blog.example.com"}, got.IdentifyAllowedHosts)
			// Who the token names, as /track reads it.
			identity, ok := domain.ResolveWebIdentity(&domain.WebTrackPayload{IdentifyToken: &got.IdentifyToken}, referenceSecret, time.Now())
			require.True(t, ok)
			assert.Equal(t, "ada@example.com", identity.Email)
		})
	}
	t.Run("no analytics settings", func(t *testing.T) {
		f := newBuildFixture()
		_, err := f.build(t)
		require.NoError(t, err)
		assert.Empty(t, f.compiled.TrackingSettings.IdentifyToken)
	})
}

// The decision taken for the recipient reaches the compiler whole, and the history says what the
// email tracks.
func TestTemplateEmailCarriesTheTrackingDecision(t *testing.T) {
	type settings = notifuse_mjml.TrackingSettings
	for name, tt := range map[string]struct {
		tracking      settings
		opens, clicks bool
	}{
		"both":                     {settings{EnableTracking: true}, true, true},
		"opens refused":            {settings{EnableTracking: true, SuppressOpens: true}, false, true},
		"clicks refused":           {settings{EnableTracking: true, SuppressClicks: true, SuppressIdentify: true}, true, false},
		"no_tracking":              {settings{TrackingMode: notifuse_mjml.TrackingModeNoTracking}, false, false},
		"disabled, yet flagged on": {settings{TrackingMode: notifuse_mjml.TrackingModeDisabled, EnableTracking: true}, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newBuildFixture()
			f.request.TrackingSettings = tt.tracking
			f.request.TrackingSettings.UTMSource, f.request.TrackingSettings.UTMMedium = "shop", "email"
			email, err := f.build(t)
			require.NoError(t, err)
			want := f.request.TrackingSettings
			want.Endpoint, want.UTMContent, want.WorkspaceID, want.MessageID = "https://track.notifuse.test", "tpl", "ws", builderMessageID
			want.SigningKey = domain.TrackingSigningKey(referenceSecret)
			assert.Equal(t, want, f.compiled.TrackingSettings)
			assert.Equal(t, []*bool{&tt.opens, &tt.clicks}, []*bool{email.OpensTracked, email.ClicksTracked})
		})
	}
}

// TestSanitizeClickedURL_StripsWhatTrackLinksWrites is the cross-package
// assertion. Every other strip test builds its URLs by concatenating this
// package's idea of the parameter name, so it can only prove the strip is
// self-consistent. The name that matters is the one notifuse_mjml WRITES onto a
// tracked link, one package away, and the only way to prove the two agree is to
// run the real chain: mint through buildTemplateEmail, rewrite through
// TrackLinks, decrypt the /r/ token the recipient's browser would follow, then
// record it. If the two constants ever drift apart, this is the test that fails
// instead of a per-recipient credential quietly becoming a clicked_links key.
func TestSanitizeClickedURL_StripsWhatTrackLinksWrites(t *testing.T) {
	const requestHost = "track.notifuse.test"
	const linkHTML = `<a href="https://shop.example.com/product?utm_source=news">Buy now</a>`

	// destinationFor builds the email of one recipient and returns the URL that recipient's
	// browser is redirected to: the string /r/ hands to VisitLink as clickedURL.
	destinationFor := func(recipient string) string {
		t.Helper()

		f := newBuildFixture()
		f.workspace.Settings.WebAnalytics = webAnalyticsOnShop()
		f.request.Contact.Email = recipient
		_, err := f.build(t)
		require.NoError(t, err)
		tracking := f.compiled.TrackingSettings
		require.NotEmpty(t, tracking.IdentifyToken, "the send must have minted a token, or this test proves nothing")

		trackedHTML, err := notifuse_mjml.TrackLinks(linkHTML, tracking)
		require.NoError(t, err)

		tokenRegex := regexp.MustCompile(regexp.QuoteMeta(tracking.Endpoint) + `/r/([^"']+)`)
		m := tokenRegex.FindStringSubmatch(trackedHTML)
		require.NotNil(t, m, "expected a /r/{token} tracking link, got: %s", trackedHTML)

		// Payload format: messageID\nworkspaceID\ntimestamp\ndestinationURL
		plaintext, err := crypto.DecryptTrackingToken(m[1])
		require.NoError(t, err)
		parts := strings.Split(plaintext, "\n")
		require.Len(t, parts, 4, "unexpected token payload: %q", plaintext)
		return parts[3]
	}

	aliceDestination := destinationFor("alice@example.com")
	bobDestination := destinationFor("bob@example.com")

	require.Contains(t, aliceDestination, domain.WebIdentifyQueryParam+"=",
		"TrackLinks must have written the identity parameter onto the destination")
	require.NotEqual(t, aliceDestination, bobDestination,
		"the two recipients must land on different URLs, or the strip is not being exercised")

	aliceKey := sanitizeClickedURL(aliceDestination, []string{requestHost})
	bobKey := sanitizeClickedURL(bobDestination, []string{requestHost})

	require.NotEmpty(t, aliceKey, "the destination is on a third-party host and must stay recordable")
	assert.Equal(t, aliceKey, bobKey, "both clicks must aggregate under a single clicked_links key")
	assert.NotContains(t, aliceKey, domain.WebIdentifyQueryParam,
		"no bearer identity credential may reach the workspace database")
	assert.Contains(t, aliceKey, "https://shop.example.com/product", "the destination itself must survive the strip")
	assert.Contains(t, aliceKey, "utm_source=news", "the campaign parameters must survive the strip")
}

func TestEmailService_TestEmailProvider_PermissionEnforcement(t *testing.T) {
	// Only an owner may test a provider, as only an owner configures one; no
	// permission, not even every permission, stands in for the role. Each case is
	// refused before the saved integration is read, before any provider is called,
	// and without a log line. The strict mocks below carry no expectation beyond
	// authentication, so any of those calls fails the test.
	workspaceID := "workspace-123"
	provider := domain.EmailProvider{
		Kind:    domain.EmailProviderKindSES,
		Senders: []domain.EmailSender{{Email: "sender@example.com", Name: "Test Sender"}},
		SES: &domain.AmazonSESSettings{
			Region:    "us-east-1",
			AccessKey: "test-access-key",
			SecretKey: "",
		},
	}

	cases := []struct {
		name          string
		permissions   domain.UserPermissions
		integrationID string
	}{
		{
			name:        "member with transactional write",
			permissions: domain.UserPermissions{domain.PermissionResourceTransactional: {Read: true, Write: true}},
		},
		{
			name:          "member with transactional write naming a saved integration",
			permissions:   domain.UserPermissions{domain.PermissionResourceTransactional: {Read: true, Write: true}},
			integrationID: "integration-ses",
		},
		{
			name:          "member with every permission naming a saved integration",
			permissions:   domain.NewFullPermissions(),
			integrationID: "integration-ses",
		},
		{
			name:        "member with transactional read only",
			permissions: domain.UserPermissions{domain.PermissionResourceTransactional: {Read: true}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			defer ctrl.Finish()

			mockAuthService := mocks.NewMockAuthService(ctrl)
			emailService := EmailService{
				logger:        pkgmocks.NewMockLogger(ctrl),
				authService:   mockAuthService,
				workspaceRepo: mocks.NewMockWorkspaceRepository(ctrl),
				sesService:    mocks.NewMockEmailProviderService(ctrl),
			}

			ctx := context.Background()
			member := &domain.UserWorkspace{
				UserID:      "user-123",
				WorkspaceID: workspaceID,
				Role:        "member",
				Permissions: tc.permissions,
			}
			mockAuthService.EXPECT().
				AuthenticateUserForWorkspace(gomock.Any(), workspaceID).
				Return(ctx, &domain.User{ID: "user-123"}, member, nil)

			err := emailService.TestEmailProvider(ctx, workspaceID, tc.integrationID, provider, "test@example.com")
			require.Error(t, err)

			var unauthorized *domain.ErrUnauthorized
			require.True(t, errors.As(err, &unauthorized), "expected a *domain.ErrUnauthorized, got %T: %v", err, err)
		})
	}
}

func TestEmailService_TestEmailProvider_NamesTheBrand(t *testing.T) {
	cases := []struct {
		name        string
		brandName   func() string
		subject     string
		htmlContent string
	}{
		{"without a brand", nil, "Notifuse: Test Email Provider", "<h1>Notifuse: Test Email Provider</h1>"},
		{"with a brand, escaped in the HTML", func() string { return "A & B" }, "A & B: Test Email Provider", "<h1>A &amp; B: Test Email Provider</h1>"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			defer ctrl.Finish()
			mockAuthService := mocks.NewMockAuthService(ctrl)
			mockSESService := mocks.NewMockEmailProviderService(ctrl)
			emailService := EmailService{
				logger:      pkgmocks.NewMockLogger(ctrl),
				authService: mockAuthService,
				sesService:  mockSESService,
				brandName:   tc.brandName,
			}
			ctx := context.Background()
			mockAuthService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), "ws1").
				Return(ctx, &domain.User{ID: "user-123"}, emailOwner(), nil)
			var sent domain.SendEmailProviderRequest
			mockSESService.EXPECT().SendEmail(gomock.Any(), gomock.Any()).
				DoAndReturn(func(_ context.Context, request domain.SendEmailProviderRequest) error {
					sent = request
					return nil
				})

			provider := domain.EmailProvider{
				Kind:    domain.EmailProviderKindSES,
				Senders: []domain.EmailSender{{Email: "sender@example.com", Name: "Sender"}},
				SES:     &domain.AmazonSESSettings{Region: "us-east-1", AccessKey: "k", SecretKey: "s"},
			}
			require.NoError(t, emailService.TestEmailProvider(ctx, "ws1", "", provider, "to@example.com"))
			assert.Equal(t, tc.subject, sent.Subject)
			assert.Contains(t, sent.Content, tc.htmlContent)
		})
	}
}
