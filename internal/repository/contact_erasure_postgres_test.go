package repository

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setupContactErasureTest(t *testing.T) (*mocks.MockWorkspaceRepository, domain.ContactErasureRepository, sqlmock.Sqlmock) {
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
	return workspaceRepo, NewContactErasureRepository(workspaceRepo), mock
}

const (
	erasedContactID = "0190a0b0-0000-7000-8000-000000000001"
	erasureRequest  = "0190a0b0-0000-7000-8000-0000000000aa"
)

func TestContactErasureRepository_OpenRequest(t *testing.T) {
	t.Run("writes the request of a contact, and takes back the one it already has", func(t *testing.T) {
		_, repo, mock := setupContactErasureTest(t)
		mock.ExpectQuery(`(?s)INSERT INTO data_retention_erasure_queue \(email, contact_id\)\s+VALUES \(\$1, \$2::uuid\)`+
			`\s+ON CONFLICT \(contact_id\) WHERE contact_id IS NOT NULL DO UPDATE SET email = data_retention_erasure_queue.email\s+RETURNING id::text, email`).
			WithArgs("read-earlier@example.com", erasedContactID).
			WillReturnRows(sqlmock.NewRows([]string{"id", "email"}).AddRow(erasureRequest, "a@example.com"))

		request, err := repo.OpenRequest(context.Background(), "ws", erasedContactID, "read-earlier@example.com")
		require.NoError(t, err)
		assert.Equal(t, &domain.ErasureRequest{ID: erasureRequest, Email: "a@example.com", ContactID: erasedContactID}, request)
	})

	t.Run("an error is returned", func(t *testing.T) {
		_, repo, mock := setupContactErasureTest(t)
		mock.ExpectQuery(`INSERT INTO data_retention_erasure_queue`).WillReturnError(errors.New("boom"))

		_, err := repo.OpenRequest(context.Background(), "ws", erasedContactID, "a@example.com")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to write the erasure request")
	})
}

func TestContactErasureRepository_OpenRequestForAddress(t *testing.T) {
	t.Run("writes a request that names no contact", func(t *testing.T) {
		_, repo, mock := setupContactErasureTest(t)
		mock.ExpectQuery(`INSERT INTO data_retention_erasure_queue \(email\) VALUES \(\$1\) RETURNING id::text`).
			WithArgs("a@example.com").
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(erasureRequest))

		request, err := repo.OpenRequestForAddress(context.Background(), "ws", "a@example.com")
		require.NoError(t, err)
		assert.Equal(t, &domain.ErasureRequest{ID: erasureRequest, Email: "a@example.com"}, request)
	})

	t.Run("an error is returned", func(t *testing.T) {
		_, repo, mock := setupContactErasureTest(t)
		mock.ExpectQuery(`INSERT INTO data_retention_erasure_queue`).WillReturnError(errors.New("boom"))

		_, err := repo.OpenRequestForAddress(context.Background(), "ws", "a@example.com")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to write the erasure request")
	})
}

func TestContactErasureRepository_ResumableRequests(t *testing.T) {
	columns := []string{"id", "email", "contact_id"}

	t.Run("by id: the request of that contact, only once the contact is gone", func(t *testing.T) {
		_, repo, mock := setupContactErasureTest(t)
		mock.ExpectQuery(`(?s)FROM data_retention_erasure_queue q\s+WHERE q.contact_id = \$1::uuid` +
			`\s+AND NOT EXISTS \(SELECT 1 FROM contacts c WHERE c.id = q.contact_id\)\s+ORDER BY q.enqueued_at, q.id`).
			WithArgs(erasedContactID).
			WillReturnRows(sqlmock.NewRows(columns).AddRow(erasureRequest, "a@example.com", erasedContactID))

		requests, err := repo.ResumableRequests(context.Background(), "ws", domain.ContactDesignation{ContactID: erasedContactID, Email: "other@example.com"})
		require.NoError(t, err)
		assert.Equal(t, []domain.ErasureRequest{{ID: erasureRequest, Email: "a@example.com", ContactID: erasedContactID}}, requests)
	})

	t.Run("by email: every request at the address whose contact is gone, if nobody holds the address", func(t *testing.T) {
		_, repo, mock := setupContactErasureTest(t)
		mock.ExpectQuery(`(?s)FROM data_retention_erasure_queue q\s+WHERE q.email = \$1` +
			`\s+AND \(q.contact_id IS NULL OR NOT EXISTS \(SELECT 1 FROM contacts c WHERE c.id = q.contact_id\)\)` +
			`\s+AND NOT EXISTS \(SELECT 1 FROM contacts holder WHERE holder.email = \$1\)\s+ORDER BY q.enqueued_at, q.id`).
			WithArgs("a@example.com").
			WillReturnRows(sqlmock.NewRows(columns).
				AddRow(erasureRequest, "a@example.com", erasedContactID).
				AddRow("0190a0b0-0000-7000-8000-0000000000bb", "a@example.com", ""))

		requests, err := repo.ResumableRequests(context.Background(), "ws", domain.ContactDesignation{Email: "a@example.com"})
		require.NoError(t, err)
		assert.Equal(t, []domain.ErasureRequest{
			{ID: erasureRequest, Email: "a@example.com", ContactID: erasedContactID},
			{ID: "0190a0b0-0000-7000-8000-0000000000bb", Email: "a@example.com"},
		}, requests)
	})

	t.Run("a query error is returned", func(t *testing.T) {
		_, repo, mock := setupContactErasureTest(t)
		mock.ExpectQuery(`FROM data_retention_erasure_queue`).WillReturnError(errors.New("boom"))

		_, err := repo.ResumableRequests(context.Background(), "ws", domain.ContactDesignation{Email: "a@example.com"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to read the erasure requests")
	})

	t.Run("a row that cannot be read is an error", func(t *testing.T) {
		_, repo, mock := setupContactErasureTest(t)
		mock.ExpectQuery(`FROM data_retention_erasure_queue`).
			WillReturnRows(sqlmock.NewRows(columns).AddRow(erasureRequest, nil, ""))

		_, err := repo.ResumableRequests(context.Background(), "ws", domain.ContactDesignation{Email: "a@example.com"})
		require.Error(t, err)
	})

	t.Run("an error while reading the rows is returned", func(t *testing.T) {
		_, repo, mock := setupContactErasureTest(t)
		mock.ExpectQuery(`FROM data_retention_erasure_queue`).
			WillReturnRows(sqlmock.NewRows(columns).AddRow(erasureRequest, "a@example.com", "").RowError(0, errors.New("boom")))

		_, err := repo.ResumableRequests(context.Background(), "ws", domain.ContactDesignation{Email: "a@example.com"})
		require.Error(t, err)
	})
}

func TestContactErasureRepository_RequestIsSettled(t *testing.T) {
	const age = `SELECT EXISTS \(\s*SELECT 1 FROM data_retention_erasure_queue\s+WHERE id = \$1::uuid AND enqueued_at <= NOW\(\) - make_interval\(secs => \$2\)\s*\)`
	for _, settled := range []bool{true, false} {
		t.Run(fmt.Sprintf("settled %v", settled), func(t *testing.T) {
			_, repo, mock := setupContactErasureTest(t)
			mock.ExpectQuery(age).WithArgs(erasureRequest, float64(3600)).WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(settled))
			got, err := repo.RequestIsSettled(context.Background(), "ws", erasureRequest)
			require.NoError(t, err)
			assert.Equal(t, settled, got)
		})
	}

	t.Run("an error is returned", func(t *testing.T) {
		_, repo, mock := setupContactErasureTest(t)
		mock.ExpectQuery(age).WillReturnError(errors.New("boom"))
		_, err := repo.RequestIsSettled(context.Background(), "ws", erasureRequest)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to read the age of the erasure request")
	})
}

func TestContactErasureRepository_CloseRequest(t *testing.T) {
	t.Run("removes the request by its id", func(t *testing.T) {
		_, repo, mock := setupContactErasureTest(t)
		mock.ExpectExec(`DELETE FROM data_retention_erasure_queue WHERE id = \$1::uuid`).
			WithArgs(erasureRequest).WillReturnResult(sqlmock.NewResult(0, 1))
		require.NoError(t, repo.CloseRequest(context.Background(), "ws", erasureRequest))
	})

	t.Run("an error is returned", func(t *testing.T) {
		_, repo, mock := setupContactErasureTest(t)
		mock.ExpectExec(`DELETE FROM data_retention_erasure_queue`).WillReturnError(errors.New("boom"))
		err := repo.CloseRequest(context.Background(), "ws", erasureRequest)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to remove the erasure request")
	})
}

func TestContactErasureRepository_DeleteContact(t *testing.T) {
	request := domain.ErasureRequest{ID: erasureRequest, Email: "old@example.com", ContactID: erasedContactID}
	const (
		lockContact   = `SELECT email FROM contacts WHERE id = \$1::uuid FOR UPDATE`
		hashAndDelete = `(?s)WITH gone AS \(\s*DELETE FROM contact_lists WHERE contact_id = \$1::uuid\s+RETURNING list_id, status, deleted_at, updated_at\s*\)` +
			`\s*INSERT INTO contact_opt_out_hashes .*SELECT contact_opt_out_hash\(\$2\), gone.list_id, gone.status, gone.deleted_at IS NOT NULL, gone.updated_at, NOW\(\), \$3` +
			`\s+FROM gone\s+WHERE gone.status IN \('unsubscribed', 'bounced', 'complained'\)` +
			`.*ON CONFLICT \(email_hash, list_id\) DO UPDATE.*WHERE EXCLUDED.opted_out_at >= contact_opt_out_hashes.opted_out_at`
		refreshRequest = `UPDATE data_retention_erasure_queue SET email = \$2, enqueued_at = clock_timestamp\(\) WHERE id = \$1::uuid$`
		deleteContact  = `DELETE FROM contacts WHERE id = \$1::uuid`
		deleteLinks    = `DELETE FROM contact_companies WHERE contact_id = \$1::uuid`
	)
	locked := func(email string) *sqlmock.Rows { return sqlmock.NewRows([]string{"email"}).AddRow(email) }

	t.Run("under a lock on the contact: hashes its opt-outs at the address it holds now, deletes the row, dates the request last", func(t *testing.T) {
		_, repo, mock := setupContactErasureTest(t)
		mock.ExpectBegin()
		mock.ExpectQuery(lockContact).WithArgs(erasedContactID).WillReturnRows(locked("new@example.com"))
		mock.ExpectExec(hashAndDelete).WithArgs(erasedContactID, "new@example.com", "delete").WillReturnResult(sqlmock.NewResult(0, 2))
		mock.ExpectExec(deleteContact).WithArgs(erasedContactID).WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectExec(deleteLinks).WithArgs(erasedContactID).WillReturnResult(sqlmock.NewResult(0, 2))
		mock.ExpectExec(refreshRequest).WithArgs(erasureRequest, "new@example.com").WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectCommit()

		email, deleted, err := repo.DeleteContact(context.Background(), "ws", request, false, domain.OptOutHashSourceDelete)
		require.NoError(t, err)
		assert.True(t, deleted)
		assert.Equal(t, "new@example.com", email)
	})

	t.Run("forgetting the opt-outs deletes the hashes of that address and the list rows, and writes no hash", func(t *testing.T) {
		_, repo, mock := setupContactErasureTest(t)
		mock.ExpectBegin()
		mock.ExpectQuery(lockContact).WithArgs(erasedContactID).WillReturnRows(locked("new@example.com"))
		mock.ExpectExec(`DELETE FROM contact_opt_out_hashes WHERE email_hash = contact_opt_out_hash\(\$1\)`).
			WithArgs("new@example.com").WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectExec(`DELETE FROM contact_lists WHERE contact_id = \$1::uuid`).
			WithArgs(erasedContactID).WillReturnResult(sqlmock.NewResult(0, 2))
		mock.ExpectExec(deleteContact).WithArgs(erasedContactID).WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectExec(deleteLinks).WithArgs(erasedContactID).WillReturnResult(sqlmock.NewResult(0, 2))
		mock.ExpectExec(refreshRequest).WithArgs(erasureRequest, "new@example.com").WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectCommit()

		email, deleted, err := repo.DeleteContact(context.Background(), "ws", request, true, domain.OptOutHashSourceDelete)
		require.NoError(t, err)
		assert.True(t, deleted)
		assert.Equal(t, "new@example.com", email)
	})

	t.Run("a contact already gone is not an error: nothing is written, and the request keeps its address", func(t *testing.T) {
		_, repo, mock := setupContactErasureTest(t)
		mock.ExpectBegin()
		mock.ExpectQuery(lockContact).WithArgs(erasedContactID).WillReturnRows(sqlmock.NewRows([]string{"email"}))
		mock.ExpectRollback()

		email, deleted, err := repo.DeleteContact(context.Background(), "ws", request, false, domain.OptOutHashSourceDelete)
		require.NoError(t, err)
		assert.False(t, deleted)
		assert.Equal(t, "old@example.com", email)
	})

	failures := []struct {
		name    string
		forget  bool
		failAt  int
		message string
	}{
		{"the transaction cannot start", false, 0, "failed to begin the deletion"},
		{"the contact cannot be locked", false, 1, "failed to lock the contact"},
		{"the opt-outs cannot be hashed", false, 2, "failed to record opt-out hashes"},
		{"the hashes cannot be forgotten", true, 2, "failed to forget opt-out hashes"},
		{"the list rows cannot be deleted", true, 3, "failed to delete contact list relationships"},
		{"the request cannot be refreshed", false, 5, "failed to update the erasure request"},
		{"the contact row cannot be deleted", false, 3, "failed to delete contact"},
		{"the company links cannot be deleted", false, 4, "failed to delete the contact's company links"},
		{"the commit fails", false, 6, "failed to delete contact"},
	}
	for _, tc := range failures {
		t.Run(tc.name+": nothing is committed", func(t *testing.T) {
			_, repo, mock := setupContactErasureTest(t)
			boom := errors.New("boom")
			step := 0
			// next reports whether the step being expected is the one that fails.
			next := func() bool { step++; return step-1 == tc.failAt }

			if next() {
				mock.ExpectBegin().WillReturnError(boom)
			} else {
				mock.ExpectBegin()
				run := func(expect *sqlmock.ExpectedExec) bool {
					if next() {
						expect.WillReturnError(boom)
						return false
					}
					expect.WillReturnResult(sqlmock.NewResult(0, 1))
					return true
				}
				ok := true
				if next() {
					mock.ExpectQuery(lockContact).WillReturnError(boom)
					ok = false
				} else {
					mock.ExpectQuery(lockContact).WillReturnRows(locked("new@example.com"))
				}
				if ok && tc.forget {
					ok = run(mock.ExpectExec(`DELETE FROM contact_opt_out_hashes`)) && run(mock.ExpectExec(`DELETE FROM contact_lists WHERE contact_id`))
				} else if ok {
					ok = run(mock.ExpectExec(`WITH gone AS`))
				}
				ok = ok && run(mock.ExpectExec(deleteContact)) && run(mock.ExpectExec(deleteLinks)) && run(mock.ExpectExec(refreshRequest))
				if ok {
					mock.ExpectCommit().WillReturnError(boom)
				} else {
					mock.ExpectRollback()
				}
			}

			_, deleted, err := repo.DeleteContact(context.Background(), "ws", request, tc.forget, domain.OptOutHashSourceDelete)
			require.Error(t, err)
			assert.False(t, deleted)
			assert.Contains(t, err.Error(), tc.message)
		})
	}
}

func TestContactErasureRepository_ForgetOptOutHashes(t *testing.T) {
	t.Run("deletes every hash of the address", func(t *testing.T) {
		_, repo, mock := setupContactErasureTest(t)
		mock.ExpectExec(`DELETE FROM contact_opt_out_hashes WHERE email_hash = contact_opt_out_hash\(\$1\)`).
			WithArgs("a@example.com").WillReturnResult(sqlmock.NewResult(0, 1))
		require.NoError(t, repo.ForgetOptOutHashes(context.Background(), "ws", "a@example.com"))
	})

	t.Run("an error is returned", func(t *testing.T) {
		_, repo, mock := setupContactErasureTest(t)
		mock.ExpectExec(`DELETE FROM contact_opt_out_hashes`).WillReturnError(errors.New("boom"))
		err := repo.ForgetOptOutHashes(context.Background(), "ws", "a@example.com")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to forget opt-out hashes")
	})
}

func TestContactErasureRepository_DeleteJourneys(t *testing.T) {
	t.Run("deletes the journeys, then the trigger log, by contact id", func(t *testing.T) {
		_, repo, mock := setupContactErasureTest(t)
		mock.ExpectExec(`DELETE FROM contact_automations WHERE contact_id = \$1::uuid`).
			WithArgs(erasedContactID).WillReturnResult(sqlmock.NewResult(0, 3))
		mock.ExpectExec(`DELETE FROM automation_trigger_log WHERE contact_id = \$1::uuid`).
			WithArgs(erasedContactID).WillReturnResult(sqlmock.NewResult(0, 1))

		require.NoError(t, repo.DeleteJourneys(context.Background(), "ws", erasedContactID))
	})

	t.Run("a failed journey delete stops before the trigger log", func(t *testing.T) {
		_, repo, mock := setupContactErasureTest(t)
		mock.ExpectExec(`DELETE FROM contact_automations`).WillReturnError(errors.New("boom"))

		err := repo.DeleteJourneys(context.Background(), "ws", erasedContactID)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to delete automation journeys")
	})

	t.Run("a failed trigger log delete is reported", func(t *testing.T) {
		_, repo, mock := setupContactErasureTest(t)
		mock.ExpectExec(`DELETE FROM contact_automations`).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec(`DELETE FROM automation_trigger_log`).WillReturnError(errors.New("boom"))

		err := repo.DeleteJourneys(context.Background(), "ws", erasedContactID)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to delete automation trigger log")
	})
}

func TestContactErasureRepository_DeleteEngagement(t *testing.T) {
	t.Run("deletes the engagement row by contact id", func(t *testing.T) {
		_, repo, mock := setupContactErasureTest(t)
		mock.ExpectExec(`DELETE FROM contact_engagement WHERE contact_id = \$1::uuid`).
			WithArgs(erasedContactID).WillReturnResult(sqlmock.NewResult(0, 1))
		require.NoError(t, repo.DeleteEngagement(context.Background(), "ws", erasedContactID))
	})

	t.Run("an error is returned", func(t *testing.T) {
		_, repo, mock := setupContactErasureTest(t)
		mock.ExpectExec(`DELETE FROM contact_engagement`).WillReturnError(errors.New("boom"))
		err := repo.DeleteEngagement(context.Background(), "ws", erasedContactID)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to delete contact engagement")
	})
}

func TestContactErasureRepository_DeleteWebhookDeliveries(t *testing.T) {
	const (
		deliveryContactID = `COALESCE\(d.payload->>'contact_id', d.payload->'contact'->>'id', d.payload->'custom_event'->>'contact_id'\)`
		keepsOwnEvents    = `(?s)DELETE FROM webhook_deliveries d\s+WHERE d.event_type NOT IN \('contact.deleted', 'segment.left'\)\s+AND \(`
	)

	t.Run("a delivery that names its contact is chosen by the id alone; one without, by the address nobody holds", func(t *testing.T) {
		_, repo, mock := setupContactErasureTest(t)
		mock.ExpectExec(keepsOwnEvents+deliveryContactID+` = \$1 OR \(`+deliveryContactID+` IS NULL`+
			`\s+AND \(d.payload->>'email' = \$2 OR d.payload->'contact'->>'email' = \$2 OR d.payload->'custom_event'->>'email' = \$2\)`+
			`\s+AND NOT EXISTS \(SELECT 1 FROM contacts holder WHERE holder.email = \$2\)\)\)$`).
			WithArgs(erasedContactID, "a@example.com").WillReturnResult(sqlmock.NewResult(0, 4))

		n, err := repo.DeleteWebhookDeliveries(context.Background(), "ws", domain.ErasureScope{ContactID: erasedContactID, Email: "a@example.com"})
		require.NoError(t, err)
		assert.Equal(t, int64(4), n)
	})

	t.Run("a request that names no contact only chooses the deliveries without an id", func(t *testing.T) {
		_, repo, mock := setupContactErasureTest(t)
		mock.ExpectExec(keepsOwnEvents + `\(` + deliveryContactID + ` IS NULL` +
			`\s+AND \(d.payload->>'email' = \$1 OR d.payload->'contact'->>'email' = \$1 OR d.payload->'custom_event'->>'email' = \$1\)` +
			`\s+AND NOT EXISTS \(SELECT 1 FROM contacts holder WHERE holder.email = \$1\)\)\)$`).
			WithArgs("a@example.com").WillReturnResult(sqlmock.NewResult(0, 1))

		n, err := repo.DeleteWebhookDeliveries(context.Background(), "ws", domain.ErasureScope{Email: "a@example.com"})
		require.NoError(t, err)
		assert.Equal(t, int64(1), n)
	})

	t.Run("an error is returned", func(t *testing.T) {
		_, repo, mock := setupContactErasureTest(t)
		mock.ExpectExec(`DELETE FROM webhook_deliveries`).WillReturnError(errors.New("boom"))

		_, err := repo.DeleteWebhookDeliveries(context.Background(), "ws", domain.ErasureScope{Email: "a@example.com"})
		require.Error(t, err)
	})
}

func TestContactErasureRepository_PurgeOptOutHashes(t *testing.T) {
	t.Run("deletes expired hashes and those of deleted lists", func(t *testing.T) {
		_, repo, mock := setupContactErasureTest(t)
		before := time.Date(2023, 11, 23, 0, 0, 0, 0, time.UTC)
		mock.ExpectExec(`(?s)DELETE FROM contact_opt_out_hashes o\s+WHERE o.recorded_at < \$1` +
			`\s+OR NOT EXISTS \(SELECT 1 FROM lists l WHERE l.id = o.list_id AND l.deleted_at IS NULL\)`).
			WithArgs(before).WillReturnResult(sqlmock.NewResult(0, 5))

		n, err := repo.PurgeOptOutHashes(context.Background(), "ws", before)
		require.NoError(t, err)
		assert.Equal(t, int64(5), n)
	})

	t.Run("an error is returned", func(t *testing.T) {
		_, repo, mock := setupContactErasureTest(t)
		mock.ExpectExec(`DELETE FROM contact_opt_out_hashes`).WillReturnError(errors.New("boom"))

		_, err := repo.PurgeOptOutHashes(context.Background(), "ws", time.Now())
		require.Error(t, err)
	})
}

func TestContactErasureRepository_ConnectionError(t *testing.T) {
	ctrl := gomock.NewController(t)
	workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	workspaceRepo.EXPECT().GetConnection(gomock.Any(), "ws").Return(nil, errors.New("down")).AnyTimes()
	repo := NewContactErasureRepository(workspaceRepo)
	ctx := context.Background()
	request := domain.ErasureRequest{ID: erasureRequest, Email: "a@example.com", ContactID: erasedContactID}

	_, err := repo.OpenRequest(ctx, "ws", erasedContactID, "a@example.com")
	assert.Error(t, err)
	_, err = repo.OpenRequestForAddress(ctx, "ws", "a@example.com")
	assert.Error(t, err)
	_, err = repo.ResumableRequests(ctx, "ws", domain.ContactDesignation{Email: "a@example.com"})
	assert.Error(t, err)
	_, err = repo.RequestIsSettled(ctx, "ws", erasureRequest)
	assert.Error(t, err)
	assert.Error(t, repo.CloseRequest(ctx, "ws", erasureRequest))
	_, _, err = repo.DeleteContact(ctx, "ws", request, false, domain.OptOutHashSourceDelete)
	assert.Error(t, err)
	assert.Error(t, repo.ForgetOptOutHashes(ctx, "ws", "a@example.com"))
	assert.Error(t, repo.DeleteJourneys(ctx, "ws", erasedContactID))
	assert.Error(t, repo.DeleteEngagement(ctx, "ws", erasedContactID))
	_, err = repo.DeleteWebhookDeliveries(ctx, "ws", request.Scope())
	assert.Error(t, err)
	_, err = repo.PurgeOptOutHashes(ctx, "ws", time.Now())
	assert.Error(t, err)
}

func TestContactErasureRepository_WithSendingSchema(t *testing.T) {
	setup := func(t *testing.T) (domain.ContactErasureRepository, sqlmock.Sqlmock) {
		workspaceRepo, _, mock := setupContactErasureTest(t)
		return NewContactErasureRepository(workspaceRepo, WithSendingSchema()), mock
	}
	expect := func(mock sqlmock.Sqlmock, statement string) *sqlmock.ExpectedExec {
		return mock.ExpectExec(regexp.QuoteMeta(statement)).WithArgs("a@example.com").WillReturnResult(sqlmock.NewResult(0, 1))
	}
	statements := append(append([]string{}, forgetAddressSQL...), forgetOptOutHashesSQL)

	t.Run("an address without a contact is forgotten at once", func(t *testing.T) {
		repo, mock := setup(t)
		mock.ExpectBegin()
		for _, statement := range statements {
			expect(mock, statement)
		}
		mock.ExpectCommit()
		require.NoError(t, repo.ForgetOptOutHashes(context.Background(), "ws", "a@example.com"))
	})
	t.Run("or not at all", func(t *testing.T) {
		for i := range statements {
			repo, mock := setup(t)
			mock.ExpectBegin()
			for _, statement := range statements[:i] {
				expect(mock, statement)
			}
			mock.ExpectExec(regexp.QuoteMeta(statements[i])).WillReturnError(errors.New("boom"))
			mock.ExpectRollback()
			require.Error(t, repo.ForgetOptOutHashes(context.Background(), "ws", "a@example.com"))
			require.NoError(t, mock.ExpectationsWereMet())
		}
	})
	t.Run("the transaction does not start, or does not end", func(t *testing.T) {
		repo, mock := setup(t)
		mock.ExpectBegin().WillReturnError(errors.New("boom"))
		require.Error(t, repo.ForgetOptOutHashes(context.Background(), "ws", "a@example.com"))

		mock.ExpectBegin()
		for _, statement := range statements {
			expect(mock, statement)
		}
		mock.ExpectCommit().WillReturnError(errors.New("boom"))
		require.Error(t, repo.ForgetOptOutHashes(context.Background(), "ws", "a@example.com"))
	})
	t.Run("the purge keeps the hashes beside a contact first", func(t *testing.T) {
		before := time.Date(2023, 11, 23, 0, 0, 0, 0, time.UTC)
		repo, mock := setup(t)
		lone := `FROM address_states a WHERE ` + overAddressSQL + ` AND NOT EXISTS (SELECT 1 FROM contacts c WHERE contact_opt_out_hash(c.email) = a.address_hash)`
		forget := `(?s)a.address_hash = ANY\(\$3\) AND .* FOR UPDATE OF a.*DELETE FROM soft_bounces.*DELETE FROM suppressions.*DELETE FROM address_states`
		hashes := sqlmock.NewRows([]string{"address_hash"})
		for i := range loneAddressesAtOnce + 1 {
			hashes.AddRow([]byte(fmt.Sprint(i)))
		}
		mock.ExpectExec(regexp.QuoteMeta(keepHeldOptOutsSQL)).WithArgs(before).WillReturnResult(sqlmock.NewResult(0, 2))
		mock.ExpectQuery(sqlPattern(lone)).WithArgs(before, interval(addressRetention), loneAddressesPurged).WillReturnRows(hashes)
		mock.ExpectExec(forget).WithArgs(before, interval(addressRetention), sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(0, loneAddressesAtOnce))
		mock.ExpectExec(forget).WithArgs(before, interval(addressRetention), sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectExec(regexp.QuoteMeta(purgeOptOutHashesSQL)).WithArgs(before).WillReturnResult(sqlmock.NewResult(0, 5))
		purged, err := repo.PurgeOptOutHashes(context.Background(), "ws", before)
		require.NoError(t, err)
		assert.EqualValues(t, 5, purged)

		mock.ExpectExec(regexp.QuoteMeta(keepHeldOptOutsSQL)).WillReturnError(errors.New("boom"))
		_, err = repo.PurgeOptOutHashes(context.Background(), "ws", before)
		require.Error(t, err, "nothing is purged")

		mock.ExpectExec(regexp.QuoteMeta(keepHeldOptOutsSQL)).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(sqlPattern(lone)).WillReturnError(errors.New("boom"))
		_, err = repo.PurgeOptOutHashes(context.Background(), "ws", before)
		require.Error(t, err)

		mock.ExpectExec(regexp.QuoteMeta(keepHeldOptOutsSQL)).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(sqlPattern(lone)).WillReturnRows(sqlmock.NewRows([]string{"address_hash"}).AddRow([]byte("a")))
		mock.ExpectExec(forget).WillReturnError(errors.New("boom"))
		_, err = repo.PurgeOptOutHashes(context.Background(), "ws", before)
		require.Error(t, err)
	})
	t.Run("the deliveries of several contacts go together", func(t *testing.T) {
		repo, mock := setup(t)
		scopes := []domain.ErasureScope{{ContactID: "a", Email: "a@example.com"}, {Email: "b@example.com"}}
		mock.ExpectExec(regexp.QuoteMeta(deleteWebhookDeliveriesOfSQL)).WithArgs(`{"a"}`, `{"a@example.com","b@example.com"}`).WillReturnResult(sqlmock.NewResult(0, 3))
		deleted, err := repo.DeleteWebhookDeliveriesOf(context.Background(), "ws", scopes)
		require.NoError(t, err)
		assert.EqualValues(t, 3, deleted)

		mock.ExpectExec(regexp.QuoteMeta(deleteWebhookDeliveriesOfSQL)).WillReturnError(errors.New("boom"))
		_, err = repo.DeleteWebhookDeliveriesOf(context.Background(), "ws", scopes)
		require.Error(t, err)

		deleted, err = repo.DeleteWebhookDeliveriesOf(context.Background(), "ws", nil)
		require.NoError(t, err)
		assert.Zero(t, deleted, "the table is not read for nobody")
	})
}

func TestContactErasureRepository_DeletionLeavesWhatStopsTheAddress(t *testing.T) {
	request := domain.ErasureRequest{ID: erasureRequest, Email: "a@example.com", ContactID: erasedContactID}
	for failing := range len(leaveAddressSQL) + 1 {
		workspaceRepo, _, mock := setupContactErasureTest(t)
		repo := NewContactErasureRepository(workspaceRepo, WithSendingSchema())
		mock.ExpectBegin()
		mock.ExpectQuery(`SELECT email FROM contacts WHERE id`).WithArgs(erasedContactID).WillReturnRows(sqlmock.NewRows([]string{"email"}).AddRow("a@example.com"))
		for _, statement := range leaveAddressSQL[:failing] {
			mock.ExpectExec(regexp.QuoteMeta(statement)).WithArgs("a@example.com").WillReturnResult(sqlmock.NewResult(0, 1))
		}
		if failing < len(leaveAddressSQL) {
			mock.ExpectExec(regexp.QuoteMeta(leaveAddressSQL[failing])).WillReturnError(assert.AnError)
			mock.ExpectRollback()
		} else {
			for _, statement := range []string{`DELETE FROM contact_lists`, `DELETE FROM contacts`, `DELETE FROM contact_companies`, `UPDATE data_retention_erasure_queue`} {
				mock.ExpectExec(statement).WillReturnResult(sqlmock.NewResult(0, 1))
			}
			mock.ExpectCommit()
		}
		_, _, err := repo.DeleteContact(context.Background(), "ws", request, false, domain.OptOutHashSourceDelete)
		assert.Equal(t, failing < len(leaveAddressSQL), err != nil)
		require.NoError(t, mock.ExpectationsWereMet())
	}
}

// With the sending engine, only an unsubscribe outlives the contact.
func TestOnlyUnsubscribesAreKeptForTheSendingEngine(t *testing.T) {
	for name, statement := range map[string]string{"one contact": deleteListRowsKeepingOptOutsSQL, "expired contacts": deleteExpiredListRowsSQL} {
		kept := onlyUnsubscribes.Replace(statement)
		assert.Contains(t, kept, `WHERE gone.status = 'unsubscribed'`, name)
		assert.Contains(t, kept, `opted_out_at OR contact_opt_out_hashes.status <> 'unsubscribed'`, name)
		assert.NotContains(t, kept, `bounced`, name)
	}
}
