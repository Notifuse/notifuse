package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/lib/pq"

	"github.com/Notifuse/notifuse/internal/domain"
)

// sendNews is something that happened to an email, to tell the timeline of its contact, the
// outgoing webhooks, or both.
type sendNews struct {
	messageID string
	contactID string
	// event is the status the email took, or what came back about it.
	event string
	cause domain.NotSentCause
	// round tells apart the times the same event happens to an email, when it can happen again.
	round string
	// detail tells that the text of the provider was written with it.
	detail bool
	// data is what only this event says.
	data map[string]string
	// timeline and webhooks tell who hears of it.
	timeline, webhooks bool
}

// tellNews writes the effects of an event, once: the same event written twice asks for them once.
// The address of the recipient is not in them, so that erasing the contact erases it everywhere.
// A webhook that nobody subscribed to asks for nothing.
func tellNews(ctx context.Context, tx *sql.Tx, news sendNews) error {
	data := []byte(`{}`)
	if news.data != nil {
		var err error
		if data, err = json.Marshal(news.data); err != nil {
			return fmt.Errorf("failed to encode an event: %w", err)
		}
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO outbox (id, idempotency_key, kind, contact_id, payload)
		SELECT gen_random_uuid(), m.id || k.name || $3::text || $5::text, k.kind, $2, jsonb_build_object('message_id', m.id, 'event', $3::text, 'cause', $4::text,
			'detail', $6::boolean, 'at', CASE $3::text WHEN 'sent' THEN m.sent_at WHEN 'delivered' THEN m.delivered_at WHEN 'bounced' THEN m.bounced_at
				WHEN 'complained' THEN m.complained_at WHEN 'unsubscribed' THEN m.unsubscribed_at WHEN 'opened' THEN m.opened_at WHEN 'clicked' THEN m.clicked_at
				ELSE clock_timestamp() END) || $9::jsonb
		FROM message_history m CROSS JOIN (VALUES (':timeline:', 'timeline_event', $7::boolean), (':webhook:', 'outgoing_webhook', $8::boolean
			AND EXISTS (SELECT 1 FROM webhook_subscriptions s WHERE s.enabled AND 'email.' || $3::text = ANY(ARRAY(SELECT jsonb_array_elements_text(s.settings->'event_types'))))
		)) AS k(name, kind, wanted)
		WHERE m.id = $1 AND k.wanted
		ON CONFLICT (idempotency_key) DO NOTHING`,
		news.messageID, orNull(news.contactID), news.event, orNull(string(news.cause)), news.round, news.detail, news.timeline, news.webhooks, string(data))
	if err != nil {
		return fmt.Errorf("failed to write the effects of an event: %w", err)
	}
	return nil
}

// effectBatchLockWait is how long effects applied together wait for one row. It is shorter than the
// second after which PostgreSQL looks for a deadlock: they give way before it ends another write,
// such as an import of the same contacts, and are then applied one by one.
const effectBatchLockWait = 200 * time.Millisecond

// effectSQL is how effects of each kind are applied, from their rows o in outbox. An effect that
// runs again writes the same rows.
var effectSQL = map[domain.SendEffectKind]string{
	// The entries the history of the previous engine wrote for a new email, and for what came
	// back. The text of the provider has its own entry, unless it came with a delivery.
	domain.SendEffectKindTimelineEvent: `INSERT INTO contact_timeline (contact_id, operation, entity_type, kind, entity_id, changes, created_at)
		SELECT m.contact_id, e.operation, 'message_history', m.channel || e.kind, m.id, e.changes, e.at
		FROM outbox o JOIN message_history m ON m.id = o.payload->>'message_id'
		CROSS JOIN LATERAL (
			SELECT 'insert' AS operation, '.sent' AS kind,
				jsonb_build_object('template_id', jsonb_build_object('new', m.template_id), 'template_version', jsonb_build_object('new', m.template_version),
					'channel', jsonb_build_object('new', m.channel), 'broadcast_id', jsonb_build_object('new', m.broadcast_id), 'sent_at', jsonb_build_object('new', m.sent_at)) AS changes,
				m.sent_at AS at
			WHERE o.payload->>'event' = 'sent'
			UNION ALL
			SELECT 'update', CASE o.payload->>'event' WHEN 'delivered' THEN '.updated' ELSE '.' || (o.payload->>'event') END,
				jsonb_build_object((o.payload->>'event') || '_at', jsonb_build_object('old', NULL, 'new', o.payload->'at')), o.created_at
			WHERE o.payload->>'event' NOT IN ('sent', 'link_clicked', 'replied', 'auto_reply')
			UNION ALL
			SELECT 'update', '.link_clicked', jsonb_build_object('clicked_url', jsonb_build_object('new', l.url), 'broadcast_id', jsonb_build_object('new', m.broadcast_id),
				'template_id', jsonb_build_object('new', m.template_id), 'automation_id', jsonb_build_object('new', m.automation_id)), o.created_at
			FROM jsonb_object_keys(CASE WHEN jsonb_typeof(m.clicked_links) = 'object' THEN m.clicked_links ELSE '{}'::jsonb END) AS l(url)
			WHERE o.payload->>'event' = 'link_clicked' AND encode(sha256(convert_to(l.url, 'UTF8')), 'hex') = o.payload->>'link'
			UNION ALL
			SELECT 'insert', '.' || (o.payload->>'event'),
				jsonb_build_object('type', jsonb_build_object('new', CASE o.payload->>'event' WHEN 'replied' THEN 'reply' ELSE 'auto_reply' END),
					'source', jsonb_build_object('new', o.payload->>'source')), o.created_at
			WHERE o.payload->>'event' IN ('replied', 'auto_reply')
			UNION ALL
			SELECT 'update', '.updated', jsonb_build_object('status_info', jsonb_build_object('old', NULL, 'new', m.status_info)), o.created_at
			WHERE (o.payload->>'detail')::boolean AND m.status_info IS NOT NULL
		) e
		WHERE o.id = ANY($1::uuid[]) AND m.contact_id = o.contact_id
		ORDER BY o.contact_id, o.created_at, o.id`,
	domain.SendEffectKindOutgoingWebhook: `INSERT INTO webhook_deliveries (id, subscription_id, event_type, payload, status, attempts, max_attempts, next_attempt_at)
		SELECT md5(o.idempotency_key || ':' || s.id)::uuid::text, s.id, 'email.' || (o.payload->>'event'),
			jsonb_build_object('contact_id', m.contact_id, 'email', CASE WHEN m.contact_email = '` + erasedAddress + `' THEN '' ELSE m.contact_email END,
				'message_id', m.id, 'template_id', m.template_id, 'broadcast_id', m.broadcast_id, 'list_id', m.list_id, 'channel', m.channel,
				'event_timestamp', o.payload->'at', 'external_id', m.external_id, 'cause', o.payload->'cause'),
			'pending', 0, 10, NOW()
		FROM outbox o JOIN message_history m ON m.id = o.payload->>'message_id'
		JOIN webhook_subscriptions s ON s.enabled AND 'email.' || (o.payload->>'event') = ANY(ARRAY(SELECT jsonb_array_elements_text(s.settings->'event_types')))
		WHERE o.id = ANY($1::uuid[])
		ON CONFLICT (id) DO NOTHING`,
	// A broadcast has one mark on the charts. One that left again after it was a draft moves it.
	domain.SendEffectKindBroadcastAnnotation: `INSERT INTO annotations (id, annotated_at, timezone, title, color, source, source_id)
		SELECT md5(o.idempotency_key), (o.payload->>'at')::timestamptz, o.payload->>'timezone', COALESCE(NULLIF(left(btrim(b.name), 100), ''), 'Broadcast'),
			'` + domain.AnnotationBroadcastColor + `', '` + domain.AnnotationSourceBroadcast + `', b.id
		FROM outbox o JOIN broadcasts b ON b.id = o.payload->>'broadcast_id'
		WHERE o.id = ANY($1::uuid[])
		ON CONFLICT (source, source_id) WHERE source_id IS NOT NULL
		DO UPDATE SET annotated_at = EXCLUDED.annotated_at, timezone = EXCLUDED.timezone, updated_at = clock_timestamp() WHERE annotations.annotated_at < EXCLUDED.annotated_at`,
	domain.SendEffectKindBroadcastFinishedWebhook: `INSERT INTO webhook_deliveries (id, subscription_id, event_type, payload, status, attempts, max_attempts, next_attempt_at)
		SELECT md5(o.idempotency_key || ':' || s.id)::uuid::text, s.id, '` + broadcastFinishedEvent + `',
			jsonb_build_object('broadcast_id', b.id, 'name', b.name, 'status', o.payload->'status', 'event_timestamp', o.payload->'at', 'recipients', o.payload->'recipients',
				'never_written_to', o.payload->'never_written_to')
				|| CASE WHEN o.payload ? 'emails' THEN jsonb_build_object('emails', o.payload->'emails') ELSE '{}'::jsonb END,
			'pending', 0, 10, NOW()
		FROM outbox o JOIN broadcasts b ON b.id = o.payload->>'broadcast_id'
		JOIN webhook_subscriptions s ON s.enabled AND '` + broadcastFinishedEvent + `' = ANY(ARRAY(SELECT jsonb_array_elements_text(s.settings->'event_types')))
		WHERE o.id = ANY($1::uuid[])
		ON CONFLICT (id) DO NOTHING`,
}

// broadcastFinishedEvent is the outgoing webhook that tells the end of a broadcast.
const broadcastFinishedEvent = "broadcast.finished"

// effectsAppliedTogether are the effects of one email each. The others are applied alone.
var effectsAppliedTogether = []domain.SendEffectKind{domain.SendEffectKindTimelineEvent, domain.SendEffectKindOutgoingWebhook}

// appliedEffectKinds are the effects that make a workspace due.
func appliedEffectKinds() []string {
	kinds := []string{string(domain.SendEffectKindChainDownAlert), string(domain.SendEffectKindAutomationExitOnReply)}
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

// lockEmailsWithoutContact locks the emails of the effects that name no contact. An erasure empties them, then
// looks for the deliveries that quote them: it waits for the one being written, which has no contact to lock.
func lockEmailsWithoutContact(ctx context.Context, tx *sql.Tx, effectIDs []string) error {
	if _, err := tx.ExecContext(ctx, `SELECT 1 FROM message_history WHERE id IN (SELECT payload->>'message_id' FROM outbox WHERE id = ANY($1::uuid[]) AND contact_id IS NULL)
		ORDER BY id FOR SHARE`, pq.Array(effectIDs)); err != nil {
		return fmt.Errorf("failed to lock emails without contact: %w", err)
	}
	return nil
}

// ApplyEffect carries an effect out and ends it, in one transaction: what it writes is in the
// same database, so it happens once.
func (r *SendingRepository) ApplyEffect(ctx context.Context, workspaceID string, effect domain.SendEffect) error {
	statement, known := effectSQL[effect.Kind]
	if !known && effect.Kind != domain.SendEffectKindAutomationExitOnReply {
		return fmt.Errorf("unknown effect %q", effect.Kind)
	}
	err := r.inTx(ctx, workspaceID, false, func(tx *sql.Tx) error {
		sendingBeforeEffectLock(ctx, effect.ID)
		contact, err := lockSendContact(ctx, tx, effect.ContactID)
		if err != nil {
			return err
		}
		if effect.ContactID == "" {
			if err := lockEmailsWithoutContact(ctx, tx, []string{effect.ID}); err != nil {
				return err
			}
		}
		if err := lockEffect(ctx, tx, effect); err != nil {
			return err
		}
		// Nothing is written about a contact who is gone. An email of the previous engine can
		// have been sent to someone who never was a contact.
		switch {
		case !contact.Valid && effect.ContactID != "":
		case effect.Kind == domain.SendEffectKindAutomationExitOnReply:
			if err := exitJourneys(ctx, tx, effect); err != nil {
				return err
			}
		default:
			if _, err := tx.ExecContext(ctx, statement, pq.Array([]string{effect.ID})); err != nil {
				return fmt.Errorf("failed to apply an effect: %w", err)
			}
		}
		return endEffect(ctx, tx, effect)
	})
	return withoutQuote(err)
}

// withoutQuote keeps only the code of an error of PostgreSQL, for the log: an effect runs the
// triggers of the automations, whose errors can quote the contact.
func withoutQuote(err error) error {
	var pqErr *pq.Error
	if errors.As(err, &pqErr) {
		return fmt.Errorf("failed to apply an effect: PostgreSQL error %s (%s)", pqErr.Code, pqErr.Code.Name())
	}
	return err
}

// ApplyEffects carries out effects of the timeline and of the outgoing webhooks together, as
// ApplyEffect does one by one: all of them, or none. Those that another worker holds are left out.
func (r *SendingRepository) ApplyEffects(ctx context.Context, workspaceID string, effects []domain.SendEffect) error {
	ids, tokens := make([]string, len(effects)), make([]string, len(effects))
	var contactIDs []string
	for i, effect := range effects {
		if !slices.Contains(effectsAppliedTogether, effect.Kind) {
			return fmt.Errorf("effect %q is applied alone", effect.Kind)
		}
		ids[i], tokens[i] = effect.ID, effect.ClaimToken
		if effect.ContactID != "" {
			contactIDs = append(contactIDs, effect.ContactID)
		}
	}
	err := r.inBoundedTx(ctx, workspaceID, false, effectBatchLockWait, func(tx *sql.Tx) error {
		for _, id := range ids {
			sendingBeforeEffectLock(ctx, id)
		}
		contacts, err := readIDs(ctx, tx, `SELECT id FROM contacts WHERE id = ANY($1::uuid[]) ORDER BY id FOR KEY SHARE`, pq.Array(contactIDs))
		if err != nil {
			return fmt.Errorf("failed to lock the contacts: %w", err)
		}
		if len(contactIDs) < len(effects) {
			if err := lockEmailsWithoutContact(ctx, tx, ids); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `SELECT 1 FROM outbox WHERE id = ANY($1::uuid[]) ORDER BY id FOR UPDATE`, pq.Array(ids)); err != nil {
			return fmt.Errorf("failed to lock effects: %w", err)
		}
		held, err := readIDs(ctx, tx, `SELECT o.id FROM outbox o JOIN unnest($1::uuid[], $2::uuid[]) AS mine(id, claim_token) USING (id, claim_token)
			WHERE o.lease_until > clock_timestamp() AND o.done_at IS NULL`, pq.Array(ids), pq.Array(tokens))
		if err != nil {
			return fmt.Errorf("failed to read effects: %w", err)
		}
		applied := map[domain.SendEffectKind][]string{}
		var ended []string
		for _, effect := range effects {
			if !held[effect.ID] {
				continue
			}
			ended = append(ended, effect.ID)
			// Nothing is written about a contact who is gone.
			if effect.ContactID == "" || contacts[effect.ContactID] {
				applied[effect.Kind] = append(applied[effect.Kind], effect.ID)
			}
		}
		for _, kind := range effectsAppliedTogether {
			if len(applied[kind]) == 0 {
				continue
			}
			if _, err := tx.ExecContext(ctx, effectSQL[kind], pq.Array(applied[kind])); err != nil {
				return fmt.Errorf("failed to apply effects: %w", err)
			}
		}
		return endEffects(ctx, tx, ended)
	})
	return withoutQuote(err)
}

func readIDs(ctx context.Context, tx *sql.Tx, query string, args ...interface{}) (map[string]bool, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	ids := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids[id] = true
	}
	return ids, rows.Err()
}

// replyExitsSQL is the condition of a journey ca that a reply, asked for by the effect o in outbox,
// ends: its automation asks for it, and the journey had started when the reply came. A reply to an
// email of one automation ends no journey of another.
const replyExitsSQL = `ca.contact_id = o.contact_id AND ca.entered_at < (o.payload->>'at')::timestamptz
	AND (o.payload->>'automation_id' IS NULL OR o.payload->>'automation_id' = ca.automation_id)`

// askForExit asks that a reply to an email ends the journeys of its contact.
func askForExit(ctx context.Context, tx *sql.Tx, email returnedEmail, eventID string, repliedAt time.Time) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO outbox (id, idempotency_key, kind, contact_id, payload)
		SELECT gen_random_uuid(), $1, $2, $3, jsonb_build_object('message_id', m.id, 'automation_id', NULLIF(m.automation_id, ''), 'at', $5::timestamptz)
		FROM message_history m WHERE m.id = $4
		ON CONFLICT (idempotency_key) DO NOTHING`,
		eventID+":exit", domain.SendEffectKindAutomationExitOnReply, email.contactID, email.messageID, repliedAt)
	if err != nil {
		return fmt.Errorf("failed to ask for the exit of a journey: %w", err)
	}
	return nil
}

// journeyEmailCanLeaveSQL is true of a journey ca that has an email which can still leave: it waits, or it
// failed and can be relaunched.
const journeyEmailCanLeaveSQL = `EXISTS (
				SELECT 1 FROM automation_node_executions e
				JOIN message_history m ON m.id = e.output->>'message_id' AND m.status IN ('pending', 'failed')
				JOIN send_request_inputs i ON i.request_id = m.id
				WHERE e.contact_automation_id = ca.id)`

// exitJourneys ends the journeys of a contact who replied. A journey that completed is ended too
// while one of its emails can still leave: it waits, or it failed and can be relaunched.
func exitJourneys(ctx context.Context, tx *sql.Tx, effect domain.SendEffect) error {
	// The journeys are locked first: an email is stored with the step of its journey, so what is
	// read next is all of it.
	if _, err := tx.ExecContext(ctx, `SELECT 1 FROM contact_automations ca JOIN outbox o ON o.id = $1
		WHERE ca.status IN ('active', 'completed') AND `+replyExitsSQL+` ORDER BY ca.id FOR UPDATE OF ca`, effect.ID); err != nil {
		return fmt.Errorf("failed to lock the journeys: %w", err)
	}
	// The counter of an automation is that of its journeys, whose end is counted afterwards, on its
	// own: it can be one off after a crash.
	_, err := tx.ExecContext(ctx, `WITH ending AS (
			SELECT ca.id, ca.automation_id, ca.status FROM outbox o
			JOIN contact_automations ca ON `+replyExitsSQL+`
			JOIN automations a ON a.id = ca.automation_id AND a.exit_on_reply AND a.deleted_at IS NULL
			WHERE o.id = $1 AND (ca.status = 'active' OR ca.status = 'completed' AND `+journeyEmailCanLeaveSQL+`)
		), exited AS (
			UPDATE contact_automations ca SET status = 'exited', scheduled_at = NULL, exit_reason = 'replied' FROM ending WHERE ca.id = ending.id
		), counts AS (
			SELECT automation_id, count(*) AS exited, count(*) FILTER (WHERE status = 'completed') AS reopened FROM ending GROUP BY automation_id
		), locked AS (
			SELECT a.id, CASE WHEN jsonb_typeof(a.stats) = 'object' THEN a.stats ELSE '{}'::jsonb END AS stats
			FROM automations a JOIN counts c ON c.automation_id = a.id ORDER BY a.id FOR UPDATE OF a
		)
		UPDATE automations a SET updated_at = clock_timestamp(), stats = l.stats || jsonb_build_object('exited', COALESCE((l.stats->>'exited')::int, 0) + c.exited)
			|| CASE WHEN c.reopened = 0 THEN '{}'::jsonb ELSE jsonb_build_object('completed', GREATEST(COALESCE((l.stats->>'completed')::int, 0) - c.reopened, 0)) END
		FROM counts c JOIN locked l ON l.id = c.automation_id WHERE a.id = c.automation_id`, effect.ID)
	if err != nil {
		return fmt.Errorf("failed to end the journeys: %w", err)
	}
	return nil
}

// FinishEffect ends an effect that was carried out elsewhere, such as an email to the owners.
func (r *SendingRepository) FinishEffect(ctx context.Context, workspaceID string, effect domain.SendEffect) error {
	return r.inTx(ctx, workspaceID, false, func(tx *sql.Tx) error {
		if err := lockEffect(ctx, tx, effect); err != nil {
			return err
		}
		return endEffect(ctx, tx, effect)
	})
}

func endEffect(ctx context.Context, tx *sql.Tx, effect domain.SendEffect) error {
	return endEffects(ctx, tx, []string{effect.ID})
}

func endEffects(ctx context.Context, tx *sql.Tx, ids []string) error {
	if _, err := tx.ExecContext(ctx, `UPDATE outbox SET done_at = clock_timestamp(), claim_token = NULL, lease_until = NULL WHERE id = ANY($1::uuid[])`, pq.Array(ids)); err != nil {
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
	return r.inTx(ctx, workspaceID, false, func(tx *sql.Tx) error {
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
	return r.inTx(ctx, workspaceID, false, func(tx *sql.Tx) error {
		if err := lockEffect(ctx, tx, effect); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM outbox WHERE id = $1`, effect.ID); err != nil {
			return fmt.Errorf("failed to delete an effect: %w", err)
		}
		return nil
	})
}
