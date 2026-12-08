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
		{"www.com", "www.com"},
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
