package repository

import (
	"context"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

func TestSendGauges(t *testing.T) {
	ctx := context.Background()
	const emails, effects = `FROM send_requests q LEFT JOIN broadcasts b ON q.source_kind = 'broadcast' AND b.id = q.source_id GROUP BY q.role, q.status`, `FROM outbox WHERE done_at IS NULL`
	repo, mock := newSendingTestRepository(t)
	mock.ExpectQuery(emails).WillReturnRows(sqlmock.NewRows([]string{"role", "status", "count", "oldest"}).
		AddRow("marketing", "queued", 7, 1.5).AddRow("marketing", "retry", 2, 90.0).AddRow("marketing", "paused", 3, 0.0).AddRow("transactional", "claimed", 1, 0.0))
	mock.ExpectQuery(effects).WillReturnRows(sqlmock.NewRows([]string{"count", "oldest"}).AddRow(4, 12.0))
	gauges, err := repo.SendGauges(ctx, "ws")
	require.NoError(t, err)
	assert.Equal(t, domain.SendGauges{
		Requests: map[domain.SendRole]map[domain.SendRequestStatus]int64{
			domain.SendRoleMarketing:     {domain.SendRequestStatusQueued: 7, domain.SendRequestStatusRetry: 2, domain.SendRequestStatusPaused: 3},
			domain.SendRoleTransactional: {domain.SendRequestStatusClaimed: 1},
		},
		OldestDue: map[domain.SendRole]time.Duration{domain.SendRoleMarketing: 90 * time.Second, domain.SendRoleTransactional: 0},
		Effects:   4, OldestEffect: 12 * time.Second,
	}, gauges)

	mock.ExpectQuery(emails).WillReturnError(errSendingTest)
	_, err = repo.SendGauges(ctx, "ws")
	assert.ErrorIs(t, err, errSendingTest)
	mock.ExpectQuery(emails).WillReturnRows(sqlmock.NewRows([]string{"role", "status", "count", "oldest"}).AddRow("marketing", "queued", 7, 1.5).RowError(0, errSendingTest))
	_, err = repo.SendGauges(ctx, "ws")
	assert.ErrorIs(t, err, errSendingTest, "a list cut short is not the whole")
	mock.ExpectQuery(emails).WillReturnRows(sqlmock.NewRows([]string{"role", "status", "count", "oldest"}))
	mock.ExpectQuery(effects).WillReturnError(errSendingTest)
	_, err = repo.SendGauges(ctx, "ws")
	assert.ErrorIs(t, err, errSendingTest)
	require.NoError(t, mock.ExpectationsWereMet())
}
