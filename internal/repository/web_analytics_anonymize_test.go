package repository

import (
	"errors"
	"fmt"
	"regexp"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/database/schema"
	"github.com/Notifuse/notifuse/internal/domain"
)

// AnonymizeContact erases a deleted contact's email from every web-analytics
// table. Skipping a table (or stamping instead of NULLing) leaves the address
// behind permanently, because the ingest upsert's COALESCE can never clear it.

func TestWebAnalyticsRepository_AnonymizeContact(t *testing.T) {
	t.Run("a scope with neither contact nor address is a no-op (a blank match would anonymize the wrong rows)", func(t *testing.T) {
		repo, mock, cleanup := newWebAnalyticsRepoForTest(t)
		defer cleanup()
		for _, email := range []string{"", "   ", "\t\n"} {
			require.NoError(t, repo.AnonymizeContact(t.Context(), waTestWorkspace, domain.ErasureScope{Email: email}), "email %q", email)
		}
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("every web table loses the address and the contact id on the rows the scope reaches", func(t *testing.T) {
		repo, mock, cleanup := newWebAnalyticsRepoForTest(t)
		defer cleanup()
		condition, args := erasureScopeSQL(erasureScopeGone, "w", "contact_email")
		for _, table := range schema.WebAnalyticsTableNames {
			mock.ExpectExec(`^` + regexp.QuoteMeta(fmt.Sprintf("UPDATE %s w SET contact_email = NULL, contact_id = NULL WHERE ", table)) + condition + `$`).
				WithArgs(args...).
				WillReturnResult(sqlmock.NewResult(0, 2))
		}
		require.NoError(t, repo.AnonymizeContact(t.Context(), waTestWorkspace, erasureScopeGone))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("a request that names no contact reaches the rows by the address nobody holds", func(t *testing.T) {
		repo, mock, cleanup := newWebAnalyticsRepoForTest(t)
		defer cleanup()
		scope := domain.ErasureScope{Email: "gone@example.com"}
		condition, args := erasureScopeSQL(scope, "w", "contact_email")
		for _, table := range schema.WebAnalyticsTableNames {
			mock.ExpectExec(regexp.QuoteMeta("UPDATE "+table+" w ") + `.* WHERE ` + condition + `$`).
				WithArgs(args...).
				WillReturnResult(sqlmock.NewResult(0, 0))
		}
		require.NoError(t, repo.AnonymizeContact(t.Context(), waTestWorkspace, scope))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("a failure names its table and stops the sweep", func(t *testing.T) {
		repo, mock, cleanup := newWebAnalyticsRepoForTest(t)
		defer cleanup()
		require.GreaterOrEqual(t, len(schema.WebAnalyticsTableNames), 2,
			"this test needs a second table to prove the sweep stops")
		sentinel := errors.New("partition dropped")
		mock.ExpectExec(regexp.QuoteMeta("UPDATE " + schema.WebAnalyticsTableNames[0])).
			WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectExec(regexp.QuoteMeta("UPDATE " + schema.WebAnalyticsTableNames[1])).
			WillReturnError(sentinel)

		err := repo.AnonymizeContact(t.Context(), waTestWorkspace, erasureScopeGone)
		require.ErrorContains(t, err, "failed to anonymize "+schema.WebAnalyticsTableNames[1]+":")
		assert.ErrorIs(t, err, sentinel)
		require.NoError(t, mock.ExpectationsWereMet(),
			"tables after the failure must not be touched half-anonymized")
	})
}

func TestClampSmallintAndInt32(t *testing.T) {
	// Boundary-exact: an off-by-one either truncates legitimate values or
	// still overflows the column (32767 / 2147483647 are the column maxima).
	assert.Equal(t, 0, clampSmallint(-1))
	assert.Equal(t, 0, clampSmallint(0))
	assert.Equal(t, 123, clampSmallint(123))
	assert.Equal(t, 32767, clampSmallint(32767))
	assert.Equal(t, 32767, clampSmallint(32768))

	assert.Equal(t, int64(0), clampInt32(-5))
	assert.Equal(t, int64(0), clampInt32(0))
	assert.Equal(t, int64(999), clampInt32(999))
	assert.Equal(t, int64(2147483647), clampInt32(2147483647))
	assert.Equal(t, int64(2147483647), clampInt32(2147483648))
}
