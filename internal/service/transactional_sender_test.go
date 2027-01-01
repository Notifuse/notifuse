package service

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

// The From and the Reply-To of an email come from the send, else from the translation the contact
// gets, else from the template.
func TestTemplateEmailSenderAndReplyTo(t *testing.T) {
	for name, tt := range map[string]struct {
		options     domain.EmailOptions
		language    string
		translation domain.EmailTemplate // its sender and its reply-to
		from, name  string
		replyTo     string
	}{
		"those of the template": {from: "news@example.com", name: "Newsletter", replyTo: "support@example.com"},
		"those of the template for a translation without its own": {
			language: "it", from: "news@example.com", name: "Newsletter", replyTo: "support@example.com",
		},
		"those of the translation": {
			language: "it", translation: domain.EmailTemplate{SenderID: "italia", ReplyTo: "assistenza@example.com"},
			from: "ciao@example.com", name: "Italia", replyTo: "assistenza@example.com",
		},
		"those of the send": {
			language: "it", translation: domain.EmailTemplate{SenderID: "italia", ReplyTo: "assistenza@example.com"},
			options: domain.EmailOptions{SenderID: "billing", ReplyTo: "agent@example.com"},
			from:    "billing@example.com", name: "Billing", replyTo: "agent@example.com",
		},
		"another name on the sender of the send": {
			options: domain.EmailOptions{SenderID: "billing", FromName: strPtr("Billing team")},
			from:    "billing@example.com", name: "Billing team", replyTo: "support@example.com",
		},
		"another name on the sender of the template": {
			options: domain.EmailOptions{FromName: strPtr("Support team")}, from: "news@example.com", name: "Support team", replyTo: "support@example.com",
		},
		"an empty name is no name": {
			options: domain.EmailOptions{FromName: strPtr("")}, from: "news@example.com", name: "Newsletter", replyTo: "support@example.com",
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newBuildFixture()
			// The template does not use the default sender: a fall back to it shows.
			f.request.EmailProvider.Senders = []domain.EmailSender{
				{ID: "default", Email: "hello@example.com", Name: "Default", IsDefault: true},
				{ID: "news", Email: "news@example.com", Name: "Newsletter"},
				{ID: "italia", Email: "ciao@example.com", Name: "Italia"},
				{ID: "billing", Email: "billing@example.com", Name: "Billing"},
			}
			f.template.Email.SenderID, f.template.Email.ReplyTo = "news", "support@example.com"
			tt.translation.Subject = "Benvenuto"
			f.template.Translations = map[string]domain.TemplateTranslation{"it": {Email: &tt.translation}}
			f.request.Contact.Language = &domain.NullableString{String: tt.language}
			f.request.EmailOptions = tt.options

			email, err := f.build(t)
			require.NoError(t, err)
			assert.Equal(t, []string{tt.from, tt.name, tt.replyTo}, []string{email.Request.FromAddress, email.Request.FromName, email.Request.EmailOptions.ReplyTo})
			assert.Equal(t, tt.options.ToChannelOptions(), email.ChannelOptions, "the history keeps what the send gave")
			if tt.language != "" {
				assert.Equal(t, "Benvenuto", email.Request.Subject)
			}
		})
	}
}
