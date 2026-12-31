//go:build integration

package integration

import (
	"context"
	"fmt"
	"net/mail"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/repository"
	"github.com/Notifuse/notifuse/internal/service/sending"
)

// broadcastRow is everything the row of a broadcast says, but when the next run looks at it and how many
// runs failed before.
func (b *sendingBench) broadcastRow(id string) string {
	b.t.Helper()
	return b.broadcastField(id, `to_jsonb(broadcasts) - 'next_due_at' - 'execution_attempts'`)
}

// lookAtOverBroadcast makes a server look at a broadcast that is over or stopped, as a wake-up that nobody asked for
// would, with no failure to hold it back, and lets a whole server work on whatever it finds.
func (b *sendingBench) lookAtOverBroadcast(id string) {
	b.t.Helper()
	ctx := context.Background()
	wake := func() {
		mustExec(b.t, b.db, `UPDATE broadcasts SET next_due_at = clock_timestamp() - INTERVAL '1 millisecond', execution_attempts = 0 WHERE id = $1 AND execution_token IS NULL`, id)
	}
	wake()
	b.moveBroadcasts()
	require.Equal(b.t, "true", b.broadcastField(id, "next_due_at IS NULL"), "a run looked at it, and asked for no other")
	b.sweep()

	wake()
	require.NoError(b.t, b.index.WorkAdded(ctx, b.id, domain.SendRoleMarketing))
	worker := b.newServer(sending.WorkerConfig{})
	require.NoError(b.t, worker.Start(ctx))
	defer worker.Stop()
	b.eventually("the server looks at it", func() bool { return b.broadcastField(id, "next_due_at IS NULL") == "true" })
	before := len(b.marketing.received())
	b.never("an email leaves", func() bool {
		b.makeDue()
		return len(b.marketing.received()) > before
	})
}

// Requirements: SEND-062, SEND-063.
func TestBroadcastFailureDuringAnAttemptKeepsEveryEmail(t *testing.T) {
	ctx := context.Background()
	b := newBroadcastBench(t)
	id := b.created(10, testBroadcast{test: twoVariations(40)})
	require.Equal(t, 4, b.requests())
	// Everyone else has an email to create, which makes the runs fail.
	require.NoError(t, b.control.ChooseWinner(ctx, b.id, id, "other"))
	claim := b.claimLetter()
	built := newBarrier(t, "the email is built")
	hookAttempts(t, sending.AttemptHooks{BeforeAuthorize: built.hook})
	attempt := inBackground(t, "the attempt", func() { b.run(claim) })
	built.wait()
	b.failRuns(id, "send_requests", "INSERT", `true`)
	built.open()
	attempt()

	assert.Empty(t, b.marketing.received(), "the last check stops the email that was claimed")
	assert.Equal(t, "pending", b.status(claim.Request.ID))
	b.makeDue()
	b.noneDue("the broadcast failed")

	failed := b.broadcastRow(id)
	b.lookAtOverBroadcast(id)
	assert.Equal(t, failed, b.broadcastRow(id))
	assert.Equal(t, 4, b.requests(), "none is created")
	assert.Empty(t, b.marketing.received())
	b.requireConsistent()

	require.NoError(t, b.control.Relaunch(ctx, b.id, id))
	b.finishBroadcast(id)
	assert.Len(t, b.marketing.received(), 10, "only its owner makes it go on")
	assert.Equal(t, []string{"sent 10"}, b.statuses())
}

// Requirements: SEND-062.
func TestBroadcastPauseDuringTheCreationCreatesNothing(t *testing.T) {
	ctx := context.Background()
	b := newBroadcastBench(t)
	id := b.started(10, testBroadcast{})
	reading := newBarrier(t, "the run has its recipients")
	hookBroadcasts(t, repository.SendingHooks{BeforeBroadcastLock: reading.hook})
	run := b.moveInBackground()
	reading.wait()
	require.NoError(t, b.control.Pause(ctx, b.id, id))
	reading.open()
	run()
	assert.Zero(t, b.requests())
	assert.Equal(t, "paused", b.broadcastField(id, "status"))
	b.lookAtOverBroadcast(id)
	assert.Zero(t, b.requests())
	assert.Equal(t, "paused", b.broadcastField(id, "status"))

	require.NoError(t, b.control.Resume(ctx, b.id, id))
	b.finishBroadcast(id)
	assert.Len(t, b.marketing.received(), 10)
	b.requireConsistent()
}

// Requirements: SEND-063.
func TestBroadcastThatIsOverStaysOver(t *testing.T) {
	ctx := context.Background()
	for name, tt := range map[string]struct {
		end    func(b *sendingBench, id string)
		status string
	}{
		"finished, with emails that failed": {func(b *sendingBench, id string) { b.failEverything(id) }, "processed"},
		"finished, with readers never written to": {func(b *sendingBench, id string) {
			mustExec(b.t, b.db, `UPDATE broadcasts SET started_at = started_at - INTERVAL '7 days'`)
			b.finishBroadcast(id)
		}, "processed"},
		"cancelled": {func(b *sendingBench, id string) {
			require.NoError(b.t, b.control.Cancel(ctx, b.id, id))
			b.finishBroadcast(id)
		}, "cancelled"},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBroadcastBench(t)
			id := b.started(3, testBroadcast{})
			tt.end(b, id)
			require.Equal(t, tt.status, b.broadcastField(id, "status"))
			row, statuses, received := b.broadcastRow(id), b.statuses(), len(b.marketing.received())
			b.lookAtOverBroadcast(id)
			assert.Equal(t, row, b.broadcastRow(id))
			assert.Equal(t, statuses, b.statuses())
			assert.Zero(t, b.requests())
			assert.Len(t, b.marketing.received(), received)
			assert.Equal(t, 1, b.ends(id), "its end is announced once")
		})
	}
}

// Requirements: SEND-011.
func TestBroadcastPausesDoNotCountInItsSevenDays(t *testing.T) {
	ctx := context.Background()
	for name, tt := range map[string]struct {
		started, paused string
		unsent          int
	}{
		"eight days, two of them paused":           {"8 days", "2 days", 0},
		"eight days, less than one of them paused": {"8 days", "23 hours", 10},
		"an hour before seven days":                {"6 days 23 hours", "", 0},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBroadcastBench(t)
			id := b.started(10, testBroadcast{})
			mustExec(t, b.db, `UPDATE broadcasts SET started_at = started_at - $1::interval`, tt.started)
			if tt.paused != "" {
				require.NoError(t, b.control.Pause(ctx, b.id, id))
				mustExec(t, b.db, `UPDATE broadcasts SET paused_at = paused_at - $1::interval`, tt.paused)
				require.NoError(t, b.control.Resume(ctx, b.id, id))
			}
			b.finishBroadcast(id)
			assert.Equal(t, fmt.Sprintf("processed %d", tt.unsent), b.broadcastField(id, "status || ' ' || settled_expired_count"))
			assert.Len(t, b.marketing.received(), 10-tt.unsent)
			b.requireConsistent()
		})
	}
}

// Requirements: SEND-013.
func TestBroadcastRunThatCreatesEmailsForgetsTheFailuresBeforeIt(t *testing.T) {
	b := newBroadcastBench(t)
	id := b.started(300, testBroadcast{})
	last := queryString(t, b.db, `SELECT contact_id FROM broadcast_recipients ORDER BY recipient_rank DESC LIMIT 1`)
	repair := b.breakWrites("send_requests", "INSERT", `NEW.contact_id = '`+last+`'`)
	mustExec(t, b.db, `UPDATE broadcasts SET execution_attempts = 7`)
	b.moveBroadcasts()
	require.Equal(t, 250, b.requests(), "the run created emails, then failed")
	for failures := 1; failures < 8; failures++ {
		require.Equal(t, fmt.Sprintf("processing %d", failures), b.broadcastField(id, "status || ' ' || execution_attempts"))
		b.moveBroadcasts()
	}
	assert.Equal(t, "failed execution_max_attempts", b.broadcastField(id, "status || ' ' || failure_reason"))
	assert.Equal(t, 250, b.requests())
	repair()
}

// Requirements: SEND-017.
func TestBroadcastManualWinnerDuringAPauseServesTheRest(t *testing.T) {
	ctx := context.Background()
	b := newBroadcastBench(t)
	id := b.created(10, testBroadcast{test: twoVariations(40)})
	b.sample(id)
	b.testStarted("2 days")
	waits := func() {
		t.Helper()
		b.moveBroadcasts()
		b.moveBroadcasts()
		assert.Zero(t, b.requests())
		assert.Len(t, b.marketing.received(), 4)
		assert.Equal(t, "waiting_winner", b.broadcastField(id, "ab_phase"))
	}
	waits()
	assert.Empty(t, b.broadcastField(id, "winning_template"), "the engine chooses none by itself")

	require.NoError(t, b.control.Pause(ctx, b.id, id))
	require.NoError(t, b.control.ChooseWinner(ctx, b.id, id, "other"))
	assert.Equal(t, "paused other", b.broadcastField(id, "status || ' ' || winning_template"))
	b.moveBroadcasts()
	assert.Zero(t, b.requests(), "a choice does not end the pause")

	require.NoError(t, b.control.Resume(ctx, b.id, id))
	b.finishBroadcast(id)
	assert.Equal(t, 2, receivedWith(b.marketing, "Hello"))
	assert.Equal(t, 8, receivedWith(b.marketing, "Other"))
}

// Requirements: SEND-018.
func TestBroadcastTestThatCannotRunIsRefused(t *testing.T) {
	ctx := context.Background()
	settings := func(percent, variations, hours int) domain.BroadcastTestSettings {
		test := twoVariations(percent)
		test.Variations, test.TestDurationHours = test.Variations[:variations], hours
		return test
	}
	for name, tt := range map[string]struct {
		test    domain.BroadcastTestSettings
		refused bool
	}{
		"an empty sample":      {settings(0, 2, 1), true},
		"more than everyone":   {settings(101, 2, 1), true},
		"one variation":        {settings(50, 1, 1), true},
		"more than 72 hours":   {settings(50, 2, 73), true},
		"everyone, 72 hours":   {settings(100, 2, 72), false},
		"one percent, an hour": {settings(1, 2, 1), false},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBroadcastBench(t)
			id := b.addBroadcast(testBroadcast{test: tt.test})
			mustExec(t, b.db, `UPDATE broadcasts SET status = 'draft', scheduled_at = NULL, next_due_at = NULL`)
			row := b.broadcastRow(id)
			err := b.control.Schedule(ctx, b.id, id, time.Time{})
			if !tt.refused {
				require.NoError(t, err)
				assert.Equal(t, "scheduled", b.broadcastField(id, "status"))
				return
			}
			var invalid domain.ValidationError
			require.ErrorAs(t, err, &invalid)
			assert.Contains(t, invalid.Message, "A/B test")
			assert.Equal(t, row, b.broadcastRow(id))
		})
	}
}

// Requirements: SEND-021.
func TestBroadcastWaitsForTheQuotaOfItsProviderThenGoesOn(t *testing.T) {
	b := newBroadcastBench(t)
	spare := b.addFallback("spare", domain.SendRoleMarketing)
	id := b.started(3, testBroadcast{})
	b.setCaps("mkt", 0, 5)
	mustExec(t, b.db, `INSERT INTO integration_cap_buckets (integration_id, bucket_start, counted_sends) VALUES ('mkt', date_trunc('month', clock_timestamp(), 'UTC'), 5)`)
	b.setState("spare", `quota_suspended_until = clock_timestamp() + INTERVAL '1 hour'`)
	b.start(sending.WorkerConfig{})
	b.eventually("its emails are created", func() bool { return b.requests() == 3 })
	b.never("an email leaves, or the broadcast stops", func() bool {
		b.broadcastsDue()
		b.makeDue()
		return len(spare.received())+len(b.marketing.received()) > 0 || b.broadcastField(id, "status") != "processing"
	})

	mustExec(t, b.db, `UPDATE integration_state SET quota_suspended_until = clock_timestamp() - INTERVAL '1 second'`)
	b.eventually("the broadcast ends by itself", func() bool {
		b.broadcastsDue()
		b.makeDue()
		return b.broadcastField(id, "status") == "processed"
	})
	assert.Len(t, spare.received(), 3)
	assert.Empty(t, b.marketing.received())
}

// Requirements: SEND-033.
func TestBroadcastEmailCarriesTheOneClickUnsubscribe(t *testing.T) {
	b := newBroadcastBench(t)
	id := b.created(1, testBroadcast{})
	b.finishBroadcast(id)
	require.Len(t, b.marketing.received(), 1)
	message, err := mail.ReadMessage(strings.NewReader(b.marketing.received()[0].Data))
	require.NoError(t, err)
	assert.Regexp(t, `^<https://api\.acme\.test/\S+>$`, message.Header.Get("List-Unsubscribe"))
	assert.Equal(t, "List-Unsubscribe=One-Click", message.Header.Get("List-Unsubscribe-Post"))
}

// Requirements: SEND-072.
func TestBroadcastRelaunchKeepsItsQueueShort(t *testing.T) {
	b := newBroadcastBench(t)
	id := b.written(2500)
	require.Equal(t, 2500, b.failRanks(`true`, domain.MessageStatusFailed))
	require.NoError(t, b.control.Relaunch(context.Background(), b.id, id))
	for range 3 {
		b.moveBroadcasts()
		require.LessOrEqual(t, b.requests(), 2000)
	}
	require.Equal(t, 2000, b.requests(), "no more are ready at once")

	mustExec(t, b.db, `UPDATE message_history SET status = 'sent', sent_at = now() WHERE status = 'pending'`)
	mustExec(t, b.db, `DELETE FROM send_requests`)
	b.moveBroadcasts()
	assert.Equal(t, 500, b.requests(), "the rest follows")
	b.requireConsistent()
}

// Requirements: SEND-075.
func TestBroadcastEditDuringAPauseKeepsWhoReceivesIt(t *testing.T) {
	ctx := context.Background()
	b := newBroadcastBench(t)
	id := b.created(4, testBroadcast{test: twoVariations(50)})
	commercial, tracking, name := false, "disabled", "Another name"
	test := twoVariations(60)
	edits := map[string]sending.BroadcastEdit{
		"the list":            {Audience: &domain.AudienceSettings{List: "offers", ExcludeUnsubscribed: true}},
		"who is left out":     {Audience: &domain.AudienceSettings{List: "news"}},
		"the segments":        {Audience: &domain.AudienceSettings{List: "news", Segments: []string{"vip"}, ExcludeUnsubscribed: true}},
		"whether it is an ad": {Commercial: &commercial},
		"the tracking":        {TrackingMode: &tracking},
		"the UTM parameters":  {UTM: &domain.UTMParameters{Source: "elsewhere"}},
		"the test":            {Test: &test},
	}
	refuses := func() {
		t.Helper()
		row := b.broadcastRow(id)
		for what, edit := range edits {
			var refused *domain.ErrBroadcastActionRefused
			if assert.ErrorAs(t, b.control.Edit(ctx, b.id, id, edit), &refused, what) {
				assert.Contains(t, []domain.BroadcastRefusal{domain.BroadcastRefusalFrozen, domain.BroadcastRefusalStatus}, refused.Reason, what)
			}
			assert.Equal(t, row, b.broadcastRow(id), what)
		}
	}
	refuses()
	require.NoError(t, b.control.Pause(ctx, b.id, id))
	refuses()
	require.NoError(t, b.control.Edit(ctx, b.id, id, sending.BroadcastEdit{Name: &name}), "its name can change")
	assert.Equal(t, name, b.broadcastField(id, "name"))
}

// What a contact refuses is read when each email leaves, not when it is created.
//
// Requirements: SEND-031, SEND-081.
func TestBroadcastRefusalsAfterTheCreationStopTheEmails(t *testing.T) {
	for name, tt := range map[string]struct {
		noCommercial bool
		outcomes     []string
	}{
		"commercial": {false, []string{"active sent", "blocked skipped soft_bounce_block", "bounced skipped hard_bounce", "complained skipped complaint",
			"pending skipped double_optin_pending", "unsubscribed skipped unsubscribed"}},
		"not commercial": {true, []string{"active sent", "blocked sent", "bounced skipped hard_bounce", "complained sent",
			"pending skipped double_optin_pending", "unsubscribed sent"}},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBroadcastBench(t)
			mustExec(t, b.db, `UPDATE lists SET is_double_optin = true WHERE id = 'news'`)
			for _, reader := range []string{"active", "blocked", "bounced", "complained", "pending", "unsubscribed"} {
				b.addToList(b.addContact(reader+"@example.test", reader).ID, "news", domain.ContactListStatusActive)
			}
			id := b.addBroadcast(testBroadcast{noCommercial: tt.noCommercial})
			b.moveBroadcasts()
			require.Equal(t, 6, b.requests())
			b.suppress("blocked@example.test", domain.SuppressionCauseSoftBounce)
			b.suppress("bounced@example.test", domain.SuppressionCauseHardBounce)
			b.suppress("complained@example.test", domain.SuppressionCauseComplaint)
			for _, status := range []string{"pending", "unsubscribed"} {
				mustExec(t, b.db, `UPDATE contact_lists SET status = $1 WHERE contact_id = $2`, status, b.contactID(status+"@example.test"))
			}
			b.finishBroadcast(id)
			assert.Equal(t, tt.outcomes, queryStrings(t, b.db, `SELECT split_part(contact_email, '@', 1) || ' ' || status || COALESCE(' ' || cause, '') AS line FROM message_history ORDER BY line`))
			sent := 0
			for _, outcome := range tt.outcomes {
				if strings.HasSuffix(outcome, " sent") {
					sent++
				}
			}
			assert.Len(t, b.marketing.received(), sent)
			b.requireConsistent()
		})
	}
}

// Requirements: SEND-139.
func TestContactErasureOfAPausedBroadcastEmailHeldByALostServerIsFinishedLater(t *testing.T) {
	ctx := context.Background()
	b := newBroadcastBench(t)
	id := b.created(2, testBroadcast{})
	held := b.claimLetter().Request
	require.NoError(t, b.control.Pause(ctx, b.id, id))
	address := queryString(t, b.db, `SELECT email FROM contacts WHERE id = $1`, held.ContactID)
	b.eraseContact(held.ContactID)
	require.Equal(t, 1, b.dailyErasure(), "a server may still be sending it")
	require.NotEmpty(t, b.mentions(address))

	b.endLease(held.ID) // the server never came back
	assert.Zero(t, b.dailyErasure())
	b.requireForgotten(held.ContactID, address)
	require.NoError(t, b.control.Resume(ctx, b.id, id))
	b.finishBroadcast(id)
	assert.Equal(t, "skipped:contact_deleted", b.status(held.ID))
	require.Len(t, b.marketing.received(), 1)
	assert.NotContains(t, b.marketing.received()[0].Recipients, address)
	b.requireForgotten(held.ContactID, address)
}

// Requirements: SEND-141.
func TestRetentionOfAPausedBroadcastExpiresOnlyItsOldEmails(t *testing.T) {
	ctx := context.Background()
	b := newBroadcastBench(t)
	id := b.created(2, testBroadcast{})
	require.NoError(t, b.control.Pause(ctx, b.id, id))
	old := queryString(t, b.db, `UPDATE message_history SET created_at = created_at - INTERVAL '2 years' WHERE contact_email = 'reader1@example.test' RETURNING id`)
	assert.EqualValues(t, 1, b.emptyOldMessages(10))
	require.NoError(t, b.control.Resume(ctx, b.id, id))
	b.finishBroadcast(id)
	assert.Equal(t, "expired:expired_while_paused", b.status(old))
	require.Len(t, b.marketing.received(), 1)
	assert.Equal(t, []string{"reader2@example.test"}, b.marketing.received()[0].Recipients)
	b.requireConsistent()
}

// Requirements: SEND-147.
func TestBroadcastDueDuringTheCopyOfAnotherLeavesAfterIt(t *testing.T) {
	b := newBroadcastBench(t)
	b.addSubscribers("news", 2)
	first := b.addBroadcast(testBroadcast{id: "first", dueIn: -time.Minute})
	second := b.addBroadcast(testBroadcast{id: "second"})
	copied := newBarrier(t, "the audience of the first is copied")
	hookBroadcasts(t, repository.SendingHooks{AfterAudienceCopy: func(_ context.Context, broadcastID string) {
		if broadcastID == first {
			copied.hold()
		}
	}})
	b.start(sending.WorkerConfig{})
	copied.wait()
	b.never("the second leaves", func() bool { return b.broadcastField(second, "status") != "scheduled" })
	copied.open()
	b.eventually("both end", func() bool {
		b.broadcastsDue()
		return b.broadcastField(first, "status")+b.broadcastField(second, "status") == "processedprocessed"
	})
	assert.Len(t, b.marketing.received(), 4)
}

// The address goes to another reader between their two emails: each contact has its own, and the same
// mailbox gets both.
//
// Requirements: SEND-166.
func TestBroadcastAddressHandedOverDuringTheSendingWritesOncePerContact(t *testing.T) {
	ctx := context.Background()
	b := newBroadcastBench(t)
	id := b.created(4, testBroadcast{test: twoVariations(50)})
	b.sample(id)
	written := queryString(t, b.db, `SELECT contact_id FROM broadcast_recipients WHERE is_ab_sample ORDER BY recipient_rank LIMIT 1`)
	waiting := queryString(t, b.db, `SELECT contact_id FROM broadcast_recipients WHERE NOT is_ab_sample ORDER BY recipient_rank LIMIT 1`)
	address := queryString(t, b.db, `SELECT email FROM contacts WHERE id = $1`, written)
	mustExec(t, b.db, `UPDATE contacts SET email = 'moved@example.test' WHERE id = $1`, written)
	mustExec(t, b.db, `UPDATE contacts SET email = $2 WHERE id = $1`, waiting, address)
	require.NoError(t, b.control.ChooseWinner(ctx, b.id, id, "letter"))
	b.finishBroadcast(id)

	taken := map[string]int{}
	for _, message := range b.marketing.received() {
		require.Len(t, message.Recipients, 1)
		taken[message.Recipients[0]]++
	}
	assert.Equal(t, 2, taken[address], "one for each of its owners")
	assert.Zero(t, taken["moved@example.test"], "the first owner is not written to again")
	assert.Equal(t, 4, queryInt(t, b.db, `SELECT count(DISTINCT contact_id) FROM message_history WHERE status = 'sent'`))
	assert.Equal(t, []string{"sent 4"}, b.statuses())
}

// Requirements: SEND-167.
func TestBroadcastAddressChangeDuringTheQueueReachesNeitherAddress(t *testing.T) {
	b := newBroadcastBench(t)
	id := b.created(2, testBroadcast{})
	mustExec(t, b.db, `UPDATE contacts SET email = 'new@example.test' WHERE email = 'reader1@example.test'`)
	b.finishBroadcast(id)
	assert.Equal(t, []string{"sent 1", "skipped:address_changed 1"}, b.statuses())
	require.Len(t, b.marketing.received(), 1)
	assert.Equal(t, []string{"reader2@example.test"}, b.marketing.received()[0].Recipients)
}

// Requirements: SEND-169.
func TestBroadcastResubscriptionBeforeItsTurnReceivesIt(t *testing.T) {
	ctx := context.Background()
	b := newBroadcastBench(t)
	id := b.started(3, testBroadcast{})
	require.Equal(t, 3, b.copies(id))
	for _, address := range []string{"reader1@example.test", "reader2@example.test"} {
		_, err := b.repo.Unsubscribe(ctx, b.id, domain.SendUnsubscribe{Address: address, ListIDs: []string{"news"}, At: time.Now()})
		require.NoError(t, err)
	}
	require.Equal(t, 2, queryInt(t, b.db, `SELECT count(*) FROM contact_lists WHERE status = 'unsubscribed'`))
	_, err := b.repo.Subscribe(ctx, b.id, domain.SendSubscribe{Contact: b.contactID("reader1@example.test"), ListID: "news"})
	require.NoError(t, err)
	b.finishBroadcast(id)
	taken := map[string]int{}
	for _, message := range b.marketing.received() {
		taken[message.Recipients[0]]++
	}
	assert.Equal(t, map[string]int{"reader1@example.test": 1, "reader3@example.test": 1}, taken)
	b.requireConsistent()
}
