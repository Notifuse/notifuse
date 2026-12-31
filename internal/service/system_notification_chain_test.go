package service

import (
	"context"
	"errors"
	"testing"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	"github.com/Notifuse/notifuse/pkg/logger"
	pkgmocks "github.com/Notifuse/notifuse/pkg/mocks"
)

// Requirements: SEND-043.
func TestOwnersAreToldThatAChainIsDown(t *testing.T) {
	member := func(role, email, language string) *domain.UserWorkspaceWithEmail {
		return &domain.UserWorkspaceWithEmail{UserWorkspace: domain.UserWorkspace{Role: role}, Email: email, Language: language}
	}
	ada, bob := member("owner", "ada@example.com", "fr"), member("owner", "bob@example.com", "en")
	refused := errors.New("refused")
	tests := []struct {
		name    string
		members []*domain.UserWorkspaceWithEmail
		answers map[string]error
		fails   bool
	}{
		{"both", []*domain.UserWorkspaceWithEmail{ada, bob, member("member", "eve@example.com", "en")}, map[string]error{"ada@example.com": nil, "bob@example.com": nil}, false},
		{"one is enough", []*domain.UserWorkspaceWithEmail{ada, bob}, map[string]error{"ada@example.com": nil, "bob@example.com": refused}, false},
		{"none", []*domain.UserWorkspaceWithEmail{ada, bob}, map[string]error{"ada@example.com": refused, "bob@example.com": refused}, true},
		{"no owner", []*domain.UserWorkspaceWithEmail{member("member", "eve@example.com", "en")}, nil, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			workspaces, mailer := mocks.NewMockWorkspaceRepository(ctrl), pkgmocks.NewMockMailer(ctrl)
			workspaces.EXPECT().GetByID(gomock.Any(), "ws").Return(&domain.Workspace{ID: "ws", Name: "Acme"}, nil)
			workspaces.EXPECT().GetWorkspaceUsersWithEmail(gomock.Any(), "ws").Return(tt.members, nil)
			for _, owner := range tt.members {
				if answer, told := tt.answers[owner.Email]; told {
					mailer.EXPECT().SendChainDown(owner.Email, "Acme", true, owner.Language).Return(answer)
				}
			}
			service := NewSystemNotificationService(workspaces, mocks.NewMockBroadcastRepository(ctrl), mailer, logger.NewLoggerWithLevel("disabled"))
			assert.Equal(t, tt.fails, service.ChainDown(context.Background(), "ws", domain.SendRoleMarketing) != nil)
		})
	}

	t.Run("no time left", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		workspaces := mocks.NewMockWorkspaceRepository(ctrl)
		workspaces.EXPECT().GetByID(gomock.Any(), "ws").Return(&domain.Workspace{ID: "ws"}, nil)
		workspaces.EXPECT().GetWorkspaceUsersWithEmail(gomock.Any(), "ws").Return([]*domain.UserWorkspaceWithEmail{ada}, nil)
		service := NewSystemNotificationService(workspaces, mocks.NewMockBroadcastRepository(ctrl), pkgmocks.NewMockMailer(ctrl), logger.NewLoggerWithLevel("disabled"))
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		assert.ErrorIs(t, service.ChainDown(ctx, "ws", domain.SendRoleTransactional), context.Canceled)
	})
}
