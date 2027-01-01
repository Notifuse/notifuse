package domain

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAuditCatalogue_EveryRouteIsInExactlyOneList(t *testing.T) {
	for route := range AuditedActions {
		_, read := AuditLoggedReads[route]
		_, excluded := AuditExcludedRoutes[route]
		assert.False(t, read, "%s is audited and a logged read", route)
		assert.False(t, excluded, "%s is audited and excluded", route)
	}
	for route := range AuditLoggedReads {
		_, excluded := AuditExcludedRoutes[route]
		assert.False(t, excluded, "%s is a logged read and excluded", route)
	}
}

func TestAuditCatalogue_CategoriesAreKnown(t *testing.T) {
	known := make(map[string]struct{}, len(AuditCategories))
	for _, category := range AuditCategories {
		known[category] = struct{}{}
	}
	require.Len(t, known, len(AuditCategories), "categories must be unique")

	for action, spec := range AuditedActions {
		_, ok := known[spec.Category]
		assert.True(t, ok, "%s has unknown category %q", action, spec.Category)
	}
	for route, read := range AuditLoggedReads {
		_, ok := known[read.Category]
		assert.True(t, ok, "%s has unknown category %q", route, read.Category)
		assert.NotEmpty(t, read.Action)
	}
	for action, spec := range AuditSystemActions {
		_, ok := known[spec.Category]
		assert.True(t, ok, "%s has unknown category %q", action, spec.Category)
	}
}

func TestAuditCatalogue_ExcludesTheDataPlane(t *testing.T) {
	// The exclusions that matter most: the routes an integration can hit
	// thousands of times a minute. If one of these ever became audited the log
	// would turn into a firehose.
	// lists.subscribe is no longer here: it is classified as audited so that a
	// re-subscription forced with the resubscribe flag leaves a trace, and its
	// handler skips every other call (AuditResubscribedListIDs).
	for _, route := range []string{"contacts.upsert", "customEvents.upsert", "transactional.send"} {
		_, excluded := AuditExcludedRoutes[route]
		assert.True(t, excluded, "%s must stay excluded", route)
		_, audited := AuditedActions[route]
		assert.False(t, audited)
	}
	// And the ones that must be there.
	for _, route := range []string{"workspaces.inviteMember", "workspaces.setUserPermissions", "workspaces.createAPIKey", "licence.set", "settings.update", "user.verify", "contacts.delete", "auditLogs.export"} {
		_, audited := AuditedActions[route]
		assert.True(t, audited, "%s must be audited", route)
	}
}

func TestAuditActionCatalogue_SortedUniqueAndComplete(t *testing.T) {
	catalogue := AuditActionCatalogue()
	require.Len(t, catalogue, len(AuditedActions)+len(AuditLoggedReads)+len(MCPAuditedActions)+len(AuditSelfRecordedRoutes)+len(AuditSystemActions))

	names := make([]string, len(catalogue))
	seen := make(map[string]struct{}, len(catalogue))
	for i, entry := range catalogue {
		names[i] = entry.Action
		_, dup := seen[entry.Action]
		assert.False(t, dup, "duplicate action %s", entry.Action)
		seen[entry.Action] = struct{}{}
		assert.NotEmpty(t, entry.Category, entry.Action)
	}
	assert.True(t, sort.StringsAreSorted(names))

	for _, action := range []string{AuditActionPurged, AuditActionRecordingStopped, AuditActionRecordingResumed, "contacts.export"} {
		_, ok := seen[action]
		assert.True(t, ok, "%s must be in the catalogue", action)
	}
}

// The routes only an MCP tool records are in the catalogue, so the console can
// name and filter them.
func TestAuditActionCatalogue_ListsTheMCPOnlyActions(t *testing.T) {
	byAction := map[string]AuditActionDescriptor{}
	for _, descriptor := range AuditActionCatalogue() {
		byAction[descriptor.Action] = descriptor
	}
	for _, action := range []string{"contacts.upsert", "customEvents.upsert", "contactLists.removeContact"} {
		assert.Equal(t, AuditActionDescriptor{Action: action, Category: AuditCategoryContacts, TargetType: AuditTargetContact}, byAction[action], action)
	}
	assert.Equal(t, AuditActionDescriptor{Action: "transactional.send", Category: "transactional", TargetType: "transactional_notification"}, byAction["transactional.send"])
	assert.Equal(t, AuditActionDescriptor{Action: "transactional.testTemplate", Category: "transactional", TargetType: "template"}, byAction["transactional.testTemplate"])
}

func TestAuditCatalogue_TargetPathsAreWellFormed(t *testing.T) {
	valid := func(path string) bool {
		if path == "" {
			return true
		}
		for _, segment := range strings.Split(path, ".") {
			if segment == "" || strings.ContainsAny(segment, " \t/") {
				return false
			}
		}
		return true
	}
	for route, spec := range AuditedActions {
		assert.True(t, valid(spec.TargetKey), "%s TargetKey %q", route, spec.TargetKey)
		assert.True(t, valid(spec.ResponseKey), "%s ResponseKey %q", route, spec.ResponseKey)
	}
	// The creates that mint their own id read it off the response.
	for _, route := range []string{"broadcasts.create", "automations.create", "templateBlocks.create", "annotations.create", "blogPosts.create", "blogCategories.create", "webhookSubscriptions.create", "transactional.create"} {
		assert.NotEmpty(t, AuditedActions[route].ResponseKey, route)
	}
}

// auditPhraseLine matches one line of the console's AUDIT_PHRASES block: the action and its sentence.
var auditPhraseLine = regexp.MustCompile(`^\s*'([A-Za-z]+(?:\.[A-Za-z]+)+)':\s*msg\(\{\s*message:\s*'(.*)'\s*\}\),?$`)

// readConsoleAuditPhrases reads console/src/components/logs/auditPhrases.ts, the sentence the audit
// log shows for each action. The console cannot import the catalogue, so the two are compared here.
func readConsoleAuditPhrases(t *testing.T) map[string]string {
	t.Helper()
	source, err := os.ReadFile(filepath.Join(repoRoot(t), "console", "src", "components", "logs", "auditPhrases.ts"))
	require.NoError(t, err)

	lines := strings.Split(string(source), "\n")
	start := -1
	for i, line := range lines {
		if strings.HasPrefix(line, "export const AUDIT_PHRASES") {
			start = i
			break
		}
	}
	require.NotEqual(t, -1, start, "auditPhrases.ts has no AUDIT_PHRASES block")

	phrases := map[string]string{}
	for _, line := range lines[start+1:] {
		if strings.TrimSpace(line) == "}" {
			return phrases
		}
		match := auditPhraseLine.FindStringSubmatch(line)
		require.NotNil(t, match, "a line of AUDIT_PHRASES is not in the form the test reads: %q", line)
		_, duplicate := phrases[match[1]]
		require.False(t, duplicate, "%s has two phrases", match[1])
		phrases[match[1]] = match[2]
	}
	t.Fatal("AUDIT_PHRASES is not closed")
	return nil
}

func TestTheConsoleHasAPhraseForEveryAuditedAction(t *testing.T) {
	phrases := readConsoleAuditPhrases(t)

	catalogue := map[string]AuditActionDescriptor{}
	for _, descriptor := range AuditActionCatalogue() {
		catalogue[descriptor.Action] = descriptor
	}

	for action, descriptor := range catalogue {
		phrase, ok := phrases[action]
		if !assert.True(t, ok, "the console has no audit phrase for %s", action) {
			continue
		}
		if descriptor.TargetType == "" {
			assert.NotContains(t, phrase, "<0>{target}</0>",
				"%s has no target, yet its phrase names one", action)
		}
	}
	for action := range phrases {
		_, ok := catalogue[action]
		assert.True(t, ok, "the console has a phrase for %s, which the server does not audit", action)
	}

	// Two actions with two dots in their name, whose lines a one-dot pattern would refuse.
	assert.Contains(t, phrases, "user.oidc.callback")
	assert.Contains(t, phrases, "user.oidc.exchange")
}

func TestAuditCatalogue_WebAnalyticsActionsHaveTheirOwnCategory(t *testing.T) {
	// The attribution backfill and the annotations were filed under Contacts, the settings (goals,
	// filter rules) under Workspace.
	for _, action := range []string{
		"workspaces.setWebAnalyticsSettings",
		"annotations.create", "annotations.update", "annotations.delete",
		"webAnalytics.backfillStart", "webAnalytics.backfillCancel",
	} {
		spec, ok := AuditedActions[action]
		require.True(t, ok, action)
		assert.Equal(t, AuditCategoryWebAnalytics, spec.Category, action)
	}
	assert.Contains(t, AuditCategories, AuditCategoryWebAnalytics)
}

func TestTheConsoleHasALabelForEveryAuditCategory(t *testing.T) {
	source, err := os.ReadFile(filepath.Join(repoRoot(t), "console", "src", "components", "logs", "labels.ts"))
	require.NoError(t, err)
	text := string(source)
	start := strings.Index(text, "export const AUDIT_CATEGORY_LABELS")
	require.NotEqual(t, -1, start, "labels.ts has no AUDIT_CATEGORY_LABELS")
	block := text[start:]
	block = block[:strings.Index(block, "\n}")]
	for _, category := range AuditCategories {
		assert.Regexp(t, `(?m)^\s+`+category+`: msg`+"`", block, "the console has no label for the %s category", category)
	}
}

func TestAuditCatalogue_MCPSwitchIsAuditedLikeTheOtherWorkspaceSetters(t *testing.T) {
	spec, ok := AuditedActions["workspaces.setMCPSettings"]
	require.True(t, ok, "switching MCP off or on is an owner's control-plane change")
	assert.Equal(t, AuditActionSpec{Category: AuditCategoryWorkspaces, TargetType: AuditTargetWorkspace, TargetKey: "workspace_id"}, spec)

	_, read := AuditLoggedReads["workspaces.setMCPSettings"]
	assert.False(t, read)
	_, excluded := AuditExcludedRoutes["workspaces.setMCPSettings"]
	assert.False(t, excluded)
}

func TestAuditCatalogue_SignupProtectionIsAuditedLikeTheOtherWorkspaceSetters(t *testing.T) {
	spec, ok := AuditedActions["workspaces.setBotProtection"]
	require.True(t, ok, "switching sign-up protection off or on is an owner's control-plane change")
	assert.Equal(t, AuditActionSpec{Category: AuditCategoryWorkspaces, TargetType: AuditTargetWorkspace, TargetKey: "workspace_id"}, spec)
}

// An MCP-only audited action is a route the API deliberately leaves
// unrecorded: listed in AuditExcludedRoutes and never in AuditedActions, which
// would give the same route two specs.
func TestMCPAuditedActions_AreExcludedAPIRoutesOnly(t *testing.T) {
	assert.Equal(t, map[string]AuditActionSpec{
		"contacts.upsert":            {Category: "contacts", TargetType: "contact"},
		"companies.upsert":           {Category: "contacts", TargetType: "company"},
		"companies.link":             {Category: "contacts", TargetType: "contact"},
		"companies.unlink":           {Category: "contacts", TargetType: "contact"},
		"customEvents.upsert":        {Category: "contacts", TargetType: "contact"},
		"contactLists.removeContact": {Category: "contacts", TargetType: "contact"},
		"messages.relaunch":          {Category: "transactional", TargetType: "message"},
		"transactional.send":         {Category: "transactional", TargetType: "transactional_notification"},
		"transactional.testTemplate": {Category: "transactional", TargetType: "template"},
	}, MCPAuditedActions)

	for route := range MCPAuditedActions {
		_, excluded := AuditExcludedRoutes[route]
		assert.True(t, excluded, "%s is not an excluded API route", route)
		_, audited := AuditedActions[route]
		assert.False(t, audited, "%s is audited on the API already", route)
	}
}

// The OAuth server writes its own rows, in the workspace of the grant's key:
// its routes are a fourth list, apart from the three the middleware reads.
func TestAuditSelfRecordedRoutes_AreTheOAuthEvents(t *testing.T) {
	assert.Equal(t, map[string]AuditActionSpec{
		"oauth.approveWithKey":      {Category: "api_keys", TargetType: "oauth_grant"},
		"oauth.createKeyAndApprove": {Category: "api_keys", TargetType: "oauth_grant"},
		"oauth.revokeGrant":         {Category: "api_keys", TargetType: "oauth_grant"},
		"oauth.revoke":              {Category: "api_keys", TargetType: "oauth_grant"},
	}, AuditSelfRecordedRoutes)
	assert.Equal(t, "oauth", AuditAuthOAuth)

	for route := range AuditSelfRecordedRoutes {
		_, audited := AuditedActions[route]
		_, read := AuditLoggedReads[route]
		_, excluded := AuditExcludedRoutes[route]
		_, mcpOnly := MCPAuditedActions[route]
		_, system := AuditSystemActions[route]
		assert.False(t, audited || read || excluded || mcpOnly || system, "%s is self-recorded and in another list", route)
	}
	// The reads and the denial create nothing and write no row.
	for _, route := range []string{"oauth.getAuthorizationRequest", "oauth.listWorkspaceGrants", "oauth.deny"} {
		_, selfRecorded := AuditSelfRecordedRoutes[route]
		assert.False(t, selfRecorded, route)
		_, excluded := AuditExcludedRoutes[route]
		assert.True(t, excluded, "%s must be excluded", route)
	}
}

// The OAuth events are in the catalogue, so the console can name and filter
// them.
func TestAuditActionCatalogue_ListsTheOAuthEvents(t *testing.T) {
	byAction := map[string]AuditActionDescriptor{}
	for _, descriptor := range AuditActionCatalogue() {
		byAction[descriptor.Action] = descriptor
	}
	for _, action := range []string{"oauth.approveWithKey", "oauth.createKeyAndApprove", "oauth.revokeGrant", "oauth.revoke"} {
		assert.Equal(t, AuditActionDescriptor{Action: action, Category: "api_keys", TargetType: "oauth_grant"}, byAction[action], action)
	}
}
