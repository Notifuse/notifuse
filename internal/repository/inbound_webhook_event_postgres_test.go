package repository

import (
	"context"
	"database/sql/driver"
	"encoding/base64"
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

func TestInboundWebhookEventRepository_ListEvents(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	repo := NewInboundWebhookEventRepository(mockWorkspaceRepo)

	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "ws-123"
	now := time.Now().UTC()

	// Set up the workspace connection expectation
	mockWorkspaceRepo.EXPECT().
		GetConnection(gomock.Any(), workspaceID).
		Return(db, nil)

	// Test with various filter parameters
	params := domain.InboundWebhookEventListParams{
		Limit:          10,
		EventType:      domain.EmailEventBounce,
		RecipientEmail: "test@example.com",
		MessageID:      "msg-123",
	}

	// Set up rows for the SQL query result
	rows := sqlmock.NewRows([]string{
		"id", "type", "source", "integration_id", "recipient_email",
		"message_id", "timestamp", "raw_payload",
		"bounce_type", "bounce_category", "bounce_diagnostic", "complaint_feedback_type",
		"created_at", "contact_id",
	}).
		AddRow(
			"evt-1", domain.EmailEventBounce, domain.WebhookSourceSES, "integration-1", "test@example.com",
			"msg-1", now, `{"key": "value1"}`,
			"hard", "unknown", "550 user unknown", "", now,
			nil, // contact_id
		).
		AddRow(
			"evt-2", domain.EmailEventBounce, domain.WebhookSourceSES, "integration-2", "test@example.com",
			"msg-2", now, `{"key": "value2"}`,
			"soft", "mailbox_full", "452 mailbox full", "", now,
			nil, // contact_id
		)

	// Expect a SQL query with filters
	mock.ExpectQuery(`SELECT .+ FROM inbound_webhook_events WHERE`).
		WillReturnRows(rows)

	// Call the method
	result, err := repo.ListEvents(ctx, workspaceID, params)
	assert.NoError(t, err)
	assert.NotNil(t, result)
	assert.Len(t, result.Events, 2)
	assert.Equal(t, "evt-1", result.Events[0].ID)
	assert.Equal(t, "evt-2", result.Events[1].ID)
	assert.Equal(t, "hard", result.Events[0].BounceType)
	assert.Equal(t, "soft", result.Events[1].BounceType)

	// Verify all expectations were met
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestInboundWebhookEventRepository_ListEvents_WithCursor(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	repo := NewInboundWebhookEventRepository(mockWorkspaceRepo)

	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "ws-123"
	now := time.Now().UTC()

	// Create a valid cursor (base64 encoded "timestamp~id")
	cursor := "MjAyMy0xMS0xMFQxMjozNDo1NiswMDowMH5ldnQtcHJldmlvdXM=" // Example base64 encoded cursor

	// Set up the workspace connection expectation
	mockWorkspaceRepo.EXPECT().
		GetConnection(gomock.Any(), workspaceID).
		Return(db, nil)

	// Test with cursor parameter
	params := domain.InboundWebhookEventListParams{
		Limit:  10,
		Cursor: cursor,
	}

	// Set up rows for the SQL query result
	rows := sqlmock.NewRows([]string{
		"id", "type", "source", "integration_id", "recipient_email",
		"message_id", "timestamp", "raw_payload",
		"bounce_type", "bounce_category", "bounce_diagnostic", "complaint_feedback_type",
		"created_at", "contact_id",
	}).
		AddRow(
			"evt-3", domain.EmailEventDelivered, domain.WebhookSourceSES, "integration-3", "test3@example.com",
			"msg-3", now, `{"key": "value3"}`,
			"", "", "", "", now,
			nil, // contact_id
		).
		AddRow(
			"evt-4", domain.EmailEventDelivered, domain.WebhookSourceSES, "integration-4", "test4@example.com",
			"msg-4", now, `{"key": "value4"}`,
			"", "", "", "", now,
			nil, // contact_id
		).
		AddRow(
			"evt-5", domain.EmailEventDelivered, domain.WebhookSourceSES, "integration-5", "test5@example.com",
			"msg-5", now, `{"key": "value5"}`,
			"", "", "", "", now,
			nil, // contact_id
		)

	// Expect a SQL query with cursor condition
	mock.ExpectQuery(`SELECT .+ FROM inbound_webhook_events WHERE`).
		WillReturnRows(rows)

	// Call the method
	result, err := repo.ListEvents(ctx, workspaceID, params)
	assert.NoError(t, err)
	assert.NotNil(t, result)
	assert.Len(t, result.Events, 3)
	assert.False(t, result.HasMore) // With 3 results and limit 10, HasMore should be false

	// Verify all expectations were met
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestInboundWebhookEventRepository_ListEvents_InvalidCursor(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	repo := NewInboundWebhookEventRepository(mockWorkspaceRepo)

	ctx := context.Background()
	workspaceID := "ws-123"

	// Test cases for invalid cursors
	testCases := []struct {
		name   string
		cursor string
	}{
		{
			name:   "Invalid base64",
			cursor: "not-base64!",
		},
		{
			name:   "Invalid format",
			cursor: "aW52YWxpZC1mb3JtYXQ=", // base64 of "invalid-format"
		},
		{
			name:   "Invalid timestamp",
			cursor: "bm90LWEtdGltZXN0YW1wfmV2dC0xMjM=", // base64 of "not-a-timestamp~evt-123"
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			params := domain.InboundWebhookEventListParams{
				Limit:  10,
				Cursor: tc.cursor,
			}

			// Set up the workspace connection expectation for each test case
			mockWorkspaceRepo.EXPECT().
				GetConnection(gomock.Any(), workspaceID).
				Return(nil, errors.New("connection error"))

			_, err := repo.ListEvents(ctx, workspaceID, params)
			assert.Error(t, err)
		})
	}
}

func TestInboundWebhookEventRepository_ListEvents_Error(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	repo := NewInboundWebhookEventRepository(mockWorkspaceRepo)

	ctx := context.Background()
	workspaceID := "ws-123"
	params := domain.InboundWebhookEventListParams{Limit: 10}

	// Test case 1: Database connection error
	mockWorkspaceRepo.EXPECT().
		GetConnection(gomock.Any(), workspaceID).
		Return(nil, errors.New("connection error"))

	result, err := repo.ListEvents(ctx, workspaceID, params)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to get workspace connection")
	assert.Nil(t, result)

	// Test case 2: SQL execution error
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	mockWorkspaceRepo.EXPECT().
		GetConnection(gomock.Any(), workspaceID).
		Return(db, nil)

	mock.ExpectQuery("SELECT").
		WillReturnError(errors.New("database error"))

	result, err = repo.ListEvents(ctx, workspaceID, params)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to query inbound webhook events")
	assert.Nil(t, result)

	// Test case 3: Scan error
	mockWorkspaceRepo.EXPECT().
		GetConnection(gomock.Any(), workspaceID).
		Return(db, nil)

	rows := sqlmock.NewRows([]string{"id"}). // Deliberately wrong number of columns
							AddRow("evt-1")

	mock.ExpectQuery("SELECT").
		WillReturnRows(rows)

	result, err = repo.ListEvents(ctx, workspaceID, params)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to scan inbound webhook event row")
	assert.Nil(t, result)
}

func TestInboundWebhookEventRepository_StoreEvents(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	repo := NewInboundWebhookEventRepository(mockWorkspaceRepo)

	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "ws-123"
	now := time.Now().UTC()

	// Create a batch of events
	msg1 := "msg-1"
	msg2 := "msg-2"
	events := []*domain.InboundWebhookEvent{
		{
			ID:                    "evt-1",
			Type:                  domain.EmailEventBounce,
			Source:                domain.WebhookSourceSES,
			IntegrationID:         "integration-1",
			RecipientEmail:        "test1@example.com",
			MessageID:             &msg1,
			Timestamp:             now,
			RawPayload:            `{"key": "value1"}`,
			BounceType:            "hard",
			BounceCategory:        "unknown",
			BounceDiagnostic:      "550 user unknown",
			ComplaintFeedbackType: "",
		},
		{
			ID:                    "evt-2",
			Type:                  domain.EmailEventDelivered,
			Source:                domain.WebhookSourceSES,
			IntegrationID:         "integration-1",
			RecipientEmail:        "test2@example.com",
			MessageID:             &msg2,
			Timestamp:             now,
			RawPayload:            `{"key": "value2"}`,
			BounceType:            "",
			BounceCategory:        "",
			BounceDiagnostic:      "",
			ComplaintFeedbackType: "",
		},
	}

	t.Run("Success - Multiple Events", func(t *testing.T) {
		// Set up the workspace connection expectation
		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		// We're expecting a multi-value INSERT statement
		mock.ExpectExec("(?s)INSERT INTO inbound_webhook_events.*ON CONFLICT DO NOTHING").
			WithArgs(
				events[0].ID, events[0].Type, events[0].Source, events[0].IntegrationID, events[0].RecipientEmail,
				events[0].MessageID, events[0].Timestamp, events[0].RawPayload,
				events[0].BounceType, events[0].BounceCategory, events[0].BounceDiagnostic, events[0].ComplaintFeedbackType, sqlmock.AnyArg(), nil,
				events[1].ID, events[1].Type, events[1].Source, events[1].IntegrationID, events[1].RecipientEmail,
				events[1].MessageID, events[1].Timestamp, events[1].RawPayload,
				events[1].BounceType, events[1].BounceCategory, events[1].BounceDiagnostic, events[1].ComplaintFeedbackType, sqlmock.AnyArg(), nil,
			).
			WillReturnResult(sqlmock.NewResult(0, 2))

		// Call the method
		err := repo.StoreEvents(ctx, workspaceID, events)
		assert.NoError(t, err)

		// Verify all expectations were met
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("Success - Single Event", func(t *testing.T) {
		// Create a new mock setup
		db, mock, err = sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		// Set up the workspace connection expectation
		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		// We're expecting a single-value INSERT statement
		mock.ExpectExec("(?s)INSERT INTO inbound_webhook_events.*ON CONFLICT DO NOTHING").
			WithArgs(
				events[0].ID, events[0].Type, events[0].Source, events[0].IntegrationID, events[0].RecipientEmail,
				events[0].MessageID, events[0].Timestamp, events[0].RawPayload,
				events[0].BounceType, events[0].BounceCategory, events[0].BounceDiagnostic, events[0].ComplaintFeedbackType, sqlmock.AnyArg(), nil,
			).
			WillReturnResult(sqlmock.NewResult(0, 1))

		// Call the method with a single event
		err := repo.StoreEvents(ctx, workspaceID, events[:1])
		assert.NoError(t, err)

		// Verify all expectations were met
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("Success - Empty Events", func(t *testing.T) {
		// No database calls should occur for empty events slice
		err := repo.StoreEvents(ctx, workspaceID, []*domain.InboundWebhookEvent{})
		assert.NoError(t, err)
	})

	t.Run("Error - Connection Failure", func(t *testing.T) {
		// Set up the workspace connection to return an error
		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(nil, errors.New("connection error"))

		err := repo.StoreEvents(ctx, workspaceID, events)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "failed to get workspace connection")
	})

	t.Run("Error - SQL Execution Failure", func(t *testing.T) {
		// Create a new mock setup
		db, mock, err = sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		// Set up the workspace connection expectation
		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		// Expect the SQL query but return an error
		mock.ExpectExec("(?s)INSERT INTO inbound_webhook_events.*ON CONFLICT DO NOTHING").
			WithArgs(
				events[0].ID, events[0].Type, events[0].Source, events[0].IntegrationID, events[0].RecipientEmail,
				events[0].MessageID, events[0].Timestamp, events[0].RawPayload,
				events[0].BounceType, events[0].BounceCategory, events[0].BounceDiagnostic, events[0].ComplaintFeedbackType, sqlmock.AnyArg(), nil,
				events[1].ID, events[1].Type, events[1].Source, events[1].IntegrationID, events[1].RecipientEmail,
				events[1].MessageID, events[1].Timestamp, events[1].RawPayload,
				events[1].BounceType, events[1].BounceCategory, events[1].BounceDiagnostic, events[1].ComplaintFeedbackType, sqlmock.AnyArg(), nil,
			).
			WillReturnError(errors.New("database error"))

		err := repo.StoreEvents(ctx, workspaceID, events)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "failed to store inbound webhook events batch")
	})
}

// Test StoreEvent separately - the implementation that calls StoreEvents
func TestInboundWebhookEventRepository_StoreEvent(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	repo := NewInboundWebhookEventRepository(mockWorkspaceRepo).(*inboundWebhookEventRepository)

	ctx := context.Background()
	workspaceID := "ws-123"
	now := time.Now().UTC()

	// Create a single event
	msgID := "msg-1"
	event := &domain.InboundWebhookEvent{
		ID:                    "evt-1",
		Type:                  domain.EmailEventBounce,
		Source:                domain.WebhookSourceSES,
		IntegrationID:         "integration-1",
		RecipientEmail:        "test1@example.com",
		MessageID:             &msgID,
		Timestamp:             now,
		RawPayload:            `{"key": "value1"}`,
		BounceType:            "hard",
		BounceCategory:        "unknown",
		BounceDiagnostic:      "550 user unknown",
		ComplaintFeedbackType: "",
	}

	t.Run("successful store", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		// Set up the workspace connection expectation
		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		// We're expecting a single-value INSERT statement
		mock.ExpectExec("(?s)INSERT INTO inbound_webhook_events.*ON CONFLICT DO NOTHING").
			WithArgs(
				event.ID, event.Type, event.Source, event.IntegrationID, event.RecipientEmail,
				event.MessageID, event.Timestamp, event.RawPayload,
				event.BounceType, event.BounceCategory, event.BounceDiagnostic, event.ComplaintFeedbackType, sqlmock.AnyArg(), nil,
			).
			WillReturnResult(sqlmock.NewResult(0, 1))

		// Call the StoreEvent method
		err = repo.StoreEvent(ctx, workspaceID, event)
		assert.NoError(t, err)

		// Verify all expectations were met
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("connection error", func(t *testing.T) {
		// Set up the workspace connection to return an error
		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(nil, errors.New("connection error"))

		err := repo.StoreEvent(ctx, workspaceID, event)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "failed to get workspace connection")
	})

	t.Run("execution error", func(t *testing.T) {
		// Create a new mock setup
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		// Set up the workspace connection expectation
		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		// Expect the SQL query but return an error
		mock.ExpectExec("(?s)INSERT INTO inbound_webhook_events.*ON CONFLICT DO NOTHING").
			WithArgs(
				event.ID, event.Type, event.Source, event.IntegrationID, event.RecipientEmail,
				event.MessageID, event.Timestamp, event.RawPayload,
				event.BounceType, event.BounceCategory, event.BounceDiagnostic, event.ComplaintFeedbackType, sqlmock.AnyArg(), nil,
			).
			WillReturnError(errors.New("database error"))

		err = repo.StoreEvent(ctx, workspaceID, event)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "failed to store inbound webhook events batch")
	})
}

func TestInboundWebhookEventRepository_DeleteForContact(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	repo := NewInboundWebhookEventRepository(mockWorkspaceRepo)

	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "ws-123"
	// The rows are redacted, with the contact id they carried, where the scope reaches them.
	condition, args := erasureScopeSQL(erasureScopeGone, "e", "recipient_email", "DELETED_EMAIL")
	redaction := `UPDATE inbound_webhook_events e\s+SET recipient_email = \$1, contact_id = NULL, raw_payload = '\{\}', bounce_diagnostic = NULL\s+WHERE ` + condition + `$`

	t.Run("successful redaction", func(t *testing.T) {
		// Set up the workspace connection expectation
		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		mock.ExpectExec(redaction).
			WithArgs(args...).
			WillReturnResult(sqlmock.NewResult(0, 3))

		err := repo.DeleteForContact(ctx, workspaceID, erasureScopeGone)
		assert.NoError(t, err)

		// Verify all expectations were met
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("successful redaction with no rows affected", func(t *testing.T) {
		// Create a new mock setup
		db2, mock2, err2 := sqlmock.New()
		require.NoError(t, err2)
		defer func() { _ = db2.Close() }()

		// Set up the workspace connection expectation
		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db2, nil)

		mock2.ExpectExec(redaction).
			WithArgs(args...).
			WillReturnResult(sqlmock.NewResult(0, 0))

		err := repo.DeleteForContact(ctx, workspaceID, erasureScopeGone)
		assert.NoError(t, err)

		// Verify all expectations were met
		assert.NoError(t, mock2.ExpectationsWereMet())
	})

	t.Run("workspace connection error", func(t *testing.T) {
		// Set up the workspace connection to return an error
		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(nil, errors.New("connection error"))

		err := repo.DeleteForContact(ctx, workspaceID, erasureScopeGone)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "failed to get workspace connection")
	})

	t.Run("execution error", func(t *testing.T) {
		// Create a new mock setup
		db3, mock3, err3 := sqlmock.New()
		require.NoError(t, err3)
		defer func() { _ = db3.Close() }()

		// Set up the workspace connection expectation
		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db3, nil)

		mock3.ExpectExec(redaction).
			WithArgs(args...).
			WillReturnError(errors.New("execution error"))

		err := repo.DeleteForContact(ctx, workspaceID, erasureScopeGone)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "failed to redact email in inbound webhook events")
	})

	t.Run("rows affected error", func(t *testing.T) {
		// Create a new mock setup
		db4, mock4, err4 := sqlmock.New()
		require.NoError(t, err4)
		defer func() { _ = db4.Close() }()

		// Set up the workspace connection expectation
		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db4, nil)

		mock4.ExpectExec(redaction).
			WithArgs(args...).
			WillReturnResult(sqlmock.NewErrorResult(errors.New("rows affected error")))

		err := repo.DeleteForContact(ctx, workspaceID, erasureScopeGone)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "failed to get affected rows")
	})
}

// The first pass of a deletion runs while the contact still exists: a row without a contact
// id is reached by the address only while that contact holds it.
func TestInboundWebhookEventRepository_DeleteForContact_WhileTheContactExists(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()
	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), "ws-123").Return(db, nil)

	condition, args := erasureScopeSQL(erasureScopeAlive, "e", "recipient_email", "DELETED_EMAIL")
	mock.ExpectExec(`WHERE ` + condition + `$`).WithArgs(args...).WillReturnResult(sqlmock.NewResult(0, 1))

	require.NoError(t, NewInboundWebhookEventRepository(mockWorkspaceRepo).DeleteForContact(context.Background(), "ws-123", erasureScopeAlive))
	assert.NoError(t, mock.ExpectationsWereMet())
}

// TestInboundWebhookEventRepository_ListEvents_CursorSubSecondPrecision guards the
// webhook events log against the same truncation as the broadcast log: providers
// deliver events in bursts that land inside one wall-clock second, so the emitted
// cursor must keep the sub-second part of the timestamp.
func TestInboundWebhookEventRepository_ListEvents_CursorSubSecondPrecision(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	repo := NewInboundWebhookEventRepository(mockWorkspaceRepo)

	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	workspaceID := "ws-123"

	first := time.Date(2026, 8, 6, 20, 53, 20, 903753000, time.UTC)
	second := time.Date(2026, 8, 6, 20, 53, 20, 760394000, time.UTC)

	mockWorkspaceRepo.EXPECT().
		GetConnection(gomock.Any(), workspaceID).
		Return(db, nil)

	rows := sqlmock.NewRows([]string{
		"id", "type", "source", "integration_id", "recipient_email",
		"message_id", "timestamp", "raw_payload",
		"bounce_type", "bounce_category", "bounce_diagnostic", "complaint_feedback_type",
		"created_at", "contact_id",
	}).
		AddRow("evt-a", domain.EmailEventDelivered, domain.WebhookSourceSES, "integration-1", "a@example.com",
			"msg-a", first, `{"key": "a"}`, "", "", "", "", first, nil).
		AddRow("evt-b", domain.EmailEventDelivered, domain.WebhookSourceSES, "integration-1", "b@example.com",
			"msg-b", second, `{"key": "b"}`, "", "", "", "", second, nil)

	mock.ExpectQuery(`SELECT .+ FROM inbound_webhook_events`).
		WillReturnRows(rows)

	result, err := repo.ListEvents(ctx, workspaceID, domain.InboundWebhookEventListParams{Limit: 1})
	require.NoError(t, err)
	require.Len(t, result.Events, 1)
	require.True(t, result.HasMore)
	require.NotEmpty(t, result.NextCursor)

	decoded, err := base64.StdEncoding.DecodeString(result.NextCursor)
	require.NoError(t, err)
	parts := strings.Split(string(decoded), "~")
	require.Len(t, parts, 2)
	assert.Equal(t, "evt-a", parts[1])

	cursorTime, err := time.Parse(time.RFC3339Nano, parts[0])
	require.NoError(t, err)
	assert.True(t, cursorTime.Equal(first),
		"cursor must preserve sub-second precision: encoded %q, want %s", parts[0], first.Format(time.RFC3339Nano))
	assert.True(t, second.Before(cursorTime),
		"event at %s would be skipped by the next page's WHERE timestamp < %s",
		second.Format(time.RFC3339Nano), cursorTime.Format(time.RFC3339Nano))
}

// The source filter adds its condition, with the provider as an argument, and nothing
// without it.
func TestInboundWebhookEventRepository_ListEvents_Source(t *testing.T) {
	columns := []string{
		"id", "type", "source", "integration_id", "recipient_email",
		"message_id", "timestamp", "raw_payload",
		"bounce_type", "bounce_category", "bounce_diagnostic", "complaint_feedback_type",
		"created_at",
	}
	const contactID = "0190d5a4-1c2b-4000-8000-0000000000a1"
	for _, tc := range []struct {
		name    string
		source  domain.WebhookSource
		contact string
		email   string
		query   string
		args    []driver.Value
	}{
		{"with source", domain.WebhookSourcePostmark, "", "", `FROM inbound_webhook_events WHERE source = \$1 ORDER BY`, []driver.Value{"postmark"}},
		{"without source", "", "", "", `FROM inbound_webhook_events ORDER BY`, nil},
		{"of one contact", "", contactID, "", `FROM inbound_webhook_events WHERE contact_id = \$1::uuid ORDER BY`, []driver.Value{contactID}},
		{"of one contact at one address", "", contactID, "old@example.com", `FROM inbound_webhook_events WHERE recipient_email = \$1 AND contact_id = \$2::uuid ORDER BY`, []driver.Value{"old@example.com", contactID}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			defer ctrl.Finish()
			mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
			repo := NewInboundWebhookEventRepository(mockWorkspaceRepo)
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			defer func() { _ = db.Close() }()
			mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), "ws-123").Return(db, nil)

			expect := mock.ExpectQuery(tc.query)
			if tc.args != nil {
				expect = expect.WithArgs(tc.args...)
			} else {
				expect = expect.WithoutArgs()
			}
			expect.WillReturnRows(sqlmock.NewRows(columns))

			_, err = repo.ListEvents(context.Background(), "ws-123", domain.InboundWebhookEventListParams{Limit: 10, Source: tc.source, ContactID: tc.contact, RecipientEmail: tc.email})
			require.NoError(t, err)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

// An event is stored with its contact: the one the caller named, otherwise the holder of
// its address, looked up and locked by the insert itself.
func TestInboundWebhookEventRepository_StoresTheContactOfAnEvent(t *testing.T) {
	const workspaceID = "workspace-1"
	const contactID = "00000000-0000-4000-8000-000000000007"
	now := time.Now().UTC()
	messageID := "msg-1"
	event := func(id string, contact *string) *domain.InboundWebhookEvent {
		e := domain.NewInboundWebhookEvent(id, domain.EmailEventBounce, domain.WebhookSourceSES, "integration-1",
			"jane@example.com", &messageID, now, `{}`)
		e.ContactID = contact
		return e
	}
	setup := func(t *testing.T) (domain.InboundWebhookEventRepository, sqlmock.Sqlmock) {
		ctrl := gomock.NewController(t)
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		workspaceRepo.EXPECT().GetConnection(gomock.Any(), workspaceID).Return(db, nil)
		return NewInboundWebhookEventRepository(workspaceRepo), mock
	}
	// The statement locks the contacts it reads, and gives a named contact no fallback to
	// the holder of the address.
	const statement = `(?s)named AS MATERIALIZED \(.*FROM contacts c.*c\.id IN \(SELECT i\.named_contact FROM incoming i.*FOR KEY SHARE.*` +
		`holders AS MATERIALIZED \(.*c\.email IN \(SELECT i\.recipient_email FROM incoming i WHERE i\.named_contact IS NULL\).*FOR KEY SHARE.*` +
		`INSERT INTO inbound_webhook_events \(.*contact_id\s*\).*CASE WHEN i\.named_contact IS NULL\s+THEN \(SELECT h\.id FROM holders h WHERE h\.email = i\.recipient_email\)\s+` +
		`ELSE \(SELECT n\.id FROM named n WHERE n\.id = i\.named_contact\)`
	args := func(e *domain.InboundWebhookEvent, contact interface{}) []driver.Value {
		return []driver.Value{e.ID, e.Type, e.Source, e.IntegrationID, e.RecipientEmail, e.MessageID, e.Timestamp, e.RawPayload,
			e.BounceType, e.BounceCategory, e.BounceDiagnostic, e.ComplaintFeedbackType, sqlmock.AnyArg(), contact}
	}

	t.Run("a batch names the contact of each event that has one", func(t *testing.T) {
		repo, mock := setup(t)
		named, unnamed := event("11111111-1111-4111-8111-111111111111", stringPtr(contactID)), event("22222222-2222-4222-8222-222222222222", nil)
		mock.ExpectExec(statement + `.*ON CONFLICT DO NOTHING`).
			WithArgs(append(args(named, contactID), args(unnamed, nil)...)...).
			WillReturnResult(sqlmock.NewResult(0, 2))

		require.NoError(t, repo.StoreEvents(context.Background(), workspaceID, []*domain.InboundWebhookEvent{named, unnamed}))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("a listed event carries its contact", func(t *testing.T) {
		repo, mock := setup(t)
		rows := sqlmock.NewRows([]string{
			"id", "type", "source", "integration_id", "recipient_email", "message_id", "timestamp", "raw_payload",
			"bounce_type", "bounce_category", "bounce_diagnostic", "complaint_feedback_type", "created_at", "contact_id",
		}).
			AddRow("evt-a", domain.EmailEventBounce, domain.WebhookSourceSES, "integration-1", "jane@example.com",
				"msg-a", now, `{}`, "", "", "", "", now, contactID).
			AddRow("evt-b", domain.EmailEventBounce, domain.WebhookSourceSES, "integration-1", "nobody@example.com",
				"msg-b", now, `{}`, "", "", "", "", now, nil)
		mock.ExpectQuery(`SELECT .+created_at, contact_id FROM inbound_webhook_events`).WillReturnRows(rows)

		result, err := repo.ListEvents(context.Background(), workspaceID, domain.InboundWebhookEventListParams{Limit: 10})
		require.NoError(t, err)
		require.Len(t, result.Events, 2)
		require.NotNil(t, result.Events[0].ContactID)
		assert.Equal(t, contactID, *result.Events[0].ContactID)
		assert.Nil(t, result.Events[1].ContactID, "an event about an address nobody held")
	})
}
