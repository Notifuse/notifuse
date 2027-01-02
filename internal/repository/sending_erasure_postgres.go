package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/lib/pq"

	"github.com/Notifuse/notifuse/internal/domain"
)

// emptiedAtOnce is how many emails one transaction empties.
const emptiedAtOnce = 500

// waitingForSQL selects the requests q of a scope: those of the contact, and those to its address that name
// no contact, while nobody else holds it.
func waitingForSQL(scope domain.ErasureScope, args *statementArgs) string {
	email := args.add(scope.Email)
	if scope.ContactID == "" {
		return `SELECT q.id FROM send_requests q WHERE q.contact_id IS NULL AND q.contact_email = ` + email + `
			AND NOT EXISTS (SELECT 1 FROM contacts holder WHERE holder.email = ` + email + `)`
	}
	id := args.add(scope.ContactID)
	return `SELECT q.id FROM send_requests q WHERE q.contact_id = ` + id + `::uuid
		UNION ALL
		SELECT q.id FROM send_requests q WHERE q.contact_id IS NULL AND q.contact_email = ` + email + `
			AND NOT EXISTS (SELECT 1 FROM contacts holder WHERE holder.email = ` + email + ` AND holder.id <> ` + id + `::uuid)`
}

// readScope reads the ids that a statement selects.
func (r *SendingRepository) readScope(ctx context.Context, workspaceID, query string, args *statementArgs) ([]string, error) {
	var ids []string
	err := r.inTx(ctx, workspaceID, false, func(tx *sql.Tx) error {
		found, err := readIDs(ctx, tx, query, args.values...)
		if err != nil {
			return fmt.Errorf("failed to find the emails to erase: %w", err)
		}
		ids = slices.Collect(maps.Keys(found))
		return nil
	})
	slices.Sort(ids)
	return ids, err
}

// EndContactEmails ends the emails that wait for a contact about to be deleted, and empties the messages at
// its address that name no contact.
func (r *SendingRepository) EndContactEmails(ctx context.Context, workspaceID string, scope domain.ErasureScope) error {
	if err := r.endEmails(ctx, workspaceID, scope); err != nil {
		return err
	}
	return r.emptyEmails(ctx, workspaceID, func(args *statementArgs) string {
		email, id := args.add(scope.Email), args.add(scope.ContactID)
		return `mh.contact_id IS NULL AND mh.contact_email = ` + email + ` AND EXISTS (SELECT 1 FROM contacts holder WHERE holder.id = ` + id + `::uuid AND holder.email = ` + email + `)`
	})
}

// EraseContactEmails erases what the engine keeps of a contact who is gone, and reports whether nothing is left.
func (r *SendingRepository) EraseContactEmails(ctx context.Context, workspaceID string, scope domain.ErasureScope) (bool, error) {
	if scope.ContactID != "" {
		// A recipient whose email was not created yet stays: creating the next ones removes it, and counts it.
		if err := r.eraseRows(ctx, workspaceID, `WITH gone AS (
				SELECT broadcast_id, departure_seq, recipient_rank FROM broadcast_recipients WHERE contact_id = $1::uuid AND status = 'materialized'
				ORDER BY broadcast_id, departure_seq, recipient_rank FOR UPDATE
			)
			DELETE FROM broadcast_recipients r USING gone
			WHERE r.broadcast_id = gone.broadcast_id AND r.departure_seq = gone.departure_seq AND r.recipient_rank = gone.recipient_rank`, scope.ContactID); err != nil {
			return false, err
		}
	}
	if err := r.endEmails(ctx, workspaceID, scope); err != nil {
		return false, err
	}
	if err := r.emptyEmails(ctx, workspaceID, func(args *statementArgs) string {
		return erasureScopeCondition(scope, "mh", "contact_email", args)
	}); err != nil {
		return false, err
	}
	if scope.ContactID != "" {
		// An effect that names no contact names no address either: it reads the one of the email, emptied above.
		if err := r.eraseRows(ctx, workspaceID, `WITH gone AS (SELECT id FROM outbox WHERE contact_id = $1::uuid ORDER BY id FOR UPDATE)
			DELETE FROM outbox o USING gone WHERE o.id = gone.id`, scope.ContactID); err != nil {
			return false, err
		}
	}
	return r.contactErased(ctx, workspaceID, scope)
}

func (r *SendingRepository) eraseRows(ctx context.Context, workspaceID, statement, contactID string) error {
	return r.inTx(ctx, workspaceID, false, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, statement, contactID); err != nil {
			return fmt.Errorf("failed to erase what is left of a contact: %w", err)
		}
		return nil
	})
}

// endEmails ends the requests of a scope that no attempt holds. The last check of an attempt finds that the
// contact is gone.
func (r *SendingRepository) endEmails(ctx context.Context, workspaceID string, scope domain.ErasureScope) error {
	args := &statementArgs{}
	ids, err := r.readScope(ctx, workspaceID, waitingForSQL(scope, args), args)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := r.SweepRequest(ctx, workspaceID, id, func(state domain.SendSweepState) domain.SendSweepVerdict {
			return endForErasure(state, scope.ContactAlive)
		}); err != nil {
			return err
		}
	}
	return nil
}

// endForErasure ends an email that nobody holds, for a contact who is deleted. Its message is emptied once the
// contact is gone.
func endForErasure(state domain.SendSweepState, alive bool) domain.SendSweepVerdict {
	if state.Status == domain.SendRequestStatusClaimed && state.LeaseUntil.After(state.Now) {
		return domain.SendSweepVerdict{}
	}
	if state.MessageStatus != domain.MessageStatusPending {
		return domain.SendSweepVerdict{Delete: true}
	}
	return domain.SendSweepVerdict{Conclusion: &domain.SendConclusion{
		Status: domain.MessageStatusSkipped, Cause: domain.NotSentCauseContactDeleted, EraseContent: !alive,
	}}
}

// emptyEmails empties the messages mh that a condition selects, with what their emails are built from. One
// that an attempt holds keeps its contact, which links it to the erasure until the attempt ends. When it has
// none, it keeps everything until then: its attempt can still write what it sends.
func (r *SendingRepository) emptyEmails(ctx context.Context, workspaceID string, condition func(*statementArgs) string) error {
	args := &statementArgs{}
	ids, err := r.readScope(ctx, workspaceID, `SELECT mh.id FROM message_history mh WHERE `+condition(args), args)
	if err != nil {
		return err
	}
	for some := range slices.Chunk(ids, emptiedAtOnce) {
		err := r.inTx(ctx, workspaceID, false, func(tx *sql.Tx) error {
			args := &statementArgs{}
			chosen := args.add(pq.Array(some))
			query := `SELECT mh.id FROM message_history mh WHERE mh.id = ANY(` + chosen + `) AND ` + condition(args) + ` ORDER BY mh.id FOR UPDATE OF mh`
			locked, err := readIDs(ctx, tx, query, args.values...)
			if err != nil {
				return fmt.Errorf("failed to lock the emails to erase: %w", err)
			}
			return emptyUnlessHeld(ctx, tx, slices.Collect(maps.Keys(locked)))
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// emptyUnlessHeld empties messages that are locked, as emptyEmails tells.
func emptyUnlessHeld(ctx context.Context, tx *sql.Tx, doomed []string) error {
	held, err := heldEmails(ctx, tx, doomed)
	if err != nil {
		return err
	}
	over, linked := []string{}, []string{}
	for _, id := range doomed {
		if named, waits := held[id]; !waits {
			over = append(over, id)
		} else if named {
			linked = append(linked, id)
		}
	}
	return emptyLocked(ctx, tx, over, linked)
}

// emptyUnnamedMessages empties the messages that name no contact at the addresses of contacts about to be
// deleted, who are locked: someone else can take an address right after.
func emptyUnnamedMessages(ctx context.Context, tx *sql.Tx, addresses []string) error {
	locked, err := readIDs(ctx, tx, `SELECT mh.id FROM message_history mh WHERE mh.contact_id IS NULL AND mh.contact_email = ANY($1::text[]) ORDER BY mh.id FOR UPDATE OF mh`, pq.Array(addresses))
	if err != nil {
		return fmt.Errorf("failed to lock the messages of expired contacts: %w", err)
	}
	if len(locked) == 0 {
		return nil
	}
	return emptyUnlessHeld(ctx, tx, slices.Collect(maps.Keys(locked)))
}

// heldEmails returns, among messages that are locked, those that still have a request, and whether each names a
// contact. It is read once they are locked: a request is written with the lock of its message.
func heldEmails(ctx context.Context, tx *sql.Tx, ids []string) (map[string]bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, contact_id IS NOT NULL FROM send_requests WHERE id = ANY($1)`, pq.Array(ids))
	if err != nil {
		return nil, fmt.Errorf("failed to read which emails can still leave: %w", err)
	}
	defer func() { _ = rows.Close() }()
	held := map[string]bool{}
	for rows.Next() {
		var id string
		var named bool
		if err := rows.Scan(&id, &named); err != nil {
			return nil, fmt.Errorf("failed to read which emails can still leave: %w", err)
		}
		held[id] = named
	}
	return held, rows.Err()
}

// emptyLocked empties messages that are locked: those that are over, with the inputs of their emails, and those
// that an attempt holds, which keep their contact.
func emptyLocked(ctx context.Context, tx *sql.Tx, over, held []string) error {
	if len(over)+len(held) == 0 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, emptyMessagesSQL(`SELECT unnest($2::text[] || $3::text[]) AS id`, "$1", "CASE WHEN mh.id = ANY($3) THEN mh.contact_id END"),
		erasedAddress, pq.Array(over), pq.Array(held)); err != nil {
		return fmt.Errorf("failed to empty the history: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM send_request_inputs WHERE request_id = ANY($1)`, pq.Array(over)); err != nil {
		return fmt.Errorf("failed to delete the inputs: %w", err)
	}
	return nil
}

// contactErased reports whether no message names the contact any more, and no request its address.
func (r *SendingRepository) contactErased(ctx context.Context, workspaceID string, scope domain.ErasureScope) (bool, error) {
	args := &statementArgs{}
	query := `SELECT NOT EXISTS (` + waitingForSQL(scope, args) + `)`
	if scope.ContactID != "" {
		query += ` AND NOT EXISTS (SELECT 1 FROM message_history WHERE contact_id = ` + args.add(scope.ContactID) + `::uuid)`
	}
	var erased bool
	err := r.inTx(ctx, workspaceID, false, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, query, args.values...).Scan(&erased); err != nil {
			return fmt.Errorf("failed to read what is left of a contact: %w", err)
		}
		return nil
	})
	return erased && err == nil, err
}

// pausedEmailsEnded bounds how many emails of stopped broadcasts one run ends. The messages of the others wait.
const pausedEmailsEnded = 100_000

// endOldPausedEmails ends the emails of stopped broadcasts whose messages are older than before and about to be
// emptied: they would leave later with nothing left to tell to whom.
func (r *SendingRepository) endOldPausedEmails(ctx context.Context, workspaceID string, before time.Time) error {
	args := &statementArgs{}
	ids, err := r.readScope(ctx, workspaceID, `SELECT q.id FROM broadcasts b JOIN send_requests q ON q.source_kind = 'broadcast' AND q.source_id = b.id
			JOIN message_history m ON m.id = q.id
		WHERE b.status IN ('paused', 'failed') AND m.created_at < `+args.add(before)+` LIMIT `+args.add(pausedEmailsEnded), args)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := r.SweepRequest(ctx, workspaceID, id, endWhilePaused); err != nil {
			return err
		}
	}
	return nil
}

// endWhilePaused ends an email of a broadcast that is still stopped, unless an attempt holds it.
func endWhilePaused(state domain.SendSweepState) domain.SendSweepVerdict {
	held := state.Status == domain.SendRequestStatusClaimed && state.LeaseUntil.After(state.Now)
	if held || !state.Stopped || state.MessageStatus != domain.MessageStatusPending {
		return domain.SendSweepVerdict{}
	}
	return domain.SendSweepVerdict{Conclusion: &domain.SendConclusion{Status: domain.MessageStatusExpired, Cause: domain.NotSentCauseExpiredWhilePaused}}
}

// emptyOldMessages empties the messages older than before that come after a position, and leaves those whose
// email can still leave. What the database keeps for the next run stays before the first one left.
func (r *SendingRepository) emptyOldMessages(ctx context.Context, workspaceID string, before time.Time, from domain.OldMessagesPosition, limit int) (emptied int64, next domain.OldMessagesPosition, more bool, err error) {
	if from.At.IsZero() {
		if err := r.endOldPausedEmails(ctx, workspaceID, before); err != nil {
			return 0, from, false, err
		}
	}
	err = r.inTx(ctx, workspaceID, false, func(tx *sql.Tx) error {
		next = from
		if from.At.IsZero() {
			var at sql.NullTime
			var id sql.NullString
			err := tx.QueryRowContext(ctx, `SELECT message_history_cursor_at, message_history_cursor_id FROM data_retention_state WHERE id = 1`).Scan(&at, &id)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("failed to read where the last run stopped: %w", err)
			}
			next.At, next.ID = at.Time, id.String
		}
		old, err := readOldMessages(ctx, tx, before, next, limit)
		if err != nil || len(old) == 0 {
			return err
		}
		more = len(old) == limit
		ids := make([]string, len(old))
		for i, message := range old {
			ids[i] = message.ID
		}
		if _, err := tx.ExecContext(ctx, `SELECT 1 FROM message_history WHERE id = ANY($1) ORDER BY id FOR UPDATE`, pq.Array(ids)); err != nil {
			return fmt.Errorf("failed to lock the messages to empty: %w", err)
		}
		held, err := heldEmails(ctx, tx, ids)
		if err != nil {
			return err
		}
		over := slices.DeleteFunc(ids, func(id string) bool { _, waits := held[id]; return waits })
		if err := emptyLocked(ctx, tx, over, nil); err != nil {
			return err
		}
		emptied = int64(len(over))

		kept := next
		for _, message := range old {
			_, waits := held[message.ID]
			next = domain.OldMessagesPosition{At: message.At, ID: message.ID, Passed: next.Passed || waits}
			if !next.Passed {
				kept = next
			}
		}
		if from.Passed || kept.At.IsZero() {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO data_retention_state (id, message_history_cursor_at, message_history_cursor_id) VALUES (1, $1, $2)
			ON CONFLICT (id) DO UPDATE SET message_history_cursor_at = EXCLUDED.message_history_cursor_at, message_history_cursor_id = EXCLUDED.message_history_cursor_id`,
			kept.At, kept.ID); err != nil {
			return fmt.Errorf("failed to write where the run is: %w", err)
		}
		return nil
	})
	if err != nil {
		return 0, from, false, err
	}
	return emptied, next, more, nil
}

func readOldMessages(ctx context.Context, tx *sql.Tx, before time.Time, from domain.OldMessagesPosition, limit int) ([]domain.OldMessagesPosition, error) {
	rows, err := tx.QueryContext(ctx, `SELECT created_at, id FROM message_history
		WHERE created_at < $1 AND (created_at, id) > ($2::timestamptz, $3::varchar) AND contact_email <> $4
		ORDER BY created_at, id LIMIT $5`, before, from.At, from.ID, erasedAddress, limit)
	if err != nil {
		return nil, fmt.Errorf("failed to find the messages to empty: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var old []domain.OldMessagesPosition
	for rows.Next() {
		var message domain.OldMessagesPosition
		if err := rows.Scan(&message.At, &message.ID); err != nil {
			return nil, fmt.Errorf("failed to find the messages to empty: %w", err)
		}
		old = append(old, message)
	}
	return old, rows.Err()
}
