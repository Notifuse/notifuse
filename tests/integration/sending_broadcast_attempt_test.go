//go:build integration

package integration

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/repository"
	"github.com/Notifuse/notifuse/internal/service/sending"
)

// created starts a broadcast to count readers, creates its emails, and returns its id.
func (b *sendingBench) created(count int, broadcast testBroadcast) string {
	b.t.Helper()
	b.addSubscribers("news", count)
	id := b.addBroadcast(broadcast)
	b.moveBroadcasts()
	require.Equal(b.t, "processing", b.broadcastField(id, "status"))
	return id
}

func (b *sendingBench) claimLetter() domain.SendClaim {
	b.t.Helper()
	return b.claim(domain.SendRoleMarketing, "mkt")
}

// noneDue asserts that no email of the marketing role can be claimed.
func (b *sendingBench) noneDue(why string) {
	b.t.Helper()
	claims, err := b.repo.Claim(context.Background(), b.id, claimFor(domain.SendRoleMarketing, "mkt", 10), grantAll)
	require.NoError(b.t, err)
	assert.Empty(b.t, claims, why)
}

// hookAttempts stops the attempts at a step of theirs.
func hookAttempts(t *testing.T, hooks sending.AttemptHooks) {
	t.Helper()
	sending.SetAttemptHooks(&hooks)
	t.Cleanup(func() { sending.SetAttemptHooks(nil) })
}

func (b *sendingBench) requestState(id string) string {
	b.t.Helper()
	return queryString(b.t, b.db, `SELECT COALESCE((SELECT status || ' ' || attempts FROM send_requests WHERE id = $1), 'none')`, id)
}

// Requirements: SEND-062, SEND-068, SEND-119.
func TestBroadcastPauseDuringAnAttemptKeepsItsEmailPaused(t *testing.T) {
	ctx := context.Background()
	t.Run("given back while the pause is written", func(t *testing.T) {
		b := newBroadcastBench(t)
		id := b.created(1, testBroadcast{})
		claim := b.claimLetter()
		built := newBarrier(t, "the email is built")
		hookAttempts(t, sending.AttemptHooks{BeforeAuthorize: built.hook})
		wait := inBackground(t, "the attempt", func() { b.run(claim) })
		built.wait()
		require.NoError(t, b.control.Pause(ctx, b.id, id))
		built.open()
		wait()
		assert.Empty(t, b.marketing.received())
		assert.Equal(t, "retry 0", b.requestState(claim.Request.ID), "the attempt cost nothing")
		b.noneDue("its broadcast is paused, although the email is in the queue")
		b.sweep()
		require.NoError(t, b.control.Resume(ctx, b.id, id))
		b.finishBroadcast(id)
		assert.Len(t, b.marketing.received(), 1)
		b.requireConsistent()
	})
	t.Run("its attempt died", func(t *testing.T) {
		b := newBroadcastBench(t)
		id := b.created(1, testBroadcast{})
		claim := b.claimLetter()
		require.NoError(t, b.control.Pause(ctx, b.id, id))
		b.endLease(claim.Request.ID)
		b.applyEffects()
		b.noneDue("nobody takes it again during the pause")
		claims, err := b.repo.ClaimWithoutIntegration(ctx, b.id, nil, []domain.SendRole{domain.SendRoleMarketing}, 5)
		require.NoError(t, err)
		assert.Empty(t, claims)
		next, err := b.repo.NextDue(ctx, b.id, domain.SendDueQuery{Known: []string{"mkt"}})
		require.NoError(t, err)
		assert.Nil(t, next.General, "nothing wakes the workspace for it")
	})
	t.Run("claimed at the same time", func(t *testing.T) {
		b := newBroadcastBench(t)
		id := b.created(1, testBroadcast{})
		chosen := newBarrier(t, "the claim has chosen its email")
		hookBroadcasts(t, repository.SendingHooks{BeforeTokens: chosen.hook})
		var claims []domain.SendClaim
		wait := inBackground(t, "the claim", func() {
			var err error
			claims, err = b.repo.Claim(ctx, b.id, claimFor(domain.SendRoleMarketing, "mkt", 5), grantAll)
			assert.NoError(t, err)
		})
		chosen.wait()
		pause := inBackground(t, "the pause", func() { assert.NoError(t, b.control.Pause(ctx, b.id, id)) })
		b.waitForLockWaiters(1)
		chosen.open()
		wait()
		pause()
		require.Len(t, claims, 1, "one claim can be late")
		b.run(claims[0])
		assert.Empty(t, b.marketing.received(), "and nothing leaves")
	})
}

// A stopped broadcast can keep more old emails than a sweep looks at: they do not take its place.
func TestBroadcastStoppedWithOldEmailsLeavesTheSweepToTheOthers(t *testing.T) {
	ctx := context.Background()
	b := newBroadcastBench(t)
	id := b.created(2, testBroadcast{})
	claim := b.claimLetter()
	require.NoError(t, b.control.Pause(ctx, b.id, id))
	b.endLease(claim.Request.ID)
	mustExec(t, b.db, `UPDATE send_requests SET expires_at = clock_timestamp() - INTERVAL '1 second', status = CASE status WHEN 'paused' THEN 'queued' ELSE status END`)
	candidates, err := b.repo.SweepCandidates(ctx, b.id, 10)
	require.NoError(t, err)
	assert.Empty(t, candidates, "neither the one that waits nor the one whose attempt died")
	mustExec(t, b.db, `UPDATE broadcasts SET status = 'processing'`)
	candidates, err = b.repo.SweepCandidates(ctx, b.id, 10)
	require.NoError(t, err)
	assert.Len(t, candidates, 2)
}

// Requirements: SEND-081.
func TestBroadcastUnsubscribeDuringTheLastCheckKeepsTheRefusal(t *testing.T) {
	b := newBroadcastBench(t)
	b.created(1, testBroadcast{})
	claim := b.claimLetter()
	built := newBarrier(t, "the email is built")
	hookAttempts(t, sending.AttemptHooks{BeforeAuthorize: built.hook})
	wait := inBackground(t, "the attempt", func() { b.run(claim) })
	built.wait()
	release := b.holdLock(`LOCK TABLE broadcasts IN ACCESS EXCLUSIVE MODE`)
	built.open()
	b.waitForLockWaiters(1)
	mustExec(t, b.db, `UPDATE contact_lists SET status = 'unsubscribed'`)
	release()
	wait()
	assert.Empty(t, b.marketing.received())
	assert.Equal(t, []string{"skipped:unsubscribed 1"}, b.statuses())
}

// Requirements: SEND-020.
func TestBroadcastResumeDuringALatePauseLeavesNothingPaused(t *testing.T) {
	ctx := context.Background()
	t.Run("close to its deadline", func(t *testing.T) {
		b := newBroadcastBench(t)
		id := b.created(2, testBroadcast{})
		mustExec(t, b.db, `UPDATE send_requests SET expires_at = clock_timestamp() + INTERVAL '2 seconds'`)
		require.NoError(t, b.control.Pause(ctx, b.id, id))
		assert.Equal(t, 2, queryInt(t, b.db, `SELECT count(*) FROM send_requests WHERE status = 'paused'`))
		// Six days go by.
		mustExec(t, b.db, `UPDATE send_requests SET expires_at = clock_timestamp() - INTERVAL '6 days'`)
		b.sweep()
		assert.Equal(t, 2, b.requests(), "an email does not expire during a pause")
		require.NoError(t, b.control.Resume(ctx, b.id, id))
		assert.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM send_requests WHERE status = 'paused' OR expires_at < clock_timestamp() + INTERVAL '5 days'`))
		b.finishBroadcast(id)
		assert.Len(t, b.marketing.received(), 2)
	})
	t.Run("a sweep that decided first", func(t *testing.T) {
		b := newBroadcastBench(t)
		id := b.created(1, testBroadcast{})
		mustExec(t, b.db, `UPDATE send_requests SET expires_at = clock_timestamp() - INTERVAL '1 second'`)
		locked := newBarrier(t, "the sweep holds the broadcast")
		hookBroadcasts(t, repository.SendingHooks{AfterSweepBroadcast: locked.hook})
		sweep := inBackground(t, "the sweep", func() { b.sweep() })
		locked.wait()
		pause := inBackground(t, "the pause", func() { assert.NoError(t, b.control.Pause(ctx, b.id, id)) })
		b.waitForLockWaiters(1)
		locked.open()
		sweep()
		pause()
		assert.Zero(t, b.requests())
		assert.Equal(t, "true", queryString(t, b.db, `SELECT (m.updated_at <= b.paused_at)::text FROM message_history m, broadcasts b`), "it expired before the pause")
	})
	t.Run("a sweep that comes second", func(t *testing.T) {
		b := newBroadcastBench(t)
		id := b.created(1, testBroadcast{})
		mustExec(t, b.db, `UPDATE send_requests SET expires_at = clock_timestamp() - INTERVAL '1 second'`)
		candidates, err := b.repo.SweepCandidates(ctx, b.id, 10)
		require.NoError(t, err)
		require.Len(t, candidates, 1)
		// The email was held, so that the pause leaves it in the queue.
		mustExec(t, b.db, `UPDATE broadcasts SET status = 'paused', paused_at = clock_timestamp()`)
		require.NoError(t, b.repo.SweepRequest(ctx, b.id, candidates[0], func(state domain.SendSweepState) domain.SendSweepVerdict {
			assert.True(t, state.Stopped)
			return domain.SendSweepVerdict{}
		}))
		b.sweep()
		assert.Equal(t, 1, b.requests())
		require.NoError(t, b.control.Resume(ctx, b.id, id))
		b.finishBroadcast(id)
		assert.Len(t, b.marketing.received(), 1)
	})
}

// Requirements: SEND-073.
func TestBroadcastEditDuringAnAttemptSendsTheNewContent(t *testing.T) {
	ctx := context.Background()
	other := domain.BroadcastTestSettings{Variations: []domain.BroadcastVariation{{VariationName: "A", TemplateID: "other", SenderID: "main"}}}
	for name, broken := range map[string]bool{"the old content was built": false, "the old content could not be built": true} {
		t.Run(name, func(t *testing.T) {
			b := newBroadcastBench(t)
			if broken {
				b.addTemplate("broken", domain.TemplateCategoryMarketing, `Hello {% if %}`)
			}
			templateID := map[bool]string{true: "broken", false: "letter"}[broken]
			id := b.created(1, testBroadcast{templateID: templateID})
			claim := b.claimLetter()
			stopped := newBarrier(t, "the old content is dealt with")
			if broken {
				// The failure of the old content waits to be written.
				release := b.holdLock(`SELECT 1 FROM contacts WHERE id = $1 FOR UPDATE`, claim.Request.ContactID)
				wait := inBackground(t, "the attempt", func() { b.run(claim) })
				b.waitForLockWaiters(1)
				require.NoError(t, b.control.Pause(ctx, b.id, id))
				require.NoError(t, b.control.Edit(ctx, b.id, id, sending.BroadcastEdit{Test: &other}))
				require.NoError(t, b.control.Resume(ctx, b.id, id))
				release()
				wait()
			} else {
				hookAttempts(t, sending.AttemptHooks{BeforeAuthorize: stopped.hook})
				wait := inBackground(t, "the attempt", func() { b.run(claim) })
				stopped.wait()
				require.NoError(t, b.control.Pause(ctx, b.id, id))
				require.NoError(t, b.control.Edit(ctx, b.id, id, sending.BroadcastEdit{Test: &other}))
				require.NoError(t, b.control.Resume(ctx, b.id, id))
				stopped.open()
				wait()
			}
			assert.Empty(t, b.marketing.received(), "the old content does not leave")
			assert.Equal(t, "pending", b.status(claim.Request.ID))
			b.finishBroadcast(id)
			require.Len(t, b.marketing.received(), 1)
			assert.Contains(t, b.marketing.received()[0].Data, "Other Reader")
			assert.Equal(t, "other 1 sent", queryString(t, b.db, `SELECT template_id || ' ' || template_version || ' ' || status FROM message_history`))
		})
	}
}

func TestBroadcastLastAttemptEndingAfterAResumeKeepsItsResult(t *testing.T) {
	ctx := context.Background()
	for name, tt := range map[string]struct {
		reply  string
		status string
	}{"accepted": {"250 queued", "sent"}, "refused": {"550 no", "failed:provider_refused"}} {
		t.Run(name, func(t *testing.T) {
			b := newBroadcastBench(t)
			id := b.created(1, testBroadcast{})
			mustExec(t, b.db, `UPDATE send_requests SET attempts = max_attempts - 1`)
			claim := b.claimLetter()
			answered := newBarrier(t, "the provider answered")
			hookAttempts(t, sending.AttemptHooks{AfterTransmit: answered.hook})
			b.marketing.onMessage(func(relayMessage) string { return tt.reply })
			wait := inBackground(t, "the attempt", func() { b.run(claim) })
			answered.wait()
			require.NoError(t, b.control.Pause(ctx, b.id, id))
			require.NoError(t, b.control.Resume(ctx, b.id, id))
			answered.open()
			wait()
			assert.Equal(t, tt.status, b.status(claim.Request.ID))
			assert.Zero(t, b.requests())
			b.finishBroadcast(id)
			assert.Len(t, b.marketing.received(), 1, "it leaves once")
		})
	}
}

// feedServer is a data feed that answers with the status the test sets.
func feedServer(t *testing.T, status *atomic.Int32, delay time.Duration) (url string, calls *atomic.Int32) {
	calls = &atomic.Int32{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		if status.Load() != http.StatusOK && delay > 0 {
			select {
			case <-time.After(delay):
			case <-r.Context().Done():
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(int(status.Load()))
		_, _ = w.Write([]byte(`{"points": 12}`))
	}))
	t.Cleanup(server.Close)
	return server.URL, calls
}

// Requirements: SEND-020, SEND-176.
func TestBroadcastFeedFailureThenResumeSendsToEveryone(t *testing.T) {
	ctx := context.Background()
	t.Run("one failure", func(t *testing.T) {
		b := newBroadcastBench(t)
		b.addTemplate("points", domain.TemplateCategoryMarketing, `You have {{ recipient_feed.points }} points`)
		var status atomic.Int32
		status.Store(http.StatusInternalServerError)
		url, calls := feedServer(t, &status, 0)
		id := b.created(3, testBroadcast{templateID: "points", recipientFeed: url})
		claim := b.claimLetter()
		b.run(claim)
		assert.EqualValues(t, 1, calls.Load(), "it is called once")
		assert.Equal(t, "paused data_feed_error", b.broadcastField(id, "status || ' ' || pause_cause"))
		assert.Equal(t, "paused 0", b.requestState(claim.Request.ID))
		b.noneDue("the others wait too")

		status.Store(http.StatusOK)
		require.NoError(t, b.control.Resume(ctx, b.id, id))
		b.finishBroadcast(id)
		require.Len(t, b.marketing.received(), 3)
		assert.Contains(t, b.marketing.received()[0].Data, "You have 12 points")
		b.requireConsistent()
	})
	t.Run("ten at once", func(t *testing.T) {
		b := newBroadcastBench(t)
		var status atomic.Int32
		status.Store(http.StatusInternalServerError)
		url, _ := feedServer(t, &status, 0)
		id := b.created(10, testBroadcast{recipientFeed: url})
		claims, err := b.repo.Claim(ctx, b.id, claimFor(domain.SendRoleMarketing, "mkt", 10), grantAll)
		require.NoError(t, err)
		require.Len(t, claims, 10)
		var waits []func()
		for _, claim := range claims {
			waits = append(waits, inBackground(t, "an attempt", func() { b.run(claim) }))
		}
		for _, wait := range waits {
			wait()
		}
		assert.Equal(t, "paused data_feed_error 0", b.broadcastField(id, "status || ' ' || pause_cause || ' ' || resume_seq"))
		assert.Zero(t, queryInt(t, b.db, `SELECT max(attempts) FROM send_requests`), "a pause costs no attempt")
		status.Store(http.StatusOK)
		require.NoError(t, b.control.Resume(ctx, b.id, id))
		b.finishBroadcast(id)
		assert.Len(t, b.marketing.received(), 10)
	})
	t.Run("too slow", func(t *testing.T) {
		b := newBroadcastBench(t)
		var status atomic.Int32
		status.Store(http.StatusAccepted)
		url, calls := feedServer(t, &status, time.Minute)
		id := b.created(1, testBroadcast{recipientFeed: url})
		start := time.Now()
		b.run(b.claimLetter())
		assert.InDelta(t, sending.RecipientFeedTimeout.Seconds(), time.Since(start).Seconds(), 3)
		assert.EqualValues(t, 1, calls.Load())
		assert.Equal(t, "data_feed_error", b.broadcastField(id, "pause_cause"))
	})
}

// Requirements: SEND-064, SEND-076.
func TestBroadcastOldFeedFailureAfterAResumeKeepsSending(t *testing.T) {
	ctx := context.Background()
	t.Run("the failure is older than the resume", func(t *testing.T) {
		b := newBroadcastBench(t)
		var status atomic.Int32
		status.Store(http.StatusInternalServerError)
		url, calls := feedServer(t, &status, 0)
		id := b.created(1, testBroadcast{recipientFeed: url})
		claim := b.claimLetter()
		release := b.holdLock(`SELECT 1 FROM contacts WHERE id = $1 FOR UPDATE`, claim.Request.ContactID)
		wait := inBackground(t, "the attempt", func() { b.run(claim) })
		b.waitForLockWaiters(1)
		require.EqualValues(t, 1, calls.Load())
		status.Store(http.StatusOK)
		require.NoError(t, b.control.Pause(ctx, b.id, id))
		require.NoError(t, b.control.Resume(ctx, b.id, id))
		release()
		wait()
		assert.Equal(t, "processing 1", b.broadcastField(id, "status || ' ' || resume_seq"), "the old failure does not pause it again")
		assert.Equal(t, "retry 0", b.requestState(claim.Request.ID))
		b.finishBroadcast(id)
		assert.Len(t, b.marketing.received(), 1)
	})
	t.Run("the attempt lost its email", func(t *testing.T) {
		b := newBroadcastBench(t)
		var status atomic.Int32
		status.Store(http.StatusInternalServerError)
		url, _ := feedServer(t, &status, 0)
		id := b.created(1, testBroadcast{recipientFeed: url})
		claim := b.claimLetter()
		b.endLease(claim.Request.ID)
		b.run(claim)
		assert.Equal(t, "processing", b.broadcastField(id, "status"))
	})
	t.Run("the pause cannot be written", func(t *testing.T) {
		b := newBroadcastBench(t)
		var status atomic.Int32
		status.Store(http.StatusInternalServerError)
		url, calls := feedServer(t, &status, 0)
		id := b.created(1, testBroadcast{recipientFeed: url})
		b.failOnce("broadcasts", `NEW.status = 'paused'`)
		claim := b.claimLetter()
		b.run(claim)
		assert.Equal(t, "processing", b.broadcastField(id, "status"))
		assert.Equal(t, "retry 1", b.requestState(claim.Request.ID), "the attempt counts, with its delay")
		assert.EqualValues(t, 1, calls.Load())
		b.makeDue()
		b.run(b.claimLetter())
		assert.Equal(t, "paused data_feed_error", b.broadcastField(id, "status || ' ' || pause_cause"))
	})
}

// Requirements: SEND-064.
func TestBroadcastFeedFailureDuringAUserPauseKeepsItsReason(t *testing.T) {
	b := newBroadcastBench(t)
	var status atomic.Int32
	status.Store(http.StatusInternalServerError)
	url, _ := feedServer(t, &status, 0)
	id := b.created(1, testBroadcast{recipientFeed: url})
	claim := b.claimLetter()
	release := b.holdLock(`SELECT 1 FROM contacts WHERE id = $1 FOR UPDATE`, claim.Request.ContactID)
	wait := inBackground(t, "the attempt", func() { b.run(claim) })
	b.waitForLockWaiters(1)
	require.NoError(t, b.control.Pause(context.Background(), b.id, id))
	pausedAt := b.broadcastField(id, "paused_at")
	release()
	wait()
	assert.Equal(t, "paused user_manual", b.broadcastField(id, "status || ' ' || pause_cause"))
	assert.Equal(t, pausedAt, b.broadcastField(id, "paused_at"))
}

// Requirements: SEND-020, SEND-097.
func TestBroadcastMissingSenderAndTemplatePauseTheBroadcast(t *testing.T) {
	ctx := context.Background()
	t.Run("sender", func(t *testing.T) {
		b := newBroadcastBench(t)
		id := b.created(1, testBroadcast{test: domain.BroadcastTestSettings{Variations: []domain.BroadcastVariation{{VariationName: "A", TemplateID: "letter", SenderID: "gone"}}}})
		b.run(b.claimLetter())
		assert.Equal(t, "paused sender_removed", b.broadcastField(id, "status || ' ' || pause_cause"))
		require.Error(t, b.control.Edit(ctx, b.id, id, sending.BroadcastEdit{Test: &domain.BroadcastTestSettings{Variations: []domain.BroadcastVariation{{VariationName: "A", TemplateID: "letter", SenderID: "unknown"}}}}))
		require.NoError(t, b.control.Edit(ctx, b.id, id, sending.BroadcastEdit{Test: &domain.BroadcastTestSettings{Variations: []domain.BroadcastVariation{{VariationName: "A", TemplateID: "letter", SenderID: "main"}}}}))
		require.NoError(t, b.control.Resume(ctx, b.id, id))
		b.finishBroadcast(id)
		assert.Len(t, b.marketing.received(), 1)
	})
	t.Run("template", func(t *testing.T) {
		b := newBroadcastBench(t)
		id := b.created(1, testBroadcast{})
		require.NoError(t, b.templates.DeleteTemplate(ctx, b.id, "letter"))
		b.run(b.claimLetter())
		assert.Equal(t, "paused template_deleted", b.broadcastField(id, "status || ' ' || pause_cause"))
		require.NoError(t, b.control.Edit(ctx, b.id, id, sending.BroadcastEdit{Test: &domain.BroadcastTestSettings{Variations: []domain.BroadcastVariation{{VariationName: "A", TemplateID: "other", SenderID: "main"}}}}))
		require.NoError(t, b.control.Resume(ctx, b.id, id))
		b.finishBroadcast(id)
		assert.Len(t, b.marketing.received(), 1)
	})
	t.Run("sender of a fallback", func(t *testing.T) {
		b := newBroadcastBench(t)
		relay := b.addFallback("spare", domain.SendRoleMarketing)
		b.integration("mkt", func(integration *domain.Integration) {
			integration.EmailProvider.Senders = append(integration.EmailProvider.Senders, domain.EmailSender{ID: "second", Email: "second@acme.test", Name: "Second"})
		})
		b.integration("spare", func(integration *domain.Integration) {
			integration.EmailProvider.Senders = []domain.EmailSender{{ID: "second", Email: "wrong@acme.test", Name: "Wrong", IsDefault: true}, {ID: "x", Email: "second@acme.test", Name: "Right"}}
		})
		id := b.created(1, testBroadcast{test: domain.BroadcastTestSettings{Variations: []domain.BroadcastVariation{{VariationName: "A", TemplateID: "letter", SenderID: "second"}}}})
		b.disable("mkt", true)
		b.finishBroadcast(id)
		require.Len(t, relay.received(), 1)
		assert.Contains(t, relay.received()[0].Data, "second@acme.test")
		assert.NotContains(t, relay.received()[0].Data, "wrong@acme.test")
	})
}

// Requirements: SEND-031, SEND-081, SEND-192.
func TestBroadcastNonCommercialIgnoresUnsubscribes(t *testing.T) {
	b := newBroadcastBench(t)
	add := func(name string, status domain.ContactListStatus) *domain.Contact {
		contact := b.addContact(name+"@example.test", name)
		b.addToList(contact.ID, "news", status)
		return contact
	}
	add("active", domain.ContactListStatusActive)
	add("unsubscribed", domain.ContactListStatusUnsubscribed)
	late, removed := add("late", domain.ContactListStatusActive), add("removed", domain.ContactListStatusActive)
	add("complained", domain.ContactListStatusActive)
	add("bounced", domain.ContactListStatusActive)
	id := b.addBroadcast(testBroadcast{noCommercial: true})
	b.moveBroadcasts()
	require.Equal(t, 6, b.requests())
	mustExec(t, b.db, `UPDATE contact_lists SET status = 'unsubscribed' WHERE contact_id = $1`, late.ID)
	mustExec(t, b.db, `UPDATE contact_lists SET deleted_at = now() WHERE contact_id = $1`, removed.ID)
	b.suppress("complained@example.test", domain.SuppressionCauseComplaint)
	b.suppress("bounced@example.test", domain.SuppressionCauseHardBounce)
	b.finishBroadcast(id)
	assert.Equal(t, []string{"active sent ", "bounced skipped hard_bounce", "complained sent ", "late sent ", "removed skipped removed_from_list", "unsubscribed sent "},
		queryStrings(t, b.db, `SELECT split_part(contact_email, '@', 1) || ' ' || status || ' ' || COALESCE(cause, '') AS line FROM message_history ORDER BY line`))
	for _, message := range b.marketing.received() {
		assert.NotContains(t, message.Data, "List-Unsubscribe")
	}
}

// panickingBuilder panics on the emails of one contact.
type panickingBuilder struct {
	sending.Builder
	contactEmail string
}

func (p panickingBuilder) Build(ctx context.Context, request sending.BuildRequest) (*sending.BuiltEmail, error) {
	if request.Contact.Email == p.contactEmail {
		panic("cannot render " + p.contactEmail)
	}
	return p.Builder.Build(ctx, request)
}

// Requirements: SEND-004.
func TestBroadcastPanicInAnAttemptKeepsTheOthers(t *testing.T) {
	b := newBroadcastBench(t)
	id := b.created(5, testBroadcast{})
	b.attempts = sending.NewAttempts(b.repo, panickingBuilder{b.builder, "reader3@example.test"}, b.builder, b.workspaces, b.log, sendingSecret)
	b.finishBroadcast(id)
	assert.Len(t, b.marketing.received(), 4)
	assert.Equal(t, "failed", queryString(t, b.db, `SELECT status FROM message_history WHERE contact_email = 'reader3@example.test'`))
	b.requireConsistent()
}
