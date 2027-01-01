package service

import (
	"errors"
	"testing"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
)

// The companies of the contact are read when something the email renders shows them, and only then.
//
// Requirements: SEND-113.
func TestTemplateEmailShowsTheCompaniesOfItsContact(t *testing.T) {
	const orYou = "For {{ contact.company.name | default: 'you' }}"
	for name, tt := range map[string]struct {
		subject   string
		options   domain.EmailOptions
		contactID string
		err       error
		reads     int
		want      string // the subject
	}{
		"in the subject":                   {subject: "For {{ contact.company.name }}", contactID: referenceContactID, reads: 1, want: "For Acme"},
		"in the subject of the send":       {subject: "Hello", options: domain.EmailOptions{Subject: strPtr("For {{ contact.company.name }}")}, contactID: referenceContactID, reads: 1, want: "For Acme"},
		"in the preview of the send":       {subject: "Hello", options: domain.EmailOptions{SubjectPreview: strPtr("{{ contact.company.name }}")}, contactID: referenceContactID, reads: 1, want: "Hello"},
		"nowhere":                          {subject: "Hello", contactID: referenceContactID, want: "Hello"},
		"a contact without an id":          {subject: orYou, want: "For you"},
		"a failed read sends without them": {subject: orYou, contactID: referenceContactID, err: errors.New("away"), reads: 1, want: "For you"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newBuildFixture()
			f.template.Email.Subject, f.request.EmailOptions, f.request.Contact.ID = tt.subject, tt.options, tt.contactID
			f.request.MessageData.Data["contact"] = domain.MapOfAny{"email": "ada@example.com"}
			companies := mocks.NewMockTemplateCompanyReader(gomock.NewController(t))
			companies.EXPECT().GetTemplateCompanies(gomock.Any(), "ws", []string{tt.contactID}).
				Return(map[string][]domain.TemplateCompany{tt.contactID: {{ID: "co1", Name: "Acme"}}}, tt.err).Times(tt.reads)
			f.companies = companies
			if tt.err != nil {
				f.warnings = 1
			}

			email, err := f.build(t)
			require.NoError(t, err)
			assert.Equal(t, tt.want, email.Request.Subject)
			for place, data := range map[string]domain.MapOfAny{"compiled": domain.MapOfAny(f.compiled.TemplateData), "kept in the history": email.MessageData.Data} {
				contact := data["contact"].(domain.MapOfAny)
				if tt.reads == 0 || tt.err != nil {
					assert.NotContains(t, contact, "company", place)
				} else {
					assert.Equal(t, "Acme", contact["company"].(map[string]any)["name"], place)
				}
			}
		})
	}
}
