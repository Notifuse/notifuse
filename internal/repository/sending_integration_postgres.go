package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/lib/pq"

	"github.com/Notifuse/notifuse/internal/domain"
)

// shortLocksSQL bounds what a transaction that writes the state of an integration waits for, and
// how long a server that freezes in the middle of one can keep it.
const shortLocksSQL = `SET LOCAL lock_timeout = '300ms'; SET LOCAL idle_in_transaction_session_timeout = '10s'`

const (
	// optionalWritesMargin is the time that must be left to write what an acceptance can do
	// without: a transaction whose time runs out would lose the acceptance as well.
	optionalWritesMargin = 1500 * time.Millisecond

	integrationColumns = `integration_id, tokens_milli, tokens_updated_at, effective_rate_milli_per_sec, rate_reduced_at, quota_suspended_until,
	cb_state, cb_consecutive_failures, cb_open_until, COALESCE(cb_probe_token::text, ''), cb_probe_until`
)

func scanIntegrationState(row interface{ Scan(...interface{}) error }) (string, domain.IntegrationState, error) {
	var id string
	var state domain.IntegrationState
	var reducedAt, quotaUntil, openUntil, probeUntil sql.NullTime
	err := row.Scan(&state.Now, &id, &state.TokensMilli, &state.TokensAt, &state.RateMilli, &reducedAt, &quotaUntil,
		&state.Breaker, &state.Failures, &openUntil, &state.ProbeToken, &probeUntil)
	state.RateReducedAt, state.QuotaUntil, state.OpenUntil, state.ProbeUntil = reducedAt.Time, quotaUntil.Time, openUntil.Time, probeUntil.Time
	return id, state, err
}

// readIntegrationState reads the state of an integration without a lock. One that was never
// used has none.
func readIntegrationState(ctx context.Context, tx sendingRows, integrationID string) (domain.IntegrationState, error) {
	states, err := readIntegrationStates(ctx, tx, []string{integrationID})
	if err != nil {
		return domain.IntegrationState{}, err
	}
	if state, used := states[integrationID]; used {
		return state, nil
	}
	var state domain.IntegrationState
	if err := tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&state.Now); err != nil {
		return state, fmt.Errorf("failed to read the time: %w", err)
	}
	return state, nil
}

func readIntegrationStates(ctx context.Context, tx sendingRows, integrationIDs []string) (map[string]domain.IntegrationState, error) {
	rows, err := tx.QueryContext(ctx, `SELECT clock_timestamp(), `+integrationColumns+` FROM integration_state WHERE integration_id = ANY($1)`, pq.Array(integrationIDs))
	if err != nil {
		return nil, fmt.Errorf("failed to read the state of the integrations: %w", err)
	}
	defer func() { _ = rows.Close() }()
	states := map[string]domain.IntegrationState{}
	for rows.Next() {
		id, state, err := scanIntegrationState(rows)
		if err != nil {
			return nil, fmt.Errorf("failed to read the state of the integrations: %w", err)
		}
		states[id] = state
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to read the state of the integrations: %w", err)
	}
	return states, nil
}

// lockIntegrationState locks the state of an integration, and creates it with a full bucket when
// it was never used. The time is read once the lock is held: the outer query runs after the
// inner one, which PostgreSQL never merges with it because it locks.
func lockIntegrationState(ctx context.Context, tx *sql.Tx, integrationID string) (domain.IntegrationState, error) {
	const locked = `SELECT clock_timestamp(), * FROM (SELECT ` + integrationColumns + ` FROM integration_state WHERE integration_id = $1 FOR UPDATE) s`
	_, state, err := scanIntegrationState(tx.QueryRowContext(ctx, locked, integrationID))
	if errors.Is(err, sql.ErrNoRows) {
		if _, err := tx.ExecContext(ctx, `INSERT INTO integration_state (integration_id, tokens_milli, tokens_updated_at, effective_rate_milli_per_sec)
			VALUES ($1, 0, to_timestamp(0), 0) ON CONFLICT (integration_id) DO NOTHING`, integrationID); err != nil {
			return state, fmt.Errorf("failed to create the state of an integration: %w", err)
		}
		_, state, err = scanIntegrationState(tx.QueryRowContext(ctx, locked, integrationID))
	}
	if err != nil {
		return state, fmt.Errorf("failed to lock the state of an integration: %w", err)
	}
	return state, nil
}

func writeIntegrationState(ctx context.Context, tx *sql.Tx, integrationID string, state domain.IntegrationState) error {
	at := func(t time.Time) sql.NullTime { return sql.NullTime{Time: t, Valid: !t.IsZero()} }
	_, err := tx.ExecContext(ctx, `UPDATE integration_state
		SET tokens_milli = $2, tokens_updated_at = $3, effective_rate_milli_per_sec = $4, rate_reduced_at = $5, quota_suspended_until = $6,
			cb_state = $7, cb_consecutive_failures = $8, cb_open_until = $9, cb_probe_token = $10, cb_probe_until = $11
		WHERE integration_id = $1`,
		integrationID, state.TokensMilli, state.TokensAt, state.RateMilli, at(state.RateReducedAt), at(state.QuotaUntil),
		state.Breaker, state.Failures, at(state.OpenUntil), orNull(state.ProbeToken), at(state.ProbeUntil))
	if err != nil {
		return fmt.Errorf("failed to write the state of an integration: %w", err)
	}
	return nil
}

// updateIntegrationState changes the state of an integration. It takes no lock when there is
// nothing to change, which is the case of almost every email a provider takes.
func updateIntegrationState(ctx context.Context, tx *sql.Tx, integrationID string, update domain.IntegrationUpdate) error {
	state, err := readIntegrationState(ctx, tx, integrationID)
	if err != nil {
		return err
	}
	if _, changed := update(state); !changed {
		return nil
	}
	if state, err = lockIntegrationState(ctx, tx, integrationID); err != nil {
		return err
	}
	next, changed := update(state)
	if !changed {
		return nil
	}
	return writeIntegrationState(ctx, tx, integrationID, next)
}

// writeProviderAnswer records what an email its provider refused says about the integration. It
// fails with the rest of the transaction: the email would otherwise leave at once by an
// integration that has just stopped.
func writeProviderAnswer(ctx context.Context, tx *sql.Tx, integrationID string, update domain.IntegrationUpdate) error {
	if update == nil || integrationID == "" {
		return nil
	}
	if _, err := tx.ExecContext(ctx, shortLocksSQL); err != nil {
		return fmt.Errorf("failed to bound the locks: %w", err)
	}
	return updateIntegrationState(ctx, tx, integrationID, update)
}

// writeOptionalAnswer records what an email that its provider took, or may have taken, says
// about the integration, and counts it when counted is set. Nothing here may undo the
// transaction: the email would be sent again.
func writeOptionalAnswer(ctx context.Context, tx *sql.Tx, integrationID string, update domain.IntegrationUpdate, counted bool) error {
	if integrationID == "" || update == nil && !counted {
		return nil
	}
	sendingBeforeOptionalAnswer(ctx, integrationID)
	if deadline, bounded := ctx.Deadline(); bounded && time.Until(deadline) < optionalWritesMargin {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `SAVEPOINT optional_answer; `+shortLocksSQL); err != nil {
		return fmt.Errorf("failed to prepare the state of the integration: %w", err)
	}
	var err error
	if update != nil {
		err = updateIntegrationState(ctx, tx, integrationID, update)
	}
	if err == nil && counted {
		_, err = tx.ExecContext(ctx, `INSERT INTO integration_cap_buckets (integration_id, bucket_start, counted_sends)
			VALUES ($1, date_trunc('hour', clock_timestamp(), 'UTC'), 1)
			ON CONFLICT (integration_id, bucket_start) DO UPDATE SET counted_sends = integration_cap_buckets.counted_sends + 1`, integrationID)
	}
	if err != nil {
		if _, err := tx.ExecContext(ctx, `ROLLBACK TO SAVEPOINT optional_answer`); err != nil {
			return fmt.Errorf("failed to leave out the state of the integration: %w", err)
		}
	}
	return nil
}

// isLockTimeout reports whether a statement gave up waiting for a lock.
func isLockTimeout(err error) bool {
	var pqErr *pq.Error
	return errors.As(err, &pqErr) && pqErr.Code == "55P03"
}

// IntegrationStates reads the state of integrations. The ones that were never used are left out.
func (r *SendingRepository) IntegrationStates(ctx context.Context, workspaceID string, integrationIDs []string) (map[string]domain.IntegrationState, error) {
	db, err := r.connection(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	return readIntegrationStates(ctx, db, integrationIDs)
}

// IntegrationUsage returns what integrations sent in the last 24 hours, and since monthStart.
// Sends are counted by the hour: the first of the 24 is counted whole.
func (r *SendingRepository) IntegrationUsage(ctx context.Context, workspaceID string, integrationIDs []string, monthStart time.Time) (map[string]domain.IntegrationUsage, error) {
	db, err := r.connection(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	return readIntegrationUsage(ctx, db, integrationIDs, monthStart)
}

func readIntegrationUsage(ctx context.Context, tx sendingRows, integrationIDs []string, monthStart time.Time) (map[string]domain.IntegrationUsage, error) {
	rows, err := tx.QueryContext(ctx, `SELECT integration_id,
			COALESCE(sum(counted_sends) FILTER (WHERE bucket_start >= date_trunc('hour', statement_timestamp(), 'UTC') - INTERVAL '24 hours'), 0),
			COALESCE(sum(counted_sends) FILTER (WHERE bucket_start >= $2), 0)
		FROM integration_cap_buckets
		WHERE integration_id = ANY($1) AND bucket_start >= LEAST($2, date_trunc('hour', statement_timestamp(), 'UTC') - INTERVAL '24 hours')
		GROUP BY integration_id`, pq.Array(integrationIDs), monthStart)
	if err != nil {
		return nil, fmt.Errorf("failed to read what the integrations sent: %w", err)
	}
	defer func() { _ = rows.Close() }()
	usage := map[string]domain.IntegrationUsage{}
	for rows.Next() {
		var id string
		var sent domain.IntegrationUsage
		if err := rows.Scan(&id, &sent.Sent24h, &sent.SentMonth); err != nil {
			return nil, fmt.Errorf("failed to read what the integrations sent: %w", err)
		}
		usage[id] = sent
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to read what the integrations sent: %w", err)
	}
	return usage, nil
}

// ChainsDownSince returns the roles that a sweep found with nothing to send with, and since when.
func (r *SendingRepository) ChainsDownSince(ctx context.Context, workspaceID string) (map[domain.SendRole]time.Time, error) {
	db, err := r.connection(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT role, chain_down_since FROM role_chain_state WHERE chain_down_since IS NOT NULL`)
	if err != nil {
		return nil, fmt.Errorf("failed to read the state of the chains: %w", err)
	}
	defer func() { _ = rows.Close() }()
	down := map[domain.SendRole]time.Time{}
	for rows.Next() {
		var role domain.SendRole
		var since time.Time
		if err := rows.Scan(&role, &since); err != nil {
			return nil, fmt.Errorf("failed to read the state of the chains: %w", err)
		}
		down[role] = since
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to read the state of the chains: %w", err)
	}
	return down, nil
}

// WatchChain records since when a chain cannot send, and asks for one alert per outage. It
// reports whether it asked for one. Only a sweep calls it.
func (r *SendingRepository) WatchChain(ctx context.Context, workspaceID string, role domain.SendRole, integrationIDs []string, monthStart time.Time, decide func(domain.SendChainWatch) domain.SendChainVerdict) (bool, error) {
	alerted := false
	err := r.inTx(ctx, workspaceID, false, func(tx *sql.Tx) error {
		// Without a lock first: most of the time the chain works, and there is nothing to write.
		watch, verdict, err := readChainWatch(ctx, tx, role, integrationIDs, monthStart, false, decide)
		if err != nil || !verdict.Down && watch.DownSince.IsZero() {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO role_chain_state (role) VALUES ($1) ON CONFLICT (role) DO NOTHING`, role); err != nil {
			return fmt.Errorf("failed to create the state of a chain: %w", err)
		}
		if watch, verdict, err = readChainWatch(ctx, tx, role, integrationIDs, monthStart, true, decide); err != nil {
			return err
		}
		switch {
		case !verdict.Down && !watch.DownSince.IsZero():
			_, err = tx.ExecContext(ctx, `UPDATE role_chain_state SET chain_down_since = NULL, chain_down_alerted_at = NULL WHERE role = $1`, role)
		case verdict.Down && watch.DownSince.IsZero():
			_, err = tx.ExecContext(ctx, `UPDATE role_chain_state SET chain_down_since = clock_timestamp(), chain_down_alerted_at = NULL WHERE role = $1`, role)
		case verdict.Alert && watch.AlertedAt.IsZero():
			alerted = true
			_, err = tx.ExecContext(ctx, `WITH alerted AS (
					UPDATE role_chain_state SET chain_down_alerted_at = clock_timestamp() WHERE role = $1 RETURNING role, chain_down_since
				)
				INSERT INTO outbox (id, idempotency_key, kind, payload)
				SELECT gen_random_uuid(), 'chain_down:' || role || ':' || extract(epoch FROM chain_down_since), $2,
					jsonb_build_object('role', role, 'since', chain_down_since) FROM alerted
				ON CONFLICT (idempotency_key) DO NOTHING`, role, domain.SendEffectKindChainDownAlert)
		}
		if err != nil {
			return fmt.Errorf("failed to write the state of a chain: %w", err)
		}
		return nil
	})
	return alerted && err == nil, err
}

func readChainWatch(ctx context.Context, tx *sql.Tx, role domain.SendRole, integrationIDs []string, monthStart time.Time, locked bool, decide func(domain.SendChainWatch) domain.SendChainVerdict) (domain.SendChainWatch, domain.SendChainVerdict, error) {
	var watch domain.SendChainWatch
	if locked {
		if _, err := tx.ExecContext(ctx, `SELECT 1 FROM role_chain_state WHERE role = $1 FOR UPDATE`, role); err != nil {
			return watch, domain.SendChainVerdict{}, fmt.Errorf("failed to lock the state of a chain: %w", err)
		}
	}
	var downSince, alertedAt sql.NullTime
	err := tx.QueryRowContext(ctx, `SELECT clock_timestamp(), (SELECT chain_down_since FROM role_chain_state WHERE role = $1),
		(SELECT chain_down_alerted_at FROM role_chain_state WHERE role = $1)`, role).Scan(&watch.Now, &downSince, &alertedAt)
	if err != nil {
		return watch, domain.SendChainVerdict{}, fmt.Errorf("failed to read the state of a chain: %w", err)
	}
	watch.DownSince, watch.AlertedAt = downSince.Time, alertedAt.Time
	if watch.States, err = readIntegrationStates(ctx, tx, integrationIDs); err != nil {
		return watch, domain.SendChainVerdict{}, err
	}
	if watch.Usage, err = readIntegrationUsage(ctx, tx, integrationIDs, monthStart); err != nil {
		return watch, domain.SendChainVerdict{}, err
	}
	return watch, decide(watch), nil
}

// ChainAlert reads the outage an alert is about.
func (r *SendingRepository) ChainAlert(ctx context.Context, workspaceID string, effect domain.SendEffect) (domain.SendChainAlert, error) {
	var alert domain.SendChainAlert
	db, err := r.connection(ctx, workspaceID)
	if err != nil {
		return alert, err
	}
	err = db.QueryRowContext(ctx, `SELECT o.payload->>'role', s.chain_down_since IS DISTINCT FROM (o.payload->>'since')::timestamptz
		FROM outbox o LEFT JOIN role_chain_state s ON s.role = o.payload->>'role'
		WHERE o.id = $1 AND o.claim_token = $2 AND o.lease_until > clock_timestamp() AND o.done_at IS NULL`,
		effect.ID, effect.ClaimToken).Scan(&alert.Role, &alert.Over)
	if errors.Is(err, sql.ErrNoRows) {
		return alert, domain.ErrSendLeaseLost
	}
	if err != nil {
		return alert, fmt.Errorf("failed to read an alert: %w", err)
	}
	return alert, nil
}

// claimable is a request that a claim can take.
type claimable struct {
	id     string
	role   domain.SendRole
	forced bool
}

const (
	// countedSQL lets a request through when a cap leaves room, or when an automation forces its
	// integration: that one counts without being stopped.
	countedSQL = `($2 OR q.forced_integration_id IS NOT NULL)`
	// comesToSQL selects the requests that go to an integration: they require it, or they start
	// from a place of their chain that leads to it. A place that the chain no longer has is the
	// first one. The three names are the parameters of the role.
	comesToSQL = `(` + requiredIntegrationSQL + ` = $1 OR ` + requiredIntegrationSQL + ` IS NULL AND CASE WHEN q.chain_link_index < %s THEN q.chain_link_index ELSE 0 END = ANY(%s))`
)

var (
	transactionalComesSQL = `q.role = 'transactional' AND ` + fmt.Sprintf(comesToSQL, "$3::int", "$4::int[]")
	marketingComesSQL     = `q.role = 'marketing' AND ` + fmt.Sprintf(comesToSQL, "$5::int", "$6::int[]")

	// claimableSQL locks the next requests of an integration, for each role: first those whose
	// attempt died, which do not go back to the queue. The last places before a cap go to the
	// transactional ones.
	claimableSQL = `WITH ` +
		claimableOf("tx_died", 0, diedSQL, transactionalComesSQL) + `, ` + claimableOf("tx_due", 1, dueSQL, transactionalComesSQL) + `, ` +
		claimableOf("mk_died", 0, diedSQL, marketingComesSQL) + `, ` + claimableOf("mk_due", 1, dueSQL, marketingComesSQL) + `
		SELECT id, role, forced FROM (
			SELECT * FROM tx_died UNION ALL SELECT * FROM tx_due UNION ALL SELECT * FROM mk_died UNION ALL SELECT * FROM mk_due
		) c ORDER BY rank, role <> 'transactional', priority, due_at, created_at`

	// probeSQL locks the request that tests an integration: one that has no other way out, then
	// the one that can wait the longest.
	probeSQL = `SELECT q.id, q.role, q.forced_integration_id IS NOT NULL FROM send_requests q
		WHERE (` + dueSQL + ` OR ` + diedSQL + `) AND ` + countedSQL + ` AND (` + transactionalComesSQL + ` OR ` + marketingComesSQL + `)
		ORDER BY ` + requiredIntegrationSQL + ` IS NULL, q.role <> 'marketing', q.priority DESC, q.eligible_at, q.created_at
		LIMIT $7 FOR UPDATE OF q SKIP LOCKED`
)

func claimableOf(name string, rank int, state, comes string) string {
	order := `q.priority, q.eligible_at, q.created_at`
	columns := `q.priority, q.eligible_at AS due_at`
	if rank == 0 {
		order, columns = `q.lease_until`, `0 AS priority, q.lease_until AS due_at`
	}
	return fmt.Sprintf(`%s AS (SELECT q.id, q.role, q.forced_integration_id IS NOT NULL AS forced, %d AS rank, %s, q.created_at FROM send_requests q
			WHERE %s AND %s AND %s ORDER BY %s LIMIT $7 FOR UPDATE OF q SKIP LOCKED)`, name, rank, columns, state, countedSQL, comes, order)
}

// findClaimable locks the requests a claim can take, by role.
func findClaimable(ctx context.Context, tx *sql.Tx, query domain.SendClaimQuery) (map[domain.SendRole][]string, error) {
	statement, limit := claimableSQL, query.Limit
	if query.Probe {
		statement, limit = probeSQL, 1
	}
	transactional, marketing := query.Chains[domain.SendRoleTransactional], query.Chains[domain.SendRoleMarketing]
	rows, err := tx.QueryContext(ctx, statement, query.IntegrationID, query.CountedLimit > 0,
		transactional.Length, pq.Array(placesOrNone(transactional.Starts)), marketing.Length, pq.Array(placesOrNone(marketing.Starts)), limit)
	if err != nil {
		return nil, fmt.Errorf("failed to find requests: %w", err)
	}
	defer func() { _ = rows.Close() }()
	found := map[domain.SendRole][]string{}
	counted := 0
	for rows.Next() {
		var c claimable
		if err := rows.Scan(&c.id, &c.role, &c.forced); err != nil {
			return nil, fmt.Errorf("failed to scan a request: %w", err)
		}
		if !c.forced && counted >= query.CountedLimit || len(found[c.role]) >= limit {
			continue
		}
		if !c.forced {
			counted++
		}
		found[c.role] = append(found[c.role], c.id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to find requests: %w", err)
	}
	return found, nil
}

// placesOrNone is a list that PostgreSQL reads as empty, and not as unknown.
func placesOrNone(places []int) []int64 {
	list := make([]int64, len(places))
	for i, place := range places {
		list[i] = int64(place)
	}
	return list
}

// claimChosenSQL gives requests to a new attempt each, and writes the place of the integration in
// the chain of those that follow one.
var claimChosenSQL = `UPDATE send_requests r
	SET status = 'claimed', claim_token = gen_random_uuid(), claimed_at = clock_timestamp(),
		lease_until = clock_timestamp() + $1::interval, attempts = r.attempts + 1, defer_reason = NULL,
		chain_link_index = CASE WHEN ` + strings.ReplaceAll(requiredIntegrationSQL, "q.", "r.") + ` IS NOT NULL THEN r.chain_link_index
			WHEN r.role = 'transactional' THEN $3::int ELSE $4::int END, ` + claimedResumeSQL + `
	WHERE r.id = ANY($2)
	RETURNING ` + claimColumns

// Claim takes requests for one integration, with the right to send them: the two are written
// together, so that neither is taken for nothing. decide says how many leave, from the state of
// the integration under lock. It is not called when no request is due.
func (r *SendingRepository) Claim(ctx context.Context, workspaceID string, query domain.SendClaimQuery, decide func(domain.SendClaimable) domain.SendClaimVerdict) ([]domain.SendClaim, error) {
	var claims []domain.SendClaim
	err := r.inTx(ctx, workspaceID, false, func(tx *sql.Tx) error {
		// Before the requests are chosen: a server that freezes would hide them from the others.
		if _, err := tx.ExecContext(ctx, shortLocksSQL); err != nil {
			return fmt.Errorf("failed to bound the locks: %w", err)
		}
		found, err := findClaimable(ctx, tx, query)
		if err != nil || len(found) == 0 {
			return err
		}
		sendingBeforeTokens(ctx, query.IntegrationID)
		state, err := lockIntegrationState(ctx, tx, query.IntegrationID)
		if err != nil {
			return err
		}
		transactional, marketing := found[domain.SendRoleTransactional], found[domain.SendRoleMarketing]
		verdict := decide(domain.SendClaimable{State: state, Transactional: len(transactional), Marketing: len(marketing)})
		ids := slices.Concat(transactional[:verdict.Transactional], marketing[:verdict.Marketing])
		if len(ids) == 0 {
			return nil
		}
		rows, err := tx.QueryContext(ctx, claimChosenSQL, interval(domain.SendLeaseDuration), pq.Array(ids),
			query.Chains[domain.SendRoleTransactional].Place, query.Chains[domain.SendRoleMarketing].Place)
		if err != nil {
			return fmt.Errorf("failed to claim requests: %w", err)
		}
		if claims, err = scanClaims(rows, query.IntegrationID); err != nil {
			return err
		}
		if len(claims) != len(ids) {
			return fmt.Errorf("claimed %d requests out of %d", len(claims), len(ids))
		}
		slices.SortFunc(claims, func(a, b domain.SendClaim) int {
			return slices.Index(ids, a.Request.ID) - slices.Index(ids, b.Request.ID)
		})
		if verdict.Probe {
			claims[0].Probe = true
			verdict.State.ProbeToken = claims[0].Request.ClaimToken
		}
		if err := writeIntegrationState(ctx, tx, query.IntegrationID, verdict.State); err != nil {
			return err
		}
		sendingBeforeClaimCommit(ctx, query.IntegrationID)
		return nil
	})
	if isLockTimeout(err) {
		return nil, domain.ErrIntegrationBusy
	}
	if err != nil {
		return nil, err
	}
	return claims, nil
}

// nextDueSQL gives, for each role, when its requests have something to do: an attempt, the end
// of a lease, or their deadline. An attempt counts only when an integration can take it, also
// after one that died: a lease that ended long ago would otherwise be due at every visit. The
// requests of a stopped broadcast have nothing to do, and the broadcasts themselves have.
var nextDueSQL = `WITH due AS (
		SELECT q.role, CASE
			WHEN q.status = 'claimed' AND (q.lease_until > statement_timestamp() OR q.attempts >= q.max_attempts OR q.expires_at <= statement_timestamp()) THEN q.lease_until
			WHEN CASE
				WHEN ` + requiredIntegrationSQL + ` IS NOT NULL THEN ` + requiredIntegrationSQL + ` = ANY($1) OR ` + requiredIntegrationSQL + ` <> ALL($3)
					OR q.forced_integration_id = ANY($2)
				WHEN q.role = 'transactional' THEN ` + startsFromSQL("$4::int", "$5::int[]") + `
				ELSE ` + startsFromSQL("$6::int", "$7::int[]") + `
			END THEN LEAST(q.eligible_at, q.expires_at)
			ELSE q.expires_at END AS at
		FROM send_requests q WHERE q.status <> 'paused' AND ` + sendsSQL + `
	)
	SELECT (SELECT min(at) FROM due WHERE role = 'transactional'),
		LEAST((SELECT min(at) FROM due WHERE role = 'marketing'),
			(SELECT min(GREATEST(next_due_at, execution_lease_until)) FROM broadcasts WHERE next_due_at IS NOT NULL AND deleted_at IS NULL),
			(SELECT min(GREATEST(due_at, COALESCE(lease_until, due_at))) FROM outbox WHERE done_at IS NULL AND kind = ANY($8)))`

// startsFromSQL selects the requests whose place leads to an integration that can take them. In
// a chain without a place, they are given up at once.
func startsFromSQL(length, starts string) string {
	return fmt.Sprintf(`(%s = 0 OR CASE WHEN q.chain_link_index < %s THEN q.chain_link_index ELSE 0 END = ANY(%s))`, length, length, starts)
}

// NextDue tells when the workspace has work again.
func (r *SendingRepository) NextDue(ctx context.Context, workspaceID string, query domain.SendDueQuery) (domain.SendNextDue, error) {
	var next domain.SendNextDue
	db, err := r.connection(ctx, workspaceID)
	if err != nil {
		return next, err
	}
	list := func(ids []string) interface{} { return pq.Array(append([]string{}, ids...)) }
	tx, mk := query.Chains[domain.SendRoleTransactional], query.Chains[domain.SendRoleMarketing]
	var transactional, general sql.NullTime
	err = db.QueryRowContext(ctx, nextDueSQL, list(query.Ready), list(query.ReadyForForced), list(query.Known),
		tx.Length, pq.Array(placesOrNone(tx.Starts)), mk.Length, pq.Array(placesOrNone(mk.Starts)), pq.Array(appliedEffectKinds())).
		Scan(&transactional, &general)
	if err != nil {
		return next, fmt.Errorf("failed to read when the workspace has work: %w", err)
	}
	if transactional.Valid {
		next.Transactional = &transactional.Time
	}
	if general.Valid {
		next.General = &general.Time
	}
	return next, nil
}
