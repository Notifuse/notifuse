//go:build integration

package integration

import (
	"fmt"
	"maps"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/tests/testutil"
)

// broadcastFor returns the body of a broadcast to a list of two contacts.
func (a *sendingApplication) broadcastFor() map[string]interface{} {
	a.T.Helper()
	list, err := a.DataFactory.CreateList(a.workspaceID)
	require.NoError(a.T, err)
	for _, address := range []string{"ada@example.test", "grace@example.test"} {
		contact, err := a.DataFactory.CreateContact(a.workspaceID, testutil.WithContactEmail(address))
		require.NoError(a.T, err)
		_, err = a.DataFactory.CreateContactList(a.workspaceID, testutil.WithContactListEmail(contact.Email), testutil.WithContactListListID(list.ID))
		require.NoError(a.T, err)
	}
	other, err := a.DataFactory.CreateTemplate(a.workspaceID)
	require.NoError(a.T, err)
	return map[string]interface{}{"name": "News", "audience": map[string]interface{}{"list": list.ID}, "test_settings": map[string]interface{}{
		"enabled": true, "sample_percentage": 50, "test_duration_hours": 1, "auto_send_winner": true, "auto_send_winner_metric": "open_rate",
		"variations": []interface{}{map[string]interface{}{"template_id": a.templateID}, map[string]interface{}{"template_id": other.ID}},
	}}
}

// changed returns a copy of a body with one key of one of its objects replaced, or of the body itself.
func changed(body map[string]interface{}, object, key string, value interface{}) map[string]interface{} {
	copied := maps.Clone(body)
	if object == "" {
		copied[key] = value
		return copied
	}
	inner := maps.Clone(body[object].(map[string]interface{}))
	inner[key] = value
	copied[object] = inner
	return copied
}

// Requirements: SEND-018, SEND-174.
func TestBroadcastThatCannotRunIsRefusedByTheAPI(t *testing.T) {
	a := newSendingApplication(t, testutil.NewIntegrationTestSuite(t, mcpAppFactory))
	tools := a.tools()
	body := a.broadcastFor()
	variations := body["test_settings"].(map[string]interface{})["variations"].([]interface{})
	status, answer := a.post("/api/broadcasts.create", body)
	require.Equal(t, http.StatusCreated, status, answer)
	id := answer["broadcast"].(map[string]interface{})["id"]
	row := func() []string {
		return queryStrings(t, a.db, `SELECT to_jsonb(b)::text FROM broadcasts b ORDER BY id`)
	}
	before := row()

	for name, tt := range map[string]struct {
		body    map[string]interface{}
		message string
	}{
		"an empty sample":              {changed(body, "test_settings", "sample_percentage", 0), "between 1 and 100"},
		"more than everyone":           {changed(body, "test_settings", "sample_percentage", 101), "between 1 and 100"},
		"one variation":                {changed(body, "test_settings", "variations", variations[:1]), "at least 2 variations"},
		"more than 72 hours":           {changed(body, "test_settings", "test_duration_hours", 73), "cannot exceed 72 hours"},
		"who unsubscribed, as in 46.0": {changed(body, "audience", "exclude_unsubscribed", true), "replaced by commercial"},
		"a schedule, as in 46.0":       {changed(body, "", "schedule", map[string]interface{}{"is_scheduled": true}), "broadcasts.schedule"},
	} {
		for _, action := range []string{"create", "update"} {
			status, answer := a.post("/api/broadcasts."+action, changed(tt.body, "", "id", id))
			assert.Equal(t, http.StatusBadRequest, status, "%s: %s", action, name)
			assert.Contains(t, answer["error"], tt.message, "%s: %s", action, name)
		}
	}
	status, answer = a.post("/api/broadcasts.schedule", map[string]interface{}{"id": id, "scheduled_date": "2099-01-02", "scheduled_time": "10:00", "timezone": "UTC", "use_recipient_timezone": true})
	assert.Equal(t, http.StatusBadRequest, status)
	assert.Contains(t, answer["error"], "use_recipient_timezone is no longer supported")
	longTest := func(hours int) mcpToolResult {
		return tools.call("update_broadcast", fmt.Sprintf(`{"workspace_id":%q,"broadcast_id":%q,"ab_test":{"sample_percentage":20,"test_duration_hours":%d,"variations":[{"template_id":%q},{"template_id":%q}]}}`,
			a.workspaceID, id, hours, variations[0].(map[string]interface{})["template_id"], variations[1].(map[string]interface{})["template_id"]))
	}
	result := longTest(73)
	assert.True(t, result.IsError)
	assert.Contains(t, fmt.Sprint(result.Content), "cannot exceed 72 hours")
	assert.Equal(t, before, row(), "nothing is written")

	status, answer = a.post("/api/broadcasts.update", changed(changed(body, "test_settings", "test_duration_hours", 72), "", "id", id))
	assert.Equal(t, http.StatusOK, status, answer)
	result = longTest(72)
	assert.False(t, result.IsError, result.Content)
}

// Requirements: SEND-075.
func TestBroadcastUnderWayOnlyChangesWhatItSays(t *testing.T) {
	a := newSendingApplication(t, testutil.NewIntegrationTestSuite(t, appFactory))
	body := a.broadcastFor()
	status, answer := a.post("/api/broadcasts.create", body)
	require.Equal(t, http.StatusCreated, status, answer)
	id := answer["broadcast"].(map[string]interface{})["id"]
	body["id"] = id
	status, answer = a.post("/api/broadcasts.schedule", map[string]interface{}{"id": id, "send_now": true})
	require.Equal(t, http.StatusOK, status, answer)
	a.startWorkers()
	read := func() map[string]interface{} {
		status, answer := a.get("/api/broadcasts.get", map[string]string{"id": id.(string)})
		require.Equal(t, http.StatusOK, status, answer)
		return answer["broadcast"].(map[string]interface{})
	}
	a.eventually("the test leaves", func() bool { return len(a.relay.received()) > 0 })

	frozen := map[string]map[string]interface{}{
		"who receives it":     {"id": id, "name": "News", "audience": map[string]interface{}{"list": "elsewhere"}},
		"whether it is an ad": {"id": id, "name": "News", "commercial": false},
		"its tracking":        {"id": id, "name": "News", "tracking_mode": "no_tracking"},
		"its test":            changed(map[string]interface{}{"id": id, "name": "News", "test_settings": body["test_settings"]}, "test_settings", "sample_percentage", 80),
	}
	refuses := func(when string) {
		before := queryString(t, a.db, `SELECT jsonb_build_object('audience', audience, 'commercial', commercial, 'tracking', tracking_mode, 'test', test_settings)::text FROM broadcasts`)
		for what, change := range frozen {
			status, answer := a.post("/api/broadcasts.update", change)
			assert.Equal(t, http.StatusConflict, status, "%s, %s: %v", when, what, answer)
		}
		assert.Equal(t, before, queryString(t, a.db, `SELECT jsonb_build_object('audience', audience, 'commercial', commercial, 'tracking', tracking_mode, 'test', test_settings)::text FROM broadcasts`), when)
	}
	refuses("while it leaves")
	status, answer = a.post("/api/broadcasts.pause", map[string]interface{}{"id": id})
	require.Equal(t, http.StatusOK, status, answer)
	assert.Equal(t, "user_manual", read()["pause_cause"])
	refuses("during a pause")
	status, answer = a.post("/api/broadcasts.update", map[string]interface{}{"id": id, "name": "Better news"})
	assert.Equal(t, http.StatusOK, status, answer)
	assert.Equal(t, "Better news", read()["name"])

	mustExec(t, a.db, `UPDATE lists SET deleted_at = NOW()`)
	mustExec(t, a.db, `UPDATE broadcasts SET status = 'failed', failed_at = NOW(), failure_reason = 'list_deleted', pause_cause = NULL, paused_at = NULL`)
	failed := read()
	assert.Equal(t, []interface{}{"failed", "list_deleted"}, []interface{}{failed["status"], failed["failure_reason"]}, "the API says why it failed")
}
