package domain

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// The OpenAPI drift guard for the list, segment, automation and contact-list
// routes. Integrations build their requests from openapi.json, so a method, an
// enum or a bound that disagrees with the server is a request that fails in
// production with nothing in the reference to explain why.
//
// A failure is never fixed by editing openapi.json: edit openapi/paths/*.yaml or
// openapi/components/schemas/*.yaml and re-run `make openapi-bundle`.

// TestOpenAPIListSegmentAutomationEndpointsArePublished pins each route to the
// one method its handler accepts; every other method is answered with 405.
func TestOpenAPIListSegmentAutomationEndpointsArePublished(t *testing.T) {
	spec := loadOpenAPIBundle(t)

	endpoints := map[string]string{
		"/api/lists.list":      "get",
		"/api/lists.get":       "get",
		"/api/lists.create":    "post",
		"/api/lists.update":    "post",
		"/api/lists.delete":    "post",
		"/api/lists.stats":     "get",
		"/api/lists.subscribe": "post",

		"/api/segments.list":     "get",
		"/api/segments.get":      "get",
		"/api/segments.create":   "post",
		"/api/segments.update":   "post",
		"/api/segments.delete":   "post",
		"/api/segments.rebuild":  "post",
		"/api/segments.preview":  "post",
		"/api/segments.contacts": "get",

		"/api/automations.create":         "post",
		"/api/automations.get":            "get",
		"/api/automations.list":           "get",
		"/api/automations.update":         "post",
		"/api/automations.delete":         "post",
		"/api/automations.activate":       "post",
		"/api/automations.pause":          "post",
		"/api/automations.nodeExecutions": "get",
		"/api/automations.nodeStats":      "get",

		"/api/contactLists.getByIDs":          "get",
		"/api/contactLists.getContactsByList": "get",
		"/api/contactLists.getListsByContact": "get",
		"/api/contactLists.updateStatus":      "post",
		"/api/contactLists.removeContact":     "post",
	}

	for endpoint, method := range endpoints {
		t.Run(endpoint, func(t *testing.T) {
			item, ok := openAPIValueAt(t, spec, []string{"paths", endpoint}).(map[string]interface{})
			require.Truef(t, ok, "openapi.json publishes no path item for %s", endpoint)

			_, documented := item[method]
			require.Truef(t, documented, "openapi.json documents %s but not as a %s; the handler only accepts %s", endpoint, strings.ToUpper(method), strings.ToUpper(method))

			for other := range item {
				if other == "parameters" || other == "summary" || other == "description" {
					continue
				}
				require.Equalf(t, method, other, "openapi.json documents %s on %s, which the handler answers with 405", strings.ToUpper(other), endpoint)
			}
		})
	}
}

// declaredStringConstants returns the values of every constant of the named type
// declared in this package's non-test files. Reading the declarations, rather than
// a list kept beside the test, is what makes a value added to the type fail the
// enum checks below until the reference lists it.
func declaredStringConstants(t *testing.T, typeName string) []string {
	t.Helper()

	fset := token.NewFileSet()
	packages, err := parser.ParseDir(fset, ".", func(info os.FileInfo) bool {
		return !strings.HasSuffix(info.Name(), "_test.go")
	}, 0)
	require.NoError(t, err)

	var values []string
	for _, pkg := range packages {
		for _, file := range pkg.Files {
			for _, decl := range file.Decls {
				gen, ok := decl.(*ast.GenDecl)
				if !ok || gen.Tok != token.CONST {
					continue
				}
				for _, spec := range gen.Specs {
					valueSpec := spec.(*ast.ValueSpec)
					ident, ok := valueSpec.Type.(*ast.Ident)
					if !ok || ident.Name != typeName {
						continue
					}
					for _, value := range valueSpec.Values {
						literal, ok := value.(*ast.BasicLit)
						require.Truef(t, ok && literal.Kind == token.STRING, "a %s constant is not a string literal", typeName)
						unquoted, err := strconv.Unquote(literal.Value)
						require.NoError(t, err)
						values = append(values, unquoted)
					}
				}
			}
		}
	}
	require.NotEmptyf(t, values, "no constant of type %s found; the type was renamed or its constants moved", typeName)
	sort.Strings(values)
	return values
}

func sortedCopy(values []string) []string {
	out := append([]string(nil), values...)
	sort.Strings(out)
	return out
}

// TestOpenAPIStatusEnumsMatchDeclaredConstants checks each documented enum
// against every constant the server declares for it, in both directions: a value
// the reference lists that the server never writes misleads a client as much as
// one it writes that the reference leaves out.
func TestOpenAPIStatusEnumsMatchDeclaredConstants(t *testing.T) {
	spec := loadOpenAPIBundle(t)

	cases := []struct {
		typeName string
		path     []string
	}{
		{"ContactListStatus", []string{"components", "schemas", "ContactList", "properties", "status", "enum"}},
		{"AutomationStatus", []string{"components", "schemas", "Automation", "properties", "status", "enum"}},
		{"NodeType", []string{"components", "schemas", "AutomationNode", "properties", "type", "enum"}},
		{"TriggerFrequency", []string{"components", "schemas", "AutomationTrigger", "properties", "frequency", "enum"}},
		{"SegmentStatus", []string{"components", "schemas", "Segment", "properties", "status", "enum"}},
		{"ContactAutomationStatus", []string{"components", "schemas", "ContactAutomation", "properties", "status", "enum"}},
		{"NodeAction", []string{"components", "schemas", "NodeExecution", "properties", "action", "enum"}},
		{"NodeType", []string{"components", "schemas", "NodeExecution", "properties", "node_type", "enum"}},
	}

	for _, tc := range cases {
		t.Run(tc.typeName+"/"+tc.path[2], func(t *testing.T) {
			documented := sortedCopy(openAPIStringsAt(t, spec, tc.path))
			require.Equal(t, declaredStringConstants(t, tc.typeName), documented,
				"%s must list exactly the %s values the server declares", strings.Join(tc.path, "."), tc.typeName)
		})
	}
}

// boundCheck runs a validator on a value of the documented maximum length and on
// one character more, so that the documented bound is the one the server applies
// and not merely one it happens to accept.
func boundCheck(t *testing.T, field string, maxLength int, validate func(string) error) {
	t.Helper()
	require.NoErrorf(t, validate(strings.Repeat("a", maxLength)), "%s: the documented maxLength %d is refused by the server", field, maxLength)
	require.Errorf(t, validate(strings.Repeat("a", maxLength+1)), "%s: the server accepts more than the documented maxLength %d", field, maxLength)
}

// patternCheck compares the documented pattern with the server's own validation
// on the same samples, so the reference neither refuses an id the server takes nor
// accepts one it rejects.
func patternCheck(t *testing.T, field, pattern string, validate func(string) error) {
	t.Helper()
	re := regexp.MustCompile(pattern)
	samples := []string{"abc123", "ABC", "abc_123", "é"}
	for c := byte(0x20); c <= 0x7e; c++ {
		samples = append(samples, "a"+string(c)+"1")
	}
	for _, sample := range samples {
		require.Equalf(t, validate(sample) == nil, re.MatchString(sample),
			"%s: the documented pattern %q and the server disagree on %q", field, pattern, sample)
	}
}

func TestOpenAPIListRequestBoundsMatchValidation(t *testing.T) {
	spec := loadOpenAPIBundle(t)
	schema := []string{"components", "schemas", "CreateListRequest", "properties"}

	createWithID := func(id string) error {
		_, _, err := (&CreateListRequest{WorkspaceID: "ws", ID: id, Name: "Newsletter"}).Validate()
		return err
	}
	createWithName := func(name string) error {
		_, _, err := (&CreateListRequest{WorkspaceID: "ws", ID: "newsletter", Name: name}).Validate()
		return err
	}

	patternCheck(t, "list id", openAPIStringAt(t, spec, append(schema, "id", "pattern")), createWithID)
	boundCheck(t, "list id", int(openAPINumberAt(t, spec, append(schema, "id", "maxLength"))), createWithID)
	boundCheck(t, "list name", int(openAPINumberAt(t, spec, append(schema, "name", "maxLength"))), createWithName)
}

func TestOpenAPISegmentRequestBoundsMatchValidation(t *testing.T) {
	spec := loadOpenAPIBundle(t)
	schema := []string{"components", "schemas", "CreateSegmentRequest", "properties"}

	leaf := &TreeNode{Kind: "leaf", Leaf: &TreeNodeLeaf{
		Source:      "contact_lists",
		ContactList: &ContactListCondition{Operator: "in", ListID: "newsletter"},
	}}
	create := func(id, name, color, timezone string) error {
		_, _, err := (&CreateSegmentRequest{WorkspaceID: "ws", ID: id, Name: name, Color: color, Timezone: timezone, Tree: leaf}).Validate()
		return err
	}

	withID := func(v string) error { return create(v, "Subscribers", "blue", "Europe/Paris") }
	patternCheck(t, "segment id", openAPIStringAt(t, spec, append(schema, "id", "pattern")), withID)
	boundCheck(t, "segment id", int(openAPINumberAt(t, spec, append(schema, "id", "maxLength"))), withID)
	boundCheck(t, "segment name", int(openAPINumberAt(t, spec, append(schema, "name", "maxLength"))),
		func(v string) error { return create("subscribers", v, "blue", "Europe/Paris") })
	boundCheck(t, "segment color", int(openAPINumberAt(t, spec, append(schema, "color", "maxLength"))),
		func(v string) error { return create("subscribers", "Subscribers", v, "Europe/Paris") })
	boundCheck(t, "segment timezone", int(openAPINumberAt(t, spec, append(schema, "timezone", "maxLength"))),
		func(v string) error { return create("subscribers", "Subscribers", "blue", v) })
}

func TestOpenAPIAutomationBoundsMatchValidation(t *testing.T) {
	spec := loadOpenAPIBundle(t)
	schema := []string{"components", "schemas", "Automation", "properties"}

	listID := "newsletter"
	automation := func(id, name string) error {
		return (&Automation{
			ID: id, WorkspaceID: "ws", Name: name, Status: AutomationStatusDraft,
			Trigger: &TimelineTriggerConfig{EventKind: "list.subscribed", ListID: &listID, Frequency: TriggerFrequencyOnce},
		}).Validate()
	}

	boundCheck(t, "automation id", int(openAPINumberAt(t, spec, append(schema, "id", "maxLength"))),
		func(v string) error { return automation(v, "Welcome") })
	boundCheck(t, "automation name", int(openAPINumberAt(t, spec, append(schema, "name", "maxLength"))),
		func(v string) error { return automation("welcome", v) })

	// A step: its id is bounded, and the fields the schema marks required are the
	// ones Validate refuses to go without.
	node := []string{"components", "schemas", "AutomationNode"}
	boundCheck(t, "automation step id", int(openAPINumberAt(t, spec, append(node, "properties", "id", "maxLength"))),
		func(v string) error {
			return (&AutomationNode{ID: v, AutomationID: "welcome", Type: NodeTypeDelay, Config: map[string]interface{}{}}).Validate()
		})
	require.ElementsMatch(t, []string{"id", "automation_id", "type", "config"}, openAPIStringsAt(t, spec, append(node, "required")))
	complete := func() *AutomationNode {
		return &AutomationNode{ID: "wait", AutomationID: "welcome", Type: NodeTypeDelay, Config: map[string]interface{}{}}
	}
	require.NoError(t, complete().Validate())
	for _, field := range openAPIStringsAt(t, spec, append(node, "required")) {
		n := complete()
		switch field {
		case "id":
			n.ID = ""
		case "automation_id":
			n.AutomationID = ""
		case "type":
			n.Type = ""
		case "config":
			n.Config = nil
		}
		require.Errorf(t, n.Validate(), "AutomationNode documents %s as required, but a step without it is accepted", field)
	}
}

// segmentLeafWith builds the smallest valid tree that carries value in the given
// enum field, so each documented value can be put through TreeNode.Validate.
func segmentTreeWith(field, value string) *TreeNode {
	listLeaf := func() *TreeNode {
		return &TreeNode{Kind: "leaf", Leaf: &TreeNodeLeaf{Source: "contact_lists", ContactList: &ContactListCondition{Operator: "in", ListID: "newsletter"}}}
	}
	timeline := func() *ContactTimelineCondition {
		return &ContactTimelineCondition{Kind: "email.opened", CountOperator: "at_least", CountValue: 1}
	}
	goal := func() *CustomEventsGoalCondition {
		two := 2.0
		return &CustomEventsGoalCondition{GoalType: "purchase", AggregateOperator: "sum", Operator: "gte", Value: 1, Value2: &two, TimeframeOperator: "anytime"}
	}
	filter := func() *DimensionFilter {
		return &DimensionFilter{FieldName: "country", FieldType: "string", Operator: "equals", StringValues: []string{"FR"}}
	}

	switch field {
	case "SegmentTreeNode.kind":
		if value == "branch" {
			return &TreeNode{Kind: value, Branch: &TreeNodeBranch{Operator: "and", Leaves: []*TreeNode{listLeaf()}}}
		}
		node := listLeaf()
		node.Kind = value
		return node
	case "SegmentTreeBranch.operator":
		return &TreeNode{Kind: "branch", Branch: &TreeNodeBranch{Operator: value, Leaves: []*TreeNode{listLeaf()}}}
	case "SegmentTreeLeaf.source":
		leaf := &TreeNodeLeaf{Source: value}
		switch value {
		case "contacts":
			leaf.Contact = &ContactCondition{Filters: []*DimensionFilter{filter()}}
		case "contact_lists":
			leaf.ContactList = &ContactListCondition{Operator: "in", ListID: "newsletter"}
		case "contact_timeline":
			leaf.ContactTimeline = timeline()
		case "custom_events_goals":
			leaf.CustomEventsGoal = goal()
		case "retention":
			leaf.Retention = &RetentionCondition{Operator: RetentionConditionExpiresWithinDays, Days: 30}
		}
		return &TreeNode{Kind: "leaf", Leaf: leaf}
	case "SegmentContactListCondition.operator":
		return &TreeNode{Kind: "leaf", Leaf: &TreeNodeLeaf{Source: "contact_lists", ContactList: &ContactListCondition{Operator: value, ListID: "newsletter"}}}
	case "SegmentContactTimelineCondition.count_operator":
		c := timeline()
		c.CountOperator = value
		return &TreeNode{Kind: "leaf", Leaf: &TreeNodeLeaf{Source: "contact_timeline", ContactTimeline: c}}
	case "SegmentContactTimelineCondition.timeframe_operator":
		c := timeline()
		c.TimeframeOperator = &value
		return &TreeNode{Kind: "leaf", Leaf: &TreeNodeLeaf{Source: "contact_timeline", ContactTimeline: c}}
	case "SegmentCustomEventsGoalCondition.goal_type", "SegmentCustomEventsGoalCondition.aggregate_operator",
		"SegmentCustomEventsGoalCondition.operator", "SegmentCustomEventsGoalCondition.timeframe_operator":
		g := goal()
		switch field {
		case "SegmentCustomEventsGoalCondition.goal_type":
			g.GoalType = value
		case "SegmentCustomEventsGoalCondition.aggregate_operator":
			g.AggregateOperator = value
		case "SegmentCustomEventsGoalCondition.operator":
			g.Operator = value
		case "SegmentCustomEventsGoalCondition.timeframe_operator":
			g.TimeframeOperator = value
			g.TimeframeValues = []string{"30"}
		}
		return &TreeNode{Kind: "leaf", Leaf: &TreeNodeLeaf{Source: "custom_events_goals", CustomEventsGoal: g}}
	case "SegmentDimensionFilter.field_type":
		f := filter()
		f.FieldType = value
		switch value {
		case "number":
			f.StringValues, f.NumberValues = nil, []float64{1}
		case "json":
			f.FieldName, f.JSONPath = "custom_json_1", []string{"plan"}
		}
		return &TreeNode{Kind: "leaf", Leaf: &TreeNodeLeaf{Source: "contacts", Contact: &ContactCondition{Filters: []*DimensionFilter{f}}}}
	}
	panic("no tree builder for " + field)
}

// TestOpenAPISegmentTreeEnumsAreAccepted puts every documented value of the
// segment condition enums through the server's tree validation, and an unknown
// value too, which must be refused: that second half proves the field is checked
// at all, so the first half is not passing against a validator that ignores it.
func TestOpenAPISegmentTreeEnumsAreAccepted(t *testing.T) {
	spec := loadOpenAPIBundle(t)

	fields := []string{
		"SegmentTreeNode.kind",
		"SegmentTreeBranch.operator",
		"SegmentTreeLeaf.source",
		"SegmentContactListCondition.operator",
		"SegmentContactTimelineCondition.count_operator",
		"SegmentContactTimelineCondition.timeframe_operator",
		"SegmentCustomEventsGoalCondition.goal_type",
		"SegmentCustomEventsGoalCondition.aggregate_operator",
		"SegmentCustomEventsGoalCondition.operator",
		"SegmentCustomEventsGoalCondition.timeframe_operator",
		"SegmentDimensionFilter.field_type",
	}

	for _, field := range fields {
		t.Run(field, func(t *testing.T) {
			parts := strings.SplitN(field, ".", 2)
			values := openAPIStringsAt(t, spec, []string{"components", "schemas", parts[0], "properties", parts[1], "enum"})
			require.NotEmpty(t, values)
			for _, value := range values {
				require.NoErrorf(t, segmentTreeWith(field, value).Validate(), "%s documents %q, which the server refuses", field, value)
			}
			require.Errorf(t, segmentTreeWith(field, "not_a_documented_value").Validate(), "%s is not validated by the server, so its enum pins nothing", field)
		})
	}
}

// The trigger event kinds a client may send are the ones the server accepts: the
// documented enum is compared with ValidEventKinds itself, so a kind added there
// fails this test until it is documented.
func TestOpenAPIAutomationTriggerEventKindsMatchServer(t *testing.T) {
	spec := loadOpenAPIBundle(t)
	documented := sortedCopy(openAPIStringsAt(t, spec, []string{"components", "schemas", "AutomationTrigger", "properties", "event_kind", "enum"}))
	require.Equal(t, sortedCopy(ValidEventKinds), documented)
}
