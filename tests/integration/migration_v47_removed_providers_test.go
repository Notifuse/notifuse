//go:build integration

package integration

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An upgrade does not stop for a provider that Notifuse no longer supports: it deletes the integration,
// and leaves the role without one.
func TestUpgradeDeletesTheIntegrationsOfRemovedProviders(t *testing.T) {
	system := newV46Installation(t)
	const mailjet = `{"id": "mj", "name": "Mailjet", "type": "email", "email_provider": {"kind": "mailjet", "mailjet": {"encrypted_api_key": "x"}, "senders": [], "rate_limit_per_minute": 25}}`
	const sparkPost = `{"id": "sp", "name": "SparkPost", "type": "email", "email_provider": {"kind": "sparkpost", "senders": [], "rate_limit_per_minute": 25}}`
	const smtp = `{"id": "smtp", "name": "SMTP", "type": "email", "email_provider": {"kind": "smtp", "senders": [], "rate_limit_per_minute": 60}}`
	const assistant = `{"id": "ai", "name": "AI", "type": "llm"}`
	with := func(settings string, integrations any) string {
		id, _ := system.workspace(t)
		execSQL(t, system.db, `UPDATE workspaces SET settings = $2, integrations = $3 WHERE id = $1`, id, settings, integrations)
		return id
	}
	both := `{"timezone": "UTC", "marketing_email_provider_id": "smtp", "transactional_email_provider_id": "mj"}`
	oneRole := with(both, "["+smtp+","+mailjet+","+assistant+"]")
	bothRoles := with(`{"timezone": "UTC", "marketing_email_provider_id": "sp", "transactional_email_provider_id": "sp"}`, "["+sparkPost+"]")
	unused := with(`{"timezone": "UTC", "marketing_email_provider_id": "smtp", "transactional_email_provider_id": "smtp"}`, "["+mailjet+","+smtp+","+sparkPost+"]")
	unnamed := with(`{"timezone": "UTC", "marketing_email_provider_id": "smtp"}`, `[{"type": "email", "email_provider": {"kind": "mailjet"}}, `+smtp+"]")
	nothing := with(`{"timezone": "UTC"}`, nil)
	others := with(`{"timezone": "UTC", "marketing_email_provider_id": "smtp"}`, "["+smtp+"]")

	require.NoError(t, system.upgrade(context.Background()))

	is := func(id, settings, integrations string) {
		t.Helper()
		assert.Equal(t, 1, queryInt(t, system.db, `SELECT count(*) FROM workspaces WHERE id = $1 AND settings = $2::jsonb AND integrations IS NOT DISTINCT FROM nullif($3, '')::jsonb`, id, settings, integrations), id)
	}
	is(oneRole, `{"timezone": "UTC", "marketing_email_provider_id": "smtp"}`, "["+smtp+","+assistant+"]")
	is(bothRoles, `{"timezone": "UTC"}`, "[]")
	is(unused, `{"timezone": "UTC", "marketing_email_provider_id": "smtp", "transactional_email_provider_id": "smtp"}`, "["+smtp+"]")
	is(unnamed, `{"timezone": "UTC", "marketing_email_provider_id": "smtp"}`, "["+smtp+"]")
	is(nothing, `{"timezone": "UTC"}`, "")
	is(others, `{"timezone": "UTC", "marketing_email_provider_id": "smtp"}`, "["+smtp+"]")
}
