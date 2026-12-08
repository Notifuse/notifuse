package repository

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/lib/pq"
)

// ContactTimelineRepository implements domain.ContactTimelineRepository
type ContactTimelineRepository struct {
	workspaceRepo domain.WorkspaceRepository
}

// NewContactTimelineRepository creates a new contact timeline repository
func NewContactTimelineRepository(workspaceRepo domain.WorkspaceRepository) *ContactTimelineRepository {
	return &ContactTimelineRepository{
		workspaceRepo: workspaceRepo,
	}
}

// Create inserts a new timeline entry for the contact it designates, and writes nothing when
// that contact does not exist.
func (r *ContactTimelineRepository) Create(ctx context.Context, workspaceID string, entry *domain.ContactTimelineEntry) error {
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to get workspace connection: %w", err)
	}

	changesJSON, err := json.Marshal(entry.Changes)
	if err != nil {
		return fmt.Errorf("failed to marshal changes: %w", err)
	}

	// The entry is written from the contact itself, locked FOR KEY SHARE: an entry racing the
	// contact's deletion either waits for it and then finds no contact, or is written before
	// it and erased with the rest.
	contact := entry.ContactID
	if contact == "" {
		contact = domain.NormalizeEmail(entry.Email)
	}
	query := `
		INSERT INTO contact_timeline (contact_id, operation, entity_type, kind, entity_id, changes, created_at)
		SELECT c.id, $2, $3, $4, $5, $6::jsonb, $7::timestamptz
		FROM contacts c WHERE ` + contactIs(contact, "$1") + ` FOR KEY SHARE
	`
	_, err = workspaceDB.ExecContext(ctx, query,
		contact, entry.Operation, entry.EntityType, entry.Kind,
		entry.EntityID, changesJSON, entry.CreatedAt)
	if err != nil {
		return fmt.Errorf("failed to create timeline entry: %w", err)
	}

	return nil
}

// List retrieves timeline entries for a contact, designated by its id or by the email it holds,
// with cursor-based pagination
func (r *ContactTimelineRepository) List(ctx context.Context, workspaceID string, loadSecretKey domain.TimelineSecretKeyLoader, contact string, limit int, cursor *string, filter domain.TimelineEntityTypeFilter) ([]*domain.ContactTimelineEntry, *string, error) {
	// Get the workspace database connection
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to get workspace connection: %w", err)
	}

	// Default limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 100 {
		limit = 100
	}

	// Contacts hold their email normalised.
	if !domain.IsContactID(contact) {
		contact = domain.NormalizeEmail(contact)
	}

	// Build query with JOINs to fetch entity data. An entry belongs to a contact (alias c),
	// which gives the email it holds now.
	query := `
		SELECT 
			ct.id,
			ct.contact_id::text,
			c.email,
			ct.operation,
			ct.entity_type,
			ct.kind,
			ct.changes,
			ct.entity_id,
			ct.created_at,
			ct.db_created_at,
			CASE 
				WHEN ct.entity_type = 'contact' THEN json_build_object(
					'email', c.email,
					'first_name', c.first_name,
					'last_name', c.last_name,
					'external_id', c.external_id
				)
				WHEN ct.entity_type = 'contact_list' THEN json_build_object(
					'id', l.id,
					'name', l.name,
					'status', cl.status
				)
				WHEN ct.entity_type = 'message_history' THEN json_build_object(
					'id', mh.id,
					'template_id', mh.template_id,
					'template_version', mh.template_version,
					'template_name', t_mh.name,
					'template_category', t_mh.category,
					'template_email', t_mh.email,
					'channel', mh.channel,
					'sent_at', mh.sent_at,
					'delivered_at', mh.delivered_at,
					'opened_at', mh.opened_at,
					'clicked_at', mh.clicked_at,
					'message_data', mh.message_data,
					'broadcast_id', mh.broadcast_id,
					'automation_id', mh.automation_id,
					'transactional_notification_id', mh.transactional_notification_id
				)
			WHEN ct.entity_type = 'inbound_webhook_event' THEN json_build_object(
				'id', we.id,
				'type', we.type,
				'source', we.source,
				'message_id', we.message_id,
				'timestamp', we.timestamp,
				'bounce_type', we.bounce_type,
				'bounce_category', we.bounce_category,
				'bounce_diagnostic', we.bounce_diagnostic,
				'complaint_feedback_type', we.complaint_feedback_type,
				'template_id', mh_we.template_id,
				'template_version', mh_we.template_version,
				'template_name', t_we.name
			)
			WHEN ct.entity_type = 'automation' THEN (
				SELECT json_build_object('id', a.id, 'name', a.name, 'status', a.status)
				FROM automations a WHERE a.id = ct.entity_id
			)
			-- A company being deleted is invisible: its entries keep the name in changes.
			WHEN ct.entity_type = 'contact_company' THEN (
				SELECT json_build_object('id', co.id, 'name', co.name)
				FROM companies co WHERE co.id = ct.entity_id AND co.deleting_at IS NULL
			)
				ELSE NULL
			END as entity_data
		FROM contact_timeline ct
		JOIN contacts c ON c.id = ct.contact_id
		LEFT JOIN contact_lists cl ON ct.entity_type = 'contact_list' AND ct.entity_id = cl.list_id AND cl.contact_id = ct.contact_id
		LEFT JOIN lists l ON cl.list_id = l.id
		LEFT JOIN message_history mh ON ct.entity_type = 'message_history' AND ct.entity_id = mh.id
		LEFT JOIN templates t_mh ON ct.entity_type = 'message_history' AND mh.template_id = t_mh.id AND mh.template_version = t_mh.version
		LEFT JOIN inbound_webhook_events we ON ct.entity_type = 'inbound_webhook_event' AND (ct.entity_id = we.message_id OR ct.entity_id = we.id::text)
		LEFT JOIN message_history mh_we ON ct.entity_type = 'inbound_webhook_event' AND we.message_id = mh_we.id
		LEFT JOIN templates t_we ON ct.entity_type = 'inbound_webhook_event' AND mh_we.template_id = t_we.id AND mh_we.template_version = t_we.version
		WHERE ct.contact_id = ` + contactIDOf(contact, "$1") + `
	`

	args := []interface{}{contact}
	argIndex := 2

	// Bare ct.entity_type comparisons keep idx_contact_timeline_contact_created_at usable.
	if len(filter.Only) > 0 {
		query += fmt.Sprintf(" AND ct.entity_type = ANY($%d)", argIndex)
		args = append(args, pq.StringArray(filter.Only))
		argIndex++
	}
	if len(filter.Except) > 0 {
		query += fmt.Sprintf(" AND ct.entity_type <> ALL($%d)", argIndex)
		args = append(args, pq.StringArray(filter.Except))
		argIndex++
	}

	// Handle cursor-based pagination
	if cursor != nil && *cursor != "" {
		decodedCursor, err := decodeCursor(*cursor)
		if err != nil {
			return nil, nil, fmt.Errorf("invalid cursor: %w", err)
		}

		// Cursor format: "timestamp|id"
		parts := strings.Split(decodedCursor, "|")
		if len(parts) != 2 {
			return nil, nil, fmt.Errorf("invalid cursor format")
		}

		cursorTime, err := time.Parse(time.RFC3339Nano, parts[0])
		if err != nil {
			return nil, nil, fmt.Errorf("invalid cursor timestamp: %w", err)
		}
		cursorID := parts[1]

		query += fmt.Sprintf(" AND (ct.created_at < $%d OR (ct.created_at = $%d AND ct.id < $%d))", argIndex, argIndex+1, argIndex+2)
		args = append(args, cursorTime, cursorTime, cursorID)
		argIndex += 3
	}

	query += fmt.Sprintf(" ORDER BY ct.created_at DESC, ct.id DESC LIMIT $%d", argIndex)
	args = append(args, limit+1) // Fetch one extra to determine if there's a next page

	// Execute query
	rows, err := workspaceDB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to query timeline: %w", err)
	}
	defer func() { _ = rows.Close() }()

	// Parse results
	// An empty slice, so a contact without entries answers [] rather than null.
	entries := []*domain.ContactTimelineEntry{}
	for rows.Next() {
		entry := &domain.ContactTimelineEntry{}
		var changesJSON []byte
		var entityDataJSON []byte

		err := rows.Scan(
			&entry.ID,
			&entry.ContactID,
			&entry.Email,
			&entry.Operation,
			&entry.EntityType,
			&entry.Kind,
			&changesJSON,
			&entry.EntityID,
			&entry.CreatedAt,
			&entry.DBCreatedAt,
			&entityDataJSON,
		)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to scan timeline entry: %w", err)
		}

		// Parse changes JSON
		if changesJSON != nil {
			changes := make(map[string]interface{})
			if err := parseJSON(changesJSON, &changes); err != nil {
				return nil, nil, fmt.Errorf("failed to parse changes JSON: %w", err)
			}
			entry.Changes = changes
		}

		// Parse entity data JSON
		if entityDataJSON != nil {
			entityData := make(map[string]interface{})
			if err := parseJSON(entityDataJSON, &entityData); err != nil {
				return nil, nil, fmt.Errorf("failed to parse entity data JSON: %w", err)
			}
			entry.EntityData = entityData
		}

		entries = append(entries, entry)
	}

	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("error iterating timeline rows: %w", err)
	}

	// Decrypted once the rows are read, so the workspace key is loaded (from the system
	// database) only when an entry needs it, and not while this connection is busy.
	keys := &timelineSecretKey{load: loadSecretKey}
	for i, entry := range entries {
		// The extra row fetched to detect a next page is not returned.
		if i < limit && entry.EntityType == domain.TimelineEntityMessageHistory && entry.EntityData != nil {
			decryptTimelineMessageData(ctx, entry.EntityData, keys)
		}
	}

	// Determine if there's a next page
	var nextCursor *string
	if len(entries) > limit {
		// There are more results, create cursor from the last item
		lastEntry := entries[limit-1]
		cursorStr := encodeCursor(lastEntry.CreatedAt, lastEntry.ID)
		nextCursor = &cursorStr
		// Return only the requested number of items
		entries = entries[:limit]
	}

	return entries, nextCursor, nil
}

// encodeCursor creates a cursor string from timestamp and ID
func encodeCursor(timestamp time.Time, id string) string {
	cursorData := fmt.Sprintf("%s|%s", timestamp.Format(time.RFC3339Nano), id)
	return base64.StdEncoding.EncodeToString([]byte(cursorData))
}

// decodeCursor decodes a cursor string
func decodeCursor(cursor string) (string, error) {
	decoded, err := base64.StdEncoding.DecodeString(cursor)
	if err != nil {
		return "", err
	}
	return string(decoded), nil
}

// parseJSON is a helper function to parse JSONB data
func parseJSON(data []byte, v interface{}) error {
	if len(data) == 0 {
		return nil
	}
	return json.Unmarshal(data, v)
}

// DeleteForEmail deletes all timeline entries of a contact, designated by its id or by the
// email it holds.
func (r *ContactTimelineRepository) DeleteForEmail(ctx context.Context, workspaceID string, contact string) error {
	// Get the workspace database connection
	workspaceDB, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to get workspace connection: %w", err)
	}

	query := `DELETE FROM contact_timeline WHERE contact_id = ` + contactIDOf(contact, "$1")

	_, err = workspaceDB.ExecContext(ctx, query, contact)
	if err != nil {
		return fmt.Errorf("failed to delete timeline entries: %w", err)
	}

	return nil
}

// timelineSecretKey loads the workspace key on first use and remembers the outcome, failure
// included, for the rest of the page.
type timelineSecretKey struct {
	load   domain.TimelineSecretKeyLoader
	loaded bool
	key    string
	err    error
}

func (k *timelineSecretKey) get(ctx context.Context) (string, error) {
	if !k.loaded {
		k.loaded = true
		if k.load == nil {
			k.err = fmt.Errorf("no secret key to decrypt message data")
		} else {
			k.key, k.err = k.load(ctx)
		}
	}
	return k.key, k.err
}

// decryptTimelineMessageData replaces the stored message_data of a message_history entry with
// its decrypted form: message history encrypts the data at rest, and the timeline reads the row
// as stored. Data that cannot be decrypted, or whose key cannot be loaded, is left out rather
// than shown as the encrypted blob, and does not fail the whole timeline.
func decryptTimelineMessageData(ctx context.Context, entityData map[string]interface{}, keys *timelineSecretKey) {
	raw, ok := entityData["message_data"].(map[string]interface{})
	if !ok {
		return
	}
	data, ok := raw["data"].(map[string]interface{})
	if !ok {
		return
	}
	if _, encrypted := data["_encrypted"]; !encrypted {
		// Stored before message history encrypted its data: already readable.
		return
	}
	secretKey, err := keys.get(ctx)
	if err != nil {
		delete(entityData, "message_data")
		return
	}
	decrypted, err := decryptMessageData(domain.MessageData{Data: data}, secretKey)
	if err != nil {
		delete(entityData, "message_data")
		return
	}
	// The metadata is not encrypted: it stays as stored.
	raw["data"] = decrypted.Data
}
