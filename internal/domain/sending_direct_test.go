package domain

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDrainingWorkspaceIsBusy(t *testing.T) {
	assert.ErrorIs(t, ErrSendingDraining, ErrSendingBusy)
	assert.NotErrorIs(t, ErrSendingBusy, ErrSendingDraining)
}

func TestSendBuildErrorShowsWhatItHolds(t *testing.T) {
	err := error(&SendBuildError{Cause: NotSentCauseBuildError, Err: &TemplateRenderError{Message: "bad template"}})
	var render *TemplateRenderError
	assert.True(t, errors.As(err, &render))
	assert.Equal(t, render.Error(), err.Error())
}

func TestRelaunchRefusalGivesItsReason(t *testing.T) {
	assert.EqualError(t, &ErrRelaunchRefused{Reason: "still_running"}, "the email cannot be sent again: it is still being sent")
	assert.EqualError(t, &ErrRelaunchRefused{Reason: "inputs_gone"}, "the email cannot be sent again: only an email that failed in the last 7 days can be, and not one of a broadcast, whose failed emails are sent again together")
	assert.EqualError(t, &ErrRelaunchRefused{Reason: "unknown"}, "the email cannot be sent again: unknown")
}

func TestContactIsStoredForTheSourcesThatReadIt(t *testing.T) {
	for source, want := range map[SendSource]bool{
		SendSourceAutomation: true, SendSourceDoubleOptin: true, SendSourceTransactional: false,
		SendSourceSMTPRelay: false, SendSourceAuthHook: false, SendSourceBroadcast: false, "": false, "unknown": false,
	} {
		assert.Equal(t, want, DirectSend{Source: source}.ContactIsStored(), "source %q", source)
	}
}

func TestRequiredIntegrationPrefersTheOneThatMayHaveTakenTheEmail(t *testing.T) {
	assert.Empty(t, SendRequest{}.RequiredIntegrationID())
	assert.Equal(t, "forced", SendRequest{ForcedIntegrationID: "forced"}.RequiredIntegrationID())
	assert.Equal(t, "pinned", SendRequest{ForcedIntegrationID: "forced", PinnedIntegrationID: "pinned"}.RequiredIntegrationID())
}

func TestEnvelopeSurvivesItsStorage(t *testing.T) {
	subject := "Hello"
	envelope := SendEnvelope{
		Source: SendSourceAutomation, SourceID: "auto", Role: SendRoleMarketing, Commercial: true, Priority: 1, Validity: 6 * 24 * time.Hour, MaxAttempts: 8,
		ForcedIntegrationID: "int", OverrideHardBounce: true, ContactAutomationID: "journey", AutomationName: "Welcome", TemplateID: "tpl", ListID: "news",
		SenderID: "sender", SenderEmail: "hello@example.com", Options: EmailOptions{Subject: &subject, CC: []string{"c@example.com"}},
	}
	envelope.Tracking.UTMSource = "shop"
	encoded, err := json.Marshal(envelope)
	require.NoError(t, err)
	var decoded SendEnvelope
	require.NoError(t, json.Unmarshal(encoded, &decoded))
	assert.Equal(t, envelope, decoded)
	assert.True(t, decoded.Marketing())
	assert.False(t, SendEnvelope{Role: SendRoleTransactional}.Marketing())
}

func TestRemovedRecipientsAreKeptInTheChannelOptions(t *testing.T) {
	options := ChannelOptions{CC: []string{"d@example.com"}, RemovedRecipients: []RemovedRecipient{{Address: "c@example.com", Cause: NotSentCauseHardBounce}}}
	value, err := options.Value()
	require.NoError(t, err)
	var scanned ChannelOptions
	require.NoError(t, scanned.Scan(value))
	assert.Equal(t, options, scanned)

	value, err = ChannelOptions{}.Value()
	require.NoError(t, err)
	assert.NotContains(t, string(value.([]byte)), "removed_recipients")
}
