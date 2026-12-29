package service

import (
	"testing"

	"github.com/Notifuse/notifuse/internal/domain"
)

func TestMailjetAnswers(t *testing.T) {
	refused, accepted, lost := domain.AttemptPhaseRefused, domain.AttemptPhaseAccepted, domain.AttemptPhaseNoAnswer
	refusedMessage := func(errors string) string { return `{"Messages":[{"Status":"error","Errors":[` + errors + `]}]}` }
	unauthorized := `{"ErrorIdentifier":"1","ErrorCode":"send-0008","StatusCode":403,"ErrorMessage":"no","ErrorRelatedTo":["From"]}`
	address := func(code, property string) string {
		return refusedMessage(`{"ErrorCode":"` + code + `","StatusCode":400,"ErrorMessage":"no","ErrorRelatedTo":["` + property + `"]}`)
	}
	const text = "API refused the email with status code 200"
	mailjetAPI.testAnswers(t, []answerCase{
		{name: "taken under a bad request", status: 400, body: mailjetAccepted, phase: accepted},
		{name: "taken under a server error", status: 500, body: mailjetAccepted, phase: accepted},
		{name: "created", status: 201, body: mailjetAccepted, phase: accepted},
		{name: "refused under a success", status: 200, body: refusedMessage(unauthorized), phase: refused, target: domain.RefusalTargetAccount, code: 403, text: text},
		{name: "refused under a success without an error", status: 200, body: refusedMessage(""), phase: refused, target: domain.RefusalTargetUnknown, text: text},
		{name: "no message under a success", status: 200, body: `{"Messages":[]}`, phase: lost, text: "API returned an unreadable response with status code 200"},
		{name: "suspended key", status: 401, body: `{"ErrorIdentifier":"1","ErrorCode":"mj-0001","ErrorMessage":"no","StatusCode":401}`, phase: refused, target: domain.RefusalTargetAccount},
		{name: "bad credentials under a bad request", status: 400, body: `{"ErrorCode":"mj-0015","ErrorMessage":"no"}`, phase: refused, target: domain.RefusalTargetAccount},
		{name: "invalid JSON", status: 400, body: `{"ErrorIdentifier":"1","ErrorCode":"mj-0002","ErrorMessage":"Malformed JSON","StatusCode":400}`, phase: refused, target: domain.RefusalTargetContent},
		{name: "unauthorized sender", status: 400, body: refusedMessage(unauthorized), phase: refused, target: domain.RefusalTargetAccount, code: 403},
		{name: "unauthorized sender after another error", status: 400, body: refusedMessage(`{"ErrorCode":"mj-0006","StatusCode":400},` + unauthorized), phase: refused, target: domain.RefusalTargetAccount, code: 403},
		{name: "sender identifier", status: 400, body: address("send-0007", "SenderID"), phase: refused, target: domain.RefusalTargetAccount},
		{name: "sender header", status: 400, body: address("send-0006", "Sender"), phase: refused, target: domain.RefusalTargetAccount},
		{name: "missing recipient", status: 400, body: address("mj-0005", "To"), phase: refused, target: domain.RefusalTargetContent},
		{name: "invalid recipient", status: 400, body: address("mj-0013", "To[0].Email"), phase: refused, target: domain.RefusalTargetRecipient, recipient: "to@example.net"},
		{name: "empty recipient", status: 400, body: address("mj-0012", "To"), phase: refused, target: domain.RefusalTargetRecipient, recipient: "to@example.net"},
		{name: "invalid sender", status: 400, body: address("mj-0013", "From.Email"), phase: refused, target: domain.RefusalTargetAccount},
		{name: "invalid copy", status: 400, body: address("mj-0013", "Cc[0].Email"), phase: refused, target: domain.RefusalTargetContent},
		{name: "invalid address somewhere", status: 400, body: address("mj-0013", "Email"), phase: refused, target: domain.RefusalTargetContent},
		{name: "account status without a code", status: 400, body: refusedMessage(`{"StatusCode":401,"ErrorMessage":"no"}`), phase: refused, target: domain.RefusalTargetAccount, code: 401},
		{name: "rate status without a code", status: 400, body: refusedMessage(`{"StatusCode":429,"ErrorMessage":"no"}`), phase: refused, target: domain.RefusalTargetRate, code: 429},
		{name: "server error in a message", status: 400, body: refusedMessage(`{"StatusCode":500,"ErrorMessage":"no"}`), phase: lost, code: 500},
		{name: "server error", status: 500, body: `{"ErrorIdentifier":"1","ErrorMessage":"no","StatusCode":500}`, phase: lost},
		{name: "refused message under a server error", status: 503, body: refusedMessage(unauthorized), phase: lost},
	})
}
