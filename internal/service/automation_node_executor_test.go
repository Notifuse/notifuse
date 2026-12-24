package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	pkgmocks "github.com/Notifuse/notifuse/pkg/mocks"
	"github.com/Notifuse/notifuse/pkg/notifuse_mjml"
	"github.com/Notifuse/notifuse/pkg/safehttpclient"
	"github.com/Notifuse/notifuse/pkg/trackingtoken"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// setupMockLoggerForNodeExecutor sets up a mock logger for tests
func setupMockLoggerForNodeExecutor(ctrl *gomock.Controller) *pkgmocks.MockLogger {
	mockLogger := pkgmocks.NewMockLogger(ctrl)
	mockLogger.EXPECT().WithField(gomock.Any(), gomock.Any()).Return(mockLogger).AnyTimes()
	mockLogger.EXPECT().WithFields(gomock.Any()).Return(mockLogger).AnyTimes()
	mockLogger.EXPECT().Info(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Warn(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Error(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()
	return mockLogger
}

// createTestWorkspaceWithEmailProvider creates a test workspace with email provider configured
func createTestWorkspaceWithEmailProvider() *domain.Workspace {
	integrationID := "integration123"
	return &domain.Workspace{
		ID:   "ws1",
		Name: "Test Workspace",
		Settings: domain.WorkspaceSettings{
			EmailTrackingEnabled:     true,
			MarketingEmailProviderID: integrationID,
			SecretKey:                "test-secret-key-for-automation-1234",
		},
		Integrations: []domain.Integration{
			{
				ID:   integrationID,
				Name: "Test Email Provider",
				Type: domain.IntegrationTypeEmail,
				EmailProvider: domain.EmailProvider{
					Kind:               domain.EmailProviderKindSMTP,
					RateLimitPerMinute: 60,
					Senders: []domain.EmailSender{
						{
							ID:        "sender1",
							Email:     "sender@example.com",
							Name:      "Test Sender",
							IsDefault: true,
						},
					},
					SMTP: &domain.SMTPSettings{
						Host:     "smtp.example.com",
						Port:     587,
						Username: "user",
						Password: "pass",
					},
				},
			},
		},
	}
}

// createTestTextBlock creates an mj-text block for testing
func createTestTextBlock(id, content string) notifuse_mjml.EmailBlock {
	textBase := notifuse_mjml.NewBaseBlock(id, notifuse_mjml.MJMLComponentMjText)
	textBase.Content = &content
	return &notifuse_mjml.MJTextBlock{BaseBlock: textBase}
}

// createValidMJMLTree creates a valid MJML tree for testing
func createValidMJMLTree(textBlock notifuse_mjml.EmailBlock) notifuse_mjml.EmailBlock {
	columnBase := notifuse_mjml.NewBaseBlock("col1", notifuse_mjml.MJMLComponentMjColumn)
	columnBase.Children = []notifuse_mjml.EmailBlock{textBlock}
	columnBlock := &notifuse_mjml.MJColumnBlock{BaseBlock: columnBase}

	sectionBase := notifuse_mjml.NewBaseBlock("sec1", notifuse_mjml.MJMLComponentMjSection)
	sectionBase.Children = []notifuse_mjml.EmailBlock{columnBlock}
	sectionBlock := &notifuse_mjml.MJSectionBlock{BaseBlock: sectionBase}

	bodyBase := notifuse_mjml.NewBaseBlock("body1", notifuse_mjml.MJMLComponentMjBody)
	bodyBase.Children = []notifuse_mjml.EmailBlock{sectionBlock}
	bodyBlock := &notifuse_mjml.MJBodyBlock{BaseBlock: bodyBase}

	rootBase := notifuse_mjml.NewBaseBlock("root", notifuse_mjml.MJMLComponentMjml)
	rootBase.Children = []notifuse_mjml.EmailBlock{bodyBlock}
	return &notifuse_mjml.MJMLBlock{BaseBlock: rootBase}
}

// createTestTemplate creates a test template for email node tests
func createTestTemplate() *domain.Template {
	return &domain.Template{
		ID:      "tpl123",
		Name:    "Test Template",
		Version: 1,
		Channel: "email",
		Email: &domain.EmailTemplate{
			Subject:          "Test Subject",
			SenderID:         "sender1",
			VisualEditorTree: createValidMJMLTree(createTestTextBlock("txt1", "Test content")),
		},
	}
}

func TestDelayNodeExecutor_Execute(t *testing.T) {
	executor := NewDelayNodeExecutor()

	t.Run("valid delay in minutes", func(t *testing.T) {
		params := NodeExecutionParams{
			WorkspaceID: "ws1",
			Node: &domain.AutomationNode{
				ID:         "node1",
				Type:       domain.NodeTypeDelay,
				NextNodeID: strPtr("node2"),
				Config: map[string]interface{}{
					"duration": 30,
					"unit":     "minutes",
				},
			},
			Contact: &domain.ContactAutomation{
				ID:           "ca1",
				ContactID:    testContactIDFor("test@example.com"),
				ContactEmail: "test@example.com",
			},
		}

		result, err := executor.Execute(context.Background(), params)
		require.NoError(t, err)
		require.NotNil(t, result)

		assert.NotNil(t, result.NextNodeID)
		assert.Equal(t, "node2", *result.NextNodeID)
		assert.Equal(t, domain.ContactAutomationStatusActive, result.Status)
		assert.NotNil(t, result.ScheduledAt)

		// Check scheduled time is approximately 30 minutes from now
		expectedTime := time.Now().UTC().Add(30 * time.Minute)
		assert.WithinDuration(t, expectedTime, *result.ScheduledAt, time.Minute)

		// Verify node_type is included in Output
		assert.Equal(t, "delay", result.Output["node_type"])
		assert.Equal(t, 30, result.Output["delay_duration"])
		assert.Equal(t, "minutes", result.Output["delay_unit"])
	})

	t.Run("valid delay in hours", func(t *testing.T) {
		params := NodeExecutionParams{
			WorkspaceID: "ws1",
			Node: &domain.AutomationNode{
				ID:         "node1",
				Type:       domain.NodeTypeDelay,
				NextNodeID: strPtr("node2"),
				Config: map[string]interface{}{
					"duration": 2,
					"unit":     "hours",
				},
			},
		}

		result, err := executor.Execute(context.Background(), params)
		require.NoError(t, err)
		require.NotNil(t, result)

		expectedTime := time.Now().UTC().Add(2 * time.Hour)
		assert.WithinDuration(t, expectedTime, *result.ScheduledAt, time.Minute)
	})

	t.Run("valid delay in days", func(t *testing.T) {
		params := NodeExecutionParams{
			WorkspaceID: "ws1",
			Node: &domain.AutomationNode{
				ID:         "node1",
				Type:       domain.NodeTypeDelay,
				NextNodeID: strPtr("node2"),
				Config: map[string]interface{}{
					"duration": 1,
					"unit":     "days",
				},
			},
		}

		result, err := executor.Execute(context.Background(), params)
		require.NoError(t, err)
		require.NotNil(t, result)

		expectedTime := time.Now().UTC().Add(24 * time.Hour)
		assert.WithinDuration(t, expectedTime, *result.ScheduledAt, time.Minute)
	})

	t.Run("invalid unit", func(t *testing.T) {
		params := NodeExecutionParams{
			WorkspaceID: "ws1",
			Node: &domain.AutomationNode{
				ID:   "node1",
				Type: domain.NodeTypeDelay,
				Config: map[string]interface{}{
					"duration": 1,
					"unit":     "invalid",
				},
			},
		}

		result, err := executor.Execute(context.Background(), params)
		assert.Error(t, err)
		assert.Nil(t, result)
		assert.Contains(t, err.Error(), "invalid")
	})

	t.Run("invalid duration", func(t *testing.T) {
		params := NodeExecutionParams{
			WorkspaceID: "ws1",
			Node: &domain.AutomationNode{
				ID:   "node1",
				Type: domain.NodeTypeDelay,
				Config: map[string]interface{}{
					"duration": 0,
					"unit":     "minutes",
				},
			},
		}

		result, err := executor.Execute(context.Background(), params)
		assert.Error(t, err)
		assert.Nil(t, result)
	})
}

func TestDelayNodeExecutor_NodeType(t *testing.T) {
	executor := NewDelayNodeExecutor()
	assert.Equal(t, domain.NodeTypeDelay, executor.NodeType())
}

func TestTriggerNodeExecutor_Execute(t *testing.T) {
	executor := NewTriggerNodeExecutor()

	t.Run("passes through to next node", func(t *testing.T) {
		params := NodeExecutionParams{
			WorkspaceID: "ws1",
			Node: &domain.AutomationNode{
				ID:         "trigger_node",
				Type:       domain.NodeTypeTrigger,
				NextNodeID: strPtr("node2"),
				Config:     map[string]interface{}{},
			},
			Contact: &domain.ContactAutomation{
				ID:           "ca1",
				ContactID:    testContactIDFor("test@example.com"),
				ContactEmail: "test@example.com",
			},
		}

		result, err := executor.Execute(context.Background(), params)
		require.NoError(t, err)
		require.NotNil(t, result)

		assert.NotNil(t, result.NextNodeID)
		assert.Equal(t, "node2", *result.NextNodeID)
		assert.Equal(t, domain.ContactAutomationStatusActive, result.Status)
		assert.NotNil(t, result.Output)
		assert.Equal(t, "trigger", result.Output["node_type"])
	})

	t.Run("handles terminal trigger (no next node)", func(t *testing.T) {
		params := NodeExecutionParams{
			WorkspaceID: "ws1",
			Node: &domain.AutomationNode{
				ID:     "trigger_node",
				Type:   domain.NodeTypeTrigger,
				Config: map[string]interface{}{},
				// NextNodeID is nil - terminal trigger
			},
			Contact: &domain.ContactAutomation{
				ID:           "ca1",
				ContactID:    testContactIDFor("test@example.com"),
				ContactEmail: "test@example.com",
			},
		}

		result, err := executor.Execute(context.Background(), params)
		require.NoError(t, err)
		require.NotNil(t, result)

		assert.Nil(t, result.NextNodeID)
		assert.Equal(t, domain.ContactAutomationStatusActive, result.Status)
		// Main executor loop converts Active + nil NextNodeID to Completed
	})
}

func TestTriggerNodeExecutor_NodeType(t *testing.T) {
	executor := NewTriggerNodeExecutor()
	assert.Equal(t, domain.NodeTypeTrigger, executor.NodeType())
}

func TestParseDelayNodeConfig(t *testing.T) {
	t.Run("valid config", func(t *testing.T) {
		config := map[string]interface{}{
			"duration": 30,
			"unit":     "minutes",
		}

		c, err := parseDelayNodeConfig(config)
		require.NoError(t, err)
		assert.Equal(t, 30, c.Duration)
		assert.Equal(t, "minutes", c.Unit)
	})

	t.Run("invalid config - missing duration", func(t *testing.T) {
		config := map[string]interface{}{
			"unit": "minutes",
		}

		_, err := parseDelayNodeConfig(config)
		assert.Error(t, err)
	})

	t.Run("invalid config - invalid unit", func(t *testing.T) {
		config := map[string]interface{}{
			"duration": 30,
			"unit":     "invalid",
		}

		_, err := parseDelayNodeConfig(config)
		assert.Error(t, err)
	})
}

func TestParseEmailNodeConfig(t *testing.T) {
	t.Run("valid config", func(t *testing.T) {
		config := map[string]interface{}{
			"template_id": "tpl123",
		}

		c, err := parseEmailNodeConfig(config)
		require.NoError(t, err)
		assert.Equal(t, "tpl123", c.TemplateID)
	})

	t.Run("invalid config - missing template_id", func(t *testing.T) {
		config := map[string]interface{}{}

		_, err := parseEmailNodeConfig(config)
		assert.Error(t, err)
	})
}

func TestParseBranchNodeConfig(t *testing.T) {
	t.Run("valid config", func(t *testing.T) {
		config := map[string]interface{}{
			"paths": []interface{}{
				map[string]interface{}{
					"id":           "p1",
					"name":         "VIP",
					"next_node_id": "node_vip",
				},
				map[string]interface{}{
					"id":           "p2",
					"name":         "Regular",
					"next_node_id": "node_regular",
				},
			},
			"default_path_id": "p2",
		}

		c, err := parseBranchNodeConfig(config)
		require.NoError(t, err)
		assert.Len(t, c.Paths, 2)
		assert.Equal(t, "p2", c.DefaultPathID)
	})
}

func TestParseFilterNodeConfig(t *testing.T) {
	t.Run("valid config", func(t *testing.T) {
		config := map[string]interface{}{
			"continue_node_id": "node_continue",
			"exit_node_id":     "node_exit",
		}

		c, err := parseFilterNodeConfig(config)
		require.NoError(t, err)
		assert.Equal(t, "node_continue", c.ContinueNodeID)
		assert.Equal(t, "node_exit", c.ExitNodeID)
	})
}

func TestParseAddToListNodeConfig(t *testing.T) {
	t.Run("valid config", func(t *testing.T) {
		config := map[string]interface{}{
			"list_id": "list123",
			"status":  "active",
		}

		c, err := parseAddToListNodeConfig(config)
		require.NoError(t, err)
		assert.Equal(t, "list123", c.ListID)
		assert.Equal(t, "active", c.Status)
	})

	t.Run("invalid config - missing list_id", func(t *testing.T) {
		config := map[string]interface{}{
			"status": "active",
		}

		_, err := parseAddToListNodeConfig(config)
		assert.Error(t, err)
	})

	t.Run("invalid config - invalid status", func(t *testing.T) {
		config := map[string]interface{}{
			"list_id": "list123",
			"status":  "invalid",
		}

		_, err := parseAddToListNodeConfig(config)
		assert.Error(t, err)
	})
}

func TestParseRemoveFromListNodeConfig(t *testing.T) {
	t.Run("valid config", func(t *testing.T) {
		config := map[string]interface{}{
			"list_id": "list123",
		}

		c, err := parseRemoveFromListNodeConfig(config)
		require.NoError(t, err)
		assert.Equal(t, "list123", c.ListID)
	})

	t.Run("invalid config - missing list_id", func(t *testing.T) {
		config := map[string]interface{}{}

		_, err := parseRemoveFromListNodeConfig(config)
		assert.Error(t, err)
	})
}

func TestFindDefaultPath(t *testing.T) {
	paths := []domain.BranchPath{
		{ID: "p1", Name: "Path 1", NextNodeID: "node1"},
		{ID: "p2", Name: "Path 2", NextNodeID: "node2"},
		{ID: "p3", Name: "Path 3", NextNodeID: "node3"},
	}

	t.Run("finds matching path", func(t *testing.T) {
		result := findDefaultPath(paths, "p2")
		require.NotNil(t, result)
		assert.Equal(t, "p2", result.ID)
		assert.Equal(t, "node2", result.NextNodeID)
	})

	t.Run("returns first path if default not found", func(t *testing.T) {
		result := findDefaultPath(paths, "nonexistent")
		require.NotNil(t, result)
		assert.Equal(t, "p1", result.ID)
	})

	t.Run("returns nil for empty paths", func(t *testing.T) {
		result := findDefaultPath([]domain.BranchPath{}, "p1")
		assert.Nil(t, result)
	})
}

func TestEmailNodeExecutor_Execute_Success(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockEmailQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
	mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockListRepo := mocks.NewMockListRepository(ctrl)
	mockContactListRepo := mocks.NewMockContactListRepository(ctrl)
	mockLogger := setupMockLoggerForNodeExecutor(ctrl)

	executor := NewEmailNodeExecutor(mockEmailQueueRepo, mockTemplateRepo, mockWorkspaceRepo, mockListRepo, mockContactListRepo, "https://api.example.com", mockLogger, nil)

	workspace := createTestWorkspaceWithEmailProvider()
	template := createTestTemplate()

	mockWorkspaceRepo.EXPECT().
		GetByID(gomock.Any(), "ws1").
		Return(workspace, nil)

	mockTemplateRepo.EXPECT().
		GetTemplateByID(gomock.Any(), "ws1", "tpl123", int64(0)).
		Return(template, nil)

	mockListRepo.EXPECT().
		GetListByID(gomock.Any(), "ws1", "list1").
		Return(&domain.List{ID: "list1", Name: "Test List"}, nil)

	mockEmailQueueRepo.EXPECT().
		Enqueue(gomock.Any(), "ws1", gomock.Any()).
		Return(nil)

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:         "email_node1",
			Type:       domain.NodeTypeEmail,
			NextNodeID: strPtr("next_node"),
			Config: map[string]interface{}{
				"template_id": "tpl123",
			},
		},
		Contact: &domain.ContactAutomation{
			ID:           "ca1",
			ContactID:    "recipient@example.com",
			ContactEmail: "recipient@example.com",
		},
		ContactData: &domain.Contact{
			Email: "recipient@example.com",
		},
		Automation: &domain.Automation{
			ID:     "auto1",
			Name:   "Test Automation",
			ListID: "list1",
		},
	}

	result, err := executor.Execute(context.Background(), params)
	require.NoError(t, err)
	require.NotNil(t, result)

	assert.Equal(t, "next_node", *result.NextNodeID)
	assert.Equal(t, domain.ContactAutomationStatusActive, result.Status)
	assert.Equal(t, "email", result.Output["node_type"])
	assert.Equal(t, "tpl123", result.Output["template_id"])
	assert.Equal(t, "recipient@example.com", result.Output["to"])
	assert.NotEmpty(t, result.Output["message_id"])
	assert.Equal(t, true, result.Output["queued"])
}

func TestEmailNodeExecutor_Execute_NilContactData(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockEmailQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
	mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockListRepo := mocks.NewMockListRepository(ctrl)
	mockContactListRepo := mocks.NewMockContactListRepository(ctrl)
	mockLogger := setupMockLoggerForNodeExecutor(ctrl)

	executor := NewEmailNodeExecutor(mockEmailQueueRepo, mockTemplateRepo, mockWorkspaceRepo, mockListRepo, mockContactListRepo, "https://api.example.com", mockLogger, nil)

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:   "email_node1",
			Type: domain.NodeTypeEmail,
			Config: map[string]interface{}{
				"template_id": "tpl123",
			},
		},
		Contact: &domain.ContactAutomation{
			ID:           "ca1",
			ContactID:    "recipient@example.com",
			ContactEmail: "recipient@example.com",
		},
		ContactData: nil, // Missing contact data
		Automation: &domain.Automation{
			ID:   "auto1",
			Name: "Test Automation",
		},
	}

	result, err := executor.Execute(context.Background(), params)
	assert.Error(t, err)
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "contact data is required for email node")
}

func TestEmailNodeExecutor_Execute_NilAutomation(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockEmailQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
	mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockListRepo := mocks.NewMockListRepository(ctrl)
	mockContactListRepo := mocks.NewMockContactListRepository(ctrl)
	mockLogger := setupMockLoggerForNodeExecutor(ctrl)

	executor := NewEmailNodeExecutor(mockEmailQueueRepo, mockTemplateRepo, mockWorkspaceRepo, mockListRepo, mockContactListRepo, "https://api.example.com", mockLogger, nil)

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:   "email_node1",
			Type: domain.NodeTypeEmail,
			Config: map[string]interface{}{
				"template_id": "tpl123",
			},
		},
		Contact: &domain.ContactAutomation{
			ID:           "ca1",
			ContactID:    "recipient@example.com",
			ContactEmail: "recipient@example.com",
		},
		ContactData: &domain.Contact{
			Email: "recipient@example.com",
		},
		Automation: nil, // Missing automation
	}

	result, err := executor.Execute(context.Background(), params)
	assert.Error(t, err)
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "automation is required for email node")
}

func TestEmailNodeExecutor_Execute_InvalidConfig(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockEmailQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
	mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockListRepo := mocks.NewMockListRepository(ctrl)
	mockContactListRepo := mocks.NewMockContactListRepository(ctrl)
	mockLogger := setupMockLoggerForNodeExecutor(ctrl)

	executor := NewEmailNodeExecutor(mockEmailQueueRepo, mockTemplateRepo, mockWorkspaceRepo, mockListRepo, mockContactListRepo, "https://api.example.com", mockLogger, nil)

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:     "email_node1",
			Type:   domain.NodeTypeEmail,
			Config: map[string]interface{}{
				// Missing template_id
			},
		},
		Contact: &domain.ContactAutomation{
			ID:           "ca1",
			ContactID:    "recipient@example.com",
			ContactEmail: "recipient@example.com",
		},
		ContactData: &domain.Contact{
			Email: "recipient@example.com",
		},
		Automation: &domain.Automation{
			ID:   "auto1",
			Name: "Test Automation",
		},
	}

	result, err := executor.Execute(context.Background(), params)
	assert.Error(t, err)
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "invalid email node config")
}

func TestEmailNodeExecutor_Execute_WorkspaceNotFound(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockEmailQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
	mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockListRepo := mocks.NewMockListRepository(ctrl)
	mockContactListRepo := mocks.NewMockContactListRepository(ctrl)
	mockLogger := setupMockLoggerForNodeExecutor(ctrl)

	executor := NewEmailNodeExecutor(mockEmailQueueRepo, mockTemplateRepo, mockWorkspaceRepo, mockListRepo, mockContactListRepo, "https://api.example.com", mockLogger, nil)

	mockWorkspaceRepo.EXPECT().
		GetByID(gomock.Any(), "ws1").
		Return(nil, errors.New("workspace not found"))

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:   "email_node1",
			Type: domain.NodeTypeEmail,
			Config: map[string]interface{}{
				"template_id": "tpl123",
			},
		},
		Contact: &domain.ContactAutomation{
			ID:           "ca1",
			ContactID:    "recipient@example.com",
			ContactEmail: "recipient@example.com",
		},
		ContactData: &domain.Contact{
			Email: "recipient@example.com",
		},
		Automation: &domain.Automation{
			ID:   "auto1",
			Name: "Test Automation",
		},
	}

	result, err := executor.Execute(context.Background(), params)
	assert.Error(t, err)
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "workspace not found")
}

func TestEmailNodeExecutor_Execute_NoEmailProvider(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockEmailQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
	mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockListRepo := mocks.NewMockListRepository(ctrl)
	mockContactListRepo := mocks.NewMockContactListRepository(ctrl)
	mockLogger := setupMockLoggerForNodeExecutor(ctrl)

	executor := NewEmailNodeExecutor(mockEmailQueueRepo, mockTemplateRepo, mockWorkspaceRepo, mockListRepo, mockContactListRepo, "https://api.example.com", mockLogger, nil)

	// Workspace without email provider
	workspace := &domain.Workspace{
		ID:           "ws1",
		Name:         "Test Workspace",
		Integrations: []domain.Integration{},
	}

	mockWorkspaceRepo.EXPECT().
		GetByID(gomock.Any(), "ws1").
		Return(workspace, nil)

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:   "email_node1",
			Type: domain.NodeTypeEmail,
			Config: map[string]interface{}{
				"template_id": "tpl123",
			},
		},
		Contact: &domain.ContactAutomation{
			ID:           "ca1",
			ContactID:    "recipient@example.com",
			ContactEmail: "recipient@example.com",
		},
		ContactData: &domain.Contact{
			Email: "recipient@example.com",
		},
		Automation: &domain.Automation{
			ID:   "auto1",
			Name: "Test Automation",
		},
	}

	result, err := executor.Execute(context.Background(), params)
	assert.Error(t, err)
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "no email provider configured")
}

func TestEmailNodeExecutor_Execute_EnqueueFailed(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockEmailQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
	mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockListRepo := mocks.NewMockListRepository(ctrl)
	mockContactListRepo := mocks.NewMockContactListRepository(ctrl)
	mockLogger := setupMockLoggerForNodeExecutor(ctrl)

	executor := NewEmailNodeExecutor(mockEmailQueueRepo, mockTemplateRepo, mockWorkspaceRepo, mockListRepo, mockContactListRepo, "https://api.example.com", mockLogger, nil)

	workspace := createTestWorkspaceWithEmailProvider()
	template := createTestTemplate()

	mockWorkspaceRepo.EXPECT().
		GetByID(gomock.Any(), "ws1").
		Return(workspace, nil)

	mockTemplateRepo.EXPECT().
		GetTemplateByID(gomock.Any(), "ws1", "tpl123", int64(0)).
		Return(template, nil)

	mockListRepo.EXPECT().
		GetListByID(gomock.Any(), "ws1", "list1").
		Return(&domain.List{ID: "list1", Name: "Test List"}, nil)

	mockEmailQueueRepo.EXPECT().
		Enqueue(gomock.Any(), "ws1", gomock.Any()).
		Return(errors.New("database error"))

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:   "email_node1",
			Type: domain.NodeTypeEmail,
			Config: map[string]interface{}{
				"template_id": "tpl123",
			},
		},
		Contact: &domain.ContactAutomation{
			ID:           "ca1",
			ContactID:    "recipient@example.com",
			ContactEmail: "recipient@example.com",
		},
		ContactData: &domain.Contact{
			Email: "recipient@example.com",
		},
		Automation: &domain.Automation{
			ID:     "auto1",
			Name:   "Test Automation",
			ListID: "list1",
		},
	}

	result, err := executor.Execute(context.Background(), params)
	assert.Error(t, err)
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "failed to enqueue email")
}

func TestEmailNodeExecutor_Execute_WithCustomEndpoint(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockEmailQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
	mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockListRepo := mocks.NewMockListRepository(ctrl)
	mockContactListRepo := mocks.NewMockContactListRepository(ctrl)
	mockLogger := setupMockLoggerForNodeExecutor(ctrl)

	executor := NewEmailNodeExecutor(mockEmailQueueRepo, mockTemplateRepo, mockWorkspaceRepo, mockListRepo, mockContactListRepo, "https://api.example.com", mockLogger, nil)

	customEndpoint := "https://custom.endpoint.com"
	workspace := createTestWorkspaceWithEmailProvider()
	workspace.Settings.CustomEndpointURL = &customEndpoint
	template := createTestTemplate()

	mockWorkspaceRepo.EXPECT().
		GetByID(gomock.Any(), "ws1").
		Return(workspace, nil)

	mockTemplateRepo.EXPECT().
		GetTemplateByID(gomock.Any(), "ws1", "tpl123", int64(0)).
		Return(template, nil)

	mockListRepo.EXPECT().
		GetListByID(gomock.Any(), "ws1", "list1").
		Return(&domain.List{ID: "list1", Name: "Test List"}, nil)

	mockEmailQueueRepo.EXPECT().
		Enqueue(gomock.Any(), "ws1", gomock.Any()).
		Return(nil)

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:         "email_node1",
			Type:       domain.NodeTypeEmail,
			NextNodeID: strPtr("next_node"),
			Config: map[string]interface{}{
				"template_id": "tpl123",
			},
		},
		Contact: &domain.ContactAutomation{
			ID:           "ca1",
			ContactID:    "recipient@example.com",
			ContactEmail: "recipient@example.com",
		},
		ContactData: &domain.Contact{
			Email: "recipient@example.com",
		},
		Automation: &domain.Automation{
			ID:     "auto1",
			Name:   "Test Automation",
			ListID: "list1",
		},
	}

	result, err := executor.Execute(context.Background(), params)
	require.NoError(t, err)
	require.NotNil(t, result)
}

func TestEmailNodeExecutor_Execute_WithIntegrationOverride(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockEmailQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
	mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockListRepo := mocks.NewMockListRepository(ctrl)
	mockContactListRepo := mocks.NewMockContactListRepository(ctrl)
	mockLogger := setupMockLoggerForNodeExecutor(ctrl)

	executor := NewEmailNodeExecutor(mockEmailQueueRepo, mockTemplateRepo, mockWorkspaceRepo, mockListRepo, mockContactListRepo, "https://api.example.com", mockLogger, nil)

	overrideIntegrationID := "override_integration456"
	workspace := createTestWorkspaceWithEmailProvider()
	// Add a second email integration for override testing
	workspace.Integrations = append(workspace.Integrations, domain.Integration{
		ID:   overrideIntegrationID,
		Name: "Override Email Provider",
		Type: domain.IntegrationTypeEmail,
		EmailProvider: domain.EmailProvider{
			Kind:               domain.EmailProviderKindSMTP,
			RateLimitPerMinute: 30,
			Senders: []domain.EmailSender{
				{
					ID:        "sender2",
					Email:     "override@example.com",
					Name:      "Override Sender",
					IsDefault: true,
				},
			},
			SMTP: &domain.SMTPSettings{
				Host:     "smtp-override.example.com",
				Port:     587,
				Username: "user2",
				Password: "pass2",
			},
		},
	})

	template := createTestTemplate()

	mockWorkspaceRepo.EXPECT().
		GetByID(gomock.Any(), "ws1").
		Return(workspace, nil)

	mockTemplateRepo.EXPECT().
		GetTemplateByID(gomock.Any(), "ws1", "tpl123", int64(0)).
		Return(template, nil)

	mockListRepo.EXPECT().
		GetListByID(gomock.Any(), "ws1", "list1").
		Return(&domain.List{ID: "list1", Name: "Test List"}, nil)

	// Capture the enqueue call to verify the correct integration ID is used
	mockEmailQueueRepo.EXPECT().
		Enqueue(gomock.Any(), "ws1", gomock.Any()).
		DoAndReturn(func(ctx context.Context, workspaceID string, entries []*domain.EmailQueueEntry) error {
			require.Len(t, entries, 1)
			assert.Equal(t, overrideIntegrationID, entries[0].IntegrationID, "should use override integration ID")
			return nil
		})

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:         "email_node1",
			Type:       domain.NodeTypeEmail,
			NextNodeID: strPtr("next_node"),
			Config: map[string]interface{}{
				"template_id":    "tpl123",
				"integration_id": overrideIntegrationID,
			},
		},
		Contact: &domain.ContactAutomation{
			ID:           "ca1",
			ContactID:    "recipient@example.com",
			ContactEmail: "recipient@example.com",
		},
		ContactData: &domain.Contact{
			Email: "recipient@example.com",
		},
		Automation: &domain.Automation{
			ID:     "auto1",
			Name:   "Test Automation",
			ListID: "list1",
		},
	}

	result, err := executor.Execute(context.Background(), params)
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, "next_node", *result.NextNodeID)
	assert.Equal(t, domain.ContactAutomationStatusActive, result.Status)
}

func TestEmailNodeExecutor_Execute_IntegrationOverrideNotFound(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockEmailQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
	mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockListRepo := mocks.NewMockListRepository(ctrl)
	mockContactListRepo := mocks.NewMockContactListRepository(ctrl)
	mockLogger := setupMockLoggerForNodeExecutor(ctrl)

	executor := NewEmailNodeExecutor(mockEmailQueueRepo, mockTemplateRepo, mockWorkspaceRepo, mockListRepo, mockContactListRepo, "https://api.example.com", mockLogger, nil)

	workspace := createTestWorkspaceWithEmailProvider()

	mockWorkspaceRepo.EXPECT().
		GetByID(gomock.Any(), "ws1").
		Return(workspace, nil)

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:   "email_node1",
			Type: domain.NodeTypeEmail,
			Config: map[string]interface{}{
				"template_id":    "tpl123",
				"integration_id": "nonexistent_integration",
			},
		},
		Contact: &domain.ContactAutomation{
			ID:           "ca1",
			ContactID:    "recipient@example.com",
			ContactEmail: "recipient@example.com",
		},
		ContactData: &domain.Contact{
			Email: "recipient@example.com",
		},
		Automation: &domain.Automation{
			ID:   "auto1",
			Name: "Test Automation",
		},
	}

	result, err := executor.Execute(context.Background(), params)
	assert.Error(t, err)
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "integration nonexistent_integration not found in workspace")
}

func TestEmailNodeExecutor_Execute_IntegrationOverrideNotEmailType(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockEmailQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
	mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockListRepo := mocks.NewMockListRepository(ctrl)
	mockContactListRepo := mocks.NewMockContactListRepository(ctrl)
	mockLogger := setupMockLoggerForNodeExecutor(ctrl)

	executor := NewEmailNodeExecutor(mockEmailQueueRepo, mockTemplateRepo, mockWorkspaceRepo, mockListRepo, mockContactListRepo, "https://api.example.com", mockLogger, nil)

	workspace := createTestWorkspaceWithEmailProvider()
	// Add a non-email integration (Supabase)
	workspace.Integrations = append(workspace.Integrations, domain.Integration{
		ID:   "supabase_integration",
		Name: "Supabase",
		Type: domain.IntegrationTypeSupabase,
	})

	mockWorkspaceRepo.EXPECT().
		GetByID(gomock.Any(), "ws1").
		Return(workspace, nil)

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:   "email_node1",
			Type: domain.NodeTypeEmail,
			Config: map[string]interface{}{
				"template_id":    "tpl123",
				"integration_id": "supabase_integration",
			},
		},
		Contact: &domain.ContactAutomation{
			ID:           "ca1",
			ContactID:    "recipient@example.com",
			ContactEmail: "recipient@example.com",
		},
		ContactData: &domain.Contact{
			Email: "recipient@example.com",
		},
		Automation: &domain.Automation{
			ID:   "auto1",
			Name: "Test Automation",
		},
	}

	result, err := executor.Execute(context.Background(), params)
	assert.Error(t, err)
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "integration supabase_integration is not an email provider")
}

func TestEmailNodeExecutor_NodeType(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockEmailQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
	mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockListRepo := mocks.NewMockListRepository(ctrl)
	mockContactListRepo := mocks.NewMockContactListRepository(ctrl)
	mockLogger := setupMockLoggerForNodeExecutor(ctrl)

	executor := NewEmailNodeExecutor(mockEmailQueueRepo, mockTemplateRepo, mockWorkspaceRepo, mockListRepo, mockContactListRepo, "https://api.example.com", mockLogger, nil)
	assert.Equal(t, domain.NodeTypeEmail, executor.NodeType())
}

// parseFirstClickToken finds the first /r/{token} link under endpoint in html and parses
// the token the way the click route does.
func parseFirstClickToken(t *testing.T, html, endpoint string) trackingtoken.Token {
	t.Helper()
	m := regexp.MustCompile(regexp.QuoteMeta(endpoint) + `/r/([A-Za-z0-9_-]+)`).FindStringSubmatch(html)
	require.NotNil(t, m, "expected a /r/{token} tracking link, got: %s", html)
	tok, err := trackingtoken.Parse(m[1], trackingtoken.PurposeClick)
	require.NoError(t, err)
	return tok
}

// TestEmailNodeExecutor_Execute_SignsTrackedLinks pins that an automation email's
// tracked links are signed with the workspace's tracking key.
func TestEmailNodeExecutor_Execute_SignsTrackedLinks(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockEmailQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
	mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockListRepo := mocks.NewMockListRepository(ctrl)
	mockContactListRepo := mocks.NewMockContactListRepository(ctrl)
	mockLogger := setupMockLoggerForNodeExecutor(ctrl)

	executor := NewEmailNodeExecutor(mockEmailQueueRepo, mockTemplateRepo, mockWorkspaceRepo, mockListRepo, mockContactListRepo, "https://api.example.com", mockLogger, nil)

	workspace := createTestWorkspaceWithEmailProvider()
	require.True(t, workspace.Settings.EmailTrackingEnabled)
	key := domain.TrackingSigningKey(workspace.Settings.SecretKey)
	require.NotEmpty(t, key)

	template := createTestTemplate()
	template.Email.VisualEditorTree = createValidMJMLTree(createTestTextBlock("txt1", `Visit <a href="https://example.com/promo">our shop</a>`))

	mockWorkspaceRepo.EXPECT().GetByID(gomock.Any(), "ws1").Return(workspace, nil)
	mockTemplateRepo.EXPECT().GetTemplateByID(gomock.Any(), "ws1", "tpl123", int64(0)).Return(template, nil)

	var html string
	mockEmailQueueRepo.EXPECT().
		Enqueue(gomock.Any(), "ws1", gomock.Any()).
		DoAndReturn(func(_ context.Context, _ string, entries []*domain.EmailQueueEntry) error {
			require.Len(t, entries, 1)
			html = entries[0].Payload.HTMLContent
			return nil
		})

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:         "email_node1",
			Type:       domain.NodeTypeEmail,
			NextNodeID: strPtr("next_node"),
			Config:     map[string]interface{}{"template_id": "tpl123"},
		},
		Contact:     &domain.ContactAutomation{ID: "ca1", ContactID: testContactIDFor("recipient@example.com"), ContactEmail: "recipient@example.com"},
		ContactData: &domain.Contact{Email: "recipient@example.com"},
		Automation:  &domain.Automation{ID: "auto1", Name: "Test Automation"},
	}

	_, err := executor.Execute(context.Background(), params)
	require.NoError(t, err)

	tok := parseFirstClickToken(t, html, "https://api.example.com")
	assert.Equal(t, "ws1", tok.WorkspaceID)
	assert.NotEmpty(t, tok.Tag, "the tracked link must carry a signature")
	assert.True(t, tok.Verify(key, trackingtoken.PurposeClick), "the tracked link must verify under the workspace's tracking key")
}

func TestEmailNodeExecutor_Execute_PreservesReplyTo(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockEmailQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
	mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockListRepo := mocks.NewMockListRepository(ctrl)
	mockContactListRepo := mocks.NewMockContactListRepository(ctrl)
	mockLogger := setupMockLoggerForNodeExecutor(ctrl)

	executor := NewEmailNodeExecutor(mockEmailQueueRepo, mockTemplateRepo, mockWorkspaceRepo, mockListRepo, mockContactListRepo, "https://api.example.com", mockLogger, nil)

	workspace := createTestWorkspaceWithEmailProvider()

	// Create template with ReplyTo set
	templateWithReplyTo := &domain.Template{
		ID:      "tpl123",
		Name:    "Test Template",
		Version: 1,
		Channel: "email",
		Email: &domain.EmailTemplate{
			Subject:          "Test Subject",
			SenderID:         "sender1",
			ReplyTo:          "support@example.com", // ReplyTo is set
			VisualEditorTree: createValidMJMLTree(createTestTextBlock("txt1", "Test content")),
		},
	}

	mockWorkspaceRepo.EXPECT().
		GetByID(gomock.Any(), "ws1").
		Return(workspace, nil)

	mockTemplateRepo.EXPECT().
		GetTemplateByID(gomock.Any(), "ws1", "tpl123", int64(0)).
		Return(templateWithReplyTo, nil)

	mockListRepo.EXPECT().
		GetListByID(gomock.Any(), "ws1", "list1").
		Return(&domain.List{ID: "list1", Name: "Test List"}, nil)

	// Verify that the enqueued entry has ReplyTo set correctly
	mockEmailQueueRepo.EXPECT().
		Enqueue(gomock.Any(), "ws1", gomock.Any()).
		DoAndReturn(func(ctx context.Context, workspaceID string, entries []*domain.EmailQueueEntry) error {
			require.Len(t, entries, 1)
			entry := entries[0]

			// This assertion should FAIL before the fix
			assert.Equal(t, "support@example.com", entry.Payload.EmailOptions.ReplyTo,
				"ReplyTo from template should be preserved in queue entry")

			return nil
		})

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:         "email_node1",
			Type:       domain.NodeTypeEmail,
			NextNodeID: strPtr("next_node"),
			Config: map[string]interface{}{
				"template_id": "tpl123",
			},
		},
		Contact: &domain.ContactAutomation{
			ID:           "ca1",
			ContactID:    "recipient@example.com",
			ContactEmail: "recipient@example.com",
		},
		ContactData: &domain.Contact{
			Email: "recipient@example.com",
		},
		Automation: &domain.Automation{
			ID:     "auto1",
			Name:   "Test Automation",
			ListID: "list1",
		},
	}

	result, err := executor.Execute(context.Background(), params)
	require.NoError(t, err)
	require.NotNil(t, result)
}

func TestEmailNodeExecutor_Execute_GeneratesTemplateURLs(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockEmailQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
	mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockListRepo := mocks.NewMockListRepository(ctrl)
	mockContactListRepo := mocks.NewMockContactListRepository(ctrl)
	mockLogger := setupMockLoggerForNodeExecutor(ctrl)

	executor := NewEmailNodeExecutor(mockEmailQueueRepo, mockTemplateRepo, mockWorkspaceRepo, mockListRepo, mockContactListRepo, "https://api.example.com", mockLogger, nil)

	workspace := createTestWorkspaceWithEmailProvider()
	template := createTestTemplate()

	mockWorkspaceRepo.EXPECT().
		GetByID(gomock.Any(), "ws1").
		Return(workspace, nil)

	mockTemplateRepo.EXPECT().
		GetTemplateByID(gomock.Any(), "ws1", "tpl123", int64(0)).
		Return(template, nil)

	mockListRepo.EXPECT().
		GetListByID(gomock.Any(), "ws1", "list1").
		Return(&domain.List{ID: "list1", Name: "Test List"}, nil)

	// Capture the enqueue call to verify List-Unsubscribe URL is set
	mockEmailQueueRepo.EXPECT().
		Enqueue(gomock.Any(), "ws1", gomock.Any()).
		DoAndReturn(func(ctx context.Context, workspaceID string, entries []*domain.EmailQueueEntry) error {
			require.Len(t, entries, 1)
			entry := entries[0]

			assert.NotEmpty(t, entry.Payload.EmailOptions.ListUnsubscribeURL,
				"ListUnsubscribeURL should be set from oneclick_unsubscribe_url")
			assert.Contains(t, entry.Payload.EmailOptions.ListUnsubscribeURL, "unsubscribe-oneclick",
				"ListUnsubscribeURL should contain unsubscribe-oneclick path")
			assert.Contains(t, entry.Payload.EmailOptions.ListUnsubscribeURL, "lids=list1",
				"ListUnsubscribeURL should contain the list ID")
			// The worker copies Payload.ListID into message_history.list_id, which the
			// complaint/bounce trigger needs to record the status on the list.
			assert.Equal(t, "list1", entry.Payload.ListID,
				"automation entry must carry the automation's list")

			return nil
		})

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:         "email_node1",
			Type:       domain.NodeTypeEmail,
			NextNodeID: strPtr("next_node"),
			Config: map[string]interface{}{
				"template_id": "tpl123",
			},
		},
		Contact: &domain.ContactAutomation{
			ID:           "ca1",
			ContactID:    "recipient@example.com",
			ContactEmail: "recipient@example.com",
		},
		ContactData: &domain.Contact{
			Email: "recipient@example.com",
		},
		Automation: &domain.Automation{
			ID:     "auto1",
			Name:   "Test Automation",
			ListID: "list1",
		},
	}

	result, err := executor.Execute(context.Background(), params)
	require.NoError(t, err)
	require.NotNil(t, result)
}

func TestEmailNodeExecutor_Execute_NoListID_StillWorks(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockEmailQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
	mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockListRepo := mocks.NewMockListRepository(ctrl)
	mockContactListRepo := mocks.NewMockContactListRepository(ctrl)
	mockLogger := setupMockLoggerForNodeExecutor(ctrl)

	executor := NewEmailNodeExecutor(mockEmailQueueRepo, mockTemplateRepo, mockWorkspaceRepo, mockListRepo, mockContactListRepo, "https://api.example.com", mockLogger, nil)

	workspace := createTestWorkspaceWithEmailProvider()
	template := createTestTemplate()

	mockWorkspaceRepo.EXPECT().
		GetByID(gomock.Any(), "ws1").
		Return(workspace, nil)

	mockTemplateRepo.EXPECT().
		GetTemplateByID(gomock.Any(), "ws1", "tpl123", int64(0)).
		Return(template, nil)

	// No GetListByID call expected since ListID is empty

	mockEmailQueueRepo.EXPECT().
		Enqueue(gomock.Any(), "ws1", gomock.Any()).
		DoAndReturn(func(ctx context.Context, workspaceID string, entries []*domain.EmailQueueEntry) error {
			require.Len(t, entries, 1)
			assert.Empty(t, entries[0].Payload.ListID, "an automation without a list sends for no list")
			return nil
		})

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:         "email_node1",
			Type:       domain.NodeTypeEmail,
			NextNodeID: strPtr("next_node"),
			Config: map[string]interface{}{
				"template_id": "tpl123",
			},
		},
		Contact: &domain.ContactAutomation{
			ID:           "ca1",
			ContactID:    "recipient@example.com",
			ContactEmail: "recipient@example.com",
		},
		ContactData: &domain.Contact{
			Email: "recipient@example.com",
		},
		Automation: &domain.Automation{
			ID:     "auto1",
			Name:   "Test Automation",
			ListID: "", // No list ID
		},
	}

	result, err := executor.Execute(context.Background(), params)
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, "next_node", *result.NextNodeID)
}

func TestEmailNodeExecutor_Execute_ListRepoError(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockEmailQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
	mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockListRepo := mocks.NewMockListRepository(ctrl)
	mockContactListRepo := mocks.NewMockContactListRepository(ctrl)
	mockLogger := setupMockLoggerForNodeExecutor(ctrl)

	executor := NewEmailNodeExecutor(mockEmailQueueRepo, mockTemplateRepo, mockWorkspaceRepo, mockListRepo, mockContactListRepo, "https://api.example.com", mockLogger, nil)

	workspace := createTestWorkspaceWithEmailProvider()
	template := createTestTemplate()

	mockWorkspaceRepo.EXPECT().
		GetByID(gomock.Any(), "ws1").
		Return(workspace, nil)

	mockTemplateRepo.EXPECT().
		GetTemplateByID(gomock.Any(), "ws1", "tpl123", int64(0)).
		Return(template, nil)

	mockListRepo.EXPECT().
		GetListByID(gomock.Any(), "ws1", "list1").
		Return(nil, errors.New("list not found"))

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:         "email_node1",
			Type:       domain.NodeTypeEmail,
			NextNodeID: strPtr("next_node"),
			Config: map[string]interface{}{
				"template_id": "tpl123",
			},
		},
		Contact: &domain.ContactAutomation{
			ID:           "ca1",
			ContactID:    "recipient@example.com",
			ContactEmail: "recipient@example.com",
		},
		ContactData: &domain.Contact{
			Email: "recipient@example.com",
		},
		Automation: &domain.Automation{
			ID:     "auto1",
			Name:   "Test Automation",
			ListID: "list1",
		},
	}

	result, err := executor.Execute(context.Background(), params)
	assert.Error(t, err)
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "failed to get list")
}

// createTestTemplateWithCategory creates a test template with a specific category
func createTestTemplateWithCategory(category string) *domain.Template {
	t := createTestTemplate()
	t.Category = category
	return t
}

func TestIsSubscriptionSensitiveCategory(t *testing.T) {
	tests := []struct {
		category string
		expected bool
	}{
		{"marketing", true},
		{"blog", true},
		{"transactional", false},
		{"unsubscribe", false},
		{"welcome", false},
		{"opt_in", false},
		{"bounce", false},
		{"blocklist", false},
		{"other", false},
		{"", false},
	}

	for _, tc := range tests {
		t.Run(tc.category, func(t *testing.T) {
			assert.Equal(t, tc.expected, isSubscriptionSensitiveCategory(tc.category))
		})
	}
}

func TestEmailNodeExecutor_Execute_MarketingEmail_UnsubscribedContact(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockEmailQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
	mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockListRepo := mocks.NewMockListRepository(ctrl)
	mockContactListRepo := mocks.NewMockContactListRepository(ctrl)
	mockLogger := setupMockLoggerForNodeExecutor(ctrl)

	executor := NewEmailNodeExecutor(mockEmailQueueRepo, mockTemplateRepo, mockWorkspaceRepo, mockListRepo, mockContactListRepo, "https://api.example.com", mockLogger, nil)

	workspace := createTestWorkspaceWithEmailProvider()
	template := createTestTemplateWithCategory("marketing")

	mockWorkspaceRepo.EXPECT().GetByID(gomock.Any(), "ws1").Return(workspace, nil)
	mockTemplateRepo.EXPECT().GetTemplateByID(gomock.Any(), "ws1", "tpl123", int64(0)).Return(template, nil)
	mockContactListRepo.EXPECT().
		GetContactListIncludingRemoved(gomock.Any(), "ws1", "recipient@example.com", "list1").
		Return(&domain.ContactList{
			Email:  "recipient@example.com",
			ListID: "list1",
			Status: domain.ContactListStatusUnsubscribed,
		}, nil)

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:         "email_node1",
			Type:       domain.NodeTypeEmail,
			NextNodeID: strPtr("next_node"),
			Config:     map[string]interface{}{"template_id": "tpl123"},
		},
		Contact:     &domain.ContactAutomation{ID: "ca1", ContactID: testContactIDFor("recipient@example.com"), ContactEmail: "recipient@example.com"},
		ContactData: &domain.Contact{Email: "recipient@example.com"},
		Automation:  &domain.Automation{ID: "auto1", Name: "Test Automation", ListID: "list1"},
	}

	result, err := executor.Execute(context.Background(), params)
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Nil(t, result.NextNodeID)
	assert.Equal(t, domain.ContactAutomationStatusExited, result.Status)
	require.NotNil(t, result.ExitReason)
	assert.Equal(t, "unsubscribed", *result.ExitReason)
	assert.Equal(t, true, result.Output["skipped"])
	assert.Equal(t, "unsubscribed", result.Output["skip_reason"])
}

func TestEmailNodeExecutor_Execute_MarketingEmail_BouncedContact(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockEmailQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
	mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockListRepo := mocks.NewMockListRepository(ctrl)
	mockContactListRepo := mocks.NewMockContactListRepository(ctrl)
	mockLogger := setupMockLoggerForNodeExecutor(ctrl)

	executor := NewEmailNodeExecutor(mockEmailQueueRepo, mockTemplateRepo, mockWorkspaceRepo, mockListRepo, mockContactListRepo, "https://api.example.com", mockLogger, nil)

	workspace := createTestWorkspaceWithEmailProvider()
	template := createTestTemplateWithCategory("marketing")

	mockWorkspaceRepo.EXPECT().GetByID(gomock.Any(), "ws1").Return(workspace, nil)
	mockTemplateRepo.EXPECT().GetTemplateByID(gomock.Any(), "ws1", "tpl123", int64(0)).Return(template, nil)
	mockContactListRepo.EXPECT().
		GetContactListIncludingRemoved(gomock.Any(), "ws1", "recipient@example.com", "list1").
		Return(&domain.ContactList{
			Email:  "recipient@example.com",
			ListID: "list1",
			Status: domain.ContactListStatusBounced,
		}, nil)

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:         "email_node1",
			Type:       domain.NodeTypeEmail,
			NextNodeID: strPtr("next_node"),
			Config:     map[string]interface{}{"template_id": "tpl123"},
		},
		Contact:     &domain.ContactAutomation{ID: "ca1", ContactID: testContactIDFor("recipient@example.com"), ContactEmail: "recipient@example.com"},
		ContactData: &domain.Contact{Email: "recipient@example.com"},
		Automation:  &domain.Automation{ID: "auto1", Name: "Test Automation", ListID: "list1"},
	}

	result, err := executor.Execute(context.Background(), params)
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, domain.ContactAutomationStatusExited, result.Status)
	require.NotNil(t, result.ExitReason)
	assert.Equal(t, "bounced", *result.ExitReason)
}

func TestEmailNodeExecutor_Execute_MarketingEmail_ComplainedContact(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockEmailQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
	mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockListRepo := mocks.NewMockListRepository(ctrl)
	mockContactListRepo := mocks.NewMockContactListRepository(ctrl)
	mockLogger := setupMockLoggerForNodeExecutor(ctrl)

	executor := NewEmailNodeExecutor(mockEmailQueueRepo, mockTemplateRepo, mockWorkspaceRepo, mockListRepo, mockContactListRepo, "https://api.example.com", mockLogger, nil)

	workspace := createTestWorkspaceWithEmailProvider()
	template := createTestTemplateWithCategory("marketing")

	mockWorkspaceRepo.EXPECT().GetByID(gomock.Any(), "ws1").Return(workspace, nil)
	mockTemplateRepo.EXPECT().GetTemplateByID(gomock.Any(), "ws1", "tpl123", int64(0)).Return(template, nil)
	mockContactListRepo.EXPECT().
		GetContactListIncludingRemoved(gomock.Any(), "ws1", "recipient@example.com", "list1").
		Return(&domain.ContactList{
			Email:  "recipient@example.com",
			ListID: "list1",
			Status: domain.ContactListStatusComplained,
		}, nil)

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:         "email_node1",
			Type:       domain.NodeTypeEmail,
			NextNodeID: strPtr("next_node"),
			Config:     map[string]interface{}{"template_id": "tpl123"},
		},
		Contact:     &domain.ContactAutomation{ID: "ca1", ContactID: testContactIDFor("recipient@example.com"), ContactEmail: "recipient@example.com"},
		ContactData: &domain.Contact{Email: "recipient@example.com"},
		Automation:  &domain.Automation{ID: "auto1", Name: "Test Automation", ListID: "list1"},
	}

	result, err := executor.Execute(context.Background(), params)
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, domain.ContactAutomationStatusExited, result.Status)
	require.NotNil(t, result.ExitReason)
	assert.Equal(t, "complained", *result.ExitReason)
}

func TestEmailNodeExecutor_Execute_MarketingEmail_ActiveContact(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockEmailQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
	mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockListRepo := mocks.NewMockListRepository(ctrl)
	mockContactListRepo := mocks.NewMockContactListRepository(ctrl)
	mockLogger := setupMockLoggerForNodeExecutor(ctrl)

	executor := NewEmailNodeExecutor(mockEmailQueueRepo, mockTemplateRepo, mockWorkspaceRepo, mockListRepo, mockContactListRepo, "https://api.example.com", mockLogger, nil)

	workspace := createTestWorkspaceWithEmailProvider()
	template := createTestTemplateWithCategory("marketing")

	mockWorkspaceRepo.EXPECT().GetByID(gomock.Any(), "ws1").Return(workspace, nil)
	mockTemplateRepo.EXPECT().GetTemplateByID(gomock.Any(), "ws1", "tpl123", int64(0)).Return(template, nil)
	mockContactListRepo.EXPECT().
		GetContactListIncludingRemoved(gomock.Any(), "ws1", "recipient@example.com", "list1").
		Return(&domain.ContactList{
			Email:  "recipient@example.com",
			ListID: "list1",
			Status: domain.ContactListStatusActive,
		}, nil)
	mockListRepo.EXPECT().GetListByID(gomock.Any(), "ws1", "list1").
		Return(&domain.List{ID: "list1", Name: "Test List"}, nil)
	mockEmailQueueRepo.EXPECT().Enqueue(gomock.Any(), "ws1", gomock.Any()).
		DoAndReturn(func(_ context.Context, _ string, entries []*domain.EmailQueueEntry) error {
			require.Len(t, entries, 1)
			assert.Equal(t, domain.OptOutContactListStatuses(), entries[0].Payload.BlockingStatuses)
			return nil
		})

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:         "email_node1",
			Type:       domain.NodeTypeEmail,
			NextNodeID: strPtr("next_node"),
			Config:     map[string]interface{}{"template_id": "tpl123"},
		},
		Contact:     &domain.ContactAutomation{ID: "ca1", ContactID: testContactIDFor("recipient@example.com"), ContactEmail: "recipient@example.com"},
		ContactData: &domain.Contact{Email: "recipient@example.com"},
		Automation:  &domain.Automation{ID: "auto1", Name: "Test Automation", ListID: "list1"},
	}

	result, err := executor.Execute(context.Background(), params)
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, "next_node", *result.NextNodeID)
	assert.Equal(t, domain.ContactAutomationStatusActive, result.Status)
	assert.Nil(t, result.ExitReason)
	assert.Equal(t, true, result.Output["queued"])
}

func TestEmailNodeExecutor_Execute_MarketingEmail_ContactNotInList(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockEmailQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
	mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockListRepo := mocks.NewMockListRepository(ctrl)
	mockContactListRepo := mocks.NewMockContactListRepository(ctrl)
	mockLogger := setupMockLoggerForNodeExecutor(ctrl)

	executor := NewEmailNodeExecutor(mockEmailQueueRepo, mockTemplateRepo, mockWorkspaceRepo, mockListRepo, mockContactListRepo, "https://api.example.com", mockLogger, nil)

	workspace := createTestWorkspaceWithEmailProvider()
	template := createTestTemplateWithCategory("marketing")

	mockWorkspaceRepo.EXPECT().GetByID(gomock.Any(), "ws1").Return(workspace, nil)
	mockTemplateRepo.EXPECT().GetTemplateByID(gomock.Any(), "ws1", "tpl123", int64(0)).Return(template, nil)
	mockContactListRepo.EXPECT().
		GetContactListIncludingRemoved(gomock.Any(), "ws1", "recipient@example.com", "list1").
		Return(nil, &domain.ErrContactListNotFound{Message: "not found"})
	mockListRepo.EXPECT().GetListByID(gomock.Any(), "ws1", "list1").
		Return(&domain.List{ID: "list1", Name: "Test List"}, nil)
	mockEmailQueueRepo.EXPECT().Enqueue(gomock.Any(), "ws1", gomock.Any()).
		DoAndReturn(func(_ context.Context, _ string, entries []*domain.EmailQueueEntry) error {
			require.Len(t, entries, 1)
			assert.Equal(t, domain.OptOutContactListStatuses(), entries[0].Payload.BlockingStatuses)
			return nil
		})

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:         "email_node1",
			Type:       domain.NodeTypeEmail,
			NextNodeID: strPtr("next_node"),
			Config:     map[string]interface{}{"template_id": "tpl123"},
		},
		Contact:     &domain.ContactAutomation{ID: "ca1", ContactID: testContactIDFor("recipient@example.com"), ContactEmail: "recipient@example.com"},
		ContactData: &domain.Contact{Email: "recipient@example.com"},
		Automation:  &domain.Automation{ID: "auto1", Name: "Test Automation", ListID: "list1"},
	}

	result, err := executor.Execute(context.Background(), params)
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, "next_node", *result.NextNodeID)
	assert.Equal(t, domain.ContactAutomationStatusActive, result.Status)
	assert.Equal(t, true, result.Output["queued"])
}

// A contact removed from the automation's list is a non-member, and non-members receive
// its emails by design. A removal ends membership, though, not the opt-out, bounce or
// complaint recorded on the row: those still stop the email, as they do for a member.
// GetContactListByIDs hides removed rows, so the gate must read the row itself.
func TestEmailNodeExecutor_Execute_MarketingEmail_RemovedContact(t *testing.T) {
	removedAt := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		status   domain.ContactListStatus
		skipped  bool
		category string
	}{
		{domain.ContactListStatusComplained, true, "marketing"},
		{domain.ContactListStatusBounced, true, "marketing"},
		{domain.ContactListStatusUnsubscribed, true, "marketing"},
		{domain.ContactListStatusComplained, true, "blog"},
		// Removed while subscribed: a non-member like any other
		{domain.ContactListStatusActive, false, "marketing"},
		{domain.ContactListStatusPending, false, "marketing"},
	}

	for _, tc := range cases {
		t.Run(tc.category+" email, removed "+string(tc.status)+" row", func(t *testing.T) {
			ctrl := gomock.NewController(t)
			defer ctrl.Finish()

			mockEmailQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
			mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
			mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
			mockListRepo := mocks.NewMockListRepository(ctrl)
			mockContactListRepo := mocks.NewMockContactListRepository(ctrl)
			mockLogger := setupMockLoggerForNodeExecutor(ctrl)

			executor := NewEmailNodeExecutor(mockEmailQueueRepo, mockTemplateRepo, mockWorkspaceRepo, mockListRepo, mockContactListRepo, "https://api.example.com", mockLogger, nil)

			mockWorkspaceRepo.EXPECT().GetByID(gomock.Any(), "ws1").Return(createTestWorkspaceWithEmailProvider(), nil)
			mockTemplateRepo.EXPECT().GetTemplateByID(gomock.Any(), "ws1", "tpl123", int64(0)).
				Return(createTestTemplateWithCategory(tc.category), nil)
			mockContactListRepo.EXPECT().
				GetContactListIncludingRemoved(gomock.Any(), "ws1", "recipient@example.com", "list1").
				Return(&domain.ContactList{
					Email:     "recipient@example.com",
					ListID:    "list1",
					Status:    tc.status,
					DeletedAt: &removedAt,
				}, nil)
			if !tc.skipped {
				mockListRepo.EXPECT().GetListByID(gomock.Any(), "ws1", "list1").
					Return(&domain.List{ID: "list1", Name: "Test List"}, nil)
				mockEmailQueueRepo.EXPECT().Enqueue(gomock.Any(), "ws1", gomock.Any()).Return(nil)
			}
			// Otherwise no Enqueue expectation: gomock fails the test if the email is queued

			params := NodeExecutionParams{
				WorkspaceID: "ws1",
				Node: &domain.AutomationNode{
					ID:         "email_node1",
					Type:       domain.NodeTypeEmail,
					NextNodeID: strPtr("next_node"),
					Config:     map[string]interface{}{"template_id": "tpl123"},
				},
				Contact:     &domain.ContactAutomation{ID: "ca1", ContactID: testContactIDFor("recipient@example.com"), ContactEmail: "recipient@example.com"},
				ContactData: &domain.Contact{Email: "recipient@example.com"},
				Automation:  &domain.Automation{ID: "auto1", Name: "Test Automation", ListID: "list1"},
			}

			result, err := executor.Execute(context.Background(), params)
			require.NoError(t, err)
			require.NotNil(t, result)
			if tc.skipped {
				assert.Nil(t, result.NextNodeID)
				assert.Equal(t, domain.ContactAutomationStatusExited, result.Status)
				require.NotNil(t, result.ExitReason)
				assert.Equal(t, string(tc.status), *result.ExitReason)
				assert.Equal(t, true, result.Output["skipped"])
				assert.Equal(t, string(tc.status), result.Output["skip_reason"])
			} else {
				require.NotNil(t, result.NextNodeID)
				assert.Equal(t, "next_node", *result.NextNodeID)
				assert.Equal(t, domain.ContactAutomationStatusActive, result.Status)
				assert.Equal(t, true, result.Output["queued"])
			}
		})
	}
}

func TestEmailNodeExecutor_Execute_MarketingEmail_NoListID(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockEmailQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
	mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockListRepo := mocks.NewMockListRepository(ctrl)
	mockContactListRepo := mocks.NewMockContactListRepository(ctrl)
	mockLogger := setupMockLoggerForNodeExecutor(ctrl)

	executor := NewEmailNodeExecutor(mockEmailQueueRepo, mockTemplateRepo, mockWorkspaceRepo, mockListRepo, mockContactListRepo, "https://api.example.com", mockLogger, nil)

	workspace := createTestWorkspaceWithEmailProvider()
	template := createTestTemplateWithCategory("marketing")

	mockWorkspaceRepo.EXPECT().GetByID(gomock.Any(), "ws1").Return(workspace, nil)
	mockTemplateRepo.EXPECT().GetTemplateByID(gomock.Any(), "ws1", "tpl123", int64(0)).Return(template, nil)
	// No contactListRepo expectation — check should be skipped when ListID is empty
	mockEmailQueueRepo.EXPECT().Enqueue(gomock.Any(), "ws1", gomock.Any()).
		DoAndReturn(func(_ context.Context, _ string, entries []*domain.EmailQueueEntry) error {
			require.Len(t, entries, 1)
			assert.Equal(t, []domain.ContactListStatus{}, entries[0].Payload.BlockingStatuses)
			return nil
		})

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:         "email_node1",
			Type:       domain.NodeTypeEmail,
			NextNodeID: strPtr("next_node"),
			Config:     map[string]interface{}{"template_id": "tpl123"},
		},
		Contact:     &domain.ContactAutomation{ID: "ca1", ContactID: testContactIDFor("recipient@example.com"), ContactEmail: "recipient@example.com"},
		ContactData: &domain.Contact{Email: "recipient@example.com"},
		Automation:  &domain.Automation{ID: "auto1", Name: "Test Automation", ListID: ""},
	}

	result, err := executor.Execute(context.Background(), params)
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, "next_node", *result.NextNodeID)
	assert.Equal(t, domain.ContactAutomationStatusActive, result.Status)
}

func TestEmailNodeExecutor_Execute_TransactionalEmail_UnsubscribedContact(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockEmailQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
	mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockListRepo := mocks.NewMockListRepository(ctrl)
	mockContactListRepo := mocks.NewMockContactListRepository(ctrl)
	mockLogger := setupMockLoggerForNodeExecutor(ctrl)

	executor := NewEmailNodeExecutor(mockEmailQueueRepo, mockTemplateRepo, mockWorkspaceRepo, mockListRepo, mockContactListRepo, "https://api.example.com", mockLogger, nil)

	workspace := createTestWorkspaceWithEmailProvider()
	template := createTestTemplateWithCategory("transactional")

	mockWorkspaceRepo.EXPECT().GetByID(gomock.Any(), "ws1").Return(workspace, nil)
	mockTemplateRepo.EXPECT().GetTemplateByID(gomock.Any(), "ws1", "tpl123", int64(0)).Return(template, nil)
	// No contactListRepo expectation — transactional emails bypass subscription check
	mockListRepo.EXPECT().GetListByID(gomock.Any(), "ws1", "list1").
		Return(&domain.List{ID: "list1", Name: "Test List"}, nil)
	mockEmailQueueRepo.EXPECT().Enqueue(gomock.Any(), "ws1", gomock.Any()).
		DoAndReturn(func(_ context.Context, _ string, entries []*domain.EmailQueueEntry) error {
			require.Len(t, entries, 1)
			assert.Equal(t, []domain.ContactListStatus{}, entries[0].Payload.BlockingStatuses)
			return nil
		})

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:         "email_node1",
			Type:       domain.NodeTypeEmail,
			NextNodeID: strPtr("next_node"),
			Config:     map[string]interface{}{"template_id": "tpl123"},
		},
		Contact:     &domain.ContactAutomation{ID: "ca1", ContactID: testContactIDFor("recipient@example.com"), ContactEmail: "recipient@example.com"},
		ContactData: &domain.Contact{Email: "recipient@example.com"},
		Automation:  &domain.Automation{ID: "auto1", Name: "Test Automation", ListID: "list1"},
	}

	result, err := executor.Execute(context.Background(), params)
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, "next_node", *result.NextNodeID)
	assert.Equal(t, domain.ContactAutomationStatusActive, result.Status)
	assert.Equal(t, true, result.Output["queued"])
}

func TestEmailNodeExecutor_Execute_UnsubscribeCategoryEmail_UnsubscribedContact(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockEmailQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
	mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockListRepo := mocks.NewMockListRepository(ctrl)
	mockContactListRepo := mocks.NewMockContactListRepository(ctrl)
	mockLogger := setupMockLoggerForNodeExecutor(ctrl)

	executor := NewEmailNodeExecutor(mockEmailQueueRepo, mockTemplateRepo, mockWorkspaceRepo, mockListRepo, mockContactListRepo, "https://api.example.com", mockLogger, nil)

	workspace := createTestWorkspaceWithEmailProvider()
	template := createTestTemplateWithCategory("unsubscribe")

	mockWorkspaceRepo.EXPECT().GetByID(gomock.Any(), "ws1").Return(workspace, nil)
	mockTemplateRepo.EXPECT().GetTemplateByID(gomock.Any(), "ws1", "tpl123", int64(0)).Return(template, nil)
	// No contactListRepo expectation — unsubscribe category bypasses check
	mockListRepo.EXPECT().GetListByID(gomock.Any(), "ws1", "list1").
		Return(&domain.List{ID: "list1", Name: "Test List"}, nil)
	mockEmailQueueRepo.EXPECT().Enqueue(gomock.Any(), "ws1", gomock.Any()).
		DoAndReturn(func(_ context.Context, _ string, entries []*domain.EmailQueueEntry) error {
			require.Len(t, entries, 1)
			assert.Equal(t, []domain.ContactListStatus{}, entries[0].Payload.BlockingStatuses)
			return nil
		})

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:         "email_node1",
			Type:       domain.NodeTypeEmail,
			NextNodeID: strPtr("next_node"),
			Config:     map[string]interface{}{"template_id": "tpl123"},
		},
		Contact:     &domain.ContactAutomation{ID: "ca1", ContactID: testContactIDFor("recipient@example.com"), ContactEmail: "recipient@example.com"},
		ContactData: &domain.Contact{Email: "recipient@example.com"},
		Automation:  &domain.Automation{ID: "auto1", Name: "Test Automation", ListID: "list1"},
	}

	result, err := executor.Execute(context.Background(), params)
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, "next_node", *result.NextNodeID)
	assert.Equal(t, true, result.Output["queued"])
}

func TestEmailNodeExecutor_Execute_BlogEmail_UnsubscribedContact(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockEmailQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
	mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockListRepo := mocks.NewMockListRepository(ctrl)
	mockContactListRepo := mocks.NewMockContactListRepository(ctrl)
	mockLogger := setupMockLoggerForNodeExecutor(ctrl)

	executor := NewEmailNodeExecutor(mockEmailQueueRepo, mockTemplateRepo, mockWorkspaceRepo, mockListRepo, mockContactListRepo, "https://api.example.com", mockLogger, nil)

	workspace := createTestWorkspaceWithEmailProvider()
	template := createTestTemplateWithCategory("blog")

	mockWorkspaceRepo.EXPECT().GetByID(gomock.Any(), "ws1").Return(workspace, nil)
	mockTemplateRepo.EXPECT().GetTemplateByID(gomock.Any(), "ws1", "tpl123", int64(0)).Return(template, nil)
	mockContactListRepo.EXPECT().
		GetContactListIncludingRemoved(gomock.Any(), "ws1", "recipient@example.com", "list1").
		Return(&domain.ContactList{
			Email:  "recipient@example.com",
			ListID: "list1",
			Status: domain.ContactListStatusUnsubscribed,
		}, nil)

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:         "email_node1",
			Type:       domain.NodeTypeEmail,
			NextNodeID: strPtr("next_node"),
			Config:     map[string]interface{}{"template_id": "tpl123"},
		},
		Contact:     &domain.ContactAutomation{ID: "ca1", ContactID: testContactIDFor("recipient@example.com"), ContactEmail: "recipient@example.com"},
		ContactData: &domain.Contact{Email: "recipient@example.com"},
		Automation:  &domain.Automation{ID: "auto1", Name: "Test Automation", ListID: "list1"},
	}

	result, err := executor.Execute(context.Background(), params)
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, domain.ContactAutomationStatusExited, result.Status)
	require.NotNil(t, result.ExitReason)
	assert.Equal(t, "unsubscribed", *result.ExitReason)
}

func TestEmailNodeExecutor_Execute_MarketingEmail_ContactListRepoError(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockEmailQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
	mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockListRepo := mocks.NewMockListRepository(ctrl)
	mockContactListRepo := mocks.NewMockContactListRepository(ctrl)
	mockLogger := setupMockLoggerForNodeExecutor(ctrl)

	executor := NewEmailNodeExecutor(mockEmailQueueRepo, mockTemplateRepo, mockWorkspaceRepo, mockListRepo, mockContactListRepo, "https://api.example.com", mockLogger, nil)

	workspace := createTestWorkspaceWithEmailProvider()
	template := createTestTemplateWithCategory("marketing")

	mockWorkspaceRepo.EXPECT().GetByID(gomock.Any(), "ws1").Return(workspace, nil)
	mockTemplateRepo.EXPECT().GetTemplateByID(gomock.Any(), "ws1", "tpl123", int64(0)).Return(template, nil)
	mockContactListRepo.EXPECT().
		GetContactListIncludingRemoved(gomock.Any(), "ws1", "recipient@example.com", "list1").
		Return(nil, errors.New("database connection error"))

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:         "email_node1",
			Type:       domain.NodeTypeEmail,
			NextNodeID: strPtr("next_node"),
			Config:     map[string]interface{}{"template_id": "tpl123"},
		},
		Contact:     &domain.ContactAutomation{ID: "ca1", ContactID: testContactIDFor("recipient@example.com"), ContactEmail: "recipient@example.com"},
		ContactData: &domain.Contact{Email: "recipient@example.com"},
		Automation:  &domain.Automation{ID: "auto1", Name: "Test Automation", ListID: "list1"},
	}

	result, err := executor.Execute(context.Background(), params)
	assert.Error(t, err)
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "failed to check contact subscription status")
}

// buildSimpleCondition creates a simple TreeNode condition for testing
func buildSimpleCondition() *domain.TreeNode {
	return &domain.TreeNode{
		Kind: "leaf",
		Leaf: &domain.TreeNodeLeaf{
			Source: "contacts",
			Contact: &domain.ContactCondition{
				Filters: []*domain.DimensionFilter{
					{
						FieldName:    "email",
						FieldType:    "string",
						Operator:     "equals",
						StringValues: []string{"test@example.com"},
					},
				},
			},
		},
	}
}

func TestBranchNodeExecutor_Execute_FirstPathMatches(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	// Create mock DB
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	// Mock workspace repo
	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockWorkspaceRepo.EXPECT().
		GetConnection(gomock.Any(), "ws1").
		Return(db, nil)

	// Mock SQL query - first path matches
	mock.ExpectQuery("SELECT EXISTS").
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))

	executor := NewBranchNodeExecutor(NewQueryBuilder(), mockWorkspaceRepo)

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:   "branch1",
			Type: domain.NodeTypeBranch,
			Config: map[string]interface{}{
				"paths": []interface{}{
					map[string]interface{}{
						"id":           "p1",
						"name":         "VIP Path",
						"next_node_id": "vip_node",
						"conditions":   buildSimpleConditionMap(),
					},
					map[string]interface{}{
						"id":           "p2",
						"name":         "Regular Path",
						"next_node_id": "regular_node",
					},
				},
				"default_path_id": "p2",
			},
		},
		ContactData: &domain.Contact{Email: "test@example.com"},
	}

	result, err := executor.Execute(context.Background(), params)
	require.NoError(t, err)
	require.NotNil(t, result)

	assert.Equal(t, "vip_node", *result.NextNodeID)
	assert.Equal(t, "branch", result.Output["node_type"])
	assert.Equal(t, "p1", result.Output["path_taken"])
	assert.Equal(t, domain.ContactAutomationStatusActive, result.Status)
}

// buildSimpleConditionMap creates a simple condition map for testing branch/filter nodes
// This matches the actual TreeNode schema used by the codebase
func buildSimpleConditionMap() map[string]interface{} {
	return map[string]interface{}{
		"kind": "leaf",
		"leaf": map[string]interface{}{
			"source": "contacts",
			"contact": map[string]interface{}{
				"filters": []interface{}{
					map[string]interface{}{
						"field_name":    "email",
						"field_type":    "string",
						"operator":      "equals",
						"string_values": []interface{}{"test@example.com"},
					},
				},
			},
		},
	}
}

func TestBranchNodeExecutor_Execute_SecondPathMatches(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	// GetConnection is called once at the start
	mockWorkspaceRepo.EXPECT().
		GetConnection(gomock.Any(), "ws1").
		Return(db, nil)

	// First path doesn't match
	mock.ExpectQuery("SELECT EXISTS").
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))

	// Second path matches
	mock.ExpectQuery("SELECT EXISTS").
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))

	executor := NewBranchNodeExecutor(NewQueryBuilder(), mockWorkspaceRepo)

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:   "branch1",
			Type: domain.NodeTypeBranch,
			Config: map[string]interface{}{
				"paths": []interface{}{
					map[string]interface{}{
						"id":           "p1",
						"name":         "VIP Path",
						"next_node_id": "vip_node",
						"conditions":   buildSimpleConditionMap(),
					},
					map[string]interface{}{
						"id":           "p2",
						"name":         "Regular Path",
						"next_node_id": "regular_node",
						"conditions":   buildSimpleConditionMap(),
					},
				},
				"default_path_id": "p1",
			},
		},
		ContactData: &domain.Contact{Email: "other@example.com"},
	}

	result, err := executor.Execute(context.Background(), params)
	require.NoError(t, err)
	require.NotNil(t, result)

	assert.Equal(t, "regular_node", *result.NextNodeID)
	assert.Equal(t, "p2", result.Output["path_taken"])
}

func TestBranchNodeExecutor_Execute_DefaultPath(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockWorkspaceRepo.EXPECT().
		GetConnection(gomock.Any(), "ws1").
		Return(db, nil)

	// Path doesn't match
	mock.ExpectQuery("SELECT EXISTS").
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))

	executor := NewBranchNodeExecutor(NewQueryBuilder(), mockWorkspaceRepo)

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:   "branch1",
			Type: domain.NodeTypeBranch,
			Config: map[string]interface{}{
				"paths": []interface{}{
					map[string]interface{}{
						"id":           "p1",
						"name":         "VIP Path",
						"next_node_id": "vip_node",
						"conditions":   buildSimpleConditionMap(),
					},
					map[string]interface{}{
						"id":           "p2",
						"name":         "Default Path",
						"next_node_id": "default_node",
					},
				},
				"default_path_id": "p2",
			},
		},
		ContactData: &domain.Contact{Email: "other@example.com"},
	}

	result, err := executor.Execute(context.Background(), params)
	require.NoError(t, err)
	require.NotNil(t, result)

	assert.Equal(t, "default_node", *result.NextNodeID)
	assert.Equal(t, "default", result.Output["path_taken"])
}

func TestBranchNodeExecutor_Execute_NilConditionsSkipped(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	db, _, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	// GetConnection is still called even when no conditions need evaluation
	mockWorkspaceRepo.EXPECT().
		GetConnection(gomock.Any(), "ws1").
		Return(db, nil)

	executor := NewBranchNodeExecutor(NewQueryBuilder(), mockWorkspaceRepo)

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:   "branch1",
			Type: domain.NodeTypeBranch,
			Config: map[string]interface{}{
				"paths": []interface{}{
					map[string]interface{}{
						"id":           "p1",
						"name":         "Path without conditions",
						"next_node_id": "some_node",
						// No conditions - should be skipped
					},
					map[string]interface{}{
						"id":           "p2",
						"name":         "Default Path",
						"next_node_id": "default_node",
					},
				},
				"default_path_id": "p2",
			},
		},
		ContactData: &domain.Contact{Email: "test@example.com"},
	}

	result, err := executor.Execute(context.Background(), params)
	require.NoError(t, err)
	require.NotNil(t, result)

	// Should fall through to default
	assert.Equal(t, "default_node", *result.NextNodeID)
	assert.Equal(t, "default", result.Output["path_taken"])
}

func TestBranchNodeExecutor_Execute_DBConnectionError(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockWorkspaceRepo.EXPECT().
		GetConnection(gomock.Any(), "ws1").
		Return(nil, errors.New("database connection error"))

	executor := NewBranchNodeExecutor(NewQueryBuilder(), mockWorkspaceRepo)

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:   "branch1",
			Type: domain.NodeTypeBranch,
			Config: map[string]interface{}{
				"paths": []interface{}{
					map[string]interface{}{
						"id":           "p1",
						"name":         "VIP Path",
						"next_node_id": "vip_node",
						"conditions":   buildSimpleConditionMap(),
					},
				},
				"default_path_id": "p1",
			},
		},
		ContactData: &domain.Contact{Email: "test@example.com"},
	}

	result, err := executor.Execute(context.Background(), params)
	assert.Error(t, err)
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "failed to get db connection")
}

func TestBranchNodeExecutor_Execute_QueryError(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockWorkspaceRepo.EXPECT().
		GetConnection(gomock.Any(), "ws1").
		Return(db, nil)

	// Query fails
	mock.ExpectQuery("SELECT EXISTS").
		WillReturnError(sql.ErrConnDone)

	executor := NewBranchNodeExecutor(NewQueryBuilder(), mockWorkspaceRepo)

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:   "branch1",
			Type: domain.NodeTypeBranch,
			Config: map[string]interface{}{
				"paths": []interface{}{
					map[string]interface{}{
						"id":           "p1",
						"name":         "VIP Path",
						"next_node_id": "vip_node",
						"conditions":   buildSimpleConditionMap(),
					},
				},
				"default_path_id": "p1",
			},
		},
		ContactData: &domain.Contact{Email: "test@example.com"},
	}

	result, err := executor.Execute(context.Background(), params)
	assert.Error(t, err)
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "failed to evaluate path")
}

func TestBranchNodeExecutor_Execute_NoPathsCompletes(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	db, _, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	// GetConnection is always called
	mockWorkspaceRepo.EXPECT().
		GetConnection(gomock.Any(), "ws1").
		Return(db, nil)

	executor := NewBranchNodeExecutor(NewQueryBuilder(), mockWorkspaceRepo)

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:   "branch1",
			Type: domain.NodeTypeBranch,
			Config: map[string]interface{}{
				"paths":           []interface{}{},
				"default_path_id": "nonexistent",
			},
		},
		ContactData: &domain.Contact{Email: "test@example.com"},
	}

	result, err := executor.Execute(context.Background(), params)
	require.NoError(t, err)
	require.NotNil(t, result)

	assert.Nil(t, result.NextNodeID)
	assert.Equal(t, domain.ContactAutomationStatusCompleted, result.Status)
	assert.Equal(t, "none", result.Output["path_taken"])
}

func TestBranchNodeExecutor_NodeType(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	executor := NewBranchNodeExecutor(NewQueryBuilder(), mockWorkspaceRepo)
	assert.Equal(t, domain.NodeTypeBranch, executor.NodeType())
}

func TestFilterNodeExecutor_Execute_PassesFilter(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockWorkspaceRepo.EXPECT().
		GetConnection(gomock.Any(), "ws1").
		Return(db, nil)

	// Contact matches filter
	mock.ExpectQuery("SELECT EXISTS").
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))

	executor := NewFilterNodeExecutor(NewQueryBuilder(), mockWorkspaceRepo)

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:   "filter1",
			Type: domain.NodeTypeFilter,
			Config: map[string]interface{}{
				"continue_node_id": "continue_node",
				"exit_node_id":     "exit_node",
				"conditions":       buildSimpleConditionMap(),
			},
		},
		ContactData: &domain.Contact{Email: "test@example.com"},
	}

	result, err := executor.Execute(context.Background(), params)
	require.NoError(t, err)
	require.NotNil(t, result)

	assert.Equal(t, "continue_node", *result.NextNodeID)
	assert.Equal(t, "filter", result.Output["node_type"])
	assert.Equal(t, true, result.Output["filter_passed"])
	assert.Equal(t, domain.ContactAutomationStatusActive, result.Status)
}

func TestFilterNodeExecutor_Execute_FailsFilter(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockWorkspaceRepo.EXPECT().
		GetConnection(gomock.Any(), "ws1").
		Return(db, nil)

	// Contact doesn't match filter
	mock.ExpectQuery("SELECT EXISTS").
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))

	executor := NewFilterNodeExecutor(NewQueryBuilder(), mockWorkspaceRepo)

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:   "filter1",
			Type: domain.NodeTypeFilter,
			Config: map[string]interface{}{
				"continue_node_id": "continue_node",
				"exit_node_id":     "exit_node",
				"conditions":       buildSimpleConditionMap(),
			},
		},
		ContactData: &domain.Contact{Email: "other@example.com"},
	}

	result, err := executor.Execute(context.Background(), params)
	require.NoError(t, err)
	require.NotNil(t, result)

	assert.Equal(t, "exit_node", *result.NextNodeID)
	assert.Equal(t, false, result.Output["filter_passed"])
	assert.Equal(t, domain.ContactAutomationStatusActive, result.Status)
}

func TestFilterNodeExecutor_Execute_DBConnectionError(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockWorkspaceRepo.EXPECT().
		GetConnection(gomock.Any(), "ws1").
		Return(nil, errors.New("database connection error"))

	executor := NewFilterNodeExecutor(NewQueryBuilder(), mockWorkspaceRepo)

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:   "filter1",
			Type: domain.NodeTypeFilter,
			Config: map[string]interface{}{
				"continue_node_id": "continue_node",
				"exit_node_id":     "exit_node",
				"conditions":       buildSimpleConditionMap(),
			},
		},
		ContactData: &domain.Contact{Email: "test@example.com"},
	}

	result, err := executor.Execute(context.Background(), params)
	assert.Error(t, err)
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "failed to get db connection")
}

func TestFilterNodeExecutor_Execute_QueryError(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockWorkspaceRepo.EXPECT().
		GetConnection(gomock.Any(), "ws1").
		Return(db, nil)

	// Query fails
	mock.ExpectQuery("SELECT EXISTS").
		WillReturnError(sql.ErrConnDone)

	executor := NewFilterNodeExecutor(NewQueryBuilder(), mockWorkspaceRepo)

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:   "filter1",
			Type: domain.NodeTypeFilter,
			Config: map[string]interface{}{
				"continue_node_id": "continue_node",
				"exit_node_id":     "exit_node",
				"conditions":       buildSimpleConditionMap(),
			},
		},
		ContactData: &domain.Contact{Email: "test@example.com"},
	}

	result, err := executor.Execute(context.Background(), params)
	assert.Error(t, err)
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "failed to evaluate filter")
}

func TestFilterNodeExecutor_NodeType(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	executor := NewFilterNodeExecutor(NewQueryBuilder(), mockWorkspaceRepo)
	assert.Equal(t, domain.NodeTypeFilter, executor.NodeType())
}

func TestAddToListNodeExecutor_Execute_Success(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockContactListRepo := mocks.NewMockContactListRepository(ctrl)
	mockContactListRepo.EXPECT().
		AddContactToList(gomock.Any(), "ws1", gomock.Any()).
		Return(nil)
	mockContactListRepo.EXPECT().
		GetContactListIncludingRemoved(gomock.Any(), "ws1", testContactIDFor("test@example.com"), "list123").
		Return(&domain.ContactList{Status: domain.ContactListStatusActive}, nil)

	executor := NewAddToListNodeExecutor(mockContactListRepo)

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:         "add_to_list1",
			Type:       domain.NodeTypeAddToList,
			NextNodeID: strPtr("next_node"),
			Config: map[string]interface{}{
				"list_id": "list123",
				"status":  "active",
			},
		},
		Contact: &domain.ContactAutomation{
			ID:           "ca1",
			ContactID:    testContactIDFor("test@example.com"),
			ContactEmail: "test@example.com",
		},
	}

	result, err := executor.Execute(context.Background(), params)
	require.NoError(t, err)
	require.NotNil(t, result)

	assert.Equal(t, "next_node", *result.NextNodeID)
	assert.Equal(t, domain.ContactAutomationStatusActive, result.Status)
	assert.Equal(t, "add_to_list", result.Output["node_type"])
	assert.Equal(t, "list123", result.Output["list_id"])
	assert.Equal(t, "active", result.Output["status"])
	assert.NotContains(t, result.Output, "error")
}

// An automation never re-subscribes a contact who opted out. The repository keeps the
// row, and the node's output says so instead of reporting the status it asked for; a failed
// read-back leaves the output as asked, since the write itself succeeded.
func TestAddToListNodeExecutor_Execute_OptedOutContactIsLeftAlone(t *testing.T) {
	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{ID: "add_to_list1", Type: domain.NodeTypeAddToList, NextNodeID: strPtr("next_node"),
			Config: map[string]interface{}{"list_id": "list123", "status": "active"}},
		Contact: &domain.ContactAutomation{ID: "ca1", ContactID: testContactIDFor("test@example.com"), ContactEmail: "test@example.com"},
	}
	for _, stored := range []domain.ContactListStatus{
		domain.ContactListStatusUnsubscribed, domain.ContactListStatusBounced, domain.ContactListStatusComplained,
	} {
		t.Run(string(stored), func(t *testing.T) {
			ctrl := gomock.NewController(t)
			repo := mocks.NewMockContactListRepository(ctrl)
			repo.EXPECT().AddContactToList(gomock.Any(), "ws1", gomock.Any()).Return(nil)
			repo.EXPECT().GetContactListIncludingRemoved(gomock.Any(), "ws1", testContactIDFor("test@example.com"), "list123").
				Return(&domain.ContactList{Status: stored}, nil)
			repo.EXPECT().ResubscribeContactToList(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)

			result, err := NewAddToListNodeExecutor(repo).Execute(context.Background(), params)
			require.NoError(t, err)
			assert.Equal(t, "next_node", *result.NextNodeID)
			assert.Equal(t, string(stored), result.Output["status"])
			assert.Equal(t, "opted_out", result.Output["skipped"])
		})
	}

	t.Run("a failed read-back keeps the step successful", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		repo := mocks.NewMockContactListRepository(ctrl)
		repo.EXPECT().AddContactToList(gomock.Any(), "ws1", gomock.Any()).Return(nil)
		repo.EXPECT().GetContactListIncludingRemoved(gomock.Any(), "ws1", testContactIDFor("test@example.com"), "list123").
			Return(nil, errors.New("connection reset"))

		result, err := NewAddToListNodeExecutor(repo).Execute(context.Background(), params)
		require.NoError(t, err)
		assert.Equal(t, "active", result.Output["status"])
		assert.NotContains(t, result.Output, "skipped")
	})
}

func TestAddToListNodeExecutor_Execute_RepositoryError(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockContactListRepo := mocks.NewMockContactListRepository(ctrl)
	// Adding a contact already in the list is an upsert, not an error: an error here is a write
	// that did not happen, and the step must fail so the journey retries it.
	mockContactListRepo.EXPECT().
		AddContactToList(gomock.Any(), "ws1", gomock.Any()).
		Return(errors.New("connection reset"))

	executor := NewAddToListNodeExecutor(mockContactListRepo)

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:         "add_to_list1",
			Type:       domain.NodeTypeAddToList,
			NextNodeID: strPtr("next_node"),
			Config: map[string]interface{}{
				"list_id": "list123",
				"status":  "active",
			},
		},
		Contact: &domain.ContactAutomation{
			ID:           "ca1",
			ContactID:    testContactIDFor("test@example.com"),
			ContactEmail: "test@example.com",
		},
	}

	result, err := executor.Execute(context.Background(), params)
	require.Error(t, err)
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "connection reset")
}

func TestAddToListNodeExecutor_Execute_InvalidConfig(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockContactListRepo := mocks.NewMockContactListRepository(ctrl)

	executor := NewAddToListNodeExecutor(mockContactListRepo)

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:   "add_to_list1",
			Type: domain.NodeTypeAddToList,
			Config: map[string]interface{}{
				// Missing list_id
				"status": "active",
			},
		},
		Contact: &domain.ContactAutomation{
			ID:           "ca1",
			ContactID:    testContactIDFor("test@example.com"),
			ContactEmail: "test@example.com",
		},
	}

	result, err := executor.Execute(context.Background(), params)
	assert.Error(t, err)
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "invalid add-to-list node config")
}

func TestAddToListNodeExecutor_NodeType(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockContactListRepo := mocks.NewMockContactListRepository(ctrl)
	executor := NewAddToListNodeExecutor(mockContactListRepo)
	assert.Equal(t, domain.NodeTypeAddToList, executor.NodeType())
}

func TestRemoveFromListNodeExecutor_Execute_Success(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockContactListRepo := mocks.NewMockContactListRepository(ctrl)
	mockContactListRepo.EXPECT().
		RemoveContactFromList(gomock.Any(), "ws1", testContactIDFor("test@example.com"), "list123").
		Return(nil)

	executor := NewRemoveFromListNodeExecutor(mockContactListRepo)

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:         "remove_from_list1",
			Type:       domain.NodeTypeRemoveFromList,
			NextNodeID: strPtr("next_node"),
			Config: map[string]interface{}{
				"list_id": "list123",
			},
		},
		Contact: &domain.ContactAutomation{
			ID:           "ca1",
			ContactID:    testContactIDFor("test@example.com"),
			ContactEmail: "test@example.com",
		},
	}

	result, err := executor.Execute(context.Background(), params)
	require.NoError(t, err)
	require.NotNil(t, result)

	assert.Equal(t, "next_node", *result.NextNodeID)
	assert.Equal(t, domain.ContactAutomationStatusActive, result.Status)
	assert.Equal(t, "remove_from_list", result.Output["node_type"])
	assert.Equal(t, "list123", result.Output["list_id"])
	assert.NotContains(t, result.Output, "error")
}

func TestRemoveFromListNodeExecutor_Execute_NotInList(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockContactListRepo := mocks.NewMockContactListRepository(ctrl)
	// A contact with no row for the list is already where the step wants it: success.
	mockContactListRepo.EXPECT().
		RemoveContactFromList(gomock.Any(), "ws1", testContactIDFor("test@example.com"), "list123").
		Return(&domain.ErrContactListNotFound{Message: "contact list not found"})

	executor := NewRemoveFromListNodeExecutor(mockContactListRepo)

	result, err := executor.Execute(context.Background(), removeFromListParams())
	require.NoError(t, err)
	require.NotNil(t, result)

	assert.Equal(t, "next_node", *result.NextNodeID)
	assert.Equal(t, domain.ContactAutomationStatusActive, result.Status)
	assert.Equal(t, "list123", result.Output["list_id"])
	assert.Equal(t, true, result.Output["not_in_list"])
	assert.NotContains(t, result.Output, "error")
}

func TestRemoveFromListNodeExecutor_Execute_RepositoryError(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockContactListRepo := mocks.NewMockContactListRepository(ctrl)
	mockContactListRepo.EXPECT().
		RemoveContactFromList(gomock.Any(), "ws1", testContactIDFor("test@example.com"), "list123").
		Return(errors.New("connection reset"))

	executor := NewRemoveFromListNodeExecutor(mockContactListRepo)

	result, err := executor.Execute(context.Background(), removeFromListParams())
	require.Error(t, err)
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "connection reset")
}

func removeFromListParams() NodeExecutionParams {
	return NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:         "remove_from_list1",
			Type:       domain.NodeTypeRemoveFromList,
			NextNodeID: strPtr("next_node"),
			Config: map[string]interface{}{
				"list_id": "list123",
			},
		},
		Contact: &domain.ContactAutomation{
			ID:           "ca1",
			ContactID:    testContactIDFor("test@example.com"),
			ContactEmail: "test@example.com",
		},
	}
}

func TestRemoveFromListNodeExecutor_Execute_InvalidConfig(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockContactListRepo := mocks.NewMockContactListRepository(ctrl)

	executor := NewRemoveFromListNodeExecutor(mockContactListRepo)

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:     "remove_from_list1",
			Type:   domain.NodeTypeRemoveFromList,
			Config: map[string]interface{}{
				// Missing list_id
			},
		},
		Contact: &domain.ContactAutomation{
			ID:           "ca1",
			ContactID:    testContactIDFor("test@example.com"),
			ContactEmail: "test@example.com",
		},
	}

	result, err := executor.Execute(context.Background(), params)
	assert.Error(t, err)
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "invalid remove-from-list node config")
}

func TestRemoveFromListNodeExecutor_NodeType(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockContactListRepo := mocks.NewMockContactListRepository(ctrl)
	executor := NewRemoveFromListNodeExecutor(mockContactListRepo)
	assert.Equal(t, domain.NodeTypeRemoveFromList, executor.NodeType())
}

// ListStatusBranchNodeExecutor tests

func TestListStatusBranchNodeExecutor_NodeType(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockContactListRepo := mocks.NewMockContactListRepository(ctrl)
	executor := NewListStatusBranchNodeExecutor(mockContactListRepo)
	assert.Equal(t, domain.NodeTypeListStatusBranch, executor.NodeType())
}

func TestParseListStatusBranchNodeConfig(t *testing.T) {
	t.Run("valid config", func(t *testing.T) {
		config := map[string]interface{}{
			"list_id":             "list123",
			"not_in_list_node_id": "node1",
			"active_node_id":      "node2",
			"non_active_node_id":  "node3",
		}

		c, err := parseListStatusBranchNodeConfig(config)
		require.NoError(t, err)
		assert.Equal(t, "list123", c.ListID)
		assert.Equal(t, "node1", c.NotInListNodeID)
		assert.Equal(t, "node2", c.ActiveNodeID)
		assert.Equal(t, "node3", c.NonActiveNodeID)
	})

	t.Run("missing list_id", func(t *testing.T) {
		config := map[string]interface{}{
			"not_in_list_node_id": "node1",
		}

		_, err := parseListStatusBranchNodeConfig(config)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "list_id is required")
	})

	t.Run("no branch targets", func(t *testing.T) {
		config := map[string]interface{}{
			"list_id": "list123",
		}

		_, err := parseListStatusBranchNodeConfig(config)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "at least one branch must have a target node")
	})
}

func TestListStatusBranchNodeExecutor_Execute_NotInList(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockContactListRepo := mocks.NewMockContactListRepository(ctrl)
	mockContactListRepo.EXPECT().
		GetContactListByIDs(gomock.Any(), "ws1", testContactIDFor("test@example.com"), "list123").
		Return(nil, &domain.ErrContactListNotFound{Message: "not found"})

	executor := NewListStatusBranchNodeExecutor(mockContactListRepo)

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:   "list_status_branch1",
			Type: domain.NodeTypeListStatusBranch,
			Config: map[string]interface{}{
				"list_id":             "list123",
				"not_in_list_node_id": "node_not_in_list",
				"active_node_id":      "node_active",
				"non_active_node_id":  "node_non_active",
			},
		},
		Contact: &domain.ContactAutomation{
			ID:           "ca1",
			ContactID:    testContactIDFor("test@example.com"),
			ContactEmail: "test@example.com",
		},
	}

	result, err := executor.Execute(context.Background(), params)
	require.NoError(t, err)
	require.NotNil(t, result)

	assert.Equal(t, "node_not_in_list", *result.NextNodeID)
	assert.Equal(t, domain.ContactAutomationStatusActive, result.Status)
	assert.Equal(t, "list_status_branch", result.Output["node_type"])
	assert.Equal(t, "list123", result.Output["list_id"])
	assert.Equal(t, "not_in_list", result.Output["branch_taken"])
	assert.Equal(t, "not_found", result.Output["contact_status"])
}

func TestListStatusBranchNodeExecutor_Execute_ActiveStatus(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockContactListRepo := mocks.NewMockContactListRepository(ctrl)
	mockContactListRepo.EXPECT().
		GetContactListByIDs(gomock.Any(), "ws1", testContactIDFor("test@example.com"), "list123").
		Return(&domain.ContactList{
			Email:  "test@example.com",
			ListID: "list123",
			Status: domain.ContactListStatusActive,
		}, nil)

	executor := NewListStatusBranchNodeExecutor(mockContactListRepo)

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:   "list_status_branch1",
			Type: domain.NodeTypeListStatusBranch,
			Config: map[string]interface{}{
				"list_id":             "list123",
				"not_in_list_node_id": "node_not_in_list",
				"active_node_id":      "node_active",
				"non_active_node_id":  "node_non_active",
			},
		},
		Contact: &domain.ContactAutomation{
			ID:           "ca1",
			ContactID:    testContactIDFor("test@example.com"),
			ContactEmail: "test@example.com",
		},
	}

	result, err := executor.Execute(context.Background(), params)
	require.NoError(t, err)
	require.NotNil(t, result)

	assert.Equal(t, "node_active", *result.NextNodeID)
	assert.Equal(t, domain.ContactAutomationStatusActive, result.Status)
	assert.Equal(t, "active", result.Output["branch_taken"])
	assert.Equal(t, "active", result.Output["contact_status"])
}

func TestListStatusBranchNodeExecutor_Execute_NonActiveStatuses(t *testing.T) {
	nonActiveStatuses := []domain.ContactListStatus{
		domain.ContactListStatusPending,
		domain.ContactListStatusUnsubscribed,
		domain.ContactListStatusBounced,
		domain.ContactListStatusComplained,
	}

	for _, status := range nonActiveStatuses {
		t.Run(string(status), func(t *testing.T) {
			ctrl := gomock.NewController(t)
			defer ctrl.Finish()

			mockContactListRepo := mocks.NewMockContactListRepository(ctrl)
			mockContactListRepo.EXPECT().
				GetContactListByIDs(gomock.Any(), "ws1", testContactIDFor("test@example.com"), "list123").
				Return(&domain.ContactList{
					Email:  "test@example.com",
					ListID: "list123",
					Status: status,
				}, nil)

			executor := NewListStatusBranchNodeExecutor(mockContactListRepo)

			params := NodeExecutionParams{
				WorkspaceID: "ws1",
				Node: &domain.AutomationNode{
					ID:   "list_status_branch1",
					Type: domain.NodeTypeListStatusBranch,
					Config: map[string]interface{}{
						"list_id":             "list123",
						"not_in_list_node_id": "node_not_in_list",
						"active_node_id":      "node_active",
						"non_active_node_id":  "node_non_active",
					},
				},
				Contact: &domain.ContactAutomation{
					ID:           "ca1",
					ContactID:    testContactIDFor("test@example.com"),
					ContactEmail: "test@example.com",
				},
			}

			result, err := executor.Execute(context.Background(), params)
			require.NoError(t, err)
			require.NotNil(t, result)

			assert.Equal(t, "node_non_active", *result.NextNodeID)
			assert.Equal(t, domain.ContactAutomationStatusActive, result.Status)
			assert.Equal(t, "non_active", result.Output["branch_taken"])
			assert.Equal(t, string(status), result.Output["contact_status"])
		})
	}
}

func TestListStatusBranchNodeExecutor_Execute_RepositoryError(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockContactListRepo := mocks.NewMockContactListRepository(ctrl)
	mockContactListRepo.EXPECT().
		GetContactListByIDs(gomock.Any(), "ws1", testContactIDFor("test@example.com"), "list123").
		Return(nil, errors.New("database connection error"))

	executor := NewListStatusBranchNodeExecutor(mockContactListRepo)

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:   "list_status_branch1",
			Type: domain.NodeTypeListStatusBranch,
			Config: map[string]interface{}{
				"list_id":             "list123",
				"not_in_list_node_id": "node_not_in_list",
				"active_node_id":      "node_active",
				"non_active_node_id":  "node_non_active",
			},
		},
		Contact: &domain.ContactAutomation{
			ID:           "ca1",
			ContactID:    testContactIDFor("test@example.com"),
			ContactEmail: "test@example.com",
		},
	}

	result, err := executor.Execute(context.Background(), params)
	assert.Error(t, err)
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "failed to check contact list status")
}

func TestListStatusBranchNodeExecutor_Execute_InvalidConfig(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockContactListRepo := mocks.NewMockContactListRepository(ctrl)

	executor := NewListStatusBranchNodeExecutor(mockContactListRepo)

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:     "list_status_branch1",
			Type:   domain.NodeTypeListStatusBranch,
			Config: map[string]interface{}{
				// Missing list_id
			},
		},
		Contact: &domain.ContactAutomation{
			ID:           "ca1",
			ContactID:    testContactIDFor("test@example.com"),
			ContactEmail: "test@example.com",
		},
	}

	result, err := executor.Execute(context.Background(), params)
	assert.Error(t, err)
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "invalid list_status_branch node config")
}

func TestListStatusBranchNodeExecutor_Execute_EmptyBranchCompletes(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockContactListRepo := mocks.NewMockContactListRepository(ctrl)
	mockContactListRepo.EXPECT().
		GetContactListByIDs(gomock.Any(), "ws1", testContactIDFor("test@example.com"), "list123").
		Return(nil, &domain.ErrContactListNotFound{Message: "not found"})

	executor := NewListStatusBranchNodeExecutor(mockContactListRepo)

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:   "list_status_branch1",
			Type: domain.NodeTypeListStatusBranch,
			Config: map[string]interface{}{
				"list_id":             "list123",
				"not_in_list_node_id": "", // Empty - should complete
				"active_node_id":      "node_active",
				"non_active_node_id":  "node_non_active",
			},
		},
		Contact: &domain.ContactAutomation{
			ID:           "ca1",
			ContactID:    testContactIDFor("test@example.com"),
			ContactEmail: "test@example.com",
		},
	}

	result, err := executor.Execute(context.Background(), params)
	require.NoError(t, err)
	require.NotNil(t, result)

	assert.Nil(t, result.NextNodeID)
	assert.Equal(t, domain.ContactAutomationStatusCompleted, result.Status)
	assert.Equal(t, "not_in_list", result.Output["branch_taken"])
}

// ABTestNodeExecutor tests

func TestABTestNodeExecutor_NodeType(t *testing.T) {
	executor := NewABTestNodeExecutor()
	assert.Equal(t, domain.NodeTypeABTest, executor.NodeType())
}

func TestParseABTestNodeConfig(t *testing.T) {
	t.Run("valid config", func(t *testing.T) {
		config := map[string]interface{}{
			"variants": []map[string]interface{}{
				{
					"id":           "A",
					"name":         "Control",
					"weight":       50,
					"next_node_id": "node_a",
				},
				{
					"id":           "B",
					"name":         "Variant B",
					"weight":       50,
					"next_node_id": "node_b",
				},
			},
		}

		c, err := parseABTestNodeConfig(config)
		require.NoError(t, err)
		assert.Len(t, c.Variants, 2)
		assert.Equal(t, "A", c.Variants[0].ID)
		assert.Equal(t, "Control", c.Variants[0].Name)
		assert.Equal(t, 50, c.Variants[0].Weight)
		assert.Equal(t, "node_a", c.Variants[0].NextNodeID)
	})

	t.Run("invalid config - less than 2 variants", func(t *testing.T) {
		config := map[string]interface{}{
			"variants": []map[string]interface{}{
				{
					"id":           "A",
					"name":         "Control",
					"weight":       100,
					"next_node_id": "node_a",
				},
			},
		}

		_, err := parseABTestNodeConfig(config)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "at least 2 variants are required")
	})

	t.Run("invalid config - weights don't sum to 100", func(t *testing.T) {
		config := map[string]interface{}{
			"variants": []map[string]interface{}{
				{
					"id":           "A",
					"name":         "Control",
					"weight":       40,
					"next_node_id": "node_a",
				},
				{
					"id":           "B",
					"name":         "Variant B",
					"weight":       40,
					"next_node_id": "node_b",
				},
			},
		}

		_, err := parseABTestNodeConfig(config)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "weights must sum to 100")
	})
}

func TestABTestNodeExecutor_Execute_DeterministicAssignment(t *testing.T) {
	executor := NewABTestNodeExecutor()

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:   "ab_test_node",
			Type: domain.NodeTypeABTest,
			Config: map[string]interface{}{
				"variants": []map[string]interface{}{
					{
						"id":           "A",
						"name":         "Control",
						"weight":       50,
						"next_node_id": "node_a",
					},
					{
						"id":           "B",
						"name":         "Variant B",
						"weight":       50,
						"next_node_id": "node_b",
					},
				},
			},
		},
		Contact: &domain.ContactAutomation{
			ID:           "ca1",
			ContactID:    testContactIDFor("test@example.com"),
			ContactEmail: "test@example.com",
		},
	}

	// Execute multiple times - should always get the same result
	result1, err := executor.Execute(context.Background(), params)
	require.NoError(t, err)
	require.NotNil(t, result1)

	result2, err := executor.Execute(context.Background(), params)
	require.NoError(t, err)
	require.NotNil(t, result2)

	// Same email + same nodeID should always give same variant
	assert.Equal(t, *result1.NextNodeID, *result2.NextNodeID)
	assert.Equal(t, result1.Output["variant_id"], result2.Output["variant_id"])
}

func TestABTestNodeExecutor_Execute_DifferentEmails(t *testing.T) {
	executor := NewABTestNodeExecutor()

	// Track distribution for statistical verification
	variantCounts := make(map[string]int)
	totalEmails := 1000

	for i := 0; i < totalEmails; i++ {
		params := NodeExecutionParams{
			WorkspaceID: "ws1",
			Node: &domain.AutomationNode{
				ID:   "ab_test_node",
				Type: domain.NodeTypeABTest,
				Config: map[string]interface{}{
					"variants": []map[string]interface{}{
						{
							"id":           "A",
							"name":         "Control",
							"weight":       90,
							"next_node_id": "node_a",
						},
						{
							"id":           "B",
							"name":         "Variant B",
							"weight":       10,
							"next_node_id": "node_b",
						},
					},
				},
			},
			Contact: &domain.ContactAutomation{
				ID:           "ca1",
				ContactID:    testContactIDFor(fmt.Sprintf("user%d@example.com", i)),
				ContactEmail: fmt.Sprintf("user%d@example.com", i),
			},
		}

		result, err := executor.Execute(context.Background(), params)
		require.NoError(t, err)
		variantCounts[result.Output["variant_id"].(string)]++
	}

	// With 90/10 split, expect A to have significantly more than B
	// Allow for some variance (A should be 75-98% approximately)
	aPercent := float64(variantCounts["A"]) / float64(totalEmails) * 100
	assert.Greater(t, aPercent, 75.0, "Variant A should have more than 75% of contacts")
	assert.Less(t, aPercent, 98.0, "Variant A should have less than 98% of contacts")
}

func TestABTestNodeExecutor_Execute_OutputContainsVariantInfo(t *testing.T) {
	executor := NewABTestNodeExecutor()

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:   "ab_test_node",
			Type: domain.NodeTypeABTest,
			Config: map[string]interface{}{
				"variants": []map[string]interface{}{
					{
						"id":           "A",
						"name":         "Control",
						"weight":       50,
						"next_node_id": "node_a",
					},
					{
						"id":           "B",
						"name":         "Variant B",
						"weight":       50,
						"next_node_id": "node_b",
					},
				},
			},
		},
		Contact: &domain.ContactAutomation{
			ID:           "ca1",
			ContactID:    testContactIDFor("test@example.com"),
			ContactEmail: "test@example.com",
		},
	}

	result, err := executor.Execute(context.Background(), params)
	require.NoError(t, err)
	require.NotNil(t, result)

	// Verify output structure
	assert.Equal(t, "ab_test", result.Output["node_type"])
	assert.NotEmpty(t, result.Output["variant_id"])
	assert.NotEmpty(t, result.Output["variant_name"])
	assert.Equal(t, domain.ContactAutomationStatusActive, result.Status)
	assert.NotNil(t, result.NextNodeID)
}

func TestABTestNodeExecutor_Execute_InvalidConfig(t *testing.T) {
	executor := NewABTestNodeExecutor()

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:     "ab_test_node",
			Type:   domain.NodeTypeABTest,
			Config: map[string]interface{}{}, // Missing variants
		},
		Contact: &domain.ContactAutomation{
			ID:           "ca1",
			ContactID:    testContactIDFor("test@example.com"),
			ContactEmail: "test@example.com",
		},
	}

	result, err := executor.Execute(context.Background(), params)
	assert.Error(t, err)
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "invalid ab_test node config")
}

func TestABTestNodeExecutor_Execute_DifferentNodeID(t *testing.T) {
	executor := NewABTestNodeExecutor()

	// Same email but different node IDs may give different variants
	// (depending on hash distribution)
	params1 := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:   "ab_test_node_1",
			Type: domain.NodeTypeABTest,
			Config: map[string]interface{}{
				"variants": []map[string]interface{}{
					{
						"id":           "A",
						"name":         "Control",
						"weight":       50,
						"next_node_id": "node_a",
					},
					{
						"id":           "B",
						"name":         "Variant B",
						"weight":       50,
						"next_node_id": "node_b",
					},
				},
			},
		},
		Contact: &domain.ContactAutomation{
			ID:           "ca1",
			ContactID:    testContactIDFor("test@example.com"),
			ContactEmail: "test@example.com",
		},
	}

	params2 := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:   "ab_test_node_2", // Different node ID
			Type: domain.NodeTypeABTest,
			Config: map[string]interface{}{
				"variants": []map[string]interface{}{
					{
						"id":           "A",
						"name":         "Control",
						"weight":       50,
						"next_node_id": "node_a",
					},
					{
						"id":           "B",
						"name":         "Variant B",
						"weight":       50,
						"next_node_id": "node_b",
					},
				},
			},
		},
		Contact: &domain.ContactAutomation{
			ID:           "ca1",
			ContactID:    testContactIDFor("test@example.com"),
			ContactEmail: "test@example.com",
		},
	}

	result1, err := executor.Execute(context.Background(), params1)
	require.NoError(t, err)
	require.NotNil(t, result1)

	result2, err := executor.Execute(context.Background(), params2)
	require.NoError(t, err)
	require.NotNil(t, result2)

	// Both should complete successfully - we're not asserting they're different
	// just that different node IDs produce valid results
	assert.NotNil(t, result1.NextNodeID)
	assert.NotNil(t, result2.NextNodeID)
}

// WebhookNodeExecutor tests

// permissiveWebhookClient is what WEBHOOK_DELIVERY_ALLOW_PRIVATE_HOSTS builds: no
// address guard, so the executor can reach an httptest server on 127.0.0.1. The
// tests that need the production guard construct safehttpclient.New() themselves.
func permissiveWebhookClient() *http.Client {
	return &http.Client{Timeout: 5 * time.Second}
}

func TestWebhookNodeExecutor_NodeType(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockLogger := setupMockLoggerForNodeExecutor(ctrl)
	executor := NewWebhookNodeExecutor(mockLogger, permissiveWebhookClient())
	assert.Equal(t, domain.NodeTypeWebhook, executor.NodeType())
}

func TestParseWebhookNodeConfig(t *testing.T) {
	t.Run("valid config with URL only", func(t *testing.T) {
		config := map[string]interface{}{
			"url": "https://example.com/webhook",
		}

		c, err := parseWebhookNodeConfig(config)
		require.NoError(t, err)
		assert.Equal(t, "https://example.com/webhook", c.URL)
		assert.Nil(t, c.Secret)
	})

	t.Run("valid config with URL and secret", func(t *testing.T) {
		config := map[string]interface{}{
			"url":    "https://example.com/webhook",
			"secret": "my-secret-token",
		}

		c, err := parseWebhookNodeConfig(config)
		require.NoError(t, err)
		assert.Equal(t, "https://example.com/webhook", c.URL)
		require.NotNil(t, c.Secret)
		assert.Equal(t, "my-secret-token", *c.Secret)
	})

	t.Run("invalid config - missing URL", func(t *testing.T) {
		config := map[string]interface{}{
			"secret": "my-secret",
		}

		_, err := parseWebhookNodeConfig(config)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "url is required")
	})

	t.Run("invalid config - invalid URL scheme", func(t *testing.T) {
		config := map[string]interface{}{
			"url": "ftp://example.com/webhook",
		}

		_, err := parseWebhookNodeConfig(config)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "url must start with http")
	})
}

func TestBuildWebhookPayload(t *testing.T) {
	t.Run("builds payload with contact and automation", func(t *testing.T) {
		firstName := &domain.NullableString{String: "John", IsNull: false}
		contact := &domain.Contact{
			ID:        testContactIDFor("john@example.com"),
			Email:     "john@example.com",
			FirstName: firstName,
		}

		automation := &domain.Automation{
			ID:   "auto123",
			Name: "Test Automation",
		}

		payload := buildWebhookPayload(contact, automation, "node123")

		assert.Equal(t, testContactIDFor("john@example.com"), payload["contact_id"])
		assert.Equal(t, "john@example.com", payload["email"])
		assert.Equal(t, "auto123", payload["automation_id"])
		assert.Equal(t, "Test Automation", payload["automation_name"])
		assert.Equal(t, "node123", payload["node_id"])
		assert.NotEmpty(t, payload["timestamp"])
		assert.NotNil(t, payload["contact"])
	})

	t.Run("handles nil contact", func(t *testing.T) {
		automation := &domain.Automation{
			ID:   "auto123",
			Name: "Test Automation",
		}

		payload := buildWebhookPayload(nil, automation, "node123")

		assert.NotContains(t, payload, "contact_id")
		assert.NotContains(t, payload, "email")
		assert.NotContains(t, payload, "contact")
		assert.Equal(t, "auto123", payload["automation_id"])
	})

	t.Run("handles nil automation", func(t *testing.T) {
		contact := &domain.Contact{
			Email: "john@example.com",
		}

		payload := buildWebhookPayload(contact, nil, "node123")

		assert.Equal(t, "john@example.com", payload["email"])
		assert.NotContains(t, payload, "automation_id")
	})
}

func TestWebhookNodeExecutor_Execute_Success(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockLogger := setupMockLoggerForNodeExecutor(ctrl)

	// Create test server
	responseData := map[string]interface{}{
		"success": true,
		"id":      "webhook_123",
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "POST", r.Method)
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(responseData)
	}))
	defer server.Close()

	executor := NewWebhookNodeExecutor(mockLogger, permissiveWebhookClient())

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:         "webhook_node1",
			Type:       domain.NodeTypeWebhook,
			NextNodeID: strPtr("next_node"),
			Config: map[string]interface{}{
				"url": server.URL,
			},
		},
		Contact: &domain.ContactAutomation{
			ID:           "ca1",
			ContactID:    testContactIDFor("test@example.com"),
			ContactEmail: "test@example.com",
		},
		ContactData: &domain.Contact{
			Email: "test@example.com",
		},
		Automation: &domain.Automation{
			ID:   "auto1",
			Name: "Test Automation",
		},
	}

	result, err := executor.Execute(context.Background(), params)
	require.NoError(t, err)
	require.NotNil(t, result)

	assert.Equal(t, "next_node", *result.NextNodeID)
	assert.Equal(t, domain.ContactAutomationStatusActive, result.Status)
	assert.Equal(t, "webhook", result.Output["node_type"])
	assert.Equal(t, server.URL, result.Output["url"])
	assert.Equal(t, 200, result.Output["status_code"])
	assert.NotNil(t, result.Output["response"])
}

func TestWebhookNodeExecutor_Execute_WithSecret(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockLogger := setupMockLoggerForNodeExecutor(ctrl)

	// Create test server that verifies the Authorization header
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer my-secret-token", r.Header.Get("Authorization"))

		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"ok": true}`))
	}))
	defer server.Close()

	executor := NewWebhookNodeExecutor(mockLogger, permissiveWebhookClient())

	secret := "my-secret-token"
	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:         "webhook_node1",
			Type:       domain.NodeTypeWebhook,
			NextNodeID: strPtr("next_node"),
			Config: map[string]interface{}{
				"url":    server.URL,
				"secret": secret,
			},
		},
		Contact: &domain.ContactAutomation{
			ID:           "ca1",
			ContactID:    testContactIDFor("test@example.com"),
			ContactEmail: "test@example.com",
		},
		ContactData: &domain.Contact{
			Email: "test@example.com",
		},
		Automation: &domain.Automation{
			ID:   "auto1",
			Name: "Test Automation",
		},
	}

	result, err := executor.Execute(context.Background(), params)
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, 200, result.Output["status_code"])
}

func TestWebhookNodeExecutor_Execute_4xxError(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockLogger := setupMockLoggerForNodeExecutor(ctrl)

	// Create test server that returns 400
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"error": "bad request"}`))
	}))
	defer server.Close()

	executor := NewWebhookNodeExecutor(mockLogger, permissiveWebhookClient())

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:   "webhook_node1",
			Type: domain.NodeTypeWebhook,
			Config: map[string]interface{}{
				"url": server.URL,
			},
		},
		Contact: &domain.ContactAutomation{
			ID:           "ca1",
			ContactID:    testContactIDFor("test@example.com"),
			ContactEmail: "test@example.com",
		},
		ContactData: &domain.Contact{
			Email: "test@example.com",
		},
		Automation: &domain.Automation{
			ID:   "auto1",
			Name: "Test Automation",
		},
	}

	result, err := executor.Execute(context.Background(), params)
	assert.Error(t, err)
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "webhook returned client error")
	assert.Contains(t, err.Error(), "400")
}

func TestWebhookNodeExecutor_Execute_5xxError(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockLogger := setupMockLoggerForNodeExecutor(ctrl)

	// Create test server that returns 500
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(`{"error": "internal server error"}`))
	}))
	defer server.Close()

	executor := NewWebhookNodeExecutor(mockLogger, permissiveWebhookClient())

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:   "webhook_node1",
			Type: domain.NodeTypeWebhook,
			Config: map[string]interface{}{
				"url": server.URL,
			},
		},
		Contact: &domain.ContactAutomation{
			ID:           "ca1",
			ContactID:    testContactIDFor("test@example.com"),
			ContactEmail: "test@example.com",
		},
		ContactData: &domain.Contact{
			Email: "test@example.com",
		},
		Automation: &domain.Automation{
			ID:   "auto1",
			Name: "Test Automation",
		},
	}

	result, err := executor.Execute(context.Background(), params)
	assert.Error(t, err)
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "webhook returned server error")
	assert.Contains(t, err.Error(), "500")
}

func TestWebhookNodeExecutor_Execute_NonJSONResponse(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockLogger := setupMockLoggerForNodeExecutor(ctrl)

	// Create test server that returns plain text
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("OK - webhook received"))
	}))
	defer server.Close()

	executor := NewWebhookNodeExecutor(mockLogger, permissiveWebhookClient())

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:         "webhook_node1",
			Type:       domain.NodeTypeWebhook,
			NextNodeID: strPtr("next_node"),
			Config: map[string]interface{}{
				"url": server.URL,
			},
		},
		Contact: &domain.ContactAutomation{
			ID:           "ca1",
			ContactID:    testContactIDFor("test@example.com"),
			ContactEmail: "test@example.com",
		},
		ContactData: &domain.Contact{
			Email: "test@example.com",
		},
		Automation: &domain.Automation{
			ID:   "auto1",
			Name: "Test Automation",
		},
	}

	result, err := executor.Execute(context.Background(), params)
	require.NoError(t, err)
	require.NotNil(t, result)

	// Response should be stored as raw string
	response := result.Output["response"].(map[string]interface{})
	assert.Equal(t, "OK - webhook received", response["raw"])
}

func TestWebhookNodeExecutor_Execute_InvalidConfig(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockLogger := setupMockLoggerForNodeExecutor(ctrl)
	executor := NewWebhookNodeExecutor(mockLogger, permissiveWebhookClient())

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:     "webhook_node1",
			Type:   domain.NodeTypeWebhook,
			Config: map[string]interface{}{
				// Missing URL
			},
		},
		Contact: &domain.ContactAutomation{
			ID:           "ca1",
			ContactID:    testContactIDFor("test@example.com"),
			ContactEmail: "test@example.com",
		},
		ContactData: &domain.Contact{
			Email: "test@example.com",
		},
		Automation: &domain.Automation{
			ID:   "auto1",
			Name: "Test Automation",
		},
	}

	result, err := executor.Execute(context.Background(), params)
	assert.Error(t, err)
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "invalid webhook node config")
}

func TestWebhookNodeExecutor_Execute_EmptyResponse(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockLogger := setupMockLoggerForNodeExecutor(ctrl)

	// Create test server that returns 204 No Content
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	executor := NewWebhookNodeExecutor(mockLogger, permissiveWebhookClient())

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:         "webhook_node1",
			Type:       domain.NodeTypeWebhook,
			NextNodeID: strPtr("next_node"),
			Config: map[string]interface{}{
				"url": server.URL,
			},
		},
		Contact: &domain.ContactAutomation{
			ID:           "ca1",
			ContactID:    testContactIDFor("test@example.com"),
			ContactEmail: "test@example.com",
		},
		ContactData: &domain.Contact{
			Email: "test@example.com",
		},
		Automation: &domain.Automation{
			ID:   "auto1",
			Name: "Test Automation",
		},
	}

	result, err := executor.Execute(context.Background(), params)
	require.NoError(t, err)
	require.NotNil(t, result)

	assert.Equal(t, 204, result.Output["status_code"])
	// Empty response should result in nil map
	assert.Nil(t, result.Output["response"])
}

// createTestTemplateWithLink builds a template whose body carries a single
// anchor to the given destination — the only thing the identity pass has to
// write onto.
func createTestTemplateWithLink(href string) *domain.Template {
	template := createTestTemplate()
	template.Email.VisualEditorTree = createValidMJMLTree(
		createTestTextBlock("txt1", fmt.Sprintf(`<a href="%s">Shop</a>`, href)),
	)
	return template
}

// automationIdentifyTokenPattern reads the minted credential back out of the
// compiled email. The token is hex, so it survives both URL and HTML-attribute
// encoding of the surrounding query string.
var automationIdentifyTokenPattern = regexp.MustCompile(`nf_id=([0-9a-fA-F]+)`)

// assertNoIdentityOnLink states a negative together with its control: the link
// must be there and must carry no identity. Without the control, "no nf_id in
// this HTML" would hold just as well for HTML that compiled to nothing at all,
// which is the failure mode that would hide a broken send behind a green test.
func assertNoIdentityOnLink(t *testing.T, html string, linkHref string) {
	t.Helper()

	require.Contains(t, html, linkHref, "the compiled body must still carry the link the identity pass declined to write on")
	assert.NotContains(t, html, "nf_id")
}

// enqueueAutomationEmail runs one email node against a workspace carrying the
// given web analytics settings and returns the HTML that was queued for sending.
// The automation path compiles in-process, so the queued body is where the
// identity token is observable.
func enqueueAutomationEmail(t *testing.T, webAnalytics *domain.WebAnalyticsSettings, contactEmail string, linkHref string) string {
	t.Helper()

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockEmailQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
	mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockListRepo := mocks.NewMockListRepository(ctrl)
	mockContactListRepo := mocks.NewMockContactListRepository(ctrl)
	mockLogger := setupMockLoggerForNodeExecutor(ctrl)

	executor := NewEmailNodeExecutor(mockEmailQueueRepo, mockTemplateRepo, mockWorkspaceRepo, mockListRepo, mockContactListRepo, "https://api.example.com", mockLogger, nil)

	workspace := createTestWorkspaceWithEmailProvider()
	workspace.Settings.WebAnalytics = webAnalytics
	// Click tracking off keeps the destination URL — and the nf_id written onto
	// it — readable in the HTML instead of encrypted inside a redirect token.
	// A workspace running web analytics with click tracking off is a supported
	// combination, not a test-only one.
	workspace.Settings.EmailTrackingEnabled = false

	mockWorkspaceRepo.EXPECT().
		GetByID(gomock.Any(), "ws1").
		Return(workspace, nil)
	mockTemplateRepo.EXPECT().
		GetTemplateByID(gomock.Any(), "ws1", "tpl123", int64(0)).
		Return(createTestTemplateWithLink(linkHref), nil)

	var queuedHTML string
	mockEmailQueueRepo.EXPECT().
		Enqueue(gomock.Any(), "ws1", gomock.Any()).
		DoAndReturn(func(_ context.Context, _ string, entries []*domain.EmailQueueEntry) error {
			require.Len(t, entries, 1)
			queuedHTML = entries[0].Payload.HTMLContent
			return nil
		})

	params := NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:         "email_node1",
			Type:       domain.NodeTypeEmail,
			NextNodeID: strPtr("next_node"),
			Config: map[string]interface{}{
				"template_id": "tpl123",
			},
		},
		Contact: &domain.ContactAutomation{
			ID:           "ca1",
			ContactID:    testContactIDFor(contactEmail),
			ContactEmail: contactEmail,
		},
		ContactData: &domain.Contact{Email: contactEmail},
		Automation: &domain.Automation{
			ID:   "auto1",
			Name: "Test Automation",
		},
	}

	result, err := executor.Execute(context.Background(), params)
	require.NoError(t, err)
	require.NotNil(t, result)

	return queuedHTML
}

// webhookNodeTestParams is a webhook node with the given config, entered by one
// contact of one automation.
func webhookNodeTestParams(config map[string]interface{}) NodeExecutionParams {
	return NodeExecutionParams{
		WorkspaceID: "ws1",
		Node: &domain.AutomationNode{
			ID:         "webhook_node1",
			Type:       domain.NodeTypeWebhook,
			NextNodeID: strPtr("next_node"),
			Config:     config,
		},
		Contact:     &domain.ContactAutomation{ID: "ca1", ContactID: testContactIDFor("test@example.com"), ContactEmail: "test@example.com"},
		ContactData: &domain.Contact{Email: "test@example.com"},
		Automation:  &domain.Automation{ID: "auto1", Name: "Test Automation"},
	}
}

// recordingTransport answers every request itself, so a test sees exactly what
// the executor sent without anything leaving the process.
type recordingTransport struct {
	requests []*http.Request
}

func (rt *recordingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	rt.requests = append(rt.requests, req)
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"ok":true}`)),
		Request:    req,
	}, nil
}

// publicFirstHop stands in for a public host: it answers the first hop itself
// with a redirect into the private network, and hands every other hop to the
// SSRF-safe transport, which is where the refusal has to happen.
type publicFirstHop struct {
	host     string
	location string
	next     http.RoundTripper
}

func (p *publicFirstHop) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Host == p.host {
		return &http.Response{
			StatusCode: http.StatusFound,
			Header:     http.Header{"Location": {p.location}},
			Body:       io.NopCloser(strings.NewReader("")),
			Request:    req,
		}, nil
	}
	return p.next.RoundTrip(req)
}

func TestWebhookNodeExecutor_Execute_SendsThroughTheInjectedClient(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	transport := &recordingTransport{}
	executor := NewWebhookNodeExecutor(setupMockLoggerForNodeExecutor(ctrl), &http.Client{Transport: transport})

	// .invalid never resolves (RFC 6761): an executor that built its own client
	// instead of using this one fails here on DNS, without reaching any network.
	result, err := executor.Execute(context.Background(), webhookNodeTestParams(map[string]interface{}{
		"url":    "https://receiver.invalid/hook",
		"secret": "s3cret",
	}))
	require.NoError(t, err)
	require.NotNil(t, result)

	require.Len(t, transport.requests, 1)
	sent := transport.requests[0]
	assert.Equal(t, http.MethodPost, sent.Method)
	assert.Equal(t, "https://receiver.invalid/hook", sent.URL.String())
	assert.Equal(t, "Bearer s3cret", sent.Header.Get("Authorization"))
	assert.Equal(t, "application/json", sent.Header.Get("Content-Type"))

	assert.Equal(t, 200, result.Output["status_code"])
	assert.Equal(t, map[string]interface{}{"ok": true}, result.Output["response"])
}

func TestWebhookNodeExecutor_Execute_RefusesAPrivateTarget(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	var hits int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		_, _ = w.Write([]byte(`{"secret":"SHOULD NEVER BE READ"}`))
	}))
	defer server.Close()

	executor := NewWebhookNodeExecutor(setupMockLoggerForNodeExecutor(ctrl), safehttpclient.New())

	result, err := executor.Execute(context.Background(), webhookNodeTestParams(map[string]interface{}{"url": server.URL}))
	require.Error(t, err)
	assert.Nil(t, result)
	assert.ErrorIs(t, err, safehttpclient.ErrPrivateIP)
	assert.Contains(t, err.Error(), server.URL)
	assert.Contains(t, err.Error(), "WEBHOOK_DELIVERY_ALLOW_PRIVATE_HOSTS", "the refusal must say how to opt out")
	assert.Equal(t, int32(0), atomic.LoadInt32(&hits), "a refused target must never be contacted")
}

// The headline attack: a public URL answering 302 with the metadata endpoint.
// The client downgrades the POST to a GET and follows, so the refusal has to
// happen on the redirect hop, and the message must not blame the public URL
// for resolving privately when it was the redirect that did.
func TestWebhookNodeExecutor_Execute_RefusesARedirectIntoThePrivateNetwork(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	var hits int32
	internal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		_, _ = w.Write([]byte(`{"AccessKeyId":"SHOULD NEVER BE READ"}`))
	}))
	defer internal.Close()

	safe := safehttpclient.New()
	client := &http.Client{
		Timeout:       safe.Timeout,
		CheckRedirect: safe.CheckRedirect,
		Transport: &publicFirstHop{
			host:     "public.example",
			location: internal.URL + "/latest/meta-data/iam/security-credentials/",
			next:     safe.Transport,
		},
	}
	executor := NewWebhookNodeExecutor(setupMockLoggerForNodeExecutor(ctrl), client)

	// .example is reserved (RFC 2606): an executor that built its own client
	// instead of using this one fails on DNS, which is not ErrPrivateIP.
	result, err := executor.Execute(context.Background(), webhookNodeTestParams(map[string]interface{}{"url": "http://public.example/hook"}))
	require.Error(t, err)
	assert.Nil(t, result)
	assert.ErrorIs(t, err, safehttpclient.ErrPrivateIP)
	assert.Contains(t, err.Error(), "or a redirect from it")
	assert.Equal(t, int32(0), atomic.LoadInt32(&hits), "the redirect target must never be contacted")
}

// The node bounds its call itself, whatever client it is given: a client with no timeout still
// gets a request whose context ends at the node's timeout.
func TestWebhookNodeExecutor_Execute_BoundedByItsTimeout(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	t.Run("the request carries the node's deadline", func(t *testing.T) {
		transport := &recordingTransport{}
		executor := NewWebhookNodeExecutor(setupMockLoggerForNodeExecutor(ctrl), &http.Client{Transport: transport})
		before := time.Now()
		_, err := executor.Execute(context.Background(), webhookNodeTestParams(map[string]interface{}{"url": "https://receiver.invalid/hook"}))
		require.NoError(t, err)
		require.Len(t, transport.requests, 1)
		deadline, ok := transport.requests[0].Context().Deadline()
		require.True(t, ok, "the request has a deadline although the client has no timeout")
		assert.WithinDuration(t, before.Add(WebhookNodeTimeout), deadline, time.Second)
	})

	t.Run("an endpoint that does not answer fails the node at its timeout", func(t *testing.T) {
		release := make(chan struct{})
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-release:
			case <-r.Context().Done():
			}
		}))
		defer server.Close()
		defer close(release)

		executor := NewWebhookNodeExecutor(setupMockLoggerForNodeExecutor(ctrl), &http.Client{})
		executor.timeout = 50 * time.Millisecond
		var result *NodeExecutionResult
		err := sendWithin(t, 5*time.Second, func() error {
			var err error
			result, err = executor.Execute(context.Background(), webhookNodeTestParams(map[string]interface{}{"url": server.URL}))
			return err
		})
		assert.Nil(t, result)
		require.Error(t, err)
		assert.ErrorIs(t, err, context.DeadlineExceeded)
	})
}

func TestNewWebhookNodeExecutor_NilClientFailsClosed(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	var hits int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	executor := NewWebhookNodeExecutor(setupMockLoggerForNodeExecutor(ctrl), nil)
	assert.Equal(t, WebhookNodeTimeout, executor.httpClient.Timeout, "the node's own timeout")

	_, err := executor.Execute(context.Background(), webhookNodeTestParams(map[string]interface{}{"url": server.URL}))
	assert.ErrorIs(t, err, safehttpclient.ErrPrivateIP, "a caller that passes no client gets the guarded one")
	assert.Equal(t, int32(0), atomic.LoadInt32(&hits))
}

// TestEmailNodeExecutor_Execute_WebIdentity covers the "identified with no code"
// path for automation sends: without a per-contact token on the tracked links,
// the recipient lands on the customer's site anonymously.
func TestEmailNodeExecutor_Execute_WebIdentity(t *testing.T) {
	const allowedLink = "https://shop.example.com/product"
	const secretKey = "test-secret-key-for-automation-1234" // as set by createTestWorkspaceWithEmailProvider

	t.Run("Writes the contact's token onto a link to a declared domain", func(t *testing.T) {
		html := enqueueAutomationEmail(t, &domain.WebAnalyticsSettings{
			Enabled:                true,
			IdentifyFromEmailLinks: true,
			AllowedDomains:         []string{"shop.example.com"},
		}, "recipient@example.com", allowedLink)

		match := automationIdentifyTokenPattern.FindStringSubmatch(html)
		require.NotNil(t, match, "the tracked link must carry an nf_id parameter:\n%s", html)

		resolved, ok := domain.ResolveWebIdentity(
			&domain.WebTrackPayload{IdentifyToken: &match[1]}, secretKey, time.Now())
		require.True(t, ok, "the token must resolve against the workspace secret")
		assert.Equal(t, "recipient@example.com", resolved.Email)
	})

	t.Run("Leaves a link to an undeclared domain untouched", func(t *testing.T) {
		// Same send, different destination: the credential is for the workspace's
		// own sites, never for whatever third-party link the email contains.
		const partnerLink = "https://partner.example.net/offer"
		html := enqueueAutomationEmail(t, &domain.WebAnalyticsSettings{
			Enabled:                true,
			IdentifyFromEmailLinks: true,
			AllowedDomains:         []string{"shop.example.com"},
		}, "recipient@example.com", partnerLink)

		assertNoIdentityOnLink(t, html, partnerLink)
	})

	t.Run("Writes nothing when the workspace has no web analytics settings", func(t *testing.T) {
		html := enqueueAutomationEmail(t, nil, "recipient@example.com", allowedLink)

		assertNoIdentityOnLink(t, html, allowedLink)
	})

	t.Run("Writes nothing when web analytics is configured but disabled", func(t *testing.T) {
		html := enqueueAutomationEmail(t, &domain.WebAnalyticsSettings{
			Enabled:                false,
			IdentifyFromEmailLinks: true,
			AllowedDomains:         []string{"shop.example.com"},
		}, "recipient@example.com", allowedLink)

		assertNoIdentityOnLink(t, html, allowedLink)
	})

	t.Run("Writes nothing when no destination domain is declared", func(t *testing.T) {
		// An empty allowlist means "accept beats from any host" to the tracker.
		// Read the same way here, it would append a bearer identity for the
		// contact to every link in the email, wherever it points.
		//
		// This subtest cannot pin the executor's own emptiness check, because
		// applyIdentityParam declines an empty host list too and the HTML comes
		// out identical either way. That gate is pinned on the settings struct,
		// in TestEmailNodeExecutor_buildTrackingSettings_WebIdentityGate.
		html := enqueueAutomationEmail(t, &domain.WebAnalyticsSettings{
			Enabled:        true,
			AllowedDomains: nil,
		}, "recipient@example.com", allowedLink)

		assertNoIdentityOnLink(t, html, allowedLink)
	})

	t.Run("Each enrolled contact gets their own token", func(t *testing.T) {
		// Decrypting both tokens is the check. Comparing the two ciphertexts
		// would not be: EncryptString draws a fresh nonce per call, so even two
		// mints of the same address come out different.
		webAnalytics := &domain.WebAnalyticsSettings{
			Enabled:                true,
			IdentifyFromEmailLinks: true,
			AllowedDomains:         []string{"shop.example.com"},
		}

		aliceMatch := automationIdentifyTokenPattern.FindStringSubmatch(
			enqueueAutomationEmail(t, webAnalytics, "alice@example.com", allowedLink))
		bobMatch := automationIdentifyTokenPattern.FindStringSubmatch(
			enqueueAutomationEmail(t, webAnalytics, "bob@example.com", allowedLink))
		require.NotNil(t, aliceMatch)
		require.NotNil(t, bobMatch)

		alice, ok := domain.ResolveWebIdentity(
			&domain.WebTrackPayload{IdentifyToken: &aliceMatch[1]}, secretKey, time.Now())
		require.True(t, ok)
		assert.Equal(t, "alice@example.com", alice.Email)

		bob, ok := domain.ResolveWebIdentity(
			&domain.WebTrackPayload{IdentifyToken: &bobMatch[1]}, secretKey, time.Now())
		require.True(t, ok)
		assert.Equal(t, "bob@example.com", bob.Email)
	})
}

// TestEmailNodeExecutor_buildTrackingSettings_WebIdentityGate pins the mint gate
// on the settings the executor builds instead of on the compiled email, because
// the compiled email cannot see it: drop the "at least one allowed domain"
// condition and a token is minted for the contact, yet applyIdentityParam still
// writes nothing, since it returns early on an empty host list as well. The HTML
// is byte-identical either way. What changed is what these settings carry into
// the compiler — a live bearer credential for the contact, held one host check
// away from every link in the email.
func TestEmailNodeExecutor_buildTrackingSettings_WebIdentityGate(t *testing.T) {
	const secretKey = "test-secret-key-for-automation-1234" // as set by createTestWorkspaceWithEmailProvider

	build := func(t *testing.T, webAnalytics *domain.WebAnalyticsSettings) notifuse_mjml.TrackingSettings {
		t.Helper()

		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		executor := NewEmailNodeExecutor(nil, nil, nil, nil, nil, "https://api.example.com", setupMockLoggerForNodeExecutor(ctrl), nil)

		workspace := createTestWorkspaceWithEmailProvider()
		workspace.Settings.WebAnalytics = webAnalytics

		settings, _ := executor.buildTrackingSettings(NodeExecutionParams{
			WorkspaceID: "ws1",
			ContactData: &domain.Contact{Email: "recipient@example.com"},
			Automation:  &domain.Automation{ID: "auto1", Name: "Test Automation"},
		}, workspace, "tpl123", "msg1")
		return settings
	}

	// assertBuiltWithoutIdentity is the control every closed-gate case shares:
	// the rest of the settings must still be assembled, so an empty
	// IdentifyToken cannot be an empty struct returned by some earlier bail-out.
	assertBuiltWithoutIdentity := func(t *testing.T, settings notifuse_mjml.TrackingSettings) {
		t.Helper()

		assert.Empty(t, settings.IdentifyToken, "no identity may be minted while the gate is closed")
		assert.Empty(t, settings.IdentifyAllowedHosts, "hosts without a token would let a later token be handed out")

		assert.Equal(t, "https://api.example.com", settings.Endpoint)
		assert.Equal(t, "automation", settings.UTMSource)
		assert.Equal(t, "Test Automation", settings.UTMCampaign)
		assert.Equal(t, "tpl123", settings.UTMContent)
		assert.Equal(t, "msg1", settings.MessageID)
	}

	t.Run("mints nothing until the workspace asks for email-link identification", func(t *testing.T) {
		// The gate was enforced on the broadcast sender alone for a while, which
		// left this path and the transactional one identifying every recipient
		// regardless of the setting — so each path carries its own case.
		settings := build(t, &domain.WebAnalyticsSettings{
			Enabled:        true,
			AllowedDomains: []string{"shop.example.com"},
		})

		assert.Empty(t, settings.IdentifyToken)
		assert.Empty(t, settings.IdentifyAllowedHosts)
	})

	t.Run("declared destinations mint this contact's identity", func(t *testing.T) {
		settings := build(t, &domain.WebAnalyticsSettings{
			Enabled:                true,
			IdentifyFromEmailLinks: true,
			AllowedDomains:         []string{"shop.example.com", "*.eu.example.com"},
		})

		require.NotEmpty(t, settings.IdentifyToken)
		resolved, ok := domain.ResolveWebIdentity(
			&domain.WebTrackPayload{IdentifyToken: &settings.IdentifyToken}, secretKey, time.Now())
		require.True(t, ok, "the minted token must resolve against the workspace secret")
		assert.Equal(t, "recipient@example.com", resolved.Email)

		// The token travels with the hosts it may be handed to, and only those.
		assert.Equal(t, []string{"shop.example.com", "*.eu.example.com"}, settings.IdentifyAllowedHosts)
	})

	t.Run("enabled with an empty allowlist mints nothing", func(t *testing.T) {
		// The condition this case exists for. An empty allowlist means "accept
		// beats from any host" at the workspace level; read the same way here,
		// an enabled workspace that declared no domain would have a bearer
		// identity for the contact minted into the settings of a send whose
		// links may point anywhere.
		assertBuiltWithoutIdentity(t, build(t, &domain.WebAnalyticsSettings{Enabled: true}))
	})

	t.Run("configured but disabled mints nothing", func(t *testing.T) {
		assertBuiltWithoutIdentity(t, build(t, &domain.WebAnalyticsSettings{
			Enabled:                false,
			IdentifyFromEmailLinks: true,
			AllowedDomains:         []string{"shop.example.com"},
		}))
	})

	t.Run("no web analytics settings mint nothing", func(t *testing.T) {
		assertBuiltWithoutIdentity(t, build(t, nil))
	})
}

func TestEmailNodeExecutor_buildTrackingSettings_FollowsTrackingConsent(t *testing.T) {
	webAnalytics := &domain.WebAnalyticsSettings{
		Enabled:                true,
		IdentifyFromEmailLinks: true,
		AllowedDomains:         []string{"shop.example.com"},
	}

	build := func(t *testing.T, contact *domain.Contact, tracking *domain.EmailTrackingSettings) (notifuse_mjml.TrackingSettings, domain.EmailTrackingDecision) {
		t.Helper()
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		executor := NewEmailNodeExecutor(nil, nil, nil, nil, nil, "https://api.example.com", setupMockLoggerForNodeExecutor(ctrl), nil)
		workspace := createTestWorkspaceWithEmailProvider()
		workspace.Settings.EmailTrackingEnabled = true
		workspace.Settings.EmailTracking = tracking
		workspace.Settings.WebAnalytics = webAnalytics

		return executor.buildTrackingSettings(NodeExecutionParams{
			WorkspaceID: "ws1",
			ContactData: contact,
			Automation:  &domain.Automation{ID: "auto1", Name: "Test Automation"},
		}, workspace, "tpl123", "msg1")
	}

	t.Run("denied clicks suppress clicks and the identity token", func(t *testing.T) {
		settings, decision := build(t, &domain.Contact{
			Email:                 "recipient@example.com",
			TrackingClicksConsent: &domain.NullableString{String: domain.TrackingConsentDenied},
		}, domain.DefaultEmailTrackingSettings())

		assert.True(t, decision.Opens)
		assert.False(t, decision.Clicks)
		assert.True(t, settings.EnableTracking)
		assert.False(t, settings.SuppressOpens)
		assert.True(t, settings.SuppressClicks)
		assert.True(t, settings.SuppressIdentify)
		assert.Empty(t, settings.IdentifyToken)
	})

	t.Run("unknown consent with no_track tracks nothing", func(t *testing.T) {
		settings, decision := build(t, &domain.Contact{Email: "recipient@example.com"},
			&domain.EmailTrackingSettings{OpensEnabled: true, ClicksEnabled: true, UnknownConsent: domain.UnknownConsentNoTrack})

		assert.Equal(t, domain.EmailTrackingDecision{UTM: true}, decision)
		assert.False(t, settings.EnableTracking)
		assert.Empty(t, settings.IdentifyToken)
		assert.Equal(t, "automation", settings.UTMSource, "UTM tagging is not tracking and stays")
	})

	t.Run("granted consent tracks and identifies", func(t *testing.T) {
		granted := &domain.NullableString{String: domain.TrackingConsentGranted}
		settings, decision := build(t, &domain.Contact{Email: "recipient@example.com", TrackingOpensConsent: granted, TrackingClicksConsent: granted},
			&domain.EmailTrackingSettings{OpensEnabled: true, ClicksEnabled: true, UnknownConsent: domain.UnknownConsentNoTrack})

		assert.True(t, decision.Opens)
		assert.True(t, decision.Clicks)
		assert.True(t, settings.EnableTracking)
		assert.NotEmpty(t, settings.IdentifyToken)
	})
}

// A translation's own sender wins over the template's for a contact in its language; a
// translation without one keeps the template's. Neither is the integration's default.
func TestEmailNodeExecutor_Execute_TranslationSender(t *testing.T) {
	for contactLanguage, want := range map[string]string{"fr": "bonjour@example.com", "de": "news@example.com", "": "news@example.com"} {
		t.Run("contact language "+contactLanguage, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockEmailQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
			mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
			mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
			mockListRepo := mocks.NewMockListRepository(ctrl)
			executor := NewEmailNodeExecutor(mockEmailQueueRepo, mockTemplateRepo, mockWorkspaceRepo, mockListRepo, mocks.NewMockContactListRepository(ctrl), "https://api.example.com", setupMockLoggerForNodeExecutor(ctrl), nil)

			workspace := createTestWorkspaceWithEmailProvider()
			workspace.Settings.DefaultLanguage = "en"
			provider := &workspace.Integrations[0].EmailProvider
			provider.Senders = append(provider.Senders,
				domain.EmailSender{ID: "sender-news", Email: "news@example.com", Name: "Newsletter"},
				domain.EmailSender{ID: "sender-fr", Email: "bonjour@example.com", Name: "France"},
			)
			base := &domain.EmailTemplate{
				Subject:          "Hello",
				SenderID:         "sender-news",
				VisualEditorTree: createValidMJMLTree(createTestTextBlock("txt1", "Hello")),
			}
			french := *base
			french.SenderID = "sender-fr"
			german := *base
			german.SenderID = ""
			template := &domain.Template{
				ID: "tpl123", Name: "Test Template", Version: 1, Channel: "email", Email: base,
				Translations: map[string]domain.TemplateTranslation{"fr": {Email: &french}, "de": {Email: &german}},
			}

			mockWorkspaceRepo.EXPECT().GetByID(gomock.Any(), "ws1").Return(workspace, nil)
			mockTemplateRepo.EXPECT().GetTemplateByID(gomock.Any(), "ws1", "tpl123", int64(0)).Return(template, nil)
			mockListRepo.EXPECT().GetListByID(gomock.Any(), "ws1", "list1").Return(&domain.List{ID: "list1", Name: "Test List"}, nil)
			mockEmailQueueRepo.EXPECT().Enqueue(gomock.Any(), "ws1", gomock.Any()).
				DoAndReturn(func(_ context.Context, _ string, entries []*domain.EmailQueueEntry) error {
					require.Len(t, entries, 1)
					assert.Equal(t, want, entries[0].Payload.FromAddress)
					return nil
				})

			contact := &domain.Contact{Email: "recipient@example.com"}
			if contactLanguage != "" {
				contact.Language = &domain.NullableString{String: contactLanguage}
			}
			_, err := executor.Execute(context.Background(), NodeExecutionParams{
				WorkspaceID: "ws1",
				Node: &domain.AutomationNode{
					ID: "email_node1", Type: domain.NodeTypeEmail, NextNodeID: strPtr("next_node"),
					Config: map[string]interface{}{"template_id": "tpl123"},
				},
				Contact:     &domain.ContactAutomation{ID: "ca1", ContactID: testContactIDFor("recipient@example.com"), ContactEmail: "recipient@example.com"},
				ContactData: contact,
				Automation:  &domain.Automation{ID: "auto1", Name: "Test Automation", ListID: "list1"},
			})
			require.NoError(t, err)
		})
	}
}

// The queue entry records the translation the automation email was rendered in, "" for
// the base content, so its web version shows the language that was sent.
func TestEmailNodeExecutor_Execute_RecordsTheRenderedLanguage(t *testing.T) {
	for contactLanguage, want := range map[string]string{"fr": "fr", "de": "", "": ""} {
		t.Run("contact language "+contactLanguage, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockEmailQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
			mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
			mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
			mockListRepo := mocks.NewMockListRepository(ctrl)
			executor := NewEmailNodeExecutor(mockEmailQueueRepo, mockTemplateRepo, mockWorkspaceRepo, mockListRepo, mocks.NewMockContactListRepository(ctrl), "https://api.example.com", setupMockLoggerForNodeExecutor(ctrl), nil)

			workspace := createTestWorkspaceWithEmailProvider()
			workspace.Settings.DefaultLanguage = "en"
			base := &domain.EmailTemplate{
				Subject:          "Hello",
				SenderID:         "sender1",
				VisualEditorTree: createValidMJMLTree(createTestTextBlock("txt1", "Hello")),
			}
			french := *base
			french.Subject = "Bonjour"
			french.VisualEditorTree = createValidMJMLTree(createTestTextBlock("txt1", "Bonjour"))
			template := &domain.Template{
				ID: "tpl123", Name: "Test Template", Version: 1, Channel: "email", Email: base,
				Translations: map[string]domain.TemplateTranslation{"fr": {Email: &french}},
			}

			mockWorkspaceRepo.EXPECT().GetByID(gomock.Any(), "ws1").Return(workspace, nil)
			mockTemplateRepo.EXPECT().GetTemplateByID(gomock.Any(), "ws1", "tpl123", int64(0)).Return(template, nil)
			mockListRepo.EXPECT().GetListByID(gomock.Any(), "ws1", "list1").Return(&domain.List{ID: "list1", Name: "Test List"}, nil)
			mockEmailQueueRepo.EXPECT().Enqueue(gomock.Any(), "ws1", gomock.Any()).
				DoAndReturn(func(_ context.Context, _ string, entries []*domain.EmailQueueEntry) error {
					require.Len(t, entries, 1)
					require.NotNil(t, entries[0].Payload.RenderedLanguage)
					assert.Equal(t, want, *entries[0].Payload.RenderedLanguage)
					return nil
				})

			contact := &domain.Contact{Email: "recipient@example.com"}
			if contactLanguage != "" {
				contact.Language = &domain.NullableString{String: contactLanguage}
			}
			_, err := executor.Execute(context.Background(), NodeExecutionParams{
				WorkspaceID: "ws1",
				Node: &domain.AutomationNode{
					ID: "email_node1", Type: domain.NodeTypeEmail, NextNodeID: strPtr("next_node"),
					Config: map[string]interface{}{"template_id": "tpl123"},
				},
				Contact:     &domain.ContactAutomation{ID: "ca1", ContactID: testContactIDFor("recipient@example.com"), ContactEmail: "recipient@example.com"},
				ContactData: contact,
				Automation:  &domain.Automation{ID: "auto1", Name: "Test Automation", ListID: "list1"},
			})
			require.NoError(t, err)
		})
	}
}

// A list step whose write a shutdown cut short fails, so the journey stays on it and runs it
// again after the restart.
func TestListNodeExecutors_CancelledRunFailsTheStep(t *testing.T) {
	params := func(nodeType domain.NodeType) NodeExecutionParams {
		return NodeExecutionParams{
			WorkspaceID: "ws1",
			Node: &domain.AutomationNode{ID: "n1", Type: nodeType, NextNodeID: strPtr("next_node"),
				Config: map[string]interface{}{"list_id": "list123", "status": "active"}},
			Contact: &domain.ContactAutomation{ID: "ca1", ContactID: testContactIDFor("test@example.com"), ContactEmail: "test@example.com"},
		}
	}
	steps := map[string]struct {
		nodeType domain.NodeType
		run      func(repo *mocks.MockContactListRepository, ctx context.Context, cancel context.CancelFunc, p NodeExecutionParams) (*NodeExecutionResult, error)
	}{
		"add_to_list": {domain.NodeTypeAddToList, func(repo *mocks.MockContactListRepository, ctx context.Context, cancel context.CancelFunc, p NodeExecutionParams) (*NodeExecutionResult, error) {
			repo.EXPECT().AddContactToList(gomock.Any(), "ws1", gomock.Any()).DoAndReturn(
				func(context.Context, string, *domain.ContactList) error { cancel(); return context.Canceled })
			return NewAddToListNodeExecutor(repo).Execute(ctx, p)
		}},
		"remove_from_list": {domain.NodeTypeRemoveFromList, func(repo *mocks.MockContactListRepository, ctx context.Context, cancel context.CancelFunc, p NodeExecutionParams) (*NodeExecutionResult, error) {
			repo.EXPECT().RemoveContactFromList(gomock.Any(), "ws1", testContactIDFor("test@example.com"), "list123").DoAndReturn(
				func(context.Context, string, string, string) error { cancel(); return context.Canceled })
			return NewRemoveFromListNodeExecutor(repo).Execute(ctx, p)
		}},
	}
	for name, step := range steps {
		t.Run(name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			repo := mocks.NewMockContactListRepository(ctrl)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			result, err := step.run(repo, ctx, cancel, params(step.nodeType))
			assert.Nil(t, result)
			require.Error(t, err)
			assert.ErrorIs(t, err, context.Canceled)
		})
	}
}

// The event that started the journey, stored by the enrolment in the journey's context,
// reaches the template as {{ trigger_event }}; a journey without one sends without it.
func TestEmailNodeExecutor_Execute_PassesTheTriggerEvent(t *testing.T) {
	cases := []struct {
		name    string
		context map[string]interface{}
		want    map[string]interface{}
	}{
		{
			name: "a custom event's properties",
			context: map[string]interface{}{"trigger": map[string]interface{}{
				"kind":       "custom_event.cart_abandoned",
				"name":       "cart_abandoned",
				"properties": map[string]interface{}{"items": []interface{}{map[string]interface{}{"name": "Linen shirt"}}},
			}},
			want: map[string]interface{}{
				"kind":       "custom_event.cart_abandoned",
				"name":       "cart_abandoned",
				"properties": map[string]interface{}{"items": []interface{}{map[string]interface{}{"name": "Linen shirt"}}},
			},
		},
		{name: "a journey that started before 44.0", context: map[string]interface{}{}, want: nil},
		{name: "no context at all", context: nil, want: nil},
		{name: "a trigger that is not an object", context: map[string]interface{}{"trigger": "oops"}, want: nil},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			defer ctrl.Finish()

			mockEmailQueueRepo := mocks.NewMockEmailQueueRepository(ctrl)
			mockTemplateRepo := mocks.NewMockTemplateRepository(ctrl)
			mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
			mockListRepo := mocks.NewMockListRepository(ctrl)
			mockContactListRepo := mocks.NewMockContactListRepository(ctrl)
			mockLogger := setupMockLoggerForNodeExecutor(ctrl)

			executor := NewEmailNodeExecutor(mockEmailQueueRepo, mockTemplateRepo, mockWorkspaceRepo, mockListRepo, mockContactListRepo, "https://api.example.com", mockLogger, nil)

			mockWorkspaceRepo.EXPECT().GetByID(gomock.Any(), "ws1").Return(createTestWorkspaceWithEmailProvider(), nil)
			mockTemplateRepo.EXPECT().GetTemplateByID(gomock.Any(), "ws1", "tpl123", int64(0)).Return(createTestTemplate(), nil)

			var data map[string]interface{}
			mockEmailQueueRepo.EXPECT().
				Enqueue(gomock.Any(), "ws1", gomock.Any()).
				DoAndReturn(func(ctx context.Context, workspaceID string, entries []*domain.EmailQueueEntry) error {
					require.Len(t, entries, 1)
					data = entries[0].Payload.TemplateData
					return nil
				})

			_, err := executor.Execute(context.Background(), NodeExecutionParams{
				WorkspaceID: "ws1",
				Node: &domain.AutomationNode{
					ID:         "email_node1",
					Type:       domain.NodeTypeEmail,
					NextNodeID: strPtr("next_node"),
					Config:     map[string]interface{}{"template_id": "tpl123"},
				},
				Contact:     &domain.ContactAutomation{ID: "ca1", ContactID: testContactIDFor("recipient@example.com"), ContactEmail: "recipient@example.com", Context: tc.context},
				ContactData: &domain.Contact{Email: "recipient@example.com"},
				Automation:  &domain.Automation{ID: "auto1", Name: "Cart reminder"},
			})
			require.NoError(t, err)
			require.NotNil(t, data)

			assert.Equal(t, "auto1", data["automation_id"])
			if tc.want == nil {
				assert.NotContains(t, data, "trigger_event")
				return
			}
			assert.Equal(t, tc.want, data["trigger_event"])
		})
	}
}

// jsonDateConditionMap compares custom_json_1.renewed_at as a date.
func jsonDateConditionMap(operator string, values ...string) map[string]interface{} {
	vals := make([]interface{}, len(values))
	for i, v := range values {
		vals[i] = v
	}
	return map[string]interface{}{
		"kind": "leaf",
		"leaf": map[string]interface{}{
			"source": "contacts",
			"contact": map[string]interface{}{
				"filters": []interface{}{
					map[string]interface{}{
						"field_name": "custom_json_1", "field_type": "time", "operator": operator,
						"json_path": []interface{}{"renewed_at"}, "string_values": vals,
					},
				},
			},
		},
	}
}

// Branch and filter steps compile contact custom JSON filters defensively: the statement they
// send tests the conversion before casting, so a value that cannot be converted reads as missing
// instead of raising. What that answers on a real database (no match for « after », a match for
// « not in the last N days ») is pinned by the integration test of segment value errors.
func TestBranchAndFilterNodes_CastJSONValuesDefensively(t *testing.T) {
	defensive := castTimestamp(`(custom_json_1['renewed_at'] #>> '{}')`, castDefensively)
	expected := regexp.QuoteMeta("SELECT EXISTS (SELECT id FROM contacts WHERE (" + defensive + " > $1) AND id = $2::uuid)")

	t.Run("filter", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer db.Close()
		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		workspaceRepo.EXPECT().GetConnection(gomock.Any(), "ws1").Return(db, nil)
		mock.ExpectQuery("^"+expected+"$").WithArgs(sqlmock.AnyArg(), testContactIDFor("test@example.com")).
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))

		result, err := NewFilterNodeExecutor(NewQueryBuilder(), workspaceRepo).Execute(context.Background(), NodeExecutionParams{
			WorkspaceID: "ws1",
			Node: &domain.AutomationNode{ID: "filter1", Type: domain.NodeTypeFilter, Config: map[string]interface{}{
				"continue_node_id": "continue_node", "exit_node_id": "exit_node",
				"conditions": jsonDateConditionMap("after_date", "2026-01-01T00:00:00Z"),
			}},
			ContactData: &domain.Contact{ID: testContactIDFor("test@example.com"), Email: "test@example.com"},
		})
		require.NoError(t, err)
		assert.Equal(t, "exit_node", *result.NextNodeID)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("branch", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer db.Close()
		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		workspaceRepo.EXPECT().GetConnection(gomock.Any(), "ws1").Return(db, nil)
		mock.ExpectQuery("^"+expected+"$").WithArgs(sqlmock.AnyArg(), testContactIDFor("test@example.com")).
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))

		result, err := NewBranchNodeExecutor(NewQueryBuilder(), workspaceRepo).Execute(context.Background(), NodeExecutionParams{
			WorkspaceID: "ws1",
			Node: &domain.AutomationNode{ID: "branch1", Type: domain.NodeTypeBranch, Config: map[string]interface{}{
				"paths": []interface{}{
					map[string]interface{}{"id": "p1", "name": "Renewed", "next_node_id": "renewed_node",
						"conditions": jsonDateConditionMap("after_date", "2026-01-01T00:00:00Z")},
					map[string]interface{}{"id": "p2", "name": "Other", "next_node_id": "other_node"},
				},
				"default_path_id": "p2",
			}},
			ContactData: &domain.Contact{ID: testContactIDFor("test@example.com"), Email: "test@example.com"},
		})
		require.NoError(t, err)
		assert.Equal(t, "renewed_node", *result.NextNodeID)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

// buildCompanyConditionMap is a condition on the contact's companies: a main company in Health.
func buildCompanyConditionMap() map[string]interface{} {
	return map[string]interface{}{
		"kind": "leaf",
		"leaf": map[string]interface{}{
			"source": "companies",
			"company": map[string]interface{}{
				"operator": "in",
				"scope":    "primary",
				"filters": []interface{}{
					map[string]interface{}{"field_name": "industry", "field_type": "string", "operator": "equals", "string_values": []interface{}{"Health"}},
				},
			},
		},
	}
}

// Branch and filter nodes compile a condition on the contact's companies into a query on the
// contact's links, and follow its answer.
func TestBranchAndFilterNodesWithCompanyCondition(t *testing.T) {
	contact := &domain.Contact{ID: "00000000-0000-0000-0000-0000000000a1", Email: "ada@example.com"}
	run := func(t *testing.T, matches bool, node *domain.AutomationNode, executor func(*QueryBuilder, domain.WorkspaceRepository) NodeExecutor) *NodeExecutionResult {
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer db.Close()
		repo := mocks.NewMockWorkspaceRepository(ctrl)
		repo.EXPECT().GetConnection(gomock.Any(), "ws1").Return(db, nil)
		mock.ExpectQuery(`SELECT EXISTS[\s\S]*contact_companies[\s\S]*industry`).
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(matches))
		result, err := executor(NewQueryBuilder(), repo).Execute(context.Background(), NodeExecutionParams{WorkspaceID: "ws1", Node: node, ContactData: contact})
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
		return result
	}
	branch := &domain.AutomationNode{ID: "branch1", Type: domain.NodeTypeBranch, Config: map[string]interface{}{
		"paths": []interface{}{
			map[string]interface{}{"id": "p1", "name": "Health", "next_node_id": "health_node", "conditions": buildCompanyConditionMap()},
			map[string]interface{}{"id": "p2", "name": "Other", "next_node_id": "other_node"},
		},
		"default_path_id": "p2",
	}}
	filter := &domain.AutomationNode{ID: "filter1", Type: domain.NodeTypeFilter, Config: map[string]interface{}{
		"continue_node_id": "continue_node", "exit_node_id": "exit_node", "conditions": buildCompanyConditionMap(),
	}}
	newBranch := func(q *QueryBuilder, r domain.WorkspaceRepository) NodeExecutor { return NewBranchNodeExecutor(q, r) }
	newFilter := func(q *QueryBuilder, r domain.WorkspaceRepository) NodeExecutor { return NewFilterNodeExecutor(q, r) }

	for _, tc := range []struct {
		name    string
		matches bool
		want    string
	}{{"matching", true, "health_node"}, {"not matching", false, "other_node"}} {
		t.Run("branch, "+tc.name, func(t *testing.T) {
			result := run(t, tc.matches, branch, newBranch)
			require.NotNil(t, result.NextNodeID)
			assert.Equal(t, tc.want, *result.NextNodeID)
		})
	}
	for _, tc := range []struct {
		name    string
		matches bool
		want    string
	}{{"matching", true, "continue_node"}, {"not matching", false, "exit_node"}} {
		t.Run("filter, "+tc.name, func(t *testing.T) {
			result := run(t, tc.matches, filter, newFilter)
			require.NotNil(t, result.NextNodeID)
			assert.Equal(t, tc.want, *result.NextNodeID)
		})
	}
}
