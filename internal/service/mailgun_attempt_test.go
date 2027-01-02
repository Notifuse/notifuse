package service

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
)

func TestMailgunAnswers(t *testing.T) {
	refused, lost := domain.AttemptPhaseRefused, domain.AttemptPhaseNoAnswer
	said := func(text string) string { return `{"message":"` + text + `"}` }
	cases := []answerCase{
		{name: "invalid recipient", status: 400, body: said("to parameter is not a valid address. please check documentation"), phase: refused, target: domain.RefusalTargetRecipient, recipient: "to@example.net"},
		{name: "invalid recipient in quotes", status: 400, body: said("'to' parameter is not a valid address. please check documentation"), phase: refused, target: domain.RefusalTargetRecipient, recipient: "to@example.net"},
		{name: "invalid copy", status: 400, body: said("cc parameter is not a valid address. please check documentation"), phase: refused, target: domain.RefusalTargetContent},
		{name: "invalid reply address", status: 400, body: said("h:reply-to parameter is not a valid address"), phase: refused, target: domain.RefusalTargetContent},
		{name: "no sender", status: 400, body: said("from parameter is missing"), phase: refused, target: domain.RefusalTargetContent},
		{name: "test domain", status: 400, body: said("Domain sandbox.mailgun.org is not allowed to send: Sandbox subdomains are for test purposes only. Please add your own domain or add the address to authorized recipients"), phase: refused, target: domain.RefusalTargetAccount},
		{name: "free account", status: 400, body: said("Domain mg.example.com is not allowed to send: Free accounts are for test purposes only."), phase: refused, target: domain.RefusalTargetAccount},
		{name: "unverified domain", status: 400, body: said("Domain mg.example.com is not allowed to send: The domain is unverified and requires DNS configuration."), phase: refused, target: domain.RefusalTargetAccount},
		{name: "rate under a bad request", status: 400, body: said("Domain mg.example.com is not allowed to send: request limit exceeded, try again after 60 seconds"), phase: refused, target: domain.RefusalTargetRate, delay: time.Minute},
		{name: "bad key", status: 401, body: "Forbidden", phase: refused, target: domain.RefusalTargetAccount},
		{name: "address not usable", status: 403, body: said("Rejected: IP 192.0.2.1 can't be used to send the message"), phase: refused, target: domain.RefusalTargetAccount},
		{name: "unknown domain", status: 404, body: said("Domain not found: example.com"), phase: refused, target: domain.RefusalTargetAccount},
		{name: "not found yet", status: 404, body: "404 page not found", phase: refused, target: domain.RefusalTargetUnknown},
		{name: "too large", status: 413, body: said("request size exceeds 52.4MiB limit"), phase: refused, target: domain.RefusalTargetContent},
		{name: "recipients rate", status: 420, body: said("request limit exceeded"), header: map[string]string{"X-RateLimit-Reset": inMillis(2 * time.Minute)}, phase: refused, target: domain.RefusalTargetRate, delay: 2 * time.Minute},
		{name: "requests rate", status: 429, body: said("Domain mg.example.com is not allowed to send: account-requests-per-sec limit exceeded, try again after 120 seconds"),
			header: map[string]string{"X-RateLimit-Reset": inMillis(time.Hour)}, phase: refused, target: domain.RefusalTargetRate, delay: 2 * time.Minute},
		{name: "rate until a date", status: 429, body: said("Domain mg.example.com is not allowed to send: recipient limit exceeded, try again after " + time.Now().Add(3*time.Minute).UTC().Format(time.RFC1123)), phase: refused, target: domain.RefusalTargetRate, delay: 3 * time.Minute},
		{name: "rate until a date that passed", status: 429, body: said("request limit exceeded, try again after Mon, 20 Dec 2021 20:33:21 UTC"), phase: refused, target: domain.RefusalTargetRate},
		{name: "server error", status: 500, body: "Internal Server Error", phase: lost},
	}
	mailgunAPI.testAnswers(t, cases)
}

func TestMailgunAnswersToAnEmailWithAttachments(t *testing.T) {
	status, body := http.StatusOK, mailgunAPI.body
	client := serveEmailAPI(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	})
	request := mailgunAPI.request(true)
	request.EmailOptions.Attachments = []domain.Attachment{{Filename: "a.txt", Content: "aGVsbG8="}}
	send := func() error { return mailgunAPI.service(client).SendEmail(context.Background(), request) }
	if err := send(); err != nil {
		t.Fatal(err)
	}
	body = ""
	if got := domain.ClassifySendError(send()); got.Phase != domain.AttemptPhaseNoAnswer {
		t.Fatalf("unexpected phase %s", got.Phase)
	}
	status = http.StatusUnauthorized
	if got := domain.ClassifySendError(send()); got.Target != domain.RefusalTargetAccount || got.Error() != "API returned non-OK status code 401" {
		t.Fatalf("unexpected refusal %+v", got)
	}
}
