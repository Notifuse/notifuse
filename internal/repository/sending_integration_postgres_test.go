package repository

import (
	"context"
	"database/sql/driver"
	"testing"
	"time"

	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

var (
	boundLocksStep = write(shortLocksSQL)
	stateTime      = time.Date(2027, 1, 4, 10, 0, 0, 0, time.UTC)
	readStateStep  = stateRow(`FROM integration_state WHERE integration_id = ANY($1)`, "mkt")
	lockStateStep  = stateRow(`FROM integration_state WHERE integration_id = $1 FOR UPDATE) s`, "mkt")
	writeStateStep = write(`UPDATE integration_state`)
	countStep      = write(`INSERT INTO integration_cap_buckets`)
	savepointStep  = write(`SAVEPOINT optional_answer; ` + shortLocksSQL)
)

func stateRow(text, integrationID string) sqlStep {
	return read(text, stateTime, integrationID, 5000, stateTime, 1000, nil, nil, "closed", 2, nil, "", nil)
}

func chainQuery(limit, counted int) domain.SendClaimQuery {
	return domain.SendClaimQuery{IntegrationID: "tx", Limit: limit, CountedLimit: counted, Chains: map[domain.SendRole]domain.SendChainClaim{
		domain.SendRoleTransactional: {Length: 2, Place: 1, Starts: []int{0, 1}},
	}}
}

func grant(transactional, marketing int) func(domain.SendClaimable) domain.SendClaimVerdict {
	return func(due domain.SendClaimable) domain.SendClaimVerdict {
		return domain.SendClaimVerdict{State: due.State, Transactional: transactional, Marketing: marketing}
	}
}

func TestClaimTakesTokensWithItsRequests(t *testing.T) {
	found := sqlStep{text: `) c ORDER BY rank, role <> 'transactional', priority, due_at, created_at`, rows: [][]driver.Value{
		{"died", "transactional", false}, {"news", "marketing", false}, {"due", "transactional", false},
	}}
	// PostgreSQL returns the updated rows in any order.
	taken := sqlStep{text: `WHERE r.id = ANY($2) RETURNING`, rows: [][]driver.Value{claimRow("news"), claimRow("due"), claimRow("died")}}
	steps := []sqlStep{engineReady(), boundLocksStep, found, lockStateStep, taken, writeStateStep}
	var claims []domain.SendClaim
	var seen domain.SendClaimable
	claim := func(repo *SendingRepository) (err error) {
		claims, err = repo.Claim(context.Background(), "ws", chainQuery(5, 5), func(due domain.SendClaimable) domain.SendClaimVerdict {
			seen = due
			return grant(2, 1)(due)
		})
		return err
	}
	requireAllOrNothing(t, steps, claim)
	assert.Nil(t, claims, "a failed claim gives nothing to send")

	require.NoError(t, runSending(t, true, steps, claim))
	require.Len(t, claims, 3)
	assert.Equal(t, []string{"died", "due", "news"}, []string{claims[0].Request.ID, claims[1].Request.ID, claims[2].Request.ID})
	assert.Equal(t, "tx", claims[0].IntegrationID)
	assert.False(t, claims[0].Probe)
	assert.Equal(t, []int{2, 1}, []int{seen.Transactional, seen.Marketing})
	assert.Equal(t, domain.IntegrationState{Now: stateTime, TokensMilli: 5000, TokensAt: stateTime, RateMilli: 1000, Breaker: "closed", Failures: 2}, seen.State)

	assert.ErrorIs(t, runSending(t, false, []sqlStep{read(engineReady().text, 1, "draining")}, claim), domain.ErrSendingDraining)
	busy := []sqlStep{engineReady(), boundLocksStep, found, lockStateStep.failing(&pq.Error{Code: "55P03"})}
	assert.ErrorIs(t, runSending(t, false, busy, claim), domain.ErrIntegrationBusy)
	short := taken
	short.rows = short.rows[:2]
	assert.ErrorContains(t, runSending(t, false, []sqlStep{engineReady(), boundLocksStep, found, lockStateStep, short}, claim), "claimed 2 requests out of 3")
}

func TestClaimThatTakesNothingWritesNothing(t *testing.T) {
	found := read(`) c ORDER BY rank`, "due", "transactional", false)
	claim := func(decide func(domain.SendClaimable) domain.SendClaimVerdict) func(*SendingRepository) error {
		return func(repo *SendingRepository) error {
			claims, err := repo.Claim(context.Background(), "ws", chainQuery(5, 5), decide)
			assert.Empty(t, claims)
			return err
		}
	}
	require.NoError(t, runSending(t, true, []sqlStep{engineReady(), boundLocksStep, found.empty()}, claim(func(domain.SendClaimable) domain.SendClaimVerdict {
		t.Error("nothing is left to decide")
		return domain.SendClaimVerdict{}
	})))
	require.NoError(t, runSending(t, true, []sqlStep{engineReady(), boundLocksStep, found, lockStateStep}, claim(grant(0, 0))))
}

func TestFirstClaimCreatesTheStateOfAnIntegration(t *testing.T) {
	create := write(`VALUES ($1, 0, to_timestamp(0), 0) ON CONFLICT (integration_id) DO NOTHING`)
	steps := []sqlStep{engineReady(), boundLocksStep, read(`) c ORDER BY rank`, "due", "transactional", false), lockStateStep.empty(), create, lockStateStep,
		{text: `WHERE r.id = ANY($2) RETURNING`, rows: [][]driver.Value{claimRow("due")}}, writeStateStep}
	require.NoError(t, runSending(t, true, steps, func(repo *SendingRepository) error {
		_, err := repo.Claim(context.Background(), "ws", chainQuery(5, 5), grant(1, 0))
		return err
	}))
}

func TestClaimStopsCountingAtTheCap(t *testing.T) {
	found := sqlStep{text: `) c ORDER BY rank`, rows: [][]driver.Value{
		{"a", "transactional", false}, {"b", "transactional", false}, {"forced", "transactional", true}, {"c", "marketing", false},
	}}
	require.NoError(t, runSending(t, true, []sqlStep{engineReady(), boundLocksStep, found, lockStateStep}, func(repo *SendingRepository) error {
		_, err := repo.Claim(context.Background(), "ws", chainQuery(5, 1), func(due domain.SendClaimable) domain.SendClaimVerdict {
			assert.Equal(t, []int{2, 0}, []int{due.Transactional, due.Marketing}, "one that counts, and the forced one")
			return domain.SendClaimVerdict{}
		})
		return err
	}))
}

func TestProbeIsTheRightOfOneRequest(t *testing.T) {
	query := chainQuery(5, 5)
	query.Probe = true
	repo, mock := newSendingTestRepository(t)
	mock.ExpectBegin()
	for _, step := range []sqlStep{engineReady(), boundLocksStep, read(`IS NULL, q.role <> 'marketing', q.priority DESC`, "due", "transactional", false), lockStateStep,
		{text: `WHERE r.id = ANY($2) RETURNING`, rows: [][]driver.Value{claimRow("due")}}} {
		step.expect(mock)
	}
	mock.ExpectExec(`UPDATE integration_state`).WithArgs("tx", 5000, stateTime, 1000, nil, nil, "probing", 2, nil, "token", stateTime).
		WillReturnResult(driver.RowsAffected(1))
	mock.ExpectCommit()
	claims, err := repo.Claim(context.Background(), "ws", query, func(due domain.SendClaimable) domain.SendClaimVerdict {
		due.State.Breaker, due.State.ProbeUntil = "probing", stateTime
		return domain.SendClaimVerdict{State: due.State, Transactional: 1, Probe: true}
	})
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
	require.Len(t, claims, 1)
	assert.True(t, claims[0].Probe)
}

func changes(state domain.IntegrationState) (domain.IntegrationState, bool) {
	state.Failures++
	return state, true
}

func keeps(state domain.IntegrationState) (domain.IntegrationState, bool) { return state, false }

func TestRefusalIsWrittenWithWhatItSaysOfTheIntegration(t *testing.T) {
	retry := write(`SET status = 'retry', claim_token = NULL`)
	conclude := func(update domain.IntegrationUpdate) func(*SendingRepository) error {
		return func(repo *SendingRepository) error {
			return repo.Conclude(context.Background(), "ws", sendingTestClaim(), domain.SendConclusion{RetryIn: time.Minute, IntegrationID: "mkt"}, update)
		}
	}
	requireAllOrNothing(t, with(heldSteps(), retry, boundLocksStep, readStateStep, lockStateStep, writeStateStep), conclude(changes))
	requireAllOrNothing(t, with(heldSteps(), retry, boundLocksStep, readStateStep), conclude(keeps))
	requireAllOrNothing(t, with(heldSteps(), retry), conclude(nil))

	calls := 0
	settledMeanwhile := func(state domain.IntegrationState) (domain.IntegrationState, bool) {
		calls++
		return state, calls == 1
	}
	require.NoError(t, runSending(t, true, with(heldSteps(), retry, boundLocksStep, readStateStep, lockStateStep), conclude(settledMeanwhile)), "decided again under lock")
}

func TestAcceptanceIsKeptWhateverHappensToTheIntegration(t *testing.T) {
	inputs, effect := write(`DELETE FROM send_request_inputs`), write(`INSERT INTO outbox`)
	accepted := []sqlStep{
		engineReady(), lockContactStep, lockTraceStep, lockRequestStep, write(`SET status = 'sent', sent_at = LEAST($5::timestamptz, clock_timestamp())`), effect,
		read(`RETURNING COALESCE(status = 'claimed' AND claim_token = $2 AND lease_until > clock_timestamp(), false)`, true), inputs,
	}
	ambiguous := with(heldSteps(), write(`SET ambiguous_seen = true, integration_id = $2`), write(`SET status = 'retry', claim_token = NULL`))
	undo := write(`ROLLBACK TO SAVEPOINT optional_answer`)
	for name, tt := range map[string]struct {
		conclusion domain.SendConclusion
		steps      []sqlStep
		optional   []sqlStep
	}{
		"sent":         {domain.SendConclusion{Status: domain.MessageStatusSent, IntegrationID: "mkt"}, accepted, []sqlStep{readStateStep, lockStateStep, writeStateStep, countStep}},
		"perhaps sent": {domain.SendConclusion{RetryIn: time.Minute, Ambiguous: true, IntegrationID: "mkt"}, ambiguous, []sqlStep{readStateStep, lockStateStep, writeStateStep}},
	} {
		t.Run(name, func(t *testing.T) {
			run := func(ctx context.Context, steps []sqlStep) error {
				return runSending(t, true, steps, func(repo *SendingRepository) error {
					return repo.Conclude(ctx, "ws", sendingTestClaim(), tt.conclusion, changes)
				})
			}
			require.NoError(t, run(context.Background(), with(with(tt.steps, savepointStep), tt.optional...)))
			for i, step := range tt.optional {
				failed := with(with(with(tt.steps, savepointStep), tt.optional[:i]...), step.failing(errSendingTest), undo)
				assert.NoError(t, run(context.Background(), failed), step.text)
			}
			soon, cancel := context.WithTimeout(context.Background(), optionalWritesMargin-100*time.Millisecond)
			defer cancel()
			assert.NoError(t, run(soon, tt.steps), "too little time left to try")
		})
	}
}

func TestAcceptanceOfALostRequestLeavesTheIntegrationAlone(t *testing.T) {
	deleted := read(`DELETE FROM send_requests`, false)
	for name, step := range map[string]sqlStep{"its lease is lost": deleted, "it was recorded before": deleted.empty()} {
		t.Run(name, func(t *testing.T) {
			steps := []sqlStep{engineReady(), lockContactStep, read(lockTraceStep.text, "sent"), lockRequestStep, write(`SET integration_id = COALESCE(integration_id, $2)`), step, write(`DELETE FROM send_request_inputs`)}
			require.NoError(t, runSending(t, true, steps, func(repo *SendingRepository) error {
				return repo.Conclude(context.Background(), "ws", sendingTestClaim(), domain.SendConclusion{Status: domain.MessageStatusSent, IntegrationID: "mkt"}, changes)
			}))
		})
	}
}

func TestChainIsWatchedWithoutALockWhileItWorks(t *testing.T) {
	since, alerted := stateTime.Add(-time.Hour), stateTime.Add(-time.Minute)
	usage := read(`FROM integration_cap_buckets`, "tx", 10, 20)
	states := stateRow(`FROM integration_state WHERE integration_id = ANY($1)`, "tx")
	reads := func(since, alerted driver.Value) []sqlStep {
		return []sqlStep{read(`(SELECT chain_down_since FROM role_chain_state WHERE role = $1)`, stateTime, since, alerted), states, usage}
	}
	locked := func(since, alerted driver.Value) []sqlStep {
		return with([]sqlStep{write(`INSERT INTO role_chain_state (role) VALUES ($1) ON CONFLICT (role) DO NOTHING`), write(`SELECT 1 FROM role_chain_state WHERE role = $1 FOR UPDATE`)}, reads(since, alerted)...)
	}
	starts, ends, alerts := write(`SET chain_down_since = clock_timestamp()`), write(`SET chain_down_since = NULL`), write(`INSERT INTO outbox`)
	down, alert := domain.SendChainVerdict{Down: true}, domain.SendChainVerdict{Down: true, Alert: true}
	for name, tt := range map[string]struct {
		verdict domain.SendChainVerdict
		steps   []sqlStep
		asked   bool
	}{
		"it works":                   {domain.SendChainVerdict{}, reads(nil, nil), false},
		"it stops":                   {down, with(with(reads(nil, nil), locked(nil, nil)...), starts), false},
		"another server saw it stop": {down, with(reads(nil, nil), locked(since, nil)...), false},
		"it is still down":           {down, with(reads(since, nil), locked(since, nil)...), false},
		"it has been down for long":  {alert, with(with(reads(since, nil), locked(since, nil)...), alerts), true},
		"the alert was asked for":    {alert, with(reads(since, alerted), locked(since, alerted)...), false},
		"it works again":             {domain.SendChainVerdict{}, with(with(reads(since, alerted), locked(since, alerted)...), ends), false},
	} {
		t.Run(name, func(t *testing.T) {
			requireAllOrNothing(t, with([]sqlStep{engineReady()}, tt.steps...), func(repo *SendingRepository) error {
				asked, err := repo.WatchChain(context.Background(), "ws", domain.SendRoleTransactional, []string{"tx"}, stateTime, func(watch domain.SendChainWatch) domain.SendChainVerdict {
					assert.Equal(t, map[string]domain.IntegrationUsage{"tx": {Sent24h: 10, SentMonth: 20}}, watch.Usage)
					assert.Contains(t, watch.States, "tx")
					return tt.verdict
				})
				assert.Equal(t, tt.asked && err == nil, asked)
				return err
			})
		})
	}
}

func TestAlertReadsItsOutage(t *testing.T) {
	ctx := context.Background()
	effect := domain.SendEffect{ID: "alert", ClaimToken: "token"}
	repo, mock := newSendingTestRepository(t)
	step := read(`WHERE o.id = $1 AND o.claim_token = $2 AND o.lease_until > clock_timestamp()`, "marketing", true)
	step.expect(mock)
	alert, err := repo.ChainAlert(ctx, "ws", effect)
	require.NoError(t, err)
	assert.Equal(t, domain.SendChainAlert{Role: domain.SendRoleMarketing, Over: true}, alert)
	step.empty().expect(mock)
	_, err = repo.ChainAlert(ctx, "ws", effect)
	assert.ErrorIs(t, err, domain.ErrSendLeaseLost)
	step.failing(errSendingTest).expect(mock)
	_, err = repo.ChainAlert(ctx, "ws", effect)
	assert.ErrorIs(t, err, errSendingTest)

	requireAllOrNothing(t, []sqlStep{engineReady(), write(`SELECT 1 FROM outbox WHERE id = $1 FOR UPDATE`), read(heldEffectSQL, 1), write(`SET done_at = clock_timestamp()`)},
		func(repo *SendingRepository) error { return repo.FinishEffect(ctx, "ws", effect) })
}

func TestStateAndUsageOfIntegrations(t *testing.T) {
	ctx := context.Background()
	repo, mock := newSendingTestRepository(t)
	until := stateTime.Add(time.Minute)
	read(readStateStep.text, stateTime, "tx", 1, stateTime, 2, until, until, "probing", 5, until, "probe", until).expect(mock)
	states, err := repo.IntegrationStates(ctx, "ws", []string{"tx"})
	require.NoError(t, err)
	assert.Equal(t, map[string]domain.IntegrationState{"tx": {
		Now: stateTime, TokensMilli: 1, TokensAt: stateTime, RateMilli: 2, RateReducedAt: until, QuotaUntil: until,
		Breaker: domain.CircuitBreakerStateProbing, Failures: 5, OpenUntil: until, ProbeToken: "probe", ProbeUntil: until,
	}}, states)
	readStateStep.failing(errSendingTest).expect(mock)
	_, err = repo.IntegrationStates(ctx, "ws", []string{"tx"})
	assert.ErrorIs(t, err, errSendingTest)

	usage := read(`FROM integration_cap_buckets`, "tx", 3, 4)
	usage.expect(mock)
	sent, err := repo.IntegrationUsage(ctx, "ws", []string{"tx"}, stateTime)
	require.NoError(t, err)
	assert.Equal(t, map[string]domain.IntegrationUsage{"tx": {Sent24h: 3, SentMonth: 4}}, sent)
	usage.failing(errSendingTest).expect(mock)
	_, err = repo.IntegrationUsage(ctx, "ws", []string{"tx"}, stateTime)
	assert.ErrorIs(t, err, errSendingTest)
}

func TestChainsDownSince(t *testing.T) {
	ctx := context.Background()
	repo, mock := newSendingTestRepository(t)
	step := read(`FROM role_chain_state WHERE chain_down_since IS NOT NULL`, "marketing", stateTime)
	step.expect(mock)
	down, err := repo.ChainsDownSince(ctx, "ws")
	require.NoError(t, err)
	assert.Equal(t, map[domain.SendRole]time.Time{domain.SendRoleMarketing: stateTime}, down)
	step.empty().expect(mock)
	down, err = repo.ChainsDownSince(ctx, "ws")
	require.NoError(t, err)
	assert.Empty(t, down)
	step.failing(errSendingTest).expect(mock)
	_, err = repo.ChainsDownSince(ctx, "ws")
	assert.ErrorIs(t, err, errSendingTest)
}
