package repository

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
)

var _ domain.TestSendRecorder = (*SendingRepository)(nil)

// recordTestSendTimeout bounds the write of a test that left: whoever asked for it may be gone.
const recordTestSendTimeout = 5 * time.Second

// RecordTestSend writes the history of a test that a provider took, with what an email of the queue announces.
// One whose contact was deleted meanwhile keeps nothing about them, and announces nothing. A test can also go to
// an address that is nobody's contact: only the webhooks tell it.
func (r *SendingRepository) RecordTestSend(ctx context.Context, workspaceID, secretKey, integrationID string, message *domain.MessageHistory) error {
	data, err := encryptMessageData(message.MessageData, secretKey)
	if err != nil {
		return fmt.Errorf("failed to encrypt message data: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTestSendTimeout)
	defer cancel()
	err = r.inTx(ctx, workspaceID, true, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, insertMessageHistorySQL, messageHistoryArgs(message, data)...); err != nil {
			return fmt.Errorf("failed to create message history: %w", err)
		}
		var contactID sql.NullString
		err := tx.QueryRowContext(ctx, `UPDATE message_history SET status = 'sent', delivery_state = 'none', integration_id = $2 WHERE id = $1 RETURNING contact_id`,
			message.ID, orNull(integrationID)).Scan(&contactID)
		if err != nil {
			return fmt.Errorf("failed to record the test as sent: %w", err)
		}
		if message.ContactID != nil && !contactID.Valid {
			return nil
		}
		return tellNews(ctx, tx, sendNews{
			messageID: message.ID, contactID: contactID.String, event: string(domain.MessageStatusSent), timeline: contactID.Valid, webhooks: true,
		})
	})
	if err == nil {
		r.tellNewsWaits(workspaceID)
	}
	return err
}
