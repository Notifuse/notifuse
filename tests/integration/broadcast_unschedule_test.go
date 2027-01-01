//go:build integration

package integration

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/app"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service/sending"
	"github.com/Notifuse/notifuse/tests/testutil"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// unscheduleFixture is a workspace with one subscribed contact, a template and the database
// connections the assertions read.
type unscheduleFixture struct {
	t           *testing.T
	client      *testutil.APIClient
	factory     *testutil.TestDataFactory
	worker      *sending.Worker
	workspaceDB *sql.DB
	workspaceID string
	listID      string
	templateID  string
}

func newUnscheduleFixture(t *testing.T, suite *testutil.IntegrationTestSuite) *unscheduleFixture {
	t.Helper()
	client, factory := suite.APIClient, suite.DataFactory
	tag := uuid.New().String()[:8]

	user, err := factory.CreateUser()
	require.NoError(t, err)
	workspace, err := factory.CreateWorkspace()
	require.NoError(t, err)
	require.NoError(t, factory.AddUserToWorkspace(user.ID, workspace.ID, "owner"))
	_, err = factory.SetupWorkspaceWithSMTPProvider(workspace.ID,
		testutil.WithIntegrationEmailProvider(domain.EmailProvider{
			Kind:    domain.EmailProviderKindSMTP,
			Senders: []domain.EmailSender{domain.NewEmailSender("noreply@notifuse.test", "Unschedule")},
			SMTP:    &domain.SMTPSettings{Host: "localhost", Port: 1025},
		}))
	require.NoError(t, err)
	require.NoError(t, client.Login(user.Email, "password"))
	client.SetWorkspaceID(workspace.ID)

	list, err := factory.CreateList(workspace.ID)
	require.NoError(t, err)
	contact, err := factory.CreateContact(workspace.ID, testutil.WithContactEmail(fmt.Sprintf("unschedule-%s@example.com", tag)))
	require.NoError(t, err)
	_, err = factory.CreateContactList(workspace.ID,
		testutil.WithContactListEmail(contact.Email),
		testutil.WithContactListListID(list.ID),
		testutil.WithContactListStatus(domain.ContactListStatusActive))
	require.NoError(t, err)
	template, err := factory.CreateTemplate(workspace.ID, testutil.WithTemplateSubject("Unschedule "+tag))
	require.NoError(t, err)

	workspaceDB, err := factory.GetWorkspaceDB(workspace.ID)
	require.NoError(t, err)
	return &unscheduleFixture{
		t: t, client: client, factory: factory,
		worker: suite.ServerManager.GetApp().GetSendingWorker(), workspaceDB: workspaceDB,
		workspaceID: workspace.ID, listID: list.ID, templateID: template.ID,
	}
}

// draft creates a draft of the fixture's list and template.
func (f *unscheduleFixture) draft() string {
	f.t.Helper()
	broadcast, err := f.factory.CreateBroadcast(f.workspaceID,
		testutil.WithBroadcastAudience(domain.AudienceSettings{List: f.listID, ExcludeUnsubscribed: true}))
	require.NoError(f.t, err)
	broadcast.TestSettings.Variations[0].TemplateID = f.templateID
	resp, err := f.client.UpdateBroadcast(map[string]interface{}{
		"workspace_id": f.workspaceID, "id": broadcast.ID, "name": broadcast.Name,
		"audience": broadcast.Audience, "test_settings": broadcast.TestSettings,
	})
	require.NoError(f.t, err)
	require.Equal(f.t, http.StatusOK, resp.StatusCode)
	_ = resp.Body.Close()
	return broadcast.ID
}

// schedule books the broadcast for at, in UTC.
func (f *unscheduleFixture) schedule(id string, at time.Time) {
	f.t.Helper()
	resp, err := f.client.ScheduleBroadcast(map[string]interface{}{
		"workspace_id": f.workspaceID, "id": id, "send_now": false,
		"scheduled_date": at.UTC().Format("2006-01-02"), "scheduled_time": at.UTC().Format("15:04"), "timezone": "UTC",
	})
	require.NoError(f.t, err)
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	require.Equal(f.t, http.StatusOK, resp.StatusCode, string(body))
}

// unschedule calls broadcasts.unschedule and returns its status and error message.
func (f *unscheduleFixture) unschedule(id string) (int, string) {
	f.t.Helper()
	resp, err := f.client.UnscheduleBroadcast(map[string]interface{}{"workspace_id": f.workspaceID, "id": id})
	require.NoError(f.t, err)
	defer func() { _ = resp.Body.Close() }()
	var body map[string]interface{}
	_ = json.NewDecoder(resp.Body).Decode(&body)
	message, _ := body["error"].(string)
	return resp.StatusCode, message
}

// state reads the broadcast's status and date.
func (f *unscheduleFixture) state(id string) (status, date string) {
	f.t.Helper()
	require.NoError(f.t, f.workspaceDB.QueryRow(
		`SELECT status, COALESCE(to_char(scheduled_at AT TIME ZONE 'UTC', 'YYYY-MM-DD'), '') FROM broadcasts WHERE id = $1`, id).Scan(&status, &date))
	return status, date
}

// emails counts the broadcast's emails, sent or not.
func (f *unscheduleFixture) emails(id string) int {
	f.t.Helper()
	return queryInt(f.t, f.workspaceDB, `SELECT count(*) FROM message_history WHERE broadcast_id = $1`, id)
}

func TestBroadcastUnschedule(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	suite := testutil.NewIntegrationTestSuite(t, func(cfg *config.Config) testutil.AppInterface {
		return app.NewApp(cfg)
	})
	defer suite.Cleanup()
	require.NoError(t, suite.ServerManager.StartBackgroundWorkers(context.Background()))
	f := newUnscheduleFixture(t, suite)

	t.Run("a scheduled broadcast goes back to draft with its date, and sends nothing", func(t *testing.T) {
		id := f.draft()
		tomorrow := time.Now().UTC().Add(24 * time.Hour)
		f.schedule(id, tomorrow)
		status, _ := f.state(id)
		require.Equal(t, "scheduled", status)

		code, message := f.unschedule(id)
		require.Equal(t, http.StatusOK, code, message)

		status, date := f.state(id)
		assert.Equal(t, "draft", status)
		assert.Equal(t, tomorrow.Format("2006-01-02"), date, "the date stays for the next schedule")

		// Its date comes while it is a draft.
		mustExec(t, f.workspaceDB, `UPDATE broadcasts SET scheduled_at = now() - INTERVAL '1 minute' WHERE id = $1`, id)
		f.worker.Touch(f.workspaceID)
		assert.Never(t, func() bool { return f.emails(id) > 0 }, 2*time.Second, 100*time.Millisecond)

		// A second call finds a draft.
		code, message = f.unschedule(id)
		assert.Equal(t, http.StatusConflict, code)
		assert.Contains(t, message, "draft")
	})

	t.Run("a broadcast sent back to draft can be scheduled again, and then sends", func(t *testing.T) {
		id := f.draft()
		f.schedule(id, time.Now().UTC().Add(24*time.Hour))
		code, message := f.unschedule(id)
		require.Equal(t, http.StatusOK, code, message)

		f.schedule(id, time.Now().UTC().Add(-2*time.Minute))
		require.Eventually(t, func() bool {
			status, _ := f.state(id)
			return status == "completed" && f.emails(id) == 1
		}, 30*time.Second, 100*time.Millisecond, "the rescheduled broadcast sends")

		code, _ = f.unschedule(id)
		assert.Equal(t, http.StatusConflict, code, "it was sent")
	})

	t.Run("a cancelled broadcast is refused", func(t *testing.T) {
		id := f.draft()
		f.schedule(id, time.Now().UTC().Add(24*time.Hour))
		resp, err := f.client.CancelBroadcast(map[string]interface{}{"workspace_id": f.workspaceID, "id": id})
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, resp.StatusCode)
		_ = resp.Body.Close()

		code, message := f.unschedule(id)
		assert.Equal(t, http.StatusConflict, code)
		assert.Contains(t, message, "cancelled")
	})

	t.Run("a save sent with the unschedule leaves a draft", func(t *testing.T) {
		for round := 0; round < 6; round++ {
			id := f.draft()
			f.schedule(id, time.Now().UTC().Add(24*time.Hour))

			var wg sync.WaitGroup
			start := make(chan struct{})
			unscheduleStatus := 0
			wg.Add(2)
			go func() {
				defer wg.Done()
				<-start
				resp, err := f.client.UnscheduleBroadcast(map[string]interface{}{"workspace_id": f.workspaceID, "id": id})
				if err == nil {
					unscheduleStatus = resp.StatusCode
					_ = resp.Body.Close()
				}
			}()
			go func() {
				defer wg.Done()
				<-start
				resp, err := f.client.UpdateBroadcast(map[string]interface{}{
					"workspace_id": f.workspaceID, "id": id, "name": fmt.Sprintf("Renamed %d", round),
				})
				if err == nil {
					_ = resp.Body.Close()
				}
			}()
			close(start)
			wg.Wait()

			require.Equal(t, http.StatusOK, unscheduleStatus, "round %d: the unschedule succeeds", round)
			status, _ := f.state(id)
			assert.Equal(t, "draft", status, "round %d", round)
		}
	})
}
