package repository

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestBroadcastRepository_CreateBroadcast_ConnectionError tests that the repository
// handles connection errors correctly when creating a broadcast.
func TestBroadcastRepository_CreateBroadcast_ConnectionError(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	repo := NewBroadcastRepository(mockWorkspaceRepo)

	ctx := context.Background()
	workspaceID := "ws123"

	testBroadcast := &domain.Broadcast{
		ID:          "bc123",
		WorkspaceID: workspaceID,
		Name:        "Test Broadcast",
		Status:      domain.BroadcastStatusDraft,
	}

	expectedErr := errors.New("connection error")
	mockWorkspaceRepo.EXPECT().
		GetConnection(gomock.Any(), workspaceID).
		Return(nil, expectedErr)

	err := repo.CreateBroadcast(ctx, testBroadcast)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to get workspace connection")
}

// TestBroadcastRepository_GetBroadcast_ConnectionError tests that the repository
// handles connection errors correctly when retrieving a broadcast.
func TestBroadcastRepository_GetBroadcast_ConnectionError(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	repo := NewBroadcastRepository(mockWorkspaceRepo)

	ctx := context.Background()
	workspaceID := "ws123"
	broadcastID := "bc123"

	expectedErr := errors.New("connection error")
	mockWorkspaceRepo.EXPECT().
		GetConnection(gomock.Any(), workspaceID).
		Return(nil, expectedErr)

	broadcast, err := repo.GetBroadcast(ctx, workspaceID, broadcastID)
	assert.Error(t, err)
	assert.Nil(t, broadcast)
	assert.Contains(t, err.Error(), "failed to get workspace connection")
}

// TestBroadcastRepository_ListBroadcasts_ConnectionError tests that the repository
// handles connection errors correctly when listing broadcasts.
func TestBroadcastRepository_ListBroadcasts_ConnectionError(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	repo := NewBroadcastRepository(mockWorkspaceRepo)

	ctx := context.Background()
	workspaceID := "ws123"
	status := domain.BroadcastStatusSending

	params := domain.ListBroadcastsParams{
		WorkspaceID: workspaceID,
		Status:      status,
		Limit:       10,
		Offset:      0,
	}

	expectedErr := errors.New("connection error")
	mockWorkspaceRepo.EXPECT().
		GetConnection(gomock.Any(), workspaceID).
		Return(nil, expectedErr)

	response, err := repo.ListBroadcasts(ctx, params)
	assert.Error(t, err)
	assert.Nil(t, response)
	assert.Contains(t, err.Error(), "failed to get workspace connection")
}

// TestBroadcastRepository_GetBroadcast_NotFound tests that the repository
// handles not found errors correctly when retrieving a broadcast.
func TestBroadcastRepository_GetBroadcast_NotFound(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	repo := NewBroadcastRepository(mockWorkspaceRepo)

	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "ws123"
	broadcastID := "bc123"

	mockWorkspaceRepo.EXPECT().
		GetConnection(gomock.Any(), workspaceID).
		Return(db, nil)

	mock.ExpectQuery("SELECT").
		WithArgs(broadcastID, workspaceID).
		WillReturnError(sql.ErrNoRows)

	broadcast, err := repo.GetBroadcast(ctx, workspaceID, broadcastID)
	assert.Error(t, err)
	assert.Nil(t, broadcast)

	var notFoundErr *domain.ErrBroadcastNotFound
	assert.ErrorAs(t, err, &notFoundErr)
}

// TestBroadcastRepository_ListBroadcasts_CountQueryError tests handling of count query errors
func TestBroadcastRepository_ListBroadcasts_CountQueryError(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	repo := NewBroadcastRepository(mockWorkspaceRepo)

	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "ws123"

	mockWorkspaceRepo.EXPECT().
		GetConnection(gomock.Any(), workspaceID).
		Return(db, nil)

	// Expect transaction begin
	mock.ExpectBegin()

	// Make the count query return an error
	expectedErr := errors.New("database error")
	mock.ExpectQuery("SELECT COUNT").
		WithArgs(workspaceID).
		WillReturnError(expectedErr)

	// Expect rollback
	mock.ExpectRollback()

	_, err = repo.ListBroadcasts(ctx, domain.ListBroadcastsParams{
		WorkspaceID: workspaceID,
		Limit:       10,
		Offset:      0,
	})

	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to count broadcasts")
	assert.NoError(t, mock.ExpectationsWereMet())
}

// TestBroadcastRepository_CreateBroadcast_Success tests successful creation of a broadcast
func TestBroadcastRepository_CreateBroadcast_Success(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	repo := NewBroadcastRepository(mockWorkspaceRepo)

	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "ws123"

	testBroadcast := &domain.Broadcast{
		ID:          "bc123",
		WorkspaceID: workspaceID,
		Name:        "Test Broadcast",
		Status:      domain.BroadcastStatusDraft,

		Commercial: true,
	}

	mockWorkspaceRepo.EXPECT().
		GetConnection(gomock.Any(), workspaceID).
		Return(db, nil)

	// Expect transaction begin
	mock.ExpectBegin()

	// Use AnyArg() matcher since the broadcast will have timestamps added
	mock.ExpectExec("INSERT INTO broadcasts").
		WithArgs(
			testBroadcast.ID, testBroadcast.WorkspaceID, testBroadcast.Name, testBroadcast.Status, testBroadcast.Commercial,
			sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), // audience, test_settings, utm_parameters, metadata
			sqlmock.AnyArg(), "", // data_feed, tracking_mode
			sqlmock.AnyArg(), sqlmock.AnyArg(), // created_at, updated_at
		).
		WillReturnResult(sqlmock.NewResult(1, 1))

	// Expect transaction commit
	mock.ExpectCommit()

	err = repo.CreateBroadcast(ctx, testBroadcast)
	assert.NoError(t, err)
	assert.NoError(t, mock.ExpectationsWereMet())

	// Verify the timestamps were added
	assert.False(t, testBroadcast.CreatedAt.IsZero())
	assert.False(t, testBroadcast.UpdatedAt.IsZero())
}

// TestBroadcastRepository_CreateBroadcast_ExecError tests that the repository
// handles execution errors correctly when creating a broadcast.
func TestBroadcastRepository_CreateBroadcast_ExecError(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	repo := NewBroadcastRepository(mockWorkspaceRepo)

	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "ws123"

	testBroadcast := &domain.Broadcast{
		ID:          "bc123",
		WorkspaceID: workspaceID,
	}

	mockWorkspaceRepo.EXPECT().
		GetConnection(gomock.Any(), workspaceID).
		Return(db, nil)

	// Expect transaction begin
	mock.ExpectBegin()

	// Expect INSERT query but return an error
	expectedErr := errors.New("database error")
	mock.ExpectExec("INSERT INTO broadcasts").
		WillReturnError(expectedErr)

	// Expect rollback since there was an error
	mock.ExpectRollback()

	err = repo.CreateBroadcast(ctx, testBroadcast)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to create broadcast")
	assert.NoError(t, mock.ExpectationsWereMet())
}

// TestBroadcastRepository_GetBroadcast_Success tests successful retrieval of a broadcast.
func TestBroadcastRepository_GetBroadcast_Success(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	repo := NewBroadcastRepository(mockWorkspaceRepo)

	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "ws123"
	broadcastID := "bc123"

	mockWorkspaceRepo.EXPECT().
		GetConnection(gomock.Any(), workspaceID).
		Return(db, nil)

	// Create mock rows for the broadcast
	rows := sqlmock.NewRows(broadcastListColumnNames).
		AddRow(broadcastRow(broadcastID, domain.BroadcastStatusSending, map[string]driver.Value{
			"ab_phase": string(domain.BroadcastABPhaseWaitingWinner), "audience_total": 12, "test_paused_seconds": 90,
			"scheduled_at": time.Date(2026, 12, 31, 9, 30, 0, 0, time.UTC),
		})...)

	mock.ExpectQuery("SELECT").
		WithArgs(broadcastID, workspaceID).
		WillReturnRows(rows)

	broadcast, err := repo.GetBroadcast(ctx, workspaceID, broadcastID)
	assert.NoError(t, err)
	assert.NotNil(t, broadcast)
	assert.Equal(t, broadcastID, broadcast.ID)
	assert.Equal(t, workspaceID, broadcast.WorkspaceID)
	assert.Equal(t, "Test Broadcast", broadcast.Name)
	assert.Equal(t, domain.BroadcastStatusSending, broadcast.Status)
	assert.True(t, broadcast.Commercial)
	assert.Equal(t, domain.BroadcastABPhaseWaitingWinner, broadcast.ABPhase)
	assert.Equal(t, 12, broadcast.AudienceTotal)
	assert.Nil(t, broadcast.WinningTemplate)
	// What the previous version answered is still there.
	assert.Equal(t, 12, broadcast.EnqueuedCount)
	assert.True(t, broadcast.Audience.ExcludeUnsubscribed)
	assert.Equal(t, domain.ScheduleSettings{IsScheduled: true, ScheduledDate: "2026-12-31", ScheduledTime: "09:30", Timezone: "UTC"}, broadcast.Schedule)
	assert.Equal(t, 90, broadcast.TestPausedSeconds)
	assert.NoError(t, mock.ExpectationsWereMet())
}

// TestBroadcastRepository_GetBroadcast_NullPauseReason tests that the repository
// can correctly handle NULL pause_reason values (simulating migrated old broadcasts).
// This regression test ensures we don't reintroduce the bug where NULL values
// couldn't be scanned into non-nullable string fields.
func TestBroadcastRepository_GetBroadcast_NullPauseReason(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	repo := NewBroadcastRepository(mockWorkspaceRepo)

	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "ws123"
	broadcastID := "bc123"

	mockWorkspaceRepo.EXPECT().
		GetConnection(gomock.Any(), workspaceID).
		Return(db, nil)

	// Create mock rows with NULL pause_reason (simulating migrated data)
	rows := sqlmock.NewRows(broadcastListColumnNames).
		AddRow(broadcastRow(broadcastID, domain.BroadcastStatusDraft, nil)...)

	mock.ExpectQuery("SELECT").
		WithArgs(broadcastID, workspaceID).
		WillReturnRows(rows)

	broadcast, err := repo.GetBroadcast(ctx, workspaceID, broadcastID)
	assert.NoError(t, err, "Should successfully scan broadcast with NULL pause_reason")
	assert.NotNil(t, broadcast)
	assert.Equal(t, broadcastID, broadcast.ID)
	assert.Equal(t, workspaceID, broadcast.WorkspaceID)
	assert.Equal(t, "Test Broadcast", broadcast.Name)
	assert.Nil(t, broadcast.PauseReason, "NULL pause_reason should be scanned as nil pointer")
	assert.NoError(t, mock.ExpectationsWereMet())
}

// TestBroadcastRepository_GetBroadcast_WithPauseReason tests that the repository
// correctly handles non-NULL pause_reason values.
func TestBroadcastRepository_GetBroadcast_WithPauseReason(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	repo := NewBroadcastRepository(mockWorkspaceRepo)

	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "ws123"
	broadcastID := "bc123"
	expectedReason := "Circuit breaker triggered: Email provider error"

	mockWorkspaceRepo.EXPECT().
		GetConnection(gomock.Any(), workspaceID).
		Return(db, nil)

	// Create mock rows with non-NULL pause_reason
	rows := sqlmock.NewRows(broadcastListColumnNames).
		AddRow(broadcastRow(broadcastID, domain.BroadcastStatusPaused, map[string]driver.Value{
			"paused_at": time.Now(), "pause_cause": string(domain.BroadcastPauseCauseLate), "pause_reason": expectedReason,
		})...)

	mock.ExpectQuery("SELECT").
		WithArgs(broadcastID, workspaceID).
		WillReturnRows(rows)

	broadcast, err := repo.GetBroadcast(ctx, workspaceID, broadcastID)
	assert.NoError(t, err, "Should successfully scan broadcast with pause_reason")
	assert.NotNil(t, broadcast)
	assert.Equal(t, broadcastID, broadcast.ID)
	assert.NotNil(t, broadcast.PauseReason, "Non-NULL pause_reason should be scanned as pointer")
	assert.Equal(t, expectedReason, *broadcast.PauseReason, "Pause reason should match expected value")
	assert.NoError(t, mock.ExpectationsWereMet())
}

// TestBroadcastRepository_GetBroadcast_ScanError tests that the repository
// handles scanning errors correctly when retrieving a broadcast.
func TestBroadcastRepository_GetBroadcast_ScanError(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	repo := NewBroadcastRepository(mockWorkspaceRepo)

	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "ws123"
	broadcastID := "bc123"

	mockWorkspaceRepo.EXPECT().
		GetConnection(gomock.Any(), workspaceID).
		Return(db, nil)

	// Create mock rows with incorrect types to cause a scan error
	rows := sqlmock.NewRows(broadcastListColumnNames).
		// Add a row with an invalid value for status (should be a string but using int)
		AddRow(broadcastRow(broadcastID, domain.BroadcastStatusDraft, map[string]driver.Value{"audience_total": "many"})...)

	mock.ExpectQuery("SELECT").
		WithArgs(broadcastID, workspaceID).
		WillReturnRows(rows)

	broadcast, err := repo.GetBroadcast(ctx, workspaceID, broadcastID)
	assert.Error(t, err)
	assert.Nil(t, broadcast)
	assert.Contains(t, err.Error(), "failed to get broadcast")
	assert.NoError(t, mock.ExpectationsWereMet())
}

// TestBroadcastRepository_GetBroadcast_QueryError tests that the repository
// handles query errors correctly when retrieving a broadcast.
func TestBroadcastRepository_GetBroadcast_QueryError(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	repo := NewBroadcastRepository(mockWorkspaceRepo)

	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "ws123"
	broadcastID := "bc123"

	mockWorkspaceRepo.EXPECT().
		GetConnection(gomock.Any(), workspaceID).
		Return(db, nil)

	expectedErr := errors.New("database error")
	mock.ExpectQuery("SELECT").
		WithArgs(broadcastID, workspaceID).
		WillReturnError(expectedErr)

	broadcast, err := repo.GetBroadcast(ctx, workspaceID, broadcastID)
	assert.Error(t, err)
	assert.Nil(t, broadcast)
	assert.Contains(t, err.Error(), "failed to get broadcast")
	assert.NoError(t, mock.ExpectationsWereMet())
}

// TestBroadcastRepository_ListBroadcasts_DataError tests handling data fetch errors
func TestBroadcastRepository_ListBroadcasts_DataError(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	repo := NewBroadcastRepository(mockWorkspaceRepo)

	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "ws123"

	mockWorkspaceRepo.EXPECT().
		GetConnection(gomock.Any(), workspaceID).
		Return(db, nil)

	// Expect transaction begin
	mock.ExpectBegin()

	// Count query succeeds
	mock.ExpectQuery("SELECT COUNT").
		WithArgs(workspaceID).
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(5))

	// Data query fails
	expectedErr := errors.New("database error")
	mock.ExpectQuery("SELECT(.+)FROM broadcasts").
		WithArgs(workspaceID, 10, 0).
		WillReturnError(expectedErr)

	// Expect rollback
	mock.ExpectRollback()

	// Execute the method
	_, err = repo.ListBroadcasts(ctx, domain.ListBroadcastsParams{
		WorkspaceID: workspaceID,
		Limit:       10,
		Offset:      0,
	})

	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to list broadcasts")
	assert.NoError(t, mock.ExpectationsWereMet())
}

// TestBroadcastRepository_ListBroadcasts_RowsIterationError tests errors during rows iteration
func TestBroadcastRepository_ListBroadcasts_RowsIterationError(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	repo := NewBroadcastRepository(mockWorkspaceRepo)

	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "ws123"

	mockWorkspaceRepo.EXPECT().
		GetConnection(gomock.Any(), workspaceID).
		Return(db, nil)

	// Expect transaction begin
	mock.ExpectBegin()

	// Count query succeeds
	mock.ExpectQuery("SELECT COUNT").
		WithArgs(workspaceID).
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(5))

	// Setup a rows object that will return an error when we iterate
	iterationErr := errors.New("iteration error")
	rows := sqlmock.NewRows(broadcastListColumnNames).
		AddRow(broadcastRow("bc123", domain.BroadcastStatusDraft, nil)...).
		RowError(0, iterationErr) // Set error on the first row

	// Expect data query
	mock.ExpectQuery("SELECT(.+)FROM broadcasts").
		WithArgs(workspaceID, 10, 0).
		WillReturnRows(rows)

	// Expect rollback
	mock.ExpectRollback()

	// Execute the method
	_, err = repo.ListBroadcasts(ctx, domain.ListBroadcastsParams{
		WorkspaceID: workspaceID,
		Limit:       10,
		Offset:      0,
	})

	assert.Error(t, err)
	assert.Contains(t, err.Error(), "error iterating broadcast rows")
	assert.NoError(t, mock.ExpectationsWereMet())
}

// TestBroadcastRepository_ListBroadcasts_ScanError tests handling scan errors
func TestBroadcastRepository_ListBroadcasts_ScanError(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	repo := NewBroadcastRepository(mockWorkspaceRepo)

	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "ws123"

	mockWorkspaceRepo.EXPECT().
		GetConnection(gomock.Any(), workspaceID).
		Return(db, nil)

	// Expect transaction begin
	mock.ExpectBegin()

	// Count query succeeds
	mock.ExpectQuery("SELECT COUNT").
		WithArgs(workspaceID).
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(5))

	// Create invalid rows that will cause a scan error
	// Using wrong number of columns will force a scan error
	rows := sqlmock.NewRows([]string{"id", "workspace_id"}).
		AddRow("bc123", workspaceID)

	// Expect data query
	mock.ExpectQuery("SELECT(.+)FROM broadcasts").
		WithArgs(workspaceID, 10, 0).
		WillReturnRows(rows)

	// Expect rollback
	mock.ExpectRollback()

	// Execute the method
	_, err = repo.ListBroadcasts(ctx, domain.ListBroadcastsParams{
		WorkspaceID: workspaceID,
		Limit:       10,
		Offset:      0,
	})

	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to scan broadcast")
	assert.NoError(t, mock.ExpectationsWereMet())
}

// TestBroadcastRepository_ListBroadcasts_WithStatus tests listing broadcasts with status filter
func TestBroadcastRepository_ListBroadcasts_WithStatus(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	repo := NewBroadcastRepository(mockWorkspaceRepo)

	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "ws123"
	status := domain.BroadcastStatusSending

	// Setup mock expectations for workspace DB connection
	mockWorkspaceRepo.EXPECT().
		GetConnection(gomock.Any(), workspaceID).
		Return(db, nil)

	// Expect transaction begin
	mock.ExpectBegin()

	// Expect count query with status filter
	mock.ExpectQuery("SELECT COUNT").
		WithArgs(workspaceID, status).
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(2))

	// Setup mock rows
	rows := sqlmock.NewRows(broadcastListColumnNames).
		AddRow(broadcastRow("bc123", status, nil)...).
		AddRow(broadcastRow("bc456", status, nil)...)

	// Expect query with limit/offset
	mock.ExpectQuery("SELECT(.+)FROM broadcasts").
		WithArgs(workspaceID, status, 10, 0).
		WillReturnRows(rows)

	// Expect commit
	mock.ExpectCommit()

	// Execute the method
	result, err := repo.ListBroadcasts(ctx, domain.ListBroadcastsParams{
		WorkspaceID: workspaceID,
		Status:      status,
		Limit:       10,
		Offset:      0,
	})

	// Assert expectations
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, 2, result.TotalCount)
	assert.Equal(t, 2, len(result.Broadcasts))
	assert.Equal(t, "bc123", result.Broadcasts[0].ID)
	assert.Equal(t, "bc456", result.Broadcasts[1].ID)
	assert.NoError(t, mock.ExpectationsWereMet())
}

// broadcastListColumnNames are the columns scanBroadcast reads, in its order.
var broadcastListColumnNames = func() []string {
	names := strings.Split(broadcastColumns, ",")
	for i := range names {
		names[i] = strings.TrimSpace(names[i])
	}
	return names
}()

// broadcastRow is the row of a broadcast that never started, with the columns of set replaced.
func broadcastRow(id string, status domain.BroadcastStatus, set map[string]driver.Value) []driver.Value {
	now := time.Now()
	values := map[string]driver.Value{
		"id": id, "workspace_id": "ws123", "name": "Test Broadcast", "status": string(status), "commercial": true,
		"audience": []byte("{}"), "test_settings": []byte("{}"), "utm_parameters": []byte("{}"), "metadata": []byte("{}"),
		"ab_phase": string(domain.BroadcastABPhaseNone), "test_paused_seconds": 0, "audience_total": 0, "created_at": now, "updated_at": now,
	}
	for column, value := range set {
		values[column] = value
	}
	row := make([]driver.Value, len(broadcastListColumnNames))
	for i, column := range broadcastListColumnNames {
		row[i] = values[column]
	}
	return row
}

// TestBroadcastRepository_ListBroadcasts_WithStatusesAndSearch tests listing
// broadcasts filtered by multiple statuses combined with a name search.
func TestBroadcastRepository_ListBroadcasts_WithStatusesAndSearch(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	repo := NewBroadcastRepository(mockWorkspaceRepo)

	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "ws123"
	statuses := []domain.BroadcastStatus{
		domain.BroadcastStatusSending,
		domain.BroadcastStatusPaused,
	}

	mockWorkspaceRepo.EXPECT().
		GetConnection(gomock.Any(), workspaceID).
		Return(db, nil)

	mock.ExpectBegin()

	// Count query pins the full WHERE clause and placeholder numbering so a
	// future reorder / off-by-one in the dynamic builder is caught.
	mock.ExpectQuery(`SELECT COUNT\(\*\) FROM broadcasts WHERE workspace_id = \$1 AND deleted_at IS NULL AND status IN \(\$2, \$3\) AND name ILIKE \$4`).
		WithArgs(workspaceID, statuses[0], statuses[1], "%promo%").
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(1))

	rows := sqlmock.NewRows(broadcastListColumnNames).
		AddRow(broadcastRow("bc1", domain.BroadcastStatusSending, map[string]driver.Value{"name": "Promo Blast"})...)

	// Data query pins the same WHERE clause plus pagination placeholders.
	mock.ExpectQuery(`FROM broadcasts WHERE workspace_id = \$1 AND deleted_at IS NULL AND status IN \(\$2, \$3\) AND name ILIKE \$4 ORDER BY created_at DESC, id DESC LIMIT \$5 OFFSET \$6`).
		WithArgs(workspaceID, statuses[0], statuses[1], "%promo%", 10, 0).
		WillReturnRows(rows)

	mock.ExpectCommit()

	result, err := repo.ListBroadcasts(ctx, domain.ListBroadcastsParams{
		WorkspaceID: workspaceID,
		Statuses:    statuses,
		Search:      "promo",
		Limit:       10,
		Offset:      0,
	})

	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, 1, result.TotalCount)
	require.Len(t, result.Broadcasts, 1)
	assert.Equal(t, "bc1", result.Broadcasts[0].ID)
	assert.NoError(t, mock.ExpectationsWereMet())
}

// TestBroadcastRepository_ListBroadcasts_SearchOnly tests listing broadcasts
// filtered by a name search with no status filter (verifies placeholder math).
func TestBroadcastRepository_ListBroadcasts_SearchOnly(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	repo := NewBroadcastRepository(mockWorkspaceRepo)

	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "ws123"

	mockWorkspaceRepo.EXPECT().
		GetConnection(gomock.Any(), workspaceID).
		Return(db, nil)

	mock.ExpectBegin()

	// Special LIKE characters in the term must be escaped before binding, and
	// the search-only path must use $2 (no status placeholders before it).
	mock.ExpectQuery(`SELECT COUNT\(\*\) FROM broadcasts WHERE workspace_id = \$1 AND deleted_at IS NULL AND name ILIKE \$2`).
		WithArgs(workspaceID, `%50\% off%`).
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(1))

	rows := sqlmock.NewRows(broadcastListColumnNames).
		AddRow(broadcastRow("bc1", domain.BroadcastStatusDraft, map[string]driver.Value{"name": "50% off sale"})...)

	mock.ExpectQuery(`FROM broadcasts WHERE workspace_id = \$1 AND deleted_at IS NULL AND name ILIKE \$2 ORDER BY created_at DESC, id DESC LIMIT \$3 OFFSET \$4`).
		WithArgs(workspaceID, `%50\% off%`, 25, 0).
		WillReturnRows(rows)

	mock.ExpectCommit()

	result, err := repo.ListBroadcasts(ctx, domain.ListBroadcastsParams{
		WorkspaceID: workspaceID,
		Search:      "50% off",
		Limit:       25,
		Offset:      0,
	})

	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, 1, result.TotalCount)
	require.Len(t, result.Broadcasts, 1)
	assert.Equal(t, "bc1", result.Broadcasts[0].ID)
	assert.NoError(t, mock.ExpectationsWereMet())
}

// TestEscapeLikePattern verifies the LIKE/ILIKE special-character escaping.
func TestEscapeLikePattern(t *testing.T) {
	assert.Equal(t, "plain", escapeLikePattern("plain"))
	assert.Equal(t, `50\% off`, escapeLikePattern("50% off"))
	assert.Equal(t, `a\_b`, escapeLikePattern("a_b"))
	assert.Equal(t, `back\\slash`, escapeLikePattern(`back\slash`))
	assert.Equal(t, `\\\%\_`, escapeLikePattern(`\%_`))
}

// TestBroadcastRepository_GetBroadcast_WithDataFeed tests that the repository
// correctly handles broadcasts with DataFeed settings.
func TestBroadcastRepository_GetBroadcast_WithDataFeed(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	repo := NewBroadcastRepository(mockWorkspaceRepo)

	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "ws123"
	broadcastID := "bc123"

	mockWorkspaceRepo.EXPECT().
		GetConnection(gomock.Any(), workspaceID).
		Return(db, nil)

	// Create mock rows with consolidated DataFeed data
	dataFeedJSON := []byte(`{"global_feed":{"enabled":true,"url":"https://api.example.com/feed","headers":[]},"global_feed_data":{"products":[{"id":"1","name":"Product A"}]},"global_feed_fetched_at":"2024-01-15T10:00:00Z"}`)

	rows := sqlmock.NewRows(broadcastListColumnNames).
		AddRow(broadcastRow(broadcastID, domain.BroadcastStatusDraft, map[string]driver.Value{"data_feed": dataFeedJSON})...)

	mock.ExpectQuery("SELECT").
		WithArgs(broadcastID, workspaceID).
		WillReturnRows(rows)

	broadcast, err := repo.GetBroadcast(ctx, workspaceID, broadcastID)
	assert.NoError(t, err)
	assert.NotNil(t, broadcast)
	assert.Equal(t, broadcastID, broadcast.ID)

	// Verify DataFeed settings
	assert.NotNil(t, broadcast.DataFeed, "DataFeed should not be nil when data exists")
	assert.NotNil(t, broadcast.DataFeed.GlobalFeed, "GlobalFeed should not be nil when data exists")
	assert.True(t, broadcast.DataFeed.GlobalFeed.Enabled)
	assert.Equal(t, "https://api.example.com/feed", broadcast.DataFeed.GlobalFeed.URL)

	// Verify GlobalFeedData
	assert.NotNil(t, broadcast.DataFeed.GlobalFeedData, "GlobalFeedData should not be nil when data exists")
	products, ok := broadcast.DataFeed.GlobalFeedData["products"]
	assert.True(t, ok, "Should have products key in GlobalFeedData")
	assert.NotNil(t, products)

	// Verify GlobalFeedFetchedAt
	assert.NotNil(t, broadcast.DataFeed.GlobalFeedFetchedAt, "GlobalFeedFetchedAt should not be nil when set")
	assert.NoError(t, mock.ExpectationsWereMet())
}

// TestBroadcastRepository_CreateBroadcast_WithDataFeed tests successful creation of a broadcast with DataFeed settings
func TestBroadcastRepository_CreateBroadcast_WithDataFeed(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	repo := NewBroadcastRepository(mockWorkspaceRepo)

	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "ws123"

	fetchedAt := time.Now()
	testBroadcast := &domain.Broadcast{
		ID:          "bc123",
		WorkspaceID: workspaceID,
		Name:        "Test Broadcast with DataFeed",
		Status:      domain.BroadcastStatusDraft,
		DataFeed: &domain.DataFeedSettings{
			GlobalFeed: &domain.GlobalFeedSettings{
				Enabled: true,
				URL:     "https://api.example.com/feed",
				Headers: []domain.DataFeedHeader{},
			},
			GlobalFeedData: domain.MapOfAny{
				"products": []interface{}{
					map[string]interface{}{"id": "1", "name": "Product A"},
				},
			},
			GlobalFeedFetchedAt: &fetchedAt,
		},
	}

	mockWorkspaceRepo.EXPECT().
		GetConnection(gomock.Any(), workspaceID).
		Return(db, nil)

	// Expect transaction begin
	mock.ExpectBegin()

	// Use AnyArg() matcher since the broadcast will have timestamps added
	mock.ExpectExec("INSERT INTO broadcasts").
		WithArgs(
			testBroadcast.ID, testBroadcast.WorkspaceID, testBroadcast.Name, testBroadcast.Status, testBroadcast.Commercial,
			sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), // audience, test_settings, utm_parameters, metadata
			testBroadcast.DataFeed, "", // data_feed, tracking_mode
			sqlmock.AnyArg(), sqlmock.AnyArg(), // created_at, updated_at
		).
		WillReturnResult(sqlmock.NewResult(1, 1))

	// Expect transaction commit
	mock.ExpectCommit()

	err = repo.CreateBroadcast(ctx, testBroadcast)
	assert.NoError(t, err)
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestBroadcastRepository_TrackingModeRoundTrip(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()
	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	repo := NewBroadcastRepository(mockWorkspaceRepo)

	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), "ws123").Return(db, nil).AnyTimes()

	t.Run("an empty mode is stored as NULL", func(t *testing.T) {
		mock.ExpectBegin()
		mock.ExpectExec(`NULLIF\(\$11, ''\)`).WillReturnResult(sqlmock.NewResult(1, 1))
		mock.ExpectCommit()
		require.NoError(t, repo.CreateBroadcast(context.Background(), &domain.Broadcast{ID: "bc1", WorkspaceID: "ws123", Name: "n", Status: domain.BroadcastStatusDraft}))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("the mode is read back", func(t *testing.T) {
		rows := sqlmock.NewRows(broadcastListColumnNames).AddRow(broadcastRow("bc1", domain.BroadcastStatusDraft, map[string]driver.Value{"tracking_mode": domain.BroadcastTrackingModeNoTracking})...)
		mock.ExpectQuery(`tracking_mode FROM broadcasts`).WithArgs("bc1", "ws123").WillReturnRows(rows)
		b, err := repo.GetBroadcast(context.Background(), "ws123", "bc1")
		require.NoError(t, err)
		assert.Equal(t, domain.BroadcastTrackingModeNoTracking, b.TrackingMode)
	})
}

// started_after and the status counts: the count query keeps every filter but the status
// one, numbers its own placeholders, and runs before the data query.
func TestBroadcastRepository_ListBroadcasts_StatusCountsAndStartedAfter(t *testing.T) {
	ctx := context.Background()
	workspaceID := "ws123"
	startedAfter := time.Date(2026, 10, 13, 0, 0, 0, 0, time.UTC)

	setup := func(t *testing.T) (domain.BroadcastRepository, sqlmock.Sqlmock) {
		ctrl := gomock.NewController(t)
		mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), workspaceID).Return(db, nil)
		return NewBroadcastRepository(mockWorkspaceRepo), mock
	}

	t.Run("every filter combined, counts without the status filter", func(t *testing.T) {
		repo, mock := setup(t)
		mock.ExpectBegin()
		mock.ExpectQuery(`^SELECT COUNT\(\*\) FROM broadcasts WHERE workspace_id = \$1 AND deleted_at IS NULL AND status IN \(\$2\) AND name ILIKE \$3 AND started_at >= \$4$`).
			WithArgs(workspaceID, domain.BroadcastStatusCompleted, "%promo%", startedAfter).
			WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(2))
		mock.ExpectQuery(`^SELECT status, COUNT\(\*\) FROM broadcasts WHERE workspace_id = \$1 AND deleted_at IS NULL AND name ILIKE \$2 AND started_at >= \$3 GROUP BY status$`).
			WithArgs(workspaceID, "%promo%", startedAfter).
			WillReturnRows(sqlmock.NewRows([]string{"status", "count"}).AddRow("completed", 2).AddRow("paused", 1))
		mock.ExpectQuery(`FROM broadcasts WHERE workspace_id = \$1 AND deleted_at IS NULL AND status IN \(\$2\) AND name ILIKE \$3 AND started_at >= \$4 ORDER BY created_at DESC, id DESC LIMIT \$5 OFFSET \$6`).
			WithArgs(workspaceID, domain.BroadcastStatusCompleted, "%promo%", startedAfter, 10, 0).
			WillReturnRows(sqlmock.NewRows(broadcastListColumnNames))
		mock.ExpectCommit()

		result, err := repo.ListBroadcasts(ctx, domain.ListBroadcastsParams{
			WorkspaceID: workspaceID, Statuses: []domain.BroadcastStatus{domain.BroadcastStatusCompleted},
			Search: "promo", StartedAfter: &startedAfter, WithStatusCounts: true, Limit: 10,
		})
		require.NoError(t, err)
		assert.Equal(t, map[domain.BroadcastStatus]int{domain.BroadcastStatusCompleted: 2, domain.BroadcastStatusPaused: 1}, result.StatusCounts)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("started_after alone", func(t *testing.T) {
		repo, mock := setup(t)
		mock.ExpectBegin()
		mock.ExpectQuery(`^SELECT COUNT\(\*\) FROM broadcasts WHERE workspace_id = \$1 AND deleted_at IS NULL AND started_at >= \$2$`).
			WithArgs(workspaceID, startedAfter).
			WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(0))
		mock.ExpectQuery(`FROM broadcasts WHERE workspace_id = \$1 AND deleted_at IS NULL AND started_at >= \$2 ORDER BY created_at DESC, id DESC LIMIT \$3 OFFSET \$4`).
			WithArgs(workspaceID, startedAfter, 10, 0).
			WillReturnRows(sqlmock.NewRows(broadcastListColumnNames))
		mock.ExpectCommit()

		result, err := repo.ListBroadcasts(ctx, domain.ListBroadcastsParams{WorkspaceID: workspaceID, StartedAfter: &startedAfter, Limit: 10})
		require.NoError(t, err)
		assert.Nil(t, result.StatusCounts, "no count query without WithStatusCounts")
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("no broadcast: an empty map, not nil", func(t *testing.T) {
		repo, mock := setup(t)
		mock.ExpectBegin()
		mock.ExpectQuery(`^SELECT COUNT\(\*\) FROM broadcasts WHERE workspace_id = \$1 AND deleted_at IS NULL$`).
			WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(0))
		mock.ExpectQuery(`^SELECT status, COUNT\(\*\) FROM broadcasts WHERE workspace_id = \$1 AND deleted_at IS NULL GROUP BY status$`).
			WillReturnRows(sqlmock.NewRows([]string{"status", "count"}))
		mock.ExpectQuery(`ORDER BY created_at DESC`).WillReturnRows(sqlmock.NewRows(broadcastListColumnNames))
		mock.ExpectCommit()

		result, err := repo.ListBroadcasts(ctx, domain.ListBroadcastsParams{WorkspaceID: workspaceID, WithStatusCounts: true, Limit: 10})
		require.NoError(t, err)
		assert.NotNil(t, result.StatusCounts)
		assert.Empty(t, result.StatusCounts)
	})

	t.Run("count query error returned", func(t *testing.T) {
		repo, mock := setup(t)
		mock.ExpectBegin()
		mock.ExpectQuery(`^SELECT COUNT\(\*\)`).WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(0))
		mock.ExpectQuery(`^SELECT status, COUNT\(\*\)`).WillReturnError(errors.New("boom"))
		mock.ExpectRollback()

		_, err := repo.ListBroadcasts(ctx, domain.ListBroadcastsParams{WorkspaceID: workspaceID, WithStatusCounts: true, Limit: 10})
		require.ErrorContains(t, err, "boom")
	})
}
