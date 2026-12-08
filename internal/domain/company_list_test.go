package domain

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCompanyListQueryValidate(t *testing.T) {
	t.Run("trims, normalizes the domain and sets the default limit", func(t *testing.T) {
		q := CompanyListQuery{Search: "  acme ", ExternalID: " crm-1 ", Domain: " WWW.Acme.COM "}
		require.NoError(t, q.Validate())
		assert.Equal(t, "acme", q.Search)
		assert.Equal(t, "crm-1", q.ExternalID)
		assert.Equal(t, "acme.com", q.Domain)
		assert.Equal(t, DefaultCompanyListLimit, q.Limit)
	})
	for _, tc := range []struct {
		name string
		q    CompanyListQuery
	}{
		{"limit below one", CompanyListQuery{Limit: -1}},
		{"limit above the maximum", CompanyListQuery{Limit: MaxCompanyListLimit + 1}},
		{"search too long", CompanyListQuery{Search: strings.Repeat("é", 256)}},
		{"external_id too long", CompanyListQuery{ExternalID: strings.Repeat("a", 256)}},
		{"invalid domain", CompanyListQuery{Domain: "not a domain"}},
		{"cursor not from a page", CompanyListQuery{Cursor: "%%%"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := tc.q
			assert.Error(t, q.Validate())
		})
	}
	t.Run("the maximum limit and 255 characters pass", func(t *testing.T) {
		q := CompanyListQuery{Limit: MaxCompanyListLimit, Search: strings.Repeat("é", 255)}
		assert.NoError(t, q.Validate())
	})
}

func TestCompanyCursorRoundTrip(t *testing.T) {
	at := time.Date(2026, 12, 8, 10, 11, 12, 123456000, time.FixedZone("Paris", 3600))
	gotAt, gotID, err := DecodeCompanyCursor(EncodeCompanyCursor(at, "abc"))
	require.NoError(t, err)
	assert.True(t, at.Equal(gotAt))
	assert.Equal(t, "abc", gotID)

	for _, bad := range []string{"", "%%", "bm9waXBl", EncodeCompanyCursor(at, "")} {
		_, _, err := DecodeCompanyCursor(bad)
		assert.ErrorIs(t, err, ErrInvalidCompanyCursor, bad)
	}
}
