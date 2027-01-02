package service

import (
	"errors"
	"testing"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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
			f := newTestTemplateFixture(t)
			f.expectSendAfterUpsert(operation)

			require.NoError(t, f.call("Tester@Example.com", "", false, domain.EmailOptions{}))

			require.NotNil(t, f.recorded)
			assert.Equal(t, "tester@example.com", f.recorded.ContactEmail)
			require.NotNil(t, f.recorded.ContactID)
			assert.Equal(t, contactID, *f.recorded.ContactID)
		})
	}

	t.Run("an upsert result without contact or id names no contact", func(t *testing.T) {
		f := newTestTemplateFixture(t)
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
			f := newTestTemplateFixture(t)
			f.template.Email.Subject = tc.subject
			reader := mocks.NewMockTemplateCompanyReader(gomock.NewController(t))
			reader.EXPECT().GetTemplateCompanies(gomock.Any(), testListWorkspaceID, []string{contactID}).Return(tc.found, tc.err).Times(tc.reads)
			f.svc.SetTemplateCompanyReader(reader)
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
