package repository

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Notifuse/notifuse/internal/database/schema"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	"github.com/Notifuse/notifuse/internal/repository/testutil"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewEmailQueueRepository(t *testing.T) {
	repo := NewEmailQueueRepository(nil)
	require.NotNil(t, repo)
}

func TestNewEmailQueueRepositoryWithDB(t *testing.T) {
	db, _, cleanup := testutil.SetupMockDB(t)
	defer cleanup()

	repo := NewEmailQueueRepositoryWithDB(db)
	require.NotNil(t, repo)
}

func TestEmailQueueRepository_Enqueue(t *testing.T) {
	ctx := context.Background()

	t.Run("successfully enqueues single entry", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		entry := &domain.EmailQueueEntry{
			ID:            "entry-123",
			SourceType:    domain.EmailQueueSourceBroadcast,
			SourceID:      "broadcast-456",
			IntegrationID: "integration-789",
			ProviderKind:  domain.EmailProviderKindSMTP,
			ContactEmail:  "test@example.com",
			MessageID:     "msg-001",
			TemplateID:    "tpl-001",
			Payload: domain.EmailQueuePayload{
				FromAddress: "sender@example.com",
				Subject:     "Test Subject",
			},
		}

		mock.ExpectBegin()
		mock.ExpectExec(`INSERT INTO email_queue`).
			WithArgs(
				sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(),
				sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(),
				sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(),
				sqlmock.AnyArg(), sqlmock.AnyArg(),
				nil, // contact_id: the recipient is not a contact
			).
			WillReturnResult(sqlmock.NewResult(1, 1))
		mock.ExpectCommit()

		err := repo.Enqueue(ctx, "workspace-123", []*domain.EmailQueueEntry{entry})
		assert.NoError(t, err)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("handles empty entries slice", func(t *testing.T) {
		db, _, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		err := repo.Enqueue(ctx, "workspace-123", []*domain.EmailQueueEntry{})
		assert.NoError(t, err)
	})

	t.Run("returns error on begin transaction failure", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		entry := &domain.EmailQueueEntry{
			ID:         "entry-123",
			SourceType: domain.EmailQueueSourceBroadcast,
		}

		mock.ExpectBegin().WillReturnError(errors.New("connection error"))

		err := repo.Enqueue(ctx, "workspace-123", []*domain.EmailQueueEntry{entry})
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "failed to begin transaction")
	})

	t.Run("returns error on insert failure", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		entry := &domain.EmailQueueEntry{
			ID:         "entry-123",
			SourceType: domain.EmailQueueSourceBroadcast,
		}

		mock.ExpectBegin()
		mock.ExpectExec(`INSERT INTO email_queue`).
			WillReturnError(errors.New("insert error"))
		mock.ExpectRollback()

		err := repo.Enqueue(ctx, "workspace-123", []*domain.EmailQueueEntry{entry})
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "failed to insert queue entries")
	})

	t.Run("sets default values when not provided", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		// Entry without ID, status, priority, max_attempts
		entry := &domain.EmailQueueEntry{
			SourceType:   domain.EmailQueueSourceAutomation,
			SourceID:     "automation-001",
			ContactEmail: "test@example.com",
		}

		mock.ExpectBegin()
		mock.ExpectExec(`INSERT INTO email_queue`).
			WithArgs(
				sqlmock.AnyArg(), // ID should be generated
				domain.EmailQueueStatusPending,
				domain.EmailQueuePriorityMarketing,
				sqlmock.AnyArg(), sqlmock.AnyArg(),
				sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(),
				sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(),
				3, // max_attempts default
				sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(),
			).
			WillReturnResult(sqlmock.NewResult(1, 1))
		mock.ExpectCommit()

		err := repo.Enqueue(ctx, "workspace-123", []*domain.EmailQueueEntry{entry})
		assert.NoError(t, err)

		// Verify defaults were set on the entry
		assert.NotEmpty(t, entry.ID)
		assert.Equal(t, domain.EmailQueueStatusPending, entry.Status)
		assert.Equal(t, domain.EmailQueuePriorityMarketing, entry.Priority)
		assert.Equal(t, 3, entry.MaxAttempts)
	})

	t.Run("successfully enqueues multiple entries batch", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		entries := []*domain.EmailQueueEntry{
			{ID: "entry-1", SourceType: domain.EmailQueueSourceBroadcast, ContactEmail: "user1@example.com"},
			{ID: "entry-2", SourceType: domain.EmailQueueSourceBroadcast, ContactEmail: "user2@example.com"},
		}

		mock.ExpectBegin()
		mock.ExpectExec(`INSERT INTO email_queue`).
			WillReturnResult(sqlmock.NewResult(2, 2))
		mock.ExpectCommit()

		err := repo.Enqueue(ctx, "workspace-123", entries)
		assert.NoError(t, err)
		assert.NoError(t, mock.ExpectationsWereMet())
	})
}

// emailQueueRowColumns are the columns scanEmailQueueEntry reads, in order.
var emailQueueRowColumns = []string{
	"id", "status", "priority", "source_type", "source_id", "integration_id", "provider_kind",
	"contact_email", "message_id", "template_id", "payload", "attempts", "max_attempts",
	"last_error", "next_retry_at", "created_at", "updated_at", "processed_at", "contact_id",
}

func TestEmailQueueRepository_FetchPendingForIntegration(t *testing.T) {
	ctx := context.Background()

	t.Run("returns the integration's due entries in query order", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		now := time.Now().UTC()
		payloadJSON, _ := json.Marshal(domain.EmailQueuePayload{FromAddress: "sender@example.com"})

		rows := sqlmock.NewRows(emailQueueRowColumns).AddRow(
			"entry-1", "pending", 1, "broadcast", "bcast-1", "integ-1", "smtp",
			"user@example.com", "msg-1", "tpl-1", payloadJSON, 0, 3,
			nil, nil, now, now, nil, nil,
		).AddRow(
			"entry-2", "failed", 5, "automation", "auto-1", "integ-1", "smtp",
			"user2@example.com", "msg-2", "tpl-2", payloadJSON, 1, 3,
			"timeout", now, now, now, nil, nil,
		)

		mock.ExpectQuery(`SELECT .+ FROM email_queue WHERE id IN`).
			WithArgs("integ-1", 10).
			WillReturnRows(rows)

		entries, err := repo.FetchPendingForIntegration(ctx, "workspace-123", "integ-1", 10)
		require.NoError(t, err)
		require.Len(t, entries, 2)
		assert.Equal(t, "entry-1", entries[0].ID)
		assert.Equal(t, "entry-2", entries[1].ID)
		require.NotNil(t, entries[1].LastError)
		assert.Equal(t, "timeout", *entries[1].LastError)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("filters and limits each eligibility branch on the integration, then orders and locks", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		// One ORDER BY ... LIMIT per branch is what lets each branch walk its own
		// index; ORed together the three made PostgreSQL sort the whole backlog. The
		// outer WHERE repeats the conditions, which PostgreSQL rechecks against a row
		// another instance changed while the statement ran.
		mock.ExpectQuery(`(?s)WHERE id IN \(`+
			`\s*\(SELECT id FROM email_queue\s+WHERE \(integration_id = \$1\) AND \(status = 'pending' AND attempts < max_attempts AND \(next_retry_at IS NULL OR next_retry_at <= NOW\(\)\)\)\s+ORDER BY priority ASC, created_at ASC\s+LIMIT \$2\)`+
			`\s*UNION ALL\s*\(SELECT id FROM email_queue\s+WHERE \(integration_id = \$1\) AND \(status = 'failed' AND attempts < max_attempts AND next_retry_at <= NOW\(\)\)\s+ORDER BY priority ASC, created_at ASC\s+LIMIT \$2\)`+
			`\s*UNION ALL\s*\(SELECT id FROM email_queue\s+WHERE \(integration_id = \$1\) AND \(status = 'processing' AND updated_at < NOW\(\) - INTERVAL '2 minutes'\)\s+ORDER BY priority ASC, created_at ASC\s+LIMIT \$2\)`+
			`\s*\)\s*AND \(integration_id = \$1\) AND \(`+
			`\(status = 'pending' AND attempts < max_attempts AND \(next_retry_at IS NULL OR next_retry_at <= NOW\(\)\)\)`+
			`\s+OR \(status = 'failed' AND attempts < max_attempts AND next_retry_at <= NOW\(\)\)`+
			`\s+OR \(status = 'processing' AND updated_at < NOW\(\) - INTERVAL '2 minutes'\)\)`+
			`\s*ORDER BY priority ASC, created_at ASC\s+LIMIT \$2\s+FOR UPDATE SKIP LOCKED`).
			WithArgs("integ-1", 120).
			WillReturnRows(sqlmock.NewRows(emailQueueRowColumns))

		entries, err := repo.FetchPendingForIntegration(ctx, "workspace-123", "integ-1", 120)
		require.NoError(t, err)
		assert.Empty(t, entries)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("includes entries stuck in processing", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		stuckTime := time.Now().UTC().Add(-3 * time.Minute)
		payloadJSON, _ := json.Marshal(domain.EmailQueuePayload{FromAddress: "sender@example.com"})

		mock.ExpectQuery(`SELECT .+ FROM email_queue WHERE id IN`).
			WithArgs("integ-1", 10).
			WillReturnRows(sqlmock.NewRows(emailQueueRowColumns).AddRow(
				"stuck-entry", "processing", 1, "broadcast", "bcast-1", "integ-1", "smtp",
				"user@example.com", "msg-1", "tpl-1", payloadJSON, 1, 3,
				"previous error", nil, stuckTime, stuckTime, nil, nil,
			))

		entries, err := repo.FetchPendingForIntegration(ctx, "workspace-123", "integ-1", 10)
		require.NoError(t, err)
		require.Len(t, entries, 1)
		assert.Equal(t, domain.EmailQueueStatusProcessing, entries[0].Status)
	})

	t.Run("wraps a query error", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		mock.ExpectQuery(`SELECT .+ FROM email_queue WHERE id IN`).
			WithArgs("integ-1", 10).
			WillReturnError(errors.New("database error"))

		entries, err := repo.FetchPendingForIntegration(ctx, "workspace-123", "integ-1", 10)
		assert.Error(t, err)
		assert.Nil(t, entries)
		assert.Contains(t, err.Error(), "failed to query pending emails")
	})

	t.Run("wraps a scan error", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		now := time.Now().UTC()
		mock.ExpectQuery(`SELECT .+ FROM email_queue WHERE id IN`).
			WithArgs("integ-1", 10).
			WillReturnRows(sqlmock.NewRows(emailQueueRowColumns).AddRow(
				"entry-1", "pending", 1, "broadcast", "bcast-1", "integ-1", "smtp",
				"user@example.com", "msg-1", "tpl-1", []byte("not json"), 0, 3,
				nil, nil, now, now, nil, nil,
			))

		entries, err := repo.FetchPendingForIntegration(ctx, "workspace-123", "integ-1", 10)
		assert.Error(t, err)
		assert.Nil(t, entries)
		assert.Contains(t, err.Error(), "failed to unmarshal payload")
	})

	t.Run("wraps an iteration error", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		now := time.Now().UTC()
		payloadJSON, _ := json.Marshal(domain.EmailQueuePayload{})
		mock.ExpectQuery(`SELECT .+ FROM email_queue WHERE id IN`).
			WithArgs("integ-1", 10).
			WillReturnRows(sqlmock.NewRows(emailQueueRowColumns).AddRow(
				"entry-1", "pending", 1, "broadcast", "bcast-1", "integ-1", "smtp",
				"user@example.com", "msg-1", "tpl-1", payloadJSON, 0, 3,
				nil, nil, now, now, nil, nil,
			).RowError(0, errors.New("connection reset")))

		entries, err := repo.FetchPendingForIntegration(ctx, "workspace-123", "integ-1", 10)
		assert.Error(t, err)
		assert.Nil(t, entries)
		assert.Contains(t, err.Error(), "error iterating rows")
	})
}

func TestEmailQueueRepository_FetchPendingOrphans(t *testing.T) {
	ctx := context.Background()

	t.Run("excludes the listed integrations, sent as one array", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		now := time.Now().UTC()
		payloadJSON, _ := json.Marshal(domain.EmailQueuePayload{})

		// The same branches as a lane's fetch: ORed in one WHERE, a large backlog of a
		// deleted integration made PostgreSQL sort all of it on every pass.
		mock.ExpectQuery(`(?s)FROM email_queue\s+WHERE id IN \(`+
			`\s*\(SELECT id FROM email_queue\s+WHERE \(integration_id <> ALL\(\$1\)\) AND \(status = 'pending' AND attempts < max_attempts AND \(next_retry_at IS NULL OR next_retry_at <= NOW\(\)\)\)\s+ORDER BY priority ASC, created_at ASC\s+LIMIT \$2\)`+
			`\s*UNION ALL\s*\(SELECT id FROM email_queue\s+WHERE \(integration_id <> ALL\(\$1\)\) AND \(status = 'failed' AND attempts < max_attempts AND next_retry_at <= NOW\(\)\)\s+ORDER BY priority ASC, created_at ASC\s+LIMIT \$2\)`+
			`\s*UNION ALL\s*\(SELECT id FROM email_queue\s+WHERE \(integration_id <> ALL\(\$1\)\) AND \(status = 'processing' AND updated_at < NOW\(\) - INTERVAL '2 minutes'\)\s+ORDER BY priority ASC, created_at ASC\s+LIMIT \$2\)`+
			`\s*\)\s*AND \(integration_id <> ALL\(\$1\)\) AND \(`+
			`\(status = 'pending' AND attempts < max_attempts AND \(next_retry_at IS NULL OR next_retry_at <= NOW\(\)\)\)`+
			`\s+OR \(status = 'failed' AND attempts < max_attempts AND next_retry_at <= NOW\(\)\)`+
			`\s+OR \(status = 'processing' AND updated_at < NOW\(\) - INTERVAL '2 minutes'\)\)`+
			`\s*ORDER BY priority ASC, created_at ASC\s+LIMIT \$2\s+FOR UPDATE SKIP LOCKED`).
			WithArgs(`{"integ-1","integ-2"}`, 50).
			WillReturnRows(sqlmock.NewRows(emailQueueRowColumns).AddRow(
				"orphan-1", "pending", 5, "broadcast", "bcast-1", "deleted-integ", "ses",
				"user@example.com", "msg-1", "tpl-1", payloadJSON, 0, 3,
				nil, nil, now, now, nil, nil,
			))

		entries, err := repo.FetchPendingOrphans(ctx, "workspace-123", []string{"integ-1", "integ-2"}, 50)
		require.NoError(t, err)
		require.Len(t, entries, 1)
		assert.Equal(t, "deleted-integ", entries[0].IntegrationID)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("sends no integration as an empty array, not NULL, so every due row matches", func(t *testing.T) {
		// pq.Array(nil) is NULL, and integration_id <> ALL(NULL) matches nothing:
		// a workspace whose email integrations were all deleted would keep its
		// rows forever.
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		mock.ExpectQuery(`WHERE \(integration_id <> ALL\(\$1\)\)`).
			WithArgs(`{}`, 50).
			WillReturnRows(sqlmock.NewRows(emailQueueRowColumns))

		_, err := repo.FetchPendingOrphans(ctx, "workspace-123", nil, 50)
		require.NoError(t, err)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("wraps a query error", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		mock.ExpectQuery(`WHERE \(integration_id <> ALL\(\$1\)\)`).
			WillReturnError(errors.New("database error"))

		entries, err := repo.FetchPendingOrphans(ctx, "workspace-123", []string{"integ-1"}, 50)
		assert.Error(t, err)
		assert.Nil(t, entries)
		assert.Contains(t, err.Error(), "failed to query orphaned emails")
	})
}

func TestEmailQueueRepository_MarkAsProcessing(t *testing.T) {
	ctx := context.Background()

	t.Run("successfully marks pending entry as processing", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		mock.ExpectExec(`UPDATE email_queue SET status = 'processing'`).
			WithArgs("entry-123").
			WillReturnResult(sqlmock.NewResult(0, 1))

		err := repo.MarkAsProcessing(ctx, "workspace-123", "entry-123")
		assert.NoError(t, err)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("returns error if entry not found", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		mock.ExpectExec(`UPDATE email_queue SET status = 'processing'`).
			WithArgs("nonexistent").
			WillReturnResult(sqlmock.NewResult(0, 0))

		err := repo.MarkAsProcessing(ctx, "workspace-123", "nonexistent")
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "email not found, already processing, or not due")
	})

	t.Run("handles database error", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		mock.ExpectExec(`UPDATE email_queue SET status = 'processing'`).
			WithArgs("entry-123").
			WillReturnError(errors.New("database error"))

		err := repo.MarkAsProcessing(ctx, "workspace-123", "entry-123")
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "failed to mark email as processing")
	})
}

func TestEmailQueueRepository_MarkAsSent(t *testing.T) {
	ctx := context.Background()

	t.Run("successfully deletes entry after send", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		mock.ExpectExec(`DELETE FROM email_queue WHERE id = \$1`).
			WithArgs("entry-123").
			WillReturnResult(sqlmock.NewResult(0, 1))

		err := repo.MarkAsSent(ctx, "workspace-123", "entry-123")
		assert.NoError(t, err)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("handles database error", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		mock.ExpectExec(`DELETE FROM email_queue WHERE id = \$1`).
			WithArgs("entry-123").
			WillReturnError(errors.New("database error"))

		err := repo.MarkAsSent(ctx, "workspace-123", "entry-123")
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "failed to delete sent email")
	})
}

func TestEmailQueueRepository_MarkAsFailed(t *testing.T) {
	ctx := context.Background()

	t.Run("marks as failed with error message and retry time", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		nextRetry := time.Now().Add(time.Minute)

		mock.ExpectExec(`UPDATE email_queue SET status = 'failed'`).
			WithArgs("entry-123", sqlmock.AnyArg(), "send failed", &nextRetry).
			WillReturnResult(sqlmock.NewResult(0, 1))

		err := repo.MarkAsFailed(ctx, "workspace-123", "entry-123", "send failed", &nextRetry)
		assert.NoError(t, err)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("handles nil nextRetryAt", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		mock.ExpectExec(`UPDATE email_queue SET status = 'failed'`).
			WithArgs("entry-123", sqlmock.AnyArg(), "permanent failure", nil).
			WillReturnResult(sqlmock.NewResult(0, 1))

		err := repo.MarkAsFailed(ctx, "workspace-123", "entry-123", "permanent failure", nil)
		assert.NoError(t, err)
	})

	t.Run("handles database error", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		mock.ExpectExec(`UPDATE email_queue SET status = 'failed'`).
			WillReturnError(errors.New("database error"))

		err := repo.MarkAsFailed(ctx, "workspace-123", "entry-123", "error", nil)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "failed to mark email as failed")
	})
}

func TestEmailQueueRepository_ReleaseThrottled(t *testing.T) {
	ctx := context.Background()

	t.Run("puts a processing row back to pending and gives back its attempt", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		mock.ExpectExec(regexp.QuoteMeta(releaseThrottledSQL)).
			WithArgs("entry-123", "SES error: Throttling: Maximum sending rate exceeded.").
			WillReturnResult(sqlmock.NewResult(0, 1))

		err := repo.ReleaseThrottled(ctx, "workspace-123", "entry-123", "SES error: Throttling: Maximum sending rate exceeded.")
		assert.NoError(t, err)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("a row no longer processing is left alone without an error", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		mock.ExpectExec(regexp.QuoteMeta(releaseThrottledSQL)).
			WithArgs("entry-123", "throttled").
			WillReturnResult(sqlmock.NewResult(0, 0))

		assert.NoError(t, repo.ReleaseThrottled(ctx, "workspace-123", "entry-123", "throttled"))
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("handles database error", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		mock.ExpectExec(regexp.QuoteMeta(releaseThrottledSQL)).
			WillReturnError(errors.New("database error"))

		err := repo.ReleaseThrottled(ctx, "workspace-123", "entry-123", "throttled")
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "failed to release throttled email")
	})
}

func TestEmailQueueRepository_Delete(t *testing.T) {
	ctx := context.Background()

	t.Run("successfully deletes entry", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		mock.ExpectExec(`DELETE FROM email_queue WHERE id = \$1`).
			WithArgs("entry-123").
			WillReturnResult(sqlmock.NewResult(0, 1))

		err := repo.Delete(ctx, "workspace-123", "entry-123")
		assert.NoError(t, err)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("handles database error", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		mock.ExpectExec(`DELETE FROM email_queue WHERE id = \$1`).
			WithArgs("entry-123").
			WillReturnError(errors.New("database error"))

		err := repo.Delete(ctx, "workspace-123", "entry-123")
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "failed to delete queue entry")
	})
}

func TestEmailQueueRepository_GetStats(t *testing.T) {
	ctx := context.Background()

	t.Run("returns correct counts by status", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		// Queue stats (no "sent" column - sent entries are deleted immediately)
		mock.ExpectQuery(`SELECT .+ FROM email_queue`).
			WillReturnRows(sqlmock.NewRows([]string{"pending", "processing", "failed"}).
				AddRow(10, 5, 3))

		stats, err := repo.GetStats(ctx, "workspace-123")
		require.NoError(t, err)
		assert.Equal(t, int64(10), stats.Pending)
		assert.Equal(t, int64(5), stats.Processing)
		assert.Equal(t, int64(3), stats.Failed)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("handles database error", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		mock.ExpectQuery(`SELECT .+ FROM email_queue`).
			WillReturnError(errors.New("database error"))

		stats, err := repo.GetStats(ctx, "workspace-123")
		assert.Error(t, err)
		assert.Nil(t, stats)
	})
}

func TestEmailQueueRepository_GetBySourceID(t *testing.T) {
	ctx := context.Background()

	t.Run("returns entries for broadcast source", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		now := time.Now().UTC()
		payload := domain.EmailQueuePayload{FromAddress: "sender@example.com"}
		payloadJSON, _ := json.Marshal(payload)

		rows := sqlmock.NewRows([]string{
			"id", "status", "priority", "source_type", "source_id", "integration_id", "provider_kind",
			"contact_email", "message_id", "template_id", "payload", "attempts", "max_attempts",
			"last_error", "next_retry_at", "created_at", "updated_at", "processed_at", "contact_id",
		}).AddRow(
			"entry-1", "pending", 5, "broadcast", "bcast-123", "integ-1", "smtp",
			"user@example.com", "msg-1", "tpl-1", payloadJSON, 0, 3,
			nil, nil, now, now, nil,
			nil, // contact_id
		)

		mock.ExpectQuery(`SELECT .+ FROM email_queue WHERE source_type = \$1 AND source_id = \$2`).
			WithArgs(domain.EmailQueueSourceBroadcast, "bcast-123").
			WillReturnRows(rows)

		entries, err := repo.GetBySourceID(ctx, "workspace-123", domain.EmailQueueSourceBroadcast, "bcast-123")
		require.NoError(t, err)
		assert.Len(t, entries, 1)
		assert.Equal(t, "entry-1", entries[0].ID)
	})

	t.Run("returns empty for unknown source", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		rows := sqlmock.NewRows([]string{
			"id", "status", "priority", "source_type", "source_id", "integration_id", "provider_kind",
			"contact_email", "message_id", "template_id", "payload", "attempts", "max_attempts",
			"last_error", "next_retry_at", "created_at", "updated_at", "processed_at", "contact_id",
		})

		mock.ExpectQuery(`SELECT .+ FROM email_queue WHERE source_type = \$1 AND source_id = \$2`).
			WithArgs(domain.EmailQueueSourceBroadcast, "nonexistent").
			WillReturnRows(rows)

		entries, err := repo.GetBySourceID(ctx, "workspace-123", domain.EmailQueueSourceBroadcast, "nonexistent")
		require.NoError(t, err)
		assert.Empty(t, entries)
	})
}

func TestEmailQueueRepository_CountBySourceAndStatus(t *testing.T) {
	ctx := context.Background()

	t.Run("counts correctly by source and status", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		mock.ExpectQuery(`SELECT COUNT\(\*\) FROM email_queue WHERE source_type = \$1 AND source_id = \$2 AND status = \$3`).
			WithArgs(domain.EmailQueueSourceBroadcast, "bcast-123", domain.EmailQueueStatusPending).
			WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(42))

		count, err := repo.CountBySourceAndStatus(ctx, "workspace-123", domain.EmailQueueSourceBroadcast, "bcast-123", domain.EmailQueueStatusPending)
		require.NoError(t, err)
		assert.Equal(t, int64(42), count)
	})

	t.Run("handles database error", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		mock.ExpectQuery(`SELECT COUNT\(\*\)`).
			WillReturnError(errors.New("database error"))

		count, err := repo.CountBySourceAndStatus(ctx, "workspace-123", domain.EmailQueueSourceBroadcast, "bcast-123", domain.EmailQueueStatusPending)
		assert.Error(t, err)
		assert.Equal(t, int64(0), count)
	})
}

// Note: CleanupSent test removed - sent entries are now deleted immediately
// so there's no need for a cleanup operation

func TestEmailQueueRepository_EnqueueTx(t *testing.T) {
	ctx := context.Background()

	t.Run("enqueues within existing transaction", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db).(*EmailQueueRepository)

		entry := &domain.EmailQueueEntry{
			ID:           "entry-123",
			SourceType:   domain.EmailQueueSourceAutomation,
			ContactEmail: "test@example.com",
		}

		mock.ExpectBegin()
		tx, err := db.BeginTx(ctx, nil)
		require.NoError(t, err)

		mock.ExpectExec(`INSERT INTO email_queue`).
			WillReturnResult(sqlmock.NewResult(1, 1))

		err = repo.EnqueueTx(ctx, tx, []*domain.EmailQueueEntry{entry})
		assert.NoError(t, err)
	})

	t.Run("handles empty entries in transaction", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db).(*EmailQueueRepository)

		mock.ExpectBegin()
		tx, err := db.BeginTx(ctx, nil)
		require.NoError(t, err)

		err = repo.EnqueueTx(ctx, tx, []*domain.EmailQueueEntry{})
		assert.NoError(t, err)
	})
}

func TestEmailQueueRepository_MarkAsProcessing_StuckRecovery(t *testing.T) {
	ctx := context.Background()

	t.Run("marks stuck processing entry as processing again", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		// The claim takes a row only while the fetch would return it: due pending or
		// failed rows, and processing rows stuck for over two minutes.
		mock.ExpectExec(`UPDATE email_queue SET status = 'processing'.+ WHERE id = \$1 AND \(` +
			`\(status = 'pending' AND attempts < max_attempts AND \(next_retry_at IS NULL OR next_retry_at <= NOW\(\)\)\)` +
			` OR \(status = 'failed' AND attempts < max_attempts AND next_retry_at <= NOW\(\)\)` +
			` OR \(status = 'processing' AND updated_at < NOW\(\) - INTERVAL '2 minutes'\)\)`).
			WithArgs("stuck-entry").
			WillReturnResult(sqlmock.NewResult(0, 1))

		err := repo.MarkAsProcessing(ctx, "workspace-123", "stuck-entry")
		require.NoError(t, err)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("returns error when entry not found or recently processing", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		// No rows affected - entry is either not found or recently processing
		mock.ExpectExec(`UPDATE email_queue`).
			WithArgs("recent-processing-entry").
			WillReturnResult(sqlmock.NewResult(0, 0))

		err := repo.MarkAsProcessing(ctx, "workspace-123", "recent-processing-entry")
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "not found, already processing, or not due")
	})
}

func TestEmailQueueRepository_PauseBySource(t *testing.T) {
	ctx := context.Background()

	t.Run("pauses pending and failed entries for broadcast", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		mock.ExpectExec(`UPDATE email_queue\s+SET status = 'paused', updated_at = NOW\(\)\s+WHERE source_type = \$1 AND source_id = \$2\s+AND status IN \('pending', 'failed'\)`).
			WithArgs(domain.EmailQueueSourceBroadcast, "broadcast-1").
			WillReturnResult(sqlmock.NewResult(0, 5))

		n, err := repo.PauseBySource(ctx, "workspace-123", domain.EmailQueueSourceBroadcast, "broadcast-1")
		require.NoError(t, err)
		assert.Equal(t, int64(5), n)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("returns zero when no rows match", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		mock.ExpectExec(`UPDATE email_queue`).
			WithArgs(domain.EmailQueueSourceBroadcast, "broadcast-1").
			WillReturnResult(sqlmock.NewResult(0, 0))

		n, err := repo.PauseBySource(ctx, "workspace-123", domain.EmailQueueSourceBroadcast, "broadcast-1")
		require.NoError(t, err)
		assert.Equal(t, int64(0), n)
	})

	t.Run("wraps database error", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		mock.ExpectExec(`UPDATE email_queue`).
			WillReturnError(errors.New("db down"))

		_, err := repo.PauseBySource(ctx, "workspace-123", domain.EmailQueueSourceBroadcast, "broadcast-1")
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "failed to pause queue entries by source")
	})
}

func TestEmailQueueRepository_PauseBySourceTx(t *testing.T) {
	ctx := context.Background()

	t.Run("pauses within existing transaction", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db).(*EmailQueueRepository)

		mock.ExpectBegin()
		tx, err := db.BeginTx(ctx, nil)
		require.NoError(t, err)

		mock.ExpectExec(`UPDATE email_queue\s+SET status = 'paused'`).
			WithArgs(domain.EmailQueueSourceBroadcast, "broadcast-1").
			WillReturnResult(sqlmock.NewResult(0, 3))

		n, err := repo.PauseBySourceTx(ctx, tx, domain.EmailQueueSourceBroadcast, "broadcast-1")
		require.NoError(t, err)
		assert.Equal(t, int64(3), n)
	})
}

func TestEmailQueueRepository_ResumeBySource(t *testing.T) {
	ctx := context.Background()

	t.Run("flips paused to pending and clears next_retry_at", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		mock.ExpectExec(`UPDATE email_queue\s+SET status = 'pending', next_retry_at = NULL, updated_at = NOW\(\)\s+WHERE source_type = \$1 AND source_id = \$2\s+AND status = 'paused'`).
			WithArgs(domain.EmailQueueSourceBroadcast, "broadcast-1").
			WillReturnResult(sqlmock.NewResult(0, 4))

		n, err := repo.ResumeBySource(ctx, "workspace-123", domain.EmailQueueSourceBroadcast, "broadcast-1")
		require.NoError(t, err)
		assert.Equal(t, int64(4), n)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("wraps database error", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		mock.ExpectExec(`UPDATE email_queue`).
			WillReturnError(errors.New("db down"))

		_, err := repo.ResumeBySource(ctx, "workspace-123", domain.EmailQueueSourceBroadcast, "broadcast-1")
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "failed to resume queue entries by source")
	})
}

func TestEmailQueueRepository_ResumeBySourceTx(t *testing.T) {
	ctx := context.Background()

	t.Run("resumes within existing transaction", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db).(*EmailQueueRepository)

		mock.ExpectBegin()
		tx, err := db.BeginTx(ctx, nil)
		require.NoError(t, err)

		mock.ExpectExec(`UPDATE email_queue\s+SET status = 'pending', next_retry_at = NULL`).
			WithArgs(domain.EmailQueueSourceBroadcast, "broadcast-1").
			WillReturnResult(sqlmock.NewResult(0, 2))

		n, err := repo.ResumeBySourceTx(ctx, tx, domain.EmailQueueSourceBroadcast, "broadcast-1")
		require.NoError(t, err)
		assert.Equal(t, int64(2), n)
	})
}

func TestEmailQueueRepository_DeleteBySource(t *testing.T) {
	ctx := context.Background()

	t.Run("deletes pending, failed, and paused; excludes processing", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		mock.ExpectExec(`DELETE FROM email_queue\s+WHERE source_type = \$1 AND source_id = \$2\s+AND status IN \('pending', 'failed', 'paused'\)`).
			WithArgs(domain.EmailQueueSourceBroadcast, "broadcast-1").
			WillReturnResult(sqlmock.NewResult(0, 7))

		n, err := repo.DeleteBySource(ctx, "workspace-123", domain.EmailQueueSourceBroadcast, "broadcast-1")
		require.NoError(t, err)
		assert.Equal(t, int64(7), n)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("wraps database error", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		mock.ExpectExec(`DELETE FROM email_queue`).
			WillReturnError(errors.New("db down"))

		_, err := repo.DeleteBySource(ctx, "workspace-123", domain.EmailQueueSourceBroadcast, "broadcast-1")
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "failed to delete queue entries by source")
	})
}

func TestEmailQueueRepository_DeleteBySourceTx(t *testing.T) {
	ctx := context.Background()

	t.Run("deletes within existing transaction", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db).(*EmailQueueRepository)

		mock.ExpectBegin()
		tx, err := db.BeginTx(ctx, nil)
		require.NoError(t, err)

		mock.ExpectExec(`DELETE FROM email_queue\s+WHERE source_type = \$1 AND source_id = \$2\s+AND status IN \('pending', 'failed', 'paused'\)`).
			WithArgs(domain.EmailQueueSourceBroadcast, "broadcast-1").
			WillReturnResult(sqlmock.NewResult(0, 6))

		n, err := repo.DeleteBySourceTx(ctx, tx, domain.EmailQueueSourceBroadcast, "broadcast-1")
		require.NoError(t, err)
		assert.Equal(t, int64(6), n)
	})
}

func TestEmailQueueRepository_DeleteForContact(t *testing.T) {
	ctx := context.Background()

	t.Run("deletes every queued email the scope reaches, whatever its status", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		// Deliberately unfiltered by status, unlike DeleteBySource. A 'processing'
		// row left behind is reclaimed by the worker's stuck-entry clause after
		// two minutes and sent to the address we were asked to erase.
		condition, args := erasureScopeSQL(erasureScopeGone, "q", "contact_email")
		mock.ExpectExec(`^DELETE FROM email_queue q WHERE ` + condition + `$`).
			WithArgs(args...).
			WillReturnResult(sqlmock.NewResult(0, 3))

		n, err := repo.DeleteForContact(ctx, "workspace-123", erasureScopeGone)
		require.NoError(t, err)
		assert.Equal(t, int64(3), n)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("while the contact exists, a row without a contact id is reached only if the contact holds the address", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		condition, args := erasureScopeSQL(erasureScopeAlive, "q", "contact_email")
		mock.ExpectExec(`^DELETE FROM email_queue q WHERE ` + condition + `$`).
			WithArgs(args...).
			WillReturnResult(sqlmock.NewResult(0, 1))

		n, err := repo.DeleteForContact(ctx, "workspace-123", erasureScopeAlive)
		require.NoError(t, err)
		assert.Equal(t, int64(1), n)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("reports zero when the contact had nothing queued", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		mock.ExpectExec(`DELETE FROM email_queue`).
			WillReturnResult(sqlmock.NewResult(0, 0))

		n, err := repo.DeleteForContact(ctx, "workspace-123", erasureScopeGone)
		require.NoError(t, err)
		assert.Equal(t, int64(0), n)
	})

	t.Run("wraps database error", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		mock.ExpectExec(`DELETE FROM email_queue`).
			WillReturnError(errors.New("db down"))

		_, err := repo.DeleteForContact(ctx, "workspace-123", erasureScopeGone)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "failed to delete queue entries for contact")
	})
}

// TestEmailQueueRepository_GetSourceCounts pins the split that the completion badge
// rests on. What matters and cannot rot silently is the boundary inside 'failed':
// a row with attempts left is still coming back on its own, a row without is inert
// until something revives it deliberately, and only the second kind means a campaign
// gave up on someone. sqlmock does not execute the SQL, so the arithmetic is proved
// by the integration test; this pins the shape and the scan order.
func TestEmailQueueRepository_GetSourceCounts(t *testing.T) {
	ctx := context.Background()

	t.Run("splits failed rows on the attempt budget", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		mock.ExpectQuery(`next_retry_at IS NOT NULL.*next_retry_at IS NULL`).
			WithArgs(domain.EmailQueueSourceBroadcast, "bcast-123").
			WillReturnRows(sqlmock.NewRows([]string{
				"pending", "processing", "paused", "failed_retrying", "failed_terminal",
			}).AddRow(5, 1, 0, 2, 23))

		counts, err := repo.GetSourceCounts(ctx, "workspace-123", domain.EmailQueueSourceBroadcast, "bcast-123")
		require.NoError(t, err)
		assert.Equal(t, int64(5), counts.Pending)
		assert.Equal(t, int64(1), counts.Processing)
		assert.Equal(t, int64(0), counts.Paused)
		assert.Equal(t, int64(2), counts.FailedRetrying)
		assert.Equal(t, int64(23), counts.FailedTerminal)
		assert.Equal(t, int64(8), counts.InFlight(), "a row still retrying has not been given up on")
	})

	t.Run("a source with no rows is finished, not unknown", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		mock.ExpectQuery(`FROM email_queue`).
			WillReturnRows(sqlmock.NewRows([]string{
				"pending", "processing", "paused", "failed_retrying", "failed_terminal",
			}).AddRow(0, 0, 0, 0, 0))

		counts, err := repo.GetSourceCounts(ctx, "workspace-123", domain.EmailQueueSourceBroadcast, "bcast-123")
		require.NoError(t, err)
		assert.Equal(t, int64(0), counts.InFlight())
		assert.Equal(t, int64(0), counts.FailedTerminal)
	})

	t.Run("handles database error", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		mock.ExpectQuery(`FROM email_queue`).WillReturnError(errors.New("database error"))

		counts, err := repo.GetSourceCounts(ctx, "workspace-123", domain.EmailQueueSourceBroadcast, "bcast-123")
		assert.Error(t, err)
		assert.Nil(t, counts)
	})
}

func TestEmailQueueRepository_GetSourceCountsTx(t *testing.T) {
	ctx := context.Background()

	t.Run("counts within the caller's transaction", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		mock.ExpectBegin()
		tx, err := db.BeginTx(ctx, nil)
		require.NoError(t, err)

		mock.ExpectQuery(`next_retry_at IS NOT NULL.*next_retry_at IS NULL`).
			WithArgs(domain.EmailQueueSourceBroadcast, "bcast-123").
			WillReturnRows(sqlmock.NewRows([]string{
				"pending", "processing", "paused", "failed_retrying", "failed_terminal",
			}).AddRow(5, 1, 4, 2, 23))

		counts, err := repo.GetSourceCountsTx(ctx, tx, domain.EmailQueueSourceBroadcast, "bcast-123")
		require.NoError(t, err)
		assert.Equal(t, domain.EmailQueueSourceCounts{Pending: 5, Processing: 1, Paused: 4, FailedRetrying: 2, FailedTerminal: 23}, *counts)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("handles database error", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		mock.ExpectBegin()
		tx, err := db.BeginTx(ctx, nil)
		require.NoError(t, err)

		mock.ExpectQuery(`FROM email_queue`).WillReturnError(errors.New("database error"))

		counts, err := repo.GetSourceCountsTx(ctx, tx, domain.EmailQueueSourceBroadcast, "bcast-123")
		assert.ErrorContains(t, err, "failed to get source counts")
		assert.Nil(t, counts)
	})
}

// TestEmailQueueRepository_TerminalRowsSurvive covers the rows that used to be deleted
// the moment their attempts ran out, taking the recipient's only trace with them.
// Keeping them is what makes a retry possible, but it also arms a trap: pausing a
// broadcast sweeps 'pending' and 'failed' without looking at attempts, and the pending
// branch of the worker's fetch had no attempt guard at all. Both were harmless while a
// terminal row was deleted. Without the guards below, pausing and resuming a broadcast
// would quietly revive every abandoned recipient, and the count behind
// "Completed — N failed" would fall to zero on its own.
func TestEmailQueueRepository_TerminalRowsSurvive(t *testing.T) {
	ctx := context.Background()

	t.Run("MarkAsPermanentlyFailed leaves nothing that would fetch it again", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		// next_retry_at must be cleared, or the row keeps a date that reads as due.
		// processed_at records when it was given up on, which is what the retention
		// sweep filters on.
		mock.ExpectExec(`UPDATE email_queue.*next_retry_at = NULL.*processed_at = NOW\(\)`).
			WithArgs("entry-1", "message rejected with code 452: quota exceeded").
			WillReturnResult(sqlmock.NewResult(0, 1))

		err := repo.MarkAsPermanentlyFailed(ctx, "workspace-123", "entry-1",
			"message rejected with code 452: quota exceeded")
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("PauseBySource leaves a terminal row alone", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		mock.ExpectExec(`UPDATE email_queue.*NOT .status = 'failed' AND next_retry_at IS NULL.`).
			WithArgs(domain.EmailQueueSourceBroadcast, "bcast-123").
			WillReturnResult(sqlmock.NewResult(0, 7))

		paused, err := repo.PauseBySource(ctx, "workspace-123", domain.EmailQueueSourceBroadcast, "bcast-123")
		require.NoError(t, err)
		assert.Equal(t, int64(7), paused)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("both fetches guard the pending branch on attempts too", func(t *testing.T) {
		// The backstop. A terminal row should never reach 'pending', but if anything
		// ever puts it there — a resume, a hand-written UPDATE — the worker must not
		// pick it up and send to someone the campaign already reported as failed.
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		mock.ExpectQuery(`status = 'pending' AND attempts < max_attempts`).
			WithArgs("integ-1", 10).
			WillReturnRows(sqlmock.NewRows(emailQueueRowColumns))
		mock.ExpectQuery(`status = 'pending' AND attempts < max_attempts`).
			WithArgs(`{"integ-1"}`, 10).
			WillReturnRows(sqlmock.NewRows(emailQueueRowColumns))

		_, err := repo.FetchPendingForIntegration(ctx, "workspace-123", "integ-1", 10)
		require.NoError(t, err)
		_, err = repo.FetchPendingOrphans(ctx, "workspace-123", []string{"integ-1"}, 10)
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("ResetTerminallyFailedBySourceTx revives only what was given up on, in the caller's transaction", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		mock.ExpectBegin()
		tx, err := db.BeginTx(ctx, nil)
		require.NoError(t, err)

		// A row still retrying is on its way back by itself; requeueing it would
		// reset an attempt counter mid-flight.
		mock.ExpectExec(`UPDATE email_queue.*attempts = 0.*integration_id = .3.*next_retry_at IS NULL`).
			WithArgs(domain.EmailQueueSourceBroadcast, "bcast-123", "integration-1").
			WillReturnResult(sqlmock.NewResult(0, 23))
		mock.ExpectCommit()

		requeued, err := repo.ResetTerminallyFailedBySourceTx(ctx, tx, domain.EmailQueueSourceBroadcast, "bcast-123", "integration-1")
		require.NoError(t, err)
		assert.Equal(t, int64(23), requeued)
		require.NoError(t, tx.Commit())
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("ResetTerminallyFailedBySourceTx wraps a database error", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		mock.ExpectBegin()
		tx, err := db.BeginTx(ctx, nil)
		require.NoError(t, err)
		mock.ExpectExec(`UPDATE email_queue`).WillReturnError(errors.New("database error"))

		_, err = repo.ResetTerminallyFailedBySourceTx(ctx, tx, domain.EmailQueueSourceBroadcast, "bcast-123", "integration-1")
		assert.EqualError(t, err, "failed to requeue terminally failed entries: database error")
	})

	t.Run("DeleteTerminallyFailedBySourceTx deletes only what was given up on, in the caller's transaction", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		mock.ExpectBegin()
		tx, err := db.BeginTx(ctx, nil)
		require.NoError(t, err)

		mock.ExpectExec(`DELETE FROM email_queue\s+WHERE source_type = \$1 AND source_id = \$2\s+AND status = 'failed' AND next_retry_at IS NULL\s*$`).
			WithArgs(domain.EmailQueueSourceBroadcast, "bcast-123").
			WillReturnResult(sqlmock.NewResult(0, 3))
		mock.ExpectCommit()

		deleted, err := repo.DeleteTerminallyFailedBySourceTx(ctx, tx, domain.EmailQueueSourceBroadcast, "bcast-123")
		require.NoError(t, err)
		assert.Equal(t, int64(3), deleted)
		require.NoError(t, tx.Commit())
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("DeleteTerminallyFailedBySourceTx wraps a database error", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		mock.ExpectBegin()
		tx, err := db.BeginTx(ctx, nil)
		require.NoError(t, err)
		mock.ExpectExec(`DELETE FROM email_queue`).WillReturnError(errors.New("database error"))

		_, err = repo.DeleteTerminallyFailedBySourceTx(ctx, tx, domain.EmailQueueSourceBroadcast, "bcast-123")
		assert.EqualError(t, err, "failed to delete terminally failed entries by source: database error")
	})

	t.Run("DeleteTerminallyFailedOlderThan spares recent and non-terminal rows", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		repo := NewEmailQueueRepositoryWithDB(db)

		mock.ExpectExec(`DELETE FROM email_queue.*next_retry_at IS NULL.*processed_at <`).
			WillReturnResult(sqlmock.NewResult(0, 4))

		deleted, err := repo.DeleteTerminallyFailedOlderThan(ctx, "workspace-123", 7)
		require.NoError(t, err)
		assert.Equal(t, int64(4), deleted)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestEmailQueueRepository_KeepsTheContactOfAnEntry(t *testing.T) {
	ctx := context.Background()
	const contactID = "0190a1b2-0000-7000-8000-00000000000a"

	t.Run("an entry is queued with its contact", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()
		repo := NewEmailQueueRepositoryWithDB(db)

		id := contactID
		entry := &domain.EmailQueueEntry{
			ID: "entry-1", SourceType: domain.EmailQueueSourceBroadcast, SourceID: "bcast-1",
			ContactID: &id, ContactEmail: "user@example.com", MessageID: "msg-1",
		}
		args := make([]driver.Value, 16)
		for i := range args {
			args[i] = sqlmock.AnyArg()
		}
		args[7] = "user@example.com"
		args[15] = &id

		mock.ExpectBegin()
		mock.ExpectExec(`INSERT INTO email_queue \(.+,contact_id\) VALUES`).WithArgs(args...).
			WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectCommit()

		require.NoError(t, repo.Enqueue(ctx, "workspace-123", []*domain.EmailQueueEntry{entry}))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("a fetched entry carries its contact, or none", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()
		repo := NewEmailQueueRepositoryWithDB(db)

		now := time.Now().UTC()
		payloadJSON, _ := json.Marshal(domain.EmailQueuePayload{FromAddress: "sender@example.com"})
		mock.ExpectQuery(`SELECT .+, contact_id\s+FROM email_queue\s+WHERE source_type = \$1 AND source_id = \$2`).
			WithArgs(domain.EmailQueueSourceBroadcast, "bcast-1").
			WillReturnRows(sqlmock.NewRows(emailQueueRowColumns).
				AddRow("entry-1", "pending", 5, "broadcast", "bcast-1", "integ-1", "smtp",
					"user@example.com", "msg-1", "tpl-1", payloadJSON, 0, 3, nil, nil, now, now, nil, contactID).
				AddRow("entry-2", "pending", 5, "broadcast", "bcast-1", "integ-1", "smtp",
					"other@example.com", "msg-2", "tpl-1", payloadJSON, 0, 3, nil, nil, now, now, nil, nil))

		entries, err := repo.GetBySourceID(ctx, "workspace-123", domain.EmailQueueSourceBroadcast, "bcast-1")
		require.NoError(t, err)
		require.Len(t, entries, 2)
		require.NotNil(t, entries[0].ContactID)
		assert.Equal(t, contactID, *entries[0].ContactID)
		assert.Nil(t, entries[1].ContactID)
	})
}

func TestEmailQueueRepository_CheckBeforeSend(t *testing.T) {
	ctx := context.Background()
	contactID := "0190a1b2-0000-7000-8000-00000000000a"
	entry := func(blocking ...domain.ContactListStatus) *domain.EmailQueueEntry {
		return &domain.EmailQueueEntry{ID: "entry-1", ContactID: &contactID, ContactEmail: "user@example.com", MessageID: "msg-1",
			Payload: domain.EmailQueuePayload{ListID: "list-1", BlockingStatuses: blocking}}
	}
	// The row on the list is read whether or not the contact was removed from it, and only
	// the entry is locked.
	const (
		checkSQL = `SELECT q.message_id,\s+EXISTS \(SELECT 1 FROM contacts c WHERE c.id = q.contact_id AND lower\(c.email\) = lower\(q.contact_email\)\),` +
			`\s+COALESCE\(\(SELECT cl.status FROM contact_lists cl WHERE cl.contact_id = q.contact_id AND cl.list_id = \$2\), ''\)` +
			`\s+FROM email_queue q\s+WHERE q.id = \$1 AND q.status = 'processing'\s+FOR UPDATE OF q`
		deleteSQL = `DELETE FROM email_queue WHERE id = \$1`
		emptySQL  = `UPDATE message_history\s+SET message_data = '\{\}'::jsonb, clicked_links = NULL, channel_options = NULL, status_info = NULL, attachments = NULL\s+WHERE id = \$1`
	)
	found := func(holds bool, status string) *sqlmock.Rows {
		return sqlmock.NewRows([]string{"message_id", "holds", "status"}).AddRow("msg-1", holds, status)
	}

	t.Run("an entry without a contact is sent, and nothing is read", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		check, err := NewEmailQueueRepositoryWithDB(db).CheckBeforeSend(ctx, "workspace-123",
			&domain.EmailQueueEntry{ID: "entry-1", ContactEmail: "user@example.com", MessageID: "msg-1"})
		require.NoError(t, err)
		assert.Equal(t, domain.SendCheckSend, check)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("an entry removed or no longer processing is left alone", func(t *testing.T) {
		db, mock, cleanup := testutil.SetupMockDB(t)
		defer cleanup()

		mock.ExpectBegin()
		mock.ExpectQuery(checkSQL).WithArgs("entry-1", "list-1").WillReturnRows(sqlmock.NewRows([]string{"message_id", "holds", "status"}))
		mock.ExpectRollback()

		check, err := NewEmailQueueRepositoryWithDB(db).CheckBeforeSend(ctx, "workspace-123", entry(domain.OptOutContactListStatuses()...))
		require.NoError(t, err)
		assert.Equal(t, domain.SendCheckGone, check)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	statuses := []domain.ContactListStatus{"", "unknown", domain.ContactListStatusActive, domain.ContactListStatusPending,
		domain.ContactListStatusUnsubscribed, domain.ContactListStatusBounced, domain.ContactListStatusComplained}
	blockingSets := map[string][]domain.ContactListStatus{
		"queued before 46.0":     nil,
		"nothing stops it":       {},
		"every opt-out stops it": domain.OptOutContactListStatuses(),
		"unsubscribed are kept":  {domain.ContactListStatusBounced, domain.ContactListStatusComplained},
	}
	for name, blocking := range blockingSets {
		for _, status := range statuses {
			for _, holds := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s, status %q, recipient holds the address %v", name, status, holds), func(t *testing.T) {
					db, mock, cleanup := testutil.SetupMockDB(t)
					defer cleanup()

					want := domain.SendCheckSend
					for _, stop := range blocking {
						if stop == status {
							want = domain.SendCheckOptedOut
						}
					}
					if !holds {
						want = domain.SendCheckRecipientChanged // before the status: its message is emptied
					}
					mock.ExpectBegin()
					mock.ExpectQuery(checkSQL).WithArgs("entry-1", "list-1").WillReturnRows(found(holds, string(status)))
					switch want {
					case domain.SendCheckSend:
						mock.ExpectRollback()
					case domain.SendCheckOptedOut:
						mock.ExpectExec(deleteSQL).WithArgs("entry-1").WillReturnResult(sqlmock.NewResult(0, 1))
						mock.ExpectCommit()
					case domain.SendCheckRecipientChanged:
						mock.ExpectExec(deleteSQL).WithArgs("entry-1").WillReturnResult(sqlmock.NewResult(0, 1))
						// For the transaction only: a session setting would stay on the pooled connection.
						mock.ExpectExec(`SELECT set_config\(\$1, 'on', true\)`).WithArgs(schema.HistoryRedactionGUC).
							WillReturnResult(sqlmock.NewResult(0, 0))
						mock.ExpectExec(emptySQL).WithArgs("msg-1").WillReturnResult(sqlmock.NewResult(0, 1))
						mock.ExpectCommit()
					}

					check, err := NewEmailQueueRepositoryWithDB(db).CheckBeforeSend(ctx, "workspace-123", entry(blocking...))
					require.NoError(t, err)
					assert.Equal(t, want, check)
					require.NoError(t, mock.ExpectationsWereMet())
				})
			}
		}
	}

	t.Run("a failure at any step is returned, and decides nothing", func(t *testing.T) {
		boom := errors.New("boom")
		for failAt, step := range []string{"begin", "read", "delete", "setting", "empty", "commit"} {
			t.Run(step, func(t *testing.T) {
				db, mock, cleanup := testutil.SetupMockDB(t)
				defer cleanup()

				if failAt == 0 {
					mock.ExpectBegin().WillReturnError(boom)
				} else {
					mock.ExpectBegin()
					if failAt == 1 {
						mock.ExpectQuery(checkSQL).WillReturnError(boom)
					} else {
						mock.ExpectQuery(checkSQL).WillReturnRows(found(false, ""))
						for i, statement := range []string{deleteSQL, `SELECT set_config`, emptySQL} {
							if failAt == i+2 {
								mock.ExpectExec(statement).WillReturnError(boom)
								break
							}
							mock.ExpectExec(statement).WillReturnResult(sqlmock.NewResult(0, 1))
						}
					}
					if step == "commit" {
						mock.ExpectCommit().WillReturnError(boom)
					} else {
						mock.ExpectRollback()
					}
				}

				check, err := NewEmailQueueRepositoryWithDB(db).CheckBeforeSend(ctx, "workspace-123", entry())
				require.ErrorIs(t, err, boom)
				assert.Empty(t, check)
				require.NoError(t, mock.ExpectationsWereMet())
			})
		}
	})

	t.Run("no connection to the workspace", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()
		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		workspaceRepo.EXPECT().GetConnection(gomock.Any(), "workspace-123").Return(nil, errors.New("no connection"))

		check, err := NewEmailQueueRepository(workspaceRepo).CheckBeforeSend(ctx, "workspace-123", entry())
		require.Error(t, err)
		assert.Empty(t, check)
	})
}
