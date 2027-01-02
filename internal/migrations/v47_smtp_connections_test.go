package migrations

import (
	"context"
	"errors"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/config"
)

func TestV47CopiesTheSMTPConcurrency(t *testing.T) {
	ctx := context.Background()
	db, mock := newV47Mock(t)
	former := func(value int) *config.Config {
		return &config.Config{EmailQueue: config.EmailQueueConfig{FormerSMTPConcurrency: value}}
	}
	log := newRecordingLogger()
	m := &V47Migration{logger: log}
	for _, cfg := range []*config.Config{nil, former(-1), former(0), former(1)} {
		require.NoError(t, m.copySMTPConcurrency(ctx, cfg, db), "nothing to copy")
	}
	assert.Empty(t, *log.logs)
	for value, copied := range map[int]int{2: 2, 25: 25, 50: 25} {
		mock.ExpectExec(`UPDATE workspaces`).WithArgs(copied).WillReturnResult(sqlmock.NewResult(0, 3))
		require.NoError(t, m.copySMTPConcurrency(ctx, former(value), db))
	}
	assert.Len(t, *log.logs, 3)

	mock.ExpectExec(`UPDATE workspaces`).WillReturnError(errors.New("away"))
	require.ErrorContains(t, m.copySMTPConcurrency(ctx, former(4), db), "failed to give the SMTP integrations their number of connections: away")
	mock.ExpectExec(`UPDATE workspaces`).WillReturnResult(sqlmock.NewErrorResult(errors.New("away")))
	require.ErrorContains(t, m.copySMTPConcurrency(ctx, former(4), db), "failed to count the workspaces with an SMTP integration: away")
	mock.ExpectQuery(`UPDATE workspaces`).WillReturnRows(removedProviderRows())
	mock.ExpectExec(`UPDATE workspaces`).WillReturnError(errors.New("away"))
	require.ErrorContains(t, m.FinishSystem(ctx, former(4), db), "number of connections: away")
}
