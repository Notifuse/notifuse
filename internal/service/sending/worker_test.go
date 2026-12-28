package sending

import (
	"context"
	"errors"
	"fmt"
	"sync"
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

func (q *fakeQueue) Claim(ctx context.Context, workspaceID string, query domain.SendClaimQuery) ([]domain.SendClaim, error) {
	return q.take(ctx, workspaceID, query.Limit, query.IntegrationID, func(request domain.SendRequest) bool {
		required := request.RequiredIntegrationID()
		return request.Role == query.Role && (required == query.IntegrationID || required == "" && query.SendsRole)
	})
}

func (q *fakeQueue) ClaimWithoutIntegration(ctx context.Context, workspaceID string, known []string, limit int) ([]domain.SendClaim, error) {
	return q.take(ctx, workspaceID, limit, "", func(request domain.SendRequest) bool {
		required := request.RequiredIntegrationID()
		for _, id := range known {
			if required == id {
				return false
			}
		}
		return required != ""
	})
}

func (q *fakeQueue) NextDue(_ context.Context, workspaceID string, _ []domain.SendRole) (domain.SendNextDue, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	now := time.Now()
	var next domain.SendNextDue
	if len(q.waiting[workspaceID]) > 0 || workspaceID == q.effectsIn {
		next.General = &now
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
		if row.due {
			due = append(due, domain.SendWorkspaceWork{WorkspaceID: id, HintSeq: row.hint})
		}
	}
	return due, nil
}

func (i *fakeIndex) Settle(_ context.Context, work domain.SendWorkspaceWork, next domain.SendNextDue) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	if row := i.rows[work.WorkspaceID]; row.hint == work.HintSeq {
		row.due = next.General != nil || next.Transactional != nil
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

func (b *fakeBatches) count(workspaceID string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.calls[workspaceID]
}

var quickConfig = WorkerConfig{PollInterval: 5 * time.Millisecond, StopTimeout: 2 * time.Second}

func startWorker(t *testing.T, queue *fakeQueue, index *fakeIndex, attempts attemptRunner, workspaces fakeWorkspaces, config WorkerConfig) *Worker {
	t.Helper()
	worker := newWorker(queue, index, attempts, &fakeBatches{}, &fakeBatches{}, workspaces, testLogger(), config)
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
	worker := newWorker(queue, newFakeIndex("a", "b"), attempts, &fakeBatches{}, effects, fakeWorkspaces{"a": workspaceNamed("a", api), "b": workspaceNamed("b", api)}, testLogger(), quickConfig)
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
	sweep := &fakeBatches{}
	index := newFakeIndex("a")
	worker := newWorker(&fakeQueue{}, index, newFakeAttempts(true), sweep, effects, fakeWorkspaces{"a": workspaceNamed("a")}, testLogger(), quickConfig)
	require.NoError(t, worker.Start(context.Background()))
	defer worker.Stop()
	eventually(t, func() bool { return index.settledCount("a") == 1 }, "the workspace is settled")
	assert.Equal(t, 4, effects.count("a"))
	assert.Equal(t, 1, sweep.count("a"), "a busy workspace is not swept at each look")
}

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

func TestStopDoesNotWaitForever(t *testing.T) {
	queue, attempts := &fakeQueue{}, &stubbornAttempts{leave: make(chan struct{})}
	queue.add("a", domain.SendRoleMarketing, "", 1)
	config := quickConfig
	config.StopTimeout = 50 * time.Millisecond
	worker := newWorker(queue, newFakeIndex("a"), attempts, &fakeBatches{}, &fakeBatches{}, fakeWorkspaces{"a": workspaceNamed("a", emailIntegration("api", domain.EmailProviderKindSES))}, testLogger(), config)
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

func TestWorkspaceAlwaysBusyLeavesItsPlace(t *testing.T) {
	queue, attempts := &fakeQueue{effectsIn: "a"}, newFakeAttempts(true)
	config := quickConfig
	config.Visits = 1
	effects := &fakeBatches{run: func(_ context.Context, workspaceID string) (bool, error) { return workspaceID == "a", nil }}
	worker := newWorker(queue, newFakeIndex("a", "b"), attempts, &fakeBatches{}, effects,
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
}

func (e *endlessAttempts) Run(ctx context.Context, workspaceID string, claim domain.SendClaim, claimedAt time.Time) {
	if workspaceID == "a" && e.runningIn("a") > 0 {
		time.Sleep(time.Millisecond)
		e.queue.add("a", domain.SendRoleTransactional, "", 1)
		return
	}
	e.fakeAttempts.Run(ctx, workspaceID, claim, claimedAt)
}

func TestWorkspaceWithEndlessEmailsLeavesItsPlace(t *testing.T) {
	queue := &fakeQueue{}
	attempts := &endlessAttempts{newFakeAttempts(false), queue}
	config := quickConfig
	config.Visits, config.PollInterval = 1, 200*time.Millisecond
	// A look is longer than a short email: the workspace wants its place again as soon as it left it.
	effects := &fakeBatches{run: func(_ context.Context, workspaceID string) (bool, error) {
		if workspaceID == "a" {
			time.Sleep(5 * time.Millisecond)
		}
		return false, nil
	}}
	workspaces := fakeWorkspaces{}
	for _, id := range []string{"a", "b", "c"} {
		workspaces[id] = workspaceNamed(id, emailIntegration("api", domain.EmailProviderKindSES))
	}
	worker := newWorker(queue, newFakeIndex("a"), attempts, &fakeBatches{}, effects, workspaces, testLogger(), config)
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
	worker := newWorker(&fakeQueue{}, newFakeIndex(), newFakeAttempts(true), &fakeBatches{}, &fakeBatches{}, fakeWorkspaces{}, testLogger(), WorkerConfig{})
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
