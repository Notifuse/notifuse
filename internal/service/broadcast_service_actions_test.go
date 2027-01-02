package service

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

// broadcastAction is what a user asks of a broadcast, and the call it makes to the engine.
type broadcastAction struct {
	call    func(*BroadcastService, context.Context, string) error
	expects func(*broadcastSvcDeps, error)
}

func broadcastActions() map[string]broadcastAction {
	return map[string]broadcastAction{
		"schedule": {func(s *BroadcastService, ctx context.Context, id string) error {
			return s.ScheduleBroadcast(ctx, &domain.ScheduleBroadcastRequest{WorkspaceID: "w1", ID: id, SendNow: true})
		}, func(d *broadcastSvcDeps, err error) {
			d.engine.EXPECT().Schedule(gomock.Any(), "w1", "b1", time.Time{}).Return(err)
		}},
		"unschedule": {func(s *BroadcastService, ctx context.Context, id string) error {
			return s.UnscheduleBroadcast(ctx, &domain.UnscheduleBroadcastRequest{WorkspaceID: "w1", ID: id})
		}, func(d *broadcastSvcDeps, err error) { d.engine.EXPECT().Draft(gomock.Any(), "w1", "b1").Return(err) }},
		"pause": {func(s *BroadcastService, ctx context.Context, id string) error {
			return s.PauseBroadcast(ctx, &domain.PauseBroadcastRequest{WorkspaceID: "w1", ID: id})
		}, func(d *broadcastSvcDeps, err error) { d.engine.EXPECT().Pause(gomock.Any(), "w1", "b1").Return(err) }},
		"resume": {func(s *BroadcastService, ctx context.Context, id string) error {
			return s.ResumeBroadcast(ctx, &domain.ResumeBroadcastRequest{WorkspaceID: "w1", ID: id})
		}, func(d *broadcastSvcDeps, err error) { d.engine.EXPECT().Resume(gomock.Any(), "w1", "b1").Return(err) }},
		"cancel": {func(s *BroadcastService, ctx context.Context, id string) error {
			return s.CancelBroadcast(ctx, &domain.CancelBroadcastRequest{WorkspaceID: "w1", ID: id})
		}, func(d *broadcastSvcDeps, err error) { d.engine.EXPECT().Cancel(gomock.Any(), "w1", "b1").Return(err) }},
		"delete": {func(s *BroadcastService, ctx context.Context, id string) error {
			return s.DeleteBroadcast(ctx, &domain.DeleteBroadcastRequest{WorkspaceID: "w1", ID: id})
		}, func(d *broadcastSvcDeps, err error) { d.engine.EXPECT().Delete(gomock.Any(), "w1", "b1").Return(err) }},
		"retry": {func(s *BroadcastService, ctx context.Context, id string) error {
			_, err := s.RetryFailedRecipients(ctx, &domain.RetryFailedBroadcastRequest{WorkspaceID: "w1", ID: id})
			return err
		}, func(d *broadcastSvcDeps, err error) {
			d.engine.EXPECT().Relaunch(gomock.Any(), "w1", "b1").Return(0, err)
		}},
	}
}

func TestBroadcastActionsAreAskedOfTheEngine(t *testing.T) {
	ctx, away := context.Background(), errors.New("database away")
	for name, action := range broadcastActions() {
		t.Run(name, func(t *testing.T) {
			for answer, check := range map[error]func(error){
				nil:  func(err error) { require.NoError(t, err) },
				away: func(err error) { require.ErrorIs(t, err, away) },
			} {
				d := setupBroadcastSvc(t)
				authOK(d.authService, ctx, "w1")
				action.expects(d, answer)
				check(action.call(d.svc, ctx, "b1"))
			}

			d := setupBroadcastSvc(t)
			authOK(d.authService, ctx, "w1")
			action.expects(d, &domain.ErrBroadcastActionRefused{Status: domain.BroadcastStatusSending, Reason: domain.BroadcastRefusalHasEmails})
			var state *domain.InvalidStateError
			require.ErrorAs(t, action.call(d.svc, ctx, "b1"), &state)
			assert.Equal(t, []string{"broadcast", "b1", name, "sending", "Some of its emails exist already, so it cannot go back to draft"},
				[]string{state.Entity, state.ID, state.Action, state.Status, state.Reason})

			d = setupBroadcastSvc(t)
			authOK(d.authService, ctx, "w1")
			var invalid domain.ValidationError
			require.ErrorAs(t, action.call(d.svc, ctx, ""), &invalid, "the engine is not asked")

			d = setupBroadcastSvc(t)
			d.authService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), "w1").Return(ctx, nil, nil, away)
			require.ErrorIs(t, action.call(d.svc, ctx, "b1"), away)
		})
	}
}

func TestEveryRefusalOfABroadcastSaysWhatToDo(t *testing.T) {
	for reason, text := range broadcastRefusals {
		assert.NotEmpty(t, text, reason)
	}
	// The status is enough for the others: they come without a reason.
	var state *domain.InvalidStateError
	require.ErrorAs(t, refusalOf("b1", "pause", &domain.ErrBroadcastActionRefused{Status: domain.BroadcastStatusDraft}), &state)
	assert.Empty(t, state.Reason)
	assert.Equal(t, "draft", state.Status)
}

func TestScheduledDateIsReadInItsTimezone(t *testing.T) {
	ctx := context.Background()
	d := setupBroadcastSvc(t)
	authOK(d.authService, ctx, "w1")
	d.engine.EXPECT().Schedule(gomock.Any(), "w1", "b1", gomock.Any()).DoAndReturn(func(_ context.Context, _, _ string, at time.Time) error {
		assert.True(t, at.Equal(time.Date(2031, 7, 1, 7, 30, 0, 0, time.UTC)), "%s", at)
		return nil
	})
	require.NoError(t, d.svc.ScheduleBroadcast(ctx, &domain.ScheduleBroadcastRequest{WorkspaceID: "w1", ID: "b1", ScheduledDate: "2031-07-01", ScheduledTime: "09:30", Timezone: "Europe/Paris"}))
}

func TestRetryReturnsHowManyEmailsAreSentAgain(t *testing.T) {
	ctx := context.Background()
	d := setupBroadcastSvc(t)
	authOK(d.authService, ctx, "w1")
	d.engine.EXPECT().Relaunch(gomock.Any(), "w1", "b1").Return(12, nil)
	count, err := d.svc.RetryFailedRecipients(ctx, &domain.RetryFailedBroadcastRequest{WorkspaceID: "w1", ID: "b1"})
	require.NoError(t, err)
	assert.Equal(t, 12, count)
}

func TestWinnerIsAskedOfTheEngine(t *testing.T) {
	ctx := context.Background()
	d := setupBroadcastSvc(t)
	authOK(d.authService, ctx, "w1")
	d.engine.EXPECT().ChooseWinner(gomock.Any(), "w1", "b1", "tplB").Return(nil)
	require.NoError(t, d.svc.SelectWinner(ctx, "w1", "b1", "tplB"))

	authOK(d.authService, ctx, "w1")
	d.engine.EXPECT().ChooseWinner(gomock.Any(), "w1", "b1", "tplB").
		Return(&domain.ErrBroadcastActionRefused{Status: domain.BroadcastStatusSending, Reason: domain.BroadcastRefusalWinnerChosen})
	var state *domain.InvalidStateError
	require.ErrorAs(t, d.svc.SelectWinner(ctx, "w1", "b1", "tplB"), &state)
	assert.Equal(t, "select_winner", state.Action)
}

func TestUpdateOfABroadcastChangesWhatTheRequestNames(t *testing.T) {
	ctx := context.Background()
	request := func(t *testing.T, body string) *domain.UpdateBroadcastRequest {
		var req domain.UpdateBroadcastRequest
		require.NoError(t, json.Unmarshal([]byte(`{"workspace_id":"w1","id":"b1",`+body+`}`), &req))
		return &req
	}
	withSender := func(id string) string {
		return `"name":"Letter","test_settings":{"enabled":false,"variations":[{"variation_name":"A","template_id":"tplA","sender_id":"` + id + `"}]}`
	}

	t.Run("only the name", func(t *testing.T) {
		d := setupBroadcastSvc(t)
		authOK(d.authService, ctx, "w1")
		// No sender is looked up: the stored one may have gone since.
		d.engine.EXPECT().Edit(gomock.Any(), "w1", "b1", gomock.Any()).DoAndReturn(func(_ context.Context, _, _ string, edit domain.BroadcastEdit) error {
			assert.Equal(t, "Renamed", *edit.Name)
			assert.Nil(t, edit.Test)
			assert.Nil(t, edit.List)
			return nil
		})
		stored := testBroadcast("w1", "b1")
		d.repo.EXPECT().GetBroadcast(gomock.Any(), "w1", "b1").Return(stored, nil)
		updated, err := d.svc.UpdateBroadcast(ctx, request(t, `"name":"Renamed"`))
		require.NoError(t, err)
		assert.Same(t, stored, updated)
	})
	t.Run("a sender of the integration", func(t *testing.T) {
		d, f := setupBroadcastSvc(t), newSenderFixture()
		authOK(d.authService, ctx, "w1")
		d.workspaceRepo.EXPECT().GetByID(gomock.Any(), "w1").Return(f.workspace, nil)
		d.engine.EXPECT().Edit(gomock.Any(), "w1", "b1", gomock.Any()).DoAndReturn(func(_ context.Context, _, _ string, edit domain.BroadcastEdit) error {
			assert.Equal(t, f.promos.ID, edit.Test.Variations[0].SenderID)
			return nil
		})
		d.repo.EXPECT().GetBroadcast(gomock.Any(), "w1", "b1").Return(testBroadcast("w1", "b1"), nil)
		_, err := d.svc.UpdateBroadcast(ctx, request(t, withSender(f.promos.ID)))
		require.NoError(t, err)
	})
	t.Run("an unknown sender", func(t *testing.T) {
		d, f := setupBroadcastSvc(t), newSenderFixture()
		authOK(d.authService, ctx, "w1")
		d.workspaceRepo.EXPECT().GetByID(gomock.Any(), "w1").Return(f.workspace, nil)
		_, err := d.svc.UpdateBroadcast(ctx, request(t, withSender("unknown-sender")))
		requireValidationError(t, err, "unknown-sender")
	})
	t.Run("refused", func(t *testing.T) {
		d := setupBroadcastSvc(t)
		authOK(d.authService, ctx, "w1")
		d.engine.EXPECT().Edit(gomock.Any(), "w1", "b1", gomock.Any()).
			Return(&domain.ErrBroadcastActionRefused{Status: domain.BroadcastStatusSending, Reason: domain.BroadcastRefusalFrozen})
		_, err := d.svc.UpdateBroadcast(ctx, request(t, `"name":"Renamed"`))
		var state *domain.InvalidStateError
		require.ErrorAs(t, err, &state)
		assert.Equal(t, "update", state.Action)
	})
	t.Run("without a broadcast", func(t *testing.T) {
		d := setupBroadcastSvc(t)
		authOK(d.authService, ctx, "w1")
		_, err := d.svc.UpdateBroadcast(ctx, &domain.UpdateBroadcastRequest{WorkspaceID: "w1"})
		requireValidationError(t, err, "id")
	})
}
