package repository

import (
	"context"
	"database/sql/driver"
	"errors"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain/mocks"
	"github.com/Notifuse/notifuse/internal/repository/testutil"
)

func newTemplateCompanyRepo(t *testing.T) (*templateCompanyRepository, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, cleanup := testutil.SetupMockDB(t)
	t.Cleanup(cleanup)
	workspaceRepo := mocks.NewMockWorkspaceRepository(gomock.NewController(t))
	workspaceRepo.EXPECT().GetConnection(gomock.Any(), "ws").Return(db, nil).AnyTimes()
	return NewTemplateCompanyRepository(workspaceRepo).(*templateCompanyRepository), mock
}

var templateCompanyColumns = []string{
	"contact_id", "id", "external_id", "name", "domain", "role",
	"industry", "employee_count", "annual_revenue", "phone", "address_line_1", "address_line_2", "postcode", "city", "state", "country",
	"custom_string_1", "custom_string_2", "custom_string_3", "custom_string_4", "custom_string_5",
	"custom_number_1", "custom_number_2", "custom_number_3", "custom_number_4", "custom_number_5",
	"custom_datetime_1", "custom_datetime_2", "custom_datetime_3", "custom_datetime_4", "custom_datetime_5",
}

const (
	contactA = "11111111-1111-1111-1111-111111111111"
	contactB = "22222222-2222-2222-2222-222222222222"
)

func TestGetTemplateCompanies(t *testing.T) {
	at := time.Date(2026, 12, 10, 8, 30, 0, 0, time.UTC)

	t.Run("no contact: no query", func(t *testing.T) {
		repo, mock := newTemplateCompanyRepo(t)
		got, err := repo.GetTemplateCompanies(context.Background(), "ws", nil)
		require.NoError(t, err)
		assert.Empty(t, got)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("malformed ids are dropped before the query", func(t *testing.T) {
		repo, mock := newTemplateCompanyRepo(t)
		got, err := repo.GetTemplateCompanies(context.Background(), "ws", []string{"", "not-a-uuid"})
		require.NoError(t, err)
		assert.Empty(t, got)
		require.NoError(t, mock.ExpectationsWereMet())

		repo, mock = newTemplateCompanyRepo(t)
		mock.ExpectQuery(`FROM contact_companies`).WithArgs(sqlmock.AnyArg()).
			WillReturnRows(sqlmock.NewRows(templateCompanyColumns))
		_, err = repo.GetTemplateCompanies(context.Background(), "ws", []string{"bad", contactA})
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("one statement, rows in rank order, the primary with its fields", func(t *testing.T) {
		repo, mock := newTemplateCompanyRepo(t)
		primary := []driver.Value{contactA, "co1", "crm-1", "Acme", "acme.fr", "CTO",
			"Retail", 50.0, 1250000.5, "+33", "1 rue", nil, "75002", "Paris", nil, "FR",
			"s1", nil, nil, nil, "s5", 1.5, nil, nil, nil, 5.0, at, nil, nil, nil, nil}
		other := []driver.Value{contactA, "co2", nil, "Beta", nil, nil}
		for i := 0; i < 25; i++ {
			other = append(other, nil)
		}
		mock.ExpectQuery(`(?s)ROW_NUMBER\(\) OVER \(PARTITION BY l.contact_id ORDER BY l.is_primary DESC, l.created_at, l.company_id\).*` +
			`FROM contact_companies l\s+JOIN companies c ON c.id = l.company_id AND c.deleting_at IS NULL\s+WHERE l.contact_id = ANY\(\$1::uuid\[\]\).*` +
			`company_domains d WHERE d.company_id = c.id AND d.is_primary.*CASE WHEN r.rn = 1 THEN c.annual_revenue::float8 END.*` +
			`WHERE r.rn <= 10\s+ORDER BY r.contact_id, r.rn`).
			WillReturnRows(sqlmock.NewRows(templateCompanyColumns).AddRow(primary...).AddRow(other...))
		got, err := repo.GetTemplateCompanies(context.Background(), "ws", []string{contactA, contactB})
		require.NoError(t, err)
		require.Len(t, got[contactA], 2)
		assert.NotContains(t, got, contactB)
		p := got[contactA][0]
		assert.Equal(t, "co1", p.ID)
		assert.Equal(t, "crm-1", *p.ExternalID)
		assert.Equal(t, "acme.fr", *p.Domain)
		assert.Equal(t, "CTO", *p.Role)
		assert.Equal(t, 50.0, *p.EmployeeCount)
		assert.Equal(t, 1250000.5, *p.AnnualRevenue)
		assert.Nil(t, p.AddressLine2)
		assert.Equal(t, "s5", *p.CustomString5)
		assert.Equal(t, 5.0, *p.CustomNumber5)
		assert.True(t, at.Equal(*p.CustomDatetime1))
		assert.Nil(t, p.CustomDatetime2)
		o := got[contactA][1]
		assert.Equal(t, "Beta", o.Name)
		assert.Nil(t, o.ExternalID)
		assert.Nil(t, o.Industry)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("a query error is returned", func(t *testing.T) {
		repo, mock := newTemplateCompanyRepo(t)
		mock.ExpectQuery(`FROM contact_companies`).WillReturnError(errors.New("boom"))
		_, err := repo.GetTemplateCompanies(context.Background(), "ws", []string{contactA})
		require.ErrorContains(t, err, "boom")
	})

	t.Run("a scan error is returned", func(t *testing.T) {
		repo, mock := newTemplateCompanyRepo(t)
		row := []driver.Value{contactA, "co1", nil, "Acme", nil, nil}
		for i := 0; i < 20; i++ {
			row = append(row, nil)
		}
		row = append(row, []byte("infinity"), nil, nil, nil, nil)
		mock.ExpectQuery(`FROM contact_companies`).WillReturnRows(sqlmock.NewRows(templateCompanyColumns).AddRow(row...))
		_, err := repo.GetTemplateCompanies(context.Background(), "ws", []string{contactA})
		require.Error(t, err)
	})

	t.Run("a rows error is returned", func(t *testing.T) {
		repo, mock := newTemplateCompanyRepo(t)
		row := []driver.Value{contactA, "co1", nil, "Acme", nil, nil}
		for i := 0; i < 25; i++ {
			row = append(row, nil)
		}
		mock.ExpectQuery(`FROM contact_companies`).WillReturnRows(sqlmock.NewRows(templateCompanyColumns).AddRow(row...).RowError(0, errors.New("broken")))
		_, err := repo.GetTemplateCompanies(context.Background(), "ws", []string{contactA})
		require.ErrorContains(t, err, "broken")
	})

	t.Run("a connection error is returned", func(t *testing.T) {
		workspaceRepo := mocks.NewMockWorkspaceRepository(gomock.NewController(t))
		workspaceRepo.EXPECT().GetConnection(gomock.Any(), "ws").Return(nil, errors.New("no db"))
		_, err := NewTemplateCompanyRepository(workspaceRepo).GetTemplateCompanies(context.Background(), "ws", []string{contactA})
		require.ErrorContains(t, err, "no db")
	})
}
