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

const testSecretKey = "test-secret-key-for-encryption-tests"

// StringArrayConverter is a custom ValueConverter for pq.StringArray to handle it in sqlmock.
// This is needed because sqlmock doesn't natively support PostgreSQL array types.
//
// Usage in tests:
//   - Use pq.Array(value) when expecting array arguments in WithArgs()
//   - Use "{}" string format for empty arrays in mock return rows (AddRow)
type StringArrayConverter struct{}

// ConvertValue converts pq.StringArray to a driver.Value for sqlmock compatibility.
func (s StringArrayConverter) ConvertValue(v interface{}) (driver.Value, error) {
	switch x := v.(type) {
	case pq.StringArray:
		return x, nil
	default:
		return driver.DefaultParameterConverter.ConvertValue(v)
	}
}

func setupMessageHistoryTest(t *testing.T) (*mocks.MockWorkspaceRepository, domain.MessageHistoryRepository, sqlmock.Sqlmock, *sql.DB, func()) {
	ctrl := gomock.NewController(t)
	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)

	// Create a real DB connection with sqlmock.
	// The custom ValueConverter helps sqlmock handle pq.StringArray types.
	db, mock, err := sqlmock.New(sqlmock.ValueConverterOption(StringArrayConverter{}))
	require.NoError(t, err)

	repo := NewMessageHistoryRepository(mockWorkspaceRepo)

	// Set up cleanup function
	cleanup := func() {
		_ = db.Close()
		ctrl.Finish()
	}

	return mockWorkspaceRepo, repo, mock, db, cleanup
}

func createSampleMessageHistory() *domain.MessageHistory {
	// Use a fixed timestamp to avoid timing issues in CI
	now := time.Date(2023, 1, 1, 12, 0, 0, 0, time.UTC)
	externalID := "ext-123"
	broadcastID := "broadcast-123"
	messageData := domain.MessageData{
		Data: map[string]interface{}{
			"subject": "Test Subject",
			"body":    "Test Body",
		},
	}

	return &domain.MessageHistory{
		ID:              "msg-123",
		ExternalID:      &externalID,
		ContactEmail:    "test@example.com",
		BroadcastID:     &broadcastID,
		ListID:          nil, // No list
		TemplateID:      "template-123",
		TemplateVersion: 1,
		Channel:         "email",
		StatusInfo:      nil,
		MessageData:     messageData,
		SentAt:          now,
		DeliveredAt:     nil,
		FailedAt:        nil,
		OpenedAt:        nil,
		ClickedAt:       nil,
		BouncedAt:       nil,
		ComplainedAt:    nil,
		UnsubscribedAt:  nil,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
}

func TestMessageHistoryRepository_Create(t *testing.T) {
	mockWorkspaceRepo, repo, mock, db, cleanup := setupMessageHistoryTest(t)
	defer cleanup()

	ctx := context.Background()
	workspaceID := "workspace-123"
	message := createSampleMessageHistory()

	t.Run("successful creation", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		mock.ExpectExec(`INSERT INTO message_history`).
			WithArgs(
				message.ID,
				message.ExternalID,
				message.ContactEmail,
				message.BroadcastID,
				message.AutomationID,
				message.TransactionalNotificationID,
				message.ListID,
				message.TemplateID,
				message.TemplateVersion,
				message.Channel,
				message.StatusInfo,
				sqlmock.AnyArg(), // message_data
				sqlmock.AnyArg(), // channel_options
				sqlmock.AnyArg(), // attachments
				message.SentAt,
				message.DeliveredAt,
				message.FailedAt,
				message.OpenedAt,
				message.ClickedAt,
				message.BouncedAt,
				message.ComplainedAt,
				message.UnsubscribedAt,
				message.CreatedAt,
				message.UpdatedAt,
				message.SMTPMessageID,
				message.OpensTracked,
				message.ClicksTracked,
				message.ContactID,
			).
			WillReturnResult(sqlmock.NewResult(1, 1))

		err := repo.Create(ctx, workspaceID, testSecretKey, message)
		require.NoError(t, err)
	})

	t.Run("workspace connection error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(nil, errors.New("connection error"))

		err := repo.Create(ctx, workspaceID, testSecretKey, message)
		require.Error(t, err)
		require.Contains(t, err.Error(), "failed to get workspace connection")
	})

	t.Run("execution error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		mock.ExpectExec(`INSERT INTO message_history`).
			WithArgs(
				message.ID,
				message.ExternalID,
				message.ContactEmail,
				message.BroadcastID,
				message.AutomationID,
				message.TransactionalNotificationID,
				message.ListID,
				message.TemplateID,
				message.TemplateVersion,
				message.Channel,
				message.StatusInfo,
				sqlmock.AnyArg(), // message_data
				sqlmock.AnyArg(), // channel_options
				sqlmock.AnyArg(), // attachments
				message.SentAt,
				message.DeliveredAt,
				message.FailedAt,
				message.OpenedAt,
				message.ClickedAt,
				message.BouncedAt,
				message.ComplainedAt,
				message.UnsubscribedAt,
				message.CreatedAt,
				message.UpdatedAt,
				message.SMTPMessageID,
				message.OpensTracked,
				message.ClicksTracked,
				message.ContactID,
			).
			WillReturnError(errors.New("execution error"))

		err := repo.Create(ctx, workspaceID, testSecretKey, message)
		require.Error(t, err)
		require.Contains(t, err.Error(), "failed to create message history")
	})

	// The unique index on external_id refusing the row is the outcome a concurrent send with
	// the same key gets: the service answers with the message that holds it.
	t.Run("external_id held by another message", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), workspaceID).Return(db, nil)
		mock.ExpectExec(`INSERT INTO message_history`).
			WillReturnError(&pq.Error{Code: "23505", Constraint: "idx_message_history_external_id"})

		err := repo.Create(ctx, workspaceID, testSecretKey, message)
		var taken *domain.ErrExternalIDTaken
		require.ErrorAs(t, err, &taken)
		assert.Equal(t, *message.ExternalID, taken.ExternalID)
	})

	// Any other unique violation, such as a reused id, is not a duplicate send.
	t.Run("conflict on the id stays an error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), workspaceID).Return(db, nil)
		mock.ExpectExec(`INSERT INTO message_history`).
			WillReturnError(&pq.Error{Code: "23505", Constraint: "message_history_pkey"})

		err := repo.Create(ctx, workspaceID, testSecretKey, message)
		require.Error(t, err)
		var taken *domain.ErrExternalIDTaken
		assert.False(t, errors.As(err, &taken))
		assert.Contains(t, err.Error(), "failed to create message history")
	})

	// An empty external_id is no key: it is stored as NULL, which the unique index leaves out,
	// so two sends with "" both write their message.
	t.Run("an empty external_id is stored as NULL", func(t *testing.T) {
		empty := createSampleMessageHistory()
		empty.ExternalID = new(string)
		args := []driver.Value{empty.ID, nil}
		for i := 0; i < 26; i++ {
			args = append(args, sqlmock.AnyArg())
		}
		mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), workspaceID).Return(db, nil)
		mock.ExpectExec(`INSERT INTO message_history`).WithArgs(args...).WillReturnResult(sqlmock.NewResult(0, 1))

		require.NoError(t, repo.Create(ctx, workspaceID, testSecretKey, empty))
		require.NotNil(t, empty.ExternalID, "the caller's message is left as it was")
	})
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestMessageHistoryRepository_GetByExternalID(t *testing.T) {
	mockWorkspaceRepo, repo, mock, db, cleanup := setupMessageHistoryTest(t)
	defer cleanup()

	ctx := context.Background()
	workspaceID := "workspace-123"
	externalID := "ext-123"
	message := createSampleMessageHistory()

	// Convert the MessageData to JSON for proper DB response mocking
	messageDataJSON, _ := json.Marshal(message.MessageData)

	t.Run("successful retrieval", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		rows := sqlmock.NewRows([]string{
			"id", "external_id", "contact_email", "broadcast_id", "automation_id", "transactional_notification_id", "list_id", "template_id", "template_version",
			"channel", "status_info", "message_data", "channel_options", "attachments", "sent_at", "delivered_at",
			"failed_at", "opened_at", "clicked_at", "bounced_at", "complained_at",
			"unsubscribed_at", "created_at", "updated_at", "opens_tracked", "clicks_tracked", "contact_id",
		}).AddRow(
			message.ID,
			message.ExternalID,
			message.ContactEmail,
			message.BroadcastID,
			message.AutomationID,
			nil, // transactional_notification_id
			nil, // list_id (empty array)
			message.TemplateID,
			message.TemplateVersion,
			message.Channel,
			message.StatusInfo,
			messageDataJSON, // Use the actual JSON bytes
			nil,             // channel_options (null)
			[]byte("[]"),    // attachments (empty array)
			message.SentAt,
			message.DeliveredAt,
			message.FailedAt,
			message.OpenedAt,
			message.ClickedAt,
			message.BouncedAt,
			message.ComplainedAt,
			message.UnsubscribedAt,
			message.CreatedAt,
			message.UpdatedAt, nil, nil,
			nil, // contact_id
		)

		mock.ExpectQuery(`SELECT .* FROM message_history WHERE external_id = \$1`).
			WithArgs(externalID).
			WillReturnRows(rows)

		result, err := repo.GetByExternalID(ctx, workspaceID, testSecretKey, externalID)
		require.NoError(t, err)
		require.NotNil(t, result)
		assert.Equal(t, message.ID, result.ID)
		assert.Equal(t, message.ContactEmail, result.ContactEmail)
		assert.Equal(t, *message.ExternalID, *result.ExternalID)
	})

	t.Run("not found", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		mock.ExpectQuery(`SELECT .* FROM message_history WHERE external_id = \$1`).
			WithArgs(externalID).
			WillReturnError(sql.ErrNoRows)

		result, err := repo.GetByExternalID(ctx, workspaceID, testSecretKey, externalID)
		require.Error(t, err)
		require.Nil(t, result)
		require.ErrorIs(t, err, domain.ErrMessageHistoryNotFound)
		require.Contains(t, err.Error(), "ext-123")
	})

	t.Run("workspace connection error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(nil, errors.New("connection error"))

		result, err := repo.GetByExternalID(ctx, workspaceID, testSecretKey, externalID)
		require.Error(t, err)
		require.Nil(t, result)
		require.Contains(t, err.Error(), "failed to get workspace connection")
	})

	t.Run("scan error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		rows := sqlmock.NewRows([]string{
			"id", "external_id", "contact_email", "broadcast_id", "automation_id", "transactional_notification_id", "list_id", "template_id", "template_version",
		}).AddRow(
			message.ID,
			message.ExternalID,
			message.ContactEmail,
			message.BroadcastID,
			message.AutomationID,
			nil, // transactional_notification_id
			nil, // list_id (empty array)
			message.TemplateID,
			message.TemplateVersion,
		) // Incomplete row to cause scan error

		mock.ExpectQuery(`SELECT .* FROM message_history WHERE external_id = \$1`).
			WithArgs(externalID).
			WillReturnRows(rows)

		result, err := repo.GetByExternalID(ctx, workspaceID, testSecretKey, externalID)
		require.Error(t, err)
		require.Nil(t, result)
		require.Contains(t, err.Error(), "failed to get message history by external_id")
		assert.NotErrorIs(t, err, domain.ErrMessageHistoryNotFound, "a failed read is not a missing message")
	})
}

var clickedLinksUpsertSQL = regexp.QuoteMeta(`
	UPDATE message_history
	SET
	    clicked_at = COALESCE(clicked_at, $1),
	    updated_at = NOW(),
	    clicked_links = CASE
	        -- known URL: bump count, refresh last_at
	        WHEN (CASE WHEN jsonb_typeof(clicked_links) = 'object' THEN clicked_links ELSE '{}'::jsonb END) ? $3 THEN
	            (CASE WHEN $4::boolean THEN
	                jsonb_set(
	                    jsonb_set(
	                        jsonb_set(clicked_links, ARRAY[$3, 'count'],
	                            to_jsonb(COALESCE((clicked_links #>> ARRAY[$3, 'count'])::int, 0) + 1)),
	                        ARRAY[$3, 'last_at'], to_jsonb($1::timestamptz)),
	                    ARRAY[$3, 'verified'], 'true'::jsonb)
	            ELSE
	                jsonb_set(
	                    jsonb_set(clicked_links, ARRAY[$3, 'count'],
	                        to_jsonb(COALESCE((clicked_links #>> ARRAY[$3, 'count'])::int, 0) + 1)),
	                    ARRAY[$3, 'last_at'], to_jsonb($1::timestamptz))
	            END)
	        -- new URL under the per-message cap (also self-heals malformed non-object values)
	        WHEN (SELECT COUNT(*) FROM jsonb_object_keys(CASE WHEN jsonb_typeof(clicked_links) = 'object' THEN clicked_links ELSE '{}'::jsonb END)) < 50 THEN
	            (CASE WHEN jsonb_typeof(clicked_links) = 'object' THEN clicked_links ELSE '{}'::jsonb END) || jsonb_build_object($3,
	                jsonb_build_object('count', 1,
	                    'first_at', to_jsonb($1::timestamptz),
	                    'last_at',  to_jsonb($1::timestamptz),
	                    'verified', $4::boolean))
	        -- at cap: leave map unchanged (bounds tuple width; repeat clicks rewrite ~1.4KB rows)
	        ELSE clicked_links
	    END
	WHERE id = $2
`)

func TestMessageHistoryRepository_SetClicked(t *testing.T) {
	mockWorkspaceRepo, repo, mock, db, cleanup := setupMessageHistoryTest(t)
	defer cleanup()

	ctx := context.Background()
	workspaceID := "workspace-123"
	messageID := "msg-123"
	clickedURL := "https://example.com/product?utm_source=news"
	// Use a fixed timestamp to avoid timing issues in CI
	timestamp := time.Date(2023, 1, 1, 12, 0, 0, 0, time.UTC)

	t.Run("successful click update without URL keeps legacy statement", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		// Expect the clicked_at update query
		mock.ExpectExec(`UPDATE message_history SET clicked_at = \$1, updated_at = NOW\(\) WHERE id = \$2 AND clicked_at IS NULL`).
			WithArgs(timestamp, messageID).
			WillReturnResult(sqlmock.NewResult(1, 1))

		// Expect the opened_at update query
		mock.ExpectExec(`UPDATE message_history SET opened_at = \$1, updated_at = NOW\(\) WHERE id = \$2 AND opened_at IS NULL`).
			WithArgs(timestamp, messageID).
			WillReturnResult(sqlmock.NewResult(1, 1))

		err := repo.SetClicked(ctx, workspaceID, messageID, timestamp, "", false)
		require.NoError(t, err)
	})

	t.Run("successful click update with URL upserts clicked_links", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		// Expect the clicked_at + clicked_links upsert query
		mock.ExpectExec(clickedLinksUpsertSQL).
			WithArgs(timestamp, messageID, clickedURL, true).
			WillReturnResult(sqlmock.NewResult(1, 1))

		// Expect the opened_at update query (must stay a separate statement)
		mock.ExpectExec(`UPDATE message_history SET opened_at = \$1, updated_at = NOW\(\) WHERE id = \$2 AND opened_at IS NULL`).
			WithArgs(timestamp, messageID).
			WillReturnResult(sqlmock.NewResult(1, 1))

		err := repo.SetClicked(ctx, workspaceID, messageID, timestamp, clickedURL, true)
		require.NoError(t, err)
	})

	t.Run("workspace connection error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(nil, errors.New("connection error"))

		err := repo.SetClicked(ctx, workspaceID, messageID, timestamp, "", false)
		require.Error(t, err)
		require.Contains(t, err.Error(), "failed to get workspace connection")
	})

	t.Run("clicked update error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		// First query fails
		mock.ExpectExec(`UPDATE message_history SET clicked_at = \$1, updated_at = NOW\(\) WHERE id = \$2 AND clicked_at IS NULL`).
			WithArgs(timestamp, messageID).
			WillReturnError(errors.New("execution error"))

		err := repo.SetClicked(ctx, workspaceID, messageID, timestamp, "", false)
		require.Error(t, err)
		require.Contains(t, err.Error(), "failed to set clicked")
	})

	t.Run("clicked update error with URL", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		// First query fails
		mock.ExpectExec(clickedLinksUpsertSQL).
			WithArgs(timestamp, messageID, clickedURL, true).
			WillReturnError(errors.New("execution error"))

		err := repo.SetClicked(ctx, workspaceID, messageID, timestamp, clickedURL, true)
		require.Error(t, err)
		require.Contains(t, err.Error(), "failed to set clicked")
	})

	t.Run("opened update error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		// First query succeeds
		mock.ExpectExec(`UPDATE message_history SET clicked_at = \$1, updated_at = NOW\(\) WHERE id = \$2 AND clicked_at IS NULL`).
			WithArgs(timestamp, messageID).
			WillReturnResult(sqlmock.NewResult(1, 1))

		// Second query fails
		mock.ExpectExec(`UPDATE message_history SET opened_at = \$1, updated_at = NOW\(\) WHERE id = \$2 AND opened_at IS NULL`).
			WithArgs(timestamp, messageID).
			WillReturnError(errors.New("execution error"))

		err := repo.SetClicked(ctx, workspaceID, messageID, timestamp, "", false)
		require.Error(t, err)
		require.Contains(t, err.Error(), "failed to set opened")
	})
}

// An unverified click still counts and keeps its URL for the per-link statistics; only the
// verified flag, which the timeline trigger writes email.link_clicked from, is withheld.
func TestMessageHistoryRepository_SetClicked_PassesTheVerifiedFlag(t *testing.T) {
	mockWorkspaceRepo, repo, mock, db, cleanup := setupMessageHistoryTest(t)
	defer cleanup()

	timestamp := time.Date(2023, 1, 1, 12, 0, 0, 0, time.UTC)
	mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace-123").Return(db, nil)
	mock.ExpectExec(clickedLinksUpsertSQL).
		WithArgs(timestamp, "msg-123", "https://example.com/a", false).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectExec(`UPDATE message_history SET opened_at = \$1`).
		WithArgs(timestamp, "msg-123").
		WillReturnResult(sqlmock.NewResult(1, 1))

	require.NoError(t, repo.SetClicked(context.Background(), "workspace-123", "msg-123", timestamp, "https://example.com/a", false))
	require.NoError(t, mock.ExpectationsWereMet())
}

// A message whose contact was erased records no open and no click: the redaction cleared its
// clicked_links, and a later click would put the URL back under DELETED_EMAIL, write timeline
// entries nothing purges and start automations for that placeholder address.
func TestMessageHistoryRepository_RecordableConditionsSkipErasedContacts(t *testing.T) {
	for name, condition := range map[string]string{"opens": opensRecordableCondition, "clicks": clicksRecordableCondition} {
		assert.Contains(t, condition, "message_history.contact_email <> '"+redactedContactEmail+"'", name)
	}
}

func TestMessageHistoryRepository_GetBroadcastLinkStats(t *testing.T) {
	mockWorkspaceRepo, repo, mock, db, cleanup := setupMessageHistoryTest(t)
	defer cleanup()

	ctx := context.Background()
	workspaceID := "workspace-123"
	broadcastID := "broadcast-123"

	expectedQuery := regexp.QuoteMeta(`
		SELECT e.key AS url,
		       COALESCE(SUM((e.value->>'count')::int), 0) AS total_clicks,
		       COUNT(*) AS unique_clicks
		FROM message_history
		CROSS JOIN LATERAL jsonb_each(clicked_links) AS e(key, value)
		WHERE broadcast_id = $1
		  AND ($2 = '' OR template_id = $2)
		  AND jsonb_typeof(clicked_links) = 'object'
		  AND jsonb_typeof(e.value) = 'object'
		GROUP BY e.key
		ORDER BY unique_clicks DESC, total_clicks DESC, e.key
		LIMIT 200
	`)

	t.Run("successful link stats retrieval ordered by unique clicks", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		rows := sqlmock.NewRows([]string{"url", "total_clicks", "unique_clicks"}).
			AddRow("https://example.com/a", int64(5), int64(3)).
			AddRow("https://example.com/b", int64(2), int64(2))

		mock.ExpectQuery(expectedQuery).
			WithArgs(broadcastID, "").
			WillReturnRows(rows)

		stats, err := repo.GetBroadcastLinkStats(ctx, workspaceID, broadcastID, "")
		require.NoError(t, err)
		require.Len(t, stats, 2)
		assert.Equal(t, domain.LinkClickStats{URL: "https://example.com/a", TotalClicks: 5, UniqueClicks: 3}, stats[0])
		assert.Equal(t, domain.LinkClickStats{URL: "https://example.com/b", TotalClicks: 2, UniqueClicks: 2}, stats[1])
	})

	t.Run("scopes to a single variation when templateID is provided", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		rows := sqlmock.NewRows([]string{"url", "total_clicks", "unique_clicks"}).
			AddRow("https://example.com/a", int64(4), int64(2))

		mock.ExpectQuery(expectedQuery).
			WithArgs(broadcastID, "tpl-1").
			WillReturnRows(rows)

		stats, err := repo.GetBroadcastLinkStats(ctx, workspaceID, broadcastID, "tpl-1")
		require.NoError(t, err)
		require.Len(t, stats, 1)
		assert.Equal(t, domain.LinkClickStats{URL: "https://example.com/a", TotalClicks: 4, UniqueClicks: 2}, stats[0])
	})

	t.Run("no clicked links returns empty slice", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		mock.ExpectQuery(expectedQuery).
			WithArgs(broadcastID, "").
			WillReturnRows(sqlmock.NewRows([]string{"url", "total_clicks", "unique_clicks"}))

		stats, err := repo.GetBroadcastLinkStats(ctx, workspaceID, broadcastID, "")
		require.NoError(t, err)
		require.NotNil(t, stats)
		require.Empty(t, stats)
	})

	t.Run("workspace connection error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(nil, errors.New("connection error"))

		stats, err := repo.GetBroadcastLinkStats(ctx, workspaceID, broadcastID, "")
		require.Error(t, err)
		require.Nil(t, stats)
		require.Contains(t, err.Error(), "failed to get workspace connection")
	})

	t.Run("query error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		mock.ExpectQuery(expectedQuery).
			WithArgs(broadcastID, "").
			WillReturnError(errors.New("query error"))

		stats, err := repo.GetBroadcastLinkStats(ctx, workspaceID, broadcastID, "")
		require.Error(t, err)
		require.Nil(t, stats)
		require.Contains(t, err.Error(), "failed to get broadcast link stats")
	})

	t.Run("scan error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		rows := sqlmock.NewRows([]string{"url", "total_clicks", "unique_clicks"}).
			AddRow("https://example.com/a", "not-a-number", int64(1))

		mock.ExpectQuery(expectedQuery).
			WithArgs(broadcastID, "").
			WillReturnRows(rows)

		stats, err := repo.GetBroadcastLinkStats(ctx, workspaceID, broadcastID, "")
		require.Error(t, err)
		require.Nil(t, stats)
		require.Contains(t, err.Error(), "failed to scan broadcast link stats")
	})
}

func TestMessageHistoryRepository_SetOpened(t *testing.T) {
	mockWorkspaceRepo, repo, mock, db, cleanup := setupMessageHistoryTest(t)
	defer cleanup()

	ctx := context.Background()
	workspaceID := "workspace-123"
	messageID := "msg-123"
	// Use a fixed timestamp to avoid timing issues in CI
	timestamp := time.Date(2023, 1, 1, 12, 0, 0, 0, time.UTC)

	t.Run("successful open update", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		// Expect the opened_at update query
		mock.ExpectExec(`UPDATE message_history SET opened_at = \$1, updated_at = NOW\(\) WHERE id = \$2 AND opened_at IS NULL`).
			WithArgs(timestamp, messageID).
			WillReturnResult(sqlmock.NewResult(1, 1))

		err := repo.SetOpened(ctx, workspaceID, messageID, timestamp)
		require.NoError(t, err)
	})

	t.Run("workspace connection error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(nil, errors.New("connection error"))

		err := repo.SetOpened(ctx, workspaceID, messageID, timestamp)
		require.Error(t, err)
		require.Contains(t, err.Error(), "failed to get workspace connection")
	})

	t.Run("opened update error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		// Query fails
		mock.ExpectExec(`UPDATE message_history SET opened_at = \$1, updated_at = NOW\(\) WHERE id = \$2 AND opened_at IS NULL`).
			WithArgs(timestamp, messageID).
			WillReturnError(errors.New("execution error"))

		err := repo.SetOpened(ctx, workspaceID, messageID, timestamp)
		require.Error(t, err)
		require.Contains(t, err.Error(), "failed to set opened")
	})
}

func TestMessageHistoryRepository_GetBroadcastStats(t *testing.T) {
	mockWorkspaceRepo, repo, mock, db, cleanup := setupMessageHistoryTest(t)
	defer cleanup()

	ctx := context.Background()
	workspaceID := "workspace-123"
	broadcastID := "broadcast-123"

	t.Run("successful retrieval", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		rows := sqlmock.NewRows([]string{
			"total_sent", "total_delivered", "total_failed", "total_opened",
			"total_clicked", "total_bounced", "total_complained", "total_unsubscribed", "total_opens_tracked", "total_clicks_tracked",
		}).AddRow(10, 8, 2, 5, 3, 1, 0, 1, nil, nil)

		mock.ExpectQuery(`SELECT .* FROM message_history WHERE broadcast_id = \$1`).
			WithArgs(broadcastID).
			WillReturnRows(rows)

		stats, err := repo.GetBroadcastStats(ctx, workspaceID, broadcastID)

		require.NoError(t, err)
		require.NotNil(t, stats)
		assert.Equal(t, 10, stats.TotalSent)
		assert.Equal(t, 8, stats.TotalDelivered)
		assert.Equal(t, 2, stats.TotalFailed)
		assert.Equal(t, 5, stats.TotalOpened)
		assert.Equal(t, 3, stats.TotalClicked)
		assert.Equal(t, 1, stats.TotalBounced)
		assert.Equal(t, 0, stats.TotalComplained)
		assert.Equal(t, 1, stats.TotalUnsubscribed)
	})

	t.Run("workspace connection error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(nil, errors.New("connection error"))

		stats, err := repo.GetBroadcastStats(ctx, workspaceID, broadcastID)
		require.Error(t, err)
		require.Nil(t, stats)
		require.Contains(t, err.Error(), "failed to get workspace connection")
	})

	t.Run("sql error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		mock.ExpectQuery(`SELECT .* FROM message_history WHERE broadcast_id = \$1`).
			WithArgs(broadcastID).
			WillReturnError(errors.New("sql error"))

		stats, err := repo.GetBroadcastStats(ctx, workspaceID, broadcastID)
		require.Error(t, err)
		require.Nil(t, stats)
		require.Contains(t, err.Error(), "failed to get broadcast stats")
	})

	t.Run("no rows", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		mock.ExpectQuery(`SELECT .* FROM message_history WHERE broadcast_id = \$1`).
			WithArgs(broadcastID).
			WillReturnError(sql.ErrNoRows)

		stats, err := repo.GetBroadcastStats(ctx, workspaceID, broadcastID)
		require.NoError(t, err)
		require.NotNil(t, stats)
		assert.Equal(t, 0, stats.TotalSent)
		assert.Equal(t, 0, stats.TotalDelivered)
		assert.Equal(t, 0, stats.TotalFailed)
		assert.Equal(t, 0, stats.TotalOpened)
		assert.Equal(t, 0, stats.TotalClicked)
		assert.Equal(t, 0, stats.TotalBounced)
		assert.Equal(t, 0, stats.TotalComplained)
		assert.Equal(t, 0, stats.TotalUnsubscribed)
	})

	t.Run("null values", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		// Create mock rows with some NULL values
		rows := sqlmock.NewRows([]string{
			"total_sent", "total_delivered", "total_failed", "total_opened",
			"total_clicked", "total_bounced", "total_complained", "total_unsubscribed", "total_opens_tracked", "total_clicks_tracked",
		}).AddRow(10, nil, 2, nil, 3, nil, nil, 1, nil, nil)

		mock.ExpectQuery(`SELECT .* FROM message_history WHERE broadcast_id = \$1`).
			WithArgs(broadcastID).
			WillReturnRows(rows)

		stats, err := repo.GetBroadcastStats(ctx, workspaceID, broadcastID)
		require.NoError(t, err)
		require.NotNil(t, stats)
		assert.Equal(t, 10, stats.TotalSent)
		assert.Equal(t, 0, stats.TotalDelivered) // Should be 0 for NULL
		assert.Equal(t, 2, stats.TotalFailed)
		assert.Equal(t, 0, stats.TotalOpened) // Should be 0 for NULL
		assert.Equal(t, 3, stats.TotalClicked)
		assert.Equal(t, 0, stats.TotalBounced)    // Should be 0 for NULL
		assert.Equal(t, 0, stats.TotalComplained) // Should be 0 for NULL
		assert.Equal(t, 1, stats.TotalUnsubscribed)
	})
}

func TestMessageHistoryRepository_GetBroadcastVariationStats(t *testing.T) {
	mockWorkspaceRepo, repo, mock, db, cleanup := setupMessageHistoryTest(t)
	defer cleanup()

	ctx := context.Background()
	workspaceID := "workspace-123"
	broadcastID := "broadcast-123"
	templateID := "template-123"

	t.Run("successful retrieval", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		rows := sqlmock.NewRows([]string{
			"total_sent", "total_delivered", "total_failed", "total_opened",
			"total_clicked", "total_bounced", "total_complained", "total_unsubscribed", "total_opens_tracked", "total_clicks_tracked",
		}).AddRow(10, 8, 2, 5, 3, 1, 0, 1, nil, nil)

		mock.ExpectQuery(`SELECT .* FROM message_history WHERE broadcast_id = \$1 AND template_id = \$2`).
			WithArgs(broadcastID, templateID).
			WillReturnRows(rows)

		stats, err := repo.GetBroadcastVariationStats(ctx, workspaceID, broadcastID, templateID)

		require.NoError(t, err)
		require.NotNil(t, stats)
		assert.Equal(t, 10, stats.TotalSent)
		assert.Equal(t, 8, stats.TotalDelivered)
		assert.Equal(t, 2, stats.TotalFailed)
		assert.Equal(t, 5, stats.TotalOpened)
		assert.Equal(t, 3, stats.TotalClicked)
		assert.Equal(t, 1, stats.TotalBounced)
		assert.Equal(t, 0, stats.TotalComplained)
		assert.Equal(t, 1, stats.TotalUnsubscribed)
	})

	t.Run("workspace connection error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(nil, errors.New("connection error"))

		stats, err := repo.GetBroadcastVariationStats(ctx, workspaceID, broadcastID, templateID)
		require.Error(t, err)
		require.Nil(t, stats)
		require.Contains(t, err.Error(), "failed to get workspace connection")
	})

	t.Run("sql error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		mock.ExpectQuery(`SELECT .* FROM message_history WHERE broadcast_id = \$1 AND template_id = \$2`).
			WithArgs(broadcastID, templateID).
			WillReturnError(errors.New("sql error"))

		stats, err := repo.GetBroadcastVariationStats(ctx, workspaceID, broadcastID, templateID)
		require.Error(t, err)
		require.Nil(t, stats)
		require.Contains(t, err.Error(), "failed to get broadcast variation stats")
	})

	t.Run("no rows", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		mock.ExpectQuery(`SELECT .* FROM message_history WHERE broadcast_id = \$1 AND template_id = \$2`).
			WithArgs(broadcastID, templateID).
			WillReturnError(sql.ErrNoRows)

		stats, err := repo.GetBroadcastVariationStats(ctx, workspaceID, broadcastID, templateID)
		require.NoError(t, err)
		require.NotNil(t, stats)
		assert.Equal(t, 0, stats.TotalSent)
		assert.Equal(t, 0, stats.TotalDelivered)
		assert.Equal(t, 0, stats.TotalFailed)
		assert.Equal(t, 0, stats.TotalOpened)
		assert.Equal(t, 0, stats.TotalClicked)
		assert.Equal(t, 0, stats.TotalBounced)
		assert.Equal(t, 0, stats.TotalComplained)
		assert.Equal(t, 0, stats.TotalUnsubscribed)
	})

	t.Run("null values", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		// Create mock rows with some NULL values
		rows := sqlmock.NewRows([]string{
			"total_sent", "total_delivered", "total_failed", "total_opened",
			"total_clicked", "total_bounced", "total_complained", "total_unsubscribed", "total_opens_tracked", "total_clicks_tracked",
		}).AddRow(10, nil, 2, nil, 3, nil, nil, 1, nil, nil)

		mock.ExpectQuery(`SELECT .* FROM message_history WHERE broadcast_id = \$1 AND template_id = \$2`).
			WithArgs(broadcastID, templateID).
			WillReturnRows(rows)

		stats, err := repo.GetBroadcastVariationStats(ctx, workspaceID, broadcastID, templateID)
		require.NoError(t, err)
		require.NotNil(t, stats)
		assert.Equal(t, 10, stats.TotalSent)
		assert.Equal(t, 0, stats.TotalDelivered) // Should be 0 for NULL
		assert.Equal(t, 2, stats.TotalFailed)
		assert.Equal(t, 0, stats.TotalOpened) // Should be 0 for NULL
		assert.Equal(t, 3, stats.TotalClicked)
		assert.Equal(t, 0, stats.TotalBounced)    // Should be 0 for NULL
		assert.Equal(t, 0, stats.TotalComplained) // Should be 0 for NULL
		assert.Equal(t, 1, stats.TotalUnsubscribed)
	})
}

func TestMessageHistoryRepository_SetStatusesIfNotSet(t *testing.T) {
	mockWorkspaceRepo, repo, mock, db, cleanup := setupMessageHistoryTest(t)
	defer cleanup()

	ctx := context.Background()
	workspaceID := "workspace-123"
	// Use a fixed timestamp to avoid timing issues in CI
	now := time.Date(2023, 1, 1, 12, 0, 0, 0, time.UTC)

	// Create a batch of status updates
	updates := []domain.MessageEventUpdate{
		{
			ID:        "msg-123",
			Event:     domain.MessageEventDelivered,
			Timestamp: now,
		},
		{
			ID:        "msg-456",
			Event:     domain.MessageEventDelivered,
			Timestamp: now,
		},
		{
			ID:        "msg-789",
			Event:     domain.MessageEventBounced,
			Timestamp: now,
		},
	}

	t.Run("successful batch update - delivered status only", func(t *testing.T) {
		// Test with only delivered status updates to avoid order dependency
		deliveredUpdates := []domain.MessageEventUpdate{
			{
				ID:        "msg-123",
				Event:     domain.MessageEventDelivered,
				Timestamp: now,
			},
			{
				ID:        "msg-456",
				Event:     domain.MessageEventDelivered,
				Timestamp: now,
			},
		}

		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		// Expect batch query for delivered status updates (2 messages)
		mock.ExpectExec(`UPDATE message_history SET delivered_at = updates\.timestamp, status_info = COALESCE\(LEFT\(updates\.status_info, 255\), message_history\.status_info\), updated_at = \$1::TIMESTAMP WITH TIME ZONE FROM \(VALUES \(\$2, \$3::TIMESTAMP WITH TIME ZONE, \$4\), \(\$5, \$6::TIMESTAMP WITH TIME ZONE, \$7\)\) AS updates\(id, timestamp, status_info\) WHERE message_history\.id = updates\.id AND delivered_at IS NULL`).
			WithArgs(
				sqlmock.AnyArg(), // updated_at timestamp
				"msg-123",
				now,
				nil, // status_info for msg-123
				"msg-456",
				now,
				nil, // status_info for msg-456
			).
			WillReturnResult(sqlmock.NewResult(0, 2))

		err := repo.SetStatusesIfNotSet(ctx, workspaceID, deliveredUpdates)
		require.NoError(t, err)
	})

	t.Run("successful batch update - bounced status only", func(t *testing.T) {
		// Test with only bounced status updates to avoid order dependency
		bouncedUpdates := []domain.MessageEventUpdate{
			{
				ID:        "msg-789",
				Event:     domain.MessageEventBounced,
				Timestamp: now,
			},
		}

		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		// Expect batch query for bounced status updates (1 message)
		mock.ExpectExec(`UPDATE message_history SET bounced_at = updates\.timestamp, status_info = COALESCE\(LEFT\(updates\.status_info, 255\), message_history\.status_info\), updated_at = \$1::TIMESTAMP WITH TIME ZONE FROM \(VALUES \(\$2, \$3::TIMESTAMP WITH TIME ZONE, \$4\)\) AS updates\(id, timestamp, status_info\) WHERE message_history\.id = updates\.id AND bounced_at IS NULL`).
			WithArgs(
				sqlmock.AnyArg(), // updated_at timestamp
				"msg-789",
				now,
				nil, // status_info for msg-789
			).
			WillReturnResult(sqlmock.NewResult(0, 1))

		err := repo.SetStatusesIfNotSet(ctx, workspaceID, bouncedUpdates)
		require.NoError(t, err)
	})

	t.Run("successful batch update - single status", func(t *testing.T) {
		// Only one status type
		singleStatusUpdates := []domain.MessageEventUpdate{
			{
				ID:        "msg-123",
				Event:     domain.MessageEventOpened,
				Timestamp: now,
			},
			{
				ID:        "msg-456",
				Event:     domain.MessageEventOpened,
				Timestamp: now.Add(1 * time.Second),
			},
		}

		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		// Expect single batch query for opened status updates (2 messages)
		mock.ExpectExec(`UPDATE message_history SET opened_at = updates\.timestamp, status_info = COALESCE\(LEFT\(updates\.status_info, 255\), message_history\.status_info\), updated_at = \$1::TIMESTAMP WITH TIME ZONE FROM \(VALUES \(\$2, \$3::TIMESTAMP WITH TIME ZONE, \$4\), \(\$5, \$6::TIMESTAMP WITH TIME ZONE, \$7\)\) AS updates\(id, timestamp, status_info\) WHERE message_history\.id = updates\.id AND opened_at IS NULL`).
			WithArgs(
				sqlmock.AnyArg(), // updated_at timestamp
				"msg-123",
				now,
				nil, // status_info for msg-123
				"msg-456",
				now.Add(1*time.Second),
				nil, // status_info for msg-456
			).
			WillReturnResult(sqlmock.NewResult(0, 2))

		err := repo.SetStatusesIfNotSet(ctx, workspaceID, singleStatusUpdates)
		require.NoError(t, err)
	})

	t.Run("empty updates", func(t *testing.T) {
		// No database calls should be made when the updates slice is empty
		err := repo.SetStatusesIfNotSet(ctx, workspaceID, []domain.MessageEventUpdate{})
		require.NoError(t, err)
	})

	t.Run("workspace connection error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(nil, errors.New("connection error"))

		err := repo.SetStatusesIfNotSet(ctx, workspaceID, updates)
		require.Error(t, err)
		require.Contains(t, err.Error(), "failed to get workspace connection")
	})

	t.Run("invalid status", func(t *testing.T) {
		invalidUpdates := []domain.MessageEventUpdate{
			{
				ID:        "msg-123",
				Event:     domain.MessageEvent("invalid"),
				Timestamp: now,
			},
		}

		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		err := repo.SetStatusesIfNotSet(ctx, workspaceID, invalidUpdates)
		require.Error(t, err)
		require.Contains(t, err.Error(), "invalid status")
	})

	t.Run("database execution error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		mock.ExpectExec(`UPDATE message_history SET delivered_at = updates\.timestamp, status_info = COALESCE\(LEFT\(updates\.status_info, 255\), message_history\.status_info\), updated_at = \$1::TIMESTAMP WITH TIME ZONE FROM \(VALUES \(\$2, \$3::TIMESTAMP WITH TIME ZONE, \$4\), \(\$5, \$6::TIMESTAMP WITH TIME ZONE, \$7\)\) AS updates\(id, timestamp, status_info\) WHERE message_history\.id = updates\.id AND delivered_at IS NULL`).
			WithArgs(
				sqlmock.AnyArg(),
				"msg-123",
				now,
				nil, // status_info for msg-123
				"msg-456",
				now,
				nil, // status_info for msg-456
			).
			WillReturnError(errors.New("database error"))

		// Only include the delivered status updates to trigger the first query error
		deliveredUpdates := []domain.MessageEventUpdate{
			{
				ID:        "msg-123",
				Event:     domain.MessageEventDelivered,
				Timestamp: now,
			},
			{
				ID:        "msg-456",
				Event:     domain.MessageEventDelivered,
				Timestamp: now,
			},
		}

		err := repo.SetStatusesIfNotSet(ctx, workspaceID, deliveredUpdates)
		require.Error(t, err)
		require.Contains(t, err.Error(), "failed to batch update message statuses for status")
	})

	t.Run("integration with single status method", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		// Expect the batch version to be called with a single update
		mock.ExpectExec(`UPDATE message_history SET delivered_at = updates\.timestamp, status_info = COALESCE\(LEFT\(updates\.status_info, 255\), message_history\.status_info\), updated_at = \$1::TIMESTAMP WITH TIME ZONE FROM \(VALUES \(\$2, \$3::TIMESTAMP WITH TIME ZONE, \$4\)\) AS updates\(id, timestamp, status_info\) WHERE message_history\.id = updates\.id AND delivered_at IS NULL`).
			WithArgs(
				sqlmock.AnyArg(),
				"msg-123",
				now,
				nil, // status_info for msg-123
			).
			WillReturnResult(sqlmock.NewResult(0, 1))

		// Call the single status method
		err := repo.SetStatusesIfNotSet(ctx, workspaceID, []domain.MessageEventUpdate{
			{
				ID:        "msg-123",
				Event:     domain.MessageEventDelivered,
				Timestamp: now,
			},
		})
		require.NoError(t, err)
	})

	t.Run("successful batch update with status_info", func(t *testing.T) {
		// Test updates with status_info provided - use only one event type to avoid order issues
		statusInfo1 := "Hard bounce: mailbox does not exist"

		updatesWithStatusInfo := []domain.MessageEventUpdate{
			{
				ID:         "msg-123",
				Event:      domain.MessageEventBounced,
				Timestamp:  now,
				StatusInfo: &statusInfo1,
			},
		}

		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		// Expect batch query for bounced status updates (1 message with status_info)
		mock.ExpectExec(`UPDATE message_history SET bounced_at = updates\.timestamp, status_info = COALESCE\(LEFT\(updates\.status_info, 255\), message_history\.status_info\), updated_at = \$1::TIMESTAMP WITH TIME ZONE FROM \(VALUES \(\$2, \$3::TIMESTAMP WITH TIME ZONE, \$4\)\) AS updates\(id, timestamp, status_info\) WHERE message_history\.id = updates\.id AND bounced_at IS NULL`).
			WithArgs(
				sqlmock.AnyArg(), // updated_at timestamp
				"msg-123",
				now,
				&statusInfo1, // status_info for msg-123
			).
			WillReturnResult(sqlmock.NewResult(0, 1))

		err := repo.SetStatusesIfNotSet(ctx, workspaceID, updatesWithStatusInfo)
		require.NoError(t, err)
	})

	// An erased contact's messages are kept with the address redacted. An unsubscribe
	// recorded on one after the erasure, such as a provider's report handled while it ran,
	// would send the message's email.unsubscribed events with the redacted address.
	t.Run("unsubscribed status adds the redacted-address guard to the update", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		mock.ExpectExec(`UPDATE message_history SET unsubscribed_at = updates\.timestamp, status_info = COALESCE\(LEFT\(updates\.status_info, 255\), message_history\.status_info\), updated_at = \$1::TIMESTAMP WITH TIME ZONE FROM \(VALUES \(\$2, \$3::TIMESTAMP WITH TIME ZONE, \$4\)\) AS updates\(id, timestamp, status_info\) WHERE message_history\.id = updates\.id AND unsubscribed_at IS NULL AND message_history\.contact_email <> \$5`).
			WithArgs(
				sqlmock.AnyArg(), // updated_at timestamp
				"msg-123",
				now,
				nil, // status_info for msg-123
				"DELETED_EMAIL",
			).
			WillReturnResult(sqlmock.NewResult(0, 1))

		err := repo.SetStatusesIfNotSet(ctx, workspaceID, []domain.MessageEventUpdate{
			{ID: "msg-123", Event: domain.MessageEventUnsubscribed, Timestamp: now},
		})
		require.NoError(t, err)
	})

	// Complaints are recorded on such messages as before, as are the other statuses above
	t.Run("complained status does not check the address", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		mock.ExpectExec(`UPDATE message_history SET complained_at = updates\.timestamp, status_info = COALESCE\(LEFT\(updates\.status_info, 255\), message_history\.status_info\), updated_at = \$1::TIMESTAMP WITH TIME ZONE FROM \(VALUES \(\$2, \$3::TIMESTAMP WITH TIME ZONE, \$4\)\) AS updates\(id, timestamp, status_info\) WHERE message_history\.id = updates\.id AND complained_at IS NULL`).
			WithArgs(
				sqlmock.AnyArg(), // updated_at timestamp
				"msg-123",
				now,
				nil, // status_info for msg-123
			).
			WillReturnResult(sqlmock.NewResult(0, 1))

		err := repo.SetStatusesIfNotSet(ctx, workspaceID, []domain.MessageEventUpdate{
			{ID: "msg-123", Event: domain.MessageEventComplained, Timestamp: now},
		})
		require.NoError(t, err)
	})
}

func TestMessageHistoryRepository_ListMessages(t *testing.T) {
	mockWorkspaceRepo, repo, mock, db, cleanup := setupMessageHistoryTest(t)
	defer cleanup()

	ctx := context.Background()
	workspaceID := "workspace-123"

	// Create sample messages for testing
	// Use a fixed timestamp to avoid timing issues in CI
	now := time.Date(2023, 1, 1, 12, 0, 0, 0, time.UTC)
	oneHourAgo := now.Add(-1 * time.Hour)
	twoHoursAgo := now.Add(-2 * time.Hour)

	message1 := &domain.MessageHistory{
		ID:              "msg-1",
		ContactEmail:    "user1@example.com",
		BroadcastID:     stringPtr("broadcast-1"),
		TemplateID:      "template-1",
		TemplateVersion: 1,
		Channel:         "email",
		StatusInfo:      nil,
		MessageData:     domain.MessageData{Data: map[string]interface{}{"subject": "Test 1"}},
		SentAt:          twoHoursAgo,
		DeliveredAt:     &oneHourAgo,
		CreatedAt:       twoHoursAgo,
		UpdatedAt:       twoHoursAgo,
	}

	message2 := &domain.MessageHistory{
		ID:              "msg-2",
		ContactEmail:    "user2@example.com",
		BroadcastID:     stringPtr("broadcast-2"),
		TemplateID:      "template-2",
		TemplateVersion: 1,
		Channel:         "sms",
		StatusInfo:      nil,
		MessageData:     domain.MessageData{Data: map[string]interface{}{"body": "Test SMS"}},
		SentAt:          oneHourAgo,
		DeliveredAt:     &now,
		OpenedAt:        &now,
		CreatedAt:       oneHourAgo,
		UpdatedAt:       oneHourAgo,
	}

	t.Run("successful listing with default parameters", func(t *testing.T) {
		params := domain.MessageListParams{
			Limit: 20,
		}

		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		// Convert MessageData to JSON for proper DB response mocking
		messageData1JSON, _ := json.Marshal(message1.MessageData)
		messageData2JSON, _ := json.Marshal(message2.MessageData)

		rows := sqlmock.NewRows([]string{
			"id", "external_id", "contact_email", "broadcast_id", "automation_id", "transactional_notification_id", "list_id", "template_id", "template_version",
			"channel", "status_info", "message_data", "channel_options", "attachments", "sent_at", "delivered_at",
			"failed_at", "opened_at", "clicked_at", "bounced_at", "complained_at",
			"unsubscribed_at", "created_at", "updated_at", "opens_tracked", "clicks_tracked", "contact_id",
		}).
			AddRow(
				message2.ID, message2.ExternalID, message2.ContactEmail, message2.BroadcastID, nil, nil, "{}", message2.TemplateID, message2.TemplateVersion,
				message2.Channel, message2.StatusInfo, messageData2JSON, nil, []byte("[]"), message2.SentAt, message2.DeliveredAt,
				message2.FailedAt, message2.OpenedAt, message2.ClickedAt, message2.BouncedAt, message2.ComplainedAt,
				message2.UnsubscribedAt, message2.CreatedAt, message2.UpdatedAt, nil, nil,
				nil, // contact_id
			).
			AddRow(
				message1.ID, message1.ExternalID, message1.ContactEmail, message1.BroadcastID, nil, nil, "{}", message1.TemplateID, message1.TemplateVersion,
				message1.Channel, message1.StatusInfo, messageData1JSON, nil, []byte("[]"), message1.SentAt, message1.DeliveredAt,
				message1.FailedAt, message1.OpenedAt, message1.ClickedAt, message1.BouncedAt, message1.ComplainedAt,
				message1.UnsubscribedAt, message1.CreatedAt, message1.UpdatedAt, nil, nil,
				nil, // contact_id
			)

		mock.ExpectQuery(`SELECT id, external_id, contact_email, broadcast_id, automation_id, transactional_notification_id, list_id, template_id, template_version, channel, status_info, message_data, channel_options, attachments, sent_at, delivered_at, failed_at, opened_at, clicked_at, bounced_at, complained_at, unsubscribed_at, created_at, updated_at, opens_tracked, clicks_tracked, contact_id FROM message_history ORDER BY created_at DESC, id DESC LIMIT 21`).
			WillReturnRows(rows)

		messages, nextCursor, err := repo.ListMessages(ctx, workspaceID, testSecretKey, params)
		require.NoError(t, err)
		require.Len(t, messages, 2)
		assert.Equal(t, "", nextCursor) // No next cursor since we have fewer than limit+1 results
		assert.Equal(t, "msg-2", messages[0].ID)
		assert.Equal(t, "msg-1", messages[1].ID)
	})

	t.Run("successful listing with channel filter", func(t *testing.T) {
		params := domain.MessageListParams{
			Limit:   10,
			Channel: "email",
		}

		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		messageData1JSON, _ := json.Marshal(message1.MessageData)

		rows := sqlmock.NewRows([]string{
			"id", "external_id", "contact_email", "broadcast_id", "automation_id", "transactional_notification_id", "list_id", "template_id", "template_version",
			"channel", "status_info", "message_data", "channel_options", "attachments", "sent_at", "delivered_at",
			"failed_at", "opened_at", "clicked_at", "bounced_at", "complained_at",
			"unsubscribed_at", "created_at", "updated_at", "opens_tracked", "clicks_tracked", "contact_id",
		}).
			AddRow(
				message1.ID, message1.ExternalID, message1.ContactEmail, message1.BroadcastID, nil, nil, "{}", message1.TemplateID, message1.TemplateVersion,
				message1.Channel, message1.StatusInfo, messageData1JSON, nil, []byte("[]"), message1.SentAt, message1.DeliveredAt,
				message1.FailedAt, message1.OpenedAt, message1.ClickedAt, message1.BouncedAt, message1.ComplainedAt,
				message1.UnsubscribedAt, message1.CreatedAt, message1.UpdatedAt, nil, nil,
				nil, // contact_id
			)

		mock.ExpectQuery(`SELECT id, external_id, contact_email, broadcast_id, automation_id, transactional_notification_id, list_id, template_id, template_version, channel, status_info, message_data, channel_options, attachments, sent_at, delivered_at, failed_at, opened_at, clicked_at, bounced_at, complained_at, unsubscribed_at, created_at, updated_at, opens_tracked, clicks_tracked, contact_id FROM message_history WHERE channel = \$1 ORDER BY created_at DESC, id DESC LIMIT 11`).
			WithArgs("email").
			WillReturnRows(rows)

		messages, nextCursor, err := repo.ListMessages(ctx, workspaceID, testSecretKey, params)
		require.NoError(t, err)
		require.Len(t, messages, 1)
		assert.Equal(t, "", nextCursor)
		assert.Equal(t, "email", messages[0].Channel)
	})

	t.Run("the contact id filters beside the address", func(t *testing.T) {
		const contactID = "0190d5a4-1c2b-4000-8000-0000000000a1"
		mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), workspaceID).Return(db, nil).Times(2)

		mock.ExpectQuery(`FROM message_history WHERE contact_id = \$1::uuid ORDER BY created_at DESC, id DESC LIMIT 11`).
			WithArgs(contactID).
			WillReturnRows(sqlmock.NewRows([]string{"id"}))
		messages, _, err := repo.ListMessages(ctx, workspaceID, testSecretKey, domain.MessageListParams{Limit: 10, ContactID: contactID})
		require.NoError(t, err)
		assert.Empty(t, messages)

		mock.ExpectQuery(`FROM message_history WHERE contact_email = \$1 AND contact_id = \$2::uuid ORDER BY created_at DESC, id DESC LIMIT 11`).
			WithArgs("old@example.com", contactID).
			WillReturnRows(sqlmock.NewRows([]string{"id"}))
		messages, _, err = repo.ListMessages(ctx, workspaceID, testSecretKey, domain.MessageListParams{Limit: 10, ContactID: contactID, ContactEmail: "old@example.com"})
		require.NoError(t, err)
		assert.Empty(t, messages)
	})

	t.Run("successful listing with contact email filter", func(t *testing.T) {
		params := domain.MessageListParams{
			Limit:        10,
			ContactEmail: "user1@example.com",
		}

		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		messageData1JSON, _ := json.Marshal(message1.MessageData)

		rows := sqlmock.NewRows([]string{
			"id", "external_id", "contact_email", "broadcast_id", "automation_id", "transactional_notification_id", "list_id", "template_id", "template_version",
			"channel", "status_info", "message_data", "channel_options", "attachments", "sent_at", "delivered_at",
			"failed_at", "opened_at", "clicked_at", "bounced_at", "complained_at",
			"unsubscribed_at", "created_at", "updated_at", "opens_tracked", "clicks_tracked", "contact_id",
		}).
			AddRow(
				message1.ID, message1.ExternalID, message1.ContactEmail, message1.BroadcastID, nil, nil, "{}", message1.TemplateID, message1.TemplateVersion,
				message1.Channel, message1.StatusInfo, messageData1JSON, nil, []byte("[]"), message1.SentAt, message1.DeliveredAt,
				message1.FailedAt, message1.OpenedAt, message1.ClickedAt, message1.BouncedAt, message1.ComplainedAt,
				message1.UnsubscribedAt, message1.CreatedAt, message1.UpdatedAt, nil, nil,
				nil, // contact_id
			)

		mock.ExpectQuery(`SELECT id, external_id, contact_email, broadcast_id, automation_id, transactional_notification_id, list_id, template_id, template_version, channel, status_info, message_data, channel_options, attachments, sent_at, delivered_at, failed_at, opened_at, clicked_at, bounced_at, complained_at, unsubscribed_at, created_at, updated_at, opens_tracked, clicks_tracked, contact_id FROM message_history WHERE contact_email = \$1 ORDER BY created_at DESC, id DESC LIMIT 11`).
			WithArgs("user1@example.com").
			WillReturnRows(rows)

		messages, nextCursor, err := repo.ListMessages(ctx, workspaceID, testSecretKey, params)
		require.NoError(t, err)
		require.Len(t, messages, 1)
		assert.Equal(t, "", nextCursor)
		assert.Equal(t, "user1@example.com", messages[0].ContactEmail)
	})

	t.Run("successful listing with broadcast ID filter", func(t *testing.T) {
		params := domain.MessageListParams{
			Limit:       10,
			BroadcastID: "broadcast-1",
		}

		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		messageData1JSON, _ := json.Marshal(message1.MessageData)

		rows := sqlmock.NewRows([]string{
			"id", "external_id", "contact_email", "broadcast_id", "automation_id", "transactional_notification_id", "list_id", "template_id", "template_version",
			"channel", "status_info", "message_data", "channel_options", "attachments", "sent_at", "delivered_at",
			"failed_at", "opened_at", "clicked_at", "bounced_at", "complained_at",
			"unsubscribed_at", "created_at", "updated_at", "opens_tracked", "clicks_tracked", "contact_id",
		}).
			AddRow(
				message1.ID, message1.ExternalID, message1.ContactEmail, message1.BroadcastID, nil, nil, "{}", message1.TemplateID, message1.TemplateVersion,
				message1.Channel, message1.StatusInfo, messageData1JSON, nil, []byte("[]"), message1.SentAt, message1.DeliveredAt,
				message1.FailedAt, message1.OpenedAt, message1.ClickedAt, message1.BouncedAt, message1.ComplainedAt,
				message1.UnsubscribedAt, message1.CreatedAt, message1.UpdatedAt, nil, nil,
				nil, // contact_id
			)

		mock.ExpectQuery(`SELECT id, external_id, contact_email, broadcast_id, automation_id, transactional_notification_id, list_id, template_id, template_version, channel, status_info, message_data, channel_options, attachments, sent_at, delivered_at, failed_at, opened_at, clicked_at, bounced_at, complained_at, unsubscribed_at, created_at, updated_at, opens_tracked, clicks_tracked, contact_id FROM message_history WHERE broadcast_id = \$1 ORDER BY created_at DESC, id DESC LIMIT 11`).
			WithArgs("broadcast-1").
			WillReturnRows(rows)

		messages, nextCursor, err := repo.ListMessages(ctx, workspaceID, testSecretKey, params)
		require.NoError(t, err)
		require.Len(t, messages, 1)
		assert.Equal(t, "", nextCursor)
		assert.Equal(t, "broadcast-1", *messages[0].BroadcastID)
	})

	t.Run("successful listing with template ID filter", func(t *testing.T) {
		params := domain.MessageListParams{
			Limit:      10,
			TemplateID: "template-1",
		}

		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		messageData1JSON, _ := json.Marshal(message1.MessageData)

		rows := sqlmock.NewRows([]string{
			"id", "external_id", "contact_email", "broadcast_id", "automation_id", "transactional_notification_id", "list_id", "template_id", "template_version",
			"channel", "status_info", "message_data", "channel_options", "attachments", "sent_at", "delivered_at",
			"failed_at", "opened_at", "clicked_at", "bounced_at", "complained_at",
			"unsubscribed_at", "created_at", "updated_at", "opens_tracked", "clicks_tracked", "contact_id",
		}).
			AddRow(
				message1.ID, message1.ExternalID, message1.ContactEmail, message1.BroadcastID, nil, nil, "{}", message1.TemplateID, message1.TemplateVersion,
				message1.Channel, message1.StatusInfo, messageData1JSON, nil, []byte("[]"), message1.SentAt, message1.DeliveredAt,
				message1.FailedAt, message1.OpenedAt, message1.ClickedAt, message1.BouncedAt, message1.ComplainedAt,
				message1.UnsubscribedAt, message1.CreatedAt, message1.UpdatedAt, nil, nil,
				nil, // contact_id
			)

		mock.ExpectQuery(`SELECT id, external_id, contact_email, broadcast_id, automation_id, transactional_notification_id, list_id, template_id, template_version, channel, status_info, message_data, channel_options, attachments, sent_at, delivered_at, failed_at, opened_at, clicked_at, bounced_at, complained_at, unsubscribed_at, created_at, updated_at, opens_tracked, clicks_tracked, contact_id FROM message_history WHERE template_id = \$1 ORDER BY created_at DESC, id DESC LIMIT 11`).
			WithArgs("template-1").
			WillReturnRows(rows)

		messages, nextCursor, err := repo.ListMessages(ctx, workspaceID, testSecretKey, params)
		require.NoError(t, err)
		require.Len(t, messages, 1)
		assert.Equal(t, "", nextCursor)
		assert.Equal(t, "template-1", messages[0].TemplateID)
	})

	t.Run("successful listing with boolean filters", func(t *testing.T) {
		isDelivered := true
		isOpened := false

		params := domain.MessageListParams{
			Limit:       10,
			IsDelivered: &isDelivered,
			IsOpened:    &isOpened,
		}

		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		messageData1JSON, _ := json.Marshal(message1.MessageData)

		rows := sqlmock.NewRows([]string{
			"id", "external_id", "contact_email", "broadcast_id", "automation_id", "transactional_notification_id", "list_id", "template_id", "template_version",
			"channel", "status_info", "message_data", "channel_options", "attachments", "sent_at", "delivered_at",
			"failed_at", "opened_at", "clicked_at", "bounced_at", "complained_at",
			"unsubscribed_at", "created_at", "updated_at", "opens_tracked", "clicks_tracked", "contact_id",
		}).
			AddRow(
				message1.ID, message1.ExternalID, message1.ContactEmail, message1.BroadcastID, nil, nil, "{}", message1.TemplateID, message1.TemplateVersion,
				message1.Channel, message1.StatusInfo, messageData1JSON, nil, []byte("[]"), message1.SentAt, message1.DeliveredAt,
				message1.FailedAt, message1.OpenedAt, message1.ClickedAt, message1.BouncedAt, message1.ComplainedAt,
				message1.UnsubscribedAt, message1.CreatedAt, message1.UpdatedAt, nil, nil,
				nil, // contact_id
			)

		// Boolean filters are correctly implemented as IS NOT NULL / IS NULL checks
		mock.ExpectQuery(`SELECT id, external_id, contact_email, broadcast_id, automation_id, transactional_notification_id, list_id, template_id, template_version, channel, status_info, message_data, channel_options, attachments, sent_at, delivered_at, failed_at, opened_at, clicked_at, bounced_at, complained_at, unsubscribed_at, created_at, updated_at, opens_tracked, clicks_tracked, contact_id FROM message_history WHERE delivered_at IS NOT NULL AND opened_at IS NULL ORDER BY created_at DESC, id DESC LIMIT 11`).
			WillReturnRows(rows)

		messages, nextCursor, err := repo.ListMessages(ctx, workspaceID, testSecretKey, params)
		require.NoError(t, err)
		require.Len(t, messages, 1)
		assert.Equal(t, "", nextCursor)
	})

	t.Run("successful listing with time range filters", func(t *testing.T) {
		sentAfter := twoHoursAgo.Add(-30 * time.Minute)
		sentBefore := now.Add(-30 * time.Minute)

		params := domain.MessageListParams{
			Limit:      10,
			SentAfter:  &sentAfter,
			SentBefore: &sentBefore,
		}

		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		messageData1JSON, _ := json.Marshal(message1.MessageData)

		rows := sqlmock.NewRows([]string{
			"id", "external_id", "contact_email", "broadcast_id", "automation_id", "transactional_notification_id", "list_id", "template_id", "template_version",
			"channel", "status_info", "message_data", "channel_options", "attachments", "sent_at", "delivered_at",
			"failed_at", "opened_at", "clicked_at", "bounced_at", "complained_at",
			"unsubscribed_at", "created_at", "updated_at", "opens_tracked", "clicks_tracked", "contact_id",
		}).
			AddRow(
				message1.ID, message1.ExternalID, message1.ContactEmail, message1.BroadcastID, nil, nil, "{}", message1.TemplateID, message1.TemplateVersion,
				message1.Channel, message1.StatusInfo, messageData1JSON, nil, []byte("[]"), message1.SentAt, message1.DeliveredAt,
				message1.FailedAt, message1.OpenedAt, message1.ClickedAt, message1.BouncedAt, message1.ComplainedAt,
				message1.UnsubscribedAt, message1.CreatedAt, message1.UpdatedAt, nil, nil,
				nil, // contact_id
			)

		mock.ExpectQuery(`SELECT id, external_id, contact_email, broadcast_id, automation_id, transactional_notification_id, list_id, template_id, template_version, channel, status_info, message_data, channel_options, attachments, sent_at, delivered_at, failed_at, opened_at, clicked_at, bounced_at, complained_at, unsubscribed_at, created_at, updated_at, opens_tracked, clicks_tracked, contact_id FROM message_history WHERE sent_at >= \$1 AND sent_at <= \$2 ORDER BY created_at DESC, id DESC LIMIT 11`).
			WithArgs(sentAfter, sentBefore).
			WillReturnRows(rows)

		messages, nextCursor, err := repo.ListMessages(ctx, workspaceID, testSecretKey, params)
		require.NoError(t, err)
		require.Len(t, messages, 1)
		assert.Equal(t, "", nextCursor)
	})

	t.Run("successful listing with cursor pagination", func(t *testing.T) {
		// Create a cursor based on message1's timestamp and ID
		// Use the exact same time format that will be parsed back
		cursorTime := message1.CreatedAt.Truncate(time.Second) // Remove nanoseconds to match RFC3339 precision
		cursorStr := cursorTime.Format(time.RFC3339) + "~" + message1.ID
		cursor := base64.StdEncoding.EncodeToString([]byte(cursorStr))

		params := domain.MessageListParams{
			Limit:  10,
			Cursor: cursor,
		}

		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		messageData2JSON, _ := json.Marshal(message2.MessageData)

		rows := sqlmock.NewRows([]string{
			"id", "external_id", "contact_email", "broadcast_id", "automation_id", "transactional_notification_id", "list_id", "template_id", "template_version",
			"channel", "status_info", "message_data", "channel_options", "attachments", "sent_at", "delivered_at",
			"failed_at", "opened_at", "clicked_at", "bounced_at", "complained_at",
			"unsubscribed_at", "created_at", "updated_at", "opens_tracked", "clicks_tracked", "contact_id",
		}).
			AddRow(
				message2.ID, message2.ExternalID, message2.ContactEmail, message2.BroadcastID, nil, nil, "{}", message2.TemplateID, message2.TemplateVersion,
				message2.Channel, message2.StatusInfo, messageData2JSON, nil, []byte("[]"), message2.SentAt, message2.DeliveredAt,
				message2.FailedAt, message2.OpenedAt, message2.ClickedAt, message2.BouncedAt, message2.ComplainedAt,
				message2.UnsubscribedAt, message2.CreatedAt, message2.UpdatedAt, nil, nil,
				nil, // contact_id
			)

		// The query should include cursor-based WHERE clause
		mock.ExpectQuery(`SELECT id, external_id, contact_email, broadcast_id, automation_id, transactional_notification_id, list_id, template_id, template_version, channel, status_info, message_data, channel_options, attachments, sent_at, delivered_at, failed_at, opened_at, clicked_at, bounced_at, complained_at, unsubscribed_at, created_at, updated_at, opens_tracked, clicks_tracked, contact_id FROM message_history WHERE \(created_at < \$1 OR \(created_at = \$2 AND id < \$3\)\) ORDER BY created_at DESC, id DESC LIMIT 11`).
			WithArgs(cursorTime, cursorTime, message1.ID).
			WillReturnRows(rows)

		messages, nextCursor, err := repo.ListMessages(ctx, workspaceID, testSecretKey, params)
		require.NoError(t, err)
		require.Len(t, messages, 1)
		assert.Equal(t, "", nextCursor)
		assert.Equal(t, "msg-2", messages[0].ID)
	})

	t.Run("successful listing with pagination and next cursor", func(t *testing.T) {
		params := domain.MessageListParams{
			Limit: 1, // Small limit to trigger pagination
		}

		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		messageData1JSON, _ := json.Marshal(message1.MessageData)
		messageData2JSON, _ := json.Marshal(message2.MessageData)

		// Return 2 rows (limit + 1) to indicate there are more results
		rows := sqlmock.NewRows([]string{
			"id", "external_id", "contact_email", "broadcast_id", "automation_id", "transactional_notification_id", "list_id", "template_id", "template_version",
			"channel", "status_info", "message_data", "channel_options", "attachments", "sent_at", "delivered_at",
			"failed_at", "opened_at", "clicked_at", "bounced_at", "complained_at",
			"unsubscribed_at", "created_at", "updated_at", "opens_tracked", "clicks_tracked", "contact_id",
		}).
			AddRow(
				message2.ID, message2.ExternalID, message2.ContactEmail, message2.BroadcastID, nil, nil, "{}", message2.TemplateID, message2.TemplateVersion,
				message2.Channel, message2.StatusInfo, messageData2JSON, nil, []byte("[]"), message2.SentAt, message2.DeliveredAt,
				message2.FailedAt, message2.OpenedAt, message2.ClickedAt, message2.BouncedAt, message2.ComplainedAt,
				message2.UnsubscribedAt, message2.CreatedAt, message2.UpdatedAt, nil, nil,
				nil, // contact_id
			).
			AddRow(
				message1.ID, message1.ExternalID, message1.ContactEmail, message1.BroadcastID, nil, nil, "{}", message1.TemplateID, message1.TemplateVersion,
				message1.Channel, message1.StatusInfo, messageData1JSON, nil, []byte("[]"), message1.SentAt, message1.DeliveredAt,
				message1.FailedAt, message1.OpenedAt, message1.ClickedAt, message1.BouncedAt, message1.ComplainedAt,
				message1.UnsubscribedAt, message1.CreatedAt, message1.UpdatedAt, nil, nil,
				nil, // contact_id
			)

		// No cursor provided, so no WHERE clause for cursor pagination
		mock.ExpectQuery(`SELECT id, external_id, contact_email, broadcast_id, automation_id, transactional_notification_id, list_id, template_id, template_version, channel, status_info, message_data, channel_options, attachments, sent_at, delivered_at, failed_at, opened_at, clicked_at, bounced_at, complained_at, unsubscribed_at, created_at, updated_at, opens_tracked, clicks_tracked, contact_id FROM message_history ORDER BY created_at DESC, id DESC LIMIT 2`).
			WillReturnRows(rows)

		messages, nextCursor, err := repo.ListMessages(ctx, workspaceID, testSecretKey, params)
		require.NoError(t, err)
		require.Len(t, messages, 1)        // Should return only the limit, not the extra row
		assert.NotEqual(t, "", nextCursor) // Should have a next cursor
		assert.Equal(t, "msg-2", messages[0].ID)

		// Verify cursor is properly encoded
		decodedCursor, err := base64.StdEncoding.DecodeString(nextCursor)
		require.NoError(t, err)
		cursorParts := strings.Split(string(decodedCursor), "~")
		require.Len(t, cursorParts, 2)
		assert.Equal(t, message2.ID, cursorParts[1])
	})

	t.Run("workspace connection error", func(t *testing.T) {
		params := domain.MessageListParams{
			Limit: 10,
		}

		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(nil, errors.New("connection error"))

		messages, nextCursor, err := repo.ListMessages(ctx, workspaceID, testSecretKey, params)
		require.Error(t, err)
		require.Contains(t, err.Error(), "failed to get workspace connection")
		require.Nil(t, messages)
		require.Equal(t, "", nextCursor)
	})

	t.Run("invalid cursor encoding", func(t *testing.T) {
		params := domain.MessageListParams{
			Limit:  10,
			Cursor: "invalid-base64!@#",
		}

		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		messages, nextCursor, err := repo.ListMessages(ctx, workspaceID, testSecretKey, params)
		require.Error(t, err)
		require.Contains(t, err.Error(), "invalid cursor encoding")
		require.Nil(t, messages)
		require.Equal(t, "", nextCursor)
	})

	t.Run("invalid cursor format", func(t *testing.T) {
		// Create a cursor with invalid format (missing ~)
		invalidCursor := base64.StdEncoding.EncodeToString([]byte("invalid-format"))

		params := domain.MessageListParams{
			Limit:  10,
			Cursor: invalidCursor,
		}

		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		messages, nextCursor, err := repo.ListMessages(ctx, workspaceID, testSecretKey, params)
		require.Error(t, err)
		require.Contains(t, err.Error(), "invalid cursor format")
		require.Nil(t, messages)
		require.Equal(t, "", nextCursor)
	})

	t.Run("invalid cursor timestamp", func(t *testing.T) {
		// Create a cursor with invalid timestamp
		invalidCursor := base64.StdEncoding.EncodeToString([]byte("invalid-timestamp~msg-1"))

		params := domain.MessageListParams{
			Limit:  10,
			Cursor: invalidCursor,
		}

		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		messages, nextCursor, err := repo.ListMessages(ctx, workspaceID, testSecretKey, params)
		require.Error(t, err)
		require.Contains(t, err.Error(), "invalid cursor timestamp format")
		require.Nil(t, messages)
		require.Equal(t, "", nextCursor)
	})

	t.Run("query execution error", func(t *testing.T) {
		params := domain.MessageListParams{
			Limit: 10,
		}

		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		mock.ExpectQuery(`SELECT id, external_id, contact_email, broadcast_id, automation_id, transactional_notification_id, list_id, template_id, template_version, channel, status_info, message_data, channel_options, attachments, sent_at, delivered_at, failed_at, opened_at, clicked_at, bounced_at, complained_at, unsubscribed_at, created_at, updated_at, opens_tracked, clicks_tracked, contact_id FROM message_history ORDER BY created_at DESC, id DESC LIMIT 11`).
			WillReturnError(errors.New("query execution error"))

		messages, nextCursor, err := repo.ListMessages(ctx, workspaceID, testSecretKey, params)
		require.Error(t, err)
		require.Contains(t, err.Error(), "failed to query message history")
		require.Nil(t, messages)
		require.Equal(t, "", nextCursor)
	})

	t.Run("row scanning error", func(t *testing.T) {
		params := domain.MessageListParams{
			Limit: 10,
		}

		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		// Create rows with invalid data that will cause scanning error
		rows := sqlmock.NewRows([]string{
			"id", "external_id", "contact_email", "broadcast_id", "automation_id", "transactional_notification_id", "list_id", "template_id", "template_version",
			"channel", "status_info", "message_data", "channel_options", "attachments", "sent_at", "delivered_at",
			"failed_at", "opened_at", "clicked_at", "bounced_at", "complained_at",
			"unsubscribed_at", "created_at", "updated_at", "opens_tracked", "clicks_tracked", "contact_id",
		}).
			AddRow(
				"msg-1", "external-123", "user@example.com", nil, nil, nil, "{}", "template-1", "invalid-version", // invalid template_version type
				"email", nil, `{"data":{}}`, nil, []byte("[]"), now, nil,
				nil, nil, nil, nil, nil,
				nil, now, now, nil, nil,
				nil, // contact_id
			)

		mock.ExpectQuery(`SELECT id, external_id, contact_email, broadcast_id, automation_id, transactional_notification_id, list_id, template_id, template_version, channel, status_info, message_data, channel_options, attachments, sent_at, delivered_at, failed_at, opened_at, clicked_at, bounced_at, complained_at, unsubscribed_at, created_at, updated_at, opens_tracked, clicks_tracked, contact_id FROM message_history ORDER BY created_at DESC, id DESC LIMIT 11`).
			WillReturnRows(rows)

		messages, nextCursor, err := repo.ListMessages(ctx, workspaceID, testSecretKey, params)
		require.Error(t, err)
		require.Contains(t, err.Error(), "failed to scan message history row")
		require.Nil(t, messages)
		require.Equal(t, "", nextCursor)
	})

	t.Run("rows iteration error", func(t *testing.T) {
		params := domain.MessageListParams{
			Limit: 10,
		}

		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		messageData1JSON, _ := json.Marshal(message1.MessageData)

		// Add a valid row and use CloseError to trigger rows.Err()
		rows := sqlmock.NewRows([]string{
			"id", "external_id", "contact_email", "broadcast_id", "automation_id", "transactional_notification_id", "list_id", "template_id", "template_version",
			"channel", "status_info", "message_data", "channel_options", "attachments", "sent_at", "delivered_at",
			"failed_at", "opened_at", "clicked_at", "bounced_at", "complained_at",
			"unsubscribed_at", "created_at", "updated_at", "opens_tracked", "clicks_tracked", "contact_id",
		}).
			AddRow(
				message1.ID, message1.ExternalID, message1.ContactEmail, message1.BroadcastID, nil, nil, "{}", message1.TemplateID, message1.TemplateVersion,
				message1.Channel, message1.StatusInfo, messageData1JSON, nil, []byte("[]"), message1.SentAt, message1.DeliveredAt,
				message1.FailedAt, message1.OpenedAt, message1.ClickedAt, message1.BouncedAt, message1.ComplainedAt,
				message1.UnsubscribedAt, message1.CreatedAt, message1.UpdatedAt, nil, nil,
				nil, // contact_id
			).
			CloseError(errors.New("row iteration error"))

		mock.ExpectQuery(`SELECT id, external_id, contact_email, broadcast_id, automation_id, transactional_notification_id, list_id, template_id, template_version, channel, status_info, message_data, channel_options, attachments, sent_at, delivered_at, failed_at, opened_at, clicked_at, bounced_at, complained_at, unsubscribed_at, created_at, updated_at, opens_tracked, clicks_tracked, contact_id FROM message_history ORDER BY created_at DESC, id DESC LIMIT 11`).
			WillReturnRows(rows)

		messages, nextCursor, err := repo.ListMessages(ctx, workspaceID, testSecretKey, params)
		require.Error(t, err)
		require.Contains(t, err.Error(), "error iterating message history rows")
		require.Nil(t, messages)
		require.Equal(t, "", nextCursor)
	})

	t.Run("default limit when zero provided", func(t *testing.T) {
		params := domain.MessageListParams{
			Limit: 0, // Should default to 20
		}

		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		rows := sqlmock.NewRows([]string{
			"id", "external_id", "contact_email", "broadcast_id", "automation_id", "transactional_notification_id", "list_id", "template_id", "template_version",
			"channel", "status_info", "message_data", "channel_options", "attachments", "sent_at", "delivered_at",
			"failed_at", "opened_at", "clicked_at", "bounced_at", "complained_at",
			"unsubscribed_at", "created_at", "updated_at", "opens_tracked", "clicks_tracked", "contact_id",
		})

		mock.ExpectQuery(`SELECT id, external_id, contact_email, broadcast_id, automation_id, transactional_notification_id, list_id, template_id, template_version, channel, status_info, message_data, channel_options, attachments, sent_at, delivered_at, failed_at, opened_at, clicked_at, bounced_at, complained_at, unsubscribed_at, created_at, updated_at, opens_tracked, clicks_tracked, contact_id FROM message_history ORDER BY created_at DESC, id DESC LIMIT 21`).
			WillReturnRows(rows)

		messages, nextCursor, err := repo.ListMessages(ctx, workspaceID, testSecretKey, params)
		require.NoError(t, err)
		require.Len(t, messages, 0)
		assert.Equal(t, "", nextCursor)
	})

	t.Run("successful listing with IsSent filter", func(t *testing.T) {
		isSent := true
		params := domain.MessageListParams{
			Limit:  10,
			IsSent: &isSent,
		}

		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		messageData1JSON, _ := json.Marshal(message1.MessageData)

		rows := sqlmock.NewRows([]string{
			"id", "external_id", "contact_email", "broadcast_id", "automation_id", "transactional_notification_id", "list_id", "template_id", "template_version",
			"channel", "status_info", "message_data", "channel_options", "attachments", "sent_at", "delivered_at",
			"failed_at", "opened_at", "clicked_at", "bounced_at", "complained_at",
			"unsubscribed_at", "created_at", "updated_at", "opens_tracked", "clicks_tracked", "contact_id",
		}).
			AddRow(
				message1.ID, message1.ExternalID, message1.ContactEmail, message1.BroadcastID, nil, nil, "{}", message1.TemplateID, message1.TemplateVersion,
				message1.Channel, message1.StatusInfo, messageData1JSON, nil, []byte("[]"), message1.SentAt, message1.DeliveredAt,
				message1.FailedAt, message1.OpenedAt, message1.ClickedAt, message1.BouncedAt, message1.ComplainedAt,
				message1.UnsubscribedAt, message1.CreatedAt, message1.UpdatedAt, nil, nil,
				nil, // contact_id
			)

		mock.ExpectQuery(`SELECT id, external_id, contact_email, broadcast_id, automation_id, transactional_notification_id, list_id, template_id, template_version, channel, status_info, message_data, channel_options, attachments, sent_at, delivered_at, failed_at, opened_at, clicked_at, bounced_at, complained_at, unsubscribed_at, created_at, updated_at, opens_tracked, clicks_tracked, contact_id FROM message_history WHERE sent_at IS NOT NULL ORDER BY created_at DESC, id DESC LIMIT 11`).
			WillReturnRows(rows)

		messages, nextCursor, err := repo.ListMessages(ctx, workspaceID, testSecretKey, params)
		require.NoError(t, err)
		require.Len(t, messages, 1)
		assert.Equal(t, "", nextCursor)
	})

	t.Run("successful listing with IsSent false filter", func(t *testing.T) {
		isSent := false
		params := domain.MessageListParams{
			Limit:  10,
			IsSent: &isSent,
		}

		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		rows := sqlmock.NewRows([]string{
			"id", "external_id", "contact_email", "broadcast_id", "automation_id", "transactional_notification_id", "list_id", "template_id", "template_version",
			"channel", "status_info", "message_data", "channel_options", "attachments", "sent_at", "delivered_at",
			"failed_at", "opened_at", "clicked_at", "bounced_at", "complained_at",
			"unsubscribed_at", "created_at", "updated_at", "opens_tracked", "clicks_tracked", "contact_id",
		})

		mock.ExpectQuery(`SELECT id, external_id, contact_email, broadcast_id, automation_id, transactional_notification_id, list_id, template_id, template_version, channel, status_info, message_data, channel_options, attachments, sent_at, delivered_at, failed_at, opened_at, clicked_at, bounced_at, complained_at, unsubscribed_at, created_at, updated_at, opens_tracked, clicks_tracked, contact_id FROM message_history WHERE sent_at IS NULL ORDER BY created_at DESC, id DESC LIMIT 11`).
			WillReturnRows(rows)

		messages, nextCursor, err := repo.ListMessages(ctx, workspaceID, testSecretKey, params)
		require.NoError(t, err)
		require.Len(t, messages, 0)
		assert.Equal(t, "", nextCursor)
	})

	t.Run("successful listing with IsFailed filter", func(t *testing.T) {
		isFailed := true
		params := domain.MessageListParams{
			Limit:    10,
			IsFailed: &isFailed,
		}

		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		rows := sqlmock.NewRows([]string{
			"id", "external_id", "contact_email", "broadcast_id", "automation_id", "transactional_notification_id", "list_id", "template_id", "template_version",
			"channel", "status_info", "message_data", "channel_options", "attachments", "sent_at", "delivered_at",
			"failed_at", "opened_at", "clicked_at", "bounced_at", "complained_at",
			"unsubscribed_at", "created_at", "updated_at", "opens_tracked", "clicks_tracked", "contact_id",
		})

		mock.ExpectQuery(`SELECT id, external_id, contact_email, broadcast_id, automation_id, transactional_notification_id, list_id, template_id, template_version, channel, status_info, message_data, channel_options, attachments, sent_at, delivered_at, failed_at, opened_at, clicked_at, bounced_at, complained_at, unsubscribed_at, created_at, updated_at, opens_tracked, clicks_tracked, contact_id FROM message_history WHERE failed_at IS NOT NULL ORDER BY created_at DESC, id DESC LIMIT 11`).
			WillReturnRows(rows)

		messages, nextCursor, err := repo.ListMessages(ctx, workspaceID, testSecretKey, params)
		require.NoError(t, err)
		require.Len(t, messages, 0)
		assert.Equal(t, "", nextCursor)
	})

	t.Run("clicked_url matches the exact clicked_links key, within the broadcast", func(t *testing.T) {
		params := domain.MessageListParams{
			Limit:       10,
			BroadcastID: "bc-1",
			ClickedURL:  "https://shop.example.com/a?b=1&c=2",
		}

		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		// The jsonb ? operator, written ?? to the query builder so it stays an operator; the
		// URL, which holds a ? of its own, is still bound as $2. ? is true for an array
		// holding the key too, hence the object guard.
		mock.ExpectQuery(`FROM message_history WHERE broadcast_id = \$1 AND jsonb_typeof\(clicked_links\) = 'object' AND clicked_links \? \$2 ORDER BY`).
			WithArgs("bc-1", "https://shop.example.com/a?b=1&c=2").
			WillReturnRows(sqlmock.NewRows([]string{"id"}))

		messages, _, err := repo.ListMessages(ctx, workspaceID, testSecretKey, params)
		require.NoError(t, err)
		require.Len(t, messages, 0)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("successful listing with IsClicked filter", func(t *testing.T) {
		isClicked := false
		params := domain.MessageListParams{
			Limit:     10,
			IsClicked: &isClicked,
		}

		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		messageData1JSON, _ := json.Marshal(message1.MessageData)

		rows := sqlmock.NewRows([]string{
			"id", "external_id", "contact_email", "broadcast_id", "automation_id", "transactional_notification_id", "list_id", "template_id", "template_version",
			"channel", "status_info", "message_data", "channel_options", "attachments", "sent_at", "delivered_at",
			"failed_at", "opened_at", "clicked_at", "bounced_at", "complained_at",
			"unsubscribed_at", "created_at", "updated_at", "opens_tracked", "clicks_tracked", "contact_id",
		}).
			AddRow(
				message1.ID, message1.ExternalID, message1.ContactEmail, message1.BroadcastID, nil, nil, "{}", message1.TemplateID, message1.TemplateVersion,
				message1.Channel, message1.StatusInfo, messageData1JSON, nil, []byte("[]"), message1.SentAt, message1.DeliveredAt,
				message1.FailedAt, message1.OpenedAt, message1.ClickedAt, message1.BouncedAt, message1.ComplainedAt,
				message1.UnsubscribedAt, message1.CreatedAt, message1.UpdatedAt, nil, nil,
				nil, // contact_id
			)

		mock.ExpectQuery(`SELECT id, external_id, contact_email, broadcast_id, automation_id, transactional_notification_id, list_id, template_id, template_version, channel, status_info, message_data, channel_options, attachments, sent_at, delivered_at, failed_at, opened_at, clicked_at, bounced_at, complained_at, unsubscribed_at, created_at, updated_at, opens_tracked, clicks_tracked, contact_id FROM message_history WHERE clicked_at IS NULL ORDER BY created_at DESC, id DESC LIMIT 11`).
			WillReturnRows(rows)

		messages, nextCursor, err := repo.ListMessages(ctx, workspaceID, testSecretKey, params)
		require.NoError(t, err)
		require.Len(t, messages, 1)
		assert.Equal(t, "", nextCursor)
	})

	t.Run("successful listing with IsBounced filter", func(t *testing.T) {
		isBounced := true
		params := domain.MessageListParams{
			Limit:     10,
			IsBounced: &isBounced,
		}

		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		rows := sqlmock.NewRows([]string{
			"id", "external_id", "contact_email", "broadcast_id", "automation_id", "transactional_notification_id", "list_id", "template_id", "template_version",
			"channel", "status_info", "message_data", "channel_options", "attachments", "sent_at", "delivered_at",
			"failed_at", "opened_at", "clicked_at", "bounced_at", "complained_at",
			"unsubscribed_at", "created_at", "updated_at", "opens_tracked", "clicks_tracked", "contact_id",
		})

		mock.ExpectQuery(`SELECT id, external_id, contact_email, broadcast_id, automation_id, transactional_notification_id, list_id, template_id, template_version, channel, status_info, message_data, channel_options, attachments, sent_at, delivered_at, failed_at, opened_at, clicked_at, bounced_at, complained_at, unsubscribed_at, created_at, updated_at, opens_tracked, clicks_tracked, contact_id FROM message_history WHERE bounced_at IS NOT NULL ORDER BY created_at DESC, id DESC LIMIT 11`).
			WillReturnRows(rows)

		messages, nextCursor, err := repo.ListMessages(ctx, workspaceID, testSecretKey, params)
		require.NoError(t, err)
		require.Len(t, messages, 0)
		assert.Equal(t, "", nextCursor)
	})

	t.Run("successful listing with IsComplained filter", func(t *testing.T) {
		isComplained := false
		params := domain.MessageListParams{
			Limit:        10,
			IsComplained: &isComplained,
		}

		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		messageData1JSON, _ := json.Marshal(message1.MessageData)

		rows := sqlmock.NewRows([]string{
			"id", "external_id", "contact_email", "broadcast_id", "automation_id", "transactional_notification_id", "list_id", "template_id", "template_version",
			"channel", "status_info", "message_data", "channel_options", "attachments", "sent_at", "delivered_at",
			"failed_at", "opened_at", "clicked_at", "bounced_at", "complained_at",
			"unsubscribed_at", "created_at", "updated_at", "opens_tracked", "clicks_tracked", "contact_id",
		}).
			AddRow(
				message1.ID, message1.ExternalID, message1.ContactEmail, message1.BroadcastID, nil, nil, "{}", message1.TemplateID, message1.TemplateVersion,
				message1.Channel, message1.StatusInfo, messageData1JSON, nil, []byte("[]"), message1.SentAt, message1.DeliveredAt,
				message1.FailedAt, message1.OpenedAt, message1.ClickedAt, message1.BouncedAt, message1.ComplainedAt,
				message1.UnsubscribedAt, message1.CreatedAt, message1.UpdatedAt, nil, nil,
				nil, // contact_id
			)

		mock.ExpectQuery(`SELECT id, external_id, contact_email, broadcast_id, automation_id, transactional_notification_id, list_id, template_id, template_version, channel, status_info, message_data, channel_options, attachments, sent_at, delivered_at, failed_at, opened_at, clicked_at, bounced_at, complained_at, unsubscribed_at, created_at, updated_at, opens_tracked, clicks_tracked, contact_id FROM message_history WHERE complained_at IS NULL ORDER BY created_at DESC, id DESC LIMIT 11`).
			WillReturnRows(rows)

		messages, nextCursor, err := repo.ListMessages(ctx, workspaceID, testSecretKey, params)
		require.NoError(t, err)
		require.Len(t, messages, 1)
		assert.Equal(t, "", nextCursor)
	})

	t.Run("successful listing with IsUnsubscribed filter", func(t *testing.T) {
		isUnsubscribed := true
		params := domain.MessageListParams{
			Limit:          10,
			IsUnsubscribed: &isUnsubscribed,
		}

		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		rows := sqlmock.NewRows([]string{
			"id", "external_id", "contact_email", "broadcast_id", "automation_id", "transactional_notification_id", "list_id", "template_id", "template_version",
			"channel", "status_info", "message_data", "channel_options", "attachments", "sent_at", "delivered_at",
			"failed_at", "opened_at", "clicked_at", "bounced_at", "complained_at",
			"unsubscribed_at", "created_at", "updated_at", "opens_tracked", "clicks_tracked", "contact_id",
		})

		mock.ExpectQuery(`SELECT id, external_id, contact_email, broadcast_id, automation_id, transactional_notification_id, list_id, template_id, template_version, channel, status_info, message_data, channel_options, attachments, sent_at, delivered_at, failed_at, opened_at, clicked_at, bounced_at, complained_at, unsubscribed_at, created_at, updated_at, opens_tracked, clicks_tracked, contact_id FROM message_history WHERE unsubscribed_at IS NOT NULL ORDER BY created_at DESC, id DESC LIMIT 11`).
			WillReturnRows(rows)

		messages, nextCursor, err := repo.ListMessages(ctx, workspaceID, testSecretKey, params)
		require.NoError(t, err)
		require.Len(t, messages, 0)
		assert.Equal(t, "", nextCursor)
	})

	t.Run("successful listing with UpdatedAfter and UpdatedBefore filters", func(t *testing.T) {
		updatedAfter := twoHoursAgo.Add(-30 * time.Minute)
		updatedBefore := now.Add(-30 * time.Minute)

		params := domain.MessageListParams{
			Limit:         10,
			UpdatedAfter:  &updatedAfter,
			UpdatedBefore: &updatedBefore,
		}

		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		messageData1JSON, _ := json.Marshal(message1.MessageData)

		rows := sqlmock.NewRows([]string{
			"id", "external_id", "contact_email", "broadcast_id", "automation_id", "transactional_notification_id", "list_id", "template_id", "template_version",
			"channel", "status_info", "message_data", "channel_options", "attachments", "sent_at", "delivered_at",
			"failed_at", "opened_at", "clicked_at", "bounced_at", "complained_at",
			"unsubscribed_at", "created_at", "updated_at", "opens_tracked", "clicks_tracked", "contact_id",
		}).
			AddRow(
				message1.ID, message1.ExternalID, message1.ContactEmail, message1.BroadcastID, nil, nil, "{}", message1.TemplateID, message1.TemplateVersion,
				message1.Channel, message1.StatusInfo, messageData1JSON, nil, []byte("[]"), message1.SentAt, message1.DeliveredAt,
				message1.FailedAt, message1.OpenedAt, message1.ClickedAt, message1.BouncedAt, message1.ComplainedAt,
				message1.UnsubscribedAt, message1.CreatedAt, message1.UpdatedAt, nil, nil,
				nil, // contact_id
			)

		mock.ExpectQuery(`SELECT id, external_id, contact_email, broadcast_id, automation_id, transactional_notification_id, list_id, template_id, template_version, channel, status_info, message_data, channel_options, attachments, sent_at, delivered_at, failed_at, opened_at, clicked_at, bounced_at, complained_at, unsubscribed_at, created_at, updated_at, opens_tracked, clicks_tracked, contact_id FROM message_history WHERE updated_at >= \$1 AND updated_at <= \$2 ORDER BY created_at DESC, id DESC LIMIT 11`).
			WithArgs(updatedAfter, updatedBefore).
			WillReturnRows(rows)

		messages, nextCursor, err := repo.ListMessages(ctx, workspaceID, testSecretKey, params)
		require.NoError(t, err)
		require.Len(t, messages, 1)
		assert.Equal(t, "", nextCursor)
	})

	t.Run("successful listing with ID filter", func(t *testing.T) {
		params := domain.MessageListParams{
			Limit: 10,
			ID:    "msg-1",
		}

		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		messageData1JSON, _ := json.Marshal(message1.MessageData)

		rows := sqlmock.NewRows([]string{
			"id", "external_id", "contact_email", "broadcast_id", "automation_id", "transactional_notification_id", "list_id", "template_id", "template_version",
			"channel", "status_info", "message_data", "channel_options", "attachments", "sent_at", "delivered_at",
			"failed_at", "opened_at", "clicked_at", "bounced_at", "complained_at",
			"unsubscribed_at", "created_at", "updated_at", "opens_tracked", "clicks_tracked", "contact_id",
		}).
			AddRow(
				message1.ID, message1.ExternalID, message1.ContactEmail, message1.BroadcastID, nil, nil, "{}", message1.TemplateID, message1.TemplateVersion,
				message1.Channel, message1.StatusInfo, messageData1JSON, nil, []byte("[]"), message1.SentAt, message1.DeliveredAt,
				message1.FailedAt, message1.OpenedAt, message1.ClickedAt, message1.BouncedAt, message1.ComplainedAt,
				message1.UnsubscribedAt, message1.CreatedAt, message1.UpdatedAt, nil, nil,
				nil, // contact_id
			)

		mock.ExpectQuery(`SELECT id, external_id, contact_email, broadcast_id, automation_id, transactional_notification_id, list_id, template_id, template_version, channel, status_info, message_data, channel_options, attachments, sent_at, delivered_at, failed_at, opened_at, clicked_at, bounced_at, complained_at, unsubscribed_at, created_at, updated_at, opens_tracked, clicks_tracked, contact_id FROM message_history WHERE id = \$1 ORDER BY created_at DESC, id DESC LIMIT 11`).
			WithArgs("msg-1").
			WillReturnRows(rows)

		messages, nextCursor, err := repo.ListMessages(ctx, workspaceID, testSecretKey, params)
		require.NoError(t, err)
		require.Len(t, messages, 1)
		assert.Equal(t, "", nextCursor)
		assert.Equal(t, "msg-1", messages[0].ID)
	})

	t.Run("successful listing with ExternalID filter", func(t *testing.T) {
		params := domain.MessageListParams{
			Limit:      10,
			ExternalID: "ext-123",
		}

		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		messageData1JSON, _ := json.Marshal(message1.MessageData)
		externalID := "ext-123"
		message1.ExternalID = &externalID

		rows := sqlmock.NewRows([]string{
			"id", "external_id", "contact_email", "broadcast_id", "automation_id", "transactional_notification_id", "list_id", "template_id", "template_version",
			"channel", "status_info", "message_data", "channel_options", "attachments", "sent_at", "delivered_at",
			"failed_at", "opened_at", "clicked_at", "bounced_at", "complained_at",
			"unsubscribed_at", "created_at", "updated_at", "opens_tracked", "clicks_tracked", "contact_id",
		}).
			AddRow(
				message1.ID, message1.ExternalID, message1.ContactEmail, message1.BroadcastID, nil, nil, "{}", message1.TemplateID, message1.TemplateVersion,
				message1.Channel, message1.StatusInfo, messageData1JSON, nil, []byte("[]"), message1.SentAt, message1.DeliveredAt,
				message1.FailedAt, message1.OpenedAt, message1.ClickedAt, message1.BouncedAt, message1.ComplainedAt,
				message1.UnsubscribedAt, message1.CreatedAt, message1.UpdatedAt, nil, nil,
				nil, // contact_id
			)

		mock.ExpectQuery(`SELECT id, external_id, contact_email, broadcast_id, automation_id, transactional_notification_id, list_id, template_id, template_version, channel, status_info, message_data, channel_options, attachments, sent_at, delivered_at, failed_at, opened_at, clicked_at, bounced_at, complained_at, unsubscribed_at, created_at, updated_at, opens_tracked, clicks_tracked, contact_id FROM message_history WHERE external_id = \$1 ORDER BY created_at DESC, id DESC LIMIT 11`).
			WithArgs("ext-123").
			WillReturnRows(rows)

		messages, nextCursor, err := repo.ListMessages(ctx, workspaceID, testSecretKey, params)
		require.NoError(t, err)
		require.Len(t, messages, 1)
		assert.Equal(t, "", nextCursor)
		assert.Equal(t, "ext-123", *messages[0].ExternalID)
	})

	t.Run("successful listing with ListID filter", func(t *testing.T) {
		params := domain.MessageListParams{
			Limit:  10,
			ListID: "list-abc",
		}

		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		messageData1JSON, _ := json.Marshal(message1.MessageData)

		rows := sqlmock.NewRows([]string{
			"id", "external_id", "contact_email", "broadcast_id", "automation_id", "transactional_notification_id", "list_id", "template_id", "template_version",
			"channel", "status_info", "message_data", "channel_options", "attachments", "sent_at", "delivered_at",
			"failed_at", "opened_at", "clicked_at", "bounced_at", "complained_at",
			"unsubscribed_at", "created_at", "updated_at", "opens_tracked", "clicks_tracked", "contact_id",
		}).
			AddRow(
				message1.ID, message1.ExternalID, message1.ContactEmail, message1.BroadcastID, nil, nil, "list-abc", message1.TemplateID, message1.TemplateVersion,
				message1.Channel, message1.StatusInfo, messageData1JSON, nil, []byte("[]"), message1.SentAt, message1.DeliveredAt,
				message1.FailedAt, message1.OpenedAt, message1.ClickedAt, message1.BouncedAt, message1.ComplainedAt,
				message1.UnsubscribedAt, message1.CreatedAt, message1.UpdatedAt, nil, nil,
				nil, // contact_id
			)

		// The query should use simple equality check for list_id
		mock.ExpectQuery(`SELECT id, external_id, contact_email, broadcast_id, automation_id, transactional_notification_id, list_id, template_id, template_version, channel, status_info, message_data, channel_options, attachments, sent_at, delivered_at, failed_at, opened_at, clicked_at, bounced_at, complained_at, unsubscribed_at, created_at, updated_at, opens_tracked, clicks_tracked, contact_id FROM message_history WHERE list_id = \$1 ORDER BY created_at DESC, id DESC LIMIT 11`).
			WithArgs("list-abc").
			WillReturnRows(rows)

		messages, nextCursor, err := repo.ListMessages(ctx, workspaceID, testSecretKey, params)
		require.NoError(t, err)
		require.Len(t, messages, 1)
		assert.Equal(t, "", nextCursor)
		// Verify the list_id equals the filtered list ID
		require.NotNil(t, messages[0].ListID)
		assert.Equal(t, "list-abc", *messages[0].ListID)
	})

	t.Run("multiple filters combined", func(t *testing.T) {
		isDelivered := true

		params := domain.MessageListParams{
			Limit:        10,
			Channel:      "email",
			ContactEmail: "user1@example.com",
			BroadcastID:  "broadcast-1",
			TemplateID:   "template-1",
			IsDelivered:  &isDelivered,
			SentAfter:    &twoHoursAgo,
		}

		mockWorkspaceRepo.EXPECT().
			GetConnection(gomock.Any(), workspaceID).
			Return(db, nil)

		messageData1JSON, _ := json.Marshal(message1.MessageData)

		rows := sqlmock.NewRows([]string{
			"id", "external_id", "contact_email", "broadcast_id", "automation_id", "transactional_notification_id", "list_id", "template_id", "template_version",
			"channel", "status_info", "message_data", "channel_options", "attachments", "sent_at", "delivered_at",
			"failed_at", "opened_at", "clicked_at", "bounced_at", "complained_at",
			"unsubscribed_at", "created_at", "updated_at", "opens_tracked", "clicks_tracked", "contact_id",
		}).
			AddRow(
				message1.ID, message1.ExternalID, message1.ContactEmail, message1.BroadcastID, nil, nil, "{}", message1.TemplateID, message1.TemplateVersion,
				message1.Channel, message1.StatusInfo, messageData1JSON, nil, []byte("[]"), message1.SentAt, message1.DeliveredAt,
				message1.FailedAt, message1.OpenedAt, message1.ClickedAt, message1.BouncedAt, message1.ComplainedAt,
				message1.UnsubscribedAt, message1.CreatedAt, message1.UpdatedAt, nil, nil,
				nil, // contact_id
			)

		// The query should include all the filters with IS NOT NULL for boolean delivered filter
		mock.ExpectQuery(`SELECT id, external_id, contact_email, broadcast_id, automation_id, transactional_notification_id, list_id, template_id, template_version, channel, status_info, message_data, channel_options, attachments, sent_at, delivered_at, failed_at, opened_at, clicked_at, bounced_at, complained_at, unsubscribed_at, created_at, updated_at, opens_tracked, clicks_tracked, contact_id FROM message_history WHERE channel = \$1 AND contact_email = \$2 AND broadcast_id = \$3 AND template_id = \$4 AND delivered_at IS NOT NULL AND sent_at >= \$5 ORDER BY created_at DESC, id DESC LIMIT 11`).
			WithArgs("email", "user1@example.com", "broadcast-1", "template-1", twoHoursAgo).
			WillReturnRows(rows)

		messages, nextCursor, err := repo.ListMessages(ctx, workspaceID, testSecretKey, params)
		require.NoError(t, err)
		require.Len(t, messages, 1)
		assert.Equal(t, "", nextCursor)
		assert.Equal(t, "email", messages[0].Channel)
	})
}

func TestMessageHistoryRepository_DeleteForContact(t *testing.T) {
	mockWorkspaceRepo, repo, mock, db, cleanup := setupMessageHistoryTest(t)
	defer cleanup()

	ctx := context.Background()
	workspaceID := "workspace-123"

	// The messages the scope reaches are listed once; the redaction and the attachment
	// files both go by that list, so a file another contact's message still names is kept.
	statement := func(scope domain.ErasureScope) (string, []driver.Value) {
		condition, args := erasureScopeSQL(scope, "mh", "contact_email", "DELETED_EMAIL")
		return `(?s)WITH doomed AS \(\s+SELECT mh.id FROM message_history mh\s+WHERE ` + condition +
			`\s+\), contact_files AS .*JOIN doomed d ON d.id = mh.id.*` +
			`UPDATE message_history mh\s+SET contact_email = \$1, contact_id = NULL, clicked_links = NULL, message_data = '\{\}'::jsonb,` +
			`\s+channel_options = NULL, status_info = NULL, attachments = NULL\s+FROM doomed d WHERE mh.id = d.id` +
			`.*DELETE FROM message_attachments a.*other.id NOT IN \(SELECT id FROM doomed\).*FROM email_queue q`, args
	}

	t.Run("redacts the messages of a contact that is gone", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), workspaceID).Return(db, nil)
		query, args := statement(erasureScopeGone)
		mock.ExpectExec(query).WithArgs(args...).WillReturnResult(sqlmock.NewResult(0, 3))

		require.NoError(t, repo.DeleteForContact(ctx, workspaceID, erasureScopeGone))
	})

	t.Run("redacts the messages of a contact that still exists", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), workspaceID).Return(db, nil)
		query, args := statement(erasureScopeAlive)
		mock.ExpectExec(query).WithArgs(args...).WillReturnResult(sqlmock.NewResult(0, 3))

		require.NoError(t, repo.DeleteForContact(ctx, workspaceID, erasureScopeAlive))
	})

	t.Run("no rows affected", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), workspaceID).Return(db, nil)
		query, args := statement(erasureScopeGone)
		mock.ExpectExec(query).WithArgs(args...).WillReturnResult(sqlmock.NewResult(0, 0))

		require.NoError(t, repo.DeleteForContact(ctx, workspaceID, erasureScopeGone)) // not an error
	})

	t.Run("workspace connection error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), workspaceID).Return(nil, errors.New("connection error"))

		err := repo.DeleteForContact(ctx, workspaceID, erasureScopeGone)
		require.Error(t, err)
		require.Contains(t, err.Error(), "failed to get workspace connection")
	})

	t.Run("execution error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), workspaceID).Return(db, nil)
		query, args := statement(erasureScopeGone)
		mock.ExpectExec(query).WithArgs(args...).WillReturnError(errors.New("execution error"))

		err := repo.DeleteForContact(ctx, workspaceID, erasureScopeGone)
		require.Error(t, err)
		require.Contains(t, err.Error(), "failed to redact email in message history")
	})
}

// WasSentForList decides whether an unsubscribe link may record an opt-out for a contact
// with no row on the list, so the query must tie the message to the address and to the
// list. The list stored on the message wins; the automation's current list is read only
// for older automation messages stored without one. The behaviour against real rows
// (stored list, NULL fallback, automation moved to another list) is covered by
// TestAutomationComplaintRecordedOnList in tests/integration.
// The second target of an unsubscribe link: the contact noted on its message, when the
// message went to the address of the link, carries its own list, and that contact exists
// and holds another address now.
func TestMessageHistoryRepository_GetRenamedRecipient(t *testing.T) {
	mockWorkspaceRepo, repo, mock, db, cleanup := setupMessageHistoryTest(t)
	defer cleanup()

	ctx := context.Background()
	workspaceID := "workspace-123"
	const contactID = "0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"
	query := `SELECT mh\.contact_id::text, mh\.list_id\s+FROM message_history mh\s+` +
		`JOIN contacts c ON c\.id = mh\.contact_id\s+` +
		`WHERE mh\.id = \$1 AND mh\.contact_email = \$2 AND mh\.list_id IS NOT NULL AND c\.email <> \$2`

	t.Run("returns the contact and the list of the message", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), workspaceID).Return(db, nil)
		mock.ExpectQuery(query).WithArgs("msg-1", "old@example.com").
			WillReturnRows(sqlmock.NewRows([]string{"contact_id", "list_id"}).AddRow(contactID, "list-1"))

		gotContact, gotList, err := repo.GetRenamedRecipient(ctx, workspaceID, "msg-1", "old@example.com")
		require.NoError(t, err)
		assert.Equal(t, contactID, gotContact)
		assert.Equal(t, "list-1", gotList)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("no such contact is nobody, not an error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), workspaceID).Return(db, nil)
		mock.ExpectQuery(query).WithArgs("msg-1", "old@example.com").
			WillReturnRows(sqlmock.NewRows([]string{"contact_id", "list_id"}))

		gotContact, gotList, err := repo.GetRenamedRecipient(ctx, workspaceID, "msg-1", "old@example.com")
		require.NoError(t, err)
		assert.Empty(t, gotContact)
		assert.Empty(t, gotList)
	})

	t.Run("query error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), workspaceID).Return(db, nil)
		mock.ExpectQuery(query).WillReturnError(errors.New("connection reset"))

		_, _, err := repo.GetRenamedRecipient(ctx, workspaceID, "msg-1", "old@example.com")
		require.ErrorContains(t, err, "connection reset")
	})

	t.Run("workspace connection error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), workspaceID).Return(nil, errors.New("connection error"))

		_, _, err := repo.GetRenamedRecipient(ctx, workspaceID, "msg-1", "old@example.com")
		require.ErrorContains(t, err, "failed to get workspace connection")
	})
}

func TestMessageHistoryRepository_WasSentForList(t *testing.T) {
	mockWorkspaceRepo, repo, mock, db, cleanup := setupMessageHistoryTest(t)
	defer cleanup()

	ctx := context.Background()
	workspaceID := "workspace-123"
	query := `SELECT EXISTS \(\s*SELECT 1 FROM message_history mh\s+` +
		`LEFT JOIN automations a ON a\.id = mh\.automation_id AND mh\.list_id IS NULL\s+` +
		`WHERE mh\.id = \$1 AND mh\.contact_email = \$2 AND COALESCE\(mh\.list_id, a\.list_id\) = \$3\s*\)`

	for _, sent := range []bool{true, false} {
		t.Run(fmt.Sprintf("returns %v", sent), func(t *testing.T) {
			mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), workspaceID).Return(db, nil)
			mock.ExpectQuery(query).
				WithArgs("msg-1", "test@example.com", "list-1").
				WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(sent))

			got, err := repo.WasSentForList(ctx, workspaceID, "msg-1", "test@example.com", "list-1")
			require.NoError(t, err)
			assert.Equal(t, sent, got)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}

	t.Run("query error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), workspaceID).Return(db, nil)
		mock.ExpectQuery(query).
			WithArgs("msg-1", "test@example.com", "list-1").
			WillReturnError(errors.New("connection reset"))

		got, err := repo.WasSentForList(ctx, workspaceID, "msg-1", "test@example.com", "list-1")
		require.Error(t, err)
		assert.False(t, got)
		assert.Contains(t, err.Error(), "connection reset")
	})

	t.Run("workspace connection error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), workspaceID).Return(nil, errors.New("connection error"))

		got, err := repo.WasSentForList(ctx, workspaceID, "msg-1", "test@example.com", "list-1")
		require.Error(t, err)
		assert.False(t, got)
		assert.Contains(t, err.Error(), "failed to get workspace connection")
	})
}

// HasRecentForTemplate spaces the double opt-in confirmation's resends: it must count only
// sends of that template to that address since the given instant, and leave out a send that
// failed so that the next attempt goes out. The behaviour against real rows is covered by
// TestDoubleOptInResendIsSpaced in tests/integration.
func TestMessageHistoryRepository_HasRecentForTemplate(t *testing.T) {
	mockWorkspaceRepo, repo, mock, db, cleanup := setupMessageHistoryTest(t)
	defer cleanup()

	ctx := context.Background()
	workspaceID := "workspace-123"
	since := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	query := `SELECT EXISTS \(\s*SELECT 1 FROM message_history\s+` +
		`WHERE contact_email = \$1 AND template_id = \$2 AND created_at >= \$3 AND failed_at IS NULL\s*\)`

	for _, recent := range []bool{true, false} {
		t.Run(fmt.Sprintf("returns %v", recent), func(t *testing.T) {
			mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), workspaceID).Return(db, nil)
			mock.ExpectQuery(query).
				WithArgs("test@example.com", "tpl-doi", since).
				WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(recent))

			got, err := repo.HasRecentForTemplate(ctx, workspaceID, "test@example.com", "tpl-doi", since)
			require.NoError(t, err)
			assert.Equal(t, recent, got)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}

	t.Run("query error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), workspaceID).Return(db, nil)
		mock.ExpectQuery(query).
			WithArgs("test@example.com", "tpl-doi", since).
			WillReturnError(errors.New("connection reset"))

		got, err := repo.HasRecentForTemplate(ctx, workspaceID, "test@example.com", "tpl-doi", since)
		require.Error(t, err)
		assert.False(t, got)
		assert.Contains(t, err.Error(), "connection reset")
	})

	t.Run("workspace connection error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), workspaceID).Return(nil, errors.New("connection error"))

		got, err := repo.HasRecentForTemplate(ctx, workspaceID, "test@example.com", "tpl-doi", since)
		require.Error(t, err)
		assert.False(t, got)
		assert.Contains(t, err.Error(), "failed to get workspace connection")
	})
}

// GetRecipientAndList reads the list an email was sent for as WasSentForList does: the list
// stored on the message, or, for an older automation message stored without one, the
// automation's current list. The behaviour against real rows is covered by
// TestMailjetUnsubscribeWebhook in tests/integration.
func TestMessageHistoryRepository_GetRecipientAndList(t *testing.T) {
	mockWorkspaceRepo, repo, mock, db, cleanup := setupMessageHistoryTest(t)
	defer cleanup()

	ctx := context.Background()
	workspaceID := "workspace-123"
	query := regexp.QuoteMeta(`SELECT mh.contact_email, COALESCE(mh.list_id, a.list_id) FROM message_history mh ` +
		`LEFT JOIN automations a ON a.id = mh.automation_id AND mh.list_id IS NULL WHERE mh.id = $1`)

	t.Run("a message sent for a list", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), workspaceID).Return(db, nil)
		mock.ExpectQuery(query).WithArgs("msg-1").
			WillReturnRows(sqlmock.NewRows([]string{"contact_email", "list_id"}).AddRow("test@example.com", "list-1"))

		message, err := repo.GetRecipientAndList(ctx, workspaceID, "msg-1")
		require.NoError(t, err)
		require.NotNil(t, message)
		assert.Equal(t, "msg-1", message.ID)
		assert.Equal(t, "test@example.com", message.ContactEmail)
		require.NotNil(t, message.ListID)
		assert.Equal(t, "list-1", *message.ListID)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("a message sent for no list", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), workspaceID).Return(db, nil)
		mock.ExpectQuery(query).WithArgs("msg-2").
			WillReturnRows(sqlmock.NewRows([]string{"contact_email", "list_id"}).AddRow("test@example.com", nil))

		message, err := repo.GetRecipientAndList(ctx, workspaceID, "msg-2")
		require.NoError(t, err)
		require.NotNil(t, message)
		assert.Equal(t, "test@example.com", message.ContactEmail)
		assert.Nil(t, message.ListID)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("no such message: nil, no error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), workspaceID).Return(db, nil)
		mock.ExpectQuery(query).WithArgs("missing").
			WillReturnRows(sqlmock.NewRows([]string{"contact_email", "list_id"}))

		message, err := repo.GetRecipientAndList(ctx, workspaceID, "missing")
		require.NoError(t, err)
		assert.Nil(t, message)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("query error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), workspaceID).Return(db, nil)
		mock.ExpectQuery(query).WithArgs("msg-1").WillReturnError(errors.New("connection reset"))

		message, err := repo.GetRecipientAndList(ctx, workspaceID, "msg-1")
		require.Error(t, err)
		assert.Nil(t, message)
		assert.Contains(t, err.Error(), "connection reset")
	})

	t.Run("workspace connection error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), workspaceID).Return(nil, errors.New("connection error"))

		message, err := repo.GetRecipientAndList(ctx, workspaceID, "msg-1")
		require.Error(t, err)
		assert.Nil(t, message)
		assert.Contains(t, err.Error(), "failed to get workspace connection")
	})
}

func TestMessageHistoryRepository_GetRecipients(t *testing.T) {
	mockWorkspaceRepo, repo, mock, db, cleanup := setupMessageHistoryTest(t)
	defer cleanup()

	ctx := context.Background()
	workspaceID := "workspace-123"
	query := regexp.QuoteMeta(`SELECT id, contact_email FROM message_history WHERE id = ANY($1) AND contact_email <> $2`)
	ids := []string{"msg-1", "msg-2", "missing"}

	t.Run("the address of each message found, in one query; ids that name no message are absent", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), workspaceID).Return(db, nil)
		mock.ExpectQuery(query).WithArgs(pq.Array(ids), "DELETED_EMAIL").
			WillReturnRows(sqlmock.NewRows([]string{"id", "contact_email"}).
				AddRow("msg-1", "First@example.com").
				AddRow("msg-2", "second@example.com"))

		recipients, err := repo.GetRecipients(ctx, workspaceID, ids)
		require.NoError(t, err)
		assert.Equal(t, map[string]string{"msg-1": "First@example.com", "msg-2": "second@example.com"}, recipients)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("no ids: an empty map, without reaching the database", func(t *testing.T) {
		recipients, err := repo.GetRecipients(ctx, workspaceID, nil)
		require.NoError(t, err)
		assert.Empty(t, recipients)
	})

	t.Run("workspace connection error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), workspaceID).Return(nil, errors.New("connection error"))

		recipients, err := repo.GetRecipients(ctx, workspaceID, ids)
		require.Error(t, err)
		assert.Nil(t, recipients)
		assert.Contains(t, err.Error(), "failed to get workspace connection")
	})

	t.Run("query error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), workspaceID).Return(db, nil)
		mock.ExpectQuery(query).WithArgs(pq.Array(ids), "DELETED_EMAIL").WillReturnError(errors.New("connection reset"))

		recipients, err := repo.GetRecipients(ctx, workspaceID, ids)
		require.Error(t, err)
		assert.Nil(t, recipients)
		assert.Contains(t, err.Error(), "connection reset")
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("scan error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), workspaceID).Return(db, nil)
		mock.ExpectQuery(query).WithArgs(pq.Array(ids), "DELETED_EMAIL").
			WillReturnRows(sqlmock.NewRows([]string{"id", "contact_email"}).AddRow("msg-1", nil))

		recipients, err := repo.GetRecipients(ctx, workspaceID, ids)
		require.Error(t, err)
		assert.Nil(t, recipients)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("an error while reading the rows", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), workspaceID).Return(db, nil)
		mock.ExpectQuery(query).WithArgs(pq.Array(ids), "DELETED_EMAIL").
			WillReturnRows(sqlmock.NewRows([]string{"id", "contact_email"}).
				AddRow("msg-1", "first@example.com").
				RowError(0, errors.New("row read failed")))

		recipients, err := repo.GetRecipients(ctx, workspaceID, ids)
		require.Error(t, err)
		assert.Nil(t, recipients)
		assert.Contains(t, err.Error(), "row read failed")
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

// Helper function to create string pointers
func stringPtr(s string) *string {
	return &s
}

// TestMessageHistoryRepository_ListMessages_CursorSubSecondPrecision guards the
// broadcast log against silent truncation: bulk sends write many rows inside the
// same wall-clock second, so the emitted cursor must carry the sub-second part of
// created_at. If it is rounded to the second, the next page's
// "WHERE created_at < cursor" skips every remaining row of that second.
func TestMessageHistoryRepository_ListMessages_CursorSubSecondPrecision(t *testing.T) {
	mockWorkspaceRepo, repo, mock, db, cleanup := setupMessageHistoryTest(t)
	defer cleanup()

	ctx := context.Background()
	workspaceID := "workspace-123"

	// Two rows in the same second, as produced by a bulk broadcast insert.
	first := time.Date(2026, 8, 6, 20, 53, 20, 903753000, time.UTC)
	second := time.Date(2026, 8, 6, 20, 53, 20, 760394000, time.UTC)

	mockWorkspaceRepo.EXPECT().
		GetConnection(gomock.Any(), workspaceID).
		Return(db, nil)

	messageDataJSON, _ := json.Marshal(domain.MessageData{Data: map[string]interface{}{"subject": "Bulk"}})

	rows := sqlmock.NewRows([]string{
		"id", "external_id", "contact_email", "broadcast_id", "automation_id", "transactional_notification_id", "list_id", "template_id", "template_version",
		"channel", "status_info", "message_data", "channel_options", "attachments", "sent_at", "delivered_at",
		"failed_at", "opened_at", "clicked_at", "bounced_at", "complained_at",
		"unsubscribed_at", "created_at", "updated_at", "opens_tracked", "clicks_tracked", "contact_id",
	}).
		AddRow("msg-a", nil, "a@example.com", stringPtr("bc-1"), nil, nil, "{}", "template-1", 1,
			"email", nil, messageDataJSON, nil, []byte("[]"), first, nil,
			nil, nil, nil, nil, nil, nil, first, first, nil, nil, nil).
		AddRow("msg-b", nil, "b@example.com", stringPtr("bc-1"), nil, nil, "{}", "template-1", 1,
			"email", nil, messageDataJSON, nil, []byte("[]"), second, nil,
			nil, nil, nil, nil, nil, nil, second, second, nil, nil, nil)

	mock.ExpectQuery(`SELECT .+ FROM message_history ORDER BY created_at DESC, id DESC LIMIT 2`).
		WillReturnRows(rows)

	messages, nextCursor, err := repo.ListMessages(ctx, workspaceID, testSecretKey, domain.MessageListParams{Limit: 1})
	require.NoError(t, err)
	require.Len(t, messages, 1)
	require.NotEmpty(t, nextCursor)

	decoded, err := base64.StdEncoding.DecodeString(nextCursor)
	require.NoError(t, err)
	parts := strings.Split(string(decoded), "~")
	require.Len(t, parts, 2)
	assert.Equal(t, "msg-a", parts[1])

	cursorTime, err := time.Parse(time.RFC3339Nano, parts[0])
	require.NoError(t, err)
	assert.True(t, cursorTime.Equal(first),
		"cursor must preserve sub-second precision: encoded %q, want %s", parts[0], first.Format(time.RFC3339Nano))

	// The round-tripped cursor must still select the older row in the same second.
	assert.True(t, second.Before(cursorTime),
		"row at %s would be skipped by the next page's WHERE created_at < %s",
		second.Format(time.RFC3339Nano), cursorTime.Format(time.RFC3339Nano))
}

func TestMessageHistoryRepository_ListMessages_TransactionalNotificationFilter(t *testing.T) {
	columns := []string{
		"id", "external_id", "contact_email", "broadcast_id", "automation_id", "transactional_notification_id", "list_id", "template_id", "template_version",
		"channel", "status_info", "message_data", "channel_options", "attachments", "sent_at", "delivered_at",
		"failed_at", "opened_at", "clicked_at", "bounced_at", "complained_at",
		"unsubscribed_at", "created_at", "updated_at", "opens_tracked", "clicks_tracked",
	}
	selectSQL := `SELECT id, external_id, contact_email, broadcast_id, automation_id, transactional_notification_id, list_id, template_id, template_version, channel, status_info, message_data, channel_options, attachments, sent_at, delivered_at, failed_at, opened_at, clicked_at, bounced_at, complained_at, unsubscribed_at, created_at, updated_at, opens_tracked, clicks_tracked, contact_id FROM message_history`

	t.Run("adds the condition when set", func(t *testing.T) {
		mockWorkspaceRepo, repo, mock, db, cleanup := setupMessageHistoryTest(t)
		defer cleanup()
		mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace-123").Return(db, nil)

		mock.ExpectQuery(regexp.QuoteMeta(selectSQL + ` WHERE transactional_notification_id = $1 ORDER BY created_at DESC, id DESC LIMIT 21`)).
			WithArgs("password_reset").
			WillReturnRows(sqlmock.NewRows(columns))

		_, _, err := repo.ListMessages(context.Background(), "workspace-123", testSecretKey, domain.MessageListParams{
			Limit:                       20,
			TransactionalNotificationID: "password_reset",
		})
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("combines with is_failed", func(t *testing.T) {
		mockWorkspaceRepo, repo, mock, db, cleanup := setupMessageHistoryTest(t)
		defer cleanup()
		mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace-123").Return(db, nil)

		isFailed := true
		mock.ExpectQuery(regexp.QuoteMeta(selectSQL + ` WHERE transactional_notification_id = $1 AND failed_at IS NOT NULL ORDER BY created_at DESC, id DESC LIMIT 6`)).
			WithArgs("password_reset").
			WillReturnRows(sqlmock.NewRows(columns))

		_, _, err := repo.ListMessages(context.Background(), "workspace-123", testSecretKey, domain.MessageListParams{
			Limit:                       5,
			TransactionalNotificationID: "password_reset",
			IsFailed:                    &isFailed,
		})
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("no condition when empty", func(t *testing.T) {
		mockWorkspaceRepo, repo, mock, db, cleanup := setupMessageHistoryTest(t)
		defer cleanup()
		mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace-123").Return(db, nil)

		mock.ExpectQuery(regexp.QuoteMeta(selectSQL + ` ORDER BY created_at DESC, id DESC LIMIT 21`)).
			WillReturnRows(sqlmock.NewRows(columns))

		_, _, err := repo.ListMessages(context.Background(), "workspace-123", testSecretKey, domain.MessageListParams{Limit: 20})
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestMessageHistoryRepository_ListMessages_AutomationFilter(t *testing.T) {
	columns := []string{
		"id", "external_id", "contact_email", "broadcast_id", "automation_id", "transactional_notification_id", "list_id", "template_id", "template_version",
		"channel", "status_info", "message_data", "channel_options", "attachments", "sent_at", "delivered_at",
		"failed_at", "opened_at", "clicked_at", "bounced_at", "complained_at",
		"unsubscribed_at", "created_at", "updated_at", "opens_tracked", "clicks_tracked",
	}
	selectSQL := `SELECT id, external_id, contact_email, broadcast_id, automation_id, transactional_notification_id, list_id, template_id, template_version, channel, status_info, message_data, channel_options, attachments, sent_at, delivered_at, failed_at, opened_at, clicked_at, bounced_at, complained_at, unsubscribed_at, created_at, updated_at, opens_tracked, clicks_tracked, contact_id FROM message_history`

	t.Run("adds the condition when set", func(t *testing.T) {
		mockWorkspaceRepo, repo, mock, db, cleanup := setupMessageHistoryTest(t)
		defer cleanup()
		mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace-123").Return(db, nil)

		mock.ExpectQuery(regexp.QuoteMeta(selectSQL+` WHERE automation_id = $1 AND template_id = $2 ORDER BY created_at DESC, id DESC LIMIT 21`)).
			WithArgs("auto-welcome", "tpl-1").
			WillReturnRows(sqlmock.NewRows(columns))

		_, _, err := repo.ListMessages(context.Background(), "workspace-123", testSecretKey, domain.MessageListParams{
			Limit:        20,
			AutomationID: "auto-welcome",
			TemplateID:   "tpl-1",
		})
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("no condition when empty", func(t *testing.T) {
		mockWorkspaceRepo, repo, mock, db, cleanup := setupMessageHistoryTest(t)
		defer cleanup()
		mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace-123").Return(db, nil)

		mock.ExpectQuery(regexp.QuoteMeta(selectSQL + ` ORDER BY created_at DESC, id DESC LIMIT 21`)).
			WillReturnRows(sqlmock.NewRows(columns))

		_, _, err := repo.ListMessages(context.Background(), "workspace-123", testSecretKey, domain.MessageListParams{Limit: 20})
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

// Create and Upsert both write an empty external_id as NULL, so it never meets the unique index.
func TestStoredExternalID(t *testing.T) {
	empty, key := "", "order-1"
	assert.Nil(t, storedExternalID(nil))
	assert.Nil(t, storedExternalID(&empty))
	require.NotNil(t, storedExternalID(&key))
	assert.Equal(t, "order-1", *storedExternalID(&key))
}

func TestMessageHistoryRepository_ListMessages_OrderBy(t *testing.T) {
	mockWorkspaceRepo, repo, mock, db, cleanup := setupMessageHistoryTest(t)
	defer cleanup()

	ctx := context.Background()
	workspaceID := "workspace-123"
	columns := []string{
		"id", "external_id", "contact_email", "broadcast_id", "automation_id", "transactional_notification_id", "list_id", "template_id", "template_version",
		"channel", "status_info", "message_data", "channel_options", "attachments", "sent_at", "delivered_at",
		"failed_at", "opened_at", "clicked_at", "bounced_at", "complained_at",
		"unsubscribed_at", "created_at", "updated_at", "opens_tracked", "clicks_tracked", "contact_id",
	}
	messageDataJSON, _ := json.Marshal(domain.MessageData{Data: map[string]interface{}{"subject": "Bulk"}})
	sent := time.Date(2026, 11, 24, 14, 27, 0, 0, time.UTC)
	// Two opens in the same second, apart by microseconds.
	openedA := time.Date(2026, 11, 24, 15, 2, 7, 903753000, time.UTC)
	openedB := time.Date(2026, 11, 24, 15, 2, 7, 760394000, time.UTC)
	openedRow := func(rows *sqlmock.Rows, id string, opened time.Time) *sqlmock.Rows {
		return rows.AddRow(id, nil, id+"@example.com", stringPtr("bc-1"), nil, nil, "{}", "template-1", 1,
			"email", nil, messageDataJSON, nil, []byte("[]"), sent, sent,
			nil, opened, nil, nil, nil, nil, sent, opened, nil, nil, nil)
	}
	opened := true
	decode := func(t *testing.T, cursor string) []string {
		raw, err := base64.StdEncoding.DecodeString(cursor)
		require.NoError(t, err)
		return strings.Split(string(raw), "~")
	}

	t.Run("every column and direction: rows with the date only, sorted by it then id", func(t *testing.T) {
		for _, column := range domain.MessageOrderColumns {
			for _, order := range []string{"asc", "desc"} {
				if column == "created_at" && order == "desc" {
					continue // the default order, unchanged
				}
				direction := strings.ToUpper(order)
				mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), workspaceID).Return(db, nil)
				mock.ExpectQuery(regexp.QuoteMeta(
					"FROM message_history WHERE broadcast_id = $1 AND " + column + " IS NOT NULL ORDER BY " + column + " " + direction + ", id " + direction + " LIMIT 6",
				)).WithArgs("bc-1").WillReturnRows(sqlmock.NewRows(columns))

				_, _, err := repo.ListMessages(ctx, workspaceID, testSecretKey, domain.MessageListParams{
					Limit: 5, BroadcastID: "bc-1", OrderBy: column, Order: order,
				})
				require.NoError(t, err, column+" "+order)
			}
		}
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("the next cursor carries the order and the date to the microsecond", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), workspaceID).Return(db, nil)
		rows := openedRow(sqlmock.NewRows(columns), "msg-a", openedA)
		rows = openedRow(rows, "msg-b", openedB)
		mock.ExpectQuery(regexp.QuoteMeta("ORDER BY opened_at DESC, id DESC LIMIT 2")).WillReturnRows(rows)

		messages, nextCursor, err := repo.ListMessages(ctx, workspaceID, testSecretKey, domain.MessageListParams{
			Limit: 1, BroadcastID: "bc-1", IsOpened: &opened, OrderBy: "opened_at",
		})
		require.NoError(t, err)
		require.Len(t, messages, 1)
		parts := decode(t, nextCursor)
		require.Len(t, parts, 4)
		assert.Equal(t, "opened_at", parts[0])
		assert.Equal(t, "desc", parts[1])
		assert.Equal(t, "msg-a", parts[3])
		at, err := time.Parse(time.RFC3339Nano, parts[2])
		require.NoError(t, err)
		assert.True(t, at.Equal(openedA), "cursor date %q must keep the microseconds of %s", parts[2], openedA.Format(time.RFC3339Nano))

		// The next page starts past the cursor's row by a (date, id) comparison.
		mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), workspaceID).Return(db, nil)
		mock.ExpectQuery(regexp.QuoteMeta(
			"WHERE broadcast_id = $1 AND opened_at IS NOT NULL AND opened_at IS NOT NULL AND (opened_at, id) < ($2, $3) ORDER BY opened_at DESC, id DESC LIMIT 2",
		)).WithArgs("bc-1", openedA, "msg-a").WillReturnRows(openedRow(sqlmock.NewRows(columns), "msg-b", openedB))

		next, _, err := repo.ListMessages(ctx, workspaceID, testSecretKey, domain.MessageListParams{
			Limit: 1, BroadcastID: "bc-1", IsOpened: &opened, OrderBy: "opened_at", Cursor: nextCursor,
		})
		require.NoError(t, err)
		require.Len(t, next, 1)
		assert.Equal(t, "msg-b", next[0].ID)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("created_at ascending takes the ordered path", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), workspaceID).Return(db, nil)
		rows := openedRow(sqlmock.NewRows(columns), "msg-a", openedA)
		rows = openedRow(rows, "msg-b", openedB)
		mock.ExpectQuery(regexp.QuoteMeta("AND created_at IS NOT NULL ORDER BY created_at ASC, id ASC LIMIT 2")).WillReturnRows(rows)

		_, nextCursor, err := repo.ListMessages(ctx, workspaceID, testSecretKey, domain.MessageListParams{
			Limit: 1, BroadcastID: "bc-1", Order: "asc",
		})
		require.NoError(t, err)
		parts := decode(t, nextCursor)
		require.Len(t, parts, 4)
		assert.Equal(t, []string{"created_at", "asc"}, parts[:2])

		mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), workspaceID).Return(db, nil)
		mock.ExpectQuery(regexp.QuoteMeta("(created_at, id) > ($2, $3) ORDER BY created_at ASC, id ASC")).
			WillReturnRows(sqlmock.NewRows(columns))
		_, _, err = repo.ListMessages(ctx, workspaceID, testSecretKey, domain.MessageListParams{
			Limit: 1, BroadcastID: "bc-1", Order: "asc", Cursor: nextCursor,
		})
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("a cursor of another order is refused before any query", func(t *testing.T) {
		defaultCursor := base64.StdEncoding.EncodeToString([]byte(openedA.Format(time.RFC3339Nano) + "~msg-a"))
		clickedCursor := encodeOrderedCursor("clicked_at", true, openedA, "msg-a")
		openedDesc := encodeOrderedCursor("opened_at", true, openedA, "msg-a")
		cases := map[string]domain.MessageListParams{
			"default cursor with order_by=opened_at":    {Limit: 1, BroadcastID: "bc-1", OrderBy: "opened_at", Cursor: defaultCursor},
			"opened_at cursor without order_by":         {Limit: 1, BroadcastID: "bc-1", Cursor: openedDesc},
			"clicked_at cursor with order_by=opened_at": {Limit: 1, BroadcastID: "bc-1", OrderBy: "opened_at", Cursor: clickedCursor},
			"desc cursor with order=asc":                {Limit: 1, BroadcastID: "bc-1", OrderBy: "opened_at", Order: "asc", Cursor: openedDesc},
		}
		for name, params := range cases {
			mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), workspaceID).Return(db, nil)
			_, _, err := repo.ListMessages(ctx, workspaceID, testSecretKey, params)
			assert.ErrorContains(t, err, "invalid cursor format", name)
			assert.ErrorIs(t, err, domain.ErrInvalidCursor, name)
		}
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("an unknown order_by is refused even without Validate", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), workspaceID).Return(db, nil)
		_, _, err := repo.ListMessages(ctx, workspaceID, testSecretKey, domain.MessageListParams{
			Limit: 1, BroadcastID: "bc-1", OrderBy: "id; drop table message_history",
		})
		assert.ErrorContains(t, err, "invalid order_by")
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

// A message is written with the contact it was sent to, and the statement decides under a
// lock on that contact what a deleted one leaves.
func TestMessageHistoryRepository_WritesTheContactOfAMessage(t *testing.T) {
	const contactID = "0190a1b2-0000-7000-8000-00000000000a"
	writes := map[string]func(repo domain.MessageHistoryRepository, message *domain.MessageHistory) error{
		"Create": func(repo domain.MessageHistoryRepository, message *domain.MessageHistory) error {
			return repo.Create(context.Background(), "workspace-123", testSecretKey, message)
		},
		"Upsert": func(repo domain.MessageHistoryRepository, message *domain.MessageHistory) error {
			return repo.Upsert(context.Background(), "workspace-123", testSecretKey, message)
		},
	}

	for name, write := range writes {
		t.Run(name, func(t *testing.T) {
			mockWorkspaceRepo, repo, mock, db, cleanup := setupMessageHistoryTest(t)
			defer cleanup()
			mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace-123").Return(db, nil)

			message := createSampleMessageHistory()
			id := contactID
			message.ContactID = &id

			args := insertArgsCapturing(&capturedArg{})
			args[2] = message.ContactEmail
			args[27] = &id
			mock.ExpectExec(`INSERT INTO message_history`).WithArgs(args...).WillReturnResult(sqlmock.NewResult(0, 1))

			require.NoError(t, write(repo, message))
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}

	t.Run("the contact is locked until the message is written, and a deleted one leaves an anonymous row", func(t *testing.T) {
		for name, statement := range map[string]string{"insert": insertMessageHistorySQL, "upsert": upsertMessageHistorySQL} {
			assert.Contains(t, statement, `SELECT c.id FROM contacts c WHERE c.id = $28::uuid FOR KEY SHARE`, name)
			assert.Contains(t, statement, `($28::uuid IS NULL OR EXISTS (SELECT 1 FROM recipient)) AS kept`, name)
			assert.Contains(t, statement, `CASE WHEN (SELECT kept FROM written) THEN $3 ELSE '`+redactedContactEmail+`' END`, name)
			assert.Contains(t, statement, `CASE WHEN (SELECT kept FROM written) THEN LEFT($11, 255) END`, name)
			assert.Contains(t, statement, `CASE WHEN (SELECT kept FROM written) THEN $12::jsonb ELSE '{}'::jsonb END`, name)
			assert.Contains(t, statement, `CASE WHEN (SELECT kept FROM written) THEN $13::jsonb END`, name)
			assert.Contains(t, statement, `CASE WHEN (SELECT kept FROM written) THEN $14::jsonb END`, name)
			assert.Contains(t, statement, `(SELECT id FROM recipient)`, name)
		}
		assert.NotContains(t, insertMessageHistorySQL, "ON CONFLICT")
		assert.Contains(t, upsertMessageHistorySQL, "ON CONFLICT (id) DO UPDATE SET")
	})
}

func TestMessageHistoryRepository_ReadsTheContactOfAMessage(t *testing.T) {
	const contactID = "0190a1b2-0000-7000-8000-00000000000a"
	columns := []string{
		"id", "external_id", "contact_email", "broadcast_id", "automation_id", "transactional_notification_id", "list_id", "template_id", "template_version",
		"channel", "status_info", "message_data", "channel_options", "attachments", "sent_at", "delivered_at",
		"failed_at", "opened_at", "clicked_at", "bounced_at", "complained_at",
		"unsubscribed_at", "created_at", "updated_at", "opens_tracked", "clicks_tracked", "contact_id",
	}
	sent := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	row := func(id string, contact interface{}) []driver.Value {
		return []driver.Value{id, nil, id + "@example.com", nil, nil, nil, nil, "template-1", 1,
			"email", nil, []byte(`{}`), nil, []byte("[]"), sent, nil,
			nil, nil, nil, nil, nil, nil, sent, sent, nil, nil, contact}
	}

	t.Run("in a list of messages", func(t *testing.T) {
		mockWorkspaceRepo, repo, mock, db, cleanup := setupMessageHistoryTest(t)
		defer cleanup()
		mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace-123").Return(db, nil)
		mock.ExpectQuery(`SELECT .+, contact_id FROM message_history`).
			WillReturnRows(sqlmock.NewRows(columns).AddRow(row("with", contactID)...).AddRow(row("without", nil)...))

		messages, _, err := repo.ListMessages(context.Background(), "workspace-123", testSecretKey, domain.MessageListParams{Limit: 10})
		require.NoError(t, err)
		require.Len(t, messages, 2)
		require.NotNil(t, messages[0].ContactID)
		assert.Equal(t, contactID, *messages[0].ContactID)
		assert.Nil(t, messages[1].ContactID, "a message to an address that is not a contact names none")
	})

	t.Run("by external id", func(t *testing.T) {
		mockWorkspaceRepo, repo, mock, db, cleanup := setupMessageHistoryTest(t)
		defer cleanup()
		mockWorkspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace-123").Return(db, nil)
		mock.ExpectQuery(`SELECT .+, contact_id\s+FROM message_history WHERE external_id = \$1`).
			WithArgs("order-1").
			WillReturnRows(sqlmock.NewRows(columns).AddRow(row("with", contactID)...))

		message, err := repo.GetByExternalID(context.Background(), "workspace-123", testSecretKey, "order-1")
		require.NoError(t, err)
		require.NotNil(t, message.ContactID)
		assert.Equal(t, contactID, *message.ContactID)
	})
}
