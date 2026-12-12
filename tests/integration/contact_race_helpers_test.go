//go:build integration
// +build integration

package integration

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/tests/testutil"
	"github.com/stretchr/testify/require"
)

// rowGate stops an actor inside one of its statements: a trigger the test installs makes
// every matching row write wait for an advisory lock the test holds. The actor stays inside
// its statement, with the locks that statement has taken, until the gate is opened.
type rowGate struct {
	t        *testing.T
	ctx      context.Context
	db       *sql.DB
	holder   *sql.Conn
	key      int32
	name     string
	table    string
	released bool
	opened   bool
}

var lastRowGateKey atomic.Int32

// holdRows closes a gate on the rows of a table. event is INSERT, UPDATE or DELETE, and when
// is the trigger's condition on OLD and NEW, written with literal values.
func holdRows(t *testing.T, ctx context.Context, db *sql.DB, table, event, when string) *rowGate {
	t.Helper()
	key := 46470000 + lastRowGateKey.Add(1)
	g := &rowGate{t: t, ctx: ctx, db: db, key: key, name: fmt.Sprintf("test_gate_%d", key), table: table}

	holder, err := db.Conn(ctx)
	require.NoError(t, err)
	g.holder = holder
	t.Cleanup(g.open)
	_, err = holder.ExecContext(ctx, `SELECT pg_advisory_lock($1)`, int64(key))
	require.NoError(t, err)

	for _, statement := range []string{
		fmt.Sprintf(`CREATE FUNCTION %s() RETURNS trigger AS $$
			BEGIN
				PERFORM pg_advisory_xact_lock_shared(%d);
				IF TG_OP = 'DELETE' THEN
					RETURN OLD;
				END IF;
				RETURN NEW;
			END $$ LANGUAGE plpgsql`, g.name, key),
		fmt.Sprintf(`CREATE TRIGGER %s BEFORE %s ON %s FOR EACH ROW WHEN (%s) EXECUTE FUNCTION %s()`,
			g.name, event, table, when, g.name),
	} {
		_, err := db.ExecContext(ctx, statement)
		require.NoError(t, err, statement)
	}
	return g
}

// held counts the statements stopped at the gate.
func (g *rowGate) held() int {
	var n int
	err := g.db.QueryRowContext(g.ctx, `SELECT count(*) FROM pg_locks
		WHERE locktype = 'advisory' AND NOT granted AND classid = 0 AND objid = $1 AND objsubid = 1
		AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`, int64(g.key)).Scan(&n)
	if err != nil {
		return -1
	}
	return n
}

// waitHeld waits until exactly one statement is stopped at the gate: the proof that the
// actor reached the step the test wanted it to stop at.
func (g *rowGate) waitHeld(what string) {
	g.t.Helper()
	require.Eventually(g.t, func() bool { return g.held() == 1 }, 30*time.Second, 20*time.Millisecond, what)
}

// release lets the stopped statements go on without waiting for the trigger DDL.
func (g *rowGate) release() {
	if g.released {
		return
	}
	g.released = true
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := g.holder.ExecContext(ctx, `SELECT pg_advisory_unlock($1)`, int64(g.key)); err != nil {
		g.t.Errorf("release row gate %s: %v", g.name, err)
	}
	_ = g.holder.Close()
}

// open releases the gate and removes its trigger after the stopped statements finish.
func (g *rowGate) open() {
	if g.opened {
		return
	}
	g.opened = true
	g.release()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, statement := range []string{
		fmt.Sprintf(`DROP TRIGGER IF EXISTS %s ON %s`, g.name, g.table),
		fmt.Sprintf(`DROP FUNCTION IF EXISTS %s()`, g.name),
	} {
		if _, err := g.db.ExecContext(ctx, statement); err != nil {
			g.t.Errorf("remove row gate %s: %v", g.name, err)
			return
		}
	}
}

// uuidIs is a trigger condition on a uuid column.
func uuidIs(column, id string) string {
	return fmt.Sprintf(`%s = '%s'::uuid`, column, strings.ReplaceAll(id, "'", ""))
}

// textIs is a trigger condition on a text column.
func textIs(column, value string) string {
	return fmt.Sprintf(`%s = '%s'`, column, strings.ReplaceAll(value, "'", ""))
}

// sendThrough gives the fixture's workspace an SMTP integration that delivers to the test's
// own server, and returns its id.
func (f *deletionFixture) sendThrough(t *testing.T, smtpServer *quotaSMTPServer) string {
	t.Helper()
	integration, err := f.suite.DataFactory.SetupWorkspaceWithSMTPProvider(f.workspaceID,
		testutil.WithIntegrationEmailProvider(domain.EmailProvider{
			Kind:               domain.EmailProviderKindSMTP,
			Senders:            []domain.EmailSender{domain.NewEmailSender("noreply@notifuse.test", "Races")},
			SMTP:               &domain.SMTPSettings{Host: "127.0.0.1", Port: smtpServer.Port(), UseTLS: false},
			RateLimitPerMinute: 2000,
		}))
	require.NoError(t, err)
	return integration.ID
}

// queueEmail queues an email written for a contact at an address, as a broadcast or an
// automation does, and returns its entry.
func (f *deletionFixture) queueEmail(t *testing.T, integrationID, contactID, email string) *domain.EmailQueueEntry {
	t.Helper()
	entry := testutil.CreateTestEmailQueueEntry(integrationID, email, "b-race", domain.EmailQueueSourceBroadcast)
	entry.ContactID = &contactID
	entry.Payload.HTMLContent = "<p>Written for " + email + "</p>"
	queue := f.suite.ServerManager.GetApp().GetEmailQueueRepository()
	require.NoError(t, queue.Enqueue(f.ctx, f.workspaceID, []*domain.EmailQueueEntry{entry}))
	require.NotEmpty(t, entry.ID)
	return entry
}

// rename gives a contact another address, through the API.
func (f *deletionFixture) rename(t *testing.T, contactID, to string) (int, string) {
	t.Helper()
	resp, err := f.suite.APIClient.Post("/api/contacts.upsert", map[string]interface{}{
		"workspace_id": f.workspaceID,
		"contact":      map[string]interface{}{"id": contactID, "email": to},
	})
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	body, err := f.suite.APIClient.ReadBody(resp)
	require.NoError(t, err)
	return resp.StatusCode, body
}

// waitingOn counts the sessions that wait on a lock inside a statement holding the text.
func (f *deletionFixture) waitingOn(statement string) int {
	return sessionsWaitingOnLock(f.ctx, f.db, statement)
}
