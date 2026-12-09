//go:build integration
// +build integration

package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/app"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/repository"
	"github.com/Notifuse/notifuse/internal/service"
	"github.com/Notifuse/notifuse/tests/testutil"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A write to a list row that names its contact by an address, made while the contact moves
// away from that address, waits for the move, then finds nobody at the address: it changes
// nothing on the contact, which keeps its row at its new address.
//
// The change of address is stopped inside the timeline entry it writes: the contact row is
// locked, the trigger that keeps the opt-outs of the address left has locked the contact's
// list rows, and nothing is committed.
func TestListWriteByAddressDuringEmailChangeKeepsTheContactAtItsNewAddress(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	suite := testutil.NewIntegrationTestSuite(t, func(cfg *config.Config) testutil.AppInterface { return app.NewApp(cfg) })
	defer func() { suite.Cleanup() }()
	f := newDeletionFixture(t, suite)
	lists := repository.NewContactListRepository(suite.ServerManager.GetApp().GetWorkspaceRepository())

	notFound := func(t *testing.T, err error) {
		t.Helper()
		var missing *domain.ErrContactListNotFound
		assert.ErrorAs(t, err, &missing)
	}
	writers := []struct {
		name   string
		status string // the contact's status on the list before the change of address
		write  func(t *testing.T, email string)
	}{
		{"unsubscribe of an active row, with its undo", "active", func(t *testing.T, email string) {
			ended, err := lists.UnsubscribeActiveOrPendingContactList(f.ctx, f.workspaceID, email, f.listID)
			require.NoError(t, err)
			assert.Nil(t, ended)
		}},
		{"unsubscribe", "active", func(t *testing.T, email string) {
			updated, err := lists.MarkContactListUnsubscribed(f.ctx, f.workspaceID, email, f.listID, time.Time{})
			require.NoError(t, err)
			assert.False(t, updated)
		}},
		{"status update", "active", func(t *testing.T, email string) {
			notFound(t, lists.UpdateContactListStatus(f.ctx, f.workspaceID, email, f.listID, domain.ContactListStatusUnsubscribed))
		}},
		{"undo of an unsubscribe", "unsubscribed", func(t *testing.T, email string) {
			restored, err := lists.RestoreUnsubscribedContactList(f.ctx, f.workspaceID, email, f.listID, domain.ContactListStatusActive, time.Time{})
			require.NoError(t, err)
			assert.False(t, restored)
		}},
		{"removal from the list", "active", func(t *testing.T, email string) {
			notFound(t, lists.RemoveContactFromList(f.ctx, f.workspaceID, email, f.listID))
		}},
		{"deletion of the contact's rows", "active", func(t *testing.T, email string) {
			require.NoError(t, lists.DeleteForEmail(f.ctx, f.workspaceID, email))
		}},
	}

	for _, writer := range writers {
		t.Run(writer.name, func(t *testing.T) {
			id, before := f.newContact(t, "moving")
			f.subscribe(t, id, writer.status)
			after := "new-" + before

			change := holdRows(t, f.ctx, f.db, "contact_timeline", "INSERT",
				uuidIs("NEW.contact_id", id)+" AND "+textIs("NEW.kind", "contact.updated"))
			moved := make(chan int, 1)
			go func() { moved <- renameAside(f, id, after) }()
			change.waitHeld("the change of address should stop inside its timeline entry")

			written := make(chan struct{})
			go func() {
				defer close(written)
				writer.write(t, before)
			}()
			require.Eventually(t, func() bool { return f.waitingOn("contact_lists") == 1 },
				30*time.Second, 20*time.Millisecond, "the write should wait for the change of address")
			select {
			case <-written:
				t.Fatal("the write finished while the address was changing")
			default:
			}

			change.open()
			require.Equal(t, http.StatusOK, <-moved)
			<-written

			assert.Equal(t, id, f.contactAt(t, after))
			assert.Empty(t, f.contactAt(t, before), "nobody holds the address the write named")
			assert.Equal(t, writer.status, f.listStatus(t, id), "the contact keeps its status at its new address")
			assert.Zero(t, f.count(t, `SELECT COUNT(*) FROM contact_lists
				WHERE contact_id = $1::uuid AND list_id = $2 AND deleted_at IS NOT NULL`, id, f.listID),
				"the contact stays on the list")
		})
	}
}

// The unsubscribe link of an email a list's automation sent to a contact that is not on the
// list, followed while that contact moves away from the address of the email, reaches the
// contact all the same: its opt-out is recorded once the change of address is, and the link
// answers with what it ended. The same holds for the opt-out an email provider reports,
// written by the list service once the provider's event is stored. That opt-out is run here
// from the service itself: the webhook stores the event first, and that insert already
// waits for the change of address, so through the webhook the opt-out would only start once
// the change is committed.
//
// The change of address is stopped inside the timeline entry it writes, as above, and the
// unsubscribe is seen waiting inside a write to contact_lists.
func TestUnsubscribeLinkDuringEmailChangeReachesTheContactTheEmailWasSentTo(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	suite := testutil.NewIntegrationTestSuite(t, func(cfg *config.Config) testutil.AppInterface { return app.NewApp(cfg) })
	defer func() { suite.Cleanup() }()
	f := newDeletionFixture(t, suite)
	workspace, err := suite.ServerManager.GetApp().GetWorkspaceRepository().GetByID(f.ctx, f.workspaceID)
	require.NoError(t, err)
	workspaces := suite.ServerManager.GetApp().GetWorkspaceRepository()
	lists := service.NewListService(repository.NewListRepository(workspaces), workspaces,
		repository.NewContactListRepository(workspaces), repository.NewContactRepository(workspaces),
		repository.NewMessageHistoryRepository(workspaces), nil, nil, suite.ServerManager.GetApp().GetLogger(), "", nil)

	type answer struct {
		status int
		body   string
	}
	// sentFor notes an email the list's automation sent to the contact at the address.
	sentFor := func(t *testing.T, contactID, email string) string {
		t.Helper()
		messageID := uuid.New().String()
		f.exec(t, `INSERT INTO message_history (id, contact_id, contact_email, list_id, template_id, template_version, channel, message_data, sent_at)
			VALUES ($1, $2::uuid, $3, $4, 'tmpl', 1, 'email', '{}', NOW())`, messageID, contactID, email, f.listID)
		return messageID
	}
	byLink := func(email, messageID string) answer {
		payload, _ := json.Marshal(map[string]interface{}{
			"wid": f.workspaceID, "email": email, "lids": []string{f.listID}, "mid": messageID,
			"email_hmac": domain.ComputeEmailHMAC(email, workspace.Settings.SecretKey),
		})
		resp, err := http.Post(suite.ServerManager.GetURL()+"/unsubscribe", "application/json", bytes.NewReader(payload))
		if err != nil {
			return answer{0, err.Error()}
		}
		defer func() { _ = resp.Body.Close() }()
		raw, _ := io.ReadAll(resp.Body)
		return answer{resp.StatusCode, string(raw)}
	}
	byProvider := func(email, messageID string) answer {
		if err := lists.UnsubscribeFromMessageList(f.ctx, f.workspaceID, email, f.listID, messageID, time.Time{}); err != nil {
			return answer{http.StatusInternalServerError, err.Error()}
		}
		// What the webhook does next, once the list is written.
		if err := repository.NewMessageHistoryRepository(workspaces).SetStatusesIfNotSet(f.ctx, f.workspaceID,
			[]domain.MessageEventUpdate{{ID: messageID, Event: domain.MessageEventUnsubscribed, Timestamp: time.Now()}}); err != nil {
			return answer{http.StatusInternalServerError, err.Error()}
		}
		return answer{http.StatusOK, ""}
	}

	cases := []struct {
		name   string
		member bool
		send   func(email, messageID string) answer
		ended  bool // the link answers with the list it ended, for an undo
	}{
		{"by the link, not on the list", false, byLink, false},
		{"by the link, on the list", true, byLink, true},
		{"by the provider, not on the list", false, byProvider, false},
		{"by the provider, on the list", true, byProvider, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			id, before := f.newContact(t, "moving")
			if c.member {
				f.subscribe(t, id, "active")
			}
			messageID := sentFor(t, id, before)
			after := "new-" + before

			change := holdRows(t, f.ctx, f.db, "contact_timeline", "INSERT",
				uuidIs("NEW.contact_id", id)+" AND "+textIs("NEW.kind", "contact.updated"))
			moved := make(chan int, 1)
			go func() { moved <- renameAside(f, id, after) }()
			change.waitHeld("the change of address should stop inside its timeline entry")

			sent := make(chan answer, 1)
			go func() { sent <- c.send(before, messageID) }()
			require.Eventually(t, func() bool { return f.waitingOn("contact_lists") == 1 },
				30*time.Second, 20*time.Millisecond, "the unsubscribe should wait for the change of address")
			select {
			case got := <-sent:
				t.Fatalf("the unsubscribe finished while the address was changing: %d %s", got.status, got.body)
			default:
			}

			change.open()
			require.Equal(t, http.StatusOK, <-moved)
			got := <-sent
			require.Equal(t, http.StatusOK, got.status, got.body)

			assert.Equal(t, id, f.contactAt(t, after))
			assert.Equal(t, "unsubscribed", f.listStatus(t, id), "the contact the email was sent to is unsubscribed")
			assert.Equal(t, 1, f.count(t, `SELECT COUNT(*) FROM message_history WHERE id = $1 AND unsubscribed_at IS NOT NULL`, messageID),
				"the email is marked unsubscribed")
			if c.ended {
				var ended struct {
					Lists []struct {
						ID    string `json:"id"`
						Token string `json:"resubscribe_token"`
					} `json:"unsubscribed_lists"`
				}
				require.NoError(t, json.Unmarshal([]byte(got.body), &ended), got.body)
				require.Len(t, ended.Lists, 1, got.body)
				assert.Equal(t, f.listID, ended.Lists[0].ID)
				assert.NotEmpty(t, ended.Lists[0].Token, "the page can offer the undo")
			}
		})
	}
}

// renameAside gives a contact another address through the API and answers the status, for a
// goroutine: it fails no test, so that a test that stops early leaves nothing to report late.
func renameAside(f *deletionFixture, contactID, to string) int {
	resp, err := f.suite.APIClient.Post("/api/contacts.upsert", map[string]interface{}{
		"workspace_id": f.workspaceID,
		"contact":      map[string]interface{}{"id": contactID, "email": to},
	})
	if err != nil {
		return 0
	}
	defer func() { _ = resp.Body.Close() }()
	return resp.StatusCode
}

// The contact an unsubscribe link ends the row of, as the holder of the address, can change
// address just after, before the link reads the contact its email was sent to: that read
// then names the same contact. Its row is ended once, so the undo offered by the page puts
// it back.
//
// The link is stopped between the holder's opt-out and that read, by a hook the service
// calls there; the change of address commits from the hook.
func TestUnsubscribeLinkFollowedByAChangeOfAddressKeepsItsUndo(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	suite := testutil.NewIntegrationTestSuite(t, func(cfg *config.Config) testutil.AppInterface { return app.NewApp(cfg) })
	defer func() { suite.Cleanup() }()
	t.Cleanup(func() { service.SetUnsubscribeBeforeRecipientReadHook(nil) })
	f := newDeletionFixture(t, suite)
	workspace, err := suite.ServerManager.GetApp().GetWorkspaceRepository().GetByID(f.ctx, f.workspaceID)
	require.NoError(t, err)

	post := func(path string, body map[string]interface{}) (int, string) {
		payload, _ := json.Marshal(body)
		resp, err := http.Post(suite.ServerManager.GetURL()+path, "application/json", bytes.NewReader(payload))
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(raw)
	}

	id, before := f.newContact(t, "leaving")
	f.subscribe(t, id, "active")
	messageID := uuid.New().String()
	f.exec(t, `INSERT INTO message_history (id, contact_id, contact_email, list_id, template_id, template_version, channel, message_data, sent_at)
		VALUES ($1, $2::uuid, $3, $4, 'tmpl', 1, 'email', '{}', NOW())`, messageID, id, before, f.listID)
	after := "new-" + before

	reached := false
	service.SetUnsubscribeBeforeRecipientReadHook(func(_ context.Context, mid string) {
		if mid != messageID || reached {
			return
		}
		reached = true
		assert.Equal(t, "unsubscribed", f.listStatus(t, id), "the holder's opt-out is written")
		assert.Equal(t, http.StatusOK, renameAside(f, id, after), "the change of address commits")
	})

	signature := domain.ComputeEmailHMAC(before, workspace.Settings.SecretKey)
	status, raw := post("/unsubscribe", map[string]interface{}{
		"wid": f.workspaceID, "email": before, "lids": []string{f.listID}, "mid": messageID, "email_hmac": signature,
	})
	require.Equal(t, http.StatusOK, status, raw)
	require.True(t, reached, "the link should stop between the holder's opt-out and the read of the recipient")
	assert.Equal(t, id, f.contactAt(t, after))
	assert.Equal(t, "unsubscribed", f.listStatus(t, id))

	var ended struct {
		Lists []struct {
			ID    string `json:"id"`
			Token string `json:"resubscribe_token"`
		} `json:"unsubscribed_lists"`
	}
	require.NoError(t, json.Unmarshal([]byte(raw), &ended), raw)
	require.Len(t, ended.Lists, 1, raw)
	require.NotEmpty(t, ended.Lists[0].Token, raw)

	status, raw = post("/resubscribe", map[string]interface{}{
		"wid": f.workspaceID, "email": before, "lid": f.listID, "token": ended.Lists[0].Token, "email_hmac": signature,
	})
	require.Equal(t, http.StatusOK, status, raw)
	assert.Equal(t, "active", f.listStatus(t, id), "the undo puts the contact back on the list")
}
