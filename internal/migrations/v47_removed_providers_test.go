package migrations

import (
	"context"
	"errors"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

func removedProviderRows() *sqlmock.Rows {
	return sqlmock.NewRows([]string{"id", "kinds", "marketing", "transactional"})
}

func TestV47WithoutRemovedProviders(t *testing.T) {
	email := func(id, kind string) domain.Integration {
		return domain.Integration{ID: id, Type: domain.IntegrationTypeEmail, EmailProvider: domain.EmailProvider{Kind: domain.EmailProviderKind(kind)}}
	}
	workspace := &domain.Workspace{ID: "ws", Integrations: domain.Integrations{
		email("a", "mailjet"), email("b", "smtp"), email("c", "sparkpost"), {ID: "d", Type: domain.IntegrationTypeLLM},
	}}
	kept := v47WithoutRemovedProviders(workspace)
	assert.Equal(t, domain.Integrations{email("b", "smtp"), {ID: "d", Type: domain.IntegrationTypeLLM}}, kept.Integrations)
	assert.Equal(t, "ws", kept.ID)
	assert.Equal(t, "a", workspace.Integrations[0].ID, "the workspace given is left as it is")
	assert.Nil(t, workspace.GetIntegrationByID("e"))
	assert.NotNil(t, workspace.GetIntegrationByID("c"))
}

func TestV47DeletedProvidersAreLogged(t *testing.T) {
	db, mock := newV47Mock(t)
	mock.ExpectQuery(`UPDATE workspaces`).WillReturnRows(removedProviderRows().AddRow("ws", "mailjet", false, true).AddRow("other", "mailjet, sparkpost", true, false))
	log := newRecordingLogger()
	require.NoError(t, (&V47Migration{logger: log}).deleteRemovedProviders(context.Background(), db))
	assert.Len(t, *log.logs, 2)

	mock.ExpectQuery(`UPDATE workspaces`).WillReturnRows(removedProviderRows().AddRow("ws", "mailjet", nil, true))
	require.ErrorContains(t, (&V47Migration{}).deleteRemovedProviders(context.Background(), db), "failed to read a deleted integration")
	mock.ExpectQuery(`UPDATE workspaces`).WillReturnRows(removedProviderRows().AddRow("ws", "mailjet", true, true).RowError(0, errors.New("away")))
	require.ErrorContains(t, (&V47Migration{}).deleteRemovedProviders(context.Background(), db), "failed to read the deleted integrations: away")
}
