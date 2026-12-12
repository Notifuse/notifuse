package domain

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNormalizeCompanyDomain(t *testing.T) {
	valid := []struct{ in, want string }{
		{"acme.com", "acme.com"},
		{"ACME.Com", "acme.com"},
		{"  acme.com  ", "acme.com"},
		{"www.acme.com", "acme.com"},
		{"WWW.acme.com", "acme.com"},
		{"https://www.acme.com/about?x=1#top", "acme.com"},
		{"http://acme.com:8080", "acme.com"},
		{"acme.com/pricing", "acme.com"},
		{"acme.com.", "acme.com"},
		{"shop.acme.co.uk", "shop.acme.co.uk"},
		{"bücher.de", "xn--bcher-kva.de"},
		{"www.io", "www.io"},
		{"www.www.www.acme.com", "acme.com"},
		{"https://WWW.www.Acme.com/", "acme.com"},
		{"www.www.io", "www.io"},
	}
	for _, tt := range valid {
		t.Run(tt.in, func(t *testing.T) {
			got, err := NormalizeCompanyDomain(tt.in)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}

	invalid := []string{
		"",
		"   ",
		"https://",
		"192.168.1.1",
		"[::1]",
		"a..b.com",
		"-acme.com",
		"acme-.com",
		strings.Repeat("a", 64) + ".com",
		"localhost",
		"jean@acme.com",
		"acme com",
	}
	for _, in := range invalid {
		t.Run("invalid "+in, func(t *testing.T) {
			_, err := NormalizeCompanyDomain(in)
			assert.Error(t, err)
		})
	}
}

// A stored domain goes through the normalization again on later paths (validation, revalidation
// in the writer, lookups): a second pass must not change it.
func TestNormalizeCompanyDomainIsIdempotent(t *testing.T) {
	for _, in := range []string{"acme.com", "www.acme.com", "www.www.acme.com", "www.www.www.acme.com", "www.io",
		"www.www.io", "https://www.www.acme.com/x", "shop.acme.co.uk", "bücher.de", "www.bücher.de"} {
		t.Run(in, func(t *testing.T) {
			once, err := NormalizeCompanyDomain(in)
			require.NoError(t, err)
			twice, err := NormalizeCompanyDomain(once)
			require.NoError(t, err)
			assert.Equal(t, once, twice)
		})
	}
}

func TestNormalizeCompanyDomainRefusesFreeMailDomains(t *testing.T) {
	for _, in := range []string{"gmail.com", "GMAIL.com", "https://www.gmail.com", "googlemail.com", "outlook.com", "hotmail.fr", "yahoo.com", "icloud.com", "orange.fr", "free.fr", "laposte.net", "gmx.de", "web.de", "proton.me", "naver.com", "163.com", "yopmail.com"} {
		t.Run(in, func(t *testing.T) {
			_, err := NormalizeCompanyDomain(in)
			assert.ErrorIs(t, err, ErrFreeMailCompanyDomain)
		})
	}
	// A company of its own under a webmail provider's name, or a subdomain, is a domain like
	// any other: only the exact webmail domains are refused.
	for _, in := range []string{"mail.acme.com", "gmail.company.com", "orange.com", "acme.fr"} {
		t.Run("accepted "+in, func(t *testing.T) {
			_, err := NormalizeCompanyDomain(in)
			assert.NoError(t, err)
		})
	}
}

func TestFreeMailDomainsAreNormalized(t *testing.T) {
	for d := range freeMailDomains {
		got, err := NormalizeDKIMDomain(d)
		require.NoError(t, err, d)
		assert.Equal(t, d, got)
	}
}

func TestCompanyDomainOfEmail(t *testing.T) {
	cases := []struct {
		name   string
		email  string
		domain string
		ok     bool
	}{
		{"company domain", "jean@acme.com", "acme.com", true},
		{"upper case", "Jean@ACME.com", "acme.com", true},
		{"internationalized domain, punycode form", "jean@bücher.de", "xn--bcher-kva.de", true},
		{"subdomain kept as is", "jean@eu.acme.com", "eu.acme.com", true},
		{"www kept as is", "jean@www.acme.com", "www.acme.com", true},
		{"trailing dot dropped", "jean@acme.com.", "acme.com", true},
		{"webmail", "jean@gmail.com", "", false},
		{"webmail in upper case", "jean@GMAIL.COM", "", false},
		{"internet provider mail", "jean@wanadoo.fr", "", false},
		{"disposable domain", "jean@0-180.com", "", false},
		{"underscore in a label", "jean@acme_corp.com", "", false},
		{"IP address literal", "jean@[192.168.0.1]", "", false},
		{"bare IP address", "jean@192.168.0.1", "", false},
		{"domain without a dot", "jean@localhost", "", false},
		{"no at sign", "jean.acme.com", "", false},
		{"nothing after the at sign", "jean@", "", false},
		{"empty", "", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := CompanyDomainOfEmail(tc.email)
			assert.Equal(t, tc.ok, ok)
			assert.Equal(t, tc.domain, got)
		})
	}
}

func TestCompanyDomainOfEmailFindsWhatACompanyCanOwn(t *testing.T) {
	// A domain found from an email must be one NormalizeCompanyDomain stores as is, or the
	// exact match against company_domains would never find it.
	for _, email := range []string{"jean@acme.com", "Jean@ACME.com", "jean@bücher.de", "jean@eu.acme.com", "jean@acme.com."} {
		got, ok := CompanyDomainOfEmail(email)
		require.True(t, ok, email)
		stored, err := NormalizeCompanyDomain(got)
		require.NoError(t, err, email)
		assert.Equal(t, got, stored, email)
	}
}
