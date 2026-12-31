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

// Requirements: SEND-113.
func TestEmailNodeExecutor_Execute_Companies(t *testing.T) {
	const contactID = "00000000-0000-4000-8000-0000000000bb"
	template := func(subject, body string) *domain.Template {
		return &domain.Template{ID: "tpl123", Name: "T", Version: 1, Channel: "email", Email: &domain.EmailTemplate{
			Subject: subject, SenderID: "sender1", VisualEditorTree: createValidMJMLTree(createTestTextBlock("txt1", body)),
		}}
	}
	run := func(t *testing.T, tpl *domain.Template, readerSetup func(*mocks.MockTemplateCompanyReader)) (*domain.EmailQueuePayload, error) {
		t.Helper()
		ctrl := gomock.NewController(t)
		queue := mocks.NewMockEmailQueueRepository(ctrl)
		templates := mocks.NewMockTemplateRepository(ctrl)
		workspaces := mocks.NewMockWorkspaceRepository(ctrl)
		reader := mocks.NewMockTemplateCompanyReader(ctrl)
		readerSetup(reader)
		executor := NewEmailNodeExecutor(queue, templates, workspaces, mocks.NewMockListRepository(ctrl), mocks.NewMockContactListRepository(ctrl),
			"https://api.example.com", setupMockLoggerForNodeExecutor(ctrl), reader)
		workspaces.EXPECT().GetByID(gomock.Any(), "ws1").Return(createTestWorkspaceWithEmailProvider(), nil)
		templates.EXPECT().GetTemplateByID(gomock.Any(), "ws1", "tpl123", int64(0)).Return(tpl, nil)
		var payload *domain.EmailQueuePayload
		queue.EXPECT().Enqueue(gomock.Any(), "ws1", gomock.Any()).DoAndReturn(func(_ context.Context, _ string, entries []*domain.EmailQueueEntry) error {
			require.Len(t, entries, 1)
			payload = &entries[0].Payload
			return nil
		}).MaxTimes(1)
		_, err := executor.Execute(context.Background(), NodeExecutionParams{
			WorkspaceID: "ws1",
			Node: &domain.AutomationNode{ID: "email_node1", Type: domain.NodeTypeEmail, NextNodeID: strPtr("next_node"),
				Config: map[string]interface{}{"template_id": "tpl123"}},
			Contact:     &domain.ContactAutomation{ID: "ca1", ContactID: contactID, ContactEmail: "recipient@example.com"},
			ContactData: &domain.Contact{ID: contactID, Email: "recipient@example.com"},
			Automation:  &domain.Automation{ID: "auto1", Name: "A"},
		})
		return payload, err
	}
	acme := map[string][]domain.TemplateCompany{contactID: {{ID: "co1", Name: "Acme", EmployeeCount: func() *float64 { v := 30.0; return &v }()}}}

	t.Run("the name is rendered in the body and the subject", func(t *testing.T) {
		payload, err := run(t, template("For {{ contact.company.name }}", "Hello {{ contact.company.name }}"), func(r *mocks.MockTemplateCompanyReader) {
			r.EXPECT().GetTemplateCompanies(gomock.Any(), "ws1", []string{contactID}).Return(acme, nil)
		})
		require.NoError(t, err)
		assert.Equal(t, "For Acme", payload.Subject)
		assert.Contains(t, payload.HTMLContent, "Hello Acme")
	})

	t.Run("a template without mention does not read", func(t *testing.T) {
		payload, err := run(t, template("Hi", "Hello"), func(*mocks.MockTemplateCompanyReader) {})
		require.NoError(t, err)
		assert.Equal(t, "Hi", payload.Subject)
	})

	t.Run("a failed read: the node succeeds, sent without companies", func(t *testing.T) {
		payload, err := run(t, template("For {{ contact.company.name | default: 'you' }}", "Hello"), func(r *mocks.MockTemplateCompanyReader) {
			r.EXPECT().GetTemplateCompanies(gomock.Any(), "ws1", gomock.Any()).Return(nil, errors.New("boom"))
		})
		require.NoError(t, err)
		assert.Equal(t, "For you", payload.Subject)
	})

	t.Run("dividing by an absent headcount fails the node, as an empty contact field does", func(t *testing.T) {
		_, err := run(t, template("Hi", "{{ 100 | divided_by: contact.company.employee_count }}"), func(r *mocks.MockTemplateCompanyReader) {
			r.EXPECT().GetTemplateCompanies(gomock.Any(), "ws1", gomock.Any()).Return(nil, errors.New("boom"))
		})
		require.Error(t, err)
		_, errContact := run(t, template("Hi", "{{ 100 | divided_by: contact.custom_number_1 }}"), func(*mocks.MockTemplateCompanyReader) {})
		require.Error(t, errContact)
	})
}
