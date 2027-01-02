package mcp

import (
	"context"

	"github.com/Notifuse/notifuse/internal/domain"
)

func (s *Server) getAddressBlocksTool() *Tool {
	return &Tool{
		Name:  "get_address_blocks",
		Title: "Get address blocks",
		Description: "Tells whether emails to an address are blocked, and why. " +
			"hard_bounce blocks every email to it. complaint and soft_bounce (five temporary bounces) block marketing emails only. " +
			"A block with active set to false was lifted, and no longer stops anything. An empty result means that nothing ever blocked the address. " +
			"A contact who unsubscribed from a list is not blocked here: get_contact has the lists. " +
			"Your email provider can also keep a block list of its own, which this does not show.",
		Class: ClassRead,
		Pairs: []Pair{{Resource: domain.PermissionResourceContacts, Verb: domain.PermissionTypeRead}},
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"workspace_id": map[string]any{"type": "string", "description": "Workspace ID from list_workspaces."},
				"email":        map[string]any{"type": "string", "description": "The address. It does not have to be a contact's."},
			},
			"required":             []string{"workspace_id", "email"},
			"additionalProperties": false,
		},
		Handler: s.getAddressBlocks,
	}
}

type addressBlocksOutput struct {
	Workspace WorkspaceRef         `json:"workspace"`
	Email     string               `json:"email"`
	Blocks    []domain.Suppression `json:"blocks"`
}

func (s *Server) getAddressBlocks(ctx context.Context, call *Call) (any, error) {
	raw, _ := call.Args["email"].(string)
	email, toolErr := recipientArgument("email", raw)
	if toolErr != nil {
		return nil, toolErr
	}
	blocks, err := s.deps.Suppressions.GetSuppressions(ctx, domain.SuppressionsRequest{WorkspaceID: call.WorkspaceID, Email: email})
	if err != nil {
		return nil, err
	}
	if blocks == nil {
		blocks = []domain.Suppression{}
	}
	return addressBlocksOutput{Workspace: call.WorkspaceRef(), Email: email, Blocks: blocks}, nil
}

func (s *Server) liftAddressBlockTool() *Tool {
	return &Tool{
		Name:  "lift_address_block",
		Title: "Lift an address block",
		Description: "Lets emails go to an address again after it bounced or complained. It sends nothing by itself. " +
			"Emailing an address that does not exist or a person who complained harms the sender's reputation, so confirm with the user first. " +
			"Each cause is lifted on its own, and the lists the contact unsubscribed from do not change. " +
			"lifted is false when this cause did not block the address, so calling it again is safe.",
		Class:       ClassWriteOpenWorld,
		Idempotent:  boolPtr(true),
		Pairs:       []Pair{{Resource: domain.PermissionResourceContacts, Verb: domain.PermissionTypeWrite}},
		AuditAction: "suppressions.lift",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"workspace_id": map[string]any{"type": "string", "description": "Workspace ID from list_workspaces."},
				"email":        map[string]any{"type": "string", "description": "The blocked address."},
				"cause":        map[string]any{"type": "string", "enum": domain.SuppressionCauses, "description": "The cause to lift, from get_address_blocks."},
			},
			"required":             []string{"workspace_id", "email", "cause"},
			"additionalProperties": false,
		},
		Handler: s.liftAddressBlock,
	}
}

type liftAddressBlockOutput struct {
	Workspace WorkspaceRef `json:"workspace"`
	Email     string       `json:"email"`
	Cause     string       `json:"cause"`
	Lifted    bool         `json:"lifted"`
}

func (s *Server) liftAddressBlock(ctx context.Context, call *Call) (any, error) {
	raw, _ := call.Args["email"].(string)
	email, toolErr := recipientArgument("email", raw)
	if toolErr != nil {
		return nil, toolErr
	}
	call.Audit.SetTarget(domain.AuditTargetContact, email, "")
	cause, _ := call.Args["cause"].(string)
	lifted, err := s.deps.Suppressions.LiftSuppression(ctx, domain.LiftSuppressionRequest{
		SuppressionsRequest: domain.SuppressionsRequest{WorkspaceID: call.WorkspaceID, Email: email}, Cause: domain.SuppressionCause(cause),
	})
	if err != nil {
		return nil, err
	}
	return liftAddressBlockOutput{Workspace: call.WorkspaceRef(), Email: email, Cause: cause, Lifted: lifted}, nil
}
