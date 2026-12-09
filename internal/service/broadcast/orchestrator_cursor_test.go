package broadcast_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service/broadcast"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A run resumes after the id of the last contact it processed. A task whose saved progress
// is not such an id sends nothing: starting again from the first contact would send the
// broadcast a second time to everyone already served. The mocks are strict: no recipient
// is fetched and no batch is sent.
func TestOrchestrator_Process_StopsOnACursorThatIsNotAContactID(t *testing.T) {
	cursors := map[string]domain.SendBroadcastState{
		"the address of the last recipient, saved before contacts had an id": {LastProcessedEmail: "b@example.com"},
		"a value that is not an id": {LastProcessedID: "b@example.com"},
		"a truncated id":            {LastProcessedID: "00000000-0000-4000-8000"},
	}
	phases := map[string]func(m *sendingStartedMocks, state *domain.SendBroadcastState){
		"single": func(m *sendingStartedMocks, state *domain.SendBroadcastState) {
			m.expectValidTemplate()
			m.broadcastRepo.EXPECT().GetBroadcast(gomock.Any(), "workspace-123", "broadcast-123").
				DoAndReturn(func(context.Context, string, string) (*domain.Broadcast, error) {
					return sendingStartedBroadcast("Autumn sale"), nil
				}).AnyTimes()
			state.Phase = "single"
		},
		"winner": func(m *sendingStartedMocks, state *domain.SendBroadcastState) {
			m.broadcastRepo.EXPECT().GetBroadcast(gomock.Any(), "workspace-123", "broadcast-123").
				DoAndReturn(func(context.Context, string, string) (*domain.Broadcast, error) {
					return abBroadcast(domain.BroadcastStatusWinnerSelected, stringPtr("template-B")), nil
				}).AnyTimes()
			m.templateRepo.EXPECT().GetTemplateByID(gomock.Any(), "workspace-123", "template-B", int64(0)).
				Return(abTemplate("template-B", "Variation B"), nil).AnyTimes()
			state.Phase = "test"
			state.TestPhaseCompleted = true
		},
	}

	for phaseName, prepare := range phases {
		for cursorName, cursor := range cursors {
			t.Run(phaseName+" phase: "+cursorName, func(t *testing.T) {
				m := newSendingStartedMocks(t)
				defer m.ctrl.Finish()
				m.expectConfiguredWorkspace()
				m.broadcastRepo.EXPECT().MarkBroadcastStarted(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return(nil).AnyTimes()
				m.taskRepo.EXPECT().SaveState(gomock.Any(), "workspace-123", "task-123", gomock.Any(), gomock.Any()).
					Return(nil).AnyTimes()

				state := cursor
				state.RecipientOffset = 2
				state.EnqueuedCount = 2
				prepare(m, &state)
				task := abTask(&state)

				allDone, err := m.orchestrator(nil).Process(context.Background(), task, time.Now().Add(30*time.Second))

				require.Error(t, err)
				assert.False(t, allDone)
				var broadcastErr *broadcast.BroadcastError
				require.True(t, errors.As(err, &broadcastErr), "got %v", err)
				assert.Equal(t, broadcast.ErrCodeTaskStateInvalid, broadcastErr.Code)
				assert.Equal(t, int64(2), task.State.SendBroadcast.RecipientOffset, "the progress is left as it was found")
			})
		}
	}
}
