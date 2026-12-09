package domain

import (
	"errors"
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The contacts a lookup can find, by the identifier that designates them.
const (
	contactA = "0193f0a0-0000-7000-8000-00000000000a"
	contactB = "0193f0a0-0000-7000-8000-00000000000b"
	contactC = "0193f0a0-0000-7000-8000-00000000000c"
)

func TestResolveContactUpsert(t *testing.T) {
	type want struct {
		action    ContactUpsertAction
		contactID string
		// One of these, or none.
		notFound, emailRequired, identifierRequired, conflict, renameRefused bool
	}
	create := want{action: ContactUpsertCreate}
	update := func(id string) want { return want{action: ContactUpsertUpdate, contactID: id} }

	cases := []struct {
		name   string
		lookup ContactUpsertLookup
		want   want
		// noRename gives the result for a caller that may not change a contact's email, when it
		// differs from the result for one that may.
		noRename *want
	}{
		// No identifier at all.
		{name: "nothing given", lookup: ContactUpsertLookup{}, want: want{identifierRequired: true}},

		// Email alone.
		{name: "email, unknown: created", lookup: ContactUpsertLookup{Email: "x@example.com"}, want: create},
		{name: "email, known: updated", lookup: ContactUpsertLookup{Email: "x@example.com", ByEmail: contactA}, want: update(contactA)},

		// External id alone.
		{name: "external_id, unknown: a creation needs an email", lookup: ContactUpsertLookup{ExternalID: "crm-1"}, want: want{emailRequired: true}},
		{name: "external_id, known: updated", lookup: ContactUpsertLookup{ExternalID: "crm-1", ByExternalID: contactA}, want: update(contactA)},

		// Id alone, and an unknown id whatever comes with it.
		{name: "id, known: updated", lookup: ContactUpsertLookup{ID: contactA, ByID: contactA}, want: update(contactA)},
		{name: "id, unknown", lookup: ContactUpsertLookup{ID: contactA}, want: want{notFound: true}},
		{name: "id unknown, email known", lookup: ContactUpsertLookup{ID: contactA, Email: "x@example.com", ByEmail: contactB}, want: want{notFound: true}},
		{name: "id unknown, email unknown", lookup: ContactUpsertLookup{ID: contactA, Email: "x@example.com"}, want: want{notFound: true}},
		{name: "id unknown, external_id known", lookup: ContactUpsertLookup{ID: contactA, ExternalID: "crm-1", ByExternalID: contactB}, want: want{notFound: true}},
		{name: "id unknown, email and external_id known", lookup: ContactUpsertLookup{ID: contactA, Email: "x@example.com", ExternalID: "crm-1", ByEmail: contactB, ByExternalID: contactB}, want: want{notFound: true}},

		// Email and external id.
		{name: "email and external_id, both unknown: created", lookup: ContactUpsertLookup{Email: "x@example.com", ExternalID: "crm-1"}, want: create},
		{name: "email and external_id, same contact", lookup: ContactUpsertLookup{Email: "x@example.com", ExternalID: "crm-1", ByEmail: contactA, ByExternalID: contactA}, want: update(contactA)},
		{name: "email known, external_id unknown: the contact takes the external_id", lookup: ContactUpsertLookup{Email: "x@example.com", ExternalID: "crm-1", ByEmail: contactA}, want: update(contactA)},
		{name: "external_id known, email unknown: the contact changes email",
			lookup: ContactUpsertLookup{Email: "new@example.com", ExternalID: "crm-1", ByExternalID: contactA},
			want:   update(contactA), noRename: &want{renameRefused: true}},
		{name: "email and external_id, two contacts", lookup: ContactUpsertLookup{Email: "x@example.com", ExternalID: "crm-1", ByEmail: contactA, ByExternalID: contactB}, want: want{conflict: true}},

		// Id and email.
		{name: "id and email, same contact", lookup: ContactUpsertLookup{ID: contactA, Email: "x@example.com", ByID: contactA, ByEmail: contactA}, want: update(contactA)},
		{name: "id known, email unknown: the contact changes email",
			lookup: ContactUpsertLookup{ID: contactA, Email: "new@example.com", ByID: contactA},
			want:   update(contactA), noRename: &want{renameRefused: true}},
		{name: "id and email, two contacts", lookup: ContactUpsertLookup{ID: contactA, Email: "x@example.com", ByID: contactA, ByEmail: contactB}, want: want{conflict: true}},

		// Id and external id.
		{name: "id and external_id, same contact", lookup: ContactUpsertLookup{ID: contactA, ExternalID: "crm-1", ByID: contactA, ByExternalID: contactA}, want: update(contactA)},
		{name: "id known, external_id unknown: the contact takes the external_id", lookup: ContactUpsertLookup{ID: contactA, ExternalID: "crm-2", ByID: contactA}, want: update(contactA)},
		{name: "id and external_id, two contacts", lookup: ContactUpsertLookup{ID: contactA, ExternalID: "crm-1", ByID: contactA, ByExternalID: contactB}, want: want{conflict: true}},

		// All three.
		{name: "all three, same contact", lookup: ContactUpsertLookup{ID: contactA, Email: "x@example.com", ExternalID: "crm-1", ByID: contactA, ByEmail: contactA, ByExternalID: contactA}, want: update(contactA)},
		{name: "id known, email and external_id unknown: both change",
			lookup: ContactUpsertLookup{ID: contactA, Email: "new@example.com", ExternalID: "crm-2", ByID: contactA},
			want:   update(contactA), noRename: &want{renameRefused: true}},
		{name: "id and external_id one contact, email unknown: the contact changes email",
			lookup: ContactUpsertLookup{ID: contactA, Email: "new@example.com", ExternalID: "crm-1", ByID: contactA, ByExternalID: contactA},
			want:   update(contactA), noRename: &want{renameRefused: true}},
		{name: "id and email one contact, external_id another", lookup: ContactUpsertLookup{ID: contactA, Email: "x@example.com", ExternalID: "crm-1", ByID: contactA, ByEmail: contactA, ByExternalID: contactB}, want: want{conflict: true}},
		{name: "id and external_id one contact, email another", lookup: ContactUpsertLookup{ID: contactA, Email: "x@example.com", ExternalID: "crm-1", ByID: contactA, ByEmail: contactB, ByExternalID: contactA}, want: want{conflict: true}},
		{name: "email and external_id one contact, id another", lookup: ContactUpsertLookup{ID: contactA, Email: "x@example.com", ExternalID: "crm-1", ByID: contactA, ByEmail: contactB, ByExternalID: contactB}, want: want{conflict: true}},
		{name: "three contacts", lookup: ContactUpsertLookup{ID: contactA, Email: "x@example.com", ExternalID: "crm-1", ByID: contactA, ByEmail: contactB, ByExternalID: contactC}, want: want{conflict: true}},
	}

	check := func(t *testing.T, lookup ContactUpsertLookup, canRename bool, w want) {
		t.Helper()
		decision, err := ResolveContactUpsert(lookup, canRename)
		var conflict *ErrContactIdentityConflict
		switch {
		case w.notFound:
			require.ErrorIs(t, err, ErrContactNotFound)
		case w.emailRequired:
			require.ErrorIs(t, err, ErrContactEmailRequired)
		case w.identifierRequired:
			require.ErrorIs(t, err, ErrContactIdentifierRequired)
		case w.conflict:
			require.True(t, errors.As(err, &conflict), "got %v", err)
			assert.False(t, conflict.RenameRefused)
			assert.Equal(t, lookup, conflict.Lookup, "the conflict says which identifier designates which contact")
		case w.renameRefused:
			require.True(t, errors.As(err, &conflict), "got %v", err)
			assert.True(t, conflict.RenameRefused)
		default:
			require.NoError(t, err)
			assert.Equal(t, w.action, decision.Action)
			assert.Equal(t, w.contactID, decision.ContactID)
		}
		if err != nil {
			assert.Empty(t, decision.Action, "a refusal decides nothing")
			assert.Empty(t, decision.ContactID)
		}
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			check(t, tc.lookup, true, tc.want)
		})
		t.Run(tc.name+" (caller that cannot change an email)", func(t *testing.T) {
			w := tc.want
			if tc.noRename != nil {
				w = *tc.noRename
			}
			check(t, tc.lookup, false, w)
		})
	}
}

// A lookup result names a contact for an identifier that was not given only by mistake of
// the caller: the rule reads what each given identifier designates, nothing else.
func TestResolveContactUpsert_IgnoresWhatAnIdentifierNotGivenDesignates(t *testing.T) {
	decision, err := ResolveContactUpsert(ContactUpsertLookup{Email: "x@example.com", ByEmail: contactA, ByID: contactB, ByExternalID: contactC}, true)
	require.NoError(t, err)
	assert.Equal(t, ContactUpsertDecision{Action: ContactUpsertUpdate, ContactID: contactA}, decision)
}

func TestErrContactIdentityConflict_Error(t *testing.T) {
	err := &ErrContactIdentityConflict{Lookup: ContactUpsertLookup{
		ID: contactA, Email: "x@example.com", ExternalID: "crm-1", ByID: contactA, ByEmail: contactB, ByExternalID: contactA,
	}}
	assert.Equal(t,
		`the identifiers given designate different contacts: id "`+contactA+`" is contact `+contactA+
			`, email "x@example.com" is contact `+contactB+`, external_id "crm-1" is contact `+contactA,
		err.Error())

	// An identifier that designates nobody is not part of the disagreement.
	err = &ErrContactIdentityConflict{Lookup: ContactUpsertLookup{
		Email: "x@example.com", ExternalID: "crm-1", ByEmail: contactA, ByExternalID: contactB,
	}}
	assert.Equal(t,
		`the identifiers given designate different contacts: email "x@example.com" is contact `+contactA+`, external_id "crm-1" is contact `+contactB,
		err.Error())

	err = &ErrContactIdentityConflict{RenameRefused: true, Lookup: ContactUpsertLookup{
		Email: "new@example.com", ExternalID: "crm-1", ByExternalID: contactA,
	}}
	assert.Equal(t,
		`external_id "crm-1" is contact `+contactA+`, whose email is not "new@example.com", and this request cannot change the email of a contact`,
		err.Error())

	assert.Equal(t, "the contact was changed by another request at the same time: try again", (&ErrContactIdentityConflict{}).Error())
}

func TestApplyContactUpsertOptions(t *testing.T) {
	assert.Equal(t, ContactUpsertOptions{}, ApplyContactUpsertOptions())
	assert.Equal(t, ContactUpsertOptions{EmailOnly: true}, ApplyContactUpsertOptions(ContactUpsertEmailOnly()))
	assert.Equal(t, ContactUpsertOptions{NoRename: true}, ApplyContactUpsertOptions(ContactUpsertNoRename()))
	assert.Equal(t, ContactUpsertOptions{EmailOnly: true, NoRename: true}, ApplyContactUpsertOptions(ContactUpsertEmailOnly(), nil, ContactUpsertNoRename()))
	assert.Equal(t, ContactUpsertOptions{KeepNulls: true}, ApplyContactUpsertOptions(ContactUpsertKeepNulls()))
}

// A field given as null becomes a field not given, whatever its type, so that merging the
// contact erases nothing; what the contact fills is kept, and the contact given is not
// changed.
func TestContactWithoutNullsDropsEveryFieldGivenAsNull(t *testing.T) {
	given, err := FromJSON(`{
		"email": "a@example.com",
		"external_id": null,
		"first_name": null,
		"last_name": "Lovelace",
		"custom_number_1": null,
		"custom_number_2": 7,
		"custom_datetime_1": null,
		"custom_json_1": null,
		"custom_json_2": {"k": "v"},
		"tracking_opens_consent": null,
		"tracking_clicks_consent": "denied"
	}`)
	require.NoError(t, err)
	require.NotNil(t, given.FirstName, "a JSON null is a field given as null")
	require.True(t, given.FirstName.IsNull)

	kept := given.WithoutNulls()

	assert.Equal(t, "a@example.com", kept.Email)
	assert.Nil(t, kept.ExternalID)
	assert.Nil(t, kept.FirstName)
	assert.Nil(t, kept.CustomNumber1)
	assert.Nil(t, kept.CustomDatetime1)
	assert.Nil(t, kept.CustomJSON1)
	assert.Nil(t, kept.TrackingOpensConsent)
	assert.Equal(t, "Lovelace", kept.LastName.String)
	assert.Equal(t, float64(7), kept.CustomNumber2.Float64)
	assert.NotNil(t, kept.CustomJSON2)
	assert.Equal(t, "denied", kept.TrackingClicksConsent.String)
	assert.NotNil(t, given.FirstName, "the contact given keeps its nulls")

	// Every nullable field is covered: a contact whose fields are all null keeps none.
	all := reflect.ValueOf(&Contact{}).Elem()
	nullable := 0
	for i := 0; i < all.NumField(); i++ {
		field := all.Field(i)
		if field.Kind() != reflect.Ptr || field.Type().Elem().Kind() != reflect.Struct {
			continue
		}
		if _, ok := field.Type().Elem().FieldByName("IsNull"); !ok {
			continue
		}
		value := reflect.New(field.Type().Elem())
		value.Elem().FieldByName("IsNull").SetBool(true)
		field.Set(value)
		nullable++
	}
	require.Positive(t, nullable)
	stripped := reflect.ValueOf(all.Addr().Interface().(*Contact).WithoutNulls()).Elem()
	for i := 0; i < stripped.NumField(); i++ {
		if field := stripped.Field(i); field.Kind() == reflect.Ptr {
			assert.True(t, field.IsNil(), stripped.Type().Field(i).Name)
		}
	}
}

// An empty external_id is stored as none, so in a merge it is a field not given, as it is in
// the import's single statement: the stored external_id stays.
func TestContactWithoutNullsDropsAnEmptyExternalID(t *testing.T) {
	for _, raw := range []string{`""`, `"   "`} {
		given, err := FromJSON(`{"email": "a@example.com", "external_id": ` + raw + `, "first_name": "Ada"}`)
		require.NoError(t, err)
		require.NotNil(t, given.ExternalID, raw)

		kept := given.WithoutNulls()
		assert.Nil(t, kept.ExternalID, raw)
		assert.Equal(t, "Ada", kept.FirstName.String)
	}

	given, err := FromJSON(`{"email": "a@example.com", "external_id": "crm-1"}`)
	require.NoError(t, err)
	assert.Equal(t, "crm-1", given.WithoutNulls().ExternalID.String, "a filled external_id is kept")
}

// A contact is designated to a repository by its id, or by its email when the value
// carries none.
func TestContactReference(t *testing.T) {
	const id = "0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"
	assert.Equal(t, id, (&Contact{ID: id, Email: "a@example.com"}).Reference())
	assert.Equal(t, "a@example.com", (&Contact{Email: "a@example.com"}).Reference())
}
