package service

import (
	"context"
	"errors"
	"testing"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

func automationInput(f *sendingBuilderFixture) automationEmailInput {
	return automationEmailInput{
		Workspace: f.workspace, Provider: &f.workspace.GetIntegrationByID("mkt").EmailProvider, Template: f.template, Contact: f.contact,
		ListID: "news", AutomationID: "auto", AutomationName: "Welcome", MessageID: builderMessageID,
	}
}

// Requirements: SEND-033.
func TestAutomationEmailOfAServiceTemplateCanBeUnsubscribedFrom(t *testing.T) {
	for _, category := range []domain.TemplateCategory{domain.TemplateCategoryMarketing, domain.TemplateCategoryTransactional} {
		f := newSendingBuilderFixture(t, category)
		f.lists.EXPECT().GetListByID(gomock.Any(), "ws", "news").Return(&domain.List{ID: "news", Name: "News list"}, nil)
		email, err := f.automations.buildAutomationEmail(context.Background(), automationInput(f))
		require.NoError(t, err)
		assert.Contains(t, email.Options.ListUnsubscribeURL, "/unsubscribe-oneclick", "category %s", category)
	}
}

func TestAutomationEmailUsesTheSenderChosenBeforehand(t *testing.T) {
	f := newSendingBuilderFixture(t, domain.TemplateCategoryMarketing)
	input := automationInput(f)
	input.ListID, input.SenderID = "", "billing"
	email, err := f.automations.buildAutomationEmail(context.Background(), input)
	require.NoError(t, err)
	assert.Equal(t, "billing@other.io", email.Sender.Email)

	input.SenderID = "gone"
	_, err = f.automations.buildAutomationEmail(context.Background(), input)
	assert.ErrorIs(t, err, domain.ErrSenderNotFound)
}

func TestAutomationEmailTellsReadsFromRenders(t *testing.T) {
	f := newSendingBuilderFixture(t, domain.TemplateCategoryMarketing)
	var read *emailReadError
	f.lists.EXPECT().GetListByID(gomock.Any(), "ws", "news").Return(nil, errors.New("database away"))
	_, err := f.automations.buildAutomationEmail(context.Background(), automationInput(f))
	assert.ErrorAs(t, err, &read)

	input := automationInput(f)
	input.ListID = ""
	f.template.Email.Subject = "{% if %}"
	_, err = f.automations.buildAutomationEmail(context.Background(), input)
	require.Error(t, err)
	assert.False(t, errors.As(err, &read))
}
