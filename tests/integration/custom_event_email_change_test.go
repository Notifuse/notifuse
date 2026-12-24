//go:build integration
// +build integration

package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An event is designated by its name and external_id. A deletion sent with the address the
// contact held when the event was recorded hides the event where it is, whoever holds that
// address now: nobody, or another contact. It never moves the event to another contact.
func TestCustomEventDeletionByAnAddressTheContactLeftHidesTheEventWhereItIs(t *testing.T) {
	f := newContactIdentityFixture(t)
	ctx := context.Background()

	type stored struct {
		ContactID string
		Deleted   bool
	}
	read := func(externalID string) stored {
		t.Helper()
		var s stored
		require.NoError(t, f.db.QueryRowContext(ctx,
			`SELECT contact_id::text, deleted_at IS NOT NULL FROM custom_events WHERE event_name = 'purchase' AND external_id = $1`,
			externalID).Scan(&s.ContactID, &s.Deleted))
		return s
	}
	record := func(email, externalID string) {
		t.Helper()
		status, raw := f.postStatus("/api/customEvents.upsert", map[string]interface{}{
			"email": email, "event_name": "purchase", "external_id": externalID,
			"goal_type": "purchase", "goal_value": 100,
		})
		require.Equal(t, http.StatusOK, status, raw)
	}
	deletedAt := time.Now().UTC().Format(time.RFC3339)

	for _, path := range []string{"customEvents.upsert", "customEvents.import"} {
		deleteBy := func(email, externalID string) (int, string) {
			event := map[string]interface{}{
				"email": email, "event_name": "purchase", "external_id": externalID, "deleted_at": deletedAt,
			}
			if path == "customEvents.upsert" {
				return f.postStatus("/api/customEvents.upsert", event)
			}
			return f.postStatus("/api/customEvents.import", map[string]interface{}{"events": []interface{}{event}})
		}

		t.Run(path+": nobody holds the address any more", func(t *testing.T) {
			old, moved := f.email(path+"-old"), f.email(path+"-moved")
			id := f.created(fmt.Sprintf(`{"email": %q}`, old))
			externalID := "ord-gone-" + path
			record(old, externalID)
			require.Equal(t, http.StatusOK, f.upsert(fmt.Sprintf(`{"id": %q, "email": %q}`, id, moved)).Status)

			status, raw := deleteBy(old, externalID)
			require.Less(t, status, 300, raw)
			assert.Equal(t, stored{ContactID: id, Deleted: true}, read(externalID))

			if path == "customEvents.upsert" {
				// The answer names the event as it is stored: on its contact, at its address.
				var answer struct {
					Event struct {
						ContactID string `json:"contact_id"`
						Email     string `json:"email"`
					} `json:"event"`
				}
				require.NoError(t, json.Unmarshal([]byte(raw), &answer), raw)
				assert.Equal(t, id, answer.Event.ContactID, raw)
				assert.Equal(t, strings.ToLower(moved), answer.Event.Email, raw)
			}
		})

		t.Run(path+": another contact holds the address now", func(t *testing.T) {
			old, moved := f.email(path+"-old2"), f.email(path+"-moved2")
			id := f.created(fmt.Sprintf(`{"email": %q}`, old))
			externalID := "ord-taken-" + path
			record(old, externalID)
			require.Equal(t, http.StatusOK, f.upsert(fmt.Sprintf(`{"id": %q, "email": %q}`, id, moved)).Status)
			f.created(fmt.Sprintf(`{"email": %q}`, old))

			status, raw := deleteBy(old, externalID)
			require.Less(t, status, 300, raw)
			assert.Equal(t, stored{ContactID: id, Deleted: true}, read(externalID))
		})
	}
}

// A deletion answers with the event as it is stored: on the contact it was written to, at the
// address that contact holds. That holds when the request names the contact by its id alone,
// when no live event was stored before, and when the same deletion is sent again.
func TestCustomEventDeletionAnswersTheContactItIsStoredOn(t *testing.T) {
	f := newContactIdentityFixture(t)
	deletedAt := time.Now().UTC().Format(time.RFC3339)

	type answer struct {
		Event struct {
			ContactID string `json:"contact_id"`
			Email     string `json:"email"`
		} `json:"event"`
	}
	send := func(event map[string]interface{}) answer {
		t.Helper()
		status, raw := f.postStatus("/api/customEvents.upsert", event)
		require.Equal(t, http.StatusOK, status, raw)
		var a answer
		require.NoError(t, json.Unmarshal([]byte(raw), &a), raw)
		return a
	}
	deleteEvent := func(designation map[string]interface{}, externalID string) answer {
		t.Helper()
		event := map[string]interface{}{"event_name": "purchase", "external_id": externalID, "deleted_at": deletedAt}
		for k, v := range designation {
			event[k] = v
		}
		return send(event)
	}

	t.Run("by id, of an event not stored yet, then again", func(t *testing.T) {
		email := strings.ToLower(f.email("byid-new"))
		id := f.created(fmt.Sprintf(`{"email": %q}`, email))
		for range 2 {
			a := deleteEvent(map[string]interface{}{"contact_id": id}, "ord-byid-new")
			assert.Equal(t, id, a.Event.ContactID)
			assert.Equal(t, email, a.Event.Email)
		}
	})

	t.Run("by id, of an event stored on another contact", func(t *testing.T) {
		first := strings.ToLower(f.email("byid-first"))
		f.created(fmt.Sprintf(`{"email": %q}`, first))
		send(map[string]interface{}{"email": first, "event_name": "purchase", "external_id": "ord-byid-other"})
		second := strings.ToLower(f.email("byid-second"))
		secondID := f.created(fmt.Sprintf(`{"email": %q}`, second))

		a := deleteEvent(map[string]interface{}{"contact_id": secondID}, "ord-byid-other")
		assert.Equal(t, secondID, a.Event.ContactID)
		assert.Equal(t, second, a.Event.Email)
	})

	t.Run("by the address the contact left, sent again", func(t *testing.T) {
		old, moved := strings.ToLower(f.email("again-old")), strings.ToLower(f.email("again-moved"))
		id := f.created(fmt.Sprintf(`{"email": %q}`, old))
		send(map[string]interface{}{"email": old, "event_name": "purchase", "external_id": "ord-again"})
		require.Equal(t, http.StatusOK, f.upsert(fmt.Sprintf(`{"id": %q, "email": %q}`, id, moved)).Status)

		for range 2 {
			a := deleteEvent(map[string]interface{}{"email": old}, "ord-again")
			assert.Equal(t, id, a.Event.ContactID)
			assert.Equal(t, moved, a.Event.Email)
		}
	})
}

// An update of an event sent with the address its contact has left stays on that contact,
// whoever holds the address now, and creates nobody there: only a contact_id moves an event. A
// new event at an address nobody holds still creates the contact, and the stored events sent
// with that address afterwards stay where they are.
func TestCustomEventUpdateByAnAddressTheContactLeft(t *testing.T) {
	f := newContactIdentityFixture(t)
	ctx := context.Background()

	type stored struct {
		ContactID string
		GoalValue float64
	}
	read := func(externalID string) stored {
		t.Helper()
		var s stored
		require.NoError(t, f.db.QueryRowContext(ctx,
			`SELECT contact_id::text, goal_value FROM custom_events WHERE event_name = 'purchase' AND external_id = $1`,
			externalID).Scan(&s.ContactID, &s.GoalValue))
		return s
	}
	holder := func(email string) string {
		t.Helper()
		var id string
		require.NoError(t, f.db.QueryRowContext(ctx,
			`SELECT COALESCE((SELECT id::text FROM contacts WHERE email = $1), '')`, strings.ToLower(email)).Scan(&id))
		return id
	}
	event := func(email, externalID string, value int, at time.Time) map[string]interface{} {
		return map[string]interface{}{
			"email": email, "event_name": "purchase", "external_id": externalID,
			"goal_type": "purchase", "goal_value": value, "occurred_at": at.UTC().Format(time.RFC3339),
		}
	}
	first, later := time.Now().Add(-time.Hour), time.Now()

	for _, path := range []string{"customEvents.upsert", "customEvents.import"} {
		send := func(t *testing.T, events ...map[string]interface{}) {
			t.Helper()
			if path == "customEvents.import" {
				status, raw := f.postStatus("/api/customEvents.import", map[string]interface{}{"events": events})
				require.Less(t, status, 300, raw)
				return
			}
			for _, e := range events {
				status, raw := f.postStatus("/api/customEvents.upsert", e)
				require.Equal(t, http.StatusOK, status, raw)
			}
		}
		// renamed records an event for a contact, which then changes address.
		renamed := func(t *testing.T, name string) (id, old, externalID string) {
			t.Helper()
			old, externalID = f.email(path+name), "ord"+name+path
			id = f.created(fmt.Sprintf(`{"email": %q}`, old))
			send(t, event(old, externalID, 100, first))
			require.Equal(t, http.StatusOK, f.upsert(fmt.Sprintf(`{"id": %q, "email": %q}`, id, f.email(path+name+"-moved"))).Status)
			return id, old, externalID
		}

		t.Run(path+": nobody holds the address any more", func(t *testing.T) {
			id, old, externalID := renamed(t, "-free")
			send(t, event(old, externalID, 120, later))
			assert.Equal(t, stored{ContactID: id, GoalValue: 120}, read(externalID))
			assert.Empty(t, holder(old), "nobody is created at the address left")
		})

		t.Run(path+": another contact holds the address now", func(t *testing.T) {
			id, old, externalID := renamed(t, "-taken")
			other := f.created(fmt.Sprintf(`{"email": %q}`, old))
			send(t, event(old, externalID, 120, later))
			assert.Equal(t, stored{ContactID: id, GoalValue: 120}, read(externalID))

			// Its id moves the event.
			moved := event(old, externalID, 130, later.Add(time.Minute))
			moved["contact_id"] = other
			send(t, moved)
			assert.Equal(t, stored{ContactID: other, GoalValue: 130}, read(externalID))
		})

		t.Run(path+": a new event at the address left", func(t *testing.T) {
			id, old, externalID := renamed(t, "-new")
			send(t, event(old, externalID+"-2", 50, later))
			created := holder(old)
			require.NotEmpty(t, created)
			assert.NotEqual(t, id, created)
			assert.Equal(t, stored{ContactID: created, GoalValue: 50}, read(externalID+"-2"))
			assert.Equal(t, stored{ContactID: id, GoalValue: 100}, read(externalID))

			// The address has a holder from then on, and the stored event still stays.
			send(t, event(old, externalID, 120, later))
			assert.Equal(t, stored{ContactID: id, GoalValue: 120}, read(externalID))
		})
	}

	t.Run("an event left behind by a contact being deleted goes to the contact created", func(t *testing.T) {
		for _, path := range []string{"customEvents.upsert", "customEvents.import"} {
			email := f.email(path + "-erased")
			id := f.created(fmt.Sprintf(`{"email": %q}`, email))
			externalID := "ord-erased-" + path
			status, raw := f.postStatus("/api/customEvents.upsert", event(email, externalID, 100, first))
			require.Equal(t, http.StatusOK, status, raw)
			// A deletion removes the contact, then its events: this is the state in between.
			_, err := f.db.ExecContext(ctx, `DELETE FROM contacts WHERE id = $1::uuid`, id)
			require.NoError(t, err)
			require.Equal(t, id, read(externalID).ContactID)

			body := event(email, externalID, 120, later)
			if path == "customEvents.import" {
				body = map[string]interface{}{"events": []interface{}{body}}
			}
			status, raw = f.postStatus("/api/"+path, body)
			require.Less(t, status, 300, raw)
			created := holder(email)
			require.NotEmpty(t, created)
			assert.Equal(t, stored{ContactID: created, GoalValue: 120}, read(externalID))
		}
	})

	t.Run("one import holds a new event and a stored one, in either order", func(t *testing.T) {
		for _, newFirst := range []bool{true, false} {
			name := fmt.Sprintf("mixed-%t", newFirst)
			old := f.email(name)
			id := f.created(fmt.Sprintf(`{"email": %q}`, old))
			status, raw := f.postStatus("/api/customEvents.upsert", event(old, name, 100, first))
			require.Equal(t, http.StatusOK, status, raw)
			require.Equal(t, http.StatusOK, f.upsert(fmt.Sprintf(`{"id": %q, "email": %q}`, id, f.email(name+"-moved"))).Status)

			events := []interface{}{event(old, name+"-new", 50, later), event(old, name, 120, later)}
			if !newFirst {
				events[0], events[1] = events[1], events[0]
			}
			status, raw = f.postStatus("/api/customEvents.import", map[string]interface{}{"events": events})
			require.Less(t, status, 300, raw)
			assert.Equal(t, stored{ContactID: id, GoalValue: 120}, read(name))
			assert.Equal(t, stored{ContactID: holder(old), GoalValue: 50}, read(name+"-new"))
		}
	})
}

// The figures of the contact sheet count a contact's messages by its id: they stay the same
// when the contact changes address, while a count by address starts again from zero.
func TestMessageCountsOfAContactOutliveItsAddress(t *testing.T) {
	f := newContactIdentityFixture(t)
	ctx := context.Background()
	old, moved := strings.ToLower(f.email("counted")), strings.ToLower(f.email("counted-moved"))
	id := f.created(fmt.Sprintf(`{"email": %q}`, old))
	_, err := f.db.ExecContext(ctx, `INSERT INTO message_history (id, contact_id, contact_email, template_id, template_version, channel, message_data, sent_at)
		VALUES ('counted-1', $1::uuid, $2, 't', 1, 'email', '{}', now()), ('counted-2', $1::uuid, $2, 't', 1, 'email', '{}', now())`, id, old)
	require.NoError(t, err)
	other := strings.ToLower(f.email("counted-other"))
	otherID := f.created(fmt.Sprintf(`{"email": %q}`, other))
	_, err = f.db.ExecContext(ctx, `INSERT INTO message_history (id, contact_id, contact_email, template_id, template_version, channel, message_data, sent_at)
		VALUES ('counted-3', $1::uuid, $2, 't', 1, 'email', '{}', now())`, otherID, other)
	require.NoError(t, err)

	count := func(member, value string) (int, string) {
		t.Helper()
		return f.postStatus("/api/analytics.query", map[string]interface{}{"query": map[string]interface{}{
			"schema": "message_history", "measures": []string{"count_sent_emails"},
			"filters": []interface{}{map[string]interface{}{"member": member, "operator": "equals", "values": []string{value}}},
		}})
	}
	counted := func(member, value string) float64 {
		t.Helper()
		status, raw := count(member, value)
		require.Equal(t, http.StatusOK, status, raw)
		var answer struct {
			Data []map[string]float64 `json:"data"`
		}
		require.NoError(t, json.Unmarshal([]byte(raw), &answer), raw)
		require.Len(t, answer.Data, 1, raw)
		return answer.Data[0]["count_sent_emails"]
	}

	assert.Equal(t, 2.0, counted("contact_id", id))
	require.Equal(t, http.StatusOK, f.upsert(fmt.Sprintf(`{"id": %q, "email": %q}`, id, moved)).Status)
	assert.Equal(t, 2.0, counted("contact_id", id))
	assert.Equal(t, 0.0, counted("contact_email", moved))
	assert.Equal(t, 1.0, counted("contact_id", otherID))
}
