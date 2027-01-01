package emailerror

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestSMTPSendingLimit(t *testing.T) {
	for _, tc := range []struct {
		text        string
		atRecipient bool
		rate, quota bool
	}{
		{"Throttling failure: Maximum sending rate exceeded.", false, true, false},
		{"4.7.1 Error: too much mail from 10.0.0.1", false, true, false},
		{"4.7.0 Message submission rate for this client has exceeded the configured limit", false, true, false},
		{"4.7.1 Recipient address rejected: RATE LIMIT exceeded", true, true, false},
		{"Throttling failure: Daily message quota exceeded.", false, false, true},
		{"4.3.1 Daily sending quota exceeded", false, false, true},
		{"4.7.1 hourly rate limit exceeded", false, false, true},
		{"4.7.1 hourly rate limit exceeded", true, false, true},
		{"you are over quota", false, false, true},
		{"over quota", true, false, false},
		{"4.2.2 mailbox over quota, try daily", true, false, false},
		{"4.2.1 The user you are trying to contact is receiving mail at a rate that exceeds the rate limit", true, false, false},
		{"mailbox busy, too many messages", true, false, false},
		{"4.3.0 local error in processing", false, false, false},
		{"", false, false, false},
	} {
		rate, quota := SMTPSendingLimit(tc.text, tc.atRecipient)
		assert.Equal(t, tc.rate, rate, "rate: %q", tc.text)
		assert.Equal(t, tc.quota, quota, "quota: %q", tc.text)
	}
}
