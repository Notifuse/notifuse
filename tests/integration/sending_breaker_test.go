//go:build integration

package integration

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/repository"
	"github.com/Notifuse/notifuse/internal/service/sending"
	"github.com/Notifuse/notifuse/internal/service/sending/decision"
)

// claimProbe takes the email that tests a stopped integration, which serves both roles.
func (b *sendingBench) claimProbe(integrationID string) []domain.SendClaim {
	b.t.Helper()
	claims, err := b.repo.Claim(context.Background(), b.id, domain.SendClaimQuery{IntegrationID: integrationID, Limit: 1, CountedLimit: 1, Probe: true, Chains: map[domain.SendRole]domain.SendChainClaim{
		domain.SendRoleTransactional: {Length: 1, Starts: []int{0}}, domain.SendRoleMarketing: {Length: 1, Starts: []int{0}},
	}}, func(due domain.SendClaimable) domain.SendClaimVerdict {
		return domain.SendClaimVerdict{State: decision.StartProbe(due.State), Transactional: due.Transactional, Marketing: due.Marketing, Probe: true}
	})
	require.NoError(b.t, err)
	return claims
}

// Requirements: SEND-038.
func TestFifthFailureStopsEveryServer(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	const failures = 5
	ids := b.sendMany(failures + 3)
	var calls atomic.Int32
	inFlight := newRendezvous(t, "the emails of both servers", failures+1)
	opened := newBarrier(t, "the email that leaves before the breaker opens")
	b.transactional.onMailFrom(func() string {
		n := calls.Add(1)
		if n > failures+1 {
			return "250 ok"
		}
		inFlight.meet()
		if n <= failures {
			return refusedByTheRelay
		}
		opened.hold()
		return "250 ok"
	})
	// Neither server can hold six emails alone.
	b.withConnections(3)
	for range 2 {
		b.start(sending.WorkerConfig{})
	}
	opened.wait()
	b.eventually("the breaker opens", func() bool { return b.breaker("tx") == "open 5" })
	opened.open()
	b.eventually("the email in flight leaves", func() bool {
		return queryInt(t, b.db, `SELECT count(*) FROM message_history WHERE status = 'sent'`) == 1
	})
	b.makeDue()
	b.never("a server still sends", func() bool { return calls.Load() != failures+1 || b.breaker("tx") != "open 5" })
	assert.Equal(t, len(ids)-1, b.requests())
	assert.Equal(t, 1, queryInt(t, b.db, `SELECT count(*) FROM integration_state WHERE cb_open_until BETWEEN clock_timestamp() + INTERVAL '30 seconds' AND clock_timestamp() + INTERVAL '61 seconds'`))
	b.requireConsistent()
}

// Requirements: SEND-039.
func TestOpenBreakerClosesThroughTheWorker(t *testing.T) {
	for name, withFallback := range map[string]bool{"alone": false, "with a healthy fallback": true} {
		t.Run(name, func(t *testing.T) {
			b := newSendingBench(t)
			b.addNotification("order")
			if withFallback {
				b.addFallback("backup", domain.SendRoleTransactional)
				// It was added before the integration it backs up.
				b.change(func(w *domain.Workspace) { slices.Reverse(w.Integrations) })
			}
			b.setState("tx", breakerProbable)
			// One email is enough: there may be no other one for long.
			b.send(order("ada@example.test", ""))
			b.start(sending.WorkerConfig{})
			b.eventually("the email leaves", func() bool { return b.requests() == 0 })
			assert.Equal(t, "closed 0", b.breaker("tx"), "it tested the integration, which starts again")
			b.send(order("grace@example.test", ""))
			b.eventually("the integration serves the next one", func() bool { return b.requests() == 0 })
			assert.Len(t, b.transactional.received(), 2)
			b.requireConsistent()
		})
	}
}

// Requirements: SEND-112.
func TestProbePrefersPinnedThenMarketingEmails(t *testing.T) {
	prepare := func(b *sendingBench) (code, call, marketing, pinned string) {
		b.addNotification("order")
		code, call = b.send(order("code@example.test", "")), b.send(order("call@example.test", ""))
		marketing, pinned = b.send(order("marketing@example.test", "")), b.send(order("pinned@example.test", ""))
		mustExec(b.t, b.db, `UPDATE send_requests SET priority = CASE id WHEN $1 THEN 1 WHEN $2 THEN 2 WHEN $3 THEN 3 ELSE 1 END,
			role = CASE id WHEN $3 THEN 'marketing' ELSE 'transactional' END, pinned_integration_id = CASE id WHEN $4 THEN 'tx' END`, code, call, marketing, pinned)
		return code, call, marketing, pinned
	}
	t.Run("in order", func(t *testing.T) {
		b := newSendingBench(t)
		code, call, marketing, pinned := prepare(b)
		for _, want := range []string{pinned, marketing, call, code} {
			claims := b.claimProbe("tx")
			require.Len(t, claims, 1)
			assert.Equal(t, want, claims[0].Request.ID)
			assert.True(t, claims[0].Probe)
		}
	})
	t.Run("while a fallback serves the urgent one", func(t *testing.T) {
		b := newSendingBench(t)
		code, call, marketing, pinned := prepare(b)
		mustExec(t, b.db, `UPDATE send_requests SET eligible_at = clock_timestamp() + INTERVAL '1 hour' WHERE id = ANY(ARRAY[$1, $2])`, marketing, pinned)
		backup := b.addFallback("backup", domain.SendRoleTransactional)
		testing := newBarrier(t, "the email that tests the integration")
		b.transactional.onMailFrom(func() string { testing.hold(); return "250 ok" })
		b.setState("tx", breakerProbable)
		b.start(sending.WorkerConfig{})
		testing.wait()
		b.eventually("the code leaves by the fallback", func() bool { return b.status(code) == "sent" })
		assert.Equal(t, "pending", b.status(call))
		require.Len(t, backup.received(), 1)
		assert.Equal(t, []string{"code@example.test"}, backup.received()[0].Recipients)
		testing.open()
		b.eventually("the test succeeds", func() bool { return b.status(call) == "sent" })
		assert.Equal(t, "closed 0", b.breaker("tx"))
	})
}

// Requirements: SEND-039, SEND-099.
func TestTwoServersTakeOneProbe(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	b.sendMany(2)
	b.setState("tx", breakerProbable)
	// Both servers chose an email before either of them reads the breaker under lock.
	chosen := newRendezvous(t, "the two claims", 2)
	var claims atomic.Int32
	repository.SetSendingHooks(&repository.SendingHooks{BeforeTokens: func(context.Context, string) {
		if claims.Add(1) <= 2 {
			chosen.meet()
		}
	}})
	testing := newBarrier(t, "the email that tests the integration")
	b.transactional.onMailFrom(func() string { testing.hold(); return "250 ok" })
	for range 2 {
		b.start(sending.WorkerConfig{})
	}
	testing.wait()
	chosen.wait()
	b.never("a second email or token is taken", func() bool {
		return queryInt(t, b.db, `SELECT count(*) FROM send_requests WHERE status = 'claimed'`) != 1 ||
			queryInt(t, b.db, `SELECT tokens_milli FROM integration_state WHERE integration_id = 'tx'`) != 999_000
	})
	assert.Equal(t, "probing 5", b.breaker("tx"))
	testing.open()
	b.eventually("both leave", func() bool { return b.requests() == 0 })
	assert.Equal(t, "closed 0", b.breaker("tx"))
	b.requireConsistent()
}

// Requirements: SEND-099.
func TestOldProbeDoesNotCloseTheBreaker(t *testing.T) {
	for reply, want := range map[string]string{"250 ok": "sent", refusedByTheRelay: "pending"} {
		t.Run(want, func(t *testing.T) {
			b := newSendingBench(t)
			b.addNotification("order")
			id := b.send(order("ada@example.test", ""))
			b.setState("tx", breakerProbable)
			claims := b.claimProbe("tx")
			require.Len(t, claims, 1)
			testing := newBarrier(t, "the email that tests the integration")
			b.transactional.onMailFrom(func() string { testing.hold(); return reply })
			attempt := inBackground(t, "the first test", func() { b.run(claims[0]) })
			testing.wait()
			// Another email got the right to test it meanwhile.
			mustExec(t, b.db, `UPDATE integration_state SET cb_probe_token = $1, cb_probe_until = clock_timestamp() + INTERVAL '80 seconds'`, uuid.NewString())
			before := queryString(t, b.db, `SELECT to_jsonb(s)::text FROM integration_state s`)
			testing.open()
			attempt()
			assert.Equal(t, want, b.status(id))
			assert.Equal(t, before, queryString(t, b.db, `SELECT to_jsonb(s)::text FROM integration_state s`), "its answer says nothing any more")
			b.requireConsistent()
		})
	}
}

// Requirements: SEND-039, SEND-096, SEND-130.
func TestRefusedProbeReopensAndNeutralProbeWaits(t *testing.T) {
	for name, tt := range map[string]struct {
		mailFrom, rcptTo string
		breaker, status  string
	}{
		"the account is refused":       {mailFrom: "530 5.7.0 authentication required", breaker: "open 5", status: "pending"},
		"the relay closes":             {mailFrom: refusedByTheRelay, breaker: "open 5", status: "pending"},
		"the rate is refused":          {mailFrom: slowDown, breaker: "probing 5", status: "pending"},
		"the recipient has to wait":    {rcptTo: "450 4.2.0 greylisted, come back later", breaker: "probing 5", status: "pending"},
		"the recipient does not exist": {rcptTo: refusedForGood, breaker: "probing 5", status: "failed:recipient_refused"},
		"the quota is used up":         {mailFrom: quotaUsed, breaker: "probing 5", status: "pending"},
	} {
		t.Run(name, func(t *testing.T) {
			b := newSendingBench(t)
			b.addNotification("order")
			id := b.send(order("ada@example.test", ""))
			b.setState("tx", breakerProbable)
			claims := b.claimProbe("tx")
			require.Len(t, claims, 1)
			if tt.mailFrom != "" {
				b.transactional.onMailFrom(func() string { return tt.mailFrom })
			}
			if tt.rcptTo != "" {
				b.transactional.onRecipient(func() string { return tt.rcptTo })
			}
			b.run(claims[0])
			assert.Equal(t, tt.breaker, b.breaker("tx"))
			assert.Equal(t, tt.status, b.status(id))
			reduced := queryInt(t, b.db, `SELECT count(*) FROM integration_state WHERE rate_reduced_at IS NOT NULL`)
			suspended := queryInt(t, b.db, `SELECT count(*) FROM integration_state WHERE quota_suspended_until > clock_timestamp()`)
			assert.Equal(t, tt.mailFrom == slowDown, reduced == 1)
			assert.Equal(t, tt.mailFrom == quotaUsed, suspended == 1)
			b.requireConsistent()

			// The next test comes with the end of the lease, unless the quota still stops it.
			b.transactional.onMailFrom(nil)
			b.transactional.onRecipient(nil)
			next := b.send(order("grace@example.test", ""))
			mustExec(t, b.db, `UPDATE integration_state SET cb_probe_until = clock_timestamp() - INTERVAL '1 second' WHERE cb_state = 'probing'`)
			b.start(sending.WorkerConfig{})
			if tt.breaker == "open 5" || tt.mailFrom == quotaUsed {
				b.never("an email leaves by a stopped integration", func() bool { return b.status(next) != "pending" })
				return
			}
			b.eventually("another email tests it", func() bool { return b.status(next) == "sent" })
			assert.Equal(t, "closed 0", b.breaker("tx"))
		})
	}
}

// Requirements: SEND-008, SEND-128.
func TestPinnedRefusalWaitsItsBackoff(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	backup := b.addFallback("backup", domain.SendRoleTransactional)
	id := b.ambiguousOrder("order-1")
	var calls atomic.Int32
	b.transactional.onMailFrom(func() string { calls.Add(1); return refusedByTheRelay })
	b.start(sending.WorkerConfig{})
	b.eventually("the second attempt is refused", func() bool {
		return b.request(id) == "retry place 0 attempts 2 pinned tx for transient_error"
	})
	assert.Equal(t, 1, queryInt(t, b.db, `SELECT count(*) FROM send_requests WHERE eligible_at > clock_timestamp() + INTERVAL '30 seconds'`))
	b.never("the email is tried again too soon", func() bool { return calls.Load() != 1 })
	assert.Empty(t, backup.received())
	b.requireConsistent()
}

// Requirements: SEND-096, SEND-099.
func TestUnknownRefusalIsNotAmbiguous(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	b.addFallback("backup", domain.SendRoleTransactional)
	b.answerWith(func(domain.SendEmailProviderRequest) error {
		return &domain.SendAttemptError{Phase: domain.AttemptPhaseRefused, Target: domain.RefusalTargetUnknown, Code: 404}
	})
	id := b.send(order("ada@example.test", ""))
	b.attempt()
	assert.Equal(t, "retry place 0 attempts 1 pinned - for transient_error", b.request(id))
	assert.Equal(t, 1, queryInt(t, b.db, `SELECT count(*) FROM send_requests WHERE eligible_at > clock_timestamp() + INTERVAL '10 seconds'`))
	assert.Equal(t, 0, queryInt(t, b.db, `SELECT count(*) FROM message_history WHERE ambiguous_seen`))
	assert.Equal(t, "closed 0", b.breaker("tx"))
	b.requireConsistent()
}

// Requirements: SEND-100, SEND-171.
func TestQuotaRefusalWaitsForItsSuspension(t *testing.T) {
	const lockState = `SELECT 1 FROM integration_state WHERE integration_id = 'tx' FOR UPDATE`
	suspended := func(b *sendingBench) int {
		return queryInt(b.t, b.db, `SELECT count(*) FROM integration_state WHERE quota_suspended_until > clock_timestamp() + INTERVAL '59 minutes'`)
	}
	refused := func(t *testing.T) (b *sendingBench, id string, release, attempt func()) {
		b = newSendingBench(t)
		b.addNotification("order")
		b.transactional.onMailFrom(func() string { return quotaUsed })
		id = b.send(order("ada@example.test", ""))
		claim := b.claimOrder()
		release = b.holdLock(lockState)
		attempt = inBackground(t, "the attempt", func() { b.run(claim) })
		b.waitForLockWaiters(1)
		return b, id, release, attempt
	}
	t.Run("a short lock", func(t *testing.T) {
		b, id, release, attempt := refused(t)
		time.Sleep(700 * time.Millisecond) // several tries give up meanwhile
		assert.Equal(t, 1, queryInt(t, b.db, `SELECT count(*) FROM send_requests WHERE status = 'claimed'`), "the refusal is not written without the suspension")
		release()
		attempt()
		assert.Equal(t, 1, suspended(b))
		assert.Equal(t, "retry place 0 attempts 0 pinned - for daily_quota", b.request(id))
		b.requireConsistent()
	})
	t.Run("a long lock", func(t *testing.T) {
		b, id, release, attempt := refused(t)
		attempt()
		release()
		assert.Equal(t, 0, suspended(b))
		assert.Equal(t, 1, queryInt(t, b.db, `SELECT count(*) FROM send_requests WHERE status = 'claimed'`))
		b.transactional.onMailFrom(nil)
		b.endLease(id)
		again := b.attempt()
		assert.Equal(t, 2, again.Request.Attempts, "the lost refusal costs an attempt")
		assert.Equal(t, "sent", b.status(id))
		assert.Len(t, b.transactional.received(), 1)
		assert.Equal(t, 0, queryInt(t, b.db, `SELECT count(*) FROM message_history WHERE ambiguous_seen`))
		b.requireConsistent()
	})
}

// Requirements: SEND-006, SEND-034, SEND-100.
func TestQuotaRefusalSuspendsAndUsesTheFallback(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	backup := b.addFallback("backup", domain.SendRoleTransactional)
	chain := b.sendMany(2)
	pinned, forced := b.send(order("pinned@example.test", "")), b.send(order("forced@example.test", ""))
	mustExec(t, b.db, `UPDATE send_requests SET pinned_integration_id = CASE id WHEN $1 THEN 'tx' END, forced_integration_id = CASE id WHEN $2 THEN 'tx' END,
		eligible_at = eligible_at + INTERVAL '1 hour' * (id = ANY(ARRAY[$1, $2]))::int`, pinned, forced)

	// The two emails are refused together. The one that announces the longest pause is written first.
	pauses := map[string]time.Duration{"contact-0@example.test": 3 * time.Hour, "contact-1@example.test": time.Hour}
	refused := newRendezvous(t, "both refusals", 2)
	real := b.attempts
	b.answerWith(func(request domain.SendEmailProviderRequest) error {
		refused.meet()
		return &domain.SendAttemptError{Phase: domain.AttemptPhaseRefused, Target: domain.RefusalTargetDailyQuota, RetryAfter: pauses[request.To]}
	})
	claims, err := b.repo.Claim(context.Background(), b.id, claimFor(domain.SendRoleTransactional, "tx", 2), grantAll)
	require.NoError(t, err)
	require.Len(t, claims, 2)
	longest := make(chan struct{})
	sending.SetAttemptHooks(&sending.AttemptHooks{AfterTransmit: func(_ context.Context, id string) {
		if id != chain[0] {
			<-longest
		}
	}})
	var attempts sync.WaitGroup
	for _, claim := range claims {
		attempts.Add(1)
		go func() {
			defer attempts.Done()
			b.run(claim)
			if claim.Request.ID == chain[0] {
				close(longest)
			}
		}()
	}
	attempts.Wait()
	sending.SetAttemptHooks(nil)
	assert.Equal(t, 1, queryInt(t, b.db, `SELECT count(*) FROM integration_state WHERE quota_suspended_until > clock_timestamp() + INTERVAL '2 hours'`), "a shorter pause does not shorten the first")
	for _, id := range chain {
		assert.Equal(t, "retry place 0 attempts 0 pinned - for daily_quota", b.request(id))
	}

	b.attempts = real
	b.makeDue()
	worker := b.start(sending.WorkerConfig{})
	b.eventually("the fallback sends them", func() bool { return len(backup.received()) == 2 && b.requests() == 2 })
	b.never("the others leave before the quota is back", func() bool { return b.requests() != 2 })
	mustExec(t, b.db, `UPDATE integration_state SET quota_suspended_until = clock_timestamp() - INTERVAL '1 second'`)
	b.lookAgain(worker)
	b.eventually("the quota is back", func() bool { return b.requests() == 0 })
	assert.Len(t, b.transactional.received(), 2)
	b.requireConsistent()
}
