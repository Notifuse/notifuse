package integration

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/app"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/migrations"
	"github.com/Notifuse/notifuse/tests/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// templateColumns is every column of the templates table: to_jsonb(NEW) puts one key per
// column in the payload, unset ones present and null.
var templateColumns = []string{
	"id", "name", "version", "channel", "email", "web", "category",
	"template_macro_id", "integration_id", "test_data", "settings", "translations",
	"created_at", "updated_at", "deleted_at",
}

type templateDelivery struct {
	EventType string
	Template  map[string]interface{}
}

// templateWebhookHarness holds a workspace with a signed-in owner, and reads the deliveries
// the templates trigger queued. The delivery worker does not run under this harness, so a
// queued row stays queued: the rows are the deliveries a subscriber would receive.
type templateWebhookHarness struct {
	t           *testing.T
	client      *testutil.APIClient
	factory     *testutil.TestDataFactory
	db          *sql.DB
	workspaceID string
}

func newTemplateWebhookHarness(t *testing.T, suite *testutil.IntegrationTestSuite) *templateWebhookHarness {
	t.Helper()
	user, err := suite.DataFactory.CreateUser()
	require.NoError(t, err)
	workspace, err := suite.DataFactory.CreateWorkspace()
	require.NoError(t, err)
	require.NoError(t, suite.DataFactory.AddUserToWorkspace(user.ID, workspace.ID, "owner"))
	require.NoError(t, suite.APIClient.Login(user.Email, "password"))
	suite.APIClient.SetWorkspaceID(workspace.ID)
	db, err := suite.DataFactory.GetWorkspaceDB(workspace.ID)
	require.NoError(t, err)
	return &templateWebhookHarness{t: t, client: suite.APIClient, factory: suite.DataFactory, db: db, workspaceID: workspace.ID}
}

func (h *templateWebhookHarness) exec(query string, args ...interface{}) {
	h.t.Helper()
	_, err := h.db.Exec(query, args...)
	require.NoError(h.t, err, "statement failed: %s", query)
}

func (h *templateWebhookHarness) subscribe(name string, eventTypes ...string) string {
	h.t.Helper()
	resp, err := h.client.Post("/api/webhookSubscriptions.create", map[string]interface{}{
		"workspace_id": h.workspaceID,
		"name":         name,
		"url":          "https://hooks.example.com/notifuse",
		"event_types":  eventTypes,
	})
	require.NoError(h.t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(h.t, http.StatusCreated, resp.StatusCode)
	var created struct {
		Subscription struct {
			ID string `json:"id"`
		} `json:"subscription"`
	}
	require.NoError(h.t, json.NewDecoder(resp.Body).Decode(&created))
	require.NotEmpty(h.t, created.Subscription.ID)
	return created.Subscription.ID
}

// deliveries returns the subscription's deliveries for templateID, oldest first.
func (h *templateWebhookHarness) deliveries(subscriptionID, templateID string) []templateDelivery {
	h.t.Helper()
	rows, err := h.db.Query(`
		SELECT event_type, payload FROM webhook_deliveries
		WHERE subscription_id = $1 AND payload->'template'->>'id' = $2
		ORDER BY created_at, (payload->'template'->>'version')::int`, subscriptionID, templateID)
	require.NoError(h.t, err)
	defer func() { _ = rows.Close() }()
	var out []templateDelivery
	for rows.Next() {
		var eventType string
		var raw []byte
		require.NoError(h.t, rows.Scan(&eventType, &raw))
		var payload struct {
			Template map[string]interface{} `json:"template"`
		}
		require.NoError(h.t, json.Unmarshal(raw, &payload))
		out = append(out, templateDelivery{EventType: eventType, Template: payload.Template})
	}
	require.NoError(h.t, rows.Err())
	return out
}

func (h *templateWebhookHarness) countAllDeliveries(subscriptionID string) int {
	h.t.Helper()
	var count int
	require.NoError(h.t, h.db.QueryRow(
		`SELECT count(*) FROM webhook_deliveries WHERE subscription_id = $1`, subscriptionID).Scan(&count))
	return count
}

func (h *templateWebhookHarness) post(endpoint string, body map[string]interface{}) {
	h.t.Helper()
	body["workspace_id"] = h.workspaceID
	resp, err := h.client.Post(endpoint, body)
	require.NoError(h.t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Less(h.t, resp.StatusCode, 300, "%s answered %d", endpoint, resp.StatusCode)
}

func templateAPIBody(id, name string) map[string]interface{} {
	mjml := "<mjml><mj-body><mj-section><mj-column><mj-text>Hi</mj-text></mj-column></mj-section></mj-body></mjml>"
	return map[string]interface{}{
		"id":       id,
		"name":     name,
		"channel":  "email",
		"category": "marketing",
		"email": map[string]interface{}{
			"editor_mode":      "code",
			"mjml_source":      mjml,
			"subject":          "Hello",
			"compiled_preview": mjml,
		},
	}
}

func tplEventTypes(ds []templateDelivery) []string {
	out := make([]string, len(ds))
	for i, d := range ds {
		out[i] = d.EventType
	}
	return out
}

func tplKeys(m map[string]interface{}) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// TestTemplateWebhookEventsThroughTheAPI follows a template through templates.create,
// templates.update and templates.delete and checks what each subscription receives.
func TestTemplateWebhookEventsThroughTheAPI(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	suite := testutil.NewIntegrationTestSuite(t, func(cfg *config.Config) testutil.AppInterface {
		return app.NewApp(cfg)
	})
	defer func() { suite.Cleanup() }()
	h := newTemplateWebhookHarness(t, suite)

	templates := h.subscribe("Templates", "template.created", "template.updated", "template.deleted")
	createdOnly := h.subscribe("Creations only", "template.created")
	contacts := h.subscribe("Contacts only", "contact.created")
	disabled := h.subscribe("Switched off", "template.created", "template.updated", "template.deleted")
	h.exec(`UPDATE webhook_subscriptions SET enabled = false WHERE id = $1`, disabled)

	id := fmt.Sprintf("tplhook%d", time.Now().UnixNano()%1_000_000_000)

	h.post("/api/templates.create", templateAPIBody(id, "Welcome"))

	got := h.deliveries(templates, id)
	require.Equal(t, []string{"template.created"}, tplEventTypes(got))
	created := got[0].Template
	assert.ElementsMatch(t, templateColumns, tplKeys(created), "one key per column, unset ones included")
	assert.Equal(t, id, created["id"])
	assert.Equal(t, "Welcome", created["name"])
	assert.EqualValues(t, 1, created["version"])
	assert.Nil(t, created["deleted_at"])
	assert.Nil(t, created["integration_id"])
	email, ok := created["email"].(map[string]interface{})
	require.True(t, ok, "the email column is a JSON object, not a string")
	assert.Equal(t, "Hello", email["subject"])

	h.post("/api/templates.update", templateAPIBody(id, "Welcome v2"))
	h.post("/api/templates.update", templateAPIBody(id, "Welcome v3"))

	got = h.deliveries(templates, id)
	require.Equal(t, []string{"template.created", "template.updated", "template.updated"}, tplEventTypes(got))
	assert.EqualValues(t, 2, got[1].Template["version"])
	assert.Equal(t, "Welcome v2", got[1].Template["name"])
	assert.EqualValues(t, 3, got[2].Template["version"])

	h.post("/api/templates.delete", map[string]interface{}{"id": id})

	got = h.deliveries(templates, id)
	require.Equal(t, []string{"template.created", "template.updated", "template.updated", "template.deleted"}, tplEventTypes(got),
		"a deletion touches every version and is reported once")
	deleted := got[3].Template
	assert.EqualValues(t, 3, deleted["version"], "the deletion is reported by the latest version")
	assert.Equal(t, "Welcome v3", deleted["name"])
	assert.NotNil(t, deleted["deleted_at"])

	assert.Equal(t, []string{"template.created"}, tplEventTypes(h.deliveries(createdOnly, id)),
		"a subscription receives only the template events it chose")
	assert.Equal(t, 0, h.countAllDeliveries(contacts), "a contact subscription receives no template event")
	assert.Equal(t, 0, h.countAllDeliveries(disabled), "a disabled subscription receives nothing")
}

// TestTemplateWebhookEventsFromOtherWriters covers the writes that do not go through the
// template service, and states set in SQL that the API does not produce.
func TestTemplateWebhookEventsFromOtherWriters(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	suite := testutil.NewIntegrationTestSuite(t, func(cfg *config.Config) testutil.AppInterface {
		return app.NewApp(cfg)
	})
	defer func() { suite.Cleanup() }()
	h := newTemplateWebhookHarness(t, suite)
	sub := h.subscribe("Templates", "template.created", "template.updated", "template.deleted")

	t.Run("a template the repository writes directly is reported", func(t *testing.T) {
		// The Supabase integration creates its templates through the repository.
		tpl, err := h.factory.CreateTemplate(h.workspaceID, func(tpl *domain.Template) {
			integration := "supabase-test"
			tpl.IntegrationID = &integration
		})
		require.NoError(t, err)
		got := h.deliveries(sub, tpl.ID)
		require.Equal(t, []string{"template.created"}, tplEventTypes(got))
		assert.Equal(t, "supabase-test", got[0].Template["integration_id"])

		require.NoError(t, h.factory.UpdateTemplate(h.workspaceID, tpl))
		assert.Equal(t, []string{"template.created", "template.updated"}, tplEventTypes(h.deliveries(sub, tpl.ID)))
	})

	t.Run("an update that does not set deleted_at reports nothing", func(t *testing.T) {
		tpl, err := h.factory.CreateTemplate(h.workspaceID)
		require.NoError(t, err)
		h.exec(`UPDATE templates SET name = 'Renamed in place', translations = '{}'::jsonb WHERE id = $1`, tpl.ID)
		assert.Equal(t, []string{"template.created"}, tplEventTypes(h.deliveries(sub, tpl.ID)))
	})

	t.Run("a deletion whose older versions were already deleted is reported once", func(t *testing.T) {
		tpl, err := h.factory.CreateTemplate(h.workspaceID)
		require.NoError(t, err)
		require.NoError(t, h.factory.UpdateTemplate(h.workspaceID, tpl))
		require.NoError(t, h.factory.UpdateTemplate(h.workspaceID, tpl))
		h.exec(`UPDATE templates SET deleted_at = NOW() WHERE id = $1 AND version < 3`, tpl.ID)
		// Versions 1 and 2 were deleted on their own: neither is the latest, so nothing yet.
		require.Equal(t, []string{"template.created", "template.updated", "template.updated"}, tplEventTypes(h.deliveries(sub, tpl.ID)))

		// The statement of templateRepository.DeleteTemplate.
		h.exec(`UPDATE templates SET deleted_at = NOW() WHERE id = $1 AND deleted_at IS NULL`, tpl.ID)
		got := h.deliveries(sub, tpl.ID)
		require.Equal(t, []string{"template.created", "template.updated", "template.updated", "template.deleted"}, tplEventTypes(got))
		assert.EqualValues(t, 3, got[3].Template["version"])

		// A second deletion matches no row and reports nothing.
		h.exec(`UPDATE templates SET deleted_at = NOW() WHERE id = $1 AND deleted_at IS NULL`, tpl.ID)
		assert.Len(t, h.deliveries(sub, tpl.ID), 4)
	})

	t.Run("a template with no subscription is saved without delivery", func(t *testing.T) {
		h.exec(`UPDATE webhook_subscriptions SET enabled = false`)
		defer h.exec(`UPDATE webhook_subscriptions SET enabled = true`)
		before := h.countAllDeliveries(sub)
		_, err := h.factory.CreateTemplate(h.workspaceID)
		require.NoError(t, err)
		assert.Equal(t, before, h.countAllDeliveries(sub))
	})
}

// TestTemplateWebhookMigrationOnAWorkspaceFromTheLastRelease runs v46 on a workspace as 45.x
// left it, without the trigger, the way the migration manager does: one transaction, and
// again on a workspace that already has it.
func TestTemplateWebhookMigrationOnAWorkspaceFromTheLastRelease(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	suite := testutil.NewIntegrationTestSuite(t, func(cfg *config.Config) testutil.AppInterface {
		return app.NewApp(cfg)
	})
	defer func() { suite.Cleanup() }()
	h := newTemplateWebhookHarness(t, suite)
	ctx := context.Background()

	// A workspace of 45.x: no template trigger, and templates already there.
	h.exec(`DROP TRIGGER IF EXISTS webhook_templates ON templates`)
	h.exec(`DROP FUNCTION IF EXISTS webhook_templates_trigger()`)
	sub := h.subscribe("Templates", "template.created", "template.updated", "template.deleted")
	before, err := h.factory.CreateTemplate(h.workspaceID)
	require.NoError(t, err)
	require.Empty(t, h.deliveries(sub, before.ID), "a 45.x workspace reports no template event")

	migration, ok := migrations.GetRegisteredMigration(46.0)
	require.True(t, ok)
	workspace := &domain.Workspace{ID: h.workspaceID}

	triggerCount := func() int {
		var n int
		require.NoError(t, h.db.QueryRow(
			`SELECT count(*) FROM pg_trigger WHERE tgrelid = 'templates'::regclass AND tgname = 'webhook_templates'`).Scan(&n))
		return n
	}

	for run := 1; run <= 2; run++ {
		tx, err := h.db.BeginTx(ctx, nil)
		require.NoError(t, err)
		require.NoError(t, migration.UpdateWorkspace(ctx, &config.Config{}, workspace, tx), "run %d", run)
		require.NoError(t, tx.Commit())
		require.Equal(t, 1, triggerCount(), "run %d leaves exactly one trigger", run)
	}

	// The template from before the migration is reported from its next save on.
	require.NoError(t, h.factory.UpdateTemplate(h.workspaceID, before))
	assert.Equal(t, []string{"template.updated"}, tplEventTypes(h.deliveries(sub, before.ID)))

	after, err := h.factory.CreateTemplate(h.workspaceID)
	require.NoError(t, err)
	assert.Equal(t, []string{"template.created"}, tplEventTypes(h.deliveries(sub, after.ID)),
		"one delivery per event, after two runs of the migration")

	// The migration restores the lock_timeout the transaction had.
	tx, err := h.db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	_, err = tx.ExecContext(ctx, `SET LOCAL lock_timeout = '42s'`)
	require.NoError(t, err)
	require.NoError(t, migration.UpdateWorkspace(ctx, &config.Config{}, workspace, tx))
	var timeout string
	require.NoError(t, tx.QueryRowContext(ctx, `SHOW lock_timeout`).Scan(&timeout))
	assert.Equal(t, "42s", timeout)
}
