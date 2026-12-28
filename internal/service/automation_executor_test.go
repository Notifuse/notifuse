package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	pkgmocks "github.com/Notifuse/notifuse/pkg/mocks"
	"github.com/Notifuse/notifuse/pkg/safehttpclient"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setupMockLogger(ctrl *gomock.Controller) *pkgmocks.MockLogger {
	mockLogger := pkgmocks.NewMockLogger(ctrl)
	// Set up chainable WithField and WithFields calls
	mockLogger.EXPECT().WithField(gomock.Any(), gomock.Any()).Return(mockLogger).AnyTimes()
	mockLogger.EXPECT().WithFields(gomock.Any()).Return(mockLogger).AnyTimes()
	mockLogger.EXPECT().Info(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Warn(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Error(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()
	return mockLogger
}

func TestAutomationExecutor_Execute_HappyPath(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockAutomationRepo := mocks.NewMockAutomationRepository(ctrl)
	mockContactRepo := mocks.NewMockContactRepository(ctrl)
	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockLogger := setupMockLogger(ctrl)

	// Create executor with minimal dependencies (no email service for delay test)
	executor := &AutomationExecutor{
		automationRepo: mockAutomationRepo,
		contactRepo:    mockContactRepo,
		workspaceRepo:  mockWorkspaceRepo,
		nodeExecutors: map[domain.NodeType]NodeExecutor{
			domain.NodeTypeDelay: NewDelayNodeExecutor(),
		},
		logger: mockLogger,
	}

	workspaceID := "ws1"
	automationID := "auto1"
	nodeID := "node1"
	nextNodeID := "node2"

	contactAutomation := &domain.ContactAutomation{
		ID:            "ca1",
		AutomationID:  automationID,
		ContactID:     testContactIDFor("test@example.com"),
		ContactEmail:  "test@example.com",
		CurrentNodeID: &nodeID,
		Status:        domain.ContactAutomationStatusActive,
		MaxRetries:    3,
	}

	delayNode := &domain.AutomationNode{
		ID:         nodeID,
		Type:       domain.NodeTypeDelay,
		NextNodeID: &nextNodeID,
		Config: map[string]interface{}{
			"duration": 30,
			"unit":     "minutes",
		},
	}

	automation := &domain.Automation{
		ID:     automationID,
		Name:   "Test Automation",
		Status: domain.AutomationStatusLive,
		Nodes:  []*domain.AutomationNode{delayNode},
	}

	contact := &domain.Contact{
		Email: "test@example.com",
	}

	// Set expectations
	mockAutomationRepo.EXPECT().GetByID(gomock.Any(), workspaceID, automationID).Return(automation, nil)
	mockContactRepo.EXPECT().GetContactByID(gomock.Any(), workspaceID, testContactIDFor("test@example.com")).Return(contact, nil)
	mockAutomationRepo.EXPECT().CreateNodeExecution(gomock.Any(), workspaceID, gomock.Any()).Return(nil)
	mockAutomationRepo.EXPECT().GetNodeExecutions(gomock.Any(), workspaceID, "ca1").Return([]*domain.NodeExecution{}, nil)
	mockAutomationRepo.EXPECT().UpdateContactAutomationIfActive(gomock.Any(), workspaceID, gomock.Any(), gomock.Any()).Return(true, nil)
	mockAutomationRepo.EXPECT().UpdateNodeExecution(gomock.Any(), workspaceID, gomock.Any()).Return(nil)

	// Execute
	err := executor.Execute(context.Background(), workspaceID, contactAutomation)
	require.NoError(t, err)

	// Verify contact automation was updated
	assert.Equal(t, &nextNodeID, contactAutomation.CurrentNodeID)
	assert.NotNil(t, contactAutomation.ScheduledAt)
	assert.Equal(t, domain.ContactAutomationStatusActive, contactAutomation.Status)
}

func TestAutomationExecutor_Execute_AutomationPaused(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockAutomationRepo := mocks.NewMockAutomationRepository(ctrl)
	mockLogger := setupMockLogger(ctrl)

	executor := &AutomationExecutor{
		automationRepo: mockAutomationRepo,
		nodeExecutors:  map[domain.NodeType]NodeExecutor{},
		logger:         mockLogger,
	}

	workspaceID := "ws1"
	nodeID := "node1"

	contactAutomation := &domain.ContactAutomation{
		ID:            "ca1",
		AutomationID:  "auto1",
		ContactID:     testContactIDFor("test@example.com"),
		ContactEmail:  "test@example.com",
		CurrentNodeID: &nodeID,
		Status:        domain.ContactAutomationStatusActive,
	}

	automation := &domain.Automation{
		ID:     "auto1",
		Name:   "Test Automation",
		Status: domain.AutomationStatusPaused,
	}

	mockAutomationRepo.EXPECT().GetByID(gomock.Any(), workspaceID, "auto1").Return(automation, nil)
	// No UpdateContactAutomation or IncrementAutomationStat - contact freezes in place

	err := executor.Execute(context.Background(), workspaceID, contactAutomation)
	require.NoError(t, err)

	// Contact stays active and frozen at current node
	assert.Equal(t, domain.ContactAutomationStatusActive, contactAutomation.Status)
	assert.Equal(t, &nodeID, contactAutomation.CurrentNodeID)
}

func TestAutomationExecutor_Execute_NoCurrentNode(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockAutomationRepo := mocks.NewMockAutomationRepository(ctrl)
	mockTimelineRepo := mocks.NewMockContactTimelineRepository(ctrl)
	mockLogger := setupMockLogger(ctrl)

	executor := &AutomationExecutor{
		automationRepo: mockAutomationRepo,
		timelineRepo:   mockTimelineRepo,
		nodeExecutors:  map[domain.NodeType]NodeExecutor{},
		logger:         mockLogger,
	}

	workspaceID := "ws1"

	contactAutomation := &domain.ContactAutomation{
		ID:            "ca1",
		AutomationID:  "auto1",
		ContactID:     testContactIDFor("test@example.com"),
		ContactEmail:  "test@example.com",
		CurrentNodeID: nil, // No current node
		Status:        domain.ContactAutomationStatusActive,
	}

	automation := &domain.Automation{
		ID:     "auto1",
		Name:   "Test Automation",
		Status: domain.AutomationStatusLive,
	}

	mockAutomationRepo.EXPECT().GetByID(gomock.Any(), workspaceID, "auto1").Return(automation, nil)
	mockAutomationRepo.EXPECT().UpdateContactAutomationIfActive(gomock.Any(), workspaceID, gomock.Any(), gomock.Any()).Return(true, nil)
	mockAutomationRepo.EXPECT().IncrementAutomationStat(gomock.Any(), workspaceID, "auto1", "completed").Return(nil)
	mockTimelineRepo.EXPECT().Create(gomock.Any(), workspaceID, gomock.Any()).Return(nil)

	err := executor.Execute(context.Background(), workspaceID, contactAutomation)
	require.NoError(t, err)

	assert.Equal(t, domain.ContactAutomationStatusCompleted, contactAutomation.Status)
}

func TestAutomationExecutor_Execute_AutomationNotFound(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockAutomationRepo := mocks.NewMockAutomationRepository(ctrl)
	mockLogger := setupMockLogger(ctrl)

	executor := &AutomationExecutor{
		automationRepo: mockAutomationRepo,
		nodeExecutors:  map[domain.NodeType]NodeExecutor{},
		logger:         mockLogger,
	}

	workspaceID := "ws1"
	nodeID := "node1"

	contactAutomation := &domain.ContactAutomation{
		ID:            "ca1",
		AutomationID:  "auto1",
		ContactID:     testContactIDFor("test@example.com"),
		ContactEmail:  "test@example.com",
		CurrentNodeID: &nodeID,
		Status:        domain.ContactAutomationStatusActive,
		MaxRetries:    3,
	}

	mockAutomationRepo.EXPECT().GetByID(gomock.Any(), workspaceID, "auto1").Return(nil, errors.New("not found"))
	mockAutomationRepo.EXPECT().CreateNodeExecution(gomock.Any(), workspaceID, gomock.Any()).Return(nil)
	mockAutomationRepo.EXPECT().UpdateContactAutomationIfActive(gomock.Any(), workspaceID, gomock.Any(), gomock.Any()).Return(true, nil)

	err := executor.Execute(context.Background(), workspaceID, contactAutomation)
	require.NoError(t, err) // Error is handled internally

	assert.Equal(t, 1, contactAutomation.RetryCount)
	assert.NotNil(t, contactAutomation.LastError)
}

func TestAutomationExecutor_Execute_NodeNotFound(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockAutomationRepo := mocks.NewMockAutomationRepository(ctrl)
	mockContactRepo := mocks.NewMockContactRepository(ctrl)
	mockTimelineRepo := mocks.NewMockContactTimelineRepository(ctrl)
	mockLogger := setupMockLogger(ctrl)

	executor := &AutomationExecutor{
		automationRepo: mockAutomationRepo,
		contactRepo:    mockContactRepo,
		timelineRepo:   mockTimelineRepo,
		nodeExecutors:  map[domain.NodeType]NodeExecutor{},
		logger:         mockLogger,
	}

	workspaceID := "ws1"
	nodeID := "node1"

	contactAutomation := &domain.ContactAutomation{
		ID:            "ca1",
		AutomationID:  "auto1",
		ContactID:     testContactIDFor("test@example.com"),
		ContactEmail:  "test@example.com",
		CurrentNodeID: &nodeID,
		Status:        domain.ContactAutomationStatusActive,
		MaxRetries:    3,
	}

	// Automation has no nodes - simulates node being deleted
	automation := &domain.Automation{
		ID:     "auto1",
		Name:   "Test Automation",
		Status: domain.AutomationStatusLive,
		Nodes:  []*domain.AutomationNode{}, // Empty nodes - current node not found
	}

	contact := &domain.Contact{Email: "test@example.com"}

	mockAutomationRepo.EXPECT().GetByID(gomock.Any(), workspaceID, "auto1").Return(automation, nil)
	mockContactRepo.EXPECT().GetContactByID(gomock.Any(), workspaceID, testContactIDFor("test@example.com")).Return(contact, nil)
	mockAutomationRepo.EXPECT().UpdateContactAutomationIfActive(gomock.Any(), workspaceID, gomock.Any(), gomock.Any()).Return(true, nil)
	mockAutomationRepo.EXPECT().IncrementAutomationStat(gomock.Any(), workspaceID, "auto1", "exited").Return(nil)
	mockTimelineRepo.EXPECT().Create(gomock.Any(), workspaceID, gomock.Any()).Return(nil)

	err := executor.Execute(context.Background(), workspaceID, contactAutomation)
	require.NoError(t, err)

	// Contact should be exited with automation_node_deleted reason
	assert.Equal(t, domain.ContactAutomationStatusExited, contactAutomation.Status)
	assert.NotNil(t, contactAutomation.ExitReason)
	assert.Equal(t, "automation_node_deleted", *contactAutomation.ExitReason)
}

func TestAutomationExecutor_Execute_UnsupportedNodeType(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockAutomationRepo := mocks.NewMockAutomationRepository(ctrl)
	mockContactRepo := mocks.NewMockContactRepository(ctrl)
	mockLogger := setupMockLogger(ctrl)

	executor := &AutomationExecutor{
		automationRepo: mockAutomationRepo,
		contactRepo:    mockContactRepo,
		nodeExecutors:  map[domain.NodeType]NodeExecutor{}, // Empty - no executors
		logger:         mockLogger,
	}

	workspaceID := "ws1"
	nodeID := "node1"

	contactAutomation := &domain.ContactAutomation{
		ID:            "ca1",
		AutomationID:  "auto1",
		ContactID:     testContactIDFor("test@example.com"),
		ContactEmail:  "test@example.com",
		CurrentNodeID: &nodeID,
		Status:        domain.ContactAutomationStatusActive,
		MaxRetries:    3,
	}

	node := &domain.AutomationNode{
		ID:   nodeID,
		Type: domain.NodeTypeDelay, // No executor for this
	}

	automation := &domain.Automation{
		ID:     "auto1",
		Name:   "Test Automation",
		Status: domain.AutomationStatusLive,
		Nodes:  []*domain.AutomationNode{node},
	}

	contact := &domain.Contact{Email: "test@example.com"}

	mockAutomationRepo.EXPECT().GetByID(gomock.Any(), workspaceID, "auto1").Return(automation, nil)
	mockContactRepo.EXPECT().GetContactByID(gomock.Any(), workspaceID, testContactIDFor("test@example.com")).Return(contact, nil)
	mockAutomationRepo.EXPECT().CreateNodeExecution(gomock.Any(), workspaceID, gomock.Any()).Return(nil)
	mockAutomationRepo.EXPECT().UpdateContactAutomationIfActive(gomock.Any(), workspaceID, gomock.Any(), gomock.Any()).Return(true, nil)

	err := executor.Execute(context.Background(), workspaceID, contactAutomation)
	require.NoError(t, err)

	assert.Equal(t, 1, contactAutomation.RetryCount)
	assert.Contains(t, *contactAutomation.LastError, "unsupported node type")
}

func TestAutomationExecutor_Execute_TerminalNode(t *testing.T) {
	// Tests that a node with no NextNodeID (terminal node) completes the automation
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockAutomationRepo := mocks.NewMockAutomationRepository(ctrl)
	mockContactRepo := mocks.NewMockContactRepository(ctrl)
	mockContactListRepo := mocks.NewMockContactListRepository(ctrl)
	mockTimelineRepo := mocks.NewMockContactTimelineRepository(ctrl)
	mockLogger := setupMockLogger(ctrl)

	executor := &AutomationExecutor{
		automationRepo:  mockAutomationRepo,
		contactRepo:     mockContactRepo,
		contactListRepo: mockContactListRepo,
		timelineRepo:    mockTimelineRepo,
		nodeExecutors: map[domain.NodeType]NodeExecutor{
			domain.NodeTypeAddToList: NewAddToListNodeExecutor(mockContactListRepo),
		},
		logger: mockLogger,
	}

	workspaceID := "ws1"
	nodeID := "terminal_node"

	contactAutomation := &domain.ContactAutomation{
		ID:            "ca1",
		AutomationID:  "auto1",
		ContactID:     testContactIDFor("test@example.com"),
		ContactEmail:  "test@example.com",
		CurrentNodeID: &nodeID,
		Status:        domain.ContactAutomationStatusActive,
	}

	// AddToList node with no NextNodeID - this is a terminal node that completes immediately
	terminalNode := &domain.AutomationNode{
		ID:         nodeID,
		Type:       domain.NodeTypeAddToList,
		NextNodeID: nil, // No next node = terminal
		Config: map[string]interface{}{
			"list_id": "list1",
			"status":  "active",
		},
	}

	automation := &domain.Automation{
		ID:     "auto1",
		Name:   "Test Automation",
		Status: domain.AutomationStatusLive,
		Nodes:  []*domain.AutomationNode{terminalNode},
	}

	contact := &domain.Contact{
		Email: "test@example.com",
	}

	mockAutomationRepo.EXPECT().GetByID(gomock.Any(), workspaceID, "auto1").Return(automation, nil)
	mockContactRepo.EXPECT().GetContactByID(gomock.Any(), workspaceID, testContactIDFor("test@example.com")).Return(contact, nil)
	mockAutomationRepo.EXPECT().CreateNodeExecution(gomock.Any(), workspaceID, gomock.Any()).Return(nil)
	mockAutomationRepo.EXPECT().GetNodeExecutions(gomock.Any(), workspaceID, "ca1").Return([]*domain.NodeExecution{}, nil)
	// AddToList executor adds contact to list
	mockContactListRepo.EXPECT().AddContactToList(gomock.Any(), workspaceID, gomock.Any()).Return(nil)
	mockContactListRepo.EXPECT().GetContactListIncludingRemoved(gomock.Any(), workspaceID, gomock.Any(), gomock.Any()).
		Return(&domain.ContactList{Status: domain.ContactListStatusActive}, nil)
	mockAutomationRepo.EXPECT().UpdateContactAutomationIfActive(gomock.Any(), workspaceID, gomock.Any(), gomock.Any()).Return(true, nil)
	mockAutomationRepo.EXPECT().UpdateNodeExecution(gomock.Any(), workspaceID, gomock.Any()).Return(nil)
	mockAutomationRepo.EXPECT().IncrementAutomationStat(gomock.Any(), workspaceID, "auto1", "completed").Return(nil)
	mockTimelineRepo.EXPECT().Create(gomock.Any(), workspaceID, gomock.Any()).Return(nil)

	err := executor.Execute(context.Background(), workspaceID, contactAutomation)
	require.NoError(t, err)

	assert.Nil(t, contactAutomation.CurrentNodeID)
	assert.Equal(t, domain.ContactAutomationStatusCompleted, contactAutomation.Status)
}

func TestAutomationExecutor_Execute_MaxRetriesExceeded(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockAutomationRepo := mocks.NewMockAutomationRepository(ctrl)
	mockTimelineRepo := mocks.NewMockContactTimelineRepository(ctrl)
	mockLogger := setupMockLogger(ctrl)

	executor := &AutomationExecutor{
		automationRepo: mockAutomationRepo,
		timelineRepo:   mockTimelineRepo,
		nodeExecutors:  map[domain.NodeType]NodeExecutor{},
		logger:         mockLogger,
	}

	workspaceID := "ws1"
	nodeID := "node1"

	contactAutomation := &domain.ContactAutomation{
		ID:            "ca1",
		AutomationID:  "auto1",
		ContactID:     testContactIDFor("test@example.com"),
		ContactEmail:  "test@example.com",
		CurrentNodeID: &nodeID,
		Status:        domain.ContactAutomationStatusActive,
		RetryCount:    2,
		MaxRetries:    3,
	}

	mockAutomationRepo.EXPECT().GetByID(gomock.Any(), workspaceID, "auto1").Return(nil, errors.New("not found"))
	mockAutomationRepo.EXPECT().IncrementAutomationStat(gomock.Any(), workspaceID, "auto1", "failed").Return(nil)
	mockAutomationRepo.EXPECT().CreateNodeExecution(gomock.Any(), workspaceID, gomock.Any()).Return(nil)
	mockAutomationRepo.EXPECT().UpdateContactAutomationIfActive(gomock.Any(), workspaceID, gomock.Any(), gomock.Any()).Return(true, nil)
	mockTimelineRepo.EXPECT().Create(gomock.Any(), workspaceID, gomock.Any()).Return(nil)

	err := executor.Execute(context.Background(), workspaceID, contactAutomation)
	require.NoError(t, err)

	assert.Equal(t, domain.ContactAutomationStatusFailed, contactAutomation.Status)
	assert.Equal(t, 3, contactAutomation.RetryCount)
}

func TestAutomationExecutor_ProcessBatch(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockAutomationRepo := mocks.NewMockAutomationRepository(ctrl)
	mockContactRepo := mocks.NewMockContactRepository(ctrl)
	mockContactListRepo := mocks.NewMockContactListRepository(ctrl)
	mockTimelineRepo := mocks.NewMockContactTimelineRepository(ctrl)
	mockLogger := setupMockLogger(ctrl)

	executor := &AutomationExecutor{
		automationRepo:  mockAutomationRepo,
		contactRepo:     mockContactRepo,
		contactListRepo: mockContactListRepo,
		timelineRepo:    mockTimelineRepo,
		nodeExecutors: map[domain.NodeType]NodeExecutor{
			domain.NodeTypeAddToList: NewAddToListNodeExecutor(mockContactListRepo),
		},
		logger: mockLogger,
	}

	workspaceID := "ws1"
	nodeID := "terminal_node"

	claim := time.Now().UTC().Add(inTickResumeLease) // the claim token
	contacts := []*domain.ContactAutomationWithWorkspace{
		{
			WorkspaceID: workspaceID,
			ContactAutomation: domain.ContactAutomation{
				ID:            "ca1",
				AutomationID:  "auto1",
				ContactID:     testContactIDFor("test1@example.com"),
				ContactEmail:  "test1@example.com",
				CurrentNodeID: &nodeID,
				Status:        domain.ContactAutomationStatusActive,
				ScheduledAt:   &claim,
			},
		},
		{
			WorkspaceID: workspaceID,
			ContactAutomation: domain.ContactAutomation{
				ID:            "ca2",
				AutomationID:  "auto1",
				ContactID:     testContactIDFor("test2@example.com"),
				ContactEmail:  "test2@example.com",
				CurrentNodeID: &nodeID,
				Status:        domain.ContactAutomationStatusActive,
				ScheduledAt:   &claim,
			},
		},
	}

	// Terminal add_to_list node (no next node = completion)
	terminalNode := &domain.AutomationNode{
		ID:         nodeID,
		Type:       domain.NodeTypeAddToList,
		NextNodeID: nil,
		Config: map[string]interface{}{
			"list_id": "list1",
			"status":  "active",
		},
	}

	automation := &domain.Automation{
		ID:     "auto1",
		Name:   "Test Automation",
		Status: domain.AutomationStatusLive,
		Nodes:  []*domain.AutomationNode{terminalNode},
	}

	contact1 := &domain.Contact{Email: "test1@example.com"}
	contact2 := &domain.Contact{Email: "test2@example.com"}

	mockAutomationRepo.EXPECT().ClaimScheduledContactAutomationsGlobal(gomock.Any(), 50, inTickResumeLease).Return(contacts, nil)

	// Each claim is renewed with its token right before the journey runs.
	mockAutomationRepo.EXPECT().RenewContactAutomationClaim(gomock.Any(), workspaceID, "ca1", claim, inTickResumeLease).Return(time.Now().Add(inTickResumeLease), true, nil)
	mockAutomationRepo.EXPECT().RenewContactAutomationClaim(gomock.Any(), workspaceID, "ca2", claim, inTickResumeLease).Return(time.Now().Add(inTickResumeLease), true, nil)

	// For first contact
	mockAutomationRepo.EXPECT().GetByID(gomock.Any(), workspaceID, "auto1").Return(automation, nil)
	mockContactRepo.EXPECT().GetContactByID(gomock.Any(), workspaceID, testContactIDFor("test1@example.com")).Return(contact1, nil)
	mockAutomationRepo.EXPECT().CreateNodeExecution(gomock.Any(), workspaceID, gomock.Any()).Return(nil)
	mockAutomationRepo.EXPECT().GetNodeExecutions(gomock.Any(), workspaceID, "ca1").Return([]*domain.NodeExecution{}, nil)
	mockContactListRepo.EXPECT().AddContactToList(gomock.Any(), workspaceID, gomock.Any()).Return(nil)
	mockContactListRepo.EXPECT().GetContactListIncludingRemoved(gomock.Any(), workspaceID, gomock.Any(), gomock.Any()).
		Return(&domain.ContactList{Status: domain.ContactListStatusActive}, nil)
	mockAutomationRepo.EXPECT().UpdateContactAutomationIfActive(gomock.Any(), workspaceID, gomock.Any(), gomock.Any()).Return(true, nil)
	mockAutomationRepo.EXPECT().UpdateNodeExecution(gomock.Any(), workspaceID, gomock.Any()).Return(nil)
	mockAutomationRepo.EXPECT().IncrementAutomationStat(gomock.Any(), workspaceID, "auto1", "completed").Return(nil)
	mockTimelineRepo.EXPECT().Create(gomock.Any(), workspaceID, gomock.Any()).Return(nil)

	// For second contact
	mockAutomationRepo.EXPECT().GetByID(gomock.Any(), workspaceID, "auto1").Return(automation, nil)
	mockContactRepo.EXPECT().GetContactByID(gomock.Any(), workspaceID, testContactIDFor("test2@example.com")).Return(contact2, nil)
	mockAutomationRepo.EXPECT().CreateNodeExecution(gomock.Any(), workspaceID, gomock.Any()).Return(nil)
	mockAutomationRepo.EXPECT().GetNodeExecutions(gomock.Any(), workspaceID, "ca2").Return([]*domain.NodeExecution{}, nil)
	mockContactListRepo.EXPECT().AddContactToList(gomock.Any(), workspaceID, gomock.Any()).Return(nil)
	mockContactListRepo.EXPECT().GetContactListIncludingRemoved(gomock.Any(), workspaceID, gomock.Any(), gomock.Any()).
		Return(&domain.ContactList{Status: domain.ContactListStatusActive}, nil)
	mockAutomationRepo.EXPECT().UpdateContactAutomationIfActive(gomock.Any(), workspaceID, gomock.Any(), gomock.Any()).Return(true, nil)
	mockAutomationRepo.EXPECT().UpdateNodeExecution(gomock.Any(), workspaceID, gomock.Any()).Return(nil)
	mockAutomationRepo.EXPECT().IncrementAutomationStat(gomock.Any(), workspaceID, "auto1", "completed").Return(nil)
	mockTimelineRepo.EXPECT().Create(gomock.Any(), workspaceID, gomock.Any()).Return(nil)

	processed, err := executor.ProcessBatch(context.Background(), 50)
	require.NoError(t, err)
	assert.Equal(t, 2, processed)
}

func TestAutomationExecutor_ProcessBatch_Empty(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockAutomationRepo := mocks.NewMockAutomationRepository(ctrl)
	mockLogger := setupMockLogger(ctrl)

	executor := &AutomationExecutor{
		automationRepo: mockAutomationRepo,
		nodeExecutors:  map[domain.NodeType]NodeExecutor{},
		logger:         mockLogger,
	}

	mockAutomationRepo.EXPECT().ClaimScheduledContactAutomationsGlobal(gomock.Any(), 50, inTickResumeLease).Return([]*domain.ContactAutomationWithWorkspace{}, nil)

	processed, err := executor.ProcessBatch(context.Background(), 50)
	require.NoError(t, err)
	assert.Equal(t, 0, processed)
}

func TestAutomationExecutor_ProcessBatch_PartialFailure(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockAutomationRepo := mocks.NewMockAutomationRepository(ctrl)
	mockContactRepo := mocks.NewMockContactRepository(ctrl)
	mockContactListRepo := mocks.NewMockContactListRepository(ctrl)
	mockTimelineRepo := mocks.NewMockContactTimelineRepository(ctrl)
	mockLogger := setupMockLogger(ctrl)

	executor := &AutomationExecutor{
		automationRepo:  mockAutomationRepo,
		contactRepo:     mockContactRepo,
		contactListRepo: mockContactListRepo,
		timelineRepo:    mockTimelineRepo,
		nodeExecutors: map[domain.NodeType]NodeExecutor{
			domain.NodeTypeAddToList: NewAddToListNodeExecutor(mockContactListRepo),
		},
		logger: mockLogger,
	}

	workspaceID := "ws1"
	nodeID := "terminal_node"

	claim := time.Now().UTC().Add(inTickResumeLease) // the claim token
	contacts := []*domain.ContactAutomationWithWorkspace{
		{
			WorkspaceID: workspaceID,
			ContactAutomation: domain.ContactAutomation{
				ID:            "ca1",
				AutomationID:  "auto1",
				ContactID:     testContactIDFor("test1@example.com"),
				ContactEmail:  "test1@example.com",
				CurrentNodeID: &nodeID,
				Status:        domain.ContactAutomationStatusActive,
				ScheduledAt:   &claim,
				MaxRetries:    3,
			},
		},
		{
			WorkspaceID: workspaceID,
			ContactAutomation: domain.ContactAutomation{
				ID:            "ca2",
				AutomationID:  "auto1",
				ContactID:     testContactIDFor("test2@example.com"),
				ContactEmail:  "test2@example.com",
				CurrentNodeID: &nodeID,
				Status:        domain.ContactAutomationStatusActive,
				ScheduledAt:   &claim,
			},
		},
	}

	// Terminal add_to_list node (no next node = completion)
	terminalNode := &domain.AutomationNode{
		ID:         nodeID,
		Type:       domain.NodeTypeAddToList,
		NextNodeID: nil,
		Config: map[string]interface{}{
			"list_id": "list1",
			"status":  "active",
		},
	}

	automation := &domain.Automation{
		ID:     "auto1",
		Name:   "Test Automation",
		Status: domain.AutomationStatusLive,
		Nodes:  []*domain.AutomationNode{terminalNode},
	}

	contact2 := &domain.Contact{Email: "test2@example.com"}

	mockAutomationRepo.EXPECT().ClaimScheduledContactAutomationsGlobal(gomock.Any(), 50, inTickResumeLease).Return(contacts, nil)

	mockAutomationRepo.EXPECT().RenewContactAutomationClaim(gomock.Any(), workspaceID, "ca1", claim, inTickResumeLease).Return(time.Now().Add(inTickResumeLease), true, nil)
	mockAutomationRepo.EXPECT().RenewContactAutomationClaim(gomock.Any(), workspaceID, "ca2", claim, inTickResumeLease).Return(time.Now().Add(inTickResumeLease), true, nil)

	// First contact fails
	mockAutomationRepo.EXPECT().GetByID(gomock.Any(), workspaceID, "auto1").Return(automation, nil)
	mockContactRepo.EXPECT().GetContactByID(gomock.Any(), workspaceID, testContactIDFor("test1@example.com")).Return(nil, errors.New("contact not found"))
	mockAutomationRepo.EXPECT().CreateNodeExecution(gomock.Any(), workspaceID, gomock.Any()).Return(nil)
	mockAutomationRepo.EXPECT().UpdateContactAutomationIfActive(gomock.Any(), workspaceID, gomock.Any(), gomock.Any()).Return(true, nil)

	// Second contact succeeds
	mockAutomationRepo.EXPECT().GetByID(gomock.Any(), workspaceID, "auto1").Return(automation, nil)
	mockContactRepo.EXPECT().GetContactByID(gomock.Any(), workspaceID, testContactIDFor("test2@example.com")).Return(contact2, nil)
	mockAutomationRepo.EXPECT().CreateNodeExecution(gomock.Any(), workspaceID, gomock.Any()).Return(nil)
	mockAutomationRepo.EXPECT().GetNodeExecutions(gomock.Any(), workspaceID, "ca2").Return([]*domain.NodeExecution{}, nil)
	mockContactListRepo.EXPECT().AddContactToList(gomock.Any(), workspaceID, gomock.Any()).Return(nil)
	mockContactListRepo.EXPECT().GetContactListIncludingRemoved(gomock.Any(), workspaceID, gomock.Any(), gomock.Any()).
		Return(&domain.ContactList{Status: domain.ContactListStatusActive}, nil)
	mockAutomationRepo.EXPECT().UpdateContactAutomationIfActive(gomock.Any(), workspaceID, gomock.Any(), gomock.Any()).Return(true, nil)
	mockAutomationRepo.EXPECT().UpdateNodeExecution(gomock.Any(), workspaceID, gomock.Any()).Return(nil)
	mockAutomationRepo.EXPECT().IncrementAutomationStat(gomock.Any(), workspaceID, "auto1", "completed").Return(nil)
	mockTimelineRepo.EXPECT().Create(gomock.Any(), workspaceID, gomock.Any()).Return(nil)

	processed, err := executor.ProcessBatch(context.Background(), 50)
	require.NoError(t, err)
	// Both are "processed" - first one scheduled for retry, second one completed
	// The handleError function handles errors internally and returns nil
	assert.Equal(t, 2, processed)
}

func TestAutomationExecutor_handleError_Retry(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockAutomationRepo := mocks.NewMockAutomationRepository(ctrl)
	mockLogger := setupMockLogger(ctrl)

	executor := &AutomationExecutor{
		automationRepo: mockAutomationRepo,
		logger:         mockLogger,
	}

	workspaceID := "ws1"
	nodeID := "node1"

	ca := &domain.ContactAutomation{
		ID:            "ca1",
		AutomationID:  "auto1",
		ContactID:     testContactIDFor("test@example.com"),
		ContactEmail:  "test@example.com",
		CurrentNodeID: &nodeID,
		Status:        domain.ContactAutomationStatusActive,
		RetryCount:    0,
		MaxRetries:    3,
	}

	mockAutomationRepo.EXPECT().CreateNodeExecution(gomock.Any(), workspaceID, gomock.Any()).Return(nil)
	mockAutomationRepo.EXPECT().UpdateContactAutomationIfActive(gomock.Any(), workspaceID, gomock.Any(), gomock.Any()).Return(true, nil)

	err := executor.handleError(context.Background(), workspaceID, positionOf(ca), ca, nil, errors.New("test error"), "test context")
	require.NoError(t, err)

	assert.Equal(t, 1, ca.RetryCount)
	assert.NotNil(t, ca.ScheduledAt)
	assert.Contains(t, *ca.LastError, "test error")
	// Should have exponential backoff - 2 minutes for first retry (1<<1 = 2)
	expectedTime := time.Now().UTC().Add(2 * time.Minute)
	assert.WithinDuration(t, expectedTime, *ca.ScheduledAt, 10*time.Second)
}

func TestAutomationExecutor_handleError_MaxRetriesExceeded(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockAutomationRepo := mocks.NewMockAutomationRepository(ctrl)
	mockTimelineRepo := mocks.NewMockContactTimelineRepository(ctrl)
	mockLogger := setupMockLogger(ctrl)

	executor := &AutomationExecutor{
		automationRepo: mockAutomationRepo,
		timelineRepo:   mockTimelineRepo,
		logger:         mockLogger,
	}

	workspaceID := "ws1"
	nodeID := "node1"

	ca := &domain.ContactAutomation{
		ID:            "ca1",
		AutomationID:  "auto1",
		ContactID:     testContactIDFor("test@example.com"),
		ContactEmail:  "test@example.com",
		CurrentNodeID: &nodeID,
		Status:        domain.ContactAutomationStatusActive,
		RetryCount:    2,
		MaxRetries:    3,
		// The in-tick lease an earlier step of the tick left on the row
		ScheduledAt: func() *time.Time { at := time.Now().Add(inTickResumeLease); return &at }(),
	}

	mockAutomationRepo.EXPECT().IncrementAutomationStat(gomock.Any(), workspaceID, "auto1", "failed").Return(nil)
	mockAutomationRepo.EXPECT().CreateNodeExecution(gomock.Any(), workspaceID, gomock.Any()).Return(nil)
	mockAutomationRepo.EXPECT().UpdateContactAutomationIfActive(gomock.Any(), workspaceID, gomock.Any(), gomock.Any()).Return(true, nil)
	mockTimelineRepo.EXPECT().Create(gomock.Any(), workspaceID, gomock.Any()).Return(nil)

	err := executor.handleError(context.Background(), workspaceID, positionOf(ca), ca, nil, errors.New("test error"), "test context")
	require.NoError(t, err)

	assert.Equal(t, 3, ca.RetryCount)
	assert.Equal(t, domain.ContactAutomationStatusFailed, ca.Status)
	// A failed journey is over: like a completed or exited one, it carries no resume time
	assert.Nil(t, ca.ScheduledAt)
}

func TestAutomationExecutor_createNodeExecution(t *testing.T) {
	executor := &AutomationExecutor{}

	ca := &domain.ContactAutomation{
		ID:           "ca1",
		AutomationID: "auto1",
		ContactID:    testContactIDFor("test@example.com"),
		ContactEmail: "test@example.com",
	}

	node := &domain.AutomationNode{
		ID:   "node1",
		Type: domain.NodeTypeDelay,
	}

	entry := executor.createNodeExecution(ca, node, domain.NodeActionProcessing)

	assert.NotEmpty(t, entry.ID)
	assert.Equal(t, "ca1", entry.ContactAutomationID)
	assert.Equal(t, "node1", entry.NodeID)
	assert.Equal(t, domain.NodeTypeDelay, entry.NodeType)
	assert.Equal(t, domain.NodeActionProcessing, entry.Action)
	assert.NotZero(t, entry.EnteredAt)
}

func TestAutomationExecutor_buildContextFromNodeExecutions(t *testing.T) {
	t.Run("aggregates completed entries by nodeID", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		mockAutomationRepo := mocks.NewMockAutomationRepository(ctrl)
		mockLogger := setupMockLogger(ctrl)

		executor := &AutomationExecutor{
			automationRepo: mockAutomationRepo,
			logger:         mockLogger,
		}

		workspaceID := "ws1"
		contactAutomationID := "ca1"

		entries := []*domain.NodeExecution{
			{
				ID:                  "exec1",
				ContactAutomationID: contactAutomationID,
				NodeID:              "delay_node1",
				NodeType:            domain.NodeTypeDelay,
				Action:              domain.NodeActionCompleted,
				Output: map[string]interface{}{
					"node_type":      "delay",
					"delay_duration": 30,
					"delay_unit":     "minutes",
				},
			},
			{
				ID:                  "exec2",
				ContactAutomationID: contactAutomationID,
				NodeID:              "email_node2",
				NodeType:            domain.NodeTypeEmail,
				Action:              domain.NodeActionCompleted,
				Output: map[string]interface{}{
					"node_type":   "email",
					"template_id": "tpl123",
					"message_id":  "msg456",
				},
			},
		}

		mockAutomationRepo.EXPECT().
			GetNodeExecutions(gomock.Any(), workspaceID, contactAutomationID).
			Return(entries, nil)

		ctx := context.Background()
		result, err := executor.buildContextFromNodeExecutions(ctx, workspaceID, contactAutomationID)
		require.NoError(t, err)

		// Verify context contains entries keyed by nodeID
		assert.Len(t, result, 2)

		delayOutput, ok := result["delay_node1"].(map[string]interface{})
		require.True(t, ok)
		assert.Equal(t, "delay", delayOutput["node_type"])
		assert.Equal(t, 30, delayOutput["delay_duration"])

		emailOutput, ok := result["email_node2"].(map[string]interface{})
		require.True(t, ok)
		assert.Equal(t, "email", emailOutput["node_type"])
		assert.Equal(t, "tpl123", emailOutput["template_id"])
	})

	t.Run("skips non-completed entries", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		mockAutomationRepo := mocks.NewMockAutomationRepository(ctrl)
		mockLogger := setupMockLogger(ctrl)

		executor := &AutomationExecutor{
			automationRepo: mockAutomationRepo,
			logger:         mockLogger,
		}

		workspaceID := "ws1"
		contactAutomationID := "ca1"

		entries := []*domain.NodeExecution{
			{
				ID:                  "exec1",
				ContactAutomationID: contactAutomationID,
				NodeID:              "delay_node1",
				NodeType:            domain.NodeTypeDelay,
				Action:              domain.NodeActionCompleted,
				Output: map[string]interface{}{
					"node_type": "delay",
				},
			},
			{
				ID:                  "exec2",
				ContactAutomationID: contactAutomationID,
				NodeID:              "email_node2",
				NodeType:            domain.NodeTypeEmail,
				Action:              domain.NodeActionProcessing, // Not completed
				Output: map[string]interface{}{
					"node_type": "email",
				},
			},
			{
				ID:                  "exec3",
				ContactAutomationID: contactAutomationID,
				NodeID:              "branch_node3",
				NodeType:            domain.NodeTypeBranch,
				Action:              domain.NodeActionFailed, // Not completed
				Output: map[string]interface{}{
					"node_type": "branch",
				},
			},
		}

		mockAutomationRepo.EXPECT().
			GetNodeExecutions(gomock.Any(), workspaceID, contactAutomationID).
			Return(entries, nil)

		ctx := context.Background()
		result, err := executor.buildContextFromNodeExecutions(ctx, workspaceID, contactAutomationID)
		require.NoError(t, err)

		// Only completed entries should be in context
		assert.Len(t, result, 1)
		_, hasDelay := result["delay_node1"]
		assert.True(t, hasDelay)
		_, hasEmail := result["email_node2"]
		assert.False(t, hasEmail)
		_, hasBranch := result["branch_node3"]
		assert.False(t, hasBranch)
	})

	t.Run("skips entries with nil output", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		mockAutomationRepo := mocks.NewMockAutomationRepository(ctrl)
		mockLogger := setupMockLogger(ctrl)

		executor := &AutomationExecutor{
			automationRepo: mockAutomationRepo,
			logger:         mockLogger,
		}

		workspaceID := "ws1"
		contactAutomationID := "ca1"

		entries := []*domain.NodeExecution{
			{
				ID:                  "exec1",
				ContactAutomationID: contactAutomationID,
				NodeID:              "delay_node1",
				NodeType:            domain.NodeTypeDelay,
				Action:              domain.NodeActionCompleted,
				Output:              nil, // No output
			},
			{
				ID:                  "exec2",
				ContactAutomationID: contactAutomationID,
				NodeID:              "email_node2",
				NodeType:            domain.NodeTypeEmail,
				Action:              domain.NodeActionCompleted,
				Output: map[string]interface{}{
					"node_type": "email",
				},
			},
		}

		mockAutomationRepo.EXPECT().
			GetNodeExecutions(gomock.Any(), workspaceID, contactAutomationID).
			Return(entries, nil)

		ctx := context.Background()
		result, err := executor.buildContextFromNodeExecutions(ctx, workspaceID, contactAutomationID)
		require.NoError(t, err)

		// Only entries with non-nil output should be in context
		assert.Len(t, result, 1)
		_, hasDelay := result["delay_node1"]
		assert.False(t, hasDelay)
		_, hasEmail := result["email_node2"]
		assert.True(t, hasEmail)
	})

	t.Run("returns empty map when no entries exist", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		mockAutomationRepo := mocks.NewMockAutomationRepository(ctrl)
		mockLogger := setupMockLogger(ctrl)

		executor := &AutomationExecutor{
			automationRepo: mockAutomationRepo,
			logger:         mockLogger,
		}

		workspaceID := "ws1"
		contactAutomationID := "ca1"

		mockAutomationRepo.EXPECT().
			GetNodeExecutions(gomock.Any(), workspaceID, contactAutomationID).
			Return([]*domain.NodeExecution{}, nil)

		ctx := context.Background()
		result, err := executor.buildContextFromNodeExecutions(ctx, workspaceID, contactAutomationID)
		require.NoError(t, err)

		assert.NotNil(t, result)
		assert.Len(t, result, 0)
	})

	t.Run("returns error when repository fails", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		mockAutomationRepo := mocks.NewMockAutomationRepository(ctrl)
		mockLogger := setupMockLogger(ctrl)

		executor := &AutomationExecutor{
			automationRepo: mockAutomationRepo,
			logger:         mockLogger,
		}

		workspaceID := "ws1"
		contactAutomationID := "ca1"

		mockAutomationRepo.EXPECT().
			GetNodeExecutions(gomock.Any(), workspaceID, contactAutomationID).
			Return(nil, errors.New("database error"))

		ctx := context.Background()
		result, err := executor.buildContextFromNodeExecutions(ctx, workspaceID, contactAutomationID)
		require.Error(t, err)
		assert.Nil(t, result)
		assert.Contains(t, err.Error(), "database error")
	})
}

func TestAutomationExecutor_Execute_PassesExecutionContext(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockAutomationRepo := mocks.NewMockAutomationRepository(ctrl)
	mockContactRepo := mocks.NewMockContactRepository(ctrl)
	mockTimelineRepo := mocks.NewMockContactTimelineRepository(ctrl)
	mockLogger := setupMockLogger(ctrl)

	// Create a custom node executor that verifies ExecutionContext is passed
	var capturedContext map[string]interface{}
	customExecutor := &testNodeExecutor{
		nodeType: domain.NodeTypeDelay,
		execute: func(ctx context.Context, params NodeExecutionParams) (*NodeExecutionResult, error) {
			capturedContext = params.ExecutionContext
			// Return nil NextNodeID to complete the automation (terminal node)
			return &NodeExecutionResult{
				NextNodeID: nil,
				Status:     domain.ContactAutomationStatusActive,
				Output: map[string]interface{}{
					"node_type": "delay",
				},
			}, nil
		},
	}

	executor := &AutomationExecutor{
		automationRepo: mockAutomationRepo,
		contactRepo:    mockContactRepo,
		timelineRepo:   mockTimelineRepo,
		nodeExecutors: map[domain.NodeType]NodeExecutor{
			domain.NodeTypeDelay: customExecutor,
		},
		logger: mockLogger,
	}

	workspaceID := "ws1"
	nodeID := "delay_node"

	contactAutomation := &domain.ContactAutomation{
		ID:            "ca1",
		AutomationID:  "auto1",
		ContactID:     testContactIDFor("test@example.com"),
		ContactEmail:  "test@example.com",
		CurrentNodeID: &nodeID,
		Status:        domain.ContactAutomationStatusActive,
	}

	delayNode := &domain.AutomationNode{
		ID:     nodeID,
		Type:   domain.NodeTypeDelay,
		Config: map[string]interface{}{},
	}

	automation := &domain.Automation{
		ID:     "auto1",
		Name:   "Test Automation",
		Status: domain.AutomationStatusLive,
		Nodes:  []*domain.AutomationNode{delayNode},
	}

	contact := &domain.Contact{Email: "test@example.com"}

	// Previous node executions that should be passed as context
	previousExecutions := []*domain.NodeExecution{
		{
			ID:                  "exec1",
			ContactAutomationID: "ca1",
			NodeID:              "trigger_node",
			NodeType:            domain.NodeTypeTrigger,
			Action:              domain.NodeActionCompleted,
			Output: map[string]interface{}{
				"node_type":    "trigger",
				"trigger_data": "test_value",
			},
		},
	}

	mockAutomationRepo.EXPECT().GetByID(gomock.Any(), workspaceID, "auto1").Return(automation, nil)
	mockContactRepo.EXPECT().GetContactByID(gomock.Any(), workspaceID, testContactIDFor("test@example.com")).Return(contact, nil)
	mockAutomationRepo.EXPECT().CreateNodeExecution(gomock.Any(), workspaceID, gomock.Any()).Return(nil)
	mockAutomationRepo.EXPECT().GetNodeExecutions(gomock.Any(), workspaceID, "ca1").Return(previousExecutions, nil)
	mockAutomationRepo.EXPECT().UpdateContactAutomationIfActive(gomock.Any(), workspaceID, gomock.Any(), gomock.Any()).Return(true, nil)
	mockAutomationRepo.EXPECT().UpdateNodeExecution(gomock.Any(), workspaceID, gomock.Any()).Return(nil)
	mockAutomationRepo.EXPECT().IncrementAutomationStat(gomock.Any(), workspaceID, "auto1", "completed").Return(nil)
	mockTimelineRepo.EXPECT().Create(gomock.Any(), workspaceID, gomock.Any()).Return(nil)

	err := executor.Execute(context.Background(), workspaceID, contactAutomation)
	require.NoError(t, err)

	// Verify that ExecutionContext was populated with previous node outputs
	require.NotNil(t, capturedContext)
	assert.Len(t, capturedContext, 1)

	triggerOutput, ok := capturedContext["trigger_node"].(map[string]interface{})
	require.True(t, ok)
	assert.Equal(t, "trigger", triggerOutput["node_type"])
	assert.Equal(t, "test_value", triggerOutput["trigger_data"])
}

// testNodeExecutor is a test helper that implements NodeExecutor
type testNodeExecutor struct {
	nodeType domain.NodeType
	execute  func(ctx context.Context, params NodeExecutionParams) (*NodeExecutionResult, error)
}

func (e *testNodeExecutor) NodeType() domain.NodeType {
	return e.nodeType
}

func (e *testNodeExecutor) Execute(ctx context.Context, params NodeExecutionParams) (*NodeExecutionResult, error) {
	return e.execute(ctx, params)
}

// Webhook Node Integration Tests

func TestAutomationExecutor_Execute_WebhookNode_Success(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockAutomationRepo := mocks.NewMockAutomationRepository(ctrl)
	mockContactRepo := mocks.NewMockContactRepository(ctrl)
	mockTimelineRepo := mocks.NewMockContactTimelineRepository(ctrl)
	mockLogger := setupMockLogger(ctrl)

	// Create a test HTTP server that simulates an external webhook endpoint
	webhookCalled := false
	var receivedPayload map[string]interface{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		webhookCalled = true
		// Verify request method and headers
		assert.Equal(t, "POST", r.Method)
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))

		// Parse the received payload
		json.NewDecoder(r.Body).Decode(&receivedPayload)

		// Return a JSON response
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(map[string]interface{}{
			"success":    true,
			"webhook_id": "wh_12345",
			"processed":  true,
		})
	}))
	defer server.Close()

	// Create executor with webhook node executor
	executor := &AutomationExecutor{
		automationRepo: mockAutomationRepo,
		contactRepo:    mockContactRepo,
		timelineRepo:   mockTimelineRepo,
		nodeExecutors: map[domain.NodeType]NodeExecutor{
			domain.NodeTypeWebhook: NewWebhookNodeExecutor(mockLogger, permissiveWebhookClient()),
		},
		logger: mockLogger,
	}

	workspaceID := "ws1"
	automationID := "auto1"
	nodeID := "webhook_node1"

	contactAutomation := &domain.ContactAutomation{
		ID:            "ca1",
		AutomationID:  automationID,
		ContactID:     testContactIDFor("test@example.com"),
		ContactEmail:  "test@example.com",
		CurrentNodeID: &nodeID,
		Status:        domain.ContactAutomationStatusActive,
		MaxRetries:    3,
	}

	// Terminal webhook node (no NextNodeID)
	webhookNode := &domain.AutomationNode{
		ID:         nodeID,
		Type:       domain.NodeTypeWebhook,
		NextNodeID: nil,
		Config: map[string]interface{}{
			"url": server.URL,
		},
	}

	automation := &domain.Automation{
		ID:     automationID,
		Name:   "Test Webhook Automation",
		Status: domain.AutomationStatusLive,
		Nodes:  []*domain.AutomationNode{webhookNode},
	}

	contact := &domain.Contact{
		Email: "test@example.com",
	}

	// Set expectations
	mockAutomationRepo.EXPECT().GetByID(gomock.Any(), workspaceID, automationID).Return(automation, nil)
	mockContactRepo.EXPECT().GetContactByID(gomock.Any(), workspaceID, testContactIDFor("test@example.com")).Return(contact, nil)
	mockAutomationRepo.EXPECT().CreateNodeExecution(gomock.Any(), workspaceID, gomock.Any()).Return(nil)
	mockAutomationRepo.EXPECT().GetNodeExecutions(gomock.Any(), workspaceID, "ca1").Return([]*domain.NodeExecution{}, nil)
	mockAutomationRepo.EXPECT().UpdateContactAutomationIfActive(gomock.Any(), workspaceID, gomock.Any(), gomock.Any()).Return(true, nil)
	mockAutomationRepo.EXPECT().UpdateNodeExecution(gomock.Any(), workspaceID, gomock.Any()).Return(nil)
	mockAutomationRepo.EXPECT().IncrementAutomationStat(gomock.Any(), workspaceID, automationID, "completed").Return(nil)
	mockTimelineRepo.EXPECT().Create(gomock.Any(), workspaceID, gomock.Any()).Return(nil)

	// Execute
	err := executor.Execute(context.Background(), workspaceID, contactAutomation)
	require.NoError(t, err)

	// Verify webhook was called
	assert.True(t, webhookCalled, "Webhook endpoint should have been called")

	// Verify payload contained contact data
	assert.Equal(t, "test@example.com", receivedPayload["email"])
	assert.Equal(t, automationID, receivedPayload["automation_id"])
	assert.Equal(t, "Test Webhook Automation", receivedPayload["automation_name"])
	assert.Equal(t, nodeID, receivedPayload["node_id"])
	assert.NotEmpty(t, receivedPayload["timestamp"])

	// Verify contact automation completed (terminal node)
	assert.Nil(t, contactAutomation.CurrentNodeID)
	assert.Equal(t, domain.ContactAutomationStatusCompleted, contactAutomation.Status)
}

func TestAutomationExecutor_Execute_WebhookNode_WithSecret(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockAutomationRepo := mocks.NewMockAutomationRepository(ctrl)
	mockContactRepo := mocks.NewMockContactRepository(ctrl)
	mockTimelineRepo := mocks.NewMockContactTimelineRepository(ctrl)
	mockLogger := setupMockLogger(ctrl)

	// Create a test HTTP server that verifies the Authorization header
	var receivedAuthHeader string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedAuthHeader = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"ok": true}`))
	}))
	defer server.Close()

	executor := &AutomationExecutor{
		automationRepo: mockAutomationRepo,
		contactRepo:    mockContactRepo,
		timelineRepo:   mockTimelineRepo,
		nodeExecutors: map[domain.NodeType]NodeExecutor{
			domain.NodeTypeWebhook: NewWebhookNodeExecutor(mockLogger, permissiveWebhookClient()),
		},
		logger: mockLogger,
	}

	workspaceID := "ws1"
	nodeID := "webhook_node1"

	contactAutomation := &domain.ContactAutomation{
		ID:            "ca1",
		AutomationID:  "auto1",
		ContactID:     testContactIDFor("test@example.com"),
		ContactEmail:  "test@example.com",
		CurrentNodeID: &nodeID,
		Status:        domain.ContactAutomationStatusActive,
	}

	// Terminal webhook node (no NextNodeID)
	webhookNode := &domain.AutomationNode{
		ID:         nodeID,
		Type:       domain.NodeTypeWebhook,
		NextNodeID: nil,
		Config: map[string]interface{}{
			"url":    server.URL,
			"secret": "my-api-secret-token",
		},
	}

	automation := &domain.Automation{
		ID:     "auto1",
		Name:   "Test Automation",
		Status: domain.AutomationStatusLive,
		Nodes:  []*domain.AutomationNode{webhookNode},
	}

	contact := &domain.Contact{Email: "test@example.com"}

	mockAutomationRepo.EXPECT().GetByID(gomock.Any(), workspaceID, "auto1").Return(automation, nil)
	mockContactRepo.EXPECT().GetContactByID(gomock.Any(), workspaceID, testContactIDFor("test@example.com")).Return(contact, nil)
	mockAutomationRepo.EXPECT().CreateNodeExecution(gomock.Any(), workspaceID, gomock.Any()).Return(nil)
	mockAutomationRepo.EXPECT().GetNodeExecutions(gomock.Any(), workspaceID, "ca1").Return([]*domain.NodeExecution{}, nil)
	mockAutomationRepo.EXPECT().UpdateContactAutomationIfActive(gomock.Any(), workspaceID, gomock.Any(), gomock.Any()).Return(true, nil)
	mockAutomationRepo.EXPECT().UpdateNodeExecution(gomock.Any(), workspaceID, gomock.Any()).Return(nil)
	mockAutomationRepo.EXPECT().IncrementAutomationStat(gomock.Any(), workspaceID, "auto1", "completed").Return(nil)
	mockTimelineRepo.EXPECT().Create(gomock.Any(), workspaceID, gomock.Any()).Return(nil)

	err := executor.Execute(context.Background(), workspaceID, contactAutomation)
	require.NoError(t, err)

	// Verify Authorization header was sent
	assert.Equal(t, "Bearer my-api-secret-token", receivedAuthHeader)
}

func TestAutomationExecutor_Execute_WebhookNode_ServerError_TriggersRetry(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockAutomationRepo := mocks.NewMockAutomationRepository(ctrl)
	mockContactRepo := mocks.NewMockContactRepository(ctrl)
	mockLogger := setupMockLogger(ctrl)

	// Create a test HTTP server that returns 500 error
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(`{"error": "internal server error"}`))
	}))
	defer server.Close()

	executor := &AutomationExecutor{
		automationRepo: mockAutomationRepo,
		contactRepo:    mockContactRepo,
		nodeExecutors: map[domain.NodeType]NodeExecutor{
			domain.NodeTypeWebhook: NewWebhookNodeExecutor(mockLogger, permissiveWebhookClient()),
		},
		logger: mockLogger,
	}

	workspaceID := "ws1"
	nodeID := "webhook_node1"

	contactAutomation := &domain.ContactAutomation{
		ID:            "ca1",
		AutomationID:  "auto1",
		ContactID:     testContactIDFor("test@example.com"),
		ContactEmail:  "test@example.com",
		CurrentNodeID: &nodeID,
		Status:        domain.ContactAutomationStatusActive,
		RetryCount:    0,
		MaxRetries:    3,
	}

	webhookNode := &domain.AutomationNode{
		ID:   nodeID,
		Type: domain.NodeTypeWebhook,
		Config: map[string]interface{}{
			"url": server.URL,
		},
	}

	automation := &domain.Automation{
		ID:     "auto1",
		Name:   "Test Automation",
		Status: domain.AutomationStatusLive,
		Nodes:  []*domain.AutomationNode{webhookNode},
	}

	contact := &domain.Contact{Email: "test@example.com"}

	mockAutomationRepo.EXPECT().GetByID(gomock.Any(), workspaceID, "auto1").Return(automation, nil)
	mockContactRepo.EXPECT().GetContactByID(gomock.Any(), workspaceID, testContactIDFor("test@example.com")).Return(contact, nil)
	mockAutomationRepo.EXPECT().CreateNodeExecution(gomock.Any(), workspaceID, gomock.Any()).Return(nil)
	mockAutomationRepo.EXPECT().GetNodeExecutions(gomock.Any(), workspaceID, "ca1").Return([]*domain.NodeExecution{}, nil)
	// Node execution is updated with failure before error handling
	mockAutomationRepo.EXPECT().UpdateNodeExecution(gomock.Any(), workspaceID, gomock.Any()).Return(nil)
	// Error handling expects these calls for retry
	mockAutomationRepo.EXPECT().CreateNodeExecution(gomock.Any(), workspaceID, gomock.Any()).Return(nil)
	mockAutomationRepo.EXPECT().UpdateContactAutomationIfActive(gomock.Any(), workspaceID, gomock.Any(), gomock.Any()).Return(true, nil)

	err := executor.Execute(context.Background(), workspaceID, contactAutomation)
	require.NoError(t, err) // Error is handled internally, returns nil

	// Verify retry was scheduled
	assert.Equal(t, 1, contactAutomation.RetryCount)
	assert.NotNil(t, contactAutomation.LastError)
	assert.Contains(t, *contactAutomation.LastError, "webhook returned server error")
	assert.Contains(t, *contactAutomation.LastError, "500")
	assert.NotNil(t, contactAutomation.ScheduledAt)
}

// A target the guard refuses goes through the same retry path as any other
// webhook failure: the journey is rescheduled, and fails only once its retries
// are spent. The receiver answers 500 so that a run without the guard takes this
// very path too, and fails on the assertions below rather than somewhere else.
func TestAutomationExecutor_Execute_WebhookNode_PrivateTargetRefused_IsRetried(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockAutomationRepo := mocks.NewMockAutomationRepository(ctrl)
	mockContactRepo := mocks.NewMockContactRepository(ctrl)
	mockLogger := setupMockLogger(ctrl)

	var hits int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error": "internal server error"}`))
	}))
	defer server.Close()

	executor := &AutomationExecutor{
		automationRepo: mockAutomationRepo,
		contactRepo:    mockContactRepo,
		nodeExecutors: map[domain.NodeType]NodeExecutor{
			domain.NodeTypeWebhook: NewWebhookNodeExecutor(mockLogger, safehttpclient.New()),
		},
		logger: mockLogger,
	}

	workspaceID := "ws1"
	nodeID := "webhook_node1"
	contactAutomation := &domain.ContactAutomation{
		ID:            "ca1",
		AutomationID:  "auto1",
		ContactID:     testContactIDFor("test@example.com"),
		ContactEmail:  "test@example.com",
		CurrentNodeID: &nodeID,
		Status:        domain.ContactAutomationStatusActive,
		RetryCount:    0,
		MaxRetries:    3,
	}
	automation := &domain.Automation{
		ID:     "auto1",
		Name:   "Test Automation",
		Status: domain.AutomationStatusLive,
		Nodes: []*domain.AutomationNode{{
			ID:     nodeID,
			Type:   domain.NodeTypeWebhook,
			Config: map[string]interface{}{"url": server.URL},
		}},
	}

	mockAutomationRepo.EXPECT().GetByID(gomock.Any(), workspaceID, "auto1").Return(automation, nil)
	mockContactRepo.EXPECT().GetContactByID(gomock.Any(), workspaceID, testContactIDFor("test@example.com")).Return(&domain.Contact{Email: "test@example.com"}, nil)
	mockAutomationRepo.EXPECT().CreateNodeExecution(gomock.Any(), workspaceID, gomock.Any()).Return(nil)
	mockAutomationRepo.EXPECT().GetNodeExecutions(gomock.Any(), workspaceID, "ca1").Return([]*domain.NodeExecution{}, nil)
	var failed *domain.NodeExecution
	mockAutomationRepo.EXPECT().UpdateNodeExecution(gomock.Any(), workspaceID, gomock.Any()).
		DoAndReturn(func(_ context.Context, _ string, entry *domain.NodeExecution) error {
			failed = entry
			return nil
		})
	// handleError: its own failed row, then the rescheduled journey.
	mockAutomationRepo.EXPECT().CreateNodeExecution(gomock.Any(), workspaceID, gomock.Any()).Return(nil)
	mockAutomationRepo.EXPECT().UpdateContactAutomationIfActive(gomock.Any(), workspaceID, gomock.Any(), gomock.Any()).Return(true, nil)

	require.NoError(t, executor.Execute(context.Background(), workspaceID, contactAutomation))

	require.NotNil(t, failed)
	assert.Equal(t, domain.NodeActionFailed, failed.Action)
	require.NotNil(t, failed.Error)
	assert.Contains(t, *failed.Error, "WEBHOOK_DELIVERY_ALLOW_PRIVATE_HOSTS")
	// createNodeExecution starts Output as an empty map, so it is not nil.
	assert.NotContains(t, failed.Output, "response", "nothing from a refused target is stored")
	assert.NotContains(t, failed.Output, "status_code")

	assert.Equal(t, 1, contactAutomation.RetryCount)
	assert.NotNil(t, contactAutomation.ScheduledAt, "the journey is rescheduled, not failed")
	assert.Equal(t, domain.ContactAutomationStatusActive, contactAutomation.Status)
	require.NotNil(t, contactAutomation.LastError)
	assert.Contains(t, *contactAutomation.LastError, "WEBHOOK_DELIVERY_ALLOW_PRIVATE_HOSTS")
	assert.Equal(t, int32(0), atomic.LoadInt32(&hits), "a refused target must never be contacted")
}

func TestAutomationExecutor_Execute_WebhookNode_ClientError_TriggersRetry(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockAutomationRepo := mocks.NewMockAutomationRepository(ctrl)
	mockContactRepo := mocks.NewMockContactRepository(ctrl)
	mockLogger := setupMockLogger(ctrl)

	// Create a test HTTP server that returns 400 error
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"error": "bad request"}`))
	}))
	defer server.Close()

	executor := &AutomationExecutor{
		automationRepo: mockAutomationRepo,
		contactRepo:    mockContactRepo,
		nodeExecutors: map[domain.NodeType]NodeExecutor{
			domain.NodeTypeWebhook: NewWebhookNodeExecutor(mockLogger, permissiveWebhookClient()),
		},
		logger: mockLogger,
	}

	workspaceID := "ws1"
	nodeID := "webhook_node1"

	contactAutomation := &domain.ContactAutomation{
		ID:            "ca1",
		AutomationID:  "auto1",
		ContactID:     testContactIDFor("test@example.com"),
		ContactEmail:  "test@example.com",
		CurrentNodeID: &nodeID,
		Status:        domain.ContactAutomationStatusActive,
		RetryCount:    0,
		MaxRetries:    3,
	}

	webhookNode := &domain.AutomationNode{
		ID:   nodeID,
		Type: domain.NodeTypeWebhook,
		Config: map[string]interface{}{
			"url": server.URL,
		},
	}

	automation := &domain.Automation{
		ID:     "auto1",
		Name:   "Test Automation",
		Status: domain.AutomationStatusLive,
		Nodes:  []*domain.AutomationNode{webhookNode},
	}

	contact := &domain.Contact{Email: "test@example.com"}

	mockAutomationRepo.EXPECT().GetByID(gomock.Any(), workspaceID, "auto1").Return(automation, nil)
	mockContactRepo.EXPECT().GetContactByID(gomock.Any(), workspaceID, testContactIDFor("test@example.com")).Return(contact, nil)
	mockAutomationRepo.EXPECT().CreateNodeExecution(gomock.Any(), workspaceID, gomock.Any()).Return(nil)
	mockAutomationRepo.EXPECT().GetNodeExecutions(gomock.Any(), workspaceID, "ca1").Return([]*domain.NodeExecution{}, nil)
	// Node execution is updated with failure before error handling
	mockAutomationRepo.EXPECT().UpdateNodeExecution(gomock.Any(), workspaceID, gomock.Any()).Return(nil)
	// Error handling expects these calls
	mockAutomationRepo.EXPECT().CreateNodeExecution(gomock.Any(), workspaceID, gomock.Any()).Return(nil)
	mockAutomationRepo.EXPECT().UpdateContactAutomationIfActive(gomock.Any(), workspaceID, gomock.Any(), gomock.Any()).Return(true, nil)

	err := executor.Execute(context.Background(), workspaceID, contactAutomation)
	require.NoError(t, err)

	// Verify error was recorded (4xx errors also trigger retry in the executor)
	assert.Equal(t, 1, contactAutomation.RetryCount)
	assert.NotNil(t, contactAutomation.LastError)
	assert.Contains(t, *contactAutomation.LastError, "webhook returned client error")
	assert.Contains(t, *contactAutomation.LastError, "400")
}

func TestAutomationExecutor_Execute_WebhookNode_TerminalNode(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockAutomationRepo := mocks.NewMockAutomationRepository(ctrl)
	mockContactRepo := mocks.NewMockContactRepository(ctrl)
	mockTimelineRepo := mocks.NewMockContactTimelineRepository(ctrl)
	mockLogger := setupMockLogger(ctrl)

	// Create a test HTTP server
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"success": true}`))
	}))
	defer server.Close()

	executor := &AutomationExecutor{
		automationRepo: mockAutomationRepo,
		contactRepo:    mockContactRepo,
		timelineRepo:   mockTimelineRepo,
		nodeExecutors: map[domain.NodeType]NodeExecutor{
			domain.NodeTypeWebhook: NewWebhookNodeExecutor(mockLogger, permissiveWebhookClient()),
		},
		logger: mockLogger,
	}

	workspaceID := "ws1"
	nodeID := "webhook_terminal"

	contactAutomation := &domain.ContactAutomation{
		ID:            "ca1",
		AutomationID:  "auto1",
		ContactID:     testContactIDFor("test@example.com"),
		ContactEmail:  "test@example.com",
		CurrentNodeID: &nodeID,
		Status:        domain.ContactAutomationStatusActive,
	}

	// Webhook node with no NextNodeID - terminal node
	webhookNode := &domain.AutomationNode{
		ID:         nodeID,
		Type:       domain.NodeTypeWebhook,
		NextNodeID: nil, // Terminal node
		Config: map[string]interface{}{
			"url": server.URL,
		},
	}

	automation := &domain.Automation{
		ID:     "auto1",
		Name:   "Test Automation",
		Status: domain.AutomationStatusLive,
		Nodes:  []*domain.AutomationNode{webhookNode},
	}

	contact := &domain.Contact{Email: "test@example.com"}

	mockAutomationRepo.EXPECT().GetByID(gomock.Any(), workspaceID, "auto1").Return(automation, nil)
	mockContactRepo.EXPECT().GetContactByID(gomock.Any(), workspaceID, testContactIDFor("test@example.com")).Return(contact, nil)
	mockAutomationRepo.EXPECT().CreateNodeExecution(gomock.Any(), workspaceID, gomock.Any()).Return(nil)
	mockAutomationRepo.EXPECT().GetNodeExecutions(gomock.Any(), workspaceID, "ca1").Return([]*domain.NodeExecution{}, nil)
	mockAutomationRepo.EXPECT().UpdateContactAutomationIfActive(gomock.Any(), workspaceID, gomock.Any(), gomock.Any()).Return(true, nil)
	mockAutomationRepo.EXPECT().UpdateNodeExecution(gomock.Any(), workspaceID, gomock.Any()).Return(nil)
	mockAutomationRepo.EXPECT().IncrementAutomationStat(gomock.Any(), workspaceID, "auto1", "completed").Return(nil)
	mockTimelineRepo.EXPECT().Create(gomock.Any(), workspaceID, gomock.Any()).Return(nil)

	err := executor.Execute(context.Background(), workspaceID, contactAutomation)
	require.NoError(t, err)

	// Verify automation completed
	assert.Nil(t, contactAutomation.CurrentNodeID)
	assert.Equal(t, domain.ContactAutomationStatusCompleted, contactAutomation.Status)
}

func TestAutomationExecutor_Execute_WebhookNode_ResponseStoredInContext(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockAutomationRepo := mocks.NewMockAutomationRepository(ctrl)
	mockContactRepo := mocks.NewMockContactRepository(ctrl)
	mockTimelineRepo := mocks.NewMockContactTimelineRepository(ctrl)
	mockLogger := setupMockLogger(ctrl)

	// Create a test HTTP server that returns data
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(map[string]interface{}{
			"user_id":    "usr_123",
			"created":    true,
			"attributes": map[string]string{"tier": "premium"},
		})
	}))
	defer server.Close()

	executor := &AutomationExecutor{
		automationRepo: mockAutomationRepo,
		contactRepo:    mockContactRepo,
		timelineRepo:   mockTimelineRepo,
		nodeExecutors: map[domain.NodeType]NodeExecutor{
			domain.NodeTypeWebhook: NewWebhookNodeExecutor(mockLogger, permissiveWebhookClient()),
		},
		logger: mockLogger,
	}

	workspaceID := "ws1"
	nodeID := "webhook_node1"

	contactAutomation := &domain.ContactAutomation{
		ID:            "ca1",
		AutomationID:  "auto1",
		ContactID:     testContactIDFor("test@example.com"),
		ContactEmail:  "test@example.com",
		CurrentNodeID: &nodeID,
		Status:        domain.ContactAutomationStatusActive,
	}

	// Terminal webhook node (no NextNodeID)
	webhookNode := &domain.AutomationNode{
		ID:         nodeID,
		Type:       domain.NodeTypeWebhook,
		NextNodeID: nil,
		Config: map[string]interface{}{
			"url": server.URL,
		},
	}

	automation := &domain.Automation{
		ID:     "auto1",
		Name:   "Test Automation",
		Status: domain.AutomationStatusLive,
		Nodes:  []*domain.AutomationNode{webhookNode},
	}

	contact := &domain.Contact{Email: "test@example.com"}

	// Capture the node execution that's updated
	var capturedNodeExecution *domain.NodeExecution
	mockAutomationRepo.EXPECT().GetByID(gomock.Any(), workspaceID, "auto1").Return(automation, nil)
	mockContactRepo.EXPECT().GetContactByID(gomock.Any(), workspaceID, testContactIDFor("test@example.com")).Return(contact, nil)
	mockAutomationRepo.EXPECT().CreateNodeExecution(gomock.Any(), workspaceID, gomock.Any()).Return(nil)
	mockAutomationRepo.EXPECT().GetNodeExecutions(gomock.Any(), workspaceID, "ca1").Return([]*domain.NodeExecution{}, nil)
	mockAutomationRepo.EXPECT().UpdateContactAutomationIfActive(gomock.Any(), workspaceID, gomock.Any(), gomock.Any()).Return(true, nil)
	mockAutomationRepo.EXPECT().UpdateNodeExecution(gomock.Any(), workspaceID, gomock.Any()).DoAndReturn(
		func(ctx context.Context, wsID string, ne *domain.NodeExecution) error {
			capturedNodeExecution = ne
			return nil
		})
	mockAutomationRepo.EXPECT().IncrementAutomationStat(gomock.Any(), workspaceID, "auto1", "completed").Return(nil)
	mockTimelineRepo.EXPECT().Create(gomock.Any(), workspaceID, gomock.Any()).Return(nil)

	err := executor.Execute(context.Background(), workspaceID, contactAutomation)
	require.NoError(t, err)

	// Verify the node execution output contains the webhook response
	require.NotNil(t, capturedNodeExecution)
	require.NotNil(t, capturedNodeExecution.Output)

	assert.Equal(t, "webhook", capturedNodeExecution.Output["node_type"])
	assert.Equal(t, server.URL, capturedNodeExecution.Output["url"])
	assert.Equal(t, 200, capturedNodeExecution.Output["status_code"])

	// Verify response data is stored
	response, ok := capturedNodeExecution.Output["response"].(map[string]interface{})
	require.True(t, ok, "Response should be a map")
	assert.Equal(t, "usr_123", response["user_id"])
	assert.Equal(t, true, response["created"])
}

// Loop Behavior Tests

func TestAutomationExecutor_Execute_LoopMultipleNonDelayNodes(t *testing.T) {
	// Tests that multiple non-delay nodes are executed in a single tick
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockAutomationRepo := mocks.NewMockAutomationRepository(ctrl)
	mockContactRepo := mocks.NewMockContactRepository(ctrl)
	mockTimelineRepo := mocks.NewMockContactTimelineRepository(ctrl)
	mockLogger := setupMockLogger(ctrl)

	// Track execution count
	executionCount := 0
	customExecutor := &testNodeExecutor{
		nodeType: domain.NodeTypeDelay,
		execute: func(ctx context.Context, params NodeExecutionParams) (*NodeExecutionResult, error) {
			executionCount++
			// Each node points to the next, last one is terminal
			node := params.Node
			return &NodeExecutionResult{
				NextNodeID: node.NextNodeID,
				Status:     domain.ContactAutomationStatusActive,
				Output:     map[string]interface{}{"executed": executionCount},
			}, nil
		},
	}

	executor := &AutomationExecutor{
		automationRepo: mockAutomationRepo,
		contactRepo:    mockContactRepo,
		timelineRepo:   mockTimelineRepo,
		nodeExecutors: map[domain.NodeType]NodeExecutor{
			domain.NodeTypeDelay: customExecutor,
		},
		logger: mockLogger,
	}

	workspaceID := "ws1"
	node1ID := "node1"
	node2ID := "node2"
	node3ID := "node3"

	contactAutomation := &domain.ContactAutomation{
		ID:            "ca1",
		AutomationID:  "auto1",
		ContactID:     testContactIDFor("test@example.com"),
		ContactEmail:  "test@example.com",
		CurrentNodeID: &node1ID,
		Status:        domain.ContactAutomationStatusActive,
	}

	// Create 3 chained nodes: node1 -> node2 -> node3 (terminal)
	node1 := &domain.AutomationNode{ID: node1ID, Type: domain.NodeTypeDelay, NextNodeID: &node2ID}
	node2 := &domain.AutomationNode{ID: node2ID, Type: domain.NodeTypeDelay, NextNodeID: &node3ID}
	node3 := &domain.AutomationNode{ID: node3ID, Type: domain.NodeTypeDelay, NextNodeID: nil}

	automation := &domain.Automation{
		ID:     "auto1",
		Name:   "Test",
		Status: domain.AutomationStatusLive,
		Nodes:  []*domain.AutomationNode{node1, node2, node3},
	}

	contact := &domain.Contact{Email: "test@example.com"}

	mockAutomationRepo.EXPECT().GetByID(gomock.Any(), workspaceID, "auto1").Return(automation, nil)
	mockContactRepo.EXPECT().GetContactByID(gomock.Any(), workspaceID, testContactIDFor("test@example.com")).Return(contact, nil)
	// 3 nodes = 3 CreateNodeExecution calls
	mockAutomationRepo.EXPECT().CreateNodeExecution(gomock.Any(), workspaceID, gomock.Any()).Return(nil).Times(3)
	mockAutomationRepo.EXPECT().GetNodeExecutions(gomock.Any(), workspaceID, "ca1").Return([]*domain.NodeExecution{}, nil).Times(3)
	// 3 nodes = 3 UpdateContactAutomation calls (state persisted after each node)
	mockAutomationRepo.EXPECT().UpdateContactAutomationIfActive(gomock.Any(), workspaceID, gomock.Any(), gomock.Any()).Return(true, nil).Times(3)
	mockAutomationRepo.EXPECT().UpdateNodeExecution(gomock.Any(), workspaceID, gomock.Any()).Return(nil).Times(3)
	mockAutomationRepo.EXPECT().IncrementAutomationStat(gomock.Any(), workspaceID, "auto1", "completed").Return(nil)
	mockTimelineRepo.EXPECT().Create(gomock.Any(), workspaceID, gomock.Any()).Return(nil)

	err := executor.Execute(context.Background(), workspaceID, contactAutomation)
	require.NoError(t, err)

	// Verify all 3 nodes were executed in a single call
	assert.Equal(t, 3, executionCount, "All 3 nodes should be executed in a single tick")
	assert.Nil(t, contactAutomation.CurrentNodeID, "Should be nil after completion")
	assert.Equal(t, domain.ContactAutomationStatusCompleted, contactAutomation.Status)
}

func TestAutomationExecutor_Execute_LoopStopsAtDelayNode(t *testing.T) {
	// Tests that the loop stops when a delay node returns future ScheduledAt
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockAutomationRepo := mocks.NewMockAutomationRepository(ctrl)
	mockContactRepo := mocks.NewMockContactRepository(ctrl)
	mockLogger := setupMockLogger(ctrl)

	executionCount := 0
	futureTime := time.Now().Add(1 * time.Hour)

	customExecutor := &testNodeExecutor{
		nodeType: domain.NodeTypeDelay,
		execute: func(ctx context.Context, params NodeExecutionParams) (*NodeExecutionResult, error) {
			executionCount++
			node := params.Node
			// Node2 is a real delay that schedules for the future
			if node.ID == "node2" {
				return &NodeExecutionResult{
					NextNodeID:  node.NextNodeID,
					ScheduledAt: &futureTime,
					Status:      domain.ContactAutomationStatusActive,
					Output:      map[string]interface{}{"delayed": true},
				}, nil
			}
			return &NodeExecutionResult{
				NextNodeID: node.NextNodeID,
				Status:     domain.ContactAutomationStatusActive,
				Output:     map[string]interface{}{"executed": executionCount},
			}, nil
		},
	}

	executor := &AutomationExecutor{
		automationRepo: mockAutomationRepo,
		contactRepo:    mockContactRepo,
		nodeExecutors: map[domain.NodeType]NodeExecutor{
			domain.NodeTypeDelay: customExecutor,
		},
		logger: mockLogger,
	}

	workspaceID := "ws1"
	node1ID := "node1"
	node2ID := "node2"
	node3ID := "node3"

	contactAutomation := &domain.ContactAutomation{
		ID:            "ca1",
		AutomationID:  "auto1",
		ContactID:     testContactIDFor("test@example.com"),
		ContactEmail:  "test@example.com",
		CurrentNodeID: &node1ID,
		Status:        domain.ContactAutomationStatusActive,
	}

	// Create 3 chained nodes: node1 (instant) -> node2 (1hr delay) -> node3 (terminal)
	node1 := &domain.AutomationNode{ID: node1ID, Type: domain.NodeTypeDelay, NextNodeID: &node2ID}
	node2 := &domain.AutomationNode{ID: node2ID, Type: domain.NodeTypeDelay, NextNodeID: &node3ID}
	node3 := &domain.AutomationNode{ID: node3ID, Type: domain.NodeTypeDelay, NextNodeID: nil}

	automation := &domain.Automation{
		ID:     "auto1",
		Name:   "Test",
		Status: domain.AutomationStatusLive,
		Nodes:  []*domain.AutomationNode{node1, node2, node3},
	}

	contact := &domain.Contact{Email: "test@example.com"}

	mockAutomationRepo.EXPECT().GetByID(gomock.Any(), workspaceID, "auto1").Return(automation, nil)
	mockContactRepo.EXPECT().GetContactByID(gomock.Any(), workspaceID, testContactIDFor("test@example.com")).Return(contact, nil)
	// Only 2 nodes executed before hitting delay
	mockAutomationRepo.EXPECT().CreateNodeExecution(gomock.Any(), workspaceID, gomock.Any()).Return(nil).Times(2)
	mockAutomationRepo.EXPECT().GetNodeExecutions(gomock.Any(), workspaceID, "ca1").Return([]*domain.NodeExecution{}, nil).Times(2)
	mockAutomationRepo.EXPECT().UpdateContactAutomationIfActive(gomock.Any(), workspaceID, gomock.Any(), gomock.Any()).Return(true, nil).Times(2)
	mockAutomationRepo.EXPECT().UpdateNodeExecution(gomock.Any(), workspaceID, gomock.Any()).Return(nil).Times(2)
	// No IncrementAutomationStat - not completed yet

	err := executor.Execute(context.Background(), workspaceID, contactAutomation)
	require.NoError(t, err)

	// Verify only 2 nodes were executed
	assert.Equal(t, 2, executionCount, "Only 2 nodes should be executed before delay")
	// Current node should be node3 (next after node2)
	assert.NotNil(t, contactAutomation.CurrentNodeID)
	assert.Equal(t, node3ID, *contactAutomation.CurrentNodeID)
	// ScheduledAt should be ~1 hour in the future
	assert.NotNil(t, contactAutomation.ScheduledAt)
	assert.True(t, contactAutomation.ScheduledAt.After(time.Now()))
	assert.Equal(t, domain.ContactAutomationStatusActive, contactAutomation.Status)
}

func TestAutomationExecutor_Execute_StatePersistsAfterEachNode(t *testing.T) {
	// Tests that state is persisted after each node (for crash recovery)
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockAutomationRepo := mocks.NewMockAutomationRepository(ctrl)
	mockContactRepo := mocks.NewMockContactRepository(ctrl)
	mockTimelineRepo := mocks.NewMockContactTimelineRepository(ctrl)
	mockLogger := setupMockLogger(ctrl)

	customExecutor := &testNodeExecutor{
		nodeType: domain.NodeTypeDelay,
		execute: func(ctx context.Context, params NodeExecutionParams) (*NodeExecutionResult, error) {
			return &NodeExecutionResult{
				NextNodeID: params.Node.NextNodeID,
				Status:     domain.ContactAutomationStatusActive,
				Output:     map[string]interface{}{},
			}, nil
		},
	}

	executor := &AutomationExecutor{
		automationRepo: mockAutomationRepo,
		contactRepo:    mockContactRepo,
		timelineRepo:   mockTimelineRepo,
		nodeExecutors: map[domain.NodeType]NodeExecutor{
			domain.NodeTypeDelay: customExecutor,
		},
		logger: mockLogger,
	}

	workspaceID := "ws1"
	node1ID := "node1"
	node2ID := "node2"
	node3ID := "node3"

	contactAutomation := &domain.ContactAutomation{
		ID:            "ca1",
		AutomationID:  "auto1",
		ContactID:     testContactIDFor("test@example.com"),
		ContactEmail:  "test@example.com",
		CurrentNodeID: &node1ID,
		Status:        domain.ContactAutomationStatusActive,
	}

	node1 := &domain.AutomationNode{ID: node1ID, Type: domain.NodeTypeDelay, NextNodeID: &node2ID}
	node2 := &domain.AutomationNode{ID: node2ID, Type: domain.NodeTypeDelay, NextNodeID: &node3ID}
	node3 := &domain.AutomationNode{ID: node3ID, Type: domain.NodeTypeDelay, NextNodeID: nil}

	automation := &domain.Automation{
		ID:     "auto1",
		Name:   "Test",
		Status: domain.AutomationStatusLive,
		Nodes:  []*domain.AutomationNode{node1, node2, node3},
	}

	contact := &domain.Contact{Email: "test@example.com"}

	// Track the CurrentNodeID and ScheduledAt at each UpdateContactAutomation call
	var capturedNodeIDs []*string
	var capturedScheduledAts []*time.Time
	mockAutomationRepo.EXPECT().GetByID(gomock.Any(), workspaceID, "auto1").Return(automation, nil)
	mockContactRepo.EXPECT().GetContactByID(gomock.Any(), workspaceID, testContactIDFor("test@example.com")).Return(contact, nil)
	mockAutomationRepo.EXPECT().CreateNodeExecution(gomock.Any(), workspaceID, gomock.Any()).Return(nil).Times(3)
	mockAutomationRepo.EXPECT().GetNodeExecutions(gomock.Any(), workspaceID, "ca1").Return([]*domain.NodeExecution{}, nil).Times(3)
	mockAutomationRepo.EXPECT().UpdateContactAutomationIfActive(gomock.Any(), workspaceID, gomock.Any(), gomock.Any()).DoAndReturn(
		func(ctx context.Context, wsID string, _ domain.JourneyPosition, ca *domain.ContactAutomation) (bool, error) {
			// Capture the current node ID at each persist
			if ca.CurrentNodeID != nil {
				capturedNodeIDs = append(capturedNodeIDs, strPtr(*ca.CurrentNodeID))
			} else {
				capturedNodeIDs = append(capturedNodeIDs, nil)
			}
			if ca.ScheduledAt != nil {
				at := *ca.ScheduledAt
				capturedScheduledAts = append(capturedScheduledAts, &at)
			} else {
				capturedScheduledAts = append(capturedScheduledAts, nil)
			}
			return true, nil
		}).Times(3)
	mockAutomationRepo.EXPECT().UpdateNodeExecution(gomock.Any(), workspaceID, gomock.Any()).Return(nil).Times(3)
	mockAutomationRepo.EXPECT().IncrementAutomationStat(gomock.Any(), workspaceID, "auto1", "completed").Return(nil)
	mockTimelineRepo.EXPECT().Create(gomock.Any(), workspaceID, gomock.Any()).Return(nil)

	err := executor.Execute(context.Background(), workspaceID, contactAutomation)
	require.NoError(t, err)

	// Verify state was persisted 3 times with different CurrentNodeIDs
	require.Len(t, capturedNodeIDs, 3)
	// After node1: CurrentNodeID = node2
	assert.Equal(t, node2ID, *capturedNodeIDs[0])
	// After node2: CurrentNodeID = node3
	assert.Equal(t, node3ID, *capturedNodeIDs[1])
	// After node3: CurrentNodeID = nil (completed)
	assert.Nil(t, capturedNodeIDs[2])

	// Between two steps of the tick the row carries the in-tick lease, never NULL: a NULL
	// scheduled_at is never selected by the scheduler, so a tick that stopped there (crash,
	// restart) would strand the journey.
	require.Len(t, capturedScheduledAts, 3)
	for i := 0; i < 2; i++ {
		require.NotNil(t, capturedScheduledAts[i], "persist %d must keep the contact schedulable", i)
		assert.WithinDuration(t, time.Now().Add(inTickResumeLease), *capturedScheduledAts[i], 10*time.Second)
	}
	// The completing persist clears it, as before
	assert.Nil(t, capturedScheduledAts[2])
}

func TestAutomationExecutor_Execute_MaxIterationsLimit(t *testing.T) {
	// Tests that the loop respects maxNodesPerTick limit (10 nodes)
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockAutomationRepo := mocks.NewMockAutomationRepository(ctrl)
	mockContactRepo := mocks.NewMockContactRepository(ctrl)
	mockLogger := setupMockLogger(ctrl)

	executionCount := 0
	customExecutor := &testNodeExecutor{
		nodeType: domain.NodeTypeDelay,
		execute: func(ctx context.Context, params NodeExecutionParams) (*NodeExecutionResult, error) {
			executionCount++
			return &NodeExecutionResult{
				NextNodeID: params.Node.NextNodeID,
				Status:     domain.ContactAutomationStatusActive,
				Output:     map[string]interface{}{},
			}, nil
		},
	}

	executor := &AutomationExecutor{
		automationRepo: mockAutomationRepo,
		contactRepo:    mockContactRepo,
		nodeExecutors: map[domain.NodeType]NodeExecutor{
			domain.NodeTypeDelay: customExecutor,
		},
		logger: mockLogger,
	}

	workspaceID := "ws1"

	// Create 15 chained nodes
	nodes := make([]*domain.AutomationNode, 15)
	for i := 0; i < 15; i++ {
		nodeID := fmt.Sprintf("node%d", i+1)
		var nextNodeID *string
		if i < 14 {
			next := fmt.Sprintf("node%d", i+2)
			nextNodeID = &next
		}
		nodes[i] = &domain.AutomationNode{
			ID:         nodeID,
			Type:       domain.NodeTypeDelay,
			NextNodeID: nextNodeID,
		}
	}

	firstNodeID := "node1"
	contactAutomation := &domain.ContactAutomation{
		ID:            "ca1",
		AutomationID:  "auto1",
		ContactID:     testContactIDFor("test@example.com"),
		ContactEmail:  "test@example.com",
		CurrentNodeID: &firstNodeID,
		Status:        domain.ContactAutomationStatusActive,
	}

	automation := &domain.Automation{
		ID:     "auto1",
		Name:   "Test",
		Status: domain.AutomationStatusLive,
		Nodes:  nodes,
	}

	contact := &domain.Contact{Email: "test@example.com"}

	mockAutomationRepo.EXPECT().GetByID(gomock.Any(), workspaceID, "auto1").Return(automation, nil)
	mockContactRepo.EXPECT().GetContactByID(gomock.Any(), workspaceID, testContactIDFor("test@example.com")).Return(contact, nil)
	// maxNodesPerTick = 10
	mockAutomationRepo.EXPECT().CreateNodeExecution(gomock.Any(), workspaceID, gomock.Any()).Return(nil).Times(10)
	mockAutomationRepo.EXPECT().GetNodeExecutions(gomock.Any(), workspaceID, "ca1").Return([]*domain.NodeExecution{}, nil).Times(10)
	var persistedScheduledAts []*time.Time
	mockAutomationRepo.EXPECT().UpdateContactAutomationIfActive(gomock.Any(), workspaceID, gomock.Any(), gomock.Any()).DoAndReturn(
		func(ctx context.Context, wsID string, _ domain.JourneyPosition, ca *domain.ContactAutomation) (bool, error) {
			if ca.ScheduledAt != nil {
				at := *ca.ScheduledAt
				persistedScheduledAts = append(persistedScheduledAts, &at)
			} else {
				persistedScheduledAts = append(persistedScheduledAts, nil)
			}
			return true, nil
		}).Times(10)
	mockAutomationRepo.EXPECT().UpdateNodeExecution(gomock.Any(), workspaceID, gomock.Any()).Return(nil).Times(10)
	// No completion - stopped at max iterations

	err := executor.Execute(context.Background(), workspaceID, contactAutomation)
	require.NoError(t, err)

	// Verify exactly 10 nodes were executed (maxNodesPerTick limit)
	assert.Equal(t, 10, executionCount, "Should execute exactly maxNodesPerTick nodes")
	// Current node should be node11 (next after 10 executed)
	assert.NotNil(t, contactAutomation.CurrentNodeID)
	assert.Equal(t, "node11", *contactAutomation.CurrentNodeID)
	assert.Equal(t, domain.ContactAutomationStatusActive, contactAutomation.Status)

	// The remaining nodes are left to the next tick, so the last persist must make the contact
	// due now; the earlier ones carry the in-tick lease.
	require.Len(t, persistedScheduledAts, 10)
	for i := 0; i < 9; i++ {
		require.NotNil(t, persistedScheduledAts[i], "persist %d must keep the contact schedulable", i)
		assert.WithinDuration(t, time.Now().Add(inTickResumeLease), *persistedScheduledAts[i], 10*time.Second)
	}
	last := persistedScheduledAts[9]
	require.NotNil(t, last, "the contact handed to the next tick must be schedulable")
	assert.False(t, last.After(time.Now()), "the contact handed to the next tick must be due now")
	assert.WithinDuration(t, time.Now(), *last, 10*time.Second)
	require.NotNil(t, contactAutomation.ScheduledAt)
	assert.Equal(t, *last, *contactAutomation.ScheduledAt)
}

func TestAutomationExecutor_Execute_ExitReasonPropagation(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockAutomationRepo := mocks.NewMockAutomationRepository(ctrl)
	mockContactRepo := mocks.NewMockContactRepository(ctrl)
	mockTimelineRepo := mocks.NewMockContactTimelineRepository(ctrl)
	mockLogger := setupMockLogger(ctrl)

	exitReason := "unsubscribed"
	customExecutor := &testNodeExecutor{
		nodeType: domain.NodeTypeEmail,
		execute: func(ctx context.Context, params NodeExecutionParams) (*NodeExecutionResult, error) {
			return &NodeExecutionResult{
				NextNodeID: nil,
				Status:     domain.ContactAutomationStatusExited,
				ExitReason: &exitReason,
				Output:     map[string]interface{}{"skipped": true, "skip_reason": "unsubscribed"},
			}, nil
		},
	}

	executor := &AutomationExecutor{
		automationRepo: mockAutomationRepo,
		contactRepo:    mockContactRepo,
		timelineRepo:   mockTimelineRepo,
		nodeExecutors: map[domain.NodeType]NodeExecutor{
			domain.NodeTypeEmail: customExecutor,
		},
		logger: mockLogger,
	}

	workspaceID := "ws1"
	nodeID := "email_node1"

	contactAutomation := &domain.ContactAutomation{
		ID:            "ca1",
		AutomationID:  "auto1",
		ContactID:     testContactIDFor("test@example.com"),
		ContactEmail:  "test@example.com",
		CurrentNodeID: &nodeID,
		Status:        domain.ContactAutomationStatusActive,
		MaxRetries:    3,
	}

	automation := &domain.Automation{
		ID:     "auto1",
		Name:   "Test Automation",
		Status: domain.AutomationStatusLive,
		Nodes: []*domain.AutomationNode{
			{
				ID:     nodeID,
				Type:   domain.NodeTypeEmail,
				Config: map[string]interface{}{},
			},
		},
	}

	contact := &domain.Contact{Email: "test@example.com"}

	mockAutomationRepo.EXPECT().GetByID(gomock.Any(), workspaceID, "auto1").Return(automation, nil)
	mockContactRepo.EXPECT().GetContactByID(gomock.Any(), workspaceID, testContactIDFor("test@example.com")).Return(contact, nil)
	mockAutomationRepo.EXPECT().CreateNodeExecution(gomock.Any(), workspaceID, gomock.Any()).Return(nil)
	mockAutomationRepo.EXPECT().GetNodeExecutions(gomock.Any(), workspaceID, "ca1").Return([]*domain.NodeExecution{}, nil)
	mockAutomationRepo.EXPECT().UpdateContactAutomationIfActive(gomock.Any(), workspaceID, gomock.Any(), gomock.Any()).
		DoAndReturn(func(ctx context.Context, wsID string, _ domain.JourneyPosition, ca *domain.ContactAutomation) (bool, error) {
			// Verify ExitReason is set before persist
			require.NotNil(t, ca.ExitReason)
			assert.Equal(t, "unsubscribed", *ca.ExitReason)
			assert.Equal(t, domain.ContactAutomationStatusExited, ca.Status)
			return true, nil
		})
	mockAutomationRepo.EXPECT().UpdateNodeExecution(gomock.Any(), workspaceID, gomock.Any()).Return(nil)
	mockAutomationRepo.EXPECT().IncrementAutomationStat(gomock.Any(), workspaceID, "auto1", "exited").Return(nil)
	mockTimelineRepo.EXPECT().Create(gomock.Any(), workspaceID, gomock.Any()).Return(nil)

	err := executor.Execute(context.Background(), workspaceID, contactAutomation)
	require.NoError(t, err)

	assert.Equal(t, domain.ContactAutomationStatusExited, contactAutomation.Status)
	require.NotNil(t, contactAutomation.ExitReason)
	assert.Equal(t, "unsubscribed", *contactAutomation.ExitReason)
}

// TestAutomationExecutor_Execute_OptimisticLockAbortsOnConcurrentExit verifies that
// when the in-loop persist finds the journey is no longer active (e.g. a stop-on-reply
// interrupt flipped status to exited mid-tick), the executor aborts without finalizing
// the node (no completion stat / end event), so the concurrent exit is not clobbered.
func TestAutomationExecutor_Execute_OptimisticLockAbortsOnConcurrentExit(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockAutomationRepo := mocks.NewMockAutomationRepository(ctrl)
	mockContactRepo := mocks.NewMockContactRepository(ctrl)
	mockContactListRepo := mocks.NewMockContactListRepository(ctrl)
	mockTimelineRepo := mocks.NewMockContactTimelineRepository(ctrl)
	mockLogger := setupMockLogger(ctrl)

	executor := &AutomationExecutor{
		automationRepo:  mockAutomationRepo,
		contactRepo:     mockContactRepo,
		contactListRepo: mockContactListRepo,
		timelineRepo:    mockTimelineRepo,
		nodeExecutors: map[domain.NodeType]NodeExecutor{
			domain.NodeTypeAddToList: NewAddToListNodeExecutor(mockContactListRepo),
		},
		logger: mockLogger,
	}

	workspaceID := "ws1"
	nodeID := "terminal_node"
	contactAutomation := &domain.ContactAutomation{
		ID:            "ca1",
		AutomationID:  "auto1",
		ContactID:     testContactIDFor("test@example.com"),
		ContactEmail:  "test@example.com",
		CurrentNodeID: &nodeID,
		Status:        domain.ContactAutomationStatusActive,
	}
	terminalNode := &domain.AutomationNode{
		ID:         nodeID,
		Type:       domain.NodeTypeAddToList,
		NextNodeID: nil,
		Config:     map[string]interface{}{"list_id": "list1", "status": "active"},
	}
	automation := &domain.Automation{
		ID:     "auto1",
		Name:   "Test Automation",
		Status: domain.AutomationStatusLive,
		Nodes:  []*domain.AutomationNode{terminalNode},
	}

	mockAutomationRepo.EXPECT().GetByID(gomock.Any(), workspaceID, "auto1").Return(automation, nil)
	mockContactRepo.EXPECT().GetContactByID(gomock.Any(), workspaceID, testContactIDFor("test@example.com")).Return(&domain.Contact{Email: "test@example.com"}, nil)
	mockAutomationRepo.EXPECT().CreateNodeExecution(gomock.Any(), workspaceID, gomock.Any()).Return(nil)
	mockAutomationRepo.EXPECT().GetNodeExecutions(gomock.Any(), workspaceID, "ca1").Return([]*domain.NodeExecution{}, nil)
	mockContactListRepo.EXPECT().AddContactToList(gomock.Any(), workspaceID, gomock.Any()).Return(nil)
	mockContactListRepo.EXPECT().GetContactListIncludingRemoved(gomock.Any(), workspaceID, gomock.Any(), gomock.Any()).
		Return(&domain.ContactList{Status: domain.ContactListStatusActive}, nil)
	// The journey was concurrently exited → persist matches 0 rows.
	mockAutomationRepo.EXPECT().UpdateContactAutomationIfActive(gomock.Any(), workspaceID, gomock.Any(), gomock.Any()).Return(false, nil)
	// The step ran, so its execution is completed; the tick then aborts with no completion
	// stat and no end-event timeline write.
	mockAutomationRepo.EXPECT().UpdateNodeExecution(gomock.Any(), workspaceID, gomock.Any()).
		DoAndReturn(func(_ context.Context, _ string, ne *domain.NodeExecution) error {
			assert.Equal(t, domain.NodeActionCompleted, ne.Action)
			assert.NotNil(t, ne.CompletedAt)
			return nil
		})
	mockAutomationRepo.EXPECT().IncrementAutomationStat(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
	mockTimelineRepo.EXPECT().Create(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)

	err := executor.Execute(context.Background(), workspaceID, contactAutomation)
	assert.NoError(t, err)
}

// TestAutomationExecutor_HandleError_DoesNotResurrectConcurrentlyExitedJourney verifies
// the error/retry path uses the active-guarded write: when a concurrent stop-on-reply
// exit has flipped the row to 'exited', handleError must NOT fall back to an unconditional
// update that would resurrect it back to active+scheduled (the high-severity bug).
func TestAutomationExecutor_HandleError_DoesNotResurrectConcurrentlyExitedJourney(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockAutomationRepo := mocks.NewMockAutomationRepository(ctrl)
	executor := &AutomationExecutor{automationRepo: mockAutomationRepo, logger: setupMockLogger(ctrl)}

	workspaceID := "ws1"
	nodeID := "n1"
	ca := &domain.ContactAutomation{
		ID: "ca1", AutomationID: "auto1", ContactID: testContactIDFor("x@example.com"), ContactEmail: "x@example.com",
		CurrentNodeID: &nodeID, Status: domain.ContactAutomationStatusActive,
		RetryCount: 0, MaxRetries: 3,
	}

	// The journey was exited concurrently → the active-guarded write reports 0 rows.
	mockAutomationRepo.EXPECT().
		UpdateContactAutomationIfActive(gomock.Any(), workspaceID, gomock.Any(), gomock.Any()).
		Return(false, nil)
	mockAutomationRepo.EXPECT().CreateNodeExecution(gomock.Any(), workspaceID, gomock.Any()).Return(nil).AnyTimes()
	// The unconditional update (which would resurrect the exited row) must never run.
	mockAutomationRepo.EXPECT().UpdateContactAutomation(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)

	err := executor.handleError(context.Background(), workspaceID, positionOf(ca), ca, nil, errors.New("boom"), "node failed")
	assert.NoError(t, err)
}

// ProcessBatch runs a claimed journey only once its claim is renewed with the token the claim
// returned: a journey another instance took over, one whose renewal failed and one without a
// token are left alone, and the others still run.
func TestAutomationExecutor_ProcessBatch_RenewsEachClaim(t *testing.T) {
	workspaceID := "ws1"
	nodeID := "node-1"
	journey := func(id string, token *time.Time) *domain.ContactAutomationWithWorkspace {
		return &domain.ContactAutomationWithWorkspace{WorkspaceID: workspaceID, ContactAutomation: domain.ContactAutomation{
			ID: id, AutomationID: "auto1", ContactID: testContactIDFor(id + "@example.com"), ContactEmail: id + "@example.com", CurrentNodeID: &nodeID,
			Status: domain.ContactAutomationStatusActive, ScheduledAt: token,
		}}
	}
	// A paused automation: Execute reads it and returns, which is enough to see who ran.
	paused := &domain.Automation{ID: "auto1", Status: domain.AutomationStatusPaused}

	t.Run("only journeys whose claim is renewed run", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		repo := mocks.NewMockAutomationRepository(ctrl)
		executor := &AutomationExecutor{automationRepo: repo, logger: setupMockLogger(ctrl)}

		lostToken, errToken, runToken := time.Now().UTC(), time.Now().UTC().Add(time.Second), time.Now().UTC().Add(2*time.Second)
		repo.EXPECT().ClaimScheduledContactAutomationsGlobal(gomock.Any(), 50, inTickResumeLease).Return([]*domain.ContactAutomationWithWorkspace{
			journey("ca-lost", &lostToken), journey("ca-err", &errToken), journey("ca-nil", nil), journey("ca-run", &runToken),
		}, nil)
		gomock.InOrder(
			repo.EXPECT().RenewContactAutomationClaim(gomock.Any(), workspaceID, "ca-lost", lostToken, inTickResumeLease).Return(time.Time{}, false, nil),
			repo.EXPECT().RenewContactAutomationClaim(gomock.Any(), workspaceID, "ca-err", errToken, inTickResumeLease).Return(time.Time{}, false, errors.New("db down")),
			repo.EXPECT().RenewContactAutomationClaim(gomock.Any(), workspaceID, "ca-run", runToken, inTickResumeLease).Return(time.Now().Add(inTickResumeLease), true, nil),
			repo.EXPECT().GetByID(gomock.Any(), workspaceID, "auto1").Return(paused, nil).Times(1),
		)

		processed, err := executor.ProcessBatch(context.Background(), 50)
		require.NoError(t, err)
		assert.Equal(t, 1, processed, "skipped journeys are not counted")
	})

	t.Run("a workspace that failed to claim does not stop the others' journeys", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		repo := mocks.NewMockAutomationRepository(ctrl)
		executor := &AutomationExecutor{automationRepo: repo, logger: setupMockLogger(ctrl)}

		token := time.Now().UTC()
		repo.EXPECT().ClaimScheduledContactAutomationsGlobal(gomock.Any(), 50, inTickResumeLease).
			Return([]*domain.ContactAutomationWithWorkspace{journey("ca-run", &token)}, errors.New("workspace ws2: db down"))
		repo.EXPECT().RenewContactAutomationClaim(gomock.Any(), workspaceID, "ca-run", token, inTickResumeLease).Return(time.Now().Add(inTickResumeLease), true, nil)
		repo.EXPECT().GetByID(gomock.Any(), workspaceID, "auto1").Return(paused, nil)

		processed, err := executor.ProcessBatch(context.Background(), 50)
		require.NoError(t, err)
		assert.Equal(t, 1, processed)
	})

	t.Run("a claim that failed everywhere is an error", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		repo := mocks.NewMockAutomationRepository(ctrl)
		executor := &AutomationExecutor{automationRepo: repo, logger: setupMockLogger(ctrl)}

		repo.EXPECT().ClaimScheduledContactAutomationsGlobal(gomock.Any(), 50, inTickResumeLease).Return(nil, errors.New("db down"))

		processed, err := executor.ProcessBatch(context.Background(), 50)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "db down")
		assert.Equal(t, 0, processed)
	})

	t.Run("on shutdown the journeys left are handed back, due now, and not renewed", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		repo := mocks.NewMockAutomationRepository(ctrl)
		executor := &AutomationExecutor{automationRepo: repo, logger: setupMockLogger(ctrl)}

		token1, token2 := time.Now().UTC(), time.Now().UTC().Add(time.Second)
		repo.EXPECT().ClaimScheduledContactAutomationsGlobal(gomock.Any(), 50, inTickResumeLease).
			Return([]*domain.ContactAutomationWithWorkspace{journey("ca-1", &token1), journey("ca-nil", nil), journey("ca-2", &token2)}, nil)
		release := func(id string, token time.Time) *gomock.Call {
			return repo.EXPECT().ReleaseContactAutomationClaim(gomock.Any(), workspaceID, id, token).
				DoAndReturn(func(ctx context.Context, _, _ string, _ time.Time) (bool, error) {
					assert.NoError(t, ctx.Err(), "the release outlives the cancelled run")
					_, hasDeadline := ctx.Deadline()
					assert.True(t, hasDeadline, "the release is bounded")
					return true, nil
				})
		}
		gomock.InOrder(release("ca-1", token1), release("ca-2", token2))

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		processed, err := executor.ProcessBatch(ctx, 50)
		require.NoError(t, err)
		assert.Equal(t, 0, processed)
	})

	t.Run("a shutdown during a journey hands back only the journeys after it", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		repo := mocks.NewMockAutomationRepository(ctrl)
		executor := &AutomationExecutor{automationRepo: repo, logger: setupMockLogger(ctrl)}

		token1, token2, token3 := time.Now().UTC(), time.Now().UTC().Add(time.Second), time.Now().UTC().Add(2*time.Second)
		repo.EXPECT().ClaimScheduledContactAutomationsGlobal(gomock.Any(), 50, inTickResumeLease).
			Return([]*domain.ContactAutomationWithWorkspace{journey("ca-1", &token1), journey("ca-2", &token2), journey("ca-3", &token3)}, nil)

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		gomock.InOrder(
			repo.EXPECT().RenewContactAutomationClaim(gomock.Any(), workspaceID, "ca-1", token1, inTickResumeLease).Return(time.Now().Add(inTickResumeLease), true, nil),
			// The shutdown lands while the first journey runs.
			repo.EXPECT().GetByID(gomock.Any(), workspaceID, "auto1").DoAndReturn(func(context.Context, string, string) (*domain.Automation, error) {
				cancel()
				return paused, nil
			}),
			// A failed release is logged; the next one is still tried.
			repo.EXPECT().ReleaseContactAutomationClaim(gomock.Any(), workspaceID, "ca-2", token2).Return(false, errors.New("db down")),
			repo.EXPECT().ReleaseContactAutomationClaim(gomock.Any(), workspaceID, "ca-3", token3).Return(true, nil),
		)

		processed, err := executor.ProcessBatch(ctx, 50)
		require.NoError(t, err)
		assert.Equal(t, 1, processed)
	})

	t.Run("a renewal cut short by the shutdown hands back that journey and the next ones", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		repo := mocks.NewMockAutomationRepository(ctrl)
		executor := &AutomationExecutor{automationRepo: repo, logger: setupMockLogger(ctrl)}

		token1, token2 := time.Now().UTC(), time.Now().UTC().Add(time.Second)
		repo.EXPECT().ClaimScheduledContactAutomationsGlobal(gomock.Any(), 50, inTickResumeLease).
			Return([]*domain.ContactAutomationWithWorkspace{journey("ca-1", &token1), journey("ca-2", &token2)}, nil)

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		gomock.InOrder(
			repo.EXPECT().RenewContactAutomationClaim(gomock.Any(), workspaceID, "ca-1", token1, inTickResumeLease).
				DoAndReturn(func(context.Context, string, string, time.Time, time.Duration) (time.Time, bool, error) {
					cancel()
					return time.Time{}, false, context.Canceled
				}),
			repo.EXPECT().ReleaseContactAutomationClaim(gomock.Any(), workspaceID, "ca-1", token1).Return(true, nil),
			repo.EXPECT().ReleaseContactAutomationClaim(gomock.Any(), workspaceID, "ca-2", token2).Return(true, nil),
		)

		processed, err := executor.ProcessBatch(ctx, 50)
		require.NoError(t, err)
		assert.Equal(t, 0, processed)
	})
}
