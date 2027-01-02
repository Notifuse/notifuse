package integration

import (
	"context"
	"fmt"
	"io"
	"testing"
	"time"

	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/app"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/migrations"
	"github.com/Notifuse/notifuse/tests/testutil"
	"github.com/google/uuid"
	shortuuid "github.com/lithammer/shortuuid/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAutomationTriggerEvent sends a custom event through the API, as an application would
// when a cart is abandoned, and reads the automation email Mailpit received: it lists the
// cart's items, read by the template from {{ trigger_event }}.
//
// Until 44.0 an automation email received only the contact, the list and the automation's
// name, so a template could not show anything about the event that started the journey.
func TestAutomationTriggerEvent(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	suite := testutil.NewIntegrationTestSuite(t, func(cfg *config.Config) testutil.AppInterface {
		return app.NewApp(cfg)
	})
	defer suite.Cleanup()

	// The automation scheduler and the sending engine run in the background workers, which the
	// harness only starts on request.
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
	require.NoError(t, factory.SetWorkspaceCustomEndpointURL(workspace.ID, suite.ServerManager.GetURL()))

	list, err := factory.CreateList(workspace.ID)
	require.NoError(t, err)
	template, err := factory.CreateTemplate(workspace.ID, testutil.WithTemplateEmailContent(
		`{% if trigger_event.properties.items %}CART:{% for item in trigger_event.properties.items %}[{{ item.name }} x{{ item.quantity }}]{% endfor %}`+
			` FROM:{{ trigger_event.name }}/{{ trigger_event.external_id }}{% else %}NO-ITEMS{% endif %}`))
	require.NoError(t, err)

	automationID := shortuuid.New()
	eventName := "cart_abandoned_" + uuid.New().String()[:8]
	createActiveAutomation(t, client, workspace.ID, automationID, list.ID, eventName, template.ID)

	// member creates a contact on the automation's list.
	member := func(t *testing.T) string {
		t.Helper()
		email := fmt.Sprintf("cart-%s@example.com", uuid.New().String()[:8])
		_, err := factory.CreateContact(workspace.ID, testutil.WithContactEmail(email))
		require.NoError(t, err)
		_, err = factory.CreateContactList(workspace.ID,
			testutil.WithContactListEmail(email),
			testutil.WithContactListListID(list.ID),
			testutil.WithContactListStatus(domain.ContactListStatusActive))
		require.NoError(t, err)
		return email
	}

	// track posts the event the way an application does, as raw JSON.
	track := func(t *testing.T, email, externalID string, properties map[string]interface{}) {
		t.Helper()
		resp, err := client.Post("/api/customEvents.upsert", map[string]interface{}{
			"workspace_id": workspace.ID,
			"email":        email,
			"event_name":   eventName,
			"external_id":  externalID,
			"properties":   properties,
		})
		require.NoError(t, err)
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		require.Less(t, resp.StatusCode, 300, "customEvents.upsert: %s", body)
	}

	t.Run("the email lists the items of the event that started the journey", func(t *testing.T) {
		email := member(t)
		externalID := "cart-" + uuid.New().String()[:8]
		track(t, email, externalID, map[string]interface{}{
			"items": []map[string]interface{}{
				{"name": "Linen shirt", "quantity": 1},
				{"name": "Canvas tote bag", "quantity": 2},
			},
		})

		msg, err := testutil.WaitForMailpitMessageByRecipient(t, email, 30*time.Second)
		require.NoError(t, err, "the automation email should reach Mailpit")
		assert.Contains(t, msg.HTML, "CART:[Linen shirt x1][Canvas tote bag x2]")
		assert.Contains(t, msg.HTML, "FROM:"+eventName+"/"+externalID)
	})

	t.Run("an event without the properties the template reads still sends", func(t *testing.T) {
		email := member(t)
		track(t, email, "cart-"+uuid.New().String()[:8], map[string]interface{}{"total": 12})

		msg, err := testutil.WaitForMailpitMessageByRecipient(t, email, 30*time.Second)
		require.NoError(t, err, "the automation email should reach Mailpit")
		assert.Contains(t, msg.HTML, "NO-ITEMS")
		assert.NotContains(t, msg.HTML, "CART:")
	})

	// A workspace upgraded from before 44 has triggers whose body calls the four-argument
	// enrolment: they enrol without the event. The upgrade to 46 rebuilds every trigger with
	// the generator of this version, which passes it, and the upgrade to 47 keeps it that way.
	t.Run("a trigger installed before 44 passes the event once the upgrade rebuilds it", func(t *testing.T) {
		old, db := newV45Workspace(t, suite)
		require.NoError(t, factory.AddUserToWorkspace(user.ID, old.ID, "owner"))
		_, err := factory.SetupWorkspaceWithSMTPProvider(old.ID)
		require.NoError(t, err)
		require.NoError(t, factory.SetWorkspaceCustomEndpointURL(old.ID, suite.ServerManager.GetURL()))

		oldListID := "cart" + uuid.New().String()[:8]
		_, err = db.Exec(`INSERT INTO lists (id, name, description) VALUES ($1, $1, '')`, oldListID)
		require.NoError(t, err)
		oldAutomationID := shortuuid.New()
		oldEventName := "cart_abandoned_" + uuid.New().String()[:8]
		triggerNodeID, emailNodeID := shortuuid.New(), shortuuid.New()
		insertV45Automation(t, db, old.ID, oldAutomationID, oldListID,
			map[string]interface{}{"event_kind": "custom_event", "custom_event_name": oldEventName, "frequency": "every_time"},
			triggerNodeID, []map[string]interface{}{
				{"id": triggerNodeID, "automation_id": oldAutomationID, "type": "trigger", "config": map[string]interface{}{},
					"next_node_id": emailNodeID, "position": map[string]interface{}{"x": 0, "y": 0}},
				{"id": emailNodeID, "automation_id": oldAutomationID, "type": "email", "config": map[string]interface{}{"template_id": "pending"},
					"position": map[string]interface{}{"x": 0, "y": 100}},
			})
		// The body every trigger had before 44.0: no event, the four-argument call.
		installOldAutomationTrigger(t, db, oldAutomationID, "NEW.kind = 'custom_event."+oldEventName+"'",
			fmt.Sprintf(`PERFORM automation_enroll_contact('%s', NEW.email, '%s', 'every_time');`, oldAutomationID, triggerNodeID))

		// Before the upgrade, an event starts a journey that does not hold it.
		before := fmt.Sprintf("cart-before-%s@example.com", uuid.New().String()[:8])
		insertV45Contact(t, db, before)
		_, err = db.Exec(`INSERT INTO custom_events (event_name, external_id, email, properties, occurred_at)
			VALUES ($1, 'cart-before', $2, '{"items":[{"name":"Linen shirt","quantity":1}]}', NOW())`, oldEventName, before)
		require.NoError(t, err)
		assert.Equal(t, []string{"false"}, queryStrings(t, db,
			`SELECT (context ? 'trigger')::text FROM contact_automations WHERE automation_id = $1 AND contact_email = $2`,
			oldAutomationID, before), "a trigger from before 44 enrols without the event")
		_, err = db.Exec(`DELETE FROM contact_automations WHERE automation_id = $1`, oldAutomationID)
		require.NoError(t, err)

		require.NoError(t, runV46Workspace(t, db, old))
		sending := &migrations.V47Migration{}
		require.NoError(t, sending.CheckStart(ctx, suite.Config, suite.DBManager.GetDB()))
		tx, err := db.BeginTx(ctx, nil)
		require.NoError(t, err)
		defer func() { _ = tx.Rollback() }()
		require.NoError(t, sending.UpdateWorkspace(ctx, suite.Config, old, tx))
		require.NoError(t, tx.Commit())

		// The upgraded workspace runs this version: its template and its member are written
		// as this version writes them.
		oldTemplate, err := factory.CreateTemplate(old.ID, testutil.WithTemplateEmailContent(
			`{% if trigger_event.properties.items %}CART:{% for item in trigger_event.properties.items %}[{{ item.name }} x{{ item.quantity }}]{% endfor %}{% else %}NO-ITEMS{% endif %}`))
		require.NoError(t, err)
		_, err = db.Exec(`UPDATE automations SET nodes = replace(nodes::text, '"pending"', to_jsonb($2::text)::text)::jsonb WHERE id = $1`,
			oldAutomationID, oldTemplate.ID)
		require.NoError(t, err)

		after := fmt.Sprintf("cart-after-%s@example.com", uuid.New().String()[:8])
		_, err = factory.CreateContact(old.ID, testutil.WithContactEmail(after))
		require.NoError(t, err)
		_, err = factory.CreateContactList(old.ID, testutil.WithContactListEmail(after),
			testutil.WithContactListListID(oldListID), testutil.WithContactListStatus(domain.ContactListStatusActive))
		require.NoError(t, err)

		client.SetWorkspaceID(old.ID)
		defer client.SetWorkspaceID(workspace.ID)
		resp, err := client.Post("/api/customEvents.upsert", map[string]interface{}{
			"workspace_id": old.ID, "email": after, "event_name": oldEventName, "external_id": "cart-after",
			"properties": map[string]interface{}{"items": []map[string]interface{}{{"name": "Linen shirt", "quantity": 1}}},
		})
		require.NoError(t, err)
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		require.Less(t, resp.StatusCode, 300, "customEvents.upsert: %s", body)

		msg, err := testutil.WaitForMailpitMessageByRecipient(t, after, 30*time.Second)
		require.NoError(t, err)
		assert.Contains(t, msg.HTML, "CART:[Linen shirt x1]")
	})
}
