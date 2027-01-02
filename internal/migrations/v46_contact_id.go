package migrations

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"

	"github.com/Notifuse/notifuse/internal/database/schema"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service"
	"github.com/Notifuse/notifuse/pkg/logger"
	"github.com/lib/pq"
)

// The contact identity part of v46.
//
// Until 46.0 a contact was its email address: contacts had the address as primary key, and
// every table that holds something about a contact named it by that address. From 46.0 a
// contact has an id (contacts.id, a UUID), its email is a unique column that can change, and
// external_id is unique among the contacts that carry one.
//
// The tables fall in two groups:
//
//   - the contact's own rows (list subscriptions, segment memberships, the segment queue,
//     engagement, journeys, the trigger log, the timeline, custom events) lose their address
//     column and get contact_id, NOT NULL. A row whose address no contact holds belongs to
//     nobody: it is counted, logged and deleted. The opt-outs among them are kept as hashes;
//   - what was addressed to an email (message history, the email queue, inbound webhook
//     events, web sessions, pages and goals) keeps that address as it was written and gets
//     contact_id beside it, nullable: the id of the contact that holds the address today,
//     which is the contact the previous version showed those rows under.
//
// One transaction per workspace, under ACCESS EXCLUSIVE locks on every table it touches:
// every instance of the previous version must be stopped first. Nothing here writes a
// timeline entry, sends a webhook or starts an automation: user triggers are disabled for
// the duration.
//
// On a converted workspace only legacy trigger names from earlier v46 builds need upgrading.

// v46ContactIdentityTables are the tables the conversion locks, in the order it locks them,
// and whose user triggers it disables: the tables it rewrites, automation_node_executions
// (rows of a deleted journey go with it), and broadcasts, segments and automations, which it
// reads to decide and must not see change.
var v46ContactIdentityTables = []string{
	"contacts",
	"contact_lists",
	"contact_segments",
	"contact_segment_queue",
	"contact_engagement",
	"contact_automations",
	"automation_node_executions",
	"automation_trigger_log",
	"contact_timeline",
	"custom_events",
	"message_history",
	"email_queue",
	"inbound_webhook_events",
	"web_sessions",
	"web_pages",
	"web_goals",
	"data_retention_erasure_queue",
	"contact_opt_out_hashes",
	"broadcasts",
	"segments",
	"automations",
}

// v46ContactTable is a table that holds a contact's own rows.
type v46ContactTable struct {
	name string
	// source is the column that named the contact by its address.
	source string
	// key lists the columns that, with the contact, make a row unique; unique says whether
	// such a key exists at all. Two rows of one contact that share it cannot both stay.
	unique bool
	key    []string
	// keep orders the rows of one contact that share a key: the first one stays. It reads
	// the row as t, and t.exact, true when the row carries the contact's address as stored.
	keep string
	// constraint is the key by contact_id, created by the statement that converts the table.
	constraint string
}

// v46ContactTables are converted in this order. A table can hold several rows for one
// contact only when an address was written in another case than the contact's, which
// custom events allowed before 45.0 and which the rows derived from them carried over.
var v46ContactTables = []v46ContactTable{
	{
		name: "contact_lists", source: "email", unique: true, key: []string{"list_id"},
		// The most restrictive status wins: an opt-out must not be lost to a subscription
		// written under another spelling of the address.
		keep:       `CASE t.status WHEN 'complained' THEN 0 WHEN 'bounced' THEN 1 WHEN 'unsubscribed' THEN 2 ELSE 3 END, t.exact DESC, t.created_at, t.email`,
		constraint: `ADD CONSTRAINT contact_lists_pkey PRIMARY KEY (contact_id, list_id)`,
	},
	{
		name: "contact_segments", source: "email", unique: true, key: []string{"segment_id"},
		keep:       `t.exact DESC, t.matched_at, t.email`,
		constraint: `ADD CONSTRAINT contact_segments_pkey PRIMARY KEY (contact_id, segment_id)`,
	},
	{
		name: "contact_segment_queue", source: "email", unique: true,
		keep:       `t.exact DESC, t.queued_at, t.email`,
		constraint: `ADD CONSTRAINT contact_segment_queue_pkey PRIMARY KEY (contact_id)`,
	},
	{
		name: "contact_engagement", source: "email", unique: true,
		// The latest engagement is the contact's: keeping an earlier one would bring the
		// end of its retention period forward.
		keep:       `t.last_engaged_at DESC, t.exact DESC, t.email`,
		constraint: `ADD CONSTRAINT contact_engagement_pkey PRIMARY KEY (contact_id)`,
	},
	{
		// Journeys are never merged: each one ran, with its own executions. Those that
		// would share a start are moved apart instead (v46MoveCollidingJourneysFunction).
		name: "contact_automations", source: "contact_email",
		constraint: `ADD CONSTRAINT ` + schema.ContactAutomationsJourneyKey + ` UNIQUE (automation_id, contact_id, entered_at)`,
	},
	{
		name: "automation_trigger_log", source: "contact_email", unique: true, key: []string{"automation_id"},
		keep:       `t.exact DESC, t.triggered_at, t.id`,
		constraint: `ADD CONSTRAINT ` + schema.AutomationTriggerLogContactKey + ` UNIQUE (automation_id, contact_id)`,
	},
	{name: "contact_timeline", source: "email"},
	{name: "custom_events", source: "email"},
}

// v46AddressTables keep the address a row was written for, and get the contact that holds it.
var v46AddressTables = []struct{ name, address string }{
	{"message_history", "contact_email"},
	{"email_queue", "contact_email"},
	{"inbound_webhook_events", "recipient_email"},
}

// v46WebTables are the partitioned web analytics parents. They get contact_id by an UPDATE of
// the identified rows rather than by a rewrite: most visits are anonymous, and a rewrite
// would copy every partition for the few rows that name a contact.
var v46WebTables = []string{"web_sessions", "web_pages", "web_goals"}

// v46LooseAddressesSQL fills v46_loose_addresses with every address the contact's own rows
// carry that no contact holds as stored, and the contact it belongs to all the same: the
// only contact whose address is the same but for the case. None, or several, and the address
// belongs to nobody (contact_id NULL).
func v46LooseAddressesSQL() string {
	var sources []string
	for _, t := range v46ContactTables {
		sources = append(sources, fmt.Sprintf(
			`SELECT t.%[2]s::text AS email FROM %[1]s t WHERE NOT EXISTS (SELECT 1 FROM contacts x WHERE x.email = t.%[2]s)`,
			t.name, t.source))
	}
	return `INSERT INTO v46_loose_addresses (email, contact_id)
		SELECT a.email, CASE WHEN count(c.id) = 1 THEN (array_agg(c.id))[1] END
		FROM (
			` + strings.Join(sources, "\n\t\t\tUNION\n\t\t\t") + `
		) a
		LEFT JOIN contacts c ON lower(c.email) = lower(a.email)
		GROUP BY a.email`
}

// The two functions that give a row its contact while the tables are converted. They are
// created and dropped inside the migration's transaction.
const (
	// v46ContactIDExactFunction: the contact that holds the address as stored. For the rows
	// addressed to an email, which the previous version read and erased by that equality.
	v46ContactIDExactFunction = `CREATE FUNCTION v46_contact_id_exact(p_email text) RETURNS uuid
		LANGUAGE sql STABLE STRICT AS $$ SELECT id FROM contacts WHERE email = p_email $$`
	// v46ContactIDFunction: the same, and failing that the contact v46_loose_addresses gives
	// the address to. For the contact's own rows.
	v46ContactIDFunction = `CREATE FUNCTION v46_contact_id(p_email text) RETURNS uuid
		LANGUAGE sql STABLE STRICT AS $$
		SELECT COALESCE((SELECT id FROM contacts WHERE email = p_email),
		                (SELECT contact_id FROM v46_loose_addresses WHERE email = p_email)) $$`
)

// v46CandidatesCTE names, for one table, the rows of the contacts that have rows under
// another spelling of their address: the only rows that can collide. Each comes with its
// contact and whether it carries the contact's address as stored.
func v46CandidatesCTE(t v46ContactTable) string {
	return fmt.Sprintf(`candidates AS (
			SELECT t.ctid AS row_id, c.id AS contact_id, TRUE AS exact, t.*
			FROM %[1]s t
			JOIN contacts c ON c.email = t.%[2]s
			WHERE c.id IN (SELECT l.contact_id FROM v46_loose_addresses l WHERE l.contact_id IS NOT NULL)
			UNION ALL
			SELECT t.ctid, l.contact_id, FALSE, t.*
			FROM %[1]s t
			JOIN v46_loose_addresses l ON l.email = t.%[2]s
			WHERE l.contact_id IS NOT NULL
		)`, t.name, t.source)
}

// v46DeleteOrphansSQL deletes the rows whose address belongs to nobody.
func v46DeleteOrphansSQL(t v46ContactTable) string {
	return fmt.Sprintf(`DELETE FROM %[1]s t USING v46_loose_addresses l WHERE l.contact_id IS NULL AND t.%[2]s = l.email`, t.name, t.source)
}

// v46KeepOrphanOptOutsSQL keeps as hashes the opt-outs v46DeleteOrphansSQL is about to delete
// from contact_lists, so that a contact created later at the address finds them again.
//
// Several of them can share a hash and a list (two spellings of one mailbox), with a hash
// already there: the strongest status wins, then its latest date, and the result is removed
// when any of them was. OptOutHashOnConflict does not fit, since it lets a recent unsubscribe
// replace an older complaint. A hash that does not change keeps its source and its date of
// recording, from which its deletion is counted.
const v46KeepOrphanOptOutsSQL = `WITH lost AS (
		SELECT contact_opt_out_hash(t.email) AS email_hash, t.list_id, t.status,
		       t.deleted_at IS NOT NULL AS removed, COALESCE(t.updated_at, t.created_at, NOW()) AS opted_out_at
		FROM contact_lists t
		JOIN v46_loose_addresses l ON l.email = t.email
		WHERE l.contact_id IS NULL AND t.status IN ('unsubscribed', 'bounced', 'complained')
	), known AS (
		SELECT * FROM lost
		UNION ALL
		SELECT h.email_hash, h.list_id, h.status, h.removed, h.opted_out_at
		FROM contact_opt_out_hashes h
		WHERE (h.email_hash, h.list_id) IN (SELECT email_hash, list_id FROM lost)
	), merged AS (
		SELECT DISTINCT ON (email_hash, list_id) email_hash, list_id, status,
		       bool_or(removed) OVER (PARTITION BY email_hash, list_id) AS removed, opted_out_at
		FROM known
		ORDER BY email_hash, list_id,
		         CASE status WHEN 'complained' THEN 0 WHEN 'bounced' THEN 1 ELSE 2 END, opted_out_at DESC
	)
	INSERT INTO contact_opt_out_hashes AS kept (email_hash, list_id, status, removed, opted_out_at, recorded_at, source)
	SELECT email_hash, list_id, status, removed, opted_out_at, NOW(), 'migration' FROM merged
	ON CONFLICT (email_hash, list_id) DO UPDATE
	SET status = EXCLUDED.status, removed = EXCLUDED.removed, opted_out_at = EXCLUDED.opted_out_at,
		recorded_at = EXCLUDED.recorded_at, source = EXCLUDED.source
	WHERE (kept.status, kept.removed, kept.opted_out_at) IS DISTINCT FROM (EXCLUDED.status, EXCLUDED.removed, EXCLUDED.opted_out_at)`

// v46DropUnownedQueueSQL removes from the email queue the emails no contact owns, and counts
// them. They are personal, and nothing could check their recipient before they leave. Those
// that failed for good go too, since an operator can retry them. Their message history stays.
const v46DropUnownedQueueSQL = `WITH dropped AS (
		DELETE FROM email_queue WHERE contact_id IS NULL RETURNING source_type, status
	)
	SELECT source_type, status, count(*) FROM dropped GROUP BY source_type, status ORDER BY source_type, status`

// v46DeleteCollisionsSQL deletes, among the rows of one contact that share a key, all but the
// one t.keep puts first.
func v46DeleteCollisionsSQL(t v46ContactTable) string {
	partition := append([]string{"t.contact_id"}, prefixed("t.", t.key)...)
	return fmt.Sprintf(`WITH %[1]s, ranked AS (
			SELECT t.row_id, row_number() OVER (PARTITION BY %[2]s ORDER BY %[3]s) AS position
			FROM candidates t
		)
		DELETE FROM %[4]s WHERE ctid IN (SELECT row_id FROM ranked WHERE position > 1)`,
		v46CandidatesCTE(t), strings.Join(partition, ", "), t.keep, t.name)
}

func prefixed(prefix string, names []string) []string {
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = prefix + n
	}
	return out
}

// v46MoveCollidingJourneysFunction returns how many journeys it moved. When several journeys
// of one contact in one automation started at the same instant (one per spelling of the
// address), they are taken in the order of their ids: the first keeps its date, and each of
// the others gets the first following microsecond no journey of that contact in that
// automation has.
var v46MoveCollidingJourneysFunction = `CREATE FUNCTION v46_move_colliding_journeys() RETURNS integer
	LANGUAGE plpgsql AS $$
	DECLARE
		r RECORD;
		v_at TIMESTAMPTZ;
		v_moved INTEGER := 0;
	BEGIN
		FOR r IN
			WITH ` + v46CandidatesCTE(v46ContactTable{name: "contact_automations", source: "contact_email"}) + `
			SELECT id, automation_id, contact_id, entered_at FROM (
				SELECT t.id, t.automation_id, t.contact_id, t.entered_at,
				       row_number() OVER (PARTITION BY t.automation_id, t.contact_id, t.entered_at ORDER BY t.id) AS position
				FROM candidates t
				WHERE t.entered_at IS NOT NULL
			) ranked
			WHERE position > 1
			ORDER BY automation_id, contact_id, entered_at, id
		LOOP
			v_at := r.entered_at;
			LOOP
				v_at := v_at + INTERVAL '1 microsecond';
				EXIT WHEN NOT EXISTS (
					SELECT 1 FROM contact_automations j
					WHERE j.automation_id = r.automation_id AND j.entered_at = v_at
					  AND v46_contact_id(j.contact_email) = r.contact_id);
			END LOOP;
			UPDATE contact_automations SET entered_at = v_at WHERE id = r.id;
			v_moved := v_moved + 1;
		END LOOP;
		RETURN v_moved;
	END;
	$$`

// v46ConvertContactTableSQL gives a table its contact_id in one rewrite: the column takes the
// contact of each row's address, the address column goes, taking its keys and indexes with
// it, and the key by contact_id is built. PostgreSQL refuses to add a column and change its
// type in one statement, hence the column added as text first.
func v46ConvertContactTableSQL(t v46ContactTable) []string {
	convert := fmt.Sprintf(`ALTER TABLE %[1]s ALTER COLUMN contact_id TYPE uuid USING v46_contact_id(%[2]s), ALTER COLUMN contact_id SET NOT NULL, DROP COLUMN %[2]s`, t.name, t.source)
	if t.constraint != "" {
		convert += ", " + t.constraint
	}
	return []string{
		fmt.Sprintf(`ALTER TABLE %s ADD COLUMN contact_id text`, t.name),
		convert,
	}
}

// v46DropGeneratedTriggersSQL drops every legacy automation trigger on contact_timeline and every
// function generated for one, those of paused and deleted automations included: their bodies
// read the address column the conversion removes, and a body is not checked until it runs.
const v46DropGeneratedTriggersSQL = `DO $$
	DECLARE
		r RECORD;
	BEGIN
		FOR r IN SELECT t.tgname FROM pg_trigger t
		         WHERE t.tgrelid = 'contact_timeline'::regclass AND NOT t.tgisinternal
		           AND t.tgname LIKE 'automation\_trigger\_%' AND t.tgname NOT LIKE '%-%'
		LOOP
			EXECUTE format('DROP TRIGGER %I ON contact_timeline', r.tgname);
		END LOOP;
		FOR r IN SELECT p.oid::regprocedure AS signature FROM pg_proc p
		         WHERE p.pronamespace = current_schema()::regnamespace
		           AND p.proname LIKE 'automation\_trigger\_%' AND p.proname NOT LIKE '%-%' AND p.prorettype = 'trigger'::regtype
		LOOP
			EXECUTE 'DROP FUNCTION ' || r.signature;
		END LOOP;
	END $$`

// v46DropChangedSignaturesSQL drops the functions whose arguments change, under every
// signature a workspace may still have: CREATE OR REPLACE would add an overload beside them.
const v46DropChangedSignaturesSQL = `DO $$
	DECLARE
		r RECORD;
	BEGIN
		FOR r IN SELECT p.oid::regprocedure AS signature FROM pg_proc p
		         WHERE p.pronamespace = current_schema()::regnamespace
		           AND p.proname IN ('automation_enroll_contact', 'contact_retention_expires_at')
		LOOP
			EXECUTE 'DROP FUNCTION ' || r.signature;
		END LOOP;
	END $$`

// v46ContactIdentityFunctions are the functions of the schema keyed by contacts.id, in the
// texts a new workspace runs (database.InitializeWorkspaceDatabase). The triggers that call
// the ones that already existed stay as they are: a trigger names its function, not its body.
func v46ContactIdentityFunctions() []string {
	functions := []string{
		schema.TrackContactChangesFunctionV46(),
		schema.TrackContactListChangesFunctionV46(),
		schema.ApplyMessageStatusToContactListsFunctionV46(),
		schema.TrackMessageHistoryChangesFunctionV46(),
		schema.TrackInboundWebhookEventChangesFunctionV46(),
		schema.TrackContactSegmentChangesFunctionV46(),
		schema.QueueContactForSegmentRecomputationFunctionV46(),
		schema.TrackCustomEventTimelineFunctionV46(),
		schema.WebhookContactsTriggerFunctionV46(),
		schema.WebhookContactListsTriggerFunctionV46(),
		schema.WebhookContactSegmentsTriggerFunctionV46(),
		schema.WebhookMessageHistoryTriggerFunctionV46(),
		schema.WebhookCustomEventsTriggerFunctionV46(),
		schema.AutomationEnrollContactFunctionV46(),
	}
	// The opt-out hashes: their functions, the trigger of a contact's creation and the new
	// trigger of an email change.
	functions = append(functions, schema.ContactOptOutStatementsV46()...)
	return append(functions, schema.ContactRetentionExpiresAtFunctionV46())
}

// System database: the tasks that walk contacts in the order of their address restart from
// the beginning, since they now walk them in the order of their id. The cursor, the offset
// and the counters go together: a count kept beside a cursor reset would count contacts
// twice. A task that never ran, or already restarted, is left alone, so running this again
// changes nothing.
const (
	v46ResetSegmentBuildsSQL = `UPDATE tasks
		SET state = jsonb_set(state - 'progress', '{build_segment}',
		        ((state->'build_segment') - 'last_email')
		        || '{"contact_offset": 0, "processed_count": 0, "matched_count": 0}'::jsonb),
		    progress = 0,
		    updated_at = NOW() AT TIME ZONE 'UTC'
		WHERE type = 'build_segment' AND status <> 'completed'
		  AND jsonb_typeof(state->'build_segment') = 'object'
		  AND (state->'build_segment' ? 'last_email'
		       OR (NOT state->'build_segment' ? 'last_contact_id'
		           AND CASE WHEN jsonb_typeof(state->'build_segment'->'contact_offset') = 'number'
		                    THEN (state->'build_segment'->>'contact_offset')::numeric > 0 ELSE FALSE END))`

	v46ResetEngagementBackfillsSQL = `UPDATE tasks
		SET state = jsonb_set(state - 'progress', '{data_retention_backfill}',
		        ((state->'data_retention_backfill') - 'after_email')
		        || '{"contacts": 0, "engaged": 0}'::jsonb),
		    progress = 0,
		    updated_at = NOW() AT TIME ZONE 'UTC'
		WHERE type = 'data_retention_backfill' AND status <> 'completed'
		  AND jsonb_typeof(state->'data_retention_backfill') = 'object'
		  AND state->'data_retention_backfill' ? 'after_email'`
)

// contactIdentitySystemV46Statements is the system part. The system transaction stays open,
// idle, while every workspace is converted, which can take long: the timeouts that would end
// it meanwhile are lifted.
func contactIdentitySystemV46Statements() []string {
	return []string{
		liftIdleTimeout,
		liftTransactionTimeout,
		v46ResetSegmentBuildsSQL,
		v46ResetEngagementBackfillsSQL,
	}
}

func applyContactIdentitySystemV46(ctx context.Context, db DBExecutor) error {
	for _, statement := range contactIdentitySystemV46Statements() {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("contact identity (v46): %w", err)
		}
	}
	return nil
}

// v46ContactIdentity converts one workspace.
type v46ContactIdentity struct {
	ctx         context.Context
	db          DBExecutor
	workspaceID string
	log         logger.Logger
}

// applyContactIdentityWorkspaceV46 runs the contact identity part of the v46 workspace
// migration in the migration's transaction.
func applyContactIdentityWorkspaceV46(ctx context.Context, workspace *domain.Workspace, db DBExecutor) error {
	c := &v46ContactIdentity{
		ctx:         ctx,
		db:          db,
		workspaceID: workspace.ID,
		log:         logger.NewLogger().WithField("workspace", workspace.ID).WithField("migration", "v46 contact identity"),
	}
	if err := c.run(); err != nil {
		return fmt.Errorf("contact identity (v46): %w", err)
	}
	return nil
}

func (c *v46ContactIdentity) exec(step, statement string, args ...interface{}) (int64, error) {
	result, err := c.db.ExecContext(c.ctx, statement, args...)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", step, err)
	}
	// A statement that reports no count (DDL) reports zero.
	affected, _ := result.RowsAffected()
	return affected, nil
}

func (c *v46ContactIdentity) execAll(step string, statements ...string) error {
	for _, statement := range statements {
		if _, err := c.exec(step, statement); err != nil {
			return err
		}
	}
	return nil
}

func (c *v46ContactIdentity) run() error {
	// It covers the whole transaction, the parts that follow included: it is lifted until the
	// end of the transaction, not restored.
	if _, err := c.exec("set the timeouts", liftTransactionTimeout); err != nil {
		return err
	}
	shape, err := readV46ContactIdentityShape(c.ctx, c.db)
	if err != nil {
		return err
	}
	if shape.contactsID {
		// Earlier development builds already converted contacts, but installed
		// unquoted names. A second run must leave the new triggers untouched.
		installed, err := c.noteAndDropAutomationTriggers()
		if err != nil {
			return err
		}
		return c.rebuildAutomationTriggers(installed)
	}

	// 1. The timeouts of the transaction are saved, and restored at the end for the parts
	// that follow. A rewrite cut short by statement_timeout would fail again at every start;
	// lock_timeout bounds the wait behind an instance of the previous version still running.
	if err := c.execAll("set the timeouts",
		`SELECT set_config('notifuse.v46_contact_id_statement_timeout', current_setting('statement_timeout'), true)`,
		`SELECT set_config('notifuse.v46_contact_id_lock_timeout', current_setting('lock_timeout'), true)`,
		`SET LOCAL statement_timeout = 0`,
		`SET LOCAL lock_timeout = '5s'`,
	); err != nil {
		return err
	}

	// 2. Every table at once, in one fixed order, then the checks again: what the precheck
	// read can have changed since, and under the locks it cannot change any more.
	if _, err := c.exec("lock the tables", `LOCK TABLE `+strings.Join(v46ContactIdentityTables, ", ")+` IN ACCESS EXCLUSIVE MODE`); err != nil {
		return err
	}
	if err := c.checkAgain(shape); err != nil {
		return err
	}

	// 3. No trigger of ours fires while rows are deleted, moved or updated. The triggers of
	// foreign keys stay: the executions of a deleted journey must go with it.
	for _, table := range v46ContactIdentityTables {
		if _, err := c.exec("disable the triggers of "+table, `ALTER TABLE `+table+` DISABLE TRIGGER USER`); err != nil {
			return err
		}
	}
	// A trigger and its function that 42.0 stopped installing, and that a workspace created
	// before it still has: the function reads contact_lists by email.
	if err := c.execAll("drop the status trigger of before 42",
		`DROP TRIGGER IF EXISTS message_history_status_trigger ON message_history`,
		`DROP FUNCTION IF EXISTS update_contact_lists_on_status_change()`,
	); err != nil {
		return err
	}

	// 4. The automation triggers are noted, then all dropped with their functions.
	installed, err := c.noteAndDropAutomationTriggers()
	if err != nil {
		return err
	}

	// 5. contacts.
	if err := c.convertContacts(); err != nil {
		return err
	}

	// 6 and 7. The contact's own rows. The opt-outs of nobody become hashes on the way, which
	// the constraint of 45 refuses.
	if err := c.execAll("let an opt-out hash come from an email change or this upgrade",
		`ALTER TABLE contact_opt_out_hashes
			DROP CONSTRAINT IF EXISTS `+schema.OptOutHashSourceCheck+`,
			ADD CONSTRAINT `+schema.OptOutHashSourceCheck+` CHECK (`+schema.OptOutHashSourceCheckExpression+`)`,
	); err != nil {
		return err
	}
	if err := c.convertContactTables(); err != nil {
		return err
	}

	// 8. What was addressed to an email.
	if err := c.convertAddressTables(); err != nil {
		return err
	}

	// 9. Functions.
	if _, err := c.exec("drop the functions whose arguments change", v46DropChangedSignaturesSQL); err != nil {
		return err
	}
	if err := c.execAll("install the functions", v46ContactIdentityFunctions()...); err != nil {
		return err
	}

	// 10. Automations.
	if err := c.rebuildAutomationTriggers(installed); err != nil {
		return err
	}

	// 11. Segments.
	if err := c.recompileSegments(); err != nil {
		return err
	}

	// 12. Back to normal.
	for _, table := range v46ContactIdentityTables {
		if _, err := c.exec("enable the triggers of "+table, `ALTER TABLE `+table+` ENABLE TRIGGER USER`); err != nil {
			return err
		}
	}
	return c.execAll("finish",
		`DROP FUNCTION v46_move_colliding_journeys()`,
		`DROP FUNCTION v46_contact_id(text)`,
		`DROP FUNCTION v46_contact_id_exact(text)`,
		`DROP TABLE v46_loose_addresses`,
		// The planner knows nothing of the new columns until the tables are analyzed, and
		// the first requests after the upgrade read them.
		`ANALYZE contacts, contact_lists, contact_segments, contact_segment_queue, contact_engagement, contact_automations, automation_trigger_log, contact_timeline, custom_events, message_history, email_queue, inbound_webhook_events`,
		`SELECT set_config('lock_timeout', current_setting('notifuse.v46_contact_id_lock_timeout'), true)`,
		`SELECT set_config('statement_timeout', current_setting('notifuse.v46_contact_id_statement_timeout'), true)`,
	)
}

// checkAgain replays, under the locks, the checks that depend on rows an instance of the
// previous version could still write. The task check is not replayed: the workspace
// migration has no connection to the system database, and a send that started since the
// precheck shows in the broadcast's status, its queue or its history. The scheduled A/B
// broadcasts sent before 44.0, which the precheck let through, are processed by now.
func (c *v46ContactIdentity) checkAgain(shape v46ContactIdentityShape) error {
	reasons, err := v46DuplicateExternalIDs(c.ctx, c.db, shape, c.workspaceID)
	if err != nil {
		return err
	}
	inFlight, err := v46BroadcastsInFlight(c.ctx, c.db, shape, c.workspaceID, v46PreviousVersion, nil, nil)
	if err != nil {
		return err
	}
	if reasons = append(reasons, inFlight...); len(reasons) > 0 {
		return fmt.Errorf("the workspace changed since it was checked, nothing was changed in it: %s %s", strings.Join(reasons, " "), v46StoppedMidwayAdvice)
	}
	return nil
}

// v46StoppedMidwayAdvice ends a refusal raised while the conversion runs: the workspaces
// converted before stay converted, and the system database still says the previous version,
// which would start on them and fail.
const v46StoppedMidwayAdvice = "Workspaces converted before this one stay converted, so do not start the previous version of Notifuse on these databases: " +
	"stop every instance of the previous version, restore the backup made before the upgrade, settle the above with the previous version, then start the upgrade again."

// noteAndDropAutomationTriggers records unambiguous live triggers for rebuilding
// and removes the old triggers and functions. Current names survive a rerun.
func (c *v46ContactIdentity) noteAndDropAutomationTriggers() ([]installedAutomationTrigger, error) {
	// Count all candidates before filtering. A paused or deleted automation
	// can still own the old trigger if its DROP failed. Reassigning it to a
	// live namesake would start sends that were previously dormant.
	rows, err := c.db.QueryContext(c.ctx, `
		WITH legacy AS (
			-- Unquoted ASCII identifiers fold I to i even in Turkish locales.
			SELECT id, 'automation_trigger_' || lower(replace(id, '-', '') COLLATE "C") AS legacy_name
			FROM automations
		), candidates AS (
			SELECT id, legacy_name, count(*) OVER (PARTITION BY legacy_name) AS owners
			FROM legacy
		)
		SELECT a.id, a.root_node_id, a.trigger_config, pg_get_triggerdef(t.oid), c.owners
		FROM automations a
		JOIN candidates c ON c.id = a.id
		LEFT JOIN pg_trigger t ON t.tgrelid = to_regclass('contact_timeline')
			AND NOT t.tgisinternal AND t.tgname = c.legacy_name
		WHERE a.status = 'live' AND a.deleted_at IS NULL
		  AND NOT EXISTS (
			SELECT 1 FROM pg_trigger current_trigger
			WHERE current_trigger.tgrelid = to_regclass('contact_timeline')
			  AND NOT current_trigger.tgisinternal
			  AND current_trigger.tgname = '`+service.AutomationTriggerPrefix+`' || a.id COLLATE "C")
		ORDER BY a.id`)
	if err != nil {
		return nil, fmt.Errorf("read legacy automation triggers: %w", err)
	}
	defer rows.Close()
	var installed []installedAutomationTrigger
	var ambiguous []string
	for rows.Next() {
		var a installedAutomationTrigger
		var root, def sql.NullString
		var owners int
		if err := rows.Scan(&a.id, &root, &a.triggerConfig, &def, &owners); err != nil {
			return nil, fmt.Errorf("read legacy automation trigger: %w", err)
		}
		switch {
		case !def.Valid:
			// Some old clients created live rows without ever activating them.
			c.log.WithField("automation", a.id).Warn("Live automation has no trigger installed and enrols nobody: pause it and activate it again")
		case owners > 1:
			ambiguous = append(ambiguous, a.id)
		default:
			a.rootNodeID = root.String
			a.installedDef = def.String
			installed = append(installed, a)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read legacy automation triggers: %w", err)
	}
	for _, id := range ambiguous {
		if err := c.pauseAutomation(id, "multiple automation IDs map to the same legacy trigger"); err != nil {
			return nil, err
		}
	}

	if _, err := c.exec("drop the automation triggers", v46DropGeneratedTriggersSQL); err != nil {
		return nil, err
	}
	return installed, nil
}

// convertContacts gives contacts its id and makes it the primary key, keeps the address
// unique, and stores an empty external_id as NULL: the unique index on external_id, built
// with the other indexes, leaves NULL out.
func (c *v46ContactIdentity) convertContacts() error {
	if _, err := c.exec("clear the empty external_id values", `UPDATE contacts SET external_id = NULL WHERE external_id = ''`); err != nil {
		return err
	}
	var primaryKey string
	if err := c.db.QueryRowContext(c.ctx,
		`SELECT conname FROM pg_constraint WHERE conrelid = 'contacts'::regclass AND contype = 'p'`).Scan(&primaryKey); err != nil {
		return fmt.Errorf("read the primary key of contacts: %w", err)
	}
	return c.execAll("give contacts an id",
		`ALTER TABLE contacts
			ADD COLUMN id UUID NOT NULL DEFAULT gen_random_uuid(),
			DROP CONSTRAINT `+pq.QuoteIdentifier(primaryKey)+`,
			ADD CONSTRAINT contacts_pkey PRIMARY KEY (id),
			ALTER COLUMN email SET NOT NULL,
			ADD CONSTRAINT `+schema.ContactsEmailKeyName+` UNIQUE (email)`,
		`DROP INDEX IF EXISTS idx_contacts_external_id`,
	)
}

// convertContactTables converts the tables that hold a contact's own rows: the rows of no
// contact go, the rows of one contact that would share a key are reduced to one, and each
// table is rewritten once.
func (c *v46ContactIdentity) convertContactTables() error {
	if err := c.execAll("resolve the addresses no contact holds as stored",
		`CREATE TABLE v46_loose_addresses (email text PRIMARY KEY, contact_id uuid)`,
		v46LooseAddressesSQL(),
		`ANALYZE v46_loose_addresses`,
		v46ContactIDExactFunction,
		v46ContactIDFunction,
		v46MoveCollidingJourneysFunction,
	); err != nil {
		return err
	}

	var orphanAddresses, resolvedAddresses int64
	if err := c.db.QueryRowContext(c.ctx,
		`SELECT count(*) FILTER (WHERE contact_id IS NULL), count(*) FILTER (WHERE contact_id IS NOT NULL) FROM v46_loose_addresses`,
	).Scan(&orphanAddresses, &resolvedAddresses); err != nil {
		return fmt.Errorf("count the addresses no contact holds as stored: %w", err)
	}

	for _, table := range v46ContactTables {
		if orphanAddresses > 0 {
			if err := c.deleteOrphans(table); err != nil {
				return err
			}
		}
		if resolvedAddresses > 0 {
			if err := c.settleCollisions(table); err != nil {
				return err
			}
		}
		if err := c.execAll("convert "+table.name, v46ConvertContactTableSQL(table)...); err != nil {
			return err
		}
	}
	return nil
}

// deleteOrphans deletes the rows of a table whose address belongs to nobody, and says how
// many went.
func (c *v46ContactIdentity) deleteOrphans(table v46ContactTable) error {
	var executions int64
	if table.name == "contact_automations" {
		// Their executions go with them, through the foreign key.
		if err := c.db.QueryRowContext(c.ctx, `
			SELECT count(*) FROM automation_node_executions e
			JOIN contact_automations t ON t.id = e.contact_automation_id
			JOIN v46_loose_addresses l ON l.email = t.contact_email
			WHERE l.contact_id IS NULL`).Scan(&executions); err != nil {
			return fmt.Errorf("count the executions of journeys of no contact: %w", err)
		}
	}
	if table.name == "contact_lists" {
		kept, err := c.exec("keep the opt-outs of no contact", v46KeepOrphanOptOutsSQL)
		if err != nil {
			return err
		}
		if kept > 0 {
			c.log.WithField("table", "contact_opt_out_hashes").WithField("rows", kept).
				Info("Kept the opt-outs of addresses no contact holds")
		}
	}
	deleted, err := c.exec("delete the rows of no contact in "+table.name, v46DeleteOrphansSQL(table))
	if err != nil {
		return err
	}
	if deleted > 0 {
		c.log.WithField("table", table.name).WithField("rows", deleted).
			Warn("Deleted rows whose address no contact holds")
	}
	if executions > 0 {
		c.log.WithField("table", "automation_node_executions").WithField("rows", executions).
			Warn("Deleted the executions of journeys whose address no contact holds")
	}
	return nil
}

// settleCollisions leaves one row where several rows of one contact share a key, and moves
// apart the journeys that share a start.
func (c *v46ContactIdentity) settleCollisions(table v46ContactTable) error {
	if table.name == "contact_automations" {
		var moved int64
		if err := c.db.QueryRowContext(c.ctx, `SELECT v46_move_colliding_journeys()`).Scan(&moved); err != nil {
			return fmt.Errorf("move apart the journeys that share a start: %w", err)
		}
		if moved > 0 {
			c.log.WithField("table", table.name).WithField("rows", moved).
				Warn("Moved journeys of one contact that started at the same instant under two spellings of its address")
		}
		return nil
	}
	if !table.unique {
		return nil
	}
	deleted, err := c.exec("merge the rows of one contact in "+table.name, v46DeleteCollisionsSQL(table))
	if err != nil {
		return err
	}
	if deleted > 0 {
		c.log.WithField("table", table.name).WithField("rows", deleted).
			Warn("Deleted rows that repeated another row of the same contact under another spelling of its address")
	}
	return nil
}

// convertAddressTables notes the contact on what was addressed to an email, removes the queued
// emails of nobody, replaces the key of the erasure requests, and builds the indexes.
func (c *v46ContactIdentity) convertAddressTables() error {
	for _, table := range v46AddressTables {
		if err := c.execAll("note the contact on "+table.name,
			fmt.Sprintf(`ALTER TABLE %s ADD COLUMN contact_id text`, table.name),
			fmt.Sprintf(`ALTER TABLE %s ALTER COLUMN contact_id TYPE uuid USING v46_contact_id_exact(%s)`, table.name, table.address),
		); err != nil {
			return err
		}
	}
	if err := c.dropUnownedQueue(); err != nil {
		return err
	}
	for _, table := range v46WebTables {
		if err := c.execAll("note the contact on "+table,
			fmt.Sprintf(`ALTER TABLE %s ADD COLUMN contact_id uuid`, table),
			fmt.Sprintf(`UPDATE %s w SET contact_id = c.id FROM contacts c WHERE w.contact_email IS NOT NULL AND c.email = w.contact_email`, table),
		); err != nil {
			return err
		}
	}

	// A request written before 46.0 is for a contact already deleted: it keeps its address
	// and has no contact_id. A manual deletion writes a request too, and has no run.
	var primaryKey string
	if err := c.db.QueryRowContext(c.ctx,
		`SELECT conname FROM pg_constraint WHERE conrelid = 'data_retention_erasure_queue'::regclass AND contype = 'p'`).Scan(&primaryKey); err != nil {
		return fmt.Errorf("read the primary key of data_retention_erasure_queue: %w", err)
	}
	if err := c.execAll("give the erasure requests an id",
		`ALTER TABLE data_retention_erasure_queue
			DROP CONSTRAINT `+pq.QuoteIdentifier(primaryKey)+`,
			ADD COLUMN id UUID NOT NULL DEFAULT gen_random_uuid(),
			ADD COLUMN contact_id UUID,
			ALTER COLUMN run_id DROP NOT NULL,
			ADD CONSTRAINT data_retention_erasure_queue_pkey PRIMARY KEY (id)`,
	); err != nil {
		return err
	}

	indexes := append(schema.ContactIDIndexesV46(), schema.WebAnalyticsContactIDIndexesV46()...)
	indexes = append(indexes, schema.EmailQueueContactIDIndexV46)
	indexes = append(indexes, schema.ErasureQueueIndexesV46()...)
	return c.execAll("build the indexes", indexes...)
}

// dropUnownedQueue removes the queued emails no contact owns, and says how many went.
func (c *v46ContactIdentity) dropUnownedQueue() error {
	rows, err := c.db.QueryContext(c.ctx, v46DropUnownedQueueSQL)
	if err != nil {
		return fmt.Errorf("remove the queued emails of no contact: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var source, status string
		var count int64
		if err := rows.Scan(&source, &status, &count); err != nil {
			return fmt.Errorf("count the queued emails of no contact: %w", err)
		}
		c.log.WithField("table", "email_queue").WithField("source", source).WithField("status", status).WithField("rows", count).
			Warn("Removed queued emails whose address no contact holds")
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("remove the queued emails of no contact: %w", err)
	}
	return nil
}

// rebuildAutomationTriggers installs again, with the generator of this version, the trigger
// of each live automation that had one. An automation whose trigger cannot be rebuilt (its
// stored configuration no longer generates, would enrol more contacts than the trigger it
// had, or names something this workspace does not have) is paused, as an operator would
// pause it: its old trigger is gone, and a live automation that enrols nobody would look
// healthy. Activating it again builds its trigger from its configuration.
func (c *v46ContactIdentity) rebuildAutomationTriggers(installed []installedAutomationTrigger) error {
	generator := service.NewAutomationTriggerGenerator(service.NewQueryBuilder())
	result, err := installAutomationTriggers(c.ctx, c.db, generator, installed, "rebuild the automation triggers", "v46_automation_trigger", false)
	if err != nil {
		return err
	}

	ids := make([]string, 0, len(result.Skipped))
	for id := range result.Skipped {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if err := c.pauseAutomation(id, result.Skipped[id]); err != nil {
			return err
		}
	}
	return nil
}

func (c *v46ContactIdentity) pauseAutomation(id, reason string) error {
	if _, err := c.exec("pause automation "+id,
		`UPDATE automations SET status = 'paused', updated_at = NOW() WHERE id = $1 AND status = 'live'`, id); err != nil {
		return err
	}
	c.log.WithField("automation", id).WithField("reason", reason).
		Warn("Paused an automation whose trigger could not be rebuilt: check its trigger and activate it again")
	return nil
}

// recompileSegments stores, for every segment, the query the builder of this version compiles
// from its tree, and marks it for a rebuild. The precheck refused the upgrade for a segment
// that does not compile, so one that fails here was saved since: the conversion stops rather
// than leave it with a query that cannot run.
//
// The contact a segment's last error names by its address is noted on it by id as well. Its
// date, and the errors that name no contact, stay as they are.
func (c *v46ContactIdentity) recompileSegments() error {
	result, err := RegenerateSegmentSQL(c.ctx, c.db)
	if err != nil {
		return fmt.Errorf("recompile the segments: %w", err)
	}
	if len(result.Skipped) > 0 {
		ids := make([]string, 0, len(result.Skipped))
		for id := range result.Skipped {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		problems := make([]string, 0, len(ids))
		for _, id := range ids {
			problems = append(problems, fmt.Sprintf("segment %s: %s", id, result.Skipped[id]))
		}
		return fmt.Errorf("recompile the segments: %s. Correct or delete these segments. %s", strings.Join(problems, "; "), v46StoppedMidwayAdvice)
	}
	_, err = c.exec("note the contact on the segments' last errors", `
		UPDATE segments s
		SET last_error = s.last_error || jsonb_build_object('contact_id', c.id)
		FROM contacts c
		WHERE jsonb_typeof(s.last_error) = 'object'
		  AND COALESCE(s.last_error->>'email', '') <> ''
		  AND c.email = s.last_error->>'email'`)
	return err
}
