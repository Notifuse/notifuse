package migrations

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/pkg/crypto"
)

func newV47Mock(t *testing.T) (DBExecutor, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() {
		assert.NoError(t, mock.ExpectationsWereMet())
		_ = db.Close()
	})
	return db, mock
}

func TestV47IsRegisteredWithTheVersionOfTheCode(t *testing.T) {
	code, err := GetCurrentCodeVersion()
	require.NoError(t, err)
	var highest float64
	for _, migration := range GetRegisteredMigrations() {
		highest = max(highest, migration.GetMajorVersion())
	}
	assert.Equal(t, 47.0, highest)
	assert.Equal(t, highest, code)
}

func TestV47CheckStart(t *testing.T) {
	const current, previous, unknown = "the key of today, 32 bytes long!", "the key of before, 32 bytes long", "a key nobody listed, 32 bytes xx"
	sealed := func(key string) string {
		text, err := crypto.EncryptString("secret", key)
		require.NoError(t, err)
		return text
	}
	for name, test := range map[string]struct {
		security config.SecurityConfig
		stored   string
		refusal  string
	}{
		"the key":                {config.SecurityConfig{SecretKey: current}, sealed(current), ""},
		"another key":            {config.SecurityConfig{SecretKey: unknown, KeyVariable: "PASETO_KEY"}, sealed(current), "PASETO_KEY does not open"},
		"the first of a list":    {config.SecurityConfig{SecretKey: current, SecretKeyIsList: true, PreviousSecretKeys: []string{previous}}, sealed(current), ""},
		"a previous one":         {config.SecurityConfig{SecretKey: current, SecretKeyIsList: true, PreviousSecretKeys: []string{previous}}, sealed(previous), ""},
		"none of those listed":   {config.SecurityConfig{SecretKey: current, SecretKeyIsList: true, PreviousSecretKeys: []string{previous}}, sealed(unknown), "no key listed in SECRET_KEY"},
		"a key without variable": {config.SecurityConfig{SecretKey: unknown}, sealed(current), "SECRET_KEY does not open"},
	} {
		t.Run(name, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			defer func() { _ = db.Close() }()
			for range 20 { // the number of tries depends on the forms of the key a hint names
				mock.ExpectQuery(`encrypted_secret_key`).WillReturnRows(sqlmock.NewRows([]string{"id", "key"}).AddRow("ws", test.stored))
			}
			migration := &V47Migration{}
			err = migration.CheckStart(context.Background(), &config.Config{Security: test.security}, db)
			if test.refusal == "" {
				require.NoError(t, err)
				opened, err := crypto.DecryptFromHexString(test.stored, migration.secretKey)
				require.NoError(t, err, "the emails that wait are encrypted with the key of the stored data")
				assert.Equal(t, "secret", opened)
			} else {
				require.ErrorContains(t, err, test.refusal)
			}
		})
	}
}

func TestV47Converted(t *testing.T) {
	for name, test := range map[string]struct {
		queue, engine, converted, refused bool
	}{
		"of the previous version": {true, false, false, false},
		"converted":               {false, true, true, false},
		"with both":               {true, true, false, false},
		"with neither":            {false, false, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			db, mock := newV47Mock(t)
			mock.ExpectQuery(`to_regclass`).WillReturnRows(sqlmock.NewRows([]string{"queue", "engine"}).AddRow(test.queue, test.engine))
			converted, err := v47Converted(context.Background(), db)
			assert.Equal(t, test.refused, err != nil)
			assert.Equal(t, test.converted, converted)
		})
	}
}

func TestV47LeavesAConvertedWorkspaceAsItIs(t *testing.T) {
	db, mock := newV47Mock(t)
	mock.ExpectQuery(`to_regclass`).WillReturnRows(sqlmock.NewRows([]string{"queue", "engine"}).AddRow(false, true))
	require.NoError(t, (&V47Migration{}).UpdateWorkspace(context.Background(), &config.Config{}, &domain.Workspace{ID: "ws"}, db))
}

func TestV47SystemSteps(t *testing.T) {
	ctx := context.Background()
	m := &V47Migration{}
	done := sqlmock.NewResult(0, 0)

	db, mock := newV47Mock(t)
	mock.ExpectExec(`CHECK \(type <> 'send_broadcast'\) NOT VALID`).WillReturnResult(done)
	require.NoError(t, m.Close(ctx, db))
	mock.ExpectExec(`DROP CONSTRAINT IF EXISTS tasks_type_check`).WillReturnResult(done)
	require.NoError(t, m.Reopen(ctx, db))
	mock.ExpectQuery(`UPDATE workspaces`).WillReturnError(errors.New("away"))
	require.ErrorContains(t, m.FinishSystem(ctx, nil, db), "failed to delete the integrations of the removed providers: away")
	mock.ExpectQuery(`UPDATE workspaces`).WillReturnRows(removedProviderRows())
	mock.ExpectExec(`DELETE FROM tasks WHERE type = 'send_broadcast'`).WillReturnResult(done)
	mock.ExpectExec(`VALIDATE CONSTRAINT tasks_type_check`).WillReturnError(errors.New("away"))
	require.ErrorContains(t, m.FinishSystem(ctx, nil, db), "failed to remove the broadcast tasks: away (ALTER TABLE tasks VALIDATE CONSTRAINT tasks_type_check)")
}

func TestV47Precheck(t *testing.T) {
	ctx := context.Background()
	version := func(mock sqlmock.Sqlmock, value float64) {
		mock.ExpectQuery(`SELECT value::float8 FROM settings`).WillReturnRows(sqlmock.NewRows([]string{"value"}).AddRow(value))
	}
	workspace := &domain.Workspace{ID: "ws"}

	t.Run("leaves an older database to the check of 46", func(t *testing.T) {
		system, mock := newV47Mock(t)
		workspaceDB, _ := newV47Mock(t)
		version(mock, 45)
		reasons, err := (&V47Migration{}).Precheck(ctx, nil, system, workspace, workspaceDB)
		require.NoError(t, err)
		assert.Empty(t, reasons)
	})
	t.Run("skips a workspace converted already", func(t *testing.T) {
		system, mock := newV47Mock(t)
		workspaceDB, workspaceMock := newV47Mock(t)
		version(mock, 46)
		workspaceMock.ExpectQuery(`to_regclass`).WillReturnRows(sqlmock.NewRows([]string{"queue", "engine"}).AddRow(false, true))
		reasons, err := (&V47Migration{}).Precheck(ctx, nil, system, workspace, workspaceDB)
		require.NoError(t, err)
		assert.Empty(t, reasons)
	})
	t.Run("fails when the version cannot be read", func(t *testing.T) {
		system, mock := newV47Mock(t)
		workspaceDB, _ := newV47Mock(t)
		mock.ExpectQuery(`SELECT value::float8 FROM settings`).WillReturnError(errors.New("away"))
		_, err := (&V47Migration{}).Precheck(ctx, nil, system, workspace, workspaceDB)
		require.ErrorContains(t, err, "failed to read the version")
	})
}

func TestV47AnnouncesAWorkspaceOnce(t *testing.T) {
	smtp := domain.EmailProvider{Kind: domain.EmailProviderKindSMTP}
	workspace := &domain.Workspace{ID: "ws", Settings: domain.WorkspaceSettings{MarketingEmailProviderID: "mail"},
		Integrations: domain.Integrations{{ID: "mail", Type: domain.IntegrationTypeEmail, EmailProvider: smtp}}}
	complete := *workspace
	complete.Settings.TransactionalEmailProviderID = "mail"
	for name, test := range map[string]struct {
		workspace                       *domain.Workspace
		relaunchable, refusals, planned int
		warnings                        int
	}{
		"nothing to say":                               {workspace: workspace},
		"failed emails and refusals":                   {workspace: &complete, relaunchable: 1, refusals: 2, planned: 3, warnings: 1},
		"a scheduled broadcast without an integration": {workspace: workspace, planned: 1, warnings: 1},
		"both": {workspace: workspace, refusals: 1, planned: 1, warnings: 2},
	} {
		t.Run(name, func(t *testing.T) {
			db, mock := newV47Mock(t)
			mock.ExpectQuery(`count\(DISTINCT source_id\)`).WillReturnRows(sqlmock.NewRows([]string{"broadcasts", "refusals", "scheduled"}).AddRow(test.relaunchable, test.refusals, test.planned))
			log := newRecordingLogger()
			m := &V47Migration{logger: log}
			require.NoError(t, m.announce(context.Background(), test.workspace, db))
			assert.True(t, m.announced["ws"])
			assert.Len(t, *log.logs, test.warnings)
		})
	}
}

func TestV47ScheduledAt(t *testing.T) {
	tokyo, err := time.LoadLocation("Asia/Tokyo")
	require.NoError(t, err)
	for schedule, want := range map[string]*time.Time{
		`{"is_scheduled": true, "scheduled_date": "2027-03-04", "scheduled_time": "10:30", "timezone": "Asia/Tokyo"}`: ptrTime(time.Date(2027, 3, 4, 10, 30, 0, 0, tokyo)),
		`{"is_scheduled": true, "scheduled_date": "2027-03-04", "scheduled_time": "10:30"}`:                           ptrTime(time.Date(2027, 3, 4, 10, 30, 0, 0, time.UTC)),
		`{"is_scheduled": true, "scheduled_date": "soon", "scheduled_time": "10:30"}`:                                 nil,
		`{}`:       nil,
		`null`:     nil,
		`not json`: nil,
	} {
		at := v47ScheduledAt([]byte(schedule))
		if want == nil {
			assert.Nil(t, at, schedule)
		} else if assert.NotNil(t, at, schedule) {
			assert.True(t, want.Equal(*at), "%s: %s", schedule, at)
		}
	}
}

func ptrTime(at time.Time) *time.Time { return &at }

func TestV47TimesKeepTheInstant(t *testing.T) {
	at := time.Date(2027, 3, 4, 10, 30, 0, 123456000, time.FixedZone("east", 3600))
	assert.Equal(t, []string{"2027-03-04T09:30:00.123456Z"}, v47Times([]time.Time{at}))
	assert.Empty(t, v47Times(nil))
}

// Requirements: SEND-109.
func TestV47TemplatesThatCannotBeReadRefuseNothing(t *testing.T) {
	db, mock := newV47Mock(t)
	mock.ExpectQuery(`FROM templates`).WillReturnRows(sqlmock.NewRows([]string{"id", "email", "translations"}).
		AddRow("good", `{"sender_id": "team"}`, nil).AddRow("broken", `[]`, nil).AddRow("untranslated", `{}`, `[]`))
	var waiting v47Broadcast
	waiting.status = string(domain.BroadcastStatusScheduled)
	waiting.settings.Test.Variations = []domain.BroadcastVariation{{TemplateID: "good"}, {TemplateID: "broken"}, {TemplateID: "untranslated"}}
	templates, err := v47ReadTemplates(context.Background(), db, []v47Broadcast{waiting})
	require.NoError(t, err)
	good, err := templates.GetTemplateByID(context.Background(), "ws", "good", 0)
	require.NoError(t, err)
	assert.Equal(t, "team", good.Email.SenderID)
	for _, id := range []string{"broken", "untranslated", "missing"} {
		_, err := templates.GetTemplateByID(context.Background(), "ws", id, 0)
		assert.Error(t, err, id)
	}
	none, err := v47ReadTemplates(context.Background(), db, []v47Broadcast{{status: "draft"}})
	require.NoError(t, err)
	assert.Empty(t, none)
}

// Requirements: SEND-192.
func TestV47ClassifiesTheBouncesAsTheEngineDoes(t *testing.T) {
	db, mock := newV47Mock(t)
	mock.ExpectQuery(`SELECT DISTINCT source, bounce_type`).WillReturnRows(sqlmock.NewRows([]string{"source", "type", "category", "diagnostic"}).
		AddRow("mailgun", "Failed", "permanent", "").AddRow("mailgun", "Failed", "temporary", "").AddRow("ses", "Transient", "MessageTooLarge", ""))
	mock.ExpectExec(`UPDATE v47_events`).WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), `{"hard_bounce","soft_bounce","other_bounce"}`).
		WillReturnResult(sqlmock.NewResult(0, 3))
	require.NoError(t, v47ClassifyBounces(context.Background(), db))

	mock.ExpectQuery(`SELECT DISTINCT source, bounce_type`).WillReturnRows(sqlmock.NewRows([]string{"source", "type", "category", "diagnostic"}))
	require.NoError(t, v47ClassifyBounces(context.Background(), db), "nothing to classify")
}

func TestV47RefusalStepsStopAtTheFirstFailure(t *testing.T) {
	db, mock := newV47Mock(t)
	mock.ExpectExec(regexp.QuoteMeta(`CREATE TEMPORARY TABLE v47_refusals`)).WillReturnError(errors.New("away"))
	err := v47ConvertRefusals(context.Background(), db, "", nil, &v47Summary{})
	require.ErrorContains(t, err, "failed to gather the bounces and complaints: away")
}

// The log of an upgrade names a workspace, and counts.
func TestV47SummaryNamesNobody(t *testing.T) {
	for name, value := range (v47Summary{}).fields("ws") {
		if name == "workspace_id" {
			assert.Equal(t, "ws", value)
			continue
		}
		switch value.(type) {
		case int64, int:
		default:
			t.Errorf("%s is a %T", name, value)
		}
		assert.False(t, strings.HasSuffix(name, "_id"))
	}
}
