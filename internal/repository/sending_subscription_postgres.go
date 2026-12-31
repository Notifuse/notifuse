package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/lib/pq"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service/sending/decision"
)

var _ domain.SendSubscriptions = (*SendingRepository)(nil)

// errKeptAsItIs gives up on undoing an unsubscribe that is no longer the one to undo.
var errKeptAsItIs = errors.New("the subscription stays as it is")

// unsubscribeTarget is a list one contact leaves.
type unsubscribeTarget struct {
	contactID string
	// address is the one the contact has.
	address string
	listID  string
	// holder tells that the contact has the address of the link.
	holder bool
	// sent tells that the email of the link was sent for this list: someone who is not on it can
	// then be put there, unsubscribed.
	sent bool

	onList  bool
	status  domain.ContactListStatus
	removed bool
	// resubscribedAt is when the contact last chose to subscribe again.
	resubscribedAt *time.Time
}

// keptRefusal is a refusal kept beside the lists, for an address. No trigger runs when it is
// written, so it cannot fail as a list can, and it stops the emails of the list all the same.
type keptRefusal struct {
	address, listID string
	// removed tells that it must not make a member of a contact who takes the address.
	removed bool
}

// unsubscribeTargets returns the lists each contact leaves, and the refusals of an address that
// nobody holds. The contact the email was sent to leaves the list of the email even when it has
// changed its address since, unless it was deleted.
func unsubscribeTargets(request domain.SendUnsubscribe, contacts returnContacts, email returnedEmail) (targets []unsubscribeTarget, refusals []keptRefusal) {
	followed := email.sentTo(request.Address)
	seen := map[string]bool{}
	for _, listID := range request.ListIDs {
		if seen[listID] {
			continue
		}
		seen[listID] = true
		sent := followed && email.sentFor == listID
		if contacts.holder != "" {
			targets = append(targets, unsubscribeTarget{contactID: contacts.holder, address: contacts.addresses[contacts.holder], listID: listID, holder: true, sent: sent})
		} else {
			refusals = append(refusals, keptRefusal{address: request.Address, listID: listID, removed: !sent})
		}
		if followed && email.contactID != "" && email.contactID != contacts.holder && email.listID == listID && !contacts.erased(email) {
			targets = append(targets, unsubscribeTarget{contactID: email.contactID, address: contacts.addresses[email.contactID], listID: listID, sent: true})
		}
	}
	return targets, refusals
}

// readTargets reads the subscriptions of the targets, and locks them all, always in the same order,
// before one of them is written.
func readTargets(ctx context.Context, tx *sql.Tx, targets []unsubscribeTarget, lock bool) error {
	if len(targets) == 0 {
		return nil
	}
	contacts, lists := make([]string, len(targets)), make([]string, len(targets))
	places := map[[2]string]int{}
	for i, target := range targets {
		contacts[i], lists[i] = target.contactID, target.listID
		places[[2]string{target.contactID, target.listID}] = i
	}
	query := `SELECT contact_id, list_id, status, deleted_at IS NOT NULL, resubscribed_at FROM contact_lists
		WHERE (contact_id, list_id) IN (SELECT * FROM unnest($1::uuid[], $2::text[])) ORDER BY contact_id, list_id`
	if lock {
		query += ` FOR UPDATE`
	}
	rows, err := tx.QueryContext(ctx, query, pq.Array(contacts), pq.Array(lists))
	if err != nil {
		return fmt.Errorf("failed to read the subscriptions: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var contactID, listID string
		var target unsubscribeTarget
		if err := rows.Scan(&contactID, &listID, &target.status, &target.removed, &target.resubscribedAt); err != nil {
			return fmt.Errorf("failed to read a subscription: %w", err)
		}
		if i, asked := places[[2]string{contactID, listID}]; asked {
			targets[i].onList, targets[i].status, targets[i].removed, targets[i].resubscribedAt = true, target.status, target.removed, target.resubscribedAt
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("failed to read the subscriptions: %w", err)
	}
	return nil
}

// Unsubscribe makes an address leave lists. All of it is written, or nothing. When a list cannot be
// written, because the function of an automation fails or because its rows stay locked, the refusal
// is kept beside it: nobody follows the same link twice.
func (r *SendingRepository) Unsubscribe(ctx context.Context, workspaceID string, request domain.SendUnsubscribe) (domain.SendUnsubscribed, error) {
	var done domain.SendUnsubscribed
	at := request.At
	run := r.inPersonTx
	if request.EventID != "" {
		run = r.inReturnTx
	}
	err := run(ctx, workspaceID, func(tx *sql.Tx) error {
		done = domain.SendUnsubscribed{}
		var contacts returnContacts
		var known bool
		var err error
		if request.EventID != "" {
			contacts, known, err = registerReturn(ctx, tx, request.EventID, request.TokenID, request.MessageID, request.Address)
		} else {
			contacts, err = findReturnContacts(ctx, tx, request.MessageID, request.Address)
		}
		if err != nil || known {
			return err
		}
		at, _ = decision.EventTime(at, contacts.now)
		sendingBeforeReturnLocks(ctx, request.MessageID)
		if err := contacts.lock(ctx, tx, request.Address); err != nil {
			return err
		}
		email, err := lockReturnedEmail(ctx, tx, request.MessageID, contacts.recipient)
		if err != nil {
			return err
		}
		targets, refusals := unsubscribeTargets(request, contacts, email)
		followed := email.sentTo(request.Address) && !contacts.erased(email)
		if followed {
			if err := proveAcceptance(ctx, tx, email, domain.SendReturn{}, at); err != nil {
				return err
			}
		}
		if err := readTargets(ctx, tx, targets, true); err != nil {
			return err
		}
		recorded := false
		for _, target := range targets {
			if !decision.Unsubscribes(at, target.resubscribedAt) {
				continue
			}
			recorded = true
			if !target.onList && !target.sent {
				refusals = append(refusals, keptRefusal{address: request.Address, listID: target.listID, removed: true})
				continue
			}
			ended, failure, err := endSubscription(ctx, tx, target, at)
			if err != nil {
				return err
			}
			if failure != nil {
				done.KeptAside = failure
				refusals = append(refusals, keptRefusal{address: target.address, listID: target.listID, removed: target.removed})
				continue
			}
			addEnded(&done, target, ended)
		}
		if err := keepRefusals(ctx, tx, refusals, at); err != nil {
			return err
		}
		if followed && (recorded || len(refusals) > 0) {
			if err := writeUnsubscribe(ctx, tx, email, at); err != nil {
				return err
			}
		}
		sendingBeforeReturnCommit(ctx, request.MessageID)
		return nil
	})
	if err == nil || request.EventID != "" || !errors.Is(err, domain.ErrSendReturnRetry) || errors.Is(err, domain.ErrSendingDraining) || ctx.Err() != nil {
		return done, err
	}
	if keepErr := r.keepUnsubscribe(ctx, workspaceID, request, at); keepErr != nil {
		return domain.SendUnsubscribed{}, keepErr
	}
	return domain.SendUnsubscribed{KeptAside: err}, nil
}

// addEnded tells that a subscription ended, or nothing when none did.
func addEnded(done *domain.SendUnsubscribed, target unsubscribeTarget, ended *domain.ListUnsubscription) {
	if ended == nil {
		return
	}
	last := len(done.Lists) - 1
	if last < 0 || done.Lists[last].ListID != target.listID {
		done.Lists = append(done.Lists, domain.SendUnsubscribedList{ListID: target.listID})
		last++
	}
	done.Lists[last].Ended = append(done.Lists[last].Ended, *ended)
	done.Lists[last].HolderEnded = done.Lists[last].HolderEnded || target.holder
}

// endSubscription writes that a contact left a list, and returns what an undo needs when it was
// subscribed. Its triggers run what the workspace asked for: when they fail for good, only this
// write is undone, and failure tells why.
func endSubscription(ctx context.Context, tx *sql.Tx, target unsubscribeTarget, at time.Time) (ended *domain.ListUnsubscription, failure, err error) {
	if _, err := tx.ExecContext(ctx, `SAVEPOINT subscription`); err != nil {
		return nil, nil, fmt.Errorf("failed to prepare the write of a list: %w", err)
	}
	var leftAt time.Time
	// The row can appear meanwhile, written by an import that waits for nothing.
	err = tx.QueryRowContext(ctx, `INSERT INTO contact_lists AS cl (contact_id, list_id, status, created_at, updated_at)
		VALUES ($1, $2, 'unsubscribed', clock_timestamp(), clock_timestamp())
		ON CONFLICT (contact_id, list_id) DO UPDATE SET status = 'unsubscribed', updated_at = clock_timestamp()
		WHERE cl.resubscribed_at IS NULL OR cl.resubscribed_at <= $3
		RETURNING updated_at`, target.contactID, target.listID, at).Scan(&leftAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, nil
	}
	if err != nil {
		code, clean := withoutRows(err)
		if decision.PassingFailure(code) {
			return nil, nil, fmt.Errorf("failed to write a list: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `ROLLBACK TO SAVEPOINT subscription`); err != nil {
			return nil, nil, fmt.Errorf("failed to undo the write of a list: %w", err)
		}
		return nil, fmt.Errorf("failed to write list %s: %w", target.listID, clean), nil
	}
	if !target.onList || target.removed || target.status != domain.ContactListStatusActive && target.status != domain.ContactListStatusPending {
		return nil, nil, nil
	}
	return &domain.ListUnsubscription{ContactID: target.contactID, PreviousStatus: target.status, At: leftAt.UTC()}, nil, nil
}

// keepRefusals keeps refusals beside the lists, always in the same order.
func keepRefusals(ctx context.Context, tx *sql.Tx, refusals []keptRefusal, at time.Time) error {
	if len(refusals) == 0 {
		return nil
	}
	addresses, lists, removed := make([]string, len(refusals)), make([]string, len(refusals)), make([]bool, len(refusals))
	for i, refusal := range refusals {
		addresses[i], lists[i], removed[i] = refusal.address, refusal.listID, refusal.removed
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO contact_opt_out_hashes AS o (email_hash, list_id, status, removed, opted_out_at, recorded_at, source)
		SELECT contact_opt_out_hash(k.address), k.list_id, 'unsubscribed', bool_and(k.removed), $4, clock_timestamp(), $5
		FROM unnest($1::text[], $2::text[], $3::boolean[]) AS k(address, list_id, removed)
		GROUP BY 1, 2 ORDER BY 1, 2
		ON CONFLICT (email_hash, list_id) DO UPDATE
		SET status = EXCLUDED.status, opted_out_at = EXCLUDED.opted_out_at, recorded_at = EXCLUDED.recorded_at, source = EXCLUDED.source
		WHERE EXCLUDED.opted_out_at >= o.opted_out_at OR o.status <> 'unsubscribed'`,
		pq.Array(addresses), pq.Array(lists), pq.Array(removed), at, string(domain.OptOutHashSourceUnsubscribe))
	if err != nil {
		return fmt.Errorf("failed to keep a refusal: %w", err)
	}
	return nil
}

// writeUnsubscribe writes in the history of an email that it made someone unsubscribe, and tells
// it, the first time.
func writeUnsubscribe(ctx context.Context, tx *sql.Tx, email returnedEmail, at time.Time) error {
	if email.unsubscribed {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE message_history SET unsubscribed_at = $2, updated_at = clock_timestamp() WHERE id = $1`, email.messageID, at); err != nil {
		return fmt.Errorf("failed to write the unsubscribe of the email: %w", err)
	}
	return tellNews(ctx, tx, sendNews{messageID: email.messageID, contactID: email.contactID, event: "unsubscribed", timeline: email.contactID != "", webhooks: true})
}

// keepUnsubscribe keeps the refusals of an unsubscribe beside the lists, when the rows of the
// contact stayed locked. It waits for none of them. A contact who changes its address at the same
// time can lose it: that is accepted.
func (r *SendingRepository) keepUnsubscribe(ctx context.Context, workspaceID string, request domain.SendUnsubscribe, at time.Time) error {
	return r.inPersonTx(ctx, workspaceID, func(tx *sql.Tx) error {
		contacts, err := findReturnContacts(ctx, tx, request.MessageID, request.Address)
		if err != nil {
			return err
		}
		at, _ = decision.EventTime(at, contacts.now)
		if err := contacts.read(ctx, tx, request.Address, false); err != nil {
			return err
		}
		email, err := readReturnedEmail(ctx, tx, request.MessageID, false)
		if err != nil {
			return err
		}
		targets, refusals := unsubscribeTargets(request, contacts, email)
		if err := readTargets(ctx, tx, targets, false); err != nil {
			return err
		}
		for _, target := range targets {
			if target.address != "" && decision.Unsubscribes(at, target.resubscribedAt) {
				refusals = append(refusals, keptRefusal{address: target.address, listID: target.listID, removed: target.removed || !target.onList && !target.sent})
			}
		}
		return keepRefusals(ctx, tx, refusals, at)
	})
}

// RecordUnsubscribe writes in the history of an email that it made someone unsubscribe. Whoever
// has a key of the API can ask for it: it does not prove that the email left.
func (r *SendingRepository) RecordUnsubscribe(ctx context.Context, workspaceID, messageID string) error {
	return r.inPersonTx(ctx, workspaceID, func(tx *sql.Tx) error {
		contacts, err := findReturnContacts(ctx, tx, messageID, "")
		if err != nil {
			return err
		}
		if err := contacts.lock(ctx, tx, ""); err != nil {
			return err
		}
		email, err := lockReturnedEmail(ctx, tx, messageID, contacts.recipient)
		if err != nil || !email.reachable() || contacts.erased(email) {
			return err
		}
		return writeUnsubscribe(ctx, tx, email, email.now)
	})
}

// lockSubscriber locks a contact whose subscriptions are written. It returns
// domain.ErrContactNotFound when there is none.
func lockSubscriber(ctx context.Context, tx *sql.Tx, ref string) (id, address string, err error) {
	err = tx.QueryRowContext(ctx, `SELECT c.id, c.email FROM contacts c WHERE `+contactIs(ref, "$1")+` FOR KEY SHARE`, ref).Scan(&id, &address)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", domain.ErrContactNotFound
	}
	if err != nil {
		return "", "", fmt.Errorf("failed to lock the contact: %w", err)
	}
	return id, address, nil
}

// Subscribe subscribes a contact to a list again, because someone chose to. An unsubscribe older
// than it no longer counts, whether it is on the list or kept beside it. A confirmed address
// receives marketing emails again when only soft bounces stopped them.
func (r *SendingRepository) Subscribe(ctx context.Context, workspaceID string, request domain.SendSubscribe) (domain.SendSubscribed, error) {
	var done domain.SendSubscribed
	err := r.inPersonTx(ctx, workspaceID, func(tx *sql.Tx) error {
		contactID, address, err := lockSubscriber(ctx, tx, request.Contact)
		if err != nil {
			return err
		}
		if request.Confirmed {
			if _, err := liftAddress(ctx, tx, address, domain.SuppressionCauseSoftBounce, domain.SuppressionLiftOriginDoubleOptin, ""); err != nil {
				return err
			}
		}
		if request.MembersOnly {
			// Whether they still are is read once the row is locked.
			on, err := tx.ExecContext(ctx, `UPDATE contact_lists SET status = 'active', resubscribed_at = clock_timestamp(),
					updated_at = CASE WHEN status = 'active' THEN updated_at ELSE clock_timestamp() END
				WHERE contact_id = $1 AND list_id = $2 AND deleted_at IS NULL AND status <> 'unsubscribed'`, contactID, request.ListID)
			if err != nil {
				return fmt.Errorf("failed to write a subscription: %w", err)
			}
			if rows, err := on.RowsAffected(); err != nil || rows == 0 {
				return errors.Join(err, domain.ErrNotOnList)
			}
		} else if _, err := tx.ExecContext(ctx, `INSERT INTO contact_lists AS cl (contact_id, list_id, status, created_at, updated_at, resubscribed_at)
			VALUES ($1, $2, 'active', clock_timestamp(), clock_timestamp(), clock_timestamp())
			ON CONFLICT (contact_id, list_id) DO UPDATE
			SET status = 'active', deleted_at = NULL, resubscribed_at = clock_timestamp(),
				updated_at = CASE WHEN cl.status = 'active' AND cl.deleted_at IS NULL THEN cl.updated_at ELSE clock_timestamp() END`,
			contactID, request.ListID); err != nil {
			return fmt.Errorf("failed to write a subscription: %w", err)
		}
		done.RefusalLifted, err = forgetRefusal(ctx, tx, address, request.ListID, nil)
		return err
	})
	if err != nil {
		return domain.SendSubscribed{}, err
	}
	return done, nil
}

// UndoUnsubscribe puts back the status an unsubscribe ended, unless the row was written since. A
// refusal that came after that unsubscribe stays.
func (r *SendingRepository) UndoUnsubscribe(ctx context.Context, workspaceID string, request domain.SendUndo) (bool, error) {
	if request.To != domain.ContactListStatusActive && request.To != domain.ContactListStatusPending {
		return false, fmt.Errorf("failed to undo an unsubscribe: %q is not a status it ends", request.To)
	}
	err := r.inPersonTx(ctx, workspaceID, func(tx *sql.Tx) error {
		contactID, address, err := lockSubscriber(ctx, tx, request.Contact)
		if errors.Is(err, domain.ErrContactNotFound) {
			return errKeptAsItIs
		}
		if err != nil {
			return err
		}
		var since *time.Time
		if !request.LeftAt.IsZero() {
			since = &request.LeftAt
		}
		var leftAt time.Time
		err = tx.QueryRowContext(ctx, `WITH undone AS (
				SELECT contact_id, list_id, updated_at FROM contact_lists
				WHERE contact_id = $1 AND list_id = $2 AND status = 'unsubscribed' AND deleted_at IS NULL AND ($4::timestamptz IS NULL OR updated_at = $4)
				FOR UPDATE
			)
			UPDATE contact_lists cl SET status = $3, updated_at = clock_timestamp(), resubscribed_at = clock_timestamp()
			FROM undone WHERE cl.contact_id = undone.contact_id AND cl.list_id = undone.list_id
			RETURNING undone.updated_at`, contactID, request.ListID, string(request.To), since).Scan(&leftAt)
		if errors.Is(err, sql.ErrNoRows) {
			return errKeptAsItIs
		}
		if err != nil {
			return fmt.Errorf("failed to undo an unsubscribe: %w", err)
		}
		_, err = forgetRefusal(ctx, tx, address, request.ListID, &leftAt)
		return err
	})
	if errors.Is(err, errKeptAsItIs) {
		return false, nil
	}
	return err == nil, err
}

// forgetRefusal deletes the refusal of a list kept beside a contact. until leaves alone one that
// came later. It reports whether there was one.
func forgetRefusal(ctx context.Context, tx *sql.Tx, address, listID string, until *time.Time) (bool, error) {
	deleted, err := tx.ExecContext(ctx, `DELETE FROM contact_opt_out_hashes
		WHERE email_hash = contact_opt_out_hash($1) AND list_id = $2 AND ($3::timestamptz IS NULL OR opted_out_at <= $3)`, address, listID, until)
	if err != nil {
		return false, fmt.Errorf("failed to forget a refusal: %w", err)
	}
	rows, err := deleted.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("failed to forget a refusal: %w", err)
	}
	return rows > 0, nil
}
