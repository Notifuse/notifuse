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

func TestEmailNodeExecutor_NodeType(t *testing.T) {
	assert.Equal(t, domain.NodeTypeEmail, NewEmailNodeExecutor(nil, nil).NodeType())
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

// createTestTemplateWithCategory creates a test template with a specific category
func createTestTemplateWithCategory(category string) *domain.Template {
	t := createTestTemplate()
	t.Category = category
	return t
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
