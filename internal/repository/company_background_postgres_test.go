package repository

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/golang/mock/gomock"
	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
)

func newCompanyBackgroundRepo(t *testing.T) (*companyBackgroundRepository, sqlmock.Sqlmock) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	workspaceRepo := mocks.NewMockWorkspaceRepository(gomock.NewController(t))
	workspaceRepo.EXPECT().GetConnection(gomock.Any(), "ws").Return(db, nil).AnyTimes()
	return &companyBackgroundRepository{workspaceRepo: workspaceRepo}, mock
}

const (
	bgSettings = `SELECT set_config\(\$1, 'on', true\), set_config\('statement_timeout', \$2, true\)`
	bgPick     = `SELECT id, deleting_at FROM companies\s+WHERE deleting_at IS NOT NULL AND NOT \(id = ANY\(\$1::text\[\]\)\)`
	bgLinks    = `SELECT contact_id::text FROM contact_companies WHERE company_id = \$1 ORDER BY contact_id LIMIT \$2`
)

func TestCanStart(t *testing.T) {
	assert.NoError(t, canStart(context.Background()))
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	assert.ErrorIs(t, canStart(ctx), domain.ErrCompanyBackgroundTooLate)
	done, cancelDone := context.WithCancel(context.Background())
	cancelDone()
	assert.ErrorIs(t, canStart(done), context.Canceled)
}

func TestRunCompanyDeletionAttempt(t *testing.T) {
	at := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)

	t.Run("nothing after the cursor: once from the start, then empty", func(t *testing.T) {
		repo, mock := newCompanyBackgroundRepo(t)
		mock.ExpectBegin()
		mock.ExpectExec(bgSettings).WithArgs("notifuse.company_delete", "5000ms").WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(bgPick+`.*AND \(deleting_at, id\) > \(\$2::timestamptz, \$3\)`).WithArgs("{}", at, "c1").WillReturnError(sql.ErrNoRows)
		mock.ExpectQuery(bgPick + `\s+ORDER BY deleting_at, id LIMIT 1 FOR NO KEY UPDATE SKIP LOCKED`).WithArgs("{}").WillReturnError(sql.ErrNoRows)
		mock.ExpectRollback()
		got, err := repo.RunCompanyDeletionAttempt(context.Background(), "ws", &domain.CompanyDeletionCursor{DeletingAt: at, ID: "c1"}, nil, 5*time.Second)
		require.NoError(t, err)
		assert.Equal(t, domain.CompanyBackgroundEmpty, got.Outcome)
		assert.Nil(t, got.Tried)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("a deadlock runs the transaction again, up to three times", func(t *testing.T) {
		repo, mock := newCompanyBackgroundRepo(t)
		for i := 0; i < 3; i++ {
			mock.ExpectBegin()
			mock.ExpectExec(bgSettings).WillReturnResult(sqlmock.NewResult(0, 0))
			mock.ExpectQuery(bgPick).WithArgs(`{"x"}`).WillReturnRows(sqlmock.NewRows([]string{"id", "deleting_at"}).AddRow("c1", at))
			mock.ExpectQuery(bgLinks).WithArgs("c1", domain.CompanyDeleteBatchSize).WillReturnRows(sqlmock.NewRows([]string{"contact_id"}).AddRow("u1"))
			mock.ExpectExec(`SELECT id FROM contacts WHERE id = ANY\(\$1::uuid\[\]\) ORDER BY id FOR NO KEY UPDATE`).WillReturnError(&pq.Error{Code: "40P01"})
			mock.ExpectRollback()
		}
		got, err := repo.RunCompanyDeletionAttempt(context.Background(), "ws", nil, []string{"x"}, 5*time.Second)
		assert.Error(t, err)
		assert.Equal(t, domain.CompanyBackgroundAbandoned, got.Outcome)
		require.NotNil(t, got.Tried)
		assert.Equal(t, "c1", got.Tried.ID)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("another error abandons at once", func(t *testing.T) {
		repo, mock := newCompanyBackgroundRepo(t)
		mock.ExpectBegin()
		mock.ExpectExec(bgSettings).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(bgPick).WillReturnError(errors.New("boom"))
		mock.ExpectRollback()
		got, err := repo.RunCompanyDeletionAttempt(context.Background(), "ws", nil, nil, 5*time.Second)
		assert.ErrorContains(t, err, "failed to pick a company being deleted")
		assert.Equal(t, domain.CompanyBackgroundAbandoned, got.Outcome)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("a batch: contacts locked in id order, links removed, their contacts queued", func(t *testing.T) {
		repo, mock := newCompanyBackgroundRepo(t)
		mock.ExpectBegin()
		mock.ExpectExec(bgSettings).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(bgPick).WillReturnRows(sqlmock.NewRows([]string{"id", "deleting_at"}).AddRow("c1", at))
		mock.ExpectQuery(bgLinks).WillReturnRows(sqlmock.NewRows([]string{"contact_id"}).AddRow("u1").AddRow("u2"))
		mock.ExpectExec(`ORDER BY id FOR NO KEY UPDATE`).WithArgs(`{"u1","u2"}`).WillReturnResult(sqlmock.NewResult(0, 2))
		mock.ExpectExec(`(?s)WITH d AS \(\s*DELETE FROM contact_companies WHERE company_id = \$1 AND contact_id = ANY\(\$2::uuid\[\]\) RETURNING contact_id.*INSERT INTO contact_segment_queue`).
			WithArgs("c1", `{"u1","u2"}`).WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectCommit()
		got, err := repo.RunCompanyDeletionAttempt(context.Background(), "ws", nil, nil, 5*time.Second)
		require.NoError(t, err)
		assert.Equal(t, domain.CompanyBackgroundDone, got.Outcome)
		assert.Equal(t, 1, got.LinksRemoved, "the links really removed")
		assert.False(t, got.Finalized)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	for _, tc := range []struct {
		name      string
		row       bool
		linked    bool
		finalized bool
	}{
		{"no link left: the row is deleted", true, false, true},
		{"a link left: committed, nothing deleted", true, true, false},
		{"another worker finished: nothing to do", false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, mock := newCompanyBackgroundRepo(t)
			mock.ExpectBegin()
			mock.ExpectExec(bgSettings).WillReturnResult(sqlmock.NewResult(0, 0))
			mock.ExpectQuery(bgPick).WillReturnRows(sqlmock.NewRows([]string{"id", "deleting_at"}).AddRow("c1", at))
			mock.ExpectQuery(bgLinks).WillReturnRows(sqlmock.NewRows([]string{"contact_id"}))
			mock.ExpectCommit()
			mock.ExpectBegin()
			mock.ExpectExec(bgSettings).WillReturnResult(sqlmock.NewResult(0, 0))
			lock := mock.ExpectQuery(`SELECT id FROM companies WHERE id = \$1 AND deleting_at IS NOT NULL FOR UPDATE`).WithArgs("c1")
			if !tc.row {
				lock.WillReturnError(sql.ErrNoRows)
				mock.ExpectRollback()
			} else {
				lock.WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("c1"))
				mock.ExpectQuery(`SELECT EXISTS \(SELECT 1 FROM contact_companies WHERE company_id = \$1\)`).WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(tc.linked))
				if !tc.linked {
					mock.ExpectExec(`DELETE FROM companies WHERE id = \$1`).WithArgs("c1").WillReturnResult(sqlmock.NewResult(0, 1))
				}
				mock.ExpectCommit()
			}
			got, err := repo.RunCompanyDeletionAttempt(context.Background(), "ws", nil, nil, 5*time.Second)
			require.NoError(t, err)
			assert.Equal(t, domain.CompanyBackgroundDone, got.Outcome)
			assert.Equal(t, tc.finalized, got.Finalized)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}

	emptyBatch := func(mock sqlmock.Sqlmock) {
		mock.ExpectBegin()
		mock.ExpectExec(bgSettings).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(bgPick).WillReturnRows(sqlmock.NewRows([]string{"id", "deleting_at"}).AddRow("c1", at))
		mock.ExpectQuery(bgLinks).WillReturnRows(sqlmock.NewRows([]string{"contact_id"}))
		mock.ExpectCommit()
	}
	finalizeLock := `SELECT id FROM companies WHERE id = \$1 AND deleting_at IS NOT NULL FOR UPDATE`

	t.Run("a finalize that meets a deadlock is tried again, then finishes", func(t *testing.T) {
		repo, mock := newCompanyBackgroundRepo(t)
		emptyBatch(mock)
		mock.ExpectBegin()
		mock.ExpectExec(bgSettings).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(finalizeLock).WillReturnError(&pq.Error{Code: "40P01"})
		mock.ExpectRollback()
		mock.ExpectBegin()
		mock.ExpectExec(bgSettings).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(finalizeLock).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("c1"))
		mock.ExpectQuery(`SELECT EXISTS`).WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
		mock.ExpectExec(`DELETE FROM companies WHERE id = \$1`).WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectCommit()
		got, err := repo.RunCompanyDeletionAttempt(context.Background(), "ws", nil, nil, 5*time.Second)
		require.NoError(t, err)
		assert.Equal(t, domain.CompanyBackgroundDone, got.Outcome)
		assert.True(t, got.Finalized)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("a finalize that keeps meeting deadlocks is abandoned after three tries", func(t *testing.T) {
		repo, mock := newCompanyBackgroundRepo(t)
		emptyBatch(mock)
		for i := 0; i < 3; i++ {
			mock.ExpectBegin()
			mock.ExpectExec(bgSettings).WillReturnResult(sqlmock.NewResult(0, 0))
			mock.ExpectQuery(finalizeLock).WillReturnError(&pq.Error{Code: "40P01"})
			mock.ExpectRollback()
		}
		got, err := repo.RunCompanyDeletionAttempt(context.Background(), "ws", nil, nil, 5*time.Second)
		assert.Error(t, err)
		assert.Equal(t, domain.CompanyBackgroundAbandoned, got.Outcome, "the company is skipped for the rest of the pass")
		require.NotNil(t, got.Tried)
		assert.Equal(t, "c1", got.Tried.ID)
		assert.False(t, got.Finalized)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("a finalize that fails otherwise is abandoned at once", func(t *testing.T) {
		repo, mock := newCompanyBackgroundRepo(t)
		emptyBatch(mock)
		mock.ExpectBegin()
		mock.ExpectExec(bgSettings).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(finalizeLock).WillReturnError(&pq.Error{Code: "57014"})
		mock.ExpectRollback()
		got, err := repo.RunCompanyDeletionAttempt(context.Background(), "ws", nil, nil, 5*time.Second)
		assert.ErrorContains(t, err, "failed to finalize the deletion of company c1")
		assert.Equal(t, domain.CompanyBackgroundAbandoned, got.Outcome)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("too little time left for the finalize: abandoned without starting it", func(t *testing.T) {
		repo, mock := newCompanyBackgroundRepo(t)
		mock.ExpectBegin()
		mock.ExpectExec(bgSettings).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(bgPick).WillReturnRows(sqlmock.NewRows([]string{"id", "deleting_at"}).AddRow("c1", at))
		mock.ExpectQuery(bgLinks).WillReturnRows(sqlmock.NewRows([]string{"contact_id"})).WillDelayFor(150 * time.Millisecond)
		mock.ExpectCommit()
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		got, err := repo.RunCompanyDeletionAttempt(ctx, "ws", nil, nil, 5*time.Second)
		assert.Error(t, err)
		assert.Equal(t, domain.CompanyBackgroundAbandoned, got.Outcome)
		require.NotNil(t, got.Tried)
		require.NoError(t, mock.ExpectationsWereMet(), "no finalize transaction")
	})

	t.Run("too little time left: nothing starts", func(t *testing.T) {
		repo, mock := newCompanyBackgroundRepo(t)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
		defer cancel()
		got, err := repo.RunCompanyDeletionAttempt(ctx, "ws", nil, nil, 5*time.Second)
		assert.ErrorIs(t, err, domain.ErrCompanyBackgroundTooLate)
		assert.Equal(t, domain.CompanyBackgroundNotStarted, got.Outcome)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

const (
	fanOutSettings = `SELECT set_config\('statement_timeout', \$1, true\)`
	fanOutPick     = `SELECT id, segment_refresh_revision, segment_swept_revision, segment_refresh_cursor::text FROM companies\s+WHERE deleting_at IS NULL AND \(segment_refresh_revision > segment_swept_revision OR segment_refresh_cursor IS NOT NULL\)\s+AND NOT \(id = ANY\(\$1::text\[\]\)\)`
	fanOutBatch    = `WITH b AS \(\s+SELECT cc.contact_id FROM contact_companies cc\s+JOIN contacts c ON c.id = cc.contact_id\s+WHERE cc.company_id = \$1\s+AND cc.contact_id > COALESCE\(\$2::uuid, '00000000-0000-0000-0000-000000000000'::uuid\)\s+AND c.id > COALESCE\(\$2::uuid, '00000000-0000-0000-0000-000000000000'::uuid\)\s+ORDER BY cc.contact_id LIMIT \$4\s+FOR KEY SHARE OF c\s+\), ins AS \(\s+INSERT INTO contact_segment_queue \(contact_id, queued_at\)\s+SELECT contact_id, clock_timestamp\(\) FROM b ORDER BY contact_id\s+ON CONFLICT \(contact_id\) DO NOTHING\s+\)\s+UPDATE companies SET\s+segment_swept_revision = \$3,\s+segment_refresh_cursor = CASE WHEN \(SELECT count\(\*\) FROM b\) < \$4 THEN NULL\s+ELSE \(SELECT contact_id FROM b ORDER BY contact_id DESC LIMIT 1\) END\s+WHERE id = \$1\s+RETURNING \(SELECT count\(\*\) FROM b\)`
)

func TestRunCompanyFanOutAttempt(t *testing.T) {
	after := "c1"
	cursor := "0190a000-0000-7000-8000-000000000001"

	t.Run("nothing after the pointer: once from the start, then empty", func(t *testing.T) {
		repo, mock := newCompanyBackgroundRepo(t)
		mock.ExpectBegin()
		mock.ExpectExec(fanOutSettings).WithArgs("5000ms").WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(fanOutPick+`\s+AND id > \$2\s+ORDER BY id LIMIT 1 FOR NO KEY UPDATE SKIP LOCKED`).WithArgs("{}", after).WillReturnError(sql.ErrNoRows)
		mock.ExpectQuery(fanOutPick + `\s+ORDER BY id LIMIT 1 FOR NO KEY UPDATE SKIP LOCKED`).WithArgs("{}").WillReturnError(sql.ErrNoRows)
		mock.ExpectRollback()
		got, err := repo.RunCompanyFanOutAttempt(context.Background(), "ws", &after, nil, 5*time.Second)
		require.NoError(t, err)
		assert.Equal(t, domain.CompanyBackgroundEmpty, got.Outcome)
		assert.Nil(t, got.Tried)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("first batch of a sweep acknowledges the refresh revision", func(t *testing.T) {
		repo, mock := newCompanyBackgroundRepo(t)
		mock.ExpectBegin()
		mock.ExpectExec(fanOutSettings).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(fanOutPick).WithArgs(`{"x"}`).
			WillReturnRows(sqlmock.NewRows([]string{"id", "r", "s", "cursor"}).AddRow("c2", 7, 5, nil))
		mock.ExpectQuery(fanOutBatch).WithArgs("c2", nil, int64(7), domain.CompanyFanOutBatchSize).
			WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(12))
		mock.ExpectCommit()
		got, err := repo.RunCompanyFanOutAttempt(context.Background(), "ws", nil, []string{"x"}, 5*time.Second)
		require.NoError(t, err)
		assert.Equal(t, domain.CompanyBackgroundDone, got.Outcome)
		require.NotNil(t, got.Tried)
		assert.Equal(t, "c2", *got.Tried)
		assert.Equal(t, 12, got.Selected)
		assert.True(t, got.SweepDone)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("a sweep in progress keeps the swept revision", func(t *testing.T) {
		repo, mock := newCompanyBackgroundRepo(t)
		mock.ExpectBegin()
		mock.ExpectExec(fanOutSettings).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(fanOutPick).WillReturnRows(sqlmock.NewRows([]string{"id", "r", "s", "cursor"}).AddRow("c2", 9, 7, cursor))
		mock.ExpectQuery(fanOutBatch).WithArgs("c2", cursor, int64(7), domain.CompanyFanOutBatchSize).
			WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(domain.CompanyFanOutBatchSize))
		mock.ExpectCommit()
		got, err := repo.RunCompanyFanOutAttempt(context.Background(), "ws", nil, nil, 5*time.Second)
		require.NoError(t, err)
		assert.Equal(t, domain.CompanyBackgroundDone, got.Outcome)
		assert.False(t, got.SweepDone)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("a deadlock runs the transaction again, up to three times", func(t *testing.T) {
		repo, mock := newCompanyBackgroundRepo(t)
		for i := 0; i < 3; i++ {
			mock.ExpectBegin()
			mock.ExpectExec(fanOutSettings).WillReturnResult(sqlmock.NewResult(0, 0))
			mock.ExpectQuery(fanOutPick).WillReturnRows(sqlmock.NewRows([]string{"id", "r", "s", "cursor"}).AddRow("c2", 1, 0, nil))
			mock.ExpectQuery(fanOutBatch).WillReturnError(&pq.Error{Code: "40P01"})
			mock.ExpectRollback()
		}
		got, err := repo.RunCompanyFanOutAttempt(context.Background(), "ws", nil, nil, 5*time.Second)
		assert.Error(t, err)
		assert.Equal(t, domain.CompanyBackgroundAbandoned, got.Outcome)
		require.NotNil(t, got.Tried)
		assert.Equal(t, "c2", *got.Tried)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("a failed commit abandons", func(t *testing.T) {
		repo, mock := newCompanyBackgroundRepo(t)
		mock.ExpectBegin()
		mock.ExpectExec(fanOutSettings).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(fanOutPick).WillReturnRows(sqlmock.NewRows([]string{"id", "r", "s", "cursor"}).AddRow("c2", 1, 0, nil))
		mock.ExpectQuery(fanOutBatch).WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(3))
		mock.ExpectCommit().WillReturnError(errors.New("connection reset"))
		got, err := repo.RunCompanyFanOutAttempt(context.Background(), "ws", nil, nil, 5*time.Second)
		assert.Error(t, err)
		assert.Equal(t, domain.CompanyBackgroundAbandoned, got.Outcome)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("too little time to start: not started", func(t *testing.T) {
		repo, mock := newCompanyBackgroundRepo(t)
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		got, err := repo.RunCompanyFanOutAttempt(ctx, "ws", nil, nil, 5*time.Second)
		assert.ErrorIs(t, err, domain.ErrCompanyBackgroundTooLate)
		assert.Equal(t, domain.CompanyBackgroundNotStarted, got.Outcome)
		assert.Nil(t, got.Tried)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}
