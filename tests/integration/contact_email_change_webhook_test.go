//go:build integration
// +build integration

package integration

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/app"
	"github.com/Notifuse/notifuse/tests/testutil"
)

// A subscriber that files contacts under their address has to learn which address a
// contact left: the contact.updated payload of a change of email names it beside the
// contact, and the payload of any other change does not carry the key.
func TestContactUpdatedWebhookNamesTheAddressLeft(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	suite := testutil.NewIntegrationTestSuite(t, func(cfg *config.Config) testutil.AppInterface {
		return app.NewApp(cfg)
	})
	defer suite.Cleanup()

	factory := suite.DataFactory
	client := suite.APIClient

	user, err := factory.CreateUser()
	require.NoError(t, err)
	workspace, err := factory.CreateWorkspace()
	require.NoError(t, err)
	require.NoError(t, factory.AddUserToWorkspace(user.ID, workspace.ID, "owner"))
	require.NoError(t, client.Login(user.Email, "password"))
	client.SetWorkspaceID(workspace.ID)

	db, err := factory.GetWorkspaceDB(workspace.ID)
	require.NoError(t, err)
	ctx := context.Background()

	const before = "webhook.before@example.com"
	const after = "webhook.after@example.com"

	var contactID string
	require.NoError(t, db.QueryRowContext(ctx,
		`INSERT INTO contacts (email, first_name) VALUES ($1, 'Ada') RETURNING id`, before).Scan(&contactID))

	subscriptionID := createZapierSubscription(t, suite, workspace.ID, "Email change",
		"https://hooks.example.com/notifuse", []string{"contact.updated"}, nil, nil)

	upsert := func(contact map[string]interface{}) {
		t.Helper()
		resp, err := client.Post("/api/contacts.upsert", map[string]interface{}{
			"workspace_id": workspace.ID,
			"contact":      contact,
		})
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		body, err := client.ReadBody(resp)
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, resp.StatusCode, body)
	}

	// The delivery worker is not running under this harness, so the row the trigger
	// queues stays readable; it is removed before the next change.
	takeUpdated := func() map[string]interface{} {
		t.Helper()
		payload, ok := readZapierDeliveryPayloads(t, db, subscriptionID)["contact.updated"]
		require.True(t, ok, "no contact.updated delivery was queued")
		_, err := db.ExecContext(ctx, `DELETE FROM webhook_deliveries WHERE subscription_id = $1`, subscriptionID)
		require.NoError(t, err)
		return payload
	}

	upsert(map[string]interface{}{"id": contactID, "first_name": "Grace"})
	payload := takeUpdated()
	require.NotContains(t, payload, "previous_email", "a change that keeps the address names no previous one")
	contact, ok := payload["contact"].(map[string]interface{})
	require.True(t, ok)
	require.Equal(t, before, contact["email"])

	upsert(map[string]interface{}{"id": contactID, "email": after})
	payload = takeUpdated()
	require.Equal(t, before, payload["previous_email"], "the payload names the address the contact left")
	contact, ok = payload["contact"].(map[string]interface{})
	require.True(t, ok)
	require.Equal(t, contactID, contact["id"])
	require.Equal(t, after, contact["email"])
}
