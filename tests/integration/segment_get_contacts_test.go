package integration

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/lithammer/shortuuid/v4"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/app"
	"github.com/Notifuse/notifuse/tests/testutil"
)

// TestSegmentGetContactsExecutes exercises the /api/segments.contacts endpoint end-to-end.
// GetSegmentContacts hand-wrote `ORDER BY created_at`, but contact_segments has no
// created_at column (its timestamps are matched_at / computed_at), so the query raised
// "column created_at does not exist" and the endpoint returned 500 for every real
// workspace. The service unit test mocked the DB connection to an error, so the bad SQL
// never executed. This test seeds real rows and asserts a 200 with matched_at ordering.
func TestSegmentGetContactsExecutes(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	suite := testutil.NewIntegrationTestSuite(t, func(cfg *config.Config) testutil.AppInterface {
		return app.NewApp(cfg)
	})
	defer suite.Cleanup()

	factory := suite.DataFactory
	client := suite.APIClient

	workspace, err := factory.CreateWorkspace()
	require.NoError(t, err)
	workspaceID := workspace.ID

	user, err := factory.CreateUser()
	require.NoError(t, err)
	require.NoError(t, factory.AddUserToWorkspace(user.ID, workspaceID, "owner"))
	require.NoError(t, client.Login(user.Email, "password"))
	client.SetWorkspaceID(workspaceID)

	workspaceDB, err := factory.GetWorkspaceDB(workspaceID)
	require.NoError(t, err)
	ctx := context.Background()

	// Two contacts, members with distinct matched_at values to assert ordering (newest first).
	recent, err := factory.CreateContact(workspaceID, testutil.WithContactEmail("recent@seg.com"))
	require.NoError(t, err)
	older, err := factory.CreateContact(workspaceID, testutil.WithContactEmail("older@seg.com"))
	require.NoError(t, err)

	segmentID := shortuuid.New()
	_, err = workspaceDB.ExecContext(ctx,
		`INSERT INTO contact_segments (contact_id, segment_id, version, matched_at)
		 SELECT id, $1, 1, CASE WHEN email = $2 THEN NOW() ELSE NOW() - INTERVAL '1 hour' END
		 FROM contacts WHERE email IN ($2, $3)`,
		segmentID, recent.Email, older.Email)
	require.NoError(t, err)

	var recentID, olderID string
	require.NoError(t, workspaceDB.QueryRowContext(ctx, `SELECT id::text FROM contacts WHERE email = $1`, recent.Email).Scan(&recentID))
	require.NoError(t, workspaceDB.QueryRowContext(ctx, `SELECT id::text FROM contacts WHERE email = $1`, older.Email).Scan(&olderID))

	members := func(t *testing.T) (contactIDs, emails []string) {
		t.Helper()
		resp, err := client.Get("/api/segments.contacts", map[string]string{
			"workspace_id": workspaceID,
			"segment_id":   segmentID,
			"limit":        "50",
		})
		require.NoError(t, err)
		defer resp.Body.Close()

		// Before the fix this endpoint returned 500 (invalid ORDER BY column).
		require.Equal(t, http.StatusOK, resp.StatusCode, "segments.contacts must not 500")

		var body struct {
			ContactIDs []string `json:"contact_ids"`
			Emails     []string `json:"emails"`
		}
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&body))
		return body.ContactIDs, body.Emails
	}

	contactIDs, emails := members(t)
	require.Equal(t, []string{"recent@seg.com", "older@seg.com"}, emails,
		"members should be returned newest-matched first")
	require.Equal(t, []string{recentID, olderID}, contactIDs, "each member comes with its id, in the same order")

	// A member that changes its email stays a member: the listing gives its new address, under
	// the same id.
	_, err = workspaceDB.ExecContext(ctx, `UPDATE contacts SET email = $1 WHERE id = $2::uuid`, "renamed@seg.com", recentID)
	require.NoError(t, err)

	contactIDs, emails = members(t)
	require.Equal(t, []string{"renamed@seg.com", "older@seg.com"}, emails)
	require.Equal(t, []string{recentID, olderID}, contactIDs)
}
