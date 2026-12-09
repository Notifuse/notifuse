//go:build integration
// +build integration

package integration

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCompanyLabelsDuringWorkspaceUpdateKeepsLabels: the company custom field labels have one
// writer, workspaces.setCompanyCustomFieldLabels. A workspace saved from a copy read before the
// labels changed keeps them, and setting the labels leaves every other setting as it was.
func TestCompanyLabelsDuringWorkspaceUpdateKeepsLabels(t *testing.T) {
	suite := newCompanyAPISuite(t)
	h := newCompanyAPIHarness(t, suite)
	ctx := context.Background()
	repo := suite.ServerManager.GetApp().GetWorkspaceRepository()

	// A copy of the workspace read before the labels are set, with a contact label of its own.
	before, err := repo.GetByID(ctx, h.ws)
	require.NoError(t, err)
	before.Settings.CustomFieldLabels = map[string]string{"custom_string_1": "Contact label"}
	require.NoError(t, repo.Update(ctx, before))
	stale, err := repo.GetByID(ctx, h.ws)
	require.NoError(t, err)

	code, body := h.post("/api/workspaces.setCompanyCustomFieldLabels", map[string]any{
		"company_custom_field_labels": map[string]string{"custom_string_1": "Sector", "custom_number_1": "Headcount"},
	})
	require.Equal(t, http.StatusOK, code, body)

	after, err := repo.GetByID(ctx, h.ws)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"custom_string_1": "Sector", "custom_number_1": "Headcount"}, after.Settings.CompanyCustomFieldLabels)
	assert.Equal(t, map[string]string{"custom_string_1": "Contact label"}, after.Settings.CustomFieldLabels, "the contact labels are untouched")
	assert.Equal(t, stale.Settings.Timezone, after.Settings.Timezone)

	// The stale copy, saved now, has no company labels and must not erase them.
	require.Nil(t, stale.Settings.CompanyCustomFieldLabels)
	stale.Settings.CustomFieldLabels = map[string]string{"custom_string_1": "Renamed"}
	require.NoError(t, repo.Update(ctx, stale))
	after, err = repo.GetByID(ctx, h.ws)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"custom_string_1": "Sector", "custom_number_1": "Headcount"}, after.Settings.CompanyCustomFieldLabels)
	assert.Equal(t, map[string]string{"custom_string_1": "Renamed"}, after.Settings.CustomFieldLabels, "the update itself went through")

	// A copy carrying other company labels does not write them either.
	stale.Settings.CompanyCustomFieldLabels = map[string]string{"custom_string_1": "Overwritten"}
	require.NoError(t, repo.Update(ctx, stale))
	after, err = repo.GetByID(ctx, h.ws)
	require.NoError(t, err)
	assert.Equal(t, "Sector", after.Settings.CompanyCustomFieldLabels["custom_string_1"])

	// An invalid field name is refused, and nothing changes.
	code, body = h.post("/api/workspaces.setCompanyCustomFieldLabels", map[string]any{
		"company_custom_field_labels": map[string]string{"nope": "x"},
	})
	assert.Equal(t, http.StatusBadRequest, code, body)

	// An empty map removes the key, and the update that follows does not bring it back.
	code, body = h.post("/api/workspaces.setCompanyCustomFieldLabels", map[string]any{"company_custom_field_labels": map[string]string{}})
	require.Equal(t, http.StatusOK, code, body)
	require.NoError(t, repo.Update(ctx, stale))
	var present bool
	require.NoError(t, suite.ServerManager.GetApp().GetDB().QueryRowContext(ctx,
		`SELECT settings ? 'company_custom_field_labels' FROM workspaces WHERE id = $1`, h.ws).Scan(&present))
	assert.False(t, present)
	after, err = repo.GetByID(ctx, h.ws)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"custom_string_1": "Renamed"}, after.Settings.CustomFieldLabels)
}
