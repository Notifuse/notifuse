package service

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestImportByEmailDomainDecisionCases(t *testing.T) {
	type companiesField int
	const (
		companiesAbsent companiesField = iota
		companiesNull
		companiesEmpty
		companiesDeclared
	)
	emails := []struct {
		email    string
		valid    bool
		expected string // derived domain when the pre-read finds it, "" when never a candidate
	}{
		{"jean@acme.com", true, "acme.com"},
		{"Jean@ACME.com", true, "acme.com"},
		{"jean@bücher.de", true, "xn--bcher-kva.de"},
		{"jean@eu.acme.com", true, "eu.acme.com"},
		{"jean@www.acme.com", true, "www.acme.com"},
		{"jean@gmail.com", true, ""},
		{"jean@0-180.com", true, ""},
		{"jean@acme_corp.com", true, ""},
		{"", true, ""},
		{"jean@192.168.0.1", false, ""},
		{"jean@localhost", false, ""},
	}
	identifiers := []string{"email only", "id and email", "external_id without email"}
	lookups := []string{"found", "absent", "error"}

	for _, enabled := range []bool{true, false} {
		for _, field := range []companiesField{companiesAbsent, companiesNull, companiesEmpty, companiesDeclared} {
			for _, e := range emails {
				for _, identifier := range identifiers {
					for _, lookup := range lookups {
						email := e.email
						if identifier == "external_id without email" {
							email = ""
						}
						row := emailDomainImportRow{
							Valid:             e.valid,
							Email:             email,
							CompaniesDeclared: field == companiesEmpty || field == companiesDeclared,
						}
						candidate := enabled && e.valid && email != "" && e.expected != "" && !row.CompaniesDeclared

						var queried [][]string
						read := func(domains []string) (map[string]bool, error) {
							queried = append(queried, domains)
							switch lookup {
							case "error":
								return nil, errors.New("pre-read failed")
							case "found":
								found := map[string]bool{}
								for _, d := range domains {
									found[d] = true
								}
								return found, nil
							}
							return map[string]bool{}, nil
						}

						derived, rowByRow, err := planEmailDomainLinks(enabled, []emailDomainImportRow{row}, read)

						name := []any{enabled, field, e.email, identifier, lookup}
						if !candidate {
							assert.Empty(t, queried, "no pre-read without a candidate domain: %v", name)
							require.NoError(t, err, name)
							assert.Equal(t, []string{""}, derived, name)
							assert.False(t, rowByRow, name)
							continue
						}
						require.Len(t, queried, 1, name)
						assert.Equal(t, []string{e.expected}, queried[0], name)
						switch lookup {
						case "error":
							assert.Error(t, err, name)
							assert.Nil(t, derived, name)
						case "found":
							require.NoError(t, err, name)
							assert.Equal(t, []string{e.expected}, derived, name)
							assert.True(t, rowByRow, name)
						case "absent":
							require.NoError(t, err, name)
							assert.Equal(t, []string{""}, derived, name)
							assert.False(t, rowByRow, name)
						}
					}
				}
			}
		}
	}
}

func TestImportByEmailDomainReadsEachDistinctDomainOnce(t *testing.T) {
	rows := []emailDomainImportRow{
		{Valid: true, Email: "jean@acme.com"},
		{Valid: true, Email: "marie@ACME.com"},
		{Valid: true, Email: "paul@beta.com"},
		{Valid: true, Email: "luc@gmail.com"},
		{Valid: false, Email: "bad@gamma.com"},
		{Valid: true, Email: "anne@delta.com", CompaniesDeclared: true},
		{Valid: true, Email: "zoe@unknown.com"},
	}
	var queried [][]string
	derived, rowByRow, err := planEmailDomainLinks(true, rows, func(domains []string) (map[string]bool, error) {
		queried = append(queried, domains)
		return map[string]bool{"acme.com": true, "beta.com": true}, nil
	})
	require.NoError(t, err)
	require.Len(t, queried, 1)
	assert.Equal(t, []string{"acme.com", "beta.com", "unknown.com"}, queried[0])
	assert.Equal(t, []string{"acme.com", "acme.com", "beta.com", "", "", "", ""}, derived)
	assert.True(t, rowByRow)
}

func TestImportByEmailDomainWithoutAnyRow(t *testing.T) {
	called := false
	derived, rowByRow, err := planEmailDomainLinks(true, nil, func([]string) (map[string]bool, error) {
		called = true
		return nil, nil
	})
	require.NoError(t, err)
	assert.False(t, called)
	assert.Empty(t, derived)
	assert.False(t, rowByRow)
}
