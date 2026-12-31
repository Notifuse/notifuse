//go:build integration

package integration

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	inboundhttp "github.com/Notifuse/notifuse/internal/http"
	"github.com/Notifuse/notifuse/internal/repository"
	"github.com/Notifuse/notifuse/internal/service"
	"github.com/Notifuse/notifuse/internal/service/sending"
	"github.com/Notifuse/notifuse/internal/service/templatecompanies"
	"github.com/Notifuse/notifuse/tests/testutil"
)

// An effect that fails for three days is given up: it leaves the queue, the log and the count say so, and
// the email it was about stays sent.
//
// Requirements: SEND-053, SEND-138.
func TestEffectThatFailsForThreeDaysIsGivenUp(t *testing.T) {
	const threeDays = 72 * time.Hour
	brokenWrites := func(t *testing.T, b *sendingBench, table string) {
		mustExec(t, b.db, `CREATE FUNCTION refuse_the_effect() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'refused'; END $$`)
		mustExec(t, b.db, `CREATE TRIGGER refuse_the_effect BEFORE INSERT ON `+table+` FOR EACH ROW EXECUTE FUNCTION refuse_the_effect()`)
	}
	for kind, prepare := range map[domain.SendEffectKind]func(t *testing.T, b *sendingBench){
		domain.SendEffectKindOutgoingWebhook: func(t *testing.T, b *sendingBench) {
			b.sentWithEffects()
			brokenWrites(t, b, "webhook_deliveries")
		},
		domain.SendEffectKindBroadcastAnnotation: func(t *testing.T, b *sendingBench) {
			b.addTemplate("letter", domain.TemplateCategoryMarketing, `Hello`)
			b.addList("news", false)
			b.addSubscribers("news", 1)
			b.addBroadcast(testBroadcast{})
			b.moveBroadcasts()
			b.run(b.claimLetter())
			brokenWrites(t, b, "annotations")
		},
		domain.SendEffectKindChainDownAlert: func(t *testing.T, b *sendingBench) {
			b.sentWithEffects()
			b.owners = &toldOwners{fail: errors.New("no owner could be told")}
			b.setState("tx", breakerOpen)
			mustExec(t, b.db, `INSERT INTO role_chain_state (role, chain_down_since) VALUES ('transactional', clock_timestamp() - INTERVAL '3 minutes')`)
			_, err := sending.NewChainAlerts(b.repo, b.workspaces).Run(context.Background(), b.id)
			require.NoError(t, err)
		},
	} {
		t.Run(string(kind), func(t *testing.T) {
			b := newSendingBench(t)
			logs := &writtenLogs{}
			prepare(t, b)
			effects := sending.NewEffects(b.repo, b.owners, logs.logger())
			waits := func() int {
				return queryInt(t, b.db, `SELECT count(*) FROM outbox WHERE kind = $1 AND done_at IS NULL`, kind)
			}
			tryAt := func(age time.Duration) {
				b.effectsDue()
				mustExec(t, b.db, `UPDATE outbox SET created_at = clock_timestamp() - $1::interval WHERE done_at IS NULL`, fmt.Sprintf("%d seconds", int(age.Seconds())))
				_, err := effects.Run(context.Background(), b.id)
				require.NoError(t, err)
				effects.Wait()
			}
			require.Equal(t, 1, waits())

			tryAt(threeDays - time.Hour)
			assert.Equal(t, 1, waits(), "it is tried again until then")
			assert.Zero(t, effects.Abandoned())
			assert.Empty(t, logs.with("An effect of an email was given up"))

			tryAt(threeDays)
			assert.Zero(t, waits())
			assert.EqualValues(t, 1, effects.Abandoned())
			given := logs.with("An effect of an email was given up")
			require.Len(t, given, 1)
			assert.Contains(t, given[0], "kind:"+string(kind))
			assert.Zero(t, b.effectsLeft(), "the other effects are carried out")
			assert.Equal(t, 1, queryInt(t, b.db, `SELECT count(*) FROM message_history WHERE status = 'sent'`))
			b.requireConsistent()
		})
	}
}

// deliversWebhooks runs the worker of the outgoing webhooks of one server until stop is called.
func (b *sendingBench) deliversWebhooks(deliveries domain.WebhookDeliveryRepository) (stop func()) {
	b.t.Helper()
	worker := service.NewWebhookDeliveryWorker(repository.NewWebhookSubscriptionRepository(b.workspaces), deliveries, b.workspaces, b.log,
		&http.Client{Timeout: raceTimeout}, service.WithWebhookPollInterval(20*time.Millisecond))
	ctx, cancel := context.WithCancel(context.Background())
	b.t.Cleanup(cancel)
	wait := inBackground(b.t, "the webhook worker", func() { worker.Start(ctx) })
	return func() { b.t.Helper(); cancel(); wait() }
}

// crashedDeliveries is the deliveries of a server that dies once a webhook was taken, before it writes that.
type crashedDeliveries struct {
	domain.WebhookDeliveryRepository
	taken *barrier
}

func (c crashedDeliveries) MarkDelivered(context.Context, string, string, int, string) error {
	c.taken.hold()
	return errors.New("the server is gone")
}

// The receiver took the webhook and the server died before it wrote so: the webhook comes once more, under
// the same identifier.
//
// Requirements: SEND-137.
func TestServerLostAfterAWebhookSendsItOnceMoreUnderTheSameIdentifier(t *testing.T) {
	b := newSendingBench(t)
	var mu sync.Mutex
	var ids []string
	receiver := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		ids = append(ids, r.Header.Get("webhook-id"))
	}))
	t.Cleanup(receiver.Close)
	received := func() []string { mu.Lock(); defer mu.Unlock(); return append([]string{}, ids...) }
	b.sentWithEffects()
	mustExec(t, b.db, `UPDATE webhook_subscriptions SET url = $1, secret = 'whsec_c2VjcmV0'`, receiver.URL)
	b.applyEffects()
	delivery := queryString(t, b.db, `SELECT id FROM webhook_deliveries`)

	deliveries := repository.NewWebhookDeliveryRepository(b.workspaces, b.log)
	taken := newBarrier(t, "the answer of the receiver")
	stop := b.deliversWebhooks(crashedDeliveries{deliveries, taken})
	taken.wait()
	taken.open()
	stop()
	require.Equal(t, []string{delivery}, received())
	require.Equal(t, "delivering", queryString(t, b.db, `SELECT status FROM webhook_deliveries`), "nothing says that it was taken")

	mustExec(t, b.db, `UPDATE webhook_deliveries SET claimed_at = now() - INTERVAL '1 hour'`)
	b.deliversWebhooks(deliveries)
	b.eventually("another server delivers it", func() bool {
		return queryInt(t, b.db, `SELECT count(*) FROM webhook_deliveries WHERE status = 'delivered'`) == 1
	})
	b.never("a third delivery", func() bool { return len(received()) > 2 })
	assert.Equal(t, []string{delivery, delivery}, received())
}

// ownersToldBefore are owners who are told, and then something happens before the server can write it.
type ownersToldBefore struct {
	*toldOwners
	then func()
}

func (o ownersToldBefore) ChainDown(ctx context.Context, workspaceID string, role domain.SendRole) error {
	err := o.toldOwners.ChainDown(ctx, workspaceID, role)
	o.then()
	return err
}

// Requirements: SEND-137.
func TestServerLostAfterAnAlertTellsTheOwnersOnceMore(t *testing.T) {
	b := newSendingBench(t)
	b.setState("tx", breakerOpen)
	mustExec(t, b.db, `INSERT INTO role_chain_state (role, chain_down_since) VALUES ('transactional', clock_timestamp() - INTERVAL '3 minutes')`)
	_, err := sending.NewChainAlerts(b.repo, b.workspaces).Run(context.Background(), b.id)
	require.NoError(t, err)

	owners := &toldOwners{}
	b.owners = ownersToldBefore{owners, func() {
		mustExec(t, b.db, `UPDATE outbox SET lease_until = clock_timestamp() - INTERVAL '1 second' WHERE claim_token IS NOT NULL`)
	}}
	b.applyEffects()
	require.Equal(t, 1, b.effectsLeft(), "nothing says that they were told")

	b.owners = owners
	for range 2 {
		b.applyEffects()
	}
	_, told := owners.seen()
	assert.Equal(t, []domain.SendRole{domain.SendRoleTransactional, domain.SendRoleTransactional}, told, "once more, and no more")
	assert.Zero(t, b.effectsLeft())
}

// Requirements: SEND-054.
func TestQuietWorkspaceIsServedWhileAnotherNeverRunsOut(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	quiet := b.addWorkspace("zz-quiet") // after the busy one, in the order of the visits
	quiet.addNotification("order")

	// Each email that leaves asks for the next one before its provider answers.
	var over atomic.Bool
	b.transactional.onMessage(func(relayMessage) string {
		if !over.Load() {
			_, err := b.admission.Send(context.Background(), order("ada@example.test", ""))
			assert.NoError(t, err)
		}
		return "250 queued"
	})
	b.send(order("ada@example.test", ""))
	b.start(sending.WorkerConfig{Visits: 1})
	b.eventually("the busy workspace is served", func() bool { return len(b.transactional.received()) >= 5 })

	id := quiet.send(order("grace@example.test", ""))
	b.eventually("the quiet workspace is served", func() bool { return quiet.status(id) == "sent" })
	assert.NotZero(t, b.requests(), "the busy workspace still has work")
	assert.Zero(t, queryInt(t, b.system, `SELECT count(*) FROM workspace_work WHERE workspace_id = $1 AND last_swept_at IS NOT NULL`, b.id), "its visit never ended")
	served := len(b.transactional.received())
	b.eventually("the busy workspace is served again", func() bool { return len(b.transactional.received()) > served })

	over.Store(true)
	b.eventually("the busy workspace runs out", func() bool { return b.requests() == 0 })
	b.requireConsistent()
	quiet.requireConsistent()
}

// A workspace that another version of the engine took is left as it is: this version starts no email there and
// writes nothing.
//
// Requirements: SEND-107.
func TestWorkspaceOfAnotherVersionOfTheEngineIsLeftAsItIs(t *testing.T) {
	ctx := context.Background()
	b := newBroadcastBench(t)
	b.addNotification("order")
	b.addSubscribers("news", 2)
	campaign := b.addBroadcast(testBroadcast{})
	waiting := b.send(order("ada@example.test", ""))
	leaving := b.send(order("grace@example.test", ""))
	mustExec(t, b.db, `UPDATE send_requests SET expires_at = clock_timestamp() + INTERVAL '1 hour'`)
	mustExec(t, b.db, `UPDATE send_requests SET eligible_at = clock_timestamp() + INTERVAL '1 hour' WHERE id = $1`, waiting)
	claim := b.claimOrder()
	require.Equal(t, leaving, claim.Request.ID)
	b.makeDue()

	mustExec(t, b.db, `UPDATE engine_state SET active_version = 2`)
	before := b.content()
	b.run(claim) // an attempt that was claimed before
	_, err := b.repo.Claim(ctx, b.id, claimFor(domain.SendRoleTransactional, "tx", 1), grantAll)
	assert.ErrorIs(t, err, domain.ErrSendingDraining)
	_, err = b.repo.ClaimBroadcast(ctx, b.id, testLease, testDepartureLease)
	assert.ErrorIs(t, err, domain.ErrSendingDraining)
	_, err = b.admission.Send(ctx, order("new@example.test", ""))
	assert.ErrorIs(t, err, domain.ErrSendingBusy)
	require.NoError(t, b.index.WorkAdded(ctx, b.id, domain.SendRoleTransactional))
	worker := b.newServer(sending.WorkerConfig{})
	require.NoError(t, worker.Start(ctx))
	b.never("an email leaves", func() bool { return len(b.transactional.received())+len(b.marketing.received()) > 0 })
	worker.Stop()
	assert.Equal(t, before, b.content())

	mustExec(t, b.db, `UPDATE engine_state SET active_version = 1`)
	b.endLease(leaving)
	b.finishBroadcast(campaign)
	b.eventually("everything leaves", func() bool { return b.requests() == 0 })
	assert.Len(t, b.transactional.received(), 2)
	assert.Len(t, b.marketing.received(), 2)
	b.requireConsistent()
}

// The companies of the contact cannot be read: each email leaves without them, at its first attempt. A read
// without a limit would take all the time of the attempt.
//
// Requirements: SEND-113.
func TestEmailLeavesWithoutTheCompaniesItCannotRead(t *testing.T) {
	const body = `Hello from {{ contact.company.name }}.`
	for source, tt := range map[string]struct {
		role domain.SendRole
		ask  func(b *sendingBench, contact *domain.Contact)
	}{
		"API": {domain.SendRoleTransactional, func(b *sendingBench, contact *domain.Contact) {
			b.addNotification("order")
			mustExec(b.t, b.db, `UPDATE templates SET email = jsonb_set(email, '{mjml_source}', to_jsonb(replace(email->>'mjml_source', 'Hello', $1::text)))`, body)
			b.send(order(contact.Email, ""))
		}},
		"automation": {domain.SendRoleMarketing, func(b *sendingBench, contact *domain.Contact) {
			b.addAutomation(domain.TemplateCategoryMarketing, emailStep("mail", ""))
			mustExec(b.t, b.db, `UPDATE templates SET email = jsonb_set(email, '{mjml_source}', to_jsonb(replace(email->>'mjml_source', 'Hello', $1::text)))`, body)
			b.enrol(contact, "mail")
			b.tick(b.newExecutor(b.admission))
		}},
		"broadcast": {domain.SendRoleMarketing, func(b *sendingBench, contact *domain.Contact) {
			b.addTemplate("letter", domain.TemplateCategoryMarketing, body)
			b.addList("news", false)
			b.addToList(contact.ID, "news", domain.ContactListStatusActive)
			b.addBroadcast(testBroadcast{})
			b.moveBroadcasts()
		}},
	} {
		t.Run(source, func(t *testing.T) {
			for name, locked := range map[string]bool{"they can be read": false, "they cannot": true} {
				t.Run(name, func(t *testing.T) {
					b := newSendingBench(t)
					contact := b.addContact("ada@example.test", "Ada")
					mustExec(t, b.db, `INSERT INTO companies (id, name) VALUES ('acme', 'Umbrella')`)
					mustExec(t, b.db, `INSERT INTO contact_companies (contact_id, company_id, is_primary, source) VALUES ($1, 'acme', true, 'api')`, contact.ID)
					tt.ask(b, contact)
					integration, relay := "tx", b.transactional
					if tt.role == domain.SendRoleMarketing {
						integration, relay = "mkt", b.marketing
					}
					claim := b.claim(tt.role, integration)

					// The deadline that the read is given bounds what the build may take.
					var given atomic.Int64
					templatecompanies.SetBeforeReadHook(func(_ context.Context, deadline time.Time) { given.Store(int64(time.Until(deadline))) })
					t.Cleanup(func() { templatecompanies.SetBeforeReadHook(nil) })
					unlock := func() {}
					if locked {
						unlock = b.holdLock(`LOCK TABLE contact_companies IN ACCESS EXCLUSIVE MODE`)
					}
					start := time.Now()
					sent := inBackground(t, "the attempt", func() { b.run(claim) })
					if locked {
						b.waitForLockWaiters(1)
						assert.Empty(t, relay.received())
					}
					sent()
					took := time.Since(start)
					unlock()

					assert.Equal(t, "sent", b.status(claim.Request.ID))
					require.Len(t, relay.received(), 1)
					assert.Equal(t, !locked, strings.Contains(relay.received()[0].Data, "Umbrella"))
					assert.Positive(t, given.Load())
					assert.Less(t, took, time.Duration(given.Load()), "the read left time for the rest")
					b.requireConsistent()
				})
			}
		})
	}
}

// frozenWorkspaces stops a server at the start of a look at a workspace, once armed is set.
type frozenWorkspaces struct {
	*sendingWorkspaces
	armed  *atomic.Bool
	freeze *barrier
}

func (f frozenWorkspaces) GetByID(ctx context.Context, id string) (*domain.Workspace, error) {
	if f.armed.Load() {
		f.freeze.hold()
	}
	return f.sendingWorkspaces.GetByID(ctx, id)
}

// An email whose announcement was lost is found by the slow sweep. While the only server is frozen nobody
// finds it, and it leaves once the freeze ends. Another server does not wait for that.
//
// Requirements: SEND-168.
func TestLostHintDuringAFreezeIsFoundAfterIt(t *testing.T) {
	const staleAfter = 200 * time.Millisecond // shorter than what never waits
	for name, another := range map[string]bool{"alone": false, "with another server": true} {
		t.Run(name, func(t *testing.T) {
			b := newSendingBench(t)
			b.addNotification("order")
			b.addContact("ada@example.test", "Ada")
			var armed atomic.Bool
			freeze := newBarrier(t, "the slow sweep of the frozen server")
			config := sending.WorkerConfig{PollInterval: 20 * time.Millisecond, StaleAfter: staleAfter}
			frozen := sending.NewWorker(b.repo, b.index, b.attempts, b.broadcasts, sending.NewSweep(b.repo), sending.NewEffects(b.repo, b.owners, b.log),
				sending.NewChainAlerts(b.repo, b.workspaces), sending.NewMaintenance(b.repo, b.log, sending.MaintenanceConfig{}),
				frozenWorkspaces{b.workspaces, &armed, freeze}, b.log, config)
			require.NoError(t, frozen.Start(context.Background()))
			t.Cleanup(frozen.Stop)
			t.Cleanup(freeze.open) // before Stop, which waits for the visit
			b.eventually("the first visit", func() bool {
				return queryInt(t, b.system, `SELECT count(*) FROM workspace_work WHERE last_swept_at IS NOT NULL`) == 1
			})
			armed.Store(true)
			freeze.wait()

			result, err := b.newAdmission(b.builder, lostHints{}, false).Send(context.Background(), order("ada@example.test", ""))
			require.NoError(t, err)
			if another {
				b.start(config)
				b.eventually("the other server finds it", func() bool { return b.status(result.MessageID) == "sent" })
				freeze.open()
			} else {
				b.never("the email leaves during the freeze", func() bool { return b.status(result.MessageID) != "pending" })
				freeze.open()
				b.eventually("the email is found", func() bool { return b.status(result.MessageID) == "sent" })
			}
			assert.Len(t, b.transactional.received(), 1)
			b.requireConsistent()
		})
	}
}

// Requirements: SEND-140.
func TestStopDuringAnAutomationWebhookLetsItFinish(t *testing.T) {
	b := newSendingBench(t)
	reached := newBarrier(t, "the webhook")
	url, calls := slowWebhook(t, reached)
	b.addAutomation(domain.TemplateCategoryMarketing, step("hook", domain.NodeTypeWebhook, "mail", map[string]interface{}{"url": url}), emailStep("mail", ""))
	b.enrol(b.addContact("ada@example.test", "Ada"), "hook")
	scheduler := b.runJourneys(b.newExecutor(b.admission))
	reached.wait()
	stopped := make(chan struct{})
	finish := inBackground(t, "the stop", func() { scheduler.Stop(); close(stopped) })
	b.eventually("the stop begins", func() bool { return !scheduler.IsRunning() })
	b.never("the stop ends before the webhook", func() bool {
		select {
		case <-stopped:
			return true
		default:
			return false
		}
	})
	assert.Equal(t, "hook/active", b.journey())
	reached.open()
	finish()
	assert.Equal(t, "mail/active", b.journey(), "the answer was written before the stop ended")

	b.journeyDue()
	b.runJourneys(b.newExecutor(b.admission))
	b.eventually("the journey goes on", func() bool { return b.requests() == 1 })
	assert.EqualValues(t, 1, calls.Load(), "the webhook is not called again")
}

// providerPost posts to a route of the providers for the integration "tx", and returns the status.
func (b *sendingBench) providerPost(path string) (post func(header http.Header, body string) int) {
	b.t.Helper()
	received := service.NewInboundWebhookEventService(repository.NewInboundWebhookEventRepository(b.workspaces), ownerAuth{}, b.log, b.workspaces,
		repository.NewMessageHistoryRepository(b.workspaces), repository.NewContactRepository(b.workspaces), nil, nil)
	received.SetReturns(sending.NewReturns(b.repo, service.SameAddress, 3, b.log), time.Minute)
	handler := inboundhttp.NewInboundWebhookEventHandler(received, func() ([]byte, error) { return []byte(sendingSecret), nil }, nil, b.log)
	handler.SetReceiver(received)
	mux := http.NewServeMux()
	handler.RegisterRoutes(mux)
	return func(header http.Header, body string) int {
		request := httptest.NewRequest(http.MethodPost, path+"?provider=any&integration_id=tx&workspace_id="+b.id, strings.NewReader(body))
		for name, values := range header {
			request.Header[name] = values
		}
		answer := httptest.NewRecorder()
		mux.ServeHTTP(answer, request)
		return answer.Code
	}
}

// Postmark signs nothing: its events are taken as they are. One that has an identifier counts once, and one
// that has neither identifier nor date counts each time it comes.
//
// Requirements: SEND-148, SEND-152.
func TestPostmarkEventsAreTakenWithoutASignature(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	id := b.sentOrder("ada@example.test")
	b.receivesFrom(domain.EmailProviderKindPostmark, "")
	post := b.providerPost("/webhooks/email")
	events := func() int { return queryInt(t, b.db, `SELECT count(*) FROM provider_events`) }

	delivered := `{"RecordType":"Delivery","MessageID":"pm-1","Recipient":"ada@example.test","Metadata":{"notifuse_message_id":"` + id + `"}}`
	for times := 1; times <= 2; times++ {
		require.Equal(t, http.StatusOK, post(nil, delivered))
		assert.Equal(t, times, events(), "nothing tells it from another one")
	}
	assert.Equal(t, "delivered", b.deliveryState(id))

	bounced := `{"RecordType":"Bounce","ID":692560173,"Type":"HardBounce","TypeCode":1,"MessageID":"pm-1","Email":"ada@example.test","Details":"unknown user",` +
		`"BouncedAt":"` + time.Now().UTC().Format(time.RFC3339) + `","Metadata":{"notifuse_message_id":"` + id + `"}}`
	for range 2 {
		require.Equal(t, http.StatusOK, post(nil, bounced))
		assert.Equal(t, 3, events(), "it is the same event")
	}
	assert.Equal(t, "hard_bounced", b.deliveryState(id))
	assert.Equal(t, "hard_bounce:provider_webhook", b.blocks("ada@example.test"))
}

// Requirements: SEND-185.
func TestForgedProviderEventsWriteNothing(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	public, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	require.NoError(t, err)
	signed := func(body string) http.Header {
		digest := sha256.Sum256([]byte("1700000000" + body))
		signature, err := ecdsa.SignASN1(rand.Reader, key, digest[:])
		require.NoError(t, err)
		return http.Header{"X-Twilio-Email-Event-Webhook-Signature": {base64.StdEncoding.EncodeToString(signature)}, "X-Twilio-Email-Event-Webhook-Timestamp": {"1700000000"}}
	}
	b := newSendingBench(t)
	b.addNotification("order")
	id := b.sentOrder("ada@example.test")
	post := b.providerPost("/webhooks/email")
	bounce := sendGridDelivery(sendGridEvent("ada@example.test", id, nil))
	before := b.content()

	b.receivesFrom(domain.EmailProviderKindSendGrid, base64.StdEncoding.EncodeToString(public))
	assert.Equal(t, http.StatusUnauthorized, post(nil, bounce), "no signature")
	assert.Equal(t, http.StatusUnauthorized, post(signed(bounce+" "), bounce), "the signature of another body")

	const topic = "arn:aws:sns:eu-west-1:123456789012:acme"
	notification := func(topic string) string {
		return `{"Type":"Notification","MessageId":"sns-1","TopicArn":"` + topic + `","Timestamp":"2026-01-01T12:00:00.000Z","SignatureVersion":"2","Signature":"c2lnbmVk",` +
			`"SigningCertURL":"https://sns.acme.test/certificate.pem","Message":` +
			fmt.Sprintf("%q", `{"eventType":"Bounce","bounce":{"bounceType":"Permanent","bouncedRecipients":[{"emailAddress":"ada@example.test"}]},"mail":{"messageId":"ses-1","tags":{"notifuse_message_id":["`+id+`"]}}}`) + `}`
	}
	b.receivesFrom(domain.EmailProviderKindSES, topic)
	assert.Equal(t, http.StatusUnauthorized, post(nil, notification("arn:aws:sns:eu-west-1:210987654321:acme")), "the topic of another account")
	assert.Equal(t, http.StatusUnauthorized, post(nil, notification(topic)), "a certificate that is not from AWS")
	assert.Equal(t, before, b.content())

	b.receivesFrom(domain.EmailProviderKindSendGrid, base64.StdEncoding.EncodeToString(public))
	require.Equal(t, http.StatusOK, post(signed(bounce), bounce), "the real one is taken")
	assert.Equal(t, "hard_bounced", b.deliveryState(id))
}

// A reply can come before the attempt is over. It names the email by the Message-ID that its reader got.
//
// Requirements: SEND-178.
func TestReplyDuringTheAttemptFindsTheEmailByItsMessageID(t *testing.T) {
	const key = "signing-key"
	b := newSendingBench(t)
	b.addNotification("order")
	id := b.send(order("ada@example.test", ""))
	answered := newBarrier(t, "the answer of the provider")
	hookAttempts(t, sending.AttemptHooks{AfterTransmit: answered.hook})
	attempt := inBackground(t, "the attempt", func() { b.attempt() })
	answered.wait()
	require.Equal(t, "pending", b.status(id))
	require.Len(t, b.transactional.received(), 1)
	_, after, found := strings.Cut(b.transactional.received()[0].Data, "Message-ID: <")
	require.True(t, found)
	messageID, _, _ := strings.Cut(after, ">")

	b.receivesFrom(domain.EmailProviderKindMailgun, key)
	at := fmt.Sprint(time.Now().Unix())
	mac := hmac.New(sha256.New, []byte(key))
	_, _ = mac.Write([]byte(at + "one"))
	form := url.Values{
		"timestamp": {at}, "token": {"one"}, "signature": {hex.EncodeToString(mac.Sum(nil))}, "sender": {"ada@example.test"}, "recipient": {"hello@acme.test"},
		"subject": {"Re: Order"}, "message-headers": {`[["In-Reply-To","<` + messageID + `>"],["Message-Id","<reply-1@mail.test>"]]`},
	}
	post := b.providerPost("/webhooks/email/inbound")
	require.Equal(t, http.StatusOK, post(http.Header{"Content-Type": {"application/x-www-form-urlencoded"}}, form.Encode()))
	assert.Equal(t, "sent", b.status(id), "the reply proves that the email left")

	answered.open()
	attempt()
	b.applyEffects()
	assert.Equal(t, "timeline email.replied=1 timeline email.sent=1", b.told(id))
	b.requireConsistent()
}

// openTransactions counts the transactions that a server left open while it does something else.
func (b *sendingBench) openTransactions() int {
	b.t.Helper()
	return queryInt(b.t, b.db, `SELECT count(*) FROM pg_stat_activity WHERE state LIKE 'idle in transaction%' AND datname IN (current_database(), $1)`,
		queryString(b.t, b.system, `SELECT current_database()`))
}

// ownersWhoWait are owners whose mail server is slow.
type ownersWhoWait struct{ reached *barrier }

func (o ownersWhoWait) ChainDown(context.Context, string, domain.SendRole) error {
	o.reached.hold()
	return nil
}

// Whatever this server calls can be slow: no transaction of a database waits for it.
//
// Requirements: SEND-175.
func TestSlowCallsHoldNoTransaction(t *testing.T) {
	slowServer := func(t *testing.T, reached *barrier) string {
		url, _ := slowWebhook(t, reached)
		return url
	}
	for name, prepare := range map[string]func(t *testing.T, b *sendingBench, reached *barrier) (call func()){
		"the provider of an email": func(_ *testing.T, b *sendingBench, reached *barrier) func() {
			b.addNotification("order")
			b.send(order("ada@example.test", ""))
			b.transactional.onMessage(func(relayMessage) string { reached.hold(); return "250 queued" })
			return func() { b.attempt() }
		},
		"the data feed of a recipient": func(t *testing.T, b *sendingBench, reached *barrier) func() {
			b.addTemplate("letter", domain.TemplateCategoryMarketing, `Hello`)
			b.addList("news", false)
			b.created(1, testBroadcast{recipientFeed: slowServer(t, reached)})
			return func() { b.run(b.claimLetter()) }
		},
		"the data feed of a broadcast": func(t *testing.T, b *sendingBench, reached *barrier) func() {
			b.addTemplate("letter", domain.TemplateCategoryMarketing, `Hello`)
			b.addList("news", false)
			id := b.addBroadcast(testBroadcast{})
			feed := domain.DataFeedSettings{GlobalFeed: &domain.GlobalFeedSettings{Enabled: true, URL: slowServer(t, reached), Headers: []domain.DataFeedHeader{}}}
			mustExec(t, b.db, `UPDATE broadcasts SET status = 'draft', scheduled_at = NULL, next_due_at = NULL, data_feed = $1`, feed)
			return func() { assert.NoError(t, b.control.Schedule(context.Background(), b.id, id, time.Time{})) }
		},
		"an outgoing webhook": func(t *testing.T, b *sendingBench, reached *barrier) func() {
			b.sentWithEffects()
			mustExec(t, b.db, `UPDATE webhook_subscriptions SET url = $1, secret = 'whsec_c2VjcmV0'`, slowServer(t, reached))
			b.applyEffects()
			return func() {
				stop := b.deliversWebhooks(repository.NewWebhookDeliveryRepository(b.workspaces, b.log))
				b.eventually("the webhook is delivered", func() bool {
					return queryInt(t, b.db, `SELECT count(*) FROM webhook_deliveries WHERE status = 'delivered'`) == 1
				})
				stop()
			}
		},
		"the webhook of an automation": func(t *testing.T, b *sendingBench, reached *barrier) func() {
			b.addAutomation(domain.TemplateCategoryMarketing, step("hook", domain.NodeTypeWebhook, "", map[string]interface{}{"url": slowServer(t, reached)}))
			b.enrol(b.addContact("ada@example.test", "Ada"), "hook")
			return func() { b.tick(b.newExecutor(b.admission)) }
		},
		"an alert to the owners": func(t *testing.T, b *sendingBench, reached *barrier) func() {
			b.owners = ownersWhoWait{reached}
			b.setState("tx", breakerOpen)
			mustExec(t, b.db, `INSERT INTO role_chain_state (role, chain_down_since) VALUES ('transactional', clock_timestamp() - INTERVAL '3 minutes')`)
			_, err := sending.NewChainAlerts(b.repo, b.workspaces).Run(context.Background(), b.id)
			require.NoError(t, err)
			return b.applyEffects
		},
	} {
		t.Run(name, func(t *testing.T) {
			b := newSendingBench(t)
			reached := newBarrier(t, "the slow call")
			finish := inBackground(t, "the call", prepare(t, b, reached))
			reached.wait()
			assert.Zero(t, b.openTransactions())
			release := b.holdLock(`SELECT 1 FROM contacts`)
			assert.Equal(t, 1, b.openTransactions(), "one would be seen")
			release()
			reached.open()
			finish()
		})
	}
}

// Requirements: SEND-176.
func TestBroadcastEmailThatCannotBeRenderedKeepsTheOthers(t *testing.T) {
	b := newBroadcastBench(t)
	b.addTemplate("greeting", domain.TemplateCategoryMarketing, `Hello {% if contact.first_name == 'Reader 2' %}{% include 'gone' %}{% endif %}{{ contact.first_name }}`)
	b.addSubscribers("news", 3)
	id := b.addBroadcast(testBroadcast{templateID: "greeting"})
	b.finishBroadcast(id)
	assert.Equal(t, []string{"reader1 sent", "reader2 failed build_error", "reader3 sent"}, queryStrings(t, b.db,
		`SELECT concat_ws(' ', split_part(contact_email, '@', 1), status, cause) AS line FROM message_history ORDER BY line`))
	assert.Equal(t, "processed", b.broadcastField(id, "status"), "it is not paused for one contact")
	assert.Len(t, b.marketing.received(), 2)
	b.requireConsistent()
}

// Requirements: SEND-176.
func TestStopDuringASlowFeedCutsTheCallAndKeepsTheEmail(t *testing.T) {
	b := newBroadcastBench(t)
	reached, cut := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	feed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if calls.Add(1) == 1 {
			close(reached)
			<-r.Context().Done()
			close(cut)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(feed.Close)
	id := b.created(1, testBroadcast{recipientFeed: feed.URL})
	require.NoError(t, b.index.WorkAdded(context.Background(), b.id, domain.SendRoleMarketing))
	worker := b.start(sending.WorkerConfig{})
	wait := func(what string, step chan struct{}, within time.Duration) {
		t.Helper()
		select {
		case <-step:
		case <-time.After(within):
			require.FailNow(t, "never happened: "+what)
		}
	}
	wait("the call", reached, raceTimeout)
	stopped := inBackground(t, "the stop", worker.Stop)
	wait("the end of the call", cut, sending.RecipientFeedTimeout/2) // before it runs out of time by itself
	stopped()

	assert.Equal(t, "processing", b.broadcastField(id, "status"), "a stop is not a failure of the feed")
	assert.Equal(t, []string{"queued 0"}, queryStrings(t, b.db, `SELECT replace(status, 'retry', 'queued') || ' ' || attempts FROM send_requests`), "the attempt costs nothing")
	assert.Empty(t, b.marketing.received())
	b.finishBroadcast(id)
	assert.Len(t, b.marketing.received(), 1)
	b.requireConsistent()
}

// Requirements: SEND-150.
func TestFailedBroadcastTellsNobody(t *testing.T) {
	b := newBroadcastBench(t)
	owners := &toldOwners{}
	b.owners = owners
	b.addSubscribers("news", 1)
	mustExec(t, b.db, `INSERT INTO webhook_subscriptions (id, name, url, secret, enabled, settings) VALUES ('hook', 'Hook', 'https://hook.test', 's', true, '{"event_types": ["broadcast.finished"]}')`)
	id := b.addBroadcast(testBroadcast{})
	mustExec(t, b.db, `UPDATE lists SET deleted_at = now() WHERE id = 'news'`)
	b.moveBroadcasts()
	require.Equal(t, "failed list_deleted", b.broadcastField(id, "status || ' ' || failure_reason"), "what the console shows")
	assert.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM outbox`))
	b.applyEffects()
	tries, _ := owners.seen()
	assert.Zero(t, tries)
	assert.Empty(t, b.transactional.received())
	assert.Empty(t, b.marketing.received())
	assert.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM webhook_deliveries`))
}

// Requirements: SEND-189.
func TestAttachmentsOverTheLimitAreRefusedBeforeAnythingIsWritten(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	attached := func(count int) domain.DirectSend {
		send := order("ada@example.test", "")
		for i := range count {
			send.EmailOptions.Attachments = append(send.EmailOptions.Attachments, domain.Attachment{
				Filename: fmt.Sprintf("invoice-%d.txt", i), ContentType: "text/plain", Content: base64.StdEncoding.EncodeToString(make([]byte, 5<<19)),
			})
		}
		return send
	}
	_, err := b.admission.Send(context.Background(), attached(5)) // 12.5 MB
	require.ErrorContains(t, err, "10MB")
	assert.Zero(t, b.requests())
	assert.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM message_history`))
	assert.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM contacts`))

	id := b.send(attached(4)) // 10 MB
	assert.Equal(t, "pending", b.status(id))
}

// Anyone can call the route of the external scheduler: it runs what is due, and nothing else.
//
// Requirements: SEND-149.
func TestPublicCronRunsOnlyWhatIsDue(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()
	suite := testutil.NewIntegrationTestSuite(t, appFactory)
	defer func() { suite.Cleanup() }()
	workspace, err := suite.DataFactory.CreateWorkspace()
	require.NoError(t, err)
	task := func(options ...testutil.TaskOption) string {
		created, err := suite.DataFactory.CreateTask(workspace.ID, append(options, testutil.WithTaskType("build_segment"))...)
		require.NoError(t, err)
		return created.ID
	}
	due, later := task(), task(testutil.WithTaskNextRunAfter(time.Now().UTC().Add(time.Hour)))

	response, err := http.Get(suite.ServerManager.GetURL() + "/api/cron")
	require.NoError(t, err)
	require.NoError(t, response.Body.Close())
	require.Equal(t, http.StatusAccepted, response.StatusCode)
	state := func(id string) string {
		return queryString(t, suite.DBManager.GetDB(), `SELECT status || ' ' || (last_run_at IS NOT NULL) FROM tasks WHERE id = $1`, id)
	}
	require.Eventually(t, func() bool { return strings.HasSuffix(state(due), "true") }, raceTimeout, 50*time.Millisecond, "the task that is due runs")
	assert.Equal(t, "pending false", state(later))
}
