package repository

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/Notifuse/notifuse/internal/database/schema"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/pkg/crypto"
	"github.com/Notifuse/notifuse/pkg/tracing"
	"github.com/lib/pq"
)

// MessageHistoryRepository implements domain.MessageHistoryRepository
type MessageHistoryRepository struct {
	workspaceRepo domain.WorkspaceRepository
}

// NewMessageHistoryRepository creates a new message history repository
func NewMessageHistoryRepository(workspaceRepo domain.WorkspaceRepository) *MessageHistoryRepository {
	return &MessageHistoryRepository{
		workspaceRepo: workspaceRepo,
	}
}

// encryptMessageData encrypts the Data field in MessageData
// Stores encrypted data as {"_encrypted": "hex_string"}
func encryptMessageData(data domain.MessageData, secretKey string) (domain.MessageData, error) {
	// If Data is empty or nil, return as-is
	if len(data.Data) == 0 {
		return data, nil
	}

	// Marshal the Data map to JSON
	jsonBytes, err := json.Marshal(data.Data)
	if err != nil {
		return data, fmt.Errorf("failed to marshal data for encryption: %w", err)
	}

	// Encrypt the JSON string
	encrypted, err := crypto.EncryptString(string(jsonBytes), secretKey)
	if err != nil {
		return data, fmt.Errorf("failed to encrypt data: %w", err)
	}

	// Create new MessageData with encrypted content
	encryptedData := domain.MessageData{
		Data:     map[string]interface{}{"_encrypted": encrypted},
		Metadata: data.Metadata, // Metadata is not encrypted
	}

	return encryptedData, nil
}

// decryptMessageData decrypts the Data field in MessageData
// Detects if data is encrypted by checking for "_encrypted" key
func decryptMessageData(data domain.MessageData, secretKey string) (domain.MessageData, error) {
	// Check if data is encrypted (contains "_encrypted" key)
	encryptedStr, isEncrypted := data.Data["_encrypted"]
	if !isEncrypted {
		// Data is not encrypted (legacy format), return as-is
		return data, nil
	}

	// Extract the encrypted string
	encryptedHex, ok := encryptedStr.(string)
	if !ok {
		return data, fmt.Errorf("encrypted data is not a string")
	}

	// Decrypt the hex string
	decrypted, err := crypto.DecryptFromHexString(encryptedHex, secretKey)
	if err != nil {
		// If decryption fails, return error (don't expose encrypted data)
		return data, fmt.Errorf("failed to decrypt data: %w", err)
	}

	// Unmarshal the decrypted JSON back to map
	var decryptedData map[string]interface{}
	if err := json.Unmarshal([]byte(decrypted), &decryptedData); err != nil {
		return data, fmt.Errorf("failed to unmarshal decrypted data: %w", err)
	}

	// Return MessageData with decrypted content
	return domain.MessageData{
		Data:     decryptedData,
		Metadata: data.Metadata,
	}, nil
}

// scanMessage scans a message history row including attachments and channel options
func scanMessage(scanner interface {
	Scan(dest ...interface{}) error
}, message *domain.MessageHistory) error {
	var attachmentsJSON []byte
	err := scanner.Scan(
		&message.ID,
		&message.ExternalID,
		&message.ContactEmail,
		&message.BroadcastID,
		&message.AutomationID,
		&message.TransactionalNotificationID,
		&message.ListID,
		&message.TemplateID,
		&message.TemplateVersion,
		&message.Channel,
		&message.StatusInfo,
		&message.MessageData,
		&message.ChannelOptions,
		&attachmentsJSON,
		&message.SentAt,
		&message.DeliveredAt,
		&message.FailedAt,
		&message.OpenedAt,
		&message.ClickedAt,
		&message.BouncedAt,
		&message.ComplainedAt,
		&message.UnsubscribedAt,
		&message.CreatedAt,
		&message.UpdatedAt,
		&message.OpensTracked,
		&message.ClicksTracked,
		&message.ContactID,
	)

	if err != nil {
		return err
	}

	// Unmarshal attachments if present
	if len(attachmentsJSON) > 0 {
		if err := json.Unmarshal(attachmentsJSON, &message.Attachments); err != nil {
			return fmt.Errorf("failed to unmarshal attachments: %w", err)
		}
	}

	return nil
}

// messageHistorySelectFields returns the common SELECT fields for message history queries
func messageHistorySelectFields() string {
	return `id, external_id, contact_email, broadcast_id, automation_id, transactional_notification_id, list_id, template_id, template_version,
			channel, status_info, message_data, channel_options, attachments, sent_at, delivered_at,
			failed_at, opened_at, clicked_at, bounced_at, complained_at,
			unsubscribed_at, created_at, updated_at, opens_tracked, clicks_tracked, contact_id`
}

// An open or a click is recorded only when the email carried the pixel or the
// redirect (the flag is NULL on a message sent before it existed) and the
// contact has not refused since. The redirect itself is never blocked.
//
// Nor is anything recorded on a message whose contact was erased: the redaction cleared
// its clicked_links (see DeleteForContact), and a later open or click would write
// timeline entries under the placeholder address, which no purge reaches, put the clicked
// URL back on the row, and start automations for the placeholder.
const (
	opensRecordableCondition = `opens_tracked IS NOT FALSE
			AND message_history.contact_email <> '` + redactedContactEmail + `'
			AND NOT EXISTS (SELECT 1 FROM contacts c WHERE c.id = message_history.contact_id AND c.tracking_opens_consent = 'denied')`
	clicksRecordableCondition = `clicks_tracked IS NOT FALSE
			AND message_history.contact_email <> '` + redactedContactEmail + `'
			AND NOT EXISTS (SELECT 1 FROM contacts c WHERE c.id = message_history.contact_id AND c.tracking_clicks_consent = 'denied')`
)

// Create adds a new message history record
// storedExternalID is the external_id a message is written with. An empty one is no key:
// stored as NULL, it stays out of the unique index, so two sends without a key never conflict.
func storedExternalID(externalID *string) *string {
	if externalID != nil && *externalID == "" {
		return nil
	}
	return externalID
}

// insertMessageHistorySQL writes a message. $28 is the contact it was sent to, NULL when the
// recipient is not a contact.
//
// The contact is locked FOR KEY SHARE until the statement commits. A deletion of that contact
// therefore waits for the message, and its erasure, which runs after the contact row is gone,
// reaches it by contact_id. When the contact is already gone, the erasure may have run: the
// message is written as the erasure would have left it (DeleteForContact), with neither the
// address, the contact id nor the personal content, so that nothing depends on a later purge.
// Such a row writes no timeline entry: it names no contact.
const insertMessageHistorySQL = `
		WITH recipient AS MATERIALIZED (
			SELECT c.id FROM contacts c WHERE c.id = $28::uuid FOR KEY SHARE
		), written AS (
			SELECT ($28::uuid IS NULL OR EXISTS (SELECT 1 FROM recipient)) AS kept
		)
		INSERT INTO message_history (
			id, external_id, contact_email, broadcast_id, automation_id, transactional_notification_id, list_id, template_id, template_version,
			channel, status_info, message_data, channel_options, attachments, sent_at, delivered_at,
			failed_at, opened_at, clicked_at, bounced_at, complained_at,
			unsubscribed_at, created_at, updated_at, smtp_message_id, opens_tracked, clicks_tracked, contact_id
		) VALUES (
			$1, $2, CASE WHEN (SELECT kept FROM written) THEN $3 ELSE '` + redactedContactEmail + `' END, $4, $5, $6, $7, $8, $9,
			$10, CASE WHEN (SELECT kept FROM written) THEN LEFT($11, 255) END,
			CASE WHEN (SELECT kept FROM written) THEN $12::jsonb ELSE '{}'::jsonb END,
			CASE WHEN (SELECT kept FROM written) THEN $13::jsonb END,
			CASE WHEN (SELECT kept FROM written) THEN $14::jsonb END, $15, $16,
			$17, $18, $19, $20, $21,
			$22, $23, $24, $25, $26, $27, (SELECT id FROM recipient)
		)
	`

// upsertMessageHistorySQL is insertMessageHistorySQL for a message that may already have its
// row: the outcome of the attempt replaces the one the row held.
const upsertMessageHistorySQL = insertMessageHistorySQL + `
		ON CONFLICT (id) DO UPDATE SET
			failed_at = EXCLUDED.failed_at,
			status_info = EXCLUDED.status_info,
			updated_at = EXCLUDED.updated_at,
			smtp_message_id = COALESCE(EXCLUDED.smtp_message_id, message_history.smtp_message_id),
			opens_tracked = COALESCE(EXCLUDED.opens_tracked, message_history.opens_tracked),
			clicks_tracked = COALESCE(EXCLUDED.clicks_tracked, message_history.clicks_tracked)
	`

// messageHistoryArgs are the arguments of insertMessageHistorySQL. data is the encrypted data of the message.
func messageHistoryArgs(message *domain.MessageHistory, data domain.MessageData) []interface{} {
	var attachments interface{}
	if len(message.Attachments) > 0 {
		attachments = message.Attachments
	}
	return []interface{}{
		message.ID,
		storedExternalID(message.ExternalID),
		message.ContactEmail,
		message.BroadcastID,
		message.AutomationID,
		message.TransactionalNotificationID,
		message.ListID,
		message.TemplateID,
		message.TemplateVersion,
		message.Channel,
		message.StatusInfo,
		data,
		message.ChannelOptions,
		attachments,
		message.SentAt,
		message.DeliveredAt,
		message.FailedAt,
		message.OpenedAt,
		message.ClickedAt,
		message.BouncedAt,
		message.ComplainedAt,
		message.UnsubscribedAt,
		message.CreatedAt,
		message.UpdatedAt,
		message.SMTPMessageID,
		message.OpensTracked,
		message.ClicksTracked,
		message.ContactID,
	}
}

func (r *MessageHistoryRepository) Create(ctx context.Context, workspaceID string, secretKey string, message *domain.MessageHistory) error {
	// Get the workspace database connection
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to get workspace connection: %w", err)
	}

	// Encrypt message data before storage
	encryptedMessageData, err := encryptMessageData(message.MessageData, secretKey)
	if err != nil {
		return fmt.Errorf("failed to encrypt message data: %w", err)
	}

	externalID := storedExternalID(message.ExternalID)

	_, err = workspaceDB.ExecContext(ctx, insertMessageHistorySQL, messageHistoryArgs(message, encryptedMessageData)...)

	if err != nil {
		// Match the SQLSTATE and the index, never the message: PostgreSQL translates error
		// text per lc_messages. A conflict on the id is another fault and stays an error.
		var pqErr *pq.Error
		if errors.As(err, &pqErr) && pqErr.Code == "23505" && pqErr.Constraint == schema.MessageHistoryExternalIDIndexName && externalID != nil {
			return &domain.ErrExternalIDTaken{ExternalID: *externalID}
		}
		return fmt.Errorf("failed to create message history: %w", err)
	}

	return nil
}

// Upsert creates or updates a message history record (for retry handling)
// On conflict, updates failed_at, status_info, and updated_at fields
func (r *MessageHistoryRepository) Upsert(ctx context.Context, workspaceID string, secretKey string, message *domain.MessageHistory) error {
	// Get the workspace database connection
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to get workspace connection: %w", err)
	}

	// Encrypt message data before storage
	encryptedMessageData, err := encryptMessageData(message.MessageData, secretKey)
	if err != nil {
		return fmt.Errorf("failed to encrypt message data: %w", err)
	}

	// Serialize attachments to JSON for storage
	var attachmentsJSON interface{}
	if len(message.Attachments) > 0 {
		attachmentsJSON = message.Attachments
	}

	_, err = workspaceDB.ExecContext(
		ctx,
		upsertMessageHistorySQL,
		message.ID,
		storedExternalID(message.ExternalID),
		message.ContactEmail,
		message.BroadcastID,
		message.AutomationID,
		message.TransactionalNotificationID,
		message.ListID,
		message.TemplateID,
		message.TemplateVersion,
		message.Channel,
		message.StatusInfo,
		encryptedMessageData,
		message.ChannelOptions,
		attachmentsJSON,
		message.SentAt,
		message.DeliveredAt,
		message.FailedAt,
		message.OpenedAt,
		message.ClickedAt,
		message.BouncedAt,
		message.ComplainedAt,
		message.UnsubscribedAt,
		message.CreatedAt,
		message.UpdatedAt,
		message.SMTPMessageID,
		message.OpensTracked,
		message.ClicksTracked,
		message.ContactID,
	)

	if err != nil {
		return fmt.Errorf("failed to upsert message history: %w", err)
	}

	return nil
}

// GetByExternalID retrieves a message history by external ID for idempotency checks
func (r *MessageHistoryRepository) GetByExternalID(ctx context.Context, workspaceID string, secretKey string, externalID string) (*domain.MessageHistory, error) {
	// Get the workspace database connection
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to get workspace connection: %w", err)
	}

	query := fmt.Sprintf(`SELECT %s FROM message_history WHERE external_id = $1`, messageHistorySelectFields())

	var message domain.MessageHistory
	err = scanMessage(workspaceDB.QueryRowContext(ctx, query, externalID), &message)

	if err != nil {
		if err == sql.ErrNoRows {
			return nil, fmt.Errorf("external_id %s: %w", externalID, domain.ErrMessageHistoryNotFound)
		}
		return nil, fmt.Errorf("failed to get message history by external_id: %w", err)
	}

	// Decrypt message data after reading from database
	decryptedMessageData, err := decryptMessageData(message.MessageData, secretKey)
	if err != nil {
		return nil, fmt.Errorf("failed to decrypt message data: %w", err)
	}
	message.MessageData = decryptedMessageData

	return &message, nil
}

// GetBySMTPMessageID looks up a send by its recipient-visible RFC Message-ID, used
// to match an inbound reply's In-Reply-To back to the originating send/journey.
// Returns (nil, nil) when there is no match. Only id, contact_email and
// automation_id are populated (no message_data, so no decryption is needed).
func (r *MessageHistoryRepository) GetBySMTPMessageID(ctx context.Context, workspaceID string, smtpMessageID string) (*domain.MessageHistory, error) {
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to get workspace connection: %w", err)
	}

	query := `SELECT id, contact_email, automation_id, contact_id FROM message_history
		WHERE smtp_message_id = $1 ORDER BY created_at DESC LIMIT 1`

	message := &domain.MessageHistory{SMTPMessageID: &smtpMessageID}
	err = workspaceDB.QueryRowContext(ctx, query, smtpMessageID).
		Scan(&message.ID, &message.ContactEmail, &message.AutomationID, &message.ContactID)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil // no stored send with this Message-ID → caller treats the reply as unmatched
		}
		return nil, fmt.Errorf("failed to get message history by smtp_message_id: %w", err)
	}
	return message, nil
}

// sentForList is the list a message mh was sent for, read with sentForListJoin as
// WasSentForList describes.
const (
	sentForList     = `COALESCE(mh.list_id, a.list_id)`
	sentForListJoin = `LEFT JOIN automations a ON a.id = mh.automation_id AND mh.list_id IS NULL`
)

// WasSentForList reports whether a message was sent to email for listID. Broadcast and
// automation sends record their list on the message, and that list decides, so an
// automation later moved to another list keeps its earlier emails tied to the old one.
// Automation messages stored before automations recorded their list have a NULL
// list_id; for those only, the automation's current list is read instead.
func (r *MessageHistoryRepository) WasSentForList(ctx context.Context, workspaceID, messageID, email, listID string) (bool, error) {
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return false, fmt.Errorf("failed to get workspace connection: %w", err)
	}

	query := `SELECT EXISTS (
		SELECT 1 FROM message_history mh
		` + sentForListJoin + `
		WHERE mh.id = $1 AND mh.contact_email = $2 AND ` + sentForList + ` = $3
	)`

	var sent bool
	if err := workspaceDB.QueryRowContext(ctx, query, messageID, email, listID).Scan(&sent); err != nil {
		return false, fmt.Errorf("failed to check the list of message %s: %w", messageID, err)
	}
	return sent, nil
}

// GetRenamedRecipient returns the contact message id was sent to, and the list written on
// the message, when the message went to email, that contact still exists and it no longer
// holds email: the contact an unsubscribe link of this message reaches besides the holder
// of its address. Only the message's own list_id counts: the list of its automation, read
// where a message stored none, may not be the one it was sent for. Both are empty when
// there is no such contact.
func (r *MessageHistoryRepository) GetRenamedRecipient(ctx context.Context, workspaceID, messageID, email string) (contactID, listID string, err error) {
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return "", "", fmt.Errorf("failed to get workspace connection: %w", err)
	}

	query := `SELECT mh.contact_id::text, mh.list_id
		FROM message_history mh
		JOIN contacts c ON c.id = mh.contact_id
		WHERE mh.id = $1 AND mh.contact_email = $2 AND mh.list_id IS NOT NULL AND c.email <> $2`

	err = workspaceDB.QueryRowContext(ctx, query, messageID, email).Scan(&contactID, &listID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	if err != nil {
		return "", "", fmt.Errorf("failed to read the recipient of message %s: %w", messageID, err)
	}
	return contactID, listID, nil
}

// HasRecentForTemplate reports whether an email built from templateID was sent to email at
// or after since. The row is written before the provider call and marked failed after it,
// so a failed send is left out: it must not hold back the next attempt.
func (r *MessageHistoryRepository) HasRecentForTemplate(ctx context.Context, workspaceID, email, templateID string, since time.Time) (bool, error) {
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return false, fmt.Errorf("failed to get workspace connection: %w", err)
	}

	query := `SELECT EXISTS (
		SELECT 1 FROM message_history
		WHERE contact_email = $1 AND template_id = $2 AND created_at >= $3 AND failed_at IS NULL
	)`

	var recent bool
	if err := workspaceDB.QueryRowContext(ctx, query, email, templateID, since).Scan(&recent); err != nil {
		return false, fmt.Errorf("failed to check recent sends of template %s: %w", templateID, err)
	}
	return recent, nil
}

// GetRecipientAndList returns who message id was sent to and the list it was sent for, read
// as WasSentForList reads it: for an automation message stored without its list, the
// automation's current list, which is not the email's when the automation was moved to
// another list since. The list is NULL for a transactional email. Only id, contact_email
// and list_id are populated. Returns (nil, nil) when there is no such message.
func (r *MessageHistoryRepository) GetRecipientAndList(ctx context.Context, workspaceID, id string) (*domain.MessageHistory, error) {
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to get workspace connection: %w", err)
	}

	query := `SELECT mh.contact_email, ` + sentForList + `
		FROM message_history mh
		` + sentForListJoin + `
		WHERE mh.id = $1`

	message := &domain.MessageHistory{ID: id}
	err = workspaceDB.QueryRowContext(ctx, query, id).Scan(&message.ContactEmail, &message.ListID)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to get the recipient and list of message %s: %w", id, err)
	}
	return message, nil
}

// GetForWebVersion reads what the web version of a message is rendered from. It reads
// only those columns, and decrypts message_data with the workspace's secret key.
func (r *MessageHistoryRepository) GetForWebVersion(ctx context.Context, workspaceID, secretKey, id string) (*domain.MessageHistory, error) {
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to get workspace connection: %w", err)
	}

	query := `SELECT id, broadcast_id, automation_id, template_id, template_version, message_data FROM message_history WHERE id = $1`

	message := &domain.MessageHistory{}
	err = workspaceDB.QueryRowContext(ctx, query, id).Scan(
		&message.ID, &message.BroadcastID, &message.AutomationID,
		&message.TemplateID, &message.TemplateVersion, &message.MessageData,
	)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to get message %s for its web version: %w", id, err)
	}

	message.MessageData, err = decryptMessageData(message.MessageData, secretKey)
	if err != nil {
		return nil, fmt.Errorf("failed to decrypt the data of message %s: %w", id, err)
	}
	return message, nil
}

// GetRecipients returns, for each of ids that names a message, the address it was sent to,
// in one query. Ids that name no message are absent from the map, as are the messages
// whose address an erasure redacted: they name no one.
func (r *MessageHistoryRepository) GetRecipients(ctx context.Context, workspaceID string, ids []string) (map[string]string, error) {
	recipients := map[string]string{}
	if len(ids) == 0 {
		return recipients, nil
	}

	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to get workspace connection: %w", err)
	}

	rows, err := workspaceDB.QueryContext(ctx,
		`SELECT id, contact_email FROM message_history WHERE id = ANY($1) AND contact_email <> $2`,
		pq.Array(ids), redactedContactEmail)
	if err != nil {
		return nil, fmt.Errorf("failed to get the recipients of messages: %w", err)
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var id, email string
		if err := rows.Scan(&id, &email); err != nil {
			return nil, fmt.Errorf("failed to scan the recipient of a message: %w", err)
		}
		recipients[id] = email
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to read the recipients of messages: %w", err)
	}
	return recipients, nil
}

// SetStatusesIfNotSet updates multiple message statuses in a single batch operation
// but only if the corresponding status timestamp is not already set. An unsubscribe is
// not recorded on a message whose address an erasure redacted: it would fire the
// message's email.unsubscribed events with the redacted address.
func (r *MessageHistoryRepository) SetStatusesIfNotSet(ctx context.Context, workspaceID string, updates []domain.MessageEventUpdate) error {
	// codecov:ignore:start
	ctx, span := tracing.StartServiceSpan(ctx, "MessageHistoryRepository", "SetStatusesIfNotSet")
	defer tracing.EndSpan(span, nil)
	tracing.AddAttribute(ctx, "workspaceID", workspaceID)
	tracing.AddAttribute(ctx, "updateCount", len(updates))
	// codecov:ignore:end

	if len(updates) == 0 {
		return nil
	}

	// Get the workspace database connection
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		// codecov:ignore:start
		tracing.MarkSpanError(ctx, err)
		// codecov:ignore:end
		return fmt.Errorf("failed to get workspace connection: %w", err)
	}

	// Group updates by status type for more efficient processing
	messageEventGroups := make(map[domain.MessageEvent][]domain.MessageEventUpdate)
	for _, update := range updates {
		messageEventGroups[update.Event] = append(messageEventGroups[update.Event], update)
	}

	now := time.Now().UTC()

	// Process each status group with a single query
	for messageEvent, groupUpdates := range messageEventGroups {
		// Determine which field to check and update based on status
		var field string
		switch messageEvent {
		case domain.MessageEventDelivered:
			field = "delivered_at"
		case domain.MessageEventFailed:
			field = "failed_at"
		case domain.MessageEventOpened:
			field = "opened_at"
		case domain.MessageEventClicked:
			field = "clicked_at"
		case domain.MessageEventBounced:
			field = "bounced_at"
		case domain.MessageEventComplained:
			field = "complained_at"
		case domain.MessageEventUnsubscribed:
			field = "unsubscribed_at"
		default:
			// codecov:ignore:start
			tracing.MarkSpanError(ctx, fmt.Errorf("invalid status: %s", messageEvent))
			// codecov:ignore:end
			return fmt.Errorf("invalid status: %s", messageEvent)
		}

		// Build VALUES clause for batch update with explicit timestamp casting and status_info
		valuesParts := make([]string, len(groupUpdates))
		args := []interface{}{now}

		for i, update := range groupUpdates {
			valuesParts[i] = fmt.Sprintf("($%d, $%d::TIMESTAMP WITH TIME ZONE, $%d)", len(args)+1, len(args)+2, len(args)+3)
			args = append(args, update.ID, update.Timestamp, update.StatusInfo)
		}

		valuesClause := strings.Join(valuesParts, ", ")

		// A caller can reach a message whose address an erasure redacted: in a race, when
		// the contact is erased after the caller read the message, such as while a
		// provider's unsubscribe is handled; or with none, when the erased address becomes
		// a contact again, back on the list, and unsubscribes with the link of an email sent
		// before the erasure, where the opt-out is recorded on the new contact's row, or its
		// bounce or complaint kept, and the email stays unmarked. Complaints, bounces and the
		// other statuses are recorded on such a message as before.
		redactedGuard := ""
		if messageEvent == domain.MessageEventUnsubscribed {
			args = append(args, redactedContactEmail)
			redactedGuard = fmt.Sprintf(" AND message_history.contact_email <> $%d", len(args))
		}

		query := fmt.Sprintf(`
			UPDATE message_history 
			SET %s = updates.timestamp, 
				status_info = COALESCE(LEFT(updates.status_info, 255), message_history.status_info), 
				updated_at = $1::TIMESTAMP WITH TIME ZONE
			FROM (VALUES %s) AS updates(id, timestamp, status_info)
			WHERE message_history.id = updates.id AND %s IS NULL%s
		`, field, valuesClause, field, redactedGuard)
		_, err = workspaceDB.ExecContext(ctx, query, args...)
		if err != nil {
			// codecov:ignore:start
			tracing.MarkSpanError(ctx, err)
			// codecov:ignore:end
			return fmt.Errorf("failed to batch update message statuses for status %s: %w", messageEvent, err)
		}
	}

	return nil
}

// clickedLinksSQL is clicked_links once the link $3 was clicked at $1, $4 telling whether the click was
// verified. A link that is not known yet is left out once an email has fifty of them.
const clickedLinksSQL = `CASE
			        -- known URL: bump count, refresh last_at
			        WHEN (CASE WHEN jsonb_typeof(clicked_links) = 'object' THEN clicked_links ELSE '{}'::jsonb END) ? $3 THEN
			            (CASE WHEN $4::boolean THEN
			                jsonb_set(
			                    jsonb_set(
			                        jsonb_set(clicked_links, ARRAY[$3, 'count'],
			                            to_jsonb(COALESCE((clicked_links #>> ARRAY[$3, 'count'])::int, 0) + 1)),
			                        ARRAY[$3, 'last_at'], to_jsonb($1::timestamptz)),
			                    ARRAY[$3, 'verified'], 'true'::jsonb)
			            ELSE
			                jsonb_set(
			                    jsonb_set(clicked_links, ARRAY[$3, 'count'],
			                        to_jsonb(COALESCE((clicked_links #>> ARRAY[$3, 'count'])::int, 0) + 1)),
			                    ARRAY[$3, 'last_at'], to_jsonb($1::timestamptz))
			            END)
			        -- new URL under the per-message cap (also self-heals malformed non-object values)
			        WHEN (SELECT COUNT(*) FROM jsonb_object_keys(CASE WHEN jsonb_typeof(clicked_links) = 'object' THEN clicked_links ELSE '{}'::jsonb END)) < 50 THEN
			            (CASE WHEN jsonb_typeof(clicked_links) = 'object' THEN clicked_links ELSE '{}'::jsonb END) || jsonb_build_object($3,
			                jsonb_build_object('count', 1,
			                    'first_at', to_jsonb($1::timestamptz),
			                    'last_at',  to_jsonb($1::timestamptz),
			                    'verified', $4::boolean))
			        -- at cap: leave map unchanged (bounds tuple width; repeat clicks rewrite ~1.4KB rows)
			        ELSE clicked_links
			    END`

// SetClicked records a click. verified says the link came from a token signed by the
// workspace, so the email really carried it: a link's first verified click marks its
// clicked_links entry verified, which makes the timeline trigger write email.link_clicked.
// An unverified click still counts, under its URL, in the per-link statistics.
func (r *MessageHistoryRepository) SetClicked(ctx context.Context, workspaceID, id string, timestamp time.Time, clickedURL string, verified bool) error {
	// Get the workspace database connection
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to get workspace connection: %w", err)
	}

	if clickedURL == "" {
		// First query: Update clicked_at if it's null
		clickQuery := `
			UPDATE message_history
			SET
				clicked_at = $1,
				updated_at = NOW()
			WHERE id = $2 AND clicked_at IS NULL
			AND ` + clicksRecordableCondition + `
		`

		_, err = workspaceDB.ExecContext(ctx, clickQuery, timestamp, id)
		if err != nil {
			return fmt.Errorf("failed to set clicked: %w", err)
		}
	} else {
		// First query: set clicked_at if null and upsert the per-URL click
		// counters in clicked_links. The opened_at backfill must stay in a
		// separate statement: the webhook trigger checks opened_at before
		// clicked_at in an ELSIF chain, so a single statement setting both
		// would swallow the email.clicked webhook.
		// Both CASE branches are jsonb_typeof-guarded: a malformed value
		// ('null'::jsonb or an array) would otherwise crash jsonb_set, and
		// `jsonb ? text` matches array elements so even the key-exists check
		// needs the guard. Malformed values self-heal into fresh objects.
		clickQuery := `
			UPDATE message_history
			SET
			    clicked_at = COALESCE(clicked_at, $1),
			    updated_at = NOW(),
			    clicked_links = ` + clickedLinksSQL + `
			WHERE id = $2
			AND ` + clicksRecordableCondition + `
		`

		_, err = workspaceDB.ExecContext(ctx, clickQuery, timestamp, id, clickedURL, verified)
		if err != nil {
			return fmt.Errorf("failed to set clicked: %w", err)
		}
	}

	// Second query: Update opened_at if it's null as a click means the message was opened
	openQuery := `
		UPDATE message_history
		SET
			opened_at = $1,
			updated_at = NOW()
		WHERE id = $2 AND opened_at IS NULL
			AND ` + opensRecordableCondition + `
	`

	_, err = workspaceDB.ExecContext(ctx, openQuery, timestamp, id)
	if err != nil {
		return fmt.Errorf("failed to set opened: %w", err)
	}

	return nil
}

func (r *MessageHistoryRepository) SetOpened(ctx context.Context, workspaceID, id string, timestamp time.Time) error {
	// Get the workspace database connection
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to get workspace connection: %w", err)
	}

	// First query: Update opened_at if it's null
	query := `
		UPDATE message_history
		SET
			opened_at = $1,
			updated_at = NOW()
		WHERE id = $2 AND opened_at IS NULL
			AND ` + opensRecordableCondition + `
	`

	_, err = workspaceDB.ExecContext(ctx, query, timestamp, id)
	if err != nil {
		return fmt.Errorf("failed to set opened: %w", err)
	}

	return nil
}

// applyMessageFilters adds the conditions of the messages.list filters, shared by
// ListMessages and CountMessages.
func applyMessageFilters(queryBuilder sq.SelectBuilder, params domain.MessageFilter) sq.SelectBuilder {
	// Apply filters using squirrel
	if params.ID != "" {
		queryBuilder = queryBuilder.Where(sq.Eq{"id": params.ID})
	}

	if params.ExternalID != "" {
		queryBuilder = queryBuilder.Where(sq.Eq{"external_id": params.ExternalID})
	}

	if params.ListID != "" {
		// Check if the list_id matches the specified list ID
		queryBuilder = queryBuilder.Where(sq.Eq{"list_id": params.ListID})
	}

	if params.Channel != "" {
		queryBuilder = queryBuilder.Where(sq.Eq{"channel": params.Channel})
	}

	if params.ContactEmail != "" {
		queryBuilder = queryBuilder.Where(sq.Eq{"contact_email": params.ContactEmail})
	}

	if params.ContactID != "" {
		queryBuilder = queryBuilder.Where(sq.Expr("contact_id = ?::uuid", params.ContactID))
	}

	if params.BroadcastID != "" {
		queryBuilder = queryBuilder.Where(sq.Eq{"broadcast_id": params.BroadcastID})
	}

	if params.AutomationID != "" {
		queryBuilder = queryBuilder.Where(sq.Eq{"automation_id": params.AutomationID})
	}

	if params.TransactionalNotificationID != "" {
		queryBuilder = queryBuilder.Where(sq.Eq{"transactional_notification_id": params.TransactionalNotificationID})
	}

	if params.TemplateID != "" {
		queryBuilder = queryBuilder.Where(sq.Eq{"template_id": params.TemplateID})
	}

	// The exact key per-link statistics group by. The jsonb ? operator (?? to the query
	// builder, which reads a lone ? as a placeholder) rather than "-> key IS NOT NULL":
	// PostgreSQL has a selectivity estimate for ?, and none for an expression, which it
	// assumes almost every row matches. With that guess and the page LIMIT, it walked the
	// created_at index over the whole table for a little-clicked link, where the other
	// filters of this list read the broadcast's messages. ? is also true for an array or
	// a string holding the key, hence the object guard.
	if params.ClickedURL != "" {
		queryBuilder = queryBuilder.Where("jsonb_typeof(clicked_links) = 'object' AND clicked_links ?? ?", params.ClickedURL)
	}

	if params.IsSent != nil {
		if *params.IsSent {
			queryBuilder = queryBuilder.Where(sq.NotEq{"sent_at": nil})
		} else {
			queryBuilder = queryBuilder.Where(sq.Eq{"sent_at": nil})
		}
	}

	if params.IsDelivered != nil {
		if *params.IsDelivered {
			queryBuilder = queryBuilder.Where(sq.NotEq{"delivered_at": nil})
		} else {
			queryBuilder = queryBuilder.Where(sq.Eq{"delivered_at": nil})
		}
	}

	if params.IsFailed != nil {
		if *params.IsFailed {
			queryBuilder = queryBuilder.Where(sq.NotEq{"failed_at": nil})
		} else {
			queryBuilder = queryBuilder.Where(sq.Eq{"failed_at": nil})
		}
	}

	if params.IsOpened != nil {
		if *params.IsOpened {
			queryBuilder = queryBuilder.Where(sq.NotEq{"opened_at": nil})
		} else {
			queryBuilder = queryBuilder.Where(sq.Eq{"opened_at": nil})
		}
	}

	if params.IsClicked != nil {
		if *params.IsClicked {
			queryBuilder = queryBuilder.Where(sq.NotEq{"clicked_at": nil})
		} else {
			queryBuilder = queryBuilder.Where(sq.Eq{"clicked_at": nil})
		}
	}

	if params.IsBounced != nil {
		if *params.IsBounced {
			queryBuilder = queryBuilder.Where(sq.NotEq{"bounced_at": nil})
		} else {
			queryBuilder = queryBuilder.Where(sq.Eq{"bounced_at": nil})
		}
	}

	if params.IsComplained != nil {
		if *params.IsComplained {
			queryBuilder = queryBuilder.Where(sq.NotEq{"complained_at": nil})
		} else {
			queryBuilder = queryBuilder.Where(sq.Eq{"complained_at": nil})
		}
	}

	if params.IsUnsubscribed != nil {
		if *params.IsUnsubscribed {
			queryBuilder = queryBuilder.Where(sq.NotEq{"unsubscribed_at": nil})
		} else {
			queryBuilder = queryBuilder.Where(sq.Eq{"unsubscribed_at": nil})
		}
	}

	// Time range filters
	if params.SentAfter != nil {
		queryBuilder = queryBuilder.Where(sq.GtOrEq{"sent_at": params.SentAfter})
	}

	if params.SentBefore != nil {
		queryBuilder = queryBuilder.Where(sq.LtOrEq{"sent_at": params.SentBefore})
	}

	if params.UpdatedAfter != nil {
		queryBuilder = queryBuilder.Where(sq.GtOrEq{"updated_at": params.UpdatedAfter})
	}

	if params.UpdatedBefore != nil {
		queryBuilder = queryBuilder.Where(sq.LtOrEq{"updated_at": params.UpdatedBefore})
	}

	// The order of the analytics origin dimension: a broadcast ID first, then an automation
	// ID, then a notification ID. Some automation emails also carry a notification ID (the
	// upgrade to 28.0 gave them one): they are the automation's.
	switch params.Origin {
	case domain.MessageOriginBroadcast:
		queryBuilder = queryBuilder.Where(sq.NotEq{"broadcast_id": nil})
	case domain.MessageOriginAutomation:
		queryBuilder = queryBuilder.Where(sq.And{sq.NotEq{"automation_id": nil}, sq.Eq{"broadcast_id": nil}})
	case domain.MessageOriginTransactional:
		queryBuilder = queryBuilder.Where(sq.And{sq.NotEq{"transactional_notification_id": nil}, sq.Eq{"automation_id": nil}, sq.Eq{"broadcast_id": nil}})
	case domain.MessageOriginOther:
		queryBuilder = queryBuilder.Where(sq.Eq{"broadcast_id": nil, "automation_id": nil, "transactional_notification_id": nil})
	}

	if params.CreatedAfter != nil {
		queryBuilder = queryBuilder.Where(sq.GtOrEq{"created_at": params.CreatedAfter})
	}

	if params.CreatedBefore != nil {
		queryBuilder = queryBuilder.Where(sq.LtOrEq{"created_at": params.CreatedBefore})
	}

	return queryBuilder
}

// CountMessages counts the messages matching the filter, in total and by status. Each
// status count follows the is_*=true filter of the same name.
func (r *MessageHistoryRepository) CountMessages(ctx context.Context, workspaceID string, filter domain.MessageFilter) (*domain.MessageCounts, error) {
	// codecov:ignore:start
	ctx, span := tracing.StartServiceSpan(ctx, "MessageHistoryRepository", "CountMessages")
	defer tracing.EndSpan(span, nil)
	tracing.AddAttribute(ctx, "workspaceID", workspaceID)
	// codecov:ignore:end

	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		// codecov:ignore:start
		tracing.MarkSpanError(ctx, err)
		// codecov:ignore:end
		return nil, fmt.Errorf("failed to get workspace connection: %w", err)
	}

	psql := sq.StatementBuilder.PlaceholderFormat(sq.Dollar)
	queryBuilder := applyMessageFilters(psql.Select(
		"COUNT(*)",
		"COUNT(*) FILTER (WHERE delivered_at IS NOT NULL)",
		"COUNT(*) FILTER (WHERE opened_at IS NOT NULL)",
		"COUNT(*) FILTER (WHERE clicked_at IS NOT NULL)",
		"COUNT(*) FILTER (WHERE bounced_at IS NOT NULL)",
		"COUNT(*) FILTER (WHERE failed_at IS NOT NULL)",
		"COUNT(*) FILTER (WHERE complained_at IS NOT NULL)",
	).From("message_history"), filter)

	query, args, err := queryBuilder.ToSql()
	if err != nil {
		// codecov:ignore:start
		tracing.MarkSpanError(ctx, err)
		// codecov:ignore:end
		return nil, fmt.Errorf("failed to build count query: %w", err)
	}

	var counts domain.MessageCounts
	if err := workspaceDB.QueryRowContext(ctx, query, args...).Scan(
		&counts.Total, &counts.Delivered, &counts.Opened, &counts.Clicked,
		&counts.Bounced, &counts.Failed, &counts.Complained,
	); err != nil {
		// codecov:ignore:start
		tracing.MarkSpanError(ctx, err)
		// codecov:ignore:end
		return nil, fmt.Errorf("failed to count messages: %w", err)
	}
	return &counts, nil
}

// ListMessages retrieves message history with cursor-based pagination and filtering
func (r *MessageHistoryRepository) ListMessages(ctx context.Context, workspaceID string, secretKey string, params domain.MessageListParams) ([]*domain.MessageHistory, string, error) {
	// codecov:ignore:start
	ctx, span := tracing.StartServiceSpan(ctx, "MessageHistoryRepository", "ListMessages")
	defer tracing.EndSpan(span, nil)
	tracing.AddAttribute(ctx, "workspaceID", workspaceID)
	// codecov:ignore:end

	// Get the workspace database connection
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		// codecov:ignore:start
		tracing.MarkSpanError(ctx, err)
		// codecov:ignore:end
		return nil, "", fmt.Errorf("failed to get workspace connection: %w", err)
	}

	// Set a reasonable default limit if not provided
	limit := params.Limit
	if limit <= 0 {
		limit = 20
	}

	// Use squirrel to build the query with placeholders
	psql := sq.StatementBuilder.PlaceholderFormat(sq.Dollar)
	queryBuilder := psql.Select(
		"id", "external_id", "contact_email", "broadcast_id", "automation_id", "transactional_notification_id", "list_id", "template_id", "template_version",
		"channel", "status_info", "message_data", "channel_options", "attachments", "sent_at", "delivered_at",
		"failed_at", "opened_at", "clicked_at", "bounced_at", "complained_at",
		"unsubscribed_at", "created_at", "updated_at", "opens_tracked", "clicks_tracked", "contact_id",
	).From("message_history")

	queryBuilder = applyMessageFilters(queryBuilder, params.Filter())

	column, desc, err := params.EffectiveOrder()
	if err != nil {
		// codecov:ignore:start
		tracing.MarkSpanError(ctx, err)
		// codecov:ignore:end
		return nil, "", err
	}
	defaultOrder := column == "created_at" && desc

	// Handle cursor-based pagination
	if !defaultOrder {
		queryBuilder, err = applyOrderedPage(queryBuilder, params.Cursor, column, desc)
		if err != nil {
			// codecov:ignore:start
			tracing.MarkSpanError(ctx, err)
			// codecov:ignore:end
			return nil, "", err
		}
	} else if params.Cursor != "" {
		// Decode the base64 cursor
		decodedCursor, err := base64.StdEncoding.DecodeString(params.Cursor)
		if err != nil {
			// codecov:ignore:start
			tracing.MarkSpanError(ctx, err)
			// codecov:ignore:end
			return nil, "", fmt.Errorf("%w encoding: %v", domain.ErrInvalidCursor, err)
		}

		// Parse the compound cursor (timestamp~id)
		cursorStr := string(decodedCursor)
		cursorParts := strings.Split(cursorStr, "~")
		if len(cursorParts) != 2 {
			// codecov:ignore:start
			tracing.MarkSpanError(ctx, fmt.Errorf("invalid cursor format"))
			// codecov:ignore:end
			return nil, "", fmt.Errorf("%w format: expected timestamp~id", domain.ErrInvalidCursor)
		}

		cursorTime, err := time.Parse(time.RFC3339Nano, cursorParts[0])
		if err != nil {
			// codecov:ignore:start
			tracing.MarkSpanError(ctx, err)
			// codecov:ignore:end
			return nil, "", fmt.Errorf("%w timestamp format: %v", domain.ErrInvalidCursor, err)
		}

		cursorID := cursorParts[1]

		// Query for messages before the cursor (newer messages first)
		// Either created_at is less than cursor time
		// OR created_at equals cursor time AND id is less than cursor id
		queryBuilder = queryBuilder.Where(
			sq.Or{
				sq.Lt{"created_at": cursorTime},
				sq.And{
					sq.Eq{"created_at": cursorTime},
					sq.Lt{"id": cursorID},
				},
			},
		)
		queryBuilder = queryBuilder.OrderBy("created_at DESC", "id DESC")
	} else {
		// Default ordering when no cursor is provided - most recent first
		queryBuilder = queryBuilder.OrderBy("created_at DESC", "id DESC")
	}

	// Add limit
	queryBuilder = queryBuilder.Limit(uint64(limit + 1)) // Fetch one extra to determine if there are more results

	// Execute the query
	query, args, err := queryBuilder.ToSql()
	if err != nil {
		// codecov:ignore:start
		tracing.MarkSpanError(ctx, err)
		// codecov:ignore:end
		return nil, "", fmt.Errorf("failed to build query: %w", err)
	}

	rows, err := workspaceDB.QueryContext(ctx, query, args...)
	if err != nil {
		// codecov:ignore:start
		tracing.MarkSpanError(ctx, err)
		// codecov:ignore:end
		return nil, "", fmt.Errorf("failed to query message history: %w", err)
	}
	defer func() { _ = rows.Close() }()

	messages := []*domain.MessageHistory{}
	for rows.Next() {
		message := &domain.MessageHistory{}
		var externalID sql.NullString
		var broadcastID sql.NullString
		var automationID sql.NullString
		var transactionalNotificationID sql.NullString
		var statusInfo sql.NullString
		var attachmentsJSON []byte
		var deliveredAt, failedAt, openedAt, clickedAt, bouncedAt, complainedAt, unsubscribedAt sql.NullTime

		err := rows.Scan(
			&message.ID, &externalID, &message.ContactEmail, &broadcastID, &automationID, &transactionalNotificationID, &message.ListID, &message.TemplateID, &message.TemplateVersion,
			&message.Channel, &statusInfo, &message.MessageData, &message.ChannelOptions, &attachmentsJSON,
			&message.SentAt, &deliveredAt, &failedAt, &openedAt,
			&clickedAt, &bouncedAt, &complainedAt, &unsubscribedAt,
			&message.CreatedAt, &message.UpdatedAt,
			&message.OpensTracked, &message.ClicksTracked, &message.ContactID,
		)

		if err != nil {
			// codecov:ignore:start
			tracing.MarkSpanError(ctx, err)
			// codecov:ignore:end
			return nil, "", fmt.Errorf("failed to scan message history row: %w", err)
		}

		// Convert nullable fields
		if externalID.Valid {
			message.ExternalID = &externalID.String
		}

		if broadcastID.Valid {
			message.BroadcastID = &broadcastID.String
		}

		if automationID.Valid {
			message.AutomationID = &automationID.String
		}

		if transactionalNotificationID.Valid {
			message.TransactionalNotificationID = &transactionalNotificationID.String
		}

		if statusInfo.Valid {
			message.StatusInfo = &statusInfo.String
		}

		if deliveredAt.Valid {
			message.DeliveredAt = &deliveredAt.Time
		}

		if failedAt.Valid {
			message.FailedAt = &failedAt.Time
		}

		if openedAt.Valid {
			message.OpenedAt = &openedAt.Time
		}

		if clickedAt.Valid {
			message.ClickedAt = &clickedAt.Time
		}

		if bouncedAt.Valid {
			message.BouncedAt = &bouncedAt.Time
		}

		if complainedAt.Valid {
			message.ComplainedAt = &complainedAt.Time
		}

		if unsubscribedAt.Valid {
			message.UnsubscribedAt = &unsubscribedAt.Time
		}

		// Unmarshal attachments if present
		if len(attachmentsJSON) > 0 {
			if err := json.Unmarshal(attachmentsJSON, &message.Attachments); err != nil {
				// codecov:ignore:start
				tracing.MarkSpanError(ctx, err)
				// codecov:ignore:end
				return nil, "", fmt.Errorf("failed to unmarshal attachments: %w", err)
			}
		}

		// Decrypt message data after reading from database
		decryptedMessageData, err := decryptMessageData(message.MessageData, secretKey)
		if err != nil {
			// codecov:ignore:start
			tracing.MarkSpanError(ctx, err)
			// codecov:ignore:end
			return nil, "", fmt.Errorf("failed to decrypt message data: %w", err)
		}
		message.MessageData = decryptedMessageData

		messages = append(messages, message)
	}

	if err = rows.Err(); err != nil {
		// codecov:ignore:start
		tracing.MarkSpanError(ctx, err)
		// codecov:ignore:end
		return nil, "", fmt.Errorf("error iterating message history rows: %w", err)
	}

	// Determine if we have more results and generate cursor
	var nextCursor string

	// Check if we got an extra result, which indicates there are more results
	hasMore := len(messages) > limit
	if hasMore {
		// Remove the extra item
		messages = messages[:limit]
	}

	// Generate the next cursor based on the last item if we have results
	if len(messages) > 0 && hasMore {
		lastMessage := messages[len(messages)-1]
		// Use RFC3339Nano to preserve sub-second precision and avoid skipping messages
		// created within the same second (bulk broadcast sends share a created_at second)
		if defaultOrder {
			cursorStr := fmt.Sprintf("%s~%s", lastMessage.CreatedAt.Format(time.RFC3339Nano), lastMessage.ID)
			nextCursor = base64.StdEncoding.EncodeToString([]byte(cursorStr))
		} else {
			nextCursor = encodeOrderedCursor(column, desc, messageDate(lastMessage, column), lastMessage.ID)
		}
	}

	return messages, nextCursor, nil
}

// applyOrderedPage sorts the messages by one of their dates in an order other than the
// default (created_at descending). Messages without that date are left out, and the page
// after the cursor starts past the cursor's row by a (date, id) row comparison. column
// comes from domain.MessageOrderColumns, never from the caller's text.
func applyOrderedPage(queryBuilder sq.SelectBuilder, cursor, column string, desc bool) (sq.SelectBuilder, error) {
	direction, comparison := "ASC", ">"
	if desc {
		direction, comparison = "DESC", "<"
	}
	queryBuilder = queryBuilder.Where(sq.NotEq{column: nil})
	if cursor != "" {
		at, id, err := decodeOrderedCursor(cursor, column, desc)
		if err != nil {
			return queryBuilder, err
		}
		queryBuilder = queryBuilder.Where(sq.Expr("("+column+", id) "+comparison+" (?, ?)", at, id))
	}
	return queryBuilder.OrderBy(column+" "+direction, "id "+direction), nil
}

func orderName(desc bool) string {
	if desc {
		return "desc"
	}
	return "asc"
}

// encodeOrderedCursor writes the cursor of an order other than the default:
// <column>~<asc|desc>~<date>~<id>. The date keeps its sub-second digits, as the default
// cursor does, so that messages of the same second are neither skipped nor repeated.
func encodeOrderedCursor(column string, desc bool, at time.Time, id string) string {
	raw := strings.Join([]string{column, orderName(desc), at.UTC().Format(time.RFC3339Nano), id}, "~")
	return base64.StdEncoding.EncodeToString([]byte(raw))
}

// decodeOrderedCursor reads a cursor of encodeOrderedCursor, and refuses one written for
// another order.
func decodeOrderedCursor(cursor, column string, desc bool) (time.Time, string, error) {
	decoded, err := base64.StdEncoding.DecodeString(cursor)
	if err != nil {
		return time.Time{}, "", fmt.Errorf("%w encoding: %v", domain.ErrInvalidCursor, err)
	}
	parts := strings.SplitN(string(decoded), "~", 4)
	if len(parts) != 4 || parts[0] != column || parts[1] != orderName(desc) {
		return time.Time{}, "", fmt.Errorf("%w format: the cursor belongs to another order", domain.ErrInvalidCursor)
	}
	at, err := time.Parse(time.RFC3339Nano, parts[2])
	if err != nil {
		return time.Time{}, "", fmt.Errorf("%w timestamp format: %v", domain.ErrInvalidCursor, err)
	}
	return at, parts[3], nil
}

// messageDate returns the date of a message that column names. A message read by
// applyOrderedPage has that date.
func messageDate(message *domain.MessageHistory, column string) time.Time {
	var at *time.Time
	switch column {
	case "sent_at":
		return message.SentAt
	case "delivered_at":
		at = message.DeliveredAt
	case "opened_at":
		at = message.OpenedAt
	case "clicked_at":
		at = message.ClickedAt
	case "bounced_at":
		at = message.BouncedAt
	case "complained_at":
		at = message.ComplainedAt
	case "unsubscribed_at":
		at = message.UnsubscribedAt
	case "failed_at":
		at = message.FailedAt
	default:
		return message.CreatedAt
	}
	if at == nil {
		return time.Time{}
	}
	return *at
}

func (r *MessageHistoryRepository) GetBroadcastStats(ctx context.Context, workspaceID string, id string) (*domain.MessageHistoryStatusSum, error) {
	// codecov:ignore:start
	ctx, span := tracing.StartServiceSpan(ctx, "MessageHistoryRepository", "GetBroadcastStats")
	defer tracing.EndSpan(span, nil)
	tracing.AddAttribute(ctx, "workspaceID", workspaceID)
	tracing.AddAttribute(ctx, "broadcastID", id)
	// codecov:ignore:end

	// Get the workspace database connection
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		// codecov:ignore:start
		tracing.MarkSpanError(ctx, err)
		// codecov:ignore:end
		return nil, fmt.Errorf("failed to get workspace connection: %w", err)
	}

	// MessageEventSent         MessageEvent = "sent"
	// MessageEventDelivered    MessageEvent = "delivered"
	// MessageEventFailed       MessageEvent = "failed"
	// MessageEventOpened       MessageEvent = "opened"
	// MessageEventClicked      MessageEvent = "clicked"
	// MessageEventBounced      MessageEvent = "bounced"
	// MessageEventComplained   MessageEvent = "complained"
	// MessageEventUnsubscribed MessageEvent = "unsubscribed"

	query := `
		SELECT 
			SUM(CASE WHEN sent_at IS NOT NULL AND failed_at IS NULL THEN 1 ELSE 0 END) as total_sent,
			SUM(CASE WHEN delivered_at IS NOT NULL THEN 1 ELSE 0 END) as total_delivered,
			SUM(CASE WHEN failed_at IS NOT NULL THEN 1 ELSE 0 END) as total_failed,
			SUM(CASE WHEN opened_at IS NOT NULL THEN 1 ELSE 0 END) as total_opened,
			SUM(CASE WHEN clicked_at IS NOT NULL THEN 1 ELSE 0 END) as total_clicked,
			SUM(CASE WHEN bounced_at IS NOT NULL THEN 1 ELSE 0 END) as total_bounced,
			SUM(CASE WHEN complained_at IS NOT NULL THEN 1 ELSE 0 END) as total_complained,
			SUM(CASE WHEN unsubscribed_at IS NOT NULL THEN 1 ELSE 0 END) as total_unsubscribed,
			SUM(CASE WHEN sent_at IS NOT NULL AND failed_at IS NULL AND opens_tracked IS NOT FALSE THEN 1 ELSE 0 END) as total_opens_tracked,
			SUM(CASE WHEN sent_at IS NOT NULL AND failed_at IS NULL AND clicks_tracked IS NOT FALSE THEN 1 ELSE 0 END) as total_clicks_tracked
		FROM message_history
		WHERE broadcast_id = $1
	`

	row := workspaceDB.QueryRowContext(ctx, query, id)
	stats := &domain.MessageHistoryStatusSum{}

	// Use NullInt64 to handle NULL values from database
	var totalSent, totalDelivered, totalFailed, totalOpened sql.NullInt64
	var totalClicked, totalBounced, totalComplained, totalUnsubscribed sql.NullInt64
	var totalOpensTracked, totalClicksTracked sql.NullInt64

	err = row.Scan(
		&totalSent,
		&totalDelivered,
		&totalFailed,
		&totalOpened,
		&totalClicked,
		&totalBounced,
		&totalComplained,
		&totalUnsubscribed,
		&totalOpensTracked,
		&totalClicksTracked,
	)

	if err != nil {
		if err == sql.ErrNoRows {
			return stats, nil // Return empty stats (all zeros)
		}
		// codecov:ignore:start
		tracing.MarkSpanError(ctx, err)
		// codecov:ignore:end
		return nil, fmt.Errorf("failed to get broadcast stats: %w", err)
	}

	// Convert nullable values to integers (use 0 for NULL values)
	if totalSent.Valid {
		stats.TotalSent = int(totalSent.Int64)
	}
	if totalDelivered.Valid {
		stats.TotalDelivered = int(totalDelivered.Int64)
	}
	if totalFailed.Valid {
		stats.TotalFailed = int(totalFailed.Int64)
	}
	if totalOpened.Valid {
		stats.TotalOpened = int(totalOpened.Int64)
	}
	if totalClicked.Valid {
		stats.TotalClicked = int(totalClicked.Int64)
	}
	if totalBounced.Valid {
		stats.TotalBounced = int(totalBounced.Int64)
	}
	if totalComplained.Valid {
		stats.TotalComplained = int(totalComplained.Int64)
	}
	if totalUnsubscribed.Valid {
		stats.TotalUnsubscribed = int(totalUnsubscribed.Int64)
	}
	stats.TotalOpensTracked = int(totalOpensTracked.Int64)
	stats.TotalClicksTracked = int(totalClicksTracked.Int64)

	return stats, nil
}

// GetBroadcastVariationStats retrieves statistics for a specific variation of a broadcast
func (r *MessageHistoryRepository) GetBroadcastVariationStats(ctx context.Context, workspaceID string, broadcastID, templateID string) (*domain.MessageHistoryStatusSum, error) {
	// codecov:ignore:start
	ctx, span := tracing.StartServiceSpan(ctx, "MessageHistoryRepository", "GetBroadcastVariationStats")
	defer tracing.EndSpan(span, nil)
	tracing.AddAttribute(ctx, "workspaceID", workspaceID)
	tracing.AddAttribute(ctx, "broadcastID", broadcastID)
	tracing.AddAttribute(ctx, "templateID", templateID)
	// codecov:ignore:end

	// Get the workspace database connection
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		// codecov:ignore:start
		tracing.MarkSpanError(ctx, err)
		// codecov:ignore:end
		return nil, fmt.Errorf("failed to get workspace connection: %w", err)
	}

	query := `
		SELECT 
			SUM(CASE WHEN sent_at IS NOT NULL AND failed_at IS NULL THEN 1 ELSE 0 END) as total_sent,
			SUM(CASE WHEN delivered_at IS NOT NULL THEN 1 ELSE 0 END) as total_delivered,
			SUM(CASE WHEN failed_at IS NOT NULL THEN 1 ELSE 0 END) as total_failed,
			SUM(CASE WHEN opened_at IS NOT NULL THEN 1 ELSE 0 END) as total_opened,
			SUM(CASE WHEN clicked_at IS NOT NULL THEN 1 ELSE 0 END) as total_clicked,
			SUM(CASE WHEN bounced_at IS NOT NULL THEN 1 ELSE 0 END) as total_bounced,
			SUM(CASE WHEN complained_at IS NOT NULL THEN 1 ELSE 0 END) as total_complained,
			SUM(CASE WHEN unsubscribed_at IS NOT NULL THEN 1 ELSE 0 END) as total_unsubscribed,
			SUM(CASE WHEN sent_at IS NOT NULL AND failed_at IS NULL AND opens_tracked IS NOT FALSE THEN 1 ELSE 0 END) as total_opens_tracked,
			SUM(CASE WHEN sent_at IS NOT NULL AND failed_at IS NULL AND clicks_tracked IS NOT FALSE THEN 1 ELSE 0 END) as total_clicks_tracked
		FROM message_history
		WHERE broadcast_id = $1 AND template_id = $2
	`

	row := workspaceDB.QueryRowContext(ctx, query, broadcastID, templateID)
	stats := &domain.MessageHistoryStatusSum{}

	// Use NullInt64 to handle NULL values from database
	var totalSent, totalDelivered, totalFailed, totalOpened sql.NullInt64
	var totalClicked, totalBounced, totalComplained, totalUnsubscribed sql.NullInt64
	var totalOpensTracked, totalClicksTracked sql.NullInt64

	err = row.Scan(
		&totalSent,
		&totalDelivered,
		&totalFailed,
		&totalOpened,
		&totalClicked,
		&totalBounced,
		&totalComplained,
		&totalUnsubscribed,
		&totalOpensTracked,
		&totalClicksTracked,
	)

	if err != nil {
		if err == sql.ErrNoRows {
			return stats, nil // Return empty stats (all zeros)
		}
		// codecov:ignore:start
		tracing.MarkSpanError(ctx, err)
		// codecov:ignore:end
		return nil, fmt.Errorf("failed to get broadcast variation stats: %w", err)
	}

	// Convert nullable values to integers (use 0 for NULL values)
	if totalSent.Valid {
		stats.TotalSent = int(totalSent.Int64)
	}
	if totalDelivered.Valid {
		stats.TotalDelivered = int(totalDelivered.Int64)
	}
	if totalFailed.Valid {
		stats.TotalFailed = int(totalFailed.Int64)
	}
	if totalOpened.Valid {
		stats.TotalOpened = int(totalOpened.Int64)
	}
	if totalClicked.Valid {
		stats.TotalClicked = int(totalClicked.Int64)
	}
	if totalBounced.Valid {
		stats.TotalBounced = int(totalBounced.Int64)
	}
	if totalComplained.Valid {
		stats.TotalComplained = int(totalComplained.Int64)
	}
	if totalUnsubscribed.Valid {
		stats.TotalUnsubscribed = int(totalUnsubscribed.Int64)
	}
	stats.TotalOpensTracked = int(totalOpensTracked.Int64)
	stats.TotalClicksTracked = int(totalClicksTracked.Int64)

	return stats, nil
}

// GetBroadcastLinkStats retrieves per-URL click statistics for a broadcast
func (r *MessageHistoryRepository) GetBroadcastLinkStats(ctx context.Context, workspaceID, broadcastID, templateID string) ([]domain.LinkClickStats, error) {
	// codecov:ignore:start
	ctx, span := tracing.StartServiceSpan(ctx, "MessageHistoryRepository", "GetBroadcastLinkStats")
	defer tracing.EndSpan(span, nil)
	tracing.AddAttribute(ctx, "workspaceID", workspaceID)
	tracing.AddAttribute(ctx, "broadcastID", broadcastID)
	// codecov:ignore:end

	// Get the workspace database connection
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		// codecov:ignore:start
		tracing.MarkSpanError(ctx, err)
		// codecov:ignore:end
		return nil, fmt.Errorf("failed to get workspace connection: %w", err)
	}

	// The jsonb_typeof guards are mandatory: IS NOT NULL does not protect
	// jsonb_each from 'null'::jsonb or array values, and a non-object entry
	// value would make SUM return SQL NULL (Scan into int64 then fails for
	// the whole broadcast), so such entries are excluded and the sum coalesced.
	query := `
		SELECT e.key AS url,
		       COALESCE(SUM((e.value->>'count')::int), 0) AS total_clicks,
		       COUNT(*) AS unique_clicks
		FROM message_history
		CROSS JOIN LATERAL jsonb_each(clicked_links) AS e(key, value)
		WHERE broadcast_id = $1
		  AND ($2 = '' OR template_id = $2)
		  AND jsonb_typeof(clicked_links) = 'object'
		  AND jsonb_typeof(e.value) = 'object'
		GROUP BY e.key
		ORDER BY unique_clicks DESC, total_clicks DESC, e.key
		LIMIT 200
	`
	// $2 (templateID): empty selects the whole broadcast; a non-empty value scopes the
	// breakdown to a single A/B variation (the template its messages were sent with).

	rows, err := workspaceDB.QueryContext(ctx, query, broadcastID, templateID)
	if err != nil {
		// codecov:ignore:start
		tracing.MarkSpanError(ctx, err)
		// codecov:ignore:end
		return nil, fmt.Errorf("failed to get broadcast link stats: %w", err)
	}
	defer func() { _ = rows.Close() }()

	stats := make([]domain.LinkClickStats, 0)
	for rows.Next() {
		var stat domain.LinkClickStats
		if err := rows.Scan(&stat.URL, &stat.TotalClicks, &stat.UniqueClicks); err != nil {
			return nil, fmt.Errorf("failed to scan broadcast link stats: %w", err)
		}
		stats = append(stats, stat)
	}

	if err := rows.Err(); err != nil {
		// codecov:ignore:start
		tracing.MarkSpanError(ctx, err)
		// codecov:ignore:end
		return nil, fmt.Errorf("failed to iterate broadcast link stats: %w", err)
	}

	return stats, nil
}

// redactedContactEmail replaces the address on the messages of an erased contact
const redactedContactEmail = "DELETED_EMAIL"

// emptyMessagesSQL empties the messages whose ids doomed selects, and deletes the attachment files that
// only they held. address replaces their address, and contactID their contact.
func emptyMessagesSQL(doomed, address, contactID string) string {
	return `WITH doomed AS (
			` + doomed + `
		), contact_files AS (
			SELECT DISTINCT elem->>'checksum' AS checksum
			FROM message_history mh
			JOIN doomed d ON d.id = mh.id,
				jsonb_array_elements(CASE WHEN jsonb_typeof(mh.attachments) = 'array' THEN mh.attachments ELSE '[]'::jsonb END) elem
		), redacted AS (
			UPDATE message_history mh
			SET contact_email = ` + address + `, contact_id = ` + contactID + `, clicked_links = NULL, message_data = '{}'::jsonb,
				channel_options = NULL, status_info = NULL, attachments = NULL
			FROM doomed d WHERE mh.id = d.id
		)
		DELETE FROM message_attachments a
		USING contact_files f
		WHERE a.checksum = f.checksum
		AND NOT EXISTS (
			SELECT 1 FROM message_history other
			WHERE other.id NOT IN (SELECT id FROM doomed)
			AND other.attachments @> jsonb_build_array(jsonb_build_object('checksum', a.checksum))
		)
		AND NOT EXISTS (
			SELECT 1 FROM email_queue q WHERE strpos(q.payload::text, a.checksum) > 0
		)`
}

// DeleteForContact redacts the messages an erasure reaches (domain.ErasureScope).
func (r *MessageHistoryRepository) DeleteForContact(ctx context.Context, workspaceID string, scope domain.ErasureScope) error {
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to get workspace connection: %w", err)
	}

	// Redact the email address by replacing it with a generic redacted identifier;
	// clicked_links is cleared too since recorded URLs may carry personal data.
	//
	// message_data goes with them, and that one is load-bearing: it holds
	// data.contact.email plus the address embedded in the notification-center and
	// unsubscribe URLs, and messages.list DECRYPTS it before returning. Redacting
	// contact_email alone left the real address in the same row, beside the
	// "DELETED_EMAIL" label — a row that reads as anonymised and is not.
	//
	// Emptied rather than deleted: GetBroadcastStats sums the *_at timestamp
	// columns on these rows, so dropping them would rewrite every broadcast's
	// history. '{}' rather than NULL because the column is NOT NULL.
	//
	// channel_options (cc, bcc, reply-to, subject), status_info (bounce and send
	// errors quote the recipient) and attachments go too. track_message_history_changes
	// returns early on a DELETED_EMAIL row, so clearing status_info copies nothing into
	// the timeline. The contact id goes with the address: it names nobody any more, and a
	// second pass over the same contact does not read the row again.
	//
	// The attachment files only these messages held are deleted in the same statement:
	// a file is stored once by checksum and can be shared by many messages, so one still
	// referenced by a message outside those redacted (by their exact ids), or by a queued
	// email (whose payload names it and which reads it at send time), is kept. The CTEs
	// see the rows as they were before the update.
	args := &statementArgs{}
	redacted := args.add(redactedContactEmail)
	query := emptyMessagesSQL(`SELECT mh.id FROM message_history mh
			WHERE `+erasureScopeCondition(scope, "mh", "contact_email", args), redacted, "NULL")

	if _, err := workspaceDB.ExecContext(ctx, query, args.values...); err != nil {
		return fmt.Errorf("failed to redact email in message history: %w", err)
	}

	// No error when nothing matched: the contact may have no message history.
	return nil
}
