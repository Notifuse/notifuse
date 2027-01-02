package service

import (
	"testing"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
)

func TestSendGridAnswers(t *testing.T) {
	refused, accepted, lost := domain.AttemptPhaseRefused, domain.AttemptPhaseAccepted, domain.AttemptPhaseNoAnswer
	said := func(message, field string) string {
		return `{"errors":[{"message":"` + message + `","field":` + field + `,"help":null}],"id":"1"}`
	}
	reset := map[string]string{"X-RateLimit-Reset": inSeconds(2 * time.Minute)}
	sendGridAPI.testAnswers(t, []answerCase{
		{name: "test mode", status: 200, phase: accepted},
		{name: "accepted with a text", status: 202, body: "queued", phase: accepted},
		{name: "invalid recipient", status: 400, body: said("Does not contain a valid address.", `"personalizations.0.to.0.email"`), phase: refused, target: domain.RefusalTargetRecipient, recipient: "to@example.net"},
		{name: "invalid recipient without a field", status: 400, body: said("The to array must at least have an email parameter with a valid email address.", "null"), phase: refused, target: domain.RefusalTargetRecipient, recipient: "to@example.net"},
		{name: "invalid copy", status: 400, body: said("Does not contain a valid address.", `"personalizations.0.cc.0.email"`), phase: refused, target: domain.RefusalTargetContent},
		{name: "invalid reply address", status: 400, body: said("Does not contain a valid address.", `"reply_to.email"`), phase: refused, target: domain.RefusalTargetContent},
		{name: "invalid sender", status: 400, body: said("The from object must at least have an email parameter with a valid email address.", `"from.email"`), phase: refused, target: domain.RefusalTargetContent},
		{name: "duplicate recipient", status: 400, body: said("Each unique email address in the personalizations array should only be included once.", `"personalizations"`), phase: refused, target: domain.RefusalTargetContent},
		{name: "bad key", status: 401, body: said("The provided authorization grant is invalid, expired, or revoked", "null"), phase: refused, target: domain.RefusalTargetAccount},
		{name: "no credits left", status: 401, body: said("Maximum credits exceeded", "null"), header: reset, phase: refused, target: domain.RefusalTargetDailyQuota},
		{name: "unverified sender", status: 403, body: said("The from address does not match a verified Sender Identity.", `"from"`), phase: refused, target: domain.RefusalTargetAccount},
		{name: "blocked for a while", status: 403, body: said("You are temporarily blocked from sending emails due to repeated bad requests.", "null"), phase: refused, target: domain.RefusalTargetRate},
		{name: "not acceptable", status: 406, phase: refused, target: domain.RefusalTargetUnknown},
		{name: "too many requests", status: 429, body: said("too many requests", "null"), header: reset, phase: refused, target: domain.RefusalTargetRate, delay: 2 * time.Minute},
		{name: "another region", status: 451, phase: refused, target: domain.RefusalTargetAccount},
		{name: "server error", status: 500, body: said("internal server error", "null"), phase: lost},
	})
}
