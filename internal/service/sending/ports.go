// Package sending is the engine that sends the emails. An email is first taken: its request
// and its history are written in one transaction with whatever caused it. A worker then claims
// the request, builds the email, gives it to the provider and records the outcome.
//
// The rules that need no database are in the decision package. The writes are in
// internal/repository, behind Store.
package sending

import (
	"context"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
)

//go:generate mockgen -destination mock_ports_test.go -package sending -self_package github.com/Notifuse/notifuse/internal/service/sending github.com/Notifuse/notifuse/internal/service/sending AdmissionStore,Builder,Workspaces,Notifications,Hints,AttemptStore,Transport,SweepStore,MaintenanceStore,EffectStore,WorkIndex,QueueStore,ChainStore,Owners,ReturnStore,BroadcastStore,BroadcastControlStore,GlobalFeeds,Templates,GaugeStore,WorkspaceList

// AdmissionStore writes the emails the engine takes. Each write is one transaction, which
// refuses to start while the workspace is being upgraded (domain.ErrSendingDraining).
type AdmissionStore interface {
	// PreviewContact reads the contact an email will be sent to, as it will be once written.
	// It writes nothing. Contact is nil when the identifiers are refused, and the lookup tells
	// why.
	PreviewContact(ctx context.Context, workspaceID string, contact *domain.Contact, emailOnly bool) (domain.SendContactPreview, error)
	// ExternalIDState tells whether an email holds an external ID.
	ExternalIDState(ctx context.Context, workspaceID, externalID string) (domain.SendKeyState, error)
	// CountWaiting counts the direct emails that wait, up to limit.
	CountWaiting(ctx context.Context, workspaceID string, limit int) (int, error)
	NotificationSettings(ctx context.Context, workspaceID, notificationID string) (domain.SendNotificationSettings, error)
	// Admit writes a new email. It returns domain.ErrSendAdmissionRetry when a concurrent write
	// made it start on wrong grounds.
	Admit(ctx context.Context, workspaceID string, admission domain.SendAdmission) (domain.DirectSendResult, error)
	// Relaunch makes a failed email wait again. plan decides from what is stored, under lock:
	// an error of plan undoes everything and is returned as is.
	Relaunch(ctx context.Context, workspaceID, messageID string, waitingLimit int, plan func(domain.SendRelaunchState) (*domain.SendRequestPlan, error)) error
}

// Builder builds the emails.
type Builder interface {
	// Build computes, reads, and calls the data feed of a broadcast. A *domain.SendBuildError is final, a
	// *domain.ErrBroadcastCannotBuild pauses the broadcast, and any other error is a temporary one.
	Build(ctx context.Context, request BuildRequest) (*BuiltEmail, error)
}

// BuildRequest is what an email is built from.
type BuildRequest struct {
	Workspace     *domain.Workspace
	IntegrationID string
	Provider      *domain.EmailProvider
	MessageID     string
	Contact       *domain.Contact
	// Inputs is what the email was taken with. An email of a broadcast has none, and Broadcast instead.
	Inputs    *domain.SendInputs
	Broadcast *BroadcastEmail
	// SenderByAddress asks for the very address the email was taken with. Without it, the
	// address of the same sender may have been corrected meanwhile.
	SenderByAddress bool
}

// BroadcastEmail is what tells an email of a broadcast from the others.
type BroadcastEmail struct {
	BroadcastID string
	ListID      string
	Commercial  bool
	// Variation is the number of the variation it is made from, from 1.
	Variation int
	// ResumeSeq is how many times the broadcast had been resumed when the email was claimed.
	ResumeSeq int
}

// BuiltEmail is an email ready for a provider, with what its history keeps of it.
type BuiltEmail struct {
	Request         domain.SendEmailProviderRequest
	SenderID        string
	TemplateID      string
	TemplateVersion int64
	MessageData     domain.MessageData
	ChannelOptions  *domain.ChannelOptions
	OpensTracked    *bool
	ClicksTracked   *bool
}

// Workspaces reads a workspace, with its integrations.
type Workspaces interface {
	GetByID(ctx context.Context, id string) (*domain.Workspace, error)
}

// Notifications reads a transactional notification.
type Notifications interface {
	Get(ctx context.Context, workspaceID, id string) (*domain.TransactionalNotification, error)
}

// Hints tells the workers of every server that a workspace has work. A hint that is lost costs
// a minute: the workers also look at every workspace from time to time.
type Hints interface {
	WorkAdded(ctx context.Context, workspaceID string, role domain.SendRole) error
}

// Transport gives the emails to the providers.
type Transport interface {
	// Prepare completes an email: its text version and its signature. Its errors are those of
	// Builder.Build.
	Prepare(ctx context.Context, request *domain.SendEmailProviderRequest) error
	// Transmit calls the provider once. domain.ClassifySendError reads its error.
	Transmit(ctx context.Context, request domain.SendEmailProviderRequest) error
}

// AttemptStore writes what an attempt decides.
type AttemptStore interface {
	// LoadInputs reads what the email of a claim is built from.
	LoadInputs(ctx context.Context, workspaceID string, claim domain.SendClaim) (domain.SendAttemptInputs, error)
	// Authorize reads for the last time, under lock, what decides whether an email leaves, and
	// writes what decide answers. copies are the addresses in copy. It returns
	// domain.ErrSendLeaseLost and domain.ErrSendAlreadyAccepted without calling decide.
	Authorize(ctx context.Context, workspaceID string, claim domain.SendClaim, copies []string, decide func(domain.SendFinalCheck) domain.SendVerdict) (domain.SendVerdict, error)
	// Conclude writes the end of an attempt. An email its provider took is always recorded;
	// anything else needs the claim (domain.ErrSendLeaseLost), and an email that was not taken
	// meanwhile (domain.ErrSendAlreadyAccepted). update, when it is set, changes the state of
	// the integration in the same transaction. An email that was taken, or that may have been,
	// is recorded even when that change fails; a refusal is not.
	Conclude(ctx context.Context, workspaceID string, claim domain.SendClaim, conclusion domain.SendConclusion, update domain.IntegrationUpdate) error
	IntegrationStore
}

// IntegrationStore reads what the servers share about the integrations of a workspace.
type IntegrationStore interface {
	// IntegrationStates leaves out the integrations that were never used.
	IntegrationStates(ctx context.Context, workspaceID string, integrationIDs []string) (map[string]domain.IntegrationState, error)
	// IntegrationUsage returns what integrations sent in the last 24 hours, and since monthStart.
	IntegrationUsage(ctx context.Context, workspaceID string, integrationIDs []string, monthStart time.Time) (map[string]domain.IntegrationUsage, error)
}

// QueueStore reads the queue of a workspace.
type QueueStore interface {
	// Claim takes requests for one integration: first those whose attempt died, then those due.
	// decide says how many, from the state of the integration under lock. It returns
	// domain.ErrIntegrationBusy when another server holds that state for too long.
	Claim(ctx context.Context, workspaceID string, query domain.SendClaimQuery, decide func(domain.SendClaimable) domain.SendClaimVerdict) ([]domain.SendClaim, error)
	// ClaimWithoutIntegration takes requests that require an integration not in known, and
	// those of the roles without a chain.
	ClaimWithoutIntegration(ctx context.Context, workspaceID string, known []string, withoutChain []domain.SendRole, limit int) ([]domain.SendClaim, error)
	// NextDue tells when the workspace has work again.
	NextDue(ctx context.Context, workspaceID string, query domain.SendDueQuery) (domain.SendNextDue, error)
	IntegrationStore
}

// BroadcastStore writes the steps of the broadcasts. Each step is one transaction, which checks under lock
// that the run still holds the broadcast (domain.ErrBroadcastRunLost). Those that take allowed also check it
// there: they write nothing and return false when the step no longer applies.
type BroadcastStore interface {
	// ClaimBroadcast takes the broadcast that has been due for the longest, or returns nil.
	ClaimBroadcast(ctx context.Context, workspaceID string, lease, departureLease time.Duration) (*domain.BroadcastRun, error)
	// NextBroadcast returns in how long a broadcast is due, or 0 when none is.
	NextBroadcast(ctx context.Context, workspaceID string) (time.Duration, error)
	BroadcastState(ctx context.Context, workspaceID string, run domain.BroadcastRun) (domain.BroadcastState, error)
	BroadcastWork(ctx context.Context, workspaceID, broadcastID string) (domain.BroadcastWork, error)
	// DepartBroadcast copies the audience and starts the broadcast. It returns a
	// *domain.ErrBroadcastAudienceGone when the list or a segment no longer exists.
	DepartBroadcast(ctx context.Context, workspaceID string, run domain.BroadcastRun, departure domain.BroadcastDeparture) error
	FailBroadcast(ctx context.Context, workspaceID string, run domain.BroadcastRun, reason domain.BroadcastFailureReason) error
	// PauseBroadcastRun pauses the broadcast of a run. One that has no email left is lost instead: it only has to end.
	PauseBroadcastRun(ctx context.Context, workspaceID string, run domain.BroadcastRun, cause domain.BroadcastPauseCause) error
	CreateBroadcastEmails(ctx context.Context, workspaceID string, run domain.BroadcastRun, slice domain.BroadcastSlice, allowed func(domain.BroadcastState) bool) (bool, error)
	// RelaunchBroadcastEmails sends again the emails that failed or expired, among the next recipients.
	RelaunchBroadcastEmails(ctx context.Context, workspaceID string, run domain.BroadcastRun, slice domain.BroadcastSlice, allowed func(domain.BroadcastState) bool) (bool, error)
	EndBroadcastSample(ctx context.Context, workspaceID string, run domain.BroadcastRun, allowed func(domain.BroadcastState) bool) (bool, error)
	// BroadcastTestResults returns what each variation obtained, in their order.
	BroadcastTestResults(ctx context.Context, workspaceID string, run domain.BroadcastRun, variations int) ([]domain.BroadcastVariationResult, error)
	PickBroadcastWinner(ctx context.Context, workspaceID string, run domain.BroadcastRun, winner domain.BroadcastWinner, allowed func(domain.BroadcastState) bool) (bool, error)
	StopBroadcastCreation(ctx context.Context, workspaceID string, run domain.BroadcastRun, allowed func(domain.BroadcastState) bool) (bool, error)
	CancelBroadcastEmails(ctx context.Context, workspaceID string, run domain.BroadcastRun, limit int, allowed func(domain.BroadcastState) bool) (bool, error)
	// BroadcastOutcomes counts the emails by status, in JSON. It returns nil when no webhook asks for them.
	BroadcastOutcomes(ctx context.Context, workspaceID, broadcastID string) ([]byte, error)
	FinishBroadcast(ctx context.Context, workspaceID string, run domain.BroadcastRun, outcomes []byte, allowed func(domain.BroadcastState) bool) (bool, error)
	// EndBroadcastRun ends a run that went well, ReleaseBroadcast one that was cut short and does not count,
	// and RetryBroadcast one that failed. The broadcast is looked at again after the delay, or only once its
	// user acts when it is 0. None does anything when the run no longer holds the broadcast.
	EndBroadcastRun(ctx context.Context, workspaceID string, run domain.BroadcastRun, next time.Duration) error
	ReleaseBroadcast(ctx context.Context, workspaceID string, run domain.BroadcastRun, next time.Duration) error
	RetryBroadcast(ctx context.Context, workspaceID string, run domain.BroadcastRun, delay time.Duration) error
	// IntegrationUsage returns what integrations sent in the last 24 hours, and since monthStart.
	IntegrationUsage(ctx context.Context, workspaceID string, integrationIDs []string, monthStart time.Time) (map[string]domain.IntegrationUsage, error)
}

// BroadcastControlStore writes what the users ask of the broadcasts. Each write is one transaction that locks
// the broadcast, then calls allowed or change: an error of theirs undoes everything and is returned as is. A
// deleted broadcast is a *domain.ErrBroadcastNotFound.
type BroadcastControlStore interface {
	// ReadBroadcast reads a broadcast without a lock.
	ReadBroadcast(ctx context.Context, workspaceID, broadcastID string) (domain.BroadcastStanding, domain.BroadcastSettings, error)
	// ListName returns the name of a list, or "" when it does not exist.
	ListName(ctx context.Context, workspaceID, listID string) (string, error)
	// BroadcastUnfinished counts the emails that failed or expired, or were never created.
	BroadcastUnfinished(ctx context.Context, workspaceID, broadcastID string) (int, error)
	// CountAudience counts the contacts that a broadcast with this audience would be for.
	CountAudience(ctx context.Context, workspaceID string, audience domain.AudienceSettings, commercial bool) (int, error)
	// ScheduleBroadcast plans the start of a broadcast: at once when at is zero.
	ScheduleBroadcast(ctx context.Context, workspaceID, broadcastID string, at time.Time, change domain.BroadcastChange) error
	EditBroadcast(ctx context.Context, workspaceID, broadcastID string, change domain.BroadcastChange) error
	DraftBroadcast(ctx context.Context, workspaceID, broadcastID string, allowed func(domain.BroadcastStanding) error) error
	PauseBroadcast(ctx context.Context, workspaceID, broadcastID string, allowed func(domain.BroadcastStanding) error) error
	// ResumeBroadcast and RelaunchBroadcast give the emails that have no outcome validity to leave. A resume
	// writes the settings that change returns only when the broadcast had not started.
	ResumeBroadcast(ctx context.Context, workspaceID, broadcastID string, validity time.Duration, change domain.BroadcastChange) error
	RelaunchBroadcast(ctx context.Context, workspaceID, broadcastID string, validity time.Duration, allowed func(domain.BroadcastStanding) error) error
	CancelBroadcast(ctx context.Context, workspaceID, broadcastID string, allowed func(domain.BroadcastStanding) error) error
	// ChooseBroadcastWinner does nothing when templateID is already the winner.
	ChooseBroadcastWinner(ctx context.Context, workspaceID, broadcastID, templateID string, allowed func(domain.BroadcastStanding) error) error
	DeleteBroadcast(ctx context.Context, workspaceID, broadcastID string, allowed func(domain.BroadcastStanding) error) error
}

// GlobalFeeds reads the data feed that all the emails of a broadcast share. It returns nil when the feed is
// disabled.
type GlobalFeeds interface {
	FetchGlobal(ctx context.Context, settings *domain.GlobalFeedSettings, payload *domain.GlobalFeedRequestPayload) (map[string]interface{}, error)
}

// Templates reads the templates. A version 0 is the last one.
type Templates interface {
	GetTemplateByID(ctx context.Context, workspaceID, id string, version int64) (*domain.Template, error)
}

// ChainStore holds since when a chain cannot send.
type ChainStore interface {
	// WatchChain writes what decide answers, and asks for one alert per outage (an effect). It
	// reports whether it asked for one.
	WatchChain(ctx context.Context, workspaceID string, role domain.SendRole, integrationIDs []string, monthStart time.Time, decide func(domain.SendChainWatch) domain.SendChainVerdict) (bool, error)
}

// Owners writes to the owners of a workspace.
type Owners interface {
	// ChainDown tells them that no integration can send the emails of a role. It fails when
	// none of them could be told.
	ChainDown(ctx context.Context, workspaceID string, role domain.SendRole) error
}

// SweepStore finds the requests nobody will send.
type SweepStore interface {
	// SweepCandidates returns up to limit requests to look at.
	SweepCandidates(ctx context.Context, workspaceID string, limit int) ([]string, error)
	// SweepRequest reads one again, under lock, and writes what decide answers.
	SweepRequest(ctx context.Context, workspaceID, requestID string, decide func(domain.SendSweepState) domain.SendSweepVerdict) error
}

// MaintenanceStore deletes what nothing needs any more.
type MaintenanceStore interface {
	// Purge deletes up to limit rows of a table. It reports how many, and whether others can be left.
	Purge(ctx context.Context, workspaceID string, purge domain.SendPurge, limit int) (deleted int64, more bool, err error)
}

// ReturnStore applies what the providers report of the emails.
type ReturnStore interface {
	// HoldConnection waits for a connection of the workspace and keeps it until release. What is
	// done with a context that hold returns uses it.
	HoldConnection(ctx context.Context, workspaceID string) (hold func(context.Context) context.Context, release func(), err error)
	// ReturnedEmails reads the emails that events name, by id. Those it does not know are left out.
	ReturnedEmails(ctx context.Context, workspaceID string, ids []string) (map[string]domain.SendReturnedEmail, error)
	// KnownReturns tells which events were applied before.
	KnownReturns(ctx context.Context, workspaceID string, eventIDs []string) (map[string]bool, error)
	// ApplyReturn writes the whole of an event, once. It returns domain.ErrSendReturnRetry when it
	// can succeed later, and domain.ErrSendReturnTokenReused for a signature already used.
	ApplyReturn(ctx context.Context, workspaceID string, event domain.SendReturn) (domain.SendReturnOutcome, error)
	// Unsubscribe is ApplyReturn for an unsubscribe.
	Unsubscribe(ctx context.Context, workspaceID string, request domain.SendUnsubscribe) (domain.SendUnsubscribed, error)
}

// EffectStore holds the side effects of sending.
type EffectStore interface {
	// ClaimEffects takes up to limit effects of these kinds that are due.
	ClaimEffects(ctx context.Context, workspaceID string, kinds []domain.SendEffectKind, limit int) ([]domain.SendEffect, error)
	// ApplyEffect carries an effect out and ends it, in one transaction. It returns
	// domain.ErrSendLeaseLost when another worker holds the effect.
	ApplyEffect(ctx context.Context, workspaceID string, effect domain.SendEffect) error
	// ApplyEffects carries out effects of the timeline and of the outgoing webhooks in one
	// transaction: all of them, or none. It leaves out those that another worker holds.
	ApplyEffects(ctx context.Context, workspaceID string, effects []domain.SendEffect) error
	// ChainAlert reads the outage an alert is about, and FinishEffect ends the alert once it is
	// sent. Both return domain.ErrSendLeaseLost when another worker holds the effect.
	ChainAlert(ctx context.Context, workspaceID string, effect domain.SendEffect) (domain.SendChainAlert, error)
	FinishEffect(ctx context.Context, workspaceID string, effect domain.SendEffect) error
	RetryEffect(ctx context.Context, workspaceID string, effect domain.SendEffect, delay time.Duration) error
	// AbandonEffect deletes an effect that could not be carried out.
	AbandonEffect(ctx context.Context, workspaceID string, effect domain.SendEffect) error
}

// GaugeStore reads what the gauges show of a workspace.
type GaugeStore interface {
	SendGauges(ctx context.Context, workspaceID string) (domain.SendGauges, error)
	IntegrationStore
}

// WorkspaceList lists the workspaces.
type WorkspaceList interface {
	// SendActivity returns every workspace, and tells which have work due.
	SendActivity(ctx context.Context) ([]domain.SendWorkspaceActivity, error)
}

// WorkIndex tells which workspaces have work, for every server.
type WorkIndex interface {
	Hints
	// DueWorkspaces returns the workspaces with work due, and those nobody looked at for
	// staleAfter.
	DueWorkspaces(ctx context.Context, staleAfter time.Duration) ([]domain.SendWorkspaceWork, error)
	// Settle records that a workspace was looked at, and when it has work again. It does
	// nothing when work was announced since the workspace was read.
	Settle(ctx context.Context, work domain.SendWorkspaceWork, next domain.SendNextDue) error
}
