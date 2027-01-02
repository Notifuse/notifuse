package integration

import (
	"io"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/app"
	"github.com/Notifuse/notifuse/tests/testutil"
)

// The address of the instance is the whole instance's: an owner cannot give it to a
// workspace, and an instance administrator can.
//
// Requirements: DOMAIN-016.
func TestInstanceHostAsCustomDomainIsForAdministrators(t *testing.T) {
	testutil.SkipIfShort(t)

	suite := testutil.NewIntegrationTestSuiteWithLiveScheduler(t, func(cfg *config.Config) testutil.AppInterface { return app.NewApp(cfg) })
	defer suite.Cleanup()

	client := suite.APIClient
	factory := suite.DataFactory
	instanceURL := suite.ServerManager.GetURL()

	workspace, err := factory.CreateWorkspace()
	require.NoError(t, err)
	// Seeded with the address workspace-owner@example.com.
	require.NoError(t, factory.AddUserToWorkspace("550e8400-e29b-41d4-a716-446655440006", workspace.ID, "owner"))

	// Raw JSON, as an API client sends it: the settings it does not name keep their value.
	save := func(endpoint string) (int, string) {
		resp, err := client.Post("/api/workspaces.update", map[string]any{
			"id": workspace.ID, "name": workspace.Name,
			"settings": map[string]any{"timezone": "UTC", "default_language": "en", "languages": []string{"en"}, "custom_endpoint_url": endpoint},
		})
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp.StatusCode, string(body)
	}
	stored := func() string {
		current, err := factory.GetWorkspace(workspace.ID)
		require.NoError(t, err)
		if current.Settings.CustomEndpointURL == nil {
			return ""
		}
		return *current.Settings.CustomEndpointURL
	}

	require.NoError(t, client.Login("workspace-owner@example.com", "password"))
	client.SetWorkspaceID(workspace.ID)
	before := stored()
	status, body := save(instanceURL)
	assert.Equal(t, http.StatusBadRequest, status, body)
	assert.Contains(t, body, "only an instance administrator")
	assert.Equal(t, before, stored())

	require.NoError(t, client.Login("test@example.com", "password"))
	client.SetWorkspaceID(workspace.ID)
	status, body = save(instanceURL)
	require.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, instanceURL, stored())

	// The workspace has it now: its owner can still save the settings and edit the URL.
	require.NoError(t, client.Login("workspace-owner@example.com", "password"))
	client.SetWorkspaceID(workspace.ID)
	for _, endpoint := range []string{instanceURL, instanceURL + "/links"} {
		status, body = save(endpoint)
		assert.Equal(t, http.StatusOK, status, body)
		assert.Equal(t, endpoint, stored())
	}
}
