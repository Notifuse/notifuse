package decision

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/Notifuse/notifuse/internal/domain"
)

// allBroadcastStatuses are those a broadcast can hold, the ones of the previous engine included, an
// empty one and an unknown one.
var allBroadcastStatuses = []domain.BroadcastStatus{
	domain.BroadcastStatusDraft, domain.BroadcastStatusScheduled, domain.BroadcastStatusSending, domain.BroadcastStatusPaused,
	domain.BroadcastStatusCompleted, domain.BroadcastStatusCancelled, domain.BroadcastStatusFailed, domain.BroadcastStatusTesting,
	domain.BroadcastStatusTestCompleted, domain.BroadcastStatusWinnerSelected, domain.BroadcastStatusProcessing,
	domain.BroadcastStatusProcessed, "", "unknown",
}

var allBroadcastPhases = []domain.BroadcastABPhase{
	domain.BroadcastABPhaseNone, domain.BroadcastABPhaseTesting, domain.BroadcastABPhaseWaitingWinner, domain.BroadcastABPhaseSendingWinner, "", "unknown",
}

// The flags are: creation stopped, time over, relaunching, sample left, others left, open emails.
//
// Requirements: SEND-017.
func TestNextBroadcastStepWhileSending(t *testing.T) {
	progress := func(phase domain.BroadcastABPhase, flags []bool) BroadcastProgress {
		return BroadcastProgress{
			Status: domain.BroadcastStatusSending, Phase: phase, CreationStopped: flags[0], TimeOver: flags[1], Relaunching: flags[2],
			SampleLeft: flags[3], OthersLeft: flags[4], OpenEmails: flags[5],
		}
	}
	everyPhase := []flagRow[BroadcastStep]{
		{"y----y", BroadcastStepWait},
		{"y----n", BroadcastStepFinish},
		{"ny----", BroadcastStepStopCreating},
		{"nny---", BroadcastStepRelaunch},
		{"nnny--", BroadcastStepCreate},
		{"nnnnny", BroadcastStepWait},
		{"nnnnnn", BroadcastStepFinish},
	}
	with := func(rows ...flagRow[BroadcastStep]) []flagRow[BroadcastStep] {
		return append(append([]flagRow[BroadcastStep]{}, everyPhase...), rows...)
	}

	for _, phase := range []domain.BroadcastABPhase{domain.BroadcastABPhaseNone, domain.BroadcastABPhaseSendingWinner, "", "unknown"} {
		t.Run("everyone can be written to, phase "+string(phase), func(t *testing.T) {
			forEachFlags(t, with(flagRow[BroadcastStep]{"nnnny-", BroadcastStepCreate}), func(t *testing.T, flags []bool, want BroadcastStep) {
				assert.Equal(t, want, NextBroadcastStep(progress(phase, flags)))
			})
		})
	}
	t.Run("testing", func(t *testing.T) {
		rows := with(flagRow[BroadcastStep]{"nnnnyy", BroadcastStepWait}, flagRow[BroadcastStep]{"nnnnyn", BroadcastStepEndSample})
		forEachFlags(t, rows, func(t *testing.T, flags []bool, want BroadcastStep) {
			assert.Equal(t, want, NextBroadcastStep(progress(domain.BroadcastABPhaseTesting, flags)))
		})
	})
	for _, winner := range []struct {
		name            string
		automatic, over bool
		want            BroadcastStep
	}{
		{"chosen by the engine, test over", true, true, BroadcastStepPickWinner},
		{"chosen by the engine, test running", true, false, BroadcastStepWait},
		{"chosen by hand, test over", false, true, BroadcastStepWait},
		{"chosen by hand, test running", false, false, BroadcastStepWait},
	} {
		t.Run("waiting for a winner "+winner.name, func(t *testing.T) {
			rows := with(flagRow[BroadcastStep]{"nnnnyy", BroadcastStepWait}, flagRow[BroadcastStep]{"nnnnyn", winner.want})
			forEachFlags(t, rows, func(t *testing.T, flags []bool, want BroadcastStep) {
				at := progress(domain.BroadcastABPhaseWaitingWinner, flags)
				at.AutomaticWinner, at.TestOver = winner.automatic, winner.over
				assert.Equal(t, want, NextBroadcastStep(at))
			})
		})
	}
}

// The flags are: end announced, cancellable emails, open emails, and everything else a broadcast can
// be in, which a cancelled one no longer looks at.
//
// Requirements: SEND-063.
func TestNextBroadcastStepOnceCancelled(t *testing.T) {
	forEachFlags(t, []flagRow[BroadcastStep]{
		{"y---", BroadcastStepNone},
		{"ny--", BroadcastStepCancelEmails},
		{"nny-", BroadcastStepWait},
		{"nnn-", BroadcastStepFinish},
	}, func(t *testing.T, flags []bool, want BroadcastStep) {
		for _, phase := range allBroadcastPhases {
			assert.Equal(t, want, NextBroadcastStep(BroadcastProgress{
				Status: domain.BroadcastStatusCancelled, Phase: phase, Announced: flags[0], CancellableEmails: flags[1], OpenEmails: flags[2],
				SampleLeft: flags[3], OthersLeft: flags[3], Relaunching: flags[3], TimeOver: flags[3], CreationStopped: flags[3],
				AutomaticWinner: flags[3], TestOver: flags[3],
			}))
		}
	})
}

// Requirements: SEND-063.
func TestNextBroadcastStepInTheOtherStatuses(t *testing.T) {
	for _, status := range allBroadcastStatuses {
		want := BroadcastStepNone
		switch status {
		case domain.BroadcastStatusSending, domain.BroadcastStatusCancelled:
			continue
		case domain.BroadcastStatusScheduled:
			want = BroadcastStepDepart
		}
		for _, phase := range allBroadcastPhases {
			for _, left := range []bool{true, false} {
				assert.Equal(t, want, NextBroadcastStep(BroadcastProgress{
					Status: status, Phase: phase, SampleLeft: left, OthersLeft: left, OpenEmails: left, CancellableEmails: left, Relaunching: left, TimeOver: left,
				}), "status %q, phase %q", status, phase)
			}
		}
	}
}

func TestCreatesSampleOnly(t *testing.T) {
	for _, phase := range allBroadcastPhases {
		want := phase == "testing" || phase == "waiting_winner"
		assert.Equal(t, want, CreatesSampleOnly(phase), "phase %q", phase)
	}
}

// Requirements: SEND-072.
func TestEmailsToCreate(t *testing.T) {
	for _, test := range []struct {
		name              string
		ready, open, want int
	}{
		{"nothing yet", 0, 0, 250},
		{"room for a slice", 1750, 1750, 250},
		{"less room than a slice", 1751, 1751, 249},
		{"one place", 1999, 1999, 1},
		{"full", 2000, 2000, 0},
		{"over", 2300, 2300, 0},
		{"emails that wait take no place of the ready ones", 0, 9750, 250},
		{"many wait", 0, 9999, 1},
		{"too many wait", 0, 10000, 0},
		{"far too many wait", 0, 12000, 0},
	} {
		t.Run(test.name, func(t *testing.T) { assert.Equal(t, test.want, EmailsToCreate(test.ready, test.open)) })
	}
}

func TestNextBroadcastLook(t *testing.T) {
	assert.Equal(t, 2*time.Second, NextBroadcastLook(true, 0))
	assert.Equal(t, 12*time.Second, NextBroadcastLook(false, 0))
	assert.Equal(t, time.Second, NextBroadcastLook(true, time.Second))
	assert.Equal(t, 5*time.Second, NextBroadcastLook(false, 5*time.Second))
	assert.Equal(t, 12*time.Second, NextBroadcastLook(false, time.Hour))
	assert.Equal(t, 12*time.Second, NextBroadcastLook(false, -time.Second), "what already happened is not waited for")
}

// Requirements: SEND-013.
func TestAfterFailedBroadcastRun(t *testing.T) {
	for _, status := range allBroadcastStatuses {
		for failures := range 12 {
			want := BroadcastRunRetried
			if failures >= 8 && status != domain.BroadcastStatusCancelled {
				want = BroadcastRunFailed
			}
			assert.Equal(t, want, AfterFailedBroadcastRun(status, failures), "status %q after %d", status, failures)
		}
	}
}

// Requirements: SEND-062.
func TestBroadcastLetsLeave(t *testing.T) {
	for _, status := range allBroadcastStatuses {
		assert.Equal(t, status == domain.BroadcastStatusSending, BroadcastLetsLeave(status, 3, 3), "status %q", status)
		assert.False(t, BroadcastLetsLeave(status, 4, 3), "a resumed broadcast, status %q", status)
	}
}

// Requirements: SEND-021.
func TestMonthlyCapPauses(t *testing.T) {
	full := CapUsageOf{CapUsage: CapUsage{SentMonth: 100, CapMonth: 100}}
	over := CapUsageOf{CapUsage: CapUsage{SentMonth: 130, CapMonth: 100}}
	room := CapUsageOf{CapUsage: CapUsage{SentMonth: 99, CapMonth: 100}}
	noCap := CapUsageOf{CapUsage: CapUsage{SentMonth: 1000}}
	dayOnly := CapUsageOf{CapUsage: CapUsage{Sent24h: 50, Cap24h: 50, SentMonth: 50, CapMonth: 100}}
	disabled := CapUsageOf{Disabled: true}
	disabledFull := CapUsageOf{CapUsage: full.CapUsage, Disabled: true}
	for _, test := range []struct {
		name  string
		chain []CapUsageOf
		want  bool
	}{
		{"no chain", nil, false},
		{"full", []CapUsageOf{full}, true},
		{"over", []CapUsageOf{over}, true},
		{"room left", []CapUsageOf{room}, false},
		{"no cap", []CapUsageOf{noCap}, false},
		{"every one full", []CapUsageOf{full, over}, true},
		{"one has room", []CapUsageOf{full, room}, false},
		{"one has no cap", []CapUsageOf{full, noCap}, false},
		{"one only reached its cap of the day", []CapUsageOf{full, dayOnly}, false},
		{"the disabled one does not count", []CapUsageOf{full, disabled}, true},
		{"only a disabled one", []CapUsageOf{disabled}, false},
		{"only a full disabled one", []CapUsageOf{disabledFull}, false},
	} {
		t.Run(test.name, func(t *testing.T) { assert.Equal(t, test.want, MonthlyCapPauses(test.chain)) })
	}
}

// broadcastActionsByStatus are the actions each status accepts, the rest being favourable. Status
// "cancelled" is one whose end was announced.
var broadcastActionsByStatus = map[domain.BroadcastStatus][]BroadcastAction{
	"draft":     {"schedule", "edit", "delete"},
	"scheduled": {"schedule", "draft", "edit", "pause", "cancel"},
	"sending":   {"pause", "cancel", "choose_winner"},
	"paused":    {"draft", "edit", "resume", "cancel", "choose_winner"},
	"completed": {"relaunch", "delete"},
	"cancelled": {"delete"},
	"failed":    {"draft", "edit", "relaunch", "delete"},
}

func TestAllowsBroadcastActionByStatus(t *testing.T) {
	for _, status := range allBroadcastStatuses {
		for _, action := range append([]BroadcastAction{"", "unknown"}, BroadcastActions...) {
			var want domain.BroadcastRefusal = domain.BroadcastRefusalStatus
			for _, accepted := range broadcastActionsByStatus[status] {
				if accepted == action {
					want = ""
				}
			}
			assert.Equal(t, want, AllowsBroadcastAction(action, domain.BroadcastStanding{
				Status: status, Phase: domain.BroadcastABPhaseTesting, Copied: true, Unfinished: true, Announced: true,
			}), "%q of a broadcast %q", action, status)
		}
	}
}

func TestAllowsBroadcastActionRefusals(t *testing.T) {
	for _, status := range []domain.BroadcastStatus{"scheduled", "paused", "failed"} {
		assert.Equal(t, domain.BroadcastRefusalHasEmails, AllowsBroadcastAction(BroadcastActionDraft, domain.BroadcastStanding{Status: status, HasEmails: true}))
	}

	// The flags are: copied, has emails, dated. One that was paused before its copy starts from the beginning.
	t.Run("resume", func(t *testing.T) {
		forEachFlags(t, []flagRow[domain.BroadcastRefusal]{
			{"ny-", domain.BroadcastRefusalNoCopy},
			{"nnn", domain.BroadcastRefusalNoDate},
			{"nny", ""},
			{"y--", ""},
		}, func(t *testing.T, flags []bool, want domain.BroadcastRefusal) {
			assert.Equal(t, want, AllowsBroadcastAction(BroadcastActionResume, domain.BroadcastStanding{Status: domain.BroadcastStatusPaused, Copied: flags[0], HasEmails: flags[1], Dated: flags[2]}))
		})
	})

	// The flags are: failed rather than finished, copied, unfinished.
	t.Run("relaunch", func(t *testing.T) {
		forEachFlags(t, []flagRow[domain.BroadcastRefusal]{
			{"-n-", domain.BroadcastRefusalNoCopy},
			{"nyn", domain.BroadcastRefusalNothingToRelaunch},
			{"nyy", ""},
			{"yy-", ""},
		}, func(t *testing.T, flags []bool, want domain.BroadcastRefusal) {
			at := domain.BroadcastStanding{Status: domain.BroadcastStatusCompleted, Copied: flags[1], Unfinished: flags[2]}
			if flags[0] {
				at.Status = domain.BroadcastStatusFailed
			}
			assert.Equal(t, want, AllowsBroadcastAction(BroadcastActionRelaunch, at))
		})
	})

	// The flags are: paused rather than sending, automatic winner, sample is all.
	t.Run("choose the winner", func(t *testing.T) {
		forEachFlags(t, []flagRow[domain.BroadcastRefusal]{
			{"-y-", domain.BroadcastRefusalAutomaticWinner},
			{"-ny", domain.BroadcastRefusalSampleIsAll},
			{"-nn", ""},
		}, func(t *testing.T, flags []bool, want domain.BroadcastRefusal) {
			at := domain.BroadcastStanding{Status: domain.BroadcastStatusSending, AutomaticWinner: flags[1], SampleIsAll: flags[2]}
			if flags[0] {
				at.Status = domain.BroadcastStatusPaused
			}
			for _, phase := range allBroadcastPhases {
				at.Phase = phase
				expected := want
				if !CreatesSampleOnly(phase) {
					expected = domain.BroadcastRefusalNoTest
				}
				assert.Equal(t, expected, AllowsBroadcastAction(BroadcastActionChooseWinner, at), "phase %q", phase)
			}
		})
	})

	// The flags are: a run holds it, an attempt holds one of its emails.
	t.Run("delete", func(t *testing.T) {
		forEachFlags(t, []flagRow[domain.BroadcastRefusal]{
			{"y-", domain.BroadcastRefusalRunning},
			{"ny", domain.BroadcastRefusalRunning},
			{"nn", ""},
		}, func(t *testing.T, flags []bool, want domain.BroadcastRefusal) {
			for _, status := range []domain.BroadcastStatus{"draft", "completed", "cancelled", "failed"} {
				at := domain.BroadcastStanding{Status: status, Announced: true, Running: flags[0], Leaving: flags[1]}
				assert.Equal(t, want, AllowsBroadcastAction(BroadcastActionDelete, at), "status %q", status)
			}
		})
		assert.Equal(t, domain.BroadcastRefusalStatus, AllowsBroadcastAction(BroadcastActionDelete, domain.BroadcastStanding{Status: domain.BroadcastStatusCancelled}),
			"a cancelled broadcast whose end is not announced yet")
	})
}
