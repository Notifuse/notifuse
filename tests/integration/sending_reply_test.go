//go:build integration

package integration

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/repository"
	"github.com/Notifuse/notifuse/internal/service/sending"
)

// replied is a reply to an email, written now.
func replied(messageID string) domain.SendReturn {
	event := returned(domain.SendReturnKindReply, messageID)
	event.Detail, event.Source, event.ReplyMessageID = "", domain.WebhookSourceMailgun, uuid.NewString()+"@mail.test"
	return event
}

// newReplyBench returns a workspace whose automation stops on a reply, with a contact on its first step.
func newReplyBench(t *testing.T, nodes ...*domain.AutomationNode) *sendingBench {
	b := newSendingBench(t)
	b.addAutomation(domain.TemplateCategoryMarketing, nodes...)
	mustExec(t, b.db, `UPDATE automations SET exit_on_reply = true, stats = '{"enrolled": 1}'`)
	b.enrol(b.addContact("ada@example.test", "Ada"), nodes[0].ID)
	return b
}

// emailOf is the email that a step of a journey stored.
func (b *sendingBench) emailOf(node string) string {
	b.t.Helper()
	return queryString(b.t, b.db, `SELECT output->>'message_id' FROM automation_node_executions WHERE node_id = $1 AND output->>'message_id' IS NOT NULL`, node)
}

// journeys are the journeys and their status.
func (b *sendingBench) journeys() []string {
	b.t.Helper()
	return queryStrings(b.t, b.db, `SELECT id || ':' || status || COALESCE(':' || exit_reason, '') FROM contact_automations ORDER BY id`)
}

// stat is a counter of an automation.
func (b *sendingBench) stat(automation, name string) int {
	b.t.Helper()
	return queryInt(b.t, b.db, `SELECT COALESCE((stats->>$2)::int, 0) FROM automations WHERE id = $1`, automation, name)
}

func (b *sendingBench) marketingAttempt() {
	b.t.Helper()
	b.run(b.claim(domain.SendRoleMarketing, "mkt"))
}

// retryEffects makes the effects that failed due again.
func (b *sendingBench) retryEffects() {
	b.t.Helper()
	mustExec(b.t, b.db, `UPDATE outbox SET due_at = clock_timestamp() WHERE done_at IS NULL`)
	b.applyEffects()
}

// Requirements: SEND-027, SEND-089.
func TestReplyDuringAFailingExitStopsTheEmails(t *testing.T) {
	b := newReplyBench(t, emailStep("first", "wait"), delayStep("wait", "second"), emailStep("second", "pause"), delayStep("pause", ""))
	executor := b.newExecutor(b.admission)
	b.tick(executor)
	b.marketingAttempt()
	first := b.emailOf("first")
	require.Equal(t, "sent", b.status(first))
	b.journeyDue()
	b.tick(executor)
	second := b.emailOf("second")
	require.Equal(t, "pending", b.status(second))

	mustExec(t, b.db, `CREATE FUNCTION refuse_exit() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'no exit'; END $$`)
	mustExec(t, b.db, `CREATE TRIGGER refuse_exit BEFORE UPDATE ON contact_automations FOR EACH ROW WHEN (NEW.status = 'exited') EXECUTE FUNCTION refuse_exit()`)
	b.apply(replied(first))
	b.applyEffects()
	exits := func(condition string) int {
		return queryInt(t, b.db, `SELECT count(*) FROM outbox WHERE kind = 'automation_exit_on_reply' AND `+condition)
	}
	require.Equal(t, 1, exits(`done_at IS NULL AND attempts = 1`), "the exit failed")
	require.Contains(t, b.journey(), "/active")

	mustExec(t, b.db, `UPDATE outbox SET created_at = created_at - INTERVAL '10 days' WHERE kind = 'automation_exit_on_reply'`)
	b.retryEffects()
	require.Equal(t, 1, exits(`done_at IS NULL AND attempts = 2`), "it is still asked for after days of failures")

	b.marketingAttempt()
	assert.Equal(t, "skipped:automation_exited", b.status(second))
	assert.Len(t, b.marketing.received(), 1)

	mustExec(t, b.db, `DROP TRIGGER refuse_exit ON contact_automations`)
	b.retryEffects()
	assert.Equal(t, 1, exits(`done_at IS NOT NULL`))
	assert.Equal(t, []string{"journey:exited:replied"}, b.journeys())
	assert.Equal(t, 1, b.stat("auto", "exited"))
	assert.Equal(t, 1, b.stat("auto", "enrolled"))
	b.requireConsistent()
}

// Requirements: SEND-027.
func TestReplyStopsTheLastEmailOfAFinishedJourney(t *testing.T) {
	// finished returns a journey that ended by itself, whose first email left and whose last one waits.
	finished := func(t *testing.T) (b *sendingBench, first, last string) {
		b = newReplyBench(t, emailStep("first", "wait"), delayStep("wait", "last"), emailStep("last", ""))
		executor := b.newExecutor(b.admission)
		b.tick(executor)
		b.marketingAttempt()
		b.journeyDue()
		b.tick(executor)
		require.Equal(t, "/completed", b.journey())
		require.Equal(t, 1, b.stat("auto", "completed"))
		return b, b.emailOf("first"), b.emailOf("last")
	}
	requireExited := func(b *sendingBench) {
		b.t.Helper()
		assert.Equal(b.t, []string{"journey:exited:replied"}, b.journeys())
		assert.Equal(b.t, 1, b.stat("auto", "exited"))
		assert.Zero(b.t, b.stat("auto", "completed"), "a journey is counted once")
	}

	t.Run("waiting", func(t *testing.T) {
		b, first, last := finished(t)
		b.apply(replied(first))
		b.applyEffects()
		requireExited(b)
		b.marketingAttempt()
		assert.Equal(t, "skipped:automation_exited", b.status(last))
		assert.Len(t, b.marketing.received(), 1)
		b.requireConsistent()
	})

	t.Run("failed, then relaunched during the exit", func(t *testing.T) {
		b, first, last := finished(t)
		b.marketing.onMessage(answers("554 5.6.0 not this content"))
		b.marketingAttempt()
		require.Equal(t, "failed:provider_refused", b.status(last))
		b.marketing.onMessage(nil)
		received := len(b.marketing.received())
		b.apply(replied(first))
		locking := newBarrier(t, "the exit")
		repository.SetSendingHooks(&repository.SendingHooks{BeforeEffectLock: locking.hook})
		exit := inBackground(t, "the exit", b.applyEffects)
		locking.wait()
		repository.SetSendingHooks(nil)
		_, err := b.admission.Relaunch(context.Background(), b.id, last)
		require.NoError(t, err)
		locking.open()
		exit()
		requireExited(b)
		b.marketingAttempt()
		assert.Equal(t, "skipped:automation_exited", b.status(last))
		assert.Len(t, b.marketing.received(), received)
		b.requireConsistent()
	})

	t.Run("nothing left to send", func(t *testing.T) {
		b, first, last := finished(t)
		b.marketingAttempt()
		require.Equal(t, "sent", b.status(last))
		b.apply(replied(first))
		b.applyEffects()
		assert.Equal(t, []string{"journey:completed"}, b.journeys())
		assert.Equal(t, 1, b.stat("auto", "completed"))
		assert.Zero(t, b.stat("auto", "exited"))
	})
}

// Requirements: SEND-089.
func TestReplyDuringTheLastStepStopsItsEmail(t *testing.T) {
	b := newReplyBench(t, emailStep("first", "wait"), delayStep("wait", "last"), emailStep("last", ""))
	executor := b.newExecutor(b.admission)
	b.tick(executor)
	b.marketingAttempt()
	b.journeyDue()

	stored := newBarrier(t, "the end of the last step")
	repository.SetSendingHooks(&repository.SendingHooks{BeforeAdmissionCommit: stored.hook})
	run := inBackground(t, "the run", func() { b.tick(executor) })
	stored.wait()
	repository.SetSendingHooks(nil)
	b.apply(replied(b.emailOf("first")))
	exit := inBackground(t, "the exit", b.applyEffects)
	b.waitForLockWaiters(1)
	stored.open()
	run()
	exit()

	assert.Equal(t, []string{"journey:exited:replied"}, b.journeys())
	b.marketingAttempt()
	assert.Equal(t, "skipped:automation_exited", b.status(b.emailOf("last")))
	b.requireConsistent()
}

// Requirements: SEND-027.
func TestReplyToOneAutomationKeepsTheOthers(t *testing.T) {
	setup := func(t *testing.T) *sendingBench {
		b := newReplyBench(t, emailStep("mail", "wait"), delayStep("wait", ""))
		mustExec(t, b.db, `INSERT INTO automations (id, workspace_id, name, status, list_id, trigger_config, root_node_id, nodes, stats, exit_on_reply)
			SELECT 'other', workspace_id, 'Other', status, list_id, trigger_config, root_node_id, replace(nodes::text, '"auto"', '"other"')::jsonb, 'null', true FROM automations WHERE id = 'auto'`)
		mustExec(t, b.db, `INSERT INTO contact_automations (id, automation_id, contact_id, current_node_id, status, entered_at, scheduled_at, context)
			SELECT 'second', 'other', contact_id, current_node_id, status, entered_at, scheduled_at, context FROM contact_automations WHERE id = 'journey'`)
		b.tick(b.newExecutor(b.admission))
		require.Equal(t, 2, b.requests())
		return b
	}
	emailOfAutomation := func(b *sendingBench, automation string) string {
		return queryString(b.t, b.db, `SELECT id FROM message_history WHERE automation_id = $1`, automation)
	}
	// The reply already told that the email it answers left: only the others are attempted.
	attempts := func(b *sendingBench, waiting int) {
		b.t.Helper()
		require.Equal(b.t, waiting, b.requests())
		for range waiting {
			b.marketingAttempt()
		}
		require.Zero(b.t, b.requests())
	}

	t.Run("before the exit", func(t *testing.T) {
		b := setup(t)
		b.apply(replied(emailOfAutomation(b, "auto")))
		attempts(b, 1)
		assert.Equal(t, "sent", b.status(emailOfAutomation(b, "other")))
	})
	t.Run("after the exit", func(t *testing.T) {
		b := setup(t)
		b.apply(replied(emailOfAutomation(b, "auto")))
		b.applyEffects()
		assert.Equal(t, []string{"journey:exited:replied", "second:active"}, b.journeys())
		assert.Equal(t, 1, b.stat("auto", "exited"))
		attempts(b, 1)
		assert.Equal(t, "sent", b.status(emailOfAutomation(b, "other")))
		b.requireConsistent()
	})
	t.Run("to an email of no automation", func(t *testing.T) {
		b := setup(t)
		b.addNotification("order")
		id := b.sentOrder("ada@example.test")
		b.apply(replied(id))
		b.applyEffects()
		assert.Equal(t, []string{"journey:exited:replied", "second:exited:replied"}, b.journeys())
		assert.Equal(t, 1, b.stat("other", "exited"), "counters that were never set start there")
		attempts(b, 2)
		assert.Empty(t, b.marketing.received())
		b.requireConsistent()
	})
	t.Run("that does not stop on a reply", func(t *testing.T) {
		b := setup(t)
		mustExec(t, b.db, `UPDATE automations SET exit_on_reply = false WHERE id = 'auto'`)
		b.apply(replied(emailOfAutomation(b, "auto")))
		b.applyEffects()
		assert.Equal(t, []string{"journey:active", "second:active"}, b.journeys())
		attempts(b, 1)
		assert.Len(t, b.marketing.received(), 1)
	})
}

func TestReplyEffectSparesALaterJourney(t *testing.T) {
	for name, entered := range map[string]string{
		"entered after the reply":          `$1::timestamptz + INTERVAL '1 minute'`,
		"entered at the date of the reply": `$1::timestamptz`,
	} {
		t.Run(name, func(t *testing.T) {
			b := newReplyBench(t, emailStep("mail", "wait"), delayStep("wait", ""))
			executor := b.newExecutor(b.admission)
			b.tick(executor)
			b.marketingAttempt()
			first := b.emailOf("mail")
			event := replied(first)
			event.At = time.Now().Add(-5 * time.Minute).Truncate(time.Millisecond)
			mustExec(t, b.db, `UPDATE contact_automations SET entered_at = $1::timestamptz - INTERVAL '1 hour', status = 'completed', scheduled_at = NULL, current_node_id = NULL`, event.At)
			mustExec(t, b.db, `INSERT INTO contact_automations (id, automation_id, contact_id, current_node_id, status, entered_at, scheduled_at, context)
				SELECT 'later', automation_id, contact_id, 'mail', 'active', `+entered+`, clock_timestamp() - INTERVAL '1 second', '{}' FROM contact_automations WHERE id = 'journey'`, event.At)
			b.tick(executor)
			b.apply(event)

			second := queryString(t, b.db, `SELECT id FROM message_history WHERE id <> $1`, first)
			b.marketingAttempt()
			assert.Equal(t, "sent", b.status(second), "the reply that waits is older than the journey")
			b.applyEffects()
			assert.Equal(t, []string{"journey:completed", "later:active"}, b.journeys())
			assert.Zero(t, b.stat("auto", "exited"))
			b.requireConsistent()
		})
	}
}

func TestReplyThatThePreviousEngineStoredOnlyEndsTheJourney(t *testing.T) {
	b := newReplyBench(t, emailStep("mail", "wait"), delayStep("wait", ""))
	b.tick(b.newExecutor(b.admission))
	b.marketingAttempt()
	id := b.emailOf("mail")
	b.applyEffects()
	event := replied(id)
	stored := time.Now().Add(-5 * time.Minute).Truncate(time.Millisecond)
	mustExec(t, b.db, `INSERT INTO inbound_webhook_events (id, type, source, integration_id, recipient_email, message_id, timestamp, raw_payload, created_at)
		VALUES (gen_random_uuid(), 'reply', 'mailgun', $1, 'ada@example.test', $2, $3, '{}', $3)`, event.IntegrationID, event.ReplyMessageID, stored)
	mustExec(t, b.db, `UPDATE contact_automations SET entered_at = $1::timestamptz - INTERVAL '1 hour'`, stored)
	mustExec(t, b.db, `INSERT INTO contact_automations (id, automation_id, contact_id, current_node_id, status, entered_at, scheduled_at, context)
		SELECT 'later', automation_id, contact_id, current_node_id, 'active', $1::timestamptz + INTERVAL '1 minute', scheduled_at, '{}' FROM contact_automations WHERE id = 'journey'`, stored)

	b.apply(event)
	b.applyEffects()
	assert.Equal(t, []string{"journey:exited:replied", "later:active"}, b.journeys(), "the date of the reply is the one that was stored")
	assert.Equal(t, "timeline email.sent=1", b.told(id), "the reply is already in the timeline")
}

func TestReplyIsToldOnceAndEngagesItsContact(t *testing.T) {
	engaged := func(b *sendingBench) int {
		return queryInt(b.t, b.db, `SELECT count(*) FROM contact_engagement WHERE last_engaged_at > NOW() - INTERVAL '1 minute'`)
	}
	for kind, tt := range map[domain.SendReturnKind]struct {
		timeline string
		engaged  int
		journeys []string
	}{
		domain.SendReturnKindReply:     {`insert message_history email.replied {"type": {"new": "reply"}, "source": {"new": "mailgun"}}`, 1, []string{"journey:exited:replied"}},
		domain.SendReturnKindAutoReply: {`insert message_history email.auto_reply {"type": {"new": "auto_reply"}, "source": {"new": "mailgun"}}`, 0, []string{"journey:active"}},
	} {
		t.Run(string(kind), func(t *testing.T) {
			b := newReplyBench(t, emailStep("mail", "wait"), delayStep("wait", ""))
			b.tick(b.newExecutor(b.admission))
			b.marketingAttempt()
			id := b.emailOf("mail")
			b.applyEffects()
			mustExec(t, b.db, `DELETE FROM contact_engagement`)
			event := replied(id)
			event.Kind = kind
			b.apply(event)
			outcome, err := b.repo.ApplyReturn(context.Background(), b.id, event)
			require.NoError(t, err)
			require.Equal(t, domain.SendReturnKnown, outcome)
			b.applyEffects()
			assert.Equal(t, []string{tt.timeline}, b.timelineOf(id))
			assert.Equal(t, tt.engaged, engaged(b))
			assert.Equal(t, tt.journeys, b.journeys())
			b.requireConsistent()
		})
	}

	t.Run("two replies", func(t *testing.T) {
		b := newSendingBench(t)
		b.addNotification("order")
		id := b.sentOrder("ada@example.test")
		b.apply(replied(id))
		b.apply(replied(id))
		b.applyEffects()
		assert.Equal(t, "timeline email.replied=2 timeline email.sent=1", b.told(id))
	})
}

func TestReplyDuringTheAttemptProvesTheEmailLeft(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	id := b.send(order("ada@example.test", ""))
	answered := newBarrier(t, "the answer of the provider")
	sending.SetAttemptHooks(&sending.AttemptHooks{AfterTransmit: answered.hook})
	attempt := inBackground(t, "the attempt", func() { b.attempt() })
	answered.wait()
	b.apply(replied(id))
	assert.Equal(t, "sent", b.status(id))
	answered.open()
	attempt()
	assert.Equal(t, "sent", b.status(id))
	b.applyEffects()
	assert.Equal(t, "timeline email.replied=1 timeline email.sent=1", b.told(id))
	b.requireConsistent()
}
