package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/lib/pq"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service/sending/decision"
)

const (
	// returnLockWait is how long a return waits for one row. Its provider sends it again.
	returnLockWait = time.Second
	// returnAttempts is how many times a return starts again, after a deadlock or because a
	// contact changed its address meanwhile.
	returnAttempts = 3
)

// errReturnMoved is a contact that is not the one found before the locks.
var errReturnMoved = errors.New("the contact changed meanwhile")

// returnedEmail is the email a return is about, locked with the contact it was sent to.
type returnedEmail struct {
	messageID string
	// contactID is the contact it was sent to, or "" when it was sent to nobody known.
	contactID string
	// address is the one it was sent to.
	address string
	status  sql.NullString
	role    domain.SendRole
	state   domain.DeliveryState

	integrationID, providerMessageID, smtpMessageID string
	delivered, bounced, complained, unsubscribed    bool
	// listID is the list written with it, and sentFor the one it was sent for: the previous engine
	// did not always write it for an automation.
	listID, sentFor string
	// now is the time of the database.
	now time.Time
}

// reachable reports whether the email still says who received it. It says nothing any more once
// the personal data of its recipient was erased, or once it was deleted.
func (e returnedEmail) reachable() bool { return e.address != "" && e.address != erasedAddress }

// sentTo reports whether the email was sent to an address.
func (e returnedEmail) sentTo(address string) bool {
	return e.reachable() && strings.EqualFold(strings.TrimSpace(e.address), strings.TrimSpace(address))
}

// inReturnTx runs a return in a transaction, again when it met another write. An error that can
// pass is an ErrSendReturnRetry. The text of the others is left out: PostgreSQL can quote a row.
func (r *SendingRepository) inReturnTx(ctx context.Context, workspaceID string, fn func(tx *sql.Tx) error) error {
	return r.inRepeatedTx(ctx, workspaceID, false, fn)
}

// inPersonTx is inReturnTx for what a person asks: nobody sends it again, so a row that stays
// locked is waited for several times.
func (r *SendingRepository) inPersonTx(ctx context.Context, workspaceID string, fn func(tx *sql.Tx) error) error {
	return r.inRepeatedTx(ctx, workspaceID, true, fn)
}

func (r *SendingRepository) inRepeatedTx(ctx context.Context, workspaceID string, afterLockTimeout bool, fn func(tx *sql.Tx) error) error {
	var err error
	for range returnAttempts {
		err = r.inBoundedTx(ctx, workspaceID, false, returnLockWait, fn)
		var pqErr *pq.Error
		met := errors.Is(err, errReturnMoved) ||
			errors.As(err, &pqErr) && (pqErr.Code.Class() == "40" || afterLockTimeout && pqErr.Code.Name() == "lock_not_available")
		if !met {
			break
		}
	}
	if err == nil {
		r.tellNewsWaits(workspaceID)
	}
	if err == nil || errors.Is(err, domain.ErrSendReturnTokenReused) || errors.Is(err, domain.ErrContactNotFound) || errors.Is(err, errKeptAsItIs) {
		return err
	}
	code, err := withoutRows(err)
	if decision.PassingFailure(code) {
		return fmt.Errorf("%w: %w", domain.ErrSendReturnRetry, err)
	}
	return err
}

// withoutRows returns the code PostgreSQL gave to an error, or "", and the error without its text,
// which can quote a row.
func withoutRows(err error) (code string, clean error) {
	var pqErr *pq.Error
	if !errors.As(err, &pqErr) {
		return "", err
	}
	return string(pqErr.Code), &domain.SendReturnError{Code: string(pqErr.Code), Name: pqErr.Code.Name()}
}

// sentForSQL is the list an email of message_history was sent for. The previous engine could leave out
// the one of an automation.
const sentForSQL = `COALESCE(message_history.list_id, CASE WHEN message_history.status IS NULL THEN (SELECT a.list_id FROM automations a WHERE a.id = message_history.automation_id) END)`

// ReturnedEmails reads the emails that events name, by id. The ids that name none are left out.
func (r *SendingRepository) ReturnedEmails(ctx context.Context, workspaceID string, ids []string) (map[string]domain.SendReturnedEmail, error) {
	db, err := r.connection(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT message_history.id, message_history.contact_email, COALESCE(l.id, ''),
			ARRAY(SELECT jsonb_array_elements_text(COALESCE(NULLIF(message_history.channel_options->'cc', 'null'), '[]') || COALESCE(NULLIF(message_history.channel_options->'bcc', 'null'), '[]')))
		FROM message_history LEFT JOIN lists l ON l.id = `+sentForSQL+` AND l.deleted_at IS NULL
		WHERE message_history.id = ANY($1) AND message_history.contact_email <> $2`, pq.Array(ids), erasedAddress)
	if err != nil {
		return nil, fmt.Errorf("failed to find the emails that events name: %w", err)
	}
	defer func() { _ = rows.Close() }()
	emails := make(map[string]domain.SendReturnedEmail, len(ids))
	for rows.Next() {
		var id string
		var email domain.SendReturnedEmail
		if err := rows.Scan(&id, &email.Address, &email.ListID, pq.Array(&email.Copies)); err != nil {
			return nil, fmt.Errorf("failed to read an email that an event names: %w", err)
		}
		emails[id] = email
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to read the emails that events name: %w", err)
	}
	return emails, nil
}

// KnownReturns tells which events were applied before.
func (r *SendingRepository) KnownReturns(ctx context.Context, workspaceID string, eventIDs []string) (map[string]bool, error) {
	db, err := r.connection(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT id FROM provider_events WHERE id = ANY($1::uuid[])`, pq.Array(eventIDs))
	if err != nil {
		return nil, fmt.Errorf("failed to find the events applied before: %w", err)
	}
	defer func() { _ = rows.Close() }()
	known := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("failed to read an event applied before: %w", err)
		}
		known[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to read the events applied before: %w", err)
	}
	return known, nil
}

// registerReturn records that an event is applied, and reports whether it was already. It finds the
// contacts of its email at the same time, as findReturnContacts does. A token signs one event: it is
// refused with another one.
func registerReturn(ctx context.Context, tx *sql.Tx, eventID, tokenID, messageID, heldAddress string) (contacts returnContacts, known bool, err error) {
	var newEvent, newToken bool
	var recipient, holder sql.NullString
	err = tx.QueryRowContext(ctx, `WITH event AS (
			INSERT INTO provider_events (id) VALUES ($1) ON CONFLICT DO NOTHING RETURNING id
		), token AS (
			INSERT INTO provider_events (id) SELECT $2::uuid WHERE $2::uuid IS NOT NULL ON CONFLICT DO NOTHING RETURNING id
		)
		SELECT EXISTS (SELECT 1 FROM event), $2::uuid IS NULL OR EXISTS (SELECT 1 FROM token), `+returnContactsSQL("$3", "$4"),
		eventID, orNull(tokenID), messageID, heldAddress).Scan(&newEvent, &newToken, &recipient, &holder, &contacts.now)
	if err != nil {
		return returnContacts{}, false, fmt.Errorf("failed to register an event: %w", err)
	}
	if newEvent && !newToken {
		return returnContacts{}, false, domain.ErrSendReturnTokenReused
	}
	contacts.recipient, contacts.holder = recipient.String, holder.String
	return contacts, !newEvent, nil
}

// returnContacts are the contacts a return locks.
type returnContacts struct {
	// recipient is the contact the email was sent to, and holder the one that has the address now.
	recipient, holder string
	// addresses are the ones they have, by contact, once locked.
	addresses map[string]string
	// now is the time of the database when they were found.
	now time.Time
}

// erased reports whether an email was sent to a contact that was deleted since. Nothing is written about
// it any more, even while its history still has the address.
func (c returnContacts) erased(email returnedEmail) bool {
	_, found := c.addresses[email.contactID]
	return email.contactID != "" && !found
}

// returnContactsSQL finds the contact of an email, who holds an address, and what time it is.
func returnContactsSQL(messageID, heldAddress string) string {
	return `(SELECT contact_id FROM message_history WHERE id = ` + messageID + `),
		(SELECT id FROM contacts WHERE ` + heldAddress + `::text <> '' AND email = lower(btrim(` + heldAddress + `::text))), clock_timestamp()`
}

// findReturnContacts finds, without a lock, the contact of an email, and who holds an address when
// there is one.
func findReturnContacts(ctx context.Context, tx *sql.Tx, messageID, heldAddress string) (returnContacts, error) {
	var recipient, holder sql.NullString
	var now time.Time
	err := tx.QueryRowContext(ctx, `SELECT `+returnContactsSQL("$1", "$2"), messageID, heldAddress).Scan(&recipient, &holder, &now)
	if err != nil {
		return returnContacts{}, fmt.Errorf("failed to find the contact of an email: %w", err)
	}
	return returnContacts{recipient: recipient.String, holder: holder.String, now: now}, nil
}

// lock keeps the contacts from being deleted or renamed until the transaction ends. The holder
// must still have the address: otherwise it is another one that must be locked.
func (c *returnContacts) lock(ctx context.Context, tx *sql.Tx, heldAddress string) error {
	return c.read(ctx, tx, heldAddress, true)
}

// read reads the addresses of the contacts, and locks them when it is asked to.
func (c *returnContacts) read(ctx context.Context, tx *sql.Tx, heldAddress string, lock bool) error {
	c.addresses = map[string]string{}
	var ids []string
	for _, id := range []string{c.recipient, c.holder} {
		if id != "" {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	query := `SELECT id, email, email = lower(btrim($2)) FROM contacts WHERE id = ANY($1::uuid[]) ORDER BY id`
	if lock {
		query += ` FOR KEY SHARE`
	}
	rows, err := tx.QueryContext(ctx, query, pq.Array(ids), heldAddress)
	if err != nil {
		return fmt.Errorf("failed to lock the contacts of an email: %w", err)
	}
	defer func() { _ = rows.Close() }()
	holds := false
	for rows.Next() {
		var id, address string
		var holdsIt sql.NullBool
		if err := rows.Scan(&id, &address, &holdsIt); err != nil {
			return fmt.Errorf("failed to read the contacts of an email: %w", err)
		}
		c.addresses[id] = address
		holds = holds || id == c.holder && holdsIt.Bool
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("failed to lock the contacts of an email: %w", err)
	}
	if c.holder != "" && !holds {
		return errReturnMoved
	}
	return nil
}

// lockReturnedEmail locks the history of an email whose contacts are locked. An email that is gone
// is not reachable.
func lockReturnedEmail(ctx context.Context, tx *sql.Tx, messageID, recipient string) (returnedEmail, error) {
	email, err := readReturnedEmail(ctx, tx, messageID, true)
	if err == nil && email.reachable() && email.contactID != recipient {
		return email, errReturnMoved
	}
	return email, err
}

func readReturnedEmail(ctx context.Context, tx *sql.Tx, messageID string, lock bool) (returnedEmail, error) {
	email := returnedEmail{messageID: messageID}
	if messageID == "" {
		return email, nil
	}
	var contactID, address, source, state, integrationID, providerMessageID, smtpMessageID, listID, sentFor sql.NullString
	var hasNotification bool
	query := `SELECT contact_id, contact_email, status, source_kind, transactional_notification_id IS NOT NULL, delivery_state,
			integration_id, provider_message_id, smtp_message_id, delivered_at IS NOT NULL, bounced_at IS NOT NULL, complained_at IS NOT NULL, unsubscribed_at IS NOT NULL,
			list_id, ` + sentForSQL + `, clock_timestamp()
		FROM message_history WHERE id = $1`
	if lock {
		query += ` FOR UPDATE`
	}
	err := tx.QueryRowContext(ctx, query, messageID).Scan(&contactID, &address, &email.status, &source, &hasNotification, &state,
		&integrationID, &providerMessageID, &smtpMessageID, &email.delivered, &email.bounced, &email.complained, &email.unsubscribed,
		&listID, &sentFor, &email.now)
	if errors.Is(err, sql.ErrNoRows) {
		return email, nil
	}
	if err != nil {
		return email, fmt.Errorf("failed to lock the history of the email: %w", err)
	}
	email.contactID, email.address = contactID.String, address.String
	email.integrationID, email.providerMessageID, email.smtpMessageID = integrationID.String, providerMessageID.String, smtpMessageID.String
	email.listID, email.sentFor = listID.String, sentFor.String
	email.role = decision.RoleOfEmail(domain.SendSource(source.String), hasNotification)
	email.state = domain.DeliveryState(state.String)
	if !state.Valid {
		email.state = decision.PreviousEngineDeliveryState(email.delivered, email.bounced, email.complained)
	}
	return email, nil
}

// proveAcceptance records that a provider took an email, from a return that proves it. An email of
// the previous engine has no status: it was sent.
func proveAcceptance(ctx context.Context, tx *sql.Tx, email returnedEmail, event domain.SendReturn, at time.Time) error {
	if !email.status.Valid {
		return nil
	}
	missing := func(known, told string) bool { return known == "" && told != "" }
	identified := !missing(email.integrationID, event.IntegrationID) && !missing(email.providerMessageID, event.ProviderMessageID) && !missing(email.smtpMessageID, event.SMTPMessageID)
	if identified && domain.MessageStatus(email.status.String) == domain.MessageStatusSent {
		return nil
	}
	_, err := recordAcceptance(ctx, tx, acceptedEmail{
		messageID: email.messageID, contactID: email.contactID, contactKnown: email.contactID != "", status: email.status, at: at, identified: identified,
		answer: domain.SendConclusion{IntegrationID: event.IntegrationID, ProviderMessageID: event.ProviderMessageID, SMTPMessageID: event.SMTPMessageID},
	})
	return err
}

// ApplyReturn applies an event of a provider, once, whatever the number of times it is delivered:
// all of it is written, or nothing.
func (r *SendingRepository) ApplyReturn(ctx context.Context, workspaceID string, event domain.SendReturn) (domain.SendReturnOutcome, error) {
	outcome := domain.SendReturnApplied
	err := r.inReturnTx(ctx, workspaceID, func(tx *sql.Tx) error {
		// A complaint follows the contact who changes its address: the change must see it, or
		// come first.
		held := ""
		if event.Kind == domain.SendReturnKindComplaint {
			held = event.Address
		}
		contacts, known, err := registerReturn(ctx, tx, event.EventID, event.TokenID, event.MessageID, held)
		if err != nil {
			return err
		}
		if known {
			outcome = domain.SendReturnKnown
			return nil
		}
		sendingBeforeReturnLocks(ctx, event.MessageID)
		if err := contacts.lock(ctx, tx, held); err != nil {
			return err
		}
		email, err := lockReturnedEmail(ctx, tx, event.MessageID, contacts.recipient)
		if err != nil {
			return err
		}
		if !email.reachable() || contacts.erased(email) {
			outcome = domain.SendReturnErased
			return nil
		}
		outcome = domain.SendReturnApplied
		at, believed := decision.EventTime(event.At, email.now)
		if err := proveAcceptance(ctx, tx, email, event, at); err != nil {
			return err
		}
		if event.Kind == domain.SendReturnKindReply || event.Kind == domain.SendReturnKindAutoReply {
			if err := writeReply(ctx, tx, email, event, at); err != nil {
				return err
			}
		} else if !event.Copy {
			if err := writeReturn(ctx, tx, email, event, at); err != nil {
				return err
			}
		}
		if err := judgeAddress(ctx, tx, email, event, at, believed); err != nil {
			return err
		}
		sendingBeforeReturnCommit(ctx, event.MessageID)
		return nil
	})
	if err != nil {
		return "", err
	}
	return outcome, nil
}

// writeReturn writes what a provider reports in the history of the email, and tells it the first
// time. The furthest report stays, whatever the order they come in.
func writeReturn(ctx context.Context, tx *sql.Tx, email returnedEmail, event domain.SendReturn, at time.Time) error {
	var column, news string
	detail := event.Detail
	switch event.Kind {
	case domain.SendReturnKindDelivered:
		detail = ""
		if !email.delivered {
			column, news = "delivered_at", "delivered"
		}
	case domain.SendReturnKindHardBounce:
		if !email.bounced {
			column, news = "bounced_at", "bounced"
		}
	case domain.SendReturnKindComplaint:
		if !email.complained {
			column, news = "complained_at", "complained"
		}
	case domain.SendReturnKindSoftBounce:
	default:
		return nil
	}
	state := decision.NextDeliveryState(email.state, decision.ReportedDeliveryState(event.Kind))
	if news == "" && state == email.state {
		return nil
	}
	written := ""
	args := []interface{}{email.messageID, state}
	if news != "" {
		written = column + ` = $3, status_info = COALESCE(LEFT($4, 255), status_info), `
		args = append(args, at, orNull(detail))
	}
	if _, err := tx.ExecContext(ctx, `UPDATE message_history SET `+written+`delivery_state = $2, updated_at = clock_timestamp() WHERE id = $1`, args...); err != nil {
		return fmt.Errorf("failed to write what came back about the email: %w", err)
	}
	if news == "" {
		return nil
	}
	return tellNews(ctx, tx, sendNews{
		messageID: email.messageID, contactID: email.contactID, event: news, detail: detail != "", timeline: email.contactID != "", webhooks: true,
	})
}

// writeReply tells that the contact of an email replied. Someone who wrote back engaged, and ends
// the journeys that stop on a reply; a mail server that answered alone did neither.
func writeReply(ctx context.Context, tx *sql.Tx, email returnedEmail, event domain.SendReturn, at time.Time) error {
	// The previous engine stored a reply, and told it, before it ended the journeys. When the
	// provider sends it again, only the end is missing.
	var stored sql.NullTime
	if event.ReplyMessageID != "" {
		err := tx.QueryRowContext(ctx, `SELECT timestamp FROM inbound_webhook_events
			WHERE integration_id = $1 AND message_id = $2 AND type IN ('reply', 'auto_reply')`, event.IntegrationID, event.ReplyMessageID).Scan(&stored)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("failed to read the replies of the previous engine: %w", err)
		}
	}
	if email.contactID == "" {
		return nil
	}
	if stored.Valid {
		at, _ = decision.EventTime(stored.Time, email.now)
	} else {
		name := "replied"
		if event.Kind == domain.SendReturnKindAutoReply {
			name = "auto_reply"
		}
		if err := tellNews(ctx, tx, sendNews{
			messageID: email.messageID, contactID: email.contactID, event: name, round: ":" + event.EventID, data: map[string]string{"source": string(event.Source)}, timeline: true,
		}); err != nil {
			return err
		}
	}
	if event.Kind == domain.SendReturnKindAutoReply {
		return nil
	}
	if err := askForExit(ctx, tx, email, event.EventID, at); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, touchEngagementSQL(email.contactID), email.contactID, at); err != nil {
		return fmt.Errorf("failed to record engagement: %w", err)
	}
	return nil
}

// judgeAddress writes what an event says of the address it is about. An event whose date is not
// believed blocks it as of now, and lifts nothing.
func judgeAddress(ctx context.Context, tx *sql.Tx, email returnedEmail, event domain.SendReturn, at time.Time, believed bool) error {
	refusedAt := at
	if !believed {
		refusedAt = time.Time{}
	}
	switch event.Kind {
	case domain.SendReturnKindDelivered:
		if believed {
			return recordDelivery(ctx, tx, event.Address, email.messageID, email.role, at)
		}
	case domain.SendReturnKindHardBounce:
		return blockAddress(ctx, tx, event.Address, domain.SuppressionCauseHardBounce, domain.SuppressionOriginProviderWebhook, refusedAt)
	case domain.SendReturnKindComplaint:
		return blockAddress(ctx, tx, event.Address, domain.SuppressionCauseComplaint, domain.SuppressionOriginProviderWebhook, refusedAt)
	case domain.SendReturnKindSoftBounce:
		if event.Copy || decision.CountsSoftBounce(email.state) {
			return countSoftBounce(ctx, tx, event.Address, email.messageID, refusedAt)
		}
	}
	return nil
}
