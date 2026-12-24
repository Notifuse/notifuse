package service

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service/templatecompanies"
	"github.com/Notifuse/notifuse/pkg/logger"
	"github.com/Notifuse/notifuse/pkg/notifuse_mjml"
	"github.com/Notifuse/notifuse/pkg/safehttpclient"
	"github.com/google/uuid"
)

// NodeExecutionResult contains the outcome of executing a node
type NodeExecutionResult struct {
	NextNodeID  *string                        // Which node to go to next (nil = completed)
	ScheduledAt *time.Time                     // When to process next (nil = now)
	Status      domain.ContactAutomationStatus // New status (active, completed, exited)
	ExitReason  *string                        // Why contact exited (e.g., "unsubscribed", "bounced")
	Context     map[string]interface{}         // Updated context
	Output      map[string]interface{}         // Output for node execution log
	Error       error                          // Error if failed
}

// NodeExecutionParams contains all data needed to execute a node
type NodeExecutionParams struct {
	WorkspaceID      string
	Contact          *domain.ContactAutomation
	Node             *domain.AutomationNode
	Automation       *domain.Automation
	ContactData      *domain.Contact        // Full contact data for template rendering
	ExecutionContext map[string]interface{} // Reconstructed context from previous node executions
}

// NodeExecutor executes a specific node type
type NodeExecutor interface {
	Execute(ctx context.Context, params NodeExecutionParams) (*NodeExecutionResult, error)
	NodeType() domain.NodeType
}

// buildNodeOutput creates an output map with node_type included
func buildNodeOutput(nodeType domain.NodeType, data map[string]interface{}) map[string]interface{} {
	if data == nil {
		data = make(map[string]interface{})
	}
	data["node_type"] = string(nodeType)
	return data
}

// TriggerNodeExecutor handles trigger nodes (pass-through to next node)
// Trigger nodes are entry points - the actual trigger logic is handled by the
// database trigger during enrollment. This executor just advances to the next node.
type TriggerNodeExecutor struct{}

// NewTriggerNodeExecutor creates a new trigger node executor
func NewTriggerNodeExecutor() *TriggerNodeExecutor {
	return &TriggerNodeExecutor{}
}

// NodeType returns the node type this executor handles
func (e *TriggerNodeExecutor) NodeType() domain.NodeType {
	return domain.NodeTypeTrigger
}

// Execute passes through to the next node
func (e *TriggerNodeExecutor) Execute(ctx context.Context, params NodeExecutionParams) (*NodeExecutionResult, error) {
	return &NodeExecutionResult{
		NextNodeID: params.Node.NextNodeID,
		Status:     domain.ContactAutomationStatusActive,
		Output:     buildNodeOutput(domain.NodeTypeTrigger, map[string]interface{}{"trigger_type": "timeline"}),
	}, nil
}

// DelayNodeExecutor executes delay nodes
type DelayNodeExecutor struct{}

// NewDelayNodeExecutor creates a new delay node executor
func NewDelayNodeExecutor() *DelayNodeExecutor {
	return &DelayNodeExecutor{}
}

// NodeType returns the node type this executor handles
func (e *DelayNodeExecutor) NodeType() domain.NodeType {
	return domain.NodeTypeDelay
}

// Execute processes a delay node
func (e *DelayNodeExecutor) Execute(ctx context.Context, params NodeExecutionParams) (*NodeExecutionResult, error) {
	// Parse config
	config, err := parseDelayNodeConfig(params.Node.Config)
	if err != nil {
		return nil, fmt.Errorf("invalid delay node config: %w", err)
	}

	// Calculate scheduled time
	var duration time.Duration
	switch config.Unit {
	case "minutes":
		duration = time.Duration(config.Duration) * time.Minute
	case "hours":
		duration = time.Duration(config.Duration) * time.Hour
	case "days":
		duration = time.Duration(config.Duration) * 24 * time.Hour
	default:
		return nil, fmt.Errorf("invalid delay unit: %s", config.Unit)
	}

	scheduledAt := time.Now().UTC().Add(duration)

	return &NodeExecutionResult{
		NextNodeID:  params.Node.NextNodeID,
		ScheduledAt: &scheduledAt,
		Status:      domain.ContactAutomationStatusActive,
		Output: buildNodeOutput(domain.NodeTypeDelay, map[string]interface{}{
			"delay_duration": config.Duration,
			"delay_unit":     config.Unit,
			"delay_until":    scheduledAt,
		}),
	}, nil
}

// parseDelayNodeConfig parses delay node configuration from map
func parseDelayNodeConfig(config map[string]interface{}) (*domain.DelayNodeConfig, error) {
	data, err := json.Marshal(config)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal config: %w", err)
	}

	var c domain.DelayNodeConfig
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("failed to unmarshal config: %w", err)
	}

	if err := c.Validate(); err != nil {
		return nil, err
	}

	return &c, nil
}

// EmailNodeExecutor executes email nodes
type EmailNodeExecutor struct {
	emailQueueRepo  domain.EmailQueueRepository
	templateRepo    domain.TemplateRepository
	workspaceRepo   domain.WorkspaceRepository
	listRepo        domain.ListRepository
	contactListRepo domain.ContactListRepository
	apiEndpoint     string
	logger          logger.Logger
	// companyReader reads the companies templates show (contact.company, contact.companies)
	companyReader domain.TemplateCompanyReader
}

// NewEmailNodeExecutor creates a new email node executor
func NewEmailNodeExecutor(
	emailQueueRepo domain.EmailQueueRepository,
	templateRepo domain.TemplateRepository,
	workspaceRepo domain.WorkspaceRepository,
	listRepo domain.ListRepository,
	contactListRepo domain.ContactListRepository,
	apiEndpoint string,
	log logger.Logger,
	companyReader domain.TemplateCompanyReader,
) *EmailNodeExecutor {
	return &EmailNodeExecutor{
		companyReader:   companyReader,
		emailQueueRepo:  emailQueueRepo,
		templateRepo:    templateRepo,
		workspaceRepo:   workspaceRepo,
		listRepo:        listRepo,
		contactListRepo: contactListRepo,
		apiEndpoint:     apiEndpoint,
		logger:          log,
	}
}

// NodeType returns the node type this executor handles
func (e *EmailNodeExecutor) NodeType() domain.NodeType {
	return domain.NodeTypeEmail
}

// isSubscriptionSensitiveCategory returns true for template categories
// that should respect contact unsubscribe status (marketing content).
func isSubscriptionSensitiveCategory(category string) bool {
	switch domain.TemplateCategory(category) {
	case domain.TemplateCategoryMarketing, domain.TemplateCategoryBlog:
		return true
	default:
		return false
	}
}

// Execute processes an email node by enqueuing to the email queue
func (e *EmailNodeExecutor) Execute(ctx context.Context, params NodeExecutionParams) (*NodeExecutionResult, error) {
	// 0. Validate required parameters
	if params.ContactData == nil {
		return nil, fmt.Errorf("contact data is required for email node")
	}
	if params.Automation == nil {
		return nil, fmt.Errorf("automation is required for email node")
	}

	// 1. Parse config
	config, err := parseEmailNodeConfig(params.Node.Config)
	if err != nil {
		return nil, fmt.Errorf("invalid email node config: %w", err)
	}

	// 2. Get workspace for email provider
	workspace, err := e.workspaceRepo.GetByID(ctx, params.WorkspaceID)
	if err != nil {
		return nil, fmt.Errorf("workspace not found: %w", err)
	}

	// 3. Get email provider - use node-level override if set, else workspace default
	var emailProvider *domain.EmailProvider
	var integrationID string

	if config.IntegrationID != nil && *config.IntegrationID != "" {
		integration := workspace.GetIntegrationByID(*config.IntegrationID)
		if integration == nil {
			return nil, fmt.Errorf("integration %s not found in workspace", *config.IntegrationID)
		}
		if integration.Type != domain.IntegrationTypeEmail {
			return nil, fmt.Errorf("integration %s is not an email provider", *config.IntegrationID)
		}
		emailProvider = &integration.EmailProvider
		integrationID = integration.ID
	} else {
		var err error
		emailProvider, integrationID, err = workspace.GetEmailProviderWithIntegrationID(true)
		if err != nil {
			return nil, fmt.Errorf("failed to get email provider: %w", err)
		}
	}
	if emailProvider == nil {
		return nil, fmt.Errorf("no email provider configured for workspace")
	}

	// 4. Get template (version 0 means latest version)
	template, err := e.templateRepo.GetTemplateByID(ctx, params.WorkspaceID, config.TemplateID, 0)
	if err != nil {
		return nil, fmt.Errorf("failed to get template: %w", err)
	}

	// 4b. Check subscription status for marketing/blog emails. Contacts with no row on the
	// list are emailed by design, and so are contacts removed from it. A removal ends
	// membership but not the opt-out, bounce or complaint on the row, so the row is read
	// whether or not the contact was removed.
	//
	// The same statuses go with the queued email, and the worker reads the row again just
	// before it sends. An email that no status stops carries an empty list.
	blockingStatuses := []domain.ContactListStatus{}
	if isSubscriptionSensitiveCategory(template.Category) && params.Automation.ListID != "" {
		blockingStatuses = domain.OptOutContactListStatuses()
		contactList, clErr := e.contactListRepo.GetContactListIncludingRemoved(
			ctx,
			params.WorkspaceID,
			params.ContactData.Reference(),
			params.Automation.ListID,
		)
		if clErr != nil {
			// "Not found" means the contact has no row on the list — proceed with sending
			if _, ok := clErr.(*domain.ErrContactListNotFound); !ok {
				return nil, fmt.Errorf("failed to check contact subscription status: %w", clErr)
			}
		} else {
			// Contact has a row on the list, removed or not — check status
			if slices.Contains(blockingStatuses, contactList.Status) {
				exitReason := string(contactList.Status)
				e.logger.WithFields(map[string]interface{}{
					"workspace_id":      params.WorkspaceID,
					"automation_id":     params.Automation.ID,
					"contact_email":     params.ContactData.Email,
					"template_id":       config.TemplateID,
					"list_id":           params.Automation.ListID,
					"contact_status":    exitReason,
					"template_category": template.Category,
				}).Info("Email node skipped - contact not subscribed for marketing email")

				return &NodeExecutionResult{
					NextNodeID: nil,
					Status:     domain.ContactAutomationStatusExited,
					ExitReason: &exitReason,
					Output: buildNodeOutput(domain.NodeTypeEmail, map[string]interface{}{
						"template_id":    config.TemplateID,
						"skipped":        true,
						"skip_reason":    exitReason,
						"contact_status": exitReason,
						"to":             params.ContactData.Email,
					}),
				}, nil
			}
		}
	}

	// 5. Generate message ID
	messageID := fmt.Sprintf("%s_%s", params.WorkspaceID, uuid.New().String())

	// 6. Setup tracking settings, including this contact's web analytics identity
	trackingSettings, trackingDecision := e.buildTrackingSettings(params, workspace, config.TemplateID, messageID)

	// 7. Build template data using shared domain.BuildTemplateData
	var listID, listName string
	if params.Automation.ListID != "" {
		list, err := e.listRepo.GetListByID(ctx, params.WorkspaceID, params.Automation.ListID)
		if err != nil {
			return nil, fmt.Errorf("failed to get list: %w", err)
		}
		listID = list.ID
		listName = list.Name
	}

	providedData := domain.MapOfAny{
		"automation_id":   params.Automation.ID,
		"automation_name": params.Automation.Name,
	}
	// The event that started this journey, which the enrolment stored (see
	// schema.AutomationEnrollContactWithTriggerFunction): a custom event's properties, the
	// list or segment the contact joined, the link clicked. A journey that started before
	// 44.0 has none, and {{ trigger_event }} is then simply absent.
	if trigger, ok := triggerEventFromContext(params.Contact); ok {
		providedData["trigger_event"] = trigger
	}

	templateData, err := domain.BuildTemplateData(domain.TemplateDataRequest{
		WorkspaceID:         params.WorkspaceID,
		WorkspaceSecretKey:  workspace.Settings.SecretKey,
		WorkspaceWebsiteURL: workspace.Settings.WebsiteURL,
		ContactWithList:     domain.ContactWithList{Contact: params.ContactData, ListID: listID, ListName: listName},
		MessageID:           messageID,
		TrackingSettings:    trackingSettings,
		ProvidedData:        providedData,
		WebVersion:          true,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to build template data: %w", err)
	}

	// 8. Resolve language variant based on contact's language
	contactLang := ""
	if params.ContactData.Language != nil && !params.ContactData.Language.IsNull {
		contactLang = params.ContactData.Language.String
	}
	renderedLanguage := template.ResolvedLanguage(contactLang, workspace.Settings.DefaultLanguage)
	emailContent := template.EmailContentForLanguage(renderedLanguage)

	// 8b. The contact's companies, when the content this contact gets shows them. A read
	// skipped or failed sends without them.
	if params.ContactData.ID != "" && emailContent.ReferencesCompanies(nil, nil) {
		deadline, hasDeadline := ctx.Deadline()
		companies, _ := templatecompanies.Load(ctx, e.companyReader, e.logger, params.WorkspaceID, []string{params.ContactData.ID}, deadline, hasDeadline)
		domain.AddCompaniesToTemplateData(templateData, companies[params.ContactData.ID])
	}

	// 9. Compile template
	compileReq := notifuse_mjml.CompileTemplateRequest{
		WorkspaceID:      params.WorkspaceID,
		MessageID:        messageID,
		TemplateData:     notifuse_mjml.MapOfAny(templateData),
		TrackingSettings: trackingSettings,
	}
	// Wires the resolved variant's tree/source + its inbox-preview override.
	emailContent.ApplyToCompileRequest(&compileReq, nil)
	compiledTemplate, err := notifuse_mjml.CompileTemplate(compileReq)
	if err != nil {
		return nil, fmt.Errorf("failed to compile template: %w", err)
	}
	if !compiledTemplate.Success || compiledTemplate.HTML == nil {
		errMsg := "template compilation failed"
		if compiledTemplate.Error != nil {
			errMsg = compiledTemplate.Error.Message
		}
		return nil, fmt.Errorf("%s", errMsg)
	}
	htmlContent := *compiledTemplate.HTML
	if compiledTemplate.TextError != "" {
		e.logger.WithFields(map[string]interface{}{
			"automation_id":    params.Automation.ID,
			"workspace_id":     params.WorkspaceID,
			"template_id":      template.ID,
			"template_version": template.Version,
			"error":            compiledTemplate.TextError,
		}).Warn("Custom text version could not be used, sending the automatic one")
	}

	// 10. Process subject line through Liquid templating
	subject, err := notifuse_mjml.ProcessLiquidTemplate(
		emailContent.Subject,
		templateData,
		"email_subject",
	)
	if err != nil {
		return nil, fmt.Errorf("failed to process subject: %w", err)
	}

	// 11. Get sender
	sender := emailProvider.GetSender(emailContent.SenderID)
	if sender == nil {
		return nil, fmt.Errorf("no sender configured for email provider")
	}

	// Flag the send for stop-on-reply only when the automation opts in. This drives
	// the worker's just-in-time reply guard and the Message-ID capture; absent for
	// every other send so the feature stays free for non-users.
	var contactAutomationID *string
	if params.Automation != nil && params.Automation.ExitOnReply {
		id := params.Contact.ID
		contactAutomationID = &id
	}

	// 12. Create queue entry.
	//
	// Note what this stores: htmlContent carries this contact's nf_id on every
	// allowed link, and Payload is persisted as JSONB in the workspace's
	// email_queue table. The row is deleted once the entry is sent (MarkAsSent)
	// and once the worker gives up on it, but for as long as it waits — a backed
	// up queue, or a source paused mid-send, whose entries keep status 'paused'
	// until they are resumed or deleted — a credential that stays valid for
	// domain.WebIdentifyTokenTTL sits in the database. Only the TrackingSettings
	// struct itself stays out of storage; the HTML it produced does not.
	entry := &domain.EmailQueueEntry{
		ID:            uuid.New().String(),
		Status:        domain.EmailQueueStatusPending,
		Priority:      domain.EmailQueuePriorityMarketing,
		SourceType:    domain.EmailQueueSourceAutomation,
		SourceID:      params.Automation.ID,
		IntegrationID: integrationID,
		ProviderKind:  emailProvider.Kind,
		ContactID:     params.ContactData.IDPointer(),
		ContactEmail:  params.ContactData.Email,
		MessageID:     messageID,
		TemplateID:    config.TemplateID,
		Payload: domain.EmailQueuePayload{
			FromAddress:         sender.Email,
			FromName:            sender.Name,
			Subject:             subject,
			HTMLContent:         htmlContent,
			TextContent:         compiledTemplate.CustomText(),
			RateLimitPerMinute:  emailProvider.RateLimitPerMinute,
			ContactAutomationID: contactAutomationID,
			// The list this email is sent for, as broadcasts set it. The worker stores
			// it as message_history.list_id, which the complaint/bounce trigger needs
			// to record the contact's status on the list.
			ListID:           listID,
			BlockingStatuses: blockingStatuses,
			// The version and data it was rendered from, as broadcasts record them: the
			// worker stores both in message_history, where the web version and the
			// console's message preview render the email again from them.
			TemplateVersion:  int(template.Version),
			TemplateData:     templateData,
			RenderedLanguage: &renderedLanguage,
			EmailOptions: domain.EmailOptions{
				ReplyTo: emailContent.ReplyTo,
			},
		},
		MaxAttempts: 3,
		CreatedAt:   time.Now().UTC(),
		UpdatedAt:   time.Now().UTC(),
	}
	entry.Payload.OpensTracked, entry.Payload.ClicksTracked = trackingDecision.TrackedFlags()

	// 13. Add List-Unsubscribe header for RFC-8058 compliance
	if url, ok := templateData["oneclick_unsubscribe_url"].(string); ok && url != "" {
		entry.Payload.EmailOptions.ListUnsubscribeURL = url
	}

	// 14. Enqueue the email
	if err := e.emailQueueRepo.Enqueue(ctx, params.WorkspaceID, []*domain.EmailQueueEntry{entry}); err != nil {
		return nil, fmt.Errorf("failed to enqueue email: %w", err)
	}

	e.logger.WithFields(map[string]interface{}{
		"workspace_id":  params.WorkspaceID,
		"automation_id": params.Automation.ID,
		"template_id":   config.TemplateID,
		"contact_email": params.ContactData.Email,
		"message_id":    messageID,
	}).Info("Email node executed - email enqueued")

	return &NodeExecutionResult{
		NextNodeID: params.Node.NextNodeID,
		Status:     domain.ContactAutomationStatusActive,
		Output: buildNodeOutput(domain.NodeTypeEmail, map[string]interface{}{
			"template_id": config.TemplateID,
			"message_id":  messageID,
			"to":          params.ContactData.Email,
			"queued":      true,
		}),
	}, nil
}

// buildTrackingSettings assembles the settings one automation email is compiled
// with: the endpoint its links are rewritten against, the automation's UTM
// tagging, and the web analytics identity minted for THIS contact — one
// enrolment, one recipient, one token. Callers must have validated
// params.ContactData and params.Automation, as Execute does.
//
// The identity gate is the feature being on AND at least one declared
// destination. An empty allowlist is not "no opinion": the workspace-level
// reading of the same list, WebAnalyticsSettings.MatchesAllowedDomain, answers
// true for every hostname when it is empty, so a workspace that enabled web
// analytics without naming a domain must mint nothing here rather than inherit
// that fail-open. The per-link host match runs later, in TrackLinks, against
// these same hosts. The token is also withheld from a contact whose click
// consent does not allow tracking: it identifies them on the site.
//
// Opens and clicks follow the workspace policy and the contact's consent; the
// decision is returned so the queue entry records what the email tracks.
//
// Splitting this out of Execute is what makes that gate testable: with the
// emptiness check gone, a token is minted but applyIdentityParam still writes
// nothing, because it returns early on an empty host list too. The compiled HTML
// therefore looks identical either way — what changed is that these settings now
// carry a live per-contact credential into the compiler, held out of the email's
// links by that one downstream check alone.
func (e *EmailNodeExecutor) buildTrackingSettings(
	params NodeExecutionParams,
	workspace *domain.Workspace,
	templateID string,
	messageID string,
) (notifuse_mjml.TrackingSettings, domain.EmailTrackingDecision) {
	decision := domain.ResolveEmailTracking(workspace.Settings.TrackingPolicy(), params.ContactData, "")

	var identifyToken string
	var identifyAllowedHosts []string
	if wa := workspace.Settings.WebAnalytics; decision.Identify && wa.CanIdentifyFromEmailLinks() {
		token, err := domain.BuildWebIdentifyToken(
			params.ContactData.Email,
			params.ContactData.ID,
			workspace.Settings.SecretKey,
			domain.WebIdentifyTokenTTL,
			time.Now().UTC(),
		)
		if err != nil {
			// Identity is an analytics enrichment on top of the send; the send is
			// the legitimate work. A token that cannot be built costs the visit its
			// attribution, never the automation's email.
			e.logger.WithFields(map[string]interface{}{
				"error":         err.Error(),
				"workspace_id":  params.WorkspaceID,
				"automation_id": params.Automation.ID,
				"message_id":    messageID,
			}).Error("Failed to mint the web analytics identity token, sending without it")
		} else {
			identifyToken = token
			identifyAllowedHosts = wa.AllowedDomains
		}
	}

	settings := notifuse_mjml.TrackingSettings{
		// Custom endpoint if set, else the API endpoint.
		Endpoint:    workspace.Settings.ResolveEndpoint(e.apiEndpoint),
		UTMSource:   "automation",
		UTMMedium:   "email",
		UTMCampaign: params.Automation.Name,
		UTMContent:  templateID,
		WorkspaceID: params.WorkspaceID,
		MessageID:   messageID,
		// Request-scoped, and both json:"-": the credential reaches the compiler
		// without ever reaching a stored tracking_settings row. That says nothing
		// about the HTML the compiler returns, which Execute does persist — see
		// the queue entry it builds.
		IdentifyToken:        identifyToken,
		IdentifyAllowedHosts: identifyAllowedHosts,
		SigningKey:           domain.TrackingSigningKey(workspace.Settings.SecretKey),
	}
	decision.Apply(&settings)
	return settings, decision
}

// parseEmailNodeConfig parses email node configuration from map
func parseEmailNodeConfig(config map[string]interface{}) (*domain.EmailNodeConfig, error) {
	data, err := json.Marshal(config)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal config: %w", err)
	}

	var c domain.EmailNodeConfig
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("failed to unmarshal config: %w", err)
	}

	if err := c.Validate(); err != nil {
		return nil, err
	}

	return &c, nil
}

// BranchNodeExecutor executes branch nodes using database queries
type BranchNodeExecutor struct {
	queryBuilder  *QueryBuilder
	workspaceRepo domain.WorkspaceRepository
}

// NewBranchNodeExecutor creates a new branch node executor
func NewBranchNodeExecutor(queryBuilder *QueryBuilder, workspaceRepo domain.WorkspaceRepository) *BranchNodeExecutor {
	return &BranchNodeExecutor{
		queryBuilder:  queryBuilder,
		workspaceRepo: workspaceRepo,
	}
}

// NodeType returns the node type this executor handles
func (e *BranchNodeExecutor) NodeType() domain.NodeType {
	return domain.NodeTypeBranch
}

// Execute processes a branch node
func (e *BranchNodeExecutor) Execute(ctx context.Context, params NodeExecutionParams) (*NodeExecutionResult, error) {
	config, err := parseBranchNodeConfig(params.Node.Config)
	if err != nil {
		return nil, fmt.Errorf("invalid branch node config: %w", err)
	}

	// Get workspace DB connection for query execution
	db, err := e.workspaceRepo.GetConnection(ctx, params.WorkspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to get db connection: %w", err)
	}

	// Evaluate each path's conditions against contact using database query
	for _, path := range config.Paths {
		if path.Conditions == nil {
			continue
		}

		matches, err := e.evaluateConditionsWithDB(ctx, db, params.ContactData.ID, path.Conditions)
		if err != nil {
			return nil, fmt.Errorf("failed to evaluate path %s: %w", path.ID, err)
		}

		if matches {
			nextNodeID := path.NextNodeID
			return &NodeExecutionResult{
				NextNodeID: &nextNodeID,
				Status:     domain.ContactAutomationStatusActive,
				Output: buildNodeOutput(domain.NodeTypeBranch, map[string]interface{}{
					"path_taken": path.ID,
					"path_name":  path.Name,
				}),
			}, nil
		}
	}

	// Fall through to default path
	defaultPath := findDefaultPath(config.Paths, config.DefaultPathID)
	if defaultPath != nil {
		nextNodeID := defaultPath.NextNodeID
		return &NodeExecutionResult{
			NextNodeID: &nextNodeID,
			Status:     domain.ContactAutomationStatusActive,
			Output: buildNodeOutput(domain.NodeTypeBranch, map[string]interface{}{
				"path_taken": "default",
			}),
		}, nil
	}

	// No default path found, complete the automation
	return &NodeExecutionResult{
		NextNodeID: nil,
		Status:     domain.ContactAutomationStatusCompleted,
		Output: buildNodeOutput(domain.NodeTypeBranch, map[string]interface{}{
			"path_taken": "none",
		}),
	}, nil
}

// evaluateConditionsWithDB uses QueryBuilder to check if contact matches conditions.
//
// A custom JSON value that cannot be converted reads as missing (BuildDefensiveSQL), as in
// trigger conditions: raising would only burn the journey's retries on a value that will not
// change by itself.
func (e *BranchNodeExecutor) evaluateConditionsWithDB(ctx context.Context, db *sql.DB, contactID string, conditions *domain.TreeNode) (bool, error) {
	// Build SQL using QueryBuilder (same as segments/triggers)
	sqlStr, args, err := e.queryBuilder.BuildDefensiveSQL(conditions)
	if err != nil {
		return false, err
	}

	// Wrap in EXISTS, restricted to the contact
	// The QueryBuilder returns a SELECT ... FROM contacts ... WHERE ... query
	// We need to add the contact's id
	checkSQL := fmt.Sprintf("SELECT EXISTS (%s AND id = $%d::uuid)", sqlStr, len(args)+1)
	args = append(args, contactID)

	var exists bool
	err = db.QueryRowContext(ctx, checkSQL, args...).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("condition query failed: %w", err)
	}

	return exists, nil
}

// parseBranchNodeConfig parses branch node configuration from map
func parseBranchNodeConfig(config map[string]interface{}) (*domain.BranchNodeConfig, error) {
	data, err := json.Marshal(config)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal config: %w", err)
	}

	var c domain.BranchNodeConfig
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("failed to unmarshal config: %w", err)
	}

	return &c, nil
}

// findDefaultPath finds the default path in a list of branch paths
func findDefaultPath(paths []domain.BranchPath, defaultPathID string) *domain.BranchPath {
	for i := range paths {
		if paths[i].ID == defaultPathID {
			return &paths[i]
		}
	}
	// Return first path if no default found
	if len(paths) > 0 {
		return &paths[0]
	}
	return nil
}

// FilterNodeExecutor executes filter nodes using database queries
type FilterNodeExecutor struct {
	queryBuilder  *QueryBuilder
	workspaceRepo domain.WorkspaceRepository
}

// NewFilterNodeExecutor creates a new filter node executor
func NewFilterNodeExecutor(queryBuilder *QueryBuilder, workspaceRepo domain.WorkspaceRepository) *FilterNodeExecutor {
	return &FilterNodeExecutor{
		queryBuilder:  queryBuilder,
		workspaceRepo: workspaceRepo,
	}
}

// NodeType returns the node type this executor handles
func (e *FilterNodeExecutor) NodeType() domain.NodeType {
	return domain.NodeTypeFilter
}

// Execute processes a filter node
func (e *FilterNodeExecutor) Execute(ctx context.Context, params NodeExecutionParams) (*NodeExecutionResult, error) {
	config, err := parseFilterNodeConfig(params.Node.Config)
	if err != nil {
		return nil, fmt.Errorf("invalid filter node config: %w", err)
	}

	// Get workspace DB connection
	db, err := e.workspaceRepo.GetConnection(ctx, params.WorkspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to get db connection: %w", err)
	}

	// Evaluate conditions using database query
	matches, err := e.evaluateConditionsWithDB(ctx, db, params.ContactData.ID, config.Conditions)
	if err != nil {
		return nil, fmt.Errorf("failed to evaluate filter: %w", err)
	}

	if matches {
		// Filter passed - continue to next node (or complete if empty)
		var nextNodeID *string
		if config.ContinueNodeID != "" {
			nextNodeID = &config.ContinueNodeID
		}
		status := domain.ContactAutomationStatusActive
		if nextNodeID == nil {
			status = domain.ContactAutomationStatusCompleted
		}
		return &NodeExecutionResult{
			NextNodeID: nextNodeID,
			Status:     status,
			Output:     buildNodeOutput(domain.NodeTypeFilter, map[string]interface{}{"filter_passed": true}),
		}, nil
	}

	// Filter failed - go to rejection path (or complete if empty)
	var nextNodeID *string
	if config.ExitNodeID != "" {
		nextNodeID = &config.ExitNodeID
	}
	status := domain.ContactAutomationStatusActive
	if nextNodeID == nil {
		status = domain.ContactAutomationStatusCompleted
	}
	return &NodeExecutionResult{
		NextNodeID: nextNodeID,
		Status:     status,
		Output:     buildNodeOutput(domain.NodeTypeFilter, map[string]interface{}{"filter_passed": false}),
	}, nil
}

// evaluateConditionsWithDB uses QueryBuilder to check if contact matches conditions, a custom
// JSON value that cannot be converted reading as missing (see BranchNodeExecutor's).
func (e *FilterNodeExecutor) evaluateConditionsWithDB(ctx context.Context, db *sql.DB, contactID string, conditions *domain.TreeNode) (bool, error) {
	sqlStr, args, err := e.queryBuilder.BuildDefensiveSQL(conditions)
	if err != nil {
		return false, err
	}

	checkSQL := fmt.Sprintf("SELECT EXISTS (%s AND id = $%d::uuid)", sqlStr, len(args)+1)
	args = append(args, contactID)

	var exists bool
	err = db.QueryRowContext(ctx, checkSQL, args...).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("condition query failed: %w", err)
	}

	return exists, nil
}

// parseFilterNodeConfig parses filter node configuration from map
func parseFilterNodeConfig(config map[string]interface{}) (*domain.FilterNodeConfig, error) {
	data, err := json.Marshal(config)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal config: %w", err)
	}

	var c domain.FilterNodeConfig
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("failed to unmarshal config: %w", err)
	}

	return &c, nil
}

// AddToListNodeExecutor executes add-to-list nodes
type AddToListNodeExecutor struct {
	contactListRepo domain.ContactListRepository
}

// NewAddToListNodeExecutor creates a new add-to-list node executor
func NewAddToListNodeExecutor(contactListRepo domain.ContactListRepository) *AddToListNodeExecutor {
	return &AddToListNodeExecutor{
		contactListRepo: contactListRepo,
	}
}

// NodeType returns the node type this executor handles
func (e *AddToListNodeExecutor) NodeType() domain.NodeType {
	return domain.NodeTypeAddToList
}

// Execute processes an add-to-list node
func (e *AddToListNodeExecutor) Execute(ctx context.Context, params NodeExecutionParams) (*NodeExecutionResult, error) {
	config, err := parseAddToListNodeConfig(params.Node.Config)
	if err != nil {
		return nil, fmt.Errorf("invalid add-to-list node config: %w", err)
	}

	// Add contact to list
	now := time.Now().UTC()
	contactList := &domain.ContactList{
		ContactID: params.Contact.ContactID,
		Email:     params.Contact.ContactEmail,
		ListID:    config.ListID,
		Status:    domain.ContactListStatus(config.Status),
		CreatedAt: now,
		UpdatedAt: now,
	}

	// A contact already in the list is updated in place, and an unsubscribed, bounced or
	// complained one is left as it is, all without an error: an error is a write that did not
	// happen. Failing the step keeps the journey on it, and the executor retries it. An
	// automation never re-subscribes a contact who opted out.
	err = e.contactListRepo.AddContactToList(ctx, params.WorkspaceID, contactList)
	if err != nil {
		return nil, fmt.Errorf("failed to add contact to list %s: %w", config.ListID, err)
	}

	output := map[string]interface{}{
		"list_id": config.ListID,
		"status":  config.Status,
	}
	// Read back, so the run shows a contact the node left opted out rather than the status
	// it asked for. Best effort: the write is done, and a failed read must not replay it.
	stored, readErr := e.contactListRepo.GetContactListIncludingRemoved(ctx, params.WorkspaceID, params.Contact.ContactRef(), config.ListID)
	if readErr == nil && stored != nil && domain.IsOptOutContactListStatus(stored.Status) {
		output["status"] = string(stored.Status)
		output["skipped"] = "opted_out"
	}

	return &NodeExecutionResult{
		NextNodeID: params.Node.NextNodeID,
		Status:     domain.ContactAutomationStatusActive,
		Output:     buildNodeOutput(domain.NodeTypeAddToList, output),
	}, nil
}

// parseAddToListNodeConfig parses add-to-list node configuration from map
func parseAddToListNodeConfig(config map[string]interface{}) (*domain.AddToListNodeConfig, error) {
	data, err := json.Marshal(config)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal config: %w", err)
	}

	var c domain.AddToListNodeConfig
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("failed to unmarshal config: %w", err)
	}

	if err := c.Validate(); err != nil {
		return nil, err
	}

	return &c, nil
}

// RemoveFromListNodeExecutor executes remove-from-list nodes
type RemoveFromListNodeExecutor struct {
	contactListRepo domain.ContactListRepository
}

// NewRemoveFromListNodeExecutor creates a new remove-from-list node executor
func NewRemoveFromListNodeExecutor(contactListRepo domain.ContactListRepository) *RemoveFromListNodeExecutor {
	return &RemoveFromListNodeExecutor{
		contactListRepo: contactListRepo,
	}
}

// NodeType returns the node type this executor handles
func (e *RemoveFromListNodeExecutor) NodeType() domain.NodeType {
	return domain.NodeTypeRemoveFromList
}

// Execute processes a remove-from-list node
func (e *RemoveFromListNodeExecutor) Execute(ctx context.Context, params NodeExecutionParams) (*NodeExecutionResult, error) {
	config, err := parseRemoveFromListNodeConfig(params.Node.Config)
	if err != nil {
		return nil, fmt.Errorf("invalid remove-from-list node config: %w", err)
	}

	// Remove contact from list
	err = e.contactListRepo.RemoveContactFromList(ctx, params.WorkspaceID, params.Contact.ContactRef(), config.ListID)
	if err != nil {
		// A contact that was never in the list is already where this step wants it.
		var notFound *domain.ErrContactListNotFound
		if !errors.As(err, &notFound) {
			// Any other error is a removal that did not happen: fail the step so it is retried.
			return nil, fmt.Errorf("failed to remove contact from list %s: %w", config.ListID, err)
		}
		return &NodeExecutionResult{
			NextNodeID: params.Node.NextNodeID,
			Status:     domain.ContactAutomationStatusActive,
			Output: buildNodeOutput(domain.NodeTypeRemoveFromList, map[string]interface{}{
				"list_id":     config.ListID,
				"not_in_list": true,
			}),
		}, nil
	}

	return &NodeExecutionResult{
		NextNodeID: params.Node.NextNodeID,
		Status:     domain.ContactAutomationStatusActive,
		Output: buildNodeOutput(domain.NodeTypeRemoveFromList, map[string]interface{}{
			"list_id": config.ListID,
		}),
	}, nil
}

// parseRemoveFromListNodeConfig parses remove-from-list node configuration from map
func parseRemoveFromListNodeConfig(config map[string]interface{}) (*domain.RemoveFromListNodeConfig, error) {
	data, err := json.Marshal(config)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal config: %w", err)
	}

	var c domain.RemoveFromListNodeConfig
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("failed to unmarshal config: %w", err)
	}

	if err := c.Validate(); err != nil {
		return nil, err
	}

	return &c, nil
}

// ListStatusBranchNodeExecutor executes list status branch nodes
type ListStatusBranchNodeExecutor struct {
	contactListRepo domain.ContactListRepository
}

// NewListStatusBranchNodeExecutor creates a new list status branch node executor
func NewListStatusBranchNodeExecutor(contactListRepo domain.ContactListRepository) *ListStatusBranchNodeExecutor {
	return &ListStatusBranchNodeExecutor{
		contactListRepo: contactListRepo,
	}
}

// NodeType returns the node type this executor handles
func (e *ListStatusBranchNodeExecutor) NodeType() domain.NodeType {
	return domain.NodeTypeListStatusBranch
}

// Execute processes a list status branch node
func (e *ListStatusBranchNodeExecutor) Execute(ctx context.Context, params NodeExecutionParams) (*NodeExecutionResult, error) {
	config, err := parseListStatusBranchNodeConfig(params.Node.Config)
	if err != nil {
		return nil, fmt.Errorf("invalid list_status_branch node config: %w", err)
	}

	// Query contact's status in the specified list
	contactList, err := e.contactListRepo.GetContactListByIDs(
		ctx,
		params.WorkspaceID,
		params.Contact.ContactRef(),
		config.ListID,
	)

	var nextNodeID string
	var branchTaken string
	var contactStatus string

	if err != nil {
		// Check if error is "not found" - means contact is not in list
		if _, ok := err.(*domain.ErrContactListNotFound); ok {
			nextNodeID = config.NotInListNodeID
			branchTaken = "not_in_list"
			contactStatus = "not_found"
		} else {
			// Actual error - propagate it
			return nil, fmt.Errorf("failed to check contact list status: %w", err)
		}
	} else {
		// Contact found in list - check status
		contactStatus = string(contactList.Status)
		if contactList.Status == domain.ContactListStatusActive {
			nextNodeID = config.ActiveNodeID
			branchTaken = "active"
		} else {
			// Any non-active status: pending, unsubscribed, bounced, complained
			nextNodeID = config.NonActiveNodeID
			branchTaken = "non_active"
		}
	}

	// Handle case where branch has no target (terminal)
	var nextNodePtr *string
	if nextNodeID != "" {
		nextNodePtr = &nextNodeID
	}

	status := domain.ContactAutomationStatusActive
	if nextNodePtr == nil {
		status = domain.ContactAutomationStatusCompleted
	}

	return &NodeExecutionResult{
		NextNodeID: nextNodePtr,
		Status:     status,
		Output: buildNodeOutput(domain.NodeTypeListStatusBranch, map[string]interface{}{
			"list_id":        config.ListID,
			"branch_taken":   branchTaken,
			"contact_status": contactStatus,
		}),
	}, nil
}

// parseListStatusBranchNodeConfig parses list status branch node configuration from map
func parseListStatusBranchNodeConfig(config map[string]interface{}) (*domain.ListStatusBranchNodeConfig, error) {
	data, err := json.Marshal(config)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal config: %w", err)
	}

	var c domain.ListStatusBranchNodeConfig
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("failed to unmarshal config: %w", err)
	}

	if err := c.Validate(); err != nil {
		return nil, err
	}

	return &c, nil
}

// ABTestNodeExecutor executes A/B test nodes
type ABTestNodeExecutor struct{}

// NewABTestNodeExecutor creates a new A/B test node executor
func NewABTestNodeExecutor() *ABTestNodeExecutor {
	return &ABTestNodeExecutor{}
}

// NodeType returns the node type this executor handles
func (e *ABTestNodeExecutor) NodeType() domain.NodeType {
	return domain.NodeTypeABTest
}

// Execute processes an A/B test node using deterministic variant selection
func (e *ABTestNodeExecutor) Execute(ctx context.Context, params NodeExecutionParams) (*NodeExecutionResult, error) {
	config, err := parseABTestNodeConfig(params.Node.Config)
	if err != nil {
		return nil, fmt.Errorf("invalid ab_test node config: %w", err)
	}

	// Select variant deterministically based on email + nodeID
	variant := e.selectVariantDeterministic(
		params.Contact.ContactEmail,
		params.Node.ID,
		config.Variants,
	)

	return &NodeExecutionResult{
		NextNodeID: &variant.NextNodeID,
		Status:     domain.ContactAutomationStatusActive,
		Output: buildNodeOutput(domain.NodeTypeABTest, map[string]interface{}{
			"variant_id":   variant.ID,
			"variant_name": variant.Name,
		}),
	}, nil
}

// selectVariantDeterministic selects a variant using deterministic hashing
// Same email + nodeID will always result in the same variant
func (e *ABTestNodeExecutor) selectVariantDeterministic(email, nodeID string, variants []domain.ABTestVariant) domain.ABTestVariant {
	// Use FNV-32a hash for deterministic selection
	h := fnv32a(email + nodeID)
	roll := int(h % 100)

	cumulative := 0
	for _, v := range variants {
		cumulative += v.Weight
		if roll < cumulative {
			return v
		}
	}
	// Fallback to last variant if weights don't sum to 100
	return variants[len(variants)-1]
}

// fnv32a computes FNV-1a 32-bit hash
func fnv32a(s string) uint32 {
	const prime32 = 16777619
	const offset32 = 2166136261

	h := uint32(offset32)
	for i := 0; i < len(s); i++ {
		h ^= uint32(s[i])
		h *= prime32
	}
	return h
}

// parseABTestNodeConfig parses A/B test node configuration from map
func parseABTestNodeConfig(config map[string]interface{}) (*domain.ABTestNodeConfig, error) {
	data, err := json.Marshal(config)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal config: %w", err)
	}

	var c domain.ABTestNodeConfig
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("failed to unmarshal config: %w", err)
	}

	if err := c.Validate(); err != nil {
		return nil, err
	}

	return &c, nil
}

// WebhookNodeExecutor executes webhook nodes.
//
// The URL is whatever a member holding automations:write typed, and up to 10 KB
// of the response is stored on the node execution, where automations read
// returns it. The client therefore decides where a node may connect: app wiring
// passes the SSRF-safe one, which refuses private, loopback, link-local and
// reserved addresses on the first hop and on every redirect, unless the
// deployment opts out with WEBHOOK_DELIVERY_ALLOW_PRIVATE_HOSTS.
type WebhookNodeExecutor struct {
	httpClient *http.Client
	logger     logger.Logger
	// timeout bounds each call; zero means WebhookNodeTimeout. Tests set it shorter.
	timeout time.Duration
}

// WebhookNodeTimeout is how long a webhook node waits for its endpoint. A normal stop lets the
// node under way finish for automationShutdownDrain, which must exceed it: a call cut by the
// drain leaves the journey on the node, and the endpoint is posted to again after the restart.
const WebhookNodeTimeout = 30 * time.Second

// NewWebhookNodeExecutor creates a webhook node executor that sends with
// httpClient. A nil client gets the SSRF-safe one, with WebhookNodeTimeout,
// rather than an unguarded default: a caller that forgets to wire a client must
// fail closed.
func NewWebhookNodeExecutor(log logger.Logger, httpClient *http.Client) *WebhookNodeExecutor {
	if httpClient == nil {
		httpClient = safehttpclient.New()
		httpClient.Timeout = WebhookNodeTimeout
	}
	return &WebhookNodeExecutor{
		httpClient: httpClient,
		logger:     log,
	}
}

// NodeType returns the node type this executor handles
func (e *WebhookNodeExecutor) NodeType() domain.NodeType {
	return domain.NodeTypeWebhook
}

// Execute processes a webhook node
func (e *WebhookNodeExecutor) Execute(ctx context.Context, params NodeExecutionParams) (*NodeExecutionResult, error) {
	// 1. Parse config
	config, err := parseWebhookNodeConfig(params.Node.Config)
	if err != nil {
		return nil, fmt.Errorf("invalid webhook node config: %w", err)
	}

	// 2. Build payload with contact data
	payload := buildWebhookPayload(params.ContactData, params.Automation, params.Node.ID)

	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal webhook payload: %w", err)
	}

	// 3. Create HTTP request, bounded by the node's own timeout whatever the client's
	timeout := e.timeout
	if timeout <= 0 {
		timeout = WebhookNodeTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, config.URL, bytes.NewReader(payloadBytes))
	if err != nil {
		return nil, fmt.Errorf("failed to create webhook request: %w", err)
	}

	// Set headers
	req.Header.Set("Content-Type", "application/json")
	if config.Secret != nil && *config.Secret != "" {
		req.Header.Set("Authorization", "Bearer "+*config.Secret)
	}

	// 4. Make HTTP POST request
	resp, err := e.httpClient.Do(req)
	if err != nil {
		// The guard refused the address, on the first hop or on a redirect from it,
		// so the message cannot assume the configured URL itself resolved privately.
		// It names the opt-out because the likeliest cause after an upgrade is a
		// deployment that deliberately posts to its own network.
		if errors.Is(err, safehttpclient.ErrPrivateIP) {
			return nil, fmt.Errorf("webhook request refused: %s, or a redirect from it, leads to a private or reserved address, which webhook nodes do not connect to; set WEBHOOK_DELIVERY_ALLOW_PRIVATE_HOSTS=true to deliver to your own network: %w", config.URL, err)
		}
		return nil, fmt.Errorf("webhook request failed: %w", err)
	}
	defer resp.Body.Close()

	// Read response body (limit to 10KB)
	bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, 10*1024))
	if err != nil {
		return nil, fmt.Errorf("failed to read webhook response: %w", err)
	}

	// 5. Handle response status
	if resp.StatusCode >= 400 && resp.StatusCode < 500 {
		// 4xx - client error. Retried on the executor's backoff like any other node
		// error (handleError has no non-retryable class) until the journey's
		// retries run out.
		return nil, fmt.Errorf("webhook returned client error: %d %s", resp.StatusCode, string(bodyBytes))
	}
	if resp.StatusCode >= 500 {
		// 5xx - server error, return error to trigger retry via existing backoff
		return nil, fmt.Errorf("webhook returned server error: %d %s", resp.StatusCode, string(bodyBytes))
	}

	// 6. Parse JSON response for context storage
	var responseData map[string]interface{}
	if len(bodyBytes) > 0 {
		if err := json.Unmarshal(bodyBytes, &responseData); err != nil {
			// If response isn't valid JSON, store as raw string
			responseData = map[string]interface{}{
				"raw": string(bodyBytes),
			}
		}
	}

	e.logger.WithFields(map[string]interface{}{
		"workspace_id":  params.WorkspaceID,
		"automation_id": params.Automation.ID,
		"url":           config.URL,
		"status_code":   resp.StatusCode,
	}).Info("Webhook node executed successfully")

	return &NodeExecutionResult{
		NextNodeID: params.Node.NextNodeID,
		Status:     domain.ContactAutomationStatusActive,
		Output: buildNodeOutput(domain.NodeTypeWebhook, map[string]interface{}{
			"url":         config.URL,
			"status_code": resp.StatusCode,
			"response":    responseData,
		}),
	}, nil
}

// buildWebhookPayload creates the payload for webhook requests
func buildWebhookPayload(contact *domain.Contact, automation *domain.Automation, nodeID string) map[string]interface{} {
	payload := map[string]interface{}{
		"node_id":   nodeID,
		"timestamp": time.Now().UTC().Format(time.RFC3339),
	}

	if contact != nil {
		payload["contact_id"] = contact.ID
		payload["email"] = contact.Email
		payload["contact"] = contact
	}

	if automation != nil {
		payload["automation_id"] = automation.ID
		payload["automation_name"] = automation.Name
	}

	return payload
}

// parseWebhookNodeConfig parses webhook node configuration from map
func parseWebhookNodeConfig(config map[string]interface{}) (*domain.WebhookNodeConfig, error) {
	data, err := json.Marshal(config)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal config: %w", err)
	}

	var c domain.WebhookNodeConfig
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("failed to unmarshal config: %w", err)
	}

	if err := c.Validate(); err != nil {
		return nil, err
	}

	return &c, nil
}

// triggerEventFromContext returns the trigger event stored in a journey's context, if any.
// Only an object counts: the enrolment writes one or nothing, so anything else is not ours.
func triggerEventFromContext(contact *domain.ContactAutomation) (map[string]interface{}, bool) {
	if contact == nil || contact.Context == nil {
		return nil, false
	}
	trigger, ok := contact.Context["trigger"].(map[string]interface{})
	if !ok || len(trigger) == 0 {
		return nil, false
	}
	return trigger, true
}
