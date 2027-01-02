package repository

import (
	"context"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

func TestPurgeOfATable(t *testing.T) {
	copies := map[domain.SendPurge]bool{domain.SendPurgeCopies: true, domain.SendPurgeStrayCopies: true}
	for _, purge := range domain.SendPurges {
		if copies[purge] {
			continue
		}
		t.Run(string(purge), func(t *testing.T) {
			table, known := tablePurges[purge]
			require.True(t, known)
			steps := []sqlStep{engineReady()}
			for _, statement := range table.statements {
				steps = append(steps, write(statement))
			}
			requireAllOrNothing(t, steps, func(repo *SendingRepository) error {
				deleted, more, err := repo.Purge(context.Background(), "ws", purge, 2)
				if err != nil {
					assert.Zero(t, deleted, "nothing is told deleted when everything is undone")
					assert.False(t, more)
					return err
				}
				assert.EqualValues(t, len(table.statements), deleted)
				assert.Equal(t, table.anySize, more, "a slice that is not full is the last one, unless the size bounds it")
				return nil
			})
		})
	}
	t.Run("a full slice announces another", func(t *testing.T) {
		repo, mock := newSendingTestRepository(t)
		mock.ExpectBegin()
		engineReady().expect(mock)
		mock.ExpectExec(`DELETE FROM provider_events`).WithArgs(2, interval(providerEventsRetention)).WillReturnResult(sqlmock.NewResult(0, 2))
		mock.ExpectCommit()
		deleted, more, err := repo.Purge(context.Background(), "ws", domain.SendPurgeProviderEvents, 2)
		require.NoError(t, err)
		assert.EqualValues(t, 2, deleted)
		assert.True(t, more)
	})
	t.Run("an unknown table", func(t *testing.T) {
		require.Error(t, runSending(t, false, []sqlStep{engineReady()}, func(repo *SendingRepository) error {
			_, _, err := repo.Purge(context.Background(), "ws", "contacts", 2)
			return err
		}))
	})
	t.Run("a workspace that is being upgraded", func(t *testing.T) {
		require.ErrorIs(t, runSending(t, false, []sqlStep{read(engineReady().text, 1, "draining")}, func(repo *SendingRepository) error {
			_, _, err := repo.Purge(context.Background(), "ws", domain.SendPurgeEffects, 2)
			return err
		}), domain.ErrSendingDraining)
	})
}
