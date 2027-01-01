package service

import (
	"context"
	"testing"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// assertContactsReadRequired checks that err refuses for want of read access to contacts.
func assertContactsReadRequired(t *testing.T, err error) {
	t.Helper()
	var permErr *domain.PermissionError
	require.ErrorAs(t, err, &permErr)
	assert.Equal(t, domain.PermissionResourceContacts, permErr.Resource)
	assert.Equal(t, domain.PermissionTypeRead, permErr.Permission)
}

// Without read access to contacts, naming a contact is refused before anything is read: the mocks
// expect no lookup and no fetch, so a known and an unknown address get the same answer.
func TestBroadcastService_TestRecipientFeed_NamingAContactNeedsContactsRead(t *testing.T) {
	for name, req := range map[string]*domain.TestRecipientFeedRequest{
		"by email": {ContactEmail: "john@example.com"},
		"by id":    {ContactID: "0f8fad5b-d9cb-469f-a165-70867728950e"},
	} {
		t.Run(name, func(t *testing.T) {
			d := setupBroadcastSvc(t)
			defer d.ctrl.Finish()
			ctx := context.Background()
			req.WorkspaceID, req.BroadcastID, req.URL = "w1", "b1", "https://example.com/feed"
			authOK(d.authService, ctx, "w1")

			resp, err := d.svc.TestRecipientFeed(ctx, req)
			assert.Nil(t, resp)
			assertContactsReadRequired(t, err)
		})
	}
}

func recipientFeed(enabled bool, url string) *domain.DataFeedSettings {
	return &domain.DataFeedSettings{RecipientFeed: &domain.RecipientFeedSettings{Enabled: enabled, URL: url, Headers: []domain.DataFeedHeader{}}}
}

func TestBroadcastService_CreateBroadcast_RecipientFeedNeedsContactsRead(t *testing.T) {
	const url = "https://example.com/feed"
	broadcastsOnly := domain.UserPermissions{domain.PermissionResourceBroadcasts: {Read: true, Write: true}}
	tests := []struct {
		name    string
		perms   domain.UserPermissions
		feed    *domain.DataFeedSettings
		refused bool
	}{
		{"feed on, without contacts read", broadcastsOnly, recipientFeed(true, url), true},
		{"feed on, with contacts read", broadcastsWriteContactsRead, recipientFeed(true, url), false},
		{"feed off, without contacts read", broadcastsOnly, recipientFeed(false, ""), false},
		{"no feed, without contacts read", broadcastsOnly, nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := setupBroadcastSvc(t)
			defer d.ctrl.Finish()
			ctx := context.Background()
			authAs(d.authService, ctx, "w1", "member", tt.perms)
			if !tt.refused {
				d.repo.EXPECT().CreateBroadcast(ctx, gomock.Any()).Return(nil)
			}
			_, err := d.svc.CreateBroadcast(ctx, &domain.CreateBroadcastRequest{
				WorkspaceID: "w1", Name: "Campaign", Audience: domain.AudienceSettings{List: "list1"}, DataFeed: tt.feed,
			})
			if tt.refused {
				assertContactsReadRequired(t, err)
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestBroadcastService_UpdateBroadcast_RecipientFeedNeedsContactsRead(t *testing.T) {
	const url, other = "https://example.com/feed", "https://other.example.com/feed"
	tests := []struct {
		name    string
		stored  *domain.DataFeedSettings
		sent    *domain.DataFeedSettings
		refused bool
	}{
		{"turned on, no feed stored", nil, recipientFeed(true, url), true},
		{"turned on, stored off with the same URL", recipientFeed(false, url), recipientFeed(true, url), true},
		{"URL changed", recipientFeed(true, url), recipientFeed(true, other), true},
		{"sent back as it was", recipientFeed(true, url), recipientFeed(true, url), false},
		{"left out of the request", recipientFeed(true, url), nil, false},
		{"turned off", recipientFeed(true, url), recipientFeed(false, url), false},
	}
	for _, tt := range tests {
		for _, canReadContacts := range []bool{false, true} {
			name := tt.name + ", without contacts read"
			perms := domain.UserPermissions{domain.PermissionResourceBroadcasts: {Read: true, Write: true}}
			if canReadContacts {
				name, perms = tt.name+", with contacts read", broadcastsWriteContactsRead
			}
			t.Run(name, func(t *testing.T) {
				d := setupBroadcastSvc(t)
				defer d.ctrl.Finish()
				ctx := context.Background()
				authAs(d.authService, ctx, "w1", "member", perms)
				stored := testBroadcast("w1", "b1")
				stored.DataFeed = tt.stored
				refused := tt.refused && !canReadContacts
				d.engine.EXPECT().Edit(gomock.Any(), "w1", "b1", gomock.Any()).DoAndReturn(func(_ context.Context, _, _ string, edit domain.BroadcastEdit) error {
					if edit.Allow == nil {
						return nil
					}
					before := domain.BroadcastSettings{DataFeed: stored.DataFeed}
					return edit.Allow(before, edit.Apply(before))
				})
				if !refused {
					d.repo.EXPECT().GetBroadcast(gomock.Any(), "w1", "b1").Return(stored, nil)
				}
				_, err := d.svc.UpdateBroadcast(ctx, &domain.UpdateBroadcastRequest{
					WorkspaceID: "w1", ID: "b1", Name: "Renamed", Audience: stored.Audience, DataFeed: tt.sent,
				})
				if refused {
					assertContactsReadRequired(t, err)
					return
				}
				require.NoError(t, err)
			})
		}
	}
}
