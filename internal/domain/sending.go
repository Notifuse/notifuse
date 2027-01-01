package domain

// The values the sending engine stores or compares. The columns that hold them are defined in
// internal/database/schema (sending_tables.go and sending_columns.go), and the rules that use
// them are in internal/service/sending/decision.

// SendSource is what asked for an email.
type SendSource string

const (
	SendSourceBroadcast     SendSource = "broadcast"
	SendSourceAutomation    SendSource = "automation"
	SendSourceTransactional SendSource = "transactional"
	SendSourceSMTPRelay     SendSource = "smtp_relay"
	SendSourceAuthHook      SendSource = "auth_hook"
	SendSourceDoubleOptin   SendSource = "double_optin"
)

// SendRole is the provider chain an email uses.
type SendRole string

const (
	SendRoleMarketing     SendRole = "marketing"
	SendRoleTransactional SendRole = "transactional"
)

// SendRequestStatus is the state of an email that still has to be sent. A request is deleted
// when its email is concluded: MessageStatus then says what became of it.
type SendRequestStatus string

const (
	SendRequestStatusQueued  SendRequestStatus = "queued"
	SendRequestStatusClaimed SendRequestStatus = "claimed"
	SendRequestStatusRetry   SendRequestStatus = "retry"
	SendRequestStatusPaused  SendRequestStatus = "paused"
)

// SendRequestStatuses are all of them.
var SendRequestStatuses = []SendRequestStatus{SendRequestStatusQueued, SendRequestStatusClaimed, SendRequestStatusRetry, SendRequestStatusPaused}

// MessageStatus is what became of an email. A message of the previous engine has none.
type MessageStatus string

const (
	MessageStatusPending   MessageStatus = "pending"
	MessageStatusSent      MessageStatus = "sent"
	MessageStatusFailed    MessageStatus = "failed"
	MessageStatusExpired   MessageStatus = "expired"
	MessageStatusSkipped   MessageStatus = "skipped"
	MessageStatusCancelled MessageStatus = "cancelled"
)

// MessageStatuses is every status of a message.
var MessageStatuses = []MessageStatus{MessageStatusPending, MessageStatusSent, MessageStatusFailed,
	MessageStatusExpired, MessageStatusSkipped, MessageStatusCancelled}

// DeliveryState is what the provider reported after it accepted an email.
type DeliveryState string

const (
	DeliveryStateNone        DeliveryState = "none"
	DeliveryStateDelivered   DeliveryState = "delivered"
	DeliveryStateSoftBounced DeliveryState = "soft_bounced"
	DeliveryStateHardBounced DeliveryState = "hard_bounced"
	DeliveryStateComplained  DeliveryState = "complained"
)

// NotSentCause is why an email was not sent.
type NotSentCause string

const (
	NotSentCauseUnsubscribed         NotSentCause = "unsubscribed"
	NotSentCauseHardBounce           NotSentCause = "hard_bounce"
	NotSentCauseComplaint            NotSentCause = "complaint"
	NotSentCauseSoftBounceBlock      NotSentCause = "soft_bounce_block"
	NotSentCauseRemovedFromList      NotSentCause = "removed_from_list"
	NotSentCauseListDeleted          NotSentCause = "list_deleted"
	NotSentCauseDoubleOptinPending   NotSentCause = "double_optin_pending"
	NotSentCauseContactDeleted       NotSentCause = "contact_deleted"
	NotSentCauseAddressChanged       NotSentCause = "address_changed"
	NotSentCauseAutomationExited     NotSentCause = "automation_exited"
	NotSentCauseExpired              NotSentCause = "expired"
	NotSentCauseExpiredWhilePaused   NotSentCause = "expired_while_paused"
	NotSentCauseBroadcastCancelled   NotSentCause = "broadcast_cancelled"
	NotSentCauseBuildError           NotSentCause = "build_error"
	NotSentCauseDataFeedError        NotSentCause = "data_feed_error"
	NotSentCauseSenderRemoved        NotSentCause = "sender_removed"
	NotSentCauseTemplateDeleted      NotSentCause = "template_deleted"
	NotSentCauseRecipientRefused     NotSentCause = "recipient_refused"
	NotSentCauseIntegrationDeleted   NotSentCause = "integration_deleted"
	NotSentCauseProviderRetired      NotSentCause = "provider_retired"
	NotSentCauseMaxAttemptsExhausted NotSentCause = "max_attempts_exhausted"
	NotSentCauseProviderRefused      NotSentCause = "provider_refused"
)

// NotSentCauses is every cause of an email that was not sent.
var NotSentCauses = []NotSentCause{
	NotSentCauseUnsubscribed,
	NotSentCauseHardBounce,
	NotSentCauseComplaint,
	NotSentCauseSoftBounceBlock,
	NotSentCauseRemovedFromList,
	NotSentCauseListDeleted,
	NotSentCauseDoubleOptinPending,
	NotSentCauseContactDeleted,
	NotSentCauseAddressChanged,
	NotSentCauseAutomationExited,
	NotSentCauseExpired,
	NotSentCauseExpiredWhilePaused,
	NotSentCauseBroadcastCancelled,
	NotSentCauseBuildError,
	NotSentCauseDataFeedError,
	NotSentCauseSenderRemoved,
	NotSentCauseTemplateDeleted,
	NotSentCauseRecipientRefused,
	NotSentCauseIntegrationDeleted,
	NotSentCauseProviderRetired,
	NotSentCauseMaxAttemptsExhausted,
	NotSentCauseProviderRefused,
}

// DeferReason is why an email waits before its next attempt.
type DeferReason string

const (
	DeferReasonRateLimit           DeferReason = "rate_limit"
	DeferReasonDailyQuota          DeferReason = "daily_quota"
	DeferReasonCircuitOpen         DeferReason = "circuit_open"
	DeferReasonCap24h              DeferReason = "cap_24h"
	DeferReasonCapMonth            DeferReason = "cap_month"
	DeferReasonIntegrationDisabled DeferReason = "integration_disabled"
	DeferReasonTransientError      DeferReason = "transient_error"
	DeferReasonAmbiguousRetry      DeferReason = "ambiguous_retry"
)

// SuppressionCause is why an address no longer receives emails.
type SuppressionCause string

const (
	SuppressionCauseHardBounce SuppressionCause = "hard_bounce"
	SuppressionCauseComplaint  SuppressionCause = "complaint"
	SuppressionCauseSoftBounce SuppressionCause = "soft_bounce"
)

// SuppressionOrigin is what told us to suppress an address.
type SuppressionOrigin string

const (
	SuppressionOriginProviderWebhook     SuppressionOrigin = "provider_webhook"
	SuppressionOriginProviderAPIRefusal  SuppressionOrigin = "provider_api_refusal"
	SuppressionOriginSMTPRcptRefusal     SuppressionOrigin = "smtp_rcpt_refusal"
	SuppressionOriginSoftBounceThreshold SuppressionOrigin = "soft_bounce_threshold"
	SuppressionOriginMigration           SuppressionOrigin = "migration"
)

// SuppressionLiftOrigin is what lifted a suppression.
type SuppressionLiftOrigin string

const (
	SuppressionLiftOriginManual                SuppressionLiftOrigin = "manual"
	SuppressionLiftOriginDoubleOptin           SuppressionLiftOrigin = "double_optin"
	SuppressionLiftOriginTransactionalDelivery SuppressionLiftOrigin = "transactional_delivery"
	SuppressionLiftOriginSoftBounceRecount     SuppressionLiftOrigin = "soft_bounce_recount"
)

// SendEffectKind is a side effect of sending, written with the outcome that causes it and
// carried out later.
type SendEffectKind string

const (
	SendEffectKindTimelineEvent            SendEffectKind = "timeline_event"
	SendEffectKindOutgoingWebhook          SendEffectKind = "outgoing_webhook"
	SendEffectKindBroadcastAnnotation      SendEffectKind = "broadcast_annotation"
	SendEffectKindBroadcastFinishedWebhook SendEffectKind = "broadcast_finished_webhook"
	SendEffectKindChainDownAlert           SendEffectKind = "chain_down_alert"
	SendEffectKindAutomationExitOnReply    SendEffectKind = "automation_exit_on_reply"
)

// CircuitBreakerState is whether an integration is used after repeated failures.
type CircuitBreakerState string

const (
	CircuitBreakerStateClosed  CircuitBreakerState = "closed"
	CircuitBreakerStateOpen    CircuitBreakerState = "open"
	CircuitBreakerStateProbing CircuitBreakerState = "probing"
)

// EngineMigrationStatus is where a workspace is in an upgrade of the engine.
type EngineMigrationStatus string

const (
	EngineMigrationStatusReady     EngineMigrationStatus = "ready"
	EngineMigrationStatusDraining  EngineMigrationStatus = "draining"
	EngineMigrationStatusMigrating EngineMigrationStatus = "migrating"
)

// BroadcastRecipientStatus is what became of a recipient in the frozen audience of a broadcast.
type BroadcastRecipientStatus string

const (
	BroadcastRecipientStatusPending      BroadcastRecipientStatus = "pending"
	BroadcastRecipientStatusMaterialized BroadcastRecipientStatus = "materialized"
)

// BroadcastABPhase is where the A/B test of a broadcast is.
type BroadcastABPhase string

const (
	BroadcastABPhaseNone          BroadcastABPhase = "none"
	BroadcastABPhaseTesting       BroadcastABPhase = "testing"
	BroadcastABPhaseWaitingWinner BroadcastABPhase = "waiting_winner"
	BroadcastABPhaseSendingWinner BroadcastABPhase = "sending_winner"
)

// BroadcastWinnerOrigin is how the winner of an A/B test was chosen.
type BroadcastWinnerOrigin string

const (
	BroadcastWinnerOriginAutomatic              BroadcastWinnerOrigin = "automatic"
	BroadcastWinnerOriginAutomaticFallbackFirst BroadcastWinnerOrigin = "automatic_fallback_first"
	BroadcastWinnerOriginManual                 BroadcastWinnerOrigin = "manual"
)

// BroadcastPauseCause is why a broadcast is paused.
type BroadcastPauseCause string

const (
	BroadcastPauseCauseUserManual      BroadcastPauseCause = "user_manual"
	BroadcastPauseCauseDataFeedError   BroadcastPauseCause = "data_feed_error"
	BroadcastPauseCauseSenderRemoved   BroadcastPauseCause = "sender_removed"
	BroadcastPauseCauseTemplateDeleted BroadcastPauseCause = "template_deleted"
	BroadcastPauseCauseMonthlyCap      BroadcastPauseCause = "monthly_cap"
	BroadcastPauseCauseUpgrade         BroadcastPauseCause = "upgrade"
	// BroadcastPauseCauseLate is for a broadcast that nothing sent for a day after its time.
	BroadcastPauseCauseLate BroadcastPauseCause = "late"
)

// BroadcastFailureReason is why a broadcast failed.
type BroadcastFailureReason string

const (
	BroadcastFailureReasonListDeleted          BroadcastFailureReason = "list_deleted"
	BroadcastFailureReasonSegmentDeleted       BroadcastFailureReason = "segment_deleted"
	BroadcastFailureReasonExecutionMaxAttempts BroadcastFailureReason = "execution_max_attempts"
)

// BroadcastCopyState is the state of the frozen audience of a broadcast.
type BroadcastCopyState string

const (
	BroadcastCopyStateNone    BroadcastCopyState = "none"
	BroadcastCopyStateReady   BroadcastCopyState = "ready"
	BroadcastCopyStatePurging BroadcastCopyState = "purging"
	BroadcastCopyStatePurged  BroadcastCopyState = "purged"
)

// AttemptPhase is how far the exchange with the provider went. It is not stored.
type AttemptPhase string

const (
	// AttemptPhaseRefused is a refusal the provider stated, or a failure before the email left.
	AttemptPhaseRefused AttemptPhase = "refused"
	// AttemptPhaseNoAnswer is an email written to the provider that never answered.
	AttemptPhaseNoAnswer AttemptPhase = "no_answer"
	// AttemptPhaseUnknown is an exchange nothing can be said about.
	AttemptPhaseUnknown AttemptPhase = "unknown"
	// AttemptPhaseAccepted is an email the provider took.
	AttemptPhaseAccepted AttemptPhase = "accepted"
)

// RefusalTarget is what a refusal is about. It is not stored.
type RefusalTarget string

const (
	// RefusalTargetProvider is a temporary failure of the provider.
	RefusalTargetProvider RefusalTarget = "provider"
	// RefusalTargetRate is a provider asking to slow down.
	RefusalTargetRate RefusalTarget = "rate"
	// RefusalTargetDailyQuota is a daily quota used up at the provider.
	RefusalTargetDailyQuota RefusalTarget = "daily_quota"
	// RefusalTargetAccount is an account or a sender the provider refuses.
	RefusalTargetAccount RefusalTarget = "account"
	// RefusalTargetRecipient is an address the provider refuses.
	RefusalTargetRecipient RefusalTarget = "recipient"
	// RefusalTargetContent is an email that cannot be built: template, attachment or DKIM key.
	RefusalTargetContent RefusalTarget = "content"
	// RefusalTargetLocal is a temporary failure on our side, such as a slow database.
	RefusalTargetLocal RefusalTarget = "local"
	// RefusalTargetUnknown is a refusal the provider stated without a cause we can tell. The
	// email was not taken.
	RefusalTargetUnknown RefusalTarget = "unknown"
)
