package migrations

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service"
)

// The conversion itself is tested on PostgreSQL (tests/integration,
// migration_v46_contact_id_test.go): a statement list checked against a mock would only say
// that the code issues the statements it issues. These tests cover what does not need a
// database: the decisions taken in Go, the words given to the operator, and the lists the
// statements are built from.

var (
	// A workspace as 45 leaves it.
	v46ShapeOf45 = v46ContactIdentityShape{
		contacts: true, contactsExternalID: true, broadcasts: true, broadcastsStartedAt: true,
		emailQueue: true, historyBroadcastID: true, segments: true,
	}
	// A workspace the conversion already ran on.
	v46ConvertedShape = v46ContactIdentityShape{
		contacts: true, contactsID: true, contactsExternalID: true, broadcasts: true, broadcastsStartedAt: true,
		emailQueue: true, historyBroadcastID: true, segments: true,
	}
)

// expectV46RunStart expects the first statements of the conversion of a workspace.
func expectV46RunStart(mock sqlmock.Sqlmock, s v46ContactIdentityShape) {
	mock.ExpectExec(regexp.QuoteMeta(liftTransactionTimeout)).WillReturnResult(sqlmock.NewResult(0, 0))
	expectV46Shape(mock, s)
}

func expectV46Shape(mock sqlmock.Sqlmock, s v46ContactIdentityShape) {
	mock.ExpectQuery(regexp.QuoteMeta(v46ContactIdentityShapeSQL)).WillReturnRows(
		sqlmock.NewRows([]string{"contacts", "id", "external_id", "broadcasts", "started_at", "email_queue", "broadcast_id", "segments"}).
			AddRow(s.contacts, s.contactsID, s.contactsExternalID, s.broadcasts, s.broadcastsStartedAt, s.emailQueue, s.historyBroadcastID, s.segments))
}

func TestContactIdentitySystemV46Statements(t *testing.T) {
	statements := contactIdentitySystemV46Statements()
	assert.Equal(t, []string{
		`SET LOCAL idle_in_transaction_session_timeout = 0`,
		`SELECT set_config('transaction_timeout', '0', true) WHERE current_setting('transaction_timeout', true) IS NOT NULL`,
		v46ResetSegmentBuildsSQL,
		v46ResetEngagementBackfillsSQL,
	}, statements)

	// Each reset touches the tasks of its type that are not finished and still hold a cursor
	// by address, so that a second run finds nothing to reset.
	assert.Contains(t, v46ResetSegmentBuildsSQL, `type = 'build_segment' AND status <> 'completed'`)
	assert.Contains(t, v46ResetSegmentBuildsSQL, `? 'last_email'`)
	assert.Contains(t, v46ResetSegmentBuildsSQL, `NOT state->'build_segment' ? 'last_contact_id'`)
	assert.Contains(t, v46ResetEngagementBackfillsSQL, `type = 'data_retention_backfill' AND status <> 'completed'`)
	assert.Contains(t, v46ResetEngagementBackfillsSQL, `? 'after_email'`)
}

func TestApplyContactIdentitySystemV46_NamesThePartOnFailure(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	mock.ExpectExec(regexp.QuoteMeta(contactIdentitySystemV46Statements()[0])).WillReturnError(errors.New("connection reset"))

	err = applyContactIdentitySystemV46(context.Background(), db)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "contact identity (v46)")
	assert.NoError(t, mock.ExpectationsWereMet())
}

// Every table the conversion changes is locked, once: a table changed without its lock could
// be written by an instance of the previous version in the middle of the conversion.
func TestV46ContactIdentityTables_CoverEveryConvertedTable(t *testing.T) {
	locked := map[string]int{}
	for _, table := range v46ContactIdentityTables {
		locked[table]++
	}
	for table, times := range locked {
		assert.Equal(t, 1, times, "%s is locked more than once", table)
	}

	var converted []string
	for _, table := range v46ContactTables {
		converted = append(converted, table.name)
	}
	for _, table := range v46AddressTables {
		converted = append(converted, table.name)
	}
	converted = append(converted, v46WebTables...)
	converted = append(converted, "contacts", "data_retention_erasure_queue", "contact_opt_out_hashes",
		// Deleted from through the journeys' foreign key, and read to decide.
		"automation_node_executions", "broadcasts", "segments", "automations")
	for _, table := range converted {
		assert.Contains(t, locked, table)
	}
	assert.Len(t, locked, len(converted), "a locked table is in none of the lists the conversion works from")
}

func TestV46ContactTables(t *testing.T) {
	byName := map[string]v46ContactTable{}
	for _, table := range v46ContactTables {
		byName[table.name] = table
		if table.unique {
			assert.NotEmpty(t, table.keep, "%s: rows that share a key need an order to choose the one that stays", table.name)
			assert.NotEmpty(t, table.constraint, "%s: a key by contact needs its constraint", table.name)
		} else {
			assert.Empty(t, table.keep, "%s has no key by contact: nothing to choose", table.name)
		}
	}

	// An opt-out is never lost to a subscription written under another spelling.
	assert.True(t, strings.HasPrefix(byName["contact_lists"].keep,
		`CASE t.status WHEN 'complained' THEN 0 WHEN 'bounced' THEN 1 WHEN 'unsubscribed' THEN 2 ELSE 3 END`))
	// The latest engagement is kept.
	assert.True(t, strings.HasPrefix(byName["contact_engagement"].keep, `t.last_engaged_at DESC`))
	// Journeys are moved apart, never merged, but still get their key.
	assert.False(t, byName["contact_automations"].unique)
	assert.Contains(t, byName["contact_automations"].constraint, `UNIQUE (automation_id, contact_id, entered_at)`)
	// The timeline and custom events can hold any number of rows per contact.
	assert.Empty(t, byName["contact_timeline"].constraint)
	assert.Empty(t, byName["custom_events"].constraint)
}

func TestV46ConvertContactTableSQL(t *testing.T) {
	assert.Equal(t, []string{
		`ALTER TABLE contact_lists ADD COLUMN contact_id text`,
		`ALTER TABLE contact_lists ALTER COLUMN contact_id TYPE uuid USING v46_contact_id(email), ALTER COLUMN contact_id SET NOT NULL, DROP COLUMN email, ADD CONSTRAINT contact_lists_pkey PRIMARY KEY (contact_id, list_id)`,
	}, v46ConvertContactTableSQL(v46ContactTables[0]))

	assert.Equal(t, []string{
		`ALTER TABLE contact_timeline ADD COLUMN contact_id text`,
		`ALTER TABLE contact_timeline ALTER COLUMN contact_id TYPE uuid USING v46_contact_id(email), ALTER COLUMN contact_id SET NOT NULL, DROP COLUMN email`,
	}, v46ConvertContactTableSQL(v46ContactTable{name: "contact_timeline", source: "email"}))
}

func TestV46CollisionAndOrphanSQL(t *testing.T) {
	lists := v46ContactTables[0]
	collisions := v46DeleteCollisionsSQL(lists)
	assert.Contains(t, collisions, `PARTITION BY t.contact_id, t.list_id ORDER BY `+lists.keep)
	assert.Contains(t, collisions, `DELETE FROM contact_lists WHERE ctid IN (SELECT row_id FROM ranked WHERE position > 1)`)

	queue := v46ContactTable{name: "contact_segment_queue", source: "email", unique: true, keep: "t.queued_at"}
	assert.Contains(t, v46DeleteCollisionsSQL(queue), `PARTITION BY t.contact_id ORDER BY t.queued_at`)

	assert.Equal(t,
		`DELETE FROM automation_trigger_log t USING v46_loose_addresses l WHERE l.contact_id IS NULL AND t.contact_email = l.email`,
		v46DeleteOrphansSQL(v46ContactTable{name: "automation_trigger_log", source: "contact_email"}))
}

// The addresses to resolve are read from every table of a contact's own rows, by the column
// that table names the contact with.
func TestV46LooseAddressesSQL(t *testing.T) {
	sql := v46LooseAddressesSQL()
	for _, table := range v46ContactTables {
		assert.Contains(t, sql, "SELECT t."+table.source+"::text AS email FROM "+table.name+" t WHERE NOT EXISTS (SELECT 1 FROM contacts x WHERE x.email = t."+table.source+")")
	}
	// One contact with that address but for the case, or nobody.
	assert.Contains(t, sql, `CASE WHEN count(c.id) = 1 THEN (array_agg(c.id))[1] END`)
	assert.Contains(t, sql, `LEFT JOIN contacts c ON lower(c.email) = lower(a.email)`)
}

func TestPrecheckContactIdentityV46_SkipsAWorkspaceWithNothingToConvert(t *testing.T) {
	for name, shape := range map[string]v46ContactIdentityShape{
		"no contacts table": {},
		"already converted": v46ConvertedShape,
	} {
		t.Run(name, func(t *testing.T) {
			systemDB, systemMock, err := sqlmock.New()
			require.NoError(t, err)
			defer func() { _ = systemDB.Close() }()
			workspaceDB, mock, err := sqlmock.New()
			require.NoError(t, err)
			defer func() { _ = workspaceDB.Close() }()
			expectV46Shape(mock, shape)

			reasons, err := precheckContactIdentityV46(context.Background(), systemDB, &domain.Workspace{ID: "ws1"}, workspaceDB)
			require.NoError(t, err)
			assert.Empty(t, reasons)
			assert.NoError(t, mock.ExpectationsWereMet())
			assert.NoError(t, systemMock.ExpectationsWereMet())
		})
	}
}

// The four checks run in order, the task check on the system database, and their reasons
// come back together: an operator sees everything to fix at once.
func TestPrecheckContactIdentityV46_GivesEveryReason(t *testing.T) {
	systemDB, systemMock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = systemDB.Close() }()
	workspaceDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = workspaceDB.Close() }()

	expectV46Shape(mock, v46ShapeOf45)
	mock.ExpectQuery(`SELECT external_id, count\(\*\), count\(\*\) OVER \(\)`).WithArgs(v46DuplicateExternalIDsShown).
		WillReturnRows(sqlmock.NewRows([]string{"external_id", "count", "total"}).AddRow("crm-1", 2, 1))
	systemMock.ExpectQuery(`SELECT DISTINCT broadcast_id\s+FROM tasks`).WithArgs("ws1").
		WillReturnRows(sqlmock.NewRows([]string{"broadcast_id"}).AddRow("b-task"))
	expectV46DatabaseVersion(systemMock, "45")
	mock.ExpectQuery(regexp.QuoteMeta(v46BroadcastsInFlightSQL(v46ShapeOf45))).WithArgs(`{"b-task"}`, "{}").
		WillReturnRows(sqlmock.NewRows([]string{"id", "name", "status", "why"}).
			AddRow("b-draft", "Tested", "draft", "started").
			AddRow("b-queue", "Drain", "processed", "queue").
			AddRow("b-send", "Launch", "processing", "sending").
			AddRow("b-task", "Planned", "scheduled", "started"))
	mock.ExpectQuery(`SELECT id, name, tree FROM segments WHERE status <> 'deleted' ORDER BY id`).
		WillReturnRows(sqlmock.NewRows([]string{"id", "name", "tree"}).
			AddRow("ok", "Fine", []byte(`{"kind":"leaf","leaf":{"source":"contacts","contact":{"filters":[{"field_name":"country","field_type":"string","operator":"equals","string_values":["FR"]}]}}}`)).
			AddRow("broken", "Broken", []byte(`{"kind":"leaf"}`)))

	reasons, err := precheckContactIdentityV46(context.Background(), systemDB, &domain.Workspace{ID: "ws1"}, workspaceDB)
	require.NoError(t, err)
	require.Len(t, reasons, 6)

	assert.Equal(t, `workspace ws1: 1 external_id value(s) are held by several contacts, and from 46.0 an external_id identifies one contact; they are "crm-1" (2 contacts). `+
		`With the previous version of Notifuse, change or clear external_id on the contacts that must not keep it, then start the upgrade again. `+
		`This query, run on the workspace database, lists them all: `+v46DuplicateExternalIDsListSQL, reasons[0])
	assert.Equal(t, `workspace ws1: broadcast "Tested" (b-draft, status draft) has started sending. `+
		`With the previous version of Notifuse, delete it, then start the upgrade again.`, reasons[1], "a draft can neither finish nor be cancelled")
	assert.Equal(t, `workspace ws1: broadcast "Drain" (b-queue, status processed) still has emails in the queue. `+
		`With the previous version of Notifuse, let it finish or cancel it, then start the upgrade again.`, reasons[2])
	assert.Equal(t, `workspace ws1: broadcast "Launch" (b-send, status processing) is sending, paused or in an A/B test. `+
		`With the previous version of Notifuse, let it finish or cancel it, then start the upgrade again.`, reasons[3])
	assert.Equal(t, `workspace ws1: broadcast "Planned" (b-task, status scheduled) has started sending. `+
		`With the previous version of Notifuse, let it finish or cancel it, then start the upgrade again.`, reasons[4])
	assert.True(t, strings.HasPrefix(reasons[5], `workspace ws1: segment "Broken" (broken) cannot be recompiled: `), reasons[5])
	assert.True(t, strings.HasSuffix(reasons[5], `With the previous version of Notifuse, correct its conditions or delete it, then start the upgrade again.`), reasons[5])

	assert.NoError(t, mock.ExpectationsWereMet())
	assert.NoError(t, systemMock.ExpectationsWereMet())
}

func TestV46DuplicateExternalIDs(t *testing.T) {
	t.Run("a workspace from before external_id has none", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		reasons, err := v46DuplicateExternalIDs(context.Background(), db, v46ContactIdentityShape{contacts: true}, "ws1")
		require.NoError(t, err)
		assert.Empty(t, reasons)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("no duplicate gives no reason", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		mock.ExpectQuery(`FROM contacts\s+WHERE external_id <> ''`).
			WillReturnRows(sqlmock.NewRows([]string{"external_id", "count", "total"}))
		reasons, err := v46DuplicateExternalIDs(context.Background(), db, v46ShapeOf45, "ws1")
		require.NoError(t, err)
		assert.Empty(t, reasons)
	})

	t.Run("more duplicates than it quotes says so and gives the query that lists them", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		mock.ExpectQuery(`FROM contacts\s+WHERE external_id <> ''`).
			WillReturnRows(sqlmock.NewRows([]string{"external_id", "count", "total"}).
				AddRow("a", 2, 57).AddRow(`b "quoted"`, 3, 57))
		reasons, err := v46DuplicateExternalIDs(context.Background(), db, v46ShapeOf45, "ws1")
		require.NoError(t, err)
		require.Len(t, reasons, 1)
		assert.Contains(t, reasons[0], `57 external_id value(s) are held by several contacts`)
		assert.Contains(t, reasons[0], `the first 2 are "a" (2 contacts), "b \"quoted\"" (3 contacts).`)
		assert.Contains(t, reasons[0], v46DuplicateExternalIDsListSQL)
	})

	t.Run("a query that fails is an error, not a pass", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		mock.ExpectQuery(`FROM contacts\s+WHERE external_id <> ''`).WillReturnError(errors.New("connection reset"))
		_, err = v46DuplicateExternalIDs(context.Background(), db, v46ShapeOf45, "ws1")
		require.Error(t, err)
	})
}

// The check reads only what the workspace has: a database from an early version lacks the
// queue, started_at or the broadcast of a message.
func TestV46BroadcastsInFlightSQL_ReadsOnlyWhatExists(t *testing.T) {
	early := v46BroadcastsInFlightSQL(v46ContactIdentityShape{contacts: true, broadcasts: true})
	assert.NotContains(t, early, "email_queue")
	assert.NotContains(t, early, "started_at")
	assert.NotContains(t, early, "message_history")
	assert.Contains(t, early, `b.id = ANY($1::text[])`)
	// A scheduled broadcast 44.0 is about to mark processed is not one that started.
	assert.Contains(t, early, `AND NOT (b.status = 'scheduled' AND b.id = ANY($2::text[]))`)
	assert.Contains(t, early, `b.status IN (`+v46BroadcastSendingStatuses+`) THEN 'sending'`)

	full := v46BroadcastsInFlightSQL(v46ShapeOf45)
	assert.Contains(t, full, `q.status IN ('pending', 'processing', 'paused') OR (q.status = 'failed' AND q.attempts < q.max_attempts AND q.next_retry_at IS NOT NULL)`)
	assert.Contains(t, full, `b.started_at IS NOT NULL`)
	assert.Contains(t, full, `m.broadcast_id = b.id`)
	assert.Contains(t, full, `b.status NOT IN (`+v46BroadcastTerminalStatuses+`)`)

	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	reasons, err := v46BroadcastsInFlight(context.Background(), db, v46ContactIdentityShape{contacts: true}, "ws1", v46PreviousVersion, nil, nil)
	require.NoError(t, err)
	assert.Empty(t, reasons, "a workspace without broadcasts has none sending")
	assert.NoError(t, mock.ExpectationsWereMet())
}

func expectV46DatabaseVersion(mock sqlmock.Sqlmock, version string) {
	mock.ExpectQuery(`SELECT value FROM settings WHERE key = 'db_version'`).
		WillReturnRows(sqlmock.NewRows([]string{"value"}).AddRow(version))
}

// Only a database below 44.0 has sends that 44.0 is about to mark processed.
func TestV46BroadcastsFinishedBefore44(t *testing.T) {
	finishedSends := `SELECT broadcast_id FROM \(SELECT workspace_id, broadcast_id,.*COALESCE\(state->'send_broadcast'->>'phase', ''\) = ''\) finished WHERE workspace_id = \$1 ORDER BY broadcast_id`

	t.Run("below 44 they are read for the workspace", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		expectV46DatabaseVersion(mock, "43")
		mock.ExpectQuery(`(?s)` + finishedSends).WithArgs("ws1").
			WillReturnRows(sqlmock.NewRows([]string{"broadcast_id"}).AddRow("b1").AddRow("b2"))
		ids, err := v46BroadcastsFinishedBefore44(context.Background(), db, "ws1")
		require.NoError(t, err)
		assert.Equal(t, []string{"b1", "b2"}, ids)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	for name, version := range map[string]string{"at 44": "44", "at 45": "45", "a version that is no number": "abc", "an empty version": ""} {
		t.Run(name+" none is excused", func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			defer func() { _ = db.Close() }()
			expectV46DatabaseVersion(mock, version)
			ids, err := v46BroadcastsFinishedBefore44(context.Background(), db, "ws1")
			require.NoError(t, err)
			assert.Empty(t, ids)
			assert.NoError(t, mock.ExpectationsWereMet())
		})
	}

	t.Run("no recorded version: none is excused", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		mock.ExpectQuery(`SELECT value FROM settings WHERE key = 'db_version'`).WillReturnError(sql.ErrNoRows)
		ids, err := v46BroadcastsFinishedBefore44(context.Background(), db, "ws1")
		require.NoError(t, err)
		assert.Empty(t, ids)
	})

	t.Run("a version that cannot be read is an error", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		mock.ExpectQuery(`SELECT value FROM settings WHERE key = 'db_version'`).WillReturnError(errors.New("connection reset"))
		_, err = v46BroadcastsFinishedBefore44(context.Background(), db, "ws1")
		require.Error(t, err)
	})
}

func TestV46SegmentCompileProblem(t *testing.T) {
	qb := service.NewQueryBuilder()
	assert.Empty(t, v46SegmentCompileProblem(qb, []byte(
		`{"kind":"leaf","leaf":{"source":"contacts","contact":{"filters":[{"field_name":"country","field_type":"string","operator":"equals","string_values":["FR"]}]}}}`)))
	// A tree still in the names of before 36.0 compiles once renamed, as v36 leaves it.
	assert.Empty(t, v46SegmentCompileProblem(qb, []byte(
		`{"kind":"leaf","leaf":{"source":"contact_timeline","contact_timeline":{"kind":"click_email","count_operator":"at_least","count_value":1}}}`)))
	// A tree stored before 18.0 names its leaf's source "table", as v18 finds it (stored as
	// jsonb, with a space after each colon): it compiles once renamed, as v18 leaves it.
	assert.Empty(t, v46SegmentCompileProblem(qb, []byte(
		`{"kind": "leaf", "leaf": {"table": "contacts", "contact": {"filters": [{"field_name": "country", "field_type": "string", "operator": "equals", "string_values": ["FR"]}]}}}`)))
	// v18 deletes the segments on the contact columns it drops: nothing to report about them.
	assert.Empty(t, v46SegmentCompileProblem(qb, []byte(
		`{"kind": "leaf", "leaf": {"table": "contacts", "contact": {"filters": [{"field_name": "orders_count", "field_type": "number", "operator": "gt", "number_values": [1]}]}}}`)))
	// After 18.0 these names are columns no longer: the tree is reported.
	assert.NotEmpty(t, v46SegmentCompileProblem(qb, []byte(
		`{"kind": "leaf", "leaf": {"source": "contacts", "contact": {"filters": [{"field_name": "orders_count", "field_type": "number", "operator": "gt", "number_values": [1]}]}}}`)))
	assert.Contains(t, v46SegmentCompileProblem(qb, []byte(`{not json`)), "its conditions are not valid JSON")
	assert.NotEmpty(t, v46SegmentCompileProblem(qb, []byte(`{"kind":"leaf"}`)))
	assert.NotEmpty(t, v46SegmentCompileProblem(qb, []byte(
		`{"kind":"leaf","leaf":{"source":"contacts","contact":{"filters":[{"field_name":"no_such_column","field_type":"string","operator":"equals","string_values":["x"]}]}}}`)))
}

func TestApplyContactIdentityWorkspaceV46_LeavesAConvertedWorkspaceAlone(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	expectV46RunStart(mock, v46ConvertedShape)
	expectLegacyAutomationCheck(mock)

	require.NoError(t, applyContactIdentityWorkspaceV46(context.Background(), &domain.Workspace{ID: "ws1"}, db))
	assert.NoError(t, mock.ExpectationsWereMet())
}

// Under its locks the conversion checks the workspace again, and stops before its first write
// when a duplicate or a send appeared since the precheck.
func TestApplyContactIdentityWorkspaceV46_StopsWhenTheWorkspaceChangedSinceThePrecheck(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	expectV46RunStart(mock, v46ShapeOf45)
	mock.ExpectExec(`set_config\('notifuse.v46_contact_id_statement_timeout'`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(`set_config\('notifuse.v46_contact_id_lock_timeout'`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(`SET LOCAL statement_timeout = 0`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(`SET LOCAL lock_timeout = '5s'`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(regexp.QuoteMeta(`LOCK TABLE ` + strings.Join(v46ContactIdentityTables, ", ") + ` IN ACCESS EXCLUSIVE MODE`)).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(`FROM contacts\s+WHERE external_id <> ''`).
		WillReturnRows(sqlmock.NewRows([]string{"external_id", "count", "total"}))
	// No task check here: the workspace transaction cannot read the system database.
	mock.ExpectQuery(regexp.QuoteMeta(v46BroadcastsInFlightSQL(v46ShapeOf45))).WithArgs("{}", "{}").
		WillReturnRows(sqlmock.NewRows([]string{"id", "name", "status", "why"}).AddRow("b1", "Launch", "processing", "sending"))

	err = applyContactIdentityWorkspaceV46(context.Background(), &domain.Workspace{ID: "ws1"}, db)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "contact identity (v46): the workspace changed since it was checked, nothing was changed in it: workspace ws1: broadcast \"Launch\"")
	// Workspaces converted before this one stay converted: the previous version must not
	// start on these databases until the backup is restored.
	assert.Contains(t, err.Error(), v46StoppedMidwayAdvice)
	assert.NoError(t, mock.ExpectationsWereMet(), "nothing runs after the refusal")
}

func TestApplyContactIdentityWorkspaceV46_NamesTheStepThatFailed(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	expectV46RunStart(mock, v46ShapeOf45)
	for i := 0; i < 4; i++ {
		mock.ExpectExec(`.*`).WillReturnResult(sqlmock.NewResult(0, 0))
	}
	mock.ExpectExec(`LOCK TABLE`).WillReturnError(errors.New("canceling statement due to lock timeout"))

	err = applyContactIdentityWorkspaceV46(context.Background(), &domain.Workspace{ID: "ws1"}, db)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "contact identity (v46): lock the tables: canceling statement due to lock timeout")
	assert.NoError(t, mock.ExpectationsWereMet())
}

func expectLegacyAutomationCheck(mock sqlmock.Sqlmock) {
	mock.ExpectQuery("SELECT a.id, a.root_node_id, a.trigger_config").WillReturnRows(sqlmock.NewRows([]string{"id", "root", "config", "def", "owners"}))
	mock.ExpectExec(regexp.QuoteMeta(v46DropGeneratedTriggersSQL)).WillReturnResult(sqlmock.NewResult(0, 0))
}
