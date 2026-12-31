//go:build integration

package integration

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/repository"
	"github.com/Notifuse/notifuse/internal/service/sending"
)

// automatic is an A/B test whose winner the engine chooses, an hour after its last email.
func automatic(percent int) domain.BroadcastTestSettings {
	test := twoVariations(percent)
	test.AutoSendWinner, test.AutoSendWinnerMetric = true, domain.TestWinnerMetricOpenRate
	return test
}

// sample sends the emails of the test of a broadcast, until the broadcast waits for its winner.
func (b *sendingBench) sample(id string) {
	b.t.Helper()
	require.NoError(b.t, b.index.WorkAdded(context.Background(), b.id, domain.SendRoleMarketing))
	worker := b.newServer(sending.WorkerConfig{})
	require.NoError(b.t, worker.Start(context.Background()))
	defer worker.Stop()
	b.eventually("the test waits for its winner", func() bool {
		b.broadcastsDue()
		b.makeDue()
		return b.broadcastField(id, "ab_phase") == "waiting_winner"
	})
}

// testStarted moves back the time the emails of the test were sent.
func (b *sendingBench) testStarted(ago string) {
	b.t.Helper()
	mustExec(b.t, b.db, `UPDATE broadcasts SET test_sent_at = clock_timestamp() - $1::interval`, ago)
}

// openEmailsOf marks emails of a variation as opened.
func (b *sendingBench) openEmailsOf(templateID string, count int) {
	b.t.Helper()
	mustExec(b.t, b.db, `UPDATE message_history SET opened_at = now() WHERE id IN (SELECT id FROM message_history WHERE template_id = $1 AND status = 'sent' ORDER BY id LIMIT $2)`, templateID, count)
}

// receivedWith counts the emails a relay took whose text starts with a word.
func receivedWith(relay *sendingRelay, word string) int {
	count := 0
	for _, message := range relay.received() {
		if strings.Contains(message.Data, word+" Reader") {
			count++
		}
	}
	return count
}

// Requirements: SEND-017, SEND-064, SEND-066, SEND-070, SEND-075, SEND-077.
func TestBroadcastManualWinnerDuringTheEvaluationIsKept(t *testing.T) {
	ctx := context.Background()
	t.Run("two choices at once", func(t *testing.T) {
		b := newBroadcastBench(t)
		id := b.created(10, testBroadcast{test: twoVariations(40)})
		b.sample(id)
		release := b.holdLock(`SELECT 1 FROM broadcasts FOR UPDATE`)
		answers := make([]error, 2)
		var waits []func()
		for i, template := range []string{"letter", "other"} {
			waits = append(waits, inBackground(t, "a choice", func() { answers[i] = b.control.ChooseWinner(ctx, b.id, id, template) }))
		}
		b.waitForLockWaiters(2)
		release()
		for _, wait := range waits {
			wait()
		}
		kept := b.broadcastField(id, "winning_template")
		for i, template := range []string{"letter", "other"} {
			if template == kept {
				assert.NoError(t, answers[i])
				assert.NoError(t, b.control.ChooseWinner(ctx, b.id, id, template), "asking for it again changes nothing")
				continue
			}
			var refused *domain.ErrBroadcastActionRefused
			require.ErrorAs(t, answers[i], &refused)
			assert.Equal(t, domain.BroadcastRefusalWinnerChosen, refused.Reason)
		}
		b.finishBroadcast(id)
		assert.Len(t, b.marketing.received(), 10)
		assert.Equal(t, 6, queryInt(t, b.db, `SELECT count(*) FROM broadcast_recipients r JOIN message_history m ON m.id = r.request_id WHERE NOT r.is_ab_sample AND m.template_id = $1`, kept))
	})
	t.Run("while emails of the test are created", func(t *testing.T) {
		b := newBroadcastBench(t)
		id := b.started(10, testBroadcast{test: twoVariations(40)})
		reading := newBarrier(t, "the run has the recipients of the test")
		hookBroadcasts(t, repository.SendingHooks{BeforeBroadcastLock: reading.hook})
		wait := b.moveInBackground()
		reading.wait()
		require.NoError(t, b.control.ChooseWinner(ctx, b.id, id, "other"))
		reading.open()
		wait()
		assert.Equal(t, []string{"2 other"}, queryStrings(t, b.db, `SELECT DISTINCT ab_variation_index || ' ' || template_id FROM send_requests`), "every email is the one that was chosen")
		b.failEverything(id)
		require.NoError(t, b.control.Relaunch(ctx, b.id, id))
		b.finishBroadcast(id)
		assert.Equal(t, []string{"other sent"}, queryStrings(t, b.db, `SELECT DISTINCT template_id || ' ' || status FROM message_history`), "a relaunch keeps the variation")
	})
	t.Run("a failed email of the test keeps its variation", func(t *testing.T) {
		b := newBroadcastBench(t)
		id := b.created(10, testBroadcast{test: twoVariations(40)})
		b.marketing.onMessage(answers("550 5.7.1 no"))
		b.sample(id)
		b.marketing.onMessage(nil)
		require.NoError(t, b.control.ChooseWinner(ctx, b.id, id, "other"))
		b.finishBroadcast(id)
		require.NoError(t, b.control.Relaunch(ctx, b.id, id))
		b.finishBroadcast(id)
		assert.Equal(t, []string{"letter sent 2", "other sent 8"}, queryStrings(t, b.db, `SELECT template_id || ' ' || status || ' ' || count(*) FROM message_history GROUP BY template_id, status ORDER BY 1`))
	})
	t.Run("the winner is automatic", func(t *testing.T) {
		b := newBroadcastBench(t)
		id := b.created(10, testBroadcast{test: automatic(40)})
		var refused *domain.ErrBroadcastActionRefused
		require.ErrorAs(t, b.control.ChooseWinner(ctx, b.id, id, "other"), &refused)
		assert.Equal(t, domain.BroadcastRefusalAutomaticWinner, refused.Reason)
	})
	t.Run("an old run evaluates", func(t *testing.T) {
		b := newBroadcastBench(t)
		id := b.created(10, testBroadcast{test: automatic(40)})
		b.sample(id)
		b.testStarted("2 hours")
		evaluated := newBarrier(t, "the winner is about to be written")
		hookBroadcasts(t, repository.SendingHooks{BeforeBroadcastLock: evaluated.hook})
		wait := b.moveInBackground()
		evaluated.wait()
		require.NoError(t, b.control.Pause(ctx, b.id, id))
		manual := twoVariations(40)
		require.Error(t, b.control.Edit(ctx, b.id, id, sending.BroadcastEdit{Test: &manual}), "how the winner is chosen is fixed at the departure")
		require.NoError(t, b.control.Resume(ctx, b.id, id))
		mustExec(t, b.db, `UPDATE broadcasts SET next_due_at = clock_timestamp() + INTERVAL '1 hour'`) // no other run evaluates
		evaluated.open()
		wait()
		assert.Equal(t, "", b.broadcastField(id, "winning_template"), "the old run wrote nothing")
		b.finishBroadcast(id)
		assert.Len(t, b.marketing.received(), 10)
	})
}

// Requirements: SEND-017, SEND-077, SEND-078.
func TestBroadcastWinnerWaitsForTheTestWithoutItsPauses(t *testing.T) {
	ctx := context.Background()
	t.Run("a pause does not count", func(t *testing.T) {
		b := newBroadcastBench(t)
		id := b.created(20, testBroadcast{test: automatic(40)})
		b.sample(id)
		b.openEmailsOf("other", 3)
		b.openEmailsOf("letter", 1)
		b.testStarted("50 minutes")
		require.NoError(t, b.control.Pause(ctx, b.id, id))
		mustExec(t, b.db, `UPDATE broadcasts SET paused_at = paused_at - INTERVAL '40 minutes', test_sent_at = test_sent_at - INTERVAL '40 minutes'`)
		require.NoError(t, b.control.Resume(ctx, b.id, id))
		b.moveBroadcasts()
		assert.Equal(t, "waiting_winner", b.broadcastField(id, "ab_phase"), "the test had less than its hour")
		assert.Equal(t, "true", b.broadcastField(id, "next_due_at IS NOT NULL"))
		mustExec(t, b.db, `UPDATE broadcasts SET test_sent_at = test_sent_at - INTERVAL '15 minutes'`)
		b.moveBroadcasts()
		assert.Equal(t, "other automatic", b.broadcastField(id, "winning_template || ' ' || winner_selection_origin"))
		b.finishBroadcast(id)
		assert.Equal(t, 16, receivedWith(b.marketing, "Other"))
		assert.Equal(t, 4, receivedWith(b.marketing, "Hello"))
	})
	t.Run("a refused variation does not win", func(t *testing.T) {
		b := newBroadcastBench(t)
		id := b.created(20, testBroadcast{test: automatic(40)})
		b.marketing.onMessage(func(message relayMessage) string {
			if strings.Contains(message.Data, "Other Reader") {
				return "550 5.7.1 no"
			}
			return "250 queued"
		})
		b.sample(id)
		mustExec(t, b.db, `UPDATE message_history SET opened_at = now() WHERE template_id = 'other'`)
		b.openEmailsOf("letter", 1)
		b.testStarted("2 hours")
		b.moveBroadcasts()
		assert.Equal(t, "letter automatic", b.broadcastField(id, "winning_template || ' ' || winner_selection_origin"))
	})
	t.Run("nothing can be compared", func(t *testing.T) {
		b := newBroadcastBench(t)
		id := b.created(20, testBroadcast{test: automatic(40)})
		b.marketing.onMessage(answers("550 5.7.1 no"))
		b.sample(id)
		b.testStarted("2 hours")
		b.moveBroadcasts()
		assert.Equal(t, "letter automatic_fallback_first", b.broadcastField(id, "winning_template || ' ' || winner_selection_origin"))
	})
}

// Requirements: SEND-017.
func TestBroadcastSampleOfEveryoneFinishesWithoutAWinner(t *testing.T) {
	for name, test := range map[string]domain.BroadcastTestSettings{"manual": twoVariations(100), "automatic": automatic(100)} {
		t.Run(name, func(t *testing.T) {
			b := newBroadcastBench(t)
			ctx := context.Background()
			id := b.created(6, testBroadcast{test: test})
			b.failEverything(id)
			assert.Equal(t, "", b.broadcastField(id, "winning_template"))
			require.NoError(t, b.control.Relaunch(ctx, b.id, id))
			b.finishBroadcast(id)
			assert.Equal(t, []string{"letter sent 3", "other sent 3"}, queryStrings(t, b.db, `SELECT template_id || ' ' || status || ' ' || count(*) FROM message_history GROUP BY template_id, status ORDER BY 1`))
			assert.Equal(t, "", b.broadcastField(id, "winning_template"))
			b.requireConsistent()
		})
	}
}

// Requirements: SEND-075.
func TestBroadcastEditedWinnerKeepsItsVariation(t *testing.T) {
	b := newBroadcastBench(t)
	ctx := context.Background()
	b.addTemplate("fixed", domain.TemplateCategoryMarketing, `Fixed {{ contact.first_name }}`)
	id := b.created(10, testBroadcast{test: twoVariations(40)})
	b.sample(id)
	require.NoError(t, b.control.ChooseWinner(ctx, b.id, id, "other"))
	require.NoError(t, b.control.Pause(ctx, b.id, id))
	test := twoVariations(40)
	test.Variations = slices.Clone(test.Variations)
	test.Variations[1].TemplateID = "fixed"
	require.NoError(t, b.control.Edit(ctx, b.id, id, sending.BroadcastEdit{Test: &test}))
	require.NoError(t, b.control.Resume(ctx, b.id, id))
	b.finishBroadcast(id)
	assert.Equal(t, "fixed", b.broadcastField(id, "winning_template"))
	assert.Equal(t, 6, receivedWith(b.marketing, "Fixed"))
	assert.Equal(t, 2, receivedWith(b.marketing, "Other"))
}

// Requirements: SEND-012, SEND-066.
func TestBroadcastWithAnOpenEmailDoesNotEnd(t *testing.T) {
	ctx := context.Background()
	b := newBroadcastBench(t)
	id := b.created(2, testBroadcast{})
	require.Equal(t, 2, b.requests())
	b.broadcastsDue()
	run := b.hold()
	ends := func() bool {
		done, err := b.repo.FinishBroadcast(ctx, b.id, run, nil, func(domain.BroadcastState) bool { return true })
		require.NoError(t, err)
		return done
	}
	assert.False(t, ends())
	assert.Equal(t, "processing", b.broadcastField(id, "status"))
	assert.Zero(t, b.ends(id))
	mustExec(t, b.db, `DELETE FROM send_requests`)
	assert.True(t, ends())
	assert.Equal(t, 1, b.ends(id))
}

// Requirements: SEND-078.
func TestBroadcastSampleWithAnOpenEmailDoesNotEnd(t *testing.T) {
	ctx := context.Background()
	b := newBroadcastBench(t)
	id := b.created(4, testBroadcast{test: twoVariations(50)})
	require.Equal(t, 2, b.requests())
	require.Equal(t, 0, queryInt(t, b.db, `SELECT count(*) FROM broadcast_recipients WHERE is_ab_sample AND status = 'pending'`))
	b.broadcastsDue()
	run := b.hold()
	ends := func() bool {
		done, err := b.repo.EndBroadcastSample(ctx, b.id, run, func(domain.BroadcastState) bool { return true })
		require.NoError(t, err)
		return done
	}
	assert.False(t, ends())
	assert.Equal(t, "testing", b.broadcastField(id, "ab_phase"))
	mustExec(t, b.db, `DELETE FROM send_requests`)
	assert.True(t, ends())
}

// Requirements: SEND-011, SEND-012, SEND-066, SEND-077.
func TestBroadcastSevenDaysEndTheBroadcastAndKeepTheRest(t *testing.T) {
	ctx := context.Background()
	late := func(b *sendingBench) {
		mustExec(b.t, b.db, `UPDATE broadcasts SET started_at = started_at - INTERVAL '7 days'`)
	}
	for name, tt := range map[string]struct {
		test domain.BroadcastTestSettings
		// before is what happened when the time is over.
		before func(*sendingBench, string)
		unsent int
		// sent is how many emails the relaunch leaves sent, the rest waiting for a winner.
		sent int
	}{
		"nothing was created":  {domain.BroadcastTestSettings{}, func(*sendingBench, string) {}, 10, 10},
		"during the test":      {twoVariations(40), func(*sendingBench, string) {}, 10, 4},
		"waiting for a winner": {twoVariations(40), func(b *sendingBench, id string) { b.sample(id) }, 6, 4},
		"while the winner leaves": {twoVariations(40), func(b *sendingBench, id string) {
			b.sample(id)
			require.NoError(b.t, b.control.ChooseWinner(ctx, b.id, id, "other"))
		}, 6, 10},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBroadcastBench(t)
			id := b.started(10, testBroadcast{test: tt.test})
			tt.before(b, id)
			late(b)
			b.finishBroadcast(id)
			assert.Equal(t, "processed", b.broadcastField(id, "status"))
			assert.Equal(t, tt.unsent, queryInt(t, b.db, `SELECT settled_expired_count FROM broadcasts`))
			assert.Len(t, b.marketing.received(), 10-tt.unsent)
			assert.Equal(t, "true", b.broadcastField(id, "deadline_reached_at IS NOT NULL"))

			require.NoError(t, b.control.Relaunch(ctx, b.id, id))
			if tt.sent < 10 {
				b.sample(id)
				assert.Len(t, b.marketing.received(), tt.sent)
				require.NoError(t, b.control.ChooseWinner(ctx, b.id, id, "letter"))
			}
			b.finishBroadcast(id)
			assert.Len(t, b.marketing.received(), 10)
			assert.Equal(t, 0, queryInt(t, b.db, `SELECT settled_expired_count FROM broadcasts`))
			assert.Equal(t, 2, queryInt(t, b.db, `SELECT closure_seq FROM broadcasts`))
			assert.Equal(t, []string{"broadcast:" + id + ":finished:1", "broadcast:" + id + ":finished:2"},
				queryStrings(t, b.db, `SELECT idempotency_key FROM outbox WHERE kind = 'broadcast_finished_webhook' ORDER BY 1`), "each end is told once")
			b.requireConsistent()
		})
	}
}

// slowPause is a store that stops before a run pauses its broadcast.
type slowPause struct {
	sending.BroadcastStore
	*barrier
}

func (s slowPause) PauseBroadcastRun(ctx context.Context, workspaceID string, run domain.BroadcastRun, cause domain.BroadcastPauseCause) error {
	s.hold()
	return s.BroadcastStore.PauseBroadcastRun(ctx, workspaceID, run, cause)
}

// Requirements: SEND-019, SEND-021, SEND-064, SEND-080, SEND-099, SEND-120.
func TestBroadcastMonthlyCapPausesOnlyWhenTheWholeChainIsReached(t *testing.T) {
	ctx := context.Background()
	month := func(b *sendingBench, integrationID string, sent int) {
		b.t.Helper()
		mustExec(b.t, b.db, `INSERT INTO integration_cap_buckets (integration_id, bucket_start, counted_sends) VALUES ($1, date_trunc('month', clock_timestamp(), 'UTC'), $2)`, integrationID, sent)
	}
	for name, tt := range map[string]struct {
		set    func(*sendingBench)
		paused bool
	}{
		"both reached": {func(b *sendingBench) {
			b.setCaps("mkt", 0, 5)
			b.setCaps("spare", 0, 5)
			month(b, "mkt", 5)
			month(b, "spare", 5)
		}, true},
		"one reached": {func(b *sendingBench) {
			b.setCaps("mkt", 0, 5)
			b.setCaps("spare", 0, 5)
			month(b, "mkt", 5)
			month(b, "spare", 4)
		}, false},
		"one disabled, one reached": {func(b *sendingBench) {
			b.setCaps("mkt", 0, 5)
			month(b, "mkt", 5)
			b.disable("spare", true)
		}, true},
		"all disabled": {func(b *sendingBench) {
			for _, id := range []string{"mkt", "spare"} {
				b.integration(id, func(i *domain.Integration) { i.Sending = &domain.IntegrationSending{Disabled: true, CapMonth: 5} })
				month(b, id, 5)
			}
		}, false},
		"one reached, one failing": {func(b *sendingBench) {
			b.setCaps("mkt", 0, 5)
			month(b, "mkt", 5)
			b.setState("spare", breakerOpen)
		}, false},
		"one reached for the month, one for the day": {func(b *sendingBench) {
			b.setCaps("mkt", 0, 5)
			b.setCaps("spare", 5, 0)
			month(b, "mkt", 5)
			mustExec(b.t, b.db, `INSERT INTO integration_cap_buckets (integration_id, bucket_start, counted_sends) VALUES ('spare', date_trunc('hour', clock_timestamp(), 'UTC'), 5)`)
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBroadcastBench(t)
			b.addFallback("spare", domain.SendRoleMarketing)
			id := b.started(3, testBroadcast{})
			tt.set(b)
			b.moveBroadcasts()
			want := "processing "
			if tt.paused {
				want = "paused monthly_cap"
			}
			assert.Equal(t, want, b.broadcastField(id, "status || ' ' || COALESCE(pause_cause, '')"))
		})
	}
	t.Run("the last email leaves while the pause is written", func(t *testing.T) {
		b := newBroadcastBench(t)
		id := b.created(1, testBroadcast{})
		b.setCaps("mkt", 0, 5)
		month(b, "mkt", 5)
		pausing := newBarrier(t, "the cap was read as reached")
		runs := b.broadcasts
		b.broadcasts = sending.NewBroadcasts(slowPause{b.repo, pausing}, b.workspaces, b.log, sending.BroadcastConfig{})
		wait := b.moveInBackground()
		pausing.wait()
		mustExec(t, b.db, `UPDATE message_history SET status = 'sent', sent_at = now()`)
		mustExec(t, b.db, `DELETE FROM send_requests`)
		pausing.open()
		wait()
		assert.Equal(t, "processing", b.broadcastField(id, "status"), "nothing is left to pause")
		b.broadcasts = runs
		b.moveBroadcasts()
		assert.Equal(t, "processed", b.broadcastField(id, "status"))
		assert.Equal(t, 1, b.ends(id))
	})
	t.Run("the cap is raised while the pause is written", func(t *testing.T) {
		b := newBroadcastBench(t)
		id := b.started(3, testBroadcast{})
		b.setCaps("mkt", 0, 5)
		month(b, "mkt", 5)
		pausing := newBarrier(t, "the cap was read as reached")
		runs := b.broadcasts
		b.broadcasts = sending.NewBroadcasts(slowPause{b.repo, pausing}, b.workspaces, b.log, sending.BroadcastConfig{})
		wait := b.moveInBackground()
		pausing.wait()
		b.setCaps("mkt", 0, 50)
		pausing.open()
		wait()
		b.broadcasts = runs
		assert.Equal(t, "paused monthly_cap", b.broadcastField(id, "status || ' ' || pause_cause"), "it is late by one pass, and says why")
		require.NoError(t, b.control.Resume(ctx, b.id, id))
		b.finishBroadcast(id)
		assert.Len(t, b.marketing.received(), 3)
	})
	t.Run("its user paused and resumed it meanwhile", func(t *testing.T) {
		b := newBroadcastBench(t)
		id := b.started(3, testBroadcast{})
		b.setCaps("mkt", 0, 5)
		month(b, "mkt", 5)
		pausing := newBarrier(t, "the cap was read as reached")
		runs := b.broadcasts
		b.broadcasts = sending.NewBroadcasts(slowPause{b.repo, pausing}, b.workspaces, b.log, sending.BroadcastConfig{})
		wait := b.moveInBackground()
		pausing.wait()
		b.setCaps("mkt", 0, 50)
		require.NoError(t, b.control.Pause(ctx, b.id, id))
		require.NoError(t, b.control.Resume(ctx, b.id, id))
		pausing.open()
		wait()
		b.broadcasts = runs
		assert.Equal(t, "processing", b.broadcastField(id, "status"))
	})
}
