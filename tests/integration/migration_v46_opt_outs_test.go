//go:build integration
// +build integration

package integration

import (
	"context"
	"testing"

	"github.com/Notifuse/notifuse/tests/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The list rows of an address no contact holds are deleted by the conversion. The opt-outs
// among them are kept as hashes, merged with those already there.
func TestV46ConversionKeepsTheOptOutsOfNobody(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	suite := testutil.NewIntegrationTestSuite(t, appFactory)
	defer func() { suite.Cleanup() }()
	ctx := context.Background()
	workspace, db := newV45Workspace(t, suite)

	_, err := db.ExecContext(ctx, `INSERT INTO lists (id, name) VALUES ('news', 'News'), ('promo', 'Promo')`)
	require.NoError(t, err)
	// Two contacts that differ by their case alone: a third spelling is nobody's.
	_, err = db.ExecContext(ctx, `INSERT INTO contacts (email) VALUES ('ada@example.test'), ('twin@example.test'), ('Twin@example.test')`)
	require.NoError(t, err)

	seedWithoutTriggers(t, db,
		`INSERT INTO contact_lists (email, list_id, status, created_at, updated_at, deleted_at) VALUES
			('ada@example.test',        'news',  'unsubscribed', '2026-01-01', '2026-01-01', NULL),
			('active@example.test',     'news',  'active',       '2026-01-01', '2026-01-01', NULL),
			('pending@example.test',    'news',  'pending',      '2026-01-01', '2026-01-01', NULL),
			('unsub@example.test',      'news',  'unsubscribed', '2026-01-01', '2026-01-02', NULL),
			('bounce@example.test',     'news',  'bounced',      '2026-01-01', '2026-01-02', '2026-01-03'),
			('complaint@example.test',  'news',  'complained',   '2026-01-01', '2026-01-02', NULL),
			('two-lists@example.test',  'news',  'unsubscribed', '2026-01-01', '2026-01-02', NULL),
			('two-lists@example.test',  'promo', 'bounced',      '2026-01-01', '2026-01-04', NULL),
			-- An old complaint, and a recent unsubscribe under another spelling, removed.
			('Spelled@example.test',    'news',  'complained',   '2026-01-01', '2026-01-02', NULL),
			('spelled@example.test',    'news',  'unsubscribed', '2026-01-01', '2026-06-01', '2026-06-02'),
			('Dated@example.test',      'news',  'unsubscribed', '2026-01-01', '2026-02-01', NULL),
			('dated@example.test',      'news',  'unsubscribed', '2026-01-01', '2026-03-01', NULL),
			('TWIN@example.test',       'news',  'unsubscribed', '2026-01-01', '2026-01-02', NULL),
			('stronger@example.test',   'news',  'unsubscribed', '2026-01-01', '2026-06-01', NULL),
			('weaker@example.test',     'news',  'complained',   '2026-01-01', '2026-01-02', NULL),
			('same@example.test',       'news',  'bounced',      '2026-01-01', '2026-01-02', NULL),
			('removed@example.test',    'news',  'unsubscribed', '2026-01-01', '2026-01-01', '2026-01-02')`,
		`INSERT INTO contact_opt_out_hashes (email_hash, list_id, status, removed, opted_out_at, recorded_at, source) VALUES
			(contact_opt_out_hash('stronger@example.test'), 'news',  'complained',   false, '2026-01-01', '2026-01-05', 'delete'),
			(contact_opt_out_hash('weaker@example.test'),   'news',  'unsubscribed', true,  '2026-06-01', '2026-01-05', 'delete'),
			(contact_opt_out_hash('same@example.test'),     'news',  'bounced',      false, '2026-01-02', '2026-01-05', 'retention'),
			(contact_opt_out_hash('removed@example.test'),  'news',  'complained',   false, '2026-01-01', '2026-01-05', 'delete'),
			(contact_opt_out_hash('unsub@example.test'),    'promo', 'bounced',      false, '2026-01-01', '2026-01-05', 'delete')`,
		// Queued for nobody, in every status, and history.
		`INSERT INTO email_queue (id, status, source_type, source_id, integration_id, provider_kind, contact_email, message_id, template_id, payload)
			SELECT 'q-' || s || '-' || who, s, 'automation', 'a', 'int', 'smtp', who || '@example.test', 'm-' || s || who, 'tpl', '{}'
			FROM unnest(ARRAY['pending', 'processing', 'paused', 'failed', 'sent']) s, unnest(ARRAY['ada', 'ADA', 'nobody']) who`,
		`INSERT INTO message_history (id, contact_email, template_id, template_version, channel, message_data, sent_at, created_at, updated_at)
			VALUES ('m-failednobody', 'nobody@example.test', 'tpl', 1, 'email', '{"kept": true}', NOW(), NOW(), NOW())`,
	)

	require.NoError(t, runV46Workspace(t, db, workspace))

	hash := func(address, list string) string {
		return queryString(t, db, `SELECT COALESCE((SELECT concat_ws(' ', status, removed, (opted_out_at AT TIME ZONE 'UTC')::date, source, recorded_at > '2026-02-01')
			FROM contact_opt_out_hashes WHERE email_hash = contact_opt_out_hash($1) AND list_id = $2), '')`, address, list)
	}
	for _, want := range []struct{ address, list, hash string }{
		{"active@example.test", "news", ""},
		{"pending@example.test", "news", ""},
		{"ada@example.test", "news", ""}, // her row follows her
		{"unsub@example.test", "news", "unsubscribed f 2026-01-02 migration t"},
		{"unsub@example.test", "promo", "bounced f 2026-01-01 delete f"}, // another list
		{"bounce@example.test", "news", "bounced t 2026-01-02 migration t"},
		{"complaint@example.test", "news", "complained f 2026-01-02 migration t"},
		{"two-lists@example.test", "news", "unsubscribed f 2026-01-02 migration t"},
		{"two-lists@example.test", "promo", "bounced f 2026-01-04 migration t"},
		{"spelled@example.test", "news", "complained t 2026-01-02 migration t"},
		{"dated@example.test", "news", "unsubscribed f 2026-03-01 migration t"},
		{"twin@example.test", "news", "unsubscribed f 2026-01-02 migration t"},
		{"stronger@example.test", "news", "complained f 2026-01-01 delete f"}, // nothing changes: its dates stay
		{"weaker@example.test", "news", "complained t 2026-01-02 migration t"},
		{"same@example.test", "news", "bounced f 2026-01-02 retention f"},
		{"removed@example.test", "news", "complained t 2026-01-01 migration t"},
	} {
		assert.Equal(t, want.hash, hash(want.address, want.list), "%s on %s", want.address, want.list)
	}
	assert.Equal(t, []string{"ada@example.test news unsubscribed"}, queryStrings(t, db,
		`SELECT c.email || ' ' || cl.list_id || ' ' || cl.status FROM contact_lists cl JOIN contacts c ON c.id = cl.contact_id`))

	t.Run("a contact created at the address later gets its opt-out back", func(t *testing.T) {
		_, err := db.ExecContext(ctx, `INSERT INTO contacts (email) VALUES ('spelled@example.test')`)
		require.NoError(t, err)
		assert.Equal(t, "complained true", queryString(t, db, `SELECT cl.status || ' ' || (cl.deleted_at IS NOT NULL)
			FROM contact_lists cl JOIN contacts c ON c.id = cl.contact_id WHERE c.email = 'spelled@example.test'`))
	})

	t.Run("the queued emails of nobody are gone in every status, their history stays", func(t *testing.T) {
		assert.Equal(t, []string{"q-failed-ada", "q-paused-ada", "q-pending-ada", "q-processing-ada", "q-sent-ada"},
			queryStrings(t, db, `SELECT id FROM email_queue ORDER BY id COLLATE "C"`))
		assert.Equal(t, 1, queryInt(t, db, `SELECT count(*) FROM message_history WHERE id = 'm-failednobody' AND message_data ? 'kept'`))
	})
}
