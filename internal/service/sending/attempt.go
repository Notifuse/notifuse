package sending

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math/rand/v2"
	"runtime/debug"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/idna"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service/sending/decision"
	"github.com/Notifuse/notifuse/pkg/logger"
)

const (
	// buildTimeout bounds what an attempt does before its last check.
	buildTimeout = 5 * time.Second
	// RecipientFeedTimeout is what a broadcast adds to it, for the data feed of the recipient.
	RecipientFeedTimeout = 10 * time.Second
	// authorizeTimeout bounds the last check.
	authorizeTimeout = 5 * time.Second
	// transmitTimeout bounds the call to the provider.
	transmitTimeout = 30 * time.Second
	// concludeTimeout bounds the write of the outcome, with all its tries.
	concludeTimeout = 5 * time.Second
	// chainTimeout bounds the search for another integration after a refusal.
	chainTimeout = time.Second

	// historyTextLength is the size of the text columns of the history.
	historyTextLength = 255
)

// Attempts runs the attempts: each one builds an email, gives it to its provider and writes
// the outcome.
type Attempts struct {
	store      AttemptStore
	builder    Builder
	transport  Transport
	workspaces Workspaces
	logger     logger.Logger
	secretKeys []string
}

// NewAttempts returns an Attempts. secretKeys are the key of the installation, then those it replaced: an
// email that waited while the key changed is still sealed with a former one.
func NewAttempts(store AttemptStore, builder Builder, transport Transport, workspaces Workspaces, logger logger.Logger, secretKeys ...string) *Attempts {
	return &Attempts{store: store, builder: builder, transport: transport, workspaces: workspaces, logger: logger, secretKeys: secretKeys}
}

// preparedEmail is an email built and ready for its provider.
type preparedEmail struct {
	// workspace and integration are the settings read just before the last check.
	workspace   *domain.Workspace
	integration *domain.Integration

	request        domain.SendEmailProviderRequest
	trace          domain.SendTrace
	channelOptions *domain.ChannelOptions
}

// Run runs one attempt to its end. claimedAt is a time before the claim, by the clock of this
// server. When ctx is cancelled, an email that has not started to leave is given back, and one
// that has goes on to its outcome.
func (a *Attempts) Run(ctx context.Context, workspaceID string, claim domain.SendClaim, claimedAt time.Time) {
	budget, cancel := context.WithDeadline(context.WithoutCancel(ctx), claimedAt.Add(decision.AttemptBudget))
	defer cancel()

	if conclusion, update := a.attempt(ctx, budget, workspaceID, claim); conclusion != nil {
		a.conclude(budget, workspaceID, claim, *conclusion, update)
	}
}

// attempt does everything but the write of the outcome. It returns nothing when the email is no longer
// ours, or when the last check wrote what became of it. A panic costs an attempt to this email, and nothing
// to the others.
func (a *Attempts) attempt(ctx, budget context.Context, workspaceID string, claim domain.SendClaim) (conclusion *domain.SendConclusion, update domain.IntegrationUpdate) {
	leaving := false
	defer func() {
		cause := recover()
		if cause == nil {
			return
		}
		// Its text can quote the data of the email: its type and where it comes from are enough.
		a.log(workspaceID, claim.Request).WithFields(map[string]interface{}{"panic": fmt.Sprintf("%T", cause), "stack": string(debug.Stack())}).
			Error("An attempt to send an email panicked")
		conclusion, update = retried(claim.Request, backoff(claim.Request), domain.DeferReasonTransientError), nil
		if leaving {
			conclusion = retried(claim.Request, backoff(claim.Request), domain.DeferReasonAmbiguousRetry)
			conclusion.Ambiguous, conclusion.IntegrationID = true, claim.IntegrationID
		}
	}()

	prepared, conclusion := a.prepare(ctx, budget, workspaceID, claim)
	if conclusion == nil {
		prepared, conclusion = a.authorize(ctx, budget, workspaceID, claim, prepared)
	}
	if prepared == nil || conclusion != nil {
		return conclusion, nil
	}
	attemptBeforeTransmit(ctx, claim.Request.ID)
	if ctx.Err() != nil {
		return givenBack(""), nil
	}
	leaving = true
	conclusion, update = a.transmit(budget, claim, prepared)
	attemptAfterTransmit(ctx, claim.Request.ID)
	return conclusion, update
}

// prepare builds the email. It returns no email when the contact is gone or has another
// address: the last check says what to do then.
func (a *Attempts) prepare(ctx, budget context.Context, workspaceID string, claim domain.SendClaim) (*preparedEmail, *domain.SendConclusion) {
	request := claim.Request
	timeout := buildTimeout
	if request.Source == domain.SendSourceBroadcast {
		timeout += RecipientFeedTimeout
	}
	buildCtx, cancel := workingContext(ctx, budget, timeout)
	defer cancel()

	workspace, err := a.workspaces.GetByID(buildCtx, workspaceID)
	if err != nil {
		return nil, a.interrupted(ctx, request, "failed to get workspace", err)
	}
	integration, place, conclusion := claimedIntegration(workspace, claim)
	if conclusion != nil {
		return nil, conclusion
	}
	provider := &integration.EmailProvider

	stored, err := a.store.LoadInputs(buildCtx, workspaceID, claim)
	if err != nil {
		return nil, a.interrupted(ctx, request, "failed to read the email", err)
	}
	if stored.Contact == nil || !strings.EqualFold(stored.Contact.Email, request.ContactEmail) {
		return nil, nil // nothing is built for another address, even if the contact takes the first one back
	}
	build := BuildRequest{
		Workspace: workspace, IntegrationID: claim.IntegrationID, Provider: provider, MessageID: request.ID, Contact: stored.Contact,
		// A fallback, or an integration that may have been one, can hold another address under the
		// same sender.
		SenderByAddress: request.ForcedIntegrationID == "" && (place > 0 || request.PinnedIntegrationID != ""),
	}
	if request.Source == domain.SendSourceBroadcast {
		build.Broadcast = &BroadcastEmail{
			BroadcastID: request.SourceID, ListID: request.ListID, Commercial: request.Commercial, Variation: request.Variation, ResumeSeq: request.ResumeSeq,
		}
	} else if build.Inputs, err = openInputs(stored.Sealed, request.ID, a.secretKeys); err != nil {
		a.log(workspaceID, request).WithField("error", err.Error()).Error("The inputs of an email cannot be read")
		return nil, failed(domain.NotSentCauseBuildError)
	}

	built, err := a.builder.Build(buildCtx, build)
	if err == nil {
		err = a.transport.Prepare(buildCtx, &built.Request)
	}
	var final *domain.SendBuildError
	if errors.As(err, &final) {
		// The error can quote the data of the template: the cause is enough for the log.
		a.log(workspaceID, request).WithField("cause", string(final.Cause)).Warn("An email cannot be built")
		conclusion := failed(final.Cause)
		conclusion.Detail = historyText(final.Error())
		conclusion.FromContent = request.Source == domain.SendSourceBroadcast
		return nil, conclusion
	}
	var cannotBuild *domain.ErrBroadcastCannotBuild
	if errors.As(err, &cannotBuild) && ctx.Err() == nil {
		a.log(workspaceID, request).WithField("cause", string(cannotBuild.Cause)).Warn("The emails of a broadcast cannot be built, it is paused")
		conclusion := givenBack("")
		conclusion.PauseBroadcast = cannotBuild.Cause
		return nil, conclusion
	}
	if err != nil {
		return nil, a.interrupted(ctx, request, "failed to build the email", err)
	}

	built.Request.ExactOutcome = true
	from := built.Request.FromAddress
	if build.Inputs != nil {
		// The address the email was taken with: that of its sender can be corrected meanwhile.
		from = build.Inputs.Envelope.SenderEmail
	}
	built.Request.SMTPMessageID = smtpMessageID(provider.Kind, request.ID, from)
	return &preparedEmail{
		request:        built.Request,
		channelOptions: built.ChannelOptions,
		trace: domain.SendTrace{
			SMTPMessageID: built.Request.SMTPMessageID, TemplateID: built.TemplateID, TemplateVersion: built.TemplateVersion, MessageData: built.MessageData,
			SecretKey: workspace.Settings.SecretKey, OpensTracked: built.OpensTracked, ClicksTracked: built.ClicksTracked,
		},
	}, nil
}

// claimedIntegration returns the integration an email was claimed for, when the settings still
// send it there, with its place in the chain. Otherwise the email goes back to the queue at no
// cost, and the next claim chooses again; it fails when nothing is left to choose.
func claimedIntegration(workspace *domain.Workspace, claim domain.SendClaim) (*domain.Integration, int, *domain.SendConclusion) {
	var integration *domain.Integration
	place := 0
	if required := claim.Request.RequiredIntegrationID(); required != "" {
		integration = workspace.GetIntegrationByID(required)
		if integration == nil || integration.Type != domain.IntegrationTypeEmail {
			return nil, 0, failed(domain.NotSentCauseIntegrationDeleted)
		}
		if integration.EmailProvider.Kind.IsRetired() {
			return nil, 0, failed(domain.NotSentCauseProviderRetired)
		}
	} else {
		chain := workspace.SendChain(claim.Request.Role)
		if len(chain) == 0 {
			return nil, 0, failed(workspace.NoChainCause(claim.Request.Role))
		}
		place = slices.Index(integrationIDs(chain), claim.IntegrationID)
		if place < 0 {
			return nil, 0, givenBack("")
		}
		integration = chain[place]
	}
	switch {
	case integration.SendingSettings().Disabled:
		return nil, 0, givenBack(domain.DeferReasonIntegrationDisabled)
	case integration.ID != claim.IntegrationID:
		return nil, 0, givenBack("") // it was unknown when the email was claimed
	}
	return integration, place, nil
}

// authorize runs the last check. It returns nothing when the attempt is over.
func (a *Attempts) authorize(ctx, budget context.Context, workspaceID string, claim domain.SendClaim, prepared *preparedEmail) (*preparedEmail, *domain.SendConclusion) {
	attemptBeforeAuthorize(ctx, claim.Request.ID)
	var copies []string
	if prepared != nil {
		copies = append(copies, prepared.request.EmailOptions.CC...)
		copies = append(copies, prepared.request.EmailOptions.BCC...)
	}
	checkCtx, cancel := workingContext(ctx, budget, authorizeTimeout)
	defer cancel()
	if prepared != nil {
		// The settings may have changed while the email was built.
		workspace, err := a.workspaces.GetByID(checkCtx, workspaceID)
		if err != nil {
			return nil, a.interrupted(ctx, claim.Request, "failed to get workspace", err)
		}
		integration, _, conclusion := claimedIntegration(workspace, claim)
		if conclusion != nil {
			return nil, conclusion
		}
		prepared.workspace, prepared.integration = workspace, integration
	}
	verdict, err := a.store.Authorize(checkCtx, workspaceID, claim, copies, func(check domain.SendFinalCheck) domain.SendVerdict {
		return decideDeparture(claim, check, prepared)
	})
	switch {
	case errors.Is(err, domain.ErrSendLeaseLost), errors.Is(err, domain.ErrSendAlreadyAccepted):
		return nil, nil
	case err != nil:
		return nil, a.interrupted(ctx, claim.Request, "failed to check the email", err)
	case verdict.Conclusion != nil:
		countAttempt(workspaceID, claim.Request.Role, claim.Provider, *verdict.Conclusion)
		return nil, nil
	case verdict.Trace == nil:
		return nil, nil
	}
	return prepared, nil
}

// decideDeparture says whether an email leaves. When it does, the recipients it may not go to
// are removed from prepared.
func decideDeparture(claim domain.SendClaim, check domain.SendFinalCheck, prepared *preparedEmail) domain.SendVerdict {
	request := claim.Request
	conclude := func(conclusion *domain.SendConclusion) domain.SendVerdict {
		return domain.SendVerdict{Conclusion: conclusion}
	}
	switch {
	case check.ContactGone:
		return conclude(&domain.SendConclusion{Status: domain.MessageStatusSkipped, Cause: domain.NotSentCauseContactDeleted, EraseContent: true})
	case check.AddressChanged:
		return conclude(&domain.SendConclusion{Status: domain.MessageStatusSkipped, Cause: domain.NotSentCauseAddressChanged, EraseContent: true})
	case request.Source == domain.SendSourceBroadcast && !decision.BroadcastLetsLeave(check.BroadcastStatus, check.BroadcastResumeSeq, request.ResumeSeq):
		return conclude(givenBack("")) // it waits with its broadcast, or leaves with the content of the resume
	case !decision.CanTransmit(check.Now, check.ExpiresAt, check.ExpiresAt):
		return conclude(&domain.SendConclusion{Status: domain.MessageStatusExpired, Cause: domain.NotSentCauseExpired})
	case !decision.CanTransmit(check.Now, check.LeaseUntil, check.LeaseUntil), prepared == nil:
		return conclude(retried(request, backoff(request), domain.DeferReasonTransientError))
	}

	skip := func(cause domain.NotSentCause) domain.SendVerdict {
		return conclude(&domain.SendConclusion{Status: domain.MessageStatusSkipped, Cause: cause})
	}
	if cause := prepared.removeBlocked(request, check); cause != "" {
		return skip(cause)
	}
	if request.Source == domain.SendSourceAutomation && !journeyLetsEmailLeave(check) {
		return skip(domain.NotSentCauseAutomationExited)
	}
	probeToken := ""
	if claim.Probe {
		probeToken = request.ClaimToken
	}
	if reason := decision.LetsLeave(check.Integration, probeToken); reason != "" {
		return conclude(givenBack(reason)) // it stopped since the claim: another one can take the email
	}
	trace := prepared.trace
	trace.ChannelOptions = prepared.channelOptions
	return domain.SendVerdict{Trace: &trace}
}

// journeyLetsEmailLeave reports whether the journey of an email still wants it: it goes on, or
// it ended by itself after this email.
func journeyLetsEmailLeave(check domain.SendFinalCheck) bool {
	if check.ReplyPending {
		return false
	}
	switch check.JourneyStatus {
	case domain.ContactAutomationStatusActive, domain.ContactAutomationStatusCompleted:
		return true
	}
	return false
}

// removeBlocked takes the recipients that may not be written to out of the email. It returns
// why the email is skipped, when there is nobody left.
func (p *preparedEmail) removeBlocked(request domain.SendRequest, check domain.SendFinalCheck) domain.NotSentCause {
	main := blockOf(request, check)
	cause := domain.NotSentCause(main)
	if main == decision.RecipientOutsideAudience {
		cause = check.OutsideAudience
	}
	var removed []domain.RemovedRecipient
	allowedAmong := func(copies []string) []string {
		var allowed []string
		for _, address := range copies {
			if check.Addresses[address].HardBounced {
				removed = append(removed, domain.RemovedRecipient{Address: address, Cause: domain.NotSentCauseHardBounce})
				continue
			}
			allowed = append(allowed, address)
		}
		return allowed
	}
	options := &p.request.EmailOptions
	cc, bcc := allowedAmong(options.CC), allowedAmong(options.BCC)
	// The history keeps every copy the email goes to, even one that takes the main place below: what
	// comes back about it is found there.
	told := domain.ChannelOptions{CC: cc, BCC: bcc}
	if decision.SkipWithoutRecipient(main == decision.RecipientAllowed, len(cc)+len(bcc)) {
		return cause
	}
	if main != decision.RecipientAllowed {
		removed = append(removed, domain.RemovedRecipient{Address: p.request.To, Cause: cause})
		switch {
		case p.request.Provider.Kind == domain.EmailProviderKindSMTP:
			p.request.To = ""
			p.request.EnvelopeRecipients = append(append([]string{}, cc...), bcc...)
		// The other providers require a main recipient.
		case len(cc) > 0:
			p.request.To, cc = cc[0], cc[1:]
		case len(bcc) == 1:
			p.request.To, bcc = bcc[0], nil
		default:
			// As the main recipient, a hidden copy would be shown to the others.
			return cause
		}
	}
	if len(removed) == 0 {
		return ""
	}
	options.CC, options.BCC = cc, bcc
	kept := domain.ChannelOptions{}
	if p.channelOptions != nil {
		kept = *p.channelOptions
	}
	kept.CC, kept.BCC, kept.RemovedRecipients = told.CC, told.BCC, removed
	p.channelOptions = &kept
	return ""
}

// blockOf returns why the main recipient of an email may not receive it.
func blockOf(request domain.SendRequest, check domain.SendFinalCheck) decision.RecipientBlock {
	category := decision.CategoryCommercial
	if !request.Commercial {
		category = decision.CategoryNonCommercialBroadcast
		if request.Role == domain.SendRoleTransactional {
			category = decision.CategoryTransactional
		}
	}
	address := check.Addresses[request.ContactEmail]
	state := decision.RecipientState{
		HardBounced: address.HardBounced, Complained: address.Complained, SoftBounceBlocked: address.SoftBounceBlocked,
		OverridesHardBounce: request.OverrideHardBounce, OutsideAudience: check.OutsideAudience != "",
		Unsubscribed: decision.Unsubscribed(check.ListStatus, check.KeptListStatus),
	}
	return decision.Authorize(category, state)
}

// transmit calls the provider, once, and returns what to write about the email and about its
// integration.
func (a *Attempts) transmit(budget context.Context, claim domain.SendClaim, prepared *preparedEmail) (*domain.SendConclusion, domain.IntegrationUpdate) {
	deadline, _ := budget.Deadline()
	callCtx, cancel := context.WithDeadline(budget, deadline.Add(-concludeTimeout))
	defer cancel()
	callCtx, cancelCall := context.WithTimeout(callCtx, transmitTimeout)
	defer cancelCall()

	request := prepared.request
	var captured string
	request.CapturedMessageID = &captured
	attempt := domain.ClassifySendError(a.transport.Transmit(callCtx, request))
	next := chainStep{}
	if decision.AfterAttempt(attempt.Phase, attempt.Target) == decision.OutcomeNextProvider && claim.Request.RequiredIntegrationID() == "" {
		next = a.nextPlace(budget, claim, prepared)
	}
	conclusion := afterAttempt(claim, attempt, next)
	if captured != "" {
		conclusion.ProviderMessageID = captured
		if stored := domain.SESStoredMessageID(captured); len(stored) <= historyTextLength {
			conclusion.SMTPMessageID = stored
		}
	}
	answer := decision.ProviderAnswer{Phase: attempt.Phase, Target: attempt.Target, RetryAfter: attempt.RetryAfter, ConfiguredRate: prepared.integration.SendRate()}
	if claim.Probe {
		answer.ProbeToken = claim.Request.ClaimToken
	}
	return conclusion, func(state domain.IntegrationState) (domain.IntegrationState, bool) {
		return decision.AfterAnswer(state, answer)
	}
}

// chainStep is where an email that was refused goes next: a place of its chain, at once or
// after a delay. A nil place leaves it where it is.
type chainStep struct {
	place *int
	now   bool
}

// nextPlace looks for the integration that takes over in the chain. Without the state of the
// others, the email waits before it tries the next one.
func (a *Attempts) nextPlace(budget context.Context, claim domain.SendClaim, prepared *preparedEmail) chainStep {
	ctx, cancel := context.WithTimeout(budget, chainTimeout)
	defer cancel()
	chain := prepared.workspace.SendChain(claim.Request.Role)
	place := slices.Index(integrationIDs(chain), claim.IntegrationID)
	ready := make([]bool, len(chain))
	states, err := a.store.IntegrationStates(ctx, prepared.workspace.ID, integrationIDs(chain))
	if err == nil {
		var left map[string]int64
		if left, err = newLimits(a.store).remaining(ctx, prepared.workspace, chain); err == nil {
			ready = readyPlaces(chain, states, left)
		}
	}
	if err != nil {
		a.log(prepared.workspace.ID, claim.Request).WithField("error", err.Error()).Warn("Failed to look for another integration, the email waits before it tries it")
	}
	next, now := decision.NextPlace(place, ready)
	return chainStep{place: &next, now: now}
}

// afterAttempt returns what an answer of the provider leads to.
func afterAttempt(claim domain.SendClaim, attempt *domain.SendAttemptError, next chainStep) *domain.SendConclusion {
	request := claim.Request
	outcome := decision.AfterAttempt(attempt.Phase, attempt.Target)
	var conclusion *domain.SendConclusion
	switch outcome {
	case decision.OutcomeSent:
		return &domain.SendConclusion{Status: domain.MessageStatusSent, IntegrationID: claim.IntegrationID}
	case decision.OutcomeFailed:
		cause := domain.NotSentCauseBuildError
		switch {
		case attempt.Target == domain.RefusalTargetRecipient:
			cause = domain.NotSentCauseRecipientRefused
		case attempt.Code != 0:
			cause = domain.NotSentCauseProviderRefused
		}
		conclusion = failed(cause)
	case decision.OutcomeDeferred:
		conclusion = &domain.SendConclusion{
			RetryIn:     decision.RetryDelay(attempt.RetryAfter, decision.Backoff(request.Source, request.Attempts), jitter(request)),
			DeferReason: domain.DeferReasonRateLimit,
		}
		if attempt.Target == domain.RefusalTargetDailyQuota {
			// The integration is stopped with the same write: a fallback can take the email at
			// once, and one that has to leave by this integration waits for it.
			conclusion = &domain.SendConclusion{DeferReason: domain.DeferReasonDailyQuota}
		}
	default:
		reason := domain.DeferReasonTransientError
		// Greylisting and a refusal without a known cause tie the email to nothing: they are
		// certain.
		ambiguous := outcome == decision.OutcomeSameProvider && !(attempt.Phase == domain.AttemptPhaseRefused &&
			(attempt.Target == domain.RefusalTargetLocal || attempt.Target == domain.RefusalTargetUnknown))
		if ambiguous {
			reason = domain.DeferReasonAmbiguousRetry
		}
		conclusion = retried(request, decision.RetryDelay(attempt.RetryAfter, decision.Backoff(request.Source, request.Attempts), jitter(request)), reason)
		conclusion.Ambiguous = ambiguous
		if next.place != nil && conclusion.Status == "" {
			conclusion.ChainPlace = next.place
			if next.now {
				conclusion.RetryIn = 0
			}
		}
	}
	conclusion.FreeAttempt = decision.AttemptCost(outcome) == 0
	conclusion.IntegrationID = claim.IntegrationID
	conclusion.Detail = historyText(attempt.Error())
	if attempt.AddressUnknown {
		conclusion.RefusedAddress = attempt.Recipient
	}
	return conclusion
}

// conclude writes the end of an attempt, and tries again while it has time. An email that was
// taken and could not be recorded is sent again once its lease ends.
func (a *Attempts) conclude(budget context.Context, workspaceID string, claim domain.SendClaim, conclusion domain.SendConclusion, update domain.IntegrationUpdate) {
	ctx, cancel := context.WithTimeout(budget, concludeTimeout)
	defer cancel()
	for wait := 100 * time.Millisecond; ; wait = min(2*wait, time.Second) {
		err := a.store.Conclude(ctx, workspaceID, claim, conclusion, update)
		if err == nil {
			countAttempt(workspaceID, claim.Request.Role, claim.Provider, conclusion)
			return
		}
		if errors.Is(err, domain.ErrSendLeaseLost) || errors.Is(err, domain.ErrSendAlreadyAccepted) {
			return
		}
		if conclusion.PauseBroadcast != "" {
			// The attempt counts: it would otherwise call the data feed again and again.
			conclusion = *a.interrupted(ctx, claim.Request, "failed to pause the broadcast", err)
		}
		select {
		case <-ctx.Done():
			a.log(workspaceID, claim.Request).WithFields(map[string]interface{}{"error": err.Error(), "outcome": string(conclusion.Status)}).
				Error("Failed to record the outcome of an email, it is tried again when its lease ends")
			return
		case <-time.After(wait):
		}
	}
}

// interrupted returns what to write after a failure that can pass, on our side. An attempt that a stop
// or the upgrade of the workspace interrupted costs nothing.
func (a *Attempts) interrupted(ctx context.Context, request domain.SendRequest, step string, err error) *domain.SendConclusion {
	if ctx.Err() != nil || errors.Is(err, domain.ErrSendingDraining) {
		return givenBack("")
	}
	conclusion := retried(request, backoff(request), domain.DeferReasonTransientError)
	conclusion.Detail = historyText(fmt.Sprintf("%s: %s", step, err))
	return conclusion
}

func (a *Attempts) log(workspaceID string, request domain.SendRequest) logger.Logger {
	return a.logger.WithFields(map[string]interface{}{"workspace_id": workspaceID, "message_id": request.ID, "attempt": request.Attempts})
}

// workingContext returns a context for what comes before the provider is called: it ends with
// ctx, after timeout, and with the budget of the attempt.
func workingContext(ctx, budget context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	deadline, _ := budget.Deadline()
	if end := time.Now().Add(timeout); end.Before(deadline) {
		deadline = end
	}
	return context.WithDeadline(ctx, deadline)
}

func failed(cause domain.NotSentCause) *domain.SendConclusion {
	return &domain.SendConclusion{Status: domain.MessageStatusFailed, Cause: cause}
}

// givenBack puts an email that has not left back in the queue, due now, at no cost: a stop
// interrupted its attempt, or its integration no longer takes it.
func givenBack(reason domain.DeferReason) *domain.SendConclusion {
	return &domain.SendConclusion{FreeAttempt: true, DeferReason: reason}
}

// retried makes an email wait for its next attempt, or fails it when it was the last.
func retried(request domain.SendRequest, delay time.Duration, reason domain.DeferReason) *domain.SendConclusion {
	if request.Attempts >= request.MaxAttempts {
		return failed(domain.NotSentCauseMaxAttemptsExhausted)
	}
	return &domain.SendConclusion{RetryIn: delay, DeferReason: reason}
}

func backoff(request domain.SendRequest) time.Duration {
	return decision.RetryDelay(0, decision.Backoff(request.Source, request.Attempts), jitter(request))
}

// jitter returns the random part of a delay.
func jitter(request domain.SendRequest) time.Duration {
	return rand.N(decision.Backoff(request.Source, request.Attempts)/2 + 1)
}

// smtpMessageID returns the Message-ID an email carries, when we choose it: the same at each
// attempt, so that a mailbox that got the email twice can tell.
func smtpMessageID(kind domain.EmailProviderKind, messageID, from string) string {
	if kind != domain.EmailProviderKindSMTP && !domain.ProviderSetsOwnMessageID(kind) {
		return ""
	}
	if at := strings.LastIndex(from, "@"); at >= 0 {
		if host, err := idna.Lookup.ToASCII(from[at+1:]); err == nil {
			from = from[:at+1] + host // a Message-ID is only ASCII
		}
	}
	value := domain.RFCMessageIDValue(messageID, from)
	ascii := strings.IndexFunc(value, func(r rune) bool { return r > unicode.MaxASCII }) < 0
	if ascii && len(value) <= historyTextLength {
		return value
	}
	_, host, _ := strings.Cut(value, "@")
	sum := sha256.Sum256([]byte(host))
	return messageID + "@" + hex.EncodeToString(sum[:])
}

// historyText makes a text the history can always hold: a write that it made fail would send
// an email again.
func historyText(text string) string {
	text = strings.ReplaceAll(strings.ToValidUTF8(text, ""), "\x00", "")
	if utf8.RuneCountInString(text) <= historyTextLength {
		return text
	}
	return string([]rune(text)[:historyTextLength])
}
