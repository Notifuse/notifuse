package domain

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCompanyRefValidate(t *testing.T) {
	for _, tc := range []struct {
		name string
		ref  CompanyRef
		want CompanyRef
		ok   bool
	}{
		{"id", CompanyRef{ID: " abc "}, CompanyRef{ID: "abc"}, true},
		{"external_id", CompanyRef{ExternalID: "crm-1"}, CompanyRef{ExternalID: "crm-1"}, true},
		{"domain normalized", CompanyRef{Domain: "WWW.Acme.com."}, CompanyRef{Domain: "acme.com"}, true},
		{"www.io stays", CompanyRef{Domain: "www.io"}, CompanyRef{Domain: "www.io"}, true},
		{"a pasted address, as companies.upsert takes it", CompanyRef{Domain: "https://www.Acme.com:443/about?x=1#top"}, CompanyRef{Domain: "acme.com"}, true},
		{"a webmail is refused, as in companies.list", CompanyRef{Domain: "gmail.com"}, CompanyRef{}, false},
		{"none", CompanyRef{}, CompanyRef{}, false},
		{"two", CompanyRef{ID: "a", ExternalID: "b"}, CompanyRef{}, false},
		{"invalid domain", CompanyRef{Domain: "not a domain"}, CompanyRef{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ref := tc.ref
			err := ref.Validate()
			if !tc.ok {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, ref)
		})
	}
	ref := CompanyRef{Domain: "gmail.com"}
	assert.ErrorIs(t, ref.Validate(), ErrFreeMailCompanyDomain)
}

func TestValidateContactCompanyEntries(t *testing.T) {
	yes := true
	no := false
	require.NoError(t, ValidateContactCompanyEntries(nil))
	entries := []ContactCompanyEntry{{Company: CompanyRef{ID: "a"}, Role: &NullableString{String: "  CTO "}, SetPrimary: &yes}, {Company: CompanyRef{ID: "b"}, SetPrimary: &no}}
	require.NoError(t, ValidateContactCompanyEntries(entries))
	assert.Equal(t, "CTO", entries[0].Role.String)
	assert.ErrorIs(t, ValidateContactCompanyEntries([]ContactCompanyEntry{{Company: CompanyRef{ID: "a"}, SetPrimary: &yes}, {Company: CompanyRef{ID: "b"}, SetPrimary: &yes}}), ErrMultiplePrimaryCompanies)
	err := ValidateContactCompanyEntries([]ContactCompanyEntry{{Company: CompanyRef{ID: "a"}, Role: &NullableString{String: strings.Repeat("r", 101)}}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "companies[0].role")
	require.NoError(t, ValidateContactCompanyEntries([]ContactCompanyEntry{{Company: CompanyRef{ID: "a"}, Role: &NullableString{String: strings.Repeat("é", 100)}}}))
	err = ValidateContactCompanyEntries([]ContactCompanyEntry{{Company: CompanyRef{}}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "companies[0]")
}
