package decision

import (
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
)

const (
	// BroadcastDuration is how long a broadcast creates emails, its pauses left out.
	BroadcastDuration = 7 * 24 * time.Hour

	// maxReadyEmails is how many emails of a broadcast can be ready to leave, or leaving, before no
	// other is created. maxOpenEmails also counts those that wait for another attempt: addresses that
	// refuse each of them would otherwise take all the places.
	maxReadyEmails = 2000
	maxOpenEmails  = 10000
	// maxCreatedEmails is how many are created at once.
	maxCreatedEmails = 250

	// soonAfterCreation is when to look at a broadcast again once emails were created, and
	// laterOtherwise when there was nothing to do.
	soonAfterCreation = 2 * time.Second
	laterOtherwise    = 12 * time.Second
)

// BroadcastStep is the work a broadcast does next.
type BroadcastStep string

const (
	// BroadcastStepNone is a broadcast that has nothing to do before its user acts.
	BroadcastStepNone BroadcastStep = "none"
	// BroadcastStepWait is a broadcast that waits for its emails, or for the end of its test.
	BroadcastStepWait BroadcastStep = "wait"
	// BroadcastStepDepart copies the audience and starts the broadcast.
	BroadcastStepDepart BroadcastStep = "depart"
	// BroadcastStepCreate creates emails: those of the sample during the test, any one otherwise.
	BroadcastStepCreate BroadcastStep = "create"
	// BroadcastStepRelaunch sends the failed emails again.
	BroadcastStepRelaunch BroadcastStep = "relaunch"
	// BroadcastStepEndSample starts the time given to the test: its emails all have an outcome.
	BroadcastStepEndSample BroadcastStep = "end_sample"
	// BroadcastStepPickWinner chooses the winner of the test.
	BroadcastStepPickWinner BroadcastStep = "pick_winner"
	// BroadcastStepStopCreating ends the creation: the broadcast lasted BroadcastDuration.
	BroadcastStepStopCreating BroadcastStep = "stop_creating"
	// BroadcastStepCancelEmails cancels the emails left of a cancelled broadcast.
	BroadcastStepCancelEmails BroadcastStep = "cancel_emails"
	// BroadcastStepFinish ends the broadcast and announces it.
	BroadcastStepFinish BroadcastStep = "finish"
)

// BroadcastProgress is where a broadcast is.
type BroadcastProgress struct {
	Status domain.BroadcastStatus
	Phase  domain.BroadcastABPhase
	// Announced tells that the end of a cancelled broadcast was announced.
	Announced bool
	// Relaunching tells that its failed emails are being sent again.
	Relaunching bool
	// SampleLeft and OthersLeft tell whether some recipients have no email yet, among those of the
	// test and among the others.
	SampleLeft bool
	OthersLeft bool
	// OpenEmails tells whether an email has no outcome yet, and CancellableEmails whether one of
	// them is held by no attempt.
	OpenEmails        bool
	CancellableEmails bool
	// TimeOver tells that the broadcast lasted BroadcastDuration, and CreationStopped that this was
	// recorded.
	TimeOver        bool
	CreationStopped bool
	// AutomaticWinner tells that the engine chooses the winner, and TestOver that the time given to
	// the test has passed.
	AutomaticWinner bool
	TestOver        bool
}

// NextBroadcastStep returns what a broadcast does next. It depends on nothing else than where the
// broadcast is, so a run that takes over from one that stopped anywhere goes on from there.
func NextBroadcastStep(at BroadcastProgress) BroadcastStep {
	switch at.Status {
	case domain.BroadcastStatusScheduled:
		return BroadcastStepDepart
	case domain.BroadcastStatusCancelled:
		switch {
		case at.Announced:
			return BroadcastStepNone
		case at.CancellableEmails:
			return BroadcastStepCancelEmails
		case at.OpenEmails:
			return BroadcastStepWait
		}
		return BroadcastStepFinish
	case domain.BroadcastStatusSending:
	default:
		return BroadcastStepNone
	}

	endOf := func() BroadcastStep {
		if at.OpenEmails {
			return BroadcastStepWait
		}
		return BroadcastStepFinish
	}
	switch {
	case at.CreationStopped:
		return endOf()
	case at.TimeOver:
		return BroadcastStepStopCreating
	case at.Relaunching:
		return BroadcastStepRelaunch
	}
	switch at.Phase {
	case domain.BroadcastABPhaseTesting, domain.BroadcastABPhaseWaitingWinner:
		switch {
		case at.SampleLeft:
			return BroadcastStepCreate
		case !at.OthersLeft:
			return endOf() // the test had the whole audience: there is nobody left for a winner
		case at.OpenEmails:
			return BroadcastStepWait
		case at.Phase == domain.BroadcastABPhaseTesting:
			return BroadcastStepEndSample
		case at.AutomaticWinner && at.TestOver:
			return BroadcastStepPickWinner
		}
		return BroadcastStepWait
	}
	if at.SampleLeft || at.OthersLeft {
		return BroadcastStepCreate
	}
	return endOf()
}

// CreatesSampleOnly reports whether a broadcast only creates the emails of its test.
func CreatesSampleOnly(phase domain.BroadcastABPhase) bool {
	return phase == domain.BroadcastABPhaseTesting || phase == domain.BroadcastABPhaseWaitingWinner
}

// EmailsToCreate returns how many emails a broadcast can create at once, ready being how many
// could leave now or are leaving, and open how many have no outcome yet.
func EmailsToCreate(ready, open int) int {
	return max(min(maxCreatedEmails, maxReadyEmails-ready, maxOpenEmails-open), 0)
}

// NextBroadcastLook returns when to look at a broadcast again. until is when something is known to
// happen to it, such as the end of its test, or 0.
func NextBroadcastLook(created bool, until time.Duration) time.Duration {
	next := laterOtherwise
	if created {
		next = soonAfterCreation
	}
	if until > 0 {
		next = min(next, until)
	}
	return next
}

// MaxBroadcastRuns is how many runs of a broadcast can fail one after the other before it does.
const MaxBroadcastRuns = 8

// BroadcastRunOutcome is what a run that failed leads to.
type BroadcastRunOutcome string

const (
	BroadcastRunRetried BroadcastRunOutcome = "retried"
	BroadcastRunFailed  BroadcastRunOutcome = "failed"
)

// AfterFailedBroadcastRun returns what a failure leads to after failures of them in a row. A
// cancelled broadcast stays cancelled: its runs go on until its end is announced.
func AfterFailedBroadcastRun(status domain.BroadcastStatus, failures int) BroadcastRunOutcome {
	if status != domain.BroadcastStatusCancelled && failures >= MaxBroadcastRuns {
		return BroadcastRunFailed
	}
	return BroadcastRunRetried
}

// BroadcastLetsLeave reports whether an email of a broadcast can still leave: its broadcast sends,
// and was not resumed since the email was claimed. Its content can have changed otherwise.
func BroadcastLetsLeave(status domain.BroadcastStatus, resumeSeq, claimedSeq int) bool {
	return status == domain.BroadcastStatusSending && resumeSeq == claimedSeq
}

// CapUsageOf is what an integration of a chain sent, and whether it is disabled.
type CapUsageOf struct {
	CapUsage
	Disabled bool
}

// MonthlyCapPauses reports whether a chain can send nothing more this month: every integration in
// use is at its monthly cap. One stopped for another reason works again sooner, and the emails wait
// for it.
func MonthlyCapPauses(chain []CapUsageOf) bool {
	used := false
	for _, integration := range chain {
		if integration.Disabled {
			continue
		}
		used = true
		if integration.CapMonth <= 0 || integration.SentMonth < integration.CapMonth {
			return false
		}
	}
	return used
}

// BroadcastAction is what a user asks of a broadcast.
type BroadcastAction string

const (
	BroadcastActionSchedule     BroadcastAction = "schedule"
	BroadcastActionDraft        BroadcastAction = "draft"
	BroadcastActionEdit         BroadcastAction = "edit"
	BroadcastActionPause        BroadcastAction = "pause"
	BroadcastActionResume       BroadcastAction = "resume"
	BroadcastActionCancel       BroadcastAction = "cancel"
	BroadcastActionRelaunch     BroadcastAction = "relaunch"
	BroadcastActionChooseWinner BroadcastAction = "choose_winner"
	BroadcastActionDelete       BroadcastAction = "delete"
)

// BroadcastActions are all of them.
var BroadcastActions = []BroadcastAction{BroadcastActionSchedule, BroadcastActionDraft, BroadcastActionEdit, BroadcastActionPause, BroadcastActionResume,
	BroadcastActionCancel, BroadcastActionRelaunch, BroadcastActionChooseWinner, BroadcastActionDelete}

// AllowsBroadcastAction returns "", or why an action is refused.
func AllowsBroadcastAction(action BroadcastAction, at domain.BroadcastStanding) domain.BroadcastRefusal {
	in := func(statuses ...domain.BroadcastStatus) bool {
		for _, status := range statuses {
			if at.Status == status {
				return true
			}
		}
		return false
	}
	allowed := false
	switch action {
	case BroadcastActionSchedule:
		// A scheduled one is refused: a call sent twice would move its date. Another date goes through the draft.
		allowed = in(domain.BroadcastStatusDraft)
	case BroadcastActionDraft:
		if allowed = in(domain.BroadcastStatusScheduled, domain.BroadcastStatusPaused, domain.BroadcastStatusFailed); allowed && at.HasEmails {
			return domain.BroadcastRefusalHasEmails
		}
	case BroadcastActionEdit:
		allowed = in(domain.BroadcastStatusDraft, domain.BroadcastStatusScheduled, domain.BroadcastStatusPaused, domain.BroadcastStatusFailed)
	case BroadcastActionPause:
		allowed = in(domain.BroadcastStatusScheduled, domain.BroadcastStatusSending)
	case BroadcastActionResume:
		allowed = in(domain.BroadcastStatusPaused)
		switch {
		case !allowed || at.Copied:
		case at.HasEmails:
			return domain.BroadcastRefusalNoCopy // it would start again, for everyone
		case !at.Dated:
			return domain.BroadcastRefusalNoDate
		}
	case BroadcastActionCancel:
		allowed = in(domain.BroadcastStatusScheduled, domain.BroadcastStatusSending, domain.BroadcastStatusPaused)
	case BroadcastActionRelaunch:
		allowed = in(domain.BroadcastStatusCompleted, domain.BroadcastStatusFailed)
		switch {
		case allowed && !at.Copied:
			return domain.BroadcastRefusalNoCopy
		case at.Status == domain.BroadcastStatusCompleted && !at.Unfinished:
			return domain.BroadcastRefusalNothingToRelaunch
		}
	case BroadcastActionChooseWinner:
		allowed = in(domain.BroadcastStatusSending, domain.BroadcastStatusPaused)
		switch {
		case !allowed:
		case at.Phase != domain.BroadcastABPhaseTesting && at.Phase != domain.BroadcastABPhaseWaitingWinner:
			return domain.BroadcastRefusalNoTest
		case at.AutomaticWinner:
			return domain.BroadcastRefusalAutomaticWinner
		case at.SampleIsAll:
			return domain.BroadcastRefusalSampleIsAll
		}
	case BroadcastActionDelete:
		allowed = in(domain.BroadcastStatusDraft, domain.BroadcastStatusCompleted, domain.BroadcastStatusFailed) || at.Status == domain.BroadcastStatusCancelled && at.Announced
		if allowed && (at.Running || at.Leaving) {
			return domain.BroadcastRefusalRunning
		}
	}
	if !allowed {
		return domain.BroadcastRefusalStatus
	}
	return ""
}
