//go:build integration

package integration

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/repository"
	"github.com/Notifuse/notifuse/internal/service"
	"github.com/Notifuse/notifuse/internal/service/sending"
	"github.com/Notifuse/notifuse/pkg/dkim"
	"github.com/Notifuse/notifuse/pkg/ratelimiter"
)

// ownerAuth lets every call in, as the owner of the workspace.
type ownerAuth struct{ domain.AuthService }

func (ownerAuth) AuthenticateUserForWorkspace(ctx context.Context, workspaceID string) (context.Context, *domain.User, *domain.UserWorkspace, error) {
	return ctx, &domain.User{ID: "owner"}, &domain.UserWorkspace{UserID: "owner", WorkspaceID: workspaceID, Role: "owner"}, nil
}

// sendingSource is a way to ask for an email, as its caller does.
type sendingSource struct {
	name      string
	ask       func() error
	recipient string
	marketing bool
}

// sources returns the five sources of direct emails, plugged into sender.
func (b *sendingBench) sources(sender domain.DirectSender) []sendingSource {
	b.t.Helper()
	ctx := context.Background()
	b.addNotification("order")
	b.addNotification("supabase_signup_1")
	mustExec(b.t, b.db, `UPDATE transactional_notifications SET integration_id = 'supabase' WHERE id = 'supabase_signup_1'`)
	signature := []byte("the signature key of the hook of the test")
	b.change(func(w *domain.Workspace) {
		w.Integrations = append(w.Integrations, domain.Integration{ID: "supabase", Name: "Supabase", Type: domain.IntegrationTypeSupabase,
			SupabaseSettings: &domain.SupabaseIntegrationSettings{AuthEmailHook: domain.SupabaseAuthEmailHookSettings{
				SignatureKey: "v1,whsec_" + base64.StdEncoding.EncodeToString(signature),
			}}})
	})
	b.addAutomation(domain.TemplateCategoryMarketing, emailStep("mail", ""))
	b.addTemplate("confirm", domain.TemplateCategoryOptIn, `Hello {{ contact.first_name }}, <a href="{{ confirm_subscription_url }}">confirm</a>`)
	mustExec(b.t, b.db, `INSERT INTO lists (id, name, description, is_public, is_double_optin, double_optin_template) VALUES ('optin', 'Opt-in', '', true, true, '{"id": "confirm", "version": 1}')`)

	notifications := repository.NewTransactionalNotificationRepository(b.workspaces)
	contacts, lists, history := repository.NewContactRepository(b.workspaces), repository.NewListRepository(b.workspaces), repository.NewMessageHistoryRepository(b.workspaces)
	// No email service: an email that did not go through the engine would panic.
	transactional := service.NewTransactionalNotificationService(notifications, history, nil, nil, nil, ownerAuth{}, b.log, b.workspaces, lists, "https://api.acme.test")
	transactional.SetDirectSender(sender)
	subscriptions := service.NewListService(lists, b.workspaces, repository.NewContactListRepository(b.workspaces), contacts, history, ownerAuth{}, nil, b.log, "https://api.acme.test", nil)
	subscriptions.SetDirectSender(sender)
	supabase := service.NewSupabaseService(b.workspaces, nil, nil, lists, nil, b.templates, nil, notifications, transactional, repository.NewInboundWebhookEventRepository(b.workspaces), b.log)
	limiter := ratelimiter.NewRateLimiter()
	b.t.Cleanup(limiter.Stop)
	relay := service.NewSMTPBridgeHandlerService(nil, transactional, b.workspaces, b.log, []byte(sendingSecret), limiter)

	return []sendingSource{
		{"API", func() error {
			_, err := transactional.SendNotification(ctx, b.id, domain.TransactionalNotificationSendParams{
				ID: "order", Contact: &domain.Contact{Email: "api@example.test"}, Data: domain.MapOfAny{"order": "42"},
			})
			return err
		}, "api@example.test", false},
		{"SMTP relay", func() error {
			return relay.HandleMessage("owner", "app@acme.test", []string{"relay@example.test"}, []byte("Message-ID: <relay-1@acme.test>\r\nContent-Type: text/plain\r\n\r\n"+
				`{"workspace_id": "`+b.id+`", "notification": {"id": "order", "contact": {"email": "relay@example.test"}, "data": {"order": "42"}}}`))
		}, "relay@example.test", false},
		{"authentication hook", func() error {
			payload := `{"user": {"id": "u1", "email": "hook@example.test"}, "email_data": {"token": "123456", "email_action_type": "signup"}}`
			at := fmt.Sprint(time.Now().Unix())
			mac := hmac.New(sha256.New, signature)
			_, _ = mac.Write([]byte("event-1." + at + "." + payload))
			return supabase.ProcessAuthEmailHook(ctx, b.id, "supabase", []byte(payload), "event-1", at, "v1,"+base64.StdEncoding.EncodeToString(mac.Sum(nil)))
		}, "hook@example.test", false},
		{"sign-up", func() error {
			return subscriptions.SubscribeToLists(ctx, &domain.SubscribeToListsRequest{WorkspaceID: b.id, Contact: domain.Contact{Email: "signup@example.test"}, ListIDs: []string{"optin"}}, false)
		}, "signup@example.test", false},
		{"automation", func() error {
			b.enrol(b.addContact("journey@example.test", "Ada"), "mail")
			_, err := b.newExecutor(sender).ProcessBatch(ctx, 50)
			return err
		}, "journey@example.test", true},
	}
}

// Requirements: SEND-001, SEND-179.
func TestDirectSendReachesTheProvider(t *testing.T) {
	b := newSendingBench(t)
	private, _, err := dkim.GenerateRSA2048()
	require.NoError(t, err)
	sealed, err := dkim.EncryptPrivateKey(private, sendingSecret)
	require.NoError(t, err)
	b.change(func(w *domain.Workspace) {
		w.Settings.DKIMKeys = []domain.DKIMKey{{Domain: "acme.test", Selector: "nf1", Status: domain.DKIMKeyStatusPublished, EncryptedPrivateKey: sealed}}
	})
	mustExec(t, b.db, `INSERT INTO webhook_subscriptions (id, name, url, secret, enabled, settings) VALUES ('hook', 'Hook', 'https://hook.test', 's', true, '{"event_types": ["email.sent"]}')`)
	b.start(sending.WorkerConfig{})

	for _, source := range b.sources(b.admission) {
		t.Run(source.name, func(t *testing.T) {
			relay := b.transactional
			if source.marketing {
				relay = b.marketing
			}
			before := len(relay.received())
			require.NoError(t, source.ask())
			b.eventually("the email reaches the relay", func() bool { return len(relay.received()) == before+1 })
			message := relay.received()[before]
			assert.Equal(t, []string{source.recipient}, message.Recipients)
			assert.Contains(t, message.Data, "DKIM-Signature:")
			assert.Contains(t, message.Data, "text/plain")
			assert.Contains(t, message.Data, "text/html")

			id := queryString(t, b.db, `SELECT id FROM message_history WHERE contact_email = $1`, source.recipient)
			b.eventually("the email is recorded", func() bool { return b.status(id) == "sent" })
			b.eventually("the timeline and the webhook follow", func() bool {
				return queryInt(t, b.db, `SELECT count(*) FROM contact_timeline WHERE entity_id = $1 AND kind = 'email.sent'`, id) == 1 &&
					queryInt(t, b.db, `SELECT count(*) FROM webhook_deliveries WHERE event_type = 'email.sent' AND payload->>'message_id' = $1`, id) == 1
			})
		})
	}
	assert.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM email_queue`))
	b.requireConsistent()
}

// Requirements: SEND-103.
func TestDirectSendInDemoModeCreatesNoRequest(t *testing.T) {
	b := newSendingBench(t)
	for _, source := range b.sources(b.newAdmission(b.builder, b.index, true)) {
		err := source.ask()
		switch source.name {
		case "sign-up", "automation":
			assert.NoError(t, err, "the contact goes on without the email")
		default:
			assert.ErrorIs(t, err, domain.ErrSendingDemo, "source %s", source.name)
		}
	}
	assert.Zero(t, b.requests())
	assert.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM message_history`))
	assert.Equal(t, "/completed", b.journey())
	assert.Equal(t, []string{"journey@example.test", "signup@example.test"}, queryStrings(t, b.db, `SELECT email FROM contacts ORDER BY email`))
	assert.Equal(t, "pending", queryString(t, b.db, `SELECT status FROM contact_lists WHERE list_id = 'optin'`))
}
