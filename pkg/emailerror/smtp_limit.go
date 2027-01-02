// Package emailerror reads what a mail server says when it refuses an email.
package emailerror

import (
	"regexp"
	"strings"
)

// smtpThrottlePhrases are what servers say when the sender goes too fast: SES's SMTP
// endpoint ("Throttling failure: Maximum sending rate exceeded"), Postfix ("too much mail
// from"), Microsoft 365 ("Message submission rate for this client has exceeded"), and
// the rate limit policy services of self-hosted relays.
var smtpThrottlePhrases = []string{
	"rate limit",
	"ratelimit",
	"throttl",
	"too many messages",
	"too many emails",
	"too much mail",
	"sending rate",
	"submission rate",
	"rate exceeded",
}

// smtpConnectionLimit is what servers say when a client has too many connections open: Postfix, Exim
// and Sendmail ("too many connections", "too many concurrent SMTP connections", "connection rate limit
// exceeded"), and Microsoft 365 ("concurrent connections limit exceeded", "sender thread limit exceeded").
var smtpConnectionLimit = regexp.MustCompile(`(?i)\b(?:too many|concurrent|simultaneous|number of)(?: [\w-]+){0,3} (?:connections|sessions)\b|\bconnections? (?:rate )?limit\b|\bthread limit exceeded\b`)

// dottedNames matches the name of a server, whose words say nothing.
var dottedNames = regexp.MustCompile(`[\w-]+(?:\.[\w-]+)+`)

// SMTPTooManyConnections reports whether the text of a temporary refusal says that the sender has
// too many connections open: fewer at a time would pass. A quota is not that.
func SMTPTooManyConnections(replyText string) bool {
	return smtpConnectionLimit.MatchString(replyText) && !isQuotaSignal(dottedNames.ReplaceAllString(replyText, ""))
}

// smtpMailboxPhrases mark a refusal at RCPT TO that is about the recipient's mailbox,
// such as Gmail's "4.2.1 The user you are trying to contact is receiving mail at a rate
// that prevents additional messages from being delivered". Sending more slowly to
// everyone else would not help that one recipient.
var smtpMailboxPhrases = []string{"4.2.", "mailbox", "receiving"}

// smtpSendingQuotaWords name a quota on what the sender sends. "quota" alone does not: a
// mailbox over its quota says so too.
var smtpSendingQuotaWords = []string{"daily", "hourly", "monthly", "credits"}

// quotaWords mark a refusal for a sending quota. AWS, for one, reports "Daily message
// quota exceeded" and "Maximum sending rate exceeded" under the same throttling code.
var quotaWords = []string{"daily", "hourly", "monthly", "quota", "credits"}

// SMTPSendingLimit reads the text of a temporary refusal, without its reply code: rate when
// the server asks the sender to slow down, quota when the sender used up what it can send.
// At most one is true. atRecipient is a reply to RCPT TO, which can also be about the mailbox
// of that recipient: then, and in any doubt, both are false.
func SMTPSendingLimit(replyText string, atRecipient bool) (rate, quota bool) {
	if atRecipient && containsAny(replyText, smtpMailboxPhrases) {
		return false, false
	}
	if isQuotaSignal(replyText) {
		return false, !atRecipient || containsAny(replyText, smtpThrottlePhrases) || containsAny(replyText, smtpSendingQuotaWords)
	}
	return isSMTPThrottle(replyText), false
}

// isSMTPThrottle reports whether a server's reply text asks the sender to slow down.
func isSMTPThrottle(replyText string) bool {
	return containsAny(replyText, smtpThrottlePhrases) && !isQuotaSignal(replyText)
}

// isQuotaSignal reports whether a refusal names a quota, which sending more slowly does
// not bring back.
func isQuotaSignal(text string) bool {
	return containsAny(text, quotaWords)
}

// containsAny checks if the error string contains any of the patterns (case-insensitive)
func containsAny(errStr string, patterns []string) bool {
	errLower := strings.ToLower(errStr)
	for _, pattern := range patterns {
		if strings.Contains(errLower, strings.ToLower(pattern)) {
			return true
		}
	}
	return false
}
