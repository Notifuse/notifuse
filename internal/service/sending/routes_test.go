package sending

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

var openState = domain.IntegrationState{Breaker: domain.CircuitBreakerStateOpen, OpenUntil: time.Now().Add(time.Hour)}

func seeing(t *testing.T, queue *fakeQueue, workspace *domain.Workspace) *view {
	t.Helper()
	worker := newWorker(queue, newFakeIndex(), newFakeAttempts(true), &fakeBroadcasts{}, &fakeBatches{}, &fakeBatches{}, &fakeBatches{}, &fakePurges{}, fakeWorkspaces{}, testLogger(), WorkerConfig{})
	seen, err := worker.see(context.Background(), workspace)
	require.NoError(t, err)
	return seen
}

// Requirements: SEND-041.
func TestRequestsReachAnIntegrationFromThePlacesThatLeadToIt(t *testing.T) {
	first, second, third := emailIntegration("first", domain.EmailProviderKindSES), emailIntegration("second", domain.EmailProviderKindSMTP), emailIntegration("third", domain.EmailProviderKindSES)
	disabled, capped := second, second
	disabled.Sending = &domain.IntegrationSending{Disabled: true}
	capped.Sending = &domain.IntegrationSending{Cap24h: 10}
	tests := []struct {
		name          string
		second        domain.Integration
		states        map[string]domain.IntegrationState
		starts        map[string][]int
		ready, forced []string
		waits         bool
	}{
		{"all of them work", second, nil, map[string][]int{"first": {0}, "second": {1}, "third": {2}}, []string{"first", "second", "third"}, nil, false},
		{"one is stopped", second, map[string]domain.IntegrationState{"second": openState}, map[string][]int{"first": {0}, "third": {1, 2}}, []string{"first", "third"}, nil, true},
		{"one is disabled", disabled, nil, map[string][]int{"first": {0}, "third": {1, 2}}, []string{"first", "third"}, nil, true},
		{"one is at its cap", capped, nil, map[string][]int{"first": {0}, "third": {1, 2}}, []string{"first", "third"}, []string{"second"}, true},
		{"one can be tested", second, map[string]domain.IntegrationState{"second": {Breaker: domain.CircuitBreakerStateOpen}},
			map[string][]int{"first": {0}, "second": {1}, "third": {1, 2}}, []string{"first", "second", "third"}, nil, false},
		{"two can be tested", second, map[string]domain.IntegrationState{"first": {Breaker: domain.CircuitBreakerStateOpen}, "second": {Breaker: domain.CircuitBreakerStateOpen}},
			map[string][]int{"first": {0}, "second": {1}, "third": {0, 1, 2}}, []string{"first", "second", "third"}, nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			queue := &fakeQueue{states: tt.states, usage: map[string]domain.IntegrationUsage{"second": {Sent24h: 10}}}
			seen := seeing(t, queue, chainOf(first, tt.second, third))
			starts := map[string][]int{}
			for _, r := range seen.routes {
				if claim, serves := r.query.Chains[domain.SendRoleTransactional]; serves {
					starts[r.query.IntegrationID] = claim.Starts
					assert.Equal(t, 3, claim.Length)
				}
			}
			assert.Equal(t, tt.starts, starts)
			due := seen.dueQuery()
			assert.Equal(t, []string{"first", "second", "third"}, due.Known)
			assert.Equal(t, tt.ready, due.Ready)
			assert.Equal(t, tt.forced, due.ReadyForForced)
			assert.Equal(t, []int{0, 1, 2}, due.Chains[domain.SendRoleTransactional].Starts, "another one takes over")
			assert.Equal(t, tt.waits, seen.nextChange() > 0)
			assert.LessOrEqual(t, seen.nextChange(), maxSettledWait)
			assert.Empty(t, seen.withoutChain)
		})
	}
}

func TestRelayHasItsOwnNumberOfSlots(t *testing.T) {
	seen := seeing(t, &fakeQueue{}, workspaceWith(emailIntegration("api", domain.EmailProviderKindSES), emailIntegration("relay", domain.EmailProviderKindSMTP)))
	assert.Equal(t, 25, seen.routes[0].slots)
	assert.Equal(t, 1, seen.routes[1].slots)
}

func TestIntegrationThatWaitsForATokenIsNotReady(t *testing.T) {
	seen := seeing(t, &fakeQueue{}, workspaceWith(emailIntegration("first", domain.EmailProviderKindSES)))
	seen.routes[0].wait = 3 * time.Second
	due := seen.dueQuery()
	assert.Empty(t, due.Ready)
	assert.Equal(t, domain.SendChainClaim{Length: 1}, due.Chains[domain.SendRoleTransactional], "a deadline still counts")
	assert.Equal(t, 3*time.Second, seen.nextChange())

	seen.routes[0].capped = true
	assert.Equal(t, 3*time.Second, seen.nextChange(), "a forced email passes the cap, and waits for the token only")
	seen.routes[0].wait = 0
	assert.Equal(t, maxSettledWait, seen.nextChange())
}

func TestRetiredProviderIsLeftOut(t *testing.T) {
	old := emailIntegration("old", domain.EmailProviderKindMailjet)
	workspace := workspaceWith(old, emailIntegration("second", domain.EmailProviderKindSMTP))
	workspace.Settings.TransactionalFallbackIDs = []string{"second"}
	seen := seeing(t, &fakeQueue{}, workspace)
	assert.Equal(t, []string{"second"}, seen.known, "an email that asks for it is claimed to fail")
	assert.Equal(t, 1, seen.chains[domain.SendRoleTransactional], "the next one takes its place")

	seen = seeing(t, &fakeQueue{}, workspaceWith(old))
	assert.Contains(t, seen.withoutChain, domain.SendRoleTransactional)
}

func TestWorkspaceWithoutAnIntegrationHasNoChain(t *testing.T) {
	seen := seeing(t, &fakeQueue{}, &domain.Workspace{ID: testWorkspace})
	assert.Equal(t, []domain.SendRole{domain.SendRoleTransactional, domain.SendRoleMarketing}, seen.withoutChain)
	assert.Zero(t, seen.nextChange())
}

func TestGrantClaim(t *testing.T) {
	now := time.Now()
	due := func(state domain.IntegrationState, transactional, marketing int) domain.SendClaimable {
		state.Now = now
		return domain.SendClaimable{State: state, Transactional: transactional, Marketing: marketing}
	}
	testable := domain.IntegrationState{Breaker: domain.CircuitBreakerStateOpen, OpenUntil: now}
	tests := []struct {
		name                     string
		due                      domain.SendClaimable
		rate                     int64
		probe                    bool
		limit, run               int
		transactional, marketing int
		waits                    bool
	}{
		{"both roles", due(domain.IntegrationState{}, 10, 10), 100_000, false, 9, 0, 6, 3, false},
		{"after two transactional emails", due(domain.IntegrationState{}, 10, 10), 100_000, false, 1, 2, 0, 1, false},
		{"no marketing email", due(domain.IntegrationState{}, 10, 0), 100_000, false, 9, 0, 9, 0, false},
		{"few transactional emails", due(domain.IntegrationState{}, 1, 10), 100_000, false, 9, 0, 1, 8, false},
		{"more slots than emails", due(domain.IntegrationState{}, 2, 1), 100_000, false, 9, 0, 2, 1, false},
		{"fewer tokens than slots", due(domain.IntegrationState{TokensMilli: 3000, TokensAt: now}, 10, 10), 100_000, false, 9, 0, 2, 1, true},
		{"no token", due(domain.IntegrationState{TokensAt: now}, 10, 10), 1000, false, 9, 0, 0, 0, true},
		{"stopped meanwhile", due(domain.IntegrationState{QuotaUntil: now.Add(time.Minute)}, 10, 10), 100_000, false, 9, 0, 0, 0, true},
		{"needs a test, and none was asked for", due(testable, 10, 10), 100_000, false, 9, 0, 0, 0, false},
		{"tested by one email", due(testable, 0, 1), 100_000, true, 9, 0, 0, 1, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			granted := grantClaim(tt.due, tt.rate, tt.probe, tt.limit, tt.run)
			assert.Equal(t, tt.transactional, granted.verdict.Transactional)
			assert.Equal(t, tt.marketing, granted.verdict.Marketing)
			assert.Equal(t, tt.waits, granted.wait > 0)
			assert.Equal(t, tt.probe, granted.verdict.Probe)
			if tt.probe {
				assert.Equal(t, domain.CircuitBreakerStateProbing, granted.verdict.State.Breaker)
			}
		})
	}
}

func TestStoppedIntegrationLeavesItsEmailsToTheNext(t *testing.T) {
	queue, attempts := &fakeQueue{states: map[string]domain.IntegrationState{"first": openState}}, newFakeAttempts(true)
	queue.add("a", domain.SendRoleTransactional, "", 5)
	queue.add("a", domain.SendRoleMarketing, "first", 5)
	workspace := chainOf(emailIntegration("first", domain.EmailProviderKindSES), emailIntegration("second", domain.EmailProviderKindSES))
	workspace.ID = "a"
	index := newFakeIndex("a")
	startWorker(t, queue, index, attempts, fakeWorkspaces{"a": workspace}, quickConfig)
	eventually(t, func() bool { return index.settledCount("a") > 0 && len(attempts.started()) >= 5 }, "the workspace is settled")
	for _, claim := range attempts.started() {
		assert.Equal(t, "second", claim.IntegrationID)
	}
	assert.Len(t, attempts.started(), 5, "the emails that require the first one wait for it")
	index.mu.Lock()
	defer index.mu.Unlock()
	assert.Equal(t, maxSettledWait, index.rows["a"].within, "they are looked at again before the hour")
}

func TestOneEmailTestsAStoppedIntegration(t *testing.T) {
	queue, attempts := &fakeQueue{states: map[string]domain.IntegrationState{"first": {Breaker: domain.CircuitBreakerStateOpen}}}, newFakeAttempts(false)
	queue.add("a", domain.SendRoleTransactional, "", 20)
	startWorker(t, queue, newFakeIndex("a"), attempts, fakeWorkspaces{"a": workspaceNamed("a", emailIntegration("first", domain.EmailProviderKindSES))}, quickConfig)
	eventually(t, func() bool { return attempts.runningIn("a") == 1 }, "one email leaves")
	time.Sleep(50 * time.Millisecond)
	require.Len(t, attempts.started(), 1)
	assert.True(t, attempts.started()[0].Probe)
}

func TestOnlyForcedEmailsLeaveOverACap(t *testing.T) {
	queue, attempts := &fakeQueue{usage: map[string]domain.IntegrationUsage{"first": {SentMonth: 50}}}, newFakeAttempts(true)
	queue.add("a", domain.SendRoleTransactional, "", 5)
	queue.add("a", domain.SendRoleMarketing, "first", 5)
	capped := emailIntegration("first", domain.EmailProviderKindSES)
	capped.Sending = &domain.IntegrationSending{CapMonth: 50}
	index := newFakeIndex("a")
	startWorker(t, queue, index, attempts, fakeWorkspaces{"a": workspaceNamed("a", capped)}, quickConfig)
	eventually(t, func() bool { return index.settledCount("a") > 0 && len(attempts.started()) >= 5 }, "the workspace is settled")
	assert.Len(t, attempts.started(), 5)
	for _, claim := range attempts.started() {
		assert.Equal(t, "first", claim.Request.ForcedIntegrationID)
	}
}

func TestIntegrationHeldByAnotherServerDoesNotHoldTheOthers(t *testing.T) {
	queue, attempts := &fakeQueue{busy: "first"}, newFakeAttempts(true)
	queue.add("a", domain.SendRoleMarketing, "first", 1)
	queue.add("a", domain.SendRoleMarketing, "second", 3)
	index := newFakeIndex("a")
	workspace := workspaceNamed("a", emailIntegration("first", domain.EmailProviderKindSES), emailIntegration("second", domain.EmailProviderKindSES))
	worker := startWorker(t, queue, index, attempts, fakeWorkspaces{"a": workspace}, quickConfig)
	eventually(t, func() bool { return len(attempts.started()) == 3 && index.settledCount("a") > 1 }, "the other one sends, and the workspace is visited again")
	worker.Stop()
	assert.Zero(t, worker.slots.total, "the slots are given back")
}

// TestVisitWaitsForTheNextToken holds the rate of a slow integration: neither faster, nor a
// round for each email.
func TestVisitWaitsForTheNextToken(t *testing.T) {
	queue, attempts := &fakeQueue{}, newFakeAttempts(true)
	queue.add("a", domain.SendRoleTransactional, "", 40)
	slow := emailIntegration("first", domain.EmailProviderKindSES)
	slow.EmailProvider.RateLimitPerMinute = 1200 // 20 a second, and as many at once
	config := quickConfig
	config.PollInterval = time.Hour
	start := time.Now()
	startWorker(t, queue, newFakeIndex("a"), attempts, fakeWorkspaces{"a": workspaceNamed("a", slow)}, config)
	eventually(t, func() bool { return len(attempts.started()) == 40 }, "everything is sent by one visit")
	assert.GreaterOrEqual(t, time.Since(start), 950*time.Millisecond)
	assert.Less(t, time.Since(start), 3*time.Second)
}
