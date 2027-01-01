package domain

import "sort"

// The audit catalogue. Every /api/ route is named in exactly one of the four
// maps below — audited, logged-read, excluded or self-recorded — and a test in internal/http
// walks the registered routes to enforce it, so a route added later has to be
// classified before the build is green. The action name recorded for an
// audited route is the route itself (workspaces.inviteMember); the console and
// the docs read this file for their event lists.
//
// What is audited is the control plane: who changed configuration, who was
// granted what, who moved data in bulk. What is excluded is the data plane —
// contact upserts, sends, tracking — which can run at thousands of requests a
// minute and is a firehose, not a trail — and every read.

const (
	AuditCategoryAuth          = "auth"
	AuditCategoryLicence       = "licence"
	AuditCategorySystem        = "system"
	AuditCategoryWorkspaces    = "workspaces"
	AuditCategoryMembers       = "members"
	AuditCategoryAPIKeys       = "api_keys"
	AuditCategoryIntegrations  = "integrations"
	AuditCategoryWebhooks      = "webhooks"
	AuditCategoryTemplates     = "templates"
	AuditCategoryBroadcasts    = "broadcasts"
	AuditCategoryAutomations   = "automations"
	AuditCategoryLists         = "lists"
	AuditCategorySegments      = "segments"
	AuditCategoryTransactional = "transactional"
	AuditCategoryBlog          = "blog"
	// The workspace's file storage: uploads, folders and deletes.
	AuditCategoryFiles = "files"
	// Web analytics: its settings (goals, filter rules), the chart annotations and the
	// attribution backfill. Rows written before it existed keep the category they were written
	// with (workspaces, contacts).
	AuditCategoryWebAnalytics = "web_analytics"
	AuditCategoryContacts     = "contacts"
	AuditCategoryAudit        = "audit"
)

// AuditCategories is every category, in the order the console groups them.
var AuditCategories = []string{
	AuditCategoryAuth,
	AuditCategoryLicence,
	AuditCategorySystem,
	AuditCategoryWorkspaces,
	AuditCategoryMembers,
	AuditCategoryAPIKeys,
	AuditCategoryIntegrations,
	AuditCategoryWebhooks,
	AuditCategoryTemplates,
	AuditCategoryBroadcasts,
	AuditCategoryAutomations,
	AuditCategoryLists,
	AuditCategorySegments,
	AuditCategoryTransactional,
	AuditCategoryBlog,
	AuditCategoryFiles,
	AuditCategoryWebAnalytics,
	AuditCategoryContacts,
	AuditCategoryAudit,
}

// Target types, so the console can link a row to what it names.
const (
	AuditTargetWorkspace    = "workspace"
	AuditTargetUser         = "user"
	AuditTargetAPIKey       = "api_key"
	AuditTargetInvitation   = "invitation"
	AuditTargetIntegration  = "integration"
	AuditTargetWebhook      = "webhook_subscription"
	AuditTargetTemplate     = "template"
	AuditTargetBlock        = "template_block"
	AuditTargetBroadcast    = "broadcast"
	AuditTargetAutomation   = "automation"
	AuditTargetList         = "list"
	AuditTargetSegment      = "segment"
	AuditTargetNotification = "transactional_notification"
	AuditTargetBlogPost     = "blog_post"
	AuditTargetBlogCategory = "blog_category"
	AuditTargetBlogTheme    = "blog_theme"
	AuditTargetFile         = "file"
	AuditTargetContact      = "contact"
	AuditTargetCompany      = "company"
	AuditTargetMessage      = "message"
	AuditTargetAnnotation   = "annotation"
	AuditTargetLicence      = "licence"
	AuditTargetSettings     = "settings"
	AuditTargetAuditLog     = "audit_log"
	// An OAuth connection of an API key (internal/domain/oauth.go).
	AuditTargetOAuthGrant = "oauth_grant"
)

// AuditActionSpec describes an audited POST route. TargetKey names the key of
// the JSON request body that carries the target's id (dotted for a nested
// object: "automation.id"); ResponseKey names it in the success response, for
// the creates that mint their own id. Either fills target_id for routes no
// service enriches; a service that knows better overrides it.
type AuditActionSpec struct {
	Category    string
	TargetType  string
	TargetKey   string
	ResponseKey string
}

// AuditedActions: every POST /api/<route> recorded by the middleware, keyed by
// route name.
var AuditedActions = map[string]AuditActionSpec{
	// auth — deployment-level; the actor is whoever signed in (or tried to)
	"user.signin":        {Category: AuditCategoryAuth, TargetType: AuditTargetUser, TargetKey: "email"},
	"user.verify":        {Category: AuditCategoryAuth, TargetType: AuditTargetUser, TargetKey: "email"},
	"user.rootSignin":    {Category: AuditCategoryAuth, TargetType: AuditTargetUser, TargetKey: "email"},
	"user.oidc.exchange": {Category: AuditCategoryAuth, TargetType: AuditTargetUser},
	"user.logout":        {Category: AuditCategoryAuth, TargetType: AuditTargetUser},
	// two-factor authentication; the reset names its target in the service, since the
	// route takes either user_id or email
	"user.twoFactor.setup":                   {Category: AuditCategoryAuth, TargetType: AuditTargetUser},
	"user.twoFactor.enable":                  {Category: AuditCategoryAuth, TargetType: AuditTargetUser},
	"user.twoFactor.disable":                 {Category: AuditCategoryAuth, TargetType: AuditTargetUser},
	"user.twoFactor.regenerateRecoveryCodes": {Category: AuditCategoryAuth, TargetType: AuditTargetUser},
	"user.twoFactor.verify":                  {Category: AuditCategoryAuth, TargetType: AuditTargetUser},
	"users.resetTwoFactor":                   {Category: AuditCategoryAuth, TargetType: AuditTargetUser},
	"setup.initialize":                       {Category: AuditCategorySystem, TargetType: AuditTargetSettings},

	// licence and system settings — deployment-level, root only
	"licence.set":     {Category: AuditCategoryLicence, TargetType: AuditTargetLicence},
	"settings.update": {Category: AuditCategorySystem, TargetType: AuditTargetSettings},
	// The deployment's data retention defaults (root).
	"dataRetention.setDefaults": {Category: AuditCategorySystem, TargetType: AuditTargetSettings},

	// workspaces
	"workspaces.create":                      {Category: AuditCategoryWorkspaces, TargetType: AuditTargetWorkspace, TargetKey: "id"},
	"workspaces.update":                      {Category: AuditCategoryWorkspaces, TargetType: AuditTargetWorkspace, TargetKey: "id"},
	"workspaces.delete":                      {Category: AuditCategoryWorkspaces, TargetType: AuditTargetWorkspace, TargetKey: "id"},
	"workspaces.setBlogSettings":             {Category: AuditCategoryWorkspaces, TargetType: AuditTargetWorkspace, TargetKey: "workspace_id"},
	"workspaces.setCustomFieldLabels":        {Category: AuditCategoryWorkspaces, TargetType: AuditTargetWorkspace, TargetKey: "workspace_id"},
	"workspaces.setCompanyCustomFieldLabels": {Category: AuditCategoryWorkspaces, TargetType: AuditTargetWorkspace, TargetKey: "workspace_id"},
	"workspaces.setWebAnalyticsSettings":     {Category: AuditCategoryWebAnalytics, TargetType: AuditTargetWorkspace, TargetKey: "workspace_id"},
	"workspaces.setAuditLogSettings":         {Category: AuditCategoryWorkspaces, TargetType: AuditTargetWorkspace, TargetKey: "workspace_id"},
	"dataRetention.set":                      {Category: AuditCategoryWorkspaces, TargetType: AuditTargetWorkspace, TargetKey: "workspace_id"},
	"dataRetention.cancelPending":            {Category: AuditCategoryWorkspaces, TargetType: AuditTargetWorkspace, TargetKey: "workspace_id"},
	"dataRetention.retryBackfill":            {Category: AuditCategoryWorkspaces, TargetType: AuditTargetWorkspace, TargetKey: "workspace_id"},
	"workspaces.createDKIMDomain":            {Category: AuditCategoryWorkspaces, TargetType: AuditTargetWorkspace, TargetKey: "workspace_id"},
	"workspaces.regenerateDKIMKey":           {Category: AuditCategoryWorkspaces, TargetType: AuditTargetWorkspace, TargetKey: "workspace_id"},
	"workspaces.verifyDKIMDomain":            {Category: AuditCategoryWorkspaces, TargetType: AuditTargetWorkspace, TargetKey: "workspace_id"},
	"workspaces.deleteDKIMDomain":            {Category: AuditCategoryWorkspaces, TargetType: AuditTargetWorkspace, TargetKey: "workspace_id"},
	"workspaces.setMCPSettings":              {Category: AuditCategoryWorkspaces, TargetType: AuditTargetWorkspace, TargetKey: "workspace_id"},
	"workspaces.setBotProtection":            {Category: AuditCategoryWorkspaces, TargetType: AuditTargetWorkspace, TargetKey: "workspace_id"},

	// members
	"workspaces.inviteMember":       {Category: AuditCategoryMembers, TargetType: AuditTargetUser, TargetKey: "email"},
	"workspaces.acceptInvitation":   {Category: AuditCategoryMembers, TargetType: AuditTargetInvitation},
	"workspaces.deleteInvitation":   {Category: AuditCategoryMembers, TargetType: AuditTargetInvitation, TargetKey: "invitation_id"},
	"workspaces.joinInvitation":     {Category: AuditCategoryMembers, TargetType: AuditTargetInvitation, TargetKey: "invitation_id"},
	"workspaces.removeMember":       {Category: AuditCategoryMembers, TargetType: AuditTargetUser, TargetKey: "user_id"},
	"workspaces.setUserPermissions": {Category: AuditCategoryMembers, TargetType: AuditTargetUser, TargetKey: "user_id"},

	// api keys
	"workspaces.createAPIKey":  {Category: AuditCategoryAPIKeys, TargetType: AuditTargetAPIKey},
	"workspaces.connectZapier": {Category: AuditCategoryAPIKeys, TargetType: AuditTargetAPIKey},

	// integrations and providers
	"workspaces.createIntegration": {Category: AuditCategoryIntegrations, TargetType: AuditTargetIntegration},
	"workspaces.updateIntegration": {Category: AuditCategoryIntegrations, TargetType: AuditTargetIntegration, TargetKey: "integration_id"},
	"workspaces.deleteIntegration": {Category: AuditCategoryIntegrations, TargetType: AuditTargetIntegration, TargetKey: "integration_id"},
	"ses.enableTenantIsolation":    {Category: AuditCategoryIntegrations, TargetType: AuditTargetIntegration, TargetKey: "integration_id"},
	"webhooks.register":            {Category: AuditCategoryIntegrations, TargetType: AuditTargetIntegration, TargetKey: "integration_id"},

	// outbound webhook subscriptions
	"webhookSubscriptions.create":           {Category: AuditCategoryWebhooks, TargetType: AuditTargetWebhook, ResponseKey: "subscription.id"},
	"webhookSubscriptions.update":           {Category: AuditCategoryWebhooks, TargetType: AuditTargetWebhook, TargetKey: "id"},
	"webhookSubscriptions.delete":           {Category: AuditCategoryWebhooks, TargetType: AuditTargetWebhook, TargetKey: "id"},
	"webhookSubscriptions.toggle":           {Category: AuditCategoryWebhooks, TargetType: AuditTargetWebhook, TargetKey: "id"},
	"webhookSubscriptions.regenerateSecret": {Category: AuditCategoryWebhooks, TargetType: AuditTargetWebhook, TargetKey: "id"},

	// templates
	"templates.create":      {Category: AuditCategoryTemplates, TargetType: AuditTargetTemplate, TargetKey: "id"},
	"templates.update":      {Category: AuditCategoryTemplates, TargetType: AuditTargetTemplate, TargetKey: "id"},
	"templates.delete":      {Category: AuditCategoryTemplates, TargetType: AuditTargetTemplate, TargetKey: "id"},
	"templateBlocks.create": {Category: AuditCategoryTemplates, TargetType: AuditTargetBlock, ResponseKey: "block.id"},
	"templateBlocks.update": {Category: AuditCategoryTemplates, TargetType: AuditTargetBlock, TargetKey: "id"},
	"templateBlocks.delete": {Category: AuditCategoryTemplates, TargetType: AuditTargetBlock, TargetKey: "id"},

	// broadcasts
	"broadcasts.create":           {Category: AuditCategoryBroadcasts, TargetType: AuditTargetBroadcast, ResponseKey: "broadcast.id"},
	"broadcasts.update":           {Category: AuditCategoryBroadcasts, TargetType: AuditTargetBroadcast, TargetKey: "id"},
	"broadcasts.schedule":         {Category: AuditCategoryBroadcasts, TargetType: AuditTargetBroadcast, TargetKey: "id"},
	"broadcasts.pause":            {Category: AuditCategoryBroadcasts, TargetType: AuditTargetBroadcast, TargetKey: "id"},
	"broadcasts.resume":           {Category: AuditCategoryBroadcasts, TargetType: AuditTargetBroadcast, TargetKey: "id"},
	"broadcasts.cancel":           {Category: AuditCategoryBroadcasts, TargetType: AuditTargetBroadcast, TargetKey: "id"},
	"broadcasts.unschedule":       {Category: AuditCategoryBroadcasts, TargetType: AuditTargetBroadcast, TargetKey: "id"},
	"broadcasts.delete":           {Category: AuditCategoryBroadcasts, TargetType: AuditTargetBroadcast, TargetKey: "id"},
	"broadcasts.retryFailed":      {Category: AuditCategoryBroadcasts, TargetType: AuditTargetBroadcast, TargetKey: "id"},
	"broadcasts.selectWinner":     {Category: AuditCategoryBroadcasts, TargetType: AuditTargetBroadcast, TargetKey: "id"},
	"broadcasts.sendToIndividual": {Category: AuditCategoryBroadcasts, TargetType: AuditTargetBroadcast, TargetKey: "id"},

	// automations
	"automations.create":   {Category: AuditCategoryAutomations, TargetType: AuditTargetAutomation, TargetKey: "automation.id", ResponseKey: "automation.id"},
	"automations.update":   {Category: AuditCategoryAutomations, TargetType: AuditTargetAutomation, TargetKey: "automation.id"},
	"automations.delete":   {Category: AuditCategoryAutomations, TargetType: AuditTargetAutomation, TargetKey: "automation_id"},
	"automations.activate": {Category: AuditCategoryAutomations, TargetType: AuditTargetAutomation, TargetKey: "automation_id"},
	"automations.pause":    {Category: AuditCategoryAutomations, TargetType: AuditTargetAutomation, TargetKey: "automation_id"},

	// lists and segments
	"lists.create":     {Category: AuditCategoryLists, TargetType: AuditTargetList, TargetKey: "id", ResponseKey: "list.id"},
	"lists.update":     {Category: AuditCategoryLists, TargetType: AuditTargetList, TargetKey: "id"},
	"lists.delete":     {Category: AuditCategoryLists, TargetType: AuditTargetList, TargetKey: "id"},
	"segments.create":  {Category: AuditCategorySegments, TargetType: AuditTargetSegment, TargetKey: "id", ResponseKey: "segment.id"},
	"segments.update":  {Category: AuditCategorySegments, TargetType: AuditTargetSegment, TargetKey: "id"},
	"segments.delete":  {Category: AuditCategorySegments, TargetType: AuditTargetSegment, TargetKey: "id"},
	"segments.rebuild": {Category: AuditCategorySegments, TargetType: AuditTargetSegment, TargetKey: "id"},

	// transactional notifications
	"transactional.create": {Category: AuditCategoryTransactional, TargetType: AuditTargetNotification, TargetKey: "notification.id", ResponseKey: "notification.id"},
	"transactional.update": {Category: AuditCategoryTransactional, TargetType: AuditTargetNotification, TargetKey: "id"},
	"transactional.delete": {Category: AuditCategoryTransactional, TargetType: AuditTargetNotification, TargetKey: "id"},

	// files — the bucket's own content; an upload is recorded when its URL is signed
	"files.presignUpload": {Category: AuditCategoryFiles, TargetType: AuditTargetFile, TargetKey: "key"},
	"files.createFolder":  {Category: AuditCategoryFiles, TargetType: AuditTargetFile, TargetKey: "key"},
	"files.delete":        {Category: AuditCategoryFiles, TargetType: AuditTargetFile},
	"files.deleteFolder":  {Category: AuditCategoryFiles, TargetType: AuditTargetFile, TargetKey: "prefix"},

	// blog
	"blogPosts.create":      {Category: AuditCategoryBlog, TargetType: AuditTargetBlogPost, ResponseKey: "post.id"},
	"blogPosts.update":      {Category: AuditCategoryBlog, TargetType: AuditTargetBlogPost, TargetKey: "id"},
	"blogPosts.delete":      {Category: AuditCategoryBlog, TargetType: AuditTargetBlogPost, TargetKey: "id"},
	"blogPosts.publish":     {Category: AuditCategoryBlog, TargetType: AuditTargetBlogPost, TargetKey: "id"},
	"blogPosts.unpublish":   {Category: AuditCategoryBlog, TargetType: AuditTargetBlogPost, TargetKey: "id"},
	"blogCategories.create": {Category: AuditCategoryBlog, TargetType: AuditTargetBlogCategory, ResponseKey: "category.id"},
	"blogCategories.update": {Category: AuditCategoryBlog, TargetType: AuditTargetBlogCategory, TargetKey: "id"},
	"blogCategories.delete": {Category: AuditCategoryBlog, TargetType: AuditTargetBlogCategory, TargetKey: "id"},
	// Named by its handler: the response carries the theme's files, past what the
	// middleware keeps of a response.
	"blogThemes.create":  {Category: AuditCategoryBlog, TargetType: AuditTargetBlogTheme},
	"blogThemes.update":  {Category: AuditCategoryBlog, TargetType: AuditTargetBlogTheme, TargetKey: "version"},
	"blogThemes.publish": {Category: AuditCategoryBlog, TargetType: AuditTargetBlogTheme, TargetKey: "version"},

	// contacts: only the destructive and the bulk operations
	"contacts.delete": {Category: AuditCategoryContacts, TargetType: AuditTargetContact, TargetKey: "email"},
	"contacts.import": {Category: AuditCategoryContacts},
	// Recorded only when a contact who had opted out is subscribed again: the
	// resubscribe flag overrides their unsubscribe. Every other call is data plane
	// and skipped (AuditResubscribedListIDs).
	"lists.subscribe":           {Category: AuditCategoryContacts, TargetType: AuditTargetContact, TargetKey: "contact.email"},
	"contactLists.updateStatus": {Category: AuditCategoryContacts, TargetType: AuditTargetContact, TargetKey: "email"},
	// Emails go again to an address that bounced or complained.
	"suppressions.lift":   {Category: AuditCategoryContacts, TargetType: AuditTargetContact, TargetKey: "email"},
	"customEvents.import": {Category: AuditCategoryContacts},
	// companies follow contacts: their deletion and their import are recorded
	"companies.delete": {Category: AuditCategoryContacts, TargetType: AuditTargetCompany, TargetKey: "id"},
	"companies.import": {Category: AuditCategoryContacts},

	// web analytics
	"annotations.create":          {Category: AuditCategoryWebAnalytics, TargetType: AuditTargetAnnotation, ResponseKey: "annotation.id"},
	"annotations.update":          {Category: AuditCategoryWebAnalytics, TargetType: AuditTargetAnnotation, TargetKey: "id"},
	"annotations.delete":          {Category: AuditCategoryWebAnalytics, TargetType: AuditTargetAnnotation, TargetKey: "id"},
	"webAnalytics.backfillStart":  {Category: AuditCategoryWebAnalytics},
	"webAnalytics.backfillCancel": {Category: AuditCategoryWebAnalytics},

	// the audit log itself
	"auditLogs.export": {Category: AuditCategoryAudit, TargetType: AuditTargetAuditLog},
}

// AuditLoggedRead is a GET route recorded under a different action name, and
// only under a condition the middleware can see in the query string.
type AuditLoggedRead struct {
	Action   string
	Category string
	// RequireExport records the request only when it carries export=true and no
	// cursor: the console's export modal pages the list endpoint, and the first
	// page is the export.
	RequireExport bool
}

// AuditLoggedReads: the GET routes worth a row.
var AuditLoggedReads = map[string]AuditLoggedRead{
	"contacts.list":      {Action: "contacts.export", Category: AuditCategoryContacts, RequireExport: true},
	"user.oidc.callback": {Action: "user.oidc.callback", Category: AuditCategoryAuth},
}

// AuditExcludedRoutes: every /api/ route deliberately not recorded. Listed one
// by one rather than by pattern so that the exclusion of each is a decision
// someone made, and so the route-classification test can hold every route to
// exactly one list.
var AuditExcludedRoutes = map[string]struct{}{
	// data plane
	"contacts.upsert":            {},
	"customEvents.upsert":        {},
	"transactional.send":         {},
	"transactional.testTemplate": {},
	"messages.relaunch":          {},
	"contactLists.removeContact": {},
	"companies.upsert":           {},
	"companies.link":             {},
	"companies.unlink":           {},
	"companies.setPrimary":       {},
	// utilities and tests that change nothing durable
	"llm.chat":                     {},
	"email.testProvider":           {},
	"workspaces.testFileManager":   {},
	"settings.testSmtp":            {},
	"setup.testSmtp":               {},
	"setup.status":                 {},
	"templates.compile":            {},
	"segments.preview":             {},
	"broadcasts.refreshGlobalFeed": {},
	"broadcasts.testRecipientFeed": {},
	"webhookSubscriptions.test":    {},
	"user.updateLanguage":          {},
	"user.oidc.start":              {},
	"demo.reset":                   {},
	"openapi.json":                 {},
	"demo.seed":                    {},
	"detect-favicon":               {},
	// The OAuth authorization page: a read, and a denial that creates nothing.
	// The calls that create or end a connection record themselves
	// (AuditSelfRecordedRoutes).
	"oauth.getAuthorizationRequest": {},
	"oauth.listWorkspaceGrants":     {},
	"oauth.deny":                    {},
	// task plumbing and the cron endpoint
	"cron":          {},
	"cron.status":   {},
	"tasks.create":  {},
	"tasks.delete":  {},
	"tasks.execute": {},
	"tasks.get":     {},
	"tasks.list":    {},
	"tasks.reset":   {},
	"tasks.trigger": {},
	// reads
	"analytics.query":                  {},
	"analytics.schemas":                {},
	"annotations.get":                  {},
	"annotations.list":                 {},
	"files.list":                       {},
	"auditLogs.actions":                {},
	"auditLogs.get":                    {},
	"auditLogs.list":                   {},
	"automations.get":                  {},
	"automations.list":                 {},
	"automations.nodeExecutions":       {},
	"automations.nodeStats":            {},
	"blogCategories.get":               {},
	"blogCategories.list":              {},
	"blogPosts.get":                    {},
	"blogPosts.counts":                 {},
	"blogPosts.list":                   {},
	"blogThemes.get":                   {},
	"blogThemes.getPublished":          {},
	"blogThemes.list":                  {},
	"broadcasts.get":                   {},
	"broadcasts.estimateAudience":      {},
	"broadcasts.getTestResults":        {},
	"broadcasts.list":                  {},
	"contactLists.getByIDs":            {},
	"contactLists.getContactsByList":   {},
	"contactLists.getListsByContact":   {},
	"contacts.count":                   {},
	"contacts.getByEmail":              {},
	"contacts.getByExternalID":         {},
	"contacts.getByID":                 {},
	"companies.list":                   {},
	"companies.get":                    {},
	"companies.contacts":               {},
	"customEvents.get":                 {},
	"dataRetention.exportRuns":         {}, // counts only, never an address
	"dataRetention.get":                {},
	"dataRetention.getDefaults":        {},
	"dataRetention.preview":            {}, // counts only; writes nothing
	"dataRetention.runs":               {},
	"customEvents.list":                {},
	"inboundWebhookEvents.list":        {},
	"licence.get":                      {},
	"lists.get":                        {},
	"lists.list":                       {},
	"lists.stats":                      {},
	"messages.broadcastLinkStats":      {},
	"messages.broadcastStats":          {},
	"messages.broadcastVariationStats": {},
	"messages.count":                   {},
	"messages.list":                    {},
	"suppressions.get":                 {},
	"segments.contacts":                {},
	"segments.get":                     {},
	"segments.list":                    {},
	"ses.listConfigurationSets":        {},
	"ses.listTenants":                  {},
	"ses.verifyTenant":                 {},
	"settings.get":                     {},
	"templateBlocks.get":               {},
	"templateBlocks.list":              {},
	"templates.get":                    {},
	"templates.list":                   {},
	"templates.usage":                  {},
	"timeline.list":                    {},
	"transactional.get":                {},
	"transactional.list":               {},
	"usage.get":                        {},
	"user.me":                          {},
	"webAnalytics.backfillStatus":      {},
	"webAnalytics.contactSessionPages": {},
	"webAnalytics.contactVisits":       {},
	"webhooks.status":                  {},
	"webhookSubscriptions.deliveries":  {},
	"webhookSubscriptions.eventTypes":  {},
	"webhookSubscriptions.get":         {},
	"webhookSubscriptions.list":        {},
	"workspaces.get":                   {},
	"workspaces.list":                  {},
	"workspaces.listDKIMDomains":       {},
	"workspaces.members":               {},
	"workspaces.pendingInvitations":    {},
	"workspaces.sendingStatus":         {},
	"workspaces.verifyInvitationToken": {},
}

// MCPAuditedActions are the routes in AuditExcludedRoutes whose MCP tool still
// writes a row: every MCP tool that is not a read is recorded under its API
// route's action name, and a route the API does not audit takes its category
// and target type from here. The audit middleware never reads this table, so
// the same route called on /api/ stays unrecorded.
var MCPAuditedActions = map[string]AuditActionSpec{
	"contacts.upsert":            {Category: AuditCategoryContacts, TargetType: AuditTargetContact},
	"companies.upsert":           {Category: AuditCategoryContacts, TargetType: AuditTargetCompany},
	"companies.link":             {Category: AuditCategoryContacts, TargetType: AuditTargetContact},
	"companies.unlink":           {Category: AuditCategoryContacts, TargetType: AuditTargetContact},
	"customEvents.upsert":        {Category: AuditCategoryContacts, TargetType: AuditTargetContact},
	"contactLists.removeContact": {Category: AuditCategoryContacts, TargetType: AuditTargetContact},
	"transactional.send":         {Category: AuditCategoryTransactional, TargetType: AuditTargetNotification},
	"transactional.testTemplate": {Category: AuditCategoryTransactional, TargetType: AuditTargetTemplate},
	"messages.relaunch":          {Category: AuditCategoryTransactional, TargetType: AuditTargetMessage},
}

// AuditSelfRecordedRoutes are the routes whose service writes its rows itself,
// so that the middleware never does: the OAuth authorization server records
// in the workspace of the grant's key, which no request body names, and a
// call can write two rows (a key created with its connection) or a row under
// another action (a refresh token reused revokes the grant). oauth.revoke is
// POST /oauth/revoke, outside /api/; the others are /api/ routes.
var AuditSelfRecordedRoutes = map[string]AuditActionSpec{
	AuditActionOAuthApproveWithKey:      {Category: AuditCategoryAPIKeys, TargetType: AuditTargetOAuthGrant},
	AuditActionOAuthCreateKeyAndApprove: {Category: AuditCategoryAPIKeys, TargetType: AuditTargetOAuthGrant},
	AuditActionOAuthRevokeGrant:         {Category: AuditCategoryAPIKeys, TargetType: AuditTargetOAuthGrant},
	AuditActionOAuthRevoke:              {Category: AuditCategoryAPIKeys, TargetType: AuditTargetOAuthGrant},
}

// Action names of the OAuth authorization server.
const (
	AuditActionOAuthApproveWithKey      = "oauth.approveWithKey"
	AuditActionOAuthCreateKeyAndApprove = "oauth.createKeyAndApprove"
	AuditActionOAuthRevokeGrant         = "oauth.revokeGrant"
	AuditActionOAuthRevoke              = "oauth.revoke"
)

// AuditSystemActions are written by the server itself, outside any request.
var AuditSystemActions = map[string]AuditActionSpec{
	"audit.purged":             {Category: AuditCategoryAudit, TargetType: AuditTargetAuditLog},
	"licence.recordingStopped": {Category: AuditCategoryLicence, TargetType: AuditTargetAuditLog},
	"licence.recordingResumed": {Category: AuditCategoryLicence, TargetType: AuditTargetAuditLog},
	// A data retention run, with its counts per category, never an address.
	"dataRetention.purged": {Category: AuditCategoryWorkspaces, TargetType: AuditTargetWorkspace},
}

// Non-HTTP action names, so callers and tests share one spelling.
const (
	AuditActionPurged           = "audit.purged"
	AuditActionRecordingStopped = "licence.recordingStopped"
	AuditActionRecordingResumed = "licence.recordingResumed"
	AuditActionRetentionPurged  = "dataRetention.purged"
)

// AuditActionCatalogue lists every action the log can contain, sorted by
// name: audited routes, logged reads under their recorded name, the routes
// only an MCP tool records, the routes whose service records itself, and the
// system actions.
func AuditActionCatalogue() []AuditActionDescriptor {
	out := make([]AuditActionDescriptor, 0, len(AuditedActions)+len(AuditLoggedReads)+len(MCPAuditedActions)+len(AuditSelfRecordedRoutes)+len(AuditSystemActions))
	for action, spec := range AuditedActions {
		out = append(out, AuditActionDescriptor{Action: action, Category: spec.Category, TargetType: spec.TargetType})
	}
	for action, spec := range MCPAuditedActions {
		out = append(out, AuditActionDescriptor{Action: action, Category: spec.Category, TargetType: spec.TargetType})
	}
	for action, spec := range AuditSelfRecordedRoutes {
		out = append(out, AuditActionDescriptor{Action: action, Category: spec.Category, TargetType: spec.TargetType})
	}
	for _, read := range AuditLoggedReads {
		out = append(out, AuditActionDescriptor{Action: read.Action, Category: read.Category})
	}
	for action, spec := range AuditSystemActions {
		out = append(out, AuditActionDescriptor{Action: action, Category: spec.Category, TargetType: spec.TargetType})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Action < out[j].Action })
	return out
}
