package migrations

import (
	"context"
	"regexp"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/domain"
)

func TestV46Migration_Metadata(t *testing.T) {
	m := &V46Migration{}
	assert.Equal(t, 46.0, m.GetMajorVersion())
	assert.False(t, m.ShouldRestartServer())
}

func TestV46Migration_IsRegistered(t *testing.T) {
	migration, ok := GetRegisteredMigration(46.0)
	require.True(t, ok, "v46 must be registered, or the version stamp never reaches 46")
	assert.IsType(t, &V46Migration{}, migration)
}

func TestV46Migration_IsWhatLetsTheStampReachFortySix(t *testing.T) {
	var selected []float64
	for _, m := range GetRegisteredMigrations() {
		v := m.GetMajorVersion()
		if v > 45.0 && v <= 46.0 {
			selected = append(selected, v)
		}
	}
	assert.Equal(t, []float64{46.0}, selected,
		"a database stamped 45 upgrading to a 46.0 build must select exactly one migration")
}

// The system part is the contact identity one (v46_contact_id_test.go pins its statements).
func TestV46Migration_UpdateSystem(t *testing.T) {
	m := &V46Migration{}
	assert.True(t, m.HasSystemUpdate())

	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	for _, statement := range contactIdentitySystemV46Statements() {
		mock.ExpectExec(regexp.QuoteMeta(statement)).WillReturnResult(sqlmock.NewResult(0, 0))
	}
	require.NoError(t, m.UpdateSystem(context.Background(), &config.Config{}, db))
	assert.NoError(t, mock.ExpectationsWereMet())
}

// The workspace parts run in order: contact identity (here on a workspace it already
// converted, where it checks for legacy triggers; migration_v46_contact_id_test.go runs it on
// PostgreSQL), then the companies tables (v46_companies_test.go), then the template
// webhooks (v46_template_webhooks_test.go pins its statements). Each project that adds a part to v46 adds its expectations here.
func TestV46Migration_Parts(t *testing.T) {
	m := &V46Migration{}
	assert.True(t, m.HasWorkspaceUpdate())

	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	expectV46RunStart(mock, v46ConvertedShape)
	expectLegacyAutomationCheck(mock)
	expectCompaniesWorkspaceV46(mock)
	for _, statement := range templateWebhooksWorkspaceV46Statements() {
		mock.ExpectExec(regexp.QuoteMeta(statement)).WillReturnResult(sqlmock.NewResult(0, 0))
	}
	require.NoError(t, m.UpdateWorkspace(context.Background(), &config.Config{}, &domain.Workspace{ID: "ws1"}, db))
	assert.NoError(t, mock.ExpectationsWereMet())
}

// The precheck of 46.0 is the contact identity one.
func TestV46Migration_Precheck(t *testing.T) {
	var _ MigrationPrechecker = (*V46Migration)(nil)

	systemDB, _, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = systemDB.Close() }()
	workspaceDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = workspaceDB.Close() }()
	expectV46Shape(mock, v46ConvertedShape)

	reasons, err := (&V46Migration{}).Precheck(context.Background(), &config.Config{}, systemDB, &domain.Workspace{ID: "ws1"}, workspaceDB)
	require.NoError(t, err)
	assert.Empty(t, reasons)
	assert.NoError(t, mock.ExpectationsWereMet())
}
