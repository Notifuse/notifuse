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

//go:generate mockgen -destination mock_ports_test.go -package sending -self_package github.com/Notifuse/notifuse/internal/service/sending github.com/Notifuse/notifuse/internal/service/sending AdmissionStore,Builder,Workspaces,Notifications,Hints,AttemptStore,Transport,SweepStore,EffectStore,WorkIndex,QueueStore,ChainStore,Owners,ReturnStore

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
	// Build reads and computes only. A *domain.SendBuildError is final; any other error is a
	// temporary one.
	Build(ctx context.Context, request BuildRequest) (*BuiltEmail, error)
}

// BuildRequest is what an email is built from.
type BuildRequest struct {
	Workspace     *domain.Workspace
	IntegrationID string
	Provider      *domain.EmailProvider
	MessageID     string
	Contact       *domain.Contact
	Inputs        *domain.SendInputs
	// SenderByAddress asks for the very address the email was taken with. Without it, the
	// address of the same sender may have been corrected meanwhile.
	SenderByAddress bool
}

// BuiltEmail is an email ready for a provider, with what its history keeps of it.
type BuiltEmail struct {
	Request         domain.SendEmailProviderRequest
	SenderID        string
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
