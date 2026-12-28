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
	"time"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	"github.com/Notifuse/notifuse/pkg/crypto"
	"github.com/Notifuse/notifuse/pkg/logger"
	pkgmocks "github.com/Notifuse/notifuse/pkg/mocks"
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
	history  []*domain.MessageHistory
}

func newReferenceEmailService(t *testing.T, ctrl *gomock.Controller, workspace *domain.Workspace, template *domain.Template) *referenceEmailService {
	t.Helper()
	log := logger.NewLoggerWithLevel("disabled")
	workspaces := mocks.NewMockWorkspaceRepository(ctrl)
	workspaces.EXPECT().GetByID(gomock.Any(), workspace.ID).Return(workspace, nil).AnyTimes()
	templates := mocks.NewMockTemplateRepository(ctrl)
	templates.EXPECT().GetTemplateByID(gomock.Any(), workspace.ID, template.ID, int64(0)).Return(template, nil).AnyTimes()
	history := mocks.NewMockMessageHistoryRepository(ctrl)
	smtp := mocks.NewMockEmailProviderService(ctrl)
	companies := mocks.NewMockTemplateCompanyReader(ctrl)
	companies.EXPECT().GetTemplateCompanies(gomock.Any(), workspace.ID, []string{referenceContactID}).
		Return(map[string][]domain.TemplateCompany{referenceContactID: {{ID: "co1", Name: "Acme"}}}, nil).AnyTimes()

	s := &referenceEmailService{EmailService: &EmailService{
		logger:          log,
		secretKey:       dkimServiceSecret,
		workspaceRepo:   workspaces,
		templateService: NewTemplateService(templates, workspaces, mocks.NewMockAuthService(ctrl), log, "https://api.example.com", nil),
		messageRepo:     history,
		apiEndpoint:     "https://api.example.com",
		smtpService:     smtp,
		companyReader:   companies,
	}}
	workspace.Settings.DKIMKeys = []domain.DKIMKey{publishedKey(t, "acme.io")}
	s.SetDKIMKeyStore(NewDKIMKeyStore(&fakeDKIMRepo{keys: workspace.Settings.DKIMKeys}, dkimServiceSecret))
	history.EXPECT().Create(gomock.Any(), workspace.ID, referenceSecret, gomock.Any()).DoAndReturn(func(_ context.Context, _, _ string, m *domain.MessageHistory) error {
		s.history = append(s.history, m)
		return nil
	}).AnyTimes()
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

func TestTransactionalEmailMatchesItsReference(t *testing.T) {
	cases := []struct {
		name string
		edit func(w *domain.Workspace, c *domain.Contact, n *domain.TransactionalNotification, p *domain.TransactionalNotificationSendParams)
	}{
		{"transactional_tracked", func(*domain.Workspace, *domain.Contact, *domain.TransactionalNotification, *domain.TransactionalNotificationSendParams) {
		}},
		{"transactional_translated_with_custom_text", func(_ *domain.Workspace, c *domain.Contact, _ *domain.TransactionalNotification, _ *domain.TransactionalNotificationSendParams) {
			c.Language = &domain.NullableString{String: "fr"}
		}},
		{"transactional_tracking_disabled", func(_ *domain.Workspace, _ *domain.Contact, n *domain.TransactionalNotification, _ *domain.TransactionalNotificationSendParams) {
			n.TrackingSettings.TrackingMode = notifuse_mjml.TrackingModeDisabled
		}},
		{"transactional_utm_only", func(_ *domain.Workspace, _ *domain.Contact, n *domain.TransactionalNotification, _ *domain.TransactionalNotificationSendParams) {
			n.TrackingSettings.TrackingMode = notifuse_mjml.TrackingModeNoTracking
		}},
		{"transactional_consent_denied", func(_ *domain.Workspace, c *domain.Contact, _ *domain.TransactionalNotification, _ *domain.TransactionalNotificationSendParams) {
			c.TrackingOpensConsent = &domain.NullableString{String: domain.TrackingConsentDenied}
			c.TrackingClicksConsent = &domain.NullableString{String: domain.TrackingConsentDenied}
		}},
		{"transactional_with_copies", func(_ *domain.Workspace, _ *domain.Contact, _ *domain.TransactionalNotification, p *domain.TransactionalNotificationSendParams) {
			p.EmailOptions.CC = []string{"cc@example.com"}
			p.EmailOptions.BCC = []string{"bcc@example.com"}
		}},
		{"transactional_with_overrides", func(_ *domain.Workspace, _ *domain.Contact, _ *domain.TransactionalNotification, p *domain.TransactionalNotificationSendParams) {
			p.ExternalID = strPtr("order-42")
			p.Metadata = domain.MapOfAny{"origin": "shop"}
			p.EmailOptions = domain.EmailOptions{
				FromName: strPtr("Acme orders"), Subject: strPtr("Changed {{ order.id }}"), SubjectPreview: strPtr("Changed preview"),
				ReplyTo: "orders@acme.io", SenderID: "billing",
				Attachments: []domain.Attachment{{Filename: "a.txt", Content: "aGVsbG8=", ContentType: "text/plain"}},
			}
		}},
		{"transactional_custom_endpoint", func(w *domain.Workspace, _ *domain.Contact, _ *domain.TransactionalNotification, _ *domain.TransactionalNotificationSendParams) {
			w.Settings.CustomEndpointURL = strPtr("https://links.acme.io")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			workspace, contact := referenceWorkspace(), referenceContact()
			notification := &domain.TransactionalNotification{
				ID: "order", Name: "Order",
				Channels:         domain.ChannelTemplates{domain.TransactionalChannelEmail: {TemplateID: "tpl"}},
				TrackingSettings: notifuse_mjml.TrackingSettings{UTMSource: "shop", UTMMedium: "email", UTMCampaign: "orders"},
			}
			params := domain.TransactionalNotificationSendParams{
				ID: "order", Contact: &domain.Contact{Email: contact.Email},
				Data: domain.MapOfAny{"order": map[string]any{"id": 42}},
			}
			tc.edit(workspace, contact, notification, &params)

			email := newReferenceEmailService(t, ctrl, workspace, referenceTemplate(domain.TemplateCategoryTransactional))
			notifications := mocks.NewMockTransactionalNotificationRepository(ctrl)
			notifications.EXPECT().Get(gomock.Any(), "ws", "order").Return(notification, nil)
			contacts := mocks.NewMockContactService(ctrl)
			contacts.EXPECT().UpsertContact(gomock.Any(), "ws", gomock.Any()).Return(domain.UpsertContactOperation{Action: domain.UpsertContactOperationUpdate, Contact: contact})
			email.messageRepo.(*mocks.MockMessageHistoryRepository).EXPECT().GetByExternalID(gomock.Any(), "ws", referenceSecret, gomock.Any()).
				Return(nil, domain.ErrMessageHistoryNotFound).AnyTimes()
			svc := NewTransactionalNotificationService(notifications, email.messageRepo, email.templateService, contacts, email,
				mocks.NewMockAuthService(ctrl), email.logger, email.workspaceRepo, mocks.NewMockListRepository(ctrl), "https://api.example.com")

			_, err := svc.SendNotification(context.WithValue(context.Background(), domain.SystemCallKey, true), "ws", params)
			require.NoError(t, err)
			email.compare(t, tc.name)
		})
	}
}

func TestDoubleOptInEmailMatchesItsReference(t *testing.T) {
	for name, consent := range map[string]*domain.NullableString{
		"double_optin_tracked":       nil,
		"double_optin_clicks_denied": {String: domain.TrackingConsentDenied},
	} {
		t.Run(name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			contact := referenceContact()
			contact.TrackingClicksConsent = consent
			email := newReferenceEmailService(t, ctrl, referenceWorkspace(), referenceTemplate(domain.TemplateCategoryOptIn))

			lists := mocks.NewMockListRepository(ctrl)
			lists.EXPECT().GetLists(gomock.Any(), "ws").Return([]*domain.List{{
				ID: "news", Name: "News list", IsPublic: true, IsDoubleOptin: true, DoubleOptInTemplate: &domain.TemplateReference{ID: "tpl", Version: 1},
			}}, nil)
			contacts := mocks.NewMockContactRepository(ctrl)
			gomock.InOrder(
				contacts.EXPECT().GetContactByEmail(gomock.Any(), "ws", contact.Email).Return(nil, nil),
				contacts.EXPECT().GetContactByEmail(gomock.Any(), "ws", contact.Email).Return(contact, nil),
			)
			contacts.EXPECT().UpsertContact(gomock.Any(), "ws", gomock.Any(), gomock.Any()).Return(true, nil)
			memberships := mocks.NewMockContactListRepository(ctrl)
			memberships.EXPECT().GetContactListIncludingRemoved(gomock.Any(), "ws", contact.Email, "news").Return(nil, &domain.ErrContactListNotFound{Message: "not found"}).Times(2)
			memberships.EXPECT().GetOptOutsRestoredOnInsert(gomock.Any(), "ws", contact.Email, []string{"news"}).Return(nil, nil)
			memberships.EXPECT().AddContactToList(gomock.Any(), "ws", gomock.Any()).Return(nil)

			svc := NewListService(lists, email.workspaceRepo, memberships, contacts, email.messageRepo, mocks.NewMockAuthService(ctrl), email, email.logger, "https://api.example.com", pkgmocks.NewMockCache(ctrl))
			require.NoError(t, svc.SubscribeToLists(context.Background(), &domain.SubscribeToListsRequest{
				WorkspaceID: "ws", Contact: domain.Contact{Email: contact.Email}, ListIDs: []string{"news"},
			}, false))
			email.compare(t, name)
		})
	}
}

func TestAutomationEmailMatchesItsReference(t *testing.T) {
	cases := []struct {
		name     string
		category domain.TemplateCategory
		edit     func(c *domain.Contact, p *NodeExecutionParams)
	}{
		{"automation_marketing_with_list", domain.TemplateCategoryMarketing, func(*domain.Contact, *NodeExecutionParams) {}},
		{"automation_without_list", domain.TemplateCategoryMarketing, func(_ *domain.Contact, p *NodeExecutionParams) { p.Automation.ListID = "" }},
		{"automation_transactional_template", domain.TemplateCategoryTransactional, func(_ *domain.Contact, p *NodeExecutionParams) {
			p.Node.Config["integration_id"] = "tx"
		}},
		{"automation_translated_exit_on_reply", domain.TemplateCategoryMarketing, func(c *domain.Contact, p *NodeExecutionParams) {
			c.Language = &domain.NullableString{String: "fr"}
			p.Automation.ExitOnReply = true
		}},
		{"automation_consent_denied", domain.TemplateCategoryMarketing, func(c *domain.Contact, _ *NodeExecutionParams) {
			c.TrackingOpensConsent = &domain.NullableString{String: domain.TrackingConsentDenied}
			c.TrackingClicksConsent = &domain.NullableString{String: domain.TrackingConsentDenied}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			template := referenceTemplate(tc.category)
			email := newReferenceEmailService(t, ctrl, referenceWorkspace(), template)
			templates := mocks.NewMockTemplateRepository(ctrl)
			templates.EXPECT().GetTemplateByID(gomock.Any(), "ws", "tpl", int64(0)).Return(template, nil)
			lists := mocks.NewMockListRepository(ctrl)
			lists.EXPECT().GetListByID(gomock.Any(), "ws", "news").Return(&domain.List{ID: "news", Name: "News list"}, nil).AnyTimes()
			memberships := mocks.NewMockContactListRepository(ctrl)
			memberships.EXPECT().GetContactListIncludingRemoved(gomock.Any(), "ws", gomock.Any(), "news").Return(&domain.ContactList{Status: domain.ContactListStatusActive}, nil).AnyTimes()
			queue := mocks.NewMockEmailQueueRepository(ctrl)
			var entry *domain.EmailQueueEntry
			queue.EXPECT().Enqueue(gomock.Any(), "ws", gomock.Any()).DoAndReturn(func(_ context.Context, _ string, entries []*domain.EmailQueueEntry) error {
				require.Len(t, entries, 1)
				entry = entries[0]
				return nil
			})
			executor := NewEmailNodeExecutor(queue, templates, email.workspaceRepo, lists, memberships, "https://api.example.com", email.logger, email.companyReader)

			contact := referenceContact()
			params := NodeExecutionParams{
				WorkspaceID: "ws",
				Node:        &domain.AutomationNode{ID: "n1", Type: domain.NodeTypeEmail, NextNodeID: strPtr("n2"), Config: map[string]any{"template_id": "tpl"}},
				Contact: &domain.ContactAutomation{ID: "journey", ContactID: referenceContactID, ContactEmail: contact.Email,
					Context: map[string]any{"trigger": map[string]any{"name": "purchase"}}},
				ContactData: contact,
				Automation:  &domain.Automation{ID: "auto", Name: "Welcome", ListID: "news"},
			}
			tc.edit(contact, &params)
			result, err := executor.Execute(context.Background(), params)
			require.NoError(t, err)

			require.NotEmpty(t, entry.ID)
			require.False(t, entry.CreatedAt.IsZero())
			encoded, err := json.Marshal(entry)
			require.NoError(t, err)
			var stored map[string]any
			require.NoError(t, json.Unmarshal(encoded, &stored))
			for _, column := range []string{"id", "created_at", "updated_at"} {
				require.Contains(t, stored, column)
				stored[column] = "GENERATED"
			}
			require.Nil(t, result.Email, "the email is queued, not left to the caller")
			compareEmailReference(t, tc.name, entry.MessageID, map[string]any{"entry": stored, "result": struct {
				NextNodeID      *string
				ScheduledAt     *time.Time
				Status          domain.ContactAutomationStatus
				ExitReason      *string
				Context, Output map[string]any
				Error           error
			}{result.NextNodeID, result.ScheduledAt, result.Status, result.ExitReason, result.Context, result.Output, result.Error}})
		})
	}
}
