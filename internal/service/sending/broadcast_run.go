package sending

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"slices"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service/sending/decision"
	"github.com/Notifuse/notifuse/pkg/logger"
)

// BroadcastConfig bounds the runs of the broadcasts. A zero field takes its default.
type BroadcastConfig struct {
	// Pass is how long a run works on a broadcast before the next one gets its turn.
	Pass time.Duration
	// StepTimeout bounds one step, and DepartureTimeout the copy of an audience.
	StepTimeout      time.Duration
	DepartureTimeout time.Duration
	// Lease is how long a broadcast belongs to its run, and DepartureLease how long when its audience
	// has to be copied. Each is longer than what its run can take.
	Lease          time.Duration
	DepartureLease time.Duration
	// WithoutIntegration is when to look again at a broadcast that no integration can send.
	WithoutIntegration time.Duration
	// Duration is how long a broadcast creates emails.
	Duration time.Duration
}

func (c BroadcastConfig) withDefaults() BroadcastConfig {
	for _, one := range []struct {
		field *time.Duration
		value time.Duration
	}{
		{&c.Pass, 10 * time.Second},
		{&c.StepTimeout, 30 * time.Second},
		{&c.DepartureTimeout, 9 * time.Minute},
		{&c.Lease, 90 * time.Second},
		{&c.DepartureLease, 10 * time.Minute},
		{&c.WithoutIntegration, time.Minute},
		{&c.Duration, decision.BroadcastDuration},
	} {
		if *one.field == 0 {
			*one.field = one.value
		}
	}
	return c
}

const (
	// marketingPriority is the priority of an email of a broadcast.
	marketingPriority = 5
	// cancelledAtOnce is how many emails one step cancels.
	cancelledAtOnce = 1000
	// countTries is how many runs try to count the emails of a broadcast that ends.
	countTries = 3
	// relaunchedRanks is how many recipients one step of a relaunch looks at.
	relaunchedRanks = 5000
)

// Broadcasts moves the broadcasts forward: it copies their audience, creates their emails a few at a time,
// runs their tests and announces their end. Everything it knows is in the database, so that a run goes on
// from wherever the previous one stopped, on any server.
type Broadcasts struct {
	store      BroadcastStore
	workspaces Workspaces
	logger     logger.Logger
	config     BroadcastConfig
}

// NewBroadcasts returns a Broadcasts.
func NewBroadcasts(store BroadcastStore, workspaces Workspaces, logger logger.Logger, config BroadcastConfig) *Broadcasts {
	return &Broadcasts{store: store, workspaces: workspaces, logger: logger, config: config.withDefaults()}
}

// Run works on the broadcasts of a workspace that are due, one after the other, and returns when the next
// one is, or 0 when none is planned. moved is called each time emails were created, and after each broadcast:
// there may be emails to send, and effects to carry out.
func (b *Broadcasts) Run(ctx context.Context, workspaceID string, moved func()) (time.Duration, error) {
	for {
		run, err := b.claim(ctx, workspaceID)
		if err != nil {
			return 0, err
		}
		if run == nil {
			stepCtx, cancel := context.WithTimeout(ctx, b.config.StepTimeout)
			defer cancel()
			return b.store.NextBroadcast(stepCtx, workspaceID)
		}
		err = b.work(ctx, workspaceID, *run, moved)
		moved()
		if err != nil {
			return 0, err
		}
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
	}
}

func (b *Broadcasts) claim(ctx context.Context, workspaceID string) (*domain.BroadcastRun, error) {
	stepCtx, cancel := context.WithTimeout(ctx, b.config.StepTimeout)
	defer cancel()
	return b.store.ClaimBroadcast(stepCtx, workspaceID, b.config.Lease, b.config.DepartureLease)
}

// broadcastPass is what a run did of a broadcast.
type broadcastPass struct {
	// status is the last one it read, or "" before the first.
	status   domain.BroadcastStatus
	advanced bool
	// capChecked tells that the monthly cap was looked at: once per run is enough.
	capChecked bool
	// created tells that emails were created, and onCreated says it each time.
	created   bool
	onCreated func()
	// next is when to look at the broadcast again, or 0 when only its user can move it.
	next time.Duration
}

// work does one pass on a broadcast, and records how it ended. It only fails when that cannot be recorded:
// the lease then ends by itself.
func (b *Broadcasts) work(ctx context.Context, workspaceID string, run domain.BroadcastRun, created func()) error {
	pass := broadcastPass{onCreated: created}
	err := b.pass(ctx, workspaceID, run, &pass)

	// The end of the pass is recorded even while the server stops.
	endCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), concludeTimeout)
	defer cancel()
	switch {
	case ctx.Err() != nil:
		return b.store.ReleaseBroadcast(endCtx, workspaceID, run, time.Millisecond) // not a failure of the broadcast
	case errors.Is(err, domain.ErrSendingDraining):
		return b.store.ReleaseBroadcast(endCtx, workspaceID, run, b.config.WithoutIntegration)
	case errors.Is(err, domain.ErrBroadcastRunLost):
		return b.store.ReleaseBroadcast(endCtx, workspaceID, run, decision.NextBroadcastLook(false, 0))
	case err == nil:
		return b.store.EndBroadcastRun(endCtx, workspaceID, run, pass.next)
	}

	failures := run.Failures
	if pass.advanced {
		failures = 1
	}
	b.logger.WithFields(map[string]interface{}{"workspace_id": workspaceID, "broadcast_id": run.BroadcastID, "failures": failures, "error": err.Error()}).
		Error("A run of a broadcast failed")
	if decision.AfterFailedBroadcastRun(pass.status, failures) == decision.BroadcastRunFailed {
		failErr := b.store.FailBroadcast(endCtx, workspaceID, run, domain.BroadcastFailureReasonExecutionMaxAttempts)
		if failErr == nil {
			return nil
		}
		b.logger.WithFields(map[string]interface{}{"workspace_id": workspaceID, "broadcast_id": run.BroadcastID, "error": failErr.Error()}).
			Error("The failure of a broadcast could not be written")
		endCtx, cancel = context.WithTimeout(context.WithoutCancel(ctx), concludeTimeout)
		defer cancel()
	}
	return b.store.RetryBroadcast(endCtx, workspaceID, run, decision.Backoff(domain.SendSourceBroadcast, failures))
}

// pass moves a broadcast forward until it has to wait, or for as long as a pass lasts.
func (b *Broadcasts) pass(ctx context.Context, workspaceID string, run domain.BroadcastRun, pass *broadcastPass) (err error) {
	defer func() {
		if cause := recover(); cause != nil {
			// Its text can quote the data of a contact: its type and where it comes from are enough.
			err = fmt.Errorf("the run of a broadcast panicked: %T\n%s", cause, debug.Stack())
		}
	}()
	workspace, err := b.workspaces.GetByID(ctx, workspaceID)
	if err != nil {
		return err
	}
	for start := time.Now(); ; {
		broadcast, work, err := b.read(ctx, workspaceID, run)
		if err != nil {
			return err
		}
		pass.status = broadcast.Status
		if run.Failures > decision.MaxBroadcastRuns && !pass.advanced && broadcast.Status != domain.BroadcastStatusCancelled {
			return errors.New("the previous runs ended without a word")
		}
		next := decision.NextBroadcastStep(b.progress(broadcast, work))
		// A broadcast that only has to end, or that waits for a winner, sends nothing: the cap does not stop it.
		if !pass.capChecked && broadcast.Status == domain.BroadcastStatusSending &&
			(next == decision.BroadcastStepCreate || next == decision.BroadcastStepRelaunch || work.Open > 0) {
			pass.capChecked = true
			paused, err := b.pauseAtTheCap(ctx, workspace, run)
			if err != nil || paused {
				return err
			}
		}
		done, err := b.step(ctx, workspace, run, broadcast, work, next, pass)
		if err != nil {
			return err
		}
		if !done {
			return nil
		}
		pass.advanced = true
		if time.Since(start) >= b.config.Pass || ctx.Err() != nil {
			pass.next = decision.NextBroadcastLook(true, 0)
			return ctx.Err()
		}
	}
}

func (b *Broadcasts) read(ctx context.Context, workspaceID string, run domain.BroadcastRun) (domain.BroadcastState, domain.BroadcastWork, error) {
	stepCtx, cancel := context.WithTimeout(ctx, b.config.StepTimeout)
	defer cancel()
	broadcast, err := b.store.BroadcastState(stepCtx, workspaceID, run)
	if err != nil {
		return broadcast, domain.BroadcastWork{}, err
	}
	work, err := b.store.BroadcastWork(stepCtx, workspaceID, run.BroadcastID)
	return broadcast, work, err
}

// progress is what the rules know of a broadcast.
func (b *Broadcasts) progress(broadcast domain.BroadcastState, work domain.BroadcastWork) decision.BroadcastProgress {
	return decision.BroadcastProgress{
		Status: broadcast.Status, Phase: broadcast.Phase, Announced: broadcast.Ended, Relaunching: broadcast.Relaunching,
		SampleLeft: work.SampleLeft, OthersLeft: work.OthersLeft, OpenEmails: work.Open > 0, CancellableEmails: work.Cancellable > 0,
		TimeOver: b.timeOver(broadcast), CreationStopped: broadcast.CreationStopped,
		AutomaticWinner: broadcast.Test.AutoSendWinner, TestOver: testOver(broadcast),
	}
}

func (b *Broadcasts) timeOver(broadcast domain.BroadcastState) bool {
	return broadcast.Lasted >= b.config.Duration
}

// testDuration is the time given to the test of a broadcast. A test whose winner is chosen by hand may
// have none.
func testDuration(test domain.BroadcastTestSettings) time.Duration {
	if test.TestDurationHours <= 0 {
		return decision.MaxABTestDuration
	}
	return time.Duration(test.TestDurationHours) * time.Hour
}

func testOver(broadcast domain.BroadcastState) bool {
	return broadcast.Phase == domain.BroadcastABPhaseWaitingWinner && broadcast.Tested >= testDuration(broadcast.Test)
}

// step does next, which is what the broadcast needs, and reports whether it did. When it did not, pass.next tells
// when to look again. Each write checks under lock that it still applies.
func (b *Broadcasts) step(ctx context.Context, workspace *domain.Workspace, run domain.BroadcastRun, broadcast domain.BroadcastState, work domain.BroadcastWork, next decision.BroadcastStep, pass *broadcastPass) (bool, error) {
	if next == decision.BroadcastStepNone {
		pass.next = 0
		return false, nil
	}
	pass.next = decision.NextBroadcastLook(pass.created, b.untilNews(broadcast))
	if next == decision.BroadcastStepDepart {
		return b.depart(ctx, workspace, run, broadcast.Late, pass)
	}

	ctx, cancel := context.WithTimeout(ctx, b.config.StepTimeout)
	defer cancel()
	created := func(done bool, err error) (bool, error) {
		if done && err == nil {
			pass.created = true
			pass.onCreated()
		}
		return done, err
	}
	sending := func(broadcast domain.BroadcastState) bool {
		return broadcast.Status == domain.BroadcastStatusSending && !broadcast.CreationStopped
	}
	// The locks can be waited for: the time left is read again behind them.
	creating := func(broadcast domain.BroadcastState) bool { return sending(broadcast) && !b.timeOver(broadcast) }
	switch next {
	case decision.BroadcastStepCreate:
		slice := newSlice(decision.EmailsToCreate(work.Ready, work.Open))
		slice.Sample = work.SampleLeft
		if slice.Limit == 0 {
			return false, nil
		}
		return created(b.store.CreateBroadcastEmails(ctx, workspace.ID, run, slice, func(now domain.BroadcastState) bool {
			return creating(now) && !now.Relaunching && (slice.Sample || !decision.CreatesSampleOnly(now.Phase))
		}))
	case decision.BroadcastStepRelaunch:
		slice := newSlice(decision.EmailsToCreate(work.Ready, work.Open))
		slice.Ranks = relaunchedRanks
		if slice.Limit == 0 {
			return false, nil
		}
		return created(b.store.RelaunchBroadcastEmails(ctx, workspace.ID, run, slice, creating))
	case decision.BroadcastStepEndSample:
		return b.store.EndBroadcastSample(ctx, workspace.ID, run, func(now domain.BroadcastState) bool {
			return sending(now) && !now.Relaunching && now.Phase == domain.BroadcastABPhaseTesting
		})
	case decision.BroadcastStepPickWinner:
		results, err := b.store.BroadcastTestResults(ctx, workspace.ID, run, len(broadcast.Test.Variations))
		if err != nil {
			return false, err
		}
		return b.store.PickBroadcastWinner(ctx, workspace.ID, run, bestVariation(broadcast.Test, results), func(now domain.BroadcastState) bool {
			return sending(now) && !now.Relaunching && now.Winner == "" && now.Test.AutoSendWinner && testOver(now)
		})
	case decision.BroadcastStepStopCreating:
		return b.store.StopBroadcastCreation(ctx, workspace.ID, run, func(now domain.BroadcastState) bool { return sending(now) && b.timeOver(now) })
	case decision.BroadcastStepCancelEmails:
		return b.store.CancelBroadcastEmails(ctx, workspace.ID, run, cancelledAtOnce, func(now domain.BroadcastState) bool {
			return now.Status == domain.BroadcastStatusCancelled && !now.Ended
		})
	case decision.BroadcastStepFinish:
		outcomes, err := b.outcomes(ctx, workspace.ID, run)
		if err != nil {
			return false, err
		}
		return b.store.FinishBroadcast(ctx, workspace.ID, run, outcomes, func(now domain.BroadcastState) bool {
			return now.Status == domain.BroadcastStatusCancelled && !now.Ended || now.Status == domain.BroadcastStatusSending && !now.Relaunching
		})
	}
	return false, nil
}

// outcomes counts the emails of a broadcast that ends. One that several runs could not count in time ends
// without: its end matters more.
func (b *Broadcasts) outcomes(ctx context.Context, workspaceID string, run domain.BroadcastRun) ([]byte, error) {
	countCtx, cancel := context.WithTimeout(ctx, b.config.StepTimeout*2/3)
	defer cancel()
	outcomes, err := b.store.BroadcastOutcomes(countCtx, workspaceID, run.BroadcastID)
	if err != nil && countCtx.Err() != nil && ctx.Err() == nil && run.Failures >= countTries {
		b.logger.WithFields(map[string]interface{}{"workspace_id": workspaceID, "broadcast_id": run.BroadcastID}).
			Warn("The emails of a broadcast took too long to count, its end is announced without them")
		return nil, nil
	}
	return outcomes, err
}

func newSlice(limit int) domain.BroadcastSlice {
	return domain.BroadcastSlice{
		Limit: limit, Priority: marketingPriority, MaxAttempts: decision.MaxAttempts(domain.SendSourceBroadcast), Validity: decision.Lifetime(domain.SendSourceBroadcast, 0),
	}
}

// untilNews returns in how long something is known to happen to a broadcast that sends, or 0.
func (b *Broadcasts) untilNews(broadcast domain.BroadcastState) time.Duration {
	if broadcast.Status != domain.BroadcastStatusSending || broadcast.CreationStopped {
		return 0
	}
	until := b.config.Duration - broadcast.Lasted
	if broadcast.Phase == domain.BroadcastABPhaseWaitingWinner && broadcast.Test.AutoSendWinner {
		if left := testDuration(broadcast.Test) - broadcast.Tested; left > 0 {
			until = min(until, left)
		}
	}
	return max(until, time.Millisecond)
}

// depart starts a broadcast. One that some of the emails could not follow, because a role has no integration,
// waits for it: the emails its recipients trigger, such as a confirmation, go through the other role. One that
// is late waits for its user: what it says may no longer be true.
func (b *Broadcasts) depart(ctx context.Context, workspace *domain.Workspace, run domain.BroadcastRun, late bool, pass *broadcastPass) (bool, error) {
	if late {
		pauseCtx, cancel := context.WithTimeout(ctx, b.config.StepTimeout)
		defer cancel()
		pass.next = 0
		return false, b.store.PauseBroadcastRun(pauseCtx, workspace.ID, run, domain.BroadcastPauseCauseLate)
	}
	if !canSend(workspace) {
		pass.next = b.config.WithoutIntegration
		return false, nil
	}
	timezone := workspace.Settings.Timezone
	if !domain.IsValidTimezone(timezone) {
		timezone = "UTC"
	}
	departCtx, cancel := context.WithTimeout(ctx, b.config.DepartureTimeout+concludeTimeout)
	defer cancel()
	err := b.store.DepartBroadcast(departCtx, workspace.ID, run, domain.BroadcastDeparture{Timezone: timezone, Within: b.config.DepartureTimeout})
	var gone *domain.ErrBroadcastAudienceGone
	if errors.As(err, &gone) {
		failCtx, cancel := context.WithTimeout(ctx, b.config.StepTimeout)
		defer cancel()
		pass.next = 0
		return false, b.store.FailBroadcast(failCtx, workspace.ID, run, gone.Reason)
	}
	return err == nil, err
}

// canSend reports whether both roles of a workspace have an integration in use.
func canSend(workspace *domain.Workspace) bool {
	for _, role := range sendRoles {
		if !slices.ContainsFunc(workspace.SendChain(role), func(integration *domain.Integration) bool { return !integration.SendingSettings().Disabled }) {
			return false
		}
	}
	return true
}

// pauseAtTheCap pauses a broadcast whose integrations all sent what they can this month.
func (b *Broadcasts) pauseAtTheCap(ctx context.Context, workspace *domain.Workspace, run domain.BroadcastRun) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, b.config.StepTimeout)
	defer cancel()
	chain := workspace.SendChain(domain.SendRoleMarketing)
	if !slices.ContainsFunc(chain, hasCap) {
		return false, nil
	}
	sent, err := b.store.IntegrationUsage(ctx, workspace.ID, integrationIDs(chain), monthStart(workspace))
	if err != nil {
		return false, err
	}
	usage := make([]decision.CapUsageOf, len(chain))
	for i, integration := range chain {
		settings := integration.SendingSettings()
		usage[i] = decision.CapUsageOf{Disabled: settings.Disabled, CapUsage: decision.CapUsage{SentMonth: sent[integration.ID].SentMonth, CapMonth: settings.CapMonth}}
	}
	if !decision.MonthlyCapPauses(usage) {
		return false, nil
	}
	return true, b.store.PauseBroadcastRun(ctx, workspace.ID, run, domain.BroadcastPauseCauseMonthlyCap)
}

// bestVariation returns the variation with the best rate, the first one when nothing can be compared.
func bestVariation(test domain.BroadcastTestSettings, results []domain.BroadcastVariationResult) domain.BroadcastWinner {
	measure := func(result domain.BroadcastVariationResult) decision.VariationResult {
		if test.AutoSendWinnerMetric == domain.TestWinnerMetricClickRate {
			return decision.VariationResult{Hits: result.Clicked, Tracked: result.ClicksTracked}
		}
		return decision.VariationResult{Hits: result.Opened, Tracked: result.OpensTracked}
	}
	winner := domain.BroadcastWinner{TemplateID: test.Variations[0].TemplateID, Origin: domain.BroadcastWinnerOriginAutomaticFallbackFirst}
	var best decision.VariationResult
	for i, result := range results {
		measured := measure(result)
		if measured.Tracked > 0 {
			winner.Origin = domain.BroadcastWinnerOriginAutomatic
		}
		if measured.Beats(best) {
			best, winner.TemplateID = measured, test.Variations[i].TemplateID
		}
	}
	return winner
}
