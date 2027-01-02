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
		"claimed", now, "token", now, 1, 8, "", "", false, 0, 0}
}

func TestClaimWithoutAnIntegration(t *testing.T) {
	requireAllOrNothing(t, []sqlStep{engineReady(), {text: `<> ALL($2)`, rows: [][]driver.Value{claimRow("lost")}}}, func(repo *SendingRepository) error {
		_, err := repo.ClaimWithoutIntegration(context.Background(), "ws", nil, []domain.SendRole{domain.SendRoleMarketing}, 5)
		return err
	})
}

func TestAuthorizeReadsEverythingUnderLock(t *testing.T) {
	steps := with(heldSteps(),
		sqlStep{text: `JOIN suppressions s ON s.address_hash = contact_opt_out_hash(a.address) AND s.active`, rows: [][]driver.Value{
			{"ada@example.test", "hard_bounce"}, {"ada@example.test", "complaint"}, {"copy@example.test", "soft_bounce"},
		}},
		read(`SELECT status FROM contact_lists WHERE contact_id = $1 AND list_id = $2`, "active", "unsubscribed"),
		read(`o.kind = 'automation_exit_on_reply' AND o.done_at IS NULL AND `+replyExitsSQL, "active", true),
		readStateStep,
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
	assert.Equal(t, 2, seen.Integration.Failures)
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
			return repo.Conclude(context.Background(), "ws", sendingTestClaim(), domain.SendConclusion{Status: domain.MessageStatusFailed}, nil)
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

// Requirements: SEND-022, SEND-105.
func TestConcludeWritesEachOutcomeAtOnce(t *testing.T) {
	// Too short for what an acceptance can do without, which cannot fail the rest.
	ctx, cancel := context.WithTimeout(context.Background(), optionalWritesMargin-time.Millisecond)
	defer cancel()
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
		"tried again":                   {domain.SendConclusion{RetryIn: time.Minute}, with(heldSteps(), write(`SET status = 'retry', claim_token = NULL`))},
		"tried by the next integration": {domain.SendConclusion{ChainPlace: new(int)}, with(heldSteps(), write(`chain_link_index = COALESCE($6, chain_link_index)`))},
		"perhaps sent": {domain.SendConclusion{RetryIn: time.Minute, Ambiguous: true, IntegrationID: "mkt"},
			with(heldSteps(), write(`SET ambiguous_seen = true, integration_id = $2`), write(`SET status = 'retry', claim_token = NULL`))},
		"sent": {domain.SendConclusion{Status: domain.MessageStatusSent, IntegrationID: "mkt"}, []sqlStep{
			engineReady(), lockContactStep, lockTraceStep, lockRequestStep, write(`SET status = 'sent', sent_at = LEAST($5::timestamptz, clock_timestamp())`), effect,
			read(`RETURNING COALESCE(status = 'claimed' AND claim_token = $2 AND lease_until > clock_timestamp(), false)`, true), inputs,
		}},
	} {
		t.Run(name, func(t *testing.T) {
			requireAllOrNothing(t, tt.steps, func(repo *SendingRepository) error {
				return repo.Conclude(ctx, "ws", sendingTestClaim(), tt.conclusion, nil)
			})
			// An attempt under way ends even after the upgrade of the workspace was announced.
			draining := with(tt.steps)
			draining[0] = read(engineReady().text, 1, "draining")
			conclude := func(repo *SendingRepository) error {
				return repo.Conclude(ctx, "ws", sendingTestClaim(), tt.conclusion, nil)
			}
			require.NoError(t, runSending(t, true, draining, conclude))
			assert.ErrorIs(t, runSending(t, false, []sqlStep{read(engineReady().text, 1, "migrating")}, conclude), domain.ErrSendingDraining, "nothing is written once it started")
		})
	}
}

func TestAttemptThatEndsAfterItsAcceptanceWasLearned(t *testing.T) {
	conclusion := domain.SendConclusion{Status: domain.MessageStatusSent, IntegrationID: "mkt", SMTPMessageID: "0100-abc"}
	steps := []sqlStep{
		engineReady(), lockContactStep, read(lockTraceStep.text, "sent"), lockRequestStep, write(`smtp_message_id = COALESCE(smtp_message_id, $4)`),
		read(`DELETE FROM send_requests`, false), write(`DELETE FROM send_request_inputs`),
	}
	requireAllOrNothing(t, steps, func(repo *SendingRepository) error {
		return repo.Conclude(context.Background(), "ws", sendingTestClaim(), conclusion, nil)
	})
	gone := []sqlStep{
		engineReady(), lockContactStep.empty(), lockTraceStep, lockRequestStep, write(`SET status = 'sent'`), read(`DELETE FROM send_requests`, false), write(`DELETE FROM send_request_inputs`),
	}
	assert.NoError(t, runSending(t, true, gone, func(repo *SendingRepository) error {
		return repo.Conclude(context.Background(), "ws", sendingTestClaim(), conclusion, nil)
	}), "nothing is told about a contact who is gone")
}

func TestAttemptOfADeletedContactEndsAndForgetsItsAddress(t *testing.T) {
	erased := with(heldSteps(), write(`WHERE id = $1 AND status = 'pending'`), write(`message_data = '{}'::jsonb, channel_options = NULL, attachments = NULL`),
		write(`DELETE FROM send_requests`), write(`DELETE FROM send_request_inputs`))
	erased[1] = lockContactStep.empty()
	conclude := func(conclusion domain.SendConclusion) func(*SendingRepository) error {
		return func(repo *SendingRepository) error {
			return repo.Conclude(context.Background(), "ws", sendingTestClaim(), conclusion, nil)
		}
	}
	requireAllOrNothing(t, erased, conclude(domain.SendConclusion{RetryIn: time.Minute}))
	failed := with(heldSteps(), write(`WHERE id = $1 AND status = 'pending'`), write(`DELETE FROM send_requests`), write(`DELETE FROM send_request_inputs`))
	failed[1] = lockContactStep.empty()
	requireAllOrNothing(t, failed, conclude(domain.SendConclusion{Status: domain.MessageStatusFailed, RefusedAddress: "Ada@example.test"}))
	requireAllOrNothing(t, with(erased, lockAddressStep(-1, -1), read(liftedAtText, nil).empty(), blockStep),
		conclude(domain.SendConclusion{RetryIn: time.Minute, RefusedAddress: "copy@example.test"}))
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
		next := read(`FROM send_requests q WHERE q.status <> 'paused'`, nil, later)
		next.expect(mock)
		due, err := repo.NextDue(ctx, "ws", domain.SendDueQuery{Known: []string{"tx"}})
		require.NoError(t, err)
		assert.Equal(t, domain.SendNextDue{General: &later}, due)
		next.failing(errSendingTest).expect(mock)
		_, err = repo.NextDue(ctx, "ws", domain.SendDueQuery{})
		assert.ErrorIs(t, err, errSendingTest)
	})
}
