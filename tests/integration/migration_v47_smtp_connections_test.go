//go:build integration

package integration

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Requirements: SEND-200.
func TestUpgradeCopiesTheSMTPConcurrencyToTheIntegrations(t *testing.T) {
	const smtp = `{"id": "%s", "type": "email", "email_provider": {"kind": "smtp", "smtp": {"host": "relay"%s}, "rate_limit_per_minute": 60}}`
	const others = `{"id": "ses", "type": "email", "email_provider": {"kind": "ses", "ses": {"region": "eu-west-1"}}}, {"id": "ai", "type": "llm"}, {"id": "bare", "type": "email", "email_provider": {"kind": "smtp"}}`
	for _, tt := range []struct {
		name         string
		former       int
		first, given string
	}{
		{"never set", 0, "", ""},
		{"set to the default", 1, "", ""},
		{"raised", 4, `, "max_connections": 4`, `, "max_connections": 2`},
		{"over the limit of the setting", 50, `, "max_connections": 25`, `, "max_connections": 2`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			system := newV46Installation(t)
			system.cfg.EmailQueue.FormerSMTPConcurrency = tt.former
			list := func(first, second string) string {
				return "[" + fmt.Sprintf(smtp, "a", first) + "," + others + "," + fmt.Sprintf(smtp, "b", second) + "]"
			}
			set := func(integrations any) string {
				id, _ := system.workspace(t)
				execSQL(t, system.db, `UPDATE workspaces SET settings = '{"timezone": "UTC"}', integrations = $2 WHERE id = $1`, id, integrations)
				return id
			}
			with, without := set(list("", tt.given)), set(nil)
			require.NoError(t, system.upgrade(context.Background()))
			assert.Equal(t, 1, queryInt(t, system.db, `SELECT count(*) FROM workspaces WHERE id = $1 AND integrations = $2::jsonb`, with, list(tt.first, tt.given)))
			assert.Equal(t, 1, queryInt(t, system.db, `SELECT count(*) FROM workspaces WHERE id = $1 AND integrations IS NULL`, without))
		})
	}
}
