//go:build integration
// +build integration

package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

// A transactional send that designates its contact by contact.id or contact.external_id,
// with a key that may write contacts, goes to the address the contact holds now: after a
// change of address the email reaches the new address, the message is recorded for the
// contact at that address, and the contact that took the old address receives nothing.
func TestTransactionalSendByContactIDAfterRenameReachesTheCurrentAddress(t *testing.T) {
	f := newContactIdentityFixture(t)
	require.NoError(t, f.suite.ServerManager.StartBackgroundWorkers(context.Background()))
	notificationID := f.transactionalNotification()

	old, current := f.email("old"), f.email("current")
	externalID := "renamed-" + f.run
	id := f.created(fmt.Sprintf(`{"email": %q, "external_id": %q, "first_name": "Ada"}`, old, externalID))
	f.rename(id, current)
	// Another contact takes the address the first one left.
	reuserID := f.created(fmt.Sprintf(`{"email": %q}`, old))
	fields := f.contactFields(id)

	sender := f.keyClient(domain.UserPermissions{
		domain.PermissionResourceContacts:      {Read: true, Write: true},
		domain.PermissionResourceTransactional: {Read: true, Write: true},
	})

	wantMessageIDs := make([]string, 0, 2)
	for name, contact := range map[string]map[string]interface{}{
		"by contact.id":          {"id": id},
		"by contact.external_id": {"external_id": externalID},
	} {
		t.Run(name, func(t *testing.T) {
			status, raw, messageID := f.sendTransactional(sender, notificationID, contact)
			require.Equalf(t, http.StatusOK, status, "%s", raw)
			require.NotEmpty(t, messageID)
			wantMessageIDs = append(wantMessageIDs, messageID)
			contactID, sentTo := f.recipientOf(messageID)
			assert.Equal(t, id, contactID, "the message is recorded for the designated contact")
			assert.Equal(t, current, sentTo, "at the address it holds now")
		})
	}

	requireDeliveredTo(t, current)
	require.EventuallyWithT(t, func(check *assert.CollectT) {
		ids, err := mailpitRecipientDeliveries(current)
		if assert.NoError(check, err) {
			assert.GreaterOrEqual(check, len(ids), len(wantMessageIDs))
		}
	}, 15*time.Second, 100*time.Millisecond)
	assert.ElementsMatch(t, wantMessageIDs, mailpitDeliveryIDs(t, current), "each response matches one delivery at the current address")
	assert.Zero(t, mailpitDeliveriesTo(t, old), "nothing reached the address the contact left")
	assert.Zero(t, f.count(`SELECT count(*) FROM message_history WHERE contact_id = $1::uuid OR contact_email = $2`, reuserID, old),
		"nothing is recorded for the contact that took the old address")
	assert.Equal(t, fields, f.contactFields(id), "a send that names the contact by an identifier alone writes none of its fields")
	f.identifiersAreUnique()
}

// lists.subscribe designates its contact by contact.id or contact.external_id when the key may
// write contacts: after a change of address the membership is written for the contact, which
// keeps its address. With an id and another email, the contact takes that email, and an
// opt-out kept for that address (by a contact deleted there) becomes the contact's: the
// subscription is planned again from what is stored, and the list stays unsubscribed.
func TestListSubscribeByContactIDAfterRenameKeepsTheStoredOptOut(t *testing.T) {
	f := newContactIdentityFixture(t)

	old, current := f.email("old"), f.email("current")
	externalID := "renamed-" + f.run
	id := f.created(fmt.Sprintf(`{"email": %q, "external_id": %q}`, old, externalID))
	f.rename(id, current)

	key := f.keyClient(domain.UserPermissions{
		domain.PermissionResourceContacts: {Read: true, Write: true},
		domain.PermissionResourceLists:    {Read: true, Write: true},
	})
	type membership struct {
		ListID string `json:"list_id"`
		Status string `json:"status"`
	}
	subscribe := func(t *testing.T, contact map[string]interface{}, listID string) []membership {
		t.Helper()
		status, raw := f.postAs(key, "/api/lists.subscribe", map[string]interface{}{"contact": contact, "list_ids": []string{listID}})
		require.Equalf(t, http.StatusOK, status, "%s", raw)
		var answer struct {
			ContactLists []membership `json:"contact_lists"`
		}
		require.NoError(t, json.Unmarshal([]byte(raw), &answer), raw)
		return answer.ContactLists
	}

	t.Run("by contact.id or contact.external_id alone, the contact is subscribed where it is", func(t *testing.T) {
		byID, byExternalID := f.list(), f.list()
		assert.Equal(t, []membership{{ListID: byID, Status: "active"}}, subscribe(t, map[string]interface{}{"id": id}, byID))
		assert.Equal(t, []membership{{ListID: byExternalID, Status: "active"}}, subscribe(t, map[string]interface{}{"external_id": externalID}, byExternalID))

		assert.Equal(t, map[string]listRow{byID: {Status: "active"}, byExternalID: {Status: "active"}}, f.listRows(id))
		stored, _ := f.byID(id)
		assert.Equal(t, current, stored.Email, "the contact keeps the address it holds")
		assert.Empty(t, f.holderOf(old), "nobody is created at the address it left")
	})

	t.Run("an id and an email that holds a kept opt-out: the contact takes both, and stays unsubscribed", func(t *testing.T) {
		optedOut := f.email("opted-out")
		listID := f.list()
		leaverID := f.created(fmt.Sprintf(`{"email": %q}`, optedOut))
		optedOutAt := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)
		f.setRow(id, listID, "active", false, optedOutAt.Add(-time.Hour))
		f.setRow(leaverID, listID, "unsubscribed", false, optedOutAt)
		status, raw := f.postStatus("/api/contacts.delete", map[string]interface{}{"contact_id": leaverID})
		require.Equalf(t, http.StatusOK, status, "%s", raw)
		require.Equal(t, map[string]string{listID: "unsubscribed delete"}, f.optOutHashes(optedOut), "the opt-out is kept for the address")

		got := subscribe(t, map[string]interface{}{"id": id, "email": optedOut}, listID)

		assert.Equal(t, []membership{{ListID: listID, Status: "unsubscribed"}}, got, "the answer reports the opt-out")
		stored, _ := f.byID(id)
		assert.Equal(t, optedOut, stored.Email, "the contact takes the email")
		assert.Equal(t, listRow{Status: "unsubscribed"}, f.listRows(id)[listID], "the kept opt-out is the contact's, and the subscription does not override it")
		assert.Empty(t, f.optOutHashes(optedOut), "the kept opt-out is used up")
	})

	f.identifiersAreUnique()
}

// timeline.list by contact_id returns the contact's entries from every address it held, and
// by an address returns those of the contact that holds it now: after a change of address and
// the reuse of the old address by another contact, neither contact sees the other's history.
func TestTimelineAfterAddressReuseShowsEachContactItsOwnEntries(t *testing.T) {
	f := newContactIdentityFixture(t)

	old, current := f.email("old"), f.email("current")
	id := f.created(fmt.Sprintf(`{"email": %q}`, old))
	event := func(email string) {
		t.Helper()
		status, raw := f.postStatus("/api/customEvents.upsert", map[string]interface{}{
			"email": email, "event_name": "orders/paid", "external_id": "order-" + uuid.New().String()[:8],
		})
		require.Equalf(t, http.StatusOK, status, "%s", raw)
	}
	event(old)
	f.rename(id, current)
	event(current)
	reuserID := f.created(fmt.Sprintf(`{"email": %q}`, old))
	event(old)

	stored := func(t *testing.T, contactID string) []string {
		t.Helper()
		rows, err := f.db.Query(`SELECT id::text FROM contact_timeline WHERE contact_id = $1::uuid ORDER BY id::text`, contactID)
		require.NoError(t, err)
		defer func() { _ = rows.Close() }()
		ids := []string{}
		for rows.Next() {
			var entry string
			require.NoError(t, rows.Scan(&entry))
			ids = append(ids, entry)
		}
		require.NoError(t, rows.Err())
		return ids
	}
	require.Equal(t, 2, f.count(`SELECT count(*) FROM contact_timeline WHERE contact_id = $1::uuid AND entity_type = 'custom_event'`, id),
		"the contact has an event from each address it held")
	require.Equal(t, 1, f.count(`SELECT count(*) FROM contact_timeline WHERE contact_id = $1::uuid AND entity_type = 'custom_event'`, reuserID))

	listed := func(t *testing.T, params map[string]string) []string {
		t.Helper()
		status, raw := f.getStatus("/api/timeline.list", params)
		require.Equalf(t, http.StatusOK, status, "%s", raw)
		var answer struct {
			Timeline []struct {
				ID string `json:"id"`
			} `json:"timeline"`
			NextCursor *string `json:"next_cursor"`
		}
		require.NoError(t, json.Unmarshal([]byte(raw), &answer), raw)
		require.Nil(t, answer.NextCursor, "the whole timeline fits in one page")
		ids := make([]string, len(answer.Timeline))
		for i, entry := range answer.Timeline {
			ids[i] = entry.ID
		}
		sort.Strings(ids)
		return ids
	}

	t.Run("by contact_id: the contact's entries from both addresses", func(t *testing.T) {
		assert.Equal(t, stored(t, id), listed(t, map[string]string{"contact_id": id}))
		assert.Equal(t, stored(t, reuserID), listed(t, map[string]string{"contact_id": reuserID}))
	})

	t.Run("by the reused address: the entries of the contact that holds it now, and none of the previous holder's", func(t *testing.T) {
		got := listed(t, map[string]string{"email": old})
		assert.Equal(t, stored(t, reuserID), got)
		for _, entry := range stored(t, id) {
			assert.NotContains(t, got, entry, "an entry of the previous holder")
		}
	})

	t.Run("by the new address: the entries of the contact that moved there, from both addresses", func(t *testing.T) {
		assert.Equal(t, stored(t, id), listed(t, map[string]string{"email": current}))
	})
}

// count runs a query that counts, on the workspace database.
func (f *contactIdentityFixture) count(query string, args ...interface{}) int {
	f.t.Helper()
	var n int
	require.NoError(f.t, f.db.QueryRow(query, args...).Scan(&n), query)
	return n
}
