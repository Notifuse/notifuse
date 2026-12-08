package domain

import (
	"errors"
	"strings"
)

// NormalizeCompanyDomain returns the ASCII, lower-case form of a company's web domain. It
// accepts what people paste from a browser: a scheme, a leading "www.", a port, a path, a
// query or a fragment are dropped. The rest follows the rules of NormalizeDKIMDomain.
func NormalizeCompanyDomain(raw string) (string, error) {
	d := strings.TrimSpace(raw)
	if i := strings.Index(d, "://"); i >= 0 {
		d = d[i+3:]
	}
	if i := strings.IndexAny(d, "/?#"); i >= 0 {
		d = d[:i]
	}
	if !strings.HasPrefix(d, "[") {
		if i := strings.LastIndex(d, ":"); i >= 0 {
			d = d[:i]
		}
	}
	if d == "" {
		return "", errors.New("domain is required")
	}
	normalized, err := NormalizeDKIMDomain(d)
	if err != nil {
		return "", err
	}
	// "www.com" is a domain of its own: only strip "www." when a full domain remains.
	if rest, ok := strings.CutPrefix(normalized, "www."); ok && strings.Contains(rest, ".") {
		normalized = rest
	}
	return normalized, nil
}
