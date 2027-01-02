package emailerror

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestSMTPTooManyConnections(t *testing.T) {
	for text, want := range map[string]bool{
		"4.7.0 mx.example.com Error: too many connections from 192.0.2.1":                                              true,
		"Too many concurrent SMTP connections; please try again later.":                                                true,
		"4.3.2 Too many open connections.":                                                                             true,
		"4.3.2 Connection rate limit exceeded.":                                                                        true,
		"4.3.2 The maximum number of concurrent connections has exceeded a limit, closing transmission channel":        true,
		"4.3.2 Concurrent connections limit exceeded. Visit https://aka.ms/concurrent_sending for more information.":   true,
		"4.3.2 STOREDRV.ClientSubmit; sender thread limit exceeded":                                                    true,
		"4.3.2 The maximum number of concurrent server connections has exceeded a limit, closing transmission channel": true,
		"4.7.0 mx.daily-news.example Error: too many connections from 192.0.2.1":                                       true,
		"4.7.0 Too many active connections":                                                                            true,
		"4.7.0 Too many concurrent authentication failures":                                                            false,
		"4.7.0 Too many errors, closing connections":                                                                   false,
		"4.7.0 Daily connection limit exceeded":                                                                        false,
		"Maximum number of connections from user+IP exceeded":                                                          true,
		"4.4.2 mx.example.com Error: timeout exceeded":                                                                 false,
		"4.4.2 Idle timeout exceeded, closing connection":                                                              false,
		"4.7.0 Connection expired, try reconnecting.":                                                                  false,
		"too many messages": false,
		"":                  false,
	} {
		assert.Equal(t, want, SMTPTooManyConnections(text), text)
	}
}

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
