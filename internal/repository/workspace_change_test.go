package repository

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/pkg/crypto"
)

const lockWorkspaceSQL = `(?s)SELECT id, name, settings, integrations, created_at, updated_at\s+FROM workspaces\s+WHERE id = \$1\s+FOR NO KEY UPDATE`

func TestWorkspaceRepository_Change(t *testing.T) {
	workspaceKey, err := crypto.EncryptString("workspace secret", "secret_key")
	require.NoError(t, err)
	type bench struct {
		repo *workspaceRepository
		db   sqlmock.Sqlmock
	}
	newBench := func(t *testing.T) bench {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		return bench{repo: &workspaceRepository{systemDB: db, secretKey: "secret_key"}, db: mock}
	}
	stored := func() *sqlmock.Rows {
		now := time.Now().UTC()
		return sqlmock.NewRows([]string{"id", "name", "settings", "integrations", "created_at", "updated_at"}).
			AddRow("acme", "Acme", []byte(`{"timezone":"UTC","encrypted_secret_key":"`+workspaceKey+`"}`), []byte(`[]`), now, now)
	}
	rename := func(workspace *domain.Workspace) error {
		workspace.Name = "Renamed"
		return nil
	}

	t.Run("writes what change left, under the lock", func(t *testing.T) {
		b := newBench(t)
		b.db.ExpectBegin()
		b.db.ExpectQuery(lockWorkspaceSQL).WithArgs("acme").WillReturnRows(stored())
		b.db.ExpectExec(updateWorkspaceSQL).WithArgs("Renamed", sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), "acme").WillReturnResult(sqlmock.NewResult(0, 1))
		b.db.ExpectCommit()
		workspace, err := b.repo.Change(context.Background(), "acme", func(workspace *domain.Workspace) error {
			assert.Equal(t, "UTC", workspace.Settings.Timezone, "change receives what is stored")
			return rename(workspace)
		})
		require.NoError(t, err)
		assert.Equal(t, "Renamed", workspace.Name)
		require.NoError(t, b.db.ExpectationsWereMet())
	})

	t.Run("a refusal of change writes nothing and comes back as it is", func(t *testing.T) {
		b := newBench(t)
		b.db.ExpectBegin()
		b.db.ExpectQuery(lockWorkspaceSQL).WithArgs("acme").WillReturnRows(stored())
		b.db.ExpectRollback()
		refused := &domain.InvalidStateError{Reason: "not now"}
		workspace, err := b.repo.Change(context.Background(), "acme", func(*domain.Workspace) error { return refused })
		assert.Same(t, refused, err)
		assert.Nil(t, workspace)
		require.NoError(t, b.db.ExpectationsWereMet())
	})

	t.Run("an unknown workspace", func(t *testing.T) {
		b := newBench(t)
		b.db.ExpectBegin()
		b.db.ExpectQuery(lockWorkspaceSQL).WithArgs("acme").WillReturnRows(sqlmock.NewRows([]string{"id", "name", "settings", "integrations", "created_at", "updated_at"}))
		b.db.ExpectRollback()
		_, err := b.repo.Change(context.Background(), "acme", func(*domain.Workspace) error {
			t.Fatal("there is nothing to change")
			return nil
		})
		var notFound *domain.ErrWorkspaceNotFound
		assert.ErrorAs(t, err, &notFound)
		require.NoError(t, b.db.ExpectationsWereMet())
	})

	down := errors.New("connection lost")
	for name, expect := range map[string]func(sqlmock.Sqlmock){
		"the transaction does not start": func(db sqlmock.Sqlmock) { db.ExpectBegin().WillReturnError(down) },
		"the read fails": func(db sqlmock.Sqlmock) {
			db.ExpectBegin()
			db.ExpectQuery(lockWorkspaceSQL).WillReturnError(down)
			db.ExpectRollback()
		},
		"the write fails": func(db sqlmock.Sqlmock) {
			db.ExpectBegin()
			db.ExpectQuery(lockWorkspaceSQL).WillReturnRows(stored())
			db.ExpectExec(updateWorkspaceSQL).WillReturnError(down)
			db.ExpectRollback()
		},
		"the commit fails": func(db sqlmock.Sqlmock) {
			db.ExpectBegin()
			db.ExpectQuery(lockWorkspaceSQL).WillReturnRows(stored())
			db.ExpectExec(updateWorkspaceSQL).WillReturnResult(sqlmock.NewResult(0, 1))
			db.ExpectCommit().WillReturnError(down)
		},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t)
			expect(b.db)
			workspace, err := b.repo.Change(context.Background(), "acme", rename)
			assert.ErrorIs(t, err, down)
			assert.Nil(t, workspace)
			require.NoError(t, b.db.ExpectationsWereMet())
		})
	}
}
