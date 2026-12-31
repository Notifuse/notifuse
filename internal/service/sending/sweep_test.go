package sending

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

// Requirements: SEND-002, SEND-004, SEND-116, SEND-117.
func TestDecideSweepOverEveryStatus(t *testing.T) {
	now := time.Now()
	messages := []domain.MessageStatus{
		domain.MessageStatusPending, domain.MessageStatusSent, domain.MessageStatusFailed, domain.MessageStatusExpired,
		domain.MessageStatusSkipped, domain.MessageStatusCancelled, "", "unknown",
	}
	statuses := []domain.SendRequestStatus{
		domain.SendRequestStatusQueued, domain.SendRequestStatusClaimed, domain.SendRequestStatusRetry, domain.SendRequestStatusPaused, "", "unknown",
	}
	for _, message := range messages {
		for _, status := range statuses {
			for _, expired := range []bool{false, true} {
				for _, held := range []bool{false, true} {
					for _, last := range [][2]bool{{false, false}, {false, true}, {true, false}, {true, true}} {
						usedUp, stopped := last[0], last[1]
						state := domain.SendSweepState{Now: now, MessageStatus: message, Status: status, ExpiresAt: now.Add(time.Hour), LeaseUntil: now, Attempts: 1, MaxAttempts: 8, Stopped: stopped}
						if expired {
							state.ExpiresAt = now
						}
						if held {
							state.LeaseUntil = now.Add(time.Microsecond)
						}
						if usedUp {
							state.Attempts = 8
						}
						claimed := status == domain.SendRequestStatusClaimed
						waiting := status == domain.SendRequestStatusQueued || status == domain.SendRequestStatusRetry
						paused := status == domain.SendRequestStatusPaused

						var want domain.SendSweepVerdict
						switch {
						case !claimed && !waiting && !paused, claimed && held:
						case message != domain.MessageStatusPending:
							want.Delete = true
						case paused, stopped: // it waits for its broadcast
						case expired:
							want.Conclusion = &domain.SendConclusion{Status: domain.MessageStatusExpired, Cause: domain.NotSentCauseExpired}
						case claimed && usedUp:
							want.Conclusion = &domain.SendConclusion{Status: domain.MessageStatusFailed, Cause: domain.NotSentCauseMaxAttemptsExhausted}
						}
						assert.Equal(t, want, decideSweep(state), "message %q, request %q, expired %t, held %t, used up %t, stopped %t", message, status, expired, held, usedUp, stopped)
					}
				}
			}
		}
	}
}

func TestSweepAsksForAnotherBatchOnlyWhenOneWasFull(t *testing.T) {
	store := NewMockSweepStore(gomock.NewController(t))
	full := make([]string, sweepBatch)
	for i := range full {
		full[i] = fmt.Sprintf("m%d", i)
	}
	store.EXPECT().SweepCandidates(gomock.Any(), testWorkspace, sweepBatch).Return(full, nil)
	store.EXPECT().SweepRequest(gomock.Any(), testWorkspace, gomock.Any(), gomock.Any()).Return(nil).Times(len(full))
	again, err := NewSweep(store).Run(context.Background(), testWorkspace)
	require.NoError(t, err)
	assert.True(t, again)

	store.EXPECT().SweepCandidates(gomock.Any(), testWorkspace, sweepBatch).Return(full[1:], nil)
	store.EXPECT().SweepRequest(gomock.Any(), testWorkspace, gomock.Any(), gomock.Any()).Return(nil).Times(len(full) - 1)
	again, err = NewSweep(store).Run(context.Background(), testWorkspace)
	require.NoError(t, err)
	assert.False(t, again)
}

func TestSweepGoesOnAfterARequestThatFails(t *testing.T) {
	store := NewMockSweepStore(gomock.NewController(t))
	broken := errors.New("broken row")
	store.EXPECT().SweepCandidates(gomock.Any(), testWorkspace, gomock.Any()).Return([]string{"a", "b"}, nil)
	store.EXPECT().SweepRequest(gomock.Any(), testWorkspace, "a", gomock.Any()).Return(broken)
	store.EXPECT().SweepRequest(gomock.Any(), testWorkspace, "b", gomock.Any()).Return(nil)
	again, err := NewSweep(store).Run(context.Background(), testWorkspace)
	assert.ErrorIs(t, err, broken)
	assert.False(t, again)
}
