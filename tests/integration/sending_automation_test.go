//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/repository"
	"github.com/Notifuse/notifuse/internal/service"
	"github.com/Notifuse/notifuse/internal/service/sending"
)

// step is a node of the automation of these tests.
func step(id string, kind domain.NodeType, next string, config map[string]interface{}) *domain.AutomationNode {
	node := &domain.AutomationNode{ID: id, AutomationID: "auto", Type: kind, Config: config}
	if next != "" {
		node.NextNodeID = &next
	}
	return node
}

func emailStep(id, next string) *domain.AutomationNode {
	return step(id, domain.NodeTypeEmail, next, map[string]interface{}{"template_id": "tpl"})
}

func delayStep(id, next string) *domain.AutomationNode {
	return step(id, domain.NodeTypeDelay, next, map[string]interface{}{"duration": 1, "unit": "hours"})
}

// addAutomation adds a live automation on the list "news", with its template.
func (b *sendingBench) addAutomation(category domain.TemplateCategory, nodes ...*domain.AutomationNode) {
	b.t.Helper()
	b.addTemplate("tpl", category, `Hello {{ contact.first_name }}`)
	mustExec(b.t, b.db, `INSERT INTO lists (id, name, description) VALUES ('news', 'News', '')`)
	encoded, err := json.Marshal(nodes)
	require.NoError(b.t, err)
	mustExec(b.t, b.db, `INSERT INTO automations (id, workspace_id, name, status, list_id, trigger_config, root_node_id, nodes, stats)
		VALUES ('auto', $1, 'Welcome', 'live', 'news', '{"event_kind": "contact.created", "frequency": "once"}', $2, $3::jsonb, '{}')`, b.id, nodes[0].ID, string(encoded))
}

// enrol puts a contact on a step, due now.
func (b *sendingBench) enrol(contact *domain.Contact, node string) {
	b.t.Helper()
	mustExec(b.t, b.db, `INSERT INTO contact_automations (id, automation_id, contact_id, current_node_id, status, entered_at, scheduled_at, context)
		VALUES ('journey', 'auto', $1, $2, 'active', clock_timestamp() - INTERVAL '1 minute', clock_timestamp() - INTERVAL '1 second', '{}')`, contact.ID, node)
}

func (b *sendingBench) subscribe(contact *domain.Contact, status domain.ContactListStatus) {
	b.t.Helper()
	mustExec(b.t, b.db, `INSERT INTO contact_lists (contact_id, list_id, status) VALUES ($1, 'news', $2)
		ON CONFLICT (contact_id, list_id) DO UPDATE SET status = EXCLUDED.status`, contact.ID, status)
}

// journeyDue ends the wait of the journey, as time would.
func (b *sendingBench) journeyDue() {
	b.t.Helper()
	mustExec(b.t, b.db, `UPDATE contact_automations SET scheduled_at = clock_timestamp() - INTERVAL '1 second' WHERE id = 'journey'`)
}

// journey is where the journey stands: node/status.
func (b *sendingBench) journey() string {
	b.t.Helper()
	return queryString(b.t, b.db, `SELECT COALESCE(current_node_id, '') || '/' || status FROM contact_automations WHERE id = 'journey'`)
}

// executions are the steps the journey ran, in their order.
func (b *sendingBench) executions() []string {
	b.t.Helper()
	return queryStrings(b.t, b.db, `SELECT node_id || ':' || action FROM automation_node_executions ORDER BY entered_at, id`)
}

// journeyEmail is the only email of the journey.
func (b *sendingBench) journeyEmail() string {
	b.t.Helper()
	ids := queryStrings(b.t, b.db, `SELECT id FROM message_history`)
	require.Len(b.t, ids, 1)
	return ids[0]
}

// newExecutor returns the journeys of one server. A nil sender is the previous engine.
func (b *sendingBench) newExecutor(sender domain.DirectSender) *service.AutomationExecutor {
	executor := service.NewAutomationExecutor(
		repository.NewAutomationRepository(b.workspaces, service.NewAutomationTriggerGenerator(service.NewQueryBuilder()), repository.WithJourneysHeldDuringUpgrades()),
		repository.NewContactRepository(b.workspaces), b.workspaces, repository.NewContactListRepository(b.workspaces), repository.NewListRepository(b.workspaces),
		b.templates, repository.NewEmailQueueRepository(b.workspaces), repository.NewContactTimelineRepository(b.workspaces), b.log, "https://api.acme.test",
		&http.Client{Timeout: raceTimeout}, repository.NewTemplateCompanyRepository(b.workspaces))
	if sender != nil {
		executor.SetDirectSender(sender)
	}
	return executor
}

// runJourneys starts the scheduler of a server until the test ends.
func (b *sendingBench) runJourneys(executor *service.AutomationExecutor) *service.AutomationScheduler {
	b.t.Helper()
	scheduler := service.NewAutomationScheduler(executor, b.log, 50*time.Millisecond, 50)
	scheduler.Start(context.Background())
	b.t.Cleanup(scheduler.Stop)
	return scheduler
}

func (b *sendingBench) reaches(position string) {
	b.t.Helper()
	b.eventually("the journey reaches "+position, func() bool { return b.journey() == position })
}

// tick runs the due journeys once.
func (b *sendingBench) tick(executor *service.AutomationExecutor) {
	b.t.Helper()
	_, err := executor.ProcessBatch(context.Background(), 50)
	require.NoError(b.t, err)
}

// senderFunc is a direct sender whose answers a test changes.
type senderFunc struct {
	domain.DirectSender
	send func(ctx context.Context, send domain.DirectSend) (domain.DirectSendResult, error)
}

func (s senderFunc) Send(ctx context.Context, send domain.DirectSend) (domain.DirectSendResult, error) {
	return s.send(ctx, send)
}

func TestEmailNodeAfterDelaySends(t *testing.T) {
	b := newSendingBench(t)
	b.addAutomation(domain.TemplateCategoryMarketing, delayStep("wait", "mail"), emailStep("mail", ""))
	b.enrol(b.addContact("ada@example.test", "Ada"), "wait")
	b.runJourneys(b.newExecutor(b.admission))
	b.reaches("mail/active")
	assert.Zero(t, b.requests())

	b.journeyDue()
	b.reaches("/completed")
	assert.Equal(t, 1, b.requests())
	b.requireConsistent()

	b.run(b.claim(domain.SendRoleMarketing, "mkt"))
	assert.Equal(t, "sent", b.status(b.journeyEmail()))
	require.Len(t, b.marketing.received(), 1)
	assert.Contains(t, b.marketing.received()[0].Data, "Ada")
	assert.Equal(t, []string{"wait:completed", "mail:completed"}, b.executions())
	b.eventually("the end is counted", func() bool {
		return queryString(t, b.db, `SELECT stats->>'completed' FROM automations`) == "1"
	})
	b.requireConsistent()
}

func TestTwoEmailNodesInOneRunSendBoth(t *testing.T) {
	b := newSendingBench(t)
	b.addAutomation(domain.TemplateCategoryMarketing, emailStep("first", "second"), emailStep("second", ""))
	b.enrol(b.addContact("ada@example.test", "Ada"), "first")
	b.tick(b.newExecutor(b.admission))
	assert.Equal(t, "/completed", b.journey(), "one run goes to the end")
	assert.Equal(t, []string{"first:completed", "second:completed"}, b.executions())
	b.run(b.claim(domain.SendRoleMarketing, "mkt"))
	b.run(b.claim(domain.SendRoleMarketing, "mkt"))
	assert.Len(t, b.marketing.received(), 2)
	b.requireConsistent()
}

// Each of these journeys is written several times by the guarded update, whose answer a mock
// cannot give.
//
// Requirements: SEND-090.
func TestJourneyStillEndsUnderTheGuard(t *testing.T) {
	end := func(b *sendingBench, want string) {
		b.t.Helper()
		b.reaches(want)
		assert.Zero(b.t, queryInt(b.t, b.db, `SELECT count(*) FROM contact_automations WHERE scheduled_at IS NOT NULL`))
	}

	t.Run("a delay as the last step", func(t *testing.T) {
		b := newSendingBench(t)
		b.addAutomation(domain.TemplateCategoryMarketing, delayStep("wait", ""))
		b.enrol(b.addContact("ada@example.test", "Ada"), "wait")
		b.runJourneys(b.newExecutor(b.admission))
		b.reaches("/active")
		b.journeyDue()
		end(b, "/completed")
	})

	t.Run("more steps than one run takes", func(t *testing.T) {
		b := newSendingBench(t)
		var nodes []*domain.AutomationNode
		names := []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k", "l", "m"}
		for i, name := range names {
			next := ""
			if i+1 < len(names) {
				next = names[i+1]
			}
			nodes = append(nodes, emailStep(name, next))
		}
		b.addAutomation(domain.TemplateCategoryMarketing, nodes...)
		b.enrol(b.addContact("ada@example.test", "Ada"), "a")
		b.runJourneys(b.newExecutor(b.admission))
		end(b, "/completed")
		assert.Equal(t, len(names), b.requests())
		b.requireConsistent()
	})

	t.Run("an end whose write failed once", func(t *testing.T) {
		b := newSendingBench(t)
		b.addAutomation(domain.TemplateCategoryMarketing, step("start", domain.NodeTypeTrigger, "", nil))
		b.enrol(b.addContact("ada@example.test", "Ada"), "start")
		b.failOnce(`contact_automations`, `NEW.status = 'completed'`)
		executor := b.newExecutor(b.admission)
		b.tick(executor)
		require.Equal(t, "/active", b.journey(), "the end was not written")
		b.journeyDue()
		b.tick(executor)
		end(b, "/completed")
	})

	t.Run("an exit whose write failed once", func(t *testing.T) {
		b := newSendingBench(t)
		b.addAutomation(domain.TemplateCategoryMarketing, emailStep("mail", ""))
		contact := b.addContact("ada@example.test", "Ada")
		b.subscribe(contact, domain.ContactListStatusUnsubscribed)
		b.enrol(contact, "mail")
		b.failOnce(`contact_automations`, `NEW.status = 'exited'`)
		executor := b.newExecutor(b.admission)
		b.tick(executor)
		require.Equal(t, "/active", b.journey(), "the exit was not written")
		b.journeyDue()
		b.tick(executor)
		end(b, "/exited")
		assert.Equal(t, "unsubscribed", queryString(t, b.db, `SELECT exit_reason FROM contact_automations`))
		assert.Zero(t, b.requests())
	})

	t.Run("a step that fails until its last retry", func(t *testing.T) {
		b := newSendingBench(t)
		b.addAutomation(domain.TemplateCategoryMarketing, emailStep("mail", ""))
		b.enrol(b.addContact("ada@example.test", "Ada"), "mail")
		b.change(func(w *domain.Workspace) { w.Settings.MarketingEmailProviderID = "" })
		executor := b.newExecutor(b.admission)
		for attempt := 1; attempt < 3; attempt++ {
			b.tick(executor)
			require.Equal(t, "mail/active", b.journey())
			b.journeyDue()
		}
		b.tick(executor)
		end(b, "mail/failed")
		assert.Equal(t, []string{"mail:failed", "mail:failed", "mail:failed"}, b.executions())
		b.requireConsistent()
	})

	t.Run("a stop between two runs", func(t *testing.T) {
		b := newSendingBench(t)
		b.addAutomation(domain.TemplateCategoryMarketing, emailStep("first", "second"), emailStep("second", ""))
		b.enrol(b.addContact("ada@example.test", "Ada"), "first")
		reached := newBarrier(t, "the first email")
		repository.SetSendingHooks(&repository.SendingHooks{BeforeAdmissionCommit: reached.hook})
		stopped := b.runJourneys(b.newExecutor(b.admission))
		reached.wait()
		stop := inBackground(t, "the stop", stopped.Stop)
		b.eventually("the scheduler is stopping", func() bool { return !stopped.IsRunning() })
		time.Sleep(50 * time.Millisecond) // the stop reaches the run under way
		reached.open()
		stop()
		require.Equal(t, "second/active", b.journey(), "the step under way is stored, and the next one waits")
		b.runJourneys(b.newExecutor(b.admission))
		end(b, "/completed")
		assert.Equal(t, 2, b.requests())
		b.requireConsistent()
	})
}

// failOnce makes the first write of a table that meets condition fail.
func (b *sendingBench) failOnce(table, condition string) {
	b.t.Helper()
	mustExec(b.t, b.db, `CREATE SEQUENCE fail_once`)
	mustExec(b.t, b.db, `CREATE FUNCTION fail_once() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN IF nextval('fail_once') = 1 THEN RAISE EXCEPTION 'failed once'; END IF; RETURN NEW; END $$`)
	mustExec(b.t, b.db, `CREATE TRIGGER fail_once BEFORE INSERT OR UPDATE ON `+table+` FOR EACH ROW WHEN (`+condition+`) EXECUTE FUNCTION fail_once()`)
	b.t.Cleanup(func() {
		assert.Equal(b.t, "t", queryString(b.t, b.db, `SELECT is_called::text::char(1) FROM fail_once`), "the write failed once")
	})
}

// Requirements: SEND-083, SEND-090.
func TestEmailNodeInterruptedDuringSaveSendsOnce(t *testing.T) {
	t.Run("before the commit", func(t *testing.T) {
		b := newSendingBench(t)
		b.addAutomation(domain.TemplateCategoryMarketing, emailStep("mail", ""))
		b.enrol(b.addContact("ada@example.test", "Ada"), "mail")
		// The last write of the transaction.
		b.failOnce(`automation_node_executions`, `NEW.action = 'completed'`)
		executor := b.newExecutor(b.admission)
		b.tick(executor)
		assert.Equal(t, "mail/active", b.journey(), "the step has not happened")
		assert.Zero(t, b.requests())
		assert.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM message_history`))
		b.journeyDue()
		b.tick(executor)
		assert.Equal(t, "/completed", b.journey())
		assert.Equal(t, 1, b.requests())
		assert.Equal(t, []string{"mail:failed", "mail:completed"}, b.executions())
		b.requireConsistent()
	})

	t.Run("after the commit, the answer lost", func(t *testing.T) {
		b := newSendingBench(t)
		b.addAutomation(domain.TemplateCategoryMarketing, emailStep("mail", "wait"), delayStep("wait", ""))
		b.enrol(b.addContact("ada@example.test", "Ada"), "mail")
		var lost atomic.Bool
		executor := b.newExecutor(senderFunc{b.admission, func(ctx context.Context, send domain.DirectSend) (domain.DirectSendResult, error) {
			result, err := b.admission.Send(ctx, send)
			if err == nil && lost.CompareAndSwap(false, true) {
				return domain.DirectSendResult{}, errors.New("connection lost")
			}
			return result, err
		}})
		b.tick(executor)
		require.True(t, lost.Load())
		assert.Equal(t, "wait/active", b.journey(), "the email is stored, so the step has happened")
		assert.Equal(t, []string{"mail:completed"}, b.executions(), "no failure is written over it")
		assert.Zero(t, queryInt(t, b.db, `SELECT retry_count FROM contact_automations`))
		b.journeyDue()
		b.tick(executor)
		assert.Equal(t, 1, b.requests())
		assert.Equal(t, []string{"mail:completed", "wait:completed"}, b.executions())
		b.requireConsistent()
	})

	t.Run("the contact deleted meanwhile", func(t *testing.T) {
		b := newSendingBench(t)
		b.addAutomation(domain.TemplateCategoryMarketing, emailStep("mail", ""))
		contact := b.addContact("ada@example.test", "Ada")
		b.enrol(contact, "mail")
		building := newBarrier(t, "the trial build")
		executor := b.newExecutor(b.newAdmission(pausedBuilder{b.builder, building}, b.index, false))
		run := inBackground(t, "the run", func() { _, _ = executor.ProcessBatch(context.Background(), 50) })
		building.wait()
		mustExec(t, b.db, `DELETE FROM contacts WHERE id = $1`, contact.ID)
		building.open()
		run()
		assert.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM contacts`), "nothing brings the contact back")
		assert.Zero(t, b.requests())
		assert.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM message_history`))
	})
}

// The run of an email step no longer holds the journey when it writes: the email is undone with
// the move, and the run that holds the journey sends it.
//
// Requirements: SEND-089, SEND-090, SEND-091.
func TestEmailNodeDuringLostClaimWritesNothing(t *testing.T) {
	for name, tt := range map[string]struct{ lose, position string }{
		// The claim is short, and nobody took the journey over: its token is still the same.
		"the claim ended":             {`SELECT pg_sleep_until(scheduled_at) FROM contact_automations`, "mail/active"},
		"the step changed":            {`UPDATE contact_automations SET current_node_id = 'wait'`, "wait/active"},
		"another server took it over": {`UPDATE contact_automations SET scheduled_at = clock_timestamp() + INTERVAL '10 minutes'`, "mail/active"},
		"the journey was stopped":     {`UPDATE contact_automations SET status = 'exited'`, "mail/exited"},
	} {
		t.Run(name, func(t *testing.T) {
			b := newSendingBench(t)
			b.addAutomation(domain.TemplateCategoryMarketing, emailStep("mail", "wait"), delayStep("wait", ""))
			b.enrol(b.addContact("ada@example.test", "Ada"), "mail")
			if name == "the claim ended" {
				mustExec(t, b.db, `CREATE FUNCTION short_claim() RETURNS trigger LANGUAGE plpgsql AS $$
				BEGIN NEW.scheduled_at := clock_timestamp() + INTERVAL '2 seconds'; RETURN NEW; END $$`)
				mustExec(t, b.db, `CREATE TRIGGER short_claim BEFORE UPDATE ON contact_automations FOR EACH ROW
				WHEN (NEW.current_node_id = 'mail' AND NEW.scheduled_at > clock_timestamp()) EXECUTE FUNCTION short_claim()`)
			}
			building := newBarrier(t, "the trial build")
			executor := b.newExecutor(b.newAdmission(pausedBuilder{b.builder, building}, b.index, false))
			run := inBackground(t, "the run", func() { b.tick(executor) })
			building.wait()
			mustExec(t, b.db, tt.lose)
			held := queryString(t, b.db, `SELECT scheduled_at::text FROM contact_automations`)
			building.open()
			run()
			assert.Equal(t, tt.position, b.journey())
			assert.Equal(t, held, queryString(t, b.db, `SELECT scheduled_at::text FROM contact_automations`), "the journey keeps its date")
			assert.Zero(t, b.requests())
			assert.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM message_history`))

			mustExec(t, b.db, `DROP TRIGGER IF EXISTS short_claim ON contact_automations`)
			mustExec(t, b.db, `UPDATE contact_automations SET current_node_id = 'mail', status = 'active'`)
			b.journeyDue()
			b.tick(b.newExecutor(b.admission))
			assert.Equal(t, "/active", b.journey())
			assert.Equal(t, 1, b.requests())
			b.requireConsistent()
		})
	}
}

// slowWebhook is a webhook whose first call waits.
func slowWebhook(t *testing.T, reached *barrier) (url string, calls *atomic.Int32) {
	calls = &atomic.Int32{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		reached.hold()
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(server.Close)
	t.Cleanup(reached.open) // before Close, which waits for the calls under way
	return server.URL, calls
}

// Requirements: SEND-090, SEND-091, SEND-118.
func TestSlowRunDuringTakeoverKeepsTheJourneyPosition(t *testing.T) {
	for _, engine := range []string{"previous engine", "sending engine"} {
		t.Run(engine, func(t *testing.T) {
			setup := func(t *testing.T) (b *sendingBench, executor func() *service.AutomationExecutor, emails func() int, reached *barrier, calls *atomic.Int32) {
				b = newSendingBench(t)
				reached = newBarrier(t, "the webhook")
				url, calls := slowWebhook(t, reached)
				b.addAutomation(domain.TemplateCategoryMarketing,
					step("hook", domain.NodeTypeWebhook, "mail", map[string]interface{}{"url": url}), emailStep("mail", "wait"), delayStep("wait", ""))
				b.enrol(b.addContact("ada@example.test", "Ada"), "hook")
				if engine == "previous engine" {
					return b, func() *service.AutomationExecutor { return b.newExecutor(nil) },
						func() int { return queryInt(t, b.db, `SELECT count(*) FROM email_queue`) }, reached, calls
				}
				return b, func() *service.AutomationExecutor { return b.newExecutor(b.admission) }, b.requests, reached, calls
			}

			t.Run("another server took the journey over", func(t *testing.T) {
				b, executor, emails, reached, calls := setup(t)
				slow := inBackground(t, "the slow run", func() { b.tick(executor()) })
				reached.wait()
				b.journeyDue() // its claim ends
				b.tick(executor())
				require.Equal(t, "/active", b.journey(), "the other server went on to the delay")
				require.EqualValues(t, 2, calls.Load())
				position := queryString(t, b.db, `SELECT scheduled_at::text FROM contact_automations`)
				reached.open()
				slow()
				assert.Equal(t, "/active", b.journey())
				assert.Equal(t, position, queryString(t, b.db, `SELECT scheduled_at::text FROM contact_automations`), "the slow run moved nothing")
				assert.Equal(t, 1, emails())
			})

			t.Run("nobody took it over", func(t *testing.T) {
				b, executor, emails, reached, calls := setup(t)
				// The claims of the first step are short: this one ends during the call, and its
				// token stays the same.
				mustExec(t, b.db, `CREATE FUNCTION short_claim() RETURNS trigger LANGUAGE plpgsql AS $$
					BEGIN NEW.scheduled_at := clock_timestamp() + INTERVAL '50 milliseconds'; RETURN NEW; END $$`)
				mustExec(t, b.db, `CREATE TRIGGER short_claim BEFORE UPDATE ON contact_automations FOR EACH ROW
					WHEN (NEW.current_node_id = 'hook') EXECUTE FUNCTION short_claim()`)
				slow := inBackground(t, "the slow run", func() { b.tick(executor()) })
				reached.wait()
				b.eventually("the claim ends", func() bool {
					return queryInt(t, b.db, `SELECT count(*) FROM contact_automations WHERE scheduled_at < clock_timestamp()`) == 1
				})
				reached.open()
				slow()
				assert.Equal(t, "/active", b.journey())
				assert.EqualValues(t, 1, calls.Load(), "the webhook is called once")
				assert.Equal(t, 1, emails())
			})
		})
	}
}

// pendingReply adds an incoming reply still to be handled, to an email of no automation.
func (b *sendingBench) pendingReply(contact *domain.Contact) {
	b.t.Helper()
	mustExec(b.t, b.db, `INSERT INTO outbox (id, idempotency_key, kind, contact_id, payload) VALUES (gen_random_uuid(), 'reply', 'automation_exit_on_reply', $1, jsonb_build_object('at', clock_timestamp()))`, contact.ID)
}

// Requirements: SEND-089.
func TestReplyDuringEmailNodeSendsNothing(t *testing.T) {
	setup := func(t *testing.T) (*sendingBench, *domain.Contact) {
		b := newSendingBench(t)
		b.addAutomation(domain.TemplateCategoryMarketing, emailStep("mail", "wait"), delayStep("wait", ""))
		mustExec(t, b.db, `UPDATE automations SET exit_on_reply = true`)
		contact := b.addContact("ada@example.test", "Ada")
		b.enrol(contact, "mail")
		return b, contact
	}
	exitOnReply := func(b *sendingBench, contact *domain.Contact) {
		exited, err := repository.NewAutomationRepository(b.workspaces, nil).ExitContactJourneysOnReply(context.Background(), b.id, contact.ID, nil, "replied", time.Now().Add(time.Second))
		require.NoError(b.t, err)
		require.Equal(b.t, 1, exited)
	}

	t.Run("before the step is stored", func(t *testing.T) {
		b, contact := setup(t)
		building := newBarrier(t, "the trial build")
		executor := b.newExecutor(b.newAdmission(pausedBuilder{b.builder, building}, b.index, false))
		run := inBackground(t, "the run", func() { b.tick(executor) })
		building.wait()
		exitOnReply(b, contact)
		building.open()
		run()
		assert.Equal(t, "exited", queryString(t, b.db, `SELECT status FROM contact_automations`))
		assert.Zero(t, b.requests())
		assert.Zero(t, queryInt(t, b.db, `SELECT count(*) FROM message_history`))
		assert.Empty(t, b.executions())
	})

	t.Run("before the final check", func(t *testing.T) {
		b, contact := setup(t)
		b.tick(b.newExecutor(b.admission))
		claim := b.claim(domain.SendRoleMarketing, "mkt")
		checked := newBarrier(t, "the final check")
		sending.SetAttemptHooks(&sending.AttemptHooks{BeforeAuthorize: checked.hook})
		run := inBackground(t, "the attempt", func() { b.run(claim) })
		checked.wait()
		exitOnReply(b, contact)
		checked.open()
		run()
		assert.Equal(t, "skipped:automation_exited", b.status(b.journeyEmail()))
		assert.Empty(t, b.marketing.received())
		b.requireConsistent()
	})

	t.Run("still waiting to be handled", func(t *testing.T) {
		b, contact := setup(t)
		b.tick(b.newExecutor(b.admission))
		b.pendingReply(contact)
		b.run(b.claim(domain.SendRoleMarketing, "mkt"))
		assert.Equal(t, "skipped:automation_exited", b.status(b.journeyEmail()))
		assert.Empty(t, b.marketing.received())
		b.requireConsistent()
	})
}

// Requirements: SEND-092.
func TestCompletedJourneyStillSendsItsLastEmail(t *testing.T) {
	for name, tt := range map[string]struct {
		edit string
		want string
	}{
		"completed": {`UPDATE contact_automations SET status = 'completed'`, "sent"},
		"exited":    {`UPDATE contact_automations SET status = 'exited', exit_reason = 'unsubscribed'`, "skipped:automation_exited"},
		"failed":    {`UPDATE contact_automations SET status = 'failed'`, "skipped:automation_exited"},
		"gone":      {`DELETE FROM contact_automations`, "skipped:automation_exited"},
	} {
		t.Run(name, func(t *testing.T) {
			b := newSendingBench(t)
			b.addAutomation(domain.TemplateCategoryMarketing, emailStep("mail", ""))
			b.enrol(b.addContact("ada@example.test", "Ada"), "mail")
			mustExec(t, b.db, `UPDATE contact_automations SET retry_count = 2`)
			b.tick(b.newExecutor(b.admission))
			require.Equal(t, "/completed", b.journey())
			mustExec(t, b.db, tt.edit)
			b.run(b.claim(domain.SendRoleMarketing, "mkt"))
			assert.Equal(t, tt.want, b.status(b.journeyEmail()))
			b.requireConsistent()
		})
	}
}

// Requirements: SEND-033.
func TestAutomationWithServiceTemplateRespectsRefusals(t *testing.T) {
	for _, status := range []domain.ContactListStatus{
		domain.ContactListStatusUnsubscribed, domain.ContactListStatusComplained, domain.ContactListStatusBounced, domain.ContactListStatusActive,
	} {
		t.Run(string(status), func(t *testing.T) {
			b := newSendingBench(t)
			b.addAutomation(domain.TemplateCategoryTransactional, emailStep("mail", "wait"), delayStep("wait", ""))
			contact := b.addContact("ada@example.test", "Ada")
			b.enrol(contact, "mail")
			allowed := status != domain.ContactListStatusUnsubscribed // what else a list says blocks nobody

			// Refused before the step.
			b.subscribe(contact, status)
			b.tick(b.newExecutor(b.admission))
			if !allowed {
				assert.Equal(t, "exited:"+string(status), queryString(t, b.db, `SELECT status || ':' || exit_reason FROM contact_automations`))
				assert.Zero(t, b.requests())

				// Refused once the email waits.
				b.subscribe(contact, domain.ContactListStatusActive)
				mustExec(t, b.db, `DELETE FROM contact_automations`)
				b.enrol(contact, "mail")
				b.tick(b.newExecutor(b.admission))
				b.subscribe(contact, status)
			}
			require.Equal(t, 1, b.requests())
			b.run(b.claim(domain.SendRoleMarketing, "mkt"))
			if allowed {
				assert.Equal(t, "sent", b.status(b.journeyEmail()))
				assert.Contains(t, b.marketing.received()[0].Data, "List-Unsubscribe:")
			} else {
				assert.Contains(t, b.status(b.journeyEmail()), "skipped:")
				assert.Empty(t, b.marketing.received())
			}
			b.requireConsistent()
		})
	}
}

func TestUpgradeMarkDuringEmailNodeWritesNothing(t *testing.T) {
	b := newSendingBench(t)
	b.addAutomation(domain.TemplateCategoryMarketing, emailStep("mail", ""))
	b.enrol(b.addContact("ada@example.test", "Ada"), "mail")
	building := newBarrier(t, "the trial build")
	executor := b.newExecutor(b.newAdmission(pausedBuilder{b.builder, building}, b.index, false))
	run := inBackground(t, "the run", func() { b.tick(executor) })
	building.wait()
	before := queryString(t, b.db, `SELECT contact_automations::text FROM contact_automations`)
	mustExec(t, b.db, `UPDATE engine_state SET migration_status = 'draining', marked_at = clock_timestamp()`)
	building.open()
	run()
	assert.Equal(t, before, queryString(t, b.db, `SELECT contact_automations::text FROM contact_automations`))
	assert.Empty(t, b.executions())
	assert.Zero(t, b.requests())

	mustExec(t, b.db, `UPDATE engine_state SET migration_status = 'ready'`)
	b.journeyDue()
	b.tick(executor)
	assert.Equal(t, "/completed", b.journey())
	assert.Equal(t, 1, b.requests())
	b.requireConsistent()
}

// Requirements: SEND-107.
func TestJourneysDuringUpgradeStayWhereTheyAre(t *testing.T) {
	states := func(b *sendingBench) []string {
		return queryStrings(b.t, b.db, `SELECT id || ' ' || COALESCE(current_node_id, '') || '/' || status || ' ' || (scheduled_at <= clock_timestamp())::text FROM contact_automations ORDER BY id`)
	}

	t.Run("marked before the run", func(t *testing.T) {
		b := newSendingBench(t)
		b.addAutomation(domain.TemplateCategoryMarketing, step("start", domain.NodeTypeTrigger, "wait", nil), delayStep("wait", ""))
		b.enrol(b.addContact("ada@example.test", "Ada"), "start")
		executor := b.newExecutor(b.admission)
		for _, status := range []domain.EngineMigrationStatus{domain.EngineMigrationStatusDraining, domain.EngineMigrationStatusMigrating} {
			mustExec(t, b.db, `UPDATE engine_state SET migration_status = $1`, status)
			b.tick(executor)
			assert.Equal(t, []string{"journey start/active true"}, states(b), status)
		}
		mustExec(t, b.db, `UPDATE engine_state SET migration_status = 'ready', active_version = 2`)
		b.tick(executor)
		assert.Equal(t, []string{"journey start/active true"}, states(b), "another version")
		assert.Empty(t, b.executions())

		mustExec(t, b.db, `UPDATE engine_state SET active_version = 1`)
		b.tick(executor)
		assert.Equal(t, "/active", b.journey())
		assert.Equal(t, []string{"start:completed", "wait:completed"}, b.executions())
	})

	t.Run("marked between two journeys of a run", func(t *testing.T) {
		b := newSendingBench(t)
		b.addAutomation(domain.TemplateCategoryMarketing, emailStep("mail", ""))
		b.enrol(b.addContact("ada@example.test", "Ada"), "mail")
		mustExec(t, b.db, `INSERT INTO contact_automations (id, automation_id, contact_id, current_node_id, status, entered_at, scheduled_at, context)
			VALUES ('later', 'auto', $1, 'mail', 'active', clock_timestamp(), clock_timestamp(), '{}')`, b.addContact("bob@example.test", "Bob").ID)
		marked := 0
		executor := b.newExecutor(senderFunc{b.admission, func(ctx context.Context, send domain.DirectSend) (domain.DirectSendResult, error) {
			result, err := b.admission.Send(ctx, send)
			mustExec(t, b.db, `UPDATE engine_state SET migration_status = 'draining'`)
			marked++
			return result, err
		}})
		b.tick(executor)
		require.Equal(t, 1, marked, "the second journey did not reach its step")
		assert.Equal(t, 1, b.requests())
		assert.Equal(t, "mail/active", queryString(t, b.db, `SELECT current_node_id || '/' || status FROM contact_automations WHERE id = 'later'`))
		assert.Zero(t, queryInt(t, b.db, `SELECT retry_count FROM contact_automations WHERE id = 'later'`))
		assert.Equal(t, []string{"mail:completed"}, b.executions())
	})
}
