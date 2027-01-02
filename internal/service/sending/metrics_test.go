package sending

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opencensus.io/metric/metricproducer"
	ocview "go.opencensus.io/stats/view"

	"github.com/Notifuse/notifuse/internal/domain"
)

// shown returns the gauges, each under its name followed by its labels.
func shown(m *Metrics) map[string]float64 {
	values := map[string]float64{}
	for _, metric := range m.Read() {
		for _, series := range metric.TimeSeries {
			name := []string{strings.TrimPrefix(metric.Descriptor.Name, "sending/")}
			for _, label := range series.LabelValues {
				name = append(name, label.Value)
			}
			values[strings.Join(name, " ")] = series.Points[0].Value.(float64)
		}
	}
	return values
}

// counted returns the rows of a counter, each under the values of its labels, sorted by the name of the label.
func counted(t *testing.T, name string) map[string]float64 {
	t.Helper()
	rows, err := ocview.RetrieveData(name)
	require.NoError(t, err)
	values := map[string]float64{}
	for _, row := range rows {
		var labels []string
		for _, label := range row.Tags {
			labels = append(labels, label.Key.Name()+"="+label.Value)
		}
		values[strings.Join(labels, " ")] = row.Data.(*ocview.SumData).Value
	}
	return values
}

// startCounting registers the counters, from zero.
func startCounting(t *testing.T) {
	t.Helper()
	ocview.Unregister(sendingCounters...)
	require.NoError(t, ocview.Register(sendingCounters...))
	t.Cleanup(func() { ocview.Unregister(sendingCounters...) })
}

type metricsBench struct {
	*Metrics
	store      *MockGaugeStore
	list       *MockWorkspaceList
	workspaces *MockWorkspaces
}

func newMetricsBench(t *testing.T) metricsBench {
	ctrl := gomock.NewController(t)
	b := metricsBench{store: NewMockGaugeStore(ctrl), list: NewMockWorkspaceList(ctrl), workspaces: NewMockWorkspaces(ctrl)}
	b.Metrics = NewMetrics(b.store, b.list, b.workspaces, testLogger(), MetricsConfig{})
	return b
}

func (b metricsBench) lists(workspaces ...domain.SendWorkspaceActivity) {
	b.list.EXPECT().SendActivity(gomock.Any()).Return(workspaces, nil)
}

var busy, idle = domain.SendWorkspaceActivity{WorkspaceID: testWorkspace, Busy: true}, domain.SendWorkspaceActivity{WorkspaceID: testWorkspace}

func waitingGauges() domain.SendGauges {
	return domain.SendGauges{
		Requests:  map[domain.SendRole]map[domain.SendRequestStatus]int64{domain.SendRoleMarketing: {domain.SendRequestStatusPaused: 3}},
		OldestDue: map[domain.SendRole]time.Duration{domain.SendRoleMarketing: 90 * time.Second}, Effects: 2, OldestEffect: time.Minute,
	}
}

// Requirements: SEND-182.
func TestGaugesOfAWorkspace(t *testing.T) {
	b := newMetricsBench(t)
	capped, free := emailIntegration("capped", domain.EmailProviderKindSES), emailIntegration("free", domain.EmailProviderKindSMTP)
	capped.Sending = &domain.IntegrationSending{Cap24h: 200, CapMonth: 1000}
	other := domain.Integration{ID: "crm", Type: domain.IntegrationTypeSupabase}
	b.lists(busy)
	b.store.EXPECT().SendGauges(gomock.Any(), testWorkspace).Return(waitingGauges(), nil)
	b.workspaces.EXPECT().GetByID(gomock.Any(), testWorkspace).Return(workspaceWith(capped, other, free), nil)
	b.store.EXPECT().IntegrationStates(gomock.Any(), testWorkspace, []string{"capped", "free"}).Return(map[string]domain.IntegrationState{
		"capped": {Breaker: domain.CircuitBreakerStateProbing},
	}, nil)
	b.store.EXPECT().IntegrationUsage(gomock.Any(), testWorkspace, []string{"capped", "free"}, gomock.Any()).Return(map[string]domain.IntegrationUsage{
		"capped": {Sent24h: 50, SentMonth: 900}, "free": {Sent24h: 7, SentMonth: 7},
	}, nil)
	require.True(t, b.refresh(context.Background(), false))

	values := shown(b.Metrics)
	assert.InDelta(t, 0, values["last_read_seconds ws1"], 5)
	delete(values, "last_read_seconds ws1")
	assert.Equal(t, map[string]float64{
		"requests ws1 marketing queued": 0, "requests ws1 marketing claimed": 0, "requests ws1 marketing retry": 0, "requests ws1 marketing paused": 3,
		"requests ws1 transactional queued": 0, "requests ws1 transactional claimed": 0, "requests ws1 transactional retry": 0, "requests ws1 transactional paused": 0,
		"oldest_due_seconds ws1 marketing": 90, "oldest_due_seconds ws1 transactional": 0,
		"effects_waiting ws1": 2, "oldest_effect_seconds ws1": 60,
		"breaker_open ws1 capped ses": 1, "breaker_open ws1 free smtp": 0,
		"cap_24h_used_ratio ws1 capped ses": 0.25, "cap_month_used_ratio ws1 capped ses": 0.9,
	}, values)
}

// Requirements: SEND-182.
func TestBreakerGaugeOverEveryState(t *testing.T) {
	for state, open := range map[domain.CircuitBreakerState]float64{
		"": 0, domain.CircuitBreakerStateClosed: 0, domain.CircuitBreakerStateOpen: 1, domain.CircuitBreakerStateProbing: 1, "unknown": 0,
	} {
		b := newMetricsBench(t)
		b.lists(busy)
		b.store.EXPECT().SendGauges(gomock.Any(), testWorkspace).Return(domain.SendGauges{}, nil)
		b.workspaces.EXPECT().GetByID(gomock.Any(), testWorkspace).Return(workspaceWith(emailIntegration("first", domain.EmailProviderKindSMTP)), nil)
		b.store.EXPECT().IntegrationStates(gomock.Any(), gomock.Any(), gomock.Any()).Return(map[string]domain.IntegrationState{"first": {Breaker: state}}, nil)
		b.store.EXPECT().IntegrationUsage(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return(nil, nil)
		b.refresh(context.Background(), false)
		assert.Equal(t, open, shown(b.Metrics)["breaker_open ws1 first smtp"], "%q", state)
	}
}

// A failed reading withdraws the gauges, whatever failed, and the next one that works puts them back.
func TestFailedReadingWithdrawsTheGauges(t *testing.T) {
	failure := errors.New("the database is away")
	const gauge, age = "effects_waiting ws1", "last_read_seconds ws1"
	for name, fail := range map[string]func(b metricsBench){
		"the list": func(b metricsBench) { b.list.EXPECT().SendActivity(gomock.Any()).Return(nil, failure) },
		"what waits": func(b metricsBench) {
			b.lists(busy)
			b.store.EXPECT().SendGauges(gomock.Any(), gomock.Any()).Return(domain.SendGauges{}, failure)
		},
		"the workspace": func(b metricsBench) {
			b.lists(busy)
			b.store.EXPECT().SendGauges(gomock.Any(), gomock.Any()).Return(waitingGauges(), nil)
			b.workspaces.EXPECT().GetByID(gomock.Any(), gomock.Any()).Return(nil, failure)
		},
		"the integrations": func(b metricsBench) {
			b.lists(busy)
			b.store.EXPECT().SendGauges(gomock.Any(), gomock.Any()).Return(waitingGauges(), nil)
			b.workspaces.EXPECT().GetByID(gomock.Any(), gomock.Any()).Return(workspaceWith(emailIntegration("first", domain.EmailProviderKindSMTP)), nil)
			b.store.EXPECT().IntegrationStates(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil, failure)
		},
		"what they sent": func(b metricsBench) {
			b.lists(busy)
			b.store.EXPECT().SendGauges(gomock.Any(), gomock.Any()).Return(waitingGauges(), nil)
			b.workspaces.EXPECT().GetByID(gomock.Any(), gomock.Any()).Return(workspaceWith(emailIntegration("first", domain.EmailProviderKindSMTP)), nil)
			b.store.EXPECT().IntegrationStates(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil, nil)
			b.store.EXPECT().IntegrationUsage(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return(nil, failure)
		},
	} {
		t.Run(name, func(t *testing.T) {
			b := newMetricsBench(t)
			works := func(activity domain.SendWorkspaceActivity) {
				b.lists(activity)
				b.store.EXPECT().SendGauges(gomock.Any(), testWorkspace).Return(waitingGauges(), nil)
				b.workspaces.EXPECT().GetByID(gomock.Any(), testWorkspace).Return(workspaceWith(), nil)
				b.refresh(context.Background(), false)
				assert.Contains(t, shown(b.Metrics), gauge)
			}
			works(busy)
			b.readings[testWorkspace].at = time.Now().Add(-time.Hour)
			fail(b)
			b.refresh(context.Background(), false)
			values := shown(b.Metrics)
			assert.InDelta(t, 3600, values[age], 5, "the age goes on")
			delete(values, age)
			assert.Empty(t, values, "nothing old, and no zero")
			works(idle) // it is read again without having work due
			assert.InDelta(t, 0, shown(b.Metrics)[age], 5)
		})
	}
}

// The workspaces that have work are read each time, with those that had something left, and all of them
// when asked. One that is deleted leaves the metrics.
func TestWhichWorkspacesAreRead(t *testing.T) {
	b := newMetricsBench(t)
	b.workspaces.EXPECT().GetByID(gomock.Any(), gomock.Any()).Return(workspaceWith(), nil).AnyTimes()
	var read []string
	left := map[string]domain.SendGauges{"paused": waitingGauges(), "effects": {Effects: 1}}
	b.config.AtOnce = 1
	b.store.EXPECT().SendGauges(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, id string) (domain.SendGauges, error) {
		read = append(read, id)
		return left[id], nil
	}).AnyTimes()
	refresh := func(all bool, workspaces ...domain.SendWorkspaceActivity) []string {
		read = nil
		b.lists(workspaces...)
		require.True(t, b.refresh(context.Background(), all))
		slices.Sort(read)
		return read
	}
	everyone := []domain.SendWorkspaceActivity{{WorkspaceID: "busy", Busy: true}, {WorkspaceID: "effects"}, {WorkspaceID: "idle"}, {WorkspaceID: "paused"}}
	assert.Equal(t, []string{"busy", "effects", "idle", "paused"}, refresh(false, everyone...), "none was ever read")
	assert.Equal(t, []string{"busy", "effects", "paused"}, refresh(false, everyone...))
	assert.Equal(t, []string{"busy", "effects", "idle", "paused"}, refresh(true, everyone...))
	delete(left, "paused")
	refresh(false, everyone...)
	assert.Zero(t, shown(b.Metrics)["requests paused marketing paused"], "the reading said so")
	assert.Equal(t, []string{"busy", "effects"}, refresh(false, everyone...))
	refresh(false, everyone[1:]...)
	assert.NotContains(t, shown(b.Metrics), "effects_waiting busy")
	assert.NotContains(t, shown(b.Metrics), "last_read_seconds busy")
}

// Requirements: SEND-182.
func TestMetricsArePublishedUntilTheStop(t *testing.T) {
	b := newMetricsBench(t)
	b.config.Interval = 5 * time.Millisecond
	b.config.AllInterval = 20 * time.Millisecond
	reads := make(chan struct{}, 100)
	b.list.EXPECT().SendActivity(gomock.Any()).Return([]domain.SendWorkspaceActivity{idle}, nil).AnyTimes()
	b.workspaces.EXPECT().GetByID(gomock.Any(), gomock.Any()).Return(workspaceWith(), nil).AnyTimes()
	b.store.EXPECT().SendGauges(gomock.Any(), gomock.Any()).DoAndReturn(func(context.Context, string) (domain.SendGauges, error) {
		select {
		case reads <- struct{}{}:
		default:
		}
		return domain.SendGauges{}, nil
	}).AnyTimes()
	require.NoError(t, b.Start(context.Background()))
	t.Cleanup(func() { ocview.Unregister(sendingCounters...) })
	for range 3 {
		select {
		case <-reads:
		case <-time.After(5 * time.Second):
			t.Fatal("a workspace without work is no longer read")
		}
	}
	assert.Contains(t, metricproducer.GlobalManager().GetAll(), metricproducer.Producer(b.Metrics))
	b.Stop()
	assert.NotContains(t, metricproducer.GlobalManager().GetAll(), metricproducer.Producer(b.Metrics))
	for len(reads) > 0 {
		<-reads
	}
	time.Sleep(30 * time.Millisecond)
	assert.Empty(t, reads, "nothing is read after the stop")
	newMetricsBench(t).Stop() // one that never started
}

func TestStopEndsAReadingUnderWay(t *testing.T) {
	b := newMetricsBench(t)
	reading := make(chan struct{})
	b.lists(busy)
	b.store.EXPECT().SendGauges(gomock.Any(), gomock.Any()).DoAndReturn(func(ctx context.Context, _ string) (domain.SendGauges, error) {
		close(reading)
		<-ctx.Done()
		return domain.SendGauges{}, ctx.Err()
	})
	require.NoError(t, b.Start(context.Background()))
	t.Cleanup(func() { ocview.Unregister(sendingCounters...) })
	<-reading
	start := time.Now()
	b.Stop()
	assert.Less(t, time.Since(start), time.Second)
}

func TestAttemptOutcomes(t *testing.T) {
	for want, conclusion := range map[string]domain.SendConclusion{
		"sent": {Status: domain.MessageStatusSent}, "failed": {Status: domain.MessageStatusFailed}, "expired": {Status: domain.MessageStatusExpired},
		"skipped": {Status: domain.MessageStatusSkipped}, "deferred": {FreeAttempt: true}, "retried": {RetryIn: time.Minute},
	} {
		assert.Equal(t, want, attemptOutcome(conclusion))
	}
}

// Each label is a series that the monitoring keeps: none may name a person, an email or a broadcast.
//
// Requirements: SEND-182.
func TestMetricsNameNobody(t *testing.T) {
	allowed := []string{"workspace", "role", "status", "integration", "provider", "outcome", "reason", "table"}
	for _, metric := range newMetricsBench(t).Read() {
		for _, label := range metric.Descriptor.LabelKeys {
			assert.Contains(t, allowed, label.Key, metric.Descriptor.Name)
		}
	}
	for _, counter := range sendingCounters {
		for _, label := range counter.TagKeys {
			assert.Contains(t, allowed, label.Name(), counter.Measure.Name())
		}
	}
}

func TestSweepCountsWhatItEnds(t *testing.T) {
	startCounting(t)
	store := NewMockSweepStore(gomock.NewController(t))
	store.EXPECT().SweepCandidates(gomock.Any(), testWorkspace, gomock.Any()).Return([]string{"expired", "waits", "fails", "gone"}, nil)
	now := time.Now()
	store.EXPECT().SweepRequest(gomock.Any(), testWorkspace, gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, _, id string, decide func(domain.SendSweepState) domain.SendSweepVerdict) error {
			state := domain.SendSweepState{Now: now, Role: domain.SendRoleMarketing, MessageStatus: domain.MessageStatusPending, Status: domain.SendRequestStatusQueued, ExpiresAt: now}
			switch id {
			case "waits":
				state.ExpiresAt = now.Add(time.Hour)
			case "gone":
				return nil // concluded meanwhile: nothing is decided
			}
			decide(state)
			if id == "fails" {
				return errors.New("the write failed")
			}
			return nil
		}).Times(4)
	_, err := NewSweep(store).Run(context.Background(), testWorkspace)
	require.Error(t, err)
	assert.Equal(t, map[string]float64{"outcome=expired role=marketing workspace=ws1": 1}, counted(t, "sending/attempts"))
}

func TestPurgeCountsTheRows(t *testing.T) {
	startCounting(t)
	store := NewMockMaintenanceStore(gomock.NewController(t))
	store.EXPECT().Purge(gomock.Any(), testWorkspace, gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, _ string, purge domain.SendPurge, _ int) (int64, bool, error) {
		if purge == domain.SendPurgeEffects {
			return 12, false, nil
		}
		return 0, false, nil
	}).AnyTimes()
	NewMaintenance(store, testLogger(), MaintenanceConfig{}).Run(context.Background(), testWorkspace)
	assert.Equal(t, map[string]float64{"table=outbox workspace=ws1": 12}, counted(t, "sending/rows_purged"))
}
