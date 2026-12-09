package domain

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestParseContactCompaniesInput(t *testing.T) {
	parse := func(contact string) *ContactCompaniesInput {
		return ParseContactCompaniesInput(gjson.Parse(contact))
	}

	t.Run("absent and null are not a declaration, an empty list is", func(t *testing.T) {
		assert.Nil(t, parse(`{"email":"a@x.io"}`))
		assert.Nil(t, parse(`{"companies":null}`))
		got := parse(`{"companies":[]}`)
		require.NotNil(t, got)
		assert.NoError(t, got.ParseErr)
		assert.Empty(t, got.Entries)
	})

	t.Run("each entry designates its company and says role and set_primary in three states", func(t *testing.T) {
		got := parse(`{"companies":[
			{"company_id":"c1","role":"CTO","set_primary":true},
			{"external_id":"crm-2","role":null},
			{"domain":"acme.com","set_primary":false},
			{"domain":"beta.com","role":"  "}
		]}`)
		require.NotNil(t, got)
		require.NoError(t, got.ParseErr)
		require.Len(t, got.Entries, 4)
		assert.Equal(t, CompanyRef{ID: "c1"}, got.Entries[0].Company)
		assert.Equal(t, &NullableString{String: "CTO"}, got.Entries[0].Role)
		assert.Equal(t, true, *got.Entries[0].SetPrimary)
		assert.Equal(t, CompanyRef{ExternalID: "crm-2"}, got.Entries[1].Company)
		assert.Equal(t, &NullableString{IsNull: true}, got.Entries[1].Role)
		assert.Nil(t, got.Entries[1].SetPrimary)
		assert.Equal(t, CompanyRef{Domain: "acme.com"}, got.Entries[2].Company)
		assert.Nil(t, got.Entries[2].Role, "absent keeps the stored role")
		assert.Equal(t, false, *got.Entries[2].SetPrimary)
		assert.False(t, got.Entries[0].Derived)
	})

	t.Run("an entry read back from a contact read designates its company by company_id", func(t *testing.T) {
		got := parse(`{"companies":[{"company_id":"c1","external_id":"crm-1","name":"Acme","domain":"acme.com",
			"role":"CTO","is_primary":true,"primary_explicit":true,"source":"api","created_at":"2026-12-01T00:00:00Z"}]}`)
		require.NotNil(t, got)
		require.NoError(t, got.ParseErr)
		require.Len(t, got.Entries, 1)
		assert.Equal(t, CompanyRef{ID: "c1"}, got.Entries[0].Company, "the company's other identifiers do not designate it again")
		assert.Equal(t, &NullableString{String: "CTO"}, got.Entries[0].Role)
		assert.Nil(t, got.Entries[0].SetPrimary, "is_primary is read, never written: the primary is kept")
		require.NoError(t, got.validate())

		got = parse(`{"companies":[{"company_id":"  ","domain":"acme.com"}]}`)
		require.NoError(t, got.ParseErr)
		assert.Equal(t, CompanyRef{Domain: "acme.com"}, got.Entries[0].Company, "a blank company_id designates nothing")
		require.NoError(t, got.validate())

		got = parse(`{"companies":[{"external_id":"crm-1","domain":"acme.com"}]}`)
		require.NoError(t, got.ParseErr)
		assert.Error(t, got.validate(), "without company_id, two identifiers stay ambiguous")
	})

	for _, tc := range []struct{ name, contact, msg string }{
		{"not a list", `{"companies":{"company_id":"c1"}}`, "companies must be an array"},
		{"an entry not an object", `{"companies":["c1"]}`, "companies[0] must be an object"},
		{"a role not a string", `{"companies":[{"company_id":"c1","role":3}]}`, "companies[0].role must be a string or null"},
		{"set_primary not a boolean", `{"companies":[{"company_id":"c1","set_primary":"yes"}]}`, "companies[0].set_primary must be a boolean"},
		{"an id not a string", `{"companies":[{"company_id":1}]}`, "companies[0].company_id must be a string"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := parse(tc.contact)
			require.NotNil(t, got)
			assert.EqualError(t, got.ParseErr, tc.msg)
		})
	}
}

func TestContactValidateChecksItsCompanies(t *testing.T) {
	valid := func(input *ContactCompaniesInput) error {
		c := &Contact{Email: "a@example.com", Companies: input}
		return c.Validate()
	}
	assert.NoError(t, valid(nil))
	assert.NoError(t, valid(&ContactCompaniesInput{}))
	assert.EqualError(t, valid(&ContactCompaniesInput{ParseErr: assertErr("companies must be an array")}), "companies must be an array")
	assert.ErrorContains(t, valid(&ContactCompaniesInput{Entries: []ContactCompanyEntry{{}}}), "companies[0]")
	assert.ErrorContains(t, valid(&ContactCompaniesInput{Entries: []ContactCompanyEntry{{Company: CompanyRef{ID: "c1"}, Role: &NullableString{String: strings.Repeat("r", 101)}}}}), "companies[0].role")

	tooMany := make([]ContactCompanyEntry, MaxCompaniesPerContact+1)
	for i := range tooMany {
		tooMany[i] = ContactCompanyEntry{Company: CompanyRef{ID: strings.Repeat("c", i+1)}}
	}
	assert.ErrorIs(t, valid(&ContactCompaniesInput{Entries: tooMany}), ErrTooManyCompanies)
	assert.NoError(t, valid(&ContactCompaniesInput{Entries: tooMany[:MaxCompaniesPerContact]}))
}

type assertErr string

func (e assertErr) Error() string { return string(e) }
