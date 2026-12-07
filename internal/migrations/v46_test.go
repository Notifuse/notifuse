package migrations

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/database/schema"
	"github.com/Notifuse/notifuse/internal/domain"
)

func TestV46Migration_Metadata(t *testing.T) {
	m := &V46Migration{}
	assert.Equal(t, 46.0, m.GetMajorVersion())
	assert.False(t, m.HasSystemUpdate())
	assert.True(t, m.HasWorkspaceUpdate())
	assert.False(t, m.ShouldRestartServer())
	assert.NoError(t, m.UpdateSystem(context.Background(), &config.Config{}, nil))
}

// The part runs only when contacts has no id yet, so a rerun takes no lock and rewrites
// nothing. It locks contacts, quiets the two triggers that would turn each rewritten
// external_id into a timeline entry and a contact.updated webhook, adds the id and moves the
// primary key to it, keeps email unique, then resolves the external_id duplicates and builds
// the unique index on it, in that order.
func TestV46ContactIDSQL(t *testing.T) {
	sql := v46ContactIDSQL

	steps := []string{
		"IF NOT EXISTS (SELECT 1 FROM pg_attribute WHERE attrelid = 'contacts'::regclass AND attname = 'id' AND NOT attisdropped) THEN",
		"LOCK TABLE contacts IN ACCESS EXCLUSIVE MODE;",
		"ALTER TABLE contacts DISABLE TRIGGER contact_changes_trigger;",
		"ALTER TABLE contacts DISABLE TRIGGER webhook_contacts;",
		"DROP INDEX IF EXISTS idx_contacts_external_id;",
		"ADD COLUMN id UUID NOT NULL DEFAULT gen_random_uuid()",
		"DROP CONSTRAINT contacts_pkey",
		"ADD CONSTRAINT contacts_pkey PRIMARY KEY (id)",
		"ADD CONSTRAINT " + schema.ContactsEmailKeyName + " UNIQUE (email);",
		"ALTER TABLE contacts ALTER COLUMN email SET NOT NULL;",
		"UPDATE contacts SET external_id = NULL WHERE external_id = ''",
		"ROW_NUMBER() OVER (PARTITION BY external_id ORDER BY db_updated_at DESC, db_created_at DESC, email)",
		schema.ContactsExternalIDIndex + ";",
		"ALTER TABLE contacts ENABLE TRIGGER webhook_contacts;",
		"ALTER TABLE contacts ENABLE TRIGGER contact_changes_trigger;",
	}
	last := -1
	for _, step := range steps {
		at := strings.Index(sql, step)
		require.GreaterOrEqual(t, at, 0, "missing: %s", step)
		assert.Greater(t, at, last, "out of order: %s", step)
		last = at
	}

	// The renamed keep their original first, the suffix last, within 255 characters; one
	// that would still collide takes the contact's id, which is unique.
	assert.Contains(t, sql, "left(original, 255 - length('#dup-' || position)) || '#dup-' || position")
	assert.Contains(t, sql, "left(original, 255 - 41) || '#dup-' || id::text")
	// Every contact whose external_id changes is queued for segment recomputation, since
	// the triggers that would queue it are off.
	assert.Equal(t, 2, strings.Count(sql, "INSERT INTO contact_segment_queue (email, queued_at)"))
	assert.NotContains(t, strings.ToUpper(sql), "DELETE")
	assert.NotContains(t, strings.ToUpper(sql), "CONCURRENTLY")
	assert.NotContains(t, strings.ToUpper(sql), "DISABLE TRIGGER USER")
}

// The timeouts are saved, lifted and bounded around the rewrite, then restored to the values
// the transaction had.
func TestContactIDWorkspaceV46Statements(t *testing.T) {
	assert.Equal(t, []string{
		`SELECT set_config('notifuse.v46_contact_id_statement_timeout', current_setting('statement_timeout'), true)`,
		`SELECT set_config('notifuse.v46_contact_id_lock_timeout', current_setting('lock_timeout'), true)`,
		`SET LOCAL statement_timeout = 0`,
		`SET LOCAL lock_timeout = '5s'`,
		v46ContactIDSQL,
		`SELECT set_config('lock_timeout', current_setting('notifuse.v46_contact_id_lock_timeout'), true)`,
		`SELECT set_config('statement_timeout', current_setting('notifuse.v46_contact_id_statement_timeout'), true)`,
	}, contactIDWorkspaceV46Statements())
}

func TestV46Migration_UpdateWorkspace(t *testing.T) {
	t.Run("runs every statement in order", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		for _, statement := range contactIDWorkspaceV46Statements() {
			mock.ExpectExec(regexp.QuoteMeta(statement)).WillReturnResult(sqlmock.NewResult(0, 0))
		}
		require.NoError(t, (&V46Migration{}).UpdateWorkspace(context.Background(), &config.Config{}, &domain.Workspace{ID: "ws1"}, db))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("stops at the first error", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		statements := contactIDWorkspaceV46Statements()
		for _, statement := range statements[:4] {
			mock.ExpectExec(regexp.QuoteMeta(statement)).WillReturnResult(sqlmock.NewResult(0, 0))
		}
		mock.ExpectExec(regexp.QuoteMeta(statements[4])).WillReturnError(errors.New("canceling statement due to lock timeout"))
		err = (&V46Migration{}).UpdateWorkspace(context.Background(), &config.Config{}, &domain.Workspace{ID: "ws1"}, db)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "contact id (v46)")
		require.NoError(t, mock.ExpectationsWereMet())
	})
}
