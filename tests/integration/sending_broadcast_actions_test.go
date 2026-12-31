//go:build integration

package integration

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/repository"
	"github.com/Notifuse/notifuse/internal/service/sending"
	"github.com/Notifuse/notifuse/internal/service/sending/decision"
)

// posedBroadcast is a state a broadcast can be in, written in SQL. Its audience is four readers, the first
// two being the sample when it has a test.
type posedBroadcast struct {
	status domain.BroadcastStatus
	phase  domain.BroadcastABPhase
	copied bool
	// emails are the statuses of those that were created, in the order of the recipients: "queued", "paused",
	// "held" by an attempt, "dead" with its attempt, or the outcome of an email that has one.
	emails    []string
	announced bool
	// running tells that a run holds it, and undated that it has no date to start at.
	running, undated bool
}

func (p posedBroadcast) String() string {
	return fmt.Sprintf("%s %s copied=%t %v announced=%t running=%t undated=%t", p.status, p.phase, p.copied, p.emails, p.announced, p.running, p.undated)
}

func (p posedBroadcast) has(emails ...string) bool {
	for _, one := range p.emails {
		for _, wanted := range emails {
			if one == wanted {
				return true
			}
		}
	}
	return false
}

// standing is what the rules must know of it.
func (p posedBroadcast) standing() domain.BroadcastStanding {
	return domain.BroadcastStanding{
		Status: p.status, Phase: p.phase, Copied: p.copied, HasEmails: len(p.emails) > 0, Announced: p.announced, Running: p.running, Leaving: p.has("held"),
		Dated:      p.status != domain.BroadcastStatusDraft && !p.undated,
		Unfinished: p.copied && (len(p.emails) < 4 || p.has("failed", "expired")),
	}
}

func posedBroadcasts() []posedBroadcast {
	var all []posedBroadcast
	add := func(one posedBroadcast) { all = append(all, one) }
	none := domain.BroadcastABPhaseNone
	add(posedBroadcast{status: domain.BroadcastStatusDraft, phase: none})
	for _, running := range []bool{false, true} {
		add(posedBroadcast{status: domain.BroadcastStatusScheduled, phase: none, running: running})
	}
	add(posedBroadcast{status: domain.BroadcastStatusPaused, phase: none})
	add(posedBroadcast{status: domain.BroadcastStatusPaused, phase: none, undated: true})
	add(posedBroadcast{status: domain.BroadcastStatusFailed, phase: none})
	add(posedBroadcast{status: domain.BroadcastStatusCancelled, phase: none})
	add(posedBroadcast{status: domain.BroadcastStatusCancelled, phase: none, announced: true})
	sent := []string{"sent", "sent"}
	for _, phase := range []domain.BroadcastABPhase{none, domain.BroadcastABPhaseTesting, domain.BroadcastABPhaseWaitingWinner, domain.BroadcastABPhaseSendingWinner} {
		open := [][]string{{"queued", "queued"}, {"queued", "held"}, {"queued", "dead"}, {"failed", "queued"}}
		stopped := [][]string{{"paused", "paused"}, {"paused", "held"}, {"paused", "dead"}, {"queued", "sent"}}
		if phase == domain.BroadcastABPhaseWaitingWinner {
			open, stopped = nil, nil // every email of the test has its outcome
		}
		over := [][]string{append(sent, "sent", "sent"), {"sent", "failed", "expired", "sent"}, sent}
		for _, emails := range append(open, nil, sent) {
			if phase == domain.BroadcastABPhaseWaitingWinner && emails == nil {
				continue
			}
			for _, running := range []bool{false, true} {
				add(posedBroadcast{status: domain.BroadcastStatusProcessing, phase: phase, copied: true, emails: emails, running: running})
			}
		}
		for _, emails := range append(stopped, sent) {
			add(posedBroadcast{status: domain.BroadcastStatusPaused, phase: phase, copied: true, emails: emails})
			add(posedBroadcast{status: domain.BroadcastStatusFailed, phase: phase, copied: true, emails: emails})
		}
		add(posedBroadcast{status: domain.BroadcastStatusPaused, phase: phase, copied: true})
		for _, emails := range append(open, sent) {
			add(posedBroadcast{status: domain.BroadcastStatusCancelled, phase: phase, copied: true, emails: emails})
		}
		add(posedBroadcast{status: domain.BroadcastStatusCancelled, phase: phase, copied: true, emails: sent, announced: true})
		for _, emails := range over {
			add(posedBroadcast{status: domain.BroadcastStatusProcessed, phase: phase, copied: true, emails: emails, announced: true})
		}
	}
	return all
}

func (b *sendingBench) pose(id string, posed posedBroadcast) {
	b.t.Helper()
	test := domain.BroadcastTestSettings{}
	if posed.phase != domain.BroadcastABPhaseNone {
		test = twoVariations(50)
	}
	b.addBroadcast(testBroadcast{id: id, test: test})
	mustExec(b.t, b.db, `UPDATE broadcasts SET status = $2::text, ab_phase = $3::text, copy_state = CASE WHEN $4 THEN 'ready' ELSE 'none' END,
			departure_seq = CASE WHEN $4 THEN 1 ELSE 0 END, audience_total = CASE WHEN $4 THEN 4 ELSE 0 END,
			started_at = CASE WHEN $4 THEN now() - INTERVAL '10 minutes' END, test_sent_at = CASE WHEN $3::text IN ('waiting_winner', 'sending_winner') THEN now() - INTERVAL '5 minutes' END,
			winning_template = CASE WHEN $3::text = 'sending_winner' THEN 'other' END, winner_selection_origin = CASE WHEN $3::text = 'sending_winner' THEN 'manual' END,
			paused_at = CASE WHEN $2::text = 'paused' THEN now() - INTERVAL '1 minute' END, pause_cause = CASE WHEN $2::text = 'paused' THEN 'user_manual' END,
			failed_at = CASE WHEN $2::text = 'failed' THEN now() - INTERVAL '1 minute' END, failure_reason = CASE WHEN $2::text = 'failed' THEN 'execution_max_attempts' END,
			cancelled_at = CASE WHEN $2::text = 'cancelled' THEN now() - INTERVAL '1 minute' END, completed_at = CASE WHEN $5 THEN now() END, closure_seq = CASE WHEN $5 THEN 1 ELSE 0 END,
			scheduled_at = CASE WHEN $2::text <> 'draft' AND NOT $7 THEN now() - INTERVAL '10 minutes' END,
			next_due_at = CASE WHEN $2::text IN ('scheduled', 'processing') OR $2::text = 'cancelled' AND NOT $5 THEN now() END,
			execution_token = CASE WHEN $6 THEN gen_random_uuid() END, execution_lease_until = CASE WHEN $6 THEN now() + INTERVAL '1 minute' END
		WHERE id = $1`, id, string(posed.status), string(posed.phase), posed.copied, posed.announced, posed.running, posed.undated)
	if !posed.copied {
		return
	}
	hasTest := posed.phase != domain.BroadcastABPhaseNone
	mustExec(b.t, b.db, `INSERT INTO broadcast_recipients (broadcast_id, departure_seq, recipient_rank, contact_id, is_ab_sample, ab_variation_index)
		SELECT $1::text, 1, rank, id, $2 AND rank < 2, CASE WHEN $2 AND rank < 2 THEN rank + 1 END FROM (SELECT id, row_number() OVER (ORDER BY email)::int - 1 AS rank FROM contacts) c`, id, hasTest)
	for rank, status := range posed.emails {
		message := fmt.Sprintf("%s-%d", id, rank)
		template := "letter"
		if hasTest && rank != 0 {
			template = "other"
		}
		history := status
		if status == "queued" || status == "paused" || status == "held" || status == "dead" {
			history = "pending"
			mustExec(b.t, b.db, `INSERT INTO send_requests (id, source_kind, source_id, role, commercial, priority, contact_id, contact_email, list_id, ab_variation_index, template_id,
					status, eligible_at, expires_at, max_attempts, claim_token, claimed_at, lease_until, claimed_resume_seq, attempts)
				SELECT $1::text, 'broadcast', $2::text, 'marketing', true, 5, r.contact_id, c.email, 'news', CASE WHEN $6 THEN $3::int % 2 + 1 ELSE 1 END, $4::text, CASE WHEN $5::text IN ('held', 'dead') THEN 'claimed' ELSE $5::text END, now(), now() + INTERVAL '1 day', 6,
					CASE WHEN $5::text IN ('held', 'dead') THEN gen_random_uuid() END, CASE WHEN $5::text IN ('held', 'dead') THEN now() END,
					CASE $5::text WHEN 'held' THEN now() + INTERVAL '1 minute' WHEN 'dead' THEN now() - INTERVAL '1 second' END, 0, 1
				FROM broadcast_recipients r JOIN contacts c ON c.id = r.contact_id WHERE r.broadcast_id = $2::text AND r.recipient_rank = $3::int`, message, id, rank, template, status, hasTest)
		}
		mustExec(b.t, b.db, `INSERT INTO message_history (id, contact_email, contact_id, broadcast_id, list_id, template_id, channel, message_data, status, cause, delivery_state, source_kind, sent_at, created_at, updated_at)
			SELECT $1::text, c.email, c.id, $2::text, 'news', $4::text, 'email', '{}', $5::text, CASE WHEN $5::text IN ('failed', 'expired') THEN 'max_attempts_exhausted' END, 'none', 'broadcast', CASE WHEN $5::text = 'sent' THEN now() END, now(), now()
			FROM broadcast_recipients r JOIN contacts c ON c.id = r.contact_id WHERE r.broadcast_id = $2::text AND r.recipient_rank = $3::int`, message, id, rank, template, history)
		mustExec(b.t, b.db, `UPDATE broadcast_recipients SET status = 'materialized', request_id = $2, ab_variation_index = CASE WHEN $4 THEN COALESCE(ab_variation_index, 2) ELSE 1 END
			WHERE broadcast_id = $1 AND recipient_rank = $3`, id, message, rank, hasTest)
	}
}

// ended moves a broadcast to its end, its emails being sent and its winner chosen, and tells if it got there.
func (b *sendingBench) ended(id string) bool {
	b.t.Helper()
	for range 8 {
		mustExec(b.t, b.db, `UPDATE broadcasts SET execution_token = NULL, execution_lease_until = NULL WHERE id = $1`, id)
		b.moveBroadcasts()
		mustExec(b.t, b.db, `UPDATE message_history SET status = 'sent', sent_at = now(), cause = NULL WHERE id IN (SELECT id FROM send_requests WHERE source_id = $1)`, id)
		mustExec(b.t, b.db, `DELETE FROM send_requests WHERE source_id = $1`, id)
		if b.broadcastField(id, "ab_phase = 'waiting_winner' AND status = 'processing'") == "true" {
			_ = b.control.ChooseWinner(context.Background(), b.id, id, "other")
		}
		if b.broadcastField(id, "completed_at IS NOT NULL") == "true" {
			return true
		}
	}
	return false
}

// Requirements: SEND-010, SEND-014, SEND-063, SEND-068, SEND-076, SEND-144.
func TestBroadcastActionsOnEveryReachableState(t *testing.T) {
	b := newBroadcastBench(t)
	ctx := context.Background()
	b.addSubscribers("news", 4)
	actions := map[decision.BroadcastAction]struct {
		run func(id string) error
		// after are the statuses it leads to.
		after []domain.BroadcastStatus
	}{
		decision.BroadcastActionSchedule: {func(id string) error { return b.control.Schedule(ctx, b.id, id, time.Time{}) }, []domain.BroadcastStatus{domain.BroadcastStatusScheduled}},
		decision.BroadcastActionDraft:    {func(id string) error { return b.control.Draft(ctx, b.id, id) }, []domain.BroadcastStatus{domain.BroadcastStatusDraft}},
		decision.BroadcastActionEdit: {func(id string) error {
			name := "New name"
			return b.control.Edit(ctx, b.id, id, sending.BroadcastEdit{Name: &name})
		}, nil},
		decision.BroadcastActionPause:  {func(id string) error { return b.control.Pause(ctx, b.id, id) }, []domain.BroadcastStatus{domain.BroadcastStatusPaused}},
		decision.BroadcastActionResume: {func(id string) error { return b.control.Resume(ctx, b.id, id) }, []domain.BroadcastStatus{domain.BroadcastStatusProcessing, domain.BroadcastStatusScheduled}},
		decision.BroadcastActionCancel: {func(id string) error { return b.control.Cancel(ctx, b.id, id) }, []domain.BroadcastStatus{domain.BroadcastStatusCancelled}},
		decision.BroadcastActionRelaunch: {func(id string) error { return b.control.Relaunch(ctx, b.id, id) },
			[]domain.BroadcastStatus{domain.BroadcastStatusProcessing}},
		decision.BroadcastActionChooseWinner: {func(id string) error { return b.control.ChooseWinner(ctx, b.id, id, "letter") }, nil},
		decision.BroadcastActionDelete:       {func(id string) error { return b.control.Delete(ctx, b.id, id) }, nil},
	}
	require.Len(t, actions, len(decision.BroadcastActions))

	const snapshot = `(SELECT row_to_json(b)::jsonb || jsonb_build_object('requests', (SELECT jsonb_agg(s ORDER BY s.id) FROM send_requests s WHERE s.source_id = b.id)))`
	accepted, refusals := 0, map[domain.BroadcastRefusal]int{}
	for i, posed := range posedBroadcasts() {
		for _, action := range decision.BroadcastActions {
			id := fmt.Sprintf("campaign-%d-%s", i, action)
			b.pose(id, posed)
			where := fmt.Sprintf("%s on %s", action, posed)
			before := queryString(t, b.db, `SELECT `+snapshot+`::text FROM broadcasts b WHERE id = $1`, id)
			err := actions[action].run(id)
			want := decision.AllowsBroadcastAction(action, posed.standing())
			if action == decision.BroadcastActionChooseWinner && posed.phase == domain.BroadcastABPhaseSendingWinner {
				want = domain.BroadcastRefusalWinnerChosen
			}
			if want != "" {
				var refused *domain.ErrBroadcastActionRefused
				require.ErrorAs(t, err, &refused, where)
				require.Equal(t, want, refused.Reason, where)
				require.Equal(t, before, queryString(t, b.db, `SELECT `+snapshot+`::text FROM broadcasts b WHERE id = $1`, id), where)
				refusals[want]++
			} else {
				require.NoError(t, err, where)
				accepted++
				status := domain.BroadcastStatus(b.broadcastField(id, "status"))
				if actions[action].after != nil {
					require.Contains(t, actions[action].after, status, where)
				}
				waiting := queryInt(t, b.db, `SELECT count(*) FROM send_requests WHERE source_id = $1 AND status = 'paused'`, id)
				ready := queryInt(t, b.db, `SELECT count(*) FROM send_requests WHERE source_id = $1 AND status IN ('queued', 'retry')`, id)
				switch {
				case action == decision.BroadcastActionDelete:
					require.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM send_requests WHERE source_id = $1`, id), where)
					require.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM message_history WHERE broadcast_id = $1 AND status = 'pending'`, id), where)
				case action == decision.BroadcastActionResume || action == decision.BroadcastActionRelaunch:
					require.Zero(t, waiting, where)
				case action == decision.BroadcastActionPause:
					require.Zero(t, ready, where)
				}
			}
			if status := b.broadcastField(id, "CASE WHEN deleted_at IS NULL AND completed_at IS NULL THEN status END"); status == "processing" || status == "cancelled" || status == "scheduled" {
				require.True(t, b.ended(id), "it never ends: "+where)
			}
			for _, table := range []string{"send_requests WHERE source_id", "message_history WHERE broadcast_id", "broadcast_recipients WHERE broadcast_id", "broadcasts WHERE id"} {
				mustExec(t, b.db, `DELETE FROM `+table+` = $1`, id)
			}
		}
	}
	assert.Positive(t, accepted)
	for _, reason := range []domain.BroadcastRefusal{domain.BroadcastRefusalStatus, domain.BroadcastRefusalHasEmails, domain.BroadcastRefusalNoCopy, domain.BroadcastRefusalNoDate, domain.BroadcastRefusalNothingToRelaunch,
		domain.BroadcastRefusalNoTest, domain.BroadcastRefusalWinnerChosen, domain.BroadcastRefusalRunning} {
		assert.Positive(t, refusals[reason], reason)
	}
}

// Requirements: SEND-012, SEND-069.
func TestBroadcastDeletionDuringARunIsRefused(t *testing.T) {
	ctx := context.Background()
	refusedAsRunning := func(t *testing.T, err error) {
		t.Helper()
		var refused *domain.ErrBroadcastActionRefused
		require.ErrorAs(t, err, &refused)
		assert.Equal(t, domain.BroadcastRefusalRunning, refused.Reason)
	}
	failed := `UPDATE broadcasts SET status = 'failed', failed_at = now(), failure_reason = 'execution_max_attempts', next_due_at = NULL`
	t.Run("an attempt holds an email", func(t *testing.T) {
		b := newBroadcastBench(t)
		id := b.created(2, testBroadcast{})
		claim := b.claimLetter()
		mustExec(t, b.db, failed)
		refusedAsRunning(t, b.control.Delete(ctx, b.id, id))
		b.endLease(claim.Request.ID)
		require.NoError(t, b.control.Delete(ctx, b.id, id))
		assert.Zero(t, b.requests())
		assert.Equal(t, []string{"cancelled:broadcast_cancelled 2"}, b.statuses())
		var gone *domain.ErrBroadcastNotFound
		assert.ErrorAs(t, b.control.Pause(ctx, b.id, id), &gone)
		b.moveBroadcasts()
		assert.Zero(t, b.ends(id))
		b.run(claim)
		assert.Empty(t, b.marketing.received(), "a late attempt finds nothing to send")
		b.requireConsistent()
	})
	t.Run("a claim is being written", func(t *testing.T) {
		b := newBroadcastBench(t)
		id := b.created(1, testBroadcast{})
		chosen := newBarrier(t, "the claim is written")
		hookBroadcasts(t, repository.SendingHooks{BeforeClaimCommit: chosen.hook})
		wait := inBackground(t, "the claim", func() {
			claims, err := b.repo.Claim(ctx, b.id, claimFor(domain.SendRoleMarketing, "mkt", 5), grantAll)
			assert.NoError(t, err)
			assert.Len(t, claims, 1)
		})
		chosen.wait()
		mustExec(t, b.db, failed)
		var refusal error
		deleted := inBackground(t, "the deletion", func() { refusal = b.control.Delete(ctx, b.id, id) })
		b.waitForLockWaiters(1)
		chosen.open()
		wait()
		deleted()
		refusedAsRunning(t, refusal)
		assert.Equal(t, 1, b.requests())
		assert.Equal(t, "true", b.broadcastField(id, "deleted_at IS NULL"))
	})
	t.Run("its end is not announced", func(t *testing.T) {
		b := newBroadcastBench(t)
		id := b.created(1, testBroadcast{})
		require.NoError(t, b.control.Cancel(ctx, b.id, id))
		require.Error(t, b.control.Delete(ctx, b.id, id))
		b.moveBroadcasts()
		require.NoError(t, b.control.Delete(ctx, b.id, id))
	})
}

// What it needs may have gone while it was paused: it is refused, and not paused again at its first email.
//
// Requirements: SEND-016.
func TestResumeOfABroadcastThatNeverStartedChecksWhatItNeeds(t *testing.T) {
	b := newBroadcastBench(t)
	ctx := context.Background()
	b.addSubscribers("news", 2)
	id := b.addBroadcast(testBroadcast{dueIn: time.Hour})
	require.NoError(t, b.control.Pause(ctx, b.id, id))
	date := b.broadcastField(id, "scheduled_at")

	mustExec(t, b.db, `UPDATE broadcasts SET audience = jsonb_set(audience, '{list}', '""') WHERE id = $1`, id)
	var invalid domain.ValidationError
	require.ErrorAs(t, b.control.Resume(ctx, b.id, id), &invalid)
	assert.Equal(t, "paused", b.broadcastField(id, "status"))
	mustExec(t, b.db, `UPDATE broadcasts SET audience = jsonb_set(audience, '{list}', '"news"') WHERE id = $1`, id)

	mustExec(t, b.db, `UPDATE broadcasts SET scheduled_at = NULL WHERE id = $1`, id)
	var refused *domain.ErrBroadcastActionRefused
	require.ErrorAs(t, b.control.Resume(ctx, b.id, id), &refused)
	assert.Equal(t, domain.BroadcastRefusalNoDate, refused.Reason)

	mustExec(t, b.db, `UPDATE broadcasts SET scheduled_at = $2::timestamptz WHERE id = $1`, id, date)
	require.NoError(t, b.control.Resume(ctx, b.id, id))
	assert.Equal(t, "true", b.broadcastField(id, "status = 'scheduled' AND next_due_at = scheduled_at AND next_due_at > now()"), "its date did not come yet")

	require.NoError(t, b.control.Pause(ctx, b.id, id))
	mustExec(t, b.db, `UPDATE broadcasts SET scheduled_at = now() - INTERVAL '3 days' WHERE id = $1`, id)
	require.NoError(t, b.control.Resume(ctx, b.id, id))
	b.finishBroadcast(id)
	assert.Len(t, b.marketing.received(), 2, "a date in the past means at once")
	b.requireConsistent()
}
