//go:build integration
// +build integration

package integration

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/repository"
	"github.com/Notifuse/notifuse/tests/testutil"
)

// contactIdentityFixture is a workspace, its database and a signed-in owner.
type contactIdentityFixture struct {
	t         *testing.T
	client    *testutil.APIClient
	factory   *testutil.TestDataFactory
	workspace *domain.Workspace
	db        *sql.DB
	serverURL string
	run       string
	suite     *testutil.IntegrationTestSuite
}

func newContactIdentityFixture(t *testing.T) *contactIdentityFixture {
	t.Helper()
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	t.Cleanup(testutil.CleanupTestEnvironment)

	suite := testutil.NewIntegrationTestSuite(t, appFactory)
	t.Cleanup(suite.Cleanup)
	t.Cleanup(func() {
		repository.SetContactUpsertAfterLookupHook(nil)
		repository.SetContactUpsertBeforeLockHook(nil)
		repository.SetContactUpsertAfterCommitHook(nil)
	})

	user, err := suite.DataFactory.CreateUser()
	require.NoError(t, err)
	workspace, err := suite.DataFactory.CreateWorkspace()
	require.NoError(t, err)
	require.NoError(t, suite.DataFactory.AddUserToWorkspace(user.ID, workspace.ID, "owner"))
	require.NoError(t, suite.APIClient.Login(user.Email, "password"))
	suite.APIClient.SetWorkspaceID(workspace.ID)
	db, err := suite.DataFactory.GetWorkspaceDB(workspace.ID)
	require.NoError(t, err)

	return &contactIdentityFixture{
		t: t, client: suite.APIClient, factory: suite.DataFactory, workspace: workspace, db: db,
		serverURL: suite.ServerManager.GetURL(),
		run:       strings.ToLower(uuid.New().String()[:8]),
		suite:     suite,
	}
}

// email is an address of this run.
func (f *contactIdentityFixture) email(name string) string {
	return fmt.Sprintf("%s-%s@example.com", name, f.run)
}

// upsertAnswer is what contacts.upsert answers.
type upsertAnswer struct {
	Status    int
	Raw       string
	ContactID string `json:"contact_id"`
	Email     string `json:"email"`
	Action    string `json:"action"`
	Contact   *struct {
		ID        string  `json:"id"`
		Email     string  `json:"email"`
		FirstName *string `json:"first_name"`
	} `json:"contact"`
	Error string `json:"error"`
}

// upsert posts contact, a JSON object, to contacts.upsert.
func (f *contactIdentityFixture) upsert(contact string) upsertAnswer {
	f.t.Helper()
	resp, err := f.client.PostRaw("/api/contacts.upsert",
		fmt.Sprintf(`{"workspace_id": %q, "contact": %s}`, f.workspace.ID, contact))
	require.NoError(f.t, err)
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	require.NoError(f.t, err)

	answer := upsertAnswer{Status: resp.StatusCode, Raw: string(raw)}
	require.NoError(f.t, json.Unmarshal(raw, &answer), string(raw))
	return answer
}

// created upserts contact and wants it created.
func (f *contactIdentityFixture) created(contact string) string {
	f.t.Helper()
	answer := f.upsert(contact)
	require.Equalf(f.t, http.StatusOK, answer.Status, "contacts.upsert: %s", answer.Raw)
	require.Equal(f.t, "create", answer.Action, answer.Raw)
	require.NotEmpty(f.t, answer.ContactID, answer.Raw)
	return answer.ContactID
}

// storedContact is what the database holds for a contact.
type storedContact struct {
	ID, Email, ExternalID, FirstName string
}

func (f *contactIdentityFixture) byID(id string) (storedContact, bool) {
	f.t.Helper()
	return f.one(`id = $1::uuid`, id)
}

func (f *contactIdentityFixture) byEmail(email string) (storedContact, bool) {
	f.t.Helper()
	return f.one(`email = $1`, email)
}

func (f *contactIdentityFixture) one(where, arg string) (storedContact, bool) {
	f.t.Helper()
	var c storedContact
	err := f.db.QueryRowContext(context.Background(),
		`SELECT id::text, email, coalesce(external_id, ''), coalesce(first_name, '') FROM contacts WHERE `+where, arg).
		Scan(&c.ID, &c.Email, &c.ExternalID, &c.FirstName)
	if err == sql.ErrNoRows {
		return c, false
	}
	require.NoError(f.t, err)
	return c, true
}

// identifiersAreUnique fails when two contacts hold one email or one external_id.
func (f *contactIdentityFixture) identifiersAreUnique() {
	f.t.Helper()
	var shared int
	require.NoError(f.t, f.db.QueryRowContext(context.Background(), `
		SELECT (SELECT count(*) FROM (SELECT 1 FROM contacts GROUP BY email HAVING count(*) > 1) e)
		     + (SELECT count(*) FROM (SELECT 1 FROM contacts WHERE external_id IS NOT NULL GROUP BY external_id HAVING count(*) > 1) x)`).
		Scan(&shared))
	require.Zero(f.t, shared, "an email or an external_id is held by two contacts")
}

// once returns a function that runs act the first time it is called with want, and the
// count of those calls: the proof that the interleaving happened.
func once(want func() string, act func()) (func(context.Context, string), *atomic.Int32) {
	var calls atomic.Int32
	var acted atomic.Bool
	return func(_ context.Context, got string) {
		if got != want() {
			return
		}
		calls.Add(1)
		// Not a sync.Once: act itself goes through the hook.
		if acted.CompareAndSwap(false, true) {
			act()
		}
	}, &calls
}

// A contact is designated by its id, its email or its external_id, and found by its id or
// its external_id it takes the email of the request.
func TestContactUpsertDesignatesAContactByItsIDEmailOrExternalID(t *testing.T) {
	f := newContactIdentityFixture(t)

	first, second, third := f.email("first"), f.email("second"), f.email("third")
	externalID := "user-" + f.run
	id := f.created(fmt.Sprintf(`{"email": %q, "external_id": %q, "first_name": "Ada"}`, first, externalID))
	require.True(t, domain.IsContactID(id), "the id of a contact is a UUID: %s", id)

	t.Run("the id is returned and reads the contact", func(t *testing.T) {
		var got struct {
			Contact struct {
				ID    string `json:"id"`
				Email string `json:"email"`
			} `json:"contact"`
		}
		require.NoError(t, f.client.GetJSON("/api/contacts.getByID", &got,
			map[string]string{"workspace_id": f.workspace.ID, "id": id}))
		assert.Equal(t, id, got.Contact.ID)
		assert.Equal(t, first, got.Contact.Email)

		resp, err := f.client.Get("/api/contacts.getByID",
			map[string]string{"workspace_id": f.workspace.ID, "id": uuid.New().String()})
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		assert.Equal(t, http.StatusNotFound, resp.StatusCode)
	})

	t.Run("found by its id, the contact takes the email of the request", func(t *testing.T) {
		answer := f.upsert(fmt.Sprintf(`{"id": %q, "email": %q}`, id, second))
		require.Equalf(t, http.StatusOK, answer.Status, "%s", answer.Raw)
		assert.Equal(t, "update", answer.Action)
		assert.Equal(t, id, answer.ContactID)
		assert.Equal(t, second, answer.Email)
		require.NotNil(t, answer.Contact)
		assert.Equal(t, second, answer.Contact.Email)

		stored, ok := f.byID(id)
		require.True(t, ok)
		assert.Equal(t, storedContact{ID: id, Email: second, ExternalID: externalID, FirstName: "Ada"}, stored)
		_, ok = f.byEmail(first)
		assert.False(t, ok, "nobody holds the previous email")
	})

	t.Run("found by its external_id, it takes the email of the request too", func(t *testing.T) {
		answer := f.upsert(fmt.Sprintf(`{"external_id": %q, "email": %q, "first_name": "Grace"}`, externalID, third))
		require.Equalf(t, http.StatusOK, answer.Status, "%s", answer.Raw)
		assert.Equal(t, "update", answer.Action)
		assert.Equal(t, id, answer.ContactID)

		stored, _ := f.byID(id)
		assert.Equal(t, storedContact{ID: id, Email: third, ExternalID: externalID, FirstName: "Grace"}, stored)
	})

	t.Run("a request without an email keeps the email", func(t *testing.T) {
		for _, contact := range []string{
			fmt.Sprintf(`{"id": %q, "first_name": "By id"}`, id),
			fmt.Sprintf(`{"external_id": %q, "first_name": "By external id"}`, externalID),
		} {
			answer := f.upsert(contact)
			require.Equalf(t, http.StatusOK, answer.Status, "%s", answer.Raw)
			assert.Equal(t, "update", answer.Action)
			assert.Equal(t, id, answer.ContactID)
			assert.Equal(t, third, answer.Email)
		}
		stored, _ := f.byID(id)
		assert.Equal(t, third, stored.Email)
		assert.Equal(t, "By external id", stored.FirstName)
	})

	t.Run("an email alone that nobody holds is a new contact, never a change of email", func(t *testing.T) {
		other := f.created(fmt.Sprintf(`{"email": %q}`, first))
		assert.NotEqual(t, id, other)
		stored, _ := f.byID(id)
		assert.Equal(t, third, stored.Email)
	})

	t.Run("an id that designates nobody is not found", func(t *testing.T) {
		answer := f.upsert(fmt.Sprintf(`{"id": %q, "email": %q}`, uuid.New().String(), third))
		assert.Equalf(t, http.StatusNotFound, answer.Status, "%s", answer.Raw)

		answer = f.upsert(fmt.Sprintf(`{"id": "not-an-id", "email": %q}`, third))
		assert.Equalf(t, http.StatusBadRequest, answer.Status, "%s", answer.Raw)
	})

	t.Run("identifiers that designate two contacts are a conflict that names them", func(t *testing.T) {
		otherEmail, otherExternalID := f.email("other"), "other-"+f.run
		other := f.created(fmt.Sprintf(`{"email": %q, "external_id": %q}`, otherEmail, otherExternalID))

		for name, contact := range map[string]string{
			"id and email":          fmt.Sprintf(`{"id": %q, "email": %q}`, id, otherEmail),
			"email and external_id": fmt.Sprintf(`{"email": %q, "external_id": %q}`, third, otherExternalID),
			"id and external_id":    fmt.Sprintf(`{"id": %q, "external_id": %q}`, id, otherExternalID),
		} {
			answer := f.upsert(contact)
			require.Equalf(t, http.StatusConflict, answer.Status, "%s: %s", name, answer.Raw)
			assert.Contains(t, answer.Error, id, name)
			assert.Contains(t, answer.Error, other, name)
		}

		stored, _ := f.byID(id)
		assert.Equal(t, storedContact{ID: id, Email: third, ExternalID: externalID, FirstName: "By external id"}, stored)
		stored, _ = f.byID(other)
		assert.Equal(t, storedContact{ID: other, Email: otherEmail, ExternalID: otherExternalID}, stored)
	})

	t.Run("a contact cannot be created without an email", func(t *testing.T) {
		answer := f.upsert(fmt.Sprintf(`{"external_id": %q, "first_name": "Nobody"}`, "nobody-"+f.run))
		assert.Equalf(t, http.StatusBadRequest, answer.Status, "%s", answer.Raw)
		assert.Contains(t, answer.Error, "email is required to create a contact")
	})

	f.identifiersAreUnique()
}

// The rows of an import designate their contact as an upsert does, in the order of the file,
// and a row that cannot be applied is the error of that row alone.
func TestContactImportAppliesRowsInOrderByAnyIdentifier(t *testing.T) {
	f := newContactIdentityFixture(t)

	type operation struct {
		ContactID string `json:"contact_id"`
		Email     string `json:"email"`
		Action    string `json:"action"`
		Error     string `json:"error"`
	}
	importRows := func(t *testing.T, rows string) []operation {
		t.Helper()
		resp, err := f.client.PostRaw("/api/contacts.import",
			fmt.Sprintf(`{"workspace_id": %q, "contacts": %s}`, f.workspace.ID, rows))
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		raw, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.Equalf(t, http.StatusOK, resp.StatusCode, "contacts.import: %s", raw)
		var answer struct {
			Operations []operation `json:"operations"`
		}
		require.NoError(t, json.Unmarshal(raw, &answer), string(raw))
		return answer.Operations
	}

	t.Run("two rows with one external_id are one contact, the last email kept", func(t *testing.T) {
		// Both rows carry an email and no id, so the import tries them in one statement,
		// which fails on the external_id and is applied again row by row.
		before, after, externalID := f.email("before"), f.email("after"), "moved-"+f.run
		operations := importRows(t, fmt.Sprintf(`[
			{"email": %q, "external_id": %q, "first_name": "First"},
			{"email": %q, "external_id": %q, "last_name": "Second"}
		]`, before, externalID, after, externalID))

		require.Len(t, operations, 2)
		assert.Equal(t, "create", operations[0].Action)
		assert.Equal(t, "update", operations[1].Action)
		assert.Equal(t, operations[0].ContactID, operations[1].ContactID)

		stored, ok := f.byEmail(after)
		require.True(t, ok)
		assert.Equal(t, storedContact{ID: operations[0].ContactID, Email: after, ExternalID: externalID, FirstName: "First"}, stored)
		_, ok = f.byEmail(before)
		assert.False(t, ok)
	})

	t.Run("a row that moves a contact by its external_id, and a row of the same email after it", func(t *testing.T) {
		// The first row moves the contact to a new address; the second, by that address alone,
		// is the same contact. Merging the two rows by email would create a second contact.
		before, after, externalID := f.email("moved-from"), f.email("moved-to"), "move-"+f.run
		id := f.created(fmt.Sprintf(`{"email": %q, "external_id": %q}`, before, externalID))

		operations := importRows(t, fmt.Sprintf(`[
			{"email": %q, "external_id": %q, "first_name": "Ada"},
			{"email": %q, "last_name": "Lovelace"}
		]`, after, externalID, after))

		require.Len(t, operations, 2)
		assert.Equal(t, []string{"update", "update"}, []string{operations[0].Action, operations[1].Action})
		assert.Equal(t, id, operations[0].ContactID)
		assert.Equal(t, id, operations[1].ContactID)
		stored, ok := f.byEmail(after)
		require.True(t, ok)
		assert.Equal(t, storedContact{ID: id, Email: after, ExternalID: externalID, FirstName: "Ada"}, stored)
		var last sql.NullString
		require.NoError(t, f.db.QueryRow(`SELECT last_name FROM contacts WHERE id = $1::uuid`, id).Scan(&last))
		assert.Equal(t, "Lovelace", last.String, "the second row was applied to the same contact")
		_, ok = f.byEmail(before)
		assert.False(t, ok, "the contact left its address and nobody was created there")
	})

	t.Run("a row that moves a contact by its external_id, and a row that takes the address it left", func(t *testing.T) {
		// Applied in the order of the file: the first row moves the contact, the second creates
		// a new contact at the address now free. Applied in one statement, the second row would
		// take over the contact by its old address.
		before, after := f.email("swap-from"), f.email("swap-to")
		first, second := "swap-1-"+f.run, "swap-2-"+f.run
		id := f.created(fmt.Sprintf(`{"email": %q, "external_id": %q, "first_name": "Alice"}`, before, first))

		operations := importRows(t, fmt.Sprintf(`[
			{"email": %q, "external_id": %q, "first_name": "Alice"},
			{"email": %q, "external_id": %q, "first_name": "Bob"}
		]`, after, first, before, second))

		require.Len(t, operations, 2)
		assert.Equal(t, "update", operations[0].Action)
		assert.Equal(t, id, operations[0].ContactID)
		assert.Equal(t, "create", operations[1].Action)
		assert.NotEqual(t, id, operations[1].ContactID)
		stored, _ := f.byID(id)
		assert.Equal(t, storedContact{ID: id, Email: after, ExternalID: first, FirstName: "Alice"}, stored)
		created, ok := f.byEmail(before)
		require.True(t, ok)
		assert.Equal(t, storedContact{ID: operations[1].ContactID, Email: before, ExternalID: second, FirstName: "Bob"}, created)
	})

	t.Run("a row without an email writes the contact its id or external_id designates", func(t *testing.T) {
		email, externalID := f.email("kept"), "kept-"+f.run
		id := f.created(fmt.Sprintf(`{"email": %q, "external_id": %q}`, email, externalID))
		ghost := uuid.New().String()

		operations := importRows(t, fmt.Sprintf(`[
			{"external_id": %q, "first_name": "By external id"},
			{"id": %q, "email": %q},
			{"id": %q, "last_name": "By id"},
			{"external_id": %q},
			{"email": %q}
		]`, externalID, ghost, f.email("ghost"), id, "nobody-"+f.run, f.email("plain")))

		require.Len(t, operations, 5)
		assert.Equal(t, "update", operations[0].Action)
		assert.Equal(t, id, operations[0].ContactID)
		assert.Equal(t, "error", operations[1].Action, "an id that designates nobody")
		assert.Contains(t, operations[1].Error, "index 1")
		assert.Equal(t, "update", operations[2].Action)
		assert.Equal(t, id, operations[2].ContactID)
		assert.Equal(t, "error", operations[3].Action, "nobody to update, and no email to create")
		assert.Contains(t, operations[3].Error, "index 3")
		assert.Equal(t, "create", operations[4].Action, "the rows after an error are applied")

		stored, _ := f.byID(id)
		assert.Equal(t, email, stored.Email)
		assert.Equal(t, "By external id", stored.FirstName)
		_, ok := f.byEmail(f.email("ghost"))
		assert.False(t, ok, "the row of the unknown id created nobody")
	})

	t.Run("a null in a row applied one by one keeps the stored value, as it does in one statement", func(t *testing.T) {
		email := f.email("nulls")
		id := f.created(fmt.Sprintf(`{"email": %q, "first_name": "Stored"}`, email))

		// The id sends the import row by row.
		operations := importRows(t, fmt.Sprintf(`[{"id": %q, "first_name": null, "last_name": "Given"}]`, id))
		require.Len(t, operations, 1)
		assert.Equal(t, "update", operations[0].Action)

		var first, last sql.NullString
		require.NoError(t, f.db.QueryRow(`SELECT first_name, last_name FROM contacts WHERE id = $1::uuid`, id).Scan(&first, &last))
		assert.Equal(t, "Stored", first.String)
		assert.Equal(t, "Given", last.String)

		// contacts.upsert still erases a field given as null.
		answer := f.upsert(fmt.Sprintf(`{"id": %q, "first_name": null}`, id))
		require.Equalf(t, http.StatusOK, answer.Status, "%s", answer.Raw)
		require.NoError(t, f.db.QueryRow(`SELECT first_name, last_name FROM contacts WHERE id = $1::uuid`, id).Scan(&first, &last))
		assert.False(t, first.Valid)
		assert.Equal(t, "Given", last.String)
	})

	t.Run("existing and new contacts of one statement come back in the order of the file", func(t *testing.T) {
		emails := []string{f.email("bulk-new-1"), f.email("bulk-old-1"), f.email("bulk-new-2"), f.email("bulk-old-2")}
		// Created in the reverse order of the file: the statement locks them by id.
		f.created(fmt.Sprintf(`{"email": %q}`, emails[3]))
		f.created(fmt.Sprintf(`{"email": %q}`, emails[1]))

		rows := make([]string, len(emails))
		for i, email := range emails {
			rows[i] = fmt.Sprintf(`{"email": %q, "first_name": "Row %d"}`, email, i)
		}
		operations := importRows(t, "["+strings.Join(rows, ",")+"]")

		require.Len(t, operations, len(emails))
		for i, email := range emails {
			assert.Equal(t, email, operations[i].Email)
			stored, ok := f.byEmail(email)
			require.True(t, ok)
			assert.Equal(t, fmt.Sprintf("Row %d", i), stored.FirstName)
			assert.Equal(t, stored.ID, operations[i].ContactID)
		}
		assert.Equal(t, []string{"create", "update", "create", "update"},
			[]string{operations[0].Action, operations[1].Action, operations[2].Action, operations[3].Action})
	})

	t.Run("a row that cannot be read fails with its reason and its email, the others are written", func(t *testing.T) {
		// Another tool's own id in the id column, an invalid email and a field of the wrong type:
		// each row says why it failed instead of failing as a row without an email.
		withForeignID, wrongType, valid := f.email("foreign-id"), f.email("wrong-type"), f.email("valid")
		operations := importRows(t, fmt.Sprintf(`[
			{"id": "0V2GOPNvwqVskBbmNjoXQmvQfCn1", "email": %q},
			{"email": "not-an-email"},
			{"email": %q, "first_name": 12},
			{"email": %q}
		]`, withForeignID, wrongType, valid))

		require.Len(t, operations, 4)
		failed := map[string]string{}
		for _, operation := range operations[:3] {
			assert.Equal(t, "error", operation.Action)
			assert.NotContains(t, operation.Error, "email is required")
			failed[operation.Email] = operation.Error
		}
		assert.Contains(t, failed[withForeignID], "at index 0: id must be a UUID")
		assert.Contains(t, failed["not-an-email"], "at index 1: invalid email format")
		assert.Contains(t, failed[wrongType], "at index 2: invalid type for first_name")
		assert.Equal(t, "create", operations[3].Action)
		assert.Equal(t, valid, operations[3].Email)

		_, ok := f.byEmail(withForeignID)
		assert.False(t, ok, "a refused row creates nobody")
		_, ok = f.byEmail(wrongType)
		assert.False(t, ok, "a refused row creates nobody")
		_, ok = f.byEmail(valid)
		assert.True(t, ok)
	})

	f.identifiersAreUnique()
}

// An upsert by email alone found its contact, and before it locks that contact another call
// gives the contact a new email. The first call must not write the old email back: the
// address it was given designates nobody now, so it creates a contact there.
func TestEmailOnlyUpsertDuringRenameKeepsNewAddress(t *testing.T) {
	f := newContactIdentityFixture(t)

	oldEmail, newEmail := f.email("old"), f.email("new")
	id := f.created(fmt.Sprintf(`{"email": %q, "first_name": "Ada"}`, oldEmail))

	var rename upsertAnswer
	hook, reached := once(func() string { return id }, func() {
		rename = f.upsert(fmt.Sprintf(`{"id": %q, "email": %q}`, id, newEmail))
	})
	repository.SetContactUpsertBeforeLockHook(hook)
	late := f.upsert(fmt.Sprintf(`{"email": %q, "first_name": "Late"}`, oldEmail))
	repository.SetContactUpsertBeforeLockHook(nil)

	// The first call and the rename each reached the lock of the contact once, and the
	// first call's second run found nobody at the old email.
	require.Equal(t, int32(2), reached.Load(), "the rename ran between the lookup and the lock of the first call")
	require.Equalf(t, http.StatusOK, rename.Status, "%s", rename.Raw)
	require.Equalf(t, http.StatusOK, late.Status, "%s", late.Raw)

	renamed, ok := f.byID(id)
	require.True(t, ok)
	assert.Equal(t, storedContact{ID: id, Email: newEmail, FirstName: "Ada"}, renamed,
		"the contact keeps its new email, and the fields of a call that no longer designates it are not written")

	assert.Equal(t, "create", late.Action)
	assert.NotEqual(t, id, late.ContactID)
	created, ok := f.byEmail(oldEmail)
	require.True(t, ok)
	assert.Equal(t, storedContact{ID: late.ContactID, Email: oldEmail, FirstName: "Late"}, created)
	f.identifiersAreUnique()

	// The next call by the old email writes the contact that holds it now.
	next := f.upsert(fmt.Sprintf(`{"email": %q, "first_name": "Next"}`, oldEmail))
	require.Equalf(t, http.StatusOK, next.Status, "%s", next.Raw)
	assert.Equal(t, late.ContactID, next.ContactID)
}

// Two calls give the same new email to two contacts. Whichever commits first has it; the
// other is refused, and both contacts are kept as they were.
func TestCrossedUpsertsKeepBothContacts(t *testing.T) {
	f := newContactIdentityFixture(t)

	t.Run("two changes of email to one address", func(t *testing.T) {
		emailA, emailB, shared := f.email("a"), f.email("b"), f.email("shared")
		a := f.created(fmt.Sprintf(`{"email": %q, "first_name": "A"}`, emailA))
		b := f.created(fmt.Sprintf(`{"email": %q, "first_name": "B"}`, emailB))

		var other upsertAnswer
		hook, reached := once(func() string { return a }, func() {
			other = f.upsert(fmt.Sprintf(`{"id": %q, "email": %q}`, b, shared))
		})
		repository.SetContactUpsertBeforeLockHook(hook)
		answer := f.upsert(fmt.Sprintf(`{"id": %q, "email": %q, "first_name": "Lost"}`, a, shared))
		repository.SetContactUpsertBeforeLockHook(nil)

		require.Equal(t, int32(1), reached.Load(), "the other call ran before the lock, and the second run stopped at its lookup")
		require.Equalf(t, http.StatusOK, other.Status, "%s", other.Raw)
		require.Equalf(t, http.StatusConflict, answer.Status, "%s", answer.Raw)
		assert.Contains(t, answer.Error, b, "the conflict names the contact that holds the email")

		stored, _ := f.byID(a)
		assert.Equal(t, storedContact{ID: a, Email: emailA, FirstName: "A"}, stored)
		stored, _ = f.byID(b)
		assert.Equal(t, storedContact{ID: b, Email: shared, FirstName: "B"}, stored)
		f.identifiersAreUnique()
	})

	t.Run("two contacts exchange nothing when each takes the email the other leaves", func(t *testing.T) {
		emailA, emailB, free := f.email("left-a"), f.email("left-b"), f.email("free")
		a := f.created(fmt.Sprintf(`{"email": %q}`, emailA))
		b := f.created(fmt.Sprintf(`{"email": %q}`, emailB))

		// The first call moves A to a free address; before its lock, B moves to that
		// address and then A's old address is taken by nobody.
		var other upsertAnswer
		hook, reached := once(func() string { return a }, func() {
			other = f.upsert(fmt.Sprintf(`{"id": %q, "email": %q}`, b, free))
		})
		repository.SetContactUpsertBeforeLockHook(hook)
		answer := f.upsert(fmt.Sprintf(`{"id": %q, "email": %q}`, a, free))
		repository.SetContactUpsertBeforeLockHook(nil)

		require.Equal(t, int32(1), reached.Load())
		require.Equalf(t, http.StatusOK, other.Status, "%s", other.Raw)
		require.Equalf(t, http.StatusConflict, answer.Status, "%s", answer.Raw)
		stored, _ := f.byID(a)
		assert.Equal(t, emailA, stored.Email)
		stored, _ = f.byID(b)
		assert.Equal(t, free, stored.Email)
		_, ok := f.byEmail(emailB)
		assert.False(t, ok)
		f.identifiersAreUnique()
	})

	t.Run("a creation that meets a change of email updates the contact that took the address", func(t *testing.T) {
		emailB, wanted := f.email("mover"), f.email("wanted")
		b := f.created(fmt.Sprintf(`{"email": %q, "first_name": "B"}`, emailB))

		var other upsertAnswer
		hook, reached := once(func() string { return wanted }, func() {
			other = f.upsert(fmt.Sprintf(`{"id": %q, "email": %q}`, b, wanted))
		})
		repository.SetContactUpsertAfterLookupHook(hook)
		answer := f.upsert(fmt.Sprintf(`{"email": %q, "last_name": "Written"}`, wanted))
		repository.SetContactUpsertAfterLookupHook(nil)

		require.Equal(t, int32(1), reached.Load(), "one lookup found nobody at the address; the second run found its new holder")
		require.Equalf(t, http.StatusOK, other.Status, "%s", other.Raw)
		require.Equalf(t, http.StatusOK, answer.Status, "%s", answer.Raw)
		assert.Equal(t, "update", answer.Action)
		assert.Equal(t, b, answer.ContactID)

		var contacts int
		require.NoError(t, f.db.QueryRow(`SELECT count(*) FROM contacts WHERE email IN ($1, $2)`, emailB, wanted).Scan(&contacts))
		assert.Equal(t, 1, contacts)
		f.identifiersAreUnique()
	})
}

// An upsert found nobody for its email and its external_id, and before it inserts, an import
// creates one contact with that email and another with that external_id. The upsert must not
// leave two contacts with one identifier: it is refused, and says who holds what.
func TestImportDuringUpsertKeepsUniqueIdentifiers(t *testing.T) {
	f := newContactIdentityFixture(t)

	email, externalID := f.email("wanted"), "wanted-"+f.run
	otherEmail, otherExternalID := f.email("other"), "other-"+f.run

	var importStatus int
	var importBody []byte
	hook, reached := once(func() string { return email }, func() {
		resp, err := f.client.PostRaw("/api/contacts.import", fmt.Sprintf(`{"workspace_id": %q, "contacts": [
			{"email": %q, "external_id": %q, "first_name": "Holds the email"},
			{"email": %q, "external_id": %q, "first_name": "Holds the external id"}
		]}`, f.workspace.ID, email, otherExternalID, otherEmail, externalID))
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		importStatus = resp.StatusCode
		importBody, _ = io.ReadAll(resp.Body)
	})
	repository.SetContactUpsertAfterLookupHook(hook)
	answer := f.upsert(fmt.Sprintf(`{"email": %q, "external_id": %q, "first_name": "Late"}`, email, externalID))
	repository.SetContactUpsertAfterLookupHook(nil)

	// The upsert's lookup, then the import's first row, which carries an external_id and so
	// goes through the same upsert, row by row; the upsert's second run stopped at its lookup.
	require.Equal(t, int32(2), reached.Load(), "the import ran between the lookup and the insert")
	require.Equalf(t, http.StatusOK, importStatus, "contacts.import: %s", importBody)
	require.Equalf(t, http.StatusConflict, answer.Status, "%s", answer.Raw)

	holdsEmail, ok := f.byEmail(email)
	require.True(t, ok)
	holdsExternalID, ok := f.byEmail(otherEmail)
	require.True(t, ok)
	assert.Equal(t, storedContact{ID: holdsEmail.ID, Email: email, ExternalID: otherExternalID, FirstName: "Holds the email"}, holdsEmail)
	assert.Equal(t, storedContact{ID: holdsExternalID.ID, Email: otherEmail, ExternalID: externalID, FirstName: "Holds the external id"}, holdsExternalID)
	assert.Contains(t, answer.Error, holdsEmail.ID)
	assert.Contains(t, answer.Error, holdsExternalID.ID)

	var contacts int
	require.NoError(t, f.db.QueryRow(`SELECT count(*) FROM contacts`).Scan(&contacts))
	assert.Equal(t, 2, contacts, "the refused upsert created nobody")
	f.identifiersAreUnique()
}

// An upsert updated a contact by its email, and before it reads the contact back, the
// contact takes another email and a new contact takes the old one. The answer is the contact
// that was written, not the one that holds the email of the request now.
func TestAddressReuseBeforeReadbackReturnsUpdatedContact(t *testing.T) {
	f := newContactIdentityFixture(t)

	email, movedTo := f.email("reused"), f.email("moved")
	id := f.created(fmt.Sprintf(`{"email": %q}`, email))

	var newcomer string
	hook, reached := once(func() string { return id }, func() {
		moved := f.upsert(fmt.Sprintf(`{"id": %q, "email": %q}`, id, movedTo))
		require.Equalf(t, http.StatusOK, moved.Status, "%s", moved.Raw)
		newcomer = f.created(fmt.Sprintf(`{"email": %q, "first_name": "Newcomer"}`, email))
	})
	repository.SetContactUpsertAfterCommitHook(hook)
	answer := f.upsert(fmt.Sprintf(`{"email": %q, "first_name": "Written"}`, email))
	repository.SetContactUpsertAfterCommitHook(nil)

	// The first call and the change of email each committed a write of the contact.
	require.Equal(t, int32(2), reached.Load(), "the address changed hands between the commit and the read back")
	require.NotEmpty(t, newcomer)
	require.Equalf(t, http.StatusOK, answer.Status, "%s", answer.Raw)

	assert.Equal(t, "update", answer.Action)
	assert.Equal(t, id, answer.ContactID)
	require.NotNil(t, answer.Contact)
	assert.Equal(t, id, answer.Contact.ID, "the contact read back is the one that was written")
	assert.Equal(t, movedTo, answer.Contact.Email)
	require.NotNil(t, answer.Contact.FirstName)
	assert.Equal(t, "Written", *answer.Contact.FirstName)

	stored, _ := f.byID(newcomer)
	assert.Equal(t, storedContact{ID: newcomer, Email: email, FirstName: "Newcomer"}, stored, "the new holder of the address is untouched")
	f.identifiersAreUnique()
}

// UpsertContactInTx writes the contact in the transaction of its caller: rolled back, the
// contact is not written; and the row it returns stays locked until that transaction ends.
func TestUpsertContactInTxWritesWithTheTransactionOfItsCaller(t *testing.T) {
	f := newContactIdentityFixture(t)
	ctx := context.Background()

	email := f.email("in-tx")
	tx, err := f.db.BeginTx(ctx, nil)
	require.NoError(t, err)
	contact := &domain.Contact{Email: email, FirstName: &domain.NullableString{String: "Draft"}}
	isNew, err := repository.UpsertContactInTx(ctx, tx, contact)
	require.NoError(t, err)
	require.True(t, isNew)
	require.True(t, domain.IsContactID(contact.ID))
	require.NoError(t, tx.Rollback())
	_, ok := f.byEmail(email)
	require.False(t, ok, "rolled back with its transaction")

	id := f.created(fmt.Sprintf(`{"email": %q}`, email))

	tx, err = f.db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	contact = &domain.Contact{Email: email, FirstName: &domain.NullableString{String: "Held"}}
	isNew, err = repository.UpsertContactInTx(ctx, tx, contact)
	require.NoError(t, err)
	require.False(t, isNew)
	require.Equal(t, id, contact.ID)

	// Another connection cannot lock the row while the caller's transaction holds it.
	var locked string
	err = f.db.QueryRowContext(ctx, `SELECT id::text FROM contacts WHERE id = $1::uuid FOR UPDATE NOWAIT`, id).Scan(&locked)
	require.Error(t, err, "the contact is locked until the caller commits")
	assert.Contains(t, err.Error(), "could not obtain lock")

	// A unique violation leaves the caller a transaction it must roll back.
	taken := f.email("taken")
	f.created(fmt.Sprintf(`{"email": %q, "external_id": %q}`, taken, "taken-"+f.run))
	require.NoError(t, tx.Commit())

	tx, err = f.db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	raced := f.email("raced")
	hook, reached := once(func() string { return raced }, func() {
		f.created(fmt.Sprintf(`{"email": %q}`, raced))
	})
	repository.SetContactUpsertAfterLookupHook(hook)
	_, err = repository.UpsertContactInTx(ctx, tx, &domain.Contact{Email: raced})
	repository.SetContactUpsertAfterLookupHook(nil)
	require.Equal(t, int32(2), reached.Load(), "the other call created the contact between the lookup and the insert")
	require.ErrorIs(t, err, domain.ErrContactUpsertUniqueViolation)
	require.ErrorIs(t, err, domain.ErrContactUpsertRetry)
	_, err = tx.ExecContext(ctx, `SELECT 1`)
	require.Error(t, err, "PostgreSQL aborted the transaction")
}
