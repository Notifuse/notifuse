package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/lib/pq"

	"github.com/Notifuse/notifuse/internal/domain"
)

// runStep does one step of a broadcast in a transaction, once the broadcast is locked. allowed tells
// whether the step still applies to the broadcast as it is then: when it does not, nothing is written and
// the step was not done. A step that is done starts the count of the failed runs again.
func (r *SendingRepository) runStep(ctx context.Context, workspaceID string, run domain.BroadcastRun, allowed func(domain.BroadcastState) bool, step func(tx *sql.Tx, broadcast domain.BroadcastState) (bool, error)) (bool, error) {
	done := false
	err := r.inTx(ctx, workspaceID, false, func(tx *sql.Tx) error {
		var err error
		done, err = r.stepLocked(ctx, tx, run, allowed, step)
		return err
	})
	return done && err == nil, err
}

func (r *SendingRepository) stepLocked(ctx context.Context, tx *sql.Tx, run domain.BroadcastRun, allowed func(domain.BroadcastState) bool, step func(tx *sql.Tx, broadcast domain.BroadcastState) (bool, error)) (bool, error) {
	sendingBeforeBroadcastLock(ctx, run.BroadcastID)
	broadcast, err := lockRun(ctx, tx, run)
	if err != nil {
		return false, err
	}
	if !allowed(broadcast) {
		return false, nil
	}
	done, err := step(tx, broadcast)
	if err != nil || !done {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE broadcasts SET execution_attempts = 0 WHERE id = $1`, run.BroadcastID); err != nil {
		return false, fmt.Errorf("failed to write the progress of the broadcast: %w", err)
	}
	return true, nil
}

// lockContacts keeps contacts from being deleted or renamed until the transaction ends, and returns their
// addresses. Those that are gone are not in it.
func lockContacts(ctx context.Context, tx *sql.Tx, ids []string) (map[string]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, email FROM contacts WHERE id = ANY($1::uuid[]) ORDER BY id FOR KEY SHARE`, pq.Array(ids))
	if err != nil {
		return nil, fmt.Errorf("failed to lock the contacts: %w", err)
	}
	defer func() { _ = rows.Close() }()
	addresses := make(map[string]string, len(ids))
	for rows.Next() {
		var id, email string
		if err := rows.Scan(&id, &email); err != nil {
			return nil, fmt.Errorf("failed to read a contact: %w", err)
		}
		addresses[id] = email
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to lock the contacts: %w", err)
	}
	return addresses, nil
}

// recipient is a row in the copy of the audience.
type recipient struct {
	rank      int
	contactID string
	messageID string
}

func queryRecipients(ctx context.Context, tx *sql.Tx, query string, args ...interface{}) ([]recipient, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("failed to read the recipients: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var recipients []recipient
	for rows.Next() {
		var one recipient
		if err := rows.Scan(&one.rank, &one.contactID, &one.messageID); err != nil {
			return nil, fmt.Errorf("failed to read a recipient: %w", err)
		}
		recipients = append(recipients, one)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to read the recipients: %w", err)
	}
	return recipients, nil
}

// createEmailsSQL writes the history and the request of each recipient, and what its row says of them, in
// one statement. The variation is decided here, once the broadcast is locked: the winner when there is one,
// or the one the recipient drew. Each read of the copy is bounded by the ranks, so that it never goes
// through the whole of it.
const createEmailsSQL = `WITH chosen AS (
		SELECT r.recipient_rank, r.contact_id, k.email, $4::text || '_' || gen_random_uuid() AS id, COALESCE(NULLIF($7::integer, 0), r.ab_variation_index) AS variation
		FROM broadcast_recipients r JOIN unnest($5::uuid[], $6::text[]) AS k(id, email) ON k.id = r.contact_id
		WHERE r.broadcast_id = $1 AND r.departure_seq = $2 AND r.is_ab_sample = $14 AND r.recipient_rank = ANY($3::integer[]) AND r.status = 'pending'
	), placed AS (
		UPDATE broadcast_recipients r SET status = 'materialized', request_id = c.id, ab_variation_index = c.variation
		FROM chosen c WHERE r.broadcast_id = $1 AND r.departure_seq = $2 AND r.recipient_rank = ANY($3::integer[]) AND r.recipient_rank = c.recipient_rank
	), traced AS (
		INSERT INTO message_history (id, contact_email, contact_id, broadcast_id, list_id, template_id, channel, message_data, status, delivery_state, source_kind, created_at, updated_at)
		SELECT c.id, c.email, c.contact_id, $1, $9, ($8::text[])[c.variation], 'email', '{}'::jsonb, 'pending', 'none', 'broadcast', clock_timestamp(), clock_timestamp()
		FROM chosen c
	)
	INSERT INTO send_requests (id, source_kind, source_id, role, commercial, priority, contact_id, contact_email, list_id, ab_variation_index, template_id,
		status, eligible_at, expires_at, created_at, max_attempts)
	SELECT c.id, 'broadcast', $1, 'marketing', $10, $11, c.contact_id, c.email, $9, c.variation, ($8::text[])[c.variation],
		'queued', now.at, now.at + $13::interval, now.at, $12
	FROM chosen c CROSS JOIN (SELECT clock_timestamp() AS at) now`

func templatesOf(broadcast domain.BroadcastState) []string {
	templates := make([]string, len(broadcast.Test.Variations))
	for i, variation := range broadcast.Test.Variations {
		templates[i] = variation.TemplateID
	}
	return templates
}

// CreateBroadcastEmails writes the next emails of a broadcast. The recipients that were deleted since the
// departure leave the audience.
func (r *SendingRepository) CreateBroadcastEmails(ctx context.Context, workspaceID string, run domain.BroadcastRun, slice domain.BroadcastSlice, allowed func(domain.BroadcastState) bool) (bool, error) {
	done := false
	err := r.inTx(ctx, workspaceID, false, func(tx *sql.Tx) error {
		// The contacts are locked before the broadcast, so the recipients are read first, without a lock.
		recipients, err := queryRecipients(ctx, tx, `SELECT recipient_rank, contact_id, '' FROM broadcast_recipients
			WHERE broadcast_id = $1 AND departure_seq = (SELECT departure_seq FROM broadcasts WHERE id = $1) AND status = 'pending' AND is_ab_sample = $2
			ORDER BY recipient_rank LIMIT $3`, run.BroadcastID, slice.Sample, slice.Limit)
		if err != nil {
			return err
		}
		contacts := make([]string, len(recipients))
		for i, one := range recipients {
			contacts[i] = one.contactID
		}
		addresses, err := lockContacts(ctx, tx, contacts)
		if err != nil {
			return err
		}
		done, err = r.stepLocked(ctx, tx, run, allowed, func(tx *sql.Tx, broadcast domain.BroadcastState) (bool, error) {
			var ranks, missing []int64
			var ids, emails []string
			for _, one := range recipients {
				email, found := addresses[one.contactID]
				if !found {
					missing = append(missing, int64(one.rank))
					continue
				}
				ranks, ids, emails = append(ranks, int64(one.rank)), append(ids, one.contactID), append(emails, email)
			}
			if len(missing) > 0 {
				_, err := tx.ExecContext(ctx, `WITH removed AS (
						DELETE FROM broadcast_recipients WHERE broadcast_id = $1 AND departure_seq = $2 AND recipient_rank = ANY($3::integer[]) AND status = 'pending' RETURNING 1
					) UPDATE broadcasts SET audience_total = audience_total - (SELECT count(*) FROM removed) WHERE id = $1`,
					run.BroadcastID, broadcast.DepartureSeq, pq.Array(missing))
				if err != nil {
					return false, fmt.Errorf("failed to remove the deleted contacts from the audience: %w", err)
				}
			}
			if len(ranks) == 0 {
				return len(missing) > 0, nil
			}
			winner := broadcast.WinnerVariation()
			if winner == 0 && broadcast.Phase == domain.BroadcastABPhaseSendingWinner {
				return false, errors.New("the winner of the test is not one of its variations")
			}
			_, err := tx.ExecContext(ctx, createEmailsSQL, run.BroadcastID, broadcast.DepartureSeq, pq.Array(ranks), workspaceID, pq.Array(ids), pq.Array(emails),
				winner, pq.Array(templatesOf(broadcast)), orNull(broadcast.Audience.List), broadcast.Commercial, slice.Priority, slice.MaxAttempts, interval(slice.Validity), slice.Sample)
			if err != nil {
				return false, fmt.Errorf("failed to write the emails of the broadcast: %w", err)
			}
			return true, nil
		})
		return err
	})
	return done && err == nil, err
}

// StopBroadcastCreation ends the creation of a broadcast that lasted as long as it can, and its relaunch.
func (r *SendingRepository) StopBroadcastCreation(ctx context.Context, workspaceID string, run domain.BroadcastRun, allowed func(domain.BroadcastState) bool) (bool, error) {
	return r.runStep(ctx, workspaceID, run, allowed, func(tx *sql.Tx, _ domain.BroadcastState) (bool, error) {
		_, err := tx.ExecContext(ctx, `UPDATE broadcasts SET deadline_reached_at = clock_timestamp(), relaunch_active = false, relaunch_cursor = NULL, updated_at = clock_timestamp()
			WHERE id = $1`, run.BroadcastID)
		if err != nil {
			return false, fmt.Errorf("failed to end the creation of the emails: %w", err)
		}
		return true, nil
	})
}

const openBroadcastEmailsSQL = `EXISTS (SELECT 1 FROM send_requests s WHERE s.source_kind = 'broadcast' AND s.source_id = b.id)`

// EndBroadcastSample starts the time given to the test, once each email of the sample has its outcome.
func (r *SendingRepository) EndBroadcastSample(ctx context.Context, workspaceID string, run domain.BroadcastRun, allowed func(domain.BroadcastState) bool) (bool, error) {
	return r.runStep(ctx, workspaceID, run, allowed, func(tx *sql.Tx, _ domain.BroadcastState) (bool, error) {
		return changed(tx.ExecContext(ctx, `UPDATE broadcasts b SET ab_phase = 'waiting_winner', test_sent_at = clock_timestamp(), test_paused_seconds = 0, updated_at = clock_timestamp()
			WHERE b.id = $1 AND NOT `+openBroadcastEmailsSQL+`
			AND NOT EXISTS (SELECT 1 FROM broadcast_recipients r WHERE r.broadcast_id = b.id AND r.departure_seq = b.departure_seq AND r.is_ab_sample AND r.status = 'pending')`,
			run.BroadcastID))
	})
}

// changed tells whether a write changed a row.
func changed(result sql.Result, err error) (bool, error) {
	if err != nil {
		return false, fmt.Errorf("failed to write the broadcast: %w", err)
	}
	count, err := result.RowsAffected()
	return count > 0, err
}

// BroadcastTestResults reads what each variation of a test obtained, in their order. An email that was
// refused keeps its tracking flags in its history: only the ones that were sent count.
func (r *SendingRepository) BroadcastTestResults(ctx context.Context, workspaceID string, run domain.BroadcastRun, variations int) ([]domain.BroadcastVariationResult, error) {
	db, err := r.connection(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT r.ab_variation_index,
			count(*) FILTER (WHERE m.opens_tracked AND m.opened_at IS NOT NULL), count(*) FILTER (WHERE m.opens_tracked),
			count(*) FILTER (WHERE m.clicks_tracked AND m.clicked_at IS NOT NULL), count(*) FILTER (WHERE m.clicks_tracked)
		FROM broadcasts b
		JOIN broadcast_recipients r ON r.broadcast_id = b.id AND r.departure_seq = b.departure_seq AND r.is_ab_sample
		JOIN message_history m ON m.id = r.request_id
		WHERE b.id = $1 AND m.status = 'sent' AND r.ab_variation_index BETWEEN 1 AND $2
		GROUP BY r.ab_variation_index`, run.BroadcastID, variations)
	if err != nil {
		return nil, fmt.Errorf("failed to read the results of the test: %w", err)
	}
	defer func() { _ = rows.Close() }()
	results := make([]domain.BroadcastVariationResult, variations)
	for rows.Next() {
		var variation int
		var result domain.BroadcastVariationResult
		if err := rows.Scan(&variation, &result.Opened, &result.OpensTracked, &result.Clicked, &result.ClicksTracked); err != nil {
			return nil, fmt.Errorf("failed to read the results of a variation: %w", err)
		}
		results[variation-1] = result
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to read the results of the test: %w", err)
	}
	return results, nil
}

// writeWinner writes the winner of a test, unless it has one.
func writeWinner(ctx context.Context, tx *sql.Tx, broadcastID string, winner domain.BroadcastWinner) (bool, error) {
	return changed(tx.ExecContext(ctx, `UPDATE broadcasts SET winning_template = $2, winner_selection_origin = $3, winner_sent_at = clock_timestamp(), ab_phase = 'sending_winner',
			next_due_at = CASE WHEN status = 'sending' THEN clock_timestamp() END, updated_at = clock_timestamp()
		WHERE id = $1 AND winning_template IS NULL`, broadcastID, winner.TemplateID, winner.Origin))
}

// PickBroadcastWinner writes the winner the engine chose.
func (r *SendingRepository) PickBroadcastWinner(ctx context.Context, workspaceID string, run domain.BroadcastRun, winner domain.BroadcastWinner, allowed func(domain.BroadcastState) bool) (bool, error) {
	return r.runStep(ctx, workspaceID, run, allowed, func(tx *sql.Tx, _ domain.BroadcastState) (bool, error) {
		return writeWinner(ctx, tx, run.BroadcastID, winner)
	})
}

// cancellableSQL are the emails of a broadcast that no attempt holds.
const cancellableSQL = `source_kind = 'broadcast' AND source_id = $1 AND (status <> 'claimed' OR lease_until <= clock_timestamp())`

// cancelBroadcastEmails cancels up to limit emails that no attempt holds. No event says so: the end of the
// broadcast tells how many there were.
func cancelBroadcastEmails(ctx context.Context, tx *sql.Tx, broadcastID string, limit int) (bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id FROM send_requests WHERE `+cancellableSQL+` ORDER BY id LIMIT $2`, broadcastID, limit)
	if err != nil {
		return false, fmt.Errorf("failed to read the emails to cancel: %w", err)
	}
	ids, err := scanTexts(rows)
	if err != nil {
		return false, err
	}
	// The history is locked before the requests, as what comes back from a provider does.
	if _, err := tx.ExecContext(ctx, `SELECT 1 FROM message_history WHERE id = ANY($1) ORDER BY id FOR UPDATE`, pq.Array(ids)); err != nil {
		return false, fmt.Errorf("failed to lock the emails to cancel: %w", err)
	}
	var count int
	err = tx.QueryRowContext(ctx, `WITH held AS (
			SELECT id FROM send_requests WHERE id = ANY($2) AND `+cancellableSQL+` ORDER BY id FOR UPDATE
		), removed AS (
			DELETE FROM send_requests s USING held WHERE s.id = held.id RETURNING s.id
		), cancelled AS (
			UPDATE message_history m SET status = 'cancelled', cause = 'broadcast_cancelled', updated_at = clock_timestamp()
			FROM removed WHERE m.id = removed.id AND m.status = 'pending'
		)
		SELECT count(*) FROM removed`, broadcastID, pq.Array(ids)).Scan(&count)
	if err != nil {
		return false, fmt.Errorf("failed to cancel the emails: %w", err)
	}
	return count > 0, nil
}

func scanTexts(rows *sql.Rows) ([]string, error) {
	defer func() { _ = rows.Close() }()
	texts := []string{}
	for rows.Next() {
		var text string
		if err := rows.Scan(&text); err != nil {
			return nil, fmt.Errorf("failed to read a row: %w", err)
		}
		texts = append(texts, text)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to read the rows: %w", err)
	}
	return texts, nil
}

// CancelBroadcastEmails cancels up to limit emails of a cancelled broadcast.
func (r *SendingRepository) CancelBroadcastEmails(ctx context.Context, workspaceID string, run domain.BroadcastRun, limit int, allowed func(domain.BroadcastState) bool) (bool, error) {
	return r.runStep(ctx, workspaceID, run, allowed, func(tx *sql.Tx, _ domain.BroadcastState) (bool, error) {
		return cancelBroadcastEmails(ctx, tx, run.BroadcastID, limit)
	})
}

// BroadcastOutcomes returns how many emails of a broadcast have each status, in JSON, or nil when no webhook
// asks for the end of the broadcasts. It reads all the emails, so it is called before the broadcast is locked, once
// none is open. A provider can still correct one of them later, as after the end. A relaunch cannot come in
// between: the broadcast is not over.
func (r *SendingRepository) BroadcastOutcomes(ctx context.Context, workspaceID, broadcastID string) ([]byte, error) {
	db, err := r.connection(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	var outcomes []byte
	err = db.QueryRowContext(ctx, `SELECT CASE WHEN EXISTS (
			SELECT 1 FROM webhook_subscriptions s WHERE s.enabled AND $2 = ANY(ARRAY(SELECT jsonb_array_elements_text(s.settings->'event_types')))
		) THEN COALESCE((
			SELECT jsonb_object_agg(status, count) FROM (SELECT status, count(*) AS count FROM message_history WHERE broadcast_id = $1 AND status IS NOT NULL GROUP BY status) by_status
		), '{}'::jsonb) END`, broadcastID, broadcastFinishedEvent).Scan(&outcomes)
	if err != nil {
		return nil, fmt.Errorf("failed to count the emails of the broadcast: %w", err)
	}
	return outcomes, nil
}

// FinishBroadcast ends a broadcast that has nothing left to do, and asks for the event that says so, with
// these outcomes unless they are nil. The recipients it never wrote to are counted and keep their rows: a
// relaunch goes on with them.
func (r *SendingRepository) FinishBroadcast(ctx context.Context, workspaceID string, run domain.BroadcastRun, outcomes []byte, allowed func(domain.BroadcastState) bool) (bool, error) {
	return r.runStep(ctx, workspaceID, run, allowed, func(tx *sql.Tx, _ domain.BroadcastState) (bool, error) {
		done, err := changed(tx.ExecContext(ctx, `WITH unsent AS (
				SELECT count(*)::integer AS count FROM broadcast_recipients r JOIN broadcasts b ON b.id = r.broadcast_id AND b.departure_seq = r.departure_seq
				WHERE b.id = $1 AND b.copy_state = 'ready' AND r.status = 'pending'
			)
			UPDATE broadcasts b SET status = CASE b.status WHEN 'cancelled' THEN 'cancelled' ELSE 'completed' END, completed_at = clock_timestamp(), closure_seq = b.closure_seq + 1,
				settled_expired_count = CASE b.status WHEN 'cancelled' THEN 0 ELSE unsent.count END,
				settled_cancelled_count = CASE b.status WHEN 'cancelled' THEN unsent.count ELSE 0 END,
				execution_token = NULL, execution_lease_until = NULL, next_due_at = NULL, updated_at = clock_timestamp()
			FROM unsent
			WHERE b.id = $1 AND NOT `+openBroadcastEmailsSQL+` AND (unsent.count = 0 OR b.deadline_reached_at IS NOT NULL OR b.status = 'cancelled')`, run.BroadcastID))
		if err != nil || !done {
			return false, err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO outbox (id, idempotency_key, kind, payload)
			SELECT gen_random_uuid(), 'broadcast:' || id || ':finished:' || closure_seq, 'broadcast_finished_webhook',
				jsonb_build_object('broadcast_id', id, 'status', status, 'at', completed_at, 'recipients', audience_total,
					'never_written_to', settled_expired_count + settled_cancelled_count, 'departure', departure_seq, 'closure', closure_seq)
					|| CASE WHEN $2::jsonb IS NULL THEN '{}'::jsonb ELSE jsonb_build_object('emails', $2::jsonb) END
			FROM broadcasts WHERE id = $1
			ON CONFLICT (idempotency_key) DO NOTHING`, run.BroadcastID, sql.NullString{String: string(outcomes), Valid: outcomes != nil})
		if err != nil {
			return false, fmt.Errorf("failed to announce the end of the broadcast: %w", err)
		}
		return true, nil
	})
}

// relaunchableSQL is true of the email m of a broadcast that can be sent again. One whose message was emptied
// names nobody any more, nor will one that expired because its message was about to be.
const relaunchableSQL = `m.status IN ('failed', 'expired') AND m.cause IS DISTINCT FROM 'expired_while_paused' AND m.contact_email <> '` + erasedAddress + `'`

// RelaunchBroadcastEmails sends again the emails that failed or expired among the next recipients. It goes
// through the copy once, in its order: an email that fails again behind it is not sent a third time.
func (r *SendingRepository) RelaunchBroadcastEmails(ctx context.Context, workspaceID string, run domain.BroadcastRun, slice domain.BroadcastSlice, allowed func(domain.BroadcastState) bool) (bool, error) {
	done := false
	err := r.inTx(ctx, workspaceID, false, func(tx *sql.Tx) error {
		before, err := readBroadcastState(ctx, tx, run)
		if err != nil {
			return err
		}
		last := before.RelaunchedTo + slice.Ranks
		failed, err := queryRecipients(ctx, tx, `SELECT r.recipient_rank, r.contact_id, m.id FROM broadcast_recipients r JOIN message_history m ON m.id = r.request_id
			WHERE r.broadcast_id = $1 AND r.departure_seq = $2 AND r.recipient_rank > $3 AND r.recipient_rank <= $4 AND `+relaunchableSQL+`
			ORDER BY r.recipient_rank LIMIT $5`, run.BroadcastID, before.DepartureSeq, before.RelaunchedTo, last, slice.Limit)
		if err != nil {
			return err
		}
		if len(failed) == slice.Limit {
			last = failed[len(failed)-1].rank
		}
		contacts := make([]string, len(failed))
		for i, one := range failed {
			contacts[i] = one.contactID
		}
		addresses, err := lockContacts(ctx, tx, contacts)
		if err != nil {
			return err
		}
		var again []recipient
		for _, one := range failed {
			if _, found := addresses[one.contactID]; found { // the email of a deleted contact stays as it is
				again = append(again, one)
			}
		}
		stillThere := func(broadcast domain.BroadcastState) bool {
			return broadcast.Relaunching && broadcast.RelaunchedTo == before.RelaunchedTo && broadcast.DepartureSeq == before.DepartureSeq && allowed(broadcast)
		}
		done, err = r.stepLocked(ctx, tx, run, stillThere, func(tx *sql.Tx, broadcast domain.BroadcastState) (bool, error) {
			if err := relaunchEmails(ctx, tx, run.BroadcastID, again, broadcast, slice); err != nil {
				return false, err
			}
			_, err := tx.ExecContext(ctx, `UPDATE broadcasts b SET relaunch_active = more.left, relaunch_cursor = CASE WHEN more.left THEN $3::text END, updated_at = clock_timestamp()
				FROM (SELECT EXISTS (SELECT 1 FROM broadcast_recipients WHERE broadcast_id = $1 AND departure_seq = $2 AND recipient_rank > $3::text::integer) AS left) more
				WHERE b.id = $1`, run.BroadcastID, broadcast.DepartureSeq, strconv.Itoa(last))
			if err != nil {
				return false, fmt.Errorf("failed to write where the relaunch is: %w", err)
			}
			return true, nil
		})
		return err
	})
	return done && err == nil, err
}

// relaunchEmails gives new requests to emails that failed or expired. One that a provider may have taken
// goes through the same integration. The address is the one the email was for: a contact who changed it is
// refused by the last check, which says why.
func relaunchEmails(ctx context.Context, tx *sql.Tx, broadcastID string, again []recipient, broadcast domain.BroadcastState, slice domain.BroadcastSlice) error {
	if len(again) == 0 {
		return nil
	}
	ids, ranks := make([]string, len(again)), make([]int64, len(again))
	for i, one := range again {
		ids[i], ranks[i] = one.messageID, int64(one.rank)
	}
	if _, err := tx.ExecContext(ctx, `SELECT 1 FROM message_history WHERE id = ANY($1) ORDER BY id FOR UPDATE`, pq.Array(ids)); err != nil {
		return fmt.Errorf("failed to lock the emails to send again: %w", err)
	}
	sendingBeforeRelaunchInsert(ctx, broadcastID)
	_, err := tx.ExecContext(ctx, `WITH again AS (
			UPDATE message_history m SET status = 'pending', failed_at = NULL, cause = NULL, status_info = NULL, updated_at = clock_timestamp(),
				integration_id = CASE WHEN m.ambiguous_seen THEN m.integration_id END
			WHERE m.id = ANY($3) AND `+relaunchableSQL+` AND NOT EXISTS (SELECT 1 FROM send_requests s WHERE s.id = m.id)
			RETURNING m.id, m.contact_id, m.contact_email, m.integration_id
		)
		INSERT INTO send_requests (id, source_kind, source_id, role, commercial, priority, contact_id, contact_email, list_id, ab_variation_index, template_id,
			status, eligible_at, expires_at, created_at, max_attempts, pinned_integration_id)
		SELECT a.id, 'broadcast', $1, 'marketing', $4, $5, a.contact_id, a.contact_email, $6, r.ab_variation_index, ($7::text[])[r.ab_variation_index],
			'queued', now.at, now.at + $8::interval, now.at, $9, a.integration_id
		FROM again a JOIN broadcast_recipients r ON r.broadcast_id = $1 AND r.departure_seq = $2 AND r.recipient_rank = ANY($10::integer[]) AND r.request_id = a.id
		CROSS JOIN (SELECT clock_timestamp() AS at) now`,
		broadcastID, broadcast.DepartureSeq, pq.Array(ids), broadcast.Commercial, slice.Priority, orNull(broadcast.Audience.List), pq.Array(templatesOf(broadcast)),
		interval(slice.Validity), slice.MaxAttempts, pq.Array(ranks))
	if err != nil {
		return fmt.Errorf("failed to send the emails again: %w", err)
	}
	return nil
}

// NextBroadcast returns in how long a broadcast is due, or 0 when none is.
func (r *SendingRepository) NextBroadcast(ctx context.Context, workspaceID string) (time.Duration, error) {
	db, err := r.connection(ctx, workspaceID)
	if err != nil {
		return 0, err
	}
	var within sql.NullFloat64
	err = db.QueryRowContext(ctx, `SELECT EXTRACT(EPOCH FROM min(GREATEST(next_due_at, execution_lease_until)) - statement_timestamp())::float8
		FROM broadcasts WHERE next_due_at IS NOT NULL AND deleted_at IS NULL`).Scan(&within)
	if err != nil {
		return 0, fmt.Errorf("failed to read when a broadcast is due: %w", err)
	}
	if !within.Valid {
		return 0, nil
	}
	return max(seconds(within.Float64), time.Millisecond), nil
}

// writePause pauses a broadcast that is locked: its emails wait without expiring, and it belongs to no run.
func writePause(ctx context.Context, tx *sql.Tx, broadcastID string, cause domain.BroadcastPauseCause) error {
	if err := pauseBroadcastEmails(ctx, tx, broadcastID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE broadcasts SET status = 'paused', paused_at = clock_timestamp(), pause_cause = $2, pause_reason = NULL,
			execution_token = NULL, execution_lease_until = NULL, next_due_at = NULL, updated_at = clock_timestamp()
		WHERE id = $1`, broadcastID, cause)
	if err != nil {
		return fmt.Errorf("failed to pause the broadcast: %w", err)
	}
	return nil
}

// PauseBroadcastRun pauses the broadcast of a run, unless its last emails left meanwhile: it only has to end.
// One that has not started is only paused when it is late.
func (r *SendingRepository) PauseBroadcastRun(ctx context.Context, workspaceID string, run domain.BroadcastRun, cause domain.BroadcastPauseCause) error {
	return r.inTx(ctx, workspaceID, false, func(tx *sql.Tx) error {
		broadcast, err := lockRun(ctx, tx, run)
		if err != nil {
			return err
		}
		if broadcast.Late {
			return writePause(ctx, tx, run.BroadcastID, cause)
		}
		if broadcast.Status != domain.BroadcastStatusSending {
			return domain.ErrBroadcastRunLost
		}
		var left bool
		err = tx.QueryRowContext(ctx, `SELECT b.relaunch_active OR `+openBroadcastEmailsSQL+`
				OR EXISTS (SELECT 1 FROM broadcast_recipients r WHERE r.broadcast_id = b.id AND r.departure_seq = b.departure_seq AND r.status = 'pending')
			FROM broadcasts b WHERE b.id = $1`, run.BroadcastID).Scan(&left)
		if err != nil {
			return fmt.Errorf("failed to read what is left of the broadcast: %w", err)
		}
		if !left {
			return domain.ErrBroadcastRunLost
		}
		return writePause(ctx, tx, run.BroadcastID, cause)
	})
}

// EndBroadcastRun ends a run that went well: the failures before it no longer count. The broadcast is looked at
// again after next, or only once its user acts when next is 0.
func (r *SendingRepository) EndBroadcastRun(ctx context.Context, workspaceID string, run domain.BroadcastRun, next time.Duration) error {
	return r.endRun(ctx, workspaceID, run, next, `0`)
}

// ReleaseBroadcast ends a run that was cut short, and that does not count.
func (r *SendingRepository) ReleaseBroadcast(ctx context.Context, workspaceID string, run domain.BroadcastRun, next time.Duration) error {
	return r.endRun(ctx, workspaceID, run, next, `GREATEST(execution_attempts - 1, 0)`)
}

// RetryBroadcast ends a run that failed. The broadcast is looked at again after delay.
func (r *SendingRepository) RetryBroadcast(ctx context.Context, workspaceID string, run domain.BroadcastRun, delay time.Duration) error {
	return r.endRun(ctx, workspaceID, run, delay, `GREATEST(execution_attempts, 1)`)
}

func (r *SendingRepository) endRun(ctx context.Context, workspaceID string, run domain.BroadcastRun, next time.Duration, attempts string) error {
	return r.inTx(ctx, workspaceID, false, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE broadcasts SET execution_token = NULL, execution_lease_until = NULL, execution_attempts = `+attempts+`,
				next_due_at = CASE WHEN $3::interval > INTERVAL '0' THEN clock_timestamp() + $3::interval END
			WHERE id = $1 AND execution_token = $2`, run.BroadcastID, run.Token, interval(next))
		if err != nil {
			return fmt.Errorf("failed to end the run of the broadcast: %w", err)
		}
		return nil
	})
}
