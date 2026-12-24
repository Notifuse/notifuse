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

// lock_timeout is saved, bounded around the trigger, then restored to the value the
// transaction had. The function and the trigger are the texts a fresh workspace runs.
func TestTemplateWebhooksWorkspaceV46Statements(t *testing.T) {
	assert.Equal(t, []string{
		`SELECT set_config('notifuse.v46_template_webhooks_lock_timeout', current_setting('lock_timeout'), true)`,
		`SET LOCAL lock_timeout = '5s'`,
		schema.WebhookTemplatesTriggerFunction(),
		schema.WebhookTemplatesTrigger,
		`SELECT set_config('lock_timeout', current_setting('notifuse.v46_template_webhooks_lock_timeout'), true)`,
	}, templateWebhooksWorkspaceV46Statements())
}

func TestApplyTemplateWebhooksWorkspaceV46(t *testing.T) {
	t.Run("runs every statement in order", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		for _, statement := range templateWebhooksWorkspaceV46Statements() {
			mock.ExpectExec(regexp.QuoteMeta(statement)).WillReturnResult(sqlmock.NewResult(0, 0))
		}
		require.NoError(t, applyTemplateWebhooksWorkspaceV46(context.Background(), db))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("stops at the first error with the part's name", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		statements := templateWebhooksWorkspaceV46Statements()
		for _, statement := range statements[:3] {
			mock.ExpectExec(regexp.QuoteMeta(statement)).WillReturnResult(sqlmock.NewResult(0, 0))
		}
		mock.ExpectExec(regexp.QuoteMeta(statements[3])).WillReturnError(errors.New("canceling statement due to lock timeout"))
		err = applyTemplateWebhooksWorkspaceV46(context.Background(), db)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "template webhooks (v46)")
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

// A failing template webhooks part fails the workspace update with its own name.
func TestV46Migration_TemplateWebhooksPartFailure(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	expectV46RunStart(mock, v46ConvertedShape)
	expectLegacyAutomationCheck(mock)
	expectCompaniesWorkspaceV46(mock)
	mock.ExpectExec(regexp.QuoteMeta(templateWebhooksWorkspaceV46Statements()[0])).
		WillReturnError(errors.New("connection reset"))
	err = (&V46Migration{}).UpdateWorkspace(context.Background(), &config.Config{}, &domain.Workspace{ID: "ws1"}, db)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "template webhooks (v46)")
	require.NoError(t, mock.ExpectationsWereMet())
}
