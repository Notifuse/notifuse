//go:build integration

package integration

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	shortuuid "github.com/lithammer/shortuuid/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service/templatecompanies"
	"github.com/Notifuse/notifuse/pkg/notifuse_mjml"
	"github.com/Notifuse/notifuse/tests/testutil"
)

// ---------------------------------------------------------------------------------------
// A workspace that sends through Mailpit, with its tasks run the way the mode runs them.

type companyTemplatesEnv struct {
	*companyAPIHarness
	suite     *testutil.IntegrationTestSuite
	log       timedLogger
	serverURL string
	// integration sends the emails of the workspace to Mailpit
	integration *domain.Integration
}

// newCompanyTemplatesEnv starts a suite in the mode, with a workspace whose emails go to
// Mailpit and whose links point at the test server. In external cron mode, a loop calls
// /api/cron the way a real cron does. startWorkers false leaves the email queue unsent.
func newCompanyTemplatesEnv(t *testing.T, mode schedulerMode, startWorkers bool) *companyTemplatesEnv {
	t.Helper()
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	t.Cleanup(testutil.CleanupTestEnvironment)
	log := newTimedLogger()
	suite := mode.new(t, log)
	t.Cleanup(func() { suite.Cleanup() })

	h := newCompanyAPIHarness(t, suite)
	integration, err := suite.DataFactory.SetupWorkspaceWithSMTPProvider(h.ws, mailpitAtFullRate())
	require.NoError(t, err)
	serverURL := suite.ServerManager.GetURL()
	require.NoError(t, suite.DataFactory.SetWorkspaceCustomEndpointURL(h.ws, serverURL))

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if startWorkers {
		require.NoError(t, suite.ServerManager.StartBackgroundWorkers(ctx))
	}
	if mode.cron {
		cron := testutil.NewAPIClient(serverURL)
		done := make(chan struct{})
		go func() {
			defer close(done)
			for ctx.Err() == nil {
				if resp, err := cron.ExecutePendingTasks(10); err == nil {
					_, _ = io.Copy(io.Discard, resp.Body)
					_ = resp.Body.Close()
				}
				select {
				case <-ctx.Done():
				case <-time.After(300 * time.Millisecond):
				}
			}
		}()
		t.Cleanup(func() { cancel(); <-done })
	}
	return &companyTemplatesEnv{companyAPIHarness: h, suite: suite, log: log, serverURL: serverURL, integration: integration}
}

// on returns the environment reporting to t, for use inside a subtest.
func (e *companyTemplatesEnv) on(t *testing.T) *companyTemplatesEnv {
	h := *e.companyAPIHarness
	h.t = t
	c := *e
	c.companyAPIHarness = &h
	return &c
}

// mailpitAtFullRate sends to Mailpit without the default 25 emails a minute, so that a page
// of recipients is delivered in seconds.
func mailpitAtFullRate() testutil.IntegrationOption {
	return testutil.WithIntegrationEmailProvider(domain.EmailProvider{
		Kind:               domain.EmailProviderKindSMTP,
		Senders:            []domain.EmailSender{domain.NewEmailSender("noreply@notifuse.test", "Companies")},
		SMTP:               &domain.SMTPSettings{Host: "localhost", Port: 1025, UseTLS: false},
		RateLimitPerMinute: 6000,
	})
}

func (e *companyTemplatesEnv) newEmail(prefix string) string {
	return fmt.Sprintf("%s-%s@example.com", prefix, uuid.NewString()[:8])
}

// newContact creates a contact and returns its id.
func (e *companyTemplatesEnv) newContact(email string, opts ...testutil.ContactOption) string {
	e.t.Helper()
	_, err := e.suite.DataFactory.CreateContact(e.ws, append([]testutil.ContactOption{testutil.WithContactEmail(email)}, opts...)...)
	require.NoError(e.t, err)
	return e.contactID(email)
}

// companySet is what giveCompanies writes for one contact.
type companySet struct {
	acme, beta, gone, domain string
}

// giveCompanies writes, in SQL, the contact's companies: Acme, its primary (Retail, 50
// employees, custom_datetime_1 with a fraction of a second), then a company being deleted,
// then Beta. Each contact gets its own rows, so renaming one changes no other test.
func (e *companyTemplatesEnv) giveCompanies(contactID string) companySet {
	e.t.Helper()
	s := companySet{acme: "co" + shortuuid.New()[:12], beta: "co" + shortuuid.New()[:12], gone: "co" + shortuuid.New()[:12]}
	s.domain = "acme-" + strings.ToLower(shortuuid.New()[:8]) + ".test"
	e.exec(`INSERT INTO companies (id, name, industry, employee_count, custom_datetime_1) VALUES
		($1, 'Acme', 'Retail', 50, '2026-03-04 08:30:00.123456+00'), ($2, 'Beta', NULL, NULL, NULL), ($3, 'Gone', 'Retail', 5, NULL)`,
		s.acme, s.beta, s.gone)
	e.exec(`INSERT INTO company_domains (domain, company_id, is_primary) VALUES ($1, $2, true)`, s.domain, s.acme)
	e.exec(`UPDATE companies SET deleting_at = now() WHERE id = $1`, s.gone)
	e.exec(`INSERT INTO contact_companies (contact_id, company_id, is_primary, role, source, created_at) VALUES
		($1::uuid, $2, true, 'CTO', 'api', now()),
		($1::uuid, $3, false, 'Ex', 'api', now() + interval '1 second'),
		($1::uuid, $4, false, 'Advisor', 'api', now() + interval '2 seconds')`, contactID, s.acme, s.gone, s.beta)
	return s
}

// ---------------------------------------------------------------------------------------
// The template every send path renders.

// The value every place renders: the primary's name, its custom date (written with a
// fraction of a second, rendered to the second in UTC), its headcount divided by 3, its
// primary domain, then the contact's companies, the primary first, without the company being
// deleted.
func companiesMarker(prefix string, s companySet) string {
	return fmt.Sprintf("%s[Acme|2026-03-04T08:30:00Z|%s|%s|Acme*(CTO),Beta(Advisor),]", prefix, companiesThird, s.domain)
}

// companiesThird is {{ contact.company.employee_count | divided_by: 3 }} for 50 employees: the
// headcount is a float64 on every path (an integer would give 16).
const companiesThird = "16.666666666666668"

const companiesLiquid = `{{ contact.company.name }}|{{ contact.company.custom_datetime_1 }}|{{ contact.company.employee_count | divided_by: 3 }}|{{ contact.company.domain }}|{% for c in contact.companies %}{{ c.name }}{% if c.is_primary %}*{% endif %}({{ c.role }}),{% endfor %}]`

func companiesTreeJSON() string {
	text := func(id, content string, cond *notifuse_mjml.DisplayCondition) map[string]any {
		block := map[string]any{"id": id, "type": "mj-text", "content": content, "attributes": map[string]any{}, "children": []any{}}
		if cond != nil {
			block["display_condition"] = cond
		}
		return block
	}
	value := "Retail"
	tree := map[string]any{
		"id": "mjml-1", "type": "mjml", "attributes": map[string]any{},
		"children": []any{
			map[string]any{"id": "head-1", "type": "mj-head", "attributes": map[string]any{}, "children": []any{
				map[string]any{"id": "preview-1", "type": "mj-preview", "content": "PRE {{ contact.company.name }}", "attributes": map[string]any{}, "children": []any{}},
			}},
			map[string]any{"id": "body-1", "type": "mj-body", "attributes": map[string]any{}, "children": []any{
				map[string]any{"id": "section-1", "type": "mj-section", "attributes": map[string]any{}, "children": []any{
					map[string]any{"id": "column-1", "type": "mj-column", "attributes": map[string]any{}, "children": []any{
						text("view", `<a href="{{ view_in_browser_url }}">View in browser</a>`, nil),
						text("vis", "VIS["+companiesLiquid, nil),
						map[string]any{"id": "liq", "type": "mj-liquid", "content": "<mj-text>LIQ[" + companiesLiquid + "</mj-text>", "attributes": map[string]any{}, "children": []any{}},
						text("retail", "COND-RETAIL", &notifuse_mjml.DisplayCondition{Match: "all", Rules: []notifuse_mjml.DisplayConditionRule{{Variable: "contact.company.industry", Operator: "eq", Value: &value}}}),
						text("absent", "COND-NO-COMPANY", &notifuse_mjml.DisplayCondition{Match: "all", Rules: []notifuse_mjml.DisplayConditionRule{{Variable: "contact.company", Operator: "is_absent"}}}),
					}},
				}},
			}},
		},
	}
	raw, err := json.Marshal(tree)
	if err != nil {
		panic(err)
	}
	return string(raw)
}

// newCompaniesTemplate creates the visual template, or the code-mode one (subject, MJML
// source, preheader and text, without visual blocks or display conditions).
func (e *companyTemplatesEnv) newCompaniesTemplate(code bool, tag string) *domain.Template {
	e.t.Helper()
	txt := "TXT[" + companiesLiquid
	opts := []testutil.TemplateOption{
		testutil.WithTemplateSubject("{{ contact.company.name }} news " + tag),
		func(tm *domain.Template) { tm.Email.Text = &txt },
	}
	if code {
		opts = append(opts, testutil.WithCodeModeTemplate(`<mjml><mj-head><mj-preview>PRE {{ contact.company.name }}</mj-preview></mj-head><mj-body><mj-section><mj-column>`+
			`<mj-text><a href="{{ view_in_browser_url }}">View in browser</a></mj-text>`+
			`<mj-text>VIS[`+companiesLiquid+`</mj-text>`+
			`</mj-column></mj-section></mj-body></mjml>`))
	} else {
		opts = append(opts, func(tm *domain.Template) {
			block, err := notifuse_mjml.UnmarshalEmailBlock([]byte(companiesTreeJSON()))
			require.NoError(e.t, err)
			tm.Email.VisualEditorTree = block
		})
	}
	template, err := e.suite.DataFactory.CreateTemplate(e.ws, opts...)
	require.NoError(e.t, err)
	return template
}

// assertCompaniesRendered checks every place of the delivered email.
func assertCompaniesRendered(t *testing.T, msg *testutil.MailpitMessage, s companySet, code bool, tag string) {
	t.Helper()
	assert.Equal(t, "Acme news "+tag, msg.Subject)
	assert.Contains(t, msg.HTML, "PRE Acme", "preheader")
	assert.Contains(t, msg.HTML, companiesMarker("VIS", s), "visual block")
	assert.Contains(t, msg.Text, companiesMarker("TXT", s), "text part")
	assert.NotContains(t, msg.HTML, "Gone")
	assert.NotContains(t, msg.Text, "Gone")
	if !code {
		assert.Contains(t, msg.HTML, companiesMarker("LIQ", s), "mj-liquid block")
		assert.Contains(t, msg.HTML, "COND-RETAIL", "display condition on the primary's industry")
		assert.NotContains(t, msg.HTML, "COND-NO-COMPANY", "display condition on an absent company")
	}
}

// assertWebVersionKeepsSentCompanies opens the email's web version after the primary is
// renamed: the page shows what was sent, so it read no company again.
func (e *companyTemplatesEnv) assertWebVersionKeepsSentCompanies(t *testing.T, reads *companyReads, msg *testutil.MailpitMessage, s companySet, code bool) {
	t.Helper()
	link := deliveredWebVersionLink(t, msg.HTML)
	e.exec(`UPDATE companies SET name = 'Renamed' WHERE id = $1`, s.acme)
	before := reads.count()
	resp, body := getWebVersion(t, link)
	assert.Equal(t, before, reads.count(), "the page reads no company")
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	assert.Contains(t, body, companiesMarker("VIS", s))
	if !code {
		assert.Contains(t, body, companiesMarker("LIQ", s))
		assert.Contains(t, body, "COND-RETAIL")
	}
	assert.NotContains(t, body, "Renamed")
}

// ---------------------------------------------------------------------------------------
// Send paths.

// sendBroadcast sends a broadcast of the template to a new list holding emails, and returns
// its id.
func (e *companyTemplatesEnv) sendBroadcast(opts []testutil.BroadcastOption, emails ...string) string {
	e.t.Helper()
	return e.sendBroadcastAt(nil, opts, emails...)
}

// sendBroadcastAt is sendBroadcast scheduled at a time, or sent now when at is nil.
func (e *companyTemplatesEnv) sendBroadcastAt(at *time.Time, opts []testutil.BroadcastOption, emails ...string) string {
	e.t.Helper()
	list, err := e.suite.DataFactory.CreateList(e.ws)
	require.NoError(e.t, err)
	for _, email := range emails {
		_, err = e.suite.DataFactory.CreateContactList(e.ws, testutil.WithContactListEmail(email),
			testutil.WithContactListListID(list.ID), testutil.WithContactListStatus(domain.ContactListStatusActive))
		require.NoError(e.t, err)
	}
	broadcast, err := e.suite.DataFactory.CreateBroadcast(e.ws,
		append([]testutil.BroadcastOption{testutil.WithBroadcastAudience(domain.AudienceSettings{List: list.ID, ExcludeUnsubscribed: true})}, opts...)...)
	require.NoError(e.t, err)
	schedule := map[string]any{"id": broadcast.ID, "send_now": true}
	if at != nil {
		schedule = map[string]any{"id": broadcast.ID, "send_now": false, "scheduled_date": at.Format("2006-01-02"),
			"scheduled_time": at.Format("15:04"), "timezone": "UTC"}
	}
	code, out := e.post("/api/broadcasts.schedule", schedule)
	require.Equal(e.t, http.StatusOK, code, out)
	return broadcast.ID
}

func (e *companyTemplatesEnv) waitBroadcastProcessed(broadcastID string, timeout time.Duration) {
	e.t.Helper()
	status, err := testutil.WaitForBroadcastStatus(e.t, e.client, broadcastID, []string{"processed", "failed", "paused", "cancelled"}, timeout)
	require.NoError(e.t, err)
	require.Equal(e.t, "processed", status)
}

// sendTransactional sends the template as a transactional email to email, through the API.
func (e *companyTemplatesEnv) sendTransactional(templateID, email string, extra map[string]any) (int, map[string]any) {
	e.t.Helper()
	notification, err := e.suite.DataFactory.CreateTransactionalNotification(e.ws, testutil.WithTransactionalNotificationChannels(
		domain.ChannelTemplates{domain.TransactionalChannelEmail: domain.ChannelTemplate{TemplateID: templateID, Settings: map[string]any{}}}))
	require.NoError(e.t, err)
	body := map[string]any{"id": notification.ID, "contact": map[string]any{"email": email}, "channels": []string{"email"}}
	for k, v := range extra {
		body[k] = v
	}
	return e.post("/api/transactional.send", map[string]any{"notification": body})
}

func (e *companyTemplatesEnv) mustSendTransactional(templateID, email string, extra map[string]any) *testutil.MailpitMessage {
	e.t.Helper()
	code, out := e.sendTransactional(templateID, email, extra)
	require.Equal(e.t, http.StatusOK, code, "%v %v", out, e.log.matching(func(entry timedLogEntry) bool { return entry.level == "error" }))
	msg, err := testutil.WaitForMailpitMessageByRecipient(e.t, email, 20*time.Second)
	require.NoError(e.t, err)
	return msg
}

// newAutomation creates an active automation on a list: a custom event, then an email of
// the template. It returns the event name and the list.
func (e *companyTemplatesEnv) newAutomation(templateID string) (eventName, listID string) {
	e.t.Helper()
	list, err := e.suite.DataFactory.CreateList(e.ws)
	require.NoError(e.t, err)
	id, triggerID, emailID := shortuuid.New(), shortuuid.New(), shortuuid.New()
	eventName = "companies_template_" + uuid.NewString()[:8]
	code, out := e.post("/api/automations.create", map[string]any{"automation": map[string]any{
		"id": id, "workspace_id": e.ws, "name": "Companies in templates", "status": "draft", "list_id": list.ID,
		"trigger":      map[string]any{"event_kind": "custom_event", "custom_event_name": eventName, "frequency": "every_time"},
		"root_node_id": triggerID,
		"nodes": []map[string]any{
			{"id": triggerID, "automation_id": id, "type": "trigger", "config": map[string]any{}, "next_node_id": emailID, "position": map[string]any{"x": 0, "y": 0}},
			{"id": emailID, "automation_id": id, "type": "email", "config": map[string]any{"template_id": templateID}, "position": map[string]any{"x": 0, "y": 100}},
		},
		"stats": map[string]any{"enrolled": 0, "completed": 0, "exited": 0, "failed": 0},
	}})
	require.Equal(e.t, http.StatusCreated, code, out)
	code, out = e.post("/api/automations.activate", map[string]any{"automation_id": id})
	require.Equal(e.t, http.StatusOK, code, out)
	return eventName, list.ID
}

// messageData returns the template data of the messages of a broadcast, or of a contact,
// keyed by recipient, read through the API (message_data is stored encrypted).
func (e *companyTemplatesEnv) messageData(client *testutil.APIClient, filter map[string]string) (int, map[string]map[string]any) {
	e.t.Helper()
	params := map[string]string{"workspace_id": e.ws, "limit": "100"}
	for k, v := range filter {
		params[k] = v
	}
	resp, err := client.Get("/api/messages.list", params)
	require.NoError(e.t, err)
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode, nil
	}
	var payload struct {
		Messages []struct {
			ContactEmail string `json:"contact_email"`
			MessageData  struct {
				Data map[string]any `json:"data"`
			} `json:"message_data"`
		} `json:"messages"`
	}
	require.NoError(e.t, json.Unmarshal(raw, &payload))
	out := map[string]map[string]any{}
	for _, m := range payload.Messages {
		require.NotContains(e.t, out, m.ContactEmail, "%s got two messages", m.ContactEmail)
		out[m.ContactEmail] = m.MessageData.Data
	}
	return resp.StatusCode, out
}

// sentCompanyName returns contact.company.name in a message's template data, "" without one.
func sentCompanyName(data map[string]any) string {
	contact, _ := data["contact"].(map[string]any)
	company, _ := contact["company"].(map[string]any)
	name, _ := company["name"].(string)
	return name
}

// ---------------------------------------------------------------------------------------
// The read of the companies, seen from the test.

// companyReads counts the reads of companies the sends start, through the hook Load calls
// first. wait, when set, is called with the send's deadline before the read.
type companyReads struct {
	mu        sync.Mutex
	deadlines []time.Time
	wait      func(ctx context.Context, deadline time.Time)
}

func watchCompanyReads(t *testing.T) *companyReads {
	r := &companyReads{}
	templatecompanies.SetBeforeReadHook(func(ctx context.Context, deadline time.Time) {
		r.mu.Lock()
		r.deadlines = append(r.deadlines, deadline)
		wait := r.wait
		r.mu.Unlock()
		if wait != nil {
			wait(ctx, deadline)
		}
	})
	t.Cleanup(func() { templatecompanies.SetBeforeReadHook(nil) })
	return r
}

func (r *companyReads) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.deadlines)
}

func (r *companyReads) setWait(wait func(ctx context.Context, deadline time.Time)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.wait = wait
}

// waitUntil sleeps until at, or until ctx ends.
func waitUntil(ctx context.Context, at time.Time) {
	select {
	case <-ctx.Done():
	case <-time.After(time.Until(at)):
	}
}

// companiesReadWaiters counts the sessions whose read of the companies waits on a lock not
// granted. The background tasks of companies also read contact_companies, so the read is
// recognised by its statement.
func (e *companyTemplatesEnv) companiesReadWaiters() int {
	var n int
	require.NoError(e.t, e.db.QueryRow(`SELECT count(*) FROM pg_locks l JOIN pg_stat_activity a ON a.pid = l.pid
		WHERE NOT l.granted AND a.datname = current_database()
		  AND a.query LIKE '%ROW_NUMBER() OVER (PARTITION BY l.contact_id%'`).Scan(&n))
	return n
}

// lockContactCompanies holds contact_companies in ACCESS EXCLUSIVE mode from another session
// until the returned function is called.
func (e *companyTemplatesEnv) lockContactCompanies() (release func()) {
	e.t.Helper()
	tx, err := e.db.Begin()
	require.NoError(e.t, err)
	_, err = tx.Exec(`LOCK TABLE contact_companies IN ACCESS EXCLUSIVE MODE`)
	require.NoError(e.t, err)
	var once sync.Once
	release = func() { once.Do(func() { _ = tx.Rollback() }) }
	e.t.Cleanup(release)
	return release
}

// companiesWarnings returns the warnings the server logged for sends that went without
// companies, in the workspace.
func (e *companyTemplatesEnv) companiesWarnings() []timedLogEntry {
	return e.log.matching(func(entry timedLogEntry) bool {
		return entry.level == "warn" && entry.fields["workspace_id"] == e.ws && strings.HasPrefix(entry.msg, "Companies not read for templates")
	})
}

// batchFallbacks returns, for each broadcast batch the queue sender enqueued, its fallback
// count, in order.
func (e *companyTemplatesEnv) batchFallbacks(broadcastID string) []int {
	var out []int
	for _, entry := range e.log.matching(func(entry timedLogEntry) bool {
		return entry.msg == "Batch enqueued successfully" && entry.fields["broadcast_id"] == broadcastID
	}) {
		n, _ := entry.fields["companies_fallback"].(int)
		out = append(out, n)
	}
	return out
}

// ---------------------------------------------------------------------------------------
// An SMTP server that answers each message after a delay and keeps what it received.

type slowSMTPServer struct {
	listener net.Listener
	delay    time.Duration
	mu       sync.Mutex
	received map[string][]string
	wg       sync.WaitGroup
}

func newSlowSMTPServer(t *testing.T, delay time.Duration) *slowSMTPServer {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	s := &slowSMTPServer{listener: listener, delay: delay, received: map[string][]string{}}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			s.wg.Add(1)
			go func() { defer s.wg.Done(); s.handle(conn) }()
		}
	}()
	t.Cleanup(func() { _ = listener.Close(); s.wg.Wait() })
	return s
}

func (s *slowSMTPServer) handle(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	reader := bufio.NewReader(conn)
	write := func(line string) { _, _ = conn.Write([]byte(line + "\r\n")) }
	write("220 slow-mock ESMTP")
	var recipient string
	var data strings.Builder
	inData := false
	for {
		_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		if inData {
			if strings.TrimRight(line, "\r\n") == "." {
				inData = false
				time.Sleep(s.delay)
				s.mu.Lock()
				s.received[recipient] = append(s.received[recipient], data.String())
				s.mu.Unlock()
				data.Reset()
				write("250 OK queued")
				continue
			}
			data.WriteString(line)
			continue
		}
		cmd := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(cmd, "EHLO"), strings.HasPrefix(cmd, "HELO"):
			write("250-slow-mock")
			write("250 OK")
		case strings.HasPrefix(cmd, "RCPT TO"):
			recipient = strings.ToLower(strings.Trim(strings.TrimPrefix(cmd, "RCPT TO:"), "<> "))
			write("250 OK")
		case cmd == "DATA":
			inData = true
			write("354 Start mail input")
		case cmd == "QUIT":
			write("221 Bye")
			return
		default:
			write("250 OK")
		}
	}
}

func (s *slowSMTPServer) messagesTo(address string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.received[strings.ToLower(address)]...)
}

func (s *slowSMTPServer) port() int { return s.listener.Addr().(*net.TCPAddr).Port }

// ---------------------------------------------------------------------------------------

// Every send path shows the contact's companies the same way: the main company in the
// subject, the preheader, a visual block, an mj-liquid block, a display condition and the
// text part, with a visual template and a code-mode one; the web version shows what was
// sent without reading the companies again.
func TestTemplateCompaniesRenderOnEverySendPath(t *testing.T) {
	for _, mode := range schedulerModes() {
		t.Run(mode.name, func(t *testing.T) {
			e := newCompanyTemplatesEnv(t, mode, true)
			reads := watchCompanyReads(t)

			for _, code := range []bool{false, true} {
				kind := map[bool]string{false: "visual", true: "code"}[code]
				tag := uuid.NewString()[:8]
				template := e.newCompaniesTemplate(code, tag)

				t.Run(kind+" template, broadcast", func(t *testing.T) {
					e := e.on(t)
					email := e.newEmail("tc-broadcast")
					s := e.giveCompanies(e.newContact(email))
					broadcastID := e.sendBroadcast([]testutil.BroadcastOption{testutil.WithBroadcastTemplateID(template.ID)}, email)
					msg, err := testutil.WaitForMailpitMessageByRecipient(t, email, 60*time.Second)
					require.NoError(t, err)
					assertCompaniesRendered(t, msg, s, code, tag)
					e.waitBroadcastProcessed(broadcastID, 30*time.Second)
					e.assertWebVersionKeepsSentCompanies(t, reads, msg, s, code)
				})

				t.Run(kind+" template, test send", func(t *testing.T) {
					e := e.on(t)
					email := e.newEmail("tc-testsend")
					s := e.giveCompanies(e.newContact(email))
					list, err := e.suite.DataFactory.CreateList(e.ws)
					require.NoError(t, err)
					broadcast, err := e.suite.DataFactory.CreateBroadcast(e.ws, testutil.WithBroadcastTemplateID(template.ID),
						testutil.WithBroadcastAudience(domain.AudienceSettings{List: list.ID}))
					require.NoError(t, err)
					status, out := e.post("/api/broadcasts.sendToIndividual", map[string]any{
						"broadcast_id": broadcast.ID, "recipient_email": email, "template_id": template.ID,
					})
					require.Equal(t, http.StatusOK, status, out)
					msg, err := testutil.WaitForMailpitMessageByRecipient(t, email, 20*time.Second)
					require.NoError(t, err)
					assertCompaniesRendered(t, msg, s, code, tag)
				})

				t.Run(kind+" template, test of the template", func(t *testing.T) {
					e := e.on(t)
					email := e.newEmail("tc-templatetest")
					s := e.giveCompanies(e.newContact(email))
					status, out := e.post("/api/transactional.testTemplate", map[string]any{
						"template_id": template.ID, "recipient_email": email,
						"integration_id": e.integration.ID, "sender_id": e.integration.EmailProvider.Senders[0].ID,
					})
					require.Equal(t, http.StatusOK, status, out)
					msg, err := testutil.WaitForMailpitMessageByRecipient(t, email, 20*time.Second)
					require.NoError(t, err)
					assertCompaniesRendered(t, msg, s, code, tag)
				})

				t.Run(kind+" template, automation", func(t *testing.T) {
					e := e.on(t)
					eventName, listID := e.newAutomation(template.ID)
					email := e.newEmail("tc-automation")
					s := e.giveCompanies(e.newContact(email))
					_, err := e.suite.DataFactory.CreateContactList(e.ws, testutil.WithContactListEmail(email),
						testutil.WithContactListListID(listID), testutil.WithContactListStatus(domain.ContactListStatusActive))
					require.NoError(t, err)
					require.NoError(t, e.suite.DataFactory.CreateCustomEvent(e.ws, email, eventName, map[string]any{}))
					msg, err := testutil.WaitForMailpitMessageByRecipient(t, email, 30*time.Second)
					require.NoError(t, err)
					assertCompaniesRendered(t, msg, s, code, tag)
					e.assertWebVersionKeepsSentCompanies(t, reads, msg, s, code)
				})

				t.Run(kind+" template, transactional", func(t *testing.T) {
					e := e.on(t)
					email := e.newEmail("tc-transactional")
					s := e.giveCompanies(e.newContact(email))
					msg := e.mustSendTransactional(template.ID, email, nil)
					assertCompaniesRendered(t, msg, s, code, tag)
				})

				t.Run(kind+" template, double opt-in", func(t *testing.T) {
					e := e.on(t)
					email := e.newEmail("tc-doi")
					s := e.giveCompanies(e.newContact(email))
					list, err := e.suite.DataFactory.CreateList(e.ws, testutil.WithListPublic(true), testutil.WithListDoubleOptin(true),
						func(l *domain.List) {
							l.DoubleOptInTemplate = &domain.TemplateReference{ID: template.ID, Version: template.Version}
						})
					require.NoError(t, err)
					anonymous := testutil.NewAPIClient(e.serverURL)
					resp, err := anonymous.Post("/subscribe", map[string]any{
						"workspace_id": e.ws, "contact": map[string]any{"email": email}, "list_ids": []string{list.ID},
					})
					require.NoError(t, err)
					raw, _ := io.ReadAll(resp.Body)
					_ = resp.Body.Close()
					require.Equal(t, http.StatusOK, resp.StatusCode, string(raw))
					msg, err := testutil.WaitForMailpitMessageByRecipient(t, email, 20*time.Second)
					require.NoError(t, err)
					assertCompaniesRendered(t, msg, s, code, tag)
				})
			}

			assert.Positive(t, reads.count(), "the sends read the companies")
			assert.Empty(t, e.companiesWarnings(), "no send fell back")
		})
	}
}

// A send whose content does not show companies reads none; one whose content does, through
// any place, reads them; a send that cannot read them in time renders the template without
// them.
func TestTemplateCompaniesFallbackRenders(t *testing.T) {
	mode := schedulerModes()[1] // external cron
	e := newCompanyTemplatesEnv(t, mode, true)
	reads := watchCompanyReads(t)
	factory := e.suite.DataFactory

	template := func(t *testing.T, opts ...testutil.TemplateOption) *domain.Template {
		t.Helper()
		tm, err := factory.CreateTemplate(e.ws, opts...)
		require.NoError(t, err)
		return tm
	}
	// readsDuring returns how many reads of companies fn started.
	readsDuring := func(fn func()) int {
		before := reads.count()
		fn()
		return reads.count() - before
	}
	contactWithCompanies := func(t *testing.T, prefix string, opts ...testutil.ContactOption) (string, companySet) {
		t.Helper()
		e := e.on(t)
		email := e.newEmail(prefix)
		return email, e.giveCompanies(e.newContact(email, opts...))
	}

	t.Run("a template that does not show companies reads none", func(t *testing.T) {
		e := e.on(t)
		tm := template(t, testutil.WithTemplateSubject("News from our company"), testutil.WithTemplateEmailContent("Hello {{ contact.first_name }}, our company says hi"))
		email, _ := contactWithCompanies(t, "fb-none")
		var msg *testutil.MailpitMessage
		assert.Equal(t, 0, readsDuring(func() { msg = e.mustSendTransactional(tm.ID, email, nil) }))
		assert.Equal(t, "News from our company", msg.Subject)

		// Even 800 ms from a deadline, the send reads nothing and goes out.
		notification, err := factory.CreateTransactionalNotification(e.ws, testutil.WithTransactionalNotificationChannels(
			domain.ChannelTemplates{domain.TransactionalChannelEmail: domain.ChannelTemplate{TemplateID: tm.ID, Settings: map[string]any{}}}))
		require.NoError(t, err)
		email, _ = contactWithCompanies(t, "fb-none-deadline")
		ctx, cancel := context.WithTimeout(context.WithValue(context.Background(), domain.SystemCallKey, true), 800*time.Millisecond)
		defer cancel()
		assert.Equal(t, 0, readsDuring(func() {
			_, err = e.suite.ServerManager.GetApp().GetTransactionalNotificationService().SendNotification(ctx, e.ws, domain.TransactionalNotificationSendParams{
				ID: notification.ID, Contact: &domain.Contact{Email: email}, Channels: []domain.TransactionalChannel{domain.TransactionalChannelEmail},
			})
		}))
		require.NoError(t, err)
		_, err = testutil.WaitForMailpitMessageByRecipient(t, email, 20*time.Second)
		require.NoError(t, err)
	})

	t.Run("only the French translation shows the company: read for a French recipient only", func(t *testing.T) {
		e := e.on(t)
		frTree := testutil.CreateMJMLBlockWithContent("FR {{ contact.company.name }}")
		tm := template(t, testutil.WithTemplateSubject("Plain"), testutil.WithTemplateEmailContent("EN plain"),
			testutil.WithTemplateTranslations(map[string]domain.TemplateTranslation{
				"fr": {Email: &domain.EmailTemplate{Subject: "FR {{ contact.company.name }}", VisualEditorTree: frTree}},
			}))
		email, _ := contactWithCompanies(t, "fb-en")
		var msg *testutil.MailpitMessage
		assert.Equal(t, 0, readsDuring(func() { msg = e.mustSendTransactional(tm.ID, email, nil) }))
		assert.Contains(t, msg.HTML, "EN plain")

		frEmail, _ := contactWithCompanies(t, "fb-fr", testutil.WithContactLanguage("fr"))
		assert.Equal(t, 1, readsDuring(func() { msg = e.mustSendTransactional(tm.ID, frEmail, nil) }))
		assert.Equal(t, "FR Acme", msg.Subject)
		assert.Contains(t, msg.HTML, "FR Acme")
	})

	t.Run("the send's own subject and preview can show the company", func(t *testing.T) {
		e := e.on(t)
		tm := template(t, testutil.WithTemplateSubject("Plain"), testutil.WithTemplateEmailContent("plain body"))
		email, _ := contactWithCompanies(t, "fb-subject")
		var msg *testutil.MailpitMessage
		assert.Equal(t, 1, readsDuring(func() {
			msg = e.mustSendTransactional(tm.ID, email, map[string]any{"email_options": map[string]any{"subject": "For {{ contact.company.name }}"}})
		}))
		assert.Equal(t, "For Acme", msg.Subject)

		email, _ = contactWithCompanies(t, "fb-preview")
		assert.Equal(t, 1, readsDuring(func() {
			msg = e.mustSendTransactional(tm.ID, email, map[string]any{"email_options": map[string]any{"subject_preview": "Preview {{ contact.company.name }}"}})
		}))
		assert.Contains(t, msg.HTML, "Preview Acme")
	})

	t.Run("a preheader alone shows the company", func(t *testing.T) {
		e := e.on(t)
		tm := template(t, testutil.WithTemplateSubject("Plain"), func(tm *domain.Template) {
			tm.Email.VisualEditorTree = testutil.CreateMJMLBlockWithContentAndPreview("plain body", "Pre {{ contact.company.name }}")
		})
		email, _ := contactWithCompanies(t, "fb-preheader")
		var msg *testutil.MailpitMessage
		assert.Equal(t, 1, readsDuring(func() { msg = e.mustSendTransactional(tm.ID, email, nil) }))
		assert.Contains(t, msg.HTML, "Pre Acme")
	})

	t.Run("a display condition alone shows the block to the right recipients", func(t *testing.T) {
		e := e.on(t)
		retail := "Retail"
		for _, tc := range []struct {
			op    string
			value *string
			// whether a contact with Acme, then one without company, gets the block
			withCompany, without bool
		}{
			{"eq", &retail, true, false},
			{"is_absent", nil, false, true},
		} {
			t.Run(tc.op, func(t *testing.T) {
				e := e.on(t)
				tree := testutil.CreateMJMLBlockWithContent("BLOCK-" + tc.op)
				section := tree.GetChildren()[0].GetChildren()[0]
				textBlock := section.GetChildren()[0].GetChildren()[0]
				raw, err := json.Marshal(textBlock)
				require.NoError(t, err)
				var m map[string]any
				require.NoError(t, json.Unmarshal(raw, &m))
				m["display_condition"] = notifuse_mjml.DisplayCondition{Match: "all", Rules: []notifuse_mjml.DisplayConditionRule{{Variable: "contact.company.industry", Operator: tc.op, Value: tc.value}}}
				raw, err = json.Marshal(m)
				require.NoError(t, err)
				conditioned, err := notifuse_mjml.UnmarshalEmailBlock(raw)
				require.NoError(t, err)
				section.GetChildren()[0].SetChildren([]notifuse_mjml.EmailBlock{conditioned})
				tm := template(t, testutil.WithTemplateSubject("Plain"), func(tm *domain.Template) { tm.Email.VisualEditorTree = tree })

				email, _ := contactWithCompanies(t, "fb-cond")
				var msg *testutil.MailpitMessage
				assert.Equal(t, 1, readsDuring(func() { msg = e.mustSendTransactional(tm.ID, email, nil) }))
				assert.Equal(t, tc.withCompany, strings.Contains(msg.HTML, "BLOCK-"+tc.op))

				bare := e.newEmail("fb-cond-bare")
				e.newContact(bare)
				msg = e.mustSendTransactional(tm.ID, bare, nil)
				assert.Equal(t, tc.without, strings.Contains(msg.HTML, "BLOCK-"+tc.op))
			})
		}
	})

	t.Run("tags the compiler cleans or that reach companies indirectly read them", func(t *testing.T) {
		e := e.on(t)
		for name, content := range map[string]string{
			"zero-width character": "X {{ contact.com​pany.name }}",
			"dynamic index":        `{% assign k = "contact" %}X {{ [k].company.name }}`,
			"assigned contact":     "{% assign c = contact %}X {{ c.company.name }}",
			"bracket key":          `{% assign k = "company" %}X {{ contact[k].name }}`,
		} {
			t.Run(name, func(t *testing.T) {
				e := e.on(t)
				tm := template(t, testutil.WithTemplateSubject("Plain"), testutil.WithTemplateEmailContent(content))
				email, _ := contactWithCompanies(t, "fb-tag")
				var msg *testutil.MailpitMessage
				assert.Equal(t, 1, readsDuring(func() { msg = e.mustSendTransactional(tm.ID, email, nil) }))
				assert.Contains(t, msg.HTML, "X Acme")
			})
		}
	})

	t.Run("a new template version is used by the next transactional send", func(t *testing.T) {
		e := e.on(t)
		tm := template(t, testutil.WithTemplateSubject("Plain"), testutil.WithTemplateEmailContent("V1 plain"))
		notification, err := factory.CreateTransactionalNotification(e.ws, testutil.WithTransactionalNotificationChannels(
			domain.ChannelTemplates{domain.TransactionalChannelEmail: domain.ChannelTemplate{TemplateID: tm.ID, Settings: map[string]any{}}}))
		require.NoError(t, err)
		send := func() *testutil.MailpitMessage {
			email, _ := contactWithCompanies(t, "fb-version")
			code, out := e.post("/api/transactional.send", map[string]any{"notification": map[string]any{
				"id": notification.ID, "contact": map[string]any{"email": email}, "channels": []string{"email"},
			}})
			require.Equal(t, http.StatusOK, code, out)
			msg, err := testutil.WaitForMailpitMessageByRecipient(t, email, 20*time.Second)
			require.NoError(t, err)
			return msg
		}
		var msg *testutil.MailpitMessage
		assert.Equal(t, 0, readsDuring(func() { msg = send() }))
		assert.Contains(t, msg.HTML, "V1 plain")

		tm.Email.VisualEditorTree = testutil.CreateMJMLBlockWithContent("V2 {{ contact.company.name }}")
		require.NoError(t, factory.UpdateTemplate(e.ws, tm))
		assert.Equal(t, 1, readsDuring(func() { msg = send() }))
		assert.Contains(t, msg.HTML, "V2 Acme")
	})

	t.Run("two workspaces with the same template id and version decide each on their own", func(t *testing.T) {
		e := e.on(t)
		// The other workspace's owner signs in with a client of their own.
		user, err := factory.CreateUser()
		require.NoError(t, err)
		workspace, err := factory.CreateWorkspace()
		require.NoError(t, err)
		require.NoError(t, factory.AddUserToWorkspace(user.ID, workspace.ID, "owner"))
		client := testutil.NewAPIClient(e.serverURL)
		require.NoError(t, client.Login(user.Email, "password"))
		client.SetWorkspaceID(workspace.ID)
		db, err := factory.GetWorkspaceDB(workspace.ID)
		require.NoError(t, err)
		other := &companyAPIHarness{t: t, client: client, db: db, ws: workspace.ID}
		_, err = factory.SetupWorkspaceWithSMTPProvider(other.ws, mailpitAtFullRate())
		require.NoError(t, err)
		id := "tmplshared" + strings.ToLower(shortuuid.New()[:8])
		citing := template(t, func(tm *domain.Template) { tm.ID = id }, testutil.WithTemplateSubject("S"), testutil.WithTemplateEmailContent("X {{ contact.company.name }}"))
		_, err = factory.CreateTemplate(other.ws, func(tm *domain.Template) { tm.ID = id }, testutil.WithTemplateSubject("S"), testutil.WithTemplateEmailContent("plain"))
		require.NoError(t, err)
		require.Equal(t, int64(1), citing.Version)

		otherEnv := &companyTemplatesEnv{companyAPIHarness: other, suite: e.suite, log: e.log, serverURL: e.serverURL}
		for _, order := range [][]*companyTemplatesEnv{{e, otherEnv}, {otherEnv, e}} {
			for _, env := range order {
				email := env.newEmail("fb-shared")
				env.giveCompanies(env.newContact(email))
				var msg *testutil.MailpitMessage
				n := readsDuring(func() { msg = env.mustSendTransactional(id, email, nil) })
				if env == e {
					assert.Equal(t, 1, n)
					assert.Contains(t, msg.HTML, "X Acme")
				} else {
					assert.Equal(t, 0, n)
					assert.Contains(t, msg.HTML, "plain")
				}
			}
		}
	})

	t.Run("an A/B broadcast reads companies for the variation that shows them", func(t *testing.T) {
		e := e.on(t)
		citing := template(t, testutil.WithTemplateSubject("A {{ contact.company.name | default: 'none' }}"))
		plain := template(t, testutil.WithTemplateSubject("B plain"))
		var emails []string
		for i := 0; i < 12; i++ {
			email, _ := contactWithCompanies(t, "fb-ab")
			emails = append(emails, email)
		}
		broadcastID := e.sendBroadcast([]testutil.BroadcastOption{
			testutil.WithBroadcastABTesting([]string{citing.ID, plain.ID}),
			func(b *domain.Broadcast) {
				b.TestSettings.SamplePercentage = 100
				b.TestSettings.AutoSendWinner = false
			},
		}, emails...)
		seen := map[string]int{}
		for _, email := range emails {
			msg, err := testutil.WaitForMailpitMessageByRecipient(t, email, 60*time.Second)
			require.NoError(t, err)
			seen[msg.Subject]++
			assert.Contains(t, []string{"A Acme", "B plain"}, msg.Subject, "variation A shows the company, B does not")
		}
		assert.Len(t, seen, 2, "both variations were sent: %v", seen)
		// The test phase covers everyone and then waits for a winner: the messages are what
		// is waited for.
		var data map[string]map[string]any
		require.Eventually(t, func() bool {
			_, data = e.messageData(e.client, map[string]string{"broadcast_id": broadcastID})
			return len(data) == len(emails)
		}, 30*time.Second, 300*time.Millisecond)
		for _, email := range emails {
			msg, err := testutil.WaitForMailpitMessageByRecipient(t, email, 5*time.Second)
			require.NoError(t, err)
			contact, _ := data[email]["contact"].(map[string]any)
			if msg.Subject == "A Acme" {
				assert.Equal(t, "Acme", sentCompanyName(data[email]), email)
			} else {
				assert.NotContains(t, contact, "company", "%s got variation B: its companies were not read", email)
				assert.NotContains(t, contact, "companies", email)
			}
		}
		require.Eventually(t, func() bool { return len(e.batchFallbacks(broadcastID)) > 0 }, 30*time.Second, 200*time.Millisecond)
		for _, n := range e.batchFallbacks(broadcastID) {
			assert.Equal(t, 0, n)
		}
	})

	t.Run("a template dividing by an absent headcount fails like an absent contact field", func(t *testing.T) {
		e := e.on(t)
		tm := template(t, testutil.WithTemplateSubject("Divide"), testutil.WithTemplateEmailContent("DIV[{{ 100 | divided_by: contact.company.employee_count }}]"))
		withCompany, _ := contactWithCompanies(t, "fb-div-ok")
		bare := e.newEmail("fb-div-bare")
		e.newContact(bare)

		code, out := e.sendTransactional(tm.ID, bare, nil)
		assert.NotEqual(t, http.StatusOK, code, "the transactional send reports the rendering error: %v", out)

		broadcastID := e.sendBroadcast([]testutil.BroadcastOption{testutil.WithBroadcastTemplateID(tm.ID)}, withCompany, bare)
		msg, err := testutil.WaitForMailpitMessageByRecipient(t, withCompany, 60*time.Second)
		require.NoError(t, err)
		assert.Contains(t, msg.HTML, "DIV[2]") // 100 / 50
		e.waitBroadcastProcessed(broadcastID, 30*time.Second)
		_, sent := e.messageData(e.client, map[string]string{"broadcast_id": broadcastID})
		assert.Contains(t, sent, withCompany)
		assert.NotContains(t, sent, bare, "the recipient whose template fails is not sent")
		var failed int
		require.NoError(t, e.db.QueryRow(`SELECT count(*) FROM email_queue WHERE source_id = $1`, broadcastID).Scan(&failed))
		assert.Zero(t, failed, "nothing is left queued")
	})

	// A transactional send with a deadline, through a provider that answers in 700 ms, whose
	// read of companies waits on a lock: the read stops at a quarter of the time left, the
	// email leaves with the subject "Our company news" (a string literal the detector counts as
	// a mention, so the read is attempted for nothing), and a replay with the same external_id
	// during the blocked read sends nothing.
	t.Run("a read blocked by a lock stops at its budget and the send goes on", func(t *testing.T) {
		e := e.on(t)
		smtp := newSlowSMTPServer(t, 700*time.Millisecond)
		integration, err := factory.SetupWorkspaceWithSMTPProvider(e.ws, testutil.WithIntegrationEmailProvider(domain.EmailProvider{
			Kind:               domain.EmailProviderKindSMTP,
			Senders:            []domain.EmailSender{domain.NewEmailSender("noreply@notifuse.test", "Slow")},
			SMTP:               &domain.SMTPSettings{Host: "127.0.0.1", Port: smtp.port(), UseTLS: false},
			RateLimitPerMinute: 2000,
		}))
		require.NoError(t, err)
		t.Cleanup(func() {
			_, err := factory.SetupWorkspaceWithSMTPProvider(e.ws, mailpitAtFullRate())
			require.NoError(t, err)
		})
		_ = integration

		tm := template(t, testutil.WithTemplateSubject(`{{ "Our company" }} news`))
		email, _ := contactWithCompanies(t, "fb-lock")
		notification, err := factory.CreateTransactionalNotification(e.ws, testutil.WithTransactionalNotificationChannels(
			domain.ChannelTemplates{domain.TransactionalChannelEmail: domain.ChannelTemplate{TemplateID: tm.ID, Settings: map[string]any{}}}))
		require.NoError(t, err)
		svc := e.suite.ServerManager.GetApp().GetTransactionalNotificationService()
		externalID := "ext-" + uuid.NewString()
		send := func(ctx context.Context) (domain.TransactionalSendResult, error) {
			return svc.SendNotificationWithResult(context.WithValue(ctx, domain.SystemCallKey, true), e.ws, domain.TransactionalNotificationSendParams{
				ID: notification.ID, ExternalID: &externalID, Contact: &domain.Contact{Email: email},
				Channels: []domain.TransactionalChannel{domain.TransactionalChannelEmail},
			})
		}

		release := e.lockContactCompanies()
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		start := time.Now()
		type outcome struct {
			res domain.TransactionalSendResult
			err error
			at  time.Duration
		}
		results := make(chan outcome, 2)
		go func() { res, err := send(ctx); results <- outcome{res, err, time.Since(start)} }()
		require.Eventually(t, func() bool { return e.companiesReadWaiters() == 1 }, 2*time.Second, 10*time.Millisecond, "the read waits on the lock")
		go func() { res, err := send(ctx); results <- outcome{res, err, time.Since(start)} }()
		require.Eventually(t, func() bool { return e.companiesReadWaiters() == 2 }, time.Second, 10*time.Millisecond, "both reads wait on the lock")
		first, second := <-results, <-results
		release()

		require.NoError(t, first.err)
		require.NoError(t, second.err)
		assert.NotEqual(t, first.res.Deduplicated, second.res.Deduplicated, "one send sends, the other finds the key taken")
		assert.Equal(t, first.res.MessageID, second.res.MessageID)
		sender := first
		if sender.res.Deduplicated {
			sender = second
		}
		require.Len(t, smtp.messagesTo(email), 1, "a single email")
		assert.Contains(t, smtp.messagesTo(email)[0], "Our company news")
		assert.Equal(t, 1, e.count(`SELECT count(*) FROM message_history WHERE contact_email = $1`, email))
		warnings := e.companiesWarnings()
		require.NotEmpty(t, warnings, "the fallback is logged")
		budget, _ := warnings[len(warnings)-1].fields["budget_ms"].(int64)
		assert.Positive(t, budget)
		assert.LessOrEqual(t, budget, int64(1000), "the read had a quarter of the 4 s left")

		// With a quarter of what was left (under 1 s) and not 2 s, the send that went out,
		// provider included, ended well before the 4 s deadline.
		assert.Less(t, sender.at, 2500*time.Millisecond)
	})

	t.Run("a read skipped near the deadline renders with the template's default", func(t *testing.T) {
		e := e.on(t)
		tm := template(t, testutil.WithTemplateSubject("Hi {{ contact.company.name | default: 'your team' }}"))
		email, _ := contactWithCompanies(t, "fb-skip")
		notification, err := factory.CreateTransactionalNotification(e.ws, testutil.WithTransactionalNotificationChannels(
			domain.ChannelTemplates{domain.TransactionalChannelEmail: domain.ChannelTemplate{TemplateID: tm.ID, Settings: map[string]any{}}}))
		require.NoError(t, err)
		svc := e.suite.ServerManager.GetApp().GetTransactionalNotificationService()
		reached := false
		reads.setWait(func(ctx context.Context, deadline time.Time) {
			reached = true
			waitUntil(ctx, deadline.Add(-300*time.Millisecond))
		})
		defer reads.setWait(nil)
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		warnings := len(e.companiesWarnings())
		_, err = svc.SendNotification(context.WithValue(ctx, domain.SystemCallKey, true), e.ws, domain.TransactionalNotificationSendParams{
			ID: notification.ID, Contact: &domain.Contact{Email: email}, Channels: []domain.TransactionalChannel{domain.TransactionalChannelEmail},
		})
		require.NoError(t, err)
		assert.True(t, reached)
		msg, err := testutil.WaitForMailpitMessageByRecipient(t, email, 20*time.Second)
		require.NoError(t, err)
		assert.Equal(t, "Hi your team", msg.Subject)
		assert.Len(t, e.companiesWarnings(), warnings+1)
	})
}

// Companies sent in an email are part of its message data: they are read with the message
// history permission, like the contact's own fields.
func TestTemplateCompaniesMessageHistoryRoles(t *testing.T) {
	e := newCompanyTemplatesEnv(t, schedulerModes()[1], true)
	factory := e.suite.DataFactory
	tm, err := factory.CreateTemplate(e.ws, testutil.WithTemplateSubject("{{ contact.company.name }}"))
	require.NoError(t, err)
	email := e.newEmail("roles")
	e.giveCompanies(e.newContact(email))
	e.mustSendTransactional(tm.ID, email, nil)
	require.Eventually(t, func() bool {
		return e.count(`SELECT count(*) FROM message_history WHERE contact_email = $1`, email) == 1
	}, 10*time.Second, 100*time.Millisecond)

	member := func(t *testing.T, workspaceID string, perms domain.UserPermissions) *testutil.APIClient {
		t.Helper()
		user, err := factory.CreateUser()
		require.NoError(t, err)
		require.NoError(t, factory.AddUserToWorkspaceWithPermissions(user.ID, workspaceID, "member", perms))
		client := testutil.NewAPIClient(e.serverURL)
		require.NoError(t, client.Login(user.Email, "password"))
		return client
	}
	filter := map[string]string{"contact_email": email}

	t.Run("message history without contacts reads the company", func(t *testing.T) {
		e := e.on(t)
		perms := domain.NewFullPermissions()
		perms[domain.PermissionResourceContacts] = domain.ResourcePermissions{}
		code, data := e.messageData(member(t, e.ws, perms), filter)
		require.Equal(t, http.StatusOK, code)
		assert.Equal(t, "Acme", sentCompanyName(data[email]))
	})

	t.Run("contacts without message history reads no history", func(t *testing.T) {
		e := e.on(t)
		perms := domain.NewFullPermissions()
		perms[domain.PermissionResourceMessageHistory] = domain.ResourcePermissions{}
		code, _ := e.messageData(member(t, e.ws, perms), filter)
		assert.Equal(t, http.StatusForbidden, code)
	})

	t.Run("a member of another workspace reads nothing here", func(t *testing.T) {
		e := e.on(t)
		other, err := factory.CreateWorkspace()
		require.NoError(t, err)
		code, _ := e.messageData(member(t, other.ID, domain.NewFullPermissions()), filter)
		assert.Contains(t, []int{http.StatusForbidden, http.StatusUnauthorized}, code)
	})
}

// Contacts linked to more companies than templates show, with full fields in 4-byte
// characters, stay within 16 KB of companies in the queue payload
// and in the message history.
func TestTemplateCompaniesPayloadSize(t *testing.T) {
	e := newCompanyTemplatesEnv(t, schedulerModes()[1], true)
	tm, err := e.suite.DataFactory.CreateTemplate(e.ws, testutil.WithTemplateSubject("{{ contact.company.name }}"))
	require.NoError(t, err)

	full := func(n int) string { return strings.Repeat("\U0001F600", n) }
	giveTwelve := func(contactID string) {
		for i := 0; i < domain.MaxTemplateCompanies+2; i++ {
			id := "co" + shortuuid.New()[:12]
			cols := []string{"id", "external_id", "name", "industry", "employee_count", "annual_revenue", "phone", "address_line_1", "address_line_2", "postcode", "city", "state", "country"}
			vals := []any{id, id + full(240), full(255), full(100), 123456, 9876543.21, full(50), full(255), full(255), full(20), full(100), full(100), full(100)}
			for k := 1; k <= 5; k++ {
				cols = append(cols, fmt.Sprintf("custom_string_%d", k), fmt.Sprintf("custom_number_%d", k), fmt.Sprintf("custom_datetime_%d", k))
				vals = append(vals, full(255), 1234.5678, time.Date(2026, 1, k, 0, 0, 0, 0, time.UTC))
			}
			ph := make([]string, len(vals))
			for k := range vals {
				ph[k] = fmt.Sprintf("$%d", k+1)
			}
			e.exec(`INSERT INTO companies (`+strings.Join(cols, ", ")+`) VALUES (`+strings.Join(ph, ", ")+`)`, vals...)
			e.exec(`INSERT INTO company_domains (domain, company_id, is_primary) VALUES ($1, $2, true)`, strings.ToLower(id)+"-"+strings.Repeat("d", 200)+".test", id)
			e.exec(`INSERT INTO contact_companies (contact_id, company_id, is_primary, role, source, created_at) VALUES ($1::uuid, $2, $3, $4, 'api', now() + $5 * interval '1 second')`,
				contactID, id, i == 0, full(100), i)
		}
	}

	// The queue rows are sent and deleted as they come: a trigger keeps each payload as written.
	e.exec(`CREATE TABLE payloads_seen (contact_email TEXT NOT NULL, payload JSONB NOT NULL)`)
	e.exec(`CREATE FUNCTION keep_payload() RETURNS trigger AS $$
		BEGIN INSERT INTO payloads_seen VALUES (NEW.contact_email, NEW.payload); RETURN NEW; END; $$ LANGUAGE plpgsql`)
	e.exec(`CREATE TRIGGER keep_payload AFTER INSERT ON email_queue FOR EACH ROW EXECUTE FUNCTION keep_payload()`)

	// A full page: one contact without companies, then contacts with two companies more than
	// templates show, all with full fields.
	const page = 50
	var emails []string
	for i := 0; i < page; i++ {
		email := fmt.Sprintf("size-%02d-%s@example.com", i, uuid.NewString()[:8])
		id := e.newContact(email)
		if i > 0 {
			giveTwelve(id)
		}
		emails = append(emails, email)
	}
	bare := emails[0]
	broadcastID := e.sendBroadcast([]testutil.BroadcastOption{testutil.WithBroadcastTemplateID(tm.ID)}, emails...)
	e.waitBroadcastProcessed(broadcastID, 60*time.Second)

	companiesBytes := func(templateData map[string]any) int {
		contact, _ := templateData["contact"].(map[string]any)
		raw, err := json.Marshal(map[string]any{"company": contact["company"], "companies": contact["companies"]})
		require.NoError(t, err)
		return len(raw)
	}

	rows, err := e.db.Query(`SELECT contact_email, payload FROM payloads_seen`)
	require.NoError(t, err)
	sizes := map[string]int{}
	total := 0
	for rows.Next() {
		var email string
		var raw []byte
		require.NoError(t, rows.Scan(&email, &raw))
		var payload domain.EmailQueuePayload
		require.NoError(t, json.Unmarshal(raw, &payload))
		require.NotContains(t, sizes, email)
		sizes[email] = len(raw)
		total += len(raw)
		if email != bare {
			assert.LessOrEqual(t, companiesBytes(payload.TemplateData), domain.MaxTemplateCompaniesBytes, email)
			assert.NotEmpty(t, sentCompanyName(payload.TemplateData))
		}
	}
	require.NoError(t, rows.Err())
	_ = rows.Close()
	require.Len(t, sizes, page)
	for _, email := range emails[1:] {
		assert.LessOrEqual(t, sizes[email]-sizes[bare], domain.MaxTemplateCompaniesBytes+64, email)
	}
	t.Logf("a page of %d recipients with %d full companies each: %d bytes of queue payload (%d bytes without companies)",
		page, domain.MaxTemplateCompanies+2, total, sizes[bare]*page)

	var data map[string]map[string]any
	require.Eventually(t, func() bool {
		_, data = e.messageData(e.client, map[string]string{"broadcast_id": broadcastID})
		return len(data) == page
	}, 60*time.Second, 300*time.Millisecond)
	for _, email := range emails[1:] {
		assert.LessOrEqual(t, companiesBytes(data[email]), domain.MaxTemplateCompaniesBytes, email)
		assert.NotEmpty(t, sentCompanyName(data[email]), email)
	}
}

// scheduleBroadcastWithRuntime sends a broadcast of the template to emails, with its task's
// maximum runtime set to seconds before the task is due: the broadcast is scheduled an hour
// ahead, then its task gets the runtime and becomes due, in one statement.
func (e *companyTemplatesEnv) scheduleBroadcastWithRuntime(templateID string, seconds int, emails ...string) string {
	e.t.Helper()
	at := time.Now().UTC().Add(time.Hour)
	broadcastID := e.sendBroadcastAt(&at, []testutil.BroadcastOption{testutil.WithBroadcastTemplateID(templateID)}, emails...)
	res, err := e.suite.DBManager.GetDB().Exec(`UPDATE tasks SET max_runtime = $1, next_run_after = NOW()
		WHERE workspace_id = $2 AND broadcast_id = $3 AND status = 'pending' AND next_run_after > NOW()`, seconds, e.ws, broadcastID)
	require.NoError(e.t, err)
	n, err := res.RowsAffected()
	require.NoError(e.t, err)
	require.Equal(e.t, int64(1), n, "the runtime is set before the task is due")
	return broadcastID
}

// assertEachSentOnce checks that the broadcast is processed and every recipient got exactly
// one message, and returns the company each message showed.
func (e *companyTemplatesEnv) assertEachSentOnce(broadcastID string, emails []string) map[string]string {
	e.t.Helper()
	e.waitBroadcastProcessed(broadcastID, 90*time.Second)
	var data map[string]map[string]any
	require.Eventually(e.t, func() bool {
		_, data = e.messageData(e.client, map[string]string{"broadcast_id": broadcastID})
		return len(data) >= len(emails)
	}, 60*time.Second, 300*time.Millisecond)
	require.Len(e.t, data, len(emails), "no recipient skipped, none sent twice")
	shown := map[string]string{}
	for _, email := range emails {
		require.Contains(e.t, data, email)
		shown[email] = sentCompanyName(data[email])
	}
	return shown
}

// A broadcast page that cannot read the companies in time, or whose read fails, is sent
// without them, counted and logged; the broadcast's cursor neither skips nor repeats anyone.
func TestTemplateCompaniesNearDeadlineSendsWithoutCompany(t *testing.T) {
	for _, mode := range schedulerModes() {
		t.Run(mode.name, func(t *testing.T) {
			e := newCompanyTemplatesEnv(t, mode, true)
			reads := watchCompanyReads(t)
			template, err := e.suite.DataFactory.CreateTemplate(e.ws,
				testutil.WithTemplateSubject("Hi {{ contact.company.name | default: 'your team' }}"))
			require.NoError(t, err)
			recipients := func(e *companyTemplatesEnv, n int, prefix string) (emails, ids []string) {
				for i := 0; i < n; i++ {
					email := e.newEmail(prefix)
					emails = append(emails, email)
					ids = append(ids, e.newContact(email))
				}
				return emails, ids
			}

			t.Run("a page brought under the budget's floor reads nothing", func(t *testing.T) {
				e := e.on(t)
				emails, ids := recipients(e, 3, "nd-skip")
				for _, id := range ids {
					e.giveCompanies(id)
				}
				var reached sync.Once
				reachedAt := make(chan time.Time, 1)
				reads.setWait(func(ctx context.Context, deadline time.Time) {
					reached.Do(func() { reachedAt <- deadline })
					waitUntil(ctx, deadline.Add(-300*time.Millisecond))
				})
				defer reads.setWait(nil)
				warnings := len(e.companiesWarnings())

				broadcastID := e.scheduleBroadcastWithRuntime(template.ID, 5, emails...)
				shown := e.assertEachSentOnce(broadcastID, emails)
				select {
				case <-reachedAt:
				default:
					t.Fatal("the hook was never reached")
				}
				for _, email := range emails {
					assert.Empty(t, shown[email], "%s is sent without companies", email)
				}
				assert.Contains(t, e.batchFallbacks(broadcastID), 3)
				require.Greater(t, len(e.companiesWarnings()), warnings)
				assert.Contains(t, e.companiesWarnings()[warnings].msg, "too little time left")
			})

			// One value the read cannot convert fails the page's whole read: the page goes
			// without companies, the next page reads its own.
			for _, bad := range []struct {
				name, column, value string
			}{
				{"a query error", "annual_revenue", "1e400"},
				{"a scan error", "custom_datetime_1", "infinity"},
			} {
				t.Run(bad.name+" sends its page without companies", func(t *testing.T) {
					e := e.on(t)
					shared := "co" + shortuuid.New()[:12]
					e.exec(`INSERT INTO companies (id, name) VALUES ($1, 'Shared')`, shared)
					emails, ids := recipients(e, 55, "nd-bad")
					first := 0
					for i := range ids {
						if ids[i] < ids[first] {
							first = i
						}
					}
					broken := "co" + shortuuid.New()[:12]
					e.exec(`INSERT INTO companies (id, name, `+bad.column+`) VALUES ($1, 'Broken', $2)`, broken, bad.value)
					for i, id := range ids {
						primary := shared
						if i == first {
							primary = broken
						}
						e.exec(`INSERT INTO contact_companies (contact_id, company_id, is_primary, source) VALUES ($1::uuid, $2, true, 'api')`, id, primary)
					}
					warnings := len(e.companiesWarnings())

					broadcastID := e.sendBroadcast([]testutil.BroadcastOption{testutil.WithBroadcastTemplateID(template.ID)}, emails...)
					shown := e.assertEachSentOnce(broadcastID, emails)
					firstPage := map[string]bool{}
					sorted := append([]string(nil), ids...)
					sort.Strings(sorted)
					for _, id := range sorted[:50] {
						firstPage[id] = true
					}
					for i, email := range emails {
						if firstPage[ids[i]] {
							assert.Empty(t, shown[email], "%s is in the failed page", email)
						} else {
							assert.Equal(t, "Shared", shown[email], "%s is in the next page", email)
						}
					}
					assert.Equal(t, []int{50, 0}, e.batchFallbacks(broadcastID))
					require.Len(t, e.companiesWarnings(), warnings+1)
					assert.NotEmpty(t, e.companiesWarnings()[warnings].fields["error"])

					// On a company that is not the primary, the value is not projected: nothing fails.
					emails, ids = recipients(e, 2, "nd-bad-other")
					other := "co" + shortuuid.New()[:12]
					e.exec(`INSERT INTO companies (id, name, `+bad.column+`) VALUES ($1, 'Other', $2)`, other, bad.value)
					for _, id := range ids {
						e.exec(`INSERT INTO contact_companies (contact_id, company_id, is_primary, source) VALUES ($1::uuid, $2, true, 'api')`, id, shared)
						e.exec(`INSERT INTO contact_companies (contact_id, company_id, is_primary, source) VALUES ($1::uuid, $2, false, 'api')`, id, other)
					}
					broadcastID = e.sendBroadcast([]testutil.BroadcastOption{testutil.WithBroadcastTemplateID(template.ID)}, emails...)
					shown = e.assertEachSentOnce(broadcastID, emails)
					for _, email := range emails {
						assert.Equal(t, "Shared", shown[email])
					}
					assert.Equal(t, []int{0}, e.batchFallbacks(broadcastID))
				})
			}

			t.Run("a read that waits on a lock stops at its budget and the page is sent before the deadline", func(t *testing.T) {
				e := e.on(t)
				emails, ids := recipients(e, 3, "nd-lock")
				for _, id := range ids {
					e.giveCompanies(id)
				}
				var once sync.Once
				deadlineSeen := make(chan time.Time, 1)
				locked := make(chan func(), 1)
				reads.setWait(func(ctx context.Context, deadline time.Time) {
					waitUntil(ctx, deadline.Add(-1500*time.Millisecond))
					once.Do(func() {
						locked <- e.lockContactCompanies()
						deadlineSeen <- deadline
					})
				})
				defer reads.setWait(nil)
				warnings := len(e.companiesWarnings())

				broadcastID := e.scheduleBroadcastWithRuntime(template.ID, 7, emails...)
				var release func()
				select {
				case release = <-locked:
				case <-time.After(30 * time.Second):
					t.Fatal("the hook was never reached")
				}
				deadline := <-deadlineSeen
				require.Eventually(t, func() bool { return e.companiesReadWaiters() == 1 }, 2*time.Second, 10*time.Millisecond,
					"the read of the companies waits on the lock")
				require.Eventually(t, func() bool { return len(e.batchFallbacks(broadcastID)) > 0 }, 10*time.Second, 20*time.Millisecond,
					"the page is queued while the lock is held")
				release()

				enqueued := e.log.matching(func(entry timedLogEntry) bool {
					return entry.msg == "Batch enqueued successfully" && entry.fields["broadcast_id"] == broadcastID
				})
				require.NotEmpty(t, enqueued)
				assert.True(t, enqueued[0].at.Before(deadline), "queued %s before the deadline", deadline.Sub(enqueued[0].at))
				assert.Equal(t, 3, e.batchFallbacks(broadcastID)[0])
				shown := e.assertEachSentOnce(broadcastID, emails)
				for _, email := range emails {
					assert.Empty(t, shown[email])
				}
				require.Greater(t, len(e.companiesWarnings()), warnings)
				assert.NotEmpty(t, e.companiesWarnings()[warnings].fields["error"])
			})
		})
	}
}
