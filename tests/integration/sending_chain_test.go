//go:build integration

package integration

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service/sending"
)

const refusedByTheRelay = "421 4.3.2 the relay is closing"

// addFallback adds an integration at the end of the chain of a role.
func (b *sendingBench) addFallback(id string, role domain.SendRole) *sendingRelay {
	b.t.Helper()
	relay := newSendingRelay(b.t)
	b.change(func(w *domain.Workspace) {
		w.Integrations = append(w.Integrations, smtpIntegration(id, relay))
		fallbacks := &w.Settings.TransactionalFallbackIDs
		if role == domain.SendRoleMarketing {
			fallbacks = &w.Settings.MarketingFallbackIDs
		}
		*fallbacks = append(slices.Clone(*fallbacks), id)
	})
	return relay
}

// integration edits the settings of one integration.
func (b *sendingBench) integration(id string, edit func(*domain.Integration)) {
	b.t.Helper()
	b.change(func(w *domain.Workspace) {
		for i := range w.Integrations {
			if w.Integrations[i].ID == id {
				edit(&w.Integrations[i])
				return
			}
		}
		b.t.Errorf("unknown integration %s", id)
	})
}

func (b *sendingBench) disable(id string, disabled bool) {
	b.integration(id, func(i *domain.Integration) { i.Sending = &domain.IntegrationSending{Disabled: disabled} })
}

// setState puts an integration in a state that time or other emails would have led to. set is a
// list of columns, on a state that is otherwise as good as new.
func (b *sendingBench) setState(id, set string) {
	b.t.Helper()
	mustExec(b.t, b.db, `INSERT INTO integration_state (integration_id, tokens_milli, tokens_updated_at, effective_rate_milli_per_sec)
		VALUES ($1, 0, to_timestamp(0), 0) ON CONFLICT DO NOTHING`, id)
	mustExec(b.t, b.db, `UPDATE integration_state SET `+set+` WHERE integration_id = $1`, id)
}

const (
	breakerOpen     = `cb_state = 'open', cb_consecutive_failures = 5, cb_open_until = clock_timestamp() + INTERVAL '1 minute', cb_probe_token = NULL, cb_probe_until = NULL`
	breakerProbable = `cb_state = 'open', cb_consecutive_failures = 5, cb_open_until = clock_timestamp() - INTERVAL '1 second', cb_probe_token = NULL, cb_probe_until = NULL`
)

// breaker returns the circuit breaker of an integration, with its failures in a row.
func (b *sendingBench) breaker(id string) string {
	b.t.Helper()
	return queryString(b.t, b.db, `SELECT COALESCE((SELECT cb_state || ' ' || cb_consecutive_failures FROM integration_state WHERE integration_id = $1), 'unused')`, id)
}

// request describes a request that waits.
func (b *sendingBench) request(id string) string {
	b.t.Helper()
	return queryString(b.t, b.db, `SELECT status || ' place ' || chain_link_index || ' attempts ' || attempts || ' pinned ' || COALESCE(pinned_integration_id, '-')
		|| ' for ' || COALESCE(defer_reason, '-') FROM send_requests WHERE id = $1`, id)
}

// lookAgain announces work, for a workspace whose next visit is far away.
func (b *sendingBench) lookAgain(worker *sending.Worker) {
	b.t.Helper()
	require.NoError(b.t, worker.WorkAdded(context.Background(), b.id, domain.SendRoleTransactional))
	require.NoError(b.t, worker.WorkAdded(context.Background(), b.id, domain.SendRoleMarketing))
}

// callsInOrder records which relay is asked, in order. It returns the reply to MAIL FROM.
type callsInOrder struct {
	mu    sync.Mutex
	calls []string
}

func (c *callsInOrder) reply(name string, replies ...string) func() string {
	return func() string {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.calls = append(c.calls, name)
		if len(replies) == 0 {
			return "250 ok"
		}
		reply := replies[0]
		replies = replies[1:]
		return reply
	}
}

func (c *callsInOrder) list() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.calls)
}

// Requirements: SEND-005, SEND-034, SEND-041, SEND-172, SEND-178.
func TestRefusalMovesTheEmailToTheFallback(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	backup := b.addFallback("backup", domain.SendRoleTransactional)
	b.transactional.onMailFrom(func() string { return refusedByTheRelay })
	id := b.send(order("ada@example.test", ""))
	b.start(sending.WorkerConfig{})
	b.eventually("the fallback sends the email", func() bool { return b.status(id) == "sent" })

	assert.Empty(t, b.transactional.received())
	require.Len(t, backup.received(), 1)
	message := backup.received()[0].Data
	assert.Contains(t, message, "hello@acme.test")
	var integrationID, messageID string
	require.NoError(t, b.db.QueryRow(`SELECT integration_id, smtp_message_id FROM message_history WHERE id = $1`, id).Scan(&integrationID, &messageID))
	assert.Equal(t, "backup", integrationID)
	require.NotEmpty(t, messageID)
	assert.Contains(t, message, "<"+messageID+">")
	assert.Equal(t, "closed 1", b.breaker("tx"))
	assert.Equal(t, 0, queryInt(t, b.db, `SELECT count(*) FROM message_history WHERE ambiguous_seen`))
	assert.Equal(t, "backup", queryString(t, b.db, `SELECT string_agg(integration_id, ',') FROM integration_cap_buckets`), "only what was taken counts")
	b.requireConsistent()
}

// Requirements: SEND-008, SEND-034.
func TestLastFallbackReturnsToThePrimary(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	calls := &callsInOrder{}
	b.transactional.onMailFrom(calls.reply("tx", refusedByTheRelay))
	want := []string{"tx"}
	for _, id := range []string{"second", "third", "fourth"} {
		b.addFallback(id, domain.SendRoleTransactional).onMailFrom(calls.reply(id, refusedByTheRelay))
		want = append(want, id)
	}
	id := b.send(order("ada@example.test", ""))
	worker := b.start(sending.WorkerConfig{})
	b.eventually("every integration refuses", func() bool {
		return b.request(id) == "retry place 0 attempts 4 pinned - for transient_error"
	})
	assert.Equal(t, want, calls.list())
	assert.Equal(t, 1, queryInt(t, b.db, `SELECT count(*) FROM send_requests WHERE eligible_at > clock_timestamp() + INTERVAL '10 seconds'`), "it waits before it starts over")

	b.makeDue()
	b.lookAgain(worker)
	b.eventually("the first one takes it", func() bool { return b.status(id) == "sent" })
	assert.Equal(t, append(want, "tx"), calls.list())
	assert.Len(t, b.transactional.received(), 1)
	b.requireConsistent()
}

// Requirements: SEND-095, SEND-115, SEND-128.
func TestAmbiguousEmailWaitsForItsProviderWhileAFallbackIsFree(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	backup := b.addFallback("backup", domain.SendRoleTransactional)
	ambiguous := b.ambiguousOrder("order-1")
	b.setState("tx", breakerOpen)
	worker := b.start(sending.WorkerConfig{})

	free := b.send(order("grace@example.test", ""))
	b.eventually("the fallback serves the others", func() bool { return b.status(free) == "sent" })
	assert.Len(t, backup.received(), 1)
	b.never("the ambiguous email leaves", func() bool { return b.status(ambiguous) != "pending" })

	// Its answer is lost again, and it fails. A relaunch goes to the same provider.
	mustExec(t, b.db, `UPDATE send_requests SET max_attempts = 2`)
	b.transactional.onMessage(answers(""))
	b.setState("tx", breakerProbable)
	b.lookAgain(worker)
	b.eventually("the second attempt fails", func() bool { return b.status(ambiguous) == "failed:max_attempts_exhausted" })
	b.transactional.onMessage(nil)
	b.setState("tx", breakerOpen)
	result, err := b.admission.Relaunch(context.Background(), b.id, ambiguous)
	require.NoError(t, err)
	assert.True(t, result.PossibleDuplicate)
	b.lookAgain(worker)
	b.never("the ambiguous email leaves by the fallback", func() bool { return b.status(ambiguous) != "pending" })
	b.setState("tx", breakerProbable)
	b.lookAgain(worker)
	b.eventually("the provider takes it", func() bool { return b.status(ambiguous) == "sent" })
	assert.Len(t, b.transactional.received(), 3)
	assert.Len(t, backup.received(), 1)
	b.requireConsistent()
}

// Requirements: SEND-098, SEND-129.
func TestChainChangeDuringBuildReturnsTheEmailToTheQueue(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	id := b.send(order("ada@example.test", ""))
	checking := newBarrier(t, "the last check")
	sending.SetAttemptHooks(&sending.AttemptHooks{BeforeAuthorize: checking.hook})
	claim := b.claimOrder()
	attempt := inBackground(t, "the attempt", func() { b.run(claim) })
	checking.wait()
	b.change(func(w *domain.Workspace) { w.Settings.TransactionalEmailProviderID = "mkt" })
	checking.open()
	attempt()
	assert.Empty(t, b.transactional.received())
	assert.Equal(t, "retry place 0 attempts 0 pinned - for -", b.request(id))
	assert.Equal(t, 1, queryInt(t, b.db, `SELECT count(*) FROM send_requests WHERE eligible_at <= clock_timestamp()`))

	b.start(sending.WorkerConfig{})
	b.eventually("the new chain sends it", func() bool { return b.status(id) == "sent" })
	assert.Len(t, b.marketing.received(), 1)
	assert.Empty(t, b.transactional.received())
	b.requireConsistent()
}

// Requirements: SEND-095.
func TestReorderedChainKeepsPinnedEmails(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	backup := b.addFallback("backup", domain.SendRoleTransactional)
	ambiguous := b.ambiguousOrder("order-1")
	b.transactional.onMailFrom(func() string { return refusedByTheRelay })
	refused := b.send(order("grace@example.test", ""))
	mustExec(t, b.db, `UPDATE send_requests SET eligible_at = clock_timestamp() + INTERVAL '1 hour' WHERE id = $1`, ambiguous)
	b.run(b.claimFrom("tx", "tx", "backup"))
	require.Equal(t, "retry place 1 attempts 1 pinned - for transient_error", b.request(refused))
	b.transactional.onMailFrom(nil)

	b.change(func(w *domain.Workspace) {
		w.Settings.TransactionalEmailProviderID, w.Settings.TransactionalFallbackIDs = "backup", []string{"tx"}
	})
	b.makeDue()
	b.start(sending.WorkerConfig{})
	b.eventually("both leave", func() bool { return b.requests() == 0 })
	assert.Equal(t, "sent", b.status(ambiguous))
	assert.Equal(t, "sent", b.status(refused))
	assert.Equal(t, "tx", queryString(t, b.db, `SELECT integration_id FROM message_history WHERE id = $1`, ambiguous))
	assert.Len(t, slices.Concat(b.transactional.received(), backup.received()), 3, "one lost answer, then one email each")
	b.requireConsistent()

	// A place the chain no longer has is its first one.
	alone := b.send(order("alan@example.test", ""))
	mustExec(t, b.db, `UPDATE send_requests SET chain_link_index = 3 WHERE id = $1`, alone)
	b.eventually("the email of a missing place leaves", func() bool { return b.status(alone) == "sent" })
	assert.Equal(t, "backup", queryString(t, b.db, `SELECT integration_id FROM message_history WHERE id = $1`, alone))
}

// claimFrom takes the next transactional request for one integration of a chain that is all
// available.
func (b *sendingBench) claimFrom(integrationID string, chain ...string) domain.SendClaim {
	b.t.Helper()
	place := slices.Index(chain, integrationID)
	require.GreaterOrEqual(b.t, place, 0)
	claims, err := b.repo.Claim(context.Background(), b.id, domain.SendClaimQuery{IntegrationID: integrationID, Limit: 1, CountedLimit: 1, Chains: map[domain.SendRole]domain.SendChainClaim{
		domain.SendRoleTransactional: {Length: len(chain), Place: place, Starts: []int{place}},
	}}, grantAll)
	require.NoError(b.t, err)
	require.Len(b.t, claims, 1)
	return claims[0]
}

func TestMissingChainIsReadAgainBeforeFailing(t *testing.T) {
	for name, setMeanwhile := range map[string]bool{"set meanwhile": true, "still missing": false} {
		t.Run(name, func(t *testing.T) {
			b := newSendingBench(t)
			b.addNotification("order")
			id := b.send(order("ada@example.test", ""))
			claims, err := b.repo.ClaimWithoutIntegration(context.Background(), b.id, []string{"tx", "mkt"}, []domain.SendRole{domain.SendRoleTransactional}, 5)
			require.NoError(t, err)
			require.Len(t, claims, 1)
			if !setMeanwhile {
				b.change(func(w *domain.Workspace) { w.Settings.TransactionalEmailProviderID = "" })
				b.run(claims[0])
				assert.Equal(t, "failed:integration_deleted", b.status(id))
				b.requireConsistent()
				return
			}
			b.run(claims[0])
			assert.Equal(t, "retry place 0 attempts 0 pinned - for -", b.request(id))
			assert.Empty(t, b.transactional.received())
			b.start(sending.WorkerConfig{})
			b.eventually("the email leaves", func() bool { return b.status(id) == "sent" })
			b.requireConsistent()
		})
	}
}

// Requirements: SEND-006, SEND-098.
func TestIntegrationDisabledDuringBuildDoesNotSend(t *testing.T) {
	for name, route := range map[string]string{
		"chain":  `UPDATE send_requests SET status = status`,
		"pinned": `UPDATE send_requests SET pinned_integration_id = 'tx'`,
		"forced": `UPDATE send_requests SET forced_integration_id = 'tx'`,
	} {
		t.Run(name, func(t *testing.T) {
			b := newSendingBench(t)
			b.addNotification("order")
			id := b.send(order("ada@example.test", ""))
			mustExec(t, b.db, route)
			checking := newBarrier(t, "the last check")
			sending.SetAttemptHooks(&sending.AttemptHooks{BeforeAuthorize: checking.hook})
			claim := b.claimOrder()
			attempt := inBackground(t, "the attempt", func() { b.run(claim) })
			checking.wait()
			b.disable("tx", true)
			checking.open()
			attempt()
			assert.Empty(t, b.transactional.received())
			assert.Contains(t, b.request(id), "retry place 0 attempts 0")
			assert.Contains(t, b.request(id), "for integration_disabled")

			worker := b.start(sending.WorkerConfig{})
			b.never("the email leaves by a disabled integration", func() bool { return b.status(id) != "pending" || len(b.transactional.received()) > 0 })
			b.disable("tx", false)
			b.lookAgain(worker)
			b.eventually("the integration is back", func() bool { return b.status(id) == "sent" })
			b.requireConsistent()
		})
	}
}

// Requirements: SEND-002, SEND-034, SEND-036.
func TestDisabledIntegrationKeepsItsEmails(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	b.disable("tx", true)
	chain := b.send(order("ada@example.test", ""))
	pinned := b.send(order("grace@example.test", ""))
	mustExec(t, b.db, `UPDATE send_requests SET status = 'retry', attempts = 1, pinned_integration_id = 'tx' WHERE id = $1`, pinned)
	forced := b.send(order("alan@example.test", ""))
	mustExec(t, b.db, `UPDATE send_requests SET forced_integration_id = 'tx' WHERE id = $1`, forced)
	late := b.send(order("late@example.test", ""))
	mustExec(t, b.db, `UPDATE send_requests SET expires_at = clock_timestamp() + INTERVAL '1 second' WHERE id = $1`, late)
	worker := b.start(sending.WorkerConfig{SweepInterval: 50 * time.Millisecond})
	b.eventually("the one that is late expires", func() bool { return b.status(late) == "expired:expired" })
	for _, id := range []string{chain, pinned, forced} {
		assert.Equal(t, "pending", b.status(id))
	}
	assert.Empty(t, b.transactional.received())

	// A fallback only serves the one that is free to leave by it.
	backup := b.addFallback("backup", domain.SendRoleTransactional)
	b.lookAgain(worker)
	b.eventually("the fallback serves it", func() bool { return b.status(chain) == "sent" })
	assert.Len(t, backup.received(), 1)
	assert.Equal(t, 2, b.requests())
	b.disable("tx", false)
	b.lookAgain(worker)
	b.eventually("the others leave", func() bool { return b.requests() == 0 })
	assert.Len(t, b.transactional.received(), 2)
	b.requireConsistent()
}

// Requirements: SEND-036.
func TestDeadAttemptOfADisabledIntegrationLetsTheWorkspaceRest(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	id := b.send(order("ada@example.test", ""))
	b.claimOrder()
	b.endLease(id)
	mustExec(t, b.db, `UPDATE send_requests SET pinned_integration_id = 'tx' WHERE id = $1`, id)
	b.disable("tx", true)
	worker := b.start(sending.WorkerConfig{})
	due := func() bool {
		found, err := b.index.DueWorkspaces(context.Background(), time.Hour)
		require.NoError(t, err)
		return len(found) > 0
	}
	b.eventually("the workspace is left alone", func() bool { return !due() })
	b.never("it is visited again and again", due)
	assert.Equal(t, "pending", b.status(id))

	b.disable("tx", false)
	b.lookAgain(worker)
	b.eventually("the email leaves", func() bool { return b.status(id) == "sent" })
	b.requireConsistent()
}

// Requirements: SEND-036.
func TestRoleWithoutChainFailsItsEmails(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	id := b.send(order("ada@example.test", ""))
	forced := b.send(order("grace@example.test", ""))
	mustExec(t, b.db, `UPDATE send_requests SET forced_integration_id = 'mkt' WHERE id = $1`, forced)
	b.change(func(w *domain.Workspace) { w.Settings.TransactionalEmailProviderID = "" })
	b.start(sending.WorkerConfig{})
	b.eventually("the email fails", func() bool { return b.status(id) == "failed:integration_deleted" })
	b.eventually("the one that has an integration leaves", func() bool { return b.status(forced) == "sent" })
	assert.Len(t, b.marketing.received(), 1)

	b.change(func(w *domain.Workspace) { w.Settings.TransactionalEmailProviderID = "tx" })
	_, err := b.admission.Relaunch(context.Background(), b.id, id)
	require.NoError(t, err)
	b.eventually("the relaunched email leaves", func() bool { return b.status(id) == "sent" })
	b.requireConsistent()
}

// Requirements: SEND-037, SEND-097.
func TestFallbackKeepsTheSenderAddress(t *testing.T) {
	const elsewhere = "news@other.test"
	for name, tt := range map[string]struct {
		senders []domain.EmailSender
		pinned  bool
		want    string
	}{
		"known under another name": {senders: []domain.EmailSender{{ID: "main", Email: elsewhere, Name: "Other", IsDefault: true}, {ID: "second", Email: "hello@acme.test", Name: "Acme"}}, want: "sent"},
		"unknown":                  {senders: []domain.EmailSender{{ID: "main", Email: elsewhere, Name: "Other", IsDefault: true}}, want: "failed:sender_removed"},
		"unknown after a lost answer": {senders: []domain.EmailSender{{ID: "main", Email: elsewhere, Name: "Other", IsDefault: true}}, pinned: true,
			want: "failed:sender_removed"},
	} {
		t.Run(name, func(t *testing.T) {
			b := newSendingBench(t)
			b.addNotification("order")
			backup := b.addFallback("backup", domain.SendRoleTransactional)
			b.transactional.onMailFrom(func() string { return refusedByTheRelay })
			id := b.send(order("ada@example.test", ""))
			b.run(b.claimFrom("tx", "tx", "backup"))
			before := 0
			if tt.pinned {
				backup.onMessage(answers(""))
				b.run(b.claimFrom("backup", "tx", "backup"))
				require.Equal(t, "backup", queryString(t, b.db, `SELECT pinned_integration_id FROM send_requests WHERE id = $1`, id))
				backup.onMessage(nil)
				before = 1
			}
			b.integration("backup", func(i *domain.Integration) { i.EmailProvider.Senders = tt.senders })
			b.makeDue()
			b.start(sending.WorkerConfig{})
			b.eventually("the fallback concludes", func() bool { return b.status(id) == tt.want })
			messages := backup.received()[before:]
			if tt.want != "sent" {
				assert.Empty(t, messages)
				return
			}
			require.Len(t, messages, 1)
			assert.Contains(t, messages[0].Data, "hello@acme.test")
			assert.False(t, strings.Contains(messages[0].Data, elsewhere))
			b.requireConsistent()
		})
	}
}

// toldOwners counts the alerts. fail, when it is set, is why none could be told.
type toldOwners struct {
	mu    sync.Mutex
	fail  error
	tries int
	told  []domain.SendRole
}

func (o *toldOwners) ChainDown(_ context.Context, _ string, role domain.SendRole) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.tries++
	if o.fail == nil {
		o.told = append(o.told, role)
	}
	return o.fail
}

func (o *toldOwners) set(fail error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.fail = fail
}

func (o *toldOwners) seen() (tries int, told []domain.SendRole) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.tries, slices.Clone(o.told)
}

// downFor makes the outage of a chain older, as time would.
func (b *sendingBench) downFor(role domain.SendRole, minutes int) {
	b.t.Helper()
	b.eventually("the outage is noticed", func() bool {
		return queryInt(b.t, b.db, `WITH aged AS (UPDATE role_chain_state SET chain_down_since = chain_down_since - INTERVAL '1 minute' * $2
			WHERE role = $1 AND chain_down_since IS NOT NULL RETURNING 1) SELECT count(*) FROM aged`, role, minutes) == 1
	})
}

// Requirements: SEND-043, SEND-156.
func TestChainAlertIsSentOncePerOutage(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	owners := &toldOwners{}
	b.owners = owners
	b.setState("tx", breakerOpen)
	b.setState("mkt", breakerOpen)
	tick := sending.NewChainAlerts(b.repo, b.workspaces)
	run := func() bool {
		alerted, err := tick.Run(context.Background(), b.id)
		require.NoError(t, err)
		return alerted
	}
	require.False(t, run(), "an outage that starts tells nobody")
	b.downFor(domain.SendRoleMarketing, 3)
	b.downFor(domain.SendRoleTransactional, 1)
	require.False(t, run(), "nor one that is short for its role")
	b.downFor(domain.SendRoleTransactional, 2)

	// Two servers look at the chain together.
	release := b.holdLock(`SELECT 1 FROM role_chain_state WHERE role = 'transactional' FOR UPDATE`)
	alerted := make(chan bool, 2)
	var servers []func()
	for range 2 {
		servers = append(servers, inBackground(t, "a sweep", func() {
			asked, err := tick.Run(context.Background(), b.id)
			assert.NoError(t, err)
			alerted <- asked
		}))
	}
	b.waitForLockWaiters(2)
	release()
	for _, wait := range servers {
		wait()
	}
	assert.NotEqual(t, <-alerted, <-alerted, "only one asks for the alert")

	// The breaker opens again after each test, and the outage goes on.
	b.transactional.onMailFrom(func() string { return refusedByTheRelay })
	b.send(order("ada@example.test", ""))
	worker := b.start(sending.WorkerConfig{SweepInterval: 20 * time.Millisecond})
	b.eventually("the owners are told", func() bool { _, told := owners.seen(); return len(told) == 1 })
	for range 2 {
		b.setState("tx", breakerProbable)
		b.makeDue()
		b.lookAgain(worker)
		b.eventually("the test fails", func() bool {
			return queryInt(t, b.db, `SELECT count(*) FROM integration_state WHERE integration_id = 'tx' AND cb_state = 'open' AND cb_open_until > clock_timestamp()`) == 1
		})
	}
	_, told := owners.seen()
	assert.Equal(t, []domain.SendRole{domain.SendRoleTransactional}, told)

	// The integration works again, then stops again.
	b.transactional.onMailFrom(nil)
	b.setState("tx", breakerProbable)
	b.makeDue()
	b.lookAgain(worker)
	b.eventually("the outage ends", func() bool {
		return b.breaker("tx") == "closed 0" && queryInt(t, b.db, `SELECT count(*) FROM role_chain_state WHERE role = 'transactional' AND chain_down_since IS NULL AND chain_down_alerted_at IS NULL`) == 1
	})
	b.setState("tx", breakerOpen)
	b.lookAgain(worker)
	b.downFor(domain.SendRoleTransactional, 2)
	b.lookAgain(worker)
	b.eventually("another outage, another alert", func() bool { _, told := owners.seen(); return len(told) == 2 })
	b.requireConsistent()
}

// Requirements: SEND-043, SEND-053.
func TestChainAlertAloneIsDelivered(t *testing.T) {
	outage := func(t *testing.T, owners *toldOwners) *sendingBench {
		b := newSendingBench(t)
		b.owners = owners
		b.setState("tx", breakerOpen)
		mustExec(t, b.db, `INSERT INTO role_chain_state (role, chain_down_since) VALUES ('transactional', clock_timestamp() - INTERVAL '3 minutes')`)
		return b
	}
	t.Run("once an owner can be told", func(t *testing.T) {
		owners := &toldOwners{fail: errors.New("no owner could be told")}
		b := outage(t, owners)
		worker := b.start(sending.WorkerConfig{})
		b.eventually("nobody can be told", func() bool { tries, _ := owners.seen(); return tries == 1 && b.effectsLeft() == 1 })
		b.eventually("it waits", func() bool {
			return queryInt(t, b.db, `SELECT count(*) FROM outbox WHERE lease_until IS NULL AND due_at > clock_timestamp()`) == 1
		})
		owners.set(nil)
		b.effectsDue()
		b.lookAgain(worker)
		b.eventually("an owner is told", func() bool { return b.effectsLeft() == 0 })
		_, told := owners.seen()
		assert.Equal(t, []domain.SendRole{domain.SendRoleTransactional}, told)
	})
	t.Run("not when the outage is over", func(t *testing.T) {
		owners := &toldOwners{}
		b := outage(t, owners)
		_, err := sending.NewChainAlerts(b.repo, b.workspaces).Run(context.Background(), b.id)
		require.NoError(t, err)
		require.Equal(t, 1, b.effectsLeft())
		b.setState("tx", `cb_state = 'closed', cb_consecutive_failures = 0`)
		_, err = sending.NewChainAlerts(b.repo, b.workspaces).Run(context.Background(), b.id)
		require.NoError(t, err)
		b.applyEffects()
		tries, _ := owners.seen()
		assert.Zero(t, tries)
		assert.Zero(t, b.effectsLeft())
	})
}
