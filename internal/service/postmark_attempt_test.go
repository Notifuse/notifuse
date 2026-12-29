package service

import (
	"fmt"
	"testing"

	"github.com/Notifuse/notifuse/internal/domain"
)

func TestPostmarkAnswers(t *testing.T) {
	refused, accepted, lost := domain.AttemptPhaseRefused, domain.AttemptPhaseAccepted, domain.AttemptPhaseNoAnswer
	coded := func(code int, message string) string {
		return fmt.Sprintf(`{"ErrorCode": %d, "Message": "%s"}`, code, message)
	}
	cases := []answerCase{
		{name: "some recipients inactive", status: 200, body: coded(0, "Message OK, but will not deliver to these inactive addresses: cc@example.net."), phase: accepted},
		{name: "refused under a success", status: 200, body: coded(406, "Found inactive addresses: to@example.net."), phase: refused, target: domain.RefusalTargetRecipient,
			recipient: "to@example.net", text: "postmark API error (200): " + coded(406, "Found inactive addresses: to@example.net.")},
		{name: "unknown code under a success", status: 200, body: coded(9999, "no"), phase: refused, target: domain.RefusalTargetUnknown, text: "postmark API error (200): " + coded(9999, "no")},
		{name: "bad token", status: 401, body: coded(10, "No Account or Server API tokens were supplied"), phase: refused, target: domain.RefusalTargetAccount},
		{name: "several errors", status: 422, body: coded(11, "Multiple errors"), phase: refused, target: domain.RefusalTargetUnknown},
		{name: "invalid JSON", status: 422, body: coded(402, "Invalid JSON"), phase: refused, target: domain.RefusalTargetContent},
		{name: "invalid field", status: 422, body: coded(403, "Invalid request field(s): 'From'"), phase: refused, target: domain.RefusalTargetContent},
		{name: "forbidden attachment", status: 422, body: coded(411, "no"), phase: refused, target: domain.RefusalTargetContent},
		{name: "unverified sender", status: 422, body: coded(300, "Invalid 'From' address: 'sender@example.com' is not a verified sender signature."), phase: refused, target: domain.RefusalTargetAccount},
		{name: "invalid recipient", status: 422, body: coded(300, "Error parsing 'To': Illegal email address 'to@example.net'. It must contain the '@' symbol."), phase: refused,
			target: domain.RefusalTargetRecipient, recipient: "to@example.net"},
		{name: "invalid copy", status: 422, body: coded(300, "Error parsing 'Cc': Illegal email address"), phase: refused, target: domain.RefusalTargetContent},
		{name: "no body", status: 422, body: coded(300, "Provide either email TextBody or HtmlBody or both. To learn more, read the guide."), phase: refused, target: domain.RefusalTargetContent},
		{name: "inactive recipient", status: 422, body: coded(406, "You tried to send to recipient(s) that have been marked as inactive."), phase: refused,
			target: domain.RefusalTargetRecipient, recipient: "to@example.net"},
		{name: "inactive copy", status: 422, body: coded(406, "Found inactive addresses: cc@example.net."), copies: []string{"cc@example.net"}, phase: refused,
			target: domain.RefusalTargetRecipient, recipient: "cc@example.net"},
		{name: "an inactive recipient that is not named", status: 422, body: coded(406, "inactive"), copies: []string{"cc@example.net"}, phase: refused, target: domain.RefusalTargetRecipient},
		{name: "payload too large", status: 413, phase: refused, target: domain.RefusalTargetContent},
		{name: "server error", status: 500, body: coded(101, "Unexpected error"), phase: lost},
		{name: "maintenance", status: 503, body: coded(100, "Offline"), phase: lost},
	}
	for _, code := range []int{400, 401, 405, 412, 413, 422, 1235, 1236, 1480} {
		cases = append(cases, answerCase{name: fmt.Sprintf("account code %d", code), status: 422, body: coded(code, "no"), phase: refused, target: domain.RefusalTargetAccount})
	}
	postmarkAPI.testAnswers(t, cases)
}
