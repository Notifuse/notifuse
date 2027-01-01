package service

import (
	"context"
	"testing"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

// The header of a data feed is often a token for another system. broadcasts.get and
// broadcasts.list give its value to a caller who may write broadcasts, and only its name to one
// who may read them.
func TestBroadcastService_FeedHeaderValuesNeedWrite(t *testing.T) {
	const workspaceID = "workspace-123"
	ctx := context.Background()

	stored := func() *domain.Broadcast {
		return &domain.Broadcast{ID: "b1", WorkspaceID: workspaceID, DataFeed: &domain.DataFeedSettings{
			GlobalFeed:    &domain.GlobalFeedSettings{Enabled: true, URL: "https://feed.example.com/all", Headers: []domain.DataFeedHeader{{Name: "Authorization", Value: "Bearer global"}}},
			RecipientFeed: &domain.RecipientFeedSettings{Enabled: true, URL: "https://feed.example.com/one", Headers: []domain.DataFeedHeader{{Name: "X-Key", Value: "recipient"}}},
		}}
	}

	for name, tc := range map[string]struct {
		write             bool
		global, recipient string
	}{
		"reader": {write: false},
		"writer": {write: true, global: "Bearer global", recipient: "recipient"},
	} {
		caller := &domain.UserWorkspace{UserID: "user-123", WorkspaceID: workspaceID, Role: "member",
			Permissions: domain.UserPermissions{domain.PermissionResourceBroadcasts: {Read: true, Write: tc.write}}}
		check := func(t *testing.T, got *domain.Broadcast) {
			assert.Equal(t, []domain.DataFeedHeader{{Name: "Authorization", Value: tc.global}}, got.DataFeed.GlobalFeed.Headers)
			assert.Equal(t, []domain.DataFeedHeader{{Name: "X-Key", Value: tc.recipient}}, got.DataFeed.RecipientFeed.Headers)
			assert.Equal(t, "https://feed.example.com/all", got.DataFeed.GlobalFeed.URL)
		}

		t.Run(name+" on get", func(t *testing.T) {
			d := setupBroadcastSvc(t)
			d.authService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(ctx, &domain.User{}, caller, nil)
			d.repo.EXPECT().GetBroadcast(gomock.Any(), workspaceID, "b1").Return(stored(), nil)

			got, err := d.svc.GetBroadcast(ctx, workspaceID, "b1", domain.GetBroadcastOptions{})
			require.NoError(t, err)
			check(t, got)
		})

		t.Run(name+" on list", func(t *testing.T) {
			d := setupBroadcastSvc(t)
			d.authService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).Return(ctx, &domain.User{}, caller, nil)
			withoutFeed := &domain.Broadcast{ID: "b2", WorkspaceID: workspaceID}
			d.repo.EXPECT().ListBroadcasts(gomock.Any(), gomock.Any()).Return(&domain.BroadcastListResponse{Broadcasts: []*domain.Broadcast{stored(), withoutFeed}, TotalCount: 2}, nil)

			got, err := d.svc.ListBroadcasts(ctx, domain.ListBroadcastsParams{WorkspaceID: workspaceID})
			require.NoError(t, err)
			require.Len(t, got.Broadcasts, 2)
			check(t, got.Broadcasts[0])
			assert.Nil(t, got.Broadcasts[1].DataFeed)
		})
	}
}
