//go:build integration
// +build integration

package integration

import (
	"testing"
	"time"

	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/app"
	"github.com/Notifuse/notifuse/internal/database/schema"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/tests/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The projection of an identified visit onto its contact's timeline and the deletion of
// that contact cannot cross: whichever reaches the contact first makes the other wait, and
// either way nothing of the visit is left on the timeline of a contact that is gone.
func TestWebProjectionDuringDeleteLeavesNoTimeline(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	suite := testutil.NewIntegrationTestSuite(t, func(cfg *config.Config) testutil.AppInterface { return app.NewApp(cfg) })
	defer func() { suite.Cleanup() }()
	f := newDeletionFixture(t, suite)
	repo := suite.ServerManager.GetApp().GetWebAnalyticsRepository()

	now := time.Now().UTC().Truncate(time.Second)
	sessionDate := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	for _, table := range schema.WebAnalyticsTableNames {
		f.exec(t, schema.WebAnalyticsPartitionDDL(table, now))
	}

	// identifiedVisit writes a session of two pages that names the contact, as a flush of
	// its beats does, and returns what the projection is handed.
	identifiedVisit := func(t *testing.T, salt byte, contactID, email string) *domain.WebSession {
		t.Helper()
		sessionID := waUUIDv7At(now.Add(-10*time.Minute), salt)
		f.exec(t, `INSERT INTO web_sessions (session_date, id, created_at, updated_at, contact_email, contact_id, pageview_count, duration_ms)
			VALUES ($1, $2, $3, $3, $4, $5::uuid, 2, 2000)`, sessionDate, sessionID, now.Add(-10*time.Minute), email, contactID)
		for page := 1; page <= 2; page++ {
			f.exec(t, `INSERT INTO web_pages (session_date, session_id, tab_id, page_number, path, entered_at, exited_at, duration_ms, contact_email, contact_id)
				VALUES ($1, $2, 1, $3, '/pricing', $4, $4, 1000, $5, $6::uuid)`,
				sessionDate, sessionID, page, now.Add(-time.Duration(10-page)*time.Minute), email, contactID)
		}
		return &domain.WebSession{SessionDate: sessionDate, ID: sessionID}
	}
	// waiting reports how many other sessions of the database wait on a lock while running
	// a statement that holds the given text.
	waiting := func(statement string) int {
		var n int
		err := f.db.QueryRowContext(f.ctx, `SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock'
			  AND query LIKE '%' || $1 || '%' AND pid <> pg_backend_pid()`, statement).Scan(&n)
		if err != nil {
			return -1
		}
		return n
	}
	visitRows := func(t *testing.T, contactID string, session *domain.WebSession) int {
		t.Helper()
		return f.count(t, `SELECT count(*) FROM contact_timeline
			WHERE contact_id = $1::uuid OR entity_id = $2 OR entity_id LIKE $2 || ':%'`, contactID, session.ID)
	}

	t.Run("a projection that starts during a deletion waits, then writes nothing", func(t *testing.T) {
		id, email := f.newContact(t, "leaving")
		session := identifiedVisit(t, 0xD1, id, email)

		// The deletion, stopped once it has removed the contact's timeline and its row.
		tx, err := f.db.BeginTx(f.ctx, nil)
		require.NoError(t, err)
		defer func() { _ = tx.Rollback() }()
		_, err = tx.ExecContext(f.ctx, `DELETE FROM contact_timeline WHERE contact_id = $1::uuid`, id)
		require.NoError(t, err)
		_, err = tx.ExecContext(f.ctx, `DELETE FROM contact_segment_queue WHERE contact_id = $1::uuid`, id)
		require.NoError(t, err)
		_, err = tx.ExecContext(f.ctx, `DELETE FROM contacts WHERE id = $1::uuid`, id)
		require.NoError(t, err)

		projected := make(chan error, 1)
		go func() {
			projected <- repo.ProjectContactNavigation(f.ctx, f.workspaceID, []*domain.WebSession{session})
		}()

		require.Eventually(t, func() bool { return waiting("INSERT INTO contact_timeline") == 1 },
			10*time.Second, 20*time.Millisecond, "the projection should wait for the deletion")
		select {
		case err := <-projected:
			t.Fatalf("the projection finished before the deletion committed: %v", err)
		default:
		}

		require.NoError(t, tx.Commit())
		require.NoError(t, <-projected)

		assert.Zero(t, visitRows(t, id, session), "a visit is not written on the timeline of a contact that is gone")
		assert.Zero(t, f.count(t, `SELECT count(*) FROM contact_segment_queue WHERE contact_id = $1::uuid`, id))

		// And the next flush of the same visit, which projects it again, still writes nothing.
		require.NoError(t, repo.ProjectContactNavigation(f.ctx, f.workspaceID, []*domain.WebSession{session}))
		assert.Zero(t, visitRows(t, id, session))
	})

	t.Run("a deletion that starts during a projection waits, then removes what it wrote", func(t *testing.T) {
		id, email := f.newContact(t, "visiting")
		f.leaveTrace(t, id, email)
		session := identifiedVisit(t, 0xD2, id, email)
		// The contact is not queued, so the projection's first timeline row queues it.
		f.exec(t, `DELETE FROM contact_segment_queue WHERE contact_id = $1::uuid`, id)

		// The projection is stopped inside its first statement: it has locked the contact
		// and written its rows, and the trigger that queues the contact for its segments
		// waits on the table this transaction holds.
		gate, err := f.db.BeginTx(f.ctx, nil)
		require.NoError(t, err)
		defer func() { _ = gate.Rollback() }()
		_, err = gate.ExecContext(f.ctx, `LOCK TABLE contact_segment_queue IN ACCESS EXCLUSIVE MODE`)
		require.NoError(t, err)

		projected := make(chan error, 1)
		go func() {
			projected <- repo.ProjectContactNavigation(f.ctx, f.workspaceID, []*domain.WebSession{session})
		}()
		require.Eventually(t, func() bool { return waiting("INSERT INTO contact_timeline") == 1 },
			10*time.Second, 20*time.Millisecond, "the projection should be stopped inside its insert")

		type deletion struct {
			status int
			body   string
		}
		deleted := make(chan deletion, 1)
		go func() {
			status, body := f.delete(t, map[string]interface{}{"email": email})
			deleted <- deletion{status, body}
		}()

		// The deletion waits on the contact row the projection holds.
		require.Eventually(t, func() bool { return waiting("FROM contacts WHERE id = $1::uuid FOR UPDATE") == 1 },
			10*time.Second, 20*time.Millisecond, "the deletion should wait for the projection")
		select {
		case got := <-deleted:
			t.Fatalf("the deletion finished while the projection held the contact: %d %s", got.status, got.body)
		case err := <-projected:
			t.Fatalf("the projection finished while its queue was locked: %v", err)
		default:
		}

		require.NoError(t, gate.Rollback())
		require.NoError(t, <-projected)
		got := <-deleted
		require.Equal(t, 200, got.status, got.body)

		assert.Zero(t, f.count(t, `SELECT count(*) FROM contacts WHERE id = $1::uuid`, id))
		assert.Zero(t, visitRows(t, id, session), "the deletion removes the rows the projection wrote before it")
		assert.Zero(t, f.count(t, `SELECT count(*) FROM contact_segment_queue WHERE contact_id = $1::uuid`, id))
		f.assertErased(t, id, email)
	})
}
