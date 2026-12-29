package sending

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/pkg/logger"
)

const (
	testSecret    = "a-secret-key-of-the-installation"
	testWorkspace = "ws1"
	testContactID = "0b0a3c7e-4c4a-4a56-9d58-0f7f0a1b2c3d"
)

func testLogger() logger.Logger { return logger.NewLoggerWithLevel("disabled") }

func emailIntegration(id string, kind domain.EmailProviderKind) domain.Integration {
	return domain.Integration{
		ID: id, Name: id, Type: domain.IntegrationTypeEmail,
		EmailProvider: domain.EmailProvider{Kind: kind, RateLimitPerMinute: 60_000, Senders: []domain.EmailSender{{ID: "sender-" + id, Email: "hello@example.com", Name: "Hello", IsDefault: true}}},
	}
}

// workspaceWith returns a workspace whose transactional emails go through the first
// integration, and the marketing ones through the last.
func workspaceWith(integrations ...domain.Integration) *domain.Workspace {
	workspace := &domain.Workspace{ID: testWorkspace, Name: "Test", Integrations: integrations}
	workspace.Settings.SecretKey = "workspace-secret"
	if len(integrations) > 0 {
		workspace.Settings.TransactionalEmailProviderID = integrations[0].ID
		workspace.Settings.MarketingEmailProviderID = integrations[len(integrations)-1].ID
	}
	return workspace
}

func testRequest() domain.SendRequest {
	return domain.SendRequest{
		ID: "msg1", Source: domain.SendSourceTransactional, SourceID: "welcome", Role: domain.SendRoleTransactional, Priority: 2,
		ContactID: testContactID, ContactEmail: "ada@example.com", TemplateID: "tpl", ClaimToken: "token", Attempts: 1, MaxAttempts: 8,
	}
}

func testInputs(request domain.SendRequest) *domain.SendInputs {
	return &domain.SendInputs{
		Envelope: domain.SendEnvelope{
			Source: request.Source, SourceID: request.SourceID, Role: request.Role, Commercial: request.Commercial, Priority: request.Priority,
			MaxAttempts: request.MaxAttempts, TemplateID: request.TemplateID, SenderID: "sender-first", SenderEmail: "hello@example.com",
		},
		Data: domain.MapOfAny{"code": "the-code"},
	}
}

func sealedInputs(t *testing.T, request domain.SendRequest) domain.SealedSendInputs {
	t.Helper()
	sealed, err := sealInputs(testInputs(request), request.ID, testSecret)
	require.NoError(t, err)
	return sealed
}
