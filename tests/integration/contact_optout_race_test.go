//go:build integration
// +build integration

package integration

import (
	"fmt"
	"net/http"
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

// listStatus reads the status of a contact on the fixture's list, empty when it has no row.
func (f *deletionFixture) listStatus(t *testing.T, contactID string) string {
	t.Helper()
	var status string
	err := f.db.QueryRowContext(f.ctx,
		`SELECT COALESCE((SELECT status FROM contact_lists WHERE contact_id = $1::uuid AND list_id = $2), '')`, contactID, f.listID).Scan(&status)
	require.NoError(t, err)
	return status
}

// subscribe gives a contact a row on the fixture's list.
func (f *deletionFixture) subscribe(t *testing.T, contactID, status string) {
	t.Helper()
	f.exec(t, `INSERT INTO contact_lists (contact_id, list_id, status) VALUES ($1::uuid, $2, $3)
		ON CONFLICT (contact_id, list_id) DO UPDATE SET status = EXCLUDED.status, updated_at = NOW()`, contactID, f.listID, status)
}

// contactAt returns the id of the contact that holds an address, empty when nobody does.
func (f *deletionFixture) contactAt(t *testing.T, email string) string {
	t.Helper()
	var id string
	err := f.db.QueryRowContext(f.ctx, `SELECT COALESCE((SELECT id::text FROM contacts WHERE email = $1), '')`, email).Scan(&id)
	require.NoError(t, err)
	return id
}

// A hard bounce is about an address. One that comes back for an address its contact has
// left does not follow the contact to the address it holds now: it blocks the bounced
// address, for whoever holds it, now or later.
//
// Requirements: SEND-024, SEND-025, SEND-085.
func TestBounceAfterEmailChangeKeepsContactAtNewAddress(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	suite := testutil.NewIntegrationTestSuite(t, func(cfg *config.Config) testutil.AppInterface { return app.NewApp(cfg) })
	defer func() { suite.Cleanup() }()
	f := newDeletionFixture(t, suite)
	factory, client := suite.DataFactory, suite.APIClient

	template, err := factory.CreateTemplate(f.workspaceID)
	require.NoError(t, err)
	integration, err := factory.CreateIntegration(f.workspaceID,
		testutil.WithIntegrationName("Bounces"),
		testutil.WithIntegrationEmailProvider(domain.EmailProvider{
			Kind:     domain.EmailProviderKindPostmark,
			Senders:  []domain.EmailSender{domain.NewEmailSender("test@example.com", "Test Sender")},
			Postmark: &domain.PostmarkSettings{ServerToken: "test-token"},
		}))
	require.NoError(t, err)
	webhook := fmt.Sprintf("/webhooks/email?provider=%s&workspace_id=%s&integration_id=%s", domain.EmailProviderKindPostmark, f.workspaceID, integration.ID)
	at := time.Now().UTC().Truncate(time.Second)

	// hardBounce posts the provider's report that the email bounced at the address.
	hardBounce := func(messageID, address string) (int, string) {
		resp, err := client.PostRaw(webhook, postmarkBouncePayload(messageID, address, "HardBounce", numericID(uuid.New().String()), at))
		if err != nil {
			return 0, err.Error()
		}
		defer func() { _ = resp.Body.Close() }()
		body, _ := client.ReadBody(resp)
		return resp.StatusCode, body
	}
	bounced := func(t *testing.T, messageID string) bool {
		t.Helper()
		return f.count(t, `SELECT COUNT(*) FROM message_history WHERE id = $1 AND bounced_at IS NOT NULL`, messageID) == 1
	}
	const blocked = "hard_bounce:provider_webhook"

	t.Run("nobody holds the address any more: the bounce is recorded on the message and blocks the address left", func(t *testing.T) {
		id, old := f.newContact(t, "moved")
		f.subscribe(t, id, "active")
		messageID := sentEmailID(t, factory, f.workspaceID, template.ID, old)
		status, body := f.rename(t, id, "now-"+old)
		require.Equal(t, http.StatusOK, status, body)

		status, body = hardBounce(messageID, old)
		require.Equal(t, http.StatusOK, status, body)

		assert.True(t, bounced(t, messageID), "the message is marked bounced")
		assert.Equal(t, blocked, addressBlocks(t, f.db, old))
		assert.Empty(t, addressBlocks(t, f.db, "now-"+old), "the address the contact holds now stays open")
		assert.Equal(t, "active", f.listStatus(t, id), "the contact stays subscribed at its new address")
	})

	t.Run("another contact holds the address: that contact is not written to, and the one who left is", func(t *testing.T) {
		id, old := f.newContact(t, "replaced")
		f.subscribe(t, id, "active")
		messageID := sentEmailID(t, factory, f.workspaceID, template.ID, old)
		status, body := f.rename(t, id, "now-"+old)
		require.Equal(t, http.StatusOK, status, body)
		holderID, _ := f.newContactAt(t, old)
		f.subscribe(t, holderID, "active")

		status, body = hardBounce(messageID, old)
		require.Equal(t, http.StatusOK, status, body)

		assert.Equal(t, blocked, addressBlocks(t, f.db, old), "the address bounced: its holder is not written to again")
		assert.Empty(t, addressBlocks(t, f.db, "now-"+old), "the address of the contact that left stays open")
		assert.Equal(t, "active", f.listStatus(t, id))
		assert.Equal(t, "active", f.listStatus(t, holderID), "the subscription says what the contact chose")
	})

	// The change of address is stopped inside the statement that writes it: the contact
	// row is locked, and the new address is not committed. The bounce that arrives then
	// waits for the change, and stays at the address the contact left.
	t.Run("the bounce arrives while the address is changing: it waits, then blocks the address left", func(t *testing.T) {
		id, old := f.newContact(t, "moving")
		f.subscribe(t, id, "active")
		messageID := sentEmailID(t, factory, f.workspaceID, template.ID, old)

		change := holdRows(t, f.ctx, f.db, "contacts", "UPDATE", uuidIs("OLD.id", id))
		type answer struct {
			status int
			body   string
		}
		renamed := make(chan answer, 1)
		go func() {
			status, body := f.rename(t, id, "now-"+old)
			renamed <- answer{status, body}
		}()
		change.waitHeld("the change of address should stop inside its update")

		reported := make(chan answer, 1)
		go func() {
			status, body := hardBounce(messageID, old)
			reported <- answer{status, body}
		}()
		require.Eventually(t, func() bool { return f.waitingOn("FOR KEY SHARE") == 1 },
			30*time.Second, 20*time.Millisecond, "the bounce should wait for the change of address")
		select {
		case got := <-reported:
			t.Fatalf("the bounce was recorded while the address was changing: %d %s", got.status, got.body)
		default:
		}

		change.open()
		got := <-renamed
		require.Equal(t, http.StatusOK, got.status, got.body)
		got = <-reported
		require.Equal(t, http.StatusOK, got.status, got.body)

		assert.Equal(t, id, f.contactAt(t, "now-"+old))
		assert.True(t, bounced(t, messageID), "the message is marked bounced")
		assert.Equal(t, blocked, addressBlocks(t, f.db, old))
		assert.Empty(t, addressBlocks(t, f.db, "now-"+old), "the address the contact holds now stays open")
		assert.Equal(t, "active", f.listStatus(t, id), "the contact stays subscribed at its new address")
		assert.Zero(t, f.hashes(t, old), "a bounce is no refusal of a list")
	})
}

// An opt-out stays with the address it was given for when the contact leaves that address,
// so that a contact created there later is not written to. Neither a contact created while
// the address is being left, nor an unsubscribe written while it is being left, escapes
// that.
//
// Requirements: SEND-023, SEND-084.
func TestOptOutRestoreDuringEmailChangeKeepsSuppression(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	suite := testutil.NewIntegrationTestSuite(t, func(cfg *config.Config) testutil.AppInterface { return app.NewApp(cfg) })
	defer func() { suite.Cleanup() }()
	f := newDeletionFixture(t, suite)
	client := suite.APIClient

	type answer struct {
		status int
		body   string
	}
	// importAt imports a contact at an address, subscribed to the list.
	importAt := func(address string) answer {
		resp, err := client.BatchImportContacts([]map[string]interface{}{{"email": address}}, []string{f.listID})
		if err != nil {
			return answer{0, err.Error()}
		}
		defer func() { _ = resp.Body.Close() }()
		body, _ := client.ReadBody(resp)
		return answer{resp.StatusCode, body}
	}
	renameBeside := func(t *testing.T, id, to string) <-chan answer {
		t.Helper()
		renamed := make(chan answer, 1)
		go func() {
			status, body := f.rename(t, id, to)
			renamed <- answer{status, body}
		}()
		return renamed
	}

	// The change of address is stopped inside its statement, at the moment it writes the
	// opt-outs it leaves at the old address: the contact row is locked, nothing is committed.
	t.Run("a contact imported at an address while its holder leaves it gets the opt-outs left there", func(t *testing.T) {
		id, old := f.newContact(t, "unsubscribed")
		f.subscribe(t, id, "unsubscribed")

		left := holdRows(t, f.ctx, f.db, "contact_opt_out_hashes", "INSERT", "NEW.source = 'rename'")
		renamed := renameBeside(t, id, "now-"+old)
		left.waitHeld("the change of address should stop while it writes the opt-outs it leaves")

		imported := make(chan answer, 1)
		go func() { imported <- importAt(old) }()
		require.Eventually(t, func() bool { return f.waitingOn("FROM contacts") == 1 },
			30*time.Second, 20*time.Millisecond, "the import should wait for the change of address")
		select {
		case got := <-imported:
			t.Fatalf("the import finished while the address was changing: %d %s", got.status, got.body)
		default:
		}

		left.open()
		got := <-renamed
		require.Equal(t, http.StatusOK, got.status, got.body)
		got = <-imported
		require.Equal(t, http.StatusOK, got.status, got.body)

		assert.Equal(t, id, f.contactAt(t, "now-"+old), "the contact moved")
		assert.Equal(t, "unsubscribed", f.listStatus(t, id), "its status follows it")
		newcomer := f.contactAt(t, old)
		require.NotEmpty(t, newcomer, "the import created a contact at the address")
		require.NotEqual(t, id, newcomer)
		assert.Equal(t, "unsubscribed", f.listStatus(t, newcomer), "the address unsubscribed: the import does not subscribe it")
		assert.Zero(t, f.hashes(t, old), "the opt-out is on the new contact, no longer kept apart")
	})

	// The unsubscribe is stopped inside its statement: the contact's list row is locked,
	// the new status is not committed.
	t.Run("an unsubscribe written while the contact changes address is kept at the address it leaves", func(t *testing.T) {
		id, old := f.newContact(t, "leaving")
		f.subscribe(t, id, "active")

		unsubscribe := holdRows(t, f.ctx, f.db, "contact_lists", "UPDATE", uuidIs("OLD.contact_id", id)+" AND NEW.status = 'unsubscribed'")
		unsubscribed := make(chan answer, 1)
		go func() {
			resp, err := client.Post("/api/contactLists.updateStatus", map[string]interface{}{
				"workspace_id": f.workspaceID, "contact_id": id, "list_id": f.listID, "status": "unsubscribed",
			})
			if err != nil {
				unsubscribed <- answer{0, err.Error()}
				return
			}
			defer func() { _ = resp.Body.Close() }()
			body, _ := client.ReadBody(resp)
			unsubscribed <- answer{resp.StatusCode, body}
		}()
		unsubscribe.waitHeld("the unsubscribe should stop inside its update")

		renamed := renameBeside(t, id, "now-"+old)
		require.Eventually(t, func() bool { return f.waitingOn("UPDATE contacts") == 1 },
			30*time.Second, 20*time.Millisecond, "the change of address should wait for the unsubscribe")
		select {
		case got := <-renamed:
			t.Fatalf("the change of address finished while the unsubscribe was being written: %d %s", got.status, got.body)
		default:
		}

		unsubscribe.open()
		got := <-unsubscribed
		require.Equal(t, http.StatusOK, got.status, got.body)
		got = <-renamed
		require.Equal(t, http.StatusOK, got.status, got.body)

		assert.Equal(t, "unsubscribed", f.listStatus(t, id))
		assert.Equal(t, 1, f.count(t, `SELECT COUNT(*) FROM contact_opt_out_hashes
			WHERE email_hash = contact_opt_out_hash($1) AND list_id = $2 AND status = 'unsubscribed' AND source = 'rename'`, old, f.listID),
			"the unsubscribe is kept at the address the contact left")

		// And a contact imported there later is not subscribed.
		later := importAt(old)
		require.Equal(t, http.StatusOK, later.status, later.body)
		newcomer := f.contactAt(t, old)
		require.NotEmpty(t, newcomer)
		require.NotEqual(t, id, newcomer)
		assert.Equal(t, "unsubscribed", f.listStatus(t, newcomer))
		assert.Zero(t, f.hashes(t, old))
	})
}
