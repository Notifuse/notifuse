package migrations

import (
	"context"
	"fmt"

	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/database/schema"
	"github.com/Notifuse/notifuse/internal/domain"
)

// v46ContactIDSQL gives each contact an id, which becomes the primary key of contacts in
// place of the email, so that a contact keeps its identity when its address changes. email
// keeps a unique constraint, and external_id becomes unique among the contacts that carry
// one.
//
// No table refers to contacts through a foreign key: the others name a contact by its email,
// which stays unique, so only contacts changes.
//
// external_id is made unique in three steps:
//   - an empty external_id is no key and becomes NULL, which the index leaves out;
//   - for each external_id held by several contacts, the contact changed last in Notifuse
//     (db_updated_at, then db_created_at, then email) keeps it, and the others get
//     "<external_id>#dup-2", "#dup-3"… in that order, the original cut so that the whole fits
//     in 255 characters. A renamed value that would still be held twice (another contact
//     already holds "x#dup-2", or two long values share the cut part) takes the contact's id
//     as its suffix instead, which is unique, so the index build cannot fail on it;
//   - the unique index is built.
//
// The emails of the contacts whose external_id changes are queued for segment
// recomputation: a segment may test external_id, and the timeline trigger that would queue
// them is off. contact_changes_trigger and webhook_contacts are turned off around the rewrite,
// as v30 does, so that it writes no timeline entry, sends no contact.updated webhook and
// starts no automation. Turning a trigger off is transactional and the table is locked, so no
// other write runs without them.
//
// The whole of it runs only when contacts has no id yet, so a rerun takes no lock and reads
// nothing. contacts is locked ACCESS EXCLUSIVE from the start until the workspace commits:
// adding the id rewrites the table, and reads of contacts wait too. A fresh workspace gets the
// same table from internal/database/init.go.
const v46ContactIDSQL = `DO $$
BEGIN
	IF NOT EXISTS (SELECT 1 FROM pg_attribute WHERE attrelid = 'contacts'::regclass AND attname = 'id' AND NOT attisdropped) THEN
		LOCK TABLE contacts IN ACCESS EXCLUSIVE MODE;
		ALTER TABLE contacts DISABLE TRIGGER contact_changes_trigger;
		ALTER TABLE contacts DISABLE TRIGGER webhook_contacts;
		DROP INDEX IF EXISTS idx_contacts_external_id;
		ALTER TABLE contacts
			ADD COLUMN id UUID NOT NULL DEFAULT gen_random_uuid(),
			DROP CONSTRAINT contacts_pkey,
			ADD CONSTRAINT contacts_pkey PRIMARY KEY (id),
			ADD CONSTRAINT ` + schema.ContactsEmailKeyName + ` UNIQUE (email);
		ALTER TABLE contacts ALTER COLUMN email SET NOT NULL;
		WITH emptied AS (
			UPDATE contacts SET external_id = NULL WHERE external_id = ''
			RETURNING email
		)
		INSERT INTO contact_segment_queue (email, queued_at)
		SELECT email, CURRENT_TIMESTAMP FROM emptied
		ON CONFLICT (email) DO UPDATE SET queued_at = EXCLUDED.queued_at;
		WITH ranked AS (
			SELECT id, external_id AS original,
				ROW_NUMBER() OVER (PARTITION BY external_id ORDER BY db_updated_at DESC, db_created_at DESC, email) AS position
			FROM contacts
			WHERE external_id IS NOT NULL
		), proposed AS (
			SELECT id, original, position,
				CASE WHEN position = 1 THEN original
				     ELSE left(original, 255 - length('#dup-' || position)) || '#dup-' || position
				END AS value,
				left(original, 255 - 41) || '#dup-' || id::text AS fallback
			FROM ranked
		), checked AS (
			SELECT id, position, value, fallback, COUNT(*) OVER (PARTITION BY value) AS holders
			FROM proposed
		), renamed AS (
			UPDATE contacts AS c
			SET external_id = CASE WHEN k.holders = 1 THEN k.value ELSE k.fallback END
			FROM checked AS k
			WHERE c.id = k.id AND k.position > 1
			RETURNING c.email
		)
		INSERT INTO contact_segment_queue (email, queued_at)
		SELECT email, CURRENT_TIMESTAMP FROM renamed
		ON CONFLICT (email) DO UPDATE SET queued_at = EXCLUDED.queued_at;
		` + schema.ContactsExternalIDIndex + `;
		ALTER TABLE contacts ENABLE TRIGGER webhook_contacts;
		ALTER TABLE contacts ENABLE TRIGGER contact_changes_trigger;
	END IF;
END $$`

// contactIDWorkspaceV46Statements is the v46 workspace migration. statement_timeout is lifted
// around the rewrite, since a rewrite cut short would fail the migration again at every
// start, and lock_timeout bounds the wait for the lock on contacts behind a transaction
// already using it: past 5 seconds the migration fails and is retried at the next start. Both
// are saved first and restored afterwards.
func contactIDWorkspaceV46Statements() []string {
	return []string{
		`SELECT set_config('notifuse.v46_contact_id_statement_timeout', current_setting('statement_timeout'), true)`,
		`SELECT set_config('notifuse.v46_contact_id_lock_timeout', current_setting('lock_timeout'), true)`,
		`SET LOCAL statement_timeout = 0`,
		`SET LOCAL lock_timeout = '5s'`,
		v46ContactIDSQL,
		`SELECT set_config('lock_timeout', current_setting('notifuse.v46_contact_id_lock_timeout'), true)`,
		`SELECT set_config('statement_timeout', current_setting('notifuse.v46_contact_id_statement_timeout'), true)`,
	}
}

// V46Migration gives contacts an id as primary key, keeps email unique and makes external_id
// unique (v46ContactIDSQL).
type V46Migration struct{}

func (m *V46Migration) GetMajorVersion() float64 { return 46.0 }

func (m *V46Migration) HasSystemUpdate() bool { return false }

func (m *V46Migration) HasWorkspaceUpdate() bool { return true }

func (m *V46Migration) ShouldRestartServer() bool { return false }

func (m *V46Migration) UpdateSystem(ctx context.Context, cfg *config.Config, db DBExecutor) error {
	return nil
}

func (m *V46Migration) UpdateWorkspace(ctx context.Context, cfg *config.Config, workspace *domain.Workspace, db DBExecutor) error {
	for _, statement := range contactIDWorkspaceV46Statements() {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("contact id (v46): %w", err)
		}
	}
	return nil
}

func init() {
	Register(&V46Migration{})
}
