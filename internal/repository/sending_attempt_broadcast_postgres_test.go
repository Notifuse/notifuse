package repository

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

func broadcastTestClaim() domain.SendClaim {
	claim := sendingTestClaim()
	claim.Request.Source, claim.Request.SourceID, claim.Request.ContactAutomationID = domain.SendSourceBroadcast, "campaign", ""
	claim.Request.Commercial, claim.Request.ResumeSeq = true, 3
	return claim
}

func TestEmailOfABroadcastHasNoInputs(t *testing.T) {
	repo, mock := newSendingTestRepository(t)
	claim := broadcastTestClaim()
	claim.Request.ContactID = ""
	inputs, err := repo.LoadInputs(context.Background(), "ws", claim)
	require.NoError(t, err)
	assert.Empty(t, inputs)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestLastCheckOfABroadcastEmailReadsItsBroadcast(t *testing.T) {
	standing := read(`LEFT JOIN broadcasts b ON b.id = $4 AND b.deleted_at IS NULL`, "unsubscribed", "unsubscribed", "paused", 4, "removed_from_list")
	suppressions := read(`JOIN suppressions s ON s.address_hash`, "ada@example.test", "complaint")
	steps := with(heldSteps(), suppressions, standing, readStateStep,
		write(`template_id = COALESCE($8, template_id)`))
	var check domain.SendFinalCheck
	authorize := func(claim domain.SendClaim) func(*SendingRepository) error {
		return func(repo *SendingRepository) error {
			_, err := repo.Authorize(context.Background(), "ws", claim, nil, func(read domain.SendFinalCheck) domain.SendVerdict {
				check = read
				return domain.SendVerdict{Trace: &domain.SendTrace{TemplateID: "other"}}
			})
			return err
		}
	}
	requireAllOrNothing(t, steps, authorize(broadcastTestClaim()))
	assert.Equal(t, domain.BroadcastStatusPaused, check.BroadcastStatus)
	assert.Equal(t, 4, check.BroadcastResumeSeq)
	assert.Equal(t, domain.NotSentCauseRemovedFromList, check.OutsideAudience)
	assert.Equal(t, []domain.ContactListStatus{domain.ContactListStatusUnsubscribed, domain.ContactListStatusUnsubscribed}, []domain.ContactListStatus{check.ListStatus, check.KeptListStatus})

	gone := with(steps)
	gone[6] = read(standing.text, "active", "", "", 0, "")
	require.NoError(t, runSending(t, true, gone, authorize(broadcastTestClaim())))
	assert.Empty(t, check.BroadcastStatus, "a deleted broadcast does not send")
}

func TestConclusionThatDependsOnTheBroadcast(t *testing.T) {
	lets := read(`status = 'processing' AND resume_seq = $2 AND deleted_at IS NULL)`, true)
	outcome, request, effect := write(`WHERE id = $1 AND status = 'pending'`), write(`DELETE FROM send_requests`), write(`INSERT INTO outbox`)
	retry := write(`SET status = 'retry', claim_token = NULL`)
	held := heldSteps()
	withBroadcast := with(held[:2], append([]sqlStep{write(`SELECT 1 FROM broadcasts WHERE id = $1 FOR UPDATE`)}, held[2:]...)...)
	conclude := func(conclusion domain.SendConclusion) func(*SendingRepository) error {
		return func(repo *SendingRepository) error {
			return repo.Conclude(context.Background(), "ws", broadcastTestClaim(), conclusion, nil)
		}
	}
	content := conclude(domain.SendConclusion{Status: domain.MessageStatusFailed, Cause: domain.NotSentCauseBuildError, FromContent: true})
	requireAllOrNothing(t, with(held, lets, outcome, request, effect), content)
	requireAllOrNothing(t, with(held, read(lets.text, false), retry), content)

	pause := conclude(domain.SendConclusion{FreeAttempt: true, PauseBroadcast: domain.BroadcastPauseCauseDataFeedError})
	requireAllOrNothing(t, with(withBroadcast, lets, retry, pauseEmailsStep, write(`SET status = 'paused', paused_at`)), pause)
	requireAllOrNothing(t, with(withBroadcast, read(lets.text, false), retry), pause)
}

func TestSweepOfABroadcastEmailReadsItsBroadcast(t *testing.T) {
	now := time.Now().UTC()
	for name, tt := range map[string]struct {
		broadcast sqlStep
		stopped   bool
	}{
		"sends":   {read(`FROM broadcasts WHERE id = $1 FOR SHARE`, true), false},
		"stopped": {read(`FROM broadcasts WHERE id = $1 FOR SHARE`, false), true},
		"gone":    {read(`FROM broadcasts WHERE id = $1 FOR SHARE`, false).empty(), true},
	} {
		t.Run(name, func(t *testing.T) {
			steps := []sqlStep{engineReady(), read(`SELECT contact_id, CASE WHEN source_kind = 'broadcast' THEN source_id END`, sendingTestContact, "campaign"), lockContactStep, tt.broadcast,
				lockTraceStep, lockRequestStep, read(`SELECT clock_timestamp(), role, status, lease_until, expires_at, attempts, max_attempts FROM send_requests`, now, "marketing", "queued", nil, now, 2, 8)}
			requireAllOrNothing(t, steps, func(repo *SendingRepository) error {
				return repo.SweepRequest(context.Background(), "ws", "msg", func(state domain.SendSweepState) domain.SendSweepVerdict {
					assert.Equal(t, tt.stopped, state.Stopped)
					return domain.SendSweepVerdict{}
				})
			})
		})
	}
}
