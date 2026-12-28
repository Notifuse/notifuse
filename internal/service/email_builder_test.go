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
	"github.com/Notifuse/notifuse/pkg/dkim"
)

func builderRequest(workspace *domain.Workspace) domain.SendEmailRequest {
	return domain.SendEmailRequest{
		WorkspaceID: workspace.ID, IntegrationID: "tx", MessageID: builderMessageID, Contact: referenceContact(),
		TemplateConfig: domain.ChannelTemplate{TemplateID: "tpl"}, MessageData: domain.MessageData{Data: domain.MapOfAny{}},
		EmailProvider: &workspace.GetIntegrationByID("tx").EmailProvider,
	}
}

func TestBuildTemplateEmailWritesAndSendsNothing(t *testing.T) {
	workspace := referenceWorkspace()
	service := newReferenceEmailService(t, gomock.NewController(t), workspace, referenceTemplate(domain.TemplateCategoryTransactional))
	request := builderRequest(workspace)
	request.EmailOptions.SenderID = "billing"
	email, err := service.buildTemplateEmail(context.Background(), request, workspace)
	require.NoError(t, err)
	assert.Empty(t, service.history)
	assert.Empty(t, service.requests)
	assert.Equal(t, "billing", email.SenderID)
	assert.Equal(t, "billing@other.io", email.Request.FromAddress)
	assert.Empty(t, email.Request.TextContent, "the text version is added when the email is prepared")
	assert.Nil(t, email.Request.DKIM, "the key is read when the email is prepared")
}

func TestBuildTemplateEmailTellsReadsFromRenders(t *testing.T) {
	ctrl := gomock.NewController(t)
	workspace := referenceWorkspace()
	service := newReferenceEmailService(t, ctrl, workspace, referenceTemplate(domain.TemplateCategoryTransactional))
	var read *emailReadError

	templates := mocks.NewMockTemplateService(ctrl)
	service.templateService = templates
	templates.EXPECT().GetTemplateByID(gomock.Any(), "ws", "tpl", int64(0)).Return(nil, errors.New("database away"))
	_, err := service.buildTemplateEmail(context.Background(), builderRequest(workspace), workspace)
	assert.ErrorAs(t, err, &read)

	broken := referenceTemplate(domain.TemplateCategoryTransactional)
	broken.Email.Subject = "{% if %}"
	service = newReferenceEmailService(t, ctrl, workspace, broken)
	_, err = service.buildTemplateEmail(context.Background(), builderRequest(workspace), workspace)
	require.Error(t, err)
	assert.False(t, errors.As(err, &read))
	var render *domain.TemplateRenderError
	assert.ErrorAs(t, err, &render)
}

func TestPrepareProviderRequestCompletesTheEmail(t *testing.T) {
	workspace := referenceWorkspace()
	service := newReferenceEmailService(t, gomock.NewController(t), workspace, referenceTemplate(domain.TemplateCategoryTransactional))
	email, err := service.buildTemplateEmail(context.Background(), builderRequest(workspace), workspace)
	require.NoError(t, err)

	require.NoError(t, service.prepareProviderRequest(context.Background(), &email.Request))
	assert.Contains(t, email.Request.TextContent, "Hello ")
	require.NotNil(t, email.Request.DKIM)
	assert.Equal(t, "acme.io", email.Request.DKIM.Domain)

	custom := email.Request
	custom.TextContent = "My own text"
	require.NoError(t, service.prepareProviderRequest(context.Background(), &custom))
	assert.Equal(t, "My own text", custom.TextContent)

	unsigned := email.Request
	unsigned.FromAddress = "billing@other.io"
	require.NoError(t, service.prepareProviderRequest(context.Background(), &unsigned))
	assert.Nil(t, unsigned.DKIM, "no key for this domain")
}

func TestPrepareProviderRequestNeverLeavesAnEmailUnsigned(t *testing.T) {
	workspace := referenceWorkspace()
	service := newReferenceEmailService(t, gomock.NewController(t), workspace, referenceTemplate(domain.TemplateCategoryTransactional))
	workspace.Settings.DKIMKeys[0].EncryptedPrivateKey = "unreadable"
	email, err := service.buildTemplateEmail(context.Background(), builderRequest(workspace), workspace)
	require.NoError(t, err)
	assert.ErrorIs(t, service.prepareProviderRequest(context.Background(), &email.Request), dkim.ErrSign)

	invalid := domain.SendEmailProviderRequest{}
	assert.Error(t, service.prepareProviderRequest(context.Background(), &invalid))
}
