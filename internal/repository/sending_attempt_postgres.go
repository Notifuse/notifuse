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
)

// claimColumns are the columns scanClaims reads, from the request r.
const claimColumns = `r.id, r.source_kind, COALESCE(r.source_id, ''), r.role, r.commercial, r.priority, COALESCE(r.contact_id::text, ''),
	r.contact_email, COALESCE(r.list_id, ''), COALESCE(r.contact_automation_id, ''), COALESCE(r.template_id, ''), COALESCE(r.template_version, 0),
	r.status, r.expires_at, r.claim_token, r.lease_until, r.attempts, r.max_attempts,
	COALESCE(r.forced_integration_id, ''), COALESCE(r.pinned_integration_id, ''), r.override_hard_bounce,
	COALESCE(r.ab_variation_index, 0), COALESCE(r.claimed_resume_seq, 0)`

// claimedResumeSQL is what a claim writes of the broadcast of the request r: its emails do not leave with
// a content older than its last resume.
const claimedResumeSQL = `claimed_resume_seq = CASE WHEN r.source_kind = 'broadcast' THEN (SELECT b.resume_seq FROM broadcasts b WHERE b.id = r.source_id) END`

// sendsSQL leaves out the requests of a broadcast that does not send now. A stopped broadcast puts its
// requests aside, but one that an attempt held can come back to the queue after that.
const sendsSQL = `(q.source_kind <> 'broadcast' OR EXISTS (SELECT 1 FROM broadcasts b WHERE b.id = q.source_id AND b.status = 'processing' AND b.deleted_at IS NULL))`

// claimSQL gives the requests that chosen selects to a new attempt each. Each one gets a token
// of its own, a new lease and one more attempt.
func claimSQL(chosen string) string {
	return `WITH chosen AS (` + chosen + `
		FOR UPDATE OF q SKIP LOCKED
	)
	UPDATE send_requests r
	SET status = 'claimed', claim_token = gen_random_uuid(), claimed_at = clock_timestamp(),
		lease_until = clock_timestamp() + $1::interval, attempts = r.attempts + 1, defer_reason = NULL, ` + claimedResumeSQL + `
	FROM chosen WHERE r.id = chosen.id
	RETURNING ` + claimColumns
}

// requiredIntegrationSQL is the only integration that may send the request q.
const requiredIntegrationSQL = `COALESCE(q.pinned_integration_id, q.forced_integration_id)`

// diedSQL selects the requests whose attempt died, that another one may still send. An email
// that a provider is known to have taken is left to the sweep.
const diedSQL = `q.status = 'claimed' AND q.lease_until <= statement_timestamp() AND q.expires_at > statement_timestamp() AND q.attempts < q.max_attempts
	AND NOT EXISTS (SELECT 1 FROM message_history m WHERE m.id = q.id AND m.status = 'sent') AND ` + sendsSQL

// dueSQL selects the requests that wait for their next attempt.
const dueSQL = `q.status IN ('queued', 'retry') AND q.eligible_at <= statement_timestamp() AND q.expires_at > statement_timestamp() AND ` + sendsSQL

// claimWithoutIntegrationSQL takes the requests that no integration can send: the one they
// require is not known, or their role has none.
var claimWithoutIntegrationSQL = claimSQL(`SELECT q.id FROM send_requests q
		WHERE (` + dueSQL + ` OR ` + diedSQL + `)
			AND CASE WHEN ` + requiredIntegrationSQL + ` IS NULL THEN q.role = ANY($3) ELSE ` + requiredIntegrationSQL + ` <> ALL($2) END
		LIMIT $4`)

func scanClaims(rows *sql.Rows, integrationID string) ([]domain.SendClaim, error) {
	defer func() { _ = rows.Close() }()
	var claims []domain.SendClaim
	for rows.Next() {
		claim := domain.SendClaim{IntegrationID: integrationID}
		r := &claim.Request
		if err := rows.Scan(&r.ID, &r.Source, &r.SourceID, &r.Role, &r.Commercial, &r.Priority, &r.ContactID,
			&r.ContactEmail, &r.ListID, &r.ContactAutomationID, &r.TemplateID, &r.TemplateVersion,
			&r.Status, &r.ExpiresAt, &r.ClaimToken, &r.LeaseUntil, &r.Attempts, &r.MaxAttempts,
			&r.ForcedIntegrationID, &r.PinnedIntegrationID, &r.OverrideHardBounce, &r.Variation, &r.ResumeSeq); err != nil {
			return nil, fmt.Errorf("failed to scan a claimed request: %w", err)
		}
		claims = append(claims, claim)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to claim requests: %w", err)
	}
	return claims, nil
}

// ClaimWithoutIntegration takes requests that require an integration not in known, and those of
// the roles without a chain.
func (r *SendingRepository) ClaimWithoutIntegration(ctx context.Context, workspaceID string, known []string, withoutChain []domain.SendRole, limit int) ([]domain.SendClaim, error) {
	roles := make([]string, len(withoutChain))
	for i, role := range withoutChain {
		roles[i] = string(role)
	}
	var claims []domain.SendClaim
	err := r.inTx(ctx, workspaceID, false, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, claimWithoutIntegrationSQL, interval(domain.SendLeaseDuration), pq.Array(append([]string{}, known...)), pq.Array(roles), limit)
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

// LoadInputs reads what the email of a claim is built from.
func (r *SendingRepository) LoadInputs(ctx context.Context, workspaceID string, claim domain.SendClaim) (domain.SendAttemptInputs, error) {
	var inputs domain.SendAttemptInputs
	db, err := r.connection(ctx, workspaceID)
	if err != nil {
		return inputs, err
	}
	if claim.Request.Source != domain.SendSourceBroadcast { // the emails of a broadcast are built from it
		var data, attachments sql.NullString
		err = db.QueryRowContext(ctx, `SELECT encrypted_envelope, encrypted_template_data, encrypted_attachments FROM send_request_inputs WHERE request_id = $1`,
			claim.Request.ID).Scan(&inputs.Sealed.Envelope, &data, &attachments)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return inputs, fmt.Errorf("failed to read the inputs: %w", err)
		}
		inputs.Sealed.TemplateData, inputs.Sealed.Attachments = data.String, attachments.String
	}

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

// contactGone reports whether the contact of a claim was deleted since. Some emails never had one.
func (h heldRequest) contactGone(claim domain.SendClaim) bool {
	return claim.Request.ContactID != "" && !h.contactEmail.Valid
}

// refusedAddress returns the address that the end of an attempt blocks. That of a deleted contact was
// forgotten with it, and is not written again; the one of a copy is.
func (h heldRequest) refusedAddress(claim domain.SendClaim, conclusion domain.SendConclusion) string {
	if h.contactGone(claim) && strings.EqualFold(conclusion.RefusedAddress, claim.Request.ContactEmail) {
		return ""
	}
	return conclusion.RefusedAddress
}

// lockClaim locks the contact, the history and the request of a claim, in this order, then
// checks that the claim still holds the request. The time is read after the locks. A claim that may pause
// its broadcast locks it too, after the contact.
func lockClaim(ctx context.Context, tx *sql.Tx, claim domain.SendClaim, pausesBroadcast bool) (heldRequest, error) {
	var held heldRequest
	var err error
	if held.contactEmail, err = lockSendContact(ctx, tx, claim.Request.ContactID); err != nil {
		return held, err
	}
	if pausesBroadcast {
		if _, err := tx.ExecContext(ctx, `SELECT 1 FROM broadcasts WHERE id = $1 FOR UPDATE`, claim.Request.SourceID); err != nil {
			return held, fmt.Errorf("failed to lock the broadcast: %w", err)
		}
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
		held, err := lockClaim(ctx, tx, claim, false)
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
			if check.Integration, err = readIntegrationState(ctx, tx, claim.IntegrationID); err != nil {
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
	if request.Source == domain.SendSourceBroadcast {
		// One statement: a contact who leaves the list between two of them would be seen on it by one, and
		// allowed by the other. The broadcast is not locked: a stop that comes after this finds an email that
		// is leaving.
		err := tx.QueryRowContext(ctx, `SELECT COALESCE(cl.status, ''), COALESCE(o.status, ''), COALESCE(b.status, ''), COALESCE(b.resume_seq, 0), CASE
					WHEN $2 = '' THEN ''
					WHEN l.id IS NULL THEN 'list_deleted'
					WHEN cl.contact_id IS NULL OR cl.deleted_at IS NOT NULL THEN 'removed_from_list'
					WHEN cl.status = 'pending' AND l.is_double_optin THEN 'double_optin_pending'
					ELSE '' END
				FROM (SELECT 1) one LEFT JOIN broadcasts b ON b.id = $4 AND b.deleted_at IS NULL
					LEFT JOIN lists l ON l.id = $2 AND l.deleted_at IS NULL
					LEFT JOIN contact_lists cl ON cl.contact_id = $1 AND cl.list_id = $2
					LEFT JOIN contact_opt_out_hashes o ON o.email_hash = contact_opt_out_hash($3) AND o.list_id = $2`,
			request.ContactID, request.ListID, request.ContactEmail, request.SourceID).
			Scan(&check.ListStatus, &check.KeptListStatus, &check.BroadcastStatus, &check.BroadcastResumeSeq, &check.OutsideAudience)
		if err != nil {
			return fmt.Errorf("failed to read the broadcast and its audience: %w", err)
		}
	} else if request.ListID != "" && request.Role == domain.SendRoleMarketing {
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
					WHERE o.kind = 'automation_exit_on_reply' AND o.done_at IS NULL AND `+replyExitsSQL+`)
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
			template_id = COALESCE($8, template_id), updated_at = clock_timestamp()
		WHERE id = $1 AND status = 'pending'`,
		messageID, orNull(trace.SMTPMessageID), sql.NullInt64{Int64: trace.TemplateVersion, Valid: trace.TemplateVersion != 0}, data, options,
		trace.OpensTracked, trace.ClicksTracked, orNull(trace.TemplateID))
	if err != nil {
		return fmt.Errorf("failed to write the history of the email: %w", err)
	}
	if written, err := outcome.RowsAffected(); err != nil || written != 1 {
		return fmt.Errorf("the email has no history to write (%d rows): %w", written, errors.Join(err, domain.ErrMessageHistoryNotFound))
	}
	return nil
}

// Conclude writes the end of an attempt, then what it says about its integration when update is
// set. An email its provider took, or may have taken, is recorded even when that last part fails.
func (r *SendingRepository) Conclude(ctx context.Context, workspaceID string, claim domain.SendClaim, conclusion domain.SendConclusion, update domain.IntegrationUpdate) error {
	if conclusion.Status == domain.MessageStatusSent {
		return r.concludeAccepted(ctx, workspaceID, claim, conclusion, update)
	}
	accepted := false
	err := r.inTx(ctx, workspaceID, true, func(tx *sql.Tx) error {
		held, err := lockClaim(ctx, tx, claim, conclusion.PauseBroadcast != "")
		if err != nil {
			return err
		}
		if held.accepted() {
			accepted = true
			if err := deleteRequest(ctx, tx, claim.Request.ID, false); err != nil {
				return err
			}
			return blockRefusedAddress(ctx, tx, held.refusedAddress(claim, conclusion))
		}
		if conclusion.FromContent || conclusion.PauseBroadcast != "" {
			sends, err := broadcastLetsLeave(ctx, tx, claim.Request)
			if err != nil {
				return err
			}
			if !sends {
				return concludeClaim(ctx, tx, claim, held, domain.SendConclusion{FreeAttempt: true})
			}
		}
		if err := concludeClaim(ctx, tx, claim, held, conclusion); err != nil {
			return err
		}
		if conclusion.PauseBroadcast != "" {
			return writePause(ctx, tx, claim.Request.SourceID, conclusion.PauseBroadcast)
		}
		if err := blockRefusedAddress(ctx, tx, held.refusedAddress(claim, conclusion)); err != nil {
			return err
		}
		if conclusion.Ambiguous {
			return writeOptionalAnswer(ctx, tx, conclusion.IntegrationID, update, false)
		}
		return writeProviderAnswer(ctx, tx, conclusion.IntegrationID, update)
	})
	if err == nil && accepted {
		return domain.ErrSendAlreadyAccepted
	}
	return err
}

// broadcastLetsLeave reports whether an email can still leave as far as its broadcast is concerned. One
// that comes from no broadcast can.
func broadcastLetsLeave(ctx context.Context, tx *sql.Tx, request domain.SendRequest) (bool, error) {
	if request.Source != domain.SendSourceBroadcast {
		return true, nil
	}
	var sends bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM broadcasts WHERE id = $1 AND status = 'processing' AND resume_seq = $2 AND deleted_at IS NULL)`,
		request.SourceID, request.ResumeSeq).Scan(&sends)
	if err != nil {
		return false, fmt.Errorf("failed to read the broadcast: %w", err)
	}
	return sends, nil
}

// concludeClaim writes the end of an attempt whose email was not taken. One that would be tried again
// ends here when its contact was deleted meanwhile: its request would keep the address.
func concludeClaim(ctx context.Context, tx *sql.Tx, claim domain.SendClaim, held heldRequest, conclusion domain.SendConclusion) error {
	if conclusion.Status == "" && held.contactGone(claim) {
		conclusion = domain.SendConclusion{
			Status: domain.MessageStatusSkipped, Cause: domain.NotSentCauseContactDeleted, EraseContent: true, IntegrationID: conclusion.IntegrationID, Ambiguous: conclusion.Ambiguous,
		}
	}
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
			defer_reason = $3, attempts = GREATEST(attempts - $4, 0), pinned_integration_id = COALESCE(pinned_integration_id, $5),
			chain_link_index = COALESCE($6, chain_link_index)
		WHERE id = $1`, requestID, interval(conclusion.RetryIn), orNull(string(conclusion.DeferReason)), given, pinned, conclusion.ChainPlace)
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
	return tellNews(ctx, tx, sendNews{
		messageID: requestID, contactID: contactID, event: string(conclusion.Status), cause: conclusion.Cause, round: ":" + token, webhooks: true,
	})
}

// acceptedEmail is an email that a provider took. Its contact and its history are locked.
type acceptedEmail struct {
	messageID    string
	contactID    string
	contactKnown bool
	// status is the one its history had.
	status sql.NullString
	// answer holds the identifiers of the email at its provider.
	answer domain.SendConclusion
	// token is the claim of the attempt that sent it, or "" when a return tells it.
	token string
	// at is when the email had left at the latest, or zero for now.
	at time.Time
	// identified tells that its history misses no identifier that answer has.
	identified bool
}

// recordAcceptance records an email as sent, once, whatever became of it here: one recorded as
// failed or expired is a sent one again. A request that another attempt holds stays: that attempt
// finds the acceptance, and deletes it. It reports whether the attempt still held its request: it
// did not when it learns late that the email was taken, nor when it records the same answer again.
//
// What a return tells of the identifiers never replaces what is known, nor does an attempt whose
// email is already recorded as sent.
func recordAcceptance(ctx context.Context, tx *sql.Tx, email acceptedEmail) (held bool, err error) {
	if _, err := tx.ExecContext(ctx, `SELECT 1 FROM send_requests WHERE id = $1 FOR UPDATE`, email.messageID); err != nil {
		return false, fmt.Errorf("failed to lock the request: %w", err)
	}
	integration, provider, header := orNull(email.answer.IntegrationID), orNull(email.answer.ProviderMessageID), orNull(email.answer.SMTPMessageID)
	switch {
	case email.status.Valid && domain.MessageStatus(email.status.String) != domain.MessageStatusSent:
		identifiers := `integration_id = COALESCE($2, integration_id), provider_message_id = COALESCE($3, provider_message_id), smtp_message_id = COALESCE($4, smtp_message_id)`
		if email.token == "" {
			identifiers = `integration_id = COALESCE(integration_id, $2), provider_message_id = COALESCE(provider_message_id, $3), smtp_message_id = COALESCE(smtp_message_id, $4)`
		}
		if _, err := tx.ExecContext(ctx, `UPDATE message_history
			SET status = 'sent', sent_at = LEAST($5::timestamptz, clock_timestamp()), cause = NULL, failed_at = NULL, status_info = NULL, updated_at = clock_timestamp(),
				`+identifiers+` WHERE id = $1`, email.messageID, integration, provider, header, sql.NullTime{Time: email.at, Valid: !email.at.IsZero()}); err != nil {
			return false, fmt.Errorf("failed to record the email as sent: %w", err)
		}
		if email.contactKnown {
			if err := tellNews(ctx, tx, sendNews{
				messageID: email.messageID, contactID: email.contactID, event: string(domain.MessageStatusSent), timeline: true, webhooks: true,
			}); err != nil {
				return false, err
			}
		}
	case !email.identified:
		if _, err := tx.ExecContext(ctx, `UPDATE message_history
			SET integration_id = COALESCE(integration_id, $2), provider_message_id = COALESCE(provider_message_id, $3), smtp_message_id = COALESCE(smtp_message_id, $4)
			WHERE id = $1 AND status = 'sent'`, email.messageID, integration, provider, header); err != nil {
			return false, fmt.Errorf("failed to identify the email: %w", err)
		}
	}

	err = tx.QueryRowContext(ctx, `DELETE FROM send_requests
		WHERE id = $1 AND (status <> 'claimed' OR claim_token = $2 OR lease_until <= clock_timestamp())
		RETURNING COALESCE(status = 'claimed' AND claim_token = $2 AND lease_until > clock_timestamp(), false)`, email.messageID, orNull(email.token)).Scan(&held)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("failed to delete the request: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM send_request_inputs i
		WHERE i.request_id = $1 AND NOT EXISTS (SELECT 1 FROM send_requests q WHERE q.id = i.request_id)`, email.messageID); err != nil {
		return false, fmt.Errorf("failed to delete the inputs: %w", err)
	}
	return held, nil
}

// concludeAccepted writes the end of an attempt whose email was taken, then what it says about its
// integration.
func (r *SendingRepository) concludeAccepted(ctx context.Context, workspaceID string, claim domain.SendClaim, conclusion domain.SendConclusion, update domain.IntegrationUpdate) error {
	return r.inTx(ctx, workspaceID, true, func(tx *sql.Tx) error {
		contact, err := lockSendContact(ctx, tx, claim.Request.ContactID)
		if err != nil {
			return err
		}
		status, err := lockSendTrace(ctx, tx, claim.Request.ID)
		if err != nil {
			return err
		}
		held, err := recordAcceptance(ctx, tx, acceptedEmail{
			messageID: claim.Request.ID, contactID: claim.Request.ContactID, contactKnown: contact.Valid, status: status, answer: conclusion, token: claim.Request.ClaimToken,
		})
		if err != nil || !held {
			return err
		}
		return writeOptionalAnswer(ctx, tx, conclusion.IntegrationID, update, true)
	})
}
