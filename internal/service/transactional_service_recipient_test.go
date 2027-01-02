package service

import (
	"context"
	"testing"

	"github.com/golang/mock/gomock"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	"github.com/Notifuse/notifuse/internal/service/sending"
)

// notificationFixture is the service of the notifications with the real engine behind it, up to the
// database: what the engine would read and write is kept here.
type notificationFixture struct {
	*sendingBuilderFixture
	sending.AdmissionStore // a call to a method that is not written below panics

	service      *TransactionalNotificationService
	notification *domain.TransactionalNotification
	permissions  domain.UserPermissions
	keyError     error

	// taken is what the engine stored, and build what the last email was built from.
	taken []domain.SendAdmission
	build sending.BuildRequest
}

var (
	_ sending.AdmissionStore = (*notificationFixture)(nil)
	_ sending.Builder        = (*notificationFixture)(nil)
	_ sending.Hints          = (*notificationFixture)(nil)
)

func sendAndContacts() domain.UserPermissions {
	return domain.UserPermissions{domain.PermissionResourceTransactional: {Write: true}, domain.PermissionResourceContacts: {Read: true, Write: true}}
}

func sendOnly() domain.UserPermissions {
	return domain.UserPermissions{domain.PermissionResourceTransactional: {Write: true}}
}

// newNotificationFixture returns a workspace that holds the notification "order" and one contact,
// for a caller who may send and write the contacts.
func newNotificationFixture(t *testing.T) *notificationFixture {
	t.Helper()
	ctrl := gomock.NewController(t)
	f := &notificationFixture{
		sendingBuilderFixture: newSendingBuilderFixture(t, domain.TemplateCategoryTransactional),
		permissions:           sendAndContacts(),
		notification: &domain.TransactionalNotification{
			ID: "order", Channels: domain.ChannelTemplates{domain.TransactionalChannelEmail: {TemplateID: "tpl"}},
		},
	}
	notifications := mocks.NewMockTransactionalNotificationRepository(ctrl)
	notifications.EXPECT().Get(gomock.Any(), "ws", gomock.Any()).DoAndReturn(func(_ context.Context, _, id string) (*domain.TransactionalNotification, error) {
		if id != f.notification.ID {
			return nil, &domain.ErrNotFound{Entity: "transactional_notification", ID: id}
		}
		return f.notification, nil
	}).AnyTimes()
	service, m := newSendOnlyTestService(t, ctrl)
	m.authService.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), "ws").DoAndReturn(func(ctx context.Context, _ string) (context.Context, *domain.User, *domain.UserWorkspace, error) {
		return ctx, &domain.User{ID: "key"}, &domain.UserWorkspace{Role: "member", Permissions: f.permissions}, nil
	}).AnyTimes()
	service.SetDirectSender(sending.NewAdmission(f, f, f.email.workspaceRepo, notifications, f, f.email.logger, sending.AdmissionConfig{SecretKey: referenceSecret}))
	f.service = service
	return f
}

func (f *notificationFixture) Build(ctx context.Context, request sending.BuildRequest) (*sending.BuiltEmail, error) {
	f.build = request
	return f.sendingBuilderFixture.Build(ctx, request)
}

// PreviewContact answers for a workspace whose only contact is f.contact.
func (f *notificationFixture) PreviewContact(_ context.Context, _ string, given *domain.Contact, emailOnly bool) (domain.SendContactPreview, error) {
	contact := *given
	if emailOnly {
		contact = domain.Contact{Email: given.Email}
	}
	lookup := domain.ContactUpsertLookup{ID: contact.ID, Email: domain.NormalizeEmail(contact.Email)}
	if contact.ExternalID != nil {
		lookup.ExternalID = contact.ExternalID.String
		if f.contact.ExternalID != nil && f.contact.ExternalID.String == lookup.ExternalID {
			lookup.ByExternalID = f.contact.ID
		}
	}
	if contact.ID == f.contact.ID {
		lookup.ByID = f.contact.ID
	}
	if lookup.Email == f.contact.Email {
		lookup.ByEmail = f.contact.ID
	}
	preview := domain.SendContactPreview{Lookup: lookup, Contact: &contact}
	if lookup.ByID+lookup.ByEmail+lookup.ByExternalID != "" {
		stored := *f.contact
		if !emailOnly {
			stored.Merge(&contact)
		}
		preview.Contact = &stored
	}
	return preview, nil
}

func (f *notificationFixture) ExternalIDState(context.Context, string, string) (domain.SendKeyState, error) {
	return domain.SendKeyState{}, f.keyError
}

func (f *notificationFixture) CountWaiting(context.Context, string, int) (int, error) { return 0, nil }

func (f *notificationFixture) NotificationSettings(context.Context, string, string) (domain.SendNotificationSettings, error) {
	return domain.SendNotificationSettings{}, nil
}

func (f *notificationFixture) Admit(_ context.Context, _ string, admission domain.SendAdmission) (domain.DirectSendResult, error) {
	f.taken = append(f.taken, admission)
	return domain.DirectSendResult{MessageID: admission.Request.ID}, nil
}

func (f *notificationFixture) WorkAdded(context.Context, string, domain.SendRole) error { return nil }

// A send that designates nobody, or several contacts, is refused as a request to correct, before
// any contact is written. A key without contacts:write designates its recipient by the email alone:
// an id or an external_id beside it is not read.
func TestSendNotificationRefusesAContactItCannotDesignate(t *testing.T) {
	externalID := func(id string) *domain.NullableString { return &domain.NullableString{String: id} }
	for name, tt := range map[string]struct {
		permissions domain.UserPermissions
		contact     domain.Contact
		want        error
	}{
		"email only, an external_id alone": {sendOnly(), domain.Contact{ExternalID: externalID("crm-1")}, domain.ErrContactEmailRequired},
		"email only, an id alone":          {sendOnly(), domain.Contact{ID: referenceContactID}, domain.ErrContactEmailRequired},
		"email only, a blank email":        {sendOnly(), domain.Contact{Email: "  ", ExternalID: externalID("crm-1")}, domain.ErrContactEmailRequired},
		"an external_id nobody has":        {sendAndContacts(), domain.Contact{ExternalID: externalID("crm-2")}, domain.ErrContactEmailRequired},
		"an id that is not a UUID":         {sendAndContacts(), domain.Contact{ID: "crm-1", Email: "ada@example.com"}, domain.ErrContactIDNotUUID},
		"an id nobody has":                 {sendAndContacts(), domain.Contact{ID: uuid.New().String(), Email: "ada@example.com"}, domain.ErrContactNotFound},
	} {
		t.Run(name, func(t *testing.T) {
			f := newNotificationFixture(t)
			f.contact.ExternalID = externalID("crm-1")
			f.permissions = tt.permissions
			id, err := f.service.SendNotification(context.Background(), "ws", domain.TransactionalNotificationSendParams{ID: "order", Contact: &tt.contact})
			require.ErrorIs(t, err, tt.want)
			assert.Empty(t, id)
			assert.Empty(t, f.taken)
		})
	}
}

// The recipient is the contact as the send leaves it: found by any identifier the caller may use, at
// the address it has from now on, and with the fields the caller did not give.
func TestSendNotificationGoesToTheContactItDesignates(t *testing.T) {
	externalID := &domain.NullableString{String: "crm-1"}
	for name, tt := range map[string]struct {
		permissions domain.UserPermissions
		contact     domain.Contact
		to          string
	}{
		"by its email":                               {sendAndContacts(), domain.Contact{Email: "Ada@Example.com"}, "ada@example.com"},
		"by its external_id alone":                   {sendAndContacts(), domain.Contact{ExternalID: externalID}, "ada@example.com"},
		"by its id, with another address":            {sendAndContacts(), domain.Contact{ID: referenceContactID, Email: "new@example.com"}, "new@example.com"},
		"by its email, for a key that can only send": {sendOnly(), domain.Contact{Email: "ada@example.com"}, "ada@example.com"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newNotificationFixture(t)
			f.contact.ExternalID, f.permissions = externalID, tt.permissions
			_, err := f.service.SendNotification(context.Background(), "ws", domain.TransactionalNotificationSendParams{ID: "order", Contact: &tt.contact})
			require.NoError(t, err)
			require.Len(t, f.taken, 1)
			assert.Equal(t, referenceContactID, f.build.Contact.ID)
			built, err := f.sendingBuilderFixture.Build(context.Background(), f.build)
			require.NoError(t, err)
			assert.Equal(t, tt.to, built.Request.To)
			assert.Contains(t, built.Request.Subject, "for Ada", "the stored first name")
		})
	}
}
