package notifuse_mjml

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestReferencesCompanies(t *testing.T) {
	tests := []struct {
		name   string
		source string
		want   bool
	}{
		{name: "no markup", source: "<p>Hello</p>", want: false},
		{name: "text outside markup names the company", source: "<p>News from our company</p>", want: false},
		{name: "contact field", source: "Hi {{ contact.first_name }}", want: false},
		{name: "contact field with a filter", source: "{{ contact.first_name | default: 'there' | upcase }}", want: false},
		{name: "contact field in an if tag", source: "{% if contact.language == 'fr' %}Bonjour{% endif %}", want: false},
		{name: "primary company name", source: "{{ contact.company.name }}", want: true},
		{name: "companies loop", source: "{% for c in contact.companies %}{{ c.name }}{% endfor %}", want: true},
		{name: "company in another case", source: "{{ contact.COMPANY.name }}", want: true},
		{name: "company spelled with a zero-width space", source: "{{ contact.comp​any.name }}", want: true},
		{name: "company spelled with an html zero-width entity", source: "{{ contact.comp&#8203;any.name }}", want: true},
		{name: "compan in a string literal is a known false positive", source: `{{ "Our company" | upcase }}`, want: true},
		{name: "whole contact as json", source: "{{ contact | json }}", want: true},
		{name: "whole contact assigned", source: "{% assign c = contact %}{{ c.first_name }}", want: true},
		{name: "loop over the contact", source: "{% for x in contact %}{{ x }}{% endfor %}", want: true},
		{name: "contact by bracket", source: `{{ contact["company"].name }}`, want: true},
		{name: "contact by bracket with a variable key", source: "{{ contact[k].name }}", want: true},
		{name: "contact dot followed by a space", source: "{{ contact. x }}", want: true},
		{name: "contact at the end of the markup", source: "{{ contact }}", want: true},
		{name: "contact after a line break", source: "{{\ncontact | json }}", want: true},
		{name: "self reaches the whole contact", source: "{{ self.contact | json }}", want: true},
		{name: "self assigned and indexed", source: `{% assign c = self.contact %}{% assign f = "comp" | append: "any" %}{{ c[f].name }}`, want: true},
		{name: "self by bracket", source: `{% assign k = "cont" | append: "act" %}{{ self[k].first_name }}`, want: true},
		{name: "a variable ending in self", source: "{{ myself.name }}", want: false},
		{name: "a field named self of another object", source: "{{ order.self }}", want: false},
		{name: "another variable ending in contact", source: "{{ my_contact.name }}", want: false},
		{name: "a field named contact of another object", source: "{{ order.contact }}", want: false},
		{name: "bracket after a variable name", source: "{{ items[0] }}", want: false},
		{name: "chained brackets", source: `{{ feed["a"]["b"] }}`, want: false},
		{name: "nested index", source: "{{ a[0][1] }}", want: false},
		{name: "bracket at the start of an expression", source: "{{ [k].title }}", want: true},
		{name: "bracket after a filter", source: "{{ x | first | [k] }}", want: true},
		{name: "markup split across two blocks is read whole", source: "<mj-raw>{{ contact.</mj-raw><mj-raw>company.name }}</mj-raw>", want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, ReferencesCompanies(tt.source))
		})
	}

	t.Run("any of several sources", func(t *testing.T) {
		assert.True(t, ReferencesCompanies("Subject {{ contact.first_name }}", "", "{{ contact.company.name }}"))
		assert.False(t, ReferencesCompanies("Subject {{ contact.first_name }}", "", "plain text"))
		assert.False(t, ReferencesCompanies())
	})
}

func TestDisplayConditionsReferenceCompanies(t *testing.T) {
	block := func(rules ...DisplayConditionRule) EmailBlock {
		b := &MJTextBlock{BaseBlock: &BaseBlock{ID: "t", Type: MJMLComponentMjText}}
		if len(rules) > 0 {
			b.DisplayCondition = &DisplayCondition{Match: "all", Rules: rules}
		}
		return b
	}
	tree := func(children ...EmailBlock) EmailBlock {
		col := &MJColumnBlock{BaseBlock: &BaseBlock{ID: "col", Type: MJMLComponentMjColumn, Children: children}}
		sec := &MJSectionBlock{BaseBlock: &BaseBlock{ID: "sec", Type: MJMLComponentMjSection, Children: []EmailBlock{col}}}
		body := &MJBodyBlock{BaseBlock: &BaseBlock{ID: "body", Type: MJMLComponentMjBody, Children: []EmailBlock{sec}}}
		return &MJMLBlock{BaseBlock: &BaseBlock{ID: "root", Type: MJMLComponentMjml, Children: []EmailBlock{body}}}
	}

	assert.False(t, DisplayConditionsReferenceCompanies(nil))
	var nilRoot *MJMLBlock
	assert.False(t, DisplayConditionsReferenceCompanies(nilRoot), "a typed nil block")
	var nilText *MJTextBlock
	assert.False(t, DisplayConditionsReferenceCompanies(tree(nilText)), "a typed nil child")
	assert.False(t, DisplayConditionsReferenceCompanies(tree(block())))
	assert.False(t, DisplayConditionsReferenceCompanies(tree(block(DisplayConditionRule{Variable: "contact.language", Operator: DisplayConditionEq}))))
	assert.True(t, DisplayConditionsReferenceCompanies(tree(block(DisplayConditionRule{Variable: "contact.company.industry", Operator: DisplayConditionIsPresent}))))
	assert.True(t, DisplayConditionsReferenceCompanies(tree(block(DisplayConditionRule{Variable: "contact.Companies", Operator: DisplayConditionIsPresent}))))
	assert.True(t, DisplayConditionsReferenceCompanies(tree(block(), block(DisplayConditionRule{Variable: "contact", Operator: DisplayConditionIsPresent}))))
	assert.True(t, DisplayConditionsReferenceCompanies(tree(block(DisplayConditionRule{Variable: "self.contact", Operator: DisplayConditionIsPresent}))))
	assert.True(t, DisplayConditionsReferenceCompanies(tree(block(DisplayConditionRule{Variable: "self", Operator: DisplayConditionIsPresent}))))
}

// Every source in this corpus that renders differently once the contact has companies must
// be detected. The data differ only by contact.company and contact.companies.
func TestReferencesCompaniesAgreesWithRendering(t *testing.T) {
	corpus := []string{
		"Hi {{ contact.first_name }}",
		"{{ contact.company.name }}",
		"{{ contact.company.name | default: 'your team' }}",
		"{% if contact.company %}B2B{% else %}B2C{% endif %}",
		"{% for c in contact.companies %}{{ c.name }},{% endfor %}",
		"{{ contact | json }}",
		"{% assign c = contact %}{{ c.company.name }}",
		"{% for kv in contact %}{{ kv[0] }} {% endfor %}",
		`{{ contact["company"]["name"] }}`,
		"{{ contact.comp​any.name }}",
		"{{ contact.size }}",
		"News from our company",
	}
	without := map[string]interface{}{"contact": map[string]interface{}{"first_name": "Jean"}}
	with := map[string]interface{}{"contact": map[string]interface{}{
		"first_name": "Jean",
		"company":    map[string]interface{}{"name": "Acme"},
		"companies":  []interface{}{map[string]interface{}{"name": "Acme"}},
	}}
	for _, src := range corpus {
		t.Run(src, func(t *testing.T) {
			a, errA := ProcessLiquidTemplate(src, without, "test")
			b, errB := ProcessLiquidTemplate(src, with, "test")
			differs := a != b || (errA == nil) != (errB == nil)
			if differs && src != "{{ contact.size }}" { // contact.size is a documented limit
				assert.True(t, ReferencesCompanies(src), "rendering depends on companies: %q vs %q", a, b)
			}
		})
	}
}

func TestCompileRequestReferencesCompanies(t *testing.T) {
	str := func(s string) *string { return &s }
	text := func(id, content string, rules ...DisplayConditionRule) EmailBlock {
		b := &MJTextBlock{BaseBlock: NewBaseBlock(id, MJMLComponentMjText)}
		b.Content = str(content)
		if len(rules) > 0 {
			b.DisplayCondition = &DisplayCondition{Match: "all", Rules: rules}
		}
		return b
	}
	liquid := func(id, content string) EmailBlock {
		b := &MJLiquidBlock{BaseBlock: NewBaseBlock(id, MJMLComponentMjLiquid)}
		b.Content = str(content)
		return b
	}
	tree := func(sectionChildren []EmailBlock, columnChildren ...EmailBlock) EmailBlock {
		col := &MJColumnBlock{BaseBlock: NewBaseBlock("col", MJMLComponentMjColumn)}
		col.Children = columnChildren
		sec := &MJSectionBlock{BaseBlock: NewBaseBlock("sec", MJMLComponentMjSection)}
		sec.Children = []EmailBlock{col}
		body := &MJBodyBlock{BaseBlock: NewBaseBlock("body", MJMLComponentMjBody)}
		body.Children = append([]EmailBlock{sec}, sectionChildren...)
		root := &MJMLBlock{BaseBlock: NewBaseBlock("root", MJMLComponentMjml)}
		root.Children = []EmailBlock{body}
		return root
	}
	plain := func() EmailBlock { return tree(nil, text("t", "Hello {{ contact.first_name }}")) }
	withPreview := func(root EmailBlock, preview string) EmailBlock {
		p := &MJPreviewBlock{BaseBlock: NewBaseBlock("preview", MJMLComponentMjPreview)}
		p.Content = str(preview)
		head := &MJHeadBlock{BaseBlock: NewBaseBlock("head", MJMLComponentMjHead)}
		head.Children = []EmailBlock{p}
		root.SetChildren(append([]EmailBlock{head}, root.GetChildren()...))
		return root
	}
	button := func(id string, href interface{}) EmailBlock {
		b := &MJButtonBlock{BaseBlock: NewBaseBlock(id, MJMLComponentMjButton)}
		b.Content = str("Go")
		b.Attributes = map[string]interface{}{"href": href}
		return b
	}
	image := func(id, alt string) EmailBlock {
		b := &MJImageBlock{BaseBlock: NewBaseBlock(id, MJMLComponentMjImage)}
		b.Attributes = map[string]interface{}{"src": "https://example.com/a.png", "alt": alt}
		return b
	}
	code := func(body string) *string {
		return str(`<mjml><mj-body><mj-section><mj-column><mj-text>` + body + `</mj-text></mj-column></mj-section></mj-body></mjml>`)
	}

	tests := []struct {
		name  string
		req   CompileTemplateRequest
		extra []string
		want  bool
	}{
		{name: "empty request", req: CompileTemplateRequest{}, want: false},
		{name: "visual tree without mention", req: CompileTemplateRequest{VisualEditorTree: plain(), Subject: str("Hi {{ contact.first_name }}")}, want: false},
		{name: "visual text block", req: CompileTemplateRequest{VisualEditorTree: tree(nil, text("t", "{{ contact.company.name }}"))}, want: true},
		{name: "visual text block with a zero-width entity", req: CompileTemplateRequest{VisualEditorTree: tree(nil, text("t", "{{ contact.comp&#8203;any.name }}"))}, want: true},
		{name: "markup split across two liquid blocks", req: CompileTemplateRequest{VisualEditorTree: tree([]EmailBlock{liquid("l1", "<mj-section><mj-column><mj-text>{{ contact."), liquid("l2", "company.name }}</mj-text></mj-column></mj-section>")}, text("t", "x"))}, want: true},
		{name: "display condition on a company field", req: CompileTemplateRequest{VisualEditorTree: tree(nil, text("t", "B2B", DisplayConditionRule{Variable: "contact.company.industry", Operator: DisplayConditionIsPresent}))}, want: true},
		{name: "display condition on the whole contact", req: CompileTemplateRequest{VisualEditorTree: tree(nil, text("t", "x", DisplayConditionRule{Variable: "contact", Operator: DisplayConditionIsPresent}))}, want: true},
		{name: "preview block with a zero-width entity", req: CompileTemplateRequest{VisualEditorTree: withPreview(plain(), "For {{ contact.comp&#8203;any.name }}")}, want: true},
		{name: "box attribute with encoded braces", req: CompileTemplateRequest{VisualEditorTree: tree(nil, button("b", map[string]interface{}{"top": `{{ '&#125;&#125;' | append: contact.company.name }}`}))}, want: true},
		{name: "list attribute with encoded braces", req: CompileTemplateRequest{VisualEditorTree: tree(nil, button("b", []interface{}{`{{ '&#125;&#125;' | append: contact.company.name }}`}))}, want: true},
		{name: "image alt with encoded braces", req: CompileTemplateRequest{VisualEditorTree: tree(nil, image("i", `{{ '&#125;&#125;' | append: contact.company.name }}`))}, want: true},
		{name: "text outside markup", req: CompileTemplateRequest{VisualEditorTree: tree(nil, text("t", "News from our company"))}, want: false},
		{name: "code mode reads the source only", req: CompileTemplateRequest{MjmlSource: code("{{ contact.company.name }}"), VisualEditorTree: plain()}, want: true},
		{name: "code mode ignores a residual tree that names the company", req: CompileTemplateRequest{MjmlSource: code("Hello"), VisualEditorTree: tree(nil, text("t", "{{ contact.company.name }}"))}, want: false},
		{name: "empty mjml source compiles the tree", req: CompileTemplateRequest{MjmlSource: str(""), VisualEditorTree: tree(nil, text("t", "{{ contact.company.name }}"))}, want: true},
		{name: "subject alone", req: CompileTemplateRequest{VisualEditorTree: plain(), Subject: str("{{ contact.company.name }} news")}, want: true},
		{name: "subject preview alone", req: CompileTemplateRequest{VisualEditorTree: plain(), SubjectPreview: str("For {{ contact.company.name }}")}, want: true},
		{name: "subject preview override alone", req: CompileTemplateRequest{VisualEditorTree: plain(), SubjectPreviewOverride: str("For {{ contact.company.name }}")}, want: true},
		{name: "custom text alone", req: CompileTemplateRequest{VisualEditorTree: plain(), Text: str("Dear {{ contact.company.name }}")}, want: true},
		{name: "extra source alone", req: CompileTemplateRequest{VisualEditorTree: plain()}, extra: []string{"{{ contact.company.name }}"}, want: true},
		{name: "extra source without mention", req: CompileTemplateRequest{VisualEditorTree: plain()}, extra: []string{"Hi {{ contact.first_name }}"}, want: false},
	}

	without := MapOfAny{"contact": map[string]interface{}{"first_name": "Jean"}}
	with := MapOfAny{"contact": map[string]interface{}{
		"first_name": "Jean",
		"company":    map[string]interface{}{"name": "Acme", "industry": "Retail"},
		"companies":  []interface{}{map[string]interface{}{"name": "Acme"}},
	}}
	render := func(t *testing.T, req CompileTemplateRequest, extra []string, data MapOfAny) string {
		t.Helper()
		var out strings.Builder
		for _, src := range extra {
			s, err := ProcessLiquidTemplate(src, data, "extra")
			assert.NoError(t, err)
			out.WriteString(s + "\n")
		}
		if req.VisualEditorTree == nil && req.MjmlSource == nil {
			return out.String()
		}
		req.TemplateData = data
		resp, err := CompileTemplate(req)
		assert.NoError(t, err)
		if assert.NotNil(t, resp) && assert.True(t, resp.Success, "compile: %+v", resp.Error) {
			for _, p := range []*string{resp.Subject, resp.SubjectPreview, resp.HTML, resp.Text} {
				if p != nil {
					out.WriteString(*p + "\n")
				}
			}
		}
		return out.String()
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, CompileRequestReferencesCompanies(tt.req, tt.extra...))
			// The detection agrees with what the compiler renders: a positive case renders
			// differently once the contact has companies (the whole contact is a conservative
			// positive), a negative one renders the same with and without companies.
			if tt.want {
				if tt.name != "display condition on the whole contact" {
					assert.NotEqual(t, render(t, tt.req, tt.extra, without), render(t, tt.req, tt.extra, with))
				}
			} else {
				assert.Equal(t, render(t, tt.req, tt.extra, without), render(t, tt.req, tt.extra, with))
			}
		})
	}
}
