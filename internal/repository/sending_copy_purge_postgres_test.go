package repository

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

func TestPurgeOfACopy(t *testing.T) {
	find := read(`ORDER BY b.copy_state = 'purging' DESC, b.id LIMIT 1 FOR UPDATE OF b SKIP LOCKED`, "campaign")
	standing := func(status, state string, deleted, old, running, leaving, emails bool) sqlStep {
		return read(`SELECT b.status, b.copy_state, b.deleted_at IS NOT NULL`, status, state, deleted, old, running, leaving, emails)
	}
	purge := func(want int64, more bool) func(*SendingRepository) error {
		return func(repo *SendingRepository) error {
			deleted, again, err := repo.Purge(context.Background(), "ws", domain.SendPurgeCopies, 2)
			if err == nil {
				assert.Equal(t, want, deleted)
				assert.Equal(t, more, again)
			}
			return err
		}
	}
	t.Run("nothing is old", func(t *testing.T) {
		requireAllOrNothing(t, []sqlStep{engineReady(), find.empty()}, purge(0, false))
	})
	t.Run("a relaunch began meanwhile", func(t *testing.T) {
		requireAllOrNothing(t, []sqlStep{engineReady(), find, standing("processing", "ready", false, false, false, false, true)}, purge(0, false))
	})
	t.Run("a full slice", func(t *testing.T) {
		requireAllOrNothing(t, []sqlStep{engineReady(), find, standing("processed", "purging", false, true, false, false, true), read(`SELECT (SELECT count(*) FROM deleted), (SELECT count(*) FROM next)`, 2, 2)}, purge(2, true))
	})
	t.Run("a full slice that lost a recipient meanwhile", func(t *testing.T) {
		requireAllOrNothing(t, []sqlStep{engineReady(), find, standing("processed", "purging", false, true, false, false, true), read(`SELECT (SELECT count(*) FROM deleted), (SELECT count(*) FROM next)`, 1, 2)}, purge(1, true))
	})
	t.Run("the last slice says that it is over", func(t *testing.T) {
		requireAllOrNothing(t, []sqlStep{engineReady(), find, standing("processed", "purging", false, true, false, false, true), read(`SELECT (SELECT count(*) FROM deleted), (SELECT count(*) FROM next)`, 1, 1),
			write(`SET copy_state = 'purged', copy_purged_at = clock_timestamp()`)}, purge(1, true))
	})
	t.Run("a failure that wrote to nobody can start again", func(t *testing.T) {
		requireAllOrNothing(t, []sqlStep{engineReady(), find, standing("failed", "ready", false, true, false, false, false), write(`SET copy_state = 'none', audience_total = 0`)}, purge(0, true))
	})
}

func TestPurgeOfAStrayCopy(t *testing.T) {
	find := read(`WHERE b.id IS NULL OR c.departure_seq < b.departure_seq OR b.copy_state = 'none' LIMIT 1`, "campaign", 1)
	for name, tt := range map[string]struct {
		steps []sqlStep
		want  int64
	}{
		"none":  {[]sqlStep{engineReady(), find.empty()}, 0},
		"a few": {[]sqlStep{engineReady(), find, write(`DELETE FROM broadcast_recipients r USING next WHERE r.broadcast_id = $1 AND r.departure_seq = $2`)}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			requireAllOrNothing(t, tt.steps, func(repo *SendingRepository) error {
				deleted, more, err := repo.Purge(context.Background(), "ws", domain.SendPurgeStrayCopies, 2)
				if err == nil {
					assert.Equal(t, tt.want, deleted)
					assert.Equal(t, tt.want > 0, more, "another copy can follow")
				}
				return err
			})
		})
	}
	require.NotEmpty(t, find.rows)
}
