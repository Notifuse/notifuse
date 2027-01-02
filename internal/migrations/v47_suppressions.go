package migrations

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service/sending/decision"
)

// v47RefusalSteps gather, per address, what the previous version kept of its bounces and complaints:
// a status on the lists of a contact, or on the hashes of one who is gone. The status does not say
// why an address bounced: the events its provider sent do, as long as they are kept.
var v47RefusalSteps = []string{
	`CREATE TEMPORARY TABLE v47_refusals ON COMMIT DROP AS
		SELECT address_hash, bool_or(status = 'complained') AS complained, max(refused_at) AS refused_at, min(refused_at) AS first_refused_at,
			max(contact_id::text)::uuid AS contact_id, bool_or(contact_id IS NULL) AS left_behind
		FROM (
			SELECT contact_opt_out_hash(c.email) AS address_hash, cl.status, cl.updated_at AS refused_at, c.id AS contact_id
			FROM contact_lists cl JOIN contacts c ON c.id = cl.contact_id WHERE cl.status IN ('bounced', 'complained')
			UNION ALL
			SELECT email_hash, status, opted_out_at, NULL FROM contact_opt_out_hashes WHERE status IN ('bounced', 'complained')
		) refused GROUP BY address_hash`,
	`CREATE UNIQUE INDEX ON v47_refusals(address_hash)`,
	`CREATE INDEX ON v47_refusals(contact_id)`,
	`ANALYZE v47_refusals`,
	// The events of every address, by hash: a deleted contact is only known by theirs. A diagnostic of a
	// few words can be the whole reason of a bounce. Only a passage of a long one matters, and long ones
	// differ from one bounce to the next.
	`CREATE TEMPORARY TABLE v47_events ON COMMIT DROP AS
		SELECT a.address_hash, a.address, e.type, e.contact_id, e.message_id, e.timestamp AS at, e.source, COALESCE(e.bounce_type, '') AS bounce_type,
			COALESCE(e.bounce_category, '') AS bounce_category,
			CASE WHEN length(btrim(e.bounce_diagnostic)) <= 64 THEN btrim(e.bounce_diagnostic)
				WHEN e.bounce_diagnostic ~ '\y4\.4\.7\y' OR strpos(lower(e.bounce_diagnostic), 'message expired') > 0 THEN 'message expired'
				ELSE '' END AS diagnostic, NULL::text AS kind
		FROM (SELECT recipient_email AS address, contact_opt_out_hash(recipient_email) AS address_hash FROM inbound_webhook_events
			WHERE type IN ('bounce', 'complaint') AND EXISTS (SELECT 1 FROM v47_refusals) GROUP BY recipient_email) a
		JOIN inbound_webhook_events e ON e.recipient_email = a.address AND e.type IN ('bounce', 'complaint')
		WHERE EXISTS (SELECT 1 FROM v47_refusals r WHERE r.address_hash = a.address_hash OR r.contact_id = e.contact_id)`,
	`CREATE INDEX ON v47_events(address_hash)`,
	`CREATE INDEX ON v47_events(contact_id)`,
	`ANALYZE v47_events`,
}

// v47BlockStatements write the blocks. In doubt the block is that of soft bounces, which stops the
// marketing emails only: the previous version kept sending receipts to these addresses, and the
// first bounce of a dead one stops them too.
var v47BlockStatements = []string{
	`INSERT INTO suppressions (address_hash, cause, active, suppressed_at, origin)
		SELECT address_hash, cause, true, at, '` + string(domain.SuppressionOriginMigration) + `' FROM v47_blocks
		ON CONFLICT (address_hash, cause) DO NOTHING`,
	`INSERT INTO address_states (address_hash, last_delivered_at)
		SELECT b.address_hash, max(d.delivered_at) FROM (SELECT DISTINCT address_hash FROM v47_blocks) b
		LEFT JOIN v47_deliveries d ON d.address_hash = b.address_hash GROUP BY b.address_hash
		ON CONFLICT (address_hash) DO NOTHING`,
	// The engine counts them again at each delivery: without them, it would lift the block.
	`INSERT INTO soft_bounces (address_hash, message_id, bounced_at)
		SELECT e.address_hash, e.message_id, min(e.at) FROM v47_events e
		JOIN v47_blocks b ON b.address_hash = e.address_hash AND b.cause = '` + string(domain.SuppressionCauseSoftBounce) + `'
		LEFT JOIN (SELECT address_hash, max(delivered_at) AS at FROM v47_deliveries GROUP BY address_hash) d ON d.address_hash = e.address_hash
		WHERE e.kind = '` + string(domain.SendReturnKindSoftBounce) + `' AND e.message_id IS NOT NULL AND (d.at IS NULL OR e.at > d.at)
		GROUP BY e.address_hash, e.message_id
		ON CONFLICT (address_hash, message_id) DO NOTHING`,
}

// v47BlocksSQL decides the blocks of each address. A contact who changed address after the bounce
// brought the status to the new one: it has no block when a bounce of the old address is kept from
// before the status, since every event after it is kept too and none is about the new one. The refusal
// that a deleted contact left on the new address still blocks it.
const v47BlocksSQL = `CREATE TEMPORARY TABLE v47_blocks ON COMMIT DROP AS
	WITH known AS (
		SELECT r.*,
			(SELECT max(e.at) FROM v47_events e WHERE e.address_hash = r.address_hash AND e.kind = 'hard_bounce') AS hard_at,
			(SELECT max(e.at) FROM v47_events e WHERE e.address_hash = r.address_hash AND e.type = 'complaint') AS complaint_at,
			EXISTS (SELECT 1 FROM v47_events e WHERE e.address_hash = r.address_hash AND e.type = 'bounce') AS explained,
			EXISTS (SELECT 1 FROM v47_events e WHERE e.contact_id = r.contact_id AND e.address_hash <> r.address_hash
				AND e.type = 'bounce' AND e.at <= r.first_refused_at) AS moved
		FROM v47_refusals r
	)
	SELECT address_hash, 'complaint' AS cause, COALESCE(complaint_at, refused_at) AS at, false AS unknown FROM known WHERE complained OR complaint_at IS NOT NULL
	UNION ALL
	SELECT address_hash, 'hard_bounce', hard_at, false FROM known WHERE hard_at IS NOT NULL
	UNION ALL
	SELECT address_hash, 'soft_bounce', refused_at, NOT explained FROM known
	WHERE NOT complained AND complaint_at IS NULL AND hard_at IS NULL AND (explained OR left_behind OR NOT moved)`

const v47DeliveriesSQL = `CREATE TEMPORARY TABLE v47_deliveries ON COMMIT DROP AS
	SELECT a.address_hash, max(m.delivered_at) AS delivered_at
	FROM (
		SELECT b.address_hash, c.email AS address FROM v47_blocks b JOIN v47_refusals r ON r.address_hash = b.address_hash JOIN contacts c ON c.id = r.contact_id
		UNION SELECT e.address_hash, e.address FROM v47_events e JOIN v47_blocks b ON b.address_hash = e.address_hash
	) a JOIN message_history m ON m.contact_email = a.address AND m.delivered_at IS NOT NULL
	GROUP BY a.address_hash`

// v47ConvertRefusals turns the bounces and complaints kept on lists into blocks on the address, and
// their statuses into unsubscribes: a contact who unsubscribed after a bounce stayed "bounced", with
// no trace of it in some cases, so giving a status back could lose a refusal.
func v47ConvertRefusals(ctx context.Context, db DBExecutor, _ string, _ *domain.Workspace, summary *v47Summary) error {
	if err := v47ExecAll(ctx, db, "gather the bounces and complaints", v47RefusalSteps); err != nil {
		return err
	}
	if err := v47ClassifyBounces(ctx, db); err != nil {
		return err
	}
	if err := v47ExecAll(ctx, db, "decide the blocks", []string{v47BlocksSQL, `CREATE INDEX ON v47_blocks(address_hash)`, `ANALYZE v47_blocks`, v47DeliveriesSQL}); err != nil {
		return err
	}
	if err := v47ExecAll(ctx, db, "block the addresses", v47BlockStatements); err != nil {
		return err
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE cause = 'complaint'), count(*) FILTER (WHERE cause = 'hard_bounce'),
		count(*) FILTER (WHERE cause = 'soft_bounce' AND NOT unknown), count(*) FILTER (WHERE unknown) FROM v47_blocks`).
		Scan(&summary.complaints, &summary.hardBounces, &summary.softBounces, &summary.bouncesNotKnown); err != nil {
		return fmt.Errorf("failed to count the blocks: %w", err)
	}
	// Nothing changed for the contact: no timeline, no webhook, no automation. Only the segments that
	// read these statuses do.
	if err := v47ExecAll(ctx, db, "unsubscribe the bounces and complaints", []string{
		`INSERT INTO contact_segment_queue (contact_id, queued_at)
			SELECT DISTINCT cl.contact_id, CURRENT_TIMESTAMP FROM contact_lists cl JOIN contacts c ON c.id = cl.contact_id WHERE cl.status IN ('bounced', 'complained')
			ON CONFLICT (contact_id) DO NOTHING`,
		`ALTER TABLE contact_lists DISABLE TRIGGER USER`,
	}); err != nil {
		return err
	}
	unsubscribed, err := v47Count(ctx, db, "unsubscribe the bounces and complaints", `UPDATE contact_lists SET status = 'unsubscribed' WHERE status IN ('bounced', 'complained')`)
	if err != nil {
		return err
	}
	summary.unsubscribed = unsubscribed
	return v47ExecAll(ctx, db, "unsubscribe the bounces and complaints", []string{
		`ALTER TABLE contact_lists ENABLE TRIGGER USER`,
		`UPDATE contact_opt_out_hashes SET status = 'unsubscribed' WHERE status IN ('bounced', 'complained')`,
	})
}

// v47HardBounceOfRemovedProvider reports whether a removed provider described a bounce as permanent.
// The engine no longer reads the words of these providers, but the events they sent are still stored.
func v47HardBounceOfRemovedProvider(source, bounceType, category string) bool {
	switch source {
	case "mailjet":
		return strings.EqualFold(strings.TrimSpace(bounceType), "hardbounce")
	case "sparkpost":
		return slices.Contains([]string{"10", "30", "90"}, strings.TrimSpace(category))
	}
	return false
}

// v47ClassifyBounces says of each bounce whether it is permanent, as the engine would. The bounces
// that a provider describes alike are classified once.
func v47ClassifyBounces(ctx context.Context, db DBExecutor) error {
	rows, err := db.QueryContext(ctx, `SELECT DISTINCT source, bounce_type, bounce_category, diagnostic FROM v47_events WHERE type = 'bounce'`)
	if err != nil {
		return fmt.Errorf("failed to read the bounces: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var described v47Columns
	for rows.Next() {
		var source, bounceType, category, diagnostic string
		if err := rows.Scan(&source, &bounceType, &category, &diagnostic); err != nil {
			return fmt.Errorf("failed to read a bounce: %w", err)
		}
		kind := decision.ClassifyBounce(domain.BounceInput{
			Provider: domain.EmailProviderKind(source), Type: bounceType, Subtype: category, Diagnostic: diagnostic,
		})
		if v47HardBounceOfRemovedProvider(source, bounceType, category) {
			kind = domain.SendReturnKindHardBounce
		}
		described.add(source, bounceType, category, diagnostic, string(kind))
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("failed to read the bounces: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("failed to read the bounces: %w", err)
	}
	if len(described) == 0 {
		return nil
	}
	return v47Exec(ctx, db, "classify the bounces", `UPDATE v47_events e SET kind = k.kind
		FROM unnest($1::text[], $2::text[], $3::text[], $4::text[], $5::text[]) AS k(source, bounce_type, bounce_category, diagnostic, kind)
		WHERE e.type = 'bounce' AND e.source = k.source AND e.bounce_type = k.bounce_type AND e.bounce_category = k.bounce_category AND e.diagnostic = k.diagnostic`,
		described.args()...)
}
