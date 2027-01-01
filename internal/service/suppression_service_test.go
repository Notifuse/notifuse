package service

import (
	"context"
	"errors"
	"testing"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
)

func newSuppressionServiceFor(t *testing.T, permissions domain.UserPermissions) (*SuppressionService, *mocks.MockSuppressionStore) {
	ctrl := gomock.NewController(t)
	auth, store := mocks.NewMockAuthService(ctrl), mocks.NewMockSuppressionStore(ctrl)
	auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), "ws1").DoAndReturn(func(ctx context.Context, _ string) (context.Context, *domain.User, *domain.UserWorkspace, error) {
		return ctx, &domain.User{ID: "owner"}, &domain.UserWorkspace{UserID: "owner", WorkspaceID: "ws1", Role: "member", Permissions: permissions}, nil
	}).AnyTimes()
	return NewSuppressionService(store, auth), store
}

func TestSuppressionsNeedThePermissionOnContacts(t *testing.T) {
	ctx, address := context.Background(), domain.SuppressionsRequest{WorkspaceID: "ws1", Email: "Ada@example.com"}
	lift := domain.LiftSuppressionRequest{SuppressionsRequest: address, Cause: domain.SuppressionCauseComplaint}
	var denied *domain.PermissionError

	reader, store := newSuppressionServiceFor(t, domain.UserPermissions{domain.PermissionResourceContacts: {Read: true}})
	found := []domain.Suppression{{Cause: domain.SuppressionCauseComplaint, Active: true}}
	store.EXPECT().ListSuppressions(gomock.Any(), "ws1", "ada@example.com").Return(found, nil)
	suppressions, err := reader.GetSuppressions(ctx, address)
	require.NoError(t, err)
	assert.Equal(t, found, suppressions)
	_, err = reader.LiftSuppression(ctx, lift)
	require.ErrorAs(t, err, &denied)
	assert.Equal(t, domain.PermissionTypeWrite, denied.Permission)

	writer, store := newSuppressionServiceFor(t, domain.UserPermissions{domain.PermissionResourceContacts: {Write: true}})
	_, err = writer.GetSuppressions(ctx, address)
	require.ErrorAs(t, err, &denied)
	assert.Equal(t, domain.PermissionTypeRead, denied.Permission)
	store.EXPECT().LiftSuppression(gomock.Any(), "ws1", "ada@example.com", domain.SuppressionCauseComplaint, "owner").Return(true, nil)
	lifted, err := writer.LiftSuppression(ctx, lift)
	require.NoError(t, err)
	assert.True(t, lifted)
}

func TestSuppressionsReportWhatWentWrong(t *testing.T) {
	ctx := context.Background()
	service, store := newSuppressionServiceFor(t, domain.UserPermissions{domain.PermissionResourceContacts: {Read: true, Write: true}})
	address := domain.SuppressionsRequest{WorkspaceID: "ws1", Email: "ada@example.com"}
	down := errors.New("connection refused")

	store.EXPECT().ListSuppressions(gomock.Any(), "ws1", "ada@example.com").Return(nil, down)
	_, err := service.GetSuppressions(ctx, address)
	assert.ErrorIs(t, err, down)
	store.EXPECT().LiftSuppression(gomock.Any(), "ws1", "ada@example.com", domain.SuppressionCauseHardBounce, "owner").Return(false, down)
	_, err = service.LiftSuppression(ctx, domain.LiftSuppressionRequest{SuppressionsRequest: address, Cause: domain.SuppressionCauseHardBounce})
	assert.ErrorIs(t, err, down)

	_, err = service.GetSuppressions(ctx, domain.SuppressionsRequest{WorkspaceID: "ws1"})
	assert.ErrorContains(t, err, "email is required")
	_, err = service.LiftSuppression(ctx, domain.LiftSuppressionRequest{SuppressionsRequest: address})
	assert.ErrorContains(t, err, "cause must be one of")
}
