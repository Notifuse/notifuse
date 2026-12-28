package domain

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

//go:generate mockgen -destination mocks/mock_automation_repository.go -package mocks github.com/Notifuse/notifuse/internal/domain AutomationRepository

// AutomationStatus represents the status of an automation
type AutomationStatus string

const (
	AutomationStatusDraft  AutomationStatus = "draft"
	AutomationStatusLive   AutomationStatus = "live"
	AutomationStatusPaused AutomationStatus = "paused"
)

// IsValid checks if the automation status is valid
func (s AutomationStatus) IsValid() bool {
	switch s {
	case AutomationStatusDraft, AutomationStatusLive, AutomationStatusPaused:
		return true
	default:
		return false
	}
}

// TriggerFrequency defines how often an automation should trigger for a contact
type TriggerFrequency string

const (
	TriggerFrequencyOnce      TriggerFrequency = "once"       // Only trigger on first occurrence
	TriggerFrequencyEveryTime TriggerFrequency = "every_time" // Trigger on each occurrence
)

// IsValid checks if the trigger frequency is valid
func (f TriggerFrequency) IsValid() bool {
	switch f {
	case TriggerFrequencyOnce, TriggerFrequencyEveryTime:
		return true
	default:
		return false
	}
}

// ValidEventKinds defines all allowed automation trigger event kinds
var ValidEventKinds = []string{
	// Contact events
	"contact.created", "contact.updated", "contact.deleted",
	// List events (require list_id)
	"list.subscribed", "list.unsubscribed", "list.confirmed", "list.resubscribed",
	"list.bounced", "list.complained", "list.pending", "list.removed",
	// Segment events (require segment_id)
	"segment.joined", "segment.left",
	// Email events. sent/delivered are intentionally excluded: email.sent fires once per
	// message insert, so an "every_time" automation with a send node would loop; delivered
	// lands in the generic email.updated kind. Enabling them needs a send-loop guard first.
	"email.opened", "email.clicked",
	"email.bounced", "email.complained", "email.unsubscribed",
	// A link of an email clicked for the first time through a signed token. Takes the
	// optional link_url, broadcast_id and template_id filters.
	"email.link_clicked",
	// Custom events (require custom_event_name)
	"custom_event",
	// Links between a contact and a company. Take the optional company_id filter.
	"company.linked", "company.link_updated", "company.unlinked",
}

// IsValidEventKind checks if the given event kind is valid
func IsValidEventKind(kind string) bool {
	for _, k := range ValidEventKinds {
		if k == kind {
			return true
		}
	}
	return false
}

// NodeType represents the type of automation node
type NodeType string

const (
	NodeTypeTrigger          NodeType = "trigger"
	NodeTypeDelay            NodeType = "delay"
	NodeTypeEmail            NodeType = "email"
	NodeTypeBranch           NodeType = "branch"
	NodeTypeFilter           NodeType = "filter"
	NodeTypeAddToList        NodeType = "add_to_list"
	NodeTypeRemoveFromList   NodeType = "remove_from_list"
	NodeTypeABTest           NodeType = "ab_test"
	NodeTypeWebhook          NodeType = "webhook"
	NodeTypeListStatusBranch NodeType = "list_status_branch"
)

// IsValid checks if the node type is valid
func (t NodeType) IsValid() bool {
	switch t {
	case NodeTypeTrigger, NodeTypeDelay, NodeTypeEmail, NodeTypeBranch,
		NodeTypeFilter, NodeTypeAddToList, NodeTypeRemoveFromList,
		NodeTypeABTest, NodeTypeWebhook, NodeTypeListStatusBranch:
		return true
	default:
		return false
	}
}

// ErrContactAutomationNotFound is returned when a contact's journey does not exist.
var ErrContactAutomationNotFound = errors.New("contact automation not found")

// ContactAutomationStatus represents the status of a contact's journey in an automation
type ContactAutomationStatus string

const (
	ContactAutomationStatusActive    ContactAutomationStatus = "active"
	ContactAutomationStatusCompleted ContactAutomationStatus = "completed"
	ContactAutomationStatusExited    ContactAutomationStatus = "exited"
	ContactAutomationStatusFailed    ContactAutomationStatus = "failed"
)

// IsValid checks if the contact automation status is valid
func (s ContactAutomationStatus) IsValid() bool {
	switch s {
	case ContactAutomationStatusActive, ContactAutomationStatusCompleted,
		ContactAutomationStatusExited, ContactAutomationStatusFailed:
		return true
	default:
		return false
	}
}

// NodeAction represents an action in the automation node execution log
type NodeAction string

const (
	NodeActionEntered    NodeAction = "entered"
	NodeActionProcessing NodeAction = "processing"
	NodeActionCompleted  NodeAction = "completed"
	NodeActionFailed     NodeAction = "failed"
	NodeActionSkipped    NodeAction = "skipped"
)

// IsValid checks if the node action is valid
func (a NodeAction) IsValid() bool {
	switch a {
	case NodeActionEntered, NodeActionProcessing, NodeActionCompleted,
		NodeActionFailed, NodeActionSkipped:
		return true
	default:
		return false
	}
}

// TimelineTriggerConfig defines the trigger configuration for an automation
type TimelineTriggerConfig struct {
	EventKind       string           `json:"event_kind"`                  // Timeline event type to listen for
	ListID          *string          `json:"list_id,omitempty"`           // Required for list.* events
	SegmentID       *string          `json:"segment_id,omitempty"`        // Required for segment.* events
	CompanyID       *string          `json:"company_id,omitempty"`        // Optional for company.* events: only links to this company
	CustomEventName *string          `json:"custom_event_name,omitempty"` // Required for custom_event
	UpdatedFields   []string         `json:"updated_fields,omitempty"`    // For contact.updated: only trigger on these field changes
	LinkURL         *string          `json:"link_url,omitempty"`          // For email.link_clicked: case-insensitive substring of the clicked URL
	BroadcastID     *string          `json:"broadcast_id,omitempty"`      // For email.link_clicked: the broadcast that sent the email
	TemplateID      *string          `json:"template_id,omitempty"`       // For email.link_clicked: the template the email was sent with
	Conditions      *TreeNode        `json:"conditions"`                  // Reuse segments condition system
	Frequency       TriggerFrequency `json:"frequency"`
}

// MaxClickedURLLength bounds the destination URLs a click records in clicked_links, and so
// the link_url an email.link_clicked trigger can usefully match.
const MaxClickedURLLength = 2048

// MaxTriggerIDFilterLength bounds the broadcast_id and template_id filters of an
// email.link_clicked trigger: the IDs they match are far shorter, and the value is compiled
// into the trigger's SQL.
const MaxTriggerIDFilterLength = 64

// validateLinkClickFilters checks the filters only an email.link_clicked trigger takes. Their
// values reach the trigger's WHEN clause as SQL literals; a NUL byte cannot be stored in one.
func (c *TimelineTriggerConfig) validateLinkClickFilters() error {
	filters := []struct {
		name  string
		value *string
	}{{"link_url", c.LinkURL}, {"broadcast_id", c.BroadcastID}, {"template_id", c.TemplateID}}
	for _, f := range filters {
		if f.value == nil || *f.value == "" {
			continue
		}
		if c.EventKind != "email.link_clicked" {
			return fmt.Errorf("%s can only be used with the email.link_clicked event kind", f.name)
		}
		if strings.ContainsRune(*f.value, 0) {
			return fmt.Errorf("%s must not contain a NUL byte", f.name)
		}
		if strings.TrimSpace(*f.value) != *f.value {
			return fmt.Errorf("%s must not start or end with whitespace", f.name)
		}
	}
	if c.LinkURL != nil && len(*c.LinkURL) > MaxClickedURLLength {
		return fmt.Errorf("link_url must be at most %d characters", MaxClickedURLLength)
	}
	for _, f := range filters[1:] {
		if f.value != nil && len(*f.value) > MaxTriggerIDFilterLength {
			return fmt.Errorf("%s must be at most %d characters", f.name, MaxTriggerIDFilterLength)
		}
	}
	return nil
}

// MaxTriggerCompanyIDLength is the length of a company id, which the company_id filter of a
// company.* trigger matches.
const MaxTriggerCompanyIDLength = 32

// validateCompanyFilter checks the company_id filter, which only a company.* trigger takes. Its
// value reaches the trigger's WHEN clause as an SQL literal; a NUL byte cannot be stored in one.
func (c *TimelineTriggerConfig) validateCompanyFilter() error {
	if c.CompanyID == nil || *c.CompanyID == "" {
		return nil
	}
	if !strings.HasPrefix(c.EventKind, "company.") {
		return fmt.Errorf("company_id can only be used with the company.* event kinds")
	}
	if strings.ContainsRune(*c.CompanyID, 0) {
		return fmt.Errorf("company_id must not contain a NUL byte")
	}
	if strings.TrimSpace(*c.CompanyID) != *c.CompanyID {
		return fmt.Errorf("company_id must not start or end with whitespace")
	}
	if len(*c.CompanyID) > MaxTriggerCompanyIDLength {
		return fmt.Errorf("company_id must be at most %d characters", MaxTriggerCompanyIDLength)
	}
	return nil
}

// Validate validates the trigger configuration
func (c *TimelineTriggerConfig) Validate() error {
	if c.EventKind == "" {
		return fmt.Errorf("event kind is required")
	}

	if !IsValidEventKind(c.EventKind) {
		return fmt.Errorf("invalid event kind: %s", c.EventKind)
	}

	if !c.Frequency.IsValid() {
		return fmt.Errorf("invalid trigger frequency: %s", c.Frequency)
	}

	// list.* events require list_id
	if strings.HasPrefix(c.EventKind, "list.") {
		if c.ListID == nil || *c.ListID == "" {
			return fmt.Errorf("list_id is required for list events")
		}
	}

	// segment.* events require segment_id
	if strings.HasPrefix(c.EventKind, "segment.") {
		if c.SegmentID == nil || *c.SegmentID == "" {
			return fmt.Errorf("segment_id is required for segment events")
		}
	}

	if err := c.validateLinkClickFilters(); err != nil {
		return err
	}

	if err := c.validateCompanyFilter(); err != nil {
		return err
	}

	// custom_event requires custom_event_name
	if c.EventKind == "custom_event" {
		if c.CustomEventName == nil || *c.CustomEventName == "" {
			return fmt.Errorf("custom_event_name is required for custom events")
		}
	}

	// Conditions reach the database as generated SQL, so a malformed tree must be
	// caught here rather than at CREATE TRIGGER, where the caller only ever sees a 500.
	if c.Conditions != nil {
		if err := c.Conditions.Validate(); err != nil {
			return fmt.Errorf("invalid trigger conditions: %w", err)
		}
		// Trigger conditions are compiled into a function that runs on a timeline write; an
		// expiry is the passage of time, which writes nothing.
		if c.Conditions.HasRetentionLeaf() {
			return fmt.Errorf("invalid trigger conditions: the data retention condition cannot start an automation; trigger on segment.joined for a segment that uses it instead")
		}
	}

	return nil
}

// AutomationStats holds statistics for an automation
type AutomationStats struct {
	Enrolled  int64 `json:"enrolled"`
	Completed int64 `json:"completed"`
	Exited    int64 `json:"exited"`
	Failed    int64 `json:"failed"`
}

// Automation represents an email marketing automation workflow
type Automation struct {
	ID          string                 `json:"id"`
	WorkspaceID string                 `json:"workspace_id"`
	Name        string                 `json:"name"`
	Status      AutomationStatus       `json:"status"`
	ListID      string                 `json:"list_id"`
	ExitOnReply bool                   `json:"exit_on_reply"` // Stop the journey when the contact replies (see inbound reply detection)
	Trigger     *TimelineTriggerConfig `json:"trigger"`
	TriggerSQL  *string                `json:"trigger_sql,omitempty"` // Generated SQL for WHEN clause
	RootNodeID  string                 `json:"root_node_id"`
	Nodes       []*AutomationNode      `json:"nodes"` // Embedded workflow nodes
	Stats       *AutomationStats       `json:"stats,omitempty"`
	CreatedAt   time.Time              `json:"created_at"`
	UpdatedAt   time.Time              `json:"updated_at"`
	DeletedAt   *time.Time             `json:"deleted_at,omitempty"` // Soft-delete timestamp

	// These record that the body this automation was decoded from named no exit_on_reply,
	// and no list_id. Both fields have a meaningful zero — reply detection off, and no list
	// at all — so without this an update reads "the caller said nothing" as an instruction
	// to switch reply detection off and to detach the automation from its list.
	//
	// Zero means SPECIFIED, so an automation assembled in Go — which has no body to read a
	// key set from — keeps meaning exactly what its fields say.
	exitOnReplyOmitted bool
	listIDOmitted      bool
}

// UnmarshalJSON decodes an automation and records whether the body named exit_on_reply and
// list_id.
//
// Every other field an update replaces is either something Validate insists on, or shaped
// so that its absence is visible in the decoded value; these two are a plain bool and a
// plain string, so the decode is the last place that can tell an absent key from a
// deliberate "off" or a deliberate removal.
//
// A null counts as omitted for both: there is no bool and no list id a null could have
// meant, so it can only be a serializer writing out an absent optional.
func (a *Automation) UnmarshalJSON(data []byte) error {
	type wire Automation // sheds this method, so the decode does not recurse
	var decoded wire
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}

	var keys map[string]json.RawMessage
	if err := json.Unmarshal(data, &keys); err != nil {
		return err
	}

	*a = Automation(decoded)
	a.exitOnReplyOmitted = jsonKeyOmitted(keys, "exit_on_reply")
	a.listIDOmitted = jsonKeyOmitted(keys, "list_id")
	return nil
}

// jsonKeyOmitted reports whether a decoded body left key out, a null counting as left out.
func jsonKeyOmitted(keys map[string]json.RawMessage, key string) bool {
	raw, present := keys[key]
	return !present || bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

// ExitOnReplySpecified reports whether this automation carries an opinion about
// exit_on_reply. It is false only for one decoded from a body that never named the key.
func (a *Automation) ExitOnReplySpecified() bool {
	return !a.exitOnReplyOmitted
}

// ListIDSpecified reports whether this automation carries an opinion about list_id. It is
// false only for one decoded from a body that never named the key.
func (a *Automation) ListIDSpecified() bool {
	return !a.listIDOmitted
}

// GetNodeByID finds a node in the automation's Nodes array by ID
func (a *Automation) GetNodeByID(nodeID string) *AutomationNode {
	for _, n := range a.Nodes {
		if n.ID == nodeID {
			return n
		}
	}
	return nil
}

// Validate validates the automation
func (a *Automation) Validate() error {
	if a.ID == "" {
		return fmt.Errorf("id is required")
	}
	if len(a.ID) > 36 {
		return fmt.Errorf("id cannot exceed 36 characters")
	}

	if a.WorkspaceID == "" {
		return fmt.Errorf("workspace_id is required")
	}

	if a.Name == "" {
		return fmt.Errorf("name is required")
	}
	if len(a.Name) > 255 {
		return fmt.Errorf("name cannot exceed 255 characters")
	}

	if !a.Status.IsValid() {
		return fmt.Errorf("invalid automation status: %s", a.Status)
	}

	// Note: list_id is optional - event-based automations may not have a list

	if a.Trigger == nil {
		return fmt.Errorf("trigger configuration is required")
	}
	if err := a.Trigger.Validate(); err != nil {
		return err
	}

	// Validate embedded nodes
	for i, node := range a.Nodes {
		if node == nil {
			return fmt.Errorf("node at index %d is nil", i)
		}
		if err := node.Validate(); err != nil {
			return fmt.Errorf("invalid node %s: %w", node.ID, err)
		}
	}

	// Validate root_node_id references a valid node (only if nodes exist)
	if len(a.Nodes) > 0 {
		if a.RootNodeID == "" {
			return fmt.Errorf("root_node_id is required when nodes are present")
		}
		if a.GetNodeByID(a.RootNodeID) == nil {
			return fmt.Errorf("root_node_id %s does not reference a valid node", a.RootNodeID)
		}
	}

	return nil
}

// HasEmailNodeRestriction returns true if email nodes are not allowed for this automation.
// Email nodes require a list to be configured because emails need contact data from list membership.
func (a *Automation) HasEmailNodeRestriction() bool {
	return a.ListID == ""
}

// NodePosition represents the visual position of a node in the flow editor
type NodePosition struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

// AutomationNode represents a node in an automation workflow
type AutomationNode struct {
	ID           string                 `json:"id"`
	AutomationID string                 `json:"automation_id"`
	Type         NodeType               `json:"type"`
	Config       map[string]interface{} `json:"config"`
	NextNodeID   *string                `json:"next_node_id,omitempty"`
	Position     NodePosition           `json:"position"`
	CreatedAt    time.Time              `json:"created_at"`
}

// Validate validates the automation node
func (n *AutomationNode) Validate() error {
	if n.ID == "" {
		return fmt.Errorf("id is required")
	}
	if len(n.ID) > 36 {
		return fmt.Errorf("id cannot exceed 36 characters")
	}

	if n.AutomationID == "" {
		return fmt.Errorf("automation_id is required")
	}

	if !n.Type.IsValid() {
		return fmt.Errorf("invalid node type: %s", n.Type)
	}

	if n.Config == nil {
		return fmt.Errorf("config is required")
	}

	// Reject a definitively-invalid add_to_list subscription status at save time,
	// so the enum drift that used to fail per-contact at execution surfaces
	// immediately instead. Incompleteness (e.g. no list picked yet) is left to
	// runtime so partially-configured drafts remain savable.
	if n.Type == NodeTypeAddToList {
		if statusRaw, ok := n.Config["status"]; ok {
			if status, ok := statusRaw.(string); ok && status != "" {
				if status != string(ContactListStatusActive) && status != string(ContactListStatusPending) {
					return fmt.Errorf("invalid add_to_list status: %s (must be %s or %s)", status, ContactListStatusActive, ContactListStatusPending)
				}
			}
		}
	}

	// A company condition of a Filter node that its own validation (CompanyCondition.Validate)
	// refuses would fail the node for every contact that reaches it: it is refused at save time,
	// with the reason. What only the query builder checks, and the rest of an unfinished draft,
	// are still left to the run.
	if n.Type == NodeTypeFilter {
		if err := validateFilterCompanyConditions(n.Config["conditions"]); err != nil {
			return err
		}
	}

	return nil
}

// validateFilterCompanyConditions checks every company condition of a Filter node's conditions.
// Conditions that do not decode as a tree are left to the run, which reports them.
func validateFilterCompanyConditions(raw interface{}) error {
	if raw == nil {
		return nil
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var tree TreeNode
	if err := json.Unmarshal(data, &tree); err != nil {
		return nil
	}
	return validateCompanyLeaves(&tree)
}

func validateCompanyLeaves(node *TreeNode) error {
	if node == nil {
		return nil
	}
	if node.Branch != nil {
		for _, child := range node.Branch.Leaves {
			if err := validateCompanyLeaves(child); err != nil {
				return err
			}
		}
	}
	if node.Leaf != nil && node.Leaf.Source == CompaniesLeafSource && node.Leaf.Company != nil {
		if err := node.Leaf.Company.Validate(); err != nil {
			return fmt.Errorf("invalid company condition: %w", err)
		}
	}
	return nil
}

// ValidateForAutomation validates the node in context of its parent automation.
// This includes additional checks like email node restrictions.
func (n *AutomationNode) ValidateForAutomation(automation *Automation) error {
	if err := n.Validate(); err != nil {
		return err
	}

	// Email nodes require a list to be configured - emails need contact data from list membership
	if n.Type == NodeTypeEmail && automation.HasEmailNodeRestriction() {
		return fmt.Errorf("email nodes require a list to be configured - emails need contact data from list membership")
	}

	return nil
}

// HasEmailNodes checks if any nodes in the provided list are email nodes
func HasEmailNodes(nodes []*AutomationNode) bool {
	for _, node := range nodes {
		if node.Type == NodeTypeEmail {
			return true
		}
	}
	return false
}

// RequiredListIDs returns the lists this automation cannot run on once they are deleted, in
// the order it first names them. A list a live automation requires cannot be deleted, and an
// automation cannot go live while a list it requires is deleted.
//
//   - Its own list, when it sends email: the email step reads that list for every message,
//     and fails each contact that reaches it once the list is gone.
//   - The list a list event triggers on: deleting the list removes every member, which fires
//     a list.removed trigger for all of them at once, and a trigger on any other list event
//     is left on a list that the subscribe API and the notification center refuse.
//   - The list an add-to-list step writes to: the step would add contacts to a deleted list
//     and send list webhooks for it.
//
// Deleting a list removes its members, and membership is all a list condition, a list-status
// branch or a remove-from-list step asks about, so those keep working and are not required.
// Nor is the own list of an automation that sends no email, since nothing else reads it.
func (a *Automation) RequiredListIDs() []string {
	var ids []string
	add := func(id string) {
		if id != "" && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}

	sendsEmail := false
	for _, node := range a.Nodes {
		if node != nil && node.Type == NodeTypeEmail {
			sendsEmail = true
			break
		}
	}
	if sendsEmail {
		add(a.ListID)
	}

	if a.Trigger != nil && a.Trigger.ListID != nil && strings.HasPrefix(a.Trigger.EventKind, "list.") {
		add(*a.Trigger.ListID)
	}

	for _, node := range a.Nodes {
		if node == nil || node.Type != NodeTypeAddToList {
			continue
		}
		if listID, ok := node.Config["list_id"].(string); ok {
			add(listID)
		}
	}

	return ids
}

// AutomationRef names an automation in an answer that has to tell the caller which ones are
// involved.
type AutomationRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// ContactAutomation tracks a contact's journey through an automation. The journey belongs to
// the contact ContactID designates; ContactEmail is the email that contact holds when the
// journey is read, empty once the contact is gone.
type ContactAutomation struct {
	ID            string                  `json:"id"`
	AutomationID  string                  `json:"automation_id"`
	ContactID     string                  `json:"contact_id"`
	ContactEmail  string                  `json:"contact_email"`
	CurrentNodeID *string                 `json:"current_node_id,omitempty"`
	Status        ContactAutomationStatus `json:"status"`
	ExitReason    *string                 `json:"exit_reason,omitempty"` // Why contact exited: completed, filter_rejected, automation_node_deleted, manual, unsubscribed
	EnteredAt     time.Time               `json:"entered_at"`
	ScheduledAt   *time.Time              `json:"scheduled_at,omitempty"`
	Context       map[string]interface{}  `json:"context,omitempty"`
	RetryCount    int                     `json:"retry_count"`
	LastError     *string                 `json:"last_error,omitempty"`
	LastRetryAt   *time.Time              `json:"last_retry_at,omitempty"`
	MaxRetries    int                     `json:"max_retries"`
}

// ContactRef designates the journey's contact for a repository: by its id, or by its email
// when the journey carries no id.
func (ca *ContactAutomation) ContactRef() string {
	if ca.ContactID != "" {
		return ca.ContactID
	}
	return ca.ContactEmail
}

// Validate validates the contact automation
func (ca *ContactAutomation) Validate() error {
	if ca.ID == "" {
		return fmt.Errorf("id is required")
	}

	if ca.AutomationID == "" {
		return fmt.Errorf("automation_id is required")
	}

	if ca.ContactID == "" {
		return fmt.Errorf("contact_id is required")
	}
	if !IsContactID(ca.ContactID) {
		return fmt.Errorf("invalid contact_id format")
	}

	if !ca.Status.IsValid() {
		return fmt.Errorf("invalid contact automation status: %s", ca.Status)
	}

	if ca.RetryCount < 0 {
		return fmt.Errorf("retry_count cannot be negative")
	}

	if ca.MaxRetries < 0 {
		return fmt.Errorf("max_retries cannot be negative")
	}

	return nil
}

// ContactAutomationWithWorkspace includes workspace ID for global processing
type ContactAutomationWithWorkspace struct {
	WorkspaceID string
	ContactAutomation
}

// NodeExecution tracks a contact's progress through an automation node
type NodeExecution struct {
	ID                  string                 `json:"id"`
	ContactAutomationID string                 `json:"contact_automation_id"`
	AutomationID        string                 `json:"automation_id"`
	NodeID              string                 `json:"node_id"`
	NodeType            NodeType               `json:"node_type"`
	Action              NodeAction             `json:"action"`
	EnteredAt           time.Time              `json:"entered_at"`
	CompletedAt         *time.Time             `json:"completed_at,omitempty"`
	DurationMs          *int64                 `json:"duration_ms,omitempty"`
	Output              map[string]interface{} `json:"output,omitempty"`
	Error               *string                `json:"error,omitempty"`
}

// Validate validates the node execution entry
func (e *NodeExecution) Validate() error {
	if e.ID == "" {
		return fmt.Errorf("id is required")
	}

	if e.ContactAutomationID == "" {
		return fmt.Errorf("contact_automation_id is required")
	}

	if e.NodeID == "" {
		return fmt.Errorf("node_id is required")
	}

	if !e.NodeType.IsValid() {
		return fmt.Errorf("invalid node type: %s", e.NodeType)
	}

	if !e.Action.IsValid() {
		return fmt.Errorf("invalid node action: %s", e.Action)
	}

	return nil
}

// Node configuration types

// NodeConfigDescription is the optional author-facing description shown under a node's title on the
// automation canvas. It is display-only - no executor reads it - and lives in the node's config bag,
// so it needs no schema change. Embedded rather than repeated so the JSON key is defined once.
type NodeConfigDescription struct {
	Description string `json:"description,omitempty"`
}

// DelayNodeConfig configures a delay node
type DelayNodeConfig struct {
	NodeConfigDescription
	Duration int    `json:"duration"`
	Unit     string `json:"unit"` // "minutes", "hours", "days"
}

// Validate validates the delay node config
func (c DelayNodeConfig) Validate() error {
	if c.Duration <= 0 {
		return fmt.Errorf("duration must be positive")
	}

	switch c.Unit {
	case "minutes", "hours", "days":
		return nil
	default:
		return fmt.Errorf("invalid unit: %s (must be minutes, hours, or days)", c.Unit)
	}
}

// EmailNodeConfig configures an email node
type EmailNodeConfig struct {
	NodeConfigDescription
	TemplateID      string  `json:"template_id"`
	IntegrationID   *string `json:"integration_id,omitempty"`
	SubjectOverride *string `json:"subject_override,omitempty"`
	FromOverride    *string `json:"from_override,omitempty"`
}

// Validate validates the email node config
func (c EmailNodeConfig) Validate() error {
	if c.TemplateID == "" {
		return fmt.Errorf("template_id is required")
	}
	return nil
}

// BranchPath represents a branch path in a branch node
type BranchPath struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Conditions *TreeNode `json:"conditions"`
	NextNodeID string    `json:"next_node_id"`
}

// BranchNodeConfig configures a branch node
type BranchNodeConfig struct {
	NodeConfigDescription
	Paths         []BranchPath `json:"paths"`
	DefaultPathID string       `json:"default_path_id"`
}

// FilterNodeConfig configures a filter node
type FilterNodeConfig struct {
	NodeConfigDescription
	Conditions     *TreeNode `json:"conditions"`
	ContinueNodeID string    `json:"continue_node_id"`
	ExitNodeID     string    `json:"exit_node_id"`
}

// AddToListNodeConfig configures an add-to-list node
type AddToListNodeConfig struct {
	NodeConfigDescription
	ListID   string                 `json:"list_id"`
	Status   string                 `json:"status"` // "active", "pending"
	Metadata map[string]interface{} `json:"metadata,omitempty"`
}

// Validate validates the add-to-list node config
func (c AddToListNodeConfig) Validate() error {
	if c.ListID == "" {
		return fmt.Errorf("list_id is required")
	}
	if c.Status != string(ContactListStatusActive) && c.Status != string(ContactListStatusPending) {
		return fmt.Errorf("invalid status: %s (must be %s or %s)", c.Status, ContactListStatusActive, ContactListStatusPending)
	}
	return nil
}

// RemoveFromListNodeConfig configures a remove-from-list node
type RemoveFromListNodeConfig struct {
	NodeConfigDescription
	ListID string `json:"list_id"`
}

// Validate validates the remove-from-list node config
func (c RemoveFromListNodeConfig) Validate() error {
	if c.ListID == "" {
		return fmt.Errorf("list_id is required")
	}
	return nil
}

// ListStatusBranchNodeConfig configures a list status branch node
// This node checks a contact's subscription status in a list and branches accordingly
type ListStatusBranchNodeConfig struct {
	NodeConfigDescription
	ListID          string `json:"list_id"`             // List to check status in
	NotInListNodeID string `json:"not_in_list_node_id"` // Next node when contact is not in list
	ActiveNodeID    string `json:"active_node_id"`      // Next node when status is "active"
	NonActiveNodeID string `json:"non_active_node_id"`  // Next node when status is non-active (pending, unsubscribed, bounced, complained)
}

// Validate validates the list status branch node config
func (c ListStatusBranchNodeConfig) Validate() error {
	if c.ListID == "" {
		return fmt.Errorf("list_id is required")
	}
	if c.NotInListNodeID == "" && c.ActiveNodeID == "" && c.NonActiveNodeID == "" {
		return fmt.Errorf("at least one branch must have a target node")
	}
	return nil
}

// ABTestVariant represents a variant in an A/B test node
type ABTestVariant struct {
	ID         string `json:"id"`           // "A", "B", etc.
	Name       string `json:"name"`         // "Control", "Variant B", etc.
	Weight     int    `json:"weight"`       // 1-100
	NextNodeID string `json:"next_node_id"` // Node to execute for this variant
}

// Validate validates the A/B test variant
func (v ABTestVariant) Validate() error {
	if v.ID == "" {
		return fmt.Errorf("variant id is required")
	}
	if v.Name == "" {
		return fmt.Errorf("variant name is required")
	}
	if v.Weight < 1 || v.Weight > 100 {
		return fmt.Errorf("variant weight must be between 1 and 100")
	}
	if v.NextNodeID == "" {
		return fmt.Errorf("variant next_node_id is required")
	}
	return nil
}

// ABTestNodeConfig configures an A/B test node
type ABTestNodeConfig struct {
	NodeConfigDescription
	Variants []ABTestVariant `json:"variants"`
}

// Validate validates the A/B test node config
func (c ABTestNodeConfig) Validate() error {
	if len(c.Variants) < 2 {
		return fmt.Errorf("at least 2 variants are required for A/B test")
	}

	totalWeight := 0
	seenIDs := make(map[string]bool)

	for i, v := range c.Variants {
		if err := v.Validate(); err != nil {
			return fmt.Errorf("variant %d: %w", i, err)
		}
		if seenIDs[v.ID] {
			return fmt.Errorf("duplicate variant id: %s", v.ID)
		}
		seenIDs[v.ID] = true
		totalWeight += v.Weight
	}

	if totalWeight != 100 {
		return fmt.Errorf("variant weights must sum to 100, got %d", totalWeight)
	}

	return nil
}

// WebhookNodeConfig configures a webhook node
type WebhookNodeConfig struct {
	NodeConfigDescription
	URL    string  `json:"url"`
	Secret *string `json:"secret,omitempty"` // Optional: becomes Authorization: Bearer <secret>
}

// webhookSecretKey is the key of WebhookNodeConfig.Secret in a node's stored config.
const webhookSecretKey = "secret"

// WithoutWebhookSecrets returns a copy of the automation whose webhook nodes carry no secret,
// for a caller who may read automations but not write them: the secret is a bearer credential
// for the webhook's endpoint, and reading an automation is not a reason to hold it. A writer
// keeps it, since the console edits it and a writer could capture it anyway by changing the URL.
//
// The automation itself is left untouched, so an object a cache or another caller holds is
// never changed. Nodes other than webhooks are shared with it, not copied.
func (a *Automation) WithoutWebhookSecrets() *Automation {
	if a == nil {
		return nil
	}
	redacted := *a
	if a.Nodes == nil {
		return &redacted
	}
	redacted.Nodes = make([]*AutomationNode, len(a.Nodes))
	for i, node := range a.Nodes {
		if node == nil || node.Type != NodeTypeWebhook {
			redacted.Nodes[i] = node
			continue
		}
		if _, ok := node.Config[webhookSecretKey]; !ok {
			redacted.Nodes[i] = node
			continue
		}
		nodeCopy := *node
		nodeCopy.Config = make(map[string]interface{}, len(node.Config)-1)
		for key, value := range node.Config {
			if key != webhookSecretKey {
				nodeCopy.Config[key] = value
			}
		}
		redacted.Nodes[i] = &nodeCopy
	}
	return &redacted
}

// Validate validates the webhook node config
func (c WebhookNodeConfig) Validate() error {
	if c.URL == "" {
		return fmt.Errorf("url is required")
	}
	// Basic URL validation - check it's not empty and has valid scheme
	if !strings.HasPrefix(c.URL, "http://") && !strings.HasPrefix(c.URL, "https://") {
		return fmt.Errorf("url must start with http:// or https://")
	}
	return nil
}

// AutomationFilter defines filtering options for listing automations
type AutomationFilter struct {
	Status         []AutomationStatus
	ListID         string
	IncludeDeleted bool // When true, includes soft-deleted automations in results
	Limit          int
	Offset         int
}

// ContactAutomationFilter defines filtering options for listing contact automations
type ContactAutomationFilter struct {
	AutomationID string
	Contact      string // The contact, by its id or by the email it holds
	Status       []ContactAutomationStatus
	ScheduledBy  *time.Time // Get contacts scheduled before this time
	Limit        int
	Offset       int
}

// AutomationRepository defines the interface for automation persistence
type AutomationRepository interface {
	// Transaction support
	WithTransaction(ctx context.Context, fn func(*sql.Tx) error) error

	// Automation CRUD (nodes are embedded in automation as JSONB)
	Create(ctx context.Context, workspaceID string, automation *Automation) error
	CreateTx(ctx context.Context, tx *sql.Tx, workspaceID string, automation *Automation) error
	GetByID(ctx context.Context, workspaceID, id string) (*Automation, error)
	GetByIDTx(ctx context.Context, tx *sql.Tx, workspaceID, id string) (*Automation, error)
	List(ctx context.Context, workspaceID string, filter AutomationFilter) ([]*Automation, int, error)
	Update(ctx context.Context, workspaceID string, automation *Automation) error
	UpdateTx(ctx context.Context, tx *sql.Tx, workspaceID string, automation *Automation) error
	// UpdateIfStatus persists the automation only while its stored status is still
	// expectedStatus (optimistic lock). Returns false (no error) when no row was updated —
	// another transition changed the status between the caller's read and this write — so a
	// status transition can stop instead of overwriting it from a stale read, and before
	// emitting the trigger DDL its stale read decided on.
	//
	// A write that leaves the automation live is refused with *AutomationDeletedListError
	// when a list it requires (RequiredListIDs) is deleted or does not exist. The check and
	// the write share a transaction that holds those lists, so a list deletion cannot slip in
	// between.
	//
	// The status is all it compares: another update that left the automation live in between
	// is not noticed, and is overwritten.
	UpdateIfStatus(ctx context.Context, workspaceID string, automation *Automation, expectedStatus AutomationStatus) (bool, error)
	Delete(ctx context.Context, workspaceID, id string) error
	DeleteTx(ctx context.Context, tx *sql.Tx, workspaceID, id string) error

	// Trigger management (dynamic SQL execution)
	CreateAutomationTrigger(ctx context.Context, workspaceID string, automation *Automation) error
	DropAutomationTrigger(ctx context.Context, workspaceID, automationID string) error
	// DropAutomationTriggerWithLockTimeout drops the trigger like DropAutomationTrigger, but
	// waits for the lock on contact_timeline no longer than CreateAutomationTrigger does, and
	// fails instead: every write to contact_timeline queues behind a DROP TRIGGER waiting there.
	DropAutomationTriggerWithLockTimeout(ctx context.Context, workspaceID, automationID string) error

	// Contact automation operations
	GetContactAutomation(ctx context.Context, workspaceID, id string) (*ContactAutomation, error)
	GetContactAutomationTx(ctx context.Context, tx *sql.Tx, workspaceID, id string) (*ContactAutomation, error)
	// GetContactAutomationByContact retrieves the latest journey of a contact, designated by
	// its id or by the email it holds, through an automation.
	GetContactAutomationByContact(ctx context.Context, workspaceID, automationID, contact string) (*ContactAutomation, error)
	ListContactAutomations(ctx context.Context, workspaceID string, filter ContactAutomationFilter) ([]*ContactAutomation, int, error)
	UpdateContactAutomation(ctx context.Context, workspaceID string, ca *ContactAutomation) error
	UpdateContactAutomationTx(ctx context.Context, tx *sql.Tx, workspaceID string, ca *ContactAutomation) error
	// UpdateContactAutomationIfActive persists the contact automation only while its row is
	// still 'active' and where from says (optimistic lock). It then sets ca.ScheduledAt to
	// the time as stored, which the next write must give. Returns false (no error) when no
	// row was updated: the journey was concurrently exited (e.g. by a reply interrupt), or
	// another instance took it over, so the executor stops instead of clobbering that.
	UpdateContactAutomationIfActive(ctx context.Context, workspaceID string, from JourneyPosition, ca *ContactAutomation) (bool, error)
	// ClaimScheduledContactAutomations takes up to limit due journeys of live automations and
	// moves their scheduled_at to now + lease in the same statement, so that no other instance
	// takes them meanwhile. Each journey's ScheduledAt is its claim token.
	ClaimScheduledContactAutomations(ctx context.Context, workspaceID string, limit int, lease time.Duration) ([]*ContactAutomation, error)
	// RenewContactAutomationClaim extends a claim to now + lease while the journey is active and
	// still holds token, and returns the new token; false when another instance claimed it
	// since or it ended.
	RenewContactAutomationClaim(ctx context.Context, workspaceID, id string, token time.Time, lease time.Duration) (time.Time, bool, error)
	// ReleaseContactAutomationClaim makes a claimed journey due now while it is active and still
	// holds token; false when another instance claimed it since or it ended.
	ReleaseContactAutomationClaim(ctx context.Context, workspaceID, id string, token time.Time) (bool, error)

	// ExitContactJourneysOnReply marks the contact's active journeys as exited
	// (with the given reason) when their automation has exit_on_reply enabled. When
	// automationID is non-nil only that automation's journey is exited (Message-ID
	// match); otherwise all of the contact's exit_on_reply journeys are exited.
	// Only journeys entered before `before` (the reply's received time) are exited — a
	// reply cannot pertain to a journey instance that started after it. Returns the
	// number of journeys exited. The contact is designated by its id or by the email it holds.
	ExitContactJourneysOnReply(ctx context.Context, workspaceID, contact string, automationID *string, reason string, before time.Time) (int, error)

	// Global scheduling (across all workspaces with round-robin). It returns the journeys it
	// claimed with the errors of the workspaces it skipped.
	ClaimScheduledContactAutomationsGlobal(ctx context.Context, limit int, lease time.Duration) ([]*ContactAutomationWithWorkspace, error)

	// Node execution logging
	CreateNodeExecution(ctx context.Context, workspaceID string, entry *NodeExecution) error
	CreateNodeExecutionTx(ctx context.Context, tx *sql.Tx, workspaceID string, entry *NodeExecution) error
	GetNodeExecutions(ctx context.Context, workspaceID, contactAutomationID string) ([]*NodeExecution, error)
	UpdateNodeExecution(ctx context.Context, workspaceID string, entry *NodeExecution) error
	UpdateNodeExecutionTx(ctx context.Context, tx *sql.Tx, workspaceID string, entry *NodeExecution) error

	// Stats
	UpdateAutomationStats(ctx context.Context, workspaceID, automationID string, stats *AutomationStats) error
	UpdateAutomationStatsTx(ctx context.Context, tx *sql.Tx, workspaceID, automationID string, stats *AutomationStats) error
	IncrementAutomationStat(ctx context.Context, workspaceID, automationID, statName string) error

	// Results
	// CountJourneysByStatus counts the journeys of each automation by status, keyed by
	// automation ID. An automation without journey is absent.
	CountJourneysByStatus(ctx context.Context, workspaceID string, automationIDs []string) (map[string]JourneyCounts, error)
	// GetNodeStats reads the results of each step of an automation that executions
	// reached, the period bounding the time executions entered their step (both nil: all
	// time). The email counters are read only when withEmail.
	GetNodeStats(ctx context.Context, workspaceID, automationID string, since, until *time.Time, withEmail bool) (*NodeStatsRaw, error)
}

//go:generate mockgen -destination mocks/mock_automation_service.go -package mocks github.com/Notifuse/notifuse/internal/domain AutomationService

// AutomationService defines the interface for automation business logic
type AutomationService interface {
	// CRUD (nodes are embedded in automation)
	Create(ctx context.Context, workspaceID string, automation *Automation) error
	Get(ctx context.Context, workspaceID, automationID string) (*Automation, error)
	List(ctx context.Context, workspaceID string, filter AutomationFilter) ([]*Automation, int, error)
	Update(ctx context.Context, workspaceID string, automation *Automation) error
	Delete(ctx context.Context, workspaceID, automationID string) error

	// Status management
	Activate(ctx context.Context, workspaceID, automationID string) error
	Pause(ctx context.Context, workspaceID, automationID string) error

	// Node executions/debugging. The contact is designated by its id, by the email it holds
	// or by both: an id nobody has is ErrContactNotFound, and an id given with an email its
	// contact does not hold is an *ErrContactIdentityConflict.
	GetContactNodeExecutions(ctx context.Context, workspaceID, automationID string, contact ContactDesignation) (*ContactAutomation, []*NodeExecution, error)

	// Results
	// CountJourneys counts the journeys of each automation by status, with zeros for an
	// automation without journey.
	CountJourneys(ctx context.Context, workspaceID string, automationIDs []string) (map[string]JourneyCounts, error)
	// GetNodeStats returns the results of every step of the automation's graph.
	GetNodeStats(ctx context.Context, workspaceID, automationID string, since, until *time.Time) (*NodeStatsResponse, error)
}

// HTTP Request/Response types for automation API

// CreateAutomationRequest represents the request to create an automation
type CreateAutomationRequest struct {
	WorkspaceID string      `json:"workspace_id"`
	Automation  *Automation `json:"automation"`
}

// Validate validates the create automation request
func (r *CreateAutomationRequest) Validate() error {
	if r.WorkspaceID == "" {
		return fmt.Errorf("workspace_id is required")
	}
	if r.Automation == nil {
		return fmt.Errorf("automation is required")
	}
	// Set workspace ID on automation if not set
	if r.Automation.WorkspaceID == "" {
		r.Automation.WorkspaceID = r.WorkspaceID
	}
	return r.Automation.Validate()
}

// UpdateAutomationRequest represents the request to update an automation
type UpdateAutomationRequest struct {
	WorkspaceID string      `json:"workspace_id"`
	Automation  *Automation `json:"automation"`
}

// Validate validates the update automation request
func (r *UpdateAutomationRequest) Validate() error {
	if r.WorkspaceID == "" {
		return fmt.Errorf("workspace_id is required")
	}
	if r.Automation == nil {
		return fmt.Errorf("automation is required")
	}
	if r.Automation.ID == "" {
		return fmt.Errorf("automation id is required")
	}
	// Set workspace ID on automation if not set
	if r.Automation.WorkspaceID == "" {
		r.Automation.WorkspaceID = r.WorkspaceID
	}
	return r.Automation.Validate()
}

// GetAutomationRequest represents the request to get an automation
type GetAutomationRequest struct {
	WorkspaceID  string `json:"workspace_id"`
	AutomationID string `json:"automation_id"`
}

// FromURLParams parses the request from URL parameters
func (r *GetAutomationRequest) FromURLParams(params map[string][]string) error {
	if v, ok := params["workspace_id"]; ok && len(v) > 0 {
		r.WorkspaceID = v[0]
	}
	if v, ok := params["automation_id"]; ok && len(v) > 0 {
		r.AutomationID = v[0]
	}
	return r.Validate()
}

// Validate validates the get automation request
func (r *GetAutomationRequest) Validate() error {
	if r.WorkspaceID == "" {
		return fmt.Errorf("workspace_id is required")
	}
	if r.AutomationID == "" {
		return fmt.Errorf("automation_id is required")
	}
	return nil
}

// ListAutomationsRequest represents the request to list automations
type ListAutomationsRequest struct {
	WorkspaceID string             `json:"workspace_id"`
	Status      []AutomationStatus `json:"status,omitempty"`
	ListID      string             `json:"list_id,omitempty"`
	Limit       int                `json:"limit,omitempty"`
	Offset      int                `json:"offset,omitempty"`
	// WithJourneyCounts adds the journey counts of each listed automation to the response.
	WithJourneyCounts bool `json:"with_journey_counts,omitempty"`
}

// FromURLParams parses the request from URL parameters
func (r *ListAutomationsRequest) FromURLParams(params map[string][]string) error {
	if v, ok := params["workspace_id"]; ok && len(v) > 0 {
		r.WorkspaceID = v[0]
	}
	if v, ok := params["status"]; ok {
		for _, s := range v {
			r.Status = append(r.Status, AutomationStatus(s))
		}
	}
	if v, ok := params["list_id"]; ok && len(v) > 0 {
		r.ListID = v[0]
	}
	// Parse limit and offset if provided
	if v, ok := params["limit"]; ok && len(v) > 0 {
		var limit int
		_, _ = fmt.Sscanf(v[0], "%d", &limit)
		r.Limit = limit
	}
	if v, ok := params["offset"]; ok && len(v) > 0 {
		var offset int
		_, _ = fmt.Sscanf(v[0], "%d", &offset)
		r.Offset = offset
	}
	if v, ok := params["with_journey_counts"]; ok && len(v) > 0 && v[0] != "" {
		withCounts, err := strconv.ParseBool(v[0])
		if err != nil {
			return fmt.Errorf("invalid with_journey_counts parameter: must be a boolean")
		}
		r.WithJourneyCounts = withCounts
	}
	return r.Validate()
}

// Validate validates the list automations request
func (r *ListAutomationsRequest) Validate() error {
	if r.WorkspaceID == "" {
		return fmt.Errorf("workspace_id is required")
	}
	return nil
}

// ToFilter converts the request to an AutomationFilter
func (r *ListAutomationsRequest) ToFilter() AutomationFilter {
	return AutomationFilter{
		Status: r.Status,
		ListID: r.ListID,
		Limit:  r.Limit,
		Offset: r.Offset,
	}
}

// DeleteAutomationRequest represents the request to delete an automation
type DeleteAutomationRequest struct {
	WorkspaceID  string `json:"workspace_id"`
	AutomationID string `json:"automation_id"`
}

// Validate validates the delete automation request
func (r *DeleteAutomationRequest) Validate() error {
	if r.WorkspaceID == "" {
		return fmt.Errorf("workspace_id is required")
	}
	if r.AutomationID == "" {
		return fmt.Errorf("automation_id is required")
	}
	return nil
}

// ActivateAutomationRequest represents the request to activate an automation
type ActivateAutomationRequest struct {
	WorkspaceID  string `json:"workspace_id"`
	AutomationID string `json:"automation_id"`
}

// Validate validates the activate automation request
func (r *ActivateAutomationRequest) Validate() error {
	if r.WorkspaceID == "" {
		return fmt.Errorf("workspace_id is required")
	}
	if r.AutomationID == "" {
		return fmt.Errorf("automation_id is required")
	}
	return nil
}

// PauseAutomationRequest represents the request to pause an automation
type PauseAutomationRequest struct {
	WorkspaceID  string `json:"workspace_id"`
	AutomationID string `json:"automation_id"`
}

// Validate validates the pause automation request
func (r *PauseAutomationRequest) Validate() error {
	if r.WorkspaceID == "" {
		return fmt.Errorf("workspace_id is required")
	}
	if r.AutomationID == "" {
		return fmt.Errorf("automation_id is required")
	}
	return nil
}

// GetContactNodeExecutionsRequest represents the request to get a contact's node executions
type GetContactNodeExecutionsRequest struct {
	WorkspaceID  string `json:"workspace_id"`
	AutomationID string `json:"automation_id"`
	ContactID    string `json:"contact_id"` // The contact, by its id
	Email        string `json:"email"`      // or by the email it holds
}

// Contact is the contact whose journey the request asks for.
func (r *GetContactNodeExecutionsRequest) Contact() ContactDesignation {
	return ContactDesignation{ContactID: r.ContactID, Email: r.Email}
}

// FromURLParams parses the request from URL parameters
func (r *GetContactNodeExecutionsRequest) FromURLParams(params map[string][]string) error {
	if v, ok := params["workspace_id"]; ok && len(v) > 0 {
		r.WorkspaceID = v[0]
	}
	if v, ok := params["automation_id"]; ok && len(v) > 0 {
		r.AutomationID = v[0]
	}
	if v, ok := params["contact_id"]; ok && len(v) > 0 {
		r.ContactID = v[0]
	}
	if v, ok := params["email"]; ok && len(v) > 0 {
		r.Email = v[0]
	}
	return r.Validate()
}

// Validate validates the get contact node executions request
func (r *GetContactNodeExecutionsRequest) Validate() error {
	if r.WorkspaceID == "" {
		return fmt.Errorf("workspace_id is required")
	}
	if r.AutomationID == "" {
		return fmt.Errorf("automation_id is required")
	}
	return validateContactIDOrEmail(&r.ContactID, r.Email)
}
