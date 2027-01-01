package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	"github.com/Notifuse/notifuse/pkg/logger"
	"github.com/Notifuse/notifuse/pkg/notifuse_mjml"
)

func automationRenderer(companies domain.TemplateCompanyReader) *automationEmailBuilder {
	return &automationEmailBuilder{companyReader: companies, apiEndpoint: "https://api.example.com", logger: logger.NewLoggerWithLevel("disabled")}
}

// automationRenderInput is an email of an automation without a list.
func automationRenderInput() automationEmailInput {
	workspace := createTestWorkspaceWithEmailProvider()
	return automationEmailInput{
		Workspace: workspace, Provider: &workspace.Integrations[0].EmailProvider, Template: createTestTemplate(),
		Contact:      &domain.Contact{ID: testContactIDFor("recipient@example.com"), Email: "recipient@example.com"},
		AutomationID: "auto1", AutomationName: "Test Automation", MessageID: "msg1",
	}
}

// automationEmailWithLink returns the HTML of an email with one link. Click tracking is off: the address of
// the link stays readable.
func automationEmailWithLink(t *testing.T, webAnalytics *domain.WebAnalyticsSettings, contactEmail string, linkHref string) string {
	t.Helper()
	in := automationRenderInput()
	in.Workspace.Settings.WebAnalytics, in.Workspace.Settings.EmailTrackingEnabled = webAnalytics, false
	in.Contact, in.Template = &domain.Contact{Email: contactEmail}, createTestTemplateWithLink(linkHref)
	email, err := automationRenderer(nil).buildAutomationEmail(context.Background(), in)
	require.NoError(t, err)
	return email.HTML
}

// TestAutomationEmailLinksIdentifyTheContact covers the "identified with no code"
// path for automation sends: without a per-contact token on the tracked links,
// the recipient lands on the customer's site anonymously.
func TestAutomationEmailLinksIdentifyTheContact(t *testing.T) {
	const allowedLink = "https://shop.example.com/product"
	const secretKey = "test-secret-key-for-automation-1234" // as set by createTestWorkspaceWithEmailProvider

	t.Run("Writes the contact's token onto a link to a declared domain", func(t *testing.T) {
		html := automationEmailWithLink(t, &domain.WebAnalyticsSettings{
			Enabled:                true,
			IdentifyFromEmailLinks: true,
			AllowedDomains:         []string{"shop.example.com"},
		}, "recipient@example.com", allowedLink)

		match := automationIdentifyTokenPattern.FindStringSubmatch(html)
		require.NotNil(t, match, "the tracked link must carry an nf_id parameter:\n%s", html)

		resolved, ok := domain.ResolveWebIdentity(
			&domain.WebTrackPayload{IdentifyToken: &match[1]}, secretKey, time.Now())
		require.True(t, ok, "the token must resolve against the workspace secret")
		assert.Equal(t, "recipient@example.com", resolved.Email)
	})

	t.Run("Leaves a link to an undeclared domain untouched", func(t *testing.T) {
		// Same send, different destination: the credential is for the workspace's
		// own sites, never for whatever third-party link the email contains.
		const partnerLink = "https://partner.example.net/offer"
		html := automationEmailWithLink(t, &domain.WebAnalyticsSettings{
			Enabled:                true,
			IdentifyFromEmailLinks: true,
			AllowedDomains:         []string{"shop.example.com"},
		}, "recipient@example.com", partnerLink)

		assertNoIdentityOnLink(t, html, partnerLink)
	})

	t.Run("Writes nothing when the workspace has no web analytics settings", func(t *testing.T) {
		html := automationEmailWithLink(t, nil, "recipient@example.com", allowedLink)

		assertNoIdentityOnLink(t, html, allowedLink)
	})

	t.Run("Writes nothing when web analytics is configured but disabled", func(t *testing.T) {
		html := automationEmailWithLink(t, &domain.WebAnalyticsSettings{
			Enabled:                false,
			IdentifyFromEmailLinks: true,
			AllowedDomains:         []string{"shop.example.com"},
		}, "recipient@example.com", allowedLink)

		assertNoIdentityOnLink(t, html, allowedLink)
	})

	t.Run("Writes nothing when no destination domain is declared", func(t *testing.T) {
		// An empty allowlist means "accept beats from any host" to the tracker.
		// Read the same way here, it would append a bearer identity for the
		// contact to every link in the email, wherever it points.
		//
		// This subtest cannot pin the executor's own emptiness check, because
		// applyIdentityParam declines an empty host list too and the HTML comes
		// out identical either way. That gate is pinned on the settings struct,
		// in TestEmailNodeExecutor_buildTrackingSettings_WebIdentityGate.
		html := automationEmailWithLink(t, &domain.WebAnalyticsSettings{
			Enabled:        true,
			AllowedDomains: nil,
		}, "recipient@example.com", allowedLink)

		assertNoIdentityOnLink(t, html, allowedLink)
	})

	t.Run("Each enrolled contact gets their own token", func(t *testing.T) {
		// Decrypting both tokens is the check. Comparing the two ciphertexts
		// would not be: EncryptString draws a fresh nonce per call, so even two
		// mints of the same address come out different.
		webAnalytics := &domain.WebAnalyticsSettings{
			Enabled:                true,
			IdentifyFromEmailLinks: true,
			AllowedDomains:         []string{"shop.example.com"},
		}

		aliceMatch := automationIdentifyTokenPattern.FindStringSubmatch(
			automationEmailWithLink(t, webAnalytics, "alice@example.com", allowedLink))
		bobMatch := automationIdentifyTokenPattern.FindStringSubmatch(
			automationEmailWithLink(t, webAnalytics, "bob@example.com", allowedLink))
		require.NotNil(t, aliceMatch)
		require.NotNil(t, bobMatch)

		alice, ok := domain.ResolveWebIdentity(
			&domain.WebTrackPayload{IdentifyToken: &aliceMatch[1]}, secretKey, time.Now())
		require.True(t, ok)
		assert.Equal(t, "alice@example.com", alice.Email)

		bob, ok := domain.ResolveWebIdentity(
			&domain.WebTrackPayload{IdentifyToken: &bobMatch[1]}, secretKey, time.Now())
		require.True(t, ok)
		assert.Equal(t, "bob@example.com", bob.Email)
	})
}

// TestAutomationEmailMintsNoIdentityWithoutADeclaredDomain pins the mint gate
// on the settings the builder makes instead of on the compiled email, because
// the compiled email cannot see it: drop the "at least one allowed domain"
// condition and a token is minted for the contact, yet applyIdentityParam still
// writes nothing, since it returns early on an empty host list as well. The HTML
// is byte-identical either way. What changed is what these settings carry into
// the compiler — a live bearer credential for the contact, held one host check
// away from every link in the email.
func TestAutomationEmailMintsNoIdentityWithoutADeclaredDomain(t *testing.T) {
	const secretKey = "test-secret-key-for-automation-1234" // as set by createTestWorkspaceWithEmailProvider

	build := func(t *testing.T, webAnalytics *domain.WebAnalyticsSettings) notifuse_mjml.TrackingSettings {
		t.Helper()

		workspace := createTestWorkspaceWithEmailProvider()
		workspace.Settings.WebAnalytics = webAnalytics

		in := automationRenderInput()
		in.Workspace = workspace
		settings, _ := automationRenderer(nil).trackingSettings(in, "tpl123")
		return settings
	}

	// assertBuiltWithoutIdentity is the control every closed-gate case shares:
	// the rest of the settings must still be assembled, so an empty
	// IdentifyToken cannot be an empty struct returned by some earlier bail-out.
	assertBuiltWithoutIdentity := func(t *testing.T, settings notifuse_mjml.TrackingSettings) {
		t.Helper()

		assert.Empty(t, settings.IdentifyToken, "no identity may be minted while the gate is closed")
		assert.Empty(t, settings.IdentifyAllowedHosts, "hosts without a token would let a later token be handed out")

		assert.Equal(t, "https://api.example.com", settings.Endpoint)
		assert.Equal(t, "automation", settings.UTMSource)
		assert.Equal(t, "Test Automation", settings.UTMCampaign)
		assert.Equal(t, "tpl123", settings.UTMContent)
		assert.Equal(t, "msg1", settings.MessageID)
	}

	t.Run("mints nothing until the workspace asks for email-link identification", func(t *testing.T) {
		// The gate was enforced on the broadcast sender alone for a while, which
		// left this path and the transactional one identifying every recipient
		// regardless of the setting — so each path carries its own case.
		settings := build(t, &domain.WebAnalyticsSettings{
			Enabled:        true,
			AllowedDomains: []string{"shop.example.com"},
		})

		assert.Empty(t, settings.IdentifyToken)
		assert.Empty(t, settings.IdentifyAllowedHosts)
	})

	t.Run("declared destinations mint this contact's identity", func(t *testing.T) {
		settings := build(t, &domain.WebAnalyticsSettings{
			Enabled:                true,
			IdentifyFromEmailLinks: true,
			AllowedDomains:         []string{"shop.example.com", "*.eu.example.com"},
		})

		require.NotEmpty(t, settings.IdentifyToken)
		resolved, ok := domain.ResolveWebIdentity(
			&domain.WebTrackPayload{IdentifyToken: &settings.IdentifyToken}, secretKey, time.Now())
		require.True(t, ok, "the minted token must resolve against the workspace secret")
		assert.Equal(t, "recipient@example.com", resolved.Email)

		// The token travels with the hosts it may be handed to, and only those.
		assert.Equal(t, []string{"shop.example.com", "*.eu.example.com"}, settings.IdentifyAllowedHosts)
	})

	t.Run("enabled with an empty allowlist mints nothing", func(t *testing.T) {
		// The condition this case exists for. An empty allowlist means "accept
		// beats from any host" at the workspace level; read the same way here,
		// an enabled workspace that declared no domain would have a bearer
		// identity for the contact minted into the settings of a send whose
		// links may point anywhere.
		assertBuiltWithoutIdentity(t, build(t, &domain.WebAnalyticsSettings{Enabled: true}))
	})

	t.Run("configured but disabled mints nothing", func(t *testing.T) {
		assertBuiltWithoutIdentity(t, build(t, &domain.WebAnalyticsSettings{
			Enabled:                false,
			IdentifyFromEmailLinks: true,
			AllowedDomains:         []string{"shop.example.com"},
		}))
	})

	t.Run("no web analytics settings mint nothing", func(t *testing.T) {
		assertBuiltWithoutIdentity(t, build(t, nil))
	})
}

func TestAutomationEmailTrackingFollowsTheConsent(t *testing.T) {
	webAnalytics := &domain.WebAnalyticsSettings{
		Enabled:                true,
		IdentifyFromEmailLinks: true,
		AllowedDomains:         []string{"shop.example.com"},
	}

	build := func(t *testing.T, contact *domain.Contact, tracking *domain.EmailTrackingSettings) (notifuse_mjml.TrackingSettings, domain.EmailTrackingDecision) {
		t.Helper()
		workspace := createTestWorkspaceWithEmailProvider()
		workspace.Settings.EmailTrackingEnabled = true
		workspace.Settings.EmailTracking = tracking
		workspace.Settings.WebAnalytics = webAnalytics

		in := automationRenderInput()
		in.Workspace, in.Contact = workspace, contact
		return automationRenderer(nil).trackingSettings(in, "tpl123")
	}

	t.Run("denied clicks suppress clicks and the identity token", func(t *testing.T) {
		settings, decision := build(t, &domain.Contact{
			Email:                 "recipient@example.com",
			TrackingClicksConsent: &domain.NullableString{String: domain.TrackingConsentDenied},
		}, domain.DefaultEmailTrackingSettings())

		assert.True(t, decision.Opens)
		assert.False(t, decision.Clicks)
		assert.True(t, settings.EnableTracking)
		assert.False(t, settings.SuppressOpens)
		assert.True(t, settings.SuppressClicks)
		assert.True(t, settings.SuppressIdentify)
		assert.Empty(t, settings.IdentifyToken)
	})

	t.Run("unknown consent with no_track tracks nothing", func(t *testing.T) {
		settings, decision := build(t, &domain.Contact{Email: "recipient@example.com"},
			&domain.EmailTrackingSettings{OpensEnabled: true, ClicksEnabled: true, UnknownConsent: domain.UnknownConsentNoTrack})

		assert.Equal(t, domain.EmailTrackingDecision{UTM: true}, decision)
		assert.False(t, settings.EnableTracking)
		assert.Empty(t, settings.IdentifyToken)
		assert.Equal(t, "automation", settings.UTMSource, "UTM tagging is not tracking and stays")
	})

	t.Run("granted consent tracks and identifies", func(t *testing.T) {
		granted := &domain.NullableString{String: domain.TrackingConsentGranted}
		settings, decision := build(t, &domain.Contact{Email: "recipient@example.com", TrackingOpensConsent: granted, TrackingClicksConsent: granted},
			&domain.EmailTrackingSettings{OpensEnabled: true, ClicksEnabled: true, UnknownConsent: domain.UnknownConsentNoTrack})

		assert.True(t, decision.Opens)
		assert.True(t, decision.Clicks)
		assert.True(t, settings.EnableTracking)
		assert.NotEmpty(t, settings.IdentifyToken)
	})
}

// Requirements: SEND-113.
func TestAutomationEmailShowsTheCompaniesOfTheContact(t *testing.T) {
	render := func(t *testing.T, subject, body string, reads func(*mocks.MockTemplateCompanyReader)) (*automationEmail, error) {
		t.Helper()
		reader := mocks.NewMockTemplateCompanyReader(gomock.NewController(t))
		reads(reader)
		in := automationRenderInput()
		in.Template.Email.Subject = subject
		in.Template.Email.VisualEditorTree = createValidMJMLTree(createTestTextBlock("txt1", body))
		return automationRenderer(reader).buildAutomationEmail(context.Background(), in)
	}
	unread := func(*mocks.MockTemplateCompanyReader) {}
	fails := func(r *mocks.MockTemplateCompanyReader) {
		r.EXPECT().GetTemplateCompanies(gomock.Any(), "ws1", gomock.Any()).Return(nil, errors.New("boom"))
	}

	t.Run("the name is rendered in the body and the subject", func(t *testing.T) {
		contactID := testContactIDFor("recipient@example.com")
		email, err := render(t, "For {{ contact.company.name }}", "Hello {{ contact.company.name }}", func(r *mocks.MockTemplateCompanyReader) {
			r.EXPECT().GetTemplateCompanies(gomock.Any(), "ws1", []string{contactID}).
				Return(map[string][]domain.TemplateCompany{contactID: {{ID: "co1", Name: "Acme", EmployeeCount: func() *float64 { v := 30.0; return &v }()}}}, nil)
		})
		require.NoError(t, err)
		assert.Equal(t, "For Acme", email.Subject)
		assert.Contains(t, email.HTML, "Hello Acme")
	})
	t.Run("a template without mention does not read", func(t *testing.T) {
		email, err := render(t, "Hi", "Hello", unread)
		require.NoError(t, err)
		assert.Equal(t, "Hi", email.Subject)
	})
	t.Run("a failed read sends without companies", func(t *testing.T) {
		email, err := render(t, "For {{ contact.company.name | default: 'you' }}", "Hello", fails)
		require.NoError(t, err)
		assert.Equal(t, "For you", email.Subject)
	})
	t.Run("dividing by an absent headcount fails, as an empty contact field does", func(t *testing.T) {
		_, err := render(t, "Hi", "{{ 100 | divided_by: contact.company.employee_count }}", fails)
		require.Error(t, err)
		_, err = render(t, "Hi", "{{ 100 | divided_by: contact.custom_number_1 }}", unread)
		require.Error(t, err)
	})
}

func TestAutomationEmailCarriesTheTextOfItsTemplate(t *testing.T) {
	email := func(body, custom string) *domain.EmailTemplate {
		content := &domain.EmailTemplate{Subject: "Subject", SenderID: "sender1", VisualEditorTree: createValidMJMLTree(createTestTextBlock("txt1", body))}
		if custom != "" {
			content.Text = &custom
		}
		return content
	}
	translations := map[string]domain.TemplateTranslation{
		"fr": {Email: email("Bonjour", "Salut {{ contact.email }}")},
		"de": {Email: email("Hallo", "")},
	}
	for name, tt := range map[string]struct{ custom, language, want string }{
		"default language":                         {"Hi {{ contact.email }}", "", "Hi recipient@example.com"},
		"translation with its own text":            {"Hi {{ contact.email }}", "fr", "Salut recipient@example.com"},
		"translation without one: the automatic":   {"Hi {{ contact.email }}", "de", ""},
		"no text: the automatic":                   {"", "", ""},
		"a text that cannot render: the automatic": {"{% if x %}open", "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			in := automationRenderInput()
			in.Workspace.Settings.DefaultLanguage = "en"
			in.Template.Email, in.Template.Translations = email("Hello", tt.custom), translations
			if tt.language != "" {
				in.Contact.Language = &domain.NullableString{String: tt.language}
			}
			rendered, err := automationRenderer(nil).buildAutomationEmail(context.Background(), in)
			require.NoError(t, err)
			assert.Equal(t, tt.want, rendered.Text)
		})
	}
}

// A translation's own sender wins over the template's. One without a sender keeps the template's, not the
// default of the integration.
func TestAutomationEmailLeavesInTheLanguageOfItsContact(t *testing.T) {
	for language, want := range map[string][2]string{"fr": {"bonjour@example.com", "fr"}, "de": {"news@example.com", "de"}, "": {"news@example.com", ""}, "it": {"news@example.com", ""}} {
		in := automationRenderInput()
		in.Workspace.Settings.DefaultLanguage = "en"
		in.Provider.Senders = append(in.Provider.Senders,
			domain.EmailSender{ID: "sender-news", Email: "news@example.com", Name: "Newsletter"},
			domain.EmailSender{ID: "sender-fr", Email: "bonjour@example.com", Name: "France"},
		)
		in.Template.Email.SenderID = "sender-news"
		french, german := *in.Template.Email, *in.Template.Email
		french.SenderID, german.SenderID = "sender-fr", ""
		in.Template.Translations = map[string]domain.TemplateTranslation{"fr": {Email: &french}, "de": {Email: &german}}
		if language != "" {
			in.Contact.Language = &domain.NullableString{String: language}
		}
		email, err := automationRenderer(nil).buildAutomationEmail(context.Background(), in)
		require.NoError(t, err)
		assert.Equal(t, want, [2]string{email.Sender.Email, email.RenderedLanguage}, "contact language %q", language)
	}
}

func TestAutomationEmailShowsWhatStartedItsJourney(t *testing.T) {
	in := automationRenderInput()
	in.TriggerEvent = map[string]interface{}{"name": "cart_abandoned"}
	email, err := automationRenderer(nil).buildAutomationEmail(context.Background(), in)
	require.NoError(t, err)
	assert.Equal(t, in.TriggerEvent, email.TemplateData["trigger_event"])
	assert.Equal(t, "auto1", email.TemplateData["automation_id"])

	in.TriggerEvent = nil
	email, err = automationRenderer(nil).buildAutomationEmail(context.Background(), in)
	require.NoError(t, err)
	assert.NotContains(t, email.TemplateData, "trigger_event")
}
