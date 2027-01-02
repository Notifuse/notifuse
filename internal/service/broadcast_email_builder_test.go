package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service/broadcast"
	broadcastmocks "github.com/Notifuse/notifuse/internal/service/broadcast/mocks"
	"github.com/Notifuse/notifuse/internal/service/sending"
	"github.com/Notifuse/notifuse/pkg/notifuse_mjml"
)

func referenceBroadcast() *domain.Broadcast {
	return &domain.Broadcast{
		ID: "campaign", WorkspaceID: "ws", Name: "The letter", Status: domain.BroadcastStatusSending,
		Audience: domain.AudienceSettings{List: "news"}, Commercial: true,
		UTMParameters: &domain.UTMParameters{Source: "news", Medium: "email", Campaign: "january", Term: "reader"},
		TestSettings:  domain.BroadcastTestSettings{Variations: []domain.BroadcastVariation{{VariationName: "A", TemplateID: "tpl", SenderID: "billing"}}},
		DataFeed:      &domain.DataFeedSettings{GlobalFeedData: domain.MapOfAny{"offer": "ten percent"}},
	}
}

func (f *sendingBuilderFixture) broadcastRequest(integrationID string) sending.BuildRequest {
	request := f.request(domain.SendSourceBroadcast, integrationID)
	request.Inputs = nil
	request.Broadcast = &sending.BroadcastEmail{BroadcastID: "campaign", ListID: "news", Commercial: true, Variation: 1}
	return request
}

// expectContent answers the reads of the content of a broadcast, as many times as they are made.
func (f *sendingBuilderFixture) expectContent(sent *domain.Broadcast) {
	f.broadcasts.EXPECT().GetBroadcast(gomock.Any(), "ws", "campaign").Return(sent, nil).AnyTimes()
	f.templates.EXPECT().GetTemplateByID(gomock.Any(), "ws", "tpl", gomock.Any()).Return(f.template, nil).AnyTimes()
	f.lists.EXPECT().GetListByID(gomock.Any(), "ws", "news").Return(&domain.List{ID: "news", Name: "News"}, nil).AnyTimes()
}

// broadcastReference is an email of a broadcast.
type broadcastReference struct {
	FromAddress, FromName, To, Subject, HTML, Text, ReplyTo, ListUnsubscribeURL, TemplateID string
	TemplateVersion                                                                         int64
	Language                                                                                any
	OpensTracked, ClicksTracked                                                             bool
	Data                                                                                    any
}

// The files come from the previous engine: the emails of a broadcast did not change with the new one.
//
// Requirements: SEND-033.
func TestEngineBuildsTheBroadcastEmailsOfThePreviousOne(t *testing.T) {
	feed := &domain.RecipientFeedSettings{Enabled: true, URL: "https://feed.example.com"}
	for name, edit := range map[string]func(*sendingBuilderFixture, *domain.Broadcast){
		"tracked": func(*sendingBuilderFixture, *domain.Broadcast) {},
		"translated with a custom text": func(f *sendingBuilderFixture, _ *domain.Broadcast) {
			f.contact.Language = &domain.NullableString{String: "fr"}
		},
		"no tracking": func(_ *sendingBuilderFixture, sent *domain.Broadcast) {
			sent.TrackingMode = domain.BroadcastTrackingModeNoTracking
		},
		"tracking refused": func(f *sendingBuilderFixture, _ *domain.Broadcast) {
			f.contact.TrackingOpensConsent = &domain.NullableString{String: domain.TrackingConsentDenied}
			f.contact.TrackingClicksConsent = &domain.NullableString{String: domain.TrackingConsentDenied}
		},
		"no UTM parameters": func(_ *sendingBuilderFixture, sent *domain.Broadcast) { sent.UTMParameters = nil },
		"UTM content":       func(_ *sendingBuilderFixture, sent *domain.Broadcast) { sent.UTMParameters.Content = "header" },
		"sender of the template": func(_ *sendingBuilderFixture, sent *domain.Broadcast) {
			sent.TestSettings.Variations[0].SenderID = ""
		},
		"custom endpoint": func(f *sendingBuilderFixture, _ *domain.Broadcast) {
			f.workspace.Settings.CustomEndpointURL = strPtr("https://links.acme.io/")
		},
		"recipient feed": func(f *sendingBuilderFixture, sent *domain.Broadcast) {
			sent.DataFeed.RecipientFeed = feed
			answer := map[string]interface{}{"points": 12}
			f.feeds.EXPECT().FetchRecipientOnce(gomock.Any(), feed, gomock.Any(), sending.RecipientFeedTimeout).Return(answer, nil)
		},
		"unsubscribed kept": func(_ *sendingBuilderFixture, sent *domain.Broadcast) { sent.Commercial = false },
	} {
		t.Run(name, func(t *testing.T) {
			f := newSendingBuilderFixture(t, domain.TemplateCategoryMarketing)
			sent := referenceBroadcast()
			edit(f, sent)
			f.expectContent(sent)
			request := f.broadcastRequest("mkt")
			request.Broadcast.Commercial = sent.Commercial
			built, err := f.Build(context.Background(), request)
			require.NoError(t, err)
			assert.Equal(t, sent.Commercial, built.Request.EmailOptions.ListUnsubscribeURL != "")
			compareEmailReference(t, "broadcast_"+strings.ReplaceAll(name, " ", "_"), request.MessageID, broadcastReference{
				FromAddress: built.Request.FromAddress, FromName: built.Request.FromName, To: built.Request.To, Subject: built.Request.Subject,
				HTML: built.Request.Content, Text: built.Request.TextContent, ReplyTo: built.Request.EmailOptions.ReplyTo,
				ListUnsubscribeURL: built.Request.EmailOptions.ListUnsubscribeURL, TemplateID: built.TemplateID, TemplateVersion: built.TemplateVersion,
				Language: built.MessageData.Metadata[domain.MessageMetadataRenderedLanguage], OpensTracked: *built.OpensTracked, ClicksTracked: *built.ClicksTracked,
				Data: built.MessageData.Data,
			})
		})
	}
}

// Requirements: SEND-176.
func TestBroadcastEmailThatCannotBeBuiltSaysWhy(t *testing.T) {
	deleted := time.Now()
	feed := &domain.RecipientFeedSettings{Enabled: true, URL: "https://feed.example.com"}
	away := errors.New("database away")
	for name, tt := range map[string]struct {
		edit func(*sendingBuilderFixture, *domain.Broadcast)
		// pause and final are what the broadcast is paused for, and what this email alone fails for.
		pause domain.BroadcastPauseCause
		final domain.NotSentCause
	}{
		"feed": {edit: func(f *sendingBuilderFixture, sent *domain.Broadcast) {
			sent.DataFeed.RecipientFeed = feed
			f.feeds.EXPECT().FetchRecipientOnce(gomock.Any(), feed, gomock.Any(), gomock.Any()).Return(nil, errors.New("status 500"))
		}, pause: domain.BroadcastPauseCauseDataFeedError},
		"sender of the variation gone": {edit: func(_ *sendingBuilderFixture, sent *domain.Broadcast) {
			sent.TestSettings.Variations[0].SenderID = "gone"
		}, pause: domain.BroadcastPauseCauseSenderRemoved},
		"sender of the template gone": {edit: func(f *sendingBuilderFixture, sent *domain.Broadcast) {
			sent.TestSettings.Variations[0].SenderID, f.template.Email.SenderID = "", "gone"
		}, pause: domain.BroadcastPauseCauseSenderRemoved},
		"no version of the template": {edit: func(f *sendingBuilderFixture, _ *domain.Broadcast) { f.versions = []int64{0} }, pause: domain.BroadcastPauseCauseTemplateDeleted},
		"template deleted":           {edit: func(f *sendingBuilderFixture, _ *domain.Broadcast) { f.template.DeletedAt = &deleted }, pause: domain.BroadcastPauseCauseTemplateDeleted},
		"template missing": {edit: func(f *sendingBuilderFixture, _ *domain.Broadcast) {
			f.templates.EXPECT().GetTemplateByID(gomock.Any(), "ws", "tpl", gomock.Any()).Return(nil, &domain.ErrTemplateNotFound{Message: "gone"})
		}, pause: domain.BroadcastPauseCauseTemplateDeleted},
		"template unreadable": {edit: func(f *sendingBuilderFixture, _ *domain.Broadcast) {
			f.templates.EXPECT().GetTemplateByID(gomock.Any(), "ws", "tpl", gomock.Any()).Return(nil, away)
		}},
		"broadcast unreadable": {edit: func(f *sendingBuilderFixture, _ *domain.Broadcast) {
			f.broadcasts.EXPECT().GetBroadcast(gomock.Any(), "ws", "campaign").Return(nil, away)
		}},
		"Liquid": {edit: func(f *sendingBuilderFixture, _ *domain.Broadcast) { f.template.Email.Subject = "{% if %}" }, final: domain.NotSentCauseBuildError},
		"no such variation": {edit: func(_ *sendingBuilderFixture, sent *domain.Broadcast) {
			sent.TestSettings.Variations = nil
		}, final: domain.NotSentCauseBuildError},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSendingBuilderFixture(t, domain.TemplateCategoryMarketing)
			sent := referenceBroadcast()
			tt.edit(f, sent)
			f.expectContent(sent)
			_, err := f.Build(context.Background(), f.broadcastRequest("mkt"))
			require.Error(t, err)
			var pause *domain.ErrBroadcastCannotBuild
			var final *domain.SendBuildError
			assert.Equal(t, tt.pause != "", errors.As(err, &pause), err)
			assert.Equal(t, tt.final != "", errors.As(err, &final), err)
			if pause != nil {
				assert.Equal(t, tt.pause, pause.Cause)
			}
			if final != nil {
				assert.Equal(t, tt.final, final.Cause)
			}
		})
	}
}

func treeWithPreview(t *testing.T) notifuse_mjml.EmailBlock {
	t.Helper()
	tree, err := notifuse_mjml.UnmarshalEmailBlock([]byte(`{"id": "root", "type": "mjml", "children": [
		{"id": "head", "type": "mj-head", "children": [{"id": "preview", "type": "mj-preview", "content": "Old preview"}]},
		{"id": "body", "type": "mj-body", "children": [{"id": "section", "type": "mj-section", "children": [{"id": "column", "type": "mj-column", "children": [
			{"id": "text", "type": "mj-text", "content": "<p>Hello</p>"}]}]}]}]}`))
	require.NoError(t, err)
	return tree
}

// The emails of a broadcast are rendered at once from the same content, which none of them changes.
func TestEmailsRenderedAtOnceShareTheirTemplate(t *testing.T) {
	for _, language := range []string{"", "fr"} {
		t.Run("language "+language, func(t *testing.T) {
			f := newSendingBuilderFixture(t, domain.TemplateCategoryMarketing)
			f.contact.Language = &domain.NullableString{String: language, IsNull: language == ""}
			preview := "For {{ contact.first_name }}"
			withPreview := func(email *domain.EmailTemplate) {
				email.VisualEditorTree, email.SubjectPreview = treeWithPreview(t), &preview
			}
			withPreview(f.template.Email)
			for _, translation := range f.template.Translations {
				withPreview(translation.Email)
			}
			before, err := json.Marshal(f.template)
			require.NoError(t, err)
			f.expectContent(referenceBroadcast())

			request := f.broadcastRequest("mkt")
			first, err := f.Build(context.Background(), request)
			require.NoError(t, err)
			require.Contains(t, first.Request.Content, "For "+f.contact.FirstName.String)
			var renders sync.WaitGroup
			for range 8 {
				renders.Add(1)
				go func() {
					defer renders.Done()
					for range 5 {
						built, err := f.Build(context.Background(), request)
						if assert.NoError(t, err) {
							assert.Contains(t, built.Request.Content, "For "+f.contact.FirstName.String)
						}
					}
				}()
			}
			renders.Wait()
			after, err := json.Marshal(f.template)
			require.NoError(t, err)
			assert.JSONEq(t, string(before), string(after))
		})
	}
}

// Requirements: SEND-176.
func TestFeedOfAStoppedServerDoesNotPauseTheBroadcast(t *testing.T) {
	f := newSendingBuilderFixture(t, domain.TemplateCategoryMarketing)
	sent := referenceBroadcast()
	sent.DataFeed.RecipientFeed = &domain.RecipientFeedSettings{Enabled: true, URL: "https://feed.example.com"}
	f.expectContent(sent)
	ctx, stop := context.WithCancel(context.Background())
	f.feeds.EXPECT().FetchRecipientOnce(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).DoAndReturn(
		func(context.Context, *domain.RecipientFeedSettings, *domain.RecipientFeedRequestPayload, time.Duration) (map[string]interface{}, error) {
			stop()
			return nil, context.Canceled
		})
	_, err := f.Build(ctx, f.broadcastRequest("mkt"))
	require.ErrorIs(t, err, context.Canceled)
	var pause *domain.ErrBroadcastCannotBuild
	assert.False(t, errors.As(err, &pause))
}

func TestSenderOfAFallbackIsFoundByItsAddress(t *testing.T) {
	f := newSendingBuilderFixture(t, domain.TemplateCategoryMarketing)
	f.expectContent(referenceBroadcast())
	fallback := referenceIntegration("fallback", "Fallback")
	fallback.EmailProvider.Senders = []domain.EmailSender{
		{ID: "billing", Email: "someone@else.io", Name: "Same ID", IsDefault: true}, {ID: "f2", Email: "Billing@Other.io", Name: "Fallback billing"},
	}
	f.workspace.Integrations = append(f.workspace.Integrations, fallback)
	request := f.broadcastRequest("fallback")
	request.SenderByAddress = true
	built, err := f.Build(context.Background(), request)
	require.NoError(t, err)
	assert.Equal(t, "f2", built.SenderID)
	assert.Equal(t, "Billing@Other.io", built.Request.FromAddress)

	request.Provider.Senders = request.Provider.Senders[:1]
	_, err = f.Build(context.Background(), request)
	var pause *domain.ErrBroadcastCannotBuild
	require.ErrorAs(t, err, &pause)
	assert.Equal(t, domain.BroadcastPauseCauseSenderRemoved, pause.Cause)
}

func TestContentOfABroadcastIsReadOnceBetweenTwoResumes(t *testing.T) {
	f := newSendingBuilderFixture(t, domain.TemplateCategoryMarketing)
	f.versions = []int64{3}
	reads := 0
	f.broadcasts.EXPECT().GetBroadcast(gomock.Any(), "ws", "campaign").DoAndReturn(func(context.Context, string, string) (*domain.Broadcast, error) {
		reads++
		return referenceBroadcast(), nil
	}).AnyTimes()
	f.templates.EXPECT().GetTemplateByID(gomock.Any(), "ws", "tpl", int64(3)).Return(f.template, nil).AnyTimes()
	list := f.lists.EXPECT().GetListByID(gomock.Any(), "ws", "news").Return(nil, &domain.ErrListNotFound{Message: "gone"}).Times(2)
	f.lists.EXPECT().GetListByID(gomock.Any(), "ws", "news").Return(&domain.List{ID: "news", Name: "News"}, nil).AnyTimes().After(list)

	build := func(resumeSeq int) {
		t.Helper()
		request := f.broadcastRequest("mkt")
		request.Broadcast.ResumeSeq = resumeSeq
		_, err := f.Build(context.Background(), request)
		require.NoError(t, err)
	}
	build(0)
	build(0)
	assert.Equal(t, 2, reads, "what is missing is looked for again")
	build(0)
	build(0)
	assert.Equal(t, 3, reads, "then it is kept")
	build(1)
	assert.Equal(t, 4, reads, "a resume reads it again at once")
	f.SendingEmailBuilder.broadcasts.ttl = 0
	build(2)
	build(2)
	assert.Equal(t, 6, reads, "it is not kept forever")
	assert.Len(t, f.SendingEmailBuilder.broadcasts.contents, 3)
	f.SendingEmailBuilder.broadcasts.ttl = time.Minute
	build(3)
	assert.Len(t, f.SendingEmailBuilder.broadcasts.contents, 3, "what expired goes when another content comes")
}

var _ broadcast.DataFeedFetcher = (*broadcastmocks.MockDataFeedFetcher)(nil)
