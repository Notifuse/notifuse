//go:build integration

package integration

import (
	"context"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service/sending"
)

// quotaGone is a daily quota that comes back in an hour.
const quotaGone = `quota_suspended_until = clock_timestamp() + INTERVAL '1 hour'`

// claimTwo takes the next two transactional emails of "tx".
func (b *sendingBench) claimTwo() []domain.SendClaim {
	b.t.Helper()
	claims, err := b.repo.Claim(context.Background(), b.id, claimFor(domain.SendRoleTransactional, "tx", 2), grantAll)
	require.NoError(b.t, err)
	require.Len(b.t, claims, 2)
	return claims
}

// runOnceBuilt runs attempts one after the other. change happens in each of them once its email is
// built, before the last check.
func (b *sendingBench) runOnceBuilt(claims []domain.SendClaim, change func()) {
	b.t.Helper()
	built := 0
	sending.SetAttemptHooks(&sending.AttemptHooks{BeforeAuthorize: func(context.Context, string) {
		built++
		change()
	}})
	for _, claim := range claims {
		b.run(claim)
	}
	sending.SetAttemptHooks(nil)
	require.Equal(b.t, len(claims), built, "every email was built")
}

// loseTemplates makes the build of every email fail as a database that is away does, until restore.
func (b *sendingBench) loseTemplates() (restore func()) {
	b.t.Helper()
	mustExec(b.t, b.db, `ALTER TABLE templates RENAME TO templates_away`)
	return func() {
		b.t.Helper()
		mustExec(b.t, b.db, `ALTER TABLE templates_away RENAME TO templates`)
	}
}

// Requirements: SEND-006, SEND-099, SEND-100.
func TestIntegrationStoppedDuringBuildDoesNotSend(t *testing.T) {
	for name, tt := range map[string]struct{ state, reason string }{
		"its breaker opens":          {breakerOpen, "circuit_open"},
		"another email tests it":     {`cb_state = 'probing', cb_consecutive_failures = 5, cb_probe_token = gen_random_uuid(), cb_probe_until = clock_timestamp() + INTERVAL '80 seconds'`, "circuit_open"},
		"its daily quota is used up": {quotaGone, "daily_quota"},
	} {
		t.Run(name, func(t *testing.T) {
			b := newSendingBench(t)
			b.addNotification("order")
			backup := b.addFallback("backup", domain.SendRoleTransactional)
			ids := b.sendMany(2)
			free, pinned := ids[0], ids[1]
			mustExec(t, b.db, `UPDATE send_requests SET pinned_integration_id = 'tx' WHERE id = $1`, pinned)
			b.runOnceBuilt(b.claimTwo(), func() { b.setState("tx", tt.state) })
			assert.Empty(t, b.transactional.received())
			assert.Equal(t, "retry place 0 attempts 0 pinned - for "+tt.reason, b.request(free))
			assert.Equal(t, "retry place 0 attempts 0 pinned tx for "+tt.reason, b.request(pinned))

			worker := b.start(sending.WorkerConfig{})
			b.eventually("the fallback takes the email that is free", func() bool { return b.status(free) == "sent" })
			b.never("the other one leaves by a stopped integration", func() bool { return b.status(pinned) != "pending" || len(b.transactional.received()) > 0 })
			assert.Len(t, backup.received(), 1)
			b.setState("tx", breakerProbable+`, quota_suspended_until = NULL`)
			b.lookAgain(worker)
			b.eventually("the integration is back", func() bool { return b.status(pinned) == "sent" })
			assert.Len(t, b.transactional.received(), 1)
			assert.Len(t, backup.received(), 1)
			b.requireConsistent()
		})
	}
}

// Requirements: SEND-098.
func TestIntegrationDeletedDuringBuildDoesNotSend(t *testing.T) {
	remove := func(b *sendingBench) func() {
		return func() {
			b.change(func(w *domain.Workspace) {
				w.Integrations = slices.DeleteFunc(w.Integrations, func(i domain.Integration) bool { return i.ID == "tx" })
			})
		}
	}
	t.Run("with a fallback", func(t *testing.T) {
		b := newSendingBench(t)
		b.addNotification("order")
		backup := b.addFallback("backup", domain.SendRoleTransactional)
		free := b.send(order("ada@example.test", ""))
		b.runOnceBuilt([]domain.SendClaim{b.claimOrder()}, remove(b))
		assert.Equal(t, "retry place 0 attempts 0 pinned - for -", b.request(free))
		b.start(sending.WorkerConfig{})
		b.eventually("the fallback sends it", func() bool { return b.status(free) == "sent" })
		assert.Len(t, backup.received(), 1)
		assert.Empty(t, b.transactional.received())
		b.requireConsistent()
	})
	for name, route := range map[string]string{
		"alone":  `UPDATE send_requests SET status = status`,
		"pinned": `UPDATE send_requests SET pinned_integration_id = 'tx'`,
		"forced": `UPDATE send_requests SET forced_integration_id = 'tx'`,
	} {
		t.Run(name, func(t *testing.T) {
			b := newSendingBench(t)
			b.addNotification("order")
			if name != "alone" {
				b.addFallback("backup", domain.SendRoleTransactional)
			}
			id := b.send(order("ada@example.test", ""))
			mustExec(t, b.db, route)
			b.runOnceBuilt([]domain.SendClaim{b.claimOrder()}, remove(b))
			assert.Empty(t, b.transactional.received())
			assert.Equal(t, "failed:integration_deleted", b.status(id))
			b.requireConsistent()
		})
	}
}

// Only a failure of the provider moves an email to the next one, or counts against it.
//
// Requirements: SEND-096, SEND-099.
func TestRefusalWithoutProviderFailureStaysAtItsProvider(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	backup := b.addFallback("backup", domain.SendRoleTransactional)
	b.setState("tx", `cb_consecutive_failures = 4`) // one more would stop it
	worker := b.start(sending.WorkerConfig{})
	stays := func(what string) {
		t.Helper()
		assert.Equal(t, "closed 4", b.breaker("tx"), what)
		assert.Empty(t, backup.received(), what)
	}

	b.transactional.onRecipient(func() string { return refusedForGood })
	unknown := b.send(order("nobody@example.test", ""))
	b.lookAgain(worker)
	b.eventually("the address is refused", func() bool { return b.status(unknown) == "failed:recipient_refused" })
	stays("an address that does not exist")

	b.transactional.onRecipient(nil)
	b.transactional.onMailFrom(func() string { return slowDown })
	id := b.send(order("ada@example.test", ""))
	b.lookAgain(worker)
	b.eventually("the rate is refused", func() bool { return b.request(id) == "retry place 0 attempts 0 pinned - for rate_limit" })
	stays("a refusal of the rate")

	b.transactional.onMailFrom(nil)
	b.transactional.onRecipient(func() string { return "450 4.2.0 greylisted, come back later" })
	b.makeDue()
	b.lookAgain(worker)
	b.eventually("the recipient has to wait", func() bool { return b.request(id) == "retry place 0 attempts 1 pinned - for transient_error" })
	stays("a recipient that has to wait")

	b.transactional.onRecipient(nil)
	restore := b.loseTemplates()
	b.makeDue()
	b.lookAgain(worker)
	b.eventually("the email cannot be built", func() bool { return b.request(id) == "retry place 0 attempts 2 pinned - for transient_error" })
	restore()
	stays("a failure on our side")

	// An empty bucket is a matter of seconds: the email waits for its token.
	b.setState("tx", `tokens_milli = 0, tokens_updated_at = clock_timestamp(), effective_rate_milli_per_sec = 100, rate_reduced_at = clock_timestamp()`)
	b.makeDue()
	b.lookAgain(worker)
	b.never("it leaves without a token", func() bool { return b.status(id) != "pending" })
	stays("an empty bucket")
	b.setState("tx", `tokens_milli = 1000`)
	b.lookAgain(worker)
	b.eventually("its provider takes it", func() bool { return b.status(id) == "sent" })
	assert.Len(t, b.transactional.received(), 1)
	assert.Empty(t, backup.received())
	b.requireConsistent()
}

// Requirements: SEND-099.
func TestBreakerOpeningDuringABroadcastLeavesItRunning(t *testing.T) {
	b := newBroadcastBench(t)
	const failures, readers = 5, 7
	id := b.created(readers, testBroadcast{})
	var calls atomic.Int32
	b.marketing.onMailFrom(func() string { calls.Add(1); return refusedByTheRelay })
	b.start(sending.WorkerConfig{})
	b.eventually("the breaker opens", func() bool { return b.breaker("mkt") == "open 5" })
	b.moveBroadcasts()
	b.never("the broadcast stops, or its emails go on", func() bool {
		return b.broadcastField(id, "status || COALESCE(pause_cause, '')") != "processing" || calls.Load() != failures
	})
	b.marketing.onMailFrom(nil)
	b.setState("mkt", breakerProbable)
	b.finishBroadcast(id)
	assert.Equal(t, "processed", b.broadcastField(id, "status"))
	assert.Len(t, b.marketing.received(), readers)
	b.requireConsistent()
}

// Requirements: SEND-038.
func TestLostAnswersInARowStopTheIntegration(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	b.sendMany(10)
	b.transactional.onMessage(answers(""))
	for range 4 {
		b.attempt()
	}
	require.Equal(t, "closed 4", b.breaker("tx"))
	b.transactional.onMessage(nil)
	b.attempt()
	require.Equal(t, "closed 0", b.breaker("tx"), "an acceptance starts the series over")
	b.transactional.onMessage(answers(""))
	for range 4 {
		b.attempt()
	}
	require.Equal(t, "closed 4", b.breaker("tx"))
	b.attempt()
	assert.Equal(t, "open 5", b.breaker("tx"))
	b.requireConsistent()
}

// Requirements: SEND-040.
func TestRateRefusalNeverGoesBelowTheFloor(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	b.transactional.onMailFrom(func() string { return slowDown })
	for name, tt := range map[string]struct{ perMinute, rate, once, twice int }{
		"near the floor":          {perMinute: 60_000, rate: 150, once: 100, twice: 100},
		"above the floor":         {perMinute: 60_000, rate: 400, once: 200, twice: 100},
		"with a setting below it": {perMinute: 5, rate: 83, once: 83, twice: 83},
	} {
		b.setRate("tx", tt.perMinute)
		b.setState("tx", fmt.Sprintf(`effective_rate_milli_per_sec = %d`, tt.rate))
		b.sendMany(2)
		for _, want := range []int{tt.once, tt.twice} {
			b.setState("tx", `rate_reduced_at = clock_timestamp() - INTERVAL '2 seconds'`)
			b.attempt()
			assert.Equal(t, want, queryInt(t, b.db, `SELECT effective_rate_milli_per_sec FROM integration_state WHERE integration_id = 'tx'`), name)
		}
	}
}

// Requirements: SEND-041.
func TestCapCountsEverySourceThenTheFallbackTakesOver(t *testing.T) {
	const limit = 3
	for name, caps := range map[string][2]int64{"24 hours": {limit, 0}, "month": {0, limit}} {
		t.Run(name, func(t *testing.T) {
			b := newSendingBench(t)
			b.addNotification("order")
			b.addTemplate("letter", domain.TemplateCategoryMarketing, `Hello`)
			b.addAutomation(domain.TemplateCategoryMarketing, emailStep("mail", ""))
			backup := b.addFallback("backup", domain.SendRoleTransactional)
			b.change(func(w *domain.Workspace) {
				w.Settings.MarketingEmailProviderID, w.Settings.MarketingFallbackIDs = "tx", []string{"backup"}
			})
			b.setCaps("tx", caps[0], caps[1])

			b.enrol(b.addContact("ada@example.test", "Ada"), "mail")
			b.tick(b.newExecutor(b.admission))
			b.send(order("grace@example.test", ""))
			b.addSubscribers("news", 1)
			b.addBroadcast(testBroadcast{})
			worker := b.start(sending.WorkerConfig{})
			b.lookAgain(worker)
			b.eventually("one email of each source leaves", func() bool { return len(b.transactional.received()) == limit && b.requests() == 0 })
			assert.Equal(t, limit, b.counted())
			assert.Empty(t, backup.received())

			// Both roles go on by the fallback.
			b.send(order("alan@example.test", ""))
			b.addBroadcast(testBroadcast{id: "second"})
			b.lookAgain(worker)
			b.eventually("the fallback takes over", func() bool { return len(backup.received()) == 2 && b.requests() == 0 })
			assert.Len(t, b.transactional.received(), limit)
			assert.Equal(t, limit, b.counted())
			b.requireConsistent()
		})
	}
}

// A cap is shared by the roles that share an integration: only a second integration keeps them apart.
//
// Requirements: SEND-042, SEND-158.
func TestMarketingAtItsCapHoldsTheTransactionalEmailsItSharesWith(t *testing.T) {
	for name, marketing := range map[string]string{"one integration": "tx", "two integrations": "mkt"} {
		t.Run(name, func(t *testing.T) {
			b := newBroadcastBench(t)
			b.addNotification("order")
			b.change(func(w *domain.Workspace) { w.Settings.MarketingEmailProviderID = marketing })
			const limit = 2
			b.setCaps(marketing, limit, 0)
			b.addSubscribers("news", limit)
			b.addBroadcast(testBroadcast{})
			worker := b.start(sending.WorkerConfig{})
			b.lookAgain(worker)
			b.eventually("the broadcast uses up the cap", func() bool {
				return queryInt(t, b.db, `SELECT COALESCE(sum(counted_sends), 0) FROM integration_cap_buckets WHERE integration_id = $1`, marketing) == limit
			})
			id := b.send(order("ada@example.test", ""))
			b.lookAgain(worker)
			if marketing == "mkt" {
				b.eventually("the email leaves by its own integration", func() bool { return b.status(id) == "sent" })
				return
			}
			b.never("the email leaves", func() bool { return b.status(id) != "pending" })

			// The same server: a raised cap needs no new count.
			b.setCaps("tx", 50, 0)
			raised := time.Now()
			b.lookAgain(worker)
			b.eventually("the raised cap lets it leave", func() bool { return b.status(id) == "sent" })
			assert.Less(t, time.Since(raised), 10*time.Second)
			b.requireConsistent()
		})
	}
}

// Requirements: SEND-043.
func TestMarketingChainAlertWaitsAQuarterOfAnHour(t *testing.T) {
	b := newSendingBench(t)
	owners := &toldOwners{}
	b.owners = owners
	b.setState("mkt", breakerOpen)
	alerts := sending.NewChainAlerts(b.repo, b.workspaces)
	run := func() {
		t.Helper()
		_, err := alerts.Run(context.Background(), b.id)
		require.NoError(t, err)
		b.applyEffects()
	}
	run()
	b.downFor(domain.SendRoleMarketing, 14)
	run()
	_, told := owners.seen()
	require.Empty(t, told)
	b.downFor(domain.SendRoleMarketing, 2)
	run()
	_, told = owners.seen()
	assert.Equal(t, []domain.SendRole{domain.SendRoleMarketing}, told)
}

// Requirements: SEND-037, SEND-097.
func TestEmailWhoseSenderWasRemovedFailsWithoutAReplacement(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	b.addAutomation(domain.TemplateCategoryMarketing, emailStep("mail", ""))
	b.enrol(b.addContact("ada@example.test", "Ada"), "mail")
	b.tick(b.newExecutor(b.admission))
	automated := b.journeyEmail()
	asked := b.send(order("grace@example.test", ""))
	for _, id := range []string{"tx", "mkt"} {
		b.integration(id, func(i *domain.Integration) {
			i.EmailProvider.Senders = []domain.EmailSender{{ID: "other", Email: "news@acme.test", Name: "News", IsDefault: true}}
		})
	}
	worker := b.start(sending.WorkerConfig{})
	b.lookAgain(worker)
	b.eventually("both fail", func() bool {
		return b.status(automated) == "failed:sender_removed" && b.status(asked) == "failed:sender_removed"
	})
	assert.Empty(t, b.transactional.received())
	assert.Empty(t, b.marketing.received())
	b.requireConsistent()
}

// Requirements: SEND-095, SEND-128.
func TestAmbiguousEmailAtTheCapExpiresWhileAFallbackIsFree(t *testing.T) {
	expire := `UPDATE send_requests SET expires_at = clock_timestamp() - INTERVAL '1 second' WHERE id = $1`
	t.Run("direct", func(t *testing.T) {
		b := newSendingBench(t)
		b.addNotification("order")
		backup := b.addFallback("backup", domain.SendRoleTransactional)
		id := b.ambiguousOrder("order-1")
		b.setCaps("tx", 1, 0)
		mustExec(t, b.db, `INSERT INTO integration_cap_buckets VALUES ('tx', date_trunc('hour', clock_timestamp(), 'UTC'), 1)`)
		free := b.send(order("grace@example.test", ""))
		b.start(sending.WorkerConfig{SweepInterval: 50 * time.Millisecond})
		b.eventually("the fallback serves the others", func() bool { return b.status(free) == "sent" })
		b.never("the ambiguous email leaves", func() bool { return b.status(id) != "pending" })
		mustExec(t, b.db, expire, id)
		b.eventually("it expires", func() bool { return b.status(id) == "expired:expired" })
		assert.Len(t, b.transactional.received(), 1)
		assert.Len(t, backup.received(), 1)
		b.requireConsistent()
	})
	t.Run("broadcast, sent again", func(t *testing.T) {
		b := newBroadcastBench(t)
		spare := b.addFallback("spare", domain.SendRoleMarketing)
		id := b.created(1, testBroadcast{})
		b.marketing.onMessage(answers(""))
		claim := b.claimLetter()
		b.run(claim)
		b.marketing.onMessage(nil)
		b.setCaps("mkt", 1, 0)
		mustExec(t, b.db, `INSERT INTO integration_cap_buckets VALUES ('mkt', date_trunc('hour', clock_timestamp(), 'UTC'), 1)`)
		mustExec(t, b.db, expire, claim.Request.ID)
		b.finishBroadcast(id)
		require.Equal(t, "expired:expired", b.status(claim.Request.ID))
		require.NoError(t, b.control.Relaunch(context.Background(), b.id, id))
		b.moveBroadcasts()
		worker := b.start(sending.WorkerConfig{})
		b.lookAgain(worker)
		b.never("it leaves by the fallback", func() bool { return b.status(claim.Request.ID) != "pending" })
		b.setCaps("mkt", 50, 0)
		b.finishBroadcast(id)
		assert.Equal(t, "sent", b.status(claim.Request.ID))
		assert.Len(t, b.marketing.received(), 2)
		assert.Empty(t, spare.received())
		b.requireConsistent()
	})
}

// An email that passed its last check leaves by the integration it was checked for: only the ones
// after it follow the new chain.
//
// Requirements: SEND-129.
func TestChainChangeDuringSendKeepsTheEmailThatIsLeaving(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	ids := b.sendMany(2)
	leaving := newBarrier(t, "the call to the provider")
	sending.SetAttemptHooks(&sending.AttemptHooks{BeforeTransmit: leaving.hook})
	claim := b.claimOrder()
	attempt := inBackground(t, "the attempt", func() { b.run(claim) })
	leaving.wait()
	b.change(func(w *domain.Workspace) { w.Settings.TransactionalEmailProviderID = "mkt" })
	leaving.open()
	attempt()
	b.start(sending.WorkerConfig{})
	b.eventually("both leave", func() bool { return b.requests() == 0 })
	for _, id := range ids {
		want := "sent mkt"
		if id == claim.Request.ID {
			want = "sent tx"
		}
		assert.Equal(t, want, queryString(t, b.db, `SELECT status || ' ' || integration_id FROM message_history WHERE id = $1`, id))
	}
	require.Len(t, b.transactional.received(), 1)
	assert.Contains(t, b.transactional.received()[0].Data, "hello@acme.test")
	assert.Len(t, b.marketing.received(), 1)
	b.requireConsistent()
}

// Requirements: SEND-130.
func TestProbeThatProvesNothingStopsTheIntegrationForItsLease(t *testing.T) {
	for name, build := range map[string]bool{"its answer is lost": false, "it cannot be built": true} {
		t.Run(name, func(t *testing.T) {
			b := newSendingBench(t)
			b.addNotification("order")
			b.send(order("ada@example.test", ""))
			b.setState("tx", breakerProbable)
			claims := b.claimProbe("tx")
			require.Len(t, claims, 1)
			restore := func() {}
			if build {
				restore = b.loseTemplates()
			} else {
				b.transactional.onMessage(answers(""))
			}
			b.run(claims[0])
			restore()
			b.transactional.onMessage(nil)
			assert.Equal(t, "probing 5", b.breaker("tx"))
			assert.Equal(t, 1, queryInt(t, b.db, `SELECT count(*) FROM integration_state WHERE cb_probe_until BETWEEN clock_timestamp() + INTERVAL '60 seconds' AND clock_timestamp() + INTERVAL '90 seconds'`))

			next := b.send(order("grace@example.test", ""))
			worker := b.start(sending.WorkerConfig{})
			b.never("an email leaves before the end of the lease", func() bool { return b.status(next) != "pending" })
			mustExec(t, b.db, `UPDATE integration_state SET cb_probe_until = clock_timestamp() - INTERVAL '1 second'`)
			b.lookAgain(worker)
			b.eventually("another email tests it", func() bool { return b.status(next) == "sent" })
			assert.Equal(t, "closed 0", b.breaker("tx"))
			b.requireConsistent()
		})
	}
}

// Requirements: SEND-145.
func TestTestSendLeavesTheRateAndTheCapsAlone(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	b.setCaps("tx", 1, 1)
	b.setState("tx", `tokens_milli = 0, cb_consecutive_failures = 2`)
	mustExec(t, b.db, `INSERT INTO integration_cap_buckets VALUES ('tx', date_trunc('hour', clock_timestamp(), 'UTC'), 1)`)
	limits := func() []string {
		return queryStrings(t, b.db, `SELECT to_jsonb(s)::text FROM integration_state s UNION ALL SELECT to_jsonb(c)::text FROM integration_cap_buckets c`)
	}
	before := limits()
	message := testSent(b.addContact("ada@example.test", "Ada"))
	require.NoError(t, b.repo.RecordTestSend(context.Background(), b.id, "key", "tx", message))
	assert.Equal(t, "sent", b.status(message.ID))
	assert.Equal(t, before, limits())
}

// The lost answer ties the email to its integration, not to its server.
//
// Requirements: SEND-170.
func TestRelayChangedAfterALostAnswerSendsTheEmailOnceMore(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	backup := b.addFallback("backup", domain.SendRoleTransactional)
	id := b.ambiguousOrder("order-1")
	moved := newSendingRelay(t)
	b.integration("tx", func(i *domain.Integration) {
		i.EmailProvider.SMTP = &domain.SMTPSettings{Host: "localhost", Port: moved.port}
	})
	b.start(sending.WorkerConfig{})
	b.eventually("the email leaves", func() bool { return b.status(id) == "sent" })
	b.never("it leaves again", func() bool { return len(moved.received()) != 1 })
	assert.Len(t, b.transactional.received(), 1, "the one whose answer was lost")
	assert.Empty(t, backup.received())
	b.requireConsistent()
}

// Requirements: SEND-171.
func TestLockedStateKeepsTheOutcomeAndNotTheSeries(t *testing.T) {
	for name, tt := range map[string]struct{ reply, want string }{
		"accepted":    {"250 queued", "sent false"},
		"answer lost": {"", "pending true"},
	} {
		t.Run(name, func(t *testing.T) {
			b := newSendingBench(t)
			b.addNotification("order")
			id := b.send(order("ada@example.test", ""))
			b.setState("tx", `cb_consecutive_failures = 4`)
			b.transactional.onMessage(answers(tt.reply))
			claim := b.claimOrder()
			release := b.holdLock(`SELECT 1 FROM integration_state WHERE integration_id = 'tx' FOR UPDATE`)
			attempt := inBackground(t, "the attempt", func() { b.run(claim) })
			b.waitForLockWaiters(1)
			attempt()
			assert.Equal(t, tt.want, queryString(t, b.db, `SELECT status || ' ' || ambiguous_seen FROM message_history WHERE id = $1`, id), "it is recorded while the lock is held")
			release()
			assert.Equal(t, "closed 4", b.breaker("tx"))
			assert.Zero(t, b.counted())
			b.requireConsistent()
		})
	}
}
