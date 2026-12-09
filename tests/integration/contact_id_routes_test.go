//go:build integration
// +build integration

package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

// getStatus sends a GET and returns the status and the body.
func (f *contactIdentityFixture) getStatus(endpoint string, params map[string]string) (int, string) {
	f.t.Helper()
	params["workspace_id"] = f.workspace.ID
	resp, err := f.client.Get(endpoint, params)
	require.NoError(f.t, err)
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	require.NoError(f.t, err)
	return resp.StatusCode, string(raw)
}

// postStatus posts fields, with the workspace, and returns the status and the body.
func (f *contactIdentityFixture) postStatus(endpoint string, fields map[string]interface{}) (int, string) {
	f.t.Helper()
	fields["workspace_id"] = f.workspace.ID
	body, err := json.Marshal(fields)
	require.NoError(f.t, err)
	resp, err := f.client.PostRaw(endpoint, string(body))
	require.NoError(f.t, err)
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	require.NoError(f.t, err)
	return resp.StatusCode, string(raw)
}

// The message and inbound event lists filter by the contact's id: they then return what
// the contact received at every address it held, and nothing of another contact.
func TestMessagesAndInboundEventsFilterByContactID(t *testing.T) {
	f := newContactIdentityFixture(t)
	ctx := context.Background()

	before, now, other := f.email("before"), f.email("now"), f.email("other")
	id := f.created(fmt.Sprintf(`{"email": %q}`, before))
	otherID := f.created(fmt.Sprintf(`{"email": %q}`, other))

	message := func(email, contactID string) string {
		messageID := uuid.New().String()
		_, err := f.db.ExecContext(ctx, `
			INSERT INTO message_history (id, contact_email, contact_id, template_id, template_version, channel, message_data, sent_at, created_at, updated_at)
			VALUES ($1, $2, $3::uuid, 'tpl-1', 1, 'email', '{"data":{}}'::jsonb, NOW(), NOW(), NOW())`,
			messageID, email, contactID)
		require.NoError(t, err)
		return messageID
	}
	event := func(email, contactID string) string {
		eventID := uuid.New().String()
		_, err := f.db.ExecContext(ctx, `
			INSERT INTO inbound_webhook_events (id, type, source, integration_id, recipient_email, contact_id, raw_payload, timestamp, created_at)
			VALUES ($1, 'bounce', 'ses', 'int-1', $2, $3::uuid, '{}', NOW(), NOW())`,
			eventID, email, contactID)
		require.NoError(t, err)
		return eventID
	}

	atOldAddress := message(before, id)
	oldEvent := event(before, id)

	// The contact changes address: what it received before keeps the address of then.
	renamed := f.upsert(fmt.Sprintf(`{"id": %q, "email": %q}`, id, now))
	require.Equalf(t, http.StatusOK, renamed.Status, "%s", renamed.Raw)

	atNewAddress := message(now, id)
	newEvent := event(now, id)
	message(other, otherID)
	event(other, otherID)

	messageIDs := func(params map[string]string) []string {
		t.Helper()
		status, raw := f.getStatus("/api/messages.list", params)
		require.Equal(t, http.StatusOK, status, raw)
		var got struct {
			Messages []struct {
				ID        string  `json:"id"`
				ContactID *string `json:"contact_id"`
			} `json:"messages"`
		}
		require.NoError(t, json.Unmarshal([]byte(raw), &got), raw)
		ids := []string{}
		for _, m := range got.Messages {
			require.NotNil(t, m.ContactID, "a message names its contact: %s", raw)
			assert.Equal(t, id, *m.ContactID)
			ids = append(ids, m.ID)
		}
		sort.Strings(ids)
		return ids
	}
	sorted := func(ids ...string) []string {
		sort.Strings(ids)
		return ids
	}

	t.Run("messages.list returns the contact's messages at every address it held", func(t *testing.T) {
		assert.Equal(t, sorted(atOldAddress, atNewAddress), messageIDs(map[string]string{"contact_id": id}))
	})

	t.Run("messages.list with the id and an address keeps the messages sent to that address", func(t *testing.T) {
		assert.Equal(t, []string{atOldAddress}, messageIDs(map[string]string{"contact_id": id, "contact_email": before}))
		assert.Empty(t, messageIDs(map[string]string{"contact_id": id, "contact_email": other}))
	})

	t.Run("messages.count counts by the contact's id", func(t *testing.T) {
		status, raw := f.getStatus("/api/messages.count", map[string]string{"contact_id": id})
		require.Equal(t, http.StatusOK, status, raw)
		var counts struct {
			Total int64 `json:"total"`
		}
		require.NoError(t, json.Unmarshal([]byte(raw), &counts), raw)
		assert.Equal(t, int64(2), counts.Total)
	})

	t.Run("an id that is nobody's returns no message", func(t *testing.T) {
		assert.Empty(t, messageIDs(map[string]string{"contact_id": uuid.New().String()}))
	})

	t.Run("a contact_id that is not an id is a 400", func(t *testing.T) {
		for _, endpoint := range []string{"/api/messages.list", "/api/messages.count", "/api/inboundWebhookEvents.list"} {
			status, raw := f.getStatus(endpoint, map[string]string{"contact_id": before})
			assert.Equal(t, http.StatusBadRequest, status, "%s: %s", endpoint, raw)
		}
	})

	t.Run("inboundWebhookEvents.list returns the contact's events at every address it held", func(t *testing.T) {
		eventIDs := func(params map[string]string) []string {
			t.Helper()
			status, raw := f.getStatus("/api/inboundWebhookEvents.list", params)
			require.Equal(t, http.StatusOK, status, raw)
			var got struct {
				Events []struct {
					ID        string  `json:"id"`
					ContactID *string `json:"contact_id"`
				} `json:"events"`
			}
			require.NoError(t, json.Unmarshal([]byte(raw), &got), raw)
			ids := []string{}
			for _, e := range got.Events {
				require.NotNil(t, e.ContactID, raw)
				assert.Equal(t, id, *e.ContactID)
				ids = append(ids, e.ID)
			}
			sort.Strings(ids)
			return ids
		}
		assert.Equal(t, sorted(oldEvent, newEvent), eventIDs(map[string]string{"contact_id": id}))
		assert.Equal(t, []string{oldEvent}, eventIDs(map[string]string{"contact_id": id, "recipient_email": before}),
			"recipient_email stays a filter on the address of the event")
		assert.Empty(t, eventIDs(map[string]string{"contact_id": uuid.New().String()}))
	})
}

// A broadcast test send and a recipient feed test designate their contact by its id: an id
// that is nobody's is a 404, and an id beside the address of another contact a 409.
func TestBroadcastRoutesDesignateTheContactByID(t *testing.T) {
	f := newContactIdentityFixture(t)

	ann, bob := f.email("ann"), f.email("bob")
	annID := f.created(fmt.Sprintf(`{"email": %q}`, ann))
	f.created(fmt.Sprintf(`{"email": %q}`, bob))

	_, err := f.factory.SetupWorkspaceWithSMTPProvider(f.workspace.ID)
	require.NoError(t, err)
	template, err := f.factory.CreateTemplate(f.workspace.ID)
	require.NoError(t, err)
	broadcast, err := f.factory.CreateBroadcast(f.workspace.ID, func(b *domain.Broadcast) {
		b.TestSettings.Variations[0].TemplateID = template.ID
	})
	require.NoError(t, err)

	for _, route := range []struct {
		endpoint, emailField string
		fields               map[string]interface{}
	}{
		{"/api/broadcasts.sendToIndividual", "recipient_email", map[string]interface{}{"broadcast_id": broadcast.ID}},
		{"/api/broadcasts.testRecipientFeed", "contact_email", map[string]interface{}{"broadcast_id": broadcast.ID, "url": "https://feed.example.com/recipient"}},
	} {
		request := func(extra map[string]interface{}) map[string]interface{} {
			fields := map[string]interface{}{}
			for k, v := range route.fields {
				fields[k] = v
			}
			for k, v := range extra {
				fields[k] = v
			}
			return fields
		}

		t.Run(route.endpoint+": an id that is nobody's is a 404", func(t *testing.T) {
			status, raw := f.postStatus(route.endpoint, request(map[string]interface{}{"contact_id": uuid.New().String()}))
			assert.Equal(t, http.StatusNotFound, status, raw)
		})

		t.Run(route.endpoint+": an id beside another contact's address is a 409", func(t *testing.T) {
			status, raw := f.postStatus(route.endpoint, request(map[string]interface{}{"contact_id": annID, route.emailField: bob}))
			assert.Equal(t, http.StatusConflict, status, raw)
		})

		t.Run(route.endpoint+": a contact_id that is not an id is a 400", func(t *testing.T) {
			status, raw := f.postStatus(route.endpoint, request(map[string]interface{}{"contact_id": ann}))
			assert.Equal(t, http.StatusBadRequest, status, raw)
		})
	}

	// Nothing was sent, and nothing recorded, for a request that named no contact.
	var messages int
	require.NoError(t, f.db.QueryRowContext(context.Background(), `SELECT count(*) FROM message_history`).Scan(&messages))
	assert.Zero(t, messages)
}

// A transactional send designates its contact by its id: an id that is nobody's is a 404,
// and an id beside the address of another contact a 409. Nothing is sent or recorded.
func TestTransactionalSendDesignatesTheContactByID(t *testing.T) {
	f := newContactIdentityFixture(t)

	ann, bob := f.email("ann"), f.email("bob")
	annID := f.created(fmt.Sprintf(`{"email": %q}`, ann))
	bobID := f.created(fmt.Sprintf(`{"email": %q}`, bob))

	_, err := f.factory.SetupWorkspaceWithSMTPProvider(f.workspace.ID)
	require.NoError(t, err)
	notification, err := f.factory.CreateTransactionalNotification(f.workspace.ID)
	require.NoError(t, err)

	send := func(contact map[string]interface{}) (int, string) {
		return f.postStatus("/api/transactional.send", map[string]interface{}{
			"notification": map[string]interface{}{
				"id":       notification.ID,
				"contact":  contact,
				"channels": []string{"email"},
			},
		})
	}

	t.Run("an id that is nobody's is a 404", func(t *testing.T) {
		status, raw := send(map[string]interface{}{"id": uuid.New().String(), "email": f.email("new")})
		assert.Equal(t, http.StatusNotFound, status, raw)
	})

	t.Run("an id beside another contact's address is a 409", func(t *testing.T) {
		status, raw := send(map[string]interface{}{"id": annID, "email": bob})
		assert.Equal(t, http.StatusConflict, status, raw)
		assert.Contains(t, raw, annID)
		assert.Contains(t, raw, bobID)
	})

	ctx := context.Background()
	var messages, contacts int
	require.NoError(t, f.db.QueryRowContext(ctx, `SELECT count(*) FROM message_history`).Scan(&messages))
	assert.Zero(t, messages)
	require.NoError(t, f.db.QueryRowContext(ctx, `SELECT count(*) FROM contacts`).Scan(&contacts))
	assert.Equal(t, 2, contacts, "neither request created a contact")
	stored, found := f.byID(annID)
	require.True(t, found)
	assert.Equal(t, ann, stored.Email)
}

// Every route that designates a contact by its id answers the same way: an id that is
// nobody's is a 404, and an id beside the address of another contact a 409.
func TestRoutesThatDesignateAContactAnswerNotFoundAndConflict(t *testing.T) {
	f := newContactIdentityFixture(t)

	ann, bob := f.email("ann"), f.email("bob")
	annID := f.created(fmt.Sprintf(`{"email": %q}`, ann))
	f.created(fmt.Sprintf(`{"email": %q}`, bob))
	unknown := uuid.New().String()

	list, err := f.factory.CreateList(f.workspace.ID)
	require.NoError(t, err)
	automation, err := f.factory.CreateAutomation(f.workspace.ID)
	require.NoError(t, err)

	// request sends the route with the contact designated by id, and by email when one is given.
	type route struct {
		name    string
		request func(contactID, email string) (int, string)
	}
	query := func(endpoint, emailParam string, extra map[string]string) func(string, string) (int, string) {
		return func(contactID, email string) (int, string) {
			params := map[string]string{"contact_id": contactID}
			if email != "" {
				params[emailParam] = email
			}
			for k, v := range extra {
				params[k] = v
			}
			return f.getStatus(endpoint, params)
		}
	}
	routes := []route{
		{"timeline.list", query("/api/timeline.list", "email", nil)},
		{"customEvents.list", query("/api/customEvents.list", "email", nil)},
		{"automations.nodeExecutions", query("/api/automations.nodeExecutions", "email", map[string]string{"automation_id": automation.ID})},
		{"customEvents.upsert", func(contactID, email string) (int, string) {
			fields := map[string]interface{}{"contact_id": contactID, "event_name": "orders/paid", "external_id": "order-" + uuid.New().String()[:8]}
			if email != "" {
				fields["email"] = email
			}
			return f.postStatus("/api/customEvents.upsert", fields)
		}},
		{"lists.subscribe", func(contactID, email string) (int, string) {
			contact := map[string]interface{}{"id": contactID}
			if email != "" {
				contact["email"] = email
			}
			return f.postStatus("/api/lists.subscribe", map[string]interface{}{"contact": contact, "list_ids": []string{list.ID}})
		}},
	}

	for _, r := range routes {
		t.Run(r.name+": an id that is nobody's is a 404", func(t *testing.T) {
			status, raw := r.request(unknown, "")
			assert.Equal(t, http.StatusNotFound, status, raw)
		})
		t.Run(r.name+": an id beside another contact's address is a 409", func(t *testing.T) {
			status, raw := r.request(annID, bob)
			assert.Equal(t, http.StatusConflict, status, raw)
		})
	}

	t.Run("customEvents.import reports an id that is nobody's on its event", func(t *testing.T) {
		status, raw := f.postStatus("/api/customEvents.import", map[string]interface{}{
			"events": []map[string]interface{}{
				{"contact_id": unknown, "event_name": "orders/paid", "external_id": "order-" + uuid.New().String()[:8]},
			},
		})
		assert.Equal(t, http.StatusNotFound, status, raw)
	})

	// Nothing was written for a request that designated no contact.
	ctx := context.Background()
	var events, memberships int
	require.NoError(t, f.db.QueryRowContext(ctx, `SELECT count(*) FROM custom_events`).Scan(&events))
	assert.Zero(t, events)
	require.NoError(t, f.db.QueryRowContext(ctx, `SELECT count(*) FROM contact_lists`).Scan(&memberships))
	assert.Zero(t, memberships)
	stored, found := f.byID(annID)
	require.True(t, found)
	assert.Equal(t, ann, stored.Email)
}
