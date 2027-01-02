//go:build integration
// +build integration

package integration

import (
	"context"
	"encoding/json"
	"io"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/tests/testutil"
)

// TestContactErasureKeepsTheHistoryQuiet pins what emptying a message during the erasure of its
// contact leaves alone.
//
// The email was sent, and everything that can come back came back: it was delivered, opened,
// clicked, bounced, reported and unsubscribed from. The erasure rewrites its row in place, and
// must neither move a date that the statistics count, nor tell the timeline or the outgoing
// webhooks anything, nor touch the lists and the messages of anybody else.
// TestContactDeletionErasure cannot see that: it probes for the erased address, and the row is
// renamed to DELETED_EMAIL first, so anything written afterwards is filed under a name no probe
// looks for.
func TestContactErasureKeepsTheHistoryQuiet(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	suite := testutil.NewIntegrationTestSuite(t, appFactory)
	defer func() { suite.Cleanup() }()
	ctx := context.Background()
	require.NoError(t, suite.ServerManager.StartBackgroundWorkers(ctx))
	sendingRepo := suite.ServerManager.GetApp().GetSendingRepository()

	const victim = "redact-me@example.com"
	const bystander = "spare-me@example.com"

	client := suite.APIClient
	workspace, err := suite.DataFactory.CreateWorkspace()
	require.NoError(t, err)

	user, err := suite.DataFactory.CreateUser()
	require.NoError(t, err)
	require.NoError(t, suite.DataFactory.AddUserToWorkspace(user.ID, workspace.ID, "owner"))
	require.NoError(t, client.Login(user.Email, "password"))
	client.SetWorkspaceID(workspace.ID)

	for _, email := range []string{victim, bystander} {
		_, err = suite.DataFactory.CreateContact(workspace.ID, func(c *domain.Contact) { c.Email = email })
		require.NoError(t, err)
	}

	wsDB, err := suite.DBManager.GetWorkspaceDB(workspace.ID)
	require.NoError(t, err)

	// The subscriber goes in before the emails: the deliveries they produce are the control that
	// this subscription really matches every kind of event.
	_, err = wsDB.Exec(`
		INSERT INTO webhook_subscriptions (id, name, url, secret, settings, enabled)
		VALUES ('sub-1', 'crm', 'https://crm.example.com/hook', 'whsec_x', $1::jsonb, true)`,
		`{"event_types": ["email.sent","email.delivered","email.opened","email.clicked",
		  "email.bounced","email.complained","email.unsubscribed","contact.deleted","segment.left"]}`)
	require.NoError(t, err)

	_, err = wsDB.Exec(`INSERT INTO lists (id, name, is_double_optin, is_public)
		VALUES ('list1', 'Newsletter', false, true)`)
	require.NoError(t, err)

	// sent records an email as sent, then applies everything that can come back from it.
	sent := func(email string) string {
		t.Helper()
		contactID, err := suite.DataFactory.ContactIDOf(workspace.ID, email)
		require.NoError(t, err)
		_, err = wsDB.Exec(`INSERT INTO contact_lists (contact_id, list_id, status) VALUES ($1::uuid, 'list1', 'active')`, contactID)
		require.NoError(t, err)

		id, broadcastID, listID, tracked, now := uuid.NewString(), "b-1", "list1", true, time.Now().UTC()
		require.NoError(t, sendingRepo.RecordTestSend(ctx, workspace.ID, workspace.Settings.SecretKey, "int-1", &domain.MessageHistory{
			ID: id, ContactEmail: email, ContactID: &contactID, BroadcastID: &broadcastID, ListID: &listID,
			TemplateID: "tpl-1", TemplateVersion: 1, Channel: "email", OpensTracked: &tracked, ClicksTracked: &tracked,
			MessageData: domain.MessageData{Data: map[string]interface{}{"contact": map[string]interface{}{"email": email}}},
			SentAt:      now, CreatedAt: now, UpdatedAt: now,
		}))
		returned := func(kind domain.SendReturnKind) {
			t.Helper()
			_, err := sendingRepo.ApplyReturn(ctx, workspace.ID, domain.SendReturn{
				Kind: kind, EventID: uuid.NewString(), MessageID: id, Address: email, At: time.Now(), Detail: "550 mailbox of " + email + " unavailable",
			})
			require.NoError(t, err)
		}
		returned(domain.SendReturnKindDelivered)
		require.NoError(t, sendingRepo.RecordOpen(ctx, workspace.ID, id))
		require.NoError(t, sendingRepo.RecordClick(ctx, workspace.ID, id, "https://x.test/o?email="+email, true))
		_, err = sendingRepo.Unsubscribe(ctx, workspace.ID, domain.SendUnsubscribe{MessageID: id, Address: email, ListIDs: []string{listID}})
		require.NoError(t, err)
		returned(domain.SendReturnKindHardBounce)
		returned(domain.SendReturnKindComplaint)
		return id
	}
	victimMsgID, bystanderMsgID := sent(victim), sent(bystander)
	requireEffectsDone(t, wsDB)

	count := func(t *testing.T, query string, args ...interface{}) int {
		t.Helper()
		var n int
		require.NoError(t, wsDB.QueryRow(query, args...).Scan(&n))
		return n
	}

	// --- Before ---------------------------------------------------------------

	emailEvents := []string{"email.bounced", "email.clicked", "email.complained", "email.delivered", "email.opened", "email.sent", "email.unsubscribed"}
	const eventsOf = `SELECT event_type FROM webhook_deliveries WHERE payload->>'message_id' = $1 ORDER BY event_type COLLATE "C"`
	for _, id := range []string{victimMsgID, bystanderMsgID} {
		require.Equal(t, emailEvents, queryStrings(t, wsDB, eventsOf, id), "the control failed: the email did not tell everything that came back")
	}
	const suppressionsOf = `SELECT count(*) FROM suppressions WHERE active AND address_hash = contact_opt_out_hash($1)`
	require.Equal(t, 2, count(t, suppressionsOf, bystander))
	const listStatusOf = `SELECT status FROM contact_lists WHERE list_id = 'list1' AND contact_id = (SELECT id FROM contacts WHERE email = $1)`
	require.Equal(t, "unsubscribed", queryString(t, wsDB, listStatusOf, bystander))

	// Every date is set: scanning one that is not fails.
	type stamps struct {
		sent, delivered, opened, clicked, bounced, complained, unsubscribed string
	}
	readStamps := func(id string) stamps {
		var s stamps
		require.NoError(t, wsDB.QueryRow(`
			SELECT sent_at::text, delivered_at::text, opened_at::text, clicked_at::text,
			       bounced_at::text, complained_at::text, unsubscribed_at::text
			FROM message_history WHERE id = $1`, id).Scan(
			&s.sent, &s.delivered, &s.opened, &s.clicked, &s.bounced, &s.complained, &s.unsubscribed))
		return s
	}
	before := readStamps(victimMsgID)

	timelineBefore := count(t, `SELECT count(*) FROM contact_timeline`)
	effectsBefore := count(t, `SELECT count(*) FROM outbox`)
	const timelineOf = `SELECT count(*) FROM contact_timeline WHERE contact_id = (SELECT id FROM contacts WHERE email = $1)`
	bystanderTimelineBefore := count(t, timelineOf, bystander)
	require.Positive(t, count(t, timelineOf, victim), "the control failed: the email wrote no timeline entry")
	victimID, err := suite.DataFactory.ContactIDOf(workspace.ID, victim)
	require.NoError(t, err)

	// --- Delete ---------------------------------------------------------------

	resp, err := client.Post("/api/contacts.delete", map[string]interface{}{
		"workspace_id": workspace.ID,
		"email":        victim,
	})
	require.NoError(t, err)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	require.Equal(t, 200, resp.StatusCode, "delete failed: %s", string(body))
	requireEffectsDone(t, wsDB)

	// --- After ----------------------------------------------------------------

	t.Run("the row is redacted in place", func(t *testing.T) {
		assert.Equal(t, 1, count(t,
			`SELECT count(*) FROM message_history WHERE id = $1 AND contact_email = 'DELETED_EMAIL'
			   AND contact_id IS NULL AND message_data = '{}'::jsonb AND clicked_links IS NULL`, victimMsgID),
			"the erasure did not land as an in-place redaction")
	})

	t.Run("no engagement timestamp moved", func(t *testing.T) {
		assert.Equal(t, before, readStamps(victimMsgID),
			"broadcast stats sum these columns — moving one rewrites the broadcast's history")
	})

	// status_info is cleared with the address: a bounce or send error quotes the recipient.
	t.Run("the error text quoting the recipient is cleared", func(t *testing.T) {
		assert.Equal(t, 1, count(t, `SELECT count(*) FROM message_history WHERE id = $1 AND status_info IS NULL`, victimMsgID))
	})

	t.Run("broadcast stats are unchanged", func(t *testing.T) {
		assert.Equal(t, 2, count(t, `SELECT count(*) FROM message_history WHERE broadcast_id = 'b-1'`),
			"the redacted send left the broadcast")
		assert.Equal(t, 2, count(t, `
			SELECT SUM(CASE WHEN opened_at IS NOT NULL THEN 1 ELSE 0 END)::int
			FROM message_history WHERE broadcast_id = 'b-1'`),
			"the broadcast's open count changed")
	})

	t.Run("the timeline is told nothing", func(t *testing.T) {
		assert.Zero(t, count(t, `SELECT count(*) FROM contact_timeline WHERE contact_id = $1::uuid OR entity_id = $2`, victimID, victimMsgID),
			"the erasure filed entries for the erased contact")
		assert.Less(t, count(t, `SELECT count(*) FROM outbox`), effectsBefore,
			"the effects that named the contact are gone, and the erasure asked for none")
		assert.Equal(t, bystanderTimelineBefore, count(t, timelineOf, bystander),
			"the erasure moved another contact's timeline")
		assert.LessOrEqual(t, count(t, `SELECT count(*) FROM contact_timeline`), timelineBefore,
			"the erasure grew the timeline instead of shrinking it")
	})

	// The victim's own deliveries, queued before the deletion, carry their address and are deleted
	// with them; the bystander's stay.
	t.Run("the outgoing webhooks are told nothing but the deletion", func(t *testing.T) {
		assert.Empty(t, queryStrings(t, wsDB, eventsOf, victimMsgID), "the erasure announced an event of the email again")
		assert.Equal(t, emailEvents, queryStrings(t, wsDB, eventsOf, bystanderMsgID), "the bystander's deliveries are not the erasure's to delete")
		assert.Equal(t, append([]string{"contact.deleted"}, emailEvents...),
			queryStrings(t, wsDB, `SELECT event_type FROM webhook_deliveries ORDER BY event_type COLLATE "C"`),
			"contact.deleted is the only event the erasure adds")
	})

	t.Run("the refusals of another contact stay put", func(t *testing.T) {
		assert.Equal(t, "unsubscribed", queryString(t, wsDB, listStatusOf, bystander))
		assert.Equal(t, 2, count(t, suppressionsOf, bystander))
	})

	t.Run("messages.list still reads the redacted row", func(t *testing.T) {
		// '{}' has no "_encrypted" key, so decryptMessageData has to treat it as
		// the legacy plaintext shape and pass it through. Erroring there would
		// take the whole page down, not just the redacted row.
		resp, err := client.Get("/api/messages.list", map[string]string{"workspace_id": workspace.ID, "limit": "50"})
		require.NoError(t, err)
		listBody, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		require.Equal(t, 200, resp.StatusCode, "messages.list failed on a redacted row: %s", string(listBody))

		var payload struct {
			Messages []struct {
				ID           string `json:"id"`
				ContactEmail string `json:"contact_email"`
				MessageData  struct {
					Data     map[string]interface{} `json:"data"`
					Metadata map[string]interface{} `json:"metadata"`
				} `json:"message_data"`
			} `json:"messages"`
		}
		require.NoError(t, json.Unmarshal(listBody, &payload))

		var found bool
		for _, m := range payload.Messages {
			if m.ID != victimMsgID {
				continue
			}
			found = true
			assert.Equal(t, "DELETED_EMAIL", m.ContactEmail)
			assert.Empty(t, m.MessageData.Data, "the blob came back with content")
			assert.NotContains(t, string(listBody), victim, "messages.list still serves the erased address")
		}
		assert.True(t, found, "the redacted row vanished from messages.list")
	})

	t.Run("another contact's message is untouched", func(t *testing.T) {
		assert.Equal(t, 1, count(t,
			`SELECT count(*) FROM message_history WHERE id = $1 AND contact_email = $2 AND message_data::text LIKE '%_encrypted%' AND clicked_links IS NOT NULL AND status_info LIKE '%' || $2 || '%'`,
			bystanderMsgID, bystander), "the redaction was not scoped to the deleted address")
	})
}
