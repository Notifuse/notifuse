package migrations

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/lib/pq"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service/sending"
	"github.com/Notifuse/notifuse/internal/service/sending/decision"
)

// v47EmailBatch is how many emails are read, encrypted and written at once.
const v47EmailBatch = 500

// v47ErasedAddress stands for the address of a contact who is gone, as the engine writes it.
const v47ErasedAddress = "DELETED_EMAIL"

// v47GivenUpSQL tells that the previous version had given up on the entry q.
const v47GivenUpSQL = `(q.status = 'failed' AND (q.next_retry_at IS NULL OR q.attempts >= q.max_attempts))`

// v47TriedSQL tells that a provider may have been asked to send the entry q. An entry put back in
// the queue has its attempt given back, and keeps its error.
const v47TriedSQL = `(q.status = 'processing' OR q.attempts > 0 OR q.last_error IS NOT NULL)`

// v47CollectEmailsSQL gathers the automation emails of the queue, with the journey each one belongs
// to: the one it names, the one whose step made it, or the only one that can have. One that is gone is
// not replaced by another. The steps have no index on the email they made, so they are read once, for
// every email.
const v47CollectEmailsSQL = `CREATE TEMPORARY TABLE v47_emails ON COMMIT DROP AS
	WITH steps AS (
		SELECT DISTINCT ON (e.output->>'message_id') e.output->>'message_id' AS message_id, e.contact_automation_id, e.node_id
		FROM automation_node_executions e
		WHERE e.output->>'message_id' IN (SELECT message_id FROM email_queue WHERE source_type = 'automation')
		ORDER BY e.output->>'message_id', e.entered_at
	)
	SELECT q.id, row_number() OVER (ORDER BY q.created_at, q.id) AS place, s.node_id,
		CASE WHEN q.payload->>'contact_automation_id' <> '' THEN named.id WHEN s.contact_automation_id IS NOT NULL THEN stepped.id
			WHEN alone.journeys = 1 THEN alone.id END AS journey_id
	FROM email_queue q
	LEFT JOIN steps s ON s.message_id = q.message_id
	LEFT JOIN contact_automations named ON named.id = q.payload->>'contact_automation_id' AND named.contact_id = q.contact_id
	LEFT JOIN contact_automations stepped ON stepped.id = s.contact_automation_id AND stepped.contact_id = q.contact_id
	LEFT JOIN LATERAL (
		SELECT count(*) AS journeys, min(ca.id) AS id FROM contact_automations ca
		WHERE named.id IS NULL AND stepped.id IS NULL
			AND ca.automation_id = q.source_id AND ca.contact_id = q.contact_id AND ca.entered_at <= q.created_at
	) alone ON true
	WHERE q.source_type = 'automation'`

// v47ReadEmailsSQL reads a batch of them. The HTML they carry stays where it is: the engine renders
// an email when it sends it. The oldest emails do not say their list: the refusals of the one their
// automation has hold for them too.
const v47ReadEmailsSQL = `SELECT q.message_id, q.source_id, COALESCE(a.name, ''), q.integration_id, q.template_id, q.contact_email,
		COALESCE(q.contact_id::text, ''), c.id IS NOT NULL, lower(c.email) IS NOT DISTINCT FROM lower(q.contact_email), COALESCE(e.journey_id, ''),
		COALESCE(NULLIF(q.payload->>'list_id', ''), a.list_id, ''), COALESCE(q.payload->>'from_address', ''), COALESCE(q.payload->>'template_version', ''),
		q.payload->'template_data'->'trigger_event',
		` + v47GivenUpSQL + `, ` + v47TriedSQL + `, q.attempts, COALESCE(q.last_error, ''),
		q.created_at, COALESCE(q.next_retry_at, clock_timestamp()), clock_timestamp(),
		m.delivered_at IS NOT NULL, m.bounced_at IS NOT NULL, m.complained_at IS NOT NULL, m.unsubscribed_at IS NOT NULL,
		m.opened_at IS NOT NULL, m.clicked_at IS NOT NULL, COALESCE(m.opens_tracked, false), COALESCE(m.clicks_tracked, false),
		EXISTS (SELECT 1 FROM inbound_webhook_events w WHERE w.message_id = q.message_id AND w.type IN ('delivered', 'bounce', 'complaint')),
		EXISTS (SELECT 1 FROM jsonb_array_elements(CASE jsonb_typeof(a.nodes) WHEN 'array' THEN a.nodes ELSE '[]'::jsonb END) n
			WHERE n->>'type' = 'email' AND n->'config'->>'integration_id' = q.integration_id
				AND CASE WHEN e.node_id IS NULL THEN n->'config'->>'template_id' = q.template_id ELSE n->>'id' = e.node_id END)
	FROM v47_emails e
	JOIN email_queue q ON q.id = e.id
	LEFT JOIN automations a ON a.id = q.source_id
	LEFT JOIN contacts c ON c.id = q.contact_id
	LEFT JOIN message_history m ON m.id = q.message_id
	WHERE e.place > $1 AND e.place <= $2
	ORDER BY e.place`

// v47Email is an automation email the previous version had not finished with.
type v47Email struct {
	messageID, automationID, automationName    string
	integrationID, templateID, address         string
	contactID, journeyID, listID, from         string
	templateVersion, lastError                 string
	trigger                                    []byte
	contactExists, sameAddress                 bool
	givenUp, tried                             bool
	attempts                                   int
	createdAt, retryAt, now                    time.Time
	delivered, bounced, complained             bool
	unsubscribed, opened, clicked              bool
	opensTracked, clicksTracked, told, imposed bool
}

// v47Fate is what becomes of an email.
type v47Fate struct {
	// sent tells that a provider took it: its history stays as it is.
	sent bool
	// status is that of its history, and cause why it is not sent.
	status domain.MessageStatus
	cause  domain.NotSentCause
}

// left reports whether what came back of an email proves that a provider took it.
func (e v47Email) left() bool {
	if e.told {
		return true
	}
	for _, clue := range []struct {
		seen bool
		clue decision.AcceptanceClue
	}{
		{e.delivered, decision.AcceptanceClue{Kind: domain.SendReturnKindDelivered}},
		{e.bounced, decision.AcceptanceClue{Kind: domain.SendReturnKindOtherBounce}},
		{e.complained, decision.AcceptanceClue{Kind: domain.SendReturnKindComplaint}},
		// The previous version recorded these on a history written just before the provider was
		// asked, so an email it never tried has none.
		{e.unsubscribed, decision.AcceptanceClue{Kind: domain.SendReturnKindUnsubscribe, Signed: e.tried}},
		{e.opened, decision.AcceptanceClue{Kind: domain.SendReturnKindOpen, Tracked: e.tried && e.opensTracked}},
		{e.clicked, decision.AcceptanceClue{Kind: domain.SendReturnKindClick, Tracked: e.tried && e.clicksTracked}},
	} {
		if clue.seen && decision.ProvesAcceptance(clue.clue) {
			return true
		}
	}
	return false
}

// fate decides what becomes of an email: the first rule that applies wins. integration is the one
// it was given to, or nil when it is gone.
func (e v47Email) fate(integration *domain.Integration) v47Fate {
	switch {
	case e.left():
		return v47Fate{sent: true}
	case e.givenUp:
		return v47Fate{status: domain.MessageStatusFailed, cause: domain.NotSentCauseMaxAttemptsExhausted}
	case !e.contactExists:
		return v47Fate{status: domain.MessageStatusSkipped, cause: domain.NotSentCauseContactDeleted}
	case !e.sameAddress:
		return v47Fate{status: domain.MessageStatusSkipped, cause: domain.NotSentCauseAddressChanged}
	case e.journeyID == "":
		// Given to the wrong journey, it could be sent although its user stopped the right one.
		return v47Fate{status: domain.MessageStatusSkipped, cause: domain.NotSentCauseAutomationExited}
	case e.listID == "":
		// An automation that sends has a list. Without one, nobody could tell whether the contact left it.
		return v47Fate{status: domain.MessageStatusSkipped, cause: domain.NotSentCauseListDeleted}
	case !e.now.Before(e.createdAt.Add(decision.Lifetime(domain.SendSourceAutomation, 0))):
		return v47Fate{status: domain.MessageStatusExpired, cause: domain.NotSentCauseExpired}
	case e.tried && integration == nil:
		return v47Fate{status: domain.MessageStatusFailed, cause: domain.NotSentCauseIntegrationDeleted}
	case e.tried && integration.EmailProvider.Kind.IsRetired():
		return v47Fate{status: domain.MessageStatusFailed, cause: domain.NotSentCauseProviderRetired}
	}
	return v47Fate{status: domain.MessageStatusPending}
}

// inputs is what the engine builds the email from.
func (e v47Email) inputs(integration *domain.Integration) *domain.SendInputs {
	inputs := &domain.SendInputs{Envelope: domain.SendEnvelope{
		Source: domain.SendSourceAutomation, SourceID: e.automationID, AutomationName: e.automationName,
		Role: domain.SendRoleMarketing, Commercial: true, Priority: 1,
		Validity: decision.Lifetime(domain.SendSourceAutomation, 0), MaxAttempts: decision.MaxAttempts(domain.SendSourceAutomation),
		ContactAutomationID: e.journeyID, TemplateID: e.templateID, ListID: e.listID, SenderEmail: e.from,
	}}
	if e.imposed {
		inputs.Envelope.ForcedIntegrationID = e.integrationID
	}
	if integration != nil {
		for _, sender := range integration.EmailProvider.Senders {
			if strings.EqualFold(sender.Email, e.from) {
				inputs.Envelope.SenderID = sender.ID
				break
			}
		}
	}
	var trigger map[string]interface{}
	if json.Unmarshal(e.trigger, &trigger) == nil && trigger != nil {
		inputs.Data = domain.MapOfAny{"trigger_event": trigger}
	}
	return inputs
}

// v47ConvertQueue moves the automation emails that wait to the engine, and gives a history to the
// emails that failed without one. The queue is dropped after it, so every row must be counted.
func v47ConvertQueue(ctx context.Context, db DBExecutor, secretKey string, workspace *domain.Workspace, summary *v47Summary) error {
	var rows, collected int64
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM email_queue`).Scan(&rows); err != nil {
		return fmt.Errorf("failed to count the queue: %w", err)
	}
	if err := v47Exec(ctx, db, "collect the automation emails", v47CollectEmailsSQL); err != nil {
		return err
	}
	if err := v47ExecAll(ctx, db, "index the automation emails", []string{`CREATE INDEX ON v47_emails(place)`, `ANALYZE v47_emails`}); err != nil {
		return err
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM v47_emails`).Scan(&collected); err != nil {
		return fmt.Errorf("failed to count the automation emails: %w", err)
	}
	for from := int64(0); from < collected; from += v47EmailBatch {
		emails, err := v47ReadEmails(ctx, db, from)
		if err != nil {
			return err
		}
		if err := v47WriteEmails(ctx, db, secretKey, workspace, emails, summary); err != nil {
			return err
		}
	}
	if err := v47FailBroadcastEmails(ctx, db, summary); err != nil {
		return err
	}
	counted := summary.emailsWaiting + summary.emailsAlreadySent + summary.emailsFailed + summary.emailsSkipped + summary.emailsExpired +
		summary.broadcastEmailsDropped + summary.broadcastEmailsClaimed
	if counted != rows {
		return fmt.Errorf("the queue holds %d emails and %d were converted", rows, counted)
	}
	return nil
}

func v47ReadEmails(ctx context.Context, db DBExecutor, from int64) ([]v47Email, error) {
	rows, err := db.QueryContext(ctx, v47ReadEmailsSQL, from, from+v47EmailBatch)
	if err != nil {
		return nil, fmt.Errorf("failed to read the automation emails: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var emails []v47Email
	for rows.Next() {
		var e v47Email
		if err := rows.Scan(&e.messageID, &e.automationID, &e.automationName, &e.integrationID, &e.templateID, &e.address,
			&e.contactID, &e.contactExists, &e.sameAddress, &e.journeyID, &e.listID, &e.from, &e.templateVersion, &e.trigger,
			&e.givenUp, &e.tried, &e.attempts, &e.lastError, &e.createdAt, &e.retryAt, &e.now,
			&e.delivered, &e.bounced, &e.complained, &e.unsubscribed, &e.opened, &e.clicked, &e.opensTracked, &e.clicksTracked,
			&e.told, &e.imposed); err != nil {
			return nil, fmt.Errorf("failed to read an automation email: %w", err)
		}
		emails = append(emails, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to read the automation emails: %w", err)
	}
	return emails, nil
}

// v47OthersEmailSQL tells that an email was not sent because its address is no longer that of its contact.
const v47OthersEmailSQL = `EXCLUDED.cause IN ('` + string(domain.NotSentCauseContactDeleted) + `', '` + string(domain.NotSentCauseAddressChanged) + `')`

// v47WriteTracesSQL writes the history of emails, or takes over the one the previous version wrote
// before it asked the provider: its sent_at proves nothing. What an email held goes when its contact is
// gone or has another address.
const v47WriteTracesSQL = `INSERT INTO message_history AS m (
		id, contact_email, contact_id, automation_id, list_id, template_id, template_version, channel, message_data,
		status, delivery_state, source_kind, cause, status_info, failed_at, integration_id, ambiguous_seen, created_at, updated_at
	) SELECT t.id, t.address, NULLIF(t.contact_id, '')::uuid, t.automation_id, NULLIF(t.list_id, ''), t.template_id, NULLIF(t.version, '')::integer,
		'email', '{}'::jsonb, t.status, 'none', 'automation', NULLIF(t.cause, ''), NULLIF(LEFT(t.detail, 255), ''),
		CASE t.status WHEN 'failed' THEN clock_timestamp() END, NULLIF(t.integration_id, ''), t.ambiguous, t.created_at, clock_timestamp()
	FROM unnest($1::text[], $2::text[], $3::text[], $4::text[], $5::text[], $6::text[], $7::text[], $8::text[], $9::text[], $10::text[], $11::text[],
		$12::boolean[], $13::timestamptz[])
		AS t(id, address, contact_id, automation_id, list_id, template_id, version, status, cause, detail, integration_id, ambiguous, created_at)
	ON CONFLICT (id) DO UPDATE SET status = EXCLUDED.status, delivery_state = 'none', source_kind = 'automation', cause = EXCLUDED.cause,
		status_info = COALESCE(EXCLUDED.status_info, CASE EXCLUDED.status WHEN 'failed' THEN m.status_info END),
		message_data = CASE WHEN ` + v47OthersEmailSQL + ` THEN '{}'::jsonb ELSE m.message_data END,
		clicked_links = CASE WHEN ` + v47OthersEmailSQL + ` THEN NULL ELSE m.clicked_links END,
		channel_options = CASE WHEN ` + v47OthersEmailSQL + ` THEN NULL ELSE m.channel_options END,
		attachments = CASE WHEN ` + v47OthersEmailSQL + ` THEN NULL ELSE m.attachments END,
		sent_at = NULL, failed_at = CASE EXCLUDED.status WHEN 'failed' THEN COALESCE(m.failed_at, EXCLUDED.failed_at) END,
		integration_id = EXCLUDED.integration_id, ambiguous_seen = EXCLUDED.ambiguous_seen, updated_at = EXCLUDED.updated_at`

const v47WriteRequestsSQL = `INSERT INTO send_requests (
		id, source_kind, source_id, role, commercial, priority, contact_id, contact_email, list_id, contact_automation_id,
		template_id, template_version, status, defer_reason, eligible_at, expires_at, created_at, attempts, max_attempts,
		forced_integration_id, pinned_integration_id
	) SELECT r.id, 'automation', r.automation_id, 'marketing', true, 1, r.contact_id::uuid, r.address, NULLIF(r.list_id, ''), r.journey_id,
		r.template_id, NULLIF(r.version, '')::integer, CASE WHEN r.pinned = '' THEN 'queued' ELSE 'retry' END,
		CASE WHEN r.pinned <> '' THEN '` + string(domain.DeferReasonAmbiguousRetry) + `' END,
		r.retry_at, r.created_at + $13::interval, r.created_at, r.attempts, $14, NULLIF(r.forced, ''), NULLIF(r.pinned, '')
	FROM unnest($1::text[], $2::text[], $3::text[], $4::text[], $5::text[], $6::text[], $7::text[], $8::text[], $9::text[], $10::text[],
		$11::timestamptz[], $12::timestamptz[], $15::integer[])
		AS r(id, automation_id, contact_id, address, list_id, journey_id, template_id, version, forced, pinned, retry_at, created_at, attempts)`

const v47WriteInputsSQL = `INSERT INTO send_request_inputs (request_id, encrypted_envelope, encrypted_template_data, total_size_bytes)
	SELECT i.id, i.envelope, i.data, i.size FROM unnest($1::text[], $2::text[], $3::text[], $4::integer[]) AS i(id, envelope, data, size)`

// v47Columns holds rows to write, column by column.
type v47Columns [][]string

func (c *v47Columns) add(values ...string) {
	if *c == nil {
		*c = make(v47Columns, len(values))
	}
	for i, value := range values {
		(*c)[i] = append((*c)[i], value)
	}
}

func (c v47Columns) args() []interface{} {
	args := make([]interface{}, len(c))
	for i := range c {
		args[i] = pq.Array(c[i])
	}
	return args
}

func v47WriteEmails(ctx context.Context, db DBExecutor, secretKey string, workspace *domain.Workspace, emails []v47Email, summary *v47Summary) error {
	var traces, requests, inputs v47Columns
	var ambiguous []bool
	var tracedAt, retryAt, createdAt []time.Time
	var attempts, sizes []int64
	for _, e := range emails {
		integration := workspace.GetIntegrationByID(e.integrationID)
		fate := e.fate(integration)
		if fate.sent {
			summary.emailsAlreadySent++
			continue
		}
		address, contactID, detail, tried := e.address, e.contactID, "", ""
		if !e.contactExists {
			address, contactID = v47ErasedAddress, ""
		} else if fate.status == domain.MessageStatusFailed {
			detail = e.lastError
		}
		// An attempt may have reached the provider without its answer: only that one may try again.
		if e.tried {
			tried = e.integrationID
		}
		traces.add(e.messageID, address, contactID, e.automationID, e.listID, e.templateID, e.templateVersion, string(fate.status), string(fate.cause), detail, tried)
		ambiguous, tracedAt = append(ambiguous, e.tried), append(tracedAt, e.createdAt)

		switch fate.status {
		case domain.MessageStatusFailed:
			summary.emailsFailed++
			continue
		case domain.MessageStatusSkipped:
			summary.emailsSkipped++
			continue
		case domain.MessageStatusExpired:
			summary.emailsExpired++
			continue
		}
		summary.emailsWaiting++
		content := e.inputs(integration)
		sealed, err := sending.SealInputs(content, e.messageID, secretKey)
		if err != nil {
			return fmt.Errorf("failed to encrypt an automation email: %w", err)
		}
		requests.add(e.messageID, e.automationID, e.contactID, e.address, e.listID, e.journeyID, e.templateID, e.templateVersion, content.Envelope.ForcedIntegrationID, tried)
		retryAt, createdAt, attempts = append(retryAt, e.retryAt), append(createdAt, e.createdAt), append(attempts, int64(e.attempts))
		inputs.add(e.messageID, sealed.Envelope, sealed.TemplateData)
		sizes = append(sizes, int64(sealed.Size()))
	}
	if len(traces) > 0 {
		args := append(traces.args(), pq.Array(ambiguous), pq.Array(v47Times(tracedAt)))
		if err := v47Exec(ctx, db, "write the history of the automation emails", v47WriteTracesSQL, args...); err != nil {
			return err
		}
	}
	if len(requests) == 0 {
		return nil
	}
	args := append(requests.args(), pq.Array(v47Times(retryAt)), pq.Array(v47Times(createdAt)),
		fmt.Sprintf("%d seconds", int64(decision.Lifetime(domain.SendSourceAutomation, 0).Seconds())),
		decision.MaxAttempts(domain.SendSourceAutomation), pq.Array(attempts))
	if err := v47Exec(ctx, db, "queue the automation emails", v47WriteRequestsSQL, args...); err != nil {
		return err
	}
	return v47Exec(ctx, db, "store what the automation emails are built from", v47WriteInputsSQL, append(inputs.args(), pq.Array(sizes))...)
}

// v47FailBroadcastEmails gives a history to the broadcast emails that failed without one. Those a
// server of the previous version was sending are counted apart: they may have left.
func v47FailBroadcastEmails(ctx context.Context, db DBExecutor, summary *v47Summary) error {
	var claimed sql.NullInt64
	if err := db.QueryRowContext(ctx, `SELECT count(*), count(*) FILTER (WHERE status = 'processing') FROM email_queue WHERE source_type <> 'automation'`).
		Scan(&summary.broadcastEmailsDropped, &claimed); err != nil {
		return fmt.Errorf("failed to count the emails of the broadcasts: %w", err)
	}
	summary.broadcastEmailsClaimed = claimed.Int64
	summary.broadcastEmailsDropped -= claimed.Int64
	return v47Exec(ctx, db, "write the history of the broadcast emails that failed", `INSERT INTO message_history (
			id, contact_email, contact_id, broadcast_id, list_id, template_id, template_version, channel, message_data,
			status, delivery_state, source_kind, cause, status_info, failed_at, integration_id, ambiguous_seen, created_at, updated_at
		) SELECT q.message_id, CASE WHEN c.id IS NULL THEN '`+v47ErasedAddress+`' ELSE q.contact_email END, c.id, q.source_id,
			NULLIF(q.payload->>'list_id', ''), q.template_id, (q.payload->>'template_version')::integer, 'email', '{}'::jsonb,
			'failed', 'none', 'broadcast', CASE WHEN `+v47TriedSQL+` THEN '`+string(domain.NotSentCauseMaxAttemptsExhausted)+`' END,
			CASE WHEN c.id IS NOT NULL THEN LEFT(q.last_error, 255) END, COALESCE(q.processed_at, q.updated_at),
			CASE WHEN `+v47TriedSQL+` THEN q.integration_id END, `+v47TriedSQL+`, q.created_at, clock_timestamp()
		FROM email_queue q LEFT JOIN contacts c ON c.id = q.contact_id
		WHERE q.source_type <> 'automation'
		ON CONFLICT (id) DO NOTHING`)
}
