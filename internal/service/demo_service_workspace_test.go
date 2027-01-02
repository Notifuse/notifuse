package service

import (
	"context"
	"errors"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	"github.com/Notifuse/notifuse/pkg/logger"
)

// createDemoWorkspace drives the real UserService/WorkspaceService over mock
// repositories: the demo reset's first two failure modes (no root user,
// workspace creation refused) must abort with the step named, before any
// seeding happens.

func demoGraph(t *testing.T) (*DemoService, *mocks.MockUserRepository, *mocks.MockWorkspaceRepository, *mocks.MockAuthService) {
	t.Helper()
	ctrl := gomock.NewController(t)
	log := logger.NewLoggerWithLevel("disabled")

	userRepo := mocks.NewMockUserRepository(ctrl)
	userService, err := NewUserService(UserServiceConfig{Repository: userRepo, Logger: log})
	require.NoError(t, err)

	workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	authService := mocks.NewMockAuthService(ctrl)
	authService.EXPECT().RequireCompliantRootSession(gomock.Any()).Return(nil).AnyTimes()
	cfg := &config.Config{RootEmail: "root@example.com"}
	userServiceIface := mocks.NewMockUserServiceInterface(ctrl)
	contactService := mocks.NewMockContactService(ctrl)
	workspaceService := NewWorkspaceService(
		workspaceRepo, nil, nil, log, userServiceIface, authService, nil, cfg,
		contactService, nil, nil, nil, nil, "", nil, nil, nil, nil,
		WorkspaceInvitationAuth{},
	)

	// The fixtures marker is not what these tests are about; it is covered in
	// demo_service_seed_fixtures_test.go.
	settingRepo := mocks.NewMockSettingRepository(ctrl)
	settingRepo.EXPECT().Get(gomock.Any(), gomock.Any()).
		Return(nil, &domain.ErrSettingNotFound{Key: demoFixturesSettingKey}).AnyTimes()
	settingRepo.EXPECT().Set(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil).AnyTimes()
	settingRepo.EXPECT().Delete(gomock.Any(), gomock.Any()).Return(nil).AnyTimes()

	svc := &DemoService{
		logger:           log,
		config:           cfg,
		userService:      userService,
		workspaceService: workspaceService,
		settingRepo:      settingRepo,
	}
	return svc, userRepo, workspaceRepo, authService
}

func TestDemoService_CreateDemoWorkspace_RootUserMissing(t *testing.T) {
	svc, userRepo, _, _ := demoGraph(t)
	sentinel := errors.New("no such user")
	userRepo.EXPECT().GetUserByEmail(gomock.Any(), "root@example.com").Return(nil, sentinel).Times(1)

	err := svc.createDemoWorkspace(context.Background())
	require.ErrorContains(t, err, "failed to get root user with email 'root@example.com':")
	assert.ErrorIs(t, err, sentinel)
}

func TestDemoService_CreateDemoWorkspace_CreateRefused(t *testing.T) {
	svc, userRepo, _, authService := demoGraph(t)
	// An API-key root user skips the session dance in rootContext.
	userRepo.EXPECT().GetUserByEmail(gomock.Any(), "root@example.com").
		Return(&domain.User{ID: "root-1", Email: "root@example.com", Type: domain.UserTypeAPIKey}, nil).Times(1)
	sentinel := errors.New("no authenticated user")
	authService.EXPECT().AuthenticateUserFromContext(gomock.Any()).Return(nil, sentinel).Times(1)

	err := svc.createDemoWorkspace(context.Background())
	require.ErrorContains(t, err, "failed to create demo workspace:")
	assert.ErrorIs(t, err, sentinel)
}

func TestDemoService_CreateDemoSMTPIntegrations_AuthFailure(t *testing.T) {
	svc, _, _, authService := demoGraph(t)
	sentinel := errors.New("session expired")
	authService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), "ws-1").
		Return(context.Background(), nil, nil, sentinel).Times(1)

	err := svc.createDemoSMTPIntegrations(context.Background(), "ws-1")
	require.ErrorContains(t, err, "failed to create SMTP integration:")
	require.ErrorContains(t, err, "failed to authenticate user:")
	assert.ErrorIs(t, err, sentinel)
}

func TestDemoService_CreateDemoWorkspace_CreateFails(t *testing.T) {
	svc, userRepo, workspaceRepo, authService := demoGraph(t)
	root := &domain.User{ID: "root-1", Email: "root@example.com", Type: domain.UserTypeAPIKey}
	userRepo.EXPECT().GetUserByEmail(gomock.Any(), "root@example.com").Return(root, nil).Times(1)
	authService.EXPECT().AuthenticateUserFromContext(gomock.Any()).Return(root, nil).Times(1)
	workspaceRepo.EXPECT().GetByID(gomock.Any(), "demo").
		Return(nil, errors.New("not found")).Times(1)
	sentinel := errors.New("insert failed")
	workspaceRepo.EXPECT().Create(gomock.Any(), gomock.Any()).Return(sentinel).Times(1)

	err := svc.createDemoWorkspace(context.Background())
	require.ErrorContains(t, err, "failed to create demo workspace:")
	assert.ErrorIs(t, err, sentinel)
}

func TestDemoService_CreateDemoWorkspace_AlreadyExists(t *testing.T) {
	svc, userRepo, workspaceRepo, authService := demoGraph(t)
	root := &domain.User{ID: "root-1", Email: "root@example.com", Type: domain.UserTypeAPIKey}
	userRepo.EXPECT().GetUserByEmail(gomock.Any(), "root@example.com").Return(root, nil).Times(1)
	authService.EXPECT().AuthenticateUserFromContext(gomock.Any()).Return(root, nil).Times(1)
	workspaceRepo.EXPECT().GetByID(gomock.Any(), "demo").
		Return(&domain.Workspace{ID: "demo"}, nil).Times(1)

	err := svc.createDemoWorkspace(context.Background())
	require.ErrorContains(t, err, "failed to create demo workspace:")
	require.ErrorContains(t, err, "workspace already exists")
}

func TestDemoService_CreateDemoSMTPIntegrations(t *testing.T) {
	create := func(t *testing.T, entitlements domain.EntitlementProvider, usage func(sqlmock.Sqlmock)) (*domain.Workspace, error) {
		ctx := context.Background()
		f := newBotProtectionFixture(t)
		f.auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), botProtectionWorkspaceID).
			Return(ctx, &domain.User{ID: "o"}, &domain.UserWorkspace{UserID: "o", WorkspaceID: botProtectionWorkspaceID, Role: "owner"}, nil).AnyTimes()
		f.service.entitlements = entitlements
		stored := &domain.Workspace{
			ID: botProtectionWorkspaceID, Name: "Demo",
			Settings: domain.WorkspaceSettings{Timezone: "UTC", DefaultLanguage: "en", Languages: []string{"en"}},
		}
		f.repo.EXPECT().GetByID(gomock.Any(), botProtectionWorkspaceID).DoAndReturn(func(context.Context, string) (*domain.Workspace, error) {
			read := *stored
			read.Settings.SecretKey = "0123456789abcdef"
			read.Integrations = append(domain.Integrations{}, stored.Integrations...)
			return &read, nil
		}).AnyTimes()
		f.repo.EXPECT().Update(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, workspace *domain.Workspace) error {
			stored = workspace
			return nil
		}).AnyTimes()
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		usage(mock)
		f.repo.EXPECT().GetConnection(gomock.Any(), botProtectionWorkspaceID).Return(db, nil).AnyTimes()

		svc := &DemoService{logger: logger.NewLoggerWithLevel("disabled"), workspaceService: f.service, workspaceRepo: f.repo}
		err = svc.createDemoSMTPIntegrations(ctx, botProtectionWorkspaceID)
		require.NoError(t, mock.ExpectationsWereMet())
		return stored, err
	}

	t.Run("with the licence, a capped integration and its backup send both kinds of email", func(t *testing.T) {
		workspace, err := create(t, nil, func(mock sqlmock.Sqlmock) {
			mock.ExpectExec("INSERT INTO integration_cap_buckets").WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg(), demoMainCap24h).
				WillReturnResult(sqlmock.NewResult(0, 1))
		})
		require.NoError(t, err)
		for _, role := range domain.SendRoles {
			chain := workspace.SendChain(role)
			require.Len(t, chain, 2, role)
			assert.Equal(t, demoMainIntegrationName, chain[0].Name)
			assert.Equal(t, domain.IntegrationSending{Cap24h: demoMainCap24h, CapMonth: demoMainCapMonth}, chain[0].SendingSettings())
			assert.Equal(t, demoBackupIntegrationName, chain[1].Name)
			assert.Equal(t, domain.IntegrationSending{Cap24h: demoBackupCap24h, CapMonth: demoBackupCapMonth}, chain[1].SendingSettings())
		}
	})

	t.Run("without it, one integration sends them, without a cap", func(t *testing.T) {
		workspace, err := create(t, &switchableEntitlements{grant: domain.CommunityEntitlements()}, func(sqlmock.Sqlmock) {})
		require.NoError(t, err)
		require.Len(t, workspace.Integrations, 1)
		for _, role := range domain.SendRoles {
			chain := workspace.SendChain(role)
			require.Len(t, chain, 1, role)
			assert.Equal(t, demoMainIntegrationName, chain[0].Name)
			assert.Equal(t, domain.IntegrationSending{}, chain[0].SendingSettings())
		}
	})

	t.Run("a usage that cannot be written is reported", func(t *testing.T) {
		sentinel := errors.New("disk full")
		_, err := create(t, nil, func(mock sqlmock.Sqlmock) {
			mock.ExpectExec("INSERT INTO integration_cap_buckets").WillReturnError(sentinel)
		})
		assert.ErrorIs(t, err, sentinel)
	})
}
