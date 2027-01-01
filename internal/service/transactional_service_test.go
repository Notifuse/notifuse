package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"testing"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	"github.com/Notifuse/notifuse/pkg/logger"
	pkgmocks "github.com/Notifuse/notifuse/pkg/mocks"
	"github.com/Notifuse/notifuse/pkg/notifuse_mjml"
	"github.com/golang/mock/gomock"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTransactionalNotificationService_CreateNotification(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockRepo := mocks.NewMockTransactionalNotificationRepository(ctrl)
	mockTemplateService := mocks.NewMockTemplateService(ctrl)
	mockContactService := mocks.NewMockContactService(ctrl)
	mockLogger := pkgmocks.NewMockLogger(ctrl)
	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockAuthService := mocks.NewMockAuthService(ctrl)

	// Create a stub logger that simply returns itself for chaining calls
	mockLogger.EXPECT().WithFields(gomock.Any()).Return(mockLogger).AnyTimes()
	mockLogger.EXPECT().WithField(gomock.Any(), gomock.Any()).Return(mockLogger).AnyTimes()
	mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Info(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Error(gomock.Any()).AnyTimes()

	type testCase struct {
		name           string
		input          domain.TransactionalNotificationCreateParams
		mockSetup      func()
		expectedError  bool
		expectedResult *domain.TransactionalNotification
	}

	ctx := context.Background()
	workspace := "test-workspace"
	templateID := uuid.New().String()

	tests := []testCase{
		{
			name: "Success_CreateNotification",
			input: domain.TransactionalNotificationCreateParams{
				ID:          uuid.New().String(),
				Name:        "Test Notification",
				Description: "This is a test notification",
				Channels: map[domain.TransactionalChannel]domain.ChannelTemplate{
					domain.TransactionalChannelEmail: {
						TemplateID: templateID,
					},
				},
				Metadata: map[string]interface{}{
					"key": "value",
				},
			},
			mockSetup: func() {
				// Expect auth service to authenticate the user
				mockAuthService.EXPECT().
					AuthenticateUserForWorkspace(gomock.Any(), workspace).
					Return(ctx, &domain.User{ID: "user-123"}, &domain.UserWorkspace{
						UserID:      "user-123",
						WorkspaceID: workspace,
						Role:        "member",
						Permissions: domain.UserPermissions{
							domain.PermissionResourceTransactional: {Read: true, Write: true},
						},
					}, nil)

				// Expect template service to validate the template exists
				mockTemplateService.EXPECT().
					GetTemplateByID(gomock.Any(), workspace, templateID, int64(0)).
					Return(&domain.Template{ID: templateID}, nil)

				// Expect repo to create notification
				mockRepo.EXPECT().
					Create(gomock.Any(), workspace, gomock.Any()).
					DoAndReturn(func(_ context.Context, _ string, notif *domain.TransactionalNotification) error {
						assert.Equal(t, "Test Notification", notif.Name)
						return nil
					})
			},
			expectedError: false,
			expectedResult: &domain.TransactionalNotification{
				ID:          gomock.Any().String(),
				Name:        "Test Notification",
				Description: "This is a test notification",
				Channels: map[domain.TransactionalChannel]domain.ChannelTemplate{
					domain.TransactionalChannelEmail: {
						TemplateID: templateID,
					},
				},
				Metadata: map[string]interface{}{
					"key": "value",
				},
			},
		},
		{
			name: "Error_TemplateNotFound",
			input: domain.TransactionalNotificationCreateParams{
				ID:   uuid.New().String(),
				Name: "Test Notification",
				Channels: map[domain.TransactionalChannel]domain.ChannelTemplate{
					domain.TransactionalChannelEmail: {
						TemplateID: templateID,
					},
				},
			},
			mockSetup: func() {
				// Expect auth service to authenticate the user
				mockAuthService.EXPECT().
					AuthenticateUserForWorkspace(gomock.Any(), workspace).
					Return(ctx, &domain.User{ID: "user-123"}, &domain.UserWorkspace{
						UserID:      "user-123",
						WorkspaceID: workspace,
						Role:        "member",
						Permissions: domain.UserPermissions{
							domain.PermissionResourceTransactional: {Read: true, Write: true},
						},
					}, nil)

				// Expect template service to fail finding the template
				mockTemplateService.EXPECT().
					GetTemplateByID(gomock.Any(), workspace, templateID, int64(0)).
					Return(nil, errors.New("template not found"))
			},
			expectedError:  true,
			expectedResult: nil,
		},
		{
			name: "Error_RepositoryCreateFailed",
			input: domain.TransactionalNotificationCreateParams{
				ID:   uuid.New().String(),
				Name: "Test Notification",
				Channels: map[domain.TransactionalChannel]domain.ChannelTemplate{
					domain.TransactionalChannelEmail: {
						TemplateID: templateID,
					},
				},
			},
			mockSetup: func() {
				// Expect auth service to authenticate the user
				mockAuthService.EXPECT().
					AuthenticateUserForWorkspace(gomock.Any(), workspace).
					Return(ctx, &domain.User{ID: "user-123"}, &domain.UserWorkspace{
						UserID:      "user-123",
						WorkspaceID: workspace,
						Role:        "member",
						Permissions: domain.UserPermissions{
							domain.PermissionResourceTransactional: {Read: true, Write: true},
						},
					}, nil)

				// Template exists
				mockTemplateService.EXPECT().
					GetTemplateByID(gomock.Any(), workspace, templateID, int64(0)).
					Return(&domain.Template{ID: templateID}, nil)

				// But repo create fails
				mockRepo.EXPECT().
					Create(gomock.Any(), workspace, gomock.Any()).
					Return(errors.New("repository error"))
			},
			expectedError:  true,
			expectedResult: nil,
		},
		{
			name: "Error_AuthenticationFailed",
			input: domain.TransactionalNotificationCreateParams{
				ID:   uuid.New().String(),
				Name: "Test Notification",
			},
			mockSetup: func() {
				// Auth service fails
				mockAuthService.EXPECT().
					AuthenticateUserForWorkspace(gomock.Any(), workspace).
					Return(ctx, nil, nil, errors.New("authentication failed"))
			},
			expectedError:  true,
			expectedResult: nil,
		},
		{
			name: "Error_InsufficientPermissions",
			input: domain.TransactionalNotificationCreateParams{
				ID:   uuid.New().String(),
				Name: "Test Notification",
			},
			mockSetup: func() {
				// Auth succeeds but user has no write permissions
				mockAuthService.EXPECT().
					AuthenticateUserForWorkspace(gomock.Any(), workspace).
					Return(ctx, &domain.User{ID: "user-123"}, &domain.UserWorkspace{
						UserID:      "user-123",
						WorkspaceID: workspace,
						Role:        "viewer",
						Permissions: domain.UserPermissions{
							domain.PermissionResourceTransactional: {Read: true, Write: false},
						},
					}, nil)
			},
			expectedError:  true,
			expectedResult: nil,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Set up mocks for this test case
			tc.mockSetup()

			// Create service with mocked dependencies
			service := &TransactionalNotificationService{
				transactionalRepo: mockRepo,
				templateService:   mockTemplateService,
				contactService:    mockContactService,
				emailService:      nil, // Not used in this test
				logger:            mockLogger,
				workspaceRepo:     mockWorkspaceRepo,
				apiEndpoint:       "https://api.example.com",
				authService:       mockAuthService,
			}

			// Call the method being tested
			result, err := service.CreateNotification(ctx, workspace, tc.input)

			// Check results
			if tc.expectedError {
				assert.Error(t, err)
				assert.Nil(t, result)
			} else {
				assert.NoError(t, err)
				assert.NotNil(t, result)
				assert.Equal(t, tc.input.Name, result.Name)
				assert.Equal(t, tc.input.Description, result.Description)
				assert.Equal(t, tc.input.Channels, result.Channels)
				assert.Equal(t, tc.input.Metadata, result.Metadata)
			}
		})
	}
}

func TestTransactionalNotificationService_UpdateNotification(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockRepo := mocks.NewMockTransactionalNotificationRepository(ctrl)
	mockTemplateService := mocks.NewMockTemplateService(ctrl)
	mockContactService := mocks.NewMockContactService(ctrl)
	mockLogger := pkgmocks.NewMockLogger(ctrl)
	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockAuthService := mocks.NewMockAuthService(ctrl)

	// Create a stub logger that simply returns itself for chaining calls
	mockLogger.EXPECT().WithFields(gomock.Any()).Return(mockLogger).AnyTimes()
	mockLogger.EXPECT().WithField(gomock.Any(), gomock.Any()).Return(mockLogger).AnyTimes()
	mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Info(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Error(gomock.Any()).AnyTimes()

	type testCase struct {
		name string
		id   string
		// input builds the parameters directly. Parameters assembled in Go mean
		// exactly what their fields say, so a case whose subject is a key the body
		// never carried has to set body instead and go through the decoder.
		input          domain.TransactionalNotificationUpdateParams
		body           string
		mockSetup      func()
		expectedError  bool
		expectedResult *domain.TransactionalNotification
	}

	ctx := context.Background()
	workspace := "test-workspace"
	notificationID := uuid.New().String()
	templateID := uuid.New().String()
	newTemplateID := uuid.New().String()
	integrationID := "supabase-integration"

	// UpdateNotification mutates the notification the repository hands back, so
	// every Get must return its own copy. Sharing one pointer with the assertions
	// below turns assert.Equal(existingNotification.X, notif.X) into a comparison
	// of a field with itself, which holds no matter what the service did to it.
	newExistingNotification := func() *domain.TransactionalNotification {
		return &domain.TransactionalNotification{
			ID:          notificationID,
			Name:        "Original Name",
			Description: "Original Description",
			Channels: map[domain.TransactionalChannel]domain.ChannelTemplate{
				domain.TransactionalChannelEmail: {
					TemplateID: templateID,
				},
			},
			Metadata: map[string]interface{}{
				"original": "value",
			},
		}
	}
	existingNotification := newExistingNotification()

	tests := []testCase{
		{
			name: "Success_UpdateName",
			id:   notificationID,
			input: domain.TransactionalNotificationUpdateParams{
				Name: "Updated Name",
			},
			mockSetup: func() {
				// Expect auth service to authenticate the user
				mockAuthService.EXPECT().
					AuthenticateUserForWorkspace(gomock.Any(), workspace).
					Return(ctx, &domain.User{ID: "user-123"}, &domain.UserWorkspace{
						UserID:      "user-123",
						WorkspaceID: workspace,
						Role:        "member",
						Permissions: domain.UserPermissions{
							domain.PermissionResourceTransactional: {Read: true, Write: true},
						},
					}, nil)

				// Get existing notification
				mockRepo.EXPECT().
					Get(gomock.Any(), workspace, notificationID).
					Return(newExistingNotification(), nil)

				// Update notification
				mockRepo.EXPECT().
					Update(gomock.Any(), workspace, gomock.Any()).
					DoAndReturn(func(_ context.Context, _ string, notif *domain.TransactionalNotification) error {
						assert.Equal(t, "Updated Name", notif.Name)
						assert.Equal(t, existingNotification.Description, notif.Description)
						assert.Equal(t, existingNotification.Channels, notif.Channels)
						assert.Equal(t, existingNotification.Metadata, notif.Metadata)
						return nil
					})
			},
			expectedError: false,
			expectedResult: &domain.TransactionalNotification{
				ID:          notificationID,
				Name:        "Updated Name",
				Description: "Original Description",
				Channels: map[domain.TransactionalChannel]domain.ChannelTemplate{
					domain.TransactionalChannelEmail: {
						TemplateID: templateID,
					},
				},
				Metadata: map[string]interface{}{
					"original": "value",
				},
			},
		},
		{
			name: "Success_UpdateAllFields",
			id:   notificationID,
			input: domain.TransactionalNotificationUpdateParams{
				Name:        "Completely Updated",
				Description: ptrTo("New Description"),
				Channels: map[domain.TransactionalChannel]domain.ChannelTemplate{
					domain.TransactionalChannelEmail: {
						TemplateID: newTemplateID,
					},
				},
				Metadata: map[string]interface{}{
					"new": "metadata",
				},
			},
			mockSetup: func() {
				// Expect auth service to authenticate the user
				mockAuthService.EXPECT().
					AuthenticateUserForWorkspace(gomock.Any(), workspace).
					Return(ctx, &domain.User{ID: "user-123"}, &domain.UserWorkspace{
						UserID:      "user-123",
						WorkspaceID: workspace,
						Role:        "member",
						Permissions: domain.UserPermissions{
							domain.PermissionResourceTransactional: {Read: true, Write: true},
						},
					}, nil)

				// Get existing notification
				mockRepo.EXPECT().
					Get(gomock.Any(), workspace, notificationID).
					Return(newExistingNotification(), nil)

				// Expect template service to validate the template exists
				mockTemplateService.EXPECT().
					GetTemplateByID(gomock.Any(), workspace, newTemplateID, int64(0)).
					Return(&domain.Template{ID: newTemplateID}, nil)

				// Update notification
				mockRepo.EXPECT().
					Update(gomock.Any(), workspace, gomock.Any()).
					DoAndReturn(func(_ context.Context, _ string, notif *domain.TransactionalNotification) error {
						assert.Equal(t, "Completely Updated", notif.Name)
						assert.Equal(t, "New Description", notif.Description)
						assert.Equal(t, newTemplateID, notif.Channels[domain.TransactionalChannelEmail].TemplateID)
						assert.Equal(t, "metadata", notif.Metadata["new"])
						return nil
					})
			},
			expectedError: false,
			expectedResult: &domain.TransactionalNotification{
				ID:          notificationID,
				Name:        "Completely Updated",
				Description: "New Description",
				Channels: map[domain.TransactionalChannel]domain.ChannelTemplate{
					domain.TransactionalChannelEmail: {
						TemplateID: newTemplateID,
					},
				},
				Metadata: map[string]interface{}{
					"new": "metadata",
				},
			},
		},
		{
			// The shape that took down password resets: the console submits only
			// the field it edited, and every block the client did not mention has
			// to survive untouched.
			name: "Success_AbsentBlocksKeepStoredChannelsMetadataAndTracking",
			id:   notificationID,
			// Raw JSON: a struct literal cannot express a tracking_settings key that
			// was never sent, which is exactly the shape under test.
			body: `{"name":"Password Reset"}`,
			mockSetup: func() {
				mockAuthService.EXPECT().
					AuthenticateUserForWorkspace(gomock.Any(), workspace).
					Return(ctx, &domain.User{ID: "user-123"}, &domain.UserWorkspace{
						UserID:      "user-123",
						WorkspaceID: workspace,
						Role:        "member",
						Permissions: domain.UserPermissions{
							domain.PermissionResourceTransactional: {Read: true, Write: true},
						},
					}, nil)

				mockRepo.EXPECT().
					Get(gomock.Any(), workspace, notificationID).
					Return(&domain.TransactionalNotification{
						ID:          notificationID,
						Name:        "Original Name",
						Description: "Original Description",
						Channels: map[domain.TransactionalChannel]domain.ChannelTemplate{
							domain.TransactionalChannelEmail: {
								TemplateID: templateID,
							},
						},
						Metadata: map[string]interface{}{
							"original": "value",
						},
						TrackingSettings: notifuse_mjml.TrackingSettings{
							TrackingMode: notifuse_mjml.TrackingModeDisabled,
							UTMSource:    "stored-source",
						},
					}, nil)

				// Assert against literals rather than the stored notification: the
				// service mutates that same struct in place.
				mockRepo.EXPECT().
					Update(gomock.Any(), workspace, gomock.Any()).
					DoAndReturn(func(_ context.Context, _ string, notif *domain.TransactionalNotification) error {
						assert.Equal(t, "Password Reset", notif.Name)
						assert.Equal(t, "Original Description", notif.Description)
						assert.Equal(t, domain.ChannelTemplates{
							domain.TransactionalChannelEmail: {TemplateID: templateID},
						}, notif.Channels)
						assert.Equal(t, domain.MapOfAny{"original": "value"}, notif.Metadata)
						assert.Equal(t, notifuse_mjml.TrackingSettings{
							TrackingMode: notifuse_mjml.TrackingModeDisabled,
							UTMSource:    "stored-source",
						}, notif.TrackingSettings)
						return nil
					})
			},
			expectedError: false,
			expectedResult: &domain.TransactionalNotification{
				ID:          notificationID,
				Name:        "Password Reset",
				Description: "Original Description",
				Channels: map[domain.TransactionalChannel]domain.ChannelTemplate{
					domain.TransactionalChannelEmail: {
						TemplateID: templateID,
					},
				},
				Metadata: map[string]interface{}{
					"original": "value",
				},
				TrackingSettings: notifuse_mjml.TrackingSettings{
					TrackingMode: notifuse_mjml.TrackingModeDisabled,
					UTMSource:    "stored-source",
				},
			},
		},
		{
			// The console clears a description by sending it empty: an explicit "" is an
			// instruction, while an absent key (the case above) leaves it as it is.
			name: "Success_EmptyDescriptionClearsIt",
			id:   notificationID,
			// Raw JSON, as the console sends it.
			body: `{"name":"Original Name","description":""}`,
			mockSetup: func() {
				mockAuthService.EXPECT().
					AuthenticateUserForWorkspace(gomock.Any(), workspace).
					Return(ctx, &domain.User{ID: "user-123"}, &domain.UserWorkspace{
						UserID:      "user-123",
						WorkspaceID: workspace,
						Role:        "member",
						Permissions: domain.UserPermissions{
							domain.PermissionResourceTransactional: {Read: true, Write: true},
						},
					}, nil)

				mockRepo.EXPECT().
					Get(gomock.Any(), workspace, notificationID).
					Return(newExistingNotification(), nil)

				mockRepo.EXPECT().
					Update(gomock.Any(), workspace, gomock.Any()).
					DoAndReturn(func(_ context.Context, _ string, notif *domain.TransactionalNotification) error {
						assert.Equal(t, "", notif.Description)
						assert.Equal(t, "Original Name", notif.Name)
						assert.Equal(t, domain.ChannelTemplates{
							domain.TransactionalChannelEmail: {TemplateID: templateID},
						}, notif.Channels)
						return nil
					})
			},
			expectedError: false,
			expectedResult: &domain.TransactionalNotification{
				ID:          notificationID,
				Name:        "Original Name",
				Description: "",
				Channels: map[domain.TransactionalChannel]domain.ChannelTemplate{
					domain.TransactionalChannelEmail: {
						TemplateID: templateID,
					},
				},
				Metadata: map[string]interface{}{
					"original": "value",
				},
			},
		},
		{
			name: "Success_KeepsStoredTrackingModeWhenAbsentOnRegularUpdate",
			id:   notificationID,
			input: domain.TransactionalNotificationUpdateParams{
				// Mirrors the console drawer: only UTM fields are submitted
				TrackingSettings: notifuse_mjml.TrackingSettings{
					UTMSource: "newsletter",
				},
			},
			mockSetup: func() {
				mockAuthService.EXPECT().
					AuthenticateUserForWorkspace(gomock.Any(), workspace).
					Return(ctx, &domain.User{ID: "user-123"}, &domain.UserWorkspace{
						UserID:      "user-123",
						WorkspaceID: workspace,
						Role:        "member",
						Permissions: domain.UserPermissions{
							domain.PermissionResourceTransactional: {Read: true, Write: true},
						},
					}, nil)

				// Stored notification opted out of tracking
				mockRepo.EXPECT().
					Get(gomock.Any(), workspace, notificationID).
					Return(&domain.TransactionalNotification{
						ID:   notificationID,
						Name: "Opted Out",
						TrackingSettings: notifuse_mjml.TrackingSettings{
							TrackingMode: notifuse_mjml.TrackingModeDisabled,
						},
					}, nil)

				// The stored opt-out survives the tracking settings replacement
				mockRepo.EXPECT().
					Update(gomock.Any(), workspace, gomock.Any()).
					DoAndReturn(func(_ context.Context, _ string, notif *domain.TransactionalNotification) error {
						assert.Equal(t, notifuse_mjml.TrackingModeDisabled, notif.TrackingSettings.TrackingMode)
						assert.Equal(t, "newsletter", notif.TrackingSettings.UTMSource)
						return nil
					})
			},
			expectedError: false,
			expectedResult: &domain.TransactionalNotification{
				ID:   notificationID,
				Name: "Opted Out",
				TrackingSettings: notifuse_mjml.TrackingSettings{
					TrackingMode: notifuse_mjml.TrackingModeDisabled,
					UTMSource:    "newsletter",
				},
			},
		},
		{
			name: "Success_KeepsStoredTrackingModeWhenAbsentOnIntegrationManagedUpdate",
			id:   notificationID,
			input: domain.TransactionalNotificationUpdateParams{
				Description: ptrTo("Updated Description"),
				TrackingSettings: notifuse_mjml.TrackingSettings{
					UTMSource: "newsletter",
				},
			},
			mockSetup: func() {
				mockAuthService.EXPECT().
					AuthenticateUserForWorkspace(gomock.Any(), workspace).
					Return(ctx, &domain.User{ID: "user-123"}, &domain.UserWorkspace{
						UserID:      "user-123",
						WorkspaceID: workspace,
						Role:        "member",
						Permissions: domain.UserPermissions{
							domain.PermissionResourceTransactional: {Read: true, Write: true},
						},
					}, nil)

				// Integration-managed notification (e.g. Supabase auth email) with the opt-out set
				mockRepo.EXPECT().
					Get(gomock.Any(), workspace, notificationID).
					Return(&domain.TransactionalNotification{
						ID:            notificationID,
						Name:          "Magic Link",
						IntegrationID: &integrationID,
						TrackingSettings: notifuse_mjml.TrackingSettings{
							TrackingMode: notifuse_mjml.TrackingModeDisabled,
						},
					}, nil)

				mockRepo.EXPECT().
					Update(gomock.Any(), workspace, gomock.Any()).
					DoAndReturn(func(_ context.Context, _ string, notif *domain.TransactionalNotification) error {
						assert.Equal(t, notifuse_mjml.TrackingModeDisabled, notif.TrackingSettings.TrackingMode)
						assert.Equal(t, "newsletter", notif.TrackingSettings.UTMSource)
						assert.Equal(t, "Updated Description", notif.Description)
						return nil
					})
			},
			expectedError: false,
			expectedResult: &domain.TransactionalNotification{
				ID:            notificationID,
				Name:          "Magic Link",
				Description:   "Updated Description",
				IntegrationID: &integrationID,
				TrackingSettings: notifuse_mjml.TrackingSettings{
					TrackingMode: notifuse_mjml.TrackingModeDisabled,
					UTMSource:    "newsletter",
				},
			},
		},
		{
			name: "Success_ExplicitInheritResetsStoredOptOut",
			id:   notificationID,
			input: domain.TransactionalNotificationUpdateParams{
				TrackingSettings: notifuse_mjml.TrackingSettings{
					TrackingMode: notifuse_mjml.TrackingModeInherit,
					UTMSource:    "newsletter",
				},
			},
			mockSetup: func() {
				mockAuthService.EXPECT().
					AuthenticateUserForWorkspace(gomock.Any(), workspace).
					Return(ctx, &domain.User{ID: "user-123"}, &domain.UserWorkspace{
						UserID:      "user-123",
						WorkspaceID: workspace,
						Role:        "member",
						Permissions: domain.UserPermissions{
							domain.PermissionResourceTransactional: {Read: true, Write: true},
						},
					}, nil)

				mockRepo.EXPECT().
					Get(gomock.Any(), workspace, notificationID).
					Return(&domain.TransactionalNotification{
						ID:   notificationID,
						Name: "Opted Out",
						TrackingSettings: notifuse_mjml.TrackingSettings{
							TrackingMode: notifuse_mjml.TrackingModeDisabled,
						},
					}, nil)

				// The explicit reset clears the stored opt-out (canonicalized to "")
				mockRepo.EXPECT().
					Update(gomock.Any(), workspace, gomock.Any()).
					DoAndReturn(func(_ context.Context, _ string, notif *domain.TransactionalNotification) error {
						assert.Empty(t, notif.TrackingSettings.TrackingMode)
						assert.Equal(t, "newsletter", notif.TrackingSettings.UTMSource)
						return nil
					})
			},
			expectedError: false,
			expectedResult: &domain.TransactionalNotification{
				ID:   notificationID,
				Name: "Opted Out",
				TrackingSettings: notifuse_mjml.TrackingSettings{
					UTMSource: "newsletter",
				},
			},
		},
		{
			name: "Success_ExplicitDisabledSetViaUpdate",
			id:   notificationID,
			input: domain.TransactionalNotificationUpdateParams{
				TrackingSettings: notifuse_mjml.TrackingSettings{
					TrackingMode: notifuse_mjml.TrackingModeDisabled,
				},
			},
			mockSetup: func() {
				mockAuthService.EXPECT().
					AuthenticateUserForWorkspace(gomock.Any(), workspace).
					Return(ctx, &domain.User{ID: "user-123"}, &domain.UserWorkspace{
						UserID:      "user-123",
						WorkspaceID: workspace,
						Role:        "member",
						Permissions: domain.UserPermissions{
							domain.PermissionResourceTransactional: {Read: true, Write: true},
						},
					}, nil)

				mockRepo.EXPECT().
					Get(gomock.Any(), workspace, notificationID).
					Return(&domain.TransactionalNotification{
						ID:   notificationID,
						Name: "Regular",
					}, nil)

				mockRepo.EXPECT().
					Update(gomock.Any(), workspace, gomock.Any()).
					DoAndReturn(func(_ context.Context, _ string, notif *domain.TransactionalNotification) error {
						assert.Equal(t, notifuse_mjml.TrackingModeDisabled, notif.TrackingSettings.TrackingMode)
						return nil
					})
			},
			expectedError: false,
			expectedResult: &domain.TransactionalNotification{
				ID:   notificationID,
				Name: "Regular",
				TrackingSettings: notifuse_mjml.TrackingSettings{
					TrackingMode: notifuse_mjml.TrackingModeDisabled,
				},
			},
		},
		{
			name: "Error_NotificationNotFound",
			id:   notificationID,
			input: domain.TransactionalNotificationUpdateParams{
				Name: "Updated Name",
			},
			mockSetup: func() {
				// Expect auth service to authenticate the user
				mockAuthService.EXPECT().
					AuthenticateUserForWorkspace(gomock.Any(), workspace).
					Return(ctx, &domain.User{ID: "user-123"}, &domain.UserWorkspace{
						UserID:      "user-123",
						WorkspaceID: workspace,
						Role:        "member",
						Permissions: domain.UserPermissions{
							domain.PermissionResourceTransactional: {Read: true, Write: true},
						},
					}, nil)

				// Get existing notification fails
				mockRepo.EXPECT().
					Get(gomock.Any(), workspace, notificationID).
					Return(nil, errors.New("notification not found"))
			},
			expectedError:  true,
			expectedResult: nil,
		},
		{
			name: "Error_TemplateNotFound",
			id:   notificationID,
			input: domain.TransactionalNotificationUpdateParams{
				Channels: map[domain.TransactionalChannel]domain.ChannelTemplate{
					domain.TransactionalChannelEmail: {
						TemplateID: newTemplateID,
					},
				},
			},
			mockSetup: func() {
				// Expect auth service to authenticate the user
				mockAuthService.EXPECT().
					AuthenticateUserForWorkspace(gomock.Any(), workspace).
					Return(ctx, &domain.User{ID: "user-123"}, &domain.UserWorkspace{
						UserID:      "user-123",
						WorkspaceID: workspace,
						Role:        "member",
						Permissions: domain.UserPermissions{
							domain.PermissionResourceTransactional: {Read: true, Write: true},
						},
					}, nil)

				// Get existing notification
				mockRepo.EXPECT().
					Get(gomock.Any(), workspace, notificationID).
					Return(newExistingNotification(), nil)

				// Template validation fails
				mockTemplateService.EXPECT().
					GetTemplateByID(gomock.Any(), workspace, newTemplateID, int64(0)).
					Return(nil, errors.New("template not found"))
			},
			expectedError:  true,
			expectedResult: nil,
		},
		{
			name: "Error_UpdateFailed",
			id:   notificationID,
			input: domain.TransactionalNotificationUpdateParams{
				Name: "Updated Name",
			},
			mockSetup: func() {
				// Expect auth service to authenticate the user
				mockAuthService.EXPECT().
					AuthenticateUserForWorkspace(gomock.Any(), workspace).
					Return(ctx, &domain.User{ID: "user-123"}, &domain.UserWorkspace{
						UserID:      "user-123",
						WorkspaceID: workspace,
						Role:        "member",
						Permissions: domain.UserPermissions{
							domain.PermissionResourceTransactional: {Read: true, Write: true},
						},
					}, nil)

				// Get existing notification
				mockRepo.EXPECT().
					Get(gomock.Any(), workspace, notificationID).
					Return(newExistingNotification(), nil)

				// Update notification fails
				mockRepo.EXPECT().
					Update(gomock.Any(), workspace, gomock.Any()).
					Return(errors.New("update failed"))
			},
			expectedError:  true,
			expectedResult: nil,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Set up mocks for this test case
			tc.mockSetup()

			// Create service with mocked dependencies
			service := &TransactionalNotificationService{
				transactionalRepo: mockRepo,
				templateService:   mockTemplateService,
				contactService:    mockContactService,
				emailService:      nil, // Not used in this test
				logger:            mockLogger,
				workspaceRepo:     mockWorkspaceRepo,
				apiEndpoint:       "https://api.example.com",
				authService:       mockAuthService,
			}

			params := tc.input
			if tc.body != "" {
				require.NoError(t, json.Unmarshal([]byte(tc.body), &params))
			}

			// Call the method being tested
			result, err := service.UpdateNotification(ctx, workspace, tc.id, params)

			// Check results
			if tc.expectedError {
				assert.Error(t, err)
				assert.Nil(t, result)
			} else {
				assert.NoError(t, err)
				assert.Equal(t, tc.expectedResult, result)
			}
		})
	}
}

func TestTransactionalNotificationService_GetNotification(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockRepo := mocks.NewMockTransactionalNotificationRepository(ctrl)
	mockTemplateService := mocks.NewMockTemplateService(ctrl)
	mockContactService := mocks.NewMockContactService(ctrl)
	mockLogger := pkgmocks.NewMockLogger(ctrl)
	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockAuthService := mocks.NewMockAuthService(ctrl)

	// Create a stub logger that simply returns itself for chaining calls
	mockLogger.EXPECT().WithFields(gomock.Any()).Return(mockLogger).AnyTimes()
	mockLogger.EXPECT().WithField(gomock.Any(), gomock.Any()).Return(mockLogger).AnyTimes()
	mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Error(gomock.Any()).AnyTimes()

	type testCase struct {
		name           string
		id             string
		mockSetup      func()
		expectedError  bool
		expectedResult *domain.TransactionalNotification
	}

	ctx := context.Background()
	workspace := "test-workspace"
	notificationID := uuid.New().String()

	existingNotification := &domain.TransactionalNotification{
		ID:          notificationID,
		Name:        "Test Notification",
		Description: "Test Description",
	}

	tests := []testCase{
		{
			name: "Success_GetNotification",
			id:   notificationID,
			mockSetup: func() {
				// Expect auth service to authenticate the user
				mockAuthService.EXPECT().
					AuthenticateUserForWorkspace(gomock.Any(), workspace).
					Return(ctx, &domain.User{ID: "user-123"}, &domain.UserWorkspace{
						UserID:      "user-123",
						WorkspaceID: workspace,
						Role:        "member",
						Permissions: domain.UserPermissions{
							domain.PermissionResourceTransactional: {Read: true, Write: true},
						},
					}, nil)

				mockRepo.EXPECT().
					Get(gomock.Any(), workspace, notificationID).
					Return(existingNotification, nil)
			},
			expectedError:  false,
			expectedResult: existingNotification,
		},
		{
			name: "Error_NotificationNotFound",
			id:   notificationID,
			mockSetup: func() {
				// Expect auth service to authenticate the user
				mockAuthService.EXPECT().
					AuthenticateUserForWorkspace(gomock.Any(), workspace).
					Return(ctx, &domain.User{ID: "user-123"}, &domain.UserWorkspace{
						UserID:      "user-123",
						WorkspaceID: workspace,
						Role:        "member",
						Permissions: domain.UserPermissions{
							domain.PermissionResourceTransactional: {Read: true, Write: true},
						},
					}, nil)

				mockRepo.EXPECT().
					Get(gomock.Any(), workspace, notificationID).
					Return(nil, errors.New("notification not found"))
			},
			expectedError:  true,
			expectedResult: nil,
		},
		{
			name: "Error_AuthenticationFailed",
			id:   notificationID,
			mockSetup: func() {
				// Auth service fails
				mockAuthService.EXPECT().
					AuthenticateUserForWorkspace(gomock.Any(), workspace).
					Return(ctx, nil, nil, errors.New("authentication failed"))
			},
			expectedError:  true,
			expectedResult: nil,
		},
		{
			name: "Error_InsufficientPermissions",
			id:   notificationID,
			mockSetup: func() {
				// Auth succeeds but user has no read permissions
				mockAuthService.EXPECT().
					AuthenticateUserForWorkspace(gomock.Any(), workspace).
					Return(ctx, &domain.User{ID: "user-123"}, &domain.UserWorkspace{
						UserID:      "user-123",
						WorkspaceID: workspace,
						Role:        "viewer",
						Permissions: domain.UserPermissions{
							domain.PermissionResourceTransactional: {Read: false, Write: false},
						},
					}, nil)
			},
			expectedError:  true,
			expectedResult: nil,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Set up mocks for this test case
			tc.mockSetup()

			// Create service with mocked dependencies
			service := &TransactionalNotificationService{
				transactionalRepo: mockRepo,
				templateService:   mockTemplateService,
				contactService:    mockContactService,
				emailService:      nil, // Not used in this test
				logger:            mockLogger,
				workspaceRepo:     mockWorkspaceRepo,
				apiEndpoint:       "https://api.example.com",
				authService:       mockAuthService,
			}

			// Call the method being tested
			result, err := service.GetNotification(ctx, workspace, tc.id)

			// Check results
			if tc.expectedError {
				assert.Error(t, err)
				assert.Nil(t, result)
			} else {
				assert.NoError(t, err)
				assert.Equal(t, tc.expectedResult, result)
			}
		})
	}
}

func TestTransactionalNotificationService_ListNotifications(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockRepo := mocks.NewMockTransactionalNotificationRepository(ctrl)
	mockTemplateService := mocks.NewMockTemplateService(ctrl)
	mockContactService := mocks.NewMockContactService(ctrl)
	mockLogger := pkgmocks.NewMockLogger(ctrl)
	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockAuthService := mocks.NewMockAuthService(ctrl)

	// Create a stub logger that simply returns itself for chaining calls
	mockLogger.EXPECT().WithFields(gomock.Any()).Return(mockLogger).AnyTimes()
	mockLogger.EXPECT().WithField(gomock.Any(), gomock.Any()).Return(mockLogger).AnyTimes()
	mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Error(gomock.Any()).AnyTimes()

	type testCase struct {
		name              string
		filter            map[string]interface{}
		limit             int
		offset            int
		mockSetup         func()
		expectedError     bool
		expectedResults   []*domain.TransactionalNotification
		expectedTotalRows int
	}

	ctx := context.Background()
	workspace := "test-workspace"

	notifications := []*domain.TransactionalNotification{
		{
			ID:   uuid.New().String(),
			Name: "Notification 1",
		},
		{
			ID:   uuid.New().String(),
			Name: "Notification 2",
		},
	}

	tests := []testCase{
		{
			name:   "Success_ListNotifications",
			filter: map[string]interface{}{"name": "Test"},
			limit:  10,
			offset: 0,
			mockSetup: func() {
				// Expect auth service to authenticate the user
				mockAuthService.EXPECT().
					AuthenticateUserForWorkspace(gomock.Any(), workspace).
					Return(ctx, &domain.User{ID: "user-123"}, &domain.UserWorkspace{
						UserID:      "user-123",
						WorkspaceID: workspace,
						Role:        "member",
						Permissions: domain.UserPermissions{
							domain.PermissionResourceTransactional: {Read: true, Write: true},
						},
					}, nil)

				mockRepo.EXPECT().
					List(gomock.Any(), workspace, gomock.Any(), gomock.Any(), gomock.Any()).
					Return(notifications, 2, nil)
			},
			expectedError:     false,
			expectedResults:   notifications,
			expectedTotalRows: 2,
		},
		{
			name:   "Success_EmptyResults",
			filter: map[string]interface{}{"name": "NonExistent"},
			limit:  10,
			offset: 0,
			mockSetup: func() {
				// Expect auth service to authenticate the user
				mockAuthService.EXPECT().
					AuthenticateUserForWorkspace(gomock.Any(), workspace).
					Return(ctx, &domain.User{ID: "user-123"}, &domain.UserWorkspace{
						UserID:      "user-123",
						WorkspaceID: workspace,
						Role:        "member",
						Permissions: domain.UserPermissions{
							domain.PermissionResourceTransactional: {Read: true, Write: true},
						},
					}, nil)

				mockRepo.EXPECT().
					List(gomock.Any(), workspace, gomock.Any(), gomock.Any(), gomock.Any()).
					Return([]*domain.TransactionalNotification{}, 0, nil)
			},
			expectedError:     false,
			expectedResults:   []*domain.TransactionalNotification{},
			expectedTotalRows: 0,
		},
		{
			name:   "Error_RepositoryListFailed",
			filter: map[string]interface{}{},
			limit:  10,
			offset: 0,
			mockSetup: func() {
				// Expect auth service to authenticate the user
				mockAuthService.EXPECT().
					AuthenticateUserForWorkspace(gomock.Any(), workspace).
					Return(ctx, &domain.User{ID: "user-123"}, &domain.UserWorkspace{
						UserID:      "user-123",
						WorkspaceID: workspace,
						Role:        "member",
						Permissions: domain.UserPermissions{
							domain.PermissionResourceTransactional: {Read: true, Write: true},
						},
					}, nil)

				mockRepo.EXPECT().
					List(gomock.Any(), workspace, gomock.Any(), gomock.Any(), gomock.Any()).
					Return(nil, 0, errors.New("repository error"))
			},
			expectedError:     true,
			expectedResults:   nil,
			expectedTotalRows: 0,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Set up mocks for this test case
			tc.mockSetup()

			// Create service with mocked dependencies
			service := &TransactionalNotificationService{
				transactionalRepo: mockRepo,
				templateService:   mockTemplateService,
				contactService:    mockContactService,
				emailService:      nil, // Not used in this test
				logger:            mockLogger,
				workspaceRepo:     mockWorkspaceRepo,
				apiEndpoint:       "https://api.example.com",
				authService:       mockAuthService,
			}

			// Call the method being tested
			results, total, err := service.ListNotifications(ctx, workspace, tc.filter, tc.limit, tc.offset)

			// Check results
			if tc.expectedError {
				assert.Error(t, err)
				assert.Nil(t, results)
			} else {
				assert.NoError(t, err)
				assert.Equal(t, tc.expectedResults, results)
				assert.Equal(t, tc.expectedTotalRows, total)
			}
		})
	}
}

func TestTransactionalNotificationService_DeleteNotification(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockRepo := mocks.NewMockTransactionalNotificationRepository(ctrl)
	mockTemplateService := mocks.NewMockTemplateService(ctrl)
	mockContactService := mocks.NewMockContactService(ctrl)
	mockLogger := pkgmocks.NewMockLogger(ctrl)
	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockAuthService := mocks.NewMockAuthService(ctrl)

	// Create a stub logger that simply returns itself for chaining calls
	mockLogger.EXPECT().WithFields(gomock.Any()).Return(mockLogger).AnyTimes()
	mockLogger.EXPECT().WithField(gomock.Any(), gomock.Any()).Return(mockLogger).AnyTimes()
	mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Info(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Error(gomock.Any()).AnyTimes()

	type testCase struct {
		name          string
		id            string
		mockSetup     func()
		expectedError bool
	}

	ctx := context.Background()
	workspace := "test-workspace"
	notificationID := uuid.New().String()

	existingNotification := &domain.TransactionalNotification{
		ID:          notificationID,
		Name:        "Test Notification",
		Description: "Test Description",
	}

	tests := []testCase{
		{
			name: "Success_DeleteNotification",
			id:   notificationID,
			mockSetup: func() {
				// Expect auth service to authenticate the user
				mockAuthService.EXPECT().
					AuthenticateUserForWorkspace(gomock.Any(), workspace).
					Return(ctx, &domain.User{ID: "user-123"}, &domain.UserWorkspace{
						UserID:      "user-123",
						WorkspaceID: workspace,
						Role:        "member",
						Permissions: domain.UserPermissions{
							domain.PermissionResourceTransactional: {Read: true, Write: true},
						},
					}, nil)

				// Get the notification first to check if it's integration-managed
				mockRepo.EXPECT().
					Get(gomock.Any(), workspace, notificationID).
					Return(existingNotification, nil)

				mockRepo.EXPECT().
					Delete(gomock.Any(), workspace, notificationID).
					Return(nil)
			},
			expectedError: false,
		},
		{
			name: "Error_DeleteFailed",
			id:   notificationID,
			mockSetup: func() {
				mockAuthService.EXPECT().
					AuthenticateUserForWorkspace(gomock.Any(), workspace).
					Return(ctx, &domain.User{ID: "user-123"}, &domain.UserWorkspace{
						UserID:      "user-123",
						WorkspaceID: workspace,
						Role:        "member",
						Permissions: domain.UserPermissions{
							domain.PermissionResourceTransactional: {Read: true, Write: true},
						},
					}, nil)

				// Get the notification first to check if it's integration-managed
				mockRepo.EXPECT().
					Get(gomock.Any(), workspace, notificationID).
					Return(existingNotification, nil)

				mockRepo.EXPECT().
					Delete(gomock.Any(), workspace, notificationID).
					Return(errors.New("delete failed"))
			},
			expectedError: true,
		},
		{
			name: "Error_NotificationNotFound",
			id:   notificationID,
			mockSetup: func() {
				mockAuthService.EXPECT().
					AuthenticateUserForWorkspace(gomock.Any(), workspace).
					Return(ctx, &domain.User{ID: "user-123"}, &domain.UserWorkspace{
						UserID:      "user-123",
						WorkspaceID: workspace,
						Role:        "member",
						Permissions: domain.UserPermissions{
							domain.PermissionResourceTransactional: {Read: true, Write: true},
						},
					}, nil)

				// Get fails - notification not found
				mockRepo.EXPECT().
					Get(gomock.Any(), workspace, notificationID).
					Return(nil, errors.New("notification not found"))
			},
			expectedError: true,
		},
		{
			name: "Error_IntegrationManagedNotification",
			id:   notificationID,
			mockSetup: func() {
				mockAuthService.EXPECT().
					AuthenticateUserForWorkspace(gomock.Any(), workspace).
					Return(ctx, &domain.User{ID: "user-123"}, &domain.UserWorkspace{
						UserID:      "user-123",
						WorkspaceID: workspace,
						Role:        "member",
						Permissions: domain.UserPermissions{
							domain.PermissionResourceTransactional: {Read: true, Write: true},
						},
					}, nil)

				// Notification is integration-managed
				integrationID := "integration-123"
				integrationManagedNotification := &domain.TransactionalNotification{
					ID:            notificationID,
					Name:          "Integration Managed Notification",
					IntegrationID: &integrationID,
				}
				mockRepo.EXPECT().
					Get(gomock.Any(), workspace, notificationID).
					Return(integrationManagedNotification, nil)
				// Delete should NOT be called for integration-managed notifications
			},
			expectedError: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Set up mocks for this test case
			tc.mockSetup()

			// Create service with mocked dependencies
			service := &TransactionalNotificationService{
				transactionalRepo: mockRepo,
				templateService:   mockTemplateService,
				contactService:    mockContactService,
				emailService:      nil, // Not used in this test
				logger:            mockLogger,
				workspaceRepo:     mockWorkspaceRepo,
				apiEndpoint:       "https://api.example.com",
				authService:       mockAuthService,
			}

			// Call the method being tested
			err := service.DeleteNotification(ctx, workspace, tc.id)

			// Check results
			if tc.expectedError {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestNewTransactionalNotificationService(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockRepo := mocks.NewMockTransactionalNotificationRepository(ctrl)
	mockTemplateService := mocks.NewMockTemplateService(ctrl)
	mockContactService := mocks.NewMockContactService(ctrl)
	mockEmailService := mocks.NewMockEmailServiceInterface(ctrl)
	mockAuthService := mocks.NewMockAuthService(ctrl)
	mockLogger := pkgmocks.NewMockLogger(ctrl)
	mockWorkspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
	mockListRepo := mocks.NewMockListRepository(ctrl)
	apiEndpoint := "https://api.example.com"

	service := NewTransactionalNotificationService(
		mockRepo,
		mockTemplateService,
		mockContactService,
		mockEmailService,
		mockAuthService,
		mockLogger,
		mockWorkspaceRepo,
		mockListRepo,
		apiEndpoint,
	)

	assert.NotNil(t, service)
	assert.Equal(t, mockRepo, service.transactionalRepo)
	assert.Equal(t, mockTemplateService, service.templateService)
	assert.Equal(t, mockContactService, service.contactService)
	assert.Equal(t, mockEmailService, service.emailService)
	assert.Equal(t, mockAuthService, service.authService)
	assert.Equal(t, mockLogger, service.logger)
	assert.Equal(t, mockWorkspaceRepo, service.workspaceRepo)
	assert.Equal(t, mockListRepo, service.listRepo)
	assert.Equal(t, apiEndpoint, service.apiEndpoint)
}

// A test takes what the dialog chose first, then the translation of the language chosen, then the
// template. What is recorded is what the email announced.
func TestTransactionalNotificationService_TestTemplate(t *testing.T) {
	overrides := domain.EmailOptions{
		FromName: strPtr("Custom Sender"), Subject: strPtr("Override Subject"), SubjectPreview: strPtr("Override Preview"),
		CC: []string{"cc@example.com"}, BCC: []string{"bcc@example.com"}, ReplyTo: "reply@example.com",
	}
	// The sender of the translation is never used: the dialog always names one.
	type email struct{ tree, subject, from, name, replyTo string }
	for name, tt := range map[string]struct {
		language string
		options  domain.EmailOptions
		want     email
	}{
		"the template":                           {want: email{"root", "Hello", "sender@example.com", "Sender", "support@example.com"}},
		"its translation":                        {language: "fr", want: email{"root-fr", "Bonjour", "sender@example.com", "Sender", "assistance@example.com"}},
		"a translation without a reply-to":       {language: "it", want: email{"root-it", "Ciao", "sender@example.com", "Sender", "support@example.com"}},
		"a language that is not translated":      {language: "de", want: email{"root", "Hello", "sender@example.com", "Sender", "support@example.com"}},
		"the options of the dialog":              {options: overrides, want: email{"root", "Override Subject", "sender@example.com", "Custom Sender", "reply@example.com"}},
		"the options win over the translation's": {language: "fr", options: overrides, want: email{"root-fr", "Override Subject", "sender@example.com", "Custom Sender", "reply@example.com"}},
		"empty options are none":                 {options: domain.EmailOptions{FromName: strPtr(""), Subject: strPtr("")}, want: email{"root", "Hello", "sender@example.com", "Sender", "support@example.com"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newTestTemplateFixture(t)
			f.permissions = sendAndContacts()
			f.language, f.workspace.Settings.DefaultLanguage = tt.language, "en"
			f.template.Version, f.template.Email.ReplyTo = 7, "support@example.com"
			f.template.Translations = map[string]domain.TemplateTranslation{
				"fr": {Email: &domain.EmailTemplate{Subject: "Bonjour", SenderID: "other", ReplyTo: "assistance@example.com", VisualEditorTree: testTemplateTree("root-fr")}},
				"it": {Email: &domain.EmailTemplate{Subject: "Ciao", VisualEditorTree: testTemplateTree("root-it")}},
			}
			f.expectSend("tester@example.com", true)
			require.NoError(t, f.call("tester@example.com", "", false, tt.options))

			assert.Equal(t, tt.want, email{f.compiled.VisualEditorTree.GetID(), f.sent.Subject, f.sent.FromAddress, f.sent.FromName, f.sent.EmailOptions.ReplyTo})
			assert.Equal(t, tt.options.SubjectPreview, f.compiled.SubjectPreviewOverride)
			assert.Equal(t, tt.options.CC, f.sent.EmailOptions.CC)
			assert.Equal(t, tt.options.BCC, f.sent.EmailOptions.BCC)
			assert.Equal(t, f.sent.MessageID, f.recorded.ID)
			assert.Equal(t, testListTemplateID, f.recorded.TemplateID)
			assert.EqualValues(t, 7, f.recorded.TemplateVersion)
			assert.Nil(t, f.recorded.ExternalID)
			announced := tt.options
			announced.ReplyTo = tt.want.replyTo
			assert.Equal(t, announced.ToChannelOptions(), f.recorded.ChannelOptions)
		})
	}
}

// A test tracks what the workspace tracks, less what its recipient refused, and its links are signed
// like those of a real send.
func TestTransactionalNotificationService_TestTemplate_Tracking(t *testing.T) {
	denied := &domain.NullableString{String: domain.TrackingConsentDenied}
	for name, tt := range map[string]struct {
		workspace     bool
		contact       domain.Contact
		opens, clicks bool
	}{
		"tracking on":    {workspace: true, opens: true, clicks: true},
		"tracking off":   {},
		"opens refused":  {workspace: true, contact: domain.Contact{TrackingOpensConsent: denied}, clicks: true},
		"clicks refused": {workspace: true, contact: domain.Contact{TrackingClicksConsent: denied}, opens: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newTestTemplateFixture(t)
			f.workspace.Settings.EmailTrackingEnabled = tt.workspace
			tt.contact.Email = "tester@example.com"
			f.expectSendAfterUpsert(domain.UpsertContactOperation{Contact: &tt.contact, Email: tt.contact.Email, Action: domain.UpsertContactOperationUpdate})
			require.NoError(t, f.call("tester@example.com", "", false, domain.EmailOptions{}))

			got := f.compiled.TrackingSettings
			assert.Equal(t, tt.workspace, got.EnableTracking)
			assert.Equal(t, []bool{!tt.opens, !tt.clicks}, []bool{got.SuppressOpens, got.SuppressClicks})
			assert.Equal(t, domain.TrackingSigningKey("test-secret-key"), got.SigningKey)
			assert.Equal(t, []*bool{&tt.opens, &tt.clicks}, []*bool{f.recorded.OpensTracked, f.recorded.ClicksTracked})
		})
	}
}

// A test that cannot go out says why, and no email is sent nor recorded.
func TestTransactionalNotificationService_TestTemplate_ErrorCases(t *testing.T) {
	away := errors.New("away")
	for name, tt := range map[string]struct {
		edit     func(*testTemplateFixture)
		upserted bool // whether the contact was reached
		wantErr  string
	}{
		"caller not authenticated":  {func(f *testTemplateFixture) { f.authError = away }, false, "failed to authenticate user for workspace"},
		"template not found":        {func(f *testTemplateFixture) { f.templateError = away }, false, "failed to retrieve template"},
		"template without an email": {func(f *testTemplateFixture) { f.template.Email = nil }, false, "template does not contain email content"},
		"workspace not found":       {func(f *testTemplateFixture) { f.workspaceError = away }, false, "failed to get workspace"},
		"integration not found":     {func(f *testTemplateFixture) { f.workspace.Integrations = nil }, false, "integration not found: " + testListIntegrationID},
		"no sender on the integration": {func(f *testTemplateFixture) { f.workspace.Integrations[0].EmailProvider.Senders = nil }, false,
			"sender not found: " + testListSenderID},
		"sender chosen gone, with another by default": {func(f *testTemplateFixture) {
			f.workspace.Integrations[0].EmailProvider.Senders = []domain.EmailSender{{ID: "other", Email: "other@example.com", Name: "Other", IsDefault: true}}
		}, false, "sender not found: " + testListSenderID},
		"contact not written": {func(f *testTemplateFixture) {
			f.upsert = domain.UpsertContactOperation{Action: domain.UpsertContactOperationError, Error: "database error"}
		}, true, "failed to upsert contact: database error"},
		"template refused": {func(f *testTemplateFixture) { f.response = &domain.CompileTemplateResponse{} }, true, "template compilation failed"},
		"subject refused":  {func(f *testTemplateFixture) { f.template.Email.Subject = "{% if %}" }, true, "failed to process subject with Liquid"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newTestTemplateFixture(t)
			tt.edit(f)
			if tt.upserted {
				f.expectCompiled()
			}
			require.ErrorContains(t, f.call("tester@example.com", "", false, domain.EmailOptions{}), tt.wantErr)
		})
	}

	t.Run("refused by the provider: nothing is recorded", func(t *testing.T) {
		f := newTestTemplateFixture(t)
		f.expectCompiled()
		f.emailService.EXPECT().SendEmail(gomock.Any(), gomock.Any(), false).Return(away)
		require.ErrorIs(t, f.call("tester@example.com", "", false, domain.EmailOptions{}), away)
	})
	t.Run("sent but not recorded: the caller is told", func(t *testing.T) {
		f := newTestTemplateFixture(t)
		f.recordError = away
		f.expectSend("tester@example.com", true)
		require.ErrorIs(t, f.call("tester@example.com", "", false, domain.EmailOptions{}), away)
	})
}

func TestRecipientTrackingSettings(t *testing.T) {
	workspaceWith := func(enabled bool, unknown string) *domain.Workspace {
		return &domain.Workspace{Settings: domain.WorkspaceSettings{
			EmailTrackingEnabled: enabled,
			EmailTracking:        &domain.EmailTrackingSettings{OpensEnabled: enabled, ClicksEnabled: enabled, UnknownConsent: unknown},
		}}
	}
	denied := &domain.NullableString{String: domain.TrackingConsentDenied}
	granted := &domain.NullableString{String: domain.TrackingConsentGranted}

	tests := []struct {
		name       string
		workspace  *domain.Workspace
		contact    *domain.Contact
		mode       string
		wantOpens  bool
		wantClicks bool
	}{
		{"workspace on, unset mode inherits", workspaceWith(true, domain.UnknownConsentTrack), &domain.Contact{}, "", true, true},
		{"workspace on, explicit inherit", workspaceWith(true, domain.UnknownConsentTrack), &domain.Contact{}, notifuse_mjml.TrackingModeInherit, true, true},
		{"workspace on, disabled wins", workspaceWith(true, domain.UnknownConsentTrack), &domain.Contact{}, notifuse_mjml.TrackingModeDisabled, false, false},
		{"workspace on, no_tracking wins", workspaceWith(true, domain.UnknownConsentTrack), &domain.Contact{TrackingOpensConsent: granted, TrackingClicksConsent: granted}, notifuse_mjml.TrackingModeNoTracking, false, false},
		{"workspace off is a kill-switch even for granted consent", workspaceWith(false, domain.UnknownConsentTrack), &domain.Contact{TrackingOpensConsent: granted, TrackingClicksConsent: granted}, "", false, false},
		{"unknown future mode degrades to inherit", workspaceWith(true, domain.UnknownConsentTrack), &domain.Contact{}, "force_on", true, true},
		{"denied opens", workspaceWith(true, domain.UnknownConsentTrack), &domain.Contact{TrackingOpensConsent: denied}, "", false, true},
		{"unknown consent under no_track", workspaceWith(true, domain.UnknownConsentNoTrack), &domain.Contact{}, "", false, false},
		{"granted consent under no_track", workspaceWith(true, domain.UnknownConsentNoTrack), &domain.Contact{TrackingClicksConsent: granted}, "", false, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			stored := notifuse_mjml.TrackingSettings{TrackingMode: tc.mode, UTMSource: "app"}
			got := recipientTrackingSettings(tc.workspace, tc.contact, stored)

			assert.Equal(t, tc.wantOpens || tc.wantClicks, got.EnableTracking)
			assert.Equal(t, !tc.wantOpens, got.SuppressOpens)
			assert.Equal(t, !tc.wantClicks, got.SuppressClicks)
			assert.Equal(t, tc.mode, got.TrackingMode, "the mode is kept so a disabled send keeps its veto")
			assert.Equal(t, "app", got.UTMSource)
			assert.False(t, stored.EnableTracking, "the stored settings are not modified")
		})
	}
}

func TestCanonicalTrackingMode(t *testing.T) {
	assert.Equal(t, "", canonicalTrackingMode(""))
	assert.Equal(t, "", canonicalTrackingMode(notifuse_mjml.TrackingModeInherit))
	assert.Equal(t, notifuse_mjml.TrackingModeDisabled, canonicalTrackingMode(notifuse_mjml.TrackingModeDisabled))
}

// TestTransactionalNotificationService_PermissionGates pins list, update and delete to
// the transactional permission. They authenticated workspace membership and stopped
// there, so a member whose transactional access had been revoked could still read,
// edit and delete notifications: the console offers the permission and the API
// ignored it. Create already checks write and get already checks read; these three
// follow the same split.
func TestTransactionalNotificationService_PermissionGates(t *testing.T) {
	const workspace = "test-workspace"
	notificationID := uuid.New().String()

	// A member holding every permission except transactional: enough to be in the
	// workspace, not enough to touch transactional notifications.
	noTransactional := &domain.UserWorkspace{
		UserID:      "user-123",
		WorkspaceID: workspace,
		Role:        "member",
		Permissions: domain.UserPermissions{
			domain.PermissionResourceTemplates: {Read: true, Write: true},
			domain.PermissionResourceContacts:  {Read: true, Write: true},
		},
	}
	// Read granted, write withheld: the case that separates list from update/delete.
	readOnly := &domain.UserWorkspace{
		UserID:      "user-123",
		WorkspaceID: workspace,
		Role:        "member",
		Permissions: domain.UserPermissions{
			domain.PermissionResourceTransactional: {Read: true, Write: false},
		},
	}

	testCases := []struct {
		name               string
		userWorkspace      *domain.UserWorkspace
		call               func(context.Context, *TransactionalNotificationService) error
		expectedPermission domain.PermissionType
	}{
		{
			name:          "list without transactional read",
			userWorkspace: noTransactional,
			call: func(ctx context.Context, s *TransactionalNotificationService) error {
				_, _, err := s.ListNotifications(ctx, workspace, nil, 10, 0)
				return err
			},
			expectedPermission: domain.PermissionTypeRead,
		},
		{
			name:          "update without transactional write",
			userWorkspace: readOnly,
			call: func(ctx context.Context, s *TransactionalNotificationService) error {
				_, err := s.UpdateNotification(ctx, workspace, notificationID, domain.TransactionalNotificationUpdateParams{
					Name: "Renamed",
				})
				return err
			},
			expectedPermission: domain.PermissionTypeWrite,
		},
		{
			name:          "delete without transactional write",
			userWorkspace: readOnly,
			call: func(ctx context.Context, s *TransactionalNotificationService) error {
				return s.DeleteNotification(ctx, workspace, notificationID)
			},
			expectedPermission: domain.PermissionTypeWrite,
		},
		{
			// contacts:write is granted here, so this fails if sending is left to be
			// gated by the nested contact upsert rather than by transactional itself.
			name:          "send without transactional write",
			userWorkspace: noTransactional,
			call: func(ctx context.Context, s *TransactionalNotificationService) error {
				_, err := s.SendNotification(ctx, workspace, domain.TransactionalNotificationSendParams{
					ID:      notificationID,
					Contact: &domain.Contact{Email: "recipient@example.com"},
				})
				return err
			},
			expectedPermission: domain.PermissionTypeWrite,
		},
		{
			// testTemplate sends a real email through the workspace's provider.
			name:          "test template without transactional write",
			userWorkspace: readOnly,
			call: func(ctx context.Context, s *TransactionalNotificationService) error {
				return s.TestTemplate(ctx, workspace, "template-1", "integration-1", "sender-1",
					"recipient@example.com", "", "", false, domain.EmailOptions{})
			},
			expectedPermission: domain.PermissionTypeWrite,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			defer ctrl.Finish()

			mockRepo := mocks.NewMockTransactionalNotificationRepository(ctrl)
			mockAuthService := mocks.NewMockAuthService(ctrl)
			mockLogger := pkgmocks.NewMockLogger(ctrl)
			mockLogger.EXPECT().WithFields(gomock.Any()).Return(mockLogger).AnyTimes()
			mockLogger.EXPECT().WithField(gomock.Any(), gomock.Any()).Return(mockLogger).AnyTimes()
			mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()
			mockLogger.EXPECT().Info(gomock.Any()).AnyTimes()
			mockLogger.EXPECT().Error(gomock.Any()).AnyTimes()

			ctx := context.Background()
			mockAuthService.EXPECT().
				AuthenticateUserForWorkspace(gomock.Any(), workspace).
				Return(ctx, &domain.User{ID: "user-123"}, tc.userWorkspace, nil)

			// No repository call may happen: the denial has to land before any work.
			service := NewTransactionalNotificationService(
				mockRepo,
				mocks.NewMockTemplateService(ctrl),
				mocks.NewMockContactService(ctrl),
				mocks.NewMockEmailServiceInterface(ctrl),
				mockAuthService,
				mockLogger,
				mocks.NewMockWorkspaceRepository(ctrl),
				mocks.NewMockListRepository(ctrl),
				"https://api.example.com",
			)

			err := tc.call(ctx, service)

			require.Error(t, err)
			var permErr *domain.PermissionError
			require.ErrorAs(t, err, &permErr, "denial must be a *domain.PermissionError so the handler answers 403")
			assert.Equal(t, domain.PermissionResourceTransactional, permErr.Resource)
			assert.Equal(t, tc.expectedPermission, permErr.Permission)
		})
	}
}

// An owner holds every permission implicitly, with no permissions map at all: the
// gates must not lock out the role that is meant to bypass them.
func TestTransactionalNotificationService_PermissionGates_OwnerBypasses(t *testing.T) {
	const workspace = "test-workspace"
	notificationID := uuid.New().String()

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockRepo := mocks.NewMockTransactionalNotificationRepository(ctrl)
	mockAuthService := mocks.NewMockAuthService(ctrl)
	mockLogger := pkgmocks.NewMockLogger(ctrl)
	mockLogger.EXPECT().WithFields(gomock.Any()).Return(mockLogger).AnyTimes()
	mockLogger.EXPECT().WithField(gomock.Any(), gomock.Any()).Return(mockLogger).AnyTimes()
	mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Info(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Error(gomock.Any()).AnyTimes()

	ctx := context.Background()
	owner := &domain.UserWorkspace{UserID: "user-123", WorkspaceID: workspace, Role: "owner"}
	mockAuthService.EXPECT().
		AuthenticateUserForWorkspace(gomock.Any(), workspace).
		Return(ctx, &domain.User{ID: "user-123"}, owner, nil).
		Times(2)

	service := NewTransactionalNotificationService(
		mockRepo,
		mocks.NewMockTemplateService(ctrl),
		mocks.NewMockContactService(ctrl),
		mocks.NewMockEmailServiceInterface(ctrl),
		mockAuthService,
		mockLogger,
		mocks.NewMockWorkspaceRepository(ctrl),
		mocks.NewMockListRepository(ctrl),
		"https://api.example.com",
	)

	mockRepo.EXPECT().
		List(gomock.Any(), workspace, gomock.Any(), gomock.Any(), gomock.Any()).
		Return([]*domain.TransactionalNotification{}, 0, nil)
	_, _, err := service.ListNotifications(ctx, workspace, nil, 10, 0)
	require.NoError(t, err)

	mockRepo.EXPECT().
		Get(gomock.Any(), workspace, notificationID).
		Return(&domain.TransactionalNotification{ID: notificationID}, nil)
	mockRepo.EXPECT().
		Delete(gomock.Any(), workspace, notificationID).
		Return(nil)
	require.NoError(t, service.DeleteNotification(ctx, workspace, notificationID))
}

type serviceMocksForSendOnly struct {
	repo            *mocks.MockTransactionalNotificationRepository
	templateService *mocks.MockTemplateService
	contactService  *mocks.MockContactService
	emailService    *mocks.MockEmailServiceInterface
	workspaceRepo   *mocks.MockWorkspaceRepository
	authService     *mocks.MockAuthService
}

// newSendOnlyTestService builds a transactional service on fully mocked collaborators
// and a permissive logger. It sets no expectations of its own, so each caller's
// expectations describe exactly the calls its path is allowed to make.
func newSendOnlyTestService(t *testing.T, ctrl *gomock.Controller) (*TransactionalNotificationService, *serviceMocksForSendOnly) {
	t.Helper()

	m := &serviceMocksForSendOnly{
		repo:            mocks.NewMockTransactionalNotificationRepository(ctrl),
		templateService: mocks.NewMockTemplateService(ctrl),
		contactService:  mocks.NewMockContactService(ctrl),
		emailService:    mocks.NewMockEmailServiceInterface(ctrl),
		workspaceRepo:   mocks.NewMockWorkspaceRepository(ctrl),
		authService:     mocks.NewMockAuthService(ctrl),
	}

	mockLogger := pkgmocks.NewMockLogger(ctrl)
	mockLogger.EXPECT().WithFields(gomock.Any()).Return(mockLogger).AnyTimes()
	mockLogger.EXPECT().WithField(gomock.Any(), gomock.Any()).Return(mockLogger).AnyTimes()
	mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Info(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Error(gomock.Any()).AnyTimes()

	return &TransactionalNotificationService{
		transactionalRepo: m.repo,
		templateService:   m.templateService,
		contactService:    m.contactService,
		emailService:      m.emailService,
		logger:            mockLogger,
		workspaceRepo:     m.workspaceRepo,
		apiEndpoint:       "https://api.example.com",
		authService:       m.authService,
	}, m
}

// A send reads and writes its contact past the contacts rights: that is what lets a key that can
// only send, send. The rights of the caller go with the send, so that such a key neither rewrites a
// stored contact nor reads one, by adding a recipient to an email rendered from the whole record.
// A system caller (the SMTP bridge and the Supabase webhook) is not authenticated here and keeps
// every right.
func TestTransactionalNotificationService_ContactScopeContainment(t *testing.T) {
	extra := map[string]domain.EmailOptions{"none": {}, "cc": {CC: []string{"second@example.com"}}, "bcc": {BCC: []string{"second@example.com"}}}
	for name, tt := range map[string]struct {
		permissions     domain.UserPermissions // nil for a system call
		addsRecipients  bool
		writesTheRecord bool
	}{
		"only sends":                {permissions: sendOnly()},
		"reads and writes contacts": {permissions: sendAndContacts(), addsRecipients: true, writesTheRecord: true},
		"system call":               {addsRecipients: true, writesTheRecord: true},
	} {
		for copies, options := range extra {
			t.Run(name+", extra recipient: "+copies, func(t *testing.T) {
				ctrl := gomock.NewController(t)
				// The mocks are strict: a system call that authenticates fails the test.
				service, m := newSendOnlyTestService(t, ctrl)
				sender, sent := recordsSends(ctrl, nil)
				service.SetDirectSender(sender)
				ctx := context.WithValue(context.Background(), domain.SystemCallKey, true)
				if tt.permissions != nil {
					ctx = context.Background()
					m.authService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), "ws").
						Return(ctx, &domain.User{ID: "key"}, &domain.UserWorkspace{Role: "member", Permissions: tt.permissions}, nil)
				}
				posted := &domain.Contact{Email: "ada@example.com", FirstName: &domain.NullableString{String: "Overwritten"}}
				_, err := service.SendNotification(ctx, "ws", domain.TransactionalNotificationSendParams{ID: "order", Contact: posted, EmailOptions: options})

				if copies != "none" && !tt.addsRecipients {
					requireNeedsContactsRead(t, err)
					assert.Empty(t, *sent)
					return
				}
				require.NoError(t, err)
				require.Len(t, *sent, 1)
				assert.Equal(t, tt.writesTheRecord, (*sent)[0].CanWriteContacts)
				assert.Equal(t, posted, (*sent)[0].Contact)
				assert.Equal(t, options, (*sent)[0].EmailOptions)
			})
		}
	}

	// The fixture checks that the contact of a test is written by its email alone, past the rights.
	for copies, options := range extra {
		t.Run("test of a template by a key that only sends, extra recipient: "+copies, func(t *testing.T) {
			f := newTestTemplateFixture(t)
			f.permissions = sendOnly()
			if copies != "none" {
				requireNeedsContactsRead(t, f.call("tester@example.com", "", false, options))
				assert.Zero(t, f.reads, "refused before anything is read")
				return
			}
			f.expectSend("tester@example.com", true)
			require.NoError(t, f.call("tester@example.com", "", false, options))
		})
	}
}

func requireNeedsContactsRead(t *testing.T, err error) {
	t.Helper()
	var refused *domain.PermissionError
	require.ErrorAs(t, err, &refused)
	assert.Equal(t, domain.PermissionResourceContacts, refused.Resource)
	assert.Equal(t, domain.PermissionTypeRead, refused.Permission)
}

// An update body is a patch, so tracking_settings has to tell a body that never
// mentioned it from one that explicitly emptied it. Both decode to a zero-valued
// struct, and reading the zero as "absent" turns switching tracking off, or
// stripping the UTMs a finished campaign left behind, into a no-op that still
// answers 200, with nothing in the response to say so. These notifications carry
// password resets and magic links, whose links keep being rewritten with the old
// campaign until someone notices.
//
// Raw JSON bodies throughout: a Go struct literal cannot express a key that was
// never sent, which is the whole distinction under test.
func TestTransactionalNotificationService_UpdateNotification_TrackingSettingsPresence(t *testing.T) {
	ctx := context.Background()
	workspace := "test-workspace"
	notificationID := uuid.New().String()

	// Seeded richly: against an empty stored value a wipe and a preserve look the
	// same.
	newStoredNotification := func() *domain.TransactionalNotification {
		return &domain.TransactionalNotification{
			ID:          notificationID,
			Name:        "Password Reset",
			Description: "Original Description",
			TrackingSettings: notifuse_mjml.TrackingSettings{
				EnableTracking: true,
				TrackingMode:   notifuse_mjml.TrackingModeDisabled,
				UTMSource:      "newsletter",
				UTMCampaign:    "spring-sale",
			},
		}
	}

	tests := []struct {
		name     string
		body     string
		expected notifuse_mjml.TrackingSettings
	}{
		{
			// tracking_mode is absent from the object, so the tri-state rule still
			// keeps the stored opt-out; "inherit" is how that one is reset.
			name: "an explicitly disabled object switches tracking off",
			body: `{"workspace_id":"test-workspace","id":"%s","updates":{"name":"Renamed","tracking_settings":{"enable_tracking":false}}}`,
			expected: notifuse_mjml.TrackingSettings{
				TrackingMode: notifuse_mjml.TrackingModeDisabled,
			},
		},
		{
			name: "an empty object strips the stored utms",
			body: `{"workspace_id":"test-workspace","id":"%s","updates":{"name":"Renamed","tracking_settings":{}}}`,
			expected: notifuse_mjml.TrackingSettings{
				TrackingMode: notifuse_mjml.TrackingModeDisabled,
			},
		},
		{
			name: "an absent key leaves the stored settings alone",
			body: `{"workspace_id":"test-workspace","id":"%s","updates":{"name":"Renamed"}}`,
			expected: notifuse_mjml.TrackingSettings{
				EnableTracking: true,
				TrackingMode:   notifuse_mjml.TrackingModeDisabled,
				UTMSource:      "newsletter",
				UTMCampaign:    "spring-sale",
			},
		},
		{
			// Nothing else in the body: the request has to count as an update on the
			// strength of the tracking settings alone.
			name: "a tracking-settings-only body is a valid update",
			body: `{"workspace_id":"test-workspace","id":"%s","updates":{"tracking_settings":{"enable_tracking":false}}}`,
			expected: notifuse_mjml.TrackingSettings{
				TrackingMode: notifuse_mjml.TrackingModeDisabled,
			},
		},
		{
			name: "an explicit inherit still clears the stored opt-out",
			body: `{"workspace_id":"test-workspace","id":"%s","updates":{"tracking_settings":{"enable_tracking":true,"tracking_mode":"inherit","utm_source":"welcome"}}}`,
			expected: notifuse_mjml.TrackingSettings{
				EnableTracking: true,
				UTMSource:      "welcome",
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			defer ctrl.Finish()

			mockRepo := mocks.NewMockTransactionalNotificationRepository(ctrl)
			mockAuthService := mocks.NewMockAuthService(ctrl)
			mockLogger := pkgmocks.NewMockLogger(ctrl)
			mockLogger.EXPECT().WithFields(gomock.Any()).Return(mockLogger).AnyTimes()
			mockLogger.EXPECT().WithField(gomock.Any(), gomock.Any()).Return(mockLogger).AnyTimes()
			mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()
			mockLogger.EXPECT().Info(gomock.Any()).AnyTimes()
			mockLogger.EXPECT().Error(gomock.Any()).AnyTimes()

			var req domain.UpdateTransactionalRequest
			require.NoError(t, json.Unmarshal([]byte(fmt.Sprintf(tc.body, notificationID)), &req))
			require.NoError(t, req.Validate())

			mockAuthService.EXPECT().
				AuthenticateUserForWorkspace(gomock.Any(), workspace).
				Return(ctx, &domain.User{ID: "user-123"}, &domain.UserWorkspace{
					UserID:      "user-123",
					WorkspaceID: workspace,
					Role:        "member",
					Permissions: domain.UserPermissions{
						domain.PermissionResourceTransactional: {Read: true, Write: true},
					},
				}, nil)
			mockRepo.EXPECT().
				Get(gomock.Any(), workspace, notificationID).
				Return(newStoredNotification(), nil)

			// Asserted against the case's own literal rather than the fixture: the
			// service mutates the very notification the repository handed it.
			mockRepo.EXPECT().
				Update(gomock.Any(), workspace, gomock.Any()).
				DoAndReturn(func(_ context.Context, _ string, notif *domain.TransactionalNotification) error {
					assert.Equal(t, tc.expected, notif.TrackingSettings)
					assert.Equal(t, "Original Description", notif.Description,
						"a field the body never mentioned still stands")
					return nil
				})

			service := &TransactionalNotificationService{
				transactionalRepo: mockRepo,
				logger:            mockLogger,
				apiEndpoint:       "https://api.example.com",
				authService:       mockAuthService,
			}

			result, err := service.UpdateNotification(ctx, workspace, req.ID, req.Updates)
			require.NoError(t, err)
			require.NotNil(t, result)
			assert.Equal(t, tc.expected, result.TrackingSettings)
		})
	}
}

// testTemplateFixture is the service that sends the test of a template, with what is compiled, sent
// and recorded. Its caller may send, and nothing else.
type testTemplateFixture struct {
	svc             *TransactionalNotificationService
	templateService *mocks.MockTemplateService
	contactService  *mocks.MockContactService
	listRepo        *mocks.MockListRepository
	emailService    *mocks.MockEmailServiceInterface
	recorder        *mocks.MockTestSendRecorder

	workspace   *domain.Workspace
	template    *domain.Template
	permissions domain.UserPermissions
	language    string
	upsert      domain.UpsertContactOperation
	response    *domain.CompileTemplateResponse

	authError, templateError, workspaceError, recordError error

	reads    int // of the template and of the workspace
	compiled *domain.CompileTemplateRequest
	sent     *domain.SendEmailProviderRequest
	recorded *domain.MessageHistory
}

const (
	testListWorkspaceID   = "test-workspace"
	testListTemplateID    = "tpl-1"
	testListIntegrationID = "integration-1"
	testListSenderID      = "sender-1"
)

func testTemplateTree(id string) notifuse_mjml.EmailBlock {
	return &notifuse_mjml.MJMLBlock{BaseBlock: notifuse_mjml.NewBaseBlock(id, notifuse_mjml.MJMLComponentMjml)}
}

func newTestTemplateFixture(t *testing.T) *testTemplateFixture {
	t.Helper()
	ctrl := gomock.NewController(t)
	logger := pkgmocks.NewMockLogger(ctrl)
	logger.EXPECT().WithFields(gomock.Any()).Return(logger).AnyTimes()
	logger.EXPECT().WithField(gomock.Any(), gomock.Any()).Return(logger).AnyTimes()
	logger.EXPECT().Warn(gomock.Any()).AnyTimes()

	html := "<html><body>Hello</body></html>"
	f := &testTemplateFixture{
		templateService: mocks.NewMockTemplateService(ctrl),
		contactService:  mocks.NewMockContactService(ctrl),
		listRepo:        mocks.NewMockListRepository(ctrl),
		emailService:    mocks.NewMockEmailServiceInterface(ctrl),
		recorder:        mocks.NewMockTestSendRecorder(ctrl),
		permissions:     sendOnly(),
		response:        &domain.CompileTemplateResponse{Success: true, HTML: &html},
		workspace: &domain.Workspace{
			ID:       testListWorkspaceID,
			Settings: domain.WorkspaceSettings{SecretKey: "test-secret-key"},
			Integrations: []domain.Integration{{ID: testListIntegrationID, Type: "email", EmailProvider: domain.EmailProvider{
				Kind: domain.EmailProviderKindSparkPost,
				Senders: []domain.EmailSender{
					{ID: "other", Email: "other@example.com", Name: "Other", IsDefault: true},
					{ID: testListSenderID, Email: "sender@example.com", Name: "Sender"},
				},
			}}},
		},
		template: &domain.Template{ID: testListTemplateID, Email: &domain.EmailTemplate{Subject: "Hello", VisualEditorTree: testTemplateTree("root")}},
	}
	auth := mocks.NewMockAuthService(ctrl)
	auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), testListWorkspaceID).
		DoAndReturn(func(ctx context.Context, _ string) (context.Context, *domain.User, *domain.UserWorkspace, error) {
			return ctx, &domain.User{ID: "user-1"}, &domain.UserWorkspace{Role: "member", Permissions: f.permissions}, f.authError
		})
	f.templateService.EXPECT().GetTemplateByID(gomock.Any(), testListWorkspaceID, testListTemplateID, int64(0)).
		DoAndReturn(func(context.Context, string, string, int64) (*domain.Template, error) {
			f.reads++
			return f.template, f.templateError
		}).AnyTimes()
	workspaces := mocks.NewMockWorkspaceRepository(ctrl)
	workspaces.EXPECT().GetByID(gomock.Any(), testListWorkspaceID).DoAndReturn(func(context.Context, string) (*domain.Workspace, error) {
		f.reads++
		return f.workspace, f.workspaceError
	}).AnyTimes()
	f.svc = NewTransactionalNotificationService(mocks.NewMockTransactionalNotificationRepository(ctrl), f.templateService,
		f.contactService, f.emailService, auth, logger, workspaces, f.listRepo, "https://api.example.com")
	f.svc.SetTestSendRecorder(f.recorder)
	return f
}

// expectSend expects a test sent to recipient and recorded. When contactFound is false the upsert
// gives no contact back.
func (f *testTemplateFixture) expectSend(recipient string, contactFound bool) {
	normalized := domain.NormalizeEmail(recipient)
	operation := domain.UpsertContactOperation{Email: normalized, Action: domain.UpsertContactOperationUpdate}
	if contactFound {
		operation.Contact = &domain.Contact{Email: normalized}
	}
	f.expectSendAfterUpsert(operation)
}

// expectSendAfterUpsert expects a test sent and recorded, the contact upsert answering operation.
func (f *testTemplateFixture) expectSendAfterUpsert(operation domain.UpsertContactOperation) {
	f.upsert = operation
	f.expectCompiled()
	f.emailService.EXPECT().SendEmail(gomock.Any(), gomock.Any(), false).
		DoAndReturn(func(_ context.Context, req domain.SendEmailProviderRequest, _ bool) error {
			f.sent = &req
			return nil
		})
	f.recorder.EXPECT().RecordTestSend(gomock.Any(), testListWorkspaceID, "test-secret-key", testListIntegrationID, gomock.Any()).
		DoAndReturn(func(_ context.Context, _, _, _ string, m *domain.MessageHistory) error {
			f.recorded = m
			return f.recordError
		})
}

// expectCompiled expects the contact to be written, by its email alone and past the contacts
// rights, then the template to be compiled unless the upsert failed.
func (f *testTemplateFixture) expectCompiled() {
	f.contactService.EXPECT().UpsertContact(gomock.Any(), testListWorkspaceID, gomock.Any()).
		DoAndReturn(func(ctx context.Context, _ string, contact *domain.Contact, _ ...domain.ContactUpsertOption) domain.UpsertContactOperation {
			if ctx.Value(domain.SystemCallKey) == nil || !reflect.DeepEqual(contact, &domain.Contact{Email: contact.Email}) {
				return domain.UpsertContactOperation{Action: domain.UpsertContactOperationError, Error: "the test must write the email alone, as a system call"}
			}
			return f.upsert
		})
	if f.upsert.Action == domain.UpsertContactOperationError {
		return
	}
	f.templateService.EXPECT().CompileTemplate(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, req domain.CompileTemplateRequest) (*domain.CompileTemplateResponse, error) {
			f.compiled = &req
			return f.response, nil
		})
}

func (f *testTemplateFixture) call(recipient, listID string, omitHeader bool, opts domain.EmailOptions) error {
	return f.svc.TestTemplate(context.Background(), testListWorkspaceID, testListTemplateID, testListIntegrationID,
		testListSenderID, recipient, f.language, listID, omitHeader, opts)
}

func TestTransactionalNotificationService_TestTemplate_WithList(t *testing.T) {
	newsletter := &domain.List{ID: "newsletter", Name: "Monthly news"}

	t.Run("a list puts its real links and the List-Unsubscribe header on the test", func(t *testing.T) {
		f := newTestTemplateFixture(t)
		f.permissions[domain.PermissionResourceLists] = domain.ResourcePermissions{Read: true}
		f.listRepo.EXPECT().GetListByID(gomock.Any(), testListWorkspaceID, "newsletter").Return(newsletter, nil)
		f.expectSend("tester@example.com", true)

		require.NoError(t, f.call("tester@example.com", "newsletter", false, domain.EmailOptions{}))

		require.NotNil(t, f.compiled)
		data := f.compiled.TemplateData
		list, ok := data["list"].(domain.MapOfAny)
		require.True(t, ok, "template data should carry the list")
		assert.Equal(t, "newsletter", list["id"])
		assert.Equal(t, "Monthly news", list["name"])

		unsubscribe, err := url.Parse(data["unsubscribe_url"].(string))
		require.NoError(t, err)
		assert.Equal(t, "newsletter", unsubscribe.Query().Get("lid"))
		assert.Equal(t, "Monthly news", unsubscribe.Query().Get("lname"))
		assert.NotEmpty(t, data["confirm_subscription_url"])

		require.NotNil(t, f.sent)
		header, err := url.Parse(f.sent.EmailOptions.ListUnsubscribeURL)
		require.NoError(t, err)
		assert.Equal(t, "/unsubscribe-oneclick", header.Path)
		assert.Equal(t, "newsletter", header.Query().Get("lids"))
		assert.Equal(t, data["oneclick_unsubscribe_url"], f.sent.EmailOptions.ListUnsubscribeURL)

		require.NotNil(t, f.recorded)
		require.NotNil(t, f.recorded.ListID)
		assert.Equal(t, "newsletter", *f.recorded.ListID)
	})

	t.Run("an unknown or deleted list is refused before anything is sent", func(t *testing.T) {
		f := newTestTemplateFixture(t)
		f.permissions[domain.PermissionResourceLists] = domain.ResourcePermissions{Read: true}
		f.listRepo.EXPECT().GetListByID(gomock.Any(), testListWorkspaceID, "gone").
			Return(nil, &domain.ErrListNotFound{Message: "list not found"})

		err := f.call("tester@example.com", "gone", false, domain.EmailOptions{})

		var notFound *domain.ErrListNotFound
		require.ErrorAs(t, err, &notFound)
		assert.Nil(t, f.sent)
		assert.Nil(t, f.recorded)
	})

	t.Run("a list needs lists:read", func(t *testing.T) {
		f := newTestTemplateFixture(t)

		err := f.call("tester@example.com", "newsletter", false, domain.EmailOptions{})

		var permErr *domain.PermissionError
		require.ErrorAs(t, err, &permErr)
		assert.Equal(t, domain.PermissionResourceLists, permErr.Resource)
		assert.Nil(t, f.sent)
	})

	t.Run("without a list the test keeps the placeholder list and no header", func(t *testing.T) {
		f := newTestTemplateFixture(t)
		f.expectSend("Tester@Example.com", false)

		require.NoError(t, f.call("Tester@Example.com", "", false, domain.EmailOptions{}))

		require.NotNil(t, f.compiled)
		list, ok := f.compiled.TemplateData["list"].(domain.MapOfAny)
		require.True(t, ok, "template data should carry the placeholder list")
		assert.Equal(t, "foo", list["id"])
		assert.Equal(t, "bar", list["name"])

		require.NotNil(t, f.sent)
		assert.Empty(t, f.sent.EmailOptions.ListUnsubscribeURL)
		require.NotNil(t, f.recorded)
		assert.Nil(t, f.recorded.ListID)
		assert.Equal(t, "tester@example.com", f.recorded.ContactEmail)
	})

	t.Run("a caller's list_unsubscribe_url is replaced by the list's", func(t *testing.T) {
		f := newTestTemplateFixture(t)
		f.permissions[domain.PermissionResourceLists] = domain.ResourcePermissions{Read: true}
		f.listRepo.EXPECT().GetListByID(gomock.Any(), testListWorkspaceID, "newsletter").Return(newsletter, nil)
		f.expectSend("tester@example.com", true)

		opts := domain.EmailOptions{ListUnsubscribeURL: "https://elsewhere.example.com/unsub"}
		require.NoError(t, f.call("tester@example.com", "newsletter", false, opts))

		require.NotNil(t, f.sent)
		assert.Equal(t, f.compiled.TemplateData["oneclick_unsubscribe_url"], f.sent.EmailOptions.ListUnsubscribeURL)
	})

	t.Run("omitting the header keeps the list's links and sends no header", func(t *testing.T) {
		f := newTestTemplateFixture(t)
		f.permissions[domain.PermissionResourceLists] = domain.ResourcePermissions{Read: true}
		f.listRepo.EXPECT().GetListByID(gomock.Any(), testListWorkspaceID, "newsletter").Return(newsletter, nil)
		f.expectSend("tester@example.com", true)

		opts := domain.EmailOptions{ListUnsubscribeURL: "https://elsewhere.example.com/unsub"}
		require.NoError(t, f.call("tester@example.com", "newsletter", true, opts))

		require.NotNil(t, f.compiled)
		assert.NotEmpty(t, f.compiled.TemplateData["unsubscribe_url"])
		require.NotNil(t, f.sent)
		assert.Empty(t, f.sent.EmailOptions.ListUnsubscribeURL)
		require.NotNil(t, f.recorded.ListID)
		assert.Equal(t, "newsletter", *f.recorded.ListID)
	})

	for _, contactFound := range []bool{true, false} {
		name := "an address typed with capitals is recorded as the link's address (contact found)"
		if !contactFound {
			name = "an address typed with capitals is recorded as the link's address (fallback contact)"
		}
		t.Run(name, func(t *testing.T) {
			f := newTestTemplateFixture(t)
			f.permissions[domain.PermissionResourceLists] = domain.ResourcePermissions{Read: true}
			f.listRepo.EXPECT().GetListByID(gomock.Any(), testListWorkspaceID, "newsletter").Return(newsletter, nil)
			f.expectSend("Tester@Example.com", contactFound)

			require.NoError(t, f.call("Tester@Example.com", "newsletter", false, domain.EmailOptions{}))

			require.NotNil(t, f.recorded)
			assert.Equal(t, "tester@example.com", f.recorded.ContactEmail)
			header, err := url.Parse(f.sent.EmailOptions.ListUnsubscribeURL)
			require.NoError(t, err)
			assert.Equal(t, f.recorded.ContactEmail, header.Query().Get("email"))
			assert.Equal(t, "Tester@Example.com", f.sent.To, "the provider still gets the address as typed")
		})
	}
}

func TestTransactionalNotificationService_ValidityDuration(t *testing.T) {
	ctrl := gomock.NewController(t)
	repo, templates, auth := mocks.NewMockTransactionalNotificationRepository(ctrl), mocks.NewMockTemplateService(ctrl), mocks.NewMockAuthService(ctrl)
	svc := &TransactionalNotificationService{transactionalRepo: repo, templateService: templates, authService: auth, logger: logger.NewLoggerWithLevel("disabled")}
	permissions := domain.UserPermissions{domain.PermissionResourceTransactional: {Read: true, Write: true}}
	auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), "ws").Return(context.Background(), &domain.User{ID: "u"}, &domain.UserWorkspace{UserID: "u", WorkspaceID: "ws", Role: "member", Permissions: permissions}, nil).AnyTimes()
	templates.EXPECT().GetTemplateByID(gomock.Any(), "ws", "tpl", gomock.Any()).Return(&domain.Template{ID: "tpl"}, nil).AnyTimes()

	repo.EXPECT().Create(gomock.Any(), "ws", gomock.Any()).Return(nil)
	created, err := svc.CreateNotification(context.Background(), "ws", domain.TransactionalNotificationCreateParams{
		ID: "codes", Name: "Codes", Channels: domain.ChannelTemplates{domain.TransactionalChannelEmail: {TemplateID: "tpl"}}, ValidityDuration: 600,
	})
	require.NoError(t, err)
	assert.Equal(t, 600, created.ValidityDuration)

	// An integration manages the notification: how long its emails wait is still the workspace's choice.
	managedBy, none, longer := "supabase", 0, 900
	for name, tt := range map[string]struct {
		given *int
		want  int
	}{"not given": {nil, 600}, "another": {&longer, 900}, "the one of the engine": {&none, 0}} {
		stored := &domain.TransactionalNotification{ID: "codes", Name: "Codes", IntegrationID: &managedBy, ValidityDuration: 600}
		repo.EXPECT().Get(gomock.Any(), "ws", "codes").Return(stored, nil)
		repo.EXPECT().Update(gomock.Any(), "ws", gomock.Any()).Return(nil)
		description := "Sign-in codes"
		updated, err := svc.UpdateNotification(context.Background(), "ws", "codes", domain.TransactionalNotificationUpdateParams{Description: &description, ValidityDuration: tt.given})
		require.NoError(t, err, name)
		assert.Equal(t, tt.want, updated.ValidityDuration, name)
	}
}
