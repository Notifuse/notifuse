package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/lib/pq"

	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/database"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/pkg/crypto"
	pkgDatabase "github.com/Notifuse/notifuse/pkg/database"
)

const (
	// pgSyntaxErrorCode is PostgreSQL's syntax_error. DROP DATABASE ... WITH (FORCE)
	// was introduced in PostgreSQL 13; older servers reject it while parsing, so this
	// code tells us the statement never ran and a fallback is safe.
	pgSyntaxErrorCode = "42601"

	// dropDatabaseTimeout bounds the workspace database drop. It is deliberately
	// generous: DROP DATABASE marks the database invalid within milliseconds and
	// only clears that mark once it completes, so a deadline that fires mid-drop
	// produces exactly the unusable database this timeout is meant to avoid. The
	// drop also forces an immediate checkpoint, whose cost scales with the whole
	// server's dirty buffers rather than with the size of the workspace, so a busy
	// server can legitimately take far longer than the drop itself suggests. This
	// exists only to stop a wedged server from pinning a connection forever.
	dropDatabaseTimeout = 5 * time.Minute

	// deleteWorkspaceTimeout bounds the wait for a workspace deletion's name lock, and
	// then the deletion under it, each. Deletion is detached from the caller, and no
	// statement_timeout is configured server-side, so without this a system-database row
	// delete blocked on a lock would hold a connection from the small system pool
	// indefinitely. The lock's own bound counts from its grant, so the work under it
	// ends 30 seconds before that whatever the wait was, and the drop keeps its own,
	// more specific deadline.
	deleteWorkspaceTimeout = 10 * time.Minute

	// createWorkspaceTimeout bounds a workspace creation, which is detached from the
	// caller: a client disconnecting mid-way must not leave a database without its row.
	// Retrying an insert that failed, then cleaning up, run on bounds of their own in
	// database.CreateWorkspaceDatabase, and may take that much more, within the lock's.
	createWorkspaceTimeout = 5 * time.Minute
)

type workspaceRepository struct {
	systemDB          *sql.DB
	dbConfig          *config.DatabaseConfig
	secretKey         string
	connectionManager pkgDatabase.ConnectionManager

	// createWorkspaceDatabase creates the database and registers the workspace under
	// the name lock; nil means database.CreateWorkspaceDatabase. A seam for tests.
	createWorkspaceDatabase func(ctx context.Context, cfg *config.DatabaseConfig, workspaceID string, row func(ctx context.Context) (database.WorkspaceRow, error), insert database.WorkspaceInsert) error
	// workspaceDatabaseLock takes a workspace database's name lock; nil means
	// database.WithWorkspaceDatabaseLock. A seam for tests.
	workspaceDatabaseLock func(ctx context.Context, cfg *config.DatabaseConfig, dbName string, fn func(ctx context.Context, admin *sql.DB) error) error
}

func (r *workspaceRepository) createDatabase() func(ctx context.Context, cfg *config.DatabaseConfig, workspaceID string, row func(ctx context.Context) (database.WorkspaceRow, error), insert database.WorkspaceInsert) error {
	if r.createWorkspaceDatabase != nil {
		return r.createWorkspaceDatabase
	}
	return database.CreateWorkspaceDatabase
}

func (r *workspaceRepository) nameLock() func(ctx context.Context, cfg *config.DatabaseConfig, dbName string, fn func(ctx context.Context, admin *sql.DB) error) error {
	if r.workspaceDatabaseLock != nil {
		return r.workspaceDatabaseLock
	}
	return database.WithWorkspaceDatabaseLock
}

// NewWorkspaceRepository creates a new PostgreSQL workspace repository
func NewWorkspaceRepository(
	systemDB *sql.DB,
	dbConfig *config.DatabaseConfig,
	secretKey string,
	connectionManager pkgDatabase.ConnectionManager,
) domain.WorkspaceRepository {
	return &workspaceRepository{
		systemDB:          systemDB,
		dbConfig:          dbConfig,
		secretKey:         secretKey,
		connectionManager: connectionManager,
	}
}

// checkWorkspaceIDExists checks if a workspace with the given ID already exists
func (r *workspaceRepository) checkWorkspaceIDExists(ctx context.Context, id string) (bool, error) {
	var exists bool
	query := `SELECT EXISTS(SELECT 1 FROM workspaces WHERE id = $1)`
	err := r.systemDB.QueryRowContext(ctx, query, id).Scan(&exists)
	if err != nil {
		return false, err
	}
	return exists, nil
}

// Create creates a new workspace: its database, then its row, under the workspace's
// name lock (see database.CreateWorkspaceDatabase). It returns
// domain.ErrWorkspaceAlreadyExists for an ID a workspace has, and
// *domain.ErrWorkspaceDatabaseNotEmpty for an ID whose leftover database holds tables.
func (r *workspaceRepository) Create(ctx context.Context, workspace *domain.Workspace) error {
	// Detached from the caller: a disconnecting client must not cut the creation off
	// between the database and the row.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), createWorkspaceTimeout)
	defer cancel()

	// Fast path; the check that decides runs again inside the name lock.
	exists, err := r.checkWorkspaceIDExists(ctx, workspace.ID)
	if err != nil {
		return err
	}
	if exists {
		return domain.ErrWorkspaceAlreadyExists
	}

	// To the microsecond, as PostgreSQL stores it, so the stored row can be told for
	// this creation's own.
	now := time.Now().UTC().Truncate(time.Microsecond)
	workspace.CreatedAt = now
	workspace.UpdatedAt = now

	if err := workspace.BeforeSave(r.secretKey); err != nil {
		return err
	}

	settings, integrations, err := r.workspaceDocuments(workspace)
	if err != nil {
		return err
	}

	row := func(ctx context.Context) (database.WorkspaceRow, error) {
		return r.workspaceRow(ctx, workspace)
	}
	insert := database.WorkspaceInsert{
		DB:      r.systemDB,
		Columns: []string{"name", "settings", "integrations", "created_at", "updated_at"},
		Values:  []any{workspace.Name, settings, integrations, workspace.CreatedAt, workspace.UpdatedAt},
	}

	if err := r.createDatabase()(ctx, r.dbConfig, workspace.ID, row, insert); err != nil {
		return err
	}

	// A request may have named this ID just before it existed: drop the cached
	// "no such workspace" answer so the workspace is usable at once on this instance.
	r.connectionManager.ForgetUnknownWorkspace(workspace.ID)

	if err := workspace.AfterLoad(r.secretKey); err != nil {
		return err
	}

	return nil
}

// workspaceRow reports the row registered under workspace's ID: none, the one this
// creation inserted (told by its creation time, stamped to the microsecond the
// TIMESTAMP column keeps), or another's. A creation asks it under the name lock before
// its insert, where any row refuses the ID, and when its insert finds a row, where its
// own (an earlier attempt that committed) is a success.
func (r *workspaceRepository) workspaceRow(ctx context.Context, workspace *domain.Workspace) (database.WorkspaceRow, error) {
	var createdAt time.Time
	err := r.systemDB.QueryRowContext(ctx, `SELECT created_at FROM workspaces WHERE id = $1`, workspace.ID).Scan(&createdAt)
	if errors.Is(err, sql.ErrNoRows) {
		return database.WorkspaceRowAbsent, nil
	}
	if err != nil {
		return database.WorkspaceRowAbsent, err
	}
	if createdAt.Equal(workspace.CreatedAt) {
		return database.WorkspaceRowOurs, nil
	}
	return database.WorkspaceRowOther, nil
}

// workspaceDocuments marshals the settings and integrations of a workspace that went
// through BeforeSave, refusing a credential the workspace uses that the secret key does
// not open: once written, every load of the workspace would fail on it.
func (r *workspaceRepository) workspaceDocuments(workspace *domain.Workspace) ([]byte, []byte, error) {
	settings, err := json.Marshal(workspace.Settings)
	if err != nil {
		return nil, nil, err
	}
	integrations, err := json.Marshal(workspace.Integrations)
	if err != nil {
		return nil, nil, err
	}
	if err := domain.CheckStoredWorkspace(settings, integrations, r.secretKey); err != nil {
		if errors.Is(err, crypto.ErrUndecryptable) {
			return nil, nil, fmt.Errorf("%w: %v", domain.ErrStaleCredential, err)
		}
		return nil, nil, err
	}
	return settings, integrations, nil
}

func (r *workspaceRepository) GetByID(ctx context.Context, id string) (*domain.Workspace, error) {
	query := `
		SELECT id, name, settings, integrations, created_at, updated_at
		FROM workspaces
		WHERE id = $1
	`
	workspace, err := domain.ScanWorkspace(r.systemDB.QueryRowContext(ctx, query, id))
	if err == sql.ErrNoRows {
		return nil, &domain.ErrWorkspaceNotFound{WorkspaceID: id}
	}
	if err != nil {
		return nil, err
	}

	if err := workspace.AfterLoad(r.secretKey); err != nil {
		return nil, err
	}

	return workspace, nil
}

// GetWorkspaceByCustomDomain retrieves a workspace by custom domain hostname
func (r *workspaceRepository) GetWorkspaceByCustomDomain(ctx context.Context, hostname string) (*domain.Workspace, error) {
	// Query to find workspace where custom_endpoint_url contains the hostname
	// We need to extract the hostname from the URL and compare (case-insensitive)
	query := `
		SELECT id, name, settings, integrations, created_at, updated_at
		FROM workspaces
		WHERE settings->>'custom_endpoint_url' IS NOT NULL
		  AND settings->>'custom_endpoint_url' != ''
		  AND LOWER(
		      CASE 
		        WHEN settings->>'custom_endpoint_url' LIKE 'http://%' 
		          THEN SPLIT_PART(SPLIT_PART(settings->>'custom_endpoint_url', '://', 2), '/', 1)
		        WHEN settings->>'custom_endpoint_url' LIKE 'https://%'
		          THEN SPLIT_PART(SPLIT_PART(settings->>'custom_endpoint_url', '://', 2), '/', 1)
		        ELSE SPLIT_PART(settings->>'custom_endpoint_url', '/', 1)
		      END
		  ) = LOWER($1)
		LIMIT 1
	`

	workspace, err := domain.ScanWorkspace(r.systemDB.QueryRowContext(ctx, query, hostname))
	if err == sql.ErrNoRows {
		return nil, nil // Return nil without error when no workspace is found (not an error condition)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to query workspace by custom domain: %w", err)
	}

	if err := workspace.AfterLoad(r.secretKey); err != nil {
		return nil, fmt.Errorf("failed to decrypt workspace secrets: %w", err)
	}

	return workspace, nil
}

// ListCustomEndpoints returns the custom endpoint URL of every workspace that has one,
// keyed by workspace ID, as stored: callers compare hosts, which the URL alone does not
// normalise.
func (r *workspaceRepository) ListCustomEndpoints(ctx context.Context) (map[string]string, error) {
	rows, err := r.systemDB.QueryContext(ctx,
		`SELECT id, settings->>'custom_endpoint_url' FROM workspaces WHERE COALESCE(settings->>'custom_endpoint_url', '') != ''`)
	if err != nil {
		return nil, fmt.Errorf("failed to list custom endpoints: %w", err)
	}
	defer func() { _ = rows.Close() }()

	endpoints := make(map[string]string)
	for rows.Next() {
		var id, endpoint string
		if err := rows.Scan(&id, &endpoint); err != nil {
			return nil, fmt.Errorf("failed to scan custom endpoint: %w", err)
		}
		endpoints[id] = endpoint
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to list custom endpoints: %w", err)
	}
	return endpoints, nil
}

func (r *workspaceRepository) List(ctx context.Context) ([]*domain.Workspace, error) {
	query := `
		SELECT id, name, settings, integrations, created_at, updated_at
		FROM workspaces
		ORDER BY created_at DESC
	`
	rows, err := r.systemDB.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	// Initialize as an empty (non-nil) slice so an installation with no
	// workspaces serializes to `[]` rather than `null`. The root user hits
	// this path directly (see WorkspaceService.ListWorkspaces), and a null
	// value crashes the console which accesses `workspaces.length`.
	workspaces := []*domain.Workspace{}
	for rows.Next() {
		workspace, err := domain.ScanWorkspace(rows)
		if err != nil {
			return nil, err
		}
		if err := workspace.AfterLoad(r.secretKey); err != nil {
			return nil, err
		}
		workspaces = append(workspaces, workspace)
	}
	return workspaces, rows.Err()
}

// PatchIntegrationSESSettings merges patch into the SES settings of one integration.
//
// This exists because Update() marshals and writes the entire integrations array: two
// concurrent writers (a console edit and a background write of provisioned state, say) each
// read, modify and write the whole thing, so the last one wins and the other's change vanishes.
// Merging server-owned fields in a single statement removes that race for them, and skips the
// encryption round-trip Update() performs on every stored secret.
func (r *workspaceRepository) PatchIntegrationSESSettings(ctx context.Context, workspaceID string, integrationID string, patch map[string]interface{}) error {
	if len(patch) == 0 {
		return nil
	}

	encoded, err := json.Marshal(patch)
	if err != nil {
		return fmt.Errorf("failed to encode SES settings patch: %w", err)
	}

	// The integration is found by its ID in the row being updated: once the lock is obtained,
	// PostgreSQL computes this again from the last committed integrations, so that one deleted
	// meanwhile does not move the patch to its neighbour.
	const query = `
		UPDATE workspaces AS w
		SET integrations = (
				SELECT jsonb_agg(CASE WHEN e.elem ->> 'id' = $2
					THEN jsonb_set(e.elem, '{email_provider,ses}', COALESCE(e.elem -> 'email_provider' -> 'ses', '{}'::jsonb) || $3::jsonb, true)
					ELSE e.elem END ORDER BY e.position)
				FROM jsonb_array_elements(w.integrations) WITH ORDINALITY AS e(elem, position)
			),
			updated_at = $4
		WHERE w.id = $1 AND w.integrations @> jsonb_build_array(jsonb_build_object('id', $2::text))
	`

	result, err := r.systemDB.ExecContext(ctx, query, workspaceID, integrationID, encoded, time.Now().UTC())
	if err != nil {
		return fmt.Errorf("failed to patch SES settings: %w", err)
	}

	rows, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to read patch result: %w", err)
	}
	if rows == 0 {
		return fmt.Errorf("integration %s not found in workspace %s", integrationID, workspaceID)
	}

	return nil
}

// SetMCPSettings writes the workspace's MCP switch alone, with one statement, so it
// neither reads nor rewrites any other setting.
func (r *workspaceRepository) SetMCPSettings(ctx context.Context, workspaceID string, settings *domain.MCPSettings) error {
	doc, err := json.Marshal(settings)
	if err != nil {
		return err
	}
	result, err := r.systemDB.ExecContext(ctx, `
		UPDATE workspaces
		SET settings = jsonb_set(COALESCE(settings, '{}'::jsonb), '{mcp}', $2::jsonb), updated_at = $3
		WHERE id = $1
	`, workspaceID, doc, time.Now().UTC())
	if err != nil {
		return err
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if rows == 0 {
		return &domain.ErrWorkspaceNotFound{WorkspaceID: workspaceID}
	}
	return nil
}

// settingsKeepingDataRetention is the settings document Update writes, with the stored
// data_retention kept (or kept absent).
const settingsKeepingDataRetention = `(CASE WHEN workspaces.settings ? 'data_retention' THEN jsonb_set($2::jsonb, '{data_retention}', workspaces.settings->'data_retention') ELSE $2::jsonb - 'data_retention' END)`

// settingsKeepingBotProtection is settingsKeepingDataRetention with the stored
// bot_protection_integration_id kept (or kept absent) too.
const settingsKeepingBotProtection = `(CASE WHEN workspaces.settings ? 'bot_protection_integration_id' THEN jsonb_set(` + settingsKeepingDataRetention + `, '{bot_protection_integration_id}', workspaces.settings->'bot_protection_integration_id') ELSE ` + settingsKeepingDataRetention + ` - 'bot_protection_integration_id' END)`

// settingsKeepingSingleWriterKeys is settingsKeepingBotProtection with the stored
// company_custom_field_labels kept (or kept absent) too.
const settingsKeepingSingleWriterKeys = `(CASE WHEN workspaces.settings ? 'company_custom_field_labels' THEN jsonb_set(` + settingsKeepingBotProtection + `, '{company_custom_field_labels}', workspaces.settings->'company_custom_field_labels') ELSE ` + settingsKeepingBotProtection + ` - 'company_custom_field_labels' END)`

// SetCompanyCustomFieldLabels writes the labels of the companies' custom fields alone, in one
// statement, so it neither reads nor rewrites any other setting. An empty map removes them.
func (r *workspaceRepository) SetCompanyCustomFieldLabels(ctx context.Context, workspaceID string, labels map[string]string) error {
	var doc []byte
	if len(labels) > 0 {
		var err error
		if doc, err = json.Marshal(labels); err != nil {
			return err
		}
	}
	result, err := r.systemDB.ExecContext(ctx, `
		UPDATE workspaces
		SET settings = CASE WHEN $2::jsonb IS NULL THEN COALESCE(settings, '{}'::jsonb) - 'company_custom_field_labels'
			ELSE jsonb_set(COALESCE(settings, '{}'::jsonb), '{company_custom_field_labels}', $2::jsonb) END,
			updated_at = $3
		WHERE id = $1
	`, workspaceID, nullableJSON(doc), time.Now().UTC())
	if err != nil {
		return err
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if rows == 0 {
		return &domain.ErrWorkspaceNotFound{WorkspaceID: workspaceID}
	}
	return nil
}

// nullableJSON is nil for an empty document, so that $n::jsonb is NULL.
func nullableJSON(doc []byte) interface{} {
	if len(doc) == 0 {
		return nil
	}
	return string(doc)
}

// SetBotProtection writes the Turnstile integration that public sign-ups must pass, alone and
// in one statement, if integrationID is still a Turnstile integration of the workspace; an
// empty integrationID switches the protection off. It reports false when the integration is
// gone, so the caller does not select an integration that no longer exists.
func (r *workspaceRepository) SetBotProtection(ctx context.Context, workspaceID, integrationID string) (bool, error) {
	result, err := r.systemDB.ExecContext(ctx, `
		UPDATE workspaces
		SET settings = CASE WHEN $2::text = '' THEN COALESCE(settings, '{}'::jsonb) - 'bot_protection_integration_id'
			ELSE jsonb_set(COALESCE(settings, '{}'::jsonb), '{bot_protection_integration_id}', to_jsonb($2::text)) END,
			updated_at = $3
		WHERE id = $1
		  AND ($2::text = '' OR EXISTS (
			SELECT 1 FROM jsonb_array_elements(
				CASE WHEN jsonb_typeof(integrations) = 'array' THEN integrations ELSE '[]'::jsonb END
			) AS integration
			WHERE integration->>'id' = $2::text AND integration->>'type' = 'turnstile'
		  ))
	`, workspaceID, integrationID, time.Now().UTC())
	if err != nil {
		return false, err
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if rows > 0 {
		return true, nil
	}
	var exists bool
	if err := r.systemDB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM workspaces WHERE id = $1)`, workspaceID).Scan(&exists); err != nil {
		return false, err
	}
	if !exists {
		return false, &domain.ErrWorkspaceNotFound{WorkspaceID: workspaceID}
	}
	return false, nil
}

// SetDataRetentionSettings writes the workspace's data retention settings alone, if the
// stored ones are still at expectedRevision, and stamps the next revision. It reports false
// when another write came first: the caller reads again. Two saves, or a save and the
// worker applying a due change, cannot silently overwrite each other.
func (r *workspaceRepository) SetDataRetentionSettings(ctx context.Context, workspaceID string, expectedRevision int, settings *domain.DataRetentionSettings) (bool, error) {
	next := *settings
	next.Revision = expectedRevision + 1
	doc, err := json.Marshal(&next)
	if err != nil {
		return false, err
	}
	result, err := r.systemDB.ExecContext(ctx, `
		UPDATE workspaces
		SET settings = jsonb_set(COALESCE(settings, '{}'::jsonb), '{data_retention}', $2::jsonb), updated_at = $3
		WHERE id = $1 AND COALESCE((settings->'data_retention'->>'revision')::int, 0) = $4
	`, workspaceID, doc, time.Now().UTC(), expectedRevision)
	if err != nil {
		return false, err
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if rows == 0 {
		var exists bool
		if err := r.systemDB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM workspaces WHERE id = $1)`, workspaceID).Scan(&exists); err != nil {
			return false, err
		}
		if !exists {
			return false, &domain.ErrWorkspaceNotFound{WorkspaceID: workspaceID}
		}
		return false, nil
	}
	settings.Revision = next.Revision
	return true, nil
}

func (r *workspaceRepository) Update(ctx context.Context, workspace *domain.Workspace) error {
	return r.save(ctx, r.systemDB, workspace)
}

// Change reads the workspace under its lock, so that what it writes starts from the last committed values.
func (r *workspaceRepository) Change(ctx context.Context, id string, change func(*domain.Workspace) error) (*domain.Workspace, error) {
	tx, err := r.systemDB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return nil, fmt.Errorf("failed to begin transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	workspace, err := domain.ScanWorkspace(tx.QueryRowContext(ctx, `
		SELECT id, name, settings, integrations, created_at, updated_at
		FROM workspaces
		WHERE id = $1
		FOR NO KEY UPDATE
	`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, &domain.ErrWorkspaceNotFound{WorkspaceID: id}
	}
	if err != nil {
		return nil, fmt.Errorf("failed to read the workspace: %w", err)
	}
	if err := workspace.AfterLoad(r.secretKey); err != nil {
		return nil, err
	}
	if err := change(workspace); err != nil {
		return nil, err
	}
	if err := r.save(ctx, tx, workspace); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("failed to commit: %w", err)
	}
	return workspace, nil
}

// save writes the whole workspace, but the settings that have a writer of their own.
func (r *workspaceRepository) save(ctx context.Context, db interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}, workspace *domain.Workspace) error {
	workspace.UpdatedAt = time.Now().UTC()

	if err := workspace.BeforeSave(r.secretKey); err != nil {
		return err
	}

	settings, integrations, err := r.workspaceDocuments(workspace)
	if err != nil {
		return err
	}

	// Five settings have a single writer each, so a save made from a copy read earlier
	// keeps their stored values: dkim_keys (UpdateDKIMKeys), so that a settings save
	// cannot undo a key created, verified or downgraded meanwhile; mcp (SetMCPSettings),
	// so that it cannot switch MCP back on; data_retention (SetDataRetentionSettings), so
	// that it cannot undo a retention change or bring back a cancelled one;
	// bot_protection_integration_id (SetBotProtection), so that it cannot switch sign-up
	// protection back off or on; company_custom_field_labels (SetCompanyCustomFieldLabels),
	// so that it cannot bring back labels changed meanwhile. The row is re-read under its lock, so the values kept are
	// the last committed ones.
	query := `
		UPDATE workspaces
		SET name = $1,
			settings = CASE
				WHEN workspaces.settings ? 'dkim_keys'
					THEN jsonb_set(
						CASE WHEN workspaces.settings ? 'mcp' THEN jsonb_set(` + settingsKeepingSingleWriterKeys + `, '{mcp}', workspaces.settings->'mcp') ELSE ` + settingsKeepingSingleWriterKeys + ` - 'mcp' END,
						'{dkim_keys}', workspaces.settings->'dkim_keys', true)
				ELSE (CASE WHEN workspaces.settings ? 'mcp' THEN jsonb_set(` + settingsKeepingSingleWriterKeys + `, '{mcp}', workspaces.settings->'mcp') ELSE ` + settingsKeepingSingleWriterKeys + ` - 'mcp' END) - 'dkim_keys'
			END,
			integrations = $3, updated_at = $4
		WHERE id = $5
	`
	result, err := db.ExecContext(ctx, query,
		workspace.Name,
		settings,
		integrations,
		workspace.UpdatedAt,
		workspace.ID,
	)
	if err != nil {
		return err
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if rows == 0 {
		return &domain.ErrWorkspaceNotFound{WorkspaceID: workspace.ID}
	}

	if err := workspace.AfterLoad(r.secretKey); err != nil {
		return err
	}

	return nil
}

func (r *workspaceRepository) Delete(ctx context.Context, id string) error {
	// Dropping the database is irreversible and the system-database rows are cleaned
	// up afterwards, so the whole sequence has to survive the caller going away. If
	// only the drop were detached, a client disconnecting mid-request would leave the
	// workspace rows pointing at a database that no longer exists — and the next
	// request for that workspace would silently recreate it empty.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), deleteWorkspaceTimeout)
	defer cancel()

	dbName, err := database.WorkspaceDatabaseName(r.dbConfig.Prefix, id)
	if err != nil {
		return err
	}

	// Under the workspace's name lock: a request arriving meanwhile waits, then finds
	// the workspace gone and creates nothing, so the database cannot come back between
	// the drop and the row deletion.
	return r.nameLock()(ctx, r.dbConfig, dbName, func(lockCtx context.Context, _ *sql.DB) error {
		// The bound above covers the wait for the lock; the work under it is bounded by
		// the lock only, so the row deletion that must follow a drop is not cut short by
		// a long wait.
		workCtx, cancel := database.DetachedUnderLock(lockCtx, deleteWorkspaceTimeout)
		defer cancel()
		return r.deleteUnderLock(workCtx, id)
	})
}

// deleteUnderLock drops a workspace's database, then deletes its rows. The caller holds
// the workspace's name lock.
func (r *workspaceRepository) deleteUnderLock(ctx context.Context, id string) error {
	// Delete the workspace database first. Dropping is much likelier to fail than the
	// row cleanup below — it needs an exclusive lock and is refused while a prepared
	// transaction, an active replication slot or a backend it cannot terminate is
	// attached — so it goes first, where a failure aborts the whole operation without
	// having changed anything and the caller can simply retry.
	if err := r.dropWorkspaceDatabase(ctx, id); err != nil {
		return err
	}

	// The row deletions have to land together. Removing the memberships without
	// removing the workspace row leaves a workspace its owner can no longer see, and
	// therefore can no longer delete, with no way back short of direct database access.
	tx, err := r.systemDB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("failed to begin transaction deleting workspace %s: %w", id, err)
	}
	defer func() { _ = tx.Rollback() }()

	// Delete all user_workspaces entries for this workspace
	deleteUserWorkspacesQuery := `DELETE FROM user_workspaces WHERE workspace_id = $1`
	if _, err := tx.ExecContext(ctx, deleteUserWorkspacesQuery, id); err != nil {
		return fmt.Errorf("failed to delete memberships of workspace %s: %w", id, err)
	}

	// Delete all workspace invitations for this workspace
	deleteInvitationsQuery := `DELETE FROM workspace_invitations WHERE workspace_id = $1`
	if _, err := tx.ExecContext(ctx, deleteInvitationsQuery, id); err != nil {
		return fmt.Errorf("failed to delete invitations of workspace %s: %w", id, err)
	}

	// Then delete the workspace record
	query := `DELETE FROM workspaces WHERE id = $1`
	result, err := tx.ExecContext(ctx, query, id)
	if err != nil {
		return fmt.Errorf("failed to delete workspace %s: %w", id, err)
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to read rows affected deleting workspace %s: %w", id, err)
	}
	if rows == 0 {
		return &domain.ErrWorkspaceNotFound{WorkspaceID: id}
	}

	// And its tasks, after the row. WorkspaceService.DeleteWorkspace deleted them before the
	// database was dropped, but a restore of the permanent tasks (TaskRepository.
	// RestorePermanentTasks) running since then can have created them again; a later one waits
	// for the row lock taken above and then no longer sees the workspace.
	if _, err := tx.ExecContext(ctx, `DELETE FROM tasks WHERE workspace_id = $1`, id); err != nil {
		return fmt.Errorf("failed to delete tasks of workspace %s: %w", id, err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit deletion of workspace %s: %w", id, err)
	}

	return nil
}

// GetConnection returns a connection to the workspace database
func (r *workspaceRepository) GetConnection(ctx context.Context, workspaceID string) (*sql.DB, error) {
	return r.connectionManager.GetWorkspaceConnection(ctx, workspaceID)
}

// GetSystemConnection returns a connection to the system database
func (r *workspaceRepository) GetSystemConnection(ctx context.Context) (*sql.DB, error) {
	return r.systemDB, nil
}

// WithWorkspaceTransaction executes a function within a database transaction
func (r *workspaceRepository) WithWorkspaceTransaction(ctx context.Context, workspaceID string, fn func(*sql.Tx) error) error {
	// Get the workspace database connection
	workspaceDB, err := r.GetConnection(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to get workspace connection: %w", err)
	}

	// Begin a transaction
	tx, err := workspaceDB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("failed to begin transaction: %w", err)
	}

	// Defer rollback - this will be a no-op if we successfully commit
	defer func() { _ = tx.Rollback() }()

	// Execute the provided function with the transaction
	if err := fn(tx); err != nil {
		return err
	}

	// Commit the transaction
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit transaction: %w", err)
	}

	return nil
}

// dropWorkspaceDatabase drops a workspace's database, on the system database's
// connection. The caller holds the workspace's name lock.
func (r *workspaceRepository) dropWorkspaceDatabase(ctx context.Context, workspaceID string) error {
	// The name the database was created under, as written: it is created quoted.
	dbName, err := database.WorkspaceDatabaseName(r.dbConfig.Prefix, workspaceID)
	if err != nil {
		return err
	}
	quotedDBName := pq.QuoteIdentifier(dbName)

	// Close the workspace connection pool
	if err := r.connectionManager.CloseWorkspaceConnection(workspaceID); err != nil {
		// Log error but continue with database deletion
		fmt.Printf("Warning: failed to close workspace connection: %v\n", err)
	}

	// An aborted DROP DATABASE can leave the database marked invalid in place: it
	// then rejects every connection and is not recreated automatically, so only a
	// manual drop recovers it. Detach from the caller's context so a disconnecting
	// client cannot cancel the drop midway.
	// The drop also ends before the name lock the caller holds.
	dropCtx, cancel := database.DetachedUnderLock(ctx, dropDatabaseTimeout)
	defer cancel()

	// WITH (FORCE) terminates the remaining backends and drops the database as one
	// operation, which closes the race where a connection is re-established between
	// terminating backends and dropping.
	dropQuery := fmt.Sprintf("DROP DATABASE IF EXISTS %s WITH (FORCE)", quotedDBName)
	_, err = r.systemDB.ExecContext(dropCtx, dropQuery)
	if err == nil {
		return nil
	}

	// PostgreSQL below 13 rejects WITH (FORCE) while parsing, so nothing ran and it
	// is safe to retry the pre-13 way.
	var pqErr *pq.Error
	if errors.As(err, &pqErr) && string(pqErr.Code) == pgSyntaxErrorCode {
		if fallbackErr := r.dropDatabaseWithoutForce(dropCtx, dbName, quotedDBName); fallbackErr != nil {
			return fmt.Errorf("failed to drop workspace database %s (server predates WITH (FORCE)): %w", dbName, fallbackErr)
		}
		return nil
	}

	return fmt.Errorf("failed to drop workspace database %s: %w", dbName, err)
}

// dropDatabaseWithoutForce drops a workspace database on PostgreSQL servers that
// predate DROP DATABASE ... WITH (FORCE), by terminating the remaining backends
// first. This leaves a window in which a new connection can block the drop; the
// caller is expected to surface the resulting error.
func (r *workspaceRepository) dropDatabaseWithoutForce(ctx context.Context, dbName, quotedDBName string) error {
	terminateQuery := `
		SELECT pg_terminate_backend(pid)
		FROM pg_stat_activity
		WHERE datname = $1
		AND pid <> pg_backend_pid()`
	if _, err := r.systemDB.ExecContext(ctx, terminateQuery, dbName); err != nil {
		return err
	}

	dropQuery := fmt.Sprintf("DROP DATABASE IF EXISTS %s", quotedDBName)
	if _, err := r.systemDB.ExecContext(ctx, dropQuery); err != nil {
		return err
	}

	return nil
}

func (r *workspaceRepository) AddUserToWorkspace(ctx context.Context, userWorkspace *domain.UserWorkspace) error {
	return upsertUserWorkspaceRow(ctx, r.systemDB, userWorkspace)
}

// upsertUserWorkspaceRow writes a membership. Shared by AddUserToWorkspace and
// by the OAuth repository, which creates an API key in the transaction of its
// grant.
func upsertUserWorkspaceRow(ctx context.Context, exec sqlExecer, userWorkspace *domain.UserWorkspace) error {
	query := `
		INSERT INTO user_workspaces (user_id, workspace_id, role, permissions, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (user_id, workspace_id) DO UPDATE
		SET role = $3, permissions = $4, updated_at = $6
	`
	_, err := exec.ExecContext(ctx, query,
		userWorkspace.UserID,
		userWorkspace.WorkspaceID,
		userWorkspace.Role,
		userWorkspace.Permissions,
		userWorkspace.CreatedAt,
		userWorkspace.UpdatedAt,
	)
	if err != nil {
		return fmt.Errorf("failed to add user to workspace: %w", err)
	}
	return nil
}

func (r *workspaceRepository) RemoveUserFromWorkspace(ctx context.Context, userID string, workspaceID string) error {
	query := `DELETE FROM user_workspaces WHERE user_id = $1 AND workspace_id = $2`
	result, err := r.systemDB.ExecContext(ctx, query, userID, workspaceID)
	if err != nil {
		return fmt.Errorf("failed to remove user from workspace: %w", err)
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to get affected rows: %w", err)
	}
	if rows == 0 {
		return fmt.Errorf("user is not a member of the workspace")
	}
	return nil
}

func (r *workspaceRepository) GetUserWorkspaces(ctx context.Context, userID string) ([]*domain.UserWorkspace, error) {
	query := `
		SELECT user_id, workspace_id, role, permissions, created_at, updated_at
		FROM user_workspaces
		WHERE user_id = $1
	`
	rows, err := r.systemDB.QueryContext(ctx, query, userID)
	if err != nil {
		return nil, fmt.Errorf("failed to get user workspaces: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var userWorkspaces []*domain.UserWorkspace
	for rows.Next() {
		var uw domain.UserWorkspace
		err := rows.Scan(&uw.UserID, &uw.WorkspaceID, &uw.Role, &uw.Permissions, &uw.CreatedAt, &uw.UpdatedAt)
		if err != nil {
			return nil, fmt.Errorf("failed to scan user workspace: %w", err)
		}
		userWorkspaces = append(userWorkspaces, &uw)
	}
	return userWorkspaces, rows.Err()
}

func (r *workspaceRepository) GetUserWorkspace(ctx context.Context, userID string, workspaceID string) (*domain.UserWorkspace, error) {
	query := `
		SELECT user_id, workspace_id, role, permissions, created_at, updated_at
		FROM user_workspaces
		WHERE user_id = $1 AND workspace_id = $2
	`
	var uw domain.UserWorkspace
	err := r.systemDB.QueryRowContext(ctx, query, userID, workspaceID).Scan(
		&uw.UserID, &uw.WorkspaceID, &uw.Role, &uw.Permissions, &uw.CreatedAt, &uw.UpdatedAt,
	)
	if err == sql.ErrNoRows {
		return nil, domain.ErrUserNotInWorkspace
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get user workspace: %w", err)
	}
	return &uw, nil
}

// UpdateUserWorkspacePermissions updates the permissions for a user in a workspace
func (r *workspaceRepository) UpdateUserWorkspacePermissions(ctx context.Context, userWorkspace *domain.UserWorkspace) error {
	query := `
		UPDATE user_workspaces 
		SET permissions = $1, updated_at = $2
		WHERE user_id = $3 AND workspace_id = $4
	`
	_, err := r.systemDB.ExecContext(
		ctx, query,
		userWorkspace.Permissions,
		time.Now(),
		userWorkspace.UserID,
		userWorkspace.WorkspaceID,
	)
	if err != nil {
		return fmt.Errorf("failed to update user workspace permissions: %w", err)
	}
	return nil
}

// CreateInvitation creates a new workspace invitation or updates an existing one.
//
// An existing row for the address, pending or expired, keeps its id and created_at, and
// both are written back onto invitation: the caller signs the invitation link with
// invitation.ID, so keeping the freshly generated id would mail a link to a row that
// does not exist.
func (r *workspaceRepository) CreateInvitation(ctx context.Context, invitation *domain.WorkspaceInvitation) error {
	query := `
		INSERT INTO workspace_invitations (id, workspace_id, inviter_id, email, permissions, expires_at, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT (workspace_id, email) DO UPDATE SET
			inviter_id = EXCLUDED.inviter_id,
			permissions = EXCLUDED.permissions,
			expires_at = EXCLUDED.expires_at,
			updated_at = EXCLUDED.updated_at
		RETURNING id, created_at
	`
	err := r.systemDB.QueryRowContext(
		ctx,
		query,
		invitation.ID,
		invitation.WorkspaceID,
		invitation.InviterID,
		invitation.Email,
		invitation.Permissions,
		invitation.ExpiresAt,
		invitation.CreatedAt,
		invitation.UpdatedAt,
	).Scan(&invitation.ID, &invitation.CreatedAt)
	if err != nil {
		return fmt.Errorf("failed to create or update invitation: %w", err)
	}
	return nil
}

// GetInvitationByID retrieves a workspace invitation by its ID
func (r *workspaceRepository) GetInvitationByID(ctx context.Context, id string) (*domain.WorkspaceInvitation, error) {
	query := `
		SELECT id, workspace_id, inviter_id, email, permissions, expires_at, created_at, updated_at
		FROM workspace_invitations
		WHERE id = $1
	`
	var invitation domain.WorkspaceInvitation
	err := r.systemDB.QueryRowContext(ctx, query, id).Scan(
		&invitation.ID,
		&invitation.WorkspaceID,
		&invitation.InviterID,
		&invitation.Email,
		&invitation.Permissions,
		&invitation.ExpiresAt,
		&invitation.CreatedAt,
		&invitation.UpdatedAt,
	)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, domain.ErrInvitationNotFound
		}
		return nil, err
	}
	return &invitation, nil
}

// GetInvitationByEmail retrieves the workspace's invitation for email, expired or not,
// matched case-insensitively — invitations keep the address as the owner typed it. When case
// variants coexist it returns the most recently sent. No invitation is ErrInvitationNotFound.
func (r *workspaceRepository) GetInvitationByEmail(ctx context.Context, workspaceID, email string) (*domain.WorkspaceInvitation, error) {
	query := `
		SELECT id, workspace_id, inviter_id, email, permissions, expires_at, created_at, updated_at
		FROM workspace_invitations
		WHERE workspace_id = $1 AND LOWER(email) = LOWER($2)
		ORDER BY updated_at DESC
		LIMIT 1
	`
	var invitation domain.WorkspaceInvitation
	err := r.systemDB.QueryRowContext(ctx, query, workspaceID, email).Scan(
		&invitation.ID,
		&invitation.WorkspaceID,
		&invitation.InviterID,
		&invitation.Email,
		&invitation.Permissions,
		&invitation.ExpiresAt,
		&invitation.CreatedAt,
		&invitation.UpdatedAt,
	)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, domain.ErrInvitationNotFound
		}
		return nil, err
	}
	return &invitation, nil
}

// GetWorkspaceInvitations retrieves all workspace invitations for a specific workspace
func (r *workspaceRepository) GetWorkspaceInvitations(ctx context.Context, workspaceID string) ([]*domain.WorkspaceInvitation, error) {
	query := `
		SELECT id, workspace_id, inviter_id, email, permissions, expires_at, created_at, updated_at
		FROM workspace_invitations
		WHERE workspace_id = $1
		ORDER BY created_at DESC
	`
	rows, err := r.systemDB.QueryContext(ctx, query, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to get workspace invitations: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var invitations []*domain.WorkspaceInvitation
	for rows.Next() {
		var invitation domain.WorkspaceInvitation
		err := rows.Scan(
			&invitation.ID,
			&invitation.WorkspaceID,
			&invitation.InviterID,
			&invitation.Email,
			&invitation.Permissions,
			&invitation.ExpiresAt,
			&invitation.CreatedAt,
			&invitation.UpdatedAt,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to scan workspace invitation: %w", err)
		}
		invitations = append(invitations, &invitation)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating workspace invitations rows: %w", err)
	}

	return invitations, nil
}

// DeleteInvitation deletes a workspace invitation by its ID
func (r *workspaceRepository) DeleteInvitation(ctx context.Context, id string) error {
	query := `DELETE FROM workspace_invitations WHERE id = $1`
	result, err := r.systemDB.ExecContext(ctx, query, id)
	if err != nil {
		return fmt.Errorf("failed to delete invitation: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to get rows affected: %w", err)
	}

	if rowsAffected == 0 {
		return fmt.Errorf("invitation not found")
	}

	return nil
}

// DeleteInvitationByEmail deletes the workspace's invitations for email, matched
// case-insensitively. Deleting nothing is not an error: callers clear the invitations of an
// address they have just seated, and most such addresses never had one.
func (r *workspaceRepository) DeleteInvitationByEmail(ctx context.Context, workspaceID, email string) error {
	query := `DELETE FROM workspace_invitations WHERE workspace_id = $1 AND LOWER(email) = LOWER($2)`
	if _, err := r.systemDB.ExecContext(ctx, query, workspaceID, email); err != nil {
		return fmt.Errorf("failed to delete invitation by email: %w", err)
	}
	return nil
}

// ListPendingInvitationsForEmail returns the live invitations addressed to email, matched
// case-insensitively because invitations keep the address as the owner typed it. One per
// workspace — the most recently sent — with the workspace's name and the inviter's name
// (their email when they set none), ordered by workspace name.
func (r *workspaceRepository) ListPendingInvitationsForEmail(ctx context.Context, email string) ([]*domain.PendingInvitation, error) {
	query := `
		SELECT id, workspace_id, workspace_name, inviter_name, expires_at FROM (
			SELECT DISTINCT ON (i.workspace_id)
				i.id, i.workspace_id, w.name AS workspace_name,
				COALESCE(NULLIF(u.name, ''), u.email, '') AS inviter_name,
				i.expires_at
			FROM workspace_invitations i
			JOIN workspaces w ON w.id = i.workspace_id
			LEFT JOIN users u ON u.id = i.inviter_id
			WHERE LOWER(i.email) = LOWER($1) AND i.expires_at > NOW() AT TIME ZONE 'UTC'
			ORDER BY i.workspace_id, i.updated_at DESC
		) pending
		ORDER BY workspace_name, workspace_id
	`
	rows, err := r.systemDB.QueryContext(ctx, query, email)
	if err != nil {
		return nil, fmt.Errorf("failed to list pending invitations: %w", err)
	}
	defer func() { _ = rows.Close() }()

	invitations := []*domain.PendingInvitation{}
	for rows.Next() {
		var invitation domain.PendingInvitation
		if err := rows.Scan(
			&invitation.ID,
			&invitation.WorkspaceID,
			&invitation.WorkspaceName,
			&invitation.InviterName,
			&invitation.ExpiresAt,
		); err != nil {
			return nil, fmt.Errorf("failed to scan pending invitation: %w", err)
		}
		invitations = append(invitations, &invitation)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating pending invitations: %w", err)
	}
	return invitations, nil
}

// IsUserWorkspaceMember checks if a user is a member of a workspace
func (r *workspaceRepository) IsUserWorkspaceMember(ctx context.Context, userID, workspaceID string) (bool, error) {
	query := `
		SELECT COUNT(*)
		FROM user_workspaces
		WHERE user_id = $1 AND workspace_id = $2
	`
	var count int
	err := r.systemDB.QueryRowContext(ctx, query, userID, workspaceID).Scan(&count)
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

// CountWorkspaceMembersAndInvitations returns the count of current human members
// plus non-expired pending invitations. API key users are excluded from the count.
//
// The invitations addressed to excludeEmail are left out: they are the seat a resend
// refreshes or an acceptance converts, so callers compare the result with MAX_USERS
// directly. The address is matched case-insensitively — invitations keep it as the owner
// typed it — and "" leaves out none. expires_at holds UTC wall-clock time in a column
// without a time zone, so it is compared with NOW() at UTC — a bare NOW() would be read in
// the session's TimeZone and shift every expiry by its offset.
func (r *workspaceRepository) CountWorkspaceMembersAndInvitations(ctx context.Context, workspaceID, excludeEmail string) (int, error) {
	query := `
		SELECT
			(SELECT COUNT(*) FROM user_workspaces uw JOIN users u ON uw.user_id = u.id WHERE uw.workspace_id = $1 AND u.type != 'api_key') +
			(SELECT COUNT(*) FROM workspace_invitations WHERE workspace_id = $1 AND LOWER(email) <> LOWER($2) AND expires_at > NOW() AT TIME ZONE 'UTC')
	`
	var count int
	err := r.systemDB.QueryRowContext(ctx, query, workspaceID, excludeEmail).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("failed to count workspace members and invitations: %w", err)
	}
	return count, nil
}

// CountWorkspaces returns the total number of workspaces in the system.
func (r *workspaceRepository) CountWorkspaces(ctx context.Context) (int, error) {
	var count int
	err := r.systemDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM workspaces").Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("failed to count workspaces: %w", err)
	}
	return count, nil
}

// GetWorkspaceUsersWithEmail returns all users for a workspace including email information
func (r *workspaceRepository) GetWorkspaceUsersWithEmail(ctx context.Context, workspaceID string) ([]*domain.UserWorkspaceWithEmail, error) {
	query := `
		SELECT uw.user_id, uw.workspace_id, uw.role, uw.permissions, uw.created_at, uw.updated_at, u.email, u.type, u.language, COALESCE(u.name, '')
		FROM user_workspaces uw
		JOIN users u ON uw.user_id = u.id
		WHERE uw.workspace_id = $1
	`
	rows, err := r.systemDB.QueryContext(ctx, query, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to get workspace users with email: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var userWorkspaces []*domain.UserWorkspaceWithEmail
	for rows.Next() {
		var uw domain.UserWorkspaceWithEmail
		err := rows.Scan(
			&uw.UserID,
			&uw.WorkspaceID,
			&uw.Role,
			&uw.Permissions,
			&uw.CreatedAt,
			&uw.UpdatedAt,
			&uw.Email,
			&uw.Type,
			&uw.Language,
			&uw.Name,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to scan user workspace with email: %w", err)
		}
		userWorkspaces = append(userWorkspaces, &uw)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating workspace users rows: %w", err)
	}

	return userWorkspaces, nil
}
