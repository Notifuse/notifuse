//go:build integration

package integration

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service/sending"
)

// These tests let the engine send from a database that version 46.0 left and the upgrade converted.

// newV46Senders returns an installation of version 46.0, and what will send for its workspace, with the list "news", the template "letter"
// and the automation "welcome", and one contact per name, with its status on the list.
func newV46Senders(t *testing.T, contacts map[string]string) (*v46Installation, *sendingBench) {
	t.Helper()
	system := newV46Installation(t)
	system.cfg.Security.SecretKey = sendingSecret
	id, db := system.workspace(t)
	execSQL(t, db, `INSERT INTO lists (id, name, description) VALUES ('news', 'News', '')`)
	bench := newSendingBench(t).serve(id, db)
	bench.addTemplate("letter", domain.TemplateCategoryMarketing, `Hello {{ contact.first_name }}`)
	execSQL(t, db, `UPDATE templates SET email = email - 'sender_id'`)
	for name, status := range contacts {
		execSQL(t, db, `INSERT INTO contacts (id, email, first_name) VALUES (gen_random_uuid(), $1::text || '@example.test', $1::text)`, name)
		execSQL(t, db, `INSERT INTO contact_lists (contact_id, list_id, status) SELECT id, 'news', $2 FROM contacts WHERE first_name = $1`, name, status)
	}
	insertV45Automation(t, db, id, "welcome", "", map[string]interface{}{}, "", []map[string]interface{}{})
	execSQL(t, db, `INSERT INTO contact_automations (id, automation_id, contact_id, status, entered_at)
		SELECT 'journey-' || first_name, 'welcome', id, 'completed', now() - interval '1 hour' FROM contacts`)
	return system, bench
}

// serve upgrades the installation, then lets the engine send for its workspace. Its marketing
// emails go through the integration "smtp", the one of the previous version.
func (s *v46Installation) serve(t *testing.T, b *sendingBench) {
	t.Helper()
	execSQL(t, b.db, `UPDATE broadcasts SET workspace_id = $1`, b.id)
	require.NoError(t, s.upgrade(context.Background()))
	b.change(func(workspace *domain.Workspace) {
		smtp := smtpIntegration("smtp", b.marketing)
		smtp.EmailProvider.Senders = []domain.EmailSender{{ID: "team", Email: "team@example.test", Name: "Team", IsDefault: true}}
		workspace.Integrations = domain.Integrations{workspace.Integrations[0], smtp}
		workspace.Settings.MarketingEmailProviderID = "smtp"
	})
	require.NoError(t, b.index.WorkAdded(context.Background(), b.id, domain.SendRoleMarketing))
}

// Requirements: SEND-051, SEND-108, SEND-110, SEND-192.
func TestUpgradedInstallationSendsWhatWaitedAndKeepsRefusals(t *testing.T) {
	system, b := newV46Senders(t, map[string]string{
		"ada": "active", "grace": "active", "left": "unsubscribed", "early": "unsubscribed", "bounced": "bounced", "complained": "complained",
	})
	insertV46Broadcast(t, b.db, "campaign", "scheduled", v46ScheduleAt(time.Now().In(time.FixedZone("Tokyo", 9*3600)).Add(-2*time.Minute)))
	insertV46AutomationEmail(t, b.db, "to-ada", "pending", 0)
	insertV46AutomationEmail(t, b.db, "to-bounced", "pending", 0)
	execSQL(t, b.db, `UPDATE email_queue q SET contact_id = c.id, contact_email = c.email FROM contacts c WHERE q.message_id = 'to-bounced' AND c.first_name = 'bounced'`)

	// The oldest emails do not say their list: the one of their automation holds the refusal.
	insertV46AutomationEmail(t, b.db, "to-early", "pending", 0)
	execSQL(t, b.db, `UPDATE email_queue q SET contact_id = c.id, contact_email = c.email, payload = payload - 'list_id' FROM contacts c WHERE q.message_id = 'to-early' AND c.first_name = 'early'`)
	execSQL(t, b.db, `UPDATE automations SET list_id = 'news'`)

	system.serve(t, b)
	b.start(sending.WorkerConfig{})
	b.eventually("the broadcast leaves", func() bool { return b.broadcastField("campaign", "copy_state") == "ready" })
	assert.Equal(t, []string{"ada@example.test", "grace@example.test"}, b.recipients("campaign"))
	b.eventually("the automation emails are settled", func() bool {
		return b.status("to-ada") != "pending" && b.status("to-bounced") != "pending" && b.status("to-early") != "pending"
	})
	assert.Equal(t, "sent", b.status("to-ada"))
	assert.Equal(t, "skipped:soft_bounce_block", b.status("to-bounced"))
	assert.Equal(t, "skipped:unsubscribed", b.status("to-early"))
	b.eventually("the broadcast ends", func() bool { return b.broadcastField("campaign", "status") == "completed" })
	assert.Equal(t, []string{"ada@example.test sent", "grace@example.test sent"},
		queryStrings(t, b.db, `SELECT contact_email || ' ' || status FROM message_history WHERE broadcast_id = 'campaign' ORDER BY 1`))
	assert.Len(t, b.marketing.received(), 3, "the two of the broadcast, and the one of the automation")

	// Lifting the block of an address does not subscribe anyone again.
	require.True(t, b.lift("bounced@example.test", domain.SuppressionCauseSoftBounce))
	execSQL(t, b.db, `INSERT INTO broadcasts (id, workspace_id, name, status, audience, test_settings, commercial, scheduled_at, next_due_at, created_at, updated_at)
		SELECT 'second', workspace_id, name, 'scheduled', audience, test_settings, commercial, now(), now(), now(), now() FROM broadcasts WHERE id = 'campaign'`)
	require.NoError(t, b.index.WorkAdded(context.Background(), b.id, domain.SendRoleMarketing))
	b.eventually("the second broadcast leaves", func() bool { return b.broadcastField("second", "copy_state") == "ready" })
	assert.Equal(t, []string{"ada@example.test", "grace@example.test"}, b.recipients("second"))
}

// The upgrade ends, and the server stops before it sends anything. It starts again three days later.
//
// Requirements: SEND-109.
func TestBroadcastMissedAfterTheUpgradeWaitsForItsUser(t *testing.T) {
	system, b := newV46Senders(t, map[string]string{"ada": "active"})
	insertV46Broadcast(t, b.db, "campaign", "scheduled", v46ScheduleAt(time.Now().Add(time.Hour)))
	insertV46Broadcast(t, b.db, "later", "scheduled", v46ScheduleAt(time.Now().Add(71*time.Hour)))
	system.serve(t, b)
	require.Equal(t, "scheduled", b.broadcastField("campaign", "status"), "the upgrade finds it on time")

	execSQL(t, b.db, `UPDATE broadcasts SET scheduled_at = scheduled_at - interval '3 days', next_due_at = next_due_at - interval '3 days'`)
	b.start(sending.WorkerConfig{})
	b.eventually("the broadcast on time leaves", func() bool { return b.broadcastField("later", "copy_state") == "ready" })
	b.eventually("the late one is paused", func() bool { return b.broadcastField("campaign", "status") == "paused" })
	assert.Equal(t, "late", b.broadcastField("campaign", "pause_cause"))
	assert.Zero(t, b.copies("campaign"))
}

// The marketing provider changes right after the upgrade. An email that the previous version may
// have handed over tries again through the same provider, and only there.
//
// Requirements: SEND-095, SEND-108, SEND-142.
func TestAutomationEmailInFlightDuringTheUpgradeKeepsItsProvider(t *testing.T) {
	system, b := newV46Senders(t, map[string]string{"ada": "active"})
	insertV46AutomationEmail(t, b.db, "waiting", "pending", 0)
	insertV46AutomationEmail(t, b.db, "in-flight", "processing", 1)
	insertV46AutomationEmail(t, b.db, "tried", "pending", 1)

	system.serve(t, b)
	other := newSendingRelay(t)
	b.change(func(workspace *domain.Workspace) {
		integration := smtpIntegration("other", other)
		integration.EmailProvider.Senders = []domain.EmailSender{{ID: "team", Email: "team@example.test", Name: "Team", IsDefault: true}}
		workspace.Integrations = append(workspace.Integrations, integration)
		workspace.Settings.MarketingEmailProviderID = "other"
	})
	b.start(sending.WorkerConfig{})
	b.eventually("nothing waits", func() bool { return b.requests() == 0 })
	assert.Equal(t, []string{"sent", "sent", "sent"}, []string{b.status("waiting"), b.status("in-flight"), b.status("tried")})
	assert.Len(t, b.marketing.received(), 2, "those that may have left")
	assert.Len(t, other.received(), 1, "the one that never did")
	b.requireConsistent()
}

// The previous version kept no list of whom a broadcast went to: one it finished cannot send its
// failures again.
//
// Requirements: SEND-144.
func TestBroadcastOfThePreviousVersionIsNotRelaunched(t *testing.T) {
	system, b := newV46Senders(t, map[string]string{"ada": "active"})
	insertV46Broadcast(t, b.db, "finished", "processed", `{}`)
	execSQL(t, b.db, `UPDATE broadcasts SET enqueued_count = 1, completed_at = now() - interval '1 hour' WHERE id = 'finished'`)
	execSQL(t, b.db, `INSERT INTO message_history (id, contact_email, contact_id, broadcast_id, list_id, template_id, template_version, channel, message_data, sent_at, failed_at)
		SELECT 'failure', email, id, 'finished', 'news', 'letter', 1, 'email', '{}', now() - interval '1 hour', now() - interval '1 hour' FROM contacts`)

	system.serve(t, b)
	var refused *domain.ErrBroadcastActionRefused
	require.ErrorAs(t, b.relaunch("finished"), &refused)
	b.start(sending.WorkerConfig{})
	b.broadcastsDue()
	b.moveBroadcasts()
	assert.Equal(t, 0, b.requests())
	assert.Empty(t, b.marketing.received())
	assert.Equal(t, "completed", b.broadcastField("finished", "status"))
}

// A provider reports deliveries late. One from before the bounce says nothing about the address,
// however many bounces the previous version kept; one from after it does.
//
// Requirements: SEND-110, SEND-192.
func TestLateDeliveryAfterTheUpgradeKeepsTheBlock(t *testing.T) {
	kept := map[string]int{"none": 0, "two": 2, "five": 5}
	system, b := newV46Senders(t, map[string]string{"none": "bounced", "two": "bounced", "five": "bounced"})
	execSQL(t, b.db, `UPDATE contact_lists SET updated_at = now() - interval '1 day'`)
	for name, bounces := range kept {
		execSQL(t, b.db, `INSERT INTO inbound_webhook_events (id, type, source, integration_id, recipient_email, contact_id, message_id, timestamp, raw_payload, bounce_type, bounce_category, created_at)
			SELECT gen_random_uuid(), 'bounce', 'mailgun', 'smtp', c.email, c.id, $1::text || n, now() - interval '30 hours', '{}', 'Failed', 'temporary', now()
			FROM contacts c, generate_series(1, $2::int) n WHERE c.first_name = $1`, name, bounces)
	}
	execSQL(t, b.db, `INSERT INTO message_history (id, contact_email, contact_id, automation_id, template_id, template_version, channel, message_data, sent_at)
		SELECT m || first_name, email, id, 'welcome', 'letter', 1, 'email', '{}', now() - interval '3 days' FROM contacts, unnest(ARRAY['before-', 'after-']) m`)
	system.serve(t, b)

	delivered := func(message, name string, at time.Time) {
		event := returned(domain.SendReturnKindDelivered, message+name)
		event.IntegrationID, event.Address, event.At, event.Detail = "smtp", name+"@example.test", at, ""
		b.apply(event)
	}
	for name := range kept {
		address := name + "@example.test"
		require.Equal(t, "soft_bounce:migration", b.blocks(address), name)
		delivered("before-", name, time.Now().Add(-48*time.Hour))
		assert.Equal(t, "soft_bounce:migration", b.blocks(address), "%s, delivered before the bounce", name)
		delivered("after-", name, time.Now().Add(-time.Hour))
		assert.Empty(t, b.blocks(address), "%s, delivered since", name)
	}
}
