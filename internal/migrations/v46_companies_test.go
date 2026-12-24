package migrations

import (
	"context"
	"errors"
	"regexp"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/database/schema"
	"github.com/Notifuse/notifuse/internal/domain"
)

// The companies part runs the DDL a new workspace runs: the tables, then the triggers of the
// links and the companies.
func TestCompaniesWorkspaceV46Statements(t *testing.T) {
	want := append(schema.CompaniesTableDefinitions(), schema.ContactCompanyTriggerStatements()...)
	assert.Equal(t, want, companiesWorkspaceV46Statements())
}

func TestApplyCompaniesWorkspaceV46(t *testing.T) {
	t.Run("runs every statement in order", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		for _, statement := range companiesWorkspaceV46Statements() {
			mock.ExpectExec(regexp.QuoteMeta(statement)).WillReturnResult(sqlmock.NewResult(0, 0))
		}
		require.NoError(t, applyCompaniesWorkspaceV46(context.Background(), db))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("stops at the first error with the part's name", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		statements := companiesWorkspaceV46Statements()
		mock.ExpectExec(regexp.QuoteMeta(statements[0])).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec(regexp.QuoteMeta(statements[1])).WillReturnError(errors.New("permission denied"))
		err = applyCompaniesWorkspaceV46(context.Background(), db)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "companies (v46)")
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

// A failing companies part fails the workspace update with its own name, before the
// template webhooks part.
func TestV46Migration_CompaniesPartFailure(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	expectV46RunStart(mock, v46ConvertedShape)
	expectLegacyAutomationCheck(mock)
	mock.ExpectExec(regexp.QuoteMeta(companiesWorkspaceV46Statements()[0])).
		WillReturnError(errors.New("connection reset"))
	err = (&V46Migration{}).UpdateWorkspace(context.Background(), &config.Config{}, &domain.Workspace{ID: "ws1"}, db)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "companies (v46)")
	require.NoError(t, mock.ExpectationsWereMet())
}

// expectCompaniesWorkspaceV46 expects the companies part of the v46 workspace migration.
func expectCompaniesWorkspaceV46(mock sqlmock.Sqlmock) {
	for _, statement := range companiesWorkspaceV46Statements() {
		mock.ExpectExec(regexp.QuoteMeta(statement)).WillReturnResult(sqlmock.NewResult(0, 0))
	}
}
