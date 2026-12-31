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
	pkgmocks "github.com/Notifuse/notifuse/pkg/mocks"
	"github.com/Notifuse/notifuse/pkg/notifuse_mjml"
)

// Requirements: SEND-113.
func TestEmailService_SendEmailForTemplate_Companies(t *testing.T) {
	const contactID = "00000000-0000-4000-8000-0000000000cc"
	str := func(s string) *string { return &s }
	emailSender := domain.NewEmailSender("sender@example.com", "Sender")
	tree := &notifuse_mjml.MJMLBlock{BaseBlock: notifuse_mjml.NewBaseBlock("root", notifuse_mjml.MJMLComponentMjml)}

	type result struct {
		compiled domain.MapOfAny
		stored   domain.MapOfAny
		subject  string
		err      error
	}
	run := func(t *testing.T, subject string, options domain.EmailOptions, contact *domain.Contact, readerSetup func(*mocks.MockTemplateCompanyReader)) result {
		t.Helper()
		ctrl := gomock.NewController(t)
		log := pkgmocks.NewMockLogger(ctrl)
		log.EXPECT().WithFields(gomock.Any()).Return(log).AnyTimes()
		log.EXPECT().WithField(gomock.Any(), gomock.Any()).Return(log).AnyTimes()
		log.EXPECT().Debug(gomock.Any()).AnyTimes()
		log.EXPECT().Info(gomock.Any()).AnyTimes()
		log.EXPECT().Warn(gomock.Any()).AnyTimes()
		log.EXPECT().Error(gomock.Any()).AnyTimes()
		workspaces := mocks.NewMockWorkspaceRepository(ctrl)
		templates := mocks.NewMockTemplateService(ctrl)
		history := mocks.NewMockMessageHistoryRepository(ctrl)
		ses := mocks.NewMockEmailProviderService(ctrl)
		reader := mocks.NewMockTemplateCompanyReader(ctrl)
		readerSetup(reader)
		svc := EmailService{logger: log, workspaceRepo: workspaces, templateService: templates, messageRepo: history, sesService: ses, companyReader: reader}

		workspaces.EXPECT().GetByID(gomock.Any(), "ws").Return(&domain.Workspace{ID: "ws", Settings: domain.WorkspaceSettings{DefaultLanguage: "en"}}, nil)
		templates.EXPECT().GetTemplateByID(gomock.Any(), "ws", "template-1", int64(0)).Return(&domain.Template{
			ID: "template-1", Version: 1, Email: &domain.EmailTemplate{Subject: subject, SenderID: emailSender.ID, VisualEditorTree: tree},
		}, nil).Times(1)
		var r result
		html := "<p>x</p>"
		templates.EXPECT().CompileTemplate(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, req domain.CompileTemplateRequest) (*domain.CompileTemplateResponse, error) {
			r.compiled = domain.MapOfAny(req.TemplateData)
			return &domain.CompileTemplateResponse{Success: true, HTML: &html}, nil
		})
		history.EXPECT().Create(gomock.Any(), "ws", gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, _, _ string, m *domain.MessageHistory) error {
			r.stored = m.MessageData.Data
			return nil
		}).AnyTimes()
		ses.EXPECT().SendEmail(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, req domain.SendEmailProviderRequest) error {
			r.subject = req.Subject
			return nil
		}).AnyTimes()
		r.err = svc.SendEmailForTemplate(context.Background(), domain.SendEmailRequest{
			WorkspaceID:    "ws",
			IntegrationID:  "int",
			MessageID:      "msg",
			Contact:        contact,
			TemplateConfig: domain.ChannelTemplate{TemplateID: "template-1"},
			MessageData:    domain.MessageData{Data: domain.MapOfAny{"contact": domain.MapOfAny{"email": contact.Email}}},
			EmailOptions:   options,
			EmailProvider: &domain.EmailProvider{
				Kind: domain.EmailProviderKindSES, Senders: []domain.EmailSender{emailSender},
				SES: &domain.AmazonSESSettings{Region: "us-east-1", AccessKey: "a", SecretKey: "s"},
			},
		})
		return r
	}
	acme := map[string][]domain.TemplateCompany{contactID: {{ID: "co1", Name: "Acme"}}}
	withAcme := func(r *mocks.MockTemplateCompanyReader) {
		r.EXPECT().GetTemplateCompanies(gomock.Any(), "ws", []string{contactID}).Return(acme, nil).Times(1)
	}
	contact := func() *domain.Contact { return &domain.Contact{ID: contactID, Email: "ada@example.com"} }

	t.Run("added before the compilation and the history row", func(t *testing.T) {
		r := run(t, "For {{ contact.company.name }}", domain.EmailOptions{}, contact(), withAcme)
		require.NoError(t, r.err)
		assert.Equal(t, "For Acme", r.subject)
		assert.Equal(t, "Acme", r.compiled["contact"].(domain.MapOfAny)["company"].(map[string]any)["name"])
		assert.Equal(t, "Acme", r.stored["contact"].(domain.MapOfAny)["company"].(map[string]any)["name"])
	})

	t.Run("the send's subject override is read", func(t *testing.T) {
		r := run(t, "Hello", domain.EmailOptions{Subject: str("For {{ contact.company.name }}")}, contact(), withAcme)
		require.NoError(t, r.err)
		assert.Equal(t, "For Acme", r.subject)
	})

	t.Run("the send's preview override is read", func(t *testing.T) {
		r := run(t, "Hello", domain.EmailOptions{SubjectPreview: str("{{ contact.company.name }}")}, contact(), withAcme)
		require.NoError(t, r.err)
	})

	t.Run("nothing names the company: no read", func(t *testing.T) {
		r := run(t, "Hello", domain.EmailOptions{}, contact(), func(*mocks.MockTemplateCompanyReader) {})
		require.NoError(t, r.err)
		assert.NotContains(t, r.compiled["contact"].(domain.MapOfAny), "company")
	})

	t.Run("a contact without id: no read", func(t *testing.T) {
		r := run(t, "For {{ contact.company.name | default: 'you' }}", domain.EmailOptions{}, &domain.Contact{Email: "ada@example.com"}, func(*mocks.MockTemplateCompanyReader) {})
		require.NoError(t, r.err)
		assert.Equal(t, "For you", r.subject)
	})

	t.Run("a failed read sends without companies", func(t *testing.T) {
		r := run(t, "For {{ contact.company.name | default: 'you' }}", domain.EmailOptions{}, contact(), func(m *mocks.MockTemplateCompanyReader) {
			m.EXPECT().GetTemplateCompanies(gomock.Any(), "ws", gomock.Any()).Return(nil, errors.New("boom"))
		})
		require.NoError(t, r.err)
		assert.Equal(t, "For you", r.subject)
	})
}
