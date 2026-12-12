//go:build integration
// +build integration

package integration

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	shortuuid "github.com/lithammer/shortuuid/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/config"
	"github.com/Notifuse/notifuse/internal/app"
	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/repository"
	"github.com/Notifuse/notifuse/internal/service"
	"github.com/Notifuse/notifuse/tests/testutil"
)

// segmentFlow is a workspace whose segment queue task runs the way production runs it, through
// the in-process scheduler or an external cron (the test), with the claim delay shortened.
type segmentFlow struct {
	*companyAPIHarness
	suite *testutil.IntegrationTestSuite
	f     companyBackgroundFixture
}

type flowMode struct {
	name string
	cron bool
}

func flowModes() []flowMode {
	return []flowMode{{"in-process scheduler", false}, {"external cron", true}}
}

// segmentFlowClaimDelay is the claim delay of the flow tests.
const segmentFlowClaimDelay = 200 * time.Millisecond

func newSegmentFlow(t *testing.T, mode flowMode, opts ...app.AppOption) *segmentFlow {
	t.Helper()
	testutil.SkipIfShort(t)
	testutil.SetupTestEnvironment()
	t.Cleanup(testutil.CleanupTestEnvironment)
	opts = append([]app.AppOption{app.WithSegmentQueueClaimDelay(segmentFlowClaimDelay)}, opts...)
	factory := func(cfg *config.Config) testutil.AppInterface { return app.NewApp(cfg, opts...) }
	var suite *testutil.IntegrationTestSuite
	if mode.cron {
		suite = testutil.NewIntegrationTestSuite(t, factory)
	} else {
		suite = testutil.NewIntegrationTestSuiteWithDirectScheduler(t, factory)
	}
	t.Cleanup(func() { suite.Cleanup() })
	h := newCompanyAPIHarness(t, suite)
	wsRepo := suite.ServerManager.GetApp().GetWorkspaceRepository()
	s := &segmentFlow{companyAPIHarness: h, suite: suite, f: companyBackgroundFixture{
		companyRepoFixture: companyRepoFixture{repo: repository.NewCompanyRepository(wsRepo), ws: h.ws, db: h.db},
		bg:                 repository.NewCompanyBackgroundRepository(wsRepo),
	}}
	systemDB := suite.DBManager.GetDB()
	startTask(t, systemDB, createSegmentQueueTask(t, systemDB, h.ws, 20))
	if mode.cron {
		stop, done := make(chan struct{}), make(chan struct{})
		go func() {
			defer close(done)
			for {
				select {
				case <-stop:
					return
				case <-time.After(200 * time.Millisecond):
				}
				if resp, err := suite.APIClient.ExecutePendingTasks(10); err == nil {
					_ = resp.Body.Close()
				}
			}
		}()
		var once sync.Once
		t.Cleanup(func() { once.Do(func() { close(stop); <-done }) })
	}
	return s
}

// upsertCompany creates or updates a company through the API and returns its id.
func (s *segmentFlow) upsertCompany(company map[string]any) string {
	s.t.Helper()
	code, body := s.post("/api/companies.upsert", map[string]any{"company": company})
	require.Equal(s.t, http.StatusOK, code, body)
	return body["company"].(map[string]any)["id"].(string)
}

func (s *segmentFlow) upsertContact(email string, fields map[string]any) {
	s.t.Helper()
	contact := map[string]any{"email": email}
	for k, v := range fields {
		contact[k] = v
	}
	code, body := s.post("/api/contacts.upsert", map[string]any{"contact": contact})
	require.Equal(s.t, http.StatusOK, code, body)
}

func (s *segmentFlow) link(companyID, email string, extra map[string]any) {
	s.t.Helper()
	req := map[string]any{"company_id": companyID, "contacts": []map[string]any{{"email": email}}}
	for k, v := range extra {
		req[k] = v
	}
	code, body := s.post("/api/companies.link", req)
	require.Equal(s.t, http.StatusOK, code, body)
}

// createSegment creates a segment of the tree and waits until it is built.
func (s *segmentFlow) createSegment(name string, tree any) string {
	s.t.Helper()
	id := "seg_" + strings.ToLower(strings.ReplaceAll(uuid.NewString(), "-", ""))[:16]
	code, body := s.post("/api/segments.create", map[string]any{"id": id, "name": name, "color": "#1677ff", "timezone": "UTC", "tree": tree})
	require.Equal(s.t, http.StatusCreated, code, body)
	_, err := testutil.WaitForSegmentBuilt(s.t, s.client, s.ws, id, 60*time.Second)
	require.NoError(s.t, err)
	return id
}

// members lists the segment's members by the local part of their email, sorted.
func (s *segmentFlow) members(segmentID string) []string {
	s.t.Helper()
	got, err := emailsOf(s.db, `SELECT c.email FROM contact_segments cs JOIN contacts c ON c.id = cs.contact_id WHERE cs.segment_id = $1 ORDER BY c.email`, segmentID)
	require.NoError(s.t, err)
	return got
}

// eventuallyMembers waits until each segment has the members given.
func (s *segmentFlow) eventuallyMembers(step string, want map[string][]string) {
	s.t.Helper()
	deadline := time.Now().Add(45 * time.Second)
	for {
		ok := true
		for id, members := range want {
			if !assert.ObjectsAreEqual(members, s.members(id)) {
				ok = false
			}
		}
		if ok {
			return
		}
		if time.Now().After(deadline) {
			for id, members := range want {
				assert.Equal(s.t, members, s.members(id), "%s: segment %s", step, id)
			}
			s.t.FailNow()
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func companyTree(cond map[string]any) map[string]any {
	return map[string]any{"kind": "leaf", "leaf": map[string]any{"source": "companies", "company": cond}}
}

func stringFilter(field, op string, values ...string) map[string]any {
	return map[string]any{"field_name": field, "field_type": "string", "operator": op, "string_values": values}
}

// Segments by company, main company, role and « no company » follow the links, the main
// company and the companies' changes once the queue has run, the scheduler running the task
// in both modes; a preview agrees with the build.
func TestCompanySegmentFlow(t *testing.T) {
	for _, mode := range flowModes() {
		t.Run(mode.name, func(t *testing.T) {
			s := newSegmentFlow(t, mode)
			acme := s.upsertCompany(map[string]any{"name": "Acme", "industry": "Health", "city": "Lyon", "domains": []string{"acme.com"}})
			beta := s.upsertCompany(map[string]any{"name": "Beta", "industry": "Retail", "city": "Paris", "domains": []string{"beta.io"}})
			for _, e := range []string{"ada", "bob", "cid"} {
				s.upsertContact(e+"@example.test", nil)
			}

			health := s.createSegment("Health", companyTree(map[string]any{"operator": "in", "scope": "any", "filters": []any{stringFilter("industry", "equals", "Health")}}))
			lyon := s.createSegment("Main in Lyon", companyTree(map[string]any{"operator": "in", "scope": "primary", "filters": []any{stringFilter("city", "equals", "Lyon")}}))
			buyer := s.createSegment("Buyers", companyTree(map[string]any{"operator": "in", "scope": "any", "role_operator": "contains", "role_value": "achat"}))
			none := s.createSegment("No company", companyTree(map[string]any{"operator": "not_in", "scope": "any"}))
			s.eventuallyMembers("built", map[string][]string{health: {}, lyon: {}, buyer: {}, none: {"ada", "bob", "cid"}})

			s.link(acme, "ada@example.test", map[string]any{"role": "Responsable achats"})
			s.eventuallyMembers("linked", map[string][]string{health: {"ada"}, lyon: {"ada"}, buyer: {"ada"}, none: {"bob", "cid"}})

			s.link(beta, "ada@example.test", nil)
			code, body := s.post("/api/companies.setPrimary", map[string]any{"company_id": beta, "email": "ada@example.test"})
			require.Equal(t, http.StatusOK, code, body)
			s.eventuallyMembers("main company changed", map[string][]string{health: {"ada"}, lyon: {}, buyer: {"ada"}})

			s.upsertCompany(map[string]any{"id": beta, "city": "Lyon"})
			s.eventuallyMembers("company changed", map[string][]string{lyon: {"ada"}})

			code, body = s.post("/api/companies.unlink", map[string]any{"company_id": acme, "contacts": []map[string]any{{"email": "ada@example.test"}}})
			require.Equal(t, http.StatusOK, code, body)
			s.eventuallyMembers("unlinked", map[string][]string{health: {}, lyon: {"ada"}, buyer: {}, none: {"bob", "cid"}})

			code, body = s.post("/api/segments.preview", map[string]any{"tree": companyTree(map[string]any{"operator": "not_in", "scope": "any"}), "limit": 10})
			require.Equal(t, http.StatusOK, code, body)
			assert.EqualValues(t, 2, body["total_count"], "the preview counts what the build holds: %v", body)
		})
	}
}

// A company changed while the queue evaluates a contact, the evaluation having read the old
// company: the queue writes the old result, then the fan-out queues the contact again and the
// next claim writes the right one.
func TestCompanyUpdateDuringSegmentEvaluationKeepsContactRecomputed(t *testing.T) {
	s := newSegmentFlow(t, flowModes()[0])
	acme := s.upsertCompany(map[string]any{"name": "Acme", "industry": "Retail"})
	s.upsertContact("ada@example.test", nil)
	s.link(acme, "ada@example.test", nil)
	health := s.createSegment("Health", companyTree(map[string]any{"operator": "in", "scope": "any", "filters": []any{stringFilter("industry", "equals", "Health")}}))
	s.eventuallyMembers("built", map[string][]string{health: {}})
	ada := s.contactID("ada@example.test")
	require.Eventually(t, func() bool { return s.count(`SELECT count(*) FROM contact_segment_queue`) == 0 }, 30*time.Second, 50*time.Millisecond)

	reached, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	service.SetSegmentQueueAfterEvaluateHook(func(_ context.Context, _ string, contactID string) {
		if contactID != ada {
			return
		}
		once.Do(func() {
			close(reached)
			<-release
		})
	})
	t.Cleanup(func() { service.SetSegmentQueueAfterEvaluateHook(nil) })

	s.upsertContact("ada@example.test", map[string]any{"first_name": "Ada"})
	select {
	case <-reached:
	case <-time.After(30 * time.Second):
		require.FailNow(t, "the queue did not evaluate the contact")
	}
	s.upsertCompany(map[string]any{"id": acme, "industry": "Health"})
	assert.Equal(t, int64(1), s.f.revision(t, acme), "the change committed while the evaluation was stopped")
	close(release)

	s.eventuallyMembers("after the fan-out", map[string][]string{health: {"ada"}})
	assert.Equal(t, sweep{refresh: 1, swept: 1}, s.f.sweepOf(t, acme), "the fan-out swept the change")
}

// A company marked for deletion stops counting at once: a condition on the main company's domain
// is false as soon as the mark commits, while the links are still there, and stays false; the
// segment loses the contact once the deletion has run.
func TestCompanyDeleteDuringSegmentShowsCompanyGoneAtOnce(t *testing.T) {
	s := newSegmentFlow(t, flowModes()[0])
	a := s.upsertCompany(map[string]any{"name": "A", "domains": []string{"a.com"}})
	b := s.upsertCompany(map[string]any{"name": "B", "domains": []string{"b.com"}})
	s.upsertContact("ada@example.test", nil)
	s.link(a, "ada@example.test", map[string]any{"set_primary": true})
	s.link(b, "ada@example.test", nil)
	cond := domain.CompanyCondition{Operator: "in", Scope: "primary", Filters: []*domain.DimensionFilter{{FieldName: "domain", FieldType: "string", Operator: "equals", StringValues: []string{"a.com"}}}}
	segment := s.createSegment("Main at a.com", companyTree(map[string]any{"operator": "in", "scope": "primary", "filters": []any{stringFilter("domain", "equals", "a.com")}}))
	s.eventuallyMembers("built", map[string][]string{segment: {"ada"}})
	matches := func() []string {
		var out []string
		for _, mode := range companyConditionModes() {
			got, err := mode.eval(t, s.db, companyLeaf(cond))
			require.NoError(t, err)
			out = append(out, mode.name+":"+joinNames(got))
		}
		return out
	}
	everywhere := func(names string) []string {
		var out []string
		for _, mode := range companyConditionModes() {
			out = append(out, mode.name+":"+names)
		}
		return out
	}
	assert.Equal(t, everywhere("ada"), matches(), "before the mark")

	// Hold the deletion's first batch so that the links stay while the mark is committed.
	holder, err := s.db.Begin()
	require.NoError(t, err)
	t.Cleanup(func() { _ = holder.Rollback() })
	_, err = holder.Exec(`SELECT id FROM contacts WHERE id = $1::uuid FOR UPDATE`, s.contactID("ada@example.test"))
	require.NoError(t, err)
	code, body := s.post("/api/companies.delete", map[string]any{"id": a})
	require.Equal(t, http.StatusOK, code, body)
	assert.Equal(t, 1, s.count(`SELECT count(*) FROM contact_companies WHERE company_id = $1`, a), "the link is still there")
	assert.Equal(t, everywhere(""), matches(), "during the deletion: A no longer counts, B is the main company")
	require.NoError(t, holder.Rollback())

	require.Eventually(t, func() bool { return s.count(`SELECT count(*) FROM companies WHERE id = $1`, a) == 0 }, 45*time.Second, 100*time.Millisecond)
	assert.Equal(t, everywhere(""), matches(), "after the deletion")
	s.eventuallyMembers("after the deletion", map[string][]string{segment: {}})
}

func joinNames(names []string) string {
	sort.Strings(names)
	out := ""
	for i, n := range names {
		if i > 0 {
			out += ","
		}
		out += n
	}
	return out
}

// A domain moved from one company to another, removed from the first and then added to the
// second, refreshes both companies' contacts: the first company's contacts leave a segment on
// the domain and the second's enter it. Adding the domain to the second while the first keeps it
// is refused.
func TestCompanyDomainRemovalRefreshesOldOwnerSegments(t *testing.T) {
	s := newSegmentFlow(t, flowModes()[0])
	x := s.upsertCompany(map[string]any{"name": "X", "domains": []string{"d.com", "x.com"}})
	w := s.upsertCompany(map[string]any{"name": "W", "domains": []string{"w.com"}})
	s.upsertContact("xavier@example.test", nil)
	s.upsertContact("wanda@example.test", nil)
	s.link(x, "xavier@example.test", nil)
	s.link(w, "wanda@example.test", nil)
	segment := s.createSegment("At d.com", companyTree(map[string]any{"operator": "in", "scope": "any", "filters": []any{stringFilter("domain", "equals", "d.com")}}))
	s.eventuallyMembers("built", map[string][]string{segment: {"xavier"}})

	code, body := s.post("/api/companies.upsert", map[string]any{"company": map[string]any{"id": w, "domains": []string{"w.com", "d.com"}}})
	assert.Equal(t, http.StatusConflict, code, "the domain belongs to X: %v", body)

	s.upsertCompany(map[string]any{"id": x, "domains": []string{"x.com"}})
	s.upsertCompany(map[string]any{"id": w, "domains": []string{"w.com", "d.com"}})
	s.eventuallyMembers("moved", map[string][]string{segment: {"wanda"}})
}

// createLinkAutomation creates and activates an automation started by event on a link, for
// the company given or every company when companyID is empty, with the trigger conditions
// given, and returns its id.
func (s *segmentFlow) createLinkAutomation(event, companyID string, conditions any) string {
	s.t.Helper()
	list, err := s.suite.DataFactory.CreateList(s.ws)
	require.NoError(s.t, err)
	template, err := s.suite.DataFactory.CreateTemplate(s.ws)
	require.NoError(s.t, err)
	id, trigger, email := shortuuid.New(), shortuuid.New(), shortuuid.New()
	triggerConfig := map[string]any{"event_kind": event, "frequency": "every_time", "conditions": conditions}
	if companyID != "" {
		triggerConfig["company_id"] = companyID
	}
	code, body := s.post("/api/automations.create", map[string]any{"automation": map[string]any{
		"id": id, "workspace_id": s.ws, "name": event + " " + companyID, "status": "draft", "list_id": list.ID,
		"trigger": triggerConfig, "root_node_id": trigger,
		"nodes": []map[string]any{
			{"id": trigger, "automation_id": id, "type": "trigger", "config": map[string]any{}, "next_node_id": email, "position": map[string]any{"x": 0, "y": 0}},
			{"id": email, "automation_id": id, "type": "email", "config": map[string]any{"template_id": template.ID}, "position": map[string]any{"x": 0, "y": 100}},
		},
		"stats": map[string]any{"enrolled": 0, "completed": 0, "exited": 0, "failed": 0},
	}})
	require.Equal(s.t, http.StatusCreated, code, body)
	code, body = s.post("/api/automations.activate", map[string]any{"automation_id": id})
	require.Equal(s.t, http.StatusOK, code, body)
	return id
}

func (s *segmentFlow) enrolments(automationID, email string) int {
	s.t.Helper()
	return s.count(`SELECT count(*) FROM contact_automations WHERE automation_id = $1 AND contact_id = (SELECT id FROM contacts WHERE email = $2)`, automationID, email)
}

// Automations started by a link, filtered on a company or not, and with a condition on the
// contact's companies, enrol the contacts the links name: linked, link updated and unlinked,
// each for its company. A contact created with a link does not match a company condition at its
// creation (the link is written after the contact).
func TestCompanyAutomationFlow(t *testing.T) {
	s := newSegmentFlow(t, flowModes()[0])
	x := s.upsertCompany(map[string]any{"name": "X", "industry": "Health"})
	y := s.upsertCompany(map[string]any{"name": "Y", "industry": "Retail"})
	s.upsertContact("ada@example.test", nil)

	linkedX := s.createLinkAutomation("company.linked", x, nil)
	linkedAny := s.createLinkAutomation("company.linked", "", nil)
	updatedX := s.createLinkAutomation("company.link_updated", x, nil)
	unlinkedY := s.createLinkAutomation("company.unlinked", y, nil)
	healthy := companyTree(map[string]any{"operator": "in", "scope": "any", "filters": []any{stringFilter("industry", "equals", "Health")}})
	linkedHealthy := s.createLinkAutomation("company.linked", "", healthy)
	created := s.createLinkAutomation("contact.created", "", healthy)

	s.link(x, "ada@example.test", nil)
	assert.Equal(t, 1, s.enrolments(linkedX, "ada@example.test"))
	assert.Equal(t, 1, s.enrolments(linkedAny, "ada@example.test"))
	assert.Equal(t, 1, s.enrolments(linkedHealthy, "ada@example.test"), "the condition sees the link just written")

	s.link(y, "ada@example.test", nil)
	assert.Equal(t, 1, s.enrolments(linkedX, "ada@example.test"), "a link to Y does not start the automation on X")
	assert.Equal(t, 2, s.enrolments(linkedAny, "ada@example.test"))
	assert.Equal(t, 2, s.enrolments(linkedHealthy, "ada@example.test"), "Ada has a Health company")

	s.link(x, "ada@example.test", map[string]any{"role": "CTO"})
	assert.Equal(t, 1, s.enrolments(updatedX, "ada@example.test"))

	code, body := s.post("/api/companies.unlink", map[string]any{"company_id": y, "contacts": []map[string]any{{"email": "ada@example.test"}}})
	require.Equal(t, http.StatusOK, code, body)
	assert.Equal(t, 1, s.enrolments(unlinkedY, "ada@example.test"))

	s.upsertContact("bob@example.test", map[string]any{"companies": []map[string]any{{"company_id": x}}})
	assert.Zero(t, s.enrolments(created, "bob@example.test"), "at its creation the contact has no company yet")
	assert.Equal(t, 1, s.enrolments(linkedHealthy, "bob@example.test"))
}

// emptyBatches counts the queue batches of the workspace that found nothing to claim in
// [from, to).
func (l timedLogger) emptyBatches(workspaceID string, from, to time.Time) int {
	return len(l.matching(func(e timedLogEntry) bool {
		return e.msg == "No pending contacts to process" && e.fields["workspace_id"] == workspaceID && !e.at.Before(from) && e.at.Before(to)
	}))
}

// backgroundDeadlines returns when an attempt of the category reached its deadline.
func (l timedLogger) backgroundDeadlines(workspaceID, category string) []time.Time {
	var out []time.Time
	for _, e := range l.matching(func(e timedLogEntry) bool {
		return e.fields["workspace_id"] == workspaceID && e.fields["category"] == category && strings.HasSuffix(e.msg, "attempt reached its deadline")
	}) {
		out = append(out, e.at)
	}
	return out
}

// The segment queue task waits for its requests instead of polling: once the background work is
// done and the queue holds only requests younger than the claim delay (those a fan-out sweep
// just queued), it sleeps until the oldest becomes claimable, then claims it. An attempt that
// cannot take a company stops its category for the rest of the pass.
func TestBackgroundLoopWaitsForClaimableRequests(t *testing.T) {
	const claimDelay = 3 * time.Second
	for _, mode := range flowModes() {
		t.Run(mode.name+"/sleeps until a request is claimable", func(t *testing.T) {
			log := newTimedLogger()
			s := newSegmentFlow(t, mode, app.WithLogger(log), app.WithSegmentQueueClaimDelay(claimDelay))
			acme := s.f.company(t, &domain.Company{Name: "Acme"})
			s.f.linkMany(t, acme, domain.CompanyFanOutBatchSize+100, "acme")
			s.f.requestRefresh(t, acme)

			require.Eventually(t, func() bool {
				sw := s.f.sweepOf(t, acme)
				return sw.swept == 1 && !sw.cursor.Valid
			}, 60*time.Second, 20*time.Millisecond, "the fan-out sweeps the company")
			swept := time.Now()
			var newest time.Time
			require.NoError(t, s.db.QueryRow(`SELECT max(queued_at) FROM contact_segment_queue`).Scan(&newest))
			require.Eventually(t, func() bool { return s.count(`SELECT count(*) FROM contact_segment_queue`) == 0 }, 60*time.Second, 20*time.Millisecond)
			claimed := time.Now()

			assert.True(t, claimed.After(newest.Add(claimDelay-time.Second)), "the requests wait the claim delay")
			assert.LessOrEqual(t, log.emptyBatches(s.ws, swept, claimed), 3,
				"between the sweep and the claim the loop sleeps (%s) instead of polling every 100ms", claimed.Sub(swept))
		})

		t.Run(mode.name+"/an attempt that takes no company stops its category for the pass", func(t *testing.T) {
			log := newTimedLogger()
			s := newSegmentFlow(t, mode, app.WithLogger(log), app.WithCompanyBackgroundAttemptTimeout(500*time.Millisecond))
			acme := s.f.company(t, &domain.Company{Name: "Acme"})
			s.f.linkMany(t, acme, 3, "acme")
			s.f.requestRefresh(t, acme)
			// Every pick waits behind the test's lock until the attempt's deadline.
			locker, err := s.db.Begin()
			require.NoError(t, err)
			t.Cleanup(func() { _ = locker.Rollback() })
			_, err = locker.Exec(`LOCK TABLE companies IN ACCESS EXCLUSIVE MODE`)
			require.NoError(t, err)

			start := time.Now()
			require.Eventually(t, func() bool { return len(log.passStarts(s.ws)) >= 3 }, 90*time.Second, 50*time.Millisecond)
			require.NoError(t, locker.Rollback())
			passes := append(log.passStarts(s.ws), time.Now())
			for _, category := range []string{"deletion", "fan-out"} {
				deadlines := log.backgroundDeadlines(s.ws, category)
				assert.NotEmpty(t, deadlines, category)
				for i := 0; i+1 < len(passes); i++ {
					if passes[i].Before(start) {
						continue
					}
					assert.LessOrEqual(t, countIn(deadlines, passes[i], passes[i+1]), 1, "%s: one attempt in pass %d", category, i)
				}
			}
			require.Eventually(t, func() bool { return s.f.sweepOf(t, acme).swept == 1 }, 60*time.Second, 50*time.Millisecond, "the fan-out goes on once the lock is gone")
		})
	}
}
