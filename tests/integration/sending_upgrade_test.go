//go:build integration

package integration

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-smtp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	apphttp "github.com/Notifuse/notifuse/internal/http"
	"github.com/Notifuse/notifuse/internal/service/sending"
)

// The two marks of an upgrade: the workspace empties, then its schema changes.
var upgradeMarks = []string{"draining", "migrating"}

// mark writes the state of the workspace, as an upgrade does.
func (b *sendingBench) mark(state string) {
	b.t.Helper()
	mustExec(b.t, b.db, `UPDATE engine_state SET migration_status = $1, marked_at = clock_timestamp()`, state)
}

// content is every row of the workspace, but the mark.
func (b *sendingBench) content() map[string][]string {
	b.t.Helper()
	return dumpRows(b.t, b.db, queryStrings(b.t, b.db, `SELECT tablename FROM pg_tables WHERE schemaname = 'public' AND tablename <> 'engine_state' ORDER BY 1`))
}

// markedErasure marks the workspace once the emails of a contact ended, before the contact is deleted.
type markedErasure struct {
	domain.SendErasureRepository
	mark func()
}

func (m markedErasure) EndContactEmails(ctx context.Context, workspaceID string, scope domain.ErasureScope) error {
	err := m.SendErasureRepository.EndContactEmails(ctx, workspaceID, scope)
	m.mark()
	return err
}

// Requirements: SEND-107, SEND-111.
func TestUpgradeMarkStopsEveryOrdinaryWrite(t *testing.T) {
	ctx := context.Background()
	for _, state := range upgradeMarks {
		t.Run(state, func(t *testing.T) {
			t.Run("an effect", func(t *testing.T) {
				b := newSendingBench(t)
				id := b.sentWithEffects()
				taken := b.claimEffects()
				require.Len(t, taken, 2)
				b.mark(state)
				before := b.content()
				require.ErrorIs(t, b.repo.ApplyEffect(ctx, b.id, taken[0]), domain.ErrSendingDraining)
				require.ErrorIs(t, b.repo.ApplyEffects(ctx, b.id, taken), domain.ErrSendingDraining)
				_, err := sending.NewEffects(b.repo, b.owners, b.log).Run(ctx, b.id)
				require.ErrorIs(t, err, domain.ErrSendingDraining)
				assert.Equal(t, before, b.content())

				b.mark("ready")
				mustExec(t, b.db, `UPDATE outbox SET lease_until = clock_timestamp() - INTERVAL '1 second' WHERE claim_token IS NOT NULL`)
				b.effectsDue()
				b.applyEffects()
				b.requireEffectsDoneOnce(id)
			})
			t.Run("a step of a broadcast", func(t *testing.T) {
				b := newBroadcastBench(t)
				b.addSubscribers("news", 3)
				id := b.addBroadcast(testBroadcast{})
				run := b.hold()
				b.mark(state)
				before := b.content()
				require.ErrorIs(t, b.repo.DepartBroadcast(ctx, b.id, run, testDeparture), domain.ErrSendingDraining)
				require.ErrorIs(t, b.repo.ReleaseBroadcast(ctx, b.id, run, time.Second), domain.ErrSendingDraining)
				_, err := b.repo.ClaimBroadcast(ctx, b.id, testLease, testDepartureLease)
				require.ErrorIs(t, err, domain.ErrSendingDraining)
				assert.Equal(t, before, b.content())

				b.mark("ready")
				mustExec(t, b.db, `UPDATE broadcasts SET execution_lease_until = clock_timestamp() - INTERVAL '1 second' WHERE id = $1`, id)
				b.finishBroadcast(id)
				assert.Equal(t, []string{"sent 3"}, b.statuses())
				assert.Len(t, b.marketing.received(), 3)
				b.requireConsistent()
			})
			t.Run("an erasure, before it began", func(t *testing.T) {
				b := newSendingBench(t)
				b.addNotification("order")
				id := b.send(order("ada@example.test", ""))
				contact := b.contactID("ada@example.test")
				b.mark(state)
				before := b.content()
				require.ErrorIs(t, b.deleteContact(contact, false), domain.ErrSendingBusy)
				after := b.content()
				assert.Len(t, after["data_retention_erasure_queue"], 1, "the request to erase is kept")
				delete(before, "data_retention_erasure_queue")
				delete(after, "data_retention_erasure_queue")
				assert.Equal(t, before, after)

				b.mark("ready")
				b.eraseContact(contact)
				assert.Equal(t, "skipped:contact_deleted", b.status(id))
				b.requireForgotten(contact, "ada@example.test")
			})
			t.Run("an erasure, once the contact is deleted", func(t *testing.T) {
				b := newSendingBench(t)
				b.addNotification("order")
				b.send(order("ada@example.test", ""))
				contact := b.contactID("ada@example.test")
				service := b.contacts()
				service.SetSendErasureRepository(markedErasure{b.repo, func() { b.mark(state) }})
				// The contact is gone: the rest is for the daily run.
				_ = service.DeleteContact(ctx, b.id, domain.ContactDesignation{ContactID: contact}, domain.DeleteContactOptions{})
				assert.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM contacts`))
				assert.Equal(t, 1, queryInt(t, b.db, `SELECT count(*) FROM message_history WHERE contact_email = 'ada@example.test'`), "the engine empties no message while it is marked")
				assert.Equal(t, 1, queryInt(t, b.db, `SELECT count(*) FROM data_retention_erasure_queue`), "the request to erase is kept")

				b.mark("ready")
				b.requireForgotten(contact, "ada@example.test")
			})
			t.Run("the retention", func(t *testing.T) {
				b := newSendingBench(t)
				contact := b.addContact("ada@example.test", "Ada")
				mustExec(t, b.db, `UPDATE contacts SET db_created_at = now() - INTERVAL '8 days'`)
				query := domain.ExpiredContactsQuery{EngagedBefore: time.Now().Add(time.Hour), Limit: 100}
				b.mark(state)
				before := b.content()
				_, _, err := b.retention().DeleteExpiredContacts(ctx, b.id, "00000000-0000-4000-8000-000000000001", query, []string{contact.ID})
				require.ErrorIs(t, err, domain.ErrSendingDraining)
				_, err = b.retention().PurgeCategory(ctx, b.id, domain.RetentionAutomationHistory, time.Now(), 10, nil)
				require.ErrorIs(t, err, domain.ErrSendingDraining)
				assert.Equal(t, before, b.content())

				b.mark("ready")
				b.expireContacts(contact.ID)
				assert.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM contacts`))
			})
			t.Run("a purge", func(t *testing.T) {
				b := newSendingBench(t)
				mustExec(t, b.db, `INSERT INTO provider_events (id, received_at) VALUES (gen_random_uuid(), now() - INTERVAL '40 days')`)
				b.mark(state)
				before := b.content()
				for _, purge := range domain.SendPurges {
					_, _, err := b.repo.Purge(ctx, b.id, purge, 10)
					require.ErrorIs(t, err, domain.ErrSendingDraining, "%s", purge)
				}
				b.purgeEverything()
				assert.Equal(t, before, b.content())

				b.mark("ready")
				b.purgeEverything()
				assert.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM provider_events`))
			})
		})
	}

	// attempt runs an email to a step, marks the workspace there, and lets it finish.
	attempt := func(t *testing.T, b *sendingBench, state string, hooks func(*barrier) sending.AttemptHooks) string {
		b.addNotification("order")
		id := b.send(order("ada@example.test", ""))
		mustExec(t, b.db, `UPDATE send_requests SET attempts = max_attempts - 1`)
		claim := b.claimOrder()
		require.Equal(t, claim.Request.MaxAttempts, claim.Request.Attempts, "the last attempt")
		reached := newBarrier(t, "the step of the attempt")
		hookAttempts(t, hooks(reached))
		run := inBackground(t, "the attempt", func() { b.run(claim) })
		reached.wait()
		b.mark(state)
		reached.open()
		run()
		return id
	}
	answered := func(reached *barrier) sending.AttemptHooks { return sending.AttemptHooks{AfterTransmit: reached.hook} }
	built := func(reached *barrier) sending.AttemptHooks {
		return sending.AttemptHooks{BeforeAuthorize: reached.hook}
	}

	t.Run("an email that left is recorded while the workspace empties", func(t *testing.T) {
		b := newSendingBench(t)
		id := attempt(t, b, "draining", answered)
		assert.Equal(t, "sent", b.status(id))
		assert.Zero(t, b.requests())
		b.requireConsistent()
	})
	t.Run("an email that has not left keeps its last attempt", func(t *testing.T) {
		b := newSendingBench(t)
		id := attempt(t, b, "draining", built)
		assert.Empty(t, b.transactional.received())
		assert.Equal(t, "pending", b.status(id))
		assert.Equal(t, "retry 7", b.requestState(id), "the attempt is not counted")

		b.mark("ready")
		b.makeDue()
		b.attempt()
		assert.Equal(t, "sent", b.status(id))
		assert.Len(t, b.transactional.received(), 1)
		b.requireConsistent()
	})
	t.Run("nothing is recorded once the schema changes", func(t *testing.T) {
		b := newSendingBench(t)
		id := attempt(t, b, "migrating", answered)
		assert.Equal(t, "pending", b.status(id))
		assert.Equal(t, "claimed 8", b.requestState(id))
		assert.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM outbox`))
	})
}

// Everything that somebody asks for during an upgrade is refused for now, writes nothing, and works after it.
//
// Requirements: SEND-107, SEND-159.
func TestUpgradeAnswersATemporaryError(t *testing.T) {
	ctx := context.Background()
	for _, state := range upgradeMarks {
		t.Run(state+", the emails", func(t *testing.T) {
			b := newSendingBench(t)
			b.listen()
			sources := map[string]sendingSource{}
			for _, source := range b.sources(b.admission) {
				sources[source.name] = source
			}
			bounced := b.sentOrder("bob@example.test")
			b.receivesFrom(domain.EmailProviderKindSendGrid, "")
			deliver := b.webhooks(time.Minute)
			b.addTemplate("letter", domain.TemplateCategoryMarketing, `Hello {{ contact.first_name }}`)
			b.addSubscribers("news", 1) // the list of the automation
			letter := b.addBroadcast(testBroadcast{})
			b.moveBroadcasts()
			require.Equal(t, "processing", b.broadcastField(letter, "status"))
			bob := b.contactID("bob@example.test")
			bounce := func() int {
				return deliver(sendGridDelivery(sendGridEvent("bob@example.test", bounced, nil)))
			}

			b.mark(state)
			assert.ErrorIs(t, sources["authentication hook"].ask(), domain.ErrSendingBusy) // it keeps a trace of the call
			before := b.content()
			assert.ErrorIs(t, sources["API"].ask(), domain.ErrSendingBusy)
			var refusal *smtp.SMTPError
			if assert.ErrorAs(t, sources["SMTP relay"].ask(), &refusal) {
				assert.Equal(t, 451, refusal.Code)
			}
			assert.GreaterOrEqual(t, bounce(), 500, "the provider delivers it again")
			assert.ErrorIs(t, b.control.Pause(ctx, b.id, letter), domain.ErrSendingBusy)
			assert.Equal(t, before, b.content())
			assert.ErrorIs(t, b.deleteContact(bob, false), domain.ErrSendingBusy)
			assert.Equal(t, 1, queryInt(t, b.db, `SELECT count(*) FROM contacts WHERE id = $1`, bob))

			b.mark("ready")
			assert.NoError(t, sources["API"].ask())
			assert.NoError(t, sources["SMTP relay"].ask())
			assert.NoError(t, sources["authentication hook"].ask())
			assert.Equal(t, http.StatusOK, bounce())
			assert.Equal(t, "hard_bounced", b.deliveryState(bounced))
			assert.NoError(t, b.control.Pause(ctx, b.id, letter))
			b.eraseContact(bob)
			assert.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM contacts WHERE id = $1`, bob))
		})
		t.Run(state+", the lists", func(t *testing.T) {
			b := newListsBench(t)
			mux := http.NewServeMux()
			apphttp.NewNotificationCenterHandler(nil, b.lists, b.log, nil).RegisterRoutes(mux)
			link := "/unsubscribe-oneclick?" + url.Values{
				"wid": {b.id}, "email": {"ada@example.test"}, "email_hmac": {domain.ComputeEmailHMAC("ada@example.test", newsletterSecret)}, "lids": {"news"},
			}.Encode()
			unsubscribe := func() int {
				request := httptest.NewRequest(http.MethodPost, link, strings.NewReader("List-Unsubscribe=One-Click"))
				request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				answer := httptest.NewRecorder()
				mux.ServeHTTP(answer, request)
				return answer.Code
			}
			b.mark(state)
			assert.ErrorIs(t, b.subscribes("new@example.test", "news"), domain.ErrSendingBusy)
			assert.Empty(t, b.on("new@example.test"), "the contact is created, not subscribed")
			before := b.content()
			assert.Equal(t, http.StatusServiceUnavailable, unsubscribe())
			assert.Equal(t, before, b.content())

			b.mark("ready")
			assert.NoError(t, b.subscribes("new@example.test", "news"))
			assert.Equal(t, "news=active", b.on("new@example.test"))
			assert.Equal(t, http.StatusOK, unsubscribe())
			assert.Equal(t, "news=unsubscribed promo=active", b.on("ada@example.test"))
		})
	}
}
