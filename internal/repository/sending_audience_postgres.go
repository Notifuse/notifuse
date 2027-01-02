package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/lib/pq"

	"github.com/Notifuse/notifuse/internal/domain"
)

// audienceSQL selects the contacts a broadcast is for. $1 is its list, $2 its segments.
//
// A commercial broadcast leaves out whoever unsubscribed from the list; the others are notices everyone must
// get. Neither writes to a contact who never confirmed a double opt-in, unless something else shows that the
// contact is a real one. What stops an address is read when its email is about to leave, not here: a list can
// still say that a contact bounced or complained, which nothing reads any more.
func audienceSQL(broadcast domain.BroadcastState) string {
	segments := ""
	if len(broadcast.Audience.Segments) > 0 {
		segments = ` AND EXISTS (SELECT 1 FROM contact_segments cs WHERE cs.contact_id = c.id AND cs.segment_id = ANY($2::text[]))`
	}
	if broadcast.Audience.List == "" && !broadcast.Commercial {
		const subscribed = `SELECT 1 FROM contact_lists cl JOIN lists l ON l.id = cl.list_id
				WHERE cl.contact_id = c.id AND cl.deleted_at IS NULL AND l.deleted_at IS NULL`
		return `SELECT c.id FROM contacts c
			WHERE $1::text = '' AND $2::text[] IS NOT NULL
			AND (NOT EXISTS (` + subscribed + ` AND l.is_double_optin AND cl.status = 'pending')
				OR EXISTS (` + subscribed + ` AND (cl.status <> 'pending' OR NOT l.is_double_optin)))` + segments
	}
	refusal := ""
	if broadcast.Commercial {
		refusal = ` AND cl.status <> 'unsubscribed'`
	}
	return `SELECT c.id FROM contacts c
			JOIN contact_lists cl ON cl.contact_id = c.id
			JOIN lists l ON l.id = cl.list_id
			WHERE cl.list_id = $1::text AND $2::text[] IS NOT NULL AND cl.deleted_at IS NULL AND l.deleted_at IS NULL
			AND (cl.status <> 'pending' OR NOT l.is_double_optin)` + refusal + segments
}

// copyAudienceSQL writes the audience of a departure. The order is drawn from the broadcast and the
// departure, so that neither the sample of a test nor who is served first depends on the age of the
// contacts. The first ranks are the sample: see decision.SampleSize and decision.VariationForRank.
func copyAudienceSQL(broadcast domain.BroadcastState) string {
	return `INSERT INTO broadcast_recipients (broadcast_id, departure_seq, recipient_rank, contact_id, is_ab_sample, ab_variation_index)
		WITH audience AS (` + audienceSQL(broadcast) + `),
		ranked AS (
			SELECT id, (row_number() OVER (ORDER BY hashtextextended(id::text, hashtextextended($3::text, $4::bigint)), id) - 1)::integer AS rank, count(*) OVER () AS total
			FROM audience
		)
		SELECT $3::text, $4::integer, rank, id, sampled, CASE WHEN sampled THEN rank % $6::integer + 1 END
		FROM ranked CROSS JOIN LATERAL (SELECT rank < LEAST(GREATEST(total * $5::integer / 100, $6::integer), total) AS sampled) s`
}

// copyAudience writes the audience of a departure, and returns how many contacts it has.
func copyAudience(ctx context.Context, tx *sql.Tx, broadcastID string, departureSeq int, broadcast domain.BroadcastState) (int64, error) {
	percent, variations := 0, 0
	if broadcast.HasTest() {
		percent, variations = broadcast.Test.SamplePercentage, len(broadcast.Test.Variations)
	}
	written, err := tx.ExecContext(ctx, copyAudienceSQL(broadcast), broadcast.Audience.List, pq.Array(nonNil(broadcast.Audience.Segments)),
		broadcastID, departureSeq, percent, variations)
	if err != nil {
		return 0, fmt.Errorf("failed to copy the audience of the broadcast: %w", err)
	}
	// The first emails are created at once, long before PostgreSQL looks at the new rows by itself: until
	// then it takes the copy for a few rows, and reads the whole of it for each step.
	if _, err := tx.ExecContext(ctx, `ANALYZE broadcast_recipients`); err != nil {
		return 0, fmt.Errorf("failed to measure the copy of the audience: %w", err)
	}
	return written.RowsAffected()
}

// CountAudience counts the contacts that a broadcast with this audience would be for if it started now. A list
// or a segment that does not exist has nobody.
func (r *SendingRepository) CountAudience(ctx context.Context, workspaceID string, audience domain.AudienceSettings, commercial bool) (int, error) {
	db, err := r.connection(ctx, workspaceID)
	if err != nil {
		return 0, err
	}
	var count int
	err = db.QueryRowContext(ctx, `SELECT count(*) FROM (`+audienceSQL(domain.BroadcastState{Audience: audience, Commercial: commercial})+`) audience`,
		audience.List, pq.Array(nonNil(audience.Segments))).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("failed to count the audience of the broadcast: %w", err)
	}
	return count, nil
}

// requireAudience returns ErrBroadcastAudienceGone when the list of a broadcast or one of its segments no
// longer exists. It is called once the audience is copied: a list deleted just before the copy would
// otherwise look like one without any contact.
func requireAudience(ctx context.Context, tx *sql.Tx, broadcast domain.BroadcastState) error {
	var listExists, segmentsExist bool
	err := tx.QueryRowContext(ctx, `SELECT
			$1::text = '' AND NOT $3::boolean OR EXISTS (SELECT 1 FROM lists WHERE id = $1 AND deleted_at IS NULL),
			NOT EXISTS (SELECT 1 FROM unnest($2::text[]) AS wanted(id) WHERE NOT EXISTS (SELECT 1 FROM segments s WHERE s.id = wanted.id AND s.status <> 'deleted'))`,
		broadcast.Audience.List, pq.Array(nonNil(broadcast.Audience.Segments)), broadcast.Commercial).Scan(&listExists, &segmentsExist)
	switch {
	case err != nil:
		return fmt.Errorf("failed to check the audience of the broadcast: %w", err)
	case !listExists:
		return &domain.ErrBroadcastAudienceGone{Reason: domain.BroadcastFailureReasonListDeleted}
	case !segmentsExist:
		return &domain.ErrBroadcastAudienceGone{Reason: domain.BroadcastFailureReasonSegmentDeleted}
	}
	return nil
}

// BroadcastWork reads what is left of a broadcast.
func (r *SendingRepository) BroadcastWork(ctx context.Context, workspaceID, broadcastID string) (domain.BroadcastWork, error) {
	var work domain.BroadcastWork
	db, err := r.connection(ctx, workspaceID)
	if err != nil {
		return work, err
	}
	// Whether the first recipient left is in the sample, in one order and in the other. Only the index of the
	// recipients left has these orders: another one would go through all those already written to.
	const left = `(SELECT r.is_ab_sample FROM broadcast_recipients r WHERE r.broadcast_id = b.id AND r.departure_seq = b.departure_seq AND r.status = 'pending' `
	err = db.QueryRowContext(ctx, `SELECT COALESCE(`+left+`ORDER BY r.is_ab_sample DESC, r.recipient_rank DESC LIMIT 1), false),
			COALESCE(NOT `+left+`ORDER BY r.is_ab_sample, r.recipient_rank LIMIT 1), false), emails.ready, emails.open, emails.cancellable
		FROM broadcasts b CROSS JOIN LATERAL (
			SELECT count(*) FILTER (WHERE s.eligible_at <= statement_timestamp()) AS ready, count(*) AS open,
				count(*) FILTER (WHERE s.status <> 'claimed' OR s.lease_until <= statement_timestamp()) AS cancellable
			FROM send_requests s WHERE s.source_kind = 'broadcast' AND s.source_id = b.id
		) emails
		WHERE b.id = $1`, broadcastID).Scan(&work.SampleLeft, &work.OthersLeft, &work.Ready, &work.Open, &work.Cancellable)
	if errors.Is(err, sql.ErrNoRows) {
		return work, domain.ErrBroadcastRunLost
	}
	if err != nil {
		return work, fmt.Errorf("failed to read what is left of the broadcast: %w", err)
	}
	return work, nil
}
