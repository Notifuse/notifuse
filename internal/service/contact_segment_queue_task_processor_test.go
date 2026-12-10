package service

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	pkgmocks "github.com/Notifuse/notifuse/pkg/mocks"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewContactSegmentQueueTaskProcessor(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockQueueProcessor := NewContactSegmentQueueProcessor(
		mocks.NewMockContactSegmentQueueRepository(ctrl),
		mocks.NewMockSegmentRepository(ctrl),
		mocks.NewMockContactRepository(ctrl),
		mocks.NewMockWorkspaceRepository(ctrl),
		pkgmocks.NewMockLogger(ctrl),
	)
	mockTaskRepo := mocks.NewMockTaskRepository(ctrl)
	mockLogger := pkgmocks.NewMockLogger(ctrl)

	processor := NewContactSegmentQueueTaskProcessor(
		mockQueueProcessor,
		mockTaskRepo,
		mockLogger,
	)

	assert.NotNil(t, processor)
	assert.NotNil(t, processor.queueProcessor)
	assert.NotNil(t, processor.taskRepo)
	assert.NotNil(t, processor.logger)
}

func TestContactSegmentQueueTaskProcessor_CanProcess(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockQueueProcessor := NewContactSegmentQueueProcessor(
		mocks.NewMockContactSegmentQueueRepository(ctrl),
		mocks.NewMockSegmentRepository(ctrl),
		mocks.NewMockContactRepository(ctrl),
		mocks.NewMockWorkspaceRepository(ctrl),
		pkgmocks.NewMockLogger(ctrl),
	)
	mockTaskRepo := mocks.NewMockTaskRepository(ctrl)
	mockLogger := pkgmocks.NewMockLogger(ctrl)

	processor := NewContactSegmentQueueTaskProcessor(
		mockQueueProcessor,
		mockTaskRepo,
		mockLogger,
	)

	// Test with correct task type
	assert.True(t, processor.CanProcess("process_contact_segment_queue"))

	// Test with incorrect task types
	assert.False(t, processor.CanProcess("send_broadcast"))
	assert.False(t, processor.CanProcess("build_segment"))
	assert.False(t, processor.CanProcess("import_contacts"))
	assert.False(t, processor.CanProcess(""))
}

// queueLoop runs a task processor whose clock moves only when it sleeps, whose batches fail at
// once, and whose queue and background repositories follow scripts; it records what the loop
// did, in order.
type queueLoop struct {
	p      *ContactSegmentQueueTaskProcessor
	start  time.Time
	now    time.Time
	events []string
	// claims are the states NextClaimable returns in turn; once they run out it fails, which
	// ends the pass.
	claims []domain.ContactSegmentQueueClaimState
	// deletions and fanOuts are the background outcomes returned in turn, empty once they run out.
	deletions []bgStep
	fanOuts   []bgStep
}

type bgStep struct {
	outcome domain.CompanyBackgroundOutcome
	company bool
}

var (
	bgDone             = bgStep{domain.CompanyBackgroundDone, true}
	bgEmpty            = bgStep{domain.CompanyBackgroundEmpty, false}
	bgAbandoned        = bgStep{domain.CompanyBackgroundAbandoned, true}
	bgAbandonedNoCo    = bgStep{domain.CompanyBackgroundAbandoned, false}
	bgNotStarted       = bgStep{domain.CompanyBackgroundNotStarted, false}
	bgBlankOutcome     = bgStep{"", true}
	bgUnknownOutcome   = bgStep{"later", true}
	claimEmpty         = domain.ContactSegmentQueueClaimState{Empty: true}
	claimNow           = domain.ContactSegmentQueueClaimState{}
	claimIn3s          = domain.ContactSegmentQueueClaimState{Wait: 3 * time.Second}
	claimIn14s         = domain.ContactSegmentQueueClaimState{Wait: 14 * time.Second}
	claimIn50ms        = domain.ContactSegmentQueueClaimState{Wait: 50 * time.Millisecond}
	errStopTheTestPass = errors.New("stop the pass")
)

func newQueueLoop(t *testing.T) *queueLoop {
	ctrl := gomock.NewController(t)
	l := &queueLoop{start: time.Now()}
	l.now = l.start
	queueRepo := mocks.NewMockContactSegmentQueueRepository(ctrl)
	workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	bgRepo := mocks.NewMockCompanyBackgroundRepository(ctrl)
	log := pkgmocks.NewMockLogger(ctrl)
	log.EXPECT().WithFields(gomock.Any()).Return(log).AnyTimes()
	log.EXPECT().Info(gomock.Any()).AnyTimes()
	log.EXPECT().Error(gomock.Any()).AnyTimes()
	log.EXPECT().Warn(gomock.Any()).AnyTimes()

	workspaceRepo.EXPECT().GetConnection(gomock.Any(), "ws").DoAndReturn(func(context.Context, string) (*sql.DB, error) {
		l.events = append(l.events, "batch")
		return nil, errors.New("no connection")
	}).AnyTimes()
	queueRepo.EXPECT().NextClaimable(gomock.Any(), "ws", DefaultSegmentQueueClaimDelay).DoAndReturn(
		func(context.Context, string, time.Duration) (domain.ContactSegmentQueueClaimState, error) {
			if len(l.claims) == 0 {
				return domain.ContactSegmentQueueClaimState{}, errStopTheTestPass
			}
			state := l.claims[0]
			l.claims = l.claims[1:]
			return state, nil
		}).AnyTimes()
	next := func(steps *[]bgStep) bgStep {
		if len(*steps) == 0 {
			return bgEmpty
		}
		step := (*steps)[0]
		*steps = (*steps)[1:]
		return step
	}
	bgRepo.EXPECT().RunCompanyDeletionAttempt(gomock.Any(), "ws", gomock.Any(), gomock.Any(), gomock.Any()).DoAndReturn(
		func(context.Context, string, *domain.CompanyDeletionCursor, []string, time.Duration) (domain.CompanyDeletionAttempt, error) {
			l.events = append(l.events, "deletion")
			step := next(&l.deletions)
			attempt := domain.CompanyDeletionAttempt{Outcome: step.outcome}
			if step.company {
				attempt.Tried = &domain.CompanyDeletionCursor{ID: "deleted"}
			}
			return attempt, nil
		}).AnyTimes()
	bgRepo.EXPECT().RunCompanyFanOutAttempt(gomock.Any(), "ws", gomock.Any(), gomock.Any(), gomock.Any()).DoAndReturn(
		func(context.Context, string, *string, []string, time.Duration) (domain.CompanyFanOutAttempt, error) {
			l.events = append(l.events, "fan-out")
			step := next(&l.fanOuts)
			attempt := domain.CompanyFanOutAttempt{Outcome: step.outcome}
			if step.company {
				id := "changed"
				attempt.Tried = &id
			}
			return attempt, nil
		}).AnyTimes()

	queueProcessor := NewContactSegmentQueueProcessor(queueRepo, mocks.NewMockSegmentRepository(ctrl), mocks.NewMockContactRepository(ctrl), workspaceRepo, log)
	worker := NewCompanyBackgroundWorker(bgRepo, log, 0)
	l.p = NewContactSegmentQueueTaskProcessor(queueProcessor, mocks.NewMockTaskRepository(ctrl), log,
		WithCompanyBackgroundWorker(worker),
		WithClock(func() time.Time { return l.now }))
	l.p.sleep = func(d time.Duration) {
		l.events = append(l.events, "sleep "+d.String())
		l.now = l.now.Add(d)
	}
	return l
}

func (l *queueLoop) run(t *testing.T, passLength time.Duration) {
	t.Helper()
	task := &domain.Task{ID: "t", WorkspaceID: "ws", Progress: 30}
	done, err := l.p.Process(context.Background(), task, l.start.Add(passLength))
	require.NoError(t, err)
	assert.False(t, done, "the task is permanent")
	assert.Equal(t, float64(0), task.Progress)
}

func TestNewContactSegmentQueueTaskProcessorDefaults(t *testing.T) {
	ctrl := gomock.NewController(t)
	p := NewContactSegmentQueueTaskProcessor(nil, mocks.NewMockTaskRepository(ctrl), pkgmocks.NewMockLogger(ctrl))
	assert.Equal(t, companyBackgroundAttemptsPerPass, p.attemptsPerPass)
	assert.WithinDuration(t, time.Now(), p.now(), time.Second)
	assert.Nil(t, p.background)
}

// What the loop does after its first batch, from what the queue holds, where the background
// work stands and what its attempt returns. The first background attempt runs before the first
// batch. An attempt runs when the background has work, has not failed to start in the pass,
// and either nothing is claimable or fewer than K attempts were counted. After an attempt, or
// when a request is claimable, the loop pauses 100ms; otherwise it sleeps until the oldest
// request becomes claimable, at least 100ms and at most 10s.
func TestContactSegmentQueueTaskProcessorRound(t *testing.T) {
	type claimCase struct {
		name  string
		state domain.ContactSegmentQueueClaimState
		idle  string
	}
	claims := []claimCase{
		{"queue empty", claimEmpty, "sleep 10s"},
		{"claimable now", claimNow, "sleep 100ms"},
		{"claimable in 3s", claimIn3s, "sleep 3s"},
		{"claimable in 14s", claimIn14s, "sleep 10s"},
		{"claimable in 50ms", claimIn50ms, "sleep 100ms"},
	}
	type outcomeCase struct {
		name string
		step bgStep
		// after is what follows the fan-out attempt, idle standing for the claim case's sleep.
		after []string
	}
	outcomes := []outcomeCase{
		{"done", bgDone, []string{"sleep 100ms"}},
		{"abandoned with a company", bgAbandoned, []string{"sleep 100ms"}},
		{"abandoned before taking a company", bgAbandonedNoCo, []string{"sleep 100ms"}},
		{"blank outcome", bgBlankOutcome, []string{"sleep 100ms"}},
		{"unknown outcome", bgUnknownOutcome, []string{"sleep 100ms"}},
		// The fan-out is empty, so the same attempt tries the deletions, which are empty too.
		{"empty", bgEmpty, []string{"deletion", "idle"}},
		{"not started", bgNotStarted, []string{"idle"}},
	}
	expand := func(events []string, idle string) []string {
		out := make([]string, len(events))
		for i, e := range events {
			if e == "idle" {
				e = idle
			}
			out[i] = e
		}
		return out
	}

	for _, claim := range claims {
		// The background has work: the first attempt deleted, the turn is the fan-out's.
		for _, outcome := range outcomes {
			t.Run("pending/"+claim.name+"/"+outcome.name, func(t *testing.T) {
				l := newQueueLoop(t)
				l.claims = []domain.ContactSegmentQueueClaimState{claim.state}
				l.deletions = []bgStep{bgDone}
				l.fanOuts = []bgStep{outcome.step}
				l.run(t, 50*time.Second)
				want := append([]string{"deletion", "batch", "fan-out"}, expand(outcome.after, claim.idle)...)
				assert.Equal(t, append(want, "batch"), l.events)
			})
		}
		t.Run("empty/"+claim.name, func(t *testing.T) {
			l := newQueueLoop(t)
			l.claims = []domain.ContactSegmentQueueClaimState{claim.state}
			l.run(t, 50*time.Second)
			assert.Equal(t, []string{"deletion", "fan-out", "batch", claim.idle, "batch"}, l.events)
		})
		t.Run("not started/"+claim.name, func(t *testing.T) {
			l := newQueueLoop(t)
			l.claims = []domain.ContactSegmentQueueClaimState{claim.state}
			l.deletions = []bgStep{bgNotStarted}
			l.run(t, 50*time.Second)
			assert.Equal(t, []string{"deletion", "batch", claim.idle, "batch"}, l.events)
		})
		t.Run("K reached/"+claim.name, func(t *testing.T) {
			l := newQueueLoop(t)
			l.p.attemptsPerPass = 1
			l.claims = []domain.ContactSegmentQueueClaimState{claim.state}
			l.deletions = []bgStep{bgDone}
			l.fanOuts = []bgStep{bgDone}
			l.run(t, 50*time.Second)
			want := []string{"deletion", "batch", "sleep 100ms", "batch"}
			if !claim.state.Claimable() {
				// K bounds only the attempts made while a request waits.
				want = []string{"deletion", "batch", "fan-out", "sleep 100ms", "batch"}
			}
			assert.Equal(t, want, l.events)
		})
	}
}

// K counts the attempts made while a request is claimable, the first attempt of the pass
// included, and an abandon before taking a company counts like any attempt. An empty attempt
// does not count.
func TestContactSegmentQueueTaskProcessorCountsAttemptsWhileRequestsWait(t *testing.T) {
	for _, tc := range []struct {
		name   string
		claim  domain.ContactSegmentQueueClaimState
		fanOut bgStep
		want   []string
	}{
		{"attempt while claimable counts", claimNow, bgDone,
			[]string{"deletion", "batch", "fan-out", "sleep 100ms", "batch", "sleep 100ms", "batch"}},
		{"abandon before a company while claimable counts", claimNow, bgAbandonedNoCo,
			[]string{"deletion", "batch", "fan-out", "sleep 100ms", "batch", "sleep 100ms", "batch"}},
		{"attempt while nothing is claimable does not count", claimIn3s, bgDone,
			[]string{"deletion", "batch", "fan-out", "sleep 100ms", "batch", "deletion", "sleep 100ms", "batch"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := newQueueLoop(t)
			l.p.attemptsPerPass = 2
			l.claims = []domain.ContactSegmentQueueClaimState{tc.claim, claimNow}
			l.deletions = []bgStep{bgDone, bgDone}
			l.fanOuts = []bgStep{tc.fanOut}
			l.run(t, 50*time.Second)
			assert.Equal(t, tc.want, l.events)
		})
	}

	t.Run("empty attempt does not count", func(t *testing.T) {
		l := newQueueLoop(t)
		l.p.attemptsPerPass = 1
		// The first attempt finds nothing; after the sleep the categories may have work again,
		// and an attempt runs although a request is claimable.
		l.claims = []domain.ContactSegmentQueueClaimState{claimEmpty, claimNow}
		l.deletions = []bgStep{bgEmpty, bgDone}
		l.run(t, 50*time.Second)
		assert.Equal(t, []string{"deletion", "fan-out", "batch", "sleep 10s", "batch", "deletion", "sleep 100ms", "batch"}, l.events)
	})
}

// After a sleep the empty categories are tried again; a category stopped by an abandon before
// it took a company, and a background that could not start, stay as they are for the pass.
func TestContactSegmentQueueTaskProcessorAfterSleep(t *testing.T) {
	t.Run("empty categories are tried again", func(t *testing.T) {
		l := newQueueLoop(t)
		l.claims = []domain.ContactSegmentQueueClaimState{claimEmpty, claimEmpty}
		l.run(t, 50*time.Second)
		assert.Equal(t, []string{"deletion", "fan-out", "batch", "sleep 10s", "batch", "deletion", "fan-out", "sleep 10s", "batch"}, l.events)
	})
	t.Run("a stopped category stays stopped", func(t *testing.T) {
		l := newQueueLoop(t)
		l.claims = []domain.ContactSegmentQueueClaimState{claimEmpty, claimEmpty}
		l.deletions = []bgStep{bgAbandonedNoCo}
		l.run(t, 50*time.Second)
		assert.Equal(t, []string{"deletion", "batch", "fan-out", "sleep 10s", "batch", "fan-out", "sleep 10s", "batch"}, l.events)
	})
	t.Run("a background that could not start stays off", func(t *testing.T) {
		l := newQueueLoop(t)
		l.claims = []domain.ContactSegmentQueueClaimState{claimIn3s, claimIn3s}
		l.deletions = []bgStep{bgNotStarted}
		l.run(t, 50*time.Second)
		assert.Equal(t, []string{"deletion", "batch", "sleep 3s", "batch", "sleep 3s", "batch"}, l.events)
	})
}

// The pass ends instead of sleeping when the sleep and the 5s margin do not fit before its end,
// and it starts no batch within 6s of its end.
func TestContactSegmentQueueTaskProcessorEndsWhenTimeRunsOut(t *testing.T) {
	t.Run("no time for the sleep", func(t *testing.T) {
		l := newQueueLoop(t)
		l.claims = []domain.ContactSegmentQueueClaimState{claimIn14s}
		l.run(t, 14*time.Second)
		assert.Equal(t, []string{"deletion", "fan-out", "batch"}, l.events)
	})
	t.Run("a shorter sleep still fits", func(t *testing.T) {
		l := newQueueLoop(t)
		l.claims = []domain.ContactSegmentQueueClaimState{claimIn3s}
		l.run(t, 14*time.Second)
		assert.Equal(t, []string{"deletion", "fan-out", "batch", "sleep 3s", "batch"}, l.events)
	})
	t.Run("no batch within 6s of the end", func(t *testing.T) {
		l := newQueueLoop(t)
		l.claims = []domain.ContactSegmentQueueClaimState{claimIn3s, claimIn3s}
		l.run(t, 11*time.Second)
		// 3s + 3s of sleep leave 5s, so a third batch would start within 6s of the end.
		assert.Equal(t, []string{"deletion", "fan-out", "batch", "sleep 3s", "batch", "deletion", "fan-out", "sleep 3s"}, l.events)
	})
}

// Without the background worker the loop only reads the queue.
func TestContactSegmentQueueTaskProcessorWithoutBackground(t *testing.T) {
	l := newQueueLoop(t)
	l.p.background = nil
	l.claims = []domain.ContactSegmentQueueClaimState{claimNow, claimIn3s, claimEmpty}
	l.run(t, 50*time.Second)
	assert.Equal(t, []string{"batch", "sleep 100ms", "batch", "sleep 3s", "batch", "sleep 10s", "batch"}, l.events)
}
