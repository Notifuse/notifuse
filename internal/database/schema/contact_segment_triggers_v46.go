package schema

// TrackContactSegmentChangesFunctionV46 returns track_contact_segment_changes() for the schema
// keyed by contacts.id: segment.joined and segment.left, written to the timeline by
// contact_id. A membership deleted by a retention purge writes nothing.
func TrackContactSegmentChangesFunctionV46() string {
	return `CREATE OR REPLACE FUNCTION track_contact_segment_changes()
		RETURNS TRIGGER AS $$
		DECLARE
			changes_json JSONB := '{}'::jsonb;
			op VARCHAR(20);
			kind_value VARCHAR(50);
		BEGIN
			IF TG_OP = 'INSERT' THEN
				op := 'insert';
				kind_value := 'segment.joined';
				changes_json := jsonb_build_object('segment_id', jsonb_build_object('new', NEW.segment_id), 'version', jsonb_build_object('new', NEW.version), 'matched_at', jsonb_build_object('new', NEW.matched_at));
			ELSIF TG_OP = 'DELETE' THEN
				-- A contact erased by a retention purge does not leave a segment.
				IF ` + RetentionPurgeOn + ` THEN
					RETURN OLD;
				END IF;
				op := 'delete';
				kind_value := 'segment.left';
				changes_json := jsonb_build_object('segment_id', jsonb_build_object('old', OLD.segment_id), 'version', jsonb_build_object('old', OLD.version));
				INSERT INTO contact_timeline (contact_id, operation, entity_type, kind, entity_id, changes, created_at) 
				VALUES (OLD.contact_id, op, 'contact_segment', kind_value, OLD.segment_id, changes_json, CURRENT_TIMESTAMP);
				RETURN OLD;
			END IF;
			INSERT INTO contact_timeline (contact_id, operation, entity_type, kind, entity_id, changes, created_at) 
			VALUES (NEW.contact_id, op, 'contact_segment', kind_value, NEW.segment_id, changes_json, CURRENT_TIMESTAMP);
			RETURN NEW;
		END;
		$$ LANGUAGE plpgsql;`
}
