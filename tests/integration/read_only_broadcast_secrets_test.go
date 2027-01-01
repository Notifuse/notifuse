//go:build integration
// +build integration

package integration

import (
	"fmt"
	"io"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/tests/testutil"
)

// A key that may only read broadcasts sees which headers a data feed sends, never their values,
// and a key with the write right still gets them back. Neither cancels an owner's invitation.
func TestReadOnlyKeyNeverGetsFeedHeaderValues(t *testing.T) {
	f := newContactIdentityFixture(t)
	list, err := f.factory.CreateList(f.workspace.ID)
	require.NoError(t, err)
	status, body := f.postAs(f.client, "/api/broadcasts.create", map[string]interface{}{
		"name":     "With feeds",
		"audience": map[string]interface{}{"list": list.ID},
		"data_feed": map[string]interface{}{
			"global_feed":    map[string]interface{}{"enabled": true, "url": "https://feed.example.com/all", "headers": []map[string]string{{"name": "Authorization", "value": "Bearer CANARY-GLOBAL"}}},
			"recipient_feed": map[string]interface{}{"enabled": true, "url": "https://feed.example.com/one", "headers": []map[string]string{{"name": "X-Shop-Key", "value": "CANARY-RECIPIENT"}}},
		},
	})
	require.Less(t, status, 300, body)
	var id string
	require.NoError(t, f.db.QueryRow(`SELECT id FROM broadcasts`).Scan(&id))

	read := func(client *testutil.APIClient, path string) string {
		resp, err := client.Get(fmt.Sprintf(path, f.workspace.ID))
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		raw, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, resp.StatusCode, string(raw))
		return string(raw)
	}
	reader := f.keyClient(domain.UserPermissions{domain.PermissionResourceBroadcasts: {Read: true}})
	writer := f.keyClient(domain.UserPermissions{domain.PermissionResourceBroadcasts: {Read: true, Write: true}})
	for _, path := range []string{"/api/broadcasts.get?workspace_id=%s&id=" + id, "/api/broadcasts.list?workspace_id=%s"} {
		seen := read(reader, path)
		assert.NotContains(t, seen, "CANARY", path)
		assert.Contains(t, seen, "Authorization", path)
		assert.Contains(t, seen, "X-Shop-Key", path)
		full := read(writer, path)
		assert.Contains(t, full, "CANARY-GLOBAL", path)
		assert.Contains(t, full, "CANARY-RECIPIENT", path)
	}

	status, body = f.postAs(f.client, "/api/workspaces.inviteMember", map[string]interface{}{
		"email":       f.email("invited"),
		"permissions": map[string]interface{}{"broadcasts": map[string]bool{"read": true, "write": true}},
	})
	require.Less(t, status, 300, body)
	var invitation string
	require.NoError(t, f.suite.DBManager.GetDB().QueryRow(`SELECT id FROM workspace_invitations WHERE workspace_id = $1`, f.workspace.ID).Scan(&invitation))
	status, body = f.postAs(writer, "/api/workspaces.deleteInvitation", map[string]interface{}{"invitation_id": invitation})
	assert.Equal(t, http.StatusForbidden, status, body)
	status, body = f.postAs(f.client, "/api/workspaces.deleteInvitation", map[string]interface{}{"invitation_id": invitation})
	assert.Equal(t, http.StatusOK, status, body)
}
