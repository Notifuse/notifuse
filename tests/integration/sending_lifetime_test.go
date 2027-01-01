//go:build integration

package integration

import (
	"context"
	"fmt"
	"regexp"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service/sending"
)

// requestLifetimes are how long the emails of each source can wait.
func (b *sendingBench) requestLifetimes() []string {
	b.t.Helper()
	return queryStrings(b.t, b.db, `SELECT source_kind || ' ' || EXTRACT(EPOCH FROM expires_at - created_at)::bigint * INTERVAL '1 second' FROM send_requests ORDER BY 1`)
}

// Requirements: SEND-007.
func TestEachSourceGivesItsLifetime(t *testing.T) {
	t.Run("direct emails", func(t *testing.T) {
		b := newSendingBench(t)
		for _, source := range b.sources(b.admission) {
			require.NoError(t, source.ask(), source.name)
		}
		assert.Equal(t, []string{"auth_hook 00:15:00", "automation 144:00:00", "double_optin 24:00:00", "smtp_relay 24:00:00", "transactional 24:00:00"}, b.requestLifetimes())
	})
	t.Run("broadcast", func(t *testing.T) {
		b := newBroadcastBench(t)
		b.started(1, testBroadcast{})
		b.moveBroadcasts()
		assert.Equal(t, []string{"broadcast 144:00:00"}, b.requestLifetimes())
	})
	t.Run("set on the notification", func(t *testing.T) {
		b := newSendingBench(t)
		b.addNotification("order")
		for seconds, want := range map[int]int{119: 86_400, 120: 120, 518_400: 518_400, 518_401: 86_400} {
			mustExec(t, b.db, `UPDATE transactional_notifications SET validity_duration = $1`, seconds)
			id := b.send(order("ada@example.test", ""))
			assert.Equal(t, want, queryInt(t, b.db, `SELECT EXTRACT(EPOCH FROM expires_at - created_at)::bigint FROM send_requests WHERE id = $1`, id), "%d seconds", seconds)
		}
	})
}

// A provider that refuses for its rate for ever, even at the lowest one: the email waits for it at no cost,
// does not go to the fallback, and ends at its deadline.
//
// Requirements: SEND-002, SEND-006, SEND-164.
func TestEndlessRateRefusalExpiresWithoutTheFallback(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	backup := b.addFallback("backup", domain.SendRoleTransactional)
	calls := &callsInOrder{}
	b.transactional.onMailFrom(calls.reply("tx", slowDown, slowDown, slowDown, slowDown, slowDown, slowDown, slowDown, slowDown, slowDown, slowDown))
	id := b.send(order("ada@example.test", ""))
	const refusals = 10
	require.Greater(t, refusals, queryInt(t, b.db, `SELECT max_attempts FROM send_requests`), "more than its attempts")
	b.setState("tx", `effective_rate_milli_per_sec = 100`)
	for range refusals {
		b.setState("tx", `rate_reduced_at = clock_timestamp() - INTERVAL '2 seconds'`)
		b.run(b.claimFrom("tx", "tx", "backup"))
		require.Equal(t, "retry place 0 attempts 0 pinned - for rate_limit", b.request(id))
		b.makeDue()
	}
	assert.Len(t, calls.list(), refusals)
	assert.Equal(t, 100, queryInt(t, b.db, `SELECT effective_rate_milli_per_sec FROM integration_state WHERE integration_id = 'tx'`), "the rate is at its floor")

	b.setState("tx", `tokens_milli = 0, tokens_updated_at = clock_timestamp()`)
	b.start(sending.WorkerConfig{SweepInterval: 50 * time.Millisecond})
	b.never("the fallback takes it", func() bool { return len(backup.received()) > 0 || b.status(id) != "pending" })
	mustExec(t, b.db, `UPDATE send_requests SET expires_at = clock_timestamp()`)
	b.eventually("the email expires", func() bool { return b.status(id) == "expired:expired" })
	assert.Empty(t, b.transactional.received())
	assert.Empty(t, backup.received())
	b.requireConsistent()
}

// The deadline comes while the provider has the email: the call goes to its end, and its answer counts.
//
// Requirements: SEND-116.
func TestDeadlineReachedDuringTheCallKeepsSent(t *testing.T) {
	for name, frozen := range map[string]bool{"a slow provider": false, "a server frozen past its lease": true} {
		t.Run(name, func(t *testing.T) {
			b := newSendingBench(t)
			b.addNotification("order")
			id := b.send(order("ada@example.test", ""))
			answering := newBarrier(t, "the provider has the email")
			b.transactional.onMessage(func(relayMessage) string { answering.hold(); return "250 queued" })
			attempt := inBackground(t, "the attempt", func() { b.attempt() })
			answering.wait()
			mustExec(t, b.db, `UPDATE send_requests SET expires_at = clock_timestamp() - INTERVAL '1 second'`)
			want := "pending"
			if frozen {
				b.endLease(id)
				want = "expired:expired"
			}
			b.sweep()
			assert.Equal(t, want, b.status(id))
			answering.open()
			attempt()
			assert.Equal(t, "sent", b.status(id))
			if !frozen {
				assert.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM outbox WHERE payload->>'event' = 'expired'`), "nobody is told that it expired")
			}
			assert.Len(t, b.transactional.received(), 1)
			assert.Zero(t, b.requests())
			b.requireConsistent()
		})
	}
}

// crashHolders ends the lease of every claimed email, as the fall of the server that holds them does.
func (b *sendingBench) crashHolders() {
	b.t.Helper()
	mustExec(b.t, b.db, `UPDATE send_requests SET lease_until = clock_timestamp() - INTERVAL '1 second' WHERE status = 'claimed'`)
}

// claimTogether takes up to limit emails at once, and returns them by their ids.
func (b *sendingBench) claimTogether(limit int) map[string]domain.SendClaim {
	b.t.Helper()
	claims, err := b.repo.Claim(context.Background(), b.id, claimFor(domain.SendRoleTransactional, "tx", limit), grantAll)
	require.NoError(b.t, err)
	held := map[string]domain.SendClaim{}
	for _, claim := range claims {
		held[claim.Request.ID] = claim
	}
	return held
}

// Requirements: SEND-004, SEND-008, SEND-117.
func TestEmailThatCrashesTheServerFailsAfterItsAttempts(t *testing.T) {
	const attempts = 8
	t.Run("the others leave once they are apart", func(t *testing.T) {
		b := newSendingBench(t)
		b.addNotification("order")
		ids := b.sendMany(3)
		faulty := ids[0]
		for i := range attempts {
			held := b.claimTogether(len(ids))
			require.Equal(t, i+1, held[faulty].Request.Attempts)
			for id, claim := range held {
				if i > 0 && id != faulty {
					b.run(claim)
				}
			}
			b.sweep()
			require.Equal(t, "pending", b.status(faulty), "a server still holds it")
			b.crashHolders()
		}
		assert.Empty(t, b.claimTogether(len(ids)), "it has no attempt left")
		b.sweep()
		assert.Equal(t, "failed:max_attempts_exhausted", b.status(faulty))
		for _, id := range ids[1:] {
			assert.Equal(t, "sent", b.status(id))
		}
		assert.Len(t, b.transactional.received(), len(ids)-1)
		b.requireConsistent()
	})
	t.Run("a healthy one held with it each time can be sent again", func(t *testing.T) {
		b := newSendingBench(t)
		b.addNotification("order")
		ids := b.sendMany(2)
		for range attempts {
			for _, id := range ids {
				require.Equal(t, "pending", b.status(id))
			}
			require.Len(t, b.claimTogether(len(ids)), len(ids))
			b.crashHolders()
			b.sweep()
		}
		for _, id := range ids {
			assert.Equal(t, "failed:max_attempts_exhausted", b.status(id))
		}
		healthy := ids[1]
		result, err := b.admission.Relaunch(context.Background(), b.id, healthy)
		require.NoError(t, err)
		assert.Equal(t, healthy, result.MessageID)
		b.attempt()
		assert.Equal(t, "sent", b.status(healthy))
		assert.Len(t, b.transactional.received(), 1)
		b.requireConsistent()
	})
}

// Requirements: SEND-008.
func TestRelaunchGivesEveryAttemptBack(t *testing.T) {
	for source, attempts := range map[domain.SendSource]int{domain.SendSourceTransactional: 8, domain.SendSourceAuthHook: 5} {
		t.Run(string(source), func(t *testing.T) {
			b := newSendingBench(t)
			b.addNotification("order")
			b.transactional.onRecipient(func() string { return "450 4.2.0 greylisted, come back later" })
			send := order("ada@example.test", "")
			send.Source = source
			id := b.send(send)
			for range 2 {
				for i := range attempts {
					require.Equal(t, "pending", b.status(id))
					require.Equal(t, i+1, b.attempt().Request.Attempts)
					b.makeDue()
				}
				require.Equal(t, "failed:max_attempts_exhausted", b.status(id))
				_, err := b.admission.Relaunch(context.Background(), b.id, id)
				require.NoError(t, err)
				require.Equal(t, "queued place 0 attempts 0 pinned - for -", b.request(id))
			}
			b.requireConsistent()
		})
	}
}

// Requirements: SEND-008.
func TestRetryFollowsTheDelayOfTheProvider(t *testing.T) {
	for name, tt := range map[string]struct {
		asked           time.Duration
		atLeast, atMost string
	}{
		"a delay":  {asked: 17 * time.Minute, atLeast: "16 minutes 50 seconds", atMost: "17 minutes"},
		"no delay": {atLeast: "20 seconds", atMost: "45 seconds"},
	} {
		t.Run(name, func(t *testing.T) {
			b := newSendingBench(t)
			b.addNotification("order")
			b.answerWith(func(domain.SendEmailProviderRequest) error {
				return &domain.SendAttemptError{Phase: domain.AttemptPhaseRefused, Target: domain.RefusalTargetLocal, Code: 450, RetryAfter: tt.asked}
			})
			b.send(order("ada@example.test", ""))
			b.attempt()
			assert.Equal(t, "true", queryString(t, b.db, `SELECT (eligible_at BETWEEN clock_timestamp() + $1::interval AND clock_timestamp() + $2::interval)::text FROM send_requests`, tt.atLeast, tt.atMost))
		})
	}
}

// Requirements: SEND-005.
func TestDatabaseAwayDuringBuildIsRetried(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	id := b.send(order("ada@example.test", ""))
	claim := b.claimOrder()
	release := b.holdLock(`LOCK TABLE send_request_inputs IN ACCESS EXCLUSIVE MODE`)
	attempt := inBackground(t, "the attempt", func() { b.run(claim) })
	b.waitForLockWaiters(1)
	attempt()
	release()
	assert.Equal(t, "retry place 0 attempts 1 pinned - for transient_error", b.request(id))
	assert.Empty(t, b.transactional.received())
	b.requireConsistent()

	b.makeDue()
	b.attempt()
	assert.Equal(t, "sent", b.status(id))
	assert.Len(t, b.transactional.received(), 1)
	b.requireConsistent()
}

// The provider took the email, then the server fell and the provider stopped: nothing says that the email
// left, so the fallback sends it too.
//
// Requirements: SEND-114.
func TestCrashThenProviderStoppedSendsOnceByTheFallback(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	backup := b.addFallback("backup", domain.SendRoleTransactional)
	id := b.send(order("ada@example.test", ""))
	answered := newBarrier(t, "the answer of the provider")
	sending.SetAttemptHooks(&sending.AttemptHooks{AfterTransmit: answered.hook})
	attempt := inBackground(t, "the first attempt", func() { b.attempt() })
	answered.wait()
	b.endLease(id)
	b.setState("tx", breakerOpen)
	b.start(sending.WorkerConfig{})
	b.eventually("the fallback sends it", func() bool { return b.status(id) == "sent" })
	assert.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM message_history WHERE ambiguous_seen`))

	answered.open()
	attempt()
	assert.Equal(t, "sent", b.status(id))
	b.never("it leaves again", func() bool { return len(b.transactional.received()) != 1 || len(backup.received()) != 1 })
	b.requireConsistent()
}

// The provider took the first email, but its server fell before it wrote anything: the next call with the
// key is not told, and both emails end as sent when the first answer is known at last.
//
// Requirements: SEND-045, SEND-134, SEND-135.
func TestNewCallAfterACrashIsNotToldOfADuplicate(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	first := b.send(order("ada@example.test", "order-1"))
	mustExec(t, b.db, `UPDATE send_requests SET max_attempts = 1`)
	answered := newBarrier(t, "the answer of the provider")
	sending.SetAttemptHooks(&sending.AttemptHooks{AfterTransmit: answered.hook})
	attempt := inBackground(t, "the first attempt", func() { b.attempt() })
	answered.wait()
	b.endLease(first)
	b.sweep()
	require.Equal(t, "failed:max_attempts_exhausted", b.status(first))

	second, err := b.admission.Send(context.Background(), order("ada@example.test", "order-1"))
	require.NoError(t, err)
	assert.Equal(t, domain.DirectSendResult{MessageID: second.MessageID, Status: domain.MessageStatusPending}, second, "neither known nor a possible duplicate")
	assert.NotEqual(t, first, second.MessageID)
	b.attempt()
	assert.Equal(t, "sent", b.status(second.MessageID))
	assert.Len(t, b.transactional.received(), 2)

	answered.open()
	attempt()
	assert.Equal(t, "sent", b.status(first))
	b.requireKeyTaken("order-1")
	assert.Len(t, b.transactional.received(), 2)
	b.requireConsistent()
}

// requireKeyTaken checks that a call with a key writes nothing.
func (b *sendingBench) requireKeyTaken(key string) {
	b.t.Helper()
	before := queryInt(b.t, b.db, `SELECT count(*) FROM message_history`)
	result, err := b.admission.Send(context.Background(), order("ada@example.test", key))
	require.NoError(b.t, err)
	assert.True(b.t, result.AlreadyKnown)
	assert.Equal(b.t, "sent", b.status(result.MessageID))
	assert.Zero(b.t, b.requests())
	assert.Equal(b.t, before, queryInt(b.t, b.db, `SELECT count(*) FROM message_history`))
}

// Requirements: SEND-045, SEND-135.
func TestLateAcceptanceOfAFailedEmailTakesItsKeyBack(t *testing.T) {
	t.Run("before another call", func(t *testing.T) {
		b := newSendingBench(t)
		b.addNotification("order")
		id := b.failedOrder("order-1")
		require.NoError(t, b.learnAcceptance(id))
		assert.Equal(t, id, b.send(order("ada@example.test", "order-1")))
		b.requireKeyTaken("order-1")
		assert.Len(t, b.transactional.received(), 1)
	})
	for name, sentFirst := range map[string]bool{"while the new email waits": false, "once the new email left": true} {
		t.Run(name, func(t *testing.T) {
			b := newSendingBench(t)
			b.addNotification("order")
			first := b.failedOrder("order-1")
			second, err := b.admission.Send(context.Background(), order("ada@example.test", "order-1"))
			require.NoError(t, err)
			assert.True(t, second.PossibleDuplicate, "the answer to the first email was lost")
			if sentFirst {
				b.attempt()
				require.Equal(t, "sent", b.status(second.MessageID))
			}
			require.NoError(t, b.learnAcceptance(first))
			assert.Equal(t, "sent", b.status(first))
			if !sentFirst {
				require.Equal(t, "pending", b.status(second.MessageID))
				b.attempt()
			}
			assert.Equal(t, "sent", b.status(second.MessageID))
			b.requireKeyTaken("order-1")
			assert.Len(t, b.transactional.received(), 2, "one email for each call")
			b.requireConsistent()
		})
	}
}

// breakerClosed is an integration that works, whatever failed before.
const breakerClosed = `cb_state = 'closed', cb_consecutive_failures = 0, cb_open_until = NULL`

// Requirements: SEND-003.
func TestProofOfAcceptanceEndsAnEmailAsSent(t *testing.T) {
	proofs := map[string]func(*sendingBench, string){
		"open":  func(b *sendingBench, id string) { b.open(id) },
		"click": func(b *sendingBench, id string) { b.click(id, shopLink, true) },
		"unsubscribe": func(b *sendingBench, id string) {
			_, err := b.repo.Unsubscribe(context.Background(), b.id, domain.SendUnsubscribe{MessageID: id, Address: "ada@example.test"})
			require.NoError(b.t, err)
		},
	}
	for _, kind := range []domain.SendReturnKind{domain.SendReturnKindDelivered, domain.SendReturnKindHardBounce, domain.SendReturnKindSoftBounce, domain.SendReturnKindComplaint} {
		proofs[string(kind)] = func(b *sendingBench, id string) { b.apply(returned(kind, id)) }
	}
	for _, status := range []string{"failed:max_attempts_exhausted", "expired:expired"} {
		t.Run(status, func(t *testing.T) {
			b := newSendingBench(t)
			b.addNotification("order")
			// Every email first: a bounce stops the next ones to the same address.
			ids := map[string]string{}
			for name := range proofs {
				b.setState("tx", breakerClosed) // each lost answer counts as a failure
				if status == "expired:expired" {
					ids[name] = b.ambiguousOrder(name)
					mustExec(t, b.db, `UPDATE send_requests SET expires_at = clock_timestamp() - INTERVAL '1 second'`)
					b.sweep()
				} else {
					ids[name] = b.failedOrder(name)
				}
				require.Equal(t, status, b.status(ids[name]))
			}
			for name, prove := range proofs {
				prove(b, ids[name])
				assert.Equal(t, "sent", b.status(ids[name]), name)
			}
			assert.Zero(t, b.requests())
			b.requireConsistent()
		})
	}
}

// An email valid for two minutes, that nobody could send during most of them: too little time is left for a
// call to the provider.
//
// Requirements: SEND-163.
func TestShortLivedEmailExpiresWhenItsTurnIsLost(t *testing.T) {
	const lost = 91 * time.Second // longer than a lease
	for _, cause := range []string{"its server fell", "its announcement was lost"} {
		t.Run(cause, func(t *testing.T) {
			b := newSendingBench(t)
			b.addNotification("order")
			mustExec(t, b.db, `UPDATE transactional_notifications SET validity_duration = 120`)
			result, err := b.newAdmission(b.builder, lostHints{}, false).Send(context.Background(), order("ada@example.test", ""))
			require.NoError(t, err)
			if cause == "its server fell" {
				b.claimOrder()
			}
			mustExec(t, b.db, `UPDATE send_requests SET created_at = created_at - $1::interval, eligible_at = eligible_at - $1::interval, claimed_at = claimed_at - $1::interval,
				lease_until = lease_until - $1::interval, expires_at = expires_at - $1::interval`, fmt.Sprintf("%d seconds", int(lost.Seconds())))
			require.Equal(t, 1, queryInt(t, b.db, `SELECT count(*) FROM send_requests WHERE expires_at > clock_timestamp()`), "its deadline is still to come")
			b.start(sending.WorkerConfig{})
			b.eventually("the email expires", func() bool { return b.status(result.MessageID) == "expired:expired" })
			assert.Empty(t, b.transactional.received())
			b.requireConsistent()
		})
	}
}

var relayedMessageID = regexp.MustCompile(`(?mi)^Message-ID:\s*(<[^>]+>)`)

// Requirements: SEND-172.
func TestRetryKeepsTheMessageIDOfTheEmail(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	b.ambiguousOrder("order-1")
	b.attempt()
	b.send(order("ada@example.test", "order-2"))
	b.attempt()
	var headers []string
	for _, message := range b.transactional.received() {
		header := relayedMessageID.FindStringSubmatch(message.Data)
		require.NotNil(t, header)
		headers = append(headers, header[1])
	}
	require.Len(t, headers, 3)
	assert.Equal(t, headers[0], headers[1], "the same email, sent twice")
	assert.NotEqual(t, headers[0], headers[2], "another email")
}
