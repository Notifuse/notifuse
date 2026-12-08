package repository

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	"github.com/golang/mock/gomock"
	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const timelineContactID = "0198c0de-0000-7000-8000-00000000000a"

func TestContactTimelineRepository_List(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	repo := NewContactTimelineRepository(mockWorkspaceRepo)

	ctx := context.Background()
	workspaceID := "ws123"
	email := "user@example.com"
	limit := 50

	t.Run("Success - List timeline entries", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		now := time.Now()
		dbNow := time.Now()
		entityData1 := []byte(`{"email":"user@example.com","first_name":"John","last_name":"Doe"}`)
		entityData2 := []byte(`{"email":"user@example.com","first_name":"Jane","last_name":"Doe"}`)

		rows := sqlmock.NewRows([]string{"id", "contact_id", "email", "operation", "entity_type", "kind", "changes", "entity_id", "created_at", "db_created_at", "entity_data"}).
			AddRow("entry1", timelineContactID, email, "insert", "contact", "insert_contact", nil, nil, now, dbNow, entityData1).
			AddRow("entry2", timelineContactID, email, "update", "contact", "update_contact", []byte(`{"first_name":{"old":"John","new":"Jane"}}`), nil, now.Add(-1*time.Hour), dbNow.Add(-1*time.Hour), entityData2)

		mock.ExpectQuery("SELECT(.+)FROM contact_timeline ct(.+)").
			WithArgs(email, sqlmock.AnyArg()).
			WillReturnRows(rows)

		entries, nextCursor, err := repo.List(ctx, workspaceID, nil, email, limit, nil, domain.TimelineEntityTypeFilter{})

		require.NoError(t, err)
		assert.Len(t, entries, 2)
		assert.Nil(t, nextCursor)
		assert.Equal(t, "entry1", entries[0].ID)
		assert.Equal(t, "insert", entries[0].Operation)
		assert.Nil(t, entries[0].Changes)
		assert.NotNil(t, entries[0].EntityData)
		assert.Equal(t, "John", entries[0].EntityData["first_name"])
		assert.Equal(t, "entry2", entries[1].ID)
		assert.Equal(t, "update", entries[1].Operation)
		assert.NotNil(t, entries[1].Changes)
		assert.NotNil(t, entries[1].EntityData)
		assert.Equal(t, "Jane", entries[1].EntityData["first_name"])
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("Success - List with cursor pagination", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		cursorTime := time.Now().Add(-1 * time.Hour)
		cursorID := "entry1"
		cursorStr := base64.StdEncoding.EncodeToString([]byte(fmt.Sprintf("%s|%s", cursorTime.Format(time.RFC3339Nano), cursorID)))

		entityData := []byte(`{"email":"user@example.com","first_name":"Jane","last_name":"Doe"}`)
		dbNow := time.Now()
		rows := sqlmock.NewRows([]string{"id", "contact_id", "email", "operation", "entity_type", "kind", "changes", "entity_id", "created_at", "db_created_at", "entity_data"}).
			AddRow("entry2", timelineContactID, email, "update", "contact", "update_contact", []byte(`{"first_name":{"old":"John","new":"Jane"}}`), nil, cursorTime.Add(-1*time.Minute), dbNow, entityData)

		// The query uses email, cursorTime (twice for the OR condition), cursorID, and limit
		mock.ExpectQuery("SELECT(.+)FROM contact_timeline ct(.+)").
			WithArgs(email, sqlmock.AnyArg(), sqlmock.AnyArg(), cursorID, sqlmock.AnyArg()).
			WillReturnRows(rows)

		entries, nextCursor, err := repo.List(ctx, workspaceID, nil, email, limit, &cursorStr, domain.TimelineEntityTypeFilter{})

		require.NoError(t, err)
		assert.Len(t, entries, 1)
		assert.Nil(t, nextCursor)
		assert.Equal(t, "entry2", entries[0].ID)
		assert.NotNil(t, entries[0].EntityData)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("Success - List with next cursor", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		now := time.Now()
		dbNow := time.Now()
		entityData := []byte(`{"email":"user@example.com","first_name":"Test","last_name":"User"}`)
		// Return limit + 1 entries to trigger next cursor
		rows := sqlmock.NewRows([]string{"id", "contact_id", "email", "operation", "entity_type", "kind", "changes", "entity_id", "created_at", "db_created_at", "entity_data"})
		for i := 0; i <= 10; i++ {
			rows.AddRow(fmt.Sprintf("entry%d", i), timelineContactID, email, "insert", "contact", "insert_contact", nil, nil, now.Add(-time.Duration(i)*time.Hour), dbNow.Add(-time.Duration(i)*time.Hour), entityData)
		}

		mock.ExpectQuery("SELECT(.+)FROM contact_timeline ct(.+)").
			WithArgs(email, sqlmock.AnyArg()).
			WillReturnRows(rows)

		entries, nextCursor, err := repo.List(ctx, workspaceID, nil, email, 10, nil, domain.TimelineEntityTypeFilter{})

		require.NoError(t, err)
		assert.Len(t, entries, 10) // Should return only 10, not 11
		assert.NotNil(t, nextCursor)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("Success - List with entity_id", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		listID := "list123"
		now := time.Now()
		dbNow := time.Now()
		entityData := []byte(`{"id":"list123","name":"Test List","status":"active"}`)
		rows := sqlmock.NewRows([]string{"id", "contact_id", "email", "operation", "entity_type", "kind", "changes", "entity_id", "created_at", "db_created_at", "entity_data"}).
			AddRow("entry1", timelineContactID, email, "insert", "contact_list", "insert_contact_list", []byte(`{"list_id":{"new":"list123"},"status":{"new":"active"}}`), listID, now, dbNow, entityData)

		mock.ExpectQuery("SELECT(.+)FROM contact_timeline ct(.+)").
			WithArgs(email, sqlmock.AnyArg()).
			WillReturnRows(rows)

		entries, nextCursor, err := repo.List(ctx, workspaceID, nil, email, limit, nil, domain.TimelineEntityTypeFilter{})

		require.NoError(t, err)
		assert.Len(t, entries, 1)
		assert.Nil(t, nextCursor)
		assert.Equal(t, "contact_list", entries[0].EntityType)
		assert.NotNil(t, entries[0].EntityID)
		assert.Equal(t, "list123", *entries[0].EntityID)
		assert.NotNil(t, entries[0].EntityData)
		assert.Equal(t, "Test List", entries[0].EntityData["name"])
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("Success - Empty result", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		rows := sqlmock.NewRows([]string{"id", "contact_id", "email", "operation", "entity_type", "kind", "changes", "entity_id", "created_at", "db_created_at", "entity_data"})

		mock.ExpectQuery("SELECT(.+)FROM contact_timeline ct(.+)").
			WithArgs(email, sqlmock.AnyArg()).
			WillReturnRows(rows)

		entries, nextCursor, err := repo.List(ctx, workspaceID, nil, email, limit, nil, domain.TimelineEntityTypeFilter{})

		require.NoError(t, err)
		assert.NotNil(t, entries, "an empty list, which the API sends as [] rather than null")
		assert.Empty(t, entries)
		assert.Nil(t, nextCursor)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("Success - Applies default limit", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		rows := sqlmock.NewRows([]string{"id", "contact_id", "email", "operation", "entity_type", "kind", "changes", "entity_id", "created_at", "db_created_at", "entity_data"})

		mock.ExpectQuery("SELECT(.+)FROM contact_timeline ct(.+)").
			WithArgs(email, sqlmock.AnyArg()).
			WillReturnRows(rows)

		// Pass 0 limit, should default to 50
		entries, nextCursor, err := repo.List(ctx, workspaceID, nil, email, 0, nil, domain.TimelineEntityTypeFilter{})

		require.NoError(t, err)
		assert.Empty(t, entries)
		assert.Nil(t, nextCursor)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("Success - Caps limit at 100", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		rows := sqlmock.NewRows([]string{"id", "contact_id", "email", "operation", "entity_type", "kind", "changes", "entity_id", "created_at", "db_created_at", "entity_data"})

		mock.ExpectQuery("SELECT(.+)FROM contact_timeline ct(.+)").
			WithArgs(email, sqlmock.AnyArg()).
			WillReturnRows(rows)

		// Pass 150 limit, should be capped at 100
		entries, nextCursor, err := repo.List(ctx, workspaceID, nil, email, 150, nil, domain.TimelineEntityTypeFilter{})

		require.NoError(t, err)
		assert.Empty(t, entries)
		assert.Nil(t, nextCursor)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("Error - Failed to get workspace connection", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(nil, assert.AnError)

		entries, nextCursor, err := repo.List(ctx, workspaceID, nil, email, limit, nil, domain.TimelineEntityTypeFilter{})

		assert.Error(t, err)
		assert.Nil(t, entries)
		assert.Nil(t, nextCursor)
		assert.Contains(t, err.Error(), "failed to get workspace connection")
	})

	t.Run("Error - Invalid cursor", func(t *testing.T) {
		db, _, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		invalidCursor := "invalid-cursor!!!"

		entries, nextCursor, err := repo.List(ctx, workspaceID, nil, email, limit, &invalidCursor, domain.TimelineEntityTypeFilter{})

		assert.Error(t, err)
		assert.Nil(t, entries)
		assert.Nil(t, nextCursor)
		assert.Contains(t, err.Error(), "invalid cursor")
	})

	t.Run("Error - Invalid cursor format", func(t *testing.T) {
		db, _, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		// Valid base64 but wrong format (missing pipe separator)
		invalidCursor := base64.StdEncoding.EncodeToString([]byte("no-pipe-separator"))

		entries, nextCursor, err := repo.List(ctx, workspaceID, nil, email, limit, &invalidCursor, domain.TimelineEntityTypeFilter{})

		assert.Error(t, err)
		assert.Nil(t, entries)
		assert.Nil(t, nextCursor)
		assert.Contains(t, err.Error(), "invalid cursor format")
	})

	t.Run("Error - Query execution failed", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		mock.ExpectQuery("SELECT(.+)FROM contact_timeline ct(.+)").
			WithArgs(email, sqlmock.AnyArg()).
			WillReturnError(sql.ErrConnDone)

		entries, nextCursor, err := repo.List(ctx, workspaceID, nil, email, limit, nil, domain.TimelineEntityTypeFilter{})

		assert.Error(t, err)
		assert.Nil(t, entries)
		assert.Nil(t, nextCursor)
		assert.Contains(t, err.Error(), "failed to query timeline")
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("Error - Row scan failed", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		// Return wrong number of columns
		rows := sqlmock.NewRows([]string{"id", "email"}).
			AddRow("entry1", email)

		mock.ExpectQuery("SELECT(.+)FROM contact_timeline ct(.+)").
			WithArgs(email, sqlmock.AnyArg()).
			WillReturnRows(rows)

		entries, nextCursor, err := repo.List(ctx, workspaceID, nil, email, limit, nil, domain.TimelineEntityTypeFilter{})

		assert.Error(t, err)
		assert.Nil(t, entries)
		assert.Nil(t, nextCursor)
		assert.Contains(t, err.Error(), "failed to scan timeline entry")
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("Error - Invalid JSON in changes field", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		now := time.Now()
		dbNow := time.Now()
		rows := sqlmock.NewRows([]string{"id", "contact_id", "email", "operation", "entity_type", "kind", "changes", "entity_id", "created_at", "db_created_at", "entity_data"}).
			AddRow("entry1", timelineContactID, email, "update", "contact", "update_contact", []byte(`{invalid json}`), nil, now, dbNow, nil)

		mock.ExpectQuery("SELECT(.+)FROM contact_timeline ct(.+)").
			WithArgs(email, sqlmock.AnyArg()).
			WillReturnRows(rows)

		entries, nextCursor, err := repo.List(ctx, workspaceID, nil, email, limit, nil, domain.TimelineEntityTypeFilter{})

		assert.Error(t, err)
		assert.Nil(t, entries)
		assert.Nil(t, nextCursor)
		assert.Contains(t, err.Error(), "failed to parse changes JSON")
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("Error - Invalid JSON in entity_data field", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		now := time.Now()
		dbNow := time.Now()
		rows := sqlmock.NewRows([]string{"id", "contact_id", "email", "operation", "entity_type", "kind", "changes", "entity_id", "created_at", "db_created_at", "entity_data"}).
			AddRow("entry1", timelineContactID, email, "insert", "contact", "insert_contact", nil, nil, now, dbNow, []byte(`{invalid json}`))

		mock.ExpectQuery("SELECT(.+)FROM contact_timeline ct(.+)").
			WithArgs(email, sqlmock.AnyArg()).
			WillReturnRows(rows)

		entries, nextCursor, err := repo.List(ctx, workspaceID, nil, email, limit, nil, domain.TimelineEntityTypeFilter{})

		assert.Error(t, err)
		assert.Nil(t, entries)
		assert.Nil(t, nextCursor)
		assert.Contains(t, err.Error(), "failed to parse entity data JSON")
		assert.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestNewContactTimelineRepository(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)

	repo := NewContactTimelineRepository(mockWorkspaceRepo)

	assert.NotNil(t, repo)
	assert.IsType(t, &ContactTimelineRepository{}, repo)
}

func TestEncodeCursor(t *testing.T) {
	timestamp := time.Date(2025, 10, 2, 12, 0, 0, 0, time.UTC)
	id := "entry123"

	cursor := encodeCursor(timestamp, id)

	// Decode and verify
	decoded, err := base64.StdEncoding.DecodeString(cursor)
	require.NoError(t, err)

	expected := fmt.Sprintf("%s|%s", timestamp.Format(time.RFC3339Nano), id)
	assert.Equal(t, expected, string(decoded))
}

func TestDecodeCursor(t *testing.T) {
	t.Run("Success - Valid cursor", func(t *testing.T) {
		timestamp := time.Date(2025, 10, 2, 12, 0, 0, 0, time.UTC)
		id := "entry123"
		cursorData := fmt.Sprintf("%s|%s", timestamp.Format(time.RFC3339Nano), id)
		cursor := base64.StdEncoding.EncodeToString([]byte(cursorData))

		decoded, err := decodeCursor(cursor)

		require.NoError(t, err)
		assert.Equal(t, cursorData, decoded)
	})

	t.Run("Error - Invalid base64", func(t *testing.T) {
		invalidCursor := "not-valid-base64!!!"

		decoded, err := decodeCursor(invalidCursor)

		assert.Error(t, err)
		assert.Empty(t, decoded)
	})
}

func TestParseJSON(t *testing.T) {
	t.Run("Success - Valid JSON", func(t *testing.T) {
		jsonData := []byte(`{"field":"value"}`)
		var result map[string]interface{}

		err := parseJSON(jsonData, &result)

		require.NoError(t, err)
		assert.Equal(t, "value", result["field"])
	})

	t.Run("Success - Empty data", func(t *testing.T) {
		var result map[string]interface{}

		err := parseJSON([]byte{}, &result)

		require.NoError(t, err)
	})

	t.Run("Error - Invalid JSON", func(t *testing.T) {
		jsonData := []byte(`{invalid}`)
		var result map[string]interface{}

		err := parseJSON(jsonData, &result)

		assert.Error(t, err)
	})
}

func TestContactTimelineRepository_DeleteForEmail(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	repo := NewContactTimelineRepository(mockWorkspaceRepo)

	ctx := context.Background()
	workspaceID := "ws123"
	email := "user@example.com"

	t.Run("Success - Delete timeline entries", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		mock.ExpectExec("DELETE FROM contact_timeline").
			WithArgs(email).
			WillReturnResult(sqlmock.NewResult(0, 5)) // 5 rows deleted

		err = repo.DeleteForEmail(ctx, workspaceID, email)

		require.NoError(t, err)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("Success - No entries to delete", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		mock.ExpectExec("DELETE FROM contact_timeline").
			WithArgs(email).
			WillReturnResult(sqlmock.NewResult(0, 0)) // 0 rows deleted

		err = repo.DeleteForEmail(ctx, workspaceID, email)

		require.NoError(t, err)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("Error - Failed to get workspace connection", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(nil, assert.AnError)

		err := repo.DeleteForEmail(ctx, workspaceID, email)

		assert.Error(t, err)
		assert.Contains(t, err.Error(), "failed to get workspace connection")
	})

	t.Run("Error - Delete query failed", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		mock.ExpectExec("DELETE FROM contact_timeline").
			WithArgs(email).
			WillReturnError(sql.ErrConnDone)

		err = repo.DeleteForEmail(ctx, workspaceID, email)

		assert.Error(t, err)
		assert.Contains(t, err.Error(), "failed to delete timeline entries")
		assert.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestContactTimelineRepository_List_EntityTypeFilter(t *testing.T) {
	ctx := context.Background()
	columns := []string{"id", "contact_id", "email", "operation", "entity_type", "kind", "changes", "entity_id", "created_at", "db_created_at", "entity_data"}
	run := func(t *testing.T, filter domain.TimelineEntityTypeFilter, cursor *string, pattern string, args ...driver.Value) {
		t.Helper()
		ctrl := gomock.NewController(t)
		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		workspaceRepo.EXPECT().GetConnection(ctx, "ws").Return(db, nil)
		// The query is multi-line: any run of whitespace matches a space of the pattern.
		mock.ExpectQuery(strings.ReplaceAll(pattern, " ", `\s+`)).WithArgs(args...).WillReturnRows(sqlmock.NewRows(columns))

		_, _, err = NewContactTimelineRepository(workspaceRepo).List(ctx, "ws", nil, "a@example.com", 20, cursor, filter)
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	}

	t.Run("Only keeps the listed types", func(t *testing.T) {
		run(t, domain.TimelineEntityTypeFilter{Only: []string{"contact", "message_history"}}, nil,
			regexp.QuoteMeta(`WHERE ct.contact_id = (SELECT designated.id FROM contacts designated WHERE designated.email = $1) AND ct.entity_type = ANY($2) ORDER BY ct.created_at DESC, ct.id DESC LIMIT $3`),
			"a@example.com", pq.StringArray{"contact", "message_history"}, 21)
	})

	t.Run("Except drops the listed types", func(t *testing.T) {
		run(t, domain.TimelineEntityTypeFilter{Except: []string{"web_session", "web_page"}}, nil,
			regexp.QuoteMeta(`WHERE ct.contact_id = (SELECT designated.id FROM contacts designated WHERE designated.email = $1) AND ct.entity_type <> ALL($2) ORDER BY`),
			"a@example.com", pq.StringArray{"web_session", "web_page"}, 21)
	})

	t.Run("no filter adds no condition", func(t *testing.T) {
		run(t, domain.TimelineEntityTypeFilter{}, nil,
			regexp.QuoteMeta(`WHERE ct.contact_id = (SELECT designated.id FROM contacts designated WHERE designated.email = $1) ORDER BY ct.created_at DESC, ct.id DESC LIMIT $2`),
			"a@example.com", 21)
	})

	t.Run("the cursor condition follows the filter", func(t *testing.T) {
		at := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
		cursor := encodeCursor(at, "e9")
		run(t, domain.TimelineEntityTypeFilter{Only: []string{"contact"}}, &cursor,
			regexp.QuoteMeta(`WHERE ct.contact_id = (SELECT designated.id FROM contacts designated WHERE designated.email = $1) AND ct.entity_type = ANY($2) AND (ct.created_at < $3 OR (ct.created_at = $4 AND ct.id < $5)) ORDER BY ct.created_at DESC, ct.id DESC LIMIT $6`),
			"a@example.com", pq.StringArray{"contact"}, at, at, "e9", 21)
	})
}

func TestContactTimelineRepository_List_DecryptsMessageData(t *testing.T) {
	ctx := context.Background()
	const secretKey = "timeline-test-secret-key"
	columns := []string{"id", "contact_id", "email", "operation", "entity_type", "kind", "changes", "entity_id", "created_at", "db_created_at", "entity_data"}

	// The data as message history stores it: encrypted at rest.
	stored, err := encryptMessageData(domain.MessageData{
		Data:     map[string]interface{}{"contact": map[string]interface{}{"first_name": "Mary"}},
		Metadata: map[string]interface{}{"source": "automation"},
	}, secretKey)
	require.NoError(t, err)
	messageEntity := func(messageData interface{}) []byte {
		raw, err := json.Marshal(map[string]interface{}{"id": "m1", "template_id": "welcome", "message_data": messageData})
		require.NoError(t, err)
		return raw
	}

	// keyLoader yields key (or err) and counts its calls.
	type keyLoader struct {
		calls int
		key   string
		err   error
	}
	loader := func(l *keyLoader) domain.TimelineSecretKeyLoader {
		return func(context.Context) (string, error) {
			l.calls++
			return l.key, l.err
		}
	}
	list := func(t *testing.T, load domain.TimelineSecretKeyLoader, rows *sqlmock.Rows) []*domain.ContactTimelineEntry {
		t.Helper()
		ctrl := gomock.NewController(t)
		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		workspaceRepo.EXPECT().GetConnection(ctx, "ws").Return(db, nil)
		mock.ExpectQuery("SELECT(.+)FROM contact_timeline ct(.+)").WillReturnRows(rows)
		entries, _, err := NewContactTimelineRepository(workspaceRepo).List(ctx, "ws", load, "a@example.com", 20, nil, domain.TimelineEntityTypeFilter{})
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
		return entries
	}
	now := time.Now()

	t.Run("a message's data comes decrypted, as messages.list gives it, with one key load per page", func(t *testing.T) {
		keys := &keyLoader{key: secretKey}
		entries := list(t, loader(keys), sqlmock.NewRows(columns).
			AddRow("e1", timelineContactID, "a@example.com", "insert", "message_history", "insert_message_history", nil, "m1", now, now, messageEntity(stored)).
			AddRow("e2", timelineContactID, "a@example.com", "insert", "message_history", "insert_message_history", nil, "m1", now, now, messageEntity(stored)))
		require.Len(t, entries, 2)
		assert.Equal(t, 1, keys.calls)
		assert.Equal(t, entries[0].EntityData["message_data"], entries[1].EntityData["message_data"])
		assert.Equal(t, map[string]interface{}{
			"data":     map[string]interface{}{"contact": map[string]interface{}{"first_name": "Mary"}},
			"metadata": map[string]interface{}{"source": "automation"},
		}, entries[0].EntityData["message_data"])
		assert.Equal(t, "welcome", entries[0].EntityData["template_id"])
	})

	t.Run("data stored before encryption is kept as it is", func(t *testing.T) {
		plain := map[string]interface{}{"data": map[string]interface{}{"name": "Ann"}}
		keys := &keyLoader{key: secretKey}
		entries := list(t, loader(keys), sqlmock.NewRows(columns).
			AddRow("e1", timelineContactID, "a@example.com", "insert", "message_history", "insert_message_history", nil, "m1", now, now, messageEntity(plain)).
			AddRow("e2", timelineContactID, "a@example.com", "insert", "contact", "insert_contact", nil, nil, now, now, []byte(`{"email":"a@example.com"}`)))
		assert.Equal(t, plain, entries[0].EntityData["message_data"])
		assert.Equal(t, 0, keys.calls, "nothing to decrypt: the workspace key is not loaded")
	})

	t.Run("data that cannot be decrypted is left out, not shown encrypted, and the timeline still answers", func(t *testing.T) {
		entries := list(t, loader(&keyLoader{key: "another-key"}), sqlmock.NewRows(columns).
			AddRow("e1", timelineContactID, "a@example.com", "insert", "message_history", "insert_message_history", nil, "m1", now, now, messageEntity(stored)).
			AddRow("e2", timelineContactID, "a@example.com", "insert", "contact", "insert_contact", nil, nil, now, now, []byte(`{"email":"a@example.com"}`)))
		require.Len(t, entries, 2)
		_, present := entries[0].EntityData["message_data"]
		assert.False(t, present)
		assert.Equal(t, "welcome", entries[0].EntityData["template_id"])
	})

	t.Run("a key that cannot be loaded leaves the messages' data out, and the timeline still answers", func(t *testing.T) {
		keys := &keyLoader{err: assert.AnError}
		entries := list(t, loader(keys), sqlmock.NewRows(columns).
			AddRow("e1", timelineContactID, "a@example.com", "insert", "message_history", "insert_message_history", nil, "m1", now, now, messageEntity(stored)).
			AddRow("e2", timelineContactID, "a@example.com", "insert", "message_history", "insert_message_history", nil, "m1", now, now, messageEntity(stored)).
			AddRow("e3", timelineContactID, "a@example.com", "insert", "contact", "insert_contact", nil, nil, now, now, []byte(`{"email":"a@example.com"}`)))
		require.Len(t, entries, 3)
		for _, entry := range entries[:2] {
			_, present := entry.EntityData["message_data"]
			assert.False(t, present)
			assert.Equal(t, "welcome", entry.EntityData["template_id"])
		}
		assert.Equal(t, 1, keys.calls, "a failed load is not retried for every entry")
	})

	t.Run("no loader: encrypted data is left out rather than shown encrypted", func(t *testing.T) {
		entries := list(t, nil, sqlmock.NewRows(columns).
			AddRow("e1", timelineContactID, "a@example.com", "insert", "message_history", "insert_message_history", nil, "m1", now, now, messageEntity(stored)))
		_, present := entries[0].EntityData["message_data"]
		assert.False(t, present)
	})
}

// An entry belongs to a contact: the timeline is read through it, by its id or by the email it
// holds, and each entry gives the contact's id and the email it holds now.
func TestContactTimelineRepository_List_ByContact(t *testing.T) {
	ctx := context.Background()
	columns := []string{"id", "contact_id", "email", "operation", "entity_type", "kind", "changes", "entity_id", "created_at", "db_created_at", "entity_data"}
	now := time.Now()
	list := func(t *testing.T, contact, pattern string, arg driver.Value) []*domain.ContactTimelineEntry {
		t.Helper()
		ctrl := gomock.NewController(t)
		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		workspaceRepo.EXPECT().GetConnection(ctx, "ws").Return(db, nil)
		mock.ExpectQuery(strings.ReplaceAll(regexp.QuoteMeta(pattern), " ", `\s+`)).WithArgs(arg, 21).
			WillReturnRows(sqlmock.NewRows(columns).
				AddRow("e1", timelineContactID, "renamed@example.com", "update", "contact", "contact.updated", nil, nil, now, now, nil))
		entries, _, err := NewContactTimelineRepository(workspaceRepo).List(ctx, "ws", nil, contact, 20, nil, domain.TimelineEntityTypeFilter{})
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
		return entries
	}

	t.Run("by id, whatever email the contact holds now", func(t *testing.T) {
		entries := list(t, timelineContactID,
			`FROM contact_timeline ct JOIN contacts c ON c.id = ct.contact_id LEFT JOIN contact_lists cl ON ct.entity_type = 'contact_list' AND ct.entity_id = cl.list_id AND cl.contact_id = ct.contact_id`,
			timelineContactID)
		require.Len(t, entries, 1)
		assert.Equal(t, timelineContactID, entries[0].ContactID)
		assert.Equal(t, "renamed@example.com", entries[0].Email)
	})

	t.Run("the id is matched on the entry's own column", func(t *testing.T) {
		list(t, timelineContactID, `WHERE ct.contact_id = $1::uuid ORDER BY ct.created_at DESC, ct.id DESC LIMIT $2`, timelineContactID)
	})

	t.Run("an email is normalised, as contacts hold it", func(t *testing.T) {
		list(t, "Renamed@Example.COM",
			`WHERE ct.contact_id = (SELECT designated.id FROM contacts designated WHERE designated.email = $1) ORDER BY`,
			"renamed@example.com")
	})
}

// An entry is written from its contact, and nothing is written when the contact does not exist.
func TestContactTimelineRepository_Create_WritesFromTheContact(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	automationID := "auto-1"
	newEntry := func() *domain.ContactTimelineEntry {
		return &domain.ContactTimelineEntry{
			Operation: "update", EntityType: "automation", Kind: "automation.end", EntityID: &automationID,
			Changes: map[string]interface{}{"exit_reason": map[string]interface{}{"new": "completed"}}, CreatedAt: at,
		}
	}
	create := func(t *testing.T, entry *domain.ContactTimelineEntry, pattern string, contact driver.Value, result driver.Result, execErr error) error {
		t.Helper()
		ctrl := gomock.NewController(t)
		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		workspaceRepo.EXPECT().GetConnection(ctx, "ws").Return(db, nil)
		expected := mock.ExpectExec(strings.ReplaceAll(regexp.QuoteMeta(pattern), " ", `\s+`)).
			WithArgs(contact, "update", "automation", "automation.end", &automationID, []byte(`{"exit_reason":{"new":"completed"}}`), at)
		if execErr != nil {
			expected.WillReturnError(execErr)
		} else {
			expected.WillReturnResult(result)
		}
		err = NewContactTimelineRepository(workspaceRepo).Create(ctx, "ws", entry)
		require.NoError(t, mock.ExpectationsWereMet())
		return err
	}

	t.Run("by the contact's id", func(t *testing.T) {
		entry := newEntry()
		entry.ContactID = timelineContactID
		entry.Email = "a@example.com"
		require.NoError(t, create(t, entry,
			`INSERT INTO contact_timeline (contact_id, operation, entity_type, kind, entity_id, changes, created_at) SELECT c.id, $2, $3, $4, $5, $6::jsonb, $7::timestamptz FROM contacts c WHERE c.id = $1::uuid FOR KEY SHARE`,
			timelineContactID, sqlmock.NewResult(0, 1), nil))
	})

	t.Run("by the email the contact holds, normalised", func(t *testing.T) {
		entry := newEntry()
		entry.Email = "A@Example.com"
		require.NoError(t, create(t, entry, `FROM contacts c WHERE c.email = $1 FOR KEY SHARE`, "a@example.com", sqlmock.NewResult(0, 1), nil))
	})

	t.Run("no contact: nothing is written, and that is not an error", func(t *testing.T) {
		entry := newEntry()
		entry.Email = "nobody@example.com"
		require.NoError(t, create(t, entry, `FROM contacts c WHERE c.email = $1 FOR KEY SHARE`, "nobody@example.com", sqlmock.NewResult(0, 0), nil))
	})

	t.Run("a failed insert is reported", func(t *testing.T) {
		entry := newEntry()
		entry.ContactID = timelineContactID
		err := create(t, entry, `INSERT INTO contact_timeline`, timelineContactID, nil, errors.New("insert exploded"))
		require.ErrorContains(t, err, "failed to create timeline entry")
	})
}

func TestContactTimelineRepository_DeleteForEmail_ByContact(t *testing.T) {
	ctx := context.Background()
	remove := func(t *testing.T, contact, pattern string) {
		t.Helper()
		ctrl := gomock.NewController(t)
		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		workspaceRepo.EXPECT().GetConnection(ctx, "ws").Return(db, nil)
		mock.ExpectExec(regexp.QuoteMeta(pattern)).WithArgs(contact).WillReturnResult(sqlmock.NewResult(0, 2))
		require.NoError(t, NewContactTimelineRepository(workspaceRepo).DeleteForEmail(ctx, "ws", contact))
		require.NoError(t, mock.ExpectationsWereMet())
	}

	t.Run("by id", func(t *testing.T) {
		remove(t, timelineContactID, `DELETE FROM contact_timeline WHERE contact_id = $1::uuid`)
	})
	t.Run("by the email the contact holds", func(t *testing.T) {
		remove(t, "a@example.com", `DELETE FROM contact_timeline WHERE contact_id = (SELECT designated.id FROM contacts designated WHERE designated.email = $1)`)
	})
}
