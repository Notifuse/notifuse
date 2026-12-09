//go:build integration
// +build integration

package integration

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/app"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/tests/testutil"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sessionsWaitingOnLock counts the other sessions of the database that wait on a lock while
// they run a statement holding the given text. It is how a test proves that an actor really
// stopped where the test wanted it to.
func sessionsWaitingOnLock(ctx context.Context, db *sql.DB, statement string) int {
	var n int
	err := db.QueryRowContext(ctx, `SELECT count(*) FROM pg_stat_activity
		WHERE datname = current_database() AND wait_event_type = 'Lock'
		  AND query LIKE '%' || $1 || '%' AND pid <> pg_backend_pid()`, statement).Scan(&n)
	if err != nil {
		return -1
	}
	return n
}

// A broadcast walks its recipients by contact id, so a contact whose address changes while
// the broadcast runs keeps its place in the walk: it is queued once, whatever its address
// sorts as, and its email goes to the address it holds when its turn comes.
//
// The run is stopped inside the insert that queues its second batch, by a trigger the test
// installs. At that point the first batch is queued and sent, the second is read and not
// yet queued, and the third is not read. One contact of each batch then changes address.
func TestEmailChangeDuringBroadcastSendsOncePerContact(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	modes := []struct {
		name     string
		newSuite func(*testing.T, func(*config.Config) testutil.AppInterface) *testutil.IntegrationTestSuite
		// cron is true when nothing runs the tasks unless the test asks for it.
		cron bool
	}{
		{"with the in-process scheduler", testutil.NewIntegrationTestSuiteWithDirectScheduler, false},
		{"with an external cron", testutil.NewIntegrationTestSuite, true},
	}
	for _, mode := range modes {
		t.Run(mode.name, func(t *testing.T) {
			smtpServer := newQuotaSMTPServer(t, 0, nil)
			defer smtpServer.Close()

			suite := mode.newSuite(t, func(cfg *config.Config) testutil.AppInterface { return app.NewApp(cfg) })
			defer suite.Cleanup()
			client, factory := suite.APIClient, suite.DataFactory
			ctx := context.Background()

			user, err := factory.CreateUser()
			require.NoError(t, err)
			workspace, err := factory.CreateWorkspace()
			require.NoError(t, err)
			require.NoError(t, factory.AddUserToWorkspace(user.ID, workspace.ID, "owner"))
			_, err = factory.SetupWorkspaceWithSMTPProvider(workspace.ID,
				testutil.WithIntegrationEmailProvider(domain.EmailProvider{
					Kind:               domain.EmailProviderKindSMTP,
					Senders:            []domain.EmailSender{domain.NewEmailSender("noreply@notifuse.test", "Email change")},
					SMTP:               &domain.SMTPSettings{Host: "127.0.0.1", Port: smtpServer.Port(), UseTLS: false},
					RateLimitPerMinute: 2000,
				}))
			require.NoError(t, err)
			require.NoError(t, client.Login(user.Email, "password"))
			client.SetWorkspaceID(workspace.ID)
			list, err := factory.CreateList(workspace.ID, testutil.WithListName("Email change"))
			require.NoError(t, err)

			// Three batches: the run reads its recipients fifty at a time.
			const contactCount = 110
			tag := uuid.New().String()[:6]
			imported := make([]map[string]interface{}, 0, contactCount)
			for i := 0; i < contactCount; i++ {
				imported = append(imported, map[string]interface{}{"email": fmt.Sprintf("m-%s-%03d@example.com", tag, i)})
			}
			importResp, err := client.BatchImportContacts(imported, []string{list.ID})
			require.NoError(t, err)
			_ = importResp.Body.Close()
			require.Equal(t, http.StatusOK, importResp.StatusCode)

			db, err := factory.GetWorkspaceDB(workspace.ID)
			require.NoError(t, err)
			type recipient struct{ id, email string }
			var walk []recipient
			rows, err := db.QueryContext(ctx, `SELECT id::text, email FROM contacts ORDER BY id`)
			require.NoError(t, err)
			for rows.Next() {
				var r recipient
				require.NoError(t, rows.Scan(&r.id, &r.email))
				walk = append(walk, r)
			}
			require.NoError(t, rows.Close())
			require.Len(t, walk, contactCount)

			served := walk[2]    // first batch: queued and sent before the change
			gate := walk[50]     // first of the second batch: the run stops queueing it
			readOnly := walk[59] // second batch: read by the run, not queued yet
			unread := walk[104]  // third batch: not read yet

			// The trigger records every committed queue row, and makes the insert of the
			// gate contact wait for an advisory lock the test holds.
			const gateKey = 46460001
			for _, statement := range []string{
				`CREATE TABLE test_enqueued (contact_id UUID, contact_email TEXT)`,
				fmt.Sprintf(`CREATE FUNCTION test_enqueue_gate() RETURNS trigger AS $$
					BEGIN
						IF NEW.contact_id = '%s'::uuid THEN
							PERFORM pg_advisory_xact_lock_shared(%d);
						END IF;
						INSERT INTO test_enqueued (contact_id, contact_email) VALUES (NEW.contact_id, NEW.contact_email);
						RETURN NEW;
					END $$ LANGUAGE plpgsql`, gate.id, gateKey),
				`CREATE TRIGGER test_enqueue_gate BEFORE INSERT ON email_queue FOR EACH ROW EXECUTE FUNCTION test_enqueue_gate()`,
			} {
				_, err := db.ExecContext(ctx, statement)
				require.NoError(t, err, statement)
			}
			holder, err := db.Conn(ctx)
			require.NoError(t, err)
			defer func() { _ = holder.Close() }()
			_, err = holder.ExecContext(ctx, `SELECT pg_advisory_lock($1)`, gateKey)
			require.NoError(t, err)

			broadcastID := scheduleTestBroadcast(t, client, factory, workspace.ID, list.ID, "Email change")
			stopCron := make(chan struct{})
			cronStopped := make(chan struct{})
			if mode.cron {
				require.NoError(t, suite.ServerManager.StartBackgroundWorkers(ctx))
				// Nothing runs the tasks in this mode unless something calls the cron
				// endpoint, as a real cron does.
				go func() {
					defer close(cronStopped)
					for {
						select {
						case <-stopCron:
							return
						case <-time.After(300 * time.Millisecond):
							if resp, err := client.ExecutePendingTasks(10); err == nil {
								_ = resp.Body.Close()
							}
						}
					}
				}()
			} else {
				close(cronStopped)
			}
			defer func() {
				close(stopCron)
				<-cronStopped
			}()

			require.Eventually(t, func() bool { return sessionsWaitingOnLock(ctx, db, "INSERT INTO email_queue") == 1 },
				60*time.Second, 50*time.Millisecond, "the run should stop while it queues its second batch")
			require.Eventually(t, func() bool { return smtpServer.deliveredTo(served.email) == 1 },
				30*time.Second, 50*time.Millisecond, "the first batch should be sent while the run is stopped")

			rename := func(r recipient, to string) string {
				resp, err := client.Post("/api/contacts.upsert", map[string]interface{}{
					"workspace_id": workspace.ID,
					"contact":      map[string]interface{}{"id": r.id, "email": to},
				})
				require.NoError(t, err)
				body, _ := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
				return to
			}
			// The new addresses sort at the two ends of the list: a walk by address would
			// meet the first contact twice and never meet the last one.
			servedNow := rename(served, fmt.Sprintf("zzz-%s@example.com", tag))
			readOnlyNow := rename(readOnly, fmt.Sprintf("yyy-%s@example.com", tag))
			unreadNow := rename(unread, fmt.Sprintf("aaa-%s@example.com", tag))

			require.Equal(t, 1, sessionsWaitingOnLock(ctx, db, "INSERT INTO email_queue"),
				"the run should still be stopped once the addresses have changed")
			_, err = holder.ExecContext(ctx, `SELECT pg_advisory_unlock($1)`, gateKey)
			require.NoError(t, err)

			status, err := testutil.WaitForBroadcastStatus(t, client, broadcastID, []string{"processed"}, 90*time.Second)
			require.NoError(t, err)
			require.Equal(t, "processed", status, "the broadcast finishes")
			count := func(query string, args ...interface{}) int {
				var n int
				require.NoError(t, db.QueryRowContext(ctx, query, args...).Scan(&n), query)
				return n
			}
			require.Eventually(t, func() bool { return count(`SELECT count(*) FROM email_queue`) == 0 },
				60*time.Second, 100*time.Millisecond, "the queue should empty")

			// Queued once per contact, never twice.
			assert.Equal(t, contactCount, count(`SELECT count(*) FROM test_enqueued`))
			assert.Equal(t, contactCount, count(`SELECT count(DISTINCT contact_id) FROM test_enqueued`))

			// Sent before the change: one email, at the address held then, and none since.
			assert.Equal(t, 1, smtpServer.deliveredTo(served.email))
			assert.Zero(t, smtpServer.deliveredTo(servedNow), "a contact already served is not served again at its new address")

			// Not read yet when its address changed: one email, at the new address.
			assert.Equal(t, 1, smtpServer.deliveredTo(unreadNow))
			assert.Zero(t, smtpServer.deliveredTo(unread.email))
			assert.Equal(t, 1, count(`SELECT count(*) FROM test_enqueued WHERE contact_id = $1::uuid AND contact_email = $2`, unread.id, unreadNow))
			assert.Equal(t, 1, count(`SELECT count(*) FROM message_history WHERE contact_id = $1::uuid AND contact_email = $2 AND broadcast_id = $3`,
				unread.id, unreadNow, broadcastID))

			// Read at its old address, changed before it was sent: the email written for the
			// old address is not sent, to either address.
			assert.Zero(t, smtpServer.deliveredTo(readOnly.email), "an address the contact has left gets nothing")
			assert.Zero(t, smtpServer.deliveredTo(readOnlyNow))
			assert.Zero(t, count(`SELECT count(*) FROM message_history WHERE contact_id = $1::uuid AND broadcast_id = $2`, readOnly.id, broadcastID))

			// Everybody else: exactly one email.
			accepted, refused := smtpServer.counts()
			assert.Equal(t, contactCount-1, accepted)
			assert.Zero(t, refused)
			for _, r := range walk {
				if r.id == served.id || r.id == readOnly.id || r.id == unread.id {
					continue
				}
				if n := smtpServer.deliveredTo(r.email); n != 1 {
					t.Errorf("%s got %d emails, want 1", r.email, n)
				}
			}
			assert.Equal(t, contactCount-1, count(`SELECT count(DISTINCT contact_id) FROM message_history WHERE broadcast_id = $1`, broadcastID))
		})
	}
}
