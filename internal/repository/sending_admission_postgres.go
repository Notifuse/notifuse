package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/lib/pq"

	"github.com/Notifuse/notifuse/internal/database/schema"
	"github.com/Notifuse/notifuse/internal/domain"
)

// sendingEngineVersion is the version of the sending engine this code is. A workspace that
// accepts another one is left alone.
const sendingEngineVersion = 1

// SendingRepository stores the emails of the sending engine.
//
// Its transactions lock the rows in the same order everywhere: contacts, broadcasts,
// broadcast_recipients, message_history, send_requests, address_states, contact_automations, outbox,
// then what an effect writes. A condition on the time is read with
// clock_timestamp() in a statement that follows the one that locks: in the same statement, the
// time could be the one before the wait. A statement that looks for rows and never waits uses
// statement_timestamp() instead: an index cannot be searched with clock_timestamp().
type SendingRepository struct {
	workspaceRepo domain.WorkspaceRepository
	contacts      *contactRepository
	// newsWaits is told the workspace where something was written that nobody heard of yet, or nil.
	newsWaits func(workspaceID string)
}

// NewSendingRepository returns a SendingRepository.
func NewSendingRepository(workspaceRepo domain.WorkspaceRepository) *SendingRepository {
	return &SendingRepository{workspaceRepo: workspaceRepo, contacts: &contactRepository{workspaceRepo: workspaceRepo}}
}

// OnNews sets what is told that the timeline and the webhooks of a workspace have something to say which no
// attempt wrote: an event of a provider, an open, a click, what someone wants of the lists, or a test. It is
// set before the first of them.
func (r *SendingRepository) OnNews(newsWaits func(workspaceID string)) { r.newsWaits = newsWaits }

func (r *SendingRepository) tellNewsWaits(workspaceID string) {
	if r.newsWaits != nil {
		r.newsWaits(workspaceID)
	}
}

// sendingRows is a transaction or a connection.
type sendingRows interface {
	ExecContext(ctx context.Context, query string, args ...interface{}) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...interface{}) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...interface{}) *sql.Row
}

// sendingPool is the connections of a workspace, or one of them held for several transactions.
type sendingPool interface {
	sendingRows
	BeginTx(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, error)
}

// heldConnectionKey is where a context keeps the connection of HoldConnection.
type heldConnectionKey struct{}

type heldConnection struct {
	workspaceID string
	conn        *sql.Conn
}

// HoldConnection waits for a connection of the workspace and keeps it until release. What is done
// with a context that hold returns uses it, and does not wait among everything else that wants one.
func (r *SendingRepository) HoldConnection(ctx context.Context, workspaceID string) (hold func(context.Context) context.Context, release func(), err error) {
	db, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to get workspace connection: %w", err)
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to hold a connection: %w", err)
	}
	held := heldConnection{workspaceID: workspaceID, conn: conn}
	return func(ctx context.Context) context.Context { return context.WithValue(ctx, heldConnectionKey{}, held) },
		func() { _ = conn.Close() }, nil
}

func (r *SendingRepository) connection(ctx context.Context, workspaceID string) (sendingPool, error) {
	if held, ok := ctx.Value(heldConnectionKey{}).(heldConnection); ok && held.workspaceID == workspaceID {
		return held.conn, nil
	}
	db, err := r.workspaceRepo.GetConnection(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to get workspace connection: %w", err)
	}
	return db, nil
}

// inTx runs fn in a transaction of the workspace, once the engine is allowed to work there.
// finishing is for the end of an attempt under way, the only thing still written once the upgrade of
// the workspace was announced: its provider may have the email. Nothing is once the upgrade started.
func (r *SendingRepository) inTx(ctx context.Context, workspaceID string, finishing bool, fn func(tx *sql.Tx) error) error {
	return r.inBoundedTx(ctx, workspaceID, finishing, 0, fn)
}

// inBoundedTx is inTx for a transaction that waits at most lockWait for each lock, when it is set.
func (r *SendingRepository) inBoundedTx(ctx context.Context, workspaceID string, finishing bool, lockWait time.Duration, fn func(tx *sql.Tx) error) error {
	db, err := r.connection(ctx, workspaceID)
	if err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("failed to begin transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if err := enterEngine(ctx, tx, finishing, lockWait); err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit transaction: %w", err)
	}
	return nil
}

// enterEngine is the first read of a transaction that writes in a workspace, and refuses it during an upgrade.
// A plain SELECT is enough: the upgrade locks the whole table to change this row, which waits for every
// transaction that read it.
func enterEngine(ctx context.Context, tx *sql.Tx, finishing bool, lockWait time.Duration) error {
	var version int
	var status domain.EngineMigrationStatus
	query := `SELECT active_version, migration_status FROM engine_state WHERE id = 1`
	if lockWait > 0 {
		query = fmt.Sprintf(`SELECT active_version, migration_status FROM engine_state, set_config('lock_timeout', '%dms', true) WHERE id = 1`, lockWait.Milliseconds())
	}
	if err := tx.QueryRowContext(ctx, query).Scan(&version, &status); err != nil {
		return fmt.Errorf("failed to read the state of the sending engine: %w", err)
	}
	if version != sendingEngineVersion || !letsWrite(status, finishing) {
		return domain.ErrSendingDraining
	}
	return nil
}

// letsWrite reports whether a transaction may write in a workspace, from where its upgrade is.
func letsWrite(status domain.EngineMigrationStatus, finishing bool) bool {
	switch status {
	case domain.EngineMigrationStatusReady:
		return true
	case domain.EngineMigrationStatusDraining:
		return finishing
	}
	return false
}

// orNull stores an empty text as NULL.
func orNull(text string) sql.NullString {
	return sql.NullString{String: text, Valid: text != ""}
}

// interval is a duration for an interval parameter.
func interval(d time.Duration) string {
	return fmt.Sprintf("%d microseconds", d.Microseconds())
}

// PreviewContact reads the contact an email will be sent to, as an upsert would leave it.
func (r *SendingRepository) PreviewContact(ctx context.Context, workspaceID string, contact *domain.Contact, emailOnly bool) (domain.SendContactPreview, error) {
	var preview domain.SendContactPreview
	given := cloneContact(contact)
	if emailOnly {
		given = &domain.Contact{Email: contact.Email}
	}
	lookup, err := r.lookupOutsideTx(ctx, workspaceID, given)
	if err != nil {
		return preview, err
	}
	preview.Lookup = lookup
	resolved, err := domain.ResolveContactUpsert(lookup, true)
	if err != nil {
		return preview, nil // the caller resolves the lookup too, and gives the reason
	}

	now := time.Now().UTC()
	if resolved.Action == domain.ContactUpsertCreate {
		if given.CreatedAt.IsZero() {
			given.CreatedAt = now
		}
		if given.UpdatedAt.IsZero() {
			given.UpdatedAt = now
		}
		preview.Contact = given
		return preview, nil
	}

	stored, err := r.contacts.GetContactByID(ctx, workspaceID, resolved.ContactID)
	if errors.Is(err, domain.ErrContactNotFound) {
		return preview, domain.ErrSendAdmissionRetry // deleted since the lookup
	}
	if err != nil {
		return preview, err
	}
	before := cloneContact(stored)
	if !emailOnly {
		stored.Merge(given)
		settleTrackingConsentUpdate(stored, before, given, now)
	}
	preview.Contact = stored
	return preview, nil
}

func (r *SendingRepository) lookupOutsideTx(ctx context.Context, workspaceID string, contact *domain.Contact) (domain.ContactUpsertLookup, error) {
	var none domain.ContactUpsertLookup
	db, err := r.connection(ctx, workspaceID)
	if err != nil {
		return none, err
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return none, fmt.Errorf("failed to begin transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	return lookupContactUpsert(ctx, tx, contact)
}

// externalIDStateSQL reads the emails that hold an external ID, other than $2. An email that
// was not sent frees its key; one of the previous engine, which has no status, keeps it, and so
// does one whose status is not known.
const externalIDStateSQL = `SELECT COALESCE(held.id, ''), COALESCE(held.status, ''),
	EXISTS (SELECT 1 FROM message_history WHERE external_id = $1 AND id <> $2 AND ambiguous_seen)
	FROM (SELECT 1) one LEFT JOIN LATERAL (SELECT id, status FROM message_history
		WHERE external_id = $1 AND id <> $2 AND (status IS NULL OR status NOT IN ('failed', 'expired', 'cancelled'))
		ORDER BY created_at DESC LIMIT 1) held ON true`

func externalIDState(ctx context.Context, rows sendingRows, externalID, exceptMessageID string) (domain.SendKeyState, error) {
	var state domain.SendKeyState
	err := rows.QueryRowContext(ctx, externalIDStateSQL, externalID, exceptMessageID).Scan(&state.MessageID, &state.Status, &state.Ambiguous)
	if err != nil {
		return state, fmt.Errorf("failed to look the external ID up: %w", err)
	}
	return state, nil
}

// ExternalIDState tells whether an email holds an external ID.
func (r *SendingRepository) ExternalIDState(ctx context.Context, workspaceID, externalID string) (domain.SendKeyState, error) {
	db, err := r.connection(ctx, workspaceID)
	if err != nil {
		return domain.SendKeyState{}, err
	}
	return externalIDState(ctx, db, externalID, "")
}

// countWaitingSQL stops at $1 rows. It reads the index the workers claim from.
const countWaitingSQL = `SELECT count(*) FROM (
	SELECT 1 FROM send_requests WHERE role = 'transactional' AND status IN ('queued', 'retry') LIMIT $1
) waiting`

func countWaiting(ctx context.Context, rows sendingRows, limit int) (int, error) {
	var waiting int
	if err := rows.QueryRowContext(ctx, countWaitingSQL, limit).Scan(&waiting); err != nil {
		return 0, fmt.Errorf("failed to count the waiting emails: %w", err)
	}
	return waiting, nil
}

// CountWaiting counts the direct emails that wait, up to limit.
func (r *SendingRepository) CountWaiting(ctx context.Context, workspaceID string, limit int) (int, error) {
	db, err := r.connection(ctx, workspaceID)
	if err != nil {
		return 0, err
	}
	return countWaiting(ctx, db, limit)
}

// NotificationSettings reads what a notification says of its emails.
func (r *SendingRepository) NotificationSettings(ctx context.Context, workspaceID, notificationID string) (domain.SendNotificationSettings, error) {
	var settings domain.SendNotificationSettings
	db, err := r.connection(ctx, workspaceID)
	if err != nil {
		return settings, err
	}
	var seconds sql.NullInt64
	err = db.QueryRowContext(ctx, `SELECT validity_duration, override_hard_bounce FROM transactional_notifications
		WHERE id = $1 AND deleted_at IS NULL`, notificationID).Scan(&seconds, &settings.OverrideHardBounce)
	if errors.Is(err, sql.ErrNoRows) {
		return settings, &domain.ErrNotFound{Entity: transactionalNotificationEntity, ID: notificationID}
	}
	if err != nil {
		return settings, fmt.Errorf("failed to read the notification settings: %w", err)
	}
	settings.Validity = time.Duration(seconds.Int64) * time.Second
	return settings, nil
}

// insertSendTraceSQL writes the history of an email still to be sent. The insert waits for a
// concurrent one of the same external ID, and writes nothing when that one stays.
const insertSendTraceSQL = `INSERT INTO message_history (
		id, external_id, contact_email, contact_id, automation_id, transactional_notification_id, list_id, template_id, template_version,
		channel, message_data, channel_options, attachments, status, delivery_state, source_kind, created_at, updated_at
	) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, 'email', '{}'::jsonb, $10::jsonb, $11::jsonb, 'pending', 'none', $12, clock_timestamp(), clock_timestamp())
	ON CONFLICT (external_id) WHERE status = 'pending' DO NOTHING`

// insertSendRequestSQL writes a request, whose time starts now.
const insertSendRequestSQL = `INSERT INTO send_requests (
		id, source_kind, source_id, role, commercial, priority, contact_id, contact_email, list_id, contact_automation_id,
		template_id, template_version, status, eligible_at, expires_at, created_at, max_attempts,
		forced_integration_id, pinned_integration_id, override_hard_bounce
	) SELECT $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, 'queued', now.at, now.at + $13::interval, now.at, $14, $15, $16, $17
	FROM (SELECT clock_timestamp() AS at) now`

func insertSendRequest(ctx context.Context, tx *sql.Tx, request domain.SendRequest, validity time.Duration) error {
	_, err := tx.ExecContext(ctx, insertSendRequestSQL,
		request.ID, request.Source, orNull(request.SourceID), request.Role, request.Commercial, request.Priority,
		orNull(request.ContactID), request.ContactEmail, orNull(request.ListID), orNull(request.ContactAutomationID),
		orNull(request.TemplateID), sql.NullInt64{Int64: request.TemplateVersion, Valid: request.TemplateVersion != 0},
		interval(validity), request.MaxAttempts, orNull(request.ForcedIntegrationID), orNull(request.PinnedIntegrationID), request.OverrideHardBounce)
	if err != nil {
		return fmt.Errorf("failed to insert the send request: %w", err)
	}
	return nil
}

// errExternalIDHeld ends an admission whose external ID turned out to be held.
type errExternalIDHeld struct{ key domain.SendKeyState }

func (e *errExternalIDHeld) Error() string { return "an email already holds this external ID" }

// Admit writes the contact, the history, the request and the inputs of an email, in one
// transaction. A caller that loses against another one with the same external ID gets the
// email of that one, and has changed nothing: not even the contact.
func (r *SendingRepository) Admit(ctx context.Context, workspaceID string, admission domain.SendAdmission) (domain.DirectSendResult, error) {
	result := domain.DirectSendResult{MessageID: admission.Request.ID, Status: domain.MessageStatusPending}
	err := r.inTx(ctx, workspaceID, false, func(tx *sql.Tx) error {
		request := admission.Request
		var err error
		if request.ContactID, request.ContactEmail, err = admitContact(ctx, tx, admission); err != nil {
			return err
		}
		sendingAfterContact(ctx, request.ID)

		written, err := insertSendTrace(ctx, tx, admission, request)
		if err != nil {
			return err
		}
		if !written {
			return domain.ErrSendAdmissionRetry
		}
		if admission.ExternalID != nil {
			// In a statement of its own, to see an email sent while the insert waited.
			key, err := externalIDState(ctx, tx, *admission.ExternalID, request.ID)
			if err != nil {
				return err
			}
			if key.MessageID != "" {
				return &errExternalIDHeld{key: key}
			}
			result.PossibleDuplicate = key.Ambiguous
		}

		if err := insertSendRequest(ctx, tx, request, admission.Validity); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO send_request_inputs (request_id, encrypted_envelope, encrypted_template_data, encrypted_attachments, total_size_bytes)
			VALUES ($1, $2, $3, $4, $5)`,
			request.ID, admission.Inputs.Envelope, admission.Inputs.TemplateData, orNull(admission.Inputs.Attachments), admission.Inputs.Size())
		if err != nil {
			return fmt.Errorf("failed to insert the inputs: %w", err)
		}
		if admission.Journey != nil {
			if result.JourneyScheduledAt, err = advanceJourneyWithEmail(ctx, tx, *admission.Journey); err != nil {
				return err
			}
		}
		sendingBeforeAdmissionCommit(ctx, request.ID)
		return nil
	})

	var held *errExternalIDHeld
	switch {
	case err == nil:
		return result, nil
	case errors.As(err, &held):
		return domain.DirectSendResult{MessageID: held.key.MessageID, AlreadyKnown: true, Status: held.key.Status}, nil
	case errors.Is(err, domain.ErrContactUpsertRetry), contactDeadlock(err):
		return domain.DirectSendResult{}, fmt.Errorf("%w: %w", domain.ErrSendAdmissionRetry, err)
	}
	return domain.DirectSendResult{}, err
}

// admitContact writes the contact of an email, or locks the one its source read, and returns
// its id and address.
func admitContact(ctx context.Context, tx *sql.Tx, admission domain.SendAdmission) (id, email string, err error) {
	if !admission.ContactIsStored {
		// Each attempt starts from the request: the upsert writes in the contact it gets.
		contact := cloneContact(admission.Contact)
		var options []domain.ContactUpsertOption
		if admission.EmailOnly {
			options = append(options, domain.ContactUpsertEmailOnly())
		}
		if _, err := UpsertContactInTx(ctx, tx, contact, options...); err != nil {
			return "", "", fmt.Errorf("failed to upsert contact: %w", err)
		}
		return contact.ID, contact.Email, nil
	}
	stored, err := lockSendContact(ctx, tx, admission.Contact.ID)
	if err != nil {
		return "", "", err
	}
	if !stored.Valid {
		return "", "", domain.ErrContactNotFound
	}
	if !strings.EqualFold(stored.String, admission.Contact.Email) {
		return "", "", domain.ErrSendRecipientChanged
	}
	return admission.Contact.ID, stored.String, nil
}

// lockSendContact keeps a contact from being deleted or renamed until the transaction ends,
// and returns its address. There is none when the contact is gone.
func lockSendContact(ctx context.Context, tx *sql.Tx, contactID string) (sql.NullString, error) {
	var email sql.NullString
	if contactID == "" {
		return email, nil
	}
	err := tx.QueryRowContext(ctx, `SELECT email FROM contacts WHERE id = $1 FOR KEY SHARE`, contactID).Scan(&email)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return email, fmt.Errorf("failed to lock the contact: %w", err)
	}
	return email, nil
}

func insertSendTrace(ctx context.Context, tx *sql.Tx, admission domain.SendAdmission, request domain.SendRequest) (bool, error) {
	var notificationID, automationID, listID, externalID sql.NullString
	switch request.Source {
	case domain.SendSourceAutomation:
		automationID, listID = orNull(request.SourceID), orNull(request.ListID)
	case domain.SendSourceDoubleOptin:
	default:
		notificationID = orNull(request.SourceID)
	}
	if admission.ExternalID != nil {
		externalID = orNull(*admission.ExternalID)
	}
	options, err := jsonOrNull(admission.ChannelOptions, admission.ChannelOptions == nil)
	if err != nil {
		return false, err
	}
	attachments, err := jsonOrNull(admission.Attachments, len(admission.Attachments) == 0)
	if err != nil {
		return false, err
	}
	outcome, err := tx.ExecContext(ctx, insertSendTraceSQL,
		request.ID, externalID, request.ContactEmail, orNull(request.ContactID), automationID, notificationID, listID,
		orNull(request.TemplateID), sql.NullInt64{Int64: request.TemplateVersion, Valid: request.TemplateVersion != 0},
		options, attachments, request.Source)
	if err != nil {
		return false, fmt.Errorf("failed to insert the history of the email: %w", err)
	}
	written, err := outcome.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("failed to insert the history of the email: %w", err)
	}
	return written == 1, nil
}

func jsonOrNull(value interface{}, isNull bool) (sql.NullString, error) {
	if isNull {
		return sql.NullString{}, nil
	}
	text, err := json.Marshal(value)
	if err != nil {
		return sql.NullString{}, fmt.Errorf("failed to encode a history column: %w", err)
	}
	return sql.NullString{String: string(text), Valid: true}, nil
}

// advanceJourneyWithEmail moves a journey past the step whose email the same transaction
// writes, and returns the time written on it. Unlike the other writes of a journey, it also
// requires the claim to be running: refusing it undoes the email, so nothing is lost.
func advanceJourneyWithEmail(ctx context.Context, tx *sql.Tx, advance domain.JourneyAdvance) (*time.Time, error) {
	if _, err := tx.ExecContext(ctx, `SELECT 1 FROM contact_automations WHERE id = $1 FOR UPDATE`, advance.Next.ID); err != nil {
		return nil, fmt.Errorf("failed to lock the journey: %w", err)
	}
	written, scheduledAt, err := writeJourney(ctx, tx, advance.From, advance.Next, "AND scheduled_at > clock_timestamp()")
	if err != nil {
		return nil, err
	}
	if !written {
		return nil, domain.ErrJourneyMoved
	}
	if err := insertNodeExecution(ctx, tx, advance.Execution); err != nil {
		return nil, err
	}
	return scheduledAt, nil
}

// Relaunch makes a failed email wait again, once plan accepted what is stored.
func (r *SendingRepository) Relaunch(ctx context.Context, workspaceID, messageID string, waitingLimit int, plan func(domain.SendRelaunchState) (*domain.SendRequestPlan, error)) error {
	return r.inTx(ctx, workspaceID, false, func(tx *sql.Tx) error {
		var state domain.SendRelaunchState
		var contactID, contactEmail, externalID, status, integrationID sql.NullString

		// The contact is locked before the history, so its id is read first, without a lock.
		err := tx.QueryRowContext(ctx, `SELECT contact_id FROM message_history WHERE id = $1`, messageID).Scan(&contactID)
		if errors.Is(err, sql.ErrNoRows) {
			return domain.ErrMessageHistoryNotFound
		}
		if err != nil {
			return fmt.Errorf("failed to read the email: %w", err)
		}
		address, err := lockSendContact(ctx, tx, contactID.String)
		if err != nil {
			return err
		}
		err = tx.QueryRowContext(ctx, `SELECT contact_id, contact_email, external_id, status, ambiguous_seen, integration_id
			FROM message_history WHERE id = $1 FOR UPDATE`, messageID).
			Scan(&contactID, &contactEmail, &externalID, &status, &state.Ambiguous, &integrationID)
		if errors.Is(err, sql.ErrNoRows) {
			return domain.ErrMessageHistoryNotFound
		}
		if err != nil {
			return fmt.Errorf("failed to lock the email: %w", err)
		}
		state.IntegrationID = integrationID.String
		state.ContactGone = !contactID.Valid || !address.Valid
		state.AddressChanged = !state.ContactGone && !strings.EqualFold(address.String, contactEmail.String)
		// An email of the previous engine has no status: nothing here can send it again.
		state.Accepted = domain.MessageStatus(status.String) == domain.MessageStatusSent

		var envelope sql.NullString
		err = tx.QueryRowContext(ctx, `SELECT
				NOT EXISTS (SELECT 1 FROM send_requests WHERE id = $1),
				(SELECT i.encrypted_envelope FROM send_request_inputs i JOIN message_history m ON m.id = i.request_id
					WHERE i.request_id = $1 AND m.status = 'failed' AND m.failed_at > clock_timestamp() - $2::interval)`,
			messageID, interval(domain.SendInputsRetention)).Scan(&state.Concluded, &envelope)
		if err != nil {
			return fmt.Errorf("failed to read the inputs of the email: %w", err)
		}
		state.HasInputs, state.Envelope = envelope.Valid, envelope.String
		if state.Waiting, err = countWaiting(ctx, tx, waitingLimit); err != nil {
			return err
		}

		// The email takes its external ID back before the check that nobody else holds it. When
		// the plan refuses, the transaction undoes it.
		state.ExternalIDFree = true
		_, err = tx.ExecContext(ctx, `UPDATE message_history
			SET status = 'pending', failed_at = NULL, cause = NULL, status_info = NULL, updated_at = clock_timestamp(),
				integration_id = CASE WHEN ambiguous_seen THEN integration_id END
			WHERE id = $1 AND status = 'failed'`, messageID)
		var pqErr *pq.Error
		switch {
		case errors.As(err, &pqErr) && pqErr.Code == "23505" && pqErr.Constraint == schema.MessageHistoryPendingExternalIDIndexName:
			state.ExternalIDFree = false
			if _, planErr := plan(state); planErr != nil {
				return planErr
			}
			return fmt.Errorf("failed to relaunch the email: %w", err)
		case err != nil:
			return fmt.Errorf("failed to relaunch the email: %w", err)
		}
		if externalID.Valid {
			key, err := externalIDState(ctx, tx, externalID.String, messageID)
			if err != nil {
				return err
			}
			state.ExternalIDFree = key.MessageID == ""
		}

		planned, err := plan(state)
		if err != nil {
			return err
		}
		planned.Request.ContactID, planned.Request.ContactEmail = contactID.String, address.String
		sendingBeforeRelaunchInsert(ctx, messageID)
		return insertSendRequest(ctx, tx, planned.Request, planned.Validity)
	})
}
