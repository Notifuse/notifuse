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
	"github.com/Notifuse/notifuse/internal/repository/testutil"
	"github.com/Notifuse/notifuse/pkg/notifuse_mjml"
	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// MockWorkspaceRepository is a mock implementation of WorkspaceRepository
type MockWorkspaceRepository struct {
	mock.Mock
}

// --- Interface Methods ---

func (m *MockWorkspaceRepository) GetConnection(ctx context.Context, workspaceID string) (*sql.DB, error) {
	args := m.Called(ctx, workspaceID)
	db, _ := args.Get(0).(*sql.DB)
	return db, args.Error(1)
}

func (m *MockWorkspaceRepository) GetSystemConnection(ctx context.Context) (*sql.DB, error) {
	args := m.Called(ctx)
	db, _ := args.Get(0).(*sql.DB)
	return db, args.Error(1)
}

func (m *MockWorkspaceRepository) Create(ctx context.Context, workspace *domain.Workspace) error {
	args := m.Called(ctx, workspace)
	return args.Error(0)
}

func (m *MockWorkspaceRepository) SetMCPSettings(ctx context.Context, workspaceID string, settings *domain.MCPSettings) error {
	args := m.Called(ctx, workspaceID, settings)
	return args.Error(0)
}

func (m *MockWorkspaceRepository) SetDataRetentionSettings(ctx context.Context, workspaceID string, expectedRevision int, settings *domain.DataRetentionSettings) (bool, error) {
	args := m.Called(ctx, workspaceID, expectedRevision, settings)
	return args.Bool(0), args.Error(1)
}

func (m *MockWorkspaceRepository) SetBotProtection(ctx context.Context, workspaceID, integrationID string) (bool, error) {
	args := m.Called(ctx, workspaceID, integrationID)
	return args.Bool(0), args.Error(1)
}

func (m *MockWorkspaceRepository) SetCompanyCustomFieldLabels(ctx context.Context, workspaceID string, labels map[string]string) error {
	args := m.Called(ctx, workspaceID, labels)
	return args.Error(0)
}

func (m *MockWorkspaceRepository) GetByID(ctx context.Context, id string) (*domain.Workspace, error) {
	args := m.Called(ctx, id)
	ws, _ := args.Get(0).(*domain.Workspace)
	return ws, args.Error(1)
}

func (m *MockWorkspaceRepository) List(ctx context.Context) ([]*domain.Workspace, error) {
	args := m.Called(ctx)
	wss, _ := args.Get(0).([]*domain.Workspace)
	return wss, args.Error(1)
}

func (m *MockWorkspaceRepository) GetWorkspaceByCustomDomain(ctx context.Context, hostname string) (*domain.Workspace, error) {
	args := m.Called(ctx, hostname)
	ws, _ := args.Get(0).(*domain.Workspace)
	return ws, args.Error(1)
}

func (m *MockWorkspaceRepository) ListCustomEndpoints(ctx context.Context) (map[string]string, error) {
	args := m.Called(ctx)
	endpoints, _ := args.Get(0).(map[string]string)
	return endpoints, args.Error(1)
}

func (m *MockWorkspaceRepository) PatchIntegrationSESSettings(ctx context.Context, workspaceID string, integrationID string, patch map[string]interface{}) error {
	args := m.Called(ctx, workspaceID, integrationID, patch)
	return args.Error(0)
}

func (m *MockWorkspaceRepository) UpdateDKIMKeys(ctx context.Context, workspaceID string, mutate domain.DKIMKeysMutator) ([]domain.DKIMKey, error) {
	args := m.Called(ctx, workspaceID, mutate)
	keys, _ := args.Get(0).([]domain.DKIMKey)
	return keys, args.Error(1)
}

func (m *MockWorkspaceRepository) GetWorkspaceDKIMKeys(ctx context.Context, workspaceID string) ([]domain.DKIMKey, error) {
	args := m.Called(ctx, workspaceID)
	keys, _ := args.Get(0).([]domain.DKIMKey)
	return keys, args.Error(1)
}

func (m *MockWorkspaceRepository) ListWorkspacesDKIMMetadata(ctx context.Context) ([]domain.WorkspaceDKIMMetadata, error) {
	args := m.Called(ctx)
	result, _ := args.Get(0).([]domain.WorkspaceDKIMMetadata)
	return result, args.Error(1)
}

func (m *MockWorkspaceRepository) Change(ctx context.Context, id string, change func(*domain.Workspace) error) (*domain.Workspace, error) {
	args := m.Called(ctx, id, change)
	workspace, _ := args.Get(0).(*domain.Workspace)
	return workspace, args.Error(1)
}

func (m *MockWorkspaceRepository) Update(ctx context.Context, workspace *domain.Workspace) error {
	args := m.Called(ctx, workspace)
	return args.Error(0)
}

func (m *MockWorkspaceRepository) Delete(ctx context.Context, id string) error {
	args := m.Called(ctx, id)
	return args.Error(0)
}

func (m *MockWorkspaceRepository) AddUserToWorkspace(ctx context.Context, userWorkspace *domain.UserWorkspace) error {
	args := m.Called(ctx, userWorkspace)
	return args.Error(0)
}

func (m *MockWorkspaceRepository) RemoveUserFromWorkspace(ctx context.Context, userID string, workspaceID string) error {
	args := m.Called(ctx, userID, workspaceID)
	return args.Error(0)
}

func (m *MockWorkspaceRepository) GetUserWorkspaces(ctx context.Context, userID string) ([]*domain.UserWorkspace, error) {
	args := m.Called(ctx, userID)
	uws, _ := args.Get(0).([]*domain.UserWorkspace)
	return uws, args.Error(1)
}

func (m *MockWorkspaceRepository) GetWorkspaceUsersWithEmail(ctx context.Context, workspaceID string) ([]*domain.UserWorkspaceWithEmail, error) {
	args := m.Called(ctx, workspaceID)
	uwse, _ := args.Get(0).([]*domain.UserWorkspaceWithEmail)
	return uwse, args.Error(1)
}

func (m *MockWorkspaceRepository) GetUserWorkspace(ctx context.Context, userID string, workspaceID string) (*domain.UserWorkspace, error) {
	args := m.Called(ctx, userID, workspaceID)
	uw, _ := args.Get(0).(*domain.UserWorkspace)
	return uw, args.Error(1)
}

func (m *MockWorkspaceRepository) CreateInvitation(ctx context.Context, invitation *domain.WorkspaceInvitation) error {
	args := m.Called(ctx, invitation)
	return args.Error(0)
}

func (m *MockWorkspaceRepository) GetInvitationByID(ctx context.Context, id string) (*domain.WorkspaceInvitation, error) {
	args := m.Called(ctx, id)
	inv, _ := args.Get(0).(*domain.WorkspaceInvitation)
	return inv, args.Error(1)
}

func (m *MockWorkspaceRepository) GetInvitationByEmail(ctx context.Context, workspaceID, email string) (*domain.WorkspaceInvitation, error) {
	args := m.Called(ctx, workspaceID, email)
	inv, _ := args.Get(0).(*domain.WorkspaceInvitation)
	return inv, args.Error(1)
}

func (m *MockWorkspaceRepository) DeleteInvitation(ctx context.Context, id string) error {
	args := m.Called(ctx, id)
	return args.Error(0)
}

func (m *MockWorkspaceRepository) GetWorkspaceInvitations(ctx context.Context, workspaceID string) ([]*domain.WorkspaceInvitation, error) {
	args := m.Called(ctx, workspaceID)
	invitations, _ := args.Get(0).([]*domain.WorkspaceInvitation)
	return invitations, args.Error(1)
}

func (m *MockWorkspaceRepository) IsUserWorkspaceMember(ctx context.Context, userID, workspaceID string) (bool, error) {
	args := m.Called(ctx, userID, workspaceID)
	return args.Bool(0), args.Error(1)
}

func (m *MockWorkspaceRepository) CountWorkspaceMembersAndInvitations(ctx context.Context, workspaceID, excludeEmail string) (int, error) {
	args := m.Called(ctx, workspaceID, excludeEmail)
	return args.Int(0), args.Error(1)
}

func (m *MockWorkspaceRepository) DeleteInvitationByEmail(ctx context.Context, workspaceID, email string) error {
	args := m.Called(ctx, workspaceID, email)
	return args.Error(0)
}

func (m *MockWorkspaceRepository) ListPendingInvitationsForEmail(ctx context.Context, email string) ([]*domain.PendingInvitation, error) {
	args := m.Called(ctx, email)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).([]*domain.PendingInvitation), args.Error(1)
}

func (m *MockWorkspaceRepository) CountWorkspaces(ctx context.Context) (int, error) {
	args := m.Called(ctx)
	return args.Int(0), args.Error(1)
}

func (m *MockWorkspaceRepository) UpdateUserWorkspacePermissions(ctx context.Context, userWorkspace *domain.UserWorkspace) error {
	args := m.Called(ctx, userWorkspace)
	return args.Error(0)
}

// Not in interface, but used by template repository
func (m *MockWorkspaceRepository) GetAllConnections(ctx context.Context) (map[string]*sql.DB, error) {
	// Not needed for template repository tests
	return nil, nil
}

func (m *MockWorkspaceRepository) AddConnection(ctx context.Context, workspaceID string, db *sql.DB) error {
	// Not needed for template repository tests
	return nil
}

func (m *MockWorkspaceRepository) RemoveConnection(ctx context.Context, workspaceID string) error {
	// Not needed for template repository tests
	return nil
}

func (m *MockWorkspaceRepository) CloseAllConnections() {
	// Not needed for template repository tests
}

// WithWorkspaceTransaction executes a function within a transaction on the workspace database
func (m *MockWorkspaceRepository) WithWorkspaceTransaction(ctx context.Context, workspaceID string, fn func(*sql.Tx) error) error {
	args := m.Called(ctx, workspaceID, fn)
	return args.Error(0)
}

// Helper function to create a simple text block for testing
func createTestTextBlock(id, textContent string) notifuse_mjml.EmailBlock {
	content := textContent
	base := notifuse_mjml.NewBaseBlock(id, notifuse_mjml.MJMLComponentMjText)
	base.Content = &content
	return &notifuse_mjml.MJTextBlock{BaseBlock: base}
}

// Helper function to create a valid MJML tree structure for testing
func createValidTestTree() notifuse_mjml.EmailBlock {
	textBlock := createTestTextBlock("txt1", "Test content")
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
	rootBase.Attributes["version"] = "4.0.0"
	rootBase.Children = []notifuse_mjml.EmailBlock{bodyBlock}
	return &notifuse_mjml.MJMLBlock{BaseBlock: rootBase}
}

// Helper function to create a valid template for testing
func createTestTemplate() *domain.Template {
	now := time.Now().UTC().Truncate(time.Microsecond) // Truncate for DB precision
	integrationID := "integration-456"
	return &domain.Template{
		ID:            "template-id-1",
		Name:          "Test Template",
		Version:       1,
		Channel:       "email", // Use string "email"
		IntegrationID: &integrationID,
		Email: &domain.EmailTemplate{
			SenderID:         uuid.New().String(),
			Subject:          "Test Email",
			CompiledPreview:  "<html><body>Test</body></html>",
			VisualEditorTree: createValidTestTree(), // Use valid MJML structure
		},
		Category:  "Test Category",
		TestData:  domain.MapOfAny{"name": "Test User"},
		Settings:  domain.MapOfAny{"priority": "high"},
		CreatedAt: now,
		UpdatedAt: now,
	}
}

// Helper function to marshal data, failing the test on error
func mustMarshal(t *testing.T, v interface{}) []byte {
	data, err := json.Marshal(v)
	require.NoError(t, err)
	return data
}

// A unique violation on templates_pkey (id, version) must reach the handler as a typed
// error, not as text. PostgreSQL renders the message in the server's lc_messages locale,
// so the substring match this replaced silently stopped working on a non-English server
// and a taken template id surfaced as a 500 instead of a 400 naming the id.
func TestTemplateRepository_CreateTemplate_UniqueViolation(t *testing.T) {
	insert := regexp.QuoteMeta(`INSERT INTO templates`)

	newRepo := func(t *testing.T) (domain.TemplateRepository, sqlmock.Sqlmock, *MockWorkspaceRepository, func()) {
		t.Helper()
		db, mockSQL, cleanup := testutil.SetupMockDB(t)
		mockWorkspaceRepo := new(MockWorkspaceRepository)
		mockWorkspaceRepo.On("GetConnection", mock.Anything, "ws-1").Return(db, nil)
		return NewTemplateRepository(mockWorkspaceRepo), mockSQL, mockWorkspaceRepo, cleanup
	}

	t.Run("unique violation maps to ErrTemplateExists", func(t *testing.T) {
		repo, mockSQL, _, cleanup := newRepo(t)
		defer cleanup()
		mockSQL.ExpectExec(insert).WillReturnError(&pq.Error{
			Code:       "23505",
			Constraint: "templates_pkey",
			Message:    `duplicate key value violates unique constraint "templates_pkey"`,
		})

		err := repo.CreateTemplate(context.Background(), "ws-1", createTestTemplate())
		var exists *domain.ErrTemplateExists
		assert.True(t, errors.As(err, &exists), "expected *ErrTemplateExists, got %v", err)
	})

	// Verbatim what PostgreSQL 17 emits with lc_messages=fr_FR. This is the case the old
	// strings.Contains check could never match.
	t.Run("localized unique violation still maps to ErrTemplateExists", func(t *testing.T) {
		repo, mockSQL, _, cleanup := newRepo(t)
		defer cleanup()
		mockSQL.ExpectExec(insert).WillReturnError(&pq.Error{
			Code:       "23505",
			Constraint: "templates_pkey",
			Message:    "la valeur d'une cl\u00e9 dupliqu\u00e9e rompt la contrainte unique \u00ab templates_pkey \u00bb",
		})

		err := repo.CreateTemplate(context.Background(), "ws-1", createTestTemplate())
		var exists *domain.ErrTemplateExists
		assert.True(t, errors.As(err, &exists), "expected *ErrTemplateExists, got %v", err)
	})

	// A soft-deleted template keeps every version, so its id stays taken. The follow-up
	// lookup is what lets the handler say so instead of a bare "already exists".
	deletedLookup := regexp.QuoteMeta(`SELECT deleted_at IS NOT NULL FROM templates WHERE id = $1 ORDER BY version DESC LIMIT 1`)

	t.Run("id of a deleted template sets Deleted", func(t *testing.T) {
		repo, mockSQL, _, cleanup := newRepo(t)
		defer cleanup()
		tpl := createTestTemplate()
		mockSQL.ExpectExec(insert).WillReturnError(&pq.Error{Code: "23505", Constraint: "templates_pkey"})
		mockSQL.ExpectQuery(deletedLookup).WithArgs(tpl.ID).
			WillReturnRows(sqlmock.NewRows([]string{"deleted"}).AddRow(true))

		err := repo.CreateTemplate(context.Background(), "ws-1", tpl)
		var exists *domain.ErrTemplateExists
		require.True(t, errors.As(err, &exists), "expected *ErrTemplateExists, got %v", err)
		assert.True(t, exists.Deleted)
		require.NoError(t, mockSQL.ExpectationsWereMet())
	})

	t.Run("id of a live template leaves Deleted false", func(t *testing.T) {
		repo, mockSQL, _, cleanup := newRepo(t)
		defer cleanup()
		tpl := createTestTemplate()
		mockSQL.ExpectExec(insert).WillReturnError(&pq.Error{Code: "23505", Constraint: "templates_pkey"})
		mockSQL.ExpectQuery(deletedLookup).WithArgs(tpl.ID).
			WillReturnRows(sqlmock.NewRows([]string{"deleted"}).AddRow(false))

		err := repo.CreateTemplate(context.Background(), "ws-1", tpl)
		var exists *domain.ErrTemplateExists
		require.True(t, errors.As(err, &exists), "expected *ErrTemplateExists, got %v", err)
		assert.False(t, exists.Deleted)
		require.NoError(t, mockSQL.ExpectationsWereMet())
	})

	// The lookup only refines the message: when it fails, the caller must still learn the
	// id is taken, not get a 500 for a create that failed for an ordinary reason.
	t.Run("failed lookup still reports a taken id", func(t *testing.T) {
		repo, mockSQL, _, cleanup := newRepo(t)
		defer cleanup()
		tpl := createTestTemplate()
		mockSQL.ExpectExec(insert).WillReturnError(&pq.Error{Code: "23505", Constraint: "templates_pkey"})
		mockSQL.ExpectQuery(deletedLookup).WithArgs(tpl.ID).WillReturnError(fmt.Errorf("connection reset"))

		err := repo.CreateTemplate(context.Background(), "ws-1", tpl)
		var exists *domain.ErrTemplateExists
		require.True(t, errors.As(err, &exists), "expected *ErrTemplateExists, got %v", err)
		assert.False(t, exists.Deleted)
		require.NoError(t, mockSQL.ExpectationsWereMet())
	})

	// The fall-through: an outage must stay an outage. Reporting it as a taken id would
	// tell the author to rename a template when the database was merely unreachable.
	t.Run("non-unique-violation error is not reported as a taken id", func(t *testing.T) {
		repo, mockSQL, _, cleanup := newRepo(t)
		defer cleanup()
		mockSQL.ExpectExec(insert).WillReturnError(&pq.Error{Code: "53300", Message: "sorry, too many clients already"})

		err := repo.CreateTemplate(context.Background(), "ws-1", createTestTemplate())
		require.Error(t, err)
		var exists *domain.ErrTemplateExists
		assert.False(t, errors.As(err, &exists), "an outage must not be reported as a taken template id")
		assert.Contains(t, err.Error(), "failed to create template")
	})
}

func TestTemplateRepository_CreateTemplate(t *testing.T) {
	db, mockSQL, cleanup := testutil.SetupMockDB(t)
	defer cleanup()

	mockWorkspaceRepo := new(MockWorkspaceRepository)
	repo := NewTemplateRepository(mockWorkspaceRepo)

	ctx := context.Background()
	workspaceID := "ws-1"
	template := createTestTemplate()
	template.Version = 0 // Will be set by repo

	// Mock GetConnection
	mockWorkspaceRepo.On("GetConnection", ctx, workspaceID).Return(db, nil)

	// Expect Insert Query
	mockSQL.ExpectExec(regexp.QuoteMeta(`
		INSERT INTO templates (
			id, name, version, channel, email, web, category, template_macro_id, integration_id,
			test_data, settings, translations,
			created_at, updated_at
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
	`)).WithArgs(
		template.ID, template.Name, 1, template.Channel, template.Email, template.Web, template.Category,
		nil, template.IntegrationID, template.TestData, template.Settings, sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), // translations, created_at, updated_at
	).WillReturnResult(sqlmock.NewResult(1, 1))

	err := repo.CreateTemplate(ctx, workspaceID, template)
	require.NoError(t, err)
	assert.Equal(t, int64(1), template.Version) // Should be set to 1
	assert.NotZero(t, template.CreatedAt)
	assert.NotZero(t, template.UpdatedAt)
	assert.Equal(t, template.CreatedAt, template.UpdatedAt) // Should be set to the same time initially

	// Assert that expectations were met
	mockWorkspaceRepo.AssertExpectations(t)
	require.NoError(t, mockSQL.ExpectationsWereMet())

	// Test GetConnection error
	mockWorkspaceRepo.ExpectedCalls = nil // Clear previous expectations
	mockWorkspaceRepo.On("GetConnection", ctx, workspaceID).Return(nil, fmt.Errorf("connection error"))
	err = repo.CreateTemplate(ctx, workspaceID, template)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to get workspace connection")
	mockWorkspaceRepo.AssertExpectations(t)

	// Test DB error
	_ = mockSQL.ExpectationsWereMet() // Clear previous expectations
	mockWorkspaceRepo.ExpectedCalls = nil
	mockWorkspaceRepo.On("GetConnection", ctx, workspaceID).Return(db, nil)
	mockSQL.ExpectExec(regexp.QuoteMeta(`INSERT INTO templates`)).
		WithArgs(
			template.ID, template.Name, 1, template.Channel, template.Email, template.Web, template.Category,
			nil, template.IntegrationID, template.TestData, template.Settings, sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(),
		).WillReturnError(fmt.Errorf("db insert error"))

	err = repo.CreateTemplate(ctx, workspaceID, template)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to create template")
	assert.Contains(t, err.Error(), "db insert error")
	mockWorkspaceRepo.AssertExpectations(t)
	require.NoError(t, mockSQL.ExpectationsWereMet())

}

func TestTemplateRepository_GetTemplateByID(t *testing.T) {
	db, mockSQL, cleanup := testutil.SetupMockDB(t)
	defer cleanup()

	mockWorkspaceRepo := new(MockWorkspaceRepository)
	repo := NewTemplateRepository(mockWorkspaceRepo)

	ctx := context.Background()
	workspaceID := "ws-1"
	template := createTestTemplate()

	// Fix: Marshal and unmarshal the expected template to ensure it has the same
	// default attributes as the actual result from the database
	templateJSON, err := json.Marshal(template.Email)
	require.NoError(t, err)
	var normalizedEmail domain.EmailTemplate
	err = json.Unmarshal(templateJSON, &normalizedEmail)
	require.NoError(t, err)
	template.Email = &normalizedEmail

	templateID := template.ID
	version := template.Version

	columns := []string{"id", "name", "version", "channel", "email", "web", "category", "template_macro_id", "integration_id", "test_data", "settings", "translations", "created_at", "updated_at", "deleted_at"}

	// === Test Case 1: Get Latest Version (version = 0) ===
	mockWorkspaceRepo.On("GetConnection", ctx, workspaceID).Return(db, nil).Once()
	rowsLatest := sqlmock.NewRows(columns).
		AddRow(templateID, template.Name, version, template.Channel, template.Email, template.Web, template.Category, nil, template.IntegrationID, template.TestData, template.Settings, nil, template.CreatedAt, template.UpdatedAt, nil)
	mockSQL.ExpectQuery(regexp.QuoteMeta(`
			SELECT
				id, name, version, channel, email, web, category, template_macro_id, integration_id,
				test_data, settings, translations,
				created_at, updated_at, deleted_at
			FROM templates
			WHERE id = $1
			ORDER BY version DESC
			LIMIT 1
		`)).WithArgs(templateID).WillReturnRows(rowsLatest)

	result, err := repo.GetTemplateByID(ctx, workspaceID, templateID, 0) // version 0 means latest
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, template.ID, result.ID)
	assert.Equal(t, template.Name, result.Name)
	assert.Equal(t, template.Version, result.Version)
	assert.Equal(t, template.Channel, result.Channel)
	assert.Equal(t, template.Category, result.Category)
	assert.EqualValues(t, template.Email, result.Email)
	assert.EqualValues(t, template.TestData, result.TestData)
	assert.EqualValues(t, template.Settings, result.Settings)
	assert.Equal(t, template.CreatedAt.Unix(), result.CreatedAt.Unix())
	assert.Equal(t, template.UpdatedAt.Unix(), result.UpdatedAt.Unix())
	assert.Nil(t, result.DeletedAt, "a live template has no deleted_at")
	mockWorkspaceRepo.AssertExpectations(t)
	require.NoError(t, mockSQL.ExpectationsWereMet())

	// === Test Case 2: Get Specific Version ===
	mockWorkspaceRepo.On("GetConnection", ctx, workspaceID).Return(db, nil).Once()
	rowsSpecific := sqlmock.NewRows(columns).
		AddRow(templateID, template.Name, version, template.Channel, template.Email, template.Web, template.Category, nil, template.IntegrationID, template.TestData, template.Settings, nil, template.CreatedAt, template.UpdatedAt, nil)
	mockSQL.ExpectQuery(regexp.QuoteMeta(`
			SELECT
				id, name, version, channel, email, web, category, template_macro_id, integration_id,
				test_data, settings, translations,
				created_at, updated_at, deleted_at
			FROM templates
			WHERE id = $1 AND version = $2
		`)).WithArgs(templateID, version).WillReturnRows(rowsSpecific)

	result, err = repo.GetTemplateByID(ctx, workspaceID, templateID, version)
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, template.ID, result.ID)
	// ... other assertions same as above ...
	mockWorkspaceRepo.AssertExpectations(t)
	require.NoError(t, mockSQL.ExpectationsWereMet())

	// === Test Case 3: Template Not Found ===
	mockWorkspaceRepo.On("GetConnection", ctx, workspaceID).Return(db, nil).Once()
	mockSQL.ExpectQuery(regexp.QuoteMeta(`SELECT id, name, version`)). // Simplified regex
										WithArgs("not-found-id").
										WillReturnError(sql.ErrNoRows)

	result, err = repo.GetTemplateByID(ctx, workspaceID, "not-found-id", 0)
	require.Error(t, err)
	assert.Nil(t, result)
	var notFoundErr *domain.ErrTemplateNotFound
	require.ErrorAs(t, err, &notFoundErr)
	mockWorkspaceRepo.AssertExpectations(t)
	require.NoError(t, mockSQL.ExpectationsWereMet())

	// === Test Case 4: DB Error ===
	mockWorkspaceRepo.On("GetConnection", ctx, workspaceID).Return(db, nil).Once()
	mockSQL.ExpectQuery(regexp.QuoteMeta(`SELECT id, name, version`)). // Simplified regex
										WithArgs(templateID).
										WillReturnError(fmt.Errorf("db query error"))

	result, err = repo.GetTemplateByID(ctx, workspaceID, templateID, 0)
	require.Error(t, err)
	assert.Nil(t, result)
	assert.NotErrorIs(t, err, sql.ErrNoRows)
	assert.Contains(t, err.Error(), "failed to get template")
	assert.Contains(t, err.Error(), "db query error")
	mockWorkspaceRepo.AssertExpectations(t)
	require.NoError(t, mockSQL.ExpectationsWereMet())

	// === Test Case 5: GetConnection Error ===
	mockWorkspaceRepo.On("GetConnection", ctx, workspaceID).Return(nil, fmt.Errorf("connection error")).Once()
	result, err = repo.GetTemplateByID(ctx, workspaceID, templateID, 0)
	require.Error(t, err)
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "failed to get workspace connection")
	mockWorkspaceRepo.AssertExpectations(t)

	// === Test Case 6: JSON Unmarshal Error (Simulated by invalid JSON) ===
	mockWorkspaceRepo.On("GetConnection", ctx, workspaceID).Return(db, nil).Once()
	rowsInvalidJSON := sqlmock.NewRows(columns).
		AddRow(templateID, template.Name, version, template.Channel, nil, nil, template.Category, nil, nil, template.TestData, template.Settings, nil, template.CreatedAt, template.UpdatedAt, nil).
		RowError(0, fmt.Errorf("scan error"))
	mockSQL.ExpectQuery(regexp.QuoteMeta(`SELECT id, name, version, channel, email, web, category`)).WithArgs(templateID, version).WillReturnRows(rowsInvalidJSON)

	result, err = repo.GetTemplateByID(ctx, workspaceID, templateID, version)
	require.Error(t, err)
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "failed to get template")
	mockWorkspaceRepo.AssertExpectations(t)
	require.NoError(t, mockSQL.ExpectationsWereMet())
}

// GetTemplateByID still returns soft-deleted templates (sent messages render from them),
// so it must report that they are deleted: the service refuses to update them on it.
func TestTemplateRepository_GetTemplateByID_DeletedAt(t *testing.T) {
	columns := []string{"id", "name", "version", "channel", "email", "web", "category", "template_macro_id", "integration_id", "test_data", "settings", "translations", "created_at", "updated_at", "deleted_at"}
	deletedAt := time.Date(2026, 9, 27, 13, 0, 0, 0, time.UTC)

	for _, tc := range []struct {
		name    string
		version int64
		query   string
	}{
		{name: "latest version", version: 0, query: `WHERE id = $1 ORDER BY version DESC LIMIT 1`},
		{name: "specific version", version: 1, query: `WHERE id = $1 AND version = $2`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, mockSQL, cleanup := testutil.SetupMockDB(t)
			defer cleanup()
			mockWorkspaceRepo := new(MockWorkspaceRepository)
			mockWorkspaceRepo.On("GetConnection", mock.Anything, "ws-1").Return(db, nil)
			repo := NewTemplateRepository(mockWorkspaceRepo)

			tpl := createTestTemplate()
			args := []driver.Value{tpl.ID}
			if tc.version > 0 {
				args = append(args, tc.version)
			}
			mockSQL.ExpectQuery(`created_at,\s+updated_at,\s+deleted_at\s+FROM templates\s+` + regexp.QuoteMeta(tc.query)).
				WithArgs(args...).
				WillReturnRows(sqlmock.NewRows(columns).
					AddRow(tpl.ID, tpl.Name, 1, tpl.Channel, tpl.Email, tpl.Web, tpl.Category, nil, nil, tpl.TestData, tpl.Settings, nil, tpl.CreatedAt, tpl.UpdatedAt, deletedAt))

			result, err := repo.GetTemplateByID(context.Background(), "ws-1", tpl.ID, tc.version)
			require.NoError(t, err)
			require.NotNil(t, result.DeletedAt)
			assert.True(t, deletedAt.Equal(*result.DeletedAt))
			require.NoError(t, mockSQL.ExpectationsWereMet())
		})
	}
}

func TestTemplateRepository_GetTemplateLatestVersion(t *testing.T) {
	db, mockSQL, cleanup := testutil.SetupMockDB(t)
	defer cleanup()

	mockWorkspaceRepo := new(MockWorkspaceRepository)
	repo := NewTemplateRepository(mockWorkspaceRepo)

	ctx := context.Background()
	workspaceID := "ws-1"
	templateID := "template-id-1"
	latestVersion := int64(5)

	// === Test Case 1: Success ===
	mockWorkspaceRepo.On("GetConnection", ctx, workspaceID).Return(db, nil).Once()
	rows := sqlmock.NewRows([]string{"max_version"}).AddRow(latestVersion)
	mockSQL.ExpectQuery(regexp.QuoteMeta(`SELECT MAX(version) FROM templates WHERE id = $1`)).
		WithArgs(templateID).
		WillReturnRows(rows)

	version, err := repo.GetTemplateLatestVersion(ctx, workspaceID, templateID)
	require.NoError(t, err)
	assert.Equal(t, latestVersion, version)
	mockWorkspaceRepo.AssertExpectations(t)
	require.NoError(t, mockSQL.ExpectationsWereMet())

	// === Test Case 2: Template Not Found (ErrNoRows) ===
	mockWorkspaceRepo.On("GetConnection", ctx, workspaceID).Return(db, nil).Once()
	mockSQL.ExpectQuery(regexp.QuoteMeta(`SELECT MAX(version)`)).
		WithArgs("not-found-id").
		WillReturnError(sql.ErrNoRows) // Simulate not found by returning ErrNoRows

	version, err = repo.GetTemplateLatestVersion(ctx, workspaceID, "not-found-id")
	require.Error(t, err)
	assert.Zero(t, version)
	var notFoundErr *domain.ErrTemplateNotFound
	require.ErrorAs(t, err, &notFoundErr)
	mockWorkspaceRepo.AssertExpectations(t)
	require.NoError(t, mockSQL.ExpectationsWereMet())

	// === Test Case 3: DB Error ===
	mockWorkspaceRepo.On("GetConnection", ctx, workspaceID).Return(db, nil).Once()
	mockSQL.ExpectQuery(regexp.QuoteMeta(`SELECT MAX(version)`)).
		WithArgs(templateID).
		WillReturnError(fmt.Errorf("db query error"))

	version, err = repo.GetTemplateLatestVersion(ctx, workspaceID, templateID)
	require.Error(t, err)
	assert.Zero(t, version)
	assert.NotErrorIs(t, err, sql.ErrNoRows)
	assert.Contains(t, err.Error(), "failed to get template latest version")
	assert.Contains(t, err.Error(), "db query error")
	mockWorkspaceRepo.AssertExpectations(t)
	require.NoError(t, mockSQL.ExpectationsWereMet())

	// === Test Case 4: GetConnection Error ===
	mockWorkspaceRepo.On("GetConnection", ctx, workspaceID).Return(nil, fmt.Errorf("connection error")).Once()
	version, err = repo.GetTemplateLatestVersion(ctx, workspaceID, templateID)
	require.Error(t, err)
	assert.Zero(t, version)
	assert.Contains(t, err.Error(), "failed to get workspace connection")
	mockWorkspaceRepo.AssertExpectations(t)
}

func TestTemplateRepository_GetTemplates(t *testing.T) {
	db, mockSQL, cleanup := testutil.SetupMockDB(t)
	defer cleanup()

	mockWorkspaceRepo := new(MockWorkspaceRepository)
	repo := NewTemplateRepository(mockWorkspaceRepo)

	ctx := context.Background()
	workspaceID := "ws-1"

	tmpl1 := createTestTemplate()
	tmpl1.ID = "tmpl-1"
	tmpl1.Version = 2 // Latest version for tmpl-1
	tmpl1.UpdatedAt = time.Now().UTC().Add(-1 * time.Hour)

	tmpl2 := createTestTemplate()
	tmpl2.ID = "tmpl-2"
	tmpl2.Version = 1 // Latest version for tmpl-2
	tmpl2.UpdatedAt = time.Now().UTC()

	columns := []string{"id", "name", "version", "channel", "email", "web", "category", "template_macro_id", "integration_id", "test_data", "settings", "translations", "created_at", "updated_at", "deleted_at"}

	// === Test Case 1: Success - No Category Filter ===
	t.Run("Success - No Category Filter", func(t *testing.T) {
		mockWorkspaceRepo.On("GetConnection", ctx, workspaceID).Return(db, nil).Once()
		rows := sqlmock.NewRows(columns).
			AddRow(tmpl2.ID, tmpl2.Name, tmpl2.Version, tmpl2.Channel, tmpl2.Email, tmpl2.Web, tmpl2.Category, nil, tmpl2.IntegrationID, tmpl2.TestData, tmpl2.Settings, nil, tmpl2.CreatedAt, tmpl2.UpdatedAt, nil). // tmpl2 is newer
			AddRow(tmpl1.ID, tmpl1.Name, tmpl1.Version, tmpl1.Channel, tmpl1.Email, tmpl1.Web, tmpl1.Category, nil, tmpl1.IntegrationID, tmpl1.TestData, tmpl1.Settings, nil, tmpl1.CreatedAt, tmpl1.UpdatedAt, nil)

		// Expect squirrel generated query
		expectedQuery := `
			WITH latest_versions AS (
				SELECT id, MAX(version) as max_version
				FROM templates
				GROUP BY id
			)
			SELECT t.id, t.name, t.version, t.channel, t.email, t.web, t.category, t.template_macro_id, t.integration_id, t.test_data, t.settings, t.translations, t.created_at, t.updated_at, t.deleted_at
			FROM templates t JOIN latest_versions lv ON t.id = lv.id AND t.version = lv.max_version
			WHERE t.deleted_at IS NULL
			ORDER BY t.updated_at DESC
		`
		mockSQL.ExpectQuery(regexp.QuoteMeta(expectedQuery)).WillReturnRows(rows)

		templates, err := repo.GetTemplates(ctx, workspaceID, "", "") // Pass empty category and channel
		require.NoError(t, err)
		require.Len(t, templates, 2)

		// Check order (tmpl2 first due to updated_at DESC)
		assert.Equal(t, tmpl2.ID, templates[0].ID)
		assert.Equal(t, tmpl1.ID, templates[1].ID)

		mockWorkspaceRepo.AssertExpectations(t)
		require.NoError(t, mockSQL.ExpectationsWereMet())
	})

	// === Test Case 2: Success - With Category Filter ===
	t.Run("Success - With Category Filter", func(t *testing.T) {
		filterCategory := "Test Category" // Use the category from createTestTemplate
		mockWorkspaceRepo.On("GetConnection", ctx, workspaceID).Return(db, nil).Once()
		// Only tmpl2 should match if we assume tmpl1 has a different category or filter matches tmpl2's category
		// Let's assume both have the same category for this test, but only return one for simplicity of setup
		rowsFiltered := sqlmock.NewRows(columns).
			AddRow(tmpl2.ID, tmpl2.Name, tmpl2.Version, tmpl2.Channel, tmpl2.Email, tmpl2.Web, filterCategory, nil, tmpl2.IntegrationID, tmpl2.TestData, tmpl2.Settings, nil, tmpl2.CreatedAt, tmpl2.UpdatedAt, nil)

		// Expect squirrel generated query with category filter
		expectedFilteredQuery := `
			WITH latest_versions AS (
				SELECT id, MAX(version) as max_version
				FROM templates
				GROUP BY id
			)
			SELECT t.id, t.name, t.version, t.channel, t.email, t.web, t.category, t.template_macro_id, t.integration_id, t.test_data, t.settings, t.translations, t.created_at, t.updated_at, t.deleted_at
			FROM templates t JOIN latest_versions lv ON t.id = lv.id AND t.version = lv.max_version
			WHERE t.deleted_at IS NULL AND t.category = $1
			ORDER BY t.updated_at DESC
		`
		mockSQL.ExpectQuery(regexp.QuoteMeta(expectedFilteredQuery)).WithArgs(filterCategory).WillReturnRows(rowsFiltered)

		templates, err := repo.GetTemplates(ctx, workspaceID, filterCategory, "") // Pass the specific category, empty channel
		require.NoError(t, err)
		require.Len(t, templates, 1)
		assert.Equal(t, tmpl2.ID, templates[0].ID)
		assert.Equal(t, filterCategory, templates[0].Category)

		mockWorkspaceRepo.AssertExpectations(t)
		require.NoError(t, mockSQL.ExpectationsWereMet())
	})

	// === Test Case 2b: Success - With Channel Filter ===
	t.Run("Success - With Channel Filter", func(t *testing.T) {
		mockWorkspaceRepo.On("GetConnection", ctx, workspaceID).Return(db, nil).Once()
		// Only return email templates
		rowsFiltered := sqlmock.NewRows(columns).
			AddRow(tmpl2.ID, tmpl2.Name, tmpl2.Version, tmpl2.Channel, tmpl2.Email, tmpl2.Web, tmpl2.Category, nil, tmpl2.IntegrationID, tmpl2.TestData, tmpl2.Settings, nil, tmpl2.CreatedAt, tmpl2.UpdatedAt, nil)

		// Expect squirrel generated query with channel filter
		expectedChannelQuery := `
			WITH latest_versions AS (
				SELECT id, MAX(version) as max_version
				FROM templates
				GROUP BY id
			)
			SELECT t.id, t.name, t.version, t.channel, t.email, t.web, t.category, t.template_macro_id, t.integration_id, t.test_data, t.settings, t.translations, t.created_at, t.updated_at, t.deleted_at
			FROM templates t JOIN latest_versions lv ON t.id = lv.id AND t.version = lv.max_version
			WHERE t.deleted_at IS NULL AND t.channel = $1
			ORDER BY t.updated_at DESC
		`
		mockSQL.ExpectQuery(regexp.QuoteMeta(expectedChannelQuery)).WithArgs("email").WillReturnRows(rowsFiltered)

		templates, err := repo.GetTemplates(ctx, workspaceID, "", "email") // Pass empty category, specific channel
		require.NoError(t, err)
		require.Len(t, templates, 1)
		assert.Equal(t, tmpl2.ID, templates[0].ID)
		assert.Equal(t, "email", templates[0].Channel)

		mockWorkspaceRepo.AssertExpectations(t)
		require.NoError(t, mockSQL.ExpectationsWereMet())
	})

	// === Test Case 2c: Success - With Category and Channel Filter ===
	t.Run("Success - With Category and Channel Filter", func(t *testing.T) {
		filterCategory := "Test Category"
		mockWorkspaceRepo.On("GetConnection", ctx, workspaceID).Return(db, nil).Once()
		rowsFiltered := sqlmock.NewRows(columns).
			AddRow(tmpl2.ID, tmpl2.Name, tmpl2.Version, tmpl2.Channel, tmpl2.Email, tmpl2.Web, filterCategory, nil, tmpl2.IntegrationID, tmpl2.TestData, tmpl2.Settings, nil, tmpl2.CreatedAt, tmpl2.UpdatedAt, nil)

		// Expect squirrel generated query with both filters
		expectedBothQuery := `
			WITH latest_versions AS (
				SELECT id, MAX(version) as max_version
				FROM templates
				GROUP BY id
			)
			SELECT t.id, t.name, t.version, t.channel, t.email, t.web, t.category, t.template_macro_id, t.integration_id, t.test_data, t.settings, t.translations, t.created_at, t.updated_at, t.deleted_at
			FROM templates t JOIN latest_versions lv ON t.id = lv.id AND t.version = lv.max_version
			WHERE t.deleted_at IS NULL AND t.category = $1 AND t.channel = $2
			ORDER BY t.updated_at DESC
		`
		mockSQL.ExpectQuery(regexp.QuoteMeta(expectedBothQuery)).WithArgs(filterCategory, "email").WillReturnRows(rowsFiltered)

		templates, err := repo.GetTemplates(ctx, workspaceID, filterCategory, "email") // Pass both filters
		require.NoError(t, err)
		require.Len(t, templates, 1)
		assert.Equal(t, tmpl2.ID, templates[0].ID)
		assert.Equal(t, filterCategory, templates[0].Category)
		assert.Equal(t, "email", templates[0].Channel)

		mockWorkspaceRepo.AssertExpectations(t)
		require.NoError(t, mockSQL.ExpectationsWereMet())
	})

	// === Test Case 3: No Templates Found ===
	t.Run("No Templates Found", func(t *testing.T) {
		mockWorkspaceRepo.On("GetConnection", ctx, workspaceID).Return(db, nil).Once()
		emptyRows := sqlmock.NewRows(columns) // No rows added
		// Use the base query regex again
		expectedQuery := `
			WITH latest_versions AS (.*)
			SELECT .* FROM templates t JOIN latest_versions lv ON .*
			WHERE t.deleted_at IS NULL
			ORDER BY t.updated_at DESC
		`
		mockSQL.ExpectQuery(expectedQuery).WillReturnRows(emptyRows) // Match simplified query structure

		templates, err := repo.GetTemplates(ctx, workspaceID, "", "") // Pass empty category and channel
		require.NoError(t, err)
		require.Empty(t, templates)
		mockWorkspaceRepo.AssertExpectations(t)
		require.NoError(t, mockSQL.ExpectationsWereMet())
	})

	// === Test Case 4: DB Query Error ===
	t.Run("DB Query Error", func(t *testing.T) {
		mockWorkspaceRepo.On("GetConnection", ctx, workspaceID).Return(db, nil).Once()
		expectedQuery := `
			WITH latest_versions AS (.*)
			SELECT .* FROM templates t JOIN latest_versions lv ON .*
			WHERE t.deleted_at IS NULL
			ORDER BY t.updated_at DESC
		`
		mockSQL.ExpectQuery(expectedQuery).WillReturnError(fmt.Errorf("db query error")) // Match simplified query structure

		templates, err := repo.GetTemplates(ctx, workspaceID, "", "") // Pass empty category and channel
		require.Error(t, err)
		assert.Nil(t, templates)
		assert.Contains(t, err.Error(), "failed to get templates") // Error should now come from QueryContext
		assert.Contains(t, err.Error(), "db query error")
		mockWorkspaceRepo.AssertExpectations(t)
		require.NoError(t, mockSQL.ExpectationsWereMet())
	})

	// === Test Case 5: Row Scan Error ===
	t.Run("Row Scan Error", func(t *testing.T) {
		mockWorkspaceRepo.On("GetConnection", ctx, workspaceID).Return(db, nil).Once()
		invalidJSONRows := sqlmock.NewRows(columns).
			AddRow(tmpl1.ID, tmpl1.Name, tmpl1.Version, tmpl1.Channel, nil, nil, tmpl1.Category, nil, nil, tmpl1.TestData, tmpl1.Settings, nil, tmpl1.CreatedAt, tmpl1.UpdatedAt, nil).
			RowError(0, fmt.Errorf("scan error")) // Simulate scan error on the first row
		expectedQuery := `
			WITH latest_versions AS \(.*\)
			SELECT .* FROM templates t JOIN latest_versions lv ON .*
			WHERE t\.deleted_at IS NULL
			ORDER BY t\.updated_at DESC
		`
		mockSQL.ExpectQuery(expectedQuery).WillReturnRows(invalidJSONRows) // Match simplified query structure

		templates, err := repo.GetTemplates(ctx, workspaceID, "", "") // Pass empty category and channel
		require.Error(t, err)
		assert.Nil(t, templates)
		// The error is caught *after* the loop by rows.Err()
		assert.Contains(t, err.Error(), "error iterating template rows")
		assert.Contains(t, err.Error(), "scan error")
		mockWorkspaceRepo.AssertExpectations(t)
		require.NoError(t, mockSQL.ExpectationsWereMet()) // Expectation met as query was made
	})

	// === Test Case 6: GetConnection Error ===
	t.Run("GetConnection Error", func(t *testing.T) {
		mockWorkspaceRepo.On("GetConnection", ctx, workspaceID).Return(nil, fmt.Errorf("connection error")).Once()
		templates, err := repo.GetTemplates(ctx, workspaceID, "", "") // Pass empty category and channel
		require.Error(t, err)
		assert.Nil(t, templates)
		assert.Contains(t, err.Error(), "failed to get workspace connection")
		mockWorkspaceRepo.AssertExpectations(t)
	})

	// === Test Case 7: ToSql Error (Squirrel build error - less likely but good practice) ===
	// This requires mocking squirrel itself or causing ToSql to fail, which is complex.
	// Skipping for brevity, but in a real scenario, consider how to test query build failures.
	// For now, assume ToSql works if the builder logic is correct.
}

func TestTemplateRepository_UpdateTemplate(t *testing.T) {
	ctx := context.Background()
	workspaceID := "ws-1"
	existingTemplate := createTestTemplate()
	existingTemplate.Version = 2 // Current latest version

	updatedTemplateBase := createTestTemplate() // Create a base for updates
	updatedTemplateBase.ID = existingTemplate.ID
	updatedTemplateBase.CreatedAt = existingTemplate.CreatedAt // Keep original creation time

	// insertArgs returns the 14 bound args for the atomic CTE INSERT. The new version is
	// computed in SQL (curr.max_v + 1), so it is NOT bound; base_version is the last arg.
	insertArgs := func(tmpl *domain.Template, base int64) []driver.Value {
		return []driver.Value{
			tmpl.ID, tmpl.Name, tmpl.Channel, mustMarshal(t, tmpl.Email), nil,
			tmpl.Category, nil, tmpl.IntegrationID, mustMarshal(t, tmpl.TestData), mustMarshal(t, tmpl.Settings),
			sqlmock.AnyArg(), tmpl.CreatedAt, sqlmock.AnyArg(), base,
		}
	}

	// === Test Case 1: Success (base matches latest) ===
	t.Run("Success", func(t *testing.T) {
		db, mockSQL, cleanup := testutil.SetupMockDB(t)
		defer cleanup()
		mockWorkspaceRepo := new(MockWorkspaceRepository)
		repo := NewTemplateRepository(mockWorkspaceRepo)
		updatedTemplate := *updatedTemplateBase
		updatedTemplate.Name = "Updated Success"
		expectedNewVersion := existingTemplate.Version + 1

		// One GetConnection call now — the atomic CTE INSERT computes MAX+1 in a single statement.
		mockWorkspaceRepo.On("GetConnection", ctx, workspaceID).Return(db, nil).Once()
		mockSQL.ExpectQuery(regexp.QuoteMeta(`INSERT INTO templates`)).
			WithArgs(insertArgs(&updatedTemplate, existingTemplate.Version)...).
			WillReturnRows(sqlmock.NewRows([]string{"version"}).AddRow(expectedNewVersion))

		err := repo.UpdateTemplate(ctx, workspaceID, &updatedTemplate, existingTemplate.Version)
		require.NoError(t, err)
		assert.Equal(t, expectedNewVersion, updatedTemplate.Version)
		assert.True(t, updatedTemplate.UpdatedAt.After(existingTemplate.UpdatedAt))
		mockWorkspaceRepo.AssertExpectations(t)
		require.NoError(t, mockSQL.ExpectationsWereMet())
	})

	// === Test Case 2: Legacy base_version 0 skips the check ===
	t.Run("Legacy base_version 0 skips check", func(t *testing.T) {
		db, mockSQL, cleanup := testutil.SetupMockDB(t)
		defer cleanup()
		mockWorkspaceRepo := new(MockWorkspaceRepository)
		repo := NewTemplateRepository(mockWorkspaceRepo)
		updatedTemplate := *updatedTemplateBase

		mockWorkspaceRepo.On("GetConnection", ctx, workspaceID).Return(db, nil).Once()
		mockSQL.ExpectQuery(regexp.QuoteMeta(`INSERT INTO templates`)).
			WithArgs(insertArgs(&updatedTemplate, 0)...).
			WillReturnRows(sqlmock.NewRows([]string{"version"}).AddRow(int64(3)))

		err := repo.UpdateTemplate(ctx, workspaceID, &updatedTemplate, 0)
		require.NoError(t, err)
		assert.Equal(t, int64(3), updatedTemplate.Version)
		mockWorkspaceRepo.AssertExpectations(t)
		require.NoError(t, mockSQL.ExpectationsWereMet())
	})

	// === Test Case 3: GetConnection Error ===
	t.Run("GetConnection Error", func(t *testing.T) {
		mockWorkspaceRepo := new(MockWorkspaceRepository)
		repo := NewTemplateRepository(mockWorkspaceRepo)
		updatedTemplate := *updatedTemplateBase

		mockWorkspaceRepo.On("GetConnection", ctx, workspaceID).Return(nil, fmt.Errorf("connection error")).Once()
		err := repo.UpdateTemplate(ctx, workspaceID, &updatedTemplate, existingTemplate.Version)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to get workspace connection")
		mockWorkspaceRepo.AssertExpectations(t)
	})

	// === Test Case 4: Insert Fails (generic error) ===
	t.Run("Insert Fails", func(t *testing.T) {
		db, mockSQL, cleanup := testutil.SetupMockDB(t)
		defer cleanup()
		updatedTemplate := *updatedTemplateBase
		updatedTemplate.Name = "Updated Fail Insert"
		mockWorkspaceRepo := new(MockWorkspaceRepository)
		repo := NewTemplateRepository(mockWorkspaceRepo)

		mockWorkspaceRepo.On("GetConnection", ctx, workspaceID).Return(db, nil).Once()
		mockSQL.ExpectQuery(regexp.QuoteMeta(`INSERT INTO templates`)).
			WithArgs(insertArgs(&updatedTemplate, existingTemplate.Version)...).
			WillReturnError(fmt.Errorf("db insert error"))

		err := repo.UpdateTemplate(ctx, workspaceID, &updatedTemplate, existingTemplate.Version)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to update template")
		assert.Contains(t, err.Error(), "db insert error")
		mockWorkspaceRepo.AssertExpectations(t)
		require.NoError(t, mockSQL.ExpectationsWereMet())
	})

	// === Test Case 5: Stale base (no row inserted) → version conflict ===
	t.Run("Stale base returns version conflict", func(t *testing.T) {
		db, mockSQL, cleanup := testutil.SetupMockDB(t)
		defer cleanup()
		updatedTemplate := *updatedTemplateBase
		mockWorkspaceRepo := new(MockWorkspaceRepository)
		repo := NewTemplateRepository(mockWorkspaceRepo)

		mockWorkspaceRepo.On("GetConnection", ctx, workspaceID).Return(db, nil).Once()
		// The WHERE base_version guard excludes the insert → no row → sql.ErrNoRows.
		mockSQL.ExpectQuery(regexp.QuoteMeta(`INSERT INTO templates`)).
			WillReturnError(sql.ErrNoRows)
		// The conflict path reads the current latest version to report back.
		mockSQL.ExpectQuery(regexp.QuoteMeta(`SELECT COALESCE(MAX(version), 0) FROM templates WHERE id = $1`)).
			WithArgs(updatedTemplate.ID).
			WillReturnRows(sqlmock.NewRows([]string{"coalesce"}).AddRow(int64(9)))

		err := repo.UpdateTemplate(ctx, workspaceID, &updatedTemplate, 3)
		require.Error(t, err)
		var conflict *domain.ErrTemplateVersionConflict
		require.ErrorAs(t, err, &conflict)
		assert.Equal(t, int64(3), conflict.BaseVersion)
		assert.Equal(t, int64(9), conflict.LatestVersion)
		mockWorkspaceRepo.AssertExpectations(t)
		require.NoError(t, mockSQL.ExpectationsWereMet())
	})

	// === Test Case 6: Concurrent equal-base race (PK unique violation) → version conflict ===
	t.Run("Concurrent insert race returns version conflict", func(t *testing.T) {
		db, mockSQL, cleanup := testutil.SetupMockDB(t)
		defer cleanup()
		updatedTemplate := *updatedTemplateBase
		mockWorkspaceRepo := new(MockWorkspaceRepository)
		repo := NewTemplateRepository(mockWorkspaceRepo)

		mockWorkspaceRepo.On("GetConnection", ctx, workspaceID).Return(db, nil).Once()
		mockSQL.ExpectQuery(regexp.QuoteMeta(`INSERT INTO templates`)).
			WillReturnError(&pq.Error{Code: "23505", Constraint: "templates_pkey"})
		mockSQL.ExpectQuery(regexp.QuoteMeta(`SELECT COALESCE(MAX(version), 0) FROM templates WHERE id = $1`)).
			WithArgs(updatedTemplate.ID).
			WillReturnRows(sqlmock.NewRows([]string{"coalesce"}).AddRow(int64(6)))

		err := repo.UpdateTemplate(ctx, workspaceID, &updatedTemplate, 5)
		require.Error(t, err)
		var conflict *domain.ErrTemplateVersionConflict
		require.ErrorAs(t, err, &conflict)
		assert.Equal(t, int64(5), conflict.BaseVersion)
		assert.Equal(t, int64(6), conflict.LatestVersion)
		mockWorkspaceRepo.AssertExpectations(t)
		require.NoError(t, mockSQL.ExpectationsWereMet())
	})

	// === Test Case 7: Unique violation on a different constraint is NOT a version conflict ===
	t.Run("Non-pkey unique violation is a generic error", func(t *testing.T) {
		db, mockSQL, cleanup := testutil.SetupMockDB(t)
		defer cleanup()
		updatedTemplate := *updatedTemplateBase
		mockWorkspaceRepo := new(MockWorkspaceRepository)
		repo := NewTemplateRepository(mockWorkspaceRepo)

		mockWorkspaceRepo.On("GetConnection", ctx, workspaceID).Return(db, nil).Once()
		mockSQL.ExpectQuery(regexp.QuoteMeta(`INSERT INTO templates`)).
			WillReturnError(&pq.Error{Code: "23505", Constraint: "templates_some_other_key"})

		err := repo.UpdateTemplate(ctx, workspaceID, &updatedTemplate, 5)
		require.Error(t, err)
		var conflict *domain.ErrTemplateVersionConflict
		assert.False(t, errors.As(err, &conflict), "a non-pkey unique violation must not be reported as a version conflict")
		assert.Contains(t, err.Error(), "failed to update template")
		mockWorkspaceRepo.AssertExpectations(t)
		require.NoError(t, mockSQL.ExpectationsWereMet())
	})
}

func TestTemplateRepository_DeleteTemplate(t *testing.T) {
	db, mockSQL, cleanup := testutil.SetupMockDB(t)
	defer cleanup()

	mockWorkspaceRepo := new(MockWorkspaceRepository)
	repo := NewTemplateRepository(mockWorkspaceRepo)

	ctx := context.Background()
	workspaceID := "ws-1"
	templateID := "template-to-delete"

	// === Test Case 1: Success ===
	mockWorkspaceRepo.On("GetConnection", ctx, workspaceID).Return(db, nil).Once()
	mockSQL.ExpectExec(regexp.QuoteMeta(`UPDATE templates SET deleted_at = NOW() WHERE id = $1 AND deleted_at IS NULL`)).
		WithArgs(templateID).
		WillReturnResult(sqlmock.NewResult(0, 1)) // 1 row affected

	err := repo.DeleteTemplate(ctx, workspaceID, templateID)
	require.NoError(t, err)
	mockWorkspaceRepo.AssertExpectations(t)
	require.NoError(t, mockSQL.ExpectationsWereMet())

	// === Test Case 2: Template Not Found (0 rows affected) ===
	mockWorkspaceRepo.On("GetConnection", ctx, workspaceID).Return(db, nil).Once()
	mockSQL.ExpectExec(regexp.QuoteMeta(`UPDATE templates SET deleted_at = NOW() WHERE id = $1 AND deleted_at IS NULL`)).
		WithArgs("not-found-id").
		WillReturnResult(sqlmock.NewResult(0, 0)) // 0 rows affected

	err = repo.DeleteTemplate(ctx, workspaceID, "not-found-id")
	require.Error(t, err)
	var notFoundErr *domain.ErrTemplateNotFound
	require.ErrorAs(t, err, &notFoundErr)
	mockWorkspaceRepo.AssertExpectations(t)
	require.NoError(t, mockSQL.ExpectationsWereMet())

	// === Test Case 3: DB Error on Exec ===
	mockWorkspaceRepo.On("GetConnection", ctx, workspaceID).Return(db, nil).Once()
	mockSQL.ExpectExec(regexp.QuoteMeta(`UPDATE templates SET deleted_at = NOW()`)). // Simplified regex for update
												WithArgs(templateID).
												WillReturnError(fmt.Errorf("db update error"))

	err = repo.DeleteTemplate(ctx, workspaceID, templateID)
	require.Error(t, err)
	assert.NotErrorIs(t, err, sql.ErrNoRows)
	assert.Contains(t, err.Error(), "failed to delete template")
	assert.Contains(t, err.Error(), "db update error") // Check for update error message
	mockWorkspaceRepo.AssertExpectations(t)
	require.NoError(t, mockSQL.ExpectationsWereMet())

	// === Test Case 4: Error getting RowsAffected (less common) ===
	mockWorkspaceRepo.On("GetConnection", ctx, workspaceID).Return(db, nil).Once()
	mockSQL.ExpectExec(regexp.QuoteMeta(`UPDATE templates SET deleted_at = NOW()`)). // Simplified regex for update
												WithArgs(templateID).
												WillReturnResult(sqlmock.NewErrorResult(fmt.Errorf("rows affected error"))) // Simulate error getting rows affected

	err = repo.DeleteTemplate(ctx, workspaceID, templateID)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to get affected rows")
	assert.Contains(t, err.Error(), "rows affected error")
	mockWorkspaceRepo.AssertExpectations(t)
	require.NoError(t, mockSQL.ExpectationsWereMet())

	// === Test Case 5: GetConnection Error ===
	mockWorkspaceRepo.On("GetConnection", ctx, workspaceID).Return(nil, fmt.Errorf("connection error")).Once()
	err = repo.DeleteTemplate(ctx, workspaceID, templateID)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to get workspace connection")
	mockWorkspaceRepo.AssertExpectations(t)
}

func TestTemplateRepository_TranslationsNilConsistency(t *testing.T) {
	db, mockSQL, _ := sqlmock.New()
	defer db.Close()

	mockWorkspaceRepo := new(MockWorkspaceRepository)
	repo := NewTemplateRepository(mockWorkspaceRepo)

	ctx := context.Background()
	workspaceID := "ws-1"
	template := createTestTemplate()

	columns := []string{"id", "name", "version", "channel", "email", "web", "category", "template_macro_id", "integration_id", "test_data", "settings", "translations", "created_at", "updated_at", "deleted_at"}

	t.Run("nil translations from DB returns empty map not nil", func(t *testing.T) {
		mockWorkspaceRepo.On("GetConnection", ctx, workspaceID).Return(db, nil).Once()
		rows := sqlmock.NewRows(columns).
			AddRow(template.ID, template.Name, template.Version, template.Channel, template.Email, template.Web, template.Category, nil, template.IntegrationID, template.TestData, template.Settings, nil, template.CreatedAt, template.UpdatedAt, nil)
		mockSQL.ExpectQuery(regexp.QuoteMeta(`SELECT`)).WithArgs(template.ID).WillReturnRows(rows)

		result, err := repo.GetTemplateByID(ctx, workspaceID, template.ID, 0)
		require.NoError(t, err)
		require.NotNil(t, result)
		assert.NotNil(t, result.Translations, "Translations should be empty map, not nil")
		assert.Len(t, result.Translations, 0)
	})

	t.Run("empty JSON object from DB returns empty map", func(t *testing.T) {
		mockWorkspaceRepo.On("GetConnection", ctx, workspaceID).Return(db, nil).Once()
		rows := sqlmock.NewRows(columns).
			AddRow(template.ID, template.Name, template.Version, template.Channel, template.Email, template.Web, template.Category, nil, template.IntegrationID, template.TestData, template.Settings, []byte(`{}`), template.CreatedAt, template.UpdatedAt, nil)
		mockSQL.ExpectQuery(regexp.QuoteMeta(`SELECT`)).WithArgs(template.ID).WillReturnRows(rows)

		result, err := repo.GetTemplateByID(ctx, workspaceID, template.ID, 0)
		require.NoError(t, err)
		require.NotNil(t, result)
		assert.NotNil(t, result.Translations)
		assert.Len(t, result.Translations, 0)
	})

	t.Run("nil translations marshals as empty object not null", func(t *testing.T) {
		tpl := createTestTemplate()
		tpl.Translations = nil

		mockWorkspaceRepo.On("GetConnection", ctx, workspaceID).Return(db, nil).Once()
		mockSQL.ExpectExec(regexp.QuoteMeta(`INSERT INTO templates`)).
			WithArgs(
				tpl.ID, tpl.Name, 1, tpl.Channel, tpl.Email, tpl.Web, tpl.Category,
				nil, tpl.IntegrationID, tpl.TestData, tpl.Settings,
				[]byte(`{}`), // should be empty JSON object, not "null"
				sqlmock.AnyArg(), sqlmock.AnyArg(),
			).WillReturnResult(sqlmock.NewResult(1, 1))

		err := repo.CreateTemplate(ctx, workspaceID, tpl)
		require.NoError(t, err)
	})
}
