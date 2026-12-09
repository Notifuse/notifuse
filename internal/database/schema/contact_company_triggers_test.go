package schema

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestContactCompanyTriggerStatements(t *testing.T) {
	statements := ContactCompanyTriggerStatements()
	require.Len(t, statements, 9)

	// The functions come before the triggers that call them.
	assert.True(t, strings.HasPrefix(statements[0], "CREATE OR REPLACE FUNCTION track_contact_company_changes()"))
	assert.True(t, strings.HasPrefix(statements[1], "CREATE OR REPLACE FUNCTION webhook_contact_companies_trigger()"))
	assert.True(t, strings.HasPrefix(statements[2], "CREATE OR REPLACE FUNCTION webhook_companies_trigger()"))

	// The link triggers run at the commit, so that they read the final state of the
	// contact and the company; the companies trigger runs at the statement.
	assert.Equal(t, "DROP TRIGGER IF EXISTS track_contact_company_changes ON contact_companies", statements[3])
	assert.Equal(t, "CREATE CONSTRAINT TRIGGER track_contact_company_changes AFTER INSERT OR UPDATE OR DELETE ON contact_companies DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION track_contact_company_changes()", statements[4])
	assert.Equal(t, "DROP TRIGGER IF EXISTS webhook_contact_companies ON contact_companies", statements[5])
	assert.Equal(t, "CREATE CONSTRAINT TRIGGER webhook_contact_companies AFTER INSERT OR UPDATE OR DELETE ON contact_companies DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION webhook_contact_companies_trigger()", statements[6])
	assert.Equal(t, "DROP TRIGGER IF EXISTS webhook_companies ON companies", statements[7])
	assert.Equal(t, "CREATE TRIGGER webhook_companies AFTER INSERT OR UPDATE ON companies FOR EACH ROW EXECUTE FUNCTION webhook_companies_trigger()", statements[8])

	for _, fn := range statements[:3] {
		assert.True(t, strings.HasSuffix(fn, "$$ LANGUAGE plpgsql"))
		assert.Equal(t, 2, strings.Count(fn, "$$"))
		assert.NotContains(t, fn, "CREATE TRIGGER")
	}
}

// Both link functions return before writing anything during a retention purge or a company
// deletion, for a contact gone at the commit, for a company missing or being deleted, and for
// an update that moved neither the role nor the primary flag; the guards precede the writes.
func TestContactCompanyLinkFunctionsGuardBeforeWriting(t *testing.T) {
	for name, fn := range map[string]string{
		"track":   TrackContactCompanyChangesFunction(),
		"webhook": WebhookContactCompaniesTriggerFunction(),
	} {
		t.Run(name, func(t *testing.T) {
			guards := []string{
				"IF current_setting('notifuse.retention_purge', true) = 'on' OR current_setting('notifuse.company_delete', true) = 'on' THEN",
				"SELECT c.email INTO v_email FROM contacts c WHERE c.id = v_contact_id;",
				"IF NOT FOUND OR v_company_deleting THEN",
				"IF TG_OP = 'UPDATE' AND OLD.role IS NOT DISTINCT FROM NEW.role AND OLD.is_primary = NEW.is_primary THEN",
			}
			write := "INSERT INTO contact_timeline"
			if name == "webhook" {
				write = "INSERT INTO webhook_deliveries"
			}
			writeLine := lineContaining(t, fn, write)
			for _, g := range guards {
				assert.Less(t, lineContaining(t, fn, g), writeLine, g)
			}
			assert.Equal(t, 4, strings.Count(fn, "RETURN NULL;")-1, "four early returns and the final one")
		})
	}
}

func TestTrackContactCompanyChangesFunctionWritesTheTimeline(t *testing.T) {
	fn := TrackContactCompanyChangesFunction()
	for _, kind := range []string{"'company.linked'", "'company.link_updated'", "'company.unlinked'"} {
		assert.Contains(t, fn, kind)
	}
	assert.Contains(t, fn, "VALUES (v_contact_id, v_op, 'contact_company', v_kind, v_company_id, v_changes, CURRENT_TIMESTAMP);")
}

// The webhook functions select subscriptions with the predicate every other webhook trigger
// uses, and enqueue pending deliveries the worker picks up.
func TestContactCompanyWebhookFunctionsEnqueueLikeTheOthers(t *testing.T) {
	const predicate = "WHERE enabled = true AND event_kind = ANY(ARRAY(SELECT jsonb_array_elements_text(settings->'event_types')))"
	for name, fn := range map[string]string{
		"links":     WebhookContactCompaniesTriggerFunction(),
		"companies": WebhookCompaniesTriggerFunction(),
	} {
		t.Run(name, func(t *testing.T) {
			var found []string
			for _, line := range strings.Split(fn, "\n") {
				if strings.Contains(line, "WHERE enabled = true") {
					found = append(found, strings.TrimSpace(line))
				}
			}
			require.Len(t, found, 1)
			assert.Equal(t, predicate, found[0])
			assert.Contains(t, fn, "INSERT INTO webhook_deliveries (id, subscription_id, event_type, payload, status, attempts, max_attempts, next_attempt_at)")
			assert.Contains(t, fn, "'pending', 0, 10, NOW()")
		})
	}
	links := WebhookContactCompaniesTriggerFunction()
	assert.Contains(t, links, "'contact_id', v_contact_id,")
	assert.Contains(t, links, "'email', v_email,")
}

// company.updated compares the business columns only: a background batch that moves a
// technical column sends nothing.
func TestWebhookCompaniesTriggerFunctionLeavesTechnicalColumnsOut(t *testing.T) {
	fn := WebhookCompaniesTriggerFunction()
	for _, technical := range []string{
		"segment_refresh_revision", "segment_swept_revision", "segment_refresh_cursor",
		"updated_at", "db_created_at", "db_updated_at",
	} {
		assert.NotContains(t, fn, "NEW."+technical, technical)
		assert.NotContains(t, fn, "'"+technical+"'", technical)
	}
	assert.Contains(t, fn, "IF OLD.deleting_at IS NULL AND NEW.deleting_at IS NOT NULL THEN")
	assert.Contains(t, fn, "event_kind := 'company.deleted';")
	assert.Contains(t, fn, "event_kind := 'company.created';")
	assert.Contains(t, fn, "event_kind := 'company.updated';")
	assert.NotContains(t, fn, "TG_OP = 'DELETE'")
	for _, c := range companyWebhookColumns {
		assert.Contains(t, fn, "'"+c+"', NEW."+c, c)
	}
}

// Every column of companies is either carried by the company webhooks or one of the
// technical columns named in the trigger's doc: a column added later must pick a side.
func TestCompanyWebhookColumnsCoverEveryBusinessColumn(t *testing.T) {
	technical := map[string]bool{
		"segment_refresh_revision": true, "segment_swept_revision": true, "segment_refresh_cursor": true,
		"deleting_at": true, "updated_at": true, "db_created_at": true, "db_updated_at": true,
	}
	table := CompaniesTableDefinitions()[0]
	require.True(t, strings.HasPrefix(table, "CREATE TABLE IF NOT EXISTS companies ("))
	var business []string
	for _, line := range strings.Split(table, "\n")[1:] {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) < 2 || fields[0] == ")" {
			continue
		}
		if !technical[fields[0]] {
			business = append(business, fields[0])
		}
	}
	assert.ElementsMatch(t, business, companyWebhookColumns)
}
