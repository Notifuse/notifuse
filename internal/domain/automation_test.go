package domain

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAutomationStatus_IsValid(t *testing.T) {
	tests := []struct {
		name   string
		status AutomationStatus
		want   bool
	}{
		{"draft is valid", AutomationStatusDraft, true},
		{"live is valid", AutomationStatusLive, true},
		{"paused is valid", AutomationStatusPaused, true},
		{"empty is invalid", AutomationStatus(""), false},
		{"unknown is invalid", AutomationStatus("unknown"), false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.status.IsValid())
		})
	}
}

func TestTriggerFrequency_IsValid(t *testing.T) {
	tests := []struct {
		name      string
		frequency TriggerFrequency
		want      bool
	}{
		{"once is valid", TriggerFrequencyOnce, true},
		{"every_time is valid", TriggerFrequencyEveryTime, true},
		{"empty is invalid", TriggerFrequency(""), false},
		{"unknown is invalid", TriggerFrequency("unknown"), false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.frequency.IsValid())
		})
	}
}

func TestNodeType_IsValid(t *testing.T) {
	tests := []struct {
		name     string
		nodeType NodeType
		want     bool
	}{
		{"trigger is valid", NodeTypeTrigger, true},
		{"delay is valid", NodeTypeDelay, true},
		{"email is valid", NodeTypeEmail, true},
		{"branch is valid", NodeTypeBranch, true},
		{"filter is valid", NodeTypeFilter, true},
		{"add_to_list is valid", NodeTypeAddToList, true},
		{"remove_from_list is valid", NodeTypeRemoveFromList, true},
		{"ab_test is valid", NodeTypeABTest, true},
		{"empty is invalid", NodeType(""), false},
		{"unknown is invalid", NodeType("unknown"), false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.nodeType.IsValid())
		})
	}
}

func TestContactAutomationStatus_IsValid(t *testing.T) {
	tests := []struct {
		name   string
		status ContactAutomationStatus
		want   bool
	}{
		{"active is valid", ContactAutomationStatusActive, true},
		{"completed is valid", ContactAutomationStatusCompleted, true},
		{"exited is valid", ContactAutomationStatusExited, true},
		{"failed is valid", ContactAutomationStatusFailed, true},
		{"empty is invalid", ContactAutomationStatus(""), false},
		{"unknown is invalid", ContactAutomationStatus("unknown"), false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.status.IsValid())
		})
	}
}

func TestNodeAction_IsValid(t *testing.T) {
	tests := []struct {
		name   string
		action NodeAction
		want   bool
	}{
		{"entered is valid", NodeActionEntered, true},
		{"processing is valid", NodeActionProcessing, true},
		{"completed is valid", NodeActionCompleted, true},
		{"failed is valid", NodeActionFailed, true},
		{"skipped is valid", NodeActionSkipped, true},
		{"empty is invalid", NodeAction(""), false},
		{"unknown is invalid", NodeAction("unknown"), false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.action.IsValid())
		})
	}
}

func validTimelineTriggerConfig() *TimelineTriggerConfig {
	listID := "list123"
	return &TimelineTriggerConfig{
		EventKind: "list.subscribed",
		ListID:    &listID,
		Frequency: TriggerFrequencyOnce,
	}
}

func TestTimelineTriggerConfig_Validate(t *testing.T) {
	listID := "list123"
	segmentID := "segment123"
	customEventName := "purchase"

	tests := []struct {
		name    string
		config  *TimelineTriggerConfig
		wantErr bool
		errMsg  string
	}{
		{
			name:    "valid config - list event with list_id",
			config:  validTimelineTriggerConfig(),
			wantErr: false,
		},
		{
			name: "valid config - contact.created (no list_id required)",
			config: &TimelineTriggerConfig{
				EventKind: "contact.created",
				Frequency: TriggerFrequencyOnce,
			},
			wantErr: false,
		},
		{
			name: "valid config - segment event with segment_id",
			config: &TimelineTriggerConfig{
				EventKind: "segment.joined",
				SegmentID: &segmentID,
				Frequency: TriggerFrequencyOnce,
			},
			wantErr: false,
		},
		{
			name: "valid config - custom_event with custom_event_name",
			config: &TimelineTriggerConfig{
				EventKind:       "custom_event",
				CustomEventName: &customEventName,
				Frequency:       TriggerFrequencyOnce,
			},
			wantErr: false,
		},
		{
			name: "valid config with conditions",
			config: &TimelineTriggerConfig{
				EventKind: "list.subscribed",
				ListID:    &listID,
				Conditions: &TreeNode{
					Kind: "leaf",
					Leaf: &TreeNodeLeaf{
						Source: "contacts",
						Contact: &ContactCondition{
							Filters: []*DimensionFilter{
								{
									FieldName:    "email",
									FieldType:    "string",
									Operator:     "equals",
									StringValues: []string{"test@example.com"},
								},
							},
						},
					},
				},
				Frequency: TriggerFrequencyEveryTime,
			},
			wantErr: false,
		},
		{
			name: "empty event kind",
			config: &TimelineTriggerConfig{
				EventKind: "",
				Frequency: TriggerFrequencyOnce,
			},
			wantErr: true,
			errMsg:  "event kind is required",
		},
		{
			name: "invalid event kind",
			config: &TimelineTriggerConfig{
				EventKind: "invalid.event",
				Frequency: TriggerFrequencyOnce,
			},
			wantErr: true,
			errMsg:  "invalid event kind",
		},
		{
			name: "invalid frequency",
			config: &TimelineTriggerConfig{
				EventKind: "contact.created",
				Frequency: TriggerFrequency("invalid"),
			},
			wantErr: true,
			errMsg:  "invalid trigger frequency",
		},
		{
			name: "list event missing list_id",
			config: &TimelineTriggerConfig{
				EventKind: "list.subscribed",
				Frequency: TriggerFrequencyOnce,
			},
			wantErr: true,
			errMsg:  "list_id is required for list events",
		},
		{
			name: "segment event missing segment_id",
			config: &TimelineTriggerConfig{
				EventKind: "segment.joined",
				Frequency: TriggerFrequencyOnce,
			},
			wantErr: true,
			errMsg:  "segment_id is required for segment events",
		},
		{
			name: "custom_event missing custom_event_name",
			config: &TimelineTriggerConfig{
				EventKind: "custom_event",
				Frequency: TriggerFrequencyOnce,
			},
			wantErr: true,
			errMsg:  "custom_event_name is required for custom events",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.config.Validate()
			if tt.wantErr {
				assert.Error(t, err)
				assert.Contains(t, err.Error(), tt.errMsg)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func validAutomation() *Automation {
	return &Automation{
		ID:          "auto123",
		WorkspaceID: "ws123",
		Name:        "Welcome Series",
		Status:      AutomationStatusDraft,
		ListID:      "list123",
		Trigger:     validTimelineTriggerConfig(),
		RootNodeID:  "node123",
		CreatedAt:   time.Now(),
		UpdatedAt:   time.Now(),
	}
}

func TestAutomation_Validate(t *testing.T) {
	tests := []struct {
		name       string
		automation *Automation
		wantErr    bool
		errMsg     string
	}{
		{
			name:       "valid automation",
			automation: validAutomation(),
			wantErr:    false,
		},
		{
			name: "empty ID",
			automation: func() *Automation {
				a := validAutomation()
				a.ID = ""
				return a
			}(),
			wantErr: true,
			errMsg:  "id is required",
		},
		{
			name: "ID too long",
			automation: func() *Automation {
				a := validAutomation()
				a.ID = string(make([]byte, 37))
				return a
			}(),
			wantErr: true,
			errMsg:  "id cannot exceed 36 characters",
		},
		{
			name: "empty workspace ID",
			automation: func() *Automation {
				a := validAutomation()
				a.WorkspaceID = ""
				return a
			}(),
			wantErr: true,
			errMsg:  "workspace_id is required",
		},
		{
			name: "empty name",
			automation: func() *Automation {
				a := validAutomation()
				a.Name = ""
				return a
			}(),
			wantErr: true,
			errMsg:  "name is required",
		},
		{
			name: "name too long",
			automation: func() *Automation {
				a := validAutomation()
				a.Name = string(make([]byte, 256))
				return a
			}(),
			wantErr: true,
			errMsg:  "name cannot exceed 255 characters",
		},
		{
			name: "invalid status",
			automation: func() *Automation {
				a := validAutomation()
				a.Status = AutomationStatus("invalid")
				return a
			}(),
			wantErr: true,
			errMsg:  "invalid automation status",
		},
		{
			name: "empty list ID is valid (event-based automation)",
			automation: func() *Automation {
				a := validAutomation()
				a.ListID = ""
				return a
			}(),
			wantErr: false,
		},
		{
			name: "nil trigger config",
			automation: func() *Automation {
				a := validAutomation()
				a.Trigger = nil
				return a
			}(),
			wantErr: true,
			errMsg:  "trigger configuration is required",
		},
		{
			name: "invalid trigger config",
			automation: func() *Automation {
				a := validAutomation()
				a.Trigger = &TimelineTriggerConfig{
					EventKind: "",
					Frequency: TriggerFrequencyOnce,
				}
				return a
			}(),
			wantErr: true,
			errMsg:  "event kind is required",
		},
		{
			name: "valid automation with nodes and valid root_node_id",
			automation: func() *Automation {
				a := validAutomation()
				a.Nodes = []*AutomationNode{
					{
						ID:           "node1",
						AutomationID: a.ID,
						Type:         NodeTypeTrigger,
						Config:       map[string]interface{}{},
					},
					{
						ID:           "node2",
						AutomationID: a.ID,
						Type:         NodeTypeDelay,
						Config:       map[string]interface{}{},
					},
				}
				a.RootNodeID = "node1"
				return a
			}(),
			wantErr: false,
		},
		{
			name: "empty nodes array is valid",
			automation: func() *Automation {
				a := validAutomation()
				a.Nodes = []*AutomationNode{}
				a.RootNodeID = ""
				return a
			}(),
			wantErr: false,
		},
		{
			name: "nil node in nodes array",
			automation: func() *Automation {
				a := validAutomation()
				a.Nodes = []*AutomationNode{nil}
				a.RootNodeID = "node1"
				return a
			}(),
			wantErr: true,
			errMsg:  "node at index 0 is nil",
		},
		{
			name: "invalid node in nodes array",
			automation: func() *Automation {
				a := validAutomation()
				a.Nodes = []*AutomationNode{
					{
						ID:           "", // invalid - empty ID
						AutomationID: a.ID,
						Type:         NodeTypeTrigger,
						Config:       map[string]interface{}{},
					},
				}
				a.RootNodeID = "node1"
				return a
			}(),
			wantErr: true,
			errMsg:  "id is required",
		},
		{
			name: "nodes present but empty root_node_id",
			automation: func() *Automation {
				a := validAutomation()
				a.Nodes = []*AutomationNode{
					{
						ID:           "node1",
						AutomationID: a.ID,
						Type:         NodeTypeTrigger,
						Config:       map[string]interface{}{},
					},
				}
				a.RootNodeID = ""
				return a
			}(),
			wantErr: true,
			errMsg:  "root_node_id is required when nodes are present",
		},
		{
			name: "root_node_id does not reference valid node",
			automation: func() *Automation {
				a := validAutomation()
				a.Nodes = []*AutomationNode{
					{
						ID:           "node1",
						AutomationID: a.ID,
						Type:         NodeTypeTrigger,
						Config:       map[string]interface{}{},
					},
				}
				a.RootNodeID = "nonexistent_node"
				return a
			}(),
			wantErr: true,
			errMsg:  "root_node_id nonexistent_node does not reference a valid node",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.automation.Validate()
			if tt.wantErr {
				assert.Error(t, err)
				assert.Contains(t, err.Error(), tt.errMsg)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func validAutomationNode() *AutomationNode {
	return &AutomationNode{
		ID:           "node123",
		AutomationID: "auto123",
		Type:         NodeTypeDelay,
		Config: map[string]interface{}{
			"duration": 24,
			"unit":     "hours",
		},
		Position:  NodePosition{X: 100, Y: 200},
		CreatedAt: time.Now(),
	}
}

func TestAutomationNode_Validate(t *testing.T) {
	tests := []struct {
		name    string
		node    *AutomationNode
		wantErr bool
		errMsg  string
	}{
		{
			name:    "valid node",
			node:    validAutomationNode(),
			wantErr: false,
		},
		{
			name: "valid node with next_node_id",
			node: func() *AutomationNode {
				n := validAutomationNode()
				nextID := "node456"
				n.NextNodeID = &nextID
				return n
			}(),
			wantErr: false,
		},
		{
			name: "empty ID",
			node: func() *AutomationNode {
				n := validAutomationNode()
				n.ID = ""
				return n
			}(),
			wantErr: true,
			errMsg:  "id is required",
		},
		{
			name: "ID too long",
			node: func() *AutomationNode {
				n := validAutomationNode()
				n.ID = string(make([]byte, 37))
				return n
			}(),
			wantErr: true,
			errMsg:  "id cannot exceed 36 characters",
		},
		{
			name: "empty automation ID",
			node: func() *AutomationNode {
				n := validAutomationNode()
				n.AutomationID = ""
				return n
			}(),
			wantErr: true,
			errMsg:  "automation_id is required",
		},
		{
			name: "invalid node type",
			node: func() *AutomationNode {
				n := validAutomationNode()
				n.Type = NodeType("invalid")
				return n
			}(),
			wantErr: true,
			errMsg:  "invalid node type",
		},
		{
			name: "nil config",
			node: func() *AutomationNode {
				n := validAutomationNode()
				n.Config = nil
				return n
			}(),
			wantErr: true,
			errMsg:  "config is required",
		},
		{
			name: "add_to_list node with valid active status",
			node: &AutomationNode{
				ID:           "node123",
				AutomationID: "auto123",
				Type:         NodeTypeAddToList,
				Config: map[string]interface{}{
					"list_id": "list123",
					"status":  "active",
				},
			},
			wantErr: false,
		},
		{
			name: "add_to_list node with invalid subscribed status",
			node: &AutomationNode{
				ID:           "node123",
				AutomationID: "auto123",
				Type:         NodeTypeAddToList,
				Config: map[string]interface{}{
					"list_id": "list123",
					"status":  "subscribed",
				},
			},
			wantErr: true,
			errMsg:  "invalid add_to_list status",
		},
		{
			name: "add_to_list node with invalid status is rejected even without a list",
			node: &AutomationNode{
				ID:           "node123",
				AutomationID: "auto123",
				Type:         NodeTypeAddToList,
				Config: map[string]interface{}{
					"status": "subscribed",
				},
			},
			wantErr: true,
			errMsg:  "invalid add_to_list status",
		},
		{
			name: "add_to_list draft without status is valid",
			node: &AutomationNode{
				ID:           "node123",
				AutomationID: "auto123",
				Type:         NodeTypeAddToList,
				Config: map[string]interface{}{
					"list_id": "",
				},
			},
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.node.Validate()
			if tt.wantErr {
				assert.Error(t, err)
				assert.Contains(t, err.Error(), tt.errMsg)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func validContactAutomation() *ContactAutomation {
	nodeID := "node123"
	return &ContactAutomation{
		ID:            "ca123",
		AutomationID:  "auto123",
		ContactID:     "7f9c2e4a-1b3d-4c5e-8f6a-0b1c2d3e4f5a",
		ContactEmail:  "test@example.com",
		CurrentNodeID: &nodeID,
		Status:        ContactAutomationStatusActive,
		EnteredAt:     time.Now(),
		Context:       map[string]interface{}{},
		RetryCount:    0,
		MaxRetries:    3,
	}
}

func TestContactAutomation_Validate(t *testing.T) {
	tests := []struct {
		name    string
		ca      *ContactAutomation
		wantErr bool
		errMsg  string
	}{
		{
			name:    "valid contact automation",
			ca:      validContactAutomation(),
			wantErr: false,
		},
		{
			name: "empty ID",
			ca: func() *ContactAutomation {
				ca := validContactAutomation()
				ca.ID = ""
				return ca
			}(),
			wantErr: true,
			errMsg:  "id is required",
		},
		{
			name: "empty automation ID",
			ca: func() *ContactAutomation {
				ca := validContactAutomation()
				ca.AutomationID = ""
				return ca
			}(),
			wantErr: true,
			errMsg:  "automation_id is required",
		},
		{
			name: "empty contact id",
			ca: func() *ContactAutomation {
				ca := validContactAutomation()
				ca.ContactID = ""
				return ca
			}(),
			wantErr: true,
			errMsg:  "contact_id is required",
		},
		{
			name: "contact id that is not a UUID",
			ca: func() *ContactAutomation {
				ca := validContactAutomation()
				ca.ContactID = "test@example.com"
				return ca
			}(),
			wantErr: true,
			errMsg:  "invalid contact_id format",
		},
		{
			// The email is read from the contact: a journey whose contact is gone has none.
			name: "empty contact email",
			ca: func() *ContactAutomation {
				ca := validContactAutomation()
				ca.ContactEmail = ""
				return ca
			}(),
			wantErr: false,
		},
		{
			name: "invalid status",
			ca: func() *ContactAutomation {
				ca := validContactAutomation()
				ca.Status = ContactAutomationStatus("invalid")
				return ca
			}(),
			wantErr: true,
			errMsg:  "invalid contact automation status",
		},
		{
			name: "negative retry count",
			ca: func() *ContactAutomation {
				ca := validContactAutomation()
				ca.RetryCount = -1
				return ca
			}(),
			wantErr: true,
			errMsg:  "retry_count cannot be negative",
		},
		{
			name: "negative max retries",
			ca: func() *ContactAutomation {
				ca := validContactAutomation()
				ca.MaxRetries = -1
				return ca
			}(),
			wantErr: true,
			errMsg:  "max_retries cannot be negative",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.ca.Validate()
			if tt.wantErr {
				assert.Error(t, err)
				assert.Contains(t, err.Error(), tt.errMsg)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func validNodeExecution() *NodeExecution {
	return &NodeExecution{
		ID:                  "entry123",
		ContactAutomationID: "ca123",
		NodeID:              "node123",
		NodeType:            NodeTypeEmail,
		Action:              NodeActionEntered,
		EnteredAt:           time.Now(),
		Output:              map[string]interface{}{},
	}
}

func TestNodeExecution_Validate(t *testing.T) {
	tests := []struct {
		name    string
		entry   *NodeExecution
		wantErr bool
		errMsg  string
	}{
		{
			name:    "valid entry",
			entry:   validNodeExecution(),
			wantErr: false,
		},
		{
			name: "valid entry with completed time",
			entry: func() *NodeExecution {
				e := validNodeExecution()
				completedAt := time.Now()
				e.CompletedAt = &completedAt
				durationMs := int64(100)
				e.DurationMs = &durationMs
				return e
			}(),
			wantErr: false,
		},
		{
			name: "empty ID",
			entry: func() *NodeExecution {
				e := validNodeExecution()
				e.ID = ""
				return e
			}(),
			wantErr: true,
			errMsg:  "id is required",
		},
		{
			name: "empty contact automation ID",
			entry: func() *NodeExecution {
				e := validNodeExecution()
				e.ContactAutomationID = ""
				return e
			}(),
			wantErr: true,
			errMsg:  "contact_automation_id is required",
		},
		{
			name: "empty node ID",
			entry: func() *NodeExecution {
				e := validNodeExecution()
				e.NodeID = ""
				return e
			}(),
			wantErr: true,
			errMsg:  "node_id is required",
		},
		{
			name: "invalid node type",
			entry: func() *NodeExecution {
				e := validNodeExecution()
				e.NodeType = NodeType("invalid")
				return e
			}(),
			wantErr: true,
			errMsg:  "invalid node type",
		},
		{
			name: "invalid action",
			entry: func() *NodeExecution {
				e := validNodeExecution()
				e.Action = NodeAction("invalid")
				return e
			}(),
			wantErr: true,
			errMsg:  "invalid node action",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.entry.Validate()
			if tt.wantErr {
				assert.Error(t, err)
				assert.Contains(t, err.Error(), tt.errMsg)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestAutomation_JSON(t *testing.T) {
	automation := validAutomation()
	automation.Stats = &AutomationStats{
		Enrolled:  100,
		Completed: 50,
		Exited:    10,
		Failed:    5,
	}

	// Marshal to JSON
	data, err := json.Marshal(automation)
	require.NoError(t, err)

	// Unmarshal back
	var decoded Automation
	err = json.Unmarshal(data, &decoded)
	require.NoError(t, err)

	assert.Equal(t, automation.ID, decoded.ID)
	assert.Equal(t, automation.Name, decoded.Name)
	assert.Equal(t, automation.Status, decoded.Status)
	assert.Equal(t, automation.ListID, decoded.ListID)
	assert.Equal(t, automation.Trigger.EventKind, decoded.Trigger.EventKind)
	assert.Equal(t, automation.Trigger.Frequency, decoded.Trigger.Frequency)
	assert.Equal(t, automation.Stats.Enrolled, decoded.Stats.Enrolled)
}

func TestAutomationNode_JSON(t *testing.T) {
	node := validAutomationNode()
	nextID := "node456"
	node.NextNodeID = &nextID

	// Marshal to JSON
	data, err := json.Marshal(node)
	require.NoError(t, err)

	// Unmarshal back
	var decoded AutomationNode
	err = json.Unmarshal(data, &decoded)
	require.NoError(t, err)

	assert.Equal(t, node.ID, decoded.ID)
	assert.Equal(t, node.AutomationID, decoded.AutomationID)
	assert.Equal(t, node.Type, decoded.Type)
	assert.Equal(t, *node.NextNodeID, *decoded.NextNodeID)
	assert.Equal(t, node.Position.X, decoded.Position.X)
	assert.Equal(t, node.Position.Y, decoded.Position.Y)
}

func TestNodePosition_JSON(t *testing.T) {
	pos := NodePosition{X: 150, Y: 250}

	data, err := json.Marshal(pos)
	require.NoError(t, err)

	var decoded NodePosition
	err = json.Unmarshal(data, &decoded)
	require.NoError(t, err)

	assert.Equal(t, pos.X, decoded.X)
	assert.Equal(t, pos.Y, decoded.Y)
}

func TestDelayNodeConfig_Validate(t *testing.T) {
	tests := []struct {
		name    string
		config  DelayNodeConfig
		wantErr bool
		errMsg  string
	}{
		{
			name:    "valid config - hours",
			config:  DelayNodeConfig{Duration: 24, Unit: "hours"},
			wantErr: false,
		},
		{
			name:    "valid config - minutes",
			config:  DelayNodeConfig{Duration: 30, Unit: "minutes"},
			wantErr: false,
		},
		{
			name:    "valid config - days",
			config:  DelayNodeConfig{Duration: 7, Unit: "days"},
			wantErr: false,
		},
		{
			name:    "zero duration",
			config:  DelayNodeConfig{Duration: 0, Unit: "hours"},
			wantErr: true,
			errMsg:  "duration must be positive",
		},
		{
			name:    "negative duration",
			config:  DelayNodeConfig{Duration: -1, Unit: "hours"},
			wantErr: true,
			errMsg:  "duration must be positive",
		},
		{
			name:    "invalid unit",
			config:  DelayNodeConfig{Duration: 1, Unit: "weeks"},
			wantErr: true,
			errMsg:  "invalid unit",
		},
		{
			name:    "empty unit",
			config:  DelayNodeConfig{Duration: 1, Unit: ""},
			wantErr: true,
			errMsg:  "invalid unit",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.config.Validate()
			if tt.wantErr {
				assert.Error(t, err)
				assert.Contains(t, err.Error(), tt.errMsg)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestEmailNodeConfig_Validate(t *testing.T) {
	tests := []struct {
		name    string
		config  EmailNodeConfig
		wantErr bool
		errMsg  string
	}{
		{
			name:    "valid config",
			config:  EmailNodeConfig{TemplateID: "tmpl123"},
			wantErr: false,
		},
		{
			name: "valid config with overrides",
			config: EmailNodeConfig{
				TemplateID:      "tmpl123",
				SubjectOverride: automationStringPtr("Custom Subject"),
				FromOverride:    automationStringPtr("custom@example.com"),
			},
			wantErr: false,
		},
		{
			name: "valid config with integration_id override",
			config: EmailNodeConfig{
				TemplateID:    "tmpl123",
				IntegrationID: automationStringPtr("integration456"),
			},
			wantErr: false,
		},
		{
			name: "valid config with empty integration_id",
			config: EmailNodeConfig{
				TemplateID:    "tmpl123",
				IntegrationID: automationStringPtr(""),
			},
			wantErr: false,
		},
		{
			name:    "empty template ID",
			config:  EmailNodeConfig{TemplateID: ""},
			wantErr: true,
			errMsg:  "template_id is required",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.config.Validate()
			if tt.wantErr {
				assert.Error(t, err)
				assert.Contains(t, err.Error(), tt.errMsg)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestAddToListNodeConfig_Validate(t *testing.T) {
	tests := []struct {
		name    string
		config  AddToListNodeConfig
		wantErr bool
		errMsg  string
	}{
		{
			name:    "valid config - active status",
			config:  AddToListNodeConfig{ListID: "list123", Status: "active"},
			wantErr: false,
		},
		{
			name:    "valid config - pending status",
			config:  AddToListNodeConfig{ListID: "list123", Status: "pending"},
			wantErr: false,
		},
		{
			name:    "empty list ID",
			config:  AddToListNodeConfig{ListID: "", Status: "active"},
			wantErr: true,
			errMsg:  "list_id is required",
		},
		{
			name:    "invalid status - subscribed is not valid",
			config:  AddToListNodeConfig{ListID: "list123", Status: "subscribed"},
			wantErr: true,
			errMsg:  "invalid status: subscribed",
		},
		{
			name:    "invalid status - unknown",
			config:  AddToListNodeConfig{ListID: "list123", Status: "invalid"},
			wantErr: true,
			errMsg:  "invalid status",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.config.Validate()
			if tt.wantErr {
				assert.Error(t, err)
				assert.Contains(t, err.Error(), tt.errMsg)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestRemoveFromListNodeConfig_Validate(t *testing.T) {
	tests := []struct {
		name    string
		config  RemoveFromListNodeConfig
		wantErr bool
		errMsg  string
	}{
		{
			name:    "valid config",
			config:  RemoveFromListNodeConfig{ListID: "list123"},
			wantErr: false,
		},
		{
			name:    "empty list ID",
			config:  RemoveFromListNodeConfig{ListID: ""},
			wantErr: true,
			errMsg:  "list_id is required",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.config.Validate()
			if tt.wantErr {
				assert.Error(t, err)
				assert.Contains(t, err.Error(), tt.errMsg)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestListStatusBranchNodeConfig_Validate(t *testing.T) {
	tests := []struct {
		name    string
		config  ListStatusBranchNodeConfig
		wantErr bool
		errMsg  string
	}{
		{
			name: "valid config with all branches",
			config: ListStatusBranchNodeConfig{
				ListID:          "list123",
				NotInListNodeID: "node1",
				ActiveNodeID:    "node2",
				NonActiveNodeID: "node3",
			},
			wantErr: false,
		},
		{
			name: "valid config with only not_in_list branch",
			config: ListStatusBranchNodeConfig{
				ListID:          "list123",
				NotInListNodeID: "node1",
			},
			wantErr: false,
		},
		{
			name: "valid config with only active branch",
			config: ListStatusBranchNodeConfig{
				ListID:       "list123",
				ActiveNodeID: "node1",
			},
			wantErr: false,
		},
		{
			name: "valid config with only non_active branch",
			config: ListStatusBranchNodeConfig{
				ListID:          "list123",
				NonActiveNodeID: "node1",
			},
			wantErr: false,
		},
		{
			name:    "empty list ID",
			config:  ListStatusBranchNodeConfig{ListID: "", NotInListNodeID: "node1"},
			wantErr: true,
			errMsg:  "list_id is required",
		},
		{
			name:    "no branch targets",
			config:  ListStatusBranchNodeConfig{ListID: "list123"},
			wantErr: true,
			errMsg:  "at least one branch must have a target node",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.config.Validate()
			if tt.wantErr {
				assert.Error(t, err)
				assert.Contains(t, err.Error(), tt.errMsg)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestNodeType_IsValid_ListStatusBranch(t *testing.T) {
	assert.True(t, NodeTypeListStatusBranch.IsValid())
}

// Helper function - using automationStringPtr to avoid conflict with other test files
func automationStringPtr(s string) *string {
	return &s
}

func TestAutomation_HasEmailNodeRestriction(t *testing.T) {
	tests := []struct {
		name   string
		listID string
		want   bool
	}{
		{
			name:   "empty list ID - email nodes restricted",
			listID: "",
			want:   true,
		},
		{
			name:   "list ID set - email nodes allowed",
			listID: "list123",
			want:   false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := validAutomation()
			a.ListID = tt.listID
			assert.Equal(t, tt.want, a.HasEmailNodeRestriction())
		})
	}
}

func TestAutomationNode_ValidateForAutomation(t *testing.T) {
	tests := []struct {
		name       string
		node       *AutomationNode
		automation *Automation
		wantErr    bool
		errMsg     string
	}{
		{
			name: "email node with list ID - valid",
			node: func() *AutomationNode {
				n := validAutomationNode()
				n.Type = NodeTypeEmail
				n.Config = map[string]interface{}{"template_id": "tpl123"}
				return n
			}(),
			automation: validAutomation(), // has list_id
			wantErr:    false,
		},
		{
			name: "email node without list ID - invalid",
			node: func() *AutomationNode {
				n := validAutomationNode()
				n.Type = NodeTypeEmail
				n.Config = map[string]interface{}{"template_id": "tpl123"}
				return n
			}(),
			automation: func() *Automation {
				a := validAutomation()
				a.ListID = ""
				return a
			}(),
			wantErr: true,
			errMsg:  "email nodes require a list to be configured",
		},
		{
			name: "delay node without list ID - valid",
			node: func() *AutomationNode {
				n := validAutomationNode()
				n.Type = NodeTypeDelay
				return n
			}(),
			automation: func() *Automation {
				a := validAutomation()
				a.ListID = ""
				return a
			}(),
			wantErr: false,
		},
		{
			name: "branch node without list ID - valid",
			node: func() *AutomationNode {
				n := validAutomationNode()
				n.Type = NodeTypeBranch
				return n
			}(),
			automation: func() *Automation {
				a := validAutomation()
				a.ListID = ""
				return a
			}(),
			wantErr: false,
		},
		{
			name: "filter node without list ID - valid",
			node: func() *AutomationNode {
				n := validAutomationNode()
				n.Type = NodeTypeFilter
				return n
			}(),
			automation: func() *Automation {
				a := validAutomation()
				a.ListID = ""
				return a
			}(),
			wantErr: false,
		},
		{
			name: "add_to_list node without list ID - valid",
			node: func() *AutomationNode {
				n := validAutomationNode()
				n.Type = NodeTypeAddToList
				return n
			}(),
			automation: func() *Automation {
				a := validAutomation()
				a.ListID = ""
				return a
			}(),
			wantErr: false,
		},
		{
			name: "remove_from_list node without list ID - valid",
			node: func() *AutomationNode {
				n := validAutomationNode()
				n.Type = NodeTypeRemoveFromList
				return n
			}(),
			automation: func() *Automation {
				a := validAutomation()
				a.ListID = ""
				return a
			}(),
			wantErr: false,
		},
		{
			name: "invalid node - propagates validation error",
			node: func() *AutomationNode {
				n := validAutomationNode()
				n.ID = "" // Invalid node
				return n
			}(),
			automation: validAutomation(),
			wantErr:    true,
			errMsg:     "id is required",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.node.ValidateForAutomation(tt.automation)
			if tt.wantErr {
				assert.Error(t, err)
				assert.Contains(t, err.Error(), tt.errMsg)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestHasEmailNodes(t *testing.T) {
	tests := []struct {
		name  string
		nodes []*AutomationNode
		want  bool
	}{
		{
			name:  "nil nodes",
			nodes: nil,
			want:  false,
		},
		{
			name:  "empty nodes",
			nodes: []*AutomationNode{},
			want:  false,
		},
		{
			name: "only non-email nodes",
			nodes: []*AutomationNode{
				{Type: NodeTypeDelay},
				{Type: NodeTypeBranch},
				{Type: NodeTypeFilter},
			},
			want: false,
		},
		{
			name: "has email node",
			nodes: []*AutomationNode{
				{Type: NodeTypeDelay},
				{Type: NodeTypeEmail},
				{Type: NodeTypeBranch},
			},
			want: true,
		},
		{
			name: "only email node",
			nodes: []*AutomationNode{
				{Type: NodeTypeEmail},
			},
			want: true,
		},
		{
			name: "multiple email nodes",
			nodes: []*AutomationNode{
				{Type: NodeTypeEmail},
				{Type: NodeTypeDelay},
				{Type: NodeTypeEmail},
			},
			want: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, HasEmailNodes(tt.nodes))
		})
	}
}

// RequiredListIDs decides which list references hold a list while the automation is live, and
// which lists must exist for it to go live. Each reference is in or out for what the step does
// at run time once its list is deleted.
func TestAutomation_RequiredListIDs(t *testing.T) {
	listID := func(id string) *string { return &id }
	node := func(nodeType NodeType, config map[string]interface{}) *AutomationNode {
		return &AutomationNode{Type: nodeType, Config: config}
	}
	customTrigger := &TimelineTriggerConfig{EventKind: "custom_event", Frequency: TriggerFrequencyEveryTime}
	inList := &TreeNode{Kind: "leaf", Leaf: &TreeNodeLeaf{
		Source:      "contact_lists",
		ContactList: &ContactListCondition{Operator: "in", ListID: "conditions"},
	}}

	tests := []struct {
		name       string
		automation Automation
		want       []string
	}{
		{
			name: "its own list, when it sends email",
			automation: Automation{ListID: "own", Trigger: customTrigger, Nodes: []*AutomationNode{
				node(NodeTypeTrigger, map[string]interface{}{}),
				node(NodeTypeEmail, map[string]interface{}{"template_id": "tpl"}),
			}},
			want: []string{"own"},
		},
		{
			name: "not its own list when it sends no email, since nothing reads it",
			automation: Automation{ListID: "own", Trigger: customTrigger, Nodes: []*AutomationNode{
				node(NodeTypeTrigger, map[string]interface{}{}),
				node(NodeTypeDelay, map[string]interface{}{"duration": 1, "unit": "days"}),
			}},
		},
		{
			name: "the list a list event triggers on",
			automation: Automation{Trigger: &TimelineTriggerConfig{
				EventKind: "list.removed", ListID: listID("watched"), Frequency: TriggerFrequencyEveryTime,
			}},
			want: []string{"watched"},
		},
		{
			name: "not a list id on a trigger that is not a list event, which the trigger ignores",
			automation: Automation{Trigger: &TimelineTriggerConfig{
				EventKind: "custom_event", ListID: listID("ignored"), Frequency: TriggerFrequencyEveryTime,
			}},
		},
		{
			name: "the list an add-to-list step writes to",
			automation: Automation{Trigger: customTrigger, Nodes: []*AutomationNode{
				node(NodeTypeAddToList, map[string]interface{}{"list_id": "target", "status": "active"}),
			}},
			want: []string{"target"},
		},
		{
			name: "not the lists that are only read or removed from",
			automation: Automation{Trigger: &TimelineTriggerConfig{
				EventKind: "custom_event", Frequency: TriggerFrequencyEveryTime, Conditions: inList,
			}, Nodes: []*AutomationNode{
				node(NodeTypeRemoveFromList, map[string]interface{}{"list_id": "removed-from"}),
				node(NodeTypeListStatusBranch, map[string]interface{}{"list_id": "branched-on", "active_node_id": "next"}),
				node(NodeTypeFilter, map[string]interface{}{"conditions": inList}),
				node(NodeTypeBranch, map[string]interface{}{"paths": []interface{}{map[string]interface{}{"conditions": inList}}}),
			}},
		},
		{
			name: "each list once, in the order the automation first names it",
			automation: Automation{
				ListID: "own",
				Trigger: &TimelineTriggerConfig{
					EventKind: "list.subscribed", ListID: listID("watched"), Frequency: TriggerFrequencyEveryTime,
				},
				Nodes: []*AutomationNode{
					node(NodeTypeAddToList, map[string]interface{}{"list_id": "target", "status": "active"}),
					node(NodeTypeEmail, map[string]interface{}{"template_id": "tpl"}),
					node(NodeTypeAddToList, map[string]interface{}{"list_id": "own", "status": "active"}),
					node(NodeTypeAddToList, map[string]interface{}{"list_id": "watched", "status": "pending"}),
				},
			},
			want: []string{"own", "watched", "target"},
		},
		{
			name: "nothing for an add-to-list step with no list picked, or a malformed one",
			automation: Automation{Trigger: customTrigger, Nodes: []*AutomationNode{
				node(NodeTypeAddToList, map[string]interface{}{"list_id": "", "status": "active"}),
				node(NodeTypeAddToList, map[string]interface{}{"status": "active"}),
				node(NodeTypeAddToList, map[string]interface{}{"list_id": 42, "status": "active"}),
			}},
		},
		{
			name: "nothing, without a panic, for a stored row with no trigger, a null node or no config",
			automation: Automation{ListID: "own", Nodes: []*AutomationNode{
				nil,
				{Type: NodeTypeAddToList},
			}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.automation.RequiredListIDs())
		})
	}

	// The list deletion decodes the stored row the way the repository does, where a node's
	// config comes back as a generic map.
	t.Run("read from a stored row", func(t *testing.T) {
		var nodes []*AutomationNode
		require.NoError(t, json.Unmarshal([]byte(`[
			{"id": "a", "type": "add_to_list", "config": {"list_id": "target", "status": "active"}},
			{"id": "e", "type": "email", "config": {"template_id": "tpl"}}
		]`), &nodes))
		var trigger *TimelineTriggerConfig
		require.NoError(t, json.Unmarshal([]byte(`{"event_kind": "list.confirmed", "list_id": "watched", "frequency": "once"}`), &trigger))

		stored := Automation{ListID: "own", Trigger: trigger, Nodes: nodes}
		assert.Equal(t, []string{"own", "watched", "target"}, stored.RequiredListIDs())
	})
}

func validABTestVariant() ABTestVariant {
	return ABTestVariant{
		ID:         "A",
		Name:       "Control",
		Weight:     50,
		NextNodeID: "node_a",
	}
}

func TestABTestVariant_Validate(t *testing.T) {
	tests := []struct {
		name    string
		variant ABTestVariant
		wantErr bool
		errMsg  string
	}{
		{
			name:    "valid variant",
			variant: validABTestVariant(),
			wantErr: false,
		},
		{
			name: "empty ID",
			variant: func() ABTestVariant {
				v := validABTestVariant()
				v.ID = ""
				return v
			}(),
			wantErr: true,
			errMsg:  "variant id is required",
		},
		{
			name: "empty name",
			variant: func() ABTestVariant {
				v := validABTestVariant()
				v.Name = ""
				return v
			}(),
			wantErr: true,
			errMsg:  "variant name is required",
		},
		{
			name: "weight too low (0)",
			variant: func() ABTestVariant {
				v := validABTestVariant()
				v.Weight = 0
				return v
			}(),
			wantErr: true,
			errMsg:  "variant weight must be between 1 and 100",
		},
		{
			name: "weight negative",
			variant: func() ABTestVariant {
				v := validABTestVariant()
				v.Weight = -1
				return v
			}(),
			wantErr: true,
			errMsg:  "variant weight must be between 1 and 100",
		},
		{
			name: "weight too high (101)",
			variant: func() ABTestVariant {
				v := validABTestVariant()
				v.Weight = 101
				return v
			}(),
			wantErr: true,
			errMsg:  "variant weight must be between 1 and 100",
		},
		{
			name: "weight at minimum (1)",
			variant: func() ABTestVariant {
				v := validABTestVariant()
				v.Weight = 1
				return v
			}(),
			wantErr: false,
		},
		{
			name: "weight at maximum (100)",
			variant: func() ABTestVariant {
				v := validABTestVariant()
				v.Weight = 100
				return v
			}(),
			wantErr: false,
		},
		{
			name: "empty next_node_id",
			variant: func() ABTestVariant {
				v := validABTestVariant()
				v.NextNodeID = ""
				return v
			}(),
			wantErr: true,
			errMsg:  "variant next_node_id is required",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.variant.Validate()
			if tt.wantErr {
				assert.Error(t, err)
				assert.Contains(t, err.Error(), tt.errMsg)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func validABTestNodeConfig() ABTestNodeConfig {
	return ABTestNodeConfig{
		Variants: []ABTestVariant{
			{ID: "A", Name: "Control", Weight: 50, NextNodeID: "node_a"},
			{ID: "B", Name: "Variant B", Weight: 50, NextNodeID: "node_b"},
		},
	}
}

func TestAutomation_DeletedAt(t *testing.T) {
	t.Run("automation with DeletedAt nil is not deleted", func(t *testing.T) {
		a := validAutomation()
		assert.Nil(t, a.DeletedAt)
	})

	t.Run("automation with DeletedAt set is deleted", func(t *testing.T) {
		a := validAutomation()
		now := time.Now()
		a.DeletedAt = &now
		assert.NotNil(t, a.DeletedAt)
		assert.Equal(t, now, *a.DeletedAt)
	})

	t.Run("automation with DeletedAt serializes to JSON correctly", func(t *testing.T) {
		a := validAutomation()
		now := time.Now().UTC().Truncate(time.Second)
		a.DeletedAt = &now

		// Marshal to JSON
		data, err := json.Marshal(a)
		require.NoError(t, err)

		// Unmarshal back
		var decoded Automation
		err = json.Unmarshal(data, &decoded)
		require.NoError(t, err)

		assert.NotNil(t, decoded.DeletedAt)
		assert.Equal(t, now.Unix(), decoded.DeletedAt.Unix())
	})

	t.Run("automation without DeletedAt omits field in JSON", func(t *testing.T) {
		a := validAutomation()
		a.DeletedAt = nil

		data, err := json.Marshal(a)
		require.NoError(t, err)

		// Check that deleted_at is not in the JSON
		assert.NotContains(t, string(data), "deleted_at")
	})
}

func TestAutomationFilter_IncludeDeleted(t *testing.T) {
	t.Run("default filter excludes deleted", func(t *testing.T) {
		filter := AutomationFilter{}
		assert.False(t, filter.IncludeDeleted)
	})

	t.Run("filter with IncludeDeleted true includes deleted", func(t *testing.T) {
		filter := AutomationFilter{
			IncludeDeleted: true,
		}
		assert.True(t, filter.IncludeDeleted)
	})

	t.Run("filter combines with other options", func(t *testing.T) {
		filter := AutomationFilter{
			Status:         []AutomationStatus{AutomationStatusLive},
			ListID:         "list123",
			IncludeDeleted: true,
			Limit:          10,
			Offset:         5,
		}
		assert.True(t, filter.IncludeDeleted)
		assert.Equal(t, []AutomationStatus{AutomationStatusLive}, filter.Status)
		assert.Equal(t, "list123", filter.ListID)
		assert.Equal(t, 10, filter.Limit)
		assert.Equal(t, 5, filter.Offset)
	})
}

func TestABTestNodeConfig_Validate(t *testing.T) {
	tests := []struct {
		name    string
		config  ABTestNodeConfig
		wantErr bool
		errMsg  string
	}{
		{
			name:    "valid config with 2 variants",
			config:  validABTestNodeConfig(),
			wantErr: false,
		},
		{
			name: "valid config with 3 variants",
			config: ABTestNodeConfig{
				Variants: []ABTestVariant{
					{ID: "A", Name: "Control", Weight: 33, NextNodeID: "node_a"},
					{ID: "B", Name: "Variant B", Weight: 33, NextNodeID: "node_b"},
					{ID: "C", Name: "Variant C", Weight: 34, NextNodeID: "node_c"},
				},
			},
			wantErr: false,
		},
		{
			name: "valid config with unequal weights",
			config: ABTestNodeConfig{
				Variants: []ABTestVariant{
					{ID: "A", Name: "Control", Weight: 90, NextNodeID: "node_a"},
					{ID: "B", Name: "Variant B", Weight: 10, NextNodeID: "node_b"},
				},
			},
			wantErr: false,
		},
		{
			name: "less than 2 variants - empty",
			config: ABTestNodeConfig{
				Variants: []ABTestVariant{},
			},
			wantErr: true,
			errMsg:  "at least 2 variants are required",
		},
		{
			name: "less than 2 variants - only 1",
			config: ABTestNodeConfig{
				Variants: []ABTestVariant{
					{ID: "A", Name: "Control", Weight: 100, NextNodeID: "node_a"},
				},
			},
			wantErr: true,
			errMsg:  "at least 2 variants are required",
		},
		{
			name: "weights don't sum to 100 - too low",
			config: ABTestNodeConfig{
				Variants: []ABTestVariant{
					{ID: "A", Name: "Control", Weight: 40, NextNodeID: "node_a"},
					{ID: "B", Name: "Variant B", Weight: 40, NextNodeID: "node_b"},
				},
			},
			wantErr: true,
			errMsg:  "variant weights must sum to 100, got 80",
		},
		{
			name: "weights don't sum to 100 - too high",
			config: ABTestNodeConfig{
				Variants: []ABTestVariant{
					{ID: "A", Name: "Control", Weight: 60, NextNodeID: "node_a"},
					{ID: "B", Name: "Variant B", Weight: 60, NextNodeID: "node_b"},
				},
			},
			wantErr: true,
			errMsg:  "variant weights must sum to 100, got 120",
		},
		{
			name: "duplicate variant IDs",
			config: ABTestNodeConfig{
				Variants: []ABTestVariant{
					{ID: "A", Name: "Control", Weight: 50, NextNodeID: "node_a"},
					{ID: "A", Name: "Variant B", Weight: 50, NextNodeID: "node_b"},
				},
			},
			wantErr: true,
			errMsg:  "duplicate variant id: A",
		},
		{
			name: "invalid variant in config",
			config: ABTestNodeConfig{
				Variants: []ABTestVariant{
					{ID: "A", Name: "Control", Weight: 50, NextNodeID: "node_a"},
					{ID: "", Name: "Variant B", Weight: 50, NextNodeID: "node_b"}, // invalid - empty ID
				},
			},
			wantErr: true,
			errMsg:  "variant 1: variant id is required",
		},
		{
			name: "variant with invalid weight",
			config: ABTestNodeConfig{
				Variants: []ABTestVariant{
					{ID: "A", Name: "Control", Weight: 50, NextNodeID: "node_a"},
					{ID: "B", Name: "Variant B", Weight: 0, NextNodeID: "node_b"}, // invalid - weight 0
				},
			},
			wantErr: true,
			errMsg:  "variant 1: variant weight must be between 1 and 100",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.config.Validate()
			if tt.wantErr {
				assert.Error(t, err)
				assert.Contains(t, err.Error(), tt.errMsg)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

// TestTimelineTriggerConfig_Validate_Conditions drives the condition tree from raw JSON
// rather than struct literals: the console sends JSON, and a struct literal cannot express
// an absent field (a missing "kind", an empty "leaves" array) the way a client can.
func TestTimelineTriggerConfig_Validate_Conditions(t *testing.T) {
	tests := []struct {
		name    string
		body    string
		wantErr bool
		errMsg  string
	}{
		{
			name:    "conditions omitted entirely",
			body:    `{"event_kind":"contact.created","frequency":"once"}`,
			wantErr: false,
		},
		{
			name:    "conditions explicitly null",
			body:    `{"event_kind":"contact.created","frequency":"once","conditions":null}`,
			wantErr: false,
		},
		{
			name: "valid contacts leaf",
			body: `{"event_kind":"contact.created","frequency":"once","conditions":{
				"kind":"leaf",
				"leaf":{"source":"contacts","contact":{"filters":[
					{"field_name":"country","field_type":"string","operator":"equals","string_values":["US"]}
				]}}
			}}`,
			wantErr: false,
		},
		{
			name: "valid branch of two leaves",
			body: `{"event_kind":"contact.created","frequency":"once","conditions":{
				"kind":"branch",
				"branch":{"operator":"and","leaves":[
					{"kind":"leaf","leaf":{"source":"contacts","contact":{"filters":[
						{"field_name":"country","field_type":"string","operator":"equals","string_values":["US"]}
					]}}},
					{"kind":"leaf","leaf":{"source":"contact_lists","contact_list":{"operator":"in","list_id":"list123"}}}
				]}
			}}`,
			wantErr: false,
		},
		{
			name: "branch with zero leaves",
			body: `{"event_kind":"contact.created","frequency":"once","conditions":{
				"kind":"branch",
				"branch":{"operator":"and","leaves":[]}
			}}`,
			wantErr: true,
			errMsg:  "invalid trigger conditions: branch must have at least one leaf",
		},
		{
			name: "branch with leaves key omitted",
			body: `{"event_kind":"contact.created","frequency":"once","conditions":{
				"kind":"branch",
				"branch":{"operator":"and"}
			}}`,
			wantErr: true,
			errMsg:  "invalid trigger conditions: branch must have at least one leaf",
		},
		{
			name: "leaf with unsupported source",
			body: `{"event_kind":"contact.created","frequency":"once","conditions":{
				"kind":"leaf",
				"leaf":{"source":"orders"}
			}}`,
			wantErr: true,
			errMsg:  "invalid trigger conditions: invalid source: orders",
		},
		{
			name: "leaf with source omitted",
			body: `{"event_kind":"contact.created","frequency":"once","conditions":{
				"kind":"leaf",
				"leaf":{}
			}}`,
			wantErr: true,
			errMsg:  "invalid trigger conditions: leaf must have 'source' field",
		},
		{
			name: "tree node with empty kind",
			body: `{"event_kind":"contact.created","frequency":"once","conditions":{
				"kind":"",
				"leaf":{"source":"contacts","contact":{"filters":[
					{"field_name":"country","field_type":"string","operator":"equals","string_values":["US"]}
				]}}
			}}`,
			wantErr: true,
			errMsg:  "invalid trigger conditions: tree node must have 'kind' field",
		},
		{
			name: "tree node with kind omitted",
			body: `{"event_kind":"contact.created","frequency":"once","conditions":{
				"leaf":{"source":"contacts","contact":{"filters":[
					{"field_name":"country","field_type":"string","operator":"equals","string_values":["US"]}
				]}}
			}}`,
			wantErr: true,
			errMsg:  "invalid trigger conditions: tree node must have 'kind' field",
		},
		{
			name: "nested branch leaf is validated too",
			body: `{"event_kind":"contact.created","frequency":"once","conditions":{
				"kind":"branch",
				"branch":{"operator":"or","leaves":[
					{"kind":"leaf","leaf":{"source":"contacts","contact":{"filters":[
						{"field_name":"country","field_type":"string","operator":"equals","string_values":["US"]}
					]}}},
					{"kind":"leaf","leaf":{"source":"contacts","contact":{"filters":[
						{"field_type":"string","operator":"equals","string_values":["US"]}
					]}}}
				]}
			}}`,
			wantErr: true,
			errMsg:  "invalid trigger conditions: branch leaf 1: filter 0: filter must have 'field_name'",
		},
		{
			name: "leaf declaring a source without its payload",
			body: `{"event_kind":"contact.created","frequency":"once","conditions":{
				"kind":"leaf",
				"leaf":{"source":"contacts"}
			}}`,
			wantErr: true,
			errMsg:  "invalid trigger conditions: leaf with source 'contacts' must have 'contact' field",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var cfg TimelineTriggerConfig
			require.NoError(t, json.Unmarshal([]byte(tt.body), &cfg))

			err := cfg.Validate()
			if tt.wantErr {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.errMsg)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

// TestAutomation_Validate_TriggerConditions checks that a malformed condition tree fails the
// whole automation: Automation.Validate is what the service calls before flipping to live.
func TestAutomation_Validate_TriggerConditions(t *testing.T) {
	const automationTemplate = `{
		"id":"auto123",
		"workspace_id":"ws123",
		"name":"Welcome Series",
		"status":"draft",
		"list_id":"list123",
		"root_node_id":"node123",
		"trigger":{"event_kind":"contact.created","frequency":"once","conditions":%s}
	}`

	t.Run("valid conditions pass", func(t *testing.T) {
		body := fmt.Sprintf(automationTemplate, `{
			"kind":"leaf",
			"leaf":{"source":"contacts","contact":{"filters":[
				{"field_name":"country","field_type":"string","operator":"equals","string_values":["US"]}
			]}}
		}`)

		var automation Automation
		require.NoError(t, json.Unmarshal([]byte(body), &automation))
		assert.NoError(t, automation.Validate())
	})

	t.Run("invalid conditions surface through Automation.Validate", func(t *testing.T) {
		body := fmt.Sprintf(automationTemplate, `{"kind":"branch","branch":{"operator":"and","leaves":[]}}`)

		var automation Automation
		require.NoError(t, json.Unmarshal([]byte(body), &automation))

		err := automation.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid trigger conditions")
		assert.Contains(t, err.Error(), "branch must have at least one leaf")
	})

	t.Run("null conditions pass", func(t *testing.T) {
		body := fmt.Sprintf(automationTemplate, `null`)

		var automation Automation
		require.NoError(t, json.Unmarshal([]byte(body), &automation))
		assert.NoError(t, automation.Validate())
	})
}

// Every node config type carries the optional canvas description through an embedded struct rather
// than a repeated field. Embedding only does the right thing because encoding/json flattens an
// anonymous field: were it nested under "NodeConfigDescription", the key the console actually writes
// would be dropped silently, on every node type at once.
func TestNodeConfigDescription_JSONRoundTrip(t *testing.T) {
	const description = "Welcome - day 1"

	delay := &DelayNodeConfig{}
	email := &EmailNodeConfig{}
	branch := &BranchNodeConfig{}
	filter := &FilterNodeConfig{}
	addToList := &AddToListNodeConfig{}
	removeFromList := &RemoveFromListNodeConfig{}
	listStatus := &ListStatusBranchNodeConfig{}
	abTest := &ABTestNodeConfig{}
	webhook := &WebhookNodeConfig{}

	tests := []struct {
		name string
		into interface{}
		body string
		got  func() string
		zero interface{}
	}{
		{"delay", delay, `{"description":%q,"duration":2,"unit":"days"}`, func() string { return delay.Description }, DelayNodeConfig{}},
		{"email", email, `{"description":%q,"template_id":"tmpl123"}`, func() string { return email.Description }, EmailNodeConfig{}},
		{"branch", branch, `{"description":%q,"paths":[],"default_path_id":"a"}`, func() string { return branch.Description }, BranchNodeConfig{}},
		{"filter", filter, `{"description":%q,"conditions":null,"continue_node_id":"a","exit_node_id":"b"}`, func() string { return filter.Description }, FilterNodeConfig{}},
		{"add_to_list", addToList, `{"description":%q,"list_id":"list123","status":"active"}`, func() string { return addToList.Description }, AddToListNodeConfig{}},
		{"remove_from_list", removeFromList, `{"description":%q,"list_id":"list123"}`, func() string { return removeFromList.Description }, RemoveFromListNodeConfig{}},
		{"list_status_branch", listStatus, `{"description":%q,"list_id":"list123"}`, func() string { return listStatus.Description }, ListStatusBranchNodeConfig{}},
		{"ab_test", abTest, `{"description":%q,"variants":[]}`, func() string { return abTest.Description }, ABTestNodeConfig{}},
		{"webhook", webhook, `{"description":%q,"url":"https://example.com"}`, func() string { return webhook.Description }, WebhookNodeConfig{}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := fmt.Sprintf(tt.body, description)
			require.NoError(t, json.Unmarshal([]byte(body), tt.into))
			assert.Equal(t, description, tt.got())

			// A node the author never described must not gain an empty key: the console omits it
			// rather than sending "", and a stored config should round-trip unchanged.
			encoded, err := json.Marshal(tt.zero)
			require.NoError(t, err)
			assert.NotContains(t, string(encoded), `"description"`)
		})
	}
}

// The filter node shipped with this key before every other node type had it, so its stored shape has
// to keep decoding exactly as before - description alongside a real condition tree.
func TestFilterNodeConfig_DescriptionWithConditions(t *testing.T) {
	body := `{
		"description": "Active users only",
		"conditions": {"kind": "branch", "branch": {"operator": "and", "leaves": [
			{"kind": "leaf", "leaf": {"table": "contacts", "filters": [
				{"field_name": "email", "field_type": "string", "operator": "is_set"}
			]}}
		]}},
		"continue_node_id": "node-yes",
		"exit_node_id": "node-no"
	}`

	var config FilterNodeConfig
	require.NoError(t, json.Unmarshal([]byte(body), &config))

	assert.Equal(t, "Active users only", config.Description)
	require.NotNil(t, config.Conditions)
	assert.Equal(t, "branch", config.Conditions.Kind)
	assert.Equal(t, "node-yes", config.ContinueNodeID)
	assert.Equal(t, "node-no", config.ExitNodeID)
}

// The wire contract behind a live automation losing its reply detection: exit_on_reply has
// two meaningful values and an update replaces the whole row, so the decode is the last
// place that can tell an absent key from a deliberate "off".
func TestAutomation_ExitOnReplySpecified(t *testing.T) {
	decode := func(t *testing.T, body string) *Automation {
		t.Helper()
		var automation Automation
		require.NoError(t, json.Unmarshal([]byte(body), &automation))
		return &automation
	}

	t.Run("key absent", func(t *testing.T) {
		automation := decode(t, `{"id":"auto-1","name":"Welcome"}`)
		assert.False(t, automation.ExitOnReplySpecified())
		assert.False(t, automation.ExitOnReply, "an absent key still decodes to the zero value; what changes is that it is now known to be one")
	})

	t.Run("key null - read as absent", func(t *testing.T) {
		automation := decode(t, `{"id":"auto-1","exit_on_reply":null}`)
		assert.False(t, automation.ExitOnReplySpecified(), "there is no bool a null could have meant")
	})

	t.Run("explicit false", func(t *testing.T) {
		automation := decode(t, `{"id":"auto-1","exit_on_reply":false}`)
		assert.True(t, automation.ExitOnReplySpecified(), "switching reply detection off must stay expressible")
		assert.False(t, automation.ExitOnReply)
	})

	t.Run("explicit true", func(t *testing.T) {
		automation := decode(t, `{"id":"auto-1","exit_on_reply":true}`)
		assert.True(t, automation.ExitOnReplySpecified())
		assert.True(t, automation.ExitOnReply)
	})

	t.Run("built in Go - counts as specified", func(t *testing.T) {
		automation := &Automation{ID: "auto-1"}
		assert.True(t, automation.ExitOnReplySpecified(), "an automation with no body to have left a key out of means what its fields say")
	})

	// The rest of the automation has to survive the decode the record is taken from — the
	// nested types keep their own unmarshalers, and nothing is dropped on the way through.
	t.Run("the rest of the automation still decodes", func(t *testing.T) {
		automation := decode(t, `{
			"id": "auto-1",
			"workspace_id": "ws-1",
			"name": "Welcome",
			"status": "live",
			"list_id": "list-1",
			"root_node_id": "node-1",
			"exit_on_reply": true,
			"trigger": {"event_kind": "email.opened", "frequency": "once"},
			"nodes": [{"id": "node-1", "automation_id": "auto-1", "type": "email"}]
		}`)

		assert.Equal(t, "auto-1", automation.ID)
		assert.Equal(t, "ws-1", automation.WorkspaceID)
		assert.Equal(t, "Welcome", automation.Name)
		assert.Equal(t, AutomationStatusLive, automation.Status)
		assert.Equal(t, "list-1", automation.ListID)
		assert.Equal(t, "node-1", automation.RootNodeID)
		require.NotNil(t, automation.Trigger)
		assert.Equal(t, "email.opened", automation.Trigger.EventKind)
		require.Len(t, automation.Nodes, 1)
		assert.Equal(t, "node-1", automation.Nodes[0].ID)
	})
}

// list_id sits beside exit_on_reply on the same wholesale-replace update and has the same
// meaningful zero: an empty one means "no list", which decides who the automation enrols
// and whether email nodes are allowed at all. So the decode has to tell an absent key from
// a deliberate removal here too.
func TestAutomation_ListIDSpecified(t *testing.T) {
	decode := func(t *testing.T, body string) *Automation {
		t.Helper()
		var automation Automation
		require.NoError(t, json.Unmarshal([]byte(body), &automation))
		return &automation
	}

	t.Run("key absent", func(t *testing.T) {
		automation := decode(t, `{"id":"auto-1","name":"Welcome"}`)
		assert.False(t, automation.ListIDSpecified())
		assert.Empty(t, automation.ListID, "an absent key still decodes to the zero value; what changes is that it is now known to be one")
	})

	t.Run("key null - read as absent", func(t *testing.T) {
		automation := decode(t, `{"id":"auto-1","list_id":null}`)
		assert.False(t, automation.ListIDSpecified(), "a null is a serializer writing out an absent optional, not a list being removed")
	})

	t.Run("explicit empty string", func(t *testing.T) {
		automation := decode(t, `{"id":"auto-1","list_id":""}`)
		assert.True(t, automation.ListIDSpecified(), "removing the list must stay expressible")
		assert.Empty(t, automation.ListID)
	})

	t.Run("explicit list", func(t *testing.T) {
		automation := decode(t, `{"id":"auto-1","list_id":"list-1"}`)
		assert.True(t, automation.ListIDSpecified())
		assert.Equal(t, "list-1", automation.ListID)
	})

	t.Run("built in Go - counts as specified", func(t *testing.T) {
		automation := &Automation{ID: "auto-1"}
		assert.True(t, automation.ListIDSpecified(), "an automation with no body to have left a key out of means what its fields say")
	})

	// The two records are independent: naming one key must not make the other look named.
	t.Run("each key is recorded on its own", func(t *testing.T) {
		automation := decode(t, `{"id":"auto-1","exit_on_reply":true}`)
		assert.True(t, automation.ExitOnReplySpecified())
		assert.False(t, automation.ListIDSpecified())

		automation = decode(t, `{"id":"auto-1","list_id":"list-1"}`)
		assert.True(t, automation.ListIDSpecified())
		assert.False(t, automation.ExitOnReplySpecified())
	})
}

func TestTimelineTriggerConfig_Validate_LinkClicked(t *testing.T) {
	str := func(s string) *string { return &s }
	base := func() *TimelineTriggerConfig {
		return &TimelineTriggerConfig{EventKind: "email.link_clicked", Frequency: TriggerFrequencyEveryTime}
	}

	t.Run("the kind is valid on its own", func(t *testing.T) {
		assert.True(t, IsValidEventKind("email.link_clicked"))
		assert.NoError(t, base().Validate())
	})

	t.Run("each filter is accepted, alone and together", func(t *testing.T) {
		for name, set := range map[string]func(c *TimelineTriggerConfig){
			"link_url":     func(c *TimelineTriggerConfig) { c.LinkURL = str("example.com/pricing") },
			"broadcast_id": func(c *TimelineTriggerConfig) { c.BroadcastID = str("bc-1") },
			"template_id":  func(c *TimelineTriggerConfig) { c.TemplateID = str("tpl-1") },
			"all": func(c *TimelineTriggerConfig) {
				c.LinkURL, c.BroadcastID, c.TemplateID = str("pricing"), str("bc-1"), str("tpl-1")
			},
		} {
			c := base()
			set(c)
			assert.NoError(t, c.Validate(), name)
		}
	})

	t.Run("an empty filter is no filter", func(t *testing.T) {
		c := base()
		c.LinkURL, c.BroadcastID, c.TemplateID = str(""), str(""), str("")
		assert.NoError(t, c.Validate())
	})

	t.Run("the filters belong to email.link_clicked only", func(t *testing.T) {
		for _, kind := range []string{"email.clicked", "contact.updated", "list.subscribed"} {
			for field, set := range map[string]func(c *TimelineTriggerConfig){
				"link_url":     func(c *TimelineTriggerConfig) { c.LinkURL = str("pricing") },
				"broadcast_id": func(c *TimelineTriggerConfig) { c.BroadcastID = str("bc-1") },
				"template_id":  func(c *TimelineTriggerConfig) { c.TemplateID = str("tpl-1") },
			} {
				c := &TimelineTriggerConfig{EventKind: kind, Frequency: TriggerFrequencyOnce, ListID: str("list-1")}
				set(c)
				err := c.Validate()
				require.Error(t, err, "%s with %s", field, kind)
				assert.Contains(t, err.Error(), field)
				assert.Contains(t, err.Error(), "email.link_clicked")
			}
		}
	})

	t.Run("link_url is bounded like the URLs clicks record", func(t *testing.T) {
		c := base()
		c.LinkURL = str(strings.Repeat("a", MaxClickedURLLength))
		assert.NoError(t, c.Validate())
		c.LinkURL = str(strings.Repeat("a", MaxClickedURLLength+1))
		assert.Error(t, c.Validate())
	})

	t.Run("broadcast_id and template_id are bounded", func(t *testing.T) {
		for _, field := range []string{"broadcast_id", "template_id"} {
			set := func(c *TimelineTriggerConfig, v string) {
				if field == "broadcast_id" {
					c.BroadcastID = &v
				} else {
					c.TemplateID = &v
				}
			}
			c := base()
			set(c, strings.Repeat("a", MaxTriggerIDFilterLength))
			assert.NoError(t, c.Validate(), field)
			c = base()
			set(c, strings.Repeat("a", MaxTriggerIDFilterLength+1))
			err := c.Validate()
			require.Error(t, err, field)
			assert.Contains(t, err.Error(), field)
		}
	})

	t.Run("link_url refuses a NUL byte and surrounding whitespace", func(t *testing.T) {
		for _, bad := range []string{"pri\x00cing", " pricing", "pricing\n", "\tpricing"} {
			c := base()
			c.LinkURL = str(bad)
			assert.Error(t, c.Validate(), "%q", bad)
		}
	})
}

func TestAutomation_WithoutWebhookSecrets(t *testing.T) {
	secretNode := func() *AutomationNode {
		return &AutomationNode{ID: "hook", Type: NodeTypeWebhook, Config: map[string]interface{}{
			"url": "https://hooks.example.com/in", "secret": "s3cret", "description": "CRM",
		}}
	}
	emailNode := &AutomationNode{ID: "mail", Type: NodeTypeEmail, Config: map[string]interface{}{"template_id": "tpl"}}
	noSecretHook := &AutomationNode{ID: "open-hook", Type: NodeTypeWebhook, Config: map[string]interface{}{"url": "https://hooks.example.com/open"}}

	stored := &Automation{ID: "auto-1", Name: "Onboarding", Nodes: []*AutomationNode{secretNode(), emailNode, noSecretHook}}
	redacted := stored.WithoutWebhookSecrets()

	t.Run("the webhook node loses its secret and keeps the rest", func(t *testing.T) {
		assert.Equal(t, map[string]interface{}{"url": "https://hooks.example.com/in", "description": "CRM"}, redacted.Nodes[0].Config)
		assert.Equal(t, "Onboarding", redacted.Name)
	})

	t.Run("the stored automation is unchanged", func(t *testing.T) {
		assert.Equal(t, secretNode(), stored.Nodes[0])
		assert.NotSame(t, stored, redacted)
		assert.NotSame(t, stored.Nodes[0], redacted.Nodes[0])
		assert.Len(t, stored.Nodes, len(redacted.Nodes))
	})

	t.Run("nodes without a secret are shared, not copied", func(t *testing.T) {
		assert.Same(t, emailNode, redacted.Nodes[1])
		assert.Same(t, noSecretHook, redacted.Nodes[2])
	})

	t.Run("a nil automation and one without nodes", func(t *testing.T) {
		var none *Automation
		assert.Nil(t, none.WithoutWebhookSecrets())
		assert.Nil(t, (&Automation{ID: "empty"}).WithoutWebhookSecrets().Nodes)
	})
}

func TestContactAutomation_ContactRef(t *testing.T) {
	ca := validContactAutomation()
	assert.Equal(t, ca.ContactID, ca.ContactRef(), "a journey designates its contact by id")

	ca.ContactID = ""
	assert.Equal(t, "test@example.com", ca.ContactRef(), "without an id, by the email it carries")
}

func TestTimelineTriggerConfigValidateCompanyEvents(t *testing.T) {
	companyKinds := []string{"company.linked", "company.link_updated", "company.unlinked"}
	for _, kind := range companyKinds {
		assert.True(t, IsValidEventKind(kind), kind)
	}

	type triggerCase struct {
		name      string
		kind      string
		companyID *string
		valid     bool
	}
	var cases []triggerCase
	for _, kind := range companyKinds {
		cases = append(cases,
			triggerCase{kind + " without company_id", kind, nil, true},
			triggerCase{kind + " with company_id", kind, strPtr("cmp_123"), true},
			triggerCase{kind + " with an empty company_id", kind, strPtr(""), true},
		)
	}
	for _, kind := range []string{"contact.updated", "list.subscribed", "custom_event", "segment.joined"} {
		cases = append(cases, triggerCase{kind + " with company_id", kind, strPtr("cmp_123"), false})
	}
	cases = append(cases,
		triggerCase{"NUL byte", "company.linked", strPtr("cmp\x00"), false},
		triggerCase{"leading space", "company.linked", strPtr(" cmp"), false},
		triggerCase{"at most 32 characters", "company.linked", strPtr(strings.Repeat("a", 32)), true},
		triggerCase{"33 characters", "company.linked", strPtr(strings.Repeat("a", 33)), false},
	)

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cfg := &TimelineTriggerConfig{EventKind: c.kind, CompanyID: c.companyID, Frequency: TriggerFrequencyEveryTime}
			switch {
			case strings.HasPrefix(c.kind, "list."):
				cfg.ListID = strPtr("newsletter")
			case strings.HasPrefix(c.kind, "segment."):
				cfg.SegmentID = strPtr("vip")
			case c.kind == "custom_event":
				cfg.CustomEventName = strPtr("purchase")
			}
			err := cfg.Validate()
			if c.valid {
				assert.NoError(t, err)
			} else {
				assert.Error(t, err)
			}
		})
	}

	t.Run("conditions with a companies leaf", func(t *testing.T) {
		cfg := &TimelineTriggerConfig{EventKind: "company.linked", Frequency: TriggerFrequencyEveryTime, Conditions: &TreeNode{
			Kind: "leaf", Leaf: &TreeNodeLeaf{Source: CompaniesLeafSource, Company: &CompanyCondition{Operator: "in", Scope: "primary"}},
		}}
		assert.NoError(t, cfg.Validate())
	})
}
