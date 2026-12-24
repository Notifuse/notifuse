package queue

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/time/rate"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/pkg/dkim"
	"github.com/Notifuse/notifuse/pkg/emailerror"
	"github.com/Notifuse/notifuse/pkg/logger"
)

// defaultRatePerMinute is the rate of an email integration whose limit is not set.
const defaultRatePerMinute = 60

// orphanBatchSize is how many rows of unknown integrations one orphan pass handles.
const orphanBatchSize = 50

// EmailQueueWorkerConfig holds configuration for the worker pool
type EmailQueueWorkerConfig struct {
	WorkerCount  int           // Number of workspaces processed in parallel (default: 5)
	PollInterval time.Duration // How often to poll for new work (default: 1s)
	BatchSize    int           // Most rows one email integration fetches per round (default: 200)
	MaxRetries   int           // Max retry attempts before permanent failure (default: 3)

	// Emails sent at once per email integration. SMTP has its own setting because each
	// email opens its own connection, and relays often limit how many they accept.
	SendConcurrency     int // default: 10
	SMTPSendConcurrency int // default: 1

	// RoundWindow is how far ahead a round dispatches. An integration fetches what its
	// rate allows in this window, up to BatchSize, and stops dispatching once its next
	// token falls due after it. The round ends when every lane's sends are done, so
	// slow sends, workspaces beyond WorkerCount and a full orphan pass lengthen it, and
	// a lane that reaches BatchSize first waits for the rest of the round and the next
	// poll tick.
	RoundWindow time.Duration // default: 2s

	// SendTimeout bounds one claimed row, from its claim to the provider's answer: the
	// stop-on-reply lookup, the history row written before the send, and the send. It stays
	// below the two minutes after which a row left processing is claimed again.
	SendTimeout time.Duration // default: 100s

	// Stop lets the sends in flight finish for ShutdownGrace, then cancels them and waits at
	// most AbortWait more for them to return. A send still running at the end of the grace is
	// cut and may be sent again after the restart: a send through an HTTP provider ends well
	// within it (their client gives up after 10 s), an SMTP or SES send slower than the grace
	// does not.
	ShutdownGrace time.Duration // default: 40s
	AbortWait     time.Duration // default: 5s

	// OrphanCheckInterval is how often each workspace is checked for rows whose email
	// integration no longer exists.
	OrphanCheckInterval time.Duration // default: 1 minute

	// Circuit breaker settings
	CircuitBreakerThreshold int           // Provider errors before opening circuit (default: 5)
	CircuitBreakerCooldown  time.Duration // Time before a probe send is let through (default: 1 minute)

	// Retention for entries that spent every attempt. They are kept so the
	// recipients they name can be retried, and they hold one compiled email each,
	// so they cannot be kept indefinitely. Seven days matches the lifetime of the
	// web-identify token baked into that email: nothing recoverable is discarded,
	// and no live credential outlives its own validity.
	TerminalRetentionDays int           // default: 7
	CleanupInterval       time.Duration // how often the sweep may run (default: 1 hour)
}

// DefaultWorkerConfig returns sensible default configuration
func DefaultWorkerConfig() *EmailQueueWorkerConfig {
	return &EmailQueueWorkerConfig{
		WorkerCount:             5,
		PollInterval:            1 * time.Second,
		BatchSize:               200,
		MaxRetries:              3,
		SendConcurrency:         10,
		SMTPSendConcurrency:     1,
		RoundWindow:             2 * time.Second,
		SendTimeout:             100 * time.Second,
		ShutdownGrace:           40 * time.Second,
		AbortWait:               5 * time.Second,
		OrphanCheckInterval:     time.Minute,
		CircuitBreakerThreshold: 5,
		CircuitBreakerCooldown:  getCircuitBreakerCooldown(),
		TerminalRetentionDays:   7,
		CleanupInterval:         time.Hour,
	}
}

// withSendDefaults returns a copy of c whose sending settings left at zero take their
// default, so a partial configuration cannot fetch nothing or send nothing.
func (c EmailQueueWorkerConfig) withSendDefaults() *EmailQueueWorkerConfig {
	d := DefaultWorkerConfig()
	if c.BatchSize <= 0 {
		c.BatchSize = d.BatchSize
	}
	if c.SendConcurrency <= 0 {
		c.SendConcurrency = d.SendConcurrency
	}
	if c.SMTPSendConcurrency <= 0 {
		c.SMTPSendConcurrency = d.SMTPSendConcurrency
	}
	if c.RoundWindow <= 0 {
		c.RoundWindow = d.RoundWindow
	}
	if c.SendTimeout <= 0 {
		c.SendTimeout = d.SendTimeout
	}
	if c.ShutdownGrace <= 0 {
		c.ShutdownGrace = d.ShutdownGrace
	}
	if c.AbortWait <= 0 {
		c.AbortWait = d.AbortWait
	}
	if c.OrphanCheckInterval <= 0 {
		c.OrphanCheckInterval = d.OrphanCheckInterval
	}
	return &c
}

// laneBatchSize is how many rows an email integration fetches for one round: what its
// rate allows within the round window, at least one and at most maxBatch.
func laneBatchSize(ratePerMinute int, window time.Duration, maxBatch int) int {
	if ratePerMinute <= 0 {
		ratePerMinute = defaultRatePerMinute
	}
	const minuteMs = int64(time.Minute / time.Millisecond)
	n := (int64(ratePerMinute)*window.Milliseconds() + minuteMs - 1) / minuteMs
	if n < 1 {
		n = 1
	}
	if n > int64(maxBatch) {
		n = int64(maxBatch)
	}
	return int(n)
}

// integrationRate is the integration's rate limit, with the default when it is not set.
// It is read from the integration on every round, never from the queued payload, so an
// edited limit applies at once.
func integrationRate(integration *domain.Integration) int {
	if rate := integration.EmailProvider.RateLimitPerMinute; rate > 0 {
		return rate
	}
	return defaultRatePerMinute
}

// CircuitOpenCallback is called the moment an integration's circuit breaker opens.
// The transition is the signal, not the state: one outage is observed by every send in
// flight. It is called once per opening, after the sends that were in flight have
// recorded their outcome, so whatever it pauses includes them. It fires again each time
// a probe fails after a cooldown, so whatever it triggers has to be idempotent.
type CircuitOpenCallback func(workspaceID string, integrationID string, lastErr *emailerror.ClassifiedError)

// EmailQueueWorker processes queued emails
type EmailQueueWorker struct {
	// retentionPeriod, when set, gives each workspace's period for its failed rows (its
	// data retention policy); otherwise the config's TerminalRetentionDays applies to all.
	retentionPeriod    func(ctx context.Context, workspace *domain.Workspace) int
	queueRepo          domain.EmailQueueRepository
	workspaceRepo      domain.WorkspaceRepository
	emailService       domain.EmailServiceInterface
	messageHistoryRepo domain.MessageHistoryRepository
	// automationRepo is optional; when set, the worker performs the stop-on-reply
	// just-in-time guard before sending automation emails flagged with a
	// contact_automation_id. Injected via SetAutomationRepo (kept out of the
	// constructor to avoid churning every caller).
	automationRepo  domain.AutomationRepository
	rateLimiter     *IntegrationRateLimiter
	circuitBreaker  *IntegrationCircuitBreaker
	errorClassifier *emailerror.Classifier
	config          *EmailQueueWorkerConfig
	logger          logger.Logger

	// lastCleanupTime throttles the retention sweep, which walks every workspace.
	lastCleanupTime time.Time

	// lastOrphanCheck throttles, per workspace, the search for rows whose email
	// integration no longer exists.
	orphanMu        sync.Mutex
	lastOrphanCheck map[string]time.Time

	// Control. Stop cancels ctx: no new round, token or claim. A send already claimed
	// runs on contexts the stop does not cancel. sendCtx carries what leads up to the
	// email leaving (each row under its own SendTimeout) and is cancelled only once the
	// shutdown grace runs out; writeCtx
	// records the outcome and is never cancelled, since a lost MarkAsSent means the
	// email is sent again after the restart.
	ctx        context.Context
	cancel     context.CancelFunc
	sendCtx    context.Context
	abortSends context.CancelFunc
	writeCtx   context.Context
	running    bool
	mu         sync.RWMutex

	// loopDone is closed when the loop of the latest Start returns, which can be after
	// Stop does: Stop gives up on a send that ignores its cancellation.
	loopDone chan struct{}

	// inFlight counts the rows dispatched and not yet done, for the shutdown log.
	inFlight atomic.Int64

	// droppedForRecipient counts the emails not sent because their contact was deleted
	// or changed address while they waited, since the worker started.
	droppedForRecipient atomic.Int64

	// onCircuitOpen is optional; when unset an opening circuit only throttles.
	onCircuitOpen CircuitOpenCallback
}

// NewEmailQueueWorker creates a new EmailQueueWorker
func NewEmailQueueWorker(
	queueRepo domain.EmailQueueRepository,
	workspaceRepo domain.WorkspaceRepository,
	emailService domain.EmailServiceInterface,
	messageHistoryRepo domain.MessageHistoryRepository,
	config *EmailQueueWorkerConfig,
	log logger.Logger,
) *EmailQueueWorker {
	if config == nil {
		config = DefaultWorkerConfig()
	}
	config = config.withSendDefaults()

	// Setup circuit breaker config with defaults
	cbConfig := CircuitBreakerConfig{
		Threshold:      config.CircuitBreakerThreshold,
		CooldownPeriod: config.CircuitBreakerCooldown,
	}
	if cbConfig.Threshold == 0 {
		cbConfig.Threshold = 5
	}
	if cbConfig.CooldownPeriod == 0 {
		cbConfig.CooldownPeriod = getCircuitBreakerCooldown()
	}

	return &EmailQueueWorker{
		queueRepo:          queueRepo,
		workspaceRepo:      workspaceRepo,
		emailService:       emailService,
		messageHistoryRepo: messageHistoryRepo,
		// Seeded so the first sweep happens one interval from now. Left at the zero
		// time it would DELETE across every workspace database on the first poll tick,
		// during startup, for no reason — nothing has aged out in the meantime.
		lastCleanupTime: time.Now(),
		lastOrphanCheck: make(map[string]time.Time),
		rateLimiter:     NewIntegrationRateLimiter(),
		circuitBreaker:  NewIntegrationCircuitBreaker(cbConfig),
		errorClassifier: emailerror.NewClassifier(),
		config:          config,
		logger:          log,
	}
}

// SetCircuitOpenCallback registers what happens when an integration's circuit opens.
// Without one the breaker only slows the queue down and tells nobody, which is how a
// provider refusing every message could burn through a campaign's retries unnoticed.
func (w *EmailQueueWorker) SetCircuitOpenCallback(cb CircuitOpenCallback) {
	w.onCircuitOpen = cb
}

// initContexts derives the worker's contexts from the one it is started with.
func (w *EmailQueueWorker) initContexts(ctx context.Context) {
	w.ctx, w.cancel = context.WithCancel(ctx)
	w.sendCtx, w.abortSends = context.WithCancel(context.WithoutCancel(ctx))
	w.writeCtx = context.WithoutCancel(ctx)
}

// Start begins processing queued emails
func (w *EmailQueueWorker) Start(ctx context.Context) error {
	w.mu.Lock()
	if w.running {
		w.mu.Unlock()
		return nil
	}
	if w.loopDone != nil {
		select {
		case <-w.loopDone:
		default:
			// The previous run's loop still reads the contexts Start would replace, and
			// two loops would fetch the rows the other is sending.
			w.mu.Unlock()
			return errors.New("email queue worker is still finishing a send of its previous run")
		}
	}
	w.initContexts(ctx)
	w.running = true
	loopDone := make(chan struct{})
	w.loopDone = loopDone
	w.mu.Unlock()

	w.logger.WithFields(map[string]interface{}{
		"worker_count":          w.config.WorkerCount,
		"poll_interval":         w.config.PollInterval.String(),
		"batch_size":            w.config.BatchSize,
		"send_concurrency":      w.config.SendConcurrency,
		"smtp_send_concurrency": w.config.SMTPSendConcurrency,
		"round_window":          w.config.RoundWindow.String(),
		"send_timeout":          w.config.SendTimeout.String(),
	}).Info("Starting email queue worker")

	// Start the main processing loop
	go func() {
		defer close(loopDone)
		w.processLoop()
	}()

	return nil
}

// Stop stops taking new work and waits for the sends in flight. Those still running
// after ShutdownGrace are cancelled; Stop then waits at most AbortWait for them to return
// (and for the writes that record them), and returns.
func (w *EmailQueueWorker) Stop() {
	w.mu.Lock()
	if !w.running {
		w.mu.Unlock()
		return
	}
	w.running = false
	w.cancel()
	// Read under the lock: once the loop is done, a Start can replace them.
	done, abortSends := w.loopDone, w.abortSends
	w.mu.Unlock()

	w.logger.Info("Stopping email queue worker...")

	select {
	case <-done:
		w.logger.Info("Email queue worker stopped")
		return
	case <-time.After(w.config.ShutdownGrace):
	}

	w.logger.WithFields(map[string]interface{}{
		"in_flight":      w.inFlight.Load(),
		"shutdown_grace": w.config.ShutdownGrace.String(),
	}).Warn("Emails still sending after the shutdown grace; cancelling them")
	abortSends()

	select {
	case <-done:
		w.logger.Info("Email queue worker stopped")
	case <-time.After(w.config.AbortWait):
		// Their rows stay in processing and are sent again two minutes after the restart.
		w.logger.WithField("in_flight", w.inFlight.Load()).
			Error("Email queue worker stopped with sends still running")
	}
}

// IsRunning returns whether the worker is currently running
func (w *EmailQueueWorker) IsRunning() bool {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.running
}

// processLoop is the main processing loop that polls for work
func (w *EmailQueueWorker) processLoop() {

	ticker := time.NewTicker(w.config.PollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-w.ctx.Done():
			return
		case <-ticker.C:
			w.processAllWorkspaces()
			if w.ctx.Err() != nil {
				return
			}
			w.cleanupTerminallyFailed()
		}
	}
}

// processAllWorkspaces runs one round: every workspace, WorkerCount at a time. It
// returns once every workspace it started is done, including after a stop, so no send
// it started outlives it.
func (w *EmailQueueWorker) processAllWorkspaces() {
	// Get list of all workspaces
	workspaces, err := w.workspaceRepo.List(w.ctx)
	if err != nil {
		if w.ctx.Err() == nil {
			w.logger.WithField("error", err.Error()).Error("Failed to list workspaces")
		}
		return
	}

	// Process each workspace concurrently
	var processWg sync.WaitGroup
	semaphore := make(chan struct{}, w.config.WorkerCount)

	for _, workspace := range workspaces {
		select {
		case <-w.ctx.Done():
		case semaphore <- struct{}{}:
		}
		if w.ctx.Err() != nil {
			break
		}

		processWg.Add(1)
		go func(ws *domain.Workspace) {
			defer processWg.Done()
			defer func() { <-semaphore }()

			w.processWorkspace(ws)
		}(workspace)
	}

	processWg.Wait()
}

// processWorkspace runs one lane per email integration of the workspace, concurrently,
// plus the orphan pass when it is due, and returns when they are all done.
func (w *EmailQueueWorker) processWorkspace(workspace *domain.Workspace) {
	integrations := workspace.GetIntegrationsByType(domain.IntegrationTypeEmail)

	var lanes sync.WaitGroup
	for _, integration := range integrations {
		lanes.Add(1)
		go func(integration *domain.Integration) {
			defer lanes.Done()
			w.processLane(workspace, integration)
		}(integration)
	}

	// The pass runs against the integrations of this round, so no row a lane of this
	// round is sending can be taken for an orphan.
	w.processOrphans(workspace, integrations)

	lanes.Wait()
}

// processLane sends one round of an integration's queue. It returns at once when the
// integration's next token falls after the round, then asks the circuit breaker,
// fetches what the integration's rate allows in a round, and dispatches the rows in
// order, at most K at a time and each when its token falls due, until the next
// token falls after the round's deadline. It returns once every send it started is done.
func (w *EmailQueueWorker) processLane(workspace *domain.Workspace, integration *domain.Integration) {
	ratePerMinute := integrationRate(integration)
	// A lane whose next token falls after this round would fetch only to send nothing.
	// Checked before Allow, so that no probe is taken for a round that cannot send it.
	if !w.rateLimiter.TokenDueBy(integration.ID, ratePerMinute, time.Now().Add(w.config.RoundWindow)) {
		return
	}

	ticket, allowed := w.circuitBreaker.Allow(integration.ID)
	if !allowed {
		// Open within its cooldown, or a probe is already out: the rows stay as they are.
		return
	}

	// Sized to the current pace, which is below the configured rate while the provider
	// asks to slow down.
	limit := laneBatchSize(w.rateLimiter.EffectivePerMinute(integration.ID, ratePerMinute), w.config.RoundWindow, w.config.BatchSize)
	if ticket.Probe {
		// After the cooldown, one email tells whether the provider is back.
		limit = 1
	}

	probeSent := false
	defer func() {
		if ticket.Probe && !probeSent {
			w.circuitBreaker.CancelProbe(integration.ID, ticket)
		}
	}()

	entries, err := w.queueRepo.FetchPendingForIntegration(w.ctx, workspace.ID, integration.ID, limit)
	if err != nil {
		if w.ctx.Err() == nil {
			w.logger.WithFields(map[string]interface{}{
				"workspace_id":   workspace.ID,
				"integration_id": integration.ID,
				"error":          err.Error(),
			}).Error("Failed to fetch pending emails")
		}
		return
	}
	if len(entries) == 0 {
		return
	}

	// Counted from the end of the fetch, so a slow database delays the round instead
	// of leaving no time to send.
	deadline := time.Now().Add(w.config.RoundWindow)

	w.logger.WithFields(map[string]interface{}{
		"workspace_id":   workspace.ID,
		"integration_id": integration.ID,
		"count":          len(entries),
		"probe":          ticket.Probe,
	}).Debug("Processing queued emails")

	concurrency := w.config.SendConcurrency
	if integration.EmailProvider.Kind == domain.EmailProviderKindSMTP {
		concurrency = w.config.SMTPSendConcurrency
	}
	slots := make(chan struct{}, concurrency)

	var sends sync.WaitGroup
	var openedMu sync.Mutex
	var openedErr *emailerror.ClassifiedError

	// The generation of the round's first token. Once a throttle cuts the pace, the loop
	// stops at its next check, and the rows still waiting for their token are left for a
	// later round. A cut that lands between the check and the reservation below can give
	// that one row a token at the new pace, so it can go out ahead of them.
	var roundGeneration uint64
	dispatched := false

	for _, entry := range entries {
		select {
		case <-w.ctx.Done():
		case slots <- struct{}{}:
		}
		if w.ctx.Err() != nil {
			break
		}
		// Nothing is dispatched once a send of this round has opened the circuit.
		if !ticket.Probe && w.circuitBreaker.IsOpen(integration.ID) {
			break
		}
		if dispatched && w.rateLimiter.CurrentGeneration(integration.ID) != roundGeneration {
			break
		}
		slot, ok := w.rateLimiter.ReserveBefore(integration.ID, ratePerMinute, deadline)
		if !ok {
			// The next token falls in the next round; so do the rows left.
			break
		}
		if !dispatched {
			roundGeneration = slot.Generation
			dispatched = true
		}

		var probe *Ticket
		if ticket.Probe {
			probe = &ticket
			probeSent = true
		}

		sends.Add(1)
		w.inFlight.Add(1)
		go func(entry *domain.EmailQueueEntry) {
			defer sends.Done()
			defer w.inFlight.Add(-1)
			defer func() { <-slots }()

			// A throttle while this send waited cut the pace: its token belongs to the
			// old pace, so the row is left for the next round. The lane's own deferred
			// CancelProbe does not fire once probeSent is set, so a probe is given back
			// here, or the breaker would refuse every later probe.
			if !w.waitForToken(slot.Reservation, slot.Delay) ||
				w.rateLimiter.CurrentGeneration(integration.ID) != slot.Generation {
				if probe != nil {
					w.circuitBreaker.CancelProbe(integration.ID, *probe)
				}
				return
			}
			if opened := w.processEntry(workspace, integration, entry, probe, slot.Generation); opened != nil {
				openedMu.Lock()
				if openedErr == nil {
					openedErr = opened
				}
				openedMu.Unlock()
			}
		}(entry)
	}

	sends.Wait()

	// Every send that was in flight when the circuit opened has recorded its outcome by
	// now, so a pause triggered here holds the rows that failed alongside the one that
	// opened it, instead of leaving them to be retried.
	if openedErr != nil {
		w.logger.WithFields(map[string]interface{}{
			"integration_id": integration.ID,
			"workspace_id":   workspace.ID,
			"error":          openedErr.Error(),
		}).Warn("Circuit breaker opened for integration")
		if w.onCircuitOpen != nil {
			w.onCircuitOpen(workspace.ID, integration.ID, openedErr)
		}
	}
}

// waitForToken waits until the reserved token is due. A stop ends the wait, gives the
// token back and reports false: the row has not been claimed and stays as it is.
func (w *EmailQueueWorker) waitForToken(reservation *rate.Reservation, delay time.Duration) bool {
	if delay > 0 {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-w.ctx.Done():
		}
	}
	if w.ctx.Err() != nil {
		reservation.Cancel()
		return false
	}
	return true
}

// processOrphans fails the rows whose email integration no longer exists, so that they
// still reach a terminal state. It runs at most once per OrphanCheckInterval per
// workspace, sooner while a pass finds a full batch.
func (w *EmailQueueWorker) processOrphans(workspace *domain.Workspace, integrations []*domain.Integration) {
	if !w.orphanCheckDue(workspace.ID) {
		return
	}

	integrationIDs := make([]string, 0, len(integrations))
	for _, integration := range integrations {
		integrationIDs = append(integrationIDs, integration.ID)
	}

	entries, err := w.queueRepo.FetchPendingOrphans(w.ctx, workspace.ID, integrationIDs, orphanBatchSize)
	if err != nil {
		if w.ctx.Err() == nil {
			w.logger.WithFields(map[string]interface{}{
				"workspace_id": workspace.ID,
				"error":        err.Error(),
			}).Error("Failed to fetch emails of unknown integrations")
		}
		return
	}
	if len(entries) == orphanBatchSize {
		// More are probably waiting: look again next round rather than in a minute.
		w.orphanMu.Lock()
		delete(w.lastOrphanCheck, workspace.ID)
		w.orphanMu.Unlock()
	}

	for _, entry := range entries {
		if w.ctx.Err() != nil {
			return
		}
		w.failOrphan(workspace, entry)
	}
}

// orphanCheckDue reports whether the workspace's orphan pass is due, and if so records
// that it runs now.
func (w *EmailQueueWorker) orphanCheckDue(workspaceID string) bool {
	w.orphanMu.Lock()
	defer w.orphanMu.Unlock()

	if last, ok := w.lastOrphanCheck[workspaceID]; ok && time.Since(last) < w.config.OrphanCheckInterval {
		return false
	}
	w.lastOrphanCheck[workspaceID] = time.Now()
	return true
}

// failOrphan records a failed attempt for a row whose email integration is gone. It
// spends the row's attempts like any failure, so the row ends in a terminal state
// instead of waiting forever.
func (w *EmailQueueWorker) failOrphan(workspace *domain.Workspace, entry *domain.EmailQueueEntry) {
	// Mark as processing first to increment attempts, then handle error
	if err := w.queueRepo.MarkAsProcessing(w.ctx, workspace.ID, entry.ID); err != nil {
		w.logger.WithFields(map[string]interface{}{
			"entry_id": entry.ID,
			"error":    err.Error(),
		}).Warn("Failed to mark entry as processing")
		return
	}
	w.handleError(workspace, entry, fmt.Errorf("integration not found: %s", entry.IntegrationID), nil)
}

// SetAutomationRepo injects the automation repository used by the stop-on-reply
// just-in-time guard. Optional; when unset the guard is skipped.
func (w *EmailQueueWorker) SetAutomationRepo(repo domain.AutomationRepository) {
	w.automationRepo = repo
}

// processEntry claims and sends one row whose token is due. A probe row carries the
// ticket its lane was granted; any other row asks the breaker now, since the circuit
// may have opened while it waited for its token. generation is the one its token was
// reserved in. It returns the classified error when this send's failure opened the
// circuit, for the lane to act on once its sends are done.
func (w *EmailQueueWorker) processEntry(workspace *domain.Workspace, integration *domain.Integration, entry *domain.EmailQueueEntry, probe *Ticket, generation uint64) *emailerror.ClassifiedError {
	var ticket Ticket
	if probe != nil {
		ticket = *probe
	} else {
		var allowed bool
		ticket, allowed = w.circuitBreaker.Allow(integration.ID)
		if !allowed {
			w.logger.WithFields(map[string]interface{}{
				"entry_id":       entry.ID,
				"integration_id": integration.ID,
			}).Debug("Circuit breaker open, leaving the email queued")
			return nil
		}
	}

	// A probe that never reaches the provider is given back, so the next round can
	// probe at once instead of after another cooldown.
	settled := false
	defer func() {
		if ticket.Probe && !settled {
			w.circuitBreaker.CancelProbe(integration.ID, ticket)
		}
	}()

	if w.ctx.Err() != nil {
		return nil
	}

	// Mark as processing (this increments attempts)
	if err := w.queueRepo.MarkAsProcessing(w.ctx, workspace.ID, entry.ID); err != nil {
		w.logger.WithFields(map[string]interface{}{
			"entry_id": entry.ID,
			"error":    err.Error(),
		}).Warn("Failed to mark entry as processing, may be processed by another worker")
		return nil
	}

	// The row's own deadline, counted from its claim, so the send ends before the row could be
	// reclaimed and sent again. A stop cancels the sends still running at the end of its grace.
	sendCtx, cancelSend := context.WithTimeout(w.sendCtx, w.config.SendTimeout)
	defer cancelSend()

	// Build the send request
	request := entry.Payload.ToSendEmailProviderRequest(
		workspace.ID,
		entry.IntegrationID,
		entry.MessageID,
		entry.ContactEmail,
		&integration.EmailProvider,
	)
	// The round already holds the workspace and its DKIM keys: no lookup per email.
	request.DKIMSnapshot = workspace.DKIMSnapshot()

	// Stop-on-reply for capture providers (e.g. SES, which overwrites the Message-ID): give
	// the send a place to write the provider-returned MessageId so we can store the
	// recipient-visible Message-ID post-send. Only the captured value is meaningful here.
	var capturedMessageID string
	if entry.SourceType == domain.EmailQueueSourceAutomation && domain.ProviderCapturesMessageID(entry.ProviderKind) {
		request.CapturedMessageID = &capturedMessageID
	}

	// The email was built for one contact, at the address that contact held when it was
	// queued. If the contact was deleted since, or moved to another address, it is not
	// sent: its content is personal, and the address may be someone else's by now. The
	// entry is removed and no message is recorded for it; a message an earlier attempt
	// recorded is kept, emptied (CheckBeforeSend). This is checked here, at the
	// provider call, for the reason given below for the reply guard. The same check stops an
	// email whose contact opted out of its list since it was queued. A change that lands
	// after it does not stop the email. A check that failed fails closed: the entry is
	// retried.
	if entry.ContactID != nil {
		check, checkErr := w.queueRepo.CheckBeforeSend(sendCtx, workspace.ID, entry)
		if checkErr != nil {
			if w.sendCtx.Err() != nil {
				// A stop's abort: the row stays processing and is retried after the restart.
				return nil
			}
			w.logger.WithFields(map[string]interface{}{
				"entry_id": entry.ID,
				"attempts": entry.Attempts + 1,
				"error":    checkErr.Error(),
			}).Warn("The email's recipient could not be checked before sending; retrying the email later")
			w.retryUnsent(workspace, entry, fmt.Sprintf("failed to check the recipient before sending: %v", checkErr))
			return nil
		}
		if check != domain.SendCheckSend {
			fields := map[string]interface{}{
				"entry_id":     entry.ID,
				"message_id":   entry.MessageID,
				"contact_id":   *entry.ContactID,
				"source_type":  entry.SourceType,
				"source_id":    entry.SourceID,
				"workspace_id": workspace.ID,
				"check":        check,
			}
			reason := "Email not sent: its queue entry was removed or is no longer being processed"
			switch check {
			case domain.SendCheckRecipientChanged:
				fields["dropped_total"] = w.droppedForRecipient.Add(1)
				reason = "Email not sent: its contact was deleted or changed address after it was queued"
			case domain.SendCheckOptedOut:
				fields["list_id"] = entry.Payload.ListID
				reason = "Email not sent: its contact opted out of the list after it was queued"
			}
			w.logger.WithFields(fields).Info(reason)
			return nil
		}
	}

	// Stop-on-reply just-in-time guard: for automation sends flagged with a
	// contact_automation_id, re-check the journey right before sending. If a reply
	// exited it after this email was enqueued, cancel the send.
	//
	// This check belongs HERE, at the actual provider call, and moving it earlier
	// reopens the hole it exists to close. Stopping a journey has two async windows:
	// a contact asleep in a delay, which the event interrupt closes by flipping the
	// journey status so the scheduler stops picking it up; and an email already
	// sitting in this queue, which nothing upstream can recall. The email node only
	// enqueues, so a guard there proves nothing about the moment of sending. The
	// third layer is the optimistic lock on the journey persist, which stops the
	// executor writing over an exit that landed mid-tick. Remove any one and
	// "exited" stops meaning no further mail goes out.
	//
	// Only an exited journey (a reply, or the automation's removal) cancels the email. The
	// executor completes a journey in the pass that queues its last email, so a completed
	// or failed journey still sends what it queued. A journey that no longer exists has
	// finished. One that cannot be read fails closed: the entry is retried later.
	if w.automationRepo != nil && entry.Payload.ContactAutomationID != nil {
		ca, lookupErr := w.automationRepo.GetContactAutomation(sendCtx, workspace.ID, *entry.Payload.ContactAutomationID)
		switch {
		case lookupErr != nil && !errors.Is(lookupErr, domain.ErrContactAutomationNotFound):
			w.retryAfterGuardError(workspace, entry, lookupErr)
			return nil
		case lookupErr != nil || (ca != nil && ca.Status == domain.ContactAutomationStatusExited):
			status := "not found"
			if ca != nil {
				status = string(ca.Status)
			}
			w.logger.WithFields(map[string]interface{}{
				"entry_id":              entry.ID,
				"contact_automation_id": *entry.Payload.ContactAutomationID,
				"status":                status,
			}).Info("Skipping automation email: journey exited or removed (stop-on-reply)")
			// Remove the entry from the queue without sending.
			if delErr := w.queueRepo.MarkAsSent(w.writeCtx, workspace.ID, entry.ID); delErr != nil {
				w.logger.WithFields(map[string]interface{}{
					"entry_id": entry.ID,
					"error":    delErr.Error(),
				}).Warn("Failed to remove cancelled (stop-on-reply) entry")
			}
			return nil
		}
	}

	// Stop-on-reply: persist the matchable message_history row (carrying smtp_message_id)
	// BEFORE the email physically leaves the provider, so a fast inbound reply (e.g. an
	// auto-responder) can always resolve via GetBySMTPMessageID even if it arrives in the
	// window before the post-send upsert. The post-send upsert below preserves the value
	// (ON CONFLICT COALESCE). Only matters for automation sends where we set the Message-ID.
	if entry.SourceType == domain.EmailQueueSourceAutomation && domain.ProviderSetsOwnMessageID(entry.ProviderKind) {
		w.upsertMessageHistory(sendCtx, workspace.ID, workspace.Settings.SecretKey, entry, "", nil)
	}

	// The lookup and the history row above used the whole budget (a slow database): the
	// provider is not asked at all, and the row is retried without counting against it. A
	// stop's abort leaves the row processing, as below.
	if w.sendCtx.Err() != nil {
		return nil
	}
	if sendCtx.Err() != nil {
		w.logger.WithFields(map[string]interface{}{
			"entry_id":     entry.ID,
			"send_timeout": w.config.SendTimeout.String(),
		}).Warn("The email's send timeout ran out before it was sent; retrying it later")
		w.correctEarlyHistory(workspace, entry, sendCtx.Err())
		w.retryUnsent(workspace, entry, "the send timeout ran out before the email was sent")
		return nil
	}

	// Send the email
	err := w.emailService.SendEmail(sendCtx, *request, true) // isMarketing = true
	if err != nil {
		if w.sendCtx.Err() != nil {
			// Cancelled because the shutdown grace ran out: the provider did not refuse
			// the email, and may even have accepted it. Recording a failure would count
			// against the provider and schedule a retry on top of the possible send, so
			// the row stays in processing, as a send cut by a crash would, and is
			// retried two minutes after the restart.
			w.logger.WithFields(map[string]interface{}{
				"entry_id": entry.ID,
				"error":    err.Error(),
			}).Warn("Send aborted at shutdown; the email will be retried after the restart")
			return nil
		}

		// A key that should sign and cannot is a fault of this instance, not of the
		// provider, which was never asked: neither the circuit breaker nor the pace hear
		// of it, a probe is given back (deferred above), and the email is retried with
		// backoff, then fails for good, never sent unsigned.
		if errors.Is(err, dkim.ErrSign) {
			w.logger.WithFields(map[string]interface{}{
				"entry_id":       entry.ID,
				"workspace_id":   workspace.ID,
				"integration_id": integration.ID,
				"error":          err.Error(),
			}).Error("Failed to sign the email with its domain's DKIM key; retrying it later")
			w.retryUnsent(workspace, entry, fmt.Sprintf("failed to sign the email: %v", err))
			return nil
		}

		// Classify the error
		classifiedErr := w.errorClassifier.Classify(err, integration.EmailProvider.Kind)

		// Log the classification for debugging
		w.logger.WithFields(map[string]interface{}{
			"entry_id":    entry.ID,
			"error_type":  classifiedErr.Type,
			"provider":    classifiedErr.Provider,
			"http_status": classifiedErr.HTTPStatus,
			"retryable":   classifiedErr.Retryable,
			"original":    err.Error(),
		}).Debug("Classified send error")

		// A refusal for the sending pace slows the integration down and gives the email
		// back, without counting against the provider, until the pace has sat at its
		// floor: then the provider is refusing more than slowing down can fix.
		if classifiedErr.RateLimited {
			outcome := w.rateLimiter.RecordThrottle(integration.ID, integrationRate(integration), generation)
			if outcome.Decreased {
				w.logger.WithFields(map[string]interface{}{
					"integration_id": integration.ID,
					"workspace_id":   workspace.ID,
					"from_per_min":   outcome.From,
					"to_per_min":     outcome.To,
					"error":          err.Error(),
				}).Warn("Provider asked to send more slowly; lowering the integration's pace")
			}
			if !outcome.AtFloor {
				settled = true
				if ticket.Probe {
					// Neither back nor down: the next probe goes once the lower pace
					// gives a token.
					w.circuitBreaker.CancelProbe(integration.ID, ticket)
				}
				w.releaseThrottled(workspace, entry, err)
				return nil
			}
		}

		// Record failure to circuit breaker (only counts provider errors)
		settled = true
		counted, opened := w.circuitBreaker.RecordFailure(integration.ID, ticket, classifiedErr)
		if classifiedErr.IsRecipientError() {
			// The provider took the request at this pace.
			w.rateLimiter.RecordAccepted(integration.ID, generation)
		}

		// A send allowed before the circuit opened and refused after it shares the
		// outage of the sends that opened it. It is scheduled for a retry even when the
		// provider calls the refusal permanent, so the pause that follows the opening
		// holds it with the rest instead of giving the recipient up.
		if !counted && classifiedErr.IsProviderError() && w.circuitBreaker.IsOpen(integration.ID) {
			held := *classifiedErr
			held.Retryable = true
			classifiedErr = &held
		}

		w.handleError(workspace, entry, err, classifiedErr)
		if opened {
			return classifiedErr
		}
		return nil
	}

	settled = true
	w.circuitBreaker.RecordSuccess(integration.ID, ticket)
	w.rateLimiter.RecordAccepted(integration.ID, generation)

	// Mark as sent
	if err := w.queueRepo.MarkAsSent(w.writeCtx, workspace.ID, entry.ID); err != nil {
		w.logger.WithFields(map[string]interface{}{
			"entry_id": entry.ID,
			"error":    err.Error(),
		}).Error("Failed to mark email as sent")
		return nil
	}

	// Upsert message history (success - clears any previous failure). capturedMessageID
	// carries the SES-returned Message-ID for the reply-matching row (empty for others).
	w.upsertMessageHistory(w.writeCtx, workspace.ID, workspace.Settings.SecretKey, entry, capturedMessageID, nil)

	w.logger.WithFields(map[string]interface{}{
		"entry_id":     entry.ID,
		"message_id":   entry.MessageID,
		"recipient":    entry.ContactEmail,
		"source_type":  entry.SourceType,
		"source_id":    entry.SourceID,
		"workspace_id": workspace.ID,
	}).Debug("Email sent successfully")
	return nil
}

// releaseThrottled gives back a row whose send the provider refused for its pace. The
// row keeps its attempt and is sent again at the lower pace. Message history is written
// only over the row the pre-send upsert left, which would otherwise read as sent:
// writing a first row would fire the email.sent webhook and timeline entries for an
// email not sent yet.
func (w *EmailQueueWorker) releaseThrottled(workspace *domain.Workspace, entry *domain.EmailQueueEntry, sendErr error) {
	w.correctEarlyHistory(workspace, entry, sendErr)

	if err := w.queueRepo.ReleaseThrottled(w.writeCtx, workspace.ID, entry.ID, sendErr.Error()); err != nil {
		// The row stays processing and is reclaimed after two minutes, as a send cut
		// by a crash is.
		w.logger.WithFields(map[string]interface{}{
			"entry_id": entry.ID,
			"error":    err.Error(),
		}).Error("Failed to give back an email the provider refused for its pace")
		return
	}

	w.logger.WithFields(map[string]interface{}{
		"entry_id":   entry.ID,
		"message_id": entry.MessageID,
		"error":      sendErr.Error(),
	}).Debug("Provider refused the email for its pace; it will be sent again more slowly")
}

// correctEarlyHistory records why an email did not leave, on the history row that
// processEntry writes before the send for the automation emails whose Message-ID we set.
// Without it that row would show the email as sent if no later attempt sends it.
func (w *EmailQueueWorker) correctEarlyHistory(workspace *domain.Workspace, entry *domain.EmailQueueEntry, sendErr error) {
	if entry.SourceType == domain.EmailQueueSourceAutomation && domain.ProviderSetsOwnMessageID(entry.ProviderKind) {
		w.upsertMessageHistory(w.writeCtx, workspace.ID, workspace.Settings.SecretKey, entry, "", sendErr)
	}
}

// retryAfterGuardError puts back an entry whose journey could not be checked before
// sending, through retryUnsent.
func (w *EmailQueueWorker) retryAfterGuardError(workspace *domain.Workspace, entry *domain.EmailQueueEntry, lookupErr error) {
	w.logger.WithFields(map[string]interface{}{
		"entry_id":              entry.ID,
		"contact_automation_id": *entry.Payload.ContactAutomationID,
		"attempts":              entry.Attempts + 1,
		"error":                 lookupErr.Error(),
	}).Warn("Stop-on-reply guard could not read the journey; retrying the email later")
	w.retryUnsent(workspace, entry, fmt.Sprintf("failed to check the automation journey before sending: %v", lookupErr))
}

// retryUnsent puts back an entry that was not sent: like a failed send it is retried with
// backoff and fails for good after its last attempt, but nothing reached the provider, so no
// message history failure is recorded here (see correctEarlyHistory for the row written before
// the send) and the provider's circuit breaker does not count it.
func (w *EmailQueueWorker) retryUnsent(workspace *domain.Workspace, entry *domain.EmailQueueEntry, reason string) {
	attempts := entry.Attempts + 1 // MarkAsProcessing counted this attempt
	if attempts >= entry.MaxAttempts {
		if err := w.queueRepo.MarkAsPermanentlyFailed(w.writeCtx, workspace.ID, entry.ID, reason); err != nil {
			w.logger.WithFields(map[string]interface{}{"entry_id": entry.ID, "error": err.Error()}).
				Error("Failed to record permanently failed queue entry")
		}
		return
	}
	nextRetry := domain.CalculateNextRetryTime(attempts)
	if err := w.queueRepo.MarkAsFailed(w.writeCtx, workspace.ID, entry.ID, reason, &nextRetry); err != nil {
		w.logger.WithFields(map[string]interface{}{"entry_id": entry.ID, "error": err.Error()}).
			Error("Failed to mark as failed for retry")
	}
}

// handleError handles a send error, scheduling retry or deleting permanently failed entries
// classifiedErr may be nil for internal errors (e.g., integration not found)
func (w *EmailQueueWorker) handleError(workspace *domain.Workspace, entry *domain.EmailQueueEntry, sendErr error, classifiedErr *emailerror.ClassifiedError) {
	entry.Attempts++ // Increment since MarkAsProcessing already did this

	// Determine if this is a permanent failure (non-retryable recipient error or max attempts)
	isPermanent := entry.Attempts >= entry.MaxAttempts
	if classifiedErr != nil && !classifiedErr.Retryable {
		isPermanent = true
	}

	logFields := map[string]interface{}{
		"entry_id":     entry.ID,
		"message_id":   entry.MessageID,
		"recipient":    entry.ContactEmail,
		"attempts":     entry.Attempts,
		"max_attempts": entry.MaxAttempts,
		"error":        sendErr.Error(),
		"is_permanent": isPermanent,
	}
	if classifiedErr != nil {
		logFields["error_type"] = classifiedErr.Type
	}
	w.logger.WithFields(logFields).Warn("Failed to send email")

	// Upsert message history with failure info (no captured Message-ID on a failed send).
	w.upsertMessageHistory(w.writeCtx, workspace.ID, workspace.Settings.SecretKey, entry, "", sendErr)

	if isPermanent {
		// The entry is kept, not deleted. Deleting it was what made the recipient
		// unrecoverable: nothing downstream knew the campaign had given up on anyone,
		// and there was nothing left to retry. Held in a terminal state it is inert —
		// the fetch skips a row with no attempts left — until a retry revives it or
		// the retention sweep collects it.
		w.logger.WithFields(map[string]interface{}{
			"entry_id":   entry.ID,
			"message_id": entry.MessageID,
			"attempts":   entry.Attempts,
		}).Warn("Email permanently failed")

		if err := w.queueRepo.MarkAsPermanentlyFailed(w.writeCtx, workspace.ID, entry.ID, sendErr.Error()); err != nil {
			w.logger.WithFields(map[string]interface{}{
				"entry_id": entry.ID,
				"error":    err.Error(),
			}).Error("Failed to record permanently failed queue entry")
		}
		return
	}

	// Schedule retry with exponential backoff
	nextRetry := domain.CalculateNextRetryTime(entry.Attempts)
	if err := w.queueRepo.MarkAsFailed(w.writeCtx, workspace.ID, entry.ID, sendErr.Error(), &nextRetry); err != nil {
		w.logger.WithFields(map[string]interface{}{
			"entry_id": entry.ID,
			"error":    err.Error(),
		}).Error("Failed to mark as failed for retry")
	}
}

// upsertMessageHistory creates or updates a message history record after a send attempt
// On success: FailedAt and StatusInfo are nil (clears any previous failure)
// On failure: FailedAt is set to now, StatusInfo contains the error
func (w *EmailQueueWorker) upsertMessageHistory(
	ctx context.Context,
	workspaceID string,
	secretKey string,
	entry *domain.EmailQueueEntry,
	capturedMessageID string,
	sendErr error,
) {
	now := time.Now().UTC()

	message := &domain.MessageHistory{
		ID:              entry.MessageID,
		ContactEmail:    entry.ContactEmail,
		ContactID:       entry.ContactID,
		TemplateID:      entry.TemplateID,
		TemplateVersion: int64(entry.Payload.TemplateVersion),
		Channel:         "email",
		MessageData:     domain.MessageData{Data: entry.Payload.TemplateData}, // Include template data for logging
		SentAt:          entry.CreatedAt,                                      // Use queue entry creation time (stable across retries)
		CreatedAt:       entry.CreatedAt,
		UpdatedAt:       now,
	}
	// What the compiled HTML carries, decided when the entry was built. An entry
	// queued before the flags existed has neither and records NULL.
	message.OpensTracked = entry.Payload.OpensTracked
	message.ClicksTracked = entry.Payload.ClicksTracked
	// The translation it was rendered in, so its web version shows the same language.
	if entry.Payload.RenderedLanguage != nil {
		message.MessageData.Metadata = map[string]interface{}{
			domain.MessageMetadataRenderedLanguage: *entry.Payload.RenderedLanguage,
		}
	}

	// Set source (broadcast or automation)
	if entry.SourceType == domain.EmailQueueSourceBroadcast {
		message.BroadcastID = &entry.SourceID
	} else if entry.SourceType == domain.EmailQueueSourceAutomation {
		message.AutomationID = &entry.SourceID
	}
	// The list the email was sent for. The complaint/bounce trigger on message_history
	// records the contact's status on this list, and only when it is set.
	if entry.Payload.ListID != "" {
		message.ListID = &entry.Payload.ListID
	}

	// Record the recipient-visible Message-ID for ALL automation sends on providers
	// where we set the Message-ID ourselves, so an inbound reply's In-Reply-To
	// matches the exact source automation (not just exit_on_reply ones). This is
	// what lets a reply to a non-exit_on_reply automation NOT wrongly exit a
	// different exit_on_reply automation for the same contact.
	if entry.SourceType == domain.EmailQueueSourceAutomation && domain.ProviderSetsOwnMessageID(entry.ProviderKind) {
		// set_own (e.g. Mailgun): store the bracket-free value we set as the header.
		smtpMessageID := domain.RFCMessageIDValue(entry.MessageID, entry.Payload.FromAddress)
		message.SMTPMessageID = &smtpMessageID
	} else if entry.SourceType == domain.EmailQueueSourceAutomation && domain.ProviderCapturesMessageID(entry.ProviderKind) && capturedMessageID != "" {
		// capture (e.g. SES overwrites the Message-ID): store the provider-returned id,
		// reconstructed into the recipient-visible RFC Message-ID value. Only known
		// post-send, so this never runs on the pre-send upsert.
		smtpMessageID := domain.SESStoredMessageID(capturedMessageID)
		message.SMTPMessageID = &smtpMessageID
	}

	// Set failure info if send failed (will be cleared on retry success via UPSERT)
	if sendErr != nil {
		message.FailedAt = &now
		errStr := sendErr.Error()
		if len(errStr) > 255 {
			errStr = errStr[:255]
		}
		message.StatusInfo = &errStr
	}
	// On success: FailedAt and StatusInfo remain nil, clearing any previous failure

	// Upsert record (log errors but don't fail the send operation)
	if err := w.messageHistoryRepo.Upsert(ctx, workspaceID, secretKey, message); err != nil {
		w.logger.WithFields(map[string]interface{}{
			"entry_id":   entry.ID,
			"message_id": entry.MessageID,
			"error":      err.Error(),
		}).Warn("Failed to upsert message history")
	}
}

// cleanupTerminallyFailed sweeps abandoned entries past the retention window. It runs
// on the poll loop but no more often than CleanupInterval, because it walks every
// workspace and nothing here is urgent.
func (w *EmailQueueWorker) cleanupTerminallyFailed() {
	retentionDays := w.config.TerminalRetentionDays
	if retentionDays <= 0 {
		return
	}

	interval := w.config.CleanupInterval
	if interval <= 0 {
		interval = time.Hour
	}
	if time.Since(w.lastCleanupTime) < interval {
		return
	}
	w.lastCleanupTime = time.Now()

	workspaces, err := w.workspaceRepo.List(w.ctx)
	if err != nil {
		w.logger.WithField("error", err.Error()).Error("Failed to list workspaces for queue retention sweep")
		return
	}

	for _, workspace := range workspaces {
		days := retentionDays
		if w.retentionPeriod != nil {
			days = w.retentionPeriod(w.ctx, workspace)
		}
		if days <= 0 {
			continue // the workspace keeps its failed rows (data retention: off)
		}
		deleted, err := w.queueRepo.DeleteTerminallyFailedOlderThan(w.ctx, workspace.ID, days)
		if err != nil {
			w.logger.WithFields(map[string]interface{}{
				"workspace_id": workspace.ID,
				"error":        err.Error(),
			}).Error("Failed to sweep expired failed queue entries")
			continue
		}
		if deleted > 0 {
			w.logger.WithFields(map[string]interface{}{
				"workspace_id": workspace.ID,
				"deleted":      deleted,
			}).Info("Swept expired failed queue entries")
		}
	}
}

// DroppedForChangedRecipient returns how many emails the worker did not send, since it
// started, because their contact was deleted or changed address while they waited.
func (w *EmailQueueWorker) DroppedForChangedRecipient() int64 {
	return w.droppedForRecipient.Load()
}

// GetStats returns statistics about the rate limiters
func (w *EmailQueueWorker) GetStats() map[string]RateLimiterStats {
	return w.rateLimiter.GetStats()
}

// GetConfig returns the worker configuration
func (w *EmailQueueWorker) GetConfig() *EmailQueueWorkerConfig {
	return w.config
}

// GetCircuitBreakerStats returns statistics about all circuit breakers
func (w *EmailQueueWorker) GetCircuitBreakerStats() map[string]CircuitBreakerStats {
	return w.circuitBreaker.GetStats()
}

// SetRetentionPeriod makes the failed-row sweep read each workspace's data retention period.
func (w *EmailQueueWorker) SetRetentionPeriod(period func(ctx context.Context, workspace *domain.Workspace) int) {
	w.retentionPeriod = period
}
