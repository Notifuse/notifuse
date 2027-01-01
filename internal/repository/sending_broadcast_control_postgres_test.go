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

// standingRow is a paused broadcast whose audience is copied or not.
func standingRow(status domain.BroadcastStatus, copied bool, winner string) sqlStep {
	test := testedState(domain.BroadcastABPhaseTesting, winner).Test
	test.AutoSendWinner = true
	return read(`b.data_feed, COALESCE(b.tracking_mode, ''), b.metadata, COALESCE(b.winning_template, '') FROM broadcasts b WHERE b.id = $1 AND b.deleted_at IS NULL`,
		string(status), "testing", copied, false, copied, true, false, false, false,
		"The letter", true, jsonValue(domain.AudienceSettings{List: "news"}), jsonValue(test), nil, nil, "", []byte(`{"team": "sales"}`), winner)
}

func accepts(domain.BroadcastStanding) error { return nil }

func TestActionsOnABroadcast(t *testing.T) {
	ctx := context.Background()
	wake := write(`UPDATE send_requests SET expires_at = clock_timestamp() + $2::interval`)
	settings := write(`UPDATE broadcasts SET name = $2`)
	left := read(`SELECT EXISTS (SELECT 1 FROM send_requests WHERE source_kind = 'broadcast' AND source_id = $1)`, false)
	copied, notCopied := standingRow(domain.BroadcastStatusPaused, true, ""), standingRow(domain.BroadcastStatusPaused, false, "")
	type decide = func(domain.BroadcastStanding) error
	for name, tt := range map[string]struct {
		standing sqlStep
		writes   []sqlStep
		call     func(*SendingRepository, decide) error
	}{
		"draft": {copied, []sqlStep{write(`SET status = 'draft', copy_state = 'none'`)}, func(repo *SendingRepository, allowed decide) error {
			return repo.DraftBroadcast(ctx, "ws", "campaign", allowed)
		}},
		"pause": {copied, []sqlStep{pauseEmailsStep, write(`SET status = 'paused', paused_at`)}, func(repo *SendingRepository, allowed decide) error {
			return repo.PauseBroadcast(ctx, "ws", "campaign", allowed)
		}},
		"resume": {copied, []sqlStep{wake, write(`SET status = 'sending', resume_seq = b.resume_seq + 1, active_paused_seconds = b.active_paused_seconds + paused.seconds`)},
			func(repo *SendingRepository, allowed decide) error {
				return repo.ResumeBroadcast(ctx, "ws", "campaign", time.Hour, func(standing domain.BroadcastStanding, settings domain.BroadcastSettings) (domain.BroadcastSettings, error) {
					return settings, allowed(standing)
				})
			}},
		"resume before the copy": {notCopied, []sqlStep{settings, write(`SET status = 'scheduled', scheduled_at = GREATEST(scheduled_at, clock_timestamp())`)}, func(repo *SendingRepository, allowed decide) error {
			return repo.ResumeBroadcast(ctx, "ws", "campaign", time.Hour, func(standing domain.BroadcastStanding, settings domain.BroadcastSettings) (domain.BroadcastSettings, error) {
				return settings, allowed(standing)
			})
		}},
		"cancel": {copied, []sqlStep{write(`SET status = 'cancelled', cancelled_at = clock_timestamp(), completed_at = NULL`)}, func(repo *SendingRepository, allowed decide) error {
			return repo.CancelBroadcast(ctx, "ws", "campaign", allowed)
		}},
		"relaunch": {copied, []sqlStep{wake, write(`relaunch_active = true, relaunch_cursor = NULL`)}, func(repo *SendingRepository, allowed decide) error {
			return repo.RelaunchBroadcast(ctx, "ws", "campaign", time.Hour, allowed)
		}},
		"winner": {copied, []sqlStep{write(`WHERE id = $1 AND winning_template IS NULL`)}, func(repo *SendingRepository, allowed decide) error {
			return repo.ChooseBroadcastWinner(ctx, "ws", "campaign", "other", allowed)
		}},
		"delete": {copied, []sqlStep{{text: `ORDER BY id LIMIT $2`, rows: [][]driver.Value{{"a"}}}, lockHistoryStep, read(`SELECT count(*) FROM removed`, 1), left, write(`SET deleted_at = clock_timestamp()`)},
			func(repo *SendingRepository, allowed decide) error {
				return repo.DeleteBroadcast(ctx, "ws", "campaign", allowed)
			}},
		"schedule": {copied, []sqlStep{settings, write(`SET status = 'scheduled', scheduled_at = at.time`)}, func(repo *SendingRepository, allowed decide) error {
			return repo.ScheduleBroadcast(ctx, "ws", "campaign", time.Time{}, func(standing domain.BroadcastStanding, settings domain.BroadcastSettings) (domain.BroadcastSettings, error) {
				return settings, allowed(standing)
			})
		}},
		"edit": {copied, []sqlStep{settings, write(`next_due_at = CASE WHEN status = 'scheduled' THEN scheduled_at ELSE next_due_at END`)}, func(repo *SendingRepository, allowed decide) error {
			return repo.EditBroadcast(ctx, "ws", "campaign", func(standing domain.BroadcastStanding, settings domain.BroadcastSettings) (domain.BroadcastSettings, error) {
				return settings, allowed(standing)
			})
		}},
	} {
		t.Run(name, func(t *testing.T) {
			begin := []sqlStep{engineReady(), lockBroadcastStep, tt.standing}
			requireAllOrNothing(t, with(begin, tt.writes...), func(repo *SendingRepository) error {
				return tt.call(repo, func(standing domain.BroadcastStanding) error {
					assert.Equal(t, domain.BroadcastStatusPaused, standing.Status)
					assert.True(t, standing.AutomaticWinner)
					return nil
				})
			})
			refusal := &domain.ErrBroadcastActionRefused{Reason: domain.BroadcastRefusalStatus}
			assert.ErrorIs(t, runSending(t, false, begin, func(repo *SendingRepository) error {
				return tt.call(repo, func(domain.BroadcastStanding) error { return refusal })
			}), refusal)
			var missing *domain.ErrBroadcastNotFound
			assert.ErrorAs(t, runSending(t, false, []sqlStep{engineReady(), lockBroadcastStep.empty()}, func(repo *SendingRepository) error { return tt.call(repo, accepts) }), &missing)
		})
	}
	t.Run("an email is still leaving at the deletion", func(t *testing.T) {
		steps := []sqlStep{engineReady(), lockBroadcastStep, copied, read(`ORDER BY id LIMIT $2`, "a"), lockHistoryStep, read(`SELECT count(*) FROM removed`, 1), read(left.text, true)}
		var refused *domain.ErrBroadcastActionRefused
		require.ErrorAs(t, runSending(t, false, steps, func(repo *SendingRepository) error { return repo.DeleteBroadcast(ctx, "ws", "campaign", accepts) }), &refused)
		assert.Equal(t, domain.BroadcastRefusalRunning, refused.Reason)
	})
	t.Run("the winner is known", func(t *testing.T) {
		choose := func(templateID string) func(*SendingRepository) error {
			return func(repo *SendingRepository) error {
				return repo.ChooseBroadcastWinner(ctx, "ws", "campaign", templateID, func(domain.BroadcastStanding) error {
					return &domain.ErrBroadcastActionRefused{Reason: domain.BroadcastRefusalNoTest}
				})
			}
		}
		steps := []sqlStep{engineReady(), lockBroadcastStep, standingRow(domain.BroadcastStatusSending, true, "letter")}
		require.NoError(t, runSending(t, true, steps, choose("letter")), "the same again")
		var refused *domain.ErrBroadcastActionRefused
		require.ErrorAs(t, runSending(t, false, steps, choose("other")), &refused)
		assert.Equal(t, domain.BroadcastRefusalWinnerChosen, refused.Reason)
		assert.Error(t, runSending(t, false, []sqlStep{engineReady(), lockBroadcastStep, copied}, func(repo *SendingRepository) error {
			return repo.ChooseBroadcastWinner(ctx, "ws", "campaign", "unknown", accepts)
		}))
	})
}

func TestBroadcastAsItsUserSeesIt(t *testing.T) {
	ctx := context.Background()
	repo, mock := newSendingTestRepository(t)
	row := standingRow(domain.BroadcastStatusPaused, true, "other")
	row.expect(mock)
	standing, settings, err := repo.ReadBroadcast(ctx, "ws", "campaign")
	require.NoError(t, err)
	assert.Equal(t, domain.BroadcastStanding{Status: domain.BroadcastStatusPaused, Phase: domain.BroadcastABPhaseTesting, Copied: true, HasEmails: true, Dated: true, AutomaticWinner: true}, standing)
	assert.Equal(t, []string{"The letter", "news", "other"}, []string{settings.Name, settings.Audience.List, settings.Winner})
	assert.True(t, settings.Audience.ExcludeUnsubscribed, "a commercial broadcast, whatever its audience says")
	assert.Equal(t, domain.MapOfAny{"team": "sales"}, settings.Metadata)

	row.empty().expect(mock)
	_, _, err = repo.ReadBroadcast(ctx, "ws", "campaign")
	var missing *domain.ErrBroadcastNotFound
	require.ErrorAs(t, err, &missing)
	row.failing(errSendingTest).expect(mock)
	_, _, err = repo.ReadBroadcast(ctx, "ws", "campaign")
	require.ErrorIs(t, err, errSendingTest)

	list := read(`SELECT name FROM lists WHERE id = $1 AND deleted_at IS NULL`, "News")
	list.expect(mock)
	name, err := repo.ListName(ctx, "ws", "news")
	require.NoError(t, err)
	assert.Equal(t, "News", name)
	list.failing(errSendingTest).expect(mock)
	_, err = repo.ListName(ctx, "ws", "news")
	require.ErrorIs(t, err, errSendingTest)

	unfinished := read(uncreatedCountSQL+` + `+relaunchableCountSQL, 1)
	unfinished.expect(mock)
	found, err := repo.BroadcastUnfinished(ctx, "ws", "campaign")
	require.NoError(t, err)
	assert.Equal(t, 1, found)
	unfinished.failing(errSendingTest).expect(mock)
	_, err = repo.BroadcastUnfinished(ctx, "ws", "campaign")
	assert.ErrorIs(t, err, errSendingTest)
}
