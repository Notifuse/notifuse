//go:build integration

package integration

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	inboundhttp "github.com/Notifuse/notifuse/internal/http"
	"github.com/Notifuse/notifuse/internal/repository"
	"github.com/Notifuse/notifuse/internal/service"
	"github.com/Notifuse/notifuse/internal/service/sending"
)

// webhooks opens the route of the providers, and returns what delivers to it for the integration
// "tx". The engine bounds each delivery by budget.
func (b *sendingBench) webhooks(budget time.Duration) (deliver func(body string) int) {
	b.t.Helper()
	received := service.NewInboundWebhookEventService(repository.NewInboundWebhookEventRepository(b.workspaces), ownerAuth{}, b.log, b.workspaces,
		repository.NewMessageHistoryRepository(b.workspaces))
	handler := inboundhttp.NewInboundWebhookEventHandler(received, received, func() ([]byte, error) { return []byte(sendingSecret), nil }, nil, b.log)
	received.SetReturns(sending.NewReturns(b.repo, service.SameAddress, 3, b.log), budget)
	mux := http.NewServeMux()
	handler.RegisterRoutes(mux)
	server := httptest.NewServer(mux)
	b.t.Cleanup(server.Close)
	return func(body string) int {
		response, err := http.Post(server.URL+"/webhooks/email?provider=any&integration_id=tx&workspace_id="+b.id, "application/json", strings.NewReader(body))
		if err != nil {
			b.t.Errorf("the delivery got no answer: %v", err)
			return 0
		}
		_ = response.Body.Close()
		return response.StatusCode
	}
}

// receivesFrom makes "tx" an integration of another provider. Its emails left before.
func (b *sendingBench) receivesFrom(kind domain.EmailProviderKind, secret string) {
	b.t.Helper()
	b.change(func(workspace *domain.Workspace) {
		integration := workspace.GetIntegrationByID("tx")
		require.NotNil(b.t, integration)
		integration.EmailProvider.Kind, integration.WebhookSecret = kind, secret
	})
}

// providerUnsubscribe gives the engine the unsubscribe that a provider reports for an email. Two with
// the same date are the same event, delivered again.
func (b *sendingBench) providerUnsubscribe(messageID, address string, at time.Time) {
	b.t.Helper()
	at = at.Truncate(time.Second)
	event := domain.SendReturn{Kind: domain.SendReturnKindUnsubscribe, EventID: domain.ProviderEventID("tx", domain.WebhookSourceSMTP, domain.EmailEventUnsubscribe, messageID, at.String()),
		IntegrationID: "tx", MessageID: messageID, Address: address, At: at}
	require.NoError(b.t, sending.NewReturns(b.repo, service.SameAddress, 3, b.log).Receive(context.Background(),
		domain.SendDelivery{WorkspaceID: b.id, IntegrationID: "tx", Provider: domain.EmailProviderKindSMTP, Events: []domain.SendReturn{event}}))
}

// sendGridEvent is a refusal by default. fields are added, or replace.
func sendGridEvent(address, messageID string, fields map[string]any) string {
	event := map[string]any{"event": "bounce", "type": "bounce", "email": address, "timestamp": time.Now().Unix(), "sg_event_id": uuid.NewString(),
		"notifuse_message_id": messageID, "reason": "550 5.1.1 unknown", "bounce_classification": "Invalid Address"}
	for name, value := range fields {
		event[name] = value
	}
	encoded, _ := json.Marshal(event)
	return string(encoded)
}

func sendGridDelivery(events ...string) string { return "[" + strings.Join(events, ",") + "]" }

// appliedReturns records the emails whose events are applied for the first time.
type appliedReturns struct {
	mu  sync.Mutex
	ids []string
}

func (a *appliedReturns) add(messageID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.ids = append(a.ids, messageID)
}

func (a *appliedReturns) take() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	ids := a.ids
	a.ids = nil
	return ids
}

// Requirements: SEND-028, SEND-086, SEND-124.
func TestProviderFailureInTheMiddleOfADeliveryKeepsTheOthers(t *testing.T) {
	b := newSendingBench(t)
	b.listen()
	b.addNotification("order")
	var ids, events []string
	for _, address := range []string{"ada@example.test", "bob@example.test", "eve@example.test"} {
		id := b.sentOrder(address)
		ids, events = append(ids, id), append(events, sendGridEvent(address, id, nil))
	}
	b.receivesFrom(domain.EmailProviderKindSendGrid, "")
	deliver := b.webhooks(time.Minute)

	var applied appliedReturns
	repository.SetSendingHooks(&repository.SendingHooks{BeforeReturnCommit: func(_ context.Context, id string) { applied.add(id) }})
	release := b.holdLock(`SELECT 1 FROM message_history WHERE id = $1 FOR UPDATE`, ids[1])
	var code int
	finish := inBackground(t, "the delivery", func() { code = deliver(sendGridDelivery(events...)) })
	b.waitForLockWaiters(1)
	finish()
	assert.Equal(t, http.StatusServiceUnavailable, code)
	assert.Equal(t, []string{ids[0], ids[2]}, applied.take())
	assert.Empty(t, b.blocks("bob@example.test"))

	release()
	assert.Equal(t, http.StatusOK, deliver(sendGridDelivery(events...)))
	assert.Equal(t, ids[1:2], applied.take(), "only the one that failed")
	b.applyEffects()
	for i, address := range []string{"ada@example.test", "bob@example.test", "eve@example.test"} {
		assert.Equal(t, "hard_bounce:provider_webhook", b.blocks(address))
		assert.Equal(t, "timeline email.bounced=1 timeline email.sent=1 timeline email.updated=1 webhook email.bounced=1 webhook email.sent=1", b.told(ids[i]))
	}
	b.requireConsistent()
}

// Requirements: SEND-028.
func TestDeliveryLongerThanItsBudgetEndsAfterRedeliveries(t *testing.T) {
	const budget = time.Second
	b := newSendingBench(t)
	b.addNotification("order")
	id := b.sentOrder("ada@example.test")
	b.receivesFrom(domain.EmailProviderKindSendGrid, "")
	deliver := b.webhooks(budget)
	// Two of them do not fit in a budget.
	repository.SetSendingHooks(&repository.SendingHooks{BeforeReturnCommit: func(context.Context, string) { time.Sleep(budget * 6 / 10) }})

	var events []string
	for range 4 {
		events = append(events, sendGridEvent("ada@example.test", id, map[string]any{"event": "delivered"}))
	}
	known, passes := 0, 0
	for {
		code := deliver(sendGridDelivery(events...))
		passes++
		now := queryInt(t, b.db, `SELECT count(*) FROM provider_events`)
		require.Greater(t, now, known, "each pass goes further")
		known = now
		if code == http.StatusOK {
			break
		}
		require.Equal(t, http.StatusServiceUnavailable, code)
		require.Less(t, known, len(events))
	}
	assert.Equal(t, len(events), known)
	assert.Greater(t, passes, 1, "one pass was not enough")
	assert.Equal(t, "delivered", b.deliveryState(id))
}

// Requirements: SEND-086, SEND-111.
func TestConnectionLostDuringACommitIsDeliveredAgain(t *testing.T) {
	b := newSendingBench(t)
	b.listen()
	b.addNotification("order")
	id := b.sentOrder("ada@example.test")
	b.receivesFrom(domain.EmailProviderKindSendGrid, "")
	deliver := b.webhooks(time.Minute)
	delivery := sendGridDelivery(sendGridEvent("ada@example.test", id, nil))

	// A deferred trigger runs inside the commit.
	mustExec(t, b.db, `CREATE FUNCTION cut_the_connection() RETURNS TRIGGER AS $$ BEGIN PERFORM pg_terminate_backend(pg_backend_pid()); RETURN NULL; END; $$ LANGUAGE plpgsql`)
	mustExec(t, b.db, `CREATE CONSTRAINT TRIGGER cut_the_connection AFTER INSERT ON provider_events DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION cut_the_connection()`)
	var written appliedReturns
	repository.SetSendingHooks(&repository.SendingHooks{BeforeReturnCommit: func(_ context.Context, id string) { written.add(id) }})
	assert.Equal(t, http.StatusServiceUnavailable, deliver(delivery))
	assert.Equal(t, []string{id}, written.take(), "everything was written when the connection was lost")
	assert.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM provider_events`))

	mustExec(t, b.db, `DROP TRIGGER cut_the_connection ON provider_events`)
	for range 2 {
		assert.Equal(t, http.StatusOK, deliver(delivery))
	}
	assert.Equal(t, []string{id}, written.take(), "applied once")
	b.applyEffects()
	assert.Equal(t, "timeline email.bounced=1 timeline email.sent=1 timeline email.updated=1 webhook email.bounced=1 webhook email.sent=1", b.told(id))
	b.requireConsistent()
}

// Requirements: SEND-088.
func TestContentRefusalsKeepTheAddressOpen(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	var ids []string
	for range 6 {
		ids = append(ids, b.sentOrder("ada@example.test"))
	}
	b.receivesFrom(domain.EmailProviderKindSendGrid, "")
	deliver := b.webhooks(time.Minute)
	var refusals []string
	for _, id := range ids[:5] {
		refusals = append(refusals, sendGridEvent("ada@example.test", id, map[string]any{"type": "blocked", "reason": "550 looks like spam", "bounce_classification": "Content"}))
	}
	require.Equal(t, http.StatusOK, deliver(sendGridDelivery(refusals...)))
	assert.Equal(t, 5, queryInt(t, b.db, `SELECT count(*) FROM provider_events`))
	assert.Empty(t, b.blocks("ada@example.test"))
	assert.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM soft_bounces`))

	require.Equal(t, http.StatusOK, deliver(sendGridDelivery(sendGridEvent("ada@example.test", ids[5], nil))))
	assert.Equal(t, "hard_bounce:provider_webhook", b.blocks("ada@example.test"))
}

// Requirements: SEND-094, SEND-185.
func TestMailgunTokenUsedByAnotherEventIsRefused(t *testing.T) {
	const key = "signing-key"
	b := newSendingBench(t)
	b.addNotification("order")
	id := b.sentOrder("ada@example.test")
	b.receivesFrom(domain.EmailProviderKindMailgun, key)
	deliver := b.webhooks(time.Minute)
	signed := func(key, token, event, eventID string) string {
		timestamp := strconv.FormatInt(time.Now().Unix(), 10)
		mac := hmac.New(sha256.New, []byte(key))
		_, _ = mac.Write([]byte(timestamp + token))
		return fmt.Sprintf(`{"signature":{"timestamp":%q,"token":%q,"signature":%q},"event-data":{"event":%q,"id":%q,"timestamp":%s,"recipient":"ada@example.test","user-variables":{"notifuse_message_id":%q}}}`,
			timestamp, token, hex.EncodeToString(mac.Sum(nil)), event, eventID, timestamp, id)
	}
	assert.Equal(t, http.StatusUnauthorized, deliver(signed("another-key", "one", "complained", "a")))
	assert.Equal(t, http.StatusOK, deliver(signed(key, "one", "delivered", "a")))
	assert.Equal(t, http.StatusOK, deliver(signed(key, "one", "delivered", "a")), "the same delivery again")
	assert.Equal(t, http.StatusUnauthorized, deliver(signed(key, "one", "complained", "b")), "a forged one")
	assert.Equal(t, "delivered", b.deliveryState(id))
	assert.Empty(t, b.blocks("ada@example.test"))
	assert.Equal(t, http.StatusOK, deliver(signed(key, "two", "complained", "b")))
	assert.Equal(t, "complained", b.deliveryState(id))
}

// Requirements: SEND-086, SEND-127.
func TestEventStoredButNotAppliedByThePreviousEngineIsApplied(t *testing.T) {
	// What the previous engine had written when it stopped, one more thing each time.
	stages := []string{"nothing", "the event", "the email", "the list"}
	for stage, name := range stages {
		t.Run("it wrote "+name, func(t *testing.T) {
			b := newListsBench(t)
			b.listen()
			mustExec(t, b.db, `INSERT INTO message_history (id, contact_email, contact_id, list_id, template_id, template_version, channel, message_data, sent_at, created_at, updated_at)
				VALUES ('old', 'ada@example.test', $1, 'news', 'tpl', 1, 'email', '{}', NOW() - interval '1 hour', NOW(), NOW())`, b.ada.ID)
			b.receivesFrom(domain.EmailProviderKindSendGrid, "")
			event := sendGridEvent("ada@example.test", "old", map[string]any{"sg_event_id": "stored"})
			if stage >= 1 {
				mustExec(t, b.db, `INSERT INTO inbound_webhook_events (id, type, source, integration_id, recipient_email, message_id, timestamp, raw_payload, created_at)
					VALUES ($1, 'bounce', 'sendgrid', 'tx', 'ada@example.test', 'old', NOW(), '{}', NOW())`,
					domain.ProviderEventID("tx", domain.WebhookSourceSendGrid, domain.EmailEventBounce, "stored"))
			}
			if stage >= 2 {
				mustExec(t, b.db, `UPDATE message_history SET bounced_at = NOW(), updated_at = NOW() WHERE id = 'old'`)
			}
			if stage >= 3 {
				mustExec(t, b.db, `UPDATE contact_lists SET status = 'bounced', updated_at = NOW() WHERE contact_id = $1`, b.ada.ID)
			}
			b.imports("ada@example.test", "news")

			deliver := b.webhooks(time.Minute)
			for range 2 {
				require.Equal(t, http.StatusOK, deliver(sendGridDelivery(event)))
			}
			b.applyEffects()
			assert.Equal(t, "hard_bounce:provider_webhook", b.blocks("ada@example.test"))
			assert.Equal(t, 1, queryInt(t, b.db, `SELECT count(*) FROM message_history WHERE id = 'old' AND bounced_at IS NOT NULL`))
			told := 1
			if stage >= 2 {
				told = 0 // the previous engine did, with its own write of the email
			}
			assert.Equal(t, told, queryInt(t, b.db, `SELECT count(*) FROM contact_timeline WHERE entity_id = 'old' AND kind = 'email.bounced'`))
			b.requireConsistent()
		})
	}
}

func TestProviderUnsubscribeOfAnEmailOfThePreviousEngineFollowsItsContact(t *testing.T) {
	b := newListsBench(t)
	old := func(id string, listID any) {
		mustExec(t, b.db, `INSERT INTO message_history (id, contact_email, contact_id, list_id, template_id, template_version, channel, message_data, sent_at, created_at, updated_at)
			VALUES ($1, 'ada@example.test', $2, $3, 'tpl', 1, 'email', '{}', NOW() - interval '1 hour', NOW(), NOW())`, id, b.ada.ID, listID)
	}
	old("old", "news")
	old("without a list", nil)
	b.rename("ada@example.test", "ada@new.test")
	b.providerUnsubscribe("without a list", "ada@example.test", time.Now())
	assert.Equal(t, "news=active promo=active", b.on("ada@new.test"))
	assert.Empty(t, b.kept("ada@example.test"))

	b.providerUnsubscribe("old", "ada@example.test", time.Now())
	assert.Equal(t, "news=unsubscribed promo=active", b.on("ada@new.test"))
	assert.Equal(t, "news=unsubscribed", b.kept("ada@example.test"), "and whoever takes the address")
}

func TestProviderUnsubscribeOfAnOldAutomationFindsItsList(t *testing.T) {
	b := newListsBench(t)
	mustExec(t, b.db, `INSERT INTO message_history (id, contact_email, contact_id, automation_id, template_id, template_version, channel, message_data, sent_at, created_at, updated_at)
		SELECT 'old', 'ada@example.test', $1, a.id, 'tpl', 1, 'email', '{}', NOW() - interval '1 hour', NOW(), NOW() FROM automations a`, b.ada.ID)
	b.providerUnsubscribe("old", "ada@example.test", time.Now())
	assert.Equal(t, "news=unsubscribed promo=active", b.on("ada@example.test"))
}

func TestConnectionLostDuringABurstLeavesTheOthersAnother(t *testing.T) {
	const deliveries = 20
	b := newSendingBench(t)
	b.addNotification("order")
	id := b.sentOrder("ada@example.test")
	b.receivesFrom(domain.EmailProviderKindSendGrid, "")
	deliver := b.webhooks(time.Minute)
	pool, err := b.workspaces.GetConnection(context.Background(), b.id)
	require.NoError(t, err)
	idle := pool.Stats().InUse

	reached := newBarrier(t, "the commit of a return")
	repository.SetSendingHooks(&repository.SendingHooks{BeforeReturnCommit: reached.hook})
	bodies, codes := make([]string, deliveries), make([]int, deliveries)
	var burst sync.WaitGroup
	for i := range deliveries {
		bodies[i] = sendGridDelivery(sendGridEvent("ada@example.test", id, map[string]any{"event": "delivered"}))
		burst.Add(1)
		go func() {
			defer burst.Done()
			codes[i] = deliver(bodies[i])
		}()
	}
	reached.wait()
	assert.Equal(t, idle+1, pool.Stats().InUse, "they take one connection at a time")
	cut := queryInt(t, b.db, `SELECT count(*) FROM (SELECT pg_terminate_backend(pid) FROM pg_stat_activity
		WHERE datname = current_database() AND state = 'idle in transaction' AND pid <> pg_backend_pid()) cut`)
	require.Equal(t, 1, cut)
	repository.SetSendingHooks(nil)
	reached.open()
	burst.Wait()

	lost := 0
	for i, code := range codes {
		if code == http.StatusServiceUnavailable {
			lost++
			assert.Equal(t, http.StatusOK, deliver(bodies[i]), "delivered again")
			continue
		}
		assert.Equal(t, http.StatusOK, code)
	}
	assert.Equal(t, 1, lost, "the others have another connection")
	assert.Equal(t, deliveries, queryInt(t, b.db, `SELECT count(*) FROM provider_events`))
	assert.Equal(t, idle, pool.Stats().InUse, "none is kept once nobody waits")
}

// Requirements: SEND-025, SEND-031, SEND-081, SEND-085.
func TestBounceReachesTheHolderAndSparesTheFormerContact(t *testing.T) {
	b := newListsBench(t)
	b.listen()
	id, _ := b.sentNewsletter("ada@example.test", "news")
	b.rename("ada@example.test", "ada@new.test")
	grace := b.addContact("ada@example.test", "Grace")
	mustExec(t, b.db, `INSERT INTO contact_lists (contact_id, list_id, status) VALUES ($1, 'news', 'active')`, grace.ID)
	b.receivesFrom(domain.EmailProviderKindSendGrid, "")
	deliver := b.webhooks(time.Minute)

	require.Equal(t, http.StatusOK, deliver(sendGridDelivery(sendGridEvent("ada@example.test", id, nil))))
	b.applyEffects()
	assert.Equal(t, "hard_bounce:provider_webhook", b.blocks("ada@example.test"))
	assert.Empty(t, b.blocks("ada@new.test"))
	assert.Equal(t, "news=active", b.on("ada@example.test"), "the address is refused, not the list")
	assert.Equal(t, "news=active promo=active", b.on("ada@new.test"))
	assert.Equal(t, b.ada.ID, queryString(t, b.db, `SELECT contact_id FROM contact_timeline WHERE entity_id = $1 AND kind = 'email.bounced'`, id), "the one the email was sent to")

	assert.False(t, b.reachesWith(b.newsletter("ada@example.test", "news")), "the holder")
	assert.True(t, b.reachesWith(b.newsletter("ada@new.test", "news")), "the former contact")
	b.requireConsistent()
}

// reachesWith sends the next marketing email, and tells whether it left.
func (b *listsBench) reachesWith(messageID string) bool {
	b.t.Helper()
	b.run(b.claim(domain.SendRoleMarketing, "mkt"))
	b.applyEffects()
	status := b.status(messageID)
	require.Contains(b.t, []string{"sent", "skipped:hard_bounce"}, status)
	return status == "sent"
}

// Requirements: SEND-028, SEND-148.
func TestReturnOfAPromotedCopyReachesItsAddress(t *testing.T) {
	const at = "2026-12-01T10:00:00Z"
	bounceAt := func(address, messageID string) string {
		return fmt.Sprintf(`{"event":"bounce","timestamp":%q,"message_id":%q,"recipient":%q,"bounce_category":"HardBounce","diagnostic_code":"550 5.1.1 unknown"}`, at, messageID, address)
	}
	for name, copies := range map[string]domain.EmailOptions{
		"visible": {CC: []string{"grace@example.test", "eve@example.test"}},
		"hidden":  {BCC: []string{"grace@example.test", "eve@example.test"}},
		"both":    {CC: []string{"grace@example.test"}, BCC: []string{"eve@example.test"}},
	} {
		t.Run(name, func(t *testing.T) {
			b := newSendingBench(t)
			b.listen()
			b.addNotification("order")
			b.suppress("ada@example.test", domain.SuppressionCauseHardBounce)
			send := order("ada@example.test", "")
			send.EmailOptions = copies
			id := b.send(send)
			b.attempt()
			require.Equal(t, "sent", b.status(id))
			require.Len(t, b.transactional.received(), 1)
			require.ElementsMatch(t, []string{"grace@example.test", "eve@example.test"}, b.transactional.received()[0].Recipients)

			// The same second, and no identifier: only the address tells one from the other.
			deliver := b.webhooks(time.Minute)
			for range 2 {
				assert.Equal(t, http.StatusOK, deliver(bounceAt("grace@example.test", id)))
				assert.Equal(t, http.StatusOK, deliver(bounceAt("eve@example.test", id)))
			}
			assert.Equal(t, http.StatusOK, deliver(bounceAt("nobody@example.test", id)))
			assert.Equal(t, 2, queryInt(t, b.db, `SELECT count(*) FROM provider_events`))
			for _, address := range []string{"grace@example.test", "eve@example.test"} {
				assert.Equal(t, "hard_bounce:provider_webhook", b.blocks(address))
			}
			assert.Empty(t, b.blocks("nobody@example.test"))
			b.applyEffects()
			assert.Equal(t, "none", b.deliveryState(id), "the email did not bounce for its recipient")
			assert.Equal(t, "timeline email.sent=1 webhook email.sent=1", b.told(id))
			b.requireConsistent()
		})
	}
}

// A workspace with nothing to send is looked at once a minute. What comes back does not wait for that.
func TestReturnOnAQuietServerIsToldAtOnce(t *testing.T) {
	const soon = 15 * time.Second
	for name, tt := range map[string]struct {
		comesBack func(b *sendingBench, id string)
		told      string
	}{
		"open": {func(b *sendingBench, id string) {
			assert.NoError(b.t, b.repo.RecordOpen(context.Background(), b.id, id))
		}, "webhook email.opened=1"},
		"click": {func(b *sendingBench, id string) {
			assert.NoError(b.t, b.repo.RecordClick(context.Background(), b.id, id, "https://acme.test/", true))
		}, "webhook email.clicked=1"},
		"unsubscribe": {func(b *sendingBench, id string) {
			_, err := b.repo.Unsubscribe(context.Background(), b.id, domain.SendUnsubscribe{Address: "ada@example.test", ListIDs: []string{"news"}, MessageID: id})
			assert.NoError(b.t, err)
		}, "webhook email.unsubscribed=1"},
		"part of a delivery": {func(b *sendingBench, id string) {
			stuck := queryString(b.t, b.db, `SELECT id FROM message_history WHERE contact_email = 'bob@example.test'`)
			b.receivesFrom(domain.EmailProviderKindSendGrid, "")
			deliver := b.webhooks(time.Minute)
			release := b.holdLock(`SELECT 1 FROM message_history WHERE id = $1 FOR UPDATE`, stuck)
			defer release()
			assert.Equal(b.t, http.StatusServiceUnavailable, deliver(sendGridDelivery(sendGridEvent("ada@example.test", id, nil), sendGridEvent("bob@example.test", stuck, nil))))
		}, "webhook email.bounced=1"},
	} {
		t.Run(name, func(t *testing.T) {
			b := newSendingBench(t)
			b.listen()
			b.addNotification("order")
			id := b.sentOrder("ada@example.test")
			mustExec(t, b.db, `INSERT INTO lists (id, name, description) VALUES ('news', 'News', '')`)
			mustExec(t, b.db, `INSERT INTO contact_lists (contact_id, list_id, status) VALUES ($1, 'news', 'active')`, b.contactID("ada@example.test"))
			b.sentOrder("bob@example.test") // before the server starts: an email that leaves wakes it too
			b.repo.OnNews(b.start(sending.WorkerConfig{}).Touch)
			quiet := func() bool {
				return queryInt(t, b.system, `SELECT count(*) FROM workspace_work WHERE workspace_id = $1 AND last_swept_at IS NOT NULL
					AND COALESCE(LEAST(tx_next_due_at, general_next_due_at) > now(), true)`, b.id) == 1
			}
			require.Eventually(t, quiet, soon, 20*time.Millisecond, "the server has nothing left to do there")
			require.Contains(t, b.told(id), "webhook email.sent=1")
			require.NotContains(t, b.told(id), tt.told)

			tt.comesBack(b, id)
			assert.Eventually(t, func() bool { return strings.Contains(b.told(id), tt.told) }, soon, 20*time.Millisecond, b.told(id))
		})
	}
}
