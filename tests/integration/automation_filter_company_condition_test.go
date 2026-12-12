//go:build integration
// +build integration

package integration

import (
	"io"
	"net/http"
	"testing"

	shortuuid "github.com/lithammer/shortuuid/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/app"
	"github.com/Notifuse/notifuse/tests/testutil"
)

// A Filter node whose company condition fails its own validation (here an exact domain that is
// not a domain) would fail for every contact that reaches it: automations.create and
// automations.update refuse it with the reason, and keep accepting a valid one.
func TestAutomationSaveRefusesFilterNodeWithInvalidCompanyCondition(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	suite := testutil.NewIntegrationTestSuite(t, func(cfg *config.Config) testutil.AppInterface { return app.NewApp(cfg) })
	defer suite.Cleanup()
	factory := suite.DataFactory
	client := suite.APIClient

	owner, err := factory.CreateUser()
	require.NoError(t, err)
	workspace, err := factory.CreateWorkspace()
	require.NoError(t, err)
	require.NoError(t, factory.AddUserToWorkspace(owner.ID, workspace.ID, "owner"))
	require.NoError(t, client.Login(owner.Email, "password"))
	client.SetWorkspaceID(workspace.ID)

	companyConditions := func(domain string) map[string]interface{} {
		return map[string]interface{}{
			"kind": "leaf",
			"leaf": map[string]interface{}{
				"source": "companies",
				"company": map[string]interface{}{
					"operator": "in", "scope": "any",
					"filters": []map[string]interface{}{{
						"field_name": "domain", "field_type": "string", "operator": "equals", "string_values": []string{domain},
					}},
				},
			},
		}
	}
	automation := func(id string, domain string) map[string]interface{} {
		triggerID, filterID := "trigger-"+id, "filter-"+id
		return map[string]interface{}{
			"workspace_id": workspace.ID,
			"automation": map[string]interface{}{
				"id": id, "workspace_id": workspace.ID, "name": "Filter " + id, "status": "draft",
				"trigger":      map[string]interface{}{"event_kind": "custom_event", "custom_event_name": "signup", "frequency": "once"},
				"root_node_id": triggerID,
				"nodes": []map[string]interface{}{
					{
						"id": triggerID, "automation_id": id, "type": "trigger",
						"config": map[string]interface{}{}, "next_node_id": filterID,
						"position": map[string]interface{}{"x": 0, "y": 0},
					},
					{
						"id": filterID, "automation_id": id, "type": "filter",
						"config":   map[string]interface{}{"conditions": companyConditions(domain), "continue_node_id": "", "exit_node_id": ""},
						"position": map[string]interface{}{"x": 0, "y": 150},
					},
				},
			},
		}
	}
	send := func(t *testing.T, call func(map[string]interface{}) (*http.Response, error), req map[string]interface{}) (int, string) {
		t.Helper()
		resp, err := call(req)
		require.NoError(t, err)
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return resp.StatusCode, string(body)
	}

	t.Run("create refuses an invalid domain, with the reason", func(t *testing.T) {
		status, body := send(t, client.CreateAutomation, automation(shortuuid.New(), "not a domain"))
		assert.Equal(t, http.StatusBadRequest, status, body)
		assert.Contains(t, body, "invalid company condition")
	})

	t.Run("create accepts a valid domain, and update then refuses an invalid one", func(t *testing.T) {
		id := shortuuid.New()
		status, body := send(t, client.CreateAutomation, automation(id, "acme.com"))
		require.Equal(t, http.StatusCreated, status, body)

		status, body = send(t, client.UpdateAutomation, automation(id, "-bad-.com"))
		assert.Equal(t, http.StatusBadRequest, status, body)
		assert.Contains(t, body, "invalid company condition")

		status, body = send(t, client.UpdateAutomation, automation(id, "globex.com"))
		assert.Equal(t, http.StatusOK, status, body)
	})

	// A node stored before the rule (a dev build) is refused, with its reason, by a rename that
	// keeps the stored nodes and by the activation: a request to fix, not a server failure.
	t.Run("a stored invalid condition is answered 400 by a rename without nodes and by activation", func(t *testing.T) {
		id := shortuuid.New()
		status, body := send(t, client.CreateAutomation, automation(id, "acme.com"))
		require.Equal(t, http.StatusCreated, status, body)
		db, err := factory.GetWorkspaceDB(workspace.ID)
		require.NoError(t, err)
		res, err := db.Exec(`UPDATE automations SET nodes = replace(nodes::text, 'acme.com', 'not a domain')::jsonb WHERE id = $1`, id)
		require.NoError(t, err)
		n, _ := res.RowsAffected()
		require.Equal(t, int64(1), n)

		rename := automation(id, "")
		delete(rename["automation"].(map[string]interface{}), "nodes")
		delete(rename["automation"].(map[string]interface{}), "root_node_id")
		rename["automation"].(map[string]interface{})["name"] = "Renamed " + id
		status, body = send(t, client.UpdateAutomation, rename)
		assert.Equal(t, http.StatusBadRequest, status, body)
		assert.Contains(t, body, "invalid company condition")

		status, body = send(t, client.ActivateAutomation, map[string]interface{}{"workspace_id": workspace.ID, "automation_id": id})
		assert.Equal(t, http.StatusBadRequest, status, body)
		assert.Contains(t, body, "invalid company condition")
	})
}
