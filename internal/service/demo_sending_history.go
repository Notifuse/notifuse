package service

import (
	"context"
	"fmt"

	"github.com/Notifuse/notifuse/internal/domain"
)

// demoSaveBroadcastQuery writes a sample broadcast as sent. It leaves next_due_at empty: nothing
// ever runs this broadcast.
const demoSaveBroadcastQuery = `UPDATE broadcasts
	SET status = $2, audience_total = $3, started_at = $4, completed_at = $5, test_sent_at = $6, winner_sent_at = $7,
		winning_template = $8, created_at = $9, updated_at = $10
	WHERE id = $1`

// saveSampleBroadcasts writes the sample broadcasts as sent, on the dates demoMarkBroadcastSent
// gave them and with the number of their recipients, once their message history is created.
func (s *DemoService) saveSampleBroadcasts(ctx context.Context, workspaceID string, broadcasts []*domain.Broadcast) error {
	db, err := s.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to get workspace connection: %w", err)
	}
	for _, b := range broadcasts {
		if _, err := db.ExecContext(ctx, demoSaveBroadcastQuery, b.ID, b.Status, b.AudienceTotal, b.StartedAt, b.CompletedAt, b.TestSentAt, b.WinnerSentAt,
			b.WinningTemplate, b.CreatedAt, b.UpdatedAt); err != nil {
			return fmt.Errorf("failed to mark sample broadcast %s as sent: %w", b.ID, err)
		}
	}
	return nil
}

// demoMessageStatements give the seeded emails what the sending engine writes about a real one: the
// status and what came of it, and the block of the addresses that bounced or complained.
var demoMessageStatements = []string{
	`UPDATE message_history SET status = '` + string(domain.MessageStatusSent) + `',
		source_kind = CASE WHEN broadcast_id IS NOT NULL THEN '` + string(domain.SendSourceBroadcast) + `'
			WHEN automation_id IS NOT NULL THEN '` + string(domain.SendSourceAutomation) + `' ELSE '` + string(domain.SendSourceTransactional) + `' END,
		delivery_state = CASE WHEN complained_at IS NOT NULL THEN '` + string(domain.DeliveryStateComplained) + `'
			WHEN bounced_at IS NOT NULL THEN '` + string(domain.DeliveryStateHardBounced) + `'
			WHEN delivered_at IS NOT NULL THEN '` + string(domain.DeliveryStateDelivered) + `' ELSE '` + string(domain.DeliveryStateNone) + `' END
	WHERE status IS NULL AND sent_at IS NOT NULL`,
	`INSERT INTO address_states (address_hash, last_delivered_at)
	SELECT contact_opt_out_hash(contact_email), max(delivered_at) FROM message_history
	WHERE delivery_state IN ('` + string(domain.DeliveryStateHardBounced) + `', '` + string(domain.DeliveryStateComplained) + `')
	GROUP BY 1 ON CONFLICT (address_hash) DO NOTHING`,
	`INSERT INTO suppressions (address_hash, cause, active, suppressed_at, origin)
	SELECT contact_opt_out_hash(contact_email), CASE delivery_state WHEN '` + string(domain.DeliveryStateComplained) + `' THEN '` + string(domain.SuppressionCauseComplaint) + `'
		ELSE '` + string(domain.SuppressionCauseHardBounce) + `' END, true, max(COALESCE(complained_at, bounced_at)), '` + string(domain.SuppressionOriginProviderWebhook) + `'
	FROM message_history WHERE delivery_state IN ('` + string(domain.DeliveryStateHardBounced) + `', '` + string(domain.DeliveryStateComplained) + `')
	GROUP BY 1, 2 ON CONFLICT (address_hash, cause) DO NOTHING`,
}

// demoMessageTimelineQuery writes the timeline of up to $1 seeded emails that have none, each entry
// at its event. The entries have the shape the engine gives those of a real email.
const demoMessageTimelineQuery = `INSERT INTO contact_timeline (contact_id, operation, entity_type, kind, entity_id, changes, created_at)
	SELECT m.contact_id, e.operation, 'message_history', 'email.' || e.kind, m.id, e.changes, e.at
	FROM (
		SELECT * FROM message_history h WHERE h.contact_id IS NOT NULL AND h.sent_at IS NOT NULL
			AND NOT EXISTS (SELECT 1 FROM contact_timeline t WHERE t.contact_id = h.contact_id AND t.entity_type = 'message_history' AND t.entity_id = h.id)
		ORDER BY h.contact_id LIMIT $1
	) m CROSS JOIN LATERAL (
		SELECT 'insert' AS operation, 'sent' AS kind,
			jsonb_build_object('template_id', jsonb_build_object('new', m.template_id), 'template_version', jsonb_build_object('new', m.template_version),
				'channel', jsonb_build_object('new', m.channel), 'broadcast_id', jsonb_build_object('new', m.broadcast_id), 'sent_at', jsonb_build_object('new', m.sent_at)) AS changes,
			m.sent_at AS at
		UNION ALL
		SELECT 'update', v.kind, jsonb_build_object(v.name, jsonb_build_object('old', NULL, 'new', v.at)), v.at
		FROM (VALUES ('updated', 'delivered_at', m.delivered_at), ('bounced', 'bounced_at', m.bounced_at), ('complained', 'complained_at', m.complained_at),
			('opened', 'opened_at', m.opened_at), ('clicked', 'clicked_at', m.clicked_at)) AS v(kind, name, at) WHERE v.at IS NOT NULL
		UNION ALL
		SELECT 'update', 'updated', jsonb_build_object('status_info', jsonb_build_object('old', NULL, 'new', m.status_info)), m.bounced_at
		WHERE m.bounced_at IS NOT NULL AND m.status_info IS NOT NULL
		UNION ALL
		SELECT 'update', 'link_clicked', jsonb_build_object('clicked_url', jsonb_build_object('new', l.url), 'broadcast_id', jsonb_build_object('new', m.broadcast_id),
			'template_id', jsonb_build_object('new', m.template_id), 'automation_id', jsonb_build_object('new', m.automation_id)), m.clicked_at
		FROM jsonb_object_keys(CASE WHEN jsonb_typeof(m.clicked_links) = 'object' THEN m.clicked_links ELSE '{}'::jsonb END) AS l(url) WHERE m.clicked_at IS NOT NULL
	) e
	ORDER BY m.contact_id, e.at`

// demoTimelineBatch is how many emails get their timeline together. Each entry puts its contact in
// the queue of the segments, whose rows stay locked until the end of the statement.
const demoTimelineBatch = 500

// recordDemoMessages completes the emails seeded since the last call, which only have a row in the
// message history. An email completed before is left as it is.
func (s *DemoService) recordDemoMessages(ctx context.Context, workspaceID string) error {
	db, err := s.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to get workspace connection: %w", err)
	}
	for _, statement := range demoMessageStatements {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("failed to complete the seeded emails: %w", err)
		}
	}
	for {
		result, err := db.ExecContext(ctx, demoMessageTimelineQuery, demoTimelineBatch)
		if err != nil {
			return fmt.Errorf("failed to write the timeline of the seeded emails: %w", err)
		}
		if written, err := result.RowsAffected(); err != nil || written == 0 {
			return err
		}
	}
}

// demoIntegrationUsageQuery writes what the demo's integrations sent: the main one its whole 24 hour
// cap over the current hour and the two before it, so it stays there until they are a day old, and
// the backup what came after. The days before count toward the monthly caps only.
const demoIntegrationUsageQuery = `INSERT INTO integration_cap_buckets (integration_id, bucket_start, counted_sends)
	SELECT u.integration_id, date_trunc('hour', statement_timestamp(), 'UTC') - make_interval(hours => u.hours_ago), u.sends
	FROM (
		VALUES ($1, 2, $3::int - $3::int / 2 - $3::int / 4), ($1, 1, $3::int / 2), ($1, 0, $3::int / 4), ($2, 0, 140)
		UNION ALL
		SELECT $1, 24 * day + 3, 260 + (day * 37) % 90 FROM generate_series(1, 30) AS day
		UNION ALL
		SELECT $2, 24 * day + 2, 20 + (day * 23) % 60 FROM generate_series(1, 30) AS day
	) AS u(integration_id, hours_ago, sends)`

// seedIntegrationUsage gives the demo's integrations the sends their caps are shown against.
func (s *DemoService) seedIntegrationUsage(ctx context.Context, workspaceID, mainID, backupID string) error {
	db, err := s.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to get workspace connection: %w", err)
	}
	if _, err := db.ExecContext(ctx, demoIntegrationUsageQuery, mainID, backupID, demoMainCap24h); err != nil {
		return fmt.Errorf("failed to write what the demo integrations sent: %w", err)
	}
	return nil
}
