//go:build integration

package integration

import (
	"context"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/database/schema"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/tests/testutil"
)

// The sending engine is complete but the application does not use it: even where its tables are
// there and ready, emails go through the previous engine, and nothing takes a waiting request.
func TestProductionAppKeepsThePreviousEngine(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()
	suite := testutil.NewIntegrationTestSuite(t, appFactory)
	defer func() { suite.Cleanup() }()
	factory := suite.DataFactory

	user, err := factory.CreateUser()
	require.NoError(t, err)
	workspace, err := factory.CreateWorkspace()
	require.NoError(t, err)
	require.NoError(t, factory.AddUserToWorkspace(user.ID, workspace.ID, "owner"))
	relay := newSendingRelay(t)
	_, err = factory.SetupWorkspaceWithSMTPProvider(workspace.ID, testutil.WithIntegrationEmailProvider(smtpIntegration("tx", relay).EmailProvider))
	require.NoError(t, err)
	template, err := factory.CreateTemplate(workspace.ID)
	require.NoError(t, err)
	notification, err := factory.CreateTransactionalNotification(workspace.ID, testutil.WithTransactionalNotificationChannels(domain.ChannelTemplates{
		domain.TransactionalChannelEmail: {TemplateID: template.ID},
	}))
	require.NoError(t, err)

	db, err := suite.DBManager.GetWorkspaceDB(workspace.ID)
	require.NoError(t, err)
	require.NoError(t, runInOneTransaction(t, db, schema.SendingWorkspaceStatements()))
	mustExec(t, db, `UPDATE engine_state SET active_version = 1, migration_status = 'ready'`)
	require.Equal(t, 1, queryInt(t, db, `SELECT count(*) FROM engine_state WHERE active_version = 1 AND migration_status = 'ready'`))
	mustExec(t, db, `INSERT INTO send_requests (id, source_kind, role, commercial, priority, contact_email, status, eligible_at, expires_at, max_attempts)
		VALUES ('waiting', 'transactional', 'transactional', false, 2, 'waiting@example.test', 'queued', now() - INTERVAL '1 minute', now() + INTERVAL '1 hour', 8)`)

	require.NoError(t, runInOneTransaction(t, suite.DBManager.GetDB(), schema.SendingSystemStatements()))
	mustExec(t, suite.DBManager.GetDB(), `INSERT INTO workspace_work (workspace_id, tx_next_due_at) VALUES ($1, now())`, workspace.ID)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	require.NoError(t, suite.ServerManager.StartBackgroundWorkers(ctx))
	require.NoError(t, suite.APIClient.Login(user.Email, "password"))
	suite.APIClient.SetWorkspaceID(workspace.ID)
	response, err := suite.APIClient.SendTransactionalNotification(map[string]interface{}{
		"id": notification.ID, "contact": map[string]interface{}{"email": "ada@example.test"}, "channels": []string{"email"},
	})
	require.NoError(t, err)
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	require.Equal(t, http.StatusOK, response.StatusCode, string(body))

	require.Eventually(t, func() bool { return len(relay.received()) == 1 }, 15*time.Second, 50*time.Millisecond, "the email never arrived")
	assert.Equal(t, []string{"ada@example.test"}, relay.received()[0].Recipients)
	assert.Equal(t, 1, queryInt(t, db, `SELECT count(*) FROM message_history WHERE contact_email = 'ada@example.test' AND status IS NULL`))

	// Longer than the pause between two visits of a loop.
	assert.Never(t, func() bool {
		return queryInt(t, db, `SELECT count(*) FROM send_requests WHERE id = 'waiting' AND status = 'queued' AND attempts = 0`) != 1
	}, 3*time.Second, 200*time.Millisecond)
	assert.Equal(t, 1, queryInt(t, db, `SELECT count(*) FROM send_requests`))
	assert.Equal(t, 1, queryInt(t, suite.DBManager.GetDB(), `SELECT count(*) FROM workspace_work WHERE last_swept_at IS NULL`), "no loop looks at the workspaces")
}
