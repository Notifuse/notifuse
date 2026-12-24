package service

import (
	"context"
	"errors"
	"testing"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	pkgmocks "github.com/Notifuse/notifuse/pkg/mocks"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A send goes to the contact its upsert wrote. The request may designate that contact by
// another identifier, or change its address: reading it back by the request's email would
// then find nobody, or somebody else.
func TestTransactionalNotificationService_SendNotification_SendsToTheContactTheUpsertReturned(t *testing.T) {
	const (
		workspaceID    = "test-workspace"
		notificationID = "order_confirmation"
		contactID      = "00000000-0000-4000-8000-000000000042"
	)
	notification := &domain.TransactionalNotification{
		ID: notificationID,
		Channels: map[domain.TransactionalChannel]domain.ChannelTemplate{
			domain.TransactionalChannelEmail: {TemplateID: "tpl-1"},
		},
	}
	workspaceObj := &domain.Workspace{
		ID: workspaceID,
		Settings: domain.WorkspaceSettings{
			TransactionalEmailProviderID: "integration-1",
			SecretKey:                    "test-secret-key",
		},
		Integrations: []domain.Integration{{
			ID:   "integration-1",
			Type: "email",
			EmailProvider: domain.EmailProvider{
				Kind:      domain.EmailProviderKindSparkPost,
				Senders:   []domain.EmailSender{domain.NewEmailSender("test@example.com", "Test Sender")},
				SparkPost: &domain.SparkPostSettings{EncryptedAPIKey: "encrypted-api-key"},
			},
		}},
	}

	type fixture struct {
		service  *TransactionalNotificationService
		contacts *mocks.MockContactService
		email    *mocks.MockEmailServiceInterface
	}
	setup := func(t *testing.T) fixture {
		ctrl := gomock.NewController(t)
		logger := pkgmocks.NewMockLogger(ctrl)
		logger.EXPECT().WithFields(gomock.Any()).Return(logger).AnyTimes()
		logger.EXPECT().WithField(gomock.Any(), gomock.Any()).Return(logger).AnyTimes()
		logger.EXPECT().Info(gomock.Any()).AnyTimes()
		logger.EXPECT().Error(gomock.Any()).AnyTimes()

		workspaceRepo := mocks.NewMockWorkspaceRepository(ctrl)
		workspaceRepo.EXPECT().GetByID(gomock.Any(), workspaceID).Return(workspaceObj, nil)
		repo := mocks.NewMockTransactionalNotificationRepository(ctrl)
		repo.EXPECT().Get(gomock.Any(), workspaceID, notificationID).Return(notification, nil)

		f := fixture{
			contacts: mocks.NewMockContactService(ctrl),
			email:    mocks.NewMockEmailServiceInterface(ctrl),
		}
		f.service = &TransactionalNotificationService{
			transactionalRepo:  repo,
			messageHistoryRepo: mocks.NewMockMessageHistoryRepository(ctrl),
			contactService:     f.contacts,
			emailService:       f.email,
			logger:             logger,
			workspaceRepo:      workspaceRepo,
			apiEndpoint:        "https://api.example.com",
		}
		return f
	}
	ctx := context.WithValue(context.Background(), domain.SystemCallKey, true)
	requested := &domain.Contact{Email: "old@example.com"}
	params := domain.TransactionalNotificationSendParams{ID: notificationID, Contact: requested}
	stored := &domain.Contact{ID: contactID, Email: "new@example.com"}

	t.Run("the contact the upsert carries is the recipient", func(t *testing.T) {
		f := setup(t)
		f.contacts.EXPECT().UpsertContact(gomock.Any(), workspaceID, gomock.Any()).
			Return(domain.UpsertContactOperation{
				ContactID: contactID, Contact: stored, Email: stored.Email, Action: domain.UpsertContactOperationUpdate,
			})
		f.email.EXPECT().SendEmailForTemplate(gomock.Any(), gomock.Any()).
			DoAndReturn(func(_ context.Context, request domain.SendEmailRequest) error {
				require.NotNil(t, request.Contact)
				assert.Equal(t, contactID, request.Contact.ID)
				assert.Equal(t, "new@example.com", request.Contact.Email, "the stored address, not the request's")
				return nil
			})

		_, err := f.service.SendNotification(ctx, workspaceID, params)
		require.NoError(t, err)
	})

	t.Run("without it the contact is read by the id the upsert returned", func(t *testing.T) {
		f := setup(t)
		f.contacts.EXPECT().UpsertContact(gomock.Any(), workspaceID, gomock.Any()).
			Return(domain.UpsertContactOperation{
				ContactID: contactID, Email: stored.Email, Action: domain.UpsertContactOperationUpdate,
			})
		f.contacts.EXPECT().GetContactByID(gomock.Any(), workspaceID, contactID).
			DoAndReturn(func(ctx context.Context, _ string, _ string) (*domain.Contact, error) {
				assert.Equal(t, true, ctx.Value(domain.SystemCallKey), "read with the scope of the upsert")
				return stored, nil
			})
		f.email.EXPECT().SendEmailForTemplate(gomock.Any(), gomock.Any()).
			DoAndReturn(func(_ context.Context, request domain.SendEmailRequest) error {
				require.NotNil(t, request.Contact)
				assert.Equal(t, contactID, request.Contact.ID)
				assert.Equal(t, "new@example.com", request.Contact.Email)
				return nil
			})

		_, err := f.service.SendNotification(ctx, workspaceID, params)
		require.NoError(t, err)
	})

	t.Run("a contact gone between the upsert and the read sends nothing", func(t *testing.T) {
		f := setup(t)
		f.contacts.EXPECT().UpsertContact(gomock.Any(), workspaceID, gomock.Any()).
			Return(domain.UpsertContactOperation{
				ContactID: contactID, Email: stored.Email, Action: domain.UpsertContactOperationUpdate,
			})
		f.contacts.EXPECT().GetContactByID(gomock.Any(), workspaceID, contactID).
			Return(nil, errors.New("contact not found"))
		f.email.EXPECT().SendEmailForTemplate(gomock.Any(), gomock.Any()).Times(0)

		messageID, err := f.service.SendNotification(ctx, workspaceID, params)
		require.Error(t, err)
		assert.Empty(t, messageID)
		assert.Contains(t, err.Error(), "contact not found after upsert")
	})
}

// The history of a test send names the contact the upsert wrote, under its stored address.
func TestTransactionalNotificationService_TestTemplate_NamesItsContact(t *testing.T) {
	const contactID = "00000000-0000-4000-8000-000000000042"

	for name, operation := range map[string]domain.UpsertContactOperation{
		"the upsert carries the contact": {
			ContactID: contactID,
			Contact:   &domain.Contact{ID: contactID, Email: "tester@example.com"},
			Email:     "tester@example.com",
			Action:    domain.UpsertContactOperationUpdate,
		},
		"the upsert carries only its id": {
			ContactID: contactID,
			Email:     "tester@example.com",
			Action:    domain.UpsertContactOperationCreate,
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newTestTemplateListFixture(t)
			f.authenticate(false)
			f.expectSendAfterUpsert(operation)

			require.NoError(t, f.call("Tester@Example.com", "", false, domain.EmailOptions{}))

			require.NotNil(t, f.recorded)
			assert.Equal(t, "tester@example.com", f.recorded.ContactEmail)
			require.NotNil(t, f.recorded.ContactID)
			assert.Equal(t, contactID, *f.recorded.ContactID)
		})
	}

	t.Run("an upsert result without contact or id names no contact", func(t *testing.T) {
		f := newTestTemplateListFixture(t)
		f.authenticate(false)
		f.expectSendAfterUpsert(domain.UpsertContactOperation{
			Email: "tester@example.com", Action: domain.UpsertContactOperationUpdate,
		})

		require.NoError(t, f.call("Tester@Example.com", "", false, domain.EmailOptions{}))

		require.NotNil(t, f.recorded)
		assert.Equal(t, "tester@example.com", f.recorded.ContactEmail)
		assert.Nil(t, f.recorded.ContactID)
	})
}

// The test of a template shows the contact's companies, as a real send does, and reads them
// only when the template shows them.
func TestTransactionalNotificationService_TestTemplate_ShowsTheCompanies(t *testing.T) {
	const contactID = "00000000-0000-4000-8000-000000000042"
	preview := "{{ contact.company.name }}"
	acme := map[string][]domain.TemplateCompany{contactID: {{ID: "co1", Name: "Acme"}}}

	for name, tc := range map[string]struct {
		subject string
		options domain.EmailOptions
		found   map[string][]domain.TemplateCompany
		err     error
		reads   int
		company interface{}
	}{
		"in the template":                 {subject: "For {{ contact.company.name }}", found: acme, reads: 1, company: "Acme"},
		"in the preview of the test":      {subject: "Hello", options: domain.EmailOptions{SubjectPreview: &preview}, found: acme, reads: 1, company: "Acme"},
		"nowhere: they are not read":      {subject: "Hello"},
		"unreadable: the test still goes": {subject: "For {{ contact.company.name }}", err: errors.New("canceling statement"), reads: 1},
	} {
		t.Run(name, func(t *testing.T) {
			f := newTestTemplateListFixture(t)
			f.template.Email.Subject = tc.subject
			reader := mocks.NewMockTemplateCompanyReader(gomock.NewController(t))
			reader.EXPECT().GetTemplateCompanies(gomock.Any(), testListWorkspaceID, []string{contactID}).Return(tc.found, tc.err).Times(tc.reads)
			f.svc.SetTemplateCompanyReader(reader)
			f.authenticate(false)
			f.expectSendAfterUpsert(domain.UpsertContactOperation{
				ContactID: contactID, Contact: &domain.Contact{ID: contactID, Email: "tester@example.com"},
				Email: "tester@example.com", Action: domain.UpsertContactOperationUpdate,
			})

			require.NoError(t, f.call("tester@example.com", "", false, tc.options))

			require.NotNil(t, f.sent)
			contact := f.compiled.TemplateData["contact"].(domain.MapOfAny)
			if tc.company == nil {
				assert.NotContains(t, contact, "company")
				return
			}
			assert.Equal(t, tc.company, contact["company"].(map[string]any)["name"])
			assert.Contains(t, f.recorded.MessageData.Data["contact"], "company", "the history keeps what was rendered")
		})
	}
}
