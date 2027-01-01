package sending

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

type admissionMocks struct {
	store         *MockAdmissionStore
	builder       *MockBuilder
	notifications *MockNotifications
	hints         *MockHints
	admission     *Admission
	workspace     *domain.Workspace
}

func newAdmissionMocks(t *testing.T, config AdmissionConfig) *admissionMocks {
	ctrl := gomock.NewController(t)
	m := &admissionMocks{
		store: NewMockAdmissionStore(ctrl), builder: NewMockBuilder(ctrl), notifications: NewMockNotifications(ctrl), hints: NewMockHints(ctrl),
		workspace: workspaceWith(emailIntegration("tx", domain.EmailProviderKindSMTP), emailIntegration("mkt", domain.EmailProviderKindSMTP)),
	}
	workspaces := NewMockWorkspaces(ctrl)
	workspaces.EXPECT().GetByID(gomock.Any(), testWorkspace).DoAndReturn(func(context.Context, string) (*domain.Workspace, error) { return m.workspace, nil }).AnyTimes()
	config.SecretKey = testSecret
	m.admission = NewAdmission(m.store, m.builder, workspaces, m.notifications, m.hints, testLogger(), config)
	return m
}

func transactionalSend() domain.DirectSend {
	return domain.DirectSend{
		WorkspaceID: testWorkspace, Source: domain.SendSourceTransactional, NotificationID: "welcome", CanWriteContacts: true,
		Contact: &domain.Contact{Email: "Ada@Example.com"}, Data: domain.MapOfAny{"count": 3},
	}
}

func (m *admissionMocks) previews(contact *domain.Contact) *gomock.Call {
	return m.store.EXPECT().PreviewContact(gomock.Any(), testWorkspace, gomock.Any(), gomock.Any()).
		Return(domain.SendContactPreview{Lookup: domain.ContactUpsertLookup{Email: contact.Email, ByEmail: contact.ID}, Contact: contact}, nil)
}

func (m *admissionMocks) notifies(settings domain.SendNotificationSettings) {
	m.notifications.EXPECT().Get(gomock.Any(), testWorkspace, "welcome").Return(&domain.TransactionalNotification{
		ID: "welcome", Channels: domain.ChannelTemplates{domain.TransactionalChannelEmail: {TemplateID: "tpl"}},
	}, nil).AnyTimes()
	m.store.EXPECT().NotificationSettings(gomock.Any(), testWorkspace, "welcome").Return(settings, nil).AnyTimes()
}

func (m *admissionMocks) builds(seen *BuildRequest) *gomock.Call {
	return m.builder.EXPECT().Build(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, request BuildRequest) (*BuiltEmail, error) {
		if seen != nil {
			*seen = request
		}
		return &BuiltEmail{Request: domain.SendEmailProviderRequest{FromAddress: "hello@example.com"}, SenderID: "sender-tx", TemplateVersion: 4}, nil
	})
}

func (m *admissionMocks) admits(written *domain.SendAdmission) *gomock.Call {
	return m.store.EXPECT().Admit(gomock.Any(), testWorkspace, gomock.Any()).DoAndReturn(func(_ context.Context, _ string, admission domain.SendAdmission) (domain.DirectSendResult, error) {
		*written = admission
		return domain.DirectSendResult{MessageID: admission.Request.ID}, nil
	})
}

func TestAdmissionStoresWhatTheAttemptWillRead(t *testing.T) {
	m := newAdmissionMocks(t, AdmissionConfig{})
	m.previews(testContact())
	m.store.EXPECT().CountWaiting(gomock.Any(), testWorkspace, maxWaiting).Return(0, nil)
	m.notifies(domain.SendNotificationSettings{})
	var seen BuildRequest
	var written domain.SendAdmission
	m.builds(&seen)
	m.admits(&written)
	m.hints.EXPECT().WorkAdded(gomock.Any(), testWorkspace, domain.SendRoleTransactional).Return(errors.New("system database away"))

	send := transactionalSend()
	result, err := m.admission.Send(context.Background(), send)
	require.NoError(t, err, "a lost hint does not fail the call")
	assert.Equal(t, written.Request.ID, result.MessageID)

	assert.Equal(t, "tx", seen.IntegrationID)
	assert.Equal(t, testContact(), seen.Contact, "the email is built for the contact as it will be")
	assert.Equal(t, domain.MapOfAny{"count": float64(3)}, seen.Inputs.Data, "the data as the attempt reads it")
	assert.Equal(t, "ada@example.com", written.Request.ContactEmail)
	assert.Equal(t, testContactID, written.Request.ContactID)
	assert.EqualValues(t, 4, written.Request.TemplateVersion)
	inputs, err := openInputs(written.Inputs, written.Request.ID, []string{testSecret})
	require.NoError(t, err)
	assert.Equal(t, "sender-tx", inputs.Envelope.SenderID)
	assert.Equal(t, "hello@example.com", inputs.Envelope.SenderEmail)
	assert.Equal(t, seen.Inputs.Data, inputs.Data)
}

// Requirements: SEND-007.
func TestEachSourceHasItsOwnRules(t *testing.T) {
	day := 24 * time.Hour
	tests := []struct {
		name     string
		source   domain.SendSource
		settings domain.SendNotificationSettings
		want     domain.SendRequest
		validity time.Duration
	}{
		{"API", domain.SendSourceTransactional, domain.SendNotificationSettings{}, domain.SendRequest{Role: domain.SendRoleTransactional, Priority: 2, MaxAttempts: 8}, day},
		{"API, configured", domain.SendSourceTransactional, domain.SendNotificationSettings{Validity: time.Hour, OverrideHardBounce: true},
			domain.SendRequest{Role: domain.SendRoleTransactional, Priority: 2, MaxAttempts: 8, OverrideHardBounce: true}, time.Hour},
		{"API, out of bounds", domain.SendSourceTransactional, domain.SendNotificationSettings{Validity: time.Second}, domain.SendRequest{Role: domain.SendRoleTransactional, Priority: 2, MaxAttempts: 8}, day},
		{"SMTP relay", domain.SendSourceSMTPRelay, domain.SendNotificationSettings{}, domain.SendRequest{Role: domain.SendRoleTransactional, Priority: 2, MaxAttempts: 8}, day},
		{"authentication", domain.SendSourceAuthHook, domain.SendNotificationSettings{},
			domain.SendRequest{Role: domain.SendRoleTransactional, Priority: 1, MaxAttempts: 5, OverrideHardBounce: true}, 15 * time.Minute},
		{"double opt-in", domain.SendSourceDoubleOptin, domain.SendNotificationSettings{}, domain.SendRequest{Role: domain.SendRoleTransactional, Priority: 2, MaxAttempts: 8, ListID: "news"}, day},
		{"automation", domain.SendSourceAutomation, domain.SendNotificationSettings{},
			domain.SendRequest{Role: domain.SendRoleMarketing, Commercial: true, Priority: 1, MaxAttempts: 8, ListID: "news", ContactAutomationID: "journey"}, 6 * day},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := newAdmissionMocks(t, AdmissionConfig{})
			send := domain.DirectSend{WorkspaceID: testWorkspace, Source: tt.source, Contact: testContact(), CanWriteContacts: true, TemplateID: "tpl", ListID: "news"}
			tt.want.SourceID = "news"
			var written domain.SendAdmission
			var seen BuildRequest
			switch tt.source {
			case domain.SendSourceAutomation:
				tt.want.SourceID = "auto"
				send.Journey = &domain.SendJourney{AutomationID: "auto", AutomationName: "Welcome", TriggerEvent: map[string]interface{}{"name": "x"}}
				send.Journey.Advance.Next = &domain.ContactAutomation{ID: "journey"}
				send.MessageID = "ws1_chosen"
			case domain.SendSourceDoubleOptin:
			default:
				send.NotificationID, send.TemplateID, send.ListID = "welcome", "", ""
				tt.want.SourceID = "welcome"
				m.previews(testContact())
				m.notifies(tt.settings)
			}
			if tt.want.Role == domain.SendRoleTransactional {
				m.store.EXPECT().CountWaiting(gomock.Any(), gomock.Any(), gomock.Any()).Return(0, nil)
			}
			m.builds(&seen)
			m.admits(&written)
			m.hints.EXPECT().WorkAdded(gomock.Any(), testWorkspace, tt.want.Role).Return(nil)
			_, err := m.admission.Send(context.Background(), send)
			require.NoError(t, err)

			tt.want.ID, tt.want.Source, tt.want.TemplateID, tt.want.TemplateVersion = written.Request.ID, tt.source, "tpl", 4
			tt.want.Status, tt.want.ContactID, tt.want.ContactEmail = domain.SendRequestStatusQueued, testContactID, "ada@example.com"
			assert.Equal(t, tt.want, written.Request)
			assert.Equal(t, tt.validity, written.Validity)
			assert.Equal(t, send.Journey != nil, written.Journey != nil)
			if tt.want.Role == domain.SendRoleMarketing {
				assert.Equal(t, "mkt", seen.IntegrationID)
				assert.Equal(t, "ws1_chosen", written.Request.ID, "the step already recorded this id")
				assert.Equal(t, domain.MapOfAny{"trigger_event": map[string]interface{}{"name": "x"}}, seen.Inputs.Data)
			}
		})
	}
}

func TestBroadcastsAreNotDirectSends(t *testing.T) {
	for _, source := range []domain.SendSource{domain.SendSourceBroadcast, "", "unknown"} {
		send := transactionalSend()
		send.Source = source
		_, err := newAdmissionMocks(t, AdmissionConfig{}).admission.Send(context.Background(), send)
		assert.Error(t, err, "source %q", source)
	}
}

// Requirements: SEND-044, SEND-046, SEND-103.
func TestAdmissionRefusesInOrder(t *testing.T) {
	key := "order-1"
	keyed := transactionalSend()
	keyed.ExternalID = &key

	t.Run("demo mode reads nothing", func(t *testing.T) {
		_, err := newAdmissionMocks(t, AdmissionConfig{DemoMode: true}).admission.Send(context.Background(), keyed)
		assert.ErrorIs(t, err, domain.ErrSendingDemo)
	})
	t.Run("identifiers in conflict, before the key", func(t *testing.T) {
		m := newAdmissionMocks(t, AdmissionConfig{})
		m.store.EXPECT().PreviewContact(gomock.Any(), gomock.Any(), gomock.Any(), false).
			Return(domain.SendContactPreview{Lookup: domain.ContactUpsertLookup{Email: "a@x.com", ExternalID: "e", ByEmail: "c1", ByExternalID: "c2"}}, nil)
		_, err := m.admission.Send(context.Background(), keyed)
		var conflict *domain.ErrContactIdentityConflict
		assert.ErrorAs(t, err, &conflict)
	})
	t.Run("a known key answers without an integration, full or not", func(t *testing.T) {
		m := newAdmissionMocks(t, AdmissionConfig{MaxWaiting: 1})
		m.workspace = workspaceWith()
		m.previews(testContact())
		m.store.EXPECT().ExternalIDState(gomock.Any(), testWorkspace, key).Return(domain.SendKeyState{MessageID: "first", Status: domain.MessageStatusSent}, nil)
		result, err := m.admission.Send(context.Background(), keyed)
		require.NoError(t, err)
		assert.Equal(t, domain.DirectSendResult{MessageID: "first", AlreadyKnown: true, Status: domain.MessageStatusSent}, result)
	})
	t.Run("too many emails waiting", func(t *testing.T) {
		m := newAdmissionMocks(t, AdmissionConfig{MaxWaiting: 5})
		m.previews(testContact())
		m.store.EXPECT().ExternalIDState(gomock.Any(), testWorkspace, key).Return(domain.SendKeyState{}, nil)
		m.store.EXPECT().CountWaiting(gomock.Any(), testWorkspace, 5).Return(5, nil)
		_, err := m.admission.Send(context.Background(), keyed)
		assert.ErrorIs(t, err, domain.ErrSendingBusy)
	})
	t.Run("no integration", func(t *testing.T) {
		m := newAdmissionMocks(t, AdmissionConfig{})
		m.workspace = workspaceWith()
		m.previews(testContact())
		m.notifies(domain.SendNotificationSettings{})
		m.store.EXPECT().CountWaiting(gomock.Any(), gomock.Any(), gomock.Any()).Return(0, nil)
		_, err := m.admission.Send(context.Background(), transactionalSend())
		assert.ErrorIs(t, err, domain.ErrSendingNoProvider)
	})
	t.Run("an email that does not build writes nothing", func(t *testing.T) {
		m := newAdmissionMocks(t, AdmissionConfig{})
		m.previews(testContact())
		m.notifies(domain.SendNotificationSettings{})
		m.store.EXPECT().CountWaiting(gomock.Any(), gomock.Any(), gomock.Any()).Return(0, nil)
		m.builder.EXPECT().Build(gomock.Any(), gomock.Any()).Return(nil, &domain.SendBuildError{Cause: domain.NotSentCauseBuildError, Err: &domain.TemplateRenderError{Message: "bad"}})
		_, err := m.admission.Send(context.Background(), transactionalSend())
		var render *domain.TemplateRenderError
		assert.ErrorAs(t, err, &render)
	})
}

// Requirements: SEND-189.
func TestAdmissionRefusesABadContactBeforeReading(t *testing.T) {
	for name, edit := range map[string]func(*domain.DirectSend){
		"no contact": func(s *domain.DirectSend) { s.Contact = nil },
		"companies": func(s *domain.DirectSend) {
			s.Contact.Companies = &domain.ContactCompaniesInput{Entries: make([]domain.ContactCompanyEntry, 1)}
		},
		"no address, without the right to write": func(s *domain.DirectSend) {
			s.Contact, s.CanWriteContacts = &domain.Contact{ID: testContactID}, false
		},
		"bad attachment": func(s *domain.DirectSend) {
			s.EmailOptions.Attachments = []domain.Attachment{{Filename: "a.exe", Content: "!!"}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			send := transactionalSend()
			edit(&send)
			_, err := newAdmissionMocks(t, AdmissionConfig{}).admission.Send(context.Background(), send)
			assert.Error(t, err)
		})
	}
}

// Requirements: SEND-047.
func TestCallerWithoutTheRightToWriteNamesItsContactByEmail(t *testing.T) {
	m := newAdmissionMocks(t, AdmissionConfig{})
	name := &domain.NullableString{String: "Grace"}
	m.store.EXPECT().PreviewContact(gomock.Any(), testWorkspace, gomock.Any(), true).DoAndReturn(func(_ context.Context, _ string, given *domain.Contact, _ bool) (domain.SendContactPreview, error) {
		assert.Nil(t, given.FirstName)
		assert.Nil(t, given.ExternalID)
		return domain.SendContactPreview{Lookup: domain.ContactUpsertLookup{Email: "ada@example.com", ByEmail: testContactID}, Contact: testContact()}, nil
	})
	m.store.EXPECT().CountWaiting(gomock.Any(), gomock.Any(), gomock.Any()).Return(0, nil)
	m.notifies(domain.SendNotificationSettings{})
	m.builds(nil)
	var written domain.SendAdmission
	m.admits(&written)
	m.hints.EXPECT().WorkAdded(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil)

	send := transactionalSend()
	send.CanWriteContacts = false
	send.Contact.FirstName, send.Contact.ExternalID = name, &domain.NullableString{String: "ext"}
	_, err := m.admission.Send(context.Background(), send)
	require.NoError(t, err)
	assert.True(t, written.EmailOnly)
	assert.Nil(t, written.Contact.FirstName)
	assert.Equal(t, name, send.Contact.FirstName, "the contact of the caller is not changed")
}

func TestAdmissionStartsAgainAfterAConcurrentWrite(t *testing.T) {
	retry := fmt.Errorf("taken: %w", domain.ErrSendAdmissionRetry)
	for name, failures := range map[string]int{"twice": 2, "always": admissionAttempts} {
		t.Run(name, func(t *testing.T) {
			m := newAdmissionMocks(t, AdmissionConfig{})
			runs := min(failures+1, admissionAttempts)
			m.previews(testContact()).Times(runs)
			m.store.EXPECT().CountWaiting(gomock.Any(), gomock.Any(), gomock.Any()).Return(0, nil).Times(runs)
			m.notifies(domain.SendNotificationSettings{})
			m.builds(nil).Times(runs)
			ids := map[string]bool{}
			calls := 0
			m.store.EXPECT().Admit(gomock.Any(), gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, _ string, admission domain.SendAdmission) (domain.DirectSendResult, error) {
				ids[admission.Request.ID] = true
				if calls++; calls <= failures {
					return domain.DirectSendResult{}, retry
				}
				return domain.DirectSendResult{MessageID: admission.Request.ID}, nil
			}).Times(runs)
			if failures < admissionAttempts {
				m.hints.EXPECT().WorkAdded(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil)
			}
			_, err := m.admission.Send(context.Background(), transactionalSend())
			assert.Len(t, ids, runs, "each run is a new email")
			if failures < admissionAttempts {
				assert.NoError(t, err)
			} else {
				assert.ErrorIs(t, err, domain.ErrSendingBusy)
			}
		})
	}
}

func TestSlowAdmissionIsBusyUnlessTheCallerLeft(t *testing.T) {
	m := newAdmissionMocks(t, AdmissionConfig{})
	assert.ErrorIs(t, m.admission.busyWhenSlow(context.Background(), context.DeadlineExceeded), domain.ErrSendingBusy)
	interrupted := errors.New("pq: canceling statement due to user request")
	late, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	assert.ErrorIs(t, m.admission.busyWhenSlow(late, interrupted), domain.ErrSendingBusy)
	assert.ErrorIs(t, m.admission.busyWhenSlow(context.Background(), outOfTime(late, interrupted)), domain.ErrSendingBusy)
	left, leave := context.WithCancel(context.Background())
	leave()
	assert.NotErrorIs(t, m.admission.busyWhenSlow(left, interrupted), domain.ErrSendingBusy)
}

func TestForcedIntegrationMustExistAndSendEmails(t *testing.T) {
	workspace := workspaceWith(emailIntegration("tx", domain.EmailProviderKindSMTP))
	workspace.Integrations = append(workspace.Integrations, domain.Integration{ID: "llm", Type: domain.IntegrationTypeLLM})
	for id, valid := range map[string]bool{"tx": true, "llm": false, "gone": false} {
		_, chosen, err := chooseIntegration(workspace, domain.SendEnvelope{Role: domain.SendRoleMarketing, ForcedIntegrationID: id})
		if valid {
			require.NoError(t, err)
			assert.Equal(t, id, chosen)
		} else {
			assert.Error(t, err, id)
		}
	}
}
