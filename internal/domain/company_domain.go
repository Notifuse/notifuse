package domain

import (
	_ "embed"
	"errors"
	"strings"

	"github.com/Notifuse/notifuse/pkg/disposable_emails"
)

// ErrFreeMailCompanyDomain: the domain is a webmail, an internet provider's mail or a
// disposable mail domain. Its addresses belong to people of every company, so no company can
// own it.
var ErrFreeMailCompanyDomain = errors.New("this is a webmail domain shared by many people: a company cannot use it as its domain")

//go:embed free_email_domains.txt
var freeEmailDomainsFile string

var freeMailDomains = parseDomainList(freeEmailDomainsFile)

func parseDomainList(file string) map[string]struct{} {
	domains := make(map[string]struct{})
	for _, line := range strings.Split(file, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		domains[line] = struct{}{}
	}
	return domains
}

// NormalizeCompanyDomain returns the ASCII, lower-case form of a company's web domain. It
// accepts what people paste from a browser: a scheme, a leading "www.", a port, a path, a
// query or a fragment are dropped. The rest follows the rules of NormalizeDKIMDomain. A
// webmail domain (free_email_domains.txt) or a disposable one is refused with
// ErrFreeMailCompanyDomain.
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
	// "www.io" is a domain of its own: only strip "www." when a full domain remains.
	if rest, ok := strings.CutPrefix(normalized, "www."); ok && strings.Contains(rest, ".") {
		normalized = rest
	}
	if _, ok := freeMailDomains[normalized]; ok || disposable_emails.IsDisposableEmail(normalized) {
		return "", ErrFreeMailCompanyDomain
	}
	return normalized, nil
}
