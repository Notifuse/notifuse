package service

import (
	"context"
	"errors"
	"testing"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	domainmocks "github.com/Notifuse/notifuse/internal/domain/mocks"
)

func TestBroadcastService_SendToIndividual_Companies(t *testing.T) {
	const contactID = "00000000-0000-4000-8000-0000000000aa"
	run := func(t *testing.T, subject string, readerSetup func(r *domainmocks.MockTemplateCompanyReader), check func(data domain.MapOfAny, sentSubject string)) {
		t.Helper()
		d := setupBroadcastSvc(t)
		defer d.ctrl.Finish()
		reader := domainmocks.NewMockTemplateCompanyReader(d.ctrl)
		d.svc.companyReader = reader
		readerSetup(reader)

		ctx := context.Background()
		req := &domain.SendToIndividualRequest{WorkspaceID: "w1", BroadcastID: "b1", RecipientEmail: "to@example.com"}
		authOK(d.authService, ctx, req.WorkspaceID)
		sender := domain.NewEmailSender("from@example.com", "From")
		d.workspaceRepo.EXPECT().GetByID(ctx, req.WorkspaceID).Return(&domain.Workspace{
			ID:       "w1",
			Settings: domain.WorkspaceSettings{MarketingEmailProviderID: "mkt", SecretKey: "sk"},
			Integrations: domain.Integrations{
				{ID: "mkt", Type: domain.IntegrationTypeEmail, EmailProvider: domain.EmailProvider{Kind: domain.EmailProviderKindSMTP, Senders: []domain.EmailSender{sender}}},
			},
		}, nil)
		b := testBroadcast(req.WorkspaceID, req.BroadcastID)
		b.TestSettings.Variations = []domain.BroadcastVariation{{VariationName: "A", TemplateID: "tplA"}}
		d.repo.EXPECT().GetBroadcast(ctx, req.WorkspaceID, req.BroadcastID).Return(b, nil)
		d.contactRepo.EXPECT().GetContactByEmail(ctx, req.WorkspaceID, req.RecipientEmail).
			Return(&domain.Contact{ID: contactID, Email: "to@example.com"}, nil)
		d.templateSvc.EXPECT().GetTemplateByID(ctx, req.WorkspaceID, "tplA", int64(0)).Return(&domain.Template{
			ID: "tplA", Channel: "email", Category: string(domain.TemplateCategoryMarketing),
			Email: &domain.EmailTemplate{SenderID: sender.ID, Subject: subject, VisualEditorTree: createMJMLRootBlock()},
		}, nil)
		var compiled domain.MapOfAny
		html := "<html>ok</html>"
		d.templateSvc.EXPECT().CompileTemplate(ctx, gomock.Any()).DoAndReturn(func(_ context.Context, p domain.CompileTemplateRequest) (*domain.CompileTemplateResponse, error) {
			compiled = domain.MapOfAny(p.TemplateData)
			return &domain.CompileTemplateResponse{Success: true, HTML: &html}, nil
		})
		var sentSubject string
		d.emailSvc.EXPECT().SendEmail(gomock.Any(), gomock.Any(), true).DoAndReturn(func(_ context.Context, r domain.SendEmailProviderRequest, _ bool) error {
			sentSubject = r.Subject
			return nil
		})
		tests := domainmocks.NewMockTestSendRecorder(d.ctrl)
		d.svc.SetTestSendRecorder(tests)
		tests.EXPECT().RecordTestSend(gomock.Any(), req.WorkspaceID, "sk", "mkt", gomock.Any()).DoAndReturn(func(_ context.Context, _, _, _ string, message *domain.MessageHistory) error {
			assert.Equal(t, contactID, *message.ContactID)
			assert.Nil(t, message.BroadcastID, "a test is not part of the broadcast")
			return nil
		})
		require.NoError(t, d.svc.SendToIndividual(ctx, req))
		check(compiled, sentSubject)
	}

	t.Run("the companies are read and the name rendered, the contact data is not rewritten", func(t *testing.T) {
		run(t, "News for {{ contact.company.name | default: 'you' }}", func(r *domainmocks.MockTemplateCompanyReader) {
			r.EXPECT().GetTemplateCompanies(gomock.Any(), "w1", []string{contactID}).
				Return(map[string][]domain.TemplateCompany{contactID: {{ID: "co1", Name: "Acme"}}}, nil)
		}, func(data domain.MapOfAny, subject string) {
			assert.Equal(t, "News for Acme", subject)
			contact := data["contact"].(domain.MapOfAny)
			assert.Equal(t, "Acme", contact["company"].(map[string]any)["name"])
			assert.Equal(t, "to@example.com", contact["email"])
		})
	})

	t.Run("a failed read sends without companies", func(t *testing.T) {
		run(t, "News for {{ contact.company.name | default: 'you' }}", func(r *domainmocks.MockTemplateCompanyReader) {
			r.EXPECT().GetTemplateCompanies(gomock.Any(), "w1", gomock.Any()).Return(nil, errors.New("boom"))
		}, func(data domain.MapOfAny, subject string) {
			assert.Equal(t, "News for you", subject)
			assert.NotContains(t, data["contact"].(domain.MapOfAny), "company")
		})
	})

	t.Run("a template without mention reads nothing", func(t *testing.T) {
		run(t, "Hello", func(*domainmocks.MockTemplateCompanyReader) {}, func(data domain.MapOfAny, subject string) {
			assert.Equal(t, "Hello", subject)
			assert.NotContains(t, data["contact"].(domain.MapOfAny), "company")
		})
	})
}
