//go:build integration
// +build integration

package integration

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/repository"
)

// waitForQueryBlockedOnLock waits until a backend running a query that contains fragment is
// waiting on a lock.
func waitForQueryBlockedOnLock(t *testing.T, f companyRepoFixture, fragment string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var n int
		require.NoError(t, f.db.QueryRow(`SELECT count(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND datname = current_database() AND strpos(query, $1) > 0`, fragment).Scan(&n))
		if n > 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	require.FailNow(t, "no backend waits on a lock running "+fragment)
}

func (f companyRepoFixture) contactExists(t *testing.T, id string) bool {
	t.Helper()
	return f.count(t, `SELECT count(*) FROM contacts WHERE id = $1::uuid`, id) == 1
}

func TestContactDeleteRemovesLinksAtomically(t *testing.T) {
	suite, fixture := newCompanyRepoSuite(t)
	wsRepo := suite.ServerManager.GetApp().GetWorkspaceRepository()
	links := repository.NewContactCompanyRepository(wsRepo)
	erasure := repository.NewContactErasureRepository(wsRepo)
	ctx := context.Background()
	f := fixture(t)
	f.subscribe(t, "links", "company.linked", "company.link_updated", "company.unlinked")

	ada := f.contact(t, "ada@example.test")
	acme := f.company(t, &domain.Company{Name: "Acme"})
	beta := f.company(t, &domain.Company{Name: "Beta"})
	for _, id := range []string{acme, beta} {
		_, err := links.WriteContactLinks(ctx, f.ws, domain.ContactLinkRequest{
			Operation: domain.ContactLinkOperationLink, Contact: domain.ContactDesignation{ContactID: ada},
			Entries: []domain.ContactCompanyEntry{{Company: domain.CompanyRef{ID: id}}}, Source: domain.ContactCompanySourceAPI,
		})
		require.NoError(t, err)
	}
	request := domain.ErasureRequest{ID: uuid.NewString(), Email: "ada@example.test", ContactID: ada}

	// A failure injected at the links' DELETE, after the contact's: nothing is committed.
	_, err := f.db.Exec(`CREATE FUNCTION fail_link_delete() RETURNS trigger AS $$ BEGIN RAISE EXCEPTION 'injected'; END; $$ LANGUAGE plpgsql`)
	require.NoError(t, err)
	_, err = f.db.Exec(`CREATE TRIGGER fail_link_delete BEFORE DELETE ON contact_companies FOR EACH ROW EXECUTE FUNCTION fail_link_delete()`)
	require.NoError(t, err)
	_, deleted, err := erasure.DeleteContact(ctx, f.ws, request, false, domain.OptOutHashSourceDelete)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to delete the contact's company links")
	assert.False(t, deleted)
	assert.True(t, f.contactExists(t, ada), "the contact's DELETE was rolled back")
	assert.Len(t, f.links(t, ada), 2)

	// The deletion resumed: the links go with the contact, and no link event is sent.
	_, err = f.db.Exec(`DROP TRIGGER fail_link_delete ON contact_companies`)
	require.NoError(t, err)
	_, deleted, err = erasure.DeleteContact(ctx, f.ws, request, false, domain.OptOutHashSourceDelete)
	require.NoError(t, err)
	assert.True(t, deleted)
	assert.False(t, f.contactExists(t, ada))
	assert.Zero(t, f.count(t, `SELECT count(*) FROM contact_companies`), "no link without its contact")
	assert.Equal(t, []string{"company.linked", "company.linked"}, kinds(f.deliveries(t, "links")))

	// A contact recreated at the same address has a new id and none of the old links.
	again := f.contact(t, "ada@example.test")
	assert.NotEqual(t, ada, again)
	assert.Empty(t, f.links(t, again))
}

func TestLinkDuringContactDeleteKeepsNoOrphanLink(t *testing.T) {
	suite, fixture := newCompanyRepoSuite(t)
	wsRepo := suite.ServerManager.GetApp().GetWorkspaceRepository()
	links := repository.NewContactCompanyRepository(wsRepo)
	erasure := repository.NewContactErasureRepository(wsRepo)
	ctx := context.Background()

	link := func(f companyRepoFixture, designation domain.ContactDesignation, companyID string) (domain.ContactLinkResult, error) {
		return links.WriteContactLinks(ctx, f.ws, domain.ContactLinkRequest{
			Operation: domain.ContactLinkOperationLink, Contact: designation,
			Entries: []domain.ContactCompanyEntry{{Company: domain.CompanyRef{ID: companyID}}}, Source: domain.ContactCompanySourceAPI,
		})
	}

	t.Run("a link stopped before its commit makes the deletion wait, then goes with the contact", func(t *testing.T) {
		f := fixture(t)
		f.subscribe(t, "links", "company.linked", "company.unlinked")
		ada := f.contact(t, "ada@example.test")
		acme := f.company(t, &domain.Company{Name: "Acme"})

		var wg sync.WaitGroup
		var deleteErr error
		var deleted bool
		reached := false
		repository.SetContactLinksBeforeCommitHook(func(_ context.Context, contactID string) {
			if contactID != ada || reached {
				return
			}
			reached = true
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, deleted, deleteErr = erasure.DeleteContact(ctx, f.ws, domain.ErasureRequest{ID: uuid.NewString(), Email: "ada@example.test", ContactID: ada}, false, domain.OptOutHashSourceDelete)
			}()
			waitForQueryBlockedOnLock(t, f, "FROM contacts WHERE id = $1::uuid FOR UPDATE")
		})
		t.Cleanup(func() { repository.SetContactLinksBeforeCommitHook(nil) })

		res, err := link(f, domain.ContactDesignation{ContactID: ada}, acme)
		require.NoError(t, err)
		assert.Equal(t, domain.ContactLinkStatusLinked, res.Status)
		wg.Wait()
		require.True(t, reached, "the link writer stopped before its commit")
		require.NoError(t, deleteErr)
		assert.True(t, deleted)
		assert.False(t, f.contactExists(t, ada))
		assert.Zero(t, f.count(t, `SELECT count(*) FROM contact_companies`), "no link without its contact")
		assert.Equal(t, []string{"company.linked"}, kinds(f.deliveries(t, "links")), "linked while the contact existed, no unlinked")
	})

	t.Run("a link after the deletion's commit finds no contact", func(t *testing.T) {
		f := fixture(t)
		f.subscribe(t, "links", "company.linked", "company.unlinked")
		ada := f.contact(t, "ada@example.test")
		acme := f.company(t, &domain.Company{Name: "Acme"})
		_, deleted, err := erasure.DeleteContact(ctx, f.ws, domain.ErasureRequest{ID: uuid.NewString(), Email: "ada@example.test", ContactID: ada}, false, domain.OptOutHashSourceDelete)
		require.NoError(t, err)
		require.True(t, deleted)

		for _, designation := range []domain.ContactDesignation{{Email: "ada@example.test"}, {ContactID: ada}} {
			_, err := link(f, designation, acme)
			require.ErrorIs(t, err, domain.ErrContactNotFound)
		}
		assert.Zero(t, f.count(t, `SELECT count(*) FROM contact_companies`))
		assert.Empty(t, f.deliveries(t, "links"))
	})
}

// The retention purge deletes an expired contact's links with it, in its transaction, and
// records no timeline entry and sends no webhook for them.
func TestRetentionPurgeDeletesTheLinksOfExpiredContacts(t *testing.T) {
	suite, fixture := newCompanyRepoSuite(t)
	wsRepo := suite.ServerManager.GetApp().GetWorkspaceRepository()
	links := repository.NewContactCompanyRepository(wsRepo)
	retention := repository.NewDataRetentionRepository(wsRepo, repository.NewSendingRepository(wsRepo))
	ctx := context.Background()
	f := fixture(t)
	f.subscribe(t, "links", "company.unlinked")

	expired := f.contact(t, "old@example.test")
	kept := f.contact(t, "new@example.test")
	acme := f.company(t, &domain.Company{Name: "Acme"})
	for _, id := range []string{expired, kept} {
		_, err := links.WriteContactLinks(ctx, f.ws, domain.ContactLinkRequest{
			Operation: domain.ContactLinkOperationLink, Contact: domain.ContactDesignation{ContactID: id},
			Entries: []domain.ContactCompanyEntry{{Company: domain.CompanyRef{ID: acme}}}, Source: domain.ContactCompanySourceAPI,
		})
		require.NoError(t, err)
	}
	_, err := f.db.Exec(`UPDATE contacts SET created_at = NOW() - INTERVAL '2 years', db_created_at = NOW() - INTERVAL '2 years' WHERE id = $1::uuid`, expired)
	require.NoError(t, err)
	_, err = f.db.Exec(`DELETE FROM contact_engagement WHERE contact_id = $1::uuid`, expired)
	require.NoError(t, err)

	deleted, _, err := retention.DeleteExpiredContacts(ctx, f.ws, uuid.NewString(), domain.ExpiredContactsQuery{EngagedBefore: time.Now()}, []string{expired})
	require.NoError(t, err)
	require.Equal(t, []string{expired}, deleted)
	assert.Empty(t, f.links(t, expired))
	assert.Len(t, f.links(t, kept), 1)
	assert.Empty(t, f.deliveries(t, "links"))
}
