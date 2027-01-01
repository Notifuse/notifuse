package domain

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Notifuse/notifuse/pkg/notifuse_mjml"
)

var (
	// ErrSendingBusy is an email the engine cannot take now. The same call can work later.
	ErrSendingBusy = errors.New("the email cannot be taken now: try again later")
	// ErrSendingDraining is ErrSendingBusy while the workspace is being upgraded.
	ErrSendingDraining = fmt.Errorf("the workspace is being upgraded: %w", ErrSendingBusy)
	// ErrSendingDemo is an email asked for in demo mode, where none is sent.
	ErrSendingDemo = errors.New("no email is sent in demo mode")
	// ErrSendingNoProvider is a workspace with no integration for this email.
	ErrSendingNoProvider = errors.New("no email provider configured")
	// ErrSendAdmissionRetry is an admission that met a concurrent write and wrote nothing. The
	// caller starts it again from its first read.
	ErrSendAdmissionRetry = errors.New("the email met a concurrent write")
	// ErrSendRecipientChanged is a contact that no longer has the address the email was built for.
	ErrSendRecipientChanged = errors.New("the contact has another address now")
	// ErrJourneyMoved is a journey that is no longer where the caller read it: another server
	// moved it on, or it ended. Nothing was written.
	ErrJourneyMoved = errors.New("the journey is no longer at this step")
)

// ErrRelaunchRefused is an email that cannot be sent again. Reason is a stable code.
type ErrRelaunchRefused struct{ Reason string }

func (e *ErrRelaunchRefused) Error() string {
	text, known := relaunchRefusals[e.Reason]
	if !known {
		text = e.Reason
	}
	return "the email cannot be sent again: " + text
}

var relaunchRefusals = map[string]string{
	"already_accepted":   "a provider accepted it",
	"still_running":      "it is still being sent",
	"inputs_gone":        fmt.Sprintf("only an email that failed in the last %d days can be, and not one of a broadcast, whose failed emails are sent again together", int(SendInputsRetention.Hours()/24)),
	"external_id_reused": "another email has its external_id",
	"demo_mode":          "this is a demo",
	"contact_deleted":    "its contact was deleted",
	"address_changed":    "its contact has another address now",
}

// SendBuildError is an email that cannot be built, however many times it is tried. Any other
// error of a build is a temporary one.
type SendBuildError struct {
	Cause NotSentCause
	Err   error
}

func (e *SendBuildError) Error() string { return e.Err.Error() }
func (e *SendBuildError) Unwrap() error { return e.Err }

// DirectSend is an email asked for one recipient: everything but a broadcast.
type DirectSend struct {
	WorkspaceID string
	Source      SendSource
	// MessageID is the id of the email, when the source already wrote it somewhere. Otherwise
	// it gets a new one.
	MessageID string
	// ExternalID is the key of the caller, which sends one email however many times it is given.
	ExternalID *string
	Contact    *Contact
	// CanWriteContacts tells whether the fields of Contact are written on the contact. Without
	// it, only its email is read. It does not apply to a source whose contact is already stored
	// (ContactIsStored).
	CanWriteContacts bool
	// NotificationID is the transactional notification to send. The two other sources give the
	// template, and the list when there is one.
	NotificationID string
	Channels       []TransactionalChannel
	TemplateID     string
	ListID         string
	// IntegrationID is the only integration allowed, when the source chooses one.
	IntegrationID string
	Data          MapOfAny
	Metadata      MapOfAny
	EmailOptions  EmailOptions
	Journey       *SendJourney
}

// ContactIsStored tells whether the source gives a contact it has just read, by its id.
func (s DirectSend) ContactIsStored() bool {
	return s.Source == SendSourceAutomation || s.Source == SendSourceDoubleOptin
}

// SendJourney is the automation step an email belongs to. The email and the step are written
// together, or not at all.
type SendJourney struct {
	AutomationID   string
	AutomationName string
	TriggerEvent   map[string]interface{}
	Advance        JourneyAdvance
}

// JourneyPosition is where a journey was when it was last read or written. A write of the
// journey requires it, so that a run that outlived its claim moves nothing.
type JourneyPosition struct {
	NodeID      *string
	ScheduledAt *time.Time
}

// JourneyAdvance moves a journey from a position to its next state.
type JourneyAdvance struct {
	From JourneyPosition
	// Next is the journey as it must be written.
	Next *ContactAutomation
	// Execution is the step that ran.
	Execution *NodeExecution
}

// DirectSendResult is the answer to a DirectSend.
type DirectSendResult struct {
	MessageID string
	// AlreadyKnown tells that an email already held the external ID: nothing was written.
	AlreadyKnown bool
	// Status is the one of the message: pending for an email just taken. It is empty for an email
	// of the previous engine.
	Status MessageStatus
	// PossibleDuplicate tells that an earlier email of the same external ID may have reached its
	// recipient, although it is recorded as not sent.
	PossibleDuplicate bool
	// JourneyScheduledAt is what was written on the journey.
	JourneyScheduledAt *time.Time
}

//go:generate mockgen -destination mocks/mock_direct_sender.go -package mocks github.com/Notifuse/notifuse/internal/domain DirectSender

// DirectSender takes the emails of one recipient. When it returns without an error, the email
// is stored and will be sent.
type DirectSender interface {
	Send(ctx context.Context, send DirectSend) (DirectSendResult, error)
	// Relaunch sends again an email that failed.
	Relaunch(ctx context.Context, workspaceID, messageID string) (DirectSendResult, error)
}

//go:generate mockgen -destination mocks/mock_test_send_recorder.go -package mocks github.com/Notifuse/notifuse/internal/domain TestSendRecorder

// TestSendRecorder records the emails someone sends to try a template. They leave at once, outside the queue,
// so that whoever asked for one sees what the provider answers.
type TestSendRecorder interface {
	// RecordTestSend writes the history of a test that a provider took, with what it announces. secretKey is the
	// key of the workspace.
	RecordTestSend(ctx context.Context, workspaceID, secretKey, integrationID string, message *MessageHistory) error
}

// SendEnvelope is what an email is built from, besides the data of its template. A relaunch
// also finds there how the email was asked for.
type SendEnvelope struct {
	Source              SendSource    `json:"source"`
	SourceID            string        `json:"source_id,omitempty"`
	Role                SendRole      `json:"role"`
	Commercial          bool          `json:"commercial"`
	Priority            int           `json:"priority"`
	Validity            time.Duration `json:"validity"`
	MaxAttempts         int           `json:"max_attempts"`
	ForcedIntegrationID string        `json:"forced_integration_id,omitempty"`
	OverrideHardBounce  bool          `json:"override_hard_bounce,omitempty"`
	ContactAutomationID string        `json:"contact_automation_id,omitempty"`
	AutomationName      string        `json:"automation_name,omitempty"`
	TemplateID          string        `json:"template_id"`
	ListID              string        `json:"list_id,omitempty"`
	// SenderID and SenderEmail are the sender chosen when the email was taken. The email keeps
	// it, or fails when it is gone.
	SenderID    string                         `json:"sender_id"`
	SenderEmail string                         `json:"sender_email"`
	Options     EmailOptions                   `json:"options"`
	Tracking    notifuse_mjml.TrackingSettings `json:"tracking"`
}

// Marketing tells which of the two integrations of the workspace sends the email.
func (e SendEnvelope) Marketing() bool { return e.Role == SendRoleMarketing }

// SendInputs is everything an email is built from. The attachments are in Attachments, never
// in Envelope.Options.
type SendInputs struct {
	Envelope    SendEnvelope
	Data        MapOfAny
	Metadata    MapOfAny
	Attachments []Attachment
}

// SealedSendInputs is SendInputs as it is stored, encrypted for one request.
type SealedSendInputs struct {
	Envelope     string
	TemplateData string
	Attachments  string
}

// Size is how much the inputs take in the database.
func (s SealedSendInputs) Size() int {
	return len(s.Envelope) + len(s.TemplateData) + len(s.Attachments)
}

// SendRequest is an email that still has to be sent (table send_requests).
type SendRequest struct {
	ID                  string
	Source              SendSource
	SourceID            string
	Role                SendRole
	Commercial          bool
	Priority            int
	ContactID           string
	ContactEmail        string
	ListID              string
	ContactAutomationID string
	TemplateID          string
	TemplateVersion     int64
	Status              SendRequestStatus
	ExpiresAt           time.Time
	ClaimToken          string
	LeaseUntil          time.Time
	// Attempts counts the attempts started, the one under way included.
	Attempts            int
	MaxAttempts         int
	ForcedIntegrationID string
	PinnedIntegrationID string
	OverrideHardBounce  bool
	// Variation is the number of the variation an email of a broadcast is made from, from 1, and
	// ResumeSeq the number of times the broadcast had been resumed when the email was claimed.
	Variation int
	ResumeSeq int
}

// RequiredIntegrationID is the only integration that may send the email, or "" when the one of
// its role does.
func (r SendRequest) RequiredIntegrationID() string {
	if r.PinnedIntegrationID != "" {
		return r.PinnedIntegrationID
	}
	return r.ForcedIntegrationID
}

// SendNotificationSettings is what a notification says of its emails, beyond its templates.
type SendNotificationSettings struct {
	// Validity is how long its emails can wait, 0 when nothing is set.
	Validity           time.Duration
	OverrideHardBounce bool
}

// SendContactPreview is the contact an email will be sent to, as it will be once written.
type SendContactPreview struct {
	Lookup  ContactUpsertLookup
	Contact *Contact
}

// SendKeyState is what the emails already asked for say of an external ID.
type SendKeyState struct {
	// MessageID is the email that holds the key, or "" when the key can be used.
	MessageID string
	// Status is the one of that email, empty for an email of the previous engine.
	Status MessageStatus
	// Ambiguous tells whether an email of this key may have been sent without us knowing.
	Ambiguous bool
}

// SendAdmission is a direct send ready to be written.
type SendAdmission struct {
	Request    SendRequest
	Validity   time.Duration
	ExternalID *string
	// Contact is written as an upsert does, unless ContactIsStored: it is then only locked, and
	// must still have the address the email was built for.
	Contact         *Contact
	ContactIsStored bool
	EmailOnly       bool
	ChannelOptions  *ChannelOptions
	Attachments     []AttachmentMetadata
	Inputs          SealedSendInputs
	Journey         *JourneyAdvance
}

// SendInputsRetention is how long the inputs of a failed email are kept, for a relaunch.
const SendInputsRetention = 7 * 24 * time.Hour

// SendRelaunchState is what is known of an email someone wants to send again, read under lock.
type SendRelaunchState struct {
	Accepted  bool
	Concluded bool
	// HasInputs tells whether its inputs are stored, and younger than SendInputsRetention.
	HasInputs      bool
	ExternalIDFree bool
	// ContactGone and AddressChanged tell that the recipient is no longer the one of the email.
	ContactGone    bool
	AddressChanged bool
	Waiting        int
	// Ambiguous tells whether an attempt may have reached the recipient, through IntegrationID.
	Ambiguous     bool
	IntegrationID string
	Envelope      string
}

// SendRequestPlan is the request a relaunch writes.
type SendRequestPlan struct {
	Request  SendRequest
	Validity time.Duration
}
