package repository

import (
	"context"
	"database/sql/driver"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

var (
	lockTraceStep   = read(`SELECT status FROM message_history WHERE id = $1 FOR UPDATE`, "pending")
	lockRequestStep = write(`SELECT 1 FROM send_requests WHERE id = $1 FOR UPDATE`)
	heldText        = `WHERE id = $1 AND status = 'claimed' AND claim_token = $2 AND lease_until > clock_timestamp()`
)

func sendingTestClaim() domain.SendClaim {
	return domain.SendClaim{IntegrationID: "mkt", Request: domain.SendRequest{
		ID: "msg", ContactID: sendingTestContact, ContactEmail: "ada@example.test", ClaimToken: "token",
		Role: domain.SendRoleMarketing, ListID: "news", ContactAutomationID: "journey",
	}}
}

// heldSteps lock a claim. The time and the claim are read in the last one, after the locks.
func heldSteps() []sqlStep {
	now := time.Now().UTC()
	return []sqlStep{engineReady(), lockContactStep, lockTraceStep, lockRequestStep, read(heldText, now, now.Add(time.Hour), now.Add(time.Minute))}
}

func with(steps []sqlStep, more ...sqlStep) []sqlStep {
	return append(append([]sqlStep{}, steps...), more...)
}

func claimRow(id string) []driver.Value {
	now := time.Now().UTC()
	return []driver.Value{id, "transactional", "order", "transactional", false, 2, sendingTestContact, "ada@example.test", "", "", "tpl", 3,
		"claimed", now, "token", now, 1, 8, "", "", false}
}

func TestClaimTakesDeadAttemptsFirst(t *testing.T) {
	died := sqlStep{text: `q.lease_until <= statement_timestamp()`, rows: [][]driver.Value{claimRow("died")}}
	due := sqlStep{text: `ORDER BY q.priority, q.eligible_at, q.created_at LIMIT $5`, rows: [][]driver.Value{claimRow("due")}}
	var claims []domain.SendClaim
	claim := func(limit int) func(*SendingRepository) error {
		return func(repo *SendingRepository) (err error) {
			claims, err = repo.Claim(context.Background(), "ws", domain.SendClaimQuery{Role: domain.SendRoleTransactional, IntegrationID: "tx", SendsRole: true, Limit: limit})
			return err
		}
	}
	requireAllOrNothing(t, []sqlStep{engineReady(), died, due}, claim(2))
	assert.Nil(t, claims, "a failed claim gives nothing to send")

	require.NoError(t, runSending(t, true, []sqlStep{engineReady(), died, due}, claim(2)))
	require.Len(t, claims, 2)
	assert.Equal(t, "died", claims[0].Request.ID)
	assert.Equal(t, "due", claims[1].Request.ID)
	assert.Equal(t, "tx", claims[0].IntegrationID)

	require.NoError(t, runSending(t, true, []sqlStep{engineReady(), died}, claim(1)), "no room left")
	assert.ErrorIs(t, runSending(t, false, []sqlStep{read(engineReady().text, 1, "draining")}, claim(1)), domain.ErrSendingDraining)

	requireAllOrNothing(t, []sqlStep{engineReady(), {text: `<> ALL($2)`, rows: [][]driver.Value{claimRow("lost")}}}, func(repo *SendingRepository) error {
		_, err := repo.ClaimWithoutIntegration(context.Background(), "ws", nil, 5)
		return err
	})
}

func TestAuthorizeReadsEverythingUnderLock(t *testing.T) {
	steps := with(heldSteps(),
		sqlStep{text: `JOIN suppressions s ON s.address_hash = contact_opt_out_hash(a.address) AND s.active`, rows: [][]driver.Value{
			{"ada@example.test", "hard_bounce"}, {"ada@example.test", "complaint"}, {"copy@example.test", "soft_bounce"},
		}},
		read(`SELECT status FROM contact_lists WHERE contact_id = $1 AND list_id = $2`, "active", "unsubscribed"),
		read(`o.kind = 'automation_exit_on_reply' AND o.done_at IS NULL AND ca.entered_at <= o.created_at`, "active", true),
		write(`SET smtp_message_id = $2, template_version = $3`),
	)
	var seen domain.SendFinalCheck
	requireAllOrNothing(t, steps, func(repo *SendingRepository) error {
		_, err := repo.Authorize(context.Background(), "ws", sendingTestClaim(), []string{"copy@example.test"}, func(check domain.SendFinalCheck) domain.SendVerdict {
			seen = check
			return domain.SendVerdict{Trace: &domain.SendTrace{SecretKey: "k"}}
		})
		return err
	})
	assert.Equal(t, map[string]domain.SendAddressState{
		"ada@example.test": {HardBounced: true, Complained: true}, "copy@example.test": {SoftBounceBlocked: true},
	}, seen.Addresses)
	assert.EqualValues(t, "active", seen.ListStatus)
	assert.EqualValues(t, "unsubscribed", seen.KeptListStatus)
	assert.True(t, seen.ReplyPending)
}

func TestAttemptThatNoLongerHoldsItsRequestWritesNothing(t *testing.T) {
	steps := heldSteps()
	lost := append(append([]sqlStep{}, steps[:4]...), steps[4].empty())
	for name, call := range map[string]func(*SendingRepository) error{
		"final check": func(repo *SendingRepository) error {
			_, err := repo.Authorize(context.Background(), "ws", sendingTestClaim(), nil, func(domain.SendFinalCheck) domain.SendVerdict {
				t.Error("nothing is left to decide")
				return domain.SendVerdict{}
			})
			return err
		},
		"conclusion": func(repo *SendingRepository) error {
			return repo.Conclude(context.Background(), "ws", sendingTestClaim(), domain.SendConclusion{Status: domain.MessageStatusFailed})
		},
	} {
		t.Run(name, func(t *testing.T) {
			assert.ErrorIs(t, runSending(t, false, lost, call), domain.ErrSendLeaseLost)

			// A provider is known to have taken the email: only its request goes.
			accepted := with(steps, write(`DELETE FROM send_requests WHERE id = $1`), write(`DELETE FROM send_request_inputs WHERE request_id = $1`))
			accepted[2] = read(lockTraceStep.text, "sent")
			assert.ErrorIs(t, runSending(t, true, accepted, call), domain.ErrSendAlreadyAccepted)
		})
	}
}

func TestAuthorizeOfAMissingRecipientReadsNothingMore(t *testing.T) {
	for name, tt := range map[string]struct {
		contact       sqlStep
		gone, changed bool
	}{
		"contact gone":    {contact: lockContactStep.empty(), gone: true},
		"address changed": {contact: read(lockContactStep.text, "other@example.test"), changed: true},
	} {
		t.Run(name, func(t *testing.T) {
			steps := with(heldSteps(), write(`UPDATE message_history SET status = $2::text`), write(`DELETE FROM send_requests`), write(`DELETE FROM send_request_inputs`))
			if tt.changed {
				steps = with(steps, write(`INSERT INTO outbox`))
			}
			steps[1] = tt.contact
			require.NoError(t, runSending(t, true, steps, func(repo *SendingRepository) error {
				verdict, err := repo.Authorize(context.Background(), "ws", sendingTestClaim(), nil, func(check domain.SendFinalCheck) domain.SendVerdict {
					assert.Equal(t, tt.gone, check.ContactGone)
					assert.Equal(t, tt.changed, check.AddressChanged)
					return domain.SendVerdict{Conclusion: &domain.SendConclusion{Status: domain.MessageStatusSkipped}}
				})
				assert.NotNil(t, verdict.Conclusion)
				return err
			}))
		})
	}
}

func TestConcludeWritesEachOutcomeAtOnce(t *testing.T) {
	outcome := write(`WHERE id = $1 AND status = 'pending'`)
	request, inputs, effect := write(`DELETE FROM send_requests`), write(`DELETE FROM send_request_inputs`), write(`INSERT INTO outbox`)
	for name, tt := range map[string]struct {
		conclusion domain.SendConclusion
		steps      []sqlStep
	}{
		"failed keeps its inputs": {domain.SendConclusion{Status: domain.MessageStatusFailed}, with(heldSteps(), outcome, request, effect)},
		"skipped":                 {domain.SendConclusion{Status: domain.MessageStatusSkipped}, with(heldSteps(), outcome, request, inputs, effect)},
		"erased": {domain.SendConclusion{Status: domain.MessageStatusSkipped, EraseContent: true},
			with(heldSteps(), outcome, write(`message_data = '{}'::jsonb, channel_options = NULL, attachments = NULL`), request, inputs, effect)},
		"tried again": {domain.SendConclusion{RetryIn: time.Minute}, with(heldSteps(), write(`SET status = 'retry', claim_token = NULL`))},
		"perhaps sent": {domain.SendConclusion{RetryIn: time.Minute, Ambiguous: true, IntegrationID: "mkt"},
			with(heldSteps(), write(`SET ambiguous_seen = true, integration_id = $2`), write(`SET status = 'retry', claim_token = NULL`))},
		"sent": {domain.SendConclusion{Status: domain.MessageStatusSent, IntegrationID: "mkt"}, []sqlStep{
			engineReady(), lockContactStep, lockTraceStep, lockRequestStep, write(`SET status = 'sent', sent_at = clock_timestamp()`), effect, effect,
			write(`AND (status <> 'claimed' OR claim_token = $2 OR lease_until <= clock_timestamp())`), inputs,
		}},
	} {
		t.Run(name, func(t *testing.T) {
			requireAllOrNothing(t, tt.steps, func(repo *SendingRepository) error {
				return repo.Conclude(context.Background(), "ws", sendingTestClaim(), tt.conclusion)
			})
			// An attempt under way ends even after the upgrade of the workspace was announced.
			draining := with(tt.steps)
			draining[0] = read(engineReady().text, 1, "draining")
			require.NoError(t, runSending(t, true, draining, func(repo *SendingRepository) error {
				return repo.Conclude(context.Background(), "ws", sendingTestClaim(), tt.conclusion)
			}))
		})
	}
}

func TestAcceptanceIsRecordedOnce(t *testing.T) {
	record := func(t *testing.T, found sqlStep, steps []sqlStep) error {
		repo, mock := newSendingTestRepository(t)
		found.expect(mock)
		if steps != nil {
			mock.ExpectBegin()
			for _, step := range steps {
				step.expect(mock)
			}
			mock.ExpectCommit()
		}
		err := repo.RecordAcceptance(context.Background(), "ws", "msg", domain.SendConclusion{Status: domain.MessageStatusSent})
		require.NoError(t, mock.ExpectationsWereMet())
		return err
	}
	found := read(`SELECT contact_id FROM message_history WHERE id = $1 AND status IS NOT NULL`, sendingTestContact)
	ends := []sqlStep{write(`DELETE FROM send_requests`), write(`DELETE FROM send_request_inputs`)}
	locks := func(status string) []sqlStep {
		return []sqlStep{engineReady(), lockContactStep, read(lockTraceStep.text, status), lockRequestStep}
	}
	sent, effect := write(`SET status = 'sent'`), write(`INSERT INTO outbox`)

	assert.NoError(t, record(t, found, with(with(locks("failed"), sent, effect, effect), ends...)), "a failed email is sent after all")
	assert.NoError(t, record(t, found, with(locks("sent"), ends...)), "told twice, written once")
	assert.ErrorIs(t, record(t, found.empty(), nil), domain.ErrMessageHistoryNotFound)
	assert.ErrorIs(t, record(t, found.failing(errSendingTest), nil), errSendingTest)

	gone := with(with(locks("pending"), sent), ends...)
	gone[1] = lockContactStep.empty()
	assert.NoError(t, record(t, found, gone), "nothing is told about a contact who is gone")
}

func TestReadsOfAnAttempt(t *testing.T) {
	ctx := context.Background()
	t.Run("the inputs, the contact gone", func(t *testing.T) {
		repo, mock := newSendingTestRepository(t)
		sealed := read(`FROM send_request_inputs WHERE request_id = $1`, "envelope", "data", nil)
		sealed.expect(mock)
		claim := sendingTestClaim()
		claim.Request.ContactID = ""
		inputs, err := repo.LoadInputs(ctx, "ws", claim)
		require.NoError(t, err)
		assert.Equal(t, domain.SendAttemptInputs{Sealed: domain.SealedSendInputs{Envelope: "envelope", TemplateData: "data"}}, inputs)

		sealed.empty().expect(mock)
		inputs, err = repo.LoadInputs(ctx, "ws", claim)
		require.NoError(t, err)
		assert.Empty(t, inputs)

		sealed.failing(errSendingTest).expect(mock)
		_, err = repo.LoadInputs(ctx, "ws", claim)
		assert.ErrorIs(t, err, errSendingTest)
	})
	t.Run("the next work", func(t *testing.T) {
		repo, mock := newSendingTestRepository(t)
		later := time.Now().UTC().Add(time.Hour)
		next := read(`WHERE role = 'transactional' AND status <> 'paused'`, nil, later)
		next.expect(mock)
		due, err := repo.NextDue(ctx, "ws", []domain.SendRole{domain.SendRoleMarketing})
		require.NoError(t, err)
		assert.Equal(t, domain.SendNextDue{General: &later}, due)
		next.failing(errSendingTest).expect(mock)
		_, err = repo.NextDue(ctx, "ws", nil)
		assert.ErrorIs(t, err, errSendingTest)
	})
}
