package repository

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	sq "github.com/Masterminds/squirrel"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	"github.com/lib/pq"
)

// contactColumnsPattern is the regex pattern for matching explicit contact columns in queries.
// This matches the contactColumnsWithPrefix("c") output in contact_postgres.go.
const contactColumnsPattern = `c\.id, c\.email, c\.external_id, c\.timezone, c\.language, c\.first_name, c\.last_name, c\.full_name, c\.phone, c\.address_line_1, c\.address_line_2, c\.country, c\.postcode, c\.state, c\.job_title, c\.custom_string_1, c\.custom_string_2, c\.custom_string_3, c\.custom_string_4, c\.custom_string_5, c\.custom_number_1, c\.custom_number_2, c\.custom_number_3, c\.custom_number_4, c\.custom_number_5, c\.custom_datetime_1, c\.custom_datetime_2, c\.custom_datetime_3, c\.custom_datetime_4, c\.custom_datetime_5, c\.custom_json_1, c\.custom_json_2, c\.custom_json_3, c\.custom_json_4, c\.custom_json_5, c\.created_at, c\.updated_at, c\.db_created_at, c\.db_updated_at, c\.tracking_opens_consent, c\.tracking_clicks_consent, c\.tracking_consent_updated_at, c\.tracking_consent_source`

// setupMockDB creates a mock database and sqlmock for testing
func setupMockDB(t *testing.T) (*sql.DB, sqlmock.Sqlmock, func()) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	require.NoError(t, err, "Failed to create mock database")

	cleanup := func() {
		_ = db.Close()
	}

	return db, mock, cleanup
}

func TestGetContactByEmail(t *testing.T) {
	db, mock, cleanup := setupMockDB(t)
	defer cleanup()

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	workspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(db, nil).AnyTimes()

	repo := NewContactRepository(workspaceRepo)
	now := time.Now().UTC().Truncate(time.Microsecond)
	email := "test@example.com"

	// Test case 1: Contact found
	rows := sqlmock.NewRows([]string{
		"id", "email", "external_id", "timezone", "language",
		"first_name", "last_name", "full_name", "phone", "address_line_1", "address_line_2",
		"country", "postcode", "state", "job_title",
		"custom_string_1", "custom_string_2", "custom_string_3", "custom_string_4", "custom_string_5",
		"custom_number_1", "custom_number_2", "custom_number_3", "custom_number_4", "custom_number_5",
		"custom_datetime_1", "custom_datetime_2", "custom_datetime_3", "custom_datetime_4", "custom_datetime_5",
		"custom_json_1", "custom_json_2", "custom_json_3", "custom_json_4", "custom_json_5",
		"created_at", "updated_at", "db_created_at", "db_updated_at", "tracking_opens_consent", "tracking_clicks_consent", "tracking_consent_updated_at", "tracking_consent_source",
	}).
		AddRow("0190a1b2-0000-7000-8000-000000000001",
			email, "ext123", "Europe/Paris", "en-US",
			"John", "Doe", "John Doe", "+1234567890", "123 Main St", "Apt 4B",
			"USA", "12345", "CA", "Developer",
			"Custom 1", "Custom 2", "Custom 3", "Custom 4", "Custom 5",
			42.0, 43.0, 44.0, 45.0, 46.0,
			now, now, now, now, now,
			[]byte(`{"key": "value1"}`), []byte(`{"key": "value2"}`), []byte(`{"key": "value3"}`), []byte(`{"key": "value4"}`), []byte(`{"key": "value5"}`),
			now, now, now, now, nil, nil, nil, nil,
		)

	mock.ExpectQuery(`SELECT ` + contactColumnsPattern + ` FROM contacts c WHERE c.email = \$1`).
		WithArgs(email).
		WillReturnRows(rows)

	// Set up expectations for contact lists query
	listRows := sqlmock.NewRows([]string{
		"list_id", "status", "created_at", "updated_at", "deleted_at", "list_name",
	}).AddRow(
		"list1", "active", now, now, nil, "Marketing List",
	)

	mock.ExpectQuery(`SELECT cl\.list_id, cl\.status, cl\.created_at, cl\.updated_at, cl\.deleted_at, l\.name as list_name FROM contact_lists cl JOIN lists l ON cl\.list_id = l\.id WHERE cl\.contact_id = \$1 AND l\.deleted_at IS NULL AND cl\.deleted_at IS NULL`).
		WithArgs("0190a1b2-0000-7000-8000-000000000001").
		WillReturnRows(listRows)

	// Set up expectations for contact segments query
	segmentRows := sqlmock.NewRows([]string{
		"segment_id", "version", "matched_at", "computed_at", "segment_name", "segment_color",
	}).AddRow(
		"segment1", int64(1), now, now, "Active Users", "#FF5733",
	)

	mock.ExpectQuery(`SELECT cs\.segment_id, cs\.version, cs\.matched_at, cs\.computed_at, s\.name as segment_name, s\.color as segment_color FROM contact_segments cs JOIN segments s ON cs\.segment_id = s\.id WHERE cs\.contact_id = \$1`).
		WithArgs("0190a1b2-0000-7000-8000-000000000001").
		WillReturnRows(segmentRows)

	contact, err := repo.GetContactByEmail(context.Background(), "workspace123", email)
	require.NoError(t, err)
	assert.Equal(t, email, contact.Email)
	assert.Len(t, contact.ContactLists, 1)
	assert.Equal(t, "list1", contact.ContactLists[0].ListID)
	assert.Equal(t, "Marketing List", contact.ContactLists[0].ListName)
	assert.Len(t, contact.ContactSegments, 1)
	assert.Equal(t, "segment1", contact.ContactSegments[0].SegmentID)
	assert.Equal(t, int64(1), contact.ContactSegments[0].Version)

	// Test case 2: Contact not found
	mock.ExpectQuery(`SELECT ` + contactColumnsPattern + ` FROM contacts c WHERE c.email = \$1`).
		WithArgs("nonexistent@example.com").
		WillReturnError(sql.ErrNoRows)

	_, err = repo.GetContactByEmail(context.Background(), "workspace123", "nonexistent@example.com")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "contact not found")
}

func TestGetContactByExternalID(t *testing.T) {
	db, mock, cleanup := setupMockDB(t)
	defer cleanup()

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	workspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(db, nil).AnyTimes()

	repo := NewContactRepository(workspaceRepo)
	now := time.Now().UTC().Truncate(time.Microsecond)
	externalID := "ext123"
	email := "test@example.com"

	// Test case 1: Contact found
	rows := sqlmock.NewRows([]string{
		"id", "email", "external_id", "timezone", "language",
		"first_name", "last_name", "full_name", "phone", "address_line_1", "address_line_2",
		"country", "postcode", "state", "job_title",
		"custom_string_1", "custom_string_2", "custom_string_3", "custom_string_4", "custom_string_5",
		"custom_number_1", "custom_number_2", "custom_number_3", "custom_number_4", "custom_number_5",
		"custom_datetime_1", "custom_datetime_2", "custom_datetime_3", "custom_datetime_4", "custom_datetime_5",
		"custom_json_1", "custom_json_2", "custom_json_3", "custom_json_4", "custom_json_5",
		"created_at", "updated_at", "db_created_at", "db_updated_at", "tracking_opens_consent", "tracking_clicks_consent", "tracking_consent_updated_at", "tracking_consent_source",
	}).
		AddRow("0190a1b2-0000-7000-8000-000000000001",
			email, externalID, "Europe/Paris", "en-US",
			"John", "Doe", "John Doe", "+1234567890", "123 Main St", "Apt 4B",
			"USA", "12345", "CA", "Developer",
			"Custom 1", "Custom 2", "Custom 3", "Custom 4", "Custom 5",
			42.0, 43.0, 44.0, 45.0, 46.0,
			now, now, now, now, now,
			[]byte(`{"key": "value1"}`), []byte(`{"key": "value2"}`), []byte(`{"key": "value3"}`), []byte(`{"key": "value4"}`), []byte(`{"key": "value5"}`),
			now, now, now, now, nil, nil, nil, nil,
		)

	mock.ExpectQuery(`SELECT ` + contactColumnsPattern + ` FROM contacts c WHERE c.external_id = \$1`).
		WithArgs(externalID).
		WillReturnRows(rows)

	// Set up expectations for contact lists query
	listRows := sqlmock.NewRows([]string{
		"list_id", "status", "created_at", "updated_at", "deleted_at", "list_name",
	}).AddRow(
		"list1", "active", now, now, nil, "Marketing List",
	)

	mock.ExpectQuery(`SELECT cl\.list_id, cl\.status, cl\.created_at, cl\.updated_at, cl\.deleted_at, l\.name as list_name FROM contact_lists cl JOIN lists l ON cl\.list_id = l\.id WHERE cl\.contact_id = \$1 AND l\.deleted_at IS NULL AND cl\.deleted_at IS NULL`).
		WithArgs("0190a1b2-0000-7000-8000-000000000001").
		WillReturnRows(listRows)

	// Set up expectations for contact segments query
	segmentRows := sqlmock.NewRows([]string{
		"segment_id", "version", "matched_at", "computed_at", "segment_name", "segment_color",
	}).AddRow(
		"segment1", int64(1), now, now, "Active Users", "#FF5733",
	)

	mock.ExpectQuery(`SELECT cs\.segment_id, cs\.version, cs\.matched_at, cs\.computed_at, s\.name as segment_name, s\.color as segment_color FROM contact_segments cs JOIN segments s ON cs\.segment_id = s\.id WHERE cs\.contact_id = \$1`).
		WithArgs("0190a1b2-0000-7000-8000-000000000001").
		WillReturnRows(segmentRows)

	contact, err := repo.GetContactByExternalID(context.Background(), "workspace123", externalID)
	require.NoError(t, err)
	assert.Equal(t, email, contact.Email)
	assert.Equal(t, externalID, contact.ExternalID.String)
	assert.Len(t, contact.ContactLists, 1)
	assert.Equal(t, "list1", contact.ContactLists[0].ListID)
	assert.Equal(t, "Marketing List", contact.ContactLists[0].ListName)
	assert.Len(t, contact.ContactSegments, 1)
	assert.Equal(t, "segment1", contact.ContactSegments[0].SegmentID)

	// Test case 2: Contact not found
	mock.ExpectQuery(`SELECT ` + contactColumnsPattern + ` FROM contacts c WHERE c.external_id = \$1`).
		WithArgs("nonexistent-ext-id").
		WillReturnError(sql.ErrNoRows)

	_, err = repo.GetContactByExternalID(context.Background(), "workspace123", "nonexistent-ext-id")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "contact not found")

	// Test: get contact by external ID successful case
	t.Run("successful_case", func(t *testing.T) {
		externalID := "e-123"
		email := "test@example.com"

		rows := sqlmock.NewRows([]string{
			"id", "email", "external_id", "timezone", "language",
			"first_name", "last_name", "full_name", "phone",
			"address_line_1", "address_line_2", "country", "postcode", "state",
			"job_title", "custom_string_1", "custom_string_2", "custom_string_3", "custom_string_4",
			"custom_string_5", "custom_number_1", "custom_number_2", "custom_number_3",
			"custom_number_4", "custom_number_5", "custom_datetime_1", "custom_datetime_2",
			"custom_datetime_3", "custom_datetime_4", "custom_datetime_5",
			"custom_json_1", "custom_json_2", "custom_json_3", "custom_json_4", "custom_json_5",
			"created_at", "updated_at", "db_created_at", "db_updated_at", "tracking_opens_consent", "tracking_clicks_consent", "tracking_consent_updated_at", "tracking_consent_source",
		}).AddRow("0190a1b2-0000-7000-8000-000000000001",
			email, "e-123", "Europe/Paris", "en-US", "John", "Doe", "John Doe", "", "", "", "", "", "", "",
			"", "", "", "", "", 0, 0, 0, 0, 0, time.Time{}, time.Time{}, time.Time{}, time.Time{}, time.Time{},
			[]byte("{}"), []byte("{}"), []byte("{}"), []byte("{}"), []byte("{}"),
			time.Now(), time.Now(), time.Now(), time.Now(), nil, nil, nil, nil,
		)

		mock.ExpectQuery(`SELECT ` + contactColumnsPattern + ` FROM contacts c WHERE c.external_id = \$1`).
			WithArgs(externalID).
			WillReturnRows(rows)

		// Set up expectations for contact lists query (empty result)
		listRows := sqlmock.NewRows([]string{
			"list_id", "status", "created_at", "updated_at", "deleted_at", "list_name",
		})

		mock.ExpectQuery(`SELECT cl\.list_id, cl\.status, cl\.created_at, cl\.updated_at, cl\.deleted_at, l\.name as list_name FROM contact_lists cl JOIN lists l ON cl\.list_id = l\.id WHERE cl\.contact_id = \$1 AND l\.deleted_at IS NULL AND cl\.deleted_at IS NULL`).
			WithArgs("0190a1b2-0000-7000-8000-000000000001").
			WillReturnRows(listRows)

		// Set up expectations for contact segments query (empty result)
		segmentRows := sqlmock.NewRows([]string{
			"segment_id", "version", "matched_at", "computed_at", "segment_name", "segment_color",
		})

		mock.ExpectQuery(`SELECT cs\.segment_id, cs\.version, cs\.matched_at, cs\.computed_at, s\.name as segment_name, s\.color as segment_color FROM contact_segments cs JOIN segments s ON cs\.segment_id = s\.id WHERE cs\.contact_id = \$1`).
			WithArgs("0190a1b2-0000-7000-8000-000000000001").
			WillReturnRows(segmentRows)

		// Act
		contact, err := repo.GetContactByExternalID(context.Background(), "workspace123", externalID)

		// Assert
		require.NoError(t, err)
		require.NotNil(t, contact)
		assert.Equal(t, email, contact.Email)
		assert.Equal(t, "e-123", contact.ExternalID.String)
		assert.Empty(t, contact.ContactLists)
		assert.Empty(t, contact.ContactSegments)
		assert.NoError(t, mock.ExpectationsWereMet())
	})
}

// Add a test for the new fetchContact method
func TestFetchContact(t *testing.T) {
	db, mock, cleanup := setupMockDB(t)
	defer cleanup()

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	workspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(db, nil).AnyTimes()

	repo := NewContactRepository(workspaceRepo)
	now := time.Now().UTC().Truncate(time.Microsecond)
	email := "test@example.com"

	t.Run("with custom filter", func(t *testing.T) {
		// Test with a custom filter (phone number)
		rows := sqlmock.NewRows([]string{
			"id", "email", "external_id", "timezone", "language",
			"first_name", "last_name", "full_name", "phone", "address_line_1", "address_line_2",
			"country", "postcode", "state", "job_title",
			"custom_string_1", "custom_string_2", "custom_string_3", "custom_string_4", "custom_string_5",
			"custom_number_1", "custom_number_2", "custom_number_3", "custom_number_4", "custom_number_5",
			"custom_datetime_1", "custom_datetime_2", "custom_datetime_3", "custom_datetime_4", "custom_datetime_5",
			"custom_json_1", "custom_json_2", "custom_json_3", "custom_json_4", "custom_json_5",
			"created_at", "updated_at", "db_created_at", "db_updated_at", "tracking_opens_consent", "tracking_clicks_consent", "tracking_consent_updated_at", "tracking_consent_source",
		}).
			AddRow("0190a1b2-0000-7000-8000-000000000001",
				email, "ext123", "Europe/Paris", "en-US",
				"John", "Doe", "John Doe", "+1234567890", "123 Main St", "Apt 4B",
				"USA", "12345", "CA", "Developer",
				"Custom 1", "Custom 2", "Custom 3", "Custom 4", "Custom 5",
				42.0, 43.0, 44.0, 45.0, 46.0,
				now, now, now, now, now,
				[]byte(`{"key": "value1"}`), []byte(`{"key": "value2"}`), []byte(`{"key": "value3"}`), []byte(`{"key": "value4"}`), []byte(`{"key": "value5"}`),
				now, now, now, now, nil, nil, nil, nil,
			)

		phone := "+1234567890"
		mock.ExpectQuery(`SELECT ` + contactColumnsPattern + ` FROM contacts c WHERE c.phone = \$1`).
			WithArgs(phone).
			WillReturnRows(rows)

		// Set up expectations for contact lists query
		listRows := sqlmock.NewRows([]string{
			"list_id", "status", "created_at", "updated_at", "deleted_at", "list_name",
		}).AddRow(
			"list1", "active", now, now, nil, "Marketing List",
		).AddRow(
			"list2", "active", now, now, nil, "Newsletter",
		)

		mock.ExpectQuery(`SELECT cl\.list_id, cl\.status, cl\.created_at, cl\.updated_at, cl\.deleted_at, l\.name as list_name FROM contact_lists cl JOIN lists l ON cl\.list_id = l\.id WHERE cl\.contact_id = \$1 AND l\.deleted_at IS NULL AND cl\.deleted_at IS NULL`).
			WithArgs("0190a1b2-0000-7000-8000-000000000001").
			WillReturnRows(listRows)

		// Set up expectations for contact segments query
		segmentRows := sqlmock.NewRows([]string{
			"segment_id", "version", "matched_at", "computed_at", "segment_name", "segment_color",
		}).AddRow(
			"segment1", int64(1), now, now, "Active Users", "#FF5733",
		).AddRow(
			"segment2", int64(2), now, now, "Premium Users", "#00FF00",
		)

		mock.ExpectQuery(`SELECT cs\.segment_id, cs\.version, cs\.matched_at, cs\.computed_at, s\.name as segment_name, s\.color as segment_color FROM contact_segments cs JOIN segments s ON cs\.segment_id = s\.id WHERE cs\.contact_id = \$1`).
			WithArgs("0190a1b2-0000-7000-8000-000000000001").
			WillReturnRows(segmentRows)

		// Use the private method directly for testing
		contact, err := repo.(*contactRepository).fetchContact(context.Background(), "workspace123", sq.Eq{"c.phone": phone})
		require.NoError(t, err)
		assert.Equal(t, email, contact.Email)
		assert.Equal(t, phone, contact.Phone.String)
		assert.Len(t, contact.ContactLists, 2)
		assert.Equal(t, "list1", contact.ContactLists[0].ListID)
		assert.Equal(t, "Marketing List", contact.ContactLists[0].ListName)
		assert.Equal(t, "list2", contact.ContactLists[1].ListID)
		assert.Equal(t, "Newsletter", contact.ContactLists[1].ListName)
		assert.Len(t, contact.ContactSegments, 2)
		assert.Equal(t, "segment1", contact.ContactSegments[0].SegmentID)
		assert.Equal(t, "segment2", contact.ContactSegments[1].SegmentID)
	})

	t.Run("with error on contact lists query", func(t *testing.T) {
		rows := sqlmock.NewRows([]string{
			"id", "email", "external_id", "timezone", "language",
			"first_name", "last_name", "full_name", "phone", "address_line_1", "address_line_2",
			"country", "postcode", "state", "job_title",
			"custom_string_1", "custom_string_2", "custom_string_3", "custom_string_4", "custom_string_5",
			"custom_number_1", "custom_number_2", "custom_number_3", "custom_number_4", "custom_number_5",
			"custom_datetime_1", "custom_datetime_2", "custom_datetime_3", "custom_datetime_4", "custom_datetime_5",
			"custom_json_1", "custom_json_2", "custom_json_3", "custom_json_4", "custom_json_5",
			"created_at", "updated_at", "db_created_at", "db_updated_at", "tracking_opens_consent", "tracking_clicks_consent", "tracking_consent_updated_at", "tracking_consent_source",
		}).
			AddRow("0190a1b2-0000-7000-8000-000000000001",
				email, "ext123", "Europe/Paris", "en-US",
				"John", "Doe", "John Doe", "+1234567890", "123 Main St", "Apt 4B",
				"USA", "12345", "CA", "Developer",
				"Custom 1", "Custom 2", "Custom 3", "Custom 4", "Custom 5",
				42.0, 43.0, 44.0, 45.0, 46.0,
				now, now, now, now, now,
				[]byte(`{"key": "value1"}`), []byte(`{"key": "value2"}`), []byte(`{"key": "value3"}`), []byte(`{"key": "value4"}`), []byte(`{"key": "value5"}`),
				now, now, now, now, nil, nil, nil, nil,
			)

		mock.ExpectQuery(`SELECT ` + contactColumnsPattern + ` FROM contacts c WHERE c.email = \$1`).
			WithArgs(email).
			WillReturnRows(rows)

		// Set up expectations for contact lists query with error
		mock.ExpectQuery(`SELECT cl\.list_id, cl\.status, cl\.created_at, cl\.updated_at, cl\.deleted_at, l\.name as list_name FROM contact_lists cl JOIN lists l ON cl\.list_id = l\.id WHERE cl\.contact_id = \$1 AND l\.deleted_at IS NULL AND cl\.deleted_at IS NULL`).
			WithArgs("0190a1b2-0000-7000-8000-000000000001").
			WillReturnError(errors.New("database error"))

		// Use GetContactByEmail which uses fetchContact internally
		_, err := repo.GetContactByEmail(context.Background(), "workspace123", email)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to fetch contact lists")
	})
}

func TestGetContacts(t *testing.T) {
	t.Run("should get contacts with pagination", func(t *testing.T) {
		// Create a mock workspace database
		mockDB, mock, cleanup := setupMockDB(t)
		defer cleanup()

		// Create a new repository with the mock DB
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		workspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(mockDB, nil).AnyTimes()

		repo := NewContactRepository(workspaceRepo)

		// Set up expectations for the workspace database query
		rows := sqlmock.NewRows([]string{
			"id", "email", "external_id", "timezone", "language", "first_name", "last_name", "full_name",
			"phone", "address_line_1", "address_line_2", "country", "postcode", "state",
			"job_title", "custom_string_1", "custom_string_2", "custom_string_3", "custom_string_4",
			"custom_string_5", "custom_number_1", "custom_number_2", "custom_number_3",
			"custom_number_4", "custom_number_5", "custom_datetime_1", "custom_datetime_2",
			"custom_datetime_3", "custom_datetime_4", "custom_datetime_5",
			"custom_json_1", "custom_json_2", "custom_json_3", "custom_json_4",
			"custom_json_5", "created_at", "updated_at", "db_created_at", "db_updated_at", "tracking_opens_consent", "tracking_clicks_consent", "tracking_consent_updated_at", "tracking_consent_source",
		}).AddRow("0190a1b2-0000-7000-8000-000000000001",
			"test@example.com", "ext123", "UTC", "en", "John", "Doe", "John Doe",
			"+1234567890", "123 Main St", "Apt 4B", "US", "12345", "CA",
			"Engineer",
			"custom1", "custom2", "custom3", "custom4", "custom5",
			1.0, 2.0, 3.0, 4.0, 5.0,
			time.Now(), time.Now(), time.Now(), time.Now(), time.Now(),
			[]byte(`{"key": "value"}`), []byte(`{"key": "value"}`), []byte(`{"key": "value"}`),
			[]byte(`{"key": "value"}`), []byte(`{"key": "value"}`),
			time.Now(), time.Now(), time.Now(), time.Now(), nil, nil, nil, nil,
		)

		mock.ExpectQuery(`SELECT ` + contactColumnsPattern + ` FROM contacts c ORDER BY c\.created_at DESC, c\.email ASC LIMIT 11`).
			WithArgs().
			WillReturnRows(rows)

		// Set up expectations for the contact lists query
		listRows := sqlmock.NewRows([]string{
			"contact_id", "list_id", "status", "created_at", "updated_at", "list_name",
		}).AddRow(
			"0190a1b2-0000-7000-8000-000000000001", "list1", "active", time.Now(), time.Now(), "Marketing List",
		)

		mock.ExpectQuery(`SELECT cl\.contact_id, cl\.list_id, cl\.status, cl\.created_at, cl\.updated_at, l\.name as list_name FROM contact_lists cl JOIN lists l ON cl\.list_id = l\.id WHERE cl\.contact_id IN \(\$1\) AND cl\.deleted_at IS NULL AND l\.deleted_at IS NULL`).
			WithArgs("0190a1b2-0000-7000-8000-000000000001").
			WillReturnRows(listRows)

		// Set up expectations for contact segments query
		segmentRows := sqlmock.NewRows([]string{
			"contact_id", "segment_id", "version", "matched_at", "computed_at", "segment_name", "segment_color",
		}).AddRow(
			"0190a1b2-0000-7000-8000-000000000001", "segment1", int64(1), time.Now(), time.Now(), "Active Users", "#FF5733",
		)

		mock.ExpectQuery(`SELECT cs\.contact_id, cs\.segment_id, cs\.version, cs\.matched_at, cs\.computed_at, s\.name as segment_name, s\.color as segment_color FROM contact_segments cs JOIN segments s ON cs\.segment_id = s\.id WHERE cs\.contact_id IN \(\$1\)`).
			WithArgs("0190a1b2-0000-7000-8000-000000000001").
			WillReturnRows(segmentRows)

		req := &domain.GetContactsRequest{
			WorkspaceID:      "workspace123",
			Limit:            10,
			WithContactLists: true,
		}

		resp, err := repo.GetContacts(context.Background(), req)
		require.NoError(t, err)
		require.Len(t, resp.Contacts, 1)
		assert.Equal(t, "test@example.com", resp.Contacts[0].Email)
		assert.Len(t, resp.Contacts[0].ContactLists, 1)
		assert.Equal(t, "list1", resp.Contacts[0].ContactLists[0].ListID)
		assert.Equal(t, domain.ContactListStatusActive, resp.Contacts[0].ContactLists[0].Status)
		assert.Equal(t, "Marketing List", resp.Contacts[0].ContactLists[0].ListName)
		assert.Len(t, resp.Contacts[0].ContactSegments, 1)
		assert.Equal(t, "segment1", resp.Contacts[0].ContactSegments[0].SegmentID)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("should get contacts with multiple filters", func(t *testing.T) {
		// Create a mock workspace database
		mockDB, mock, cleanup := setupMockDB(t)
		defer cleanup()

		// Create a new repository with the mock DB
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		workspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(mockDB, nil).AnyTimes()

		repo := NewContactRepository(workspaceRepo)

		// Set up expectations for the workspace database query
		rows := sqlmock.NewRows([]string{
			"id", "email", "external_id", "timezone", "language", "first_name", "last_name", "full_name",
			"phone", "address_line_1", "address_line_2", "country", "postcode", "state",
			"job_title", "custom_string_1", "custom_string_2", "custom_string_3", "custom_string_4",
			"custom_string_5", "custom_number_1", "custom_number_2", "custom_number_3",
			"custom_number_4", "custom_number_5", "custom_datetime_1", "custom_datetime_2",
			"custom_datetime_3", "custom_datetime_4", "custom_datetime_5",
			"custom_json_1", "custom_json_2", "custom_json_3", "custom_json_4",
			"custom_json_5", "created_at", "updated_at", "db_created_at", "db_updated_at", "tracking_opens_consent", "tracking_clicks_consent", "tracking_consent_updated_at", "tracking_consent_source",
		}).AddRow("0190a1b2-0000-7000-8000-000000000001",
			"test@example.com", "ext123", "UTC", "en", "John", "Doe", "John Doe",
			"+1234567890", "123 Main St", "Apt 4B", "US", "12345", "CA",
			"Engineer",
			"custom1", "custom2", "custom3", "custom4", "custom5",
			1.0, 2.0, 3.0, 4.0, 5.0,
			time.Now(), time.Now(), time.Now(), time.Now(), time.Now(),
			[]byte(`{"key": "value"}`), []byte(`{"key": "value"}`), []byte(`{"key": "value"}`),
			[]byte(`{"key": "value"}`), []byte(`{"key": "value"}`),
			time.Now(), time.Now(), time.Now(), time.Now(), nil, nil, nil, nil,
		)

		mock.ExpectQuery(`SELECT `+contactColumnsPattern+` FROM contacts c WHERE c\.email ILIKE \$1 AND c\.first_name ILIKE \$2 AND c\.country ILIKE \$3 ORDER BY c\.created_at DESC, c\.email ASC LIMIT 11`).
			WithArgs("%test@example.com%", "%John%", "%US%").
			WillReturnRows(rows)

		// Set up expectations for the contact lists query
		listRows := sqlmock.NewRows([]string{
			"contact_id", "list_id", "status", "created_at", "updated_at", "list_name",
		}).AddRow(
			"0190a1b2-0000-7000-8000-000000000001", "list1", "active", time.Now(), time.Now(), "Marketing List",
		)

		mock.ExpectQuery(`SELECT cl\.contact_id, cl\.list_id, cl\.status, cl\.created_at, cl\.updated_at, l\.name as list_name FROM contact_lists cl JOIN lists l ON cl\.list_id = l\.id WHERE cl\.contact_id IN \(\$1\) AND cl\.deleted_at IS NULL AND l\.deleted_at IS NULL`).
			WithArgs("0190a1b2-0000-7000-8000-000000000001").
			WillReturnRows(listRows)

		// Set up expectations for contact segments query
		segmentRows := sqlmock.NewRows([]string{
			"contact_id", "segment_id", "version", "matched_at", "computed_at", "segment_name", "segment_color",
		})
		mock.ExpectQuery(`SELECT cs\.contact_id, cs\.segment_id, cs\.version, cs\.matched_at, cs\.computed_at, s\.name as segment_name, s\.color as segment_color FROM contact_segments cs JOIN segments s ON cs\.segment_id = s\.id WHERE cs\.contact_id IN \(\$1\)`).
			WithArgs("0190a1b2-0000-7000-8000-000000000001").
			WillReturnRows(segmentRows)

		req := &domain.GetContactsRequest{
			WorkspaceID:      "workspace123",
			Email:            "test@example.com",
			FirstName:        "John",
			Country:          "US",
			Limit:            10,
			WithContactLists: true,
		}

		resp, err := repo.GetContacts(context.Background(), req)
		require.NoError(t, err)
		require.Len(t, resp.Contacts, 1)
		assert.Equal(t, "test@example.com", resp.Contacts[0].Email)
		assert.Len(t, resp.Contacts[0].ContactLists, 1)
		assert.Equal(t, "list1", resp.Contacts[0].ContactLists[0].ListID)
		assert.Equal(t, domain.ContactListStatusActive, resp.Contacts[0].ContactLists[0].Status)
		assert.Equal(t, "Marketing List", resp.Contacts[0].ContactLists[0].ListName)
		assert.Empty(t, resp.Contacts[0].ContactSegments)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("should handle cursor pagination with base64 encoding", func(t *testing.T) {
		// Create a mock workspace database
		mockDB, mock, cleanup := setupMockDB(t)
		defer cleanup()

		// Create a new repository with the mock DB
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		workspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(mockDB, nil).AnyTimes()

		repo := NewContactRepository(workspaceRepo)

		// Set up expectations for the workspace database query
		// Create multiple rows to trigger pagination
		now := time.Now()
		rows := sqlmock.NewRows([]string{
			"id", "email", "external_id", "timezone", "language", "first_name", "last_name", "full_name",
			"phone", "address_line_1", "address_line_2", "country", "postcode", "state",
			"job_title", "custom_string_1", "custom_string_2", "custom_string_3", "custom_string_4",
			"custom_string_5", "custom_number_1", "custom_number_2", "custom_number_3",
			"custom_number_4", "custom_number_5", "custom_datetime_1", "custom_datetime_2",
			"custom_datetime_3", "custom_datetime_4", "custom_datetime_5",
			"custom_json_1", "custom_json_2", "custom_json_3", "custom_json_4",
			"custom_json_5", "created_at", "updated_at", "db_created_at", "db_updated_at", "tracking_opens_consent", "tracking_clicks_consent", "tracking_consent_updated_at", "tracking_consent_source",
		})

		// Add multiple contacts to ensure pagination works
		for i := 1; i <= 11; i++ { // 11 to trigger the limit+1 logic
			rows.AddRow(fmt.Sprintf("0190a1b2-0000-7000-8000-%012d", i),
				fmt.Sprintf("test%d@example.com", i), fmt.Sprintf("ext%d", i), "UTC", "en",
				fmt.Sprintf("First%d", i), fmt.Sprintf("Last%d", i), fmt.Sprintf("First%d Last%d", i, i),
				fmt.Sprintf("+%d", i), "123 Main St", "Apt 4B", "US", "12345", "CA",
				"Engineer",
				"custom1", "custom2", "custom3", "custom4", "custom5",
				1.0, 2.0, 3.0, 4.0, 5.0,
				now, now, now, now, now,
				[]byte(`{"key": "value"}`), []byte(`{"key": "value"}`), []byte(`{"key": "value"}`),
				[]byte(`{"key": "value"}`), []byte(`{"key": "value"}`),
				now.Add(time.Duration(-i)*time.Hour), now, now.Add(time.Duration(-i)*time.Hour), now, nil, nil, nil, nil, // Use decreasing created_at times
			)
		}

		// Use nanosecond precision to match the cursor format
		cursorTime := time.Now()
		cursorEmail := "previous@example.com"
		cursorStr := fmt.Sprintf("%s~%s", cursorTime.Format(time.RFC3339Nano), cursorEmail)
		encodedCursor := base64.StdEncoding.EncodeToString([]byte(cursorStr))

		// Parse the time back from the string to ensure it matches exactly what the test expects
		parsedTime, _ := time.Parse(time.RFC3339Nano, cursorTime.Format(time.RFC3339Nano))

		// The query should have compound condition for cursor-based pagination
		// Use a simpler regex pattern that's more forgiving of whitespace variations
		mock.ExpectQuery(`SELECT `+contactColumnsPattern+` FROM contacts c WHERE \(c\.created_at < \$1 OR \(c\.created_at = \$2 AND c\.email > \$3\)\) ORDER BY c\.created_at DESC, c\.email ASC LIMIT 11`).
			WithArgs(parsedTime, parsedTime, cursorEmail).
			WillReturnRows(rows)

		// Set up expectations for the contact lists query - should have multiple contact ids
		emails := make([]string, 10) // We only get 10 because the 11th is cut off for pagination
		for i := 1; i <= 10; i++ {
			emails[i-1] = fmt.Sprintf("0190a1b2-0000-7000-8000-%012d", i)
		}

		// Create the expected SQL pattern for the IN query with multiple params
		// Use this simpler pattern to match the actual SQL generated
		sqlPattern := `SELECT cl\.contact_id, cl\.list_id, cl\.status, cl\.created_at, cl\.updated_at, l\.name as list_name FROM contact_lists cl JOIN lists l ON cl\.list_id = l\.id WHERE cl\.contact_id IN \(\$1,\$2,\$3,\$4,\$5,\$6,\$7,\$8,\$9,\$10\) AND cl\.deleted_at IS NULL AND l\.deleted_at IS NULL`

		listRows := sqlmock.NewRows([]string{
			"contact_id", "list_id", "status", "created_at", "updated_at", "list_name",
		})

		// Add contact list records for each email
		for _, email := range emails {
			listRows.AddRow(
				email, "list1", "active", now, now, "Marketing List",
			)
		}

		// Convert emails to proper args for the mock
		emailArgs := make([]driver.Value, len(emails))
		for i, email := range emails {
			emailArgs[i] = email
		}

		mock.ExpectQuery(sqlPattern).
			WithArgs(emailArgs...).
			WillReturnRows(listRows)

		// Set up expectations for contact segments query
		segmentSqlPattern := `SELECT cs\.contact_id, cs\.segment_id, cs\.version, cs\.matched_at, cs\.computed_at, s\.name as segment_name, s\.color as segment_color FROM contact_segments cs JOIN segments s ON cs\.segment_id = s\.id WHERE cs\.contact_id IN \(\$1,\$2,\$3,\$4,\$5,\$6,\$7,\$8,\$9,\$10\)`
		segmentRows := sqlmock.NewRows([]string{
			"contact_id", "segment_id", "version", "matched_at", "computed_at", "segment_name", "segment_color",
		})
		mock.ExpectQuery(segmentSqlPattern).
			WithArgs(emailArgs...).
			WillReturnRows(segmentRows)

		req := &domain.GetContactsRequest{
			WorkspaceID:      "workspace123",
			Cursor:           encodedCursor,
			Limit:            10,
			WithContactLists: true,
		}

		resp, err := repo.GetContacts(context.Background(), req)
		require.NoError(t, err)
		require.Len(t, resp.Contacts, 10) // Should get 10 contacts

		// Verify first and last contact
		assert.Equal(t, "test1@example.com", resp.Contacts[0].Email)
		assert.Equal(t, "test10@example.com", resp.Contacts[9].Email)

		// Verify contact lists
		for _, contact := range resp.Contacts {
			assert.Len(t, contact.ContactLists, 1)
			assert.Equal(t, "list1", contact.ContactLists[0].ListID)
			assert.Equal(t, domain.ContactListStatusActive, contact.ContactLists[0].Status)
			assert.Empty(t, contact.ContactSegments)
		}

		assert.NoError(t, mock.ExpectationsWereMet())

		// Verify the next cursor is base64 encoded and contains expected data
		require.NotEmpty(t, resp.NextCursor, "NextCursor should not be empty")

		decodedBytes, err := base64.StdEncoding.DecodeString(resp.NextCursor)
		require.NoError(t, err)

		cursorParts := strings.Split(string(decodedBytes), "~")
		require.Len(t, cursorParts, 2)

		_, err = time.Parse(time.RFC3339Nano, cursorParts[0])
		require.NoError(t, err)

		// The 10th contact email should be in the cursor (last item of the returned page)
		assert.Equal(t, "test10@example.com", cursorParts[1])
	})

	t.Run("should handle invalid base64 encoded cursor", func(t *testing.T) {
		// Create a mock workspace database
		mockDB, mock, cleanup := setupMockDB(t)
		defer cleanup()

		// Create a new repository with the mock DB
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		workspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(mockDB, nil).AnyTimes()

		repo := NewContactRepository(workspaceRepo)

		req := &domain.GetContactsRequest{
			WorkspaceID:      "workspace123",
			Cursor:           "invalid-base64-data",
			Limit:            10,
			WithContactLists: true,
		}

		_, err := repo.GetContacts(context.Background(), req)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid cursor encoding")
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("should handle invalid cursor format after base64 decoding", func(t *testing.T) {
		// Create a mock workspace database
		mockDB, mock, cleanup := setupMockDB(t)
		defer cleanup()

		// Create a new repository with the mock DB
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		workspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(mockDB, nil).AnyTimes()

		repo := NewContactRepository(workspaceRepo)

		// Create a cursor with invalid format (missing tilde separator)
		invalidCursor := base64.StdEncoding.EncodeToString([]byte("invalid-cursor-format"))

		req := &domain.GetContactsRequest{
			WorkspaceID:      "workspace123",
			Cursor:           invalidCursor,
			Limit:            10,
			WithContactLists: true,
		}

		_, err := repo.GetContacts(context.Background(), req)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid cursor format: expected timestamp~email")
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("should handle invalid timestamp in cursor", func(t *testing.T) {
		// Create a mock workspace database
		mockDB, mock, cleanup := setupMockDB(t)
		defer cleanup()

		// Create a new repository with the mock DB
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		workspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(mockDB, nil).AnyTimes()

		repo := NewContactRepository(workspaceRepo)

		// Create a cursor with invalid timestamp
		invalidCursor := base64.StdEncoding.EncodeToString([]byte("invalid-time~email@example.com"))

		req := &domain.GetContactsRequest{
			WorkspaceID:      "workspace123",
			Cursor:           invalidCursor,
			Limit:            10,
			WithContactLists: true,
		}

		_, err := repo.GetContacts(context.Background(), req)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid cursor timestamp format")
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("should handle workspace connection errors", func(t *testing.T) {
		// Create a new mock workspace repository without a DB
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		workspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(nil, errors.New("failed to get workspace connection")).AnyTimes()

		repo := NewContactRepository(workspaceRepo)

		req := &domain.GetContactsRequest{
			WorkspaceID:      "workspace123",
			Limit:            10,
			WithContactLists: true,
		}

		_, err := repo.GetContacts(context.Background(), req)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to get workspace connection")
	})

	t.Run("should handle complex filter combinations", func(t *testing.T) {
		// Create a mock workspace database
		mockDB, mock, cleanup := setupMockDB(t)
		defer cleanup()

		// Create a new repository with the mock DB
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		workspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(mockDB, nil).AnyTimes()

		repo := NewContactRepository(workspaceRepo)

		// Set up expectations for the workspace database query
		rows := sqlmock.NewRows([]string{
			"id", "email", "external_id", "timezone", "language", "first_name", "last_name", "full_name",
			"phone", "address_line_1", "address_line_2", "country", "postcode", "state",
			"job_title", "custom_string_1", "custom_string_2", "custom_string_3", "custom_string_4",
			"custom_string_5", "custom_number_1", "custom_number_2", "custom_number_3",
			"custom_number_4", "custom_number_5", "custom_datetime_1", "custom_datetime_2",
			"custom_datetime_3", "custom_datetime_4", "custom_datetime_5",
			"custom_json_1", "custom_json_2", "custom_json_3", "custom_json_4",
			"custom_json_5", "created_at", "updated_at", "db_created_at", "db_updated_at", "tracking_opens_consent", "tracking_clicks_consent", "tracking_consent_updated_at", "tracking_consent_source",
		}).AddRow("0190a1b2-0000-7000-8000-000000000001",
			"test@example.com", "ext123", "UTC", "en", "John", "Doe", "John Doe",
			"+1234567890", "123 Main St", "Apt 4B", "US", "12345", "CA",
			"Engineer",
			"custom1", "custom2", "custom3", "custom4", "custom5",
			1.0, 2.0, 3.0, 4.0, 5.0,
			time.Now(), time.Now(), time.Now(), time.Now(), time.Now(),
			[]byte(`{"key": "value"}`), []byte(`{"key": "value"}`), []byte(`{"key": "value"}`),
			[]byte(`{"key": "value"}`), []byte(`{"key": "value"}`),
			time.Now(), time.Now(), time.Now(), time.Now(), nil, nil, nil, nil,
		)

		mock.ExpectQuery(`SELECT `+contactColumnsPattern+` FROM contacts c WHERE c\.email ILIKE \$1 AND c\.external_id ILIKE \$2 AND c\.first_name ILIKE \$3 AND c\.last_name ILIKE \$4 AND c\.phone ILIKE \$5 AND c\.country ILIKE \$6 ORDER BY c\.created_at DESC, c\.email ASC LIMIT 11`).
			WithArgs("%test@example.com%", "%ext123%", "%John%", "%Doe%", "%+1234567890%", "%US%").
			WillReturnRows(rows)

		// Set up expectations for the contact lists query
		listRows := sqlmock.NewRows([]string{
			"contact_id", "list_id", "status", "created_at", "updated_at", "list_name",
		}).AddRow(
			"0190a1b2-0000-7000-8000-000000000001", "list1", "active", time.Now(), time.Now(), "Marketing List",
		)

		mock.ExpectQuery(`SELECT cl\.contact_id, cl\.list_id, cl\.status, cl\.created_at, cl\.updated_at, l\.name as list_name FROM contact_lists cl JOIN lists l ON cl\.list_id = l\.id WHERE cl\.contact_id IN \(\$1\) AND cl\.deleted_at IS NULL AND l\.deleted_at IS NULL`).
			WithArgs("0190a1b2-0000-7000-8000-000000000001").
			WillReturnRows(listRows)

		// Set up expectations for contact segments query
		segmentRows := sqlmock.NewRows([]string{
			"contact_id", "segment_id", "version", "matched_at", "computed_at", "segment_name", "segment_color",
		})
		mock.ExpectQuery(`SELECT cs\.contact_id, cs\.segment_id, cs\.version, cs\.matched_at, cs\.computed_at, s\.name as segment_name, s\.color as segment_color FROM contact_segments cs JOIN segments s ON cs\.segment_id = s\.id WHERE cs\.contact_id IN \(\$1\)`).
			WithArgs("0190a1b2-0000-7000-8000-000000000001").
			WillReturnRows(segmentRows)

		req := &domain.GetContactsRequest{
			WorkspaceID:      "workspace123",
			Email:            "test@example.com",
			ExternalID:       "ext123",
			FirstName:        "John",
			LastName:         "Doe",
			Phone:            "+1234567890",
			Country:          "US",
			Limit:            10,
			WithContactLists: true,
		}

		resp, err := repo.GetContacts(context.Background(), req)
		require.NoError(t, err)
		require.Len(t, resp.Contacts, 1)
		assert.Equal(t, "test@example.com", resp.Contacts[0].Email)
		assert.Len(t, resp.Contacts[0].ContactLists, 1)
		assert.Equal(t, "list1", resp.Contacts[0].ContactLists[0].ListID)
		assert.Equal(t, domain.ContactListStatusActive, resp.Contacts[0].ContactLists[0].Status)
		assert.Equal(t, "Marketing List", resp.Contacts[0].ContactLists[0].ListName)
		assert.Empty(t, resp.Contacts[0].ContactSegments)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("should handle database query errors", func(t *testing.T) {
		// Create a mock workspace database
		mockDB, mock, cleanup := setupMockDB(t)
		defer cleanup()

		// Create a new repository with the mock DB
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		workspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(mockDB, nil).AnyTimes()

		repo := NewContactRepository(workspaceRepo)

		// Set up expectations for the query to fail
		mock.ExpectQuery(`SELECT ` + contactColumnsPattern + ` FROM contacts c ORDER BY c\.created_at DESC, c\.email ASC LIMIT 11`).
			WithArgs().
			WillReturnError(errors.New("database query error"))

		req := &domain.GetContactsRequest{
			WorkspaceID:      "workspace123",
			Limit:            10,
			WithContactLists: false,
		}

		_, err := repo.GetContacts(context.Background(), req)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to execute query")
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("should filter contacts by list_id", func(t *testing.T) {
		// Create a mock workspace database
		mockDB, mock, cleanup := setupMockDB(t)
		defer cleanup()

		// Create a new repository with the mock DB
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		workspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(mockDB, nil).AnyTimes()

		repo := NewContactRepository(workspaceRepo)

		// Set up expectations for the workspace database query with EXISTS subquery
		rows := sqlmock.NewRows([]string{
			"id", "email", "external_id", "timezone", "language", "first_name", "last_name", "full_name",
			"phone", "address_line_1", "address_line_2", "country", "postcode", "state",
			"job_title", "custom_string_1", "custom_string_2", "custom_string_3", "custom_string_4",
			"custom_string_5", "custom_number_1", "custom_number_2", "custom_number_3",
			"custom_number_4", "custom_number_5", "custom_datetime_1", "custom_datetime_2",
			"custom_datetime_3", "custom_datetime_4", "custom_datetime_5",
			"custom_json_1", "custom_json_2", "custom_json_3", "custom_json_4",
			"custom_json_5", "created_at", "updated_at", "db_created_at", "db_updated_at", "tracking_opens_consent", "tracking_clicks_consent", "tracking_consent_updated_at", "tracking_consent_source",
		}).AddRow("0190a1b2-0000-7000-8000-000000000001",
			"test@example.com", "ext123", "UTC", "en", "John", "Doe", "John Doe",
			"+1234567890", "123 Main St", "Apt 4B", "US", "12345", "CA",
			"Engineer",
			"custom1", "custom2", "custom3", "custom4", "custom5",
			1.0, 2.0, 3.0, 4.0, 5.0,
			time.Now(), time.Now(), time.Now(), time.Now(), time.Now(),
			[]byte(`{"key": "value"}`), []byte(`{"key": "value"}`), []byte(`{"key": "value"}`),
			[]byte(`{"key": "value"}`), []byte(`{"key": "value"}`),
			time.Now(), time.Now(), time.Now(), time.Now(), nil, nil, nil, nil,
		)

		// Match the query using a regex pattern that includes the EXISTS subquery
		mock.ExpectQuery(`SELECT ` + contactColumnsPattern + ` FROM contacts c WHERE EXISTS \(SELECT 1 FROM contact_lists cl WHERE cl\.contact_id = c\.id AND cl\.deleted_at IS NULL AND cl\.list_id = \$1\) ORDER BY c\.created_at DESC, c\.email ASC LIMIT 11`).
			WithArgs("list123").
			WillReturnRows(rows)

		// Set up expectations for the contact lists query (should fetch ALL lists, not just the one used for filtering)
		listRows := sqlmock.NewRows([]string{
			"contact_id", "list_id", "status", "created_at", "updated_at", "list_name",
		}).
			AddRow("0190a1b2-0000-7000-8000-000000000001", "list123", "active", time.Now(), time.Now(), "Marketing List").
			AddRow("0190a1b2-0000-7000-8000-000000000001", "list456", "active", time.Now(), time.Now(), "Sales List")

		mock.ExpectQuery(`SELECT cl\.contact_id, cl\.list_id, cl\.status, cl\.created_at, cl\.updated_at, l\.name as list_name FROM contact_lists cl JOIN lists l ON cl\.list_id = l\.id WHERE cl\.contact_id IN \(\$1\) AND cl\.deleted_at IS NULL AND l\.deleted_at IS NULL`).
			WithArgs("0190a1b2-0000-7000-8000-000000000001").
			WillReturnRows(listRows)

		// Set up expectations for contact segments query
		segmentRows := sqlmock.NewRows([]string{
			"contact_id", "segment_id", "version", "matched_at", "computed_at", "segment_name", "segment_color",
		})
		mock.ExpectQuery(`SELECT cs\.contact_id, cs\.segment_id, cs\.version, cs\.matched_at, cs\.computed_at, s\.name as segment_name, s\.color as segment_color FROM contact_segments cs JOIN segments s ON cs\.segment_id = s\.id WHERE cs\.contact_id IN \(\$1\)`).
			WithArgs("0190a1b2-0000-7000-8000-000000000001").
			WillReturnRows(segmentRows)

		req := &domain.GetContactsRequest{
			WorkspaceID:      "workspace123",
			ListID:           "list123",
			Limit:            10,
			WithContactLists: true,
		}

		resp, err := repo.GetContacts(context.Background(), req)
		require.NoError(t, err)
		require.Len(t, resp.Contacts, 1)
		assert.Equal(t, "test@example.com", resp.Contacts[0].Email)

		// Should return ALL lists the contact belongs to (both list123 and list456)
		require.Len(t, resp.Contacts[0].ContactLists, 2)
		assert.Contains(t, []string{resp.Contacts[0].ContactLists[0].ListID, resp.Contacts[0].ContactLists[1].ListID}, "list123")
		assert.Contains(t, []string{resp.Contacts[0].ContactLists[0].ListID, resp.Contacts[0].ContactLists[1].ListID}, "list456")
		assert.Empty(t, resp.Contacts[0].ContactSegments)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("should filter contacts by contact_list_status", func(t *testing.T) {
		// Create a mock workspace database
		mockDB, mock, cleanup := setupMockDB(t)
		defer cleanup()

		// Create a new repository with the mock DB
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		workspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(mockDB, nil).AnyTimes()

		repo := NewContactRepository(workspaceRepo)

		// Set up expectations for the workspace database query with EXISTS subquery
		rows := sqlmock.NewRows([]string{
			"id", "email", "external_id", "timezone", "language", "first_name", "last_name", "full_name",
			"phone", "address_line_1", "address_line_2", "country", "postcode", "state",
			"job_title", "custom_string_1", "custom_string_2", "custom_string_3", "custom_string_4",
			"custom_string_5", "custom_number_1", "custom_number_2", "custom_number_3",
			"custom_number_4", "custom_number_5", "custom_datetime_1", "custom_datetime_2",
			"custom_datetime_3", "custom_datetime_4", "custom_datetime_5",
			"custom_json_1", "custom_json_2", "custom_json_3", "custom_json_4",
			"custom_json_5", "created_at", "updated_at", "db_created_at", "db_updated_at", "tracking_opens_consent", "tracking_clicks_consent", "tracking_consent_updated_at", "tracking_consent_source",
		}).AddRow("0190a1b2-0000-7000-8000-000000000001",
			"test@example.com", "ext123", "UTC", "en", "John", "Doe", "John Doe",
			"+1234567890", "123 Main St", "Apt 4B", "US", "12345", "CA",
			"Engineer",
			"custom1", "custom2", "custom3", "custom4", "custom5",
			1.0, 2.0, 3.0, 4.0, 5.0,
			time.Now(), time.Now(), time.Now(), time.Now(), time.Now(),
			[]byte(`{"key": "value"}`), []byte(`{"key": "value"}`), []byte(`{"key": "value"}`),
			[]byte(`{"key": "value"}`), []byte(`{"key": "value"}`),
			time.Now(), time.Now(), time.Now(), time.Now(), nil, nil, nil, nil,
		)

		// Match the query using a regex pattern that includes the EXISTS subquery
		mock.ExpectQuery(`SELECT ` + contactColumnsPattern + ` FROM contacts c WHERE EXISTS \(SELECT 1 FROM contact_lists cl WHERE cl\.contact_id = c\.id AND cl\.deleted_at IS NULL AND cl\.status = \$1\) ORDER BY c\.created_at DESC, c\.email ASC LIMIT 11`).
			WithArgs(string(domain.ContactListStatusActive)).
			WillReturnRows(rows)

		// Set up expectations for the contact lists query
		listRows := sqlmock.NewRows([]string{
			"contact_id", "list_id", "status", "created_at", "updated_at", "list_name",
		}).
			AddRow("0190a1b2-0000-7000-8000-000000000001", "list123", "active", time.Now(), time.Now(), "Marketing List").
			AddRow("0190a1b2-0000-7000-8000-000000000001", "list456", "pending", time.Now(), time.Now(), "Sales List")

		mock.ExpectQuery(`SELECT cl\.contact_id, cl\.list_id, cl\.status, cl\.created_at, cl\.updated_at, l\.name as list_name FROM contact_lists cl JOIN lists l ON cl\.list_id = l\.id WHERE cl\.contact_id IN \(\$1\) AND cl\.deleted_at IS NULL AND l\.deleted_at IS NULL`).
			WithArgs("0190a1b2-0000-7000-8000-000000000001").
			WillReturnRows(listRows)

		// Set up expectations for contact segments query
		segmentRows := sqlmock.NewRows([]string{
			"contact_id", "segment_id", "version", "matched_at", "computed_at", "segment_name", "segment_color",
		})
		mock.ExpectQuery(`SELECT cs\.contact_id, cs\.segment_id, cs\.version, cs\.matched_at, cs\.computed_at, s\.name as segment_name, s\.color as segment_color FROM contact_segments cs JOIN segments s ON cs\.segment_id = s\.id WHERE cs\.contact_id IN \(\$1\)`).
			WithArgs("0190a1b2-0000-7000-8000-000000000001").
			WillReturnRows(segmentRows)

		req := &domain.GetContactsRequest{
			WorkspaceID:       "workspace123",
			ContactListStatus: string(domain.ContactListStatusActive),
			Limit:             10,
			WithContactLists:  true,
		}

		resp, err := repo.GetContacts(context.Background(), req)
		require.NoError(t, err)
		require.Len(t, resp.Contacts, 1)
		assert.Equal(t, "test@example.com", resp.Contacts[0].Email)

		// Should return ALL lists the contact belongs to (both active and pending)
		require.Len(t, resp.Contacts[0].ContactLists, 2)
		assert.Contains(t, []string{string(resp.Contacts[0].ContactLists[0].Status), string(resp.Contacts[0].ContactLists[1].Status)}, "active")
		assert.Contains(t, []string{string(resp.Contacts[0].ContactLists[0].Status), string(resp.Contacts[0].ContactLists[1].Status)}, "pending")
		assert.Empty(t, resp.Contacts[0].ContactSegments)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("should filter contacts by both list_id and contact_list_status", func(t *testing.T) {
		// Create a mock workspace database
		mockDB, mock, cleanup := setupMockDB(t)
		defer cleanup()

		// Create a new repository with the mock DB
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		workspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(mockDB, nil).AnyTimes()

		repo := NewContactRepository(workspaceRepo)

		// Set up expectations for the workspace database query with EXISTS subquery
		rows := sqlmock.NewRows([]string{
			"id", "email", "external_id", "timezone", "language", "first_name", "last_name", "full_name",
			"phone", "address_line_1", "address_line_2", "country", "postcode", "state",
			"job_title", "custom_string_1", "custom_string_2", "custom_string_3", "custom_string_4",
			"custom_string_5", "custom_number_1", "custom_number_2", "custom_number_3",
			"custom_number_4", "custom_number_5", "custom_datetime_1", "custom_datetime_2",
			"custom_datetime_3", "custom_datetime_4", "custom_datetime_5",
			"custom_json_1", "custom_json_2", "custom_json_3", "custom_json_4",
			"custom_json_5", "created_at", "updated_at", "db_created_at", "db_updated_at", "tracking_opens_consent", "tracking_clicks_consent", "tracking_consent_updated_at", "tracking_consent_source",
		}).AddRow("0190a1b2-0000-7000-8000-000000000001",
			"test@example.com", "ext123", "UTC", "en", "John", "Doe", "John Doe",
			"+1234567890", "123 Main St", "Apt 4B", "US", "12345", "CA",
			"Engineer",
			"custom1", "custom2", "custom3", "custom4", "custom5",
			1.0, 2.0, 3.0, 4.0, 5.0,
			time.Now(), time.Now(), time.Now(), time.Now(), time.Now(),
			[]byte(`{"key": "value"}`), []byte(`{"key": "value"}`), []byte(`{"key": "value"}`),
			[]byte(`{"key": "value"}`), []byte(`{"key": "value"}`),
			time.Now(), time.Now(), time.Now(), time.Now(), nil, nil, nil, nil,
		)

		// Match the query using a regex pattern that includes the EXISTS subquery with both list_id and status filters
		mock.ExpectQuery(`SELECT `+contactColumnsPattern+` FROM contacts c WHERE EXISTS \(SELECT 1 FROM contact_lists cl WHERE cl\.contact_id = c\.id AND cl\.deleted_at IS NULL AND cl\.list_id = \$1 AND cl\.status = \$2\) ORDER BY c\.created_at DESC, c\.email ASC LIMIT 11`).
			WithArgs("list123", string(domain.ContactListStatusActive)).
			WillReturnRows(rows)

		// Set up expectations for the contact lists query
		listRows := sqlmock.NewRows([]string{
			"contact_id", "list_id", "status", "created_at", "updated_at", "list_name",
		}).
			AddRow("0190a1b2-0000-7000-8000-000000000001", "list123", "active", time.Now(), time.Now(), "Marketing List").
			AddRow("0190a1b2-0000-7000-8000-000000000001", "list456", "pending", time.Now(), time.Now(), "Sales List")

		mock.ExpectQuery(`SELECT cl\.contact_id, cl\.list_id, cl\.status, cl\.created_at, cl\.updated_at, l\.name as list_name FROM contact_lists cl JOIN lists l ON cl\.list_id = l\.id WHERE cl\.contact_id IN \(\$1\) AND cl\.deleted_at IS NULL AND l\.deleted_at IS NULL`).
			WithArgs("0190a1b2-0000-7000-8000-000000000001").
			WillReturnRows(listRows)

		// Set up expectations for contact segments query
		segmentRows := sqlmock.NewRows([]string{
			"contact_id", "segment_id", "version", "matched_at", "computed_at", "segment_name", "segment_color",
		})
		mock.ExpectQuery(`SELECT cs\.contact_id, cs\.segment_id, cs\.version, cs\.matched_at, cs\.computed_at, s\.name as segment_name, s\.color as segment_color FROM contact_segments cs JOIN segments s ON cs\.segment_id = s\.id WHERE cs\.contact_id IN \(\$1\)`).
			WithArgs("0190a1b2-0000-7000-8000-000000000001").
			WillReturnRows(segmentRows)

		req := &domain.GetContactsRequest{
			WorkspaceID:       "workspace123",
			ListID:            "list123",
			ContactListStatus: string(domain.ContactListStatusActive),
			Limit:             10,
			WithContactLists:  true,
		}

		resp, err := repo.GetContacts(context.Background(), req)
		require.NoError(t, err)
		require.Len(t, resp.Contacts, 1)
		assert.Equal(t, "test@example.com", resp.Contacts[0].Email)

		// Should return ALL lists the contact belongs to
		require.Len(t, resp.Contacts[0].ContactLists, 2)
		assert.Empty(t, resp.Contacts[0].ContactSegments)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("should filter contacts by segments", func(t *testing.T) {
		// Create a mock workspace database
		mockDB, mock, cleanup := setupMockDB(t)
		defer cleanup()

		// Create a new repository with the mock DB
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		workspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(mockDB, nil).AnyTimes()

		repo := NewContactRepository(workspaceRepo)

		// Set up expectations for the workspace database query with EXISTS subquery for segments
		rows := sqlmock.NewRows([]string{
			"id", "email", "external_id", "timezone", "language", "first_name", "last_name", "full_name",
			"phone", "address_line_1", "address_line_2", "country", "postcode", "state",
			"job_title", "custom_string_1", "custom_string_2", "custom_string_3", "custom_string_4",
			"custom_string_5", "custom_number_1", "custom_number_2", "custom_number_3",
			"custom_number_4", "custom_number_5", "custom_datetime_1", "custom_datetime_2",
			"custom_datetime_3", "custom_datetime_4", "custom_datetime_5",
			"custom_json_1", "custom_json_2", "custom_json_3", "custom_json_4",
			"custom_json_5", "created_at", "updated_at", "db_created_at", "db_updated_at", "tracking_opens_consent", "tracking_clicks_consent", "tracking_consent_updated_at", "tracking_consent_source",
		}).AddRow("0190a1b2-0000-7000-8000-000000000001",
			"test@example.com", "ext123", "UTC", "en", "John", "Doe", "John Doe",
			"+1234567890", "123 Main St", "Apt 4B", "US", "12345", "CA",
			"Engineer",
			"custom1", "custom2", "custom3", "custom4", "custom5",
			1.0, 2.0, 3.0, 4.0, 5.0,
			time.Now(), time.Now(), time.Now(), time.Now(), time.Now(),
			[]byte(`{"key": "value"}`), []byte(`{"key": "value"}`), []byte(`{"key": "value"}`),
			[]byte(`{"key": "value"}`), []byte(`{"key": "value"}`),
			time.Now(), time.Now(), time.Now(), time.Now(), nil, nil, nil, nil,
		)

		// Match the query using a regex pattern that includes the EXISTS subquery for segments
		mock.ExpectQuery(`SELECT `+contactColumnsPattern+` FROM contacts c WHERE EXISTS \(SELECT 1 FROM contact_segments cs JOIN segments s ON cs\.segment_id = s\.id WHERE cs\.contact_id = c\.id AND cs\.segment_id IN \(\$1,\$2\)\) ORDER BY c\.created_at DESC, c\.email ASC LIMIT 11`).
			WithArgs("segment123", "segment456").
			WillReturnRows(rows)

		// Set up expectations for the contact lists query
		listRows := sqlmock.NewRows([]string{
			"contact_id", "list_id", "status", "created_at", "updated_at", "list_name",
		}).AddRow(
			"0190a1b2-0000-7000-8000-000000000001", "list1", "active", time.Now(), time.Now(), "Marketing List",
		)

		mock.ExpectQuery(`SELECT cl\.contact_id, cl\.list_id, cl\.status, cl\.created_at, cl\.updated_at, l\.name as list_name FROM contact_lists cl JOIN lists l ON cl\.list_id = l\.id WHERE cl\.contact_id IN \(\$1\) AND cl\.deleted_at IS NULL AND l\.deleted_at IS NULL`).
			WithArgs("0190a1b2-0000-7000-8000-000000000001").
			WillReturnRows(listRows)

		// Set up expectations for contact segments query - should return ALL segments the contact belongs to
		segmentRows := sqlmock.NewRows([]string{
			"contact_id", "segment_id", "version", "matched_at", "computed_at", "segment_name", "segment_color",
		}).
			AddRow("0190a1b2-0000-7000-8000-000000000001", "segment123", int64(1), time.Now(), time.Now(), "Active Users", "#FF5733").
			AddRow("0190a1b2-0000-7000-8000-000000000001", "segment456", int64(1), time.Now(), time.Now(), "Premium Users", "#00FF00").
			AddRow("0190a1b2-0000-7000-8000-000000000001", "segment789", int64(1), time.Now(), time.Now(), "New Users", "#0000FF")

		mock.ExpectQuery(`SELECT cs\.contact_id, cs\.segment_id, cs\.version, cs\.matched_at, cs\.computed_at, s\.name as segment_name, s\.color as segment_color FROM contact_segments cs JOIN segments s ON cs\.segment_id = s\.id WHERE cs\.contact_id IN \(\$1\)`).
			WithArgs("0190a1b2-0000-7000-8000-000000000001").
			WillReturnRows(segmentRows)

		req := &domain.GetContactsRequest{
			WorkspaceID:      "workspace123",
			Segments:         []string{"segment123", "segment456"},
			Limit:            10,
			WithContactLists: true,
		}

		resp, err := repo.GetContacts(context.Background(), req)
		require.NoError(t, err)
		require.Len(t, resp.Contacts, 1)
		assert.Equal(t, "test@example.com", resp.Contacts[0].Email)

		// Should return ALL segments the contact belongs to (including segment789 which wasn't in the filter)
		require.Len(t, resp.Contacts[0].ContactSegments, 3)
		segmentIDs := []string{
			resp.Contacts[0].ContactSegments[0].SegmentID,
			resp.Contacts[0].ContactSegments[1].SegmentID,
			resp.Contacts[0].ContactSegments[2].SegmentID,
		}
		assert.Contains(t, segmentIDs, "segment123")
		assert.Contains(t, segmentIDs, "segment456")
		assert.Contains(t, segmentIDs, "segment789")
		assert.Len(t, resp.Contacts[0].ContactLists, 1)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("should filter contacts by single segment", func(t *testing.T) {
		// Create a mock workspace database
		mockDB, mock, cleanup := setupMockDB(t)
		defer cleanup()

		// Create a new repository with the mock DB
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		workspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(mockDB, nil).AnyTimes()

		repo := NewContactRepository(workspaceRepo)

		// Set up expectations for the workspace database query with EXISTS subquery for single segment
		rows := sqlmock.NewRows([]string{
			"id", "email", "external_id", "timezone", "language", "first_name", "last_name", "full_name",
			"phone", "address_line_1", "address_line_2", "country", "postcode", "state",
			"job_title", "custom_string_1", "custom_string_2", "custom_string_3", "custom_string_4",
			"custom_string_5", "custom_number_1", "custom_number_2", "custom_number_3",
			"custom_number_4", "custom_number_5", "custom_datetime_1", "custom_datetime_2",
			"custom_datetime_3", "custom_datetime_4", "custom_datetime_5",
			"custom_json_1", "custom_json_2", "custom_json_3", "custom_json_4",
			"custom_json_5", "created_at", "updated_at", "db_created_at", "db_updated_at", "tracking_opens_consent", "tracking_clicks_consent", "tracking_consent_updated_at", "tracking_consent_source",
		}).AddRow("0190a1b2-0000-7000-8000-000000000001",
			"test@example.com", "ext123", "UTC", "en", "John", "Doe", "John Doe",
			"+1234567890", "123 Main St", "Apt 4B", "US", "12345", "CA",
			"Engineer",
			"custom1", "custom2", "custom3", "custom4", "custom5",
			1.0, 2.0, 3.0, 4.0, 5.0,
			time.Now(), time.Now(), time.Now(), time.Now(), time.Now(),
			[]byte(`{"key": "value"}`), []byte(`{"key": "value"}`), []byte(`{"key": "value"}`),
			[]byte(`{"key": "value"}`), []byte(`{"key": "value"}`),
			time.Now(), time.Now(), time.Now(), time.Now(), nil, nil, nil, nil,
		)

		// Match the query using a regex pattern that includes the EXISTS subquery for a single segment
		// Note: Squirrel generates IN ($1) even for single values
		mock.ExpectQuery(`SELECT ` + contactColumnsPattern + ` FROM contacts c WHERE EXISTS \(SELECT 1 FROM contact_segments cs JOIN segments s ON cs\.segment_id = s\.id WHERE cs\.contact_id = c\.id AND cs\.segment_id IN \(\$1\)\) ORDER BY c\.created_at DESC, c\.email ASC LIMIT 11`).
			WithArgs("segment123").
			WillReturnRows(rows)

		// Set up expectations for the contact lists query
		listRows := sqlmock.NewRows([]string{
			"contact_id", "list_id", "status", "created_at", "updated_at", "list_name",
		})

		mock.ExpectQuery(`SELECT cl\.contact_id, cl\.list_id, cl\.status, cl\.created_at, cl\.updated_at, l\.name as list_name FROM contact_lists cl JOIN lists l ON cl\.list_id = l\.id WHERE cl\.contact_id IN \(\$1\) AND cl\.deleted_at IS NULL AND l\.deleted_at IS NULL`).
			WithArgs("0190a1b2-0000-7000-8000-000000000001").
			WillReturnRows(listRows)

		// Set up expectations for contact segments query
		segmentRows := sqlmock.NewRows([]string{
			"contact_id", "segment_id", "version", "matched_at", "computed_at", "segment_name", "segment_color",
		}).AddRow("0190a1b2-0000-7000-8000-000000000001", "segment123", int64(1), time.Now(), time.Now(), "Active Users", "#FF5733")

		mock.ExpectQuery(`SELECT cs\.contact_id, cs\.segment_id, cs\.version, cs\.matched_at, cs\.computed_at, s\.name as segment_name, s\.color as segment_color FROM contact_segments cs JOIN segments s ON cs\.segment_id = s\.id WHERE cs\.contact_id IN \(\$1\)`).
			WithArgs("0190a1b2-0000-7000-8000-000000000001").
			WillReturnRows(segmentRows)

		req := &domain.GetContactsRequest{
			WorkspaceID:      "workspace123",
			Segments:         []string{"segment123"},
			Limit:            10,
			WithContactLists: true,
		}

		resp, err := repo.GetContacts(context.Background(), req)
		require.NoError(t, err)
		require.Len(t, resp.Contacts, 1)
		assert.Equal(t, "test@example.com", resp.Contacts[0].Email)
		require.Len(t, resp.Contacts[0].ContactSegments, 1)
		assert.Equal(t, "segment123", resp.Contacts[0].ContactSegments[0].SegmentID)
		assert.Empty(t, resp.Contacts[0].ContactLists)
		assert.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestGetContactsForBroadcast(t *testing.T) {
	// The cursor of a later page: the id of the last contact of the page before.
	const previousContactID = "0190a1b2-0000-7000-8000-0000000000aa"

	t.Run("a cursor that is not a contact id is an error, never a first page", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()
		// No connection is asked for: the cursor is refused before any query.
		repo := NewContactRepository(mocks.NewMockWorkspaceRepository(ctrl))

		contacts, err := repo.GetContactsForBroadcast(context.Background(), "workspace123",
			domain.AudienceSettings{List: "list1"}, 10, "previous@example.com")

		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid broadcast cursor")
		assert.Nil(t, contacts)
	})

	t.Run("should get contacts for broadcast with list filtering", func(t *testing.T) {
		// Create a mock workspace database
		mockDB, mock, cleanup := setupMockDB(t)
		defer cleanup()

		// Create a new repository with the mock DB
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		workspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(mockDB, nil)

		repo := NewContactRepository(workspaceRepo)

		// Create test audience settings
		audience := domain.AudienceSettings{
			List:                "list1",
			ExcludeUnsubscribed: true,
		}

		// The contact columns, then list_id and list_name.
		now := time.Now().UTC().Truncate(time.Microsecond)
		rows := sqlmock.NewRows([]string{
			"id", "email", "external_id", "timezone", "language",
			"first_name", "last_name", "full_name", "phone", "address_line_1", "address_line_2",
			"country", "postcode", "state", "job_title",
			"custom_string_1", "custom_string_2", "custom_string_3", "custom_string_4", "custom_string_5",
			"custom_number_1", "custom_number_2", "custom_number_3", "custom_number_4", "custom_number_5",
			"custom_datetime_1", "custom_datetime_2", "custom_datetime_3", "custom_datetime_4", "custom_datetime_5",
			"custom_json_1", "custom_json_2", "custom_json_3", "custom_json_4",
			"custom_json_5", "created_at", "updated_at", "db_created_at", "db_updated_at", "tracking_opens_consent", "tracking_clicks_consent", "tracking_consent_updated_at", "tracking_consent_source",
			"list_id", "list_name", // Additional columns for list filtering
		}).
			AddRow("0190a1b2-0000-7000-8000-000000000001",
				"test1@example.com", "ext123", "Europe/Paris", "en-US",
				"John", "Doe", "John Doe", "+1234567890", "123 Main St", "Apt 4B",
				"USA", "12345", "CA", "Developer",
				"Custom 1", "Custom 2", "Custom 3", "Custom 4", "Custom 5",
				42.0, 43.0, 44.0, 45.0, 46.0,
				now, now, now, now, now,
				[]byte(`{"key": "value1"}`), []byte(`{"key": "value2"}`), []byte(`{"key": "value3"}`), []byte(`{"key": "value4"}`), []byte(`{"key": "value5"}`),
				now, now, now, now, domain.TrackingConsentDenied, domain.TrackingConsentGranted, now, domain.TrackingConsentSourceImport,
				"list1", "Marketing List", // Additional values for list filtering
			).
			AddRow("0190a1b2-0000-7000-8000-000000000002",
				"test2@example.com", "ext456", "America/New_York", "en-US",
				"Jane", "Smith", "Jane Smith", "+0987654321", "456 Oak Ave", "",
				"USA", "54321", "NY", "Designer",
				"Custom 1-2", "Custom 2-2", "Custom 3-2", "Custom 4-2", "Custom 5-2",
				52.0, 53.0, 54.0, 55.0, 56.0,
				now, now, now, now, now,
				[]byte(`{"key": "value1-2"}`), []byte(`{"key": "value2-2"}`), []byte(`{"key": "value3-2"}`), []byte(`{"key": "value4-2"}`), []byte(`{"key": "value5-2"}`),
				now, now, now, now, nil, nil, nil, nil,
				"list1", "Marketing List", // Additional values for list filtering - same list
			)

			// Expect query with JOINS for list filtering, excludeUnsubscribed, and double opt-in guard (cursor-based pagination)
		mock.ExpectQuery(`SELECT `+contactColumnsPattern+`, cl\.list_id, l\.name as list_name FROM contacts c JOIN contact_lists cl ON c\.id = cl\.contact_id JOIN lists l ON cl\.list_id = l\.id WHERE cl\.list_id = \$1 AND l\.deleted_at IS NULL AND cl\.deleted_at IS NULL AND cl\.status <> \$2 AND cl\.status <> \$3 AND cl\.status <> \$4 AND \(l\.is_double_optin = \$5 OR cl\.status <> \$6\) ORDER BY c\.id ASC LIMIT 10`).
			WithArgs("list1",
				domain.ContactListStatusUnsubscribed,
				domain.ContactListStatusBounced,
				domain.ContactListStatusComplained,
				false,
				domain.ContactListStatusPending).
			WillReturnRows(rows)

		// Call the method being tested (empty string for first batch cursor)
		contacts, err := repo.GetContactsForBroadcast(context.Background(), "workspace123", audience, 10, "")

		// Assertions
		require.NoError(t, err)
		require.Len(t, contacts, 2)

		// Check contact emails and list information
		assert.Equal(t, "test1@example.com", contacts[0].Contact.Email)
		assert.Equal(t, "list1", contacts[0].ListID)
		assert.Equal(t, "Marketing List", contacts[0].ListName)
		// The consent is read with the contact, ahead of the list columns: the
		// send decides on it.
		require.NotNil(t, contacts[0].Contact.TrackingOpensConsent)
		assert.Equal(t, domain.TrackingConsentDenied, contacts[0].Contact.TrackingOpensConsent.String)
		require.NotNil(t, contacts[0].Contact.TrackingClicksConsent)
		assert.Equal(t, domain.TrackingConsentGranted, contacts[0].Contact.TrackingClicksConsent.String)
		require.NotNil(t, contacts[0].Contact.TrackingConsentSource)
		assert.Equal(t, domain.TrackingConsentSourceImport, contacts[0].Contact.TrackingConsentSource.String)
		assert.Nil(t, contacts[1].Contact.TrackingOpensConsent)

		assert.Equal(t, "test2@example.com", contacts[1].Contact.Email)
		assert.Equal(t, "list1", contacts[1].ListID)
		assert.Equal(t, "Marketing List", contacts[1].ListName)
	})

	// A later page bounds contact_lists by the cursor as well as contacts: the bound on
	// cl.contact_id is what lets the planner start the list's scan at the cursor.
	t.Run("a later page of a list bounds both contacts and the list rows by the cursor", func(t *testing.T) {
		mockDB, mock, cleanup := setupMockDB(t)
		defer cleanup()

		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		workspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(mockDB, nil)

		repo := NewContactRepository(workspaceRepo)

		mock.ExpectQuery(`SELECT `+contactColumnsPattern+`, cl\.list_id, l\.name as list_name FROM contacts c JOIN contact_lists cl ON c\.id = cl\.contact_id JOIN lists l ON cl\.list_id = l\.id WHERE cl\.list_id = \$1 AND l\.deleted_at IS NULL AND cl\.deleted_at IS NULL AND cl\.status <> \$2 AND cl\.status <> \$3 AND \(l\.is_double_optin = \$4 OR cl\.status <> \$5\) AND c\.id > \$6 AND cl\.contact_id > \$7 ORDER BY c\.id ASC LIMIT 10`).
			WithArgs("list1",
				domain.ContactListStatusBounced,
				domain.ContactListStatusComplained,
				false,
				domain.ContactListStatusPending,
				previousContactID,
				previousContactID).
			WillReturnRows(sqlmock.NewRows([]string{"email"}))

		contacts, err := repo.GetContactsForBroadcast(context.Background(), "workspace123",
			domain.AudienceSettings{List: "list1"}, 10, previousContactID)

		require.NoError(t, err)
		assert.Empty(t, contacts)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	// The segments are an EXISTS, and the cursor bounds contact_segments inside it.
	t.Run("a later page of a list and segments bounds contact_segments by the cursor too", func(t *testing.T) {
		mockDB, mock, cleanup := setupMockDB(t)
		defer cleanup()

		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		workspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(mockDB, nil)

		repo := NewContactRepository(workspaceRepo)

		mock.ExpectQuery(`SELECT `+contactColumnsPattern+`, cl\.list_id, l\.name as list_name FROM contacts c JOIN contact_lists cl ON c\.id = cl\.contact_id JOIN lists l ON cl\.list_id = l\.id WHERE cl\.list_id = \$1 AND l\.deleted_at IS NULL AND cl\.deleted_at IS NULL AND cl\.status <> \$2 AND cl\.status <> \$3 AND \(l\.is_double_optin = \$4 OR cl\.status <> \$5\) AND c\.id > \$6 AND cl\.contact_id > \$7 AND EXISTS \(SELECT 1 FROM contact_segments cs WHERE cs\.contact_id = c\.id AND cs\.segment_id IN \(\$8,\$9\) AND cs\.contact_id > \$10\) ORDER BY c\.id ASC LIMIT 10`).
			WithArgs("list1",
				domain.ContactListStatusBounced,
				domain.ContactListStatusComplained,
				false,
				domain.ContactListStatusPending,
				previousContactID,
				previousContactID,
				"segment1",
				"segment2",
				previousContactID).
			WillReturnRows(sqlmock.NewRows([]string{"email"}))

		contacts, err := repo.GetContactsForBroadcast(context.Background(), "workspace123",
			domain.AudienceSettings{List: "list1", Segments: []string{"segment1", "segment2"}}, 10, previousContactID)

		require.NoError(t, err)
		assert.Empty(t, contacts)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("should get contacts without list filtering", func(t *testing.T) {
		// Create a mock workspace database
		mockDB, mock, cleanup := setupMockDB(t)
		defer cleanup()

		// Create a new repository with the mock DB
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		workspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(mockDB, nil)

		repo := NewContactRepository(workspaceRepo)

		// Create test audience settings with no lists or segments
		audience := domain.AudienceSettings{
			// Empty lists array
			List:                "",
			ExcludeUnsubscribed: true,
		}

		// Set up expectations for the database query with only 38 contact columns (no list columns)
		now := time.Now().UTC().Truncate(time.Microsecond)
		rows := sqlmock.NewRows([]string{
			"id", "email", "external_id", "timezone", "language",
			"first_name", "last_name", "full_name", "phone", "address_line_1", "address_line_2",
			"country", "postcode", "state", "job_title",
			"custom_string_1", "custom_string_2", "custom_string_3", "custom_string_4", "custom_string_5",
			"custom_number_1", "custom_number_2", "custom_number_3", "custom_number_4", "custom_number_5",
			"custom_datetime_1", "custom_datetime_2", "custom_datetime_3", "custom_datetime_4", "custom_datetime_5",
			"custom_json_1", "custom_json_2", "custom_json_3", "custom_json_4",
			"custom_json_5", "created_at", "updated_at", "db_created_at", "db_updated_at", "tracking_opens_consent", "tracking_clicks_consent", "tracking_consent_updated_at", "tracking_consent_source",
		}).
			AddRow("0190a1b2-0000-7000-8000-000000000001",
				"test1@example.com", "ext123", "Europe/Paris", "en-US",
				"John", "Doe", "John Doe", "+1234567890", "123 Main St", "Apt 4B",
				"USA", "12345", "CA", "Developer",
				"Custom 1", "Custom 2", "Custom 3", "Custom 4", "Custom 5",
				42.0, 43.0, 44.0, 45.0, 46.0,
				now, now, now, now, now,
				[]byte(`{"key": "value1"}`), []byte(`{"key": "value2"}`), []byte(`{"key": "value3"}`), []byte(`{"key": "value4"}`), []byte(`{"key": "value5"}`),
				now, now, now, now, nil, nil, nil, nil,
			).
			AddRow("0190a1b2-0000-7000-8000-000000000002",
				"test2@example.com", "ext456", "America/New_York", "en-US",
				"Jane", "Smith", "Jane Smith", "+0987654321", "456 Oak Ave", "",
				"USA", "54321", "NY", "Designer",
				"Custom 1-2", "Custom 2-2", "Custom 3-2", "Custom 4-2", "Custom 5-2",
				52.0, 53.0, 54.0, 55.0, 56.0,
				now, now, now, now, now,
				[]byte(`{"key": "value1-2"}`), []byte(`{"key": "value2-2"}`), []byte(`{"key": "value3-2"}`), []byte(`{"key": "value4-2"}`), []byte(`{"key": "value5-2"}`),
				now, now, now, now, nil, nil, nil, nil,
			)

		// Expect query without JOINS for all contacts (cursor-based pagination)
		mock.ExpectQuery(`SELECT ` + contactColumnsPattern + ` FROM contacts c ORDER BY c\.id ASC LIMIT 10`).
			WillReturnRows(rows)

		// Call the method being tested (empty string for first batch cursor)
		contacts, err := repo.GetContactsForBroadcast(context.Background(), "workspace123", audience, 10, "")

		// Assertions
		require.NoError(t, err)
		require.Len(t, contacts, 2)

		// Check first contact
		assert.Equal(t, "test1@example.com", contacts[0].Contact.Email)
		assert.Empty(t, contacts[0].ListID)
		assert.Empty(t, contacts[0].ListName)

		// Check second contact
		assert.Equal(t, "test2@example.com", contacts[1].Contact.Email)
		assert.Empty(t, contacts[1].ListID)
		assert.Empty(t, contacts[1].ListName)
	})

	t.Run("should handle database connection error", func(t *testing.T) {
		// Create a mock workspace database
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		workspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").
			Return(nil, fmt.Errorf("connection error"))

		repo := NewContactRepository(workspaceRepo)

		// Create test audience settings
		audience := domain.AudienceSettings{
			List:                "list1",
			ExcludeUnsubscribed: true,
		}

		// Call the method being tested (empty string for first batch cursor)
		contacts, err := repo.GetContactsForBroadcast(context.Background(), "workspace123", audience, 10, "")

		// Assertions
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to get workspace connection")
		assert.Nil(t, contacts)
	})

	t.Run("should handle database query error", func(t *testing.T) {
		// Create a mock workspace database
		mockDB, mock, cleanup := setupMockDB(t)
		defer cleanup()

		// Create a new repository with the mock DB
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		workspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(mockDB, nil)

		repo := NewContactRepository(workspaceRepo)

		// Create test audience settings
		audience := domain.AudienceSettings{
			List:                "list1",
			ExcludeUnsubscribed: true,
		}

		// Expect query with error (cursor-based pagination, includes double opt-in guard)
		mock.ExpectQuery(`SELECT `+contactColumnsPattern+`, cl\.list_id, l\.name as list_name FROM contacts c JOIN contact_lists cl ON c\.id = cl\.contact_id JOIN lists l ON cl\.list_id = l\.id WHERE cl\.list_id = \$1 AND l\.deleted_at IS NULL AND cl\.deleted_at IS NULL AND cl\.status <> \$2 AND cl\.status <> \$3 AND cl\.status <> \$4 AND \(l\.is_double_optin = \$5 OR cl\.status <> \$6\) ORDER BY c\.id ASC LIMIT 10`).
			WithArgs("list1",
				domain.ContactListStatusUnsubscribed,
				domain.ContactListStatusBounced,
				domain.ContactListStatusComplained,
				false,
				domain.ContactListStatusPending).
			WillReturnError(fmt.Errorf("database error"))

		// Call the method being tested (empty string for first batch cursor)
		contacts, err := repo.GetContactsForBroadcast(context.Background(), "workspace123", audience, 10, "")

		// Assertions
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to execute query")
		assert.Nil(t, contacts)
	})

	t.Run("should get contacts for broadcast with segments filtering", func(t *testing.T) {
		// Create a mock workspace database
		mockDB, mock, cleanup := setupMockDB(t)
		defer cleanup()

		// Create a new repository with the mock DB
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		workspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(mockDB, nil)

		repo := NewContactRepository(workspaceRepo)

		// Create test audience settings with segments
		audience := domain.AudienceSettings{
			Segments:            []string{"segment1"},
			ExcludeUnsubscribed: false,
		}

		// Set up expectations for the query
		// When selecting from contacts with segment filtering, we should see an EXISTS on contact_segments
		createdAt1 := time.Now().UTC().Add(-24 * time.Hour)
		createdAt2 := time.Now().UTC()
		rows := sqlmock.NewRows([]string{
			"id", "email", "external_id", "timezone", "language", "first_name", "last_name", "full_name", "phone",
			"address_line_1", "address_line_2", "country", "postcode", "state", "job_title",
			"custom_string_1", "custom_string_2", "custom_string_3", "custom_string_4", "custom_string_5",
			"custom_number_1", "custom_number_2", "custom_number_3", "custom_number_4", "custom_number_5",
			"custom_datetime_1", "custom_datetime_2", "custom_datetime_3", "custom_datetime_4", "custom_datetime_5",
			"custom_json_1", "custom_json_2", "custom_json_3", "custom_json_4", "custom_json_5",
			"created_at", "updated_at", "db_created_at", "db_updated_at", "tracking_opens_consent", "tracking_clicks_consent", "tracking_consent_updated_at", "tracking_consent_source",
		}).
			AddRow("0190a1b2-0000-7000-8000-000000000001", "test1@example.com", nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
				nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
				nil, nil, nil, nil, nil, createdAt1, createdAt1, createdAt1, createdAt1, nil, nil, nil, nil).
			AddRow("0190a1b2-0000-7000-8000-000000000002", "test2@example.com", nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
				nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
				nil, nil, nil, nil, nil, createdAt2, createdAt2, createdAt2, createdAt2, nil, nil, nil, nil)

		// Expect the query to keep the contacts in the segment with an EXISTS, not a join
		mock.ExpectQuery(`SELECT ` + contactColumnsPattern + ` FROM contacts c WHERE EXISTS \(SELECT 1 FROM contact_segments cs WHERE cs\.contact_id = c\.id AND cs\.segment_id IN \(\$1\)\) ORDER BY c\.id ASC LIMIT 10`).
			WithArgs("segment1").
			WillReturnRows(rows)

		// Call the method being tested (empty string for first batch cursor)
		contacts, err := repo.GetContactsForBroadcast(context.Background(), "workspace123", audience, 10, "")

		// Assertions
		require.NoError(t, err)
		require.Len(t, contacts, 2)
		assert.Equal(t, "test1@example.com", contacts[0].Contact.Email)
		assert.Equal(t, "test2@example.com", contacts[1].Contact.Email)
		// When filtering by segments only, ListID and ListName should be empty
		assert.Equal(t, "", contacts[0].ListID)
		assert.Equal(t, "", contacts[0].ListName)
	})

	// Only a broadcast stored before lists became required has no list: there is no
	// contact_lists row to bound.
	t.Run("a later page without a list or segments bounds contacts only by the cursor", func(t *testing.T) {
		mockDB, mock, cleanup := setupMockDB(t)
		defer cleanup()

		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		workspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(mockDB, nil)

		repo := NewContactRepository(workspaceRepo)

		mock.ExpectQuery(`SELECT ` + contactColumnsPattern + ` FROM contacts c WHERE c\.id > \$1 ORDER BY c\.id ASC LIMIT 10`).
			WithArgs(previousContactID).
			WillReturnRows(sqlmock.NewRows([]string{"email"}))

		contacts, err := repo.GetContactsForBroadcast(context.Background(), "workspace123",
			domain.AudienceSettings{}, 10, previousContactID)

		require.NoError(t, err)
		assert.Empty(t, contacts)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("a later page of segments without a list bounds contacts and contact_segments by the cursor", func(t *testing.T) {
		mockDB, mock, cleanup := setupMockDB(t)
		defer cleanup()

		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		workspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(mockDB, nil)

		repo := NewContactRepository(workspaceRepo)

		mock.ExpectQuery(`SELECT `+contactColumnsPattern+` FROM contacts c WHERE c\.id > \$1 AND EXISTS \(SELECT 1 FROM contact_segments cs WHERE cs\.contact_id = c\.id AND cs\.segment_id IN \(\$2,\$3\) AND cs\.contact_id > \$4\) ORDER BY c\.id ASC LIMIT 10`).
			WithArgs(previousContactID, "segment1", "segment2", previousContactID).
			WillReturnRows(sqlmock.NewRows([]string{"email"}))

		contacts, err := repo.GetContactsForBroadcast(context.Background(), "workspace123",
			domain.AudienceSettings{Segments: []string{"segment1", "segment2"}}, 10, previousContactID)

		require.NoError(t, err)
		assert.Empty(t, contacts)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	// A join on contact_segments returned a contact in both segments once per segment;
	// TestBroadcastSegmentAudience_Integration checks the EXISTS returns them once.
	t.Run("a list and two segments filter with an EXISTS, segment ids last", func(t *testing.T) {
		mockDB, mock, cleanup := setupMockDB(t)
		defer cleanup()

		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		workspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(mockDB, nil)

		repo := NewContactRepository(workspaceRepo)

		mock.ExpectQuery(`SELECT `+contactColumnsPattern+`, cl\.list_id, l\.name as list_name FROM contacts c JOIN contact_lists cl ON c\.id = cl\.contact_id JOIN lists l ON cl\.list_id = l\.id WHERE cl\.list_id = \$1 AND l\.deleted_at IS NULL AND cl\.deleted_at IS NULL AND cl\.status <> \$2 AND cl\.status <> \$3 AND cl\.status <> \$4 AND \(l\.is_double_optin = \$5 OR cl\.status <> \$6\) AND EXISTS \(SELECT 1 FROM contact_segments cs WHERE cs\.contact_id = c\.id AND cs\.segment_id IN \(\$7,\$8\)\) ORDER BY c\.id ASC LIMIT 10`).
			WithArgs("list1",
				domain.ContactListStatusUnsubscribed,
				domain.ContactListStatusBounced,
				domain.ContactListStatusComplained,
				false,
				domain.ContactListStatusPending,
				"segment1",
				"segment2").
			WillReturnRows(sqlmock.NewRows([]string{"email"}))

		contacts, err := repo.GetContactsForBroadcast(context.Background(), "workspace123",
			domain.AudienceSettings{List: "list1", Segments: []string{"segment1", "segment2"}, ExcludeUnsubscribed: true}, 10, "")

		require.NoError(t, err)
		assert.Empty(t, contacts)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	// Issue #344: contacts with status='pending' on a double opt-in list must be excluded.
	t.Run("should exclude pending contacts from a double opt-in list", func(t *testing.T) {
		mockDB, mock, cleanup := setupMockDB(t)
		defer cleanup()

		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		workspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(mockDB, nil)

		repo := NewContactRepository(workspaceRepo)

		// Audience targets a list; ExcludeUnsubscribed is false, so only the always-on bounce and
		// complaint filters sit beside the double opt-in guard.
		audience := domain.AudienceSettings{
			List:                "list-doi",
			ExcludeUnsubscribed: false,
		}

		// The confirmed contact that should be returned.
		now := time.Now().UTC().Truncate(time.Microsecond)
		rows := sqlmock.NewRows([]string{
			"id", "email", "external_id", "timezone", "language",
			"first_name", "last_name", "full_name", "phone", "address_line_1", "address_line_2",
			"country", "postcode", "state", "job_title",
			"custom_string_1", "custom_string_2", "custom_string_3", "custom_string_4", "custom_string_5",
			"custom_number_1", "custom_number_2", "custom_number_3", "custom_number_4", "custom_number_5",
			"custom_datetime_1", "custom_datetime_2", "custom_datetime_3", "custom_datetime_4", "custom_datetime_5",
			"custom_json_1", "custom_json_2", "custom_json_3", "custom_json_4",
			"custom_json_5", "created_at", "updated_at", "db_created_at", "db_updated_at", "tracking_opens_consent", "tracking_clicks_consent", "tracking_consent_updated_at", "tracking_consent_source",
			"list_id", "list_name",
		}).AddRow("0190a1b2-0000-7000-8000-000000000001",
			"confirmed@example.com", nil, nil, nil,
			nil, nil, nil, nil, nil, nil,
			nil, nil, nil, nil,
			nil, nil, nil, nil, nil,
			nil, nil, nil, nil, nil,
			nil, nil, nil, nil, nil,
			nil, nil, nil, nil,
			nil, now, now, now, now, nil, nil, nil, nil,
			"list-doi", "Double Opt-In List",
		)

		// The query must include the double opt-in guard:
		// (l.is_double_optin = $4 OR cl.status <> $5)
		// This predicate, when evaluated by the DB, keeps only rows where either the list does
		// NOT use double opt-in, or the contact's status is not 'pending'.
		mock.ExpectQuery(`SELECT `+contactColumnsPattern+`, cl\.list_id, l\.name as list_name FROM contacts c JOIN contact_lists cl ON c\.id = cl\.contact_id JOIN lists l ON cl\.list_id = l\.id WHERE cl\.list_id = \$1 AND l\.deleted_at IS NULL AND cl\.deleted_at IS NULL AND cl\.status <> \$2 AND cl\.status <> \$3 AND \(l\.is_double_optin = \$4 OR cl\.status <> \$5\) ORDER BY c\.id ASC LIMIT 10`).
			WithArgs("list-doi", domain.ContactListStatusBounced, domain.ContactListStatusComplained, false, domain.ContactListStatusPending).
			WillReturnRows(rows)

		contacts, err := repo.GetContactsForBroadcast(context.Background(), "workspace123", audience, 10, "")

		require.NoError(t, err)
		require.Len(t, contacts, 1)
		assert.Equal(t, "confirmed@example.com", contacts[0].Contact.Email)
		assert.Equal(t, "list-doi", contacts[0].ListID)
	})

	// exclude_unsubscribed false is a deliberate send to the list's unsubscribed contacts,
	// never to an address that bounced or complained. WithArgs pins every bound status, so
	// an unsubscribed filter, or a missing bounce or complaint one, fails the match.
	t.Run("without exclude_unsubscribed still skips bounced and complained contacts", func(t *testing.T) {
		mockDB, mock, cleanup := setupMockDB(t)
		defer cleanup()

		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		workspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(mockDB, nil)

		repo := NewContactRepository(workspaceRepo)

		audience := domain.AudienceSettings{
			List:                "list1",
			ExcludeUnsubscribed: false,
		}

		mock.ExpectQuery(`SELECT `+contactColumnsPattern+`, cl\.list_id, l\.name as list_name FROM contacts c JOIN contact_lists cl ON c\.id = cl\.contact_id JOIN lists l ON cl\.list_id = l\.id WHERE cl\.list_id = \$1 AND l\.deleted_at IS NULL AND cl\.deleted_at IS NULL AND cl\.status <> \$2 AND cl\.status <> \$3 AND \(l\.is_double_optin = \$4 OR cl\.status <> \$5\) ORDER BY c\.id ASC LIMIT 10`).
			WithArgs("list1",
				domain.ContactListStatusBounced,
				domain.ContactListStatusComplained,
				false,
				domain.ContactListStatusPending).
			WillReturnRows(sqlmock.NewRows([]string{"email"}))

		contacts, err := repo.GetContactsForBroadcast(context.Background(), "workspace123", audience, 10, "")

		require.NoError(t, err)
		assert.Empty(t, contacts)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestCountContactsForBroadcast(t *testing.T) {
	t.Run("should count contacts for broadcast with list filtering", func(t *testing.T) {
		// Create a mock workspace database
		mockDB, mock, cleanup := setupMockDB(t)
		defer cleanup()

		// Create a new repository with the mock DB
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		workspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(mockDB, nil)

		repo := NewContactRepository(workspaceRepo)

		// Create test audience settings
		audience := domain.AudienceSettings{
			List:                "list1",
			ExcludeUnsubscribed: true,
		}

		// Set up expectations for the count query
		rows := sqlmock.NewRows([]string{"count"}).AddRow(25)

		// Expect query with JOINS for list filtering, soft-deleted lists filtering, excludeUnsubscribed,
		// and the double opt-in guard (l.is_double_optin = $5 OR cl.status <> $6).
		mock.ExpectQuery(`SELECT COUNT\(\*\) FROM contacts c JOIN contact_lists cl ON c\.id = cl\.contact_id JOIN lists l ON cl\.list_id = l\.id WHERE cl\.list_id = \$1 AND l\.deleted_at IS NULL AND cl\.deleted_at IS NULL AND cl\.status <> \$2 AND cl\.status <> \$3 AND cl\.status <> \$4 AND \(l\.is_double_optin = \$5 OR cl\.status <> \$6\)`).
			WithArgs("list1",
				domain.ContactListStatusUnsubscribed,
				domain.ContactListStatusBounced,
				domain.ContactListStatusComplained,
				false,
				domain.ContactListStatusPending).
			WillReturnRows(rows)

		// Call the method being tested
		count, err := repo.CountContactsForBroadcast(context.Background(), "workspace123", audience)

		// Assertions
		require.NoError(t, err)
		assert.Equal(t, 25, count)
	})

	t.Run("should count all contacts without filtering", func(t *testing.T) {
		// Create a mock workspace database
		mockDB, mock, cleanup := setupMockDB(t)
		defer cleanup()

		// Create a new repository with the mock DB
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		workspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(mockDB, nil)

		repo := NewContactRepository(workspaceRepo)

		// Create test audience settings with no lists
		audience := domain.AudienceSettings{
			List:                "",
			ExcludeUnsubscribed: false,
		}

		// Set up expectations for the count query
		rows := sqlmock.NewRows([]string{"count"}).AddRow(100)

		// Expect simple count query without filtering
		mock.ExpectQuery(`SELECT COUNT\(\*\) FROM contacts c`).
			WillReturnRows(rows)

		// Call the method being tested
		count, err := repo.CountContactsForBroadcast(context.Background(), "workspace123", audience)

		// Assertions
		require.NoError(t, err)
		assert.Equal(t, 100, count)
	})

	t.Run("should handle database connection error", func(t *testing.T) {
		// Create a mock workspace database
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		workspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").
			Return(nil, fmt.Errorf("connection error"))

		repo := NewContactRepository(workspaceRepo)

		// Create test audience settings
		audience := domain.AudienceSettings{
			List:                "list1",
			ExcludeUnsubscribed: true,
		}

		// Call the method being tested
		count, err := repo.CountContactsForBroadcast(context.Background(), "workspace123", audience)

		// Assertions
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to get workspace connection")
		assert.Equal(t, 0, count)
	})

	t.Run("should handle database query error", func(t *testing.T) {
		// Create a mock workspace database
		mockDB, mock, cleanup := setupMockDB(t)
		defer cleanup()

		// Create a new repository with the mock DB
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		workspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(mockDB, nil)

		repo := NewContactRepository(workspaceRepo)

		// Create test audience settings
		audience := domain.AudienceSettings{
			List:                "list1",
			ExcludeUnsubscribed: true,
		}

		// Expect query with error
		mock.ExpectQuery(`SELECT COUNT\(DISTINCT c\.email\) FROM contacts c JOIN contact_lists cl ON c\.id = cl\.contact_id WHERE cl\.list_id IN \(\$1\) AND cl\.status <> \$2 AND cl\.status <> \$3 AND cl\.status <> \$4`).
			WithArgs("list1",
				domain.ContactListStatusUnsubscribed,
				domain.ContactListStatusBounced,
				domain.ContactListStatusComplained).
			WillReturnError(fmt.Errorf("database error"))

		// Call the method being tested
		count, err := repo.CountContactsForBroadcast(context.Background(), "workspace123", audience)

		// Assertions
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to execute count query")
		assert.Equal(t, 0, count)
	})

	t.Run("should count contacts for broadcast with segments filtering", func(t *testing.T) {
		// Create a mock workspace database
		mockDB, mock, cleanup := setupMockDB(t)
		defer cleanup()

		// Create a new repository with the mock DB
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		workspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(mockDB, nil)

		repo := NewContactRepository(workspaceRepo)

		// Create test audience settings with segments
		audience := domain.AudienceSettings{
			Segments:            []string{"segment1", "segment2"},
			ExcludeUnsubscribed: false,
		}

		// Set up expectations for the count query
		rows := sqlmock.NewRows([]string{"count"}).AddRow(42)

		// Expect an EXISTS for segment filtering, not a join
		mock.ExpectQuery(`SELECT COUNT\(\*\) FROM contacts c WHERE EXISTS \(SELECT 1 FROM contact_segments cs WHERE cs\.contact_id = c\.id AND cs\.segment_id IN \(\$1,\$2\)\)`).
			WithArgs("segment1", "segment2").
			WillReturnRows(rows)

		// Call the method being tested
		count, err := repo.CountContactsForBroadcast(context.Background(), "workspace123", audience)

		// Assertions
		require.NoError(t, err)
		assert.Equal(t, 42, count)
	})

	t.Run("should count contacts for broadcast with both lists and segments", func(t *testing.T) {
		// Create a mock workspace database
		mockDB, mock, cleanup := setupMockDB(t)
		defer cleanup()

		// Create a new repository with the mock DB
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		workspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(mockDB, nil)

		repo := NewContactRepository(workspaceRepo)

		// Create test audience settings with both lists and segments
		audience := domain.AudienceSettings{
			List:                "list1",
			Segments:            []string{"segment1"},
			ExcludeUnsubscribed: true,
		}

		// Set up expectations for the count query
		rows := sqlmock.NewRows([]string{"count"}).AddRow(15)

		// Expect query with JOINs for the list and the lists table (for soft-delete filter),
		// the double opt-in guard (l.is_double_optin = $5 OR cl.status <> $6), and an
		// EXISTS for segment filtering.
		mock.ExpectQuery(`SELECT COUNT\(\*\) FROM contacts c JOIN contact_lists cl ON c\.id = cl\.contact_id JOIN lists l ON cl\.list_id = l\.id WHERE cl\.list_id = \$1 AND l\.deleted_at IS NULL AND cl\.deleted_at IS NULL AND cl\.status <> \$2 AND cl\.status <> \$3 AND cl\.status <> \$4 AND \(l\.is_double_optin = \$5 OR cl\.status <> \$6\) AND EXISTS \(SELECT 1 FROM contact_segments cs WHERE cs\.contact_id = c\.id AND cs\.segment_id IN \(\$7\)\)`).
			WithArgs("list1",
				domain.ContactListStatusUnsubscribed,
				domain.ContactListStatusBounced,
				domain.ContactListStatusComplained,
				false,
				domain.ContactListStatusPending,
				"segment1").
			WillReturnRows(rows)

		// Call the method being tested
		count, err := repo.CountContactsForBroadcast(context.Background(), "workspace123", audience)

		// Assertions
		require.NoError(t, err)
		assert.Equal(t, 15, count)
	})

	// The count filters on the segments as the pages do
	t.Run("a list and two segments count with an EXISTS, segment ids last", func(t *testing.T) {
		mockDB, mock, cleanup := setupMockDB(t)
		defer cleanup()

		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		workspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(mockDB, nil)

		repo := NewContactRepository(workspaceRepo)

		mock.ExpectQuery(`SELECT COUNT\(\*\) FROM contacts c JOIN contact_lists cl ON c\.id = cl\.contact_id JOIN lists l ON cl\.list_id = l\.id WHERE cl\.list_id = \$1 AND l\.deleted_at IS NULL AND cl\.deleted_at IS NULL AND cl\.status <> \$2 AND cl\.status <> \$3 AND cl\.status <> \$4 AND \(l\.is_double_optin = \$5 OR cl\.status <> \$6\) AND EXISTS \(SELECT 1 FROM contact_segments cs WHERE cs\.contact_id = c\.id AND cs\.segment_id IN \(\$7,\$8\)\)`).
			WithArgs("list1",
				domain.ContactListStatusUnsubscribed,
				domain.ContactListStatusBounced,
				domain.ContactListStatusComplained,
				false,
				domain.ContactListStatusPending,
				"segment1",
				"segment2").
			WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(7))

		count, err := repo.CountContactsForBroadcast(context.Background(), "workspace123",
			domain.AudienceSettings{List: "list1", Segments: []string{"segment1", "segment2"}, ExcludeUnsubscribed: true})

		require.NoError(t, err)
		assert.Equal(t, 7, count, "the count is scanned from the row")
		require.NoError(t, mock.ExpectationsWereMet())
	})

	// Issue #344: pending contacts on a double opt-in list must not be counted.
	t.Run("should exclude pending contacts when counting for a double opt-in list", func(t *testing.T) {
		mockDB, mock, cleanup := setupMockDB(t)
		defer cleanup()

		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		workspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(mockDB, nil)

		repo := NewContactRepository(workspaceRepo)

		// Audience targets a list; ExcludeUnsubscribed is false, so only the always-on bounce and
		// complaint filters sit beside the double opt-in guard.
		audience := domain.AudienceSettings{
			List:                "list-doi",
			ExcludeUnsubscribed: false,
		}

		rows := sqlmock.NewRows([]string{"count"}).AddRow(3)

		// Only confirmed contacts (status != 'pending') from a double opt-in list are counted.
		mock.ExpectQuery(`SELECT COUNT\(\*\) FROM contacts c JOIN contact_lists cl ON c\.id = cl\.contact_id JOIN lists l ON cl\.list_id = l\.id WHERE cl\.list_id = \$1 AND l\.deleted_at IS NULL AND cl\.deleted_at IS NULL AND cl\.status <> \$2 AND cl\.status <> \$3 AND \(l\.is_double_optin = \$4 OR cl\.status <> \$5\)`).
			WithArgs("list-doi", domain.ContactListStatusBounced, domain.ContactListStatusComplained, false, domain.ContactListStatusPending).
			WillReturnRows(rows)

		count, err := repo.CountContactsForBroadcast(context.Background(), "workspace123", audience)

		require.NoError(t, err)
		assert.Equal(t, 3, count)
	})

	t.Run("without exclude_unsubscribed still skips bounced and complained contacts", func(t *testing.T) {
		mockDB, mock, cleanup := setupMockDB(t)
		defer cleanup()

		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		workspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(mockDB, nil)

		repo := NewContactRepository(workspaceRepo)

		audience := domain.AudienceSettings{
			List:                "list1",
			ExcludeUnsubscribed: false,
		}

		// The same filters as GetContactsForBroadcast, so the count shown matches the send
		mock.ExpectQuery(`SELECT COUNT\(\*\) FROM contacts c JOIN contact_lists cl ON c\.id = cl\.contact_id JOIN lists l ON cl\.list_id = l\.id WHERE cl\.list_id = \$1 AND l\.deleted_at IS NULL AND cl\.deleted_at IS NULL AND cl\.status <> \$2 AND cl\.status <> \$3 AND \(l\.is_double_optin = \$4 OR cl\.status <> \$5\)`).
			WithArgs("list1",
				domain.ContactListStatusBounced,
				domain.ContactListStatusComplained,
				false,
				domain.ContactListStatusPending).
			WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(7))

		count, err := repo.CountContactsForBroadcast(context.Background(), "workspace123", audience)

		require.NoError(t, err)
		assert.Equal(t, 7, count)
	})
}

func TestDeleteContact(t *testing.T) {
	t.Run("should successfully delete existing contact", func(t *testing.T) {
		// Create a mock workspace database
		mockDB, mock, cleanup := setupMockDB(t)
		defer cleanup()

		// Create a new repository with the mock DB
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		workspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(mockDB, nil)

		repo := NewContactRepository(workspaceRepo)

		email := "test@example.com"

		// Set up expectations for the delete query
		mock.ExpectExec(`DELETE FROM contacts WHERE email = \$1`).
			WithArgs(email).
			WillReturnResult(sqlmock.NewResult(0, 1)) // 1 row affected

		// Call the method being tested
		err := repo.DeleteContact(context.Background(), "workspace123", email)

		// Assertions
		require.NoError(t, err)
	})

	t.Run("should return error when contact not found", func(t *testing.T) {
		// Create a mock workspace database
		mockDB, mock, cleanup := setupMockDB(t)
		defer cleanup()

		// Create a new repository with the mock DB
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		workspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(mockDB, nil)

		repo := NewContactRepository(workspaceRepo)

		email := "nonexistent@example.com"

		// Set up expectations for the delete query with 0 rows affected
		mock.ExpectExec(`DELETE FROM contacts WHERE email = \$1`).
			WithArgs(email).
			WillReturnResult(sqlmock.NewResult(0, 0)) // 0 rows affected

		// Call the method being tested
		err := repo.DeleteContact(context.Background(), "workspace123", email)

		// Assertions
		require.Error(t, err)
		assert.Contains(t, err.Error(), "contact not found")
	})

	t.Run("should handle database connection error", func(t *testing.T) {
		// Create a new repository with the mock DB
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		workspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").
			Return(nil, fmt.Errorf("connection error"))

		repo := NewContactRepository(workspaceRepo)

		email := "test@example.com"

		// Call the method being tested
		err := repo.DeleteContact(context.Background(), "workspace123", email)

		// Assertions
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to get workspace connection")
	})

	t.Run("should handle database execution error", func(t *testing.T) {
		// Create a mock workspace database
		mockDB, mock, cleanup := setupMockDB(t)
		defer cleanup()

		// Create a new repository with the mock DB
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		workspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(mockDB, nil)

		repo := NewContactRepository(workspaceRepo)

		email := "test@example.com"

		// Set up expectations for the delete query with database error
		mock.ExpectExec(`DELETE FROM contacts WHERE email = \$1`).
			WithArgs(email).
			WillReturnError(fmt.Errorf("database execution error"))

		// Call the method being tested
		err := repo.DeleteContact(context.Background(), "workspace123", email)

		// Assertions
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to delete contact")
	})

	t.Run("should handle rows affected error", func(t *testing.T) {
		// Create a mock workspace database
		mockDB, mock, cleanup := setupMockDB(t)
		defer cleanup()

		// Create a new repository with the mock DB
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		workspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(mockDB, nil)

		repo := NewContactRepository(workspaceRepo)

		email := "test@example.com"

		// Create a mock result that returns an error when RowsAffected is called
		mockResult := sqlmock.NewErrorResult(fmt.Errorf("rows affected error"))

		// Set up expectations for the delete query
		mock.ExpectExec(`DELETE FROM contacts WHERE email = \$1`).
			WithArgs(email).
			WillReturnResult(mockResult)

		// Call the method being tested
		err := repo.DeleteContact(context.Background(), "workspace123", email)

		// Assertions
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to get affected rows")
	})

	t.Run("should handle empty email", func(t *testing.T) {
		// Create a mock workspace database
		mockDB, mock, cleanup := setupMockDB(t)
		defer cleanup()

		// Create a new repository with the mock DB
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		workspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(mockDB, nil)

		repo := NewContactRepository(workspaceRepo)

		email := ""

		// Set up expectations for the delete query with empty email
		mock.ExpectExec(`DELETE FROM contacts WHERE email = \$1`).
			WithArgs(email).
			WillReturnResult(sqlmock.NewResult(0, 0)) // 0 rows affected

		// Call the method being tested
		err := repo.DeleteContact(context.Background(), "workspace123", email)

		// Assertions
		require.Error(t, err)
		assert.Contains(t, err.Error(), "contact not found")
	})

	t.Run("should handle context cancellation", func(t *testing.T) {
		// Create a mock workspace database
		mockDB, mock, cleanup := setupMockDB(t)
		defer cleanup()

		// Create a new repository with the mock DB
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()

		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		workspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(mockDB, nil)

		repo := NewContactRepository(workspaceRepo)

		email := "test@example.com"

		// Create a cancelled context
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		// Set up expectations for the delete query with context cancellation
		mock.ExpectExec(`DELETE FROM contacts WHERE email = \$1`).
			WithArgs(email).
			WillReturnError(context.Canceled)

		// Call the method being tested
		err := repo.DeleteContact(ctx, "workspace123", email)

		// Assertions
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to delete contact")
	})
}

// expectBulkContactLock expects the lock a bulk upsert takes on the contacts it will
// update, and answers with the emails that exist, in the order of their id.
func expectBulkContactLock(mock sqlmock.Sqlmock, existing ...string) {
	rows := sqlmock.NewRows([]string{"email"})
	for _, email := range existing {
		rows.AddRow(email)
	}
	mock.ExpectQuery(`SELECT c\.email FROM contacts c WHERE c\.email = ANY\(\$1\) ORDER BY c\.id FOR UPDATE`).
		WillReturnRows(rows)
}

func TestContactRepository_BulkUpsertContacts(t *testing.T) {
	db, mock, cleanup := setupMockDB(t)
	defer cleanup()

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	workspaceID := "workspace123"
	workspaceRepo.EXPECT().GetConnection(gomock.Any(), workspaceID).Return(db, nil).AnyTimes()

	repo := NewContactRepository(workspaceRepo)
	ctx := context.Background()
	now := time.Now()

	t.Run("successful bulk insert of new contacts", func(t *testing.T) {
		contacts := []*domain.Contact{
			{Email: "test1@example.com", CreatedAt: now, UpdatedAt: now},
			{Email: "test2@example.com", CreatedAt: now, UpdatedAt: now},
			{Email: "test3@example.com", CreatedAt: now, UpdatedAt: now},
		}

		// Expect transaction begin
		mock.ExpectBegin()
		expectBulkContactLock(mock)

		// Expect the multi-row INSERT with ON CONFLICT
		// Don't match args precisely - too brittle for this complex query
		mock.ExpectQuery(`INSERT INTO contacts`).
			WillReturnRows(
				sqlmock.NewRows([]string{"id", "email", "is_new"}).
					AddRow("0190a1b2-0000-7000-8000-000000000001", "test1@example.com", true).
					AddRow("0190a1b2-0000-7000-8000-000000000002", "test2@example.com", true).
					AddRow("0190a1b2-0000-7000-8000-000000000003", "test3@example.com", true),
			)

		// Expect transaction commit
		mock.ExpectCommit()

		results, err := repo.BulkUpsertContacts(ctx, workspaceID, contacts)

		require.NoError(t, err)
		assert.Len(t, results, 3)
		assert.Equal(t, "0190a1b2-0000-7000-8000-000000000001", results[0].ID)
		assert.Equal(t, "test1@example.com", results[0].Email)
		assert.True(t, results[0].IsNew)
		assert.Equal(t, "test2@example.com", results[1].Email)
		assert.True(t, results[1].IsNew)
		assert.Equal(t, "test3@example.com", results[2].Email)
		assert.True(t, results[2].IsNew)

		err = mock.ExpectationsWereMet()
		assert.NoError(t, err)
	})

	t.Run("successful bulk upsert with mixed creates and updates", func(t *testing.T) {
		contacts := []*domain.Contact{
			{Email: "new@example.com", CreatedAt: now, UpdatedAt: now},
			{Email: "existing@example.com", CreatedAt: now, UpdatedAt: now},
		}

		mock.ExpectBegin()
		expectBulkContactLock(mock)

		mock.ExpectQuery(`INSERT INTO contacts`).
			WillReturnRows(
				sqlmock.NewRows([]string{"id", "email", "is_new"}).
					AddRow("0190a1b2-0000-7000-8000-000000000004", "new@example.com", true).
					AddRow("0190a1b2-0000-7000-8000-000000000005", "existing@example.com", false),
			)

		mock.ExpectCommit()

		results, err := repo.BulkUpsertContacts(ctx, workspaceID, contacts)

		require.NoError(t, err)
		assert.Len(t, results, 2)
		assert.Equal(t, "new@example.com", results[0].Email)
		assert.True(t, results[0].IsNew)
		assert.Equal(t, "existing@example.com", results[1].Email)
		assert.False(t, results[1].IsNew)

		err = mock.ExpectationsWereMet()
		assert.NoError(t, err)
	})

	t.Run("empty contacts slice", func(t *testing.T) {
		contacts := []*domain.Contact{}

		results, err := repo.BulkUpsertContacts(ctx, workspaceID, contacts)

		require.NoError(t, err)
		assert.Empty(t, results)
	})

	t.Run("transaction begin fails", func(t *testing.T) {
		contacts := []*domain.Contact{
			{Email: "test@example.com", CreatedAt: now, UpdatedAt: now},
		}

		mock.ExpectBegin().WillReturnError(errors.New("begin error"))

		results, err := repo.BulkUpsertContacts(ctx, workspaceID, contacts)

		require.Error(t, err)
		assert.Nil(t, results)
		assert.Contains(t, err.Error(), "failed to begin transaction")

		err = mock.ExpectationsWereMet()
		assert.NoError(t, err)
	})

	t.Run("query execution fails", func(t *testing.T) {
		contacts := []*domain.Contact{
			{Email: "test@example.com", CreatedAt: now, UpdatedAt: now},
		}

		mock.ExpectBegin()
		expectBulkContactLock(mock)
		mock.ExpectQuery(`INSERT INTO contacts`).
			WillReturnError(errors.New("query error"))
		mock.ExpectRollback()

		results, err := repo.BulkUpsertContacts(ctx, workspaceID, contacts)

		require.Error(t, err)
		assert.Nil(t, results)
		assert.Contains(t, err.Error(), "failed to execute bulk upsert")

		err = mock.ExpectationsWereMet()
		assert.NoError(t, err)
	})

	// A row that brings an external_id another contact holds, or two rows that bring the
	// same one, fail the whole statement: the caller then applies the rows one by one.
	for _, constraint := range []string{"contacts_external_id_key", "contacts_email_key"} {
		t.Run("a unique violation on "+constraint+" is a conflict the caller resolves row by row", func(t *testing.T) {
			contacts := []*domain.Contact{
				{Email: "test@example.com", ExternalID: &domain.NullableString{String: "ext-1"}},
			}

			mock.ExpectBegin()
			expectBulkContactLock(mock)
			mock.ExpectQuery(`INSERT INTO contacts`).
				WillReturnError(&pq.Error{Code: "23505", Constraint: constraint})
			mock.ExpectRollback()

			results, err := repo.BulkUpsertContacts(ctx, workspaceID, contacts)

			require.ErrorIs(t, err, domain.ErrContactUpsertConflict)
			assert.Nil(t, results)
			assert.NoError(t, mock.ExpectationsWereMet())
		})
	}

	t.Run("row scan fails", func(t *testing.T) {
		contacts := []*domain.Contact{
			{Email: "test@example.com", CreatedAt: now, UpdatedAt: now},
		}

		mock.ExpectBegin()
		expectBulkContactLock(mock)
		mock.ExpectQuery(`INSERT INTO contacts`).
			WillReturnRows(
				sqlmock.NewRows([]string{"id", "email", "is_new"}).
					AddRow("0190a1b2-0000-7000-8000-000000000006", "test@example.com", "invalid_boolean"), // Invalid bool value
			)
		mock.ExpectRollback()

		results, err := repo.BulkUpsertContacts(ctx, workspaceID, contacts)

		require.Error(t, err)
		assert.Nil(t, results)

		err = mock.ExpectationsWereMet()
		assert.NoError(t, err)
	})

	t.Run("transaction commit fails", func(t *testing.T) {
		contacts := []*domain.Contact{
			{Email: "test@example.com", CreatedAt: now, UpdatedAt: now},
		}

		mock.ExpectBegin()
		expectBulkContactLock(mock)
		mock.ExpectQuery(`INSERT INTO contacts`).
			WillReturnRows(
				sqlmock.NewRows([]string{"id", "email", "is_new"}).
					AddRow("0190a1b2-0000-7000-8000-000000000007", "test@example.com", true),
			)
		mock.ExpectCommit().WillReturnError(errors.New("commit error"))

		results, err := repo.BulkUpsertContacts(ctx, workspaceID, contacts)

		require.Error(t, err)
		assert.Nil(t, results)
		assert.Contains(t, err.Error(), "failed to commit transaction")

		err = mock.ExpectationsWereMet()
		assert.NoError(t, err)
	})
}

func TestContactRepository_Count(t *testing.T) {
	// Test contactRepository.Count - this was at 0% coverage
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	repo := NewContactRepository(mockWorkspaceRepo)

	db, mock, cleanup := setupMockDB(t)
	defer cleanup()

	ctx := context.Background()
	workspaceID := "workspace123"

	t.Run("Success - Returns count", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		mock.ExpectQuery(`SELECT COUNT\(\*\) FROM contacts`).
			WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(42))

		count, err := repo.Count(ctx, workspaceID)
		assert.NoError(t, err)
		assert.Equal(t, 42, count)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("Error - Connection error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(nil, errors.New("connection error"))

		count, err := repo.Count(ctx, workspaceID)
		assert.Error(t, err)
		assert.Equal(t, 0, count)
		assert.Contains(t, err.Error(), "failed to get workspace connection")
	})

	t.Run("Error - Query error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		mock.ExpectQuery(`SELECT COUNT\(\*\) FROM contacts`).
			WillReturnError(errors.New("query error"))

		count, err := repo.Count(ctx, workspaceID)
		assert.Error(t, err)
		assert.Equal(t, 0, count)
		assert.Contains(t, err.Error(), "failed to execute count query")
	})
}

func TestContactRepository_GetBatchForSegment(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	repo := NewContactRepository(mockWorkspaceRepo)

	db, mock, cleanup := setupMockDB(t)
	defer cleanup()

	ctx := context.Background()
	workspaceID := "workspace123"
	const query = `SELECT id::text FROM contacts ORDER BY id ASC LIMIT \$1 OFFSET \$2`

	t.Run("Success - Returns the contact ids in id order", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		mock.ExpectQuery(query).
			WithArgs(10, int64(0)).
			WillReturnRows(sqlmock.NewRows([]string{"id"}).
				AddRow(batchContactC).
				AddRow(batchContactD))

		ids, err := repo.GetBatchForSegment(ctx, workspaceID, 0, 10)
		assert.NoError(t, err)
		assert.Equal(t, []string{batchContactC, batchContactD}, ids)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("Success - Empty result", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		mock.ExpectQuery(query).
			WithArgs(10, int64(100)).
			WillReturnRows(sqlmock.NewRows([]string{"id"}))

		ids, err := repo.GetBatchForSegment(ctx, workspaceID, 100, 10)
		assert.NoError(t, err)
		assert.Empty(t, ids)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("Error - Connection error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(nil, errors.New("connection error"))

		ids, err := repo.GetBatchForSegment(ctx, workspaceID, 0, 10)
		assert.Error(t, err)
		assert.Nil(t, ids)
		assert.Contains(t, err.Error(), "failed to get workspace connection")
	})

	t.Run("Error - Query error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		mock.ExpectQuery(query).
			WithArgs(10, int64(0)).
			WillReturnError(errors.New("query error"))

		ids, err := repo.GetBatchForSegment(ctx, workspaceID, 0, 10)
		assert.Error(t, err)
		assert.Nil(t, ids)
		assert.Contains(t, err.Error(), "failed to query contact ids")
	})
}

// The contacts the segment batch tests page through, by id, in id order.
const (
	batchContactB = "0190a000-0000-7000-8000-00000000ba0b"
	batchContactC = "0190a000-0000-7000-8000-00000000ba0c"
	batchContactD = "0190a000-0000-7000-8000-00000000ba0d"
)

func TestContactRepository_GetBatchForSegmentAfter(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	repo := NewContactRepository(mockWorkspaceRepo)

	db, mock, cleanup := setupMockDB(t)
	defer cleanup()

	ctx := context.Background()
	workspaceID := "workspace123"
	const query = `SELECT id::text FROM contacts WHERE id > \$1::uuid ORDER BY id ASC LIMIT \$2`
	// An empty cursor has no uuid to compare with: the first page is read without one.
	const firstPage = `SELECT id::text FROM contacts ORDER BY id ASC LIMIT \$1$`

	t.Run("Success - Returns the contacts after the cursor", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().GetConnection(ctx, workspaceID).Return(db, nil)

		mock.ExpectQuery(query).
			WithArgs(batchContactB, 10).
			WillReturnRows(sqlmock.NewRows([]string{"id"}).
				AddRow(batchContactC).
				AddRow(batchContactD))

		ids, err := repo.GetBatchForSegmentAfter(ctx, workspaceID, batchContactB, 10)
		assert.NoError(t, err)
		assert.Equal(t, []string{batchContactC, batchContactD}, ids)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("Success - Empty cursor starts from the first contact", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().GetConnection(ctx, workspaceID).Return(db, nil)

		mock.ExpectQuery(firstPage).
			WithArgs(10).
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(batchContactB))

		ids, err := repo.GetBatchForSegmentAfter(ctx, workspaceID, "", 10)
		assert.NoError(t, err)
		assert.Equal(t, []string{batchContactB}, ids)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("Error - Connection error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().GetConnection(ctx, workspaceID).Return(nil, errors.New("connection error"))

		ids, err := repo.GetBatchForSegmentAfter(ctx, workspaceID, "", 10)
		assert.Error(t, err)
		assert.Nil(t, ids)
		assert.Contains(t, err.Error(), "failed to get workspace connection")
	})

	t.Run("Error - Query error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().GetConnection(ctx, workspaceID).Return(db, nil)

		mock.ExpectQuery(firstPage).WithArgs(10).WillReturnError(errors.New("query error"))

		ids, err := repo.GetBatchForSegmentAfter(ctx, workspaceID, "", 10)
		assert.Error(t, err)
		assert.Nil(t, ids)
		assert.Contains(t, err.Error(), "failed to query contact ids")
	})

	t.Run("Error - Scan error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().GetConnection(ctx, workspaceID).Return(db, nil)

		mock.ExpectQuery(query).
			WithArgs(batchContactB, 10).
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(nil))

		ids, err := repo.GetBatchForSegmentAfter(ctx, workspaceID, batchContactB, 10)
		assert.Error(t, err)
		assert.Nil(t, ids)
	})
}

func TestMarkEmailsAsBounced_FlipsActiveLists(t *testing.T) {
	db, mock, cleanup := setupMockDB(t)
	defer cleanup()

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	workspaceRepo.EXPECT().GetConnection(gomock.Any(), "ws-123").Return(db, nil)

	repo := NewContactRepository(workspaceRepo)
	at := time.Date(2026, 5, 12, 10, 0, 0, 0, time.UTC)
	emails := []string{"a@example.com", "b@example.com"}

	// Every row of the two emails flips to bounced, except a complained or bounced one
	mock.ExpectExec(`^WITH holders AS \( SELECT c\.id FROM contacts c WHERE c\.email = ANY\(\$1\) ORDER BY c\.id FOR KEY SHARE \) UPDATE contact_lists AS cl SET status = 'bounced', updated_at = \$2 FROM holders c WHERE cl\.contact_id = c\.id AND cl\.status NOT IN \('complained', 'bounced'\)$`).
		WithArgs(sqlmock.AnyArg(), at).
		WillReturnResult(sqlmock.NewResult(0, 4))

	err := repo.MarkEmailsAsBounced(context.Background(), "ws-123", emails, at)
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}

// A removal ends membership, not a bounce: the row of a contact removed from a list takes
// the bounce too, and stays removed. The automation email gate reads a removed row, so a
// removed row left active would let the list's automations keep emailing the address.
func TestMarkEmailsAsBounced_ReachesRemovedRowsAndKeepsThemRemoved(t *testing.T) {
	// The statement must neither filter on deleted_at nor write it, wherever in the
	// query either would appear; the complained-row guard stays.
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherFunc(func(_, actual string) error {
		if strings.Contains(actual, "deleted_at") {
			return fmt.Errorf("the bounce statement mentions deleted_at: %s", actual)
		}
		if !strings.Contains(actual, "status NOT IN ('complained', 'bounced')") {
			return fmt.Errorf("the bounce statement lost its complained-row guard: %s", actual)
		}
		return nil
	})))
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	workspaceRepo.EXPECT().GetConnection(gomock.Any(), "ws-123").Return(db, nil)

	repo := NewContactRepository(workspaceRepo)
	at := time.Now().UTC()

	mock.ExpectExec(`UPDATE contact_lists`).
		WithArgs(sqlmock.AnyArg(), at).
		WillReturnResult(sqlmock.NewResult(0, 1))

	err = repo.MarkEmailsAsBounced(context.Background(), "ws-123", []string{"a@example.com"}, at)
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestMarkEmailsAsBounced_PreservesComplained(t *testing.T) {
	// We can't make sqlmock evaluate the WHERE clause for real, but pinning the
	// regex guarantees that future refactors which drop the "NOT IN ('complained', 'bounced')"
	// guard will fail this test. The RowsAffected we return here represents only
	// the active rows that legitimately flipped — complained rows would not be touched.
	db, mock, cleanup := setupMockDB(t)
	defer cleanup()

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	workspaceRepo.EXPECT().GetConnection(gomock.Any(), "ws-123").Return(db, nil)

	repo := NewContactRepository(workspaceRepo)
	at := time.Now().UTC()

	mock.ExpectExec(`status NOT IN \('complained', 'bounced'\)`).
		WithArgs(sqlmock.AnyArg(), at).
		WillReturnResult(sqlmock.NewResult(0, 1))

	err := repo.MarkEmailsAsBounced(context.Background(), "ws-123", []string{"a@example.com"}, at)
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestMarkEmailsAsBounced_Idempotent(t *testing.T) {
	db, mock, cleanup := setupMockDB(t)
	defer cleanup()

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	workspaceRepo.EXPECT().GetConnection(gomock.Any(), "ws-123").Return(db, nil)

	repo := NewContactRepository(workspaceRepo)
	at := time.Now().UTC()

	// Already-bounced rows are excluded by the WHERE clause, so RowsAffected = 0.
	mock.ExpectExec(`UPDATE contact_lists`).
		WithArgs(sqlmock.AnyArg(), at).
		WillReturnResult(sqlmock.NewResult(0, 0))

	err := repo.MarkEmailsAsBounced(context.Background(), "ws-123", []string{"a@example.com"}, at)
	require.NoError(t, err, "calling twice on an already-bounced contact should not error")
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestMarkEmailsAsBounced_EmptyEmailsShortCircuits(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	// No GetConnection expectation — we must not even hit the DB.

	repo := NewContactRepository(workspaceRepo)
	err := repo.MarkEmailsAsBounced(context.Background(), "ws-123", nil, time.Now())
	require.NoError(t, err)
}

func TestMarkEmailsAsBounced_WorkspaceConnectionError(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	workspaceRepo.EXPECT().GetConnection(gomock.Any(), "ws-123").
		Return(nil, errors.New("boom"))

	repo := NewContactRepository(workspaceRepo)
	err := repo.MarkEmailsAsBounced(context.Background(), "ws-123", []string{"a@example.com"}, time.Now())
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to get workspace connection")
}

func TestMarkEmailsAsBounced_ExecError(t *testing.T) {
	db, mock, cleanup := setupMockDB(t)
	defer cleanup()

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	workspaceRepo.EXPECT().GetConnection(gomock.Any(), "ws-123").Return(db, nil)

	repo := NewContactRepository(workspaceRepo)
	at := time.Now().UTC()

	mock.ExpectExec(`UPDATE contact_lists`).
		WithArgs(sqlmock.AnyArg(), at).
		WillReturnError(errors.New("db down"))

	err := repo.MarkEmailsAsBounced(context.Background(), "ws-123", []string{"a@example.com"}, at)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to mark emails as bounced")
	assert.NoError(t, mock.ExpectationsWereMet())
}

// TestCreateContactIfAbsent covers the write the web analytics identify() path
// needs: an insert that is a no-op when the address is already a contact.
//
// UpsertContact cannot serve this. It merges every non-null field of the
// incoming contact over the stored one, so a beat carrying a geo-derived country
// would silently rewrite an address a human had corrected — and, because two
// beats for one new address race, the loser would emit a contact.updated webhook
// for a contact it did not change. DO NOTHING makes "create only if absent"
// atomic rather than a check followed by a write.
func TestCreateContactIfAbsent(t *testing.T) {
	newRepo := func(t *testing.T) (*contactRepository, sqlmock.Sqlmock, func()) {
		t.Helper()
		db, mock, cleanup := setupMockDB(t)
		ctrl := gomock.NewController(t)
		t.Cleanup(ctrl.Finish)
		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		workspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace123").Return(db, nil).AnyTimes()
		return NewContactRepository(workspaceRepo).(*contactRepository), mock, cleanup
	}

	t.Run("inserts an absent contact and reports it as created", func(t *testing.T) {
		repo, mock, cleanup := newRepo(t)
		defer cleanup()

		mock.ExpectExec(`INSERT INTO contacts .+ ON CONFLICT \(email\) DO NOTHING`).
			WillReturnResult(sqlmock.NewResult(0, 1))

		created, err := repo.CreateContactIfAbsent(context.Background(), "workspace123", &domain.Contact{
			Email:    "visitor@example.com",
			Country:  &domain.NullableString{String: "FR"},
			Language: &domain.NullableString{String: "fr-FR"},
		})
		require.NoError(t, err)
		assert.True(t, created)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("reports not-created when the address already exists", func(t *testing.T) {
		repo, mock, cleanup := newRepo(t)
		defer cleanup()

		// Zero rows affected is the whole signal: the ON CONFLICT arm ran, so the
		// stored contact was left exactly as it was.
		mock.ExpectExec(`INSERT INTO contacts .+ ON CONFLICT \(email\) DO NOTHING`).
			WillReturnResult(sqlmock.NewResult(0, 0))

		created, err := repo.CreateContactIfAbsent(context.Background(), "workspace123",
			&domain.Contact{Email: "known@example.com"})
		require.NoError(t, err)
		assert.False(t, created)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("surfaces a database failure instead of claiming creation", func(t *testing.T) {
		repo, mock, cleanup := newRepo(t)
		defer cleanup()

		mock.ExpectExec(`INSERT INTO contacts`).WillReturnError(errors.New("connection reset"))

		created, err := repo.CreateContactIfAbsent(context.Background(), "workspace123",
			&domain.Contact{Email: "visitor@example.com"})
		require.Error(t, err)
		assert.False(t, created)
	})
}

func TestGetContacts_Search(t *testing.T) {
	searchCondition := regexp.QuoteMeta(`(c.email ILIKE $1 OR c.first_name ILIKE $2 OR c.last_name ILIKE $3 OR c.full_name ILIKE $4 OR CONCAT_WS(' ', c.first_name, c.last_name) ILIKE $5 OR c.external_id ILIKE $6)`)
	run := func(t *testing.T, req *domain.GetContactsRequest, pattern string, args ...driver.Value) {
		t.Helper()
		db, mock, cleanup := setupMockDB(t)
		defer cleanup()
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()
		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		workspaceRepo.EXPECT().GetConnection(gomock.Any(), "ws").Return(db, nil)
		mock.ExpectQuery(pattern).WithArgs(args...).WillReturnRows(sqlmock.NewRows(contactColumns))

		req.WorkspaceID = "ws"
		req.Limit = 10
		_, err := NewContactRepository(workspaceRepo).GetContacts(context.Background(), req)
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	}
	six := func(p string) []driver.Value { return []driver.Value{p, p, p, p, p, p} }

	t.Run("one pattern over email, names, first and last name together, and external ID", func(t *testing.T) {
		run(t, &domain.GetContactsRequest{Search: "John"},
			`FROM contacts c WHERE `+searchCondition+` ORDER BY`, six("%John%")...)
	})

	t.Run("an underscore is not a wildcard", func(t *testing.T) {
		run(t, &domain.GetContactsRequest{Search: "a_b"}, searchCondition, six(`%a\_b%`)...)
	})

	t.Run("percent and backslash are escaped", func(t *testing.T) {
		run(t, &domain.GetContactsRequest{Search: `50%\off`}, searchCondition, six(`%50\%\\off%`)...)
	})

	t.Run("combined with list_id", func(t *testing.T) {
		args := append(six("%ann%"), "list1")
		run(t, &domain.GetContactsRequest{Search: "ann", ListID: "list1"},
			searchCondition+regexp.QuoteMeta(` AND EXISTS (SELECT 1 FROM contact_lists cl WHERE cl.contact_id = c.id AND cl.deleted_at IS NULL AND cl.list_id = $7)`),
			args...)
	})

	t.Run("empty adds no condition", func(t *testing.T) {
		run(t, &domain.GetContactsRequest{}, `FROM contacts c ORDER BY`)
	})

	t.Run("company_id keeps the contacts linked to a company not being deleted", func(t *testing.T) {
		run(t, &domain.GetContactsRequest{CompanyID: "co"},
			regexp.QuoteMeta(`FROM contacts c WHERE EXISTS (SELECT 1 FROM contact_companies cc JOIN companies co ON co.id = cc.company_id AND co.deleting_at IS NULL WHERE cc.contact_id = c.id AND cc.company_id = $1) ORDER BY`),
			"co")
	})
}

// The contacts a bulk upsert updates are locked in the order of their id and written in
// that order, the new ones last; the results come back in the order the caller gave.
func TestBulkUpsertContactsLocksAndWritesExistingContactsInTheOrderOfTheirID(t *testing.T) {
	db, mock, cleanup := setupMockDB(t)
	defer cleanup()
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()
	workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	workspaceRepo.EXPECT().GetConnection(gomock.Any(), "ws").Return(db, nil).AnyTimes()
	repo := NewContactRepository(workspaceRepo)

	given := []string{"new-2@example.com", "zoe@example.com", "new-1@example.com", "adam@example.com"}
	contacts := make([]*domain.Contact, len(given))
	for i, email := range given {
		contacts[i] = &domain.Contact{Email: email}
	}

	mock.ExpectBegin()
	// zoe's id comes before adam's.
	mock.ExpectQuery(`SELECT c\.email FROM contacts c WHERE c\.email = ANY\(\$1\) ORDER BY c\.id FOR UPDATE`).
		WithArgs(pq.Array(given)).
		WillReturnRows(sqlmock.NewRows([]string{"email"}).AddRow("zoe@example.com").AddRow("adam@example.com"))

	// The contacts to create come last, in the order of their email: two imports creating
	// the same contacts create them in the same order.
	written := []string{"zoe@example.com", "adam@example.com", "new-1@example.com", "new-2@example.com"}
	args := make([]driver.Value, len(written)*contactInsertFieldCount)
	for i := range args {
		args[i] = sqlmock.AnyArg()
	}
	for row, email := range written {
		args[row*contactInsertFieldCount] = email
	}
	mock.ExpectQuery(`INSERT INTO contacts`).WithArgs(args...).
		WillReturnRows(sqlmock.NewRows([]string{"id", "email", "is_new"}).
			AddRow("0190a1b2-0000-7000-8000-000000000001", "zoe@example.com", false).
			AddRow("0190a1b2-0000-7000-8000-000000000002", "adam@example.com", false).
			AddRow("0190a1b2-0000-7000-8000-000000000003", "new-1@example.com", true).
			AddRow("0190a1b2-0000-7000-8000-000000000004", "new-2@example.com", true))
	mock.ExpectCommit()

	results, err := repo.BulkUpsertContacts(context.Background(), "ws", contacts)
	require.NoError(t, err)
	require.Len(t, results, len(given))
	for i, email := range given {
		assert.Equal(t, email, results[i].Email)
	}
	assert.Equal(t, given[0], contacts[0].Email, "the slice of the caller keeps its order")
	assert.NoError(t, mock.ExpectationsWereMet())
}

// A deadlock ends the bulk statement when a contact created at one of its addresses after
// the lock is taken out of the order of the ids. Like an external_id another contact holds,
// it is a conflict the caller gets past by applying the rows one by one.
func TestBulkUpsertContactsReportsADeadlockAsAConflictToApplyRowByRow(t *testing.T) {
	deadlock := &pq.Error{Code: "40P01", Message: "deadlock detected"}
	lock := `SELECT c\.email FROM contacts c`
	rows := func() *sqlmock.Rows { return sqlmock.NewRows([]string{"email"}) }

	for name, expect := range map[string]func(mock sqlmock.Sqlmock){
		"while locking the contacts": func(mock sqlmock.Sqlmock) {
			mock.ExpectQuery(lock).WillReturnError(deadlock)
		},
		"while reading the locked contacts": func(mock sqlmock.Sqlmock) {
			mock.ExpectQuery(lock).WillReturnRows(rows().AddRow("a@example.com").RowError(0, deadlock))
		},
		"in the statement": func(mock sqlmock.Sqlmock) {
			mock.ExpectQuery(lock).WillReturnRows(rows())
			mock.ExpectQuery(`INSERT INTO contacts`).WillReturnError(deadlock)
		},
		"while reading what the statement wrote": func(mock sqlmock.Sqlmock) {
			mock.ExpectQuery(lock).WillReturnRows(rows())
			mock.ExpectQuery(`INSERT INTO contacts`).WillReturnRows(sqlmock.NewRows([]string{"id", "email", "is_new"}).
				AddRow("0190a1b2-0000-7000-8000-000000000001", "a@example.com", true).RowError(0, deadlock))
		},
	} {
		t.Run(name, func(t *testing.T) {
			db, mock, cleanup := setupMockDB(t)
			defer cleanup()
			ctrl := gomock.NewController(t)
			defer ctrl.Finish()
			workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
			workspaceRepo.EXPECT().GetConnection(gomock.Any(), "ws").Return(db, nil).AnyTimes()
			repo := NewContactRepository(workspaceRepo)

			mock.ExpectBegin()
			expect(mock)
			mock.ExpectRollback()

			results, err := repo.BulkUpsertContacts(context.Background(), "ws", []*domain.Contact{{Email: "a@example.com"}})
			require.ErrorIs(t, err, domain.ErrContactUpsertConflict)
			assert.Nil(t, results)
			assert.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestBulkUpsertContactsReturnsAFailureToLockTheContacts(t *testing.T) {
	db, mock, cleanup := setupMockDB(t)
	defer cleanup()
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()
	workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	workspaceRepo.EXPECT().GetConnection(gomock.Any(), "ws").Return(db, nil).AnyTimes()
	repo := NewContactRepository(workspaceRepo)

	mock.ExpectBegin()
	mock.ExpectQuery(`SELECT c\.email FROM contacts c`).WillReturnError(errors.New("connection reset"))
	mock.ExpectRollback()

	results, err := repo.BulkUpsertContacts(context.Background(), "ws", []*domain.Contact{{Email: "a@example.com"}})
	require.ErrorContains(t, err, "failed to lock the contacts to update")
	assert.Nil(t, results)
	assert.NoError(t, mock.ExpectationsWereMet())
}
