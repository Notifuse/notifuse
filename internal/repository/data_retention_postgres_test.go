package repository

import (
	"context"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
)

func setupDataRetentionTest(t *testing.T) (domain.DataRetentionRepository, sqlmock.Sqlmock) {
	t.Helper()
	ctrl := gomock.NewController(t)
	workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, mock.ExpectationsWereMet())
		_ = db.Close()
	})
	workspaceRepo.EXPECT().GetConnection(gomock.Any(), "ws").Return(db, nil).AnyTimes()
	return NewDataRetentionRepository(workspaceRepo), mock
}

const purgeGUC = `SELECT set_config\('notifuse.retention_purge', 'on', true\)`

func TestDataRetentionRepository_PurgeCategory(t *testing.T) {
	before := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	t.Run("the purge GUC is set in the purge's own transaction", func(t *testing.T) {
		repo, mock := setupDataRetentionTest(t)
		mock.ExpectBegin()
		mock.ExpectExec(purgeGUC).WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectExec(`(?s)WITH doomed AS \(\s*SELECT id FROM inbound_webhook_events WHERE timestamp < \$1 ORDER BY timestamp LIMIT \$2`).
			WithArgs(before, 5000).WillReturnResult(sqlmock.NewResult(0, 42))
		mock.ExpectCommit()
		n, err := repo.PurgeCategory(context.Background(), "ws", domain.RetentionInboundWebhookEvents, before, 5000, nil)
		require.NoError(t, err)
		assert.EqualValues(t, 42, n)
	})

	t.Run("custom events fold the designated ones into the engagement date before deleting", func(t *testing.T) {
		repo, mock := setupDataRetentionTest(t)
		mock.ExpectBegin()
		mock.ExpectExec(purgeGUC).WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectExec(`(?s)WITH doomed AS .*FROM custom_events.*folded AS \(\s*INSERT INTO contact_engagement.*event_name = ANY\(\$3::text\[\]\) AND d.deleted_at IS NULL`+
			`.*GREATEST\(contact_engagement.last_engaged_at, EXCLUDED.last_engaged_at\).*DELETE FROM custom_events ce USING doomed d`).
			WithArgs(before, 100, `{"purchase"}`).WillReturnResult(sqlmock.NewResult(0, 3))
		mock.ExpectCommit()
		_, err := repo.PurgeCategory(context.Background(), "ws", domain.RetentionCustomEvents, before, 100, []string{"purchase"})
		require.NoError(t, err)
	})

	t.Run("finished journeys only; never the trigger log", func(t *testing.T) {
		statement := purgeStatements[domain.RetentionAutomationHistory]
		assert.Contains(t, statement, "status IN ('completed', 'exited', 'failed')")
		assert.NotContains(t, statement, "automation_trigger_log")
	})

	t.Run("a failed statement rolls back", func(t *testing.T) {
		repo, mock := setupDataRetentionTest(t)
		mock.ExpectBegin()
		mock.ExpectExec(purgeGUC).WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectExec(`DELETE FROM webhook_deliveries`).WillReturnError(assert.AnError)
		mock.ExpectRollback()
		_, err := repo.PurgeCategory(context.Background(), "ws", domain.RetentionWebhookDeliveries, before, 10, nil)
		assert.Error(t, err)
	})

	t.Run("message history is redacted from its cursor, which moves", func(t *testing.T) {
		repo, mock := setupDataRetentionTest(t)
		cursorAt := time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC)
		lastAt := time.Date(2025, 7, 1, 0, 0, 0, 0, time.UTC)
		mock.ExpectBegin()
		mock.ExpectExec(purgeGUC).WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectQuery(`SELECT message_history_cursor_at, message_history_cursor_id FROM data_retention_state WHERE id = 1 FOR UPDATE`).
			WillReturnRows(sqlmock.NewRows([]string{"at", "id"}).AddRow(cursorAt, "m-1"))
		mock.ExpectQuery(`(?s)WITH batch AS .*created_at < \$1 AND \(created_at, id\) > \(\$2::timestamptz, \$3::varchar\)`+
			`.*AND contact_email <> 'DELETED_EMAIL'.*SET contact_email = 'DELETED_EMAIL', contact_id = NULL, clicked_links = NULL, message_data = '\{\}'::jsonb,\s+channel_options = NULL, status_info = NULL, attachments = NULL`+
			`.*DELETE FROM message_attachments`).
			WithArgs(before, cursorAt, "m-1", 500).
			WillReturnRows(sqlmock.NewRows([]string{"n", "at", "id"}).AddRow(500, lastAt, "m-9"))
		mock.ExpectExec(`(?s)INSERT INTO data_retention_state .*message_history_cursor_at`).WithArgs(lastAt, "m-9").WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectCommit()
		n, _, more, err := repo.EmptyOldMessages(context.Background(), "ws", before, domain.OldMessagesPosition{}, 500)
		require.NoError(t, err)
		assert.EqualValues(t, 500, n)
		assert.True(t, more, "a whole batch was emptied")
	})
}

const (
	expiredContactA = "0190a0b0-0000-7000-8000-00000000000a"
	expiredContactB = "0190a0b0-0000-7000-8000-00000000000b"
)

func TestDataRetentionRepository_DeleteExpiredContacts(t *testing.T) {
	t.Run("one transaction: recheck, hash and delete list rows, queued mail, memberships, contacts, then queue", func(t *testing.T) {
		repo, mock := setupDataRetentionTest(t)
		q := domain.ExpiredContactsQuery{EngagedBefore: time.Now(), AfterContactID: expiredContactA, ExemptListIDs: []string{"vip"}}
		ids, addresses := `{"`+expiredContactA+`"}`, `{"a@x"}`
		mock.ExpectBegin()
		mock.ExpectExec(purgeGUC).WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectQuery(`SELECT COUNT\(\*\) FROM \(SELECT id FROM lists WHERE id = ANY\(\$1::text\[\]\) AND deleted_at IS NULL FOR SHARE\) l`).
			WithArgs(`{"vip"}`).WillReturnRows(sqlmock.NewRows([]string{"n"}).AddRow(1))
		// The contacts are locked by id, and the address each one holds is read under that lock.
		mock.ExpectQuery(`(?s)SELECT c.id::text, c.email FROM contacts c.*c.id = ANY\(\$6::uuid\[\]\).*db_created_at <= NOW\(\) - INTERVAL '7 days'.*ORDER BY c.id\s+FOR UPDATE OF c`).
			WithArgs("", q.EngagedBefore, "{}", `{"vip"}`, "{}", `{"`+expiredContactA+`","`+expiredContactB+`"}`).
			WillReturnRows(sqlmock.NewRows([]string{"id", "email"}).AddRow(expiredContactA, "a@x"))
		mock.ExpectExec(`(?s)WITH gone AS \(\s*DELETE FROM contact_lists cl\s+USING unnest\(\$1::uuid\[\], \$2::text\[\]\) AS doomed\(id, email\)\s+WHERE cl.contact_id = doomed.id`+
			`.*contact_opt_out_hash\(gone.email\)`).
			WithArgs(ids, addresses, "retention").WillReturnResult(sqlmock.NewResult(0, 2))
		mock.ExpectExec(`(?s)DELETE FROM email_queue q\s+USING unnest\(\$1::uuid\[\], \$2::text\[\]\) AS doomed\(id, email\)`+
			`\s+WHERE q.contact_id = doomed.id OR \(q.contact_id IS NULL AND q.contact_email = doomed.email\)`).
			WithArgs(ids, addresses).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec(`DELETE FROM contact_segments WHERE contact_id = ANY\(\$1::uuid\[\]\)`).WithArgs(ids).WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectExec(`DELETE FROM contacts WHERE id = ANY\(\$1::uuid\[\]\)`).WithArgs(ids).WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectExec(`DELETE FROM contact_companies WHERE contact_id = ANY\(\$1::uuid\[\]\)`).WithArgs(ids).WillReturnResult(sqlmock.NewResult(0, 1))
		// Last: each request carries the time its contact was deleted.
		mock.ExpectExec(`(?s)INSERT INTO data_retention_erasure_queue \(email, contact_id, run_id, enqueued_at\)\s+SELECT doomed.email, doomed.id, \$3, clock_timestamp\(\)`+
			`\s+FROM unnest\(\$1::uuid\[\], \$2::text\[\]\) AS doomed\(id, email\)`+
			`\s+ON CONFLICT \(contact_id\) WHERE contact_id IS NOT NULL\s+DO UPDATE SET email = EXCLUDED.email, run_id = EXCLUDED.run_id, enqueued_at = EXCLUDED.enqueued_at`).
			WithArgs(ids, addresses, "run-1").WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectCommit()

		deleted, optOuts, err := repo.DeleteExpiredContacts(context.Background(), "ws", "run-1", q, []string{expiredContactA, expiredContactB})
		require.NoError(t, err)
		assert.Equal(t, []string{expiredContactA}, deleted)
		assert.EqualValues(t, 2, optOuts)
	})

	t.Run("an exempt segment gone or rebuilding since the run started stops the batch", func(t *testing.T) {
		repo, mock := setupDataRetentionTest(t)
		mock.ExpectBegin()
		mock.ExpectExec(purgeGUC).WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectQuery(`SELECT COUNT\(\*\) FROM \(SELECT id FROM segments WHERE id = ANY\(\$1::text\[\]\) AND status = 'active' FOR SHARE\) s`).
			WillReturnRows(sqlmock.NewRows([]string{"n"}).AddRow(0))
		mock.ExpectRollback()
		_, _, err := repo.DeleteExpiredContacts(context.Background(), "ws", "run-1",
			domain.ExpiredContactsQuery{ExemptSegmentIDs: []string{"customers"}}, []string{expiredContactA})
		assert.ErrorIs(t, err, domain.ErrRetentionExemptionUnavailable)
	})

	t.Run("nobody still expired: nothing written", func(t *testing.T) {
		repo, mock := setupDataRetentionTest(t)
		mock.ExpectBegin()
		mock.ExpectExec(purgeGUC).WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectQuery(`SELECT c.id::text, c.email FROM contacts c`).WillReturnRows(sqlmock.NewRows([]string{"id", "email"}))
		mock.ExpectCommit()
		deleted, _, err := repo.DeleteExpiredContacts(context.Background(), "ws", "run-1", domain.ExpiredContactsQuery{}, []string{expiredContactA})
		require.NoError(t, err)
		assert.Empty(t, deleted)
	})

	t.Run("no contact given: the database is not asked", func(t *testing.T) {
		repo, _ := setupDataRetentionTest(t)
		deleted, optOuts, err := repo.DeleteExpiredContacts(context.Background(), "ws", "run-1", domain.ExpiredContactsQuery{}, nil)
		require.NoError(t, err)
		assert.Empty(t, deleted)
		assert.Zero(t, optOuts)
	})
}

func TestDataRetentionRepository_ListExpiredContacts(t *testing.T) {
	t.Run("lists the ids of the expired contacts in id order, after the cursor", func(t *testing.T) {
		repo, mock := setupDataRetentionTest(t)
		at := time.Now()
		mock.ExpectQuery(`(?s)SELECT c.id::text FROM contacts c\s+LEFT JOIN contact_engagement e ON e.contact_id = c.id`+
			`\s+WHERE \(\$1::text = '' OR c.id > NULLIF\(\$1::text, ''\)::uuid\) AND`+
			`.*COALESCE\(e.last_engaged_at, '-infinity'::timestamptz\),\s+LEAST\(c.created_at, c.db_created_at\)`+
			`.*ce.contact_id = c.id AND ce.event_name = ANY\(\$3::text\[\]\) AND ce.deleted_at IS NULL`+
			`.*NOT EXISTS \(\s+SELECT 1 FROM contact_lists cl\s+WHERE cl.contact_id = c.id`+
			`.*NOT EXISTS \(\s+SELECT 1 FROM contact_segments cs WHERE cs.contact_id = c.id.*ORDER BY c.id LIMIT \$6`).
			WithArgs(expiredContactA, at, `{"purchase"}`, `{"vip"}`, `{"customers"}`, 200).
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(expiredContactB))
		ids, err := repo.ListExpiredContacts(context.Background(), "ws", domain.ExpiredContactsQuery{
			EngagedBefore: at, AfterContactID: expiredContactA, EngagementEventNames: []string{"purchase"},
			ExemptListIDs: []string{"vip"}, ExemptSegmentIDs: []string{"customers"}, Limit: 200,
		})
		require.NoError(t, err)
		assert.Equal(t, []string{expiredContactB}, ids)
	})

	t.Run("a cursor that is not a contact id is refused before the database is asked", func(t *testing.T) {
		repo, _ := setupDataRetentionTest(t)
		_, err := repo.ListExpiredContacts(context.Background(), "ws", domain.ExpiredContactsQuery{AfterContactID: "m@x"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "is not a contact id")
	})
}

func TestDataRetentionRepository_CountExpiredContacts(t *testing.T) {
	repo, mock := setupDataRetentionTest(t)
	at := time.Now()
	// The count covers every expired contact, wherever a listing stands, and their opt-outs
	// are found by contact id.
	mock.ExpectQuery(`(?s)WITH expired AS \(\s+SELECT c.id FROM contacts c.*JOIN expired x ON x.id = cl.contact_id\s+WHERE cl.status IN \('unsubscribed', 'bounced', 'complained'\)`).
		WithArgs("", at, "{}", "{}", "{}").
		WillReturnRows(sqlmock.NewRows([]string{"contacts", "opt_outs"}).AddRow(7, 3))
	contacts, optOuts, err := repo.CountExpiredContacts(context.Background(), "ws", domain.ExpiredContactsQuery{EngagedBefore: at, AfterContactID: expiredContactA})
	require.NoError(t, err)
	assert.EqualValues(t, 7, contacts)
	assert.EqualValues(t, 3, optOuts)
}

func TestDataRetentionRepository_ErasureQueue(t *testing.T) {
	// The parentheses matter: without them a request that names no contact would escape the
	// bound and the cursor, and come back on every page.
	const queueSQL = `(?s)SELECT q.id::text, q.email, COALESCE\(q.contact_id::text, ''\), q.enqueued_at\s+FROM data_retention_erasure_queue q` +
		`\s+WHERE \(q.contact_id IS NULL OR NOT EXISTS \(SELECT 1 FROM contacts c WHERE c.id = q.contact_id\)\)` +
		`\s+AND q.enqueued_at <= \$1` +
		`\s+AND \(\$2::timestamptz IS NULL OR \(q.enqueued_at, q.id\) > \(\$2::timestamptz, \$3::uuid\)\)` +
		`\s+ORDER BY q.enqueued_at, q.id LIMIT \$4`
	until := time.Date(2026, 12, 23, 3, 0, 0, 0, time.UTC)
	at := until.Add(-time.Hour)

	t.Run("the first page: the requests to finish, oldest first; one whose contact still exists is left out before the limit", func(t *testing.T) {
		repo, mock := setupDataRetentionTest(t)
		mock.ExpectQuery(queueSQL).
			WithArgs(until, nil, nil, 200).
			WillReturnRows(sqlmock.NewRows([]string{"id", "email", "contact_id", "enqueued_at"}).
				AddRow("r-1", "a@x", expiredContactA, at).
				AddRow("r-2", "b@x", "", at))
		requests, err := repo.ErasureQueue(context.Background(), "ws", until, nil, 200)
		require.NoError(t, err)
		assert.Equal(t, []domain.ErasureRequest{
			{ID: "r-1", Email: "a@x", ContactID: expiredContactA, EnqueuedAt: at},
			{ID: "r-2", Email: "b@x", EnqueuedAt: at},
		}, requests)
	})

	t.Run("the next page starts after the request given", func(t *testing.T) {
		repo, mock := setupDataRetentionTest(t)
		mock.ExpectQuery(queueSQL).WithArgs(until, at, "r-2", 200).
			WillReturnRows(sqlmock.NewRows([]string{"id", "email", "contact_id", "enqueued_at"}))
		requests, err := repo.ErasureQueue(context.Background(), "ws", until, &domain.ErasureRequest{ID: "r-2", EnqueuedAt: at}, 200)
		require.NoError(t, err)
		assert.Empty(t, requests)
	})

	t.Run("an error is returned", func(t *testing.T) {
		repo, mock := setupDataRetentionTest(t)
		mock.ExpectQuery(`FROM data_retention_erasure_queue`).WillReturnError(assert.AnError)
		_, err := repo.ErasureQueue(context.Background(), "ws", until, nil, 200)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to read the erasure queue")
	})
}

func TestDataRetentionRepository_ErasureQueueBound(t *testing.T) {
	t.Run("the time of the database", func(t *testing.T) {
		repo, mock := setupDataRetentionTest(t)
		now := time.Date(2026, 12, 23, 3, 0, 0, 0, time.UTC)
		mock.ExpectQuery(`SELECT clock_timestamp\(\)`).WillReturnRows(sqlmock.NewRows([]string{"now"}).AddRow(now))
		got, err := repo.ErasureQueueBound(context.Background(), "ws")
		require.NoError(t, err)
		assert.Equal(t, now, got)
	})

	t.Run("an error is returned", func(t *testing.T) {
		repo, mock := setupDataRetentionTest(t)
		mock.ExpectQuery(`SELECT clock_timestamp\(\)`).WillReturnError(assert.AnError)
		_, err := repo.ErasureQueueBound(context.Background(), "ws")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to read the time of the database")
	})
}

func TestDataRetentionRepository_Requeue(t *testing.T) {
	t.Run("sends the request, by its id, to the back of the queue", func(t *testing.T) {
		repo, mock := setupDataRetentionTest(t)
		mock.ExpectExec(`UPDATE data_retention_erasure_queue SET enqueued_at = NOW\(\) WHERE id = \$1::uuid`).
			WithArgs("r-1").WillReturnResult(sqlmock.NewResult(0, 1))
		require.NoError(t, repo.Requeue(context.Background(), "ws", "r-1"))
	})

	t.Run("an error is returned", func(t *testing.T) {
		repo, mock := setupDataRetentionTest(t)
		mock.ExpectExec(`UPDATE data_retention_erasure_queue`).WillReturnError(assert.AnError)
		err := repo.Requeue(context.Background(), "ws", "r-1")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to requeue")
	})
}

func TestDataRetentionRepository_DropWebAnalyticsMonth(t *testing.T) {
	now := time.Date(2026, 11, 23, 0, 0, 0, 0, time.UTC)

	t.Run("refuses the current and the next month", func(t *testing.T) {
		repo, _ := setupDataRetentionTest(t)
		for _, month := range []time.Time{time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)} {
			err := repo.DropWebAnalyticsMonth(context.Background(), "ws", month, now)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "not a past month", "refused before touching the database")
		}
	})

	t.Run("drops exactly that month's three partitions, with a short lock timeout", func(t *testing.T) {
		repo, mock := setupDataRetentionTest(t)
		mock.ExpectBegin()
		mock.ExpectExec(`SET LOCAL lock_timeout = '5s'`).WillReturnResult(sqlmock.NewResult(0, 0))
		for _, table := range []string{"web_goals", "web_pages", "web_sessions"} {
			mock.ExpectExec(`DROP TABLE IF EXISTS "` + table + `_y2026m07"`).WillReturnResult(sqlmock.NewResult(0, 0))
		}
		mock.ExpectCommit()
		require.NoError(t, repo.DropWebAnalyticsMonth(context.Background(), "ws", time.Date(2026, 7, 15, 0, 0, 0, 0, time.UTC), now))
	})
}

func TestDataRetentionRepository_MissingExemptions(t *testing.T) {
	repo, mock := setupDataRetentionTest(t)
	mock.ExpectQuery(`SELECT id FROM lists WHERE id = ANY\(\$1::text\[\]\) AND deleted_at IS NULL`).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("vip"))
	mock.ExpectQuery(`SELECT id FROM segments WHERE id = ANY\(\$1::text\[\]\) AND status = 'active'`).
		WillReturnRows(sqlmock.NewRows([]string{"id"}))
	missing, err := repo.MissingExemptions(context.Background(), "ws", []string{"vip", "gone"}, []string{"rebuilding"})
	require.NoError(t, err)
	assert.Equal(t, []string{"list:gone", "segment:rebuilding"}, missing)
}

func TestWorkspaceRepository_SetDataRetentionSettings(t *testing.T) {
	newRepo := func(t *testing.T) (*workspaceRepository, sqlmock.Sqlmock) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() {
			require.NoError(t, mock.ExpectationsWereMet())
			_ = db.Close()
		})
		return &workspaceRepository{systemDB: db}, mock
	}
	write := `(?s)UPDATE workspaces\s+SET settings = jsonb_set\(COALESCE\(settings, '\{\}'::jsonb\), '\{data_retention\}', \$2::jsonb\), updated_at = \$3\s+` +
		`WHERE id = \$1 AND COALESCE\(\(settings->'data_retention'->>'revision'\)::int, 0\) = \$4`

	t.Run("writes the next revision when the stored one is still the one read", func(t *testing.T) {
		repo, mock := newRepo(t)
		mock.ExpectExec(write).WithArgs("ws", sqlmock.AnyArg(), sqlmock.AnyArg(), 3).WillReturnResult(sqlmock.NewResult(0, 1))
		settings := &domain.DataRetentionSettings{Policy: &domain.DataRetentionPolicy{}}
		ok, err := repo.SetDataRetentionSettings(context.Background(), "ws", 3, settings)
		require.NoError(t, err)
		assert.True(t, ok)
		assert.Equal(t, 4, settings.Revision)
	})

	t.Run("another write came first", func(t *testing.T) {
		repo, mock := newRepo(t)
		mock.ExpectExec(write).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(`SELECT EXISTS`).WillReturnRows(sqlmock.NewRows([]string{"e"}).AddRow(true))
		ok, err := repo.SetDataRetentionSettings(context.Background(), "ws", 3, &domain.DataRetentionSettings{})
		require.NoError(t, err)
		assert.False(t, ok)
	})

	t.Run("no such workspace", func(t *testing.T) {
		repo, mock := newRepo(t)
		mock.ExpectExec(write).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(`SELECT EXISTS`).WillReturnRows(sqlmock.NewRows([]string{"e"}).AddRow(false))
		_, err := repo.SetDataRetentionSettings(context.Background(), "ws", 0, &domain.DataRetentionSettings{})
		var notFound *domain.ErrWorkspaceNotFound
		assert.ErrorAs(t, err, &notFound)
	})
}

func TestDataRetentionRepository_CustomEventNames(t *testing.T) {
	repo, mock := setupDataRetentionTest(t)
	mock.ExpectQuery(`(?s)WITH RECURSIVE names AS .*WHERE c.event_name > n.event_name ORDER BY c.event_name LIMIT 1.*LIMIT \$1`).
		WithArgs(200).WillReturnRows(sqlmock.NewRows([]string{"event_name"}).AddRow("login").AddRow("purchase"))
	names, err := repo.CustomEventNames(context.Background(), "ws", 200)
	require.NoError(t, err)
	assert.Equal(t, []string{"login", "purchase"}, names)
}

func TestDataRetentionRepository_WriteContactPolicyMirror(t *testing.T) {
	repo, mock := setupDataRetentionTest(t)
	at := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	mock.ExpectBegin()
	mock.ExpectExec(`(?s)INSERT INTO data_retention_state \(id, contacts_days, exempt_list_ids,.*pending_engagement_event_names\).*ON CONFLICT \(id\) DO UPDATE`).
		WithArgs(1095, `{"vip"}`, "{}", `{"purchase"}`, 365, &at, "{}", "{}", `{"purchase"}`).WillReturnResult(sqlmock.NewResult(0, 1))
	// The segments that use the condition are rebuilt: their members change with the policy.
	mock.ExpectExec(`UPDATE segments SET recompute_after = NOW\(\)\s+WHERE status <> 'deleted' AND jsonb_path_exists\(tree, '\$\.\*\* \? \(@\.source == "retention"\)'\)`).
		WillReturnResult(sqlmock.NewResult(0, 2))
	mock.ExpectCommit()
	require.NoError(t, repo.WriteContactPolicyMirror(context.Background(), "ws", domain.ContactPolicyMirror{
		Days: 1095, ExemptListIDs: []string{"vip"}, EngagementEventNames: []string{"purchase"},
		PendingDays: 365, PendingAt: &at, PendingEngagementEventNames: []string{"purchase"},
	}))
}

// With the sending engine, the emails that wait are ended from the erasure requests, and what stops an
// address is dated before its contact goes.
func TestDataRetentionRepository_WithSendingEngine(t *testing.T) {
	before := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	setup := func(t *testing.T) (domain.DataRetentionRepository, sqlmock.Sqlmock) {
		workspaceRepo := mocks.NewMockWorkspaceRepository(gomock.NewController(t))
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() {
			require.NoError(t, mock.ExpectationsWereMet())
			_ = db.Close()
		})
		workspaceRepo.EXPECT().GetConnection(gomock.Any(), "ws").Return(db, nil).AnyTimes()
		return NewDataRetentionRepository(workspaceRepo, WithSendingEngine(NewSendingRepository(workspaceRepo))), mock
	}

	t.Run("a deleted contact", func(t *testing.T) {
		statements := []string{dateLeftAddressesSQL, onlyUnsubscribes.Replace(deleteExpiredListRowsSQL), `DELETE FROM contact_segments`, `DELETE FROM contacts`,
			`DELETE FROM contact_companies`, `INSERT INTO data_retention_erasure_queue`}
		for failing := range len(statements) + 1 {
			repo, mock := setup(t)
			mock.ExpectBegin()
			mock.ExpectExec(purgeGUC).WillReturnResult(sqlmock.NewResult(0, 1))
			mock.ExpectQuery(`SELECT active_version, migration_status FROM engine_state`).WillReturnRows(sqlmock.NewRows([]string{"v", "s"}).AddRow(sendingEngineVersion, "ready"))
			mock.ExpectExec(`SELECT 1 FROM contacts WHERE id = ANY\(\$1::uuid\[\]\) ORDER BY id FOR UPDATE`).WillReturnResult(sqlmock.NewResult(0, 1))
			mock.ExpectQuery(`SELECT c.id::text, c.email FROM contacts c`).WillReturnRows(sqlmock.NewRows([]string{"id", "email"}).AddRow(expiredContactA, "a@x"))
			mock.ExpectQuery(`WHERE mh.contact_id IS NULL AND mh.contact_email = ANY`).WillReturnRows(sqlmock.NewRows([]string{"id"}))
			for _, statement := range statements[:failing] {
				mock.ExpectExec(regexp.QuoteMeta(statement)).WillReturnResult(sqlmock.NewResult(0, 1))
			}
			if failing < len(statements) {
				mock.ExpectExec(regexp.QuoteMeta(statements[failing])).WillReturnError(assert.AnError)
				mock.ExpectRollback()
			} else {
				mock.ExpectCommit()
			}
			_, _, err := repo.DeleteExpiredContacts(context.Background(), "ws", "run-1", domain.ExpiredContactsQuery{}, []string{expiredContactA})
			assert.Equal(t, failing < len(statements), err != nil)
		}
	})
	t.Run("a journey stays while its email can leave", func(t *testing.T) {
		assert.Contains(t, purgeFinishedJourneysSQL, "status IN ('completed', 'exited', 'failed')")
		repo, mock := setup(t)
		mock.ExpectBegin()
		mock.ExpectExec(purgeGUC).WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectQuery(`SELECT active_version, migration_status FROM engine_state`).WillReturnRows(sqlmock.NewRows([]string{"v", "s"}).AddRow(sendingEngineVersion, "ready"))
		mock.ExpectExec(regexp.QuoteMeta(purgeFinishedJourneysSQL)).WithArgs(before, 10).WillReturnResult(sqlmock.NewResult(0, 4))
		mock.ExpectCommit()
		purged, err := repo.PurgeCategory(context.Background(), "ws", domain.RetentionAutomationHistory, before, 10, nil)
		require.NoError(t, err)
		assert.EqualValues(t, 4, purged)
		mock.ExpectQuery(regexp.QuoteMeta(countFinishedJourneysSQL)).WithArgs(before).WillReturnRows(sqlmock.NewRows([]string{"n"}).AddRow(6))
		counted, err := repo.CountCategory(context.Background(), "ws", domain.RetentionAutomationHistory, before)
		require.NoError(t, err)
		assert.EqualValues(t, 6, counted)
	})
	t.Run("the other categories do not change", func(t *testing.T) {
		repo, mock := setup(t)
		mock.ExpectBegin()
		mock.ExpectExec(purgeGUC).WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectQuery(`SELECT active_version, migration_status FROM engine_state`).WillReturnRows(sqlmock.NewRows([]string{"v", "s"}).AddRow(sendingEngineVersion, "ready"))
		mock.ExpectExec(regexp.QuoteMeta(purgeStatements[domain.RetentionWebhookDeliveries])).WithArgs(before, 10).WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectCommit()
		_, err := repo.PurgeCategory(context.Background(), "ws", domain.RetentionWebhookDeliveries, before, 10, nil)
		require.NoError(t, err)
	})
	t.Run("an upgrade refuses both", func(t *testing.T) {
		repo, mock := setup(t)
		for range 2 {
			mock.ExpectBegin()
			mock.ExpectExec(purgeGUC).WillReturnResult(sqlmock.NewResult(0, 1))
			mock.ExpectQuery(`FROM engine_state`).WillReturnRows(sqlmock.NewRows([]string{"v", "s"}).AddRow(sendingEngineVersion, "draining"))
			mock.ExpectRollback()
		}
		_, _, err := repo.DeleteExpiredContacts(context.Background(), "ws", "run-1", domain.ExpiredContactsQuery{}, []string{expiredContactA})
		assert.ErrorIs(t, err, domain.ErrSendingDraining)
		_, err = repo.PurgeCategory(context.Background(), "ws", domain.RetentionAutomationHistory, before, 10, nil)
		assert.ErrorIs(t, err, domain.ErrSendingDraining)
	})
	t.Run("the contacts cannot be locked, or their messages read", func(t *testing.T) {
		for _, locks := range []bool{false, true} {
			repo, mock := setup(t)
			mock.ExpectBegin()
			mock.ExpectExec(purgeGUC).WillReturnResult(sqlmock.NewResult(0, 1))
			mock.ExpectQuery(`FROM engine_state`).WillReturnRows(sqlmock.NewRows([]string{"v", "s"}).AddRow(sendingEngineVersion, "ready"))
			lock := mock.ExpectExec(`SELECT 1 FROM contacts WHERE id`)
			if locks {
				lock.WillReturnResult(sqlmock.NewResult(0, 1))
				mock.ExpectQuery(`SELECT c.id::text, c.email FROM contacts c`).WillReturnRows(sqlmock.NewRows([]string{"id", "email"}).AddRow(expiredContactA, "a@x"))
				mock.ExpectQuery(`WHERE mh.contact_id IS NULL`).WillReturnError(assert.AnError)
			} else {
				lock.WillReturnError(assert.AnError)
			}
			mock.ExpectRollback()
			_, _, err := repo.DeleteExpiredContacts(context.Background(), "ws", "run-1", domain.ExpiredContactsQuery{}, []string{expiredContactA})
			assert.ErrorIs(t, err, assert.AnError)
		}
	})
}
