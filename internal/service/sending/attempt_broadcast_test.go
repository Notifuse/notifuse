package sending

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

func broadcastRequest() domain.SendRequest {
	request := testRequest()
	request.Source, request.SourceID, request.Role, request.Priority = domain.SendSourceBroadcast, "campaign", domain.SendRoleMarketing, 5
	request.Commercial, request.ListID, request.Variation, request.ResumeSeq = true, "news", 2, 3
	return request
}

// broadcastAttempt is an attempt at an email of a broadcast that sends.
func broadcastAttempt(t *testing.T) *attemptMocks {
	m := newAttemptMocks(t, workspaceWith(emailIntegration("first", domain.EmailProviderKindSMTP)))
	m.store.EXPECT().LoadInputs(gomock.Any(), testWorkspace, gomock.Any()).Return(domain.SendAttemptInputs{Contact: testContact()}, nil)
	m.check.BroadcastStatus, m.check.BroadcastResumeSeq = domain.BroadcastStatusProcessing, 3
	return m
}

func (m *attemptMocks) buildsLetter() {
	m.builder.EXPECT().Build(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, request BuildRequest) (*BuiltEmail, error) {
		return &BuiltEmail{
			Request:    domain.SendEmailProviderRequest{MessageID: request.MessageID, FromAddress: "hello@example.com", To: request.Contact.Email, Provider: request.Provider},
			TemplateID: "other", TemplateVersion: 4,
		}, nil
	})
	m.transport.EXPECT().Prepare(gomock.Any(), gomock.Any()).Return(nil)
}

func (m *attemptMocks) runBroadcast(request domain.SendRequest) {
	m.attempts.Run(context.Background(), testWorkspace, domain.SendClaim{Request: request, IntegrationID: "first"}, time.Now())
}

func TestBroadcastEmailIsBuiltFromItsBroadcast(t *testing.T) {
	m := broadcastAttempt(t)
	m.builder.EXPECT().Build(gomock.Any(), gomock.Any()).DoAndReturn(func(ctx context.Context, request BuildRequest) (*BuiltEmail, error) {
		assert.Nil(t, request.Inputs)
		assert.Equal(t, &BroadcastEmail{BroadcastID: "campaign", ListID: "news", Commercial: true, Variation: 2, ResumeSeq: 3}, request.Broadcast)
		deadline, _ := ctx.Deadline()
		assert.Greater(t, time.Until(deadline), RecipientFeedTimeout, "the feed of the recipient has its time")
		return &BuiltEmail{Request: domain.SendEmailProviderRequest{MessageID: request.MessageID, FromAddress: "hello@example.com", To: request.Contact.Email, Provider: request.Provider},
			TemplateID: "other", TemplateVersion: 4}, nil
	})
	m.transport.EXPECT().Prepare(gomock.Any(), gomock.Any()).Return(nil)
	verdict := m.authorizes()
	m.transport.EXPECT().Transmit(gomock.Any(), gomock.Any()).Return(nil)
	conclusion := m.concludes()
	m.runBroadcast(broadcastRequest())
	require.NotNil(t, verdict.Trace)
	assert.Equal(t, "other", verdict.Trace.TemplateID)
	assert.EqualValues(t, 4, verdict.Trace.TemplateVersion)
	assert.Contains(t, verdict.Trace.SMTPMessageID, "@example.com")
	assert.Equal(t, domain.MessageStatusSent, conclusion.Status)
}

// Requirements: SEND-062.
func TestLastCheckReadsTheBroadcast(t *testing.T) {
	skipped := func(cause domain.NotSentCause) domain.SendConclusion {
		return domain.SendConclusion{Status: domain.MessageStatusSkipped, Cause: cause}
	}
	back := domain.SendConclusion{FreeAttempt: true}
	tests := map[string]struct {
		change func(*domain.SendFinalCheck)
		want   domain.SendConclusion
	}{
		"resumed since the claim": {func(c *domain.SendFinalCheck) { c.BroadcastResumeSeq = 4 }, back},
		"stopped after its deadline": {func(c *domain.SendFinalCheck) {
			c.BroadcastStatus, c.ExpiresAt = domain.BroadcastStatusPaused, c.Now.Add(-time.Hour)
		}, back},
		"stopped, contact gone": {func(c *domain.SendFinalCheck) {
			c.BroadcastStatus, c.ContactGone = domain.BroadcastStatusPaused, true
		}, domain.SendConclusion{Status: domain.MessageStatusSkipped, Cause: domain.NotSentCauseContactDeleted, EraseContent: true}},
		"stopped, address changed": {func(c *domain.SendFinalCheck) {
			c.BroadcastStatus, c.AddressChanged = domain.BroadcastStatusPaused, true
		}, domain.SendConclusion{Status: domain.MessageStatusSkipped, Cause: domain.NotSentCauseAddressChanged, EraseContent: true}},
		"past its deadline":           {func(c *domain.SendFinalCheck) { c.ExpiresAt = c.Now }, domain.SendConclusion{Status: domain.MessageStatusExpired, Cause: domain.NotSentCauseExpired}},
		"no longer in the list":       {func(c *domain.SendFinalCheck) { c.OutsideAudience = domain.NotSentCauseRemovedFromList }, skipped(domain.NotSentCauseRemovedFromList)},
		"unsubscribed since the copy": {func(c *domain.SendFinalCheck) { c.ListStatus = domain.ContactListStatusUnsubscribed }, skipped(domain.NotSentCauseUnsubscribed)},
	}
	for _, status := range []domain.BroadcastStatus{domain.BroadcastStatusDraft, domain.BroadcastStatusScheduled, domain.BroadcastStatusPaused, domain.BroadcastStatusProcessed,
		domain.BroadcastStatusCancelled, domain.BroadcastStatusFailed, "", "unknown"} {
		tests["status "+string(status)] = struct {
			change func(*domain.SendFinalCheck)
			want   domain.SendConclusion
		}{func(c *domain.SendFinalCheck) { c.BroadcastStatus = status }, back}
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			m := broadcastAttempt(t)
			m.buildsLetter()
			tt.change(&m.check)
			verdict := m.authorizes()
			m.runBroadcast(broadcastRequest())
			require.NotNil(t, verdict.Conclusion)
			assert.Equal(t, tt.want, *verdict.Conclusion)
			assert.Nil(t, verdict.Trace)
		})
	}
}

// Requirements: SEND-176.
func TestBroadcastEmailThatCannotBeBuilt(t *testing.T) {
	for name, tt := range map[string]struct {
		err  error
		want domain.SendConclusion
	}{
		"for a reason they all share": {&domain.ErrBroadcastCannotBuild{Cause: domain.BroadcastPauseCauseDataFeedError, Err: errors.New("status 500")},
			domain.SendConclusion{FreeAttempt: true, PauseBroadcast: domain.BroadcastPauseCauseDataFeedError}},
		"for its own content": {&domain.SendBuildError{Cause: domain.NotSentCauseBuildError, Err: errors.New("no such filter")},
			domain.SendConclusion{Status: domain.MessageStatusFailed, Cause: domain.NotSentCauseBuildError, FromContent: true}},
	} {
		t.Run(name, func(t *testing.T) {
			m := broadcastAttempt(t)
			m.builder.EXPECT().Build(gomock.Any(), gomock.Any()).Return(nil, tt.err)
			conclusion := m.concludes()
			m.runBroadcast(broadcastRequest())
			conclusion.Detail = ""
			assert.Equal(t, tt.want, *conclusion)
		})
	}
	t.Run("while the server stops", func(t *testing.T) {
		m := broadcastAttempt(t)
		ctx, stop := context.WithCancel(context.Background())
		m.builder.EXPECT().Build(gomock.Any(), gomock.Any()).DoAndReturn(func(context.Context, BuildRequest) (*BuiltEmail, error) {
			stop()
			return nil, &domain.ErrBroadcastCannotBuild{Cause: domain.BroadcastPauseCauseDataFeedError, Err: context.Canceled}
		})
		conclusion := m.concludes()
		m.attempts.Run(ctx, testWorkspace, domain.SendClaim{Request: broadcastRequest(), IntegrationID: "first"}, time.Now())
		assert.Equal(t, domain.SendConclusion{FreeAttempt: true}, *conclusion, "the broadcast goes on elsewhere")
	})
}

func TestPauseThatCannotBeWrittenCostsAnAttempt(t *testing.T) {
	m := broadcastAttempt(t)
	m.builder.EXPECT().Build(gomock.Any(), gomock.Any()).Return(nil, &domain.ErrBroadcastCannotBuild{Cause: domain.BroadcastPauseCauseDataFeedError, Err: errors.New("status 500")})
	var written []domain.SendConclusion
	m.store.EXPECT().Conclude(gomock.Any(), testWorkspace, gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, _ string, _ domain.SendClaim, conclusion domain.SendConclusion, _ domain.IntegrationUpdate) error {
			written = append(written, conclusion)
			if len(written) == 1 {
				return errors.New("database away")
			}
			return nil
		}).Times(2)
	m.runBroadcast(broadcastRequest())
	assert.Equal(t, domain.BroadcastPauseCauseDataFeedError, written[0].PauseBroadcast)
	assert.Empty(t, written[1].PauseBroadcast)
	assert.False(t, written[1].FreeAttempt)
	assert.Positive(t, written[1].RetryIn)
}

func TestPanicOfAnAttemptCostsItAnAttempt(t *testing.T) {
	last := broadcastRequest()
	last.Attempts = last.MaxAttempts
	t.Run("while it builds", func(t *testing.T) {
		for request, want := range map[*domain.SendRequest]domain.SendConclusion{
			new(broadcastRequest()): {DeferReason: domain.DeferReasonTransientError}, &last: {Status: domain.MessageStatusFailed, Cause: domain.NotSentCauseMaxAttemptsExhausted},
		} {
			m := broadcastAttempt(t)
			m.builder.EXPECT().Build(gomock.Any(), gomock.Any()).DoAndReturn(func(context.Context, BuildRequest) (*BuiltEmail, error) { panic("ada@example.com") })
			conclusion := m.concludes()
			m.runBroadcast(*request)
			want.RetryIn = conclusion.RetryIn
			assert.Equal(t, want, *conclusion, "nothing of the panic is written")
		}
	})
	t.Run("while it leaves", func(t *testing.T) {
		m := broadcastAttempt(t)
		m.buildsLetter()
		m.authorizes()
		m.transport.EXPECT().Transmit(gomock.Any(), gomock.Any()).DoAndReturn(func(context.Context, *domain.SendEmailProviderRequest) error { panic("the provider") })
		conclusion := m.concludes()
		m.runBroadcast(broadcastRequest())
		assert.True(t, conclusion.Ambiguous, "the provider may have it")
		assert.Equal(t, "first", conclusion.IntegrationID)
		assert.Equal(t, domain.DeferReasonAmbiguousRetry, conclusion.DeferReason)
	})
}
