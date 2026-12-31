//go:build integration

package integration

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	apphttp "github.com/Notifuse/notifuse/internal/http"
	"github.com/Notifuse/notifuse/internal/repository"
	"github.com/Notifuse/notifuse/internal/service"
)

// listsBench is the sending engine with two lists, "news" (public) and "promo" (private), which
// Ada is subscribed to.
type listsBench struct {
	*sendingBench
	lists *service.ListService
	ada   *domain.Contact
}

const newsletterSecret = "secret-of-the-workspace"

func newListsBench(t *testing.T) *listsBench {
	t.Helper()
	b := &listsBench{sendingBench: newSendingBench(t)}
	b.addTemplate("tpl", domain.TemplateCategoryMarketing, `Hello {{ contact.first_name }}`)
	mustExec(t, b.db, `INSERT INTO lists (id, name, description, is_public) VALUES ('news', 'News', '', true), ('promo', 'Promo', '', false)`)
	mustExec(t, b.db, `INSERT INTO automations (id, workspace_id, name, status, list_id, trigger_config, root_node_id, nodes, stats)
		VALUES ('auto', $1, 'Welcome', 'live', 'news', '{"event_kind": "contact.created", "frequency": "once"}', 'mail', '[]', '{}')`, b.id)
	b.lists = b.newListService()
	b.lists.SetDirectSender(b.admission)
	b.lists.SetSendSubscriptions(b.repo)
	b.ada = b.addContact("ada@example.test", "Ada")
	mustExec(t, b.db, `INSERT INTO contact_lists (contact_id, list_id, status) VALUES ($1, 'news', 'active'), ($1, 'promo', 'active')`, b.ada.ID)
	return b
}

// newListService returns the lists as the previous engine writes them.
func (b *listsBench) newListService() *service.ListService {
	return service.NewListService(repository.NewListRepository(b.workspaces), b.workspaces, repository.NewContactListRepository(b.workspaces),
		repository.NewContactRepository(b.workspaces), repository.NewMessageHistoryRepository(b.workspaces), ownerAuth{}, nil, b.log, "https://api.acme.test", nil)
}

// newsletter asks for an email of a list to whoever has an address, in a journey of its own.
func (b *listsBench) newsletter(address, listID string) string {
	b.t.Helper()
	contactID := b.contactID(address)
	id := b.send(domain.DirectSend{Source: domain.SendSourceAutomation, TemplateID: "tpl", ListID: listID, Contact: &domain.Contact{ID: contactID, Email: address}})
	mustExec(b.t, b.db, `INSERT INTO contact_automations (id, automation_id, contact_id, status) VALUES ($1, 'auto', $2, 'active')`, id, contactID)
	mustExec(b.t, b.db, `UPDATE send_requests SET contact_automation_id = $1 WHERE id = $1`, id)
	return id
}

// sentNewsletter sends it, and tells what became of it.
func (b *listsBench) sentNewsletter(address, listID string) (id, status string) {
	b.t.Helper()
	id = b.newsletter(address, listID)
	b.run(b.claim(domain.SendRoleMarketing, "mkt"))
	b.applyEffects()
	return id, b.status(id)
}

func (b *listsBench) receives(address, listID string) bool {
	b.t.Helper()
	_, status := b.sentNewsletter(address, listID)
	require.Contains(b.t, []string{"sent", "skipped:unsubscribed"}, status)
	return status == "sent"
}

func linkOf(address, messageID string, listIDs ...string) *domain.UnsubscribeFromListsRequest {
	return &domain.UnsubscribeFromListsRequest{
		WorkspaceID: sendingWorkspaceID, Email: address, EmailHMAC: domain.ComputeEmailHMAC(address, newsletterSecret), ListIDs: listIDs, MessageID: messageID,
	}
}

func (b *listsBench) unsubscribe(address, messageID string, listIDs ...string) []domain.UnsubscribedListResult {
	b.t.Helper()
	results, err := b.lists.UnsubscribeFromListsWithResults(context.Background(), linkOf(address, messageID, listIDs...), false)
	require.NoError(b.t, err)
	return results
}

// undo follows the button of the page of an unsubscribe.
func (b *listsBench) undo(address string, result domain.UnsubscribedListResult) error {
	_, err := b.lists.ResubscribeWithToken(context.Background(), &domain.ResubscribeRequest{
		WorkspaceID: b.id, Email: address, EmailHMAC: domain.ComputeEmailHMAC(address, newsletterSecret), ListID: result.ID, Token: result.ResubscribeToken,
	})
	return err
}

// subscribes follows a signed link that subscribes an address.
func (b *listsBench) subscribes(address, listID string) error {
	return b.lists.SubscribeToLists(context.Background(), &domain.SubscribeToListsRequest{
		WorkspaceID: b.id, ListIDs: []string{listID}, Contact: domain.Contact{Email: address, EmailHMAC: domain.ComputeEmailHMAC(address, newsletterSecret)},
	}, false)
}

// imports adds a contact to a list as an import does.
func (b *listsBench) imports(address, listID string) {
	b.t.Helper()
	require.NoError(b.t, repository.NewContactListRepository(b.workspaces).BulkAddContactsToLists(context.Background(), b.id, []string{b.contactID(address)}, []string{listID}, domain.ContactListStatusActive))
}

// on is what the lists say of an address: list=status, with "-" when it was removed.
func (b *listsBench) on(address string) string {
	b.t.Helper()
	return queryString(b.t, b.db, `SELECT COALESCE(string_agg(list_id || '=' || status || CASE WHEN cl.deleted_at IS NOT NULL THEN '-' ELSE '' END, ' ' ORDER BY list_id), '')
		FROM contact_lists cl JOIN contacts c ON c.id = cl.contact_id WHERE c.email = $1`, address)
}

// kept is the refusals kept beside the lists for an address.
func (b *listsBench) kept(address string) string {
	b.t.Helper()
	return queryString(b.t, b.db, `SELECT COALESCE(string_agg(list_id || '=' || status || CASE WHEN removed THEN '-' ELSE '' END, ' ' ORDER BY list_id), '')
		FROM contact_opt_out_hashes WHERE email_hash = contact_opt_out_hash($1)`, address)
}

// breakAutomation makes every write that changes a status on a list fail, as an automation whose
// function no longer works does. It returns what repairs it.
func (b *listsBench) breakAutomation(listID string) (repair func()) {
	b.t.Helper()
	mustExec(b.t, b.db, `CREATE OR REPLACE FUNCTION broken_automation() RETURNS TRIGGER AS $$ BEGIN RAISE EXCEPTION 'column of ada@example.test does not exist'; END; $$ LANGUAGE plpgsql`)
	mustExec(b.t, b.db, `CREATE TRIGGER broken_automation AFTER INSERT ON contact_timeline FOR EACH ROW WHEN (NEW.entity_type = 'contact_list' AND NEW.entity_id = '`+listID+`') EXECUTE FUNCTION broken_automation()`)
	return func() { mustExec(b.t, b.db, `DROP TRIGGER broken_automation ON contact_timeline`) }
}

func (b *listsBench) rename(from, to string) {
	b.t.Helper()
	mustExec(b.t, b.db, `UPDATE contacts SET email = $2 WHERE email = $1`, from, to)
}

// Requirements: SEND-031.
func TestUnsubscribeLinkFollowsItsOwnLists(t *testing.T) {
	t.Run("the list of the email", func(t *testing.T) {
		b := newListsBench(t)
		b.listen()
		id, status := b.sentNewsletter("ada@example.test", "news")
		require.Equal(t, "sent", status)
		results := b.unsubscribe("ada@example.test", id, "news")
		require.Len(t, results, 1)
		assert.Equal(t, "News", results[0].Name)
		assert.Equal(t, "news=unsubscribed promo=active", b.on("ada@example.test"))
		assert.Empty(t, b.unsubscribe("ada@example.test", id, "news"), "twice")
		b.applyEffects()
		assert.Equal(t, "timeline email.sent=1 timeline email.unsubscribed=1 webhook email.sent=1 webhook email.unsubscribed=1", b.told(id))
		assert.False(t, b.receives("ada@example.test", "news"))
		assert.True(t, b.receives("ada@example.test", "promo"))
		b.requireConsistent()
	})
	t.Run("another list, chosen on the page", func(t *testing.T) {
		b := newListsBench(t)
		id, _ := b.sentNewsletter("ada@example.test", "news")
		require.Len(t, b.unsubscribe("ada@example.test", id, "promo", "deleted", "promo"), 1)
		assert.Equal(t, "news=active promo=unsubscribed", b.on("ada@example.test"))
	})
	t.Run("a list that is gone", func(t *testing.T) {
		b := newListsBench(t)
		id, _ := b.sentNewsletter("ada@example.test", "news")
		mustExec(t, b.db, `UPDATE lists SET deleted_at = NOW() WHERE id = 'news'`)
		assert.Empty(t, b.unsubscribe("ada@example.test", id, "news"))
		assert.Equal(t, "", queryString(t, b.db, `SELECT COALESCE(unsubscribed_at::text, '') FROM message_history WHERE id = $1`, id))
	})
	t.Run("an email of no list, and a link without an email", func(t *testing.T) {
		b := newListsBench(t)
		b.addNotification("order")
		id := b.sentOrder("ada@example.test")
		b.unsubscribe("ada@example.test", id, "news")
		b.unsubscribe("ada@example.test", "", "promo")
		assert.Equal(t, "news=unsubscribed promo=unsubscribed", b.on("ada@example.test"))
	})
	t.Run("someone who is not on the list", func(t *testing.T) {
		b := newListsBench(t)
		mustExec(t, b.db, `DELETE FROM contact_lists`)
		id, _ := b.sentNewsletter("ada@example.test", "news")
		assert.Empty(t, b.unsubscribe("ada@example.test", id, "news", "promo"))
		assert.Equal(t, "news=unsubscribed", b.on("ada@example.test"), "it is not told that the other list exists")
		assert.Equal(t, "promo=unsubscribed-", b.kept("ada@example.test"))
		assert.False(t, b.receives("ada@example.test", "promo"))
	})
	t.Run("someone removed from the list", func(t *testing.T) {
		b := newListsBench(t)
		id, _ := b.sentNewsletter("ada@example.test", "news")
		mustExec(t, b.db, `UPDATE contact_lists SET deleted_at = NOW() WHERE list_id = 'news'`)
		assert.Empty(t, b.unsubscribe("ada@example.test", id, "news"))
		assert.Equal(t, "news=unsubscribed- promo=active", b.on("ada@example.test"))
	})
	t.Run("the history of the email is gone, and its address belongs to someone else", func(t *testing.T) {
		b := newListsBench(t)
		id, _ := b.sentNewsletter("ada@example.test", "news")
		b.eraseContact(b.ada.ID)
		other := b.addContact("ada@example.test", "Grace")
		b.subscribe(other, domain.ContactListStatusActive)
		b.unsubscribe("ada@example.test", id, "news")
		assert.Equal(t, "news=unsubscribed", b.on("ada@example.test"))
		assert.Equal(t, "", queryString(t, b.db, `SELECT COALESCE(unsubscribed_at::text, '') FROM message_history WHERE id = $1`, id))
	})
	t.Run("a bounce of the previous engine", func(t *testing.T) {
		b := newListsBench(t)
		b.subscribe(b.ada, domain.ContactListStatusBounced)
		assert.Empty(t, b.unsubscribe("ada@example.test", "", "news"))
		assert.Equal(t, "news=unsubscribed promo=active", b.on("ada@example.test"))
	})
	t.Run("the email of someone else", func(t *testing.T) {
		b := newListsBench(t)
		grace := b.addContact("grace@example.test", "Grace")
		b.subscribe(grace, domain.ContactListStatusActive)
		waiting := b.newsletter("grace@example.test", "news")
		b.unsubscribe("ada@example.test", waiting, "news")
		assert.Equal(t, "pending", b.status(waiting), "it proves nothing of this email")
		assert.Equal(t, "news=active", b.on("grace@example.test"))
	})
}

func TestUnsubscribeByTheAPIKeepsAQueuedEmail(t *testing.T) {
	b := newListsBench(t)
	b.listen()
	waiting := b.newsletter("ada@example.test", "news")
	require.NoError(t, b.lists.UnsubscribeFromLists(context.Background(), linkOf("ada@example.test", waiting, "promo"), true))
	assert.Equal(t, "news=active promo=unsubscribed", b.on("ada@example.test"))
	assert.Equal(t, "pending", b.status(waiting))
	b.applyEffects()
	assert.Equal(t, "timeline email.unsubscribed=1 webhook email.unsubscribed=1", b.told(waiting))
}

// Requirements: SEND-023, SEND-025.
func TestUnsubscribeReachesTheFormerContactAndTheHolder(t *testing.T) {
	b := newListsBench(t)
	id, _ := b.sentNewsletter("ada@example.test", "news")
	b.rename("ada@example.test", "ada@new.test")
	assert.Len(t, b.unsubscribe("ada@example.test", id, "news"), 1)
	assert.Equal(t, "news=unsubscribed promo=active", b.on("ada@new.test"))
	assert.Equal(t, "news=unsubscribed", b.kept("ada@example.test"), "and whoever takes the address")

	b = newListsBench(t)
	id, _ = b.sentNewsletter("ada@example.test", "promo")
	b.rename("ada@example.test", "ada@new.test")
	grace := b.addContact("ada@example.test", "Grace")
	mustExec(t, b.db, `INSERT INTO contact_lists (contact_id, list_id, status) VALUES ($1, 'news', 'active')`, grace.ID)
	results := b.unsubscribe("ada@example.test", id, "news", "promo")
	require.Len(t, results, 2)
	assert.Equal(t, "", results[1].Name, "the holder is not on this private list")
	assert.Equal(t, "news=unsubscribed promo=unsubscribed", b.on("ada@example.test"), "the email was sent for promo")
	assert.Equal(t, "news=active promo=unsubscribed", b.on("ada@new.test"), "only the list of the email")

	require.NoError(t, b.undo("ada@example.test", results[1]))
	assert.Equal(t, "news=active promo=active", b.on("ada@new.test"))
	assert.Equal(t, "news=unsubscribed promo=unsubscribed", b.on("ada@example.test"))
}

// Requirements: SEND-023, SEND-026, SEND-084, SEND-125.
func TestUnsubscribeDuringContactCreationStopsTheNextEmail(t *testing.T) {
	for name, creation := range map[string]string{
		"on the list":  `WITH c AS (INSERT INTO contacts (email) VALUES ('grace@example.test') RETURNING id) INSERT INTO contact_lists (contact_id, list_id, status) SELECT id, 'news', 'active' FROM c`,
		"on no list":   `INSERT INTO contacts (email) VALUES ('grace@example.test')`,
		"imported now": `INSERT INTO contacts (email) VALUES ('grace@example.test')`,
	} {
		t.Run(name, func(t *testing.T) {
			b := newListsBench(t)
			created := b.holdLock(creation)
			b.unsubscribe("grace@example.test", "", "news")
			require.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM contacts WHERE email = 'grace@example.test'`), "the contact was not there yet")
			created()
			if name == "imported now" {
				b.imports("grace@example.test", "news")
				require.Equal(t, "news=active", b.on("grace@example.test"))
			}
			require.Equal(t, "news=unsubscribed-", b.kept("grace@example.test"))
			assert.False(t, b.receives("grace@example.test", "news"))

			b.rename("grace@example.test", "grace@new.test")
			assert.Equal(t, "news=unsubscribed-", b.kept("grace@new.test"))
			assert.False(t, b.receives("grace@new.test", "news"), "at the address it takes")
			b.imports("grace@new.test", "news")
			assert.False(t, b.receives("grace@new.test", "news"), "an import lifts nothing")

			require.NoError(t, b.subscribes("grace@new.test", "news"))
			assert.Equal(t, "", b.kept("grace@new.test"))
			assert.True(t, b.receives("grace@new.test", "news"))
			b.requireConsistent()
		})
	}
}

// Requirements: SEND-023.
func TestUnsubscribeDuringTheRestoreOfAnotherListIsKept(t *testing.T) {
	b := newListsBench(t)
	b.unsubscribe("grace@example.test", "", "news")
	release := b.holdLock(`LOCK TABLE contact_timeline IN EXCLUSIVE MODE`)
	creation := inBackground(t, "the creation", func() {
		_, err := b.db.Exec(`INSERT INTO contacts (email) VALUES ('grace@example.test')`)
		assert.NoError(t, err)
	})
	b.waitForLockWaiters(1)
	b.unsubscribe("grace@example.test", "", "promo")
	require.Equal(t, "news=unsubscribed- promo=unsubscribed-", b.kept("grace@example.test"), "the restore is not over")
	release()
	creation()
	assert.Equal(t, "news=unsubscribed-", b.on("grace@example.test"))
	assert.Equal(t, "promo=unsubscribed-", b.kept("grace@example.test"))
	assert.False(t, b.receives("grace@example.test", "promo"))
}

// Requirements: SEND-084.
func TestPurgeKeepsTheOptOutOfAHeldAddress(t *testing.T) {
	b := newListsBench(t)
	mustExec(t, b.db, `INSERT INTO contact_opt_out_hashes (email_hash, list_id, status, opted_out_at, recorded_at, source) VALUES
		(contact_opt_out_hash('ada@example.test'), 'news', 'unsubscribed', NOW() - INTERVAL '4 years', NOW() - INTERVAL '4 years', 'unsubscribe'),
		(contact_opt_out_hash('ada@example.test'), 'gone', 'unsubscribed', NOW() - INTERVAL '4 years', NOW() - INTERVAL '4 years', 'unsubscribe'),
		(contact_opt_out_hash('free@example.test'), 'news', 'unsubscribed', NOW() - INTERVAL '4 years', NOW() - INTERVAL '4 years', 'unsubscribe')`)
	erasure := repository.NewContactErasureRepository(b.workspaces, repository.WithSendingSchema())
	purge := func() int64 {
		purged, err := erasure.PurgeOptOutHashes(context.Background(), b.id, time.Now().AddDate(-3, 0, 0))
		require.NoError(t, err)
		return purged
	}
	assert.EqualValues(t, 2, purge())
	assert.Equal(t, "news=unsubscribed", b.kept("ada@example.test"))
	assert.Equal(t, "", b.kept("free@example.test"))
	assert.Equal(t, 1, queryInt(t, b.db, `SELECT count(*) FROM contact_opt_out_hashes WHERE recorded_at > NOW() - INTERVAL '1 hour' AND opted_out_at < NOW() - INTERVAL '3 years'`),
		"it is not compared again tomorrow, and is as old as before")
	assert.False(t, b.receives("ada@example.test", "news"))
}

func TestOldUndoKeepsANewerUnsubscribe(t *testing.T) {
	t.Run("undone at once", func(t *testing.T) {
		b := newListsBench(t)
		mustExec(t, b.db, `UPDATE contact_lists SET status = 'pending' WHERE list_id = 'news'`)
		results := b.unsubscribe("ada@example.test", "", "news", "promo")
		require.Len(t, results, 2)
		require.NoError(t, b.undo("ada@example.test", results[0]))
		require.NoError(t, b.undo("ada@example.test", results[1]))
		assert.Equal(t, "news=pending promo=active", b.on("ada@example.test"))
		assert.NoError(t, b.undo("ada@example.test", results[1]), "clicked twice")
	})
	t.Run("a second unsubscribe since", func(t *testing.T) {
		b := newListsBench(t)
		first := b.unsubscribe("ada@example.test", "", "news")
		b.unsubscribe("ada@example.test", "", "news")
		assert.ErrorIs(t, b.undo("ada@example.test", first[0]), domain.ErrResubscribeNotAllowed)
		assert.Equal(t, "news=unsubscribed promo=active", b.on("ada@example.test"))
	})
	t.Run("a second one that the list could not take", func(t *testing.T) {
		b := newListsBench(t)
		first := b.unsubscribe("ada@example.test", "", "news")
		// Only a write that keeps the status fails.
		mustExec(t, b.db, `CREATE FUNCTION refuse_the_same() RETURNS TRIGGER AS $$ BEGIN IF NEW.status = OLD.status THEN RAISE EXCEPTION 'no'; END IF; RETURN NEW; END; $$ LANGUAGE plpgsql`)
		mustExec(t, b.db, `CREATE TRIGGER refuse_the_same BEFORE UPDATE ON contact_lists FOR EACH ROW EXECUTE FUNCTION refuse_the_same()`)
		b.unsubscribe("ada@example.test", "", "news")
		require.Equal(t, "news=unsubscribed", b.kept("ada@example.test"))
		require.NoError(t, b.undo("ada@example.test", first[0]))
		assert.Equal(t, "news=unsubscribed", b.kept("ada@example.test"))
		assert.False(t, b.receives("ada@example.test", "news"), "the second one stays")
	})
}

// Requirements: SEND-093.
func TestReadingAnUnsubscribeLinkKeepsTheSubscription(t *testing.T) {
	b := newListsBench(t)
	mux := http.NewServeMux()
	apphttp.NewNotificationCenterHandler(nil, b.lists, b.log, nil).RegisterRoutes(mux)
	link := "/unsubscribe-oneclick?" + url.Values{
		"wid": {b.id}, "email": {"ada@example.test"}, "email_hmac": {domain.ComputeEmailHMAC("ada@example.test", newsletterSecret)}, "lids": {"news"},
	}.Encode()
	ask := func(method, body string) int {
		request := httptest.NewRequest(method, link, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		answer := httptest.NewRecorder()
		mux.ServeHTTP(answer, request)
		return answer.Code
	}
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		assert.Less(t, ask(method, ""), 400)
		assert.Equal(t, "news=active promo=active", b.on("ada@example.test"), method)
	}

	mustExec(t, b.db, `UPDATE engine_state SET migration_status = 'draining'`)
	assert.Equal(t, http.StatusServiceUnavailable, ask(http.MethodPost, "List-Unsubscribe=One-Click"), "the workspace is being upgraded")
	mustExec(t, b.db, `UPDATE engine_state SET migration_status = 'ready'`)
	assert.Equal(t, http.StatusOK, ask(http.MethodPost, "List-Unsubscribe=One-Click"))
	assert.Equal(t, "news=unsubscribed promo=active", b.on("ada@example.test"))
}

func TestUnsubscribeOfTwoListsDuringAnImportFinishes(t *testing.T) {
	const write = `UPDATE contact_lists SET status = 'active', updated_at = NOW() WHERE list_id = $1 AND status NOT IN ('unsubscribed', 'bounced', 'complained')`
	left := func(b *listsBench) {
		assert.Equal(b.t, "news=unsubscribed promo=unsubscribed", b.on("ada@example.test"))
	}

	t.Run("the import first", func(t *testing.T) {
		b := newListsBench(t)
		tx, err := b.db.Begin()
		require.NoError(t, err)
		defer func() { _ = tx.Rollback() }()
		_, err = tx.Exec(write, "news")
		require.NoError(t, err)
		unsubscribed := inBackground(t, "the unsubscribe", func() { b.unsubscribe("ada@example.test", "", "promo", "news") })
		b.waitForLockWaiters(1)
		_, err = tx.Exec(write, "promo")
		require.NoError(t, err)
		require.NoError(t, tx.Commit())
		unsubscribed()
		left(b)
	})
	t.Run("the unsubscribe first", func(t *testing.T) {
		b := newListsBench(t)
		written := newBarrier(t, "the end of the unsubscribe")
		repository.SetSendingHooks(&repository.SendingHooks{BeforeReturnCommit: written.hook})
		unsubscribed := inBackground(t, "the unsubscribe", func() { b.unsubscribe("ada@example.test", "", "promo", "news") })
		written.wait()
		imported := inBackground(t, "the import", func() {
			for _, list := range []string{"news", "promo"} {
				_, err := b.db.Exec(write, list)
				assert.NoError(t, err)
			}
		})
		b.waitForLockWaiters(1)
		written.open()
		unsubscribed()
		imported()
		left(b)
	})
	t.Run("each waits for the other", func(t *testing.T) {
		b := newListsBench(t)
		mustExec(t, b.db, `CREATE TABLE segment_queue_of_the_test (contact_id UUID PRIMARY KEY)`)
		mustExec(t, b.db, `INSERT INTO segment_queue_of_the_test VALUES ($1)`, b.ada.ID)
		mustExec(t, b.db, `CREATE FUNCTION queue_of_the_test() RETURNS TRIGGER AS $$ BEGIN PERFORM 1 FROM segment_queue_of_the_test WHERE contact_id = NEW.contact_id FOR UPDATE; RETURN NEW; END; $$ LANGUAGE plpgsql`)
		mustExec(t, b.db, `CREATE TRIGGER queue_of_the_test AFTER INSERT OR UPDATE ON contact_lists FOR EACH ROW EXECUTE FUNCTION queue_of_the_test()`)
		tx, err := b.db.Begin()
		require.NoError(t, err)
		defer func() { _ = tx.Rollback() }()
		_, err = tx.Exec(`INSERT INTO contact_lists (contact_id, list_id, status) VALUES ($1, 'another', 'active')`, b.ada.ID)
		require.NoError(t, err)
		unsubscribed := inBackground(t, "the unsubscribe", func() { b.unsubscribe("ada@example.test", "", "news", "promo") })
		b.waitForLockWaiters(1)
		if _, err = tx.Exec(write, "news"); err == nil {
			_ = tx.Commit()
		} else {
			_ = tx.Rollback()
		}
		unsubscribed()
		assert.Contains(t, b.on("ada@example.test"), "news=unsubscribed promo=unsubscribed")
		assert.Equal(t, "", b.kept("ada@example.test"))
	})
}

// Requirements: SEND-125.
func TestUnsubscribeDuringALongImportIsKeptBesideTheList(t *testing.T) {
	b := newListsBench(t)
	id, _ := b.sentNewsletter("ada@example.test", "news")
	b.rename("ada@example.test", "ada@new.test")
	release := b.holdLock(`UPDATE contact_lists SET updated_at = NOW()`)
	assert.Empty(t, b.unsubscribe("ada@example.test", id, "news"))
	release()
	assert.Equal(t, "news=active promo=active", b.on("ada@new.test"))
	assert.Equal(t, "news=unsubscribed", b.kept("ada@new.test"))
	assert.Equal(t, "news=unsubscribed", b.kept("ada@example.test"))
	assert.False(t, b.receives("ada@new.test", "news"))
	assert.True(t, b.receives("ada@new.test", "promo"))
}

func TestLateUnsubscribeKeepsANewerSubscription(t *testing.T) {
	late := func(b *listsBench, messageID string) {
		b.t.Helper()
		_, err := b.repo.Unsubscribe(context.Background(), b.id, domain.SendUnsubscribe{
			Address: "ada@example.test", ListIDs: []string{"news"}, MessageID: messageID, EventID: uuid.NewString(), At: time.Now().Add(-time.Minute),
		})
		require.NoError(b.t, err)
	}
	t.Run("subscribed again on purpose", func(t *testing.T) {
		b := newListsBench(t)
		id, _ := b.sentNewsletter("ada@example.test", "news")
		require.NoError(t, b.subscribes("ada@example.test", "news"))
		late(b, id)
		assert.Equal(t, "news=active promo=active", b.on("ada@example.test"))
		assert.Equal(t, "", b.kept("ada@example.test"))
		assert.True(t, b.receives("ada@example.test", "news"))
	})
	t.Run("imported again", func(t *testing.T) {
		b := newListsBench(t)
		id, _ := b.sentNewsletter("ada@example.test", "news")
		b.imports("ada@example.test", "news")
		late(b, id)
		assert.Equal(t, "news=unsubscribed promo=active", b.on("ada@example.test"))
	})
	t.Run("reported twice", func(t *testing.T) {
		b := newListsBench(t)
		id, _ := b.sentNewsletter("ada@example.test", "news")
		event := domain.SendUnsubscribe{Address: "ada@example.test", ListIDs: []string{"news"}, MessageID: id, EventID: uuid.NewString(), At: time.Now()}
		for range 2 {
			_, err := b.repo.Unsubscribe(context.Background(), b.id, event)
			require.NoError(t, err)
			mustExec(t, b.db, `UPDATE contact_lists SET status = 'active' WHERE list_id = 'promo'`)
		}
		assert.Equal(t, 1, queryInt(t, b.db, `SELECT count(*) FROM contact_timeline WHERE kind = 'list.unsubscribed'`))
	})
}

func TestLateUnsubscribeDuringASubscriptionKeepsIt(t *testing.T) {
	b := newListsBench(t)
	id, _ := b.sentNewsletter("ada@example.test", "news")
	mustExec(t, b.db, `DELETE FROM contact_lists WHERE list_id = 'news'`)
	tx, err := b.db.Begin()
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	_, err = tx.Exec(`INSERT INTO contact_lists (contact_id, list_id, status, resubscribed_at) VALUES ($1, 'news', 'active', clock_timestamp())`, b.ada.ID)
	require.NoError(t, err)
	unsubscribed := inBackground(t, "the late unsubscribe", func() {
		_, err := b.repo.Unsubscribe(context.Background(), b.id, domain.SendUnsubscribe{
			Address: "ada@example.test", ListIDs: []string{"news"}, MessageID: id, EventID: uuid.NewString(), At: time.Now().Add(-time.Minute),
		})
		assert.NoError(t, err)
	})
	b.waitForLockWaiters(1)
	require.NoError(t, tx.Commit())
	unsubscribed()
	assert.Equal(t, "news=active promo=active", b.on("ada@example.test"))
	assert.Equal(t, "", b.kept("ada@example.test"))
	assert.True(t, b.receives("ada@example.test", "news"))
}

func TestLateUnsubscribeKeepsTheDateOfANewerRefusal(t *testing.T) {
	b := newListsBench(t)
	keptAt := func() string {
		return queryString(t, b.db, `SELECT opted_out_at::text FROM contact_opt_out_hashes WHERE email_hash = contact_opt_out_hash('nobody@example.test') AND list_id = 'news'`)
	}
	refuse := func(at time.Time) string {
		_, err := b.repo.Unsubscribe(context.Background(), b.id, domain.SendUnsubscribe{
			Address: "nobody@example.test", ListIDs: []string{"news"}, EventID: uuid.NewString(), At: at,
		})
		require.NoError(t, err)
		return keptAt()
	}
	first := refuse(time.Now().Add(-time.Hour))
	newer := refuse(time.Now().Add(-time.Minute))
	assert.NotEqual(t, first, newer, "a newer refusal replaces the one kept")
	assert.Equal(t, newer, refuse(time.Now().Add(-30*time.Minute)))
}

// Requirements: SEND-026, SEND-125.
func TestBrokenAutomationStillRecordsTheUnsubscribe(t *testing.T) {
	t.Run("on one list of two", func(t *testing.T) {
		b := newListsBench(t)
		id, _ := b.sentNewsletter("ada@example.test", "news")
		repair := b.breakAutomation("news")
		results := b.unsubscribe("ada@example.test", id, "news", "promo")
		require.Len(t, results, 1)
		assert.Equal(t, "promo", results[0].ID)
		assert.Equal(t, "news=active promo=unsubscribed", b.on("ada@example.test"))
		assert.Equal(t, "news=unsubscribed", b.kept("ada@example.test"))
		repair()
		assert.False(t, b.receives("ada@example.test", "news"))

		// Asked for on purpose, although the list shows it is subscribed.
		require.NoError(t, b.subscribes("ada@example.test", "news"))
		assert.True(t, b.receives("ada@example.test", "news"))
		b.requireConsistent()
	})
	t.Run("a contact that changed its address", func(t *testing.T) {
		b := newListsBench(t)
		id, _ := b.sentNewsletter("ada@example.test", "news")
		b.rename("ada@example.test", "ada@new.test")
		repair := b.breakAutomation("news")
		b.unsubscribe("ada@example.test", id, "news")
		repair()
		assert.Equal(t, "news=unsubscribed", b.kept("ada@example.test"))
		assert.Equal(t, "news=unsubscribed", b.kept("ada@new.test"))
		assert.False(t, b.receives("ada@new.test", "news"))
	})
	t.Run("whose old address belongs to someone who subscribed since", func(t *testing.T) {
		b := newListsBench(t)
		id, _ := b.sentNewsletter("ada@example.test", "news")
		b.rename("ada@example.test", "ada@new.test")
		b.addContact("ada@example.test", "Grace")
		require.NoError(t, b.subscribes("ada@example.test", "news"))
		repair := b.breakAutomation("news")
		_, err := b.repo.Unsubscribe(context.Background(), b.id, domain.SendUnsubscribe{
			Address: "ada@example.test", ListIDs: []string{"news"}, MessageID: id, At: time.Now().Add(-time.Minute),
		})
		require.NoError(t, err)
		repair()
		assert.Equal(t, "", b.kept("ada@example.test"))
		assert.True(t, b.receives("ada@example.test", "news"))
		assert.False(t, b.receives("ada@new.test", "news"))
	})
	t.Run("a contact who is not on the list", func(t *testing.T) {
		b := newListsBench(t)
		mustExec(t, b.db, `DELETE FROM contact_lists`)
		id, _ := b.sentNewsletter("ada@example.test", "news")
		repair := b.breakAutomation("news")
		b.unsubscribe("ada@example.test", id, "news")
		repair()
		assert.Equal(t, "", b.on("ada@example.test"))
		assert.False(t, b.receives("ada@example.test", "news"))
	})
}

// The page that follows an unsubscribe is the same with both engines.
func TestUnsubscribeLinkKeepsItsUndoToken(t *testing.T) {
	type answer struct {
		id, name string
		ended    []domain.ContactListStatus
	}
	answersOf := func(b *listsBench, lists *service.ListService) []answer {
		var answers []answer
		results, err := lists.UnsubscribeFromListsWithResults(context.Background(), linkOf("ada@example.test", "", "promo", "news", "optin", "left", "deleted"), false)
		require.NoError(b.t, err)
		for _, result := range results {
			ended, err := domain.VerifyResubscribeToken(newsletterSecret, b.id, "ada@example.test", result.ID, result.ResubscribeToken)
			require.NoError(b.t, err)
			one := answer{id: result.ID, name: result.Name}
			for _, row := range ended {
				assert.Equal(b.t, b.ada.ID, row.ContactID)
				assert.Equal(b.t, 1, queryInt(b.t, b.db, `SELECT count(*) FROM contact_lists WHERE list_id = $1 AND updated_at = $2`, result.ID, row.At))
				one.ended = append(one.ended, row.PreviousStatus)
			}
			answers = append(answers, one)
		}
		return answers
	}
	var both [2][]answer
	for i := range both {
		b := newListsBench(t)
		mustExec(t, b.db, `INSERT INTO lists (id, name, description, is_public) VALUES ('optin', 'Opt-in', '', true), ('left', 'Left', '', true)`)
		mustExec(t, b.db, `INSERT INTO contact_lists (contact_id, list_id, status) VALUES ($1, 'optin', 'pending'), ($1, 'left', 'unsubscribed')`, b.ada.ID)
		lists := b.lists
		if i == 0 {
			lists = b.newListService()
		}
		both[i] = answersOf(b, lists)
	}
	assert.Equal(t, both[0], both[1])
	assert.Equal(t, []answer{
		{"promo", "Promo", []domain.ContactListStatus{"active"}}, {"news", "News", []domain.ContactListStatus{"active"}}, {"optin", "Opt-in", []domain.ContactListStatus{"pending"}},
	}, both[1])
}

// Requirements: SEND-024, SEND-030.
func TestDoubleOptInConfirmationLiftsSoftBouncesAtOnce(t *testing.T) {
	newPending := func(t *testing.T) *listsBench {
		b := newListsBench(t)
		b.subscribe(b.ada, domain.ContactListStatusPending)
		b.suppress("ada@example.test", domain.SuppressionCauseSoftBounce)
		b.suppress("ada@example.test", domain.SuppressionCauseHardBounce)
		mustExec(t, b.db, `INSERT INTO address_states (address_hash) VALUES (contact_opt_out_hash('ada@example.test')) ON CONFLICT DO NOTHING`)
		mustExec(t, b.db, `INSERT INTO soft_bounces (address_hash, message_id, bounced_at) VALUES (contact_opt_out_hash('ada@example.test'), 'old', NOW())`)
		return b
	}
	state := func(b *listsBench) string {
		return queryString(b.t, b.db, `SELECT COALESCE(string_agg(cause || COALESCE('<' || lifted_origin, ''), ' ' ORDER BY cause), '') || ' ' || (SELECT count(*) FROM soft_bounces) FROM suppressions`)
	}
	t.Run("confirmed", func(t *testing.T) {
		b := newPending(t)
		require.NoError(t, b.subscribes("ada@example.test", "news"))
		assert.Equal(t, "news=active promo=active", b.on("ada@example.test"))
		assert.Equal(t, "hard_bounce soft_bounce<double_optin 0", state(b))
	})
	t.Run("the list cannot be written", func(t *testing.T) {
		b := newPending(t)
		repair := b.breakAutomation("news")
		require.Error(t, b.subscribes("ada@example.test", "news"))
		assert.Equal(t, "news=pending promo=active", b.on("ada@example.test"))
		assert.Equal(t, "hard_bounce soft_bounce 1", state(b))
		repair()
		require.NoError(t, b.subscribes("ada@example.test", "news"))
		assert.Equal(t, "hard_bounce soft_bounce<double_optin 0", state(b))
	})
	t.Run("another subscription", func(t *testing.T) {
		b := newPending(t)
		require.NoError(t, b.subscribes("ada@example.test", "promo"))
		assert.Equal(t, "hard_bounce soft_bounce 1", state(b))
	})
}

// Requirements: SEND-024, SEND-025, SEND-085.
func TestComplaintDuringAddressChangeFollowsTheContact(t *testing.T) {
	for kind, follows := range map[domain.SendReturnKind]bool{domain.SendReturnKindComplaint: true, domain.SendReturnKindHardBounce: false} {
		t.Run(string(kind)+" first", func(t *testing.T) {
			b := newListsBench(t)
			id, _ := b.sentNewsletter("ada@example.test", "news")
			// Lifted earlier, for whoever had the address.
			b.suppress("ada@new.test", domain.SuppressionCauseComplaint)
			b.lift("ada@new.test", domain.SuppressionCauseComplaint)
			written := newBarrier(t, "the end of the return")
			repository.SetSendingHooks(&repository.SendingHooks{BeforeReturnCommit: written.hook})
			applied := inBackground(t, "the return", func() { b.apply(returned(kind, id)) })
			written.wait()
			renamed := inBackground(t, "the change of address", func() { b.rename("ada@example.test", "ada@new.test") })
			b.waitForLockWaiters(1)
			written.open()
			applied()
			renamed()
			want := string(kind) + ":provider_webhook"
			assert.Equal(t, want, b.blocks("ada@example.test"))
			if !follows {
				want = ""
			}
			assert.Equal(t, want, b.blocks("ada@new.test"))
		})
		t.Run(string(kind)+" second", func(t *testing.T) {
			b := newListsBench(t)
			id, _ := b.sentNewsletter("ada@example.test", "news")
			found := newBarrier(t, "the locks of the return")
			repository.SetSendingHooks(&repository.SendingHooks{BeforeReturnLocks: found.hook})
			applied := inBackground(t, "the return", func() { b.apply(returned(kind, id)) })
			found.wait()
			release := b.holdLock(`UPDATE contacts SET email = 'ada@new.test' WHERE email = 'ada@example.test'`)
			found.open()
			b.waitForLockWaiters(1)
			release()
			applied()
			assert.Equal(t, string(kind)+":provider_webhook", b.blocks("ada@example.test"))
			assert.Equal(t, "", b.blocks("ada@new.test"), "what comes after the change stays at the address")
		})
	}
}

func TestAddressErasureForgetsItsBlocks(t *testing.T) {
	for name, forget := range map[string]bool{"forgotten": true, "kept": false} {
		t.Run(name, func(t *testing.T) {
			b := newListsBench(t)
			for _, address := range []string{"ada@example.test", "grace@example.test"} {
				b.suppress(address, domain.SuppressionCauseComplaint)
				mustExec(t, b.db, `INSERT INTO address_states (address_hash) VALUES (contact_opt_out_hash($1)) ON CONFLICT DO NOTHING`, address)
				mustExec(t, b.db, `INSERT INTO soft_bounces (address_hash, message_id, bounced_at) VALUES (contact_opt_out_hash($1), 'old', NOW())`, address)
			}
			erasure := repository.NewContactErasureRepository(b.workspaces, repository.WithSendingSchema())
			request, err := erasure.OpenRequest(context.Background(), b.id, b.ada.ID, "ada@example.test")
			require.NoError(t, err)
			_, deleted, err := erasure.DeleteContact(context.Background(), b.id, *request, forget, domain.OptOutHashSourceDelete)
			require.NoError(t, err)
			require.True(t, deleted)
			known := func(address string) string {
				return queryString(t, b.db, `SELECT (SELECT count(*) FROM address_states WHERE address_hash = h) || ' ' || (SELECT count(*) FROM suppressions WHERE address_hash = h)
					|| ' ' || (SELECT count(*) FROM soft_bounces WHERE address_hash = h) FROM contact_opt_out_hash($1) h`, address)
			}
			if forget {
				assert.Equal(t, "0 0 0", known("ada@example.test"))
			} else {
				assert.Equal(t, "1 1 0", known("ada@example.test"), "what stops the address is kept, its soft bounces are not")
			}
			assert.Equal(t, "1 1 1", known("grace@example.test"))

			require.NoError(t, erasure.ForgetOptOutHashes(context.Background(), b.id, "grace@example.test"))
			assert.Equal(t, "0 0 0", known("grace@example.test"), "an address without a contact")
		})
	}
}

// Until the engine is switched on, no workspace has its tables: what already exists must not read
// them.
func TestExistingPathsWorkWithoutTheSendingSchema(t *testing.T) {
	b := newListsBench(t)
	plain := newWorkspaceDatabase(t)
	pool := openDatabase(t, testDatabaseConfig(), queryString(t, plain, `SELECT current_database()`))
	b.workspaces.mu.Lock()
	b.workspaces.pools[b.id] = pool
	b.workspaces.mu.Unlock()
	b.db = plain
	require.Empty(t, existingTables(t, plain, sendingWorkspaceTables))
	mustExec(t, plain, `INSERT INTO lists (id, name, description, is_public) VALUES ('news', 'News', '', true), ('promo', 'Promo', '', true)`)
	b.ada = b.addContact("ada@example.test", "Ada")
	b.subscribe(b.ada, domain.ContactListStatusActive)
	b.lists = b.newListService()

	results := b.unsubscribe("ada@example.test", "", "news")
	require.Len(t, results, 1)
	require.NoError(t, b.undo("ada@example.test", results[0]))
	b.unsubscribe("ada@example.test", "", "news")
	b.rename("ada@example.test", "ada@new.test")
	assert.Equal(t, "news=unsubscribed", b.kept("ada@example.test"))
	require.NoError(t, b.subscribes("ada@new.test", "news"))
	assert.Equal(t, "news=active", b.on("ada@new.test"))
	b.unsubscribe("ada@new.test", "", "news")

	// The events of the providers, while nothing gives them to the engine.
	mustExec(t, plain, `INSERT INTO message_history (id, contact_email, contact_id, list_id, template_id, template_version, channel, message_data, sent_at, created_at, updated_at)
		VALUES ('old', 'ada@new.test', $1, 'promo', 'tpl', 1, 'email', '{}', NOW(), NOW(), NOW())`, b.ada.ID)
	mustExec(t, plain, `INSERT INTO contact_lists (contact_id, list_id, status) VALUES ($1, 'promo', 'active')`, b.ada.ID)
	b.receivesFrom(domain.EmailProviderKindSendGrid, "")
	assert.Equal(t, http.StatusOK, b.webhooks(0)(sendGridDelivery(sendGridEvent("ada@new.test", "old", nil))))
	assert.Equal(t, "news=bounced promo=bounced", b.on("ada@new.test"))
	assert.Equal(t, 1, queryInt(t, plain, `SELECT count(*) FROM inbound_webhook_events WHERE message_id = 'old'`))
	assert.Equal(t, 1, queryInt(t, plain, `SELECT count(*) FROM message_history WHERE id = 'old' AND bounced_at IS NOT NULL`))

	erasure := repository.NewContactErasureRepository(b.workspaces)
	_, err := erasure.PurgeOptOutHashes(context.Background(), b.id, time.Now().AddDate(-3, 0, 0))
	require.NoError(t, err)
	request, err := erasure.OpenRequest(context.Background(), b.id, b.ada.ID, "ada@new.test")
	require.NoError(t, err)
	_, deleted, err := erasure.DeleteContact(context.Background(), b.id, *request, true, domain.OptOutHashSourceDelete)
	require.NoError(t, err)
	assert.True(t, deleted)
	assert.Equal(t, "", b.kept("ada@new.test"))
	require.NoError(t, erasure.ForgetOptOutHashes(context.Background(), b.id, "ada@example.test"))
	b.addContact("ada@example.test", "Grace")
	assert.Equal(t, "", b.on("ada@example.test"))
}

// The workspace decides who is on a private list, even while a contact follows a link of theirs.
//
// Requirements: SEND-194.
func TestLeavingAPrivateListDuringALinkIsKept(t *testing.T) {
	for name, tt := range map[string]struct{ leaves, want string }{
		"removed":      {`UPDATE contact_lists SET deleted_at = clock_timestamp() WHERE contact_id = $1 AND list_id = 'promo'`, "news=active promo=active-"},
		"unsubscribed": {`UPDATE contact_lists SET status = 'unsubscribed', updated_at = clock_timestamp() WHERE contact_id = $1 AND list_id = 'promo'`, "news=active promo=unsubscribed"},
	} {
		t.Run(name, func(t *testing.T) {
			b := newListsBench(t)
			require.NoError(t, b.subscribes("ada@example.test", "promo"), "a member can follow it")
			left := b.holdLock(tt.leaves, b.ada.ID)
			var err error
			link := inBackground(t, "the link", func() { err = b.subscribes("ada@example.test", "promo") })
			b.waitForLockWaiters(1)
			left()
			link()
			assert.ErrorContains(t, err, "not public")
			assert.Equal(t, tt.want, b.on("ada@example.test"))
		})
	}
}

// A list of the previous engine can still say that a contact bounced. Only an unsubscribe closes it, and what
// stops the address is kept elsewhere.
//
// Requirements: SEND-023, SEND-029, SEND-081, SEND-084.
func TestUnsubscribeStaysOverAnOldBounce(t *testing.T) {
	refuse := func(b *listsBench, address, status, ago string) {
		mustExec(b.t, b.db, `INSERT INTO contact_opt_out_hashes (email_hash, list_id, status, opted_out_at, recorded_at, source)
			VALUES (contact_opt_out_hash($1), 'news', $2, NOW() - $3::interval, NOW(), 'migration')`, address, status, ago)
	}
	bounce := func(b *listsBench) {
		mustExec(b.t, b.db, `UPDATE contact_lists SET status = 'bounced' WHERE contact_id = $1 AND list_id = 'news'`, b.ada.ID)
	}
	t.Run("the contact takes an address that unsubscribed", func(t *testing.T) {
		b := newListsBench(t)
		bounce(b)
		refuse(b, "ada@new.test", "unsubscribed", "1 year")
		b.rename("ada@example.test", "ada@new.test")
		assert.Equal(t, "news=unsubscribed promo=active", b.on("ada@new.test"))
		assert.Empty(t, b.kept("ada@example.test"), "its bounce does not close the list to whoever takes the address left")
		assert.False(t, b.receives("ada@new.test", "news"))
	})
	t.Run("the refusal is kept beside a list that says it bounced", func(t *testing.T) {
		b := newListsBench(t)
		bounce(b)
		refuse(b, "ada@example.test", "unsubscribed", "1 year")
		assert.False(t, b.receives("ada@example.test", "news"))
		b.rename("ada@example.test", "ada@new.test")
		assert.Equal(t, "news=unsubscribed", b.kept("ada@new.test"))
		assert.False(t, b.receives("ada@new.test", "news"))
	})
	t.Run("the address left has a newer bounce", func(t *testing.T) {
		b := newListsBench(t)
		refuse(b, "ada@example.test", "bounced", "0 seconds")
		mustExec(t, b.db, `UPDATE contact_lists SET status = 'unsubscribed', updated_at = NOW() - INTERVAL '1 year' WHERE contact_id = $1 AND list_id = 'news'`, b.ada.ID)
		b.rename("ada@example.test", "ada@new.test")
		assert.Equal(t, "news=unsubscribed", b.kept("ada@example.test"))
	})
	t.Run("an unsubscribe link of an address with a newer bounce", func(t *testing.T) {
		b := newListsBench(t)
		refuse(b, "grace@example.test", "bounced", "-1 day")
		b.unsubscribe("grace@example.test", "", "news")
		assert.Equal(t, "news=unsubscribed", b.kept("grace@example.test"))
	})
	t.Run("a contact is created at an address that bounced", func(t *testing.T) {
		b := newListsBench(t)
		refuse(b, "grace@example.test", "bounced", "1 year")
		refuse(b, "alan@example.test", "complained", "1 year")
		b.addContact("grace@example.test", "Grace")
		b.addContact("alan@example.test", "Alan")
		assert.Empty(t, b.on("grace@example.test"), "nobody is put on a list by a bounce")
		assert.Empty(t, b.on("alan@example.test"))
	})
	for name, erase := range map[string]func(*listsBench){
		"deleted": func(b *listsBench) { b.eraseContact(b.ada.ID) },
		"expired": func(b *listsBench) { b.expireContacts(b.ada.ID) },
	} {
		t.Run("the contact is "+name, func(t *testing.T) {
			b := newListsBench(t)
			bounce(b)
			refuse(b, "ada@example.test", "unsubscribed", "1 year")
			mustExec(t, b.db, `UPDATE contact_lists SET status = 'unsubscribed' WHERE contact_id = $1 AND list_id = 'promo'`, b.ada.ID)
			erase(b)
			require.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM contacts WHERE id = $1`, b.ada.ID))
			assert.Equal(t, "news=unsubscribed promo=unsubscribed", b.kept("ada@example.test"))
		})
	}
	t.Run("the contact comes back", func(t *testing.T) {
		b := newListsBench(t)
		bounce(b)
		refuse(b, "ada@example.test", "unsubscribed", "1 year")
		require.False(t, b.receives("ada@example.test", "news"))
		done, err := b.repo.Subscribe(context.Background(), b.id, domain.SendSubscribe{Contact: "ada@example.test", ListID: "news"})
		require.NoError(t, err)
		assert.True(t, done.RefusalLifted)
		assert.Equal(t, "news=active promo=active", b.on("ada@example.test"))
		assert.True(t, b.receives("ada@example.test", "news"))
	})
	t.Run("the address is open again", func(t *testing.T) {
		b := newListsBench(t)
		bounce(b)
		b.suppress("ada@example.test", domain.SuppressionCauseSoftBounce)
		_, status := b.sentNewsletter("ada@example.test", "news")
		assert.Equal(t, "skipped:soft_bounce_block", status)
		require.True(t, b.lift("ada@example.test", domain.SuppressionCauseSoftBounce))
		assert.True(t, b.receives("ada@example.test", "news"))
	})
}
