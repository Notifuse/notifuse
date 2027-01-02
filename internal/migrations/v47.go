package migrations

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/database/schema"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/repository"
	"github.com/Notifuse/notifuse/internal/service"
	"github.com/Notifuse/notifuse/pkg/logger"
)

// V47Migration moves an installation to the sending engine: the tables of the engine, the
// broadcasts and the automation emails that wait, and the bounces and complaints, which become
// blocks on the address. The queue of the previous version, email_queue, is dropped at the end of
// the transaction that converts a workspace: its absence tells that the workspace is converted.
type V47Migration struct {
	logger logger.Logger
	// announced holds the workspaces whose precheck said what it noticed: it runs twice.
	announced map[string]bool
	// secretKey encrypts the emails that wait. It is the one that opens the stored data, not the first
	// of a list: whatever list finishes the upgrade, it holds that key.
	secretKey string
}

var _ StagedMigration = (*V47Migration)(nil)

func (m *V47Migration) GetMajorVersion() float64   { return 47.0 }
func (m *V47Migration) HasSystemUpdate() bool      { return true }
func (m *V47Migration) HasWorkspaceUpdate() bool   { return true }
func (m *V47Migration) ShouldRestartServer() bool  { return false }
func (m *V47Migration) SetLogger(to logger.Logger) { m.logger = to }

func (m *V47Migration) log() logger.Logger {
	if m.logger == nil {
		m.logger = logger.NewLoggerWithLevel("disabled")
	}
	return m.logger
}

// CheckStart refuses a secret key that does not open the stored data. The conversion encrypts the
// emails that wait: under a wrong key, nothing could send them. InitSecretKey, which checks it for
// the application, runs after the migrations.
func (m *V47Migration) CheckStart(ctx context.Context, cfg *config.Config, systemDB *sql.DB) error {
	security := cfg.Security
	variable := security.KeyVariable
	if variable == "" {
		variable = "SECRET_KEY"
	}
	if !security.SecretKeyIsList {
		m.secretKey = security.SecretKey
		return repository.CheckSecretKey(ctx, systemDB, security.SecretKey, variable)
	}
	for _, key := range append([]string{security.SecretKey}, security.PreviousSecretKeys...) {
		opens, _, err := repository.SecretKeyOpensStoredData(ctx, systemDB, key)
		if err != nil {
			return fmt.Errorf("failed to check %s against the stored data: %w", variable, err)
		}
		if opens {
			m.secretKey = key
			return nil
		}
	}
	return fmt.Errorf("no key listed in %s opens the data stored in the database. List the key the data is encrypted with after the new one, and write each comma inside a key twice", variable)
}

// v47NoBroadcastTaskCheck is the constraint that stops a server of the previous version, which
// starts and runs a broadcast by writing its task.
const v47NoBroadcastTaskCheck = "tasks_type_check"

// Close refuses every write of a broadcast task. The tasks already there are not read, and are
// deleted at the end: a table locked for a whole upgrade would block the previous version.
func (m *V47Migration) Close(ctx context.Context, systemDB DBExecutor) error {
	return v47Exec(ctx, systemDB, "refuse the broadcast tasks", `ALTER TABLE tasks
		DROP CONSTRAINT IF EXISTS `+v47NoBroadcastTaskCheck+`,
		ADD CONSTRAINT `+v47NoBroadcastTaskCheck+` CHECK (type <> 'send_broadcast') NOT VALID`)
}

// Reopen lets the previous version run its broadcasts again.
func (m *V47Migration) Reopen(ctx context.Context, systemDB DBExecutor) error {
	return v47Exec(ctx, systemDB, "allow the broadcast tasks again", `ALTER TABLE tasks DROP CONSTRAINT IF EXISTS `+v47NoBroadcastTaskCheck)
}

func (m *V47Migration) UpdateSystem(ctx context.Context, _ *config.Config, db DBExecutor) error {
	return v47ExecAll(ctx, db, "create the tables of the sending engine", schema.SendingSystemStatements())
}

// FinishSystem deletes the integrations of the removed providers, and the tasks of the broadcasts,
// which the engine runs without one. It gives the SMTP integrations their number of connections.
func (m *V47Migration) FinishSystem(ctx context.Context, cfg *config.Config, db DBExecutor) error {
	if err := m.deleteRemovedProviders(ctx, db); err != nil {
		return err
	}
	if err := m.copySMTPConcurrency(ctx, cfg, db); err != nil {
		return err
	}
	return v47ExecAll(ctx, db, "remove the broadcast tasks", []string{
		`DELETE FROM tasks WHERE type = 'send_broadcast'`,
		`ALTER TABLE tasks VALIDATE CONSTRAINT ` + v47NoBroadcastTaskCheck,
	})
}

// v47Converted reports whether a workspace database is converted already.
func v47Converted(ctx context.Context, db DBQuerier) (bool, error) {
	var queue, engine bool
	if err := db.QueryRowContext(ctx, `SELECT to_regclass('email_queue') IS NOT NULL, to_regclass('engine_state') IS NOT NULL`).Scan(&queue, &engine); err != nil {
		return false, fmt.Errorf("failed to read whether the workspace is converted: %w", err)
	}
	if !queue && !engine {
		return false, errors.New("the workspace database has neither email_queue nor engine_state: it is not one that a version of Notifuse left")
	}
	return !queue, nil
}

// v47Summary counts what a conversion did. It names no address.
type v47Summary struct {
	broadcastsPaused, broadcastsFailed             int64
	emailsWaiting, emailsAlreadySent               int64
	emailsFailed, emailsSkipped, emailsExpired     int64
	broadcastEmailsDropped, broadcastEmailsClaimed int64
	complaints, hardBounces, softBounces           int64
	bouncesNotKnown, unsubscribed                  int64
	triggersReplaced, triggersSkipped              int
}

func (s v47Summary) fields(workspaceID string) map[string]interface{} {
	return map[string]interface{}{
		"workspace_id":                    workspaceID,
		"broadcasts_paused":               s.broadcastsPaused,
		"broadcasts_failed":               s.broadcastsFailed,
		"automation_emails_waiting":       s.emailsWaiting,
		"automation_emails_sent_already":  s.emailsAlreadySent,
		"automation_emails_failed":        s.emailsFailed,
		"automation_emails_skipped":       s.emailsSkipped,
		"automation_emails_expired":       s.emailsExpired,
		"broadcast_emails_failed":         s.broadcastEmailsDropped,
		"broadcast_emails_maybe_sent":     s.broadcastEmailsClaimed,
		"addresses_blocked_complaint":     s.complaints,
		"addresses_blocked_hard_bounce":   s.hardBounces,
		"addresses_blocked_soft_bounce":   s.softBounces,
		"addresses_blocked_unknown_cause": s.bouncesNotKnown,
		"subscriptions_unsubscribed":      s.unsubscribed,
		"automation_triggers_replaced":    s.triggersReplaced,
		"automation_triggers_skipped":     s.triggersSkipped,
	}
}

// UpdateWorkspace converts a workspace, whole or not at all.
func (m *V47Migration) UpdateWorkspace(ctx context.Context, _ *config.Config, workspace *domain.Workspace, db DBExecutor) error {
	converted, err := v47Converted(ctx, db)
	if err != nil || converted {
		return err
	}
	if m.secretKey == "" {
		return errors.New("the secret key was not checked")
	}
	// In the order the previous version takes them.
	if err := v47ExecAll(ctx, db, "lock the queue", []string{
		`LOCK TABLE broadcasts IN ACCESS EXCLUSIVE MODE`, `LOCK TABLE email_queue IN ACCESS EXCLUSIVE MODE`,
	}); err != nil {
		return err
	}
	// The triggers that announce an email go first: what follows announces nothing.
	if err := v47ExecAll(ctx, db, "create the tables of the sending engine", schema.SendingWorkspaceStatements()); err != nil {
		return err
	}
	var summary v47Summary
	for _, convert := range []func(context.Context, DBExecutor, string, *domain.Workspace, *v47Summary) error{
		v47ConvertBroadcasts, v47ConvertQueue, v47ConvertRefusals,
	} {
		if err := convert(ctx, db, m.secretKey, v47WithoutRemovedProviders(workspace), &summary); err != nil {
			return err
		}
	}
	generator := service.NewAutomationTriggerGenerator(service.NewQueryBuilder())
	triggers, err := regenerateAutomationTriggers(ctx, db, generator, "v47", "v47_automation_trigger", false)
	if err != nil {
		return err
	}
	summary.triggersReplaced, summary.triggersSkipped = triggers.Replaced, len(triggers.Skipped)
	if err := v47ExecAll(ctx, db, "drop the previous queue", []string{
		`DROP TABLE email_queue`,
		// The triggers on message_history that ran them are gone already.
		`DROP FUNCTION IF EXISTS track_message_history_changes()`,
		`DROP FUNCTION IF EXISTS webhook_message_history_trigger()`,
		`DROP FUNCTION IF EXISTS apply_message_status_to_contact_lists(VARCHAR, VARCHAR, TIMESTAMPTZ, TIMESTAMPTZ)`,
		`ANALYZE broadcasts, message_history, contact_lists, send_requests, suppressions`,
	}); err != nil {
		return err
	}
	m.log().WithFields(summary.fields(workspace.ID)).Info("Workspace converted to the sending engine")
	return nil
}

// FinishWorkspace looks again, once every workspace is converted, at what the time of the upgrade
// changed: it may have been interrupted for days.
func (m *V47Migration) FinishWorkspace(ctx context.Context, _ *config.Config, workspace *domain.Workspace, db DBExecutor, closedAt time.Time) error {
	paused, err := v47PauseLateBroadcasts(ctx, db)
	if err != nil {
		return err
	}
	resumed, err := v47ResumeJourneys(ctx, db, closedAt)
	if err != nil {
		return err
	}
	if paused > 0 || resumed > 0 {
		m.log().WithFields(map[string]interface{}{"workspace_id": workspace.ID, "broadcasts_paused": paused, "journeys_resumed": resumed}).
			Info("Workspace checked again at the end of the upgrade")
	}
	return nil
}

// v47QueueGone starts the error that the previous version writes on a journey whose email it could not queue.
const v47QueueGone = "node execution failed: failed to enqueue email: failed to insert queue entries: "

// v47ResumeJourneys puts back at their email step the journeys that a server of the previous
// version, still running, stopped there because the queue of the workspace was gone. PostgreSQL
// writes the rest of the error in its own language: only the name of the table is always there.
func v47ResumeJourneys(ctx context.Context, db DBExecutor, closedAt time.Time) (int64, error) {
	return v47Count(ctx, db, "resume the journeys stopped by the upgrade", `UPDATE contact_automations
		SET status = 'active', scheduled_at = clock_timestamp(), retry_count = 0, last_error = NULL, last_retry_at = NULL
		WHERE strpos(last_error, $2) = 1 AND strpos(last_error, 'email_queue') > 0 AND last_retry_at >= $1
			AND (status = 'failed' OR status = 'active' AND retry_count > 0)`, closedAt, v47QueueGone)
}

func v47Exec(ctx context.Context, db DBExecutor, step, statement string, args ...interface{}) error {
	if _, err := db.ExecContext(ctx, statement, args...); err != nil {
		return fmt.Errorf("failed to %s: %w", step, err)
	}
	return nil
}

func v47ExecAll(ctx context.Context, db DBExecutor, step string, statements []string) error {
	for _, statement := range statements {
		if err := v47Exec(ctx, db, step, statement); err != nil {
			first, _, _ := strings.Cut(strings.TrimSpace(statement), "\n")
			return fmt.Errorf("%w (%s)", err, first)
		}
	}
	return nil
}

// v47Count runs a statement and returns how many rows it wrote.
func v47Count(ctx context.Context, db DBExecutor, step, statement string, args ...interface{}) (int64, error) {
	result, err := db.ExecContext(ctx, statement, args...)
	if err != nil {
		return 0, fmt.Errorf("failed to %s: %w", step, err)
	}
	written, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("failed to %s: %w", step, err)
	}
	return written, nil
}

func init() {
	Register(&V47Migration{})
}
