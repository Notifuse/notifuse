package repository

import (
	"context"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

func TestWorkspaceWork(t *testing.T) {
	ctx := context.Background()
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	repo := NewWorkspaceWorkRepository(db)
	now := time.Now().UTC()

	for role, column := range map[domain.SendRole]string{domain.SendRoleTransactional: "tx_next_due_at", domain.SendRoleMarketing: "general_next_due_at"} {
		announce := `SET ` + column + ` = LEAST(workspace_work.` + column + `, EXCLUDED.` + column + `), hint_seq = workspace_work.hint_seq + 1`
		mock.ExpectExec(regexp.QuoteMeta(announce)).WithArgs("ws").WillReturnResult(sqlmock.NewResult(0, 1))
		require.NoError(t, repo.WorkAdded(ctx, "ws", role))
		write(announce).failing(errSendingTest).expect(mock)
		assert.ErrorIs(t, repo.WorkAdded(ctx, "ws", role), errSendingTest)
	}

	list := read(`FROM workspaces w LEFT JOIN workspace_work k ON k.workspace_id = w.id`, "ws", -1, now)
	list.expect(mock)
	due, err := repo.DueWorkspaces(ctx, time.Minute)
	require.NoError(t, err)
	assert.Equal(t, []domain.SendWorkspaceWork{{WorkspaceID: "ws", HintSeq: -1, ReadAt: now}}, due)
	list.failing(errSendingTest).expect(mock)
	_, err = repo.DueWorkspaces(ctx, time.Minute)
	assert.ErrorIs(t, err, errSendingTest)

	next := domain.SendNextDue{General: &now}
	mock.ExpectExec(regexp.QuoteMeta(`ON CONFLICT (workspace_id) DO NOTHING`)).WithArgs("ws", nil, now, now, nil).WillReturnResult(sqlmock.NewResult(0, 1))
	require.NoError(t, repo.Settle(ctx, due[0], next), "a workspace seen for the first time")
	due[0].HintSeq, next.Within = 4, time.Minute
	mock.ExpectExec(regexp.QuoteMeta(`WHERE workspace_id = $1 AND hint_seq = $6`)).WithArgs("ws", nil, now, now, "60000000 microseconds", 4).WillReturnResult(sqlmock.NewResult(0, 0))
	require.NoError(t, repo.Settle(ctx, due[0], next), "work was announced meanwhile")
	write(`UPDATE workspace_work`).failing(errSendingTest).expect(mock)
	assert.ErrorIs(t, repo.Settle(ctx, due[0], next), errSendingTest)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestSendActivity(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	repo := NewWorkspaceWorkRepository(db)
	const list = `FROM workspaces w LEFT JOIN workspace_work k`
	mock.ExpectQuery(list).WillReturnRows(sqlmock.NewRows([]string{"id", "busy"}).AddRow("a", true).AddRow("b", false))
	workspaces, err := repo.SendActivity(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []domain.SendWorkspaceActivity{{WorkspaceID: "a", Busy: true}, {WorkspaceID: "b"}}, workspaces)
	mock.ExpectQuery(list).WillReturnError(errSendingTest)
	_, err = repo.SendActivity(context.Background())
	assert.ErrorIs(t, err, errSendingTest)
	mock.ExpectQuery(list).WillReturnRows(sqlmock.NewRows([]string{"id", "busy"}).AddRow("a", true).RowError(0, errSendingTest))
	_, err = repo.SendActivity(context.Background())
	assert.ErrorIs(t, err, errSendingTest, "a list cut short would drop the gauges of the others")
	require.NoError(t, mock.ExpectationsWereMet())
}
