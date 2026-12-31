//go:build integration

package integration

import (
	"context"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"contrib.go.opencensus.io/exporter/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service/sending"
)

// What Prometheus reads while emails wait, once they are sent, and while the database cannot be read.
//
// Requirements: SEND-182.
func TestSendingMetricsFollowTheEmails(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	metrics := sending.NewMetrics(b.repo, b.index, b.workspaces, b.log, sending.MetricsConfig{Interval: 50 * time.Millisecond, AllInterval: 100 * time.Millisecond, Timeout: 500 * time.Millisecond})
	exporter, err := prometheus.NewExporter(prometheus.Options{Namespace: "notifuse", OnError: func(err error) { t.Error(err) }})
	require.NoError(t, err)
	require.NoError(t, metrics.Start(context.Background()))
	t.Cleanup(metrics.Stop)
	scrape := func() string {
		answer := httptest.NewRecorder()
		exporter.ServeHTTP(answer, httptest.NewRequest("GET", "/metrics", nil))
		require.Equal(t, 200, answer.Code, answer.Body.String())
		assert.NotContains(t, answer.Body.String(), "example.test", "no address leaves with the metrics")
		return answer.Body.String()
	}
	shows := func(line string) {
		t.Helper()
		b.eventually(line, func() bool { return strings.Contains(scrape(), line+"\n") })
	}
	workspace := `workspace="` + b.id + `"`
	// The counters last as long as the process: an earlier run of this test counts too.
	sent := func() int {
		_, after, found := strings.Cut(scrape(), `notifuse_sending_attempts{outcome="sent",provider="smtp",role="transactional",`+workspace+`} `)
		if !found {
			return 0
		}
		value, _, _ := strings.Cut(after, "\n")
		total, err := strconv.Atoi(value)
		require.NoError(t, err)
		return total
	}
	sentBefore := sent()
	waiting := func(status, count string) string {
		return `notifuse_sending_requests{role="transactional",status="` + status + `",` + workspace + `} ` + count
	}

	shows(waiting("queued", "0"))
	b.send(order("ada@example.test", ""))
	b.send(order("bob@example.test", ""))
	shows(waiting("queued", "2"))
	mustExec(t, b.db, `UPDATE send_requests SET eligible_at = clock_timestamp() - INTERVAL '1 hour'`)
	b.eventually("the age of the first email", func() bool {
		return strings.Contains(scrape(), `notifuse_sending_oldest_due_seconds{role="transactional",`+workspace+`} 36`)
	})
	mustExec(t, b.db, `UPDATE send_requests SET status = 'paused'`)
	mustExec(t, b.system, `UPDATE workspace_work SET tx_next_due_at = NULL, general_next_due_at = NULL`)
	shows(waiting("paused", "2"))

	unlock := b.holdLock(`LOCK TABLE send_requests IN ACCESS EXCLUSIVE MODE`)
	b.eventually("the gauges are withdrawn", func() bool { return !strings.Contains(scrape(), "notifuse_sending_requests{") })
	assert.Contains(t, scrape(), `notifuse_sending_last_read_seconds{`+workspace+`}`)
	unlock()
	shows(waiting("paused", "2"))

	mustExec(t, b.db, `UPDATE send_requests SET status = 'queued'`)
	require.NoError(t, b.index.WorkAdded(context.Background(), b.id, domain.SendRoleTransactional))
	b.start(sending.WorkerConfig{})
	shows(waiting("queued", "0"))
	b.eventually("the counter of the emails sent", func() bool {
		return sent() == sentBefore+2
	})
	assert.Len(t, b.transactional.received(), 2)
}

// Requirements: SEND-182.
func TestEmailsOfAStoppedBroadcastAreNotLate(t *testing.T) {
	b := newBroadcastBench(t)
	id := b.addBroadcast(testBroadcast{})
	mustExec(t, b.db, `INSERT INTO send_requests (id, source_kind, source_id, role, commercial, priority, contact_email, status, eligible_at, expires_at, max_attempts)
		VALUES ('late', 'broadcast', $1, 'marketing', true, 5, 'ada@example.test', 'retry', now() - INTERVAL '1 hour', now() + INTERVAL '1 day', 8)`, id)
	for status, late := range map[string]bool{"processing": true, "paused": false, "failed": false} {
		mustExec(t, b.db, `UPDATE broadcasts SET status = $1`, status)
		gauges, err := b.repo.SendGauges(context.Background(), b.id)
		require.NoError(t, err)
		assert.Equal(t, late, gauges.OldestDue[domain.SendRoleMarketing] >= time.Hour, status)
		assert.EqualValues(t, 1, gauges.Requests[domain.SendRoleMarketing][domain.SendRequestStatusRetry], status)
	}
}
