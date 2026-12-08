package service

import (
	"sort"
	"strings"

	"github.com/Notifuse/notifuse/internal/domain"
)

// emailDomainImportRow is what the "link to existing companies by email domain" import option
// reads from one line of the call.
type emailDomainImportRow struct {
	// Valid is true when the line passed validation; invalid lines are never linked.
	Valid bool
	// Email is the line's own address, not the stored contact's; empty when the line has none.
	Email string
	// CompaniesDeclared is true when the line carries a companies field, even an empty list.
	// An absent or null field is not a declaration.
	CompaniesDeclared bool
}

// planEmailDomainLinks returns, for each line, the company domain its derived entry designates
// ("" when it gets none), and whether any line got one, which sends the whole call through the
// row-by-row path. readVisibleDomains is called at most once, with the distinct candidate
// domains in order, and only when there is at least one; its error fails the call before any
// write. The domain it finds only decides which lines get an entry: the entry designates the
// company by its domain, resolved again under lock when the line is written.
func planEmailDomainLinks(enabled bool, rows []emailDomainImportRow, readVisibleDomains func(domains []string) (map[string]bool, error)) ([]string, bool, error) {
	candidates := make([]string, len(rows))
	if !enabled {
		return candidates, false, nil
	}

	// One computation per distinct domain of the call, not per line.
	byRawDomain := map[string]string{}
	distinct := map[string]struct{}{}
	for i, row := range rows {
		if !row.Valid || row.CompaniesDeclared || row.Email == "" {
			continue
		}
		raw := row.Email
		if at := strings.LastIndex(raw, "@"); at >= 0 {
			raw = strings.ToLower(raw[at+1:])
		}
		d, seen := byRawDomain[raw]
		if !seen {
			d, _ = domain.CompanyDomainOfEmail(row.Email)
			byRawDomain[raw] = d
		}
		if d != "" {
			candidates[i] = d
			distinct[d] = struct{}{}
		}
	}
	if len(distinct) == 0 {
		return candidates, false, nil
	}

	domains := make([]string, 0, len(distinct))
	for d := range distinct {
		domains = append(domains, d)
	}
	sort.Strings(domains)
	found, err := readVisibleDomains(domains)
	if err != nil {
		return nil, false, err
	}

	rowByRow := false
	for i, d := range candidates {
		if d == "" {
			continue
		}
		if found[d] {
			rowByRow = true
		} else {
			candidates[i] = ""
		}
	}
	return candidates, rowByRow, nil
}
