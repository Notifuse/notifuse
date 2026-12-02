package service

import (
	"context"
	"testing"
	"time"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/pkg/liquid"
)

// TestBlogService_SubscribeProtectionScript renders each page with the protection off, then
// on: the protected page is the unprotected one plus the script tag, nothing else.
func TestBlogService_SubscribeProtectionScript(t *testing.T) {
	const workspaceID = "workspace123"
	endpoint := "https://blog.example.com/"

	workspace := func(protected bool) *domain.Workspace {
		ws := &domain.Workspace{
			ID:   workspaceID,
			Name: "Test",
			Settings: domain.WorkspaceSettings{
				Timezone:          "UTC",
				CustomEndpointURL: &endpoint,
				WebsiteURL:        "https://www.example.com",
			},
			Integrations: domain.Integrations{{
				ID:                "t1",
				Name:              "Turnstile",
				Type:              domain.IntegrationTypeTurnstile,
				TurnstileSettings: &domain.TurnstileSettings{SiteKey: "0x4AAA", SecretKey: "secret"},
			}},
		}
		if protected {
			ws.Settings.BotProtectionIntegrationID = "t1"
		}
		return ws
	}

	publishedAt := time.Now().Add(-time.Hour)
	category := &domain.BlogCategory{ID: "cat-1", Slug: "tech", Settings: domain.BlogCategorySettings{Name: "Technology"}}
	theme := &domain.BlogTheme{
		Version:     1,
		PublishedAt: &publishedAt,
		Files: domain.BlogThemeFiles{
			HomeLiquid:     "<html><body><h1>{{ workspace.name }}</h1></body></html>",
			CategoryLiquid: "<html><body><h1>{{ category.name }}</h1></body></html>",
			PostLiquid:     "<html><body><h1>{{ post.title }}</h1></body></html>",
		},
	}
	post := &domain.BlogPost{
		ID: "post-1", Slug: "hello", CategoryID: "cat-1", PublishedAt: &publishedAt,
		Settings: domain.BlogPostSettings{Title: "Hello", Template: domain.BlogPostTemplateReference{TemplateID: "tpl-1", TemplateVersion: 1}},
	}

	pages := map[string]func(t *testing.T, protected bool) string{
		"home": func(t *testing.T, protected bool) string {
			service, categoryRepo, postRepo, themeRepo, workspaceRepo, listRepo, _, _ := setupBlogServiceTest(t)
			ctx := context.WithValue(context.Background(), domain.WorkspaceIDKey, workspaceID)
			workspaceRepo.EXPECT().GetByID(gomock.Any(), workspaceID).Return(workspace(protected), nil)
			themeRepo.EXPECT().GetPublishedTheme(gomock.Any()).Return(theme, nil)
			listRepo.EXPECT().GetLists(gomock.Any(), workspaceID).Return(nil, nil).AnyTimes()
			postRepo.EXPECT().ListPosts(gomock.Any(), gomock.Any()).Return(&domain.BlogPostListResponse{}, nil).AnyTimes()
			categoryRepo.EXPECT().ListCategories(gomock.Any()).Return([]*domain.BlogCategory{category}, nil).AnyTimes()
			categoryRepo.EXPECT().GetCategoriesByIDs(gomock.Any(), gomock.Any()).Return(nil, nil).AnyTimes()
			html, err := service.RenderHomePage(ctx, workspaceID, 1, nil)
			require.NoError(t, err)
			return html
		},
		"category": func(t *testing.T, protected bool) string {
			service, categoryRepo, postRepo, themeRepo, workspaceRepo, listRepo, _, _ := setupBlogServiceTest(t)
			ctx := context.WithValue(context.Background(), domain.WorkspaceIDKey, workspaceID)
			workspaceRepo.EXPECT().GetByID(gomock.Any(), workspaceID).Return(workspace(protected), nil)
			themeRepo.EXPECT().GetPublishedTheme(gomock.Any()).Return(theme, nil)
			categoryRepo.EXPECT().GetCategoryBySlug(gomock.Any(), "tech").Return(category, nil)
			listRepo.EXPECT().GetLists(gomock.Any(), workspaceID).Return(nil, nil).AnyTimes()
			postRepo.EXPECT().ListPosts(gomock.Any(), gomock.Any()).Return(&domain.BlogPostListResponse{}, nil).AnyTimes()
			categoryRepo.EXPECT().ListCategories(gomock.Any()).Return([]*domain.BlogCategory{category}, nil).AnyTimes()
			html, err := service.RenderCategoryPage(ctx, workspaceID, "tech", 1, nil)
			require.NoError(t, err)
			return html
		},
		"post": func(t *testing.T, protected bool) string {
			service, categoryRepo, postRepo, themeRepo, workspaceRepo, listRepo, templateRepo, _ := setupBlogServiceTest(t)
			ctx := context.WithValue(context.Background(), domain.WorkspaceIDKey, workspaceID)
			workspaceRepo.EXPECT().GetByID(gomock.Any(), workspaceID).Return(workspace(protected), nil)
			themeRepo.EXPECT().GetPublishedTheme(gomock.Any()).Return(theme, nil)
			postRepo.EXPECT().GetPostByCategoryAndSlug(gomock.Any(), "tech", "hello").Return(post, nil)
			templateRepo.EXPECT().GetTemplateByID(gomock.Any(), workspaceID, "tpl-1", int64(1)).
				Return(&domain.Template{ID: "tpl-1", Version: 1, Web: &domain.WebTemplate{HTML: "<p>Body</p>"}}, nil)
			categoryRepo.EXPECT().GetCategory(gomock.Any(), "cat-1").Return(category, nil).AnyTimes()
			listRepo.EXPECT().GetLists(gomock.Any(), workspaceID).Return(nil, nil).AnyTimes()
			categoryRepo.EXPECT().ListCategories(gomock.Any()).Return([]*domain.BlogCategory{category}, nil).AnyTimes()
			html, err := service.RenderPostPage(ctx, workspaceID, "tech", "hello", nil)
			require.NoError(t, err)
			return html
		},
	}

	for name, render := range pages {
		t.Run(name, func(t *testing.T) {
			off := render(t, false)
			assert.NotContains(t, off, "subscribe-protection.js", "an unprotected page carries no script")

			on := render(t, true)
			assert.Equal(t, liquid.InjectSubscribeProtectionScript(off, workspaceID, "0x4AAA", "https://blog.example.com"), on,
				"the protected page is the same page plus the tag, with the blog origin and no trailing slash")
			assert.NotContains(t, on, "secret", "no secret key reaches the page")
		})
	}
}
