package domain

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Notifuse/notifuse/pkg/notifuse_mjml"
)

//go:generate mockgen -destination mocks/mock_broadcast_service.go -package mocks github.com/Notifuse/notifuse/internal/domain BroadcastService
//go:generate mockgen -destination mocks/mock_broadcast_repository.go -package mocks github.com/Notifuse/notifuse/internal/domain BroadcastRepository

// BroadcastStatus defines the current status of a broadcast
type BroadcastStatus string

const (
	BroadcastStatusDraft     BroadcastStatus = "draft"
	BroadcastStatusScheduled BroadcastStatus = "scheduled"
	BroadcastStatusSending   BroadcastStatus = "sending"
	BroadcastStatusPaused    BroadcastStatus = "paused"
	BroadcastStatusCompleted BroadcastStatus = "completed" // every email has an outcome
	BroadcastStatusCancelled BroadcastStatus = "cancelled"
	BroadcastStatusFailed    BroadcastStatus = "failed"
)

// BroadcastStatuses returns every status a broadcast can have.
func BroadcastStatuses() []BroadcastStatus {
	return []BroadcastStatus{BroadcastStatusDraft, BroadcastStatusScheduled, BroadcastStatusSending, BroadcastStatusPaused,
		BroadcastStatusCompleted, BroadcastStatusCancelled, BroadcastStatusFailed}
}

// IsValid reports whether s is one of the known broadcast statuses.
func (s BroadcastStatus) IsValid() bool {
	return slices.Contains(BroadcastStatuses(), s)
}

// TestWinnerMetric defines the metric used to determine the winning A/B test variation
type TestWinnerMetric string

const (
	TestWinnerMetricOpenRate  TestWinnerMetric = "open_rate"
	TestWinnerMetricClickRate TestWinnerMetric = "click_rate"
)

// BroadcastTestSettings contains configuration for A/B testing
type BroadcastTestSettings struct {
	Enabled              bool                 `json:"enabled"`
	SamplePercentage     int                  `json:"sample_percentage"`
	AutoSendWinner       bool                 `json:"auto_send_winner"`
	AutoSendWinnerMetric TestWinnerMetric     `json:"auto_send_winner_metric,omitempty"`
	TestDurationHours    int                  `json:"test_duration_hours,omitempty"`
	Variations           []BroadcastVariation `json:"variations"`
}

// Value implements the driver.Valuer interface for database serialization
func (b BroadcastTestSettings) Value() (driver.Value, error) {
	return json.Marshal(b)
}

// MarshalJSON implements custom JSON marshaling to ensure Variations is never null
func (b BroadcastTestSettings) MarshalJSON() ([]byte, error) {
	type Alias BroadcastTestSettings
	// Ensure Variations is an empty array, not null
	if b.Variations == nil {
		b.Variations = []BroadcastVariation{}
	}
	return json.Marshal((*Alias)(&b))
}

// Scan implements the sql.Scanner interface for database deserialization
func (b *BroadcastTestSettings) Scan(value interface{}) error {
	if value == nil {
		return nil
	}

	v, ok := value.([]byte)
	if !ok {
		return fmt.Errorf("type assertion to []byte failed")
	}

	cloned := bytes.Clone(v)
	if err := json.Unmarshal(cloned, b); err != nil {
		return err
	}

	// Ensure Variations is never nil to prevent frontend crashes
	if b.Variations == nil {
		b.Variations = []BroadcastVariation{}
	}

	return nil
}

// BroadcastVariation represents a single variation in an A/B test
type BroadcastVariation struct {
	VariationName string `json:"variation_name"`
	TemplateID    string `json:"template_id"`
	// SenderID is the integration sender this variation is sent from, chosen on the
	// broadcast. Empty: the template's sender.
	SenderID string            `json:"sender_id,omitempty"`
	Metrics  *VariationMetrics `json:"metrics,omitempty"`
	// joined servers-side
	Template *Template `json:"template,omitempty"`
}

// Value implements the driver.Valuer interface for database serialization
func (v BroadcastVariation) Value() (driver.Value, error) {
	return json.Marshal(v)
}

// Scan implements the sql.Scanner interface for database deserialization
func (v *BroadcastVariation) Scan(value interface{}) error {
	if value == nil {
		return nil
	}

	b, ok := value.([]byte)
	if !ok {
		return fmt.Errorf("type assertion to []byte failed")
	}

	cloned := bytes.Clone(b)
	return json.Unmarshal(cloned, v)
}

// VariationMetrics contains performance metrics for a variation
type VariationMetrics struct {
	Recipients   int `json:"recipients"`
	Delivered    int `json:"delivered"`
	Opens        int `json:"opens"`
	Clicks       int `json:"clicks"`
	Bounced      int `json:"bounced"`
	Complained   int `json:"complained"`
	Unsubscribed int `json:"unsubscribed"`
}

// Value implements the driver.Valuer interface for database serialization
func (m VariationMetrics) Value() (driver.Value, error) {
	return json.Marshal(m)
}

// Scan implements the sql.Scanner interface for database deserialization
func (m *VariationMetrics) Scan(value interface{}) error {
	if value == nil {
		return nil
	}

	b, ok := value.([]byte)
	if !ok {
		return fmt.Errorf("type assertion to []byte failed")
	}

	cloned := bytes.Clone(b)
	return json.Unmarshal(cloned, m)
}

// AudienceSettings defines how recipients are determined for a broadcast
type AudienceSettings struct {
	List     string   `json:"list,omitempty"`
	Segments []string `json:"segments,omitempty"`
	// ExcludeUnsubscribed says the same as Broadcast.Commercial, which is what is kept.
	ExcludeUnsubscribed bool `json:"exclude_unsubscribed"`
}

// Value implements the driver.Valuer interface for database serialization
func (a AudienceSettings) Value() (driver.Value, error) {
	return json.Marshal(a)
}

// Scan implements the sql.Scanner interface for database deserialization
func (a *AudienceSettings) Scan(value interface{}) error {
	if value == nil {
		return nil
	}

	b, ok := value.([]byte)
	if !ok {
		return fmt.Errorf("type assertion to []byte failed")
	}

	cloned := bytes.Clone(b)
	return json.Unmarshal(cloned, a)
}

// ScheduleSettings defines when a broadcast will be sent
type ScheduleSettings struct {
	IsScheduled          bool   `json:"is_scheduled"`
	ScheduledDate        string `json:"scheduled_date,omitempty"` // Format: YYYY-MM-dd
	ScheduledTime        string `json:"scheduled_time,omitempty"` // Format: HH:mm
	Timezone             string `json:"timezone,omitempty"`       // IANA timezone format, e.g. "America/New_York"
	UseRecipientTimezone bool   `json:"use_recipient_timezone"`
}

// ParseScheduledDateTime parses the ScheduledDate and ScheduledTime fields and returns a time.Time
func (s *ScheduleSettings) ParseScheduledDateTime() (time.Time, error) {
	if s.ScheduledDate == "" || s.ScheduledTime == "" {
		return time.Time{}, nil
	}

	datetime := fmt.Sprintf("%s %s", s.ScheduledDate, s.ScheduledTime)
	var t time.Time
	var err error

	if s.Timezone == "" {
		t, err = time.Parse("2006-01-02 15:04", datetime)
		if err != nil {
			return time.Time{}, err
		}
	} else {
		loc, err := time.LoadLocation(s.Timezone)
		if err != nil {
			return time.Time{}, fmt.Errorf("invalid timezone: %s", err)
		}

		t, err = time.ParseInLocation("2006-01-02 15:04", datetime, loc)
		if err != nil {
			return time.Time{}, err
		}
	}

	return t, nil
}

// Broadcast represents a broadcast message campaign. What decides where it is belongs to the sending
// engine: BroadcastRepository reads it and never writes it.
type Broadcast struct {
	ID          string          `json:"id"`
	WorkspaceID string          `json:"workspace_id"`
	Name        string          `json:"name"`
	ChannelType string          `json:"channel_type"` // email, sms, push, etc.
	Status      BroadcastStatus `json:"status"`
	// Commercial tells that the broadcast leaves out who unsubscribed from its list. The others are
	// notices that every member must receive.
	Commercial bool             `json:"commercial"`
	Audience   AudienceSettings `json:"audience"`
	// ScheduledAt is when it starts, or was to start.
	ScheduledAt *time.Time `json:"scheduled_at,omitempty"`
	// Schedule says ScheduledAt in the form of the previous version, in UTC.
	Schedule      ScheduleSettings      `json:"schedule"`
	TestSettings  BroadcastTestSettings `json:"test_settings"`
	UTMParameters *UTMParameters        `json:"utm_parameters,omitempty"`
	Metadata      MapOfAny              `json:"metadata,omitempty"`
	// ABPhase is where the A/B test is.
	ABPhase               BroadcastABPhase      `json:"ab_phase"`
	WinningTemplate       *string               `json:"winning_template,omitempty"`
	WinnerSelectionOrigin BroadcastWinnerOrigin `json:"winner_selection_origin,omitempty"`
	TestSentAt            *time.Time            `json:"test_sent_at,omitempty"`
	WinnerSentAt          *time.Time            `json:"winner_sent_at,omitempty"`
	// TestPausedSeconds is the time an A/B test waiting for its winner spent paused: the
	// automatic winner is picked once the test duration has passed without it.
	TestPausedSeconds int `json:"test_paused_seconds,omitempty"`
	// AudienceTotal is how many contacts it is for, once it started.
	AudienceTotal int `json:"audience_total"`
	// EnqueuedCount says AudienceTotal under the name of the previous version.
	EnqueuedCount int                    `json:"enqueued_count"`
	CreatedAt     time.Time              `json:"created_at"`
	UpdatedAt     time.Time              `json:"updated_at"`
	StartedAt     *time.Time             `json:"started_at,omitempty"`
	CompletedAt   *time.Time             `json:"completed_at,omitempty"`
	CancelledAt   *time.Time             `json:"cancelled_at,omitempty"`
	PausedAt      *time.Time             `json:"paused_at,omitempty"`
	PauseCause    BroadcastPauseCause    `json:"pause_cause,omitempty"`
	PauseReason   *string                `json:"pause_reason,omitempty"`
	FailedAt      *time.Time             `json:"failed_at,omitempty"`
	FailureReason BroadcastFailureReason `json:"failure_reason,omitempty"`

	// Data feed settings (global and recipient feeds)
	DataFeed *DataFeedSettings `json:"data_feed,omitempty"`

	// TrackingMode is "" (follow the workspace and each contact's consent) or
	// BroadcastTrackingModeNoTracking (no open pixel, no click redirect; UTM
	// parameters are kept).
	TrackingMode string `json:"tracking_mode,omitempty"`
}

// broadcastPauseReasons says in a sentence why a broadcast is paused. A pause of its user needs none.
var broadcastPauseReasons = map[BroadcastPauseCause]string{
	BroadcastPauseCauseDataFeedError:   "A data feed could not be read.",
	BroadcastPauseCauseSenderRemoved:   "The sender does not exist anymore.",
	BroadcastPauseCauseTemplateDeleted: "The template does not exist anymore.",
	BroadcastPauseCauseMonthlyCap:      "The monthly sending limit is reached.",
	BroadcastPauseCauseUpgrade:         "The broadcast was paused during an upgrade.",
	BroadcastPauseCauseLate:            "The broadcast is more than a day late.",
}

// FillPreviousFields says the audience, the date, the number of recipients and the pause of a broadcast the
// way the previous version did too.
func (b *Broadcast) FillPreviousFields() {
	if reason := broadcastPauseReasons[b.PauseCause]; reason != "" && b.PauseReason == nil {
		b.PauseReason = &reason
	}
	b.Audience.ExcludeUnsubscribed = b.Commercial
	b.EnqueuedCount = b.AudienceTotal
	b.Schedule = ScheduleSettings{}
	if b.ScheduledAt != nil {
		at := b.ScheduledAt.UTC()
		b.Schedule = ScheduleSettings{IsScheduled: b.Status != BroadcastStatusDraft, ScheduledDate: at.Format("2006-01-02"), ScheduledTime: at.Format("15:04"), Timezone: "UTC"}
	}
}

// BroadcastTrackingModeNoTracking turns tracking off for every recipient of a
// broadcast. The transactional "disabled" mode, which also drops the UTM
// parameters, is not offered to broadcasts.
const BroadcastTrackingModeNoTracking = notifuse_mjml.TrackingModeNoTracking

// canonicalBroadcastTrackingMode stores "inherit" as "", its meaning.
func canonicalBroadcastTrackingMode(mode string) string {
	if mode == notifuse_mjml.TrackingModeInherit {
		return ""
	}
	return mode
}

// SendsListUnsubscribeHeader reports whether the broadcast's emails carry the RFC 8058
// List-Unsubscribe and List-Unsubscribe-Post headers. A broadcast that keeps the list's
// unsubscribed contacts is a notice every member must receive (security, outage, legal), so
// its emails offer no one-click unsubscribe. The template's unsubscribe variables are not
// affected.
func (b *Broadcast) SendsListUnsubscribeHeader() bool {
	return b != nil && b.Commercial
}

// ListUnsubscribeURL is the RFC 8058 List-Unsubscribe URL of a broadcast email rendered with
// data: its oneclick_unsubscribe_url, or "" when the broadcast sends no such header or the
// data has no such URL.
func (b *Broadcast) ListUnsubscribeURL(data map[string]interface{}) string {
	if !b.SendsListUnsubscribeHeader() {
		return ""
	}
	url, _ := data["oneclick_unsubscribe_url"].(string)
	return url
}

// UTMParameters contains UTM tracking parameters for the broadcast
type UTMParameters struct {
	Source   string `json:"source,omitempty"`
	Medium   string `json:"medium,omitempty"`
	Campaign string `json:"campaign,omitempty"`
	Term     string `json:"term,omitempty"`
	Content  string `json:"content,omitempty"`
}

// Value implements the driver.Valuer interface for database serialization
func (u UTMParameters) Value() (driver.Value, error) {
	return json.Marshal(u)
}

// Scan implements the sql.Scanner interface for database deserialization
func (u *UTMParameters) Scan(value interface{}) error {
	if value == nil {
		return nil
	}

	b, ok := value.([]byte)
	if !ok {
		return fmt.Errorf("type assertion to []byte failed")
	}

	cloned := bytes.Clone(b)
	return json.Unmarshal(cloned, u)
}

// MaxABTestHours is the longest an A/B test can last before its winner is chosen.
const MaxABTestHours = 72

// Validate validates the broadcast struct
func (b *Broadcast) Validate() error {
	if b.WorkspaceID == "" {
		return fmt.Errorf("workspace_id is required")
	}

	if !b.Status.IsValid() {
		return fmt.Errorf("invalid broadcast status: %s", b.Status)
	}

	settings := BroadcastSettings{Name: b.Name, Commercial: b.Commercial, Audience: b.Audience, Test: b.TestSettings, UTM: b.UTMParameters,
		DataFeed: b.DataFeed, TrackingMode: b.TrackingMode, Metadata: b.Metadata}
	b.TrackingMode = canonicalBroadcastTrackingMode(b.TrackingMode)
	return settings.Validate()
}

// CreateBroadcastRequest defines the request to create a new broadcast.
// Note: Scheduling must be done via the ScheduleBroadcastRequest after creation.
type CreateBroadcastRequest struct {
	WorkspaceID   string                `json:"workspace_id"`
	Name          string                `json:"name"`
	Audience      AudienceSettings      `json:"audience"`
	TestSettings  BroadcastTestSettings `json:"test_settings"`
	UTMParameters *UTMParameters        `json:"utm_parameters,omitempty"`
	Metadata      MapOfAny              `json:"metadata,omitempty"`
	DataFeed      *DataFeedSettings     `json:"data_feed,omitempty"`
	TrackingMode  string                `json:"tracking_mode,omitempty"`

	// Written by UnmarshalJSON only. A request assembled in Go has no wire body to read
	// presence from, so it keeps the exclude_unsubscribed value it was given.
	audienceExcludeUnsubscribedOmitted bool
}

// UnmarshalJSON decodes the request and records whether the audience carried
// exclude_unsubscribed. A plain bool reads an omitted key as false, which would mail the
// list's unsubscribed contacts to every API client that never heard of the key; Validate
// turns an omitted key into true instead, the console's default. A null counts as
// omitted.
func (r *CreateBroadcastRequest) UnmarshalJSON(data []byte) error {
	// The alias drops the methods, so this does not recurse.
	type alias CreateBroadcastRequest
	if err := json.Unmarshal(data, (*alias)(r)); err != nil {
		return err
	}

	var sent map[string]json.RawMessage
	if err := json.Unmarshal(data, &sent); err != nil {
		return err
	}

	// The decode above has already accepted the audience as an object or a null.
	var audience map[string]json.RawMessage
	if !jsonKeyOmitted(sent, "audience") {
		if err := json.Unmarshal(sent["audience"], &audience); err != nil {
			return err
		}
	}
	r.audienceExcludeUnsubscribedOmitted = jsonKeyOmitted(audience, "exclude_unsubscribed")

	return nil
}

// Validate validates the create broadcast request
func (r *CreateBroadcastRequest) Validate() (*Broadcast, error) {
	audience := r.Audience
	if r.audienceExcludeUnsubscribedOmitted {
		audience.ExcludeUnsubscribed = true
	}

	broadcast := &Broadcast{
		WorkspaceID:   r.WorkspaceID,
		Name:          r.Name,
		Status:        BroadcastStatusDraft,
		Commercial:    audience.ExcludeUnsubscribed,
		ABPhase:       BroadcastABPhaseNone,
		Audience:      audience,
		TestSettings:  r.TestSettings,
		UTMParameters: r.UTMParameters,
		Metadata:      r.Metadata,
		DataFeed:      r.DataFeed,
		TrackingMode:  r.TrackingMode,
		CreatedAt:     time.Now().UTC(),
		UpdatedAt:     time.Now().UTC(),
	}

	if err := broadcast.Validate(); err != nil {
		return nil, err
	}

	return broadcast, nil
}

// UpdateBroadcastRequest defines the request to update an existing broadcast.
//
// The endpoint is a patch: a body that omits a key leaves the stored value alone. That matters because every
// optional field here has a meaningful zero value: an absent test_settings would unhook the variations that
// carry the broadcast's templates. The audience is a patch too, key by key: a body naming only its list
// retargets the broadcast, and keeps its segments and whom it leaves out.
//
// A nil pointer or map already says "absent" for utm_parameters and metadata, but AudienceSettings and
// BroadcastTestSettings are plain structs whose zero value is itself a legitimate payload, so their presence
// is recorded at decode time instead. The date is not here: broadcasts.schedule sets it.
type UpdateBroadcastRequest struct {
	WorkspaceID   string                `json:"workspace_id"`
	ID            string                `json:"id"`
	Name          string                `json:"name"`
	Audience      AudienceSettings      `json:"audience"`
	TestSettings  BroadcastTestSettings `json:"test_settings"`
	UTMParameters *UTMParameters        `json:"utm_parameters,omitempty"`
	Metadata      MapOfAny              `json:"metadata,omitempty"`
	DataFeed      *DataFeedSettings     `json:"data_feed,omitempty"`
	// TrackingMode is a patch: nil leaves the stored mode alone.
	TrackingMode *string `json:"tracking_mode,omitempty"`

	// Written by UnmarshalJSON only. A request assembled in Go has no wire body to read
	// presence from, so these stay false and every field is applied — what a caller
	// filling the struct in by hand means.
	testSettingsOmitted bool

	// The audience is recorded one key at a time: its own keys are what a client patches,
	// and each carries a separate decision about who the send reaches.
	audienceListOmitted                bool
	audienceSegmentsOmitted            bool
	audienceExcludeUnsubscribedOmitted bool
}

// UnmarshalJSON decodes the request and records which patch keys the body actually
// carried, so Edit can tell an omitted test_settings or audience key from one the client
// deliberately sent as zero.
//
// A null counts as omitted throughout: there is no set of test settings and no audience
// key a null could have meant, so it can only be a serializer writing out an
// absent optional.
func (r *UpdateBroadcastRequest) UnmarshalJSON(data []byte) error {
	// The alias drops the methods, so this does not recurse.
	type alias UpdateBroadcastRequest
	if err := json.Unmarshal(data, (*alias)(r)); err != nil {
		return err
	}

	var sent map[string]json.RawMessage
	if err := json.Unmarshal(data, &sent); err != nil {
		return err
	}

	r.testSettingsOmitted = jsonKeyOmitted(sent, "test_settings")

	// An absent or null audience leaves no keys behind, so every one of them reads as
	// omitted and the stored audience stands whole. The decode above has already accepted
	// the value as an object or a null, so nothing else can be in there.
	var audience map[string]json.RawMessage
	if !jsonKeyOmitted(sent, "audience") {
		if err := json.Unmarshal(sent["audience"], &audience); err != nil {
			return err
		}
	}

	r.audienceListOmitted = jsonKeyOmitted(audience, "list")
	r.audienceSegmentsOmitted = jsonKeyOmitted(audience, "segments")
	r.audienceExcludeUnsubscribedOmitted = jsonKeyOmitted(audience, "exclude_unsubscribed")

	return nil
}

// VariationSenderID returns the sender chosen on the broadcast for the variation sending
// templateID, or "" when the template's sender applies.
func (b *Broadcast) VariationSenderID(templateID string) string {
	if b == nil {
		return ""
	}
	for _, variation := range b.TestSettings.Variations {
		if variation.TemplateID == templateID {
			return variation.SenderID
		}
	}
	return ""
}

// CheckVariationSenders returns a ValidationError when a variation chooses a sender that
// is not one of provider's, the workspace's marketing email integration. Variations that
// keep their template's sender need no integration.
func CheckVariationSenders(provider *EmailProvider, variations []BroadcastVariation) error {
	for _, variation := range variations {
		if variation.SenderID == "" {
			continue
		}
		if provider == nil {
			return NewValidationError(fmt.Sprintf("the variation sending template %s chooses a sender, but the workspace has no marketing email integration", variation.TemplateID))
		}
		if !provider.HasSender(variation.SenderID) {
			return NewValidationError(fmt.Sprintf("sender %s, chosen for the variation sending template %s, is not a sender of the marketing email integration", variation.SenderID, variation.TemplateID))
		}
	}
	return nil
}

// Validate checks what the request says of itself. Whether the broadcast accepts the change is only known
// once it is read.
func (r *UpdateBroadcastRequest) Validate() error {
	if r.WorkspaceID == "" {
		return fmt.Errorf("workspace_id is required")
	}
	if r.ID == "" {
		return fmt.Errorf("broadcast id is required")
	}
	if r.Name == "" {
		return fmt.Errorf("name is required")
	}
	return nil
}

// Edit returns the change the request asks for.
func (r *UpdateBroadcastRequest) Edit() BroadcastEdit {
	edit := BroadcastEdit{Name: &r.Name, UTM: r.UTMParameters, Metadata: r.Metadata, DataFeed: r.DataFeed}
	if !r.audienceListOmitted {
		edit.List = &r.Audience.List
	}
	if !r.audienceSegmentsOmitted {
		edit.Segments = &r.Audience.Segments
	}
	if !r.audienceExcludeUnsubscribedOmitted {
		edit.Commercial = &r.Audience.ExcludeUnsubscribed
	}
	if !r.testSettingsOmitted {
		edit.Test = &r.TestSettings
	}
	if r.TrackingMode != nil {
		mode := canonicalBroadcastTrackingMode(*r.TrackingMode)
		edit.TrackingMode = &mode
	}
	return edit
}

// ScheduleBroadcastRequest defines the request to schedule a broadcast
type ScheduleBroadcastRequest struct {
	WorkspaceID          string `json:"workspace_id"`
	ID                   string `json:"id"`
	SendNow              bool   `json:"send_now"`
	ScheduledDate        string `json:"scheduled_date,omitempty"`
	ScheduledTime        string `json:"scheduled_time,omitempty"`
	Timezone             string `json:"timezone,omitempty"`
	UseRecipientTimezone bool   `json:"use_recipient_timezone"`
}

// Validate validates the schedule broadcast request
func (r *ScheduleBroadcastRequest) Validate() error {
	if r.WorkspaceID == "" {
		return fmt.Errorf("workspace_id is required")
	}

	if r.ID == "" {
		return fmt.Errorf("broadcast id is required")
	}

	if !r.SendNow {
		// If not sending now, we need scheduled date and time
		if r.ScheduledDate == "" || r.ScheduledTime == "" {
			return fmt.Errorf("scheduled_date and scheduled_time are required when not sending immediately")
		}

		// Validate date format (YYYY-MM-DD)
		if len(r.ScheduledDate) != 10 || r.ScheduledDate[4] != '-' || r.ScheduledDate[7] != '-' {
			return fmt.Errorf("scheduled date must be in YYYY-MM-DD format")
		}

		// Validate time format (HH:MM)
		if len(r.ScheduledTime) != 5 || r.ScheduledTime[2] != ':' {
			return fmt.Errorf("scheduled time must be in HH:MM format")
		}

		// If a timezone is specified, validate it
		if r.Timezone != "" {
			_, err := time.LoadLocation(r.Timezone)
			if err != nil {
				return fmt.Errorf("invalid timezone: %s", err)
			}
		}
	}

	return nil
}

// At returns when the broadcast is to start, or the zero time for now.
func (r *ScheduleBroadcastRequest) At() (time.Time, error) {
	if r.SendNow {
		return time.Time{}, nil
	}
	schedule := ScheduleSettings{ScheduledDate: r.ScheduledDate, ScheduledTime: r.ScheduledTime, Timezone: r.Timezone}
	return schedule.ParseScheduledDateTime()
}

// PauseBroadcastRequest defines the request to pause a sending broadcast
type PauseBroadcastRequest struct {
	WorkspaceID string `json:"workspace_id"`
	ID          string `json:"id"`
}

// Validate validates the pause broadcast request
func (r *PauseBroadcastRequest) Validate() error {
	if r.WorkspaceID == "" {
		return fmt.Errorf("workspace_id is required")
	}

	if r.ID == "" {
		return fmt.Errorf("broadcast id is required")
	}

	return nil
}

// RetryFailedBroadcastRequest defines the request to requeue the recipients a
// broadcast gave up on.
type RetryFailedBroadcastRequest struct {
	WorkspaceID string `json:"workspace_id"`
	ID          string `json:"id"`
}

// Validate validates the retry request
func (r *RetryFailedBroadcastRequest) Validate() error {
	if r.WorkspaceID == "" {
		return fmt.Errorf("workspace_id is required")
	}

	if r.ID == "" {
		return fmt.Errorf("broadcast id is required")
	}

	return nil
}

// ResumeBroadcastRequest defines the request to resume a paused broadcast
type ResumeBroadcastRequest struct {
	WorkspaceID string `json:"workspace_id"`
	ID          string `json:"id"`
}

// Validate validates the resume broadcast request
func (r *ResumeBroadcastRequest) Validate() error {
	if r.WorkspaceID == "" {
		return fmt.Errorf("workspace_id is required")
	}

	if r.ID == "" {
		return fmt.Errorf("broadcast id is required")
	}

	return nil
}

// CancelBroadcastRequest defines the request to cancel a scheduled broadcast
type CancelBroadcastRequest struct {
	WorkspaceID string `json:"workspace_id"`
	ID          string `json:"id"`
}

// Validate validates the cancel broadcast request
func (r *CancelBroadcastRequest) Validate() error {
	if r.WorkspaceID == "" {
		return fmt.Errorf("workspace_id is required")
	}

	if r.ID == "" {
		return fmt.Errorf("broadcast id is required")
	}

	return nil
}

// UnscheduleBroadcastRequest defines the request to send a scheduled broadcast back to draft
type UnscheduleBroadcastRequest struct {
	WorkspaceID string `json:"workspace_id"`
	ID          string `json:"id"`
}

// Validate validates the unschedule broadcast request
func (r *UnscheduleBroadcastRequest) Validate() error {
	if r.WorkspaceID == "" {
		return fmt.Errorf("workspace_id is required")
	}

	if r.ID == "" {
		return fmt.Errorf("broadcast id is required")
	}

	return nil
}

// DeleteBroadcastRequest defines the request to delete a broadcast
type DeleteBroadcastRequest struct {
	WorkspaceID string `json:"workspace_id"`
	ID          string `json:"id"`
}

// Validate validates the delete broadcast request
func (r *DeleteBroadcastRequest) Validate() error {
	if r.WorkspaceID == "" {
		return fmt.Errorf("workspace_id is required")
	}

	if r.ID == "" {
		return fmt.Errorf("broadcast id is required")
	}

	return nil
}

// ListBroadcastsParams defines parameters for listing broadcasts with pagination
type ListBroadcastsParams struct {
	WorkspaceID string
	// Status filters by a single status. Deprecated: prefer Statuses for
	// multi-status filtering. Kept for backward compatibility.
	Status BroadcastStatus
	// Statuses filters broadcasts whose status is any of the provided values.
	// When non-empty it takes precedence over Status.
	Statuses []BroadcastStatus
	// Search is a case-insensitive substring match on the broadcast name.
	Search        string
	Limit         int
	Offset        int
	WithTemplates bool // Whether to fetch and include template details for each variation
	// WithStatusCounts also counts the broadcasts of each status, under every filter but
	// the status one.
	WithStatusCounts bool
	// StartedAfter keeps the broadcasts that started at or after this instant; one that
	// never started is left out.
	StartedAfter *time.Time
}

// BroadcastListResponse defines the response for listing broadcasts
type BroadcastListResponse struct {
	Broadcasts []*Broadcast `json:"broadcasts"`
	TotalCount int          `json:"total_count"`
	// StatusCounts is set only with ListBroadcastsParams.WithStatusCounts. A status without
	// broadcast is absent.
	StatusCounts map[BroadcastStatus]int `json:"status_counts,omitempty"`
}

// EstimateAudienceRequest is the body of broadcasts.estimateAudience.
type EstimateAudienceRequest struct {
	WorkspaceID string           `json:"workspace_id"`
	Audience    AudienceSettings `json:"audience"`
}

// UnmarshalJSON reads an omitted or null exclude_unsubscribed as true, as
// broadcasts.create does, so the estimate counts what that broadcast would send to.
func (r *EstimateAudienceRequest) UnmarshalJSON(data []byte) error {
	type alias EstimateAudienceRequest
	if err := json.Unmarshal(data, (*alias)(r)); err != nil {
		return err
	}
	var sent map[string]json.RawMessage
	if err := json.Unmarshal(data, &sent); err != nil {
		return err
	}
	var audience map[string]json.RawMessage
	if !jsonKeyOmitted(sent, "audience") {
		if err := json.Unmarshal(sent["audience"], &audience); err != nil {
			return err
		}
	}
	if jsonKeyOmitted(audience, "exclude_unsubscribed") {
		r.Audience.ExcludeUnsubscribed = true
	}
	return nil
}

// Validate checks the request. The number of segments is not capped, as for a send.
func (r *EstimateAudienceRequest) Validate() error {
	if r.WorkspaceID == "" {
		return fmt.Errorf("workspace_id is required")
	}
	if r.Audience.List == "" {
		return fmt.Errorf("audience.list is required")
	}
	return nil
}

// SendToIndividualRequest defines the request to send a broadcast to an individual
type SendToIndividualRequest struct {
	WorkspaceID    string `json:"workspace_id"`
	BroadcastID    string `json:"broadcast_id"`
	RecipientEmail string `json:"recipient_email"`
	// ContactID designates the recipient by its contact id: the email goes to the address
	// that contact holds. Given with RecipientEmail, the contact must hold that address.
	ContactID  string `json:"contact_id,omitempty"`
	TemplateID string `json:"template_id,omitempty"`
}

// Validate validates the send to individual request
func (r *SendToIndividualRequest) Validate() error {
	if r.WorkspaceID == "" {
		return fmt.Errorf("workspace_id is required")
	}

	if r.BroadcastID == "" {
		return fmt.Errorf("broadcast_id is required")
	}

	r.ContactID = strings.ToLower(strings.TrimSpace(r.ContactID))
	if r.RecipientEmail == "" && r.ContactID == "" {
		return fmt.Errorf("recipient_email or contact_id is required")
	}
	if r.ContactID != "" && !IsContactID(r.ContactID) {
		return fmt.Errorf("invalid contact_id format")
	}

	return nil
}

// GetBroadcastsRequest is used to extract query parameters for listing broadcasts
type GetBroadcastsRequest struct {
	WorkspaceID string `json:"workspace_id"`
	// Status holds the raw "status" query parameter. A single status keeps
	// backward compatibility; a comma-separated list is parsed into Statuses.
	Status string `json:"status,omitempty"`
	// Statuses is the parsed list of statuses to filter by.
	Statuses []string `json:"statuses,omitempty"`
	// Search is a case-insensitive substring match on the broadcast name.
	Search        string `json:"search,omitempty"`
	Limit         int    `json:"limit,omitempty"`
	Offset        int    `json:"offset,omitempty"`
	WithTemplates bool   `json:"with_templates,omitempty"`
	// WithStatusCounts asks for the count of each status (with_status_counts).
	WithStatusCounts bool `json:"with_status_counts,omitempty"`
	// StartedAfter is the started_after instant, in UTC.
	StartedAfter *time.Time `json:"started_after,omitempty"`
}

// FromURLParams parses URL query parameters into the request
func (r *GetBroadcastRequest) FromURLParams(values url.Values) error {
	r.WorkspaceID = values.Get("workspace_id")
	if r.WorkspaceID == "" {
		return fmt.Errorf("workspace_id is required")
	}

	r.ID = values.Get("id")
	if r.ID == "" {
		return fmt.Errorf("id is required")
	}

	if withTemplatesStr := values.Get("with_templates"); withTemplatesStr != "" {
		var err error
		r.WithTemplates, err = ParseBoolParam(withTemplatesStr)
		if err != nil {
			return fmt.Errorf("invalid with_templates parameter: %w", err)
		}
	}

	return nil
}

// FromURLParams parses URL query parameters into the request
func (r *GetBroadcastsRequest) FromURLParams(values url.Values) error {
	r.WorkspaceID = values.Get("workspace_id")
	if r.WorkspaceID == "" {
		return fmt.Errorf("workspace_id is required")
	}

	// Support filtering by one or more statuses (comma-separated). Each value is
	// validated against the known statuses so a typo or degenerate value (e.g.
	// "?status=,," or "?status=drafty") is rejected rather than silently
	// returning an empty or unfiltered list.
	if statusParam := values.Get("status"); statusParam != "" {
		for _, s := range strings.Split(statusParam, ",") {
			s = strings.TrimSpace(s)
			if s == "" {
				continue
			}
			if !BroadcastStatus(s).IsValid() {
				return fmt.Errorf("invalid status: %s", s)
			}
			r.Statuses = append(r.Statuses, s)
		}
		if len(r.Statuses) == 0 {
			return fmt.Errorf("invalid status parameter: %s", statusParam)
		}
	}

	// Status retains the single-value form for backward compatibility; for a
	// multi-status request it stays empty so it never holds a malformed,
	// comma-joined value (Statuses carries the filter in that case).
	if len(r.Statuses) == 1 {
		r.Status = r.Statuses[0]
	}

	r.Search = strings.TrimSpace(values.Get("search"))

	if limitStr := values.Get("limit"); limitStr != "" {
		var err error
		r.Limit, err = ParseIntParam(limitStr)
		if err != nil {
			return fmt.Errorf("invalid limit parameter: %w", err)
		}
	}

	if offsetStr := values.Get("offset"); offsetStr != "" {
		var err error
		r.Offset, err = ParseIntParam(offsetStr)
		if err != nil {
			return fmt.Errorf("invalid offset parameter: %w", err)
		}
	}

	if withTemplatesStr := values.Get("with_templates"); withTemplatesStr != "" {
		var err error
		r.WithTemplates, err = ParseBoolParam(withTemplatesStr)
		if err != nil {
			return fmt.Errorf("invalid with_templates parameter: %w", err)
		}
	}

	if v := values.Get("with_status_counts"); v != "" {
		var err error
		r.WithStatusCounts, err = ParseBoolParam(v)
		if err != nil {
			return fmt.Errorf("invalid with_status_counts parameter: %w", err)
		}
	}

	if v := values.Get("started_after"); v != "" {
		startedAfter, err := time.Parse(time.RFC3339, v)
		if err != nil {
			return fmt.Errorf("invalid started_after parameter: must be an RFC 3339 date-time")
		}
		startedAfter = startedAfter.UTC()
		r.StartedAfter = &startedAfter
	}

	return nil
}

// ParseIntParam parses a string to an integer. The whole string must be the
// number: fmt.Sscanf("%d") would silently accept "10x" as 10, so a typo'd
// pagination param paged wrong instead of failing.
func ParseIntParam(s string) (int, error) {
	return strconv.Atoi(s)
}

// ParseBoolParam parses a string to a boolean. fmt.Sscanf("%t") accepts any
// token (everything that is not true-ish scans as false, with no error), so
// it could never reject a garbage with_templates value; strconv.ParseBool
// only accepts the usual boolean spellings and errors on the rest.
func ParseBoolParam(s string) (bool, error) {
	return strconv.ParseBool(s)
}

// GetBroadcastRequest represents the request to get a single broadcast
type GetBroadcastRequest struct {
	WorkspaceID   string `json:"workspace_id"`
	ID            string `json:"id"`
	WithTemplates bool   `json:"with_templates,omitempty"`
}

// SelectWinnerRequest represents the request to select a winning variation
type SelectWinnerRequest struct {
	WorkspaceID string `json:"workspace_id"`
	ID          string `json:"id"`
	TemplateID  string `json:"template_id"`
}

// Validate validates the select winner request
func (r *SelectWinnerRequest) Validate() error {
	if r.WorkspaceID == "" {
		return fmt.Errorf("workspace_id is required")
	}
	if r.ID == "" {
		return fmt.Errorf("broadcast id is required")
	}
	if r.TemplateID == "" {
		return fmt.Errorf("template_id is required")
	}
	return nil
}

// GetTestResultsRequest represents the request to get A/B test results
type GetTestResultsRequest struct {
	WorkspaceID string `json:"workspace_id"`
	ID          string `json:"id"`
}

// Validate validates the get test results request
func (r *GetTestResultsRequest) Validate() error {
	if r.WorkspaceID == "" {
		return fmt.Errorf("workspace_id is required")
	}
	if r.ID == "" {
		return fmt.Errorf("broadcast id is required")
	}
	return nil
}

// FromURLParams parses URL parameters into the request
func (r *GetTestResultsRequest) FromURLParams(values url.Values) error {
	r.WorkspaceID = values.Get("workspace_id")
	r.ID = values.Get("id")
	return nil
}

// VariationResult represents the results for a single A/B test variation
type VariationResult struct {
	TemplateID   string  `json:"template_id"`
	TemplateName string  `json:"template_name"`
	Recipients   int     `json:"recipients"` // Total sent emails (used as denominator for rate calculations)
	Delivered    int     `json:"delivered"`  // Total delivered emails (ESP-dependent, may not be available)
	Opens        int     `json:"opens"`
	Clicks       int     `json:"clicks"`
	OpenRate     float64 `json:"open_rate"`  // Opens / OpensTracked
	ClickRate    float64 `json:"click_rate"` // Clicks / ClicksTracked
	// Sends whose email was tracked for opens and for clicks. A rate with no
	// tracked send is 0 and says nothing.
	OpensTracked  int `json:"opens_tracked"`
	ClicksTracked int `json:"clicks_tracked"`
}

// TestResultsResponse represents the response for A/B test results
type TestResultsResponse struct {
	BroadcastID       string                      `json:"broadcast_id"`
	Status            string                      `json:"status"`
	TestStartedAt     *time.Time                  `json:"test_started_at,omitempty"`
	TestCompletedAt   *time.Time                  `json:"test_completed_at,omitempty"`
	VariationResults  map[string]*VariationResult `json:"variation_results"`
	RecommendedWinner string                      `json:"recommended_winner,omitempty"`
	WinningTemplate   string                      `json:"winning_template,omitempty"`
	IsAutoSendWinner  bool                        `json:"is_auto_send_winner"`
}

// RefreshGlobalFeedRequest defines the request to refresh global feed data
type RefreshGlobalFeedRequest struct {
	WorkspaceID string           `json:"workspace_id"`
	BroadcastID string           `json:"broadcast_id"`
	URL         string           `json:"url"`
	Headers     []DataFeedHeader `json:"headers"`
}

// Validate validates the refresh global feed request
func (r *RefreshGlobalFeedRequest) Validate() error {
	if r.WorkspaceID == "" {
		return fmt.Errorf("workspace_id is required")
	}

	if r.BroadcastID == "" {
		return fmt.Errorf("broadcast_id is required")
	}

	if r.URL == "" {
		return fmt.Errorf("url is required")
	}

	// Basic URL format check. SSRF protection (blocking private/loopback/link-local
	// targets and re-validating redirects) is enforced at fetch time by the data-feed
	// HTTP client; see broadcast.NewDataFeedFetcher and pkg/safehttpclient.
	parsedURL, err := url.Parse(r.URL)
	if err != nil {
		return fmt.Errorf("url: invalid URL: %s", err.Error())
	}
	if parsedURL.Scheme != "http" && parsedURL.Scheme != "https" {
		return fmt.Errorf("url: URL must use http or https scheme")
	}
	if parsedURL.Host == "" {
		return fmt.Errorf("url: URL must have a host")
	}

	for _, header := range r.Headers {
		if err := header.Validate(); err != nil {
			return err
		}
	}

	return nil
}

// RefreshGlobalFeedResponse defines the response for refresh global feed
type RefreshGlobalFeedResponse struct {
	Success   bool                   `json:"success"`
	Data      map[string]interface{} `json:"data,omitempty"`
	FetchedAt *time.Time             `json:"fetched_at,omitempty"`
	Error     string                 `json:"error,omitempty"`
}

// ErrContactNotFoundForFeed is returned when a specified contact cannot be found for feed testing
type ErrContactNotFoundForFeed struct {
	Email string
}

func (e *ErrContactNotFoundForFeed) Error() string {
	return fmt.Sprintf("Contact not found with email: %s", e.Email)
}

// TestRecipientFeedRequest defines the request to test recipient feed
type TestRecipientFeedRequest struct {
	WorkspaceID  string `json:"workspace_id"`
	BroadcastID  string `json:"broadcast_id"`
	ContactEmail string `json:"contact_email,omitempty"`
	// ContactID designates the contact to test with by its id. Given with ContactEmail,
	// the contact must hold that address.
	ContactID string           `json:"contact_id,omitempty"`
	URL       string           `json:"url"`
	Headers   []DataFeedHeader `json:"headers"`
}

// Validate validates the test recipient feed request
func (r *TestRecipientFeedRequest) Validate() error {
	if r.WorkspaceID == "" {
		return fmt.Errorf("workspace_id is required")
	}

	if r.BroadcastID == "" {
		return fmt.Errorf("broadcast_id is required")
	}

	r.ContactID = strings.ToLower(strings.TrimSpace(r.ContactID))
	if r.ContactID != "" && !IsContactID(r.ContactID) {
		return fmt.Errorf("invalid contact_id format")
	}

	if r.URL == "" {
		return fmt.Errorf("url is required")
	}

	// Basic URL format check. SSRF protection (blocking private/loopback/link-local
	// targets and re-validating redirects) is enforced at fetch time by the data-feed
	// HTTP client; see broadcast.NewDataFeedFetcher and pkg/safehttpclient.
	parsedURL, err := url.Parse(r.URL)
	if err != nil {
		return fmt.Errorf("url: invalid URL: %s", err.Error())
	}
	if parsedURL.Scheme != "https" {
		return fmt.Errorf("url must use https scheme")
	}
	if parsedURL.Host == "" {
		return fmt.Errorf("url: URL must have a host")
	}

	for _, header := range r.Headers {
		if err := header.Validate(); err != nil {
			return err
		}
	}

	return nil
}

// TestRecipientFeedResponse defines the response for test recipient feed
type TestRecipientFeedResponse struct {
	Success   bool                   `json:"success"`
	Data      map[string]interface{} `json:"data,omitempty"`
	FetchedAt *time.Time             `json:"fetched_at,omitempty"`
	Error     string                 `json:"error,omitempty"`
	// Contact used for the test
	ContactEmail string `json:"contact_email,omitempty"`
}

// GetBroadcastOptions says what BroadcastService.GetBroadcast adds to the broadcast it reads.
type GetBroadcastOptions struct {
	// WithTemplates sets each variation's template, as ListBroadcasts does: only for a member
	// with Templates read, the others get the variations without their templates.
	WithTemplates bool
}

// BroadcastService defines the interface for broadcast operations
type BroadcastService interface {
	// CreateBroadcast creates a new broadcast
	CreateBroadcast(ctx context.Context, request *CreateBroadcastRequest) (*Broadcast, error)

	// GetBroadcast retrieves a broadcast by ID, with what opts asks for
	GetBroadcast(ctx context.Context, workspaceID, id string, opts GetBroadcastOptions) (*Broadcast, error)

	// UpdateBroadcast updates an existing broadcast
	UpdateBroadcast(ctx context.Context, request *UpdateBroadcastRequest) (*Broadcast, error)

	// ListBroadcasts retrieves a list of broadcasts with pagination
	ListBroadcasts(ctx context.Context, params ListBroadcastsParams) (*BroadcastListResponse, error)

	// EstimateAudience counts the contacts a broadcast with this audience would send to,
	// with the count the send itself uses.
	EstimateAudience(ctx context.Context, workspaceID string, audience AudienceSettings) (int, error)

	// ScheduleBroadcast schedules a broadcast for sending
	ScheduleBroadcast(ctx context.Context, request *ScheduleBroadcastRequest) error

	// PauseBroadcast pauses a sending broadcast
	PauseBroadcast(ctx context.Context, request *PauseBroadcastRequest) error

	// RetryFailedRecipients sends again the emails that failed or expired and those never sent, and
	// returns how many there were.
	RetryFailedRecipients(ctx context.Context, request *RetryFailedBroadcastRequest) (int, error)

	// ResumeBroadcast resumes a paused broadcast
	ResumeBroadcast(ctx context.Context, request *ResumeBroadcastRequest) error

	// CancelBroadcast cancels a scheduled broadcast
	CancelBroadcast(ctx context.Context, request *CancelBroadcastRequest) error

	// UnscheduleBroadcast sends a scheduled broadcast whose sending has not started back to draft
	UnscheduleBroadcast(ctx context.Context, request *UnscheduleBroadcastRequest) error

	// DeleteBroadcast deletes a broadcast
	DeleteBroadcast(ctx context.Context, request *DeleteBroadcastRequest) error

	// SendToIndividual sends a broadcast to an individual recipient
	SendToIndividual(ctx context.Context, request *SendToIndividualRequest) error

	// GetTestResults retrieves A/B test results for a broadcast
	GetTestResults(ctx context.Context, workspaceID, broadcastID string) (*TestResultsResponse, error)

	// SelectWinner manually selects the winning variation for an A/B test
	SelectWinner(ctx context.Context, workspaceID, broadcastID, templateID string) error

	// RefreshGlobalFeed refreshes the global feed data for a broadcast
	RefreshGlobalFeed(ctx context.Context, request *RefreshGlobalFeedRequest) (*RefreshGlobalFeedResponse, error)

	// TestRecipientFeed tests the recipient feed configuration with a sample or specified contact
	TestRecipientFeed(ctx context.Context, request *TestRecipientFeedRequest) (*TestRecipientFeedResponse, error)
}

// BroadcastRepository reads and creates the broadcasts. The sending engine writes everything else.
type BroadcastRepository interface {
	CreateBroadcast(ctx context.Context, broadcast *Broadcast) error
	GetBroadcast(ctx context.Context, workspaceID, broadcastID string) (*Broadcast, error)
	ListBroadcasts(ctx context.Context, params ListBroadcastsParams) (*BroadcastListResponse, error)
	WithTransaction(ctx context.Context, workspaceID string, fn func(*sql.Tx) error) error
	CreateBroadcastTx(ctx context.Context, tx *sql.Tx, broadcast *Broadcast) error
	ListBroadcastsTx(ctx context.Context, tx *sql.Tx, params ListBroadcastsParams) (*BroadcastListResponse, error)
}

// ErrBroadcastNotFound is an error type for when a broadcast is not found
type ErrBroadcastNotFound struct {
	ID string
}

// Error returns the error message
func (e *ErrBroadcastNotFound) Error() string {
	return fmt.Sprintf("Broadcast not found with ID: %s", e.ID)
}

// SetTemplateForVariation assigns a template to a specific variation
func (b *Broadcast) SetTemplateForVariation(variationIndex int, template *Template) {
	if b == nil || variationIndex < 0 || variationIndex >= len(b.TestSettings.Variations) {
		return
	}

	b.TestSettings.Variations[variationIndex].Template = template
}
