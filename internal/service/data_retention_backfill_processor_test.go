package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	pkgmocks "github.com/Notifuse/notifuse/pkg/mocks"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newDataRetentionBackfillTest(t *testing.T) (*DataRetentionBackfillProcessor, *mocks.MockContactEngagementRepository, *mocks.MockTaskRepository) {
	t.Helper()
	ctrl := gomock.NewController(t)
	engagement := mocks.NewMockContactEngagementRepository(ctrl)
	taskRepo := mocks.NewMockTaskRepository(ctrl)
	log := pkgmocks.NewMockLogger(ctrl)
	log.EXPECT().WithField(gomock.Any(), gomock.Any()).Return(log).AnyTimes()
	log.EXPECT().Error(gomock.Any()).AnyTimes()
	return NewDataRetentionBackfillProcessor(engagement, taskRepo, log), engagement, taskRepo
}

func TestDataRetentionBackfillProcessor(t *testing.T) {
	ctx := context.Background()
	later := time.Now().Add(time.Minute)

	t.Run("handles its own task type only", func(t *testing.T) {
		p, _, _ := newDataRetentionBackfillTest(t)
		assert.True(t, p.CanProcess(domain.DataRetentionBackfillTaskType))
		assert.False(t, p.CanProcess(domain.WebAnalyticsBackfillTaskType))
	})

	t.Run("walks every batch, saves the cursor, then marks the workspace ready", func(t *testing.T) {
		p, engagement, taskRepo := newDataRetentionBackfillTest(t)
		task := &domain.Task{ID: "t1", WorkspaceID: "ws"}
		gomock.InOrder(
			engagement.EXPECT().BackfillBatch(ctx, "ws", "", dataRetentionBackfillBatch).Return("0190a1b2-0000-7000-8000-00000000000a", int64(2000), int64(300), nil),
			taskRepo.EXPECT().SaveState(ctx, "ws", "t1", gomock.Any(), gomock.Any()).Return(nil),
			engagement.EXPECT().BackfillBatch(ctx, "ws", "0190a1b2-0000-7000-8000-00000000000a", dataRetentionBackfillBatch).Return("0190a1b2-0000-7000-8000-00000000000c", int64(10), int64(1), nil),
			taskRepo.EXPECT().SaveState(ctx, "ws", "t1", gomock.Any(), gomock.Any()).Return(nil),
			engagement.EXPECT().BackfillBatch(ctx, "ws", "0190a1b2-0000-7000-8000-00000000000c", dataRetentionBackfillBatch).Return("", int64(0), int64(0), nil),
			engagement.EXPECT().CompleteBackfill(ctx, "ws").Return(nil),
		)
		done, err := p.Process(ctx, task, later)
		require.NoError(t, err)
		assert.True(t, done)
		state := task.State.DataRetentionBackfill
		assert.Equal(t, "0190a1b2-0000-7000-8000-00000000000c", state.AfterContactID)
		assert.Equal(t, int64(2010), state.Contacts)
		assert.Equal(t, int64(301), state.Engaged)
	})

	t.Run("resumes after the saved contact", func(t *testing.T) {
		p, engagement, _ := newDataRetentionBackfillTest(t)
		task := &domain.Task{ID: "t1", WorkspaceID: "ws", State: &domain.TaskState{
			DataRetentionBackfill: &domain.DataRetentionBackfillState{AfterContactID: "0190a1b2-0000-7000-8000-000000000009", Contacts: 5},
		}}
		engagement.EXPECT().BackfillBatch(ctx, "ws", "0190a1b2-0000-7000-8000-000000000009", dataRetentionBackfillBatch).Return("", int64(0), int64(0), nil)
		engagement.EXPECT().CompleteBackfill(ctx, "ws").Return(nil)
		done, err := p.Process(ctx, task, later)
		require.NoError(t, err)
		assert.True(t, done)
	})

	t.Run("stops before the budget is spent, without marking ready", func(t *testing.T) {
		p, _, taskRepo := newDataRetentionBackfillTest(t)
		task := &domain.Task{ID: "t1", WorkspaceID: "ws"}
		taskRepo.EXPECT().SaveState(ctx, "ws", "t1", gomock.Any(), gomock.Any()).Return(nil)
		done, err := p.Process(ctx, task, time.Now().Add(time.Second))
		require.NoError(t, err)
		assert.False(t, done)
	})

	t.Run("yields after a slice of work although the budget is far from spent", func(t *testing.T) {
		p, engagement, taskRepo := newDataRetentionBackfillTest(t)
		clock := time.Now()
		p.now = func() time.Time { return clock }
		task := &domain.Task{ID: "t1", WorkspaceID: "ws"}
		// Each batch takes 15 s on the fake clock: the first leaves the run under the slice,
		// the second takes it past, so the third is not started.
		gomock.InOrder(
			engagement.EXPECT().BackfillBatch(ctx, "ws", "", dataRetentionBackfillBatch).DoAndReturn(
				func(context.Context, string, string, int) (string, int64, int64, error) {
					clock = clock.Add(15 * time.Second)
					return "0190a1b2-0000-7000-8000-00000000000a", int64(1000), int64(10), nil
				}),
			taskRepo.EXPECT().SaveState(ctx, "ws", "t1", gomock.Any(), gomock.Any()).Return(nil),
			engagement.EXPECT().BackfillBatch(ctx, "ws", "0190a1b2-0000-7000-8000-00000000000a", dataRetentionBackfillBatch).DoAndReturn(
				func(context.Context, string, string, int) (string, int64, int64, error) {
					clock = clock.Add(15 * time.Second)
					return "0190a1b2-0000-7000-8000-00000000000b", int64(1000), int64(10), nil
				}),
			taskRepo.EXPECT().SaveState(ctx, "ws", "t1", gomock.Any(), gomock.Any()).Return(nil),
			taskRepo.EXPECT().SaveState(ctx, "ws", "t1", gomock.Any(), gomock.Any()).Return(nil),
		)
		done, err := p.Process(ctx, task, clock.Add(time.Hour))
		require.NoError(t, err)
		assert.False(t, done, "re-queued, not finished")
		assert.Equal(t, "0190a1b2-0000-7000-8000-00000000000b", task.State.DataRetentionBackfill.AfterContactID)
		assert.Equal(t, int64(2000), task.State.DataRetentionBackfill.Contacts)
	})

	t.Run("a failed batch is an error and does not mark ready", func(t *testing.T) {
		p, engagement, taskRepo := newDataRetentionBackfillTest(t)
		task := &domain.Task{ID: "t1", WorkspaceID: "ws"}
		engagement.EXPECT().BackfillBatch(ctx, "ws", "", dataRetentionBackfillBatch).Return("", int64(0), int64(0), errors.New("boom"))
		taskRepo.EXPECT().SaveState(ctx, "ws", "t1", gomock.Any(), gomock.Any()).Return(nil)
		done, err := p.Process(ctx, task, later)
		assert.Error(t, err)
		assert.False(t, done)
	})
}
