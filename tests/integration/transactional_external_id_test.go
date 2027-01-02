//go:build integration
// +build integration

package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/tests/testutil"
)

// transactional.send deduplicates on external_id: calls arriving together with one key send
// once, an email that the provider refused frees its key, and an empty key is no key.
//
// Requirements: SEND-045.
func TestTransactionalSendExternalID(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	suite := testutil.NewIntegrationTestSuite(t, appFactory)
	defer func() { suite.Cleanup() }()
	require.NoError(t, suite.ServerManager.StartBackgroundWorkers(context.Background()))

	client := suite.APIClient
	factory := suite.DataFactory
	ctx := context.Background()

	user, err := factory.CreateUser()
	require.NoError(t, err)
	workspace, err := factory.CreateWorkspace()
	require.NoError(t, err)
	require.NoError(t, factory.AddUserToWorkspace(user.ID, workspace.ID, "owner"))
	mailpit, err := factory.SetupWorkspaceWithSMTPProvider(workspace.ID)
	require.NoError(t, err)
	require.NoError(t, client.Login(user.Email, "password"))
	client.SetWorkspaceID(workspace.ID)
	workspaceDB, err := factory.GetWorkspaceDB(workspace.ID)
	require.NoError(t, err)

	// Mailpit is shared with other suites: each case counts the emails by its own subject.
	run := uuid.New().String()[:8]
	template, err := factory.CreateTemplate(workspace.ID,
		testutil.WithTemplateName("External ID"),
		testutil.WithTemplateSubject("extid-"+run+" {{ subject_tag }}"))
	require.NoError(t, err)
	notification, err := factory.CreateTransactionalNotification(workspace.ID,
		testutil.WithTransactionalNotificationID("extid"+run),
		testutil.WithTransactionalNotificationChannels(domain.ChannelTemplates{
			domain.TransactionalChannelEmail: domain.ChannelTemplate{TemplateID: template.ID},
		}),
	)
	require.NoError(t, err)

	send := func(t *testing.T, recipient, externalID, subjectTag string) (int, string) {
		t.Helper()
		body := fmt.Sprintf(`{
			"workspace_id": %q,
			"notification": {
				"id": %q,
				"external_id": %q,
				"contact": {"email": %q},
				"channels": ["email"],
				"data": {"subject_tag": %q}
			}
		}`, workspace.ID, notification.ID, externalID, recipient, subjectTag)
		resp, err := client.PostRaw("/api/transactional.send", body)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		raw, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		var answer struct {
			MessageID string `json:"message_id"`
		}
		if resp.StatusCode != http.StatusOK {
			t.Logf("transactional.send answered %d: %s", resp.StatusCode, raw)
			return resp.StatusCode, ""
		}
		require.NoError(t, json.Unmarshal(raw, &answer), string(raw))
		return resp.StatusCode, answer.MessageID
	}
	historyRows := func(t *testing.T, recipient string) (total int, keyed int) {
		t.Helper()
		require.NoError(t, workspaceDB.QueryRowContext(ctx,
			`SELECT count(*), count(external_id) FROM message_history WHERE contact_email = $1`, recipient).Scan(&total, &keyed))
		return total, keyed
	}

	// nothingWaits waits until no email of the workspace can leave any more: one sent twice was
	// then received twice.
	nothingWaits := func(t *testing.T) {
		t.Helper()
		require.Eventually(t, func() bool { return queryInt(t, workspaceDB, `SELECT count(*) FROM send_requests`) == 0 },
			15*time.Second, 50*time.Millisecond, "every email ends")
	}

	t.Run("calls arriving together with one external_id send once", func(t *testing.T) {
		recipient := fmt.Sprintf("extid-concurrent-%s@example.com", run)
		externalID := "order-concurrent-" + run
		tag := "concurrent"
		const calls = 8
		// The contact exists already, so the calls race on the message only. Calls that also
		// create their contact are covered by TestContactUpsertDuringConcurrentCreateUpdatesTheNewContact.
		_, err := factory.CreateContact(workspace.ID, testutil.WithContactEmail(recipient))
		require.NoError(t, err)

		var wg sync.WaitGroup
		start := make(chan struct{})
		statuses := make([]int, calls)
		ids := make([]string, calls)
		for i := 0; i < calls; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-start
				statuses[i], ids[i] = send(t, recipient, externalID, tag)
			}(i)
		}
		close(start)
		wg.Wait()

		for i := 0; i < calls; i++ {
			require.Equal(t, http.StatusOK, statuses[i], "call %d", i)
			assert.Equal(t, ids[0], ids[i], "every call answers the one message sent")
		}

		total, keyed := historyRows(t, recipient)
		assert.Equal(t, 1, total, "one message written")
		assert.Equal(t, 1, keyed)

		_, err = testutil.WaitForMailpitMessageByRecipient(t, recipient, 15*time.Second)
		require.NoError(t, err)
		nothingWaits(t)
		count, err := testutil.CountMailpitMessagesBySubject(t, "extid-"+run+" "+tag)
		require.NoError(t, err)
		assert.Equal(t, 1, count, "one email delivered")

		// A later replay is answered with the same message.
		status, id := send(t, recipient, externalID, tag)
		require.Equal(t, http.StatusOK, status)
		assert.Equal(t, ids[0], id)
	})

	// The provider answers after the call did: a client that learns the refusal sends again with the
	// key it already has.
	t.Run("an email that the provider refused frees its external_id", func(t *testing.T) {
		recipient := fmt.Sprintf("extid-failed-%s@example.com", run)
		externalID := "order-failed-" + run
		tag := "failed"

		relay := newSendingRelay(t)
		relay.onMessage(answers("554 5.7.1 no"))
		refusing, err := factory.CreateFailingSMTPIntegration(workspace.ID, testutil.WithIntegrationEmailProvider(domain.EmailProvider{
			Kind:               domain.EmailProviderKindSMTP,
			Senders:            []domain.EmailSender{domain.NewEmailSender("noreply@notifuse.test", "Notifuse Test")},
			SMTP:               &domain.SMTPSettings{Host: "127.0.0.1", Port: relay.port},
			RateLimitPerMinute: 6000,
		}))
		require.NoError(t, err)
		setTransactionalProvider := func(integrationID string) {
			ws, err := factory.GetWorkspace(workspace.ID)
			require.NoError(t, err)
			ws.Settings.TransactionalEmailProviderID = integrationID
			require.NoError(t, factory.SaveWorkspace(ws))
		}
		statusOf := func(messageID string) string {
			return queryString(t, workspaceDB, `SELECT status || COALESCE(':' || cause, '') FROM message_history WHERE id = $1`, messageID)
		}

		setTransactionalProvider(refusing.ID)
		status, failedID := send(t, recipient, externalID, tag)
		require.Equal(t, http.StatusOK, status, "the call does not wait for the provider")
		require.Eventually(t, func() bool { return statusOf(failedID) == "failed:provider_refused" }, 15*time.Second, 50*time.Millisecond,
			"the failure is recorded on the message")
		require.Len(t, relay.received(), 1, "the provider refused the email itself")

		setTransactionalProvider(mailpit.ID)
		status, id := send(t, recipient, externalID, tag)
		require.Equal(t, http.StatusOK, status)
		assert.NotEqual(t, failedID, id, "the same key makes another email")
		_, err = testutil.WaitForMailpitMessageByRecipient(t, recipient, 15*time.Second)
		require.NoError(t, err, "the second email goes out")
		require.Eventually(t, func() bool { return statusOf(id) == "sent" }, 15*time.Second, 50*time.Millisecond)

		// The email that left holds the key.
		status, replayed := send(t, recipient, externalID, tag)
		require.Equal(t, http.StatusOK, status)
		assert.Equal(t, id, replayed)

		nothingWaits(t)
		count, err := testutil.CountMailpitMessagesBySubject(t, "extid-"+run+" "+tag)
		require.NoError(t, err)
		assert.Equal(t, 1, count, "one email delivered")
		assert.Equal(t, "failed:provider_refused", statusOf(failedID), "the history keeps the refusal")
		total, _ := historyRows(t, recipient)
		assert.Equal(t, 2, total)
	})

	// "" is no key: two sends with it are two messages, both sent, stored without a key.
	t.Run("two sends with an empty external_id both send", func(t *testing.T) {
		recipient := fmt.Sprintf("extid-empty-%s@example.com", run)
		tag := "empty"

		status, first := send(t, recipient, "", tag)
		require.Equal(t, http.StatusOK, status)
		status, second := send(t, recipient, "", tag)
		require.Equal(t, http.StatusOK, status)
		assert.NotEqual(t, first, second)

		total, keyed := historyRows(t, recipient)
		assert.Equal(t, 2, total, "two messages written")
		assert.Equal(t, 0, keyed, "neither carries a key")

		nothingWaits(t)
		count, err := testutil.CountMailpitMessagesBySubject(t, "extid-"+run+" "+tag)
		require.NoError(t, err)
		assert.Equal(t, 2, count, "both emails delivered")
	})
}
