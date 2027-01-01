package domain

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// Stored values cannot be renamed: rows already written keep the old one. The constants of each
// type listed here are compared with those the code declares, so adding, removing or changing one
// is a deliberate edit of this table, and of the CHECK constraint when its column has one.
// AttemptPhase, RefusalTarget and SendPurge are not stored; the decisions list every value of them.
func TestSendingStoredValues(t *testing.T) {
	want := map[string][]string{
		"SendSource":               {"broadcast", "automation", "transactional", "smtp_relay", "auth_hook", "double_optin"},
		"SendRole":                 {"marketing", "transactional"},
		"SendRequestStatus":        {"queued", "claimed", "retry", "paused"},
		"MessageStatus":            {"pending", "sent", "failed", "expired", "skipped", "cancelled"},
		"DeliveryState":            {"none", "delivered", "soft_bounced", "hard_bounced", "complained"},
		"NotSentCause":             {"unsubscribed", "hard_bounce", "complaint", "soft_bounce_block", "removed_from_list", "list_deleted", "double_optin_pending", "contact_deleted", "address_changed", "automation_exited", "expired", "expired_while_paused", "broadcast_cancelled", "build_error", "data_feed_error", "sender_removed", "template_deleted", "recipient_refused", "integration_deleted", "provider_retired", "max_attempts_exhausted", "provider_refused"},
		"DeferReason":              {"rate_limit", "daily_quota", "circuit_open", "cap_24h", "cap_month", "integration_disabled", "transient_error", "ambiguous_retry"},
		"SuppressionCause":         {"hard_bounce", "complaint", "soft_bounce"},
		"SuppressionOrigin":        {"provider_webhook", "provider_api_refusal", "smtp_rcpt_refusal", "soft_bounce_threshold", "migration"},
		"SuppressionLiftOrigin":    {"manual", "double_optin", "transactional_delivery", "soft_bounce_recount"},
		"SendEffectKind":           {"timeline_event", "outgoing_webhook", "broadcast_annotation", "broadcast_finished_webhook", "chain_down_alert", "automation_exit_on_reply"},
		"CircuitBreakerState":      {"closed", "open", "probing"},
		"EngineMigrationStatus":    {"ready", "draining", "migrating"},
		"BroadcastRecipientStatus": {"pending", "materialized"},
		"BroadcastABPhase":         {"none", "testing", "waiting_winner", "sending_winner"},
		"BroadcastWinnerOrigin":    {"automatic", "automatic_fallback_first", "manual"},
		"BroadcastPauseCause":      {"user_manual", "data_feed_error", "sender_removed", "template_deleted", "monthly_cap", "upgrade", "late"},
		"BroadcastFailureReason":   {"list_deleted", "segment_deleted", "execution_max_attempts"},
		"BroadcastCopyState":       {"none", "ready", "purging", "purged"},
		"AttemptPhase":             {"refused", "no_answer", "unknown", "accepted"},
		"SendPurge":                {"send_request_inputs", "outbox", "provider_events", "integration_cap_buckets", "address_states", "broadcast_recipients", "stray_broadcast_recipients"},
		"RefusalTarget":            {"provider", "rate", "daily_quota", "account", "recipient", "content", "local", "unknown"},
	}
	for typeName, values := range want {
		assert.Equal(t, sortedCopy(values), declaredStringConstants(t, typeName), typeName)
		for _, value := range values {
			assert.LessOrEqual(t, len(value), 50, "%s %q does not fit its column", typeName, value)
		}
	}
}

func TestSendPurgesAreAllListed(t *testing.T) {
	var listed []string
	for _, purge := range SendPurges {
		listed = append(listed, string(purge))
	}
	assert.Equal(t, declaredStringConstants(t, "SendPurge"), sortedCopy(listed), "a purge that is not listed never runs")
}

func TestSendRequestStatusesAreAllListed(t *testing.T) {
	var listed []string
	for _, status := range SendRequestStatuses {
		listed = append(listed, string(status))
	}
	assert.Equal(t, declaredStringConstants(t, "SendRequestStatus"), sortedCopy(listed), "a status that is not listed never shows in the metrics")
}

func TestMessageStatusesAndCausesAreAllListed(t *testing.T) {
	assert.Equal(t, declaredStringConstants(t, "MessageStatus"), sortedCopy(texts(MessageStatuses)), "a status that is not listed cannot be filtered on")
	assert.Equal(t, declaredStringConstants(t, "NotSentCause"), sortedCopy(texts(NotSentCauses)), "a cause that is not listed cannot be filtered on")
}

func texts[T ~string](values []T) []string {
	var out []string
	for _, value := range values {
		out = append(out, string(value))
	}
	return out
}
