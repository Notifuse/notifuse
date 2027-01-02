package service

import (
	"context"

	"github.com/golang/mock/gomock"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
)

// newWorkspaceRepo returns a mocked repository whose Change reads with GetByID and writes with Update, so
// that a test expects what is read and what is written.
func newWorkspaceRepo(ctrl *gomock.Controller) *mocks.MockWorkspaceRepository {
	repo := mocks.NewMockWorkspaceRepository(ctrl)
	repo.EXPECT().Change(gomock.Any(), gomock.Any(), gomock.Any()).DoAndReturn(
		func(ctx context.Context, id string, change func(*domain.Workspace) error) (*domain.Workspace, error) {
			workspace, err := repo.GetByID(ctx, id)
			if err != nil {
				return nil, err
			}
			if err := change(workspace); err != nil {
				return nil, err
			}
			if err := repo.Update(ctx, workspace); err != nil {
				return nil, err
			}
			return workspace, nil
		}).AnyTimes()
	return repo
}
