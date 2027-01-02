//go:build integration

package integration

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/repository"
	"github.com/Notifuse/notifuse/internal/service/sending"
)

func (b *sendingBench) setCaps(id string, day, month int64) {
	b.integration(id, func(i *domain.Integration) { i.Sending = &domain.IntegrationSending{Cap24h: day, CapMonth: month} })
}

func (b *sendingBench) counted() int {
	b.t.Helper()
	return queryInt(b.t, b.db, `SELECT COALESCE(sum(counted_sends), 0) FROM integration_cap_buckets WHERE integration_id = 'tx'`)
}

// lastMonth is an hour of the month before, more than a day ago, that the purge of the counters keeps.
const lastMonth = `GREATEST(date_trunc('month', clock_timestamp(), 'UTC') - INTERVAL '3 days', date_trunc('hour', clock_timestamp(), 'UTC') - INTERVAL '31 days')`

// Requirements: SEND-041, SEND-042, SEND-101, SEND-132, SEND-133.
func TestCapStopsChainsAndNotForcedEmails(t *testing.T) {
	for name, tt := range map[string]struct {
		day, month int64
		// before is where the emails sent earlier are counted.
		before string
		resume func(b *sendingBench)
	}{
		"24 hours, once they are over": {day: 5, before: `date_trunc('hour', clock_timestamp(), 'UTC') - INTERVAL '24 hours'`, resume: func(b *sendingBench) {
			mustExec(b.t, b.db, `UPDATE integration_cap_buckets SET bucket_start = bucket_start - INTERVAL '25 hours' WHERE bucket_start > clock_timestamp() - INTERVAL '25 hours'`)
		}},
		"24 hours, once the cap is raised": {day: 5, before: `date_trunc('hour', clock_timestamp(), 'UTC')`, resume: func(b *sendingBench) { b.setCaps("tx", 50, 0) }},
		"month, once the cap is raised":    {month: 5, before: `date_trunc('month', clock_timestamp(), 'UTC')`, resume: func(b *sendingBench) { b.setCaps("tx", 0, 50) }},
	} {
		t.Run(name, func(t *testing.T) {
			b := newSendingBench(t)
			b.addNotification("order")
			b.setCaps("tx", tt.day, tt.month)
			mustExec(t, b.db, `INSERT INTO integration_cap_buckets VALUES ('tx', `+tt.before+`, 3), ('tx', `+lastMonth+`, 100)`)
			const emails, left, slots = 6, 2, 1
			b.sendMany(emails)
			forced := b.send(order("forced@example.test", ""))
			mustExec(t, b.db, `UPDATE send_requests SET forced_integration_id = 'tx', eligible_at = eligible_at + INTERVAL '1 hour' WHERE id = $1`, forced)
			b.withConnections(slots)
			b.start(sending.WorkerConfig{})
			b.eventually("the cap stops the integration", func() bool { return b.counted() >= 103+left })
			// The email that was leaving when the server read the count can pass the cap.
			b.never("the cap is passed by more than what was in flight", func() bool { return len(b.transactional.received()) > left+slots })
			passed := len(b.transactional.received())
			assert.GreaterOrEqual(t, passed, left)
			assert.Equal(t, emails+1-passed, b.requests())

			b.makeDue()
			mustExec(t, b.system, `UPDATE workspace_work SET tx_next_due_at = NOW(), general_next_due_at = NOW()`)
			b.eventually("a forced email leaves all the same", func() bool { return b.status(forced) == "sent" })
			b.never("the others follow it", func() bool { return b.requests() != emails-passed })
			assert.Equal(t, 103+passed+1, b.counted(), "and it counts")

			tt.resume(b)
			// A new server: this one keeps what it read for a while.
			b.start(sending.WorkerConfig{})
			mustExec(t, b.system, `UPDATE workspace_work SET tx_next_due_at = NOW(), general_next_due_at = NOW()`)
			b.eventually("the others leave", func() bool { return b.requests() == 0 })
			assert.Equal(t, 103+emails+1, b.counted())
			b.requireConsistent()
		})
	}
}

// Requirements: SEND-101, SEND-132.
func TestTwoServersPassACapByTheirEmailsInFlight(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	const servers, slots, limit, emails = 2, 3, 4, 20
	b.setCaps("tx", limit, 0)
	b.sendMany(emails)
	inFlight := newRendezvous(t, "the emails of both servers", servers*slots)
	b.transactional.onMessage(func(relayMessage) string { inFlight.meet(); return "250 queued" })
	for range servers {
		b.withConnections(slots)
		b.start(sending.WorkerConfig{})
	}
	inFlight.wait()
	b.eventually("nothing is in flight any more", func() bool {
		return b.counted() >= servers*slots && queryInt(t, b.db, `SELECT count(*) FROM send_requests WHERE status = 'claimed'`) == 0
	})
	sent := len(b.transactional.received())
	b.never("more emails leave", func() bool { return len(b.transactional.received()) != sent })
	// An email leaves only while fewer than the cap are counted: what passes it was in flight.
	assert.Greater(t, sent, limit, "the servers did not know about each other")
	assert.Less(t, sent, limit+servers*slots)
	assert.Equal(t, sent, b.counted())
	assert.Equal(t, emails-sent, b.requests())
	b.requireConsistent()
}

// Requirements: SEND-111, SEND-171.
func TestLockedCounterStillRecordsTheAcceptance(t *testing.T) {
	const lockCounter = `SELECT 1 FROM integration_cap_buckets WHERE integration_id = 'tx' FOR UPDATE`
	for name, lock := range map[string]string{
		"the counter": lockCounter,
		"the state":   `SELECT 1 FROM integration_state WHERE integration_id = 'tx' FOR UPDATE`,
	} {
		t.Run(name, func(t *testing.T) {
			b := newSendingBench(t)
			b.addNotification("order")
			// An acceptance has something to write in the state: it ends a series of failures.
			b.setState("tx", `cb_consecutive_failures = 1`)
			mustExec(t, b.db, `INSERT INTO integration_cap_buckets VALUES ('tx', date_trunc('hour', clock_timestamp(), 'UTC'), 0)`)
			const emails = domain.MaxSMTPConnections
			ids := b.sendMany(emails)
			inFlight := newRendezvous(t, "every slot", emails+1)
			b.transactional.onMessage(func(relayMessage) string { inFlight.meet(); return "250 queued" })
			b.withConnections(emails)
			b.start(sending.WorkerConfig{})
			b.eventually("every email reaches the provider", func() bool { return len(b.transactional.received()) == emails })
			release := b.holdLock(lock)
			inFlight.meet()
			b.waitForLockWaiters(1)
			b.eventually("every email is recorded", func() bool { return b.requests() == 0 })
			release()
			for _, id := range ids {
				assert.Equal(t, "sent", b.status(id))
			}
			assert.Len(t, b.transactional.received(), emails)
			assert.Equal(t, 0, b.counted(), "none could be counted")
			assert.Equal(t, emails, queryInt(t, b.db, `SELECT count(DISTINCT payload->>'message_id') FROM outbox WHERE payload->>'event' = 'sent'`), "their effects are not lost")
			b.requireConsistent()
		})
	}
	t.Run("the counter, with no time left", func(t *testing.T) {
		b := newSendingBench(t)
		b.addNotification("order")
		mustExec(t, b.db, `INSERT INTO integration_cap_buckets VALUES ('tx', date_trunc('hour', clock_timestamp(), 'UTC'), 0)`)
		id := b.send(order("ada@example.test", ""))
		claim := b.claimOrder()
		release := b.holdLock(lockCounter)
		reached := false
		repository.SetSendingHooks(&repository.SendingHooks{BeforeOptionalAnswer: func(ctx context.Context, _ string) {
			// Less than the wait for a lock: trying to count would lose the acceptance.
			deadline, bounded := ctx.Deadline()
			assert.True(t, bounded)
			time.Sleep(time.Until(deadline) - 250*time.Millisecond)
			reached = true
		}})
		b.run(claim)
		require.True(t, reached)
		assert.Equal(t, "sent", b.status(id))
		assert.Equal(t, 0, b.requests())
		release()
		assert.Equal(t, 0, b.counted())
		b.requireConsistent()
	})
}

// Requirements: SEND-041, SEND-132.
func TestAcceptanceRecordedAgainCountsOnce(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	accepted := domain.SendConclusion{Status: domain.MessageStatusSent, IntegrationID: "tx"}
	record := func(claim domain.SendClaim) {
		require.NoError(t, b.repo.Conclude(context.Background(), b.id, claim, accepted, nil))
	}

	// The answer of the first commit was lost.
	twice := b.send(order("ada@example.test", ""))
	claim := b.claimOrder()
	record(claim)
	record(claim)
	assert.Equal(t, "sent", b.status(twice))
	assert.Equal(t, 1, b.counted())

	// Another server took the email over meanwhile.
	late := b.send(order("grace@example.test", ""))
	claim = b.claimOrder()
	b.endLease(late)
	next := b.claimOrder()
	record(claim)
	assert.Equal(t, "sent", b.status(late))
	assert.Equal(t, 1, b.counted(), "an acceptance learned late is recorded, and not counted")
	assert.Equal(t, 1, b.requests(), "the other attempt still holds it")
	b.run(next)
	assert.Equal(t, 0, b.requests())
	assert.Empty(t, b.transactional.received(), "it finds the acceptance and sends nothing")
	b.requireConsistent()
}

func TestLastPlacesBeforeACapGoToTransactionalEmails(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	b.sendMany(4)
	mustExec(t, b.db, `UPDATE send_requests SET role = 'marketing', priority = 1 WHERE id IN (SELECT id FROM send_requests ORDER BY id LIMIT 3)`)
	mustExec(t, b.db, `UPDATE send_requests SET priority = 2 WHERE role = 'transactional'`)
	chain := domain.SendChainClaim{Length: 1, Starts: []int{0}}
	query := domain.SendClaimQuery{IntegrationID: "tx", Limit: 4, CountedLimit: 2, Chains: map[domain.SendRole]domain.SendChainClaim{
		domain.SendRoleTransactional: chain, domain.SendRoleMarketing: chain,
	}}
	var due domain.SendClaimable
	_, err := b.repo.Claim(context.Background(), b.id, query, func(found domain.SendClaimable) domain.SendClaimVerdict {
		due = found
		return domain.SendClaimVerdict{}
	})
	require.NoError(t, err)
	assert.Equal(t, []int{1, 1}, []int{due.Transactional, due.Marketing})
}
