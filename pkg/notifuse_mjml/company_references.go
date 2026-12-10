package notifuse_mjml

import (
	"fmt"
	"strings"
)

// ReferencesCompanies reports whether rendering any of the given Liquid sources may read
// the contact's companies (contact.company, contact.companies). Senders call it on what
// they are about to render for a recipient (subject, preheader, MJML, text and the
// overrides of the send) and read the companies only when it says yes.
//
// Markup is found and cleaned the way the compiler finds and cleans it. A piece of markup
// counts when it names "compan" in any case, when it uses the contact variable otherwise
// than through a dotted field name (the whole contact can reach its companies), when it
// uses the variable self (Liquid's view of all the data, contact included), or when it
// indexes with "[" right after something that is not a variable name, a "]" or a quote
// (the key is only known at render time). Text outside markup never counts. A string
// literal that contains "compan" is a known false positive; contact.size is a known
// limit. Any field the compiler evaluates must be passed here too.
func ReferencesCompanies(sources ...string) bool {
	for _, source := range sources {
		for _, markup := range liquidMarkupRegex.FindAllString(source, -1) {
			if markupReferencesCompanies(cleanLiquidMarkup(markup)) {
				return true
			}
		}
	}
	return false
}

// CompileRequestReferencesCompanies reports whether compiling req may read the contact's
// companies. It reads what CompileTemplate reads: the MJML source in code mode (a non-empty
// MjmlSource), otherwise the visual tree's MJML and its display conditions; then the subject,
// the preview text, its override and the custom text. extra holds sources the sender renders
// outside the request, such as a subject rendered on its own.
func CompileRequestReferencesCompanies(req CompileTemplateRequest, extra ...string) bool {
	if req.MjmlSource != nil && *req.MjmlSource != "" {
		if ReferencesCompanies(*req.MjmlSource) {
			return true
		}
	} else if !isNilBlock(req.VisualEditorTree) {
		// The MJML holds markup split across blocks; the blocks' own content and attributes
		// hold it as the compiler reads it, before the MJML escapes it.
		if DisplayConditionsReferenceCompanies(req.VisualEditorTree) || ReferencesCompanies(ConvertJSONToMJMLRaw(req.VisualEditorTree)) ||
			blocksReferenceCompanies(req.VisualEditorTree) {
			return true
		}
	}
	for _, field := range []*string{req.Subject, req.SubjectPreview, req.SubjectPreviewOverride, req.Text} {
		if field != nil && ReferencesCompanies(*field) {
			return true
		}
	}
	return ReferencesCompanies(extra...)
}

// DisplayConditionsReferenceCompanies reports whether a display condition of any block of
// the visual tree tests a variable that names "compan" or is the whole contact (or self,
// or self.contact). Display conditions are JSON on the blocks: the renderer turns them into
// Liquid only while it renders, so they are not in the sources ReferencesCompanies reads.
func DisplayConditionsReferenceCompanies(root EmailBlock) bool {
	if isNilBlock(root) {
		return false
	}
	if cond := root.GetDisplayCondition(); cond != nil {
		for _, rule := range cond.Rules {
			if v := rule.Variable; strings.Contains(strings.ToLower(v), "compan") || v == "contact" || v == "self" || v == "self.contact" {
				return true
			}
		}
	}
	for _, child := range root.GetChildren() {
		if DisplayConditionsReferenceCompanies(child) {
			return true
		}
	}
	return false
}

// blocksReferenceCompanies reports whether the content or an attribute of a block of the
// tree, in the text the compiler renders it from (attributeText), references companies.
func blocksReferenceCompanies(root EmailBlock) bool {
	if isNilBlock(root) {
		return false
	}
	if content := root.GetContent(); content != nil && ReferencesCompanies(*content) {
		return true
	}
	for _, value := range root.GetAttributes() {
		if ReferencesCompanies(attributeText(value)) {
			return true
		}
	}
	for _, child := range root.GetChildren() {
		if blocksReferenceCompanies(child) {
			return true
		}
	}
	return false
}

// attributeText is the text formatSingleAttributeWithLiquid renders an attribute value from.
func attributeText(value interface{}) string {
	switch v := value.(type) {
	case nil, bool, *bool:
		return ""
	case string:
		return v
	case *string:
		if v == nil {
			return ""
		}
		return *v
	case map[string]interface{}:
		text, _ := formatBoxModelMap(v)
		return text
	default:
		return fmt.Sprintf("%v", v)
	}
}

func markupReferencesCompanies(markup string) bool {
	if strings.Contains(strings.ToLower(markup), "compan") {
		return true
	}
	return usesWholeContact(markup) || usesSelf(markup) || hasDynamicIndex(markup)
}

// usesSelf finds the identifier "self", through which Liquid reaches every variable.
func usesSelf(markup string) bool {
	const name = "self"
	for i := 0; ; {
		j := strings.Index(markup[i:], name)
		if j < 0 {
			return false
		}
		start := i + j
		end := start + len(name)
		i = end
		if start > 0 && (isLiquidIdentByte(markup[start-1]) || markup[start-1] == '.') {
			continue
		}
		if end < len(markup) && isLiquidIdentByte(markup[end]) {
			continue
		}
		return true
	}
}

// usesWholeContact finds the identifier "contact" not followed by "." and a field name.
func usesWholeContact(markup string) bool {
	const name = "contact"
	for i := 0; ; {
		j := strings.Index(markup[i:], name)
		if j < 0 {
			return false
		}
		start := i + j
		end := start + len(name)
		i = end
		if start > 0 && (isLiquidIdentByte(markup[start-1]) || markup[start-1] == '.') {
			continue // part of another identifier, or a field of another object
		}
		if end < len(markup) && isLiquidIdentByte(markup[end]) {
			continue // a longer identifier
		}
		if end+1 < len(markup) && markup[end] == '.' && isLiquidIdentByte(markup[end+1]) {
			continue // contact.<field>
		}
		return true
	}
}

// hasDynamicIndex finds a "[" that does not follow a variable name, a "]" or a quote.
func hasDynamicIndex(markup string) bool {
	for i := 0; i < len(markup); i++ {
		if markup[i] != '[' {
			continue
		}
		if i == 0 {
			return true
		}
		prev := markup[i-1]
		if !isLiquidIdentByte(prev) && prev != ']' && prev != '"' && prev != '\'' {
			return true
		}
	}
	return false
}

func isLiquidIdentByte(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}
