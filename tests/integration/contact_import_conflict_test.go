//go:build integration
// +build integration

package integration

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A row of contacts.import whose identifiers designate two contacts is the error of that row
// alone: the error names both contacts, neither of them is changed nor subscribed, and the
// valid rows around it are applied in the order of the file.
func TestContactImportRowsThatDesignateTwoContactsChangeNeither(t *testing.T) {
	f := newContactIdentityFixture(t)

	ann, bea := f.email("ann"), f.email("bea")
	annExternalID, beaExternalID := "ann-"+f.run, "bea-"+f.run
	annID := f.created(fmt.Sprintf(`{"email": %q, "external_id": %q, "first_name": "Ann"}`, ann, annExternalID))
	beaID := f.created(fmt.Sprintf(`{"email": %q, "external_id": %q, "first_name": "Bea"}`, bea, beaExternalID))
	earlier, imported := f.list(), f.list()
	hourAgo := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)
	f.setRow(annID, earlier, "active", false, hourAgo)
	f.setRow(beaID, earlier, "unsubscribed", true, hourAgo)
	annRow, beaRow := f.contactRow(annID), f.contactRow(beaID)
	membershipRows := func(contactID string) string {
		t.Helper()
		var rows string
		require.NoError(t, f.db.QueryRow(`SELECT COALESCE(jsonb_agg(to_jsonb(cl) ORDER BY list_id), '[]'::jsonb)::text
			FROM contact_lists cl WHERE contact_id = $1::uuid`, contactID).Scan(&rows))
		return rows
	}
	annLists, beaLists := membershipRows(annID), membershipRows(beaID)

	first, second := f.email("first"), f.email("second")
	rows := fmt.Sprintf(`[
		{"email": %q, "first_name": "First"},
		{"id": %q, "email": %q, "first_name": "Mallory"},
		{"email": %q, "first_name": "Second"},
		{"email": %q, "external_id": %q, "last_name": "Mallory"},
		{"email": %q, "last_name": "Again"}
	]`, first, annID, bea, second, ann, beaExternalID, first)

	resp, err := f.client.PostRaw("/api/contacts.import",
		fmt.Sprintf(`{"workspace_id": %q, "contacts": %s, "subscribe_to_lists": [%q]}`, f.workspace.ID, rows, imported))
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equalf(t, http.StatusOK, resp.StatusCode, "contacts.import: %s", raw)
	var answer struct {
		Operations []struct {
			ContactID string `json:"contact_id"`
			Email     string `json:"email"`
			Action    string `json:"action"`
			Error     string `json:"error"`
		} `json:"operations"`
	}
	require.NoError(t, json.Unmarshal(raw, &answer), string(raw))
	operations := answer.Operations

	require.Len(t, operations, 5, string(raw))
	actions := make([]string, len(operations))
	for i, operation := range operations {
		actions[i] = operation.Action
	}
	assert.Equal(t, []string{"create", "error", "create", "error", "update"}, actions, "one operation per row, in the order of the file")
	for _, i := range []int{1, 3} {
		assert.Contains(t, operations[i].Error, fmt.Sprintf("index %d", i))
		assert.Contains(t, operations[i].Error, annID, "the error of row %d names the first contact", i)
		assert.Contains(t, operations[i].Error, beaID, "the error of row %d names the second contact", i)
	}

	t.Run("the two contacts are unchanged and subscribed to nothing more", func(t *testing.T) {
		assert.Equal(t, annRow, f.contactRow(annID))
		assert.Equal(t, beaRow, f.contactRow(beaID))
		assert.Equal(t, annLists, membershipRows(annID))
		assert.Equal(t, beaLists, membershipRows(beaID))
	})

	t.Run("the valid rows are applied in the order of the file", func(t *testing.T) {
		firstID := f.holderOf(first)
		require.NotEmpty(t, firstID)
		assert.Equal(t, firstID, operations[0].ContactID)
		assert.Equal(t, firstID, operations[4].ContactID, "the last row updates the contact the first row created")
		stored, _ := f.byID(firstID)
		assert.Equal(t, "First", stored.FirstName)
		var last string
		require.NoError(t, f.db.QueryRow(`SELECT coalesce(last_name, '') FROM contacts WHERE id = $1::uuid`, firstID).Scan(&last))
		assert.Equal(t, "Again", last)

		secondID := f.holderOf(second)
		require.NotEmpty(t, secondID)
		assert.Equal(t, secondID, operations[2].ContactID)
		stored, _ = f.byID(secondID)
		assert.Equal(t, "Second", stored.FirstName)

		for _, id := range []string{firstID, secondID} {
			assert.Equal(t, map[string]listRow{imported: {Status: "active"}}, f.listRows(id), "a valid row is subscribed")
		}
		assert.Equal(t, 2, f.memberships(imported), "only the valid rows are subscribed")
	})

	f.identifiersAreUnique()
}

// An external_id is released by giving it as null, through contacts.upsert: the contact that
// held it keeps everything else, and another contact can then take it, where before the
// release that was a conflict naming both contacts.
func TestContactUpsertReleasesAnExternalIDGivenAsNull(t *testing.T) {
	f := newContactIdentityFixture(t)

	ann, bea := f.email("ann"), f.email("bea")
	externalID := "shared-" + f.run
	annID := f.created(fmt.Sprintf(`{"email": %q, "external_id": %q, "first_name": "Ann"}`, ann, externalID))
	beaID := f.created(fmt.Sprintf(`{"email": %q, "first_name": "Bea"}`, bea))

	taken := f.upsert(fmt.Sprintf(`{"id": %q, "external_id": %q}`, beaID, externalID))
	require.Equalf(t, http.StatusConflict, taken.Status, "while another contact holds it: %s", taken.Raw)
	assert.Contains(t, taken.Error, annID)
	assert.Contains(t, taken.Error, beaID)

	released := f.upsert(fmt.Sprintf(`{"id": %q, "external_id": null}`, annID))
	require.Equalf(t, http.StatusOK, released.Status, "%s", released.Raw)
	assert.Equal(t, "update", released.Action)
	stored, _ := f.byID(annID)
	assert.Equal(t, storedContact{ID: annID, Email: ann, FirstName: "Ann"}, stored, "the external_id is gone, the rest is kept")
	var isNull bool
	require.NoError(t, f.db.QueryRow(`SELECT external_id IS NULL FROM contacts WHERE id = $1::uuid`, annID).Scan(&isNull))
	assert.True(t, isNull, "the external_id is stored as NULL")

	given := f.upsert(fmt.Sprintf(`{"id": %q, "external_id": %q}`, beaID, externalID))
	require.Equalf(t, http.StatusOK, given.Status, "%s", given.Raw)
	stored, _ = f.byID(beaID)
	assert.Equal(t, storedContact{ID: beaID, Email: bea, ExternalID: externalID, FirstName: "Bea"}, stored)
	stored, _ = f.byID(annID)
	assert.Equal(t, storedContact{ID: annID, Email: ann, FirstName: "Ann"}, stored)

	byExternalID := f.upsert(fmt.Sprintf(`{"external_id": %q, "last_name": "Taken"}`, externalID))
	require.Equalf(t, http.StatusOK, byExternalID.Status, "%s", byExternalID.Raw)
	assert.Equal(t, beaID, byExternalID.ContactID, "the external_id designates its new holder")

	f.identifiersAreUnique()
}
