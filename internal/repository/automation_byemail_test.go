package repository

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

// GetContactAutomationByContact backs the "is this contact on that journey"
// lookups: not-found is a named, plain error (callers branch on it), the
// latest entry wins (ORDER BY entered_at DESC LIMIT 1 is in the SQL), and
// a corrupt context blob is an error, never a half-empty journey.

const journeyContactID = "0198c0de-0000-7000-8000-00000000000a"

var contactAutomationCols = []string{
	"id", "automation_id", "contact_id", "contact_email", "current_node_id", "status",
	"exit_reason", "entered_at", "scheduled_at", "context", "retry_count",
	"last_error", "last_retry_at", "max_retries",
}

func TestAutomationRepository_GetContactAutomationByContact_Contract(t *testing.T) {
	ctx := context.Background()
	entered := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)

	t.Run("not found names the contact and does not wrap ErrNoRows", func(t *testing.T) {
		_, mock, repo := setupAutomationMock(t)
		mock.ExpectQuery(regexp.QuoteMeta("ORDER BY entered_at DESC")).
			WithArgs("auto-1", "ghost@example.com").
			WillReturnRows(sqlmock.NewRows(contactAutomationCols))

		ca, err := repo.GetContactAutomationByContact(ctx, "ws-1", "auto-1", "ghost@example.com")
		assert.Nil(t, ca)
		var notFound *domain.ErrNotFound
		require.ErrorAs(t, err, &notFound)
		assert.Equal(t, domain.ErrNotFound{Entity: "contact_automation", ID: "ghost@example.com"}, *notFound)
		assert.NotErrorIs(t, err, sql.ErrNoRows)
	})

	t.Run("the row maps verbatim including decoded context", func(t *testing.T) {
		_, mock, repo := setupAutomationMock(t)
		nodeID := "node-9"
		mock.ExpectQuery(regexp.QuoteMeta("FROM contact_automations")).
			WillReturnRows(sqlmock.NewRows(contactAutomationCols).
				AddRow("ca-1", "auto-1", journeyContactID, "a@example.com", nodeID, "active",
					nil, entered, nil, []byte(`{"step":3,"vip":true}`), 2, nil, nil, 5))

		ca, err := repo.GetContactAutomationByContact(ctx, "ws-1", "auto-1", "a@example.com")
		require.NoError(t, err)
		assert.Equal(t, "ca-1", ca.ID)
		assert.Equal(t, domain.ContactAutomationStatusActive, ca.Status)
		require.NotNil(t, ca.CurrentNodeID)
		assert.Equal(t, "node-9", *ca.CurrentNodeID)
		assert.Equal(t, map[string]interface{}{"step": float64(3), "vip": true}, ca.Context)
		assert.Equal(t, 2, ca.RetryCount)
		assert.Equal(t, 5, ca.MaxRetries)
	})

	t.Run("a corrupt context blob is an unmarshal error, not an empty context", func(t *testing.T) {
		_, mock, repo := setupAutomationMock(t)
		mock.ExpectQuery(regexp.QuoteMeta("FROM contact_automations")).
			WillReturnRows(sqlmock.NewRows(contactAutomationCols).
				AddRow("ca-1", "auto-1", journeyContactID, "a@example.com", nil, "active",
					nil, entered, nil, []byte(`{corrupt`), 0, nil, nil, 3))

		_, err := repo.GetContactAutomationByContact(ctx, "ws-1", "auto-1", "a@example.com")
		require.ErrorContains(t, err, "failed to unmarshal context:")
	})

	t.Run("driver errors are wrapped with the operation", func(t *testing.T) {
		_, mock, repo := setupAutomationMock(t)
		sentinel := errors.New("connection reset")
		mock.ExpectQuery(regexp.QuoteMeta("FROM contact_automations")).WillReturnError(sentinel)

		_, err := repo.GetContactAutomationByContact(ctx, "ws-1", "auto-1", "a@example.com")
		require.ErrorContains(t, err, "failed to get contact automation by contact:")
		assert.ErrorIs(t, err, sentinel)
	})

	t.Run("an empty stored context stays nil rather than an empty map", func(t *testing.T) {
		_, mock, repo := setupAutomationMock(t)
		mock.ExpectQuery(regexp.QuoteMeta("FROM contact_automations")).
			WillReturnRows(sqlmock.NewRows(contactAutomationCols).
				AddRow("ca-1", "auto-1", journeyContactID, "a@example.com", nil, "completed",
					nil, entered, nil, nil, 0, nil, nil, 3))

		ca, err := repo.GetContactAutomationByContact(ctx, "ws-1", "auto-1", "a@example.com")
		require.NoError(t, err)
		assert.Nil(t, ca.Context)
	})
}

// A journey belongs to a contact, by its id. It is found by that id, or through the contact
// that holds an email, and it gives the id with the email the contact holds now.
func TestAutomationRepository_JourneysAreKeyedByContactID(t *testing.T) {
	ctx := context.Background()
	entered := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	journey := func() *sqlmock.Rows {
		return sqlmock.NewRows(contactAutomationCols).
			AddRow("ca-1", "auto-1", journeyContactID, "renamed@example.com", nil, "active", nil, entered, nil, nil, 0, nil, nil, 3)
	}

	t.Run("by contact id", func(t *testing.T) {
		_, mock, repo := setupAutomationMock(t)
		mock.ExpectQuery(regexp.QuoteMeta("FROM contact_automations WHERE automation_id = $1 AND contact_id = $2::uuid ORDER BY entered_at DESC LIMIT 1")).
			WithArgs("auto-1", journeyContactID).WillReturnRows(journey())

		ca, err := repo.GetContactAutomationByContact(ctx, "ws-1", "auto-1", journeyContactID)
		require.NoError(t, err)
		assert.Equal(t, journeyContactID, ca.ContactID)
		assert.Equal(t, "renamed@example.com", ca.ContactEmail, "the email is the one the contact holds now")
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("by email, normalised as contacts hold it", func(t *testing.T) {
		_, mock, repo := setupAutomationMock(t)
		mock.ExpectQuery(regexp.QuoteMeta("contact_id = (SELECT designated.id FROM contacts designated WHERE designated.email = $2)")).
			WithArgs("auto-1", "renamed@example.com").WillReturnRows(journey())

		ca, err := repo.GetContactAutomationByContact(ctx, "ws-1", "auto-1", "Renamed@Example.COM")
		require.NoError(t, err)
		assert.Equal(t, journeyContactID, ca.ContactID)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("the email is read from the contact, and is empty once the contact is gone", func(t *testing.T) {
		_, mock, repo := setupAutomationMock(t)
		mock.ExpectQuery(regexp.QuoteMeta("SELECT id, automation_id, contact_id::text, COALESCE((SELECT jc.email FROM contacts jc WHERE jc.id = contact_automations.contact_id), '') AS contact_email,")).
			WithArgs("ca-1").
			WillReturnRows(sqlmock.NewRows(contactAutomationCols).
				AddRow("ca-1", "auto-1", journeyContactID, "", nil, "active", nil, entered, nil, nil, 0, nil, nil, 3))

		ca, err := repo.GetContactAutomation(ctx, "ws-1", "ca-1")
		require.NoError(t, err)
		assert.Equal(t, journeyContactID, ca.ContactID)
		assert.Empty(t, ca.ContactEmail)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("a claim returns the contact id and the email its contact holds", func(t *testing.T) {
		_, mock, repo := setupAutomationMock(t)
		mock.ExpectQuery(`(?s)RETURNING ca\.id, ca\.automation_id, ca\.contact_id::text AS contact_id,\s+COALESCE\(\(SELECT jc\.email FROM contacts jc WHERE jc\.id = ca\.contact_id\), ''\) AS contact_email,.*SELECT id, automation_id, contact_id, contact_email, current_node_id, status,`).
			WithArgs(10, int64(300000)).WillReturnRows(journey())

		claimed, err := repo.ClaimScheduledContactAutomations(ctx, "ws-1", 10, 5*time.Minute)
		require.NoError(t, err)
		require.Len(t, claimed, 1)
		assert.Equal(t, journeyContactID, claimed[0].ContactID)
		assert.Equal(t, "renamed@example.com", claimed[0].ContactEmail)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("journeys are listed for a contact by id or by email", func(t *testing.T) {
		_, mock, repo := setupAutomationMock(t)
		mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*) FROM contact_automations WHERE (contact_id = $1::uuid)")).
			WithArgs(journeyContactID).WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(1))
		mock.ExpectQuery(regexp.QuoteMeta("FROM contact_automations WHERE (contact_id = $1::uuid) ORDER BY entered_at DESC")).
			WithArgs(journeyContactID).WillReturnRows(journey())

		list, total, err := repo.ListContactAutomations(ctx, "ws-1", domain.ContactAutomationFilter{Contact: journeyContactID})
		require.NoError(t, err)
		assert.Equal(t, 1, total)
		require.Len(t, list, 1)
		require.NoError(t, mock.ExpectationsWereMet())

		_, mock, repo = setupAutomationMock(t)
		byEmail := "contact_id = (SELECT designated.id FROM contacts designated WHERE designated.email = $1)"
		mock.ExpectQuery(regexp.QuoteMeta(byEmail)).WithArgs("a@example.com").WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(0))
		mock.ExpectQuery(regexp.QuoteMeta(byEmail)).WithArgs("a@example.com").WillReturnRows(sqlmock.NewRows(contactAutomationCols))
		_, _, err = repo.ListContactAutomations(ctx, "ws-1", domain.ContactAutomationFilter{Contact: "A@example.com"})
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("a reply exits the journeys of the contact an id designates", func(t *testing.T) {
		_, mock, repo := setupAutomationMock(t)
		mock.ExpectQuery(`(?s)UPDATE contact_automations\s+SET status = 'exited', scheduled_at = NULL, exit_reason = \$1\s+WHERE contact_id = \$2::uuid\s+AND status = 'active'`).
			WithArgs("replied", journeyContactID, entered, sqlmock.AnyArg()).
			WillReturnRows(sqlmock.NewRows([]string{"n"}).AddRow(1))

		n, err := repo.ExitContactJourneysOnReply(ctx, "ws-1", journeyContactID, nil, "replied", entered)
		require.NoError(t, err)
		assert.Equal(t, 1, n)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}
