package mcp

import (
	"testing"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"

	"github.com/Notifuse/notifuse/internal/domain"
)

func TestAddressBlocks(t *testing.T) {
	both := domain.UserPermissions{domain.PermissionResourceContacts: {Read: true, Write: true}}
	address := domain.SuppressionsRequest{WorkspaceID: testWorkspaceID, Email: "ada@example.com"}
	args := map[string]any{"workspace_id": testWorkspaceID, "email": " Ada@example.com"}
	lift := map[string]any{"workspace_id": testWorkspaceID, "email": "Ada@example.com", "cause": "hard_bounce"}

	t.Run("read", func(t *testing.T) {
		f := newFixture(t)
		f.reachable(both)
		f.suppressions.EXPECT().GetSuppressions(gomock.Any(), address).Return([]domain.Suppression{{Cause: domain.SuppressionCauseHardBounce, Active: true}}, nil)
		assert.JSONEq(t, `{"workspace":{"id":"ws1","name":"Acme"},"email":"ada@example.com","blocks":[{"cause":"hard_bounce","active":true}]}`,
			string(f.callTool("get_address_blocks", args).StructuredContent))
		f.suppressions.EXPECT().GetSuppressions(gomock.Any(), address).Return(nil, nil)
		assert.JSONEq(t, `{"workspace":{"id":"ws1","name":"Acme"},"email":"ada@example.com","blocks":[]}`, string(f.callTool("get_address_blocks", args).StructuredContent))
	})
	t.Run("lift", func(t *testing.T) {
		f := newFixture(t)
		f.reachable(both)
		audit := f.captureAudit()
		f.suppressions.EXPECT().LiftSuppression(gomock.Any(), domain.LiftSuppressionRequest{SuppressionsRequest: address, Cause: domain.SuppressionCauseHardBounce}).Return(true, nil)
		assert.JSONEq(t, `{"workspace":{"id":"ws1","name":"Acme"},"email":"ada@example.com","cause":"hard_bounce","lifted":true}`, string(f.callTool("lift_address_block", lift).StructuredContent))
		row := audit.last(t)
		assert.Equal(t, []string{"suppressions.lift", domain.AuditCategoryContacts, domain.AuditTargetContact, "ada@example.com"}, []string{row.Action, row.Category, row.TargetType, row.TargetID})
	})
	t.Run("refused", func(t *testing.T) {
		f := newFixture(t)
		f.reachable(domain.UserPermissions{domain.PermissionResourceContacts: {Read: true}})
		f.captureAudit()
		assert.Equal(t, CodePermissionDenied, f.callTool("lift_address_block", lift).errorOf(t).Code)
		assert.Equal(t, CodeValidation, f.callTool("get_address_blocks", map[string]any{"workspace_id": testWorkspaceID, "email": "ada"}).errorOf(t).Code)
		f = newFixture(t)
		f.reachable(both)
		f.captureAudit()
		assert.Equal(t, CodeValidation, f.callTool("lift_address_block", map[string]any{"workspace_id": testWorkspaceID, "email": "ada@example.com", "cause": "unsubscribed"}).errorOf(t).Code)
	})
}
