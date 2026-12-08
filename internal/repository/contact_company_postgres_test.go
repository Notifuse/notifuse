package repository

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
)

func TestLinkStatus(t *testing.T) {
	insert := domain.ContactCompanyWrite{Kind: domain.ContactCompanyWriteInsert}
	update := domain.ContactCompanyWrite{Kind: domain.ContactCompanyWriteUpdate}
	assert.Equal(t, domain.ContactLinkStatusUnchanged, linkStatus(domain.ContactLinkOperationLink, nil, nil))
	assert.Equal(t, domain.ContactLinkStatusLinked, linkStatus(domain.ContactLinkOperationLink, []domain.ContactCompanyWrite{update, insert}, nil))
	assert.Equal(t, domain.ContactLinkStatusUpdated, linkStatus(domain.ContactLinkOperationUpsert, []domain.ContactCompanyWrite{update}, nil))
	assert.Equal(t, domain.ContactLinkStatusUpdated, linkStatus(domain.ContactLinkOperationSetPrimary, []domain.ContactCompanyWrite{update, update}, nil))
	assert.Equal(t, domain.ContactLinkStatusUnlinked, linkStatus(domain.ContactLinkOperationUnlink, nil, []string{"a"}))
	assert.Equal(t, domain.ContactLinkStatusNotLinked, linkStatus(domain.ContactLinkOperationUnlink, nil, nil))
}

func TestAliasHelpers(t *testing.T) {
	assert.Equal(t, "e:x", aliasKey(domain.CompanyRef{ExternalID: "x"}))
	assert.Equal(t, "d:a.com", aliasKey(domain.CompanyRef{Domain: "a.com"}))
	assert.Equal(t, "", aliasKey(domain.CompanyRef{ID: "id"}))

	moved := movedAliases(map[string]string{"d:a.com": "A", "e:x": "X", "d:gone.com": "G"}, map[string]string{"d:a.com": "B", "e:x": "X", "d:new.com": "N"})
	assert.Equal(t, map[string]bool{"d:a.com": true, "d:gone.com": true, "d:new.com": true}, moved)

	derived := domain.ContactCompanyEntry{Company: domain.CompanyRef{Domain: "a.com"}, Derived: true}
	declared := domain.ContactCompanyEntry{Company: domain.CompanyRef{Domain: "a.com"}}
	assert.True(t, onlyDerivedAliases([]domain.ContactCompanyEntry{derived}, map[string]bool{"d:a.com": true}))
	assert.False(t, onlyDerivedAliases([]domain.ContactCompanyEntry{declared}, map[string]bool{"d:a.com": true}))
	assert.True(t, onlyDerivedAliases([]domain.ContactCompanyEntry{declared}, map[string]bool{"d:b.com": true}), "only moved aliases count")

	assert.Empty(t, dropDerived([]domain.ContactCompanyEntry{derived}, func(domain.ContactCompanyEntry) bool { return true }))
	assert.Len(t, dropDerived([]domain.ContactCompanyEntry{declared}, func(domain.ContactCompanyEntry) bool { return true }), 1, "a declared entry is never dropped")
	assert.True(t, allDerived([]domain.ContactCompanyEntry{derived}))
	assert.False(t, allDerived([]domain.ContactCompanyEntry{derived, declared}))
	assert.False(t, allDerived(nil))

	ext, doms := entryAliases([]domain.ContactCompanyEntry{{Company: domain.CompanyRef{ID: "i"}}, {Company: domain.CompanyRef{ExternalID: "x"}}, derived})
	assert.Equal(t, []string{"x"}, ext)
	assert.Equal(t, []string{"a.com"}, doms)
}

func TestCloneContactCopiesPointedValues(t *testing.T) {
	original := &domain.Contact{Email: "a@example.test", FirstName: &domain.NullableString{String: "Ada"}}
	clone := cloneContact(original)
	clone.ID, clone.Email = "id", "b@example.test"
	clone.FirstName.String = "Bob"
	assert.Equal(t, "", original.ID)
	assert.Equal(t, "a@example.test", original.Email)
	assert.Equal(t, "Ada", original.FirstName.String, "an attempt never changes the request")
}

func TestWriteContactLinksRefusesBeforeAnyQuery(t *testing.T) {
	repo := &contactCompanyRepository{} // no connection: nothing may reach the database
	ctx := context.Background()
	_, err := repo.WriteContactLinks(ctx, "ws", domain.ContactLinkRequest{Operation: domain.ContactLinkOperationLink, Contact: domain.ContactDesignation{ContactID: "nope"}})
	assert.ErrorIs(t, err, domain.ErrContactNotFound)
	_, err = repo.WriteContactLinks(ctx, "ws", domain.ContactLinkRequest{Operation: domain.ContactLinkOperationLink})
	require.Error(t, err)
	_, err = repo.WriteContactLinks(ctx, "ws", domain.ContactLinkRequest{Operation: domain.ContactLinkOperationUnlink, Contact: domain.ContactDesignation{Email: "a@example.test"}})
	require.Error(t, err, "unlink takes exactly one company")
	_, err = repo.WriteContactLinks(ctx, "ws", domain.ContactLinkRequest{Operation: domain.ContactLinkOperationUpsert})
	require.Error(t, err)
	_, err = repo.WriteContactLinks(ctx, "ws", domain.ContactLinkRequest{
		Operation: domain.ContactLinkOperationLink, Contact: domain.ContactDesignation{Email: "a@example.test"},
		Entries: []domain.ContactCompanyEntry{{Company: domain.CompanyRef{ID: "a", Domain: "a.com"}}},
	})
	require.Error(t, err)
}
