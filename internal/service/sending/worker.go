package sending

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/pkg/logger"
)

// WorkerConfig bounds what a Worker does at the same time. A zero field takes its default.
type WorkerConfig struct {
	// PerIntegration is how many emails of one integration leave at the same time, and PerSMTP
	// how many when it is an SMTP relay.
	PerIntegration int
	PerSMTP        int
	// PerWorkspace and PerServer bound the emails of a workspace, and of this server.
	PerWorkspace int
	PerServer    int
	// Visits is how many workspaces this server looks at in the same time.
	Visits int
	// PollInterval is how often the worker asks which workspaces have work.
	PollInterval time.Duration
	// StaleAfter is how long a workspace nobody announced can go without a visit.
	StaleAfter time.Duration
	// SweepInterval is how often a busy workspace is swept.
	SweepInterval time.Duration
	// StepTimeout bounds one look at a workspace.
	StepTimeout time.Duration
	// StopTimeout is how long Stop waits for the emails that are leaving.
	StopTimeout time.Duration
}

func (c WorkerConfig) withDefaults() WorkerConfig {
	number := func(field *int, value int) {
		if *field == 0 {
			*field = value
		}
	}
	duration := func(field *time.Duration, value time.Duration) {
		if *field == 0 {
			*field = value
		}
	}
	number(&c.PerIntegration, 10)
	number(&c.PerSMTP, 1)
	number(&c.PerWorkspace, 20)
	number(&c.PerServer, 100)
	number(&c.Visits, 20)
	duration(&c.PollInterval, time.Second)
	duration(&c.StaleAfter, time.Minute)
	duration(&c.SweepInterval, 10*time.Second)
	duration(&c.StepTimeout, 15*time.Second)
	duration(&c.StopTimeout, transmitTimeout+concludeTimeout)
	return c
}

// failedVisitPause is how long a workspace that could not be looked at is left alone.
const failedVisitPause = 5 * time.Second

// wakeSpacing is how long the worker waits for other emails after the one that woke it.
const wakeSpacing = 50 * time.Millisecond

// attemptRunner runs one attempt (Attempts).
type attemptRunner interface {
	Run(ctx context.Context, workspaceID string, claim domain.SendClaim, claimedAt time.Time)
}

// batchRunner does one batch of work in a workspace, and reports whether to call it again at
// once (Sweep, Effects).
type batchRunner interface {
	Run(ctx context.Context, workspaceID string) (bool, error)
}

// Worker sends the emails of every workspace. Each server runs one.
type Worker struct {
	queue      QueueStore
	index      WorkIndex
	attempts   attemptRunner
	sweep      batchRunner
	effects    batchRunner
	workspaces Workspaces
	logger     logger.Logger
	config     WorkerConfig

	slots  *slots
	visits chan struct{}
	wake   chan struct{}

	mu      sync.Mutex
	cancel  context.CancelFunc
	done    chan struct{}
	visited map[string]*visit
	// paused holds the workspaces whose last visit failed, until when.
	paused map[string]time.Time
	// touched holds the workspaces where an email was concluded since the last round, which the
	// index does not know yet.
	touched map[string]struct{}
	// runs holds, for each integration, the transactional emails sent since the last marketing one.
	runs map[slotKey]int
	// crowded is set while a round waits for a place.
	crowded bool
	// last is the last workspace a round started with: the next round starts after it.
	last string
}

// visit is a workspace being looked at: it lasts as long as there is something to do there.
type visit struct {
	nudge chan struct{}
	// inFlight counts the attempts under way (guarded by Worker.mu).
	inFlight int
	// next is the integration the next look starts with, so that none is always last.
	next      int
	lastSweep time.Time
}

func (v *visit) wake() {
	select {
	case v.nudge <- struct{}{}:
	default:
	}
}

// NewWorker returns a Worker.
func NewWorker(queue QueueStore, index WorkIndex, attempts *Attempts, sweep *Sweep, effects *Effects, workspaces Workspaces, logger logger.Logger, config WorkerConfig) *Worker {
	return newWorker(queue, index, attempts, sweep, effects, workspaces, logger, config)
}

func newWorker(queue QueueStore, index WorkIndex, attempts attemptRunner, sweep, effects batchRunner, workspaces Workspaces, logger logger.Logger, config WorkerConfig) *Worker {
	config = config.withDefaults()
	return &Worker{
		queue: queue, index: index, attempts: attempts, sweep: sweep, effects: effects, workspaces: workspaces, logger: logger, config: config,
		slots: newSlots(config.PerWorkspace, config.PerServer), visits: make(chan struct{}, config.Visits), wake: make(chan struct{}, 1),
		visited: map[string]*visit{}, paused: map[string]time.Time{}, touched: map[string]struct{}{}, runs: map[slotKey]int{},
	}
}

var _ Hints = (*Worker)(nil)

// WorkAdded announces work to every server, and wakes this one.
func (w *Worker) WorkAdded(ctx context.Context, workspaceID string, role domain.SendRole) error {
	err := w.index.WorkAdded(ctx, workspaceID, role)
	w.wakeUp()
	return err
}

// wakeUp starts a round soon.
func (w *Worker) wakeUp() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// Start starts the worker. It does nothing when it already runs.
func (w *Worker) Start(ctx context.Context) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.done != nil {
		select {
		case <-w.done:
		default:
			if w.cancel != nil {
				return nil
			}
			return errors.New("the sending worker is still finishing its previous run")
		}
	}
	ctx, w.cancel = context.WithCancel(ctx)
	done := make(chan struct{})
	w.done = done
	go func() {
		defer close(done)
		var running sync.WaitGroup
		w.loop(ctx, &running)
		running.Wait()
	}()
	return nil
}

// Stop stops claiming emails. Those that have not started to leave go back to the queue; it
// waits for the others, for StopTimeout at most.
func (w *Worker) Stop() {
	w.mu.Lock()
	cancel, done := w.cancel, w.done
	w.cancel = nil
	w.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	select {
	case <-done:
	case <-time.After(w.config.StopTimeout):
		w.logger.Error("The sending worker stopped with emails still leaving, they are tried again when their lease ends")
	}
}

func (w *Worker) loop(ctx context.Context, running *sync.WaitGroup) {
	ticker := time.NewTicker(w.config.PollInterval)
	defer ticker.Stop()
	for {
		w.round(ctx, running)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-w.wake:
			// The emails taken in the next moment share one round.
			select {
			case <-ctx.Done():
				return
			case <-time.After(wakeSpacing):
			}
		}
	}
}

// round starts a visit in the workspaces that have work.
func (w *Worker) round(ctx context.Context, running *sync.WaitGroup) {
	w.announceTouched(ctx)
	readCtx, cancel := context.WithTimeout(ctx, w.config.StepTimeout)
	due, err := w.index.DueWorkspaces(readCtx, w.config.StaleAfter)
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			w.logger.WithField("error", err.Error()).Error("Failed to list the workspaces that have emails to send")
		}
		return
	}
	for _, work := range w.inTurn(due) {
		w.mu.Lock()
		current, visited := w.visited[work.WorkspaceID]
		paused := time.Now().Before(w.paused[work.WorkspaceID])
		w.mu.Unlock()
		if visited {
			current.wake()
			continue
		}
		if paused {
			continue
		}
		waited, ok := w.takePlace(ctx)
		if !ok {
			return
		}
		v := &visit{nudge: make(chan struct{}, 1)}
		w.mu.Lock()
		w.visited[work.WorkspaceID] = v
		delete(w.paused, work.WorkspaceID)
		w.last = work.WorkspaceID
		w.mu.Unlock()
		running.Add(1)
		go func() {
			defer running.Done()
			w.visit(ctx, running, work, v)
		}()
		if waited {
			w.wakeUp() // what is due has changed: the next round goes on from here
			return
		}
	}
}

// takePlace takes a place for a visit. When there is none it waits for the next one, before the
// visits under way that want theirs again.
func (w *Worker) takePlace(ctx context.Context) (waited, ok bool) {
	select {
	case w.visits <- struct{}{}:
		return false, true
	default:
	}
	w.setCrowded(true)
	defer w.setCrowded(false)
	select {
	case w.visits <- struct{}{}:
		return true, true
	case <-ctx.Done():
		return true, false
	}
}

func (w *Worker) setCrowded(crowded bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.crowded = crowded
}

// inTurn returns the workspaces in the order to visit them: the one after the last visited
// first.
func (w *Worker) inTurn(due []domain.SendWorkspaceWork) []domain.SendWorkspaceWork {
	due = slices.SortedFunc(slices.Values(due), func(a, b domain.SendWorkspaceWork) int { return strings.Compare(a.WorkspaceID, b.WorkspaceID) })
	w.mu.Lock()
	defer w.mu.Unlock()
	for i, work := range due {
		if work.WorkspaceID > w.last {
			return slices.Concat(due[i:], due[:i])
		}
	}
	return due
}

// announceTouched tells the index about the workspaces where emails were concluded: a retry can
// be due sooner than it thinks, and effects may wait.
func (w *Worker) announceTouched(ctx context.Context) {
	w.mu.Lock()
	touched := w.touched
	w.touched = map[string]struct{}{}
	w.mu.Unlock()
	for workspaceID := range touched {
		if err := w.index.WorkAdded(ctx, workspaceID, domain.SendRoleMarketing); err != nil {
			w.logger.WithFields(map[string]interface{}{"workspace_id": workspaceID, "error": err.Error()}).
				Warn("Failed to announce the work of a workspace, the periodic visit will find it")
		}
	}
}

// visit works in a workspace until there is nothing left to do there now. The visit gives its
// place to another one while it only waits for its emails to leave.
func (w *Worker) visit(ctx context.Context, running *sync.WaitGroup, work domain.SendWorkspaceWork, v *visit) {
	defer func() {
		w.slots.leave(work.WorkspaceID)
		w.mu.Lock()
		delete(w.visited, work.WorkspaceID)
		w.mu.Unlock()
	}()
	holding := true
	defer func() {
		if holding {
			<-w.visits
		}
	}()
	for {
		if !holding {
			select {
			case w.visits <- struct{}{}:
				holding = true
			case <-ctx.Done():
				return
			}
		}
		more, err := w.look(ctx, running, work.WorkspaceID, v)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			w.pause(work.WorkspaceID, err)
			return
		}
		w.mu.Lock()
		idle, crowded := v.inFlight == 0, w.crowded
		w.mu.Unlock()
		if more && !crowded {
			continue
		}
		if idle && !w.slots.isWaiting(work.WorkspaceID) {
			w.settle(ctx, work)
			return
		}
		<-w.visits
		holding = false
		select {
		case <-v.nudge:
		case <-ctx.Done():
			return
		}
	}
}

func (w *Worker) pause(workspaceID string, err error) {
	w.mu.Lock()
	w.paused[workspaceID] = time.Now().Add(failedVisitPause)
	w.mu.Unlock()
	if !errors.Is(err, domain.ErrSendingDraining) {
		w.logger.WithFields(map[string]interface{}{"workspace_id": workspaceID, "error": err.Error()}).
			Error("Failed to work on the emails of a workspace, it is tried again shortly")
	}
}

// look claims what the free slots allow, then carries out effects and sweeps. It reports
// whether to look again at once.
func (w *Worker) look(ctx context.Context, running *sync.WaitGroup, workspaceID string, v *visit) (bool, error) {
	stepCtx, cancel := context.WithTimeout(ctx, w.config.StepTimeout)
	defer cancel()

	workspace, err := w.workspaces.GetByID(stepCtx, workspaceID)
	if err != nil {
		return false, err
	}
	if err := w.claim(ctx, stepCtx, running, workspace, v); err != nil {
		return false, err
	}
	effectsAgain, err := w.effects.Run(stepCtx, workspaceID)
	if err != nil {
		return false, err
	}
	sweepAgain := false
	if time.Since(v.lastSweep) >= w.config.SweepInterval {
		if sweepAgain, err = w.sweep.Run(stepCtx, workspaceID); err != nil {
			return false, err
		}
		if !sweepAgain {
			v.lastSweep = time.Now()
		}
	}
	return sweepAgain || effectsAgain, nil
}

// claimable is an integration with the roles it serves.
type claimable struct {
	id    string
	limit int
	roles map[domain.SendRole]bool
}

func (w *Worker) claimables(workspace *domain.Workspace) []claimable {
	served := map[string]map[domain.SendRole]bool{}
	for _, role := range []domain.SendRole{domain.SendRoleTransactional, domain.SendRoleMarketing} {
		provider, id, err := workspace.GetEmailProviderWithIntegrationID(role == domain.SendRoleMarketing)
		if err != nil || provider == nil || provider.Kind == "" {
			continue
		}
		if served[id] == nil {
			served[id] = map[domain.SendRole]bool{}
		}
		served[id][role] = true
	}
	var list []claimable
	for _, integration := range workspace.Integrations {
		if integration.Type != domain.IntegrationTypeEmail {
			continue
		}
		limit := w.config.PerIntegration
		if integration.EmailProvider.Kind == domain.EmailProviderKindSMTP {
			limit = w.config.PerSMTP
		}
		list = append(list, claimable{id: integration.ID, limit: limit, roles: served[integration.ID]})
	}
	return list
}

func (w *Worker) claim(ctx, stepCtx context.Context, running *sync.WaitGroup, workspace *domain.Workspace, v *visit) error {
	list := w.claimables(workspace)
	known := make([]string, len(list))
	for i := range list {
		known[i] = list[i].id
	}
	first := v.next
	v.next++
	for i := range list {
		if err := w.claimFor(ctx, stepCtx, running, workspace.ID, list[(first+i)%len(list)], v); err != nil {
			return err
		}
	}

	// These only need a write, but take a slot as well: "" stands for their integration.
	key := slotKey{workspace.ID, ""}
	got := w.slots.take(key, w.config.PerIntegration)
	if got == 0 {
		return nil
	}
	claimedAt := time.Now()
	claims, err := w.queue.ClaimWithoutIntegration(stepCtx, workspace.ID, known, got)
	w.start(ctx, running, key, v, claims, claimedAt, got)
	return err
}

// claimFor fills the free slots of an integration: two transactional emails for one marketing
// email, and the slots one role leaves go to the other.
func (w *Worker) claimFor(ctx, stepCtx context.Context, running *sync.WaitGroup, workspaceID string, integration claimable, v *visit) error {
	key := slotKey{workspaceID, integration.id}
	got := w.slots.take(key, integration.limit)
	if got == 0 {
		return nil
	}
	claimedAt := time.Now()
	var claims []domain.SendClaim
	take := func(role domain.SendRole, limit int) (int, error) {
		if limit <= 0 {
			return 0, nil
		}
		taken, err := w.queue.Claim(stepCtx, workspaceID, domain.SendClaimQuery{
			Role: role, IntegrationID: integration.id, SendsRole: integration.roles[role], Limit: limit,
		})
		claims = append(claims, taken...)
		return len(taken), err
	}

	w.mu.Lock()
	run := w.runs[key]
	w.mu.Unlock()
	forTransactional, forMarketing := shareSlots(got, run)
	transactional, err := take(domain.SendRoleTransactional, forTransactional)
	marketing := 0
	if err == nil {
		marketing, err = take(domain.SendRoleMarketing, got-transactional)
	}
	// Transactional emails take what marketing left, when they had used their whole share.
	if left := got - transactional - marketing; err == nil && left > 0 && transactional == forTransactional && forMarketing > 0 {
		var extra int
		extra, err = take(domain.SendRoleTransactional, left)
		transactional += extra
	}
	w.mu.Lock()
	if run = runAfter(run, transactional, marketing); run == 0 {
		delete(w.runs, key)
	} else {
		w.runs[key] = run
	}
	w.mu.Unlock()
	w.start(ctx, running, key, v, claims, claimedAt, got)
	return err
}

// start runs the attempts, and gives back the slots they do not use.
func (w *Worker) start(ctx context.Context, running *sync.WaitGroup, key slotKey, v *visit, claims []domain.SendClaim, claimedAt time.Time, taken int) {
	w.mu.Lock()
	v.inFlight += len(claims)
	w.mu.Unlock()
	if unused := taken - len(claims); unused > 0 {
		w.release(key, unused)
	}
	for _, claim := range claims {
		running.Add(1)
		go func() {
			defer running.Done()
			defer func() {
				// The slot is free before the attempt stops counting: a visit that finds none
				// waits for this one, and does not end.
				w.release(key, 1)
				w.mu.Lock()
				v.inFlight--
				w.touched[key.workspaceID] = struct{}{}
				w.mu.Unlock()
				v.wake()
			}()
			w.attempts.Run(ctx, key.workspaceID, claim, claimedAt)
		}()
	}
}

// release gives slots back and wakes the workspace that waits for one.
func (w *Worker) release(key slotKey, count int) {
	waiting := w.slots.release(key, count)
	if waiting == "" {
		return
	}
	w.mu.Lock()
	v := w.visited[waiting]
	w.mu.Unlock()
	if v != nil {
		v.wake()
	}
}

// settle tells the index when the workspace has work again.
func (w *Worker) settle(ctx context.Context, work domain.SendWorkspaceWork) {
	settleCtx, cancel := context.WithTimeout(ctx, w.config.StepTimeout)
	defer cancel()
	next, err := w.nextDue(settleCtx, work.WorkspaceID)
	if err == nil {
		err = w.index.Settle(settleCtx, work, next)
	}
	if err != nil && ctx.Err() == nil {
		w.pause(work.WorkspaceID, err)
	}
}

func (w *Worker) nextDue(ctx context.Context, workspaceID string) (domain.SendNextDue, error) {
	workspace, err := w.workspaces.GetByID(ctx, workspaceID)
	if err != nil {
		return domain.SendNextDue{}, err
	}
	var served []domain.SendRole
	for _, integration := range w.claimables(workspace) {
		for role := range integration.roles {
			served = append(served, role)
		}
	}
	return w.queue.NextDue(ctx, workspaceID, served)
}
