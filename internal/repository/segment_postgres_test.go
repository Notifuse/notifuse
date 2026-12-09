package repository

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"github.com/google/uuid"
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

// segmentTestContactID is the contact the membership tests write, by id.
const segmentTestContactID = "0190a000-0000-7000-8000-0000000005e9"

// Test helper: creates a simple valid tree for testing
func validTestTree() *domain.TreeNode {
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

func setupSegmentRepositoryTest(t *testing.T) (domain.SegmentRepository, sqlmock.Sqlmock, *mocks.MockWorkspaceRepository) {
	ctrl := gomock.NewController(t)
	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)

	repo := NewSegmentRepository(mockWorkspaceRepo)

	return repo, nil, mockWorkspaceRepo
}

func createTestSegment() *domain.Segment {
	now := time.Now().UTC()
	sql := "SELECT email FROM contacts WHERE custom_number_1 >= $1"
	return &domain.Segment{
		ID:            "seg123",
		Name:          "VIP Customers",
		Color:         "#FF5733",
		Tree:          validTestTree(),
		Timezone:      "America/New_York",
		Version:       1,
		Status:        string(domain.SegmentStatusBuilding),
		GeneratedSQL:  &sql,
		GeneratedArgs: domain.JSONArray{5}, // Array of query arguments
		DBCreatedAt:   now,
		DBUpdatedAt:   now,
		UsersCount:    0,
	}
}

func TestSegmentRepository_CreateSegment(t *testing.T) {
	t.Run("successful creation", func(t *testing.T) {
		repo, _, mockWorkspaceRepo := setupSegmentRepositoryTest(t)
		testSegment := createTestSegment()

		db, sqlMock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), "workspace123").
			Return(db, nil)

		sqlMock.ExpectExec(regexp.QuoteMeta(`
		INSERT INTO segments (
			id, name, color, tree, timezone, version, status,
			generated_sql, generated_args, recompute_after, db_created_at, db_updated_at
		) VALUES (
			$1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12
		)
	`)).WithArgs(
			testSegment.ID,
			testSegment.Name,
			testSegment.Color,
			sqlmock.AnyArg(), // tree JSONB
			testSegment.Timezone,
			testSegment.Version,
			testSegment.Status,
			testSegment.GeneratedSQL,
			sqlmock.AnyArg(), // generated_args JSONB
			sqlmock.AnyArg(), // recompute_after
			sqlmock.AnyArg(), // db_created_at
			sqlmock.AnyArg(), // db_updated_at
		).WillReturnResult(sqlmock.NewResult(1, 1))

		err = repo.CreateSegment(context.Background(), "workspace123", testSegment)
		require.NoError(t, err)
		assert.NotZero(t, testSegment.DBCreatedAt)
		assert.NotZero(t, testSegment.DBUpdatedAt)
	})

	t.Run("database error", func(t *testing.T) {
		repo, _, mockWorkspaceRepo := setupSegmentRepositoryTest(t)
		testSegment := createTestSegment()

		db, sqlMock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), "workspace123").
			Return(db, nil)

		sqlMock.ExpectExec(regexp.QuoteMeta(`
		INSERT INTO segments (
			id, name, color, tree, timezone, version, status,
			generated_sql, generated_args, recompute_after, db_created_at, db_updated_at
		) VALUES (
			$1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12
		)
	`)).WillReturnError(errors.New("database error"))

		err = repo.CreateSegment(context.Background(), "workspace123", testSegment)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to create segment")
	})

	// A deleted segment keeps its row and its ID, so a create of a taken ID says which of the
	// two it met.
	for _, deleted := range []bool{false, true} {
		name := "an ID held by a live segment"
		if deleted {
			name = "an ID held by a deleted segment"
		}
		t.Run(name, func(t *testing.T) {
			repo, _, mockWorkspaceRepo := setupSegmentRepositoryTest(t)
			testSegment := createTestSegment()

			db, sqlMock, err := sqlmock.New()
			require.NoError(t, err)
			defer func() { _ = db.Close() }()

			mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(db, nil)
			sqlMock.ExpectExec(`INSERT INTO segments`).
				WillReturnError(&pq.Error{Code: "23505", Constraint: "segments_pkey"})
			sqlMock.ExpectQuery(regexp.QuoteMeta(`SELECT status = 'deleted' FROM segments WHERE id = $1`)).
				WithArgs(testSegment.ID).
				WillReturnRows(sqlmock.NewRows([]string{"deleted"}).AddRow(deleted))

			err = repo.CreateSegment(context.Background(), "workspace123", testSegment)

			var exists *domain.AlreadyExistsError
			require.ErrorAs(t, err, &exists)
			assert.Equal(t, domain.AlreadyExistsError{Entity: "segment", ID: testSegment.ID, Deleted: deleted}, *exists)
			require.NoError(t, sqlMock.ExpectationsWereMet())
		})
	}

	t.Run("workspace connection error", func(t *testing.T) {
		repo, _, mockWorkspaceRepo := setupSegmentRepositoryTest(t)
		testSegment := createTestSegment()

		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), "workspace123").
			Return(nil, errors.New("connection error"))

		err := repo.CreateSegment(context.Background(), "workspace123", testSegment)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to get workspace connection")
	})
}

func TestSegmentRepository_GetSegmentByID(t *testing.T) {
	repo, _, mockWorkspaceRepo := setupSegmentRepositoryTest(t)

	testSegment := createTestSegment()

	// Setup workspace connection mock
	db, sqlMock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	mockWorkspaceRepo.EXPECT().
		GetConnection(gomock.Any(), "workspace123").
		Return(db, nil).
		AnyTimes()

	t.Run("segment found", func(t *testing.T) {
		rows := sqlmock.NewRows([]string{
			"id", "name", "color", "tree", "timezone", "version", "status",
			"generated_sql", "generated_args", "recompute_after", "db_created_at", "db_updated_at", "users_count", "last_error", "last_error_at",
		}).AddRow(
			testSegment.ID,
			testSegment.Name,
			testSegment.Color,
			`{"operator":"and"}`,
			testSegment.Timezone,
			testSegment.Version,
			testSegment.Status,
			testSegment.GeneratedSQL,
			`[5]`,
			nil, // recompute_after
			testSegment.DBCreatedAt,
			testSegment.DBUpdatedAt,
			42,  // users_count
			nil, // last_error
			nil, // last_error_at
		)

		sqlMock.ExpectQuery(regexp.QuoteMeta(`
		SELECT 
			s.id, s.name, s.color, s.tree, s.timezone, s.version, s.status,
			s.generated_sql, s.generated_args, s.recompute_after, s.db_created_at, s.db_updated_at,
			COALESCE(COUNT(cs.contact_id), 0) as users_count,
			s.last_error, s.last_error_at
		FROM segments s
		LEFT JOIN contact_segments cs ON s.id = cs.segment_id AND s.version = cs.version
		WHERE s.id = $1
		GROUP BY s.id, s.name, s.color, s.tree, s.timezone, s.version, s.status,
			s.generated_sql, s.generated_args, s.recompute_after, s.db_created_at, s.db_updated_at
	`)).WithArgs(testSegment.ID).WillReturnRows(rows)

		segment, err := repo.GetSegmentByID(context.Background(), "workspace123", testSegment.ID)
		require.NoError(t, err)
		assert.Equal(t, testSegment.ID, segment.ID)
		assert.Equal(t, testSegment.Name, segment.Name)
		assert.Equal(t, testSegment.Color, segment.Color)
		assert.Equal(t, testSegment.Timezone, segment.Timezone)
		assert.Equal(t, testSegment.Version, segment.Version)
		assert.Equal(t, 42, segment.UsersCount)
	})

	t.Run("segment not found", func(t *testing.T) {
		sqlMock.ExpectQuery(regexp.QuoteMeta(`
		SELECT 
			s.id, s.name, s.color, s.tree, s.timezone, s.version, s.status,
			s.generated_sql, s.generated_args, s.recompute_after, s.db_created_at, s.db_updated_at,
			COALESCE(COUNT(cs.contact_id), 0) as users_count,
			s.last_error, s.last_error_at
		FROM segments s
		LEFT JOIN contact_segments cs ON s.id = cs.segment_id AND s.version = cs.version
		WHERE s.id = $1
	`)).WithArgs("nonexistent").WillReturnError(sql.ErrNoRows)

		segment, err := repo.GetSegmentByID(context.Background(), "workspace123", "nonexistent")
		require.Error(t, err)
		assert.Nil(t, segment)
		assert.IsType(t, &domain.ErrSegmentNotFound{}, err)
	})

	t.Run("database error", func(t *testing.T) {
		sqlMock.ExpectQuery(regexp.QuoteMeta(`
		SELECT 
			s.id, s.name, s.color, s.tree, s.timezone, s.version, s.status,
			s.generated_sql, s.generated_args, s.recompute_after, s.db_created_at, s.db_updated_at,
			COALESCE(COUNT(cs.contact_id), 0) as users_count,
			s.last_error, s.last_error_at
		FROM segments s
	`)).WillReturnError(errors.New("database error"))

		segment, err := repo.GetSegmentByID(context.Background(), "workspace123", testSegment.ID)
		require.Error(t, err)
		assert.Nil(t, segment)
		assert.Contains(t, err.Error(), "failed to get segment")
	})
}

func TestSegmentRepository_GetSegments(t *testing.T) {
	repo, _, mockWorkspaceRepo := setupSegmentRepositoryTest(t)

	testSegment := createTestSegment()

	// Setup workspace connection mock
	db, sqlMock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	mockWorkspaceRepo.EXPECT().
		GetConnection(gomock.Any(), "workspace123").
		Return(db, nil).
		AnyTimes()

	t.Run("segments found with counts", func(t *testing.T) {
		rows := sqlmock.NewRows([]string{
			"id", "name", "color", "tree", "timezone", "version", "status",
			"generated_sql", "generated_args", "recompute_after", "db_created_at", "db_updated_at", "users_count", "last_error", "last_error_at",
		}).AddRow(
			testSegment.ID,
			testSegment.Name,
			testSegment.Color,
			`{"operator":"and"}`,
			testSegment.Timezone,
			testSegment.Version,
			testSegment.Status,
			testSegment.GeneratedSQL,
			`[5]`,
			nil, // recompute_after
			testSegment.DBCreatedAt,
			testSegment.DBUpdatedAt,
			42,
			nil,
			nil,
		).AddRow(
			"seg456",
			"Premium Users",
			"#00FF00",
			`{"operator":"or"}`,
			"Europe/Paris",
			1,
			"active",
			testSegment.GeneratedSQL,
			`[10]`,
			nil, // recompute_after
			testSegment.DBCreatedAt,
			testSegment.DBUpdatedAt,
			25,
			nil,
			nil,
		)

		sqlMock.ExpectQuery(regexp.QuoteMeta(`
		SELECT 
			s.id, s.name, s.color, s.tree, s.timezone, s.version, s.status,
			s.generated_sql, s.generated_args, s.recompute_after, s.db_created_at, s.db_updated_at,
			COALESCE(COUNT(cs.contact_id), 0) as users_count,
			s.last_error, s.last_error_at
		FROM segments s
		LEFT JOIN contact_segments cs ON s.id = cs.segment_id AND s.version = cs.version
		WHERE s.status != 'deleted'
	`)).WillReturnRows(rows)

		segments, err := repo.GetSegments(context.Background(), "workspace123", true)
		require.NoError(t, err)
		assert.Len(t, segments, 2)
		assert.Equal(t, testSegment.ID, segments[0].ID)
		assert.Equal(t, 42, segments[0].UsersCount)
		assert.Equal(t, "seg456", segments[1].ID)
		assert.Equal(t, 25, segments[1].UsersCount)
	})

	t.Run("segments found without counts", func(t *testing.T) {
		rows := sqlmock.NewRows([]string{
			"id", "name", "color", "tree", "timezone", "version", "status",
			"generated_sql", "generated_args", "recompute_after", "db_created_at", "db_updated_at", "users_count", "last_error", "last_error_at",
		}).AddRow(
			testSegment.ID,
			testSegment.Name,
			testSegment.Color,
			`{"operator":"and"}`,
			testSegment.Timezone,
			testSegment.Version,
			testSegment.Status,
			testSegment.GeneratedSQL,
			`[5]`,
			nil, // recompute_after
			testSegment.DBCreatedAt,
			testSegment.DBUpdatedAt,
			0, // No count when withCount=false
			nil,
			nil,
		)

		sqlMock.ExpectQuery(regexp.QuoteMeta(`
		SELECT 
			s.id, s.name, s.color, s.tree, s.timezone, s.version, s.status,
			s.generated_sql, s.generated_args, s.recompute_after, s.db_created_at, s.db_updated_at,
			0 as users_count,
			s.last_error, s.last_error_at
		FROM segments s
		WHERE s.status != 'deleted'
	`)).WillReturnRows(rows)

		segments, err := repo.GetSegments(context.Background(), "workspace123", false)
		require.NoError(t, err)
		assert.Len(t, segments, 1)
		assert.Equal(t, testSegment.ID, segments[0].ID)
		assert.Equal(t, 0, segments[0].UsersCount)
	})

	t.Run("no segments found", func(t *testing.T) {
		rows := sqlmock.NewRows([]string{
			"id", "name", "color", "tree", "timezone", "version", "status",
			"generated_sql", "generated_args", "db_created_at", "db_updated_at", "users_count", "last_error", "last_error_at",
		})

		sqlMock.ExpectQuery(regexp.QuoteMeta(`
		SELECT 
			s.id, s.name, s.color, s.tree, s.timezone, s.version, s.status,
	`)).WillReturnRows(rows)

		segments, err := repo.GetSegments(context.Background(), "workspace123", true)
		require.NoError(t, err)
		assert.Len(t, segments, 0)
	})

	t.Run("database error", func(t *testing.T) {
		sqlMock.ExpectQuery(regexp.QuoteMeta(`
		SELECT 
			s.id, s.name, s.color, s.tree, s.timezone, s.version, s.status,
	`)).WillReturnError(errors.New("database error"))

		segments, err := repo.GetSegments(context.Background(), "workspace123", false)
		require.Error(t, err)
		assert.Nil(t, segments)
		assert.Contains(t, err.Error(), "failed to query segments")
	})
}

func TestSegmentRepository_UpdateSegment(t *testing.T) {
	repo, _, mockWorkspaceRepo := setupSegmentRepositoryTest(t)

	testSegment := createTestSegment()
	testSegment.Status = string(domain.SegmentStatusActive)
	testSegment.Version = 2

	// Setup workspace connection mock
	db, sqlMock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	mockWorkspaceRepo.EXPECT().
		GetConnection(gomock.Any(), "workspace123").
		Return(db, nil).
		AnyTimes()

	t.Run("successful update", func(t *testing.T) {
		sqlMock.ExpectExec(regexp.QuoteMeta(`
		UPDATE segments
		SET 
			name = $2,
			color = $3,
			tree = $4,
			timezone = $5,
			version = $6,
			status = $7,
			generated_sql = $8,
			generated_args = $9,
			recompute_after = $10,
			db_updated_at = $11,
			last_error = CASE WHEN version <> $6 THEN NULL ELSE last_error END,
			last_error_at = CASE WHEN version <> $6 THEN NULL ELSE last_error_at END
		WHERE id = $1
	`)).WithArgs(
			testSegment.ID,
			testSegment.Name,
			testSegment.Color,
			sqlmock.AnyArg(), // tree JSONB
			testSegment.Timezone,
			testSegment.Version,
			testSegment.Status,
			testSegment.GeneratedSQL,
			sqlmock.AnyArg(), // generated_args JSONB
			sqlmock.AnyArg(), // recompute_after
			sqlmock.AnyArg(), // db_updated_at
		).WillReturnResult(sqlmock.NewResult(0, 1))

		err := repo.UpdateSegment(context.Background(), "workspace123", testSegment)
		require.NoError(t, err)
	})

	t.Run("segment not found", func(t *testing.T) {
		sqlMock.ExpectExec(regexp.QuoteMeta(`
		UPDATE segments
		SET 
			name = $2,
	`)).WillReturnResult(sqlmock.NewResult(0, 0))

		err := repo.UpdateSegment(context.Background(), "workspace123", testSegment)
		require.Error(t, err)
		assert.IsType(t, &domain.ErrSegmentNotFound{}, err)
	})

	t.Run("database error", func(t *testing.T) {
		sqlMock.ExpectExec(regexp.QuoteMeta(`
		UPDATE segments
	`)).WillReturnError(errors.New("database error"))

		err := repo.UpdateSegment(context.Background(), "workspace123", testSegment)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to update segment")
	})
}

func TestSegmentRepository_DeleteSegment(t *testing.T) {
	repo, _, mockWorkspaceRepo := setupSegmentRepositoryTest(t)

	// Setup workspace connection mock
	db, sqlMock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	mockWorkspaceRepo.EXPECT().
		GetConnection(gomock.Any(), "workspace123").
		Return(db, nil).
		AnyTimes()

	t.Run("successful deletion", func(t *testing.T) {
		sqlMock.ExpectExec(regexp.QuoteMeta(`
		UPDATE segments
		SET status = 'deleted', db_updated_at = $2
		WHERE id = $1
	`)).WithArgs("seg123", sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(0, 1))

		sqlMock.ExpectExec(regexp.QuoteMeta(`DELETE FROM contact_segments WHERE segment_id = $1`)).
			WithArgs("seg123").
			WillReturnResult(sqlmock.NewResult(0, 1))

		err := repo.DeleteSegment(context.Background(), "workspace123", "seg123")
		require.NoError(t, err)
	})

	t.Run("segment not found", func(t *testing.T) {
		sqlMock.ExpectExec(regexp.QuoteMeta(`
		UPDATE segments
		SET status = 'deleted', db_updated_at = $2
		WHERE id = $1
	`)).WillReturnResult(sqlmock.NewResult(0, 0))

		err := repo.DeleteSegment(context.Background(), "workspace123", "nonexistent")
		require.Error(t, err)
		assert.IsType(t, &domain.ErrSegmentNotFound{}, err)
	})

	t.Run("database error on segment update", func(t *testing.T) {
		sqlMock.ExpectExec(regexp.QuoteMeta(`
		UPDATE segments
	`)).WillReturnError(errors.New("database error"))

		err := repo.DeleteSegment(context.Background(), "workspace123", "seg123")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to delete segment")
	})

	t.Run("database error on contact_segments deletion", func(t *testing.T) {
		sqlMock.ExpectExec(regexp.QuoteMeta(`
		UPDATE segments
		SET status = 'deleted', db_updated_at = $2
		WHERE id = $1
	`)).WithArgs("seg123", sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(0, 1))

		sqlMock.ExpectExec(regexp.QuoteMeta(`DELETE FROM contact_segments WHERE segment_id = $1`)).
			WithArgs("seg123").
			WillReturnError(errors.New("database error"))

		err := repo.DeleteSegment(context.Background(), "workspace123", "seg123")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to delete contact_segments for segment")
	})
}

func TestSegmentRepository_AddContactToSegment(t *testing.T) {
	repo, _, mockWorkspaceRepo := setupSegmentRepositoryTest(t)

	// Setup workspace connection mock
	db, sqlMock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	mockWorkspaceRepo.EXPECT().
		GetConnection(gomock.Any(), "workspace123").
		Return(db, nil).
		AnyTimes()

	t.Run("successful addition", func(t *testing.T) {
		sqlMock.ExpectExec(regexp.QuoteMeta(`
		INSERT INTO contact_segments (contact_id, segment_id, version, matched_at, computed_at)
		SELECT c.id, $2, $3, $4, $5 FROM contacts c WHERE c.id = $1::uuid FOR KEY SHARE
		ON CONFLICT (contact_id, segment_id)
		DO UPDATE SET version = GREATEST(contact_segments.version, EXCLUDED.version), computed_at = $5
	`)).WithArgs(
			segmentTestContactID,
			"seg123",
			int64(1),
			sqlmock.AnyArg(), // matched_at
			sqlmock.AnyArg(), // computed_at
		).WillReturnResult(sqlmock.NewResult(1, 1))

		err := repo.AddContactToSegment(context.Background(), "workspace123", segmentTestContactID, "seg123", 1)
		require.NoError(t, err)
	})

	// The row is written from the contact itself, so a contact deleted since it was read
	// writes nothing instead of failing on the foreign key.
	t.Run("a contact that no longer exists writes nothing", func(t *testing.T) {
		sqlMock.ExpectExec(regexp.QuoteMeta(`SELECT c.id, $2, $3, $4, $5 FROM contacts c WHERE c.id = $1::uuid`)).
			WithArgs(segmentTestContactID, "seg123", int64(1), sqlmock.AnyArg(), sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(0, 0))

		err := repo.AddContactToSegment(context.Background(), "workspace123", segmentTestContactID, "seg123", 1)
		require.NoError(t, err)
	})

	t.Run("database error", func(t *testing.T) {
		sqlMock.ExpectExec(regexp.QuoteMeta(`
		INSERT INTO contact_segments
	`)).WillReturnError(errors.New("database error"))

		err := repo.AddContactToSegment(context.Background(), "workspace123", segmentTestContactID, "seg123", 1)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to add contact to segment")
	})
}

func TestSegmentRepository_RemoveContactFromSegment(t *testing.T) {
	repo, _, mockWorkspaceRepo := setupSegmentRepositoryTest(t)

	// Setup workspace connection mock
	db, sqlMock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	mockWorkspaceRepo.EXPECT().
		GetConnection(gomock.Any(), "workspace123").
		Return(db, nil).
		AnyTimes()

	t.Run("successful removal", func(t *testing.T) {
		sqlMock.ExpectExec(regexp.QuoteMeta(`DELETE FROM contact_segments WHERE contact_id = $1::uuid AND segment_id = $2`)).
			WithArgs(segmentTestContactID, "seg123").
			WillReturnResult(sqlmock.NewResult(0, 1))

		err := repo.RemoveContactFromSegment(context.Background(), "workspace123", segmentTestContactID, "seg123")
		require.NoError(t, err)
	})

	t.Run("database error", func(t *testing.T) {
		sqlMock.ExpectExec(regexp.QuoteMeta(`DELETE FROM contact_segments`)).
			WillReturnError(errors.New("database error"))

		err := repo.RemoveContactFromSegment(context.Background(), "workspace123", segmentTestContactID, "seg123")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to remove contact from segment")
	})
}

func TestSegmentRepository_RemoveOldMemberships(t *testing.T) {
	repo, _, mockWorkspaceRepo := setupSegmentRepositoryTest(t)

	// Setup workspace connection mock
	db, sqlMock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	mockWorkspaceRepo.EXPECT().
		GetConnection(gomock.Any(), "workspace123").
		Return(db, nil).
		AnyTimes()

	t.Run("successful cleanup", func(t *testing.T) {
		sqlMock.ExpectExec(regexp.QuoteMeta(`DELETE FROM contact_segments WHERE segment_id = $1 AND version < $2`)).
			WithArgs("seg123", int64(2)).
			WillReturnResult(sqlmock.NewResult(0, 5))

		err := repo.RemoveOldMemberships(context.Background(), "workspace123", "seg123", 2)
		require.NoError(t, err)
	})

	t.Run("database error", func(t *testing.T) {
		sqlMock.ExpectExec(regexp.QuoteMeta(`DELETE FROM contact_segments WHERE segment_id = $1 AND version < $2`)).
			WillReturnError(errors.New("database error"))

		err := repo.RemoveOldMemberships(context.Background(), "workspace123", "seg123", 2)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to remove old memberships")
	})
}

func TestSegmentRepository_GetContactSegments(t *testing.T) {
	repo, _, mockWorkspaceRepo := setupSegmentRepositoryTest(t)

	testSegment := createTestSegment()

	// Setup workspace connection mock
	db, sqlMock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	mockWorkspaceRepo.EXPECT().
		GetConnection(gomock.Any(), "workspace123").
		Return(db, nil).
		AnyTimes()

	t.Run("segments found for contact", func(t *testing.T) {
		rows := sqlmock.NewRows([]string{
			"id", "name", "color", "tree", "timezone", "version", "status",
			"generated_sql", "generated_args", "recompute_after", "db_created_at", "db_updated_at", "users_count", "last_error", "last_error_at",
		}).AddRow(
			testSegment.ID,
			testSegment.Name,
			testSegment.Color,
			`{"operator":"and"}`,
			testSegment.Timezone,
			testSegment.Version,
			"active",
			testSegment.GeneratedSQL,
			`[5]`,
			nil, // recompute_after
			testSegment.DBCreatedAt,
			testSegment.DBUpdatedAt,
			0,
			[]byte(`{"kind":"value_conversion","column":"custom_json_1","path":["renewed_at"],"type":"date","email":"other@example.com","value":"2026-02-30","cause":"x","source":"build"}`),
			testSegment.DBUpdatedAt,
		)

		sqlMock.ExpectQuery(regexp.QuoteMeta(`
		SELECT 
			s.id, s.name, s.color, s.tree, s.timezone, s.version, s.status,
			s.generated_sql, s.generated_args, s.recompute_after, s.db_created_at, s.db_updated_at,
			0 as users_count,
			s.last_error, s.last_error_at
		FROM segments s
		INNER JOIN contact_segments cs ON s.id = cs.segment_id AND s.version = cs.version
		WHERE cs.contact_id = (SELECT designated.id FROM contacts designated WHERE designated.email = $1) AND s.status = 'active'
		ORDER BY s.name ASC
	`)).WithArgs("test@example.com").WillReturnRows(rows)

		segments, err := repo.GetContactSegments(context.Background(), "workspace123", "test@example.com")
		require.NoError(t, err)
		assert.Len(t, segments, 1)
		assert.Equal(t, testSegment.ID, segments[0].ID)
		assert.Equal(t, testSegment.Name, segments[0].Name)
		assert.Nil(t, segments[0].LastError, "a contact's segments carry no last error")
		assert.Nil(t, segments[0].LastErrorAt)
	})

	t.Run("a contact designated by its id", func(t *testing.T) {
		rows := sqlmock.NewRows([]string{
			"id", "name", "color", "tree", "timezone", "version", "status",
			"generated_sql", "generated_args", "recompute_after", "db_created_at", "db_updated_at", "users_count", "last_error", "last_error_at",
		})

		sqlMock.ExpectQuery(regexp.QuoteMeta(`WHERE cs.contact_id = $1::uuid AND s.status = 'active'`)).
			WithArgs(segmentTestContactID).WillReturnRows(rows)

		segments, err := repo.GetContactSegments(context.Background(), "workspace123", segmentTestContactID)
		require.NoError(t, err)
		assert.Len(t, segments, 0)
	})

	t.Run("no segments found", func(t *testing.T) {
		rows := sqlmock.NewRows([]string{
			"id", "name", "color", "tree", "timezone", "version", "status",
			"generated_sql", "generated_args", "recompute_after", "db_created_at", "db_updated_at", "users_count", "last_error", "last_error_at",
		})

		sqlMock.ExpectQuery(regexp.QuoteMeta(`
		SELECT 
			s.id, s.name, s.color, s.tree, s.timezone, s.version, s.status,
			s.generated_sql, s.generated_args, s.recompute_after, s.db_created_at, s.db_updated_at,
			0 as users_count,
			s.last_error, s.last_error_at
		FROM segments s
		INNER JOIN contact_segments cs ON s.id = cs.segment_id AND s.version = cs.version
		WHERE cs.contact_id = (SELECT designated.id FROM contacts designated WHERE designated.email = $1) AND s.status = 'active'
		ORDER BY s.name ASC
	`)).WillReturnRows(rows)

		segments, err := repo.GetContactSegments(context.Background(), "workspace123", "test@example.com")
		require.NoError(t, err)
		assert.Len(t, segments, 0)
	})

	t.Run("database error", func(t *testing.T) {
		sqlMock.ExpectQuery(regexp.QuoteMeta(`
		SELECT 
			s.id, s.name, s.color, s.tree, s.timezone, s.version, s.status,
			s.generated_sql, s.generated_args, s.recompute_after, s.db_created_at, s.db_updated_at,
			0 as users_count,
			s.last_error, s.last_error_at
		FROM segments s
	`)).WillReturnError(errors.New("database error"))

		segments, err := repo.GetContactSegments(context.Background(), "workspace123", "test@example.com")
		require.Error(t, err)
		assert.Nil(t, segments)
		assert.Contains(t, err.Error(), "failed to query contact segments")
	})
}

func TestSegmentRepository_GetSegmentContactCount(t *testing.T) {
	repo, _, mockWorkspaceRepo := setupSegmentRepositoryTest(t)

	// Setup workspace connection mock
	db, sqlMock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	mockWorkspaceRepo.EXPECT().
		GetConnection(gomock.Any(), "workspace123").
		Return(db, nil).
		AnyTimes()

	t.Run("count returned", func(t *testing.T) {
		rows := sqlmock.NewRows([]string{"count"}).AddRow(42)

		sqlMock.ExpectQuery(regexp.QuoteMeta(`SELECT COUNT(*) FROM contact_segments WHERE segment_id = $1`)).
			WithArgs("seg123").
			WillReturnRows(rows)

		count, err := repo.GetSegmentContactCount(context.Background(), "workspace123", "seg123")
		require.NoError(t, err)
		assert.Equal(t, 42, count)
	})

	t.Run("zero count", func(t *testing.T) {
		rows := sqlmock.NewRows([]string{"count"}).AddRow(0)

		sqlMock.ExpectQuery(regexp.QuoteMeta(`SELECT COUNT(*) FROM contact_segments WHERE segment_id = $1`)).
			WithArgs("seg123").
			WillReturnRows(rows)

		count, err := repo.GetSegmentContactCount(context.Background(), "workspace123", "seg123")
		require.NoError(t, err)
		assert.Equal(t, 0, count)
	})

	t.Run("database error", func(t *testing.T) {
		sqlMock.ExpectQuery(regexp.QuoteMeta(`SELECT COUNT(*) FROM contact_segments`)).
			WillReturnError(errors.New("database error"))

		count, err := repo.GetSegmentContactCount(context.Background(), "workspace123", "seg123")
		require.Error(t, err)
		assert.Equal(t, 0, count)
		assert.Contains(t, err.Error(), "failed to get segment contact count")
	})
}

func TestSegmentRepository_PreviewSegment(t *testing.T) {
	repo, _, mockWorkspaceRepo := setupSegmentRepositoryTest(t)

	// Setup workspace connection mock
	db, sqlMock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	mockWorkspaceRepo.EXPECT().
		GetConnection(gomock.Any(), "workspace123").
		Return(db, nil).
		AnyTimes()

	t.Run("successful preview with count", func(t *testing.T) {
		testQuery := "SELECT email FROM contacts WHERE status = $1"
		testArgs := []interface{}{"active"}
		limit := 10

		countRows := sqlmock.NewRows([]string{"count"}).AddRow(150)
		sqlMock.ExpectQuery(regexp.QuoteMeta(`SELECT COUNT(*) FROM (SELECT email FROM contacts WHERE status = $1) AS segment_results`)).
			WithArgs("active").
			WillReturnRows(countRows)

		count, err := repo.PreviewSegment(context.Background(), "workspace123", testQuery, testArgs, limit)
		require.NoError(t, err)
		assert.Equal(t, 150, count)
	})

	t.Run("successful preview with zero count", func(t *testing.T) {
		testQuery := "SELECT email FROM contacts WHERE status = $1"
		testArgs := []interface{}{"inactive"}
		limit := 10

		countRows := sqlmock.NewRows([]string{"count"}).AddRow(0)
		sqlMock.ExpectQuery(regexp.QuoteMeta(`SELECT COUNT(*) FROM (SELECT email FROM contacts WHERE status = $1) AS segment_results`)).
			WithArgs("inactive").
			WillReturnRows(countRows)

		count, err := repo.PreviewSegment(context.Background(), "workspace123", testQuery, testArgs, limit)
		require.NoError(t, err)
		assert.Equal(t, 0, count)
	})

	t.Run("workspace connection error", func(t *testing.T) {
		repo2, _, mockWorkspaceRepo2 := setupSegmentRepositoryTest(t)

		mockWorkspaceRepo2.EXPECT().
			GetConnection(gomock.Any(), "workspace123").
			Return(nil, errors.New("connection error"))

		testQuery := "SELECT email FROM contacts"
		testArgs := []interface{}{}
		limit := 10

		count, err := repo2.PreviewSegment(context.Background(), "workspace123", testQuery, testArgs, limit)
		require.Error(t, err)
		assert.Equal(t, 0, count)
		assert.Contains(t, err.Error(), "failed to get workspace connection")
	})

	t.Run("database query error", func(t *testing.T) {
		testQuery := "SELECT email FROM contacts WHERE status = $1"
		testArgs := []interface{}{"active"}
		limit := 10

		sqlMock.ExpectQuery(regexp.QuoteMeta(`SELECT COUNT(*) FROM (SELECT email FROM contacts WHERE status = $1) AS segment_results`)).
			WithArgs("active").
			WillReturnError(errors.New("database error"))

		count, err := repo.PreviewSegment(context.Background(), "workspace123", testQuery, testArgs, limit)
		require.Error(t, err)
		assert.Equal(t, 0, count)
		assert.Contains(t, err.Error(), "failed to execute preview count query")
	})
}

func TestSegmentRepository_WithTransaction(t *testing.T) {
	// Test segmentRepository.WithTransaction - this was at 0% coverage
	repoInterface, _, mockWorkspaceRepo := setupSegmentRepositoryTest(t)
	repo := repoInterface.(*segmentRepository) // Cast to concrete type to access WithTransaction

	ctx := context.Background()
	workspaceID := "workspace123"

	t.Run("Success - Transaction commits", func(t *testing.T) {
		dbMock, sqlMock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = dbMock.Close() }()

		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(dbMock, nil)

		sqlMock.ExpectBegin()
		sqlMock.ExpectCommit()

		err = repo.WithTransaction(ctx, workspaceID, func(tx *sql.Tx) error {
			// Simulate successful operation
			return nil
		})
		assert.NoError(t, err)
		assert.NoError(t, sqlMock.ExpectationsWereMet())
	})

	t.Run("Error - Connection error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(nil, errors.New("connection error"))

		err := repo.WithTransaction(ctx, workspaceID, func(tx *sql.Tx) error {
			return nil
		})
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "failed to get workspace connection")
	})

	t.Run("Error - Function returns error", func(t *testing.T) {
		dbMock, sqlMock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = dbMock.Close() }()

		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(dbMock, nil)

		sqlMock.ExpectBegin()
		sqlMock.ExpectRollback()

		err = repo.WithTransaction(ctx, workspaceID, func(tx *sql.Tx) error {
			return errors.New("function error")
		})
		assert.Error(t, err)
		assert.Equal(t, "function error", err.Error())
		assert.NoError(t, sqlMock.ExpectationsWereMet())
	})
}

func TestSegmentRepository_GetSegmentsDueForRecompute(t *testing.T) {
	// Test segmentRepository.GetSegmentsDueForRecompute - this was at 0% coverage
	repo, _, mockWorkspaceRepo := setupSegmentRepositoryTest(t)

	ctx := context.Background()
	workspaceID := "workspace123"

	t.Run("Success - Returns segments", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		now := time.Now().UTC()
		rows := sqlmock.NewRows([]string{
			"id", "name", "color", "tree", "timezone", "version", "status",
			"generated_sql", "generated_args", "recompute_after", "db_created_at", "db_updated_at",
			"users_count", "last_error", "last_error_at",
		}).
			AddRow("seg1", "Test Segment", "#FF0000", []byte("{}"), "UTC", int64(1), "active",
				"SELECT email", []byte("[]"), now, now, now, 0, nil, nil)

		mock.ExpectQuery(regexp.QuoteMeta(`
		SELECT 
			s.id, s.name, s.color, s.tree, s.timezone, s.version, s.status,
			s.generated_sql, s.generated_args, s.recompute_after, s.db_created_at, s.db_updated_at,
			0 as users_count,
			s.last_error, s.last_error_at
		FROM segments s
		WHERE s.status = 'active'
			AND s.recompute_after IS NOT NULL
			AND s.recompute_after <= NOW()
		ORDER BY s.recompute_after ASC
		LIMIT $1
	`)).
			WithArgs(10).
			WillReturnRows(rows)

		segments, err := repo.GetSegmentsDueForRecompute(ctx, workspaceID, 10)
		assert.NoError(t, err)
		assert.Len(t, segments, 1)
		assert.Equal(t, "seg1", segments[0].ID)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("Error - Connection error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(nil, errors.New("connection error"))

		segments, err := repo.GetSegmentsDueForRecompute(ctx, workspaceID, 10)
		assert.Error(t, err)
		assert.Nil(t, segments)
		assert.Contains(t, err.Error(), "failed to get workspace connection")
	})

	t.Run("Success - Empty result", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		mock.ExpectQuery(regexp.QuoteMeta(`
		SELECT 
			s.id, s.name, s.color, s.tree, s.timezone, s.version, s.status,
			s.generated_sql, s.generated_args, s.recompute_after, s.db_created_at, s.db_updated_at,
			0 as users_count,
			s.last_error, s.last_error_at
		FROM segments s
		WHERE s.status = 'active'
			AND s.recompute_after IS NOT NULL
			AND s.recompute_after <= NOW()
		ORDER BY s.recompute_after ASC
		LIMIT $1
	`)).
			WithArgs(10).
			WillReturnRows(sqlmock.NewRows([]string{
				"id", "name", "color", "tree", "timezone", "version", "status",
				"generated_sql", "generated_args", "recompute_after", "db_created_at", "db_updated_at",
				"users_count", "last_error", "last_error_at",
			}))

		segments, err := repo.GetSegmentsDueForRecompute(ctx, workspaceID, 10)
		assert.NoError(t, err)
		assert.Empty(t, segments)
		assert.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestSegmentRepository_UpdateRecomputeAfter(t *testing.T) {
	// Test segmentRepository.UpdateRecomputeAfter - this was at 0% coverage
	repo, _, mockWorkspaceRepo := setupSegmentRepositoryTest(t)

	ctx := context.Background()
	workspaceID := "workspace123"
	segmentID := "seg1"
	recomputeAfter := time.Now().UTC().Add(24 * time.Hour)

	t.Run("Success - Updates recompute_after", func(t *testing.T) {
		dbMock, sqlMock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = dbMock.Close() }()

		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(dbMock, nil)

		sqlMock.ExpectExec(`UPDATE segments SET recompute_after`).
			WithArgs(segmentID, recomputeAfter, sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(0, 1))

		err = repo.UpdateRecomputeAfter(ctx, workspaceID, segmentID, &recomputeAfter)
		assert.NoError(t, err)
		assert.NoError(t, sqlMock.ExpectationsWereMet())
	})

	t.Run("Success - Sets to NULL", func(t *testing.T) {
		dbMock, sqlMock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = dbMock.Close() }()

		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(dbMock, nil)

		sqlMock.ExpectExec(`UPDATE segments SET recompute_after`).
			WithArgs(segmentID, nil, sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(0, 1))

		err = repo.UpdateRecomputeAfter(ctx, workspaceID, segmentID, nil)
		assert.NoError(t, err)
		assert.NoError(t, sqlMock.ExpectationsWereMet())
	})

	t.Run("Error - Connection error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(nil, errors.New("connection error"))

		err := repo.UpdateRecomputeAfter(ctx, workspaceID, segmentID, &recomputeAfter)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "failed to get workspace connection")
	})

	t.Run("Error - Update fails", func(t *testing.T) {
		dbMock, sqlMock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = dbMock.Close() }()

		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(dbMock, nil)

		sqlMock.ExpectExec(`UPDATE segments SET recompute_after`).
			WithArgs(segmentID, recomputeAfter, sqlmock.AnyArg()).
			WillReturnError(errors.New("update error"))

		err = repo.UpdateRecomputeAfter(ctx, workspaceID, segmentID, &recomputeAfter)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "failed to update recompute_after")
		assert.NoError(t, sqlMock.ExpectationsWereMet())
	})
}

// segmentContactDetailRow builds one result row for GetSegmentContactDetails: the
// contact columns in contactColumns order, followed by the membership's matched_at.
// Nullable contact fields are left NULL because this query is exercised for its
// join, ordering and paging — the field-by-field mapping is ScanContact's contract
// and is pinned by the contact repository tests.
func segmentContactDetailRow(rows *sqlmock.Rows, email string, ts time.Time, matchedAt time.Time) *sqlmock.Rows {
	values := append(contactRowValues(email, ts), matchedAt)
	return rows.AddRow(values...)
}

// contactRowValues returns one contact row in contactColumns order: an id, the email,
// the four timestamps set to ts, and every nullable field NULL.
func contactRowValues(email string, ts time.Time) []driver.Value {
	values := make([]driver.Value, 0, len(contactColumns)+1)
	for _, column := range contactColumns {
		switch column {
		case "id":
			values = append(values, uuid.NewSHA1(uuid.Nil, []byte(email)).String())
		case "email":
			values = append(values, email)
		case "created_at", "updated_at", "db_created_at", "db_updated_at":
			values = append(values, ts)
		default:
			values = append(values, nil)
		}
	}
	return values
}

func TestSegmentRepository_GetSegmentContactDetails(t *testing.T) {
	repo, _, mockWorkspaceRepo := setupSegmentRepositoryTest(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)

	newRows := func() *sqlmock.Rows {
		return sqlmock.NewRows(append(append([]string{}, contactColumns...), "matched_at"))
	}

	t.Run("returns contacts ordered by join time descending", func(t *testing.T) {
		db, sqlMock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		mockWorkspaceRepo.EXPECT().GetConnection(ctx, "workspace123").Return(db, nil)

		newest := now
		middle := now.Add(-time.Hour)
		oldest := now.Add(-48 * time.Hour)

		rows := newRows()
		segmentContactDetailRow(rows, "newest@example.com", now, newest)
		segmentContactDetailRow(rows, "middle@example.com", now, middle)
		segmentContactDetailRow(rows, "oldest@example.com", now, oldest)

		// The ORDER BY is what makes this endpoint answer "who joined lately", and
		// the email tiebreaker is what keeps a limit/offset walk stable across pages
		// when a segment build stamps many rows with the same matched_at.
		sqlMock.ExpectQuery(regexp.QuoteMeta(`ORDER BY cs.matched_at DESC, c.email ASC, c.id ASC`)).
			WithArgs("seg123", 50, 0).
			WillReturnRows(rows)

		details, err := repo.GetSegmentContactDetails(ctx, "workspace123", "seg123", 50, 0)
		require.NoError(t, err)
		require.Len(t, details, 3)

		assert.Equal(t, "newest@example.com", details[0].Contact.Email)
		assert.Equal(t, "middle@example.com", details[1].Contact.Email)
		assert.Equal(t, "oldest@example.com", details[2].Contact.Email)

		assert.Equal(t, newest, details[0].MatchedAt)
		assert.Equal(t, middle, details[1].MatchedAt)
		assert.Equal(t, oldest, details[2].MatchedAt)

		assert.NoError(t, sqlMock.ExpectationsWereMet())
	})

	t.Run("joins the contact record onto the membership", func(t *testing.T) {
		db, sqlMock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		mockWorkspaceRepo.EXPECT().GetConnection(ctx, "workspace123").Return(db, nil)

		rows := newRows()
		segmentContactDetailRow(rows, "joined@example.com", now, now)

		sqlMock.ExpectQuery(regexp.QuoteMeta(`FROM contact_segments cs
		JOIN contacts c ON c.id = cs.contact_id
		WHERE cs.segment_id = $1`)).
			WithArgs("seg123", 50, 0).
			WillReturnRows(rows)

		details, err := repo.GetSegmentContactDetails(ctx, "workspace123", "seg123", 50, 0)
		require.NoError(t, err)
		require.Len(t, details, 1)
		require.NotNil(t, details[0].Contact)
		assert.Equal(t, "joined@example.com", details[0].Contact.Email)
		assert.Equal(t, now, details[0].Contact.CreatedAt)
		assert.NoError(t, sqlMock.ExpectationsWereMet())
	})

	t.Run("honours limit and offset", func(t *testing.T) {
		db, sqlMock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		mockWorkspaceRepo.EXPECT().GetConnection(ctx, "workspace123").Return(db, nil)

		sqlMock.ExpectQuery(regexp.QuoteMeta(`LIMIT $2 OFFSET $3`)).
			WithArgs("seg123", 10, 20).
			WillReturnRows(newRows())

		details, err := repo.GetSegmentContactDetails(ctx, "workspace123", "seg123", 10, 20)
		require.NoError(t, err)
		assert.Empty(t, details)
		assert.NoError(t, sqlMock.ExpectationsWereMet())
	})

	t.Run("workspace connection error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, "workspace123").
			Return(nil, errors.New("connection failed"))

		details, err := repo.GetSegmentContactDetails(ctx, "workspace123", "seg123", 50, 0)
		require.Error(t, err)
		assert.Nil(t, details)
		assert.Contains(t, err.Error(), "failed to get workspace connection")
	})

	t.Run("query error", func(t *testing.T) {
		db, sqlMock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		mockWorkspaceRepo.EXPECT().GetConnection(ctx, "workspace123").Return(db, nil)

		sqlMock.ExpectQuery(regexp.QuoteMeta(`FROM contact_segments cs`)).
			WillReturnError(errors.New("database error"))

		details, err := repo.GetSegmentContactDetails(ctx, "workspace123", "seg123", 50, 0)
		require.Error(t, err)
		assert.Nil(t, details)
		assert.Contains(t, err.Error(), "failed to query segment contact details")
	})

	t.Run("scan error", func(t *testing.T) {
		db, sqlMock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		mockWorkspaceRepo.EXPECT().GetConnection(ctx, "workspace123").Return(db, nil)

		// One column short of what the scan expects: the trailing matched_at is
		// missing, which is exactly what a mismatch between the SELECT list and the
		// scan destinations would look like.
		short := sqlmock.NewRows(contactColumns)
		short.AddRow(contactRowValues("broken@example.com", now)...)

		sqlMock.ExpectQuery(regexp.QuoteMeta(`FROM contact_segments cs`)).
			WillReturnRows(short)

		details, err := repo.GetSegmentContactDetails(ctx, "workspace123", "seg123", 50, 0)
		require.Error(t, err)
		assert.Nil(t, details)
		assert.Contains(t, err.Error(), "failed to scan segment contact detail")
	})
}

func TestSegmentRepository_StartRecompute(t *testing.T) {
	repo, _, mockWorkspaceRepo := setupSegmentRepositoryTest(t)
	ctx := context.Background()

	const query = `
		UPDATE segments
		SET version = version + 1, status = 'building', db_updated_at = $3
		WHERE id = $1 AND version = $2 AND status = 'active'
	`

	t.Run("bumps an active segment still at the expected version", func(t *testing.T) {
		db, sqlMock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		mockWorkspaceRepo.EXPECT().GetConnection(ctx, "workspace123").Return(db, nil)

		sqlMock.ExpectExec(regexp.QuoteMeta(query)).
			WithArgs("seg123", int64(3), sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(0, 1))

		started, err := repo.StartRecompute(ctx, "workspace123", "seg123", 3)
		require.NoError(t, err)
		assert.True(t, started)
		assert.NoError(t, sqlMock.ExpectationsWereMet())
	})

	t.Run("reports false when the segment moved on", func(t *testing.T) {
		db, sqlMock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		mockWorkspaceRepo.EXPECT().GetConnection(ctx, "workspace123").Return(db, nil)

		sqlMock.ExpectExec(regexp.QuoteMeta(query)).
			WithArgs("seg123", int64(3), sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(0, 0))

		started, err := repo.StartRecompute(ctx, "workspace123", "seg123", 3)
		require.NoError(t, err)
		assert.False(t, started)
	})

	t.Run("wraps an exec error", func(t *testing.T) {
		db, sqlMock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		mockWorkspaceRepo.EXPECT().GetConnection(ctx, "workspace123").Return(db, nil)

		sqlMock.ExpectExec(regexp.QuoteMeta(query)).WillReturnError(errors.New("boom"))

		started, err := repo.StartRecompute(ctx, "workspace123", "seg123", 3)
		require.Error(t, err)
		assert.False(t, started)
		assert.Contains(t, err.Error(), "failed to start segment recompute")
	})

	t.Run("wraps a rows affected error", func(t *testing.T) {
		db, sqlMock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		mockWorkspaceRepo.EXPECT().GetConnection(ctx, "workspace123").Return(db, nil)

		sqlMock.ExpectExec(regexp.QuoteMeta(query)).
			WillReturnResult(sqlmock.NewErrorResult(errors.New("no count")))

		started, err := repo.StartRecompute(ctx, "workspace123", "seg123", 3)
		require.Error(t, err)
		assert.False(t, started)
	})

	t.Run("wraps a connection error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().GetConnection(ctx, "workspace123").Return(nil, errors.New("no db"))

		started, err := repo.StartRecompute(ctx, "workspace123", "seg123", 3)
		require.Error(t, err)
		assert.False(t, started)
		assert.Contains(t, err.Error(), "failed to get workspace connection")
	})
}

func TestSegmentRepository_UpdateSegmentStatus(t *testing.T) {
	repo, _, mockWorkspaceRepo := setupSegmentRepositoryTest(t)
	ctx := context.Background()

	const query = `
		UPDATE segments
		SET status = $3, db_updated_at = $4
		WHERE id = $1 AND version = $2 AND status <> 'deleted'
	`

	t.Run("sets the status of a segment at the expected version", func(t *testing.T) {
		db, sqlMock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		mockWorkspaceRepo.EXPECT().GetConnection(ctx, "workspace123").Return(db, nil)

		sqlMock.ExpectExec(regexp.QuoteMeta(query)).
			WithArgs("seg123", int64(4), "active", sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(0, 1))

		updated, err := repo.UpdateSegmentStatus(ctx, "workspace123", "seg123", 4, "active")
		require.NoError(t, err)
		assert.True(t, updated)
		assert.NoError(t, sqlMock.ExpectationsWereMet())
	})

	t.Run("reports false for a deleted or newer segment", func(t *testing.T) {
		db, sqlMock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		mockWorkspaceRepo.EXPECT().GetConnection(ctx, "workspace123").Return(db, nil)

		sqlMock.ExpectExec(regexp.QuoteMeta(query)).
			WithArgs("seg123", int64(4), "active", sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(0, 0))

		updated, err := repo.UpdateSegmentStatus(ctx, "workspace123", "seg123", 4, "active")
		require.NoError(t, err)
		assert.False(t, updated)
	})

	t.Run("wraps an exec error", func(t *testing.T) {
		db, sqlMock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		mockWorkspaceRepo.EXPECT().GetConnection(ctx, "workspace123").Return(db, nil)

		sqlMock.ExpectExec(regexp.QuoteMeta(query)).WillReturnError(errors.New("boom"))

		updated, err := repo.UpdateSegmentStatus(ctx, "workspace123", "seg123", 4, "active")
		require.Error(t, err)
		assert.False(t, updated)
		assert.Contains(t, err.Error(), "failed to update segment status")
	})

	t.Run("wraps a rows affected error", func(t *testing.T) {
		db, sqlMock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		mockWorkspaceRepo.EXPECT().GetConnection(ctx, "workspace123").Return(db, nil)

		sqlMock.ExpectExec(regexp.QuoteMeta(query)).
			WillReturnResult(sqlmock.NewErrorResult(errors.New("no count")))

		updated, err := repo.UpdateSegmentStatus(ctx, "workspace123", "seg123", 4, "active")
		require.Error(t, err)
		assert.False(t, updated)
	})

	t.Run("wraps a connection error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().GetConnection(ctx, "workspace123").Return(nil, errors.New("no db"))

		updated, err := repo.UpdateSegmentStatus(ctx, "workspace123", "seg123", 4, "active")
		require.Error(t, err)
		assert.False(t, updated)
	})
}

func TestSegmentRepository_ScansTheLastError(t *testing.T) {
	repo, _, mockWorkspaceRepo := setupSegmentRepositoryTest(t)
	db, sqlMock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(db, nil).AnyTimes()

	at := time.Date(2026, 11, 18, 9, 0, 0, 0, time.UTC)
	columns := []string{
		"id", "name", "color", "tree", "timezone", "version", "status",
		"generated_sql", "generated_args", "recompute_after", "db_created_at", "db_updated_at", "users_count",
		"last_error", "last_error_at",
	}
	row := func() *sqlmock.Rows {
		return sqlmock.NewRows(columns).AddRow("seg1", "S", "#000", `{"kind":"leaf"}`, "UTC", int64(2), "active",
			"SELECT email FROM contacts", `[]`, nil, at, at, 0,
			[]byte(`{"kind":"value_conversion","column":"custom_json_1","path":["renewed_at"],"type":"date","email":"jane@example.com","value":"2026-02-30","cause":"out of range","source":"build"}`),
			at)
	}
	expected := &domain.SegmentLastError{
		Kind: domain.SegmentLastErrorKindValueConversion, Column: "custom_json_1", Path: []string{"renewed_at"},
		Type: domain.SegmentValueTypeDate, Email: "jane@example.com", Value: "2026-02-30", Cause: "out of range",
		Source: domain.SegmentLastErrorSourceBuild,
	}

	t.Run("GetSegmentByID", func(t *testing.T) {
		sqlMock.ExpectQuery(regexp.QuoteMeta(`as users_count, s.last_error, s.last_error_at FROM segments s`)).WillReturnRows(row())
		segment, err := repo.GetSegmentByID(context.Background(), "workspace123", "seg1")
		require.NoError(t, err)
		assert.Equal(t, expected, segment.LastError)
		require.NotNil(t, segment.LastErrorAt)
		assert.Equal(t, at, *segment.LastErrorAt)
	})

	for _, withCount := range []bool{true, false} {
		t.Run(fmt.Sprintf("GetSegments with count %v", withCount), func(t *testing.T) {
			sqlMock.ExpectQuery(regexp.QuoteMeta(`as users_count, s.last_error, s.last_error_at FROM segments s`)).WillReturnRows(row())
			segments, err := repo.GetSegments(context.Background(), "workspace123", withCount)
			require.NoError(t, err)
			require.Len(t, segments, 1)
			assert.Equal(t, expected, segments[0].LastError)
		})
	}

	t.Run("GetSegmentsDueForRecompute", func(t *testing.T) {
		sqlMock.ExpectQuery(regexp.QuoteMeta(`as users_count, s.last_error, s.last_error_at FROM segments s`)).WillReturnRows(row())
		segments, err := repo.GetSegmentsDueForRecompute(context.Background(), "workspace123", 10)
		require.NoError(t, err)
		require.Len(t, segments, 1)
		assert.Equal(t, expected, segments[0].LastError)
	})

	require.NoError(t, sqlMock.ExpectationsWereMet())
}

// UpdateSegment binds nothing for the last error: the stored one is kept while the version stays
// and cleared when it moves. The CASE's behaviour on a real database is pinned by the integration
// test of segment value errors.
func TestSegmentRepository_UpdateSegmentNeverWritesTheLastErrorFromTheStruct(t *testing.T) {
	repo, _, mockWorkspaceRepo := setupSegmentRepositoryTest(t)
	db, sqlMock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(db, nil)

	segment := createTestSegment()
	segment.LastError = domain.NewOtherSegmentLastError(domain.SegmentLastErrorSourceBuild, "from a stale snapshot")

	sqlMock.ExpectExec(regexp.QuoteMeta(`
			last_error = CASE WHEN version <> $6 THEN NULL ELSE last_error END,
			last_error_at = CASE WHEN version <> $6 THEN NULL ELSE last_error_at END
		WHERE id = $1`)).WithArgs(
		segment.ID, segment.Name, segment.Color, sqlmock.AnyArg(), segment.Timezone, segment.Version,
		segment.Status, segment.GeneratedSQL, sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(),
	).WillReturnResult(sqlmock.NewResult(0, 1))

	require.NoError(t, repo.UpdateSegment(context.Background(), "workspace123", segment))
	require.NoError(t, sqlMock.ExpectationsWereMet())
}

func TestSegmentRepository_StartRecomputeLeavesTheLastErrorAlone(t *testing.T) {
	repo, _, mockWorkspaceRepo := setupSegmentRepositoryTest(t)
	db, sqlMock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(db, nil)

	sqlMock.ExpectExec(`^\s*UPDATE segments\s+SET version = version \+ 1, status = 'building', db_updated_at = \$3\s+WHERE id = \$1 AND version = \$2 AND status = 'active'\s*$`).
		WithArgs("seg1", int64(2), sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(0, 1))

	ok, err := repo.StartRecompute(context.Background(), "workspace123", "seg1", 2)
	require.NoError(t, err)
	assert.True(t, ok)
	require.NoError(t, sqlMock.ExpectationsWereMet())
}

const releaseSegmentWithErrorSQL = `
		UPDATE segments
		SET status = 'active',
			last_error = $3::jsonb,
			last_error_at = CASE WHEN $3::jsonb IS NULL THEN NULL ELSE NOW() END,
			db_updated_at = $4
		WHERE id = $1 AND version = $2 AND status <> 'deleted'
	`

func TestSegmentRepository_ReleaseSegmentWithError(t *testing.T) {
	lastErr := &domain.SegmentLastError{Kind: domain.SegmentLastErrorKindValueConversion, Column: "custom_json_1",
		Path: []string{"renewed_at"}, Type: domain.SegmentValueTypeDate, Email: "jane@example.com",
		Value: "2026-02-30", Cause: "out of range", Source: domain.SegmentLastErrorSourceBuild}

	cases := []struct {
		name     string
		lastErr  *domain.SegmentLastError
		stored   driver.Value
		affected int64
		want     bool
	}{
		{"records the error with the status", lastErr,
			`{"kind":"value_conversion","column":"custom_json_1","path":["renewed_at"],"type":"date","email":"jane@example.com","value":"2026-02-30","cause":"out of range","source":"build"}`,
			1, true},
		{"nil clears the error", nil, nil, 1, true},
		{"the segment moved on", lastErr, sqlmock.AnyArg(), 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo, _, mockWorkspaceRepo := setupSegmentRepositoryTest(t)
			db, sqlMock, err := sqlmock.New()
			require.NoError(t, err)
			defer func() { _ = db.Close() }()
			mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(db, nil)

			sqlMock.ExpectExec("^"+regexp.QuoteMeta(strings.TrimSpace(releaseSegmentWithErrorSQL))+"$").
				WithArgs("seg1", int64(3), tc.stored, sqlmock.AnyArg()).
				WillReturnResult(sqlmock.NewResult(0, tc.affected))

			updated, err := repo.ReleaseSegmentWithError(context.Background(), "workspace123", "seg1", 3, tc.lastErr)
			require.NoError(t, err)
			assert.Equal(t, tc.want, updated)
			require.NoError(t, sqlMock.ExpectationsWereMet())
		})
	}

	t.Run("database error", func(t *testing.T) {
		repo, _, mockWorkspaceRepo := setupSegmentRepositoryTest(t)
		db, sqlMock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(db, nil)
		sqlMock.ExpectExec("UPDATE segments").WillReturnError(errors.New("boom"))

		_, err = repo.ReleaseSegmentWithError(context.Background(), "workspace123", "seg1", 3, nil)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "boom")
	})

	t.Run("connection error", func(t *testing.T) {
		repo, _, mockWorkspaceRepo := setupSegmentRepositoryTest(t)
		mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(nil, errors.New("no db"))
		_, err := repo.ReleaseSegmentWithError(context.Background(), "workspace123", "seg1", 3, nil)
		require.Error(t, err)
	})
}

const setSegmentLastErrorSQL = `
		UPDATE segments
		SET last_error = $3::jsonb, last_error_at = NOW()
		WHERE id = $1 AND version = $2 AND status <> 'deleted' AND last_error IS NULL
	`

func TestSegmentRepository_SetSegmentLastError(t *testing.T) {
	lastErr := domain.NewOtherSegmentLastError(domain.SegmentLastErrorSourceContactQueue, "boom")

	for _, tc := range []struct {
		name     string
		affected int64
		want     bool
	}{{"written", 1, true}, {"refused by the guard", 0, false}} {
		t.Run(tc.name, func(t *testing.T) {
			repo, _, mockWorkspaceRepo := setupSegmentRepositoryTest(t)
			db, sqlMock, err := sqlmock.New()
			require.NoError(t, err)
			defer func() { _ = db.Close() }()
			mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(db, nil)

			sqlMock.ExpectExec("^"+regexp.QuoteMeta(strings.TrimSpace(setSegmentLastErrorSQL))+"$").
				WithArgs("seg1", int64(2), `{"kind":"other","column":"","path":[],"type":"","email":"","value":"","cause":"boom","source":"contact_queue"}`).
				WillReturnResult(sqlmock.NewResult(0, tc.affected))

			updated, err := repo.SetSegmentLastError(context.Background(), "workspace123", "seg1", 2, lastErr)
			require.NoError(t, err)
			assert.Equal(t, tc.want, updated)
			require.NoError(t, sqlMock.ExpectationsWereMet())
		})
	}

	t.Run("a nil error is refused before the database", func(t *testing.T) {
		repo, _, _ := setupSegmentRepositoryTest(t)
		_, err := repo.SetSegmentLastError(context.Background(), "workspace123", "seg1", 2, nil)
		require.Error(t, err)
	})

	t.Run("database error", func(t *testing.T) {
		repo, _, mockWorkspaceRepo := setupSegmentRepositoryTest(t)
		db, sqlMock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(db, nil)
		sqlMock.ExpectExec("UPDATE segments").WillReturnError(errors.New("boom"))
		_, err = repo.SetSegmentLastError(context.Background(), "workspace123", "seg1", 2, lastErr)
		require.Error(t, err)
	})
}

const clearSegmentLastErrorSQL = `
		UPDATE segments
		SET last_error = NULL, last_error_at = NULL
		WHERE id = $1 AND version = $2
			AND last_error->>'source' = 'contact_queue' AND last_error->>'contact_id' = $3
	`

func TestSegmentRepository_ClearSegmentLastErrorForContact(t *testing.T) {
	for _, tc := range []struct {
		name     string
		affected int64
		want     bool
	}{{"cleared", 1, true}, {"another source or contact", 0, false}} {
		t.Run(tc.name, func(t *testing.T) {
			repo, _, mockWorkspaceRepo := setupSegmentRepositoryTest(t)
			db, sqlMock, err := sqlmock.New()
			require.NoError(t, err)
			defer func() { _ = db.Close() }()
			mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(db, nil)

			sqlMock.ExpectExec("^"+regexp.QuoteMeta(strings.TrimSpace(clearSegmentLastErrorSQL))+"$").
				WithArgs("seg1", int64(2), segmentTestContactID).
				WillReturnResult(sqlmock.NewResult(0, tc.affected))

			cleared, err := repo.ClearSegmentLastErrorForContact(context.Background(), "workspace123", "seg1", 2, segmentTestContactID)
			require.NoError(t, err)
			assert.Equal(t, tc.want, cleared)
			require.NoError(t, sqlMock.ExpectationsWereMet())
		})
	}

	t.Run("database error", func(t *testing.T) {
		repo, _, mockWorkspaceRepo := setupSegmentRepositoryTest(t)
		db, sqlMock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(db, nil)
		sqlMock.ExpectExec("UPDATE segments").WillReturnError(errors.New("boom"))
		_, err = repo.ClearSegmentLastErrorForContact(context.Background(), "workspace123", "seg1", 2, segmentTestContactID)
		require.Error(t, err)
	})
}
