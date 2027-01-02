package domain

import (
	"errors"
	"time"
)

// BroadcastRefusal is why something asked of a broadcast is refused.
type BroadcastRefusal string

const (
	// BroadcastRefusalStatus is a broadcast whose status does not allow it.
	BroadcastRefusalStatus BroadcastRefusal = "status"
	// BroadcastRefusalHasEmails is a broadcast that cannot be a draft again: some of its emails exist.
	BroadcastRefusalHasEmails BroadcastRefusal = "has_emails"
	// BroadcastRefusalNoCopy is a resume or a relaunch without the copy of the audience.
	BroadcastRefusalNoCopy BroadcastRefusal = "no_copy"
	// BroadcastRefusalNoDate is a resume of a broadcast that never started and has no date to start at.
	BroadcastRefusalNoDate BroadcastRefusal = "no_date"
	// BroadcastRefusalNothingToRelaunch is a relaunch of a broadcast whose emails were all sent.
	BroadcastRefusalNothingToRelaunch BroadcastRefusal = "nothing_to_relaunch"
	// BroadcastRefusalNoTest is a winner chosen for a broadcast that has no test, or whose test is over.
	BroadcastRefusalNoTest BroadcastRefusal = "no_test"
	// BroadcastRefusalAutomaticWinner is a winner chosen by hand while the engine chooses it.
	BroadcastRefusalAutomaticWinner BroadcastRefusal = "automatic_winner"
	// BroadcastRefusalSampleIsAll is a winner chosen when nobody is left to receive it.
	BroadcastRefusalSampleIsAll BroadcastRefusal = "sample_is_all"
	// BroadcastRefusalWinnerChosen is a winner chosen when there is another one.
	BroadcastRefusalWinnerChosen BroadcastRefusal = "winner_chosen"
	// BroadcastRefusalNoIntegration is a broadcast scheduled while one of the roles has no integration
	// in use.
	BroadcastRefusalNoIntegration BroadcastRefusal = "no_integration"
	// BroadcastRefusalFrozen is a change, once the broadcast started, of what decides who receives it.
	BroadcastRefusalFrozen BroadcastRefusal = "frozen"
	// BroadcastRefusalRunning is a broadcast that is being worked on, or one of whose emails is leaving.
	BroadcastRefusalRunning BroadcastRefusal = "running"
)

// ErrBroadcastActionRefused is returned when something asked of a broadcast is refused because of
// where the broadcast is.
type ErrBroadcastActionRefused struct {
	Reason BroadcastRefusal
	// Status is the one that refused.
	Status BroadcastStatus
}

func (e *ErrBroadcastActionRefused) Error() string {
	return "the broadcast refuses this action: " + string(e.Reason)
}

// ErrBroadcastRunLost ends a run that no longer holds its broadcast: its lease ended, or a user acted
// on the broadcast. It wrote nothing.
var ErrBroadcastRunLost = errors.New("the broadcast is no longer held by this run")

// ErrBroadcastAudienceGone ends a departure whose list or one of whose segments no longer exists.
type ErrBroadcastAudienceGone struct {
	Reason BroadcastFailureReason
}

func (e *ErrBroadcastAudienceGone) Error() string {
	return "the audience of the broadcast cannot be read: " + string(e.Reason)
}

// ErrBroadcastCannotBuild is an email of a broadcast that cannot be built, for a reason all the others
// share: the broadcast pauses.
type ErrBroadcastCannotBuild struct {
	Cause BroadcastPauseCause
	Err   error
}

func (e *ErrBroadcastCannotBuild) Error() string {
	return "the emails of the broadcast cannot be built (" + string(e.Cause) + "): " + e.Err.Error()
}

func (e *ErrBroadcastCannotBuild) Unwrap() error { return e.Err }

// BroadcastRun is a run that holds a broadcast, until its lease ends.
type BroadcastRun struct {
	BroadcastID string
	Token       string
	// Failures counts the runs in a row that did nothing useful, this one included.
	Failures int
}

// BroadcastDeparture is what starting a broadcast needs, beyond the broadcast.
type BroadcastDeparture struct {
	// Timezone is the one of the workspace, for the annotation of its charts.
	Timezone string
	// Within is how long the copy of the audience can take: its transaction is cut after that, so
	// that it ends before the lease of the run.
	Within time.Duration
}

// BroadcastState is a broadcast as its run reads it.
type BroadcastState struct {
	Name         string
	Status       BroadcastStatus
	Phase        BroadcastABPhase
	Copied       bool
	Commercial   bool
	Audience     AudienceSettings
	Test         BroadcastTestSettings
	DepartureSeq int
	ResumeSeq    int
	// Due tells that a scheduled broadcast can start, and Late that its time was more than a day ago.
	Due, Late bool
	// Lasted is how long it has been sending, and Tested how long its test has, pauses left out.
	Lasted time.Duration
	Tested time.Duration
	// CreationStopped tells that it lasted as long as it can, and Ended that its end was announced.
	CreationStopped bool
	Ended           bool
	// Winner is the template of the variation everyone else receives.
	Winner      string
	Relaunching bool
	// RelaunchedTo is the last rank a relaunch looked at, -1 before the first one.
	RelaunchedTo int
}

// BroadcastWork is what is left of a broadcast.
type BroadcastWork struct {
	SampleLeft bool
	OthersLeft bool
	// Ready emails could leave now or are leaving, Open ones have no outcome yet, and Cancellable
	// ones are held by no attempt.
	Ready       int
	Open        int
	Cancellable int
}

// HasTest reports whether part of the audience receives several variations before everyone else
// receives one.
func (s BroadcastState) HasTest() bool { return s.Test.Enabled && len(s.Test.Variations) > 1 }

// WinnerVariation is the number of the variation everyone else receives, from 1, or 0 while there is
// none.
func (s BroadcastState) WinnerVariation() int {
	if !s.HasTest() {
		return 1
	}
	for i, variation := range s.Test.Variations {
		if s.Winner != "" && variation.TemplateID == s.Winner {
			return i + 1
		}
	}
	return 0
}

// BroadcastSlice is a step that writes several emails of a broadcast.
type BroadcastSlice struct {
	// Limit is how many emails it writes at most.
	Limit int
	// Sample asks for the recipients of the test rather than the others.
	Sample bool
	// Ranks is how many recipients a relaunch looks at.
	Ranks int

	Priority    int
	MaxAttempts int
	Validity    time.Duration
}

// BroadcastVariationResult is what a variation of a test obtained, among its emails that were sent.
type BroadcastVariationResult struct {
	Opened, OpensTracked   int64
	Clicked, ClicksTracked int64
}

// BroadcastWinner is the variation everyone else receives, and who chose it.
type BroadcastWinner struct {
	TemplateID string
	Origin     BroadcastWinnerOrigin
}

// BroadcastStanding is what decides whether an action on a broadcast is accepted.
type BroadcastStanding struct {
	Status BroadcastStatus
	Phase  BroadcastABPhase
	// Copied tells that the copy of its audience exists.
	Copied bool
	// HasEmails tells that at least one of its emails was created.
	HasEmails bool
	// Dated tells that it has a date to start at.
	Dated bool
	// Unfinished tells that one of them failed or expired, or was never created.
	Unfinished bool
	// Announced tells that the end of a cancelled broadcast was announced.
	Announced bool
	// Running tells that a run holds it, and Leaving that an attempt holds one of its emails.
	Running bool
	Leaving bool
	// AutomaticWinner tells that the engine chooses the winner, and SampleIsAll that its test has
	// the whole audience.
	AutomaticWinner bool
	SampleIsAll     bool
}

// BroadcastSettings is what a user sets of a broadcast.
type BroadcastSettings struct {
	Name         string
	Commercial   bool
	Audience     AudienceSettings
	Test         BroadcastTestSettings
	UTM          *UTMParameters
	DataFeed     *DataFeedSettings
	TrackingMode string
	Metadata     MapOfAny
	// Winner is the template of the variation that won the test, or "".
	Winner string
}

// BroadcastChange decides on a change from what is stored, under lock. It returns the settings to store.
type BroadcastChange func(BroadcastStanding, BroadcastSettings) (BroadcastSettings, error)
