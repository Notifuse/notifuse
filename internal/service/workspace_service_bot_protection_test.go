package service

import (
	"context"
	"testing"
	"time"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	pkgcache "github.com/Notifuse/notifuse/pkg/cache"
	"github.com/Notifuse/notifuse/pkg/crypto"
)

const botProtectionWorkspaceID = "ws1"

// fakeSecretChecker records the secret keys it is asked about and answers with err.
type fakeSecretChecker struct {
	err     error
	secrets []string
}

var _ turnstileSecretChecker = (*fakeSecretChecker)(nil)

func (f *fakeSecretChecker) CheckSecret(_ context.Context, secret string) error {
	f.secrets = append(f.secrets, secret)
	return f.err
}

// fakeBlogCache counts how many times the blog cache is cleared.
type fakeBlogCache struct{ clears int }

var _ blogCacheClearer = (*fakeBlogCache)(nil)

func (f *fakeBlogCache) ClearCache() { f.clears++ }

// botProtectionFixture is the audit fixture with a secret checker and a blog cache the
// test can observe.
type botProtectionFixture struct {
	*workspaceAuditFixture
	checker *fakeSecretChecker
	cache   *fakeBlogCache
}

func newBotProtectionFixture(t *testing.T) *botProtectionFixture {
	f := &botProtectionFixture{
		workspaceAuditFixture: newWorkspaceAuditFixture(t),
		checker:               &fakeSecretChecker{},
		cache:                 &fakeBlogCache{},
	}
	f.service.SetTurnstileSecretChecker(f.checker)
	f.service.blogService = f.cache
	return f
}

func (f *botProtectionFixture) owner(ctx context.Context) {
	f.auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), botProtectionWorkspaceID).
		Return(ctx, &domain.User{ID: "o"}, &domain.UserWorkspace{UserID: "o", WorkspaceID: botProtectionWorkspaceID, Role: "owner"}, nil)
}

// storedTurnstile is a Turnstile integration as GetByID returns it: the secret key
// decrypted beside its encrypted form.
func storedTurnstile(t *testing.T, id, secret string) domain.Integration {
	encrypted, err := crypto.EncryptString(secret, "secret_key")
	require.NoError(t, err)
	return domain.Integration{
		ID:                id,
		Name:              "Turnstile " + id,
		Type:              domain.IntegrationTypeTurnstile,
		TurnstileSettings: &domain.TurnstileSettings{SiteKey: "0x4AAA-" + id, SecretKey: secret, EncryptedSecretKey: encrypted},
	}
}

// botProtectionWorkspace has two Turnstile integrations and a Firecrawl one, with t1 selected.
func botProtectionWorkspace(t *testing.T, selected string) *domain.Workspace {
	return &domain.Workspace{
		ID:       botProtectionWorkspaceID,
		Name:     "Acme",
		Settings: domain.WorkspaceSettings{Timezone: "UTC", BotProtectionIntegrationID: selected},
		Integrations: domain.Integrations{
			storedTurnstile(t, "t1", "secret-one"),
			storedTurnstile(t, "t2", "secret-two"),
			{ID: "f1", Name: "Firecrawl", Type: domain.IntegrationTypeFirecrawl, FirecrawlSettings: &domain.FirecrawlSettings{APIKey: "k"}},
		},
	}
}

func TestWorkspaceService_SetBotProtection(t *testing.T) {
	t.Run("a member is refused without reading or writing", func(t *testing.T) {
		f := newBotProtectionFixture(t)
		f.auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), botProtectionWorkspaceID).Return(context.Background(),
			&domain.User{ID: "m"}, &domain.UserWorkspace{UserID: "m", WorkspaceID: botProtectionWorkspaceID, Role: "member", Permissions: domain.NewFullPermissions()}, nil)

		err := f.service.SetBotProtection(context.Background(), botProtectionWorkspaceID, "t1")
		var unauthorized *domain.ErrUnauthorized
		require.ErrorAs(t, err, &unauthorized)
		assert.Equal(t, "Only workspace owners can change the captcha", unauthorized.Message)
		assert.Empty(t, f.checker.secrets)
		assert.Zero(t, f.cache.clears)
	})

	t.Run("a non-member is refused", func(t *testing.T) {
		f := newBotProtectionFixture(t)
		f.auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), botProtectionWorkspaceID).Return(context.Background(), nil, nil, domain.ErrUserNotInWorkspace)

		err := f.service.SetBotProtection(context.Background(), botProtectionWorkspaceID, "t1")
		require.ErrorIs(t, err, domain.ErrUserNotInWorkspace)
	})

	t.Run("the owner selects an integration: secret checked, written, audited, cache cleared", func(t *testing.T) {
		f := newBotProtectionFixture(t)
		ctx, record := auditContext()
		f.owner(ctx)
		f.repo.EXPECT().GetByID(gomock.Any(), botProtectionWorkspaceID).Return(botProtectionWorkspace(t, ""), nil)
		f.repo.EXPECT().SetBotProtection(gomock.Any(), botProtectionWorkspaceID, "t2").Return(true, nil)

		require.NoError(t, f.service.SetBotProtection(ctx, botProtectionWorkspaceID, "t2"))
		assert.Equal(t, []string{"secret-two"}, f.checker.secrets)
		assert.Equal(t, 1, f.cache.clears)

		event, _ := record.Finalize(200)
		assert.Equal(t, domain.AuditTargetWorkspace, event.TargetType)
		assert.Equal(t, botProtectionWorkspaceID, event.TargetID)
		assert.Equal(t, "Acme", event.TargetName)
		change, ok := event.Changes["bot_protection_integration_id"]
		require.True(t, ok, "the audit row names the setting")
		assert.Equal(t, "", change.Old)
		assert.Equal(t, "t2", change.New)
	})

	t.Run("an empty id switches the protection off without asking Cloudflare", func(t *testing.T) {
		f := newBotProtectionFixture(t)
		ctx, record := auditContext()
		f.owner(ctx)
		f.repo.EXPECT().GetByID(gomock.Any(), botProtectionWorkspaceID).Return(botProtectionWorkspace(t, "t1"), nil)
		f.repo.EXPECT().SetBotProtection(gomock.Any(), botProtectionWorkspaceID, "").Return(true, nil)

		require.NoError(t, f.service.SetBotProtection(ctx, botProtectionWorkspaceID, ""))
		assert.Empty(t, f.checker.secrets)
		assert.Equal(t, 1, f.cache.clears)
		event, _ := record.Finalize(200)
		assert.Equal(t, "t1", event.Changes["bot_protection_integration_id"].Old)
		assert.Equal(t, "", event.Changes["bot_protection_integration_id"].New)
	})

	t.Run("a secret key Cloudflare rejects is a validation error and nothing is written", func(t *testing.T) {
		f := newBotProtectionFixture(t)
		f.checker.err = domain.ErrBotProtectionMisconfigured
		f.owner(context.Background())
		f.repo.EXPECT().GetByID(gomock.Any(), botProtectionWorkspaceID).Return(botProtectionWorkspace(t, ""), nil)
		// No SetBotProtection expectation: the strict mock fails the test on a write.

		err := f.service.SetBotProtection(context.Background(), botProtectionWorkspaceID, "t1")
		var validation domain.ValidationError
		require.ErrorAs(t, err, &validation)
		assert.Contains(t, validation.Message, "Cloudflare rejected the secret key")
		assert.Zero(t, f.cache.clears)
	})

	t.Run("a check that cannot reach Cloudflare still writes", func(t *testing.T) {
		f := newBotProtectionFixture(t)
		f.checker.err = domain.ErrBotProtectionUnavailable
		f.owner(context.Background())
		f.repo.EXPECT().GetByID(gomock.Any(), botProtectionWorkspaceID).Return(botProtectionWorkspace(t, ""), nil)
		f.repo.EXPECT().SetBotProtection(gomock.Any(), botProtectionWorkspaceID, "t1").Return(true, nil)

		require.NoError(t, f.service.SetBotProtection(context.Background(), botProtectionWorkspaceID, "t1"))
	})

	t.Run("without a checker the selection is written", func(t *testing.T) {
		f := newBotProtectionFixture(t)
		f.service.SetTurnstileSecretChecker(nil)
		f.owner(context.Background())
		f.repo.EXPECT().GetByID(gomock.Any(), botProtectionWorkspaceID).Return(botProtectionWorkspace(t, ""), nil)
		f.repo.EXPECT().SetBotProtection(gomock.Any(), botProtectionWorkspaceID, "t1").Return(true, nil)

		require.NoError(t, f.service.SetBotProtection(context.Background(), botProtectionWorkspaceID, "t1"))
	})

	for name, id := range map[string]string{"an unknown id": "gone", "an integration of another type": "f1"} {
		t.Run(name+" is a validation error", func(t *testing.T) {
			f := newBotProtectionFixture(t)
			f.owner(context.Background())
			f.repo.EXPECT().GetByID(gomock.Any(), botProtectionWorkspaceID).Return(botProtectionWorkspace(t, ""), nil)

			err := f.service.SetBotProtection(context.Background(), botProtectionWorkspaceID, id)
			var validation domain.ValidationError
			require.ErrorAs(t, err, &validation)
			assert.Empty(t, f.checker.secrets)
			assert.Zero(t, f.cache.clears)
		})
	}

	t.Run("an integration deleted before the write is a validation error and the cache is kept", func(t *testing.T) {
		f := newBotProtectionFixture(t)
		f.owner(context.Background())
		f.repo.EXPECT().GetByID(gomock.Any(), botProtectionWorkspaceID).Return(botProtectionWorkspace(t, ""), nil)
		f.repo.EXPECT().SetBotProtection(gomock.Any(), botProtectionWorkspaceID, "t1").Return(false, nil)

		err := f.service.SetBotProtection(context.Background(), botProtectionWorkspaceID, "t1")
		var validation domain.ValidationError
		require.ErrorAs(t, err, &validation)
		assert.Zero(t, f.cache.clears)
	})

	t.Run("a write error is returned", func(t *testing.T) {
		f := newBotProtectionFixture(t)
		f.owner(context.Background())
		f.repo.EXPECT().GetByID(gomock.Any(), botProtectionWorkspaceID).Return(botProtectionWorkspace(t, ""), nil)
		f.repo.EXPECT().SetBotProtection(gomock.Any(), botProtectionWorkspaceID, "t1").Return(false, &domain.ErrWorkspaceNotFound{WorkspaceID: botProtectionWorkspaceID})

		err := f.service.SetBotProtection(context.Background(), botProtectionWorkspaceID, "t1")
		var notFound *domain.ErrWorkspaceNotFound
		require.ErrorAs(t, err, &notFound)
		assert.Zero(t, f.cache.clears)
	})

	t.Run("without a blog cache the selection is written without panicking", func(t *testing.T) {
		f := newBotProtectionFixture(t)
		f.service.blogService = nil
		f.owner(context.Background())
		f.repo.EXPECT().GetByID(gomock.Any(), botProtectionWorkspaceID).Return(botProtectionWorkspace(t, ""), nil)
		f.repo.EXPECT().SetBotProtection(gomock.Any(), botProtectionWorkspaceID, "t1").Return(true, nil)

		require.NoError(t, f.service.SetBotProtection(context.Background(), botProtectionWorkspaceID, "t1"))
	})
}

func TestWorkspaceService_CreateIntegration_Turnstile(t *testing.T) {
	f := newBotProtectionFixture(t)
	f.owner(context.Background())
	f.repo.EXPECT().GetByID(gomock.Any(), botProtectionWorkspaceID).Return(botProtectionWorkspace(t, ""), nil)
	var saved *domain.Workspace
	f.repo.EXPECT().Update(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, ws *domain.Workspace) error {
		saved = ws
		return nil
	})

	id, err := f.service.CreateIntegration(context.Background(), domain.CreateIntegrationRequest{
		WorkspaceID:       botProtectionWorkspaceID,
		Name:              "Blog",
		Type:              domain.IntegrationTypeTurnstile,
		TurnstileSettings: &domain.TurnstileSettings{SiteKey: "0x4BBB", SecretKey: "new-secret"},
	})
	require.NoError(t, err)
	require.NotNil(t, saved)
	created := saved.GetIntegrationByID(id)
	require.NotNil(t, created)
	require.NotNil(t, created.TurnstileSettings)
	assert.Equal(t, "0x4BBB", created.TurnstileSettings.SiteKey)
	secret, err := crypto.DecryptFromHexString(created.TurnstileSettings.EncryptedSecretKey, "secret_key")
	require.NoError(t, err)
	assert.Equal(t, "new-secret", secret)
	assert.Empty(t, f.checker.secrets, "an integration nobody selected is not checked")
}

func TestWorkspaceService_UpdateIntegration_Turnstile(t *testing.T) {
	update := func(t *testing.T, f *botProtectionFixture, ws *domain.Workspace, req domain.UpdateIntegrationRequest) (*domain.Integration, error) {
		t.Helper()
		f.owner(context.Background())
		f.repo.EXPECT().GetByID(gomock.Any(), botProtectionWorkspaceID).Return(ws, nil)
		var saved *domain.Workspace
		f.repo.EXPECT().Update(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, w *domain.Workspace) error {
			saved = w
			return nil
		}).MaxTimes(1)
		req.WorkspaceID = botProtectionWorkspaceID
		if req.Name == "" {
			req.Name = "Renamed"
		}
		err := f.service.UpdateIntegration(context.Background(), req)
		if saved == nil {
			return nil, err
		}
		return saved.GetIntegrationByID(req.IntegrationID), err
	}
	decrypt := func(t *testing.T, integration *domain.Integration) string {
		t.Helper()
		require.NotNil(t, integration)
		require.NotNil(t, integration.TurnstileSettings)
		secret, err := crypto.DecryptFromHexString(integration.TurnstileSettings.EncryptedSecretKey, "secret_key")
		require.NoError(t, err)
		return secret
	}

	t.Run("an empty secret key keeps the stored one", func(t *testing.T) {
		f := newBotProtectionFixture(t)
		saved, err := update(t, f, botProtectionWorkspace(t, "t1"), domain.UpdateIntegrationRequest{IntegrationID: "t1",
			TurnstileSettings: &domain.TurnstileSettings{SiteKey: "0x4CCC"}})
		require.NoError(t, err)
		assert.Equal(t, "0x4CCC", saved.TurnstileSettings.SiteKey)
		assert.Equal(t, "secret-one", decrypt(t, saved))
		assert.Empty(t, f.checker.secrets, "the stored key is not checked again")
	})

	t.Run("no settings keep the stored ones", func(t *testing.T) {
		f := newBotProtectionFixture(t)
		saved, err := update(t, f, botProtectionWorkspace(t, ""), domain.UpdateIntegrationRequest{IntegrationID: "t1"})
		require.NoError(t, err)
		assert.Equal(t, "0x4AAA-t1", saved.TurnstileSettings.SiteKey)
		assert.Equal(t, "secret-one", decrypt(t, saved))
		assert.Equal(t, "Renamed", saved.Name)
	})

	t.Run("a new secret key replaces the stored one", func(t *testing.T) {
		f := newBotProtectionFixture(t)
		saved, err := update(t, f, botProtectionWorkspace(t, ""), domain.UpdateIntegrationRequest{IntegrationID: "t1",
			TurnstileSettings: &domain.TurnstileSettings{SiteKey: "0x4AAA-t1", SecretKey: "brand-new"}})
		require.NoError(t, err)
		assert.Equal(t, "brand-new", decrypt(t, saved))
		assert.Empty(t, f.checker.secrets, "an integration nobody selected is not checked")
		assert.Zero(t, f.cache.clears, "an integration nobody selected is not in the blog pages")
	})

	t.Run("a new secret key on the selected integration is checked, then the cache is cleared", func(t *testing.T) {
		f := newBotProtectionFixture(t)
		// As the handler sends it: Validate has already encrypted the key.
		settings := &domain.TurnstileSettings{SiteKey: "0x4AAA-t1", SecretKey: "brand-new"}
		require.NoError(t, settings.ValidateForUpdate("secret_key"))
		saved, err := update(t, f, botProtectionWorkspace(t, "t1"), domain.UpdateIntegrationRequest{IntegrationID: "t1", TurnstileSettings: settings})
		require.NoError(t, err)
		assert.Equal(t, []string{"brand-new"}, f.checker.secrets)
		assert.Equal(t, "brand-new", decrypt(t, saved))
		assert.Equal(t, 1, f.cache.clears)
	})

	t.Run("a new secret key Cloudflare rejects on the selected integration is a validation error", func(t *testing.T) {
		f := newBotProtectionFixture(t)
		f.checker.err = domain.ErrBotProtectionMisconfigured
		saved, err := update(t, f, botProtectionWorkspace(t, "t1"), domain.UpdateIntegrationRequest{IntegrationID: "t1",
			TurnstileSettings: &domain.TurnstileSettings{SiteKey: "0x4AAA-t1", SecretKey: "wrong"}})
		var validation domain.ValidationError
		require.ErrorAs(t, err, &validation)
		assert.Contains(t, validation.Message, "Cloudflare rejected the secret key")
		assert.Nil(t, saved, "nothing is written")
		assert.Zero(t, f.cache.clears)
	})

	t.Run("a new site key on the selected integration clears the cache", func(t *testing.T) {
		f := newBotProtectionFixture(t)
		_, err := update(t, f, botProtectionWorkspace(t, "t1"), domain.UpdateIntegrationRequest{IntegrationID: "t1",
			TurnstileSettings: &domain.TurnstileSettings{SiteKey: "0x4DDD"}})
		require.NoError(t, err)
		assert.Equal(t, 1, f.cache.clears)
	})

	t.Run("without a blog cache the selected integration is updated without panicking", func(t *testing.T) {
		f := newBotProtectionFixture(t)
		f.service.blogService = nil
		_, err := update(t, f, botProtectionWorkspace(t, "t1"), domain.UpdateIntegrationRequest{IntegrationID: "t1",
			TurnstileSettings: &domain.TurnstileSettings{SiteKey: "0x4DDD"}})
		require.NoError(t, err)
	})
}

func TestWorkspaceService_DeleteIntegration_BotProtection(t *testing.T) {
	t.Run("the selected integration is refused and nothing is written", func(t *testing.T) {
		f := newBotProtectionFixture(t)
		f.owner(context.Background())
		f.repo.EXPECT().GetByID(gomock.Any(), botProtectionWorkspaceID).Return(botProtectionWorkspace(t, "t1"), nil)
		// No Update expectation: the strict mock fails the test on a write.

		err := f.service.DeleteIntegration(context.Background(), botProtectionWorkspaceID, "t1")
		var invalidState *domain.InvalidStateError
		require.ErrorAs(t, err, &invalidState)
		assert.Equal(t, "integration", invalidState.Entity)
		assert.Equal(t, "t1", invalidState.ID)
		assert.Equal(t, "delete", invalidState.Action)
		assert.Equal(t, "in use", invalidState.Status)
		assert.Equal(t, "Turn the captcha off first", invalidState.Reason)
	})

	t.Run("an integration nobody selected is deleted", func(t *testing.T) {
		f := newBotProtectionFixture(t)
		f.owner(context.Background())
		f.repo.EXPECT().GetByID(gomock.Any(), botProtectionWorkspaceID).Return(botProtectionWorkspace(t, "t1"), nil)
		var saved *domain.Workspace
		f.repo.EXPECT().Update(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, ws *domain.Workspace) error {
			saved = ws
			return nil
		})

		require.NoError(t, f.service.DeleteIntegration(context.Background(), botProtectionWorkspaceID, "t2"))
		require.NotNil(t, saved)
		assert.Nil(t, saved.GetIntegrationByID("t2"))
		assert.Equal(t, "t1", saved.Settings.BotProtectionIntegrationID)
	})
}

func TestBlogService_ClearCache(t *testing.T) {
	var nilService *BlogService
	assert.NotPanics(t, nilService.ClearCache)
	assert.NotPanics(t, (&BlogService{}).ClearCache)

	cache := pkgcache.NewInMemoryCache(time.Hour)
	t.Cleanup(cache.Stop)
	cache.Set("page", "html", time.Minute)
	(&BlogService{cache: cache}).ClearCache()
	_, found := cache.Get("page")
	assert.False(t, found)
}
