//go:build integration
// +build integration

package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/app"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/migrations"
	"github.com/Notifuse/notifuse/internal/service"
	"github.com/Notifuse/notifuse/tests/testutil"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestJSONPathFiltersMigration upgrades a workspace whose segments and automation trigger still
// hold what the builder compiled before 44.0: a value inside a custom JSON column read as its
// JSON text (custom_json_1['plan']::text), quotes included. A text « equals » on it never matched, « not
// equals » always did, and a JSON date never converted in an entry condition.
//
// The compiled SQL is frozen where it is stored (segments.generated_sql, the trigger's function
// body), so the fixed builder reaches it only through the upgrade: v44 no longer recompiles,
// and v46, which runs after it, recompiles every segment for contacts keyed by id, marks it for
// a rebuild, and rebuilds every automation trigger.
func TestJSONPathFiltersMigration(t *testing.T) {
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	defer testutil.CleanupTestEnvironment()

	suite := testutil.NewIntegrationTestSuite(t, func(cfg *config.Config) testutil.AppInterface {
		return app.NewApp(cfg)
	})
	defer suite.Cleanup()

	client := suite.APIClient
	factory := suite.DataFactory
	bg := context.Background()

	user, err := factory.CreateUser()
	require.NoError(t, err)
	workspace, db := newV45Workspace(t, suite)
	require.NoError(t, factory.AddUserToWorkspace(user.ID, workspace.ID, "owner"))
	require.NoError(t, client.Login(user.Email, "password"))
	client.SetWorkspaceID(workspace.ID)

	tag := strings.ReplaceAll(uuid.New().String(), "-", "")[:8]

	// --- contacts, as 45 stored them ----------------------------------------------------

	withJSON := func(t *testing.T, name, value string) string {
		t.Helper()
		email := fmt.Sprintf("jsonpath-%s-%s@example.com", name, tag)
		insertV45Contact(t, db, email)
		_, err := db.ExecContext(bg, `UPDATE contacts SET custom_json_1 = $2::jsonb WHERE email = $1`, email, value)
		require.NoError(t, err)
		return email
	}
	gold := withJSON(t, "gold", `{"plan":"gold"}`)
	silver := withJSON(t, "silver", `{"plan":"silver"}`)

	// --- segments holding the old SQL ---------------------------------------------------

	planTree := func(operator string) *domain.TreeNode {
		return &domain.TreeNode{
			Kind: "leaf",
			Leaf: &domain.TreeNodeLeaf{
				Source: "contacts",
				Contact: &domain.ContactCondition{Filters: []*domain.DimensionFilter{{
					FieldName:    "custom_json_1",
					FieldType:    "string",
					Operator:     operator,
					JSONPath:     []string{"plan"},
					StringValues: []string{"gold"},
				}}},
			},
		}
	}
	// What the builder compiled before 44.0, for contacts keyed by email: nothing generates it
	// any more.
	oldForm := func(sql string) string {
		old := strings.ReplaceAll(sql, "(custom_json_1['plan'] #>> '{}')", "custom_json_1['plan']::text")
		return strings.Replace(old, "SELECT id FROM contacts", "SELECT email FROM contacts", 1)
	}
	insertOldSegment := func(t *testing.T, id, operator string) {
		t.Helper()
		tree := planTree(operator)
		current, args, err := service.NewQueryBuilder().BuildSQL(tree)
		require.NoError(t, err)
		old := oldForm(current)
		require.NotContains(t, old, "#>>", "the old form must read the JSON text")
		require.Contains(t, old, "SELECT email FROM contacts", "the old form must select the email")
		treeJSON, err := json.Marshal(tree)
		require.NoError(t, err)
		argsJSON, err := json.Marshal(args)
		require.NoError(t, err)
		_, err = db.ExecContext(bg, `
			INSERT INTO segments (id, name, color, tree, timezone, version, status, generated_sql, generated_args, db_created_at, db_updated_at)
			VALUES ($1, $1, '#1677ff', $2, 'UTC', 1, 'active', $3, $4, NOW(), NOW())`,
			id, treeJSON, old, argsJSON)
		require.NoError(t, err)
	}
	equalsID := "jpeq" + tag
	notEqualsID := "jpne" + tag
	insertOldSegment(t, equalsID, "equals")
	insertOldSegment(t, notEqualsID, "not_equals")

	// storedMembers runs a segment's stored query, as a build does, over this test's contacts.
	// key is the column the stored query selects: email before 46, id after.
	storedMembers := func(t *testing.T, id, key string) []string {
		t.Helper()
		var sqlText string
		var argsJSON []byte
		require.NoError(t, db.QueryRowContext(bg, `SELECT generated_sql, generated_args FROM segments WHERE id = $1`, id).
			Scan(&sqlText, &argsJSON))
		var args []interface{}
		require.NoError(t, json.Unmarshal(argsJSON, &args))
		rows, err := db.QueryContext(bg, `SELECT email FROM contacts WHERE `+key+` IN (`+sqlText+`)`, args...)
		require.NoError(t, err, "stored query: %s", sqlText)
		defer rows.Close()
		var emails []string
		for rows.Next() {
			var email string
			require.NoError(t, rows.Scan(&email))
			if email == gold || email == silver {
				emails = append(emails, email)
			}
		}
		require.NoError(t, rows.Err())
		sort.Strings(emails)
		return emails
	}
	recomputeAfter := func(t *testing.T, id string) *time.Time {
		t.Helper()
		var at *time.Time
		require.NoError(t, db.QueryRowContext(bg, `SELECT recompute_after FROM segments WHERE id = $1`, id).Scan(&at))
		return at
	}

	// The defect, as stored: « equals gold » matches nobody, « not equals gold » everybody, and
	// the memberships say so.
	require.Empty(t, storedMembers(t, equalsID, "email"))
	require.Equal(t, sortedPair(gold, silver), storedMembers(t, notEqualsID, "email"))
	for _, email := range []string{gold, silver} {
		_, err := db.ExecContext(bg, `
			INSERT INTO contact_segments (email, segment_id, version, matched_at, computed_at)
			VALUES ($1, $2, 1, NOW(), NOW())`, email, notEqualsID)
		require.NoError(t, err)
	}

	// --- an automation whose trigger holds the old body --------------------------------

	automationID := "jsondate" + tag
	conditions := map[string]interface{}{
		"kind": "leaf",
		"leaf": map[string]interface{}{
			"source": "contacts",
			"contact": map[string]interface{}{"filters": []map[string]interface{}{{
				"field_name": "custom_json_1", "field_type": "time", "operator": "after_date",
				"json_path": []string{"renewed_at"}, "string_values": []string{"2026-01-01T00:00:00Z"},
			}}},
		},
	}
	insertV45Automation(t, db, workspace.ID, automationID, "",
		map[string]interface{}{"event_kind": "email.clicked", "frequency": "once", "conditions": conditions},
		"n1", []map[string]interface{}{{"id": "n1", "automation_id": automationID, "type": "trigger",
			"config": map[string]interface{}{}, "position": map[string]interface{}{"x": 0, "y": 0}}})
	// What the generator wrote before 44.0: the JSON text of the value, quotes included, which
	// never converts to a date.
	installOldAutomationTrigger(t, db, automationID, "NEW.kind = 'email.clicked'", `IF (EXISTS (SELECT 1 FROM contacts
				WHERE email = NEW.email AND custom_json_1['renewed_at']::text > '2026-01-01T00:00:00Z')) THEN
				PERFORM automation_enroll_contact('`+automationID+`', NEW.email, 'n1', 'once', NULL);
			END IF;`)
	functionSource := func(t *testing.T, name string) string {
		t.Helper()
		var def string
		require.NoError(t, db.QueryRowContext(bg,
			`SELECT prosrc FROM pg_proc WHERE proname = $1`, name).Scan(&def))
		return def
	}
	require.Contains(t, functionSource(t, "automation_trigger_"+automationID), "custom_json_1['renewed_at']::text", "the old body must be installed before the upgrade")

	// --- the upgrade: v44, then v46 ----------------------------------------------------

	runV44 := func(t *testing.T) {
		t.Helper()
		tx, err := db.BeginTx(bg, nil)
		require.NoError(t, err)
		if mErr := (&migrations.V44Migration{}).UpdateWorkspace(bg, &config.Config{}, workspace, tx); mErr != nil {
			_ = tx.Rollback()
			t.Fatalf("v44 UpdateWorkspace failed: %v", mErr)
		}
		require.NoError(t, tx.Commit())
	}
	runV44(t)
	require.Empty(t, storedMembers(t, equalsID, "email"), "v44 leaves the stored query to v46")
	require.NoError(t, runV46Workspace(t, db, workspace))
	require.NoError(t, testutil.InstallTestContactID(db), "the factory's fixtures on the upgraded workspace")

	t.Run("the segments get the fixed query and are marked for a rebuild", func(t *testing.T) {
		assert.Equal(t, []string{gold}, storedMembers(t, equalsID, "id"))
		assert.Equal(t, []string{silver}, storedMembers(t, notEqualsID, "id"))
		assert.NotNil(t, recomputeAfter(t, equalsID))
		assert.NotNil(t, recomputeAfter(t, notEqualsID))
	})

	// The recompute check picks the marked segments, their builds move the contacts both ways,
	// and a segment without relative dates comes out of its build unmarked.
	t.Run("the rebuild moves the contacts and clears the mark", func(t *testing.T) {
		taskRepo := suite.ServerManager.GetApp().GetTaskRepository()
		members := func(t *testing.T, id string) []string {
			t.Helper()
			// Every version: a member the rebuild did not rewrite must be gone, not merely stale.
			rows, err := db.QueryContext(bg, `SELECT c.email FROM contact_segments cs JOIN contacts c ON c.id = cs.contact_id WHERE cs.segment_id = $1`, id)
			require.NoError(t, err)
			defer rows.Close()
			var emails []string
			for rows.Next() {
				var email string
				require.NoError(t, rows.Scan(&email))
				if email == gold || email == silver {
					emails = append(emails, email)
				}
			}
			require.NoError(t, rows.Err())
			sort.Strings(emails)
			return emails
		}
		require.Equal(t, sortedPair(gold, silver), members(t, notEqualsID), "the memberships of 45 follow their contacts")

		runRecomputeCheck(t, bg, client, taskRepo, workspace.ID)
		for _, id := range []string{equalsID, notEqualsID} {
			builds := buildTasks(t, bg, taskRepo, workspace.ID, id)
			require.Len(t, builds, 1, "the check must start one build for %s", id)
			executeTask(t, client, workspace.ID, builds[0].ID)
		}

		assert.Equal(t, []string{gold}, members(t, equalsID))
		assert.Equal(t, []string{silver}, members(t, notEqualsID), "gold leaves the « not equals gold » segment")
		assert.Nil(t, recomputeAfter(t, equalsID), "a segment without relative dates is not rebuilt every day")
		assert.Nil(t, recomputeAfter(t, notEqualsID))
	})

	t.Run("the trigger body reads the JSON date and enrols a later one", func(t *testing.T) {
		src := functionSource(t, "automation_trigger_-"+automationID)
		assert.Contains(t, src, "(custom_json_1['renewed_at'] #>> '{}')")
		assert.NotContains(t, src, "['renewed_at']::text")

		// The upgraded workspace runs this version: its contacts are written as it writes them.
		afterUpgrade := func(t *testing.T, name, value string) string {
			t.Helper()
			email := fmt.Sprintf("jsonpath-%s-%s@example.com", name, tag)
			_, err := factory.CreateContact(workspace.ID, testutil.WithContactEmail(email))
			require.NoError(t, err)
			_, err = db.ExecContext(bg, `UPDATE contacts SET custom_json_1 = $2::jsonb WHERE email = $1`, email, value)
			require.NoError(t, err)
			return email
		}
		later := afterUpgrade(t, "later", `{"renewed_at":"2026-03-01"}`)
		earlier := afterUpgrade(t, "earlier", `{"renewed_at":"2025-06-01"}`)
		invalid := afterUpgrade(t, "invalid", `{"renewed_at":"2026-02-30"}`)
		for _, email := range []string{later, earlier, invalid} {
			require.NoError(t, factory.CreateContactTimelineEvent(workspace.ID, email, "email.clicked",
				map[string]interface{}{"at": time.Now().UTC().Format(time.RFC3339)}),
				"the write of %s must not fail", email)
		}
		require.NotNil(t, waitForEnrollment(t, factory, workspace.ID, automationID, later, 3*time.Second))
		for _, email := range []string{earlier, invalid} {
			ca, err := factory.FindContactAutomation(workspace.ID, automationID, email)
			require.NoError(t, err)
			assert.Nil(t, ca, "%s must not enrol", email)
		}
	})

	t.Run("a rerun changes nothing", func(t *testing.T) {
		require.NoError(t, runV46Workspace(t, db, workspace))
		assert.Nil(t, recomputeAfter(t, equalsID), "an unchanged query is not marked again")
		assert.Nil(t, recomputeAfter(t, notEqualsID))
	})
}

func sortedPair(a, b string) []string {
	pair := []string{a, b}
	sort.Strings(pair)
	return pair
}
