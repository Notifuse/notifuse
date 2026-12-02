package integration

import (
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/app"
	"github.com/Notifuse/notifuse/tests/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestWorkspaceLanguagesAcceptSlovakAndCzech saves a workspace's content languages through
// the API, as the console's language settings do: the whole settings object read back,
// changed and sent again. Slovak and Czech are saved and read back; a code that is not a
// content language is still refused.
func TestWorkspaceLanguagesAcceptSlovakAndCzech(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	suite := testutil.NewIntegrationTestSuite(t, func(cfg *config.Config) testutil.AppInterface {
		return app.NewApp(cfg)
	})
	defer suite.Cleanup()

	client := suite.APIClient
	factory := suite.DataFactory

	user, err := factory.CreateUser()
	require.NoError(t, err)
	workspace, err := factory.CreateWorkspace(testutil.WithWorkspaceDefaultLanguage("en", []string{"en"}))
	require.NoError(t, err)
	require.NoError(t, factory.AddUserToWorkspace(user.ID, workspace.ID, "owner"))
	require.NoError(t, client.Login(user.Email, "password"))

	readSettings := func(t *testing.T) map[string]interface{} {
		t.Helper()
		resp, err := client.GetWorkspace(workspace.ID)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
		var current struct {
			Workspace struct {
				Settings map[string]interface{} `json:"settings"`
			} `json:"workspace"`
		}
		require.NoError(t, json.Unmarshal(body, &current), string(body))
		return current.Workspace.Settings
	}

	saveLanguages := func(t *testing.T, defaultLanguage string, languages []string) (int, string) {
		t.Helper()
		settings := readSettings(t)
		settings["default_language"] = defaultLanguage
		settings["languages"] = languages
		resp, err := client.Post("/api/workspaces.update", map[string]interface{}{
			"id":       workspace.ID,
			"name":     workspace.Name,
			"settings": settings,
		})
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp.StatusCode, string(body)
	}

	t.Run("Slovak and Czech are saved and read back", func(t *testing.T) {
		status, body := saveLanguages(t, "sk", []string{"en", "sk", "cs"})
		require.Equal(t, http.StatusOK, status, body)

		settings := readSettings(t)
		assert.Equal(t, "sk", settings["default_language"])
		assert.ElementsMatch(t, []interface{}{"en", "sk", "cs"}, settings["languages"])
	})

	t.Run("a code that is not a content language is refused", func(t *testing.T) {
		status, body := saveLanguages(t, "en", []string{"en", "xx"})
		assert.Equal(t, http.StatusBadRequest, status, body)

		settings := readSettings(t)
		assert.ElementsMatch(t, []interface{}{"en", "sk", "cs"}, settings["languages"],
			"a refused update leaves the saved languages as they were")
	})
}
