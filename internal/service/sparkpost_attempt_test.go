package service

import (
	"testing"

	"github.com/Notifuse/notifuse/internal/domain"
)

func TestSparkPostAnswers(t *testing.T) {
	refused, accepted, lost := domain.AttemptPhaseRefused, domain.AttemptPhaseAccepted, domain.AttemptPhaseNoAnswer
	coded := func(code string) string {
		return `{"errors":[{"message":"no","description":"no","code":"` + code + `"}]}`
	}
	partial := `{"errors":[{"message":"transmission created, but with validation errors","code":"2000"}],"results":{"rcpt_to_errors":[{"message":"required field is missing","description":"address.email is required for each recipient","code":"1400"}],"total_rejected_recipients":1,"total_accepted_recipients":1,"id":"11668787484950530"}}`
	none := `{"results":{"total_rejected_recipients":1,"total_accepted_recipients":0,"id":"11668787484950530"}}`
	const refusedText = "API refused the email with status code 200"
	sparkPostAPI.testAnswers(t, []answerCase{
		{name: "some recipients refused", status: 200, body: partial, phase: accepted},
		{name: "the only recipient refused", status: 200, body: none, phase: refused, target: domain.RefusalTargetRecipient, recipient: "to@example.net", text: refusedText},
		{name: "every recipient refused", status: 200, body: none, copies: []string{"cc@example.net"}, phase: refused, target: domain.RefusalTargetRecipient, text: refusedText},
		{name: "taken without counters", status: 200, body: `{"results":{"id":116}}`, phase: accepted},
		{name: "nothing said of the email", status: 200, body: `{"results":{}}`, phase: lost, text: "API returned an unreadable response with status code 200"},
		{name: "unverified domain", status: 400, body: coded("7001"), phase: refused, target: domain.RefusalTargetAccount},
		{name: "blacklisted domain", status: 400, body: coded("7000"), phase: refused, target: domain.RefusalTargetAccount},
		{name: "invalid DKIM key", status: 400, body: coded("1100"), phase: refused, target: domain.RefusalTargetAccount},
		{name: "sender without a local part", status: 400, body: coded("2008"), phase: refused, target: domain.RefusalTargetAccount},
		{name: "code as a number", status: 400, body: `{"errors":[{"code":7001}]}`, phase: refused, target: domain.RefusalTargetAccount},
		{name: "second error", status: 400, body: `{"errors":[{"code":"1200"},{"code":"7001"}]}`, phase: refused, target: domain.RefusalTargetAccount},
		{name: "resources unavailable", status: 400, body: coded("1502"), phase: refused, target: domain.RefusalTargetProvider},
		{name: "generation rejected", status: 400, body: coded("1902"), phase: refused, target: domain.RefusalTargetContent},
		{name: "permission denied", status: 403, body: coded("1100"), phase: refused, target: domain.RefusalTargetAccount},
		{name: "the same code under another status", status: 422, body: coded("7001"), phase: refused, target: domain.RefusalTargetContent},
		{name: "required field", status: 422, body: coded("1400"), phase: refused, target: domain.RefusalTargetContent},
		{name: "conflict", status: 409, body: coded("1601"), phase: refused, target: domain.RefusalTargetUnknown},
		{name: "hourly limit", status: 420, body: coded("2101"), phase: refused, target: domain.RefusalTargetDailyQuota},
		{name: "daily limit", status: 420, body: coded("2102"), phase: refused, target: domain.RefusalTargetDailyQuota},
		{name: "monthly limit", status: 420, body: coded("2105"), phase: refused, target: domain.RefusalTargetDailyQuota},
		{name: "limit without a code", status: 420, phase: refused, target: domain.RefusalTargetDailyQuota},
		{name: "test account used up", status: 420, body: coded("2103"), phase: refused, target: domain.RefusalTargetAccount},
		{name: "too many requests", status: 429, body: `{"errors":[{"message":"Too many requests"}]}`, phase: refused, target: domain.RefusalTargetRate},
		{name: "database error", status: 500, body: coded("1500"), phase: lost},
		{name: "maintenance", status: 503, body: coded("1900"), phase: lost},
	})
}
