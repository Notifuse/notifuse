//go:build integration
// +build integration

package integration

import (
	"net/http"
	"testing"
	"time"

	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/app"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/repository"
	"github.com/Notifuse/notifuse/tests/testutil"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// deletionAnswer is what contacts.delete answered a call a test runs beside another actor.
type deletionAnswer struct {
	status int
	body   string
}

// deleteBeside runs contacts.delete on its own goroutine.
func (f *deletionFixture) deleteBeside(t *testing.T, body map[string]interface{}) <-chan deletionAnswer {
	t.Helper()
	answered := make(chan deletionAnswer, 1)
	go func() {
		status, raw := f.delete(t, body)
		answered <- deletionAnswer{status, raw}
	}()
	return answered
}

// dailyRunBeside runs the workspace's data retention run on its own goroutine.
func (f *deletionFixture) dailyRunBeside(t *testing.T) <-chan error {
	t.Helper()
	application := f.suite.ServerManager.GetApp()
	retention := application.GetDataRetentionService()
	workspace, err := application.GetWorkspaceRepository().GetByID(f.ctx, f.workspaceID)
	require.NoError(t, err)
	defaults, err := retention.Defaults(f.ctx)
	require.NoError(t, err)
	ran := make(chan error, 1)
	go func() { ran <- retention.RunWorkspace(f.ctx, workspace, defaults) }()
	return ran
}

// A contact that changes address while it is being deleted is deleted at the address it
// holds when its row goes: forget_opt_outs forgets the refusals kept at that address, and
// leaves those another contact left at the address it held when the deletion started.
//
// The deletion is stopped twice: while it empties the provider events, when nothing holds the
// contact yet, and inside the statement that deletes the contact row, which it has locked.
func TestEmailChangeDuringDeleteForgetsOnlyCurrentAddress(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	suite := testutil.NewIntegrationTestSuite(t, func(cfg *config.Config) testutil.AppInterface { return app.NewApp(cfg) })
	defer func() { suite.Cleanup() }()
	f := newDeletionFixture(t, suite)

	id, first := f.newContact(t, "leaving")
	f.leaveTrace(t, id, first)
	current, later := "current-"+first, "later-"+first

	events := holdRows(t, f.ctx, f.db, "inbound_webhook_events", "UPDATE", uuidIs("OLD.contact_id", id))
	deleted := f.deleteBeside(t, map[string]interface{}{"contact_id": id, "forget_opt_outs": true})
	events.waitHeld("the deletion should stop while it empties the provider events")
	require.Equal(t, 1, f.count(t, `SELECT COUNT(*) FROM data_retention_erasure_queue WHERE contact_id = $1::uuid AND email = $2`, id, first),
		"the request is written, with the address the deletion started with")

	// The contact moves. Another contact takes the address it left, unsubscribes, complains,
	// and is deleted: both refusals are kept at that address.
	status, body := f.rename(t, id, current)
	require.Equal(t, http.StatusOK, status, body)
	otherID, _ := f.newContactAt(t, first)
	f.subscribe(t, otherID, "unsubscribed")
	f.leaveComplaint(t, first)
	f.leaveComplaint(t, current)
	status, body = f.delete(t, map[string]interface{}{"contact_id": otherID})
	require.Equal(t, http.StatusOK, status, body)
	unsubscribesAtFirst := func() int {
		return f.count(t, `SELECT COUNT(*) FROM contact_opt_out_hashes WHERE email_hash = contact_opt_out_hash($1) AND status = 'unsubscribed' AND source = 'delete'`, first)
	}
	require.Equal(t, 1, unsubscribesAtFirst())
	require.Equal(t, 1, f.hashes(t, first))
	require.Equal(t, 1, f.activeComplaints(t, first))

	row := holdRows(t, f.ctx, f.db, "contacts", "DELETE", uuidIs("OLD.id", id))
	events.open()
	row.waitHeld("the deletion should stop while it deletes the contact row")

	// A second change of address now waits for the deletion, and then finds nobody.
	type answer struct {
		status int
		body   string
	}
	moved := make(chan answer, 1)
	go func() {
		status, body := f.rename(t, id, later)
		moved <- answer{status, body}
	}()
	require.Eventually(t, func() bool { return f.waitingOn("FROM contacts c WHERE c.id = $1 FOR UPDATE") == 1 },
		30*time.Second, 20*time.Millisecond, "the change of address should wait for the deletion")
	select {
	case got := <-moved:
		t.Fatalf("the change of address finished while the deletion held the contact: %d %s", got.status, got.body)
	case got := <-deleted:
		t.Fatalf("the deletion finished while its row statement was held: %d %s", got.status, got.body)
	default:
	}

	row.open()
	got := <-deleted
	require.Equal(t, http.StatusOK, got.status, got.body)
	late := <-moved
	assert.Equal(t, http.StatusNotFound, late.status, late.body)

	assert.Zero(t, f.count(t, `SELECT COUNT(*) FROM contacts WHERE id = $1::uuid OR email IN ($2, $3, $4)`, id, first, current, later),
		"the contact is gone, and the late change of address created nobody")
	assert.Zero(t, f.hashes(t, current), "nothing is kept at the address the contact held when its row went")
	assert.Zero(t, f.activeComplaints(t, current))
	assert.Zero(t, f.hashes(t, later))
	assert.Equal(t, 1, unsubscribesAtFirst(), "the unsubscribe of the other contact is not forgotten")
	assert.Equal(t, 1, f.activeComplaints(t, first), "and neither is its complaint")
	assert.Equal(t, 1, f.hashes(t, first))
	f.assertErased(t, id, current)
	assert.Empty(t, scanWorkspaceForText(t, f.db, first), "rows still holding the first address")
}

// The daily data retention run finishes the erasure requests it finds. One that passes
// while a deletion is running must neither take the request of a contact that still
// exists, nor remove a request before everything it stands for is erased.
func TestRetentionDrainDuringDeleteKeepsRequest(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	suite := testutil.NewIntegrationTestSuite(t, func(cfg *config.Config) testutil.AppInterface { return app.NewApp(cfg) })
	defer func() { suite.Cleanup() }()
	f := newDeletionFixture(t, suite)
	requests := func(t *testing.T, contactID string) int {
		t.Helper()
		return f.count(t, `SELECT COUNT(*) FROM data_retention_erasure_queue WHERE contact_id = $1::uuid`, contactID)
	}

	t.Run("the run passes before the contact row is deleted: it leaves the contact and the request", func(t *testing.T) {
		id, email := f.newContact(t, "early")
		f.leaveTrace(t, id, email)
		messages := holdRows(t, f.ctx, f.db, "message_history", "UPDATE", uuidIs("OLD.contact_id", id))
		deleted := f.deleteBeside(t, map[string]interface{}{"email": email})
		messages.waitHeld("the deletion should stop while it ends the emails that wait")

		require.NoError(t, <-f.dailyRunBeside(t))

		assert.Equal(t, 1, messages.held(), "the deletion is still stopped")
		assert.Equal(t, 1, f.count(t, `SELECT COUNT(*) FROM contacts WHERE id = $1::uuid`, id))
		assert.Equal(t, 1, requests(t, id))
		assert.Equal(t, 1, f.count(t, `SELECT COUNT(*) FROM contact_timeline WHERE contact_id = $1::uuid AND kind = 'contact.created' AND entity_id = 'x'`, id),
			"the run erases nothing of a contact that still exists")

		messages.open()
		got := <-deleted
		require.Equal(t, http.StatusOK, got.status, got.body)
		f.assertErased(t, id, email)
	})

	t.Run("the run passes after the contact row is deleted: both finish the erasure, and the request goes last", func(t *testing.T) {
		id, email := f.newContact(t, "late")
		f.leaveTrace(t, id, email)
		timeline := holdRows(t, f.ctx, f.db, "contact_timeline", "DELETE", uuidIs("OLD.contact_id", id))
		deleted := f.deleteBeside(t, map[string]interface{}{"email": email})
		timeline.waitHeld("the deletion should stop while it deletes the timeline")
		require.Zero(t, f.count(t, `SELECT COUNT(*) FROM contacts WHERE id = $1::uuid`, id), "the contact row is gone")
		require.Equal(t, 1, requests(t, id))

		// The run takes the same request, and reaches the rows the deletion is deleting.
		ran := f.dailyRunBeside(t)
		require.Eventually(t, func() bool { return f.waitingOn("DELETE FROM contact_timeline WHERE contact_id") == 2 },
			30*time.Second, 20*time.Millisecond, "the run should wait behind the deletion")
		select {
		case err := <-ran:
			t.Fatalf("the run finished while the timeline was held: %v", err)
		case got := <-deleted:
			t.Fatalf("the deletion finished while the timeline was held: %d %s", got.status, got.body)
		default:
		}
		assert.Equal(t, 1, requests(t, id), "the request stays while the erasure is not complete")

		timeline.open()
		got := <-deleted
		require.Equal(t, http.StatusOK, got.status, got.body)
		require.NoError(t, <-ran)
		f.assertErased(t, id, email)

		// A run that follows at once erases again, and leaves the request as well.
		require.NoError(t, <-f.dailyRunBeside(t))
		f.assertErased(t, id, email)

		f.aDayLater(t, email)
		require.NoError(t, <-f.dailyRunBeside(t))
		assert.Zero(t, requests(t, id), "the run of the next day closes it")
	})
}

// An address is free as soon as the row of the contact that held it is deleted, while the
// rest of that contact's erasure is still running. A contact created at the address in that
// window keeps everything written for it: the erasure reaches the deleted contact's rows by
// its id, and leaves the rows at an address somebody holds.
func TestAddressReuseKeepsNewHolderDataOnErasure(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	suite := testutil.NewIntegrationTestSuite(t, func(cfg *config.Config) testutil.AppInterface { return app.NewApp(cfg) })
	defer func() { suite.Cleanup() }()
	f := newDeletionFixture(t, suite)

	goneID, email := f.newContact(t, "reused")
	f.leaveTrace(t, goneID, email)
	timeline := holdRows(t, f.ctx, f.db, "contact_timeline", "DELETE", uuidIs("OLD.contact_id", goneID))
	deleted := f.deleteBeside(t, map[string]interface{}{"contact_id": goneID})
	timeline.waitHeld("the deletion should stop while it deletes the timeline")
	require.Zero(t, f.count(t, `SELECT COUNT(*) FROM contacts WHERE email = $1`, email), "the address is free")

	holderID, _ := f.newContactAt(t, email)
	require.NotEqual(t, goneID, holderID)
	f.leaveTrace(t, holderID, email)
	f.leaveAddressRows(t, email, "")
	f.exec(t, `INSERT INTO webhook_deliveries (id, subscription_id, event_type, payload) VALUES ($1, 'sub-erasure', 'list.subscribed', jsonb_build_object('email', $2::text))`,
		uuid.New().String(), email)
	holderRows := f.rowsNaming(t, holderID)

	require.Equal(t, 1, timeline.held(), "the deletion is still stopped")
	timeline.open()
	got := <-deleted
	require.Equal(t, http.StatusOK, got.status, got.body)

	assert.Empty(t, f.rowsNaming(t, goneID), "the rows of the deleted contact are erased by its id")
	assert.Equal(t, 1, f.recentRequests(t, goneID))
	assert.Equal(t, 1, f.count(t, `SELECT COUNT(*) FROM contacts WHERE id = $1::uuid AND email = $2`, holderID, email))
	assert.Equal(t, holderRows, f.rowsNaming(t, holderID), "the new holder keeps every row, its webhook delivery included")
	assert.Equal(t, oneRowPerAddressTable, f.addressRows(t, email, holderID))
	assert.Equal(t, oneRowPerAddressTable, f.addressRows(t, email, ""), "rows that name no contact stay while somebody holds the address")
	assert.Equal(t, 1, f.count(t, `SELECT COUNT(*) FROM webhook_deliveries WHERE event_type = 'list.subscribed' AND payload->>'email' = $1`, email),
		"a delivery without an id stays while somebody holds the address")

	// The daily run erases again, and touches nothing of the new holder.
	f.dailyRun(t)
	assert.Equal(t, holderRows, f.rowsNaming(t, holderID))
	assert.Equal(t, oneRowPerAddressTable, f.addressRows(t, email, holderID))
}

// A subscription written while its contact is being deleted must wait for the deletion and
// then find nobody: a membership written beside the deletion would survive it, since no
// later erasure pass deletes list rows.
//
// The deletion is stopped inside the statement that deletes the contact row: it holds the
// row and has already deleted the contact's list rows.
func TestListSubscribeDuringDeleteLeavesNoMembership(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	suite := testutil.NewIntegrationTestSuite(t, func(cfg *config.Config) testutil.AppInterface { return app.NewApp(cfg) })
	defer func() { suite.Cleanup() }()
	f := newDeletionFixture(t, suite)
	lists := repository.NewContactListRepository(suite.ServerManager.GetApp().GetWorkspaceRepository())

	id, email := f.newContact(t, "leaving")
	other, err := suite.DataFactory.CreateList(f.workspaceID)
	require.NoError(t, err)

	row := holdRows(t, f.ctx, f.db, "contacts", "DELETE", uuidIs("OLD.id", id))
	deleted := f.deleteBeside(t, map[string]interface{}{"contact_id": id})
	row.waitHeld("the deletion should stop while it deletes the contact row")

	added := make(chan error, 1)
	go func() {
		now := time.Now().UTC()
		added <- lists.AddContactToList(f.ctx, f.workspaceID, &domain.ContactList{
			ContactID: id, ListID: f.listID, Status: domain.ContactListStatusActive, CreatedAt: now, UpdatedAt: now,
		})
	}()
	bulk := make(chan error, 1)
	go func() {
		bulk <- lists.BulkAddContactsToLists(f.ctx, f.workspaceID, []string{id}, []string{other.ID}, domain.ContactListStatusActive)
	}()

	require.Eventually(t, func() bool { return f.waitingOn("FOR KEY SHARE") == 2 },
		30*time.Second, 20*time.Millisecond, "both subscriptions should wait for the deletion")
	select {
	case err := <-added:
		t.Fatalf("the subscription finished while the deletion held the contact: %v", err)
	case err := <-bulk:
		t.Fatalf("the bulk subscription finished while the deletion held the contact: %v", err)
	case got := <-deleted:
		t.Fatalf("the deletion finished while its row statement was held: %d %s", got.status, got.body)
	default:
	}

	row.open()
	got := <-deleted
	require.Equal(t, http.StatusOK, got.status, got.body)
	assert.ErrorIs(t, <-added, domain.ErrContactNotFound, "the subscription finds nobody once the deletion is done")
	assert.NoError(t, <-bulk, "the bulk subscription skips a contact that is gone")

	assert.Zero(t, f.count(t, `SELECT COUNT(*) FROM contact_lists WHERE contact_id = $1::uuid`, id),
		"no membership survives the deletion")
	assert.Zero(t, f.count(t, `SELECT COUNT(*) FROM contacts WHERE id = $1::uuid OR email = $2`, id, email))
}

// A segment match written while its contact is being deleted must wait for the deletion and
// then find nobody: a membership written beside the deletion would survive it, count in the
// segment, and announce the erased contact to webhook subscribers.
//
// The deletion is stopped inside the statement that deletes the contact row.
func TestSegmentMatchDuringDeleteLeavesNoMembership(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	suite := testutil.NewIntegrationTestSuite(t, func(cfg *config.Config) testutil.AppInterface { return app.NewApp(cfg) })
	defer func() { suite.Cleanup() }()
	f := newDeletionFixture(t, suite)
	segments := repository.NewSegmentRepository(suite.ServerManager.GetApp().GetWorkspaceRepository())
	f.exec(t, `UPDATE webhook_subscriptions SET settings = '{"event_types": ["contact.deleted", "segment.left", "segment.joined"]}'::jsonb
		WHERE id = 'sub-erasure'`)

	id, _ := f.newContact(t, "leaving")

	row := holdRows(t, f.ctx, f.db, "contacts", "DELETE", uuidIs("OLD.id", id))
	deleted := f.deleteBeside(t, map[string]interface{}{"contact_id": id})
	row.waitHeld("the deletion should stop while it deletes the contact row")

	matched := make(chan error, 1)
	go func() { matched <- segments.AddContactToSegment(f.ctx, f.workspaceID, id, "seg-erasure", 1) }()

	require.Eventually(t, func() bool { return f.waitingOn("INSERT INTO contact_segments") == 1 },
		30*time.Second, 20*time.Millisecond, "the segment match should wait for the deletion")
	select {
	case err := <-matched:
		t.Fatalf("the segment match finished while the deletion held the contact: %v", err)
	default:
	}

	row.open()
	got := <-deleted
	require.Equal(t, http.StatusOK, got.status, got.body)
	assert.NoError(t, <-matched, "the match skips a contact that is gone")

	assert.Zero(t, f.count(t, `SELECT COUNT(*) FROM contact_segments WHERE contact_id = $1::uuid`, id),
		"no membership survives the deletion")
	assert.Zero(t, f.count(t, `SELECT COUNT(*) FROM webhook_deliveries WHERE event_type = 'segment.joined'`),
		"nobody is told the erased contact joined the segment")
}
