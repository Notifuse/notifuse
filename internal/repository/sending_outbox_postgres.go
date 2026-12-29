package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/lib/pq"

	"github.com/Notifuse/notifuse/internal/domain"
)

// sendEffectRow is an effect to write with the outcome that causes it.
type sendEffectRow struct {
	key       string
	kind      domain.SendEffectKind
	contactID string
	messageID string
	event     domain.MessageStatus
	cause     domain.NotSentCause
}

// insertSendEffect writes an effect once: the same outcome written twice asks for one effect.
// The address of the recipient is not in it, so that erasing the contact erases it everywhere.
func insertSendEffect(ctx context.Context, tx *sql.Tx, effect sendEffectRow) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO outbox (id, idempotency_key, kind, contact_id, payload)
		SELECT gen_random_uuid(), $1, $2, $3, jsonb_build_object('message_id', m.id, 'event', $5::text, 'cause', $6::text, 'at',
			CASE WHEN $5::text = 'sent' THEN m.sent_at ELSE clock_timestamp() END)
		FROM message_history m WHERE m.id = $4
		ON CONFLICT (idempotency_key) DO NOTHING`,
		effect.key, effect.kind, orNull(effect.contactID), effect.messageID, effect.event, orNull(string(effect.cause)))
	if err != nil {
		return fmt.Errorf("failed to write an effect: %w", err)
	}
	return nil
}

// effectSQL is how each kind of effect is applied, from its row o in outbox. An effect that
// runs again writes the same rows.
var effectSQL = map[domain.SendEffectKind]string{
	// The entry the history of the previous engine wrote for a new email.
	domain.SendEffectKindTimelineEvent: `INSERT INTO contact_timeline (contact_id, operation, entity_type, kind, entity_id, changes, created_at)
		SELECT m.contact_id, 'insert', 'message_history', m.channel || '.sent', m.id,
			jsonb_build_object('template_id', jsonb_build_object('new', m.template_id), 'template_version', jsonb_build_object('new', m.template_version),
				'channel', jsonb_build_object('new', m.channel), 'broadcast_id', jsonb_build_object('new', m.broadcast_id), 'sent_at', jsonb_build_object('new', m.sent_at)),
			m.sent_at
		FROM outbox o JOIN message_history m ON m.id = o.payload->>'message_id'
		WHERE o.id = $1 AND m.contact_id = o.contact_id`,
	domain.SendEffectKindOutgoingWebhook: `INSERT INTO webhook_deliveries (id, subscription_id, event_type, payload, status, attempts, max_attempts, next_attempt_at)
		SELECT md5(o.idempotency_key || ':' || s.id)::uuid::text, s.id, 'email.' || (o.payload->>'event'),
			jsonb_build_object('contact_id', m.contact_id, 'email', CASE WHEN m.contact_email = '` + erasedAddress + `' THEN '' ELSE m.contact_email END,
				'message_id', m.id, 'template_id', m.template_id, 'broadcast_id', m.broadcast_id, 'list_id', m.list_id, 'channel', m.channel,
				'event_timestamp', o.payload->'at', 'external_id', m.external_id, 'cause', o.payload->'cause'),
			'pending', 0, 10, NOW()
		FROM outbox o JOIN message_history m ON m.id = o.payload->>'message_id'
		JOIN webhook_subscriptions s ON s.enabled AND 'email.' || (o.payload->>'event') = ANY(ARRAY(SELECT jsonb_array_elements_text(s.settings->'event_types')))
		WHERE o.id = $1
		ON CONFLICT (id) DO NOTHING`,
}

// appliedEffectKinds are the effects that make a workspace due.
func appliedEffectKinds() []string {
	kinds := []string{string(domain.SendEffectKindChainDownAlert)}
	for kind := range effectSQL {
		kinds = append(kinds, string(kind))
	}
	return kinds
}

// ClaimEffects takes up to limit effects of these kinds that are due. The others wait for a
// worker that knows them.
func (r *SendingRepository) ClaimEffects(ctx context.Context, workspaceID string, kinds []domain.SendEffectKind, limit int) ([]domain.SendEffect, error) {
	names := make([]string, len(kinds))
	for i, kind := range kinds {
		names[i] = string(kind)
	}
	var effects []domain.SendEffect
	err := r.inTx(ctx, workspaceID, false, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `WITH chosen AS (
				SELECT id FROM outbox
				WHERE done_at IS NULL AND due_at <= statement_timestamp() AND (lease_until IS NULL OR lease_until <= statement_timestamp()) AND kind = ANY($2)
				ORDER BY due_at LIMIT $3 FOR UPDATE SKIP LOCKED
			)
			UPDATE outbox o SET claim_token = gen_random_uuid(), lease_until = clock_timestamp() + $1::interval, attempts = o.attempts + 1
			FROM chosen WHERE o.id = chosen.id
			RETURNING o.id, o.kind, o.claim_token, COALESCE(o.contact_id::text, ''), o.attempts, EXTRACT(EPOCH FROM clock_timestamp() - o.created_at)`,
			interval(domain.SendLeaseDuration), pq.Array(names), limit)
		if err != nil {
			return fmt.Errorf("failed to claim effects: %w", err)
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var effect domain.SendEffect
			var age float64
			if err := rows.Scan(&effect.ID, &effect.Kind, &effect.ClaimToken, &effect.ContactID, &effect.Attempts, &age); err != nil {
				return fmt.Errorf("failed to scan an effect: %w", err)
			}
			effect.Age = time.Duration(age * float64(time.Second))
			effects = append(effects, effect)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return effects, nil
}

// heldEffectSQL is the condition of a worker that still holds an effect. It is read after the
// row is locked.
const heldEffectSQL = `id = $1 AND claim_token = $2 AND lease_until > clock_timestamp() AND done_at IS NULL`

// ApplyEffect carries an effect out and ends it, in one transaction: what it writes is in the
// same database, so it happens once.
func (r *SendingRepository) ApplyEffect(ctx context.Context, workspaceID string, effect domain.SendEffect) error {
	statement, known := effectSQL[effect.Kind]
	if !known {
		return fmt.Errorf("unknown effect %q", effect.Kind)
	}
	err := r.inTx(ctx, workspaceID, true, func(tx *sql.Tx) error {
		sendingBeforeEffectLock(ctx, effect.ID)
		contact, err := lockSendContact(ctx, tx, effect.ContactID)
		if err != nil {
			return err
		}
		if err := lockEffect(ctx, tx, effect); err != nil {
			return err
		}
		// Nothing is written about a contact who is gone.
		if contact.Valid {
			if _, err := tx.ExecContext(ctx, statement, effect.ID); err != nil {
				return fmt.Errorf("failed to apply an effect: %w", err)
			}
		}
		return endEffect(ctx, tx, effect)
	})
	// An effect runs the triggers of the automations, whose errors can quote the contact: only the
	// code is kept, for the log.
	var pqErr *pq.Error
	if errors.As(err, &pqErr) {
		return fmt.Errorf("failed to apply an effect: PostgreSQL error %s (%s)", pqErr.Code, pqErr.Code.Name())
	}
	return err
}

// FinishEffect ends an effect that was carried out elsewhere, such as an email to the owners.
func (r *SendingRepository) FinishEffect(ctx context.Context, workspaceID string, effect domain.SendEffect) error {
	return r.inTx(ctx, workspaceID, true, func(tx *sql.Tx) error {
		if err := lockEffect(ctx, tx, effect); err != nil {
			return err
		}
		return endEffect(ctx, tx, effect)
	})
}

func endEffect(ctx context.Context, tx *sql.Tx, effect domain.SendEffect) error {
	if _, err := tx.ExecContext(ctx, `UPDATE outbox SET done_at = clock_timestamp(), claim_token = NULL, lease_until = NULL WHERE id = $1`, effect.ID); err != nil {
		return fmt.Errorf("failed to end an effect: %w", err)
	}
	return nil
}

func lockEffect(ctx context.Context, tx *sql.Tx, effect domain.SendEffect) error {
	if _, err := tx.ExecContext(ctx, `SELECT 1 FROM outbox WHERE id = $1 FOR UPDATE`, effect.ID); err != nil {
		return fmt.Errorf("failed to lock an effect: %w", err)
	}
	var held int
	err := tx.QueryRowContext(ctx, `SELECT 1 FROM outbox WHERE `+heldEffectSQL, effect.ID, effect.ClaimToken).Scan(&held)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.ErrSendLeaseLost
	}
	if err != nil {
		return fmt.Errorf("failed to read an effect: %w", err)
	}
	return nil
}

// RetryEffect makes an effect wait for delay.
func (r *SendingRepository) RetryEffect(ctx context.Context, workspaceID string, effect domain.SendEffect, delay time.Duration) error {
	return r.inTx(ctx, workspaceID, true, func(tx *sql.Tx) error {
		if err := lockEffect(ctx, tx, effect); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE outbox SET due_at = clock_timestamp() + $2::interval, claim_token = NULL, lease_until = NULL WHERE id = $1`,
			effect.ID, interval(delay)); err != nil {
			return fmt.Errorf("failed to put an effect back: %w", err)
		}
		return nil
	})
}

// AbandonEffect deletes an effect that could not be carried out.
func (r *SendingRepository) AbandonEffect(ctx context.Context, workspaceID string, effect domain.SendEffect) error {
	return r.inTx(ctx, workspaceID, true, func(tx *sql.Tx) error {
		if err := lockEffect(ctx, tx, effect); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM outbox WHERE id = $1`, effect.ID); err != nil {
			return fmt.Errorf("failed to delete an effect: %w", err)
		}
		return nil
	})
}
