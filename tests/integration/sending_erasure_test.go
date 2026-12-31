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
	"github.com/Notifuse/notifuse/internal/service"
	"github.com/Notifuse/notifuse/internal/service/sending"
)

// contacts is the service that deletes contacts, with the sending engine.
func (b *sendingBench) contacts() *service.ContactService {
	contacts := service.NewContactService(repository.NewContactRepository(b.workspaces), b.workspaces, ownerAuth{}, repository.NewMessageHistoryRepository(b.workspaces),
		repository.NewInboundWebhookEventRepository(b.workspaces), repository.NewContactListRepository(b.workspaces), repository.NewContactTimelineRepository(b.workspaces),
		repository.NewWebAnalyticsRepository(b.workspaces, b.log), repository.NewEmailQueueRepository(b.workspaces), repository.NewCustomEventRepository(b.workspaces),
		repository.NewSegmentRepository(b.workspaces), repository.NewContactSegmentQueueRepository(b.workspaces), b.log)
	contacts.SetErasureRepository(repository.NewContactErasureRepository(b.workspaces, repository.WithSendingSchema()))
	contacts.SetSendErasureRepository(b.repo)
	return contacts
}

func (b *sendingBench) retention() domain.DataRetentionRepository {
	return repository.NewDataRetentionRepository(b.workspaces, repository.WithSendingEngine(b.repo))
}

func (b *sendingBench) deleteContact(contactID string, forgetOptOuts bool) error {
	return b.contacts().DeleteContact(context.Background(), b.id, domain.ContactDesignation{ContactID: contactID}, domain.DeleteContactOptions{ForgetOptOuts: forgetOptOuts})
}

func (b *sendingBench) eraseContact(contactID string) {
	b.t.Helper()
	require.NoError(b.t, b.deleteContact(contactID, false))
}

// expireContacts deletes contacts who did nothing for long as the retention of the workspace does, without
// erasing their history yet.
func (b *sendingBench) expireContacts(contactIDs ...string) {
	b.t.Helper()
	for _, id := range contactIDs {
		mustExec(b.t, b.db, `UPDATE contacts SET db_created_at = now() - INTERVAL '8 days' WHERE id = $1`, id)
	}
	deleted, _, err := b.retention().DeleteExpiredContacts(context.Background(), b.id, "00000000-0000-4000-8000-000000000001", domain.ExpiredContactsQuery{EngagedBefore: time.Now().Add(time.Hour), Limit: 100}, contactIDs)
	require.NoError(b.t, err)
	require.Len(b.t, deleted, len(contactIDs))
}

// dailyErasure finishes the erasures a day later, as the daily run does, and returns how many are left.
func (b *sendingBench) dailyErasure() int {
	b.t.Helper()
	ctx := context.Background()
	mustExec(b.t, b.db, `UPDATE data_retention_erasure_queue SET enqueued_at = enqueued_at - INTERVAL '1 day'`)
	requests, err := b.retention().ErasureQueue(ctx, b.id, time.Now(), nil, 200)
	require.NoError(b.t, err)
	require.Empty(b.t, b.contacts().EraseDeletedContacts(ctx, b.id, requests))
	return queryInt(b.t, b.db, `SELECT count(*) FROM data_retention_erasure_queue`)
}

// mentions returns the tables whose rows contain one of the texts, whatever the column. The requests of the
// erasures are left out.
func (b *sendingBench) mentions(texts ...string) []string {
	b.t.Helper()
	found := []string{}
	for _, table := range queryStrings(b.t, b.db, `SELECT tablename FROM pg_tables WHERE schemaname = 'public' AND tablename <> 'data_retention_erasure_queue' ORDER BY 1`) {
		for _, text := range texts {
			if queryInt(b.t, b.db, `SELECT count(*) FROM "`+table+`" t WHERE to_jsonb(t)::text ILIKE '%' || $1 || '%'`, text) > 0 {
				found = append(found, table)
				break
			}
		}
	}
	return found
}

// requireForgotten checks, a day after its deletion, that nothing is left of a contact.
func (b *sendingBench) requireForgotten(contactID, address string) {
	b.t.Helper()
	assert.Zero(b.t, b.dailyErasure(), "the erasure is over")
	assert.Empty(b.t, b.mentions(contactID, address))
	assert.Zero(b.t, queryInt(b.t, b.db, `SELECT count(*) FROM send_request_inputs`))
	b.requireConsistent()
}

// Requirements: SEND-022, SEND-083, SEND-122, SEND-139.
func TestContactErasureDuringSendKeepsNoPersonalData(t *testing.T) {
	ways := map[string]func(b *sendingBench, contactID string){
		"by hand":          func(b *sendingBench, contactID string) { b.eraseContact(contactID) },
		"by the retention": func(b *sendingBench, contactID string) { b.expireContacts(contactID); b.dailyErasure() },
	}
	for way, erase := range ways {
		for _, tt := range []struct{ reply, want string }{
			{"250 queued", "sent"},
			{"554 5.7.1 ada@example.test does not want this", "failed:provider_refused"},
			{refusedForGood, "failed:provider_refused"},
			{"451 4.3.0 ada@example.test, later", "skipped:contact_deleted"},
			{"", "sent"},
		} {
			for _, after := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, answer %q, after it %v", way, tt.reply, after), func(t *testing.T) {
					b := newSendingBench(t)
					b.addNotification("order")
					id := b.send(order("ada@example.test", ""))
					b.transactional.onMessage(answers(tt.reply))
					stopped := newBarrier(t, "the call to the provider")
					if after {
						sending.SetAttemptHooks(&sending.AttemptHooks{AfterTransmit: stopped.hook})
					} else {
						sending.SetAttemptHooks(&sending.AttemptHooks{BeforeTransmit: stopped.hook})
					}
					claim := b.claimOrder()
					attempt := inBackground(t, "the attempt", func() { b.run(claim) })
					stopped.wait()
					erase(b, claim.Request.ContactID)
					assert.Equal(t, 1, b.requests(), "the attempt still holds its request")
					assert.Equal(t, 1, queryInt(t, b.db, `SELECT count(*) FROM data_retention_erasure_queue`), "the erasure is not over")
					stopped.open()
					attempt()

					require.Len(t, b.transactional.received(), 1)
					if tt.reply != "" {
						assert.Equal(t, tt.want, b.status(id))
					}
					assert.Empty(t, b.mentions("ada@example.test"), "nothing personal is written behind the erasure")
					b.makeDue()
					b.requireForgotten(claim.Request.ContactID, "ada@example.test")
					assert.Len(t, b.transactional.received(), 1, "the email is not sent again")
				})
			}
		}
		t.Run(way+", before the last check", func(t *testing.T) {
			b := newSendingBench(t)
			b.addNotification("order")
			id := b.send(order("ada@example.test", ""))
			checking := newBarrier(t, "the last check")
			sending.SetAttemptHooks(&sending.AttemptHooks{BeforeAuthorize: checking.hook})
			claim := b.claimOrder()
			attempt := inBackground(t, "the attempt", func() { b.run(claim) })
			checking.wait()
			erase(b, claim.Request.ContactID)
			checking.open()
			attempt()
			assert.Equal(t, "skipped:contact_deleted", b.status(id))
			assert.Empty(t, b.transactional.received())
			assert.Zero(t, b.effectsLeft())
			b.requireForgotten(claim.Request.ContactID, "ada@example.test")
		})
		t.Run(way+", and the server died", func(t *testing.T) {
			b := newSendingBench(t)
			b.addNotification("order")
			id := b.send(order("ada@example.test", ""))
			claim := b.claimOrder()
			erase(b, claim.Request.ContactID)
			assert.Equal(t, "pending", b.status(id))
			assert.Equal(t, 1, b.dailyErasure(), "the lease is not over")
			b.endLease(id)
			b.requireForgotten(claim.Request.ContactID, "ada@example.test")
			assert.Equal(t, "skipped:contact_deleted", b.status(id))
		})
	}
}

// Requirements: SEND-083.
func TestContactErasureDuringAReturnKeepsNoPersonalData(t *testing.T) {
	ctx := context.Background()
	events := map[string]func(b *listsBench, id string) error{
		"a complaint": func(b *listsBench, id string) error {
			_, err := b.repo.ApplyReturn(ctx, b.id, returned(domain.SendReturnKindComplaint, id))
			return err
		},
		"a bounce": func(b *listsBench, id string) error {
			_, err := b.repo.ApplyReturn(ctx, b.id, returned(domain.SendReturnKindSoftBounce, id))
			return err
		},
		"an open": func(b *listsBench, id string) error { return b.repo.RecordOpen(ctx, b.id, id) },
		"a click": func(b *listsBench, id string) error {
			return b.repo.RecordClick(ctx, b.id, id, "https://acme.test/ada@example.test", true)
		},
		"an unsubscribe": func(b *listsBench, id string) error {
			return b.lists.UnsubscribeFromLists(ctx, &domain.UnsubscribeFromListsRequest{
				WorkspaceID: b.id, Email: "ada@example.test", EmailHMAC: domain.ComputeEmailHMAC("ada@example.test", newsletterSecret), ListIDs: []string{"news"}, MessageID: id}, false)
		},
	}
	for event, apply := range events {
		// The erasure comes once the event found its contact, or once it wrote everything.
		for _, erasedFirst := range []bool{true, false} {
			for _, way := range []string{"by hand", "by the retention"} {
				t.Run(fmt.Sprintf("%s, erased first %v, %s", event, erasedFirst, way), func(t *testing.T) {
					b := newListsBench(t)
					b.listen()
					id, status := b.sentNewsletter("ada@example.test", "news")
					require.Equal(t, "sent", status)
					stopped := newBarrier(t, "the event")
					if erasedFirst {
						repository.SetSendingHooks(&repository.SendingHooks{BeforeReturnLocks: stopped.hook})
					} else {
						repository.SetSendingHooks(&repository.SendingHooks{BeforeReturnCommit: stopped.hook})
					}
					var err error
					applied := inBackground(t, "the event", func() { err = apply(b, id) })
					stopped.wait()
					repository.SetSendingHooks(nil)
					erase := func() {
						if way == "by hand" {
							b.eraseContact(b.ada.ID)
						} else {
							b.expireContacts(b.ada.ID)
						}
					}
					if erasedFirst {
						erase()
						stopped.open()
						applied()
					} else {
						erased := inBackground(t, "the erasure", erase)
						b.waitForLockWaiters(1)
						stopped.open()
						applied()
						erased()
					}
					require.NoError(t, err)
					b.applyEffects()
					assert.Zero(t, b.dailyErasure())
					assert.Subset(t, []string{"webhook_deliveries"}, b.mentions(b.ada.ID, "ada@example.test"))
					assert.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM webhook_deliveries WHERE event_type NOT IN ('contact.deleted', 'segment.left')`))
					assert.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM contact_lists`))
					if erasedFirst || way == "by hand" {
						assert.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM soft_bounces`), "the retention leaves those it finds for a month")
					}
					if erasedFirst {
						assert.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM suppressions`))
					}
				})
			}
		}
	}
}

func TestContactErasureDuringARefusedAddressKeepsItForgotten(t *testing.T) {
	for _, copied := range []bool{false, true} {
		t.Run(fmt.Sprintf("the copy is refused %v", copied), func(t *testing.T) {
			b := newSendingBench(t)
			b.addNotification("order")
			send := order("ada@example.test", "")
			send.EmailOptions.CC = []string{"grace@example.test"}
			b.send(send)
			refused := 0
			b.transactional.onRecipient(func() string {
				refused++
				if copied == (refused == 2) {
					return refusedForGood
				}
				return "250 ok"
			})
			leaving := newBarrier(t, "the call to the provider")
			sending.SetAttemptHooks(&sending.AttemptHooks{BeforeTransmit: leaving.hook})
			claim := b.claimOrder()
			attempt := inBackground(t, "the attempt", func() { b.run(claim) })
			leaving.wait()
			require.NoError(t, b.deleteContact(claim.Request.ContactID, true))
			leaving.open()
			attempt()
			b.applyEffects()
			b.requireForgotten(claim.Request.ContactID, "ada@example.test")
			assert.Empty(t, b.blocks("ada@example.test"))
			assert.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM address_states WHERE address_hash = contact_opt_out_hash('ada@example.test')`))
			if copied {
				assert.Equal(t, "hard_bounce:smtp_rcpt_refusal", b.blocks("grace@example.test"), "the address of someone else")
			}
		})
	}
}

func TestContactErasureDuringAnAddressReuseEmptiesOldMessages(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	ada := b.addContact("ada@example.test", "Ada")
	mustExec(t, b.db, `INSERT INTO message_history (id, contact_email, template_id, channel, message_data, status, sent_at, created_at, updated_at)
		VALUES ('old', 'ada@example.test', 'order', 'email', '{"name": "Ada"}', 'sent', now(), now(), now())`)
	b.expireContacts(ada.ID)
	next := b.addContact("ada@example.test", "Grace")
	id := b.send(order("ada@example.test", ""))
	assert.Zero(t, b.dailyErasure())
	assert.Equal(t, "DELETED_EMAIL {}", queryString(t, b.db, `SELECT contact_email || ' ' || message_data FROM message_history WHERE id = 'old'`))
	assert.Equal(t, next.ID, queryString(t, b.db, `SELECT contact_id FROM message_history WHERE id = $1 AND contact_email = 'ada@example.test'`, id), "the new one keeps theirs")
	b.attempt()
	assert.Equal(t, "sent", b.status(id))
}

func TestAddressesWithoutAContactAreForgotten(t *testing.T) {
	ctx := context.Background()
	fouryears := time.Now().AddDate(-3, 0, 0)
	purge := func(b *sendingBench) {
		_, err := repository.NewContactErasureRepository(b.workspaces, repository.WithSendingSchema()).PurgeOptOutHashes(ctx, b.id, fouryears)
		require.NoError(b.t, err)
	}
	known := func(b *sendingBench) int { return queryInt(b.t, b.db, `SELECT count(*) FROM address_states`) }

	t.Run("a bounce of someone who left", func(t *testing.T) {
		b := newSendingBench(t)
		b.addNotification("order")
		b.bounceSoftly()
		b.expireContacts(b.contactID("ada@example.test"))
		purge(b)
		assert.Equal(t, 1, known(b), "it is recent")
		mustExec(t, b.db, `UPDATE address_states SET last_activity_at = now() - INTERVAL '32 days'`)
		purge(b)
		assert.Zero(t, known(b))
		assert.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM soft_bounces`))
	})
	t.Run("a bounce of someone who is still there", func(t *testing.T) {
		b := newSendingBench(t)
		b.addNotification("order")
		b.bounceSoftly()
		mustExec(t, b.db, `UPDATE address_states SET last_activity_at = now() - INTERVAL '4 years'`)
		purge(b)
		assert.Equal(t, 1, known(b))
	})
	for name, leave := range map[string]func(b *sendingBench, contactID string){
		"by hand":          func(b *sendingBench, contactID string) { b.eraseContact(contactID) },
		"by the retention": func(b *sendingBench, contactID string) { b.expireContacts(contactID) },
		"to another address": func(b *sendingBench, contactID string) {
			mustExec(b.t, b.db, `UPDATE contacts SET email = 'new@example.test' WHERE id = $1`, contactID)
		},
	} {
		t.Run("an old block, and its contact leaves today "+name, func(t *testing.T) {
			b := newSendingBench(t)
			ada := b.addContact("ada@example.test", "Ada")
			b.suppress("ada@example.test", domain.SuppressionCauseHardBounce)
			mustExec(t, b.db, `INSERT INTO address_states (address_hash, last_activity_at) VALUES (contact_opt_out_hash('ada@example.test'), now() - INTERVAL '4 years')
				ON CONFLICT (address_hash) DO UPDATE SET last_activity_at = EXCLUDED.last_activity_at`)
			leave(b, ada.ID)
			purge(b)
			assert.NotEmpty(t, b.blocks("ada@example.test"), "it is kept as long as the opt-outs, from today")
			mustExec(t, b.db, `UPDATE address_states SET last_activity_at = now() - INTERVAL '1 year'`)
			purge(b)
			assert.NotEmpty(t, b.blocks("ada@example.test"), "longer than an address that nothing stops")
			mustExec(t, b.db, `UPDATE address_states SET last_activity_at = now() - INTERVAL '4 years'`)
			purge(b)
			assert.Empty(t, b.blocks("ada@example.test"))
			assert.Zero(t, known(b))
		})
	}
	t.Run("an address used meanwhile", func(t *testing.T) {
		b := newSendingBench(t)
		mustExec(t, b.db, `INSERT INTO address_states (address_hash, last_activity_at) VALUES (contact_opt_out_hash('ada@example.test'), now() - INTERVAL '40 days')`)
		use := b.holdLock(`UPDATE address_states SET last_activity_at = now()`)
		purged := inBackground(t, "the purge", func() { purge(b) })
		b.waitForLockWaiters(1)
		use()
		purged()
		assert.Equal(t, 1, known(b))
	})
}

// Requirements: SEND-083.
func TestContactErasureDuringAnEffectKeepsNoAddress(t *testing.T) {
	t.Run("the effect first", func(t *testing.T) {
		b := newSendingBench(t)
		b.sentTogether("ada@example.test")
		contactID := b.contactID("ada@example.test")
		effects := b.claimEffects()
		commit := b.holdLock(`LOCK TABLE webhook_deliveries IN ACCESS EXCLUSIVE MODE`)
		var err error
		applied := inBackground(t, "the effects", func() { err = b.repo.ApplyEffects(context.Background(), b.id, effects) })
		b.waitForLockWaiters(1)
		erased := inBackground(t, "the erasure", func() { b.eraseContact(contactID) })
		b.waitForLockWaiters(2)
		commit()
		applied()
		erased()
		require.NoError(t, err)
		b.requireForgotten(contactID, "ada@example.test")
	})
	t.Run("an effect that names nobody", func(t *testing.T) {
		b := newSendingBench(t)
		b.sentTogether("ada@example.test")
		contactID := b.contactID("ada@example.test")
		mustExec(t, b.db, `UPDATE outbox SET contact_id = NULL`)
		b.eraseContact(contactID)
		b.applyEffects()
		b.requireForgotten(contactID, "ada@example.test")
	})
}

func TestContactErasureWithEveryKindOfRowLeavesNothing(t *testing.T) {
	b := newBroadcastBench(t)
	b.addNotification("order")
	b.listen()
	mustExec(t, b.db, `UPDATE webhook_subscriptions SET settings = jsonb_set(settings, '{event_types}', settings->'event_types' || '["contact.created", "contact.updated", "contact.deleted"]')`)
	sent := b.sentOrder("ada@example.test")
	b.apply(returned(domain.SendReturnKindSoftBounce, sent))
	contactID := b.contactID("ada@example.test")
	mustExec(t, b.db, `INSERT INTO contact_lists (contact_id, list_id, status) VALUES ($1, 'news', 'active')`, contactID)
	campaign := b.created(3, testBroadcast{})
	require.NoError(t, b.control.Pause(context.Background(), b.id, campaign))
	refused := b.refusedOrder("1 hour")
	require.Equal(t, 1, queryInt(t, b.db, `SELECT count(*) FROM send_request_inputs WHERE request_id = $1`, refused))
	b.send(order("ada@example.test", "waits"))
	held := b.send(order("ada@example.test", "died"))
	b.claimOrder()
	b.claimOrder()
	mustExec(t, b.db, `UPDATE send_requests SET lease_until = now() - INTERVAL '1 minute' WHERE id = $1`, held)
	mustExec(t, b.db, `UPDATE send_requests SET status = 'queued', lease_until = NULL, claim_token = NULL WHERE status = 'claimed' AND id <> $1`, held)
	mustExec(t, b.db, `UPDATE contacts SET first_name = 'Countess' WHERE id = $1`, contactID)
	require.NotZero(t, b.effectsLeft())

	b.eraseContact(contactID)
	assert.Equal(t, []string{"webhook_deliveries"}, b.mentions(contactID, "ada@example.test"))
	assert.Equal(t, []string{"contact.deleted"}, queryStrings(t, b.db, `SELECT DISTINCT event_type FROM webhook_deliveries WHERE payload::text LIKE '%ada@example.test%'`))
	assert.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM send_request_inputs i JOIN message_history m ON m.id = i.request_id WHERE m.contact_email = 'DELETED_EMAIL'`))
	assert.Equal(t, 3, b.requests(), "those of the other readers")
	assert.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM address_states`))
	assert.Zero(t, b.dailyErasure())
	b.requireConsistent()
}

func TestContactErasureDuringTheEndOfASendIsNotOverYet(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	b.send(order("ada@example.test", ""))
	claim := b.claimOrder()
	contactID := claim.Request.ContactID
	leaving := newBarrier(t, "the call to the provider")
	hookAttempts(t, sending.AttemptHooks{BeforeTransmit: leaving.hook})
	attempt := inBackground(t, "the attempt", func() { b.run(claim) })
	leaving.wait()
	mustExec(t, b.db, `INSERT INTO outbox (id, idempotency_key, kind, contact_id, payload, done_at) VALUES (gen_random_uuid(), 'old', 'message_webhook', $1::uuid, '{}', now())`, contactID)
	mustExec(t, b.db, `DELETE FROM contacts WHERE id = $1`, contactID)

	// The attempt ends once the messages were emptied, and before the erasure reads what is left.
	release := b.holdLock(`SELECT 1 FROM outbox WHERE idempotency_key = 'old' FOR UPDATE`)
	scope := domain.ErasureScope{ContactID: contactID, Email: "ada@example.test"}
	var over bool
	var err error
	erased := inBackground(t, "the erasure", func() { over, err = b.repo.EraseContactEmails(context.Background(), b.id, scope) })
	b.waitForLockWaiters(1)
	leaving.open()
	attempt()
	require.Zero(t, b.requests())
	require.Equal(t, 1, queryInt(t, b.db, `SELECT count(*) FROM message_history WHERE contact_id = $1`, contactID), "its message is still linked")
	release()
	erased()
	require.NoError(t, err)
	assert.False(t, over)

	over, err = b.repo.EraseContactEmails(context.Background(), b.id, scope)
	require.NoError(t, err)
	assert.True(t, over)
	assert.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM message_history WHERE contact_id IS NOT NULL OR contact_email <> 'DELETED_EMAIL'`))
}

// An email can name no contact: only its address links it to somebody.
func TestContactErasureFollowsTheAddressOfUnnamedEmails(t *testing.T) {
	ctx := context.Background()
	pose := func(t *testing.T) (*sendingBench, domain.ErasureScope, string) {
		b := newSendingBench(t)
		b.addNotification("order")
		id := b.send(order("ada@example.test", ""))
		contactID := b.contactID("ada@example.test")
		mustExec(t, b.db, `UPDATE send_requests SET contact_id = NULL`)
		mustExec(t, b.db, `UPDATE message_history SET contact_id = NULL`)
		return b, domain.ErasureScope{ContactID: contactID, Email: "ada@example.test"}, id
	}
	address := func(b *sendingBench) string {
		return queryString(b.t, b.db, `SELECT contact_email FROM message_history`)
	}

	t.Run("nobody else has the address", func(t *testing.T) {
		b, scope, id := pose(t)
		alive := scope
		alive.ContactAlive = true
		require.NoError(t, b.repo.EndContactEmails(ctx, b.id, alive))
		assert.Zero(t, b.requests())
		assert.Equal(t, "skipped:contact_deleted", b.status(id))
		assert.Equal(t, "DELETED_EMAIL", address(b))
	})
	t.Run("someone else took it", func(t *testing.T) {
		b, scope, id := pose(t)
		mustExec(t, b.db, `UPDATE contacts SET id = gen_random_uuid()`)
		mustExec(t, b.db, `INSERT INTO message_history (id, contact_email, template_id, channel, message_data, status, delivery_state, source_kind, created_at, updated_at)
			VALUES ('old', 'ada@example.test', 'order', 'email', '{}', 'sent', 'none', 'transactional', now(), now())`)
		require.NoError(t, b.repo.EndContactEmails(ctx, b.id, scope))
		over, err := b.repo.EraseContactEmails(ctx, b.id, scope)
		require.NoError(t, err)
		assert.True(t, over)
		assert.Equal(t, 1, b.requests())
		assert.Equal(t, 2, queryInt(t, b.db, `SELECT count(*) FROM message_history WHERE contact_email = 'ada@example.test'`))
		assert.Equal(t, "pending", b.status(id))
	})
	t.Run("an attempt holds it", func(t *testing.T) {
		b, scope, id := pose(t)
		b.claimOrder()
		mustExec(t, b.db, `DELETE FROM contacts`)
		over, err := b.repo.EraseContactEmails(ctx, b.id, scope)
		require.NoError(t, err)
		assert.False(t, over)
		assert.Equal(t, "ada@example.test", address(b), "the attempt still needs it")
		b.endLease(id)
		over, err = b.repo.EraseContactEmails(ctx, b.id, scope)
		require.NoError(t, err)
		assert.True(t, over)
		assert.Equal(t, "DELETED_EMAIL", address(b))
	})
}

func TestErasedContactsLeaveOnlyTheirDepartureInTheDeliveries(t *testing.T) {
	b := newSendingBench(t)
	mustExec(t, b.db, `INSERT INTO webhook_subscriptions (id, name, url, secret, settings, enabled) VALUES ('hook', 'Hook', 'https://example.test', 's', '{"event_types":["contact.updated"]}', false)`)
	b.addContact("grace@example.test", "Grace")
	const ada, grace = "11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222"
	for _, delivery := range [][3]string{
		{"by id", "contact.updated", `{"contact_id": "` + ada + `"}`},
		{"by address", "email.sent", `{"email": "ada@example.test"}`},
		{"by the address of the contact", "contact.updated", `{"contact": {"email": "ada@example.test"}}`},
		{"by the address of the event", "custom_event.created", `{"custom_event": {"email": "ada@example.test"}}`},
		{"kept: gone", "contact.deleted", `{"contact_id": "` + ada + `", "email": "ada@example.test"}`},
		{"kept: left", "segment.left", `{"contact_id": "` + ada + `", "email": "ada@example.test"}`},
		{"kept: someone else", "email.sent", `{"email": "alan@example.test"}`},
		{"kept: the address was taken", "email.sent", `{"email": "grace@example.test"}`},
		{"the former holder", "email.sent", `{"contact_id": "` + grace + `", "email": "grace@example.test"}`},
	} {
		mustExec(t, b.db, `INSERT INTO webhook_deliveries (id, subscription_id, event_type, payload, status) VALUES ($1, 'hook', $2, $3, 'delivered')`, delivery[0], delivery[1], delivery[2])
	}
	_, err := repository.NewContactErasureRepository(b.workspaces, repository.WithSendingSchema()).DeleteWebhookDeliveriesOf(context.Background(), b.id,
		[]domain.ErasureScope{{ContactID: ada, Email: "ada@example.test"}, {ContactID: grace, Email: "grace@example.test"}})
	require.NoError(t, err)
	assert.Equal(t, []string{"kept: gone", "kept: left", "kept: someone else", "kept: the address was taken"}, queryStrings(t, b.db, `SELECT id FROM webhook_deliveries ORDER BY id`))
}

// Requirements: SEND-084.
func TestContactErasureKeepsAnActiveSuppression(t *testing.T) {
	for _, active := range []bool{true, false} {
		for _, forget := range []bool{true, false} {
			t.Run(fmt.Sprintf("active %v, forgotten %v", active, forget), func(t *testing.T) {
				b := newSendingBench(t)
				b.addNotification("order")
				b.bounceSoftly()
				b.suppress("ada@example.test", domain.SuppressionCauseHardBounce)
				if !active {
					mustExec(t, b.db, `UPDATE suppressions SET active = false`)
				}
				require.NoError(t, b.deleteContact(b.contactID("ada@example.test"), forget))
				kept := 0
				if active && !forget {
					kept = 1
				}
				assert.Equal(t, kept, queryInt(t, b.db, `SELECT count(*) FROM suppressions`))
				assert.Equal(t, kept, queryInt(t, b.db, `SELECT count(*) FROM address_states`))
				assert.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM soft_bounces`))
				b.addContact("ada@example.test", "Ada")
				id := b.send(order("ada@example.test", ""))
				b.attempt()
				if kept == 1 {
					assert.Contains(t, b.status(id), "skipped:")
				} else {
					assert.Equal(t, "sent", b.status(id))
				}
			})
		}
	}
}

// Requirements: SEND-071, SEND-119.
func TestContactErasureOfAPausedBroadcastEmailNeverSends(t *testing.T) {
	ctx := context.Background()
	b := newBroadcastBench(t)
	id := b.created(3, testBroadcast{})
	claim := b.claimLetter()
	leaving := newBarrier(t, "the call to the provider")
	hookAttempts(t, sending.AttemptHooks{BeforeTransmit: leaving.hook})
	b.marketing.onMessage(answers("451 4.3.0 later"))
	attempt := inBackground(t, "the attempt", func() { b.run(claim) })
	leaving.wait()
	require.NoError(t, b.control.Pause(ctx, b.id, id))
	other := queryString(t, b.db, `SELECT contact_id FROM broadcast_recipients WHERE contact_id <> $1 LIMIT 1`, claim.Request.ContactID)
	b.eraseContact(claim.Request.ContactID)
	b.eraseContact(other)
	leaving.open()
	attempt()
	b.marketing.onMessage(nil)
	require.NoError(t, b.control.Resume(ctx, b.id, id))
	mustExec(t, b.db, `UPDATE send_requests SET eligible_at = clock_timestamp()`)
	b.finishBroadcast(id)
	assert.Len(t, b.marketing.received(), 2, "the call under way, and the one reader left")
	b.requireForgotten(claim.Request.ContactID, other)
}

func TestRetentionOfContactsDuringAnUnsubscribeFinishes(t *testing.T) {
	b := newListsBench(t)
	id := b.newsletter("ada@example.test", "news")
	written := newBarrier(t, "the end of the unsubscribe")
	repository.SetSendingHooks(&repository.SendingHooks{BeforeReturnCommit: written.hook})
	unsubscribed := inBackground(t, "the unsubscribe", func() { b.unsubscribe("ada@example.test", "", "news", "promo") })
	written.wait()
	expired := inBackground(t, "the retention", func() { b.expireContacts(b.ada.ID) })
	b.waitForLockWaiters(1)
	written.open()
	unsubscribed()
	expired()
	assert.Equal(t, "news=unsubscribed promo=unsubscribed", b.kept("ada@example.test"), "the refusals are kept")
	b.requireForgotten(b.ada.ID, "ada@example.test")
	assert.Equal(t, "skipped:contact_deleted", b.status(id))
	assert.Empty(t, b.marketing.received())
}

func TestRetentionOfContactsDuringAClickKeepsTheContact(t *testing.T) {
	b := newSendingBench(t)
	b.addNotification("order")
	id := b.sentOrder("ada@example.test")
	contact := b.contactID("ada@example.test")
	mustExec(t, b.db, `UPDATE contacts SET created_at = now() - INTERVAL '1 year', db_created_at = now() - INTERVAL '1 year'`)
	mustExec(t, b.db, `DELETE FROM contact_engagement`)
	query := domain.ExpiredContactsQuery{EngagedBefore: time.Now().Add(-time.Hour), Limit: 100}
	listed, err := b.retention().ListExpiredContacts(context.Background(), b.id, query)
	require.NoError(t, err)
	require.Equal(t, []string{contact}, listed, "it did nothing for long")

	written := newBarrier(t, "the click is written")
	repository.SetSendingHooks(&repository.SendingHooks{BeforeReturnCommit: written.hook})
	clicked := inBackground(t, "the click", func() { b.click(id, shopLink, true) })
	written.wait()
	var deleted []string
	expired := inBackground(t, "the retention", func() {
		deleted, _, err = b.retention().DeleteExpiredContacts(context.Background(), b.id, "00000000-0000-4000-8000-000000000001", query, listed)
	})
	b.waitForLockWaiters(1)
	written.open()
	clicked()
	expired()
	require.NoError(t, err)
	assert.Empty(t, deleted)
	assert.Equal(t, contact, b.contactID("ada@example.test"))
	assert.Equal(t, 1, queryInt(t, b.db, `SELECT count(*) FROM contact_engagement WHERE last_engaged_at > now() - INTERVAL '1 minute'`))
}

// Requirements: SEND-092.
func TestPurgeOfAFinishedJourneyKeepsItsLastEmail(t *testing.T) {
	ctx := context.Background()
	b := newSendingBench(t)
	b.addAutomation(domain.TemplateCategoryMarketing, emailStep("mail", ""))
	contact := b.addContact("ada@example.test", "Ada")
	b.enrol(contact, "mail")
	b.tick(b.newExecutor(b.admission))
	require.Equal(t, "/completed", b.journey())
	mustExec(t, b.db, `UPDATE contact_automations SET entered_at = now() - INTERVAL '1 year'`)
	left := func() int {
		b.t.Helper()
		counted, err := b.retention().CountCategory(ctx, b.id, domain.RetentionAutomationHistory, time.Now().Add(-time.Hour))
		require.NoError(t, err)
		purged, err := b.retention().PurgeCategory(ctx, b.id, domain.RetentionAutomationHistory, time.Now().Add(-time.Hour), 100, nil)
		require.NoError(t, err)
		assert.Equal(t, counted, purged, "the preview tells what the purge does")
		return queryInt(t, b.db, `SELECT count(*) FROM contact_automations`)
	}
	assert.Equal(t, 1, left(), "its email waits")
	id := b.journeyEmail()
	b.marketing.onMessage(answers("550 5.7.1 no"))
	b.run(b.claim(domain.SendRoleMarketing, "mkt"))
	require.Equal(t, "failed:provider_refused", b.status(id))
	assert.Equal(t, 1, left(), "its email can be relaunched")
	b.marketing.onMessage(nil)
	_, err := b.admission.Relaunch(ctx, b.id, id)
	require.NoError(t, err)
	assert.Equal(t, 1, left())
	b.run(b.claim(domain.SendRoleMarketing, "mkt"))
	assert.Equal(t, "sent", b.status(id))
	assert.Zero(t, left())
}

// emptyOldMessages empties the messages of more than a year, as a run of the retention does.
func (b *sendingBench) emptyOldMessages(limit int) (emptied int64) {
	b.t.Helper()
	var at domain.OldMessagesPosition
	for more := true; more; {
		var some int64
		var err error
		some, at, more, err = b.retention().EmptyOldMessages(context.Background(), b.id, time.Now().AddDate(-1, 0, 0), at, limit)
		require.NoError(b.t, err)
		emptied += some
	}
	return emptied
}

func (b *sendingBench) agedMessages() {
	mustExec(b.t, b.db, `UPDATE message_history SET created_at = created_at - INTERVAL '2 years'`)
}

func (b *sendingBench) emptyMessages() int {
	return queryInt(b.t, b.db, `SELECT count(*) FROM message_history WHERE contact_email = 'DELETED_EMAIL'`)
}

// Requirements: SEND-141.
func TestRetentionOfOldMessagesDuringAResumeKeepsTheEmails(t *testing.T) {
	ctx := context.Background()
	t.Run("a broadcast that stays stopped", func(t *testing.T) {
		b := newBroadcastBench(t)
		id := b.created(3, testBroadcast{})
		held := b.claimLetter().Request.ID
		require.NoError(t, b.control.Pause(ctx, b.id, id))
		b.agedMessages()
		assert.EqualValues(t, 2, b.emptyOldMessages(1))
		assert.Equal(t, "pending", b.status(held))
		assert.Equal(t, 2, queryInt(t, b.db, `SELECT count(*) FROM message_history WHERE status = 'expired' AND cause = 'expired_while_paused' AND contact_email = 'DELETED_EMAIL'`))
		b.endLease(held)
		assert.EqualValues(t, 1, b.emptyOldMessages(1), "the next run comes back to it")
		require.NoError(t, b.control.Resume(ctx, b.id, id))
		b.finishBroadcast(id)
		assert.Empty(t, b.marketing.received())
		var refused *domain.ErrBroadcastActionRefused
		require.ErrorAs(t, b.control.Relaunch(ctx, b.id, id), &refused, "nobody is left to write to")
	})
	t.Run("a broadcast that is resumed", func(t *testing.T) {
		b := newBroadcastBench(t)
		id := b.created(3, testBroadcast{})
		require.NoError(t, b.control.Pause(ctx, b.id, id))
		b.agedMessages()
		locked := newBarrier(t, "the lock of the broadcast")
		repository.SetSendingHooks(&repository.SendingHooks{AfterSweepBroadcast: locked.hook})
		emptied := inBackground(t, "the retention", func() { b.emptyOldMessages(2) })
		locked.wait()
		resumed := inBackground(t, "the resume", func() { assert.NoError(t, b.control.Resume(ctx, b.id, id)) })
		b.waitForLockWaiters(1)
		repository.SetSendingHooks(nil)
		locked.open()
		emptied()
		resumed()
		b.finishBroadcast(id)
		sent := len(b.marketing.received())
		assert.Less(t, sent, 3, "one expired before the resume")
		assert.Equal(t, sent, queryInt(t, b.db, `SELECT count(*) FROM message_history WHERE status = 'sent'`))
		assert.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM message_history WHERE status = 'sent' AND contact_email = 'DELETED_EMAIL'`), "what leaves is told")
	})
	t.Run("an old message relaunched", func(t *testing.T) {
		b := newSendingBench(t)
		b.addNotification("order")
		id := b.refusedOrder("1 hour")
		b.agedMessages()
		relaunching := newBarrier(t, "the relaunch")
		repository.SetSendingHooks(&repository.SendingHooks{BeforeRelaunchInsert: relaunching.hook})
		relaunched := inBackground(t, "the relaunch", func() {
			_, err := b.admission.Relaunch(ctx, b.id, id)
			assert.NoError(t, err)
		})
		relaunching.wait()
		emptied := inBackground(t, "the retention", func() { b.emptyOldMessages(10) })
		b.waitForLockWaiters(1)
		relaunching.open()
		relaunched()
		emptied()
		assert.Zero(t, b.emptyMessages())
		b.attempt()
		assert.Equal(t, "sent", b.status(id))
		assert.EqualValues(t, 1, b.emptyOldMessages(10))
	})
	t.Run("a stop between the expiry and the emptying", func(t *testing.T) {
		b := newBroadcastBench(t)
		id := b.written(3)
		mustExec(t, b.db, `UPDATE message_history SET status = 'expired', cause = 'expired_while_paused', sent_at = NULL WHERE id IN (SELECT id FROM message_history ORDER BY id LIMIT 2)`)
		var refused *domain.ErrBroadcastActionRefused
		require.ErrorAs(t, b.control.Relaunch(ctx, b.id, id), &refused)
		require.Equal(t, 1, b.failRanks(`request_id IN (SELECT id FROM message_history WHERE status = 'sent')`, domain.MessageStatusFailed))
		require.NoError(t, b.control.Relaunch(ctx, b.id, id))
		b.finishBroadcast(id)
		assert.Len(t, b.marketing.received(), 1)
	})
	t.Run("many that wait before the others", func(t *testing.T) {
		b := newSendingBench(t)
		// In the order of the dates, the ids go down.
		mustExec(t, b.db, `INSERT INTO message_history (id, contact_email, template_id, channel, message_data, status, created_at, updated_at)
			SELECT to_char(900 - n, 'FM000'), 'ada@example.test', 'order', 'email', '{}', CASE WHEN n BETWEEN 3 AND 60 THEN 'pending' ELSE 'sent' END, now() - INTERVAL '2 years' + n * INTERVAL '1 minute', now()
			FROM generate_series(1, 100) n`)
		mustExec(t, b.db, `INSERT INTO send_requests (id, source_kind, role, commercial, priority, contact_email, status, eligible_at, expires_at, max_attempts)
			SELECT id, 'transactional', 'transactional', false, 1, 'ada@example.test', 'queued', now(), now() + INTERVAL '1 day', 3 FROM message_history WHERE status = 'pending'`)
		assert.EqualValues(t, 42, b.emptyOldMessages(10))
		assert.Equal(t, "898", queryString(t, b.db, `SELECT message_history_cursor_id FROM data_retention_state`), "the last one before those that wait")
		mustExec(t, b.db, `UPDATE message_history SET status = 'sent' WHERE status = 'pending'`)
		mustExec(t, b.db, `DELETE FROM send_requests`)
		assert.EqualValues(t, 58, b.emptyOldMessages(10), "the next run comes back to them")
	})
}

func TestOldDeliveriesGoInSlices(t *testing.T) {
	b := newSendingBench(t)
	b.listen()
	mustExec(t, b.db, `INSERT INTO webhook_deliveries (id, subscription_id, event_type, payload, created_at) SELECT gen_random_uuid(), 'listener', 'email.sent', '{}', now() - CASE WHEN n > 12000 THEN INTERVAL '1 day' ELSE INTERVAL '40 days' END
		FROM generate_series(1, 12003) n`)
	release := b.holdLock(`SELECT 1 FROM webhook_deliveries WHERE id = (SELECT id FROM webhook_deliveries ORDER BY created_at LIMIT 1) FOR UPDATE`)
	deliveries := repository.NewWebhookDeliveryRepository(b.workspaces, b.log, repository.WithDeliveriesDeletedInSlices())
	deleted, err := deliveries.CleanupOldDeliveries(context.Background(), b.id, 30)
	require.NoError(t, err)
	assert.EqualValues(t, 11999, deleted, "one is being sent")
	release()
	deleted, err = deliveries.CleanupOldDeliveries(context.Background(), b.id, 30)
	require.NoError(t, err)
	assert.EqualValues(t, 1, deleted)
	assert.Equal(t, 3, queryInt(t, b.db, `SELECT count(*) FROM webhook_deliveries`))
}
