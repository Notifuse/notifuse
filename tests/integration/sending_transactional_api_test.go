//go:build integration

package integration

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service"
	"github.com/Notifuse/notifuse/tests/testutil"
)

// sendWithKey asks for the notification with an external ID, and returns the whole answer.
func (a *sendingApplication) sendWithKey(to, key string) (int, map[string]interface{}) {
	a.T.Helper()
	return a.post("/api/transactional.send", map[string]interface{}{
		"notification": map[string]interface{}{"id": a.notificationID, "external_id": key, "contact": map[string]interface{}{"email": to}, "channels": []string{"email"}},
	})
}

// tools returns a client of the MCP server, with a key of its own.
func (a *sendingApplication) tools() *mcpClient {
	a.T.Helper()
	a.Config.APIEndpoint = a.ServerManager.GetURL()
	key, err := a.DataFactory.CreateAPIKey(a.workspaceID)
	require.NoError(a.T, err)
	auth := a.ServerManager.GetApp().GetAuthService().(*service.AuthService)
	return &mcpClient{t: a.T, url: a.ServerManager.GetURL(), token: auth.GenerateAPIAuthToken(key)}
}

// written is everything a send writes.
func (a *sendingApplication) written() []string {
	a.T.Helper()
	return queryStrings(a.T, a.db, `SELECT 'contact ' || to_jsonb(c)::text FROM contacts c UNION ALL SELECT 'history ' || to_jsonb(m)::text FROM message_history m
		UNION ALL SELECT 'request ' || to_jsonb(q)::text FROM send_requests q UNION ALL SELECT 'inputs ' || request_id FROM send_request_inputs ORDER BY 1`)
}

// Requirements: SEND-044, SEND-045, SEND-046.
func TestTransactionalCallSaysWhereTheEmailIs(t *testing.T) {
	a := newSendingApplication(t, testutil.NewIntegrationTestSuite(t, appFactory))
	status, answer := a.sendWithKey("ada@example.test", "order-1")
	require.Equal(t, http.StatusOK, status, answer)
	id := answer["message_id"]
	assert.Equal(t, map[string]interface{}{"success": true, "message_id": id, "status": "pending"}, answer, "it is only in the queue")

	before := a.written()
	status, answer = a.sendWithKey("ada@example.test", "order-1")
	require.Equal(t, http.StatusOK, status, answer)
	assert.Equal(t, map[string]interface{}{"success": true, "message_id": id, "status": "pending", "already": true}, answer)
	assert.Equal(t, before, a.written())

	a.startWorkers()
	a.eventually("the email leaves", func() bool { return a.messageStatus(id.(string)) == "sent" })
	_, answer = a.sendWithKey("ada@example.test", "order-1")
	assert.Equal(t, map[string]interface{}{"success": true, "message_id": id, "status": "sent", "already": true}, answer)
	assert.Len(t, a.relay.received(), 1)

	// The previous version kept the key of every email, and did not say what became of it.
	mustExec(t, a.db, `UPDATE message_history SET status = NULL`)
	_, answer = a.sendWithKey("ada@example.test", "order-1")
	assert.Equal(t, map[string]interface{}{"success": true, "message_id": id, "already": true, "previous_version": true}, answer)
}

// Requirements: SEND-044.
func TestTransactionalCallWithoutProviderWritesNothing(t *testing.T) {
	a := newSendingApplication(t, testutil.NewIntegrationTestSuite(t, appFactory))
	mustExec(t, a.DBManager.GetDB(), `UPDATE workspaces SET settings = settings - 'transactional_email_provider_id' WHERE id = $1`, a.workspaceID)
	status, answer := a.sendWithKey("ada@example.test", "order-1")
	assert.Equal(t, http.StatusBadRequest, status)
	assert.Contains(t, answer["error"], domain.ErrSendingNoProvider.Error())
	assert.Empty(t, a.written())
}

// The engine refuses for a while in two cases: too many emails wait, or the workspace is being
// upgraded. A caller has to see that the same call can work later, and a key it already used is
// still answered when the queue is full.
//
// Requirements: SEND-046.
func TestTransactionalCallIsToldToComeBack(t *testing.T) {
	a := newSendingApplication(t, testutil.NewIntegrationTestSuite(t, mcpAppFactory))
	status, known := a.sendWithKey("ada@example.test", "order-1")
	require.Equal(t, http.StatusOK, status, known)

	tools := a.tools()

	refused := func(t *testing.T, message string) {
		before := queryInt(t, a.db, `SELECT count(*) FROM message_history`)
		resp, err := a.APIClient.Post("/api/transactional.send", map[string]interface{}{"workspace_id": a.workspaceID,
			"notification": map[string]interface{}{"id": a.notificationID, "external_id": "order-2", "contact": map[string]interface{}{"email": "grace@example.test"}, "channels": []string{"email"}}})
		require.NoError(t, err)
		assert.Equal(t, http.StatusServiceUnavailable, resp.StatusCode)
		assert.NotEmpty(t, resp.Header.Get("Retry-After"))
		assert.Equal(t, message, waCloseAndDecode(t, resp)["error"])
		result := tools.call("send_transactional", fmt.Sprintf(`{"workspace_id":%q,"notification_id":%q,"external_id":"order-2","email":"grace@example.test"}`, a.workspaceID, a.notificationID))
		assert.Equal(t, "unavailable", result.errorCode(t))
		assert.Equal(t, before, queryInt(t, a.db, `SELECT count(*) FROM message_history`))
		assert.Zero(t, queryInt(t, a.db, `SELECT count(*) FROM contacts WHERE email = 'grace@example.test'`))
	}

	t.Run("too many emails wait", func(t *testing.T) {
		mustExec(t, a.db, `INSERT INTO send_requests (id, source_kind, role, commercial, priority, contact_email, status, eligible_at, expires_at, max_attempts)
			SELECT 'waiting-' || n, 'transactional', 'transactional', false, 2, 'waiting@example.test', 'queued', NOW(), NOW() + INTERVAL '1 day', 5 FROM generate_series(1, 100000) n`)
		refused(t, domain.ErrSendingBusy.Error())
		status, answer := a.sendWithKey("ada@example.test", "order-1")
		assert.Equal(t, http.StatusOK, status)
		assert.Equal(t, known["message_id"], answer["message_id"])
		assert.Equal(t, true, answer["already"])
		mustExec(t, a.db, `DELETE FROM send_requests WHERE id LIKE 'waiting-%'`)
	})
	t.Run("the workspace is being upgraded", func(t *testing.T) {
		mustExec(t, a.db, `UPDATE engine_state SET migration_status = 'draining', marked_at = clock_timestamp()`)
		refused(t, domain.ErrSendingDraining.Error())
		mustExec(t, a.db, `UPDATE engine_state SET migration_status = 'ready'`)
	})
	status, answer := a.sendWithKey("grace@example.test", "order-2")
	assert.Equal(t, http.StatusOK, status, answer)
	assert.Nil(t, answer["already"])
}

// Requirements: SEND-007.
func TestNotificationSetsTheLifetimeOfItsEmails(t *testing.T) {
	a := newSendingApplication(t, testutil.NewIntegrationTestSuite(t, mcpAppFactory))
	tools := a.tools()

	lifetime := func(t *testing.T) int {
		status, answer := a.sendWithKey("ada@example.test", "")
		require.Equal(t, http.StatusOK, status, answer)
		return queryInt(t, a.db, `SELECT EXTRACT(EPOCH FROM expires_at - created_at)::int FROM send_requests WHERE id = $1`, answer["message_id"])
	}
	update := func(updates map[string]interface{}) (int, map[string]interface{}) {
		return a.post("/api/transactional.update", map[string]interface{}{"id": a.notificationID, "updates": updates})
	}
	const day = 24 * 60 * 60
	assert.Equal(t, day, lifetime(t), "the one of the engine")

	status, answer := update(map[string]interface{}{"validity_duration": 600})
	require.Equal(t, http.StatusOK, status, answer)
	assert.EqualValues(t, 600, answer["notification"].(map[string]interface{})["validity_duration"])
	assert.Equal(t, 600, lifetime(t))

	status, answer = update(map[string]interface{}{"description": "Codes", "validity_duration": nil})
	require.Equal(t, http.StatusOK, status, answer)
	assert.Equal(t, 600, lifetime(t), "another change keeps it")

	for _, seconds := range []int{-1, 1, 119, 6*day + 1} {
		status, answer = update(map[string]interface{}{"validity_duration": seconds})
		assert.Equal(t, http.StatusBadRequest, status, "%d seconds", seconds)
		assert.Contains(t, answer["error"], "updates.validity_duration")
		status, answer = a.post("/api/transactional.create", map[string]interface{}{"notification": map[string]interface{}{"id": "codes", "name": "Codes",
			"channels": map[string]interface{}{"email": map[string]interface{}{"template_id": a.templateID}}, "validity_duration": seconds}})
		assert.Equal(t, http.StatusBadRequest, status, "%d seconds", seconds)
		assert.Contains(t, answer["error"], "notification.validity_duration")
	}
	assert.Equal(t, 600, lifetime(t))

	result := tools.call("update_transactional_notification", fmt.Sprintf(`{"workspace_id":%q,"notification_id":%q,"validity_duration":120}`, a.workspaceID, a.notificationID))
	require.False(t, result.IsError, string(result.StructuredContent))
	assert.Equal(t, 120, lifetime(t))

	status, answer = update(map[string]interface{}{"validity_duration": 0})
	require.Equal(t, http.StatusOK, status, answer)
	assert.Equal(t, day, lifetime(t), "back to the one of the engine")

	status, answer = a.post("/api/transactional.create", map[string]interface{}{"notification": map[string]interface{}{"id": "codes", "name": "Codes",
		"channels": map[string]interface{}{"email": map[string]interface{}{"template_id": a.templateID}}, "validity_duration": 6 * day}})
	require.Equal(t, http.StatusCreated, status, answer)
	a.notificationID = "codes"
	assert.Equal(t, 6*day, lifetime(t))
}
