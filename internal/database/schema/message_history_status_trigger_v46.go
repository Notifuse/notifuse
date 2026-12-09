package schema

// HistoryRedactionGUC is the transaction-local setting turned on by the statement that empties
// the personal content of a message whose recipient changed before it could be sent. While it
// is on, track_message_history_changes() writes nothing: the old status_info would otherwise
// be copied into a new email.updated entry of the timeline. It is set with
// set_config(..., true), never for the session, which would stay on a pooled connection.
const HistoryRedactionGUC = "notifuse.history_redaction"

// HistoryRedactionOn is the condition the trigger tests.
const HistoryRedactionOn = `current_setting('` + HistoryRedactionGUC + `', true) = 'on'`

// ApplyMessageStatusToContactListsFunctionV46 returns apply_message_status_to_contact_lists()
// for the schema keyed by contacts.id. It does what ApplyMessageStatusToContactListsFunction
// describes, for the contact that holds the message's address when the complaint or the
// bounce is recorded: a bounce is about the address, and the provider reports nothing else.
// A contact who has since moved to another address is not touched, and when nobody holds the
// address nothing is written. The contact row is locked FOR KEY SHARE until the end of the
// transaction, so a change of address or a deletion of that contact cannot cross the write.
func ApplyMessageStatusToContactListsFunctionV46() string {
	return `CREATE OR REPLACE FUNCTION apply_message_status_to_contact_lists(
			p_email VARCHAR, p_list_id VARCHAR, p_complained_at TIMESTAMPTZ, p_bounced_at TIMESTAMPTZ)
		RETURNS VOID AS $$
		DECLARE
			v_contact_id UUID;
		BEGIN
			IF p_list_id IS NULL THEN
				RETURN;
			END IF;

			-- The contact holding the message's address now. No one holds it: nothing to set.
			-- The row is locked FOR KEY SHARE: a change of address or a deletion running beside
			-- is waited for, and then the contact no longer holds the address
			SELECT c.id INTO v_contact_id FROM contacts c WHERE c.email = p_email FOR KEY SHARE;
			IF v_contact_id IS NULL THEN
				RETURN;
			END IF;

			-- Complaint: the worst status, it replaces any other
			IF p_complained_at IS NOT NULL THEN
				UPDATE contact_lists
				SET status = 'complained',
					updated_at = p_complained_at
				WHERE contact_id = v_contact_id
				AND list_id = p_list_id
				AND status != 'complained';
				IF NOT FOUND THEN
					INSERT INTO contact_lists (contact_id, list_id, status, created_at, updated_at)
					SELECT v_contact_id, p_list_id, 'complained', p_complained_at, p_complained_at
					WHERE EXISTS (SELECT 1 FROM contacts c WHERE c.id = v_contact_id AND c.email = p_email)
					AND EXISTS (SELECT 1 FROM lists l WHERE l.id = p_list_id AND l.deleted_at IS NULL)
					ON CONFLICT (contact_id, list_id) DO UPDATE
					SET status = EXCLUDED.status, updated_at = EXCLUDED.updated_at
					WHERE contact_lists.status <> 'complained';
				END IF;
			END IF;

			-- Hard bounce: never replaces a complaint
			IF p_bounced_at IS NOT NULL THEN
				UPDATE contact_lists
				SET status = 'bounced',
					updated_at = p_bounced_at
				WHERE contact_id = v_contact_id
				AND list_id = p_list_id
				AND status NOT IN ('complained', 'bounced');
				IF NOT FOUND THEN
					INSERT INTO contact_lists (contact_id, list_id, status, created_at, updated_at)
					SELECT v_contact_id, p_list_id, 'bounced', p_bounced_at, p_bounced_at
					WHERE EXISTS (SELECT 1 FROM contacts c WHERE c.id = v_contact_id AND c.email = p_email)
					AND EXISTS (SELECT 1 FROM lists l WHERE l.id = p_list_id AND l.deleted_at IS NULL)
					ON CONFLICT (contact_id, list_id) DO UPDATE
					SET status = EXCLUDED.status, updated_at = EXCLUDED.updated_at
					WHERE contact_lists.status NOT IN ('complained', 'bounced');
				END IF;
			END IF;
		END;
		$$ LANGUAGE plpgsql;`
}

// TrackMessageHistoryChangesFunctionV46 returns track_message_history_changes() for the schema
// keyed by contacts.id: the function TrackMessageHistoryChangesFunction describes, with three
// differences. The timeline entries go to the contact the message was sent to
// (message_history.contact_id), and a message to an address that is not a contact writes
// none. The list status of a complaint or a hard bounce still goes by the message's address,
// to whoever holds it now. And an update made under HistoryRedactionGUC writes nothing.
func TrackMessageHistoryChangesFunctionV46() string {
	return `CREATE OR REPLACE FUNCTION track_message_history_changes()
		RETURNS TRIGGER AS $$
		DECLARE
			changes_json JSONB := '{}'::jsonb;
			op VARCHAR(20);
			kind_value VARCHAR(50);
		BEGIN
			IF TG_OP = 'INSERT' THEN
				-- A message to an address that is not a contact has no timeline
				IF NEW.contact_id IS NULL THEN
					RETURN NEW;
				END IF;
				op := 'insert';
				changes_json := jsonb_build_object('template_id', jsonb_build_object('new', NEW.template_id), 'template_version', jsonb_build_object('new', NEW.template_version), 'channel', jsonb_build_object('new', NEW.channel), 'broadcast_id', jsonb_build_object('new', NEW.broadcast_id), 'sent_at', jsonb_build_object('new', NEW.sent_at));
				INSERT INTO contact_timeline (contact_id, operation, entity_type, kind, entity_id, changes, created_at)
				VALUES (NEW.contact_id, op, 'message_history', NEW.channel || '.sent', NEW.id, changes_json, NEW.updated_at);
			ELSIF TG_OP = 'UPDATE' THEN` + ErasedContactStep + `
				-- The personal content of a message being emptied is not a change to report
				IF ` + HistoryRedactionOn + ` THEN
					RETURN NEW;
				END IF;
				op := 'update';
				-- A new complaint or hard bounce sets the list status before any timeline entry
				-- is written: the contact_lists row is locked before the contact_segment_queue row,
				-- in the order every write to contact_lists takes them.
				IF NEW.list_id IS NOT NULL AND ((NEW.complained_at IS NOT NULL AND OLD.complained_at IS NULL) OR (NEW.bounced_at IS NOT NULL AND OLD.bounced_at IS NULL)) THEN
					PERFORM apply_message_status_to_contact_lists(NEW.contact_email, NEW.list_id,
						CASE WHEN NEW.complained_at IS NOT NULL AND OLD.complained_at IS NULL THEN NEW.complained_at END,
						CASE WHEN NEW.bounced_at IS NOT NULL AND OLD.bounced_at IS NULL THEN NEW.bounced_at END);
				END IF;
				-- A message to an address that is not a contact has no timeline
				IF NEW.contact_id IS NULL THEN
					RETURN NEW;
				END IF;
				-- Handle engagement events separately with specific kinds
				IF OLD.opened_at IS DISTINCT FROM NEW.opened_at AND NEW.opened_at IS NOT NULL THEN
					changes_json := jsonb_build_object('opened_at', jsonb_build_object('old', OLD.opened_at, 'new', NEW.opened_at));
					INSERT INTO contact_timeline (contact_id, operation, entity_type, kind, entity_id, changes, created_at)
					VALUES (NEW.contact_id, op, 'message_history', NEW.channel || '.opened', NEW.id, changes_json, NEW.updated_at);
				END IF;
				IF OLD.clicked_at IS DISTINCT FROM NEW.clicked_at AND NEW.clicked_at IS NOT NULL THEN
					changes_json := jsonb_build_object('clicked_at', jsonb_build_object('old', OLD.clicked_at, 'new', NEW.clicked_at));
					INSERT INTO contact_timeline (contact_id, operation, entity_type, kind, entity_id, changes, created_at)
					VALUES (NEW.contact_id, op, 'message_history', NEW.channel || '.clicked', NEW.id, changes_json, NEW.updated_at);
				END IF;
				` + LinkClickedStepAnchor + `
				IF NEW.clicked_links IS DISTINCT FROM OLD.clicked_links AND jsonb_typeof(NEW.clicked_links) = 'object' THEN
					INSERT INTO contact_timeline (contact_id, operation, entity_type, kind, entity_id, changes, created_at)
					SELECT NEW.contact_id, op, 'message_history', NEW.channel || '.link_clicked', NEW.id,
						jsonb_build_object(
							'clicked_url', jsonb_build_object('new', e.key),
							'broadcast_id', jsonb_build_object('new', NEW.broadcast_id),
							'template_id', jsonb_build_object('new', NEW.template_id),
							'automation_id', jsonb_build_object('new', NEW.automation_id)),
						NEW.updated_at
					FROM jsonb_each(NEW.clicked_links) AS e(key, value)
					WHERE jsonb_typeof(e.value) = 'object'
						AND (e.value->>'verified') = 'true'
						AND NOT COALESCE((((CASE WHEN jsonb_typeof(OLD.clicked_links) = 'object' THEN OLD.clicked_links END) -> e.key) ->> 'verified') = 'true', false)
					ORDER BY e.key;
				END IF;
				IF OLD.bounced_at IS DISTINCT FROM NEW.bounced_at AND NEW.bounced_at IS NOT NULL THEN
					changes_json := jsonb_build_object('bounced_at', jsonb_build_object('old', OLD.bounced_at, 'new', NEW.bounced_at));
					INSERT INTO contact_timeline (contact_id, operation, entity_type, kind, entity_id, changes, created_at)
					VALUES (NEW.contact_id, op, 'message_history', NEW.channel || '.bounced', NEW.id, changes_json, NEW.updated_at);
				END IF;
				IF OLD.complained_at IS DISTINCT FROM NEW.complained_at AND NEW.complained_at IS NOT NULL THEN
					changes_json := jsonb_build_object('complained_at', jsonb_build_object('old', OLD.complained_at, 'new', NEW.complained_at));
					INSERT INTO contact_timeline (contact_id, operation, entity_type, kind, entity_id, changes, created_at)
					VALUES (NEW.contact_id, op, 'message_history', NEW.channel || '.complained', NEW.id, changes_json, NEW.updated_at);
				END IF;
				IF OLD.unsubscribed_at IS DISTINCT FROM NEW.unsubscribed_at AND NEW.unsubscribed_at IS NOT NULL THEN
					changes_json := jsonb_build_object('unsubscribed_at', jsonb_build_object('old', OLD.unsubscribed_at, 'new', NEW.unsubscribed_at));
					INSERT INTO contact_timeline (contact_id, operation, entity_type, kind, entity_id, changes, created_at)
					VALUES (NEW.contact_id, op, 'message_history', NEW.channel || '.unsubscribed', NEW.id, changes_json, NEW.updated_at);
				END IF;
				-- Handle other updates (delivered, failed, status_info) as generic updates
				changes_json := '{}'::jsonb;
				IF OLD.delivered_at IS DISTINCT FROM NEW.delivered_at THEN changes_json := changes_json || jsonb_build_object('delivered_at', jsonb_build_object('old', OLD.delivered_at, 'new', NEW.delivered_at)); END IF;
				IF OLD.failed_at IS DISTINCT FROM NEW.failed_at THEN changes_json := changes_json || jsonb_build_object('failed_at', jsonb_build_object('old', OLD.failed_at, 'new', NEW.failed_at)); END IF;
				IF OLD.status_info IS DISTINCT FROM NEW.status_info THEN changes_json := changes_json || jsonb_build_object('status_info', jsonb_build_object('old', OLD.status_info, 'new', NEW.status_info)); END IF;
				IF changes_json != '{}'::jsonb THEN
					INSERT INTO contact_timeline (contact_id, operation, entity_type, kind, entity_id, changes, created_at)
					VALUES (NEW.contact_id, op, 'message_history', NEW.channel || '.updated', NEW.id, changes_json, NEW.updated_at);
				END IF;
			END IF;
			RETURN NEW;
		END;
		$$ LANGUAGE plpgsql;`
}
