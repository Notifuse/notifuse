//go:build integration
// +build integration

package integration

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/repository"
)

type companyBackgroundFixture struct {
	companyRepoFixture
	bg domain.CompanyBackgroundRepository
}

func newCompanyBackgroundSuite(t *testing.T) func(t *testing.T) companyBackgroundFixture {
	suite, fixture := newCompanyRepoSuite(t)
	bg := repository.NewCompanyBackgroundRepository(suite.ServerManager.GetApp().GetWorkspaceRepository())
	return func(t *testing.T) companyBackgroundFixture {
		return companyBackgroundFixture{companyRepoFixture: fixture(t), bg: bg}
	}
}

// linkMany links n new contacts to the company in SQL, the contacts' queue rows removed.
func (f companyBackgroundFixture) linkMany(t *testing.T, companyID string, n int, prefix string) {
	t.Helper()
	_, err := f.db.Exec(`WITH c AS (INSERT INTO contacts (email) SELECT $2 || g || '@example.test' FROM generate_series(1, $3) g RETURNING id)
		INSERT INTO contact_companies (contact_id, company_id, is_primary, source) SELECT id, $1, false, 'api' FROM c`, companyID, prefix, n)
	require.NoError(t, err)
	_, err = f.db.Exec(`DELETE FROM contact_segment_queue`)
	require.NoError(t, err)
}

func (f companyBackgroundFixture) attempt(t *testing.T, after *domain.CompanyDeletionCursor, skip ...string) domain.CompanyDeletionAttempt {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	got, err := f.bg.RunCompanyDeletionAttempt(ctx, f.ws, after, skip, 8*time.Second)
	require.NoError(t, err)
	return got
}

func (f companyBackgroundFixture) markDeleting(t *testing.T, companyID string) {
	t.Helper()
	_, err := f.repo.MarkCompanyDeleting(context.Background(), f.ws, companyID)
	require.NoError(t, err)
}

func TestCompanyDeletionAttemptRemovesLinksInBatchesThenTheCompany(t *testing.T) {
	fixture := newCompanyBackgroundSuite(t)
	f := fixture(t)
	f.subscribe(t, "events", "company.deleted", "company.unlinked")
	acme := f.company(t, &domain.Company{Name: "Acme"})
	other := f.company(t, &domain.Company{Name: "Other"})
	f.linkMany(t, acme, 2*domain.CompanyDeleteBatchSize+3, "acme")
	ada := f.contact(t, "ada@example.test")
	_, err := f.db.Exec(`INSERT INTO contact_companies (contact_id, company_id, is_primary, source) VALUES ($1::uuid, $2, true, 'api'), ($1::uuid, $3, false, 'api')`, ada, other, acme)
	require.NoError(t, err)
	_, err = f.db.Exec(`DELETE FROM contact_segment_queue`)
	require.NoError(t, err)
	f.markDeleting(t, acme)

	var removed []int
	var after *domain.CompanyDeletionCursor
	for i := 0; i < 3; i++ {
		got := f.attempt(t, after)
		require.Equal(t, domain.CompanyBackgroundDone, got.Outcome)
		require.NotNil(t, got.Tried)
		assert.Equal(t, acme, got.Tried.ID)
		assert.False(t, got.Finalized)
		removed = append(removed, got.LinksRemoved)
		after = got.Tried
	}
	assert.Equal(t, []int{domain.CompanyDeleteBatchSize, domain.CompanyDeleteBatchSize, 4}, removed)
	assert.Equal(t, 2*domain.CompanyDeleteBatchSize+4, f.count(t, `SELECT count(*) FROM contact_segment_queue`), "every contact whose link was removed is queued, and only those")
	assert.Equal(t, 1, f.count(t, `SELECT count(*) FROM companies WHERE id = $1`, acme), "the row stays until an attempt finds no link")

	got := f.attempt(t, after)
	assert.Equal(t, domain.CompanyBackgroundDone, got.Outcome)
	assert.True(t, got.Finalized)
	assert.Zero(t, got.LinksRemoved)
	assert.Zero(t, f.count(t, `SELECT count(*) FROM companies WHERE id = $1`, acme))
	assert.Len(t, f.links(t, ada), 1, "the contact keeps its other links")

	assert.Equal(t, domain.CompanyBackgroundEmpty, f.attempt(t, got.Tried).Outcome)
	assert.Equal(t, []string{"company.deleted"}, kinds(f.deliveries(t, "events")), "one company.deleted, at the mark, and no company.unlinked")
	assert.Zero(t, f.count(t, `SELECT count(*) FROM contact_timeline WHERE entity_type = 'contact_company' AND kind = 'company.unlinked'`))
}

func TestCompanyDeletionAttemptRoundRobin(t *testing.T) {
	fixture := newCompanyBackgroundSuite(t)

	t.Run("nothing to delete", func(t *testing.T) {
		f := fixture(t)
		f.company(t, &domain.Company{Name: "Live"})
		got := f.attempt(t, nil)
		assert.Equal(t, domain.CompanyBackgroundEmpty, got.Outcome)
		assert.Nil(t, got.Tried)
	})

	t.Run("after the cursor, back to the start at the end, skipping the listed and the held", func(t *testing.T) {
		f := fixture(t)
		var ids []string
		for i := 0; i < 3; i++ {
			id := f.company(t, &domain.Company{Name: fmt.Sprintf("C%d", i)})
			f.linkMany(t, id, 2, fmt.Sprintf("c%d-", i))
			f.markDeleting(t, id)
			_, err := f.db.Exec(`UPDATE companies SET deleting_at = $2 WHERE id = $1`, id, time.Date(2026, 12, 1, i, 0, 0, 0, time.UTC))
			require.NoError(t, err)
			ids = append(ids, id)
		}
		skipped := f.attempt(t, nil, ids[0])
		assert.Equal(t, ids[1], skipped.Tried.ID, "a skipped company is passed over")
		assert.Equal(t, domain.CompanyBackgroundEmpty, f.attempt(t, nil, ids...).Outcome)

		holder, err := f.db.Begin()
		require.NoError(t, err)
		_, err = holder.Exec(`SELECT id FROM companies WHERE id = $1 FOR NO KEY UPDATE`, ids[0])
		require.NoError(t, err)
		held := f.attempt(t, nil)
		assert.Equal(t, ids[1], held.Tried.ID, "a company another worker holds is passed over")
		assert.True(t, held.Finalized)
		require.NoError(t, holder.Rollback())

		first := f.attempt(t, nil)
		assert.Equal(t, ids[0], first.Tried.ID)
		assert.Equal(t, 2, first.LinksRemoved)
		second := f.attempt(t, first.Tried)
		assert.Equal(t, ids[2], second.Tried.ID, "after the cursor")
		wrapped := f.attempt(t, second.Tried)
		assert.Equal(t, ids[0], wrapped.Tried.ID, "back to the start")
		assert.True(t, wrapped.Finalized)
	})
}

// A contact held by another transaction makes the attempt wait until its deadline: it is
// abandoned, removes nothing, and a later attempt does the batch.
func TestCompanyDeletionAttemptPastItsDeadlineRemovesNothing(t *testing.T) {
	fixture := newCompanyBackgroundSuite(t)
	f := fixture(t)
	acme := f.company(t, &domain.Company{Name: "Acme"})
	ada := f.contact(t, "ada@example.test")
	_, err := f.db.Exec(`INSERT INTO contact_companies (contact_id, company_id, is_primary, source) VALUES ($1::uuid, $2, true, 'api')`, ada, acme)
	require.NoError(t, err)
	f.markDeleting(t, acme)

	holder, err := f.db.Begin()
	require.NoError(t, err)
	_, err = holder.Exec(`SELECT id FROM contacts WHERE id = $1::uuid FOR UPDATE`, ada)
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	started := time.Now()
	got, err := f.bg.RunCompanyDeletionAttempt(ctx, f.ws, nil, nil, 8*time.Second)
	assert.Error(t, err)
	assert.Less(t, time.Since(started), 3*time.Second, "the deadline ends the lock wait")
	assert.Equal(t, domain.CompanyBackgroundAbandoned, got.Outcome)
	require.NotNil(t, got.Tried, "the cursor still moves past it")
	assert.Equal(t, acme, got.Tried.ID)
	require.NoError(t, holder.Rollback())
	assert.Len(t, f.links(t, ada), 1)

	again := f.attempt(t, nil)
	assert.Equal(t, domain.CompanyBackgroundDone, again.Outcome)
	assert.Equal(t, 1, again.LinksRemoved)
}

// The server-side statement timeout ends a statement whose cancellation does not arrive.
func TestCompanyDeletionAttemptStatementTimeoutEndsAWait(t *testing.T) {
	fixture := newCompanyBackgroundSuite(t)
	f := fixture(t)
	acme := f.company(t, &domain.Company{Name: "Acme"})
	ada := f.contact(t, "ada@example.test")
	_, err := f.db.Exec(`INSERT INTO contact_companies (contact_id, company_id, is_primary, source) VALUES ($1::uuid, $2, true, 'api')`, ada, acme)
	require.NoError(t, err)
	f.markDeleting(t, acme)
	holder, err := f.db.Begin()
	require.NoError(t, err)
	defer func() { _ = holder.Rollback() }()
	_, err = holder.Exec(`SELECT id FROM contacts WHERE id = $1::uuid FOR UPDATE`, ada)
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	started := time.Now()
	got, err := f.bg.RunCompanyDeletionAttempt(ctx, f.ws, nil, nil, 300*time.Millisecond)
	assert.Error(t, err)
	assert.Less(t, time.Since(started), 3*time.Second)
	assert.Equal(t, domain.CompanyBackgroundAbandoned, got.Outcome)
}
