package migrations

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service"
	"github.com/lib/pq"
)

// The contact identity part of v46 gives contacts an id as their primary key and makes
// external_id unique (v46_contact_id.go). Three things in a workspace make it refuse to start,
// because converting them would mean choosing for the operator:
//
//   - an external_id held by several contacts: one of them would have to lose it;
//   - a broadcast that is sending: its task resumes from the address of the last recipient,
//     and the send would have to be redone from the start or abandoned;
//   - a segment whose conditions no longer compile: its stored query reads columns the
//     conversion removes, and it could not be rebuilt.
//
// The checks run before any migration writes, on every workspace that does not have
// contacts.id yet, whatever version it starts from: each query reads only the tables and
// columns that exist. They read through a DBQuerier: the read-only connections of a precheck,
// or the transaction of the workspace migration, which replays them under its locks.

// v46ContactIdentityShape says which of the tables and columns the checks read exist in a
// workspace database.
type v46ContactIdentityShape struct {
	contacts            bool
	contactsID          bool
	contactsExternalID  bool
	broadcasts          bool
	broadcastsStartedAt bool
	emailQueue          bool
	historyBroadcastID  bool
	segments            bool
}

const v46ContactIdentityShapeSQL = `
	SELECT to_regclass('contacts') IS NOT NULL,
	       EXISTS (SELECT 1 FROM pg_attribute WHERE attrelid = to_regclass('contacts') AND attname = 'id' AND NOT attisdropped),
	       EXISTS (SELECT 1 FROM pg_attribute WHERE attrelid = to_regclass('contacts') AND attname = 'external_id' AND NOT attisdropped),
	       to_regclass('broadcasts') IS NOT NULL,
	       EXISTS (SELECT 1 FROM pg_attribute WHERE attrelid = to_regclass('broadcasts') AND attname = 'started_at' AND NOT attisdropped),
	       to_regclass('email_queue') IS NOT NULL,
	       EXISTS (SELECT 1 FROM pg_attribute WHERE attrelid = to_regclass('message_history') AND attname = 'broadcast_id' AND NOT attisdropped),
	       to_regclass('segments') IS NOT NULL`

func readV46ContactIdentityShape(ctx context.Context, db DBQuerier) (v46ContactIdentityShape, error) {
	var s v46ContactIdentityShape
	err := db.QueryRowContext(ctx, v46ContactIdentityShapeSQL).Scan(
		&s.contacts, &s.contactsID, &s.contactsExternalID, &s.broadcasts, &s.broadcastsStartedAt,
		&s.emailQueue, &s.historyBroadcastID, &s.segments)
	if err != nil {
		return s, fmt.Errorf("failed to read the shape of the workspace database: %w", err)
	}
	return s, nil
}

// precheckContactIdentityV46 returns the reasons the contact identity part cannot start on a
// workspace: none when the workspace is ready, or already converted.
func precheckContactIdentityV46(ctx context.Context, systemDB DBQuerier, workspace *domain.Workspace, workspaceDB DBQuerier) ([]string, error) {
	shape, err := readV46ContactIdentityShape(ctx, workspaceDB)
	if err != nil {
		return nil, err
	}
	if !shape.contacts || shape.contactsID {
		return nil, nil
	}

	var reasons []string

	duplicates, err := v46DuplicateExternalIDs(ctx, workspaceDB, shape, workspace.ID)
	if err != nil {
		return nil, err
	}
	reasons = append(reasons, duplicates...)

	started, err := v46BroadcastsWithAStartedTask(ctx, systemDB, workspace.ID)
	if err != nil {
		return nil, err
	}
	finished, err := v46BroadcastsFinishedBefore44(ctx, systemDB, workspace.ID)
	if err != nil {
		return nil, err
	}
	inFlight, err := v46BroadcastsInFlight(ctx, workspaceDB, shape, workspace.ID, v46PreviousVersion, started, finished)
	if err != nil {
		return nil, err
	}
	reasons = append(reasons, inFlight...)

	segments, err := v46SegmentsThatDoNotCompile(ctx, workspaceDB, shape, workspace.ID)
	if err != nil {
		return nil, err
	}
	return append(reasons, segments...), nil
}

// v46DuplicateExternalIDsListSQL is given to the operator: it lists every external_id held by
// several contacts.
const v46DuplicateExternalIDsListSQL = `SELECT external_id, count(*) FROM contacts WHERE external_id <> '' GROUP BY external_id HAVING count(*) > 1 ORDER BY external_id`

// v46DuplicateExternalIDsShown bounds how many duplicated values a reason quotes.
const v46DuplicateExternalIDsShown = 20

// v46DuplicateExternalIDs reports the external_id values several contacts hold. An empty
// external_id is no identifier: the conversion stores it as NULL, and it is not counted.
func v46DuplicateExternalIDs(ctx context.Context, db DBQuerier, shape v46ContactIdentityShape, workspaceID string) ([]string, error) {
	if !shape.contactsExternalID {
		return nil, nil
	}
	rows, err := db.QueryContext(ctx, `
		SELECT external_id, count(*), count(*) OVER ()
		FROM contacts
		WHERE external_id <> ''
		GROUP BY external_id
		HAVING count(*) > 1
		ORDER BY external_id
		LIMIT $1`, v46DuplicateExternalIDsShown)
	if err != nil {
		return nil, fmt.Errorf("failed to look for duplicated external_id values: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var total int64
	var shown []string
	for rows.Next() {
		var value string
		var holders int64
		if err := rows.Scan(&value, &holders, &total); err != nil {
			return nil, fmt.Errorf("failed to read a duplicated external_id: %w", err)
		}
		shown = append(shown, fmt.Sprintf("%q (%d contacts)", value, holders))
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to read the duplicated external_id values: %w", err)
	}
	if total == 0 {
		return nil, nil
	}

	first := "they are"
	if total > int64(len(shown)) {
		first = fmt.Sprintf("the first %d are", len(shown))
	}
	return []string{fmt.Sprintf(
		"workspace %s: %d external_id value(s) are held by several contacts, and from 46.0 an external_id identifies one contact; %s %s. "+
			"With the previous version of Notifuse, change or clear external_id on the contacts that must not keep it, then start the upgrade again. "+
			"This query, run on the workspace database, lists them all: %s",
		workspaceID, total, first, strings.Join(shown, ", "), v46DuplicateExternalIDsListSQL)}, nil
}

// v46BroadcastsWithAStartedTask returns the broadcasts of a workspace whose send task shows
// that sending started, as BroadcastService does before it lets a scheduled broadcast go back
// to draft (taskShowsSendStarted: the task is running or completed, a run holds its lease, a
// run took place since it was scheduled, or it saved progress), or keeps the address of a
// last recipient, which that check does not look at. tasks stores its dates in UTC, without
// a time zone.
func v46BroadcastsWithAStartedTask(ctx context.Context, systemDB DBQuerier, workspaceID string) ([]string, error) {
	rows, err := systemDB.QueryContext(ctx, `
		SELECT DISTINCT broadcast_id
		FROM tasks
		WHERE workspace_id = $1 AND type = 'send_broadcast' AND broadcast_id IS NOT NULL
		  AND (status IN ('running', 'completed')
		       OR timeout_after > (NOW() AT TIME ZONE 'UTC')
		       OR last_run_at > created_at
		       OR CASE WHEN jsonb_typeof(state->'send_broadcast'->'recipient_offset') = 'number'
		               THEN (state->'send_broadcast'->>'recipient_offset')::numeric > 0 ELSE FALSE END
		       OR CASE WHEN jsonb_typeof(state->'send_broadcast'->'enqueued_count') = 'number'
		               THEN (state->'send_broadcast'->>'enqueued_count')::numeric > 0 ELSE FALSE END
		       OR COALESCE(state->'send_broadcast'->>'last_processed_email', '') <> '')
		ORDER BY broadcast_id`, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to read the send tasks of workspace %s: %w", workspaceID, err)
	}
	defer func() { _ = rows.Close() }()

	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("failed to read a send task of workspace %s: %w", workspaceID, err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to read the send tasks of workspace %s: %w", workspaceID, err)
	}
	return ids, nil
}

// v46BroadcastsFinishedBefore44 returns, for a database below 44.0, the broadcasts whose send
// task completed with no phase (v44FinishedSendsSQL). Before 44.0 a scheduled A/B broadcast
// sent every variation to its whole audience, completed its task and stayed scheduled: 44.0
// marks those processed, in the same upgrade and before the conversion runs. They are sent,
// not sending, and nothing an operator could do with the previous version would finish them.
func v46BroadcastsFinishedBefore44(ctx context.Context, systemDB DBQuerier, workspaceID string) ([]string, error) {
	var version sql.NullString
	err := systemDB.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = 'db_version'`).Scan(&version)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("failed to read the version of the database: %w", err)
	}
	if number, err := strconv.ParseFloat(strings.TrimSpace(version.String), 64); err != nil || number >= 44 {
		// At 44.0 or above the repair already ran. A version that cannot be read excuses
		// nothing: every broadcast is checked.
		return nil, nil
	}

	rows, err := systemDB.QueryContext(ctx, `SELECT broadcast_id FROM (`+v44FinishedSendsSQL+`) finished WHERE workspace_id = $1 ORDER BY broadcast_id`, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to read the sends finished before 44.0 of workspace %s: %w", workspaceID, err)
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("failed to read a send finished before 44.0 of workspace %s: %w", workspaceID, err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to read the sends finished before 44.0 of workspace %s: %w", workspaceID, err)
	}
	return ids, nil
}

// The statuses of a broadcast that is sending, and those of one that will not send again.
// 'sending' and 'sent' are the names 'processing' and 'processed' had before 21.0.
const (
	v46BroadcastSendingStatuses  = `'processing', 'paused', 'testing', 'test_completed', 'winner_selected', 'sending'`
	v46BroadcastTerminalStatuses = `'processed', 'cancelled', 'failed', 'sent'`
)

// v46BroadcastsInFlightSQL lists the broadcasts that block the conversion, with why:
//
//   - 'sending': its status says it is sending, paused, or in an A/B test;
//   - 'queue': emails of it are still in the queue to be sent or retried, whatever its
//     status (a processed broadcast still drains its queue). A failure with no retry date is
//     final, whatever attempts it has left: nothing sends it again by itself;
//   - 'started': it is not finished and its sending started (started_at, an email queued or
//     sent, or its task, whose broadcasts are given as $1). The scheduled broadcasts given as
//     $2 are left out: 44.0 marks them processed before the conversion runs
//     (v46BroadcastsFinishedBefore44).
func v46BroadcastsInFlightSQL(shape v46ContactIdentityShape) string {
	unfinished, queued := "FALSE", "FALSE"
	if shape.emailQueue {
		unfinished = `EXISTS (SELECT 1 FROM email_queue q WHERE q.source_type = 'broadcast' AND q.source_id = b.id
			AND (q.status IN ('pending', 'processing', 'paused') OR (q.status = 'failed' AND q.attempts < q.max_attempts AND q.next_retry_at IS NOT NULL)))`
		queued = `EXISTS (SELECT 1 FROM email_queue q WHERE q.source_type = 'broadcast' AND q.source_id = b.id)`
	}
	startedAt := "FALSE"
	if shape.broadcastsStartedAt {
		startedAt = "b.started_at IS NOT NULL"
	}
	sent := "FALSE"
	if shape.historyBroadcastID {
		sent = `EXISTS (SELECT 1 FROM message_history m WHERE m.broadcast_id = b.id)`
	}
	return `
		SELECT id, name, status, why FROM (
			SELECT b.id, b.name, b.status,
			       CASE WHEN b.status IN (` + v46BroadcastSendingStatuses + `) THEN 'sending'
			            WHEN ` + unfinished + ` THEN 'queue'
			            WHEN b.status NOT IN (` + v46BroadcastTerminalStatuses + `)
			                 AND NOT (b.status = 'scheduled' AND b.id = ANY($2::text[]))
			                 AND (` + startedAt + ` OR ` + queued + ` OR ` + sent + ` OR b.id = ANY($1::text[])) THEN 'started'
			       END AS why
			FROM broadcasts b
		) checked
		WHERE why IS NOT NULL
		ORDER BY id`
}

// v46PreviousVersion names, for an operator, the version a database comes from.
const v46PreviousVersion = "the previous version of Notifuse"

// v46BroadcastsInFlight reports the broadcasts that are sending. startedTasks are the
// broadcasts whose task, in the system database, shows a started send, and finishedBefore44
// those 44.0 is about to mark processed; the replay inside the workspace transaction has no
// access to the system database and passes neither, 44.0 having run by then. previous names the
// version that can finish them.
func v46BroadcastsInFlight(ctx context.Context, db DBQuerier, shape v46ContactIdentityShape, workspaceID, previous string, startedTasks, finishedBefore44 []string) ([]string, error) {
	if !shape.broadcasts {
		return nil, nil
	}
	// Empty arrays, never NULL: "id = ANY(NULL)" is unknown, and would hide a broadcast.
	rows, err := db.QueryContext(ctx, v46BroadcastsInFlightSQL(shape), pq.Array(v46NonNil(startedTasks)), pq.Array(v46NonNil(finishedBefore44)))
	if err != nil {
		return nil, fmt.Errorf("failed to look for broadcasts that are sending: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var reasons []string
	for rows.Next() {
		var id, name, status, why string
		if err := rows.Scan(&id, &name, &status, &why); err != nil {
			return nil, fmt.Errorf("failed to read a broadcast that is sending: %w", err)
		}
		var state string
		switch why {
		case "sending":
			state = "is sending, paused or in an A/B test"
		case "queue":
			state = "still has emails in the queue"
		default:
			state = "has started sending"
		}
		fix := "let it finish or cancel it"
		if why == "started" && status == string(domain.BroadcastStatusDraft) {
			// A draft can do neither. One can have a history: before 44.0, a test sent
			// through the API was recorded under its broadcast.
			fix = "delete it"
		}
		reasons = append(reasons, fmt.Sprintf(
			"workspace %s: broadcast %q (%s, status %s) %s. "+
				"With %s, %s, then start the upgrade again.",
			workspaceID, name, id, status, state, previous, fix))
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to read the broadcasts that are sending: %w", err)
	}
	return reasons, nil
}

func v46NonNil(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

// v46SegmentsThatDoNotCompile reports the segments whose conditions the query builder of this
// version refuses, among those RegenerateSegmentSQL recompiles: one it left out would stop the
// conversion half-way. The conversion recompiles every segment from its tree, since a stored
// query reads contacts by their address: a segment that does not compile would be left with
// a query that cannot run, and a segment has no status to say so.
//
// A database below 36.0 still names timeline kinds the old way in its trees, and one below
// 18.0 names a leaf's source "table"; v18 and v36 rewrite them before the conversion runs, so
// the check applies the same rewrites first.
func v46SegmentsThatDoNotCompile(ctx context.Context, db DBQuerier, shape v46ContactIdentityShape, workspaceID string) ([]string, error) {
	if !shape.segments {
		return nil, nil
	}
	rows, err := db.QueryContext(ctx, `SELECT id, name, tree FROM segments WHERE `+recompiledSegmentsCondition+` ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("failed to read the segments: %w", err)
	}
	defer func() { _ = rows.Close() }()

	qb := service.NewQueryBuilder()
	var reasons []string
	for rows.Next() {
		var id, name string
		var treeJSON []byte
		if err := rows.Scan(&id, &name, &treeJSON); err != nil {
			return nil, fmt.Errorf("failed to read a segment: %w", err)
		}
		if problem := v46SegmentCompileProblem(qb, treeJSON); problem != "" {
			reasons = append(reasons, fmt.Sprintf(
				"workspace %s: segment %q (%s) cannot be recompiled: %s. "+
					"With the previous version of Notifuse, correct its conditions or delete it, then start the upgrade again.",
				workspaceID, name, id, problem))
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to read the segments: %w", err)
	}
	return reasons, nil
}

// v46Pre18TreeKey is the key v18 renames to "source" in every stored tree: a tree that still
// has it was stored before 18.0.
const v46Pre18TreeKey = `"table":`

// v46SegmentCompileProblem says why a stored tree does not compile, or nothing when it does.
// It first rewrites the tree as the migrations between the stored version and 46.0 will: a
// tree stored before 18.0 gets v18's rename, and a segment v18 deletes (it reads a contact
// column v18 drops) has nothing to report. v19's rewrite of webhook_event matches no text
// stored as jsonb, so it changes nothing and is not replayed.
func v46SegmentCompileProblem(qb *service.QueryBuilder, treeJSON []byte) string {
	if text := string(treeJSON); strings.Contains(text, v46Pre18TreeKey) {
		for _, dropped := range []string{"lifetime_value", "orders_count", "last_order_at"} {
			if strings.Contains(text, dropped) {
				return ""
			}
		}
		treeJSON = []byte(strings.ReplaceAll(text, v46Pre18TreeKey, `"source":`))
	}
	var tree domain.TreeNode
	if err := json.Unmarshal(treeJSON, &tree); err != nil {
		return fmt.Sprintf("its conditions are not valid JSON (%v)", err)
	}
	renameTimelineKindsInTree(&tree)
	if _, _, err := qb.BuildSQL(&tree); err != nil {
		return err.Error()
	}
	return ""
}
