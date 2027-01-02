package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	"github.com/golang/mock/gomock"
	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// contactListTestID is the id of the contact the rows of these tests belong to.
const contactListTestID = "0190a1b2-0000-7000-8000-00000000000c"

func setupContactListTest(t *testing.T) (*mocks.MockWorkspaceRepository, *contactListRepository, sqlmock.Sqlmock, *sql.DB, func()) {
	ctrl := gomock.NewController(t)
	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)

	// Create a real DB connection with sqlmock
	db, mock, err := sqlmock.New()
	require.NoError(t, err)

	repo := NewContactListRepository(mockWorkspaceRepo)

	// Set up cleanup function
	cleanup := func() {
		_ = db.Close()
		ctrl.Finish()
	}

	return mockWorkspaceRepo, repo.(*contactListRepository), mock, db, cleanup
}

func TestContactListRepository_AddContactToList(t *testing.T) {
	mockWorkspaceRepo, repo, mock, db, cleanup := setupContactListTest(t)
	defer cleanup()

	ctx := context.Background()
	workspaceID := "workspace123"
	contactList := &domain.ContactList{
		Email:  "test@example.com",
		ListID: "list123",
		Status: domain.ContactListStatusActive,
	}

	t.Run("successful add", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		// The contact that holds the email gets the row. An unsubscribed row is kept, like a
		// bounced or complained one.
		mock.ExpectQuery(`(?s)WITH target AS \(\s+SELECT c\.id, c\.email FROM contacts c WHERE c\.email = \$1 FOR KEY SHARE\s+\).*INSERT INTO contact_lists \(contact_id, list_id, status, created_at, updated_at, deleted_at\)\s+SELECT target\.id, .* FROM target\s+ON CONFLICT \(contact_id, list_id\) DO UPDATE.*WHERE contact_lists.status NOT IN \('unsubscribed', 'bounced', 'complained'\)`).
			WithArgs(contactList.Email, contactList.ListID, contactList.Status, sqlmock.AnyArg(), sqlmock.AnyArg()).
			WillReturnRows(sqlmock.NewRows([]string{"id", "email", "written"}).AddRow(contactListTestID, "test@example.com", 1))

		err := repo.AddContactToList(ctx, workspaceID, contactList)
		require.NoError(t, err)
		assert.Equal(t, contactListTestID, contactList.ContactID, "the row carries the contact it was written for")
		contactList.ContactID = ""
	})

	t.Run("a row that names its contact by id is written for that contact", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().GetConnection(ctx, workspaceID).Return(db, nil)

		byID := &domain.ContactList{ContactID: contactListTestID, Email: "stale@example.com", ListID: "list123", Status: domain.ContactListStatusActive}
		mock.ExpectQuery(`(?s)WITH target AS \(\s+SELECT c\.id, c\.email FROM contacts c WHERE c\.id = \$1::uuid FOR KEY SHARE\s+\)`).
			WithArgs(contactListTestID, "list123", domain.ContactListStatusActive, sqlmock.AnyArg(), sqlmock.AnyArg()).
			WillReturnRows(sqlmock.NewRows([]string{"id", "email", "written"}).AddRow(contactListTestID, "current@example.com", 1))

		require.NoError(t, repo.AddContactToList(ctx, workspaceID, byID))
		assert.Equal(t, "current@example.com", byID.Email, "the email is the one the contact holds")
	})

	t.Run("nobody designated: no row, and the caller is told", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().GetConnection(ctx, workspaceID).Return(db, nil)
		mock.ExpectQuery(`WITH target AS`).
			WillReturnRows(sqlmock.NewRows([]string{"id", "email", "written"}))

		err := repo.AddContactToList(ctx, workspaceID, contactList)
		require.ErrorIs(t, err, domain.ErrContactNotFound)
	})

	t.Run("workspace connection error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(nil, errors.New("connection error"))

		err := repo.AddContactToList(ctx, workspaceID, contactList)
		require.Error(t, err)
		require.Contains(t, err.Error(), "failed to get workspace connection")
	})

	t.Run("execution error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		mock.ExpectQuery(`INSERT INTO contact_lists`).
			WithArgs(contactList.Email, contactList.ListID, contactList.Status, sqlmock.AnyArg(), sqlmock.AnyArg()).
			WillReturnError(errors.New("execution error"))

		err := repo.AddContactToList(ctx, workspaceID, contactList)
		require.Error(t, err)
		require.Contains(t, err.Error(), "failed to add contact to list")
	})
}

func TestContactListRepository_GetContactListByIDs(t *testing.T) {
	mockWorkspaceRepo, repo, mock, db, cleanup := setupContactListTest(t)
	defer cleanup()

	ctx := context.Background()
	workspaceID := "workspace123"
	email := "test@example.com"
	listID := "list123"

	t.Run("successful retrieval", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		rows := sqlmock.NewRows([]string{"contact_id", "email", "list_id", "status", "created_at", "updated_at", "deleted_at"}).
			AddRow(contactListTestID, email, listID, domain.ContactListStatusActive, time.Now(), time.Now(), nil)

		mock.ExpectQuery(`SELECT cl\.contact_id::text, c\.email, cl\.list_id, cl\.status, cl\.created_at, cl\.updated_at, cl\.deleted_at`).
			WithArgs(email, listID).
			WillReturnRows(rows)

		result, err := repo.GetContactListByIDs(ctx, workspaceID, email, listID)
		require.NoError(t, err)
		require.NotNil(t, result)
		require.Equal(t, email, result.Email)
		require.Equal(t, listID, result.ListID)
	})

	t.Run("not found", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		mock.ExpectQuery(`SELECT cl\.contact_id::text, c\.email, cl\.list_id, cl\.status, cl\.created_at, cl\.updated_at, cl\.deleted_at`).
			WithArgs(email, listID).
			WillReturnError(sql.ErrNoRows)

		result, err := repo.GetContactListByIDs(ctx, workspaceID, email, listID)
		require.Error(t, err)
		require.IsType(t, &domain.ErrContactListNotFound{}, err)
		require.Nil(t, result)
	})

	t.Run("workspace connection error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(nil, errors.New("connection error"))

		result, err := repo.GetContactListByIDs(ctx, workspaceID, email, listID)
		require.Error(t, err)
		require.Contains(t, err.Error(), "failed to get workspace connection")
		require.Nil(t, result)
	})

	t.Run("scan error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		rows := sqlmock.NewRows([]string{"contact_id", "email", "list_id", "status", "created_at", "updated_at", "deleted_at"}).
			AddRow(nil, nil, nil, nil, nil, nil, nil) // Invalid data to cause scan error

		mock.ExpectQuery(`SELECT cl\.contact_id::text, c\.email, cl\.list_id, cl\.status, cl\.created_at, cl\.updated_at, cl\.deleted_at`).
			WithArgs(email, listID).
			WillReturnRows(rows)

		result, err := repo.GetContactListByIDs(ctx, workspaceID, email, listID)
		require.Error(t, err)
		require.Contains(t, err.Error(), "failed to get contact list")
		require.Nil(t, result)
	})
}

// GetContactListIncludingRemoved reads the row whatever deleted_at says: removing a
// contact from a list ends their membership, not the unsubscribe, bounce or complaint
// recorded on it, which the automation email gate and the unsubscribe must still see.
func TestContactListRepository_GetOptOutsRestoredOnInsert(t *testing.T) {
	mockWorkspaceRepo, repo, mock, db, cleanup := setupContactListTest(t)
	defer cleanup()

	ctx := context.Background()
	workspaceID := "workspace123"
	email := "back@example.com"
	listIDs := []string{"news", "offers"}
	// The parts that make it what the restore trigger would insert: the address hashed in
	// SQL, lists that still exist, and nothing while the address is a contact
	query := `FROM contact_opt_out_hashes o JOIN lists l ON l.id = o.list_id AND l.deleted_at IS NULL ` +
		`WHERE o.email_hash = contact_opt_out_hash\(\$1\) AND o.list_id = ANY\(\$2::text\[\]\) ` +
		`AND NOT EXISTS \(SELECT 1 FROM contacts c WHERE c.email = \$1\)`

	t.Run("the stored opt-outs come back as rows, removed ones with their removal", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().GetConnection(ctx, workspaceID).Return(db, nil)
		mock.ExpectQuery(query).
			WithArgs(email, sqlmock.AnyArg()).
			WillReturnRows(sqlmock.NewRows([]string{"list_id", "status", "removed"}).
				AddRow("news", "unsubscribed", false).
				AddRow("offers", "complained", true))

		rows, err := repo.GetOptOutsRestoredOnInsert(ctx, workspaceID, email, listIDs)
		require.NoError(t, err)
		require.Len(t, rows, 2)
		assert.Equal(t, email, rows[0].Email)
		assert.Equal(t, "news", rows[0].ListID)
		assert.Equal(t, domain.ContactListStatusUnsubscribed, rows[0].Status)
		assert.Nil(t, rows[0].DeletedAt)
		assert.Equal(t, "offers", rows[1].ListID)
		assert.Equal(t, domain.ContactListStatusComplained, rows[1].Status)
		assert.NotNil(t, rows[1].DeletedAt)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("no list asks nothing", func(t *testing.T) {
		rows, err := repo.GetOptOutsRestoredOnInsert(ctx, workspaceID, email, nil)
		require.NoError(t, err)
		assert.Empty(t, rows)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("query error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().GetConnection(ctx, workspaceID).Return(db, nil)
		mock.ExpectQuery(query).WithArgs(email, sqlmock.AnyArg()).WillReturnError(errors.New("connection reset"))

		rows, err := repo.GetOptOutsRestoredOnInsert(ctx, workspaceID, email, listIDs)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "connection reset")
		assert.Nil(t, rows)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("workspace connection error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().GetConnection(ctx, workspaceID).Return(nil, errors.New("connection error"))

		rows, err := repo.GetOptOutsRestoredOnInsert(ctx, workspaceID, email, listIDs)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to get workspace connection")
		assert.Nil(t, rows)
	})
}

func TestContactListRepository_GetContactListIncludingRemoved(t *testing.T) {
	mockWorkspaceRepo, repo, mock, db, cleanup := setupContactListTest(t)
	defer cleanup()

	ctx := context.Background()
	workspaceID := "workspace123"
	email := "test@example.com"
	listID := "list123"
	// Anchored, so a deleted_at filter added to the query fails the test
	query := `^SELECT cl\.contact_id::text, c\.email, cl\.list_id, cl\.status, cl\.created_at, cl\.updated_at, cl\.deleted_at FROM contact_lists cl JOIN contacts c ON c\.id = cl\.contact_id WHERE c\.email = \$1 AND cl\.list_id = \$2$`

	t.Run("a removed row is returned with its removal", func(t *testing.T) {
		removedAt := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
		mockWorkspaceRepo.EXPECT().GetConnection(ctx, workspaceID).Return(db, nil)
		mock.ExpectQuery(query).
			WithArgs(email, listID).
			WillReturnRows(sqlmock.NewRows([]string{"contact_id", "email", "list_id", "status", "created_at", "updated_at", "deleted_at"}).
				AddRow(contactListTestID, email, listID, domain.ContactListStatusComplained, time.Now(), time.Now(), removedAt))

		result, err := repo.GetContactListIncludingRemoved(ctx, workspaceID, email, listID)
		require.NoError(t, err)
		require.NotNil(t, result)
		assert.Equal(t, email, result.Email)
		assert.Equal(t, listID, result.ListID)
		assert.Equal(t, domain.ContactListStatusComplained, result.Status)
		require.NotNil(t, result.DeletedAt)
		assert.True(t, removedAt.Equal(*result.DeletedAt))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("a row on the list is returned without one", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().GetConnection(ctx, workspaceID).Return(db, nil)
		mock.ExpectQuery(query).
			WithArgs(email, listID).
			WillReturnRows(sqlmock.NewRows([]string{"contact_id", "email", "list_id", "status", "created_at", "updated_at", "deleted_at"}).
				AddRow(contactListTestID, email, listID, domain.ContactListStatusActive, time.Now(), time.Now(), nil))

		result, err := repo.GetContactListIncludingRemoved(ctx, workspaceID, email, listID)
		require.NoError(t, err)
		require.NotNil(t, result)
		assert.Equal(t, domain.ContactListStatusActive, result.Status)
		assert.Nil(t, result.DeletedAt)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("no row", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().GetConnection(ctx, workspaceID).Return(db, nil)
		mock.ExpectQuery(query).WithArgs(email, listID).WillReturnError(sql.ErrNoRows)

		result, err := repo.GetContactListIncludingRemoved(ctx, workspaceID, email, listID)
		require.Error(t, err)
		assert.IsType(t, &domain.ErrContactListNotFound{}, err)
		assert.Nil(t, result)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("query error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().GetConnection(ctx, workspaceID).Return(db, nil)
		mock.ExpectQuery(query).WithArgs(email, listID).WillReturnError(errors.New("connection reset"))

		result, err := repo.GetContactListIncludingRemoved(ctx, workspaceID, email, listID)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to get contact list")
		assert.Contains(t, err.Error(), "connection reset")
		assert.Nil(t, result)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("workspace connection error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().GetConnection(ctx, workspaceID).Return(nil, errors.New("connection error"))

		result, err := repo.GetContactListIncludingRemoved(ctx, workspaceID, email, listID)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to get workspace connection")
		assert.Nil(t, result)
	})
}

func TestContactListRepository_GetContactsByListID(t *testing.T) {
	mockWorkspaceRepo, repo, mock, db, cleanup := setupContactListTest(t)
	defer cleanup()

	ctx := context.Background()
	workspaceID := "workspace123"
	listID := "list123"

	t.Run("successful retrieval", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		rows := sqlmock.NewRows([]string{"contact_id", "email", "list_id", "status", "created_at", "updated_at", "deleted_at"}).
			AddRow(contactListTestID, "test@example.com", listID, domain.ContactListStatusActive, time.Now(), time.Now(), nil)

		mock.ExpectQuery(`SELECT cl\.contact_id::text, c\.email, cl\.list_id, cl\.status, cl\.created_at, cl\.updated_at, cl\.deleted_at`).
			WithArgs(listID).
			WillReturnRows(rows)

		results, err := repo.GetContactsByListID(ctx, workspaceID, listID)
		require.NoError(t, err)
		require.Len(t, results, 1)
		require.Equal(t, listID, results[0].ListID)
	})

	t.Run("query error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		mock.ExpectQuery(`SELECT cl\.contact_id::text, c\.email, cl\.list_id, cl\.status, cl\.created_at, cl\.updated_at, cl\.deleted_at`).
			WithArgs(listID).
			WillReturnError(errors.New("query error"))

		results, err := repo.GetContactsByListID(ctx, workspaceID, listID)
		require.Error(t, err)
		require.Contains(t, err.Error(), "failed to get contacts for list")
		require.Nil(t, results)
	})

	t.Run("workspace connection error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(nil, errors.New("connection error"))

		results, err := repo.GetContactsByListID(ctx, workspaceID, listID)
		require.Error(t, err)
		require.Contains(t, err.Error(), "failed to get workspace connection")
		require.Nil(t, results)
	})

	t.Run("empty result set", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		rows := sqlmock.NewRows([]string{"contact_id", "email", "list_id", "status", "created_at", "updated_at", "deleted_at"})

		mock.ExpectQuery(`SELECT cl\.contact_id::text, c\.email, cl\.list_id, cl\.status, cl\.created_at, cl\.updated_at, cl\.deleted_at`).
			WithArgs(listID).
			WillReturnRows(rows)

		results, err := repo.GetContactsByListID(ctx, workspaceID, listID)
		require.NoError(t, err)
		require.Empty(t, results)
	})

	t.Run("scan error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		rows := sqlmock.NewRows([]string{"contact_id", "email", "list_id", "status", "created_at", "updated_at", "deleted_at"}).
			AddRow(nil, nil, nil, nil, nil, nil, nil) // Invalid data to cause scan error

		mock.ExpectQuery(`SELECT cl\.contact_id::text, c\.email, cl\.list_id, cl\.status, cl\.created_at, cl\.updated_at, cl\.deleted_at`).
			WithArgs(listID).
			WillReturnRows(rows)

		results, err := repo.GetContactsByListID(ctx, workspaceID, listID)
		require.Error(t, err)
		require.Contains(t, err.Error(), "failed to scan contact list")
		require.Nil(t, results)
	})
}

func TestContactListRepository_GetListsByEmail(t *testing.T) {
	mockWorkspaceRepo, repo, mock, db, cleanup := setupContactListTest(t)
	defer cleanup()

	ctx := context.Background()
	workspaceID := "workspace123"
	email := "test@example.com"

	t.Run("successful retrieval", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		rows := sqlmock.NewRows([]string{"contact_id", "email", "list_id", "status", "created_at", "updated_at", "deleted_at"}).
			AddRow(contactListTestID, email, "list123", domain.ContactListStatusActive, time.Now(), time.Now(), nil)

		mock.ExpectQuery(`SELECT cl\.contact_id::text, c\.email, cl\.list_id, cl\.status, cl\.created_at, cl\.updated_at, cl\.deleted_at`).
			WithArgs(email).
			WillReturnRows(rows)

		results, err := repo.GetListsByEmail(ctx, workspaceID, email)
		require.NoError(t, err)
		require.Len(t, results, 1)
		require.Equal(t, email, results[0].Email)
	})

	t.Run("query error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		mock.ExpectQuery(`SELECT cl\.contact_id::text, c\.email, cl\.list_id, cl\.status, cl\.created_at, cl\.updated_at, cl\.deleted_at`).
			WithArgs(email).
			WillReturnError(errors.New("query error"))

		results, err := repo.GetListsByEmail(ctx, workspaceID, email)
		require.Error(t, err)
		require.Contains(t, err.Error(), "failed to get lists for contact")
		require.Nil(t, results)
	})

	t.Run("workspace connection error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(nil, errors.New("connection error"))

		results, err := repo.GetListsByEmail(ctx, workspaceID, email)
		require.Error(t, err)
		require.Contains(t, err.Error(), "failed to get workspace connection")
		require.Nil(t, results)
	})

	t.Run("empty result set", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		rows := sqlmock.NewRows([]string{"contact_id", "email", "list_id", "status", "created_at", "updated_at", "deleted_at"})

		mock.ExpectQuery(`SELECT cl\.contact_id::text, c\.email, cl\.list_id, cl\.status, cl\.created_at, cl\.updated_at, cl\.deleted_at`).
			WithArgs(email).
			WillReturnRows(rows)

		results, err := repo.GetListsByEmail(ctx, workspaceID, email)
		require.NoError(t, err)
		require.Empty(t, results)
	})

	t.Run("scan error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		rows := sqlmock.NewRows([]string{"contact_id", "email", "list_id", "status", "created_at", "updated_at", "deleted_at"}).
			AddRow(nil, nil, nil, nil, nil, nil, nil) // Invalid data to cause scan error

		mock.ExpectQuery(`SELECT cl\.contact_id::text, c\.email, cl\.list_id, cl\.status, cl\.created_at, cl\.updated_at, cl\.deleted_at`).
			WithArgs(email).
			WillReturnRows(rows)

		results, err := repo.GetListsByEmail(ctx, workspaceID, email)
		require.Error(t, err)
		require.Contains(t, err.Error(), "failed to scan contact list")
		require.Nil(t, results)
	})
}

func TestContactListRepository_UpdateContactListStatus(t *testing.T) {
	mockWorkspaceRepo, repo, mock, db, cleanup := setupContactListTest(t)
	defer cleanup()

	ctx := context.Background()
	workspaceID := "workspace123"
	email := "test@example.com"
	listID := "list123"
	status := domain.ContactListStatusActive

	t.Run("successful update", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		mock.ExpectExec(`UPDATE contact_lists`).
			WithArgs(status, sqlmock.AnyArg(), email, listID).
			WillReturnResult(sqlmock.NewResult(0, 1))

		err := repo.UpdateContactListStatus(ctx, workspaceID, email, listID, status)
		require.NoError(t, err)
	})

	t.Run("not found", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		mock.ExpectExec(`UPDATE contact_lists`).
			WithArgs(status, sqlmock.AnyArg(), email, listID).
			WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(`SELECT status FROM contact_lists WHERE contact_id = \(SELECT designated\.id FROM contacts designated WHERE designated\.email = \$1\) AND list_id = \$2`).
			WithArgs(email, listID).
			WillReturnError(sql.ErrNoRows)

		err := repo.UpdateContactListStatus(ctx, workspaceID, email, listID, status)
		require.Error(t, err)
		require.IsType(t, &domain.ErrContactListNotFound{}, err)
	})

	// The guard is in the statement, so a row opted out after the service's read
	// still keeps its opt-out, and the caller is told which one.
	t.Run("an opted-out row the guard kept is reported", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		mock.ExpectExec(`(?s)UPDATE contact_lists.*status NOT IN \('unsubscribed', 'bounced', 'complained'\).*status = 'unsubscribed' AND \$1 IN \('bounced', 'complained'\).*status = 'bounced' AND \$1 = 'complained'`).
			WithArgs(status, sqlmock.AnyArg(), email, listID).
			WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(`SELECT status FROM contact_lists`).
			WithArgs(email, listID).
			WillReturnRows(sqlmock.NewRows([]string{"status"}).AddRow("unsubscribed"))

		err := repo.UpdateContactListStatus(ctx, workspaceID, email, listID, status)
		var optedOut *domain.ErrContactListOptedOut
		require.ErrorAs(t, err, &optedOut)
		assert.Equal(t, domain.ContactListStatusUnsubscribed, optedOut.Status)
	})

	t.Run("a row changed to a subscription meanwhile is no refusal", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		mock.ExpectExec(`UPDATE contact_lists`).
			WithArgs(status, sqlmock.AnyArg(), email, listID).
			WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(`SELECT status FROM contact_lists`).
			WithArgs(email, listID).
			WillReturnRows(sqlmock.NewRows([]string{"status"}).AddRow("active"))

		err := repo.UpdateContactListStatus(ctx, workspaceID, email, listID, status)
		require.Error(t, err)
		var optedOut *domain.ErrContactListOptedOut
		assert.False(t, errors.As(err, &optedOut))
		assert.Contains(t, err.Error(), "changed concurrently")
	})

	t.Run("workspace connection error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(nil, errors.New("connection error"))

		err := repo.UpdateContactListStatus(ctx, workspaceID, email, listID, status)
		require.Error(t, err)
		require.Contains(t, err.Error(), "failed to get workspace connection")
	})

	t.Run("execution error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		mock.ExpectExec(`UPDATE contact_lists`).
			WithArgs(status, sqlmock.AnyArg(), email, listID).
			WillReturnError(errors.New("execution error"))

		err := repo.UpdateContactListStatus(ctx, workspaceID, email, listID, status)
		require.Error(t, err)
		require.Contains(t, err.Error(), "failed to update contact list status")
	})

	t.Run("rows affected error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		mock.ExpectExec(`UPDATE contact_lists`).
			WithArgs(status, sqlmock.AnyArg(), email, listID).
			WillReturnResult(sqlmock.NewErrorResult(errors.New("rows affected error")))

		err := repo.UpdateContactListStatus(ctx, workspaceID, email, listID, status)
		require.Error(t, err)
		require.Contains(t, err.Error(), "failed to get affected rows")
	})
}

func TestContactListRepository_RemoveContactFromList(t *testing.T) {
	mockWorkspaceRepo, repo, mock, db, cleanup := setupContactListTest(t)
	defer cleanup()

	ctx := context.Background()
	workspaceID := "workspace123"
	email := "test@example.com"
	listID := "list123"

	t.Run("successful removal", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		mock.ExpectExec(`UPDATE contact_lists SET deleted_at = \$1 WHERE contact_id = \(SELECT designated\.id FROM contacts designated WHERE designated\.email = \$2 FOR KEY SHARE\) AND list_id = \$3`).
			WithArgs(sqlmock.AnyArg(), email, listID).
			WillReturnResult(sqlmock.NewResult(1, 1))

		err := repo.RemoveContactFromList(ctx, workspaceID, email, listID)
		require.NoError(t, err)
	})

	t.Run("not found", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		mock.ExpectExec(`UPDATE contact_lists SET deleted_at = \$1 WHERE contact_id = \(SELECT designated\.id FROM contacts designated WHERE designated\.email = \$2 FOR KEY SHARE\) AND list_id = \$3`).
			WithArgs(sqlmock.AnyArg(), email, listID).
			WillReturnResult(sqlmock.NewResult(0, 0))

		err := repo.RemoveContactFromList(ctx, workspaceID, email, listID)
		require.Error(t, err)
		require.IsType(t, &domain.ErrContactListNotFound{}, err)
	})

	t.Run("workspace connection error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(nil, errors.New("connection error"))

		err := repo.RemoveContactFromList(ctx, workspaceID, email, listID)
		require.Error(t, err)
		require.Contains(t, err.Error(), "failed to get workspace connection")
	})

	t.Run("execution error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		mock.ExpectExec(`UPDATE contact_lists SET deleted_at = \$1 WHERE contact_id = \(SELECT designated\.id FROM contacts designated WHERE designated\.email = \$2 FOR KEY SHARE\) AND list_id = \$3`).
			WithArgs(sqlmock.AnyArg(), email, listID).
			WillReturnError(errors.New("execution error"))

		err := repo.RemoveContactFromList(ctx, workspaceID, email, listID)
		require.Error(t, err)
		require.Contains(t, err.Error(), "failed to remove contact from list")
	})

	t.Run("rows affected error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		result := sqlmock.NewErrorResult(errors.New("rows affected error"))
		mock.ExpectExec(`UPDATE contact_lists SET deleted_at = \$1 WHERE contact_id = \(SELECT designated\.id FROM contacts designated WHERE designated\.email = \$2 FOR KEY SHARE\) AND list_id = \$3`).
			WithArgs(sqlmock.AnyArg(), email, listID).
			WillReturnResult(result)

		err := repo.RemoveContactFromList(ctx, workspaceID, email, listID)
		require.Error(t, err)
		require.Contains(t, err.Error(), "failed to get affected rows")
	})
}

func TestContactListRepository_DeleteForEmail(t *testing.T) {
	mockWorkspaceRepo, repo, mock, db, cleanup := setupContactListTest(t)
	defer cleanup()

	ctx := context.Background()
	workspaceID := "workspace123"
	email := "test@example.com"

	t.Run("successful deletion", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		mock.ExpectExec(`DELETE FROM contact_lists WHERE contact_id = \(SELECT designated\.id FROM contacts designated WHERE designated\.email = \$1 FOR KEY SHARE\)`).
			WithArgs(email).
			WillReturnResult(sqlmock.NewResult(0, 2))

		err := repo.DeleteForEmail(ctx, workspaceID, email)
		require.NoError(t, err)
	})

	t.Run("successful deletion with no rows affected", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		mock.ExpectExec(`DELETE FROM contact_lists WHERE contact_id = \(SELECT designated\.id FROM contacts designated WHERE designated\.email = \$1 FOR KEY SHARE\)`).
			WithArgs(email).
			WillReturnResult(sqlmock.NewResult(0, 0))

		err := repo.DeleteForEmail(ctx, workspaceID, email)
		require.NoError(t, err)
	})

	t.Run("workspace connection error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(nil, errors.New("connection error"))

		err := repo.DeleteForEmail(ctx, workspaceID, email)
		require.Error(t, err)
		require.Contains(t, err.Error(), "failed to get workspace connection")
	})

	t.Run("execution error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		mock.ExpectExec(`DELETE FROM contact_lists WHERE contact_id = \(SELECT designated\.id FROM contacts designated WHERE designated\.email = \$1 FOR KEY SHARE\)`).
			WithArgs(email).
			WillReturnError(errors.New("execution error"))

		err := repo.DeleteForEmail(ctx, workspaceID, email)
		require.Error(t, err)
		require.Contains(t, err.Error(), "failed to delete contact list relationships")
	})

	t.Run("rows affected error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		mock.ExpectExec(`DELETE FROM contact_lists WHERE contact_id = \(SELECT designated\.id FROM contacts designated WHERE designated\.email = \$1 FOR KEY SHARE\)`).
			WithArgs(email).
			WillReturnResult(sqlmock.NewErrorResult(errors.New("rows affected error")))

		err := repo.DeleteForEmail(ctx, workspaceID, email)
		require.Error(t, err)
		require.Contains(t, err.Error(), "failed to get affected rows")
	})
}

func TestContactListRepository_BulkAddContactsToLists(t *testing.T) {
	// Test contactListRepository.BulkAddContactsToLists - this was at 0% coverage
	mockWorkspaceRepo, repo, mock, db, cleanup := setupContactListTest(t)
	defer cleanup()

	ctx := context.Background()
	workspaceID := "workspace123"
	emails := []string{"0190a1b2-0000-7000-8000-000000000001", "0190a1b2-0000-7000-8000-000000000002"}
	listIDs := []string{"list1", "list2"}
	status := domain.ContactListStatusActive

	t.Run("Success - Bulk add", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		// One statement writes the cross-product of the contacts that exist and the lists,
		// in the order of the contact ids, and keeps an opted-out row.
		mock.ExpectExec(`(?s)INSERT INTO contact_lists \(contact_id, list_id, status, created_at, updated_at, deleted_at\)\s+SELECT c\.id, l\.list_id, .*FROM contacts c CROSS JOIN unnest\(\$2::text\[\]\) AS l\(list_id\)\s+WHERE c\.id = ANY\(\$1::uuid\[\]\)\s+ORDER BY c\.id, l\.list_id\s+FOR KEY SHARE OF c\s+ON CONFLICT \(contact_id, list_id\) DO UPDATE.*WHERE contact_lists.status NOT IN \('unsubscribed', 'bounced', 'complained'\)`).
			WithArgs(pq.Array(emails), pq.Array(listIDs), status, sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(4, 4))

		err := repo.BulkAddContactsToLists(ctx, workspaceID, emails, listIDs, status)
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("more rows than one statement may write are written in batches", func(t *testing.T) {
		many := make([]string, domain.BulkListAssignMaxRows/len(listIDs)+1)
		for i := range many {
			many[i] = fmt.Sprintf("0190a1b2-0000-7000-8000-%012d", i)
		}
		mockWorkspaceRepo.EXPECT().GetConnection(ctx, workspaceID).Return(db, nil)
		mock.ExpectExec(`INSERT INTO contact_lists`).
			WithArgs(pq.Array(many[:len(many)-1]), pq.Array(listIDs), status, sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec(`INSERT INTO contact_lists`).
			WithArgs(pq.Array(many[len(many)-1:]), pq.Array(listIDs), status, sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(0, 0))

		require.NoError(t, repo.BulkAddContactsToLists(ctx, workspaceID, many, listIDs, status))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("Success - Empty emails", func(t *testing.T) {
		err := repo.BulkAddContactsToLists(ctx, workspaceID, []string{}, listIDs, status)
		require.NoError(t, err)
	})

	t.Run("Success - Empty listIDs", func(t *testing.T) {
		err := repo.BulkAddContactsToLists(ctx, workspaceID, emails, []string{}, status)
		require.NoError(t, err)
	})

	t.Run("Error - Connection error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(nil, errors.New("connection error"))

		err := repo.BulkAddContactsToLists(ctx, workspaceID, emails, listIDs, status)
		require.Error(t, err)
		require.Contains(t, err.Error(), "failed to get workspace connection")
	})

	t.Run("Error - Execution error", func(t *testing.T) {
		mockWorkspaceRepo.EXPECT().
			GetConnection(ctx, workspaceID).
			Return(db, nil)

		mock.ExpectExec(`INSERT INTO contact_lists`).
			WillReturnError(errors.New("execution error"))

		err := repo.BulkAddContactsToLists(ctx, workspaceID, emails, listIDs, status)
		require.Error(t, err)
		require.Contains(t, err.Error(), "failed to bulk add contacts to lists")
	})
}
