package schema

// The tables of the sending engine. SendingWorkspaceStatements is what a workspace database
// needs and SendingSystemStatements what the system database needs. Nothing runs them yet
// outside the tests: neither a new installation nor a migration has these tables.
//
// Every statement can run again. A workspace upgrade that is interrupted starts over on the
// workspaces already done, so a second run must change neither the schema nor a row.
//
// An address is stored as the hash of contact_opt_out_hash, the one contact_opt_out_hashes
// uses, wherever it must outlive the contact who had it.

// SendingWorkspaceStatements returns everything a workspace database needs, in the order it
// must run. A migration that creates a message for an email still queued runs it after these:
// before them, message_history requires sent_at, and its triggers would announce the email as
// sent.
func SendingWorkspaceStatements() []string {
	statements := sendingTables()
	statements = append(statements, sendingMessageHistory()...)
	statements = append(statements, sendingBroadcasts()...)
	return append(statements, sendingOtherTables()...)
}

// SendingSystemStatements returns everything the system database needs, in the order it must
// run.
func SendingSystemStatements() []string {
	return []string{
		// When each workspace has work to do next, so that a server does not open every
		// workspace database to find out.
		`CREATE TABLE IF NOT EXISTS workspace_work (
			workspace_id VARCHAR(255) PRIMARY KEY,
			tx_next_due_at TIMESTAMPTZ,
			general_next_due_at TIMESTAMPTZ,
			hint_seq BIGINT NOT NULL DEFAULT 0,
			last_swept_at TIMESTAMPTZ
		) WITH (fillfactor = 50)`,
		`CREATE INDEX IF NOT EXISTS idx_workspace_work_tx_due ON workspace_work(tx_next_due_at) WHERE tx_next_due_at IS NOT NULL`,
		`CREATE INDEX IF NOT EXISTS idx_workspace_work_general_due ON workspace_work(general_next_due_at) WHERE general_next_due_at IS NOT NULL`,
		`CREATE INDEX IF NOT EXISTS idx_workspace_work_last_swept_at ON workspace_work(last_swept_at)`,
		// The version of the engine the servers run, in a single row.
		`CREATE TABLE IF NOT EXISTS engine_release_state (
			id INTEGER PRIMARY KEY CHECK (id = 1),
			active_version INTEGER NOT NULL,
			target_version INTEGER,
			marked_at TIMESTAMPTZ
		)`,
		`INSERT INTO engine_release_state (id, active_version) VALUES (1, 1) ON CONFLICT (id) DO NOTHING`,
	}
}

func sendingTables() []string {
	return []string{
		// The emails still to be sent. A row leaves when its email is concluded, and
		// message_history, which has a row of the same id, keeps what became of it.
		`CREATE TABLE IF NOT EXISTS send_requests (
			id VARCHAR(255) PRIMARY KEY,
			source_kind VARCHAR(50) NOT NULL,
			source_id VARCHAR(255),
			role VARCHAR(50) NOT NULL CHECK (role IN ('marketing', 'transactional')),
			commercial BOOLEAN NOT NULL,
			priority INTEGER NOT NULL,
			-- Empty when the recipient is not a contact
			contact_id UUID,
			contact_email TEXT NOT NULL,
			list_id VARCHAR(32),
			contact_automation_id VARCHAR(36),
			ab_variation_index INTEGER,
			template_id VARCHAR(32),
			template_version INTEGER,
			status VARCHAR(50) NOT NULL CHECK (status IN ('queued', 'claimed', 'retry', 'paused')),
			defer_reason VARCHAR(50),
			eligible_at TIMESTAMPTZ NOT NULL,
			expires_at TIMESTAMPTZ NOT NULL,
			created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
			claim_token UUID,
			claimed_at TIMESTAMPTZ,
			lease_until TIMESTAMPTZ,
			claimed_resume_seq INTEGER,
			attempts INTEGER NOT NULL DEFAULT 0,
			max_attempts INTEGER NOT NULL,
			-- The only integration allowed: forced by the caller, or the one that may already
			-- have taken the email
			forced_integration_id VARCHAR(255),
			pinned_integration_id VARCHAR(255),
			chain_link_index INTEGER NOT NULL DEFAULT 0,
			override_hard_bounce BOOLEAN NOT NULL DEFAULT false
		)`,
		`CREATE INDEX IF NOT EXISTS idx_send_requests_claim ON send_requests(role, priority, eligible_at, created_at) WHERE status IN ('queued', 'retry')`,
		`CREATE INDEX IF NOT EXISTS idx_send_requests_lease ON send_requests(lease_until) WHERE status = 'claimed'`,
		`CREATE INDEX IF NOT EXISTS idx_send_requests_source ON send_requests(source_kind, source_id, status)`,
		`CREATE INDEX IF NOT EXISTS idx_send_requests_contact_id ON send_requests(contact_id) WHERE contact_id IS NOT NULL`,
		`CREATE INDEX IF NOT EXISTS idx_send_requests_contact_email ON send_requests(contact_email) WHERE contact_id IS NULL`,

		// What an email is built from, encrypted, when a broadcast does not hold it.
		`CREATE TABLE IF NOT EXISTS send_request_inputs (
			request_id VARCHAR(255) PRIMARY KEY,
			encrypted_envelope TEXT NOT NULL,
			encrypted_template_data TEXT,
			encrypted_attachments TEXT,
			total_size_bytes INTEGER NOT NULL
		) WITH (toast.autovacuum_vacuum_cost_limit = 2000)`, // the files are large, and deleted soon: their room is reused sooner

		// The audience of a broadcast, frozen when it starts. departure_seq tells a broadcast
		// that went back to draft and started again from its first departure.
		`CREATE TABLE IF NOT EXISTS broadcast_recipients (
			broadcast_id VARCHAR(255) NOT NULL,
			departure_seq INTEGER NOT NULL,
			recipient_rank INTEGER NOT NULL,
			contact_id UUID NOT NULL,
			is_ab_sample BOOLEAN NOT NULL DEFAULT false,
			ab_variation_index INTEGER,
			status VARCHAR(50) NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'materialized')),
			request_id VARCHAR(255),
			PRIMARY KEY (broadcast_id, departure_seq, recipient_rank)
		)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_broadcast_recipients_contact ON broadcast_recipients(broadcast_id, departure_seq, contact_id)`,
		`CREATE INDEX IF NOT EXISTS idx_broadcast_recipients_pending ON broadcast_recipients(broadcast_id, departure_seq, is_ab_sample, recipient_rank) WHERE status = 'pending'`,
		`CREATE INDEX IF NOT EXISTS idx_broadcast_recipients_contact_id ON broadcast_recipients(contact_id)`,

		// What an outcome sets off, such as a webhook: written in its transaction, done later.
		`CREATE TABLE IF NOT EXISTS outbox (
			id UUID PRIMARY KEY,
			idempotency_key TEXT NOT NULL,
			kind VARCHAR(50) NOT NULL,
			contact_id UUID,
			payload JSONB NOT NULL,
			created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
			due_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
			claim_token UUID,
			lease_until TIMESTAMPTZ,
			attempts INTEGER NOT NULL DEFAULT 0,
			done_at TIMESTAMPTZ
		)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_outbox_idempotency_key ON outbox(idempotency_key)`,
		`CREATE INDEX IF NOT EXISTS idx_outbox_due_at ON outbox(due_at) WHERE done_at IS NULL`,
		`CREATE INDEX IF NOT EXISTS idx_outbox_lease_until ON outbox(lease_until) WHERE done_at IS NULL AND claim_token IS NOT NULL`,
		`CREATE INDEX IF NOT EXISTS idx_outbox_contact_id ON outbox(contact_id) WHERE contact_id IS NOT NULL`,
		`CREATE INDEX IF NOT EXISTS idx_outbox_done_at ON outbox(done_at) WHERE done_at IS NOT NULL`,

		// The provider events already applied. The id is the one ProviderEventID derives, so
		// an event delivered twice meets its own row, when its provider identifies it.
		`CREATE TABLE IF NOT EXISTS provider_events (
			id UUID PRIMARY KEY,
			received_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
		)`,
		`CREATE INDEX IF NOT EXISTS idx_provider_events_received_at ON provider_events(received_at)`,

		// The row that everything written about an address locks first.
		`CREATE TABLE IF NOT EXISTS address_states (
			address_hash BYTEA PRIMARY KEY,
			last_delivered_at TIMESTAMPTZ,
			soft_bounce_reset_at TIMESTAMPTZ,
			last_activity_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
		)`,
		`CREATE INDEX IF NOT EXISTS idx_address_states_last_activity_at ON address_states(last_activity_at)`,

		// Why an address receives no more emails, one row per cause.
		`CREATE TABLE IF NOT EXISTS suppressions (
			address_hash BYTEA NOT NULL,
			cause VARCHAR(50) NOT NULL CHECK (cause IN ('hard_bounce', 'complaint', 'soft_bounce')),
			active BOOLEAN NOT NULL,
			suppressed_at TIMESTAMPTZ,
			origin VARCHAR(50),
			lifted_at TIMESTAMPTZ,
			lifted_by VARCHAR(255),
			lifted_origin VARCHAR(50),
			PRIMARY KEY (address_hash, cause)
		)`,

		// One row per email that soft bounced, however many times it did.
		`CREATE TABLE IF NOT EXISTS soft_bounces (
			address_hash BYTEA NOT NULL,
			message_id VARCHAR(255) NOT NULL,
			bounced_at TIMESTAMPTZ NOT NULL,
			PRIMARY KEY (address_hash, message_id)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_soft_bounces_address_bounced_at ON soft_bounces(address_hash, bounced_at)`,
		`CREATE INDEX IF NOT EXISTS idx_soft_bounces_bounced_at ON soft_bounces(bounced_at)`,

		// The rate, the quota and the circuit breaker of an integration. Rates are in
		// thousandths of an email per second. Its rows are rewritten for every email: the free
		// half of a page lets PostgreSQL do so without touching the index.
		`CREATE TABLE IF NOT EXISTS integration_state (
			integration_id VARCHAR(255) PRIMARY KEY,
			tokens_milli BIGINT NOT NULL,
			tokens_updated_at TIMESTAMPTZ NOT NULL,
			effective_rate_milli_per_sec BIGINT NOT NULL,
			rate_reduced_at TIMESTAMPTZ,
			quota_suspended_until TIMESTAMPTZ,
			cb_state VARCHAR(50) NOT NULL DEFAULT 'closed' CHECK (cb_state IN ('closed', 'open', 'probing')),
			cb_consecutive_failures INTEGER NOT NULL DEFAULT 0,
			cb_open_until TIMESTAMPTZ,
			cb_probe_token UUID,
			cb_probe_until TIMESTAMPTZ,
			tx_waiting_until TIMESTAMPTZ
		) WITH (fillfactor = 50)`,

		// What an integration sent, per hour in UTC, for its 24 hour and monthly caps.
		`CREATE TABLE IF NOT EXISTS integration_cap_buckets (
			integration_id VARCHAR(255) NOT NULL,
			bucket_start TIMESTAMPTZ NOT NULL,
			counted_sends INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (integration_id, bucket_start)
		) WITH (fillfactor = 50)`,
		`CREATE INDEX IF NOT EXISTS idx_integration_cap_buckets_bucket_start ON integration_cap_buckets(bucket_start)`,

		// Since when every integration of a chain is unavailable.
		`CREATE TABLE IF NOT EXISTS role_chain_state (
			role VARCHAR(50) PRIMARY KEY CHECK (role IN ('marketing', 'transactional')),
			chain_down_since TIMESTAMPTZ,
			chain_down_alerted_at TIMESTAMPTZ
		)`,

		// The version of the engine this workspace accepts, in a single row that every
		// transaction of the engine reads first.
		`CREATE TABLE IF NOT EXISTS engine_state (
			id INTEGER PRIMARY KEY CHECK (id = 1),
			active_version INTEGER NOT NULL,
			migration_status VARCHAR(50) NOT NULL CHECK (migration_status IN ('ready', 'draining', 'migrating')),
			marked_at TIMESTAMPTZ
		)`,
		`INSERT INTO engine_state (id, active_version, migration_status) VALUES (1, 1, 'ready') ON CONFLICT (id) DO NOTHING`,
	}
}
