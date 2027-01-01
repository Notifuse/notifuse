package service

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

// sendingSettingsWorkspace has three SMTP integrations that know the sender of the main one, a
// fourth that does not, and one through a retired provider.
func sendingSettingsWorkspace() *domain.Workspace {
	integration := func(id string, senders ...string) domain.Integration {
		email := domain.EmailProvider{Kind: domain.EmailProviderKindSMTP, RateLimitPerMinute: 25,
			SMTP: &domain.SMTPSettings{Host: "smtp.example.com", Port: 587, Username: "u", Password: "p"}}
		for i, address := range senders {
			email.Senders = append(email.Senders, domain.EmailSender{ID: address, Email: address, Name: "News", IsDefault: i == 0})
		}
		return domain.Integration{ID: id, Name: id, Type: domain.IntegrationTypeEmail, EmailProvider: email}
	}
	retired := integration("retired", "news@example.com")
	retired.EmailProvider.Kind, retired.EmailProvider.SMTP = domain.EmailProviderKindMailjet, nil
	retired.EmailProvider.Mailjet = &domain.MailjetSettings{APIKey: "k", SecretKey: "s"}
	return &domain.Workspace{
		ID: botProtectionWorkspaceID, Name: "Acme",
		Settings: domain.WorkspaceSettings{Timezone: "UTC", DefaultLanguage: "en", Languages: []string{"en"},
			TransactionalEmailProviderID: "main", MarketingEmailProviderID: "main"},
		Integrations: domain.Integrations{
			integration("main", "news@example.com"), integration("b1", "other@example.com", "News@Example.com"),
			integration("b2", "news@example.com"), integration("b3", "news@example.com"), integration("b4", "news@example.com"),
			integration("stranger", "other@example.com"), retired,
			{ID: "ai", Name: "ai", Type: domain.IntegrationTypeFirecrawl, FirecrawlSettings: &domain.FirecrawlSettings{APIKey: "k"}},
		},
	}
}

// Requirements: SEND-035.
func TestCheckSendChain(t *testing.T) {
	tests := []struct {
		name      string
		previous  string
		primary   string
		fallbacks []string
		refusal   string
	}{
		{"no fallback", "main", "main", nil, ""},
		{"no role", "main", "", nil, ""},
		{"three fallbacks, one that writes the sender differently", "main", "main", []string{"b1", "b2", "b3"}, ""},
		{"another main integration", "main", "b2", []string{"main"}, ""},
		{"four fallbacks", "main", "main", []string{"b1", "b2", "b3", "b4"}, "at most 3 fallbacks"},
		{"fallbacks without a main integration", "main", "", []string{"b1"}, "choose a main integration before its fallbacks"},
		{"the main integration as its own fallback", "main", "main", []string{"b1", "main"}, "appears twice"},
		{"a fallback twice", "main", "main", []string{"b1", "b1"}, "appears twice"},
		{"an unknown fallback", "main", "main", []string{"gone"}, `"gone" is not an email integration`},
		{"a fallback that sends no email", "main", "main", []string{"ai"}, `"ai" is not an email integration`},
		{"a fallback through a retired provider", "main", "main", []string{"retired"}, "no longer leave through mailjet"},
		{"a fallback without the sender", "main", "main", []string{"stranger"}, `"stranger" cannot back up "main", add these senders to it first: news@example.com`},
		{"an unknown main integration", "main", "gone", nil, `"gone" is not an email integration`},
		{"a main integration through a retired provider", "main", "retired", nil, "no longer leave through mailjet"},
		{"a main integration that was already there", "retired", "retired", nil, ""},
		{"a fallback behind a main integration that cannot send", "retired", "retired", []string{"b1"}, "no longer leave through mailjet"},
	}
	for _, role := range domain.SendRoles {
		for _, tt := range tests {
			t.Run(string(role)+", "+tt.name, func(t *testing.T) {
				before, after := sendingSettingsWorkspace(), sendingSettingsWorkspace()
				if role == domain.SendRoleMarketing {
					before.Settings.MarketingEmailProviderID = tt.previous
					after.Settings.MarketingEmailProviderID, after.Settings.MarketingFallbackIDs = tt.primary, tt.fallbacks
				} else {
					before.Settings.TransactionalEmailProviderID = tt.previous
					after.Settings.TransactionalEmailProviderID, after.Settings.TransactionalFallbackIDs = tt.primary, tt.fallbacks
				}
				err := checkSendChain(role, before, after)
				if tt.refusal == "" {
					require.NoError(t, err)
					return
				}
				var refused domain.ValidationError
				require.ErrorAs(t, err, &refused)
				assert.Contains(t, refused.Message, string(role)+" emails: ")
				assert.Contains(t, refused.Message, tt.refusal)
			})
		}
	}
}

func TestSendingNeedsLicence(t *testing.T) {
	type settings struct {
		primary          string
		fallbacks        []string
		cap24h, capMonth int64
	}
	for name, tt := range map[string]struct {
		before, after settings
		want          bool
	}{
		"nothing":                                {settings{"main", nil, 0, 0}, settings{"main", nil, 0, 0}, false},
		"another main integration":               {settings{"main", nil, 0, 0}, settings{"b1", nil, 0, 0}, false},
		"a first fallback":                       {settings{"main", nil, 0, 0}, settings{"main", []string{"b1"}, 0, 0}, true},
		"the former main integration backs up":   {settings{"main", nil, 0, 0}, settings{"b1", []string{"main"}, 0, 0}, true},
		"one more fallback":                      {settings{"main", []string{"b1"}, 0, 0}, settings{"main", []string{"b1", "b2"}, 0, 0}, true},
		"another fallback":                       {settings{"main", []string{"b1"}, 0, 0}, settings{"main", []string{"b2"}, 0, 0}, true},
		"another order":                          {settings{"main", []string{"b1", "b2"}, 0, 0}, settings{"main", []string{"b2", "b1"}, 0, 0}, false},
		"the fallback and the main one switched": {settings{"main", []string{"b1"}, 0, 0}, settings{"b1", []string{"main"}, 0, 0}, false},
		"one fallback fewer":                     {settings{"main", []string{"b1", "b2"}, 0, 0}, settings{"main", []string{"b2"}, 0, 0}, false},
		"a daily cap":                            {settings{"main", nil, 0, 0}, settings{"main", nil, 100, 0}, true},
		"a monthly cap":                          {settings{"main", nil, 0, 0}, settings{"main", nil, 0, 100}, true},
		"a cap raised":                           {settings{"main", nil, 100, 100}, settings{"main", nil, 100, 101}, true},
		"caps lowered, and one removed":          {settings{"main", nil, 100, 100}, settings{"main", nil, 99, 0}, false},
		"caps as they were":                      {settings{"main", []string{"b1"}, 100, 100}, settings{"main", []string{"b1"}, 100, 100}, false},
	} {
		t.Run(name, func(t *testing.T) {
			build := func(s settings) *domain.Workspace {
				workspace := sendingSettingsWorkspace()
				workspace.Settings.MarketingEmailProviderID, workspace.Settings.MarketingFallbackIDs = s.primary, s.fallbacks
				workspace.Integrations[0].Sending = &domain.IntegrationSending{Cap24h: s.cap24h, CapMonth: s.capMonth}
				return workspace
			}
			assert.Equal(t, tt.want, sendingNeedsLicence(build(tt.before), build(tt.after)))
		})
	}
	t.Run("a new integration with a cap", func(t *testing.T) {
		before, after := sendingSettingsWorkspace(), sendingSettingsWorkspace()
		before.Integrations = before.Integrations[1:]
		after.Integrations[0].Sending = &domain.IntegrationSending{Cap24h: 1}
		assert.True(t, sendingNeedsLicence(before, after))
	})
}

// heardWork is what the sending engine was told.
type heardWork struct {
	roles []domain.SendRole
	err   error
}

func (h *heardWork) WorkAdded(_ context.Context, _ string, role domain.SendRole) error {
	h.roles = append(h.roles, role)
	return h.err
}

// Requirements: SEND-042.
func TestSavingSendingSettings(t *testing.T) {
	ctx := context.Background()
	stored := func(change func(*domain.Workspace)) (*botProtectionFixture, *heardWork, **domain.Workspace) {
		f := newBotProtectionFixture(t)
		f.owner(ctx)
		workspace := sendingSettingsWorkspace()
		change(workspace)
		f.repo.EXPECT().GetByID(gomock.Any(), botProtectionWorkspaceID).DoAndReturn(func(context.Context, string) (*domain.Workspace, error) {
			read := *workspace
			read.Settings.SecretKey = "0123456789abcdef"
			read.Integrations = append(domain.Integrations{}, workspace.Integrations...)
			return &read, nil
		}).AnyTimes()
		var saved *domain.Workspace
		f.repo.EXPECT().Update(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, workspace *domain.Workspace) error {
			saved = workspace
			return nil
		}).AnyTimes()
		heard := &heardWork{}
		f.service.SetSendingWorkHints(heard)
		return f, heard, &saved
	}
	settings := func(t *testing.T, body string) domain.WorkspaceSettings {
		var req domain.UpdateWorkspaceRequest
		require.NoError(t, json.Unmarshal([]byte(`{"settings":`+body+`}`), &req))
		return req.Settings
	}
	integration := func(t *testing.T, body string) domain.UpdateIntegrationRequest {
		var req domain.UpdateIntegrationRequest
		require.NoError(t, json.Unmarshal([]byte(body), &req))
		req.WorkspaceID = botProtectionWorkspaceID
		return req
	}
	unlicensed := &switchableEntitlements{grant: domain.CommunityEntitlements()}

	t.Run("fallbacks are saved, and the engine hears of them", func(t *testing.T) {
		f, heard, saved := stored(func(*domain.Workspace) {})
		_, err := f.service.UpdateWorkspace(ctx, botProtectionWorkspaceID, "Acme",
			settings(t, `{"timezone":"UTC","default_language":"en","languages":["en"],"marketing_fallback_ids":["b1","b2"]}`))
		require.NoError(t, err)
		assert.Equal(t, []string{"b1", "b2"}, (*saved).Settings.MarketingFallbackIDs)
		assert.Empty(t, (*saved).Settings.TransactionalFallbackIDs)
		assert.ElementsMatch(t, domain.SendRoles, heard.roles)
	})

	t.Run("a save that names no chain keeps it, without a licence", func(t *testing.T) {
		f, heard, saved := stored(func(workspace *domain.Workspace) { workspace.Settings.MarketingFallbackIDs = []string{"b1"} })
		f.service.entitlements = unlicensed
		_, err := f.service.UpdateWorkspace(ctx, botProtectionWorkspaceID, "Renamed", settings(t, `{"timezone":"UTC","default_language":"en","languages":["en"]}`))
		require.NoError(t, err)
		assert.Equal(t, "Renamed", (*saved).Name)
		assert.Equal(t, []string{"b1"}, (*saved).Settings.MarketingFallbackIDs)
		assert.Empty(t, heard.roles)
	})

	t.Run("fallbacks are removed without a licence", func(t *testing.T) {
		f, heard, saved := stored(func(workspace *domain.Workspace) { workspace.Settings.MarketingFallbackIDs = []string{"b1"} })
		f.service.entitlements = unlicensed
		_, err := f.service.UpdateWorkspace(ctx, botProtectionWorkspaceID, "Acme",
			settings(t, `{"timezone":"UTC","default_language":"en","languages":["en"],"marketing_fallback_ids":[]}`))
		require.NoError(t, err)
		assert.Empty(t, (*saved).Settings.MarketingFallbackIDs)
		assert.NotEmpty(t, heard.roles)
	})

	t.Run("a fallback needs a licence", func(t *testing.T) {
		f, heard, saved := stored(func(*domain.Workspace) {})
		f.service.entitlements = unlicensed
		_, err := f.service.UpdateWorkspace(ctx, botProtectionWorkspaceID, "Acme",
			settings(t, `{"timezone":"UTC","default_language":"en","languages":["en"],"marketing_fallback_ids":["b1"]}`))
		var refused *domain.ErrFeatureNotLicensed
		require.ErrorAs(t, err, &refused)
		assert.Equal(t, domain.FeatureFallback, refused.Feature)
		assert.Nil(t, *saved)
		assert.Empty(t, heard.roles)
	})

	t.Run("a cap is set alone, and the rest of the integration stays", func(t *testing.T) {
		f, heard, saved := stored(func(workspace *domain.Workspace) {
			workspace.Integrations[0].Sending = &domain.IntegrationSending{Cap24h: 10, CapMonth: 200}
		})
		heard.err = errors.New("connection lost")
		require.NoError(t, f.service.UpdateIntegration(ctx, integration(t, `{"integration_id":"main","name":"main","sending":{"cap_24h":50}}`)), "the save stands")
		got := (*saved).GetIntegrationByID("main")
		assert.Equal(t, domain.IntegrationSending{Cap24h: 50, CapMonth: 200}, got.SendingSettings())
		assert.Len(t, got.EmailProvider.Senders, 1)
		assert.NotEmpty(t, heard.roles)
	})

	for name, tt := range map[string]struct {
		body    string
		refusal string
	}{
		"a negative cap":                      {`{"integration_id":"main","name":"main","sending":{"cap_month":-1}}`, "cannot be negative"},
		"a cap on something else":             {`{"integration_id":"ai","name":"ai","sending":{"cap_24h":5}}`, "only an email integration"},
		"a sender a fallback needs":           {`{"integration_id":"b1","name":"b1","provider":{"kind":"smtp","rate_limit_per_minute":25,"smtp":{"host":"h.example.com","port":587},"senders":[{"id":"o","email":"other@example.com","name":"O","is_default":true}]}}`, "add these senders to it first: news@example.com"},
		"a sender the fallback does not know": {`{"integration_id":"main","name":"main","provider":{"kind":"smtp","rate_limit_per_minute":25,"smtp":{"host":"h.example.com","port":587},"senders":[{"id":"n","email":"news@example.com","name":"N","is_default":true},{"id":"x","email":"new@example.com","name":"X"}]}}`, "add these senders to it first: new@example.com"},
	} {
		t.Run(name+" is refused", func(t *testing.T) {
			f, heard, saved := stored(func(workspace *domain.Workspace) { workspace.Settings.MarketingFallbackIDs = []string{"b1"} })
			err := f.service.UpdateIntegration(ctx, integration(t, tt.body))
			var refused domain.ValidationError
			require.ErrorAs(t, err, &refused)
			assert.Contains(t, refused.Message, tt.refusal)
			assert.Nil(t, *saved)
			assert.Empty(t, heard.roles)
		})
	}
}

// Requirements: SEND-095.
func TestTheProviderOfAnIntegrationCannotChange(t *testing.T) {
	for _, kind := range []string{"", "postmark", "ses"} {
		f := newBotProtectionFixture(t)
		f.owner(context.Background())
		f.repo.EXPECT().GetByID(gomock.Any(), botProtectionWorkspaceID).Return(sendingSettingsWorkspace(), nil).AnyTimes()
		err := f.service.UpdateIntegration(context.Background(), domain.UpdateIntegrationRequest{
			WorkspaceID: botProtectionWorkspaceID, IntegrationID: "main", Name: "main", Provider: domain.EmailProvider{Kind: domain.EmailProviderKind(kind)},
		})
		var refused *domain.InvalidStateError
		require.ErrorAs(t, err, &refused, "to %q", kind)
		assert.Contains(t, refused.Reason, "add another integration, then replace this one")
	}
}
