//go:build integration && volume
// +build integration,volume

package integration

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/service"
)

// These tests measure the companies feature at volume. They are left out of CI (build tag
// volume) and run by hand without -race:
//
//	INTEGRATION_TESTS=true go test -tags integration,licdev,volume ./tests/integration/ -run Volume -count=1 -timeout 60m -v
//
// Each threshold was set from a measurement on a 4-CPU machine, with a wide margin; the test
// logs what it measured.

const volumeContacts = 50000

// newVolumeFlow is a segment flow on the in-process scheduler with volumeContacts contacts
// linked to the company Big in SQL, their queue rows removed.
func newVolumeFlow(t *testing.T) (*segmentFlow, string) {
	t.Helper()
	s := newSegmentFlow(t, flowModes()[0])
	big := s.f.company(t, &domain.Company{Name: "Big", Industry: ns("Health")})
	s.f.linkMany(t, big, volumeContacts, "big")
	_, err := s.db.Exec(`UPDATE companies SET segment_swept_revision = segment_refresh_revision, segment_refresh_cursor = NULL`)
	require.NoError(t, err)
	_, err = s.db.Exec(`ANALYZE contacts; ANALYZE contact_companies`)
	require.NoError(t, err)
	return s, big
}

// A change of a company of 50 000 contacts is swept in batches, none abandoned. No segment
// queue task runs, so the test is the only one to sweep and nothing empties the queue.
func TestVolumeCompanyFanOutSweep(t *testing.T) {
	f := newCompanyBackgroundSuite(t)(t)
	big := f.company(t, &domain.Company{Name: "Big"})
	f.linkMany(t, big, volumeContacts, "big")
	_, err := f.db.Exec(`UPDATE companies SET segment_swept_revision = segment_refresh_revision, segment_refresh_cursor = NULL`)
	require.NoError(t, err)
	_, err = f.db.Exec(`ANALYZE contacts; ANALYZE contact_companies`)
	require.NoError(t, err)
	f.requestRefresh(t, big)

	var longest time.Duration
	batches := 0
	start := time.Now()
	var after *string
	for {
		began := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), service.DefaultCompanyBackgroundAttemptTimeout)
		attempt, err := f.bg.RunCompanyFanOutAttempt(ctx, f.ws, after, nil, 5*time.Second)
		cancel()
		require.NoError(t, err)
		if attempt.Outcome == domain.CompanyBackgroundEmpty {
			break
		}
		require.Equal(t, domain.CompanyBackgroundDone, attempt.Outcome, "batch %d was not abandoned", batches+1)
		if d := time.Since(began); d > longest {
			longest = d
		}
		after = attempt.Tried
		batches++
		require.Less(t, batches, 1000, "the sweep ends")
	}
	sweep := time.Since(start)
	t.Logf("fan-out of %d contacts: %d batches in %v, longest batch %v", volumeContacts, batches, sweep, longest)
	// A full last batch keeps the cursor: one more, empty, batch ends the sweep.
	assert.Equal(t, volumeContacts/domain.CompanyFanOutBatchSize+1, batches)
	assert.Equal(t, volumeContacts, f.count(t, `SELECT count(*) FROM contact_segment_queue`))
	// Measured: 101 batches in 0.74 s, the longest 15 ms.
	assert.Less(t, longest, 500*time.Millisecond, "longest batch")
	assert.Less(t, sweep, 15*time.Second, "whole sweep")
}

// importVolume posts the lines to contacts.import and returns the answer and how long it took.
func importVolume(t *testing.T, s *segmentFlow, lines []map[string]any, extra map[string]any) (map[string]any, time.Duration) {
	t.Helper()
	body := map[string]any{"contacts": lines}
	for k, v := range extra {
		body[k] = v
	}
	began := time.Now()
	code, answer := s.post("/api/contacts.import", body)
	took := time.Since(began)
	require.Equal(t, http.StatusOK, code, answer)
	return answer, took
}

func importErrors(answer map[string]any) int {
	n := 0
	ops, _ := answer["operations"].([]any)
	for _, op := range ops {
		if m, ok := op.(map[string]any); ok && m["action"] == "error" {
			n++
		}
	}
	return n
}

// Imports of 10 000 lines: each with a company, then with the option that links by email
// domain, half of the lines on a domain a company owns.
func TestVolumeImportWithCompanies(t *testing.T) {
	const lines = 10000
	s := newSegmentFlow(t, flowModes()[0])
	acme := s.f.company(t, &domain.Company{Name: "Acme"})

	withCompany := make([]map[string]any, 0, lines)
	for i := 0; i < lines; i++ {
		withCompany = append(withCompany, map[string]any{
			"email": fmt.Sprintf("line%d@example.test", i), "companies": []map[string]any{{"company_id": acme}},
		})
	}
	answer, took := importVolume(t, s, withCompany, nil)
	t.Logf("import of %d lines with a company: %v", lines, took)
	assert.Zero(t, importErrors(answer))
	assert.Equal(t, lines, s.count(`SELECT count(*) FROM contact_companies WHERE company_id = $1`, acme))
	// Measured: 24.5 s.
	assert.Less(t, took, 90*time.Second, "import with companies")

	// 20 domains, 10 of them owned by a company.
	for i := 0; i < 10; i++ {
		s.f.company(t, &domain.Company{Name: fmt.Sprintf("Owner %d", i), Domains: []string{fmt.Sprintf("owned%d.example", i)}})
	}
	byDomain := make([]map[string]any, 0, lines)
	for i := 0; i < lines; i++ {
		d := fmt.Sprintf("owned%d.example", i%10)
		if i%2 == 1 {
			d = fmt.Sprintf("free%d.example", i%10)
		}
		byDomain = append(byDomain, map[string]any{"email": fmt.Sprintf("person%d@%s", i, d)})
	}
	answer, took = importVolume(t, s, byDomain, map[string]any{"link_companies_by_email_domain": true})
	t.Logf("import of %d lines by email domain, half found: %v, linked_by_email_domain %v", lines, took, answer["linked_by_email_domain"])
	assert.Zero(t, importErrors(answer))
	assert.EqualValues(t, lines/2, answer["linked_by_email_domain"])
	// Measured: 22 s.
	assert.Less(t, took, 90*time.Second, "import by email domain")
}

// companies.link of 1 000 contacts in one call, the most it takes.
func TestVolumeCompanyLinkThousandContacts(t *testing.T) {
	require.Equal(t, 1000, domain.MaxContactsPerCompanyLink, "the call measured links 1 000 contacts")
	s := newSegmentFlow(t, flowModes()[0])
	acme := s.f.company(t, &domain.Company{Name: "Acme"})
	_, err := s.db.Exec(`INSERT INTO contacts (email) SELECT 'link' || g || '@example.test' FROM generate_series(1, $1) g`, domain.MaxContactsPerCompanyLink)
	require.NoError(t, err)
	contacts := make([]map[string]any, 0, domain.MaxContactsPerCompanyLink)
	for i := 1; i <= domain.MaxContactsPerCompanyLink; i++ {
		contacts = append(contacts, map[string]any{"email": fmt.Sprintf("link%d@example.test", i)})
	}
	began := time.Now()
	code, body := s.post("/api/companies.link", map[string]any{"company_id": acme, "contacts": contacts})
	took := time.Since(began)
	require.Equal(t, http.StatusOK, code, body)
	t.Logf("companies.link of %d contacts: %v", domain.MaxContactsPerCompanyLink, took)
	assert.Equal(t, domain.MaxContactsPerCompanyLink, s.count(`SELECT count(*) FROM contact_companies WHERE company_id = $1`, acme))
	// Measured: 1.7 s.
	assert.Less(t, took, 20*time.Second, "companies.link")
}

// A segment on the contacts' companies, built over 50 000 contacts.
func TestVolumeCompanySegmentBuild(t *testing.T) {
	s, _ := newVolumeFlow(t)
	// The same build on a contact field, for comparison.
	began := time.Now()
	s.createSegment("Big", map[string]any{"kind": "leaf", "leaf": map[string]any{"source": "contacts", "contact": map[string]any{
		"filters": []any{stringFilter("email", "contains", "big")}}}})
	baseline := time.Since(began)

	tree := companyTree(map[string]any{"operator": "in", "scope": "any", "filters": []any{stringFilter("industry", "equals", "Health")}})
	began = time.Now()
	id := s.createSegment("Health", tree)
	took := time.Since(began)
	t.Logf("segment on companies over %d contacts: built in %v (on a contact field: %v)", volumeContacts, took, baseline)
	assert.Equal(t, volumeContacts, s.count(`SELECT count(*) FROM contact_segments WHERE segment_id = $1`, id))
	// Measured: 38.5 s for both. The build's pace is the segment engine's, not the condition's.
	assert.Less(t, took, 2*baseline, "a company condition builds about as fast as a contact field")
	assert.Less(t, took, 120*time.Second, "segment build")
}
