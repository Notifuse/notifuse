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
	number(&c.PerIntegration, 25)
	number(&c.PerSMTP, 1)
	number(&c.PerWorkspace, 33)
	number(&c.PerServer, 100)
	number(&c.Visits, 20)
	duration(&c.PollInterval, time.Second)
	duration(&c.StaleAfter, time.Minute)
	duration(&c.SweepInterval, 10*time.Second)
	duration(&c.StepTimeout, 15*time.Second)
	duration(&c.StopTimeout, authorizeTimeout+transmitTimeout+concludeTimeout)
	return c
}

// shortWait is how long a visit waits for the next token of an integration, instead of leaving
// the workspace to a later round.
const shortWait = time.Second

// A search that finds nothing reads every email that is due. While others leave, the next one waits
// restFactor times as long as it took, so that a long queue does not hold back the integrations
// that have emails; and maxRest at most.
const (
	restFactor = 20
	maxRest    = time.Second
)

// withoutIntegrationAtOnce is how many emails that no integration can send are given up at once
// in a workspace.
const withoutIntegrationAtOnce = 5

// failedVisitPause is how long a workspace that could not be looked at is left alone.
const failedVisitPause = 5 * time.Second

// wakeSpacing is how long the worker waits for other emails after the one that woke it.
const wakeSpacing = 50 * time.Millisecond

// effectSpacing is how long the effects that come after a batch wait for each other. While emails
// leave there are some at any moment, and carrying them out a few at a time would keep one of the
// few connections of the workspace.
const effectSpacing = 100 * time.Millisecond

// attemptRunner runs one attempt (Attempts).
type attemptRunner interface {
	Run(ctx context.Context, workspaceID string, claim domain.SendClaim, claimedAt time.Time)
}

// batchRunner does one batch of work in a workspace, and reports whether to call it again at
// once (Sweep, Effects, ChainAlerts).
type batchRunner interface {
	Run(ctx context.Context, workspaceID string) (bool, error)
}

// effectRunner is a batchRunner that can leave work running behind it (Effects).
type effectRunner interface {
	batchRunner
	// Wait waits for that work.
	Wait()
}

// broadcastRunner moves the broadcasts of a workspace forward (Broadcasts).
type broadcastRunner interface {
	// Run returns in how long the next broadcast is due, or 0 when none is.
	Run(ctx context.Context, workspaceID string, moved func()) (time.Duration, error)
}

// purgeRunner goes on with the purge of a workspace (Maintenance).
type purgeRunner interface {
	Run(ctx context.Context, workspaceID string)
}

// Worker sends the emails of every workspace. Each server runs one.
type Worker struct {
	queue       QueueStore
	index       WorkIndex
	attempts    attemptRunner
	broadcasts  broadcastRunner
	sweep       batchRunner
	effects     effectRunner
	alerts      batchRunner
	maintenance purgeRunner
	limits      *limits
	workspaces  Workspaces
	logger      logger.Logger
	config      WorkerConfig

	slots  *slots
	visits chan struct{}
	wake   chan struct{}

	mu      sync.Mutex
	cancel  context.CancelFunc
	done    chan struct{}
	visited map[string]*visit
	// broadcasting holds the workspaces whose broadcasts are worked on, one run each: copies of two large
	// audiences would hold all the connections of a workspace.
	broadcasting map[string]bool
	// purging holds the workspaces being purged, one run each.
	purging map[string]bool
	// paused holds the workspaces whose last visit failed, until when.
	paused map[string]time.Time
	// touched holds the workspaces where an email was concluded, or something came back, since the last
	// round, which the index does not know yet.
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
	// inFlight counts the attempts under way, and withoutIntegration those of the emails that no
	// integration can send (guarded by Worker.mu, like the next five).
	inFlight, withoutIntegration int
	// hint is the last announcement a round saw, and parked is set while the visit waits for
	// something to do. A round only wakes a visit that waits, or that has not seen an
	// announcement: a look longer than the time between two rounds would otherwise never be the last.
	hint   int64
	parked bool
	// effectsAdded is set when there can be effects nobody looked for, applying while some are
	// carried out, and effectsErr when that failed.
	effectsAdded, applying bool
	effectsErr             error
	// broadcastsSeen is set once the broadcasts were looked at. They are again when broadcastsAt comes, a
	// zero time being never, and when work was announced since the announcement broadcastsHint.
	broadcastsSeen bool
	broadcastsAt   time.Time
	broadcastsHint int64
	broadcastsErr  error
	// next is the integration the next look starts with, so that none is always last.
	next      int
	lastSweep time.Time
	lastPurge time.Time
	// restUntil is when to search again for the emails of an integration that had none, and rested
	// is set when the last look left one alone for that.
	restUntil map[string]time.Time
	rested    bool
	// waits is set when the last look asked for a slot that the server did not have.
	waits bool
	// seen is what the last look found.
	seen *view
}

func (v *visit) wake() {
	select {
	case v.nudge <- struct{}{}:
	default:
	}
}

// rest leaves an integration that had nothing to send alone for a moment, after a search that took
// some time.
func (v *visit) rest(integrationID string, took time.Duration) {
	v.restUntil[integrationID] = time.Now().Add(min(restFactor*took, maxRest))
}

// rests reports whether an integration is left alone, and has the visit come back to it.
func (v *visit) rests(integrationID string) bool {
	left := time.Until(v.restUntil[integrationID])
	if left <= 0 {
		return false
	}
	v.seen.lookIn(left)
	v.rested = true
	return true
}

// NewWorker returns a Worker.
func NewWorker(queue QueueStore, index WorkIndex, attempts *Attempts, broadcasts *Broadcasts, sweep *Sweep, effects *Effects, alerts *ChainAlerts, maintenance *Maintenance, workspaces Workspaces, logger logger.Logger, config WorkerConfig) *Worker {
	return newWorker(queue, index, attempts, broadcasts, sweep, effects, alerts, maintenance, workspaces, logger, config)
}

func newWorker(queue QueueStore, index WorkIndex, attempts attemptRunner, broadcasts broadcastRunner, sweep batchRunner, effects effectRunner, alerts batchRunner, maintenance purgeRunner, workspaces Workspaces, logger logger.Logger, config WorkerConfig) *Worker {
	config = config.withDefaults()
	return &Worker{
		queue: queue, index: index, attempts: attempts, broadcasts: broadcasts, sweep: sweep, effects: effects, alerts: alerts, maintenance: maintenance, limits: newLimits(queue), workspaces: workspaces, logger: logger, config: config,
		slots: newSlots(config.PerWorkspace, config.PerServer), visits: make(chan struct{}, config.Visits), wake: make(chan struct{}, 1),
		visited: map[string]*visit{}, broadcasting: map[string]bool{}, purging: map[string]bool{}, paused: map[string]time.Time{}, touched: map[string]struct{}{}, runs: map[slotKey]int{},
	}
}

var _ Hints = (*Worker)(nil)

// WorkAdded announces work to every server, and wakes this one.
func (w *Worker) WorkAdded(ctx context.Context, workspaceID string, role domain.SendRole) error {
	err := w.index.WorkAdded(ctx, workspaceID, role)
	w.wakeUp()
	return err
}

// Touch has the next round announce a workspace where something came back. Opens come by the thousand: they
// share one announcement.
func (w *Worker) Touch(workspaceID string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.touched[workspaceID] = struct{}{}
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
		w.effects.Wait()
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
		news := visited && (current.parked || current.hint != work.HintSeq)
		if visited && current.hint != work.HintSeq {
			current.hint = work.HintSeq
			current.effectsAdded = true // what was announced can be the news of an email
		}
		paused := time.Now().Before(w.paused[work.WorkspaceID])
		w.mu.Unlock()
		if visited {
			if news {
				current.wake()
			}
			continue
		}
		if paused {
			continue
		}
		waited, ok := w.takePlace(ctx)
		if !ok {
			return
		}
		v := &visit{nudge: make(chan struct{}, 1), hint: work.HintSeq, effectsAdded: true, restUntil: map[string]time.Time{}}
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
		w.wakeVisit(w.slots.leave(work.WorkspaceID))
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
		idle, crowded := v.inFlight == 0 && !v.applying && !w.broadcasting[work.WorkspaceID], w.crowded
		w.mu.Unlock()
		if more && !crowded {
			continue
		}
		if idle && v.rested && len(v.nudge) == 0 {
			clear(v.restUntil) // the visit does not end before it searched everywhere
			continue
		}
		short := v.seen.lookAgain > 0 && v.seen.lookAgain <= shortWait
		// An email that left during the look has freed its slot for another one.
		if idle && !short && len(v.nudge) == 0 && !w.slots.isWaiting(work.WorkspaceID) {
			w.settle(ctx, work, v.seen)
			return
		}
		<-w.visits
		holding = false
		w.setParked(v, true)
		var again <-chan time.Time
		if v.seen.lookAgain > 0 {
			again = time.After(v.seen.lookAgain)
		}
		select {
		case <-v.nudge:
		case <-again:
		case <-ctx.Done():
			return
		}
		w.setParked(v, false)
	}
}

func (w *Worker) setParked(v *visit, parked bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	v.parked = parked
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

// look claims what the free slots allow, starts to carry out the effects and sweeps. It reports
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
	if err := w.moveBroadcasts(ctx, running, workspaceID, v); err != nil {
		return false, err
	}
	if time.Since(v.lastPurge) >= w.config.SweepInterval { // a sweep that goes on for hours does not hold it
		v.lastPurge = time.Now()
		w.purge(ctx, running, workspaceID)
	}
	again := false
	if time.Since(v.lastSweep) >= w.config.SweepInterval {
		if again, err = w.sweep.Run(stepCtx, workspaceID); err != nil {
			return false, err
		}
		if _, err := w.alerts.Run(stepCtx, workspaceID); err != nil {
			return false, err
		}
		if !again {
			v.lastSweep = time.Now()
		}
		w.mu.Lock()
		v.effectsAdded = true
		w.mu.Unlock()
	}
	return again, w.apply(ctx, running, workspaceID, v)
}

// apply carries out the effects of a workspace beside its claims: there can be more of them than
// emails, and a free slot does not wait for them. It returns why the previous ones failed.
func (w *Worker) apply(ctx context.Context, running *sync.WaitGroup, workspaceID string, v *visit) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if v.effectsErr != nil || v.applying || !v.effectsAdded {
		return v.effectsErr
	}
	v.applying, v.effectsAdded = true, false
	running.Add(1)
	go func() {
		defer running.Done()
		var err error
		for again := true; again && err == nil && ctx.Err() == nil; {
			stepCtx, cancel := context.WithTimeout(ctx, w.config.StepTimeout)
			again, err = w.effects.Run(stepCtx, workspaceID)
			cancel()
		}
		select {
		case <-time.After(effectSpacing):
		case <-ctx.Done():
		}
		w.mu.Lock()
		v.applying, v.effectsErr = false, err
		v.wake() // under the lock, like the end of an attempt
		w.mu.Unlock()
	}()
	return nil
}

// purge goes on with the purge of a workspace beside its claims. Neither they nor the end of the visit wait
// for it.
func (w *Worker) purge(ctx context.Context, running *sync.WaitGroup, workspaceID string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.purging[workspaceID] {
		return
	}
	w.purging[workspaceID] = true
	running.Add(1)
	go func() {
		defer running.Done()
		w.maintenance.Run(ctx, workspaceID)
		w.mu.Lock()
		defer w.mu.Unlock()
		delete(w.purging, workspaceID)
	}()
}

// moveBroadcasts works on the broadcasts of a workspace beside its claims, one at a time: copying a large
// audience takes a while, and the emails do not wait for it. It returns why the previous run failed.
func (w *Worker) moveBroadcasts(ctx context.Context, running *sync.WaitGroup, workspaceID string, v *visit) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if v.broadcastsErr != nil || w.broadcasting[workspaceID] {
		return v.broadcastsErr
	}
	if v.broadcastsSeen && v.broadcastsHint == v.hint {
		left := time.Until(v.broadcastsAt)
		if v.broadcastsAt.IsZero() || left > 0 {
			v.seen.lookIn(left)
			return nil
		}
	}
	w.broadcasting[workspaceID] = true
	v.broadcastsSeen, v.broadcastsHint = true, v.hint
	// The visit can end on an error while a copy goes on: the one that took its place is told then.
	tell := func() {
		v.wake()
		if current := w.visited[workspaceID]; current != nil && current != v {
			current.effectsAdded = true
			current.wake()
		}
	}
	running.Add(1)
	go func() {
		defer running.Done()
		next, err := w.broadcasts.Run(ctx, workspaceID, func() {
			w.mu.Lock()
			defer w.mu.Unlock()
			w.touched[workspaceID] = struct{}{} // the other servers send the emails too
			v.effectsAdded = true
			tell()
		})
		w.mu.Lock()
		defer w.mu.Unlock()
		delete(w.broadcasting, workspaceID)
		v.broadcastsErr, v.broadcastsAt = err, time.Time{}
		if next > 0 {
			v.broadcastsAt = time.Now().Add(next)
		}
		tell() // under the lock, like the end of an attempt
	}()
	return nil
}

func (w *Worker) claim(ctx, stepCtx context.Context, running *sync.WaitGroup, workspace *domain.Workspace, v *visit) error {
	seen, err := w.see(stepCtx, workspace)
	if err != nil {
		return err
	}
	v.seen = seen
	v.rested, v.waits = false, false
	for _, r := range inOrder(seen.routes, v.next) {
		if r.stopped || v.rests(r.query.IntegrationID) {
			continue
		}
		if err := w.claimFor(ctx, stepCtx, running, workspace.ID, r, v); err != nil {
			return err
		}
	}
	v.next++
	if !v.waits {
		// Its turn is for another one: its emails are gone, or their integration has stopped.
		w.wakeVisit(w.slots.leave(workspace.ID))
	}
	return w.claimWithoutIntegration(ctx, stepCtx, running, workspace.ID, seen, v)
}

// inOrder returns the integrations in the order to serve them, from another one at each look.
// Those to test come first: one that works could take every email, and they would stay stopped.
func inOrder(routes []*route, look int) []*route {
	var tests, others []*route
	for i := range routes {
		if r := routes[(look+i)%len(routes)]; r.query.Probe {
			tests = append(tests, r)
		} else {
			others = append(others, r)
		}
	}
	return append(tests, others...)
}

// claimWithoutIntegration claims the emails that no integration can send. They call no provider
// and only need a write: they have a few places of their own, so that full integrations do not
// hold them. "" stands for their integration.
func (w *Worker) claimWithoutIntegration(ctx, stepCtx context.Context, running *sync.WaitGroup, workspaceID string, seen *view, v *visit) error {
	if v.rests("") {
		return nil
	}
	w.mu.Lock()
	free := withoutIntegrationAtOnce - v.withoutIntegration
	w.mu.Unlock()
	if free <= 0 {
		return nil
	}
	claimedAt := time.Now()
	claims, err := w.queue.ClaimWithoutIntegration(stepCtx, workspaceID, seen.known, seen.withoutChain, free)
	if err == nil && len(claims) == 0 {
		v.rest("", time.Since(claimedAt))
	}
	w.start(ctx, running, slotKey{workspaceID, ""}, v, claims, claimedAt, len(claims))
	return err
}

// claimFor fills the free slots of an integration, as far as its rate allows: two transactional
// emails for one marketing email, and what one role leaves goes to the other.
func (w *Worker) claimFor(ctx, stepCtx context.Context, running *sync.WaitGroup, workspaceID string, r *route, v *visit) error {
	key := slotKey{workspaceID, r.query.IntegrationID}
	got, full := w.slots.take(key, r.slots)
	if got == 0 {
		v.waits = v.waits || full
		return nil
	}
	claimedAt := time.Now()
	query := r.query
	query.Limit = got
	w.mu.Lock()
	run := w.runs[key]
	w.mu.Unlock()
	var granted claimGrant
	found := false
	claims, err := w.queue.Claim(stepCtx, workspaceID, query, func(due domain.SendClaimable) domain.SendClaimVerdict {
		found = true
		granted = grantClaim(due, r.rate, query.Probe, got, run)
		return granted.verdict
	})
	if errors.Is(err, domain.ErrIntegrationBusy) {
		w.release(key, got)
		return nil // the other integrations do not wait for this one
	}
	for i := range claims {
		claims[i].Provider = r.provider
	}
	if err == nil {
		if !found {
			v.rest(query.IntegrationID, time.Since(claimedAt))
		}
		r.wait = granted.wait
		v.seen.lookIn(granted.wait)
		w.mu.Lock()
		if run = runAfter(run, granted.verdict.Transactional, granted.verdict.Marketing); run == 0 {
			delete(w.runs, key)
		} else {
			w.runs[key] = run
		}
		w.mu.Unlock()
	}
	w.start(ctx, running, key, v, claims, claimedAt, got)
	return err
}

// start runs the attempts, and gives back the slots they do not use.
func (w *Worker) start(ctx context.Context, running *sync.WaitGroup, key slotKey, v *visit, claims []domain.SendClaim, claimedAt time.Time, taken int) {
	if len(claims) > 0 && key.integrationID != "" {
		w.wakeVisit(w.slots.leave(key.workspaceID)) // it had its turn
	}
	w.mu.Lock()
	v.inFlight += len(claims)
	if key.integrationID == "" {
		v.withoutIntegration += len(claims)
	}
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
				if key.integrationID == "" {
					v.withoutIntegration--
				}
				v.effectsAdded = true
				w.touched[key.workspaceID] = struct{}{}
				// Under the lock: a visit that no longer counts this attempt sees that it is woken,
				// and does not end before it looks for the next emails.
				v.wake()
				w.mu.Unlock()
			}()
			w.attempts.Run(ctx, key.workspaceID, claim, claimedAt)
		}()
	}
}

// release gives slots back and wakes the workspace that waits for one.
func (w *Worker) release(key slotKey, count int) {
	if key.integrationID == "" {
		return
	}
	w.wakeVisit(w.slots.release(key, count))
}

// wakeVisit wakes the visit of a workspace, if there is one.
func (w *Worker) wakeVisit(workspaceID string) {
	w.mu.Lock()
	v := w.visited[workspaceID]
	w.mu.Unlock()
	if v != nil {
		v.wake()
	}
}

// settle tells the index when the workspace has work again.
func (w *Worker) settle(ctx context.Context, work domain.SendWorkspaceWork, seen *view) {
	settleCtx, cancel := context.WithTimeout(ctx, w.config.StepTimeout)
	defer cancel()
	next, err := w.queue.NextDue(settleCtx, work.WorkspaceID, seen.dueQuery())
	if err == nil {
		next.Within = seen.nextChange()
		err = w.index.Settle(settleCtx, work, next)
	}
	if err == nil && next.Within > 0 {
		// The periodic round would come up to a second late: at a low rate, that is time the
		// bucket of an integration spends full.
		time.AfterFunc(next.Within, w.wakeUp)
	}
	if err != nil && ctx.Err() == nil {
		w.pause(work.WorkspaceID, err)
	}
}
