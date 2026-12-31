package repository

import (
	"context"
	"errors"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/repository/testutil"
)

func TestCheckSecretKey(t *testing.T) {
	const (
		workspaces = `SELECT id, settings->>'encrypted_secret_key' FROM workspaces`
		settings   = `SELECT key, value FROM settings WHERE key LIKE`
		secrets    = `SELECT user_id, secret_encrypted FROM user_totp`
		unknown    = "a-key-nobody-listed-giving-32-bytes"
	)
	none := func() *sqlmock.Rows { return sqlmock.NewRows([]string{"id", "value"}) }
	// After a refusal, each other form of the key that a hint can name is tried too.
	refuse := func(expect func()) {
		expect()
		config.KeyHint(rotationCurrentKey, "SECRET_KEY", func(string) bool { expect(); return false })
	}
	for name, test := range map[string]struct {
		expect  func(sqlmock.Sqlmock)
		refusal string
	}{
		"nothing stored": {func(mock sqlmock.Sqlmock) {
			mock.ExpectQuery(workspaces).WillReturnRows(none())
			mock.ExpectQuery(settings).WillReturnRows(none())
			mock.ExpectQuery(secrets).WillReturnRows(none())
		}, ""},
		"a workspace it opens": {func(mock sqlmock.Sqlmock) {
			mock.ExpectQuery(workspaces).WillReturnRows(none().AddRow("ws", encryptFor(t, "ws", rotationCurrentKey)))
		}, ""},
		"a workspace it does not open": {func(mock sqlmock.Sqlmock) {
			refuse(func() {
				mock.ExpectQuery(workspaces).WillReturnRows(none().AddRow("ws", encryptFor(t, "ws", unknown)))
			})
		}, "SECRET_KEY does not open the workspace stored in the database"},
		"no workspace, a setting it does not open": {func(mock sqlmock.Sqlmock) {
			refuse(func() {
				mock.ExpectQuery(workspaces).WillReturnRows(none())
				mock.ExpectQuery(settings).WillReturnRows(none().AddRow("encrypted_smtp_password", encryptFor(t, "pass", unknown)))
			})
		}, "encrypted_smtp_password"},
		"a database that does not answer": {func(mock sqlmock.Sqlmock) {
			mock.ExpectQuery(workspaces).WillReturnError(errors.New("away"))
		}, "failed to check SECRET_KEY against the stored data"},
	} {
		t.Run(name, func(t *testing.T) {
			db, mock, cleanup := testutil.SetupMockDB(t)
			defer cleanup()
			test.expect(mock)
			err := CheckSecretKey(context.Background(), db, rotationCurrentKey, "SECRET_KEY")
			if test.refusal == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, test.refusal)
			}
			assert.NoError(t, mock.ExpectationsWereMet())
		})
	}
}
