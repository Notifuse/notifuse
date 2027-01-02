package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	broadcastmocks "github.com/Notifuse/notifuse/internal/service/broadcast/mocks"
	"github.com/Notifuse/notifuse/internal/service/sending"
	"github.com/Notifuse/notifuse/pkg/notifuse_mjml"
)

const builderMessageID = "11111111-2222-4333-8444-555555555555"

type sendingBuilderFixture struct {
	*SendingEmailBuilder
	email      *referenceEmailService
	templates  *mocks.MockTemplateRepository
	lists      *mocks.MockListRepository
	broadcasts *mocks.MockBroadcastRepository
	feeds      *broadcastmocks.MockDataFeedFetcher
	// versions is what the departure of a broadcast fixed.
	versions  []int64
	workspace *domain.Workspace
	contact   *domain.Contact
	template  *domain.Template
}

func newSendingBuilderFixture(t *testing.T, category domain.TemplateCategory) *sendingBuilderFixture {
	t.Helper()
	ctrl := gomock.NewController(t)
	f := &sendingBuilderFixture{
		templates: mocks.NewMockTemplateRepository(ctrl), lists: mocks.NewMockListRepository(ctrl),
		broadcasts: mocks.NewMockBroadcastRepository(ctrl), feeds: broadcastmocks.NewMockDataFeedFetcher(ctrl),
		workspace: referenceWorkspace(), contact: referenceContact(), template: referenceTemplate(category), versions: []int64{7},
	}
	f.email = newReferenceEmailService(t, ctrl, f.workspace, f.template)
	f.SendingEmailBuilder = NewSendingEmailBuilder(f.email.EmailService, f.templates, f.lists, f.broadcasts, f, f.feeds)
	return f
}

func (f *sendingBuilderFixture) BroadcastTemplateVersions(context.Context, string, string) ([]int64, error) {
	return f.versions, nil
}

func (f *sendingBuilderFixture) request(source domain.SendSource, integrationID string) sending.BuildRequest {
	return sending.BuildRequest{
		Workspace: f.workspace, IntegrationID: integrationID, Provider: &f.workspace.GetIntegrationByID(integrationID).EmailProvider,
		MessageID: builderMessageID, Contact: f.contact,
		Inputs: &domain.SendInputs{Envelope: domain.SendEnvelope{Source: source, TemplateID: "tpl"}},
	}
}

// send builds, prepares and transmits, then keeps the history row the engine would write.
func (f *sendingBuilderFixture) send(t *testing.T, request sending.BuildRequest, history domain.MessageHistory) {
	t.Helper()
	built, err := f.Build(context.Background(), request)
	require.NoError(t, err)
	assert.Empty(t, f.email.requests, "a build sends nothing")
	assert.Empty(t, f.email.history, "a build writes nothing")
	require.NoError(t, f.Prepare(context.Background(), &built.Request))
	require.NoError(t, f.Transmit(context.Background(), built.Request))

	history.ID, history.ContactEmail, history.ContactID = request.MessageID, f.contact.Email, f.contact.IDPointer()
	history.TemplateID, history.TemplateVersion, history.Channel = request.Inputs.Envelope.TemplateID, built.TemplateVersion, "email"
	history.MessageData, history.ChannelOptions = built.MessageData, built.ChannelOptions
	history.OpensTracked, history.ClicksTracked = built.OpensTracked, built.ClicksTracked
	history.SentAt, history.CreatedAt, history.UpdatedAt = time.Now(), time.Now(), time.Now()
	f.email.history = append(f.email.history, &history)
}

func TestEngineBuildsTheTransactionalEmailsOfThePreviousOne(t *testing.T) {
	tracking := notifuse_mjml.TrackingSettings{UTMSource: "shop", UTMMedium: "email", UTMCampaign: "orders"}
	for name, edit := range map[string]func(*sendingBuilderFixture, *domain.SendInputs){
		"transactional_tracked": func(*sendingBuilderFixture, *domain.SendInputs) {},
		"transactional_translated_with_custom_text": func(f *sendingBuilderFixture, _ *domain.SendInputs) {
			f.contact.Language = &domain.NullableString{String: "fr"}
		},
		"transactional_tracking_disabled": func(_ *sendingBuilderFixture, in *domain.SendInputs) {
			in.Envelope.Tracking.TrackingMode = notifuse_mjml.TrackingModeDisabled
		},
		"transactional_with_copies": func(_ *sendingBuilderFixture, in *domain.SendInputs) {
			in.Envelope.Options.CC, in.Envelope.Options.BCC = []string{"cc@example.com"}, []string{"bcc@example.com"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSendingBuilderFixture(t, domain.TemplateCategoryTransactional)
			request := f.request(domain.SendSourceTransactional, "tx")
			request.Inputs.Envelope.Tracking = tracking
			// The data comes back from JSON: a number is a float64 there.
			request.Inputs.Data = domain.MapOfAny{"order": map[string]any{"id": float64(42)}}
			edit(f, request.Inputs)
			f.send(t, request, domain.MessageHistory{TransactionalNotificationID: strPtr("order")})
			f.email.compare(t, name)
		})
	}
}

func TestEngineBuildsTheDoubleOptinEmailOfThePreviousOne(t *testing.T) {
	f := newSendingBuilderFixture(t, domain.TemplateCategoryOptIn)
	f.lists.EXPECT().GetListByID(gomock.Any(), "ws", "news").Return(&domain.List{ID: "news", Name: "News list"}, nil)
	// The reference comes from the previous engine, which used the marketing integration.
	request := f.request(domain.SendSourceDoubleOptin, "mkt")
	request.Inputs.Envelope.ListID = "news"
	f.send(t, request, domain.MessageHistory{})
	f.email.compare(t, "double_optin_tracked")
}

func TestEngineBuildsTheAutomationEmail(t *testing.T) {
	f := newSendingBuilderFixture(t, domain.TemplateCategoryMarketing)
	f.templates.EXPECT().GetTemplateByID(gomock.Any(), "ws", "tpl", int64(0)).Return(f.template, nil)
	f.lists.EXPECT().GetListByID(gomock.Any(), "ws", "news").Return(&domain.List{ID: "news", Name: "News list"}, nil).Times(2)
	request := f.request(domain.SendSourceAutomation, "mkt")
	request.Inputs.Envelope.ListID, request.Inputs.Envelope.SourceID, request.Inputs.Envelope.AutomationName = "news", "auto", "Welcome"
	trigger := map[string]interface{}{"name": "purchase"}
	request.Inputs.Data = domain.MapOfAny{"trigger_event": trigger}
	built, err := f.Build(context.Background(), request)
	require.NoError(t, err)

	want, err := f.automations.buildAutomationEmail(context.Background(), automationEmailInput{
		Workspace: f.workspace, Provider: request.Provider, Template: f.template, Contact: f.contact, ListID: "news",
		AutomationID: "auto", AutomationName: "Welcome", TriggerEvent: trigger, MessageID: builderMessageID,
	})
	require.NoError(t, err)
	assert.Equal(t, readableReference(t, want.HTML, builderMessageID), readableReference(t, built.Request.Content, builderMessageID))
	assert.Contains(t, built.Request.Content, "purchase")
	assert.Equal(t, want.Subject, built.Request.Subject)
	assert.Equal(t, "hello@acme.io", built.Request.FromAddress)
	assert.Equal(t, "ada@example.com", built.Request.To)
	assert.NotEmpty(t, built.Request.EmailOptions.ListUnsubscribeURL)
	assert.Equal(t, "main", built.SenderID)
	assert.EqualValues(t, 7, built.TemplateVersion)
	assert.Equal(t, map[string]interface{}{domain.MessageMetadataRenderedLanguage: ""}, built.MessageData.Metadata, "the base content")
	assert.NotNil(t, built.MessageData.Data["contact"])
	opens, clicks := want.Tracking.TrackedFlags()
	assert.Equal(t, []*bool{opens, clicks}, []*bool{built.OpensTracked, built.ClicksTracked})
	require.NotNil(t, built.Request.DKIMSnapshot)
}

func TestEmailWithAttachmentsCarriesThem(t *testing.T) {
	f := newSendingBuilderFixture(t, domain.TemplateCategoryTransactional)
	request := f.request(domain.SendSourceTransactional, "tx")
	request.Inputs.Attachments = []domain.Attachment{{Filename: "a.txt", Content: "aGVsbG8=", ContentType: "text/plain"}}
	built, err := f.Build(context.Background(), request)
	require.NoError(t, err)
	assert.Equal(t, request.Inputs.Attachments, built.Request.EmailOptions.Attachments)
}

// Requirements: SEND-037, SEND-097.
func TestEmailKeepsTheSenderItWasTakenWith(t *testing.T) {
	tests := []struct {
		name            string
		id, email, want string
		byAddress       bool
		removed         bool
	}{
		{name: "none chosen yet", want: "hello@acme.io"},
		{name: "by its ID", id: "billing", email: "old@acme.io", want: "billing@other.io"},
		{name: "by its address at another integration", id: "elsewhere", email: "Billing@Other.io", want: "billing@other.io"},
		{name: "its address before its ID", id: "main", email: "billing@other.io", want: "billing@other.io"},
		{name: "by its address only, it was corrected", id: "billing", email: "old@acme.io", byAddress: true, removed: true},
		{name: "by its address only", id: "main", email: "Billing@Other.io", byAddress: true, want: "billing@other.io"},
		{name: "removed", id: "gone", email: "gone@acme.io", removed: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newSendingBuilderFixture(t, domain.TemplateCategoryTransactional)
			request := f.request(domain.SendSourceTransactional, "tx")
			request.Inputs.Envelope.SenderID, request.Inputs.Envelope.SenderEmail = tt.id, tt.email
			request.SenderByAddress = tt.byAddress
			built, err := f.Build(context.Background(), request)
			if tt.removed {
				var final *domain.SendBuildError
				require.ErrorAs(t, err, &final)
				assert.Equal(t, domain.NotSentCauseSenderRemoved, final.Cause)
				assert.ErrorIs(t, err, domain.ErrSenderNotFound)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, built.Request.FromAddress)
		})
	}
}

// Requirements: SEND-097.
func TestFallbackSenderIsTheOneOfItsAddress(t *testing.T) {
	for name, id := range map[string]string{"without an ID": "", "with the ID of another one": "main"} {
		t.Run(name, func(t *testing.T) {
			f := newSendingBuilderFixture(t, domain.TemplateCategoryTransactional)
			request := f.request(domain.SendSourceTransactional, "tx")
			request.Provider.Senders = append(request.Provider.Senders, domain.EmailSender{ID: id, Email: "support@acme.io", Name: "Support"})
			senders := slices.Clone(request.Provider.Senders)
			request.Inputs.Envelope.SenderID, request.Inputs.Envelope.SenderEmail = "elsewhere", "support@acme.io"
			request.SenderByAddress = true
			built, err := f.Build(context.Background(), request)
			require.NoError(t, err)
			assert.Equal(t, "support@acme.io", built.Request.FromAddress)
			assert.Equal(t, "Support", built.Request.FromName)
			assert.Same(t, request.Provider, built.Request.Provider, "it leaves by the integration as it is")
			assert.Equal(t, senders, request.Provider.Senders, "the settings are shared: a build changes nothing there")
		})
	}
}

func TestBuildFailuresAreFinalOnlyWhenTheyComeBack(t *testing.T) {
	expired, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	tests := []struct {
		name  string
		ctx   context.Context
		err   error
		cause domain.NotSentCause
	}{
		{"template deleted", context.Background(), &emailReadError{fmt.Errorf("get: %w", &domain.ErrTemplateNotFound{Message: "gone"})}, domain.NotSentCauseTemplateDeleted},
		{"list deleted", context.Background(), &emailReadError{&domain.ErrListNotFound{Message: "gone"}}, domain.NotSentCauseListDeleted},
		{"template that does not render", context.Background(), &domain.TemplateRenderError{Message: "bad"}, domain.NotSentCauseBuildError},
		{"database away", context.Background(), &emailReadError{errors.New("away")}, ""},
		{"no time left", expired, errors.New("anything"), ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := buildFailure(tt.ctx, tt.err)
			assert.ErrorIs(t, got, tt.err)
			assert.Equal(t, tt.err.Error(), got.Error())
			var final *domain.SendBuildError
			if assert.Equal(t, tt.cause != "", errors.As(got, &final)) && tt.cause != "" {
				assert.Equal(t, tt.cause, final.Cause)
			}
		})
	}
}

func TestSecondListOfTheSameTemplateGetsItsOwnLink(t *testing.T) {
	links := map[string]bool{}
	for _, id := range []string{"news", "offers"} {
		f := newSendingBuilderFixture(t, domain.TemplateCategoryOptIn)
		f.lists.EXPECT().GetListByID(gomock.Any(), "ws", id).Return(&domain.List{ID: id, Name: id}, nil)
		request := f.request(domain.SendSourceDoubleOptin, "tx")
		request.Inputs.Envelope.ListID = id
		built, err := f.Build(context.Background(), request)
		require.NoError(t, err)
		encoded, err := json.Marshal(built.MessageData.Data["confirm_subscription_url"])
		require.NoError(t, err)
		links[string(encoded)] = true
	}
	assert.Len(t, links, 2)
}
