package sending

import (
	"context"
	"errors"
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
}

func newAttemptMocks(t *testing.T, workspace *domain.Workspace) *attemptMocks {
	ctrl := gomock.NewController(t)
	m := &attemptMocks{store: NewMockAttemptStore(ctrl), builder: NewMockBuilder(ctrl), transport: NewMockTransport(ctrl), workspaces: NewMockWorkspaces(ctrl)}
	m.attempts = NewAttempts(m.store, m.builder, m.transport, m.workspaces, testLogger(), testSecret)
	m.workspaces.EXPECT().GetByID(gomock.Any(), testWorkspace).Return(workspace, nil).AnyTimes()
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
	m.store.EXPECT().Conclude(gomock.Any(), testWorkspace, gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, _ string, _ domain.SendClaim, written domain.SendConclusion) error {
			*conclusion = written
			return nil
		})
	return conclusion
}

func testContact() *domain.Contact {
	return &domain.Contact{ID: testContactID, Email: "ada@example.com"}
}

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
		{"content refused", refusal(domain.RefusalTargetContent, 554, 0), 1,
			domain.SendConclusion{Status: domain.MessageStatusFailed, Cause: domain.NotSentCauseProviderRefused, Detail: "the answer"}, [2]time.Duration{}},
		{"content refused on our side", refusal(domain.RefusalTargetContent, 0, 0), 1,
			domain.SendConclusion{Status: domain.MessageStatusFailed, Cause: domain.NotSentCauseBuildError, Detail: "the answer"}, [2]time.Duration{}},
		{"provider down", refusal(domain.RefusalTargetProvider, 450, 0), 2,
			domain.SendConclusion{DeferReason: domain.DeferReasonTransientError, Detail: "the answer"}, [2]time.Duration{time.Minute, 90 * time.Second}},
		{"provider down, last attempt", refusal(domain.RefusalTargetProvider, 450, 0), 8,
			domain.SendConclusion{Status: domain.MessageStatusFailed, Cause: domain.NotSentCauseMaxAttemptsExhausted, Detail: "the answer"}, [2]time.Duration{}},
		{"greylisted", refusal(domain.RefusalTargetLocal, 450, 0), 1,
			domain.SendConclusion{DeferReason: domain.DeferReasonTransientError, Detail: "the answer"}, [2]time.Duration{30 * time.Second, 45 * time.Second}},
		{"greylisted, last attempt", refusal(domain.RefusalTargetLocal, 450, 0), 8,
			domain.SendConclusion{Status: domain.MessageStatusFailed, Cause: domain.NotSentCauseMaxAttemptsExhausted, Detail: "the answer"}, [2]time.Duration{}},
		{"slow down", refusal(domain.RefusalTargetRate, 429, 0), 8,
			domain.SendConclusion{DeferReason: domain.DeferReasonRateLimit, FreeAttempt: true, Detail: "the answer"}, [2]time.Duration{time.Hour, 90 * time.Minute}},
		{"slow down, with a delay", refusal(domain.RefusalTargetRate, 429, 7*time.Second), 1,
			domain.SendConclusion{DeferReason: domain.DeferReasonRateLimit, FreeAttempt: true, Detail: "the answer"}, [2]time.Duration{7 * time.Second, 7 * time.Second}},
		{"quota used up", refusal(domain.RefusalTargetDailyQuota, 450, 0), 1,
			domain.SendConclusion{DeferReason: domain.DeferReasonDailyQuota, FreeAttempt: true, Detail: "the answer"}, [2]time.Duration{quotaDelay, quotaDelay}},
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
			m.attempts.Run(context.Background(), testWorkspace, domain.SendClaim{Request: request, IntegrationID: "first"}, time.Now())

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

func TestAttemptThatCannotBuildCallsNoProvider(t *testing.T) {
	tests := []struct {
		name  string
		claim domain.SendClaim
		load  error
		build error
		want  domain.SendConclusion
	}{
		{name: "integration deleted", claim: domain.SendClaim{Request: testRequest()},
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

func TestAttemptAfterTheRoleMovedGoesBackToTheQueue(t *testing.T) {
	m := newAttemptMocks(t, workspaceWith(emailIntegration("second", domain.EmailProviderKindSMTP), emailIntegration("first", domain.EmailProviderKindSMTP)))
	m.loads(t, testRequest(), testContact())
	conclusion := m.concludes()
	m.attempts.Run(context.Background(), testWorkspace, domain.SendClaim{Request: testRequest(), IntegrationID: "first"}, time.Now())
	assert.Equal(t, domain.SendConclusion{DeferReason: domain.DeferReasonTransientError}, *conclusion, "at once, and the attempt counts")
}

func TestPinnedEmailStaysAtItsProvider(t *testing.T) {
	m := newAttemptMocks(t, workspaceWith(emailIntegration("second", domain.EmailProviderKindSMTP), emailIntegration("first", domain.EmailProviderKindSparkPost)))
	request := testRequest()
	request.PinnedIntegrationID, request.ForcedIntegrationID = "first", "second"
	m.loads(t, request, testContact())
	m.builds()
	m.authorizes()
	m.transport.EXPECT().Transmit(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, sent domain.SendEmailProviderRequest) error {
		assert.Equal(t, domain.EmailProviderKindSparkPost, sent.Provider.Kind)
		return nil
	})
	m.concludes()
	m.attempts.Run(context.Background(), testWorkspace, domain.SendClaim{Request: request, IntegrationID: "first"}, time.Now())
}

func TestLostOrRefusedCheckCallsNoProvider(t *testing.T) {
	for _, lost := range []error{domain.ErrSendLeaseLost, domain.ErrSendAlreadyAccepted} {
		m := newAttemptMocks(t, workspaceWith(emailIntegration("first", domain.EmailProviderKindSMTP)))
		m.loads(t, testRequest(), testContact())
		m.builds()
		m.store.EXPECT().Authorize(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return(domain.SendVerdict{}, lost)
		m.attempts.Run(context.Background(), testWorkspace, domain.SendClaim{Request: testRequest(), IntegrationID: "first"}, time.Now())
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
			m := newAttemptMocks(t, workspaceWith(emailIntegration("first", domain.EmailProviderKindSMTP)))
			m.loads(t, testRequest(), testContact())
			m.builds()
			tt.change(&m.check)
			verdict := m.authorizes()
			m.attempts.Run(context.Background(), testWorkspace, domain.SendClaim{Request: testRequest(), IntegrationID: "first"}, time.Now())
			require.NotNil(t, verdict.Conclusion)
			tt.want.RetryIn = verdict.Conclusion.RetryIn
			assert.Equal(t, tt.want, *verdict.Conclusion)
			assert.Nil(t, verdict.Trace)
		})
	}
}

func TestEmailLeavesExactlyAtTheMargin(t *testing.T) {
	now := time.Now()
	check := domain.SendFinalCheck{Now: now, ExpiresAt: now.Add(decision.TransmitMargin), LeaseUntil: now.Add(decision.TransmitMargin)}
	assert.NotNil(t, decideDeparture(testRequest(), check, preparedFor(domain.EmailProviderKindSMTP, nil, nil)).Trace)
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
			verdict := decideDeparture(request, check, preparedFor(domain.EmailProviderKindSMTP, nil, nil))
			if want && !reply {
				assert.NotNil(t, verdict.Trace, "status %q", status)
				continue
			}
			require.NotNil(t, verdict.Conclusion, "status %q, reply %t", status, reply)
			assert.Equal(t, domain.NotSentCauseAutomationExited, verdict.Conclusion.Cause)
		}
	}
}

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
		{"complained on the list", domain.SendFinalCheck{ListStatus: domain.ContactListStatusComplained}, false, domain.NotSentCauseComplaint},
		{"bounced on the list", domain.SendFinalCheck{ListStatus: domain.ContactListStatusBounced}, true, domain.NotSentCauseHardBounce},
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
	assert.Equal(t, decision.RecipientAllowed, blockOf(transactional, states[6].check))
	commercial.OverrideHardBounce = true
	assert.Equal(t, decision.RecipientHardBounced, blockOf(commercial, states[6].check))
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
			require.Len(t, prepared.channelOptions.RemovedRecipients, len(tt.blocked))
			assert.Equal(t, "Hello", *prepared.channelOptions.Subject)
			for i, removed := range prepared.channelOptions.RemovedRecipients {
				assert.Equal(t, domain.RemovedRecipient{Address: tt.blocked[i], Cause: domain.NotSentCauseHardBounce}, removed)
			}
		})
	}
}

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

func TestConclusionIsWrittenAgainWhenTheDatabaseFails(t *testing.T) {
	m := newAttemptMocks(t, workspaceWith(emailIntegration("first", domain.EmailProviderKindSMTP)))
	m.loads(t, testRequest(), testContact())
	m.builds()
	m.authorizes()
	m.transport.EXPECT().Transmit(gomock.Any(), gomock.Any()).Return(nil).Times(1)
	gomock.InOrder(
		m.store.EXPECT().Conclude(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return(errors.New("database away")).Times(2),
		m.store.EXPECT().Conclude(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return(nil),
	)
	m.attempts.Run(context.Background(), testWorkspace, domain.SendClaim{Request: testRequest(), IntegrationID: "first"}, time.Now())
}

func TestHistoryTextAlwaysFitsItsColumn(t *testing.T) {
	text := historyText("\x00" + strings.Repeat("é", 300) + "\xff")
	assert.Equal(t, historyTextLength, utf8.RuneCountInString(text))
	assert.Equal(t, strings.Repeat("é", historyTextLength), text)
	assert.Equal(t, "ab", historyText("a\x00\xffb"))
}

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
