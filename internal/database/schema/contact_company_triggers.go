package schema

// CompanyDeleteGUC is set (SET LOCAL ... = 'on') by the background deletion of a company: the
// links it removes record no timeline entry and send no webhook.
const CompanyDeleteGUC = "notifuse.company_delete"

// CompanyDeleteOn is the condition a trigger tests.
const CompanyDeleteOn = `current_setting('` + CompanyDeleteGUC + `', true) = 'on'`

// contactCompanyGuards are the first statements of both link triggers. They run at the commit
// (the triggers are deferred) and record nothing for a contact that no longer exists, during a
// retention purge or a company deletion, or for a link to a company being deleted: its link is
// invisible.
const contactCompanyGuards = `
			IF ` + RetentionPurgeOn + ` OR ` + CompanyDeleteOn + ` THEN
				RETURN NULL;
			END IF;
			v_contact_id := COALESCE(NEW.contact_id, OLD.contact_id);
			v_company_id := COALESCE(NEW.company_id, OLD.company_id);
			SELECT c.email INTO v_email FROM contacts c WHERE c.id = v_contact_id;
			IF NOT FOUND THEN
				RETURN NULL;
			END IF;
			SELECT co.name, co.external_id, co.deleting_at IS NOT NULL INTO v_company_name, v_company_external_id, v_company_deleting FROM companies co WHERE co.id = v_company_id;
			IF NOT FOUND OR v_company_deleting THEN
				RETURN NULL;
			END IF;
			IF TG_OP = 'UPDATE' AND OLD.role IS NOT DISTINCT FROM NEW.role AND OLD.is_primary = NEW.is_primary THEN
				RETURN NULL;
			END IF;`

// TrackContactCompanyChangesFunction returns track_contact_company_changes(): the timeline
// entry of a link written, updated or removed (company.linked, company.link_updated,
// company.unlinked), which queues the contact for its segments and runs the automations
// that listen for it.
func TrackContactCompanyChangesFunction() string {
	return `CREATE OR REPLACE FUNCTION track_contact_company_changes()
		RETURNS TRIGGER AS $$
		DECLARE
			v_contact_id UUID;
			v_company_id VARCHAR(32);
			v_email VARCHAR(255);
			v_company_name VARCHAR(255);
			v_company_external_id VARCHAR(255);
			v_company_deleting BOOLEAN := false;
			v_kind VARCHAR(50);
			v_op VARCHAR(20);
			v_changes JSONB;
		BEGIN` + contactCompanyGuards + `
			IF TG_OP = 'INSERT' THEN
				v_kind := 'company.linked';
				v_op := 'insert';
				v_changes := jsonb_build_object(
					'company_id', jsonb_build_object('new', NEW.company_id),
					'company_name', jsonb_build_object('new', v_company_name),
					'role', jsonb_build_object('new', NEW.role),
					'is_primary', jsonb_build_object('new', NEW.is_primary));
			ELSIF TG_OP = 'UPDATE' THEN
				v_kind := 'company.link_updated';
				v_op := 'update';
				v_changes := jsonb_build_object('company_name', jsonb_build_object('new', v_company_name));
				IF OLD.role IS DISTINCT FROM NEW.role THEN
					v_changes := v_changes || jsonb_build_object('role', jsonb_build_object('old', OLD.role, 'new', NEW.role));
				END IF;
				IF OLD.is_primary <> NEW.is_primary THEN
					v_changes := v_changes || jsonb_build_object('is_primary', jsonb_build_object('old', OLD.is_primary, 'new', NEW.is_primary));
				END IF;
			ELSE
				v_kind := 'company.unlinked';
				v_op := 'delete';
				v_changes := jsonb_build_object(
					'company_id', jsonb_build_object('old', OLD.company_id),
					'company_name', jsonb_build_object('old', v_company_name),
					'role', jsonb_build_object('old', OLD.role));
			END IF;

			INSERT INTO contact_timeline (contact_id, operation, entity_type, kind, entity_id, changes, created_at)
			VALUES (v_contact_id, v_op, 'contact_company', v_kind, v_company_id, v_changes, CURRENT_TIMESTAMP);
			RETURN NULL;
		END;
		$$ LANGUAGE plpgsql`
}

// WebhookContactCompaniesTriggerFunction returns webhook_contact_companies_trigger():
// company.linked, company.link_updated and company.unlinked, with the contact's id and email
// at the top level, as the erasure of a contact expects.
func WebhookContactCompaniesTriggerFunction() string {
	return `CREATE OR REPLACE FUNCTION webhook_contact_companies_trigger()
		RETURNS TRIGGER AS $$
		DECLARE
			v_contact_id UUID;
			v_company_id VARCHAR(32);
			v_email VARCHAR(255);
			v_company_name VARCHAR(255);
			v_company_external_id VARCHAR(255);
			v_company_deleting BOOLEAN := false;
			event_kind VARCHAR(50);
			v_payload JSONB;
			sub RECORD;
		BEGIN` + contactCompanyGuards + `
			IF TG_OP = 'INSERT' THEN
				event_kind := 'company.linked';
			ELSIF TG_OP = 'UPDATE' THEN
				event_kind := 'company.link_updated';
			ELSE
				event_kind := 'company.unlinked';
			END IF;
			v_payload := jsonb_build_object(
				'contact_id', v_contact_id,
				'email', v_email,
				'company', jsonb_build_object('id', v_company_id, 'external_id', v_company_external_id, 'name', v_company_name),
				'role', CASE WHEN TG_OP = 'DELETE' THEN OLD.role ELSE NEW.role END,
				'is_primary', CASE WHEN TG_OP = 'DELETE' THEN OLD.is_primary ELSE NEW.is_primary END);
			IF TG_OP = 'UPDATE' THEN
				v_payload := v_payload || jsonb_build_object('previous_role', OLD.role, 'previous_is_primary', OLD.is_primary);
			END IF;

			FOR sub IN
				SELECT id FROM webhook_subscriptions
				WHERE enabled = true AND event_kind = ANY(ARRAY(SELECT jsonb_array_elements_text(settings->'event_types')))
			LOOP
				INSERT INTO webhook_deliveries (id, subscription_id, event_type, payload, status, attempts, max_attempts, next_attempt_at)
				VALUES (gen_random_uuid()::text, sub.id, event_kind, v_payload, 'pending', 0, 10, NOW());
			END LOOP;
			RETURN NULL;
		END;
		$$ LANGUAGE plpgsql`
}

// companyWebhookColumns are the business columns of companies a webhook carries and compares.
// The technical ones (segment refresh revision, swept revision and cursor, deleting_at,
// updated_at, db_created_at, db_updated_at) are left out by name: a background batch never
// sends company.updated.
var companyWebhookColumns = []string{
	"id", "external_id", "name", "industry", "employee_count", "annual_revenue", "phone",
	"address_line_1", "address_line_2", "postcode", "city", "state", "country",
	"custom_string_1", "custom_string_2", "custom_string_3", "custom_string_4", "custom_string_5",
	"custom_number_1", "custom_number_2", "custom_number_3", "custom_number_4", "custom_number_5",
	"custom_datetime_1", "custom_datetime_2", "custom_datetime_3", "custom_datetime_4", "custom_datetime_5",
	"custom_json_1", "custom_json_2", "custom_json_3", "custom_json_4", "custom_json_5",
	"created_at",
}

func companyWebhookObject(row string) string {
	out := "jsonb_build_object("
	for i, c := range companyWebhookColumns {
		if i > 0 {
			out += ", "
		}
		out += "'" + c + "', " + row + "." + c
	}
	return out + ")"
}

// WebhookCompaniesTriggerFunction returns webhook_companies_trigger(): company.created at the
// insert, company.updated when a business column changes while the company is not being
// deleted, company.deleted when deleting_at is set, and nothing at the final DELETE.
func WebhookCompaniesTriggerFunction() string {
	return `CREATE OR REPLACE FUNCTION webhook_companies_trigger()
		RETURNS TRIGGER AS $$
		DECLARE
			event_kind VARCHAR(50);
			v_new JSONB;
			v_old JSONB;
			sub RECORD;
		BEGIN
			IF TG_OP = 'INSERT' THEN
				event_kind := 'company.created';
				v_new := ` + companyWebhookObject("NEW") + `;
			ELSIF TG_OP = 'UPDATE' THEN
				IF OLD.deleting_at IS NULL AND NEW.deleting_at IS NOT NULL THEN
					event_kind := 'company.deleted';
					v_new := ` + companyWebhookObject("OLD") + `;
				ELSIF NEW.deleting_at IS NULL THEN
					v_new := ` + companyWebhookObject("NEW") + `;
					v_old := ` + companyWebhookObject("OLD") + `;
					IF v_new = v_old THEN
						RETURN NULL;
					END IF;
					event_kind := 'company.updated';
				ELSE
					RETURN NULL;
				END IF;
			ELSE
				RETURN NULL;
			END IF;

			FOR sub IN
				SELECT id FROM webhook_subscriptions
				WHERE enabled = true AND event_kind = ANY(ARRAY(SELECT jsonb_array_elements_text(settings->'event_types')))
			LOOP
				INSERT INTO webhook_deliveries (id, subscription_id, event_type, payload, status, attempts, max_attempts, next_attempt_at)
				VALUES (gen_random_uuid()::text, sub.id, event_kind, jsonb_build_object('company', v_new), 'pending', 0, 10, NOW());
			END LOOP;
			RETURN NULL;
		END;
		$$ LANGUAGE plpgsql`
}

// ContactCompanyTriggerStatements installs the functions and attaches the triggers: the two
// link triggers deferred to the commit, so that they see the final state of the links and the
// contact as it is at the commit, and the companies webhook trigger. Run again, it replaces
// them.
func ContactCompanyTriggerStatements() []string {
	return []string{
		TrackContactCompanyChangesFunction(),
		WebhookContactCompaniesTriggerFunction(),
		WebhookCompaniesTriggerFunction(),
		`DROP TRIGGER IF EXISTS track_contact_company_changes ON contact_companies`,
		`CREATE CONSTRAINT TRIGGER track_contact_company_changes AFTER INSERT OR UPDATE OR DELETE ON contact_companies DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION track_contact_company_changes()`,
		`DROP TRIGGER IF EXISTS webhook_contact_companies ON contact_companies`,
		`CREATE CONSTRAINT TRIGGER webhook_contact_companies AFTER INSERT OR UPDATE OR DELETE ON contact_companies DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION webhook_contact_companies_trigger()`,
		`DROP TRIGGER IF EXISTS webhook_companies ON companies`,
		`CREATE TRIGGER webhook_companies AFTER INSERT OR UPDATE ON companies FOR EACH ROW EXECUTE FUNCTION webhook_companies_trigger()`,
	}
}
