package repository

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"sort"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	"github.com/Notifuse/notifuse/internal/repository/testutil"
	"github.com/golang/mock/gomock"
	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	upsertContactA = "0190a1b2-0000-7000-8000-00000000000a"
	upsertContactB = "0190a1b2-0000-7000-8000-00000000000b"

	upsertLookupSQL = `SELECT \(SELECT c\.id::text FROM contacts c WHERE c\.id = \$1::uuid\), \(SELECT c\.id::text FROM contacts c WHERE c\.email = \$2::text\), \(SELECT c\.id::text FROM contacts c WHERE c\.external_id = \$3::text\)`
	upsertLockSQL   = `SELECT ` + contactColumnsPattern + ` FROM contacts c WHERE c\.id = \$1 FOR UPDATE`
	upsertInsertSQL = `INSERT INTO contacts \(\s+email, external_id, .* RETURNING id, email`
	upsertUpdateSQL = `UPDATE contacts SET .* WHERE id = \$41`
)

func newUpsertRepo(t *testing.T) (*contactRepository, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, cleanup := testutil.SetupMockDB(t)
	t.Cleanup(cleanup)
	ctrl := gomock.NewController(t)
	workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	workspaceRepo.EXPECT().GetConnection(gomock.Any(), "ws").Return(db, nil).AnyTimes()
	return NewContactRepository(workspaceRepo).(*contactRepository), mock
}

// nullOr is the argument of a lookup for an identifier: NULL when it is not given.
func nullOr(value string) driver.Value {
	if value == "" {
		return nil
	}
	return value
}

// expectUpsertLookup expects the lookup of the three identifiers and answers with the
// contact each one designates ("" for nobody).
func expectUpsertLookup(mock sqlmock.Sqlmock, id, email, externalID, byID, byEmail, byExternalID string) {
	mock.ExpectQuery(upsertLookupSQL).
		WithArgs(nullOr(id), nullOr(email), nullOr(externalID)).
		WillReturnRows(sqlmock.NewRows([]string{"by_id", "by_email", "by_external_id"}).
			AddRow(nullOr(byID), nullOr(byEmail), nullOr(byExternalID)))
}

// storedContactRow is a contacts row as the lock reads it.
func storedContactRow(id, email string, externalID driver.Value, at time.Time) *sqlmock.Rows {
	cols := append([]string{}, contactColumns...)
	values := []driver.Value{id, email, externalID, "Europe/Paris", nil, "Stored", nil, nil, nil, nil, nil, nil, nil, nil}
	for len(values) < len(cols)-8 {
		values = append(values, nil)
	}
	values = append(values, at, at, at, at, nil, nil, nil, nil)
	return sqlmock.NewRows(cols).AddRow(values...)
}

func TestUpsertContactCreatesAContactNobodyDesignates(t *testing.T) {
	repo, mock := newUpsertRepo(t)
	contact := &domain.Contact{
		Email:      "new@example.com",
		ExternalID: &domain.NullableString{String: "ext-1"},
		FirstName:  &domain.NullableString{String: "Ada"},
	}

	mock.ExpectBegin()
	expectUpsertLookup(mock, "", "new@example.com", "ext-1", "", "", "")
	mock.ExpectQuery(upsertInsertSQL).
		WillReturnRows(sqlmock.NewRows([]string{"id", "email"}).AddRow(upsertContactA, "new@example.com"))
	mock.ExpectCommit()

	isNew, err := repo.UpsertContact(context.Background(), "ws", contact)
	require.NoError(t, err)
	assert.True(t, isNew)
	assert.Equal(t, upsertContactA, contact.ID, "the caller reads the contact back by the id the database gave it")
	assert.Equal(t, "new@example.com", contact.Email)
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestUpsertContactUpdatesTheContactItsEmailDesignates(t *testing.T) {
	repo, mock := newUpsertRepo(t)
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	contact := &domain.Contact{
		Email:     "known@example.com",
		FirstName: &domain.NullableString{String: "Ada"},
		Timezone:  &domain.NullableString{IsNull: true},
		UpdatedAt: at.Add(time.Hour),
	}

	mock.ExpectBegin()
	expectUpsertLookup(mock, "", "known@example.com", "", "", upsertContactA, "")
	mock.ExpectQuery(upsertLockSQL).WithArgs(upsertContactA).
		WillReturnRows(storedContactRow(upsertContactA, "known@example.com", "ext-stored", at))
	expectUpsertLookup(mock, "", "known@example.com", "", "", upsertContactA, "")

	// The update writes the merged contact: what the request gave over what was stored.
	// SetMap sorts its columns, so the arguments come in the order of the column names.
	written := map[string]driver.Value{}
	for column := range contactUpdateValues(&domain.Contact{}, at) {
		written[column] = sqlmock.AnyArg()
	}
	written["email"] = "known@example.com"
	written["external_id"] = sql.NullString{String: "ext-stored", Valid: true}
	written["first_name"] = sql.NullString{String: "Ada", Valid: true}
	written["timezone"] = sql.NullString{}
	written["updated_at"] = at.Add(time.Hour)
	columns := make([]string, 0, len(written))
	for column := range written {
		columns = append(columns, column)
	}
	sort.Strings(columns)
	args := make([]driver.Value, 0, len(columns)+1)
	for _, column := range columns {
		args = append(args, written[column])
	}
	args = append(args, upsertContactA)
	mock.ExpectExec(upsertUpdateSQL).WithArgs(args...).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	isNew, err := repo.UpsertContact(context.Background(), "ws", contact)
	require.NoError(t, err)
	assert.False(t, isNew)
	assert.Equal(t, upsertContactA, contact.ID)
	assert.NoError(t, mock.ExpectationsWereMet())
}

// An import row applied on its own writes the fields it fills: a field given as null keeps
// the value stored, the external_id included, where an upsert without the option erases it.
func TestUpsertContactKeepsStoredValuesWhereAnImportRowGivesNull(t *testing.T) {
	repo, mock := newUpsertRepo(t)
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	contact := &domain.Contact{
		Email:      "known@example.com",
		ExternalID: &domain.NullableString{IsNull: true},
		FirstName:  &domain.NullableString{IsNull: true},
		Timezone:   &domain.NullableString{IsNull: true},
		LastName:   &domain.NullableString{String: "Lovelace"},
	}

	mock.ExpectBegin()
	expectUpsertLookup(mock, "", "known@example.com", "", "", upsertContactA, "")
	mock.ExpectQuery(upsertLockSQL).WithArgs(upsertContactA).
		WillReturnRows(storedContactRow(upsertContactA, "known@example.com", "ext-stored", at))
	expectUpsertLookup(mock, "", "known@example.com", "", "", upsertContactA, "")

	written := map[string]driver.Value{}
	for column := range contactUpdateValues(&domain.Contact{}, at) {
		written[column] = sqlmock.AnyArg()
	}
	written["external_id"] = sql.NullString{String: "ext-stored", Valid: true}
	written["first_name"] = sql.NullString{String: "Stored", Valid: true}
	written["timezone"] = sql.NullString{String: "Europe/Paris", Valid: true}
	written["last_name"] = sql.NullString{String: "Lovelace", Valid: true}
	columns := make([]string, 0, len(written))
	for column := range written {
		columns = append(columns, column)
	}
	sort.Strings(columns)
	args := make([]driver.Value, 0, len(columns)+1)
	for _, column := range columns {
		args = append(args, written[column])
	}
	args = append(args, upsertContactA)
	mock.ExpectExec(upsertUpdateSQL).WithArgs(args...).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	isNew, err := repo.UpsertContact(context.Background(), "ws", contact, domain.ContactUpsertKeepNulls())
	require.NoError(t, err)
	assert.False(t, isNew)
	assert.True(t, contact.FirstName.IsNull, "the contact of the caller keeps what it gave")
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestUpsertContactChangesTheEmailOfAContactFoundByItsID(t *testing.T) {
	for name, by := range map[string]struct {
		contact                    *domain.Contact
		id, externalID, byID, byEx string
	}{
		"by id": {
			contact: &domain.Contact{ID: upsertContactA, Email: "new@example.com"},
			id:      upsertContactA, byID: upsertContactA,
		},
		"by external_id": {
			contact:    &domain.Contact{Email: "new@example.com", ExternalID: &domain.NullableString{String: "ext-1"}},
			externalID: "ext-1", byEx: upsertContactA,
		},
	} {
		t.Run(name, func(t *testing.T) {
			repo, mock := newUpsertRepo(t)
			at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

			mock.ExpectBegin()
			expectUpsertLookup(mock, by.id, "new@example.com", by.externalID, by.byID, "", by.byEx)
			mock.ExpectQuery(upsertLockSQL).WithArgs(upsertContactA).
				WillReturnRows(storedContactRow(upsertContactA, "old@example.com", "ext-1", at))
			expectUpsertLookup(mock, by.id, "new@example.com", by.externalID, by.byID, "", by.byEx)
			// email is the tenth column written, in the order of the names.
			args := make([]driver.Value, 41)
			for i := range args {
				args[i] = sqlmock.AnyArg()
			}
			columns := make([]string, 0, 40)
			for column := range contactUpdateValues(&domain.Contact{}, at) {
				columns = append(columns, column)
			}
			sort.Strings(columns)
			args[sort.SearchStrings(columns, "email")] = "new@example.com"
			args[40] = upsertContactA
			mock.ExpectExec(upsertUpdateSQL).WithArgs(args...).WillReturnResult(sqlmock.NewResult(0, 1))
			mock.ExpectCommit()

			isNew, err := repo.UpsertContact(context.Background(), "ws", by.contact)
			require.NoError(t, err)
			assert.False(t, isNew)
			assert.Equal(t, upsertContactA, by.contact.ID)
			assert.Equal(t, "new@example.com", by.contact.Email)
			assert.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestUpsertContactKeepsTheEmailOfAContactDesignatedWithoutOne(t *testing.T) {
	repo, mock := newUpsertRepo(t)
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	contact := &domain.Contact{ID: upsertContactA, FirstName: &domain.NullableString{String: "Ada"}}

	mock.ExpectBegin()
	expectUpsertLookup(mock, upsertContactA, "", "", upsertContactA, "", "")
	mock.ExpectQuery(upsertLockSQL).WithArgs(upsertContactA).
		WillReturnRows(storedContactRow(upsertContactA, "kept@example.com", nil, at))
	expectUpsertLookup(mock, upsertContactA, "", "", upsertContactA, "", "")
	mock.ExpectExec(upsertUpdateSQL).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	_, err := repo.UpsertContact(context.Background(), "ws", contact)
	require.NoError(t, err)
	assert.Equal(t, "kept@example.com", contact.Email, "the contact carries the stored email back")
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestUpsertContactRefusesIdentifiersThatDesignateNobodyOrSeveral(t *testing.T) {
	t.Run("an id that designates nobody is not found, whatever the email designates", func(t *testing.T) {
		repo, mock := newUpsertRepo(t)
		mock.ExpectBegin()
		expectUpsertLookup(mock, upsertContactA, "known@example.com", "", "", upsertContactB, "")
		mock.ExpectRollback()

		_, err := repo.UpsertContact(context.Background(), "ws", &domain.Contact{ID: upsertContactA, Email: "known@example.com"})
		require.ErrorIs(t, err, domain.ErrContactNotFound)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("an id that is not a UUID is not found, without a query", func(t *testing.T) {
		repo, mock := newUpsertRepo(t)
		_, err := repo.UpsertContact(context.Background(), "ws", &domain.Contact{ID: "42", Email: "known@example.com"})
		require.ErrorIs(t, err, domain.ErrContactNotFound)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("two contacts designated is a conflict that says who is who", func(t *testing.T) {
		repo, mock := newUpsertRepo(t)
		mock.ExpectBegin()
		expectUpsertLookup(mock, "", "known@example.com", "ext-1", "", upsertContactA, upsertContactB)
		mock.ExpectRollback()

		_, err := repo.UpsertContact(context.Background(), "ws", &domain.Contact{
			Email: "known@example.com", ExternalID: &domain.NullableString{String: "ext-1"},
		})
		var conflict *domain.ErrContactIdentityConflict
		require.ErrorAs(t, err, &conflict)
		assert.Equal(t, upsertContactA, conflict.Lookup.ByEmail)
		assert.Equal(t, upsertContactB, conflict.Lookup.ByExternalID)
		assert.False(t, conflict.RenameRefused)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("nobody designated and no email cannot create", func(t *testing.T) {
		repo, mock := newUpsertRepo(t)
		mock.ExpectBegin()
		expectUpsertLookup(mock, "", "", "ext-1", "", "", "")
		mock.ExpectRollback()

		_, err := repo.UpsertContact(context.Background(), "ws", &domain.Contact{ExternalID: &domain.NullableString{String: "ext-1"}})
		require.ErrorIs(t, err, domain.ErrContactEmailRequired)
		assert.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestUpsertContactOptionsNarrowWhatACallerDesignates(t *testing.T) {
	t.Run("a caller that cannot rename gets a conflict for a contact under another email", func(t *testing.T) {
		repo, mock := newUpsertRepo(t)
		mock.ExpectBegin()
		expectUpsertLookup(mock, "", "new@example.com", "ext-1", "", "", upsertContactA)
		mock.ExpectRollback()

		_, err := repo.UpsertContact(context.Background(), "ws", &domain.Contact{
			Email: "new@example.com", ExternalID: &domain.NullableString{String: "ext-1"},
		}, domain.ContactUpsertNoRename())
		var conflict *domain.ErrContactIdentityConflict
		require.ErrorAs(t, err, &conflict)
		assert.True(t, conflict.RenameRefused)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("an email-only caller's id and external_id are neither looked up nor written", func(t *testing.T) {
		repo, mock := newUpsertRepo(t)
		contact := &domain.Contact{
			ID: upsertContactB, Email: "new@example.com", ExternalID: &domain.NullableString{String: "ext-1"},
		}
		mock.ExpectBegin()
		expectUpsertLookup(mock, "", "new@example.com", "", "", "", "")
		args := make([]driver.Value, contactInsertFieldCount)
		for i := range args {
			args[i] = sqlmock.AnyArg()
		}
		args[0] = "new@example.com"
		args[1] = sql.NullString{} // external_id
		mock.ExpectQuery(upsertInsertSQL).WithArgs(args...).
			WillReturnRows(sqlmock.NewRows([]string{"id", "email"}).AddRow(upsertContactA, "new@example.com"))
		mock.ExpectCommit()

		isNew, err := repo.UpsertContact(context.Background(), "ws", contact, domain.ContactUpsertEmailOnly())
		require.NoError(t, err)
		assert.True(t, isNew)
		assert.Equal(t, upsertContactA, contact.ID)
		assert.NoError(t, mock.ExpectationsWereMet())
	})
}

// Between the lookup and the write another call can change what the identifiers
// designate. The upsert then starts again from the lookup.
func TestUpsertContactStartsAgainWhenTheContactChangedSinceItsLookup(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	created := func(mock sqlmock.Sqlmock) {
		mock.ExpectQuery(upsertInsertSQL).
			WillReturnRows(sqlmock.NewRows([]string{"id", "email"}).AddRow(upsertContactB, "x@example.com"))
		mock.ExpectCommit()
	}

	t.Run("the email was changed before the lock: the request no longer designates the contact", func(t *testing.T) {
		repo, mock := newUpsertRepo(t)
		contact := &domain.Contact{Email: "x@example.com"}

		mock.ExpectBegin()
		expectUpsertLookup(mock, "", "x@example.com", "", "", upsertContactA, "")
		mock.ExpectQuery(upsertLockSQL).WithArgs(upsertContactA).
			WillReturnRows(storedContactRow(upsertContactA, "y@example.com", nil, at))
		expectUpsertLookup(mock, "", "x@example.com", "", "", "", "")
		mock.ExpectRollback()
		// The second run finds nobody at the email and creates a contact: the renamed
		// one keeps its new email.
		mock.ExpectBegin()
		expectUpsertLookup(mock, "", "x@example.com", "", "", "", "")
		created(mock)

		isNew, err := repo.UpsertContact(context.Background(), "ws", contact)
		require.NoError(t, err)
		assert.True(t, isNew)
		assert.Equal(t, upsertContactB, contact.ID)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("the contact was deleted before the lock", func(t *testing.T) {
		repo, mock := newUpsertRepo(t)
		mock.ExpectBegin()
		expectUpsertLookup(mock, "", "x@example.com", "", "", upsertContactA, "")
		mock.ExpectQuery(upsertLockSQL).WithArgs(upsertContactA).WillReturnRows(sqlmock.NewRows(contactColumns))
		mock.ExpectRollback()
		mock.ExpectBegin()
		expectUpsertLookup(mock, "", "x@example.com", "", "", "", "")
		created(mock)

		isNew, err := repo.UpsertContact(context.Background(), "ws", &domain.Contact{Email: "x@example.com"})
		require.NoError(t, err)
		assert.True(t, isNew)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	for _, constraint := range []string{"contacts_email_key", "contacts_external_id_key"} {
		t.Run("a creation that meets "+constraint+" finds the contact on its second run", func(t *testing.T) {
			repo, mock := newUpsertRepo(t)
			mock.ExpectBegin()
			expectUpsertLookup(mock, "", "x@example.com", "", "", "", "")
			mock.ExpectQuery(upsertInsertSQL).WillReturnError(&pq.Error{Code: "23505", Constraint: constraint})
			mock.ExpectRollback()
			mock.ExpectBegin()
			expectUpsertLookup(mock, "", "x@example.com", "", "", upsertContactA, "")
			mock.ExpectQuery(upsertLockSQL).WithArgs(upsertContactA).
				WillReturnRows(storedContactRow(upsertContactA, "x@example.com", nil, at))
			expectUpsertLookup(mock, "", "x@example.com", "", "", upsertContactA, "")
			mock.ExpectExec(upsertUpdateSQL).WillReturnResult(sqlmock.NewResult(0, 1))
			mock.ExpectCommit()

			isNew, err := repo.UpsertContact(context.Background(), "ws", &domain.Contact{Email: "x@example.com"})
			require.NoError(t, err)
			assert.False(t, isNew)
			assert.NoError(t, mock.ExpectationsWereMet())
		})

		t.Run("a rename that meets "+constraint+" sees the holder on its second run", func(t *testing.T) {
			repo, mock := newUpsertRepo(t)
			mock.ExpectBegin()
			expectUpsertLookup(mock, upsertContactA, "x@example.com", "", upsertContactA, "", "")
			mock.ExpectQuery(upsertLockSQL).WithArgs(upsertContactA).
				WillReturnRows(storedContactRow(upsertContactA, "old@example.com", nil, at))
			expectUpsertLookup(mock, upsertContactA, "x@example.com", "", upsertContactA, "", "")
			mock.ExpectExec(upsertUpdateSQL).WillReturnError(&pq.Error{Code: "23505", Constraint: constraint})
			mock.ExpectRollback()
			mock.ExpectBegin()
			expectUpsertLookup(mock, upsertContactA, "x@example.com", "", upsertContactA, upsertContactB, "")
			mock.ExpectRollback()

			_, err := repo.UpsertContact(context.Background(), "ws", &domain.Contact{ID: upsertContactA, Email: "x@example.com"})
			var conflict *domain.ErrContactIdentityConflict
			require.ErrorAs(t, err, &conflict)
			assert.Equal(t, upsertContactB, conflict.Lookup.ByEmail)
			assert.NoError(t, mock.ExpectationsWereMet())
		})
	}

	t.Run("a third run that fails gives up", func(t *testing.T) {
		for name, tc := range map[string]struct {
			opts    []domain.ContactUpsertOption
			generic bool
		}{
			"a caller that can rename gets an identity conflict":         {},
			"an email-only caller gets a conflict without detail":        {opts: []domain.ContactUpsertOption{domain.ContactUpsertEmailOnly()}, generic: true},
			"a caller that cannot rename gets a conflict without detail": {opts: []domain.ContactUpsertOption{domain.ContactUpsertNoRename()}, generic: true},
		} {
			t.Run(name, func(t *testing.T) {
				repo, mock := newUpsertRepo(t)
				for run := 0; run < 3; run++ {
					mock.ExpectBegin()
					expectUpsertLookup(mock, "", "x@example.com", "", "", "", "")
					mock.ExpectQuery(upsertInsertSQL).WillReturnError(&pq.Error{Code: "23505", Constraint: "contacts_email_key"})
					mock.ExpectRollback()
				}

				_, err := repo.UpsertContact(context.Background(), "ws", &domain.Contact{Email: "x@example.com"}, tc.opts...)
				var conflict *domain.ErrContactIdentityConflict
				if tc.generic {
					require.ErrorIs(t, err, domain.ErrContactUpsertConflict)
					assert.False(t, errors.As(err, &conflict))
				} else {
					require.ErrorAs(t, err, &conflict)
					assert.Equal(t, domain.ContactUpsertLookup{}, conflict.Lookup, "no run could say who holds what")
				}
				assert.NoError(t, mock.ExpectationsWereMet(), "no fourth run")
			})
		}
	})

	t.Run("a unique violation of another constraint is returned, not run again", func(t *testing.T) {
		repo, mock := newUpsertRepo(t)
		mock.ExpectBegin()
		expectUpsertLookup(mock, "", "x@example.com", "", "", "", "")
		mock.ExpectQuery(upsertInsertSQL).WillReturnError(&pq.Error{Code: "23505", Constraint: "contacts_pkey"})
		mock.ExpectRollback()

		_, err := repo.UpsertContact(context.Background(), "ws", &domain.Contact{Email: "x@example.com"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to insert contact")
		assert.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestUpsertContactReturnsDatabaseFailures(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	failure := errors.New("connection reset")
	contact := func() *domain.Contact { return &domain.Contact{Email: "x@example.com"} }

	t.Run("no workspace connection", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		workspaceRepo.EXPECT().GetConnection(gomock.Any(), "ws").Return(nil, failure)
		_, err := NewContactRepository(workspaceRepo).UpsertContact(context.Background(), "ws", contact())
		require.ErrorIs(t, err, failure)
	})

	t.Run("begin", func(t *testing.T) {
		repo, mock := newUpsertRepo(t)
		mock.ExpectBegin().WillReturnError(failure)
		_, err := repo.UpsertContact(context.Background(), "ws", contact())
		require.ErrorIs(t, err, failure)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("lookup", func(t *testing.T) {
		repo, mock := newUpsertRepo(t)
		mock.ExpectBegin()
		mock.ExpectQuery(upsertLookupSQL).WillReturnError(failure)
		mock.ExpectRollback()
		_, err := repo.UpsertContact(context.Background(), "ws", contact())
		require.ErrorIs(t, err, failure)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("lock", func(t *testing.T) {
		repo, mock := newUpsertRepo(t)
		mock.ExpectBegin()
		expectUpsertLookup(mock, "", "x@example.com", "", "", upsertContactA, "")
		mock.ExpectQuery(upsertLockSQL).WillReturnError(failure)
		mock.ExpectRollback()
		_, err := repo.UpsertContact(context.Background(), "ws", contact())
		require.ErrorIs(t, err, failure)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("second lookup", func(t *testing.T) {
		repo, mock := newUpsertRepo(t)
		mock.ExpectBegin()
		expectUpsertLookup(mock, "", "x@example.com", "", "", upsertContactA, "")
		mock.ExpectQuery(upsertLockSQL).WithArgs(upsertContactA).
			WillReturnRows(storedContactRow(upsertContactA, "x@example.com", nil, at))
		mock.ExpectQuery(upsertLookupSQL).WillReturnError(failure)
		mock.ExpectRollback()
		_, err := repo.UpsertContact(context.Background(), "ws", contact())
		require.ErrorIs(t, err, failure)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("update", func(t *testing.T) {
		repo, mock := newUpsertRepo(t)
		mock.ExpectBegin()
		expectUpsertLookup(mock, "", "x@example.com", "", "", upsertContactA, "")
		mock.ExpectQuery(upsertLockSQL).WithArgs(upsertContactA).
			WillReturnRows(storedContactRow(upsertContactA, "x@example.com", nil, at))
		expectUpsertLookup(mock, "", "x@example.com", "", "", upsertContactA, "")
		mock.ExpectExec(upsertUpdateSQL).WillReturnError(failure)
		mock.ExpectRollback()
		_, err := repo.UpsertContact(context.Background(), "ws", contact())
		require.ErrorIs(t, err, failure)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("insert", func(t *testing.T) {
		repo, mock := newUpsertRepo(t)
		mock.ExpectBegin()
		expectUpsertLookup(mock, "", "x@example.com", "", "", "", "")
		mock.ExpectQuery(upsertInsertSQL).WillReturnError(failure)
		mock.ExpectRollback()
		_, err := repo.UpsertContact(context.Background(), "ws", contact())
		require.ErrorIs(t, err, failure)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("commit: the contact carries no id of a write that did not land", func(t *testing.T) {
		repo, mock := newUpsertRepo(t)
		mock.ExpectBegin()
		expectUpsertLookup(mock, "", "x@example.com", "", "", "", "")
		mock.ExpectQuery(upsertInsertSQL).
			WillReturnRows(sqlmock.NewRows([]string{"id", "email"}).AddRow(upsertContactA, "x@example.com"))
		mock.ExpectCommit().WillReturnError(failure)
		c := contact()
		_, err := repo.UpsertContact(context.Background(), "ws", c)
		require.ErrorIs(t, err, failure)
		assert.Empty(t, c.ID)
		assert.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestUpsertContactRefusesACustomJSONItCannotWrite(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	unwritable := func(field int) *domain.Contact {
		contact := &domain.Contact{Email: "x@example.com"}
		value := &domain.NullableJSON{Data: make(chan int)} // a channel has no JSON form
		switch field {
		case 1:
			contact.CustomJSON1 = value
		case 2:
			contact.CustomJSON2 = value
		case 3:
			contact.CustomJSON3 = value
		case 4:
			contact.CustomJSON4 = value
		case 5:
			contact.CustomJSON5 = value
		}
		return contact
	}
	names := []string{"custom_json_1", "custom_json_2", "custom_json_3", "custom_json_4", "custom_json_5"}

	for i, name := range names {
		t.Run("on a creation: "+name, func(t *testing.T) {
			repo, mock := newUpsertRepo(t)
			mock.ExpectBegin()
			expectUpsertLookup(mock, "", "x@example.com", "", "", "", "")
			mock.ExpectRollback()
			_, err := repo.UpsertContact(context.Background(), "ws", unwritable(i+1))
			require.Error(t, err)
			assert.Contains(t, err.Error(), "failed to marshal "+name)
			assert.NoError(t, mock.ExpectationsWereMet(), "nothing was inserted")
		})

		t.Run("on an update: "+name, func(t *testing.T) {
			repo, mock := newUpsertRepo(t)
			mock.ExpectBegin()
			expectUpsertLookup(mock, "", "x@example.com", "", "", upsertContactA, "")
			mock.ExpectQuery(upsertLockSQL).WithArgs(upsertContactA).
				WillReturnRows(storedContactRow(upsertContactA, "x@example.com", nil, at))
			expectUpsertLookup(mock, "", "x@example.com", "", "", upsertContactA, "")
			mock.ExpectRollback()
			_, err := repo.UpsertContact(context.Background(), "ws", unwritable(i+1))
			require.Error(t, err)
			assert.Contains(t, err.Error(), "failed to marshal "+name)
			assert.NoError(t, mock.ExpectationsWereMet(), "nothing was updated")
		})
	}
}

// An update writes every column of the merged contact; the columns are those a contact is
// read with, less the two the database alone writes at creation and the id.
func TestContactUpdateValuesCoverEveryColumnOfAContact(t *testing.T) {
	written := contactUpdateValues(&domain.Contact{}, time.Now())
	var missing []string
	for _, column := range contactColumns {
		switch column {
		case "id", "created_at", "db_created_at":
			continue
		}
		if _, ok := written[column]; !ok {
			missing = append(missing, column)
		}
	}
	assert.Empty(t, missing)
	assert.Len(t, written, len(contactColumns)-3)
}

func TestGetContactByID(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	t.Run("reads the contact, its lists and its segments by the id", func(t *testing.T) {
		repo, mock := newUpsertRepo(t)
		mock.ExpectQuery(`SELECT ` + contactColumnsPattern + ` FROM contacts c WHERE c\.id = \$1`).
			WithArgs(upsertContactA).
			WillReturnRows(storedContactRow(upsertContactA, "a@example.com", nil, at))
		mock.ExpectQuery(`FROM contact_lists cl JOIN lists l ON cl\.list_id = l\.id WHERE cl\.contact_id = \$1`).
			WithArgs(upsertContactA).
			WillReturnRows(sqlmock.NewRows([]string{"list_id", "status", "created_at", "updated_at", "deleted_at", "list_name"}).
				AddRow("news", "active", at, at, nil, "News"))
		mock.ExpectQuery(`FROM contact_segments cs JOIN segments s ON cs\.segment_id = s\.id WHERE cs\.contact_id = \$1`).
			WithArgs(upsertContactA).
			WillReturnRows(sqlmock.NewRows([]string{"segment_id", "version", "matched_at", "computed_at", "segment_name", "segment_color"}).
				AddRow("vip", int64(1), at, at, "VIP", "#fff"))

		contact, err := repo.GetContactByID(context.Background(), "ws", upsertContactA)
		require.NoError(t, err)
		assert.Equal(t, upsertContactA, contact.ID)
		assert.Equal(t, "a@example.com", contact.Email)
		require.Len(t, contact.ContactLists, 1)
		assert.Equal(t, upsertContactA, contact.ContactLists[0].ContactID)
		assert.Equal(t, "a@example.com", contact.ContactLists[0].Email)
		require.Len(t, contact.ContactSegments, 1)
		assert.Equal(t, upsertContactA, contact.ContactSegments[0].ContactID)
		assert.Equal(t, "a@example.com", contact.ContactSegments[0].Email)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("an id nobody has is not found", func(t *testing.T) {
		repo, mock := newUpsertRepo(t)
		mock.ExpectQuery(`FROM contacts c WHERE c\.id = \$1`).WithArgs(upsertContactA).
			WillReturnRows(sqlmock.NewRows(contactColumns))
		_, err := repo.GetContactByID(context.Background(), "ws", upsertContactA)
		require.ErrorIs(t, err, domain.ErrContactNotFound)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("an id that is not a UUID is not found, without a query", func(t *testing.T) {
		repo, mock := newUpsertRepo(t)
		for _, id := range []string{"", "42", "a@example.com", "0190a1b2000070008000000000000001"} {
			_, err := repo.GetContactByID(context.Background(), "ws", id)
			require.ErrorIs(t, err, domain.ErrContactNotFound, id)
		}
		assert.NoError(t, mock.ExpectationsWereMet())
	})
}

// A caller that writes other rows with the contact runs the rule in its own transaction:
// nothing is begun, committed or run again for it.
func TestUpsertContactInTxRunsOneAttemptInTheTransactionOfTheCaller(t *testing.T) {
	begin := func(t *testing.T) (*sql.Tx, sqlmock.Sqlmock) {
		t.Helper()
		db, mock, cleanup := testutil.SetupMockDB(t)
		t.Cleanup(cleanup)
		mock.ExpectBegin()
		tx, err := db.BeginTx(context.Background(), nil)
		require.NoError(t, err)
		return tx, mock
	}
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	t.Run("a creation gives the id of the new contact and leaves the transaction open", func(t *testing.T) {
		tx, mock := begin(t)
		contact := &domain.Contact{Email: "new@example.com"}
		expectUpsertLookup(mock, "", "new@example.com", "", "", "", "")
		mock.ExpectQuery(upsertInsertSQL).
			WillReturnRows(sqlmock.NewRows([]string{"id", "email"}).AddRow(upsertContactA, "new@example.com"))

		isNew, err := UpsertContactInTx(context.Background(), tx, contact)
		require.NoError(t, err)
		assert.True(t, isNew)
		assert.Equal(t, upsertContactA, contact.ID)
		assert.NoError(t, mock.ExpectationsWereMet(), "no commit: the transaction is the caller's")
	})

	t.Run("an update gives the id of the contact it holds locked", func(t *testing.T) {
		tx, mock := begin(t)
		contact := &domain.Contact{ExternalID: &domain.NullableString{String: "ext-1"}, Email: "moved@example.com"}
		expectUpsertLookup(mock, "", "moved@example.com", "ext-1", "", "", upsertContactA)
		mock.ExpectQuery(upsertLockSQL).WithArgs(upsertContactA).
			WillReturnRows(storedContactRow(upsertContactA, "old@example.com", "ext-1", at))
		expectUpsertLookup(mock, "", "moved@example.com", "ext-1", "", "", upsertContactA)
		mock.ExpectExec(upsertUpdateSQL).WillReturnResult(sqlmock.NewResult(0, 1))

		isNew, err := UpsertContactInTx(context.Background(), tx, contact)
		require.NoError(t, err)
		assert.False(t, isNew)
		assert.Equal(t, upsertContactA, contact.ID)
		assert.Equal(t, "moved@example.com", contact.Email)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("a contact that changed under the lookup is reported, not run again", func(t *testing.T) {
		tx, mock := begin(t)
		contact := &domain.Contact{Email: "known@example.com"}
		expectUpsertLookup(mock, "", "known@example.com", "", "", upsertContactA, "")
		mock.ExpectQuery(upsertLockSQL).WithArgs(upsertContactA).
			WillReturnRows(storedContactRow(upsertContactA, "renamed@example.com", nil, at))
		expectUpsertLookup(mock, "", "known@example.com", "", "", "", "")

		_, err := UpsertContactInTx(context.Background(), tx, contact)
		require.ErrorIs(t, err, domain.ErrContactUpsertRetry)
		assert.NotErrorIs(t, err, domain.ErrContactUpsertUniqueViolation, "the transaction is still usable")
		assert.Empty(t, contact.ID)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("an email taken first is a retry that says the transaction is aborted", func(t *testing.T) {
		tx, mock := begin(t)
		contact := &domain.Contact{Email: "new@example.com"}
		expectUpsertLookup(mock, "", "new@example.com", "", "", "", "")
		mock.ExpectQuery(upsertInsertSQL).
			WillReturnError(&pq.Error{Code: "23505", Constraint: "contacts_email_key"})

		_, err := UpsertContactInTx(context.Background(), tx, contact)
		require.ErrorIs(t, err, domain.ErrContactUpsertUniqueViolation)
		assert.ErrorIs(t, err, domain.ErrContactUpsertRetry)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("the refusals of the rule come back as they are", func(t *testing.T) {
		tx, mock := begin(t)
		expectUpsertLookup(mock, upsertContactA, "", "", "", "", "")
		_, err := UpsertContactInTx(context.Background(), tx, &domain.Contact{ID: upsertContactA})
		require.ErrorIs(t, err, domain.ErrContactNotFound)

		expectUpsertLookup(mock, "", "a@example.com", "ext-b", "", upsertContactA, upsertContactB)
		_, err = UpsertContactInTx(context.Background(), tx,
			&domain.Contact{Email: "a@example.com", ExternalID: &domain.NullableString{String: "ext-b"}})
		var conflict *domain.ErrContactIdentityConflict
		require.ErrorAs(t, err, &conflict)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("a caller limited to the email has its other identifiers dropped", func(t *testing.T) {
		tx, mock := begin(t)
		contact := &domain.Contact{ID: upsertContactB, Email: "new@example.com", ExternalID: &domain.NullableString{String: "ext-1"}}
		expectUpsertLookup(mock, "", "new@example.com", "", "", "", "")
		mock.ExpectQuery(upsertInsertSQL).
			WillReturnRows(sqlmock.NewRows([]string{"id", "email"}).AddRow(upsertContactA, "new@example.com"))

		_, err := UpsertContactInTx(context.Background(), tx, contact, domain.ContactUpsertEmailOnly())
		require.NoError(t, err)
		assert.Equal(t, upsertContactA, contact.ID)
		assert.Nil(t, contact.ExternalID)
		assert.NoError(t, mock.ExpectationsWereMet())
	})
}
