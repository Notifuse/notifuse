package repository

import (
	"database/sql/driver"
	"regexp"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/Notifuse/notifuse/internal/domain"
)

func TestErasureScopeCondition(t *testing.T) {
	const contactID = "0198c0de-0000-7000-8000-00000000000a"

	t.Run("while the contact exists: its rows, and nobody's rows at the address it still holds", func(t *testing.T) {
		args := &statementArgs{}
		got := erasureScopeCondition(domain.ErasureScope{ContactID: contactID, Email: "a@example.com", ContactAlive: true}, "q", "contact_email", args)

		assert.Equal(t, "(q.contact_id = $1::uuid OR (q.contact_id IS NULL AND q.contact_email = $2"+
			" AND EXISTS (SELECT 1 FROM contacts holder WHERE holder.id = $1::uuid AND holder.email = $2)))", got)
		assert.Equal(t, []interface{}{contactID, "a@example.com"}, args.values)
	})

	t.Run("once the contact is gone: its rows, and the rows nobody holds at an address nobody holds", func(t *testing.T) {
		args := &statementArgs{}
		got := erasureScopeCondition(domain.ErasureScope{ContactID: contactID, Email: "a@example.com"}, "mh", "contact_email", args)

		assert.Equal(t, "(mh.contact_id = $1::uuid OR (mh.contact_email = $2"+
			" AND (mh.contact_id IS NULL OR NOT EXISTS (SELECT 1 FROM contacts gone WHERE gone.id = mh.contact_id))"+
			" AND NOT EXISTS (SELECT 1 FROM contacts holder WHERE holder.email = $2)))", got)
		assert.Equal(t, []interface{}{contactID, "a@example.com"}, args.values)
	})

	t.Run("a request without a contact id reaches rows by the address only", func(t *testing.T) {
		args := &statementArgs{}
		got := erasureScopeCondition(domain.ErasureScope{Email: "a@example.com"}, "e", "recipient_email", args)

		assert.Equal(t, "((e.recipient_email = $1"+
			" AND (e.contact_id IS NULL OR NOT EXISTS (SELECT 1 FROM contacts gone WHERE gone.id = e.contact_id))"+
			" AND NOT EXISTS (SELECT 1 FROM contacts holder WHERE holder.email = $1)))", got)
		assert.Equal(t, []interface{}{"a@example.com"}, args.values)
	})

	t.Run("arguments already in the statement keep their numbers", func(t *testing.T) {
		args := &statementArgs{}
		first := args.add("DELETED_EMAIL")
		got := erasureScopeCondition(domain.ErasureScope{Email: "a@example.com"}, "e", "recipient_email", args)

		assert.Equal(t, "$1", first)
		assert.Contains(t, got, "e.recipient_email = $2")
		assert.Equal(t, []interface{}{"DELETED_EMAIL", "a@example.com"}, args.values)
	})
}

// erasureTestScopes are the two scopes an erasure runs with: the first pass, while the
// contact still exists, and the pass that follows its deletion.
var (
	erasureScopeContactID = "0190a0b0-0000-7000-8000-000000000001"
	erasureScopeAlive     = domain.ErasureScope{ContactID: erasureScopeContactID, Email: "gone@example.com", ContactAlive: true}
	erasureScopeGone      = domain.ErasureScope{ContactID: erasureScopeContactID, Email: "gone@example.com"}
)

// erasureScopeSQL is the condition a statement must carry for a scope, as a regular
// expression, with the arguments it adds after those the statement already has.
// TestErasureScopeCondition pins the text of the condition itself.
func erasureScopeSQL(scope domain.ErasureScope, alias, addressColumn string, before ...interface{}) (string, []driver.Value) {
	args := &statementArgs{values: append([]interface{}{}, before...)}
	condition := erasureScopeCondition(scope, alias, addressColumn, args)
	values := make([]driver.Value, len(args.values))
	for i, v := range args.values {
		values[i] = v
	}
	return regexp.QuoteMeta(condition), values
}
