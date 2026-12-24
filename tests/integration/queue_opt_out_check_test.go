//go:build integration
// +build integration

package integration

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/app"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/tests/testutil"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// queueListEmail queues an email for a contact on the fixture's list, with the statuses that
// stop it.
func (f *deletionFixture) queueListEmail(t *testing.T, integrationID, contactID, email string, blocking []domain.ContactListStatus) *domain.EmailQueueEntry {
	t.Helper()
	entry := testutil.CreateTestEmailQueueEntry(integrationID, email, "b-opt-out", domain.EmailQueueSourceBroadcast)
	entry.ContactID = &contactID
	entry.Payload.ListID = f.listID
	entry.Payload.BlockingStatuses = blocking
	queue := f.suite.ServerManager.GetApp().GetEmailQueueRepository()
	require.NoError(t, queue.Enqueue(f.ctx, f.workspaceID, []*domain.EmailQueueEntry{entry}))
	return entry
}

// The decision taken just before an email is sent, over every source, status and membership.
func TestCheckBeforeSendReadsTheContactsStatusOnTheList(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	suite := testutil.NewIntegrationTestSuite(t, func(cfg *config.Config) testutil.AppInterface { return app.NewApp(cfg) })
	defer func() { suite.Cleanup() }()
	f := newDeletionFixture(t, suite)
	queue := suite.ServerManager.GetApp().GetEmailQueueRepository()
	otherList, err := suite.DataFactory.CreateList(f.workspaceID)
	require.NoError(t, err)

	claimed := func(t *testing.T, contactID, email string, blocking []domain.ContactListStatus) *domain.EmailQueueEntry {
		t.Helper()
		entry := f.queueListEmail(t, "i-1", contactID, email, blocking)
		require.NoError(t, queue.MarkAsProcessing(f.ctx, f.workspaceID, entry.ID))
		// Read back, so that the statuses are those the database stored.
		var payload []byte
		require.NoError(t, f.db.QueryRowContext(f.ctx, `SELECT payload::text FROM email_queue WHERE id::text = $1`, entry.ID).Scan(&payload))
		entry.Payload = domain.EmailQueuePayload{}
		require.NoError(t, json.Unmarshal(payload, &entry.Payload))
		return entry
	}
	left := func(t *testing.T, entry *domain.EmailQueueEntry) int {
		t.Helper()
		return f.count(t, `SELECT count(*) FROM email_queue WHERE id::text = $1`, entry.ID)
	}
	// attempted records the message an earlier attempt of the entry wrote.
	attempted := func(t *testing.T, entry *domain.EmailQueueEntry) {
		t.Helper()
		f.exec(t, `INSERT INTO message_history (id, contact_email, contact_id, template_id, template_version, channel, message_data, sent_at, created_at, updated_at)
			VALUES ($1, $2, $3::uuid, 'tpl-1', 1, 'email', '{"data": {"kept": true}}'::jsonb, NOW(), NOW(), NOW())`, entry.MessageID, entry.ContactEmail, *entry.ContactID)
	}

	sources := map[string]struct {
		blocking []domain.ContactListStatus
		stops    map[string]bool
	}{
		"a broadcast that leaves out the unsubscribed": {domain.AudienceSettings{ExcludeUnsubscribed: true}.BlockingStatuses(),
			map[string]bool{"unsubscribed": true, "bounced": true, "complained": true}},
		"a broadcast that keeps the unsubscribed": {domain.AudienceSettings{}.BlockingStatuses(),
			map[string]bool{"bounced": true, "complained": true}},
		"an email no status stops":  {[]domain.ContactListStatus{}, nil},
		"an email queued before 46": {nil, nil},
	}
	for name, source := range sources {
		for _, status := range []string{"active", "pending", "unsubscribed", "bounced", "complained"} {
			for _, removed := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, %s, removed from the list %v", name, status, removed), func(t *testing.T) {
					id, email := f.newContact(t, "matrix")
					f.subscribe(t, id, status)
					if removed {
						f.exec(t, `UPDATE contact_lists SET deleted_at = NOW() WHERE contact_id = $1::uuid`, id)
					}
					entry := claimed(t, id, email, source.blocking)
					attempted(t, entry)

					check, err := queue.CheckBeforeSend(f.ctx, f.workspaceID, entry)
					require.NoError(t, err)
					if source.stops[status] {
						assert.Equal(t, domain.SendCheckOptedOut, check)
						assert.Zero(t, left(t, entry))
					} else {
						assert.Equal(t, domain.SendCheckSend, check)
						assert.Equal(t, 1, left(t, entry))
					}
					assert.Contains(t, f.message(t, entry.MessageID).data, "kept", "the message of an earlier attempt stays whole")
				})
			}
		}
	}

	t.Run("a contact with no row on the list gets the email, whatever it left elsewhere", func(t *testing.T) {
		id, email := f.newContact(t, "elsewhere")
		f.exec(t, `INSERT INTO contact_lists (contact_id, list_id, status) VALUES ($1::uuid, $2, 'complained')`, id, otherList.ID)
		other, _ := f.newContact(t, "somebody-else")
		f.subscribe(t, other, "unsubscribed")

		check, err := queue.CheckBeforeSend(f.ctx, f.workspaceID, claimed(t, id, email, domain.OptOutContactListStatuses()))
		require.NoError(t, err)
		assert.Equal(t, domain.SendCheckSend, check)
	})

	t.Run("a contact that changed address and opted out: the message is emptied, as for any change of address", func(t *testing.T) {
		id, email := f.newContact(t, "both")
		f.subscribe(t, id, "unsubscribed")
		entry := claimed(t, id, email, domain.OptOutContactListStatuses())
		attempted(t, entry)
		f.exec(t, `UPDATE contacts SET email = $2 WHERE id = $1::uuid`, id, "now-"+email)

		check, err := queue.CheckBeforeSend(f.ctx, f.workspaceID, entry)
		require.NoError(t, err)
		assert.Equal(t, domain.SendCheckRecipientChanged, check)
		assert.Equal(t, "{}", f.message(t, entry.MessageID).data)
	})

	t.Run("an entry that is no longer being processed is left as it is", func(t *testing.T) {
		id, email := f.newContact(t, "taken-back")
		f.subscribe(t, id, "unsubscribed")
		entry := claimed(t, id, email, domain.OptOutContactListStatuses())
		for _, status := range []string{"pending", "paused", "failed", "sent"} {
			f.exec(t, `UPDATE email_queue SET status = $2 WHERE id::text = $1`, entry.ID, status)
			check, err := queue.CheckBeforeSend(f.ctx, f.workspaceID, entry)
			require.NoError(t, err)
			assert.Equal(t, domain.SendCheckGone, check, status)
			assert.Equal(t, 1, f.count(t, `SELECT count(*) FROM email_queue WHERE id::text = $1 AND status = $2`, entry.ID, status))
		}
		f.exec(t, `DELETE FROM email_queue WHERE id::text = $1`, entry.ID)
		check, err := queue.CheckBeforeSend(f.ctx, f.workspaceID, entry)
		require.NoError(t, err)
		assert.Equal(t, domain.SendCheckGone, check)
	})
}

// A contact that opts out while the worker is claiming its email does not receive it. The
// worker is stopped inside the statement that claims the email: it has already read the
// entry, and the opt-out lands before the check.
func TestOptOutDuringQueueClaimKeepsContactUnmailed(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	smtpServer := newQuotaSMTPServer(t, 0, nil)
	defer smtpServer.Close()
	suite := testutil.NewIntegrationTestSuite(t, func(cfg *config.Config) testutil.AppInterface { return app.NewApp(cfg) })
	defer func() { suite.Cleanup() }()
	f := newDeletionFixture(t, suite)
	integrationID := f.sendThrough(t, smtpServer)
	require.NoError(t, suite.ServerManager.StartBackgroundWorkers(f.ctx))

	optOutWhileClaimed := func(t *testing.T, status string, blocking []domain.ContactListStatus) (*domain.EmailQueueEntry, string) {
		t.Helper()
		id, email := f.newContact(t, "claimed")
		f.subscribe(t, id, "active")
		claim := holdRows(t, f.ctx, f.db, "email_queue", "UPDATE", textIs("OLD.contact_email", email)+" AND NEW.status = 'processing'")
		entry := f.queueListEmail(t, integrationID, id, email, blocking)
		claim.waitHeld("the worker should stop while it claims the email")

		resp, err := suite.APIClient.Post("/api/contactLists.updateStatus", map[string]interface{}{
			"workspace_id": f.workspaceID, "email": email, "list_id": f.listID, "status": status,
		})
		require.NoError(t, err)
		body, _ := suite.APIClient.ReadBody(resp)
		_ = resp.Body.Close()
		require.Equal(t, 200, resp.StatusCode, body)
		require.Equal(t, status, f.listStatus(t, id))

		require.Equal(t, 1, claim.held(), "the worker should still be stopped once the contact opted out")
		claim.open()
		require.Eventually(t, func() bool { return f.count(t, `SELECT count(*) FROM email_queue WHERE id::text = $1`, entry.ID) == 0 },
			30*time.Second, 50*time.Millisecond, "the entry should leave the queue")
		return entry, email
	}

	for _, status := range []string{"unsubscribed", "bounced", "complained"} {
		t.Run(status, func(t *testing.T) {
			entry, email := optOutWhileClaimed(t, status, domain.OptOutContactListStatuses())
			assert.Zero(t, smtpServer.deliveredTo(email))
			assert.Zero(t, f.count(t, `SELECT count(*) FROM message_history WHERE id = $1`, entry.MessageID), "no message is recorded for an email that was not sent")
		})
	}

	t.Run("an unsubscribe does not stop a broadcast that keeps the unsubscribed", func(t *testing.T) {
		entry, email := optOutWhileClaimed(t, "unsubscribed", domain.AudienceSettings{}.BlockingStatuses())
		assert.Equal(t, 1, smtpServer.deliveredTo(email))
		require.Eventually(t, func() bool {
			return f.count(t, `SELECT count(*) FROM message_history WHERE id = $1`, entry.MessageID) == 1
		},
			10*time.Second, 50*time.Millisecond)
	})

	t.Run("an email that failed for good and is retried by an operator after the opt-out is not sent", func(t *testing.T) {
		id, email := f.newContact(t, "retried")
		f.subscribe(t, id, "unsubscribed")
		entry := testutil.CreateTestEmailQueueEntry(integrationID, email, "b-opt-out", domain.EmailQueueSourceBroadcast)
		entry.ID = uuid.New().String()
		f.exec(t, `INSERT INTO email_queue (id, status, priority, source_type, source_id, integration_id, provider_kind, contact_email, contact_id, message_id, template_id, attempts, max_attempts, payload)
			VALUES ($1, 'failed', 5, 'broadcast', 'b-opt-out', $2, 'smtp', $3, $4::uuid, $5, 'tpl-1', 3, 3,
				jsonb_build_object('list_id', $6::text, 'from_address', 'test@example.com', 'subject', 'Hi', 'html_content', '<p>Hi</p>',
					'rate_limit_per_minute', 6000, 'blocking_statuses', '["unsubscribed", "bounced", "complained"]'::jsonb))`,
			entry.ID, integrationID, email, id, entry.MessageID, f.listID)
		tx, err := f.db.BeginTx(f.ctx, nil)
		require.NoError(t, err)
		requeued, err := suite.ServerManager.GetApp().GetEmailQueueRepository().ResetTerminallyFailedBySourceTx(f.ctx, tx, domain.EmailQueueSourceBroadcast, "b-opt-out", integrationID)
		require.NoError(t, err)
		require.EqualValues(t, 1, requeued)
		require.NoError(t, tx.Commit())
		require.Eventually(t, func() bool { return f.count(t, `SELECT count(*) FROM email_queue WHERE id::text = $1`, entry.ID) == 0 },
			30*time.Second, 50*time.Millisecond)
		assert.Zero(t, smtpServer.deliveredTo(email))
	})
}
