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
