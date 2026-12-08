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
