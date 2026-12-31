package migrations

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/lib/pq"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service/sending"
)

// v47BroadcastEmailsSQL tells that emails of the broadcast b exist, or existed.
const v47BroadcastEmailsSQL = `(COALESCE(b.enqueued_count, 0) > 0
	OR EXISTS (SELECT 1 FROM email_queue q WHERE q.source_type = 'broadcast' AND q.source_id = b.id)
	OR EXISTS (SELECT 1 FROM message_history m WHERE m.broadcast_id = b.id))`

// v47BroadcastStatusSQL gives each broadcast its status in the engine, in one pass.
//
// The check before the upgrade refuses one that is sending. One the previous version set to send
// behind it never did, since it could not write its task: it leaves as soon as the engine runs, or
// waits when its user paused it. One found with emails is failed: nothing says who is left.
const v47BroadcastStatusSQL = `WITH converted AS (
		SELECT b.id, CASE
			WHEN b.status IN ('draft', 'cancelled', 'failed') THEN b.status
			WHEN b.status IN ('processed', 'sent') THEN 'completed'
			WHEN b.status = 'paused' AND b.completed_at IS NOT NULL THEN 'completed'
			WHEN ` + v47BroadcastEmailsSQL + ` THEN 'started'
			WHEN b.status IN ('scheduled', 'paused') THEN b.status
			WHEN b.status IN ('processing', 'sending') THEN 'due'
			ELSE 'started' END AS status
		FROM broadcasts b
	)
	UPDATE broadcasts b SET
		status = CASE c.status WHEN 'started' THEN 'failed' WHEN 'due' THEN 'scheduled' ELSE c.status END,
		commercial = b.audience->'exclude_unsubscribed' IS DISTINCT FROM 'false'::jsonb,
		audience_total = COALESCE(b.enqueued_count, 0),
		copy_state = CASE WHEN c.status IN ('completed', 'failed', 'started') THEN 'purged' ELSE 'none' END,
		completed_at = CASE c.status WHEN 'completed' THEN COALESCE(b.completed_at, b.updated_at)
			WHEN 'cancelled' THEN COALESCE(b.completed_at, b.cancelled_at, b.updated_at) END,
		failed_at = CASE c.status WHEN 'failed' THEN COALESCE(b.completed_at, b.updated_at) WHEN 'started' THEN clock_timestamp() END,
		next_due_at = CASE c.status WHEN 'due' THEN clock_timestamp() END,
		started_at = CASE WHEN c.status IN ('due', 'scheduled', 'draft') THEN NULL ELSE b.started_at END,
		paused_at = CASE c.status WHEN 'paused' THEN COALESCE(b.paused_at, b.updated_at) END,
		pause_cause = CASE c.status WHEN 'paused' THEN '` + string(domain.BroadcastPauseCauseUserManual) + `' END,
		pause_reason = NULL
	FROM converted c WHERE c.id = b.id
	RETURNING b.id, b.status, c.status = 'started', b.next_due_at IS NOT NULL, b.audience, b.commercial, b.schedule, b.test_settings`

type v47Broadcast struct {
	id, status   string
	due          bool
	settings     domain.BroadcastSettings
	unreadable   bool
	scheduledAt  *time.Time
	scheduleJSON []byte
}

// v47ConvertBroadcasts gives every broadcast its status in the engine, and keeps the time of those
// that wait for it. One that scheduling would refuse is paused, for its user to look at.
func v47ConvertBroadcasts(ctx context.Context, db DBExecutor, _ string, workspace *domain.Workspace, summary *v47Summary) error {
	broadcasts, err := v47ReadBroadcasts(ctx, db, summary)
	if err != nil {
		return err
	}
	templates, err := v47ReadTemplates(ctx, db, broadcasts)
	if err != nil {
		return err
	}
	var dated, waiting, refused []string
	var dates []time.Time
	for _, b := range broadcasts {
		if b.scheduledAt != nil {
			dated, dates = append(dated, b.id), append(dates, *b.scheduledAt)
		}
		switch {
		case b.status != string(domain.BroadcastStatusScheduled):
		case b.unreadable, b.scheduledAt == nil && !b.due, sending.CheckScheduled(ctx, workspace, b.settings, templates) != nil:
			refused = append(refused, b.id)
		default:
			waiting = append(waiting, b.id)
		}
	}
	// A broadcast that was sent at once has no date: it takes the time it was to leave.
	if err := v47Exec(ctx, db, "keep the dates of the broadcasts", `UPDATE broadcasts b SET scheduled_at = d.at
		FROM unnest($1::text[], $2::timestamptz[]) AS d(id, at) WHERE d.id = b.id`, pq.Array(dated), pq.Array(v47Times(dates))); err != nil {
		return err
	}
	if err := v47Exec(ctx, db, "schedule the broadcasts", `UPDATE broadcasts SET next_due_at = COALESCE(next_due_at, scheduled_at),
		scheduled_at = COALESCE(next_due_at, scheduled_at) WHERE id = ANY($1::text[])`, pq.Array(v46NonNil(waiting))); err != nil {
		return err
	}
	if summary.broadcastsPaused, err = v47Count(ctx, db, "pause the broadcasts that cannot leave", v47PauseSQL+`id = ANY($1::text[])`, pq.Array(v46NonNil(refused))); err != nil {
		return err
	}
	late, err := v47PauseLateBroadcasts(ctx, db)
	if err != nil {
		return err
	}
	summary.broadcastsPaused += late
	if err := v47Exec(ctx, db, "date the paused broadcasts", `UPDATE broadcasts SET scheduled_at = paused_at
		WHERE status = 'paused' AND scheduled_at IS NULL AND NOT (id = ANY($1::text[]))`, pq.Array(v46NonNil(refused))); err != nil {
		return err
	}
	return v47ExecAll(ctx, db, "remove the columns of the previous engine", []string{
		`ALTER TABLE broadcasts
			DROP COLUMN IF EXISTS schedule,
			DROP COLUMN IF EXISTS enqueued_count,
			DROP COLUMN IF EXISTS test_phase_recipient_count,
			DROP COLUMN IF EXISTS winner_phase_recipient_count`,
		`ALTER TABLE broadcasts
			DROP CONSTRAINT IF EXISTS broadcasts_status_check,
			ADD CONSTRAINT broadcasts_status_check CHECK (status IN ('draft', 'scheduled', 'sending', 'paused', 'completed', 'cancelled', 'failed'))`,
	})
}

const v47PauseSQL = `UPDATE broadcasts SET status = 'paused', paused_at = clock_timestamp(),
	pause_cause = '` + string(domain.BroadcastPauseCauseUpgrade) + `', next_due_at = NULL, updated_at = clock_timestamp()
	WHERE status = 'scheduled' AND `

// v47PauseLateBroadcasts pauses the broadcasts more than a day late. The previous version left one
// scheduled for ever when its task was gone: the engine, which needs none, would send it months later.
func v47PauseLateBroadcasts(ctx context.Context, db DBExecutor) (int64, error) {
	return v47Count(ctx, db, "pause the broadcasts that are late", v47PauseSQL+`next_due_at < clock_timestamp() - interval '24 hours'`)
}

func v47ReadBroadcasts(ctx context.Context, db DBExecutor, summary *v47Summary) ([]v47Broadcast, error) {
	if err := v47Exec(ctx, db, "shorten the A/B tests", `UPDATE broadcasts SET test_settings = jsonb_set(test_settings, '{test_duration_hours}', '72')
		WHERE CASE WHEN jsonb_typeof(test_settings->'test_duration_hours') = 'number' THEN (test_settings->>'test_duration_hours')::numeric > 72 ELSE false END`); err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, v47BroadcastStatusSQL)
	if err != nil {
		return nil, fmt.Errorf("failed to convert the broadcasts: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var broadcasts []v47Broadcast
	for rows.Next() {
		var b v47Broadcast
		var started bool
		var audience, test []byte
		if err := rows.Scan(&b.id, &b.status, &started, &b.due, &audience, &b.settings.Commercial, &b.scheduleJSON, &test); err != nil {
			return nil, fmt.Errorf("failed to read a broadcast: %w", err)
		}
		if started {
			summary.broadcastsFailed++
		}
		b.unreadable = json.Unmarshal(audience, &b.settings.Audience) != nil || json.Unmarshal(test, &b.settings.Test) != nil
		b.scheduledAt = v47ScheduledAt(b.scheduleJSON)
		broadcasts = append(broadcasts, b)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to read the broadcasts: %w", err)
	}
	return broadcasts, nil
}

// v47ScheduledAt returns when a schedule says that a broadcast leaves, in the time zone of the
// broadcast, or nil when it does not say.
func v47ScheduledAt(schedule []byte) *time.Time {
	var settings domain.ScheduleSettings
	if json.Unmarshal(schedule, &settings) != nil {
		return nil
	}
	at, err := settings.ParseScheduledDateTime()
	if err != nil || at.IsZero() {
		return nil
	}
	// PostgreSQL does not read the year 0, and Go writes no year of five digits.
	if year := at.UTC().Year(); year < 1 || year > 9999 {
		return nil
	}
	return &at
}

// v47Times writes times as PostgreSQL reads them: pq.Array has no form for a time.
func v47Times(times []time.Time) []string {
	texts := make([]string, len(times))
	for i, at := range times {
		texts[i] = at.UTC().Format(time.RFC3339Nano)
	}
	return texts
}

// v47Templates holds the templates of the broadcasts that wait. They are read at once: the
// transaction could not go on after a read that fails.
type v47Templates map[string]*domain.Template

var errV47NoTemplate = errors.New("the template does not exist")

func (t v47Templates) GetTemplateByID(_ context.Context, _, id string, _ int64) (*domain.Template, error) {
	if template := t[id]; template != nil {
		return template, nil
	}
	return nil, errV47NoTemplate
}

func v47ReadTemplates(ctx context.Context, db DBExecutor, broadcasts []v47Broadcast) (v47Templates, error) {
	var ids []string
	for _, b := range broadcasts {
		if b.status == string(domain.BroadcastStatusScheduled) {
			for _, variation := range b.settings.Test.Variations {
				ids = append(ids, variation.TemplateID)
			}
		}
	}
	templates := v47Templates{}
	if len(ids) == 0 {
		return templates, nil
	}
	rows, err := db.QueryContext(ctx, `SELECT DISTINCT ON (id) id, email, translations FROM templates
		WHERE id = ANY($1::text[]) AND deleted_at IS NULL ORDER BY id, version DESC`, pq.Array(ids))
	if err != nil {
		return nil, fmt.Errorf("failed to read the templates of the broadcasts: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id string
		var email, translations sql.NullString
		if err := rows.Scan(&id, &email, &translations); err != nil {
			return nil, fmt.Errorf("failed to read a template: %w", err)
		}
		// One that cannot be read refuses nothing, as when a broadcast is scheduled.
		var template domain.Template
		if email.Valid && json.Unmarshal([]byte(email.String), &template.Email) != nil {
			continue
		}
		if translations.Valid && json.Unmarshal([]byte(translations.String), &template.Translations) != nil {
			continue
		}
		templates[id] = &template
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to read the templates of the broadcasts: %w", err)
	}
	return templates, nil
}
