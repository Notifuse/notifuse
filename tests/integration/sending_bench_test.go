//go:build integration

package integration

import (
	"bufio"
	"context"
	"database/sql"
	"fmt"
	"maps"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/database/schema"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/repository"
	"github.com/Notifuse/notifuse/internal/service"
	"github.com/Notifuse/notifuse/internal/service/broadcast"
	"github.com/Notifuse/notifuse/internal/service/sending"
	"github.com/Notifuse/notifuse/pkg/logger"
	"github.com/Notifuse/notifuse/tests/testutil"
)

const (
	sendingSecret      = "secret-of-the-installation"
	sendingWorkspaceID = "sendingws"
	// raceTimeout bounds every wait of these tests: a step that never comes fails the test.
	raceTimeout = 20 * time.Second
)

// relayMessage is an email a fake relay took.
type relayMessage struct {
	Recipients []string
	Data       string
}

// sendingRelay is an SMTP relay that keeps the emails it takes. answer, when it is set, gives
// the reply to a message, and can wait or refuse: "" closes the connection without a reply,
// although the message is kept.
type sendingRelay struct {
	port int

	mu     sync.Mutex
	answer func(message relayMessage) string
	// mailFrom and rcptTo give the replies to these two commands.
	mailFrom func() string
	rcptTo   func() string
	messages []relayMessage
	// maxOpen is how many connections it takes at the same time, 0 being any number. It counts those
	// that are open, the most it saw, and those it turned away.
	maxOpen, open, peak, turnedAway int
}

func newSendingRelay(t *testing.T) *sendingRelay {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	relay := &sendingRelay{port: listener.Addr().(*net.TCPAddr).Port}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go relay.serve(conn)
		}
	}()
	return relay
}

func (r *sendingRelay) onMessage(answer func(relayMessage) string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.answer = answer
}

// onMailFrom sets the reply to MAIL FROM, before any message is given.
func (r *sendingRelay) onMailFrom(reply func() string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.mailFrom = reply
}

// onRecipient sets the reply to RCPT TO.
func (r *sendingRelay) onRecipient(reply func() string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rcptTo = reply
}

// limitConnections has the relay refuse the connections over a number, as Postfix does.
func (r *sendingRelay) limitConnections(number int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.maxOpen = number
}

// connections returns the most connections it had at the same time, and how many it turned away.
func (r *sendingRelay) connections() (peak, turnedAway int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.peak, r.turnedAway
}

// enter counts a connection, and reports whether the relay takes it.
func (r *sendingRelay) enter() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.maxOpen > 0 && r.open >= r.maxOpen {
		r.turnedAway++
		return false
	}
	r.open++
	r.peak = max(r.peak, r.open)
	return true
}

func (r *sendingRelay) leave() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.open--
}

func (r *sendingRelay) received() []relayMessage {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.messages)
}

func (r *sendingRelay) serve(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	write := func(reply string) { _, _ = conn.Write([]byte(reply + "\r\n")) }
	if !r.enter() {
		write("421 4.7.0 relay Error: too many connections from 127.0.0.1")
		return
	}
	defer r.leave()
	write("220 ready")
	reader := bufio.NewReader(conn)
	var message relayMessage
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "EHLO"):
			write("250 relay")
		case strings.HasPrefix(line, "MAIL FROM"):
			r.mu.Lock()
			reply := r.mailFrom
			r.mu.Unlock()
			message = relayMessage{}
			if reply != nil {
				write(reply())
			} else {
				write("250 ok")
			}
		case strings.HasPrefix(line, "RCPT TO:"):
			message.Recipients = append(message.Recipients, strings.Trim(strings.TrimPrefix(line, "RCPT TO:"), "<>"))
			r.mu.Lock()
			reply := r.rcptTo
			r.mu.Unlock()
			if reply != nil {
				write(reply())
			} else {
				write("250 ok")
			}
		case line == "DATA":
			write("354 go ahead")
			var data strings.Builder
			for {
				part, err := reader.ReadString('\n')
				if err != nil {
					return
				}
				if part == ".\r\n" {
					break
				}
				data.WriteString(part)
			}
			message.Data = data.String()
			r.mu.Lock()
			r.messages = append(r.messages, message)
			answer := r.answer
			r.mu.Unlock()
			reply := "250 queued"
			if answer != nil {
				reply = answer(message)
			}
			if reply == "" {
				return
			}
			write(reply)
		case line == "QUIT":
			write("221 bye")
			return
		default:
			write("250 ok")
		}
	}
}

// sendingWorkspaces is the workspace repository of these tests. A test can change a workspace,
// and each one has a pool as small as in production.
type sendingWorkspaces struct {
	domain.WorkspaceRepository

	mu         sync.Mutex
	workspaces map[string]domain.Workspace
	pools      map[string]*sql.DB
}

var _ domain.WorkspaceRepository = (*sendingWorkspaces)(nil)

func (w *sendingWorkspaces) GetByID(_ context.Context, id string) (*domain.Workspace, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	workspace, ok := w.workspaces[id]
	if !ok {
		return nil, fmt.Errorf("unknown workspace %s", id)
	}
	workspace.Integrations = slices.Clone(workspace.Integrations)
	return &workspace, nil
}

func (w *sendingWorkspaces) List(ctx context.Context) ([]*domain.Workspace, error) {
	w.mu.Lock()
	ids := slices.Sorted(maps.Keys(w.workspaces))
	w.mu.Unlock()
	workspaces := make([]*domain.Workspace, 0, len(ids))
	for _, id := range ids {
		workspace, err := w.GetByID(ctx, id)
		if err != nil {
			return nil, err
		}
		workspaces = append(workspaces, workspace)
	}
	return workspaces, nil
}

func (w *sendingWorkspaces) GetUserWorkspace(_ context.Context, userID, id string) (*domain.UserWorkspace, error) {
	return &domain.UserWorkspace{UserID: userID, WorkspaceID: id, Role: "owner"}, nil
}

func (w *sendingWorkspaces) GetConnection(_ context.Context, id string) (*sql.DB, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.pools[id], nil
}

func (w *sendingWorkspaces) GetWorkspaceDKIMKeys(_ context.Context, id string) ([]domain.DKIMKey, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.workspaces[id].Settings.DKIMKeys, nil
}

// sendingBench is the sending engine on a real workspace database, with a relay for each role.
type sendingBench struct {
	t  *testing.T
	id string
	// db is a pool of the test: the engine has its own.
	db            *sql.DB
	system        *sql.DB
	workspaces    *sendingWorkspaces
	transactional *sendingRelay
	marketing     *sendingRelay
	repo          *repository.SendingRepository
	index         *repository.WorkspaceWorkRepository
	builder       *service.SendingEmailBuilder
	templates     domain.TemplateRepository
	admission     *sending.Admission
	attempts      *sending.Attempts
	broadcasts    *sending.Broadcasts
	control       *sending.BroadcastControl
	owners        sending.Owners
	log           logger.Logger
}

// silentOwners are owners nobody has to write to.
type silentOwners struct{}

func (silentOwners) ChainDown(context.Context, string, domain.SendRole) error { return nil }

func smtpIntegration(id string, relay *sendingRelay) domain.Integration {
	return domain.Integration{ID: id, Name: id, Type: domain.IntegrationTypeEmail, EmailProvider: domain.EmailProvider{
		Kind: domain.EmailProviderKindSMTP, RateLimitPerMinute: 60_000, SMTP: &domain.SMTPSettings{Host: "127.0.0.1", Port: relay.port},
		Senders: []domain.EmailSender{{ID: "main", Email: "hello@acme.test", Name: "Acme", IsDefault: true}},
	}}
}

func newSendingBench(t *testing.T) *sendingBench {
	t.Helper()
	testutil.SkipIfShort(t)
	system := newMigrationSystem(t, openAdmin(t, testDatabaseConfig()))
	require.NoError(t, runInOneTransaction(t, system.db, schema.SendingSystemStatements()))

	b := &sendingBench{
		t: t, system: system.db, log: logger.NewLoggerWithLevel("disabled"), owners: silentOwners{},
		workspaces: &sendingWorkspaces{workspaces: map[string]domain.Workspace{}, pools: map[string]*sql.DB{}},
	}
	b.repo = repository.NewSendingRepository(b.workspaces)
	b.index = repository.NewWorkspaceWorkRepository(system.db)
	b.templates = repository.NewTemplateRepository(b.workspaces)
	emails := service.NewEmailService(b.log, nil, sendingSecret, false, b.workspaces, b.templates,
		service.NewTemplateService(b.templates, b.workspaces, nil, b.log, "https://api.acme.test", nil), http.DefaultClient, "https://api.acme.test", "https://api.acme.test",
		repository.NewTemplateCompanyRepository(b.workspaces))
	emails.SetDKIMKeyStore(service.NewDKIMKeyStore(b.workspaces, sendingSecret))
	b.builder = service.NewSendingEmailBuilder(emails, b.templates, repository.NewListRepository(b.workspaces), repository.NewBroadcastRepository(b.workspaces), b.repo,
		broadcast.NewUnsafeDataFeedFetcher(b.log))
	b.broadcasts = sending.NewBroadcasts(b.repo, b.workspaces, b.log, sending.BroadcastConfig{})
	b.control = sending.NewBroadcastControl(b.repo, b.workspaces, b.templates, broadcast.NewUnsafeDataFeedFetcher(b.log), b.index, b.log)
	b.attempts = sending.NewAttempts(b.repo, b.builder, b.builder, b.workspaces, b.log, sendingSecret)
	b.admission = b.newAdmission(b.builder, b.index, false)

	t.Cleanup(func() {
		repository.SetSendingHooks(nil)
		sending.SetAttemptHooks(nil)
	})
	return b.addWorkspace(sendingWorkspaceID)
}

// addWorkspace returns the bench of another workspace, served by the same servers.
func (b *sendingBench) addWorkspace(id string) *sendingBench {
	b.t.Helper()
	return b.serve(id, newWorkspaceDatabase(b.t))
}

// serve adds a workspace whose database exists already.
func (b *sendingBench) serve(id string, db *sql.DB) *sendingBench {
	b.t.Helper()
	added := *b
	added.id, added.db = id, db
	added.transactional, added.marketing = newSendingRelay(b.t), newSendingRelay(b.t)
	pool := openDatabase(b.t, testDatabaseConfig(), queryString(b.t, added.db, `SELECT current_database()`))
	pool.SetMaxOpenConns(3)

	b.workspaces.mu.Lock()
	b.workspaces.pools[id] = pool
	b.workspaces.workspaces[id] = domain.Workspace{
		ID: id, Name: "Sending",
		Settings: domain.WorkspaceSettings{
			SecretKey: "secret-of-the-workspace", WebsiteURL: "https://acme.test", DefaultLanguage: "en",
			EmailTrackingEnabled: true, EmailTracking: domain.DefaultEmailTrackingSettings(),
			TransactionalEmailProviderID: "tx", MarketingEmailProviderID: "mkt",
		},
		Integrations: domain.Integrations{smtpIntegration("tx", added.transactional), smtpIntegration("mkt", added.marketing)},
	}
	b.workspaces.mu.Unlock()
	mustExec(b.t, b.system, `INSERT INTO workspaces (id, name, created_at, updated_at) VALUES ($1, $1, now(), now())`, id)
	return &added
}

// change edits the settings of the workspace.
func (b *sendingBench) change(edit func(*domain.Workspace)) {
	b.workspaces.mu.Lock()
	defer b.workspaces.mu.Unlock()
	workspace := b.workspaces.workspaces[b.id]
	workspace.Integrations = slices.Clone(workspace.Integrations)
	edit(&workspace)
	b.workspaces.workspaces[b.id] = workspace
}

// withConnections sets how many emails go to each relay at the same time.
func (b *sendingBench) withConnections(number int) {
	b.change(func(w *domain.Workspace) {
		w.Integrations = slices.Clone(w.Integrations)
		for i := range w.Integrations {
			settings := *w.Integrations[i].EmailProvider.SMTP
			settings.MaxConnections = number
			w.Integrations[i].EmailProvider.SMTP = &settings
		}
	})
}

func (b *sendingBench) newAdmission(builder sending.Builder, hints sending.Hints, demo bool) *sending.Admission {
	return sending.NewAdmission(b.repo, builder, b.workspaces, repository.NewTransactionalNotificationRepository(b.workspaces), hints, b.log,
		sending.AdmissionConfig{SecretKey: sendingSecret, DemoMode: demo})
}

// newServer returns the loop of one server, not started.
func (b *sendingBench) newServer(config sending.WorkerConfig) *sending.Worker {
	if config.PollInterval == 0 {
		config.PollInterval = 50 * time.Millisecond
	}
	return sending.NewWorker(b.repo, b.index, b.attempts, b.broadcasts, sending.NewSweep(b.repo), sending.NewEffects(b.repo, b.owners, b.log),
		sending.NewChainAlerts(b.repo, b.workspaces), sending.NewMaintenance(b.repo, b.log, sending.MaintenanceConfig{}), b.workspaces, b.log, config)
}

// start runs the loop of one server until the test ends.
func (b *sendingBench) start(config sending.WorkerConfig) *sending.Worker {
	b.t.Helper()
	worker := b.newServer(config)
	require.NoError(b.t, worker.Start(context.Background()))
	b.t.Cleanup(worker.Stop)
	return worker
}

// relaunch asks for the emails of a broadcast that did not leave.
func (b *sendingBench) relaunch(broadcastID string) error {
	_, err := b.control.Relaunch(context.Background(), b.id, broadcastID)
	return err
}

// relaunched relaunches a broadcast, and returns how many emails its user is told about.
func (b *sendingBench) relaunched(broadcastID string) int {
	b.t.Helper()
	count, err := b.control.Relaunch(context.Background(), b.id, broadcastID)
	require.NoError(b.t, err)
	return count
}

// waiting returns the emails of a broadcast that wait, as its page shows them.
func (b *sendingBench) waiting(broadcastID string) domain.BroadcastQueueCounts {
	b.t.Helper()
	counts, err := repository.NewMessageHistoryRepository(b.workspaces).GetBroadcastQueueCounts(context.Background(), b.id, broadcastID)
	require.NoError(b.t, err)
	return *counts
}

func (b *sendingBench) addTemplate(id string, category domain.TemplateCategory, body string) {
	b.t.Helper()
	source := `<mjml><mj-body><mj-section><mj-column><mj-text>` + body + `</mj-text></mj-column></mj-section></mj-body></mjml>`
	require.NoError(b.t, b.templates.CreateTemplate(context.Background(), b.id, &domain.Template{
		ID: id, Name: id, Version: 1, Channel: "email", Category: string(category),
		Email: &domain.EmailTemplate{EditorMode: domain.EditorModeCode, MjmlSource: &source, Subject: "Order {{ order }} for {{ contact.first_name }}", SenderID: "main"},
	}))
}

// addNotification adds a notification, with a template of its own.
func (b *sendingBench) addNotification(id string) {
	b.t.Helper()
	b.addTemplate(id, domain.TemplateCategoryTransactional, `Hello {{ contact.first_name }}, order {{ order }}`)
	mustExec(b.t, b.db, `INSERT INTO transactional_notifications (id, name, description, channels) VALUES ($1::text, $1::text, '', jsonb_build_object('email', jsonb_build_object('template_id', $1::text)))`, id)
}

func (b *sendingBench) addContact(email, firstName string) *domain.Contact {
	b.t.Helper()
	id := queryString(b.t, b.db, `INSERT INTO contacts (email, first_name) VALUES ($1, $2) RETURNING id`, email, firstName)
	return &domain.Contact{ID: id, Email: email, FirstName: &domain.NullableString{String: firstName}}
}

// order is an email asked for through the API.
func order(email, key string) domain.DirectSend {
	send := domain.DirectSend{
		WorkspaceID: sendingWorkspaceID, Source: domain.SendSourceTransactional, NotificationID: "order", CanWriteContacts: true,
		Contact: &domain.Contact{Email: email}, Data: domain.MapOfAny{"order": "42"},
	}
	if key != "" {
		send.ExternalID = &key
	}
	return send
}

func (b *sendingBench) send(send domain.DirectSend) string {
	b.t.Helper()
	send.WorkspaceID = b.id
	result, err := b.admission.Send(context.Background(), send)
	require.NoError(b.t, err)
	return result.MessageID
}

// claimFor asks for the emails of a role whose chain is one integration.
func claimFor(role domain.SendRole, integrationID string, limit int) domain.SendClaimQuery {
	return domain.SendClaimQuery{IntegrationID: integrationID, Limit: limit, CountedLimit: limit, Chains: map[domain.SendRole]domain.SendChainClaim{
		role: {Length: 1, Starts: []int{0}},
	}}
}

// grantAll lets everything leave, whatever the state of the integration.
func grantAll(due domain.SendClaimable) domain.SendClaimVerdict {
	return domain.SendClaimVerdict{State: due.State, Transactional: due.Transactional, Marketing: due.Marketing}
}

// claim takes the next request of an integration, as a server does.
func (b *sendingBench) claim(role domain.SendRole, integrationID string) domain.SendClaim {
	b.t.Helper()
	claims, err := b.repo.Claim(context.Background(), b.id, claimFor(role, integrationID, 1), grantAll)
	require.NoError(b.t, err)
	require.Len(b.t, claims, 1)
	return claims[0]
}

func (b *sendingBench) claimOrder() domain.SendClaim {
	return b.claim(domain.SendRoleTransactional, "tx")
}

// attempt claims a transactional email and runs its attempt to the end.
func (b *sendingBench) attempt() domain.SendClaim {
	b.t.Helper()
	claim := b.claimOrder()
	b.run(claim)
	return claim
}

func (b *sendingBench) run(claim domain.SendClaim) {
	b.attempts.Run(context.Background(), b.id, claim, time.Now())
}

// applyEffects does the effects that are due.
func (b *sendingBench) applyEffects() {
	b.t.Helper()
	effects := sending.NewEffects(b.repo, b.owners, b.log)
	_, err := effects.Run(context.Background(), b.id)
	require.NoError(b.t, err)
	effects.Wait()
}

func (b *sendingBench) sweep() {
	b.t.Helper()
	_, err := sending.NewSweep(b.repo).Run(context.Background(), b.id)
	require.NoError(b.t, err)
}

// makeDue ends the wait of every request.
func (b *sendingBench) makeDue() {
	mustExec(b.t, b.db, `UPDATE send_requests SET eligible_at = clock_timestamp() - INTERVAL '1 second' WHERE status IN ('queued', 'retry')`)
}

// endLease ends the lease of a request, as time would.
func (b *sendingBench) endLease(messageID string) {
	b.t.Helper()
	require.Equal(b.t, 1, queryInt(b.t, b.db, `WITH done AS (UPDATE send_requests SET lease_until = clock_timestamp() - INTERVAL '1 second'
		WHERE id = $1 AND status = 'claimed' RETURNING 1) SELECT count(*) FROM done`, messageID))
}

func (b *sendingBench) status(messageID string) string {
	b.t.Helper()
	return queryString(b.t, b.db, `SELECT status || COALESCE(':' || cause, '') FROM message_history WHERE id = $1`, messageID)
}

func (b *sendingBench) requests() int {
	b.t.Helper()
	return queryInt(b.t, b.db, `SELECT count(*) FROM send_requests`)
}

// eventually waits for a condition the loop of a server brings about.
func (b *sendingBench) eventually(what string, condition func() bool) {
	b.t.Helper()
	require.Eventually(b.t, condition, raceTimeout, 20*time.Millisecond, what)
}

// never checks for a while that a condition stays false. Unlike assert.Never, it leaves no check
// running behind it, which would meet a closed database.
func (b *sendingBench) never(what string, condition func() bool) {
	b.t.Helper()
	for end := time.Now().Add(700 * time.Millisecond); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if condition() {
			assert.Fail(b.t, "it happened: "+what)
			return
		}
	}
}

// requireConsistent checks what holds whenever no attempt is under way: an email waits if and
// only if its history says so, everything it needs is stored, and nothing else is.
func (b *sendingBench) requireConsistent() {
	b.t.Helper()
	assert.Empty(b.t, queryStrings(b.t, b.db, `SELECT id FROM message_history m WHERE status = 'pending' AND NOT EXISTS (SELECT 1 FROM send_requests q WHERE q.id = m.id)`),
		"every pending email has a request")
	assert.Empty(b.t, queryStrings(b.t, b.db, `SELECT id FROM send_requests q WHERE NOT EXISTS (SELECT 1 FROM message_history m WHERE m.id = q.id AND m.status = 'pending')`),
		"every request has a pending email")
	assert.Empty(b.t, queryStrings(b.t, b.db, `SELECT id FROM send_requests q WHERE (q.source_kind = 'broadcast') = EXISTS (SELECT 1 FROM send_request_inputs i WHERE i.request_id = q.id)`),
		"every request has its inputs, but those of the broadcasts")
	assert.Empty(b.t, queryStrings(b.t, b.db, `SELECT request_id FROM send_request_inputs i WHERE NOT EXISTS (SELECT 1 FROM message_history m WHERE m.id = i.request_id AND m.status IN ('pending', 'failed'))`),
		"the inputs go when the email can no longer be sent")
	assert.Empty(b.t, queryStrings(b.t, b.db, `SELECT id FROM message_history WHERE status = 'sent' AND (sent_at IS NULL OR cause IS NOT NULL OR failed_at IS NOT NULL)`),
		"a sent email has no failure")
}

// barrier stops a goroutine at a step, until the test lets it go on. The test knows that the
// step was reached.
type barrier struct {
	t       *testing.T
	what    string
	reached chan struct{}
	release chan struct{}
	once    sync.Once
	freed   sync.Once
}

func newBarrier(t *testing.T, what string) *barrier {
	b := &barrier{t: t, what: what, reached: make(chan struct{}), release: make(chan struct{})}
	t.Cleanup(b.open)
	return b
}

// hold stops the first caller; the next ones go through.
func (b *barrier) hold() {
	first := false
	b.once.Do(func() { first = true })
	if first {
		close(b.reached)
		<-b.release
	}
}

func (b *barrier) hook(context.Context, string) { b.hold() }

func (b *barrier) wait() {
	b.t.Helper()
	select {
	case <-b.reached:
	case <-time.After(raceTimeout):
		require.FailNow(b.t, "never reached: "+b.what)
	}
}

func (b *barrier) open() { b.freed.Do(func() { close(b.release) }) }

// inBackground runs fn, and returns a function that waits for its end.
func inBackground(t *testing.T, what string, fn func()) (wait func()) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	return func() {
		t.Helper()
		select {
		case <-done:
		case <-time.After(raceTimeout):
			require.FailNow(t, "never finished: "+what)
		}
	}
}

// waitForLockWaiters waits until count sessions of the workspace database wait for a lock.
func (b *sendingBench) waitForLockWaiters(count int) {
	b.t.Helper()
	b.eventually("a session waits for a lock", func() bool {
		return queryInt(b.t, b.db, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`) >= count
	})
}

// holdConclusions keeps the transactions that write an outcome open: the outcome is written, and
// its effects wait. release lets them commit.
func (b *sendingBench) holdConclusions() (release func()) {
	b.t.Helper()
	return b.holdLock(`LOCK TABLE outbox IN SHARE MODE`)
}

// holdLock runs a statement in a transaction that stays open until release.
func (b *sendingBench) holdLock(statement string, args ...interface{}) (release func()) {
	b.t.Helper()
	tx, err := b.db.Begin()
	require.NoError(b.t, err)
	b.t.Cleanup(func() { _ = tx.Rollback() })
	_, err = tx.Exec(statement, args...)
	require.NoError(b.t, err)
	return func() {
		b.t.Helper()
		require.NoError(b.t, tx.Commit())
	}
}

// pausedBuilder stops the first build: an admission is then past its first reads.
type pausedBuilder struct {
	sending.Builder
	*barrier
}

func (p pausedBuilder) Build(ctx context.Context, request sending.BuildRequest) (*sending.BuiltEmail, error) {
	p.hold()
	return p.Builder.Build(ctx, request)
}
