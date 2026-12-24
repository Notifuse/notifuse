package queue

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const queuedContactID = "0190a1b2-0000-7000-8000-00000000000a"

// recipientCheckEntry returns the entry of jitGuardWorker as a broadcast email, queued for a
// contact or for an address that is not one.
func recipientCheckEntry(entry *domain.EmailQueueEntry, contactID *string) *domain.EmailQueueEntry {
	entry.SourceType = domain.EmailQueueSourceBroadcast
	entry.SourceID = "broadcast-1"
	entry.Payload.ContactAutomationID = nil
	entry.ContactID = contactID
	return entry
}

// An email queued for a contact is sent while that contact still holds the address, and the
// message recorded for it names the contact.
func TestEmailQueueWorker_ProcessEntry_SendsToAContactThatStillHoldsTheAddress(t *testing.T) {
	worker, mockQueueRepo, mockEmailService, mockMessageHistoryRepo, _, workspace, entry := jitGuardWorker(t)
	id := queuedContactID
	entry = recipientCheckEntry(entry, &id)

	gomock.InOrder(
		mockQueueRepo.EXPECT().CheckBeforeSend(gomock.Any(), workspace.ID, entry).Return(domain.SendCheckSend, nil),
		mockEmailService.EXPECT().SendEmail(gomock.Any(), gomock.Any(), true).Return(nil),
		mockQueueRepo.EXPECT().MarkAsSent(gomock.Any(), workspace.ID, entry.ID).Return(nil),
		mockMessageHistoryRepo.EXPECT().Upsert(gomock.Any(), workspace.ID, gomock.Any(), gomock.Any()).
			DoAndReturn(func(_ context.Context, _, _ string, message *domain.MessageHistory) error {
				require.NotNil(t, message.ContactID)
				assert.Equal(t, queuedContactID, *message.ContactID)
				assert.Equal(t, entry.ContactEmail, message.ContactEmail)
				return nil
			}),
	)

	processOne(worker, workspace, entry)
	assert.Zero(t, worker.DroppedForChangedRecipient())
}

// An email whose contact is gone or moved is not sent: the repository removed the entry, and
// the worker neither asks the provider nor records a message.
func TestEmailQueueWorker_ProcessEntry_DoesNotSendToAContactThatChanged(t *testing.T) {
	worker, mockQueueRepo, mockEmailService, mockMessageHistoryRepo, _, workspace, entry := jitGuardWorker(t)
	id := queuedContactID
	entry = recipientCheckEntry(entry, &id)

	mockQueueRepo.EXPECT().CheckBeforeSend(gomock.Any(), workspace.ID, entry).Return(domain.SendCheckRecipientChanged, nil)
	mockEmailService.EXPECT().SendEmail(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
	mockMessageHistoryRepo.EXPECT().Upsert(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
	mockQueueRepo.EXPECT().MarkAsSent(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
	mockQueueRepo.EXPECT().MarkAsFailed(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)

	processOne(worker, workspace, entry)
	assert.Equal(t, int64(1), worker.DroppedForChangedRecipient(), "an email dropped is counted")
}

// An email whose contact opted out, or whose entry is no longer the worker's, is not sent and
// nothing is recorded. Neither counts as a changed recipient.
func TestEmailQueueWorker_ProcessEntry_DoesNotSendWhatTheCheckStopped(t *testing.T) {
	for _, check := range []domain.SendCheck{domain.SendCheckOptedOut, domain.SendCheckGone, "", "unknown"} {
		t.Run(string(check), func(t *testing.T) {
			worker, mockQueueRepo, mockEmailService, mockMessageHistoryRepo, _, workspace, entry := jitGuardWorker(t)
			id := queuedContactID
			entry = recipientCheckEntry(entry, &id)

			mockQueueRepo.EXPECT().CheckBeforeSend(gomock.Any(), workspace.ID, entry).Return(check, nil)
			mockEmailService.EXPECT().SendEmail(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
			mockMessageHistoryRepo.EXPECT().Upsert(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
			mockQueueRepo.EXPECT().MarkAsSent(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
			mockQueueRepo.EXPECT().MarkAsFailed(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)

			processOne(worker, workspace, entry)
			assert.Zero(t, worker.DroppedForChangedRecipient())
		})
	}
}

// An entry that names no contact is sent as before, without a check: an entry queued for an
// address that is not a contact, or before entries named their contact.
func TestEmailQueueWorker_ProcessEntry_SendsAnEntryWithoutAContactUnchecked(t *testing.T) {
	worker, mockQueueRepo, mockEmailService, mockMessageHistoryRepo, _, workspace, entry := jitGuardWorker(t)
	entry = recipientCheckEntry(entry, nil)

	mockQueueRepo.EXPECT().CheckBeforeSend(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
	mockEmailService.EXPECT().SendEmail(gomock.Any(), gomock.Any(), true).Return(nil)
	mockQueueRepo.EXPECT().MarkAsSent(gomock.Any(), workspace.ID, entry.ID).Return(nil)
	mockMessageHistoryRepo.EXPECT().Upsert(gomock.Any(), workspace.ID, gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, _, _ string, message *domain.MessageHistory) error {
			assert.Nil(t, message.ContactID)
			return nil
		})

	processOne(worker, workspace, entry)
}

// A recipient that cannot be checked is not a reason to send: the entry goes back to the
// queue, and nothing is recorded since nothing was sent.
func TestEmailQueueWorker_ProcessEntry_RecipientCheckErrorFailsClosed(t *testing.T) {
	t.Run("retried later", func(t *testing.T) {
		worker, mockQueueRepo, mockEmailService, mockMessageHistoryRepo, _, workspace, entry := jitGuardWorker(t)
		id := queuedContactID
		entry = recipientCheckEntry(entry, &id)

		mockQueueRepo.EXPECT().CheckBeforeSend(gomock.Any(), workspace.ID, entry).Return(domain.SendCheck(""), errors.New("db down"))
		before := time.Now()
		mockQueueRepo.EXPECT().MarkAsFailed(gomock.Any(), workspace.ID, entry.ID, gomock.Any(), gomock.Any()).
			DoAndReturn(func(_ context.Context, _, _, reason string, nextRetry *time.Time) error {
				assert.Contains(t, reason, "failed to check the recipient before sending")
				assert.Contains(t, reason, "db down")
				require.NotNil(t, nextRetry)
				assert.True(t, nextRetry.After(before), "the entry is retried later")
				return nil
			})
		mockEmailService.EXPECT().SendEmail(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
		mockMessageHistoryRepo.EXPECT().Upsert(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)

		processOne(worker, workspace, entry)
		assert.Zero(t, worker.DroppedForChangedRecipient())
	})

	t.Run("on the last attempt the entry fails for good", func(t *testing.T) {
		worker, mockQueueRepo, mockEmailService, _, _, workspace, entry := jitGuardWorker(t)
		id := queuedContactID
		entry = recipientCheckEntry(entry, &id)
		entry.Attempts = entry.MaxAttempts - 1

		mockQueueRepo.EXPECT().CheckBeforeSend(gomock.Any(), workspace.ID, entry).Return(domain.SendCheck(""), errors.New("db down"))
		mockQueueRepo.EXPECT().MarkAsPermanentlyFailed(gomock.Any(), workspace.ID, entry.ID, gomock.Any()).Return(nil)
		mockQueueRepo.EXPECT().MarkAsFailed(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
		mockEmailService.EXPECT().SendEmail(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)

		processOne(worker, workspace, entry)
	})

	t.Run("a check cut by the stop leaves the row for the restart", func(t *testing.T) {
		worker, mockQueueRepo, mockEmailService, mockMessageHistoryRepo, _, workspace, entry := jitGuardWorker(t)
		id := queuedContactID
		entry = recipientCheckEntry(entry, &id)

		mockQueueRepo.EXPECT().CheckBeforeSend(gomock.Any(), workspace.ID, entry).
			DoAndReturn(func(context.Context, string, *domain.EmailQueueEntry) (domain.SendCheck, error) {
				worker.abortSends()
				return "", context.Canceled
			})
		mockQueueRepo.EXPECT().MarkAsFailed(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
		mockQueueRepo.EXPECT().MarkAsPermanentlyFailed(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
		mockEmailService.EXPECT().SendEmail(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
		mockMessageHistoryRepo.EXPECT().Upsert(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)

		processOne(worker, workspace, entry)
	})
}

// The recipient is checked before anything is recorded for this attempt: an automation email
// on a provider that sets its own Message-ID writes its message before the provider call,
// and an email dropped must leave none.
func TestEmailQueueWorker_ProcessEntry_ChecksTheRecipientBeforeTheJourneyAndTheHistory(t *testing.T) {
	worker, mockQueueRepo, mockEmailService, mockMessageHistoryRepo, mockAutomationRepo, workspace, entry := jitGuardWorker(t)
	id := queuedContactID
	entry.ContactID = &id

	mockQueueRepo.EXPECT().CheckBeforeSend(gomock.Any(), workspace.ID, entry).Return(domain.SendCheckRecipientChanged, nil)
	mockAutomationRepo.EXPECT().GetContactAutomation(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
	mockMessageHistoryRepo.EXPECT().Upsert(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
	mockEmailService.EXPECT().SendEmail(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)

	processOne(worker, workspace, entry)
}
