//go:build integration

package integration

import (
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service/sending"
	"github.com/Notifuse/notifuse/tests/testutil"
)

// Requirements: SEND-200.
func TestEmailsLeaveOverAsManySMTPConnectionsAsSet(t *testing.T) {
	for _, tt := range []struct {
		name          string
		set, expected int
	}{{"not set", 0, 1}, {"three", 3, 3}} {
		t.Run(tt.name, func(t *testing.T) {
			b := newSendingBench(t)
			b.addNotification("order")
			b.withConnections(tt.set)
			const emails = 9
			for i := range emails {
				b.send(order(fmt.Sprintf("contact-%d@example.test", i), ""))
			}
			// No reply comes before the expected number of emails is there: with fewer connections, none would be sent.
			var once sync.Once
			together := make(chan struct{})
			meet := func() { once.Do(func() { close(together) }) }
			t.Cleanup(meet)
			b.transactional.onMessage(func(relayMessage) string {
				if len(b.transactional.received()) >= tt.expected {
					meet()
				}
				<-together
				time.Sleep(20 * time.Millisecond) // the other attempts, if there were more, would connect meanwhile
				return "250 queued"
			})
			b.start(sending.WorkerConfig{})
			b.eventually("every email is sent", func() bool { return b.requests() == 0 })
			peak, _ := b.transactional.connections()
			assert.Equal(t, tt.expected, peak)
			assert.Len(t, b.transactional.received(), emails)
			b.requireConsistent()
		})
	}
}

// A relay that takes fewer connections than the setting slows the integration down. It does not stop it, and
// no email pays for it.
//
// Requirements: SEND-006, SEND-040, SEND-096, SEND-201.
func TestRelayShortOfConnectionsSlowsTheEmailsDown(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	b.withConnections(8)
	b.transactional.limitConnections(1)
	b.transactional.onMessage(func(relayMessage) string { time.Sleep(30 * time.Millisecond); return "250 queued" })
	b.change(func(w *domain.Workspace) { w.Settings.TransactionalFallbackIDs = []string{"mkt"} })
	const emails = 20
	for i := range emails {
		b.send(order(fmt.Sprintf("contact-%d@example.test", i), ""))
	}
	mustExec(t, b.db, `UPDATE send_requests SET max_attempts = 1`)
	b.start(sending.WorkerConfig{})
	b.eventually("the relay turns connections away", func() bool { _, away := b.transactional.connections(); return away > 5 })
	b.eventually("the integration slows down", func() bool {
		return queryInt(t, b.db, `SELECT count(*) FROM integration_state WHERE integration_id = 'tx' AND effective_rate_milli_per_sec < 1000000`) == 1
	})
	deadline := time.Now().Add(raceTimeout)
	for b.requests() > 0 && time.Now().Before(deadline) {
		b.makeDue()
		time.Sleep(50 * time.Millisecond)
	}
	assert.Equal(t, emails, queryInt(t, b.db, `SELECT count(*) FROM message_history WHERE status = 'sent'`))
	assert.Len(t, b.transactional.received(), emails)
	assert.Empty(t, b.marketing.received(), "the fallback does not take over")
	assert.Equal(t, "closed 0", b.breaker("tx"))
	b.requireConsistent()
}

// Requirements: SEND-200.
func TestUpdateWithoutTheConnectionsKeepsThem(t *testing.T) {
	a := newSendingApplication(t, testutil.NewIntegrationTestSuite(t, appFactory))
	id := a.addIntegration("Relay", a.relay.port, "news@example.com")
	save := func(host string, connections ...int) (int, map[string]interface{}) {
		provider := a.smtpProvider(a.relay.port, "news@example.com")
		provider["smtp"].(map[string]interface{})["host"] = host
		for _, number := range connections {
			provider["smtp"].(map[string]interface{})["max_connections"] = number
		}
		return a.post("/api/workspaces.updateIntegration", map[string]interface{}{"integration_id": id, "name": "Relay", "provider": provider})
	}
	stored := func() int { return a.stored().GetIntegrationByID(id).EmailProvider.SMTP.MaxConnections }
	assert.Equal(t, 0, stored())
	for _, tt := range []struct {
		host     string
		sent     []int
		expected int
	}{{"127.0.0.1", []int{8}, 8}, {"127.0.0.1", nil, 8}, {"127.0.0.1", []int{1}, 1}, {"127.0.0.1", []int{4}, 4}, {"localhost", nil, 0}} {
		status, answer := save(tt.host, tt.sent...)
		require.Equal(t, http.StatusOK, status, answer)
		assert.Equal(t, tt.expected, stored(), "%v", tt)
	}
	status, answer := save("localhost", 26)
	assert.Equal(t, http.StatusBadRequest, status)
	assert.Contains(t, answer["error"], "max_connections must be between 1 and 25")
}
