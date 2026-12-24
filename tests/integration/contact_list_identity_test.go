//go:build integration
// +build integration

package integration

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

// listRow is a row of contact_lists as the database holds it.
type listRow struct {
	Status  string
	Removed bool
}

// listRows reads the rows of a contact, by list.
func (f *contactIdentityFixture) listRows(contactID string) map[string]listRow {
	f.t.Helper()
	rows, err := f.db.Query(`SELECT list_id, status, deleted_at IS NOT NULL FROM contact_lists WHERE contact_id = $1::uuid`, contactID)
	require.NoError(f.t, err)
	defer func() { _ = rows.Close() }()
	got := map[string]listRow{}
	for rows.Next() {
		var listID string
		var row listRow
		require.NoError(f.t, rows.Scan(&listID, &row.Status, &row.Removed))
		got[listID] = row
	}
	require.NoError(f.t, rows.Err())
	return got
}

// optOutHashes reads the opt-outs kept for an address, by list.
func (f *contactIdentityFixture) optOutHashes(email string) map[string]string {
	f.t.Helper()
	rows, err := f.db.Query(`SELECT list_id, status || CASE WHEN removed THEN ' removed' ELSE '' END || ' ' || source
		FROM contact_opt_out_hashes WHERE email_hash = contact_opt_out_hash($1)`, email)
	require.NoError(f.t, err)
	defer func() { _ = rows.Close() }()
	got := map[string]string{}
	for rows.Next() {
		var listID, kept string
		require.NoError(f.t, rows.Scan(&listID, &kept))
		got[listID] = kept
	}
	require.NoError(f.t, rows.Err())
	return got
}

func (f *contactIdentityFixture) list() string {
	f.t.Helper()
	list, err := f.factory.CreateList(f.workspace.ID)
	require.NoError(f.t, err)
	return list.ID
}

// setRow writes a row of contact_lists as an earlier write left it.
func (f *contactIdentityFixture) setRow(contactID, listID, status string, removed bool, updatedAt time.Time) {
	f.t.Helper()
	_, err := f.db.Exec(`
		INSERT INTO contact_lists (contact_id, list_id, status, created_at, updated_at, deleted_at)
		VALUES ($1::uuid, $2, $3, $4, $4, CASE WHEN $5 THEN $4::timestamptz END)
		ON CONFLICT (contact_id, list_id) DO UPDATE
		SET status = EXCLUDED.status, updated_at = EXCLUDED.updated_at, deleted_at = EXCLUDED.deleted_at`,
		contactID, listID, status, updatedAt, removed)
	require.NoError(f.t, err)
}

// rename gives the contact another email, as contacts.upsert by id does.
func (f *contactIdentityFixture) rename(contactID, email string) {
	f.t.Helper()
	answer := f.upsert(fmt.Sprintf(`{"id": %q, "email": %q}`, contactID, email))
	require.Equalf(f.t, http.StatusOK, answer.Status, "%s", answer.Raw)
	require.Equal(f.t, contactID, answer.ContactID)
}

// The rows of contact_lists belong to a contact: every method of the repository reaches
// them by the contact's id, or by the email the contact holds when it is called.
func TestContactListRowsFollowTheContactNotTheAddress(t *testing.T) {
	f := newContactIdentityFixture(t)
	ctx := context.Background()
	repo := f.factory.ContactListRepository()
	ws := f.workspace.ID

	first, second := f.email("first"), f.email("second")
	id := f.created(fmt.Sprintf(`{"email": %q}`, first))
	listA, listB, listC := f.list(), f.list(), f.list()

	t.Run("a row is written for the contact its email or its id designates", func(t *testing.T) {
		byEmail := &domain.ContactList{Email: first, ListID: listA, Status: domain.ContactListStatusActive}
		require.NoError(t, repo.AddContactToList(ctx, ws, byEmail))
		assert.Equal(t, id, byEmail.ContactID)

		byID := &domain.ContactList{ContactID: id, ListID: listB, Status: domain.ContactListStatusPending}
		require.NoError(t, repo.AddContactToList(ctx, ws, byID))
		assert.Equal(t, first, byID.Email, "the email of the row is the one its contact holds")

		assert.Equal(t, map[string]listRow{listA: {Status: "active"}, listB: {Status: "pending"}}, f.listRows(id))
	})

	t.Run("nobody designated: nothing is written", func(t *testing.T) {
		err := repo.AddContactToList(ctx, ws, &domain.ContactList{Email: f.email("nobody"), ListID: listA, Status: domain.ContactListStatusActive})
		require.ErrorIs(t, err, domain.ErrContactNotFound)
		err = repo.AddContactToList(ctx, ws, &domain.ContactList{ContactID: uuid.New().String(), ListID: listA, Status: domain.ContactListStatusActive})
		require.ErrorIs(t, err, domain.ErrContactNotFound)
		_, err = repo.ResubscribeContactToList(ctx, ws, &domain.ContactList{Email: f.email("nobody"), ListID: listA, Status: domain.ContactListStatusActive}, false)
		require.ErrorIs(t, err, domain.ErrContactNotFound)

		var rows int
		require.NoError(t, f.db.QueryRow(`SELECT count(*) FROM contact_lists`).Scan(&rows))
		assert.Equal(t, 2, rows)
	})

	t.Run("the contact keeps its rows under another email", func(t *testing.T) {
		f.rename(id, second)

		for _, ref := range []string{second, id} {
			got, err := repo.GetContactListByIDs(ctx, ws, ref, listA)
			require.NoError(t, err, ref)
			assert.Equal(t, id, got.ContactID)
			assert.Equal(t, second, got.Email)
			assert.Equal(t, domain.ContactListStatusActive, got.Status)

			lists, err := repo.GetListsByEmail(ctx, ws, ref)
			require.NoError(t, err)
			assert.Len(t, lists, 2, ref)
		}

		// The email it left designates nobody.
		_, err := repo.GetContactListByIDs(ctx, ws, first, listA)
		var notFound *domain.ErrContactListNotFound
		require.ErrorAs(t, err, &notFound)
		_, err = repo.GetContactListIncludingRemoved(ctx, ws, first, listA)
		require.ErrorAs(t, err, &notFound)
		lists, err := repo.GetListsByEmail(ctx, ws, first)
		require.NoError(t, err)
		assert.Empty(t, lists)
		require.ErrorAs(t, repo.UpdateContactListStatus(ctx, ws, first, listA, domain.ContactListStatusUnsubscribed), &notFound)
		require.ErrorAs(t, repo.RemoveContactFromList(ctx, ws, first, listA), &notFound)
		marked, err := repo.MarkContactListUnsubscribed(ctx, ws, first, listA, time.Time{})
		require.NoError(t, err)
		assert.False(t, marked)
		assert.Equal(t, map[string]listRow{listA: {Status: "active"}, listB: {Status: "pending"}}, f.listRows(id))

		members, err := repo.GetContactsByListID(ctx, ws, listA)
		require.NoError(t, err)
		require.Len(t, members, 1)
		assert.Equal(t, second, members[0].Email)
		assert.Equal(t, id, members[0].ContactID)
	})

	t.Run("another contact that takes the address has its own rows", func(t *testing.T) {
		newcomer := f.created(fmt.Sprintf(`{"email": %q}`, first))

		require.NoError(t, repo.AddContactToList(ctx, ws, &domain.ContactList{Email: first, ListID: listA, Status: domain.ContactListStatusActive}))
		require.NoError(t, repo.UpdateContactListStatus(ctx, ws, first, listA, domain.ContactListStatusUnsubscribed))
		assert.Equal(t, map[string]listRow{listA: {Status: "unsubscribed"}}, f.listRows(newcomer))
		assert.Equal(t, "active", f.listRows(id)[listA].Status, "the contact that left the address is untouched")

		// By id, the write reaches the contact whatever its address.
		require.NoError(t, repo.UpdateContactListStatus(ctx, ws, id, listB, domain.ContactListStatusActive))
		marked, err := repo.MarkContactListUnsubscribed(ctx, ws, id, listB, time.Time{})
		require.NoError(t, err)
		assert.True(t, marked)
		written, err := repo.ResubscribeContactToList(ctx, ws, &domain.ContactList{ContactID: id, ListID: listB, Status: domain.ContactListStatusActive}, false)
		require.NoError(t, err)
		assert.True(t, written)
		require.NoError(t, repo.RemoveContactFromList(ctx, ws, id, listB))
		assert.Equal(t, listRow{Status: "active", Removed: true}, f.listRows(id)[listB])

		removed, err := repo.GetContactListIncludingRemoved(ctx, ws, second, listB)
		require.NoError(t, err)
		require.NotNil(t, removed.DeletedAt)
		_, err = repo.GetContactListByIDs(ctx, ws, id, listB)
		var notFound *domain.ErrContactListNotFound
		require.ErrorAs(t, err, &notFound, "a removed row is not a membership")

		// The statement-level guards read the row of the contact designated.
		var optedOut *domain.ErrContactListOptedOut
		require.ErrorAs(t, repo.UpdateContactListStatus(ctx, ws, first, listA, domain.ContactListStatusActive), &optedOut)
	})

	t.Run("the bulk add writes the contacts that exist, and keeps an opt-out", func(t *testing.T) {
		newcomer, ok := f.byEmail(first)
		require.True(t, ok)
		ghost := uuid.New().String()

		require.NoError(t, repo.BulkAddContactsToLists(ctx, ws, []string{id, newcomer.ID, ghost}, []string{listA, listC}, domain.ContactListStatusActive))

		assert.Equal(t, map[string]listRow{
			listA: {Status: "active"}, listB: {Status: "active", Removed: true}, listC: {Status: "active"},
		}, f.listRows(id))
		assert.Equal(t, map[string]listRow{listA: {Status: "unsubscribed"}, listC: {Status: "active"}}, f.listRows(newcomer.ID))
		assert.Empty(t, f.listRows(ghost), "an id nobody has gets no row")
	})

	t.Run("deleting the rows of a contact leaves those of the others", func(t *testing.T) {
		newcomer, _ := f.byEmail(first)
		require.NoError(t, repo.DeleteForEmail(ctx, ws, second))
		assert.Empty(t, f.listRows(id))
		assert.Len(t, f.listRows(newcomer.ID), 2)
		require.NoError(t, repo.DeleteForEmail(ctx, ws, newcomer.ID))
		assert.Empty(t, f.listRows(newcomer.ID))
	})
}

// A contact that takes another email keeps every status it has, bounced included. Its
// opt-outs are also kept for the address it leaves, as those of a deleted contact are, so a
// contact created there later finds them; and the opt-outs waiting at the address it takes
// are put on it.
func TestEmailChangeKeepsOptOutsOnTheContactAndAtTheAddressItLeaves(t *testing.T) {
	f := newContactIdentityFixture(t)
	hour := time.Hour
	now := time.Now().UTC()

	t.Run("statuses follow the contact, and opt-outs stay at the address left", func(t *testing.T) {
		left, taken := f.email("left"), f.email("taken")
		id := f.created(fmt.Sprintf(`{"email": %q}`, left))
		active, pending, unsubscribed, bounced, complained, removedBounce := f.list(), f.list(), f.list(), f.list(), f.list(), f.list()
		f.setRow(id, active, "active", false, now.Add(-hour))
		f.setRow(id, pending, "pending", false, now.Add(-hour))
		f.setRow(id, unsubscribed, "unsubscribed", false, now.Add(-hour))
		f.setRow(id, bounced, "bounced", false, now.Add(-hour))
		f.setRow(id, complained, "complained", false, now.Add(-hour))
		f.setRow(id, removedBounce, "bounced", true, now.Add(-hour))
		before := f.listRows(id)

		f.rename(id, taken)

		assert.Equal(t, before, f.listRows(id), "no status changes, a bounce included")
		assert.Equal(t, map[string]string{
			unsubscribed:  "unsubscribed rename",
			bounced:       "bounced rename",
			complained:    "complained rename",
			removedBounce: "bounced removed rename",
		}, f.optOutHashes(left))
		assert.Empty(t, f.optOutHashes(taken))

		// A contact created at the address left finds those opt-outs, and the hashes go.
		newcomer := f.created(fmt.Sprintf(`{"email": %q}`, left))
		assert.Equal(t, map[string]listRow{
			unsubscribed:  {Status: "unsubscribed"},
			bounced:       {Status: "bounced"},
			complained:    {Status: "complained"},
			removedBounce: {Status: "bounced", Removed: true},
		}, f.listRows(newcomer))
		assert.Empty(t, f.optOutHashes(left))
		assert.Equal(t, before, f.listRows(id))
	})

	t.Run("a change of case is the same mailbox: nothing is kept apart", func(t *testing.T) {
		email := f.email("case")
		id := f.created(fmt.Sprintf(`{"email": %q}`, email))
		list := f.list()
		f.setRow(id, list, "unsubscribed", false, now.Add(-hour))

		// The API lowers the case of an email, so the change is made as a direct write would.
		_, err := f.db.Exec(`UPDATE contacts SET email = upper(email) WHERE id = $1::uuid`, id)
		require.NoError(t, err)

		assert.Empty(t, f.optOutHashes(email))
		assert.Equal(t, map[string]listRow{list: {Status: "unsubscribed"}}, f.listRows(id))
		_, err = f.db.Exec(`UPDATE contacts SET email = lower(email) WHERE id = $1::uuid`, id)
		require.NoError(t, err)
	})

	t.Run("the opt-outs waiting at the address taken are put on the contact", func(t *testing.T) {
		// A contact leaves opt-outs at an address by being deleted in SQL terms: its rows
		// become hashes when it changes address, which is what the first subtest showed.
		waiting, away := f.email("waiting"), f.email("away")
		previous := f.created(fmt.Sprintf(`{"email": %q}`, waiting))
		noRow, activeOld, activeRecent, pendingOld, unsubscribedRow, bouncedRow, complainedRow, removedRow := f.list(), f.list(), f.list(), f.list(), f.list(), f.list(), f.list(), f.list()
		complaintOnActive, bounceOnUnsubscribed, bounceOnComplained, unsubscribeOnBounced := f.list(), f.list(), f.list(), f.list()

		optOutAt := now.Add(-2 * hour)
		for listID, status := range map[string]string{
			noRow: "unsubscribed", activeOld: "unsubscribed", activeRecent: "unsubscribed", pendingOld: "unsubscribed",
			unsubscribedRow: "unsubscribed", bouncedRow: "bounced", complainedRow: "complained", removedRow: "unsubscribed",
			complaintOnActive: "complained", bounceOnUnsubscribed: "bounced", bounceOnComplained: "bounced", unsubscribeOnBounced: "unsubscribed",
		} {
			f.setRow(previous, listID, status, false, optOutAt)
		}
		f.rename(previous, away)
		require.Len(t, f.optOutHashes(waiting), 12)

		// The contact that will take the address, with rows of its own.
		id := f.created(fmt.Sprintf(`{"email": %q}`, f.email("arriving")))
		f.setRow(id, activeOld, "active", false, now.Add(-3*hour))   // written before the opt-out
		f.setRow(id, activeRecent, "active", false, now.Add(-hour))  // written after it
		f.setRow(id, pendingOld, "pending", false, now.Add(-3*hour)) // written before the opt-out
		f.setRow(id, unsubscribedRow, "unsubscribed", false, now.Add(-3*hour))
		f.setRow(id, bouncedRow, "bounced", false, now.Add(-3*hour))
		f.setRow(id, complainedRow, "complained", false, now.Add(-3*hour))
		f.setRow(id, removedRow, "active", true, now.Add(-3*hour))
		f.setRow(id, complaintOnActive, "active", false, now.Add(-hour))
		f.setRow(id, bounceOnUnsubscribed, "unsubscribed", false, now.Add(-hour))
		f.setRow(id, bounceOnComplained, "complained", false, now.Add(-hour))
		f.setRow(id, unsubscribeOnBounced, "bounced", false, now.Add(-3*hour))

		var unchangedBefore time.Time
		require.NoError(t, f.db.QueryRow(`SELECT updated_at FROM contact_lists WHERE contact_id = $1::uuid AND list_id = $2`, id, unsubscribedRow).Scan(&unchangedBefore))

		f.rename(id, waiting)

		assert.Equal(t, map[string]listRow{
			noRow:                {Status: "unsubscribed"},                // no row: the opt-out applies
			activeOld:            {Status: "unsubscribed"},                // an unsubscribe later than the row
			activeRecent:         {Status: "unsubscribed"},                // even on a row written since
			pendingOld:           {Status: "unsubscribed"},                //
			unsubscribedRow:      {Status: "unsubscribed"},                // already there
			bouncedRow:           {Status: "bounced"},                     //
			complainedRow:        {Status: "complained"},                  //
			removedRow:           {Status: "unsubscribed", Removed: true}, // a removed row stays removed
			complaintOnActive:    {Status: "complained"},                  // a complaint always applies
			bounceOnUnsubscribed: {Status: "bounced"},                     // a bounce always applies
			bounceOnComplained:   {Status: "complained"},                  // and never moves a row down
			unsubscribeOnBounced: {Status: "bounced"},                     //
		}, f.listRows(id))
		assert.Empty(t, f.optOutHashes(waiting), "the opt-outs of the address are on its holder now")

		var unchangedAfter time.Time
		require.NoError(t, f.db.QueryRow(`SELECT updated_at FROM contact_lists WHERE contact_id = $1::uuid AND list_id = $2`, id, unsubscribedRow).Scan(&unchangedAfter))
		assert.True(t, unchangedBefore.Equal(unchangedAfter), "a row the opt-out does not change is not written again")
	})

	t.Run("another person's unsubscribe stays on the address, even after an import of its new holder", func(t *testing.T) {
		shared := f.email("shared")
		list := f.list()
		leaver := f.created(fmt.Sprintf(`{"email": %q}`, shared))
		f.setRow(leaver, list, "unsubscribed", false, now.Add(-2*hour))
		f.rename(leaver, f.email("leaver"))

		holderEmail := f.email("holder")
		holder := f.created(fmt.Sprintf(`{"email": %q}`, holderEmail))
		f.setRow(holder, list, "active", false, now.Add(-3*hour)) // subscribed before the unsubscribe
		status, raw := f.postStatus("/api/contacts.import", map[string]interface{}{
			"contacts": []map[string]interface{}{{"email": holderEmail}}, "subscribe_to_lists": []string{list},
		})
		require.Equalf(t, http.StatusOK, status, "%s", raw)
		var rewritten bool
		require.NoError(t, f.db.QueryRow(`SELECT updated_at > $3 FROM contact_lists WHERE contact_id = $1::uuid AND list_id = $2 AND status = 'active'`,
			holder, list, now.Add(-2*hour)).Scan(&rewritten))
		require.True(t, rewritten, "the import wrote the row again, later than the unsubscribe")

		f.rename(holder, shared)

		assert.Equal(t, map[string]listRow{list: {Status: "unsubscribed"}}, f.listRows(holder))
		assert.Empty(t, f.optOutHashes(shared), "the opt-out is on the holder of the address now")
	})

	t.Run("a contact that comes back to an address they had unsubscribed has to subscribe again", func(t *testing.T) {
		home, elsewhere := f.email("home"), f.email("elsewhere")
		id := f.created(fmt.Sprintf(`{"email": %q}`, home))
		list := f.list()
		f.setRow(id, list, "unsubscribed", false, now.Add(-2*hour))

		f.rename(id, elsewhere)
		require.Equal(t, map[string]string{list: "unsubscribed rename"}, f.optOutHashes(home))
		f.setRow(id, list, "active", false, now.Add(-hour)) // resubscribed while away
		f.rename(id, home)

		assert.Equal(t, map[string]listRow{list: {Status: "unsubscribed"}}, f.listRows(id))
		assert.Empty(t, f.optOutHashes(home))

		status, raw := f.postStatus("/api/lists.subscribe", map[string]interface{}{
			"contact": map[string]interface{}{"id": id}, "list_ids": []string{list}, "resubscribe": true,
		})
		require.Equalf(t, http.StatusOK, status, "%s", raw)
		assert.Equal(t, map[string]listRow{list: {Status: "active"}}, f.listRows(id))
	})

	t.Run("unsubscribed, then bounced, then another email: still bounced", func(t *testing.T) {
		id := f.created(fmt.Sprintf(`{"email": %q}`, f.email("twice")))
		list := f.list()
		f.setRow(id, list, "unsubscribed", false, now.Add(-2*hour))
		f.setRow(id, list, "bounced", false, now.Add(-hour))
		f.rename(id, f.email("twice-moved"))
		assert.Equal(t, map[string]listRow{list: {Status: "bounced"}}, f.listRows(id))
	})
}

// sentMessage notes a message sent to a contact at an address for a list, as a send does.
func (f *contactIdentityFixture) sentMessage(contactID, email, listID string) string {
	f.t.Helper()
	id := uuid.New().String()
	_, err := f.db.Exec(`
		INSERT INTO message_history (id, contact_id, contact_email, list_id, template_id, template_version, channel, message_data, sent_at)
		VALUES ($1, $2::uuid, $3, $4, 'tmpl', 1, 'email', '{}', NOW())`, id, contactID, email, listID)
	require.NoError(f.t, err)
	return id
}

// unsubscribedList is a list the unsubscribe page is told it ended.
type unsubscribedList struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Token string `json:"resubscribe_token"`
}

// publicPost posts a JSON body to a route of the notification center.
func (f *contactIdentityFixture) publicPost(path string, body map[string]interface{}) (int, []byte) {
	f.t.Helper()
	payload, err := json.Marshal(body)
	require.NoError(f.t, err)
	resp, err := http.Post(f.serverURL+path, "application/json", bytes.NewReader(payload))
	require.NoError(f.t, err)
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	require.NoError(f.t, err)
	return resp.StatusCode, raw
}

// unsubscribeByLink follows the unsubscribe link of a message sent to email.
func (f *contactIdentityFixture) unsubscribeByLink(email, listID, messageID string) []unsubscribedList {
	f.t.Helper()
	status, raw := f.publicPost("/unsubscribe", map[string]interface{}{
		"wid": f.workspace.ID, "email": email, "lids": []string{listID}, "mid": messageID,
		"email_hmac": domain.ComputeEmailHMAC(email, f.workspace.Settings.SecretKey),
	})
	require.Equalf(f.t, http.StatusOK, status, "%s", raw)
	var answer struct {
		Lists []unsubscribedList `json:"unsubscribed_lists"`
	}
	require.NoError(f.t, json.Unmarshal(raw, &answer), string(raw))
	return answer.Lists
}

// undo follows the "resubscribe" button of the unsubscribe page.
func (f *contactIdentityFixture) undo(email, listID, token string) int {
	f.t.Helper()
	status, _ := f.undoAnswer(email, listID, token)
	return status
}

// undoAnswer is undo, with what the page is answered.
func (f *contactIdentityFixture) undoAnswer(email, listID, token string) (int, string) {
	f.t.Helper()
	status, raw := f.publicPost("/resubscribe", map[string]interface{}{
		"wid": f.workspace.ID, "email": email, "lid": listID, "token": token,
		"email_hmac": domain.ComputeEmailHMAC(email, f.workspace.Settings.SecretKey),
	})
	return status, string(raw)
}

// shownPreferences is what the notification center is given for a signed link.
type shownPreferences struct {
	Status  int
	Raw     string
	Contact *struct {
		Email string `json:"email"`
	} `json:"contact"`
	MessageRecipient *domain.MessageRecipientList `json:"message_recipient"`
}

// preferences opens the notification center with the link of a message sent to email.
func (f *contactIdentityFixture) preferences(email, messageID string) shownPreferences {
	f.t.Helper()
	query := url.Values{
		"workspace_id": {f.workspace.ID}, "email": {email},
		"email_hmac": {domain.ComputeEmailHMAC(email, f.workspace.Settings.SecretKey)},
	}
	if messageID != "" {
		query.Set("mid", messageID)
	}
	resp, err := http.Get(f.serverURL + "/preferences?" + query.Encode())
	require.NoError(f.t, err)
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	require.NoError(f.t, err)
	shown := shownPreferences{Status: resp.StatusCode, Raw: string(raw)}
	require.NoError(f.t, json.Unmarshal(raw, &shown), string(raw))
	return shown
}

// An unsubscribe link carries the address its message was sent to. After the contact
// changed its email, the link still ends the subscription of that contact to the list of
// the message, and the subscription of whoever holds the address now.
func TestUnsubscribeByOldLinkAfterEmailChangeReachesContact(t *testing.T) {
	f := newContactIdentityFixture(t)
	hour := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)

	t.Run("nobody holds the address: the contact the message was sent to is unsubscribed", func(t *testing.T) {
		old, current := f.email("left"), f.email("kept")
		id := f.created(fmt.Sprintf(`{"email": %q}`, old))
		list, other := f.list(), f.list()
		f.setRow(id, list, "active", false, hour)
		f.setRow(id, other, "active", false, hour)
		message := f.sentMessage(id, old, list)
		f.rename(id, current)

		assert.Equal(t, http.StatusNotFound, f.preferences(old, "").Status, "nobody holds the address")
		shown := f.preferences(old, message)
		require.Equalf(t, http.StatusOK, shown.Status, "%s", shown.Raw)
		assert.Nil(t, shown.Contact)
		assert.Equal(t, &domain.MessageRecipientList{ListID: list, CanUnsubscribe: true}, shown.MessageRecipient)
		assert.NotContains(t, shown.Raw, current, "the page is not told where the contact went")

		ended := f.unsubscribeByLink(old, list, message)

		require.Len(t, ended, 1)
		assert.Equal(t, list, ended[0].ID)
		assert.Empty(t, ended[0].Name, "the name of a private list is not shown to an address that no member holds")
		assert.Equal(t, &domain.MessageRecipientList{ListID: list}, f.preferences(old, message).MessageRecipient,
			"the contact can no longer be unsubscribed")
		assert.Equal(t, map[string]listRow{list: {Status: "unsubscribed"}, other: {Status: "active"}}, f.listRows(id))

		var unsubscribedAt sql.NullTime
		require.NoError(t, f.db.QueryRow(`SELECT unsubscribed_at FROM message_history WHERE id = $1`, message).Scan(&unsubscribedAt))
		assert.True(t, unsubscribedAt.Valid, "the message is marked unsubscribed")

		status, answer := f.undoAnswer(old, list, ended[0].Token)
		require.Equalf(t, http.StatusOK, status, "%s", answer)
		assert.NotContains(t, answer, "Test List", "the undo does not name the private list either")
		assert.Equal(t, map[string]listRow{list: {Status: "active"}, other: {Status: "active"}}, f.listRows(id))

		assert.Equal(t, http.StatusOK, f.undo(old, list, ended[0].Token), "an undo followed twice answers the same")
		assert.Equal(t, map[string]listRow{list: {Status: "active"}, other: {Status: "active"}}, f.listRows(id))
	})

	t.Run("another contact holds the address: both are unsubscribed, and each is restored to its own status", func(t *testing.T) {
		old, current := f.email("reused"), f.email("moved")
		id := f.created(fmt.Sprintf(`{"email": %q}`, old))
		list := f.list()
		f.setRow(id, list, "pending", false, hour)
		message := f.sentMessage(id, old, list)
		f.rename(id, current)
		holder := f.created(fmt.Sprintf(`{"email": %q}`, old))
		f.setRow(holder, list, "active", false, hour)

		shown := f.preferences(old, message)
		require.Equalf(t, http.StatusOK, shown.Status, "%s", shown.Raw)
		require.NotNil(t, shown.Contact)
		assert.Equal(t, old, shown.Contact.Email, "the preferences are those of the holder of the address")
		assert.Equal(t, &domain.MessageRecipientList{ListID: list, CanUnsubscribe: true}, shown.MessageRecipient)

		ended := f.unsubscribeByLink(old, list, message)

		require.Len(t, ended, 1)
		assert.NotEmpty(t, ended[0].Name, "the holder of the address is a member: it is shown the list")
		assert.Equal(t, map[string]listRow{list: {Status: "unsubscribed"}}, f.listRows(id))
		assert.Equal(t, map[string]listRow{list: {Status: "unsubscribed"}}, f.listRows(holder))

		status, answer := f.undoAnswer(old, list, ended[0].Token)
		require.Equalf(t, http.StatusOK, status, "%s", answer)
		assert.Contains(t, answer, "Test List", "the holder of the address is back on the list: it is named")
		assert.Equal(t, map[string]listRow{list: {Status: "pending"}}, f.listRows(id))
		assert.Equal(t, map[string]listRow{list: {Status: "active"}}, f.listRows(holder))
	})

	t.Run("a message of another list reaches the holder of the address alone", func(t *testing.T) {
		old, current := f.email("other-list"), f.email("other-list-moved")
		id := f.created(fmt.Sprintf(`{"email": %q}`, old))
		list, messageList := f.list(), f.list()
		f.setRow(id, list, "active", false, hour)
		f.setRow(id, messageList, "active", false, hour)
		message := f.sentMessage(id, old, messageList)
		f.rename(id, current)

		ended := f.unsubscribeByLink(old, list, message)

		assert.Empty(t, ended)
		assert.Equal(t, map[string]listRow{list: {Status: "active"}, messageList: {Status: "active"}}, f.listRows(id))
	})

	t.Run("an undo does not put back a subscription ended again since", func(t *testing.T) {
		old, current := f.email("twice"), f.email("twice-moved")
		id := f.created(fmt.Sprintf(`{"email": %q}`, old))
		list := f.list()
		f.setRow(id, list, "active", false, hour)
		message := f.sentMessage(id, old, list)
		f.rename(id, current)

		ended := f.unsubscribeByLink(old, list, message)
		require.Len(t, ended, 1)

		// The contact is subscribed again, then unsubscribed by someone else.
		later := time.Now().UTC().Add(time.Minute).Truncate(time.Microsecond)
		f.setRow(id, list, "unsubscribed", false, later)

		assert.Equal(t, http.StatusConflict, f.undo(old, list, ended[0].Token))
		assert.Equal(t, map[string]listRow{list: {Status: "unsubscribed"}}, f.listRows(id))
	})
}

// contactListsAnswer is what a contactLists route answers.
type contactListsAnswer struct {
	Status       int
	Raw          string
	ContactList  *domain.ContactList   `json:"contact_list"`
	ContactLists []*domain.ContactList `json:"contact_lists"`
	Found        *bool                 `json:"found"`
}

func (f *contactIdentityFixture) contactListsAnswer(resp *http.Response, err error) contactListsAnswer {
	f.t.Helper()
	require.NoError(f.t, err)
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	require.NoError(f.t, err)
	answer := contactListsAnswer{Status: resp.StatusCode, Raw: string(raw)}
	require.NoError(f.t, json.Unmarshal(raw, &answer), string(raw))
	return answer
}

// contactListsGet calls a contactLists route that reads.
func (f *contactIdentityFixture) contactListsGet(route string, params map[string]string) contactListsAnswer {
	f.t.Helper()
	params["workspace_id"] = f.workspace.ID
	return f.contactListsAnswer(f.client.Get("/api/contactLists."+route, params))
}

// contactListsPost calls a contactLists route that writes.
func (f *contactIdentityFixture) contactListsPost(route string, body map[string]interface{}) contactListsAnswer {
	f.t.Helper()
	body["workspace_id"] = f.workspace.ID
	return f.contactListsAnswer(f.client.Post("/api/contactLists."+route, body))
}

// The contactLists routes take contact_id as well as the email: the id reaches the contact
// whatever email it holds, and the email reaches whoever holds it now.
func TestContactListRoutesReachTheContactByItsIDAfterEmailChange(t *testing.T) {
	f := newContactIdentityFixture(t)
	hour := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)

	old, current := f.email("before"), f.email("after")
	id := f.created(fmt.Sprintf(`{"email": %q}`, old))
	listA, listB := f.list(), f.list()
	f.setRow(id, listA, "active", false, hour)
	f.setRow(id, listB, "active", false, hour)
	f.rename(id, current)
	unknown := uuid.New().String()

	t.Run("the rows are read by the id, and come with it and the email the contact holds", func(t *testing.T) {
		one := f.contactListsGet("getByIDs", map[string]string{"contact_id": id, "list_id": listA})
		require.Equalf(t, http.StatusOK, one.Status, "%s", one.Raw)
		assert.Equal(t, id, one.ContactList.ContactID)
		assert.Equal(t, current, one.ContactList.Email)

		all := f.contactListsGet("getListsByContact", map[string]string{"contact_id": id})
		require.Equalf(t, http.StatusOK, all.Status, "%s", all.Raw)
		require.Len(t, all.ContactLists, 2)
		for _, row := range all.ContactLists {
			assert.Equal(t, id, row.ContactID)
			assert.Equal(t, current, row.Email)
		}

		byEmail := f.contactListsGet("getListsByContact", map[string]string{"email": current})
		require.Equalf(t, http.StatusOK, byEmail.Status, "%s", byEmail.Raw)
		assert.Len(t, byEmail.ContactLists, 2)
	})

	t.Run("the email the contact left reaches nobody", func(t *testing.T) {
		assert.Equal(t, http.StatusNotFound, f.contactListsGet("getByIDs", map[string]string{"email": old, "list_id": listA}).Status)

		answer := f.contactListsPost("updateStatus", map[string]interface{}{"email": old, "list_id": listA, "status": "unsubscribed"})
		require.Equalf(t, http.StatusOK, answer.Status, "%s", answer.Raw)
		require.NotNil(t, answer.Found)
		assert.False(t, *answer.Found)
		assert.Equal(t, "active", f.listRows(id)[listA].Status)
	})

	t.Run("an id with the email its contact left is refused, and writes nothing", func(t *testing.T) {
		for route, body := range map[string]map[string]interface{}{
			"updateStatus":  {"contact_id": id, "email": old, "list_id": listA, "status": "unsubscribed"},
			"removeContact": {"contact_id": id, "email": old, "list_id": listA},
		} {
			answer := f.contactListsPost(route, body)
			assert.Equalf(t, http.StatusConflict, answer.Status, "%s: %s", route, answer.Raw)
		}
		assert.Equal(t, http.StatusConflict, f.contactListsGet("getByIDs", map[string]string{"contact_id": id, "email": old, "list_id": listA}).Status)
		assert.Equal(t, http.StatusConflict, f.contactListsGet("getListsByContact", map[string]string{"contact_id": id, "email": old}).Status)
		assert.Equal(t, map[string]listRow{listA: {Status: "active"}, listB: {Status: "active"}}, f.listRows(id))
	})

	t.Run("an id that designates nobody is not found", func(t *testing.T) {
		assert.Equal(t, http.StatusNotFound, f.contactListsGet("getByIDs", map[string]string{"contact_id": unknown, "list_id": listA}).Status)
		assert.Equal(t, http.StatusNotFound, f.contactListsGet("getListsByContact", map[string]string{"contact_id": unknown}).Status)
		assert.Equal(t, http.StatusNotFound, f.contactListsPost("updateStatus",
			map[string]interface{}{"contact_id": unknown, "list_id": listA, "status": "unsubscribed"}).Status)
		assert.Equal(t, http.StatusNotFound, f.contactListsPost("removeContact",
			map[string]interface{}{"contact_id": unknown, "list_id": listA}).Status)
	})

	t.Run("the rows are written by the id, alone or with the email the contact holds", func(t *testing.T) {
		answer := f.contactListsPost("updateStatus", map[string]interface{}{"contact_id": id, "list_id": listA, "status": "unsubscribed"})
		require.Equalf(t, http.StatusOK, answer.Status, "%s", answer.Raw)
		assert.Equal(t, "unsubscribed", f.listRows(id)[listA].Status)

		answer = f.contactListsPost("updateStatus", map[string]interface{}{
			"contact_id": id, "email": current, "list_id": listA, "status": "active", "resubscribe": true})
		require.Equalf(t, http.StatusOK, answer.Status, "%s", answer.Raw)
		assert.Equal(t, "active", f.listRows(id)[listA].Status)

		answer = f.contactListsPost("removeContact", map[string]interface{}{"contact_id": id, "list_id": listB})
		require.Equalf(t, http.StatusOK, answer.Status, "%s", answer.Raw)
		assert.Equal(t, map[string]listRow{listA: {Status: "active"}, listB: {Status: "active", Removed: true}}, f.listRows(id))
	})
}
