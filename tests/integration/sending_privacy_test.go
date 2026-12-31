//go:build integration

package integration

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/repository"
	"github.com/Notifuse/notifuse/internal/service"
	"github.com/Notifuse/notifuse/internal/service/broadcast"
	"github.com/Notifuse/notifuse/internal/service/sending"
	"github.com/Notifuse/notifuse/pkg/logger"
)

// writtenLogs keeps every line that a server logs, whatever its level, with its fields.
type writtenLogs struct {
	mu    sync.Mutex
	lines []string
}

// with returns the lines that contain a text.
func (w *writtenLogs) with(text string) []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var found []string
	for _, line := range w.lines {
		if strings.Contains(strings.ToLower(line), strings.ToLower(text)) {
			found = append(found, line)
		}
	}
	return found
}

func (w *writtenLogs) logger() logger.Logger { return keptLogger{logs: w} }

type keptLogger struct {
	logs   *writtenLogs
	fields map[string]interface{}
}

var _ logger.Logger = keptLogger{}

func (k keptLogger) write(level, message string) {
	k.logs.mu.Lock()
	defer k.logs.mu.Unlock()
	k.logs.lines = append(k.logs.lines, fmt.Sprintf("%s %s %v", level, message, k.fields))
}

func (k keptLogger) Debug(message string) { k.write("debug", message) }
func (k keptLogger) Info(message string)  { k.write("info", message) }
func (k keptLogger) Warn(message string)  { k.write("warn", message) }
func (k keptLogger) Error(message string) { k.write("error", message) }
func (k keptLogger) Fatal(message string) { k.write("fatal", message) }
func (k keptLogger) WithField(name string, value interface{}) logger.Logger {
	return k.WithFields(map[string]interface{}{name: value})
}
func (k keptLogger) WithFields(fields map[string]interface{}) logger.Logger {
	all := maps.Clone(fields)
	for name, value := range k.fields {
		if _, set := all[name]; !set {
			all[name] = value
		}
	}
	return keptLogger{logs: k.logs, fields: all}
}

// keepLogs makes every part of the engine write its logs where the test reads them.
func (b *sendingBench) keepLogs() *writtenLogs {
	b.t.Helper()
	logs := &writtenLogs{}
	b.log = logs.logger()
	const endpoint = "https://api.acme.test"
	emails := service.NewEmailService(b.log, nil, sendingSecret, false, b.workspaces, b.templates, service.NewTemplateService(b.templates, b.workspaces, nil, b.log, endpoint, nil),
		repository.NewMessageHistoryRepository(b.workspaces), http.DefaultClient, endpoint, endpoint, repository.NewTemplateCompanyRepository(b.workspaces))
	emails.SetDKIMKeyStore(service.NewDKIMKeyStore(b.workspaces, sendingSecret))
	feeds := broadcast.NewUnsafeDataFeedFetcher(b.log)
	b.builder = service.NewSendingEmailBuilder(emails, b.templates, repository.NewListRepository(b.workspaces), repository.NewBroadcastRepository(b.workspaces), b.repo, feeds)
	b.broadcasts = sending.NewBroadcasts(b.repo, b.workspaces, b.log, sending.BroadcastConfig{})
	b.control = sending.NewBroadcastControl(b.repo, b.workspaces, b.templates, feeds, b.index, b.log)
	b.attempts = sending.NewAttempts(b.repo, b.builder, b.builder, b.workspaces, b.log, sendingSecret)
	b.admission = b.newAdmission(b.builder, b.index, false)
	return logs
}

// quotingBuilder is a template whose error quotes the data of the email.
type quotingBuilder struct{ sending.Builder }

func (quotingBuilder) Build(context.Context, sending.BuildRequest) (*sending.BuiltEmail, error) {
	return nil, &domain.SendBuildError{Cause: domain.NotSentCauseBuildError, Err: errors.New("ada@example.test is Zenobia")}
}

// The logs of the engine name the emails and the contacts by their identifiers only, whatever goes wrong with
// an email, and even when what fails quotes the address.
//
// Requirements: SEND-183.
func TestLogsOfTheEngineNameNobody(t *testing.T) {
	// Everybody here is called Zenobia, and has an address at example.test.
	const name = "Zenobia"
	quoting := func(t *testing.T, b *sendingBench, table, condition string) {
		mustExec(t, b.db, `CREATE FUNCTION quote_the_contact() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'ada@example.test is Zenobia'; END $$`)
		mustExec(t, b.db, `CREATE TRIGGER quote_the_contact BEFORE INSERT ON `+table+` FOR EACH ROW WHEN (`+condition+`) EXECUTE FUNCTION quote_the_contact()`)
	}
	ordered := func(b *sendingBench) string {
		b.addNotification("order")
		b.addContact("ada@example.test", name)
		return b.send(order("ada@example.test", ""))
	}
	for step, tt := range map[string]struct {
		run func(t *testing.T, b *sendingBench)
		// logged is a line that the step writes: without it the test would look at nothing.
		logged string
	}{
		"a panic": {func(t *testing.T, b *sendingBench) {
			id := ordered(b)
			b.attempts = sending.NewAttempts(b.repo, panickingBuilder{b.builder, "ada@example.test"}, b.builder, b.workspaces, b.log, sendingSecret)
			b.attempt()
			assert.Equal(t, "pending", b.status(id))
		}, "An attempt to send an email panicked"},
		"an email that cannot be built": {func(t *testing.T, b *sendingBench) {
			id := ordered(b)
			b.attempts = sending.NewAttempts(b.repo, quotingBuilder{b.builder}, b.builder, b.workspaces, b.log, sendingSecret)
			b.attempt()
			assert.Equal(t, "failed:build_error", b.status(id))
		}, "An email cannot be built"},
		"a data feed that fails": {func(t *testing.T, b *sendingBench) {
			var status atomic.Int32
			status.Store(http.StatusInternalServerError)
			url, _ := feedServer(t, &status, 0)
			b.addTemplate("letter", domain.TemplateCategoryMarketing, `Hello {{ contact.first_name }}`)
			b.addList("news", false)
			b.addToList(b.addContact("ada@example.test", name).ID, "news", domain.ContactListStatusActive)
			id := b.addBroadcast(testBroadcast{recipientFeed: url})
			b.moveBroadcasts()
			b.run(b.claimLetter())
			assert.Equal(t, "paused", b.broadcastField(id, "status"))
		}, "The emails of a broadcast cannot be built, it is paused"},
		"an effect that fails": {func(t *testing.T, b *sendingBench) {
			ordered(b)
			quoting(t, b, "contact_timeline", "NEW.kind = 'email.sent'")
			b.attempt()
			b.applyEffects()
			assert.Equal(t, 1, b.effectsLeft())
		}, "An effect of an email failed, it is tried again later"},
		"an outcome that cannot be written": {func(t *testing.T, b *sendingBench) {
			ordered(b)
			hookAttempts(t, sending.AttemptHooks{AfterTransmit: func(context.Context, string) {
				mustExec(t, b.db, `ALTER TABLE message_history RENAME TO away`)
			}})
			b.attempt()
		}, "Failed to record the outcome of an email"},
		"an event of a provider that cannot be written": {func(t *testing.T, b *sendingBench) {
			ordered(b)
			id := b.attempt().Request.ID
			b.receivesFrom(domain.EmailProviderKindSendGrid, "")
			quoting(t, b, "suppressions", "true")
			assert.Equal(t, http.StatusOK, b.webhooks(time.Minute)(sendGridDelivery(sendGridEvent("ada@example.test", id, map[string]any{"reason": "550 ada@example.test unknown"}))))
		}, "Left out an event that cannot be written"},
		"an unsubscribe that cannot be written": {func(t *testing.T, b *sendingBench) {
			ordered(b)
			b.addList("news", false)
			b.addToList(b.contactID("ada@example.test"), "news", domain.ContactListStatusActive)
			id := b.attempt().Request.ID
			mustExec(t, b.db, `UPDATE message_history SET list_id = 'news'`)
			b.receivesFrom(domain.EmailProviderKindMailjet, "")
			quoting(t, b, "contact_lists", "true")
			assert.Equal(t, http.StatusOK, b.webhooks(time.Minute)(fmt.Sprintf(`{"event":"unsub","time":%d,"MessageID":42,"email":"ada@example.test","CustomID":%q}`, time.Now().Unix(), id)))
		}, "Unsubscribe kept beside the list"},
		"a journey whose contact left the list": {func(t *testing.T, b *sendingBench) {
			b.addAutomation(domain.TemplateCategoryMarketing, emailStep("mail", ""))
			contact := b.addContact("ada@example.test", name)
			b.subscribe(contact, domain.ContactListStatusUnsubscribed)
			b.enrol(contact, "mail")
			b.tick(b.newExecutor(b.admission))
			assert.Zero(t, b.requests())
		}, "Email node skipped"},
		"a journey that sends": {func(t *testing.T, b *sendingBench) {
			b.addAutomation(domain.TemplateCategoryMarketing, emailStep("mail", ""))
			b.enrol(b.addContact("ada@example.test", name), "mail")
			b.runJourneys(b.newExecutor(b.admission))
			b.eventually("the email is asked for", func() bool { return b.requests() == 1 })
			b.marketingAttempt()
			assert.Equal(t, "sent", b.status(b.journeyEmail()))
		}, "automation"},
		"a stop": {func(t *testing.T, b *sendingBench) {
			ordered(b)
			leaving := newBarrier(t, "the provider")
			b.transactional.onMessage(func(relayMessage) string { leaving.hold(); return "250 queued" })
			worker := b.newServer(sending.WorkerConfig{StopTimeout: time.Millisecond})
			require.NoError(t, worker.Start(context.Background()))
			leaving.wait()
			worker.Stop()
			leaving.open()
			b.eventually("the email is recorded", func() bool { return b.requests() == 0 })
		}, "The sending worker stopped with emails still leaving"},
	} {
		t.Run(step, func(t *testing.T) {
			b := newSendingBench(t)
			logs := b.keepLogs()
			tt.run(t, b)
			assert.NotEmpty(t, logs.with(tt.logged), "the step writes a log")
			assert.Empty(t, logs.with("example.test"), "no address")
			assert.Empty(t, logs.with(name), "no name")
		})
	}
}

// Requirements: SEND-183.
func TestLogsOfAReplyToNothingNameNobody(t *testing.T) {
	for name, headers := range map[string]string{
		"an unknown reply":       `[["Message-Id","<reply-1@mail.test>"]]`,
		"one to an email by SES": `[["In-Reply-To","<0102018f0c1b2c3d-11111111-2222-3333-4444-555555555555-000000@eu-west-1.amazonses.com>"],["Message-Id","<reply-1@mail.test>"]]`,
	} {
		t.Run(name, func(t *testing.T) {
			b := newSendingBench(t)
			logs := b.keepLogs()
			b.receivesFrom(domain.EmailProviderKindMailgun, "")
			form := url.Values{"timestamp": {fmt.Sprint(time.Now().Unix())}, "sender": {"ada@example.test"}, "recipient": {"hello@acme.test"}, "subject": {"Re: Order"}, "message-headers": {headers}}
			status := b.providerPost("/webhooks/email/inbound")(http.Header{"Content-Type": {"application/x-www-form-urlencoded"}}, form.Encode())
			assert.Equal(t, http.StatusOK, status)
			assert.NotEmpty(t, logs.with("inbound"), "the reply is logged")
			assert.Empty(t, logs.with("example.test"))
		})
	}
}
