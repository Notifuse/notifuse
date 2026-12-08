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
