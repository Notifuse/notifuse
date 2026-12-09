package notifuse_mjml

import (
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
