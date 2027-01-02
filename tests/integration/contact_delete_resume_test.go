//go:build integration
// +build integration

package integration

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"strings"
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

// deletionFixture sets the states a contact deletion can be found in, in SQL and through the
// repository steps the deletion itself runs, and reads what is left afterwards.
type deletionFixture struct {
	ctx         context.Context
	suite       *testutil.IntegrationTestSuite
	db          *sql.DB
	workspaceID string
	erasure     domain.ContactErasureRepository
	listID      string
	automation  string
}

func newDeletionFixture(t *testing.T, suite *testutil.IntegrationTestSuite) *deletionFixture {
	t.Helper()
	factory, client := suite.DataFactory, suite.APIClient
	user, err := factory.CreateUser()
	require.NoError(t, err)
	workspace, err := factory.CreateWorkspace()
	require.NoError(t, err)
	require.NoError(t, factory.AddUserToWorkspace(user.ID, workspace.ID, "owner"))
	require.NoError(t, client.Login(user.Email, "password"))
	client.SetWorkspaceID(workspace.ID)
	db, err := factory.GetWorkspaceDB(workspace.ID)
	require.NoError(t, err)
	list, err := factory.CreateList(workspace.ID)
	require.NoError(t, err)
	automation, err := factory.CreateAutomation(workspace.ID)
	require.NoError(t, err)

	f := &deletionFixture{
		ctx: context.Background(), suite: suite, db: db, workspaceID: workspace.ID,
		erasure: repository.NewContactErasureRepository(suite.ServerManager.GetApp().GetWorkspaceRepository()),
		listID:  list.ID, automation: automation.ID,
	}
	f.exec(t, `INSERT INTO segments (id, name, color, tree, timezone, version, status, generated_sql, generated_args)
		VALUES ('seg-erasure', 'All', 'blue', '{}'::jsonb, 'UTC', 1, 'active', 'SELECT 1', '[]'::jsonb)`)
	// A subscriber, so that the deletion queues the two events it sends.
	f.exec(t, `INSERT INTO webhook_subscriptions (id, name, url, secret, settings, enabled)
		VALUES ('sub-erasure', 'crm', 'https://crm.example.com/hook', 'whsec_x', '{"event_types": ["contact.deleted", "segment.left"]}'::jsonb, true)`)
	return f
}

func (f *deletionFixture) exec(t *testing.T, query string, args ...interface{}) {
	t.Helper()
	_, err := f.db.ExecContext(f.ctx, query, args...)
	require.NoError(t, err, query)
}

func (f *deletionFixture) count(t *testing.T, query string, args ...interface{}) int {
	t.Helper()
	var n int
	require.NoError(t, f.db.QueryRowContext(f.ctx, query, args...).Scan(&n), query)
	return n
}

// newContact creates a contact and returns its id and the address it holds.
func (f *deletionFixture) newContact(t *testing.T, prefix string) (id, email string) {
	t.Helper()
	return f.newContactAt(t, fmt.Sprintf("%s-%s@example.com", prefix, strings.ToLower(uuid.New().String()[:8])))
}

func (f *deletionFixture) newContactAt(t *testing.T, email string) (string, string) {
	t.Helper()
	_, err := f.suite.DataFactory.CreateContact(f.workspaceID, testutil.WithContactEmail(email))
	require.NoError(t, err)
	id, err := f.suite.DataFactory.ContactIDOf(f.workspaceID, email)
	require.NoError(t, err)
	return id, email
}

// leaveTrace writes, for a contact that exists, a row in every table that names a contact by
// its id: its own tables, and the tables that keep an address beside the id.
func (f *deletionFixture) leaveTrace(t *testing.T, id, email string) {
	t.Helper()
	// An address that returns gets its opt-outs back on its list rows: the row may exist.
	f.exec(t, `INSERT INTO contact_lists (contact_id, list_id, status) VALUES ($1::uuid, $2, 'unsubscribed')
		ON CONFLICT (contact_id, list_id) DO UPDATE SET status = EXCLUDED.status`, id, f.listID)
	f.exec(t, `INSERT INTO contact_segments (contact_id, segment_id, version, matched_at) VALUES ($1::uuid, 'seg-erasure', 1, NOW())`, id)
	f.exec(t, `INSERT INTO contact_segment_queue (contact_id, queued_at) VALUES ($1::uuid, NOW()) ON CONFLICT (contact_id) DO NOTHING`, id)
	f.exec(t, `INSERT INTO contact_timeline (id, contact_id, operation, entity_type, kind, entity_id, changes, created_at)
		VALUES ($1, $2::uuid, 'insert', 'contact', 'contact.created', 'x', '{}'::jsonb, NOW())`, uuid.New().String(), id)
	f.exec(t, `INSERT INTO custom_events (external_id, contact_id, event_name, properties, occurred_at, source, created_at, updated_at)
		VALUES ($1, $2::uuid, 'purchase', $3::jsonb, NOW(), 'api', NOW(), NOW())`, uuid.New().String(), id, fmt.Sprintf(`{"buyer":%q}`, email))
	journey := uuid.New().String()
	f.exec(t, `INSERT INTO contact_automations (id, automation_id, contact_id, status, context) VALUES ($1, $2, $3::uuid, 'completed', $4::jsonb)`,
		journey, f.automation, id, fmt.Sprintf(`{"trigger_event":{"email":%q}}`, email))
	f.exec(t, `INSERT INTO automation_trigger_log (id, automation_id, contact_id) VALUES ($1, $2, $3::uuid)`, uuid.New().String(), f.automation, id)
	f.exec(t, `INSERT INTO contact_engagement (contact_id, last_engaged_at) VALUES ($1::uuid, NOW()) ON CONFLICT (contact_id) DO NOTHING`, id)
	f.leaveAddressRows(t, email, id)
	// A delivery written since contacts have an id names its contact.
	f.exec(t, `INSERT INTO webhook_deliveries (id, subscription_id, event_type, payload)
		VALUES ($1, 'sub-erasure', 'contact.updated', jsonb_build_object('contact', jsonb_build_object('id', $2::text, 'email', $3::text)))`,
		uuid.New().String(), id, email)
}

// leaveAddressRows writes an email that waits, a message, a provider event and a web session at an
// address. contactID is the contact they name, or empty for rows that name none: rows from
// before contacts had an id, a provider event stored before its contact, a send to an
// address that has no contact. An email that waits always names a contact that exists, or none:
// see leavePastAddressRows.
func (f *deletionFixture) leaveAddressRows(t *testing.T, email, contactID string) {
	t.Helper()
	id := sql.NullString{String: contactID, Valid: contactID != ""}
	waiting := uuid.New().String()
	f.exec(t, `INSERT INTO message_history (id, contact_email, contact_id, template_id, channel, message_data, status, created_at, updated_at)
		VALUES ($1, $2, $3::uuid, 'tpl-1', 'email', '{}', 'pending', NOW(), NOW())`, waiting, email, id)
	f.exec(t, `INSERT INTO send_requests (id, source_kind, source_id, role, commercial, priority, contact_email, contact_id, template_id, status, eligible_at, expires_at, max_attempts)
		VALUES ($1, 'broadcast', 'b-1', 'marketing', true, 5, $2, $3::uuid, 'tpl-1', 'queued', NOW() + INTERVAL '1 hour', NOW() + INTERVAL '1 day', 3)`, waiting, email, id)
	f.leavePastAddressRows(t, email, contactID)
}

// leavePastAddressRows writes what leaveAddressRows does, without the email that waits. An email
// is asked for with its contact locked, so none waits for a contact that is gone.
func (f *deletionFixture) leavePastAddressRows(t *testing.T, email, contactID string) {
	t.Helper()
	id := sql.NullString{String: contactID, Valid: contactID != ""}
	f.exec(t, `INSERT INTO message_history (id, contact_email, contact_id, template_id, template_version, channel, message_data, sent_at, created_at, updated_at)
		VALUES ($1, $2, $3::uuid, 'tpl-1', 1, 'email', $4::jsonb, NOW(), NOW(), NOW())`,
		uuid.New().String(), email, id, fmt.Sprintf(`{"data":{"contact":{"email":%q}}}`, email))
	f.exec(t, `INSERT INTO inbound_webhook_events (id, type, source, integration_id, recipient_email, contact_id, raw_payload, timestamp, created_at)
		VALUES ($1, 'bounce', 'ses', 'int-1', $2, $3::uuid, $4, NOW(), NOW())`,
		uuid.New().String(), email, id, fmt.Sprintf(`{"to":%q}`, email))
	f.exec(t, `INSERT INTO web_sessions (session_date, id, created_at, updated_at, contact_email, contact_id)
		VALUES (CURRENT_DATE, gen_random_uuid(), NOW(), NOW(), $1, $2::uuid)`, email, id)
}

// addressRows counts, in the four tables that keep an address, the rows at an address that
// name the given contact, or no contact when contactID is empty.
func (f *deletionFixture) addressRows(t *testing.T, email, contactID string) map[string]int {
	t.Helper()
	rows := map[string]int{}
	for table, column := range map[string]string{
		"send_requests": "contact_email", "message_history": "contact_email",
		"inbound_webhook_events": "recipient_email", "web_sessions": "contact_email",
	} {
		rows[table] = f.count(t, fmt.Sprintf(`SELECT COUNT(*) FROM %s WHERE %s = $1 AND contact_id IS NOT DISTINCT FROM NULLIF($2, '')::uuid`, table, column),
			email, contactID)
	}
	return rows
}

var oneRowPerAddressTable = map[string]int{"send_requests": 1, "message_history": 2, "inbound_webhook_events": 1, "web_sessions": 1}
var noAddressRow = map[string]int{"send_requests": 0, "message_history": 0, "inbound_webhook_events": 0, "web_sessions": 0}

// rowsNaming returns "table (n)" for every table of the workspace whose contact_id column
// still holds the id: the tables are read from the catalogue, so one added later is covered.
// The erasure requests are left out: see requests.
func (f *deletionFixture) rowsNaming(t *testing.T, contactID string) []string {
	t.Helper()
	rows, err := f.db.QueryContext(f.ctx, `SELECT c.table_name FROM information_schema.columns c
		JOIN information_schema.tables tb ON tb.table_schema = c.table_schema AND tb.table_name = c.table_name
		WHERE c.table_schema = 'public' AND tb.table_type = 'BASE TABLE' AND c.column_name = 'contact_id'
		AND c.table_name <> 'data_retention_erasure_queue'
		AND NOT EXISTS (SELECT 1 FROM pg_inherits i WHERE i.inhrelid = format('%I', c.table_name)::regclass)
		ORDER BY c.table_name`)
	require.NoError(t, err)
	var tables []string
	for rows.Next() {
		var table string
		require.NoError(t, rows.Scan(&table))
		tables = append(tables, table)
	}
	require.NoError(t, rows.Close())
	require.Contains(t, tables, "contact_timeline")
	require.Contains(t, tables, "web_sessions")

	var found []string
	for _, table := range tables {
		if n := f.count(t, fmt.Sprintf(`SELECT COUNT(*) FROM %q WHERE contact_id = $1::uuid`, table), contactID); n > 0 {
			found = append(found, fmt.Sprintf("%s (%d)", table, n))
		}
	}
	// Deliveries name their contact inside the payload. The two events a deletion sends stay.
	if n := f.count(t, `SELECT COUNT(*) FROM webhook_deliveries WHERE event_type NOT IN ('contact.deleted', 'segment.left')
		AND COALESCE(payload->>'contact_id', payload->'contact'->>'id', payload->'custom_event'->>'contact_id') = $1`, contactID); n > 0 {
		found = append(found, fmt.Sprintf("webhook_deliveries (%d)", n))
	}
	return found
}

// assertErased checks that nothing names the contact any more, by its id or by the address it
// held, and that its erasure request is kept: the pass that just ended followed the deletion
// too closely to close it.
func (f *deletionFixture) assertErased(t *testing.T, contactID, email string) {
	t.Helper()
	assert.Empty(t, f.rowsNaming(t, contactID), "rows still naming the contact")
	assert.Empty(t, scanWorkspaceForText(t, f.db, email), "rows still holding the address")
	assert.Equal(t, 1, f.recentRequests(t, contactID), "the request stays for the next daily run")
	assert.Zero(t, f.count(t, `SELECT COUNT(*) FROM data_retention_erasure_queue WHERE contact_id IS NULL AND email = $1`, email), "and is the only one")
}

// recentRequests counts the erasure requests of a contact that are less than an hour old.
func (f *deletionFixture) recentRequests(t *testing.T, contactID string) int {
	t.Helper()
	return f.count(t, `SELECT COUNT(*) FROM data_retention_erasure_queue WHERE contact_id = $1::uuid AND enqueued_at > NOW() - INTERVAL '1 hour'`, contactID)
}

// requests counts the erasure requests at an address.
func (f *deletionFixture) requests(t *testing.T, email string) int {
	t.Helper()
	return f.count(t, `SELECT COUNT(*) FROM data_retention_erasure_queue WHERE email = $1`, email)
}

// aDayLater makes the erasure requests at an address as old as the next daily run finds them.
func (f *deletionFixture) aDayLater(t *testing.T, email string) {
	t.Helper()
	f.exec(t, `UPDATE data_retention_erasure_queue SET enqueued_at = enqueued_at - INTERVAL '1 day' WHERE email = $1`, email)
}

func (f *deletionFixture) delete(t *testing.T, body map[string]interface{}) (int, string) {
	t.Helper()
	body["workspace_id"] = f.workspaceID
	resp, err := f.suite.APIClient.Post("/api/contacts.delete", body)
	require.NoError(t, err)
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	return resp.StatusCode, string(raw)
}

// dailyRun runs the data retention run of the workspace, which finishes the erasure requests
// of the contacts that are gone, whether or not a retention policy is set.
func (f *deletionFixture) dailyRun(t *testing.T) {
	t.Helper()
	application := f.suite.ServerManager.GetApp()
	retention := application.GetDataRetentionService()
	workspace, err := application.GetWorkspaceRepository().GetByID(f.ctx, f.workspaceID)
	require.NoError(t, err)
	defaults, err := retention.Defaults(f.ctx)
	require.NoError(t, err)
	require.NoError(t, retention.RunWorkspace(f.ctx, workspace, defaults))
}

// stopAfterContactRow leaves a deletion where it stands once the contact row is committed:
// the request written, the list rows gone with their opt-outs hashed, the contact row
// deleted, and everything else still there. It runs the repository steps of the deletion.
func (f *deletionFixture) stopAfterContactRow(t *testing.T, contactID, email string) *domain.ErasureRequest {
	t.Helper()
	request, err := f.erasure.OpenRequest(f.ctx, f.workspaceID, contactID, email)
	require.NoError(t, err)
	held, deleted, err := f.erasure.DeleteContact(f.ctx, f.workspaceID, *request, false, domain.OptOutHashSourceDelete)
	require.NoError(t, err)
	require.True(t, deleted)
	request.Email = held
	require.NotEmpty(t, f.rowsNaming(t, contactID), "the control failed: nothing is left to finish")
	return request
}

func (f *deletionFixture) hashes(t *testing.T, email string) int {
	t.Helper()
	return countHashesFor(t, f.db, email)
}

// leaveComplaint leaves an address as a complaint does: stopped, whoever holds it.
func (f *deletionFixture) leaveComplaint(t *testing.T, email string) {
	t.Helper()
	f.exec(t, `INSERT INTO address_states (address_hash) VALUES (contact_opt_out_hash($1)) ON CONFLICT DO NOTHING`, email)
	f.exec(t, `INSERT INTO suppressions (address_hash, cause, active, suppressed_at) VALUES (contact_opt_out_hash($1), 'complaint', true, NOW())`, email)
}

// activeComplaints counts the complaints that stop an address.
func (f *deletionFixture) activeComplaints(t *testing.T, email string) int {
	t.Helper()
	return f.count(t, `SELECT COUNT(*) FROM suppressions WHERE address_hash = contact_opt_out_hash($1) AND cause = 'complaint' AND active`, email)
}

// TestContactDeleteFinishesWhatItStarted covers the deletion of a contact designated by its
// id, and every way a deletion that stopped is finished: by a new call, by id or by address,
// and by the daily run. The states are set in SQL and by the deletion's own repository steps.
func TestContactDeleteFinishesWhatItStarted(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	suite := testutil.NewIntegrationTestSuite(t, func(cfg *config.Config) testutil.AppInterface {
		return app.NewApp(cfg)
	})
	defer suite.Cleanup()
	f := newDeletionFixture(t, suite)

	t.Run("a contact designated by its id is deleted, with the rows kept at its address", func(t *testing.T) {
		id, email := f.newContact(t, "by-id")
		f.leaveTrace(t, id, email)
		f.leaveAddressRows(t, email, "")
		// A delivery from before contacts had an id only carries the address.
		f.exec(t, `INSERT INTO webhook_deliveries (id, subscription_id, event_type, payload) VALUES ($1, 'sub-erasure', 'list.subscribed', jsonb_build_object('email', $2::text))`,
			uuid.New().String(), email)

		code, raw := f.delete(t, map[string]interface{}{"contact_id": strings.ToUpper(id)})
		require.Equal(t, http.StatusOK, code, raw)

		f.assertErased(t, id, email)
		assert.Zero(t, f.count(t, `SELECT COUNT(*) FROM contacts WHERE id = $1::uuid`, id))
		assert.Equal(t, 1, f.hashes(t, email), "the unsubscribe survives as a hash")
		assert.Equal(t, 1, f.count(t, `SELECT COUNT(*) FROM webhook_deliveries WHERE event_type = 'contact.deleted' AND payload->'contact'->>'id' = $1`, id))
		assert.Equal(t, 1, f.count(t, `SELECT COUNT(*) FROM webhook_deliveries WHERE event_type = 'segment.left' AND payload->>'contact_id' = $1 AND payload->>'email' = $2`, id, email),
			"segment.left still names the address, although the contact row was gone when the membership went")
		// Two emails named the contact, and two its address alone: one of each was sent, and one waited.
		assert.Equal(t, 4, f.count(t, `SELECT COUNT(*) FROM message_history WHERE contact_email = 'DELETED_EMAIL' AND contact_id IS NULL AND message_data = '{}'::jsonb`),
			"every message is redacted in place")
		assert.Equal(t, 2, f.count(t, `SELECT COUNT(*) FROM message_history WHERE status = 'skipped' AND cause = 'contact_deleted' AND sent_at IS NULL`),
			"the emails that waited never leave")
	})

	t.Run("an id with the email its contact holds designates that contact", func(t *testing.T) {
		id, email := f.newContact(t, "both")
		f.leaveTrace(t, id, email)
		code, raw := f.delete(t, map[string]interface{}{"contact_id": id, "email": strings.ToUpper(email)})
		require.Equal(t, http.StatusOK, code, raw)
		f.assertErased(t, id, email)
	})

	t.Run("an id with the email of another contact is a conflict, and deletes nobody", func(t *testing.T) {
		id, email := f.newContact(t, "mine")
		otherID, other := f.newContact(t, "theirs")
		f.leaveTrace(t, id, email)
		f.leaveTrace(t, otherID, other)

		code, raw := f.delete(t, map[string]interface{}{"contact_id": id, "email": other})
		require.Equal(t, http.StatusConflict, code, raw)

		assert.Equal(t, 2, f.count(t, `SELECT COUNT(*) FROM contacts WHERE id IN ($1::uuid, $2::uuid)`, id, otherID))
		assert.Zero(t, f.count(t, `SELECT COUNT(*) FROM data_retention_erasure_queue WHERE contact_id IN ($1::uuid, $2::uuid)`, id, otherID), "no request is written")
		assert.Equal(t, oneRowPerAddressTable, f.addressRows(t, email, id))
		assert.Equal(t, oneRowPerAddressTable, f.addressRows(t, other, otherID))
	})

	t.Run("an id nobody has is not found", func(t *testing.T) {
		code, raw := f.delete(t, map[string]interface{}{"contact_id": uuid.New().String()})
		assert.Equal(t, http.StatusNotFound, code, raw)
		code, raw = f.delete(t, map[string]interface{}{"contact_id": "not-an-id"})
		assert.Equal(t, http.StatusBadRequest, code, raw)
	})

	// A deletion that stopped once the contact row was gone is finished from its request.
	for _, erased := range []string{"nothing after the contact row", "the contact's own rows up to the timeline"} {
		for _, finisher := range []string{"a new call by id", "a new call by address", "the daily run"} {
			t.Run(fmt.Sprintf("stopped with %s erased, finished by %s", erased, finisher), func(t *testing.T) {
				id, email := f.newContact(t, "stopped")
				f.leaveTrace(t, id, email)
				f.leaveAddressRows(t, email, "")
				f.stopAfterContactRow(t, id, email)
				if erased != "nothing after the contact row" {
					f.exec(t, `DELETE FROM custom_events WHERE contact_id = $1::uuid`, id)
					f.exec(t, `DELETE FROM contact_segments WHERE contact_id = $1::uuid`, id)
					f.exec(t, `DELETE FROM contact_timeline WHERE contact_id = $1::uuid`, id)
				}

				switch finisher {
				case "a new call by id":
					code, raw := f.delete(t, map[string]interface{}{"contact_id": id})
					require.Equal(t, http.StatusOK, code, raw)
				case "a new call by address":
					code, raw := f.delete(t, map[string]interface{}{"email": email})
					require.Equal(t, http.StatusOK, code, raw)
				default:
					f.dailyRun(t)
				}

				f.assertErased(t, id, email)
				assert.Equal(t, 1, f.hashes(t, email), "the opt-out hashed with the contact row is kept")
			})
		}
	}

	// Stopped before the contact row, the contact still exists: the operator calls again.
	// The daily run leaves the request alone, whatever was already erased.
	t.Run("stopped before the contact row: the daily run leaves the contact and its request, a new call deletes it", func(t *testing.T) {
		id, email := f.newContact(t, "early")
		f.leaveTrace(t, id, email)
		request, err := f.erasure.OpenRequest(f.ctx, f.workspaceID, id, email)
		require.NoError(t, err)
		scope := domain.ErasureScope{ContactID: id, Email: email, ContactAlive: true}
		require.NoError(t, repository.NewSendingRepository(suite.ServerManager.GetApp().GetWorkspaceRepository()).EndContactEmails(f.ctx, f.workspaceID, scope))
		require.Zero(t, f.count(t, `SELECT COUNT(*) FROM send_requests WHERE contact_id = $1::uuid`, id), "the control failed: nothing was erased yet")

		f.dailyRun(t)

		assert.Equal(t, 1, f.count(t, `SELECT COUNT(*) FROM contacts WHERE id = $1::uuid`, id))
		assert.Equal(t, 1, f.count(t, `SELECT COUNT(*) FROM data_retention_erasure_queue WHERE id = $1::uuid`, request.ID))
		assert.Equal(t, 2, f.count(t, `SELECT COUNT(*) FROM message_history WHERE contact_id = $1::uuid AND contact_email = $2`, id, email), "the messages of a live contact are not redacted")
		assert.Equal(t, 1, f.count(t, `SELECT COUNT(*) FROM contact_timeline WHERE contact_id = $1::uuid AND kind = 'contact.created' AND entity_id = 'x'`, id))

		code, raw := f.delete(t, map[string]interface{}{"email": email})
		require.Equal(t, http.StatusOK, code, raw)
		f.assertErased(t, id, email)
		assert.Equal(t, 1, f.count(t, `SELECT COUNT(*) FROM data_retention_erasure_queue WHERE id = $1::uuid`, request.ID), "the request the first attempt wrote is the one used")
	})

	t.Run("a contact has one request: a second attempt takes it over, and the deletion writes the address of now", func(t *testing.T) {
		id, email := f.newContact(t, "again")
		first, err := f.erasure.OpenRequest(f.ctx, f.workspaceID, id, email)
		require.NoError(t, err)
		renamed := "renamed-" + email
		f.exec(t, `UPDATE contacts SET email = $2 WHERE id = $1::uuid`, id, renamed)

		second, err := f.erasure.OpenRequest(f.ctx, f.workspaceID, id, renamed)
		require.NoError(t, err)

		assert.Equal(t, first, second)

		// A call that read the contact before the change of address, and comes after its deletion.
		code, raw := f.delete(t, map[string]interface{}{"contact_id": id})
		require.Equal(t, http.StatusOK, code, raw)
		late, err := f.erasure.OpenRequest(f.ctx, f.workspaceID, id, email)
		require.NoError(t, err)
		assert.Equal(t, &domain.ErasureRequest{ID: first.ID, ContactID: id, Email: renamed}, late)
		assert.Equal(t, 1, f.requests(t, renamed), "the request keeps the address the contact was deleted at")
	})

	// The address read with the contact row locked is the one the request keeps, and the
	// one whose opt-outs are hashed, whatever the address the deletion started with.
	t.Run("a contact renamed after the request was written is deleted at the address it holds", func(t *testing.T) {
		id, email := f.newContact(t, "moving")
		f.leaveTrace(t, id, email)
		request, err := f.erasure.OpenRequest(f.ctx, f.workspaceID, id, email)
		require.NoError(t, err)
		renamed := "moved-" + email
		f.exec(t, `UPDATE contacts SET email = $2 WHERE id = $1::uuid`, id, renamed)
		before := f.hashes(t, email)

		held, deleted, err := f.erasure.DeleteContact(f.ctx, f.workspaceID, *request, false, domain.OptOutHashSourceDelete)
		require.NoError(t, err)
		require.True(t, deleted)

		assert.Equal(t, renamed, held)
		assert.Equal(t, 1, f.count(t, `SELECT COUNT(*) FROM data_retention_erasure_queue WHERE id = $1::uuid AND email = $2`, request.ID, renamed), "the request carries the new address")
		assert.Equal(t, 1, f.hashes(t, renamed), "the opt-out is hashed at the address held when the row went")
		assert.Equal(t, before, f.hashes(t, email), "nothing more is written at the address it left")
	})

	t.Run("two contacts deleted at one address, one after the other, leave two requests, both finished by one call", func(t *testing.T) {
		firstID, email := f.newContact(t, "twice")
		f.leaveTrace(t, firstID, email)
		f.stopAfterContactRow(t, firstID, email)
		secondID, _ := f.newContactAt(t, email)
		f.leaveTrace(t, secondID, email)
		f.stopAfterContactRow(t, secondID, email)
		require.Equal(t, 2, f.count(t, `SELECT COUNT(*) FROM data_retention_erasure_queue WHERE email = $1`, email))

		code, raw := f.delete(t, map[string]interface{}{"email": email})
		require.Equal(t, http.StatusOK, code, raw)

		f.assertErased(t, firstID, email)
		f.assertErased(t, secondID, email)
	})

	// The address of a deleted contact taken by a new one before the erasure ran: the rows
	// of the new holder carry its id and are never touched, and the rows that name no
	// contact are its own for all anyone can tell.
	t.Run("an address taken by a new contact before the erasure keeps the new holder's rows", func(t *testing.T) {
		goneID, email := f.newContact(t, "reused")
		f.leaveTrace(t, goneID, email)
		f.stopAfterContactRow(t, goneID, email)
		holderID, _ := f.newContactAt(t, email)
		f.leaveTrace(t, holderID, email)
		f.leaveAddressRows(t, email, "")
		f.exec(t, `INSERT INTO webhook_deliveries (id, subscription_id, event_type, payload) VALUES ($1, 'sub-erasure', 'list.subscribed', jsonb_build_object('email', $2::text))`,
			uuid.New().String(), email)
		holderRows := f.rowsNaming(t, holderID)

		f.dailyRun(t)

		assert.Empty(t, f.rowsNaming(t, goneID), "the rows of the deleted contact are erased by its id")
		assert.Equal(t, 1, f.recentRequests(t, goneID))
		f.aDayLater(t, email)
		f.dailyRun(t)
		assert.Zero(t, f.requests(t, email), "the next run closes it")
		assert.Equal(t, holderRows, f.rowsNaming(t, holderID), "after both runs the new holder keeps every row, its webhook delivery included")
		assert.Equal(t, oneRowPerAddressTable, f.addressRows(t, email, holderID))
		assert.Equal(t, oneRowPerAddressTable, f.addressRows(t, email, ""), "rows that name no contact stay while somebody holds the address")
		assert.Equal(t, 1, f.count(t, `SELECT COUNT(*) FROM webhook_deliveries WHERE event_type = 'list.subscribed' AND payload->>'email' = $1`, email),
			"a delivery without an id stays while somebody holds the address")

		// Deleting the new holder then erases the rows that name no contact too.
		code, raw := f.delete(t, map[string]interface{}{"email": email})
		require.Equal(t, http.StatusOK, code, raw)
		f.assertErased(t, holderID, email)
	})

	// A deletion that stopped before the contact row, then the contact changed its email:
	// its request still shows the old address. A call by that address finds no contact
	// there, and must not take the request, nor the rows, of the contact that lives on.
	t.Run("a call by the address a live, renamed contact left its request at touches neither the request nor its rows", func(t *testing.T) {
		id, email := f.newContact(t, "left")
		f.leaveTrace(t, id, email)
		request, err := f.erasure.OpenRequest(f.ctx, f.workspaceID, id, email)
		require.NoError(t, err)
		renamed := "now-" + email
		f.exec(t, `UPDATE contacts SET email = $2 WHERE id = $1::uuid`, id, renamed)
		kept := f.rowsNaming(t, id)

		code, raw := f.delete(t, map[string]interface{}{"email": email})
		require.Equal(t, http.StatusOK, code, raw)

		assert.Equal(t, 1, f.count(t, `SELECT COUNT(*) FROM contacts WHERE id = $1::uuid AND email = $2`, id, renamed))
		assert.Equal(t, 1, f.count(t, `SELECT COUNT(*) FROM data_retention_erasure_queue WHERE id = $1::uuid AND email = $2`, request.ID, email), "its request is neither used nor removed")
		f.exec(t, `UPDATE data_retention_erasure_queue SET enqueued_at = NOW() - INTERVAL '1 day' WHERE email = $1`, email)
		f.dailyRun(t)
		assert.Equal(t, 1, f.requests(t, email), "the next run closes the request the call wrote for the address, and that one alone")
		assert.Equal(t, 1, f.count(t, `SELECT COUNT(*) FROM data_retention_erasure_queue WHERE id = $1::uuid`, request.ID))
		assert.Equal(t, kept, f.rowsNaming(t, id))
		assert.Equal(t, oneRowPerAddressTable, f.addressRows(t, email, id), "rows written under the old address still name the live contact")
	})

	// forget_opt_outs forgets the refusals of the address the contact holds when it is
	// deleted, not those somebody else left at an address it held before.
	t.Run("forget_opt_outs keeps the refusals another contact left at an address the contact once held", func(t *testing.T) {
		id, first := f.newContact(t, "forget")
		f.exec(t, `INSERT INTO contact_lists (contact_id, list_id, status) VALUES ($1::uuid, $2, 'unsubscribed')`, id, f.listID)
		current := "current-" + first
		f.exec(t, `UPDATE contacts SET email = $2 WHERE id = $1::uuid`, id, current)
		// Another contact took the first address, unsubscribed, complained, and was deleted.
		otherID, _ := f.newContactAt(t, first)
		f.subscribe(t, otherID, "unsubscribed")
		f.leaveComplaint(t, first)
		f.leaveComplaint(t, current)
		code, raw := f.delete(t, map[string]interface{}{"contact_id": otherID})
		require.Equal(t, http.StatusOK, code, raw)
		require.Equal(t, 1, f.hashes(t, first))

		code, raw = f.delete(t, map[string]interface{}{"contact_id": id, "forget_opt_outs": true})
		require.Equal(t, http.StatusOK, code, raw)

		assert.Zero(t, f.hashes(t, current), "nothing is kept at the address the contact held")
		assert.Zero(t, f.activeComplaints(t, current))
		assert.Equal(t, 1, f.count(t, `SELECT COUNT(*) FROM contact_opt_out_hashes WHERE email_hash = contact_opt_out_hash($1) AND status = 'unsubscribed' AND source = 'delete'`, first),
			"the unsubscribe of the other contact is not forgotten")
		assert.Equal(t, 1, f.activeComplaints(t, first), "and neither is its complaint")
	})

	// Requests written before contacts had an id name an address only.
	t.Run("a request without a contact id erases the rows at its address that name no contact", func(t *testing.T) {
		email := fmt.Sprintf("old-request-%s@example.com", strings.ToLower(uuid.New().String()[:8]))
		f.leaveAddressRows(t, email, "")
		orphan := uuid.New().String() // a contact id that designates nobody any more
		f.leavePastAddressRows(t, email, orphan)
		f.exec(t, `INSERT INTO webhook_deliveries (id, subscription_id, event_type, payload) VALUES ($1, 'sub-erasure', 'list.subscribed', jsonb_build_object('email', $2::text))`,
			uuid.New().String(), email)
		f.exec(t, `INSERT INTO data_retention_erasure_queue (email) VALUES ($1)`, email)

		f.dailyRun(t)

		assert.Empty(t, scanWorkspaceForText(t, f.db, email))
		assert.Equal(t, noAddressRow, f.addressRows(t, email, orphan))
	})

	t.Run("a request without a contact id erases nothing once a contact holds the address, and is removed", func(t *testing.T) {
		holderID, email := f.newContact(t, "old-request-held")
		f.leaveAddressRows(t, email, "")
		f.leaveAddressRows(t, email, holderID)
		f.exec(t, `INSERT INTO data_retention_erasure_queue (email, enqueued_at) VALUES ($1, NOW() - INTERVAL '1 day')`, email)

		f.dailyRun(t)

		assert.Equal(t, oneRowPerAddressTable, f.addressRows(t, email, ""))
		assert.Equal(t, oneRowPerAddressTable, f.addressRows(t, email, holderID))
		assert.Zero(t, f.requests(t, email))
	})

	// What the operator gets by naming an address nobody holds, with no request left: the
	// rows kept at the address are erased all the same (a provider event that arrived
	// after a deletion ended, the rest of a deletion from before requests existed), and
	// the hashes are forgotten on demand.
	t.Run("a call by an address nobody holds erases what is kept there, and forgets its hashes on demand", func(t *testing.T) {
		id, email := f.newContact(t, "afterwards")
		f.exec(t, `INSERT INTO contact_lists (contact_id, list_id, status) VALUES ($1::uuid, $2, 'unsubscribed')`, id, f.listID)
		code, raw := f.delete(t, map[string]interface{}{"contact_id": id})
		require.Equal(t, http.StatusOK, code, raw)
		require.Equal(t, 1, f.hashes(t, email))
		f.aDayLater(t, email)
		f.dailyRun(t)
		require.Zero(t, f.requests(t, email))
		f.leaveAddressRows(t, email, "")     // arrived once the deletion had ended
		f.leavePastAddressRows(t, email, id) // noted with the id of the contact that is gone

		code, raw = f.delete(t, map[string]interface{}{"email": email})
		require.Equal(t, http.StatusOK, code, raw)
		assert.Empty(t, scanWorkspaceForText(t, f.db, email))
		assert.Equal(t, noAddressRow, f.addressRows(t, email, id))
		assert.Equal(t, noAddressRow, f.addressRows(t, email, ""))
		assert.Equal(t, 1, f.hashes(t, email), "without forget_opt_outs the hash stays")

		code, raw = f.delete(t, map[string]interface{}{"email": email, "forget_opt_outs": true})
		require.Equal(t, http.StatusOK, code, raw)
		assert.Zero(t, f.hashes(t, email))
		assert.Equal(t, 1, f.requests(t, email), "the second call went through the request the first one wrote")
	})

	// The first pass of a deletion runs before the contact row is locked. If the contact
	// changed its email since it was read and another contact took the address, the rows
	// at that address that name no contact are the new holder's.
	t.Run("the first pass leaves the rows without a contact id at an address the contact no longer holds", func(t *testing.T) {
		id, email := f.newContact(t, "first-pass")
		f.leaveTrace(t, id, email)
		f.exec(t, `UPDATE contacts SET email = $2 WHERE id = $1::uuid`, id, "away-"+email)
		holderID, _ := f.newContactAt(t, email)
		f.leaveAddressRows(t, email, "")
		f.leaveAddressRows(t, email, holderID)

		workspaces := suite.ServerManager.GetApp().GetWorkspaceRepository()
		scope := domain.ErasureScope{ContactID: id, Email: email, ContactAlive: true}
		require.NoError(t, repository.NewSendingRepository(workspaces).EndContactEmails(f.ctx, f.workspaceID, scope))
		require.NoError(t, repository.NewInboundWebhookEventRepository(workspaces).DeleteForContact(f.ctx, f.workspaceID, scope))
		require.NoError(t, suite.ServerManager.GetApp().GetWebAnalyticsRepository().AnonymizeContact(f.ctx, f.workspaceID, scope))

		// The messages wait for the contact row to be gone: the contact can still be written to until then.
		assert.Equal(t, map[string]int{"send_requests": 0, "message_history": 2, "inbound_webhook_events": 0, "web_sessions": 0}, f.addressRows(t, email, id),
			"the other rows that name the contact go, whatever address they show")
		assert.Equal(t, 1, f.count(t, `SELECT COUNT(*) FROM message_history WHERE contact_id = $1::uuid AND status = 'skipped' AND cause = 'contact_deleted'`, id), "the email that waited never leaves")
		assert.Equal(t, oneRowPerAddressTable, f.addressRows(t, email, ""))
		assert.Equal(t, oneRowPerAddressTable, f.addressRows(t, email, holderID))
	})

	// A known limit, pinned: a delivery from before contacts had an id only carries an
	// address, so it goes with the contact deleted at that address, whoever it was about.
	t.Run("a delivery without a contact id goes with the contact deleted at its address", func(t *testing.T) {
		id, email := f.newContact(t, "limit")
		f.exec(t, `INSERT INTO webhook_deliveries (id, subscription_id, event_type, payload) VALUES ($1, 'sub-erasure', 'list.subscribed', jsonb_build_object('email', $2::text))`,
			uuid.New().String(), email)
		code, raw := f.delete(t, map[string]interface{}{"contact_id": id})
		require.Equal(t, http.StatusOK, code, raw)
		assert.Zero(t, f.count(t, `SELECT COUNT(*) FROM webhook_deliveries WHERE event_type = 'list.subscribed' AND payload->>'email' = $1`, email))
	})

	// A deletion given up before the contact row leaves its request for as long as the
	// contact lives. Any number of those must not keep the daily run from the requests it
	// has to finish: it reads a bounded batch, and they are left out before the bound.
	t.Run("the requests of contacts that still exist do not hide the request to finish", func(t *testing.T) {
		const live = 250 // more than one batch of the drain
		f.exec(t, `WITH made AS (
				INSERT INTO contacts (email) SELECT 'live-request-' || n || '@example.com' FROM generate_series(1, $1) n RETURNING id, email
			)
			INSERT INTO data_retention_erasure_queue (email, contact_id, enqueued_at) SELECT email, id, NOW() - INTERVAL '1 day' FROM made`, live)
		id, email := f.newContact(t, "behind")
		f.leaveTrace(t, id, email)
		f.stopAfterContactRow(t, id, email)

		f.dailyRun(t)

		f.assertErased(t, id, email)
		assert.Equal(t, live, f.count(t, `SELECT COUNT(*) FROM data_retention_erasure_queue WHERE email LIKE 'live-request-%'`), "the requests of live contacts are kept")
		assert.Equal(t, live, f.count(t, `SELECT COUNT(*) FROM contacts WHERE email LIKE 'live-request-%'`))
	})

	// The retention purge writes a request for each contact it deletes. One that already
	// has a request (a deletion given up earlier) keeps a single request, taken over.
	t.Run("the retention purge takes over the request a contact already has", func(t *testing.T) {
		id, email := f.newContact(t, "expired")
		f.exec(t, `UPDATE contacts SET created_at = NOW() - INTERVAL '2 years', db_created_at = NOW() - INTERVAL '2 years' WHERE id = $1::uuid`, id)
		f.exec(t, `DELETE FROM contact_engagement WHERE contact_id = $1::uuid`, id)
		stale, err := f.erasure.OpenRequest(f.ctx, f.workspaceID, id, "stale-"+email)
		require.NoError(t, err)
		f.aDayLater(t, "stale-"+email)
		runID := uuid.New().String()

		retention := repository.NewDataRetentionRepository(suite.ServerManager.GetApp().GetWorkspaceRepository(), repository.NewSendingRepository(suite.ServerManager.GetApp().GetWorkspaceRepository()))
		deleted, _, err := retention.DeleteExpiredContacts(f.ctx, f.workspaceID, runID,
			domain.ExpiredContactsQuery{EngagedBefore: time.Now()}, []string{id})
		require.NoError(t, err)
		require.Equal(t, []string{id}, deleted)

		var requestID, stored string
		var storedRun sql.NullString
		require.NoError(t, f.db.QueryRowContext(f.ctx, `SELECT id::text, email, run_id::text FROM data_retention_erasure_queue WHERE contact_id = $1::uuid`, id).
			Scan(&requestID, &stored, &storedRun))
		assert.Equal(t, stale.ID, requestID, "one request per contact")
		assert.Equal(t, email, stored, "with the address the contact held when it was deleted")
		assert.Equal(t, runID, storedRun.String)
		assert.Equal(t, 1, f.recentRequests(t, id), "the hour starts again at the deletion")

		f.dailyRun(t)
		f.assertErased(t, id, email)
	})
}
