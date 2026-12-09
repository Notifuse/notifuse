package domain

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCompanyContactsQueryValidate(t *testing.T) {
	id := "0b6f5c9e-3a51-4d6c-9a43-6f0c1f5d2e11"
	for _, tc := range []struct {
		name    string
		q       CompanyContactsQuery
		wantErr string
		limit   int
	}{
		{"default limit", CompanyContactsQuery{CompanyID: " c1 "}, "", DefaultCompanyContactsLimit},
		{"limit kept", CompanyContactsQuery{CompanyID: "c1", Limit: 1000}, "", 1000},
		{"no company", CompanyContactsQuery{}, "company_id is required", 0},
		{"limit too high", CompanyContactsQuery{CompanyID: "c1", Limit: 1001}, "limit must be between 1 and 1000", 0},
		{"negative limit", CompanyContactsQuery{CompanyID: "c1", Limit: -1}, "limit must be between 1 and 1000", 0},
		{"valid cursor", CompanyContactsQuery{CompanyID: "c1", Cursor: EncodeCompanyContactsCursor(id)}, "", DefaultCompanyContactsLimit},
		{"cursor not base64", CompanyContactsQuery{CompanyID: "c1", Cursor: "%%%"}, ErrInvalidCompanyCursor.Error(), 0},
		{"cursor not a contact id", CompanyContactsQuery{CompanyID: "c1", Cursor: EncodeCompanyContactsCursor("x")}, ErrInvalidCompanyCursor.Error(), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.q.Validate()
			if tc.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, "c1", tc.q.CompanyID)
			assert.Equal(t, tc.limit, tc.q.Limit)
		})
	}
	got, err := DecodeCompanyContactsCursor(EncodeCompanyContactsCursor(id))
	require.NoError(t, err)
	assert.Equal(t, id, got)
}

func TestContactWithCompaniesJSONKeepsContactFieldsAndCompanies(t *testing.T) {
	first := "Ada"
	c := ContactWithCompanies{
		Contact:   &Contact{ID: "id-1", Email: "ada@acme.com", FirstName: &NullableString{String: first}},
		Companies: []ContactCompany{{CompanyID: "co", Name: "Acme", IsPrimary: true, Source: "api", CreatedAt: time.Unix(0, 0).UTC()}},
	}
	raw, err := json.Marshal(c)
	require.NoError(t, err)
	var m map[string]interface{}
	require.NoError(t, json.Unmarshal(raw, &m))
	assert.Equal(t, "ada@acme.com", m["email"])
	assert.Equal(t, "Ada", m["first_name"])
	companies, ok := m["companies"].([]interface{})
	require.True(t, ok)
	require.Len(t, companies, 1)
	assert.Equal(t, "co", companies[0].(map[string]interface{})["company_id"])

	// No companies is an empty list, not null: a client iterates it without a check.
	raw, err = json.Marshal(ContactWithCompanies{Contact: &Contact{Email: "a@b.c"}, Companies: []ContactCompany{}})
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"companies":[]`)
}
