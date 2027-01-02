package service

import (
	"context"
	"errors"
	"testing"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	svcmocks "github.com/Notifuse/notifuse/internal/service/mocks"
)

// A custom domain belongs to one workspace: one that saved another workspace's domain
// could show its own emails, web versions included, under that workspace's brand.
func TestWorkspaceService_UpdateWorkspace_CustomDomainIsNotShared(t *testing.T) {
	ctx := context.Background()
	settingsWith := func(endpoint string) domain.WorkspaceSettings {
		return domain.WorkspaceSettings{Timezone: "UTC", DefaultLanguage: "en", Languages: []string{"en"}, CustomEndpointURL: &endpoint}
	}

	t.Run("refuses a domain another workspace uses, however it is written", func(t *testing.T) {
		for _, endpoint := range []string{
			"https://mail.brand-b.example",
			"https://MAIL.Brand-B.example:443/",
			"https://mail.brand-b.example.",
		} {
			svc, deps := covWorkspaceService(gomock.NewController(t), nil, nil, nil)
			deps.expectOwner(ctx, "ws1", "user-1")
			deps.repo.EXPECT().GetByID(gomock.Any(), "ws1").Return(existingWorkspaceForUpdate(), nil)
			deps.repo.EXPECT().ListCustomEndpoints(gomock.Any()).Return(map[string]string{
				"ws1":     "https://old.brand-a.example",
				"brand_b": "https://mail.brand-b.example",
			}, nil)
			deps.repo.EXPECT().Update(gomock.Any(), gomock.Any()).Times(0)

			_, err := svc.UpdateWorkspace(ctx, "ws1", "Old Name", settingsWith(endpoint))
			var validation domain.ValidationError
			require.ErrorAs(t, err, &validation, endpoint)
			assert.Contains(t, validation.Message, "another workspace")
		}
	})

	t.Run("checks a move from one domain to another", func(t *testing.T) {
		svc, deps := covWorkspaceService(gomock.NewController(t), nil, nil, nil)
		deps.expectOwner(ctx, "ws1", "user-1")
		existing := existingWorkspaceForUpdate()
		previous := "https://mail.brand-a.example"
		existing.Settings.CustomEndpointURL = &previous
		deps.repo.EXPECT().GetByID(gomock.Any(), "ws1").Return(existing, nil)
		deps.repo.EXPECT().ListCustomEndpoints(gomock.Any()).Return(map[string]string{
			"ws1":     previous,
			"brand_b": "https://mail.brand-b.example",
		}, nil)
		deps.repo.EXPECT().Update(gomock.Any(), gomock.Any()).Times(0)

		_, err := svc.UpdateWorkspace(ctx, "ws1", "Old Name", settingsWith("https://mail.brand-b.example"))
		var validation domain.ValidationError
		require.ErrorAs(t, err, &validation)
		assert.Contains(t, validation.Message, "another workspace")
	})

	t.Run("keeps a domain the workspace already has without looking it up", func(t *testing.T) {
		svc, deps := covWorkspaceService(gomock.NewController(t), nil, nil, nil)
		deps.expectOwner(ctx, "ws1", "user-1")
		existing := existingWorkspaceForUpdate()
		endpoint := "https://mail.brand-a.example"
		existing.Settings.CustomEndpointURL = &endpoint
		deps.repo.EXPECT().GetByID(gomock.Any(), "ws1").Return(existing, nil).MinTimes(1)
		deps.repo.EXPECT().Update(gomock.Any(), gomock.Any()).Return(nil)

		_, err := svc.UpdateWorkspace(ctx, "ws1", "Old Name", settingsWith(endpoint))
		require.NoError(t, err)
	})

	t.Run("lets a workspace edit the URL of a domain it shares, the host unchanged", func(t *testing.T) {
		// Workspaces that shared a domain before the rule keep it; rewriting its URL
		// is not taking another workspace's domain. The new URL is still checked in DNS.
		ctrl := gomock.NewController(t)
		svc, deps := covWorkspaceService(ctrl, nil, nil, nil)
		verifier := svcmocks.NewMockCustomDomainVerifier(ctrl)
		svc.dnsVerificationService = verifier
		deps.expectOwner(ctx, "ws1", "user-1")
		existing := existingWorkspaceForUpdate()
		previous := "http://mail.shared.example"
		existing.Settings.CustomEndpointURL = &previous
		deps.repo.EXPECT().GetByID(gomock.Any(), "ws1").Return(existing, nil).MinTimes(1)
		deps.repo.EXPECT().ListCustomEndpoints(gomock.Any()).Times(0)
		verifier.EXPECT().VerifyDomainOwnership(gomock.Any(), "https://MAIL.shared.example/").Return(nil).Times(1)
		deps.repo.EXPECT().Update(gomock.Any(), gomock.Any()).Return(nil).Times(1)

		_, err := svc.UpdateWorkspace(ctx, "ws1", "Old Name", settingsWith("https://MAIL.shared.example/"))
		require.NoError(t, err)
	})

	t.Run("a URL edit that keeps the host still has to pass the DNS check in production", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		svc, deps := covWorkspaceService(ctrl, nil, nil, nil)
		svc.config.Environment = "production"
		verifier := svcmocks.NewMockCustomDomainVerifier(ctrl)
		svc.dnsVerificationService = verifier
		deps.expectOwner(ctx, "ws1", "user-1")
		existing := existingWorkspaceForUpdate()
		previous := "https://mail.brand-a.example"
		existing.Settings.CustomEndpointURL = &previous
		deps.repo.EXPECT().GetByID(gomock.Any(), "ws1").Return(existing, nil)
		refused := domain.ValidationError{Message: "the domain does not point to this instance"}
		verifier.EXPECT().VerifyDomainOwnership(gomock.Any(), "https://mail.brand-a.example/links").Return(refused)
		deps.repo.EXPECT().Update(gomock.Any(), gomock.Any()).Times(0)

		_, err := svc.UpdateWorkspace(ctx, "ws1", "Old Name", settingsWith("https://mail.brand-a.example/links"))
		assert.ErrorIs(t, err, refused)
	})

	t.Run("refuses a new custom endpoint whose host cannot be read", func(t *testing.T) {
		svc, deps := covWorkspaceService(gomock.NewController(t), nil, nil, nil)
		deps.expectOwner(ctx, "ws1", "user-1")
		deps.repo.EXPECT().GetByID(gomock.Any(), "ws1").Return(existingWorkspaceForUpdate(), nil)
		deps.repo.EXPECT().ListCustomEndpoints(gomock.Any()).Times(0)
		deps.repo.EXPECT().Update(gomock.Any(), gomock.Any()).Times(0)

		_, err := svc.UpdateWorkspace(ctx, "ws1", "Old Name", settingsWith("https://%FF.example"))
		var validation domain.ValidationError
		require.ErrorAs(t, err, &validation)
	})

	t.Run("a failure to read the other domains refuses the save", func(t *testing.T) {
		svc, deps := covWorkspaceService(gomock.NewController(t), nil, nil, nil)
		deps.expectOwner(ctx, "ws1", "user-1")
		deps.repo.EXPECT().GetByID(gomock.Any(), "ws1").Return(existingWorkspaceForUpdate(), nil)
		deps.repo.EXPECT().ListCustomEndpoints(gomock.Any()).Return(nil, errors.New("db down"))
		deps.repo.EXPECT().Update(gomock.Any(), gomock.Any()).Times(0)

		_, err := svc.UpdateWorkspace(ctx, "ws1", "Old Name", settingsWith("https://mail.brand-a.example"))
		assert.Error(t, err)
	})
}

func TestWorkspaceService_EnsureCustomDomainIsFree(t *testing.T) {
	ctx := context.Background()
	inUse := map[string]string{
		"ws1":     "https://mail.brand-a.example",
		"brand_b": "https://[2001:db8::1]:8443",
	}

	t.Run("accepts a domain no other workspace uses, and the workspace's own", func(t *testing.T) {
		for _, endpoint := range []string{"https://new.brand-a.example", "https://MAIL.brand-a.example:443", "https://[2001:db8::2]"} {
			svc, deps := covWorkspaceService(gomock.NewController(t), nil, nil, nil)
			deps.repo.EXPECT().ListCustomEndpoints(gomock.Any()).Return(inUse, nil)
			assert.NoError(t, svc.ensureCustomDomainIsFree(ctx, "ws1", endpoint), endpoint)
		}
	})

	t.Run("refuses another workspace's IPv6 literal", func(t *testing.T) {
		svc, deps := covWorkspaceService(gomock.NewController(t), nil, nil, nil)
		deps.repo.EXPECT().ListCustomEndpoints(gomock.Any()).Return(inUse, nil)
		var validation domain.ValidationError
		assert.ErrorAs(t, svc.ensureCustomDomainIsFree(ctx, "ws1", "https://[2001:DB8::1]"), &validation)
	})

	t.Run("an endpoint without a host is left to the URL validation", func(t *testing.T) {
		svc, _ := covWorkspaceService(gomock.NewController(t), nil, nil, nil)
		assert.NoError(t, svc.ensureCustomDomainIsFree(ctx, "ws1", ""))
	})
}

// Requirements: DOMAIN-016.
func TestWorkspaceService_UpdateWorkspace_InstanceHostIsForAdministrators(t *testing.T) {
	ctx := context.Background()
	settingsWith := func(endpoint string) domain.WorkspaceSettings {
		return domain.WorkspaceSettings{Timezone: "UTC", DefaultLanguage: "en", Languages: []string{"en"}, CustomEndpointURL: &endpoint}
	}
	newService := func(t *testing.T, email, previous string) (*WorkspaceService, covWorkspaceDeps) {
		svc, deps := covWorkspaceService(gomock.NewController(t), nil, nil, nil)
		svc.config.APIEndpoint = "https://news.example.com"
		deps.auth.EXPECT().AuthenticateUserForWorkspace(ctx, "ws1").
			Return(ctx, &domain.User{ID: "user-1", Email: email}, &domain.UserWorkspace{UserID: "user-1", WorkspaceID: "ws1", Role: "owner"}, nil)
		existing := existingWorkspaceForUpdate()
		if previous != "" {
			existing.Settings.CustomEndpointURL = &previous
		}
		deps.repo.EXPECT().GetByID(gomock.Any(), "ws1").Return(existing, nil).MinTimes(1)
		return svc, deps
	}

	t.Run("refuses it to an owner, however it is written", func(t *testing.T) {
		for _, endpoint := range []string{
			"https://news.example.com", "http://news.example.com", "https://NEWS.Example.com./", "https://news.example.com:8443/links",
		} {
			svc, deps := newService(t, "owner@example.com", "https://mail.brand-a.example")
			deps.repo.EXPECT().Update(gomock.Any(), gomock.Any()).Times(0)

			_, err := svc.UpdateWorkspace(ctx, "ws1", "Old Name", settingsWith(endpoint))
			var validation domain.ValidationError
			require.ErrorAs(t, err, &validation, endpoint)
			assert.Equal(t, "news.example.com is the address of this instance: only an instance administrator can set it as a custom domain", validation.Message)
		}
	})

	t.Run("accepts it from an instance administrator", func(t *testing.T) {
		svc, deps := newService(t, "root@example.com", "")
		deps.auth.EXPECT().RequireCompliantRootSession(gomock.Any()).Return(nil)
		deps.repo.EXPECT().ListCustomEndpoints(gomock.Any()).Return(nil, nil)
		deps.repo.EXPECT().Update(gomock.Any(), gomock.Any()).Return(nil)

		_, err := svc.UpdateWorkspace(ctx, "ws1", "Old Name", settingsWith("https://news.example.com"))
		require.NoError(t, err)
	})

	t.Run("refuses it to an API key, whatever its address", func(t *testing.T) {
		svc, deps := covWorkspaceService(gomock.NewController(t), nil, nil, nil)
		svc.config.APIEndpoint = "https://news.example.com"
		deps.auth.EXPECT().AuthenticateUserForWorkspace(ctx, "ws1").
			Return(ctx, &domain.User{ID: "key-1", Email: "root@example.com", Type: domain.UserTypeAPIKey}, &domain.UserWorkspace{UserID: "key-1", WorkspaceID: "ws1", Role: "owner"}, nil)
		deps.repo.EXPECT().GetByID(gomock.Any(), "ws1").Return(existingWorkspaceForUpdate(), nil)
		deps.repo.EXPECT().Update(gomock.Any(), gomock.Any()).Times(0)

		_, err := svc.UpdateWorkspace(ctx, "ws1", "Old Name", settingsWith("https://news.example.com"))
		var validation domain.ValidationError
		require.ErrorAs(t, err, &validation)
	})

	t.Run("an administrator's session must have passed the second factor", func(t *testing.T) {
		svc, deps := newService(t, "root@example.com", "")
		refused := errors.New("two-factor authentication required")
		deps.auth.EXPECT().RequireCompliantRootSession(gomock.Any()).Return(refused)
		deps.repo.EXPECT().Update(gomock.Any(), gomock.Any()).Times(0)

		_, err := svc.UpdateWorkspace(ctx, "ws1", "Old Name", settingsWith("https://news.example.com"))
		assert.ErrorIs(t, err, refused)
	})

	t.Run("a workspace that already has it keeps it and may edit its URL", func(t *testing.T) {
		for _, endpoint := range []string{"https://news.example.com", "https://news.example.com/links"} {
			svc, deps := newService(t, "owner@example.com", "https://news.example.com")
			deps.repo.EXPECT().Update(gomock.Any(), gomock.Any()).Return(nil)

			_, err := svc.UpdateWorkspace(ctx, "ws1", "Old Name", settingsWith(endpoint))
			require.NoError(t, err)
		}
	})

	t.Run("a subdomain of it stays open to owners", func(t *testing.T) {
		svc, deps := newService(t, "owner@example.com", "")
		deps.repo.EXPECT().ListCustomEndpoints(gomock.Any()).Return(nil, nil)
		deps.repo.EXPECT().Update(gomock.Any(), gomock.Any()).Return(nil)

		_, err := svc.UpdateWorkspace(ctx, "ws1", "Old Name", settingsWith("https://brand-a.news.example.com"))
		require.NoError(t, err)
	})
}
