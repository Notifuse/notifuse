//go:build integration
// +build integration

package integration

import (
	"net/http"
	"testing"
	"time"

	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/app"
	"github.com/Notifuse/notifuse/tests/testutil"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A write that was in flight when a contact was deleted can land behind the erasure. The
// request of the deletion is kept for a later run, which erases again and closes it.
func TestErasureRequestIsClosedByALaterRun(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	suite := testutil.NewIntegrationTestSuite(t, func(cfg *config.Config) testutil.AppInterface { return app.NewApp(cfg) })
	defer func() { suite.Cleanup() }()
	f := newDeletionFixture(t, suite)

	remove := func(t *testing.T, body map[string]interface{}) {
		t.Helper()
		code, raw := f.delete(t, body)
		require.Equal(t, http.StatusOK, code, raw)
	}

	t.Run("a row written after the first pass is erased by the next one", func(t *testing.T) {
		id, email := f.newContact(t, "late")
		f.leaveTrace(t, id, email)
		remove(t, map[string]interface{}{"contact_id": id})
		f.assertErased(t, id, email)

		f.leaveAddressRows(t, email, id)
		f.exec(t, `INSERT INTO custom_events (external_id, contact_id, event_name, properties, occurred_at, source, created_at, updated_at)
			VALUES ($1, $2::uuid, 'purchase', '{}'::jsonb, NOW(), 'api', NOW(), NOW())`, uuid.New().String(), id)
		require.NotEmpty(t, f.rowsNaming(t, id), "the control failed: nothing landed late")

		f.aDayLater(t, email)
		f.dailyRun(t)
		assert.Empty(t, f.rowsNaming(t, id))
		assert.Empty(t, scanWorkspaceForText(t, f.db, email))
		assert.Zero(t, f.requests(t, email))
	})

	t.Run("a deletion taken up again long after starts the hour again", func(t *testing.T) {
		id, email := f.newContact(t, "given-up")
		f.leaveTrace(t, id, email)
		_, err := f.erasure.OpenRequest(f.ctx, f.workspaceID, id, email)
		require.NoError(t, err)
		f.aDayLater(t, email)

		remove(t, map[string]interface{}{"contact_id": id})
		f.assertErased(t, id, email)
	})

	t.Run("a request that comes of age during a pass is kept", func(t *testing.T) {
		id, email := f.newContact(t, "of-age")
		f.leaveTrace(t, id, email)
		f.stopAfterContactRow(t, id, email)
		timeline := holdRows(t, f.ctx, f.db, "contact_timeline", "DELETE", uuidIs("OLD.contact_id", id))
		ran := f.dailyRunBeside(t)
		timeline.waitHeld("the run should stop while it deletes the timeline")
		f.aDayLater(t, email)
		require.Equal(t, 1, timeline.held(), "the run is still stopped")
		timeline.open()
		require.NoError(t, <-ran)

		assert.Empty(t, f.rowsNaming(t, id))
		assert.Equal(t, 1, f.requests(t, email), "the pass began before the request was old enough")
		f.dailyRun(t)
		assert.Zero(t, f.requests(t, email), "the next pass began after")
	})

	t.Run("an old request whose pass fails is kept, and closed once a pass succeeds", func(t *testing.T) {
		id, email := f.newContact(t, "failing")
		f.leaveTrace(t, id, email)
		f.stopAfterContactRow(t, id, email)
		f.aDayLater(t, email)
		f.exec(t, `CREATE FUNCTION test_refuse_erasure() RETURNS trigger AS $$ BEGIN RAISE EXCEPTION 'refused by the test'; END $$ LANGUAGE plpgsql`)
		f.exec(t, `CREATE TRIGGER test_refuse_erasure BEFORE DELETE ON custom_events FOR EACH ROW EXECUTE FUNCTION test_refuse_erasure()`)

		f.dailyRun(t)
		assert.Equal(t, 1, f.requests(t, email))
		assert.NotEmpty(t, f.rowsNaming(t, id), "the control failed: the pass was not refused")

		f.exec(t, `DROP TRIGGER test_refuse_erasure ON custom_events`)
		f.exec(t, `DROP FUNCTION test_refuse_erasure()`)
		f.aDayLater(t, email)
		f.dailyRun(t)
		assert.Empty(t, f.rowsNaming(t, id))
		assert.Zero(t, f.requests(t, email))
	})

	t.Run("until its request is closed, a deletion can be asked again by id", func(t *testing.T) {
		id, email := f.newContact(t, "asked-again")
		f.subscribe(t, id, "unsubscribed")
		remove(t, map[string]interface{}{"contact_id": id})
		require.Equal(t, 1, f.hashes(t, email))

		remove(t, map[string]interface{}{"contact_id": id})
		assert.Equal(t, 1, f.hashes(t, email))

		f.aDayLater(t, email)
		f.dailyRun(t)
		code, raw := f.delete(t, map[string]interface{}{"contact_id": id})
		assert.Equal(t, http.StatusNotFound, code, raw)
	})

	t.Run("asked again by id with forget_opt_outs, an interrupted deletion is finished and the opt-outs are kept", func(t *testing.T) {
		id, email := f.newContact(t, "interrupted")
		f.subscribe(t, id, "unsubscribed")
		f.leaveTrace(t, id, email)
		f.stopAfterContactRow(t, id, email)
		require.NotEmpty(t, f.rowsNaming(t, id), "the control failed: nothing was left to erase")

		code, raw := f.delete(t, map[string]interface{}{"contact_id": id, "forget_opt_outs": true})
		assert.Equal(t, http.StatusNotFound, code, raw)
		assert.Empty(t, f.rowsNaming(t, id))
		assert.Equal(t, 1, f.hashes(t, email))
	})

	// The refusals at the address may no longer be those of the contact named.
	t.Run("a deleted contact named by its id does not make the opt-outs of a later holder forgotten", func(t *testing.T) {
		id, email := f.newContact(t, "earlier-holder")
		remove(t, map[string]interface{}{"contact_id": id, "forget_opt_outs": true})
		laterID, _ := f.newContactAt(t, email)
		f.subscribe(t, laterID, "unsubscribed")
		f.leaveComplaint(t, email)
		remove(t, map[string]interface{}{"contact_id": laterID})
		require.Equal(t, 1, f.hashes(t, email))

		code, raw := f.delete(t, map[string]interface{}{"contact_id": id, "forget_opt_outs": true})
		assert.Equal(t, http.StatusNotFound, code, raw)
		require.Equal(t, 1, f.hashes(t, email))
		assert.Equal(t, 1, f.activeComplaints(t, email))
		thirdID, _ := f.newContactAt(t, email)
		assert.Equal(t, "unsubscribed", f.listStatus(t, thirdID))

		// Whoever names the address asks for all of them.
		remove(t, map[string]interface{}{"contact_id": thirdID})
		remove(t, map[string]interface{}{"email": email, "forget_opt_outs": true})
		assert.Zero(t, f.hashes(t, email))
		assert.Zero(t, f.activeComplaints(t, email))
	})

	// More requests than one page of the queue, all enqueued at the same instant: the cursor
	// goes through them by id, whether they are closed or kept.
	t.Run("one run goes through every request, kept or closed", func(t *testing.T) {
		const each = 250
		for _, age := range []string{"1 day", "0"} {
			f.exec(t, `INSERT INTO data_retention_erasure_queue (email, enqueued_at)
				SELECT 'paged-' || $2::text || '-' || n || '@example.com', NOW() - $2::text::interval FROM generate_series(1, $1) n`, each, age)
		}
		f.exec(t, `INSERT INTO inbound_webhook_events (id, type, source, integration_id, recipient_email, raw_payload, timestamp, created_at)
			SELECT gen_random_uuid(), 'bounce', 'ses', 'int-1', email, '{}', NOW(), NOW() FROM data_retention_erasure_queue WHERE email LIKE 'paged-%'`)

		start := time.Now()
		f.dailyRun(t)
		t.Logf("the run took %s", time.Since(start))

		assert.Zero(t, f.count(t, `SELECT COUNT(*) FROM inbound_webhook_events WHERE recipient_email LIKE 'paged-%'`), "every request was erased")
		assert.Zero(t, f.count(t, `SELECT COUNT(*) FROM data_retention_erasure_queue WHERE email LIKE 'paged-1 day-%'`), "the old ones are closed")
		assert.Equal(t, each, f.count(t, `SELECT COUNT(*) FROM data_retention_erasure_queue WHERE email LIKE 'paged-0-%'`), "the recent ones are kept")
	})
}
