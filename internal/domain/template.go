package domain

import (
	"bytes"
	"context"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	// Import the notifuse_mjml package

	"github.com/Notifuse/notifuse/pkg/notifuse_mjml"
	"github.com/Notifuse/notifuse/pkg/trackingtoken"
	"github.com/asaskevich/govalidator"
)

//go:generate mockgen -destination mocks/mock_template_service.go -package mocks github.com/Notifuse/notifuse/internal/domain TemplateService
//go:generate mockgen -destination mocks/mock_template_repository.go -package mocks github.com/Notifuse/notifuse/internal/domain TemplateRepository

// templateIDPattern allows alphanumeric characters, underscores, and hyphens
var templateIDPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

// validateTemplateID checks if a template ID is valid
func validateTemplateID(id string) error {
	if id == "" {
		return fmt.Errorf("id is required")
	}
	if len(id) > 32 {
		return fmt.Errorf("id length must be between 1 and 32")
	}
	if !templateIDPattern.MatchString(id) {
		return fmt.Errorf("id must contain only letters, numbers, underscores, and hyphens")
	}
	return nil
}

// validateTemplateName checks a template name against the templates.name column,
// VARCHAR(255), which counts characters rather than bytes.
func validateTemplateName(name string) error {
	if name == "" {
		return fmt.Errorf("name is required")
	}
	if utf8.RuneCountInString(name) > 255 {
		return fmt.Errorf("name length must be between 1 and 255")
	}
	return nil
}

// Channel constants for templates.
//
// A template's channel is a classification, not a filter: it decides which content
// object the template must carry, which Validate enforces below, and it scopes the
// template list. It is unrelated to the per-block visibility feature that was
// removed — that shared the word "channel" and nothing else, so finding a leftover
// of that removal here is a false trail.
const (
	ChannelEmail = "email"
	ChannelWeb   = "web"
)

// Editor mode constants for email templates
const (
	EditorModeVisual = "visual"
	EditorModeCode   = "code"
)

type TemplateCategory string

const (
	TemplateCategoryMarketing     TemplateCategory = "marketing"
	TemplateCategoryTransactional TemplateCategory = "transactional"
	TemplateCategoryWelcome       TemplateCategory = "welcome"
	TemplateCategoryOptIn         TemplateCategory = "opt_in"
	TemplateCategoryUnsubscribe   TemplateCategory = "unsubscribe"
	TemplateCategoryBounce        TemplateCategory = "bounce"
	TemplateCategoryBlocklist     TemplateCategory = "blocklist"
	TemplateCategoryBlog          TemplateCategory = "blog"
	TemplateCategoryOther         TemplateCategory = "other"
)

func (t TemplateCategory) Validate() error {
	switch t {
	case TemplateCategoryMarketing, TemplateCategoryTransactional, TemplateCategoryWelcome, TemplateCategoryOptIn, TemplateCategoryUnsubscribe, TemplateCategoryBounce, TemplateCategoryBlocklist, TemplateCategoryBlog, TemplateCategoryOther:
		return nil
	}
	return fmt.Errorf("invalid template category: %s", t)
}

// TemplateTranslation holds the translated content for a specific language variant.
type TemplateTranslation struct {
	Email *EmailTemplate `json:"email,omitempty"`
	Web   *WebTemplate   `json:"web,omitempty"`
}

// TranslationsWiden reports whether a save ADDS a language or CHANGES the content of one
// already stored.
//
// It is the question the licence gate asks, and the three answers it must give are all
// deliberate. Adding a language widens. Editing a language that exists widens. Removing one
// does NOT — a deployment refused this capability has to be able to get back inside the
// licence, and a gate that also refused the removal would trap it in the very state it is
// being refused for.
//
// It follows that an unlicensed deployment can still edit a template that HAS translations,
// as long as the translations themselves come back unchanged: the gate is on authoring a
// variant, never on the template that carries one. The console sends the whole template on
// every save, so without this comparison the first unlicensed edit to a subject line would
// be refused for a translation nobody touched.
//
// Equality is JSON over the AUTHORED fields only. The content is a nested MJML tree behind
// two pointers, and encoding/json is deterministic for a given struct shape — map keys
// sorted, struct fields in declaration order — so two values that marshal alike are alike
// for this purpose. A marshalling failure answers "widened": refusing a save we cannot prove
// is unchanged is the safe direction, and it is unreachable for a value that just came off
// the wire as JSON.
//
// Three fields are excluded, and the promise above does not survive without that. They are
// derived from the authored content by the machine, and they differ between two saves of an
// untouched translation: the request validator recompiles EmailTemplate.CompiledPreview from
// the incoming tree before this function ever runs, and the MJML converter that produces it
// ranges a Go map for attributes, so the same tree compiles to different bytes. The web
// channel's HTML and PlainText are rendered from Content the same way. Comparing any of
// them turned "did you touch the translation" into a coin toss, and an unlicensed
// deployment was refused, at random, for changing the subject line of the default language.
func TranslationsWiden(prior, next map[string]TemplateTranslation) bool {
	for lang, incoming := range next {
		existing, had := prior[lang]
		if !had {
			return true
		}
		a, aErr := json.Marshal(authoredTranslation(existing))
		b, bErr := json.Marshal(authoredTranslation(incoming))
		if aErr != nil || bErr != nil || !bytes.Equal(a, b) {
			return true
		}
	}
	return false
}

// authoredTranslation is a copy of t with every machine-derived field zeroed, so that
// TranslationsWiden compares only what a human typed. See its comment for why each of the
// three fields is here; add to this list, never to the comparison, when a new derived
// field is introduced. The custom text is authored, so it is compared, but normalised:
// the incoming side was normalised by Validate before the gate runs, the stored side may
// predate that.
func authoredTranslation(t TemplateTranslation) TemplateTranslation {
	if t.Email != nil {
		email := *t.Email
		email.CompiledPreview = ""
		email.Text = NormalizeCustomText(email.Text)
		t.Email = &email
	}
	if t.Web != nil {
		web := *t.Web
		web.HTML = ""
		web.PlainText = ""
		t.Web = &web
	}
	return t
}

// validateTranslations validates translation language keys, channel match, and content.
func validateTranslations(translations map[string]TemplateTranslation, channel string, testData MapOfAny) error {
	for lang, translation := range translations {
		if !IsValidLanguage(lang) {
			return fmt.Errorf("invalid translation language code: %s", lang)
		}
		if translation.Email == nil && translation.Web == nil {
			return fmt.Errorf("translation '%s': must have either email or web content", lang)
		}
		switch channel {
		case ChannelEmail:
			if translation.Web != nil {
				return fmt.Errorf("translation '%s': web content not allowed for email channel", lang)
			}
			if translation.Email != nil {
				if err := translation.Email.Validate(testData); err != nil {
					return fmt.Errorf("translation '%s': %w", lang, err)
				}
			}
		case ChannelWeb:
			if translation.Email != nil {
				return fmt.Errorf("translation '%s': email content not allowed for web channel", lang)
			}
			if translation.Web != nil {
				if err := translation.Web.Validate(testData); err != nil {
					return fmt.Errorf("translation '%s': %w", lang, err)
				}
			}
		}
	}
	return nil
}

type Template struct {
	ID              string                         `json:"id"`
	Name            string                         `json:"name"`
	Version         int64                          `json:"version"`
	Channel         string                         `json:"channel"` // email or web
	Email           *EmailTemplate                 `json:"email,omitempty"`
	Web             *WebTemplate                   `json:"web,omitempty"`
	Category        string                         `json:"category"`
	TemplateMacroID *string                        `json:"template_macro_id,omitempty"`
	IntegrationID   *string                        `json:"integration_id,omitempty"` // Set if template is managed by an integration (e.g., Supabase)
	TestData        MapOfAny                       `json:"test_data,omitempty"`
	Settings        MapOfAny                       `json:"settings,omitempty"` // Channels specific 3rd-party settings
	Translations    map[string]TemplateTranslation `json:"translations,omitempty"`
	CreatedAt       time.Time                      `json:"created_at"`
	UpdatedAt       time.Time                      `json:"updated_at"`
	DeletedAt       *time.Time                     `json:"deleted_at,omitempty"`
}

// ResolveEmailContent returns the EmailTemplate for the given contact language.
// Falls back to the default template content if no translation exists.
//
// A translation carries its own subject, preview and content, but the console saves it with no
// sender and no reply-to: those are set once, on the template. A translation that leaves either
// empty therefore takes the default content's, so a translated email leaves from the sender picked
// on the template rather than the integration's default one. The translation is returned as a
// copy, never filled in place, as the template may be held and saved again by the caller.
func (t *Template) ResolveEmailContent(contactLanguage string, workspaceDefaultLanguage string) *EmailTemplate {
	return t.EmailContentForLanguage(t.ResolvedLanguage(contactLanguage, workspaceDefaultLanguage))
}

// ResolvedLanguage returns the translation key ResolveEmailContent picks for a contact
// language, or "" for the default content: no contact language, the workspace's default
// language, no such translation, or a translation without email content.
func (t *Template) ResolvedLanguage(contactLanguage string, workspaceDefaultLanguage string) string {
	if t.Email == nil || t.Translations == nil || contactLanguage == "" || contactLanguage == workspaceDefaultLanguage {
		return ""
	}
	if translation, ok := t.Translations[contactLanguage]; ok && translation.Email != nil {
		return contactLanguage
	}
	return ""
}

// EmailContentForLanguage returns the email content of a translation key as
// ResolvedLanguage writes it: the default content for "" or a key without email content,
// otherwise a copy of the translation with the template's sender and reply-to where it
// leaves them empty.
func (t *Template) EmailContentForLanguage(language string) *EmailTemplate {
	if t.Email == nil || language == "" {
		return t.Email
	}
	translation, ok := t.Translations[language]
	if !ok || translation.Email == nil {
		return t.Email
	}
	resolved := *translation.Email
	if resolved.SenderID == "" {
		resolved.SenderID = t.Email.SenderID
	}
	if resolved.ReplyTo == "" {
		resolved.ReplyTo = t.Email.ReplyTo
	}
	return &resolved
}

// ResolveSubjectPreviewOverride picks the preview text to inject into the mj-preview block at
// compile time. An explicit caller-supplied override (e.g. transactional EmailOptions) wins;
// otherwise it falls back to the resolved email content's own SubjectPreview. This guarantees a
// translation renders its own inbox preview text even if its stored mj-preview block is stale.
func ResolveSubjectPreviewOverride(explicit *string, content *EmailTemplate) *string {
	if explicit != nil && *explicit != "" {
		return explicit
	}
	if content != nil {
		return content.SubjectPreview
	}
	return nil
}

// ApplyToCompileRequest fills the fields of a send-time compile request that derive from this email
// variant: the visual editor tree, the code-mode MJML source, the subject-preview override that
// makes a translation render its OWN inbox preview text, and its own custom plain-text version. Every outbound send (broadcast,
// automation, transactional) must route the resolved email content through here so the preview
// override travels with the body and cannot be forgotten — a send path that skips this call ends up
// with no tree/source and fails compilation loudly instead of silently shipping a stale preview.
// An explicit caller override (e.g. transactional EmailOptions.SubjectPreview) takes precedence over
// the variant's own SubjectPreview.
//
// CONCURRENCY: req.VisualEditorTree shares e's tree by pointer, and CompileTemplate mutates that
// tree's mj-preview block in place when the override is applied (visual mode only). This is safe
// today because templates are loaded fresh per send (no shared template cache) and recipients
// compile sequentially. If a shared template cache is ever introduced, clone the tree before
// compiling concurrently — otherwise concurrent sends would race on the same mj-preview block.
func (e *EmailTemplate) ApplyToCompileRequest(req *CompileTemplateRequest, explicitPreviewOverride *string) {
	req.VisualEditorTree = e.VisualEditorTree
	req.MjmlSource = e.GetCodeModeMjmlSource()
	req.SubjectPreviewOverride = ResolveSubjectPreviewOverride(explicitPreviewOverride, e)
	req.Text = e.Text
}

// ReferencesCompanies reports whether sending this email variant may read the contact's
// companies. It reads the compile request a send builds (ApplyToCompileRequest) with the
// subject, so it sees what the send will render; subjectOverride and previewOverride are the
// send's own subject and preview text, when it has them. Safe on a nil receiver.
func (e *EmailTemplate) ReferencesCompanies(subjectOverride, previewOverride *string) bool {
	var req CompileTemplateRequest
	var extra []string
	if subjectOverride != nil && *subjectOverride != "" {
		extra = append(extra, *subjectOverride)
	}
	if e == nil {
		if previewOverride != nil {
			extra = append(extra, *previewOverride)
		}
		return notifuse_mjml.CompileRequestReferencesCompanies(req, extra...)
	}
	e.ApplyToCompileRequest(&req, previewOverride)
	// The template's subject is rendered even when the send overrides it.
	subject := e.Subject
	req.Subject = &subject
	return notifuse_mjml.CompileRequestReferencesCompanies(req, extra...)
}

// MaxCustomTextSize caps the source of a custom plain-text version, in bytes.
const MaxCustomTextSize = notifuse_mjml.MaxCustomTextSize

// NormalizeCustomText returns the custom plain-text version as it is stored and compared:
// line endings as \n, and nil when it holds only whitespace, which means the automatic
// version. Save, the licence gate and the render all go through it, so two texts that
// differ only in line endings or emptiness are the same text everywhere.
func NormalizeCustomText(text *string) *string {
	return notifuse_mjml.NormalizeCustomText(text)
}

// ResolveWebContent returns the WebTemplate for the given contact language.
// Falls back to the default template content if no translation exists.
func (t *Template) ResolveWebContent(contactLanguage string, workspaceDefaultLanguage string) *WebTemplate {
	if t.Web == nil || t.Translations == nil || contactLanguage == "" {
		return t.Web
	}
	if contactLanguage == workspaceDefaultLanguage {
		return t.Web
	}
	if translation, ok := t.Translations[contactLanguage]; ok && translation.Web != nil {
		return translation.Web
	}
	return t.Web
}

func (t *Template) Validate() error {
	// First validate the template itself
	if err := validateTemplateID(t.ID); err != nil {
		return fmt.Errorf("invalid template: %w", err)
	}

	if err := validateTemplateName(t.Name); err != nil {
		return fmt.Errorf("invalid template: %w", err)
	}

	if t.Version <= 0 {
		return fmt.Errorf("invalid template: version must be positive")
	}

	if t.Channel == "" {
		return fmt.Errorf("invalid template: channel is required")
	}
	if len(t.Channel) > 20 {
		return fmt.Errorf("invalid template: channel length must be between 1 and 20")
	}

	// Validate channel is either email or web
	if t.Channel != ChannelEmail && t.Channel != ChannelWeb {
		return fmt.Errorf("invalid template: channel must be either '%s' or '%s'", ChannelEmail, ChannelWeb)
	}

	if t.Category == "" {
		return fmt.Errorf("invalid template: category is required")
	}
	if len(t.Category) > 20 {
		return fmt.Errorf("invalid template: category length must be between 1 and 20")
	}

	if t.TestData == nil {
		t.TestData = MapOfAny{}
	}

	// Channel-specific validation
	switch t.Channel {
	case ChannelEmail:
		// Email channel requires email field, web must be nil
		if t.Email == nil {
			return fmt.Errorf("invalid template: email is required for channel '%s'", ChannelEmail)
		}
		if t.Web != nil {
			return fmt.Errorf("invalid template: web must be nil for channel '%s'", ChannelEmail)
		}
		if err := t.Email.Validate(t.TestData); err != nil {
			return fmt.Errorf("invalid template: %w", err)
		}
	case ChannelWeb:
		// Web channel requires web field, email must be nil
		if t.Web == nil {
			return fmt.Errorf("invalid template: web is required for channel '%s'", ChannelWeb)
		}
		if t.Email != nil {
			return fmt.Errorf("invalid template: email must be nil for channel '%s'", ChannelWeb)
		}
		if err := t.Web.Validate(t.TestData); err != nil {
			return fmt.Errorf("invalid template: %w", err)
		}
	}

	// Validate translations: language keys, channel match, and content
	if err := validateTranslations(t.Translations, t.Channel, t.TestData); err != nil {
		return fmt.Errorf("invalid template: %w", err)
	}

	return nil
}

type TemplateReference struct {
	ID      string `json:"id"`
	Version int64  `json:"version"`
}

func (t *TemplateReference) Validate() error {
	// Validate the template reference
	if err := validateTemplateID(t.ID); err != nil {
		return fmt.Errorf("invalid template reference: %w", err)
	}

	if t.Version < 0 {
		return fmt.Errorf("invalid template reference: version must be zero or positive")
	}

	return nil
}

// scan implements the sql.Scanner interface
func (t *TemplateReference) Scan(val interface{}) error {
	var data []byte

	if b, ok := val.([]byte); ok {
		// VERY IMPORTANT: we need to clone the bytes here
		// The sql driver will reuse the same bytes RAM slots for future queries
		// Thank you St Antoine De Padoue for helping me find this bug
		data = bytes.Clone(b)
	} else if s, ok := val.(string); ok {
		data = []byte(s)
	} else if val == nil {
		return nil
	}

	return json.Unmarshal(data, t)
}

// value implements the driver.Valuer interface
func (t TemplateReference) Value() (driver.Value, error) {
	return json.Marshal(t)
}

type EmailTemplate struct {
	EditorMode       string                   `json:"editor_mode,omitempty"`
	MjmlSource       *string                  `json:"mjml_source,omitempty"`
	SenderID         string                   `json:"sender_id,omitempty"`
	ReplyTo          string                   `json:"reply_to,omitempty"`
	Subject          string                   `json:"subject"`
	SubjectPreview   *string                  `json:"subject_preview,omitempty"`
	CompiledPreview  string                   `json:"compiled_preview"` // compiled html
	VisualEditorTree notifuse_mjml.EmailBlock `json:"visual_editor_tree"`
	Text             *string                  `json:"text,omitempty"`
}

// GetCodeModeMjmlSource returns MjmlSource if the template is in code mode, nil otherwise.
// Safe to call on a nil receiver.
func (e *EmailTemplate) GetCodeModeMjmlSource() *string {
	if e != nil && e.EditorMode == EditorModeCode && e.MjmlSource != nil {
		return e.MjmlSource
	}
	return nil
}

func (e *EmailTemplate) Validate(testData MapOfAny) error {
	// Validate editor mode if set
	if e.EditorMode != "" && e.EditorMode != EditorModeVisual && e.EditorMode != EditorModeCode {
		return fmt.Errorf("invalid email template: editor_mode must be '%s' or '%s'", EditorModeVisual, EditorModeCode)
	}

	// Validate required fields
	if e.Subject == "" {
		return fmt.Errorf("invalid email template: subject is required")
	}

	// The custom plain-text version: stored normalised, size-capped, and parsed now so a
	// syntax error is refused at save rather than found at send.
	e.Text = NormalizeCustomText(e.Text)
	if e.Text != nil {
		if len(*e.Text) > MaxCustomTextSize {
			return fmt.Errorf("invalid email template: text version must be at most %d bytes", MaxCustomTextSize)
		}
		if err := notifuse_mjml.ValidateLiquidSyntax(*e.Text); err != nil {
			return fmt.Errorf("invalid email template: text version: %w", err)
		}
	}
	if len(e.Subject) > 255 {
		return fmt.Errorf("invalid email template: subject length must be between 1 and 255")
	}

	// Code mode validation: require MjmlSource, skip visual editor tree validation
	if e.EditorMode == EditorModeCode {
		if e.MjmlSource == nil || *e.MjmlSource == "" {
			return fmt.Errorf("invalid email template: mjml_source is required for code mode")
		}
		// Code mode: store raw MJML source as CompiledPreview.
		// Visual mode stores compiled MJML output; for code mode the raw source
		// serves as the lightweight preview representation.
		if e.CompiledPreview == "" {
			e.CompiledPreview = *e.MjmlSource
		}
	} else {
		// Visual mode validation (default)
		// VisualEditorTree is an interface: an API payload whose "email" object omits
		// visual_editor_tree entirely leaves it nil, so it must be checked before any
		// method call on it.
		if e.VisualEditorTree == nil {
			return fmt.Errorf("invalid email template: visual_editor_tree is required, or set editor_mode to '%s' and provide mjml_source", EditorModeCode)
		}
		if e.VisualEditorTree.GetType() != notifuse_mjml.MJMLComponentMjml {
			return fmt.Errorf("invalid email template: visual_editor_tree must have type 'mjml'")
		}
		if e.VisualEditorTree.GetChildren() == nil {
			return fmt.Errorf("invalid email template: visual_editor_tree root block must have children")
		}
		if err := notifuse_mjml.ValidateDisplayConditions(e.VisualEditorTree); err != nil {
			return fmt.Errorf("invalid email template: %w", err)
		}
		if e.CompiledPreview == "" {
			// Prepare template data JSON string
			var templateDataStr string
			if len(testData) > 0 {
				jsonDataBytes, err := json.Marshal(testData)
				if err != nil {
					return fmt.Errorf("failed to marshal test_data: %w", err)
				}
				templateDataStr = string(jsonDataBytes)
			}

			// Compile tree to MJML using our pkg/notifuse_mjml function
			var mjmlResult string
			if templateDataStr != "" {
				result, err := notifuse_mjml.ConvertJSONToMJMLWithData(e.VisualEditorTree, templateDataStr)
				if err != nil {
					return fmt.Errorf("failed to convert tree to MJML: %w", err)
				}
				mjmlResult = result
			} else {
				mjmlResult = notifuse_mjml.ConvertJSONToMJML(e.VisualEditorTree)
			}
			e.CompiledPreview = mjmlResult
		}
	}

	// Validate optional fields
	if e.ReplyTo != "" && !govalidator.IsEmail(e.ReplyTo) {
		return fmt.Errorf("invalid email template: reply_to is not a valid email")
	}
	if e.SubjectPreview != nil && len(*e.SubjectPreview) > 255 {
		return fmt.Errorf("invalid email template: subject_preview length must be between 1 and 255")
	}

	return nil
}

func (x *EmailTemplate) Scan(val interface{}) error {
	var data []byte

	if b, ok := val.([]byte); ok {
		// VERY IMPORTANT: we need to clone the bytes here
		// The sql driver will reuse the same bytes RAM slots for future queries
		// Thank you St Antoine De Padoue for helping me find this bug
		data = bytes.Clone(b)
	} else if s, ok := val.(string); ok {
		data = []byte(s)
	} else if val == nil {
		return nil
	}

	return x.UnmarshalJSON(data)
}

func (x EmailTemplate) Value() (driver.Value, error) {
	return x.MarshalJSON()
}

// MarshalJSON implements custom JSON marshaling for EmailTemplate
func (x EmailTemplate) MarshalJSON() ([]byte, error) {
	type Alias EmailTemplate
	return json.Marshal(&struct {
		*Alias
	}{
		Alias: (*Alias)(&x),
	})
}

// UnmarshalJSON implements custom JSON unmarshaling for EmailTemplate
func (x *EmailTemplate) UnmarshalJSON(data []byte) error {
	type Alias EmailTemplate
	aux := &struct {
		VisualEditorTree json.RawMessage `json:"visual_editor_tree"`
		*Alias
	}{
		Alias: (*Alias)(x),
	}

	if err := json.Unmarshal(data, &aux); err != nil {
		return fmt.Errorf("failed to unmarshal EmailTemplate: %w", err)
	}

	// Handle the VisualEditorTree field specially
	if len(aux.VisualEditorTree) > 0 {
		block, err := notifuse_mjml.UnmarshalEmailBlock(aux.VisualEditorTree)
		if err != nil {
			return fmt.Errorf("failed to unmarshal VisualEditorTree: %w", err)
		}
		x.VisualEditorTree = block
	}

	return nil
}

type WebTemplate struct {
	Content   MapOfAny `json:"content,omitempty"`    // Tiptap JSON (source of truth)
	HTML      string   `json:"html,omitempty"`       // Pre-rendered HTML for display
	PlainText string   `json:"plain_text,omitempty"` // Extracted text for search indexing
}

func (w *WebTemplate) Validate(testData MapOfAny) error {
	// Validate that Content (Tiptap JSON) is present
	if len(w.Content) == 0 {
		return fmt.Errorf("invalid web template: content is required")
	}

	// HTML should be provided by frontend
	// No need to compile or validate structure here
	return nil
}

func (w *WebTemplate) Scan(val interface{}) error {
	var data []byte

	if b, ok := val.([]byte); ok {
		// VERY IMPORTANT: we need to clone the bytes here
		// The sql driver will reuse the same bytes RAM slots for future queries
		data = bytes.Clone(b)
	} else if s, ok := val.(string); ok {
		data = []byte(s)
	} else if val == nil {
		return nil
	}

	return w.UnmarshalJSON(data)
}

func (w WebTemplate) Value() (driver.Value, error) {
	return w.MarshalJSON()
}

// MarshalJSON implements custom JSON marshaling for WebTemplate
func (w WebTemplate) MarshalJSON() ([]byte, error) {
	type Alias WebTemplate
	return json.Marshal(&struct {
		*Alias
	}{
		Alias: (*Alias)(&w),
	})
}

// UnmarshalJSON implements custom JSON unmarshaling for WebTemplate
func (w *WebTemplate) UnmarshalJSON(data []byte) error {
	type Alias WebTemplate
	aux := (*Alias)(w)

	if err := json.Unmarshal(data, &aux); err != nil {
		return fmt.Errorf("failed to unmarshal WebTemplate: %w", err)
	}

	return nil
}

//go:generate mockgen -destination mocks/mock_template_service.go -package mocks github.com/Notifuse/notifuse/internal/domain TemplateService
//go:generate mockgen -destination mocks/mock_template_repository.go -package mocks github.com/Notifuse/notifuse/internal/domain TemplateRepository

// Request/Response types
type CreateTemplateRequest struct {
	WorkspaceID     string                         `json:"workspace_id"`
	ID              string                         `json:"id"`
	Name            string                         `json:"name"`
	Channel         string                         `json:"channel"`
	Email           *EmailTemplate                 `json:"email,omitempty"`
	Web             *WebTemplate                   `json:"web,omitempty"`
	Category        string                         `json:"category"`
	TemplateMacroID *string                        `json:"template_macro_id,omitempty"`
	TestData        MapOfAny                       `json:"test_data,omitempty"`
	Settings        MapOfAny                       `json:"settings,omitempty"`
	Translations    map[string]TemplateTranslation `json:"translations,omitempty"`
}

func (r *CreateTemplateRequest) Validate() (template *Template, workspaceID string, err error) {
	if r.WorkspaceID == "" {
		return nil, "", fmt.Errorf("invalid create template request: workspace_id is required")
	}
	if err := validateTemplateID(r.ID); err != nil {
		return nil, "", fmt.Errorf("invalid create template request: %w", err)
	}

	if err := validateTemplateName(r.Name); err != nil {
		return nil, "", fmt.Errorf("invalid create template request: %w", err)
	}

	if r.Channel == "" {
		return nil, "", fmt.Errorf("invalid create template request: channel is required")
	}
	if len(r.Channel) > 20 {
		return nil, "", fmt.Errorf("invalid create template request: channel length must be between 1 and 20")
	}

	// Validate channel is either email or web
	if r.Channel != ChannelEmail && r.Channel != ChannelWeb {
		return nil, "", fmt.Errorf("invalid create template request: channel must be either '%s' or '%s'", ChannelEmail, ChannelWeb)
	}

	if r.Category == "" {
		return nil, "", fmt.Errorf("invalid create template request: category is required")
	}
	if len(r.Category) > 20 {
		return nil, "", fmt.Errorf("invalid create template request: category length must be between 1 and 20")
	}

	// Channel-specific validation
	switch r.Channel {
	case ChannelEmail:
		if r.Email == nil {
			return nil, "", fmt.Errorf("invalid create template request: email is required for channel '%s'", ChannelEmail)
		}
		if r.Web != nil {
			return nil, "", fmt.Errorf("invalid create template request: web must be nil for channel '%s'", ChannelEmail)
		}
		if err := r.Email.Validate(r.TestData); err != nil {
			return nil, "", fmt.Errorf("invalid create template request: %w", err)
		}
	case ChannelWeb:
		if r.Web == nil {
			return nil, "", fmt.Errorf("invalid create template request: web is required for channel '%s'", ChannelWeb)
		}
		if r.Email != nil {
			return nil, "", fmt.Errorf("invalid create template request: email must be nil for channel '%s'", ChannelWeb)
		}
		if err := r.Web.Validate(r.TestData); err != nil {
			return nil, "", fmt.Errorf("invalid create template request: %w", err)
		}
	}

	if err := validateTranslations(r.Translations, r.Channel, r.TestData); err != nil {
		return nil, "", fmt.Errorf("invalid create template request: %w", err)
	}

	return &Template{
		ID:              r.ID,
		Name:            r.Name,
		Version:         1, // Start with version 1 for new templates
		Channel:         r.Channel,
		Email:           r.Email,
		Web:             r.Web,
		Category:        r.Category,
		TemplateMacroID: r.TemplateMacroID,
		TestData:        r.TestData,
		Settings:        r.Settings,
		Translations:    r.Translations,
	}, r.WorkspaceID, nil
}

type GetTemplatesRequest struct {
	WorkspaceID string `json:"workspace_id"`
	Category    string `json:"category,omitempty"`
	Channel     string `json:"channel,omitempty"`
}

func (r *GetTemplatesRequest) FromURLParams(queryParams url.Values) (err error) {
	r.WorkspaceID = queryParams.Get("workspace_id")
	r.Category = queryParams.Get("category")
	r.Channel = queryParams.Get("channel")

	if r.WorkspaceID == "" {
		return fmt.Errorf("invalid get templates request: workspace_id is required")
	}
	if len(r.WorkspaceID) > 20 {
		return fmt.Errorf("invalid get templates request: workspace_id length must be between 1 and 20")
	}

	if r.Category != "" {
		if len(r.Category) > 20 {
			return fmt.Errorf("invalid get templates request: category length must be between 1 and 20")
		}
	}

	if r.Channel != "" {
		if len(r.Channel) > 20 {
			return fmt.Errorf("invalid get templates request: channel length must be between 1 and 20")
		}
	}

	return nil
}

type GetTemplateRequest struct {
	WorkspaceID string `json:"workspace_id"`
	ID          string `json:"id"`
	Version     int64  `json:"version,omitempty"`
}

func (r *GetTemplateRequest) FromURLParams(queryParams url.Values) (err error) {
	r.WorkspaceID = queryParams.Get("workspace_id")
	r.ID = queryParams.Get("id")
	versionStr := queryParams.Get("version")

	if r.WorkspaceID == "" {
		return fmt.Errorf("invalid get template request: workspace_id is required")
	}

	if err := validateTemplateID(r.ID); err != nil {
		return fmt.Errorf("invalid get template request: %w", err)
	}

	if versionStr != "" {
		version, err := strconv.ParseInt(versionStr, 10, 64)
		if err != nil {
			return fmt.Errorf("invalid get template request: version must be a valid integer")
		}
		r.Version = version
	}

	return nil
}

type UpdateTemplateRequest struct {
	WorkspaceID     string                         `json:"workspace_id"`
	ID              string                         `json:"id"`
	Name            string                         `json:"name"`
	Channel         string                         `json:"channel"`
	Email           *EmailTemplate                 `json:"email,omitempty"`
	Web             *WebTemplate                   `json:"web,omitempty"`
	Category        string                         `json:"category"`
	TemplateMacroID *string                        `json:"template_macro_id,omitempty"`
	TestData        MapOfAny                       `json:"test_data,omitempty"`
	Settings        MapOfAny                       `json:"settings,omitempty"`
	Translations    map[string]TemplateTranslation `json:"translations,omitempty"`
	// BaseVersion is the revision the edit is based on. 0 (unset) skips the
	// optimistic-concurrency check and preserves legacy last-writer-wins behavior.
	BaseVersion int64 `json:"base_version,omitempty"`
}

func (r *UpdateTemplateRequest) Validate() (template *Template, workspaceID string, err error) {
	if r.WorkspaceID == "" {
		return nil, "", fmt.Errorf("invalid update template request: workspace_id is required")
	}
	if err := validateTemplateID(r.ID); err != nil {
		return nil, "", fmt.Errorf("invalid update template request: %w", err)
	}

	if err := validateTemplateName(r.Name); err != nil {
		return nil, "", fmt.Errorf("invalid update template request: %w", err)
	}

	if r.Channel == "" {
		return nil, "", fmt.Errorf("invalid update template request: channel is required")
	}
	if len(r.Channel) > 20 {
		return nil, "", fmt.Errorf("invalid update template request: channel length must be between 1 and 20")
	}

	// Validate channel is either email or web
	if r.Channel != ChannelEmail && r.Channel != ChannelWeb {
		return nil, "", fmt.Errorf("invalid update template request: channel must be either '%s' or '%s'", ChannelEmail, ChannelWeb)
	}

	if r.Category == "" {
		return nil, "", fmt.Errorf("invalid update template request: category is required")
	}
	if len(r.Category) > 20 {
		return nil, "", fmt.Errorf("invalid update template request: category length must be between 1 and 20")
	}

	// Channel-specific validation
	switch r.Channel {
	case ChannelEmail:
		if r.Email == nil {
			return nil, "", fmt.Errorf("invalid update template request: email is required for channel '%s'", ChannelEmail)
		}
		if r.Web != nil {
			return nil, "", fmt.Errorf("invalid update template request: web must be nil for channel '%s'", ChannelEmail)
		}
		if err := r.Email.Validate(r.TestData); err != nil {
			return nil, "", fmt.Errorf("invalid update template request: %w", err)
		}
	case ChannelWeb:
		if r.Web == nil {
			return nil, "", fmt.Errorf("invalid update template request: web is required for channel '%s'", ChannelWeb)
		}
		if r.Email != nil {
			return nil, "", fmt.Errorf("invalid update template request: email must be nil for channel '%s'", ChannelWeb)
		}
		if err := r.Web.Validate(r.TestData); err != nil {
			return nil, "", fmt.Errorf("invalid update template request: %w", err)
		}
	}

	if err := validateTranslations(r.Translations, r.Channel, r.TestData); err != nil {
		return nil, "", fmt.Errorf("invalid update template request: %w", err)
	}

	return &Template{
		ID:              r.ID,
		Name:            r.Name,
		Channel:         r.Channel,
		Email:           r.Email,
		Web:             r.Web,
		Category:        r.Category,
		TemplateMacroID: r.TemplateMacroID,
		TestData:        r.TestData,
		Settings:        r.Settings,
		Translations:    r.Translations,
		// Carry the client's base version into the service so it can detect a
		// stale-base save. The service reconciles Version before persisting.
		Version: r.BaseVersion,
	}, r.WorkspaceID, nil
}

type DeleteTemplateRequest struct {
	WorkspaceID string `json:"workspace_id"`
	ID          string `json:"id"`
}

func (r *DeleteTemplateRequest) Validate() (workspaceID string, id string, err error) {
	if r.WorkspaceID == "" {
		return "", "", fmt.Errorf("invalid delete template request: workspace_id is required")
	}

	if err := validateTemplateID(r.ID); err != nil {
		return "", "", fmt.Errorf("invalid delete template request: %w", err)
	}

	return r.WorkspaceID, r.ID, nil
}

// --- Compile Request/Response ---

// Use types from notifuse_mjml package
type CompileTemplateRequest = notifuse_mjml.CompileTemplateRequest
type CompileTemplateResponse = notifuse_mjml.CompileTemplateResponse

// TemplateService provides operations for managing templates
type TemplateService interface {
	// CreateTemplate creates a new template
	CreateTemplate(ctx context.Context, workspaceID string, template *Template) error

	// GetTemplateByID retrieves a template by ID and optional version
	GetTemplateByID(ctx context.Context, workspaceID string, id string, version int64) (*Template, error)

	// GetTemplates retrieves all templates
	GetTemplates(ctx context.Context, workspaceID string, category string, channel string) ([]*Template, error)

	// UpdateTemplate updates an existing template
	UpdateTemplate(ctx context.Context, workspaceID string, template *Template) error

	// DeleteTemplate deletes a template by ID
	DeleteTemplate(ctx context.Context, workspaceID string, id string) error

	// CompileTemplate compiles a visual editor tree to MJML and HTML
	CompileTemplate(ctx context.Context, payload CompileTemplateRequest) (*CompileTemplateResponse, error) // Use notifuse_mjml.EmailBlock

	// GetTemplateUsage counts what uses each template, or one template when templateID is
	// set, over the object types the member may read.
	GetTemplateUsage(ctx context.Context, workspaceID string, templateID string) (*TemplateUsage, error)
}

// TemplateRepository provides database operations for templates
type TemplateRepository interface {
	// CreateTemplate creates a new template in the database
	CreateTemplate(ctx context.Context, workspaceID string, template *Template) error

	// GetTemplateByID retrieves a template by its ID and optional version
	GetTemplateByID(ctx context.Context, workspaceID string, id string, version int64) (*Template, error)

	// GetTemplateLatestVersion retrieves the latest version of a template
	GetTemplateLatestVersion(ctx context.Context, workspaceID string, id string) (int64, error)

	// GetTemplates retrieves all templates
	GetTemplates(ctx context.Context, workspaceID string, category string, channel string) ([]*Template, error)

	// UpdateTemplate creates a new version of an existing template. baseVersion is the
	// revision the caller's edit was based on; the insert only proceeds when it still
	// matches the latest version (baseVersion == 0 skips the check). Returns
	// *ErrTemplateVersionConflict when a concurrent edit advanced the version.
	UpdateTemplate(ctx context.Context, workspaceID string, template *Template, baseVersion int64) error

	// DeleteTemplate deletes a template
	DeleteTemplate(ctx context.Context, workspaceID string, id string) error

	// GetTemplateUsage counts, for the given object types only, what uses each template (or
	// only templateID when set, with its references). HiddenTypes is left empty.
	GetTemplateUsage(ctx context.Context, workspaceID string, templateID string, types []TemplateUsageType) (*TemplateUsage, error)
}

// TemplateUsageType is a kind of object that can use a template.
type TemplateUsageType string

const (
	TemplateUsageTypeBroadcasts                 TemplateUsageType = "broadcasts"
	TemplateUsageTypeTransactionalNotifications TemplateUsageType = "transactional_notifications"
	TemplateUsageTypeAutomations                TemplateUsageType = "automations"
	TemplateUsageTypeLists                      TemplateUsageType = "lists"
)

// TemplateUsageTypes lists every TemplateUsageType, in the order of the response.
var TemplateUsageTypes = []TemplateUsageType{
	TemplateUsageTypeBroadcasts,
	TemplateUsageTypeTransactionalNotifications,
	TemplateUsageTypeAutomations,
	TemplateUsageTypeLists,
}

// TemplateUsageCounts holds, for one template, how many objects of each type use it. A type
// the member may not read stays nil and is left out of the JSON, so it never reads as 0.
type TemplateUsageCounts struct {
	Broadcasts                 *int `json:"broadcasts,omitempty"`
	TransactionalNotifications *int `json:"transactional_notifications,omitempty"`
	Automations                *int `json:"automations,omitempty"`
	Lists                      *int `json:"lists,omitempty"`
}

// Set sets the counter of type t to n; an unknown type is ignored.
func (c *TemplateUsageCounts) Set(t TemplateUsageType, n int) {
	switch t {
	case TemplateUsageTypeBroadcasts:
		c.Broadcasts = &n
	case TemplateUsageTypeTransactionalNotifications:
		c.TransactionalNotifications = &n
	case TemplateUsageTypeAutomations:
		c.Automations = &n
	case TemplateUsageTypeLists:
		c.Lists = &n
	}
}

// TemplateUsageReferenceType names one object in references.
type TemplateUsageReferenceType string

const (
	TemplateUsageReferenceBroadcast                 TemplateUsageReferenceType = "broadcast"
	TemplateUsageReferenceTransactionalNotification TemplateUsageReferenceType = "transactional_notification"
	TemplateUsageReferenceAutomation                TemplateUsageReferenceType = "automation"
	TemplateUsageReferenceList                      TemplateUsageReferenceType = "list"
)

// TemplateUsageReference is one object using the template asked for. Status is set for
// broadcasts and automations only.
type TemplateUsageReference struct {
	Type   TemplateUsageReferenceType `json:"type"`
	ID     string                     `json:"id"`
	Name   string                     `json:"name"`
	Status string                     `json:"status,omitempty"`
}

// TemplateUsage is the response of templates.usage. Usage holds only templates used at least
// once. References is set, possibly empty, exactly when one template is asked for: at most
// TemplateUsageReferenceLimit objects per type, while the counts in Usage stay exact.
type TemplateUsage struct {
	Usage       map[string]*TemplateUsageCounts `json:"usage"`
	References  *[]TemplateUsageReference       `json:"references,omitempty"`
	HiddenTypes []TemplateUsageType             `json:"hidden_types"`
}

// TemplateUsageReferenceLimit caps the references returned per object type.
const TemplateUsageReferenceLimit = 50

// NewTemplateUsage returns an empty usage whose collections encode as {} and [], with
// references when one template is asked for.
func NewTemplateUsage(withReferences bool) TemplateUsage {
	u := TemplateUsage{
		Usage:       map[string]*TemplateUsageCounts{},
		HiddenTypes: []TemplateUsageType{},
	}
	if withReferences {
		refs := []TemplateUsageReference{}
		u.References = &refs
	}
	return u
}

// GetTemplateUsageRequest is the query of templates.usage.
type GetTemplateUsageRequest struct {
	WorkspaceID string `json:"workspace_id"`
	TemplateID  string `json:"template_id,omitempty"`
}

func (r *GetTemplateUsageRequest) FromURLParams(queryParams url.Values) error {
	r.WorkspaceID = queryParams.Get("workspace_id")
	r.TemplateID = queryParams.Get("template_id")
	if r.WorkspaceID == "" {
		return fmt.Errorf("invalid get template usage request: workspace_id is required")
	}
	// The ID is compared with a text column: PostgreSQL refuses a NUL byte or invalid UTF-8.
	if !utf8.ValidString(r.TemplateID) || strings.ContainsRune(r.TemplateID, 0) {
		return fmt.Errorf("invalid get template usage request: template_id must be valid UTF-8 text without NUL bytes")
	}
	return nil
}

// ErrTemplateNotFound is returned when a template is not found
type ErrTemplateNotFound struct {
	Message string
}

func (e *ErrTemplateNotFound) Error() string {
	return e.Message
}

// ErrTemplateExists is returned on a UNIQUE violation (PG 23505) of the templates
// primary key (id, version). Creation always writes version 1, so this means the id
// is taken. The handler turns it into a 400 naming the id; without it the caller gets
// a 500 and no way to learn the id is already in use.
//
// Deleted reports that the id belongs to a soft-deleted template. Deletion keeps every
// version, because messages already sent are rendered from them, so the id stays taken;
// without saying so the author deletes a template, re-creates it and is told the id is
// in use by a template no list shows.
type ErrTemplateExists struct {
	Message string
	Deleted bool
}

func (e *ErrTemplateExists) Error() string {
	return e.Message
}

// ErrEditorModeChange is returned when attempting to switch a template's editor mode
type ErrEditorModeChange struct {
	Message string
}

func (e *ErrEditorModeChange) Error() string {
	return e.Message
}

// ErrTemplateVersionConflict is returned when an update is based on a stale revision:
// the template was modified by someone else since the client loaded it.
type ErrTemplateVersionConflict struct {
	BaseVersion   int64
	LatestVersion int64
}

func (e *ErrTemplateVersionConflict) Error() string {
	return fmt.Sprintf("template was modified: edit is based on version %d but latest is %d", e.BaseVersion, e.LatestVersion)
}

// TemplateDataRequest groups parameters for building template data
type TemplateDataRequest struct {
	WorkspaceID         string                         `json:"workspace_id"`
	WorkspaceSecretKey  string                         `json:"workspace_secret_key"`
	WorkspaceWebsiteURL string                         `json:"workspace_website_url,omitempty"`
	ContactWithList     ContactWithList                `json:"contact_with_list"`
	MessageID           string                         `json:"message_id"`
	ProvidedData        MapOfAny                       `json:"provided_data,omitempty"`
	TrackingSettings    notifuse_mjml.TrackingSettings `json:"tracking_settings"`
	Broadcast           *Broadcast                     `json:"broadcast,omitempty"`
	// WebVersion fills view_in_browser_url with a signed link to the web version of
	// this message. Set by broadcasts and automations only: transactional emails can
	// carry sign-in or reset links that must not be readable from a shareable URL.
	WebVersion bool `json:"web_version,omitempty"`
}

// Validate ensures that the template data request has all required fields
func (r *TemplateDataRequest) Validate() error {
	if r.WorkspaceID == "" {
		return fmt.Errorf("workspace_id is required")
	}
	if r.WorkspaceSecretKey == "" {
		return fmt.Errorf("workspace_secret_key is required")
	}
	if r.MessageID == "" {
		return fmt.Errorf("message_id is required")
	}
	return nil
}

// BuildTemplateData creates a template data map with flexible options
func BuildTemplateData(req TemplateDataRequest) (MapOfAny, error) {
	if err := req.Validate(); err != nil {
		return nil, fmt.Errorf("invalid template data request: %w", err)
	}

	templateData := MapOfAny{}

	// Add provided data as default data if available
	if req.ProvidedData != nil {
		for key, value := range req.ProvidedData {
			templateData[key] = value
		}
	}

	var emailHMAC string

	if req.ContactWithList.Contact != nil {

		// Use all contact data
		contactData, err := req.ContactWithList.Contact.ToMapOfAny()
		if err != nil {
			return nil, fmt.Errorf("failed to convert contact to template data: %w", err)
		}

		// generate hmac for notification center auth
		emailHMAC = ComputeEmailHMAC(req.ContactWithList.Contact.Email, req.WorkspaceSecretKey)

		templateData["contact"] = contactData

		// The notification center, its tracking dialog and the one-click tracking opt-out
		// (which asks for a confirmation before it writes anything). TrackLinks sends them,
		// and the list links below, as written: they are not clicks on the email's content.
		links := ContactLinks{
			Endpoint:    req.TrackingSettings.Endpoint,
			WorkspaceID: req.WorkspaceID,
			Email:       req.ContactWithList.Contact.Email,
			EmailHMAC:   emailHMAC,
		}
		for key, value := range links.ContactURLs() {
			templateData[key] = value
		}

	} else {
		// Create empty contact object if none provided
		templateData["contact"] = MapOfAny{}
	}

	// Add broadcast data if available
	if req.Broadcast != nil {
		templateData["broadcast"] = MapOfAny{
			"id":   req.Broadcast.ID,
			"name": req.Broadcast.Name,
		}

		// Add UTM parameters from broadcast if available
		if req.TrackingSettings.UTMSource != "" {
			templateData["utm_source"] = req.TrackingSettings.UTMSource
		}
		if req.TrackingSettings.UTMMedium != "" {
			templateData["utm_medium"] = req.TrackingSettings.UTMMedium
		}
		if req.TrackingSettings.UTMCampaign != "" {
			templateData["utm_campaign"] = req.TrackingSettings.UTMCampaign
		}
		if req.TrackingSettings.UTMTerm != "" {
			templateData["utm_term"] = req.TrackingSettings.UTMTerm
		}
		if req.TrackingSettings.UTMContent != "" {
			templateData["utm_content"] = req.TrackingSettings.UTMContent
		}
	}

	// Add list data and unsubscribe link if available (requires contact for email-based unsubscribe URLs)
	if req.ContactWithList.ListID != "" && req.WorkspaceID != "" && req.ContactWithList.Contact != nil {

		templateData["list"] = MapOfAny{
			"id":   req.ContactWithList.ListID,
			"name": req.ContactWithList.ListName,
		}

		// The unsubscribe link, the one-click unsubscribe (its email_hmac is required: the public
		// /unsubscribe-oneclick endpoint has no bearer token, so ListService.UnsubscribeFromLists
		// authenticates the request by verifying this HMAC, RFC 8058) and the double opt-in link.
		links := ContactLinks{
			Endpoint:    req.TrackingSettings.Endpoint,
			WorkspaceID: req.WorkspaceID,
			MessageID:   req.MessageID,
			Email:       req.ContactWithList.Contact.Email,
			EmailHMAC:   emailHMAC,
			ListID:      req.ContactWithList.ListID,
			ListName:    req.ContactWithList.ListName,
		}
		for key, value := range links.ListURLs() {
			templateData[key] = value
		}
	}

	// Add global feed data if the broadcast carries a payload. Presence is the only condition:
	// a disabled feed with data is the client supplying its own payload rather than asking for a
	// fetch, and dropping a payload the client no longer wants happens on the broadcast save that
	// switches the feed off, not here.
	if req.Broadcast != nil && req.Broadcast.DataFeed != nil && req.Broadcast.DataFeed.GlobalFeedData != nil {
		templateData["global_feed"] = req.Broadcast.DataFeed.GlobalFeedData
	}

	// Expose workspace URLs for composing links from relative paths.
	//   - base_url: the tracking endpoint (resolved CustomEndpointURL, or API endpoint fallback),
	//     used for unsubscribe/tracking/notification-center links on the Notifuse domain.
	//   - website_url: the workspace's public Website URL, for composing application links
	//     (e.g. "{{ workspace.website_url }}/users/verify/xxx").
	templateData["workspace"] = BuildWorkspaceTemplateVars(req.TrackingSettings.Endpoint, req.WorkspaceWebsiteURL)

	// Add tracking data
	templateData["message_id"] = req.MessageID

	// Open tracking URL (with timestamp for bot detection), signed with the
	// workspace's tracking key like the pixel TrackLinks inserts. An empty secret,
	// which BeforeSave rules out, leaves the key empty and the token unsigned.
	// Empty when the send decided not to track opens for this recipient: a
	// template using it would otherwise put the pixel back.
	templateData["tracking_opens_url"] = ""
	if !req.TrackingSettings.SuppressOpens {
		templateData["tracking_opens_url"] = notifuse_mjml.GenerateOpenTrackingURL(
			TrackingSigningKey(req.WorkspaceSecretKey), req.WorkspaceID, req.MessageID, req.TrackingSettings.Endpoint, time.Now().Unix())
	}

	// Web version link. Outside its scope the key renders empty, but a value the caller
	// supplied (a transactional API payload, template test data) is left alone.
	if req.WebVersion {
		templateData["view_in_browser_url"] = ""
		// The token signs the link's host: the page opens there, never on another
		// workspace's domain.
		viewHost := trackingtoken.HostOf(req.TrackingSettings.Endpoint)
		if viewToken, err := trackingtoken.MintView(TrackingSigningKey(req.WorkspaceSecretKey), req.MessageID, req.WorkspaceID, time.Now().Unix(), viewHost); err == nil {
			templateData["view_in_browser_url"] = strings.TrimRight(req.TrackingSettings.Endpoint, "/") + "/v/" + viewToken
		}
	} else if _, supplied := templateData["view_in_browser_url"]; !supplied {
		templateData["view_in_browser_url"] = ""
	}

	return templateData, nil
}

// TrackingSigningKey returns the key that signs a workspace's tracked links, derived
// from its secret key, or nil for an empty secret (which BeforeSave rules out): links are
// then minted unsigned, which still tracks but never redirects without a check.
func TrackingSigningKey(workspaceSecretKey string) []byte {
	key, err := trackingtoken.DeriveKey(workspaceSecretKey)
	if err != nil {
		return nil
	}
	return key
}

// ContactLinks holds what the links a send builds for its contact are made of: the
// notification center, tracking and list (unsubscribe, one-click, confirm) links.
// BuildTemplateData builds them at send time; PreviewContactLinks rebuilds the
// template editor's preview ones the same way, from its test contact.
type ContactLinks struct {
	Endpoint    string
	WorkspaceID string
	MessageID   string
	Email       string
	EmailHMAC   string
	ListID      string
	ListName    string
}

func (l ContactLinks) notificationCenter(params url.Values) string {
	return fmt.Sprintf("%s/notification-center?%s", l.Endpoint, params.Encode())
}

// ContactURLs returns the links every send to a contact carries.
func (l ContactLinks) ContactURLs() map[string]string {
	center := url.Values{}
	center.Set("email", l.Email)
	center.Set("email_hmac", l.EmailHMAC)
	center.Set("wid", l.WorkspaceID)

	tracking := url.Values{}
	tracking.Set("action", "tracking")
	tracking.Set("email", l.Email)
	tracking.Set("email_hmac", l.EmailHMAC)
	tracking.Set("wid", l.WorkspaceID)
	optout := url.Values{}
	for key, values := range tracking {
		optout[key] = values
	}
	optout.Set("action", "tracking_optout")

	return map[string]string{
		"notification_center_url":  l.notificationCenter(center),
		"tracking_preferences_url": l.notificationCenter(tracking),
		"tracking_optout_url":      l.notificationCenter(optout),
	}
}

// ListURLs returns the links of a send made for a list.
func (l ContactLinks) ListURLs() map[string]string {
	listAction := func(action string) string {
		params := url.Values{}
		params.Set("action", action)
		params.Set("lid", l.ListID)
		params.Set("lname", l.ListName)
		params.Set("wid", l.WorkspaceID)
		params.Set("mid", l.MessageID)
		params.Set("email", l.Email)
		params.Set("email_hmac", l.EmailHMAC)
		return l.notificationCenter(params)
	}
	oneclick := url.Values{}
	oneclick.Set("email", l.Email)
	oneclick.Set("email_hmac", l.EmailHMAC)
	oneclick.Set("lids", l.ListID)
	oneclick.Set("wid", l.WorkspaceID)
	oneclick.Set("mid", l.MessageID)
	return map[string]string{
		"unsubscribe_url":          listAction("unsubscribe"),
		"oneclick_unsubscribe_url": fmt.Sprintf("%s/unsubscribe-oneclick?%s", l.Endpoint, oneclick.Encode()),
		"confirm_subscription_url": listAction("confirm"),
	}
}

// PreviewEmailHMAC is the placeholder signature of the links in the template editor's test
// data: a preview link opens the notification center in its preview mode and signs nothing.
const PreviewEmailHMAC = "abc123"

// PreviewContactLinks rebuilds the preview links of a template's test data for its test
// contact, as a send builds them for the contact it goes to: the console seeds the test data
// with links made for john.doe@example.com, and a test contact changed since kept them. Only a
// link carrying the preview signature is rebuilt, so the data of a message really sent (shown
// again from the logs) keeps the links it went out with; a link the data does not hold is not
// added. The list links follow the test data's list. endpoint is asked for only when the data
// holds a preview link, so a caller can load it lazily. Returns whether anything changed.
func PreviewContactLinks(data map[string]any, endpoint func() string, workspaceID, messageID string) bool {
	previewKeys := map[string]bool{}
	for key, value := range data {
		if link, ok := value.(string); ok && isPreviewLink(link) {
			previewKeys[key] = true
		}
	}
	if len(previewKeys) == 0 {
		return false
	}
	contact, _ := data["contact"].(map[string]any)
	if typed, ok := data["contact"].(MapOfAny); ok {
		contact = typed
	}
	email, _ := contact["email"].(string)
	if email == "" {
		return false
	}
	if messageID == "" {
		messageID = "preview"
	}
	links := ContactLinks{Endpoint: strings.TrimRight(endpoint(), "/"), WorkspaceID: workspaceID, MessageID: messageID, Email: email, EmailHMAC: PreviewEmailHMAC}
	list, _ := data["list"].(map[string]any)
	if typed, ok := data["list"].(MapOfAny); ok {
		list = typed
	}
	links.ListID, _ = list["id"].(string)
	links.ListName, _ = list["name"].(string)

	built := links.ContactURLs()
	if links.ListID != "" {
		for key, value := range links.ListURLs() {
			built[key] = value
		}
	}
	changed := false
	for key, value := range built {
		if !previewKeys[key] || data[key] == value {
			continue
		}
		data[key] = value
		changed = true
	}
	return changed
}

// isPreviewLink reports whether a link carries the preview signature.
func isPreviewLink(link string) bool {
	parsed, err := url.Parse(link)
	if err != nil {
		return false
	}
	return parsed.Query().Get("email_hmac") == PreviewEmailHMAC
}

// BuildWorkspaceTemplateVars builds the `workspace` template object exposing the
// base URL and website URL for composing links from relative paths. Trailing
// slashes are trimmed so templates can write "{{ workspace.base_url }}/path".
// Shared by BuildTemplateData (send time) and the template compile/preview path
// so both render identical values.
func BuildWorkspaceTemplateVars(baseURL, websiteURL string) MapOfAny {
	return MapOfAny{
		"base_url":    strings.TrimRight(baseURL, "/"),
		"website_url": strings.TrimRight(websiteURL, "/"),
	}
}
