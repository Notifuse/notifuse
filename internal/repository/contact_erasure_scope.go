package repository

import (
	"fmt"

	"github.com/Notifuse/notifuse/internal/domain"
)

// statementArgs numbers the arguments of a statement as they are added, so a condition
// built in parts names each one once.
type statementArgs struct {
	values []interface{}
}

func (a *statementArgs) add(value interface{}) string {
	a.values = append(a.values, value)
	return fmt.Sprintf("$%d", len(a.values))
}

// erasureScopeCondition is the SQL condition of a domain.ErasureScope on a table that keeps
// an address (addressColumn) beside a contact_id, read under the given alias.
//
// The contact is looked up inside the statement, never before it: a row is reached by its
// address only while the statement itself sees who holds that address.
func erasureScopeCondition(scope domain.ErasureScope, alias, addressColumn string, args *statementArgs) string {
	address := alias + "." + addressColumn
	contactID := alias + ".contact_id"

	if scope.ContactAlive {
		id := args.add(scope.ContactID)
		email := args.add(scope.Email)
		return "(" + contactID + " = " + id + "::uuid OR (" + contactID + " IS NULL AND " + address + " = " + email +
			" AND EXISTS (SELECT 1 FROM contacts holder WHERE holder.id = " + id + "::uuid AND holder.email = " + email + ")))"
	}

	byID := ""
	if scope.ContactID != "" {
		byID = contactID + " = " + args.add(scope.ContactID) + "::uuid OR "
	}
	email := args.add(scope.Email)
	return "(" + byID + "(" + address + " = " + email +
		" AND (" + contactID + " IS NULL OR NOT EXISTS (SELECT 1 FROM contacts gone WHERE gone.id = " + contactID + "))" +
		" AND NOT EXISTS (SELECT 1 FROM contacts holder WHERE holder.email = " + email + ")))"
}
