//go:build integration

package integration

import (
	"fmt"
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service"
	"github.com/Notifuse/notifuse/tests/testutil"
)

// get reads a route of the API in the workspace.
func (a *sendingApplication) get(path string, params map[string]string) (int, map[string]interface{}) {
	a.T.Helper()
	query := url.Values{"workspace_id": {a.workspaceID}}
	for name, value := range params {
		query.Set(name, value)
	}
	resp, err := a.APIClient.Get(path + "?" + query.Encode())
	require.NoError(a.T, err)
	return resp.StatusCode, waCloseAndDecode(a.T, resp)
}

// messages lists the emails found by these filters, as "address status cause".
func (a *sendingApplication) messages(params map[string]string) []string {
	a.T.Helper()
	status, answer := a.get("/api/messages.list", params)
	require.Equal(a.T, http.StatusOK, status, answer)
	found := []string{}
	for _, one := range answer["messages"].([]interface{}) {
		message := one.(map[string]interface{})
		found = append(found, fmt.Sprintf("%v %v %v", message["contact_email"], message["status"], message["cause"]))
	}
	return found
}

// Requirements: SEND-014, SEND-048.
func TestFailedEmailIsSentAgainOnceByItsSender(t *testing.T) {
	a := newSendingApplication(t, testutil.NewIntegrationTestSuite(t, mcpAppFactory))
	tools := a.tools()
	a.relay.onMessage(answers("554 5.7.1 no"))
	a.startWorkers()

	relaunch := func(id string) (int, map[string]interface{}) {
		return a.post("/api/messages.relaunch", map[string]interface{}{"id": id})
	}
	relaunchTool := func(id string) mcpToolResult {
		return tools.call("relaunch_message", fmt.Sprintf(`{"workspace_id":%q,"message_id":%q}`, a.workspaceID, id))
	}
	var ids []string
	for _, address := range []string{"ada@example.test", "grace@example.test"} {
		status, id := a.send(address)
		require.Equal(t, http.StatusOK, status)
		a.eventually("the email fails", func() bool { return a.messageStatus(id) == "failed" })
		ids = append(ids, id)
	}
	assert.ElementsMatch(t, []string{"ada@example.test failed provider_refused", "grace@example.test failed provider_refused"}, a.messages(map[string]string{"status": "failed", "cause": "provider_refused"}))
	assert.Empty(t, a.messages(map[string]string{"status": "sent"}))

	// A key that may read the messages, and holds the unused right to write them, may not send.
	reader, err := a.DataFactory.CreateAPIKey(a.workspaceID, testutil.WithAPIKeyPermissions(domain.UserPermissions{domain.PermissionResourceMessageHistory: {Read: true, Write: true}}))
	require.NoError(t, err)
	client := testutil.NewAPIClient(a.ServerManager.GetURL())
	client.SetToken(a.ServerManager.GetApp().GetAuthService().(*service.AuthService).GenerateAPIAuthToken(reader))
	resp, err := client.Post("/api/messages.relaunch", map[string]interface{}{"workspace_id": a.workspaceID, "id": ids[0]})
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, resp.StatusCode, waCloseAndDecode(t, resp))

	a.relay.onMessage(answers("250 queued"))
	already := len(a.relay.received())
	status, answer := relaunch(ids[0])
	require.Equal(t, http.StatusOK, status, answer)
	assert.Equal(t, map[string]interface{}{"message_id": ids[0], "status": "pending"}, answer)
	result := relaunchTool(ids[1])
	require.False(t, result.IsError, string(result.StructuredContent))
	for _, id := range ids {
		a.eventually("the email leaves", func() bool { return a.messageStatus(id) == "sent" })
	}
	assert.Len(t, a.relay.received(), already+2, "one more email for each")

	before := a.written()
	status, answer = relaunch(ids[0])
	assert.Equal(t, http.StatusConflict, status)
	assert.Equal(t, "already_accepted", answer["reason"])
	assert.Equal(t, "invalid_state", relaunchTool(ids[1]).errorCode(t))
	status, _ = relaunch("nothing")
	assert.Equal(t, http.StatusNotFound, status)
	assert.Equal(t, "not_found", relaunchTool("nothing").errorCode(t))
	assert.Equal(t, before, a.written())

	status, answer = a.get("/api/messages.count", map[string]string{"created_after": "2020-01-01T00:00:00Z", "status": "sent"})
	require.Equal(t, http.StatusOK, status, answer)
	assert.EqualValues(t, 2, answer["total"])
	assert.EqualValues(t, 0, answer["failed"], "sent again, they are no failures any more")
}

// Requirements: SEND-030, SEND-081.
func TestBlockedAddressIsReadAndLiftedByPeople(t *testing.T) {
	a := newSendingApplication(t, testutil.NewIntegrationTestSuite(t, mcpAppFactory))
	tools := a.tools()
	a.startWorkers()
	const address = "ada@example.test"
	for _, cause := range []domain.SuppressionCause{domain.SuppressionCauseHardBounce, domain.SuppressionCauseSoftBounce} {
		blockAddressForCause(t, a.db, address, cause)
	}

	// became sends to the address, and says what became of the email.
	became := func() string {
		status, id := a.send(address)
		require.Equal(t, http.StatusOK, status)
		a.eventually("the email has an outcome", func() bool { return a.messageStatus(id) != "pending" })
		return queryString(t, a.db, `SELECT status || COALESCE(':' || cause, '') FROM message_history WHERE id = $1`, id)
	}
	blocks := func() map[string]bool {
		status, answer := a.get("/api/suppressions.get", map[string]string{"email": "Ada@Example.test"})
		require.Equal(t, http.StatusOK, status, answer)
		active := map[string]bool{}
		for _, one := range answer["suppressions"].([]interface{}) {
			block := one.(map[string]interface{})
			active[block["cause"].(string)] = block["active"].(bool)
		}
		return active
	}
	require.Equal(t, map[string]bool{"hard_bounce": true, "soft_bounce": true}, blocks())
	require.Equal(t, "skipped:hard_bounce", became())

	status, answer := a.post("/api/suppressions.lift", map[string]interface{}{"email": "Ada@Example.test", "cause": "hard_bounce"})
	require.Equal(t, http.StatusOK, status, answer)
	assert.Equal(t, map[string]interface{}{"lifted": true}, answer)
	assert.Equal(t, map[string]bool{"hard_bounce": false, "soft_bounce": true}, blocks(), "the other cause stays")
	assert.Equal(t, a.owner.ID+" manual", queryString(t, a.db, `SELECT lifted_by || ' ' || lifted_origin FROM suppressions WHERE cause = 'hard_bounce'`))
	a.eventually("the audit log names who lifted it", func() bool {
		return queryInt(t, a.DBManager.GetDB(), `SELECT count(*) FROM audit_logs WHERE workspace_id = $1 AND action = 'suppressions.lift' AND target_id = $2 AND actor_id = $3`,
			a.workspaceID, address, a.owner.ID) == 1
	})
	assert.Equal(t, "sent", became())

	status, answer = a.post("/api/suppressions.lift", map[string]interface{}{"email": address, "cause": "hard_bounce"})
	require.Equal(t, http.StatusOK, status, answer)
	assert.Equal(t, map[string]interface{}{"lifted": false}, answer)
	status, _ = a.post("/api/suppressions.lift", map[string]interface{}{"email": address, "cause": "unsubscribed"})
	assert.Equal(t, http.StatusBadRequest, status)

	status, answer = a.post("/api/suppressions.lift", map[string]interface{}{"email": address, "cause": "soft_bounce"})
	require.Equal(t, http.StatusOK, status, answer)
	assert.Equal(t, map[string]interface{}{"lifted": true}, answer)
	assert.Equal(t, map[string]bool{"hard_bounce": false, "soft_bounce": false}, blocks())
	assert.Equal(t, a.owner.ID+" manual", queryString(t, a.db, `SELECT lifted_by || ' ' || lifted_origin FROM suppressions WHERE cause = 'soft_bounce'`))

	blockAddressForCause(t, a.db, "grace@example.test", domain.SuppressionCauseComplaint)
	result := tools.call("lift_address_block", fmt.Sprintf(`{"workspace_id":%q,"email":"grace@example.test","cause":"complaint"}`, a.workspaceID))
	require.False(t, result.IsError, string(result.StructuredContent))
	assert.Contains(t, string(result.StructuredContent), `"lifted":true`)
	result = tools.call("get_address_blocks", fmt.Sprintf(`{"workspace_id":%q,"email":"grace@example.test"}`, a.workspaceID))
	assert.Contains(t, string(result.StructuredContent), `"active":false`)
	assert.Empty(t, blockingCauses(t, a.db, "grace@example.test"))
}

// An email that never left tells the subscriptions that ask for it, with the cause.
func TestEmailThatNeverLeftReachesTheWebhooks(t *testing.T) {
	a := newSendingApplication(t, testutil.NewIntegrationTestSuite(t, appFactory))
	subscribe := func(events ...string) (int, map[string]interface{}) {
		return a.post("/api/webhookSubscriptions.create", map[string]interface{}{"name": "Hook", "url": "https://hooks.example.com/emails", "event_types": events})
	}
	status, answer := subscribe("email.sent", "email.failed", "email.expired", "email.skipped", "broadcast.finished")
	require.Less(t, status, 300, answer)
	status, answer = subscribe("list.bounced")
	assert.Equal(t, http.StatusBadRequest, status)
	assert.Contains(t, answer["error"], "use email.bounced")

	blockAddressForCause(t, a.db, "blocked@example.test", domain.SuppressionCauseHardBounce)
	a.relay.onMessage(answers("554 5.7.1 no"))
	a.startWorkers()
	for address, want := range map[string]string{"ada@example.test": "email.failed provider_refused", "blocked@example.test": "email.skipped hard_bounce"} {
		status, id := a.send(address)
		require.Equal(t, http.StatusOK, status)
		a.eventually("the webhook of "+address, func() bool {
			return queryInt(t, a.db, `SELECT count(*) FROM webhook_deliveries WHERE payload->>'message_id' = $1`, id) > 0
		})
		assert.Equal(t, []string{want}, queryStrings(t, a.db, `SELECT event_type || ' ' || (payload->>'cause') FROM webhook_deliveries WHERE payload->>'message_id' = $1`, id))
	}
}

// An email of before the statuses has none: a search by status finds it by its dates.
func TestSearchByStatusFindsTheEmailsOfBeforeTheStatuses(t *testing.T) {
	a := newSendingApplication(t, testutil.NewIntegrationTestSuite(t, appFactory))
	mustExec(t, a.db, `INSERT INTO message_history (id, contact_email, template_id, channel, message_data, sent_at, failed_at, created_at, updated_at) VALUES
		('old-sent', 'sent@example.test', 'order', 'email', '{}', now(), NULL, now(), now()),
		('old-failed', 'failed@example.test', 'order', 'email', '{}', now(), now(), now(), now())`)
	found := func(status string) []string {
		_, answer := a.get("/api/messages.list", map[string]string{"status": status})
		addresses := []string{}
		for _, message := range answer["messages"].([]interface{}) {
			addresses = append(addresses, message.(map[string]interface{})["contact_email"].(string))
		}
		return addresses
	}
	assert.Equal(t, []string{"sent@example.test"}, found("sent"))
	assert.Equal(t, []string{"failed@example.test"}, found("failed"))
	assert.Empty(t, found("pending"))
}

// Few emails never leave. A search for them reads an index, and the whole history stays unread.
func TestSearchForEmailsThatNeverLeftReadsAnIndex(t *testing.T) {
	a := newSendingApplication(t, testutil.NewIntegrationTestSuite(t, appFactory))
	mustExec(t, a.db, `INSERT INTO message_history (id, contact_email, template_id, channel, message_data, status, cause, failed_at, sent_at, created_at, updated_at)
		SELECT 'm' || g, 'c' || g || '@example.test', 'order', 'email', '{}', s,
			CASE s WHEN 'expired' THEN 'expired' WHEN 'skipped' THEN 'hard_bounce' WHEN 'cancelled' THEN 'broadcast_cancelled' WHEN 'failed' THEN 'provider_refused' END,
			CASE WHEN s = 'failed' THEN now() END, CASE WHEN s = 'sent' THEN now() END, now() - g * interval '1 minute', now()
		FROM generate_series(1, 20000) g,
			LATERAL (SELECT CASE g WHEN 15000 THEN 'expired' WHEN 16000 THEN 'skipped' WHEN 17000 THEN 'cancelled' WHEN 18000 THEN 'failed' ELSE 'sent' END AS s) one`)
	mustExec(t, a.db, `ANALYZE message_history`)
	scans := func(index string) int {
		return queryInt(t, a.db, `SELECT idx_scan FROM pg_stat_user_indexes WHERE indexrelname = $1`, index)
	}
	expected := map[string]int{"idx_message_history_cause_recent": scans("idx_message_history_cause_recent"), "idx_message_history_failed_recent": scans("idx_message_history_failed_recent")}
	for _, tt := range []struct {
		filter map[string]string
		index  string
		found  []string
	}{
		{map[string]string{"status": "expired"}, "idx_message_history_cause_recent", []string{"c15000@example.test expired expired"}},
		{map[string]string{"status": "skipped"}, "idx_message_history_cause_recent", []string{"c16000@example.test skipped hard_bounce"}},
		{map[string]string{"status": "cancelled"}, "idx_message_history_cause_recent", []string{"c17000@example.test cancelled broadcast_cancelled"}},
		{map[string]string{"cause": "hard_bounce"}, "idx_message_history_cause_recent", []string{"c16000@example.test skipped hard_bounce"}},
		{map[string]string{"cause": "integration_deleted"}, "idx_message_history_cause_recent", []string{}},
		{map[string]string{"status": "failed"}, "idx_message_history_failed_recent", []string{"c18000@example.test failed provider_refused"}},
	} {
		assert.Equal(t, tt.found, a.messages(tt.filter), tt.filter)
		expected[tt.index]++
	}
	for index, count := range expected { // PostgreSQL publishes its counters a few seconds later
		a.eventually("every search reads "+index, func() bool { return scans(index) >= count })
	}
}
