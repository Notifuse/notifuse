package service

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	"github.com/Notifuse/notifuse/internal/service/sending"
	"github.com/Notifuse/notifuse/pkg/crypto"
	"github.com/Notifuse/notifuse/pkg/logger"
	"github.com/Notifuse/notifuse/pkg/notifuse_mjml"
	"github.com/Notifuse/notifuse/pkg/trackingtoken"
)

// The files of testdata/email_references are complete emails: what each kind of send gives the
// provider and stores. They are compared byte for byte, once the values that change at every
// run are replaced by what they stand for. Rewrite them only for a wanted change of the emails.
var updateEmailReferences = flag.Bool("update-email-references", false, "rewrite testdata/email_references")

const (
	referenceSecret    = "reference-workspace-secret-key-000"
	referenceContactID = "00000000-0000-4000-8000-0000000000cc"
)

var (
	referenceTokenPattern    = regexp.MustCompile(`/(r|t|v)/([A-Za-z0-9_-]{20,})`)
	referenceIdentifyPattern = regexp.MustCompile(`nf_id=([A-Za-z0-9%_-]+)`)
)

// readableReference replaces every token by what it carries, after checking its signature, and
// the message ID by a fixed word.
func readableReference(t *testing.T, text, messageID string) string {
	t.Helper()
	key := domain.TrackingSigningKey(referenceSecret)
	identify := func(s string) string {
		return referenceIdentifyPattern.ReplaceAllStringFunc(s, func(m string) string {
			raw, err := url.QueryUnescape(strings.TrimPrefix(m, "nf_id="))
			require.NoError(t, err)
			body, err := crypto.DecryptFromHexString(raw, referenceSecret)
			require.NoError(t, err)
			var claims map[string]any
			require.NoError(t, json.Unmarshal([]byte(body), &claims))
			for name, value := range claims {
				if _, isNumber := value.(float64); isNumber && value.(float64) > 1e9 {
					claims[name] = "DATE"
				}
			}
			readable, err := json.Marshal(claims)
			require.NoError(t, err)
			return "nf_id={" + string(readable) + "}"
		})
	}
	text = referenceTokenPattern.ReplaceAllStringFunc(text, func(m string) string {
		purpose := trackingtoken.Purpose(m[1:2])
		token, err := trackingtoken.Parse(m[3:], purpose)
		require.NoError(t, err)
		require.True(t, token.Verify(key, purpose), "the token is not signed by the workspace")
		require.Equal(t, messageID, token.MessageID)
		return fmt.Sprintf("/%s/{workspace=%s url=%s host=%s}", purpose, token.WorkspaceID, identify(token.URL), token.Host)
	})
	return strings.ReplaceAll(identify(text), messageID, "MESSAGE")
}

func compareEmailReference(t *testing.T, name, messageID string, sent any) {
	t.Helper()
	require.NotEmpty(t, messageID)
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	require.NoError(t, enc.Encode(sent))
	got := readableReference(t, buf.String(), messageID)

	path := filepath.Join("testdata", "email_references", name+".json")
	if *updateEmailReferences {
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(got), 0o644))
		return
	}
	want, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, string(want), got)
}

// providerReference is what the provider receives, without the settings of the account.
type providerReference struct {
	IntegrationID, FromAddress, FromName, To, Subject, HTML, Text string
	Options                                                       domain.EmailOptions
	ListUnsubscribeURL                                            string
	DKIMDomain                                                    string
	History                                                       map[string]any
}

type referenceEmailService struct {
	*EmailService
	requests []domain.SendEmailProviderRequest
	// history is filled by the test, with what a build returns.
	history []*domain.MessageHistory
}

func newReferenceEmailService(t *testing.T, ctrl *gomock.Controller, workspace *domain.Workspace, template *domain.Template) *referenceEmailService {
	t.Helper()
	log := logger.NewLoggerWithLevel("disabled")
	workspaces := mocks.NewMockWorkspaceRepository(ctrl)
	workspaces.EXPECT().GetByID(gomock.Any(), workspace.ID).Return(workspace, nil).AnyTimes()
	templates := mocks.NewMockTemplateRepository(ctrl)
	templates.EXPECT().GetTemplateByID(gomock.Any(), workspace.ID, template.ID, int64(0)).Return(template, nil).AnyTimes()
	smtp := mocks.NewMockEmailProviderService(ctrl)
	companies := mocks.NewMockTemplateCompanyReader(ctrl)
	companies.EXPECT().GetTemplateCompanies(gomock.Any(), workspace.ID, []string{referenceContactID}).
		Return(map[string][]domain.TemplateCompany{referenceContactID: {{ID: "co1", Name: "Acme"}}}, nil).AnyTimes()

	s := &referenceEmailService{EmailService: &EmailService{
		logger:          log,
		secretKey:       dkimServiceSecret,
		workspaceRepo:   workspaces,
		templateService: NewTemplateService(templates, workspaces, mocks.NewMockAuthService(ctrl), log, "https://api.example.com", nil),
		apiEndpoint:     "https://api.example.com",
		smtpService:     smtp,
		companyReader:   companies,
	}}
	workspace.Settings.DKIMKeys = []domain.DKIMKey{publishedKey(t, "acme.io")}
	s.SetDKIMKeyStore(NewDKIMKeyStore(&fakeDKIMRepo{keys: workspace.Settings.DKIMKeys}, dkimServiceSecret))
	smtp.EXPECT().SendEmail(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, r domain.SendEmailProviderRequest) error {
		s.requests = append(s.requests, r)
		return nil
	}).AnyTimes()
	return s
}

func (s *referenceEmailService) compare(t *testing.T, name string) {
	t.Helper()
	require.Len(t, s.requests, 1)
	require.Len(t, s.history, 1)
	r, h := s.requests[0], s.history[0]
	require.Equal(t, r.MessageID, h.ID)

	encoded, err := json.Marshal(h)
	require.NoError(t, err)
	var stored map[string]any
	require.NoError(t, json.Unmarshal(encoded, &stored))
	for _, column := range []string{"sent_at", "created_at", "updated_at"} {
		require.NotEmpty(t, stored[column])
		stored[column] = "DATE"
	}
	dkimDomain := ""
	if r.DKIM != nil {
		dkimDomain = r.DKIM.Domain
	}
	compareEmailReference(t, name, r.MessageID, providerReference{
		IntegrationID: r.IntegrationID, FromAddress: r.FromAddress, FromName: r.FromName, To: r.To, Subject: r.Subject,
		HTML: r.Content, Text: r.TextContent, Options: r.EmailOptions, ListUnsubscribeURL: r.EmailOptions.ListUnsubscribeURL,
		DKIMDomain: dkimDomain, History: stored,
	})
}

func referenceWorkspace() *domain.Workspace {
	return &domain.Workspace{
		ID: "ws", Name: "Reference",
		Settings: domain.WorkspaceSettings{
			SecretKey: referenceSecret, WebsiteURL: "https://shop.example.com", DefaultLanguage: "en",
			EmailTrackingEnabled: true, EmailTracking: domain.DefaultEmailTrackingSettings(),
			MarketingEmailProviderID: "mkt", TransactionalEmailProviderID: "tx",
			WebAnalytics: &domain.WebAnalyticsSettings{Enabled: true, IdentifyFromEmailLinks: true, AllowedDomains: []string{"shop.example.com"}},
		},
		Integrations: domain.Integrations{referenceIntegration("mkt", "News"), referenceIntegration("tx", "Service")},
	}
}

func referenceIntegration(id, name string) domain.Integration {
	return domain.Integration{ID: id, Name: name, Type: domain.IntegrationTypeEmail, EmailProvider: domain.EmailProvider{
		Kind: domain.EmailProviderKindSMTP, RateLimitPerMinute: 60, SMTP: &domain.SMTPSettings{Host: "smtp.example.com", Port: 587},
		Senders: []domain.EmailSender{
			{ID: "main", Email: "hello@acme.io", Name: name, IsDefault: true},
			{ID: "billing", Email: "billing@other.io", Name: name + " billing"},
		},
	}}
}

func referenceContact() *domain.Contact {
	return &domain.Contact{ID: referenceContactID, Email: "ada@example.com", FirstName: &domain.NullableString{String: "Ada"}}
}

const referenceBody = `Hello {{ contact.first_name }} from {{ contact.company.name }}, order {{ order.id }}{{ trigger_event.name }}. ` +
	`<a href="https://shop.example.com/orders?id={{ order.id }}">Order</a> <a href="https://elsewhere.example.org/">Elsewhere</a> ` +
	`<a href="{{ unsubscribe_url }}">Unsubscribe</a> <a href="{{ confirm_subscription_url }}">Confirm</a> ` +
	`<a href="{{ notification_center_url }}">Preferences</a> <a href="{{ view_in_browser_url }}">Browser</a> {{ list.name }}`

func referenceEmail(subject string) *domain.EmailTemplate {
	return &domain.EmailTemplate{
		Subject: subject, SenderID: "main", ReplyTo: "support@acme.io",
		SubjectPreview:   strPtr("Preview for {{ contact.first_name }}"),
		VisualEditorTree: createValidMJMLTree(createTestTextBlock("txt1", referenceBody)),
	}
}

func referenceTemplate(category domain.TemplateCategory) *domain.Template {
	french := referenceEmail("Commande {{ order.id }} pour {{ contact.first_name }}")
	french.Text = strPtr("Bonjour {{ contact.first_name }}, commande {{ order.id }}")
	return &domain.Template{
		ID: "tpl", Name: "Reference", Version: 7, Channel: "email", Category: string(category),
		Email:        referenceEmail("Order {{ order.id }} for {{ contact.first_name }}"),
		Translations: map[string]domain.TemplateTranslation{"fr": {Email: french}},
	}
}

// The email is asked for through the API service, checked and stored by the engine, then built again
// from what was stored: what the recipient gets is that second build.
func TestTransactionalEmailMatchesItsReference(t *testing.T) {
	denied := &domain.NullableString{String: domain.TrackingConsentDenied}
	for name, edit := range map[string]func(f *notificationFixture, p *domain.TransactionalNotificationSendParams){
		"transactional_tracked": func(*notificationFixture, *domain.TransactionalNotificationSendParams) {},
		"transactional_translated_with_custom_text": func(f *notificationFixture, _ *domain.TransactionalNotificationSendParams) {
			f.contact.Language = &domain.NullableString{String: "fr"}
		},
		"transactional_tracking_disabled": func(f *notificationFixture, _ *domain.TransactionalNotificationSendParams) {
			f.notification.TrackingSettings.TrackingMode = notifuse_mjml.TrackingModeDisabled
		},
		"transactional_utm_only": func(f *notificationFixture, _ *domain.TransactionalNotificationSendParams) {
			f.notification.TrackingSettings.TrackingMode = notifuse_mjml.TrackingModeNoTracking
		},
		"transactional_consent_denied": func(f *notificationFixture, _ *domain.TransactionalNotificationSendParams) {
			f.contact.TrackingOpensConsent, f.contact.TrackingClicksConsent = denied, denied
		},
		"transactional_with_copies": func(_ *notificationFixture, p *domain.TransactionalNotificationSendParams) {
			p.EmailOptions.CC, p.EmailOptions.BCC = []string{"cc@example.com"}, []string{"bcc@example.com"}
		},
		"transactional_with_overrides": func(_ *notificationFixture, p *domain.TransactionalNotificationSendParams) {
			p.ExternalID = strPtr("order-42")
			p.Metadata = domain.MapOfAny{"origin": "shop"}
			p.EmailOptions = domain.EmailOptions{
				FromName: strPtr("Acme orders"), Subject: strPtr("Changed {{ order.id }}"), SubjectPreview: strPtr("Changed preview"),
				ReplyTo: "orders@acme.io", SenderID: "billing",
				Attachments: []domain.Attachment{{Filename: "a.txt", Content: "aGVsbG8=", ContentType: "text/plain"}},
			}
		},
		"transactional_custom_endpoint": func(f *notificationFixture, _ *domain.TransactionalNotificationSendParams) {
			f.workspace.Settings.CustomEndpointURL = strPtr("https://links.acme.io")
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newNotificationFixture(t)
			f.notification.TrackingSettings = notifuse_mjml.TrackingSettings{UTMSource: "shop", UTMMedium: "email", UTMCampaign: "orders"}
			params := domain.TransactionalNotificationSendParams{
				ID: "order", Contact: &domain.Contact{Email: f.contact.Email}, Data: domain.MapOfAny{"order": map[string]any{"id": 42}},
			}
			edit(f, &params)

			id, err := f.service.SendNotification(context.Background(), "ws", params)
			require.NoError(t, err)
			require.Len(t, f.taken, 1)
			assert.Equal(t, id, f.build.MessageID)
			f.send(t, f.build, domain.MessageHistory{TransactionalNotificationID: strPtr("order"), ExternalID: f.taken[0].ExternalID})
			// The engine keeps the sender it chose, for a provider that takes over. No provider reads it.
			require.Len(t, f.email.requests, 1)
			options := &f.email.requests[0].EmailOptions
			if params.EmailOptions.SenderID == "" {
				assert.Equal(t, "main", options.SenderID)
				options.SenderID = ""
			}
			f.email.compare(t, name)
		})
	}
}

// The reference comes from the previous engine, which used the marketing integration.
func TestDoubleOptInEmailToAContactWhoRefusedClicksMatchesItsReference(t *testing.T) {
	f := newSendingBuilderFixture(t, domain.TemplateCategoryOptIn)
	f.contact.TrackingClicksConsent = &domain.NullableString{String: domain.TrackingConsentDenied}
	f.lists.EXPECT().GetListByID(gomock.Any(), "ws", "news").Return(&domain.List{ID: "news", Name: "News list"}, nil)
	request := f.request(domain.SendSourceDoubleOptin, "mkt")
	request.Inputs.Envelope.ListID = "news"
	f.send(t, request, domain.MessageHistory{})
	f.email.compare(t, "double_optin_clicks_denied")
}

// The files come from the previous engine: the emails of an automation did not change with the new one.
//
// Requirements: SEND-033.
func TestAutomationEmailMatchesItsReference(t *testing.T) {
	cases := []struct {
		name     string
		category domain.TemplateCategory
		edit     func(f *sendingBuilderFixture, request *sending.BuildRequest)
	}{
		{"automation_marketing_with_list", domain.TemplateCategoryMarketing, func(*sendingBuilderFixture, *sending.BuildRequest) {}},
		{"automation_without_list", domain.TemplateCategoryMarketing, func(_ *sendingBuilderFixture, request *sending.BuildRequest) {
			request.Inputs.Envelope.ListID = ""
		}},
		{"automation_transactional_template", domain.TemplateCategoryTransactional, func(f *sendingBuilderFixture, request *sending.BuildRequest) {
			request.IntegrationID, request.Provider = "tx", &f.workspace.GetIntegrationByID("tx").EmailProvider
		}},
		{"automation_translated_exit_on_reply", domain.TemplateCategoryMarketing, func(f *sendingBuilderFixture, _ *sending.BuildRequest) {
			f.contact.Language = &domain.NullableString{String: "fr"}
		}},
		{"automation_consent_denied", domain.TemplateCategoryMarketing, func(f *sendingBuilderFixture, _ *sending.BuildRequest) {
			f.contact.TrackingOpensConsent = &domain.NullableString{String: domain.TrackingConsentDenied}
			f.contact.TrackingClicksConsent = &domain.NullableString{String: domain.TrackingConsentDenied}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newSendingBuilderFixture(t, tc.category)
			f.templates.EXPECT().GetTemplateByID(gomock.Any(), "ws", "tpl", int64(0)).Return(f.template, nil)
			f.lists.EXPECT().GetListByID(gomock.Any(), "ws", "news").Return(&domain.List{ID: "news", Name: "News list"}, nil).AnyTimes()
			request := f.request(domain.SendSourceAutomation, "mkt")
			request.Inputs.Envelope.ListID, request.Inputs.Envelope.SourceID, request.Inputs.Envelope.AutomationName = "news", "auto", "Welcome"
			request.Inputs.Data = domain.MapOfAny{"trigger_event": map[string]interface{}{"name": "purchase"}}
			tc.edit(f, &request)
			built, err := f.Build(context.Background(), request)
			require.NoError(t, err)

			stored, err := os.ReadFile(filepath.Join("testdata", "email_references", tc.name+".json"))
			require.NoError(t, err)
			var want struct {
				Entry struct {
					ContactEmail string `json:"contact_email"`
					Payload      struct {
						FromAddress     string              `json:"from_address"`
						FromName        string              `json:"from_name"`
						Subject         string              `json:"subject"`
						HTML            string              `json:"html_content"`
						Text            string              `json:"text_content"`
						Options         domain.EmailOptions `json:"email_options"`
						Data            domain.MapOfAny     `json:"template_data"`
						TemplateVersion int64               `json:"template_version"`
						Language        string              `json:"rendered_language"`
						OpensTracked    bool                `json:"opens_tracked"`
						ClicksTracked   bool                `json:"clicks_tracked"`
					} `json:"payload"`
				} `json:"entry"`
			}
			// The readable form of an identity token holds JSON of its own, written after the encoding of the file.
			stored = regexp.MustCompile(`nf_id=\{\{[^}]*\}\}`).ReplaceAllFunc(stored, func(token []byte) []byte {
				return bytes.ReplaceAll(token, []byte(`"`), []byte(`\"`))
			})
			require.NoError(t, json.Unmarshal(stored, &want))
			readable := func(text string) string { return readableReference(t, text, builderMessageID) }
			email, sent := want.Entry.Payload, built.Request
			assert.Equal(t, email.HTML, readable(sent.Content))
			assert.Equal(t, email.Text, readable(sent.TextContent))
			assert.Equal(t, []string{email.FromAddress, email.FromName, email.Subject, want.Entry.ContactEmail, email.Options.ReplyTo},
				[]string{sent.FromAddress, sent.FromName, sent.Subject, sent.To, sent.EmailOptions.ReplyTo})
			assert.Equal(t, []any{email.TemplateVersion, email.Language, email.OpensTracked, email.ClicksTracked},
				[]any{built.TemplateVersion, built.MessageData.Metadata[domain.MessageMetadataRenderedLanguage], *built.OpensTracked, *built.ClicksTracked})
			assert.Equal(t, email.Options.ListUnsubscribeURL, readable(sent.EmailOptions.ListUnsubscribeURL))
			encoded, err := json.Marshal(built.MessageData.Data)
			require.NoError(t, err)
			data, err := json.Marshal(email.Data)
			require.NoError(t, err)
			assert.JSONEq(t, string(data), readable(string(encoded)))
		})
	}
}
