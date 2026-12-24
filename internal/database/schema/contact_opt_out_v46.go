package schema

// The opt-outs kept as hashes, on the schema keyed by contacts.id. contact_opt_out.go
// describes the tables, the key and the hash; they do not change, except that a hash can
// also be written when a contact leaves an address for another one (source 'rename'), and by
// the upgrade to 46.0 for the opt-outs of an address no contact holds (source 'migration').
//
// An address a contact leaves is treated as the address of a deleted contact: the
// unsubscribed, bounced and complained rows of the contact are copied into hashes of the
// address left, and the contact keeps its rows. The hashes waiting at the address the
// contact takes are put back on the contact and deleted, as they are when a contact is
// created at that address.

// ContactEmailChangeTrigger applies an email change to the opt-out hashes. Like
// ContactOptOutRestoreTrigger it must run before contact_changes_trigger, whose
// contact.updated timeline entry starts automations: their conditions on list statuses must
// see the statuses the new address brings.
const ContactEmailChangeTrigger = "contact_before_changes_email_change_trigger"

// OptOutHashSourceCheck is the constraint on contact_opt_out_hashes.source. PostgreSQL gives
// it this name on a new workspace; the contact identity part of v46 replaces the one of 45,
// which accepted neither 'rename' nor 'migration', under the same name.
const OptOutHashSourceCheck = "contact_opt_out_hashes_source_check"

// OptOutHashSourceCheckExpression is the expression of OptOutHashSourceCheck.
const OptOutHashSourceCheckExpression = `source IN ('delete', 'retention', 'rename', 'migration')`

// OptOutHashOnConflict is how a hash written for an address and a list meets one already
// there: the later opt-out wins. The deletion of a contact (repository) and the email change
// (trigger) write with the same clause.
const OptOutHashOnConflict = `ON CONFLICT (email_hash, list_id) DO UPDATE
	SET status = EXCLUDED.status, removed = EXCLUDED.removed, opted_out_at = EXCLUDED.opted_out_at,
		recorded_at = EXCLUDED.recorded_at, source = EXCLUDED.source
	WHERE EXCLUDED.opted_out_at >= contact_opt_out_hashes.opted_out_at`

// ContactOptOutStatementsV46 returns the tables, the key, the hash function, the two trigger
// functions and their triggers, in the order they must run. Every statement is idempotent.
func ContactOptOutStatementsV46() []string {
	return []string{
		`CREATE TABLE IF NOT EXISTS contact_opt_out_hash_key (
			id SMALLINT PRIMARY KEY DEFAULT 1 CHECK (id = 1),
			key BYTEA NOT NULL,
			created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
		)`,
		`INSERT INTO contact_opt_out_hash_key (id, key)
			VALUES (1, uuid_send(gen_random_uuid()) || uuid_send(gen_random_uuid()))
			ON CONFLICT (id) DO NOTHING`,
		`CREATE TABLE IF NOT EXISTS contact_opt_out_hashes (
			email_hash BYTEA NOT NULL,
			list_id VARCHAR(32) NOT NULL,
			status VARCHAR(20) NOT NULL CHECK (status IN ('unsubscribed', 'bounced', 'complained')),
			-- The contact had been removed from the list: they come back removed, so the
			-- opt-out still guards the list without making them a member again
			removed BOOLEAN NOT NULL DEFAULT false,
			opted_out_at TIMESTAMPTZ NOT NULL,
			recorded_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
			source VARCHAR(20) NOT NULL CONSTRAINT ` + OptOutHashSourceCheck + ` CHECK (` + OptOutHashSourceCheckExpression + `),
			PRIMARY KEY (email_hash, list_id)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_contact_opt_out_hashes_recorded_at ON contact_opt_out_hashes(recorded_at)`,
		`CREATE INDEX IF NOT EXISTS idx_contact_opt_out_hashes_list_id ON contact_opt_out_hashes(list_id)`,
		ContactOptOutHashFunction(),
		ApplyContactOptOutHashesFunctionV46(),
		RestoreContactOptOutsFunctionV46(),
		ApplyContactEmailChangeFunctionV46(),
		`DROP TRIGGER IF EXISTS ` + ContactOptOutRestoreTrigger + ` ON contacts`,
		`CREATE TRIGGER ` + ContactOptOutRestoreTrigger + ` AFTER INSERT ON contacts FOR EACH ROW EXECUTE FUNCTION restore_contact_opt_outs()`,
		`DROP TRIGGER IF EXISTS ` + ContactEmailChangeTrigger + ` ON contacts`,
		`CREATE TRIGGER ` + ContactEmailChangeTrigger + ` AFTER UPDATE OF email ON contacts FOR EACH ROW WHEN (OLD.email IS DISTINCT FROM NEW.email) EXECUTE FUNCTION apply_contact_email_change()`,
	}
}

// ApplyContactOptOutHashesFunctionV46 returns apply_contact_opt_out_hashes(contact, hash): it
// puts the opt-outs kept under a hash back on a contact, on the lists that still exist, and
// deletes them. The triggers of a contact's creation and of an email change call it.
//
// A contact with no row on the list gets one with the hash's status, removed when the hash
// says so. On a row already there, which only a contact changing address can have, the
// statuses rank complained, bounced, unsubscribed, then active and pending, and a hash never
// moves a row down but always moves it up, whatever the dates. The opt-out is about the
// address, and may be the one of another person who held it. The date of an active row does
// not tell a new subscription from an import that wrote the row again, so it cannot lift the
// opt-out. A contact who subscribed again at another address and comes back to the one they
// had unsubscribed is therefore unsubscribed, and has to subscribe again.
//
// A row a hash changes ends up removed when the hash says removed or the row already was. A
// row no hash changes is not written, so its updated_at stays. The writes run with
// OptOutRestoreGUC on, turned off again before returning: they are recorded under
// OptOutRestoredKind in the timeline and send no list webhook.
func ApplyContactOptOutHashesFunctionV46() string {
	return `CREATE OR REPLACE FUNCTION apply_contact_opt_out_hashes(p_contact_id UUID, p_hash BYTEA)
		RETURNS VOID AS $$
		BEGIN
			IF NOT EXISTS (SELECT 1 FROM contact_opt_out_hashes WHERE email_hash = p_hash) THEN
				RETURN;
			END IF;

			PERFORM set_config('` + OptOutRestoreGUC + `', 'on', true);

			-- Every hash on a list the contact has no row for, or on a row it does not move down
			INSERT INTO contact_lists AS cl (contact_id, list_id, status, created_at, updated_at, deleted_at)
			SELECT p_contact_id, o.list_id, o.status, NOW(), NOW(), CASE WHEN o.removed THEN NOW() END
			FROM contact_opt_out_hashes o
			JOIN lists l ON l.id = o.list_id AND l.deleted_at IS NULL
			WHERE o.email_hash = p_hash
			ON CONFLICT (contact_id, list_id) DO UPDATE
			SET status = EXCLUDED.status,
				updated_at = EXCLUDED.updated_at,
				deleted_at = CASE WHEN EXCLUDED.deleted_at IS NOT NULL OR cl.deleted_at IS NOT NULL THEN COALESCE(cl.deleted_at, EXCLUDED.deleted_at) END
			WHERE (EXCLUDED.status = 'complained' AND cl.status <> 'complained')
			OR (EXCLUDED.status = 'bounced' AND cl.status NOT IN ('complained', 'bounced'))
			OR (EXCLUDED.status = 'unsubscribed' AND cl.status IN ('active', 'pending'));

			PERFORM set_config('` + OptOutRestoreGUC + `', 'off', true);

			DELETE FROM contact_opt_out_hashes WHERE email_hash = p_hash;
		END;
		$$ LANGUAGE plpgsql;`
}

// RestoreContactOptOutsFunctionV46 returns the AFTER INSERT trigger function on contacts that
// puts a returning contact's opt-outs back. Only a real insert fires it: an upsert that
// updates an existing contact does not. A new contact has no row on any list, so every hash
// kept for its address applies.
func RestoreContactOptOutsFunctionV46() string {
	return `CREATE OR REPLACE FUNCTION restore_contact_opt_outs()
		RETURNS TRIGGER AS $$
		BEGIN
			-- Most workspaces keep no hash: skip the hash computation on every insert then
			IF NOT EXISTS (SELECT 1 FROM contact_opt_out_hashes) THEN
				RETURN NEW;
			END IF;
			PERFORM apply_contact_opt_out_hashes(NEW.id, contact_opt_out_hash(NEW.email));
			RETURN NEW;
		END;
		$$ LANGUAGE plpgsql;`
}

// ApplyContactEmailChangeFunctionV46 returns the trigger function ContactEmailChangeTrigger
// runs when a contact's address changes.
//
// Two addresses that differ only by case have the same hash: they are the same mailbox, and
// nothing is done. Otherwise the contact's rows on contact_lists are locked, its
// unsubscribed, bounced and complained rows are copied into hashes of the address it leaves
// (the contact keeps its rows and their statuses, bounced included), and the hashes waiting
// at the address it takes are put back on it.
func ApplyContactEmailChangeFunctionV46() string {
	return `CREATE OR REPLACE FUNCTION apply_contact_email_change()
		RETURNS TRIGGER AS $$
		DECLARE
			old_hash BYTEA;
			new_hash BYTEA;
		BEGIN
			old_hash := contact_opt_out_hash(OLD.email);
			new_hash := contact_opt_out_hash(NEW.email);
			IF old_hash = new_hash THEN
				RETURN NEW;
			END IF;

			-- An opt-out being written on one of the contact's rows is waited for, so that
			-- it is copied to the address left or not written at all
			PERFORM 1 FROM contact_lists WHERE contact_id = NEW.id ORDER BY list_id FOR UPDATE;

			INSERT INTO contact_opt_out_hashes (email_hash, list_id, status, removed, opted_out_at, recorded_at, source)
			SELECT old_hash, cl.list_id, cl.status, cl.deleted_at IS NOT NULL, cl.updated_at, NOW(), 'rename'
			FROM contact_lists cl
			WHERE cl.contact_id = NEW.id
			AND cl.status IN ('unsubscribed', 'bounced', 'complained')
			` + OptOutHashOnConflict + `;

			PERFORM apply_contact_opt_out_hashes(NEW.id, new_hash);
			RETURN NEW;
		END;
		$$ LANGUAGE plpgsql;`
}
