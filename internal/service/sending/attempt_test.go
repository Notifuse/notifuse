package sending

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service/sending/decision"
)

type attemptMocks struct {
	store      *MockAttemptStore
	builder    *MockBuilder
	transport  *MockTransport
	workspaces *MockWorkspaces
	attempts   *Attempts
	check      domain.SendFinalCheck
	// update is what the last conclusion does to the integration.
	update domain.IntegrationUpdate
	states map[string]domain.IntegrationState
}

func newAttemptMocks(t *testing.T, workspace *domain.Workspace) *attemptMocks {
	ctrl := gomock.NewController(t)
	m := &attemptMocks{store: NewMockAttemptStore(ctrl), builder: NewMockBuilder(ctrl), transport: NewMockTransport(ctrl), workspaces: NewMockWorkspaces(ctrl)}
	m.attempts = NewAttempts(m.store, m.builder, m.transport, m.workspaces, testLogger(), testSecret)
	m.workspaces.EXPECT().GetByID(gomock.Any(), testWorkspace).Return(workspace, nil).AnyTimes()
	m.store.EXPECT().IntegrationStates(gomock.Any(), testWorkspace, gomock.Any()).DoAndReturn(func(context.Context, string, []string) (map[string]domain.IntegrationState, error) {
		return m.states, nil
	}).AnyTimes()
	now := time.Now()
	m.check = domain.SendFinalCheck{Now: now, ExpiresAt: now.Add(time.Hour), LeaseUntil: now.Add(80 * time.Second)}
	return m
}

func (m *attemptMocks) loads(t *testing.T, request domain.SendRequest, contact *domain.Contact) {
	m.store.EXPECT().LoadInputs(gomock.Any(), testWorkspace, gomock.Any()).
		Return(domain.SendAttemptInputs{Sealed: sealedInputs(t, request), Contact: contact}, nil)
}

func (m *attemptMocks) builds() {
	m.builder.EXPECT().Build(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, request BuildRequest) (*BuiltEmail, error) {
		return &BuiltEmail{
			Request: domain.SendEmailProviderRequest{
				MessageID: request.MessageID, FromAddress: "hello@corrected.example", To: request.Contact.Email, Provider: request.Provider,
				EmailOptions: request.Inputs.Envelope.Options,
			},
			TemplateVersion: 3, MessageData: domain.MessageData{Data: domain.MapOfAny{"code": "1234"}},
		}, nil
	})
	m.transport.EXPECT().Prepare(gomock.Any(), gomock.Any()).Return(nil)
}

// authorizes plays the last check with m.check, and returns where its verdict is kept.
func (m *attemptMocks) authorizes() *domain.SendVerdict {
	verdict := &domain.SendVerdict{}
	m.store.EXPECT().Authorize(gomock.Any(), testWorkspace, gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, _ string, _ domain.SendClaim, _ []string, decide func(domain.SendFinalCheck) domain.SendVerdict) (domain.SendVerdict, error) {
			*verdict = decide(m.check)
			return *verdict, nil
		})
	return verdict
}

func (m *attemptMocks) concludes() *domain.SendConclusion {
	conclusion := &domain.SendConclusion{}
	m.store.EXPECT().Conclude(gomock.Any(), testWorkspace, gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, _ string, _ domain.SendClaim, written domain.SendConclusion, update domain.IntegrationUpdate) error {
			*conclusion, m.update = written, update
			return nil
		})
	return conclusion
}

func testContact() *domain.Contact {
	return &domain.Contact{ID: testContactID, Email: "ada@example.com"}
}

// Requirements: SEND-005, SEND-096.
func TestAttemptRecordsWhatTheProviderAnswers(t *testing.T) {
	refusal := func(target domain.RefusalTarget, code int, after time.Duration) error {
		return &domain.SendAttemptError{Phase: domain.AttemptPhaseRefused, Target: target, Code: code, RetryAfter: after, Err: errors.New("the answer")}
	}
	tests := []struct {
		name     string
		answer   error
		attempts int
		want     domain.SendConclusion
		delay    [2]time.Duration
	}{
		{"taken", nil, 1, domain.SendConclusion{Status: domain.MessageStatusSent}, [2]time.Duration{}},
		{"recipient refused", refusal(domain.RefusalTargetRecipient, 550, 0), 1,
			domain.SendConclusion{Status: domain.MessageStatusFailed, Cause: domain.NotSentCauseRecipientRefused, Detail: "the answer"}, [2]time.Duration{}},
		{"recipient unknown", &domain.SendAttemptError{Phase: domain.AttemptPhaseRefused, Target: domain.RefusalTargetRecipient, Code: 550, Recipient: "copy@example.com", AddressUnknown: true, Err: errors.New("the answer")}, 1,
			domain.SendConclusion{Status: domain.MessageStatusFailed, Cause: domain.NotSentCauseRecipientRefused, Detail: "the answer", RefusedAddress: "copy@example.com"}, [2]time.Duration{}},
		{"content refused", refusal(domain.RefusalTargetContent, 554, 0), 1,
			domain.SendConclusion{Status: domain.MessageStatusFailed, Cause: domain.NotSentCauseProviderRefused, Detail: "the answer"}, [2]time.Duration{}},
		{"content refused on our side", refusal(domain.RefusalTargetContent, 0, 0), 1,
			domain.SendConclusion{Status: domain.MessageStatusFailed, Cause: domain.NotSentCauseBuildError, Detail: "the answer"}, [2]time.Duration{}},
		{"provider down", refusal(domain.RefusalTargetProvider, 450, 0), 2,
			domain.SendConclusion{DeferReason: domain.DeferReasonTransientError, ChainPlace: new(int), Detail: "the answer"}, [2]time.Duration{time.Minute, 90 * time.Second}},
		{"provider down, last attempt", refusal(domain.RefusalTargetProvider, 450, 0), 8,
			domain.SendConclusion{Status: domain.MessageStatusFailed, Cause: domain.NotSentCauseMaxAttemptsExhausted, Detail: "the answer"}, [2]time.Duration{}},
		{"greylisted", refusal(domain.RefusalTargetLocal, 450, 0), 1,
			domain.SendConclusion{DeferReason: domain.DeferReasonTransientError, Detail: "the answer"}, [2]time.Duration{30 * time.Second, 45 * time.Second}},
		{"greylisted, last attempt", refusal(domain.RefusalTargetLocal, 450, 0), 8,
			domain.SendConclusion{Status: domain.MessageStatusFailed, Cause: domain.NotSentCauseMaxAttemptsExhausted, Detail: "the answer"}, [2]time.Duration{}},
		{"refused for a reason we do not know", refusal(domain.RefusalTargetUnknown, 400, 0), 1,
			domain.SendConclusion{DeferReason: domain.DeferReasonTransientError, Detail: "the answer"}, [2]time.Duration{30 * time.Second, 45 * time.Second}},
		{"slow down", refusal(domain.RefusalTargetRate, 429, 0), 8,
			domain.SendConclusion{DeferReason: domain.DeferReasonRateLimit, FreeAttempt: true, Detail: "the answer"}, [2]time.Duration{time.Hour, 90 * time.Minute}},
		{"slow down, with a delay", refusal(domain.RefusalTargetRate, 429, 7*time.Second), 1,
			domain.SendConclusion{DeferReason: domain.DeferReasonRateLimit, FreeAttempt: true, Detail: "the answer"}, [2]time.Duration{7 * time.Second, 7 * time.Second}},
		{"quota used up", refusal(domain.RefusalTargetDailyQuota, 450, 0), 1,
			domain.SendConclusion{DeferReason: domain.DeferReasonDailyQuota, FreeAttempt: true, Detail: "the answer"}, [2]time.Duration{}},
		{"no answer", &domain.SendAttemptError{Phase: domain.AttemptPhaseNoAnswer, Err: errors.New("the answer")}, 1,
			domain.SendConclusion{DeferReason: domain.DeferReasonAmbiguousRetry, Ambiguous: true, Detail: "the answer"}, [2]time.Duration{30 * time.Second, 45 * time.Second}},
		{"no answer, last attempt", &domain.SendAttemptError{Phase: domain.AttemptPhaseNoAnswer, Err: errors.New("the answer")}, 8,
			domain.SendConclusion{Status: domain.MessageStatusFailed, Cause: domain.NotSentCauseMaxAttemptsExhausted, Ambiguous: true, Detail: "the answer"}, [2]time.Duration{}},
		{"untyped error", errors.New("the answer"), 1,
			domain.SendConclusion{DeferReason: domain.DeferReasonAmbiguousRetry, Ambiguous: true, Detail: "the answer"}, [2]time.Duration{30 * time.Second, 45 * time.Second}},
		{"refusal about something unknown", refusal("something", 500, 0), 1,
			domain.SendConclusion{DeferReason: domain.DeferReasonAmbiguousRetry, Ambiguous: true, Detail: "the answer"}, [2]time.Duration{30 * time.Second, 45 * time.Second}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			startCounting(t)
			m := newAttemptMocks(t, workspaceWith(emailIntegration("first", domain.EmailProviderKindSMTP)))
			request := testRequest()
			request.Attempts = tt.attempts
			m.loads(t, request, testContact())
			m.builds()
			verdict := m.authorizes()
			m.transport.EXPECT().Transmit(gomock.Any(), gomock.Any()).DoAndReturn(func(ctx context.Context, sent domain.SendEmailProviderRequest) error {
				deadline, bounded := ctx.Deadline()
				assert.True(t, bounded)
				assert.LessOrEqual(t, time.Until(deadline), transmitTimeout)
				assert.Equal(t, "msg1@example.com", sent.SMTPMessageID)
				return tt.answer
			}).Times(1)
			conclusion := m.concludes()
			m.attempts.Run(context.Background(), testWorkspace, domain.SendClaim{Request: request, IntegrationID: "first", Provider: domain.EmailProviderKindSMTP}, time.Now())
			assert.Equal(t, map[string]float64{"outcome=" + attemptOutcome(tt.want) + " provider=smtp role=transactional workspace=ws1": 1}, counted(t, "sending/attempts"))

			require.NotNil(t, verdict.Trace)
			assert.Equal(t, "msg1@example.com", verdict.Trace.SMTPMessageID)
			assert.EqualValues(t, 3, verdict.Trace.TemplateVersion)
			assert.Equal(t, "workspace-secret", verdict.Trace.SecretKey)

			assert.GreaterOrEqual(t, conclusion.RetryIn, tt.delay[0])
			assert.LessOrEqual(t, conclusion.RetryIn, tt.delay[1])
			tt.want.IntegrationID, tt.want.RetryIn = "first", conclusion.RetryIn
			assert.Equal(t, tt.want, *conclusion)
		})
	}
}

func TestAttemptKeepsTheIdentifierTheProviderChose(t *testing.T) {
	m := newAttemptMocks(t, workspaceWith(emailIntegration("first", domain.EmailProviderKindSES)))
	m.loads(t, testRequest(), testContact())
	m.builds()
	verdict := m.authorizes()
	m.transport.EXPECT().Transmit(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, sent domain.SendEmailProviderRequest) error {
		*sent.CapturedMessageID = "0100-abc"
		return nil
	})
	conclusion := m.concludes()
	m.attempts.Run(context.Background(), testWorkspace, domain.SendClaim{Request: testRequest(), IntegrationID: "first"}, time.Now())
	assert.Empty(t, verdict.Trace.SMTPMessageID, "SES replaces the one we would choose")
	assert.Equal(t, "0100-abc", conclusion.ProviderMessageID)
	assert.Equal(t, domain.SESStoredMessageID("0100-abc"), conclusion.SMTPMessageID)
}

// Requirements: SEND-005, SEND-096.
func TestAttemptThatCannotBuildCallsNoProvider(t *testing.T) {
	tests := []struct {
		name  string
		claim domain.SendClaim
		load  error
		build error
		want  domain.SendConclusion
	}{
		{name: "integration deleted", claim: domain.SendClaim{Request: requiring("gone")},
			want: domain.SendConclusion{Status: domain.MessageStatusFailed, Cause: domain.NotSentCauseIntegrationDeleted}},
		{name: "template deleted", claim: domain.SendClaim{Request: testRequest(), IntegrationID: "first"}, build: &domain.SendBuildError{Cause: domain.NotSentCauseTemplateDeleted, Err: errors.New("gone")},
			want: domain.SendConclusion{Status: domain.MessageStatusFailed, Cause: domain.NotSentCauseTemplateDeleted, Detail: "gone"}},
		{name: "temporary failure", claim: domain.SendClaim{Request: testRequest(), IntegrationID: "first"}, build: errors.New("database away"),
			want: domain.SendConclusion{DeferReason: domain.DeferReasonTransientError, Detail: "failed to build the email: database away"}},
		{name: "unreadable request", claim: domain.SendClaim{Request: testRequest(), IntegrationID: "first"}, load: errors.New("database away"),
			want: domain.SendConclusion{DeferReason: domain.DeferReasonTransientError, Detail: "failed to read the email: database away"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := newAttemptMocks(t, workspaceWith(emailIntegration("first", domain.EmailProviderKindSMTP)))
			if tt.load != nil {
				m.store.EXPECT().LoadInputs(gomock.Any(), gomock.Any(), gomock.Any()).Return(domain.SendAttemptInputs{}, tt.load)
			}
			if tt.build != nil {
				m.loads(t, testRequest(), testContact())
				m.builder.EXPECT().Build(gomock.Any(), gomock.Any()).Return(nil, tt.build)
			}
			conclusion := m.concludes()
			m.attempts.Run(context.Background(), testWorkspace, tt.claim, time.Now())
			tt.want.RetryIn = conclusion.RetryIn
			assert.Equal(t, tt.want, *conclusion)
			assert.Equal(t, tt.want.Status == "", conclusion.RetryIn > 0)
		})
	}
}

func TestAttemptWithInputsOfAnotherRequestFails(t *testing.T) {
	m := newAttemptMocks(t, workspaceWith(emailIntegration("first", domain.EmailProviderKindSMTP)))
	other := testRequest()
	other.ID = "msg2"
	m.loads(t, other, testContact())
	conclusion := m.concludes()
	m.attempts.Run(context.Background(), testWorkspace, domain.SendClaim{Request: testRequest(), IntegrationID: "first"}, time.Now())
	assert.Equal(t, domain.NotSentCauseBuildError, conclusion.Cause)
	assert.Empty(t, conclusion.Detail)
}

func requiring(integrationID string) domain.SendRequest {
	request := testRequest()
	request.PinnedIntegrationID = integrationID
	return request
}

// Requirements: SEND-006, SEND-129.
func TestEmailClaimedForAnIntegrationThatNoLongerTakesItGoesBackAtNoCost(t *testing.T) {
	disabled := emailIntegration("first", domain.EmailProviderKindSMTP)
	disabled.Sending = &domain.IntegrationSending{Disabled: true}
	second := emailIntegration("second", domain.EmailProviderKindSMTP)
	noChain := workspaceWith(second)
	noChain.Settings.TransactionalEmailProviderID = ""
	tests := []struct {
		name      string
		workspace *domain.Workspace
		claim     domain.SendClaim
		want      domain.SendConclusion
	}{
		{"it left the chain", workspaceWith(second, emailIntegration("first", domain.EmailProviderKindSMTP)), domain.SendClaim{Request: testRequest(), IntegrationID: "first"},
			domain.SendConclusion{FreeAttempt: true}},
		{"it was disabled", workspaceWith(disabled), domain.SendClaim{Request: testRequest(), IntegrationID: "first"},
			domain.SendConclusion{FreeAttempt: true, DeferReason: domain.DeferReasonIntegrationDisabled}},
		{"it was disabled, and nothing else will do", workspaceWith(disabled, second), domain.SendClaim{Request: requiring("first"), IntegrationID: "first"},
			domain.SendConclusion{FreeAttempt: true, DeferReason: domain.DeferReasonIntegrationDisabled}},
		{"it came back since the claim", workspaceWith(second), domain.SendClaim{Request: requiring("second")},
			domain.SendConclusion{FreeAttempt: true}},
		{"its role found a chain since the claim", workspaceWith(second), domain.SendClaim{Request: testRequest()},
			domain.SendConclusion{FreeAttempt: true}},
		{"its role has no chain", noChain, domain.SendClaim{Request: testRequest(), IntegrationID: "second"},
			domain.SendConclusion{Status: domain.MessageStatusFailed, Cause: domain.NotSentCauseIntegrationDeleted}},
		{"it asks for a retired provider", workspaceWith(second, emailIntegration("old", domain.EmailProviderKindMailjet)), domain.SendClaim{Request: requiring("old")},
			domain.SendConclusion{Status: domain.MessageStatusFailed, Cause: domain.NotSentCauseProviderRetired}},
		{"its role only has a retired provider", workspaceWith(emailIntegration("old", domain.EmailProviderKindSparkPost)), domain.SendClaim{Request: testRequest()},
			domain.SendConclusion{Status: domain.MessageStatusFailed, Cause: domain.NotSentCauseProviderRetired}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := newAttemptMocks(t, tt.workspace)
			conclusion := m.concludes()
			m.attempts.Run(context.Background(), testWorkspace, tt.claim, time.Now())
			assert.Equal(t, tt.want, *conclusion)
			assert.Nil(t, m.update)
		})
	}
}

// Requirements: SEND-098.
func TestSettingsAreReadAgainOnceTheEmailIsBuilt(t *testing.T) {
	ctrl := gomock.NewController(t)
	m := newAttemptMocks(t, workspaceWith(emailIntegration("first", domain.EmailProviderKindSMTP)))
	workspaces := NewMockWorkspaces(ctrl)
	m.attempts = NewAttempts(m.store, m.builder, m.transport, workspaces, testLogger(), testSecret)
	disabled := emailIntegration("first", domain.EmailProviderKindSMTP)
	disabled.Sending = &domain.IntegrationSending{Disabled: true}
	gomock.InOrder(
		workspaces.EXPECT().GetByID(gomock.Any(), testWorkspace).Return(workspaceWith(emailIntegration("first", domain.EmailProviderKindSMTP)), nil),
		workspaces.EXPECT().GetByID(gomock.Any(), testWorkspace).Return(workspaceWith(disabled), nil),
	)
	m.loads(t, testRequest(), testContact())
	m.builds()
	conclusion := m.concludes()
	m.attempts.Run(context.Background(), testWorkspace, domain.SendClaim{Request: testRequest(), IntegrationID: "first"}, time.Now())
	assert.Equal(t, domain.SendConclusion{FreeAttempt: true, DeferReason: domain.DeferReasonIntegrationDisabled}, *conclusion)
}

// Requirements: SEND-006, SEND-099, SEND-100.
func TestLastCheckReadsTheStateOfTheIntegration(t *testing.T) {
	later := time.Now().Add(time.Hour)
	probing := domain.IntegrationState{Breaker: domain.CircuitBreakerStateProbing, ProbeToken: "token", ProbeUntil: later}
	tests := []struct {
		name  string
		state domain.IntegrationState
		probe bool
		want  domain.DeferReason
	}{
		{"it works", domain.IntegrationState{}, false, ""},
		{"it stopped", domain.IntegrationState{Breaker: domain.CircuitBreakerStateOpen, OpenUntil: later}, false, domain.DeferReasonCircuitOpen},
		{"it is being tested by another email", probing, false, domain.DeferReasonCircuitOpen},
		{"this email tests it", probing, true, ""},
		{"its test was given to another email", domain.IntegrationState{Breaker: domain.CircuitBreakerStateProbing, ProbeToken: "other", ProbeUntil: later}, true, domain.DeferReasonCircuitOpen},
		{"its quota is used up", domain.IntegrationState{QuotaUntil: later}, true, domain.DeferReasonDailyQuota},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			now := time.Now()
			tt.state.Now = now
			check := domain.SendFinalCheck{Now: now, ExpiresAt: now.Add(time.Hour), LeaseUntil: now.Add(time.Hour), Integration: tt.state}
			verdict := decideDeparture(domain.SendClaim{Request: testRequest(), Probe: tt.probe}, check, preparedFor(domain.EmailProviderKindSMTP, nil, nil))
			if tt.want == "" {
				assert.NotNil(t, verdict.Trace)
				return
			}
			assert.Nil(t, verdict.Trace)
			assert.Equal(t, &domain.SendConclusion{FreeAttempt: true, DeferReason: tt.want}, verdict.Conclusion)
		})
	}
}

// chainOf returns a workspace whose transactional emails go through integrations, in this order.
func chainOf(integrations ...domain.Integration) *domain.Workspace {
	workspace := workspaceWith(integrations...)
	for _, integration := range integrations[1:] {
		workspace.Settings.TransactionalFallbackIDs = append(workspace.Settings.TransactionalFallbackIDs, integration.ID)
	}
	return workspace
}

func TestRefusalOfAProviderSendsTheEmailToTheNextOne(t *testing.T) {
	open := domain.IntegrationState{Now: time.Now(), Breaker: domain.CircuitBreakerStateOpen, OpenUntil: time.Now().Add(time.Minute)}
	down := &domain.SendAttemptError{Phase: domain.AttemptPhaseRefused, Target: domain.RefusalTargetProvider, Code: 503, Err: errors.New("down")}
	pinned, forced := requiring("first"), testRequest()
	forced.ForcedIntegrationID = "first"
	tests := []struct {
		name   string
		claim  domain.SendClaim
		answer error
		states map[string]domain.IntegrationState
		place  int
		moves  bool
		now    bool
	}{
		{name: "the next one", claim: domain.SendClaim{Request: testRequest(), IntegrationID: "first"}, answer: down, place: 1, moves: true, now: true},
		{name: "the next one that works", claim: domain.SendClaim{Request: testRequest(), IntegrationID: "first"}, answer: down,
			states: map[string]domain.IntegrationState{"second": open}, place: 2, moves: true, now: true},
		{name: "after the last one, the first later", claim: domain.SendClaim{Request: testRequest(), IntegrationID: "third"}, answer: down, place: 0, moves: true},
		{name: "none works", claim: domain.SendClaim{Request: testRequest(), IntegrationID: "first"}, answer: down,
			states: map[string]domain.IntegrationState{"second": open, "third": open}, place: 1, moves: true},
		{name: "an email that may have left stays", claim: domain.SendClaim{Request: pinned, IntegrationID: "first"}, answer: down},
		{name: "an email with a forced integration stays", claim: domain.SendClaim{Request: forced, IntegrationID: "first"}, answer: down},
		{name: "no answer", claim: domain.SendClaim{Request: testRequest(), IntegrationID: "first"}, answer: &domain.SendAttemptError{Phase: domain.AttemptPhaseNoAnswer, Err: errors.New("timeout")}},
		{name: "a refusal without a known cause", claim: domain.SendClaim{Request: testRequest(), IntegrationID: "first"},
			answer: &domain.SendAttemptError{Phase: domain.AttemptPhaseRefused, Target: domain.RefusalTargetUnknown, Err: errors.New("400")}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := newAttemptMocks(t, chainOf(emailIntegration("first", domain.EmailProviderKindSMTP), emailIntegration("second", domain.EmailProviderKindSMTP), emailIntegration("third", domain.EmailProviderKindSMTP)))
			m.states = tt.states
			m.loads(t, tt.claim.Request, testContact())
			m.builds()
			m.authorizes()
			m.transport.EXPECT().Transmit(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, sent domain.SendEmailProviderRequest) error {
				assert.True(t, sent.ExactOutcome)
				return tt.answer
			})
			conclusion := m.concludes()
			m.attempts.Run(context.Background(), testWorkspace, tt.claim, time.Now())
			assert.False(t, conclusion.FreeAttempt, "each provider that is tried costs an attempt")
			assert.Equal(t, tt.now, conclusion.RetryIn == 0)
			if !tt.moves {
				assert.Nil(t, conclusion.ChainPlace)
				return
			}
			require.NotNil(t, conclusion.ChainPlace)
			assert.Equal(t, tt.place, *conclusion.ChainPlace)
		})
	}
}

// Requirements: SEND-041.
func TestFallbackAtItsCapIsSkipped(t *testing.T) {
	second := emailIntegration("second", domain.EmailProviderKindSMTP)
	second.Sending = &domain.IntegrationSending{Cap24h: 100}
	for sent, want := range map[int64]int{99: 1, 100: 2} {
		m := newAttemptMocks(t, chainOf(emailIntegration("first", domain.EmailProviderKindSMTP), second, emailIntegration("third", domain.EmailProviderKindSMTP)))
		m.store.EXPECT().IntegrationUsage(gomock.Any(), testWorkspace, []string{"second"}, gomock.Any()).Return(map[string]domain.IntegrationUsage{"second": {Sent24h: sent}}, nil)
		m.loads(t, testRequest(), testContact())
		m.builds()
		m.authorizes()
		m.transport.EXPECT().Transmit(gomock.Any(), gomock.Any()).Return(&domain.SendAttemptError{Phase: domain.AttemptPhaseRefused, Target: domain.RefusalTargetProvider, Err: errors.New("down")})
		conclusion := m.concludes()
		m.attempts.Run(context.Background(), testWorkspace, domain.SendClaim{Request: testRequest(), IntegrationID: "first"}, time.Now())
		require.NotNil(t, conclusion.ChainPlace)
		assert.Equal(t, want, *conclusion.ChainPlace)
		assert.Zero(t, conclusion.RetryIn)
	}
}

func TestSenderIsLookedUpByItsAddressOutOfTheFirstPlace(t *testing.T) {
	forced := testRequest()
	forced.ForcedIntegrationID = "second"
	tests := []struct {
		name  string
		claim domain.SendClaim
		want  bool
	}{
		{"first place", domain.SendClaim{Request: testRequest(), IntegrationID: "first"}, false},
		{"fallback", domain.SendClaim{Request: testRequest(), IntegrationID: "second"}, true},
		{"pinned", domain.SendClaim{Request: requiring("first"), IntegrationID: "first"}, true},
		{"forced", domain.SendClaim{Request: forced, IntegrationID: "second"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := newAttemptMocks(t, chainOf(emailIntegration("first", domain.EmailProviderKindSMTP), emailIntegration("second", domain.EmailProviderKindSMTP)))
			m.loads(t, tt.claim.Request, testContact())
			m.builder.EXPECT().Build(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, request BuildRequest) (*BuiltEmail, error) {
				assert.Equal(t, tt.want, request.SenderByAddress)
				return nil, &domain.SendBuildError{Cause: domain.NotSentCauseSenderRemoved, Err: errors.New("gone")}
			})
			m.concludes()
			m.attempts.Run(context.Background(), testWorkspace, tt.claim, time.Now())
		})
	}
}

func TestAnswerOfAProviderChangesTheStateOfItsIntegration(t *testing.T) {
	probing := domain.IntegrationState{Now: time.Now(), Breaker: domain.CircuitBreakerStateProbing, ProbeToken: "token", ProbeUntil: time.Now().Add(time.Minute)}
	for _, probe := range []bool{false, true} {
		m := newAttemptMocks(t, workspaceWith(emailIntegration("first", domain.EmailProviderKindSMTP)))
		if probe {
			m.check.Integration = probing
		}
		m.loads(t, testRequest(), testContact())
		m.builds()
		m.authorizes()
		m.transport.EXPECT().Transmit(gomock.Any(), gomock.Any()).Return(nil)
		m.concludes()
		m.attempts.Run(context.Background(), testWorkspace, domain.SendClaim{Request: testRequest(), IntegrationID: "first", Probe: probe}, time.Now())
		require.NotNil(t, m.update)
		next, changed := m.update(probing)
		assert.Equal(t, probe, changed, "only the email that tests an integration starts it again")
		assert.Equal(t, probe, next.Breaker == domain.CircuitBreakerStateClosed)
	}
}

// Requirements: SEND-095.
func TestPinnedEmailStaysAtItsProvider(t *testing.T) {
	m := newAttemptMocks(t, workspaceWith(emailIntegration("second", domain.EmailProviderKindSMTP), emailIntegration("first", domain.EmailProviderKindPostmark)))
	request := testRequest()
	request.PinnedIntegrationID, request.ForcedIntegrationID = "first", "second"
	m.loads(t, request, testContact())
	m.builds()
	m.authorizes()
	m.transport.EXPECT().Transmit(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, sent domain.SendEmailProviderRequest) error {
		assert.Equal(t, domain.EmailProviderKindPostmark, sent.Provider.Kind)
		return nil
	})
	m.concludes()
	m.attempts.Run(context.Background(), testWorkspace, domain.SendClaim{Request: request, IntegrationID: "first"}, time.Now())
}

// Requirements: SEND-082.
func TestLostOrRefusedCheckCallsNoProvider(t *testing.T) {
	startCounting(t)
	for _, lost := range []error{domain.ErrSendLeaseLost, domain.ErrSendAlreadyAccepted} {
		m := newAttemptMocks(t, workspaceWith(emailIntegration("first", domain.EmailProviderKindSMTP)))
		m.loads(t, testRequest(), testContact())
		m.builds()
		m.store.EXPECT().Authorize(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return(domain.SendVerdict{}, lost)
		m.attempts.Run(context.Background(), testWorkspace, domain.SendClaim{Request: testRequest(), IntegrationID: "first"}, time.Now())
		assert.Empty(t, counted(t, "sending/attempts"), "whoever holds the email counts it")
	}

	m := newAttemptMocks(t, workspaceWith(emailIntegration("first", domain.EmailProviderKindSMTP)))
	m.loads(t, testRequest(), testContact())
	m.builds()
	m.store.EXPECT().Authorize(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return(domain.SendVerdict{}, errors.New("database away"))
	conclusion := m.concludes()
	m.attempts.Run(context.Background(), testWorkspace, domain.SendClaim{Request: testRequest(), IntegrationID: "first"}, time.Now())
	assert.Equal(t, domain.DeferReasonTransientError, conclusion.DeferReason)
	assert.False(t, conclusion.FreeAttempt)
}

func TestUpgradeOfTheWorkspaceBeforeTheEmailLeavesGivesTheAttemptBack(t *testing.T) {
	m := newAttemptMocks(t, workspaceWith(emailIntegration("first", domain.EmailProviderKindSMTP)))
	m.loads(t, testRequest(), testContact())
	m.builds()
	m.store.EXPECT().Authorize(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return(domain.SendVerdict{}, domain.ErrSendingDraining)
	conclusion := m.concludes()
	m.attempts.Run(context.Background(), testWorkspace, domain.SendClaim{Request: testRequest(), IntegrationID: "first"}, time.Now())
	assert.Equal(t, domain.SendConclusion{FreeAttempt: true}, *conclusion)
}

// Requirements: SEND-009, SEND-022.
func TestLastCheckReadsWhyAnEmailStays(t *testing.T) {
	tests := []struct {
		name   string
		change func(*domain.SendFinalCheck)
		want   domain.SendConclusion
	}{
		{"contact deleted", func(c *domain.SendFinalCheck) { c.ContactGone = true },
			domain.SendConclusion{Status: domain.MessageStatusSkipped, Cause: domain.NotSentCauseContactDeleted, EraseContent: true}},
		{"address changed", func(c *domain.SendFinalCheck) { c.AddressChanged = true },
			domain.SendConclusion{Status: domain.MessageStatusSkipped, Cause: domain.NotSentCauseAddressChanged, EraseContent: true}},
		{"too close to the deadline", func(c *domain.SendFinalCheck) { c.ExpiresAt = c.Now.Add(decision.TransmitMargin - time.Microsecond) },
			domain.SendConclusion{Status: domain.MessageStatusExpired, Cause: domain.NotSentCauseExpired}},
		{"lease too short", func(c *domain.SendFinalCheck) { c.LeaseUntil = c.Now.Add(decision.TransmitMargin - time.Microsecond) },
			domain.SendConclusion{DeferReason: domain.DeferReasonTransientError}},
		{"hard bounce", func(c *domain.SendFinalCheck) {
			c.Addresses = map[string]domain.SendAddressState{"ada@example.com": {HardBounced: true}}
		}, domain.SendConclusion{Status: domain.MessageStatusSkipped, Cause: domain.NotSentCauseHardBounce}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			startCounting(t)
			m := newAttemptMocks(t, workspaceWith(emailIntegration("first", domain.EmailProviderKindSMTP)))
			m.loads(t, testRequest(), testContact())
			m.builds()
			tt.change(&m.check)
			verdict := m.authorizes()
			m.attempts.Run(context.Background(), testWorkspace, domain.SendClaim{Request: testRequest(), IntegrationID: "first"}, time.Now())
			require.NotNil(t, verdict.Conclusion)
			assert.Equal(t, map[string]float64{"outcome=" + attemptOutcome(tt.want) + " role=transactional workspace=ws1": 1}, counted(t, "sending/attempts"))
			tt.want.RetryIn = verdict.Conclusion.RetryIn
			assert.Equal(t, tt.want, *verdict.Conclusion)
			assert.Nil(t, verdict.Trace)
		})
	}
}

// Requirements: SEND-009.
func TestEmailLeavesExactlyAtTheMargin(t *testing.T) {
	now := time.Now()
	check := domain.SendFinalCheck{Now: now, ExpiresAt: now.Add(decision.TransmitMargin), LeaseUntil: now.Add(decision.TransmitMargin)}
	assert.NotNil(t, decideDeparture(domain.SendClaim{Request: testRequest()}, check, preparedFor(domain.EmailProviderKindSMTP, nil, nil)).Trace)
}

func TestDeletedContactIsConcludedWithoutABuild(t *testing.T) {
	m := newAttemptMocks(t, workspaceWith(emailIntegration("first", domain.EmailProviderKindSMTP)))
	m.loads(t, testRequest(), nil)
	m.check.ContactGone = true
	verdict := m.authorizes()
	m.attempts.Run(context.Background(), testWorkspace, domain.SendClaim{Request: testRequest(), IntegrationID: "first"}, time.Now())
	assert.Equal(t, domain.NotSentCauseContactDeleted, verdict.Conclusion.Cause)
}

func TestJourneyStatusDecidesWhetherItsEmailLeaves(t *testing.T) {
	leaves := map[domain.ContactAutomationStatus]bool{
		domain.ContactAutomationStatusActive: true, domain.ContactAutomationStatusCompleted: true,
		domain.ContactAutomationStatusExited: false, domain.ContactAutomationStatusFailed: false, "": false, "unknown": false,
	}
	request := testRequest()
	request.Source, request.Role, request.Commercial = domain.SendSourceAutomation, domain.SendRoleMarketing, true
	now := time.Now()
	for status, want := range leaves {
		for _, reply := range []bool{false, true} {
			check := domain.SendFinalCheck{Now: now, ExpiresAt: now.Add(time.Hour), LeaseUntil: now.Add(time.Hour), JourneyStatus: status, ReplyPending: reply}
			verdict := decideDeparture(domain.SendClaim{Request: request}, check, preparedFor(domain.EmailProviderKindSMTP, nil, nil))
			if want && !reply {
				assert.NotNil(t, verdict.Trace, "status %q", status)
				continue
			}
			require.NotNil(t, verdict.Conclusion, "status %q, reply %t", status, reply)
			assert.Equal(t, domain.NotSentCauseAutomationExited, verdict.Conclusion.Cause)
		}
	}
}

// Requirements: SEND-031, SEND-081.
func TestRefusalsBlockCommercialEmailsOnly(t *testing.T) {
	const address = "ada@example.com"
	states := []struct {
		name   string
		check  domain.SendFinalCheck
		always bool
		cause  domain.NotSentCause
	}{
		{"unsubscribed", domain.SendFinalCheck{ListStatus: domain.ContactListStatusUnsubscribed}, false, domain.NotSentCauseUnsubscribed},
		{"unsubscribed before it was deleted", domain.SendFinalCheck{ListStatus: domain.ContactListStatusActive, KeptListStatus: domain.ContactListStatusUnsubscribed}, false, domain.NotSentCauseUnsubscribed},
		{"unsubscribed before it was deleted, bounced on the list", domain.SendFinalCheck{ListStatus: domain.ContactListStatusBounced, KeptListStatus: domain.ContactListStatusUnsubscribed}, false, domain.NotSentCauseUnsubscribed},
		{"bounced and complained on the list only", domain.SendFinalCheck{ListStatus: domain.ContactListStatusBounced, KeptListStatus: domain.ContactListStatusComplained}, false, ""},
		{"complained", domain.SendFinalCheck{Addresses: map[string]domain.SendAddressState{address: {Complained: true}}}, false, domain.NotSentCauseComplaint},
		{"soft bounces", domain.SendFinalCheck{Addresses: map[string]domain.SendAddressState{address: {SoftBounceBlocked: true}}}, false, domain.NotSentCauseSoftBounceBlock},
		{"hard bounce", domain.SendFinalCheck{Addresses: map[string]domain.SendAddressState{address: {HardBounced: true}}}, true, domain.NotSentCauseHardBounce},
	}
	commercial, transactional := testRequest(), testRequest()
	commercial.Role, commercial.Commercial = domain.SendRoleMarketing, true
	for _, tt := range states {
		assert.Equal(t, tt.cause, domain.NotSentCause(blockOf(commercial, tt.check)), tt.name)
		want := domain.NotSentCause("")
		if tt.always {
			want = tt.cause
		}
		assert.Equal(t, want, domain.NotSentCause(blockOf(transactional, tt.check)), "%s, transactional", tt.name)
	}

	transactional.OverrideHardBounce = true
	bounced := states[len(states)-1]
	assert.Equal(t, decision.RecipientAllowed, blockOf(transactional, bounced.check))
	commercial.OverrideHardBounce = true
	assert.Equal(t, decision.RecipientHardBounced, blockOf(commercial, bounced.check))
}

func preparedFor(kind domain.EmailProviderKind, cc, bcc []string) *preparedEmail {
	subject := "Hello"
	return &preparedEmail{
		request: domain.SendEmailProviderRequest{
			To: "ada@example.com", Provider: &domain.EmailProvider{Kind: kind}, EmailOptions: domain.EmailOptions{CC: cc, BCC: bcc},
		},
		channelOptions: &domain.ChannelOptions{Subject: &subject, CC: cc, BCC: bcc},
	}
}

func TestBlockedRecipientLeavesOnlyTheAllowedCopies(t *testing.T) {
	bounced := domain.SendAddressState{HardBounced: true}
	tests := []struct {
		name        string
		kind        domain.EmailProviderKind
		cc, bcc     []string
		blocked     []string
		to          string
		envelope    []string
		wantCC      []string
		wantBCC     []string
		wantSkipped bool
	}{
		{"SMTP, both copies", domain.EmailProviderKindSMTP, []string{"c@x.com"}, []string{"b@x.com"}, []string{"ada@example.com"}, "", []string{"c@x.com", "b@x.com"}, []string{"c@x.com"}, []string{"b@x.com"}, false},
		{"API, a copy becomes the recipient", domain.EmailProviderKindSES, []string{"c@x.com", "d@x.com"}, []string{"b@x.com"}, []string{"ada@example.com"}, "c@x.com", nil, []string{"d@x.com"}, []string{"b@x.com"}, false},
		{"API, one hidden copy", domain.EmailProviderKindSES, nil, []string{"b@x.com"}, []string{"ada@example.com"}, "b@x.com", nil, nil, nil, false},
		{"API, hidden copies stay hidden", domain.EmailProviderKindSES, nil, []string{"b@x.com", "e@x.com"}, []string{"ada@example.com"}, "", nil, nil, nil, true},
		{"nobody left", domain.EmailProviderKindSMTP, []string{"c@x.com"}, nil, []string{"ada@example.com", "c@x.com"}, "", nil, nil, nil, true},
		{"a copy only", domain.EmailProviderKindSES, []string{"c@x.com", "d@x.com"}, nil, []string{"c@x.com"}, "ada@example.com", nil, []string{"d@x.com"}, nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			prepared := preparedFor(tt.kind, tt.cc, tt.bcc)
			check := domain.SendFinalCheck{Addresses: map[string]domain.SendAddressState{}}
			for _, address := range tt.blocked {
				check.Addresses[address] = bounced
			}
			cause := prepared.removeBlocked(testRequest(), check)
			if tt.wantSkipped {
				assert.Equal(t, domain.NotSentCauseHardBounce, cause)
				return
			}
			assert.Empty(t, cause)
			assert.Equal(t, tt.to, prepared.request.To)
			assert.Equal(t, tt.envelope, prepared.request.EnvelopeRecipients)
			assert.ElementsMatch(t, tt.wantCC, prepared.request.EmailOptions.CC)
			assert.ElementsMatch(t, tt.wantBCC, prepared.request.EmailOptions.BCC)
			// What comes back about a copy is found there, even about the one that became the recipient.
			told := append(slices.Clone(prepared.channelOptions.CC), prepared.channelOptions.BCC...)
			assert.ElementsMatch(t, slices.DeleteFunc(append(slices.Clone(tt.cc), tt.bcc...), func(copied string) bool { return slices.Contains(tt.blocked, copied) }), told)
			require.Len(t, prepared.channelOptions.RemovedRecipients, len(tt.blocked))
			assert.Equal(t, "Hello", *prepared.channelOptions.Subject)
			for i, removed := range prepared.channelOptions.RemovedRecipients {
				assert.Equal(t, domain.RemovedRecipient{Address: tt.blocked[i], Cause: domain.NotSentCauseHardBounce}, removed)
			}
		})
	}
}

// Requirements: SEND-106.
func TestStopBeforeTheEmailLeavesGivesTheAttemptBack(t *testing.T) {
	workspace := workspaceWith(emailIntegration("first", domain.EmailProviderKindSMTP))
	t.Run("while it is built", func(t *testing.T) {
		m := newAttemptMocks(t, workspace)
		ctx, stop := context.WithCancel(context.Background())
		m.loads(t, testRequest(), testContact())
		m.builder.EXPECT().Build(gomock.Any(), gomock.Any()).DoAndReturn(func(buildCtx context.Context, _ BuildRequest) (*BuiltEmail, error) {
			stop()
			<-buildCtx.Done()
			return nil, buildCtx.Err()
		})
		conclusion := m.concludes()
		m.attempts.Run(ctx, testWorkspace, domain.SendClaim{Request: testRequest(), IntegrationID: "first"}, time.Now())
		assert.Equal(t, domain.SendConclusion{FreeAttempt: true}, *conclusion)
	})
	t.Run("once it was checked", func(t *testing.T) {
		m := newAttemptMocks(t, workspace)
		ctx, stop := context.WithCancel(context.Background())
		m.loads(t, testRequest(), testContact())
		m.builds()
		m.store.EXPECT().Authorize(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(context.Context, string, domain.SendClaim, []string, func(domain.SendFinalCheck) domain.SendVerdict) (domain.SendVerdict, error) {
				stop()
				return domain.SendVerdict{Trace: &domain.SendTrace{}}, nil
			})
		conclusion := m.concludes()
		m.attempts.Run(ctx, testWorkspace, domain.SendClaim{Request: testRequest(), IntegrationID: "first"}, time.Now())
		assert.Equal(t, domain.SendConclusion{FreeAttempt: true}, *conclusion)
	})
	t.Run("not while it leaves", func(t *testing.T) {
		m := newAttemptMocks(t, workspace)
		ctx, stop := context.WithCancel(context.Background())
		m.loads(t, testRequest(), testContact())
		m.builds()
		m.authorizes()
		m.transport.EXPECT().Transmit(gomock.Any(), gomock.Any()).DoAndReturn(func(callCtx context.Context, _ domain.SendEmailProviderRequest) error {
			stop()
			return callCtx.Err()
		})
		conclusion := m.concludes()
		m.attempts.Run(ctx, testWorkspace, domain.SendClaim{Request: testRequest(), IntegrationID: "first"}, time.Now())
		assert.Equal(t, domain.MessageStatusSent, conclusion.Status)
	})
}

func TestConclusionThatIsNotOursIsNotCounted(t *testing.T) {
	for _, lost := range []error{domain.ErrSendLeaseLost, domain.ErrSendAlreadyAccepted} {
		startCounting(t)
		m := newAttemptMocks(t, workspaceWith(emailIntegration("first", domain.EmailProviderKindSMTP)))
		m.loads(t, testRequest(), testContact())
		m.builds()
		m.authorizes()
		m.transport.EXPECT().Transmit(gomock.Any(), gomock.Any()).Return(nil)
		m.store.EXPECT().Conclude(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return(lost)
		m.attempts.Run(context.Background(), testWorkspace, domain.SendClaim{Request: testRequest(), IntegrationID: "first"}, time.Now())
		assert.Empty(t, counted(t, "sending/attempts"))
	}
}

func TestConclusionIsWrittenAgainWhenTheDatabaseFails(t *testing.T) {
	startCounting(t)
	m := newAttemptMocks(t, workspaceWith(emailIntegration("first", domain.EmailProviderKindSMTP)))
	m.loads(t, testRequest(), testContact())
	m.builds()
	m.authorizes()
	m.transport.EXPECT().Transmit(gomock.Any(), gomock.Any()).Return(nil).Times(1)
	gomock.InOrder(
		m.store.EXPECT().Conclude(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return(errors.New("database away")).Times(2),
		m.store.EXPECT().Conclude(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return(nil),
	)
	m.attempts.Run(context.Background(), testWorkspace, domain.SendClaim{Request: testRequest(), IntegrationID: "first"}, time.Now())
	assert.Equal(t, map[string]float64{"outcome=sent role=transactional workspace=ws1": 1}, counted(t, "sending/attempts"), "once, however many times it is written")
}

func TestHistoryTextAlwaysFitsItsColumn(t *testing.T) {
	text := historyText("\x00" + strings.Repeat("é", 300) + "\xff")
	assert.Equal(t, historyTextLength, utf8.RuneCountInString(text))
	assert.Equal(t, strings.Repeat("é", historyTextLength), text)
	assert.Equal(t, "ab", historyText("a\x00\xffb"))
}

// Requirements: SEND-172.
func TestSMTPMessageIDFitsItsColumn(t *testing.T) {
	assert.Equal(t, "msg1@example.com", smtpMessageID(domain.EmailProviderKindSMTP, "msg1", "hello@example.com"))
	assert.Equal(t, "msg1@example.com", smtpMessageID(domain.EmailProviderKindMailgun, "msg1", "hello@example.com"))
	assert.Empty(t, smtpMessageID(domain.EmailProviderKindSES, "msg1", "hello@example.com"))

	long := "hello@" + strings.Repeat("a", 300) + ".com"
	first := smtpMessageID(domain.EmailProviderKindSMTP, "msg1", long)
	assert.LessOrEqual(t, len(first), historyTextLength)
	assert.True(t, strings.HasPrefix(first, "msg1@"))
	assert.Equal(t, first, smtpMessageID(domain.EmailProviderKindSMTP, "msg1", long), "the same at each attempt")
	assert.Equal(t, first, smtpMessageID(domain.EmailProviderKindMailgun, "msg1", long))

	assert.Equal(t, "msg1@xn--bcher-kva.de", smtpMessageID(domain.EmailProviderKindSMTP, "msg1", "hello@bücher.de"))
	assert.Regexp(t, `^msg1@[0-9a-f]{64}$`, smtpMessageID(domain.EmailProviderKindSMTP, "msg1", "hello@bü_cher.de"), "a domain that has no ASCII form")
}

// An attempt that started late, after a long wait since its claim, still ends within its budget.
//
// Requirements: SEND-009.
func TestAttemptEndsSeventySecondsAfterItsClaim(t *testing.T) {
	m := newAttemptMocks(t, workspaceWith(emailIntegration("first", domain.EmailProviderKindSMTP)))
	claimedAt := time.Now().Add(-67 * time.Second)
	endsBy := func(ctx context.Context, end time.Time) {
		deadline, bounded := ctx.Deadline()
		assert.True(t, bounded)
		assert.False(t, deadline.After(end), "%s after the claim", deadline.Sub(claimedAt))
	}
	m.loads(t, testRequest(), testContact())
	m.builds()
	m.authorizes()
	m.transport.EXPECT().Transmit(gomock.Any(), gomock.Any()).DoAndReturn(func(ctx context.Context, _ domain.SendEmailProviderRequest) error {
		endsBy(ctx, claimedAt.Add(65*time.Second)) // the outcome has its own time
		return nil
	})
	m.store.EXPECT().Conclude(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(ctx context.Context, _ string, _ domain.SendClaim, _ domain.SendConclusion, _ domain.IntegrationUpdate) error {
			endsBy(ctx, claimedAt.Add(70*time.Second))
			return nil
		})
	m.attempts.Run(context.Background(), testWorkspace, domain.SendClaim{Request: testRequest(), IntegrationID: "first"}, claimedAt)
}
