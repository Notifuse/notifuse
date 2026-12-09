package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/golang/mock/gomock"
	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	"github.com/Notifuse/notifuse/internal/repository/testutil"
	"github.com/Notifuse/notifuse/pkg/crypto"
	pkgDatabase "github.com/Notifuse/notifuse/pkg/database"
)

// keepDataRetentionSQL is the settings document Update writes with the stored data_retention
// kept, and keepBotProtectionSQL the same with the stored bot_protection_integration_id kept
// too: each has a single writer (SetDataRetentionSettings, SetBotProtection).
const keepDataRetentionSQL = `\(CASE WHEN workspaces\.settings \? 'data_retention' THEN jsonb_set\(\$2::jsonb, '\{data_retention\}', workspaces\.settings->'data_retention'\) ELSE \$2::jsonb - 'data_retention' END\)`
const keepBotProtectionSQL = `\(CASE WHEN workspaces\.settings \? 'bot_protection_integration_id' THEN jsonb_set\(` + keepDataRetentionSQL + `, '\{bot_protection_integration_id\}', workspaces\.settings->'bot_protection_integration_id'\) ELSE ` + keepDataRetentionSQL + ` - 'bot_protection_integration_id' END\)`

// keepSingleWriterKeysSQL is keepBotProtectionSQL with the stored company_custom_field_labels
// kept too: only SetCompanyCustomFieldLabels writes them.
const keepSingleWriterKeysSQL = `\(CASE WHEN workspaces\.settings \? 'company_custom_field_labels' THEN jsonb_set\(` + keepBotProtectionSQL + `, '\{company_custom_field_labels\}', workspaces\.settings->'company_custom_field_labels'\) ELSE ` + keepBotProtectionSQL + ` - 'company_custom_field_labels' END\)`

// updateWorkspaceSQL matches the full workspace save. It pins the clauses that keep
// the stored MCP switch, which only SetMCPSettings writes, the stored DKIM keys,
// which only UpdateDKIMKeys writes, and the settings keepSingleWriterKeysSQL keeps.
const updateWorkspaceSQL = `(?s)UPDATE workspaces\s+SET name = \$1,\s+settings = CASE\s+WHEN workspaces\.settings \? 'dkim_keys'\s+THEN jsonb_set\(\s+CASE WHEN workspaces\.settings \? 'mcp' THEN jsonb_set\(` + keepSingleWriterKeysSQL + `, '\{mcp\}', workspaces\.settings->'mcp'\) ELSE ` + keepSingleWriterKeysSQL + ` - 'mcp' END,\s+'\{dkim_keys\}', workspaces\.settings->'dkim_keys', true\)\s+ELSE \(CASE WHEN workspaces\.settings \? 'mcp' THEN jsonb_set\(` + keepSingleWriterKeysSQL + `, '\{mcp\}', workspaces\.settings->'mcp'\) ELSE ` + keepSingleWriterKeysSQL + ` - 'mcp' END\) - 'dkim_keys'\s+END,\s+integrations = \$3, updated_at = \$4\s+WHERE id = \$5`

const setMCPSettingsSQL = `UPDATE workspaces\s+SET settings = jsonb_set\(COALESCE\(settings, '\{\}'::jsonb\), '\{mcp\}', \$2::jsonb\), updated_at = \$3\s+WHERE id = \$1`

const setBotProtectionSQL = `(?s)UPDATE workspaces\s+SET settings = CASE WHEN \$2::text = '' THEN COALESCE\(settings, '\{\}'::jsonb\) - 'bot_protection_integration_id'\s+ELSE jsonb_set\(COALESCE\(settings, '\{\}'::jsonb\), '\{bot_protection_integration_id\}', to_jsonb\(\$2::text\)\) END,\s+updated_at = \$3\s+WHERE id = \$1\s+AND \(\$2::text = '' OR EXISTS \(\s*SELECT 1 FROM jsonb_array_elements\(\s*CASE WHEN jsonb_typeof\(integrations\) = 'array' THEN integrations ELSE '\[\]'::jsonb END\s*\) AS integration\s+WHERE integration->>'id' = \$2::text AND integration->>'type' = 'turnstile'\s*\)\)`

const setCompanyCustomFieldLabelsSQL = `(?s)UPDATE workspaces\s+SET settings = CASE WHEN \$2::jsonb IS NULL THEN COALESCE\(settings, '\{\}'::jsonb\) - 'company_custom_field_labels'\s+ELSE jsonb_set\(COALESCE\(settings, '\{\}'::jsonb\), '\{company_custom_field_labels\}', \$2::jsonb\) END,\s+updated_at = \$3\s+WHERE id = \$1`

const workspaceExistsSQL = `SELECT EXISTS \(SELECT 1 FROM workspaces WHERE id = \$1\)`

// mockConnectionManager is a simple mock for testing
type mockConnectionManager struct {
	workspaceDBs map[string]*sql.DB
	systemDB     *sql.DB
	// closeErr, when set, is returned by CloseWorkspaceConnection.
	closeErr error
	// forgotten records the IDs passed to ForgetUnknownWorkspace, in order.
	forgotten []string
}

func newMockConnectionManager(systemDB *sql.DB) *mockConnectionManager {
	return &mockConnectionManager{
		workspaceDBs: make(map[string]*sql.DB),
		systemDB:     systemDB,
	}
}

func (m *mockConnectionManager) GetSystemConnection() *sql.DB {
	return m.systemDB
}

func (m *mockConnectionManager) GetWorkspaceConnection(ctx context.Context, workspaceID string) (*sql.DB, error) {
	if db, ok := m.workspaceDBs[workspaceID]; ok {
		return db, nil
	}
	// For tests, return the system DB as a fallback
	return m.systemDB, nil
}

func (m *mockConnectionManager) CloseWorkspaceConnection(workspaceID string) error {
	delete(m.workspaceDBs, workspaceID)
	return m.closeErr
}

func (m *mockConnectionManager) ForgetUnknownWorkspace(workspaceID string) {
	m.forgotten = append(m.forgotten, workspaceID)
}

func (m *mockConnectionManager) GetStats() pkgDatabase.ConnectionStats {
	return pkgDatabase.ConnectionStats{}
}

func (m *mockConnectionManager) Close() error {
	return nil
}

func (m *mockConnectionManager) AddWorkspaceDB(workspaceID string, db *sql.DB) {
	m.workspaceDBs[workspaceID] = db
}

func TestWorkspaceRepository_GetByID(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	repo := mocks.NewMockWorkspaceRepository(ctrl)

	t.Run("successful retrieval", func(t *testing.T) {
		workspaceID := "testworkspace"
		workspaceName := "Test Workspace"
		createdAt := time.Now()
		updatedAt := time.Now()

		expectedWorkspace := &domain.Workspace{
			ID:   workspaceID,
			Name: workspaceName,
			Settings: domain.WorkspaceSettings{
				Timezone:  "UTC",
				SecretKey: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			},
			Integrations: []domain.Integration{
				{
					Type: domain.IntegrationTypeEmail,
					EmailProvider: domain.EmailProvider{
						Kind: domain.EmailProviderKindMailgun,
					},
				},
			},
			CreatedAt: createdAt,
			UpdatedAt: updatedAt,
		}

		repo.EXPECT().GetByID(context.Background(), workspaceID).Return(expectedWorkspace, nil)

		workspace, err := repo.GetByID(context.Background(), workspaceID)
		require.NoError(t, err)
		assert.Equal(t, workspaceID, workspace.ID)
		assert.Equal(t, workspaceName, workspace.Name)
		assert.Equal(t, "UTC", workspace.Settings.Timezone)
		assert.Equal(t, createdAt.Unix(), workspace.CreatedAt.Unix())
		assert.Equal(t, updatedAt.Unix(), workspace.UpdatedAt.Unix())
		assert.NotNil(t, workspace.Integrations)
		assert.Len(t, workspace.Integrations, 1)
	})

	t.Run("workspace not found", func(t *testing.T) {
		repo.EXPECT().GetByID(context.Background(), "nonexistent").Return(nil, fmt.Errorf("workspace not found"))

		workspace, err := repo.GetByID(context.Background(), "nonexistent")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not found")
		assert.Nil(t, workspace)
	})

	t.Run("database connection error", func(t *testing.T) {
		repo.EXPECT().GetByID(context.Background(), "testworkspace").Return(nil, fmt.Errorf("connection refused"))

		workspace, err := repo.GetByID(context.Background(), "testworkspace")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "connection refused")
		assert.Nil(t, workspace)
	})

	t.Run("empty workspace ID", func(t *testing.T) {
		repo.EXPECT().GetByID(context.Background(), "").Return(nil, fmt.Errorf("workspace not found"))

		workspace, err := repo.GetByID(context.Background(), "")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not found")
		assert.Nil(t, workspace)
	})

	t.Run("workspace with minimal settings", func(t *testing.T) {
		workspaceID := "minimal-workspace"
		workspaceName := "Minimal Workspace"
		createdAt := time.Now()
		updatedAt := time.Now()

		expectedWorkspace := &domain.Workspace{
			ID:   workspaceID,
			Name: workspaceName,
			Settings: domain.WorkspaceSettings{
				Timezone: "UTC",
			},
			Integrations: []domain.Integration{},
			CreatedAt:    createdAt,
			UpdatedAt:    updatedAt,
		}

		repo.EXPECT().GetByID(context.Background(), workspaceID).Return(expectedWorkspace, nil)

		workspace, err := repo.GetByID(context.Background(), workspaceID)
		require.NoError(t, err)
		assert.Equal(t, workspaceID, workspace.ID)
		assert.Equal(t, workspaceName, workspace.Name)
		assert.Equal(t, "UTC", workspace.Settings.Timezone)
		assert.Empty(t, workspace.Integrations)
	})

	t.Run("workspace with null integrations", func(t *testing.T) {
		workspaceID := "null-integrations-workspace"
		workspaceName := "Null Integrations Workspace"
		createdAt := time.Now()
		updatedAt := time.Now()

		expectedWorkspace := &domain.Workspace{
			ID:   workspaceID,
			Name: workspaceName,
			Settings: domain.WorkspaceSettings{
				Timezone:  "UTC",
				SecretKey: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			},
			Integrations: []domain.Integration{},
			CreatedAt:    createdAt,
			UpdatedAt:    updatedAt,
		}

		repo.EXPECT().GetByID(context.Background(), workspaceID).Return(expectedWorkspace, nil)

		workspace, err := repo.GetByID(context.Background(), workspaceID)
		require.NoError(t, err)
		assert.Equal(t, workspaceID, workspace.ID)
		assert.Equal(t, workspaceName, workspace.Name)
		assert.Equal(t, "UTC", workspace.Settings.Timezone)
		assert.Empty(t, workspace.Integrations)
	})
}

func TestWorkspaceRepository_List(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	repo := mocks.NewMockWorkspaceRepository(ctrl)

	t.Run("successful retrieval with multiple workspaces", func(t *testing.T) {
		workspace1CreatedAt := time.Now().Add(-2 * time.Hour)
		workspace1UpdatedAt := time.Now().Add(-2 * time.Hour)
		workspace2CreatedAt := time.Now().Add(-1 * time.Hour)
		workspace2UpdatedAt := time.Now().Add(-1 * time.Hour)

		expectedWorkspaces := []*domain.Workspace{
			{
				ID:   "workspace2",
				Name: "Workspace 2",
				Settings: domain.WorkspaceSettings{
					Timezone:  "Europe/London",
					SecretKey: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
				},
				Integrations: []domain.Integration{},
				CreatedAt:    workspace2CreatedAt,
				UpdatedAt:    workspace2UpdatedAt,
			},
			{
				ID:   "workspace1",
				Name: "Workspace 1",
				Settings: domain.WorkspaceSettings{
					Timezone:  "UTC",
					SecretKey: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
				},
				Integrations: []domain.Integration{
					{
						Type: domain.IntegrationTypeEmail,
						EmailProvider: domain.EmailProvider{
							Kind: domain.EmailProviderKindMailgun,
						},
					},
				},
				CreatedAt: workspace1CreatedAt,
				UpdatedAt: workspace1UpdatedAt,
			},
		}

		repo.EXPECT().List(context.Background()).Return(expectedWorkspaces, nil)

		workspaces, err := repo.List(context.Background())
		require.NoError(t, err)
		assert.Equal(t, 2, len(workspaces))

		// Verify order (newest first)
		assert.Equal(t, "workspace2", workspaces[0].ID)
		assert.Equal(t, "Workspace 2", workspaces[0].Name)
		assert.Equal(t, "Europe/London", workspaces[0].Settings.Timezone)

		assert.Equal(t, "workspace1", workspaces[1].ID)
		assert.Equal(t, "Workspace 1", workspaces[1].Name)
		assert.Equal(t, "UTC", workspaces[1].Settings.Timezone)
		assert.Len(t, workspaces[1].Integrations, 1)
	})

	t.Run("empty result set", func(t *testing.T) {
		repo.EXPECT().List(context.Background()).Return([]*domain.Workspace{}, nil)

		workspaces, err := repo.List(context.Background())
		require.NoError(t, err)
		assert.Empty(t, workspaces)
	})

	t.Run("single workspace", func(t *testing.T) {
		createdAt := time.Now()
		updatedAt := time.Now()

		expectedWorkspaces := []*domain.Workspace{
			{
				ID:   "single-workspace",
				Name: "Single Workspace",
				Settings: domain.WorkspaceSettings{
					Timezone:  "America/New_York",
					SecretKey: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
				},
				Integrations: []domain.Integration{
					{
						Type: domain.IntegrationTypeEmail,
						EmailProvider: domain.EmailProvider{
							Kind: domain.EmailProviderKindSMTP,
						},
					},
				},
				CreatedAt: createdAt,
				UpdatedAt: updatedAt,
			},
		}

		repo.EXPECT().List(context.Background()).Return(expectedWorkspaces, nil)

		workspaces, err := repo.List(context.Background())
		require.NoError(t, err)
		assert.Equal(t, 1, len(workspaces))
		assert.Equal(t, "single-workspace", workspaces[0].ID)
		assert.Equal(t, "Single Workspace", workspaces[0].Name)
		assert.Equal(t, "America/New_York", workspaces[0].Settings.Timezone)
		assert.Len(t, workspaces[0].Integrations, 1)
	})

	t.Run("database connection error", func(t *testing.T) {
		repo.EXPECT().List(context.Background()).Return(nil, fmt.Errorf("connection timeout"))

		workspaces, err := repo.List(context.Background())
		require.Error(t, err)
		assert.Contains(t, err.Error(), "connection timeout")
		assert.Nil(t, workspaces)
	})

	t.Run("workspaces with various configurations", func(t *testing.T) {
		workspace1CreatedAt := time.Now().Add(-2 * time.Hour)
		workspace1UpdatedAt := time.Now().Add(-2 * time.Hour)
		workspace2CreatedAt := time.Now().Add(-1 * time.Hour)
		workspace2UpdatedAt := time.Now().Add(-1 * time.Hour)

		expectedWorkspaces := []*domain.Workspace{
			{
				ID:   "full-workspace",
				Name: "Full Workspace",
				Settings: domain.WorkspaceSettings{
					Timezone:  "Asia/Tokyo",
					SecretKey: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
				},
				Integrations: []domain.Integration{
					{
						Type: domain.IntegrationTypeEmail,
						EmailProvider: domain.EmailProvider{
							Kind: domain.EmailProviderKindMailgun,
						},
					},
					{
						Type: domain.IntegrationTypeEmail,
						EmailProvider: domain.EmailProvider{
							Kind: domain.EmailProviderKindSMTP,
						},
					},
				},
				CreatedAt: workspace2CreatedAt,
				UpdatedAt: workspace2UpdatedAt,
			},
			{
				ID:   "minimal-workspace",
				Name: "Minimal Workspace",
				Settings: domain.WorkspaceSettings{
					Timezone: "UTC",
				},
				Integrations: []domain.Integration{},
				CreatedAt:    workspace1CreatedAt,
				UpdatedAt:    workspace1UpdatedAt,
			},
		}

		repo.EXPECT().List(context.Background()).Return(expectedWorkspaces, nil)

		workspaces, err := repo.List(context.Background())
		require.NoError(t, err)
		assert.Equal(t, 2, len(workspaces))

		// Verify full workspace
		assert.Equal(t, "full-workspace", workspaces[0].ID)
		assert.Equal(t, "Asia/Tokyo", workspaces[0].Settings.Timezone)
		assert.Len(t, workspaces[0].Integrations, 2)

		// Verify minimal workspace
		assert.Equal(t, "minimal-workspace", workspaces[1].ID)
		assert.Equal(t, "UTC", workspaces[1].Settings.Timezone)
		assert.Empty(t, workspaces[1].Integrations)
	})
}

func TestWorkspaceRepository_Create(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	repo := mocks.NewMockWorkspaceRepository(ctrl)

	t.Run("successful creation", func(t *testing.T) {
		workspace := &domain.Workspace{
			ID:   "test-workspace",
			Name: "Test Workspace",
			Settings: domain.WorkspaceSettings{
				Timezone:  "UTC",
				SecretKey: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			},
		}

		repo.EXPECT().Create(context.Background(), workspace).Return(nil)

		err := repo.Create(context.Background(), workspace)
		require.NoError(t, err)
	})

	t.Run("workspace ID already exists", func(t *testing.T) {
		workspace := &domain.Workspace{
			ID:   "existing-workspace",
			Name: "Existing Workspace",
			Settings: domain.WorkspaceSettings{
				Timezone:  "UTC",
				SecretKey: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			},
		}

		repo.EXPECT().Create(context.Background(), workspace).Return(fmt.Errorf("workspace with ID existing-workspace already exists"))

		err := repo.Create(context.Background(), workspace)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "already exists")
	})

	t.Run("database error during creation", func(t *testing.T) {
		workspace := &domain.Workspace{
			ID:   "test-workspace",
			Name: "Test Workspace",
			Settings: domain.WorkspaceSettings{
				Timezone:  "UTC",
				SecretKey: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			},
		}

		repo.EXPECT().Create(context.Background(), workspace).Return(fmt.Errorf("failed to create workspace: database error"))

		err := repo.Create(context.Background(), workspace)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to create workspace")
	})
}

func TestWorkspaceRepository_Update(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	repo := mocks.NewMockWorkspaceRepository(ctrl)

	t.Run("successful update", func(t *testing.T) {
		workspace := &domain.Workspace{
			ID:   "workspace1",
			Name: "Updated Workspace",
			Settings: domain.WorkspaceSettings{
				Timezone:  "America/New_York",
				SecretKey: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			},
			Integrations: []domain.Integration{
				{
					ID:   "integration-1",
					Name: "SMTP Integration",
					Type: domain.IntegrationTypeEmail,
					EmailProvider: domain.EmailProvider{
						Kind: domain.EmailProviderKindSMTP,
					},
				},
			},
		}

		repo.EXPECT().Update(context.Background(), workspace).Return(nil)

		err := repo.Update(context.Background(), workspace)
		require.NoError(t, err)
	})

	t.Run("workspace not found", func(t *testing.T) {
		workspace := &domain.Workspace{
			ID:   "nonexistent-workspace",
			Name: "Nonexistent Workspace",
			Settings: domain.WorkspaceSettings{
				Timezone:  "UTC",
				SecretKey: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			},
		}

		repo.EXPECT().Update(context.Background(), workspace).Return(fmt.Errorf("workspace with ID nonexistent-workspace not found"))

		err := repo.Update(context.Background(), workspace)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not found")
	})

	t.Run("database connection error", func(t *testing.T) {
		workspace := &domain.Workspace{
			ID:   "workspace1",
			Name: "Updated Workspace",
			Settings: domain.WorkspaceSettings{
				Timezone:  "Europe/Paris",
				SecretKey: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			},
		}

		repo.EXPECT().Update(context.Background(), workspace).Return(fmt.Errorf("failed to update workspace: connection lost"))

		err := repo.Update(context.Background(), workspace)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "connection lost")
	})
}

func TestWorkspaceRepository_Delete(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	repo := mocks.NewMockWorkspaceRepository(ctrl)

	t.Run("successful deletion", func(t *testing.T) {
		workspaceID := "test-workspace"

		repo.EXPECT().Delete(context.Background(), workspaceID).Return(nil)

		err := repo.Delete(context.Background(), workspaceID)
		require.NoError(t, err)
	})

	t.Run("workspace not found", func(t *testing.T) {
		workspaceID := "nonexistent-workspace"

		repo.EXPECT().Delete(context.Background(), workspaceID).Return(fmt.Errorf("workspace not found"))

		err := repo.Delete(context.Background(), workspaceID)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "workspace not found")
	})

	t.Run("database error during deletion", func(t *testing.T) {
		workspaceID := "error-workspace"

		repo.EXPECT().Delete(context.Background(), workspaceID).Return(fmt.Errorf("database error"))

		err := repo.Delete(context.Background(), workspaceID)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "database error")
	})

	t.Run("permission denied during database deletion", func(t *testing.T) {
		workspaceID := "permission-denied-workspace"

		repo.EXPECT().Delete(context.Background(), workspaceID).Return(fmt.Errorf("permission denied"))

		err := repo.Delete(context.Background(), workspaceID)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "permission denied")
	})
}

// Tests below exercise the real repository implementation against a mocked SQL database

func TestWorkspaceRepository_GetByID_Postgres(t *testing.T) {
	db, mock, cleanup := testutil.SetupMockDB(t)
	defer cleanup()

	dbConfig := &config.DatabaseConfig{Prefix: "notifuse"}
	connMgr := newMockConnectionManager(db)
	repo := NewWorkspaceRepository(db, dbConfig, "secret-key", connMgr)

	workspaceID := "ws_123"
	createdAt := time.Now().Truncate(time.Second)
	updatedAt := createdAt

	enc, err := crypto.EncryptString("mysecret", "secret-key")
	require.NoError(t, err)

	settings := domain.WorkspaceSettings{Timezone: "UTC", EncryptedSecretKey: enc}
	settingsJSON, err := json.Marshal(settings)
	require.NoError(t, err)

	rows := sqlmock.NewRows([]string{"id", "name", "settings", "integrations", "created_at", "updated_at"}).
		AddRow(workspaceID, "Test WS", settingsJSON, nil, createdAt, updatedAt)

	mock.ExpectQuery(`SELECT id, name, settings, integrations, created_at, updated_at\s+FROM workspaces\s+WHERE id = \$1`).
		WithArgs(workspaceID).
		WillReturnRows(rows)

	w, err := repo.GetByID(context.Background(), workspaceID)
	require.NoError(t, err)
	assert.Equal(t, workspaceID, w.ID)
	assert.Equal(t, "Test WS", w.Name)
	assert.Equal(t, "UTC", w.Settings.Timezone)
	assert.Equal(t, "mysecret", w.Settings.SecretKey)

	// not found
	mock.ExpectQuery(`SELECT id, name, settings, integrations, created_at, updated_at\s+FROM workspaces\s+WHERE id = \$1`).
		WithArgs("missing").
		WillReturnError(sql.ErrNoRows)

	_, err = repo.GetByID(context.Background(), "missing")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not found")

	// db error
	mock.ExpectQuery(`SELECT id, name, settings, integrations, created_at, updated_at\s+FROM workspaces\s+WHERE id = \$1`).
		WithArgs("boom").
		WillReturnError(fmt.Errorf("db error"))

	_, err = repo.GetByID(context.Background(), "boom")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "db error")
}

func TestWorkspaceRepository_List_Postgres(t *testing.T) {
	db, mock, cleanup := testutil.SetupMockDB(t)
	defer cleanup()

	dbConfig := &config.DatabaseConfig{Prefix: "notifuse"}
	connMgr := newMockConnectionManager(db)
	repo := NewWorkspaceRepository(db, dbConfig, "secret-key", connMgr)

	enc1, err := crypto.EncryptString("s1", "secret-key")
	require.NoError(t, err)
	enc2, err := crypto.EncryptString("s2", "secret-key")
	require.NoError(t, err)

	s1, _ := json.Marshal(domain.WorkspaceSettings{Timezone: "Europe/London", EncryptedSecretKey: enc1})
	s2, _ := json.Marshal(domain.WorkspaceSettings{Timezone: "UTC", EncryptedSecretKey: enc2})

	newer := time.Now().Truncate(time.Second)
	older := newer.Add(-time.Hour)

	rows := sqlmock.NewRows([]string{"id", "name", "settings", "integrations", "created_at", "updated_at"}).
		AddRow("w2", "Workspace 2", s1, nil, newer, newer).
		AddRow("w1", "Workspace 1", s2, nil, older, older)

	mock.ExpectQuery(`SELECT id, name, settings, integrations, created_at, updated_at\s+FROM workspaces\s+ORDER BY created_at DESC`).
		WillReturnRows(rows)

	list, err := repo.List(context.Background())
	require.NoError(t, err)
	require.Len(t, list, 2)
	assert.Equal(t, "w2", list[0].ID)
	assert.Equal(t, "s1", list[0].Settings.SecretKey)
	assert.Equal(t, "w1", list[1].ID)
	assert.Equal(t, "s2", list[1].Settings.SecretKey)

	// empty result
	emptyRows := sqlmock.NewRows([]string{"id", "name", "settings", "integrations", "created_at", "updated_at"})
	mock.ExpectQuery(`SELECT id, name, settings, integrations, created_at, updated_at\s+FROM workspaces\s+ORDER BY created_at DESC`).
		WillReturnRows(emptyRows)

	list, err = repo.List(context.Background())
	require.NoError(t, err)
	assert.Empty(t, list)
	// Must be a non-nil empty slice so the API serializes `[]` not `null`.
	// The root user reads this list directly and the console crashes on a
	// null `workspaces.length`.
	assert.NotNil(t, list)

	// db error
	mock.ExpectQuery(`SELECT id, name, settings, integrations, created_at, updated_at\s+FROM workspaces\s+ORDER BY created_at DESC`).
		WillReturnError(fmt.Errorf("db err"))

	_, err = repo.List(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "db err")
}

func TestWorkspaceRepository_Update_Postgres(t *testing.T) {
	db, mock, cleanup := testutil.SetupMockDB(t)
	defer cleanup()

	dbConfig := &config.DatabaseConfig{Prefix: "notifuse"}
	connMgr := newMockConnectionManager(db)
	repo := NewWorkspaceRepository(db, dbConfig, "secret-key", connMgr)

	w := &domain.Workspace{
		ID:   "ws1",
		Name: "Updated Name",
		Settings: domain.WorkspaceSettings{
			Timezone:  "UTC",
			SecretKey: "supersecret",
		},
		Integrations: []domain.Integration{},
	}

	mock.ExpectExec(updateWorkspaceSQL).
		WithArgs(w.Name, sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), w.ID).
		WillReturnResult(sqlmock.NewResult(0, 1))

	err := repo.Update(context.Background(), w)
	require.NoError(t, err)
	assert.Equal(t, "supersecret", w.Settings.SecretKey)

	// not found (0 rows affected)
	mock.ExpectExec(updateWorkspaceSQL).
		WithArgs(w.Name, sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), "missing").
		WillReturnResult(sqlmock.NewResult(0, 0))

	wMissing := *w
	wMissing.ID = "missing"
	err = repo.Update(context.Background(), &wMissing)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not found")

	// db error during update
	mock.ExpectExec(updateWorkspaceSQL).
		WithArgs(w.Name, sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), w.ID).
		WillReturnError(fmt.Errorf("update failed"))

	err = repo.Update(context.Background(), w)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "update failed")

	// error getting affected rows
	mock.ExpectExec(updateWorkspaceSQL).
		WithArgs(w.Name, sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), w.ID).
		WillReturnResult(sqlmock.NewErrorResult(fmt.Errorf("rows affected error")))

	err = repo.Update(context.Background(), w)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "rows affected error")

	// before save validation error (missing secret key)
	wNoSecret := &domain.Workspace{ID: "ws1", Name: "Updated Name", Settings: domain.WorkspaceSettings{Timezone: "UTC"}}
	err = repo.Update(context.Background(), wNoSecret)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "secret key")
}

// An API client that read a workspace before a SECRET_KEY rotation may send back the
// encrypted credentials it read, under the former key. Written as is, every load of the workspace would then
// fail, so the repository refuses a credential its key does not open, before writing.
func TestWorkspaceRepository_RefusesCredentialsItsKeyDoesNotOpen(t *testing.T) {
	const repoKey = "secret-key"

	smtpWorkspace := func(t *testing.T, id, encryptedPassword string) *domain.Workspace {
		t.Helper()
		return &domain.Workspace{
			ID:   id,
			Name: "Workspace",
			Settings: domain.WorkspaceSettings{
				Timezone:  "UTC",
				SecretKey: "supersecret",
			},
			Integrations: []domain.Integration{{
				ID:   "smtp",
				Name: "SMTP",
				Type: domain.IntegrationTypeEmail,
				EmailProvider: domain.EmailProvider{
					Kind: domain.EmailProviderKindSMTP,
					SMTP: &domain.SMTPSettings{Host: "smtp.example.com", Port: 587, EncryptedPassword: encryptedPassword},
				},
			}},
		}
	}
	underAnotherKey, err := crypto.EncryptString("pass", "the-key-before-the-rotation")
	require.NoError(t, err)
	underRepoKey, err := crypto.EncryptString("pass", repoKey)
	require.NoError(t, err)

	t.Run("an update echoing a credential under another key writes nothing", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()
		repo := NewWorkspaceRepository(db, &config.DatabaseConfig{Prefix: "notifuse"}, repoKey, newMockConnectionManager(db))

		err := repo.Update(context.Background(), smtpWorkspace(t, "ws1", underAnotherKey))

		require.ErrorIs(t, err, domain.ErrStaleCredential)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("an update carrying a value that is no ciphertext writes nothing", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()
		repo := NewWorkspaceRepository(db, &config.DatabaseConfig{Prefix: "notifuse"}, repoKey, newMockConnectionManager(db))

		err := repo.Update(context.Background(), smtpWorkspace(t, "ws1", "not-a-ciphertext"))

		require.ErrorIs(t, err, domain.ErrStaleCredential)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("an update echoing a credential under its key is written", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()
		repo := NewWorkspaceRepository(db, &config.DatabaseConfig{Prefix: "notifuse"}, repoKey, newMockConnectionManager(db))

		mock.ExpectExec(updateWorkspaceSQL).
			WithArgs("Workspace", sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), "ws1").
			WillReturnResult(sqlmock.NewResult(0, 1))

		require.NoError(t, repo.Update(context.Background(), smtpWorkspace(t, "ws1", underRepoKey)))
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("free-form content named like a credential is written", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()
		repo := NewWorkspaceRepository(db, &config.DatabaseConfig{Prefix: "notifuse"}, repoKey, newMockConnectionManager(db))

		mock.ExpectExec(updateWorkspaceSQL).
			WithArgs("Workspace", sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), "ws1").
			WillReturnResult(sqlmock.NewResult(0, 1))

		w := smtpWorkspace(t, "ws1", underRepoKey)
		w.Settings.CustomFieldLabels = map[string]string{"encrypted_note": "Note"}
		require.NoError(t, repo.Update(context.Background(), w))
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	// Nothing reads a provider the integration does not use, and every version before
	// 42.0 stored it as sent.
	t.Run("a value no key opens under a provider the integration does not use is written", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()
		repo := NewWorkspaceRepository(db, &config.DatabaseConfig{Prefix: "notifuse"}, repoKey, newMockConnectionManager(db))

		mock.ExpectExec(updateWorkspaceSQL).
			WithArgs("Workspace", sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), "ws1").
			WillReturnResult(sqlmock.NewResult(0, 1))

		w := smtpWorkspace(t, "ws1", underRepoKey)
		w.Integrations[0].EmailProvider.SES = &domain.AmazonSESSettings{Region: "eu-west-1", EncryptedSecretKey: "not-a-ciphertext"}
		require.NoError(t, repo.Update(context.Background(), w))
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("a creation carrying a credential under another key creates no database", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()
		repo := NewWorkspaceRepository(db, &config.DatabaseConfig{Prefix: "notifuse"}, repoKey, newMockConnectionManager(db))

		mock.ExpectQuery(`SELECT EXISTS\(SELECT 1 FROM workspaces WHERE id = \$1\)`).
			WithArgs("ws2").
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))

		err := repo.Create(context.Background(), smtpWorkspace(t, "ws2", underAnotherKey))

		require.ErrorIs(t, err, domain.ErrStaleCredential)
		assert.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestWorkspaceRepository_checkWorkspaceIDExists_Postgres(t *testing.T) {
	db, mock, cleanup := testutil.SetupMockDB(t)
	defer cleanup()

	connMgr := newMockConnectionManager(db)
	repo := NewWorkspaceRepository(db, &config.DatabaseConfig{Prefix: "notifuse"}, "secret-key", connMgr).(*workspaceRepository)

	// exists = true
	mock.ExpectQuery(`SELECT EXISTS\(SELECT 1 FROM workspaces WHERE id = \$1\)`).
		WithArgs("ws_exists").
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))
	exists, err := repo.checkWorkspaceIDExists(context.Background(), "ws_exists")
	require.NoError(t, err)
	assert.True(t, exists)

	// exists = false
	mock.ExpectQuery(`SELECT EXISTS\(SELECT 1 FROM workspaces WHERE id = \$1\)`).
		WithArgs("ws_missing").
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
	exists, err = repo.checkWorkspaceIDExists(context.Background(), "ws_missing")
	require.NoError(t, err)
	assert.False(t, exists)

	// db error
	mock.ExpectQuery(`SELECT EXISTS\(SELECT 1 FROM workspaces WHERE id = \$1\)`).
		WithArgs("boom").
		WillReturnError(fmt.Errorf("db error"))
	_, err = repo.checkWorkspaceIDExists(context.Background(), "boom")
	require.Error(t, err)
}

func TestWorkspaceRepository_Create_Postgres_ErrorsBeforeDBCreation(t *testing.T) {
	db, mock, cleanup := testutil.SetupMockDB(t)
	defer cleanup()

	connMgr := newMockConnectionManager(db)
	repo := NewWorkspaceRepository(db, &config.DatabaseConfig{Prefix: "notifuse"}, "secret-key", connMgr).(*workspaceRepository)

	// 1) ID already exists -> early error (still happens before DB creation)
	mock.ExpectQuery(`SELECT EXISTS\(SELECT 1 FROM workspaces WHERE id = \$1\)`).
		WithArgs("dup").
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))
	dup := &domain.Workspace{ID: "dup", Name: "Dup", Settings: domain.WorkspaceSettings{Timezone: "UTC", SecretKey: "s"}}
	err := repo.Create(context.Background(), dup)
	assert.ErrorIs(t, err, domain.ErrWorkspaceAlreadyExists)

	// 2) BeforeSave error (missing secret key) - happens before DB creation
	mock.ExpectQuery(`SELECT EXISTS\(SELECT 1 FROM workspaces WHERE id = \$1\)`).
		WithArgs("no-secret").
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
	noSecret := &domain.Workspace{ID: "no-secret", Name: "NS", Settings: domain.WorkspaceSettings{Timezone: "UTC"}}
	err = repo.Create(context.Background(), noSecret)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "secret key")

	// The creation itself goes through the createWorkspaceDatabase seam: see
	// TestWorkspaceRepository_CreateUnderNameLock.
}

func TestWorkspaceRepository_Delete_Postgres(t *testing.T) {
	db, mock, cleanup := testutil.SetupMockDB(t)
	defer cleanup()

	dbConfig := &config.DatabaseConfig{User: "postgres", Prefix: "notifuse"}
	connMgr := newMockConnectionManager(db)
	repo := NewWorkspaceRepository(db, dbConfig, "secret-key", connMgr).(*workspaceRepository)
	repo.workspaceDatabaseLock = passThroughWorkspaceLock(nil)

	workspaceID := "ws1"
	safeID := strings.ReplaceAll(workspaceID, "-", "_")
	dbName := fmt.Sprintf("%s_ws_%s", dbConfig.Prefix, safeID)

	// Error from the drop
	dropQuery := fmt.Sprintf(`DROP DATABASE IF EXISTS %s WITH (FORCE)`, pq.QuoteIdentifier(dbName))
	mock.ExpectExec(regexp.QuoteMeta(dropQuery)).
		WillReturnError(fmt.Errorf("perm denied"))
	err := repo.Delete(context.Background(), workspaceID)
	require.Error(t, err)

	// Successful delete path
	mock.ExpectExec(regexp.QuoteMeta(dropQuery)).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectBegin()

	// user_workspaces
	mock.ExpectExec(`DELETE FROM user_workspaces WHERE workspace_id = \$1`).
		WithArgs(workspaceID).
		WillReturnResult(sqlmock.NewResult(0, 3))
	// invitations
	mock.ExpectExec(`DELETE FROM workspace_invitations WHERE workspace_id = \$1`).
		WithArgs(workspaceID).
		WillReturnResult(sqlmock.NewResult(0, 2))
	// workspace row
	mock.ExpectExec(`DELETE FROM workspaces WHERE id = \$1`).
		WithArgs(workspaceID).
		WillReturnResult(sqlmock.NewResult(0, 1))
	// tasks a restore may have created since the service deleted them
	mock.ExpectExec(`DELETE FROM tasks WHERE workspace_id = \$1`).
		WithArgs(workspaceID).
		WillReturnResult(sqlmock.NewResult(0, 2))
	mock.ExpectCommit()

	err = repo.Delete(context.Background(), workspaceID)
	require.NoError(t, err)

	// Not found on final delete
	mock.ExpectExec(regexp.QuoteMeta(dropQuery)).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectBegin()
	mock.ExpectExec(`DELETE FROM user_workspaces WHERE workspace_id = \$1`).
		WithArgs(workspaceID).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`DELETE FROM workspace_invitations WHERE workspace_id = \$1`).
		WithArgs(workspaceID).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`DELETE FROM workspaces WHERE id = \$1`).
		WithArgs(workspaceID).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectRollback()

	err = repo.Delete(context.Background(), workspaceID)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not found")

	// Error on intermediate deletes
	mock.ExpectExec(regexp.QuoteMeta(dropQuery)).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectBegin()
	mock.ExpectExec(`DELETE FROM user_workspaces WHERE workspace_id = \$1`).
		WithArgs(workspaceID).
		WillReturnError(fmt.Errorf("uw error"))
	mock.ExpectRollback()
	err = repo.Delete(context.Background(), workspaceID)
	require.Error(t, err)
	assert.ErrorContains(t, err, "uw error")
	assert.ErrorContains(t, err, workspaceID, "the failing workspace must be identifiable from the error")

	// Next: fail invitations
	mock.ExpectExec(regexp.QuoteMeta(dropQuery)).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectBegin()
	mock.ExpectExec(`DELETE FROM user_workspaces WHERE workspace_id = \$1`).
		WithArgs(workspaceID).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`DELETE FROM workspace_invitations WHERE workspace_id = \$1`).
		WithArgs(workspaceID).
		WillReturnError(fmt.Errorf("inv error"))
	mock.ExpectRollback()
	err = repo.Delete(context.Background(), workspaceID)
	require.Error(t, err)
	assert.ErrorContains(t, err, "inv error")
	assert.ErrorContains(t, err, workspaceID)

	// Next: fail workspace delete exec
	mock.ExpectExec(regexp.QuoteMeta(dropQuery)).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectBegin()
	mock.ExpectExec(`DELETE FROM user_workspaces WHERE workspace_id = \$1`).
		WithArgs(workspaceID).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`DELETE FROM workspace_invitations WHERE workspace_id = \$1`).
		WithArgs(workspaceID).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`DELETE FROM workspaces WHERE id = \$1`).
		WithArgs(workspaceID).
		WillReturnError(fmt.Errorf("ws del error"))
	mock.ExpectRollback()
	err = repo.Delete(context.Background(), workspaceID)
	require.Error(t, err)
	assert.ErrorContains(t, err, "ws del error")
	assert.ErrorContains(t, err, workspaceID)

	// Next: fail the deletion of the workspace's tasks, after its row
	mock.ExpectExec(regexp.QuoteMeta(dropQuery)).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectBegin()
	mock.ExpectExec(`DELETE FROM user_workspaces WHERE workspace_id = \$1`).
		WithArgs(workspaceID).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`DELETE FROM workspace_invitations WHERE workspace_id = \$1`).
		WithArgs(workspaceID).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`DELETE FROM workspaces WHERE id = \$1`).
		WithArgs(workspaceID).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`DELETE FROM tasks WHERE workspace_id = \$1`).
		WithArgs(workspaceID).
		WillReturnError(fmt.Errorf("tasks del error"))
	mock.ExpectRollback()
	err = repo.Delete(context.Background(), workspaceID)
	require.Error(t, err)
	assert.ErrorContains(t, err, "tasks del error")
	assert.ErrorContains(t, err, workspaceID)

	// Without this, an un-issued Begin/Commit/Rollback would go unnoticed: the row
	// cleanup being transactional is exactly what these expectations encode.
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestWorkspaceRepository_WithWorkspaceTransaction(t *testing.T) {
	// system DB is not used in this test
	systemDB, _, cleanup := testutil.SetupMockDB(t)
	defer cleanup()

	connMgr := newMockConnectionManager(systemDB)
	repo := NewWorkspaceRepository(systemDB, &config.DatabaseConfig{Prefix: "notifuse"}, "secret-key", connMgr).(*workspaceRepository)
	workspaceID := "ws_tx"

	// Create a mock workspace DB and put it in the connection manager
	wsDB, wsMock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = wsDB.Close() }()
	connMgr.AddWorkspaceDB(workspaceID, wsDB)

	ctx := context.Background()

	// success: begin -> exec -> commit
	wsMock.ExpectBegin()
	wsMock.ExpectExec(`SELECT 1`).WillReturnResult(sqlmock.NewResult(0, 0))
	wsMock.ExpectCommit()

	err = repo.WithWorkspaceTransaction(ctx, workspaceID, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx, "SELECT 1")
		return e
	})
	require.NoError(t, err)

	// fn returns error -> rollback
	wsMock.ExpectBegin()
	wsMock.ExpectRollback()

	err = repo.WithWorkspaceTransaction(ctx, workspaceID, func(tx *sql.Tx) error {
		return fmt.Errorf("fn error")
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "fn error")

	// begin error
	wsMock.ExpectBegin().WillReturnError(fmt.Errorf("begin fail"))
	err = repo.WithWorkspaceTransaction(ctx, workspaceID, func(tx *sql.Tx) error { return nil })
	require.Error(t, err)
	assert.Contains(t, err.Error(), "begin")

	// commit error
	wsMock.ExpectBegin()
	wsMock.ExpectExec(`SELECT 1`).WillReturnResult(sqlmock.NewResult(0, 0))
	wsMock.ExpectCommit().WillReturnError(fmt.Errorf("commit fail"))
	err = repo.WithWorkspaceTransaction(ctx, workspaceID, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx, "SELECT 1")
		return e
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "commit")
}

func TestWorkspaceRepository_GetWorkspaceByCustomDomain(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	connManager := newMockConnectionManager(db)
	dbConfig := &config.DatabaseConfig{}
	secretKey := "test-secret-key-32-bytes-long!!"

	repo := NewWorkspaceRepository(db, dbConfig, secretKey, connManager)

	workspaceID := "ws-123"
	workspaceName := "Test Workspace"
	customDomain := "blog.example.com"
	customURL := "https://blog.example.com"

	t.Run("successful lookup with https URL", func(t *testing.T) {
		enc, err := crypto.EncryptString("mysecret", secretKey)
		require.NoError(t, err)

		settings := domain.WorkspaceSettings{
			Timezone:           "UTC",
			CustomEndpointURL:  &customURL,
			EncryptedSecretKey: enc,
		}
		settingsJSON, _ := json.Marshal(settings)

		integrations := []domain.Integration{}
		integrationsJSON, _ := json.Marshal(integrations)

		// Use a more flexible query matcher that accounts for whitespace
		expectedQuery := "SELECT id, name, settings, integrations, created_at, updated_at"

		rows := sqlmock.NewRows([]string{"id", "name", "settings", "integrations", "created_at", "updated_at"}).
			AddRow(workspaceID, workspaceName, settingsJSON, integrationsJSON, time.Now(), time.Now())

		mock.ExpectQuery(expectedQuery).
			WithArgs(customDomain).
			WillReturnRows(rows)

		workspace, err := repo.GetWorkspaceByCustomDomain(context.Background(), customDomain)

		assert.NoError(t, err)
		assert.NotNil(t, workspace)
		assert.Equal(t, workspaceID, workspace.ID)
		assert.Equal(t, workspaceName, workspace.Name)
		assert.NotNil(t, workspace.Settings.CustomEndpointURL)
		assert.Equal(t, customURL, *workspace.Settings.CustomEndpointURL)
	})

	t.Run("workspace not found", func(t *testing.T) {
		expectedQuery := "SELECT id, name, settings, integrations, created_at, updated_at"

		mock.ExpectQuery(expectedQuery).
			WithArgs("nonexistent.example.com").
			WillReturnError(sql.ErrNoRows)

		workspace, err := repo.GetWorkspaceByCustomDomain(context.Background(), "nonexistent.example.com")

		assert.NoError(t, err) // Should return nil, nil when not found
		assert.Nil(t, workspace)
	})

	t.Run("case insensitive matching", func(t *testing.T) {
		uppercaseDomain := "BLOG.EXAMPLE.COM"
		enc, err := crypto.EncryptString("mysecret", secretKey)
		require.NoError(t, err)

		settings := domain.WorkspaceSettings{
			Timezone:           "UTC",
			CustomEndpointURL:  &customURL,
			EncryptedSecretKey: enc,
		}
		settingsJSON, _ := json.Marshal(settings)
		integrationsJSON, _ := json.Marshal([]domain.Integration{})

		expectedQuery := "SELECT id, name, settings, integrations, created_at, updated_at"

		rows := sqlmock.NewRows([]string{"id", "name", "settings", "integrations", "created_at", "updated_at"}).
			AddRow(workspaceID, workspaceName, settingsJSON, integrationsJSON, time.Now(), time.Now())

		mock.ExpectQuery(expectedQuery).
			WithArgs(uppercaseDomain).
			WillReturnRows(rows)

		workspace, err := repo.GetWorkspaceByCustomDomain(context.Background(), uppercaseDomain)

		assert.NoError(t, err)
		assert.NotNil(t, workspace)
		assert.Equal(t, workspaceID, workspace.ID)
	})

	t.Run("database error", func(t *testing.T) {
		expectedQuery := "SELECT id, name, settings, integrations, created_at, updated_at"

		mock.ExpectQuery(expectedQuery).
			WithArgs(customDomain).
			WillReturnError(errors.New("database connection failed"))

		workspace, err := repo.GetWorkspaceByCustomDomain(context.Background(), customDomain)

		assert.Error(t, err)
		assert.Nil(t, workspace)
		assert.Contains(t, err.Error(), "failed to query workspace by custom domain")
	})
}

func TestWorkspaceRepository_GetSystemConnection(t *testing.T) {
	// Test workspaceRepository.GetSystemConnection - this was at 0% coverage
	db, _, cleanup := testutil.SetupMockDB(t)
	defer cleanup()

	dbConfig := &config.DatabaseConfig{
		Prefix: "notifuse",
	}

	connMgr := newMockConnectionManager(db)
	repo := NewWorkspaceRepository(db, dbConfig, "secret-key", connMgr)

	t.Run("Success - Returns system connection", func(t *testing.T) {
		systemDB, err := repo.GetSystemConnection(context.Background())
		require.NoError(t, err)
		assert.NotNil(t, systemDB)
		assert.Equal(t, db, systemDB)
	})
}

func TestWorkspaceRepository_SetBotProtection(t *testing.T) {
	db, mock, cleanup := testutil.SetupMockDB(t)
	defer cleanup()

	repo := NewWorkspaceRepository(db, &config.DatabaseConfig{Prefix: "notifuse"}, "secret-key", newMockConnectionManager(db))
	ctx := context.Background()

	t.Run("selects a Turnstile integration of the workspace in one statement", func(t *testing.T) {
		mock.ExpectExec(setBotProtectionSQL).
			WithArgs("ws1", "t1", sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(0, 1))

		written, err := repo.SetBotProtection(ctx, "ws1", "t1")
		require.NoError(t, err)
		assert.True(t, written)
	})

	t.Run("switches the protection off", func(t *testing.T) {
		mock.ExpectExec(setBotProtectionSQL).
			WithArgs("ws1", "", sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(0, 1))

		written, err := repo.SetBotProtection(ctx, "ws1", "")
		require.NoError(t, err)
		assert.True(t, written)
	})

	t.Run("an integration gone meanwhile writes nothing", func(t *testing.T) {
		mock.ExpectExec(setBotProtectionSQL).
			WithArgs("ws1", "gone", sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(workspaceExistsSQL).WithArgs("ws1").
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))

		written, err := repo.SetBotProtection(ctx, "ws1", "gone")
		require.NoError(t, err)
		assert.False(t, written)
	})

	t.Run("an unknown workspace is not found", func(t *testing.T) {
		mock.ExpectExec(setBotProtectionSQL).
			WithArgs("missing", "t1", sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(workspaceExistsSQL).WithArgs("missing").
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))

		_, err := repo.SetBotProtection(ctx, "missing", "t1")
		var notFound *domain.ErrWorkspaceNotFound
		require.ErrorAs(t, err, &notFound)
	})

	t.Run("a failed write is returned", func(t *testing.T) {
		mock.ExpectExec(setBotProtectionSQL).
			WithArgs("ws1", "t1", sqlmock.AnyArg()).
			WillReturnError(errors.New("connection reset"))

		_, err := repo.SetBotProtection(ctx, "ws1", "t1")
		require.Error(t, err)
	})

	require.NoError(t, mock.ExpectationsWereMet())
}

func TestWorkspaceRepository_SetMCPSettings(t *testing.T) {
	db, mock, cleanup := testutil.SetupMockDB(t)
	defer cleanup()

	repo := NewWorkspaceRepository(db, &config.DatabaseConfig{Prefix: "notifuse"}, "secret-key", newMockConnectionManager(db))

	t.Run("writes the switch alone", func(t *testing.T) {
		mock.ExpectExec(setMCPSettingsSQL).
			WithArgs("ws1", []byte(`{"disabled":true}`), sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(0, 1))

		require.NoError(t, repo.SetMCPSettings(context.Background(), "ws1", &domain.MCPSettings{Disabled: true}))
	})

	t.Run("an unknown workspace is not found", func(t *testing.T) {
		mock.ExpectExec(setMCPSettingsSQL).
			WithArgs("missing", []byte(`{"disabled":false}`), sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(0, 0))

		err := repo.SetMCPSettings(context.Background(), "missing", &domain.MCPSettings{})
		var notFound *domain.ErrWorkspaceNotFound
		require.ErrorAs(t, err, &notFound)
	})

	require.NoError(t, mock.ExpectationsWereMet())
}

func TestWorkspaceRepository_SetCompanyCustomFieldLabels(t *testing.T) {
	db, mock, cleanup := testutil.SetupMockDB(t)
	defer cleanup()
	repo := NewWorkspaceRepository(db, &config.DatabaseConfig{Prefix: "notifuse"}, "secret-key", newMockConnectionManager(db))
	ctx := context.Background()

	t.Run("writes the labels alone", func(t *testing.T) {
		mock.ExpectExec(setCompanyCustomFieldLabelsSQL).
			WithArgs("ws1", `{"custom_string_1":"Sector"}`, sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(0, 1))
		require.NoError(t, repo.SetCompanyCustomFieldLabels(ctx, "ws1", map[string]string{"custom_string_1": "Sector"}))
	})

	t.Run("an empty map removes the key", func(t *testing.T) {
		mock.ExpectExec(setCompanyCustomFieldLabelsSQL).
			WithArgs("ws1", nil, sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(0, 1))
		require.NoError(t, repo.SetCompanyCustomFieldLabels(ctx, "ws1", map[string]string{}))
	})

	t.Run("an unknown workspace is not found", func(t *testing.T) {
		mock.ExpectExec(setCompanyCustomFieldLabelsSQL).
			WithArgs("missing", nil, sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(0, 0))
		err := repo.SetCompanyCustomFieldLabels(ctx, "missing", nil)
		var notFound *domain.ErrWorkspaceNotFound
		require.ErrorAs(t, err, &notFound)
	})

	t.Run("a database error is returned", func(t *testing.T) {
		mock.ExpectExec(setCompanyCustomFieldLabelsSQL).
			WithArgs("ws1", nil, sqlmock.AnyArg()).
			WillReturnError(fmt.Errorf("boom"))
		require.EqualError(t, repo.SetCompanyCustomFieldLabels(ctx, "ws1", nil), "boom")
	})

	require.NoError(t, mock.ExpectationsWereMet())
}
