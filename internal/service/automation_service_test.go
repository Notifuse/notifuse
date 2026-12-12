package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	pkgmocks "github.com/Notifuse/notifuse/pkg/mocks"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Helper function to create test automation
func createTestAutomationService(id, workspaceID string) *domain.Automation {
	now := time.Now().UTC()
	return &domain.Automation{
		ID:          id,
		WorkspaceID: workspaceID,
		Name:        "Test Automation",
		Status:      domain.AutomationStatusDraft,
		ListID:      "list-123",
		Trigger: &domain.TimelineTriggerConfig{
			EventKind: "email.opened",
			Frequency: domain.TriggerFrequencyOnce,
		},
		RootNodeID: "node-root",
		Stats:      &domain.AutomationStats{},
		CreatedAt:  now,
		UpdatedAt:  now,
	}
}

// Helper function to create test automation node
func createTestAutomationNodeService(id, automationID string, nodeType domain.NodeType) *domain.AutomationNode {
	now := time.Now().UTC()
	return &domain.AutomationNode{
		ID:           id,
		AutomationID: automationID,
		Type:         nodeType,
		Config: map[string]interface{}{
			"key": "value",
		},
		Position: domain.NodePosition{
			X: 100,
			Y: 200,
		},
		CreatedAt: now,
	}
}

// Helper function to build a valid trigger condition tree
func testTriggerConditionsService(field, value string) *domain.TreeNode {
	return &domain.TreeNode{
		Kind: "leaf",
		Leaf: &domain.TreeNodeLeaf{
			Source: "contacts",
			Contact: &domain.ContactCondition{
				Filters: []*domain.DimensionFilter{
					{
						FieldName:    field,
						FieldType:    "string",
						Operator:     "equals",
						StringValues: []string{value},
					},
				},
			},
		},
	}
}

func TestAutomationService_Create(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockRepo := mocks.NewMockAutomationRepository(ctrl)
	mockAuthService := mocks.NewMockAuthService(ctrl)
	mockLogger := pkgmocks.NewMockLogger(ctrl)

	service := NewAutomationService(mockRepo, mocks.NewMockContactRepository(ctrl), mockAuthService, mockLogger, false)

	ctx := context.Background()
	workspaceID := "workspace-123"

	t.Run("successful create", func(t *testing.T) {
		automation := createTestAutomationService("auto-123", workspaceID)

		userWorkspace := &domain.UserWorkspace{
			UserID:      "user-123",
			WorkspaceID: workspaceID,
			Role:        "admin",
			Permissions: domain.FullPermissions,
		}
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockRepo.EXPECT().Create(ctx, workspaceID, automation).Return(nil)

		err := service.Create(ctx, workspaceID, automation)
		assert.NoError(t, err)
	})

	t.Run("authentication failure", func(t *testing.T) {
		automation := createTestAutomationService("auto-123", workspaceID)

		mockAuthService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(ctx, nil, nil, errors.New("auth error"))

		err := service.Create(ctx, workspaceID, automation)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "failed to authenticate")
	})

	t.Run("validation failure", func(t *testing.T) {
		invalidAutomation := &domain.Automation{} // Missing required fields

		userWorkspace := &domain.UserWorkspace{
			UserID:      "user-123",
			WorkspaceID: workspaceID,
			Role:        "admin",
			Permissions: domain.FullPermissions,
		}
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)

		err := service.Create(ctx, workspaceID, invalidAutomation)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "invalid automation")
	})

	t.Run("repository failure", func(t *testing.T) {
		automation := createTestAutomationService("auto-123", workspaceID)

		userWorkspace := &domain.UserWorkspace{
			UserID:      "user-123",
			WorkspaceID: workspaceID,
			Role:        "admin",
			Permissions: domain.FullPermissions,
		}
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockRepo.EXPECT().Create(ctx, workspaceID, automation).Return(errors.New("db error"))
		mockLogger.EXPECT().WithField("automation_id", automation.ID).Return(mockLogger)
		mockLogger.EXPECT().Error(gomock.Any())

		err := service.Create(ctx, workspaceID, automation)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "failed to create automation")
	})
}

func TestAutomationService_Get(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockRepo := mocks.NewMockAutomationRepository(ctrl)
	mockAuthService := mocks.NewMockAuthService(ctrl)
	mockLogger := pkgmocks.NewMockLogger(ctrl)

	service := NewAutomationService(mockRepo, mocks.NewMockContactRepository(ctrl), mockAuthService, mockLogger, false)

	ctx := context.Background()
	workspaceID := "workspace-123"
	automationID := "auto-123"

	t.Run("successful get", func(t *testing.T) {
		expectedAutomation := createTestAutomationService(automationID, workspaceID)

		userWorkspace := &domain.UserWorkspace{
			UserID:      "user-123",
			WorkspaceID: workspaceID,
			Role:        "admin",
			Permissions: domain.FullPermissions,
		}
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockRepo.EXPECT().GetByID(ctx, workspaceID, automationID).Return(expectedAutomation, nil)

		result, err := service.Get(ctx, workspaceID, automationID)
		assert.NoError(t, err)
		assert.NotNil(t, result)
		assert.Equal(t, automationID, result.ID)
	})

	t.Run("authentication failure", func(t *testing.T) {
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(ctx, nil, nil, errors.New("auth error"))

		result, err := service.Get(ctx, workspaceID, automationID)
		assert.Error(t, err)
		assert.Nil(t, result)
	})

	t.Run("not found", func(t *testing.T) {
		userWorkspace := &domain.UserWorkspace{
			UserID:      "user-123",
			WorkspaceID: workspaceID,
			Role:        "admin",
			Permissions: domain.FullPermissions,
		}
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockRepo.EXPECT().GetByID(ctx, workspaceID, automationID).Return(nil, errors.New("not found"))

		result, err := service.Get(ctx, workspaceID, automationID)
		assert.Error(t, err)
		assert.Nil(t, result)
	})
}

func TestAutomationService_List(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockRepo := mocks.NewMockAutomationRepository(ctrl)
	mockAuthService := mocks.NewMockAuthService(ctrl)
	mockLogger := pkgmocks.NewMockLogger(ctrl)

	service := NewAutomationService(mockRepo, mocks.NewMockContactRepository(ctrl), mockAuthService, mockLogger, false)

	ctx := context.Background()
	workspaceID := "workspace-123"

	t.Run("successful list", func(t *testing.T) {
		filter := domain.AutomationFilter{Limit: 10, Offset: 0}
		expectedAutomations := []*domain.Automation{
			createTestAutomationService("auto-1", workspaceID),
			createTestAutomationService("auto-2", workspaceID),
		}

		userWorkspace := &domain.UserWorkspace{
			UserID:      "user-123",
			WorkspaceID: workspaceID,
			Role:        "admin",
			Permissions: domain.FullPermissions,
		}
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockRepo.EXPECT().List(ctx, workspaceID, filter).Return(expectedAutomations, 2, nil)

		result, count, err := service.List(ctx, workspaceID, filter)
		assert.NoError(t, err)
		assert.Len(t, result, 2)
		assert.Equal(t, 2, count)
	})

	t.Run("authentication failure", func(t *testing.T) {
		filter := domain.AutomationFilter{Limit: 10, Offset: 0}

		mockAuthService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(ctx, nil, nil, errors.New("auth error"))

		result, count, err := service.List(ctx, workspaceID, filter)
		assert.Error(t, err)
		assert.Nil(t, result)
		assert.Equal(t, 0, count)
	})
}

func TestAutomationService_Update(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockRepo := mocks.NewMockAutomationRepository(ctrl)
	mockAuthService := mocks.NewMockAuthService(ctrl)
	mockLogger := pkgmocks.NewMockLogger(ctrl)

	service := NewAutomationService(mockRepo, mocks.NewMockContactRepository(ctrl), mockAuthService, mockLogger, false)

	ctx := context.Background()
	workspaceID := "workspace-123"

	t.Run("successful update with list_id", func(t *testing.T) {
		automation := createTestAutomationService("auto-123", workspaceID)
		automation.Name = "Updated Automation"
		stored := createTestAutomationService("auto-123", workspaceID)

		userWorkspace := &domain.UserWorkspace{
			UserID:      "user-123",
			WorkspaceID: workspaceID,
			Role:        "admin",
			Permissions: domain.FullPermissions,
		}
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		// No GetNodes call needed when list_id is set
		mockRepo.EXPECT().GetByID(ctx, workspaceID, automation.ID).Return(stored, nil)
		mockRepo.EXPECT().UpdateIfStatus(ctx, workspaceID, automation, stored.Status).Return(true, nil)

		err := service.Update(ctx, workspaceID, automation)
		assert.NoError(t, err)
	})

	t.Run("authentication failure", func(t *testing.T) {
		automation := createTestAutomationService("auto-123", workspaceID)

		mockAuthService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(ctx, nil, nil, errors.New("auth error"))

		err := service.Update(ctx, workspaceID, automation)
		assert.Error(t, err)
	})

	t.Run("validation failure", func(t *testing.T) {
		invalidAutomation := &domain.Automation{ID: "auto-123"}

		userWorkspace := &domain.UserWorkspace{
			UserID:      "user-123",
			WorkspaceID: workspaceID,
			Role:        "admin",
			Permissions: domain.FullPermissions,
		}
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)

		err := service.Update(ctx, workspaceID, invalidAutomation)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "invalid automation")
	})

	t.Run("remove list_id with email nodes - rejected", func(t *testing.T) {
		automation := createTestAutomationService("auto-123", workspaceID)
		automation.ListID = "" // Removing list_id
		automation.Nodes = []*domain.AutomationNode{
			createTestAutomationNodeService("node-1", "auto-123", domain.NodeTypeEmail),
		}
		automation.RootNodeID = "node-1" // Must reference a valid node

		userWorkspace := &domain.UserWorkspace{
			UserID:      "user-123",
			WorkspaceID: workspaceID,
			Role:        "admin",
			Permissions: domain.FullPermissions,
		}
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		// The check now runs on the nodes that would actually be stored, which is known
		// only after the stored row has been read.
		mockRepo.EXPECT().GetByID(ctx, workspaceID, automation.ID).Return(createTestAutomationService("auto-123", workspaceID), nil)

		err := service.Update(ctx, workspaceID, automation)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "cannot remove list_id from automation with email nodes")
	})

	t.Run("remove list_id without email nodes - allowed", func(t *testing.T) {
		automation := createTestAutomationService("auto-123", workspaceID)
		automation.ListID = "" // Removing list_id
		automation.Nodes = []*domain.AutomationNode{
			createTestAutomationNodeService("node-1", "auto-123", domain.NodeTypeDelay),
		}
		automation.RootNodeID = "node-1" // Must reference a valid node

		stored := createTestAutomationService("auto-123", workspaceID)
		stored.RootNodeID = "node-1"

		userWorkspace := &domain.UserWorkspace{
			UserID:      "user-123",
			WorkspaceID: workspaceID,
			Role:        "admin",
			Permissions: domain.FullPermissions,
		}
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockRepo.EXPECT().GetByID(ctx, workspaceID, automation.ID).Return(stored, nil)
		mockRepo.EXPECT().UpdateIfStatus(ctx, workspaceID, automation, stored.Status).Return(true, nil)

		err := service.Update(ctx, workspaceID, automation)
		assert.NoError(t, err)
	})

	t.Run("live automation, trigger inputs unchanged - trigger not regenerated", func(t *testing.T) {
		// DROP/CREATE TRIGGER takes ACCESS EXCLUSIVE on contact_timeline, the table every
		// contact event passes through, so an edit that leaves the compiled trigger
		// identical must not touch it.
		automation := createTestAutomationService("auto-123", workspaceID)
		automation.Status = domain.AutomationStatusLive
		automation.Name = "Renamed while live"

		stored := createTestAutomationService("auto-123", workspaceID)
		stored.Status = domain.AutomationStatusLive

		userWorkspace := &domain.UserWorkspace{
			UserID:      "user-123",
			WorkspaceID: workspaceID,
			Role:        "admin",
			Permissions: domain.FullPermissions,
		}
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockRepo.EXPECT().GetByID(ctx, workspaceID, automation.ID).Return(stored, nil)
		mockRepo.EXPECT().CreateAutomationTrigger(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
		mockRepo.EXPECT().UpdateIfStatus(ctx, workspaceID, automation, stored.Status).Return(true, nil)

		err := service.Update(ctx, workspaceID, automation)
		assert.NoError(t, err)
	})

	// The row is written before the trigger is installed. The reverse order would, on a
	// failed row write, leave a trigger compiled from a configuration the database does
	// not store — and nothing would repair it, because the next edit compares against
	// that stale stored row, finds no change, and skips regeneration.
	t.Run("live automation, event_kind changed - row written before the trigger", func(t *testing.T) {
		automation := createTestAutomationService("auto-123", workspaceID)
		automation.Status = domain.AutomationStatusLive
		automation.Trigger.EventKind = "email.clicked"

		stored := createTestAutomationService("auto-123", workspaceID)
		stored.Status = domain.AutomationStatusLive

		userWorkspace := &domain.UserWorkspace{
			UserID:      "user-123",
			WorkspaceID: workspaceID,
			Role:        "admin",
			Permissions: domain.FullPermissions,
		}
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockRepo.EXPECT().GetByID(ctx, workspaceID, automation.ID).Return(stored, nil)
		gomock.InOrder(
			mockRepo.EXPECT().UpdateIfStatus(ctx, workspaceID, automation, stored.Status).Return(true, nil),
			mockRepo.EXPECT().CreateAutomationTrigger(ctx, workspaceID, automation).Return(nil),
		)

		err := service.Update(ctx, workspaceID, automation)
		assert.NoError(t, err)
	})

	// The compensating write is what keeps the stored configuration and the installed
	// trigger describing the same automation.
	t.Run("live automation, trigger install fails - the stored row is restored", func(t *testing.T) {
		automation := createTestAutomationService("auto-123", workspaceID)
		automation.Status = domain.AutomationStatusLive
		automation.Trigger.EventKind = "email.clicked"

		stored := createTestAutomationService("auto-123", workspaceID)
		stored.Status = domain.AutomationStatusLive

		userWorkspace := &domain.UserWorkspace{
			UserID:      "user-123",
			WorkspaceID: workspaceID,
			Role:        "admin",
			Permissions: domain.FullPermissions,
		}
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockRepo.EXPECT().GetByID(ctx, workspaceID, automation.ID).Return(stored, nil)
		gomock.InOrder(
			mockRepo.EXPECT().UpdateIfStatus(ctx, workspaceID, automation, stored.Status).Return(true, nil),
			mockRepo.EXPECT().CreateAutomationTrigger(ctx, workspaceID, automation).
				Return(domain.NewTriggerConditionError("invalid trigger conditions: nope")),
			// Detached context: the restore must not be cancelled by the request that failed.
			// Through the status predicate and the list check, like any write that leaves the
			// automation live (TestAutomationService_Update_RestoreAfterFailedTrigger).
			mockRepo.EXPECT().UpdateIfStatus(gomock.Not(gomock.Eq(ctx)), workspaceID, stored, domain.AutomationStatusLive).
				Return(true, nil),
		)

		err := service.Update(ctx, workspaceID, automation)
		assert.Error(t, err)

		var conditionErr *domain.TriggerConditionError
		assert.True(t, errors.As(err, &conditionErr), "the reason must survive to the handler")
	})

	t.Run("live automation, conditions changed - trigger regenerated", func(t *testing.T) {
		automation := createTestAutomationService("auto-123", workspaceID)
		automation.Status = domain.AutomationStatusLive
		automation.Trigger.Conditions = testTriggerConditionsService("country", "US")

		stored := createTestAutomationService("auto-123", workspaceID)
		stored.Status = domain.AutomationStatusLive

		userWorkspace := &domain.UserWorkspace{
			UserID:      "user-123",
			WorkspaceID: workspaceID,
			Role:        "admin",
			Permissions: domain.FullPermissions,
		}
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockRepo.EXPECT().GetByID(ctx, workspaceID, automation.ID).Return(stored, nil)
		gomock.InOrder(
			mockRepo.EXPECT().UpdateIfStatus(ctx, workspaceID, automation, stored.Status).Return(true, nil),
			mockRepo.EXPECT().CreateAutomationTrigger(ctx, workspaceID, automation).Return(nil),
		)

		err := service.Update(ctx, workspaceID, automation)
		assert.NoError(t, err)
	})

	t.Run("live automation, root_node_id changed - trigger regenerated", func(t *testing.T) {
		automation := createTestAutomationService("auto-123", workspaceID)
		automation.Status = domain.AutomationStatusLive
		automation.RootNodeID = "node-other"

		stored := createTestAutomationService("auto-123", workspaceID)
		stored.Status = domain.AutomationStatusLive

		userWorkspace := &domain.UserWorkspace{
			UserID:      "user-123",
			WorkspaceID: workspaceID,
			Role:        "admin",
			Permissions: domain.FullPermissions,
		}
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockRepo.EXPECT().GetByID(ctx, workspaceID, automation.ID).Return(stored, nil)
		gomock.InOrder(
			mockRepo.EXPECT().UpdateIfStatus(ctx, workspaceID, automation, stored.Status).Return(true, nil),
			mockRepo.EXPECT().CreateAutomationTrigger(ctx, workspaceID, automation).Return(nil),
		)

		err := service.Update(ctx, workspaceID, automation)
		assert.NoError(t, err)
	})

	t.Run("draft automation, trigger inputs changed - no trigger to regenerate", func(t *testing.T) {
		automation := createTestAutomationService("auto-123", workspaceID)
		automation.Trigger.EventKind = "email.clicked"

		stored := createTestAutomationService("auto-123", workspaceID)

		userWorkspace := &domain.UserWorkspace{
			UserID:      "user-123",
			WorkspaceID: workspaceID,
			Role:        "admin",
			Permissions: domain.FullPermissions,
		}
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockRepo.EXPECT().GetByID(ctx, workspaceID, automation.ID).Return(stored, nil)
		mockRepo.EXPECT().CreateAutomationTrigger(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
		mockRepo.EXPECT().UpdateIfStatus(ctx, workspaceID, automation, stored.Status).Return(true, nil)

		err := service.Update(ctx, workspaceID, automation)
		assert.NoError(t, err)
	})

	t.Run("an incoming status is ignored in favour of the stored one", func(t *testing.T) {
		// Update installs no trigger, so writing the incoming "live" status would leave a
		// row that claims to be live while nothing listens on contact_timeline — an
		// automation that never fires and that nothing later repairs.
		//
		// The write still happens, with the stored status: the whole object is overwritten
		// on update, so every read-modify-write client sends back the status it read, and
		// the console sends it on every save. Failing those saves over a field the caller
		// never meant to touch would be worse than ignoring it.
		automation := createTestAutomationService("auto-123", workspaceID)
		automation.Status = domain.AutomationStatusLive

		stored := createTestAutomationService("auto-123", workspaceID)
		stored.Status = domain.AutomationStatusDraft

		userWorkspace := &domain.UserWorkspace{
			UserID:      "user-123",
			WorkspaceID: workspaceID,
			Role:        "admin",
			Permissions: domain.FullPermissions,
		}
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockRepo.EXPECT().GetByID(ctx, workspaceID, automation.ID).Return(stored, nil)
		// No trigger work: the automation is not live, whatever the request claimed.
		mockRepo.EXPECT().CreateAutomationTrigger(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
		mockRepo.EXPECT().UpdateIfStatus(ctx, workspaceID, gomock.Any(), domain.AutomationStatusDraft).DoAndReturn(
			func(_ context.Context, _ string, saved *domain.Automation, _ domain.AutomationStatus) (bool, error) {
				assert.Equal(t, domain.AutomationStatusDraft, saved.Status,
					"the stored status must survive an update that tried to change it")
				return true, nil
			})

		err := service.Update(ctx, workspaceID, automation)
		assert.NoError(t, err)
	})

	// The one case the undo cannot fix: the previous version can be written back neither live
	// nor paused. It leaves the stored configuration describing an automation the installed
	// trigger does not implement, which nothing detects on its own — so it has to be logged
	// rather than swallowed, and the caller told.
	t.Run("a failed restore after a failed trigger install is reported", func(t *testing.T) {
		automation := createTestAutomationService("auto-123", workspaceID)
		automation.Status = domain.AutomationStatusLive
		automation.Trigger.Conditions = testTriggerConditionsService("country", "US")

		stored := createTestAutomationService("auto-123", workspaceID)
		stored.Status = domain.AutomationStatusLive

		userWorkspace := &domain.UserWorkspace{
			UserID:      "user-123",
			WorkspaceID: workspaceID,
			Role:        "admin",
			Permissions: domain.FullPermissions,
		}
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockRepo.EXPECT().GetByID(ctx, workspaceID, automation.ID).Return(stored, nil)
		gomock.InOrder(
			mockRepo.EXPECT().UpdateIfStatus(ctx, workspaceID, automation, stored.Status).Return(true, nil),
			mockRepo.EXPECT().CreateAutomationTrigger(ctx, workspaceID, automation).
				Return(domain.NewTriggerConditionError("invalid trigger conditions: column does not exist")),
			mockRepo.EXPECT().UpdateIfStatus(gomock.Not(gomock.Eq(ctx)), workspaceID, stored, domain.AutomationStatusLive).
				Return(false, errors.New("db gone")),
			// Then paused instead, which fails the same way.
			mockRepo.EXPECT().UpdateIfStatus(gomock.Not(gomock.Eq(ctx)), workspaceID, gomock.Not(gomock.Eq(stored)), domain.AutomationStatusLive).
				Return(false, errors.New("db gone")),
		)
		// Both fields: with one database per workspace, the automation id alone does not
		// say which database holds the mismatched trigger.
		mockLogger.EXPECT().WithField("automation_id", automation.ID).Return(mockLogger)
		mockLogger.EXPECT().WithField("workspace_id", workspaceID).Return(mockLogger)
		mockLogger.EXPECT().Error(gomock.Any())

		err := service.Update(ctx, workspaceID, automation)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "failed to update automation trigger")

		var conditionErr *domain.TriggerConditionError
		assert.True(t, errors.As(err, &conditionErr), "the condition error must survive wrapping so the handler can answer 400")
		var undoFailed *domain.AutomationUndoFailedError
		assert.True(t, errors.As(err, &undoFailed), "the caller must be told what the automation runs: got %v", err)
	})
}

// decodeUpdateAutomationRequest builds the request the handler builds, from a body, so the
// tests can express a key the caller never sent. A Go literal cannot: Nodes is a plain
// slice on a struct with no optional fields, so "not part of this edit" and "delete every
// node" are the same value once it is built by hand.
// TestAutomationService_WebhookNodeTargets covers the save-time half of the guard on
// webhook nodes: a URL that names an internal target is refused when it is saved,
// with a ValidationError the handlers answer as 400. The dial-time half, which is
// what actually protects the request, is TestWebhookNodeExecutor_Execute_RefusesAPrivateTarget.
func TestAutomationService_WebhookNodeTargets(t *testing.T) {
	const workspaceID = "workspace-123"

	newService := func(t *testing.T, allowPrivateWebhookHosts bool) (*AutomationService, *mocks.MockAutomationRepository, context.Context) {
		t.Helper()
		ctrl := gomock.NewController(t)
		t.Cleanup(ctrl.Finish)
		repo := mocks.NewMockAutomationRepository(ctrl)
		auth := mocks.NewMockAuthService(ctrl)
		ctx := context.Background()
		auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).
			Return(ctx, &domain.User{}, automationTransitionUserWorkspace(workspaceID), nil).AnyTimes()
		return NewAutomationService(repo, mocks.NewMockContactRepository(ctrl), auth, pkgmocks.NewMockLogger(ctrl), allowPrivateWebhookHosts), repo, ctx
	}

	// createTestAutomationService names "node-root" as the root, so the trigger
	// carries that ID; otherwise Validate refuses the automation before the
	// webhook check is ever reached.
	withNode := func(nodeType domain.NodeType, url interface{}) *domain.Automation {
		automation := createTestAutomationService("auto-123", workspaceID)
		trigger := createTestAutomationNodeService("node-root", automation.ID, domain.NodeTypeTrigger)
		trigger.NextNodeID = strPtr("node-hook")
		node := createTestAutomationNodeService("node-hook", automation.ID, nodeType)
		node.Config = map[string]interface{}{"url": url}
		automation.Nodes = []*domain.AutomationNode{trigger, node}
		return automation
	}

	t.Run("create refuses a URL that names an internal target", func(t *testing.T) {
		for _, tc := range []struct{ name, url string }{
			{"loopback", "http://127.0.0.1:8080/hook"},
			{"IPv6 loopback", "http://[::1]/hook"},
			{"cloud metadata", "http://169.254.169.254/latest/meta-data/"},
			{"RFC1918", "http://10.0.0.5/hook"},
			{"localhost by name", "http://localhost:3000/hook"},
			{"kubernetes cluster domain", "http://svc.default.svc.cluster.local/hook"},
			{"localhost with a trailing dot", "http://localhost./hook"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				service, _, ctx := newService(t, false)

				// No repo.Create expectation: gomock fails the test if it is called.
				err := service.Create(ctx, workspaceID, withNode(domain.NodeTypeWebhook, tc.url))

				var validationErr domain.ValidationError
				require.True(t, errors.As(err, &validationErr), "want a ValidationError, got %v", err)
				assert.Contains(t, validationErr.Message, "node-hook", "the message names the node")
				assert.Contains(t, validationErr.Message, "WEBHOOK_DELIVERY_ALLOW_PRIVATE_HOSTS", "and how to opt out")
			})
		}
	})

	// A single-label name is how a container addresses a sibling: it is decided at
	// dial time, like everything that resolves privately. An empty or non-string
	// URL is an unfinished draft, left to fail at run time as it always has.
	t.Run("create accepts what does not name an internal target", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			url  interface{}
		}{
			{"public receiver with a token query", "https://hooks.example.com/notifuse?token=abc123"},
			{"unconfigured draft", ""},
			{"docker sibling by name", "http://n8n:5678/webhook"},
			{"non-string url", 42},
		} {
			t.Run(tc.name, func(t *testing.T) {
				service, repo, ctx := newService(t, false)
				automation := withNode(domain.NodeTypeWebhook, tc.url)
				repo.EXPECT().Create(ctx, workspaceID, automation).Return(nil)

				assert.NoError(t, service.Create(ctx, workspaceID, automation))
			})
		}
	})

	t.Run("create accepts an internal target when the deployment opts out", func(t *testing.T) {
		service, repo, ctx := newService(t, true)
		automation := withNode(domain.NodeTypeWebhook, "http://127.0.0.1:8080/hook")
		repo.EXPECT().Create(ctx, workspaceID, automation).Return(nil)

		assert.NoError(t, service.Create(ctx, workspaceID, automation))
	})

	t.Run("create ignores a url key on a node that is not a webhook", func(t *testing.T) {
		service, repo, ctx := newService(t, false)
		automation := withNode(domain.NodeTypeAddToList, "http://127.0.0.1/")
		repo.EXPECT().Create(ctx, workspaceID, automation).Return(nil)

		assert.NoError(t, service.Create(ctx, workspaceID, automation))
	})

	t.Run("update refuses an internal target among the nodes it carries", func(t *testing.T) {
		service, _, ctx := newService(t, false)
		req := decodeUpdateAutomationRequest(t, `{
			"workspace_id": "workspace-123",
			"automation": {
				"id": "auto-123",
				"workspace_id": "workspace-123",
				"name": "Pointed inward",
				"status": "draft",
				"list_id": "list-123",
				"trigger": {"event_kind": "email.opened", "frequency": "once"},
				"root_node_id": "node-root",
				"nodes": [
					{"id": "node-root", "automation_id": "auto-123", "type": "trigger", "config": {}, "next_node_id": "node-hook"},
					{"id": "node-hook", "automation_id": "auto-123", "type": "webhook", "config": {"url": "http://10.0.0.5/hook"}}
				]
			}
		}`)
		require.NoError(t, req.Validate())

		// No GetByID or UpdateIfStatus expectation: the check runs before the stored
		// row is read, so gomock fails the test if either is called.
		err := service.Update(ctx, workspaceID, req.Automation)

		var validationErr domain.ValidationError
		require.True(t, errors.As(err, &validationErr), "want a ValidationError, got %v", err)
		assert.Contains(t, validationErr.Message, "node-hook")
	})

	// A rename that leaves the workflow out keeps the stored nodes, and must not be
	// refused for a URL saved before the guard existed: the dial-time guard is what
	// stops that one, and blocking the rename would protect nothing.
	t.Run("update that omits nodes does not re-check the stored workflow", func(t *testing.T) {
		service, repo, ctx := newService(t, false)
		req := decodeUpdateAutomationRequest(t, `{
			"workspace_id": "workspace-123",
			"automation": {
				"id": "auto-123",
				"workspace_id": "workspace-123",
				"name": "Renamed",
				"status": "draft",
				"list_id": "list-123",
				"trigger": {"event_kind": "email.opened", "frequency": "once"}
			}
		}`)
		require.Nil(t, req.Automation.Nodes, "the request must carry no nodes, or this proves nothing")

		repo.EXPECT().GetByID(ctx, workspaceID, "auto-123").Return(withNode(domain.NodeTypeWebhook, "http://10.0.0.5/hook"), nil)
		var persisted *domain.Automation
		repo.EXPECT().
			UpdateIfStatus(ctx, workspaceID, gomock.Any(), domain.AutomationStatusDraft).
			DoAndReturn(func(_ context.Context, _ string, a *domain.Automation, _ domain.AutomationStatus) (bool, error) {
				persisted = a
				return true, nil
			})

		require.NoError(t, service.Update(ctx, workspaceID, req.Automation))

		require.NotNil(t, persisted)
		require.Len(t, persisted.Nodes, 2)
		assert.Equal(t, "http://10.0.0.5/hook", persisted.Nodes[1].Config["url"])
		assert.Equal(t, "Renamed", persisted.Name)
	})

	// The stored nodes are validated again with the rename: one the save rule refuses is a
	// request to fix, answered with its reason, not a server failure.
	t.Run("update that omits nodes refuses a stored node the save rules refuse, as a validation error", func(t *testing.T) {
		service, repo, ctx := newService(t, false)
		req := decodeUpdateAutomationRequest(t, `{
			"workspace_id": "workspace-123",
			"automation": {
				"id": "auto-123",
				"workspace_id": "workspace-123",
				"name": "Renamed",
				"status": "draft",
				"list_id": "list-123",
				"trigger": {"event_kind": "email.opened", "frequency": "once"}
			}
		}`)
		stored := withNode(domain.NodeTypeFilter, nil)
		stored.Nodes[1].Config = map[string]interface{}{"conditions": map[string]interface{}{
			"kind": "leaf",
			"leaf": map[string]interface{}{"source": "companies", "company": map[string]interface{}{
				"operator": "in", "scope": "any",
				"filters": []interface{}{map[string]interface{}{
					"field_name": "domain", "field_type": "string", "operator": "equals", "string_values": []interface{}{"not a domain"},
				}},
			}},
		}}
		repo.EXPECT().GetByID(ctx, workspaceID, "auto-123").Return(stored, nil)

		err := service.Update(ctx, workspaceID, req.Automation)
		var validationErr domain.ValidationError
		require.True(t, errors.As(err, &validationErr), "want a ValidationError, got %v", err)
		assert.Contains(t, validationErr.Message, "invalid company condition")
	})
}

func decodeUpdateAutomationRequest(t *testing.T, body string) *domain.UpdateAutomationRequest {
	t.Helper()
	var req domain.UpdateAutomationRequest
	require.NoError(t, json.Unmarshal([]byte(body), &req))
	return &req
}

// TestAutomationService_Update_OmittedNodesKeepTheStoredWorkflow covers a body that says
// nothing about the workflow. automations.update rewrites the whole row, and Validate skips
// the root-node check when the set is empty, so such a body is accepted and stores an
// automation with no steps — while a live one keeps enrolling contacts into a journey that
// has nothing to run. Nodes live only in that row, so nothing can put them back.
func TestAutomationService_Update_OmittedNodesKeepTheStoredWorkflow(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockRepo := mocks.NewMockAutomationRepository(ctrl)
	mockAuthService := mocks.NewMockAuthService(ctrl)
	mockLogger := pkgmocks.NewMockLogger(ctrl)

	service := NewAutomationService(mockRepo, mocks.NewMockContactRepository(ctrl), mockAuthService, mockLogger, false)

	ctx := context.Background()
	workspaceID := "workspace-123"

	// A rename, hand-written against the documented shape. Everything Validate insists on
	// is here — id, name, status, trigger — which is why it reaches the write at all.
	const renameBody = `{
		"workspace_id": "workspace-123",
		"automation": {
			"id": "auto-123",
			"workspace_id": "workspace-123",
			"name": "Renamed from a script",
			"status": "draft",
			"list_id": "list-123",
			"trigger": {"event_kind": "email.opened", "frequency": "once"}
		}
	}`

	storedWithWorkflow := func() *domain.Automation {
		stored := createTestAutomationService("auto-123", workspaceID)
		stored.Nodes = []*domain.AutomationNode{
			createTestAutomationNodeService("node-root", "auto-123", domain.NodeTypeEmail),
			createTestAutomationNodeService("node-2", "auto-123", domain.NodeTypeDelay),
		}
		stored.RootNodeID = "node-root"
		return stored
	}

	userWorkspace := func() *domain.UserWorkspace {
		return &domain.UserWorkspace{
			UserID:      "user-123",
			WorkspaceID: workspaceID,
			Role:        "admin",
			Permissions: domain.FullPermissions,
		}
	}

	t.Run("a body with no nodes key keeps the stored workflow", func(t *testing.T) {
		req := decodeUpdateAutomationRequest(t, renameBody)
		require.NoError(t, req.Validate(), "the body is accepted as it stands: the root-node check is skipped for an empty set")
		require.Nil(t, req.Automation.Nodes, "the request must carry no nodes, or this proves nothing")

		mockAuthService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(ctx, &domain.User{}, userWorkspace(), nil)
		mockRepo.EXPECT().GetByID(ctx, workspaceID, "auto-123").Return(storedWithWorkflow(), nil)

		var persisted *domain.Automation
		mockRepo.EXPECT().
			UpdateIfStatus(ctx, workspaceID, gomock.Any(), domain.AutomationStatusDraft).
			DoAndReturn(func(_ context.Context, _ string, a *domain.Automation, _ domain.AutomationStatus) (bool, error) {
				persisted = a
				return true, nil
			})

		require.NoError(t, service.Update(ctx, workspaceID, req.Automation))

		// Against literals, not against the fixture: the preserved slice is the stored
		// one, so comparing it to the fixture's would compare it to itself.
		require.NotNil(t, persisted)
		require.Len(t, persisted.Nodes, 2)
		assert.Equal(t, "node-root", persisted.Nodes[0].ID)
		assert.Equal(t, "node-2", persisted.Nodes[1].ID)
		assert.Equal(t, "node-root", persisted.RootNodeID)
		assert.Equal(t, "Renamed from a script", persisted.Name, "the edit the caller did ask for must still land")
	})

	t.Run("an explicitly empty nodes array still clears the workflow", func(t *testing.T) {
		body := `{
			"workspace_id": "workspace-123",
			"automation": {
				"id": "auto-123",
				"workspace_id": "workspace-123",
				"name": "Emptied on purpose",
				"status": "draft",
				"list_id": "list-123",
				"root_node_id": "",
				"nodes": [],
				"trigger": {"event_kind": "email.opened", "frequency": "once"}
			}
		}`
		req := decodeUpdateAutomationRequest(t, body)
		require.NoError(t, req.Validate())
		require.NotNil(t, req.Automation.Nodes, "an empty array must decode to a non-nil slice, which is what separates it from an absent key")

		mockAuthService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(ctx, &domain.User{}, userWorkspace(), nil)
		mockRepo.EXPECT().GetByID(ctx, workspaceID, "auto-123").Return(storedWithWorkflow(), nil)

		var persisted *domain.Automation
		mockRepo.EXPECT().
			UpdateIfStatus(ctx, workspaceID, gomock.Any(), domain.AutomationStatusDraft).
			DoAndReturn(func(_ context.Context, _ string, a *domain.Automation, _ domain.AutomationStatus) (bool, error) {
				persisted = a
				return true, nil
			})

		require.NoError(t, service.Update(ctx, workspaceID, req.Automation))

		require.NotNil(t, persisted)
		assert.Empty(t, persisted.Nodes, "deleting the whole workflow stays expressible")
	})

	// The list-less check ran against the request's own (empty) node set, so preserving the
	// stored nodes afterwards could slip email nodes into an automation with no list —
	// exactly what that check exists to prevent.
	t.Run("preserved email nodes are still checked against a removed list_id", func(t *testing.T) {
		body := `{
			"workspace_id": "workspace-123",
			"automation": {
				"id": "auto-123",
				"workspace_id": "workspace-123",
				"name": "List removed from a script",
				"status": "draft",
				"list_id": "",
				"trigger": {"event_kind": "email.opened", "frequency": "once"}
			}
		}`
		req := decodeUpdateAutomationRequest(t, body)
		require.NoError(t, req.Validate())

		mockAuthService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(ctx, &domain.User{}, userWorkspace(), nil)
		mockRepo.EXPECT().GetByID(ctx, workspaceID, "auto-123").Return(storedWithWorkflow(), nil)
		mockRepo.EXPECT().UpdateIfStatus(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)

		err := service.Update(ctx, workspaceID, req.Automation)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "cannot remove list_id from automation with email nodes")
	})
}

func TestAutomationService_Delete(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockRepo := mocks.NewMockAutomationRepository(ctrl)
	mockAuthService := mocks.NewMockAuthService(ctrl)
	mockLogger := pkgmocks.NewMockLogger(ctrl)

	service := NewAutomationService(mockRepo, mocks.NewMockContactRepository(ctrl), mockAuthService, mockLogger, false)

	ctx := context.Background()
	workspaceID := "workspace-123"
	automationID := "auto-123"

	t.Run("successful delete draft automation", func(t *testing.T) {
		userWorkspace := &domain.UserWorkspace{
			UserID:      "user-123",
			WorkspaceID: workspaceID,
			Role:        "admin",
			Permissions: domain.FullPermissions,
		}

		mockAuthService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		// Repository handles soft-delete directly (no GetByID needed anymore)
		mockRepo.EXPECT().Delete(ctx, workspaceID, automationID).Return(nil)

		err := service.Delete(ctx, workspaceID, automationID)
		assert.NoError(t, err)
	})

	t.Run("successful delete live automation", func(t *testing.T) {
		// Live automations can now be deleted - repository handles trigger removal
		userWorkspace := &domain.UserWorkspace{
			UserID:      "user-123",
			WorkspaceID: workspaceID,
			Role:        "admin",
			Permissions: domain.FullPermissions,
		}

		mockAuthService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockRepo.EXPECT().Delete(ctx, workspaceID, automationID).Return(nil)

		err := service.Delete(ctx, workspaceID, automationID)
		assert.NoError(t, err)
	})

	t.Run("authentication failure", func(t *testing.T) {
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(ctx, nil, nil, errors.New("auth error"))

		err := service.Delete(ctx, workspaceID, automationID)
		assert.Error(t, err)
	})

	t.Run("delete repository error", func(t *testing.T) {
		userWorkspace := &domain.UserWorkspace{
			UserID:      "user-123",
			WorkspaceID: workspaceID,
			Role:        "admin",
			Permissions: domain.FullPermissions,
		}

		mockAuthService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockRepo.EXPECT().Delete(ctx, workspaceID, automationID).Return(errors.New("delete failed"))
		mockLogger.EXPECT().WithField("automation_id", automationID).Return(mockLogger)
		mockLogger.EXPECT().Error(gomock.Any())

		err := service.Delete(ctx, workspaceID, automationID)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "failed to delete automation")
	})
}

func TestAutomationService_Activate(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockRepo := mocks.NewMockAutomationRepository(ctrl)
	mockAuthService := mocks.NewMockAuthService(ctrl)
	mockLogger := pkgmocks.NewMockLogger(ctrl)

	service := NewAutomationService(mockRepo, mocks.NewMockContactRepository(ctrl), mockAuthService, mockLogger, false)

	ctx := context.Background()
	workspaceID := "workspace-123"
	automationID := "auto-123"

	t.Run("successful activate", func(t *testing.T) {
		userWorkspace := &domain.UserWorkspace{
			UserID:      "user-123",
			WorkspaceID: workspaceID,
			Role:        "admin",
			Permissions: domain.FullPermissions,
		}
		// Mock that automation is in draft status
		existingAutomation := createTestAutomationService(automationID, workspaceID)
		existingAutomation.Status = domain.AutomationStatusDraft

		mockAuthService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockRepo.EXPECT().GetByID(ctx, workspaceID, automationID).Return(existingAutomation, nil)
		mockRepo.EXPECT().UpdateIfStatus(ctx, workspaceID, gomock.Any(), domain.AutomationStatusDraft).Return(true, nil)
		mockRepo.EXPECT().CreateAutomationTrigger(ctx, workspaceID, gomock.Any()).Return(nil)

		err := service.Activate(ctx, workspaceID, automationID)
		assert.NoError(t, err)
	})

	t.Run("already live", func(t *testing.T) {
		userWorkspace := &domain.UserWorkspace{
			UserID:      "user-123",
			WorkspaceID: workspaceID,
			Role:        "admin",
			Permissions: domain.FullPermissions,
		}
		existingAutomation := createTestAutomationService(automationID, workspaceID)
		existingAutomation.Status = domain.AutomationStatusLive

		mockAuthService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockRepo.EXPECT().GetByID(ctx, workspaceID, automationID).Return(existingAutomation, nil)

		err := service.Activate(ctx, workspaceID, automationID)
		requireInvalidState(t, err, "automation", automationID, "activate", string(domain.AutomationStatusLive))
	})

	t.Run("email nodes with no list_id - rejected", func(t *testing.T) {
		userWorkspace := &domain.UserWorkspace{
			UserID:      "user-123",
			WorkspaceID: workspaceID,
			Role:        "admin",
			Permissions: domain.FullPermissions,
		}
		existingAutomation := createTestAutomationService(automationID, workspaceID)
		existingAutomation.Status = domain.AutomationStatusDraft
		existingAutomation.ListID = "" // No list_id
		existingAutomation.Nodes = []*domain.AutomationNode{
			createTestAutomationNodeService("node-1", automationID, domain.NodeTypeEmail),
		}
		existingAutomation.RootNodeID = "node-1" // Must reference a valid node

		mockAuthService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockRepo.EXPECT().GetByID(ctx, workspaceID, automationID).Return(existingAutomation, nil)

		err := service.Activate(ctx, workspaceID, automationID)
		requireValidationError(t, err, "cannot activate automation with email nodes when list_id is not set")
	})

	t.Run("email nodes with list_id - allowed", func(t *testing.T) {
		userWorkspace := &domain.UserWorkspace{
			UserID:      "user-123",
			WorkspaceID: workspaceID,
			Role:        "admin",
			Permissions: domain.FullPermissions,
		}
		existingAutomation := createTestAutomationService(automationID, workspaceID)
		existingAutomation.Status = domain.AutomationStatusDraft
		existingAutomation.ListID = "list-123" // Has list_id

		mockAuthService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockRepo.EXPECT().GetByID(ctx, workspaceID, automationID).Return(existingAutomation, nil)
		mockRepo.EXPECT().UpdateIfStatus(ctx, workspaceID, gomock.Any(), domain.AutomationStatusDraft).Return(true, nil)
		mockRepo.EXPECT().CreateAutomationTrigger(ctx, workspaceID, gomock.Any()).Return(nil)

		err := service.Activate(ctx, workspaceID, automationID)
		assert.NoError(t, err)
	})

	t.Run("no email nodes with no list_id - allowed", func(t *testing.T) {
		userWorkspace := &domain.UserWorkspace{
			UserID:      "user-123",
			WorkspaceID: workspaceID,
			Role:        "admin",
			Permissions: domain.FullPermissions,
		}
		existingAutomation := createTestAutomationService(automationID, workspaceID)
		existingAutomation.Status = domain.AutomationStatusDraft
		existingAutomation.ListID = "" // No list_id
		existingAutomation.Nodes = []*domain.AutomationNode{
			createTestAutomationNodeService("node-1", automationID, domain.NodeTypeDelay),
		}
		existingAutomation.RootNodeID = "node-1" // Must reference a valid node

		mockAuthService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockRepo.EXPECT().GetByID(ctx, workspaceID, automationID).Return(existingAutomation, nil)
		mockRepo.EXPECT().UpdateIfStatus(ctx, workspaceID, gomock.Any(), domain.AutomationStatusDraft).Return(true, nil)
		mockRepo.EXPECT().CreateAutomationTrigger(ctx, workspaceID, gomock.Any()).Return(nil)

		err := service.Activate(ctx, workspaceID, automationID)
		assert.NoError(t, err)
	})

	t.Run("trigger creation failure rolls a paused automation back to paused", func(t *testing.T) {
		userWorkspace := &domain.UserWorkspace{
			UserID:      "user-123",
			WorkspaceID: workspaceID,
			Role:        "admin",
			Permissions: domain.FullPermissions,
		}
		existingAutomation := createTestAutomationService(automationID, workspaceID)
		existingAutomation.Status = domain.AutomationStatusPaused

		var writtenStatuses []domain.AutomationStatus
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockRepo.EXPECT().GetByID(ctx, workspaceID, automationID).Return(existingAutomation, nil)
		mockRepo.EXPECT().UpdateIfStatus(gomock.Any(), workspaceID, gomock.Any(), gomock.Any()).
			DoAndReturn(func(_ context.Context, _ string, a *domain.Automation, _ domain.AutomationStatus) (bool, error) {
				writtenStatuses = append(writtenStatuses, a.Status)
				return true, nil
			})
		mockRepo.EXPECT().Update(gomock.Any(), workspaceID, gomock.Any()).
			DoAndReturn(func(_ context.Context, _ string, a *domain.Automation) error {
				writtenStatuses = append(writtenStatuses, a.Status)
				return nil
			})
		mockRepo.EXPECT().CreateAutomationTrigger(ctx, workspaceID, gomock.Any()).Return(errors.New("cannot use subquery in trigger WHEN condition"))

		err := service.Activate(ctx, workspaceID, automationID)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "failed to create automation trigger")
		assert.Equal(t, []domain.AutomationStatus{domain.AutomationStatusLive, domain.AutomationStatusPaused}, writtenStatuses)
		assert.Equal(t, domain.AutomationStatusPaused, existingAutomation.Status)
	})

	t.Run("trigger creation failure rolls a draft automation back to draft", func(t *testing.T) {
		userWorkspace := &domain.UserWorkspace{
			UserID:      "user-123",
			WorkspaceID: workspaceID,
			Role:        "admin",
			Permissions: domain.FullPermissions,
		}
		existingAutomation := createTestAutomationService(automationID, workspaceID)
		existingAutomation.Status = domain.AutomationStatusDraft

		var writtenStatuses []domain.AutomationStatus
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockRepo.EXPECT().GetByID(ctx, workspaceID, automationID).Return(existingAutomation, nil)
		mockRepo.EXPECT().UpdateIfStatus(gomock.Any(), workspaceID, gomock.Any(), gomock.Any()).
			DoAndReturn(func(_ context.Context, _ string, a *domain.Automation, _ domain.AutomationStatus) (bool, error) {
				writtenStatuses = append(writtenStatuses, a.Status)
				return true, nil
			})
		mockRepo.EXPECT().Update(gomock.Any(), workspaceID, gomock.Any()).
			DoAndReturn(func(_ context.Context, _ string, a *domain.Automation) error {
				writtenStatuses = append(writtenStatuses, a.Status)
				return nil
			})
		mockRepo.EXPECT().CreateAutomationTrigger(ctx, workspaceID, gomock.Any()).Return(errors.New("trigger install failed"))

		err := service.Activate(ctx, workspaceID, automationID)
		assert.Error(t, err)
		assert.Equal(t, []domain.AutomationStatus{domain.AutomationStatusLive, domain.AutomationStatusDraft}, writtenStatuses)
		assert.Equal(t, domain.AutomationStatusDraft, existingAutomation.Status)
	})

	t.Run("stored automation that fails validation is refused before any DDL", func(t *testing.T) {
		userWorkspace := &domain.UserWorkspace{
			UserID:      "user-123",
			WorkspaceID: workspaceID,
			Role:        "admin",
			Permissions: domain.FullPermissions,
		}
		existingAutomation := createTestAutomationService(automationID, workspaceID)
		existingAutomation.Status = domain.AutomationStatusDraft
		// A leaf node carrying no leaf payload: storable, but the generator would
		// dereference it while compiling the guard.
		existingAutomation.Trigger.Conditions = &domain.TreeNode{Kind: "leaf"}

		mockAuthService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockRepo.EXPECT().GetByID(ctx, workspaceID, automationID).Return(existingAutomation, nil)
		mockRepo.EXPECT().CreateAutomationTrigger(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
		mockRepo.EXPECT().Update(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
		mockRepo.EXPECT().UpdateIfStatus(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)

		err := service.Activate(ctx, workspaceID, automationID)
		assert.Error(t, err)

		var conditionErr *domain.TriggerConditionError
		assert.True(t, errors.As(err, &conditionErr), "an unusable stored configuration is a 400, not a 500")
		assert.Contains(t, err.Error(), "invalid trigger conditions")
		assert.Equal(t, domain.AutomationStatusDraft, existingAutomation.Status)
	})
}

func TestAutomationService_TriggerInputsChanged(t *testing.T) {
	t.Run("identical automations", func(t *testing.T) {
		existing := createTestAutomationService("auto-123", "workspace-123")
		updated := createTestAutomationService("auto-123", "workspace-123")

		assert.False(t, triggerInputsChanged(existing, updated))
	})

	t.Run("root node changed", func(t *testing.T) {
		existing := createTestAutomationService("auto-123", "workspace-123")
		updated := createTestAutomationService("auto-123", "workspace-123")
		updated.RootNodeID = "node-other"

		assert.True(t, triggerInputsChanged(existing, updated))
	})

	t.Run("event kind changed", func(t *testing.T) {
		existing := createTestAutomationService("auto-123", "workspace-123")
		updated := createTestAutomationService("auto-123", "workspace-123")
		updated.Trigger.EventKind = "email.clicked"

		assert.True(t, triggerInputsChanged(existing, updated))
	})

	t.Run("conditions changed", func(t *testing.T) {
		existing := createTestAutomationService("auto-123", "workspace-123")
		existing.Trigger.Conditions = testTriggerConditionsService("country", "US")
		updated := createTestAutomationService("auto-123", "workspace-123")
		updated.Trigger.Conditions = testTriggerConditionsService("country", "FR")

		assert.True(t, triggerInputsChanged(existing, updated))
	})

	t.Run("conditions removed", func(t *testing.T) {
		existing := createTestAutomationService("auto-123", "workspace-123")
		existing.Trigger.Conditions = testTriggerConditionsService("country", "US")
		updated := createTestAutomationService("auto-123", "workspace-123")

		assert.True(t, triggerInputsChanged(existing, updated))
	})

	t.Run("field the generator does not read", func(t *testing.T) {
		// Renaming a live automation must not cost an ACCESS EXCLUSIVE lock on
		// contact_timeline.
		existing := createTestAutomationService("auto-123", "workspace-123")
		updated := createTestAutomationService("auto-123", "workspace-123")
		updated.Name = "Renamed"
		updated.Stats = &domain.AutomationStats{Enrolled: 42}

		assert.False(t, triggerInputsChanged(existing, updated))
	})
}

func TestAutomationService_Pause(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockRepo := mocks.NewMockAutomationRepository(ctrl)
	mockAuthService := mocks.NewMockAuthService(ctrl)
	mockLogger := pkgmocks.NewMockLogger(ctrl)

	service := NewAutomationService(mockRepo, mocks.NewMockContactRepository(ctrl), mockAuthService, mockLogger, false)

	ctx := context.Background()
	workspaceID := "workspace-123"
	automationID := "auto-123"

	t.Run("successful pause", func(t *testing.T) {
		userWorkspace := &domain.UserWorkspace{
			UserID:      "user-123",
			WorkspaceID: workspaceID,
			Role:        "admin",
			Permissions: domain.FullPermissions,
		}
		// Mock that automation is in live status
		existingAutomation := createTestAutomationService(automationID, workspaceID)
		existingAutomation.Status = domain.AutomationStatusLive

		mockAuthService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockRepo.EXPECT().GetByID(ctx, workspaceID, automationID).Return(existingAutomation, nil)
		mockRepo.EXPECT().UpdateIfStatus(ctx, workspaceID, gomock.Any(), domain.AutomationStatusLive).Return(true, nil)
		// Detached: the drop must not be cancelled by the disconnect it exists to survive.
		mockRepo.EXPECT().DropAutomationTrigger(gomock.Not(gomock.Eq(ctx)), workspaceID, automationID).Return(nil)

		err := service.Pause(ctx, workspaceID, automationID)
		assert.NoError(t, err)
	})

	t.Run("not live", func(t *testing.T) {
		userWorkspace := &domain.UserWorkspace{
			UserID:      "user-123",
			WorkspaceID: workspaceID,
			Role:        "admin",
			Permissions: domain.FullPermissions,
		}
		existingAutomation := createTestAutomationService(automationID, workspaceID)
		existingAutomation.Status = domain.AutomationStatusDraft

		mockAuthService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockRepo.EXPECT().GetByID(ctx, workspaceID, automationID).Return(existingAutomation, nil)

		err := service.Pause(ctx, workspaceID, automationID)
		requireInvalidState(t, err, "automation", automationID, "pause", string(domain.AutomationStatusDraft))
	})
}

func TestAutomationService_GetContactNodeExecutions(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockRepo := mocks.NewMockAutomationRepository(ctrl)
	mockAuthService := mocks.NewMockAuthService(ctrl)
	mockLogger := pkgmocks.NewMockLogger(ctrl)

	service := NewAutomationService(mockRepo, mocks.NewMockContactRepository(ctrl), mockAuthService, mockLogger, false)

	ctx := context.Background()
	workspaceID := "workspace-123"
	automationID := "auto-123"
	email := "test@example.com"

	t.Run("successful get contact node executions", func(t *testing.T) {
		contactAutomation := &domain.ContactAutomation{
			ID:           "ca-123",
			AutomationID: automationID,
			ContactID:    testContactIDFor(email),
			ContactEmail: email,
			Status:       domain.ContactAutomationStatusActive,
		}
		nodeExecutions := []*domain.NodeExecution{
			{
				ID:                  "entry-1",
				ContactAutomationID: "ca-123",
				NodeID:              "node-1",
				NodeType:            domain.NodeTypeTrigger,
				Action:              domain.NodeActionEntered,
			},
		}

		userWorkspace := &domain.UserWorkspace{
			UserID:      "user-123",
			WorkspaceID: workspaceID,
			Role:        "admin",
			Permissions: domain.FullPermissions,
		}
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockRepo.EXPECT().GetByID(ctx, workspaceID, automationID).Return(createTestAutomationService(automationID, workspaceID), nil)
		mockRepo.EXPECT().GetContactAutomationByContact(ctx, workspaceID, automationID, email).Return(contactAutomation, nil)
		mockRepo.EXPECT().GetNodeExecutions(ctx, workspaceID, "ca-123").Return(nodeExecutions, nil)

		ca, entries, err := service.GetContactNodeExecutions(ctx, workspaceID, automationID, domain.ContactDesignation{Email: email})
		assert.NoError(t, err)
		assert.NotNil(t, ca)
		assert.Equal(t, email, ca.ContactEmail)
		assert.Len(t, entries, 1)
	})

	t.Run("authentication failure", func(t *testing.T) {
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(ctx, nil, nil, errors.New("auth error"))

		ca, entries, err := service.GetContactNodeExecutions(ctx, workspaceID, automationID, domain.ContactDesignation{Email: email})
		assert.Error(t, err)
		assert.Nil(t, ca)
		assert.Nil(t, entries)
	})

	t.Run("contact automation not found", func(t *testing.T) {
		userWorkspace := &domain.UserWorkspace{
			UserID:      "user-123",
			WorkspaceID: workspaceID,
			Role:        "admin",
			Permissions: domain.FullPermissions,
		}
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockRepo.EXPECT().GetByID(ctx, workspaceID, automationID).Return(createTestAutomationService(automationID, workspaceID), nil)
		mockRepo.EXPECT().GetContactAutomationByContact(ctx, workspaceID, automationID, email).
			Return(nil, &domain.ErrNotFound{Entity: "contact_automation", ID: email})

		ca, entries, err := service.GetContactNodeExecutions(ctx, workspaceID, automationID, domain.ContactDesignation{Email: email})
		assert.Nil(t, ca)
		assert.Nil(t, entries)
		requireNotFound(t, err, "contact_automation", email)
	})

	// By contact id, the contact must exist; its journey is then read by that id.
	t.Run("a contact id designates the contact", func(t *testing.T) {
		contactID := testContactIDFor(email)
		svc, repo, contactRepo, auth := newNodeExecutionsService(t)
		auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).
			Return(ctx, &domain.User{}, automationTransitionUserWorkspace(workspaceID), nil)
		repo.EXPECT().GetByID(ctx, workspaceID, automationID).Return(createTestAutomationService(automationID, workspaceID), nil)
		contactRepo.EXPECT().GetContactByID(ctx, workspaceID, contactID).Return(&domain.Contact{ID: contactID, Email: email}, nil)
		repo.EXPECT().GetContactAutomationByContact(ctx, workspaceID, automationID, contactID).
			Return(&domain.ContactAutomation{ID: "ca-123", ContactID: contactID, ContactEmail: email}, nil)
		repo.EXPECT().GetNodeExecutions(ctx, workspaceID, "ca-123").Return(nil, nil)

		ca, _, err := svc.GetContactNodeExecutions(ctx, workspaceID, automationID, domain.ContactDesignation{ContactID: contactID})
		require.NoError(t, err)
		assert.Equal(t, contactID, ca.ContactID)
	})

	t.Run("a contact id nobody has is not found, and no journey is read", func(t *testing.T) {
		contactID := testContactIDFor(email)
		svc, repo, contactRepo, auth := newNodeExecutionsService(t)
		auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).
			Return(ctx, &domain.User{}, automationTransitionUserWorkspace(workspaceID), nil)
		repo.EXPECT().GetByID(ctx, workspaceID, automationID).Return(createTestAutomationService(automationID, workspaceID), nil)
		contactRepo.EXPECT().GetContactByID(ctx, workspaceID, contactID).Return(nil, domain.ErrContactNotFound)

		_, _, err := svc.GetContactNodeExecutions(ctx, workspaceID, automationID, domain.ContactDesignation{ContactID: contactID})
		require.ErrorIs(t, err, domain.ErrContactNotFound)
	})

	t.Run("a contact id given with an email its contact does not hold is a conflict", func(t *testing.T) {
		contactID := testContactIDFor(email)
		svc, repo, contactRepo, auth := newNodeExecutionsService(t)
		auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).
			Return(ctx, &domain.User{}, automationTransitionUserWorkspace(workspaceID), nil)
		repo.EXPECT().GetByID(ctx, workspaceID, automationID).Return(createTestAutomationService(automationID, workspaceID), nil)
		contactRepo.EXPECT().GetContactByID(ctx, workspaceID, contactID).Return(&domain.Contact{ID: contactID, Email: email}, nil)

		_, _, err := svc.GetContactNodeExecutions(ctx, workspaceID, automationID,
			domain.ContactDesignation{ContactID: contactID, Email: "other@example.com"})
		var conflict *domain.ErrContactIdentityConflict
		require.ErrorAs(t, err, &conflict)
	})

	// An unknown or deleted automation (GetByID excludes deleted ones) is not found before any
	// journey is read: the journeys a deleted automation left behind are not served.
	t.Run("unknown or deleted automation", func(t *testing.T) {
		userWorkspace := &domain.UserWorkspace{
			UserID:      "user-123",
			WorkspaceID: workspaceID,
			Role:        "admin",
			Permissions: domain.FullPermissions,
		}
		mockAuthService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(ctx, &domain.User{}, userWorkspace, nil)
		mockRepo.EXPECT().GetByID(ctx, workspaceID, automationID).
			Return(nil, &domain.ErrNotFound{Entity: "automation", ID: automationID})
		mockRepo.EXPECT().GetContactAutomationByContact(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)

		ca, entries, err := service.GetContactNodeExecutions(ctx, workspaceID, automationID, domain.ContactDesignation{Email: email})
		assert.Nil(t, ca)
		assert.Nil(t, entries)
		requireNotFound(t, err, "automation", automationID)
	})
}

// newNodeExecutionsService gives a subtest its own strict mocks: a journey read the service
// must not make fails the test.
func newNodeExecutionsService(t *testing.T) (*AutomationService, *mocks.MockAutomationRepository, *mocks.MockContactRepository, *mocks.MockAuthService) {
	t.Helper()
	ctrl := gomock.NewController(t)
	t.Cleanup(ctrl.Finish)

	repo := mocks.NewMockAutomationRepository(ctrl)
	contactRepo := mocks.NewMockContactRepository(ctrl)
	auth := mocks.NewMockAuthService(ctrl)
	return NewAutomationService(repo, contactRepo, auth, pkgmocks.NewMockLogger(ctrl), false), repo, contactRepo, auth
}

// newAutomationTransitionMocks gives each subtest its own controller so an expectation set
// for one interleaving cannot be satisfied by another subtest's call.
func newAutomationTransitionMocks(t *testing.T) (*AutomationService, *mocks.MockAutomationRepository, *mocks.MockAuthService, *pkgmocks.MockLogger) {
	t.Helper()
	ctrl := gomock.NewController(t)
	t.Cleanup(ctrl.Finish)

	repo := mocks.NewMockAutomationRepository(ctrl)
	auth := mocks.NewMockAuthService(ctrl)
	log := pkgmocks.NewMockLogger(ctrl)
	return NewAutomationService(repo, mocks.NewMockContactRepository(ctrl), auth, log, false), repo, auth, log
}

func automationTransitionUserWorkspace(workspaceID string) *domain.UserWorkspace {
	return &domain.UserWorkspace{
		UserID:      "user-123",
		WorkspaceID: workspaceID,
		Role:        "admin",
		Permissions: domain.FullPermissions,
	}
}

// Pause has to fail toward "paused with a trigger still installed", never toward "live with
// no trigger". The first is inert — automation_enroll_contact refuses to enrol for a non-live
// automation — and a retry repairs it. The second shows a Live badge, enrols nobody, and
// nothing in the product ever detects or repairs it.
func TestAutomationService_Pause_OrderingAndCompensation(t *testing.T) {
	workspaceID := "workspace-123"
	automationID := "auto-123"

	t.Run("writes the paused status before dropping the trigger", func(t *testing.T) {
		svc, repo, auth, _ := newAutomationTransitionMocks(t)
		ctx := context.Background()

		stored := createTestAutomationService(automationID, workspaceID)
		stored.Status = domain.AutomationStatusLive

		auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).
			Return(ctx, &domain.User{}, automationTransitionUserWorkspace(workspaceID), nil)
		repo.EXPECT().GetByID(ctx, workspaceID, automationID).Return(stored, nil)

		statusWrite := repo.EXPECT().
			UpdateIfStatus(gomock.Any(), workspaceID, gomock.Any(), domain.AutomationStatusLive).
			DoAndReturn(func(_ context.Context, _ string, saved *domain.Automation, _ domain.AutomationStatus) (bool, error) {
				assert.Equal(t, domain.AutomationStatusPaused, saved.Status)
				return true, nil
			})
		dropTrigger := repo.EXPECT().DropAutomationTrigger(gomock.Any(), workspaceID, automationID).Return(nil)
		gomock.InOrder(statusWrite, dropTrigger)

		assert.NoError(t, svc.Pause(ctx, workspaceID, automationID))
	})

	// The drop is the only DDL path with no lock_timeout, so it can block on a busy
	// contact_timeline for longer than the browser waits. If it inherited the request
	// context, the disconnect would cancel the very drop the pause exists to perform.
	t.Run("drops the trigger on a context detached from the caller's", func(t *testing.T) {
		svc, repo, auth, _ := newAutomationTransitionMocks(t)
		reqCtx, cancel := context.WithCancel(context.Background())
		defer cancel()

		stored := createTestAutomationService(automationID, workspaceID)
		stored.Status = domain.AutomationStatusLive

		auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).
			Return(reqCtx, &domain.User{}, automationTransitionUserWorkspace(workspaceID), nil)
		repo.EXPECT().GetByID(reqCtx, workspaceID, automationID).Return(stored, nil)
		repo.EXPECT().UpdateIfStatus(reqCtx, workspaceID, gomock.Any(), domain.AutomationStatusLive).
			DoAndReturn(func(_ context.Context, _ string, _ *domain.Automation, _ domain.AutomationStatus) (bool, error) {
				cancel() // the admin's browser gives up between the two writes
				return true, nil
			})
		repo.EXPECT().DropAutomationTrigger(gomock.Not(gomock.Eq(reqCtx)), workspaceID, automationID).
			DoAndReturn(func(dropCtx context.Context, _, _ string) error {
				assert.NoError(t, dropCtx.Err(), "the drop must not inherit the cancelled request context")
				return nil
			})

		assert.NoError(t, svc.Pause(reqCtx, workspaceID, automationID))
	})

	// The repair path for the state this ordering can leave behind. Without it the orphan
	// trigger is undroppable: pause refuses a non-live automation, so the only way out
	// would be to activate it again first.
	t.Run("an already-paused automation has its trigger dropped without a second write", func(t *testing.T) {
		svc, repo, auth, _ := newAutomationTransitionMocks(t)
		ctx := context.Background()

		stored := createTestAutomationService(automationID, workspaceID)
		stored.Status = domain.AutomationStatusPaused

		auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).
			Return(ctx, &domain.User{}, automationTransitionUserWorkspace(workspaceID), nil)
		repo.EXPECT().GetByID(ctx, workspaceID, automationID).Return(stored, nil)
		repo.EXPECT().UpdateIfStatus(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
		repo.EXPECT().DropAutomationTrigger(gomock.Any(), workspaceID, automationID).Return(nil)

		assert.NoError(t, svc.Pause(ctx, workspaceID, automationID))
	})

	t.Run("a draft automation is still refused", func(t *testing.T) {
		svc, repo, auth, _ := newAutomationTransitionMocks(t)
		ctx := context.Background()

		stored := createTestAutomationService(automationID, workspaceID)
		stored.Status = domain.AutomationStatusDraft

		auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).
			Return(ctx, &domain.User{}, automationTransitionUserWorkspace(workspaceID), nil)
		repo.EXPECT().GetByID(ctx, workspaceID, automationID).Return(stored, nil)
		repo.EXPECT().DropAutomationTrigger(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)

		err := svc.Pause(ctx, workspaceID, automationID)
		requireInvalidState(t, err, "automation", automationID, "pause", string(domain.AutomationStatusDraft))
	})

	// The row stays paused: the scheduler and the executor both stop at it, and the leftover
	// trigger enrols nobody. Rolling the status back to live to "match" the trigger would
	// resume an automation the admin asked to stop.
	t.Run("a failed drop is reported and leaves the automation paused", func(t *testing.T) {
		svc, repo, auth, log := newAutomationTransitionMocks(t)
		ctx := context.Background()

		stored := createTestAutomationService(automationID, workspaceID)
		stored.Status = domain.AutomationStatusLive

		auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).
			Return(ctx, &domain.User{}, automationTransitionUserWorkspace(workspaceID), nil)
		repo.EXPECT().GetByID(ctx, workspaceID, automationID).Return(stored, nil)
		repo.EXPECT().UpdateIfStatus(gomock.Any(), workspaceID, gomock.Any(), domain.AutomationStatusLive).
			Return(true, nil)
		repo.EXPECT().DropAutomationTrigger(gomock.Any(), workspaceID, automationID).
			Return(errors.New("canceling statement due to lock timeout"))
		// Both fields: one database per workspace, so the automation id alone does not say
		// which database holds the orphan trigger.
		log.EXPECT().WithField("automation_id", automationID).Return(log)
		log.EXPECT().WithField("workspace_id", workspaceID).Return(log)
		log.EXPECT().Error(gomock.Any())

		err := svc.Pause(ctx, workspaceID, automationID)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "failed to drop automation trigger")
	})
}

// Every transition writes through a status predicate, so a row another admin has already
// moved is never overwritten from a stale read. Losing the race is a 409 the caller can
// retry after reloading — not a silent revert, and never DDL emitted from a stale decision.
func TestAutomationService_TransitionsRejectStaleStatus(t *testing.T) {
	workspaceID := "workspace-123"
	automationID := "auto-123"

	assertConflict := func(t *testing.T, err error) {
		t.Helper()
		assert.Error(t, err)
		var conflictErr *domain.AutomationConflictError
		assert.True(t, errors.As(err, &conflictErr), "the conflict must survive wrapping so the handler can answer 409")
		assert.Equal(t, automationID, conflictErr.AutomationID)
	}

	t.Run("update does not resurrect the status it read", func(t *testing.T) {
		svc, repo, auth, _ := newAutomationTransitionMocks(t)
		ctx := context.Background()

		automation := createTestAutomationService(automationID, workspaceID)
		automation.Trigger.Conditions = testTriggerConditionsService("country", "US")
		stored := createTestAutomationService(automationID, workspaceID)
		stored.Status = domain.AutomationStatusLive

		auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).
			Return(ctx, &domain.User{}, automationTransitionUserWorkspace(workspaceID), nil)
		repo.EXPECT().GetByID(ctx, workspaceID, automationID).Return(stored, nil)
		repo.EXPECT().UpdateIfStatus(ctx, workspaceID, automation, domain.AutomationStatusLive).
			Return(false, nil)
		// The decision to regenerate was taken from the row this write just failed to match.
		repo.EXPECT().CreateAutomationTrigger(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)

		assertConflict(t, svc.Update(ctx, workspaceID, automation))
	})

	t.Run("activate installs no trigger when the row moved under it", func(t *testing.T) {
		svc, repo, auth, _ := newAutomationTransitionMocks(t)
		ctx := context.Background()

		stored := createTestAutomationService(automationID, workspaceID)
		stored.Status = domain.AutomationStatusDraft

		auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).
			Return(ctx, &domain.User{}, automationTransitionUserWorkspace(workspaceID), nil)
		repo.EXPECT().GetByID(ctx, workspaceID, automationID).Return(stored, nil)
		repo.EXPECT().UpdateIfStatus(ctx, workspaceID, stored, domain.AutomationStatusDraft).
			Return(false, nil)
		repo.EXPECT().CreateAutomationTrigger(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)

		assertConflict(t, svc.Activate(ctx, workspaceID, automationID))
	})

	t.Run("pause drops no trigger when the row moved under it", func(t *testing.T) {
		svc, repo, auth, _ := newAutomationTransitionMocks(t)
		ctx := context.Background()

		stored := createTestAutomationService(automationID, workspaceID)
		stored.Status = domain.AutomationStatusLive

		auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).
			Return(ctx, &domain.User{}, automationTransitionUserWorkspace(workspaceID), nil)
		repo.EXPECT().GetByID(ctx, workspaceID, automationID).Return(stored, nil)
		repo.EXPECT().UpdateIfStatus(gomock.Any(), workspaceID, gomock.Any(), domain.AutomationStatusLive).
			Return(false, nil)
		// Dropping here would disarm an automation another admin has just re-armed.
		repo.EXPECT().DropAutomationTrigger(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)

		assertConflict(t, svc.Pause(ctx, workspaceID, automationID))
	})
}

// A write that would leave an automation live is refused by the repository when a list it
// requires is deleted. The refusal reaches the handler as itself, and nothing that follows a
// successful write runs: no trigger is installed or regenerated, and no compensating write
// puts anything back, because nothing was written.
func TestAutomationService_DeletedListRefusals(t *testing.T) {
	workspaceID := "workspace-123"
	automationID := "auto-123"

	refusal := domain.NewAutomationDeletedListError(automationID, []domain.ListRef{{ID: "list-123", Name: "Newsletter"}})

	sendsEmail := func(status domain.AutomationStatus) *domain.Automation {
		automation := createTestAutomationService(automationID, workspaceID)
		automation.Status = status
		automation.RootNodeID = "node-email"
		automation.Nodes = []*domain.AutomationNode{{
			ID: "node-email", AutomationID: automationID, Type: domain.NodeTypeEmail,
			Config: map[string]interface{}{"template_id": "tpl"},
		}}
		return automation
	}

	assertRefused := func(t *testing.T, err error) {
		t.Helper()
		var target *domain.AutomationDeletedListError
		require.True(t, errors.As(err, &target), "the refusal must survive wrapping so the handler can answer 400: %v", err)
		assert.Same(t, refusal, target)
	}

	for _, previous := range []domain.AutomationStatus{domain.AutomationStatusPaused, domain.AutomationStatusDraft} {
		t.Run("activating a "+string(previous)+" automation installs no trigger", func(t *testing.T) {
			svc, repo, auth, _ := newAutomationTransitionMocks(t)
			ctx := context.Background()

			stored := sendsEmail(previous)
			auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).
				Return(ctx, &domain.User{}, automationTransitionUserWorkspace(workspaceID), nil)
			repo.EXPECT().GetByID(ctx, workspaceID, automationID).Return(stored, nil)
			repo.EXPECT().UpdateIfStatus(ctx, workspaceID, gomock.Any(), previous).
				DoAndReturn(func(_ context.Context, _ string, written *domain.Automation, _ domain.AutomationStatus) (bool, error) {
					// The repository checks the lists of a write that leaves the automation
					// live, so this one has to say live.
					assert.Equal(t, domain.AutomationStatusLive, written.Status)
					return false, refusal
				})
			repo.EXPECT().CreateAutomationTrigger(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
			repo.EXPECT().Update(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)

			assertRefused(t, svc.Activate(ctx, workspaceID, automationID))
		})
	}

	t.Run("changing a live automation regenerates no trigger and restores nothing", func(t *testing.T) {
		svc, repo, auth, log := newAutomationTransitionMocks(t)
		ctx := context.Background()

		stored := sendsEmail(domain.AutomationStatusLive)
		// A changed trigger: what makes a successful update regenerate the installed one.
		changed := sendsEmail(domain.AutomationStatusDraft)
		changed.Trigger.Conditions = testTriggerConditionsService("country", "US")

		auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).
			Return(ctx, &domain.User{}, automationTransitionUserWorkspace(workspaceID), nil)
		repo.EXPECT().GetByID(ctx, workspaceID, automationID).Return(stored, nil)
		repo.EXPECT().UpdateIfStatus(ctx, workspaceID, gomock.Any(), domain.AutomationStatusLive).
			DoAndReturn(func(_ context.Context, _ string, written *domain.Automation, _ domain.AutomationStatus) (bool, error) {
				assert.Equal(t, domain.AutomationStatusLive, written.Status, "an update keeps the stored status")
				return false, refusal
			})
		// Not logged as an error: the caller's configuration is what is wrong, and the answer
		// tells them so.
		log.EXPECT().Error(gomock.Any()).Times(0)
		repo.EXPECT().CreateAutomationTrigger(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
		repo.EXPECT().Update(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)

		assertRefused(t, svc.Update(ctx, workspaceID, changed))
	})
}

// An update to a live automation writes the row, then installs the trigger compiled from it.
// When the install fails, the previous trigger is still the one installed, and the row is put
// back to the version that trigger implements.
//
// Put back through the checks of any write that leaves an automation live, the previous version
// can be refused: a list it uses is deleted, meanwhile or from before the update, or does not
// exist. Then, and when it cannot be written back live for any other reason, the automation goes
// back paused, its trigger dropped, and the caller is told: answered with the failure alone, they
// would save again and take the success for an automation still live. When it cannot be written
// back paused either, the caller is told what the automation runs instead, and the audit row of
// the failed update records what it changed, either way.
func TestAutomationService_Update_UndoAfterFailedTrigger(t *testing.T) {
	workspaceID := "workspace-123"
	automationID := "auto-123"

	installErr := domain.NewTriggerConditionError("invalid trigger conditions: operator does not exist")
	deletedList := domain.NewAutomationDeletedListError(automationID, []domain.ListRef{{ID: "list-old", Name: "Old"}})

	type failedUpdate struct {
		svc      *AutomationService
		repo     *mocks.MockAutomationRepository
		log      *pkgmocks.MockLogger
		ctx      context.Context
		audit    *domain.AuditRecord
		previous *domain.Automation
		changed  *domain.Automation
		install  *gomock.Call
		// restoreGaveUp is when the restore returned, the earliest the paused write's budget may
		// start from.
		restoreGaveUp time.Time
	}

	// detached checks the context a step of the undo runs on. The request context is cancelled
	// by then, and so would be any context derived from it.
	detached := func(t *testing.T, ctx context.Context) {
		t.Helper()
		assert.NoError(t, ctx.Err(), "the undo must run on neither the request context nor one derived from it")
	}

	// budget checks that a step of the undo is given about d from when it starts, and returns the
	// deadline.
	budget := func(t *testing.T, ctx context.Context, d time.Duration) time.Time {
		t.Helper()
		deadline, ok := ctx.Deadline()
		require.True(t, ok, "every step of the undo is bounded")
		assert.WithinDuration(t, time.Now().Add(d), deadline, time.Second)
		return deadline
	}

	// expectFailedUpdate expects the update itself, of a live automation that sends email to its
	// own list: the row written with another list and another trigger, then the install of that
	// trigger, which fails as the caller gives up waiting for it.
	expectFailedUpdate := func(t *testing.T) *failedUpdate {
		t.Helper()
		svc, repo, auth, log := newAutomationTransitionMocks(t)
		// The record the audit middleware puts on every request it logs.
		audit := domain.NewAuditRecord("", "", "")
		reqCtx, cancel := context.WithCancel(domain.WithAuditRecord(context.Background(), audit))
		t.Cleanup(cancel)
		u := &failedUpdate{svc: svc, repo: repo, log: log, ctx: reqCtx, audit: audit}

		emailNode := func() []*domain.AutomationNode {
			return []*domain.AutomationNode{{
				ID: "node-email", AutomationID: automationID, Type: domain.NodeTypeEmail,
				Config: map[string]interface{}{"template_id": "tpl"},
			}}
		}
		u.previous = createTestAutomationService(automationID, workspaceID)
		u.previous.Status = domain.AutomationStatusLive
		u.previous.ListID = "list-old"
		u.previous.RootNodeID = "node-email"
		u.previous.Nodes = emailNode()

		u.changed = createTestAutomationService(automationID, workspaceID)
		u.changed.ListID = "list-new"
		u.changed.RootNodeID = "node-email"
		u.changed.Nodes = emailNode()
		u.changed.Trigger.Conditions = testTriggerConditionsService("country", "US")

		auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).
			Return(u.ctx, &domain.User{}, automationTransitionUserWorkspace(workspaceID), nil)
		repo.EXPECT().GetByID(u.ctx, workspaceID, automationID).Return(u.previous, nil)
		written := repo.EXPECT().UpdateIfStatus(u.ctx, workspaceID, u.changed, domain.AutomationStatusLive).Return(true, nil)
		u.install = repo.EXPECT().CreateAutomationTrigger(u.ctx, workspaceID, u.changed).
			DoAndReturn(func(context.Context, string, *domain.Automation) error {
				cancel()
				return installErr
			}).After(written)
		return u
	}

	// expectRestore expects the previous version written back live, through the status predicate
	// and the list check.
	expectRestore := func(t *testing.T, u *failedUpdate, updated bool, err error) *gomock.Call {
		return u.repo.EXPECT().UpdateIfStatus(gomock.Any(), workspaceID, u.previous, domain.AutomationStatusLive).
			DoAndReturn(func(ctx context.Context, _ string, _ *domain.Automation, _ domain.AutomationStatus) (bool, error) {
				detached(t, ctx)
				budget(t, ctx, 5*time.Second)
				// Long enough for a budget started with the restore's to fall visibly short.
				time.Sleep(20 * time.Millisecond)
				u.restoreGaveUp = time.Now()
				return updated, err
			}).After(u.install)
	}

	// expectPausedWrite expects the previous version written back paused instead: still through
	// the status predicate, so a transition that landed meanwhile is left alone, and on a budget
	// of its own, since the restore can have spent all of its own waiting for a list.
	expectPausedWrite := func(t *testing.T, u *failedUpdate, after *gomock.Call, updated bool, err error) *gomock.Call {
		return u.repo.EXPECT().UpdateIfStatus(gomock.Any(), workspaceID, gomock.Not(gomock.Eq(u.previous)), domain.AutomationStatusLive).
			DoAndReturn(func(ctx context.Context, _ string, written *domain.Automation, _ domain.AutomationStatus) (bool, error) {
				detached(t, ctx)
				// Counted from when the restore gave up, not from when it started.
				assert.False(t, budget(t, ctx, 5*time.Second).Before(u.restoreGaveUp.Add(5*time.Second)),
					"the paused write's budget must start once the restore has given up")
				assert.Equal(t, domain.AutomationStatusPaused, written.Status)
				assert.Equal(t, "list-old", written.ListID, "the previous version, not the one that failed")
				assert.Equal(t, u.previous.Trigger, written.Trigger)
				return updated, err
			}).After(after)
	}

	// expectDrop expects the trigger the failed install left in place to be dropped, waiting for
	// contact_timeline no longer than that install did. Its budget outlasts that wait, so the lock
	// timeout, not the context, is what ends it.
	expectDrop := func(t *testing.T, u *failedUpdate, after *gomock.Call, err error) {
		u.repo.EXPECT().DropAutomationTriggerWithLockTimeout(gomock.Any(), workspaceID, automationID).
			DoAndReturn(func(ctx context.Context, _, _ string) error {
				detached(t, ctx)
				budget(t, ctx, 10*time.Second)
				return err
			}).After(after)
	}

	// With the workspace, since each one is its own database.
	expectLogFields := func(u *failedUpdate) {
		u.log.EXPECT().WithField("automation_id", automationID).Return(u.log)
		u.log.EXPECT().WithField("workspace_id", workspaceID).Return(u.log)
	}

	// The caller is told why their change failed, which is not the list.
	assertInstallError := func(t *testing.T, err error) {
		t.Helper()
		var conditionErr *domain.TriggerConditionError
		require.True(t, errors.As(err, &conditionErr), "got %v", err)
		var listErr *domain.AutomationDeletedListError
		assert.False(t, errors.As(err, &listErr))
	}

	// auditMetadata is what the audit row of the update records beyond the request itself. The
	// audit middleware writes the row once the handler has answered, as this does.
	auditMetadata := func(u *failedUpdate) map[string]any {
		event, _ := u.audit.Finalize(http.StatusInternalServerError)
		return event.Metadata
	}

	// assertPaused checks the caller is also told that the automation was paused, and why, and
	// that the audit row of the failed update records the pause.
	assertPaused := func(t *testing.T, u *failedUpdate, err error, lists []domain.ListRef) {
		t.Helper()
		assertInstallError(t, err)
		var paused *domain.AutomationPausedError
		require.True(t, errors.As(err, &paused), "the caller must be told of the pause: got %v", err)
		assert.Equal(t, automationID, paused.AutomationID)
		assert.Equal(t, lists, paused.Lists)
		var undoFailed *domain.AutomationUndoFailedError
		assert.False(t, errors.As(err, &undoFailed), "got %v", err)
		metadata := auditMetadata(u)
		assert.Equal(t, true, metadata["paused"])
		assert.NotContains(t, metadata, "running_previous_trigger")
	}

	// assertNotPaused checks the caller is told of the failure alone, and nothing more is audited:
	// the update changed nothing that lasts.
	assertNotPaused := func(t *testing.T, u *failedUpdate, err error) {
		t.Helper()
		assertInstallError(t, err)
		var paused *domain.AutomationPausedError
		assert.False(t, errors.As(err, &paused), "got %v", err)
		var undoFailed *domain.AutomationUndoFailedError
		assert.False(t, errors.As(err, &undoFailed), "got %v", err)
		metadata := auditMetadata(u)
		assert.NotContains(t, metadata, "paused")
		assert.NotContains(t, metadata, "running_previous_trigger")
	}

	// assertUndoFailed checks the caller is told that the automation is still live on the version
	// the update stored, running the trigger of the previous one, and that the audit row records it.
	assertUndoFailed := func(t *testing.T, u *failedUpdate, err error) {
		t.Helper()
		assertInstallError(t, err)
		var undoFailed *domain.AutomationUndoFailedError
		require.True(t, errors.As(err, &undoFailed), "the caller must be told what the automation runs: got %v", err)
		assert.Equal(t, automationID, undoFailed.AutomationID)
		var paused *domain.AutomationPausedError
		assert.False(t, errors.As(err, &paused), "got %v", err)
		metadata := auditMetadata(u)
		assert.Equal(t, true, metadata["running_previous_trigger"])
		assert.NotContains(t, metadata, "paused")
	}

	t.Run("a list the previous version uses is deleted: paused, its trigger dropped, the caller told", func(t *testing.T) {
		u := expectFailedUpdate(t)
		paused := expectPausedWrite(t, u, expectRestore(t, u, false, deletedList), true, nil)
		expectDrop(t, u, paused, nil)
		expectLogFields(u)
		// In the refusal's own words, which name the list and tell a deleted one from one that
		// does not exist.
		u.log.EXPECT().Warn(gomock.Any()).Do(func(msg string) {
			assert.Contains(t, msg, deletedList.Error())
		})

		assertPaused(t, u, u.svc.Update(u.ctx, workspaceID, u.changed), deletedList.Lists)
	})

	// The list check locks the previous version's lists, and a deletion in progress holds one
	// for as long as it takes to remove every member, so the restore can spend its whole budget
	// waiting. Left at that, the row would describe the failed version, live, on the previous
	// version's trigger, and the next save would not reinstall it: to that save, nothing it
	// compiles from has changed.
	t.Run("the previous version cannot be written back: paused all the same, the caller told", func(t *testing.T) {
		u := expectFailedUpdate(t)
		paused := expectPausedWrite(t, u, expectRestore(t, u, false, context.DeadlineExceeded), true, nil)
		expectDrop(t, u, paused, nil)
		expectLogFields(u)
		u.log.EXPECT().Warn(gomock.Any()).Do(func(msg string) {
			assert.Contains(t, msg, context.DeadlineExceeded.Error())
		})

		assertPaused(t, u, u.svc.Update(u.ctx, workspaceID, u.changed), nil)
	})

	t.Run("the previous version is put back: nothing more to do", func(t *testing.T) {
		u := expectFailedUpdate(t)
		expectRestore(t, u, true, nil)

		assertNotPaused(t, u, u.svc.Update(u.ctx, workspaceID, u.changed))
	})

	// Written unconditionally, the previous version would revert a pause to live, and the trigger
	// that pause dropped would never come back: a live automation that enrols nobody.
	t.Run("another transition got there first: the automation is left as it left it", func(t *testing.T) {
		u := expectFailedUpdate(t)
		expectRestore(t, u, false, nil)

		assertNotPaused(t, u, u.svc.Update(u.ctx, workspaceID, u.changed))
	})

	// The transition that landed decides what becomes of the trigger: no warning, no drop, and
	// no pause to report.
	t.Run("another transition got there before the paused write: the automation is left as it left it", func(t *testing.T) {
		u := expectFailedUpdate(t)
		expectPausedWrite(t, u, expectRestore(t, u, false, deletedList), false, nil)

		assertNotPaused(t, u, u.svc.Update(u.ctx, workspaceID, u.changed))
	})

	// The automation is left live on the version the update stored, running the trigger of the
	// previous one, and saving that version again would not reinstall it: to that save, nothing
	// the trigger compiles from has changed. Logged, and the caller told how to repair it.
	t.Run("the previous version cannot be written back paused either: the caller told what the automation runs", func(t *testing.T) {
		u := expectFailedUpdate(t)
		expectPausedWrite(t, u, expectRestore(t, u, false, deletedList), false, errors.New("db gone"))
		expectLogFields(u)
		u.log.EXPECT().Error(gomock.Any())

		assertUndoFailed(t, u, u.svc.Update(u.ctx, workspaceID, u.changed))
	})

	// Inert meanwhile — automation_enroll_contact enrols nobody into a paused automation — but
	// left installed, so it has to be said. The automation is paused all the same.
	t.Run("the trigger left in place cannot be dropped: reported", func(t *testing.T) {
		u := expectFailedUpdate(t)
		paused := expectPausedWrite(t, u, expectRestore(t, u, false, deletedList), true, nil)
		expectDrop(t, u, paused, errors.New("lock timeout"))
		expectLogFields(u)
		u.log.EXPECT().Warn(gomock.Any())
		u.log.EXPECT().Error(gomock.Any())

		assertPaused(t, u, u.svc.Update(u.ctx, workspaceID, u.changed), deletedList.Lists)
	})
}

// TestAutomationService_Update_OmittedExitOnReplyKeepsTheStoredSetting covers a body that
// says nothing about exit_on_reply. The field is a plain bool and automations.update
// rewrites the whole row, so an absent key decodes as false and switches the setting off —
// on a live automation that silently ends the only thing that stops a journey from mailing
// a contact who has already answered.
func TestAutomationService_Update_OmittedExitOnReplyKeepsTheStoredSetting(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockRepo := mocks.NewMockAutomationRepository(ctrl)
	mockAuthService := mocks.NewMockAuthService(ctrl)
	mockLogger := pkgmocks.NewMockLogger(ctrl)

	service := NewAutomationService(mockRepo, mocks.NewMockContactRepository(ctrl), mockAuthService, mockLogger, false)

	ctx := context.Background()
	workspaceID := "workspace-123"

	storedWithExitOnReply := func(exitOnReply bool) *domain.Automation {
		stored := createTestAutomationService("auto-123", workspaceID)
		stored.ExitOnReply = exitOnReply
		return stored
	}

	userWorkspace := func() *domain.UserWorkspace {
		return &domain.UserWorkspace{
			UserID:      "user-123",
			WorkspaceID: workspaceID,
			Role:        "admin",
			Permissions: domain.FullPermissions,
		}
	}

	// One body per case, so the only thing that differs between them is the exit_on_reply
	// key itself.
	body := func(exitOnReply string) string {
		return `{
			"workspace_id": "workspace-123",
			"automation": {
				"id": "auto-123",
				"workspace_id": "workspace-123",
				"name": "Renamed from a script",
				"status": "draft",
				"list_id": "list-123",
				"trigger": {"event_kind": "email.opened", "frequency": "once"}` + exitOnReply + `
			}
		}`
	}

	updateFrom := func(t *testing.T, requestBody string, stored *domain.Automation) *domain.Automation {
		t.Helper()
		req := decodeUpdateAutomationRequest(t, requestBody)
		require.NoError(t, req.Validate())

		mockAuthService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(ctx, &domain.User{}, userWorkspace(), nil)
		mockRepo.EXPECT().GetByID(ctx, workspaceID, "auto-123").Return(stored, nil)

		var persisted *domain.Automation
		mockRepo.EXPECT().
			UpdateIfStatus(ctx, workspaceID, gomock.Any(), domain.AutomationStatusDraft).
			DoAndReturn(func(_ context.Context, _ string, a *domain.Automation, _ domain.AutomationStatus) (bool, error) {
				persisted = a
				return true, nil
			})

		require.NoError(t, service.Update(ctx, workspaceID, req.Automation))
		require.NotNil(t, persisted)
		return persisted
	}

	t.Run("a body with no exit_on_reply key keeps the stored setting", func(t *testing.T) {
		persisted := updateFrom(t, body(""), storedWithExitOnReply(true))

		assert.True(t, persisted.ExitOnReply, "a rename must not switch off reply detection")
		assert.Equal(t, "Renamed from a script", persisted.Name, "the edit the caller did ask for must still land")
	})

	t.Run("a null exit_on_reply is read as absent", func(t *testing.T) {
		persisted := updateFrom(t, body(`, "exit_on_reply": null`), storedWithExitOnReply(true))

		assert.True(t, persisted.ExitOnReply, "there is no bool a null could have meant")
	})

	t.Run("an explicit false switches it off", func(t *testing.T) {
		persisted := updateFrom(t, body(`, "exit_on_reply": false`), storedWithExitOnReply(true))

		assert.False(t, persisted.ExitOnReply, "turning reply detection off must stay expressible")
	})

	t.Run("an explicit true switches it on", func(t *testing.T) {
		persisted := updateFrom(t, body(`, "exit_on_reply": true`), storedWithExitOnReply(false))

		assert.True(t, persisted.ExitOnReply)
	})

	// An automation assembled in Go has no body to have left a key out of, so its fields
	// are the whole of what it means — otherwise every non-HTTP caller would find its
	// exit_on_reply quietly replaced by the stored one.
	t.Run("an automation built in Go applies its own value", func(t *testing.T) {
		automation := createTestAutomationService("auto-123", workspaceID)
		automation.ExitOnReply = false

		mockAuthService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(ctx, &domain.User{}, userWorkspace(), nil)
		mockRepo.EXPECT().GetByID(ctx, workspaceID, "auto-123").Return(storedWithExitOnReply(true), nil)

		var persisted *domain.Automation
		mockRepo.EXPECT().
			UpdateIfStatus(ctx, workspaceID, gomock.Any(), domain.AutomationStatusDraft).
			DoAndReturn(func(_ context.Context, _ string, a *domain.Automation, _ domain.AutomationStatus) (bool, error) {
				persisted = a
				return true, nil
			})

		require.NoError(t, service.Update(ctx, workspaceID, automation))

		require.NotNil(t, persisted)
		assert.False(t, persisted.ExitOnReply)
	})
}

// TestAutomationService_Update_OmittedListIDKeepsTheStoredList covers a body that says
// nothing about list_id. The field is a plain string on an update that rewrites the whole
// row, so an absent key decodes as "" — which is how the automation says it has no list.
// That decides who gets enrolled, and it is also what the email-node restriction is read
// from, so the same omission either silently retargets the automation or gets refused for
// a removal the caller never asked for.
func TestAutomationService_Update_OmittedListIDKeepsTheStoredList(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockRepo := mocks.NewMockAutomationRepository(ctrl)
	mockAuthService := mocks.NewMockAuthService(ctrl)
	mockLogger := pkgmocks.NewMockLogger(ctrl)

	service := NewAutomationService(mockRepo, mocks.NewMockContactRepository(ctrl), mockAuthService, mockLogger, false)

	ctx := context.Background()
	workspaceID := "workspace-123"

	// Two stored shapes, because the omission plays out differently either side of the
	// email-node restriction: with email nodes it is refused, without them it goes
	// through and blanks the list.
	storedWithNodes := func(nodeType domain.NodeType) *domain.Automation {
		stored := createTestAutomationService("auto-123", workspaceID)
		stored.Nodes = []*domain.AutomationNode{
			createTestAutomationNodeService("node-root", "auto-123", nodeType),
		}
		stored.RootNodeID = "node-root"
		return stored
	}

	userWorkspace := func() *domain.UserWorkspace {
		return &domain.UserWorkspace{
			UserID:      "user-123",
			WorkspaceID: workspaceID,
			Role:        "admin",
			Permissions: domain.FullPermissions,
		}
	}

	// One body per case, so the only thing that differs between them is the list_id key
	// itself.
	body := func(listID string) string {
		return `{
			"workspace_id": "workspace-123",
			"automation": {
				"id": "auto-123",
				"workspace_id": "workspace-123",
				"name": "Renamed from a script",
				"status": "draft",
				"trigger": {"event_kind": "email.opened", "frequency": "once"}` + listID + `
			}
		}`
	}

	updateFrom := func(t *testing.T, requestBody string, stored *domain.Automation) *domain.Automation {
		t.Helper()
		req := decodeUpdateAutomationRequest(t, requestBody)
		require.NoError(t, req.Validate())

		mockAuthService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(ctx, &domain.User{}, userWorkspace(), nil)
		mockRepo.EXPECT().GetByID(ctx, workspaceID, "auto-123").Return(stored, nil)

		var persisted *domain.Automation
		mockRepo.EXPECT().
			UpdateIfStatus(ctx, workspaceID, gomock.Any(), domain.AutomationStatusDraft).
			DoAndReturn(func(_ context.Context, _ string, a *domain.Automation, _ domain.AutomationStatus) (bool, error) {
				persisted = a
				return true, nil
			})

		require.NoError(t, service.Update(ctx, workspaceID, req.Automation))
		require.NotNil(t, persisted)
		return persisted
	}

	// Against a literal, not against the fixture: the service writes back the stored
	// list onto the request, and the mock hands it the very automation the fixture
	// returned, so an expectation read off that fixture would compare the value to
	// itself.
	t.Run("a body with no list_id key keeps the stored list", func(t *testing.T) {
		persisted := updateFrom(t, body(""), storedWithNodes(domain.NodeTypeDelay))

		assert.Equal(t, "list-123", persisted.ListID, "a rename must not change who the automation enrols")
		assert.Equal(t, "Renamed from a script", persisted.Name, "the edit the caller did ask for must still land")
	})

	// The same omission on an automation that mails: the preserved nodes make the
	// restriction fire, so the request is rejected over a removal nobody asked for.
	t.Run("a body with no list_id key is not read as removing the list from a mailing automation", func(t *testing.T) {
		persisted := updateFrom(t, body(""), storedWithNodes(domain.NodeTypeEmail))

		assert.Equal(t, "list-123", persisted.ListID)
		assert.Equal(t, "Renamed from a script", persisted.Name)
	})

	t.Run("a null list_id is read as absent", func(t *testing.T) {
		persisted := updateFrom(t, body(`, "list_id": null`), storedWithNodes(domain.NodeTypeEmail))

		assert.Equal(t, "list-123", persisted.ListID, "a null is a serializer writing out an absent optional")
	})

	t.Run("an explicit list_id replaces the stored one", func(t *testing.T) {
		persisted := updateFrom(t, body(`, "list_id": "list-456"`), storedWithNodes(domain.NodeTypeEmail))

		assert.Equal(t, "list-456", persisted.ListID)
	})

	t.Run("an explicitly empty list_id still removes the list", func(t *testing.T) {
		persisted := updateFrom(t, body(`, "list_id": ""`), storedWithNodes(domain.NodeTypeDelay))

		assert.Empty(t, persisted.ListID, "detaching an automation from its list must stay expressible")
	})

	// An automation assembled in Go has no body to have left a key out of, so its fields
	// are the whole of what it means — otherwise every non-HTTP caller would find its
	// list_id quietly replaced by the stored one.
	t.Run("an automation built in Go applies its own value", func(t *testing.T) {
		automation := createTestAutomationService("auto-123", workspaceID)
		automation.ListID = ""

		mockAuthService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(ctx, &domain.User{}, userWorkspace(), nil)
		mockRepo.EXPECT().GetByID(ctx, workspaceID, "auto-123").Return(storedWithNodes(domain.NodeTypeDelay), nil)

		var persisted *domain.Automation
		mockRepo.EXPECT().
			UpdateIfStatus(ctx, workspaceID, gomock.Any(), domain.AutomationStatusDraft).
			DoAndReturn(func(_ context.Context, _ string, a *domain.Automation, _ domain.AutomationStatus) (bool, error) {
				persisted = a
				return true, nil
			})

		require.NoError(t, service.Update(ctx, workspaceID, automation))

		require.NotNil(t, persisted)
		assert.Empty(t, persisted.ListID)
	})
}
