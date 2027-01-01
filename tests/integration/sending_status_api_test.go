//go:build integration

package integration

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/tests/testutil"
)

// Requirements: SEND-041, SEND-042.
func TestSendingStatusFollowsTheIntegrations(t *testing.T) {
	a := newSendingApplication(t, testutil.NewIntegrationTestSuite(t, appFactory))
	// Both roles use the one integration, and its fallback backs up the transactional emails only.
	backup := a.addIntegration("Backup", newSendingRelay(t).port, a.integration.EmailProvider.Senders[0].Email)
	workspace := a.stored()
	workspace.Settings.MarketingEmailProviderID, workspace.Settings.TransactionalEmailProviderID = a.integration.ID, a.integration.ID
	workspace.Settings.TransactionalFallbackIDs = []string{backup}
	caps := func(day, month int64) {
		workspace.GetIntegrationByID(a.integration.ID).Sending = &domain.IntegrationSending{Cap24h: day, CapMonth: month}
		require.NoError(t, a.DataFactory.SaveWorkspace(workspace))
	}
	caps(0, 0)

	read := func() (integration, marketing, transactional map[string]interface{}) {
		t.Helper()
		status, answer := a.get("/api/workspaces.sendingStatus", nil)
		require.Equal(t, http.StatusOK, status, answer)
		integrations, chains := answer["integrations"].(map[string]interface{}), answer["chains"].(map[string]interface{})
		assert.Contains(t, integrations, backup)
		return integrations[a.integration.ID].(map[string]interface{}), chains["marketing"].(map[string]interface{}), chains["transactional"].(map[string]interface{})
	}
	working := map[string]interface{}{"down": false}

	integration, marketing, transactional := read()
	assert.Equal(t, map[string]interface{}{"sent_24h": 0.0, "sent_month": 0.0}, integration)
	assert.Equal(t, working, marketing)
	assert.Equal(t, working, transactional)

	a.startWorkers()
	_, id := a.send("ada@example.test")
	a.eventually("it is sent", func() bool { return a.messageStatus(id) == "sent" })
	integration, _, _ = read()
	assert.Equal(t, map[string]interface{}{"sent_24h": 1.0, "sent_month": 1.0}, integration)

	caps(1, 0)
	integration, marketing, transactional = read()
	assert.Equal(t, "cap_24h", integration["stopped"])
	assert.Equal(t, true, marketing["down"])
	assert.Equal(t, working, transactional, "its fallback sends")
	mustExec(t, a.db, `INSERT INTO role_chain_state (role, chain_down_since) VALUES ('marketing', '2027-01-01 10:42:00+00')
		ON CONFLICT (role) DO UPDATE SET chain_down_since = EXCLUDED.chain_down_since`)
	_, marketing, _ = read()
	assert.Equal(t, map[string]interface{}{"down": true, "down_since": "2027-01-01T10:42:00Z"}, marketing)

	caps(2, 0)
	integration, marketing, _ = read()
	assert.NotContains(t, integration, "stopped", "a raised cap shows at once")
	assert.Equal(t, working, marketing, "whatever the last sweep noted")
}
