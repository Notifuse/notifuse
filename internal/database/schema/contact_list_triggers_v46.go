package schema

// TrackContactListChangesFunctionV46 returns track_contact_list_changes() for the schema keyed
// by contacts.id: the function TrackContactListChangesFunction describes, writing the
// timeline by contact_id. A new workspace and the contact identity part of v46 install it.
func TrackContactListChangesFunctionV46() string {
	return `CREATE OR REPLACE FUNCTION track_contact_list_changes()
		RETURNS TRIGGER AS $$
		DECLARE
			changes_json JSONB := '{}'::jsonb;
			op VARCHAR(20);
			kind_value VARCHAR(50);
		BEGIN
			-- An opt-out put back on a returning contact (restore_contact_opt_outs) gets its
			-- own kind, so nothing listening for list.unsubscribed runs again on a re-import
			IF current_setting('` + OptOutRestoreGUC + `', true) = 'on' THEN
				INSERT INTO contact_timeline (contact_id, operation, entity_type, kind, entity_id, changes, created_at)
				VALUES (NEW.contact_id, 'insert', 'contact_list', '` + OptOutRestoredKind + `', NEW.list_id,
					jsonb_build_object('list_id', jsonb_build_object('new', NEW.list_id), 'status', jsonb_build_object('new', NEW.status)),
					CURRENT_TIMESTAMP);
				RETURN NEW;
			END IF;

			IF TG_OP = 'INSERT' THEN
				op := 'insert';

				-- Map initial status to semantic event kind (dotted format)
				kind_value := CASE NEW.status
					WHEN 'active' THEN 'list.subscribed'
					WHEN 'pending' THEN 'list.pending'
					WHEN 'unsubscribed' THEN 'list.unsubscribed'
					WHEN 'bounced' THEN 'list.bounced'
					WHEN 'complained' THEN 'list.complained'
					ELSE 'list.subscribed'
				END;

				changes_json := jsonb_build_object(
					'list_id', jsonb_build_object('new', NEW.list_id),
					'status', jsonb_build_object('new', NEW.status)
				);

			ELSIF TG_OP = 'UPDATE' THEN
				op := 'update';

				-- A contact removed from the list is not on it: a write to their row, such as
				-- the status a bounce, complaint or unsubscribe leaves for the email gate, or
				-- removing them again, records nothing
				IF OLD.deleted_at IS NOT NULL AND NEW.deleted_at IS NOT NULL THEN
					RETURN NEW;
				END IF;

				-- Handle a removal
				IF OLD.deleted_at IS NULL AND NEW.deleted_at IS NOT NULL THEN
					kind_value := 'list.removed';
					changes_json := jsonb_build_object(
						'deleted_at', jsonb_build_object('old', OLD.deleted_at, 'new', NEW.deleted_at)
					);

				-- Handle status transitions
				ELSIF OLD.status IS DISTINCT FROM NEW.status THEN
					kind_value := CASE
						WHEN OLD.status = 'pending' AND NEW.status = 'active' THEN 'list.confirmed'
						WHEN OLD.status IN ('unsubscribed', 'bounced', 'complained') AND NEW.status = 'active' THEN 'list.resubscribed'
						WHEN NEW.status = 'unsubscribed' THEN 'list.unsubscribed'
						WHEN NEW.status = 'bounced' THEN 'list.bounced'
						WHEN NEW.status = 'complained' THEN 'list.complained'
						WHEN NEW.status = 'pending' THEN 'list.pending'
						WHEN NEW.status = 'active' THEN 'list.subscribed'
						ELSE 'list.status_changed'
					END;

					changes_json := jsonb_build_object(
						'status', jsonb_build_object('old', OLD.status, 'new', NEW.status)
					);

				-- Handle a removed contact added back with the same status: record it
				-- as the insert it stands for
				ELSIF OLD.deleted_at IS NOT NULL AND NEW.deleted_at IS NULL THEN
					op := 'insert';

					kind_value := CASE NEW.status
						WHEN 'active' THEN 'list.subscribed'
						WHEN 'pending' THEN 'list.pending'
						WHEN 'unsubscribed' THEN 'list.unsubscribed'
						WHEN 'bounced' THEN 'list.bounced'
						WHEN 'complained' THEN 'list.complained'
						ELSE 'list.subscribed'
					END;

					changes_json := jsonb_build_object(
						'list_id', jsonb_build_object('new', NEW.list_id),
						'status', jsonb_build_object('new', NEW.status)
					);
				ELSE
					RETURN NEW;
				END IF;
			END IF;

			INSERT INTO contact_timeline (contact_id, operation, entity_type, kind, entity_id, changes, created_at)
			VALUES (NEW.contact_id, op, 'contact_list', kind_value, NEW.list_id, changes_json, CURRENT_TIMESTAMP);

			RETURN NEW;
		END;
		$$ LANGUAGE plpgsql;`
}
