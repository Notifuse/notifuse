package migrations

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service/sending/decision"
)

func v47WaitingEmail() v47Email {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	return v47Email{
		messageID: "ws_1", automationID: "welcome", integrationID: "smtp", templateID: "hello", address: "ada@example.test",
		contactID: "c1", journeyID: "j1", listID: "news", from: "Team@Example.test", contactExists: true, sameAddress: true,
		createdAt: now.Add(-time.Hour), retryAt: now, now: now,
	}
}

func v47Integration(kind domain.EmailProviderKind) *domain.Integration {
	return &domain.Integration{ID: "smtp", Type: domain.IntegrationTypeEmail, EmailProvider: domain.EmailProvider{
		Kind: kind, Senders: []domain.EmailSender{{ID: "other", Email: "other@example.test"}, {ID: "team", Email: "team@example.test"}},
	}}
}

// The first rule that applies wins: each case also breaks the rules that come after its own.
//
// Requirements: SEND-051, SEND-108.
func TestV47EmailFate(t *testing.T) {
	smtp, retired := v47Integration(domain.EmailProviderKindSMTP), v47Integration(domain.EmailProviderKindMailjet)
	pending := v47Fate{status: domain.MessageStatusPending}
	old := decision.Lifetime(domain.SendSourceAutomation, 0)
	for name, test := range map[string]struct {
		change      func(*v47Email)
		integration *domain.Integration
		want        v47Fate
	}{
		"never tried":              {func(*v47Email) {}, smtp, pending},
		"never tried, no provider": {func(*v47Email) {}, nil, pending},
		"tried":                    {func(e *v47Email) { e.tried = true }, smtp, pending},
		"delivered, then all else": {func(e *v47Email) {
			e.delivered, e.givenUp, e.contactExists, e.journeyID, e.createdAt = true, true, false, "", e.now.Add(-2*old)
		}, nil, v47Fate{sent: true}},
		"told by a webhook only":        {func(e *v47Email) { e.told = true }, smtp, v47Fate{sent: true}},
		"bounced":                       {func(e *v47Email) { e.bounced = true }, smtp, v47Fate{sent: true}},
		"complained":                    {func(e *v47Email) { e.complained = true }, smtp, v47Fate{sent: true}},
		"unsubscribed from it":          {func(e *v47Email) { e.unsubscribed, e.tried = true, true }, smtp, v47Fate{sent: true}},
		"opened with its pixel":         {func(e *v47Email) { e.opened, e.opensTracked, e.tried = true, true, true }, smtp, v47Fate{sent: true}},
		"clicked with its links":        {func(e *v47Email) { e.clicked, e.clicksTracked, e.tried = true, true, true }, smtp, v47Fate{sent: true}},
		"opened without a pixel":        {func(e *v47Email) { e.opened, e.tried = true, true }, smtp, pending},
		"clicked without tracked links": {func(e *v47Email) { e.clicked, e.tried = true, true }, smtp, pending},
		"opened, never tried":           {func(e *v47Email) { e.opened, e.opensTracked = true, true }, smtp, pending},
		"given up, contact gone": {func(e *v47Email) { e.givenUp, e.contactExists = true, false }, smtp,
			v47Fate{status: domain.MessageStatusFailed, cause: domain.NotSentCauseMaxAttemptsExhausted}},
		"contact gone, no journey": {func(e *v47Email) { e.contactExists, e.sameAddress, e.journeyID = false, false, "" }, smtp,
			v47Fate{status: domain.MessageStatusSkipped, cause: domain.NotSentCauseContactDeleted}},
		"address changed, no journey": {func(e *v47Email) { e.sameAddress, e.journeyID = false, "" }, smtp,
			v47Fate{status: domain.MessageStatusSkipped, cause: domain.NotSentCauseAddressChanged}},
		"no journey, no list": {func(e *v47Email) { e.journeyID, e.listID, e.createdAt = "", "", e.now.Add(-old) }, smtp,
			v47Fate{status: domain.MessageStatusSkipped, cause: domain.NotSentCauseAutomationExited}},
		"no list, too old": {func(e *v47Email) { e.listID, e.createdAt = "", e.now.Add(-old) }, smtp,
			v47Fate{status: domain.MessageStatusSkipped, cause: domain.NotSentCauseListDeleted}},
		"too old, its provider gone": {func(e *v47Email) { e.createdAt, e.tried = e.now.Add(-old), true }, nil,
			v47Fate{status: domain.MessageStatusExpired, cause: domain.NotSentCauseExpired}},
		"just in time": {func(e *v47Email) { e.createdAt = e.now.Add(time.Second - old) }, smtp, pending},
		"tried, its provider gone": {func(e *v47Email) { e.tried = true }, nil,
			v47Fate{status: domain.MessageStatusFailed, cause: domain.NotSentCauseIntegrationDeleted}},
		"tried, its provider retired": {func(e *v47Email) { e.tried = true }, retired,
			v47Fate{status: domain.MessageStatusFailed, cause: domain.NotSentCauseProviderRetired}},
	} {
		t.Run(name, func(t *testing.T) {
			email := v47WaitingEmail()
			test.change(&email)
			assert.Equal(t, test.want, email.fate(test.integration))
		})
	}
}

func TestV47EmailInputs(t *testing.T) {
	email := v47WaitingEmail()
	email.trigger = []byte(`{"kind":"order"}`)
	inputs := email.inputs(v47Integration(domain.EmailProviderKindSMTP))
	envelope := inputs.Envelope
	assert.Equal(t, "team", envelope.SenderID, "the sender is found by its address, whatever its case")
	assert.Equal(t, "Team@Example.test", envelope.SenderEmail)
	assert.Equal(t, "j1", envelope.ContactAutomationID)
	assert.Empty(t, envelope.ForcedIntegrationID)
	assert.True(t, envelope.Commercial)
	assert.True(t, envelope.Marketing())
	require.Contains(t, inputs.Data, "trigger_event")
	assert.Equal(t, map[string]interface{}{"kind": "order"}, inputs.Data["trigger_event"])

	email.imposed, email.trigger = true, nil
	inputs = email.inputs(nil)
	assert.Equal(t, "smtp", inputs.Envelope.ForcedIntegrationID)
	assert.Empty(t, inputs.Envelope.SenderID)
	assert.Empty(t, inputs.Data)
}
