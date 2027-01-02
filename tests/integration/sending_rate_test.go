//go:build integration

package integration

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/repository"
	"github.com/Notifuse/notifuse/internal/service/sending"
)

const (
	slowDown  = "451 4.7.1 too many messages, slow down"
	quotaUsed = "452 4.5.3 daily quota exceeded"
)

// scriptedTransport answers in place of a provider, with answers an SMTP relay cannot give.
type scriptedTransport struct {
	sending.Transport
	answer func(request domain.SendEmailProviderRequest) error
}

func (s scriptedTransport) Transmit(_ context.Context, request domain.SendEmailProviderRequest) error {
	return s.answer(request)
}

func (b *sendingBench) answerWith(answer func(request domain.SendEmailProviderRequest) error) {
	b.attempts = sending.NewAttempts(b.repo, b.builder, scriptedTransport{b.builder, answer}, b.workspaces, b.log, sendingSecret)
}

func (b *sendingBench) setRate(id string, perMinute int) {
	b.integration(id, func(i *domain.Integration) { i.EmailProvider.RateLimitPerMinute = perMinute })
}

// sendMany asks for emails to as many contacts, and returns their ids.
func (b *sendingBench) sendMany(count int) []string {
	b.t.Helper()
	ids := make([]string, count)
	for i := range ids {
		ids[i] = b.send(order(fmt.Sprintf("contact-%d@example.test", i), ""))
	}
	return ids
}

// rendezvous makes callers wait for each other, until enough of them came.
type rendezvous struct {
	t     *testing.T
	what  string
	count int

	mu   sync.Mutex
	came int
	all  chan struct{}
}

func newRendezvous(t *testing.T, what string, count int) *rendezvous {
	return &rendezvous{t: t, what: what, count: count, all: make(chan struct{})}
}

func (r *rendezvous) meet() {
	r.mu.Lock()
	r.came++
	if r.came == r.count {
		close(r.all)
	}
	r.mu.Unlock()
	r.wait()
}

func (r *rendezvous) wait() {
	select {
	case <-r.all:
	case <-time.After(raceTimeout):
		r.t.Error("not everyone came: " + r.what)
	}
}

// Requirements: SEND-131.
func TestTwoServersShareOneRate(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	const perSecond, emails = 20, 100
	b.setRate("tx", perSecond*60)
	b.sendMany(emails)
	var mu sync.Mutex
	var times []time.Time
	b.transactional.onMailFrom(func() string {
		mu.Lock()
		defer mu.Unlock()
		times = append(times, time.Now())
		return "250 ok"
	})
	for range 2 {
		b.withConnections(10)
		b.start(sending.WorkerConfig{})
	}
	b.eventually("every email leaves", func() bool { return b.requests() == 0 })

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, times, emails)
	// One second of sending can leave at once, from a full bucket: the rest follows the rate.
	atRate := float64(emails-perSecond) / perSecond
	took := times[len(times)-1].Sub(times[0]).Seconds()
	assert.GreaterOrEqual(t, took, atRate-0.2, "the servers send more than the rate")
	assert.LessOrEqual(t, took, atRate/0.9, "the servers send less than nine tenths of the rate")
	b.requireConsistent()
}

// Requirements: SEND-131.
func TestSlowBuildsReleasedTogetherStayWithinTheSlots(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	const slots, emails = 4, 20
	b.setRate("tx", 120) // one claim at a time: they add up while the builds are slow
	b.sendMany(emails)
	var building, claims atomic.Int32
	release := make(chan struct{})
	repository.SetSendingHooks(&repository.SendingHooks{BeforeClaimCommit: func(context.Context, string) { claims.Add(1) }})
	sending.SetAttemptHooks(&sending.AttemptHooks{BeforeAuthorize: func(context.Context, string) {
		building.Add(1)
		<-release
	}})
	var calling, most atomic.Int32
	b.transactional.onMessage(func(relayMessage) string {
		now := calling.Add(1)
		for seen := most.Load(); now > seen && !most.CompareAndSwap(seen, now); seen = most.Load() {
		}
		time.Sleep(200 * time.Millisecond)
		calling.Add(-1)
		return "250 queued"
	})
	b.withConnections(slots)
	b.start(sending.WorkerConfig{})
	b.eventually("every slot holds a slow build", func() bool { return building.Load() == slots })
	assert.Greater(t, claims.Load(), int32(1), "the builds come from several claims")
	b.never("more builds than slots", func() bool { return building.Load() > slots })
	assert.Empty(t, b.transactional.received())
	close(release)
	b.eventually("they leave together", func() bool { return len(b.transactional.received()) >= slots })
	assert.LessOrEqual(t, most.Load(), int32(slots))
	assert.Greater(t, most.Load(), int32(1))
}

func TestIdleIntegrationKeepsItsTokens(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	b.setRate("mkt", 6)
	b.setState("mkt", `tokens_milli = 100, tokens_updated_at = clock_timestamp(), effective_rate_milli_per_sec = 100`)
	state := func() string {
		return queryString(t, b.db, `SELECT xmin || ' ' || tokens_milli || ' ' || tokens_updated_at FROM integration_state WHERE integration_id = 'mkt'`)
	}
	before := state()
	worker := b.start(sending.WorkerConfig{})
	for i := range 5 {
		id := b.send(order(fmt.Sprintf("contact-%d@example.test", i), ""))
		b.eventually("the other integration sends", func() bool { return b.status(id) == "sent" })
	}
	assert.Equal(t, before, state(), "a visit that sends nothing by it takes nothing")

	// An email that waits for a token does not spend it either, however often it is looked at.
	worker.Stop()
	waiting := b.send(order("waiting@example.test", ""))
	mustExec(t, b.db, `UPDATE send_requests SET forced_integration_id = 'mkt' WHERE id = $1`, waiting)
	b.setState("mkt", `tokens_milli = 0, tokens_updated_at = clock_timestamp() - INTERVAL '4 seconds'`)
	before = state()
	b.start(sending.WorkerConfig{})
	for i := range 3 {
		b.send(order(fmt.Sprintf("other-%d@example.test", i), ""))
	}
	b.eventually("the others leave", func() bool { return b.requests() == 1 })
	require.Equal(t, "pending", b.status(waiting))
	assert.Equal(t, before, state())
	b.eventually("it leaves with its token", func() bool { return b.status(waiting) == "sent" })
	assert.Equal(t, "mkt", queryString(t, b.db, `SELECT integration_id FROM message_history WHERE id = $1`, waiting))
}

// Requirements: SEND-006, SEND-040, SEND-164.
func TestRateRefusalDuringAStormHalvesOnce(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	const storm = 10
	b.sendMany(storm)
	b.transactional.onMailFrom(func() string { return slowDown })
	claims, err := b.repo.Claim(context.Background(), b.id, claimFor(domain.SendRoleTransactional, "tx", storm), grantAll)
	require.NoError(t, err)
	require.Len(t, claims, storm)
	answered := newRendezvous(t, "the answers of the provider", storm)
	sending.SetAttemptHooks(&sending.AttemptHooks{AfterTransmit: func(context.Context, string) { answered.meet() }})
	var attempts sync.WaitGroup
	for _, claim := range claims {
		attempts.Add(1)
		go func() {
			defer attempts.Done()
			b.run(claim)
		}()
	}
	attempts.Wait()
	assert.Equal(t, 500_000, queryInt(t, b.db, `SELECT effective_rate_milli_per_sec FROM integration_state WHERE integration_id = 'tx'`), "half the configured rate")
	assert.Equal(t, storm, queryInt(t, b.db, `SELECT count(*) FROM send_requests WHERE status = 'retry' AND attempts = 0 AND defer_reason = 'rate_limit' AND pinned_integration_id IS NULL AND eligible_at > clock_timestamp()`))
	assert.Equal(t, "closed 0", b.breaker("tx"))
	b.requireConsistent()

	// A second later, another refusal counts.
	mustExec(t, b.db, `UPDATE integration_state SET rate_reduced_at = rate_reduced_at - INTERVAL '2 seconds'`)
	b.makeDue()
	b.attempt()
	assert.Equal(t, 250_000, queryInt(t, b.db, `SELECT effective_rate_milli_per_sec FROM integration_state WHERE integration_id = 'tx'`))
}

// Requirements: SEND-040.
func TestRateReturnsAfterFiveQuietMinutes(t *testing.T) {
	for name, tt := range map[string]struct {
		reduced    string
		configured int
		want       int
	}{
		"not yet":                       {reduced: "4 minutes", configured: 60_000, want: 125_000},
		"five minutes later":            {reduced: "301 seconds", configured: 60_000, want: 1_000_000},
		"to a rate raised meanwhile":    {reduced: "301 seconds", configured: 120_000, want: 2_000_000},
		"a setting below the reduction": {reduced: "4 minutes", configured: 600, want: 10_000},
	} {
		t.Run(name, func(t *testing.T) {
			b := newSendingBench(t)
			b.addNotification("order")
			b.setRate("tx", tt.configured)
			b.setState("tx", `tokens_milli = 5000, tokens_updated_at = clock_timestamp(), effective_rate_milli_per_sec = 125000, rate_reduced_at = clock_timestamp() - INTERVAL '`+tt.reduced+`'`)
			id := b.send(order("ada@example.test", ""))
			b.start(sending.WorkerConfig{})
			b.eventually("the email leaves", func() bool { return b.status(id) == "sent" })
			assert.Equal(t, tt.want, queryInt(t, b.db, `SELECT effective_rate_milli_per_sec FROM integration_state WHERE integration_id = 'tx'`))
		})
	}
}

// Requirements: SEND-112, SEND-158, SEND-190.
func TestTwoServersServeBothRolesInTurn(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	b.change(func(w *domain.Workspace) { w.Settings.MarketingEmailProviderID = "tx" })
	const servers, emails = 2, 60
	b.sendMany(emails)
	mustExec(t, b.db, `UPDATE send_requests SET role = 'marketing' WHERE id IN (SELECT id FROM send_requests ORDER BY created_at DESC LIMIT $1)`, emails/3)
	// The claims of one integration follow one another: its state is locked.
	mustExec(t, b.db, `CREATE TABLE test_claims (n SERIAL PRIMARY KEY, role TEXT)`)
	mustExec(t, b.db, `CREATE FUNCTION test_claimed() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN INSERT INTO test_claims (role) VALUES (NEW.role); RETURN NEW; END $$`)
	mustExec(t, b.db, `CREATE TRIGGER test_claimed AFTER UPDATE ON send_requests FOR EACH ROW WHEN (NEW.status = 'claimed') EXECUTE FUNCTION test_claimed()`)
	// A server claims for one integration at a time: two claims that meet come from both. They
	// meet for the first half of the queue, which one server cannot serve alone.
	var meetings []*rendezvous
	for range emails / 2 / servers {
		meetings = append(meetings, newRendezvous(t, "both servers", servers))
	}
	var turn atomic.Int32
	repository.SetSendingHooks(&repository.SendingHooks{BeforeTokens: func(context.Context, string) {
		if meeting := int(turn.Add(1)-1) / servers; meeting < len(meetings) {
			meetings[meeting].meet()
		}
	}})
	for range servers {
		b.start(sending.WorkerConfig{})
	}
	b.eventually("every email leaves", func() bool { return b.requests() == 0 })

	assert.GreaterOrEqual(t, int(turn.Load()), servers*len(meetings), "the servers met all along")
	claimed := queryStrings(t, b.db, `SELECT role FROM test_claims ORDER BY n`)
	require.Len(t, claimed, emails)
	left := map[string]int{"transactional": emails - emails/3, "marketing": emails / 3}
	longest, run, previous := map[string]int{}, 0, ""
	for _, role := range claimed {
		if left["transactional"] <= 2*servers || left["marketing"] <= servers {
			break // one role has nearly nothing left: the other takes its share
		}
		left[role]--
		if role != previous {
			run = 0
		}
		run++
		previous = role
		longest[role] = max(longest[role], run)
	}
	assert.LessOrEqual(t, longest["transactional"], 2*servers)
	assert.LessOrEqual(t, longest["marketing"], servers)
	assert.Positive(t, longest["marketing"])
}

// Requirements: SEND-112, SEND-190.
func TestTransactionalHeldByAnotherServerIsClaimedNext(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	b.sendMany(3)
	mustExec(t, b.db, `UPDATE send_requests SET role = 'marketing'`)
	urgent := b.send(order("ada@example.test", ""))
	query := domain.SendClaimQuery{IntegrationID: "tx", Limit: 1, CountedLimit: 10, Chains: map[domain.SendRole]domain.SendChainClaim{
		domain.SendRoleTransactional: {Length: 1, Starts: []int{0}}, domain.SendRoleMarketing: {Length: 1, Starts: []int{0}},
	}}
	// The transactional email first, as at the start of a turn.
	oneEmail := func(due domain.SendClaimable) domain.SendClaimVerdict {
		verdict := domain.SendClaimVerdict{State: due.State, Transactional: min(due.Transactional, 1)}
		verdict.Marketing = min(1-verdict.Transactional, due.Marketing)
		return verdict
	}
	claim := func() string {
		claims, err := b.repo.Claim(context.Background(), b.id, query, oneEmail)
		require.NoError(t, err)
		require.Len(t, claims, 1)
		return claims[0].Request.ID
	}
	chosen := newBarrier(t, "the other server chose its emails")
	repository.SetSendingHooks(&repository.SendingHooks{BeforeTokens: chosen.hook})
	other := inBackground(t, "the claim of the other server", func() {
		claims, err := b.repo.Claim(context.Background(), b.id, query, func(domain.SendClaimable) domain.SendClaimVerdict { return domain.SendClaimVerdict{} })
		assert.NoError(t, err)
		assert.Empty(t, claims, "no token is left for it")
	})
	chosen.wait()
	assert.NotEqual(t, urgent, claim(), "marketing goes ahead while the other server holds the email")
	chosen.open()
	other()
	assert.Equal(t, urgent, claim())
}

// Requirements: SEND-002.
func TestBusyIntegrationDoesNotStopTheWorkspace(t *testing.T) {
	b := newSendingBench(t)
	b.sentWithEffects()
	ids := b.sendMany(4)
	late := b.send(order("late@example.test", ""))
	mustExec(t, b.db, `UPDATE send_requests SET forced_integration_id = 'gone', expires_at = clock_timestamp() - INTERVAL '1 second' WHERE id = $1`, late)

	taken := newBarrier(t, "a server took its tokens")
	repository.SetSendingHooks(&repository.SendingHooks{BeforeClaimCommit: taken.hook})
	var held []domain.SendClaim
	other := inBackground(t, "the claim of the other server", func() {
		var err error
		held, err = b.repo.Claim(context.Background(), b.id, claimFor(domain.SendRoleTransactional, "tx", 1), grantAll)
		assert.NoError(t, err)
	})
	taken.wait()
	b.start(sending.WorkerConfig{SweepInterval: 50 * time.Millisecond})
	b.waitForLockWaiters(1)
	forced := b.send(order("ada@example.test", ""))
	mustExec(t, b.db, `UPDATE send_requests SET forced_integration_id = 'mkt' WHERE id = $1`, forced)
	b.eventually("the other integration serves", func() bool { return b.status(forced) == "sent" })
	b.eventually("the effects are done", func() bool {
		return queryInt(t, b.db, `SELECT count(*) FROM contact_timeline WHERE kind = 'email.sent'`) > 0
	})
	b.eventually("the sweep goes on", func() bool { return b.status(late) == "expired:expired" })
	assert.Len(t, b.transactional.received(), 1, "only the email sent before")

	taken.open()
	other()
	require.Len(t, held, 1)
	b.run(held[0])
	for _, id := range ids {
		b.eventually("the first integration serves again", func() bool { return b.status(id) == "sent" })
	}
	b.requireConsistent()
}

// A server that freezes in the middle of a claim: PostgreSQL ends its session, and the others
// serve the integration again.
//
// Requirements: SEND-171.
func TestFrozenServerGivesTheIntegrationBack(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	ids := b.sendMany(3)
	frozen := newBarrier(t, "a server took its tokens")
	repository.SetSendingHooks(&repository.SendingHooks{BeforeClaimCommit: frozen.hook})
	other := inBackground(t, "the claim of the frozen server", func() {
		claims, err := b.repo.Claim(context.Background(), b.id, claimFor(domain.SendRoleTransactional, "tx", 2), grantAll)
		assert.Error(t, err, "its session is over")
		assert.Empty(t, claims)
	})
	frozen.wait()
	start := time.Now()
	b.start(sending.WorkerConfig{})
	for _, id := range ids {
		b.eventually("the emails leave without it", func() bool { return b.status(id) == "sent" })
	}
	assert.Greater(t, time.Since(start), 5*time.Second, "they had to wait for the end of its session")
	frozen.open()
	other()
	assert.Len(t, b.transactional.received(), len(ids))
	b.requireConsistent()
}
