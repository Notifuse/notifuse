package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/pkg/notifuse_mjml"
)

// customTextCases are the text versions a template and its translations can have, with what the
// compiler answers and the text of the email. The automatic text is added when the email leaves.
var customTextCases = []struct {
	name, language string
	source         *string // what the compiler is asked for
	text           *string
	textError      string
	want           string
}{
	{name: "default language: its own text", source: strPtr("Hi {{ name }}"), text: strPtr("Hi Ada"), want: "Hi Ada"},
	{name: "translation with its own text", language: "fr", source: strPtr("Salut {{ name }}"), text: strPtr("Salut Ada"), want: "Salut Ada"},
	{name: "translation without a text: not the default one's", language: "de"},
	{name: "a text that cannot be rendered is logged", source: strPtr("Hi {{ name }}"), textError: "Liquid syntax error"},
}

func withCustomTexts(template *domain.Template) {
	template.Email.Text = strPtr("Hi {{ name }}")
	template.Translations = map[string]domain.TemplateTranslation{
		"fr": {Email: &domain.EmailTemplate{Subject: "Sujet", VisualEditorTree: template.Email.VisualEditorTree, Text: strPtr("Salut {{ name }}")}},
		"de": {Email: &domain.EmailTemplate{Subject: "Betreff", VisualEditorTree: template.Email.VisualEditorTree}},
	}
}

func customTextResponse(html string, text *string, textError string) *domain.CompileTemplateResponse {
	response := &domain.CompileTemplateResponse{Success: true, HTML: &html, Text: text, TextError: textError}
	if text != nil {
		response.TextSource = notifuse_mjml.TextSourceCustom
	}
	return response
}

func TestTemplateEmailCustomText(t *testing.T) {
	for _, tc := range customTextCases {
		t.Run(tc.name, func(t *testing.T) {
			f := newBuildFixture()
			withCustomTexts(f.template)
			f.request.Contact.Language = &domain.NullableString{String: tc.language}
			f.response = customTextResponse("<p>From the HTML</p>", tc.text, tc.textError)
			if tc.textError != "" {
				f.warnings = 1
			}
			email, err := f.build(t)
			require.NoError(t, err)
			assert.Equal(t, tc.source, f.compiled.Text)
			assert.Equal(t, tc.want, email.Request.TextContent)

			require.NoError(t, (&EmailService{}).prepareProviderRequest(context.Background(), &email.Request))
			if tc.want == "" {
				tc.want = "From the HTML\n"
			}
			assert.Equal(t, tc.want, email.Request.TextContent)
		})
	}
}
