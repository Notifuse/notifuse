package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	"github.com/Notifuse/notifuse/pkg/cache"
	"github.com/Notifuse/notifuse/pkg/logger"
	pkgmocks "github.com/Notifuse/notifuse/pkg/mocks"
)

// Full ResetDemo over the real service graph (real UserService,
// WorkspaceService, TemplateService, ListService, WebhookSubscriptionService
// on mock repositories): the old workspace is wiped, the demo workspace is
// created and marked as the fixtures workspace, its SMTP integration is wired as
// both email providers, and a sample-data failure (lists) fails the reset
// instead of being reported as a success.

func TestDemoService_ResetDemo_FullGraph(t *testing.T) {
	t.Run("sample-data failure fails the reset", func(t *testing.T) {
		stored, markerSetBeforeSampleData, err := runResetFullGraph(t)

		require.Error(t, err, "a half-built demo must not be reported as a success")
		assert.ErrorContains(t, err, "failed to add sample data to the demo workspace")
		assert.ErrorContains(t, err, "lists table unavailable")

		require.NotNil(t, stored, "the demo workspace was created")
		assert.Equal(t, "demo", stored.ID)
		assert.True(t, markerSetBeforeSampleData,
			"marked before the sample data, so the next seed may replace the half-built workspace")
		require.Len(t, stored.Integrations, 2, "the SMTP integration and its backup were added")
		assert.Equal(t, stored.Integrations[0].ID, stored.Settings.TransactionalEmailProviderID,
			"the demo integration sends transactional mail")
		assert.Equal(t, stored.Integrations[0].ID, stored.Settings.MarketingEmailProviderID,
			"and marketing mail")
	})
}

// runResetFullGraph runs ResetDemo. It returns the stored demo workspace and
// whether the final marker was written before the first sample-data write (a
// template).
func runResetFullGraph(t *testing.T) (*domain.Workspace, bool, error) {
	t.Helper()
	ctrl := gomock.NewController(t)
	log := logger.NewLoggerWithLevel("disabled")
	ctx := context.Background()
	cfg := &config.Config{RootEmail: "root@example.com"}
	root := &domain.User{ID: "root-1", Email: "root@example.com", Name: "Root", Type: domain.UserTypeAPIKey}
	owner := &domain.UserWorkspace{UserID: "root-1", WorkspaceID: "demo", Role: "owner"}

	// --- user service (real, over a mock user repo) ---
	userRepo := mocks.NewMockUserRepository(ctrl)
	userRepo.EXPECT().GetUserByEmail(gomock.Any(), "root@example.com").Return(root, nil).Times(1)
	userService, err := NewUserService(UserServiceConfig{Repository: userRepo, Logger: log})
	require.NoError(t, err)

	// --- auth (shared by every real service below) ---
	authService := mocks.NewMockAuthService(ctrl)
	authService.EXPECT().RequireCompliantRootSession(gomock.Any()).Return(nil).AnyTimes()
	authService.EXPECT().AuthenticateUserFromContext(gomock.Any()).Return(root, nil).Times(1)
	authService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), gomock.Any()).
		Return(ctx, root, owner, nil).AnyTimes()

	// --- workspace repository (stateful: serves back what Create stored) ---
	workspaceRepo := newWorkspaceRepo(ctrl)
	var stored *domain.Workspace
	workspaceRepo.EXPECT().List(gomock.Any()).
		Return([]*domain.Workspace{{ID: "oldws"}}, nil).Times(1)
	workspaceRepo.EXPECT().Delete(gomock.Any(), "oldws").Return(nil).Times(1)
	workspaceRepo.EXPECT().GetByID(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, _ string) (*domain.Workspace, error) {
			if stored == nil {
				return nil, errors.New("not found")
			}
			return stored, nil
		}).AnyTimes()
	workspaceRepo.EXPECT().Create(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, ws *domain.Workspace) error {
			stored = ws
			return nil
		}).Times(1)
	workspaceRepo.EXPECT().AddUserToWorkspace(gomock.Any(), gomock.Any()).Return(nil).Times(1)
	workspaceRepo.EXPECT().Update(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, ws *domain.Workspace) error {
			stored = ws
			return nil
		}).AnyTimes()
	// What the demo's email integrations sent cannot be written: the reset goes on without it.
	workspaceRepo.EXPECT().GetConnection(gomock.Any(), "demo").Return(nil, errors.New("connection refused")).Times(1)

	// --- system settings: the fixtures marker ---
	settingRepo := mocks.NewMockSettingRepository(ctrl)
	markerSet := false
	readMarker := settingRepo.EXPECT().Get(gomock.Any(), demoFixturesSettingKey).
		Return(nil, &domain.ErrSettingNotFound{Key: demoFixturesSettingKey}).Times(1)
	pendingMarker := settingRepo.EXPECT().Set(gomock.Any(), demoFixturesSettingKey, gomock.Any()).
		DoAndReturn(func(_ context.Context, _, _ string) error {
			assert.Nil(t, stored, "the pending marker goes in before the workspace row")
			return nil
		}).Times(1)
	finalMarker := settingRepo.EXPECT().Set(gomock.Any(), demoFixturesSettingKey, gomock.Any()).
		DoAndReturn(func(_ context.Context, _, value string) error {
			// The marker is the stored workspace's creation time, as SeedFixtures reads it back.
			if assert.NotNil(t, stored) {
				assert.Equal(t, demoFixturesMarkerTime(stored.CreatedAt).Format(time.RFC3339Nano), value)
			}
			markerSet = true
			return nil
		}).Times(1)
	gomock.InOrder(readMarker, pendingMarker, finalMarker)

	// --- task repository: permanent tasks already exist and are healthy ---
	taskRepo := mocks.NewMockTaskRepository(ctrl)
	taskRepo.EXPECT().DeleteAll(gomock.Any(), "oldws").Return(nil).Times(1)
	past := time.Now().Add(-time.Hour)
	taskRepo.EXPECT().List(gomock.Any(), gomock.Any(), gomock.Any()).
		Return([]*domain.Task{{Status: domain.TaskStatusPending, NextRunAfter: &past}}, 1, nil).AnyTimes()
	taskRepo.EXPECT().Update(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil).AnyTimes()
	taskRepo.EXPECT().Create(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil).AnyTimes()
	taskRepo.EXPECT().RestorePermanentTasks(gomock.Any(), "demo").Return(domain.PermanentTaskRestore{Created: 2}, nil).Times(1)

	// --- workspace service (real) ---
	userServiceIface := mocks.NewMockUserServiceInterface(ctrl)
	userServiceIface.EXPECT().GetUserByID(gomock.Any(), "root-1").Return(root, nil).Times(1)
	ownerContact := mocks.NewMockContactService(ctrl)
	ownerContact.EXPECT().UpsertContact(gomock.Any(), "demo", gomock.Any()).
		Return(domain.UpsertContactOperation{Action: domain.UpsertContactOperationCreate}).Times(1)
	wsListService := mocks.NewMockListService(ctrl)
	wsListService.EXPECT().CreateList(gomock.Any(), "demo", gomock.Any()).Return(nil).Times(1)
	wsListService.EXPECT().SubscribeToLists(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil).Times(1)

	workspaceService := NewWorkspaceService(
		workspaceRepo,
		mocks.NewMockUserRepository(ctrl),
		taskRepo,
		log,
		userServiceIface,
		authService,
		pkgmocks.NewMockMailer(ctrl),
		cfg,
		ownerContact,
		wsListService,
		mocks.NewMockContactListService(ctrl),
		mocks.NewMockTemplateService(ctrl),
		mocks.NewMockWebhookRegistrationService(ctrl),
		"secret_key",
		&SupabaseService{},
		&DNSVerificationService{},
		&BlogService{},
		nil,
		WorkspaceInvitationAuth{},
	)

	// --- template service (real): sample templates are created ---
	templateRepo := mocks.NewMockTemplateRepository(ctrl)
	markerSetBeforeSampleData := false
	firstTemplate := true
	templateRepo.EXPECT().CreateTemplate(gomock.Any(), "demo", gomock.Any()).
		DoAndReturn(func(_ context.Context, _ string, _ *domain.Template) error {
			if firstTemplate {
				markerSetBeforeSampleData = markerSet
				firstTemplate = false
			}
			return nil
		}).AnyTimes()
	templateService := NewTemplateService(templateRepo, workspaceRepo, authService, log, "", nil)

	// --- list service (real): the newsletter list creation fails, which
	// aborts addSampleData and, with it, the reset. ---
	listRepo := mocks.NewMockListRepository(ctrl)
	listRepo.EXPECT().CreateList(gomock.Any(), "demo", gomock.Any()).
		Return(errors.New("lists table unavailable")).Times(1)
	listService := NewListService(
		listRepo, workspaceRepo,
		mocks.NewMockContactListRepository(ctrl),
		mocks.NewMockContactRepository(ctrl),
		mocks.NewMockMessageHistoryRepository(ctrl),
		authService, log, "", cache.NewInMemoryCache(time.Hour),
	)

	svc := &DemoService{
		logger:           log,
		config:           cfg,
		workspaceService: workspaceService,
		userService:      userService,
		templateService:  templateService,
		listService:      listService,
		workspaceRepo:    workspaceRepo,
		taskRepo:         taskRepo,
		authService:      authService,
		settingRepo:      settingRepo,
	}

	err = svc.ResetDemo(ctx)
	return stored, markerSetBeforeSampleData, err
}
