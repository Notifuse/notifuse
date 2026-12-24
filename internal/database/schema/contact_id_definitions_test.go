package schema

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// contactIDFunctions are the SQL functions of the schema keyed by contacts.id that a new
// workspace and the contact identity part of v46 both install.
func contactIDFunctions() map[string]string {
	return map[string]string{
		"track_contact_changes":                   TrackContactChangesFunctionV46(),
		"track_contact_list_changes":              TrackContactListChangesFunctionV46(),
		"track_contact_segment_changes":           TrackContactSegmentChangesFunctionV46(),
		"track_message_history_changes":           TrackMessageHistoryChangesFunctionV46(),
		"track_inbound_webhook_event_changes":     TrackInboundWebhookEventChangesFunctionV46(),
		"track_custom_event_timeline":             TrackCustomEventTimelineFunctionV46(),
		"queue_contact_for_segment_recomputation": QueueContactForSegmentRecomputationFunctionV46(),
		"apply_message_status_to_contact_lists":   ApplyMessageStatusToContactListsFunctionV46(),
		"apply_contact_opt_out_hashes":            ApplyContactOptOutHashesFunctionV46(),
		"restore_contact_opt_outs":                RestoreContactOptOutsFunctionV46(),
		"apply_contact_email_change":              ApplyContactEmailChangeFunctionV46(),
		"automation_enroll_contact":               AutomationEnrollContactFunctionV46(),
		"webhook_contacts_trigger":                WebhookContactsTriggerFunctionV46(),
		"webhook_contact_lists_trigger":           WebhookContactListsTriggerFunctionV46(),
		"webhook_contact_segments_trigger":        WebhookContactSegmentsTriggerFunctionV46(),
		"webhook_message_history_trigger":         WebhookMessageHistoryTriggerFunctionV46(),
		"webhook_custom_events_trigger":           WebhookCustomEventsTriggerFunctionV46(),
		"contact_retention_expires_at":            ContactRetentionExpiresAtFunctionV46(),
	}
}

func TestContactIDFunctions_ReplaceTheFunctionTheyAreNamedAfter(t *testing.T) {
	for name, sql := range contactIDFunctions() {
		assert.Containsf(t, sql, "CREATE OR REPLACE FUNCTION "+name+"(", "%s", name)
		assert.NotContainsf(t, sql, "CREATE TRIGGER", "%s installs the function only", name)
	}
}

// No function of the schema keyed by contacts.id writes a table that lost its address
// column by that column.
func TestContactIDFunctions_WriteNoRowByAddress(t *testing.T) {
	gone := []string{
		"contact_timeline (email",
		"contact_lists (email",
		"contact_segment_queue (email",
		"ON CONFLICT (email,",
		"NEW.email, op,",
		"OLD.email, op,",
		"contact_email = p_contact_email",
		"cl.email",
		"cs.email",
		"ce.email",
		"e.email",
	}
	for name, sql := range contactIDFunctions() {
		for _, text := range gone {
			assert.NotContainsf(t, sql, text, "%s still goes by the address", name)
		}
	}
}

func TestTrackMessageHistoryChangesFunctionV46_WritesTheTimelineOfTheMessageContactOnly(t *testing.T) {
	sql := TrackMessageHistoryChangesFunctionV46()

	assert.Equal(t, 2, strings.Count(sql, "IF NEW.contact_id IS NULL THEN"),
		"an insert and an update of a message to an address that is not a contact write no timeline")
	assert.NotContains(t, sql, "VALUES (NEW.contact_email,")
	assert.Contains(t, sql, "PERFORM apply_message_status_to_contact_lists(NEW.contact_email, NEW.list_id,",
		"the list status goes by the address of the message, to whoever holds it now")

	status := strings.Index(sql, "PERFORM apply_message_status_to_contact_lists(")
	skip := strings.LastIndex(sql, "IF NEW.contact_id IS NULL THEN")
	require.Positive(t, status)
	assert.Greater(t, skip, status, "the list status is set before the update returns for a message without a contact")

	redaction := strings.Index(sql, HistoryRedactionOn)
	require.Positive(t, redaction)
	assert.Less(t, redaction, status, "an update that empties a message writes nothing and sets no status")
	assert.Contains(t, sql, ErasedContactStep)
}

func TestApplyMessageStatusToContactListsFunctionV46_GoesToTheHolderOfTheAddress(t *testing.T) {
	sql := ApplyMessageStatusToContactListsFunctionV46()

	assert.Contains(t, sql, "p_email VARCHAR, p_list_id VARCHAR, p_complained_at TIMESTAMPTZ, p_bounced_at TIMESTAMPTZ",
		"the signature of 45 is kept, so the function is replaced in place")
	assert.Contains(t, sql, "SELECT c.id INTO v_contact_id FROM contacts c WHERE c.email = p_email FOR KEY SHARE;",
		"the holder is locked, so a change of address or a deletion cannot cross the write")
	assert.Contains(t, sql, "IF v_contact_id IS NULL THEN\n\t\t\t\tRETURN;")
	assert.Equal(t, 2, strings.Count(sql, "WHERE contact_id = v_contact_id"))
	assert.Equal(t, 2, strings.Count(sql, "WHERE EXISTS (SELECT 1 FROM contacts c WHERE c.id = v_contact_id AND c.email = p_email)"),
		"a row is created only while the contact still holds the address")
	assert.Equal(t, 2, strings.Count(sql, "ON CONFLICT (contact_id, list_id) DO UPDATE"))
	assert.Contains(t, sql, "AND status != 'complained';")
	assert.Contains(t, sql, "AND status NOT IN ('complained', 'bounced');", "a bounce never replaces a complaint")
}

func TestApplyContactOptOutHashesFunctionV46_NeverMovesARowDown(t *testing.T) {
	sql := ApplyContactOptOutHashesFunctionV46()

	assert.Contains(t, sql, "AND o.status = 'unsubscribed'")
	assert.Contains(t, sql, "AND cl.status IN ('active', 'pending')", "an unsubscribe replaces no bounce and no complaint")
	assert.Contains(t, sql, "AND o.opted_out_at >= cl.updated_at;", "the last write wins for an unsubscribe")
	assert.Contains(t, sql, "WHERE (EXCLUDED.status = 'complained' AND cl.status <> 'complained')")
	assert.Contains(t, sql, "OR (EXCLUDED.status = 'bounced' AND cl.status NOT IN ('complained', 'bounced'));")
	assert.NotContains(t, sql, "EXCLUDED.status = 'unsubscribed'",
		"on a row another transaction just wrote, an unsubscribe kept as a hash is the older write")

	on := strings.Index(sql, "set_config('"+OptOutRestoreGUC+"', 'on', true)")
	off := strings.Index(sql, "set_config('"+OptOutRestoreGUC+"', 'off', true)")
	update := strings.Index(sql, "UPDATE contact_lists cl")
	insert := strings.Index(sql, "INSERT INTO contact_lists AS cl")
	forget := strings.Index(sql, "DELETE FROM contact_opt_out_hashes WHERE email_hash = p_hash;")
	require.Positive(t, on)
	assert.True(t, on < update && update < insert && insert < off && off < forget,
		"both writes run under the restore setting, and the hashes are deleted last")
}

func TestApplyContactEmailChangeFunctionV46_KeepsTheOptOutsAtTheAddressLeft(t *testing.T) {
	sql := ApplyContactEmailChangeFunctionV46()

	same := strings.Index(sql, "IF old_hash = new_hash THEN")
	lock := strings.Index(sql, "PERFORM 1 FROM contact_lists WHERE contact_id = NEW.id ORDER BY list_id FOR UPDATE;")
	record := strings.Index(sql, "INSERT INTO contact_opt_out_hashes")
	restore := strings.Index(sql, "PERFORM apply_contact_opt_out_hashes(NEW.id, new_hash);")
	require.Positive(t, same)
	assert.True(t, same < lock && lock < record && record < restore,
		"same mailbox first, then the lock, the hashes of the address left, and the hashes of the address taken")
	assert.Contains(t, sql, "AND cl.status IN ('unsubscribed', 'bounced', 'complained')")
	assert.Contains(t, sql, "'rename'")
	assert.Contains(t, sql, OptOutHashOnConflict)
	assert.NotContains(t, sql, "UPDATE contact_lists", "the contact keeps its statuses, bounced included")
}

func TestContactOptOutStatementsV46_AttachBothTriggersBeforeTheTimelineOne(t *testing.T) {
	statements := strings.Join(ContactOptOutStatementsV46(), ";\n")

	assert.Contains(t, statements, "CONSTRAINT "+OptOutHashSourceCheck+" CHECK (source IN ('delete', 'retention', 'rename', 'migration'))")
	assert.Contains(t, statements, "CREATE TRIGGER "+ContactOptOutRestoreTrigger+" AFTER INSERT ON contacts")
	assert.Contains(t, statements, "CREATE TRIGGER "+ContactEmailChangeTrigger+" AFTER UPDATE OF email ON contacts FOR EACH ROW WHEN (OLD.email IS DISTINCT FROM NEW.email)")
	// PostgreSQL fires the AFTER triggers of one event in the order of their names
	assert.Less(t, ContactEmailChangeTrigger, ContactChangesTrigger)
	assert.Less(t, ContactOptOutRestoreTrigger, ContactChangesTrigger)
	assert.Less(t, ContactChangesTrigger, "webhook_contacts")
}

func TestWebhookFunctionsV46_KeepTheAddressAndAddTheContactID(t *testing.T) {
	assert.Contains(t, WebhookContactsTriggerFunctionV46(), "IF NEW.email IS NOT DISTINCT FROM OLD.email AND",
		"a change of address is reported as contact.updated")
	assert.Contains(t, WebhookContactsTriggerFunctionV46(), "jsonb_build_object('id', OLD.id, 'email', OLD.email)")
	assert.Contains(t, WebhookContactsTriggerFunctionV46(),
		"IF NEW.email IS DISTINCT FROM OLD.email THEN\n\t\t\t\t\tpayload := payload || jsonb_build_object('previous_email', OLD.email);",
		"a change of address names the address the contact left")

	lists := WebhookContactListsTriggerFunctionV46()
	assert.Contains(t, lists, "'contact_id', NEW.contact_id,")
	assert.Contains(t, lists, "'email', "+webhookContactEmail("NEW.contact_id"))

	segments := WebhookContactSegmentsTriggerFunctionV46()
	assert.Contains(t, segments, "contact_ref := COALESCE(NEW.contact_id, OLD.contact_id);")
	assert.Contains(t, segments, "FROM data_retention_erasure_queue q WHERE q.contact_id = contact_ref",
		"segment.left of a contact just deleted takes the address from its erasure request")

	messages := WebhookMessageHistoryTriggerFunctionV46()
	assert.Contains(t, messages, "'contact_id', NEW.contact_id,")
	assert.Contains(t, messages, "'email', NEW.contact_email,", "an email event announces the address the message was sent to")

	assert.Contains(t, WebhookCustomEventsTriggerFunctionV46(),
		"to_jsonb(NEW) || jsonb_build_object('email', "+webhookContactEmail("NEW.contact_id")+")")
}

func TestAutomationEnrollContactFunctionV46_TakesTheContactByID(t *testing.T) {
	sql := AutomationEnrollContactFunctionV46()
	assert.Contains(t, sql, "p_contact_id UUID,")
	assert.Contains(t, sql, "p_trigger JSONB")
	assert.Contains(t, sql, "ON CONFLICT (automation_id, contact_id) DO NOTHING;")
	assert.Contains(t, sql, "IF NOT FOUND THEN", "a 'once' automation enrols only when its own insert added the row")
	assert.NotContains(t, sql, "contact_email")
	assert.Equal(t, "automation_enroll_contact(varchar,uuid,varchar,varchar,jsonb)", AutomationEnrollContactSignatureV46)
}

func TestContactIDTables_KeepTheAddressOnlyWhereARowIsAboutAnAddress(t *testing.T) {
	engagement := strings.Join(ContactEngagementStatementsV46(), ";\n")
	assert.Contains(t, engagement, "contact_id UUID PRIMARY KEY")
	assert.NotContains(t, engagement, "email")

	retention := strings.Join(DataRetentionStatementsV46(), ";\n")
	assert.Contains(t, retention, "id UUID PRIMARY KEY DEFAULT gen_random_uuid()")
	assert.Contains(t, retention, "email VARCHAR(255) NOT NULL")
	assert.Contains(t, retention, "run_id UUID,", "a manual deletion has no run")
	assert.Contains(t, retention, "CREATE UNIQUE INDEX IF NOT EXISTS "+ErasureQueueContactIDKey+" ON data_retention_erasure_queue(contact_id) WHERE contact_id IS NOT NULL")

	web := strings.Join(WebAnalyticsTableDefinitionsV46(), ";\n")
	assert.Equal(t, 3, strings.Count(web, "\tcontact_id UUID,"))
	assert.Equal(t, 3, strings.Count(web, "contact_email TEXT,"), "a visit keeps the address the contact had")
	for _, table := range WebAnalyticsTableNames {
		assert.Contains(t, web, "idx_"+table+"_contact_id ON "+table+" (contact_id) WHERE contact_id IS NOT NULL")
	}

	indexes := strings.Join(ContactIDIndexesV46(), ";\n")
	assert.Contains(t, indexes, ContactsExternalIDIndex)
	assert.NotContains(t, indexes, "(email")
	assert.NotContains(t, indexes, "contact_email")
}

func TestRetentionRuleV46_ReadsTheContactRowsByID(t *testing.T) {
	condition := RetentionExpiresWithinConditionV46("c", "$1")
	assert.Contains(t, condition, "LEFT JOIN contact_engagement e ON e.contact_id = c.id")
	assert.Contains(t, condition, "ce.contact_id = c.id")
	assert.Contains(t, condition, "cl.contact_id = c.id")
	assert.Contains(t, condition, "cs.contact_id = c.id")
	assert.NotContains(t, condition, ".email")

	function := ContactRetentionExpiresAtFunctionV46()
	assert.Contains(t, function, "contact_retention_expires_at(p_contact_id UUID)")
	assert.Contains(t, function, "WHERE c.id = p_contact_id")

	// The rule itself is the one of 45: only the columns that tie a contact to its rows differ
	replacer := strings.NewReplacer("e.contact_id = c.id", "e.email = c.email", "ce.contact_id = c.id", "ce.email = c.email",
		"cl.contact_id = c.id", "cl.email = c.email", "cs.contact_id = c.id", "cs.email = c.email")
	assert.Equal(t, RetentionExpiresWithinCondition("c", "$1"), replacer.Replace(condition))
}
