package service

import (
	"context"
	"errors"
	"testing"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Notifuse/notifuse/internal/domain"
	"github.com/Notifuse/notifuse/internal/domain/mocks"
)

type companyContactServiceMocks struct {
	contacts  *mocks.MockContactRepository
	auth      *mocks.MockAuthService
	companies *mocks.MockCompanyRepository
	links     *mocks.MockContactCompanyRepository
}

func newCompanyContactService(t *testing.T, user *domain.User) (*ContactService, companyContactServiceMocks) {
	ctrl := gomock.NewController(t)
	service, repo, _, auth, _, _, _, _, _, _, _, _, log := createContactServiceWithMocks(ctrl)
	log.EXPECT().WithField(gomock.Any(), gomock.Any()).Return(log).AnyTimes()
	log.EXPECT().Error(gomock.Any()).AnyTimes()
	m := companyContactServiceMocks{contacts: repo, auth: auth, companies: mocks.NewMockCompanyRepository(ctrl), links: mocks.NewMockContactCompanyRepository(ctrl)}
	service.SetCompanyRepositories(m.companies, m.links)
	uw := &domain.UserWorkspace{UserID: "u", WorkspaceID: "ws", Role: "member",
		Permissions: domain.UserPermissions{domain.PermissionResourceContacts: {Read: true, Write: true}}}
	auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), "ws").DoAndReturn(
		func(ctx context.Context, _ string) (context.Context, *domain.User, *domain.UserWorkspace, error) {
			return ctx, user, uw, nil
		}).AnyTimes()
	return service, m
}

func companiesOf(entries ...domain.ContactCompanyEntry) *domain.ContactCompaniesInput {
	return &domain.ContactCompaniesInput{Entries: entries}
}

const companyContactID = "0b5f1a7e-3c6d-4e8f-9a1b-2c3d4e5f6a7b"

func TestUpsertContactWithCompanies(t *testing.T) {
	apiKey := &domain.User{ID: "k", Type: domain.UserTypeAPIKey}
	person := &domain.User{ID: "p", Type: domain.UserTypeUser}

	for _, tc := range []struct {
		name   string
		user   *domain.User
		source string
	}{{"an API key links as api", apiKey, "api"}, {"a person links as console", person, "console"}} {
		t.Run(tc.name+", contact and links in one write", func(t *testing.T) {
			service, m := newCompanyContactService(t, tc.user)
			contact := &domain.Contact{Email: "ada@example.com", Companies: companiesOf(domain.ContactCompanyEntry{Company: domain.CompanyRef{Domain: "acme.com"}})}
			m.links.EXPECT().WriteContactLinks(gomock.Any(), "ws", gomock.Any()).DoAndReturn(
				func(_ context.Context, _ string, req domain.ContactLinkRequest) (domain.ContactLinkResult, error) {
					assert.Equal(t, domain.ContactLinkOperationUpsert, req.Operation)
					assert.Same(t, contact, req.Upsert)
					assert.Equal(t, contact.Companies.Entries, req.Entries)
					assert.Equal(t, tc.source, req.Source)
					return domain.ContactLinkResult{ContactID: companyContactID, Email: "ada@example.com", ContactCreated: true, Status: domain.ContactLinkStatusLinked}, nil
				})
			m.contacts.EXPECT().GetContactByID(gomock.Any(), "ws", companyContactID).Return(&domain.Contact{ID: companyContactID}, nil)

			op := service.UpsertContact(context.Background(), "ws", contact)
			assert.Equal(t, domain.UpsertContactOperationCreate, op.Action)
			assert.Equal(t, companyContactID, op.ContactID)
		})
	}

	t.Run("an empty list writes the contact alone", func(t *testing.T) {
		service, m := newCompanyContactService(t, apiKey)
		contact := &domain.Contact{Email: "ada@example.com", Companies: companiesOf()}
		m.contacts.EXPECT().UpsertContact(gomock.Any(), "ws", contact).DoAndReturn(func(_ context.Context, _ string, c *domain.Contact, _ ...domain.ContactUpsertOption) (bool, error) {
			c.ID = companyContactID
			return false, nil
		})
		m.contacts.EXPECT().GetContactByID(gomock.Any(), "ws", companyContactID).Return(&domain.Contact{ID: companyContactID}, nil)
		assert.Equal(t, domain.UpsertContactOperationUpdate, service.UpsertContact(context.Background(), "ws", contact).Action)
	})

	for _, refused := range []error{domain.ErrCompanyNotFound, domain.ErrTooManyCompanies, domain.ErrCompanyAliasConflict, domain.ErrContactLinkRetryable} {
		t.Run("a refused company travels typed: "+refused.Error(), func(t *testing.T) {
			service, m := newCompanyContactService(t, apiKey)
			contact := &domain.Contact{Email: "ada@example.com", Companies: companiesOf(domain.ContactCompanyEntry{Company: domain.CompanyRef{ID: "c1"}})}
			m.links.EXPECT().WriteContactLinks(gomock.Any(), "ws", gomock.Any()).Return(domain.ContactLinkResult{}, refused)
			op := service.UpsertContact(context.Background(), "ws", contact)
			assert.Equal(t, domain.UpsertContactOperationError, op.Action)
			assert.ErrorIs(t, op.Err, refused)
		})
	}

	t.Run("an invalid companies field writes nothing", func(t *testing.T) {
		service, _ := newCompanyContactService(t, apiKey)
		contact := &domain.Contact{Email: "ada@example.com", Companies: &domain.ContactCompaniesInput{ParseErr: errors.New("companies must be an array")}}
		op := service.UpsertContact(context.Background(), "ws", contact)
		assert.Equal(t, domain.UpsertContactOperationError, op.Action)
		assert.Equal(t, "companies must be an array", op.Error)
	})
}

func TestBatchImportContactsWithCompanies(t *testing.T) {
	person := &domain.User{ID: "p", Type: domain.UserTypeUser}

	t.Run("a line with companies sends the call row by row, each line keeping nulls", func(t *testing.T) {
		service, m := newCompanyContactService(t, person)
		withCompany := &domain.Contact{Email: "ada@acme.com", Companies: companiesOf(domain.ContactCompanyEntry{Company: domain.CompanyRef{ID: "c1"}})}
		plain := &domain.Contact{Email: "bob@example.com"}
		gomock.InOrder(
			m.links.EXPECT().WriteContactLinks(gomock.Any(), "ws", gomock.Any()).DoAndReturn(
				func(_ context.Context, _ string, req domain.ContactLinkRequest) (domain.ContactLinkResult, error) {
					assert.Equal(t, domain.ContactCompanySourceImport, req.Source)
					options := domain.ContactUpsertOptions{}
					for _, o := range req.UpsertOptions {
						o(&options)
					}
					assert.True(t, options.KeepNulls)
					return domain.ContactLinkResult{ContactID: "id-ada", Email: "ada@acme.com", ContactCreated: true}, nil
				}),
			m.contacts.EXPECT().UpsertContact(gomock.Any(), "ws", plain, gomock.Any()).DoAndReturn(func(_ context.Context, _ string, c *domain.Contact, _ ...domain.ContactUpsertOption) (bool, error) {
				c.ID = "id-bob"
				return true, nil
			}),
		)
		resp := service.BatchImportContacts(context.Background(), "ws", []*domain.Contact{withCompany, plain}, nil, domain.ContactImportOptions{})
		require.Empty(t, resp.Error)
		require.Len(t, resp.Operations, 2)
		assert.Equal(t, "id-ada", resp.Operations[0].ContactID)
		assert.Equal(t, "id-bob", resp.Operations[1].ContactID)
		assert.Zero(t, resp.LinkedByEmailDomain)
	})

	t.Run("a line error carries its index and writes nothing else", func(t *testing.T) {
		service, m := newCompanyContactService(t, person)
		line := &domain.Contact{Email: "ada@acme.com", Companies: companiesOf(domain.ContactCompanyEntry{Company: domain.CompanyRef{ID: "gone"}})}
		m.links.EXPECT().WriteContactLinks(gomock.Any(), "ws", gomock.Any()).Return(domain.ContactLinkResult{}, domain.ErrCompanyNotFound)
		resp := service.BatchImportContacts(context.Background(), "ws", []*domain.Contact{line}, nil, domain.ContactImportOptions{})
		require.Len(t, resp.Operations, 1)
		assert.Equal(t, domain.UpsertContactOperationError, resp.Operations[0].Action)
		assert.Contains(t, resp.Operations[0].Error, "at index 0")
	})

	t.Run("the option derives an entry for the lines whose domain a company owns", func(t *testing.T) {
		service, m := newCompanyContactService(t, person)
		found := &domain.Contact{Email: "ada@acme.com"}
		unknown := &domain.Contact{Email: "bob@unknown.com"}
		webmail := &domain.Contact{Email: "cy@gmail.com"}
		declared := &domain.Contact{Email: "dee@acme.com", Companies: companiesOf()}
		m.companies.EXPECT().FindVisibleCompanyDomains(gomock.Any(), "ws", []string{"acme.com", "unknown.com"}).Return(map[string]bool{"acme.com": true}, nil)
		m.links.EXPECT().WriteContactLinks(gomock.Any(), "ws", gomock.Any()).DoAndReturn(
			func(_ context.Context, _ string, req domain.ContactLinkRequest) (domain.ContactLinkResult, error) {
				assert.Equal(t, []domain.ContactCompanyEntry{{Company: domain.CompanyRef{Domain: "acme.com"}, Derived: true}}, req.Entries)
				return domain.ContactLinkResult{ContactID: "id-ada", Email: "ada@acme.com", DerivedLinks: 1}, nil
			})
		for _, c := range []*domain.Contact{unknown, webmail, declared} {
			c := c
			m.contacts.EXPECT().UpsertContact(gomock.Any(), "ws", c, gomock.Any()).DoAndReturn(func(_ context.Context, _ string, c *domain.Contact, _ ...domain.ContactUpsertOption) (bool, error) {
				c.ID = "id-" + c.Email
				return true, nil
			})
		}
		resp := service.BatchImportContacts(context.Background(), "ws", []*domain.Contact{found, unknown, webmail, declared}, nil, domain.ContactImportOptions{LinkCompaniesByEmailDomain: true})
		require.Empty(t, resp.Error)
		assert.Len(t, resp.Operations, 4)
		assert.Equal(t, 1, resp.LinkedByEmailDomain)
	})

	t.Run("the option's read error fails the call before any write", func(t *testing.T) {
		service, m := newCompanyContactService(t, person)
		m.companies.EXPECT().FindVisibleCompanyDomains(gomock.Any(), "ws", []string{"acme.com"}).Return(nil, errors.New("boom"))
		record := domain.NewAuditRecord("", "", "")
		ctx := domain.WithAuditRecord(context.Background(), record)
		resp := service.BatchImportContacts(ctx, "ws", []*domain.Contact{{Email: "ada@acme.com"}}, nil, domain.ContactImportOptions{LinkCompaniesByEmailDomain: true})
		assert.Equal(t, "failed to read the companies' domains", resp.Error, "the database error stays in the log")
		assert.Empty(t, resp.Operations)
		assert.True(t, record.Failed(), "the audit row records the refusal")
		event, _ := record.Finalize(500)
		assert.Equal(t, "import_refused", event.Metadata["reason"])
		assert.Equal(t, 1, event.Metadata["count"])
	})

	t.Run("without a found domain the call keeps the bulk path", func(t *testing.T) {
		service, m := newCompanyContactService(t, person)
		m.companies.EXPECT().FindVisibleCompanyDomains(gomock.Any(), "ws", []string{"unknown.com"}).Return(map[string]bool{}, nil)
		m.contacts.EXPECT().BulkUpsertContacts(gomock.Any(), "ws", gomock.Len(2)).Return([]domain.BulkUpsertResult{{ID: "1", Email: "a@unknown.com", IsNew: true}}, nil)
		resp := service.BatchImportContacts(context.Background(), "ws", []*domain.Contact{{Email: "a@unknown.com"}, {Email: "b@gmail.com"}}, nil, domain.ContactImportOptions{LinkCompaniesByEmailDomain: true})
		require.Empty(t, resp.Error)
		assert.Zero(t, resp.LinkedByEmailDomain)
	})
}

func TestContactsWithCompanies(t *testing.T) {
	ctx := context.Background()
	person := &domain.User{ID: "p", Type: domain.UserTypeUser}

	t.Run("each contact gets its companies, an empty list when it has none, in the contacts' order", func(t *testing.T) {
		service, m := newCompanyContactService(t, person)
		a, b := &domain.Contact{ID: "a", Email: "a@x.io"}, &domain.Contact{ID: "b", Email: "b@x.io"}
		m.links.EXPECT().ListContactCompanies(gomock.Any(), "ws", []string{"a", "b"}).Return(map[string][]domain.ContactCompany{
			"b": {{CompanyID: "co", IsPrimary: true}},
		}, nil)
		got, err := service.ContactsWithCompanies(ctx, "ws", []*domain.Contact{a, b})
		require.NoError(t, err)
		require.Len(t, got, 2)
		assert.Same(t, a, got[0].Contact)
		assert.NotNil(t, got[0].Companies)
		assert.Empty(t, got[0].Companies)
		assert.Same(t, b, got[1].Contact)
		assert.Equal(t, "co", got[1].Companies[0].CompanyID)
	})

	t.Run("no contact reads nothing", func(t *testing.T) {
		service, _ := newCompanyContactService(t, person)
		got, err := service.ContactsWithCompanies(ctx, "ws", nil)
		require.NoError(t, err)
		assert.Empty(t, got)
	})

	t.Run("a read error is returned", func(t *testing.T) {
		service, m := newCompanyContactService(t, person)
		m.links.EXPECT().ListContactCompanies(gomock.Any(), "ws", gomock.Any()).Return(nil, errors.New("boom"))
		_, err := service.ContactsWithCompanies(ctx, "ws", []*domain.Contact{{ID: "a"}})
		assert.ErrorContains(t, err, "boom")
	})

	t.Run("it needs contacts:read", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		service, _, _, auth, _, _, _, _, _, _, _, _, _ := createContactServiceWithMocks(ctrl)
		service.SetCompanyRepositories(mocks.NewMockCompanyRepository(ctrl), mocks.NewMockContactCompanyRepository(ctrl))
		uw := &domain.UserWorkspace{UserID: "u", WorkspaceID: "ws", Role: "member", Permissions: domain.UserPermissions{}}
		auth.EXPECT().AuthenticateUserForWorkspace(gomock.Any(), "ws").Return(ctx, person, uw, nil)
		_, err := service.ContactsWithCompanies(ctx, "ws", []*domain.Contact{{ID: "a"}})
		var permErr *domain.PermissionError
		assert.ErrorAs(t, err, &permErr)
	})
}
