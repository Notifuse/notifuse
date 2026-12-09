package repository

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	"github.com/Notifuse/notifuse/internal/repository/testutil"
)

func newLinkReadRepo(t *testing.T) (*contactCompanyRepository, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, cleanup := testutil.SetupMockDB(t)
	t.Cleanup(cleanup)
	workspaceRepo := mocks.NewMockWorkspaceRepository(gomock.NewController(t))
	workspaceRepo.EXPECT().GetConnection(gomock.Any(), "ws").Return(db, nil).AnyTimes()
	return NewContactCompanyRepository(workspaceRepo).(*contactCompanyRepository), mock
}

var contactCompaniesColumns = []string{"contact_id", "id", "external_id", "name", "domain", "role", "is_primary", "source", "created_at"}

func TestListContactCompanies(t *testing.T) {
	t0 := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)

	t.Run("reads nothing for no contact", func(t *testing.T) {
		repo, mock := newLinkReadRepo(t)
		got, err := repo.ListContactCompanies(context.Background(), "ws", nil)
		require.NoError(t, err)
		assert.Empty(t, got)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("the first row of each contact is its effective primary", func(t *testing.T) {
		repo, mock := newLinkReadRepo(t)
		mock.ExpectQuery(`(?s)FROM contact_companies l\s+JOIN companies c ON c.id = l.company_id AND c.deleting_at IS NULL\s+WHERE l.contact_id = ANY\(\$1::uuid\[\]\)\s+ORDER BY l.contact_id, l.is_primary DESC, l.created_at, l.company_id`).
			WillReturnRows(sqlmock.NewRows(contactCompaniesColumns).
				AddRow("c1", "a", "crm-a", "A", "a.fr", "CTO", true, "api", t0).
				AddRow("c1", "b", nil, "B", nil, nil, false, "import", t0).
				AddRow("c2", "b", nil, "B", nil, nil, false, "console", t0))
		got, err := repo.ListContactCompanies(context.Background(), "ws", []string{"c1", "c2"})
		require.NoError(t, err)
		require.Len(t, got["c1"], 2)
		assert.True(t, got["c1"][0].IsPrimary)
		assert.True(t, got["c1"][0].PrimaryExplicit)
		assert.Equal(t, "a.fr", *got["c1"][0].Domain)
		assert.Equal(t, "crm-a", *got["c1"][0].ExternalID)
		assert.Equal(t, "CTO", *got["c1"][0].Role)
		assert.False(t, got["c1"][1].IsPrimary)
		assert.Nil(t, got["c1"][1].Domain)
		assert.Nil(t, got["c1"][1].Role)
		require.Len(t, got["c2"], 1)
		assert.True(t, got["c2"][0].IsPrimary, "an oldest link not marked explicit is still the effective primary")
		assert.False(t, got["c2"][0].PrimaryExplicit)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("a query error is returned", func(t *testing.T) {
		repo, mock := newLinkReadRepo(t)
		mock.ExpectQuery(`FROM contact_companies l`).WillReturnError(errors.New("boom"))
		_, err := repo.ListContactCompanies(context.Background(), "ws", []string{"c1"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "boom")
	})
}

var companyContactsColumns = []string{"id", "email", "first_name", "last_name", "role", "is_primary", "effective", "source", "created_at"}

func TestListCompanyContacts(t *testing.T) {
	t0 := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	id1 := "00000000-0000-4000-8000-000000000001"
	id2 := "00000000-0000-4000-8000-000000000002"
	id3 := "00000000-0000-4000-8000-000000000003"

	t.Run("one row past the limit gives the next cursor", func(t *testing.T) {
		repo, mock := newLinkReadRepo(t)
		// The cursor is a plain lower bound, an index bound even under a generic plan.
		mock.ExpectQuery(`(?s)WHERE l.company_id = \$1 AND l.contact_id > \$3::uuid\s+ORDER BY l.contact_id\s+LIMIT \$2`).
			WithArgs("co", 3, id1).
			WillReturnRows(sqlmock.NewRows(companyContactsColumns).
				AddRow(id2, "b@x.io", "B", nil, "CEO", true, true, "api", t0).
				AddRow(id3, "c@x.io", nil, nil, nil, false, nil, "import", t0).
				AddRow("00000000-0000-4000-8000-000000000004", "d@x.io", nil, nil, nil, false, false, "api", t0))
		got, next, err := repo.ListCompanyContacts(context.Background(), "ws", domain.CompanyContactsQuery{CompanyID: "co", Cursor: domain.EncodeCompanyContactsCursor(id1), Limit: 2})
		require.NoError(t, err)
		require.Len(t, got, 2)
		assert.Equal(t, domain.EncodeCompanyContactsCursor(id3), next)
		assert.True(t, got[0].IsPrimary)
		assert.True(t, got[0].PrimaryExplicit)
		assert.Equal(t, "B", *got[0].FirstName)
		assert.Equal(t, "CEO", *got[0].Role)
		assert.False(t, got[1].IsPrimary, "a null effective primary reads as not primary")
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("the last page has no cursor and the first takes no contact id", func(t *testing.T) {
		repo, mock := newLinkReadRepo(t)
		mock.ExpectQuery(`(?s)WHERE l.company_id = \$1\s+ORDER BY l.contact_id\s+LIMIT \$2`).WithArgs("co", 3).
			WillReturnRows(sqlmock.NewRows(companyContactsColumns).AddRow(id1, "a@x.io", nil, nil, nil, false, true, "api", t0))
		got, next, err := repo.ListCompanyContacts(context.Background(), "ws", domain.CompanyContactsQuery{CompanyID: "co", Limit: 2})
		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Empty(t, next)
	})

	t.Run("a limit left at zero reads the default page", func(t *testing.T) {
		repo, mock := newLinkReadRepo(t)
		mock.ExpectQuery(`FROM contact_companies l`).WithArgs("co", domain.DefaultCompanyContactsLimit+1).
			WillReturnRows(sqlmock.NewRows(companyContactsColumns).AddRow(id1, "a@x.io", nil, nil, nil, false, true, "api", t0))
		got, next, err := repo.ListCompanyContacts(context.Background(), "ws", domain.CompanyContactsQuery{CompanyID: "co"})
		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Empty(t, next)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("an invalid cursor reads nothing", func(t *testing.T) {
		repo, mock := newLinkReadRepo(t)
		_, _, err := repo.ListCompanyContacts(context.Background(), "ws", domain.CompanyContactsQuery{CompanyID: "co", Cursor: "%", Limit: 2})
		assert.ErrorIs(t, err, domain.ErrInvalidCompanyCursor)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("a query error is returned", func(t *testing.T) {
		repo, mock := newLinkReadRepo(t)
		mock.ExpectQuery(`FROM contact_companies l`).WillReturnError(errors.New("boom"))
		_, _, err := repo.ListCompanyContacts(context.Background(), "ws", domain.CompanyContactsQuery{CompanyID: "co", Limit: 2})
		require.Error(t, err)
	})
}
