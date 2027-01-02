package repository

import (
	"context"
	"database/sql/driver"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

// Requirements: SEND-145, SEND-180.
func TestTestSendIsRecordedWithWhatItAnnounces(t *testing.T) {
	contactID := sendingTestHolder
	for name, tt := range map[string]struct {
		contact driver.Value
		nobody  bool
		tells   bool
		fails   bool
	}{
		"a contact":            {contact: contactID, tells: true},
		"gone meanwhile":       {},
		"nobody's address":     {nobody: true, tells: true},
		"the news are refused": {contact: contactID, tells: true, fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			repo, mock := newSendingTestRepository(t)
			var told []string
			repo.OnNews(func(workspaceID string) { told = append(told, workspaceID) })
			mock.ExpectBegin()
			engineReady().expect(mock)
			mock.ExpectExec(`INSERT INTO message_history`).WillReturnResult(sqlmock.NewResult(0, 1))
			mock.ExpectQuery(`UPDATE message_history SET status = 'sent', delivery_state = 'none', integration_id = \$2`).WithArgs("msg", "tx").
				WillReturnRows(sqlmock.NewRows([]string{"contact_id"}).AddRow(tt.contact))
			if tt.tells {
				var told interface{} = contactID
				if tt.nobody {
					told = nil
				}
				news := mock.ExpectExec(`INSERT INTO outbox`).WithArgs("msg", told, "sent", nil, "", false, !tt.nobody, true, "{}")
				if tt.fails {
					news.WillReturnError(errSendingTest)
				} else {
					news.WillReturnResult(sqlmock.NewResult(0, 2))
				}
			}
			if tt.fails {
				mock.ExpectRollback()
			} else {
				mock.ExpectCommit()
			}
			// Whoever asked for the test closed the page: the email left all the same.
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			message := &domain.MessageHistory{
				ID: "msg", ContactID: &contactID, ContactEmail: "ada@example.test", MessageData: domain.MessageData{Data: domain.MapOfAny{"code": "42"}},
			}
			if tt.nobody {
				message.ContactID = nil
			}
			err := repo.RecordTestSend(ctx, "ws", "key", "tx", message)
			require.NoError(t, mock.ExpectationsWereMet())
			assert.Equal(t, tt.fails, err != nil)
			assert.Equal(t, tt.fails, len(told) == 0)
		})
	}
}
