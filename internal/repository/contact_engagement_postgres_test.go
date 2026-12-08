package repository

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setupContactEngagementTest(t *testing.T) (domain.ContactEngagementRepository, sqlmock.Sqlmock) {
	t.Helper()
	ctrl := gomock.NewController(t)
	workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, mock.ExpectationsWereMet())
		_ = db.Close()
	})
	workspaceRepo.EXPECT().GetConnection(gomock.Any(), "ws").Return(db, nil).AnyTimes()
	return NewContactEngagementRepository(workspaceRepo), mock
}

// Every write keeps the later date, skips a move under an hour, caps a future date at now,
// and only touches a contact that exists.
const engagementUpsertPattern = `.*ON CONFLICT \(contact_id\) DO UPDATE SET last_engaged_at = EXCLUDED.last_engaged_at\s+` +
	`WHERE EXCLUDED.last_engaged_at > contact_engagement.last_engaged_at \+ INTERVAL '1 hour'`

const engagementTestContactID = "0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"

func TestContactEngagementRepository_Touch(t *testing.T) {
	at := time.Date(2026, 11, 23, 10, 0, 0, 0, time.UTC)

	t.Run("an email designates the contact that holds it", func(t *testing.T) {
		repo, mock := setupContactEngagementTest(t)
		mock.ExpectExec(`(?s)INSERT INTO contact_engagement \(contact_id, last_engaged_at\)\s+SELECT c.id, LEAST\(\$2::timestamptz, NOW\(\)\) FROM contacts c WHERE c.email = \$1 FOR KEY SHARE`+engagementUpsertPattern).
			WithArgs("a@example.com", at).WillReturnResult(sqlmock.NewResult(0, 1))
		require.NoError(t, repo.Touch(context.Background(), "ws", "a@example.com", at))
	})

	t.Run("an id designates its contact", func(t *testing.T) {
		repo, mock := setupContactEngagementTest(t)
		mock.ExpectExec(`(?s)INSERT INTO contact_engagement \(contact_id, last_engaged_at\)\s+SELECT c.id, LEAST\(\$2::timestamptz, NOW\(\)\) FROM contacts c WHERE c.id = \$1::uuid FOR KEY SHARE`+engagementUpsertPattern).
			WithArgs(engagementTestContactID, at).WillReturnResult(sqlmock.NewResult(0, 1))
		require.NoError(t, repo.Touch(context.Background(), "ws", engagementTestContactID, at))
	})

	t.Run("a failure is returned", func(t *testing.T) {
		repo, mock := setupContactEngagementTest(t)
		mock.ExpectExec(`INSERT INTO contact_engagement`).WillReturnError(errors.New("boom"))
		assert.Error(t, repo.Touch(context.Background(), "ws", "a@example.com", at))
	})
}

// The engagement of a click goes to the contact noted on the message, locked FOR KEY SHARE,
// and the refusal of click tracking is read on that contact too.
func TestContactEngagementRepository_TouchForMessage(t *testing.T) {
	repo, mock := setupContactEngagementTest(t)
	at := time.Now()
	mock.ExpectExec(`(?s)INSERT INTO contact_engagement \(contact_id, last_engaged_at\)\s+SELECT engaged.id, .*FROM message_history\s+`+
		`JOIN contacts engaged ON engaged.id = message_history.contact_id\s+WHERE message_history.id = \$1`+
		`.*clicks_tracked IS NOT FALSE.*c.id = message_history.contact_id AND c.tracking_clicks_consent = 'denied'\)\s+FOR KEY SHARE OF engaged`+engagementUpsertPattern).
		WithArgs("msg-1", at).WillReturnResult(sqlmock.NewResult(0, 1))
	require.NoError(t, repo.TouchForMessage(context.Background(), "ws", "msg-1", at))
}

func TestContactEngagementRepository_TouchForWebSessions(t *testing.T) {
	t.Run("one statement per partition date, in date then id order", func(t *testing.T) {
		repo, mock := setupContactEngagementTest(t)
		day1 := time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC)
		day2 := time.Date(2026, 11, 23, 0, 0, 0, 0, time.UTC)
		statement := `(?s)INSERT INTO contact_engagement .*FROM web_sessions s\s+WHERE s.session_date = \$1\s+AND s.id = ANY\(\$2::uuid\[\]\)` +
			`.*AND s.contact_id IS NOT NULL\s+AND EXISTS \(SELECT 1 FROM contacts c WHERE c.id = s.contact_id FOR KEY SHARE\)\s+GROUP BY s.contact_id\s+ORDER BY s.contact_id` + engagementUpsertPattern
		mock.ExpectExec(statement).WithArgs(day1, `{"a"}`).WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectExec(statement).WithArgs(day2, `{"b","c"}`).WillReturnResult(sqlmock.NewResult(0, 2))

		require.NoError(t, repo.TouchForWebSessions(context.Background(), "ws", []*domain.WebSession{
			{SessionDate: day2, ID: "c"}, {SessionDate: day1, ID: "a"}, {SessionDate: day2, ID: "b"}, {SessionDate: day2, ID: "c"}, nil,
		}))
	})

	t.Run("no session writes nothing", func(t *testing.T) {
		repo, _ := setupContactEngagementTest(t)
		require.NoError(t, repo.TouchForWebSessions(context.Background(), "ws", nil))
	})
}

func TestContactEngagementRepository_BackfillBatch(t *testing.T) {
	statement := `(?s)WITH batch AS \(\s*SELECT id FROM contacts\s+WHERE \$1::text = '' OR id > NULLIF\(\$1::text, ''\)::uuid\s+ORDER BY id LIMIT \$2` +
		`.*clicks AS .*jsonb_each\(mh.clicked_links\).*NOT LIKE '%/notification-center%'.*ELSE mh.clicked_at END` +
		`.*JOIN batch b ON b.id = mh.contact_id\s+WHERE mh.clicked_at IS NOT NULL\s+AND NOT EXISTS .*c.id = mh.contact_id AND c.tracking_clicks_consent = 'denied'` +
		`.*actions AS .*JOIN batch b ON b.id = t.contact_id\s+WHERE t.kind IN \('email.replied', 'list.confirmed'\) OR t.entity_type = 'web_session'` +
		`.*SELECT contact_id, at FROM merged ORDER BY contact_id\s+ON CONFLICT \(contact_id\) DO UPDATE\s+SET last_engaged_at = GREATEST\(contact_engagement.last_engaged_at, EXCLUDED.last_engaged_at\)` +
		`.*SELECT \(SELECT id::text FROM batch ORDER BY id DESC LIMIT 1\)`
	const last = "0190a1b2-c3d4-7e5f-8a9b-ffffffffffff"

	t.Run("returns the cursor and the counts", func(t *testing.T) {
		repo, mock := setupContactEngagementTest(t)
		mock.ExpectQuery(statement).WithArgs(engagementTestContactID, 500).
			WillReturnRows(sqlmock.NewRows([]string{"last", "contacts", "engaged"}).AddRow(last, 500, 120))
		got, contacts, engaged, err := repo.BackfillBatch(context.Background(), "ws", engagementTestContactID, 500)
		require.NoError(t, err)
		assert.Equal(t, last, got)
		assert.Equal(t, int64(500), contacts)
		assert.Equal(t, int64(120), engaged)
	})

	t.Run("the first batch starts before every contact", func(t *testing.T) {
		repo, mock := setupContactEngagementTest(t)
		mock.ExpectQuery(statement).WithArgs("", 500).
			WillReturnRows(sqlmock.NewRows([]string{"last", "contacts", "engaged"}).AddRow(last, 3, 0))
		_, contacts, _, err := repo.BackfillBatch(context.Background(), "ws", "", 500)
		require.NoError(t, err)
		assert.Equal(t, int64(3), contacts)
	})

	t.Run("an empty batch is the end", func(t *testing.T) {
		repo, mock := setupContactEngagementTest(t)
		mock.ExpectQuery(statement).WithArgs(last, 500).
			WillReturnRows(sqlmock.NewRows([]string{"last", "contacts", "engaged"}).AddRow(nil, 0, 0))
		got, contacts, _, err := repo.BackfillBatch(context.Background(), "ws", last, 500)
		require.NoError(t, err)
		assert.Empty(t, got)
		assert.Zero(t, contacts)
	})

	t.Run("a cursor that is not a contact id reads nothing", func(t *testing.T) {
		repo, _ := setupContactEngagementTest(t)
		_, _, _, err := repo.BackfillBatch(context.Background(), "ws", "m@example.com", 500)
		assert.ErrorContains(t, err, "is not a contact id")
	})
}

func TestContactEngagementRepository_BackfillMarker(t *testing.T) {
	t.Run("complete keeps an earlier date", func(t *testing.T) {
		repo, mock := setupContactEngagementTest(t)
		mock.ExpectExec(`(?s)INSERT INTO data_retention_state \(id, backfill_completed_at\) VALUES \(1, NOW\(\)\)` +
			`.*SET backfill_completed_at = COALESCE\(data_retention_state.backfill_completed_at, EXCLUDED.backfill_completed_at\)`).
			WillReturnResult(sqlmock.NewResult(0, 1))
		require.NoError(t, repo.CompleteBackfill(context.Background(), "ws"))
	})

	t.Run("no marker reads as not ready", func(t *testing.T) {
		repo, mock := setupContactEngagementTest(t)
		mock.ExpectQuery(`SELECT backfill_completed_at IS NOT NULL FROM data_retention_state WHERE id = 1`).
			WillReturnError(sql.ErrNoRows)
		done, err := repo.BackfillCompleted(context.Background(), "ws")
		require.NoError(t, err)
		assert.False(t, done)
	})

	t.Run("a set marker reads as ready", func(t *testing.T) {
		repo, mock := setupContactEngagementTest(t)
		mock.ExpectQuery(`SELECT backfill_completed_at IS NOT NULL`).WillReturnRows(sqlmock.NewRows([]string{"done"}).AddRow(true))
		done, err := repo.BackfillCompleted(context.Background(), "ws")
		require.NoError(t, err)
		assert.True(t, done)
	})
}
