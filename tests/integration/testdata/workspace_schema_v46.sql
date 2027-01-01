-- The schema of a workspace database at Notifuse 46: every statement the workspace
-- initializer ran at commit 4cea3b26 (version 46.0, before 47.0 brought the sending engine),
-- in order, separated by lines that read "-- statement". The v47 migration is tested on
-- workspaces built from it (migration_v47_test.go).
--
-- Never edit it: it is what the released version created. The monthly web analytics
-- partitions are those of the day it was dumped.
-- statement
CREATE TABLE IF NOT EXISTS contacts (
			id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
			email VARCHAR(255) NOT NULL CONSTRAINT contacts_email_key UNIQUE,
			external_id VARCHAR(255),
			timezone VARCHAR(50),
			language VARCHAR(50),
			first_name VARCHAR(255),
			last_name VARCHAR(255),
			full_name VARCHAR(255),
			phone VARCHAR(50),
			address_line_1 VARCHAR(255),
			address_line_2 VARCHAR(255),
			country VARCHAR(100),
			postcode VARCHAR(20),
			state VARCHAR(100),
			job_title VARCHAR(255),
			custom_string_1 VARCHAR(255),
			custom_string_2 VARCHAR(255),
			custom_string_3 VARCHAR(255),
			custom_string_4 VARCHAR(255),
			custom_string_5 VARCHAR(255),
			custom_number_1 DECIMAL,
			custom_number_2 DECIMAL,
			custom_number_3 DECIMAL,
			custom_number_4 DECIMAL,
			custom_number_5 DECIMAL,
			custom_datetime_1 TIMESTAMP WITH TIME ZONE,
			custom_datetime_2 TIMESTAMP WITH TIME ZONE,
			custom_datetime_3 TIMESTAMP WITH TIME ZONE,
			custom_datetime_4 TIMESTAMP WITH TIME ZONE,
			custom_datetime_5 TIMESTAMP WITH TIME ZONE,
			custom_json_1 JSONB,
			custom_json_2 JSONB,
			custom_json_3 JSONB,
			custom_json_4 JSONB,
			custom_json_5 JSONB,
			created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
			db_created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
			db_updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
			tracking_opens_consent VARCHAR(10),
			tracking_clicks_consent VARCHAR(10),
			tracking_consent_updated_at TIMESTAMPTZ,
			tracking_consent_source VARCHAR(50)
		)
-- statement
CREATE TABLE IF NOT EXISTS lists (
			id VARCHAR(32) PRIMARY KEY,
			name VARCHAR(255) NOT NULL,
			is_double_optin BOOLEAN NOT NULL DEFAULT FALSE,
			is_public BOOLEAN NOT NULL DEFAULT FALSE,
			description TEXT,
			double_optin_template JSONB,
			created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
			deleted_at TIMESTAMP WITH TIME ZONE
		)
-- statement
CREATE TABLE IF NOT EXISTS contact_lists (
			contact_id UUID NOT NULL,
			list_id VARCHAR(32) NOT NULL,
			status VARCHAR(20) NOT NULL,
			created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
			deleted_at TIMESTAMP WITH TIME ZONE,
			PRIMARY KEY (contact_id, list_id)
		)
-- statement
CREATE INDEX IF NOT EXISTS idx_contact_lists_list_id ON contact_lists(list_id)
-- statement
CREATE TABLE IF NOT EXISTS templates (
			id VARCHAR(32) NOT NULL,
			name VARCHAR(255) NOT NULL,
			version INTEGER NOT NULL,
			channel VARCHAR(20) NOT NULL,
			email JSONB,
			web JSONB,
			category VARCHAR(20) NOT NULL,
			template_macro_id VARCHAR(32),
			integration_id VARCHAR(255),
			test_data JSONB,
			settings JSONB,
			translations JSONB,
			created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
			deleted_at TIMESTAMP WITH TIME ZONE,
			PRIMARY KEY (id, version)
		)
-- statement
CREATE TABLE IF NOT EXISTS broadcasts (
			id VARCHAR(255) NOT NULL,
			workspace_id VARCHAR(32) NOT NULL,
			name VARCHAR(255) NOT NULL,
			status VARCHAR(20) NOT NULL,
			audience JSONB NOT NULL,
			schedule JSONB NOT NULL,
			test_settings JSONB NOT NULL,
			utm_parameters JSONB,
			metadata JSONB,
			winning_template VARCHAR(32),
			test_sent_at TIMESTAMP WITH TIME ZONE,
			winner_sent_at TIMESTAMP WITH TIME ZONE,
			test_phase_recipient_count INTEGER DEFAULT 0,
			winner_phase_recipient_count INTEGER DEFAULT 0,
			test_paused_seconds INTEGER NOT NULL DEFAULT 0,
			enqueued_count INTEGER DEFAULT 0,
			created_at TIMESTAMP WITH TIME ZONE NOT NULL,
			updated_at TIMESTAMP WITH TIME ZONE NOT NULL,
			started_at TIMESTAMP WITH TIME ZONE,
			completed_at TIMESTAMP WITH TIME ZONE,
			cancelled_at TIMESTAMP WITH TIME ZONE,
			paused_at TIMESTAMP WITH TIME ZONE,
			pause_reason TEXT,
			data_feed JSONB,
			tracking_mode VARCHAR(20),
			PRIMARY KEY (id)
		)
-- statement
CREATE TABLE IF NOT EXISTS message_history (
			id VARCHAR(255) NOT NULL PRIMARY KEY,
			-- The address the message was sent to, and the contact it was sent to, when
			-- the address was a contact
			contact_email VARCHAR(255) NOT NULL,
			contact_id UUID,
			external_id VARCHAR(255),
			smtp_message_id VARCHAR(255),
			broadcast_id VARCHAR(255),
			automation_id VARCHAR(36),
			transactional_notification_id VARCHAR(32),
			list_id VARCHAR(32),
			template_id VARCHAR(32) NOT NULL,
			template_version INTEGER NOT NULL,
			channel VARCHAR(20) NOT NULL,
			status_info VARCHAR(255),
			message_data JSONB NOT NULL,
			channel_options JSONB,
			attachments JSONB,
			clicked_links JSONB,
			sent_at TIMESTAMP WITH TIME ZONE NOT NULL,
			delivered_at TIMESTAMP WITH TIME ZONE,
			failed_at TIMESTAMP WITH TIME ZONE,
			opened_at TIMESTAMP WITH TIME ZONE,
			clicked_at TIMESTAMP WITH TIME ZONE,
			bounced_at TIMESTAMP WITH TIME ZONE,
			complained_at TIMESTAMP WITH TIME ZONE,
			unsubscribed_at TIMESTAMP WITH TIME ZONE,
			opens_tracked BOOLEAN,
			clicks_tracked BOOLEAN,
			created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP
		)
-- statement
CREATE INDEX IF NOT EXISTS idx_message_history_contact_email ON message_history(contact_email)
-- statement
CREATE INDEX IF NOT EXISTS idx_message_history_broadcast_id ON message_history(broadcast_id) WHERE broadcast_id IS NOT NULL
-- statement
CREATE INDEX IF NOT EXISTS idx_message_history_automation_id ON message_history(automation_id) WHERE automation_id IS NOT NULL
-- statement
CREATE INDEX IF NOT EXISTS idx_message_history_transactional_notification_id ON message_history(transactional_notification_id) WHERE transactional_notification_id IS NOT NULL
-- statement
CREATE INDEX IF NOT EXISTS idx_message_history_template_id ON message_history(template_id, template_version)
-- statement
CREATE INDEX IF NOT EXISTS idx_message_history_created_at_id ON message_history(created_at DESC, id DESC)
-- statement
CREATE INDEX IF NOT EXISTS idx_message_history_smtp_message_id ON message_history(smtp_message_id) WHERE smtp_message_id IS NOT NULL
-- statement
CREATE INDEX IF NOT EXISTS idx_message_history_failed_recent ON message_history(created_at DESC, id DESC) WHERE failed_at IS NOT NULL
-- statement
CREATE INDEX IF NOT EXISTS idx_message_history_bounced_recent ON message_history(created_at DESC, id DESC) WHERE bounced_at IS NOT NULL
-- statement
CREATE INDEX IF NOT EXISTS idx_message_history_complained_recent ON message_history(created_at DESC, id DESC) WHERE complained_at IS NOT NULL
-- statement
CREATE UNIQUE INDEX IF NOT EXISTS idx_message_history_external_id ON message_history(external_id) WHERE external_id IS NOT NULL
-- statement
CREATE TABLE IF NOT EXISTS transactional_notifications (
			id VARCHAR(32) NOT NULL PRIMARY KEY,
			name VARCHAR(255) NOT NULL,
			description TEXT,
			channels JSONB NOT NULL,
			tracking_settings JSONB,
			metadata JSONB,
			integration_id VARCHAR(255),
			created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
			deleted_at TIMESTAMP WITH TIME ZONE
		)
-- statement
CREATE TABLE IF NOT EXISTS inbound_webhook_events (
			id UUID PRIMARY KEY,
			type VARCHAR(50) NOT NULL,
			source VARCHAR(50) NOT NULL,
			integration_id VARCHAR(255) NOT NULL,
			recipient_email VARCHAR(255) NOT NULL,
			contact_id UUID,
			message_id VARCHAR(255),
			timestamp TIMESTAMP WITH TIME ZONE NOT NULL,
			raw_payload TEXT NOT NULL,
			bounce_type VARCHAR(100),
			bounce_category VARCHAR(100),
			bounce_diagnostic TEXT,
			complaint_feedback_type VARCHAR(100),
			created_at TIMESTAMP WITH TIME ZONE NOT NULL
		)
-- statement
CREATE INDEX IF NOT EXISTS inbound_webhook_events_message_id_idx ON inbound_webhook_events (message_id)
-- statement
CREATE INDEX IF NOT EXISTS inbound_webhook_events_type_idx ON inbound_webhook_events (type)
-- statement
CREATE INDEX IF NOT EXISTS inbound_webhook_events_timestamp_idx ON inbound_webhook_events (timestamp DESC)
-- statement
CREATE INDEX IF NOT EXISTS inbound_webhook_events_recipient_email_idx ON inbound_webhook_events (recipient_email)
-- statement
CREATE UNIQUE INDEX IF NOT EXISTS inbound_webhook_events_reply_dedup_idx ON inbound_webhook_events (integration_id, message_id) WHERE type IN ('reply', 'auto_reply') AND message_id IS NOT NULL
-- statement
CREATE INDEX IF NOT EXISTS idx_broadcasts_status_testing ON broadcasts(status) WHERE status IN ('testing', 'test_completed', 'winner_selected')
-- statement
CREATE TABLE IF NOT EXISTS contact_timeline (
			id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
			contact_id UUID NOT NULL,
			operation VARCHAR(20) NOT NULL,
			entity_type VARCHAR(50) NOT NULL,
			-- Wide enough for the longest kind the triggers build: 'custom_event.' plus an
			-- event_name of up to 100 chars. VARCHAR(50) truncated nothing — it aborted the
			-- custom_events insert outright, since the timeline writer is an AFTER INSERT trigger.
			kind VARCHAR(150) NOT NULL DEFAULT '',
			changes JSONB,
			entity_id VARCHAR(255),
			created_at TIMESTAMP WITH TIME ZONE NOT NULL,
			db_created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP
		)
-- statement
CREATE INDEX IF NOT EXISTS idx_contact_timeline_kind ON contact_timeline(kind)
-- statement
CREATE INDEX IF NOT EXISTS idx_contact_timeline_entity_id ON contact_timeline(entity_id) WHERE entity_id IS NOT NULL
-- statement
CREATE TABLE IF NOT EXISTS segments (
			id VARCHAR(32) PRIMARY KEY,
			name VARCHAR(255) NOT NULL,
			color VARCHAR(50) NOT NULL,
			tree JSONB NOT NULL,
			timezone VARCHAR(100) NOT NULL,
			version INTEGER NOT NULL,
			status VARCHAR(20) NOT NULL,
			generated_sql TEXT,
			generated_args JSONB,
			recompute_after TIMESTAMP WITH TIME ZONE,
			db_created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
			db_updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
			last_error JSONB,
			last_error_at TIMESTAMP WITH TIME ZONE
		)
-- statement
CREATE INDEX IF NOT EXISTS idx_segments_status ON segments(status)
-- statement
CREATE TABLE IF NOT EXISTS contact_segments (
			contact_id UUID NOT NULL,
			segment_id VARCHAR(32) NOT NULL,
			version INTEGER NOT NULL,
			matched_at TIMESTAMP WITH TIME ZONE NOT NULL,
			computed_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
			PRIMARY KEY (contact_id, segment_id)
		)
-- statement
CREATE INDEX IF NOT EXISTS idx_contact_segments_segment_id ON contact_segments(segment_id)
-- statement
CREATE INDEX IF NOT EXISTS idx_contact_segments_version ON contact_segments(segment_id, version)
-- statement
CREATE TABLE IF NOT EXISTS contact_segment_queue (
			contact_id UUID PRIMARY KEY,
			queued_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP
		)
-- statement
CREATE INDEX IF NOT EXISTS idx_contact_segment_queue_queued_at ON contact_segment_queue(queued_at ASC)
-- statement
CREATE TABLE IF NOT EXISTS message_attachments (
			checksum VARCHAR(64) PRIMARY KEY,
			content BYTEA NOT NULL,
			content_type VARCHAR(255),
			size_bytes BIGINT NOT NULL,
			created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP
		)
-- statement
CREATE TABLE IF NOT EXISTS blog_categories (
			id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
			slug VARCHAR(100) NOT NULL UNIQUE,
			settings JSONB NOT NULL DEFAULT '{}',
			created_at TIMESTAMP NOT NULL DEFAULT NOW(),
			updated_at TIMESTAMP NOT NULL DEFAULT NOW(),
			deleted_at TIMESTAMP
		)
-- statement
CREATE UNIQUE INDEX IF NOT EXISTS idx_blog_categories_slug ON blog_categories(slug) WHERE deleted_at IS NULL
-- statement
CREATE TABLE IF NOT EXISTS blog_posts (
			id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
			category_id UUID,
			slug VARCHAR(100) NOT NULL UNIQUE,
			settings JSONB NOT NULL DEFAULT '{}',
			published_at TIMESTAMP,
			created_at TIMESTAMP NOT NULL DEFAULT NOW(),
			updated_at TIMESTAMP NOT NULL DEFAULT NOW(),
			deleted_at TIMESTAMP
		)
-- statement
CREATE INDEX IF NOT EXISTS idx_blog_posts_published ON blog_posts(published_at DESC) WHERE deleted_at IS NULL AND published_at IS NOT NULL
-- statement
CREATE INDEX IF NOT EXISTS idx_blog_posts_category ON blog_posts(category_id) WHERE deleted_at IS NULL
-- statement
CREATE UNIQUE INDEX IF NOT EXISTS idx_blog_posts_slug ON blog_posts(slug) WHERE deleted_at IS NULL
-- statement
CREATE TABLE IF NOT EXISTS blog_themes (
			version INTEGER NOT NULL PRIMARY KEY,
			published_at TIMESTAMP,
			published_by_user_id TEXT,
			files JSONB NOT NULL DEFAULT '{}',
			notes TEXT,
			created_at TIMESTAMP NOT NULL DEFAULT NOW(),
			updated_at TIMESTAMP NOT NULL DEFAULT NOW()
		)
-- statement
CREATE UNIQUE INDEX IF NOT EXISTS idx_blog_themes_published ON blog_themes(version) WHERE published_at IS NOT NULL
-- statement
CREATE INDEX IF NOT EXISTS idx_blog_themes_version ON blog_themes(version DESC)
-- statement
CREATE TABLE IF NOT EXISTS custom_events (
			event_name VARCHAR(100) NOT NULL,
			external_id VARCHAR(255) NOT NULL,
			contact_id UUID NOT NULL,
			properties JSONB NOT NULL DEFAULT '{}'::jsonb,
			occurred_at TIMESTAMPTZ NOT NULL,
			source VARCHAR(50) NOT NULL DEFAULT 'api',
			integration_id VARCHAR(32),
			-- Goal tracking fields
			goal_name VARCHAR(100) DEFAULT NULL,
			goal_type VARCHAR(20) DEFAULT NULL,
			goal_value DECIMAL(15,2) DEFAULT NULL,
			-- Soft delete
			deleted_at TIMESTAMPTZ DEFAULT NULL,
			-- Timestamps
			created_at TIMESTAMPTZ DEFAULT NOW(),
			updated_at TIMESTAMPTZ DEFAULT NOW(),
			PRIMARY KEY (event_name, external_id)
		)
-- statement
CREATE INDEX IF NOT EXISTS idx_custom_events_external_id ON custom_events(external_id)
-- statement
CREATE INDEX IF NOT EXISTS idx_custom_events_integration_id ON custom_events(integration_id) WHERE integration_id IS NOT NULL
-- statement
CREATE INDEX IF NOT EXISTS idx_custom_events_properties ON custom_events USING GIN (properties jsonb_path_ops)
-- statement
CREATE INDEX IF NOT EXISTS idx_custom_events_deleted ON custom_events(deleted_at) WHERE deleted_at IS NOT NULL
-- statement
CREATE TABLE IF NOT EXISTS webhook_subscriptions (
			id VARCHAR(32) PRIMARY KEY,
			name VARCHAR(255) NOT NULL,
			url TEXT NOT NULL,
			secret VARCHAR(64) NOT NULL,
			settings JSONB NOT NULL DEFAULT '{}'::jsonb,
			enabled BOOLEAN DEFAULT true,
			-- NULL means a user created this by hand; a value names the
			-- integration that created it, so the console can label the row and
			-- a dead endpoint can be deleted rather than merely disabled.
			source VARCHAR(32),
			-- Back-to-back delivery failures, reset by the first success. The
			-- only garbage collector for a dead endpoint that does not depend on
			-- that endpoint telling us it is dead.
			consecutive_failures INT NOT NULL DEFAULT 0,
			-- When the current run of failures started. The counter alone cannot
			-- retire an endpoint: a hundred deliveries go out per poll, so a
			-- receiver that is restarting can fail twenty of them in ten seconds.
			-- The threshold is only allowed to act once this shows the endpoint
			-- has been failing for longer than one delivery's own retry ladder.
			failing_since TIMESTAMPTZ,
			disabled_reason TEXT,
			created_at TIMESTAMPTZ DEFAULT NOW(),
			updated_at TIMESTAMPTZ DEFAULT NOW(),
			last_delivery_at TIMESTAMPTZ
		)
-- statement
CREATE INDEX IF NOT EXISTS idx_webhook_subscriptions_enabled ON webhook_subscriptions(enabled) WHERE enabled = true
-- statement
CREATE TABLE IF NOT EXISTS webhook_deliveries (
			id VARCHAR(36) PRIMARY KEY,
			subscription_id VARCHAR(32) NOT NULL,
			event_type VARCHAR(100) NOT NULL,
			payload JSONB NOT NULL,
			status VARCHAR(20) DEFAULT 'pending',
			attempts INT DEFAULT 0,
			max_attempts INT DEFAULT 10,
			next_attempt_at TIMESTAMPTZ DEFAULT NOW(),
			last_attempt_at TIMESTAMPTZ,
			delivered_at TIMESTAMPTZ,
			last_response_status INT,
			last_response_body TEXT,
			last_error TEXT,
			-- When a worker took the row. Doubles as the lease clock: a row still
			-- in 'delivering' well past the HTTP timeout belongs to a worker that
			-- died mid-flight and must be returned to 'pending'.
			claimed_at TIMESTAMPTZ,
			created_at TIMESTAMPTZ DEFAULT NOW(),
			-- Named explicitly rather than left to PostgreSQL's auto-naming: the
			-- v39 migration adds the same constraint to existing workspaces and
			-- looks it up by name to stay idempotent, so the two must agree.
			-- Without the cascade, deleting a subscription strands its queued
			-- deliveries, and every one of them keeps matching the pending
			-- predicate for the whole retention window.
			CONSTRAINT webhook_deliveries_subscription_id_fkey
				FOREIGN KEY (subscription_id) REFERENCES webhook_subscriptions(id) ON DELETE CASCADE
		)
-- statement
CREATE INDEX IF NOT EXISTS idx_webhook_deliveries_pending ON webhook_deliveries(next_attempt_at) WHERE status IN ('pending', 'failed') AND attempts < max_attempts
-- statement
CREATE INDEX IF NOT EXISTS idx_webhook_deliveries_subscription ON webhook_deliveries(subscription_id, created_at DESC)
-- statement
CREATE INDEX IF NOT EXISTS idx_webhook_deliveries_status ON webhook_deliveries(status)
-- statement
CREATE INDEX IF NOT EXISTS idx_webhook_deliveries_claimed ON webhook_deliveries(claimed_at) WHERE status = 'delivering'
-- statement
CREATE TABLE IF NOT EXISTS automations (
			id VARCHAR(36) PRIMARY KEY,
			workspace_id VARCHAR(36) NOT NULL,
			name VARCHAR(255) NOT NULL,
			status VARCHAR(20) DEFAULT 'draft',
			list_id VARCHAR(36),
			exit_on_reply BOOLEAN NOT NULL DEFAULT false,
			trigger_config JSONB NOT NULL,
			trigger_sql TEXT,
			root_node_id VARCHAR(36),
			nodes JSONB DEFAULT '[]',
			stats JSONB DEFAULT '{}',
			created_at TIMESTAMPTZ DEFAULT NOW(),
			updated_at TIMESTAMPTZ DEFAULT NOW(),
			deleted_at TIMESTAMPTZ
		)
-- statement
CREATE INDEX IF NOT EXISTS idx_automations_workspace_status ON automations(workspace_id, status) WHERE deleted_at IS NULL
-- statement
CREATE INDEX IF NOT EXISTS idx_automations_list ON automations(list_id, status)
-- statement
CREATE TABLE IF NOT EXISTS contact_automations (
			id VARCHAR(36) PRIMARY KEY,
			automation_id VARCHAR(36) NOT NULL REFERENCES automations(id),
			contact_id UUID NOT NULL,
			current_node_id VARCHAR(36),
			status VARCHAR(20) DEFAULT 'active',
			exit_reason VARCHAR(50),
			entered_at TIMESTAMPTZ DEFAULT NOW(),
			scheduled_at TIMESTAMPTZ,
			context JSONB DEFAULT '{}',
			retry_count INTEGER DEFAULT 0,
			last_error TEXT,
			last_retry_at TIMESTAMPTZ,
			max_retries INTEGER DEFAULT 3,
			CONSTRAINT contact_automations_automation_id_contact_id_entered_at_key UNIQUE (automation_id, contact_id, entered_at)
		)
-- statement
CREATE INDEX IF NOT EXISTS idx_contact_automations_scheduled ON contact_automations(scheduled_at) WHERE status = 'active' AND scheduled_at IS NOT NULL
-- statement
CREATE INDEX IF NOT EXISTS idx_contact_automations_automation ON contact_automations(automation_id, status)
-- statement
CREATE TABLE IF NOT EXISTS automation_node_executions (
			id VARCHAR(36) PRIMARY KEY,
			contact_automation_id VARCHAR(36) NOT NULL REFERENCES contact_automations(id) ON DELETE CASCADE,
			automation_id VARCHAR(36),
			node_id VARCHAR(36) NOT NULL,
			node_type VARCHAR(50) NOT NULL,
			action VARCHAR(20) NOT NULL,
			entered_at TIMESTAMPTZ DEFAULT NOW(),
			completed_at TIMESTAMPTZ,
			duration_ms INTEGER,
			output JSONB DEFAULT '{}',
			error TEXT
		)
-- statement
CREATE INDEX IF NOT EXISTS idx_node_executions_contact_automation ON automation_node_executions(contact_automation_id, entered_at DESC)
-- statement
CREATE INDEX IF NOT EXISTS idx_node_executions_automation ON automation_node_executions(automation_id, node_id, action)
-- statement
CREATE TABLE IF NOT EXISTS automation_trigger_log (
			id VARCHAR(36) PRIMARY KEY,
			automation_id VARCHAR(36) NOT NULL REFERENCES automations(id),
			contact_id UUID NOT NULL,
			triggered_at TIMESTAMPTZ DEFAULT NOW(),
			CONSTRAINT automation_trigger_log_automation_id_contact_id_key UNIQUE (automation_id, contact_id)
		)
-- statement
CREATE INDEX IF NOT EXISTS idx_trigger_log_automation ON automation_trigger_log(automation_id, triggered_at DESC)
-- statement
CREATE TABLE IF NOT EXISTS email_queue (
			id VARCHAR(36) PRIMARY KEY,
			status VARCHAR(20) NOT NULL DEFAULT 'pending',
			priority INTEGER NOT NULL DEFAULT 5,
			source_type VARCHAR(20) NOT NULL,
			source_id VARCHAR(36) NOT NULL,
			integration_id VARCHAR(36) NOT NULL,
			provider_kind VARCHAR(20) NOT NULL,
			contact_email VARCHAR(255) NOT NULL,
			contact_id UUID,
			message_id VARCHAR(100) NOT NULL,
			template_id VARCHAR(36) NOT NULL,
			payload JSONB NOT NULL,
			attempts INTEGER NOT NULL DEFAULT 0,
			max_attempts INTEGER NOT NULL DEFAULT 3,
			last_error TEXT,
			next_retry_at TIMESTAMPTZ,
			created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
			updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
			processed_at TIMESTAMPTZ
		)
-- statement
CREATE INDEX IF NOT EXISTS idx_email_queue_pending ON email_queue(priority ASC, created_at ASC) WHERE status = 'pending'
-- statement
CREATE INDEX IF NOT EXISTS idx_email_queue_next_retry ON email_queue(next_retry_at) WHERE status = 'pending' AND next_retry_at IS NOT NULL
-- statement
CREATE INDEX IF NOT EXISTS idx_email_queue_retry ON email_queue(next_retry_at) WHERE status = 'failed' AND attempts < max_attempts
-- statement
CREATE INDEX IF NOT EXISTS idx_email_queue_source ON email_queue(source_type, source_id, status)
-- statement
CREATE INDEX IF NOT EXISTS idx_email_queue_integration ON email_queue(integration_id, status)
-- statement
CREATE UNIQUE INDEX IF NOT EXISTS contacts_external_id_key ON contacts(external_id) WHERE external_id IS NOT NULL
-- statement
CREATE INDEX IF NOT EXISTS idx_contact_timeline_contact_created_at ON contact_timeline(contact_id, created_at DESC, id DESC)
-- statement
CREATE INDEX IF NOT EXISTS idx_custom_events_contact_id ON custom_events(contact_id, occurred_at DESC) WHERE deleted_at IS NULL
-- statement
CREATE INDEX IF NOT EXISTS idx_custom_events_goal_type ON custom_events(contact_id, goal_type, occurred_at DESC) WHERE goal_type IS NOT NULL AND deleted_at IS NULL
-- statement
CREATE INDEX IF NOT EXISTS idx_custom_events_purchases ON custom_events(contact_id, goal_value, occurred_at) WHERE goal_type = 'purchase' AND deleted_at IS NULL
-- statement
CREATE INDEX IF NOT EXISTS idx_contact_automations_contact ON contact_automations(contact_id, status)
-- statement
CREATE INDEX IF NOT EXISTS idx_trigger_log_contact ON automation_trigger_log(contact_id, automation_id)
-- statement
CREATE INDEX IF NOT EXISTS idx_message_history_contact_id ON message_history(contact_id)
-- statement
CREATE INDEX IF NOT EXISTS idx_email_queue_contact_id ON email_queue(contact_id) WHERE contact_id IS NOT NULL
-- statement
CREATE INDEX IF NOT EXISTS inbound_webhook_events_contact_id_idx ON inbound_webhook_events(contact_id) WHERE contact_id IS NOT NULL
-- statement
CREATE TABLE IF NOT EXISTS web_sessions (
	session_date DATE NOT NULL,
	id UUID NOT NULL,
	beat_seq BIGINT NOT NULL DEFAULT 0,
	created_at TIMESTAMPTZ NOT NULL,
	updated_at TIMESTAMPTZ NOT NULL,
	duration_ms INTEGER NOT NULL DEFAULT 0,
	pageview_count SMALLINT NOT NULL DEFAULT 1,
	median_page_duration_ms INTEGER NOT NULL DEFAULT 0,
	max_scroll SMALLINT NOT NULL DEFAULT 0,
	goal_count SMALLINT NOT NULL DEFAULT 0,
	goal_value REAL NOT NULL DEFAULT 0,
	exit_path TEXT NOT NULL DEFAULT '',
	referrer TEXT NOT NULL DEFAULT '',
	referrer_domain TEXT NOT NULL DEFAULT '',
	referrer_path TEXT NOT NULL DEFAULT '',
	is_direct BOOLEAN NOT NULL DEFAULT FALSE,
	landing_page TEXT NOT NULL DEFAULT '',
	landing_domain TEXT NOT NULL DEFAULT '',
	landing_path TEXT NOT NULL DEFAULT '',
	utm_source TEXT NOT NULL DEFAULT '',
	utm_medium TEXT NOT NULL DEFAULT '',
	utm_campaign TEXT NOT NULL DEFAULT '',
	utm_term TEXT NOT NULL DEFAULT '',
	utm_content TEXT NOT NULL DEFAULT '',
	utm_id TEXT NOT NULL DEFAULT '',
	utm_id_from TEXT NOT NULL DEFAULT '',
	channel TEXT NOT NULL DEFAULT '',
	channel_group TEXT NOT NULL DEFAULT '',
	custom_1 TEXT NOT NULL DEFAULT '',
	custom_2 TEXT NOT NULL DEFAULT '',
	custom_3 TEXT NOT NULL DEFAULT '',
	custom_4 TEXT NOT NULL DEFAULT '',
	custom_5 TEXT NOT NULL DEFAULT '',
	custom_6 TEXT NOT NULL DEFAULT '',
	custom_7 TEXT NOT NULL DEFAULT '',
	custom_8 TEXT NOT NULL DEFAULT '',
	custom_9 TEXT NOT NULL DEFAULT '',
	custom_10 TEXT NOT NULL DEFAULT '',
	screen_width SMALLINT NOT NULL DEFAULT 0,
	screen_height SMALLINT NOT NULL DEFAULT 0,
	viewport_width SMALLINT NOT NULL DEFAULT 0,
	viewport_height SMALLINT NOT NULL DEFAULT 0,
	device TEXT NOT NULL DEFAULT '',
	browser TEXT NOT NULL DEFAULT '',
	browser_type TEXT NOT NULL DEFAULT '',
	os TEXT NOT NULL DEFAULT '',
	user_agent TEXT NOT NULL DEFAULT '',
	connection_type TEXT NOT NULL DEFAULT '',
	language TEXT NOT NULL DEFAULT '',
	timezone TEXT NOT NULL DEFAULT '',
	country TEXT NOT NULL DEFAULT '',
	region TEXT NOT NULL DEFAULT '',
	city TEXT NOT NULL DEFAULT '',
	latitude REAL,
	longitude REAL,
	contact_email TEXT,
	contact_id UUID,
	sdk_version TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (session_date, id)
) PARTITION BY RANGE (session_date)
-- statement
CREATE INDEX IF NOT EXISTS idx_web_sessions_created_at_brin ON web_sessions USING BRIN (created_at)
-- statement
CREATE INDEX IF NOT EXISTS idx_web_sessions_contact_email ON web_sessions (contact_email) WHERE contact_email IS NOT NULL
-- statement
CREATE INDEX IF NOT EXISTS idx_web_sessions_updated_at_brin ON web_sessions USING BRIN (updated_at)
-- statement
CREATE TABLE IF NOT EXISTS web_pages (
	session_date DATE NOT NULL,
	session_id UUID NOT NULL,
	tab_id BIGINT NOT NULL DEFAULT 0,
	page_number SMALLINT NOT NULL,
	beat_seq BIGINT NOT NULL DEFAULT 0,
	path TEXT NOT NULL DEFAULT '',
	entered_at TIMESTAMPTZ NOT NULL,
	exited_at TIMESTAMPTZ NOT NULL,
	duration_ms INTEGER NOT NULL DEFAULT 0,
	max_scroll SMALLINT NOT NULL DEFAULT 0,
	is_landing BOOLEAN NOT NULL DEFAULT FALSE,
	is_exit BOOLEAN NOT NULL DEFAULT FALSE,
	entry_type TEXT NOT NULL DEFAULT 'navigation',
	contact_email TEXT,
	contact_id UUID,
	PRIMARY KEY (session_date, session_id, tab_id, page_number)
) PARTITION BY RANGE (session_date)
-- statement
CREATE INDEX IF NOT EXISTS idx_web_pages_entered_at_brin ON web_pages USING BRIN (entered_at)
-- statement
CREATE INDEX IF NOT EXISTS idx_web_pages_contact_email ON web_pages (contact_email) WHERE contact_email IS NOT NULL
-- statement
CREATE TABLE IF NOT EXISTS web_goals (
	session_date DATE NOT NULL,
	session_id UUID NOT NULL,
	tab_id BIGINT NOT NULL DEFAULT 0,
	goal_name TEXT NOT NULL,
	client_ts_ms BIGINT NOT NULL,
	beat_seq BIGINT NOT NULL DEFAULT 0,
	goal_at TIMESTAMPTZ NOT NULL,
	goal_value REAL NOT NULL DEFAULT 0,
	goal_type TEXT NOT NULL DEFAULT '',
	path TEXT NOT NULL DEFAULT '',
	page_number SMALLINT NOT NULL DEFAULT 1,
	properties JSONB,
	referrer TEXT NOT NULL DEFAULT '',
	referrer_domain TEXT NOT NULL DEFAULT '',
	referrer_path TEXT NOT NULL DEFAULT '',
	is_direct BOOLEAN NOT NULL DEFAULT FALSE,
	landing_page TEXT NOT NULL DEFAULT '',
	landing_domain TEXT NOT NULL DEFAULT '',
	landing_path TEXT NOT NULL DEFAULT '',
	utm_source TEXT NOT NULL DEFAULT '',
	utm_medium TEXT NOT NULL DEFAULT '',
	utm_campaign TEXT NOT NULL DEFAULT '',
	utm_term TEXT NOT NULL DEFAULT '',
	utm_content TEXT NOT NULL DEFAULT '',
	utm_id TEXT NOT NULL DEFAULT '',
	utm_id_from TEXT NOT NULL DEFAULT '',
	channel TEXT NOT NULL DEFAULT '',
	channel_group TEXT NOT NULL DEFAULT '',
	custom_1 TEXT NOT NULL DEFAULT '',
	custom_2 TEXT NOT NULL DEFAULT '',
	custom_3 TEXT NOT NULL DEFAULT '',
	custom_4 TEXT NOT NULL DEFAULT '',
	custom_5 TEXT NOT NULL DEFAULT '',
	custom_6 TEXT NOT NULL DEFAULT '',
	custom_7 TEXT NOT NULL DEFAULT '',
	custom_8 TEXT NOT NULL DEFAULT '',
	custom_9 TEXT NOT NULL DEFAULT '',
	custom_10 TEXT NOT NULL DEFAULT '',
	screen_width SMALLINT NOT NULL DEFAULT 0,
	screen_height SMALLINT NOT NULL DEFAULT 0,
	viewport_width SMALLINT NOT NULL DEFAULT 0,
	viewport_height SMALLINT NOT NULL DEFAULT 0,
	device TEXT NOT NULL DEFAULT '',
	browser TEXT NOT NULL DEFAULT '',
	browser_type TEXT NOT NULL DEFAULT '',
	os TEXT NOT NULL DEFAULT '',
	user_agent TEXT NOT NULL DEFAULT '',
	connection_type TEXT NOT NULL DEFAULT '',
	language TEXT NOT NULL DEFAULT '',
	timezone TEXT NOT NULL DEFAULT '',
	country TEXT NOT NULL DEFAULT '',
	region TEXT NOT NULL DEFAULT '',
	city TEXT NOT NULL DEFAULT '',
	latitude REAL,
	longitude REAL,
	contact_email TEXT,
	contact_id UUID,
	PRIMARY KEY (session_date, session_id, tab_id, goal_name, client_ts_ms)
) PARTITION BY RANGE (session_date)
-- statement
CREATE INDEX IF NOT EXISTS idx_web_goals_goal_at_brin ON web_goals USING BRIN (goal_at)
-- statement
CREATE INDEX IF NOT EXISTS idx_web_goals_contact_email ON web_goals (contact_email) WHERE contact_email IS NOT NULL
-- statement
CREATE INDEX IF NOT EXISTS idx_web_sessions_contact_id ON web_sessions (contact_id) WHERE contact_id IS NOT NULL
-- statement
CREATE INDEX IF NOT EXISTS idx_web_pages_contact_id ON web_pages (contact_id) WHERE contact_id IS NOT NULL
-- statement
CREATE INDEX IF NOT EXISTS idx_web_goals_contact_id ON web_goals (contact_id) WHERE contact_id IS NOT NULL
-- statement
CREATE TABLE IF NOT EXISTS annotations (
	id VARCHAR(32) PRIMARY KEY,
	annotated_at TIMESTAMPTZ NOT NULL,
	timezone VARCHAR(64) NOT NULL DEFAULT 'UTC',
	title VARCHAR(100) NOT NULL,
	description TEXT NOT NULL DEFAULT '',
	color VARCHAR(7) NOT NULL DEFAULT '#3b82f6',
	source VARCHAR(20) NOT NULL DEFAULT 'manual',
	source_id VARCHAR(255),
	created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
	updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
)
-- statement
CREATE INDEX IF NOT EXISTS idx_annotations_annotated_at ON annotations (annotated_at DESC)
-- statement
CREATE UNIQUE INDEX IF NOT EXISTS idx_annotations_source
	ON annotations (source, source_id) WHERE source_id IS NOT NULL
-- statement
CREATE TABLE IF NOT EXISTS companies (
	id VARCHAR(32) PRIMARY KEY,
	external_id VARCHAR(255),
	name VARCHAR(255) NOT NULL,
	industry VARCHAR(100),
	employee_count INTEGER,
	annual_revenue DECIMAL,
	phone VARCHAR(50),
	address_line_1 VARCHAR(255),
	address_line_2 VARCHAR(255),
	postcode VARCHAR(20),
	city VARCHAR(100),
	state VARCHAR(100),
	country VARCHAR(100),
	custom_string_1 VARCHAR(255),
	custom_string_2 VARCHAR(255),
	custom_string_3 VARCHAR(255),
	custom_string_4 VARCHAR(255),
	custom_string_5 VARCHAR(255),
	custom_number_1 DECIMAL,
	custom_number_2 DECIMAL,
	custom_number_3 DECIMAL,
	custom_number_4 DECIMAL,
	custom_number_5 DECIMAL,
	custom_datetime_1 TIMESTAMPTZ,
	custom_datetime_2 TIMESTAMPTZ,
	custom_datetime_3 TIMESTAMPTZ,
	custom_datetime_4 TIMESTAMPTZ,
	custom_datetime_5 TIMESTAMPTZ,
	custom_json_1 JSONB,
	custom_json_2 JSONB,
	custom_json_3 JSONB,
	custom_json_4 JSONB,
	custom_json_5 JSONB,
	segment_refresh_revision BIGINT NOT NULL DEFAULT 0,
	segment_swept_revision BIGINT NOT NULL DEFAULT 0,
	segment_refresh_cursor UUID,
	deleting_at TIMESTAMPTZ,
	created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
	updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
	db_created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
	db_updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
)
-- statement
CREATE UNIQUE INDEX IF NOT EXISTS idx_companies_external_id ON companies(external_id) WHERE external_id IS NOT NULL AND deleting_at IS NULL
-- statement
CREATE INDEX IF NOT EXISTS idx_companies_created_at_id ON companies(created_at DESC, id DESC)
-- statement
CREATE INDEX IF NOT EXISTS idx_companies_segment_refresh ON companies(id) WHERE deleting_at IS NULL AND (segment_refresh_revision > segment_swept_revision OR segment_refresh_cursor IS NOT NULL)
-- statement
CREATE INDEX IF NOT EXISTS idx_companies_deleting ON companies(deleting_at, id) WHERE deleting_at IS NOT NULL
-- statement
CREATE TABLE IF NOT EXISTS company_domains (
	domain VARCHAR(255) PRIMARY KEY,
	company_id VARCHAR(32) NOT NULL,
	is_primary BOOLEAN NOT NULL DEFAULT FALSE,
	created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
)
-- statement
CREATE INDEX IF NOT EXISTS idx_company_domains_company_id ON company_domains(company_id)
-- statement
CREATE UNIQUE INDEX IF NOT EXISTS idx_company_domains_primary ON company_domains(company_id) WHERE is_primary
-- statement
DO $$
BEGIN
	IF NOT EXISTS (
		SELECT 1 FROM pg_constraint
		WHERE conname = 'company_domains_company_id_fkey' AND conrelid = 'company_domains'::regclass
	) THEN
		ALTER TABLE company_domains ADD CONSTRAINT company_domains_company_id_fkey
			FOREIGN KEY (company_id) REFERENCES companies(id) ON DELETE CASCADE;
	END IF;
END $$
-- statement
CREATE TABLE IF NOT EXISTS contact_companies (
	contact_id UUID NOT NULL,
	company_id VARCHAR(32) NOT NULL,
	is_primary BOOLEAN NOT NULL DEFAULT FALSE,
	role VARCHAR(100),
	source VARCHAR(20) NOT NULL,
	created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
	updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
	PRIMARY KEY (contact_id, company_id)
)
-- statement
CREATE UNIQUE INDEX IF NOT EXISTS idx_contact_companies_primary ON contact_companies(contact_id) WHERE is_primary
-- statement
CREATE INDEX IF NOT EXISTS idx_contact_companies_company ON contact_companies(company_id, contact_id)
-- statement
DO $$
BEGIN
	IF NOT EXISTS (
		SELECT 1 FROM pg_constraint
		WHERE conname = 'contact_companies_company_id_fkey' AND conrelid = 'contact_companies'::regclass
	) THEN
		ALTER TABLE contact_companies ADD CONSTRAINT contact_companies_company_id_fkey
			FOREIGN KEY (company_id) REFERENCES companies(id) ON DELETE NO ACTION;
	END IF;
END $$
-- statement
CREATE TABLE IF NOT EXISTS monthly_usage (
	period_month DATE PRIMARY KEY,
	pageviews BIGINT NOT NULL DEFAULT 0,
	timeline_entries BIGINT NOT NULL DEFAULT 0,
	computed_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
	created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
	updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
)
-- statement
CREATE INDEX IF NOT EXISTS idx_contact_timeline_billable
	ON contact_timeline (created_at)
	WHERE entity_type NOT IN ('web_page', 'web_session')
-- statement
CREATE TABLE IF NOT EXISTS web_sessions_y2026m12 PARTITION OF web_sessions FOR VALUES FROM ('2026-12-01') TO ('2027-01-01') WITH (fillfactor = 85)
-- statement
CREATE TABLE IF NOT EXISTS web_pages_y2026m12 PARTITION OF web_pages FOR VALUES FROM ('2026-12-01') TO ('2027-01-01') WITH (fillfactor = 85)
-- statement
CREATE TABLE IF NOT EXISTS web_goals_y2026m12 PARTITION OF web_goals FOR VALUES FROM ('2026-12-01') TO ('2027-01-01') WITH (fillfactor = 85)
-- statement
CREATE TABLE IF NOT EXISTS web_sessions_y2027m01 PARTITION OF web_sessions FOR VALUES FROM ('2027-01-01') TO ('2027-02-01') WITH (fillfactor = 85)
-- statement
CREATE TABLE IF NOT EXISTS web_pages_y2027m01 PARTITION OF web_pages FOR VALUES FROM ('2027-01-01') TO ('2027-02-01') WITH (fillfactor = 85)
-- statement
CREATE TABLE IF NOT EXISTS web_goals_y2027m01 PARTITION OF web_goals FOR VALUES FROM ('2027-01-01') TO ('2027-02-01') WITH (fillfactor = 85)
-- statement
CREATE OR REPLACE FUNCTION track_contact_changes()
		RETURNS TRIGGER AS $$
		DECLARE
			changes_json JSONB := '{}'::jsonb;
			op VARCHAR(20);
		BEGIN
			IF TG_OP = 'INSERT' THEN
				op := 'insert';
				changes_json := NULL;
			ELSIF TG_OP = 'UPDATE' THEN
				op := 'update';
				IF OLD.email IS DISTINCT FROM NEW.email THEN changes_json := changes_json || jsonb_build_object('email', jsonb_build_object('old', OLD.email, 'new', NEW.email)); END IF;
				IF OLD.external_id IS DISTINCT FROM NEW.external_id THEN changes_json := changes_json || jsonb_build_object('external_id', jsonb_build_object('old', OLD.external_id, 'new', NEW.external_id)); END IF;
				IF OLD.timezone IS DISTINCT FROM NEW.timezone THEN changes_json := changes_json || jsonb_build_object('timezone', jsonb_build_object('old', OLD.timezone, 'new', NEW.timezone)); END IF;
				IF OLD.language IS DISTINCT FROM NEW.language THEN changes_json := changes_json || jsonb_build_object('language', jsonb_build_object('old', OLD.language, 'new', NEW.language)); END IF;
				IF OLD.first_name IS DISTINCT FROM NEW.first_name THEN changes_json := changes_json || jsonb_build_object('first_name', jsonb_build_object('old', OLD.first_name, 'new', NEW.first_name)); END IF;
				IF OLD.last_name IS DISTINCT FROM NEW.last_name THEN changes_json := changes_json || jsonb_build_object('last_name', jsonb_build_object('old', OLD.last_name, 'new', NEW.last_name)); END IF;
				IF OLD.full_name IS DISTINCT FROM NEW.full_name THEN changes_json := changes_json || jsonb_build_object('full_name', jsonb_build_object('old', OLD.full_name, 'new', NEW.full_name)); END IF;
				IF OLD.phone IS DISTINCT FROM NEW.phone THEN changes_json := changes_json || jsonb_build_object('phone', jsonb_build_object('old', OLD.phone, 'new', NEW.phone)); END IF;
				IF OLD.address_line_1 IS DISTINCT FROM NEW.address_line_1 THEN changes_json := changes_json || jsonb_build_object('address_line_1', jsonb_build_object('old', OLD.address_line_1, 'new', NEW.address_line_1)); END IF;
				IF OLD.address_line_2 IS DISTINCT FROM NEW.address_line_2 THEN changes_json := changes_json || jsonb_build_object('address_line_2', jsonb_build_object('old', OLD.address_line_2, 'new', NEW.address_line_2)); END IF;
				IF OLD.country IS DISTINCT FROM NEW.country THEN changes_json := changes_json || jsonb_build_object('country', jsonb_build_object('old', OLD.country, 'new', NEW.country)); END IF;
				IF OLD.postcode IS DISTINCT FROM NEW.postcode THEN changes_json := changes_json || jsonb_build_object('postcode', jsonb_build_object('old', OLD.postcode, 'new', NEW.postcode)); END IF;
				IF OLD.state IS DISTINCT FROM NEW.state THEN changes_json := changes_json || jsonb_build_object('state', jsonb_build_object('old', OLD.state, 'new', NEW.state)); END IF;
				IF OLD.job_title IS DISTINCT FROM NEW.job_title THEN changes_json := changes_json || jsonb_build_object('job_title', jsonb_build_object('old', OLD.job_title, 'new', NEW.job_title)); END IF;
				IF OLD.custom_string_1 IS DISTINCT FROM NEW.custom_string_1 THEN changes_json := changes_json || jsonb_build_object('custom_string_1', jsonb_build_object('old', OLD.custom_string_1, 'new', NEW.custom_string_1)); END IF;
				IF OLD.custom_string_2 IS DISTINCT FROM NEW.custom_string_2 THEN changes_json := changes_json || jsonb_build_object('custom_string_2', jsonb_build_object('old', OLD.custom_string_2, 'new', NEW.custom_string_2)); END IF;
				IF OLD.custom_string_3 IS DISTINCT FROM NEW.custom_string_3 THEN changes_json := changes_json || jsonb_build_object('custom_string_3', jsonb_build_object('old', OLD.custom_string_3, 'new', NEW.custom_string_3)); END IF;
				IF OLD.custom_string_4 IS DISTINCT FROM NEW.custom_string_4 THEN changes_json := changes_json || jsonb_build_object('custom_string_4', jsonb_build_object('old', OLD.custom_string_4, 'new', NEW.custom_string_4)); END IF;
				IF OLD.custom_string_5 IS DISTINCT FROM NEW.custom_string_5 THEN changes_json := changes_json || jsonb_build_object('custom_string_5', jsonb_build_object('old', OLD.custom_string_5, 'new', NEW.custom_string_5)); END IF;
				IF OLD.custom_number_1 IS DISTINCT FROM NEW.custom_number_1 THEN changes_json := changes_json || jsonb_build_object('custom_number_1', jsonb_build_object('old', OLD.custom_number_1, 'new', NEW.custom_number_1)); END IF;
				IF OLD.custom_number_2 IS DISTINCT FROM NEW.custom_number_2 THEN changes_json := changes_json || jsonb_build_object('custom_number_2', jsonb_build_object('old', OLD.custom_number_2, 'new', NEW.custom_number_2)); END IF;
				IF OLD.custom_number_3 IS DISTINCT FROM NEW.custom_number_3 THEN changes_json := changes_json || jsonb_build_object('custom_number_3', jsonb_build_object('old', OLD.custom_number_3, 'new', NEW.custom_number_3)); END IF;
				IF OLD.custom_number_4 IS DISTINCT FROM NEW.custom_number_4 THEN changes_json := changes_json || jsonb_build_object('custom_number_4', jsonb_build_object('old', OLD.custom_number_4, 'new', NEW.custom_number_4)); END IF;
				IF OLD.custom_number_5 IS DISTINCT FROM NEW.custom_number_5 THEN changes_json := changes_json || jsonb_build_object('custom_number_5', jsonb_build_object('old', OLD.custom_number_5, 'new', NEW.custom_number_5)); END IF;
				IF OLD.custom_datetime_1 IS DISTINCT FROM NEW.custom_datetime_1 THEN changes_json := changes_json || jsonb_build_object('custom_datetime_1', jsonb_build_object('old', OLD.custom_datetime_1, 'new', NEW.custom_datetime_1)); END IF;
				IF OLD.custom_datetime_2 IS DISTINCT FROM NEW.custom_datetime_2 THEN changes_json := changes_json || jsonb_build_object('custom_datetime_2', jsonb_build_object('old', OLD.custom_datetime_2, 'new', NEW.custom_datetime_2)); END IF;
				IF OLD.custom_datetime_3 IS DISTINCT FROM NEW.custom_datetime_3 THEN changes_json := changes_json || jsonb_build_object('custom_datetime_3', jsonb_build_object('old', OLD.custom_datetime_3, 'new', NEW.custom_datetime_3)); END IF;
				IF OLD.custom_datetime_4 IS DISTINCT FROM NEW.custom_datetime_4 THEN changes_json := changes_json || jsonb_build_object('custom_datetime_4', jsonb_build_object('old', OLD.custom_datetime_4, 'new', NEW.custom_datetime_4)); END IF;
				IF OLD.custom_datetime_5 IS DISTINCT FROM NEW.custom_datetime_5 THEN changes_json := changes_json || jsonb_build_object('custom_datetime_5', jsonb_build_object('old', OLD.custom_datetime_5, 'new', NEW.custom_datetime_5)); END IF;
				IF OLD.custom_json_1 IS DISTINCT FROM NEW.custom_json_1 THEN changes_json := changes_json || jsonb_build_object('custom_json_1', jsonb_build_object('old', OLD.custom_json_1, 'new', NEW.custom_json_1)); END IF;
				IF OLD.custom_json_2 IS DISTINCT FROM NEW.custom_json_2 THEN changes_json := changes_json || jsonb_build_object('custom_json_2', jsonb_build_object('old', OLD.custom_json_2, 'new', NEW.custom_json_2)); END IF;
				IF OLD.custom_json_3 IS DISTINCT FROM NEW.custom_json_3 THEN changes_json := changes_json || jsonb_build_object('custom_json_3', jsonb_build_object('old', OLD.custom_json_3, 'new', NEW.custom_json_3)); END IF;
				IF OLD.custom_json_4 IS DISTINCT FROM NEW.custom_json_4 THEN changes_json := changes_json || jsonb_build_object('custom_json_4', jsonb_build_object('old', OLD.custom_json_4, 'new', NEW.custom_json_4)); END IF;
				IF OLD.custom_json_5 IS DISTINCT FROM NEW.custom_json_5 THEN changes_json := changes_json || jsonb_build_object('custom_json_5', jsonb_build_object('old', OLD.custom_json_5, 'new', NEW.custom_json_5)); END IF;
				IF OLD.tracking_opens_consent IS DISTINCT FROM NEW.tracking_opens_consent THEN changes_json := changes_json || jsonb_build_object('tracking_opens_consent', jsonb_build_object('old', OLD.tracking_opens_consent, 'new', NEW.tracking_opens_consent)); END IF;
				IF OLD.tracking_clicks_consent IS DISTINCT FROM NEW.tracking_clicks_consent THEN changes_json := changes_json || jsonb_build_object('tracking_clicks_consent', jsonb_build_object('old', OLD.tracking_clicks_consent, 'new', NEW.tracking_clicks_consent)); END IF;
				IF OLD.tracking_consent_source IS DISTINCT FROM NEW.tracking_consent_source THEN changes_json := changes_json || jsonb_build_object('tracking_consent_source', jsonb_build_object('old', OLD.tracking_consent_source, 'new', NEW.tracking_consent_source)); END IF;
				IF changes_json = '{}'::jsonb THEN RETURN NEW; END IF;
			END IF;
		IF TG_OP = 'INSERT' THEN
			INSERT INTO contact_timeline (contact_id, operation, entity_type, kind, changes, created_at)
			VALUES (NEW.id, op, 'contact', 'contact.created', changes_json, NEW.created_at);
		ELSE
			INSERT INTO contact_timeline (contact_id, operation, entity_type, kind, changes, created_at)
			VALUES (NEW.id, op, 'contact', 'contact.updated', changes_json, NEW.updated_at);
		END IF;
			RETURN NEW;
		END;
		$$ LANGUAGE plpgsql;
-- statement
CREATE OR REPLACE FUNCTION track_contact_list_changes()
		RETURNS TRIGGER AS $$
		DECLARE
			changes_json JSONB := '{}'::jsonb;
			op VARCHAR(20);
			kind_value VARCHAR(50);
		BEGIN
			-- An opt-out put back on a returning contact (restore_contact_opt_outs) gets its
			-- own kind, so nothing listening for list.unsubscribed runs again on a re-import
			IF current_setting('notifuse.opt_out_restore', true) = 'on' THEN
				INSERT INTO contact_timeline (contact_id, operation, entity_type, kind, entity_id, changes, created_at)
				VALUES (NEW.contact_id, 'insert', 'contact_list', 'list.opt_out_restored', NEW.list_id,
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
		$$ LANGUAGE plpgsql;
-- statement
CREATE OR REPLACE FUNCTION apply_message_status_to_contact_lists(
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
		$$ LANGUAGE plpgsql;
-- statement
CREATE OR REPLACE FUNCTION track_message_history_changes()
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
			ELSIF TG_OP = 'UPDATE' THEN
				-- A message of an erased contact writes nothing (see ErasedContactStep)
				IF NEW.contact_email = 'DELETED_EMAIL' THEN
					RETURN NEW;
				END IF;
				-- The personal content of a message being emptied is not a change to report
				IF current_setting('notifuse.history_redaction', true) = 'on' THEN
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
				-- Link clicks: one entry per link newly clicked through a verified token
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
		$$ LANGUAGE plpgsql;
-- statement
CREATE OR REPLACE FUNCTION track_inbound_webhook_event_changes()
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
		$$ LANGUAGE plpgsql;
-- statement
CREATE OR REPLACE FUNCTION track_contact_segment_changes()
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
				IF current_setting('notifuse.retention_purge', true) = 'on' THEN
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
		$$ LANGUAGE plpgsql;
-- statement
CREATE OR REPLACE FUNCTION queue_contact_for_segment_recomputation()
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
		$$ LANGUAGE plpgsql;
-- statement
CREATE OR REPLACE FUNCTION track_custom_event_timeline()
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
		$$ LANGUAGE plpgsql;
-- statement
DROP TRIGGER IF EXISTS contact_changes_trigger ON contacts
-- statement
CREATE TRIGGER contact_changes_trigger AFTER INSERT OR UPDATE ON contacts FOR EACH ROW EXECUTE FUNCTION track_contact_changes()
-- statement
DROP TRIGGER IF EXISTS contact_list_changes_trigger ON contact_lists
-- statement
CREATE TRIGGER contact_list_changes_trigger AFTER INSERT OR UPDATE ON contact_lists FOR EACH ROW EXECUTE FUNCTION track_contact_list_changes()
-- statement
DROP TRIGGER IF EXISTS message_history_changes_trigger ON message_history
-- statement
CREATE TRIGGER message_history_changes_trigger AFTER INSERT OR UPDATE ON message_history FOR EACH ROW EXECUTE FUNCTION track_message_history_changes()
-- statement
DROP TRIGGER IF EXISTS inbound_webhook_event_changes_trigger ON inbound_webhook_events
-- statement
CREATE TRIGGER inbound_webhook_event_changes_trigger AFTER INSERT ON inbound_webhook_events FOR EACH ROW EXECUTE FUNCTION track_inbound_webhook_event_changes()
-- statement
DROP TRIGGER IF EXISTS contact_segment_changes_trigger ON contact_segments
-- statement
CREATE TRIGGER contact_segment_changes_trigger AFTER INSERT OR DELETE ON contact_segments FOR EACH ROW EXECUTE FUNCTION track_contact_segment_changes()
-- statement
DROP TRIGGER IF EXISTS contact_timeline_queue_trigger ON contact_timeline
-- statement
CREATE TRIGGER contact_timeline_queue_trigger AFTER INSERT ON contact_timeline FOR EACH ROW EXECUTE FUNCTION queue_contact_for_segment_recomputation()
-- statement
DROP TRIGGER IF EXISTS custom_event_timeline_trigger ON custom_events
-- statement
CREATE TRIGGER custom_event_timeline_trigger AFTER INSERT OR UPDATE ON custom_events FOR EACH ROW EXECUTE FUNCTION track_custom_event_timeline()
-- statement
CREATE OR REPLACE FUNCTION webhook_contacts_trigger()
		RETURNS TRIGGER AS $$
		DECLARE
			sub RECORD;
			event_kind VARCHAR(50);
			payload JSONB;
			contact_record RECORD;
		BEGIN
			-- Determine event kind and which record to use
			IF TG_OP = 'INSERT' THEN
				event_kind := 'contact.created';
				contact_record := NEW;
			ELSIF TG_OP = 'UPDATE' THEN
				event_kind := 'contact.updated';
				contact_record := NEW;
				-- Skip if nothing changed (compare all relevant fields)
				IF NEW.email IS NOT DISTINCT FROM OLD.email AND
				   NEW.external_id IS NOT DISTINCT FROM OLD.external_id AND
				   NEW.timezone IS NOT DISTINCT FROM OLD.timezone AND
				   NEW.language IS NOT DISTINCT FROM OLD.language AND
				   NEW.first_name IS NOT DISTINCT FROM OLD.first_name AND
				   NEW.last_name IS NOT DISTINCT FROM OLD.last_name AND
				   NEW.full_name IS NOT DISTINCT FROM OLD.full_name AND
				   NEW.phone IS NOT DISTINCT FROM OLD.phone AND
				   NEW.address_line_1 IS NOT DISTINCT FROM OLD.address_line_1 AND
				   NEW.address_line_2 IS NOT DISTINCT FROM OLD.address_line_2 AND
				   NEW.country IS NOT DISTINCT FROM OLD.country AND
				   NEW.postcode IS NOT DISTINCT FROM OLD.postcode AND
				   NEW.state IS NOT DISTINCT FROM OLD.state AND
				   NEW.job_title IS NOT DISTINCT FROM OLD.job_title AND
				   NEW.custom_string_1 IS NOT DISTINCT FROM OLD.custom_string_1 AND
				   NEW.custom_string_2 IS NOT DISTINCT FROM OLD.custom_string_2 AND
				   NEW.custom_string_3 IS NOT DISTINCT FROM OLD.custom_string_3 AND
				   NEW.custom_string_4 IS NOT DISTINCT FROM OLD.custom_string_4 AND
				   NEW.custom_string_5 IS NOT DISTINCT FROM OLD.custom_string_5 AND
				   NEW.custom_number_1 IS NOT DISTINCT FROM OLD.custom_number_1 AND
				   NEW.custom_number_2 IS NOT DISTINCT FROM OLD.custom_number_2 AND
				   NEW.custom_number_3 IS NOT DISTINCT FROM OLD.custom_number_3 AND
				   NEW.custom_number_4 IS NOT DISTINCT FROM OLD.custom_number_4 AND
				   NEW.custom_number_5 IS NOT DISTINCT FROM OLD.custom_number_5 AND
				   NEW.custom_datetime_1 IS NOT DISTINCT FROM OLD.custom_datetime_1 AND
				   NEW.custom_datetime_2 IS NOT DISTINCT FROM OLD.custom_datetime_2 AND
				   NEW.custom_datetime_3 IS NOT DISTINCT FROM OLD.custom_datetime_3 AND
				   NEW.custom_datetime_4 IS NOT DISTINCT FROM OLD.custom_datetime_4 AND
				   NEW.custom_datetime_5 IS NOT DISTINCT FROM OLD.custom_datetime_5 AND
				   NEW.custom_json_1 IS NOT DISTINCT FROM OLD.custom_json_1 AND
				   NEW.custom_json_2 IS NOT DISTINCT FROM OLD.custom_json_2 AND
				   NEW.custom_json_3 IS NOT DISTINCT FROM OLD.custom_json_3 AND
				   NEW.custom_json_4 IS NOT DISTINCT FROM OLD.custom_json_4 AND
				   NEW.custom_json_5 IS NOT DISTINCT FROM OLD.custom_json_5 AND
				   NEW.tracking_opens_consent IS NOT DISTINCT FROM OLD.tracking_opens_consent AND
				   NEW.tracking_clicks_consent IS NOT DISTINCT FROM OLD.tracking_clicks_consent AND
				   NEW.tracking_consent_source IS NOT DISTINCT FROM OLD.tracking_consent_source THEN
					RETURN NEW;
				END IF;
			ELSIF TG_OP = 'DELETE' THEN
				event_kind := 'contact.deleted';
				contact_record := OLD;
			ELSE
				RETURN COALESCE(NEW, OLD);
			END IF;

			-- Build payload with full contact object. A contact deleted by a retention purge
			-- is announced by its id and address only: subscribers get the signal to propagate the
			-- deletion, not a copy of the data being erased.
			IF TG_OP = 'DELETE' AND current_setting('notifuse.retention_purge', true) = 'on' THEN
				payload := jsonb_build_object('contact', jsonb_build_object('id', OLD.id, 'email', OLD.email));
			ELSE
				payload := jsonb_build_object(
					'contact', to_jsonb(contact_record)
				);
			END IF;

			-- A change of address also names the address the contact left, for subscribers
			-- that file contacts under their address
			IF TG_OP = 'UPDATE' THEN
				IF NEW.email IS DISTINCT FROM OLD.email THEN
					payload := payload || jsonb_build_object('previous_email', OLD.email);
				END IF;
			END IF;

			-- Insert webhook deliveries for matching subscriptions
			FOR sub IN
				SELECT id FROM webhook_subscriptions
				WHERE enabled = true AND event_kind = ANY(ARRAY(SELECT jsonb_array_elements_text(settings->'event_types')))
			LOOP
				INSERT INTO webhook_deliveries (id, subscription_id, event_type, payload, status, attempts, max_attempts, next_attempt_at)
				VALUES (gen_random_uuid()::text, sub.id, event_kind, payload, 'pending', 0, 10, NOW());
			END LOOP;
			RETURN COALESCE(NEW, OLD);
		END;
		$$ LANGUAGE plpgsql
-- statement
DROP TRIGGER IF EXISTS webhook_contacts ON contacts
-- statement
CREATE TRIGGER webhook_contacts AFTER INSERT OR UPDATE OR DELETE ON contacts FOR EACH ROW EXECUTE FUNCTION webhook_contacts_trigger()
-- statement
CREATE OR REPLACE FUNCTION webhook_contact_lists_trigger()
		RETURNS TRIGGER AS $$
		DECLARE
			sub RECORD;
			event_kind VARCHAR(50);
			payload JSONB;
			list_name VARCHAR(255);
			list_filter JSONB;
			should_deliver BOOLEAN;
			restored BOOLEAN := false;
			prev_status TEXT;
		BEGIN
			-- An opt-out put back on a returning contact is not news for subscribers: it is
			-- the status they already had before the contact was deleted
			IF current_setting('notifuse.opt_out_restore', true) = 'on' THEN
				RETURN NEW;
			END IF;

			-- Get list name for payload enrichment
			SELECT name INTO list_name FROM lists WHERE id = NEW.list_id;

			-- An update reports the status it replaced. A removed contact added back
			-- (deleted_at cleared) is reported as a first subscription instead. A write
			-- to a row that stays removed, such as the status a bounce, complaint or
			-- unsubscribe leaves for the email gate, reports nothing: a removed contact is
			-- not on the list.
			IF TG_OP = 'UPDATE' THEN
				prev_status := OLD.status;
				restored := OLD.deleted_at IS NOT NULL AND NEW.deleted_at IS NULL;
				IF OLD.deleted_at IS NOT NULL AND NEW.deleted_at IS NOT NULL THEN
					RETURN NEW;
				END IF;
			END IF;

			-- Determine event kind based on status transitions
			IF TG_OP = 'INSERT' THEN
				CASE NEW.status
					WHEN 'active' THEN event_kind := 'list.subscribed';
					WHEN 'pending' THEN event_kind := 'list.pending';
					WHEN 'unsubscribed' THEN event_kind := 'list.unsubscribed';
					WHEN 'bounced' THEN event_kind := 'list.bounced';
					WHEN 'complained' THEN event_kind := 'list.complained';
					ELSE RETURN NEW;
				END CASE;
			ELSIF TG_OP = 'UPDATE' THEN
				-- Detect status transitions
				IF NEW.status IS DISTINCT FROM OLD.status THEN
					IF OLD.status = 'pending' AND NEW.status = 'active' THEN
						event_kind := 'list.confirmed';
					ELSIF OLD.status IN ('unsubscribed', 'bounced', 'complained') AND NEW.status = 'active' THEN
						event_kind := 'list.resubscribed';
					ELSIF NEW.status = 'unsubscribed' THEN
						event_kind := 'list.unsubscribed';
					ELSIF NEW.status = 'bounced' THEN
						event_kind := 'list.bounced';
					ELSIF NEW.status = 'complained' THEN
						event_kind := 'list.complained';
					-- A contact on the list moved to pending, such as one who unsubscribed and
					-- subscribes again, which forces double opt-in
					ELSIF NEW.status = 'pending' AND OLD.deleted_at IS NULL AND NEW.deleted_at IS NULL THEN
						event_kind := 'list.pending';
					-- A re-add moved to another status (pending, under double opt-in)
					ELSIF restored THEN
						event_kind := CASE NEW.status WHEN 'active' THEN 'list.subscribed' WHEN 'pending' THEN 'list.pending' WHEN 'unsubscribed' THEN 'list.unsubscribed' WHEN 'bounced' THEN 'list.bounced' WHEN 'complained' THEN 'list.complained' ELSE NULL END;
						prev_status := NULL;
						IF event_kind IS NULL THEN RETURN NEW; END IF;
					ELSE
						RETURN NEW;
					END IF;
				ELSIF NEW.deleted_at IS NOT NULL AND OLD.deleted_at IS NULL THEN
					event_kind := 'list.removed';
				-- A re-add with the same status
				ELSIF restored THEN
					event_kind := CASE NEW.status WHEN 'active' THEN 'list.subscribed' WHEN 'pending' THEN 'list.pending' WHEN 'unsubscribed' THEN 'list.unsubscribed' WHEN 'bounced' THEN 'list.bounced' WHEN 'complained' THEN 'list.complained' ELSE NULL END;
					prev_status := NULL;
					IF event_kind IS NULL THEN RETURN NEW; END IF;
				ELSE
					RETURN NEW;
				END IF;
			ELSE
				RETURN NEW;
			END IF;

			-- Build payload
			payload := jsonb_build_object(
				'contact_id', NEW.contact_id,
				'email', COALESCE(
				(SELECT c.email FROM contacts c WHERE c.id = NEW.contact_id),
				(SELECT q.email FROM data_retention_erasure_queue q WHERE q.contact_id = NEW.contact_id)),
				'list_id', NEW.list_id,
				'list_name', list_name,
				'status', NEW.status,
				'previous_status', prev_status
			);

			-- Insert webhook deliveries for matching subscriptions
			FOR sub IN
				SELECT id, settings FROM webhook_subscriptions
				WHERE enabled = true AND event_kind = ANY(ARRAY(SELECT jsonb_array_elements_text(settings->'event_types')))
			LOOP
				should_deliver := true;
				list_filter := sub.settings->'list_ids';

				-- Absent, JSON null and the empty array all mean "every list",
				-- which is what every subscription written before list_ids
				-- existed carries. This IF body is the only place should_deliver
				-- can become false, so an unrecognised shape can only ever widen
				-- the match — it can never silence a live subscription.
				--
				-- jsonb_typeof rather than a "? 'list_ids'" key test because
				-- jsonb_array_length raises on a scalar, and this trigger runs
				-- inside the customer's own write transaction: an error here
				-- fails their INSERT into contact_lists, not just the webhook.
				IF jsonb_typeof(list_filter) = 'array' AND jsonb_array_length(list_filter) > 0 THEN
					IF NOT (NEW.list_id = ANY(
						SELECT jsonb_array_elements_text(list_filter)
					)) THEN
						should_deliver := false;
					END IF;
				END IF;

				IF should_deliver THEN
					INSERT INTO webhook_deliveries (id, subscription_id, event_type, payload, status, attempts, max_attempts, next_attempt_at)
					VALUES (gen_random_uuid()::text, sub.id, event_kind, payload, 'pending', 0, 10, NOW());
				END IF;
			END LOOP;
			RETURN NEW;
		END;
		$$ LANGUAGE plpgsql
-- statement
DROP TRIGGER IF EXISTS webhook_contact_lists ON contact_lists
-- statement
CREATE TRIGGER webhook_contact_lists AFTER INSERT OR UPDATE ON contact_lists FOR EACH ROW EXECUTE FUNCTION webhook_contact_lists_trigger()
-- statement
CREATE OR REPLACE FUNCTION webhook_contact_segments_trigger()
		RETURNS TRIGGER AS $$
		DECLARE
			sub RECORD;
			event_kind VARCHAR(50);
			payload JSONB;
			segment_name VARCHAR(255);
			contact_ref UUID;
			contact_email VARCHAR(255);
			segment_filter JSONB;
			should_deliver BOOLEAN;
		BEGIN
			-- Get segment name for payload
			SELECT name INTO segment_name FROM segments WHERE id = COALESCE(NEW.segment_id, OLD.segment_id);
			-- The address is read from the contact, or from the erasure request of a contact
			-- that was just deleted and is leaving its segments
			contact_ref := COALESCE(NEW.contact_id, OLD.contact_id);
			contact_email := COALESCE(
				(SELECT c.email FROM contacts c WHERE c.id = contact_ref),
				(SELECT q.email FROM data_retention_erasure_queue q WHERE q.contact_id = contact_ref));

			-- Determine event kind
			IF TG_OP = 'INSERT' THEN
				event_kind := 'segment.joined';
			ELSIF TG_OP = 'DELETE' THEN
				-- A contact erased by a retention purge does not leave a segment.
				IF current_setting('notifuse.retention_purge', true) = 'on' THEN
					RETURN OLD;
				END IF;
				event_kind := 'segment.left';
			ELSE
				RETURN NEW;
			END IF;

			-- Build payload
			payload := jsonb_build_object(
				'contact_id', contact_ref,
				'email', contact_email,
				'segment_id', COALESCE(NEW.segment_id, OLD.segment_id),
				'segment_name', segment_name
			);

			-- Insert webhook deliveries for matching subscriptions
			FOR sub IN
				SELECT id, settings FROM webhook_subscriptions
				WHERE enabled = true AND event_kind = ANY(ARRAY(SELECT jsonb_array_elements_text(settings->'event_types')))
			LOOP
				should_deliver := true;
				segment_filter := sub.settings->'segment_ids';

				-- Absent, JSON null and the empty array all mean "every
				-- segment", which is what every subscription written before
				-- segment_ids existed carries. This IF body is the only place
				-- should_deliver can become false, so an unrecognised shape can
				-- only ever widen the match — it can never silence a live
				-- subscription.
				--
				-- jsonb_typeof rather than a "? 'segment_ids'" key test because
				-- jsonb_array_length raises on a scalar, and this trigger runs
				-- inside the transaction that recomputes segment membership: an
				-- error here fails that write, not just the webhook.
				IF jsonb_typeof(segment_filter) = 'array' AND jsonb_array_length(segment_filter) > 0 THEN
					IF NOT (COALESCE(NEW.segment_id, OLD.segment_id) = ANY(
						SELECT jsonb_array_elements_text(segment_filter)
					)) THEN
						should_deliver := false;
					END IF;
				END IF;

				IF should_deliver THEN
					INSERT INTO webhook_deliveries (id, subscription_id, event_type, payload, status, attempts, max_attempts, next_attempt_at)
					VALUES (gen_random_uuid()::text, sub.id, event_kind, payload, 'pending', 0, 10, NOW());
				END IF;
			END LOOP;

			IF TG_OP = 'DELETE' THEN
				RETURN OLD;
			END IF;
			RETURN NEW;
		END;
		$$ LANGUAGE plpgsql
-- statement
DROP TRIGGER IF EXISTS webhook_contact_segments ON contact_segments
-- statement
CREATE TRIGGER webhook_contact_segments AFTER INSERT OR DELETE ON contact_segments FOR EACH ROW EXECUTE FUNCTION webhook_contact_segments_trigger()
-- statement
CREATE OR REPLACE FUNCTION webhook_message_history_trigger()
		RETURNS TRIGGER AS $$
		DECLARE
			sub RECORD;
			event_kind VARCHAR(50);
			event_timestamp TIMESTAMPTZ;
			payload JSONB;
		BEGIN
			-- Detect which email event occurred
			IF TG_OP = 'INSERT' THEN
				event_kind := 'email.sent';
				event_timestamp := NEW.sent_at;
			ELSIF TG_OP = 'UPDATE' THEN
				IF NEW.delivered_at IS NOT NULL AND OLD.delivered_at IS NULL THEN
					event_kind := 'email.delivered';
					event_timestamp := NEW.delivered_at;
				ELSIF NEW.opened_at IS NOT NULL AND OLD.opened_at IS NULL THEN
					event_kind := 'email.opened';
					event_timestamp := NEW.opened_at;
				ELSIF NEW.clicked_at IS NOT NULL AND OLD.clicked_at IS NULL THEN
					event_kind := 'email.clicked';
					event_timestamp := NEW.clicked_at;
				ELSIF NEW.bounced_at IS NOT NULL AND OLD.bounced_at IS NULL THEN
					event_kind := 'email.bounced';
					event_timestamp := NEW.bounced_at;
				ELSIF NEW.complained_at IS NOT NULL AND OLD.complained_at IS NULL THEN
					event_kind := 'email.complained';
					event_timestamp := NEW.complained_at;
				ELSIF NEW.unsubscribed_at IS NOT NULL AND OLD.unsubscribed_at IS NULL THEN
					event_kind := 'email.unsubscribed';
					event_timestamp := NEW.unsubscribed_at;
				ELSE
					RETURN NEW;
				END IF;
			ELSE
				RETURN NEW;
			END IF;

			-- Build rich payload with full message context
			payload := jsonb_build_object(
				'contact_id', NEW.contact_id,
				'email', NEW.contact_email,
				'message_id', NEW.id,
				'template_id', NEW.template_id,
				'broadcast_id', NEW.broadcast_id,
				'list_id', NEW.list_id,
				'channel', NEW.channel,
				'event_timestamp', event_timestamp
			);

			-- Insert webhook deliveries for matching subscriptions
			FOR sub IN
				SELECT id FROM webhook_subscriptions
				WHERE enabled = true AND event_kind = ANY(ARRAY(SELECT jsonb_array_elements_text(settings->'event_types')))
			LOOP
				INSERT INTO webhook_deliveries (id, subscription_id, event_type, payload, status, attempts, max_attempts, next_attempt_at)
				VALUES (gen_random_uuid()::text, sub.id, event_kind, payload, 'pending', 0, 10, NOW());
			END LOOP;
			RETURN NEW;
		END;
		$$ LANGUAGE plpgsql
-- statement
DROP TRIGGER IF EXISTS webhook_message_history ON message_history
-- statement
CREATE TRIGGER webhook_message_history AFTER INSERT OR UPDATE ON message_history FOR EACH ROW EXECUTE FUNCTION webhook_message_history_trigger()
-- statement
CREATE OR REPLACE FUNCTION webhook_custom_events_trigger()
		RETURNS TRIGGER AS $$
		DECLARE
			sub RECORD;
			custom_filters JSONB;
			should_deliver BOOLEAN;
			payload JSONB;
			event_kind VARCHAR(50);
			subscribed_event_type VARCHAR(50);
		BEGIN
			-- Web analytics goals are bridged into custom_events as a first-party
			-- analytics artifact. Fanning them out to third-party webhook
			-- subscribers would ship every pageview-scale conversion — including
			-- client-supplied properties — to endpoints that subscribed to
			-- API-sourced commerce events and never asked for web traffic. A
			-- subscriber who wants them can be given a dedicated event type
			-- later, which is additive; an unannounced firehose is not.
			IF NEW.source = 'web_analytics' THEN
				RETURN NEW;
			END IF;

			-- Determine event kind based on operation and soft-delete status
			IF TG_OP = 'INSERT' THEN
				-- New record - check if it's being created as deleted
				IF NEW.deleted_at IS NOT NULL THEN
					event_kind := 'custom_event.deleted';
					subscribed_event_type := 'custom_event.deleted';
				ELSE
					event_kind := 'custom_event.created';
					subscribed_event_type := 'custom_event.created';
				END IF;
			ELSIF TG_OP = 'UPDATE' THEN
				-- Check for soft-delete: was not deleted, now is deleted
				IF (OLD.deleted_at IS NULL AND NEW.deleted_at IS NOT NULL) THEN
					event_kind := 'custom_event.deleted';
					subscribed_event_type := 'custom_event.deleted';
				-- Check for restore: was deleted, now is not deleted
				ELSIF (OLD.deleted_at IS NOT NULL AND NEW.deleted_at IS NULL) THEN
					event_kind := 'custom_event.created';
					subscribed_event_type := 'custom_event.created';
				-- Regular update (skip if record is deleted)
				ELSIF NEW.deleted_at IS NULL THEN
					event_kind := 'custom_event.updated';
					subscribed_event_type := 'custom_event.updated';
				ELSE
					-- Record is deleted and staying deleted, skip
					RETURN NEW;
				END IF;
			ELSE
				RETURN NEW;
			END IF;

			-- Build payload with full custom_event object. The row carries contact_id; the
			-- address is added from the contact
			payload := jsonb_build_object('custom_event',
				to_jsonb(NEW) || jsonb_build_object('email', COALESCE(
				(SELECT c.email FROM contacts c WHERE c.id = NEW.contact_id),
				(SELECT q.email FROM data_retention_erasure_queue q WHERE q.contact_id = NEW.contact_id))));

			-- Find matching subscriptions with the correct event type
			FOR sub IN
				SELECT id, settings FROM webhook_subscriptions
				WHERE enabled = true AND subscribed_event_type = ANY(ARRAY(SELECT jsonb_array_elements_text(settings->'event_types')))
			LOOP
				should_deliver := true;
				custom_filters := sub.settings->'custom_event_filters';

				-- jsonb_typeof rather than a key-exists test, for the same reason
				-- the id filters in the other triggers use it: jsonb_array_length
				-- raises on a scalar, and a key-exists test is true for a key
				-- whose value is JSON null. This runs inside the customer's own
				-- write transaction, so a raise here fails their INSERT into
				-- custom_events — their events.track call 500s, not just the
				-- webhook. Reproduced on PostgreSQL 17 with a goal_types of JSON
				-- null: the old shape answered "cannot get array length of a
				-- scalar" and rolled the INSERT back. settings is a free-form
				-- jsonb column, so nothing upstream guarantees the shape.
				IF jsonb_typeof(custom_filters->'goal_types') = 'array'
				   AND jsonb_array_length(custom_filters->'goal_types') > 0 THEN
					IF NEW.goal_type IS NULL OR NOT (NEW.goal_type = ANY(
						SELECT jsonb_array_elements_text(custom_filters->'goal_types')
					)) THEN
						should_deliver := false;
					END IF;
				END IF;

				-- Apply event_names filter if specified
				IF should_deliver AND jsonb_typeof(custom_filters->'event_names') = 'array'
				   AND jsonb_array_length(custom_filters->'event_names') > 0 THEN
					IF NOT (NEW.event_name = ANY(
						SELECT jsonb_array_elements_text(custom_filters->'event_names')
					)) THEN
						should_deliver := false;
					END IF;
				END IF;

				IF should_deliver THEN
					INSERT INTO webhook_deliveries (id, subscription_id, event_type, payload, status, attempts, max_attempts, next_attempt_at)
					VALUES (gen_random_uuid()::text, sub.id, event_kind, payload, 'pending', 0, 10, NOW());
				END IF;
			END LOOP;
			RETURN NEW;
		END;
		$$ LANGUAGE plpgsql
-- statement
DROP TRIGGER IF EXISTS webhook_custom_events ON custom_events
-- statement
CREATE TRIGGER webhook_custom_events AFTER INSERT OR UPDATE ON custom_events FOR EACH ROW EXECUTE FUNCTION webhook_custom_events_trigger()
-- statement
CREATE OR REPLACE FUNCTION webhook_templates_trigger()
		RETURNS TRIGGER AS $$
		DECLARE
			sub RECORD;
			event_kind VARCHAR(50);
			payload JSONB;
		BEGIN
			IF TG_OP = 'INSERT' THEN
				IF EXISTS (SELECT 1 FROM templates WHERE id = NEW.id AND version <> NEW.version) THEN
					event_kind := 'template.updated';
				ELSE
					event_kind := 'template.created';
				END IF;
			ELSIF TG_OP = 'UPDATE' THEN
				IF NOT (OLD.deleted_at IS NULL AND NEW.deleted_at IS NOT NULL) THEN
					RETURN NEW;
				END IF;
				-- One event per template: the older versions of a deletion return here.
				IF EXISTS (SELECT 1 FROM templates WHERE id = NEW.id AND version > NEW.version) THEN
					RETURN NEW;
				END IF;
				event_kind := 'template.deleted';
			ELSE
				RETURN COALESCE(NEW, OLD);
			END IF;

			payload := jsonb_build_object('template', to_jsonb(NEW));

			-- Insert webhook deliveries for matching subscriptions
			FOR sub IN
				SELECT id FROM webhook_subscriptions
				WHERE enabled = true AND event_kind = ANY(ARRAY(SELECT jsonb_array_elements_text(settings->'event_types')))
			LOOP
				INSERT INTO webhook_deliveries (id, subscription_id, event_type, payload, status, attempts, max_attempts, next_attempt_at)
				VALUES (gen_random_uuid()::text, sub.id, event_kind, payload, 'pending', 0, 10, NOW());
			END LOOP;
			RETURN NEW;
		END;
		$$ LANGUAGE plpgsql
-- statement
CREATE OR REPLACE TRIGGER webhook_templates AFTER INSERT OR UPDATE OF deleted_at ON templates FOR EACH ROW EXECUTE FUNCTION webhook_templates_trigger()
-- statement
CREATE OR REPLACE FUNCTION automation_enroll_contact(
			p_automation_id VARCHAR(36),
			p_contact_id UUID,
			p_root_node_id VARCHAR(36),
			p_frequency VARCHAR(20),
			p_trigger JSONB
		) RETURNS VOID AS $$
		DECLARE
			v_already_triggered BOOLEAN;
			v_new_id VARCHAR(36);
		BEGIN
			-- 0. Enrol only while the automation is actually running: see
			-- AutomationEnrollContactFunction. Ahead of every write, the 'once' dedup row
			-- included.
			IF NOT EXISTS (
				SELECT 1 FROM automations
				WHERE id = p_automation_id
				  AND status = 'live'
				  AND deleted_at IS NULL
			) THEN
				RETURN;
			END IF;

			-- 1. For "once" frequency, check if already triggered
			IF p_frequency = 'once' THEN
				SELECT EXISTS(
					SELECT 1 FROM automation_trigger_log
					WHERE automation_id = p_automation_id
					AND contact_id = p_contact_id
				) INTO v_already_triggered;

				IF v_already_triggered THEN
					RETURN;
				END IF;

				INSERT INTO automation_trigger_log (id, automation_id, contact_id, triggered_at)
				VALUES (gen_random_uuid()::text, p_automation_id, p_contact_id, NOW())
				ON CONFLICT (automation_id, contact_id) DO NOTHING;

				-- A transaction enrolling the same contact at the same time inserted the row
				-- first: this insert waited for it and added nothing, so the journey is theirs.
				-- FOUND is this INSERT's result. The check must stay inside this block: on the
				-- every_time path no statement sets FOUND, which stays false, so the same check
				-- after END IF would stop every every_time enrolment.
				IF NOT FOUND THEN
					RETURN;
				END IF;
			END IF;

			-- 2. Generate new ID for contact_automation
			v_new_id := gen_random_uuid()::text;

			-- 3. Enroll contact in automation, with the event that started the journey.
			-- entered_at is the time of this call, not of the transaction start, so that two
			-- enrolments of one contact in one transaction (two events of one name in a batch)
			-- are two journeys under UNIQUE(automation_id, contact_id, entered_at) rather
			-- than an error that aborts the batch.
			INSERT INTO contact_automations (
				id, automation_id, contact_id, current_node_id,
				status, entered_at, scheduled_at, context
			) VALUES (
				v_new_id,
				p_automation_id,
				p_contact_id,
				p_root_node_id,
				'active',
				clock_timestamp(),
				NOW(),
				CASE WHEN p_trigger IS NULL THEN '{}'::jsonb
				     ELSE jsonb_build_object('trigger', p_trigger) END
			);

			-- 4. Increment enrolled stat
			UPDATE automations
			SET stats = jsonb_set(
				COALESCE(stats, '{}'::jsonb),
				'{enrolled}',
				to_jsonb(COALESCE((stats->>'enrolled')::int, 0) + 1)
			),
			updated_at = NOW()
			WHERE id = p_automation_id;

			-- 5. Log node execution entry
			INSERT INTO automation_node_executions (
				id, contact_automation_id, automation_id, node_id, node_type, action, entered_at, output
			) VALUES (
				gen_random_uuid()::text,
				v_new_id,
				p_automation_id,
				p_root_node_id,
				'trigger',
				'entered',
				NOW(),
				'{}'::jsonb
			);

			-- 6. Create automation.start timeline event
			INSERT INTO contact_timeline (contact_id, operation, entity_type, kind, entity_id, changes, created_at)
			VALUES (
				p_contact_id,
				'insert',
				'automation',
				'automation.start',
				p_automation_id,
				jsonb_build_object(
					'automation_id', jsonb_build_object('new', p_automation_id),
					'root_node_id', jsonb_build_object('new', p_root_node_id)
				),
				NOW()
			);

		END;
		$$ LANGUAGE plpgsql
-- statement
CREATE OR REPLACE FUNCTION track_contact_company_changes()
		RETURNS TRIGGER AS $$
		DECLARE
			v_contact_id UUID;
			v_company_id VARCHAR(32);
			v_email VARCHAR(255);
			v_company_name VARCHAR(255);
			v_company_external_id VARCHAR(255);
			v_company_deleting BOOLEAN := false;
			v_kind VARCHAR(50);
			v_op VARCHAR(20);
			v_changes JSONB;
		BEGIN
			IF current_setting('notifuse.retention_purge', true) = 'on' OR current_setting('notifuse.company_delete', true) = 'on' THEN
				RETURN NULL;
			END IF;
			v_contact_id := COALESCE(NEW.contact_id, OLD.contact_id);
			v_company_id := COALESCE(NEW.company_id, OLD.company_id);
			SELECT c.email INTO v_email FROM contacts c WHERE c.id = v_contact_id;
			IF NOT FOUND THEN
				RETURN NULL;
			END IF;
			SELECT co.name, co.external_id, co.deleting_at IS NOT NULL INTO v_company_name, v_company_external_id, v_company_deleting FROM companies co WHERE co.id = v_company_id;
			IF NOT FOUND OR v_company_deleting THEN
				RETURN NULL;
			END IF;
			IF TG_OP = 'UPDATE' AND OLD.role IS NOT DISTINCT FROM NEW.role AND OLD.is_primary = NEW.is_primary THEN
				RETURN NULL;
			END IF;
			IF TG_OP = 'INSERT' THEN
				v_kind := 'company.linked';
				v_op := 'insert';
				v_changes := jsonb_build_object(
					'company_id', jsonb_build_object('new', NEW.company_id),
					'company_name', jsonb_build_object('new', v_company_name),
					'role', jsonb_build_object('new', NEW.role),
					'is_primary', jsonb_build_object('new', NEW.is_primary));
			ELSIF TG_OP = 'UPDATE' THEN
				v_kind := 'company.link_updated';
				v_op := 'update';
				v_changes := jsonb_build_object('company_name', jsonb_build_object('new', v_company_name));
				IF OLD.role IS DISTINCT FROM NEW.role THEN
					v_changes := v_changes || jsonb_build_object('role', jsonb_build_object('old', OLD.role, 'new', NEW.role));
				END IF;
				IF OLD.is_primary <> NEW.is_primary THEN
					v_changes := v_changes || jsonb_build_object('is_primary', jsonb_build_object('old', OLD.is_primary, 'new', NEW.is_primary));
				END IF;
			ELSE
				v_kind := 'company.unlinked';
				v_op := 'delete';
				v_changes := jsonb_build_object(
					'company_id', jsonb_build_object('old', OLD.company_id),
					'company_name', jsonb_build_object('old', v_company_name),
					'role', jsonb_build_object('old', OLD.role));
			END IF;

			INSERT INTO contact_timeline (contact_id, operation, entity_type, kind, entity_id, changes, created_at)
			VALUES (v_contact_id, v_op, 'contact_company', v_kind, v_company_id, v_changes, CURRENT_TIMESTAMP);
			RETURN NULL;
		END;
		$$ LANGUAGE plpgsql
-- statement
CREATE OR REPLACE FUNCTION webhook_contact_companies_trigger()
		RETURNS TRIGGER AS $$
		DECLARE
			v_contact_id UUID;
			v_company_id VARCHAR(32);
			v_email VARCHAR(255);
			v_company_name VARCHAR(255);
			v_company_external_id VARCHAR(255);
			v_company_deleting BOOLEAN := false;
			event_kind VARCHAR(50);
			v_payload JSONB;
			sub RECORD;
		BEGIN
			IF current_setting('notifuse.retention_purge', true) = 'on' OR current_setting('notifuse.company_delete', true) = 'on' THEN
				RETURN NULL;
			END IF;
			v_contact_id := COALESCE(NEW.contact_id, OLD.contact_id);
			v_company_id := COALESCE(NEW.company_id, OLD.company_id);
			SELECT c.email INTO v_email FROM contacts c WHERE c.id = v_contact_id;
			IF NOT FOUND THEN
				RETURN NULL;
			END IF;
			SELECT co.name, co.external_id, co.deleting_at IS NOT NULL INTO v_company_name, v_company_external_id, v_company_deleting FROM companies co WHERE co.id = v_company_id;
			IF NOT FOUND OR v_company_deleting THEN
				RETURN NULL;
			END IF;
			IF TG_OP = 'UPDATE' AND OLD.role IS NOT DISTINCT FROM NEW.role AND OLD.is_primary = NEW.is_primary THEN
				RETURN NULL;
			END IF;
			IF TG_OP = 'INSERT' THEN
				event_kind := 'company.linked';
			ELSIF TG_OP = 'UPDATE' THEN
				event_kind := 'company.link_updated';
			ELSE
				event_kind := 'company.unlinked';
			END IF;
			v_payload := jsonb_build_object(
				'contact_id', v_contact_id,
				'email', v_email,
				'company', jsonb_build_object('id', v_company_id, 'external_id', v_company_external_id, 'name', v_company_name),
				'role', CASE WHEN TG_OP = 'DELETE' THEN OLD.role ELSE NEW.role END,
				'is_primary', CASE WHEN TG_OP = 'DELETE' THEN OLD.is_primary ELSE NEW.is_primary END);
			IF TG_OP = 'UPDATE' THEN
				v_payload := v_payload || jsonb_build_object('previous_role', OLD.role, 'previous_is_primary', OLD.is_primary);
			END IF;

			FOR sub IN
				SELECT id FROM webhook_subscriptions
				WHERE enabled = true AND event_kind = ANY(ARRAY(SELECT jsonb_array_elements_text(settings->'event_types')))
			LOOP
				INSERT INTO webhook_deliveries (id, subscription_id, event_type, payload, status, attempts, max_attempts, next_attempt_at)
				VALUES (gen_random_uuid()::text, sub.id, event_kind, v_payload, 'pending', 0, 10, NOW());
			END LOOP;
			RETURN NULL;
		END;
		$$ LANGUAGE plpgsql
-- statement
CREATE OR REPLACE FUNCTION webhook_companies_trigger()
		RETURNS TRIGGER AS $$
		DECLARE
			event_kind VARCHAR(50);
			v_new JSONB;
			v_old JSONB;
			sub RECORD;
		BEGIN
			IF TG_OP = 'INSERT' THEN
				event_kind := 'company.created';
				v_new := jsonb_build_object('id', NEW.id, 'external_id', NEW.external_id, 'name', NEW.name, 'industry', NEW.industry, 'employee_count', NEW.employee_count, 'annual_revenue', NEW.annual_revenue, 'phone', NEW.phone, 'address_line_1', NEW.address_line_1, 'address_line_2', NEW.address_line_2, 'postcode', NEW.postcode, 'city', NEW.city, 'state', NEW.state, 'country', NEW.country, 'custom_string_1', NEW.custom_string_1, 'custom_string_2', NEW.custom_string_2, 'custom_string_3', NEW.custom_string_3, 'custom_string_4', NEW.custom_string_4, 'custom_string_5', NEW.custom_string_5, 'custom_number_1', NEW.custom_number_1, 'custom_number_2', NEW.custom_number_2, 'custom_number_3', NEW.custom_number_3, 'custom_number_4', NEW.custom_number_4, 'custom_number_5', NEW.custom_number_5, 'custom_datetime_1', NEW.custom_datetime_1, 'custom_datetime_2', NEW.custom_datetime_2, 'custom_datetime_3', NEW.custom_datetime_3, 'custom_datetime_4', NEW.custom_datetime_4, 'custom_datetime_5', NEW.custom_datetime_5, 'custom_json_1', NEW.custom_json_1, 'custom_json_2', NEW.custom_json_2, 'custom_json_3', NEW.custom_json_3, 'custom_json_4', NEW.custom_json_4, 'custom_json_5', NEW.custom_json_5, 'created_at', NEW.created_at);
			ELSIF TG_OP = 'UPDATE' THEN
				IF OLD.deleting_at IS NULL AND NEW.deleting_at IS NOT NULL THEN
					event_kind := 'company.deleted';
					v_new := jsonb_build_object('id', OLD.id, 'external_id', OLD.external_id, 'name', OLD.name, 'industry', OLD.industry, 'employee_count', OLD.employee_count, 'annual_revenue', OLD.annual_revenue, 'phone', OLD.phone, 'address_line_1', OLD.address_line_1, 'address_line_2', OLD.address_line_2, 'postcode', OLD.postcode, 'city', OLD.city, 'state', OLD.state, 'country', OLD.country, 'custom_string_1', OLD.custom_string_1, 'custom_string_2', OLD.custom_string_2, 'custom_string_3', OLD.custom_string_3, 'custom_string_4', OLD.custom_string_4, 'custom_string_5', OLD.custom_string_5, 'custom_number_1', OLD.custom_number_1, 'custom_number_2', OLD.custom_number_2, 'custom_number_3', OLD.custom_number_3, 'custom_number_4', OLD.custom_number_4, 'custom_number_5', OLD.custom_number_5, 'custom_datetime_1', OLD.custom_datetime_1, 'custom_datetime_2', OLD.custom_datetime_2, 'custom_datetime_3', OLD.custom_datetime_3, 'custom_datetime_4', OLD.custom_datetime_4, 'custom_datetime_5', OLD.custom_datetime_5, 'custom_json_1', OLD.custom_json_1, 'custom_json_2', OLD.custom_json_2, 'custom_json_3', OLD.custom_json_3, 'custom_json_4', OLD.custom_json_4, 'custom_json_5', OLD.custom_json_5, 'created_at', OLD.created_at);
				ELSIF NEW.deleting_at IS NULL THEN
					v_new := jsonb_build_object('id', NEW.id, 'external_id', NEW.external_id, 'name', NEW.name, 'industry', NEW.industry, 'employee_count', NEW.employee_count, 'annual_revenue', NEW.annual_revenue, 'phone', NEW.phone, 'address_line_1', NEW.address_line_1, 'address_line_2', NEW.address_line_2, 'postcode', NEW.postcode, 'city', NEW.city, 'state', NEW.state, 'country', NEW.country, 'custom_string_1', NEW.custom_string_1, 'custom_string_2', NEW.custom_string_2, 'custom_string_3', NEW.custom_string_3, 'custom_string_4', NEW.custom_string_4, 'custom_string_5', NEW.custom_string_5, 'custom_number_1', NEW.custom_number_1, 'custom_number_2', NEW.custom_number_2, 'custom_number_3', NEW.custom_number_3, 'custom_number_4', NEW.custom_number_4, 'custom_number_5', NEW.custom_number_5, 'custom_datetime_1', NEW.custom_datetime_1, 'custom_datetime_2', NEW.custom_datetime_2, 'custom_datetime_3', NEW.custom_datetime_3, 'custom_datetime_4', NEW.custom_datetime_4, 'custom_datetime_5', NEW.custom_datetime_5, 'custom_json_1', NEW.custom_json_1, 'custom_json_2', NEW.custom_json_2, 'custom_json_3', NEW.custom_json_3, 'custom_json_4', NEW.custom_json_4, 'custom_json_5', NEW.custom_json_5, 'created_at', NEW.created_at);
					v_old := jsonb_build_object('id', OLD.id, 'external_id', OLD.external_id, 'name', OLD.name, 'industry', OLD.industry, 'employee_count', OLD.employee_count, 'annual_revenue', OLD.annual_revenue, 'phone', OLD.phone, 'address_line_1', OLD.address_line_1, 'address_line_2', OLD.address_line_2, 'postcode', OLD.postcode, 'city', OLD.city, 'state', OLD.state, 'country', OLD.country, 'custom_string_1', OLD.custom_string_1, 'custom_string_2', OLD.custom_string_2, 'custom_string_3', OLD.custom_string_3, 'custom_string_4', OLD.custom_string_4, 'custom_string_5', OLD.custom_string_5, 'custom_number_1', OLD.custom_number_1, 'custom_number_2', OLD.custom_number_2, 'custom_number_3', OLD.custom_number_3, 'custom_number_4', OLD.custom_number_4, 'custom_number_5', OLD.custom_number_5, 'custom_datetime_1', OLD.custom_datetime_1, 'custom_datetime_2', OLD.custom_datetime_2, 'custom_datetime_3', OLD.custom_datetime_3, 'custom_datetime_4', OLD.custom_datetime_4, 'custom_datetime_5', OLD.custom_datetime_5, 'custom_json_1', OLD.custom_json_1, 'custom_json_2', OLD.custom_json_2, 'custom_json_3', OLD.custom_json_3, 'custom_json_4', OLD.custom_json_4, 'custom_json_5', OLD.custom_json_5, 'created_at', OLD.created_at);
					IF v_new = v_old THEN
						RETURN NULL;
					END IF;
					event_kind := 'company.updated';
				ELSE
					RETURN NULL;
				END IF;
			ELSE
				RETURN NULL;
			END IF;

			FOR sub IN
				SELECT id FROM webhook_subscriptions
				WHERE enabled = true AND event_kind = ANY(ARRAY(SELECT jsonb_array_elements_text(settings->'event_types')))
			LOOP
				INSERT INTO webhook_deliveries (id, subscription_id, event_type, payload, status, attempts, max_attempts, next_attempt_at)
				VALUES (gen_random_uuid()::text, sub.id, event_kind, jsonb_build_object('company', v_new), 'pending', 0, 10, NOW());
			END LOOP;
			RETURN NULL;
		END;
		$$ LANGUAGE plpgsql
-- statement
DROP TRIGGER IF EXISTS track_contact_company_changes ON contact_companies
-- statement
CREATE CONSTRAINT TRIGGER track_contact_company_changes AFTER INSERT OR UPDATE OR DELETE ON contact_companies DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION track_contact_company_changes()
-- statement
DROP TRIGGER IF EXISTS webhook_contact_companies ON contact_companies
-- statement
CREATE CONSTRAINT TRIGGER webhook_contact_companies AFTER INSERT OR UPDATE OR DELETE ON contact_companies DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION webhook_contact_companies_trigger()
-- statement
DROP TRIGGER IF EXISTS webhook_companies ON companies
-- statement
CREATE TRIGGER webhook_companies AFTER INSERT OR UPDATE ON companies FOR EACH ROW EXECUTE FUNCTION webhook_companies_trigger()
-- statement
CREATE TABLE IF NOT EXISTS contact_opt_out_hash_key (
			id SMALLINT PRIMARY KEY DEFAULT 1 CHECK (id = 1),
			key BYTEA NOT NULL,
			created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
		)
-- statement
INSERT INTO contact_opt_out_hash_key (id, key)
			VALUES (1, uuid_send(gen_random_uuid()) || uuid_send(gen_random_uuid()))
			ON CONFLICT (id) DO NOTHING
-- statement
CREATE TABLE IF NOT EXISTS contact_opt_out_hashes (
			email_hash BYTEA NOT NULL,
			list_id VARCHAR(32) NOT NULL,
			status VARCHAR(20) NOT NULL CHECK (status IN ('unsubscribed', 'bounced', 'complained')),
			-- The contact had been removed from the list: they come back removed, so the
			-- opt-out still guards the list without making them a member again
			removed BOOLEAN NOT NULL DEFAULT false,
			opted_out_at TIMESTAMPTZ NOT NULL,
			recorded_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
			source VARCHAR(20) NOT NULL CONSTRAINT contact_opt_out_hashes_source_check CHECK (source IN ('delete', 'retention', 'rename', 'migration')),
			PRIMARY KEY (email_hash, list_id)
		)
-- statement
CREATE INDEX IF NOT EXISTS idx_contact_opt_out_hashes_recorded_at ON contact_opt_out_hashes(recorded_at)
-- statement
CREATE INDEX IF NOT EXISTS idx_contact_opt_out_hashes_list_id ON contact_opt_out_hashes(list_id)
-- statement
CREATE OR REPLACE FUNCTION contact_opt_out_hash(p_email TEXT)
		RETURNS BYTEA AS $$
		DECLARE
			k BYTEA;
		BEGIN
			SELECT key INTO k FROM contact_opt_out_hash_key WHERE id = 1;
			IF k IS NULL THEN
				RAISE EXCEPTION 'contact_opt_out_hash_key has no key';
			END IF;
			RETURN sha256(k || convert_to(lower(btrim(p_email) COLLATE "C"), 'UTF8'));
		END;
		$$ LANGUAGE plpgsql STABLE;
-- statement
CREATE OR REPLACE FUNCTION apply_contact_opt_out_hashes(p_contact_id UUID, p_hash BYTEA)
		RETURNS VOID AS $$
		BEGIN
			IF NOT EXISTS (SELECT 1 FROM contact_opt_out_hashes WHERE email_hash = p_hash) THEN
				RETURN;
			END IF;

			PERFORM set_config('notifuse.opt_out_restore', 'on', true);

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

			PERFORM set_config('notifuse.opt_out_restore', 'off', true);

			DELETE FROM contact_opt_out_hashes WHERE email_hash = p_hash;
		END;
		$$ LANGUAGE plpgsql;
-- statement
CREATE OR REPLACE FUNCTION restore_contact_opt_outs()
		RETURNS TRIGGER AS $$
		BEGIN
			-- Most workspaces keep no hash: skip the hash computation on every insert then
			IF NOT EXISTS (SELECT 1 FROM contact_opt_out_hashes) THEN
				RETURN NEW;
			END IF;
			PERFORM apply_contact_opt_out_hashes(NEW.id, contact_opt_out_hash(NEW.email));
			RETURN NEW;
		END;
		$$ LANGUAGE plpgsql;
-- statement
CREATE OR REPLACE FUNCTION apply_contact_email_change()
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
			ON CONFLICT (email_hash, list_id) DO UPDATE
	SET status = EXCLUDED.status, removed = EXCLUDED.removed, opted_out_at = EXCLUDED.opted_out_at,
		recorded_at = EXCLUDED.recorded_at, source = EXCLUDED.source
	WHERE EXCLUDED.opted_out_at >= contact_opt_out_hashes.opted_out_at;

			PERFORM apply_contact_opt_out_hashes(NEW.id, new_hash);
			RETURN NEW;
		END;
		$$ LANGUAGE plpgsql;
-- statement
DROP TRIGGER IF EXISTS contact_before_changes_opt_out_restore_trigger ON contacts
-- statement
CREATE TRIGGER contact_before_changes_opt_out_restore_trigger AFTER INSERT ON contacts FOR EACH ROW EXECUTE FUNCTION restore_contact_opt_outs()
-- statement
DROP TRIGGER IF EXISTS contact_before_changes_email_change_trigger ON contacts
-- statement
CREATE TRIGGER contact_before_changes_email_change_trigger AFTER UPDATE OF email ON contacts FOR EACH ROW WHEN (OLD.email IS DISTINCT FROM NEW.email) EXECUTE FUNCTION apply_contact_email_change()
-- statement
CREATE TABLE IF NOT EXISTS contact_engagement (
			contact_id UUID PRIMARY KEY,
			last_engaged_at TIMESTAMPTZ NOT NULL
		)
-- statement
CREATE INDEX IF NOT EXISTS idx_contact_engagement_last_engaged_at ON contact_engagement(last_engaged_at)
-- statement
CREATE TABLE IF NOT EXISTS data_retention_state (
			id SMALLINT PRIMARY KEY DEFAULT 1 CHECK (id = 1),
			backfill_completed_at TIMESTAMPTZ
		)
-- statement
INSERT INTO data_retention_state (id, backfill_completed_at)
	VALUES (1, NOW()) ON CONFLICT (id) DO NOTHING
-- statement
CREATE TABLE IF NOT EXISTS data_retention_runs (
			id UUID PRIMARY KEY,
			started_at TIMESTAMPTZ NOT NULL,
			finished_at TIMESTAMPTZ,
			status VARCHAR(20) NOT NULL,
			policy JSONB NOT NULL DEFAULT '{}'::jsonb,
			results JSONB NOT NULL DEFAULT '{}'::jsonb,
			error TEXT
		)
-- statement
CREATE INDEX IF NOT EXISTS idx_data_retention_runs_started_at ON data_retention_runs(started_at DESC)
-- statement
CREATE TABLE IF NOT EXISTS data_retention_erasure_queue (
			id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
			email VARCHAR(255) NOT NULL,
			contact_id UUID,
			run_id UUID,
			enqueued_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
		)
-- statement
CREATE UNIQUE INDEX IF NOT EXISTS data_retention_erasure_queue_contact_id_key ON data_retention_erasure_queue(contact_id) WHERE contact_id IS NOT NULL
-- statement
CREATE INDEX IF NOT EXISTS idx_data_retention_erasure_queue_email ON data_retention_erasure_queue(email)
-- statement
ALTER TABLE data_retention_state ADD COLUMN IF NOT EXISTS message_history_cursor_at TIMESTAMPTZ
-- statement
ALTER TABLE data_retention_state ADD COLUMN IF NOT EXISTS message_history_cursor_id VARCHAR(255)
-- statement
ALTER TABLE data_retention_state ADD COLUMN IF NOT EXISTS contacts_days INTEGER NOT NULL DEFAULT 0
-- statement
ALTER TABLE data_retention_state ADD COLUMN IF NOT EXISTS contacts_pending_days INTEGER NOT NULL DEFAULT 0
-- statement
ALTER TABLE data_retention_state ADD COLUMN IF NOT EXISTS contacts_pending_at TIMESTAMPTZ
-- statement
ALTER TABLE data_retention_state ADD COLUMN IF NOT EXISTS exempt_list_ids TEXT[] NOT NULL DEFAULT '{}'
-- statement
ALTER TABLE data_retention_state ADD COLUMN IF NOT EXISTS exempt_segment_ids TEXT[] NOT NULL DEFAULT '{}'
-- statement
ALTER TABLE data_retention_state ADD COLUMN IF NOT EXISTS engagement_event_names TEXT[] NOT NULL DEFAULT '{}'
-- statement
ALTER TABLE data_retention_state ADD COLUMN IF NOT EXISTS pending_exempt_list_ids TEXT[] NOT NULL DEFAULT '{}'
-- statement
ALTER TABLE data_retention_state ADD COLUMN IF NOT EXISTS pending_exempt_segment_ids TEXT[] NOT NULL DEFAULT '{}'
-- statement
ALTER TABLE data_retention_state ADD COLUMN IF NOT EXISTS pending_engagement_event_names TEXT[] NOT NULL DEFAULT '{}'
-- statement
CREATE OR REPLACE FUNCTION contact_retention_expires_at(p_contact_id UUID)
		RETURNS TIMESTAMPTZ
		LANGUAGE sql STABLE AS $$
		SELECT CASE WHEN LEAST(x.cur, x.pend) IS NULL THEN NULL
		ELSE GREATEST(LEAST(x.cur, x.pend), c.db_created_at + INTERVAL '7 days') END
		FROM contacts c
		JOIN LATERAL (SELECT x.cur, x.pend FROM data_retention_state st
		LEFT JOIN contact_engagement e ON e.contact_id = c.id
		CROSS JOIN LATERAL (SELECT
			CASE WHEN st.contacts_days > 0 AND NOT (EXISTS (SELECT 1 FROM contact_lists cl WHERE cl.contact_id = c.id AND cl.list_id = ANY(st.exempt_list_ids) AND cl.deleted_at IS NULL)
			OR EXISTS (SELECT 1 FROM contact_segments cs WHERE cs.contact_id = c.id AND cs.segment_id = ANY(st.exempt_segment_ids)))
				THEN GREATEST(
			COALESCE(e.last_engaged_at, '-infinity'::timestamptz),
			LEAST(c.created_at, c.db_created_at),
			COALESCE((SELECT MAX(LEAST(ce.occurred_at, NOW())) FROM custom_events ce
				WHERE ce.contact_id = c.id AND ce.event_name = ANY(st.engagement_event_names) AND ce.deleted_at IS NULL), '-infinity'::timestamptz)) + make_interval(days => st.contacts_days) END AS cur,
			CASE WHEN st.contacts_pending_days > 0 AND st.contacts_pending_at IS NOT NULL
				AND NOT (EXISTS (SELECT 1 FROM contact_lists cl WHERE cl.contact_id = c.id AND cl.list_id = ANY(st.pending_exempt_list_ids) AND cl.deleted_at IS NULL)
			OR EXISTS (SELECT 1 FROM contact_segments cs WHERE cs.contact_id = c.id AND cs.segment_id = ANY(st.pending_exempt_segment_ids)))
				THEN GREATEST(GREATEST(
			COALESCE(e.last_engaged_at, '-infinity'::timestamptz),
			LEAST(c.created_at, c.db_created_at),
			COALESCE((SELECT MAX(LEAST(ce.occurred_at, NOW())) FROM custom_events ce
				WHERE ce.contact_id = c.id AND ce.event_name = ANY(st.pending_engagement_event_names) AND ce.deleted_at IS NULL), '-infinity'::timestamptz)) + make_interval(days => st.contacts_pending_days), st.contacts_pending_at) END AS pend
		) x
		WHERE st.id = 1
		AND st.backfill_completed_at IS NOT NULL
		AND (SELECT COUNT(*) FROM lists l WHERE l.id = ANY(st.exempt_list_ids) AND l.deleted_at IS NULL) = cardinality(st.exempt_list_ids)
		AND (SELECT COUNT(*) FROM segments sg WHERE sg.id = ANY(st.exempt_segment_ids) AND sg.status = 'active') = cardinality(st.exempt_segment_ids)) x ON TRUE
		WHERE c.id = p_contact_id
		$$
