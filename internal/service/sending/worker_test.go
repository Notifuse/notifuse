package sending

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

// fakeQueue is a queue in memory: a claim takes the emails out of it.
type fakeQueue struct {
	// effectsIn is a workspace that always has effects to carry out.
	effectsIn string
	mu        sync.Mutex
	waiting   map[string][]domain.SendRequest
	claims    int
	fails     map[string]error
	// busy is an integration whose state another server holds.
	busy string
	// slow is how long a search that finds nothing takes, and searches counts them by integration.
	slow     time.Duration
	searches map[string]int
	states   map[string]domain.IntegrationState
	usage    map[string]domain.IntegrationUsage
	// probes counts the claims that asked for a test.
	probes int
}

var _ QueueStore = (*fakeQueue)(nil)

func (q *fakeQueue) add(workspaceID string, role domain.SendRole, integrationID string, count int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.waiting == nil {
		q.waiting = map[string][]domain.SendRequest{}
	}
	for i := 0; i < count; i++ {
		q.waiting[workspaceID] = append(q.waiting[workspaceID], domain.SendRequest{
			ID: fmt.Sprintf("%s-%s-%d", workspaceID, role, i), Role: role, ForcedIntegrationID: integrationID, Attempts: 1, MaxAttempts: 8,
		})
	}
}

// take gives nothing once ctx is cancelled, as a database does.
func (q *fakeQueue) take(ctx context.Context, workspaceID string, limit int, integrationID string, wants func(domain.SendRequest) bool) ([]domain.SendClaim, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.claims++
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := q.fails[workspaceID]; err != nil {
		return nil, err
	}
	var claims []domain.SendClaim
	var left []domain.SendRequest
	for _, request := range q.waiting[workspaceID] {
		if len(claims) < limit && wants(request) {
			claims = append(claims, domain.SendClaim{Request: request, IntegrationID: integrationID})
		} else {
			left = append(left, request)
		}
	}
	if len(claims) > 0 {
		q.waiting[workspaceID] = left
	}
	return claims, nil
}

// comesTo reports whether a request goes to the integration of a claim. Every request starts from
// the first place of its chain.
func comesTo(request domain.SendRequest, query domain.SendClaimQuery) bool {
	if required := request.RequiredIntegrationID(); required != "" {
		return required == query.IntegrationID && (query.CountedLimit > 0 || request.ForcedIntegrationID != "")
	}
	return query.CountedLimit > 0 && slices.Contains(query.Chains[request.Role].Starts, 0)
}

func (q *fakeQueue) Claim(ctx context.Context, workspaceID string, query domain.SendClaimQuery, decide func(domain.SendClaimable) domain.SendClaimVerdict) ([]domain.SendClaim, error) {
	if q.busy == query.IntegrationID {
		return nil, domain.ErrIntegrationBusy
	}
	q.mu.Lock()
	found := map[domain.SendRole]int{}
	for _, request := range q.waiting[workspaceID] {
		if comesTo(request, query) && found[request.Role] < query.Limit {
			found[request.Role]++
		}
	}
	if query.Probe {
		q.probes++
	}
	state := q.states[query.IntegrationID]
	q.mu.Unlock()
	if len(found) == 0 {
		time.Sleep(q.slow)
		q.mu.Lock()
		if q.searches == nil {
			q.searches = map[string]int{}
		}
		q.searches[query.IntegrationID]++
		q.mu.Unlock()
		return q.take(ctx, workspaceID, 0, "", nil)
	}
	state.Now = time.Now()
	verdict := decide(domain.SendClaimable{State: state, Transactional: found[domain.SendRoleTransactional], Marketing: found[domain.SendRoleMarketing]})
	left := map[domain.SendRole]int{domain.SendRoleTransactional: verdict.Transactional, domain.SendRoleMarketing: verdict.Marketing}
	claims, err := q.take(ctx, workspaceID, verdict.Transactional+verdict.Marketing, query.IntegrationID, func(request domain.SendRequest) bool {
		if !comesTo(request, query) || left[request.Role] == 0 {
			return false
		}
		left[request.Role]--
		return true
	})
	if len(claims) > 0 {
		if verdict.Probe {
			claims[0].Probe = true
		}
		q.mu.Lock()
		if q.states == nil {
			q.states = map[string]domain.IntegrationState{}
		}
		q.states[query.IntegrationID] = verdict.State
		q.mu.Unlock()
	}
	return claims, err
}

func (q *fakeQueue) ClaimWithoutIntegration(ctx context.Context, workspaceID string, known []string, withoutChain []domain.SendRole, limit int) ([]domain.SendClaim, error) {
	return q.take(ctx, workspaceID, limit, "", func(request domain.SendRequest) bool {
		if required := request.RequiredIntegrationID(); required != "" {
			return !slices.Contains(known, required)
		}
		return slices.Contains(withoutChain, request.Role)
	})
}

func (q *fakeQueue) IntegrationStates(context.Context, string, []string) (map[string]domain.IntegrationState, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	states := maps.Clone(q.states)
	for id, state := range states {
		state.Now = time.Now()
		states[id] = state
	}
	return states, nil
}

func (q *fakeQueue) IntegrationUsage(context.Context, string, []string, time.Time) (map[string]domain.IntegrationUsage, error) {
	return q.usage, nil
}

func (q *fakeQueue) NextDue(_ context.Context, workspaceID string, query domain.SendDueQuery) (domain.SendNextDue, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	now := time.Now()
	var next domain.SendNextDue
	if workspaceID == q.effectsIn {
		next.General = &now
	}
	for _, request := range q.waiting[workspaceID] {
		required := request.RequiredIntegrationID()
		if required == "" && slices.Contains(query.Chains[request.Role].Starts, 0) || slices.Contains(query.Ready, required) ||
			request.ForcedIntegrationID != "" && slices.Contains(query.ReadyForForced, required) {
			next.General = &now
		}
	}
	return next, nil
}

// fakeIndex keeps the due workspaces, as the system database does.
type fakeIndex struct {
	mu      sync.Mutex
	rows    map[string]*fakeIndexRow
	settled map[string]int
}

type fakeIndexRow struct {
	due  bool
	hint int64
	// within is what the last visit answered, and settledAt when.
	within    time.Duration
	settledAt time.Time
}

var _ WorkIndex = (*fakeIndex)(nil)

func newFakeIndex(workspaceIDs ...string) *fakeIndex {
	index := &fakeIndex{rows: map[string]*fakeIndexRow{}, settled: map[string]int{}}
	for _, id := range workspaceIDs {
		index.rows[id] = &fakeIndexRow{due: true}
	}
	return index
}

func (i *fakeIndex) WorkAdded(_ context.Context, workspaceID string, _ domain.SendRole) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.rows[workspaceID] == nil {
		i.rows[workspaceID] = &fakeIndexRow{}
	}
	i.rows[workspaceID].due = true
	i.rows[workspaceID].hint++
	return nil
}

func (i *fakeIndex) DueWorkspaces(context.Context, time.Duration) ([]domain.SendWorkspaceWork, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	var due []domain.SendWorkspaceWork
	for id, row := range i.rows {
		if row.due || row.within > 0 && time.Since(row.settledAt) >= row.within {
			due = append(due, domain.SendWorkspaceWork{WorkspaceID: id, HintSeq: row.hint})
		}
	}
	return due, nil
}

func (i *fakeIndex) Settle(_ context.Context, work domain.SendWorkspaceWork, next domain.SendNextDue) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	if row := i.rows[work.WorkspaceID]; row.hint == work.HintSeq {
		row.due, row.within = next.General != nil || next.Transactional != nil, next.Within
		row.settledAt = time.Now()
		row.hint++
		i.settled[work.WorkspaceID]++
	}
	return nil
}

func (i *fakeIndex) settledCount(workspaceID string) int {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.settled[workspaceID]
}

type fakeWorkspaces map[string]*domain.Workspace

func (f fakeWorkspaces) GetByID(_ context.Context, id string) (*domain.Workspace, error) {
	if workspace := f[id]; workspace != nil {
		return workspace, nil
	}
	return nil, errors.New("workspace not found")
}

func workspaceNamed(id string, integrations ...domain.Integration) *domain.Workspace {
	workspace := workspaceWith(integrations...)
	workspace.ID = id
	return workspace
}

// fakeAttempts holds every attempt until it is let go, unless free is set.
type fakeAttempts struct {
	mu      sync.Mutex
	free    bool
	order   []domain.SendClaim
	running map[string]int
	peak    int
	total   int
	stopped int
	gate    chan struct{}
}

func newFakeAttempts(free bool) *fakeAttempts {
	return &fakeAttempts{free: free, running: map[string]int{}, gate: make(chan struct{})}
}

func (a *fakeAttempts) Run(ctx context.Context, workspaceID string, claim domain.SendClaim, _ time.Time) {
	a.mu.Lock()
	a.order = append(a.order, claim)
	a.running[workspaceID]++
	a.total++
	a.peak = max(a.peak, a.total)
	a.mu.Unlock()
	if !a.free {
		select {
		case <-a.gate:
		case <-ctx.Done():
			a.mu.Lock()
			a.stopped++
			a.mu.Unlock()
		}
	}
	a.mu.Lock()
	a.running[workspaceID]--
	a.total--
	a.mu.Unlock()
}

func (a *fakeAttempts) started() []domain.SendClaim {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]domain.SendClaim{}, a.order...)
}

func (a *fakeAttempts) runningIn(workspaceID string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.running[workspaceID]
}

type fakeBatches struct {
	mu    sync.Mutex
	calls map[string]int
	run   func(ctx context.Context, workspaceID string) (bool, error)
}

func (b *fakeBatches) Run(ctx context.Context, workspaceID string) (bool, error) {
	b.mu.Lock()
	if b.calls == nil {
		b.calls = map[string]int{}
	}
	b.calls[workspaceID]++
	b.mu.Unlock()
	if b.run != nil {
		return b.run(ctx, workspaceID)
	}
	return false, nil
}

func (b *fakeBatches) Wait() {}

// fakePurges counts the purges of each workspace. run is nil when they do nothing.
type fakePurges struct {
	mu    sync.Mutex
	calls map[string]int
	run   func(ctx context.Context, workspaceID string)
}

func (p *fakePurges) Run(ctx context.Context, workspaceID string) {
	p.mu.Lock()
	if p.calls == nil {
		p.calls = map[string]int{}
	}
	p.calls[workspaceID]++
	p.mu.Unlock()
	if p.run != nil {
		p.run(ctx, workspaceID)
	}
}

func (p *fakePurges) count(workspaceID string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls[workspaceID]
}

// fakeBroadcasts runs the broadcasts of the test. run is nil when it has none.
type fakeBroadcasts struct {
	mu    sync.Mutex
	calls map[string]int
	run   func(ctx context.Context, workspaceID string, moved func()) (time.Duration, error)
}

func (b *fakeBroadcasts) Run(ctx context.Context, workspaceID string, moved func()) (time.Duration, error) {
	b.mu.Lock()
	if b.calls == nil {
		b.calls = map[string]int{}
	}
	b.calls[workspaceID]++
	b.mu.Unlock()
	if b.run != nil {
		return b.run(ctx, workspaceID, moved)
	}
	return 0, nil
}

func (b *fakeBroadcasts) count(workspaceID string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.calls[workspaceID]
}

func (b *fakeBatches) count(workspaceID string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.calls[workspaceID]
}

var quickConfig = WorkerConfig{PerIntegration: 10, PerWorkspace: 20, PollInterval: 5 * time.Millisecond, StopTimeout: 2 * time.Second}

func startWorker(t *testing.T, queue *fakeQueue, index *fakeIndex, attempts attemptRunner, workspaces fakeWorkspaces, config WorkerConfig) *Worker {
	t.Helper()
	worker := newWorker(queue, index, attempts, &fakeBroadcasts{}, &fakeBatches{}, &fakeBatches{}, &fakeBatches{}, &fakePurges{}, workspaces, testLogger(), config)
	require.NoError(t, worker.Start(context.Background()))
	t.Cleanup(worker.Stop)
	return worker
}

func eventually(t *testing.T, condition func() bool, message string) {
	t.Helper()
	require.Eventually(t, condition, 5*time.Second, 2*time.Millisecond, message)
}

func TestWorkerSendsEverythingThenLeavesTheWorkspace(t *testing.T) {
	queue, index, attempts := &fakeQueue{}, newFakeIndex("a"), newFakeAttempts(true)
	queue.add("a", domain.SendRoleTransactional, "", 45)
	startWorker(t, queue, index, attempts, fakeWorkspaces{"a": workspaceNamed("a", emailIntegration("first", domain.EmailProviderKindSES))}, quickConfig)
	eventually(t, func() bool { return len(attempts.started()) == 45 && index.settledCount("a") > 0 }, "everything is sent")
	assert.LessOrEqual(t, attempts.peak, 10)
}

func TestReturnsShareOneAnnouncement(t *testing.T) {
	index := newFakeIndex()
	worker := newWorker(&fakeQueue{}, index, newFakeAttempts(true), &fakeBroadcasts{}, &fakeBatches{}, &fakeBatches{}, &fakeBatches{}, &fakePurges{}, fakeWorkspaces{"a": workspaceNamed("a")}, testLogger(), quickConfig)
	for range 100 {
		worker.Touch("a")
	}
	worker.announceTouched(context.Background())
	worker.announceTouched(context.Background())
	assert.EqualValues(t, 1, index.rows["a"].hint)
	assert.True(t, index.rows["a"].due)
}

func TestWorkerHoldsTheLimitsOfIntegrationsWorkspacesAndServer(t *testing.T) {
	relay := emailIntegration("relay", domain.EmailProviderKindSMTP)
	api := emailIntegration("api", domain.EmailProviderKindSES)
	other := emailIntegration("other", domain.EmailProviderKindSES)
	queue, attempts := &fakeQueue{}, newFakeAttempts(false)
	for _, id := range []string{"a", "b"} {
		for _, integration := range []string{"relay", "api", "other"} {
			queue.add(id, domain.SendRoleMarketing, integration, 30)
		}
	}
	config := quickConfig
	config.PerWorkspace, config.PerServer = 16, 21
	startWorker(t, queue, newFakeIndex("a", "b"), attempts, fakeWorkspaces{
		"a": workspaceNamed("a", relay, api, other), "b": workspaceNamed("b", relay, api, other),
	}, config)
	eventually(t, func() bool { return attempts.runningIn("a")+attempts.runningIn("b") == 21 }, "the server is full")
	time.Sleep(30 * time.Millisecond)

	perIntegration := map[string]int{}
	for _, claim := range attempts.started() {
		perIntegration[claim.Request.ID[:1]+claim.IntegrationID]++
	}
	assert.Equal(t, 21, attempts.peak)
	assert.LessOrEqual(t, attempts.runningIn("a"), 16)
	assert.LessOrEqual(t, attempts.runningIn("b"), 16)
	for key, count := range perIntegration {
		limit := 10
		if key[1:] == "relay" {
			limit = 1
		}
		assert.LessOrEqual(t, count, limit, key)
	}
}

// Requirements: SEND-054.
func TestWorkspacesThatWaitForTheServerAreServedInTurn(t *testing.T) {
	queue, attempts := &fakeQueue{}, newFakeAttempts(false)
	queue.add("a", domain.SendRoleMarketing, "", 50)
	config := quickConfig
	config.PerServer = 2
	index := newFakeIndex("a")
	api := emailIntegration("api", domain.EmailProviderKindSES)
	startWorker(t, queue, index, attempts, fakeWorkspaces{"a": workspaceNamed("a", api), "b": workspaceNamed("b", api)}, config)
	eventually(t, func() bool { return attempts.runningIn("a") == 2 }, "the first workspace fills the server")

	queue.add("b", domain.SendRoleMarketing, "", 1)
	require.NoError(t, index.WorkAdded(context.Background(), "b", domain.SendRoleMarketing))
	time.Sleep(50 * time.Millisecond)
	require.Zero(t, attempts.runningIn("b"))
	// The first workspace waits for more slots too, and it came first.
	attempts.gate <- struct{}{}
	attempts.gate <- struct{}{}
	eventually(t, func() bool { return attempts.runningIn("b") == 1 }, "the workspaces that wait are served in turn")
}

func TestSlowWorkspaceDoesNotHoldTheOthers(t *testing.T) {
	queue, attempts := &fakeQueue{}, newFakeAttempts(true)
	queue.add("b", domain.SendRoleTransactional, "", 1)
	api := emailIntegration("api", domain.EmailProviderKindSES)
	blocked := make(chan struct{})
	effects := &fakeBatches{run: func(ctx context.Context, workspaceID string) (bool, error) {
		if workspaceID == "a" {
			close(blocked)
			<-ctx.Done()
			return false, ctx.Err()
		}
		return false, nil
	}}
	worker := newWorker(queue, newFakeIndex("a", "b"), attempts, &fakeBroadcasts{}, &fakeBatches{}, effects, &fakeBatches{}, &fakePurges{}, fakeWorkspaces{"a": workspaceNamed("a", api), "b": workspaceNamed("b", api)}, testLogger(), quickConfig)
	require.NoError(t, worker.Start(context.Background()))
	defer worker.Stop()
	<-blocked
	eventually(t, func() bool { return len(attempts.started()) == 1 }, "the other workspace is served")
}

func TestTwoTransactionalEmailsLeaveForOneMarketing(t *testing.T) {
	queue, attempts := &fakeQueue{}, newFakeAttempts(true)
	queue.add("a", domain.SendRoleMarketing, "", 4)
	queue.add("a", domain.SendRoleTransactional, "", 6)
	startWorker(t, queue, newFakeIndex("a"), attempts, fakeWorkspaces{"a": workspaceNamed("a", emailIntegration("relay", domain.EmailProviderKindSMTP))}, quickConfig)
	eventually(t, func() bool { return len(attempts.started()) == 10 }, "everything is sent")
	var order string
	for _, claim := range attempts.started() {
		order += string(claim.Request.Role[0])
	}
	assert.Equal(t, "ttmttmttmm", order)
}

// Requirements: SEND-158.
func TestFreeSlotsOfOneRoleGoToTheOther(t *testing.T) {
	for _, role := range []domain.SendRole{domain.SendRoleTransactional, domain.SendRoleMarketing} {
		queue, attempts := &fakeQueue{}, newFakeAttempts(false)
		queue.add("a", role, "", 30)
		startWorker(t, queue, newFakeIndex("a"), attempts, fakeWorkspaces{"a": workspaceNamed("a", emailIntegration("api", domain.EmailProviderKindSES))}, quickConfig)
		eventually(t, func() bool { return attempts.runningIn("a") == 10 }, "every slot is used by "+string(role))
	}
}

func TestBusyIntegrationDoesNotHoldTheOthers(t *testing.T) {
	queue, attempts := &fakeQueue{}, newFakeAttempts(false)
	queue.add("a", domain.SendRoleMarketing, "busy", 100)
	workspaces := fakeWorkspaces{"a": workspaceNamed("a", emailIntegration("busy", domain.EmailProviderKindSES), emailIntegration("free", domain.EmailProviderKindSES))}
	index := newFakeIndex("a")
	startWorker(t, queue, index, attempts, workspaces, quickConfig)
	eventually(t, func() bool { return attempts.runningIn("a") == 10 }, "the first integration is full")
	queue.add("a", domain.SendRoleMarketing, "free", 1)
	require.NoError(t, index.WorkAdded(context.Background(), "a", domain.SendRoleMarketing))
	eventually(t, func() bool { return attempts.runningIn("a") == 11 }, "the second one is served")
}

func TestEmailOfADeletedIntegrationIsClaimedWithoutOne(t *testing.T) {
	queue, attempts := &fakeQueue{}, newFakeAttempts(true)
	queue.add("a", domain.SendRoleMarketing, "gone", 1)
	startWorker(t, queue, newFakeIndex("a"), attempts, fakeWorkspaces{"a": workspaceNamed("a")}, quickConfig)
	eventually(t, func() bool { return len(attempts.started()) == 1 }, "the email is claimed")
	assert.Empty(t, attempts.started()[0].IntegrationID)
}

func TestWorkspaceThatFailsIsLeftAloneForAMoment(t *testing.T) {
	for _, failure := range []error{errors.New("database away"), domain.ErrSendingDraining} {
		queue, index := &fakeQueue{fails: map[string]error{"a": failure}}, newFakeIndex("a")
		startWorker(t, queue, index, newFakeAttempts(true), fakeWorkspaces{"a": workspaceNamed("a", emailIntegration("api", domain.EmailProviderKindSES))}, quickConfig)
		eventually(t, func() bool { queue.mu.Lock(); defer queue.mu.Unlock(); return queue.claims > 0 }, "the workspace is visited")
		time.Sleep(50 * time.Millisecond)
		queue.mu.Lock()
		assert.Equal(t, 1, queue.claims)
		queue.mu.Unlock()
		assert.Zero(t, index.settledCount("a"), "it stays due")
	}
}

func TestFullBatchOfEffectsIsFollowedByAnother(t *testing.T) {
	left := 3
	effects := &fakeBatches{run: func(context.Context, string) (bool, error) { left--; return left >= 0, nil }}
	sweep, alerts := &fakeBatches{}, &fakeBatches{}
	index := newFakeIndex("a")
	config := quickConfig
	config.PollInterval = time.Second // a workspace read as due just before its visit ends would be visited twice
	worker := newWorker(&fakeQueue{}, index, newFakeAttempts(true), &fakeBroadcasts{}, sweep, effects, alerts, &fakePurges{}, fakeWorkspaces{"a": workspaceNamed("a")}, testLogger(), config)
	require.NoError(t, worker.Start(context.Background()))
	defer worker.Stop()
	eventually(t, func() bool { return index.settledCount("a") == 1 }, "the workspace is settled")
	assert.Equal(t, 4, effects.count("a"))
	assert.Equal(t, 1, sweep.count("a"), "a busy workspace is not swept at each look")
	assert.Equal(t, 1, alerts.count("a"), "its chains are watched with the sweep")
}

func TestSlowEffectsDoNotHoldTheEmails(t *testing.T) {
	release := make(chan struct{})
	effects := &fakeBatches{run: func(context.Context, string) (bool, error) { <-release; return false, nil }}
	queue, index, attempts := &fakeQueue{}, newFakeIndex("a"), newFakeAttempts(true)
	config := quickConfig
	config.PerIntegration = 1
	queue.add("a", domain.SendRoleTransactional, "", 5)
	worker := newWorker(queue, index, attempts, &fakeBroadcasts{}, &fakeBatches{}, effects, &fakeBatches{}, &fakePurges{}, fakeWorkspaces{"a": workspaceNamed("a", emailIntegration("api", domain.EmailProviderKindSES))}, testLogger(), config)
	require.NoError(t, worker.Start(context.Background()))
	t.Cleanup(worker.Stop)
	eventually(t, func() bool { return len(attempts.started()) == 5 }, "every email leaves")
	time.Sleep(30 * time.Millisecond)
	assert.Equal(t, 1, effects.count("a"), "one batch at a time")
	assert.Zero(t, index.settledCount("a"), "the visit waits for the effects")
	close(release)
	eventually(t, func() bool { return index.settledCount("a") > 0 }, "then it ends")
	assert.GreaterOrEqual(t, effects.count("a"), 2, "the emails that left meanwhile had effects as well")
}

// Requirements: SEND-188.
func TestLongPurgeHoldsNeitherTheEmailsNorTheVisit(t *testing.T) {
	release := make(chan struct{})
	purges := &fakePurges{run: func(context.Context, string) { <-release }}
	queue, index, attempts := &fakeQueue{}, newFakeIndex("a"), newFakeAttempts(true)
	queue.add("a", domain.SendRoleTransactional, "", 5)
	worker := newWorker(queue, index, attempts, &fakeBroadcasts{}, &fakeBatches{}, &fakeBatches{}, &fakeBatches{}, purges, fakeWorkspaces{"a": workspaceNamed("a", emailIntegration("api", domain.EmailProviderKindSES))}, testLogger(), quickConfig)
	require.NoError(t, worker.Start(context.Background()))
	t.Cleanup(worker.Stop)
	eventually(t, func() bool { return len(attempts.started()) == 5 && index.settledCount("a") > 0 }, "every email leaves and the visit ends")
	require.NoError(t, index.WorkAdded(context.Background(), "a", domain.SendRoleTransactional))
	eventually(t, func() bool { return index.settledCount("a") > 1 }, "another visit follows")
	assert.Equal(t, 1, purges.count("a"), "one purge at a time")
	close(release)
	announced := 0
	eventually(t, func() bool {
		// News during a visit make it longer, and a visit starts one purge: each visit gets its own.
		if settled := index.settledCount("a"); settled > announced {
			announced = settled
			_ = index.WorkAdded(context.Background(), "a", domain.SendRoleTransactional)
		}
		return purges.count("a") > 1
	}, "the next one follows")
}

func TestSweepThatNeverEndsLeavesThePurgeItsTurn(t *testing.T) {
	sweep := &fakeBatches{run: func(context.Context, string) (bool, error) { return true, nil }}
	purges, config := &fakePurges{}, quickConfig
	config.SweepInterval = 5 * time.Millisecond
	worker := newWorker(&fakeQueue{}, newFakeIndex("a"), newFakeAttempts(true), &fakeBroadcasts{}, sweep, &fakeBatches{}, &fakeBatches{}, purges, fakeWorkspaces{"a": workspaceNamed("a")}, testLogger(), config)
	require.NoError(t, worker.Start(context.Background()))
	t.Cleanup(worker.Stop)
	eventually(t, func() bool { return purges.count("a") > 1 && sweep.count("a") > 1 }, "both go on")
}

func TestStoppedWorkerWaitsForItsPurge(t *testing.T) {
	var ended atomic.Bool
	purges := &fakePurges{run: func(ctx context.Context, _ string) {
		<-ctx.Done()
		time.Sleep(20 * time.Millisecond)
		ended.Store(true)
	}}
	worker := newWorker(&fakeQueue{}, newFakeIndex("a"), newFakeAttempts(true), &fakeBroadcasts{}, &fakeBatches{}, &fakeBatches{}, &fakeBatches{}, purges, fakeWorkspaces{"a": workspaceNamed("a")}, testLogger(), quickConfig)
	require.NoError(t, worker.Start(context.Background()))
	eventually(t, func() bool { return purges.count("a") == 1 }, "the purge starts")
	worker.Stop()
	assert.True(t, ended.Load())
}

func TestLongAudienceCopyDoesNotHoldTheEmails(t *testing.T) {
	release := make(chan struct{})
	broadcasts := &fakeBroadcasts{run: func(context.Context, string, func()) (time.Duration, error) { <-release; return 0, nil }}
	queue, index, attempts := &fakeQueue{}, newFakeIndex("a"), newFakeAttempts(true)
	config := quickConfig
	config.PerIntegration = 1
	queue.add("a", domain.SendRoleTransactional, "", 5)
	worker := newWorker(queue, index, attempts, broadcasts, &fakeBatches{}, &fakeBatches{}, &fakeBatches{}, &fakePurges{}, fakeWorkspaces{"a": workspaceNamed("a", emailIntegration("api", domain.EmailProviderKindSES))}, testLogger(), config)
	require.NoError(t, worker.Start(context.Background()))
	t.Cleanup(worker.Stop)
	eventually(t, func() bool { return len(attempts.started()) == 5 }, "every email leaves")
	time.Sleep(30 * time.Millisecond)
	assert.Equal(t, 1, broadcasts.count("a"), "one run at a time")
	assert.Zero(t, index.settledCount("a"), "the visit waits for the broadcasts")
	close(release)
	eventually(t, func() bool { return index.settledCount("a") > 0 }, "then it ends")
}

// A visit that fails during a copy leaves it alone: the next one starts no other copy meanwhile, and takes the
// broadcasts over when it ends.
//
// Requirements: SEND-147.
func TestVisitThatFailsDuringACopyKeepsOneCopy(t *testing.T) {
	var running, most atomic.Int32
	release := make(chan struct{})
	broadcasts := &fakeBroadcasts{run: func(context.Context, string, func()) (time.Duration, error) {
		if now := running.Add(1); now > most.Load() {
			most.Store(now)
		}
		defer running.Add(-1)
		<-release
		return 0, nil
	}}
	fails := &fakeBatches{}
	fails.run = func(context.Context, string) (bool, error) {
		if fails.count("a") == 1 {
			return false, errors.New("database away")
		}
		return false, nil
	}
	index, config := newFakeIndex("a"), quickConfig
	config.SweepInterval = time.Millisecond
	worker := newWorker(&fakeQueue{}, index, newFakeAttempts(true), broadcasts, fails, &fakeBatches{}, &fakeBatches{}, &fakePurges{}, fakeWorkspaces{"a": workspaceNamed("a")}, testLogger(), config)
	require.NoError(t, worker.Start(context.Background()))
	t.Cleanup(worker.Stop)
	eventually(t, func() bool {
		worker.mu.Lock()
		defer worker.mu.Unlock()
		_, failed := worker.paused["a"]
		delete(worker.paused, "a") // its pause is over
		return failed
	}, "a visit fails")
	eventually(t, func() bool { return fails.count("a") >= 5 }, "another one follows")
	assert.Equal(t, 1, broadcasts.count("a"), "the copy goes on alone")
	close(release)
	eventually(t, func() bool { return broadcasts.count("a") >= 2 }, "the broadcasts behind it get their turn")
	assert.EqualValues(t, 1, most.Load())
}

func TestCopyThatOutlivesItsVisitWakesTheNextOne(t *testing.T) {
	broadcasts := &fakeBroadcasts{}
	worker := newWorker(&fakeQueue{}, newFakeIndex(), newFakeAttempts(true), broadcasts, &fakeBatches{}, &fakeBatches{}, &fakeBatches{}, &fakePurges{}, fakeWorkspaces{}, testLogger(), quickConfig)
	before, next := &visit{nudge: make(chan struct{}, 1), seen: &view{}}, &visit{nudge: make(chan struct{}, 1), seen: &view{}}
	worker.visited["a"] = next
	var running sync.WaitGroup
	require.NoError(t, worker.moveBroadcasts(context.Background(), &running, "a", before))
	running.Wait()
	assert.Equal(t, 1, broadcasts.count("a"))
	assert.Len(t, next.nudge, 1)
	assert.True(t, next.effectsAdded)
}

func TestAnnouncementDuringAVisitLooksForEffectsOnce(t *testing.T) {
	index := newFakeIndex("a")
	worker := newWorker(&fakeQueue{}, index, newFakeAttempts(true), &fakeBroadcasts{}, &fakeBatches{}, &fakeBatches{}, &fakeBatches{}, &fakePurges{}, fakeWorkspaces{}, testLogger(), quickConfig)
	current := &visit{nudge: make(chan struct{}, 1), parked: true}
	worker.visited["a"] = current
	require.NoError(t, index.WorkAdded(context.Background(), "a", domain.SendRoleMarketing))
	var running sync.WaitGroup
	worker.round(context.Background(), &running)
	assert.True(t, current.effectsAdded)
	assert.Len(t, current.nudge, 1)
	current.effectsAdded = false
	worker.round(context.Background(), &running)
	assert.False(t, current.effectsAdded, "nothing was announced since")
}

func TestEmailsAndEffectsOfABroadcastAreLookedForAtOnce(t *testing.T) {
	queue, index, attempts, effects := &fakeQueue{}, newFakeIndex("a"), newFakeAttempts(true), &fakeBatches{}
	release := make(chan struct{})
	broadcasts := &fakeBroadcasts{run: func(_ context.Context, _ string, moved func()) (time.Duration, error) {
		queue.add("a", domain.SendRoleTransactional, "", 1)
		moved()
		<-release
		return 0, nil
	}}
	worker := newWorker(queue, index, attempts, broadcasts, &fakeBatches{}, effects, &fakeBatches{}, &fakePurges{}, fakeWorkspaces{"a": workspaceNamed("a", emailIntegration("api", domain.EmailProviderKindSES))}, testLogger(), quickConfig)
	require.NoError(t, worker.Start(context.Background()))
	t.Cleanup(worker.Stop)
	eventually(t, func() bool { return len(attempts.started()) == 1 && effects.count("a") >= 2 }, "the run goes on meanwhile")
	close(release)
}

func TestWorkspaceWhoseEffectsFailIsLeftAloneForAMoment(t *testing.T) {
	effects := &fakeBatches{run: func(context.Context, string) (bool, error) { return true, errors.New("database away") }}
	index := newFakeIndex("a")
	worker := newWorker(&fakeQueue{}, index, newFakeAttempts(true), &fakeBroadcasts{}, &fakeBatches{}, effects, &fakeBatches{}, &fakePurges{}, fakeWorkspaces{"a": workspaceNamed("a")}, testLogger(), quickConfig)
	require.NoError(t, worker.Start(context.Background()))
	t.Cleanup(worker.Stop)
	eventually(t, func() bool { return effects.count("a") == 1 }, "the effects are tried")
	time.Sleep(50 * time.Millisecond)
	assert.Equal(t, 1, effects.count("a"))
	assert.Zero(t, index.settledCount("a"), "it stays due")
}

// quickAttempts takes a millisecond for each email.
type quickAttempts struct{ *fakeAttempts }

func (a quickAttempts) Run(ctx context.Context, workspaceID string, claim domain.SendClaim, claimedAt time.Time) {
	time.Sleep(time.Millisecond)
	a.fakeAttempts.Run(ctx, workspaceID, claim, claimedAt)
}

func TestIntegrationWithNothingToSendRestsWhileOthersLeave(t *testing.T) {
	const emails = 60
	queue, index, attempts := &fakeQueue{slow: 5 * time.Millisecond}, newFakeIndex("a"), newFakeAttempts(true)
	workspace := workspaceNamed("a", emailIntegration("api", domain.EmailProviderKindSES), emailIntegration("idle", domain.EmailProviderKindSES))
	config := quickConfig
	// A look is longer than in the other tests: a round must not wake the visit during each one.
	config.PerIntegration, config.PollInterval = 1, 200*time.Millisecond
	queue.add("a", domain.SendRoleTransactional, "", emails)
	startWorker(t, queue, index, quickAttempts{attempts}, fakeWorkspaces{"a": workspace}, config)
	eventually(t, func() bool { return len(attempts.started()) >= emails/2 }, "the emails leave")
	queue.mu.Lock()
	searches := queue.searches["idle"]
	queue.mu.Unlock()
	assert.Positive(t, searches)
	assert.Less(t, searches, emails/4, "most looks leave it alone")

	// It is not forgotten: an email for it leaves while the visit lasts, or after it.
	queue.mu.Lock()
	queue.waiting["a"] = append(queue.waiting["a"], domain.SendRequest{ID: "forced", Role: domain.SendRoleTransactional, ForcedIntegrationID: "idle", Attempts: 1, MaxAttempts: 8})
	queue.mu.Unlock()
	eventually(t, func() bool {
		return slices.ContainsFunc(attempts.started(), func(claim domain.SendClaim) bool { return claim.Request.ID == "forced" })
	}, "its email leaves")
	eventually(t, func() bool { return len(attempts.started()) == emails+1 && index.settledCount("a") > 0 }, "everything is sent")
}

func TestVisitComesBackToARestingIntegration(t *testing.T) {
	v := &visit{restUntil: map[string]time.Time{}, seen: &view{}}
	assert.False(t, v.rests("api"))
	assert.Zero(t, v.seen.lookAgain)
	v.rest("api", 10*time.Millisecond)
	require.True(t, v.rests("api"))
	assert.InDelta(t, (restFactor * 10 * time.Millisecond).Seconds(), v.seen.lookAgain.Seconds(), 0.05)
	assert.False(t, v.rests("other"))
	v.rest("other", time.Minute)
	require.True(t, v.rests("other"))
	assert.InDelta(t, (restFactor * 10 * time.Millisecond).Seconds(), v.seen.lookAgain.Seconds(), 0.05, "the closest of the two")
	v.seen = &view{}
	require.True(t, v.rests("other"))
	assert.LessOrEqual(t, v.seen.lookAgain, maxRest)
}

// Requirements: SEND-049, SEND-106.
func TestStopGivesBackWhatHasNotLeft(t *testing.T) {
	queue, attempts := &fakeQueue{}, newFakeAttempts(false)
	queue.add("a", domain.SendRoleMarketing, "", 30)
	worker := startWorker(t, queue, newFakeIndex("a"), attempts, fakeWorkspaces{"a": workspaceNamed("a", emailIntegration("api", domain.EmailProviderKindSES))}, quickConfig)
	eventually(t, func() bool { return attempts.runningIn("a") == 10 }, "the emails are leaving")
	worker.Stop()
	assert.Equal(t, 10, attempts.stopped)
	assert.Zero(t, attempts.runningIn("a"))
	assert.Len(t, attempts.started(), 10, "nothing is claimed after the stop")
	require.NoError(t, worker.Start(context.Background()), "a stopped worker can start again")
}

// stubbornAttempts ignores the stop, as an email being given to a slow provider does.
type stubbornAttempts struct{ leave chan struct{} }

func (a *stubbornAttempts) Run(context.Context, string, domain.SendClaim, time.Time) { <-a.leave }

// Requirements: SEND-049.
func TestStopDoesNotWaitForever(t *testing.T) {
	queue, attempts := &fakeQueue{}, &stubbornAttempts{leave: make(chan struct{})}
	queue.add("a", domain.SendRoleMarketing, "", 1)
	config := quickConfig
	config.StopTimeout = 50 * time.Millisecond
	worker := newWorker(queue, newFakeIndex("a"), attempts, &fakeBroadcasts{}, &fakeBatches{}, &fakeBatches{}, &fakeBatches{}, &fakePurges{}, fakeWorkspaces{"a": workspaceNamed("a", emailIntegration("api", domain.EmailProviderKindSES))}, testLogger(), config)
	require.NoError(t, worker.Start(context.Background()))
	eventually(t, func() bool { queue.mu.Lock(); defer queue.mu.Unlock(); return len(queue.waiting["a"]) == 0 }, "the email is claimed")
	start := time.Now()
	worker.Stop()
	assert.Less(t, time.Since(start), time.Second)
	assert.Error(t, worker.Start(context.Background()), "the previous run still sends an email")
	close(attempts.leave)
	eventually(t, func() bool { return worker.Start(context.Background()) == nil }, "it starts again once that email left")
	worker.Stop()
}

// Requirements: SEND-054.
func TestWorkspaceAlwaysBusyLeavesItsPlace(t *testing.T) {
	queue, attempts := &fakeQueue{effectsIn: "a"}, newFakeAttempts(true)
	config := quickConfig
	config.Visits = 1
	effects := &fakeBatches{run: func(_ context.Context, workspaceID string) (bool, error) { return workspaceID == "a", nil }}
	worker := newWorker(queue, newFakeIndex("a", "b"), attempts, &fakeBroadcasts{}, &fakeBatches{}, effects, &fakeBatches{}, &fakePurges{},
		fakeWorkspaces{"a": workspaceNamed("a", emailIntegration("api", domain.EmailProviderKindSES)), "b": workspaceNamed("b", emailIntegration("api", domain.EmailProviderKindSES))},
		testLogger(), config)
	queue.add("b", domain.SendRoleTransactional, "", 1)
	require.NoError(t, worker.Start(context.Background()))
	t.Cleanup(worker.Stop)
	eventually(t, func() bool { return len(attempts.started()) == 1 }, "the other workspace is visited")
	seen := effects.count("a")
	eventually(t, func() bool { return effects.count("a") > seen }, "the busy one is visited again")
}

// endlessAttempts gives the workspace "a" one email that is long to leave, and a new one each time
// a short one has left.
type endlessAttempts struct {
	*fakeAttempts
	queue *fakeQueue
	// long is set once the long one is chosen.
	long atomic.Bool
}

func (e *endlessAttempts) Run(ctx context.Context, workspaceID string, claim domain.SendClaim, claimedAt time.Time) {
	if workspaceID == "a" && !e.long.CompareAndSwap(false, true) {
		time.Sleep(time.Millisecond)
		e.queue.add("a", domain.SendRoleTransactional, "", 1)
		return
	}
	e.fakeAttempts.Run(ctx, workspaceID, claim, claimedAt)
}

// Requirements: SEND-054.
func TestWorkspaceWithEndlessEmailsLeavesItsPlace(t *testing.T) {
	queue := &fakeQueue{}
	attempts := &endlessAttempts{fakeAttempts: newFakeAttempts(false), queue: queue}
	config := quickConfig
	config.Visits, config.PollInterval, config.SweepInterval = 1, 200*time.Millisecond, 1
	// A look is longer than a short email: the workspace wants its place again as soon as it left it.
	sweep := &fakeBatches{run: func(_ context.Context, workspaceID string) (bool, error) {
		if workspaceID == "a" {
			time.Sleep(5 * time.Millisecond)
		}
		return false, nil
	}}
	workspaces := fakeWorkspaces{}
	for _, id := range []string{"a", "b", "c"} {
		workspaces[id] = workspaceNamed(id, emailIntegration("api", domain.EmailProviderKindSES))
	}
	worker := newWorker(queue, newFakeIndex("a"), attempts, &fakeBroadcasts{}, sweep, &fakeBatches{}, &fakeBatches{}, &fakePurges{}, workspaces, testLogger(), config)
	queue.add("a", domain.SendRoleTransactional, "", 3)
	require.NoError(t, worker.Start(context.Background()))
	t.Cleanup(worker.Stop)
	eventually(t, func() bool { return attempts.runningIn("a") == 1 }, "the busy workspace is visited")
	for _, id := range []string{"b", "c"} {
		queue.add(id, domain.SendRoleTransactional, "", 1)
		require.NoError(t, worker.WorkAdded(context.Background(), id, domain.SendRoleTransactional))
	}
	eventually(t, func() bool { return attempts.runningIn("b") == 1 && attempts.runningIn("c") == 1 }, "the others are visited too")
}

func TestWorkspacesAreVisitedInTurn(t *testing.T) {
	worker := newWorker(&fakeQueue{}, newFakeIndex(), newFakeAttempts(true), &fakeBroadcasts{}, &fakeBatches{}, &fakeBatches{}, &fakeBatches{}, &fakePurges{}, fakeWorkspaces{}, testLogger(), WorkerConfig{})
	due := []domain.SendWorkspaceWork{{WorkspaceID: "c"}, {WorkspaceID: "a"}, {WorkspaceID: "b"}}
	names := func() string {
		var order string
		for _, work := range worker.inTurn(due) {
			order += work.WorkspaceID
		}
		return order
	}
	assert.Equal(t, "abc", names())
	worker.last = "a"
	assert.Equal(t, "bca", names())
	worker.last = "c"
	assert.Equal(t, "abc", names())
}

func TestIntegrationToTestIsServedBeforeItsFallback(t *testing.T) {
	workspace := chainOf(emailIntegration("main", domain.EmailProviderKindSES), emailIntegration("backup", domain.EmailProviderKindSES))
	workspace.ID = "a"
	slices.Reverse(workspace.Integrations) // the fallback was added first
	queue := &fakeQueue{states: map[string]domain.IntegrationState{"main": {Breaker: domain.CircuitBreakerStateOpen, OpenUntil: time.Now().Add(-time.Second)}}}
	queue.add("a", domain.SendRoleTransactional, "", 1)
	attempts := newFakeAttempts(true)
	startWorker(t, queue, newFakeIndex("a"), attempts, fakeWorkspaces{"a": workspace}, quickConfig)
	eventually(t, func() bool { return len(attempts.started()) == 1 }, "the email leaves")
	claim := attempts.started()[0]
	assert.Equal(t, "main", claim.IntegrationID)
	assert.True(t, claim.Probe)
}

func TestPrimaryIsTestedBeforeAFallbackThatIsDownToo(t *testing.T) {
	for name, fallbackLeadsMarketing := range map[string]bool{"for every email": false, "that is the primary one of the other emails": true} {
		t.Run(name, func(t *testing.T) {
			workspace := chainOf(emailIntegration("main", domain.EmailProviderKindSES), emailIntegration("down", domain.EmailProviderKindSES), emailIntegration("works", domain.EmailProviderKindSES))
			workspace.ID = "a"
			if fallbackLeadsMarketing {
				workspace.Settings.MarketingEmailProviderID = "down"
			}
			// The fallback was added first.
			workspace.Integrations[0], workspace.Integrations[1] = workspace.Integrations[1], workspace.Integrations[0]
			testable := domain.IntegrationState{Breaker: domain.CircuitBreakerStateOpen, OpenUntil: time.Now().Add(-time.Second)}
			queue := &fakeQueue{states: map[string]domain.IntegrationState{"main": testable, "down": testable}}
			queue.add("a", domain.SendRoleTransactional, "", 1)
			attempts := newFakeAttempts(true)
			startWorker(t, queue, newFakeIndex("a"), attempts, fakeWorkspaces{"a": workspace}, quickConfig)
			eventually(t, func() bool { return len(attempts.started()) == 1 }, "the email leaves")
			assert.Equal(t, "main", attempts.started()[0].IntegrationID)
		})
	}
}

// waitingBehind fills a server of one slot with the workspace "first", then has "second" and
// "third" wait for it, in this order.
func waitingBehind(t *testing.T, queue *fakeQueue, second *domain.Workspace) *fakeAttempts {
	t.Helper()
	attempts, index := newFakeAttempts(false), newFakeIndex("first")
	config := quickConfig
	config.PerServer, config.PollInterval = 1, time.Minute
	worker := startWorker(t, queue, index, attempts, fakeWorkspaces{
		"first": workspaceNamed("first", emailIntegration("api", domain.EmailProviderKindSES)), "second": second,
		"third": workspaceNamed("third", emailIntegration("api", domain.EmailProviderKindSES)),
	}, config)
	queue.add("first", domain.SendRoleTransactional, "", 1)
	require.NoError(t, worker.WorkAdded(context.Background(), "first", domain.SendRoleTransactional))
	eventually(t, func() bool { return attempts.runningIn("first") == 1 }, "the server is full")
	for _, id := range []string{"second", "third"} {
		queue.add(id, domain.SendRoleTransactional, "", 1)
		require.NoError(t, worker.WorkAdded(context.Background(), id, domain.SendRoleTransactional))
		eventually(t, func() bool {
			worker.mu.Lock()
			defer worker.mu.Unlock()
			v := worker.visited[id]
			return v != nil && v.parked && worker.slots.isWaiting(id)
		}, "it waits")
	}
	return attempts
}

func TestWorkspacesThatFindNothingDoNotWakeEachOther(t *testing.T) {
	// More workspaces than slots: they keep waiting for each other until their emails are gone.
	queue, workspaces := &fakeQueue{slow: 2 * time.Millisecond}, fakeWorkspaces{}
	ids := []string{"a", "b", "c", "d", "e", "f"}
	const emails = 20
	for _, id := range ids {
		workspaces[id] = workspaceNamed(id, emailIntegration("api", domain.EmailProviderKindSES))
		queue.add(id, domain.SendRoleTransactional, "", emails)
	}
	config := quickConfig
	config.PerServer, config.PollInterval = 2, time.Minute
	attempts := newFakeAttempts(true)
	worker := startWorker(t, queue, newFakeIndex(ids...), attempts, workspaces, config)
	eventually(t, func() bool { return len(attempts.started()) == emails*len(ids) }, "every email leaves")
	eventually(t, func() bool {
		worker.mu.Lock()
		defer worker.mu.Unlock()
		return len(worker.visited) == 0
	}, "every visit ends")
}

func TestWorkspaceWhoseIntegrationStopsLeavesItsTurn(t *testing.T) {
	queue := &fakeQueue{}
	attempts := waitingBehind(t, queue, workspaceNamed("second", emailIntegration("stops", domain.EmailProviderKindSES)))
	queue.mu.Lock()
	queue.states = map[string]domain.IntegrationState{"stops": {Breaker: domain.CircuitBreakerStateOpen, OpenUntil: time.Now().Add(time.Minute)}}
	queue.mu.Unlock()
	attempts.gate <- struct{}{}
	eventually(t, func() bool { return attempts.runningIn("third") == 1 }, "the next workspace is served")
}

func TestSearchThatFindsNothingKeepsTheTurnOfItsWorkspace(t *testing.T) {
	// The integration that has nothing to send is to be tested: every look starts with it.
	queue := &fakeQueue{states: map[string]domain.IntegrationState{"idle": {Breaker: domain.CircuitBreakerStateOpen, OpenUntil: time.Now().Add(-time.Second)}}}
	attempts := waitingBehind(t, queue, workspaceNamed("second", emailIntegration("api", domain.EmailProviderKindSES), emailIntegration("idle", domain.EmailProviderKindSES)))
	attempts.gate <- struct{}{}
	eventually(t, func() bool { return attempts.runningIn("second")+attempts.runningIn("third") == 1 }, "the slot is taken")
	assert.Equal(t, 1, attempts.runningIn("second"), "by the workspace that came first")
	queue.mu.Lock()
	defer queue.mu.Unlock()
	assert.Positive(t, queue.searches["idle"])
}

func TestEmailsWithoutAnIntegrationHaveTheirTurn(t *testing.T) {
	const emails = 100
	queue, attempts := &fakeQueue{}, newFakeAttempts(true)
	queue.add("a", domain.SendRoleTransactional, "", emails)
	queue.add("a", domain.SendRoleMarketing, "deleted", 1)
	config := quickConfig
	config.PerWorkspace = 1
	startWorker(t, queue, newFakeIndex("a"), quickAttempts{attempts}, fakeWorkspaces{"a": workspaceNamed("a", emailIntegration("api", domain.EmailProviderKindSES))}, config)
	eventually(t, func() bool { return len(attempts.started()) == emails+1 }, "everything is served")
	turn := slices.IndexFunc(attempts.started(), func(claim domain.SendClaim) bool { return claim.Request.ForcedIntegrationID == "deleted" })
	assert.Less(t, turn, emails/2, "it does not wait for the end of the others")
}

func TestSearchLongerThanTheRoundsIsTheLast(t *testing.T) {
	queue, index, attempts := &fakeQueue{slow: 30 * time.Millisecond}, newFakeIndex("a"), newFakeAttempts(true)
	queue.add("a", domain.SendRoleTransactional, "", 1)
	worker := startWorker(t, queue, index, attempts, fakeWorkspaces{"a": workspaceNamed("a", emailIntegration("api", domain.EmailProviderKindSES))}, quickConfig)
	eventually(t, func() bool { return index.settledCount("a") > 0 }, "the visit ends")
	assert.Len(t, attempts.started(), 1)

	// An email announced during a search leaves.
	searches := func() int {
		queue.mu.Lock()
		defer queue.mu.Unlock()
		return queue.searches["api"]
	}
	require.NoError(t, worker.WorkAdded(context.Background(), "a", domain.SendRoleTransactional))
	before := searches()
	eventually(t, func() bool { return searches() > before }, "it searches again")
	queue.add("a", domain.SendRoleTransactional, "", 1)
	require.NoError(t, worker.WorkAdded(context.Background(), "a", domain.SendRoleTransactional))
	eventually(t, func() bool { return len(attempts.started()) == 2 }, "the email leaves")
}

func TestRetryThatComesDueDuringALongSendLeaves(t *testing.T) {
	queue, attempts := &fakeQueue{}, newFakeAttempts(false)
	queue.add("a", domain.SendRoleTransactional, "", 1)
	startWorker(t, queue, newFakeIndex("a"), attempts, fakeWorkspaces{"a": workspaceNamed("a", emailIntegration("api", domain.EmailProviderKindSES))}, quickConfig)
	eventually(t, func() bool { return attempts.runningIn("a") == 1 }, "an email is leaving")
	queue.add("a", domain.SendRoleTransactional, "", 1) // nobody announces it
	eventually(t, func() bool { return attempts.runningIn("a") == 2 }, "the other one leaves as well")
}

func TestWorkspaceThatWaitsForATokenIsVisitedOnTime(t *testing.T) {
	integration := emailIntegration("api", domain.EmailProviderKindSES)
	integration.EmailProvider.RateLimitPerMinute = 40
	queue, attempts := &fakeQueue{}, newFakeAttempts(true)
	queue.add("a", domain.SendRoleTransactional, "", 2)
	config := quickConfig
	config.PollInterval = time.Minute
	started := time.Now()
	startWorker(t, queue, newFakeIndex("a"), attempts, fakeWorkspaces{"a": workspaceNamed("a", integration)}, config)
	eventually(t, func() bool { return len(attempts.started()) == 2 }, "the second email leaves with its token, without a periodic round")
	assert.GreaterOrEqual(t, time.Since(started), 1400*time.Millisecond, "and not before")
}

// Requirements: SEND-049.
func TestStopWaitsForTheLongestAttemptByDefault(t *testing.T) {
	assert.Equal(t, 40*time.Second, WorkerConfig{}.withDefaults().StopTimeout)
}
