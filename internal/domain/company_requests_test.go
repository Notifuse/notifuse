package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCompanyFromJSON(t *testing.T) {
	t.Run("null clears, absent keeps, value sets", func(t *testing.T) {
		c, err := CompanyFromJSON(json.RawMessage(`{"name":"Acme","city":null,"industry":"SaaS","employee_count":null,"custom_datetime_1":null,"custom_json_1":null}`))
		require.NoError(t, err)
		assert.Equal(t, "Acme", c.Name)
		require.NotNil(t, c.City)
		assert.True(t, c.City.IsNull)
		require.NotNil(t, c.Industry)
		assert.Equal(t, "SaaS", c.Industry.String)
		assert.False(t, c.Industry.IsNull)
		require.NotNil(t, c.EmployeeCount)
		assert.True(t, c.EmployeeCount.IsNull)
		require.NotNil(t, c.CustomDatetime1)
		assert.True(t, c.CustomDatetime1.IsNull)
		require.NotNil(t, c.CustomJSON1)
		assert.True(t, c.CustomJSON1.IsNull)
		assert.Nil(t, c.Country, "a field left out keeps the stored value")
		assert.Nil(t, c.Domains, "domains left out keep the list")
	})

	t.Run("a name given empty or null is refused: the name cannot be emptied", func(t *testing.T) {
		for _, raw := range []string{`{"id":"c1","name":""}`, `{"id":"c1","name":"   "}`, `{"id":"c1","name":null}`} {
			_, err := CompanyFromJSON(json.RawMessage(raw))
			assert.ErrorIs(t, err, ErrCompanyNameEmpty, raw)
		}
		c, err := CompanyFromJSON(json.RawMessage(`{"id":"c1","city":"Lyon"}`))
		require.NoError(t, err)
		assert.Empty(t, c.Name, "a name left out keeps the stored one")
	})

	t.Run("figures and dates of a response are ignored", func(t *testing.T) {
		c, err := CompanyFromJSON(json.RawMessage(`{"name":"Acme","created_at":"2020-01-01T00:00:00Z","updated_at":"2020-01-01T00:00:00Z","stats":{"contact_count":3}}`))
		require.NoError(t, err)
		assert.True(t, c.CreatedAt.IsZero())
		assert.True(t, c.UpdatedAt.IsZero())
		assert.Nil(t, c.Stats)
	})

	t.Run("an empty list of domains removes them", func(t *testing.T) {
		c, err := CompanyFromJSON(json.RawMessage(`{"id":"x","domains":[]}`))
		require.NoError(t, err)
		require.NotNil(t, c.Domains)
		assert.Empty(t, c.Domains)
	})

	for _, raw := range []string{``, `null`, `  `} {
		t.Run(fmt.Sprintf("missing company %q", raw), func(t *testing.T) {
			_, err := CompanyFromJSON(json.RawMessage(raw))
			assert.EqualError(t, err, "company is required")
		})
	}
	t.Run("invalid JSON", func(t *testing.T) {
		_, err := CompanyFromJSON(json.RawMessage(`{"name":1}`))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid company")
	})
}

func TestUpsertCompanyRequestValidate(t *testing.T) {
	r := UpsertCompanyRequest{WorkspaceID: "ws", Company: json.RawMessage(`{"name":" Acme ","domains":["WWW.Acme.com"]}`)}
	c, err := r.Validate()
	require.NoError(t, err)
	assert.Equal(t, "Acme", c.Name)
	assert.Equal(t, []string{"acme.com"}, c.Domains)

	_, err = (&UpsertCompanyRequest{Company: json.RawMessage(`{}`)}).Validate()
	assert.EqualError(t, err, "workspace_id is required")
	_, err = (&UpsertCompanyRequest{WorkspaceID: "ws"}).Validate()
	assert.EqualError(t, err, "company is required")
	_, err = (&UpsertCompanyRequest{WorkspaceID: "ws", Company: json.RawMessage(`{"domains":["gmail.com"]}`)}).Validate()
	assert.ErrorIs(t, err, ErrFreeMailCompanyDomain)

	var req UpsertCompanyRequest
	require.NoError(t, json.Unmarshal([]byte(`{"workspace_id":"ws","create_only":true,"company":{"name":"Acme"}}`), &req))
	assert.True(t, req.CreateOnly)
	_, err = req.Validate()
	require.NoError(t, err)
	assert.Equal(t, UpsertCompanyOptions{CreateOnly: true}, req.Options())
	assert.Equal(t, UpsertCompanyOptions{}, (&UpsertCompanyRequest{}).Options())

	_, err = (&UpsertCompanyRequest{WorkspaceID: "ws", CreateOnly: true, Company: json.RawMessage(`{"id":"co","name":"Acme"}`)}).Validate()
	assert.EqualError(t, err, "create_only cannot be used with an id")
}

func TestErrCompanyAlreadyExists(t *testing.T) {
	err := error(&ErrCompanyAlreadyExists{CompanyID: "co"})
	assert.EqualError(t, err, "company already exists")
	var exists *ErrCompanyAlreadyExists
	require.True(t, errors.As(fmt.Errorf("failed to upsert company: %w", err), &exists))
	assert.Equal(t, "co", exists.CompanyID)
}

func TestImportCompaniesRequestValidate(t *testing.T) {
	assert.EqualError(t, (&ImportCompaniesRequest{}).Validate(), "workspace_id is required")
	assert.EqualError(t, (&ImportCompaniesRequest{WorkspaceID: "ws"}).Validate(), "companies is required")
	many := make([]json.RawMessage, MaxCompaniesPerImport+1)
	assert.EqualError(t, (&ImportCompaniesRequest{WorkspaceID: "ws", Companies: many}).Validate(), "at most 1000 companies per call")
	assert.NoError(t, (&ImportCompaniesRequest{WorkspaceID: "ws", Companies: many[:MaxCompaniesPerImport]}).Validate())
}

func TestDeleteCompanyRequestValidate(t *testing.T) {
	assert.EqualError(t, (&DeleteCompanyRequest{ID: "x"}).Validate(), "workspace_id is required")
	assert.EqualError(t, (&DeleteCompanyRequest{WorkspaceID: "ws", ID: " "}).Validate(), "id is required")
	r := DeleteCompanyRequest{WorkspaceID: "ws", ID: " x "}
	require.NoError(t, r.Validate())
	assert.Equal(t, "x", r.ID)
}

func TestCompanyLinkRequestJSONAndValidate(t *testing.T) {
	decode := func(t *testing.T, body string) CompanyLinkRequest {
		t.Helper()
		var r CompanyLinkRequest
		require.NoError(t, json.Unmarshal([]byte(body), &r))
		return r
	}

	t.Run("role left out, null, or given", func(t *testing.T) {
		r := decode(t, `{"workspace_id":"ws","company_id":"co","contacts":[{"email":"a@b.io"}]}`)
		assert.Nil(t, r.Role)
		r = decode(t, `{"workspace_id":"ws","company_id":"co","contacts":[{"email":"a@b.io"}],"role":null}`)
		require.NotNil(t, r.Role)
		assert.True(t, r.Role.IsNull)
		r = decode(t, `{"workspace_id":"ws","domain":"Acme.com","contacts":[{"contact_id":"x"}],"role":" CTO ","set_primary":true}`)
		require.NoError(t, r.Validate())
		assert.Equal(t, "acme.com", r.Company.Domain)
		e := r.Entry()
		assert.Equal(t, "CTO", e.Role.String)
		require.NotNil(t, e.SetPrimary)
		assert.True(t, *e.SetPrimary)
	})

	t.Run("a role that is not a string is refused", func(t *testing.T) {
		var r CompanyLinkRequest
		assert.Error(t, json.Unmarshal([]byte(`{"role":3}`), &r))
	})

	for _, tc := range []struct {
		name string
		body string
		want string
	}{
		{"no workspace", `{"company_id":"co","contacts":[{"email":"a@b.io"}]}`, "workspace_id is required"},
		{"no company", `{"workspace_id":"ws","contacts":[{"email":"a@b.io"}]}`, "exactly one of company_id (id in companies.get), external_id or domain"},
		{"two company identifiers", `{"workspace_id":"ws","company_id":"co","domain":"acme.com","contacts":[{"email":"a@b.io"}]}`, "exactly one of company_id (id in companies.get), external_id or domain"},
		{"no contacts", `{"workspace_id":"ws","company_id":"co"}`, "contacts is required"},
		{"a contact without identifier", `{"workspace_id":"ws","company_id":"co","contacts":[{"email":"a@b.io"},{"email":" "}]}`, "contacts[1]: contact_id or email is required"},
		{"role too long", `{"workspace_id":"ws","company_id":"co","contacts":[{"email":"a@b.io"}],"role":"` + strings.Repeat("r", 101) + `"}`, "role must be at most 100 characters"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := decode(t, tc.body)
			err := r.Validate()
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}

	t.Run("at most 1000 contacts", func(t *testing.T) {
		r := CompanyLinkRequest{WorkspaceID: "ws", Company: CompanyRef{ID: "co"}, Contacts: make([]CompanyLinkContact, MaxContactsPerCompanyLink+1)}
		for i := range r.Contacts {
			r.Contacts[i].Email = "a@b.io"
		}
		assert.EqualError(t, r.Validate(), "at most 1000 contacts per call")
		r.Contacts = r.Contacts[:MaxContactsPerCompanyLink]
		assert.NoError(t, r.Validate())
	})

	t.Run("a malformed contact id or email is left to the write, which answers contact_not_found", func(t *testing.T) {
		r := decode(t, `{"workspace_id":"ws","company_id":"co","contacts":[{"contact_id":"nope"},{"email":"not-an-email"}]}`)
		assert.NoError(t, r.Validate())
	})
}

func TestSetPrimaryCompanyRequestValidate(t *testing.T) {
	r := SetPrimaryCompanyRequest{WorkspaceID: "ws", Domain: " WWW.Acme.com ", Email: " a@b.io "}
	require.NoError(t, r.Validate())
	assert.Equal(t, CompanyRef{Domain: "acme.com"}, r.Ref())
	assert.Equal(t, "a@b.io", r.Email)

	assert.EqualError(t, (&SetPrimaryCompanyRequest{CompanyID: "co", Email: "a@b.io"}).Validate(), "workspace_id is required")
	assert.Error(t, (&SetPrimaryCompanyRequest{WorkspaceID: "ws", Email: "a@b.io"}).Validate())
	assert.EqualError(t, (&SetPrimaryCompanyRequest{WorkspaceID: "ws", CompanyID: "co"}).Validate(), "contact_id or email is required")
}
