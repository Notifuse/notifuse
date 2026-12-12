package repository

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

func TestLikePatternEscapesWildcards(t *testing.T) {
	assert.Equal(t, `%acme%`, likePattern("acme"))
	assert.Equal(t, `%100\%%`, likePattern("100%"))
	assert.Equal(t, `%a\_b%`, likePattern("a_b"))
	assert.Equal(t, `%a\\b%`, likePattern(`a\b`))
}

// companyListRow is a row of companySelectColumns: the company, then its domains (the primary
// one first) and its primary domain, read in the same statement.
func companyListRow(id string, created time.Time, domains ...string) []driver.Value {
	row := []driver.Value{id, "Name " + id}
	for range companyFields {
		row = append(row, nil)
	}
	var primary driver.Value
	if len(domains) > 0 {
		primary = domains[0]
	}
	return append(row, created, created, "{"+strings.Join(domains, ",")+"}", primary)
}

// companyListColumns names the columns of companySelectColumns (the subqueries have none).
func companyListColumns() []string {
	n := len(companyListRow("", time.Time{}))
	cols := make([]string, n)
	for i := range cols {
		cols[i] = fmt.Sprintf("c%d", i)
	}
	return cols
}

func TestListCompanies(t *testing.T) {
	t0 := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)

	t.Run("one row past the limit gives the next cursor; domains and stats follow", func(t *testing.T) {
		repo, mock := newCompanyRepo(t)
		mock.ExpectQuery(`(?s)FROM companies c WHERE c.deleting_at IS NULL AND \(c.name ILIKE \$1 ESCAPE.*c.id = \(SELECT company_id FROM company_domains WHERE domain = \$2\) AND c.external_id = \$3 AND \(c.created_at, c.id\) < \(\$4::timestamptz, \$5\) ORDER BY c.created_at DESC, c.id DESC LIMIT \$6`).
			WithArgs("%ac%", "acme.com", "crm", t0, "z", 3).
			WillReturnRows(sqlmock.NewRows(companyListColumns()).
				AddRow(companyListRow("b", t0.Add(-time.Minute))...).
				AddRow(companyListRow("a", t0.Add(-2*time.Minute), "a.fr", "a.com")...).
				AddRow(companyListRow("0", t0.Add(-3*time.Minute))...))
		mock.ExpectQuery(`(?s)SELECT l.company_id, count\(\*\).*ORDER BY p.is_primary DESC, p.created_at, p.company_id LIMIT 1`).
			WillReturnRows(sqlmock.NewRows([]string{"company_id", "count", "primary", "max"}).AddRow("b", 3, 1, t0))

		got, next, total, err := repo.ListCompanies(context.Background(), "ws", domain.CompanyListQuery{
			Search: "ac", Domain: "acme.com", ExternalID: "crm", Cursor: domain.EncodeCompanyCursor(t0, "z"), Limit: 2, WithStats: true,
		})
		require.NoError(t, err)
		require.Len(t, got, 2)
		assert.Equal(t, domain.EncodeCompanyCursor(t0.Add(-2*time.Minute), "a"), next)
		assert.Equal(t, []string{"a.fr", "a.com"}, got[1].Domains)
		assert.Equal(t, "a.fr", got[1].PrimaryDomain)
		assert.Equal(t, 3, got[0].Stats.ContactCount)
		assert.Equal(t, domain.CompanyStats{}, *got[1].Stats)
		assert.Nil(t, total, "no total asked for")
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("with_total counts the visible companies under the same filters, without the cursor", func(t *testing.T) {
		repo, mock := newCompanyRepo(t)
		cols := append(companyListColumns(), "total")
		mock.ExpectQuery(`(?s)SELECT .*c.updated_at, .*d.is_primary\), \(SELECT count\(\*\) FROM companies c WHERE c.deleting_at IS NULL AND \(c.name ILIKE \$1 ESCAPE.*\) AS total FROM companies c WHERE c.deleting_at IS NULL AND \(c.name ILIKE \$1 ESCAPE.*ORDER BY c.created_at DESC, c.id DESC LIMIT \$2`).
			WithArgs("%ac%", 3).
			WillReturnRows(sqlmock.NewRows(cols).
				AddRow(append(companyListRow("b", t0), int64(7))...))
		got, _, total, err := repo.ListCompanies(context.Background(), "ws", domain.CompanyListQuery{Search: "ac", Limit: 2, WithTotal: true})
		require.NoError(t, err)
		require.Len(t, got, 1)
		require.NotNil(t, total)
		assert.Equal(t, 7, *total)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("with_total on an empty first page gives 0", func(t *testing.T) {
		repo, mock := newCompanyRepo(t)
		mock.ExpectQuery(`AS total FROM companies c WHERE c.deleting_at IS NULL ORDER BY`).
			WillReturnRows(sqlmock.NewRows(append(companyListColumns(), "total")))
		got, _, total, err := repo.ListCompanies(context.Background(), "ws", domain.CompanyListQuery{WithTotal: true})
		require.NoError(t, err)
		assert.Empty(t, got)
		require.NotNil(t, total)
		assert.Equal(t, 0, *total)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("with_total and a cursor counts nothing", func(t *testing.T) {
		repo, mock := newCompanyRepo(t)
		mock.ExpectQuery(`(?s)^SELECT c.id, c.name, .*c.updated_at, .*d.is_primary\) FROM companies c WHERE`).
			WillReturnRows(sqlmock.NewRows(companyListColumns()))
		_, _, total, err := repo.ListCompanies(context.Background(), "ws", domain.CompanyListQuery{WithTotal: true, Cursor: domain.EncodeCompanyCursor(t0, "z")})
		require.NoError(t, err)
		assert.Nil(t, total)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("an empty page reads nothing more", func(t *testing.T) {
		repo, mock := newCompanyRepo(t)
		mock.ExpectQuery(`FROM companies c WHERE c.deleting_at IS NULL ORDER BY`).WithArgs(domain.DefaultCompanyListLimit + 1).
			WillReturnRows(sqlmock.NewRows(companyListColumns()))
		got, next, total, err := repo.ListCompanies(context.Background(), "ws", domain.CompanyListQuery{})
		require.NoError(t, err)
		assert.Empty(t, got)
		assert.NotNil(t, got)
		assert.Empty(t, next)
		assert.Nil(t, total)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("errors", func(t *testing.T) {
		repo, mock := newCompanyRepo(t)
		_, _, _, err := repo.ListCompanies(context.Background(), "ws", domain.CompanyListQuery{Cursor: "%%"})
		assert.ErrorIs(t, err, domain.ErrInvalidCompanyCursor)

		mock.ExpectQuery(`FROM companies c`).WillReturnError(errors.New("boom"))
		_, _, _, err = repo.ListCompanies(context.Background(), "ws", domain.CompanyListQuery{})
		assert.ErrorContains(t, err, "failed to list companies")

		mock.ExpectQuery(`FROM companies c`).WillReturnRows(sqlmock.NewRows(companyListColumns()).AddRow(companyListRow("a", t0)...).RowError(0, errors.New("boom")))
		_, _, _, err = repo.ListCompanies(context.Background(), "ws", domain.CompanyListQuery{})
		assert.ErrorContains(t, err, "failed to list companies")
	})
}

func TestCompanyStatsReadsNothingForNoCompany(t *testing.T) {
	repo, mock := newCompanyRepo(t)
	got, err := repo.CompanyStats(context.Background(), "ws", nil)
	require.NoError(t, err)
	assert.Empty(t, got)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestMarkCompanyDeleting(t *testing.T) {
	const lock = `SELECT deleting_at FROM companies WHERE id = \$1 FOR UPDATE`
	const mark = `UPDATE companies SET deleting_at = now\(\), db_updated_at = now\(\) WHERE id = \$1`
	const domains = `DELETE FROM company_domains WHERE company_id = \$1`

	t.Run("locks FOR UPDATE, marks, removes the domains, commits", func(t *testing.T) {
		repo, mock := newCompanyRepo(t)
		mock.ExpectBegin()
		mock.ExpectQuery(lock).WithArgs("c1").WillReturnRows(sqlmock.NewRows([]string{"deleting_at"}).AddRow(nil))
		mock.ExpectExec(mark).WithArgs("c1").WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectExec(domains).WithArgs("c1").WillReturnResult(sqlmock.NewResult(0, 2))
		mock.ExpectCommit()
		already, err := repo.MarkCompanyDeleting(context.Background(), "ws", "c1")
		require.NoError(t, err)
		assert.False(t, already)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("already deleting: nothing written", func(t *testing.T) {
		repo, mock := newCompanyRepo(t)
		mock.ExpectBegin()
		mock.ExpectQuery(lock).WithArgs("c1").WillReturnRows(sqlmock.NewRows([]string{"deleting_at"}).AddRow(time.Now()))
		mock.ExpectRollback()
		already, err := repo.MarkCompanyDeleting(context.Background(), "ws", "c1")
		require.NoError(t, err)
		assert.True(t, already)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("absent", func(t *testing.T) {
		repo, mock := newCompanyRepo(t)
		mock.ExpectBegin()
		mock.ExpectQuery(lock).WithArgs("c1").WillReturnError(sql.ErrNoRows)
		mock.ExpectRollback()
		_, err := repo.MarkCompanyDeleting(context.Background(), "ws", "c1")
		assert.ErrorIs(t, err, domain.ErrCompanyNotFound)
	})

	for _, tc := range []struct {
		name   string
		failAt int
		msg    string
	}{
		{"lock", 0, "failed to lock the company"},
		{"mark", 1, "failed to mark the company"},
		{"domains", 2, "failed to remove the company's domains"},
		{"commit", 3, "failed to mark the company"},
	} {
		t.Run(tc.name+" fails: nothing committed", func(t *testing.T) {
			repo, mock := newCompanyRepo(t)
			boom := errors.New("boom")
			mock.ExpectBegin()
			q := mock.ExpectQuery(lock)
			if tc.failAt == 0 {
				q.WillReturnError(boom)
				mock.ExpectRollback()
			} else {
				q.WillReturnRows(sqlmock.NewRows([]string{"deleting_at"}).AddRow(nil))
				steps := []string{mark, domains}
				for i, s := range steps {
					e := mock.ExpectExec(s)
					if i+1 == tc.failAt {
						e.WillReturnError(boom)
						mock.ExpectRollback()
						break
					}
					e.WillReturnResult(sqlmock.NewResult(0, 1))
				}
				if tc.failAt == 3 {
					mock.ExpectCommit().WillReturnError(boom)
				}
			}
			_, err := repo.MarkCompanyDeleting(context.Background(), "ws", "c1")
			assert.ErrorContains(t, err, tc.msg)
		})
	}
}
