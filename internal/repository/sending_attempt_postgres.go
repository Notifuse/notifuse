package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"

	"github.com/Notifuse/notifuse/internal/domain"
)

// claimColumns are the columns scanClaims reads, from the request r.
const claimColumns = `r.id, r.source_kind, COALESCE(r.source_id, ''), r.role, r.commercial, r.priority, COALESCE(r.contact_id::text, ''),
	r.contact_email, COALESCE(r.list_id, ''), COALESCE(r.contact_automation_id, ''), COALESCE(r.template_id, ''), COALESCE(r.template_version, 0),
	r.status, r.expires_at, r.claim_token, r.lease_until, r.attempts, r.max_attempts,
	COALESCE(r.forced_integration_id, ''), COALESCE(r.pinned_integration_id, ''), r.override_hard_bounce`

// claimSQL gives the requests that chosen selects to a new attempt each. Each one gets a token
// of its own, a new lease and one more attempt.
func claimSQL(chosen string) string {
	return `WITH chosen AS (` + chosen + `
		FOR UPDATE OF q SKIP LOCKED
	)
	UPDATE send_requests r
	SET status = 'claimed', claim_token = gen_random_uuid(), claimed_at = clock_timestamp(),
		lease_until = clock_timestamp() + $1::interval, attempts = r.attempts + 1, defer_reason = NULL
	FROM chosen WHERE r.id = chosen.id
	RETURNING ` + claimColumns
}

// requiredIntegrationSQL is the only integration that may send the request q.
const requiredIntegrationSQL = `COALESCE(q.pinned_integration_id, q.forced_integration_id)`

// diedSQL selects the requests whose attempt died, that another one may still send. An email
// that a provider is known to have taken is left to the sweep.
const diedSQL = `q.status = 'claimed' AND q.lease_until <= statement_timestamp() AND q.expires_at > statement_timestamp() AND q.attempts < q.max_attempts
	AND NOT EXISTS (SELECT 1 FROM message_history m WHERE m.id = q.id AND m.status = 'sent')`

// dueSQL selects the requests that wait for their next attempt.
const dueSQL = `q.status IN ('queued', 'retry') AND q.eligible_at <= statement_timestamp() AND q.expires_at > statement_timestamp()`

var (
	claimDiedSQL = claimSQL(`SELECT q.id FROM send_requests q
		WHERE ` + diedSQL + ` AND q.role = $2
			AND (` + requiredIntegrationSQL + ` = $3 OR $4 AND ` + requiredIntegrationSQL + ` IS NULL)
		ORDER BY q.lease_until LIMIT $5`)
	claimDueSQL = claimSQL(`SELECT q.id FROM send_requests q
		WHERE ` + dueSQL + ` AND q.role = $2
			AND (` + requiredIntegrationSQL + ` = $3 OR $4 AND ` + requiredIntegrationSQL + ` IS NULL)
		ORDER BY q.priority, q.eligible_at, q.created_at LIMIT $5`)
	claimWithoutIntegrationSQL = claimSQL(`SELECT q.id FROM send_requests q
		WHERE (` + dueSQL + ` OR ` + diedSQL + `) AND ` + requiredIntegrationSQL + ` IS NOT NULL AND ` + requiredIntegrationSQL + ` <> ALL($2)
		LIMIT $3`)
)

func scanClaims(rows *sql.Rows, integrationID string) ([]domain.SendClaim, error) {
	defer func() { _ = rows.Close() }()
	var claims []domain.SendClaim
	for rows.Next() {
		claim := domain.SendClaim{IntegrationID: integrationID}
		r := &claim.Request
		if err := rows.Scan(&r.ID, &r.Source, &r.SourceID, &r.Role, &r.Commercial, &r.Priority, &r.ContactID,
			&r.ContactEmail, &r.ListID, &r.ContactAutomationID, &r.TemplateID, &r.TemplateVersion,
			&r.Status, &r.ExpiresAt, &r.ClaimToken, &r.LeaseUntil, &r.Attempts, &r.MaxAttempts,
			&r.ForcedIntegrationID, &r.PinnedIntegrationID, &r.OverrideHardBounce); err != nil {
			return nil, fmt.Errorf("failed to scan a claimed request: %w", err)
		}
		claims = append(claims, claim)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to claim requests: %w", err)
	}
	return claims, nil
}

// Claim takes requests for one integration. Those whose attempt died come first: they do not go
// back to the queue.
func (r *SendingRepository) Claim(ctx context.Context, workspaceID string, query domain.SendClaimQuery) ([]domain.SendClaim, error) {
	var claims []domain.SendClaim
	err := r.inTx(ctx, workspaceID, false, func(tx *sql.Tx) error {
		for _, statement := range []string{claimDiedSQL, claimDueSQL} {
			room := query.Limit - len(claims)
			if room <= 0 {
				return nil
			}
			rows, err := tx.QueryContext(ctx, statement, interval(domain.SendLeaseDuration), query.Role, query.IntegrationID, query.SendsRole, room)
			if err != nil {
				return fmt.Errorf("failed to claim requests: %w", err)
			}
			taken, err := scanClaims(rows, query.IntegrationID)
			if err != nil {
				return err
			}
			claims = append(claims, taken...)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return claims, nil
}

// ClaimWithoutIntegration takes requests that require an integration not in known.
func (r *SendingRepository) ClaimWithoutIntegration(ctx context.Context, workspaceID string, known []string, limit int) ([]domain.SendClaim, error) {
	var claims []domain.SendClaim
	err := r.inTx(ctx, workspaceID, false, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, claimWithoutIntegrationSQL, interval(domain.SendLeaseDuration), pq.Array(append([]string{}, known...)), limit)
		if err != nil {
			return fmt.Errorf("failed to claim requests: %w", err)
		}
		claims, err = scanClaims(rows, "")
		return err
	})
	if err != nil {
		return nil, err
	}
	return claims, nil
}

// nextDueSQL gives, for each role, when its requests have something to do: an attempt, the end
// of a lease, or their deadline.
const nextDueSQL = `SELECT
	(SELECT min(CASE WHEN status = 'claimed' THEN lease_until ELSE LEAST(eligible_at, expires_at) END) FROM send_requests q
		WHERE role = 'transactional' AND status <> 'paused' AND (role = ANY($1) OR ` + requiredIntegrationSQL + ` IS NOT NULL)),
	LEAST(
		(SELECT min(CASE WHEN status = 'claimed' THEN lease_until ELSE LEAST(eligible_at, expires_at) END) FROM send_requests q
			WHERE role = 'marketing' AND status <> 'paused' AND (role = ANY($1) OR ` + requiredIntegrationSQL + ` IS NOT NULL)),
		(SELECT min(GREATEST(due_at, COALESCE(lease_until, due_at))) FROM outbox WHERE done_at IS NULL AND kind = ANY($2)))`

// NextDue tells when the workspace has work again.
func (r *SendingRepository) NextDue(ctx context.Context, workspaceID string, rolesServed []domain.SendRole) (domain.SendNextDue, error) {
	var next domain.SendNextDue
	db, err := r.connection(ctx, workspaceID)
	if err != nil {
		return next, err
	}
	roles := make([]string, len(rolesServed))
	for i, role := range rolesServed {
		roles[i] = string(role)
	}
	var transactional, general sql.NullTime
	if err := db.QueryRowContext(ctx, nextDueSQL, pq.Array(roles), pq.Array(appliedEffectKinds())).Scan(&transactional, &general); err != nil {
		return next, fmt.Errorf("failed to read when the workspace has work: %w", err)
	}
	if transactional.Valid {
		next.Transactional = &transactional.Time
	}
	if general.Valid {
		next.General = &general.Time
	}
	return next, nil
}

// LoadInputs reads what the email of a claim is built from.
func (r *SendingRepository) LoadInputs(ctx context.Context, workspaceID string, claim domain.SendClaim) (domain.SendAttemptInputs, error) {
	var inputs domain.SendAttemptInputs
	db, err := r.connection(ctx, workspaceID)
	if err != nil {
		return inputs, err
	}
	var data, attachments sql.NullString
	err = db.QueryRowContext(ctx, `SELECT encrypted_envelope, encrypted_template_data, encrypted_attachments FROM send_request_inputs WHERE request_id = $1`,
		claim.Request.ID).Scan(&inputs.Sealed.Envelope, &data, &attachments)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return inputs, fmt.Errorf("failed to read the inputs: %w", err)
	}
	inputs.Sealed.TemplateData, inputs.Sealed.Attachments = data.String, attachments.String

	if claim.Request.ContactID == "" {
		return inputs, nil
	}
	inputs.Contact, err = r.contacts.GetContactByID(ctx, workspaceID, claim.Request.ContactID)
	if errors.Is(err, domain.ErrContactNotFound) {
		return inputs, nil
	}
	if err != nil {
		return inputs, fmt.Errorf("failed to read the contact: %w", err)
	}
	return inputs, nil
}

// heldRequest is a request locked with what surrounds it.
type heldRequest struct {
	contactEmail  sql.NullString // empty when the contact is gone
	messageStatus sql.NullString
	now           time.Time
	expiresAt     time.Time
	leaseUntil    time.Time
}

func (h heldRequest) accepted() bool {
	return domain.MessageStatus(h.messageStatus.String) == domain.MessageStatusSent
}

// lockClaim locks the contact, the history and the request of a claim, in this order, then
// checks that the claim still holds the request. The time is read after the locks.
func lockClaim(ctx context.Context, tx *sql.Tx, claim domain.SendClaim) (heldRequest, error) {
	var held heldRequest
	var err error
	if held.contactEmail, err = lockSendContact(ctx, tx, claim.Request.ContactID); err != nil {
		return held, err
	}
	if held.messageStatus, err = lockSendTrace(ctx, tx, claim.Request.ID); err != nil {
		return held, err
	}
	if _, err := tx.ExecContext(ctx, `SELECT 1 FROM send_requests WHERE id = $1 FOR UPDATE`, claim.Request.ID); err != nil {
		return held, fmt.Errorf("failed to lock the request: %w", err)
	}
	err = tx.QueryRowContext(ctx, `SELECT clock_timestamp(), expires_at, lease_until FROM send_requests
		WHERE id = $1 AND status = 'claimed' AND claim_token = $2 AND lease_until > clock_timestamp()`,
		claim.Request.ID, claim.Request.ClaimToken).Scan(&held.now, &held.expiresAt, &held.leaseUntil)
	if errors.Is(err, sql.ErrNoRows) {
		return held, domain.ErrSendLeaseLost
	}
	if err != nil {
		return held, fmt.Errorf("failed to read the request: %w", err)
	}
	return held, nil
}

// lockSendTrace locks the history of an email and returns its status, which is empty when the
// row is gone.
func lockSendTrace(ctx context.Context, tx *sql.Tx, messageID string) (sql.NullString, error) {
	var status sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT status FROM message_history WHERE id = $1 FOR UPDATE`, messageID).Scan(&status)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return status, fmt.Errorf("failed to lock the history of the email: %w", err)
	}
	return status, nil
}

// deleteRequest removes a request, and its inputs unless the email can be sent again.
func deleteRequest(ctx context.Context, tx *sql.Tx, requestID string, keepInputs bool) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM send_requests WHERE id = $1`, requestID); err != nil {
		return fmt.Errorf("failed to delete the request: %w", err)
	}
	if keepInputs {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM send_request_inputs WHERE request_id = $1`, requestID); err != nil {
		return fmt.Errorf("failed to delete the inputs: %w", err)
	}
	return nil
}

// Authorize reads for the last time, under lock, what decides whether an email leaves, and
// writes what decide answers.
func (r *SendingRepository) Authorize(ctx context.Context, workspaceID string, claim domain.SendClaim, copies []string, decide func(domain.SendFinalCheck) domain.SendVerdict) (domain.SendVerdict, error) {
	var verdict domain.SendVerdict
	accepted := false
	err := r.inTx(ctx, workspaceID, false, func(tx *sql.Tx) error {
		held, err := lockClaim(ctx, tx, claim)
		if err != nil {
			return err
		}
		if held.accepted() {
			accepted = true
			return deleteRequest(ctx, tx, claim.Request.ID, false)
		}
		check := domain.SendFinalCheck{
			Now: held.now, ExpiresAt: held.expiresAt, LeaseUntil: held.leaseUntil,
			ContactGone:    !held.contactEmail.Valid,
			AddressChanged: held.contactEmail.Valid && !strings.EqualFold(held.contactEmail.String, claim.Request.ContactEmail),
		}
		if !check.ContactGone && !check.AddressChanged {
			if err := readFinalCheck(ctx, tx, claim.Request, copies, &check); err != nil {
				return err
			}
		}
		verdict = decide(check)
		if verdict.Trace != nil {
			return writeSendTrace(ctx, tx, claim.Request.ID, *verdict.Trace)
		}
		return concludeClaim(ctx, tx, claim, held, *verdict.Conclusion)
	})
	if err != nil {
		return domain.SendVerdict{}, err
	}
	if accepted {
		return domain.SendVerdict{}, domain.ErrSendAlreadyAccepted
	}
	return verdict, nil
}

// readFinalCheck reads what the recipients, the list and the journey of an email say.
func readFinalCheck(ctx context.Context, tx *sql.Tx, request domain.SendRequest, copies []string, check *domain.SendFinalCheck) error {
	check.Addresses = map[string]domain.SendAddressState{}
	rows, err := tx.QueryContext(ctx, `SELECT a.address, s.cause FROM unnest($1::text[]) AS a(address)
		JOIN suppressions s ON s.address_hash = contact_opt_out_hash(a.address) AND s.active`,
		pq.Array(append([]string{request.ContactEmail}, copies...)))
	if err != nil {
		return fmt.Errorf("failed to read the suppressions: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var address string
		var cause domain.SuppressionCause
		if err := rows.Scan(&address, &cause); err != nil {
			return fmt.Errorf("failed to read the suppressions: %w", err)
		}
		state := check.Addresses[address]
		switch cause {
		case domain.SuppressionCauseHardBounce:
			state.HardBounced = true
		case domain.SuppressionCauseComplaint:
			state.Complained = true
		case domain.SuppressionCauseSoftBounce:
			state.SoftBounceBlocked = true
		}
		check.Addresses[address] = state
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("failed to read the suppressions: %w", err)
	}

	// A double opt-in email asks for the subscription: the status on its list does not stop it.
	if request.ListID != "" && request.Role == domain.SendRoleMarketing {
		err := tx.QueryRowContext(ctx, `SELECT
				COALESCE((SELECT status FROM contact_lists WHERE contact_id = $1 AND list_id = $2), ''),
				COALESCE((SELECT status FROM contact_opt_out_hashes WHERE email_hash = contact_opt_out_hash($3) AND list_id = $2), '')`,
			request.ContactID, request.ListID, request.ContactEmail).Scan(&check.ListStatus, &check.KeptListStatus)
		if err != nil {
			return fmt.Errorf("failed to read the subscription: %w", err)
		}
	}
	if request.ContactAutomationID != "" {
		// A reply ends the journeys that had started when it came, of the automations that ask
		// for it. Its effect may still wait in outbox.
		err := tx.QueryRowContext(ctx, `SELECT ca.status, EXISTS (
					SELECT 1 FROM outbox o JOIN automations a ON a.id = ca.automation_id AND a.exit_on_reply
					WHERE o.contact_id = ca.contact_id AND o.kind = 'automation_exit_on_reply' AND o.done_at IS NULL AND ca.entered_at <= o.created_at)
				FROM contact_automations ca WHERE ca.id = $1`, request.ContactAutomationID).Scan(&check.JourneyStatus, &check.ReplyPending)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("failed to read the journey: %w", err)
		}
	}
	return nil
}

func writeSendTrace(ctx context.Context, tx *sql.Tx, messageID string, trace domain.SendTrace) error {
	data, err := encryptMessageData(trace.MessageData, trace.SecretKey)
	if err != nil {
		return err
	}
	options, err := jsonOrNull(trace.ChannelOptions, trace.ChannelOptions == nil)
	if err != nil {
		return err
	}
	outcome, err := tx.ExecContext(ctx, `UPDATE message_history
		SET smtp_message_id = $2, template_version = $3, message_data = $4, channel_options = $5::jsonb, opens_tracked = $6, clicks_tracked = $7,
			updated_at = clock_timestamp()
		WHERE id = $1 AND status = 'pending'`,
		messageID, orNull(trace.SMTPMessageID), sql.NullInt64{Int64: trace.TemplateVersion, Valid: trace.TemplateVersion != 0}, data, options,
		trace.OpensTracked, trace.ClicksTracked)
	if err != nil {
		return fmt.Errorf("failed to write the history of the email: %w", err)
	}
	if written, err := outcome.RowsAffected(); err != nil || written != 1 {
		return fmt.Errorf("the email has no history to write (%d rows): %w", written, errors.Join(err, domain.ErrMessageHistoryNotFound))
	}
	return nil
}

// Conclude writes the end of an attempt.
func (r *SendingRepository) Conclude(ctx context.Context, workspaceID string, claim domain.SendClaim, conclusion domain.SendConclusion) error {
	if conclusion.Status == domain.MessageStatusSent {
		return r.recordAcceptance(ctx, workspaceID, claim.Request.ID, claim.Request.ContactID, claim.Request.ClaimToken, conclusion)
	}
	accepted := false
	err := r.inTx(ctx, workspaceID, true, func(tx *sql.Tx) error {
		held, err := lockClaim(ctx, tx, claim)
		if err != nil {
			return err
		}
		if held.accepted() {
			accepted = true
			return deleteRequest(ctx, tx, claim.Request.ID, false)
		}
		return concludeClaim(ctx, tx, claim, held, conclusion)
	})
	if err == nil && accepted {
		return domain.ErrSendAlreadyAccepted
	}
	return err
}

// concludeClaim writes the end of an attempt whose email was not taken.
func concludeClaim(ctx context.Context, tx *sql.Tx, claim domain.SendClaim, held heldRequest, conclusion domain.SendConclusion) error {
	if conclusion.Status == "" {
		return writeRetry(ctx, tx, claim.Request.ID, conclusion)
	}
	return writeNotSent(ctx, tx, claim.Request.ID, claim.Request.ContactID, claim.Request.ClaimToken, held.contactEmail.Valid, conclusion)
}

func writeRetry(ctx context.Context, tx *sql.Tx, requestID string, conclusion domain.SendConclusion) error {
	var pinned sql.NullString
	if conclusion.Ambiguous {
		pinned = orNull(conclusion.IntegrationID)
		if _, err := tx.ExecContext(ctx, `UPDATE message_history SET ambiguous_seen = true, integration_id = $2, updated_at = clock_timestamp() WHERE id = $1`,
			requestID, pinned); err != nil {
			return fmt.Errorf("failed to record a possible duplicate: %w", err)
		}
	}
	given := 0
	if conclusion.FreeAttempt {
		given = 1
	}
	_, err := tx.ExecContext(ctx, `UPDATE send_requests
		SET status = 'retry', claim_token = NULL, claimed_at = NULL, lease_until = NULL, eligible_at = clock_timestamp() + $2::interval,
			defer_reason = $3, attempts = GREATEST(attempts - $4, 0), pinned_integration_id = COALESCE(pinned_integration_id, $5)
		WHERE id = $1`, requestID, interval(conclusion.RetryIn), orNull(string(conclusion.DeferReason)), given, pinned)
	if err != nil {
		return fmt.Errorf("failed to put the email back in the queue: %w", err)
	}
	return nil
}

// erasedAddress replaces the address of a recipient whose personal data was erased.
const erasedAddress = "DELETED_EMAIL"

// writeNotSent ends an email that is not sent. token identifies the attempt or the sweep that
// ends it, so that each failure of an email announces itself.
func writeNotSent(ctx context.Context, tx *sql.Tx, requestID, contactID, token string, contactKnown bool, conclusion domain.SendConclusion) error {
	detail := orNull(conclusion.Detail)
	if !contactKnown || conclusion.EraseContent {
		detail = sql.NullString{}
	}
	_, err := tx.ExecContext(ctx, `UPDATE message_history
		SET status = $2::text, cause = $3, status_info = $4, failed_at = CASE WHEN $2::text = 'failed' THEN clock_timestamp() END,
			integration_id = COALESCE($5, integration_id), ambiguous_seen = ambiguous_seen OR $6, updated_at = clock_timestamp()
		WHERE id = $1 AND status = 'pending'`,
		requestID, conclusion.Status, orNull(string(conclusion.Cause)), detail, orNull(conclusion.IntegrationID), conclusion.Ambiguous)
	if err != nil {
		return fmt.Errorf("failed to end the email: %w", err)
	}
	if conclusion.EraseContent {
		_, err := tx.ExecContext(ctx, `UPDATE message_history
			SET contact_email = $2, contact_id = CASE WHEN $3 THEN contact_id END, message_data = '{}'::jsonb, channel_options = NULL, attachments = NULL
			WHERE id = $1`, requestID, erasedAddress, contactKnown)
		if err != nil {
			return fmt.Errorf("failed to empty the history of the email: %w", err)
		}
	}
	// Only an email that failed can be sent again, and to a contact who is still there.
	if err := deleteRequest(ctx, tx, requestID, contactKnown && conclusion.Status == domain.MessageStatusFailed); err != nil {
		return err
	}
	if !contactKnown {
		return nil
	}
	return insertSendEffect(ctx, tx, sendEffectRow{
		key: requestID + ":webhook:" + string(conclusion.Status) + ":" + token, kind: domain.SendEffectKindOutgoingWebhook,
		contactID: contactID, messageID: requestID, event: conclusion.Status, cause: conclusion.Cause,
	})
}

// RecordAcceptance records that a provider took an email, whatever became of it here: an email
// recorded as failed or expired is a sent one again.
func (r *SendingRepository) RecordAcceptance(ctx context.Context, workspaceID, messageID string, acceptance domain.SendConclusion) error {
	db, err := r.connection(ctx, workspaceID)
	if err != nil {
		return err
	}
	var contactID sql.NullString
	err = db.QueryRowContext(ctx, `SELECT contact_id FROM message_history WHERE id = $1 AND status IS NOT NULL`, messageID).Scan(&contactID)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.ErrMessageHistoryNotFound
	}
	if err != nil {
		return fmt.Errorf("failed to read the email: %w", err)
	}
	return r.recordAcceptance(ctx, workspaceID, messageID, contactID.String, uuid.Nil.String(), acceptance)
}

// recordAcceptance records an email as sent, once. A request that another attempt holds stays:
// that attempt finds the acceptance, and deletes it.
func (r *SendingRepository) recordAcceptance(ctx context.Context, workspaceID, messageID, contactID, token string, acceptance domain.SendConclusion) error {
	return r.inTx(ctx, workspaceID, true, func(tx *sql.Tx) error {
		contact, err := lockSendContact(ctx, tx, contactID)
		if err != nil {
			return err
		}
		status, err := lockSendTrace(ctx, tx, messageID)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `SELECT 1 FROM send_requests WHERE id = $1 FOR UPDATE`, messageID); err != nil {
			return fmt.Errorf("failed to lock the request: %w", err)
		}

		if status.Valid && domain.MessageStatus(status.String) != domain.MessageStatusSent {
			_, err := tx.ExecContext(ctx, `UPDATE message_history
				SET status = 'sent', sent_at = clock_timestamp(), integration_id = $2, provider_message_id = $3,
					smtp_message_id = COALESCE($4, smtp_message_id), cause = NULL, failed_at = NULL, status_info = NULL, updated_at = clock_timestamp()
				WHERE id = $1`, messageID, orNull(acceptance.IntegrationID), orNull(acceptance.ProviderMessageID), orNull(acceptance.SMTPMessageID))
			if err != nil {
				return fmt.Errorf("failed to record the email as sent: %w", err)
			}
			if contact.Valid {
				for kind, key := range map[domain.SendEffectKind]string{
					domain.SendEffectKindTimelineEvent:   messageID + ":timeline:sent",
					domain.SendEffectKindOutgoingWebhook: messageID + ":webhook:sent",
				} {
					if err := insertSendEffect(ctx, tx, sendEffectRow{
						key: key, kind: kind, contactID: contactID, messageID: messageID, event: domain.MessageStatusSent,
					}); err != nil {
						return err
					}
				}
			}
		}

		if _, err := tx.ExecContext(ctx, `DELETE FROM send_requests
			WHERE id = $1 AND (status <> 'claimed' OR claim_token = $2 OR lease_until <= clock_timestamp())`, messageID, token); err != nil {
			return fmt.Errorf("failed to delete the request: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM send_request_inputs i
			WHERE i.request_id = $1 AND NOT EXISTS (SELECT 1 FROM send_requests q WHERE q.id = i.request_id)`, messageID); err != nil {
			return fmt.Errorf("failed to delete the inputs: %w", err)
		}
		return nil
	})
}
