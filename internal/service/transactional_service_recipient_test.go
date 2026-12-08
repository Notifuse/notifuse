package service

import (
	"context"
	"testing"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/golang/mock/gomock"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// A key without contacts:write designates the recipient by its email alone: an id or an
// external_id in the body is neither looked up nor written. Without an email, such a send
// designates nobody, and says so as a request to correct, before any contact is touched.
func TestSendNotificationWithoutContactsWriteAndWithoutEmailAsksForAnEmail(t *testing.T) {
	const workspaceID = "test-workspace"
	notificationID := uuid.New().String()

	for name, contact := range map[string]*domain.Contact{
		"an external_id alone": {ExternalID: &domain.NullableString{String: "crm-42"}},
		"an id alone":          {ID: uuid.New().String()},
		"blank email":          {Email: "  ", ExternalID: &domain.NullableString{String: "crm-42"}},
	} {
		t.Run(name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			service, m := newSendOnlyTestService(t, ctrl)
			user := &domain.UserWorkspace{UserID: "api-key-user", WorkspaceID: workspaceID, Role: "member",
				Permissions: domain.UserPermissions{domain.PermissionResourceTransactional: {Write: true}}}
			m.authService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).
				Return(context.Background(), &domain.User{ID: "api-key-user"}, user, nil)
			m.workspaceRepo.EXPECT().GetByID(gomock.Any(), workspaceID).Return(&domain.Workspace{
				ID:       workspaceID,
				Settings: domain.WorkspaceSettings{SecretKey: "test-secret-key"},
			}, nil).AnyTimes()
			m.repo.EXPECT().Get(gomock.Any(), workspaceID, notificationID).Return(&domain.TransactionalNotification{
				ID:       notificationID,
				Channels: map[domain.TransactionalChannel]domain.ChannelTemplate{domain.TransactionalChannelEmail: {TemplateID: "template-1"}},
			}, nil).AnyTimes()
			m.contactService.EXPECT().UpsertContact(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
			m.emailService.EXPECT().SendEmailForTemplate(gomock.Any(), gomock.Any()).Times(0)

			_, err := service.SendNotification(context.Background(), workspaceID, domain.TransactionalNotificationSendParams{
				ID:      notificationID,
				Contact: contact,
			})
			require.ErrorIs(t, err, domain.ErrContactEmailRequired)
		})
	}
}

// An id that is not a UUID can be no contact's: a key that may designate a contact by its id
// is refused before any contact is touched.
func TestSendNotificationWithContactsWriteRefusesAnIDThatIsNotAUUID(t *testing.T) {
	const workspaceID = "test-workspace"
	notificationID := uuid.New().String()
	ctrl := gomock.NewController(t)
	service, m := newSendOnlyTestService(t, ctrl)
	user := &domain.UserWorkspace{UserID: "api-key-user", WorkspaceID: workspaceID, Role: "member",
		Permissions: domain.UserPermissions{
			domain.PermissionResourceTransactional: {Write: true},
			domain.PermissionResourceContacts:      {Read: true, Write: true},
		}}
	m.authService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), workspaceID).
		Return(context.Background(), &domain.User{ID: "api-key-user"}, user, nil)
	m.workspaceRepo.EXPECT().GetByID(gomock.Any(), workspaceID).Return(&domain.Workspace{
		ID: workspaceID, Settings: domain.WorkspaceSettings{SecretKey: "test-secret-key"},
	}, nil).AnyTimes()
	m.repo.EXPECT().Get(gomock.Any(), workspaceID, notificationID).Return(&domain.TransactionalNotification{
		ID:       notificationID,
		Channels: map[domain.TransactionalChannel]domain.ChannelTemplate{domain.TransactionalChannelEmail: {TemplateID: "template-1"}},
	}, nil).AnyTimes()
	m.contactService.EXPECT().UpsertContact(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
	m.emailService.EXPECT().SendEmailForTemplate(gomock.Any(), gomock.Any()).Times(0)

	_, err := service.SendNotification(context.Background(), workspaceID, domain.TransactionalNotificationSendParams{
		ID:      notificationID,
		Contact: &domain.Contact{ID: "crm-42", Email: "ann@example.com"},
	})
	require.ErrorIs(t, err, domain.ErrContactIDNotUUID)
}
