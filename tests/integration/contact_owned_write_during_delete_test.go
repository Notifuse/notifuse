//go:build integration
// +build integration

package integration

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/app"
	"github.com/Notifuse/notifuse/internal/database/schema"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/repository"
	"github.com/Notifuse/notifuse/tests/testutil"
)

// receiveWithin reads what an actor sends when it finishes, and fails the test when it does
// not finish in time: a lock-order deadlock fails with a message instead of hanging the run.
func receiveWithin[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(30 * time.Second):
		t.Fatalf("%s did not finish within 30s", what)
	}
	var zero T
	return zero
}

// waitingBehindDeletion counts the sessions that wait on a lock, inside a statement holding the
// text, behind the session that is deleting a contact row: the proof that a writer waits for
// the deletion of that contact, and not for something else.
func (f *deletionFixture) waitingBehindDeletion(ctx context.Context, statement string) int {
	var n int
	err := f.db.QueryRowContext(ctx, `SELECT count(*) FROM pg_stat_activity w
		WHERE w.datname = current_database() AND w.wait_event_type = 'Lock' AND w.pid <> pg_backend_pid()
		  AND w.query LIKE '%' || $1 || '%'
		  AND EXISTS (SELECT 1 FROM pg_stat_activity d
		              WHERE d.pid = ANY(pg_blocking_pids(w.pid)) AND d.query LIKE 'DELETE FROM contacts WHERE id%')`,
		statement).Scan(&n)
	if err != nil {
		return -1
	}
	return n
}

// advisoryWaiters counts the sessions waiting for an advisory lock the test holds.
func (f *deletionFixture) advisoryWaiters(ctx context.Context, key int64) int {
	var n int
	err := f.db.QueryRowContext(ctx, `SELECT count(*) FROM pg_locks
		WHERE locktype = 'advisory' AND NOT granted AND classid = 0 AND objid = $1 AND objsubid = 1
		AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`, key).Scan(&n)
	if err != nil {
		return -1
	}
	return n
}

// contactOwnedWriter is a writer of a table that names a contact by its id. No foreign key
// ties those tables to contacts: each writer locks the contact row FOR KEY SHARE while it
// writes, and that lock is what keeps a row from surviving the contact's erasure.
type contactOwnedWriter struct {
	name string
	// prepare sets, before the deletion starts, what the writer works from.
	prepare func(t *testing.T, ctx context.Context, id, email string)
	// write runs the writer. It is called once the deletion holds the contact row, on a
	// goroutine of its own.
	write func(ctx context.Context, id, email string) error
	// waitsIn is a text of the statement the writer waits in.
	waitsIn        string
	whileFinishing func(t *testing.T, ctx context.Context)
	afterErasure   func(t *testing.T)
	// written checks, after both actors finished, what the writer left. Nil: nothing at all.
	written func(t *testing.T, id, email string)
}

// These writers wait for the contact's row while erasure holds it. Afterward no
// row refers to the erased contact. The retained provider and message rows are checked
// separately. Address redaction and list cleanup have started by the time the DELETE
// statement on contacts reaches the gate.
func TestContactOwnedWritesLeaveNoErasedContactReferences(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	suite := testutil.NewIntegrationTestSuite(t, func(cfg *config.Config) testutil.AppInterface { return app.NewApp(cfg) })
	defer func() { suite.Cleanup() }()
	f := newDeletionFixture(t, suite)

	application := suite.ServerManager.GetApp()
	workspaces := application.GetWorkspaceRepository()
	customEvents := application.GetCustomEventRepository()
	timeline := repository.NewContactTimelineRepository(workspaces)
	engagement := repository.NewContactEngagementRepository(workspaces)
	inbound := repository.NewInboundWebhookEventRepository(workspaces)
	messages := application.GetMessageHistoryRepository()
	webAnalytics := application.GetWebAnalyticsRepository()
	retention := repository.NewDataRetentionRepository(workspaces)
	tasks := application.GetTaskRepository()

	now := time.Now().UTC().Truncate(time.Second)
	sessionDate := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	for _, table := range schema.WebAnalyticsTableNames {
		f.exec(t, schema.WebAnalyticsPartitionDDL(table, now))
	}

	event := func(id, email string) *domain.CustomEvent {
		return &domain.CustomEvent{
			EventName: "orders/paid", ExternalID: "order-" + uuid.New().String()[:8], ContactID: id, Email: email,
			Properties: map[string]interface{}{"total": 10}, OccurredAt: now, Source: "api",
		}
	}
	entry := func(id, email string) *domain.ContactTimelineEntry {
		return &domain.ContactTimelineEntry{
			ContactID: id, Email: email, Operation: "insert", EntityType: domain.TimelineEntityCustomEvent,
			Kind: "custom_event.orders/paid", Changes: map[string]interface{}{}, CreatedAt: now,
		}
	}
	// Page and summary ownership can differ between flushes. Seed the row for
	// each projection independently so a lock taken by the other cannot satisfy the wait.
	visits := map[string][]*domain.WebSession{}
	visit := func(page bool) func(*testing.T, context.Context, string, string) {
		return func(t *testing.T, _ context.Context, id, email string) {
			sessionID := uuid.New().String()
			var sessionEmail, sessionContactID interface{}
			if !page {
				sessionEmail, sessionContactID = email, id
			}
			f.exec(t, `INSERT INTO web_sessions (session_date, id, created_at, updated_at, contact_email, contact_id, pageview_count, duration_ms)
				VALUES ($1, $2, $3, $3, $4, $5::uuid, 1, 1000)`, sessionDate, sessionID, now.Add(-10*time.Minute), sessionEmail, sessionContactID)
			if page {
				f.exec(t, `INSERT INTO web_pages (session_date, session_id, tab_id, page_number, path, entered_at, exited_at, duration_ms, contact_email, contact_id)
					VALUES ($1, $2, 1, 1, '/pricing', $3, $3, 1000, $4, $5::uuid)`, sessionDate, sessionID, now.Add(-9*time.Minute), email, id)
			}
			visits[id] = []*domain.WebSession{{SessionDate: sessionDate, ID: sessionID}}
		}
	}
	project := func(ctx context.Context, id, _ string) error {
		return webAnalytics.ProjectContactNavigation(ctx, f.workspaceID, visits[id])
	}

	message := func(ctx context.Context, id, email string, named bool) (string, error) {
		messageID := uuid.New().String()
		contactID := sql.NullString{String: id, Valid: named}
		_, err := f.db.ExecContext(ctx, `INSERT INTO message_history (id, contact_email, contact_id, list_id, template_id, template_version, channel, message_data, sent_at, created_at, updated_at)
			VALUES ($1, $2, $3::uuid, $4, 'tpl-1', 1, 'email', jsonb_build_object('data', jsonb_build_object('email', $2::varchar)), NOW(), NOW(), NOW())`,
			messageID, email, contactID, f.listID)
		return messageID, err
	}
	otherID, otherEmail := f.newContact(t, "unrelated")
	f.exec(t, `INSERT INTO contact_lists (contact_id, list_id, status) VALUES ($1::uuid, $2, 'active')`, otherID, f.listID)
	otherMessage, err := message(f.ctx, otherID, otherEmail, true)
	require.NoError(t, err)
	statusAt := now.Add(-time.Minute)
	var statusMessage string
	providerStatus := func(event domain.MessageEvent) func(context.Context, string, string) error {
		return func(ctx context.Context, id, email string) error {
			// This message arrives after the first redaction pass, with no contact id.
			messageID, err := message(ctx, id, email, false)
			if err != nil {
				return err
			}
			statusMessage = messageID
			return messages.SetStatusesIfNotSet(ctx, f.workspaceID, []domain.MessageEventUpdate{{ID: messageID, Event: event, Timestamp: statusAt}})
		}
	}
	checkStatus := func(column string) func(*testing.T, string, string) {
		return func(t *testing.T, id, email string) {
			t.Helper()
			var recorded sql.NullTime
			var contactID sql.NullString
			var recipient, data string
			require.NoError(t, f.db.QueryRowContext(f.ctx, `SELECT `+column+`, contact_id::text, contact_email, message_data::text
				FROM message_history WHERE id = $1`, statusMessage).Scan(&recorded, &contactID, &recipient, &data))
			require.True(t, recorded.Valid)
			assert.True(t, statusAt.Equal(recorded.Time))
			assert.False(t, contactID.Valid)
			assert.Equal(t, "DELETED_EMAIL", recipient)
			assert.JSONEq(t, `{}`, data)
			assert.Equal(t, 1, f.count(t, `SELECT count(*) FROM contact_lists
				WHERE list_id = $1 AND contact_id = $2::uuid AND status = 'active' AND deleted_at IS NULL`, f.listID, otherID))
			assert.Equal(t, 1, f.count(t, `SELECT count(*) FROM message_history
				WHERE id = $1 AND contact_id = $2::uuid AND contact_email = $3 AND complained_at IS NULL AND bounced_at IS NULL`,
				otherMessage, otherID, otherEmail))
			f.assertErased(t, id, email)
		}
	}

	newInboundEvent := func(email string) *domain.InboundWebhookEvent {
		return &domain.InboundWebhookEvent{
			ID: uuid.New().String(), Type: domain.EmailEventBounce, Source: domain.WebhookSourceSES, IntegrationID: "int-1",
			RecipientEmail: email, Timestamp: now, RawPayload: fmt.Sprintf(`{"recipient":%q}`, email),
			BounceType: "Permanent", BounceDiagnostic: "550 " + email,
		}
	}
	otherEvent := newInboundEvent(otherEmail)
	otherEvent.ContactID = &otherID
	require.NoError(t, inbound.StoreEvents(f.ctx, f.workspaceID, []*domain.InboundWebhookEvent{otherEvent}))
	var earlierEvent, racingEvent *domain.InboundWebhookEvent
	var eventGate *rowGate
	prepareEvent := func(beforeSecondPass bool) func(*testing.T, context.Context, string, string) {
		return func(t *testing.T, ctx context.Context, id, email string) {
			earlierEvent = newInboundEvent(email)
			earlierEvent.ContactID = &id
			require.NoError(t, inbound.StoreEvents(ctx, f.workspaceID, []*domain.InboundWebhookEvent{earlierEvent}))
			racingEvent = newInboundEvent(email)
			if beforeSecondPass {
				// Stop the deletion after it commits the contact row and before the
				// second address redaction pass starts.
				f.exec(t, `INSERT INTO contact_engagement (contact_id, last_engaged_at) VALUES ($1::uuid, NOW())
					ON CONFLICT (contact_id) DO NOTHING`, id)
				eventGate = holdRows(t, ctx, f.db, "contact_engagement", "DELETE", uuidIs("OLD.contact_id", id))
			} else {
				// Let the event resolve its contact, then hold its INSERT until
				// the deletion has answered. No redaction pass can see it yet.
				eventGate = holdRows(t, ctx, f.db, "inbound_webhook_events", "INSERT", uuidIs("NEW.id", racingEvent.ID))
			}
		}
	}
	storeEvent := func(named bool) func(context.Context, string, string) error {
		return func(ctx context.Context, id, _ string) error {
			if named {
				racingEvent.ContactID = &id
			}
			return inbound.StoreEvents(ctx, f.workspaceID, []*domain.InboundWebhookEvent{racingEvent})
		}
	}
	type eventFields struct {
		contactID, diagnostic                                 sql.NullString
		email, payload, kind, source, integration, bounceType string
	}
	readEvent := func(t *testing.T, event *domain.InboundWebhookEvent) eventFields {
		t.Helper()
		var fields eventFields
		require.NoError(t, f.db.QueryRowContext(f.ctx, `SELECT contact_id::text, bounce_diagnostic, recipient_email, raw_payload,
			type, source, integration_id, bounce_type FROM inbound_webhook_events WHERE id = $1`, event.ID).
			Scan(&fields.contactID, &fields.diagnostic, &fields.email, &fields.payload, &fields.kind, &fields.source, &fields.integration, &fields.bounceType))
		assert.Equal(t, string(event.Type), fields.kind)
		assert.Equal(t, string(event.Source), fields.source)
		assert.Equal(t, event.IntegrationID, fields.integration)
		assert.Equal(t, event.BounceType, fields.bounceType)
		return fields
	}
	redacted := func(t *testing.T, fields eventFields) {
		t.Helper()
		assert.False(t, fields.contactID.Valid)
		assert.False(t, fields.diagnostic.Valid)
		assert.Equal(t, "DELETED_EMAIL", fields.email)
		assert.JSONEq(t, `{}`, fields.payload)
	}
	eventWithoutContact := func(expectRedacted bool) func(*testing.T, string, string) {
		return func(t *testing.T, id, email string) {
			t.Helper()
			redacted(t, readEvent(t, earlierEvent))
			fields := readEvent(t, racingEvent)
			if expectRedacted {
				redacted(t, fields)
			} else {
				assert.False(t, fields.contactID.Valid)
				assert.Equal(t, email, fields.email)
				assert.JSONEq(t, racingEvent.RawPayload, fields.payload)
				assert.Equal(t, sql.NullString{String: racingEvent.BounceDiagnostic, Valid: true}, fields.diagnostic)
			}
			unrelated := readEvent(t, otherEvent)
			assert.Equal(t, sql.NullString{String: otherID, Valid: true}, unrelated.contactID)
			assert.Equal(t, otherEmail, unrelated.email)
			assert.JSONEq(t, otherEvent.RawPayload, unrelated.payload)
			assert.Equal(t, sql.NullString{String: otherEvent.BounceDiagnostic, Valid: true}, unrelated.diagnostic)
			assert.Empty(t, f.rowsNaming(t, id))
			assert.Zero(t, f.count(t, `SELECT count(*) FROM contact_timeline WHERE entity_id = $1`, racingEvent.ID))
			assert.Zero(t, f.count(t, `SELECT count(*) FROM data_retention_erasure_queue WHERE contact_id = $1::uuid`, id))
		}
	}

	// The segment queue puts a contact back when its evaluation failed. The evaluation is
	// stopped by the test, through a segment whose query waits for a lock the test holds and
	// then fails, before the deletion starts.
	const segmentGateKey = int64(46479001)
	f.exec(t, fmt.Sprintf(`CREATE FUNCTION test_segment_evaluation_gate() RETURNS boolean AS $$
		BEGIN
			PERFORM pg_advisory_xact_lock_shared(%d);
			RAISE EXCEPTION 'the test failed this evaluation';
		END $$ LANGUAGE plpgsql`, segmentGateKey))
	var segmentGate *sql.Tx
	var queueTaskID string

	writers := []contactOwnedWriter{
		{
			name: "a custom event upserted by the contact's id",
			write: func(ctx context.Context, id, _ string) error {
				return customEvents.Upsert(ctx, f.workspaceID, event(id, ""))
			},
			waitsIn: "INSERT INTO custom_events",
		},
		{
			name: "a custom event import by the contact's email",
			write: func(ctx context.Context, _, email string) error {
				return customEvents.BatchUpsert(ctx, f.workspaceID, []*domain.CustomEvent{event("", email)})
			},
			waitsIn: "INSERT INTO custom_events",
		},
		{
			name: "a custom event bridged from web analytics, by the contact's id",
			write: func(ctx context.Context, id, _ string) error {
				return customEvents.BatchInsertNew(ctx, f.workspaceID, []*domain.CustomEvent{event(id, "")})
			},
			waitsIn: "INSERT INTO custom_events",
		},
		{
			name: "a timeline entry by the contact's id",
			write: func(ctx context.Context, id, _ string) error {
				return timeline.Create(ctx, f.workspaceID, entry(id, ""))
			},
			waitsIn: "INSERT INTO contact_timeline",
		},
		{
			name: "a timeline entry by the contact's email",
			write: func(ctx context.Context, _, email string) error {
				return timeline.Create(ctx, f.workspaceID, entry("", email))
			},
			waitsIn: "INSERT INTO contact_timeline",
		},
		{
			name:    "an engagement by the contact's id",
			write:   func(ctx context.Context, id, _ string) error { return engagement.Touch(ctx, f.workspaceID, id, now) },
			waitsIn: "INSERT INTO contact_engagement",
		},
		{
			name: "an engagement by the contact's email",
			write: func(ctx context.Context, _, email string) error {
				return engagement.Touch(ctx, f.workspaceID, email, now)
			},
			waitsIn: "INSERT INTO contact_engagement",
		},
		{
			name: "an engagement from a click on a message sent to the contact",
			write: func(ctx context.Context, id, email string) error {
				messageID, err := message(ctx, id, email, true)
				if err != nil {
					return err
				}
				return engagement.TouchForMessage(ctx, f.workspaceID, messageID, now)
			},
			waitsIn: "INSERT INTO contact_engagement",
		},
		{
			name:    "an engagement from the contact's web visit",
			prepare: visit(false),
			write: func(ctx context.Context, id, _ string) error {
				return engagement.TouchForWebSessions(ctx, f.workspaceID, visits[id])
			},
			waitsIn: "INSERT INTO contact_engagement",
		},
		{
			name:    "the web page projection",
			prepare: visit(true),
			write:   project,
			waitsIn: "md5('web_page:'",
		},
		{
			name:    "the web session projection without pages",
			prepare: visit(false),
			write:   project,
			waitsIn: "md5('web_session:'",
		},
		{
			name: "the web projection requeues a contact whose summary was unchanged",
			prepare: func(t *testing.T, ctx context.Context, id, email string) {
				visit(false)(t, ctx, otherID, otherEmail)
				f.exec(t, `DELETE FROM contact_segment_queue WHERE contact_id = $1::uuid`, otherID)
				// This prior summary has no source row left in web_sessions. The
				// projection updates the other session, then finds this owner only
				// when it reads the existing summaries for the requeue.
				prior := uuid.New().String()
				f.exec(t, `INSERT INTO contact_timeline (id, contact_id, operation, entity_type, kind, entity_id, changes, created_at)
					VALUES ($1::uuid, $2::uuid, 'insert', 'web_session', 'web.session', $1::uuid::text, '{}'::jsonb, $3)`,
					prior, id, now)
				visits[id] = append(visits[otherID], &domain.WebSession{SessionDate: sessionDate, ID: prior})
			},
			write:   project,
			waitsIn: "SELECT c.id, CURRENT_TIMESTAMP FROM contacts c WHERE c.id = ANY($1::uuid[])",
			written: func(t *testing.T, id, email string) {
				f.assertErased(t, id, email)
				assert.Equal(t, 1, f.count(t, `SELECT count(*) FROM contact_segment_queue WHERE contact_id = $1::uuid`, otherID))
			},
		},
		{
			name: "the retention purge folds an expired custom event into engagement",
			prepare: func(t *testing.T, ctx context.Context, id, email string) {
				expired := event(id, email)
				expired.OccurredAt = now.Add(-2 * time.Hour)
				require.NoError(t, customEvents.Upsert(ctx, f.workspaceID, expired))
			},
			write: func(ctx context.Context, _, _ string) error {
				n, err := retention.PurgeCategory(ctx, f.workspaceID, domain.RetentionCustomEvents, now.Add(-time.Hour), 10, []string{"orders/paid"})
				if err == nil && n != 1 {
					return fmt.Errorf("retention purged %d events, want 1", n)
				}
				return err
			},
			waitsIn: "SELECT d.contact_id, MAX",
		},
		{
			name: "the scheduled segment task requeues after a failed evaluation",
			prepare: func(t *testing.T, ctx context.Context, id, _ string) {
				f.exec(t, `DELETE FROM contact_segment_queue WHERE contact_id NOT IN ($1::uuid, $2::uuid)`, id, otherID)
				f.exec(t, `INSERT INTO contact_segment_queue (contact_id, queued_at) VALUES ($1::uuid, NOW() - INTERVAL '2 minutes'),
					($2::uuid, NOW() - INTERVAL '1 minute') ON CONFLICT (contact_id) DO UPDATE SET queued_at = EXCLUDED.queued_at`, id, otherID)
				_, err := tasks.RestorePermanentTasks(ctx, f.workspaceID)
				require.NoError(t, err)
				systemDB := suite.DBManager.GetDB()
				task := onlyPermanentTask(t, systemDB, f.workspaceID, domain.TaskTypeProcessContactSegmentQueue)
				queueTaskID = task.ID
				_, err = systemDB.ExecContext(ctx, `UPDATE tasks
					SET next_run_after = CASE WHEN id = $1::uuid THEN NOW() - INTERVAL '1 minute' ELSE NOW() + INTERVAL '1 hour' END,
					    max_runtime = CASE WHEN id = $1::uuid THEN 12 ELSE max_runtime END`, task.ID)
				require.NoError(t, err)

				gate, err := f.db.BeginTx(ctx, nil)
				require.NoError(t, err)
				t.Cleanup(func() { _ = gate.Rollback() })
				_, err = gate.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, segmentGateKey)
				require.NoError(t, err)
				segmentGate = gate
				f.exec(t, `UPDATE segments SET generated_sql = 'SELECT id FROM contacts WHERE test_segment_evaluation_gate()', generated_args = '[]'::jsonb
					WHERE id = 'seg-erasure'`)
				t.Cleanup(func() {
					cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					defer cancel()
					_, err := f.db.ExecContext(cleanup, `UPDATE segments SET generated_sql = 'SELECT 1' WHERE id = 'seg-erasure'`)
					assert.NoError(t, err)
					segmentGate = nil
				})
				require.NoError(t, f.runSegmentCron(ctx))
				require.Eventually(t, func() bool { return f.advisoryWaiters(ctx, segmentGateKey) == 1 },
					5*time.Second, 20*time.Millisecond, "the evaluation should stop at the test's gate")
				require.Zero(t, f.count(t, `SELECT count(*) FROM contact_segment_queue WHERE contact_id IN ($1::uuid, $2::uuid)`, id, otherID),
					"the task claimed both contacts")
				running, err := tasks.Get(ctx, f.workspaceID, task.ID)
				require.NoError(t, err)
				require.Equal(t, domain.TaskStatusRunning, running.Status)
			},
			write: func(ctx context.Context, _, _ string) error {
				tick := time.NewTicker(20 * time.Millisecond)
				defer tick.Stop()
				for {
					task, err := tasks.Get(ctx, f.workspaceID, queueTaskID)
					if err != nil {
						return err
					}
					switch task.Status {
					case domain.TaskStatusPending:
						return nil
					case domain.TaskStatusRunning:
					default:
						return fmt.Errorf("segment task stopped with status %s", task.Status)
					}
					select {
					case <-ctx.Done():
						return ctx.Err()
					case <-tick.C:
					}
				}
			},
			waitsIn: "INSERT INTO contact_segment_queue",
			written: func(t *testing.T, id, email string) {
				task, err := tasks.Get(f.ctx, f.workspaceID, queueTaskID)
				require.NoError(t, err)
				assert.Equal(t, domain.TaskStatusPending, task.Status)
				assert.Zero(t, task.RetryCount)
				assert.Equal(t, 1, f.count(t, `SELECT count(*) FROM contact_segment_queue WHERE contact_id = $1::uuid`, otherID),
					"the surviving contact from the same failed batch is queued again")
				f.assertErased(t, id, email)
			},
		},
		{
			name:    "a named provider event lands before the final redaction pass",
			prepare: prepareEvent(true),
			write:   storeEvent(true),
			waitsIn: "INSERT INTO inbound_webhook_events",
			whileFinishing: func(t *testing.T, ctx context.Context) {
				eventGate.waitHeld("the final redaction pass has not started")
				require.Eventually(t, func() bool {
					var present bool
					err := f.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM inbound_webhook_events WHERE id = $1)`,
						racingEvent.ID).Scan(&present)
					return err == nil && present
				}, 5*time.Second, 20*time.Millisecond, "the event commits before final redaction")
				eventGate.release()
			},
			written: eventWithoutContact(true),
		},
		{
			name:    "an address-only provider event lands after erasure",
			prepare: prepareEvent(false),
			write:   storeEvent(false),
			waitsIn: "INSERT INTO inbound_webhook_events",
			afterErasure: func(t *testing.T) {
				eventGate.waitHeld("the writer reached INSERT without committing during either redaction pass")
				eventGate.release()
			},
			written: eventWithoutContact(false),
		},
		{
			name:    "a complaint on a message to the contact's address",
			write:   providerStatus(domain.MessageEventComplained),
			waitsIn: "UPDATE message_history",
			written: checkStatus("complained_at"),
		},
		{
			name:    "a hard bounce on a message to the contact's address",
			write:   providerStatus(domain.MessageEventBounced),
			waitsIn: "UPDATE message_history",
			written: checkStatus("bounced_at"),
		},
	}

	for _, w := range writers {
		t.Run(w.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
			defer cancel()
			id, email := f.newContact(t, "leaving")
			if w.prepare != nil {
				w.prepare(t, ctx, id, email)
			}

			row := holdRows(t, ctx, f.db, "contacts", "DELETE", uuidIs("OLD.id", id))
			deleted := make(chan error, 1)
			go func() {
				deleted <- f.postRaceRequest(ctx, "/api/contacts.delete", map[string]string{
					"workspace_id": f.workspaceID, "contact_id": id,
				})
			}()
			row.waitHeld("the deletion should stop while it deletes the contact row")
			if segmentGate != nil {
				require.NoError(t, segmentGate.Rollback())
				segmentGate = nil
			}

			written := make(chan error, 1)
			go func() { written <- w.write(ctx, id, email) }()
			require.Eventually(t, func() bool { return f.waitingBehindDeletion(ctx, w.waitsIn) == 1 },
				5*time.Second, 20*time.Millisecond, "the writer should wait for the deletion of the contact")
			select {
			case err := <-written:
				t.Fatalf("the writer finished while the deletion held the contact: %v", err)
			case err := <-deleted:
				t.Fatalf("the deletion finished while its row statement was held: %v", err)
			default:
			}

			row.release()
			if w.whileFinishing != nil {
				w.whileFinishing(t, ctx)
			}
			require.NoError(t, receiveWithin(t, deleted, "the deletion"))
			if w.afterErasure != nil {
				w.afterErasure(t)
			}
			err := receiveWithin(t, written, "the writer")
			if err != nil {
				assert.ErrorIs(t, err, domain.ErrContactNotFound, "the writer finds nobody once the deletion is done")
			}
			assert.Zero(t, f.count(t, `SELECT count(*) FROM contacts WHERE id = $1::uuid OR email = $2`, id, email))
			if w.written != nil {
				w.written(t, id, email)
			} else {
				f.assertErased(t, id, email)
			}
		})
	}
}

func (f *deletionFixture) postRaceRequest(ctx context.Context, path string, fields map[string]string) error {
	body, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, f.suite.ServerManager.GetURL()+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+f.suite.APIClient.GetToken())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("%s: HTTP %d: %s", path, resp.StatusCode, raw)
	}
	return nil
}

func (f *deletionFixture) runSegmentCron(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.suite.ServerManager.GetURL()+"/api/cron?max_tasks=1", nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusAccepted {
		raw, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("segment cron: HTTP %d: %s", resp.StatusCode, raw)
	}
	return nil
}
