package schema

// The timeline functions a workspace keyed by contacts.id installs for inbound webhook
// events, custom events and the segment queue. Until 46.0 the workspace initializer carried
// them inline; the contact identity part of v46 installs the same text on existing
// workspaces.

// TrackInboundWebhookEventChangesFunctionV46 returns track_inbound_webhook_event_changes():
// the timeline entry of a bounce, a complaint, a reply or any other event a provider reports.
// It goes to the contact noted on the event (inbound_webhook_events.contact_id); an event
// about an address that is not a contact writes none.
func TrackInboundWebhookEventChangesFunctionV46() string {
	return `CREATE OR REPLACE FUNCTION track_inbound_webhook_event_changes()
		RETURNS TRIGGER AS $$
		DECLARE
			changes_json JSONB := '{}'::jsonb;
			entity_id_value VARCHAR(255);
			kind_value VARCHAR(50);
		BEGIN
			-- An event about an address that is not a contact has no timeline
			IF NEW.contact_id IS NULL THEN
				RETURN NEW;
			END IF;

			-- Use message_id if available, otherwise use inbound webhook event id
			entity_id_value := COALESCE(NEW.message_id, NEW.id::text);

			-- Reply / auto-reply events get dedicated timeline kinds so automations
			-- can react to them (stop-on-reply); other inbound events keep the generic kind.
			IF NEW.type = 'reply' THEN
				kind_value := 'email.replied';
			ELSIF NEW.type = 'auto_reply' THEN
				kind_value := 'email.auto_reply';
			ELSE
				kind_value := 'insert_inbound_webhook_event';
			END IF;

			changes_json := jsonb_build_object('type', jsonb_build_object('new', NEW.type), 'source', jsonb_build_object('new', NEW.source));
			IF NEW.bounce_type IS NOT NULL AND NEW.bounce_type != '' THEN changes_json := changes_json || jsonb_build_object('bounce_type', jsonb_build_object('new', NEW.bounce_type)); END IF;
			IF NEW.bounce_category IS NOT NULL AND NEW.bounce_category != '' THEN changes_json := changes_json || jsonb_build_object('bounce_category', jsonb_build_object('new', NEW.bounce_category)); END IF;
			IF NEW.bounce_diagnostic IS NOT NULL AND NEW.bounce_diagnostic != '' THEN changes_json := changes_json || jsonb_build_object('bounce_diagnostic', jsonb_build_object('new', NEW.bounce_diagnostic)); END IF;
			IF NEW.complaint_feedback_type IS NOT NULL AND NEW.complaint_feedback_type != '' THEN changes_json := changes_json || jsonb_build_object('complaint_feedback_type', jsonb_build_object('new', NEW.complaint_feedback_type)); END IF;
			INSERT INTO contact_timeline (contact_id, operation, entity_type, kind, entity_id, changes, created_at)
			VALUES (NEW.contact_id, 'insert', 'inbound_webhook_event', kind_value, entity_id_value, changes_json, CURRENT_TIMESTAMP);
			RETURN NEW;
		END;
		$$ LANGUAGE plpgsql;`
}

// QueueContactForSegmentRecomputationFunctionV46 returns
// queue_contact_for_segment_recomputation(): every timeline entry puts its contact in
// contact_segment_queue, by contact_id.
func QueueContactForSegmentRecomputationFunctionV46() string {
	return `CREATE OR REPLACE FUNCTION queue_contact_for_segment_recomputation()
		RETURNS TRIGGER AS $$
		BEGIN
			-- Skip re-queue when the timeline event is itself a segment
			-- membership change. The queue worker writes contact_segments,
			-- which fires track_contact_segment_changes (inserts a
			-- contact_timeline row with kind='segment.joined'/'segment.left'),
			-- which would re-enter this function and re-queue the same
			-- contact for re-processing — a self-loop that also contends
			-- with concurrent open-tracking writes on the contact_segment_queue
			-- row lock and prevents batches from completing.
			IF NEW.kind IN ('segment.joined', 'segment.left') THEN
				RETURN NEW;
			END IF;

			-- Queue the contact for segment recomputation
			INSERT INTO contact_segment_queue (contact_id, queued_at)
			VALUES (NEW.contact_id, CURRENT_TIMESTAMP)
			ON CONFLICT (contact_id) DO UPDATE SET queued_at = EXCLUDED.queued_at;
			RETURN NEW;
		END;
		$$ LANGUAGE plpgsql;`
}

// TrackCustomEventTimelineFunctionV46 returns track_custom_event_timeline(): the timeline
// entry of a custom event created or updated, written to the event's contact.
func TrackCustomEventTimelineFunctionV46() string {
	return `CREATE OR REPLACE FUNCTION track_custom_event_timeline()
		RETURNS TRIGGER AS $$
		DECLARE
			timeline_operation TEXT;
			changes_json JSONB;
			property_key TEXT;
			property_diff JSONB;
			kind_value TEXT;
		BEGIN
			IF TG_OP = 'INSERT' THEN
				timeline_operation := 'insert';
				kind_value := 'custom_event.' || NEW.event_name;
				changes_json := jsonb_build_object(
					'event_name', jsonb_build_object('new', NEW.event_name),
					'external_id', jsonb_build_object('new', NEW.external_id)
				);
				-- Add goal fields if present
				IF NEW.goal_type IS NOT NULL THEN
					changes_json := changes_json || jsonb_build_object('goal_type', jsonb_build_object('new', NEW.goal_type));
				END IF;
				IF NEW.goal_value IS NOT NULL THEN
					changes_json := changes_json || jsonb_build_object('goal_value', jsonb_build_object('new', NEW.goal_value));
				END IF;
				IF NEW.goal_name IS NOT NULL THEN
					changes_json := changes_json || jsonb_build_object('goal_name', jsonb_build_object('new', NEW.goal_name));
				END IF;
			ELSIF TG_OP = 'UPDATE' THEN
				timeline_operation := 'update';
				kind_value := 'custom_event.' || NEW.event_name;
				property_diff := '{}'::jsonb;
				FOR property_key IN
					SELECT DISTINCT key
					FROM (
						SELECT key FROM jsonb_object_keys(OLD.properties) AS key
						UNION
						SELECT key FROM jsonb_object_keys(NEW.properties) AS key
					) AS all_keys
				LOOP
					IF (OLD.properties->property_key) IS DISTINCT FROM (NEW.properties->property_key) THEN
						property_diff := property_diff || jsonb_build_object(
							property_key,
							jsonb_build_object(
								'old', OLD.properties->property_key,
								'new', NEW.properties->property_key
							)
						);
					END IF;
				END LOOP;
				changes_json := jsonb_build_object(
					'properties', property_diff,
					'occurred_at', jsonb_build_object(
						'old', OLD.occurred_at,
						'new', NEW.occurred_at
					)
				);
				-- Add goal fields if changed
				IF OLD.goal_type IS DISTINCT FROM NEW.goal_type THEN
					changes_json := changes_json || jsonb_build_object('goal_type', jsonb_build_object('old', OLD.goal_type, 'new', NEW.goal_type));
				END IF;
				IF OLD.goal_value IS DISTINCT FROM NEW.goal_value THEN
					changes_json := changes_json || jsonb_build_object('goal_value', jsonb_build_object('old', OLD.goal_value, 'new', NEW.goal_value));
				END IF;
				IF OLD.goal_name IS DISTINCT FROM NEW.goal_name THEN
					changes_json := changes_json || jsonb_build_object('goal_name', jsonb_build_object('old', OLD.goal_name, 'new', NEW.goal_name));
				END IF;
			END IF;
			INSERT INTO contact_timeline (
				contact_id, operation, entity_type, kind, entity_id, changes, created_at
			) VALUES (
				NEW.contact_id, timeline_operation, 'custom_event', kind_value,
				NEW.external_id, changes_json, NEW.occurred_at
			);
			RETURN NEW;
		END;
		$$ LANGUAGE plpgsql;`
}
