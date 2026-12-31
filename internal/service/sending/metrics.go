package sending

import (
	"context"
	"sync"
	"time"

	"go.opencensus.io/metric/metricdata"
	"go.opencensus.io/metric/metricproducer"
	"go.opencensus.io/stats"
	ocview "go.opencensus.io/stats/view"
	"go.opencensus.io/tag"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/pkg/logger"
)

// The labels of the metrics. None may name a broadcast, an email, a contact or an address: each value is a
// series that the monitoring keeps, and an address would leave the database with it.
var (
	workspaceTag = tag.MustNewKey("workspace")
	roleTag      = tag.MustNewKey("role")
	providerTag  = tag.MustNewKey("provider")
	outcomeTag   = tag.MustNewKey("outcome")
	reasonTag    = tag.MustNewKey("reason")
	tableTag     = tag.MustNewKey("table")
)

const (
	statusLabel      = "status"
	integrationLabel = "integration"
)

var (
	attemptsEnded    = stats.Int64("sending/attempts", "Attempts to send an email, by outcome", stats.UnitDimensionless)
	effectsAbandoned = stats.Int64("sending/effects_abandoned", "Side effects of emails that were given up", stats.UnitDimensionless)
	eventsDiscarded  = stats.Int64("sending/events_discarded", "Provider events that could not be written", stats.UnitDimensionless)
	rowsPurged       = stats.Int64("sending/rows_purged", "Rows deleted because nothing needs them any more", stats.UnitDimensionless)
)

// sendingCounters are the counters. They cost nothing until they are registered.
var sendingCounters = []*ocview.View{
	{Measure: attemptsEnded, Aggregation: ocview.Sum(), TagKeys: []tag.Key{workspaceTag, roleTag, providerTag, outcomeTag}},
	{Measure: effectsAbandoned, Aggregation: ocview.Sum(), TagKeys: []tag.Key{workspaceTag, reasonTag}},
	{Measure: eventsDiscarded, Aggregation: ocview.Sum(), TagKeys: []tag.Key{workspaceTag, reasonTag}},
	{Measure: rowsPurged, Aggregation: ocview.Sum(), TagKeys: []tag.Key{workspaceTag, tableTag}},
}

// count adds to a counter. A label that cannot be one loses the count: a metric never fails a send.
func count(measure *stats.Int64Measure, value int64, labels ...tag.Mutator) {
	_ = stats.RecordWithTags(context.Background(), labels, measure.M(value))
}

// countAttempt counts what an attempt, or a sweep, decided about an email. The retry of one whose contact was
// deleted meanwhile is counted, although nothing is tried again.
func countAttempt(workspaceID string, role domain.SendRole, provider domain.EmailProviderKind, conclusion domain.SendConclusion) {
	count(attemptsEnded, 1, tag.Upsert(workspaceTag, workspaceID), tag.Upsert(roleTag, string(role)),
		tag.Upsert(providerTag, string(provider)), tag.Upsert(outcomeTag, attemptOutcome(conclusion)))
}

// attemptOutcome names what became of an email: its status, or how it waits for another attempt.
func attemptOutcome(conclusion domain.SendConclusion) string {
	switch {
	case conclusion.Status != "":
		return string(conclusion.Status)
	case conclusion.FreeAttempt:
		return "deferred"
	}
	return "retried"
}

// MetricsConfig sets when a Metrics reads the databases. A zero field takes its default.
type MetricsConfig struct {
	// Interval is how often the workspaces that have work are read, and AllInterval how often all are: one
	// whose emails are all paused has no work due.
	Interval, AllInterval time.Duration
	// Timeout bounds the reading of one workspace, and AtOnce is how many are read at once.
	Timeout time.Duration
	AtOnce  int
}

func (c MetricsConfig) withDefaults() MetricsConfig {
	if c.Interval == 0 {
		c.Interval = 30 * time.Second
	}
	if c.AllInterval == 0 {
		c.AllInterval = 5 * time.Minute
	}
	if c.Timeout == 0 {
		c.Timeout = 10 * time.Second
	}
	if c.AtOnce == 0 {
		c.AtOnce = 8
	}
	return c
}

// Metrics publishes the metrics of the engine. Each server publishes the same gauges, which it reads by
// itself, whatever runs the tasks.
type Metrics struct {
	store      GaugeStore
	list       WorkspaceList
	workspaces Workspaces
	logger     logger.Logger
	config     MetricsConfig

	mu       sync.Mutex
	readings map[string]*reading
	cancel   context.CancelFunc
	done     chan struct{}
}

// reading is what is known of a workspace.
type reading struct {
	// at is when it was last read, or first seen when it never was.
	at time.Time
	// gauges are nil when the last reading failed: an old value would pass for the present one.
	gauges       *domain.SendGauges
	integrations []integrationReading
}

// integrationReading is the state of an integration. A share is negative when there is no such cap.
type integrationReading struct {
	id, provider         string
	breakerOpen          bool
	dayShare, monthShare float64
}

// waiting tells that the workspace had something left to do.
func (r *reading) waiting() bool {
	return r.gauges == nil || r.gauges.Effects > 0 || len(r.gauges.Requests) > 0
}

// NewMetrics returns a Metrics.
func NewMetrics(store GaugeStore, list WorkspaceList, workspaces Workspaces, logger logger.Logger, config MetricsConfig) *Metrics {
	return &Metrics{store: store, list: list, workspaces: workspaces, logger: logger, config: config.withDefaults(), readings: map[string]*reading{}}
}

var _ metricproducer.Producer = (*Metrics)(nil)

// Start publishes the metrics until Stop. It is called once.
func (m *Metrics) Start(ctx context.Context) error {
	if err := ocview.Register(sendingCounters...); err != nil {
		return err
	}
	metricproducer.GlobalManager().AddProducer(m)
	ctx, m.cancel = context.WithCancel(ctx)
	m.done = make(chan struct{})
	go func() {
		defer close(m.done)
		ticker := time.NewTicker(m.config.Interval)
		defer ticker.Stop()
		var allAt time.Time
		for {
			all := time.Since(allAt) >= m.config.AllInterval
			if m.refresh(ctx, all) && all {
				allAt = time.Now()
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return nil
}

// Stop withdraws the gauges. The counters stay: the server that a change of settings starts goes on with them.
func (m *Metrics) Stop() {
	if m.cancel == nil {
		return
	}
	metricproducer.GlobalManager().DeleteProducer(m)
	m.cancel()
	<-m.done
}

// refresh reads the workspaces that have work, those that had some, and all of them when asked. It reports
// whether it could list them.
func (m *Metrics) refresh(ctx context.Context, all bool) bool {
	listCtx, cancel := context.WithTimeout(ctx, m.config.Timeout)
	workspaces, err := m.list.SendActivity(listCtx)
	cancel()
	if ctx.Err() != nil {
		return false
	}
	m.mu.Lock()
	if err != nil {
		for _, known := range m.readings {
			known.gauges, known.integrations = nil, nil
		}
		m.mu.Unlock()
		m.logger.WithField("error", err.Error()).Error("Failed to list the workspaces for the sending metrics")
		return false
	}
	kept := make(map[string]*reading, len(workspaces))
	var toRead []string
	for _, workspace := range workspaces {
		known := m.readings[workspace.WorkspaceID]
		if known == nil {
			known = &reading{at: time.Now()}
		}
		kept[workspace.WorkspaceID] = known
		if all || workspace.Busy || known.waiting() {
			toRead = append(toRead, workspace.WorkspaceID)
		}
	}
	m.readings = kept
	m.mu.Unlock()

	places := make(chan struct{}, m.config.AtOnce)
	var running sync.WaitGroup
	for _, workspaceID := range toRead {
		places <- struct{}{}
		running.Add(1)
		go func() {
			defer func() { <-places; running.Done() }()
			m.read(ctx, workspaceID)
		}()
	}
	running.Wait()
	return true
}

// read reads one workspace.
func (m *Metrics) read(ctx context.Context, workspaceID string) {
	readCtx, cancel := context.WithTimeout(ctx, m.config.Timeout)
	defer cancel()
	gauges, integrations, err := m.look(readCtx, workspaceID)
	if ctx.Err() != nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	known := m.readings[workspaceID]
	if err != nil {
		known.gauges, known.integrations = nil, nil
		m.logger.WithFields(map[string]interface{}{"workspace_id": workspaceID, "error": err.Error()}).Warn("Failed to read the sending metrics of a workspace")
		return
	}
	known.at, known.gauges, known.integrations = time.Now(), &gauges, integrations
}

func (m *Metrics) look(ctx context.Context, workspaceID string) (domain.SendGauges, []integrationReading, error) {
	gauges, err := m.store.SendGauges(ctx, workspaceID)
	if err != nil {
		return gauges, nil, err
	}
	workspace, err := m.workspaces.GetByID(ctx, workspaceID)
	if err != nil {
		return gauges, nil, err
	}
	var emails []*domain.Integration
	for i := range workspace.Integrations {
		if workspace.Integrations[i].Type == domain.IntegrationTypeEmail {
			emails = append(emails, &workspace.Integrations[i])
		}
	}
	if len(emails) == 0 {
		return gauges, nil, nil
	}
	states, err := m.store.IntegrationStates(ctx, workspaceID, integrationIDs(emails))
	if err != nil {
		return gauges, nil, err
	}
	usage, err := m.store.IntegrationUsage(ctx, workspaceID, integrationIDs(emails), monthStart(workspace))
	if err != nil {
		return gauges, nil, err
	}
	integrations := make([]integrationReading, len(emails))
	for i, integration := range emails {
		settings, breaker, sent := integration.SendingSettings(), states[integration.ID].Breaker, usage[integration.ID]
		integrations[i] = integrationReading{
			id: integration.ID, provider: string(integration.EmailProvider.Kind),
			breakerOpen: breaker == domain.CircuitBreakerStateOpen || breaker == domain.CircuitBreakerStateProbing,
			dayShare:    capShare(sent.Sent24h, settings.Cap24h), monthShare: capShare(sent.SentMonth, settings.CapMonth),
		}
	}
	return gauges, integrations, nil
}

// capShare returns which part of a cap is used, or -1 without a cap.
func capShare(sent, limit int64) float64 {
	if limit <= 0 {
		return -1
	}
	return float64(sent) / float64(limit)
}

// Read returns the gauges, for whatever publishes them.
func (m *Metrics) Read() []*metricdata.Metric {
	now := time.Now()
	workspace, role := workspaceTag.Name(), roleTag.Name()
	requests := newGauge("sending/requests", "Emails still to be sent", metricdata.UnitDimensionless, workspace, role, statusLabel)
	oldestDue := newGauge("sending/oldest_due_seconds", "For how long the first email that could leave has been waiting", unitSeconds, workspace, role)
	effects := newGauge("sending/effects_waiting", "Side effects of emails still to be carried out", metricdata.UnitDimensionless, workspace)
	oldestEffect := newGauge("sending/oldest_effect_seconds", "Age of the first of these side effects", unitSeconds, workspace)
	breaker := newGauge("sending/breaker_open", "1 when an integration is stopped after repeated failures", metricdata.UnitDimensionless, workspace, integrationLabel, providerTag.Name())
	day := newGauge("sending/cap_24h_used_ratio", "Part of the 24 hour cap of an integration already used", metricdata.UnitDimensionless, workspace, integrationLabel, providerTag.Name())
	month := newGauge("sending/cap_month_used_ratio", "Part of the monthly cap of an integration already used", metricdata.UnitDimensionless, workspace, integrationLabel, providerTag.Name())
	lastRead := newGauge("sending/last_read_seconds", "Time since these gauges were last read", unitSeconds, workspace)

	m.mu.Lock()
	defer m.mu.Unlock()
	for id, known := range m.readings {
		lastRead.add(now, now.Sub(known.at).Seconds(), id)
		if known.gauges == nil {
			continue
		}
		for _, sendRole := range sendRoles {
			for _, status := range domain.SendRequestStatuses {
				requests.add(now, float64(known.gauges.Requests[sendRole][status]), id, string(sendRole), string(status))
			}
			oldestDue.add(now, known.gauges.OldestDue[sendRole].Seconds(), id, string(sendRole))
		}
		effects.add(now, float64(known.gauges.Effects), id)
		oldestEffect.add(now, known.gauges.OldestEffect.Seconds(), id)
		for _, integration := range known.integrations {
			open := 0.0
			if integration.breakerOpen {
				open = 1
			}
			breaker.add(now, open, id, integration.id, integration.provider)
			if integration.dayShare >= 0 {
				day.add(now, integration.dayShare, id, integration.id, integration.provider)
			}
			if integration.monthShare >= 0 {
				month.add(now, integration.monthShare, id, integration.id, integration.provider)
			}
		}
	}
	return []*metricdata.Metric{requests.Metric, oldestDue.Metric, effects.Metric, oldestEffect.Metric, breaker.Metric, day.Metric, month.Metric, lastRead.Metric}
}

const unitSeconds = metricdata.Unit("s")

type gauge struct{ *metricdata.Metric }

func newGauge(name, description string, unit metricdata.Unit, labels ...string) gauge {
	descriptor := metricdata.Descriptor{Name: name, Description: description, Unit: unit, Type: metricdata.TypeGaugeFloat64}
	for _, label := range labels {
		descriptor.LabelKeys = append(descriptor.LabelKeys, metricdata.LabelKey{Key: label})
	}
	return gauge{&metricdata.Metric{Descriptor: descriptor}}
}

func (g gauge) add(at time.Time, value float64, labels ...string) {
	series := &metricdata.TimeSeries{Points: []metricdata.Point{metricdata.NewFloat64Point(at, value)}}
	for _, label := range labels {
		series.LabelValues = append(series.LabelValues, metricdata.NewLabelValue(label))
	}
	g.TimeSeries = append(g.TimeSeries, series)
}
