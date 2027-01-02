package schema

// What the sending engine adds to the tables that already exist. sending_tables.go lists it
// with the new tables.

// MessageHistoryPendingExternalIDIndexName is the unique index on the external_id of the
// messages still to be sent. A key is free again once its message failed, so the messages that
// are over are not in it: a write that must also respect those reads them after its insert.
const MessageHistoryPendingExternalIDIndexName = "idx_message_history_pending_external_id"

// BroadcastStatusCheck is the constraint on the statuses of a broadcast. A new workspace creates it with
// the table, and the v47 migration once it has converted the broadcasts of the previous version.
const BroadcastStatusCheck = `CONSTRAINT broadcasts_status_check CHECK (status IN ('draft', 'scheduled', 'sending', 'paused', 'completed', 'cancelled', 'failed'))`

// OptOutHashSourceCheckExpressionWithUnsubscribe is OptOutHashSourceCheckExpression with one
// more source: an unsubscribe link followed when no contact holds the address any more.
const OptOutHashSourceCheckExpressionWithUnsubscribe = `source IN ('delete', 'retention', 'rename', 'migration', 'unsubscribe')`

// OptOutHashOnConflictSending is OptOutHashOnConflict where only an unsubscribe closes a list: one replaces
// whatever else a hash says, however recent.
const OptOutHashOnConflictSending = `ON CONFLICT (email_hash, list_id) DO UPDATE
	SET status = EXCLUDED.status, removed = EXCLUDED.removed, opted_out_at = EXCLUDED.opted_out_at,
		recorded_at = EXCLUDED.recorded_at, source = EXCLUDED.source
	WHERE EXCLUDED.opted_out_at >= contact_opt_out_hashes.opted_out_at OR contact_opt_out_hashes.status <> 'unsubscribed'`

// checkNewRows adds a constraint that every later write must respect, without reading the rows
// already there. It replaces the constraint of the same name, so it can run again.
func checkNewRows(table, name, expression string) string {
	return `ALTER TABLE ` + table + `
		DROP CONSTRAINT IF EXISTS ` + name + `,
		ADD CONSTRAINT ` + name + ` CHECK (` + expression + `) NOT VALID`
}

// sendingMessageHistory makes message_history the record of every email, from the moment it is
// asked for. A message of the previous engine keeps an empty status.
func sendingMessageHistory() []string {
	return []string{
		`ALTER TABLE message_history
			ADD COLUMN IF NOT EXISTS status VARCHAR(50),
			ADD COLUMN IF NOT EXISTS cause VARCHAR(50),
			ADD COLUMN IF NOT EXISTS delivery_state VARCHAR(50),
			ADD COLUMN IF NOT EXISTS ambiguous_seen BOOLEAN NOT NULL DEFAULT false,
			ADD COLUMN IF NOT EXISTS integration_id VARCHAR(255),
			ADD COLUMN IF NOT EXISTS provider_message_id TEXT,
			ADD COLUMN IF NOT EXISTS source_kind VARCHAR(50)`,
		checkNewRows("message_history", "message_history_status_check",
			`status IN ('pending', 'sent', 'failed', 'expired', 'skipped', 'cancelled')`),
		checkNewRows("message_history", "message_history_delivery_state_check",
			`delivery_state IN ('none', 'delivered', 'soft_bounced', 'hard_bounced', 'complained')`),
		// sent_at now says when a provider took the email, and the SMTP relay has no template.
		`ALTER TABLE message_history
			ALTER COLUMN sent_at DROP NOT NULL,
			ALTER COLUMN template_id DROP NOT NULL,
			ALTER COLUMN template_version DROP NOT NULL`,
		// They announce an email as sent when its row is written. The engine writes the
		// timeline and the webhooks itself, through outbox.
		`DROP TRIGGER IF EXISTS message_history_changes_trigger ON message_history`,
		`DROP TRIGGER IF EXISTS webhook_message_history ON message_history`,
		`CREATE UNIQUE INDEX IF NOT EXISTS ` + MessageHistoryPendingExternalIDIndexName + ` ON message_history(external_id) WHERE status = 'pending'`,
		`CREATE INDEX IF NOT EXISTS idx_message_history_external_id_lookup ON message_history(external_id) WHERE external_id IS NOT NULL`,
		// A provider chooses the length of its identifiers, and a B-tree refuses a long value.
		// The write that records an accepted email must not fail: the email would be sent again.
		`CREATE INDEX IF NOT EXISTS idx_message_history_provider_message_id ON message_history USING hash (provider_message_id) WHERE provider_message_id IS NOT NULL`,
		// Most emails leave and have no cause: it stays small, and a search by cause or for the emails
		// that never left does not read the whole history.
		`CREATE INDEX IF NOT EXISTS idx_message_history_cause_recent ON message_history(created_at DESC, id DESC) WHERE cause IS NOT NULL`,
		`DROP INDEX IF EXISTS ` + MessageHistoryExternalIDIndexName,
	}
}

// sendingBroadcasts adds what the executor of a broadcast keeps on it. Every column is optional
// or has a default, so the table is not rewritten. The settings of a broadcast stay where they
// are: a template and a sender belong to a variation, in test_settings.
func sendingBroadcasts() []string {
	return []string{
		`ALTER TABLE broadcasts
			ADD COLUMN IF NOT EXISTS commercial BOOLEAN NOT NULL DEFAULT true,
			ADD COLUMN IF NOT EXISTS ab_phase VARCHAR(50) NOT NULL DEFAULT 'none',
			ADD COLUMN IF NOT EXISTS winner_selection_origin VARCHAR(50),
			ADD COLUMN IF NOT EXISTS scheduled_at TIMESTAMPTZ,
			ADD COLUMN IF NOT EXISTS active_paused_seconds INTEGER NOT NULL DEFAULT 0,
			ADD COLUMN IF NOT EXISTS deadline_reached_at TIMESTAMPTZ,
			ADD COLUMN IF NOT EXISTS pause_cause VARCHAR(50),
			ADD COLUMN IF NOT EXISTS resume_seq INTEGER NOT NULL DEFAULT 0,
			ADD COLUMN IF NOT EXISTS failed_at TIMESTAMPTZ,
			ADD COLUMN IF NOT EXISTS failure_reason VARCHAR(50),
			ADD COLUMN IF NOT EXISTS deleted_at TIMESTAMPTZ,
			ADD COLUMN IF NOT EXISTS departure_seq INTEGER NOT NULL DEFAULT 0,
			ADD COLUMN IF NOT EXISTS copy_state VARCHAR(50) NOT NULL DEFAULT 'none',
			ADD COLUMN IF NOT EXISTS copy_purged_at TIMESTAMPTZ,
			ADD COLUMN IF NOT EXISTS audience_total INTEGER NOT NULL DEFAULT 0,
			ADD COLUMN IF NOT EXISTS settled_expired_count INTEGER NOT NULL DEFAULT 0,
			ADD COLUMN IF NOT EXISTS settled_cancelled_count INTEGER NOT NULL DEFAULT 0,
			ADD COLUMN IF NOT EXISTS closure_seq INTEGER NOT NULL DEFAULT 0,
			ADD COLUMN IF NOT EXISTS execution_token UUID,
			ADD COLUMN IF NOT EXISTS execution_lease_until TIMESTAMPTZ,
			ADD COLUMN IF NOT EXISTS execution_attempts INTEGER NOT NULL DEFAULT 0,
			ADD COLUMN IF NOT EXISTS next_due_at TIMESTAMPTZ,
			ADD COLUMN IF NOT EXISTS relaunch_active BOOLEAN NOT NULL DEFAULT false,
			ADD COLUMN IF NOT EXISTS relaunch_cursor VARCHAR(255)`,
		checkNewRows("broadcasts", "broadcasts_ab_phase_check",
			`ab_phase IN ('none', 'testing', 'waiting_winner', 'sending_winner')`),
		checkNewRows("broadcasts", "broadcasts_copy_state_check",
			`copy_state IN ('none', 'ready', 'purging', 'purged')`),
		`CREATE INDEX IF NOT EXISTS idx_broadcasts_next_due_at ON broadcasts(next_due_at) WHERE next_due_at IS NOT NULL`,
		// It served statuses that a broadcast no longer has.
		`DROP INDEX IF EXISTS idx_broadcasts_status_testing`,
	}
}

func sendingOtherTables() []string {
	return []string{
		// validity_duration is in seconds: how long the email can wait before it expires.
		`ALTER TABLE transactional_notifications
			ADD COLUMN IF NOT EXISTS validity_duration INTEGER,
			ADD COLUMN IF NOT EXISTS override_hard_bounce BOOLEAN NOT NULL DEFAULT false`,
		// When the contact last subscribed again, so that an older unsubscribe that arrives
		// late does not undo it.
		`ALTER TABLE contact_lists ADD COLUMN IF NOT EXISTS resubscribed_at TIMESTAMPTZ`,
		`CREATE INDEX IF NOT EXISTS idx_contact_lists_audience ON contact_lists(list_id, status, contact_id) WHERE deleted_at IS NULL`,
		`CREATE INDEX IF NOT EXISTS idx_contact_segments_audience ON contact_segments(segment_id, contact_id)`,
		`CREATE INDEX IF NOT EXISTS idx_webhook_deliveries_created_at ON webhook_deliveries(created_at)`,
		checkNewRows("contact_opt_out_hashes", OptOutHashSourceCheck, OptOutHashSourceCheckExpressionWithUnsubscribe),
		applyContactOptOutHashesFunctionSending(),
		applyContactEmailChangeFunctionSending(),
	}
}

// applyContactOptOutHashesFunctionSending returns ApplyContactOptOutHashesFunctionV46 for the
// sending engine, where an unsubscribe link can leave a hash at an address while its contact is
// being created. The hashes put back are the very ones deleted: one that is written meanwhile stays,
// and stops the emails of its list. Only an unsubscribe is put back, over any other status: a hash that says
// the contact bounced or complained closes nothing, since what stops an address is kept in suppressions.
func applyContactOptOutHashesFunctionSending() string {
	return `CREATE OR REPLACE FUNCTION apply_contact_opt_out_hashes(p_contact_id UUID, p_hash BYTEA)
		RETURNS VOID AS $$
		BEGIN
			IF NOT EXISTS (SELECT 1 FROM contact_opt_out_hashes WHERE email_hash = p_hash) THEN
				RETURN;
			END IF;

			PERFORM set_config('` + OptOutRestoreGUC + `', 'on', true);

			-- Every unsubscribe, on a list the contact has no row for or on a row that says anything else
			WITH kept AS (
				DELETE FROM contact_opt_out_hashes WHERE email_hash = p_hash RETURNING list_id, status, removed
			)
			INSERT INTO contact_lists AS cl (contact_id, list_id, status, created_at, updated_at, deleted_at)
			SELECT p_contact_id, kept.list_id, kept.status, NOW(), NOW(), CASE WHEN kept.removed THEN NOW() END
			FROM kept
			JOIN lists l ON l.id = kept.list_id AND l.deleted_at IS NULL
			WHERE kept.status = 'unsubscribed'
			ORDER BY kept.list_id
			ON CONFLICT (contact_id, list_id) DO UPDATE
			SET status = EXCLUDED.status,
				updated_at = EXCLUDED.updated_at,
				deleted_at = CASE WHEN EXCLUDED.deleted_at IS NOT NULL OR cl.deleted_at IS NOT NULL THEN COALESCE(cl.deleted_at, EXCLUDED.deleted_at) END
			WHERE cl.status <> 'unsubscribed';

			PERFORM set_config('` + OptOutRestoreGUC + `', 'off', true);
		END;
		$$ LANGUAGE plpgsql;`
}

// applyContactEmailChangeFunctionSending returns ApplyContactEmailChangeFunctionV46 for the sending
// engine. A complaint is about the person: it is copied to the address they take. A bounce is about
// the address, and stays there. An unsubscribe kept as a hash beside the contact, because its row
// could not hold it, is copied as well, after the hashes of the address taken were put back.
func applyContactEmailChangeFunctionSending() string {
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

			IF EXISTS (SELECT 1 FROM suppressions WHERE address_hash = old_hash AND cause = 'complaint' AND active) THEN
				-- What is written about an address holds its row, in the order of the hashes
				INSERT INTO address_states (address_hash)
				SELECT h FROM unnest(ARRAY[old_hash, new_hash]) AS h ORDER BY h
				ON CONFLICT (address_hash) DO UPDATE SET last_activity_at = clock_timestamp();

				INSERT INTO suppressions AS s (address_hash, cause, active, suppressed_at, origin)
				SELECT new_hash, cause, true, suppressed_at, origin
				FROM suppressions WHERE address_hash = old_hash AND cause = 'complaint' AND active
				ON CONFLICT (address_hash, cause) DO UPDATE
				SET active = true, suppressed_at = EXCLUDED.suppressed_at, origin = EXCLUDED.origin
				WHERE NOT s.active;
			ELSE
				-- What stops the address left is kept for as long from now
				UPDATE address_states SET last_activity_at = clock_timestamp()
				WHERE address_hash = old_hash AND EXISTS (SELECT 1 FROM suppressions WHERE address_hash = old_hash AND active);
			END IF;

			-- An opt-out being written on one of the contact's rows is waited for, so that
			-- it is copied to the address left or not written at all
			PERFORM 1 FROM contact_lists WHERE contact_id = NEW.id ORDER BY list_id FOR UPDATE;

			INSERT INTO contact_opt_out_hashes (email_hash, list_id, status, removed, opted_out_at, recorded_at, source)
			SELECT old_hash, cl.list_id, cl.status, cl.deleted_at IS NOT NULL, cl.updated_at, NOW(), 'rename'
			FROM contact_lists cl
			WHERE cl.contact_id = NEW.id AND cl.status = 'unsubscribed'
			ORDER BY cl.list_id
			` + OptOutHashOnConflictSending + `;

			PERFORM apply_contact_opt_out_hashes(NEW.id, new_hash);

			INSERT INTO contact_opt_out_hashes (email_hash, list_id, status, removed, opted_out_at, recorded_at, source)
			SELECT new_hash, o.list_id, o.status, o.removed, o.opted_out_at, NOW(), 'rename'
			FROM contact_opt_out_hashes o
			WHERE o.email_hash = old_hash AND o.status = 'unsubscribed'
			AND NOT EXISTS (
				SELECT 1 FROM contact_lists cl
				WHERE cl.contact_id = NEW.id AND cl.list_id = o.list_id AND cl.status = 'unsubscribed'
			)
			ORDER BY o.list_id
			` + OptOutHashOnConflictSending + `;
			RETURN NEW;
		END;
		$$ LANGUAGE plpgsql;`
}
