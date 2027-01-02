//go:build integration

package integration

import (
	"context"
	"database/sql"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/app"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/tests/testutil"
)

// These tests go through the whole application, where the others build the engine by hand.

// sendingApplication is an installation whose workspace sends through a relay of the test.
type sendingApplication struct {
	*testutil.IntegrationTestSuite
	workspaceID, notificationID, templateID string
	owner                                   *domain.User
	integration                             *domain.Integration
	relay                                   *sendingRelay
	db                                      *sql.DB
}

func newSendingApplication(t *testing.T, suite *testutil.IntegrationTestSuite, options ...testutil.IntegrationOption) *sendingApplication {
	t.Helper()
	t.Cleanup(suite.Cleanup)
	workspace, err := suite.DataFactory.CreateWorkspace()
	require.NoError(t, err)
	a := &sendingApplication{IntegrationTestSuite: suite, workspaceID: workspace.ID, relay: newSendingRelay(t)}
	a.owner, err = suite.DataFactory.CreateUser()
	require.NoError(t, err)
	require.NoError(t, suite.DataFactory.AddUserToWorkspace(a.owner.ID, workspace.ID, "owner"))
	if suite.Config.IsDevelopment() { // elsewhere, the sign-in code goes to a mailbox
		require.NoError(t, suite.APIClient.Login(a.owner.Email, "password"))
		suite.APIClient.SetWorkspaceID(workspace.ID)
	}
	a.integration, err = suite.DataFactory.SetupWorkspaceWithSMTPProvider(workspace.ID, append([]testutil.IntegrationOption{func(integration *domain.Integration) {
		integration.EmailProvider.SMTP.Host, integration.EmailProvider.SMTP.Port, integration.EmailProvider.SMTP.UseTLS = "127.0.0.1", a.relay.port, false
		integration.EmailProvider.RateLimitPerMinute = 6000
	}}, options...)...)
	require.NoError(t, err)
	a.db, err = suite.DBManager.GetWorkspaceDB(workspace.ID)
	require.NoError(t, err)
	template, err := suite.DataFactory.CreateTemplate(workspace.ID)
	require.NoError(t, err)
	a.templateID = template.ID
	notification, err := suite.DataFactory.CreateTransactionalNotification(workspace.ID, testutil.WithTransactionalNotificationChannels(domain.ChannelTemplates{
		domain.TransactionalChannelEmail: domain.ChannelTemplate{TemplateID: template.ID},
	}))
	require.NoError(t, err)
	a.notificationID = notification.ID
	return a
}

// post calls a route, and returns what it answers.
func (a *sendingApplication) post(path string, body map[string]interface{}) (int, map[string]interface{}) {
	a.T.Helper()
	body["workspace_id"] = a.workspaceID
	resp, err := a.APIClient.Post(path, body)
	require.NoError(a.T, err)
	return resp.StatusCode, waCloseAndDecode(a.T, resp)
}

// send asks for the notification, and returns the status and the message.
func (a *sendingApplication) send(to string) (int, string) {
	a.T.Helper()
	status, answer := a.post("/api/transactional.send", map[string]interface{}{
		"notification": map[string]interface{}{"id": a.notificationID, "contact": map[string]interface{}{"email": to}, "channels": []string{"email"}},
	})
	id, _ := answer["message_id"].(string)
	return status, id
}

func (a *sendingApplication) startWorkers() {
	a.T.Helper()
	require.NoError(a.T, a.ServerManager.StartBackgroundWorkers(context.Background()))
}

func (a *sendingApplication) messageStatus(id string) string {
	a.T.Helper()
	return queryString(a.T, a.db, `SELECT COALESCE(status, '') FROM message_history WHERE id = $1`, id)
}

func (a *sendingApplication) eventually(what string, reached func() bool) {
	a.T.Helper()
	require.Eventually(a.T, reached, raceTimeout, 20*time.Millisecond, what)
}

// Requirements: SEND-044.
func TestTransactionalCallAnswersBeforeTheProvider(t *testing.T) {
	a := newSendingApplication(t, testutil.NewIntegrationTestSuite(t, appFactory))
	taking := newBarrier(t, "the email is with the relay")
	a.relay.onMessage(func(relayMessage) string { taking.hold(); return "250 2.0.0 taken" })
	a.startWorkers()

	status, id := a.send("ada@example.test")
	require.Equal(t, http.StatusOK, status)
	taking.wait()
	assert.Equal(t, "pending", a.messageStatus(id), "the call is over, and the relay did not answer yet")
	taking.open()
	a.eventually("the email leaves", func() bool { return a.messageStatus(id) == "sent" })

	mustExec(t, a.db, `UPDATE templates SET email = jsonb_set(email, '{subject}', '"{% if %}"')`)
	status, id = a.send("grace@example.test")
	assert.Equal(t, http.StatusUnprocessableEntity, status)
	assert.Empty(t, id)
	assert.Zero(t, queryInt(t, a.db, `SELECT count(*) FROM message_history WHERE contact_email = 'grace@example.test'`))
	assert.Zero(t, queryInt(t, a.db, `SELECT count(*) FROM send_requests`))
}

// An email waits in the database that a demo starts on. Another server that is not one sends it.
//
// Requirements: SEND-103.
func TestDemoServerSendsNothing(t *testing.T) {
	a := newSendingApplication(t, testutil.NewIntegrationTestSuite(t, appFactory))
	status, id := a.send("ada@example.test")
	require.Equal(t, http.StatusOK, status)

	start := func(environment string) (stop func()) {
		cfg := *a.Config
		cfg.Environment = environment
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		cfg.Server.Host, cfg.Server.Port = "127.0.0.1", listener.Addr().(*net.TCPAddr).Port
		require.NoError(t, listener.Close())
		server := app.NewApp(&cfg)
		require.NoError(t, server.Initialize())
		served := make(chan error, 1)
		go func() { served <- server.Start() }()
		ctx, cancel := context.WithTimeout(context.Background(), raceTimeout)
		defer cancel()
		require.True(t, server.WaitForServerStart(ctx))
		return func() {
			ctx, cancel := context.WithTimeout(context.Background(), raceTimeout)
			defer cancel()
			assert.NoError(t, server.Shutdown(ctx))
			receiveWithin(t, served, "the server")
		}
	}
	stop := start("demo")
	time.Sleep(2 * time.Second)
	assert.Equal(t, "pending", a.messageStatus(id))
	assert.Empty(t, a.relay.received())
	stop()

	stop = start("development")
	a.eventually("the email leaves", func() bool { return a.messageStatus(id) == "sent" })
	stop()
	assert.Len(t, a.relay.received(), 1)
}

// Requirements: SEND-043.
func TestChainAlertReachesTheMailboxOfTheOwner(t *testing.T) {
	a := newSendingApplication(t, testutil.NewIntegrationTestSuite(t, func(cfg *config.Config) testutil.AppInterface {
		cfg.Environment = "production"
		cfg.SMTP = config.SMTPConfig{Host: "localhost", Port: 1025, FromEmail: "system@notifuse.test", FromName: "Notifuse"}
		return app.NewApp(cfg)
	}))
	mustExec(t, a.db, `INSERT INTO integration_state (integration_id, tokens_milli, tokens_updated_at, effective_rate_milli_per_sec) VALUES ($1, 0, to_timestamp(0), 0)`, a.integration.ID)
	mustExec(t, a.db, `UPDATE integration_state SET `+breakerOpen)
	mustExec(t, a.db, `INSERT INTO role_chain_state (role, chain_down_since) VALUES ('transactional', clock_timestamp() - INTERVAL '3 minutes')`)
	a.startWorkers()

	message, err := testutil.WaitForMailpitMessageByRecipient(t, a.owner.Email, 20*time.Second)
	require.NoError(t, err)
	workspace, err := a.DataFactory.GetWorkspace(a.workspaceID)
	require.NoError(t, err)
	assert.Contains(t, message.Subject+message.HTML+message.Text, workspace.Name)
	assert.Empty(t, a.relay.received(), "the alert does not go through the integration that is down")
}

// The integration sent all it may today. A test leaves anyway, and tests that are refused do not
// open its circuit breaker.
//
// Requirements: SEND-145, SEND-180.
func TestTestSendsWhileTheCapIsReachedLeaveIt(t *testing.T) {
	a := newSendingApplication(t, testutil.NewIntegrationTestSuite(t, appFactory), func(integration *domain.Integration) {
		integration.Sending = &domain.IntegrationSending{Cap24h: 1}
	})
	mustExec(t, a.db, `INSERT INTO integration_cap_buckets VALUES ($1, date_trunc('hour', clock_timestamp(), 'UTC'), 1)`, a.integration.ID)
	mustExec(t, a.db, `INSERT INTO integration_state (integration_id, tokens_milli, tokens_updated_at, effective_rate_milli_per_sec, cb_consecutive_failures) VALUES ($1, 0, to_timestamp(0), 0, 2)`, a.integration.ID)
	a.startWorkers()
	status, waiting := a.send("ada@example.test")
	require.Equal(t, http.StatusOK, status)
	require.Never(t, func() bool { return a.messageStatus(waiting) != "pending" }, time.Second, 20*time.Millisecond, "the email waits for the cap")
	limits := func() []string {
		return queryStrings(t, a.db, `SELECT cb_state || cb_consecutive_failures FROM integration_state UNION ALL SELECT to_jsonb(c)::text FROM integration_cap_buckets c`)
	}
	before := limits()

	try := func() (bool, string) {
		status, answer := a.post("/api/transactional.testTemplate", map[string]interface{}{
			"template_id": a.templateID, "integration_id": a.integration.ID, "sender_id": a.integration.EmailProvider.Senders[0].ID, "recipient_email": "eve@example.test",
		})
		require.Equal(t, http.StatusOK, status)
		reason, _ := answer["error"].(string)
		return answer["success"].(bool), reason
	}
	a.relay.onMessage(answers("554 5.7.1 no"))
	for range 6 {
		sent, reason := try()
		assert.False(t, sent)
		assert.Contains(t, reason, "554")
	}
	refused := len(a.relay.received())
	a.relay.onMessage(nil)
	sent, reason := try()
	assert.True(t, sent, reason)
	assert.Len(t, a.relay.received(), refused+1)
	assert.Equal(t, before, limits())
	assert.Equal(t, "pending", a.messageStatus(waiting), "the email of the application still waits")

	mustExec(t, a.db, `UPDATE integration_cap_buckets SET bucket_start = bucket_start - INTERVAL '25 hours'`)
	mustExec(t, a.DBManager.GetDB(), `UPDATE workspace_work SET tx_next_due_at = NOW(), general_next_due_at = NOW()`)
	a.eventually("and leaves once the cap is over", func() bool { return a.messageStatus(waiting) == "sent" })
}

// What nothing needs any more is deleted, whoever runs the tasks: the server or an external cron.
//
// Requirements: SEND-104.
func TestPurgesRunInBothSchedulingModes(t *testing.T) {
	for name, newSuite := range map[string]func(*testing.T, func(*config.Config) testutil.AppInterface) *testutil.IntegrationTestSuite{
		"external cron":        testutil.NewIntegrationTestSuite,
		"in-process scheduler": testutil.NewIntegrationTestSuiteWithDirectScheduler,
	} {
		t.Run(name, func(t *testing.T) {
			a := newSendingApplication(t, newSuite(t, appFactory))
			mustExec(t, a.db, `INSERT INTO message_history (id, contact_email, template_id, channel, message_data, status, failed_at, created_at, updated_at)
				SELECT name, 'ada@example.test', 'order', 'email', '{}', 'failed', now() - age::interval, now() - age::interval, now()
				FROM (VALUES ('old', '8 days'), ('recent', '1 day')) e(name, age)`)
			mustExec(t, a.db, `INSERT INTO send_request_inputs (request_id, encrypted_envelope, total_size_bytes) SELECT id, 'x', 1 FROM message_history`)
			a.startWorkers()
			a.eventually("the inputs are purged", func() bool {
				return queryInt(t, a.db, `SELECT count(*) FROM send_request_inputs WHERE request_id = 'old'`) == 0
			})
			assert.Equal(t, []string{"recent"}, queryStrings(t, a.db, `SELECT request_id FROM send_request_inputs`), "it can still be sent again")
		})
	}
}
