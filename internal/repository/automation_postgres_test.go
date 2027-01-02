package repository

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	"github.com/Notifuse/notifuse/internal/service"
	"github.com/golang/mock/gomock"
	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setupAutomationMock(t *testing.T) (*sql.DB, sqlmock.Sqlmock, *AutomationRepository) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)

	// Create the trigger generator for the repository
	qb := service.NewQueryBuilder()
	triggerGen := service.NewAutomationTriggerGenerator(qb)

	repo := NewAutomationRepositoryWithDB(db, triggerGen).(*AutomationRepository)
	return db, mock, repo
}

// Helper to create a test automation with default values
func createTestAutomation(id, workspaceID string) *domain.Automation {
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
		Stats: &domain.AutomationStats{
			Enrolled:  0,
			Completed: 0,
			Exited:    0,
			Failed:    0,
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
}

// Helper to create a test automation node
func createTestAutomationNode(id, automationID string, nodeType domain.NodeType) *domain.AutomationNode {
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

// Helper to create a test contact automation
func createTestContactAutomation(id, automationID, email string) *domain.ContactAutomation {
	now := time.Now().UTC()
	return &domain.ContactAutomation{
		ID:            id,
		AutomationID:  automationID,
		ContactEmail:  email,
		CurrentNodeID: nil,
		Status:        domain.ContactAutomationStatusActive,
		EnteredAt:     now,
		ScheduledAt:   &now,
		Context:       map[string]interface{}{"source": "test"},
		RetryCount:    0,
		MaxRetries:    3,
	}
}

// Helper to create a test node execution entry
func createTestNodeExecution(id, contactAutomationID, nodeID string) *domain.NodeExecution {
	now := time.Now().UTC()
	return &domain.NodeExecution{
		ID:                  id,
		ContactAutomationID: contactAutomationID,
		AutomationID:        "automation-123",
		NodeID:              nodeID,
		NodeType:            domain.NodeTypeEmail,
		Action:              domain.NodeActionEntered,
		EnteredAt:           now,
		Output:              map[string]interface{}{},
	}
}

func TestAutomationRepository_WithTransaction(t *testing.T) {
	// WithTransaction is not supported in workspace-scoped repository pattern
	// Transactions should be managed via workspace-specific database connections
	t.Skip("WithTransaction is deprecated for workspace-scoped repositories")
}

func TestAutomationRepository_Create(t *testing.T) {
	db, mock, repo := setupAutomationMock(t)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "workspace-123"
	automation := createTestAutomation("auto-123", workspaceID)

	// Test successful create
	mock.ExpectExec("INSERT INTO automations").
		WithArgs(
			automation.ID,
			workspaceID,
			automation.Name,
			automation.Status,
			automation.ListID,
			sqlmock.AnyArg(), // trigger_config JSON
			automation.TriggerSQL,
			automation.RootNodeID,
			sqlmock.AnyArg(), // nodes JSON
			sqlmock.AnyArg(), // stats JSON
			sqlmock.AnyArg(), // created_at
			sqlmock.AnyArg(), // updated_at
			automation.ExitOnReply,
		).
		WillReturnResult(sqlmock.NewResult(1, 1))

	err := repo.Create(ctx, workspaceID, automation)
	assert.NoError(t, err)
	assert.NoError(t, mock.ExpectationsWereMet())

	// Test database error
	mock.ExpectExec("INSERT INTO automations").
		WithArgs(
			automation.ID,
			workspaceID,
			automation.Name,
			automation.Status,
			automation.ListID,
			sqlmock.AnyArg(),
			automation.TriggerSQL,
			automation.RootNodeID,
			sqlmock.AnyArg(), // nodes JSON
			sqlmock.AnyArg(),
			sqlmock.AnyArg(),
			sqlmock.AnyArg(),
			automation.ExitOnReply,
		).
		WillReturnError(fmt.Errorf("database error"))

	err = repo.Create(ctx, workspaceID, automation)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to create automation")
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestAutomationRepository_GetByID(t *testing.T) {
	db, mock, repo := setupAutomationMock(t)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "workspace-123"
	automationID := "auto-123"
	now := time.Now().UTC()

	triggerJSON, _ := json.Marshal(&domain.TimelineTriggerConfig{
		EventKind: "email.opened",
		Frequency: domain.TriggerFrequencyOnce,
	})
	nodesJSON, _ := json.Marshal([]*domain.AutomationNode{})
	statsJSON, _ := json.Marshal(&domain.AutomationStats{})

	// Test successful retrieval (includes deleted_at IS NULL filter)
	rows := sqlmock.NewRows([]string{
		"id", "workspace_id", "name", "status", "list_id", "trigger_config",
		"trigger_sql", "root_node_id", "nodes", "stats", "created_at", "updated_at", "deleted_at", "exit_on_reply",
	}).AddRow(
		automationID, workspaceID, "Test Automation", "draft", "list-123",
		triggerJSON, nil, "node-root", nodesJSON, statsJSON, now, now, nil, true,
	)

	mock.ExpectQuery("SELECT .* FROM automations WHERE.*deleted_at IS NULL").
		WillReturnRows(rows)

	automation, err := repo.GetByID(ctx, workspaceID, automationID)
	assert.NoError(t, err)
	assert.NotNil(t, automation)
	assert.Equal(t, automationID, automation.ID)
	assert.Equal(t, workspaceID, automation.WorkspaceID)
	assert.Nil(t, automation.DeletedAt)
	// exit_on_reply must be scanned into the right field (a true row must read back true).
	assert.True(t, automation.ExitOnReply, "exit_on_reply must round-trip through the scan")
	assert.NoError(t, mock.ExpectationsWereMet())

	// Test not found
	mock.ExpectQuery("SELECT .* FROM automations WHERE.*deleted_at IS NULL").
		WillReturnError(sql.ErrNoRows)

	automation, err = repo.GetByID(ctx, workspaceID, automationID)
	assert.Error(t, err)
	assert.Nil(t, automation)
	assert.Contains(t, err.Error(), "automation not found")
	// Typed, so the handler can answer 404 instead of 500.
	var notFound *domain.ErrNotFound
	require.True(t, errors.As(err, &notFound), "not-found must be a *domain.ErrNotFound, got %T", err)
	assert.Equal(t, "automation", notFound.Entity)
	assert.Equal(t, automationID, notFound.ID)
	assert.NoError(t, mock.ExpectationsWereMet())

	// Test database error
	mock.ExpectQuery("SELECT .* FROM automations WHERE.*deleted_at IS NULL").
		WillReturnError(fmt.Errorf("database error"))

	automation, err = repo.GetByID(ctx, workspaceID, automationID)
	assert.Error(t, err)
	assert.Nil(t, automation)
	assert.Contains(t, err.Error(), "failed to get automation")
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestAutomationRepository_List(t *testing.T) {
	db, mock, repo := setupAutomationMock(t)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "workspace-123"
	now := time.Now().UTC()

	triggerJSON, _ := json.Marshal(&domain.TimelineTriggerConfig{
		EventKind: "email.opened",
		Frequency: domain.TriggerFrequencyOnce,
	})
	nodesJSON, _ := json.Marshal([]*domain.AutomationNode{})
	statsJSON, _ := json.Marshal(&domain.AutomationStats{})

	// Simple filter without status and list_id (excludes deleted by default)
	filter := domain.AutomationFilter{
		Limit:  10,
		Offset: 0,
	}

	// Test count query (includes deleted_at IS NULL)
	countRows := sqlmock.NewRows([]string{"count"}).AddRow(2)
	mock.ExpectQuery("SELECT COUNT.*FROM automations.*deleted_at IS NULL").
		WillReturnRows(countRows)

	// Test data query (includes deleted_at IS NULL)
	rows := sqlmock.NewRows([]string{
		"id", "workspace_id", "name", "status", "list_id", "trigger_config",
		"trigger_sql", "root_node_id", "nodes", "stats", "created_at", "updated_at", "deleted_at", "exit_on_reply",
	}).AddRow(
		"auto-1", workspaceID, "Auto 1", "draft", "list-123",
		triggerJSON, nil, "node-1", nodesJSON, statsJSON, now, now, nil, false,
	).AddRow(
		"auto-2", workspaceID, "Auto 2", "live", "list-123",
		triggerJSON, nil, "node-2", nodesJSON, statsJSON, now, now, nil, true,
	)

	mock.ExpectQuery("SELECT .* FROM automations WHERE.*deleted_at IS NULL").
		WillReturnRows(rows)

	automations, count, err := repo.List(ctx, workspaceID, filter)
	assert.NoError(t, err)
	assert.Equal(t, 2, count)
	assert.Len(t, automations, 2)
	assert.Equal(t, "auto-1", automations[0].ID)
	assert.Equal(t, "auto-2", automations[1].ID)
	assert.NoError(t, mock.ExpectationsWereMet())

	// Test empty result
	mock.ExpectQuery("SELECT COUNT.*FROM automations.*deleted_at IS NULL").
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(0))

	mock.ExpectQuery("SELECT .* FROM automations WHERE.*deleted_at IS NULL").
		WillReturnRows(sqlmock.NewRows([]string{
			"id", "workspace_id", "name", "status", "list_id", "trigger_config",
			"trigger_sql", "root_node_id", "nodes", "stats", "created_at", "updated_at", "deleted_at",
		}))

	automations, count, err = repo.List(ctx, workspaceID, filter)
	assert.NoError(t, err)
	assert.Equal(t, 0, count)
	assert.Len(t, automations, 0)
	assert.NoError(t, mock.ExpectationsWereMet())

	// Test database error on count
	mock.ExpectQuery("SELECT COUNT.*FROM automations.*deleted_at IS NULL").
		WillReturnError(fmt.Errorf("database error"))

	automations, count, err = repo.List(ctx, workspaceID, filter)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to count automations")
	assert.Equal(t, 0, count)
	assert.Nil(t, automations)
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestAutomationRepository_Update(t *testing.T) {
	db, mock, repo := setupAutomationMock(t)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "workspace-123"
	automation := createTestAutomation("auto-123", workspaceID)
	automation.Name = "Updated Automation"
	automation.Status = domain.AutomationStatusLive

	// Test successful update
	// NOTE: stats is NOT included in the update query - it's only modified via atomic methods
	mock.ExpectExec("UPDATE automations SET").
		WithArgs(
			automation.Name,
			automation.Status,
			automation.ListID,
			sqlmock.AnyArg(), // trigger_config JSON
			automation.TriggerSQL,
			automation.RootNodeID,
			sqlmock.AnyArg(), // nodes JSON
			automation.ExitOnReply,
			sqlmock.AnyArg(), // updated_at
			automation.ID,
			workspaceID,
		).
		WillReturnResult(sqlmock.NewResult(0, 1))

	err := repo.Update(ctx, workspaceID, automation)
	assert.NoError(t, err)
	assert.NoError(t, mock.ExpectationsWereMet())

	// Test not found
	mock.ExpectExec("UPDATE automations SET").
		WithArgs(
			automation.Name,
			automation.Status,
			automation.ListID,
			sqlmock.AnyArg(), // trigger_config JSON
			automation.TriggerSQL,
			automation.RootNodeID,
			sqlmock.AnyArg(), // nodes JSON
			automation.ExitOnReply,
			sqlmock.AnyArg(), // updated_at
			automation.ID,
			workspaceID,
		).
		WillReturnResult(sqlmock.NewResult(0, 0))

	err = repo.Update(ctx, workspaceID, automation)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "automation not found")
	assert.NoError(t, mock.ExpectationsWereMet())

	// Test database error
	mock.ExpectExec("UPDATE automations SET").
		WithArgs(
			automation.Name,
			automation.Status,
			automation.ListID,
			sqlmock.AnyArg(), // trigger_config JSON
			automation.TriggerSQL,
			automation.RootNodeID,
			sqlmock.AnyArg(), // nodes JSON
			automation.ExitOnReply,
			sqlmock.AnyArg(), // updated_at
			automation.ID,
			workspaceID,
		).
		WillReturnError(fmt.Errorf("database error"))

	err = repo.Update(ctx, workspaceID, automation)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to update automation")
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestAutomationRepository_Delete(t *testing.T) {
	db, mock, repo := setupAutomationMock(t)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "workspace-123"
	automationID := "auto-123"

	// Test successful soft-delete
	// 1. Drop trigger (2 statements)
	mock.ExpectExec("DROP TRIGGER IF EXISTS").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("DROP FUNCTION IF EXISTS").WillReturnResult(sqlmock.NewResult(0, 0))
	// 2. Exit active contacts
	mock.ExpectExec("UPDATE contact_automations").WillReturnResult(sqlmock.NewResult(0, 5))
	// 3. Soft delete
	mock.ExpectExec("UPDATE automations SET deleted_at").WillReturnResult(sqlmock.NewResult(0, 1))

	err := repo.Delete(ctx, workspaceID, automationID)
	assert.NoError(t, err)
	assert.NoError(t, mock.ExpectationsWereMet())

	// Test not found (soft-delete)
	mock.ExpectExec("DROP TRIGGER IF EXISTS").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("DROP FUNCTION IF EXISTS").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("UPDATE contact_automations").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("UPDATE automations SET deleted_at").WillReturnResult(sqlmock.NewResult(0, 0))

	err = repo.Delete(ctx, workspaceID, automationID)
	assert.Error(t, err)
	var notFound *domain.ErrNotFound
	require.ErrorAs(t, err, &notFound)
	assert.Equal(t, "automation", notFound.Entity)
	assert.NoError(t, mock.ExpectationsWereMet())

	// Test database error (soft-delete)
	mock.ExpectExec("DROP TRIGGER IF EXISTS").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("DROP FUNCTION IF EXISTS").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("UPDATE contact_automations").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("UPDATE automations SET deleted_at").WillReturnError(fmt.Errorf("database error"))

	err = repo.Delete(ctx, workspaceID, automationID)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to soft-delete automation")
	assert.NoError(t, mock.ExpectationsWereMet())
}

// withTriggerConditions attaches a contacts-source condition to the automation. The
// compiler turns every supported leaf into a correlated subquery, which is why the
// conditions live in the function body and get planned by a probe before install.
func withTriggerConditions(automation *domain.Automation) *domain.Automation {
	automation.Trigger.Conditions = &domain.TreeNode{
		Kind: "leaf",
		Leaf: &domain.TreeNodeLeaf{
			Source: "contacts",
			Contact: &domain.ContactCondition{
				Filters: []*domain.DimensionFilter{
					{
						FieldName:    "country",
						FieldType:    "string",
						Operator:     "equals",
						StringValues: []string{"US"},
					},
				},
			},
		},
	}
	return automation
}

func TestAutomationRepository_CreateAutomationTrigger(t *testing.T) {
	ctx := context.Background()
	workspaceID := "workspace-123"

	t.Run("without conditions: no probe, all DDL in one transaction", func(t *testing.T) {
		db, mock, repo := setupAutomationMock(t)
		defer func() { _ = db.Close() }()

		automation := createTestAutomation("auto-123", workspaceID)
		automation.Status = domain.AutomationStatusLive

		mock.ExpectBegin()
		mock.ExpectExec("SET LOCAL lock_timeout").
			WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec("DROP TRIGGER IF EXISTS").
			WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec("DROP FUNCTION IF EXISTS").
			WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec("CREATE OR REPLACE FUNCTION").
			WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec("CREATE TRIGGER").
			WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectCommit()

		err := repo.CreateAutomationTrigger(ctx, workspaceID, automation)
		assert.NoError(t, err)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	// The probe deliberately runs AFTER the DDL. Nothing is installed either way, because
	// the transaction rolls back — but probing first would take ACCESS SHARE on
	// contact_timeline and then upgrade to the ACCESS EXCLUSIVE the DROPs need, and two
	// concurrent activations in one workspace would deadlock on that upgrade.
	t.Run("with conditions: probe runs after the DDL, before the commit", func(t *testing.T) {
		db, mock, repo := setupAutomationMock(t)
		defer func() { _ = db.Close() }()

		automation := withTriggerConditions(createTestAutomation("auto-123", workspaceID))
		automation.Status = domain.AutomationStatusLive

		mock.ExpectBegin()
		mock.ExpectExec("SET LOCAL lock_timeout").
			WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec("DROP TRIGGER IF EXISTS").
			WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec("DROP FUNCTION IF EXISTS").
			WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec("CREATE OR REPLACE FUNCTION").
			WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec("CREATE TRIGGER").
			WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery("EXPLAIN SELECT").
			WillReturnRows(sqlmock.NewRows([]string{"QUERY PLAN"}).AddRow("Result"))
		mock.ExpectCommit()

		err := repo.CreateAutomationTrigger(ctx, workspaceID, automation)
		assert.NoError(t, err)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("probe failure rolls back the whole install", func(t *testing.T) {
		db, mock, repo := setupAutomationMock(t)
		defer func() { _ = db.Close() }()

		automation := withTriggerConditions(createTestAutomation("auto-123", workspaceID))
		automation.Status = domain.AutomationStatusLive

		mock.ExpectBegin()
		mock.ExpectExec("SET LOCAL lock_timeout").
			WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec("DROP TRIGGER IF EXISTS").
			WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec("DROP FUNCTION IF EXISTS").
			WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec("CREATE OR REPLACE FUNCTION").
			WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec("CREATE TRIGGER").
			WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery("EXPLAIN SELECT").
			WillReturnError(&pq.Error{Code: "42703", Message: `column "nope" does not exist`})
		// No commit expectation: the rollback is what leaves the previously installed
		// trigger in place.
		mock.ExpectRollback()

		err := repo.CreateAutomationTrigger(ctx, workspaceID, automation)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid trigger conditions")

		// The condition came from the caller's trigger configuration, so it has to
		// surface as a 400 rather than an opaque server error.
		var conditionErr *domain.TriggerConditionError
		assert.True(t, errors.As(err, &conditionErr))

		assert.NoError(t, mock.ExpectationsWereMet())
	})

	// A lock timeout or a dropped connection says nothing about the conditions. Reporting
	// it as a bad condition would answer 400 and tell the client not to retry something
	// that would have worked.
	t.Run("a transient probe failure is not blamed on the conditions", func(t *testing.T) {
		db, mock, repo := setupAutomationMock(t)
		defer func() { _ = db.Close() }()

		automation := withTriggerConditions(createTestAutomation("auto-123", workspaceID))
		automation.Status = domain.AutomationStatusLive

		mock.ExpectBegin()
		mock.ExpectExec("SET LOCAL lock_timeout").
			WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec("DROP TRIGGER IF EXISTS").
			WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec("DROP FUNCTION IF EXISTS").
			WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec("CREATE OR REPLACE FUNCTION").
			WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec("CREATE TRIGGER").
			WillReturnResult(sqlmock.NewResult(0, 0))
		// 55P03 lock_not_available — what SET LOCAL lock_timeout produces when another
		// activation is holding ACCESS EXCLUSIVE on contact_timeline.
		mock.ExpectQuery("EXPLAIN SELECT").
			WillReturnError(&pq.Error{Code: "55P03", Message: "canceling statement due to lock timeout"})
		mock.ExpectRollback()

		err := repo.CreateAutomationTrigger(ctx, workspaceID, automation)
		require.Error(t, err)

		var conditionErr *domain.TriggerConditionError
		assert.False(t, errors.As(err, &conditionErr),
			"a lock timeout must not be reported to the caller as an invalid condition")

		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("CREATE TRIGGER failure rolls back the drops", func(t *testing.T) {
		db, mock, repo := setupAutomationMock(t)
		defer func() { _ = db.Close() }()

		automation := createTestAutomation("auto-123", workspaceID)
		automation.Status = domain.AutomationStatusLive

		mock.ExpectBegin()
		mock.ExpectExec("SET LOCAL lock_timeout").
			WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec("DROP TRIGGER IF EXISTS").
			WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec("DROP FUNCTION IF EXISTS").
			WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec("CREATE OR REPLACE FUNCTION").
			WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec("CREATE TRIGGER").
			WillReturnError(fmt.Errorf("database error"))
		// Run as separate autocommitted statements, the two DROPs would already be
		// committed at this point: the trigger the automation was running on before the
		// re-activation is destroyed, and an orphan function is left behind. The
		// rollback is what keeps the previously working trigger in place.
		mock.ExpectRollback()

		err := repo.CreateAutomationTrigger(ctx, workspaceID, automation)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to create trigger")
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("generator failure returns a condition error before any transaction", func(t *testing.T) {
		db, mock, repo := setupAutomationMock(t)
		defer func() { _ = db.Close() }()

		automation := createTestAutomation("auto-123", workspaceID)
		automation.Status = domain.AutomationStatusLive
		automation.Trigger.EventKind = "contact.updated"
		// "email" is not a settable contact field, so the generator rejects it.
		automation.Trigger.UpdatedFields = []string{"email"}

		// No ExpectBegin: reaching the driver at all would surface as a plain error
		// instead of the TriggerConditionError asserted below.
		err := repo.CreateAutomationTrigger(ctx, workspaceID, automation)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to generate trigger SQL")

		var conditionErr *domain.TriggerConditionError
		assert.True(t, errors.As(err, &conditionErr))

		assert.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestAutomationRepository_DropAutomationTrigger(t *testing.T) {
	db, mock, repo := setupAutomationMock(t)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "workspace-123"
	automationID := "auto-123"

	// Test successful drop (2 statements: drop trigger, drop function)
	mock.ExpectExec("DROP TRIGGER IF EXISTS").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("DROP FUNCTION IF EXISTS").
		WillReturnResult(sqlmock.NewResult(0, 0))

	err := repo.DropAutomationTrigger(ctx, workspaceID, automationID)
	assert.NoError(t, err)
	assert.NoError(t, mock.ExpectationsWereMet())

	// Test database error on drop trigger
	mock.ExpectExec("DROP TRIGGER IF EXISTS").
		WillReturnError(fmt.Errorf("database error"))

	err = repo.DropAutomationTrigger(ctx, workspaceID, automationID)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to drop trigger")
	assert.NoError(t, mock.ExpectationsWereMet())
}

// The undo of a failed update drops the trigger the failed install left in place, and needs the
// lock that install needed. DROP TRIGGER queues for ACCESS EXCLUSIVE on contact_timeline and
// every write to contact_timeline queues behind it, so this drop waits no longer than the
// install does, and gives up instead.
func TestAutomationRepository_DropAutomationTriggerWithLockTimeout(t *testing.T) {
	ctx := context.Background()
	workspaceID := "workspace-123"
	automationID := "auto-123"

	t.Run("waits for its lock no longer than the install, and drops trigger and function together", func(t *testing.T) {
		db, mock, repo := setupAutomationMock(t)
		defer func() { _ = db.Close() }()

		mock.ExpectBegin()
		mock.ExpectExec(regexp.QuoteMeta("SET LOCAL lock_timeout = '5s'")).
			WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec(regexp.QuoteMeta("DROP TRIGGER IF EXISTS \"automation_trigger_-auto-123\" ON contact_timeline")).
			WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec(regexp.QuoteMeta("DROP FUNCTION IF EXISTS \"automation_trigger_-auto-123\"()")).
			WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectCommit()

		require.NoError(t, repo.DropAutomationTriggerWithLockTimeout(ctx, workspaceID, automationID))
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("a lock it waited out drops nothing and is reported", func(t *testing.T) {
		db, mock, repo := setupAutomationMock(t)
		defer func() { _ = db.Close() }()

		mock.ExpectBegin()
		mock.ExpectExec(regexp.QuoteMeta("SET LOCAL lock_timeout = '5s'")).
			WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec("DROP TRIGGER IF EXISTS").
			WillReturnError(&pq.Error{Code: "55P03", Message: "canceling statement due to lock timeout"})
		mock.ExpectRollback()

		err := repo.DropAutomationTriggerWithLockTimeout(ctx, workspaceID, automationID)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to drop trigger")
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("an id that cannot name a trigger reaches no DDL", func(t *testing.T) {
		db, mock, repo := setupAutomationMock(t)
		defer func() { _ = db.Close() }()

		err := repo.DropAutomationTriggerWithLockTimeout(ctx, workspaceID, "x ON contact_timeline; DROP TABLE contacts; DROP TRIGGER IF EXISTS z")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "cannot be used in a trigger name")
		assert.NoError(t, mock.ExpectationsWereMet())
	})
}

// Delete accepts an id without loading the automation. Reject malformed ids
// before issuing either DROP, even though both identifiers are quoted.
func TestAutomationRepository_DropAutomationTrigger_RejectsInjectedIdentifier(t *testing.T) {
	ctx := context.Background()
	workspaceID := "workspace-123"

	for _, automationID := range []string{
		"x ON contact_timeline; DROP TABLE contacts; DROP TRIGGER IF EXISTS z",
		"x();DROP TABLE contacts;SELECT now",
		"auto 123",
		`auto"quote`,
	} {
		db, mock, repo := setupAutomationMock(t)

		// No statement expectation at all: reaching the driver is the failure.
		err := repo.DropAutomationTrigger(ctx, workspaceID, automationID)
		require.Error(t, err, "id %q must never be concatenated into DDL", automationID)
		assert.Contains(t, err.Error(), "cannot be used in a trigger name")
		assert.NoError(t, mock.ExpectationsWereMet())

		_ = db.Close()
	}
}

func TestAutomationRepository_GetContactAutomation(t *testing.T) {
	db, mock, repo := setupAutomationMock(t)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "workspace-123"
	id := "ca-123"
	now := time.Now().UTC()

	contextJSON, _ := json.Marshal(map[string]interface{}{"source": "test"})

	// Test successful retrieval
	rows := sqlmock.NewRows([]string{
		"id", "automation_id", "contact_id", "contact_email", "current_node_id", "status",
		"exit_reason", "entered_at", "scheduled_at", "context", "retry_count", "last_error",
		"last_retry_at", "max_retries",
	}).AddRow(
		id, "auto-123", journeyContactID, "test@example.com", "node-1", "active",
		nil, now, now, contextJSON, 0, nil, nil, 3,
	)

	mock.ExpectQuery("SELECT .* FROM contact_automations WHERE id = .*").
		WithArgs(id).
		WillReturnRows(rows)

	ca, err := repo.GetContactAutomation(ctx, workspaceID, id)
	assert.NoError(t, err)
	assert.NotNil(t, ca)
	assert.Equal(t, id, ca.ID)
	assert.Equal(t, "test@example.com", ca.ContactEmail)
	assert.NoError(t, mock.ExpectationsWereMet())

	// Test not found
	mock.ExpectQuery("SELECT .* FROM contact_automations WHERE id = .*").
		WithArgs(id).
		WillReturnError(sql.ErrNoRows)

	ca, err = repo.GetContactAutomation(ctx, workspaceID, id)
	assert.Error(t, err)
	assert.Nil(t, ca)
	assert.Equal(t, "contact automation not found: "+id, err.Error())
	assert.ErrorIs(t, err, domain.ErrContactAutomationNotFound)
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestAutomationRepository_GetContactAutomationByContact(t *testing.T) {
	db, mock, repo := setupAutomationMock(t)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "workspace-123"
	automationID := "auto-123"
	email := "test@example.com"
	now := time.Now().UTC()

	contextJSON, _ := json.Marshal(map[string]interface{}{})

	// Test successful retrieval
	rows := sqlmock.NewRows([]string{
		"id", "automation_id", "contact_id", "contact_email", "current_node_id", "status",
		"exit_reason", "entered_at", "scheduled_at", "context", "retry_count", "last_error",
		"last_retry_at", "max_retries",
	}).AddRow(
		"ca-123", automationID, journeyContactID, email, nil, "active",
		nil, now, nil, contextJSON, 0, nil, nil, 3,
	)

	mock.ExpectQuery(`SELECT .* FROM contact_automations WHERE automation_id = \$1 AND contact_id = \(SELECT designated\.id FROM contacts designated WHERE designated\.email = \$2\) ORDER BY entered_at DESC LIMIT 1`).
		WithArgs(automationID, email).
		WillReturnRows(rows)

	ca, err := repo.GetContactAutomationByContact(ctx, workspaceID, automationID, email)
	assert.NoError(t, err)
	assert.NotNil(t, ca)
	assert.Equal(t, email, ca.ContactEmail)
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestAutomationRepository_ListContactAutomations(t *testing.T) {
	db, mock, repo := setupAutomationMock(t)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "workspace-123"
	now := time.Now().UTC()

	contextJSON, _ := json.Marshal(map[string]interface{}{})

	// Simple filter with just automation ID
	filter := domain.ContactAutomationFilter{
		AutomationID: "auto-123",
		Limit:        10,
		Offset:       0,
	}

	// Test count query
	countRows := sqlmock.NewRows([]string{"count"}).AddRow(2)
	mock.ExpectQuery("SELECT COUNT.*FROM contact_automations.*").
		WithArgs("auto-123").
		WillReturnRows(countRows)

	// Test data query
	rows := sqlmock.NewRows([]string{
		"id", "automation_id", "contact_id", "contact_email", "current_node_id", "status",
		"exit_reason", "entered_at", "scheduled_at", "context", "retry_count", "last_error",
		"last_retry_at", "max_retries",
	}).AddRow(
		"ca-1", "auto-123", journeyContactID, "user1@example.com", nil, "active",
		nil, now, nil, contextJSON, 0, nil, nil, 3,
	).AddRow(
		"ca-2", "auto-123", journeyContactID, "user2@example.com", nil, "active",
		nil, now, nil, contextJSON, 0, nil, nil, 3,
	)

	mock.ExpectQuery("SELECT .* FROM contact_automations WHERE").
		WithArgs("auto-123").
		WillReturnRows(rows)

	cas, count, err := repo.ListContactAutomations(ctx, workspaceID, filter)
	assert.NoError(t, err)
	assert.Equal(t, 2, count)
	assert.Len(t, cas, 2)
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestAutomationRepository_UpdateContactAutomation(t *testing.T) {
	db, mock, repo := setupAutomationMock(t)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "workspace-123"
	ca := createTestContactAutomation("ca-123", "auto-123", "test@example.com")
	ca.Status = domain.ContactAutomationStatusCompleted

	// Test successful update
	mock.ExpectExec("UPDATE contact_automations SET").
		WithArgs(
			ca.CurrentNodeID,
			ca.Status,
			ca.ExitReason,
			ca.ScheduledAt,
			sqlmock.AnyArg(), // context JSON
			ca.RetryCount,
			ca.LastError,
			ca.LastRetryAt,
			ca.MaxRetries,
			ca.ID,
		).
		WillReturnResult(sqlmock.NewResult(0, 1))

	err := repo.UpdateContactAutomation(ctx, workspaceID, ca)
	assert.NoError(t, err)
	assert.NoError(t, mock.ExpectationsWereMet())

	// Test not found
	mock.ExpectExec("UPDATE contact_automations SET").
		WithArgs(
			ca.CurrentNodeID,
			ca.Status,
			ca.ExitReason,
			ca.ScheduledAt,
			sqlmock.AnyArg(),
			ca.RetryCount,
			ca.LastError,
			ca.LastRetryAt,
			ca.MaxRetries,
			ca.ID,
		).
		WillReturnResult(sqlmock.NewResult(0, 0))

	err = repo.UpdateContactAutomation(ctx, workspaceID, ca)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "contact automation not found")
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestAutomationRepository_ClaimScheduledContactAutomations(t *testing.T) {
	db, mock, repo := setupAutomationMock(t)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "workspace-123"
	now := time.Now().UTC()
	limit := 100
	lease := 5 * time.Minute

	contextJSON, _ := json.Marshal(map[string]interface{}{})
	columns := []string{
		"id", "automation_id", "contact_id", "contact_email", "current_node_id", "status",
		"exit_reason", "entered_at", "scheduled_at", "context", "retry_count", "last_error",
		"last_retry_at", "max_retries",
	}
	// One statement picks the due journeys of live automations under row locks, moves their
	// scheduled_at ahead by the lease and returns them, oldest first.
	claimQuery := `(?s)WITH picked AS \(\s*SELECT ca\.id, ca\.scheduled_at AS due_at\s+FROM contact_automations ca\s+JOIN automations a ON ca\.automation_id = a\.id\s+` +
		`WHERE ca\.status = 'active'\s+AND ca\.scheduled_at <= NOW\(\)\s+AND a\.status = 'live'\s+AND a\.deleted_at IS NULL\s+AND EXISTS \(SELECT 1 FROM engine_state WHERE id = 1 AND active_version = 1 AND migration_status = 'ready'\)\s+` +
		`ORDER BY ca\.scheduled_at ASC\s+LIMIT \$1\s+FOR UPDATE OF ca SKIP LOCKED\s*\), claimed AS \(\s*` +
		`UPDATE contact_automations ca\s+SET scheduled_at = NOW\(\) \+ \$2 \* INTERVAL '1 millisecond'\s+FROM picked\s+WHERE ca\.id = picked\.id\s+RETURNING .*picked\.due_at\s*\)` +
		`.*FROM claimed\s+ORDER BY due_at ASC`

	claim := now.Add(lease)
	mock.ExpectQuery(claimQuery).WithArgs(limit, lease.Milliseconds()).
		WillReturnRows(sqlmock.NewRows(columns).AddRow(
			"ca-1", "auto-123", journeyContactID, "user1@example.com", "node-1", "active",
			nil, now, claim, contextJSON, 0, nil, nil, 3,
		))

	cas, err := repo.ClaimScheduledContactAutomations(ctx, workspaceID, limit, lease)
	assert.NoError(t, err)
	require.Len(t, cas, 1)
	assert.Equal(t, "ca-1", cas[0].ID)
	require.NotNil(t, cas[0].ScheduledAt)
	assert.True(t, claim.Equal(*cas[0].ScheduledAt), "ScheduledAt is the claim token")
	assert.NoError(t, mock.ExpectationsWereMet())

	// Nothing due
	mock.ExpectQuery(claimQuery).WithArgs(limit, lease.Milliseconds()).
		WillReturnRows(sqlmock.NewRows(columns))

	cas, err = repo.ClaimScheduledContactAutomations(ctx, workspaceID, limit, lease)
	assert.NoError(t, err)
	assert.Len(t, cas, 0)
	assert.NoError(t, mock.ExpectationsWereMet())

	// Database error
	mock.ExpectQuery(claimQuery).WillReturnError(fmt.Errorf("database error"))

	cas, err = repo.ClaimScheduledContactAutomations(ctx, workspaceID, limit, lease)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to claim scheduled contact automations")
	assert.Nil(t, cas)
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestJourneysAreHeldDuringUpgrades(t *testing.T) {
	db, mock, _ := setupAutomationMock(t)
	defer func() { _ = db.Close() }()
	workspaceRepo := mocks.NewMockWorkspaceRepository(gomock.NewController(t))
	workspaceRepo.EXPECT().GetConnection(gomock.Any(), "ws").Return(db, nil).Times(2)
	const held = `AND EXISTS \(SELECT 1 FROM engine_state WHERE id = 1 AND active_version = 1 AND migration_status = 'ready'\)`
	repo := NewAutomationRepository(workspaceRepo, nil)

	mock.ExpectQuery(`(?s)AND a\.deleted_at IS NULL\s+` + held + `\s+ORDER BY`).WillReturnRows(sqlmock.NewRows([]string{"id"}))
	claimed, err := repo.ClaimScheduledContactAutomations(context.Background(), "ws", 10, time.Minute)
	require.NoError(t, err)
	assert.Empty(t, claimed)

	mock.ExpectQuery(`(?s)AND scheduled_at = \$2\s+` + held + `\s+RETURNING`).WillReturnRows(sqlmock.NewRows([]string{"scheduled_at"}))
	_, renewed, err := repo.RenewContactAutomationClaim(context.Background(), "ws", "journey", time.Now(), time.Minute)
	require.NoError(t, err)
	assert.False(t, renewed)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestAutomationRepository_RenewContactAutomationClaim(t *testing.T) {
	ctx := context.Background()
	token := time.Date(2026, 11, 13, 8, 0, 0, 123456000, time.UTC)
	lease := 5 * time.Minute
	renewQuery := `UPDATE contact_automations\s+SET scheduled_at = NOW\(\) \+ \$3 \* INTERVAL '1 millisecond'\s+WHERE id = \$1 AND status = 'active' AND scheduled_at = \$2\s+AND EXISTS \(SELECT 1 FROM engine_state WHERE id = 1 AND active_version = 1 AND migration_status = 'ready'\)\s+RETURNING scheduled_at`

	t.Run("the holder of the claim renews it and gets the new token", func(t *testing.T) {
		db, mock, repo := setupAutomationMock(t)
		defer func() { _ = db.Close() }()
		mock.ExpectQuery(renewQuery).WithArgs("ca-1", token, lease.Milliseconds()).
			WillReturnRows(sqlmock.NewRows([]string{"scheduled_at"}).AddRow(token.Add(time.Minute)))

		newToken, renewed, err := repo.RenewContactAutomationClaim(ctx, "ws", "ca-1", token, lease)
		require.NoError(t, err)
		assert.True(t, renewed)
		assert.Equal(t, token.Add(time.Minute), newToken)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("a claim taken over or a journey that ended is not renewed", func(t *testing.T) {
		db, mock, repo := setupAutomationMock(t)
		defer func() { _ = db.Close() }()
		mock.ExpectQuery(renewQuery).WithArgs("ca-1", token, lease.Milliseconds()).
			WillReturnRows(sqlmock.NewRows([]string{"scheduled_at"}))

		_, renewed, err := repo.RenewContactAutomationClaim(ctx, "ws", "ca-1", token, lease)
		require.NoError(t, err)
		assert.False(t, renewed)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("a database error is wrapped", func(t *testing.T) {
		db, mock, repo := setupAutomationMock(t)
		defer func() { _ = db.Close() }()
		mock.ExpectQuery(renewQuery).WillReturnError(fmt.Errorf("db down"))

		_, renewed, err := repo.RenewContactAutomationClaim(ctx, "ws", "ca-1", token, lease)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to renew contact automation claim")
		assert.False(t, renewed)
	})
}

func TestAutomationRepository_CreateNodeExecution(t *testing.T) {
	db, mock, repo := setupAutomationMock(t)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "workspace-123"
	entry := createTestNodeExecution("entry-123", "ca-123", "node-123")

	// Test successful create
	mock.ExpectExec("INSERT INTO automation_node_executions").
		WithArgs(
			entry.ID,
			entry.ContactAutomationID,
			entry.AutomationID,
			entry.NodeID,
			entry.NodeType,
			entry.Action,
			sqlmock.AnyArg(), // entered_at
			entry.CompletedAt,
			entry.DurationMs,
			sqlmock.AnyArg(), // output JSON
			entry.Error,
		).
		WillReturnResult(sqlmock.NewResult(1, 1))

	err := repo.CreateNodeExecution(ctx, workspaceID, entry)
	assert.NoError(t, err)
	assert.NoError(t, mock.ExpectationsWereMet())

	// Test database error
	mock.ExpectExec("INSERT INTO automation_node_executions").
		WithArgs(
			entry.ID,
			entry.ContactAutomationID,
			entry.AutomationID,
			entry.NodeID,
			entry.NodeType,
			entry.Action,
			sqlmock.AnyArg(),
			entry.CompletedAt,
			entry.DurationMs,
			sqlmock.AnyArg(),
			entry.Error,
		).
		WillReturnError(fmt.Errorf("database error"))

	err = repo.CreateNodeExecution(ctx, workspaceID, entry)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to create node execution")
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestAutomationRepository_GetNodeExecutions(t *testing.T) {
	db, mock, repo := setupAutomationMock(t)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "workspace-123"
	contactAutomationID := "ca-123"
	now := time.Now().UTC()

	outputJSON, _ := json.Marshal(map[string]interface{}{})

	// Test successful retrieval
	rows := sqlmock.NewRows([]string{
		"id", "contact_automation_id", "node_id", "node_type", "action",
		"entered_at", "completed_at", "duration_ms", "output", "error",
	}).AddRow(
		"entry-1", contactAutomationID, "node-1", "trigger", "entered",
		now, nil, nil, outputJSON, nil,
	).AddRow(
		"entry-2", contactAutomationID, "node-2", "email", "completed",
		now, &now, int64Ptr(100), outputJSON, nil,
	)

	mock.ExpectQuery("SELECT .* FROM automation_node_executions WHERE contact_automation_id = .*").
		WithArgs(contactAutomationID).
		WillReturnRows(rows)

	entries, err := repo.GetNodeExecutions(ctx, workspaceID, contactAutomationID)
	assert.NoError(t, err)
	assert.Len(t, entries, 2)
	assert.Equal(t, "entry-1", entries[0].ID)
	assert.Equal(t, "entry-2", entries[1].ID)
	assert.NoError(t, mock.ExpectationsWereMet())

	// Test empty result
	mock.ExpectQuery("SELECT .* FROM automation_node_executions WHERE contact_automation_id = .*").
		WithArgs(contactAutomationID).
		WillReturnRows(sqlmock.NewRows([]string{
			"id", "contact_automation_id", "node_id", "node_type", "action",
			"entered_at", "completed_at", "duration_ms", "output", "error",
		}))

	entries, err = repo.GetNodeExecutions(ctx, workspaceID, contactAutomationID)
	assert.NoError(t, err)
	assert.Len(t, entries, 0)
	assert.NoError(t, mock.ExpectationsWereMet())

	// Test database error
	mock.ExpectQuery("SELECT .* FROM automation_node_executions WHERE contact_automation_id = .*").
		WithArgs(contactAutomationID).
		WillReturnError(fmt.Errorf("database error"))

	entries, err = repo.GetNodeExecutions(ctx, workspaceID, contactAutomationID)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to get node executions")
	assert.Nil(t, entries)
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestAutomationRepository_UpdateNodeExecution(t *testing.T) {
	db, mock, repo := setupAutomationMock(t)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "workspace-123"
	entry := createTestNodeExecution("entry-123", "ca-123", "node-123")
	now := time.Now().UTC()
	duration := int64(150)
	entry.CompletedAt = &now
	entry.DurationMs = &duration
	entry.Action = domain.NodeActionCompleted

	// Test successful update
	mock.ExpectExec("UPDATE automation_node_executions SET").
		WithArgs(
			entry.Action,
			entry.CompletedAt,
			entry.DurationMs,
			sqlmock.AnyArg(), // output JSON
			entry.Error,
			entry.ID,
		).
		WillReturnResult(sqlmock.NewResult(0, 1))

	err := repo.UpdateNodeExecution(ctx, workspaceID, entry)
	assert.NoError(t, err)
	assert.NoError(t, mock.ExpectationsWereMet())

	// Test not found
	mock.ExpectExec("UPDATE automation_node_executions SET").
		WithArgs(
			entry.Action,
			entry.CompletedAt,
			entry.DurationMs,
			sqlmock.AnyArg(),
			entry.Error,
			entry.ID,
		).
		WillReturnResult(sqlmock.NewResult(0, 0))

	err = repo.UpdateNodeExecution(ctx, workspaceID, entry)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "node execution not found")
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestAutomationRepository_UpdateAutomationStats(t *testing.T) {
	db, mock, repo := setupAutomationMock(t)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "workspace-123"
	automationID := "auto-123"
	stats := &domain.AutomationStats{
		Enrolled:  100,
		Completed: 80,
		Exited:    10,
		Failed:    5,
	}

	// Test successful update
	mock.ExpectExec("UPDATE automations SET stats = .*, updated_at = .*").
		WithArgs(
			sqlmock.AnyArg(), // stats JSON
			sqlmock.AnyArg(), // updated_at
			automationID,
			workspaceID,
		).
		WillReturnResult(sqlmock.NewResult(0, 1))

	err := repo.UpdateAutomationStats(ctx, workspaceID, automationID, stats)
	assert.NoError(t, err)
	assert.NoError(t, mock.ExpectationsWereMet())

	// Test not found
	mock.ExpectExec("UPDATE automations SET stats = .*, updated_at = .*").
		WithArgs(
			sqlmock.AnyArg(),
			sqlmock.AnyArg(),
			automationID,
			workspaceID,
		).
		WillReturnResult(sqlmock.NewResult(0, 0))

	err = repo.UpdateAutomationStats(ctx, workspaceID, automationID, stats)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "automation not found")
	assert.NoError(t, mock.ExpectationsWereMet())

	// Test database error
	mock.ExpectExec("UPDATE automations SET stats = .*, updated_at = .*").
		WithArgs(
			sqlmock.AnyArg(),
			sqlmock.AnyArg(),
			automationID,
			workspaceID,
		).
		WillReturnError(fmt.Errorf("database error"))

	err = repo.UpdateAutomationStats(ctx, workspaceID, automationID, stats)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to update automation stats")
	assert.NoError(t, mock.ExpectationsWereMet())
}

// Helper function for int64 pointer
func int64Ptr(i int64) *int64 {
	return &i
}

// Test transaction variants
func TestAutomationRepository_CreateTx(t *testing.T) {
	db, mock, repo := setupAutomationMock(t)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "workspace-123"
	automation := createTestAutomation("auto-123", workspaceID)

	mock.ExpectBegin()
	mock.ExpectExec("INSERT INTO automations").
		WithArgs(
			automation.ID,
			workspaceID,
			automation.Name,
			automation.Status,
			automation.ListID,
			sqlmock.AnyArg(), // trigger_config
			automation.TriggerSQL,
			automation.RootNodeID,
			sqlmock.AnyArg(), // nodes
			sqlmock.AnyArg(), // stats
			sqlmock.AnyArg(), // created_at
			sqlmock.AnyArg(), // updated_at
			automation.ExitOnReply,
		).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()

	tx, err := db.Begin()
	require.NoError(t, err)

	err = repo.CreateTx(ctx, tx, workspaceID, automation)
	assert.NoError(t, err)

	err = tx.Commit()
	assert.NoError(t, err)
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestAutomationRepository_GetByIDTx(t *testing.T) {
	db, mock, repo := setupAutomationMock(t)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "workspace-123"
	automationID := "auto-123"
	now := time.Now().UTC()

	triggerJSON, _ := json.Marshal(&domain.TimelineTriggerConfig{
		EventKind: "email.opened",
		Frequency: domain.TriggerFrequencyOnce,
	})
	nodesJSON, _ := json.Marshal([]*domain.AutomationNode{})
	statsJSON, _ := json.Marshal(&domain.AutomationStats{})

	mock.ExpectBegin()
	rows := sqlmock.NewRows([]string{
		"id", "workspace_id", "name", "status", "list_id", "trigger_config",
		"trigger_sql", "root_node_id", "nodes", "stats", "created_at", "updated_at", "deleted_at", "exit_on_reply",
	}).AddRow(
		automationID, workspaceID, "Test", "draft", "list-123",
		triggerJSON, nil, "node-root", nodesJSON, statsJSON, now, now, nil, false,
	)
	mock.ExpectQuery("SELECT .* FROM automations WHERE.*deleted_at IS NULL").
		WillReturnRows(rows)
	mock.ExpectCommit()

	tx, err := db.Begin()
	require.NoError(t, err)

	automation, err := repo.GetByIDTx(ctx, tx, workspaceID, automationID)
	assert.NoError(t, err)
	assert.NotNil(t, automation)
	assert.Equal(t, automationID, automation.ID)

	err = tx.Commit()
	assert.NoError(t, err)
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestAutomationRepository_WithTransaction_BeginError(t *testing.T) {
	// WithTransaction is not supported in workspace-scoped repository pattern
	t.Skip("WithTransaction is deprecated for workspace-scoped repositories")
}

func TestAutomationRepository_WithTransaction_CommitError(t *testing.T) {
	// WithTransaction is not supported in workspace-scoped repository pattern
	t.Skip("WithTransaction is deprecated for workspace-scoped repositories")
}

// Test JSON unmarshal errors
func TestAutomationRepository_GetByID_JSONUnmarshalError(t *testing.T) {
	db, mock, repo := setupAutomationMock(t)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "workspace-123"
	automationID := "auto-123"
	now := time.Now().UTC()

	// Invalid JSON for trigger_config
	rows := sqlmock.NewRows([]string{
		"id", "workspace_id", "name", "status", "list_id", "trigger_config",
		"trigger_sql", "root_node_id", "nodes", "stats", "created_at", "updated_at", "deleted_at", "exit_on_reply",
	}).AddRow(
		automationID, workspaceID, "Test", "draft", "list-123",
		"invalid json", nil, "node-root", "[]", "{}", now, now, nil, false,
	)

	mock.ExpectQuery("SELECT .* FROM automations WHERE.*deleted_at IS NULL").
		WillReturnRows(rows)

	automation, err := repo.GetByID(ctx, workspaceID, automationID)
	assert.Error(t, err)
	assert.Nil(t, automation)
	assert.Contains(t, err.Error(), "failed to unmarshal trigger config")
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestAutomationRepository_List_JSONUnmarshalError(t *testing.T) {
	db, mock, repo := setupAutomationMock(t)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "workspace-123"
	now := time.Now().UTC()

	filter := domain.AutomationFilter{
		Limit:  10,
		Offset: 0,
	}

	// Test count query (includes deleted_at IS NULL)
	countRows := sqlmock.NewRows([]string{"count"}).AddRow(1)
	mock.ExpectQuery("SELECT COUNT.*FROM automations.*deleted_at IS NULL").
		WillReturnRows(countRows)

	// Invalid JSON for trigger_config
	rows := sqlmock.NewRows([]string{
		"id", "workspace_id", "name", "status", "list_id", "trigger_config",
		"trigger_sql", "root_node_id", "nodes", "stats", "created_at", "updated_at", "deleted_at", "exit_on_reply",
	}).AddRow(
		"auto-1", workspaceID, "Auto 1", "draft", "list-123",
		"invalid json", nil, "node-1", "[]", "{}", now, now, nil, false,
	)

	mock.ExpectQuery("SELECT .* FROM automations.*deleted_at IS NULL").
		WillReturnRows(rows)

	automations, count, err := repo.List(ctx, workspaceID, filter)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to unmarshal trigger config")
	assert.Equal(t, 0, count)
	assert.Nil(t, automations)
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestAutomationRepository_List_DataQueryError(t *testing.T) {
	db, mock, repo := setupAutomationMock(t)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "workspace-123"

	filter := domain.AutomationFilter{
		Limit:  10,
		Offset: 0,
	}

	// Test count query succeeds (includes deleted_at IS NULL)
	countRows := sqlmock.NewRows([]string{"count"}).AddRow(1)
	mock.ExpectQuery("SELECT COUNT.*FROM automations.*deleted_at IS NULL").
		WillReturnRows(countRows)

	// Data query fails
	mock.ExpectQuery("SELECT .* FROM automations.*deleted_at IS NULL").
		WillReturnError(fmt.Errorf("database error"))

	automations, count, err := repo.List(ctx, workspaceID, filter)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to list automations")
	assert.Equal(t, 0, count)
	assert.Nil(t, automations)
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestAutomationRepository_List_ScanError(t *testing.T) {
	db, mock, repo := setupAutomationMock(t)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "workspace-123"

	filter := domain.AutomationFilter{
		Limit:  10,
		Offset: 0,
	}

	// Test count query (includes deleted_at IS NULL)
	countRows := sqlmock.NewRows([]string{"count"}).AddRow(1)
	mock.ExpectQuery("SELECT COUNT.*FROM automations.*deleted_at IS NULL").
		WillReturnRows(countRows)

	// Return rows with wrong number of columns
	rows := sqlmock.NewRows([]string{"id", "workspace_id"}).
		AddRow("auto-1", workspaceID)

	mock.ExpectQuery("SELECT .* FROM automations.*deleted_at IS NULL").
		WillReturnRows(rows)

	automations, count, err := repo.List(ctx, workspaceID, filter)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to scan automation row")
	assert.Equal(t, 0, count)
	assert.Nil(t, automations)
	assert.NoError(t, mock.ExpectationsWereMet())
}

// A journey whose saved context is not a JSON object is claimed with no context instead of
// failing the claim, which would leave the whole batch to wait out its lease.
func TestAutomationRepository_ClaimScheduledContactAutomations_ContextNotAnObject(t *testing.T) {
	db, mock, repo := setupAutomationMock(t)
	defer func() { _ = db.Close() }()

	now := time.Now().UTC()
	columns := []string{
		"id", "automation_id", "contact_id", "contact_email", "current_node_id", "status",
		"exit_reason", "entered_at", "scheduled_at", "context", "retry_count", "last_error",
		"last_retry_at", "max_retries",
	}
	row := func(id string, context []byte) []driver.Value {
		return []driver.Value{id, "auto-1", journeyContactID, id + "@example.com", "node-1", "active", nil, now, now, context, 0, nil, nil, 3}
	}
	mock.ExpectQuery("WITH picked AS").WillReturnRows(sqlmock.NewRows(columns).
		AddRow(row("ca-1", []byte(`{"a":1}`))...).
		AddRow(row("ca-2", []byte(`[1]`))...).
		AddRow(row("ca-3", []byte(`{"c":3}`))...))

	cas, err := repo.ClaimScheduledContactAutomations(context.Background(), "ws", 10, 5*time.Minute)
	require.NoError(t, err)
	require.Len(t, cas, 3)
	assert.Equal(t, map[string]interface{}{"a": float64(1)}, cas[0].Context)
	assert.Nil(t, cas[1].Context)
	assert.Equal(t, map[string]interface{}{"c": float64(3)}, cas[2].Context)
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestAutomationRepository_ReleaseContactAutomationClaim(t *testing.T) {
	ctx := context.Background()
	token := time.Date(2026, 11, 14, 8, 0, 0, 123456000, time.UTC)
	releaseQuery := `UPDATE contact_automations\s+SET scheduled_at = NOW\(\)\s+WHERE id = \$1 AND status = 'active' AND scheduled_at = \$2`

	t.Run("the holder of the claim hands it back", func(t *testing.T) {
		db, mock, repo := setupAutomationMock(t)
		defer func() { _ = db.Close() }()
		mock.ExpectExec(releaseQuery).WithArgs("ca-1", token).WillReturnResult(sqlmock.NewResult(0, 1))

		released, err := repo.ReleaseContactAutomationClaim(ctx, "ws", "ca-1", token)
		require.NoError(t, err)
		assert.True(t, released)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("a claim taken over or a journey that ended is left alone", func(t *testing.T) {
		db, mock, repo := setupAutomationMock(t)
		defer func() { _ = db.Close() }()
		mock.ExpectExec(releaseQuery).WithArgs("ca-1", token).WillReturnResult(sqlmock.NewResult(0, 0))

		released, err := repo.ReleaseContactAutomationClaim(ctx, "ws", "ca-1", token)
		require.NoError(t, err)
		assert.False(t, released)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("a database error is wrapped", func(t *testing.T) {
		db, mock, repo := setupAutomationMock(t)
		defer func() { _ = db.Close() }()
		mock.ExpectExec(releaseQuery).WillReturnError(fmt.Errorf("db down"))

		released, err := repo.ReleaseContactAutomationClaim(ctx, "ws", "ca-1", token)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to release contact automation claim")
		assert.False(t, released)
	})

	t.Run("an unreadable result is an error", func(t *testing.T) {
		db, mock, repo := setupAutomationMock(t)
		defer func() { _ = db.Close() }()
		mock.ExpectExec(releaseQuery).WillReturnResult(sqlmock.NewErrorResult(fmt.Errorf("no count")))

		released, err := repo.ReleaseContactAutomationClaim(ctx, "ws", "ca-1", token)
		require.Error(t, err)
		assert.False(t, released)
	})
}

func TestAutomationRepository_ClaimScheduledContactAutomations_ScanError(t *testing.T) {
	db, mock, repo := setupAutomationMock(t)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "workspace-123"
	limit := 100

	// Return rows with wrong number of columns
	rows := sqlmock.NewRows([]string{"id", "automation_id"}).
		AddRow("ca-1", "auto-123")

	mock.ExpectQuery("WITH picked AS").
		WillReturnRows(rows)

	cas, err := repo.ClaimScheduledContactAutomations(ctx, workspaceID, limit, 5*time.Minute)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to scan contact automation row")
	assert.Nil(t, cas)
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestAutomationRepository_GetNodeExecutions_ScanError(t *testing.T) {
	db, mock, repo := setupAutomationMock(t)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "workspace-123"
	contactAutomationID := "ca-123"

	// Return rows with wrong number of columns
	rows := sqlmock.NewRows([]string{"id", "contact_automation_id"}).
		AddRow("entry-1", contactAutomationID)

	mock.ExpectQuery("SELECT .* FROM automation_node_executions WHERE contact_automation_id = .*").
		WithArgs(contactAutomationID).
		WillReturnRows(rows)

	entries, err := repo.GetNodeExecutions(ctx, workspaceID, contactAutomationID)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to scan node execution row")
	assert.Nil(t, entries)
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestAutomationRepository_Update_RowsAffectedError(t *testing.T) {
	db, mock, repo := setupAutomationMock(t)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "workspace-123"
	automation := createTestAutomation("auto-123", workspaceID)

	mock.ExpectExec("UPDATE automations SET").
		WithArgs(
			automation.Name,
			automation.Status,
			automation.ListID,
			sqlmock.AnyArg(), // trigger_config
			automation.TriggerSQL,
			automation.RootNodeID,
			sqlmock.AnyArg(), // nodes
			automation.ExitOnReply,
			sqlmock.AnyArg(), // updated_at
			automation.ID,
			workspaceID,
		).
		WillReturnResult(sqlmock.NewErrorResult(fmt.Errorf("rows affected error")))

	err := repo.Update(ctx, workspaceID, automation)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to get rows affected")
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestAutomationRepository_Delete_RowsAffectedError(t *testing.T) {
	db, mock, repo := setupAutomationMock(t)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "workspace-123"
	automationID := "auto-123"

	// Drop trigger, exit contacts, then soft-delete returns rows affected error
	mock.ExpectExec("DROP TRIGGER IF EXISTS").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("DROP FUNCTION IF EXISTS").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("UPDATE contact_automations").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("UPDATE automations SET deleted_at").
		WillReturnResult(sqlmock.NewErrorResult(fmt.Errorf("rows affected error")))

	err := repo.Delete(ctx, workspaceID, automationID)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to get rows affected")
	assert.NoError(t, mock.ExpectationsWereMet())
}

// ========================================
// Soft-Delete Tests (TDD)
// ========================================

func TestAutomationRepository_Delete_SoftDelete(t *testing.T) {
	db, mock, repo := setupAutomationMock(t)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "workspace-123"
	automationID := "auto-123"

	// Test successful soft-delete with full flow:
	// 1. Drop trigger (2 statements)
	mock.ExpectExec("DROP TRIGGER IF EXISTS").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("DROP FUNCTION IF EXISTS").WillReturnResult(sqlmock.NewResult(0, 0))
	// 2. Exit active contacts
	mock.ExpectExec("UPDATE contact_automations").WillReturnResult(sqlmock.NewResult(0, 3))
	// 3. Soft delete
	mock.ExpectExec("UPDATE automations SET deleted_at").WillReturnResult(sqlmock.NewResult(0, 1))

	err := repo.Delete(ctx, workspaceID, automationID)
	assert.NoError(t, err)
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestAutomationRepository_Delete_NotFound(t *testing.T) {
	db, mock, repo := setupAutomationMock(t)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "workspace-123"
	automationID := "auto-123"

	// No rows affected - automation not found or already deleted
	mock.ExpectExec("DROP TRIGGER IF EXISTS").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("DROP FUNCTION IF EXISTS").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("UPDATE contact_automations").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("UPDATE automations SET deleted_at").WillReturnResult(sqlmock.NewResult(0, 0))

	err := repo.Delete(ctx, workspaceID, automationID)
	assert.Error(t, err)
	var notFound *domain.ErrNotFound
	require.ErrorAs(t, err, &notFound)
	assert.Equal(t, "automation", notFound.Entity)
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestAutomationRepository_Delete_DatabaseError(t *testing.T) {
	db, mock, repo := setupAutomationMock(t)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "workspace-123"
	automationID := "auto-123"

	mock.ExpectExec("DROP TRIGGER IF EXISTS").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("DROP FUNCTION IF EXISTS").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("UPDATE contact_automations").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("UPDATE automations SET deleted_at").WillReturnError(fmt.Errorf("database error"))

	err := repo.Delete(ctx, workspaceID, automationID)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to soft-delete automation")
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestAutomationRepository_Delete_ExitsActiveContacts(t *testing.T) {
	db, mock, repo := setupAutomationMock(t)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "workspace-123"
	automationID := "auto-123"

	// Verify that active contacts are exited
	mock.ExpectExec("DROP TRIGGER IF EXISTS").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("DROP FUNCTION IF EXISTS").WillReturnResult(sqlmock.NewResult(0, 0))
	// Exit contacts returns 10 updated rows
	mock.ExpectExec("UPDATE contact_automations.*status = 'exited'").WillReturnResult(sqlmock.NewResult(0, 10))
	mock.ExpectExec("UPDATE automations SET deleted_at").WillReturnResult(sqlmock.NewResult(0, 1))

	err := repo.Delete(ctx, workspaceID, automationID)
	assert.NoError(t, err)
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestAutomationRepository_Delete_ExitContactsError(t *testing.T) {
	db, mock, repo := setupAutomationMock(t)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "workspace-123"
	automationID := "auto-123"

	// Exit contacts fails
	mock.ExpectExec("DROP TRIGGER IF EXISTS").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("DROP FUNCTION IF EXISTS").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("UPDATE contact_automations").WillReturnError(fmt.Errorf("exit contacts error"))

	err := repo.Delete(ctx, workspaceID, automationID)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to exit active contacts")
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestAutomationRepository_GetByID_ExcludesDeleted(t *testing.T) {
	db, mock, repo := setupAutomationMock(t)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "workspace-123"
	automationID := "auto-123"

	// Query should include deleted_at IS NULL condition
	// When automation is soft-deleted, it should not be returned
	mock.ExpectQuery("SELECT .* FROM automations WHERE.*deleted_at IS NULL").
		WithArgs(automationID, workspaceID).
		WillReturnError(sql.ErrNoRows)

	automation, err := repo.GetByID(ctx, workspaceID, automationID)
	assert.Error(t, err)
	assert.Nil(t, automation)
	assert.Contains(t, err.Error(), "automation not found")
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestAutomationRepository_List_ExcludesDeleted(t *testing.T) {
	db, mock, repo := setupAutomationMock(t)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "workspace-123"
	now := time.Now().UTC()

	triggerJSON, _ := json.Marshal(&domain.TimelineTriggerConfig{
		EventKind: "email.opened",
		Frequency: domain.TriggerFrequencyOnce,
	})
	nodesJSON, _ := json.Marshal([]*domain.AutomationNode{})
	statsJSON, _ := json.Marshal(&domain.AutomationStats{})

	// Default filter should exclude deleted automations
	filter := domain.AutomationFilter{
		Limit:  10,
		Offset: 0,
	}

	// Count query should include deleted_at IS NULL
	countRows := sqlmock.NewRows([]string{"count"}).AddRow(1)
	mock.ExpectQuery("SELECT COUNT.*FROM automations.*deleted_at IS NULL").
		WillReturnRows(countRows)

	// Data query should include deleted_at IS NULL
	rows := sqlmock.NewRows([]string{
		"id", "workspace_id", "name", "status", "list_id", "trigger_config",
		"trigger_sql", "root_node_id", "nodes", "stats", "created_at", "updated_at", "deleted_at", "exit_on_reply",
	}).AddRow(
		"auto-1", workspaceID, "Auto 1", "draft", "list-123",
		triggerJSON, nil, "node-1", nodesJSON, statsJSON, now, now, nil, false,
	)

	mock.ExpectQuery("SELECT .* FROM automations WHERE.*deleted_at IS NULL").
		WillReturnRows(rows)

	automations, count, err := repo.List(ctx, workspaceID, filter)
	assert.NoError(t, err)
	assert.Equal(t, 1, count)
	assert.Len(t, automations, 1)
	assert.Nil(t, automations[0].DeletedAt)
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestAutomationRepository_List_IncludeDeleted(t *testing.T) {
	db, mock, repo := setupAutomationMock(t)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "workspace-123"
	now := time.Now().UTC()
	deletedAt := now.Add(-time.Hour)

	triggerJSON, _ := json.Marshal(&domain.TimelineTriggerConfig{
		EventKind: "email.opened",
		Frequency: domain.TriggerFrequencyOnce,
	})
	nodesJSON, _ := json.Marshal([]*domain.AutomationNode{})
	statsJSON, _ := json.Marshal(&domain.AutomationStats{})

	// Filter with IncludeDeleted = true
	filter := domain.AutomationFilter{
		IncludeDeleted: true,
		Limit:          10,
		Offset:         0,
	}

	// Count query should NOT filter by deleted_at
	countRows := sqlmock.NewRows([]string{"count"}).AddRow(2)
	mock.ExpectQuery("SELECT COUNT.*FROM automations.*workspace_id").
		WillReturnRows(countRows)

	// Data query should NOT filter by deleted_at
	rows := sqlmock.NewRows([]string{
		"id", "workspace_id", "name", "status", "list_id", "trigger_config",
		"trigger_sql", "root_node_id", "nodes", "stats", "created_at", "updated_at", "deleted_at", "exit_on_reply",
	}).AddRow(
		"auto-1", workspaceID, "Auto 1", "draft", "list-123",
		triggerJSON, nil, "node-1", nodesJSON, statsJSON, now, now, nil, false,
	).AddRow(
		"auto-2", workspaceID, "Auto 2 (Deleted)", "draft", "list-123",
		triggerJSON, nil, "node-2", nodesJSON, statsJSON, now, now, deletedAt, true,
	)

	mock.ExpectQuery("SELECT .* FROM automations WHERE").
		WillReturnRows(rows)

	automations, count, err := repo.List(ctx, workspaceID, filter)
	assert.NoError(t, err)
	assert.Equal(t, 2, count)
	assert.Len(t, automations, 2)
	// First automation is not deleted
	assert.Nil(t, automations[0].DeletedAt)
	// Second automation is deleted
	assert.NotNil(t, automations[1].DeletedAt)
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestAutomationRepository_ListContactAutomations_CountError(t *testing.T) {
	db, mock, repo := setupAutomationMock(t)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "workspace-123"

	// Empty filter so we can test without complex argument matching
	filter := domain.ContactAutomationFilter{
		Limit: 10,
	}

	mock.ExpectQuery("SELECT COUNT.*FROM contact_automations.*").
		WillReturnError(fmt.Errorf("database error"))

	cas, count, err := repo.ListContactAutomations(ctx, workspaceID, filter)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to count contact automations")
	assert.Equal(t, 0, count)
	assert.Nil(t, cas)
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestAutomationRepository_ListContactAutomations_DataQueryError(t *testing.T) {
	db, mock, repo := setupAutomationMock(t)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "workspace-123"

	// Empty filter so we can test without complex argument matching
	filter := domain.ContactAutomationFilter{
		Limit: 10,
	}

	countRows := sqlmock.NewRows([]string{"count"}).AddRow(1)
	mock.ExpectQuery("SELECT COUNT.*FROM contact_automations.*").
		WillReturnRows(countRows)

	mock.ExpectQuery("SELECT .* FROM contact_automations.*").
		WillReturnError(fmt.Errorf("database error"))

	cas, count, err := repo.ListContactAutomations(ctx, workspaceID, filter)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to list contact automations")
	assert.Equal(t, 0, count)
	assert.Nil(t, cas)
	assert.NoError(t, mock.ExpectationsWereMet())
}

// UpdateIfStatus is the optimistic lock the three status transitions write through. Without
// it, Update writes back the status it read a moment earlier, so a Pause that lands between
// that read and that write is silently reverted to live — and the trigger it dropped is never
// reinstalled, leaving an automation that shows Live and enrols nobody.
func TestAutomationRepository_UpdateIfStatus(t *testing.T) {
	ctx := context.Background()
	workspaceID := "workspace-123"

	t.Run("writes and reports true when the stored status still matches", func(t *testing.T) {
		db, mock, repo := setupAutomationMock(t)
		defer func() { _ = db.Close() }()

		automation := createTestAutomation("auto-123", workspaceID)
		automation.Status = domain.AutomationStatusPaused

		// The predicate belongs in the WHERE clause, not in a re-read before it: a re-read
		// narrows the window, only the predicate closes it.
		mock.ExpectExec(`UPDATE automations SET .* WHERE .*status`).
			WithArgs(
				automation.Name,
				automation.Status,
				automation.ListID,
				sqlmock.AnyArg(), // trigger_config JSON
				automation.TriggerSQL,
				automation.RootNodeID,
				sqlmock.AnyArg(), // nodes JSON
				automation.ExitOnReply,
				sqlmock.AnyArg(), // updated_at
				automation.ID,
				workspaceID,
				domain.AutomationStatusLive, // expected status
			).
			WillReturnResult(sqlmock.NewResult(0, 1))

		updated, err := repo.UpdateIfStatus(ctx, workspaceID, automation, domain.AutomationStatusLive)
		assert.NoError(t, err)
		assert.True(t, updated)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("reports false without an error when another transition got there first", func(t *testing.T) {
		db, mock, repo := setupAutomationMock(t)
		defer func() { _ = db.Close() }()

		automation := createTestAutomation("auto-123", workspaceID)
		automation.Status = domain.AutomationStatusPaused

		mock.ExpectExec(`UPDATE automations SET .* WHERE .*status`).
			WillReturnResult(sqlmock.NewResult(0, 0))

		// Not an error: a lost race is a normal outcome the caller turns into a 409, and
		// "automation not found" — what the unconditional Update says — would be a lie.
		updated, err := repo.UpdateIfStatus(ctx, workspaceID, automation, domain.AutomationStatusLive)
		assert.NoError(t, err)
		assert.False(t, updated)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("surfaces a database error", func(t *testing.T) {
		db, mock, repo := setupAutomationMock(t)
		defer func() { _ = db.Close() }()

		automation := createTestAutomation("auto-123", workspaceID)

		mock.ExpectExec(`UPDATE automations SET`).
			WillReturnError(errors.New("connection reset"))

		updated, err := repo.UpdateIfStatus(ctx, workspaceID, automation, domain.AutomationStatusLive)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "connection reset")
		assert.False(t, updated)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("surfaces a rows-affected error", func(t *testing.T) {
		db, mock, repo := setupAutomationMock(t)
		defer func() { _ = db.Close() }()

		automation := createTestAutomation("auto-123", workspaceID)

		mock.ExpectExec(`UPDATE automations SET`).
			WillReturnResult(sqlmock.NewErrorResult(errors.New("driver does not support RowsAffected")))

		updated, err := repo.UpdateIfStatus(ctx, workspaceID, automation, domain.AutomationStatusLive)
		assert.Error(t, err)
		assert.False(t, updated)
		assert.NoError(t, mock.ExpectationsWereMet())
	})
}

// A write that leaves an automation live needs the lists it requires to exist. It locks them in
// the transaction that writes the row, so a list deletion either finishes first and is seen
// here, or waits for this write and then sees the automation live.
func TestAutomationRepository_UpdateIfStatus_RequiredLists(t *testing.T) {
	ctx := context.Background()
	workspaceID := "workspace-123"

	const lockQuery = `SELECT id, name, deleted_at IS NOT NULL FROM lists WHERE id = ANY($1) ORDER BY id FOR SHARE`
	lockColumns := []string{"id", "name", "deleted"}

	// Live, sending email to its own list, triggered by another list's events, and adding
	// contacts to a third: RequiredListIDs names them in that order.
	liveAutomation := func() *domain.Automation {
		listID := "list-watched"
		automation := createTestAutomation("auto-123", workspaceID)
		automation.Status = domain.AutomationStatusLive
		automation.ListID = "list-own"
		automation.Trigger = &domain.TimelineTriggerConfig{
			EventKind: "list.subscribed", ListID: &listID, Frequency: domain.TriggerFrequencyEveryTime,
		}
		automation.Nodes = []*domain.AutomationNode{
			{ID: "node-email", AutomationID: "auto-123", Type: domain.NodeTypeEmail, Config: map[string]interface{}{"template_id": "tpl"}},
			{ID: "node-add", AutomationID: "auto-123", Type: domain.NodeTypeAddToList, Config: map[string]interface{}{"list_id": "list-target", "status": "active"}},
		}
		return automation
	}
	required := pq.Array([]string{"list-own", "list-watched", "list-target"})

	t.Run("locks the lists it requires and writes in the same transaction", func(t *testing.T) {
		db, mock, repo := setupAutomationMock(t)
		defer func() { _ = db.Close() }()

		mock.ExpectBegin()
		mock.ExpectQuery(regexp.QuoteMeta(lockQuery)).WithArgs(required).
			WillReturnRows(sqlmock.NewRows(lockColumns).
				AddRow("list-own", "Own", false).AddRow("list-target", "Target", false).AddRow("list-watched", "Watched", false))
		mock.ExpectExec(`UPDATE automations SET .* WHERE .*status`).
			WithArgs(
				sqlmock.AnyArg(),            // name
				domain.AutomationStatusLive, // the status written
				"list-own",
				sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(),
				"auto-123", workspaceID,
				domain.AutomationStatusPaused, // the status expected
			).
			WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectCommit()

		updated, err := repo.UpdateIfStatus(ctx, workspaceID, liveAutomation(), domain.AutomationStatusPaused)
		require.NoError(t, err)
		assert.True(t, updated)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("refuses when a list it requires is deleted, naming it, and writes nothing", func(t *testing.T) {
		db, mock, repo := setupAutomationMock(t)
		defer func() { _ = db.Close() }()

		mock.ExpectBegin()
		mock.ExpectQuery(regexp.QuoteMeta(lockQuery)).WithArgs(required).
			WillReturnRows(sqlmock.NewRows(lockColumns).
				AddRow("list-own", "Own", true).AddRow("list-target", "Target", false).AddRow("list-watched", "Watched", true))
		mock.ExpectRollback()

		updated, err := repo.UpdateIfStatus(ctx, workspaceID, liveAutomation(), domain.AutomationStatusPaused)
		assert.False(t, updated)
		var refusal *domain.AutomationDeletedListError
		require.True(t, errors.As(err, &refusal), "got %v", err)
		assert.Equal(t, "auto-123", refusal.AutomationID)
		assert.Equal(t, []domain.ListRef{{ID: "list-own", Name: "Own"}, {ID: "list-watched", Name: "Watched"}}, refusal.Lists)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("refuses a list with no row, by its id, as one that does not exist", func(t *testing.T) {
		db, mock, repo := setupAutomationMock(t)
		defer func() { _ = db.Close() }()

		mock.ExpectBegin()
		mock.ExpectQuery(regexp.QuoteMeta(lockQuery)).WithArgs(required).
			WillReturnRows(sqlmock.NewRows(lockColumns).AddRow("list-own", "Own", false).AddRow("list-watched", "Watched", false))
		mock.ExpectRollback()

		updated, err := repo.UpdateIfStatus(ctx, workspaceID, liveAutomation(), domain.AutomationStatusPaused)
		assert.False(t, updated)
		var refusal *domain.AutomationDeletedListError
		require.True(t, errors.As(err, &refusal), "got %v", err)
		assert.Equal(t, []domain.ListRef{{ID: "list-target", Missing: true}}, refusal.Lists)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	// The rows come back in id order, the order the locks are taken in; the refusal names the
	// lists in the order the automation uses them, whether deleted or missing.
	t.Run("names the lists it refuses in the order the automation uses them", func(t *testing.T) {
		db, mock, repo := setupAutomationMock(t)
		defer func() { _ = db.Close() }()

		mock.ExpectBegin()
		mock.ExpectQuery(regexp.QuoteMeta(lockQuery)).WithArgs(required).
			WillReturnRows(sqlmock.NewRows(lockColumns).
				AddRow("list-target", "Target", true).AddRow("list-watched", "Watched", false))
		mock.ExpectRollback()

		updated, err := repo.UpdateIfStatus(ctx, workspaceID, liveAutomation(), domain.AutomationStatusPaused)
		assert.False(t, updated)
		var refusal *domain.AutomationDeletedListError
		require.True(t, errors.As(err, &refusal), "got %v", err)
		assert.Equal(t, []domain.ListRef{{ID: "list-own", Missing: true}, {ID: "list-target", Name: "Target"}}, refusal.Lists)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("reports false and commits nothing when another transition got there first", func(t *testing.T) {
		db, mock, repo := setupAutomationMock(t)
		defer func() { _ = db.Close() }()

		mock.ExpectBegin()
		mock.ExpectQuery(regexp.QuoteMeta(lockQuery)).WithArgs(required).
			WillReturnRows(sqlmock.NewRows(lockColumns).
				AddRow("list-own", "Own", false).AddRow("list-target", "Target", false).AddRow("list-watched", "Watched", false))
		mock.ExpectExec(`UPDATE automations SET .* WHERE .*status`).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectRollback()

		updated, err := repo.UpdateIfStatus(ctx, workspaceID, liveAutomation(), domain.AutomationStatusPaused)
		require.NoError(t, err)
		assert.False(t, updated)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("surfaces a failed lock and writes nothing", func(t *testing.T) {
		db, mock, repo := setupAutomationMock(t)
		defer func() { _ = db.Close() }()

		mock.ExpectBegin()
		mock.ExpectQuery(regexp.QuoteMeta(lockQuery)).WithArgs(required).WillReturnError(errors.New("lock timeout"))
		mock.ExpectRollback()

		updated, err := repo.UpdateIfStatus(ctx, workspaceID, liveAutomation(), domain.AutomationStatusPaused)
		assert.False(t, updated)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "lock timeout")
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("surfaces a failed write", func(t *testing.T) {
		db, mock, repo := setupAutomationMock(t)
		defer func() { _ = db.Close() }()

		mock.ExpectBegin()
		mock.ExpectQuery(regexp.QuoteMeta(lockQuery)).WithArgs(required).
			WillReturnRows(sqlmock.NewRows(lockColumns).
				AddRow("list-own", "Own", false).AddRow("list-target", "Target", false).AddRow("list-watched", "Watched", false))
		mock.ExpectExec(`UPDATE automations SET`).WillReturnError(errors.New("connection reset"))
		mock.ExpectRollback()

		updated, err := repo.UpdateIfStatus(ctx, workspaceID, liveAutomation(), domain.AutomationStatusPaused)
		assert.False(t, updated)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "connection reset")
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("surfaces a failed begin and a failed commit", func(t *testing.T) {
		db, mock, repo := setupAutomationMock(t)
		defer func() { _ = db.Close() }()

		mock.ExpectBegin().WillReturnError(errors.New("too many connections"))
		updated, err := repo.UpdateIfStatus(ctx, workspaceID, liveAutomation(), domain.AutomationStatusPaused)
		assert.False(t, updated)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "too many connections")

		mock.ExpectBegin()
		mock.ExpectQuery(regexp.QuoteMeta(lockQuery)).WithArgs(required).
			WillReturnRows(sqlmock.NewRows(lockColumns).
				AddRow("list-own", "Own", false).AddRow("list-target", "Target", false).AddRow("list-watched", "Watched", false))
		mock.ExpectExec(`UPDATE automations SET`).WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectCommit().WillReturnError(errors.New("connection reset"))
		updated, err = repo.UpdateIfStatus(ctx, workspaceID, liveAutomation(), domain.AutomationStatusPaused)
		assert.False(t, updated)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to commit")
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	// Pausing, and any change to a paused or draft automation, may name a deleted list: it is
	// going live again that is refused. Nor does a live automation that requires no list pay
	// for a lock.
	t.Run("takes no lock for a write that does not leave the automation live, or requires no list", func(t *testing.T) {
		paused := liveAutomation()
		paused.Status = domain.AutomationStatusPaused

		noLists := createTestAutomation("auto-123", workspaceID)
		noLists.Status = domain.AutomationStatusLive
		noLists.Nodes = []*domain.AutomationNode{
			{ID: "node-delay", AutomationID: "auto-123", Type: domain.NodeTypeDelay, Config: map[string]interface{}{"duration": 1, "unit": "days"}},
		}

		for name, automation := range map[string]*domain.Automation{"paused": paused, "live, requiring no list": noLists} {
			t.Run(name, func(t *testing.T) {
				db, mock, repo := setupAutomationMock(t)
				defer func() { _ = db.Close() }()

				// No Begin, no lock: the write alone.
				mock.ExpectExec(`UPDATE automations SET .* WHERE .*status`).WillReturnResult(sqlmock.NewResult(0, 1))

				updated, err := repo.UpdateIfStatus(ctx, workspaceID, automation, domain.AutomationStatusLive)
				require.NoError(t, err)
				assert.True(t, updated)
				assert.NoError(t, mock.ExpectationsWereMet())
			})
		}
	})
}
