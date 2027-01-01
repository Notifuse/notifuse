package integration

import (
	"context"
	"database/sql"
	"encoding/json"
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

// TestBroadcastAudienceStatusesAsDelivered sends real broadcasts, created through the API,
// to a list holding an active contact, an unsubscribed one, and an active one at an address
// blocked for each cause, and reads from Mailpit who received them. A create body that leaves
// exclude_unsubscribed out reads as true. A broadcast that keeps the unsubscribed contacts is a
// notice every member must receive: only a hard bounce stops it, and its emails carry no
// List-Unsubscribe headers. A blocked contact stays in the audience, and the message history
// says why no email left for them.
//
// Requirements: SEND-031, SEND-033, SEND-081.
func TestBroadcastAudienceStatusesAsDelivered(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	suite := testutil.NewIntegrationTestSuite(t, func(cfg *config.Config) testutil.AppInterface {
		return app.NewApp(cfg)
	})
	defer suite.Cleanup()

	// Broadcasts are sent by the background workers, which the harness only runs on request.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	require.NoError(t, suite.ServerManager.StartBackgroundWorkers(ctx))

	client := suite.APIClient
	factory := suite.DataFactory

	user, err := factory.CreateUser()
	require.NoError(t, err)
	workspace, err := factory.CreateWorkspace()
	require.NoError(t, err)
	require.NoError(t, factory.AddUserToWorkspace(user.ID, workspace.ID, "owner"))
	_, err = factory.SetupWorkspaceWithSMTPProvider(workspace.ID)
	require.NoError(t, err)
	require.NoError(t, client.Login(user.Email, "password"))
	client.SetWorkspaceID(workspace.ID)

	db, err := factory.GetWorkspaceDB(workspace.ID)
	require.NoError(t, err)
	list, err := factory.CreateList(workspace.ID)
	require.NoError(t, err)

	tag := uuid.New().String()[:8]
	newMember := func(name string, status domain.ContactListStatus) string {
		email := fmt.Sprintf("audience-%s-%s@example.com", name, tag)
		_, err := factory.CreateContact(workspace.ID, testutil.WithContactEmail(email))
		require.NoError(t, err)
		_, err = factory.CreateContactList(workspace.ID,
			testutil.WithContactListEmail(email),
			testutil.WithContactListListID(list.ID),
			testutil.WithContactListStatus(status))
		require.NoError(t, err)
		return email
	}
	active := newMember("active", domain.ContactListStatusActive)
	unsubscribed := newMember("unsubscribed", domain.ContactListStatusUnsubscribed)
	blocked := map[domain.SuppressionCause]string{}
	for _, cause := range []domain.SuppressionCause{domain.SuppressionCauseHardBounce, domain.SuppressionCauseComplaint, domain.SuppressionCauseSoftBounce} {
		blocked[cause] = newMember(string(cause), domain.ContactListStatusActive)
		blockAddressForCause(t, db, blocked[cause], cause)
	}

	// sendToList creates a broadcast through the API with the given audience body, sends it
	// now, and returns who Mailpit received it for, how many contacts it reports, what the
	// message history says of each, and the emails each recipient received.
	sendToList := func(t *testing.T, audience map[string]interface{}) (received map[string]bool, enqueued int, outcomes map[string]string, delivered map[string][]*testutil.MailpitMessage) {
		t.Helper()
		subject := "audience-statuses-" + uuid.New().String()[:8]
		template, err := factory.CreateTemplate(workspace.ID, testutil.WithTemplateSubject(subject))
		require.NoError(t, err)

		resp, err := client.CreateBroadcast(map[string]interface{}{
			"workspace_id": workspace.ID,
			"name":         subject,
			"audience":     audience,
			"test_settings": map[string]interface{}{
				"enabled":    false,
				"variations": []map[string]interface{}{{"template_id": template.ID}},
			},
		})
		require.NoError(t, err)
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		require.Equal(t, http.StatusCreated, resp.StatusCode, "create broadcast: %s", body)
		var created struct {
			Broadcast struct {
				ID string `json:"id"`
			} `json:"broadcast"`
		}
		require.NoError(t, json.Unmarshal(body, &created))

		resp, err = client.ScheduleBroadcast(map[string]interface{}{
			"workspace_id": workspace.ID,
			"id":           created.Broadcast.ID,
			"send_now":     true,
		})
		require.NoError(t, err)
		body, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode, "schedule broadcast: %s", body)

		_, err = testutil.WaitForBroadcastStatus(t, client, created.Broadcast.ID,
			[]string{"completed"}, 60*time.Second)
		require.NoError(t, err)

		resp, err = client.GetBroadcast(created.Broadcast.ID)
		require.NoError(t, err)
		body, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode, "get broadcast: %s", body)
		var got struct {
			Broadcast struct {
				EnqueuedCount int `json:"enqueued_count"`
			} `json:"broadcast"`
		}
		require.NoError(t, json.Unmarshal(body, &got))
		enqueued = got.Broadcast.EnqueuedCount

		// A broadcast is completed once each of its emails is sent or skipped. Once Mailpit
		// lists as many emails for this subject as the history says were sent, every one has
		// arrived, unless a recipient was mailed twice, which the check below reports. The wait
		// reads the list alone; each email's headers are then read once.
		outcomes = broadcastOutcomes(t, db, created.Broadcast.ID)
		sent := 0
		for _, outcome := range outcomes {
			if outcome == "sent" {
				sent++
			}
		}
		testutil.WaitForCondition(t, func() bool {
			listed, err := testutil.CountMailpitMessagesBySubject(t, subject)
			if err != nil {
				t.Logf("Listing the broadcast emails in Mailpit: %v", err)
				return false
			}
			return listed >= sent
		}, 30*time.Second, "waiting for the broadcast emails of "+subject)
		delivered, err = testutil.GetMailpitMessagesByRecipient(t, subject)
		require.NoError(t, err)

		received = make(map[string]bool, len(delivered))
		for email, msgs := range delivered {
			received[email] = true
			assert.Len(t, msgs, 1, "%s should receive the broadcast once", email)
		}
		return received, enqueued, outcomes, delivered
	}

	// assertListUnsubscribeHeaders checks both RFC 8058 headers on every delivered email.
	assertListUnsubscribeHeaders := func(t *testing.T, delivered map[string][]*testutil.MailpitMessage, want bool) {
		t.Helper()
		for email, msgs := range delivered {
			for _, msg := range msgs {
				if want {
					assert.NotEmpty(t, msg.Headers["List-Unsubscribe"], "%s: List-Unsubscribe", email)
					assert.Equal(t, []string{"List-Unsubscribe=One-Click"}, msg.Headers["List-Unsubscribe-Post"],
						"%s: List-Unsubscribe-Post", email)
				} else {
					assert.Empty(t, msg.Headers["List-Unsubscribe"], "%s: List-Unsubscribe", email)
					assert.Empty(t, msg.Headers["List-Unsubscribe-Post"], "%s: List-Unsubscribe-Post", email)
				}
			}
		}
	}

	for name, audience := range map[string]map[string]interface{}{
		"exclude_unsubscribed omitted": {"list": list.ID},
		"exclude_unsubscribed true":    {"list": list.ID, "exclude_unsubscribed": true},
	} {
		t.Run(name+": neither unsubscribed contacts nor blocked addresses, with List-Unsubscribe", func(t *testing.T) {
			received, enqueued, outcomes, delivered := sendToList(t, audience)

			assert.Equal(t, map[string]bool{active: true}, received)
			assert.Equal(t, map[string]string{
				active: "sent",
				blocked[domain.SuppressionCauseHardBounce]: "skipped:hard_bounce",
				blocked[domain.SuppressionCauseComplaint]:  "skipped:complaint",
				blocked[domain.SuppressionCauseSoftBounce]: "skipped:soft_bounce_block",
			}, outcomes)
			assert.Equal(t, len(outcomes), enqueued)
			assertListUnsubscribeHeaders(t, delivered, true)
		})
	}

	t.Run("exclude_unsubscribed false: everyone but a hard bounce, no List-Unsubscribe", func(t *testing.T) {
		received, enqueued, outcomes, delivered := sendToList(t, map[string]interface{}{"list": list.ID, "exclude_unsubscribed": false})

		assert.Equal(t, map[string]bool{
			active:       true,
			unsubscribed: true,
			blocked[domain.SuppressionCauseComplaint]:  true,
			blocked[domain.SuppressionCauseSoftBounce]: true,
		}, received)
		assert.Equal(t, "skipped:hard_bounce", outcomes[blocked[domain.SuppressionCauseHardBounce]])
		assert.Len(t, outcomes, len(received)+1)
		assert.Equal(t, len(outcomes), enqueued)
		assertListUnsubscribeHeaders(t, delivered, false)
	})
}

// blockAddressForCause blocks an address, as what a provider reports about it does.
func blockAddressForCause(t *testing.T, db *sql.DB, address string, cause domain.SuppressionCause) {
	t.Helper()
	_, err := db.ExecContext(context.Background(), `INSERT INTO suppressions (address_hash, cause, active, suppressed_at, origin)
		VALUES (contact_opt_out_hash($1), $2, true, NOW(), 'provider_webhook')`, address, string(cause))
	require.NoError(t, err)
}

// blockingCauses returns why an address receives no more emails, or "" when nothing blocks it.
func blockingCauses(t *testing.T, db *sql.DB, address string) string {
	t.Helper()
	var causes string
	require.NoError(t, db.QueryRowContext(context.Background(), `SELECT COALESCE(string_agg(cause, ',' ORDER BY cause), '') FROM suppressions
		WHERE address_hash = contact_opt_out_hash($1) AND active`, address).Scan(&causes))
	return causes
}

// broadcastOutcomes returns what became of the email of each contact of a broadcast: its status
// in the message history, and why it was not sent.
func broadcastOutcomes(t *testing.T, db *sql.DB, broadcastID string) map[string]string {
	t.Helper()
	rows, err := db.QueryContext(context.Background(), `SELECT contact_email, status || COALESCE(':' || cause, '')
		FROM message_history WHERE broadcast_id = $1`, broadcastID)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	outcomes := map[string]string{}
	for rows.Next() {
		var email, outcome string
		require.NoError(t, rows.Scan(&email, &outcome))
		require.NotContains(t, outcomes, email, "one email to each contact")
		outcomes[email] = outcome
	}
	require.NoError(t, rows.Err())
	return outcomes
}

// commercialEmailOutcomes sends a commercial broadcast to a list, and returns what became of the
// email of each contact it was for. Whoever unsubscribed from the list is not in it. The
// background workers must run, and the provider of the workspace must take emails fast.
func commercialEmailOutcomes(t *testing.T, client *testutil.APIClient, factory *testutil.TestDataFactory, workspaceID, listID string) map[string]string {
	t.Helper()
	template, err := factory.CreateTemplate(workspaceID)
	require.NoError(t, err)
	broadcast, err := factory.CreateBroadcast(workspaceID,
		testutil.WithBroadcastAudience(domain.AudienceSettings{List: listID, ExcludeUnsubscribed: true}),
		func(b *domain.Broadcast) {
			b.TestSettings = domain.BroadcastTestSettings{Variations: []domain.BroadcastVariation{{VariationName: "A", TemplateID: template.ID}}}
		})
	require.NoError(t, err)
	resp, err := client.ScheduleBroadcast(map[string]interface{}{"workspace_id": workspaceID, "id": broadcast.ID, "send_now": true})
	require.NoError(t, err)
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode, "schedule broadcast: %s", body)
	_, err = testutil.WaitForBroadcastStatus(t, client, broadcast.ID, []string{"completed"}, 60*time.Second)
	require.NoError(t, err)
	db, err := factory.GetWorkspaceDB(workspaceID)
	require.NoError(t, err)
	return broadcastOutcomes(t, db, broadcast.ID)
}

// withFastProvider lets the test provider take the emails of many contacts at once.
func withFastProvider(i *domain.Integration) { i.EmailProvider.RateLimitPerMinute = 6000 }
