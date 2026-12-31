package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service"
	"github.com/lib/pq"
)

// AutomationRepository implements domain.AutomationRepository
type AutomationRepository struct {
	workspaceRepo    domain.WorkspaceRepository
	db               *sql.DB // Used for testing with sqlmock
	triggerGenerator *service.AutomationTriggerGenerator
	// claimable is a condition on the workspace added to each claim, or nothing.
	claimable string
}

// AutomationRepositoryOption changes how an AutomationRepository works.
type AutomationRepositoryOption func(*AutomationRepository)

// WithJourneysHeldDuringUpgrades leaves the journeys of a workspace where they are while the workspace is
// being upgraded: none is claimed, and one already claimed does not start its next run.
func WithJourneysHeldDuringUpgrades() AutomationRepositoryOption {
	return func(r *AutomationRepository) {
		r.claimable = fmt.Sprintf(`
			  AND EXISTS (SELECT 1 FROM engine_state WHERE id = 1 AND active_version = %d AND migration_status = '%s')`,
			sendingEngineVersion, domain.EngineMigrationStatusReady)
	}
}

// NewAutomationRepository creates a new AutomationRepository using workspace repository
func NewAutomationRepository(workspaceRepo domain.WorkspaceRepository, triggerGenerator *service.AutomationTriggerGenerator, options ...AutomationRepositoryOption) domain.AutomationRepository {
	r := &AutomationRepository{
		workspaceRepo:    workspaceRepo,
		triggerGenerator: triggerGenerator,
	}
	for _, option := range options {
		option(r)
	}
	return r
}

// NewAutomationRepositoryWithDB creates a new AutomationRepository with a direct DB connection (for testing)
func NewAutomationRepositoryWithDB(db *sql.DB, triggerGenerator *service.AutomationTriggerGenerator) domain.AutomationRepository {
	return &AutomationRepository{
		db:               db,
		triggerGenerator: triggerGenerator,
	}
}

// getDB returns the database connection for a workspace
func (r *AutomationRepository) getDB(ctx context.Context, workspaceID string) (*sql.DB, error) {
	if r.db != nil {
		return r.db, nil
	}
	return r.workspaceRepo.GetConnection(ctx, workspaceID)
}

// psql is a Squirrel StatementBuilder configured for PostgreSQL
var automationPsql = sq.StatementBuilder.PlaceholderFormat(sq.Dollar)

// WithTransaction executes a function within a transaction
// Note: For workspace-scoped operations, use workspaceRepo.GetConnection() first
func (r *AutomationRepository) WithTransaction(ctx context.Context, fn func(*sql.Tx) error) error {
	// This is a placeholder - actual transactions should be managed per-workspace
	return fmt.Errorf("use workspace-specific transactions via GetConnection")
}

// Automation CRUD operations

// Create adds a new automation
func (r *AutomationRepository) Create(ctx context.Context, workspaceID string, automation *domain.Automation) error {
	return r.CreateTx(ctx, nil, workspaceID, automation)
}

// CreateTx adds a new automation within a transaction
func (r *AutomationRepository) CreateTx(ctx context.Context, tx *sql.Tx, workspaceID string, automation *domain.Automation) error {
	triggerJSON, err := json.Marshal(automation.Trigger)
	if err != nil {
		return fmt.Errorf("failed to marshal trigger config: %w", err)
	}

	nodesJSON, err := json.Marshal(automation.Nodes)
	if err != nil {
		return fmt.Errorf("failed to marshal nodes: %w", err)
	}

	// Initialize Stats if nil to prevent JSONB null (scalar) being stored
	// JSONB null causes "cannot set path in scalar" error when automation_enroll_contact
	// tries to use jsonb_set on the stats field
	if automation.Stats == nil {
		automation.Stats = &domain.AutomationStats{}
	}

	statsJSON, err := json.Marshal(automation.Stats)
	if err != nil {
		return fmt.Errorf("failed to marshal stats: %w", err)
	}

	now := time.Now().UTC()
	automation.CreatedAt = now
	automation.UpdatedAt = now

	query, args, err := automationPsql.
		Insert("automations").
		Columns(
			"id", "workspace_id", "name", "status", "list_id", "trigger_config",
			"trigger_sql", "root_node_id", "nodes", "stats", "created_at", "updated_at", "exit_on_reply",
		).
		Values(
			automation.ID, workspaceID, automation.Name, automation.Status,
			automation.ListID, triggerJSON, automation.TriggerSQL,
			automation.RootNodeID, nodesJSON, statsJSON, automation.CreatedAt, automation.UpdatedAt, automation.ExitOnReply,
		).
		ToSql()
	if err != nil {
		return fmt.Errorf("failed to build query: %w", err)
	}

	var execer interface {
		ExecContext(ctx context.Context, query string, args ...interface{}) (sql.Result, error)
	}
	if tx != nil {
		execer = tx
	} else {
		db, err := r.getDB(ctx, workspaceID)
		if err != nil {
			return fmt.Errorf("failed to get database connection: %w", err)
		}
		execer = db
	}

	_, err = execer.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("failed to create automation: %w", err)
	}

	return nil
}

// GetByID retrieves an automation by ID
func (r *AutomationRepository) GetByID(ctx context.Context, workspaceID, id string) (*domain.Automation, error) {
	return r.GetByIDTx(ctx, nil, workspaceID, id)
}

// GetByIDTx retrieves an automation by ID within a transaction
// Soft-deleted automations are excluded by default
func (r *AutomationRepository) GetByIDTx(ctx context.Context, tx *sql.Tx, workspaceID, id string) (*domain.Automation, error) {
	query, args, err := automationPsql.
		Select(
			"id", "workspace_id", "name", "status", "list_id", "trigger_config",
			"trigger_sql", "root_node_id", "nodes", "stats", "created_at", "updated_at", "deleted_at", "exit_on_reply",
		).
		From("automations").
		Where(sq.Eq{"id": id, "workspace_id": workspaceID, "deleted_at": nil}).
		ToSql()
	if err != nil {
		return nil, fmt.Errorf("failed to build query: %w", err)
	}

	var queryer interface {
		QueryRowContext(ctx context.Context, query string, args ...interface{}) *sql.Row
	}
	if tx != nil {
		queryer = tx
	} else {
		db, err := r.getDB(ctx, workspaceID)
		if err != nil {
			return nil, fmt.Errorf("failed to get database connection: %w", err)
		}
		queryer = db
	}

	var automation domain.Automation
	var triggerJSON, nodesJSON, statsJSON []byte
	var deletedAt sql.NullTime

	err = queryer.QueryRowContext(ctx, query, args...).Scan(
		&automation.ID, &automation.WorkspaceID, &automation.Name, &automation.Status,
		&automation.ListID, &triggerJSON, &automation.TriggerSQL, &automation.RootNodeID,
		&nodesJSON, &statsJSON, &automation.CreatedAt, &automation.UpdatedAt, &deletedAt, &automation.ExitOnReply,
	)
	if err == sql.ErrNoRows {
		// Typed so automations.get answers 404; the message still reads "automation not found".
		return nil, &domain.ErrNotFound{Entity: "automation", ID: id}
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get automation: %w", err)
	}

	if err := json.Unmarshal(triggerJSON, &automation.Trigger); err != nil {
		return nil, fmt.Errorf("failed to unmarshal trigger config: %w", err)
	}
	if len(nodesJSON) > 0 {
		if err := json.Unmarshal(nodesJSON, &automation.Nodes); err != nil {
			return nil, fmt.Errorf("failed to unmarshal nodes: %w", err)
		}
	}
	if len(statsJSON) > 0 {
		if err := json.Unmarshal(statsJSON, &automation.Stats); err != nil {
			return nil, fmt.Errorf("failed to unmarshal stats: %w", err)
		}
	}

	if deletedAt.Valid {
		automation.DeletedAt = &deletedAt.Time
	}

	return &automation, nil
}

// List retrieves automations with filtering
// Soft-deleted automations are excluded unless filter.IncludeDeleted is true
func (r *AutomationRepository) List(ctx context.Context, workspaceID string, filter domain.AutomationFilter) ([]*domain.Automation, int, error) {
	db, err := r.getDB(ctx, workspaceID)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to get database connection: %w", err)
	}

	// Build base where clause
	whereClause := sq.Eq{"workspace_id": workspaceID}

	if len(filter.Status) > 0 {
		statuses := make([]string, len(filter.Status))
		for i, s := range filter.Status {
			statuses[i] = string(s)
		}
		whereClause["status"] = statuses
	}
	if filter.ListID != "" {
		whereClause["list_id"] = filter.ListID
	}

	// Exclude soft-deleted automations unless IncludeDeleted is set
	if !filter.IncludeDeleted {
		whereClause["deleted_at"] = nil
	}

	// Count query
	countQuery, countArgs, err := automationPsql.
		Select("COUNT(*)").
		From("automations").
		Where(whereClause).
		ToSql()
	if err != nil {
		return nil, 0, fmt.Errorf("failed to build count query: %w", err)
	}

	var count int
	if err := db.QueryRowContext(ctx, countQuery, countArgs...).Scan(&count); err != nil {
		return nil, 0, fmt.Errorf("failed to count automations: %w", err)
	}

	// Data query
	dataQuery := automationPsql.
		Select(
			"id", "workspace_id", "name", "status", "list_id", "trigger_config",
			"trigger_sql", "root_node_id", "nodes", "stats", "created_at", "updated_at", "deleted_at", "exit_on_reply",
		).
		From("automations").
		Where(whereClause).
		OrderBy("created_at DESC")

	if filter.Limit > 0 {
		dataQuery = dataQuery.Limit(uint64(filter.Limit))
	}
	if filter.Offset > 0 {
		dataQuery = dataQuery.Offset(uint64(filter.Offset))
	}

	query, args, err := dataQuery.ToSql()
	if err != nil {
		return nil, 0, fmt.Errorf("failed to build query: %w", err)
	}

	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to list automations: %w", err)
	}
	defer rows.Close()

	var automations []*domain.Automation
	for rows.Next() {
		var automation domain.Automation
		var triggerJSON, nodesJSON, statsJSON []byte
		var deletedAt sql.NullTime

		err := rows.Scan(
			&automation.ID, &automation.WorkspaceID, &automation.Name, &automation.Status,
			&automation.ListID, &triggerJSON, &automation.TriggerSQL, &automation.RootNodeID,
			&nodesJSON, &statsJSON, &automation.CreatedAt, &automation.UpdatedAt, &deletedAt, &automation.ExitOnReply,
		)
		if err != nil {
			return nil, 0, fmt.Errorf("failed to scan automation row: %w", err)
		}

		if err := json.Unmarshal(triggerJSON, &automation.Trigger); err != nil {
			return nil, 0, fmt.Errorf("failed to unmarshal trigger config: %w", err)
		}
		if len(nodesJSON) > 0 {
			if err := json.Unmarshal(nodesJSON, &automation.Nodes); err != nil {
				return nil, 0, fmt.Errorf("failed to unmarshal nodes: %w", err)
			}
		}
		if len(statsJSON) > 0 {
			if err := json.Unmarshal(statsJSON, &automation.Stats); err != nil {
				return nil, 0, fmt.Errorf("failed to unmarshal stats: %w", err)
			}
		}

		if deletedAt.Valid {
			automation.DeletedAt = &deletedAt.Time
		}

		automations = append(automations, &automation)
	}

	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("error iterating automation rows: %w", err)
	}

	return automations, count, nil
}

// Update updates an automation
func (r *AutomationRepository) Update(ctx context.Context, workspaceID string, automation *domain.Automation) error {
	return r.UpdateTx(ctx, nil, workspaceID, automation)
}

// automationUpdateBuilder builds the column writes every automation update performs, and
// stamps updated_at. The WHERE clause is the caller's: UpdateTx matches the row, and
// UpdateIfStatus adds the status predicate that makes the write optimistic.
//
// NOTE: Stats are NOT updated here - they should only be modified via atomic methods
// like IncrementAutomationStat or UpdateAutomationStats to prevent accidental resets
func automationUpdateBuilder(workspaceID string, automation *domain.Automation) (sq.UpdateBuilder, error) {
	triggerJSON, err := json.Marshal(automation.Trigger)
	if err != nil {
		return sq.UpdateBuilder{}, fmt.Errorf("failed to marshal trigger config: %w", err)
	}

	nodesJSON, err := json.Marshal(automation.Nodes)
	if err != nil {
		return sq.UpdateBuilder{}, fmt.Errorf("failed to marshal nodes: %w", err)
	}

	automation.UpdatedAt = time.Now().UTC()

	return automationPsql.
		Update("automations").
		Set("name", automation.Name).
		Set("status", automation.Status).
		Set("list_id", automation.ListID).
		Set("trigger_config", triggerJSON).
		Set("trigger_sql", automation.TriggerSQL).
		Set("root_node_id", automation.RootNodeID).
		Set("nodes", nodesJSON).
		Set("exit_on_reply", automation.ExitOnReply).
		Set("updated_at", automation.UpdatedAt).
		Where(sq.Eq{"id": automation.ID, "workspace_id": workspaceID}), nil
}

// UpdateTx updates an automation within a transaction
func (r *AutomationRepository) UpdateTx(ctx context.Context, tx *sql.Tx, workspaceID string, automation *domain.Automation) error {
	builder, err := automationUpdateBuilder(workspaceID, automation)
	if err != nil {
		return err
	}

	query, args, err := builder.ToSql()
	if err != nil {
		return fmt.Errorf("failed to build query: %w", err)
	}

	var execer interface {
		ExecContext(ctx context.Context, query string, args ...interface{}) (sql.Result, error)
	}
	if tx != nil {
		execer = tx
	} else {
		db, err := r.getDB(ctx, workspaceID)
		if err != nil {
			return fmt.Errorf("failed to get database connection: %w", err)
		}
		execer = db
	}

	result, err := execer.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("failed to update automation: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to get rows affected: %w", err)
	}
	if rowsAffected == 0 {
		return fmt.Errorf("automation not found: %s", automation.ID)
	}

	return nil
}

// UpdateIfStatus persists the automation only while its stored status is still
// expectedStatus (optimistic lock). Returns false (without error) when no row was updated —
// another transition moved the status between the caller's read and this write.
//
// The three status transitions all read the row, decide whether to install or drop the
// trigger, and only then write. Without the predicate, Update writes back the status it read
// a moment earlier, so a Pause landing in between is silently reverted to live while the
// trigger it dropped is never reinstalled — an automation showing Live that enrols nobody,
// which nothing in the product detects or repairs.
//
// A write that leaves the automation live also requires the lists it cannot run without
// (RequiredListIDs) to exist: it is refused with *domain.AutomationDeletedListError when one
// is deleted or has no row. The lists are locked FOR SHARE in the write's transaction, which a
// list deletion (listRepository.DeleteList) has to wait for and then sees as live, and which
// waits for a deletion already under way and then sees the list deleted.
func (r *AutomationRepository) UpdateIfStatus(ctx context.Context, workspaceID string, automation *domain.Automation, expectedStatus domain.AutomationStatus) (bool, error) {
	builder, err := automationUpdateBuilder(workspaceID, automation)
	if err != nil {
		return false, err
	}

	query, args, err := builder.Where(sq.Eq{"status": expectedStatus}).ToSql()
	if err != nil {
		return false, fmt.Errorf("failed to build query: %w", err)
	}

	db, err := r.getDB(ctx, workspaceID)
	if err != nil {
		return false, fmt.Errorf("failed to get database connection: %w", err)
	}

	listIDs := automation.RequiredListIDs()
	if automation.Status != domain.AutomationStatusLive || len(listIDs) == 0 {
		return execUpdateIfStatus(ctx, db, query, args)
	}

	// READ COMMITTED whatever the server's default: a stricter level fails the lock that
	// waited for a deletion, instead of reading the list as the deletion left it.
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return false, fmt.Errorf("failed to begin transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	unusable, err := lockRequiredLists(ctx, tx, listIDs)
	if err != nil {
		return false, err
	}
	if len(unusable) > 0 {
		return false, domain.NewAutomationDeletedListError(automation.ID, unusable)
	}

	updated, err := execUpdateIfStatus(ctx, tx, query, args)
	if err != nil || !updated {
		return false, err
	}

	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("failed to commit transaction: %w", err)
	}
	return true, nil
}

// execUpdateIfStatus runs UpdateIfStatus's write and reports whether it matched the row.
func execUpdateIfStatus(ctx context.Context, execer interface {
	ExecContext(ctx context.Context, query string, args ...interface{}) (sql.Result, error)
}, query string, args []interface{}) (bool, error) {
	result, err := execer.ExecContext(ctx, query, args...)
	if err != nil {
		return false, fmt.Errorf("failed to update automation: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("failed to get rows affected: %w", err)
	}

	// Deliberately not an error: losing a race is a normal outcome the caller turns into a
	// 409, and "automation not found" — what the unconditional Update says for the same zero
	// rows — would be a lie the caller cannot act on.
	return rowsAffected > 0, nil
}

// lockRequiredLists locks the lists FOR SHARE until the transaction ends and returns those
// that are deleted or have no row at all (marked Missing), in the order of listIDs.
//
// FOR SHARE is the weakest lock that conflicts with the UPDATE a list deletion runs (FOR KEY
// SHARE does not), and it does not conflict with itself, so activations sharing a list do not
// queue behind each other. The rows are locked in id order, the same in every transaction. A
// row whose deletion committed while this waited is re-read in its deleted form.
func lockRequiredLists(ctx context.Context, tx *sql.Tx, listIDs []string) ([]domain.ListRef, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT id, name, deleted_at IS NOT NULL FROM lists WHERE id = ANY($1) ORDER BY id FOR SHARE`,
		pq.Array(listIDs))
	if err != nil {
		return nil, fmt.Errorf("failed to lock the automation's lists: %w", err)
	}
	defer func() { _ = rows.Close() }()

	type lockedList struct {
		name    string
		deleted bool
	}
	locked := make(map[string]lockedList, len(listIDs))
	for rows.Next() {
		var id string
		var list lockedList
		if err := rows.Scan(&id, &list.name, &list.deleted); err != nil {
			return nil, fmt.Errorf("failed to scan the automation's list: %w", err)
		}
		locked[id] = list
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to lock the automation's lists: %w", err)
	}

	var unusable []domain.ListRef
	for _, listID := range listIDs {
		list, found := locked[listID]
		switch {
		case !found:
			unusable = append(unusable, domain.ListRef{ID: listID, Missing: true})
		case list.deleted:
			unusable = append(unusable, domain.ListRef{ID: listID, Name: list.name})
		}
	}
	return unusable, nil
}

// UpdateContactAutomationIfActive persists the contact automation only while its row is still
// 'active' and where from says (optimistic lock), then sets ca.ScheduledAt to the time as
// stored. Returns false (without error) when no row was updated: the journey was concurrently
// exited (e.g. by a reply interrupt), or another instance took it over once this one's claim
// had ended, so the executor can stop instead of clobbering the exit or moving it back.
func (r *AutomationRepository) UpdateContactAutomationIfActive(ctx context.Context, workspaceID string, from domain.JourneyPosition, ca *domain.ContactAutomation) (bool, error) {
	db, err := r.getDB(ctx, workspaceID)
	if err != nil {
		return false, fmt.Errorf("failed to get database connection: %w", err)
	}
	written, scheduledAt, err := writeJourney(ctx, db, from, ca, "")
	if err != nil || !written {
		return false, err
	}
	ca.ScheduledAt = scheduledAt
	return true, nil
}

// writeJourney writes the next state of an active journey that is still where from says, and
// returns the time stored on it. Both parts of the position can be empty: a journey whose last
// step was a delay has no node. condition is added to the WHERE clause.
func writeJourney(ctx context.Context, rows sendingRows, from domain.JourneyPosition, next *domain.ContactAutomation, condition string) (written bool, scheduledAt *time.Time, err error) {
	contextJSON, err := json.Marshal(next.Context)
	if err != nil {
		return false, nil, fmt.Errorf("failed to marshal context: %w", err)
	}
	var stored sql.NullTime
	err = rows.QueryRowContext(ctx, `
		UPDATE contact_automations
		SET current_node_id = $1, status = $2, exit_reason = $3, scheduled_at = $4, context = $5,
			retry_count = $6, last_error = $7, last_retry_at = $8, max_retries = $9
		WHERE id = $10 AND status = 'active'
			AND current_node_id IS NOT DISTINCT FROM $11 AND scheduled_at IS NOT DISTINCT FROM $12 `+condition+`
		RETURNING scheduled_at`,
		next.CurrentNodeID, next.Status, next.ExitReason, next.ScheduledAt, contextJSON,
		next.RetryCount, next.LastError, next.LastRetryAt, next.MaxRetries,
		next.ID, from.NodeID, from.ScheduledAt).Scan(&stored)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil, nil
	}
	if err != nil {
		return false, nil, fmt.Errorf("failed to update contact automation: %w", err)
	}
	if stored.Valid {
		scheduledAt = &stored.Time
	}
	return true, scheduledAt, nil
}

// ExitContactJourneysOnReply marks the contact's active journeys as exited when
// their automation has exit_on_reply enabled. When automationID is non-nil only
// that automation's journey is exited; otherwise all of the contact's
// exit_on_reply journeys are exited. Returns the number of journeys exited.
//
// The same statement raises stats.exited of each automation by the journeys it
// exited, as IncrementAutomationStat does for the executor's exits. The automation
// rows are locked in id order first, so two reply exits never deadlock, nor does a
// reply exit with the enrollment of a single event (automation_enroll_contact). A
// transaction that enrolls several contacts can still lock them in another order;
// the statement is atomic, so on a deadlock it is run again, up to
// exitOnReplyAttempts times. A stats value that is not a JSON object (JSON null, a
// scalar) is replaced by one, since concatenating to it would store an array that
// the automation no longer loads.
//
// The contact is designated by its id, or by the email it holds.
func (r *AutomationRepository) ExitContactJourneysOnReply(ctx context.Context, workspaceID, contact string, automationID *string, reason string, before time.Time) (int, error) {
	db, err := r.getDB(ctx, workspaceID)
	if err != nil {
		return 0, fmt.Errorf("failed to get database connection: %w", err)
	}

	// Contacts hold their email normalised.
	if !domain.IsContactID(contact) {
		contact = domain.NormalizeEmail(contact)
	}
	args := []interface{}{reason, contact, before, time.Now().UTC()}
	automationFilter := ""
	if automationID != nil && *automationID != "" {
		automationFilter = "\n\t\t\t  AND automation_id = $5"
		args = append(args, *automationID)
	}

	query := fmt.Sprintf(`
		WITH exited AS (
			UPDATE contact_automations
			SET status = 'exited', scheduled_at = NULL, exit_reason = $1
			WHERE contact_id = %s
			  AND status = 'active'
			  AND entered_at < $3
			  AND automation_id IN (
			      SELECT id FROM automations WHERE exit_on_reply = TRUE AND deleted_at IS NULL
			  )%s
			RETURNING automation_id
		), counts AS (
			SELECT automation_id, COUNT(*) AS n FROM exited GROUP BY automation_id
		), locked AS (
			SELECT a.id FROM automations a JOIN counts c ON c.automation_id = a.id
			ORDER BY a.id FOR UPDATE OF a
		)
		UPDATE automations a
		SET stats = (CASE WHEN jsonb_typeof(a.stats) = 'object' THEN a.stats ELSE '{}'::jsonb END) ||
			jsonb_build_object('exited', COALESCE((CASE WHEN jsonb_typeof(a.stats) = 'object' THEN a.stats->>'exited' END)::int, 0) + c.n),
			updated_at = $4
		FROM counts c JOIN locked l ON l.id = c.automation_id
		WHERE a.id = c.automation_id
		RETURNING c.n`, contactIDOf(contact, "$2"), automationFilter)

	var total int
	attempt := 1
	for ; ; attempt++ {
		args[3] = time.Now().UTC() // updated_at, taken again on each attempt
		total, err = runExitOnReply(ctx, db, query, args)
		if err == nil || attempt >= exitOnReplyAttempts || !isDeadlock(err) {
			break
		}
	}
	if err != nil {
		if isDeadlock(err) {
			return 0, fmt.Errorf("failed to exit contact journeys on reply after %d deadlocks: %w", attempt, err)
		}
		return 0, fmt.Errorf("failed to exit contact journeys on reply: %w", err)
	}
	return total, nil
}

// exitOnReplyAttempts is how many times ExitContactJourneysOnReply runs its
// statement when it is chosen as a deadlock victim.
const exitOnReplyAttempts = 3

// runExitOnReply runs the reply exit statement once and sums the journeys exited.
func runExitOnReply(ctx context.Context, db *sql.DB, query string, args []interface{}) (int, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	defer func() { _ = rows.Close() }()

	total := 0
	for rows.Next() {
		var n int
		if err := rows.Scan(&n); err != nil {
			return 0, err
		}
		total += n
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	return total, nil
}

// isDeadlock reports whether err is PostgreSQL's deadlock_detected (40P01).
func isDeadlock(err error) bool {
	var pqErr *pq.Error
	return errors.As(err, &pqErr) && pqErr.Code == "40P01"
}

// Delete soft-deletes an automation by setting deleted_at timestamp
// It also drops the trigger if automation is live and exits all active contacts
func (r *AutomationRepository) Delete(ctx context.Context, workspaceID, id string) error {
	return r.DeleteTx(ctx, nil, workspaceID, id)
}

// DeleteTx soft-deletes an automation within a transaction
// It also drops the trigger if automation is live and exits all active contacts
func (r *AutomationRepository) DeleteTx(ctx context.Context, tx *sql.Tx, workspaceID, id string) error {
	db, err := r.getDB(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to get database connection: %w", err)
	}

	now := time.Now().UTC()

	var execer interface {
		ExecContext(ctx context.Context, query string, args ...interface{}) (sql.Result, error)
	}
	if tx != nil {
		execer = tx
	} else {
		execer = db
	}

	// 1. Drop the automation trigger (ignore errors - trigger might not exist)
	_ = r.DropAutomationTrigger(ctx, workspaceID, id)

	// 2. Mark all active contact_automations as exited with reason. These exits are not added
	// to stats.exited, unlike a reply's: a deleted automation's stats are never read again
	// (GetByIDTx and List leave deleted automations out, and the v44 recount skips them).
	exitQuery := `
		UPDATE contact_automations
		SET status = 'exited', scheduled_at = NULL, exit_reason = 'automation_deleted'
		WHERE automation_id = $1 AND status = 'active'
	`
	_, err = execer.ExecContext(ctx, exitQuery, id)
	if err != nil {
		return fmt.Errorf("failed to exit active contacts: %w", err)
	}

	// 3. Soft delete: set deleted_at instead of actually deleting
	query, args, err := automationPsql.
		Update("automations").
		Set("deleted_at", now).
		Set("updated_at", now).
		Where(sq.Eq{"id": id, "workspace_id": workspaceID, "deleted_at": nil}).
		ToSql()
	if err != nil {
		return fmt.Errorf("failed to build query: %w", err)
	}

	result, err := execer.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("failed to soft-delete automation: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to get rows affected: %w", err)
	}
	if rowsAffected == 0 {
		return &domain.ErrNotFound{Entity: "automation", ID: id}
	}

	return nil
}

// Trigger management

// setTriggerLockTimeout bounds how long trigger DDL waits for its ACCESS EXCLUSIVE lock on
// contact_timeline. While it waits, every write to contact_timeline queues behind it.
const setTriggerLockTimeout = "SET LOCAL lock_timeout = '5s'"

// CreateAutomationTrigger creates a database trigger for an automation
func (r *AutomationRepository) CreateAutomationTrigger(ctx context.Context, workspaceID string, automation *domain.Automation) error {
	db, err := r.getDB(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to get database connection: %w", err)
	}

	// Use generator to create trigger SQL. Everything it rejects came from the caller's
	// trigger configuration, so this is a 400 and not an opaque 500.
	triggerSQL, err := r.triggerGenerator.Generate(automation)
	if err != nil {
		return domain.NewTriggerConditionError(fmt.Sprintf("failed to generate trigger SQL: %v", err))
	}

	// One transaction for all of it. Run as separate statements they autocommit, so a
	// failure on CREATE TRIGGER leaves the two DROPs applied — destroying the trigger
	// the automation was running on before the re-activation was attempted, and leaving
	// an orphan function behind.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("failed to begin trigger transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// DROP/CREATE TRIGGER take ACCESS EXCLUSIVE on contact_timeline, and one
	// transaction now holds it across the whole sequence instead of four short locks.
	// Bound the wait rather than blocking event ingestion behind it.
	if _, err := tx.ExecContext(ctx, setTriggerLockTimeout); err != nil {
		return fmt.Errorf("failed to set lock_timeout: %w", err)
	}

	// Execute in order: drop existing trigger, drop existing function, create function, create trigger
	statements := []struct {
		sql    string
		errMsg string
	}{
		{triggerSQL.DropTrigger, "failed to drop existing trigger"},
		{triggerSQL.DropFunction, "failed to drop existing function"},
		{triggerSQL.FunctionBody, "failed to create trigger function"},
		{triggerSQL.TriggerDDL, "failed to create trigger"},
	}

	for _, stmt := range statements {
		if _, err := tx.ExecContext(ctx, stmt.sql); err != nil {
			return fmt.Errorf("%s: %w", stmt.errMsg, err)
		}
	}

	// Resolve the condition's column references. CREATE FUNCTION only syntax-checks a
	// plpgsql body — it does not resolve names — so an unresolvable column would install
	// cleanly and then abort every write to contact_timeline, which is fed by triggers on
	// contacts, lists, message_history, custom_events, segments and inbound webhooks.
	//
	// This runs after the DDL rather than before it, even though the point is to install
	// nothing invalid: the transaction rolls back either way, and probing first would take
	// ACCESS SHARE on contact_timeline and then upgrade to the ACCESS EXCLUSIVE the DROPs
	// need — two concurrent activations in the same workspace would deadlock on that.
	if triggerSQL.ValidationQuery != "" {
		if err := probeTriggerConditions(ctx, tx, triggerSQL.ValidationQuery); err != nil {
			return err
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit trigger installation: %w", err)
	}

	return nil
}

// probeTriggerConditions plans the compiled conditions and reports whether the failure is
// the caller's fault. Only a genuine syntax or semantic complaint from PostgreSQL means the
// configuration is wrong; a lock timeout or a dropped connection is transient, and calling
// it a bad condition would tell the caller not to retry something that would have worked.
func probeTriggerConditions(ctx context.Context, tx *sql.Tx, query string) error {
	rows, err := tx.QueryContext(ctx, query)
	if err == nil {
		closeErr := rows.Close()
		err = rows.Err()
		if err == nil {
			err = closeErr
		}
	}
	if err == nil {
		return nil
	}

	var pqErr *pq.Error
	if errors.As(err, &pqErr) {
		// Named codes, not the whole 42 class: class 42 also holds undefined_table and
		// insufficient_privilege, which describe the workspace database rather than the
		// condition. Blaming those on the caller answers 400 and tells them not to retry
		// a condition that is perfectly well formed.
		switch pqErr.Code {
		case "42601", // syntax_error
			"42703", // undefined_column
			"42883", // undefined_function — includes "operator does not exist"
			"42804", // datatype_mismatch
			"42846", // cannot_coerce
			// A filter whose field_type contradicts the column it names compiles fine and
			// is caught only when PostgreSQL tries to read the value — still the caller's
			// mistake, and one they cannot diagnose from a generic failure.
			"22007", // invalid_datetime_format
			"22P02", // invalid_text_representation
			"0A000": // feature_not_supported
			return domain.NewTriggerConditionError(fmt.Sprintf("invalid trigger conditions: %v", err))
		}
	}

	return fmt.Errorf("failed to validate trigger conditions: %w", err)
}

// DropAutomationTrigger removes the database trigger for an automation
func (r *AutomationRepository) DropAutomationTrigger(ctx context.Context, workspaceID, automationID string) error {
	db, err := r.getDB(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to get database connection: %w", err)
	}

	// automations.delete validates only that the id is non-empty and never loads the row,
	// so unlike the install path this id has passed through nothing at all — no length cap,
	// no format check.
	triggerName, err := service.AutomationTriggerName(automationID)
	if err != nil {
		return domain.NewTriggerConditionError(err.Error())
	}
	functionName := triggerName

	// Drop the trigger
	dropTriggerSQL := fmt.Sprintf("DROP TRIGGER IF EXISTS %s ON contact_timeline", triggerName)
	_, err = db.ExecContext(ctx, dropTriggerSQL)
	if err != nil {
		return fmt.Errorf("failed to drop trigger: %w", err)
	}

	// Drop the function
	dropFunctionSQL := fmt.Sprintf("DROP FUNCTION IF EXISTS %s()", functionName)
	_, err = db.ExecContext(ctx, dropFunctionSQL)
	if err != nil {
		return fmt.Errorf("failed to drop trigger function: %w", err)
	}

	return nil
}

// DropAutomationTriggerWithLockTimeout drops the automation's trigger and its function in one
// transaction, which waits for contact_timeline no longer than CreateAutomationTrigger does and
// then fails, dropping nothing. DropAutomationTrigger waits as long as its context allows,
// which suits a pause; this suits undoing a failed install, which was bounded the same way.
func (r *AutomationRepository) DropAutomationTriggerWithLockTimeout(ctx context.Context, workspaceID, automationID string) error {
	// Validated before any statement is sent, as in DropAutomationTrigger.
	triggerName, err := service.AutomationTriggerName(automationID)
	if err != nil {
		return domain.NewTriggerConditionError(err.Error())
	}

	db, err := r.getDB(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to get database connection: %w", err)
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("failed to begin trigger transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, setTriggerLockTimeout); err != nil {
		return fmt.Errorf("failed to set lock_timeout: %w", err)
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("DROP TRIGGER IF EXISTS %s ON contact_timeline", triggerName)); err != nil {
		return fmt.Errorf("failed to drop trigger: %w", err)
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("DROP FUNCTION IF EXISTS %s()", triggerName)); err != nil {
		return fmt.Errorf("failed to drop trigger function: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit trigger drop: %w", err)
	}
	return nil
}

// Contact automation operations

// journeyContactEmail is the SQL expression of the email the contact of a journey holds now,
// journeys being the name or alias of contact_automations: a journey carries its contact's id.
// It is empty once the contact is gone, until the erasure deletes the journey.
func journeyContactEmail(journeys string) string {
	return "COALESCE((SELECT jc.email FROM contacts jc WHERE jc.id = " + journeys + ".contact_id), '')"
}

// contactAutomationColumns are the columns of a journey read from contact_automations, in
// scan order.
var contactAutomationColumns = []string{
	"id", "automation_id", "contact_id::text", journeyContactEmail("contact_automations") + " AS contact_email",
	"current_node_id", "status",
	"exit_reason", "entered_at", "scheduled_at", "context", "retry_count", "last_error",
	"last_retry_at", "max_retries",
}

// GetContactAutomation retrieves a contact automation by ID
func (r *AutomationRepository) GetContactAutomation(ctx context.Context, workspaceID, id string) (*domain.ContactAutomation, error) {
	return r.GetContactAutomationTx(ctx, nil, workspaceID, id)
}

// GetContactAutomationTx retrieves a contact automation by ID within a transaction
func (r *AutomationRepository) GetContactAutomationTx(ctx context.Context, tx *sql.Tx, workspaceID, id string) (*domain.ContactAutomation, error) {
	query, args, err := automationPsql.
		Select(contactAutomationColumns...).
		From("contact_automations").
		Where(sq.Eq{"id": id}).
		ToSql()
	if err != nil {
		return nil, fmt.Errorf("failed to build query: %w", err)
	}

	var queryer interface {
		QueryRowContext(ctx context.Context, query string, args ...interface{}) *sql.Row
	}
	if tx != nil {
		queryer = tx
	} else {
		db, err := r.getDB(ctx, workspaceID)
		if err != nil {
			return nil, fmt.Errorf("failed to get database connection: %w", err)
		}
		queryer = db
	}

	var ca domain.ContactAutomation
	var contextJSON []byte

	err = queryer.QueryRowContext(ctx, query, args...).Scan(
		&ca.ID, &ca.AutomationID, &ca.ContactID, &ca.ContactEmail, &ca.CurrentNodeID, &ca.Status,
		&ca.ExitReason, &ca.EnteredAt, &ca.ScheduledAt, &contextJSON, &ca.RetryCount, &ca.LastError,
		&ca.LastRetryAt, &ca.MaxRetries,
	)
	if err == sql.ErrNoRows {
		return nil, fmt.Errorf("%w: %s", domain.ErrContactAutomationNotFound, id)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get contact automation: %w", err)
	}

	if len(contextJSON) > 0 {
		if err := json.Unmarshal(contextJSON, &ca.Context); err != nil {
			return nil, fmt.Errorf("failed to unmarshal context: %w", err)
		}
	}

	return &ca, nil
}

// GetContactAutomationByContact retrieves the latest journey of a contact through an
// automation. The contact is designated by its id, or by the email it holds.
func (r *AutomationRepository) GetContactAutomationByContact(ctx context.Context, workspaceID, automationID, contact string) (*domain.ContactAutomation, error) {
	db, err := r.getDB(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to get database connection: %w", err)
	}

	// Contacts hold their email normalised.
	if !domain.IsContactID(contact) {
		contact = domain.NormalizeEmail(contact)
	}

	query, args, err := automationPsql.
		Select(contactAutomationColumns...).
		From("contact_automations").
		Where(sq.Eq{"automation_id": automationID}).
		Where(sq.Expr("contact_id = "+contactIDOf(contact, "?"), contact)).
		OrderBy("entered_at DESC").
		Limit(1).
		ToSql()
	if err != nil {
		return nil, fmt.Errorf("failed to build query: %w", err)
	}

	var ca domain.ContactAutomation
	var contextJSON []byte

	err = db.QueryRowContext(ctx, query, args...).Scan(
		&ca.ID, &ca.AutomationID, &ca.ContactID, &ca.ContactEmail, &ca.CurrentNodeID, &ca.Status,
		&ca.ExitReason, &ca.EnteredAt, &ca.ScheduledAt, &contextJSON, &ca.RetryCount, &ca.LastError,
		&ca.LastRetryAt, &ca.MaxRetries,
	)
	if err == sql.ErrNoRows {
		return nil, &domain.ErrNotFound{Entity: "contact_automation", ID: contact}
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get contact automation by contact: %w", err)
	}

	if len(contextJSON) > 0 {
		if err := json.Unmarshal(contextJSON, &ca.Context); err != nil {
			return nil, fmt.Errorf("failed to unmarshal context: %w", err)
		}
	}

	return &ca, nil
}

// ListContactAutomations retrieves contact automations with filtering
func (r *AutomationRepository) ListContactAutomations(ctx context.Context, workspaceID string, filter domain.ContactAutomationFilter) ([]*domain.ContactAutomation, int, error) {
	db, err := r.getDB(ctx, workspaceID)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to get database connection: %w", err)
	}

	// Build where clause
	whereClause := sq.And{}

	if filter.AutomationID != "" {
		whereClause = append(whereClause, sq.Eq{"automation_id": filter.AutomationID})
	}
	if filter.Contact != "" {
		// Contacts hold their email normalised.
		contact := filter.Contact
		if !domain.IsContactID(contact) {
			contact = domain.NormalizeEmail(contact)
		}
		whereClause = append(whereClause, sq.Expr("contact_id = "+contactIDOf(contact, "?"), contact))
	}
	if len(filter.Status) > 0 {
		statuses := make([]string, len(filter.Status))
		for i, s := range filter.Status {
			statuses[i] = string(s)
		}
		whereClause = append(whereClause, sq.Eq{"status": statuses})
	}
	if filter.ScheduledBy != nil {
		whereClause = append(whereClause, sq.LtOrEq{"scheduled_at": *filter.ScheduledBy})
	}

	// Count query
	countQuery, countArgs, err := automationPsql.
		Select("COUNT(*)").
		From("contact_automations").
		Where(whereClause).
		ToSql()
	if err != nil {
		return nil, 0, fmt.Errorf("failed to build count query: %w", err)
	}

	var count int
	if err := db.QueryRowContext(ctx, countQuery, countArgs...).Scan(&count); err != nil {
		return nil, 0, fmt.Errorf("failed to count contact automations: %w", err)
	}

	// Data query
	dataQuery := automationPsql.
		Select(contactAutomationColumns...).
		From("contact_automations").
		Where(whereClause).
		OrderBy("entered_at DESC")

	if filter.Limit > 0 {
		dataQuery = dataQuery.Limit(uint64(filter.Limit))
	}
	if filter.Offset > 0 {
		dataQuery = dataQuery.Offset(uint64(filter.Offset))
	}

	query, args, err := dataQuery.ToSql()
	if err != nil {
		return nil, 0, fmt.Errorf("failed to build query: %w", err)
	}

	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to list contact automations: %w", err)
	}
	defer rows.Close()

	var cas []*domain.ContactAutomation
	for rows.Next() {
		var ca domain.ContactAutomation
		var contextJSON []byte

		err := rows.Scan(
			&ca.ID, &ca.AutomationID, &ca.ContactID, &ca.ContactEmail, &ca.CurrentNodeID, &ca.Status,
			&ca.ExitReason, &ca.EnteredAt, &ca.ScheduledAt, &contextJSON, &ca.RetryCount, &ca.LastError,
			&ca.LastRetryAt, &ca.MaxRetries,
		)
		if err != nil {
			return nil, 0, fmt.Errorf("failed to scan contact automation row: %w", err)
		}

		if len(contextJSON) > 0 {
			if err := json.Unmarshal(contextJSON, &ca.Context); err != nil {
				return nil, 0, fmt.Errorf("failed to unmarshal context: %w", err)
			}
		}

		cas = append(cas, &ca)
	}

	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("error iterating contact automation rows: %w", err)
	}

	return cas, count, nil
}

// UpdateContactAutomation updates a contact automation
func (r *AutomationRepository) UpdateContactAutomation(ctx context.Context, workspaceID string, ca *domain.ContactAutomation) error {
	return r.UpdateContactAutomationTx(ctx, nil, workspaceID, ca)
}

// UpdateContactAutomationTx updates a contact automation within a transaction
func (r *AutomationRepository) UpdateContactAutomationTx(ctx context.Context, tx *sql.Tx, workspaceID string, ca *domain.ContactAutomation) error {
	contextJSON, err := json.Marshal(ca.Context)
	if err != nil {
		return fmt.Errorf("failed to marshal context: %w", err)
	}

	query, args, err := automationPsql.
		Update("contact_automations").
		Set("current_node_id", ca.CurrentNodeID).
		Set("status", ca.Status).
		Set("exit_reason", ca.ExitReason).
		Set("scheduled_at", ca.ScheduledAt).
		Set("context", contextJSON).
		Set("retry_count", ca.RetryCount).
		Set("last_error", ca.LastError).
		Set("last_retry_at", ca.LastRetryAt).
		Set("max_retries", ca.MaxRetries).
		Where(sq.Eq{"id": ca.ID}).
		ToSql()
	if err != nil {
		return fmt.Errorf("failed to build query: %w", err)
	}

	var execer interface {
		ExecContext(ctx context.Context, query string, args ...interface{}) (sql.Result, error)
	}
	if tx != nil {
		execer = tx
	} else {
		db, err := r.getDB(ctx, workspaceID)
		if err != nil {
			return fmt.Errorf("failed to get database connection: %w", err)
		}
		execer = db
	}

	result, err := execer.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("failed to update contact automation: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to get rows affected: %w", err)
	}
	if rowsAffected == 0 {
		return fmt.Errorf("contact automation not found: %s", ca.ID)
	}

	return nil
}

// claimedContactAutomationColumns are the columns a claim returns, in scan order.
const claimedContactAutomationColumns = `ca.id, ca.automation_id, ca.contact_id::text AS contact_id,
		       COALESCE((SELECT jc.email FROM contacts jc WHERE jc.id = ca.contact_id), '') AS contact_email,
		       ca.current_node_id, ca.status,
		       ca.exit_reason, ca.entered_at, ca.scheduled_at, ca.context, ca.retry_count, ca.last_error,
		       ca.last_retry_at, ca.max_retries`

// ClaimScheduledContactAutomations takes up to limit journeys due now (the database's clock)
// from live automations, oldest first, and claims them: in the same statement it moves their
// scheduled_at to NOW() + lease, so no other instance sees them as due until the lease ends.
// The row locks of FOR UPDATE SKIP LOCKED last until the claim is written, so two instances
// claiming at once get disjoint journeys. Each returned journey's ScheduledAt is its claim,
// the token RenewContactAutomationClaim compares. Paused automations' journeys are not taken:
// they stay frozen at their current step.
func (r *AutomationRepository) ClaimScheduledContactAutomations(ctx context.Context, workspaceID string, limit int, lease time.Duration) ([]*domain.ContactAutomation, error) {
	db, err := r.getDB(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to get database connection: %w", err)
	}

	query := `
		WITH picked AS (
			SELECT ca.id, ca.scheduled_at AS due_at
			FROM contact_automations ca
			JOIN automations a ON ca.automation_id = a.id
			WHERE ca.status = 'active'
			  AND ca.scheduled_at <= NOW()
			  AND a.status = 'live'
			  AND a.deleted_at IS NULL` + r.claimable + `
			ORDER BY ca.scheduled_at ASC
			LIMIT $1
			FOR UPDATE OF ca SKIP LOCKED
		), claimed AS (
			UPDATE contact_automations ca
			SET scheduled_at = NOW() + $2 * INTERVAL '1 millisecond'
			FROM picked
			WHERE ca.id = picked.id
			RETURNING ` + claimedContactAutomationColumns + `, picked.due_at
		)
		SELECT id, automation_id, contact_id, contact_email, current_node_id, status,
		       exit_reason, entered_at, scheduled_at, context, retry_count, last_error,
		       last_retry_at, max_retries
		FROM claimed
		ORDER BY due_at ASC
	`

	rows, err := db.QueryContext(ctx, query, limit, lease.Milliseconds())
	if err != nil {
		return nil, fmt.Errorf("failed to claim scheduled contact automations: %w", err)
	}
	defer rows.Close()

	var cas []*domain.ContactAutomation
	for rows.Next() {
		var ca domain.ContactAutomation
		var contextJSON []byte

		err := rows.Scan(
			&ca.ID, &ca.AutomationID, &ca.ContactID, &ca.ContactEmail, &ca.CurrentNodeID, &ca.Status,
			&ca.ExitReason, &ca.EnteredAt, &ca.ScheduledAt, &contextJSON, &ca.RetryCount, &ca.LastError,
			&ca.LastRetryAt, &ca.MaxRetries,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to scan contact automation row: %w", err)
		}

		// The claim has already moved this journey's scheduled_at: a context that does not
		// decode into an object (an array, a scalar) is read as none rather than failing the
		// claim, which would hold the whole batch until its lease ends.
		if len(contextJSON) > 0 {
			if err := json.Unmarshal(contextJSON, &ca.Context); err != nil {
				ca.Context = nil
			}
		}

		cas = append(cas, &ca)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating contact automation rows: %w", err)
	}

	return cas, nil
}

// ReleaseContactAutomationClaim makes a claimed journey due now, only while it is still active
// and still holds the claim token. A run that stops before a journey hands it back this way
// instead of leaving it to wait out its lease. It returns false when the journey was claimed
// again since, or ended.
func (r *AutomationRepository) ReleaseContactAutomationClaim(ctx context.Context, workspaceID, id string, token time.Time) (bool, error) {
	db, err := r.getDB(ctx, workspaceID)
	if err != nil {
		return false, fmt.Errorf("failed to get database connection: %w", err)
	}

	result, err := db.ExecContext(ctx, `
		UPDATE contact_automations
		SET scheduled_at = NOW()
		WHERE id = $1 AND status = 'active' AND scheduled_at = $2
	`, id, token)
	if err != nil {
		return false, fmt.Errorf("failed to release contact automation claim: %w", err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("failed to read released claim: %w", err)
	}
	return n == 1, nil
}

// RenewContactAutomationClaim extends a claim to NOW() + lease, only while the journey is
// still active and still holds the claim token (its scheduled_at as the claim set it), and
// returns the new token. It returns false when another instance claimed the journey since, when it ended, or
// when its workspace is being upgraded.
func (r *AutomationRepository) RenewContactAutomationClaim(ctx context.Context, workspaceID, id string, token time.Time, lease time.Duration) (time.Time, bool, error) {
	db, err := r.getDB(ctx, workspaceID)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("failed to get database connection: %w", err)
	}

	var renewed time.Time
	err = db.QueryRowContext(ctx, `
		UPDATE contact_automations
		SET scheduled_at = NOW() + $3 * INTERVAL '1 millisecond'
		WHERE id = $1 AND status = 'active' AND scheduled_at = $2`+r.claimable+`
		RETURNING scheduled_at
	`, id, token, lease.Milliseconds()).Scan(&renewed)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, fmt.Errorf("failed to renew contact automation claim: %w", err)
	}
	return renewed, true, nil
}

// ClaimScheduledContactAutomationsGlobal claims up to limit due journeys across all
// workspaces, an equal share from each in turn so that no workspace starves. Each workspace
// is asked only for what the batch still has room for, since a claimed journey left out of
// the batch would wait out its lease. A workspace that fails is skipped; its error is
// returned with the journeys claimed elsewhere.
func (r *AutomationRepository) ClaimScheduledContactAutomationsGlobal(ctx context.Context, limit int, lease time.Duration) ([]*domain.ContactAutomationWithWorkspace, error) {
	if r.workspaceRepo == nil {
		return nil, fmt.Errorf("workspace repository is required for global scheduling")
	}

	workspaces, err := r.workspaceRepo.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to get workspaces: %w", err)
	}

	if len(workspaces) == 0 || limit <= 0 {
		return nil, nil
	}

	perWorkspace := (limit / len(workspaces)) + 1

	var allContacts []*domain.ContactAutomationWithWorkspace
	var errs []error
	for _, ws := range workspaces {
		room := limit - len(allContacts)
		if room <= 0 {
			break
		}
		contacts, err := r.ClaimScheduledContactAutomations(ctx, ws.ID, min(perWorkspace, room), lease)
		if err != nil {
			errs = append(errs, fmt.Errorf("workspace %s: %w", ws.ID, err))
			continue
		}

		for _, ca := range contacts {
			allContacts = append(allContacts, &domain.ContactAutomationWithWorkspace{
				WorkspaceID:       ws.ID,
				ContactAutomation: *ca,
			})
		}
	}

	return allContacts, errors.Join(errs...)
}

// Node execution logging

// CreateNodeExecution creates a new node execution entry
func (r *AutomationRepository) CreateNodeExecution(ctx context.Context, workspaceID string, entry *domain.NodeExecution) error {
	return r.CreateNodeExecutionTx(ctx, nil, workspaceID, entry)
}

// CreateNodeExecutionTx creates a new node execution entry within a transaction
func (r *AutomationRepository) CreateNodeExecutionTx(ctx context.Context, tx *sql.Tx, workspaceID string, entry *domain.NodeExecution) error {
	if tx != nil {
		return insertNodeExecution(ctx, tx, entry)
	}
	db, err := r.getDB(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to get database connection: %w", err)
	}
	return insertNodeExecution(ctx, db, entry)
}

func insertNodeExecution(ctx context.Context, rows sendingRows, entry *domain.NodeExecution) error {
	outputJSON, err := json.Marshal(entry.Output)
	if err != nil {
		return fmt.Errorf("failed to marshal output: %w", err)
	}

	query, args, err := automationPsql.
		Insert("automation_node_executions").
		Columns(
			"id", "contact_automation_id", "automation_id", "node_id", "node_type", "action",
			"entered_at", "completed_at", "duration_ms", "output", "error",
		).
		Values(
			entry.ID, entry.ContactAutomationID, entry.AutomationID, entry.NodeID, entry.NodeType, entry.Action,
			entry.EnteredAt, entry.CompletedAt, entry.DurationMs, outputJSON, entry.Error,
		).
		ToSql()
	if err != nil {
		return fmt.Errorf("failed to build query: %w", err)
	}
	if _, err := rows.ExecContext(ctx, query, args...); err != nil {
		return fmt.Errorf("failed to create node execution: %w", err)
	}
	return nil
}

// GetNodeExecutions retrieves the node executions for a contact automation
func (r *AutomationRepository) GetNodeExecutions(ctx context.Context, workspaceID, contactAutomationID string) ([]*domain.NodeExecution, error) {
	db, err := r.getDB(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to get database connection: %w", err)
	}

	query, args, err := automationPsql.
		Select(
			"id", "contact_automation_id", "node_id", "node_type", "action",
			"entered_at", "completed_at", "duration_ms", "output", "error",
		).
		From("automation_node_executions").
		Where(sq.Eq{"contact_automation_id": contactAutomationID}).
		OrderBy("entered_at ASC").
		ToSql()
	if err != nil {
		return nil, fmt.Errorf("failed to build query: %w", err)
	}

	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("failed to get node executions: %w", err)
	}
	defer rows.Close()

	var entries []*domain.NodeExecution
	for rows.Next() {
		var entry domain.NodeExecution
		var outputJSON []byte

		err := rows.Scan(
			&entry.ID, &entry.ContactAutomationID, &entry.NodeID, &entry.NodeType, &entry.Action,
			&entry.EnteredAt, &entry.CompletedAt, &entry.DurationMs, &outputJSON, &entry.Error,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to scan node execution row: %w", err)
		}

		if len(outputJSON) > 0 {
			if err := json.Unmarshal(outputJSON, &entry.Output); err != nil {
				return nil, fmt.Errorf("failed to unmarshal output: %w", err)
			}
		}

		entries = append(entries, &entry)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating node execution rows: %w", err)
	}

	return entries, nil
}

// UpdateNodeExecution updates a node execution entry
func (r *AutomationRepository) UpdateNodeExecution(ctx context.Context, workspaceID string, entry *domain.NodeExecution) error {
	return r.UpdateNodeExecutionTx(ctx, nil, workspaceID, entry)
}

// UpdateNodeExecutionTx updates a node execution entry within a transaction
func (r *AutomationRepository) UpdateNodeExecutionTx(ctx context.Context, tx *sql.Tx, workspaceID string, entry *domain.NodeExecution) error {
	outputJSON, err := json.Marshal(entry.Output)
	if err != nil {
		return fmt.Errorf("failed to marshal output: %w", err)
	}

	query, args, err := automationPsql.
		Update("automation_node_executions").
		Set("action", entry.Action).
		Set("completed_at", entry.CompletedAt).
		Set("duration_ms", entry.DurationMs).
		Set("output", outputJSON).
		Set("error", entry.Error).
		Where(sq.Eq{"id": entry.ID}).
		ToSql()
	if err != nil {
		return fmt.Errorf("failed to build query: %w", err)
	}

	var execer interface {
		ExecContext(ctx context.Context, query string, args ...interface{}) (sql.Result, error)
	}
	if tx != nil {
		execer = tx
	} else {
		db, err := r.getDB(ctx, workspaceID)
		if err != nil {
			return fmt.Errorf("failed to get database connection: %w", err)
		}
		execer = db
	}

	result, err := execer.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("failed to update node execution: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to get rows affected: %w", err)
	}
	if rowsAffected == 0 {
		return fmt.Errorf("node execution not found: %s", entry.ID)
	}

	return nil
}

// Stats

// UpdateAutomationStats updates the stats for an automation
func (r *AutomationRepository) UpdateAutomationStats(ctx context.Context, workspaceID, automationID string, stats *domain.AutomationStats) error {
	return r.UpdateAutomationStatsTx(ctx, nil, workspaceID, automationID, stats)
}

// UpdateAutomationStatsTx updates the stats for an automation within a transaction
func (r *AutomationRepository) UpdateAutomationStatsTx(ctx context.Context, tx *sql.Tx, workspaceID, automationID string, stats *domain.AutomationStats) error {
	statsJSON, err := json.Marshal(stats)
	if err != nil {
		return fmt.Errorf("failed to marshal stats: %w", err)
	}

	query, args, err := automationPsql.
		Update("automations").
		Set("stats", statsJSON).
		Set("updated_at", time.Now().UTC()).
		Where(sq.Eq{"id": automationID, "workspace_id": workspaceID}).
		ToSql()
	if err != nil {
		return fmt.Errorf("failed to build query: %w", err)
	}

	var execer interface {
		ExecContext(ctx context.Context, query string, args ...interface{}) (sql.Result, error)
	}
	if tx != nil {
		execer = tx
	} else {
		db, err := r.getDB(ctx, workspaceID)
		if err != nil {
			return fmt.Errorf("failed to get database connection: %w", err)
		}
		execer = db
	}

	result, err := execer.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("failed to update automation stats: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to get rows affected: %w", err)
	}
	if rowsAffected == 0 {
		return fmt.Errorf("automation not found: %s", automationID)
	}

	return nil
}

// IncrementAutomationStat increments a single stat counter for an automation
// Valid stat names: enrolled, completed, exited, failed
func (r *AutomationRepository) IncrementAutomationStat(ctx context.Context, workspaceID, automationID, statName string) error {
	db, err := r.getDB(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to get database connection: %w", err)
	}

	// Validate stat name
	validStats := map[string]bool{
		"enrolled":  true,
		"completed": true,
		"exited":    true,
		"failed":    true,
	}
	if !validStats[statName] {
		return fmt.Errorf("invalid stat name: %s", statName)
	}

	// Use JSONB update to increment the specific stat
	query := fmt.Sprintf(`
		UPDATE automations
		SET stats = COALESCE(stats, '{}'::jsonb) ||
			jsonb_build_object('%s', COALESCE((stats->>'%s')::int, 0) + 1),
			updated_at = $1
		WHERE id = $2 AND workspace_id = $3
	`, statName, statName)

	result, err := db.ExecContext(ctx, query, time.Now().UTC(), automationID, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to increment automation stat: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to get rows affected: %w", err)
	}
	if rowsAffected == 0 {
		return fmt.Errorf("automation not found: %s", automationID)
	}

	return nil
}
