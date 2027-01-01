package schema

// ContactsEmailKeyName is the unique constraint on contacts.email. Since 46.0 the primary key
// of contacts is its id, and two writes that create the same address at the same time are
// told apart by a unique violation that names this constraint.
const ContactsEmailKeyName = "contacts_email_key"

// ContactsExternalIDKeyName is the unique index on contacts.external_id. A write that would
// give a second contact the same external_id fails with a unique violation that names it.
const ContactsExternalIDKeyName = "contacts_external_id_key"

// ContactsExternalIDIndex makes external_id unique among the contacts that carry one. An
// empty external_id is stored as NULL, which the index leaves out. A fresh workspace creates
// it with the table, and v46 creates it on the existing ones, from this one definition. It is
// created after contacts_email_key, so that two inserts of the same address carrying the same
// external_id fail on the email key, which the upsert retries.
const ContactsExternalIDIndex = `CREATE UNIQUE INDEX IF NOT EXISTS ` + ContactsExternalIDKeyName + ` ON contacts(external_id) WHERE external_id IS NOT NULL`

// ContactAutomationsJourneyKey is the unique constraint that tells two journeys of one
// contact in one automation apart by their start. A new workspace and the contact identity
// part of v46 give it this name, the one PostgreSQL would choose.
const ContactAutomationsJourneyKey = "contact_automations_automation_id_contact_id_entered_at_key"

// AutomationTriggerLogContactKey is the unique constraint behind a "once" automation: one row
// per automation and contact.
const AutomationTriggerLogContactKey = "automation_trigger_log_automation_id_contact_id_key"

// ContactIDIndexesV46 are the indexes that follow a contact through the tables of a
// workspace: by contact_id on the tables that hold a contact's own rows, and on the tables
// that keep the address a message, an event or a queue row was for, beside the contact noted
// on it. A new workspace runs them after its tables; the contact identity part of v46 runs
// them once the columns are in place. Idempotent.
func ContactIDIndexesV46() []string {
	return []string{
		ContactsExternalIDIndex,
		`CREATE INDEX IF NOT EXISTS idx_contact_timeline_contact_created_at ON contact_timeline(contact_id, created_at DESC, id DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_custom_events_contact_id ON custom_events(contact_id, occurred_at DESC) WHERE deleted_at IS NULL`,
		`CREATE INDEX IF NOT EXISTS idx_custom_events_goal_type ON custom_events(contact_id, goal_type, occurred_at DESC) WHERE goal_type IS NOT NULL AND deleted_at IS NULL`,
		`CREATE INDEX IF NOT EXISTS idx_custom_events_purchases ON custom_events(contact_id, goal_value, occurred_at) WHERE goal_type = 'purchase' AND deleted_at IS NULL`,
		`CREATE INDEX IF NOT EXISTS idx_contact_automations_contact ON contact_automations(contact_id, status)`,
		`CREATE INDEX IF NOT EXISTS idx_trigger_log_contact ON automation_trigger_log(contact_id, automation_id)`,
		`CREATE INDEX IF NOT EXISTS idx_message_history_contact_id ON message_history(contact_id)`,
		`CREATE INDEX IF NOT EXISTS inbound_webhook_events_contact_id_idx ON inbound_webhook_events(contact_id) WHERE contact_id IS NOT NULL`,
	}
}

// EmailQueueContactIDIndexV46 is the index by contact of the queue that 47.0 removed. The contact
// identity part of v46 still builds it: the queue is converted by v47, not before.
const EmailQueueContactIDIndexV46 = `CREATE INDEX IF NOT EXISTS idx_email_queue_contact_id ON email_queue(contact_id) WHERE contact_id IS NOT NULL`
