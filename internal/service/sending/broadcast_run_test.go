package sending

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service/sending/decision"
)

// simulatedBroadcast is a store with one broadcast in memory. Its emails are all sent between two runs. The
// call number failAt fails, before its write or, with failAfter, after it.
type simulatedBroadcast struct {
	state          domain.BroadcastState
	sample, others int
	open, sent     int
	failed         int // the emails a relaunch has to send again
	finished       int
	due            bool
	held           bool
	attempts       int
	paused         domain.BroadcastPauseCause
	failure        domain.BroadcastFailureReason
	usage          map[string]domain.IntegrationUsage
	outcomes       []byte // what the end announced
	countsFor      time.Duration
	beforeLock     func() // runs once a step waits for its locks

	calls, failAt int
	failAfter     bool
	steps         []string
	next          time.Duration
}

var _ BroadcastStore = (*simulatedBroadcast)(nil)

var errAway = errors.New("database away")

func newSimulatedBroadcast(test domain.BroadcastTestSettings) *simulatedBroadcast {
	return &simulatedBroadcast{due: true, state: domain.BroadcastState{Name: "The letter", Status: domain.BroadcastStatusScheduled, Due: true, Test: test, RelaunchedTo: -1}}
}

// call plays one write, with its failure.
func (s *simulatedBroadcast) call(step string, write func()) error {
	s.calls++
	if s.calls == s.failAt && !s.failAfter {
		return errAway
	}
	s.steps = append(s.steps, step)
	write()
	if s.calls == s.failAt {
		return errAway
	}
	return nil
}

func (s *simulatedBroadcast) ClaimBroadcast(context.Context, string, time.Duration, time.Duration) (*domain.BroadcastRun, error) {
	if !s.due || s.held {
		return nil, nil
	}
	s.held = true
	s.attempts++
	return &domain.BroadcastRun{BroadcastID: "campaign", Token: "token", Failures: s.attempts}, nil
}

func (s *simulatedBroadcast) NextBroadcast(context.Context, string) (time.Duration, error) {
	return s.next, nil
}

func (s *simulatedBroadcast) BroadcastState(context.Context, string, domain.BroadcastRun) (domain.BroadcastState, error) {
	return s.state, s.call("read", func() {})
}

func (s *simulatedBroadcast) BroadcastWork(context.Context, string, string) (domain.BroadcastWork, error) {
	return domain.BroadcastWork{SampleLeft: s.sample > 0, OthersLeft: s.others > 0, Ready: s.open, Open: s.open, Cancellable: s.open}, s.call("work", func() {})
}

func (s *simulatedBroadcast) DepartBroadcast(context.Context, string, domain.BroadcastRun, domain.BroadcastDeparture) error {
	return s.call("depart", func() {
		s.state.Status, s.state.Phase, s.state.Copied, s.others = domain.BroadcastStatusSending, domain.BroadcastABPhaseNone, true, 600
		if s.state.HasTest() {
			s.state.Phase, s.sample, s.others = domain.BroadcastABPhaseTesting, 300, 300
		}
	})
}

func (s *simulatedBroadcast) step(name string, allowed func(domain.BroadcastState) bool, write func() bool) (bool, error) {
	done := false
	err := s.call(name, func() {
		if s.beforeLock != nil {
			s.beforeLock()
		}
		if allowed(s.state) {
			if done = write(); done {
				s.attempts = 0
			}
		}
	})
	return done && err == nil, err
}

func (s *simulatedBroadcast) CreateBroadcastEmails(_ context.Context, _ string, _ domain.BroadcastRun, slice domain.BroadcastSlice, allowed func(domain.BroadcastState) bool) (bool, error) {
	return s.step("create", allowed, func() bool {
		left := &s.others
		if slice.Sample {
			left = &s.sample
		}
		count := min(*left, slice.Limit)
		*left -= count
		s.open += count
		return count > 0
	})
}

func (s *simulatedBroadcast) RelaunchBroadcastEmails(_ context.Context, _ string, _ domain.BroadcastRun, slice domain.BroadcastSlice, allowed func(domain.BroadcastState) bool) (bool, error) {
	return s.step("relaunch", allowed, func() bool {
		count := min(s.failed, slice.Limit)
		s.failed -= count
		s.open += count
		s.state.Relaunching = s.failed > 0
		return true
	})
}

func (s *simulatedBroadcast) EndBroadcastSample(_ context.Context, _ string, _ domain.BroadcastRun, allowed func(domain.BroadcastState) bool) (bool, error) {
	return s.step("end sample", allowed, func() bool { s.state.Phase = domain.BroadcastABPhaseWaitingWinner; return true })
}

func (s *simulatedBroadcast) BroadcastTestResults(context.Context, string, domain.BroadcastRun, int) ([]domain.BroadcastVariationResult, error) {
	return []domain.BroadcastVariationResult{{Opened: 1, OpensTracked: 100}, {Opened: 2, OpensTracked: 100}}, s.call("results", func() {})
}

func (s *simulatedBroadcast) PickBroadcastWinner(_ context.Context, _ string, _ domain.BroadcastRun, winner domain.BroadcastWinner, allowed func(domain.BroadcastState) bool) (bool, error) {
	return s.step("winner", allowed, func() bool {
		s.state.Phase, s.state.Winner = domain.BroadcastABPhaseSendingWinner, winner.TemplateID
		return true
	})
}

func (s *simulatedBroadcast) StopBroadcastCreation(_ context.Context, _ string, _ domain.BroadcastRun, allowed func(domain.BroadcastState) bool) (bool, error) {
	return s.step("stop creating", allowed, func() bool { s.state.CreationStopped, s.state.Relaunching = true, false; return true })
}

func (s *simulatedBroadcast) CancelBroadcastEmails(_ context.Context, _ string, _ domain.BroadcastRun, limit int, allowed func(domain.BroadcastState) bool) (bool, error) {
	return s.step("cancel", allowed, func() bool { count := min(limit, s.open); s.open -= count; return count > 0 })
}

func (s *simulatedBroadcast) BroadcastOutcomes(ctx context.Context, _, _ string) ([]byte, error) {
	if s.countsFor > 0 {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(s.countsFor):
		}
	}
	return []byte(`{"sent": 600}`), s.call("count", func() {})
}

func (s *simulatedBroadcast) FinishBroadcast(_ context.Context, _ string, _ domain.BroadcastRun, outcomes []byte, allowed func(domain.BroadcastState) bool) (bool, error) {
	return s.step("finish", allowed, func() bool {
		if s.open > 0 {
			return false
		}
		s.outcomes = outcomes
		if s.state.Status != domain.BroadcastStatusCancelled {
			s.state.Status = domain.BroadcastStatusCompleted
		}
		s.state.Ended = true
		s.finished++
		s.due, s.held = false, false
		return true
	})
}

func (s *simulatedBroadcast) FailBroadcast(_ context.Context, _ string, _ domain.BroadcastRun, reason domain.BroadcastFailureReason) error {
	if s.state.Status != domain.BroadcastStatusScheduled && s.state.Status != domain.BroadcastStatusSending {
		return domain.ErrBroadcastRunLost
	}
	return s.call("fail", func() { s.state.Status, s.failure, s.due, s.held = domain.BroadcastStatusFailed, reason, false, false })
}

func (s *simulatedBroadcast) PauseBroadcastRun(_ context.Context, _ string, _ domain.BroadcastRun, cause domain.BroadcastPauseCause) error {
	return s.call("pause", func() { s.state.Status, s.paused, s.due, s.held = domain.BroadcastStatusPaused, cause, false, false })
}

func (s *simulatedBroadcast) ReleaseBroadcast(_ context.Context, _ string, _ domain.BroadcastRun, next time.Duration) error {
	if s.held {
		s.attempts = max(s.attempts-1, 0)
		s.held, s.due, s.next = false, false, next
	}
	return nil
}

func (s *simulatedBroadcast) EndBroadcastRun(_ context.Context, _ string, _ domain.BroadcastRun, next time.Duration) error {
	if s.held {
		s.attempts = 0
		s.held, s.due, s.next = false, false, next
	}
	return nil
}

func (s *simulatedBroadcast) RetryBroadcast(_ context.Context, _ string, _ domain.BroadcastRun, delay time.Duration) error {
	if s.held {
		s.attempts = max(s.attempts, 1)
		s.held, s.due, s.next = false, false, delay
	}
	return nil
}

func (s *simulatedBroadcast) IntegrationUsage(context.Context, string, []string, time.Time) (map[string]domain.IntegrationUsage, error) {
	return s.usage, s.call("usage", func() {})
}

func (s *simulatedBroadcast) over() bool {
	return s.state.Ended || s.state.Status == domain.BroadcastStatusFailed || s.state.Status == domain.BroadcastStatusPaused
}

func simulatedRuns(store BroadcastStore, workspace *domain.Workspace) *Broadcasts {
	workspaces := fakeWorkspaces{testWorkspace: workspace}
	return NewBroadcasts(store, workspaces, testLogger(), BroadcastConfig{})
}

// play runs a broadcast to its end. All its emails leave between two runs, and its test lasts one of them.
func (s *simulatedBroadcast) play(t *testing.T, runs *Broadcasts) {
	t.Helper()
	for round := 0; !s.over(); round++ {
		require.Less(t, round, 40, "it never ends: %+v", s.state)
		s.due = true
		_, err := runs.Run(context.Background(), testWorkspace, func() {})
		require.NoError(t, err)
		s.sent += s.open
		s.open = 0
		if s.state.Phase == domain.BroadcastABPhaseWaitingWinner {
			s.state.Tested = time.Hour
		}
	}
}

func testWithWinner() domain.BroadcastTestSettings {
	return domain.BroadcastTestSettings{Enabled: true, SamplePercentage: 50, TestDurationHours: 1, AutoSendWinner: true, AutoSendWinnerMetric: domain.TestWinnerMetricOpenRate,
		Variations: []domain.BroadcastVariation{{TemplateID: "letter"}, {TemplateID: "other"}}}
}

// A failure before or after any call to the database changes nothing to what becomes of a broadcast.
func TestBroadcastEndsTheSameAfterAFailureAnywhere(t *testing.T) {
	for name, test := range map[string]domain.BroadcastTestSettings{"no test": {Variations: []domain.BroadcastVariation{{TemplateID: "letter"}}}, "with a test": testWithWinner()} {
		t.Run(name, func(t *testing.T) {
			workspace := workspaceWith(emailIntegration("first", domain.EmailProviderKindSMTP))
			whole := newSimulatedBroadcast(test)
			whole.play(t, simulatedRuns(whole, workspace))
			require.Equal(t, domain.BroadcastStatusCompleted, whole.state.Status)
			require.Equal(t, 600, whole.sent)
			require.Equal(t, 1, whole.finished)
			for _, after := range []bool{false, true} {
				for failAt := 1; failAt <= whole.calls; failAt++ {
					broken := newSimulatedBroadcast(test)
					broken.failAt, broken.failAfter = failAt, after
					broken.play(t, simulatedRuns(broken, workspace))
					where := fmt.Sprintf("call %d, after its write: %t", failAt, after)
					require.Equal(t, whole.state, broken.state, where)
					require.Equal(t, []int{600, 1}, []int{broken.sent, broken.finished}, where)
				}
			}
		})
	}
}

// Requirements: SEND-017.
func TestWinnerIsTheBestVariation(t *testing.T) {
	test := testWithWinner()
	store := newSimulatedBroadcast(test)
	store.play(t, simulatedRuns(store, workspaceWith(emailIntegration("first", domain.EmailProviderKindSMTP))))
	assert.Equal(t, "other", store.state.Winner)

	for name, tt := range map[string]struct {
		metric  domain.TestWinnerMetric
		results []domain.BroadcastVariationResult
		want    domain.BroadcastWinner
	}{
		"nothing measured": {domain.TestWinnerMetricOpenRate, make([]domain.BroadcastVariationResult, 2), domain.BroadcastWinner{TemplateID: "letter", Origin: domain.BroadcastWinnerOriginAutomaticFallbackFirst}},
		"a tie":            {domain.TestWinnerMetricOpenRate, []domain.BroadcastVariationResult{{Opened: 1, OpensTracked: 2}, {Opened: 2, OpensTracked: 4}}, domain.BroadcastWinner{TemplateID: "letter", Origin: domain.BroadcastWinnerOriginAutomatic}},
		"a rate, not a count": {domain.TestWinnerMetricOpenRate, []domain.BroadcastVariationResult{{Opened: 10, OpensTracked: 100}, {Opened: 9, OpensTracked: 10}},
			domain.BroadcastWinner{TemplateID: "other", Origin: domain.BroadcastWinnerOriginAutomatic}},
		"clicks": {domain.TestWinnerMetricClickRate, []domain.BroadcastVariationResult{{Opened: 9, OpensTracked: 10, Clicked: 1, ClicksTracked: 10}, {Clicked: 2, ClicksTracked: 10}},
			domain.BroadcastWinner{TemplateID: "other", Origin: domain.BroadcastWinnerOriginAutomatic}},
	} {
		t.Run(name, func(t *testing.T) {
			test.AutoSendWinnerMetric = tt.metric
			assert.Equal(t, tt.want, bestVariation(test, tt.results))
		})
	}
}

// Requirements: SEND-011, SEND-062.
func TestRunsOfABroadcastThatIsNotSending(t *testing.T) {
	workspace := workspaceWith(emailIntegration("first", domain.EmailProviderKindSMTP))
	t.Run("cancelled", func(t *testing.T) {
		store := newSimulatedBroadcast(domain.BroadcastTestSettings{})
		store.state.Status, store.others, store.open = domain.BroadcastStatusCancelled, 100, 2500
		_, err := simulatedRuns(store, workspace).Run(context.Background(), testWorkspace, func() {})
		require.NoError(t, err)
		assert.Equal(t, domain.BroadcastStatusCancelled, store.state.Status)
		assert.Equal(t, 1, store.finished)
		assert.Zero(t, store.sent)
	})
	t.Run("too long", func(t *testing.T) {
		store := newSimulatedBroadcast(domain.BroadcastTestSettings{})
		store.state.Status, store.state.Lasted, store.others, store.failed, store.state.Relaunching = domain.BroadcastStatusSending, decision.BroadcastDuration, 100, 10, true
		store.play(t, simulatedRuns(store, workspace))
		assert.Equal(t, 1, store.finished)
		assert.Equal(t, []int{100, 0}, []int{store.others, store.sent})
	})
	t.Run("relaunched", func(t *testing.T) {
		store := newSimulatedBroadcast(domain.BroadcastTestSettings{})
		store.state.Status, store.failed, store.state.Relaunching, store.others = domain.BroadcastStatusSending, 700, true, 5
		store.play(t, simulatedRuns(store, workspace))
		assert.Equal(t, 705, store.sent)
	})
	t.Run("paused", func(t *testing.T) {
		store := newSimulatedBroadcast(domain.BroadcastTestSettings{})
		store.state.Status, store.others = domain.BroadcastStatusPaused, 5
		_, err := simulatedRuns(store, workspace).Run(context.Background(), testWorkspace, func() {})
		require.NoError(t, err)
		assert.Zero(t, store.open)
		assert.Zero(t, store.next, "only its user moves it")
	})
	t.Run("late", func(t *testing.T) {
		for name, chain := range map[string]*domain.Workspace{"with an integration": workspace, "without one": workspaceWith()} {
			store := newSimulatedBroadcast(domain.BroadcastTestSettings{})
			store.state.Late = true
			_, err := simulatedRuns(store, chain).Run(context.Background(), testWorkspace, func() {})
			require.NoError(t, err, name)
			assert.Equal(t, domain.BroadcastStatusPaused, store.state.Status, name)
			assert.Equal(t, domain.BroadcastPauseCauseLate, store.paused, name)
			assert.Zero(t, store.open+store.sent, "%s: it did not start", name)
			assert.Zero(t, store.next, "only its user moves it")
		}
	})
}

func TestBroadcastWaitsForAnIntegrationOfEachRole(t *testing.T) {
	disabled := emailIntegration("last", domain.EmailProviderKindSMTP)
	disabled.Sending = &domain.IntegrationSending{Disabled: true}
	for name, workspace := range map[string]*domain.Workspace{
		"none": workspaceWith(), "marketing disabled": workspaceWith(emailIntegration("first", domain.EmailProviderKindSMTP), disabled),
		"transactional disabled": workspaceWith(disabled, emailIntegration("first", domain.EmailProviderKindSMTP)),
	} {
		t.Run(name, func(t *testing.T) {
			store := newSimulatedBroadcast(domain.BroadcastTestSettings{})
			_, err := simulatedRuns(store, workspace).Run(context.Background(), testWorkspace, func() {})
			require.NoError(t, err)
			assert.Equal(t, domain.BroadcastStatusScheduled, store.state.Status)
			assert.Equal(t, time.Minute, store.next)
			assert.Zero(t, store.attempts, "it is not a failure")
		})
	}
}

func TestBroadcastPausesAtTheMonthlyCapOfItsChain(t *testing.T) {
	capped := emailIntegration("first", domain.EmailProviderKindSMTP)
	capped.Sending = &domain.IntegrationSending{CapMonth: 100}
	for sent, want := range map[int64]domain.BroadcastPauseCause{99: "", 100: domain.BroadcastPauseCauseMonthlyCap} {
		store := newSimulatedBroadcast(domain.BroadcastTestSettings{})
		store.state.Status, store.others = domain.BroadcastStatusSending, 5
		store.usage = map[string]domain.IntegrationUsage{"first": {SentMonth: sent}}
		_, err := simulatedRuns(store, workspaceWith(capped)).Run(context.Background(), testWorkspace, func() {})
		require.NoError(t, err)
		assert.Equal(t, want, store.paused)
	}

	over := newSimulatedBroadcast(domain.BroadcastTestSettings{})
	over.state.Status, over.usage = domain.BroadcastStatusSending, map[string]domain.IntegrationUsage{"first": {SentMonth: 100}}
	over.play(t, simulatedRuns(over, workspaceWith(capped)))
	assert.Equal(t, 1, over.finished, "one that has nothing left to send ends")
	assert.NotContains(t, over.steps, "usage")

	waiting := newSimulatedBroadcast(testWithWinner())
	waiting.state.Status, waiting.state.Phase, waiting.others, waiting.usage = domain.BroadcastStatusSending, domain.BroadcastABPhaseWaitingWinner, 5, over.usage
	_, err := simulatedRuns(waiting, workspaceWith(capped)).Run(context.Background(), testWorkspace, func() {})
	require.NoError(t, err)
	assert.Empty(t, waiting.paused, "nor is one that waits for its winner paused")

	long := newSimulatedBroadcast(domain.BroadcastTestSettings{})
	long.state.Status, long.others, long.usage = domain.BroadcastStatusSending, 1000, map[string]domain.IntegrationUsage{"first": {SentMonth: 99}}
	_, err = simulatedRuns(long, workspaceWith(capped)).Run(context.Background(), testWorkspace, func() {})
	require.NoError(t, err)
	looks := 0
	for _, step := range long.steps {
		if step == "usage" {
			looks++
		}
	}
	assert.Equal(t, []int{1000, 1}, []int{long.open, looks}, "a run of several steps looks at the cap once")
}

// The time of a broadcast ends while a step waits for its locks: it creates nothing.
//
// Requirements: SEND-011.
func TestStepThatWaitsPastTheTimeOfItsBroadcastCreatesNothing(t *testing.T) {
	for name, prepare := range map[string]func(*simulatedBroadcast){
		"creation": func(s *simulatedBroadcast) { s.others = 100 },
		"relaunch": func(s *simulatedBroadcast) { s.failed, s.state.Relaunching = 100, true },
	} {
		t.Run(name, func(t *testing.T) {
			store := newSimulatedBroadcast(domain.BroadcastTestSettings{})
			store.state.Status = domain.BroadcastStatusSending
			prepare(store)
			store.beforeLock = func() { store.state.Lasted = decision.BroadcastDuration }
			store.play(t, simulatedRuns(store, workspaceWith(emailIntegration("first", domain.EmailProviderKindSMTP))))
			assert.Equal(t, []int{0, 1}, []int{store.sent, store.finished})
		})
	}
}

// A user acts while a step waits for its locks: the step gives way.
func TestStepGivesWayToWhatChangedBehindItsLocks(t *testing.T) {
	waiting := func(s *simulatedBroadcast) {
		s.state.Test, s.state.Phase, s.state.Tested, s.others = testWithWinner(), domain.BroadcastABPhaseWaitingWinner, time.Hour, 5
	}
	for name, tt := range map[string]struct {
		prepare, change func(*simulatedBroadcast)
		winner          string
	}{
		"the end, and a relaunch":                            {func(*simulatedBroadcast) {}, func(s *simulatedBroadcast) { s.failed, s.state.Relaunching = 10, true }, ""},
		"the winner, and a pause that was not counted":       {waiting, func(s *simulatedBroadcast) { s.state.Tested = time.Minute }, ""},
		"the winner, and another chosen by hand":             {waiting, func(s *simulatedBroadcast) { s.state.Winner = "letter" }, "letter"},
		"a creation, and a relaunch":                         {func(s *simulatedBroadcast) { s.others = 100 }, func(s *simulatedBroadcast) { s.state.Relaunching = true }, ""},
		"the creation of the others, and a test that starts": {func(s *simulatedBroadcast) { s.others = 100 }, func(s *simulatedBroadcast) { s.state.Phase = domain.BroadcastABPhaseTesting }, ""},
	} {
		t.Run(name, func(t *testing.T) {
			store := newSimulatedBroadcast(domain.BroadcastTestSettings{})
			store.state.Status = domain.BroadcastStatusSending
			tt.prepare(store)
			changed := false
			store.beforeLock = func() { changed = true; tt.change(store) }
			_, err := simulatedRuns(store, workspaceWith(emailIntegration("first", domain.EmailProviderKindSMTP))).Run(context.Background(), testWorkspace, func() {})
			require.NoError(t, err)
			assert.True(t, changed)
			assert.Zero(t, store.finished)
			assert.Equal(t, tt.winner, store.state.Winner)
			assert.Zero(t, store.open)
		})
	}
}

func TestEndAnnouncesTheOutcomesThatCouldBeCounted(t *testing.T) {
	workspace := workspaceWith(emailIntegration("first", domain.EmailProviderKindSMTP))
	for name, tt := range map[string]struct {
		countsFor time.Duration
		runs      int
		want      []byte
	}{"in time": {0, 1, []byte(`{"sent": 600}`)}, "too long": {time.Minute, countTries, nil}} {
		t.Run(name, func(t *testing.T) {
			store := newSimulatedBroadcast(domain.BroadcastTestSettings{})
			store.state.Status, store.countsFor = domain.BroadcastStatusSending, tt.countsFor
			runs := NewBroadcasts(store, fakeWorkspaces{testWorkspace: workspace}, testLogger(), BroadcastConfig{StepTimeout: 300 * time.Millisecond})
			for run := 1; run <= tt.runs; run++ {
				assert.Zero(t, store.finished, "it is counted again before the end is told without")
				store.due = true
				_, err := runs.Run(context.Background(), testWorkspace, func() {})
				require.NoError(t, err)
			}
			assert.Equal(t, 1, store.finished)
			assert.Equal(t, tt.want, store.outcomes)
		})
	}
	t.Run("the database fails", func(t *testing.T) {
		store := newSimulatedBroadcast(domain.BroadcastTestSettings{})
		store.state.Status, store.failAt = domain.BroadcastStatusSending, 3
		_, err := simulatedRuns(store, workspace).Run(context.Background(), testWorkspace, func() {})
		require.NoError(t, err)
		assert.Zero(t, store.finished, "it is counted again later")
		assert.Equal(t, 1, store.attempts)
	})
}

// Failures far apart do not add up: a broadcast with a rare one is not given up.
//
// Requirements: SEND-013.
func TestRunThatGoesWellForgetsTheFailuresBeforeIt(t *testing.T) {
	store := newSimulatedBroadcast(testWithWinner())
	store.state.Status, store.state.Phase, store.others = domain.BroadcastStatusSending, domain.BroadcastABPhaseWaitingWinner, 5
	runs := simulatedRuns(store, workspaceWith(emailIntegration("first", domain.EmailProviderKindSMTP)))
	for round := 0; round < 2*decision.MaxBroadcastRuns; round++ {
		store.due, store.calls, store.failAt = true, 0, 1-round%2 // one run out of two fails, the other has nothing to do yet
		_, err := runs.Run(context.Background(), testWorkspace, func() {})
		require.NoError(t, err)
	}
	assert.Zero(t, store.attempts)
	assert.Empty(t, store.failure)
}

// panickingStore panics each time a broadcast is read.
type panickingStore struct{ *simulatedBroadcast }

func (panickingStore) BroadcastWork(context.Context, string, string) (domain.BroadcastWork, error) {
	panic("broken by ada@example.com")
}

func TestPanicOfARunIsLoggedWithoutItsText(t *testing.T) {
	store := newSimulatedBroadcast(domain.BroadcastTestSettings{})
	store.state.Status = domain.BroadcastStatusSending
	var lines []string
	runs := NewBroadcasts(panickingStore{store}, fakeWorkspaces{testWorkspace: workspaceWith(emailIntegration("first", domain.EmailProviderKindSMTP))}, recordingLogger{Logger: testLogger(), lines: &lines}, BroadcastConfig{})
	_, err := runs.Run(context.Background(), testWorkspace, func() {})
	require.NoError(t, err)
	written := strings.Join(lines, "\n")
	assert.Contains(t, written, "BroadcastWork", "it tells where")
	assert.NotContains(t, written, "ada@example.com")
}

// Requirements: SEND-013, SEND-150.
func TestRunsThatFailEndTheBroadcast(t *testing.T) {
	workspace := workspaceWith(emailIntegration("first", domain.EmailProviderKindSMTP))
	fail := func(t *testing.T, store *simulatedBroadcast, runs *Broadcasts) {
		t.Helper()
		var delays []time.Duration
		for run := 1; run <= decision.MaxBroadcastRuns; run++ {
			require.False(t, store.over(), "run %d", run)
			store.due = true
			_, err := runs.Run(context.Background(), testWorkspace, func() {})
			require.NoError(t, err)
			delays = append(delays, store.next)
		}
		assert.IsNonDecreasing(t, delays)
	}
	t.Run("a panic", func(t *testing.T) {
		store := newSimulatedBroadcast(domain.BroadcastTestSettings{})
		fail(t, store, simulatedRuns(panickingStore{store}, workspace))
		assert.Equal(t, domain.BroadcastFailureReasonExecutionMaxAttempts, store.failure)
	})
	t.Run("a cancelled one goes on", func(t *testing.T) {
		store := newSimulatedBroadcast(domain.BroadcastTestSettings{})
		store.state.Status = domain.BroadcastStatusCancelled
		fail(t, store, simulatedRuns(panickingStore{store}, workspace))
		assert.Equal(t, domain.BroadcastStatusCancelled, store.state.Status)
		store.play(t, simulatedRuns(store, workspace))
		assert.Equal(t, 1, store.finished)
	})
	t.Run("servers that die without a word", func(t *testing.T) {
		store := newSimulatedBroadcast(domain.BroadcastTestSettings{})
		store.attempts = decision.MaxBroadcastRuns
		_, err := simulatedRuns(store, workspace).Run(context.Background(), testWorkspace, func() {})
		require.NoError(t, err)
		assert.Equal(t, domain.BroadcastFailureReasonExecutionMaxAttempts, store.failure)
	})
	t.Run("the audience is gone", func(t *testing.T) {
		store := NewMockBroadcastStore(gomock.NewController(t))
		run := domain.BroadcastRun{BroadcastID: "campaign", Token: "token", Failures: 1}
		store.EXPECT().ClaimBroadcast(gomock.Any(), testWorkspace, gomock.Any(), gomock.Any()).Return(&run, nil)
		store.EXPECT().ClaimBroadcast(gomock.Any(), testWorkspace, gomock.Any(), gomock.Any()).Return(nil, nil)
		store.EXPECT().BroadcastState(gomock.Any(), testWorkspace, run).Return(domain.BroadcastState{Status: domain.BroadcastStatusScheduled, Due: true}, nil)
		store.EXPECT().BroadcastWork(gomock.Any(), testWorkspace, "campaign").Return(domain.BroadcastWork{}, nil)
		store.EXPECT().DepartBroadcast(gomock.Any(), testWorkspace, run, gomock.Any()).Return(&domain.ErrBroadcastAudienceGone{Reason: domain.BroadcastFailureReasonListDeleted})
		store.EXPECT().FailBroadcast(gomock.Any(), testWorkspace, run, domain.BroadcastFailureReasonListDeleted).Return(nil)
		store.EXPECT().EndBroadcastRun(gomock.Any(), testWorkspace, run, time.Duration(0)).Return(nil)
		store.EXPECT().NextBroadcast(gomock.Any(), testWorkspace).Return(time.Duration(0), nil)
		_, err := simulatedRuns(store, workspace).Run(context.Background(), testWorkspace, func() {})
		require.NoError(t, err)
	})
}

// Requirements: SEND-013.
func TestRunThatDidNotFailGivesItsTryBack(t *testing.T) {
	workspace := workspaceWith(emailIntegration("first", domain.EmailProviderKindSMTP))
	for name, tt := range map[string]struct {
		err  error
		stop bool
	}{"the broadcast was taken from it": {err: domain.ErrBroadcastRunLost}, "the workspace is being moved": {err: domain.ErrSendingDraining}, "the server stops": {err: context.Canceled, stop: true}} {
		t.Run(name, func(t *testing.T) {
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			store := NewMockBroadcastStore(gomock.NewController(t))
			run := domain.BroadcastRun{BroadcastID: "campaign", Token: "token", Failures: 8}
			store.EXPECT().ClaimBroadcast(gomock.Any(), testWorkspace, gomock.Any(), gomock.Any()).Return(&run, nil)
			store.EXPECT().ClaimBroadcast(gomock.Any(), testWorkspace, gomock.Any(), gomock.Any()).Return(nil, nil).MaxTimes(1)
			store.EXPECT().NextBroadcast(gomock.Any(), testWorkspace).Return(time.Duration(0), nil).MaxTimes(1)
			store.EXPECT().BroadcastState(gomock.Any(), testWorkspace, run).DoAndReturn(func(context.Context, string, domain.BroadcastRun) (domain.BroadcastState, error) {
				if tt.stop {
					stop()
				}
				return domain.BroadcastState{}, tt.err
			})
			store.EXPECT().ReleaseBroadcast(gomock.Any(), testWorkspace, run, gomock.Any()).DoAndReturn(func(ctx context.Context, _ string, _ domain.BroadcastRun, next time.Duration) error {
				assert.NoError(t, ctx.Err(), "it is recorded while the server stops")
				assert.Positive(t, next)
				return nil
			})
			_, err := simulatedRuns(store, workspace).Run(ctx, testWorkspace, func() {})
			assert.Equal(t, tt.stop, err != nil)
		})
	}
}

// Requirements: SEND-072, SEND-186.
func TestRunLeavesItsTurnAfterAWhile(t *testing.T) {
	store := newSimulatedBroadcast(domain.BroadcastTestSettings{})
	store.state.Status, store.others = domain.BroadcastStatusSending, 5000
	runs := NewBroadcasts(store, fakeWorkspaces{testWorkspace: workspaceWith(emailIntegration("first", domain.EmailProviderKindSMTP))}, testLogger(), BroadcastConfig{Pass: time.Nanosecond})
	moved := 0
	_, err := runs.Run(context.Background(), testWorkspace, func() { moved++ })
	require.NoError(t, err)
	assert.Equal(t, 250, store.open, "one step")
	assert.Equal(t, 2, moved, "once for the emails, once for the broadcast")
	assert.Equal(t, 2*time.Second, store.next)

	runs = simulatedRuns(store, workspaceWith(emailIntegration("first", domain.EmailProviderKindSMTP)))
	store.due = true
	_, err = runs.Run(context.Background(), testWorkspace, func() {})
	require.NoError(t, err)
	assert.Equal(t, 2000, store.open, "then as many as can be ready at once")
}

func TestNextLookIsWhenSomethingHappens(t *testing.T) {
	runs := NewBroadcasts(nil, nil, testLogger(), BroadcastConfig{})
	at := domain.BroadcastState{Status: domain.BroadcastStatusSending, Phase: domain.BroadcastABPhaseWaitingWinner, Test: testWithWinner(), Tested: time.Hour - 3*time.Second}
	assert.Equal(t, 3*time.Second, runs.untilNews(at))
	at.Lasted = decision.BroadcastDuration - time.Second
	assert.Equal(t, time.Second, runs.untilNews(at))
	at.Lasted = decision.BroadcastDuration + time.Second
	assert.Equal(t, time.Millisecond, runs.untilNews(at))
	at.CreationStopped = true
	assert.Zero(t, runs.untilNews(at))
	at.CreationStopped, at.Lasted, at.Test.AutoSendWinner = false, 0, false
	assert.Equal(t, decision.BroadcastDuration, runs.untilNews(at), "a winner chosen by hand has no time")
}

// A server lost during the copy of an audience holds the broadcast until its lease ends.
//
// Requirements: SEND-121.
func TestDepartureLeaseEndsAfterTenMinutes(t *testing.T) {
	config := NewBroadcasts(nil, nil, testLogger(), BroadcastConfig{}).config
	assert.Equal(t, 10*time.Minute, config.DepartureLease)
	assert.Greater(t, config.DepartureLease, config.DepartureTimeout, "a copy under way is never taken over")
}
