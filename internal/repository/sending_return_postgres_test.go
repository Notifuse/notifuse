package repository

import (
	"context"
	"database/sql/driver"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

const (
	returnContactsText = `SELECT id, email, email = lower(btrim($2)) FROM contacts WHERE id = ANY($1::uuid[]) ORDER BY id FOR KEY SHARE`
	returnTraceText    = `FROM message_history WHERE id = $1 FOR UPDATE`
	returnReadyText    = `FROM engine_state, set_config('lock_timeout', '1000ms', true) WHERE id = 1`
	registerText       = `INSERT INTO provider_events (id) VALUES ($1) ON CONFLICT DO NOTHING RETURNING id`
	sendingTestHolder  = "00000000-0000-4000-8000-0000000000dd"
)

var (
	returnReady = read(returnReadyText, 1, "ready")
	// findContactStep finds the contact of an email, when no event is registered.
	findContactStep = read(`SELECT (SELECT contact_id FROM message_history WHERE id = $1)`, sendingTestContact, nil, sendingTestNow)
)

// registerStep registers an event, and finds the contact of its email and the holder of its address.
func registerStep(newEvent, newToken bool, holder interface{}) sqlStep {
	return read(registerText, newEvent, newToken, sendingTestContact, holder, sendingTestNow)
}

// returnedTrace is the history of an email sent to sendingTestContact.
type returnedTrace struct {
	contact, address, status, state     interface{}
	integration, list, sentFor          interface{}
	delivered, bounced, complained, old bool
	unsubscribed                        bool
}

func (r returnedTrace) step() sqlStep {
	or := func(value, usual interface{}) interface{} {
		if value == nil {
			return usual
		}
		return value
	}
	status := or(r.status, "sent")
	if r.old {
		status = nil
	}
	return read(returnTraceText, or(r.contact, sendingTestContact), or(r.address, "ada@example.test"), status, nil, true, r.state,
		or(r.integration, "tx"), nil, nil, r.delivered, r.bounced, r.complained, r.unsubscribed, r.list, or(r.sentFor, r.list), sendingTestNow)
}

// returnStarts are the steps of a return, up to the lock of the history included.
func returnStarts(trace returnedTrace) []sqlStep {
	return []sqlStep{
		returnReady, registerStep(true, true, nil),
		read(returnContactsText, sendingTestContact, "ada@example.test", true), trace.step(),
	}
}

func testReturn(kind domain.SendReturnKind) domain.SendReturn {
	return domain.SendReturn{
		Kind: kind, EventID: "00000000-0000-4000-8000-0000000000ee", IntegrationID: "tx", MessageID: "msg", Address: "ada@example.test", At: minutesAgo(5), Detail: "550 5.1.1",
	}
}

func testReply(kind domain.SendReturnKind) domain.SendReturn {
	event := testReturn(kind)
	event.Source, event.ReplyMessageID, event.Detail = domain.WebhookSourceMailgun, "reply@mail.test", ""
	return event
}

var (
	storedReplyStep = read(`WHERE integration_id = $1 AND message_id = $2 AND type IN ('reply', 'auto_reply')`, sendingTestNow)
	askForExitStep  = write(`'automation_id', NULLIF(m.automation_id, '')`)
	engagementStep  = write(`INSERT INTO contact_engagement (contact_id, last_engaged_at)`)
)

func applying(event domain.SendReturn, want domain.SendReturnOutcome) func(*SendingRepository) error {
	return func(repo *SendingRepository) error {
		outcome, err := repo.ApplyReturn(context.Background(), "ws", event)
		if err == nil && outcome != want {
			return errSendingTest
		}
		return err
	}
}

func TestApplyReturnWritesEachKindAtOnce(t *testing.T) {
	tell, address := write(`INSERT INTO outbox`), lockAddressStep(-1, -1)
	acceptance := []sqlStep{lockRequestStep, write(`SET status = 'sent', sent_at = LEAST($5::timestamptz, clock_timestamp())`), tell,
		read(`DELETE FROM send_requests`, false), write(`DELETE FROM send_request_inputs`)}
	kindOf := func(event domain.SendReturn, change func(*domain.SendReturn)) domain.SendReturn {
		change(&event)
		return event
	}
	complaint := with(returnStarts(returnedTrace{}))
	complaint[1] = registerStep(true, true, sendingTestHolder)
	complaint[2] = sqlStep{text: returnContactsText, rows: [][]driver.Value{
		{sendingTestContact, "ada@old.test", false}, {sendingTestHolder, "ada@example.test", true},
	}}

	for name, tt := range map[string]struct {
		event domain.SendReturn
		steps []sqlStep
	}{
		"delivered": {testReturn(domain.SendReturnKindDelivered), with(returnStarts(returnedTrace{}),
			write(`SET delivered_at = $3`), tell, address, read(afterDeliverText, 0, false, nil, nil))},
		"delivered twice, under two names": {testReturn(domain.SendReturnKindDelivered), with(returnStarts(returnedTrace{state: "delivered", delivered: true}),
			address, read(afterDeliverText, 0, false, nil, nil))},
		"delivered in the future": {kindOf(testReturn(domain.SendReturnKindDelivered), func(e *domain.SendReturn) { e.At = minutesAgo(-10) }),
			with(returnStarts(returnedTrace{}), write(`SET delivered_at = $3`), tell)},
		"hard bounce": {testReturn(domain.SendReturnKindHardBounce), with(returnStarts(returnedTrace{}),
			write(`SET bounced_at = $3`), tell, address, read(liftedAtText, nil).empty(), blockStep)},
		"complaint": {testReturn(domain.SendReturnKindComplaint), with(complaint,
			write(`SET complained_at = $3`), tell, address, read(liftedAtText, nil).empty(), blockStep)},
		"soft bounce": {testReturn(domain.SendReturnKindSoftBounce), with(returnStarts(returnedTrace{}),
			write(`SET delivery_state = $2`), address, countBounceStep, read(countedText, 1, sendingTestNow))},
		"soft bounce of a delivered email": {testReturn(domain.SendReturnKindSoftBounce), returnStarts(returnedTrace{state: "delivered", delivered: true})},
		"other bounce":                     {testReturn(domain.SendReturnKindOtherBounce), returnStarts(returnedTrace{})},
		"hard bounce of a copy": {kindOf(testReturn(domain.SendReturnKindHardBounce), func(e *domain.SendReturn) { e.Copy = true }),
			with(returnStarts(returnedTrace{}), address, read(liftedAtText, nil).empty(), blockStep)},
		"soft bounce of a copy of a delivered email": {kindOf(testReturn(domain.SendReturnKindSoftBounce), func(e *domain.SendReturn) { e.Copy = true }),
			with(returnStarts(returnedTrace{state: "delivered", delivered: true}), address, countBounceStep, read(countedText, 1, sendingTestNow))},
		"proof that a waiting email left": {testReturn(domain.SendReturnKindOtherBounce), with(returnStarts(returnedTrace{status: "pending"}), acceptance...)},
		"proof that a failed email left":  {testReturn(domain.SendReturnKindOtherBounce), with(returnStarts(returnedTrace{status: "failed"}), acceptance...)},
		"identifier missing": {kindOf(testReturn(domain.SendReturnKindOtherBounce), func(e *domain.SendReturn) { e.SMTPMessageID = "0100-abc" }),
			with(returnStarts(returnedTrace{}), lockRequestStep, write(`SET integration_id = COALESCE(integration_id, $2)`), acceptance[3], acceptance[4])},
		"reply":                                 {testReply(domain.SendReturnKindReply), with(returnStarts(returnedTrace{}), storedReplyStep.empty(), tell, askForExitStep, engagementStep)},
		"reply that the previous engine stored": {testReply(domain.SendReturnKindReply), with(returnStarts(returnedTrace{}), storedReplyStep, askForExitStep, engagementStep)},
		"reply without a Message-ID": {kindOf(testReply(domain.SendReturnKindReply), func(e *domain.SendReturn) { e.ReplyMessageID = "" }),
			with(returnStarts(returnedTrace{}), tell, askForExitStep, engagementStep)},
		"automatic reply": {testReply(domain.SendReturnKindAutoReply), with(returnStarts(returnedTrace{}), storedReplyStep.empty(), tell)},
		"automatic reply that the previous engine stored": {testReply(domain.SendReturnKindAutoReply), with(returnStarts(returnedTrace{}), storedReplyStep)},
		"email of the previous engine": {testReturn(domain.SendReturnKindDelivered), with(returnStarts(returnedTrace{old: true, complained: true}),
			write(`SET delivered_at = $3`), tell, address, read(afterDeliverText, 0, false, nil, nil))},
	} {
		t.Run(name, func(t *testing.T) {
			require.NoError(t, runSending(t, true, tt.steps, applying(tt.event, domain.SendReturnApplied)))
			for i, step := range tt.steps {
				failed := append(append([]sqlStep{}, tt.steps[:i]...), step.failing(errSendingTest))
				err := runSending(t, false, failed, applying(tt.event, domain.SendReturnApplied))
				assert.ErrorIs(t, err, errSendingTest, step.text)
				assert.ErrorIs(t, err, domain.ErrSendReturnRetry, step.text)
			}
		})
	}
}

func TestApplyReturnThatHasNothingToWrite(t *testing.T) {
	event := testReturn(domain.SendReturnKindDelivered)
	starts := returnStarts(returnedTrace{})
	registered := func(newEvent, newToken bool) []sqlStep {
		return []sqlStep{returnReady, registerStep(newEvent, newToken, nil)}
	}
	assert.NoError(t, runSending(t, true, registered(false, true), applying(event, domain.SendReturnKnown)))
	assert.NoError(t, runSending(t, true, registered(false, false), applying(event, domain.SendReturnKnown)), "sent again with its token")
	assert.ErrorIs(t, runSending(t, false, registered(true, false), applying(event, "")), domain.ErrSendReturnTokenReused)

	assert.NoError(t, runSending(t, true, returnStarts(returnedTrace{contact: "", address: erasedAddress}), applying(event, domain.SendReturnErased)))
	assert.NoError(t, runSending(t, true, with(starts[:3], returnedTrace{}.step().empty()), applying(event, domain.SendReturnErased)), "the email was deleted")

	gone := with(starts)
	gone[2] = gone[2].empty()
	for _, kind := range []domain.SendReturnKind{domain.SendReturnKindDelivered, domain.SendReturnKindHardBounce, domain.SendReturnKindSoftBounce, domain.SendReturnKindReply} {
		assert.NoError(t, runSending(t, true, gone, applying(testReturn(kind), domain.SendReturnErased)), "the contact was deleted, its history not erased yet: %s", kind)
	}

	draining := with(starts[:1])
	draining[0] = read(returnReadyText, 1, "draining")
	err := runSending(t, false, draining, applying(event, ""))
	assert.ErrorIs(t, err, domain.ErrSendReturnRetry)
	assert.ErrorIs(t, err, domain.ErrSendingDraining)
}

func TestApplyReturnStartsAgain(t *testing.T) {
	event := testReturn(domain.SendReturnKindComplaint)
	starts := []sqlStep{returnReady, registerStep(true, true, sendingTestHolder)}
	moved := with(starts, read(returnContactsText, sendingTestHolder, "ada@example.test", false))
	deadlock := with(starts, read(returnContactsText, nil).failing(&pq.Error{Code: "40P01", Message: "ada@example.test"}))
	other := with(starts, read(returnContactsText, sendingTestHolder, "ada@example.test", true), returnedTrace{contact: sendingTestHolder}.step())
	attempt := func(mock sqlmock.Sqlmock, steps []sqlStep, commits bool) {
		mock.ExpectBegin()
		for _, step := range steps {
			step.expect(mock)
		}
		if commits {
			mock.ExpectCommit()
		} else {
			mock.ExpectRollback()
		}
	}
	for name, first := range map[string][]sqlStep{"the holder moved": moved, "deadlock": deadlock, "another recipient": other} {
		t.Run(name, func(t *testing.T) {
			repo, mock := newSendingTestRepository(t)
			attempt(mock, first, false)
			attempt(mock, []sqlStep{returnReady, registerStep(false, true, nil)}, true)
			require.NoError(t, applying(event, domain.SendReturnKnown)(repo))
			require.NoError(t, mock.ExpectationsWereMet())

			for range returnAttempts {
				attempt(mock, first, false)
			}
			err := applying(event, "")(repo)
			assert.ErrorIs(t, err, domain.ErrSendReturnRetry)
			assert.NotContains(t, err.Error(), "ada@example.test")
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

// Requirements: SEND-124.
func TestReturnThatCannotBeApplied(t *testing.T) {
	steps := with(returnStarts(returnedTrace{}), write(`SET delivered_at = $3`).failing(&pq.Error{Code: "22001", Message: "ada@example.test"}))
	err := runSending(t, false, steps, applying(testReturn(domain.SendReturnKindDelivered), ""))
	require.Error(t, err)
	assert.NotErrorIs(t, err, domain.ErrSendReturnRetry)
	assert.Contains(t, err.Error(), "22001")
	assert.NotContains(t, err.Error(), "ada@example.test")
}

func TestReturnedEmailsAndKnownReturns(t *testing.T) {
	const emailsText, knownText = `FROM message_history LEFT JOIN lists l`, `SELECT id FROM provider_events WHERE id = ANY($1::uuid[])`
	run := func(step sqlStep, call func(*SendingRepository) error) error {
		repo, mock := newSendingTestRepository(t)
		step.expect(mock)
		err := call(repo)
		require.NoError(t, mock.ExpectationsWereMet())
		return err
	}
	var emails map[string]domain.SendReturnedEmail
	readEmails := func(repo *SendingRepository) (err error) {
		emails, err = repo.ReturnedEmails(context.Background(), "ws", []string{"m1", "m2"})
		return err
	}
	require.NoError(t, run(sqlStep{text: emailsText, rows: [][]driver.Value{{"m1", "ada@example.test", "news", "{bob@example.test,eve@example.test}"}, {"m2", "ada@example.test", "", "{}"}}}, readEmails))
	assert.Equal(t, []string{"bob@example.test", "eve@example.test"}, emails["m1"].Copies)
	assert.Equal(t, "news", emails["m1"].ListID)
	assert.Empty(t, emails["m2"].Copies)
	require.ErrorIs(t, run(read(emailsText, "m1").failing(assert.AnError), readEmails), assert.AnError)

	var known map[string]bool
	readKnown := func(repo *SendingRepository) (err error) {
		known, err = repo.KnownReturns(context.Background(), "ws", []string{"a", "b"})
		return err
	}
	require.NoError(t, run(read(knownText, "a"), readKnown))
	assert.Equal(t, map[string]bool{"a": true}, known)
	require.ErrorIs(t, run(read(knownText, "a").failing(assert.AnError), readKnown), assert.AnError)
}
