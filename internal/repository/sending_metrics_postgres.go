package repository

import (
	"context"
	"fmt"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
)

// SendGauges counts what waits in a workspace. It locks nothing: the workspace can be upgraded meanwhile.
func (r *SendingRepository) SendGauges(ctx context.Context, workspaceID string) (domain.SendGauges, error) {
	gauges := domain.SendGauges{Requests: map[domain.SendRole]map[domain.SendRequestStatus]int64{}, OldestDue: map[domain.SendRole]time.Duration{}}
	db, err := r.connection(ctx, workspaceID)
	if err != nil {
		return gauges, err
	}
	rows, err := db.QueryContext(ctx, `SELECT q.role, q.status, count(*),
			COALESCE(extract(epoch FROM statement_timestamp() - min(q.eligible_at) FILTER (WHERE q.status IN ('queued', 'retry') AND q.eligible_at <= statement_timestamp()
				AND (q.source_kind <> 'broadcast' OR b.status = 'processing' AND b.deleted_at IS NULL))), 0)::float8
		FROM send_requests q LEFT JOIN broadcasts b ON q.source_kind = 'broadcast' AND b.id = q.source_id GROUP BY q.role, q.status`)
	if err != nil {
		return gauges, fmt.Errorf("failed to count the emails that wait: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var role domain.SendRole
		var status domain.SendRequestStatus
		var waiting int64
		var oldest float64
		if err := rows.Scan(&role, &status, &waiting, &oldest); err != nil {
			return gauges, fmt.Errorf("failed to count the emails that wait: %w", err)
		}
		if gauges.Requests[role] == nil {
			gauges.Requests[role] = map[domain.SendRequestStatus]int64{}
		}
		gauges.Requests[role][status] = waiting
		gauges.OldestDue[role] = max(gauges.OldestDue[role], fromSeconds(oldest))
	}
	if err := rows.Err(); err != nil {
		return gauges, fmt.Errorf("failed to count the emails that wait: %w", err)
	}
	var oldest float64
	if err := db.QueryRowContext(ctx, `SELECT count(*), COALESCE(extract(epoch FROM statement_timestamp() - min(created_at)), 0)::float8
		FROM outbox WHERE done_at IS NULL`).Scan(&gauges.Effects, &oldest); err != nil {
		return gauges, fmt.Errorf("failed to count the effects that wait: %w", err)
	}
	gauges.OldestEffect = fromSeconds(oldest)
	return gauges, nil
}

func fromSeconds(value float64) time.Duration { return time.Duration(value * float64(time.Second)) }
