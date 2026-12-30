package schema

import (
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A workspace upgrade that is interrupted starts over on the workspaces already done.
func TestSendingStatementsCanRunAgain(t *testing.T) {
	rerunnable := regexp.MustCompile(`^(CREATE TABLE IF NOT EXISTS |CREATE (UNIQUE )?INDEX IF NOT EXISTS |CREATE OR REPLACE FUNCTION |DROP (TRIGGER|INDEX) IF EXISTS |INSERT INTO .* ON CONFLICT \(id\) DO NOTHING$)`)
	for _, statement := range append(SendingWorkspaceStatements(), SendingSystemStatements()...) {
		if !strings.HasPrefix(statement, "ALTER TABLE ") {
			assert.Regexp(t, rerunnable, statement)
			continue
		}
		for _, action := range strings.Split(statement, "\n")[1:] {
			action = strings.TrimSpace(action)
			if name, isAdded := strings.CutPrefix(action, "ADD CONSTRAINT "); isAdded {
				name, _, _ = strings.Cut(name, " ")
				assert.Contains(t, statement, "DROP CONSTRAINT IF EXISTS "+name+",")
				continue
			}
			assert.Regexp(t, `^(ADD COLUMN IF NOT EXISTS |ALTER COLUMN \w+ DROP NOT NULL|DROP CONSTRAINT IF EXISTS )`, action)
		}
		if !strings.Contains(statement, "\n") {
			assert.Contains(t, statement, " ADD COLUMN IF NOT EXISTS ")
		}
	}
}

// The values a CHECK constraint accepts are written out in the statements, which must not
// change once released. They are the ones the code writes.
func TestSendingChecksAcceptTheValuesOfTheCode(t *testing.T) {
	roles := []string{string(domain.SendRoleMarketing), string(domain.SendRoleTransactional)}
	want := map[string][]string{
		"send_requests.role": roles,
		"send_requests.status": {
			string(domain.SendRequestStatusQueued), string(domain.SendRequestStatusClaimed),
			string(domain.SendRequestStatusRetry), string(domain.SendRequestStatusPaused),
		},
		"broadcast_recipients.status": {
			string(domain.BroadcastRecipientStatusPending), string(domain.BroadcastRecipientStatusMaterialized),
			string(domain.BroadcastRecipientStatusSettledExpired), string(domain.BroadcastRecipientStatusSettledCancelled),
		},
		"suppressions.cause": {
			string(domain.SuppressionCauseHardBounce), string(domain.SuppressionCauseComplaint), string(domain.SuppressionCauseSoftBounce),
		},
		"integration_state.cb_state": {
			string(domain.CircuitBreakerStateClosed), string(domain.CircuitBreakerStateOpen), string(domain.CircuitBreakerStateProbing),
		},
		"role_chain_state.role": roles,
		"engine_state.migration_status": {
			string(domain.EngineMigrationStatusReady), string(domain.EngineMigrationStatusDraining), string(domain.EngineMigrationStatusMigrating),
		},
		"message_history.status": {
			string(domain.MessageStatusPending), string(domain.MessageStatusSent), string(domain.MessageStatusFailed),
			string(domain.MessageStatusExpired), string(domain.MessageStatusSkipped), string(domain.MessageStatusCancelled),
		},
		"message_history.delivery_state": {
			string(domain.DeliveryStateNone), string(domain.DeliveryStateDelivered), string(domain.DeliveryStateSoftBounced),
			string(domain.DeliveryStateHardBounced), string(domain.DeliveryStateComplained),
		},
		"broadcasts.ab_phase": {
			string(domain.BroadcastABPhaseNone), string(domain.BroadcastABPhaseTesting),
			string(domain.BroadcastABPhaseWaitingWinner), string(domain.BroadcastABPhaseSendingWinner),
		},
		"broadcasts.copy_state": {
			string(domain.BroadcastCopyStateNone), string(domain.BroadcastCopyStateBuilding), string(domain.BroadcastCopyStateReady),
			string(domain.BroadcastCopyStatePurging), string(domain.BroadcastCopyStatePurged),
		},
		"broadcasts.execution_step": {
			string(domain.BroadcastExecutionStepFreezeAudience), string(domain.BroadcastExecutionStepMaterializeSample),
			string(domain.BroadcastExecutionStepWaitWinner), string(domain.BroadcastExecutionStepMaterializeRemainder),
			string(domain.BroadcastExecutionStepRelaunchSlice), string(domain.BroadcastExecutionStepFinalize),
		},
		"contact_opt_out_hashes.source": {"delete", "retention", "rename", "migration", "unsubscribe"},
	}

	got := map[string][]string{}
	table := regexp.MustCompile(`^(?:CREATE TABLE IF NOT EXISTS|ALTER TABLE) (\w+)`)
	check := regexp.MustCompile(`CHECK \((\w+) IN \(([^)]*)\)\)`)
	for _, statement := range append(SendingWorkspaceStatements(), SendingSystemStatements()...) {
		for _, match := range check.FindAllStringSubmatch(statement, -1) {
			name := table.FindStringSubmatch(statement)
			require.NotNil(t, name, statement)
			for _, value := range strings.Split(match[2], ", ") {
				key := name[1] + "." + match[1]
				got[key] = append(got[key], strings.Trim(value, "'"))
			}
		}
	}
	assert.Equal(t, want, got)

	// Each value also fits the column, as it is declared.
	all := strings.Join(append(SendingWorkspaceStatements(), ContactOptOutStatementsV46()...), "\n")
	for key, values := range want {
		tableName, column, _ := strings.Cut(key, ".")
		declaration := regexp.MustCompile(`(?s)(?:CREATE TABLE IF NOT EXISTS|ALTER TABLE) ` + tableName + `\b[^;]*?\b` + column + ` VARCHAR\((\d+)\)`).FindStringSubmatch(all)
		require.NotNil(t, declaration, key)
		length, err := strconv.Atoi(declaration[1])
		require.NoError(t, err)
		for _, value := range values {
			assert.LessOrEqual(t, len(value), length, "%s = %q", key, value)
		}
	}
}
